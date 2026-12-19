// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

// MaxAgentKeys is how many keys that are not revoked one agent may hold.
const MaxAgentKeys = 10

// maxKeyLabel is the longest label, in characters. A label is display text for the operator.
const maxKeyLabel = 100

// CurrentKey names the agent key the request carries, in place of its id.
const CurrentKey = "current"

// operatorActor is the name record and idempotencyKey give the operator.
const operatorActor = "operator"

// AgentKeys issues, lists, and revokes agent keys. auth.Directory implements it.
// A record never holds the key itself. KeysEnabled is false when there is no database.
type AgentKeys interface {
	KeysEnabled() bool
	IssueKey(agent, label string, limit int) (store.AgentKey, string, error)
	Keys(agent string) ([]store.AgentKey, error)
	RevokeKey(id string) (store.AgentKey, bool, error)
}

// errKeysNeedDatabase maps to ErrUnsupported, which transports answer with 501.
type errKeysNeedDatabase struct{}

func (errKeysNeedDatabase) Error() string {
	return "agent keys need PostgreSQL: start inbaid with INBAI_DATABASE_URL"
}

func (errKeysNeedDatabase) Is(target error) bool { return target == ErrUnsupported }

// errKeyLimit maps to ErrQuota, which transports answer with 429.
type errKeyLimit struct{}

func (errKeyLimit) Error() string {
	return fmt.Sprintf("agent key limit reached: an agent may hold %d keys that are not revoked; revoke one first", MaxAgentKeys)
}

func (errKeyLimit) Is(target error) bool { return target == ErrQuota }

func usableKeys(keys AgentKeys) error {
	if keys == nil {
		return fmt.Errorf("%w: credentials are not configured", ErrInvalid)
	}
	if !keys.KeysEnabled() {
		return errKeysNeedDatabase{}
	}
	return nil
}

// IssueAgentKey creates a key for agent and returns its record and the key, once.
// Only an operator may do that. The agent need not have a client credential: a key alone
// makes an agent, with no grants until the operator adds them. The audit row names the
// agent and the key id, never the key.
func (s *Service) IssueAgentKey(caller Caller, keys AgentKeys, agent, label string) (store.AgentKey, string, error) {
	if !caller.Operator {
		return store.AgentKey{}, "", ErrForbidden
	}
	if err := usableKeys(keys); err != nil {
		return store.AgentKey{}, "", err
	}
	if strings.TrimSpace(agent) == "" {
		return store.AgentKey{}, "", fmt.Errorf("%w: agent name is empty", ErrInvalid)
	}
	// The audit log and idempotency keys name the operator "operator", so an agent of that
	// name would share both with the operator.
	if agent == operatorActor {
		return store.AgentKey{}, "", fmt.Errorf("%w: %s is reserved and cannot hold a key", ErrInvalid, operatorActor)
	}
	label = strings.TrimSpace(label)
	if utf8.RuneCountInString(label) > maxKeyLabel || strings.ContainsFunc(label, unicode.IsControl) {
		return store.AgentKey{}, "", fmt.Errorf("%w: label is at most %d characters with no control characters", ErrInvalid, maxKeyLabel)
	}
	record, key, err := keys.IssueKey(agent, label, MaxAgentKeys)
	if errors.Is(err, store.ErrKeyLimit) {
		return store.AgentKey{}, "", errKeyLimit{}
	}
	if err != nil {
		return store.AgentKey{}, "", err
	}
	if err := s.record(context.Background(), caller, "agent.key.create", agent+" "+record.ID); err != nil {
		return record, key, err
	}
	return record, key, nil
}

// ListAgentKeys returns an agent's keys, revoked ones included, without the keys themselves.
// Only an operator may do that.
func (s *Service) ListAgentKeys(caller Caller, keys AgentKeys, agent string) ([]store.AgentKey, error) {
	if !caller.Operator {
		return nil, ErrForbidden
	}
	if err := usableKeys(keys); err != nil {
		return nil, err
	}
	if strings.TrimSpace(agent) == "" {
		return nil, fmt.Errorf("%w: agent name is empty", ErrInvalid)
	}
	return keys.Keys(agent)
}

// RevokeAgentKey revokes one key. An operator may revoke any key. An agent may revoke only
// the key its request carries, named by its id or by CurrentKey; any other id is
// ErrForbidden, whether or not it exists. A key that is already revoked is still a success.
// The audit row is written after the revocation is stored.
func (s *Service) RevokeAgentKey(caller Caller, keys AgentKeys, id string) (store.AgentKey, error) {
	if !caller.Operator && caller.Key == "" {
		return store.AgentKey{}, ErrForbidden
	}
	if err := usableKeys(keys); err != nil {
		return store.AgentKey{}, err
	}
	if id == CurrentKey {
		if caller.Key == "" {
			return store.AgentKey{}, fmt.Errorf("%w: %s names the agent key this request carries, and it carries none", ErrInvalid, CurrentKey)
		}
		id = caller.Key
	}
	if id == "" {
		return store.AgentKey{}, fmt.Errorf("%w: key id is empty", ErrInvalid)
	}
	if !caller.Operator && caller.Key != id {
		return store.AgentKey{}, ErrForbidden
	}
	record, found, err := keys.RevokeKey(id)
	if err != nil {
		return store.AgentKey{}, err
	}
	if !found {
		return store.AgentKey{}, fmt.Errorf("%w: no agent key has id %s", ErrNotFound, id)
	}
	if err := s.record(context.Background(), caller, "agent.key.revoke", record.Agent+" "+record.ID); err != nil {
		return record, err
	}
	return record, nil
}
