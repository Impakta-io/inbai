// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

// KeyPrefix starts every agent key, so a secret scanner can find one and a server can tell
// a key from an access token before it reads anything.
const KeyPrefix = "inbai_ak_"

// keyBytes is the random part of a key. 256 bits make a plain SHA-256 of the key a safe
// thing to store and to look up by.
const keyBytes = 32

// keyTouchEvery is how often the last use of a busy key is written.
const keyTouchEvery = time.Minute

// ErrNoKeyStore is returned when the directory has no database. Agent keys need PostgreSQL.
var ErrNoKeyStore = errors.New("agent keys need PostgreSQL")

// KeyStore is the PostgreSQL state agent keys live in. *store.Postgres implements it.
type KeyStore interface {
	SaveAgentKey(ctx context.Context, key store.AgentKey, hash []byte, limit int) error
	AgentKeyByHash(ctx context.Context, hash []byte) (store.AgentKey, bool, error)
	AgentKeys(ctx context.Context, agent string) ([]store.AgentKey, error)
	RevokeAgentKey(ctx context.Context, id string, at time.Time) (store.AgentKey, bool, error)
	TouchAgentKey(ctx context.Context, id string, at, since time.Time) error
}

// IsKey reports whether a bearer value is presented as an agent key. A value with the
// prefix is checked as a key only, never as another kind of credential.
func IsKey(bearer string) bool {
	return strings.HasPrefix(bearer, KeyPrefix)
}

// KeysEnabled reports whether the directory can issue and verify agent keys.
func (d *Directory) KeysEnabled() bool {
	return d.db != nil
}

// IssueKey creates an agent key for agent and returns its record and the key. The key is
// returned once: only its SHA-256 hash is stored. limit caps the keys the agent holds that
// are not revoked; at the cap the error is store.ErrKeyLimit and nothing is stored.
func (d *Directory) IssueKey(agent, label string, limit int) (store.AgentKey, string, error) {
	if strings.TrimSpace(agent) == "" {
		return store.AgentKey{}, "", fmt.Errorf("%w: agent name is empty", ErrRejected)
	}
	if d.db == nil {
		return store.AgentKey{}, "", ErrNoKeyStore
	}
	record, key, hash, err := NewAgentKey(agent, label, d.now().UTC())
	if err != nil {
		return store.AgentKey{}, "", err
	}
	if err := d.db.SaveAgentKey(context.Background(), record, hash, limit); err != nil {
		return store.AgentKey{}, "", err
	}
	return record, key, nil
}

// NewAgentKey makes an agent key for agent without storing it: its record, the key, and the
// SHA-256 hash that is stored in its place. IssueKey stores one at once. A reconnect stores
// one in the transaction that uses its code.
func NewAgentKey(agent, label string, created time.Time) (store.AgentKey, string, []byte, error) {
	secret, err := randomToken(keyBytes)
	if err != nil {
		return store.AgentKey{}, "", nil, err
	}
	id, err := randomToken(12)
	if err != nil {
		return store.AgentKey{}, "", nil, err
	}
	key := KeyPrefix + secret
	sum := sha256.Sum256([]byte(key))
	return store.AgentKey{ID: id, Agent: agent, Label: label, Created: created}, key, sum[:], nil
}

// VerifyKey looks an agent key up by its hash and returns the agent it names and the key's
// id. A key names an agent only: there is no operator result. A key that is unknown,
// malformed, or revoked is ErrRejected, as is any key when the directory has no database.
// A key whose agent is suspended is ErrRejected. err wraps ErrUnavailable when the key or
// the suspension cannot be read.
//
// The last use is recorded at most about once a minute per key. A failure to record it
// does not fail the request.
func (d *Directory) VerifyKey(key string) (agent, id string, err error) {
	if !wellFormedKey(key) || d.db == nil {
		return "", "", ErrRejected
	}
	sum := sha256.Sum256([]byte(key))
	ctx := context.Background()
	record, found, err := d.db.AgentKeyByHash(ctx, sum[:])
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !found || !record.Revoked.IsZero() || record.Agent == "" {
		return "", "", ErrRejected
	}
	suspended, err := d.Suspended(record.Agent)
	if err != nil {
		return "", "", err
	}
	if suspended {
		return "", "", ErrRejected
	}
	now := d.now().UTC()
	if record.LastUsed.IsZero() || now.Sub(record.LastUsed) >= keyTouchEvery {
		_ = d.db.TouchAgentKey(ctx, record.ID, now, now.Add(-keyTouchEvery))
	}
	return record.Agent, record.ID, nil
}

// Keys returns the agent's keys, revoked ones included. A record never holds the key.
func (d *Directory) Keys(agent string) ([]store.AgentKey, error) {
	if d.db == nil {
		return nil, ErrNoKeyStore
	}
	return d.db.AgentKeys(context.Background(), agent)
}

// RevokeKey revokes a key by id. The next request with it is refused. found is false when
// no key has the id. Revoking a revoked key is found and changes nothing.
func (d *Directory) RevokeKey(id string) (store.AgentKey, bool, error) {
	if d.db == nil {
		return store.AgentKey{}, false, ErrNoKeyStore
	}
	return d.db.RevokeAgentKey(context.Background(), id, d.now().UTC())
}

// wellFormedKey reports whether key is the prefix and 32 bytes in unpadded base64url.
// A value that is not cannot be a key, so it is refused before the database is read.
func wellFormedKey(key string) bool {
	rest, ok := strings.CutPrefix(key, KeyPrefix)
	if !ok || len(rest) != base64.RawURLEncoding.EncodedLen(keyBytes) {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	return err == nil && len(raw) == keyBytes
}
