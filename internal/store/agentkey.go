// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrKeyLimit is returned by SaveAgentKey when the agent already holds the limit of keys
// that are not revoked.
var ErrKeyLimit = errors.New("agent key limit reached")

// AgentKey is one agent key without its secret. The key itself is never stored: the
// table holds its SHA-256 hash, which this type leaves out so a listing cannot carry it.
// LastUsed and Revoked are zero when the key was never used or is not revoked.
type AgentKey struct {
	ID       string    `json:"id"`
	Agent    string    `json:"agent"`
	Label    string    `json:"label"`
	Created  time.Time `json:"createdAt"`
	LastUsed time.Time `json:"lastUsedAt,omitzero"`
	Revoked  time.Time `json:"revokedAt,omitzero"`
}

// KeyRow is one agent key in a backup: the hash, never the key.
type KeyRow struct {
	AgentKey
	Hash []byte `json:"hash"`
}

const agentKeyColumns = `id, agent, label, created_at, last_used_at, revoked_at`

func scanAgentKey(row pgx.Row, key *AgentKey) error {
	var lastUsed, revoked *time.Time
	if err := row.Scan(&key.ID, &key.Agent, &key.Label, &key.Created, &lastUsed, &revoked); err != nil {
		return err
	}
	if lastUsed != nil {
		key.LastUsed = *lastUsed
	}
	if revoked != nil {
		key.Revoked = *revoked
	}
	return nil
}

// SaveAgentKey stores a key's hash for key.Agent. limit caps the keys the agent holds that
// are not revoked; at the cap it returns ErrKeyLimit and stores nothing. A lock on the
// agent serialises two creates, so both cannot pass the count.
func (p *Postgres) SaveAgentKey(ctx context.Context, key AgentKey, hash []byte, limit int) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := saveAgentKey(ctx, tx, key, hash, limit); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// saveAgentKey is SaveAgentKey inside tx. The lock it takes is held until tx ends.
func saveAgentKey(ctx context.Context, tx pgx.Tx, key AgentKey, hash []byte, limit int) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('agent_key'), hashtext($1))`, key.Agent); err != nil {
		return err
	}
	var held int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_key WHERE agent = $1 AND revoked_at IS NULL`, key.Agent).Scan(&held); err != nil {
		return err
	}
	if held >= limit {
		return ErrKeyLimit
	}
	_, err := tx.Exec(ctx, `
INSERT INTO agent_key (id, agent, key_hash, label, created_at) VALUES ($1, $2, $3, $4, $5)`,
		key.ID, key.Agent, hash, key.Label, key.Created)
	return err
}

// AgentKeyByHash returns the key whose hash is hash, revoked or not. ok is false when
// no key has that hash. The lookup is by the whole hash, never by a part of the key.
func (p *Postgres) AgentKeyByHash(ctx context.Context, hash []byte) (AgentKey, bool, error) {
	var key AgentKey
	err := scanAgentKey(p.pool.QueryRow(ctx, `SELECT `+agentKeyColumns+` FROM agent_key WHERE key_hash = $1`, hash), &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentKey{}, false, nil
	}
	if err != nil {
		return AgentKey{}, false, err
	}
	return key, true, nil
}

// AgentKeys returns every key of the agent, revoked ones included, oldest first.
func (p *Postgres) AgentKeys(ctx context.Context, agent string) ([]AgentKey, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+agentKeyColumns+` FROM agent_key WHERE agent = $1 ORDER BY created_at, id`, agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentKey{}
	for rows.Next() {
		var key AgentKey
		if err := scanAgentKey(rows, &key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

// RevokeAgentKey marks the key revoked at at and returns it. A key that is already revoked
// keeps its first revocation time. ok is false when no key has the id.
func (p *Postgres) RevokeAgentKey(ctx context.Context, id string, at time.Time) (AgentKey, bool, error) {
	var key AgentKey
	err := scanAgentKey(p.pool.QueryRow(ctx, `
UPDATE agent_key SET revoked_at = COALESCE(revoked_at, $2) WHERE id = $1
RETURNING `+agentKeyColumns, id, at), &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentKey{}, false, nil
	}
	if err != nil {
		return AgentKey{}, false, err
	}
	return key, true, nil
}

// TouchAgentKey records that the key was used at at, unless a use at or after since is
// already recorded. A caller passes a since a minute or so before at, so a busy key is
// written about once a minute, not on every request.
func (p *Postgres) TouchAgentKey(ctx context.Context, id string, at, since time.Time) error {
	_, err := p.pool.Exec(ctx, `
UPDATE agent_key SET last_used_at = $2 WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < $3)`, id, at, since)
	return err
}
