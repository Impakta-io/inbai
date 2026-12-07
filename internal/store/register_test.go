// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestSchemaDefaultAgentLimitIsTheConstant(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	if err := db.SetConnectEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	state, err := db.ConnectState(ctx)
	if err != nil || state.AgentLimit != DefaultAgentLimit {
		t.Fatalf("the schema default limit is %d, not %d (err %v)", state.AgentLimit, DefaultAgentLimit, err)
	}
}

func TestPostgresConnectStateWithoutARow(t *testing.T) {
	db := openKeyDB(t)
	state, err := db.ConnectState(context.Background())
	if err != nil || !state.Enabled || state.Hash != nil || state.AgentLimit != DefaultAgentLimit || !state.RotatedAt.IsZero() || state.Failures != 0 || state.Agents != 0 {
		t.Fatalf("state %+v err %v", state, err)
	}
}

func TestPostgresFirstConnectCodeWritesOnce(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	// A refusal before any code makes the row without a hash; the first code still lands.
	if _, err := db.ConnectFailure(ctx, at, "anonymous", "connect-code.refused"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetConnectEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	created, err := db.FirstConnectCode(ctx, keyHash("first"), at, "operator", "connect-code.rotate", "connect code")
	if err != nil || !created {
		t.Fatalf("first created %v err %v", created, err)
	}
	created, err = db.FirstConnectCode(ctx, keyHash("second"), at.Add(time.Hour), "operator", "connect-code.rotate", "connect code")
	if err != nil || created {
		t.Fatalf("second created %v err %v", created, err)
	}
	state, err := db.ConnectState(ctx)
	if err != nil || !bytes.Equal(state.Hash, keyHash("first")) || !state.RotatedAt.Equal(at) || state.Enabled || state.Failures != 1 {
		t.Fatalf("state %+v err %v", state, err)
	}
	audits, err := db.AuditSince(ctx, 0, 10)
	if err != nil || len(audits) != 2 || audits[1].Action != "connect-code.rotate" {
		t.Fatalf("audits %+v err %v", audits, err)
	}
	if err := db.RotateConnectCode(ctx, keyHash("third"), at.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	state, err = db.ConnectState(ctx)
	if err != nil || !bytes.Equal(state.Hash, keyHash("third")) || state.Enabled {
		t.Fatalf("rotation changed more than the code: %+v err %v", state, err)
	}
}

func TestPostgresConnectFailureLogsTheFirstOfEachMinute(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 10, 0, time.UTC)
	steps := []struct {
		at     time.Time
		logged bool
	}{
		{at, true},
		{at.Add(20 * time.Second), false},
		{at.Add(-time.Minute), false}, // a process whose clock is behind
		{at.Add(50 * time.Second), true},
		{at.Add(55 * time.Second), false},
		{at.Add(5 * time.Minute), true},
	}
	for i, step := range steps {
		logged, err := db.ConnectFailure(ctx, step.at, "anonymous", "connect-code.refused")
		if err != nil || logged != step.logged {
			t.Fatalf("step %d logged %v err %v", i, logged, err)
		}
	}
	state, err := db.ConnectState(ctx)
	if err != nil || state.Failures != int64(len(steps)) {
		t.Fatalf("failures %d err %v", state.Failures, err)
	}
	audits, err := db.AuditSince(ctx, 0, 10)
	if err != nil || len(audits) != 3 || audits[2].Target != "6 refused in total" {
		t.Fatalf("audits %+v err %v", audits, err)
	}
}

func TestPostgresRegisterAgent(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	reg := func(agent string, code []byte) error {
		return db.RegisterAgent(ctx, Registration{Agent: agent, Label: "l " + agent, InboxLimit: 7, CodeHash: code, GrantInbox: "*", GrantPermission: "inbox:create", At: at})
	}
	if err := reg("agent-a", keyHash("code")); !errors.Is(err, ErrCodeChanged) {
		t.Fatalf("no code yet: %v", err)
	}
	if err := db.RotateConnectCode(ctx, keyHash("code"), at); err != nil {
		t.Fatal(err)
	}
	if err := reg("agent-a", keyHash("other")); !errors.Is(err, ErrCodeChanged) {
		t.Fatalf("another code: %v", err)
	}
	if err := reg("agent-a", keyHash("code")); err != nil {
		t.Fatal(err)
	}
	if exists, err := db.AgentExists(ctx, "agent-a"); err != nil || !exists {
		t.Fatalf("a registered agent does not exist: %v err %v", exists, err)
	}
	if granted, err := db.HasGrant(ctx, "agent-a", "*", "inbox:create"); err != nil || !granted {
		t.Fatalf("grant %v err %v", granted, err)
	}
	got, found, err := db.RegisteredAgent(ctx, "agent-a")
	if err != nil || !found || got.Label != "l agent-a" || got.InboxLimit != 7 || !got.Created.Equal(at) {
		t.Fatalf("registration %+v found %v err %v", got, found, err)
	}
	for _, taken := range []func() error{
		func() error { return db.SaveGrant(ctx, "agent-g", "inbox", "read") },
		func() error { return db.SuspendAgent(ctx, "agent-s") },
		func() error { return db.SaveClient(ctx, "client-c", "agent-c", []byte("h"), false) },
		func() error {
			return db.SaveAgentKey(ctx, AgentKey{ID: "k", Agent: "agent-k", Created: at}, keyHash("k"), 10)
		},
	} {
		if err := taken(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"agent-a", "agent-g", "agent-s", "agent-c", "agent-k"} {
		if err := reg(name, keyHash("code")); !errors.Is(err, ErrNameTaken) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := db.SetConnectEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := reg("agent-b", keyHash("code")); !errors.Is(err, ErrCodeChanged) {
		t.Fatalf("registration off: %v", err)
	}
	if err := db.SetConnectEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAgentLimit(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := reg("agent-b", keyHash("code")); !errors.Is(err, ErrAgentLimit) {
		t.Fatalf("limit: %v", err)
	}
	if err := db.ForgetRegistration(ctx, "agent-a"); err != nil {
		t.Fatal(err)
	}
	if granted, err := db.HasGrant(ctx, "agent-a", "*", "inbox:create"); err != nil || granted {
		t.Fatalf("forgotten registration kept its grant %v err %v", granted, err)
	}
	if err := reg("agent-b", keyHash("code")); err != nil {
		t.Fatalf("a forgotten registration still counts: %v", err)
	}
}

func TestPostgresBackupKeepsRegistrations(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.RotateConnectCode(ctx, keyHash("code"), at); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAgentLimit(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConnectFailure(ctx, at, "anonymous", "connect-code.refused"); err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterAgent(ctx, Registration{Agent: "agent-a", Label: "laptop", InboxLimit: 3, CodeHash: keyHash("code"), GrantInbox: "*", GrantPermission: "inbox:create", At: at}); err != nil {
		t.Fatal(err)
	}
	snap, err := db.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Encode(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Import(ctx, decoded); err != nil {
		t.Fatal(err)
	}
	got, found, err := db.RegisteredAgent(ctx, "agent-a")
	if err != nil || !found || got.Label != "laptop" || got.InboxLimit != 3 || !got.Created.Equal(at) {
		t.Fatalf("registration %+v found %v err %v", got, found, err)
	}
	state, err := db.ConnectState(ctx)
	if err != nil || !bytes.Equal(state.Hash, keyHash("code")) || !state.Enabled || state.AgentLimit != 5 || !state.RotatedAt.Equal(at) || state.Failures != 1 || state.Agents != 1 {
		t.Fatalf("state %+v err %v", state, err)
	}
}

func TestSnapshotChecksRegistrations(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for name, change := range map[string]func(*Snapshot){
		"no agent": func(s *Snapshot) { s.Registrations = []RegisteredAgent{{Created: at}} },
		"no time":  func(s *Snapshot) { s.Registrations = []RegisteredAgent{{Agent: "a"}} },
		"negative": func(s *Snapshot) { s.Registrations = []RegisteredAgent{{Agent: "a", Created: at, InboxLimit: -1}} },
		"duplicate": func(s *Snapshot) {
			s.Registrations = []RegisteredAgent{{Agent: "a", Created: at}, {Agent: "a", Created: at}}
		},
		"short hash":    func(s *Snapshot) { s.ConnectCode = &ConnectCodeRow{Hash: []byte("short")} },
		"limit":         func(s *Snapshot) { s.ConnectCode = &ConnectCodeRow{AgentLimit: -1} },
		"failure count": func(s *Snapshot) { s.ConnectCode = &ConnectCodeRow{Failures: -1} },
	} {
		snap := emptySnapshot()
		change(&snap)
		raw, err := Encode(snap)
		if err == nil {
			_, err = Decode(raw)
		}
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}
