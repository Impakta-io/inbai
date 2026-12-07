// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrUnknownAgent is returned by IssueReconnectCode when no client credential that is not an
// operator's, no agent key, no registration, and no connection names the agent.
var ErrUnknownAgent = errors.New("no such agent")

// ErrAgentSuspended is returned by IssueReconnectCode when the agent is suspended.
var ErrAgentSuspended = errors.New("agent is suspended")

// ErrReconnectRefused is returned by UseReconnectCode when no reconnect code has the hash,
// the code was used or has expired, or its agent is suspended.
var ErrReconnectRefused = errors.New("reconnect code refused")

// IssueReconnectCode stores hash as the reconnect code of agent, usable until expires, and
// deletes every earlier code of that agent, so at most one works. In the same transaction it
// writes the audit row actor, action, and the agent as target. A lock on the agent serialises
// two issues. The agent must be known, or the result is ErrUnknownAgent, and not suspended,
// or the result is ErrAgentSuspended. Nothing is written on an error.
func (p *Postgres) IssueReconnectCode(ctx context.Context, agent string, hash []byte, expires time.Time, actor, action string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('reconnect_code'), hashtext($1))`, agent); err != nil {
		return err
	}
	var known, suspended bool
	err = tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM agent_credential WHERE agent = $1 AND NOT operator)
    OR EXISTS(SELECT 1 FROM agent_key WHERE agent = $1)
    OR EXISTS(SELECT 1 FROM registered_agent WHERE agent = $1)
    OR EXISTS(SELECT 1 FROM oauth_connection WHERE agent = $1),
       EXISTS(SELECT 1 FROM agent_suspension WHERE agent = $1)`, agent).Scan(&known, &suspended)
	if err != nil {
		return err
	}
	switch {
	case !known:
		return ErrUnknownAgent
	case suspended:
		return ErrAgentSuspended
	}
	if _, err := tx.Exec(ctx, `DELETE FROM reconnect_code WHERE agent = $1`, agent); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reconnect_code (code_hash, agent, expires_at) VALUES ($1, $2, $3)`, hash, agent, expires); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_event (actor, action, target) VALUES ($1, $2, $3)`, actor, action, agent); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReconnectUse is one use of a reconnect code: the code's hash, the time, and the credential
// the use makes for the code's agent. Exactly one of Key and SignIn is set. Key is an agent
// key whose Agent is ignored, KeyHash its hash, and KeyLimit the most keys that are not
// revoked the agent may hold with it. SignIn is a connection and its authorization code,
// whose agent is ignored too.
type ReconnectUse struct {
	Hash     []byte
	At       time.Time
	Key      *AgentKey
	KeyHash  []byte
	KeyLimit int
	SignIn   *SignIn
}

// UseReconnectCode marks the reconnect code used and makes use's credential for the code's
// agent, in one transaction, and returns the agent. The statement that marks the code takes
// the row only when the code is unused, has not expired at use.At, and its agent is not
// suspended; otherwise the result is ErrReconnectRefused. A second use waits for the first
// and then finds the code used. With a key, an agent that already holds use.KeyLimit keys is
// ErrKeyLimit. On any error nothing is written, so the code stays unused.
func (p *Postgres) UseReconnectCode(ctx context.Context, use ReconnectUse) (string, error) {
	if (use.Key == nil) == (use.SignIn == nil) {
		return "", errors.New("a reconnect makes one key or one sign-in")
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var agent string
	err = tx.QueryRow(ctx, `
UPDATE reconnect_code AS r SET used_at = $2
WHERE r.code_hash = $1 AND r.used_at IS NULL AND r.expires_at > $2
  AND NOT EXISTS (SELECT 1 FROM agent_suspension AS s WHERE s.agent = r.agent)
RETURNING r.agent`, use.Hash, use.At).Scan(&agent)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrReconnectRefused
	}
	if err != nil {
		return "", err
	}
	if use.Key != nil {
		key := *use.Key
		key.Agent = agent
		err = saveAgentKey(ctx, tx, key, use.KeyHash, use.KeyLimit)
	} else {
		err = saveSignIn(ctx, tx, agent, *use.SignIn)
	}
	if err != nil {
		return "", err
	}
	return agent, tx.Commit(ctx)
}
