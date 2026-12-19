// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

// fakeKeys records what the service asked of the key store.
type fakeKeys struct {
	disabled bool
	issued   []string
	revoked  []string
	limit    int
	issueErr error
	known    map[string]string
}

func (f *fakeKeys) KeysEnabled() bool { return !f.disabled }

func (f *fakeKeys) IssueKey(agent, label string, limit int) (store.AgentKey, string, error) {
	f.limit = limit
	if f.issueErr != nil {
		return store.AgentKey{}, "", f.issueErr
	}
	f.issued = append(f.issued, agent)
	return store.AgentKey{ID: "key-id", Agent: agent, Label: label, Created: time.Now()}, "inbai_ak_secret", nil
}

func (f *fakeKeys) Keys(agent string) ([]store.AgentKey, error) {
	return []store.AgentKey{{ID: "key-id", Agent: agent}}, nil
}

func (f *fakeKeys) RevokeKey(id string) (store.AgentKey, bool, error) {
	agent, ok := f.known[id]
	if !ok {
		return store.AgentKey{}, false, nil
	}
	f.revoked = append(f.revoked, id)
	return store.AgentKey{ID: id, Agent: agent, Revoked: time.Now()}, true, nil
}

func TestOnlyTheOperatorIssuesAndListsKeys(t *testing.T) {
	svc := New(&fakeMail{})
	keys := &fakeKeys{}
	for name, caller := range map[string]Caller{
		"agent with a token": {Agent: "ada"},
		"agent with a key":   {Agent: "ada", Key: "key-id"},
	} {
		if _, key, err := svc.IssueAgentKey(caller, keys, "ada", ""); !errors.Is(err, ErrForbidden) || key != "" {
			t.Fatalf("%s issued a key: %q %v", name, key, err)
		}
		if _, err := svc.ListAgentKeys(caller, keys, "ada"); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s listed keys: %v", name, err)
		}
	}
	if len(keys.issued) != 0 {
		t.Fatalf("store was asked to issue %v", keys.issued)
	}
	record, key, err := svc.IssueAgentKey(Caller{Operator: true}, keys, "ada", "  laptop  ")
	if err != nil || key == "" || record.Label != "laptop" || keys.limit != MaxAgentKeys {
		t.Fatalf("operator issue %+v %q limit %d err %v", record, key, keys.limit, err)
	}
	rows := auditRows(t, svc)
	if len(rows) != 1 || rows[0].Action != "agent.key.create" || rows[0].Target != "ada key-id" || strings.Contains(rows[0].Target, key) {
		t.Fatalf("audit %+v", rows)
	}
}

func TestIssueAgentKeyRefusals(t *testing.T) {
	svc := New(&fakeMail{})
	operator := Caller{Operator: true}
	if _, _, err := svc.IssueAgentKey(operator, nil, "ada", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no directory %v", err)
	}
	if _, _, err := svc.IssueAgentKey(operator, &fakeKeys{disabled: true}, "ada", ""); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "PostgreSQL") {
		t.Fatalf("no database %v", err)
	}
	for _, agent := range []string{" ", "operator"} {
		if _, _, err := svc.IssueAgentKey(operator, &fakeKeys{}, agent, ""); !errors.Is(err, ErrInvalid) {
			t.Fatalf("agent %q %v", agent, err)
		}
	}
	for _, label := range []string{strings.Repeat("x", 101), "two\nlines"} {
		if _, _, err := svc.IssueAgentKey(operator, &fakeKeys{}, "ada", label); !errors.Is(err, ErrInvalid) {
			t.Fatalf("label %q %v", label, err)
		}
	}
	_, key, err := svc.IssueAgentKey(operator, &fakeKeys{issueErr: store.ErrKeyLimit}, "ada", "")
	if !errors.Is(err, ErrQuota) || key != "" || !strings.Contains(err.Error(), "10 keys") {
		t.Fatalf("limit %q %v", key, err)
	}
	if rows := auditRows(t, svc); len(rows) != 0 {
		t.Fatalf("a refused issue was audited: %+v", rows)
	}
}

func TestAgentRevokesOnlyItsCurrentKey(t *testing.T) {
	svc := New(&fakeMail{})
	keys := &fakeKeys{known: map[string]string{"ada-1": "ada", "ada-2": "ada", "bob-1": "bob"}}
	withKey := Caller{Agent: "ada", Key: "ada-1"}
	for name, try := range map[string]struct {
		caller Caller
		id     string
	}{
		"another key of the agent": {withKey, "ada-2"},
		"another agent's key":      {withKey, "bob-1"},
		"an unknown id":            {withKey, "nope"},
		"own key with a token":     {Caller{Agent: "ada"}, "ada-1"},
		"current with a token":     {Caller{Agent: "ada"}, CurrentKey},
		"own key under a new name": {Caller{Agent: "bob", Key: "bob-1"}, "ada-1"},
	} {
		if _, err := svc.RevokeAgentKey(try.caller, keys, try.id); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := svc.RevokeAgentKey(withKey, keys, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty id %v", err)
	}
	if len(keys.revoked) != 0 {
		t.Fatalf("revoked %v", keys.revoked)
	}
	if _, err := svc.RevokeAgentKey(withKey, keys, CurrentKey); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RevokeAgentKey(Caller{Agent: "ada", Key: "ada-2"}, keys, "ada-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RevokeAgentKey(Caller{Operator: true}, keys, "bob-1"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(keys.revoked, " ") != "ada-1 ada-2 bob-1" {
		t.Fatalf("revoked %v", keys.revoked)
	}
	if _, err := svc.RevokeAgentKey(Caller{Operator: true}, keys, CurrentKey); !errors.Is(err, ErrInvalid) {
		t.Fatalf("operator current %v", err)
	}
	if _, err := svc.RevokeAgentKey(Caller{Operator: true}, keys, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("operator unknown %v", err)
	}
	rows := auditRows(t, svc)
	if len(rows) != 3 || rows[0].Actor != "ada" || rows[0].Target != "ada ada-1" || rows[2].Actor != "operator" || rows[2].Action != "agent.key.revoke" {
		t.Fatalf("audit %+v", rows)
	}
}
