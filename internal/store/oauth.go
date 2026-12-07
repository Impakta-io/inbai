// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrClientLimit is returned by SaveOAuthClient when the table holds as many clients as the
// limit and none of them can be removed.
var ErrClientLimit = errors.New("registered client limit reached")

// clientEvictBatch is the most unused clients one SaveOAuthClient removes at the limit.
const clientEvictBatch = 100

// OAuthClient is a client that registered at POST /oauth/register. A client that identifies
// itself with a metadata document has no row. LastUsed is zero until a sign-in used the client.
type OAuthClient struct {
	ID           string    `json:"id"`
	RedirectURIs []string  `json:"redirectUris"`
	Name         string    `json:"name,omitempty"`
	Created      time.Time `json:"createdAt"`
	LastUsed     time.Time `json:"lastUsedAt,omitzero"`
}

func scanOAuthClient(row pgx.Row, client *OAuthClient) error {
	var raw []byte
	var lastUsed *time.Time
	if err := row.Scan(&client.ID, &raw, &client.Name, &client.Created, &lastUsed); err != nil {
		return err
	}
	if lastUsed != nil {
		client.LastUsed = *lastUsed
	}
	return json.Unmarshal(raw, &client.RedirectURIs)
}

const oauthClientColumns = `client_id, redirect_uris, client_name, created_at, last_used_at`

// SaveOAuthClient stores a registered client. The table holds at most limit clients. At the
// limit it first removes up to 100 clients that no sign-in used and that were created before
// stale, oldest first; when none can be removed the result is ErrClientLimit and nothing is
// stored. A lock serialises two saves, so both cannot pass the count.
func (p *Postgres) SaveOAuthClient(ctx context.Context, client OAuthClient, limit int, stale time.Time) error {
	raw, err := json.Marshal(client.RedirectURIs)
	if err != nil {
		return err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('oauth_client'), 0)`); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM oauth_client`).Scan(&count); err != nil {
		return err
	}
	if count >= limit {
		tag, err := tx.Exec(ctx, `
DELETE FROM oauth_client WHERE client_id IN (
    SELECT client_id FROM oauth_client WHERE last_used_at IS NULL AND created_at < $1
    ORDER BY created_at LIMIT $2)`, stale, clientEvictBatch)
		if err != nil {
			return err
		}
		if count-int(tag.RowsAffected()) >= limit {
			return ErrClientLimit
		}
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO oauth_client (client_id, redirect_uris, client_name, created_at) VALUES ($1, $2, $3, $4)`,
		client.ID, raw, client.Name, client.Created); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// OAuthClientByID returns a registered client. ok is false when no client has the id.
func (p *Postgres) OAuthClientByID(ctx context.Context, id string) (OAuthClient, bool, error) {
	var client OAuthClient
	err := scanOAuthClient(p.pool.QueryRow(ctx, `SELECT `+oauthClientColumns+` FROM oauth_client WHERE client_id = $1`, id), &client)
	if errors.Is(err, pgx.ErrNoRows) {
		return OAuthClient{}, false, nil
	}
	if err != nil {
		return OAuthClient{}, false, err
	}
	return client, true, nil
}

// Connection is one client's authorization for one agent, made by a sign-in. ClientHost is
// the host the sign-in page named for the client. LastUsed is zero until a token was issued
// for it, and Revoked is zero while it is not revoked.
type Connection struct {
	ID         string    `json:"id"`
	Agent      string    `json:"agent"`
	ClientID   string    `json:"clientId"`
	ClientHost string    `json:"clientHost"`
	Created    time.Time `json:"createdAt"`
	LastUsed   time.Time `json:"lastUsedAt,omitzero"`
	Revoked    time.Time `json:"revokedAt,omitzero"`
}

// AuthCode is an authorization code by its SHA-256 hash, with the client, redirect URI, PKCE
// challenge, and resource it is bound to, and the connection it was issued for.
type AuthCode struct {
	Hash        []byte
	ClientID    string
	RedirectURI string
	Challenge   string
	Resource    string
	Agent       string
	Connection  string
	Expires     time.Time
}

// SignIn is a connection and its first authorization code, written together.
type SignIn struct {
	Connection Connection
	Code       AuthCode
}

const connectionColumns = `id, agent, client_id, client_host, created_at, last_used_at, revoked_at`

func scanConnection(row pgx.Row, conn *Connection) error {
	var lastUsed, revoked *time.Time
	if err := row.Scan(&conn.ID, &conn.Agent, &conn.ClientID, &conn.ClientHost, &conn.Created, &lastUsed, &revoked); err != nil {
		return err
	}
	if lastUsed != nil {
		conn.LastUsed = *lastUsed
	}
	if revoked != nil {
		conn.Revoked = *revoked
	}
	return nil
}

// saveSignIn writes a connection for agent and its authorization code, and marks a registered
// client used, inside tx. The agent in sign is ignored: both rows name agent.
func saveSignIn(ctx context.Context, tx pgx.Tx, agent string, sign SignIn) error {
	conn, code := sign.Connection, sign.Code
	if _, err := tx.Exec(ctx, `
INSERT INTO oauth_connection (id, agent, client_id, client_host, created_at) VALUES ($1, $2, $3, $4, $5)`,
		conn.ID, agent, conn.ClientID, conn.ClientHost, conn.Created); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO oauth_code (code_hash, client_id, redirect_uri, code_challenge, resource, agent, connection_id, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		code.Hash, code.ClientID, code.RedirectURI, code.Challenge, code.Resource, agent, conn.ID, code.Expires); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE oauth_client SET last_used_at = $2 WHERE client_id = $1`, conn.ClientID, conn.Created)
	return err
}

// ConnectionByID returns a connection, revoked or not. ok is false when no connection has the id.
func (p *Postgres) ConnectionByID(ctx context.Context, id string) (Connection, bool, error) {
	var conn Connection
	err := scanConnection(p.pool.QueryRow(ctx, `SELECT `+connectionColumns+` FROM oauth_connection WHERE id = $1`, id), &conn)
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, false, nil
	}
	if err != nil {
		return Connection{}, false, err
	}
	return conn, true, nil
}
