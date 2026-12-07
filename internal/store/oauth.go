// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrClientLimit is returned by SaveOAuthClient when the table holds as many clients as the
// limit and every one of them was used by a sign-in.
var ErrClientLimit = errors.New("registered client limit reached")

// ErrClientGone is returned by RegisterAgent when its sign-in names a registered client whose
// row is gone: a full table removed it after the sign-in page read it. Nothing is written.
var ErrClientGone = errors.New("the registered client was removed")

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
// limit it first removes the oldest clients that no sign-in used, whatever their age, as many
// as make room for one; when that many cannot be removed the result is ErrClientLimit and
// nothing changes. A client no sign-in used is one whose last_used_at is NULL, as the hourly
// prune reads it.
//
// A lock serialises two saves, on one process or several, so both cannot pass the count. The
// clients removed are locked first and a client a sign-in holds is skipped, so a sign-in that
// is marking its client used either finishes first and keeps it, or finds it gone and writes
// nothing (ErrClientGone).
func (p *Postgres) SaveOAuthClient(ctx context.Context, client OAuthClient, limit int) error {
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
		need := count - limit + 1
		tag, err := tx.Exec(ctx, `
DELETE FROM oauth_client WHERE client_id IN (
    SELECT client_id FROM oauth_client WHERE last_used_at IS NULL
    ORDER BY created_at, client_id LIMIT $1 FOR UPDATE SKIP LOCKED)`, need)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < int64(need) {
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
// client used, inside tx. The agent in sign is ignored: both rows name agent. A client whose
// id is an https URL identifies itself with a metadata document and has no row; any other
// client must still have its row, or the result is ErrClientGone.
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
	tag, err := tx.Exec(ctx, `UPDATE oauth_client SET last_used_at = $2 WHERE client_id = $1`, conn.ClientID, conn.Created)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 && !strings.HasPrefix(conn.ClientID, "https://") {
		return ErrClientGone
	}
	return nil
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

// RefreshToken is a refresh token by its SHA-256 hash, issued for one connection.
type RefreshToken struct {
	Hash       []byte
	Connection string
	Issued     time.Time
	Expires    time.Time
}

// GrantAction is what RedeemCode and RotateRefresh do with the row they found.
type GrantAction int

const (
	// GrantRefuse changes nothing more. A code stays used.
	GrantRefuse GrantAction = iota
	// GrantIssue stores the next refresh token and marks the connection used. RotateRefresh
	// also marks the presented token replaced.
	GrantIssue
	// GrantRevoke revokes the connection and deletes its refresh tokens.
	GrantRevoke
)

// CodeState is an authorization code as RedeemCode found it, with its connection. Used is
// when the code was used before this call, zero on its first use. Connection is zero when
// the connection is gone. Suspended is whether the connection's agent is suspended.
type CodeState struct {
	Code       AuthCode
	Used       time.Time
	Connection Connection
	Suspended  bool
}

// RefreshState is a refresh token as RotateRefresh found it, with its connection. Recent is
// how many refresh tokens were issued for the connection in the minute before the call, counted
// while the connection is locked, so two calls cannot both see a count below a limit.
type RefreshState struct {
	Connection Connection
	Expires    time.Time
	Replaced   time.Time
	Suspended  bool
	Recent     int
}

// RedeemCode marks the authorization code with hash used, in the statement that reads it, and
// passes what it found to decide. The answer is carried out in the same transaction: on
// GrantIssue next is stored for the code's connection; on GrantRevoke the connection is
// revoked. found is false when no code has the hash; decide is not called then. The code
// stays used whatever decide answers. next.Issued is the time of the call.
func (p *Postgres) RedeemCode(ctx context.Context, hash []byte, next RefreshToken, decide func(CodeState) GrantAction) (state CodeState, action GrantAction, found bool, err error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return CodeState{}, GrantRefuse, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var used *time.Time
	code := &state.Code
	// The CTE locks the row, so a second redemption waits for the first and then reads the
	// used_at the first one wrote.
	err = tx.QueryRow(ctx, `
WITH found AS (SELECT code_hash, used_at FROM oauth_code WHERE code_hash = $1 FOR UPDATE)
UPDATE oauth_code AS code SET used_at = COALESCE(code.used_at, $2)
FROM found WHERE code.code_hash = found.code_hash
RETURNING code.code_hash, code.client_id, code.redirect_uri, code.code_challenge, code.resource, code.agent, code.connection_id, code.expires_at, found.used_at`,
		hash, next.Issued).Scan(&code.Hash, &code.ClientID, &code.RedirectURI, &code.Challenge, &code.Resource, &code.Agent, &code.Connection, &code.Expires, &used)
	if errors.Is(err, pgx.ErrNoRows) {
		return CodeState{}, GrantRefuse, false, nil
	}
	if err != nil {
		return CodeState{}, GrantRefuse, false, err
	}
	if used != nil {
		state.Used = *used
	}
	if state.Connection, state.Suspended, err = lockConnection(ctx, tx, code.Connection); err != nil {
		return CodeState{}, GrantRefuse, false, err
	}
	action = decide(state)
	if err := applyGrant(ctx, tx, action, code.Connection, nil, next); err != nil {
		return CodeState{}, GrantRefuse, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CodeState{}, GrantRefuse, false, err
	}
	return state, action, true, nil
}

// RotateRefresh finds the refresh token with hash and its connection, under a lock, and passes
// them to decide. On GrantIssue the token is marked replaced and next is stored for the same
// connection; on GrantRevoke the connection is revoked. found is false when no refresh token
// has the hash; decide is not called then. next.Issued is the time of the call.
//
// Locks are taken in one order everywhere: the connection, then its refresh tokens. The token
// is first read without a lock to learn its connection, the connection is locked, and the token
// is read again under a lock. RevokeConnection and RedeemCode lock the connection before any
// refresh token too, so neither can wait for a token this holds while holding its connection.
func (p *Postgres) RotateRefresh(ctx context.Context, hash []byte, next RefreshToken, decide func(RefreshState) GrantAction) (state RefreshState, action GrantAction, found bool, err error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var connection string
	err = tx.QueryRow(ctx, `SELECT connection_id FROM oauth_refresh WHERE token_hash = $1`, hash).Scan(&connection)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefreshState{}, GrantRefuse, false, nil
	}
	if err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	if state.Connection, state.Suspended, err = lockConnection(ctx, tx, connection); err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	// A revocation between the two reads deleted the token: it is not found.
	var replaced *time.Time
	err = tx.QueryRow(ctx, `SELECT expires_at, replaced_at FROM oauth_refresh WHERE token_hash = $1 AND connection_id = $2 FOR UPDATE`, hash, connection).
		Scan(&state.Expires, &replaced)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefreshState{}, GrantRefuse, false, nil
	}
	if err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	if replaced != nil {
		state.Replaced = *replaced
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FROM oauth_refresh WHERE connection_id = $1 AND issued_at > $2`, connection, next.Issued.Add(-time.Minute)).
		Scan(&state.Recent)
	if err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	action = decide(state)
	if err := applyGrant(ctx, tx, action, connection, hash, next); err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RefreshState{}, GrantRefuse, false, err
	}
	return state, action, true, nil
}

// lockConnection reads a connection under a lock, and whether its agent is suspended. A
// connection that is gone is the zero Connection.
func lockConnection(ctx context.Context, tx pgx.Tx, id string) (Connection, bool, error) {
	var conn Connection
	var suspended bool
	var lastUsed, revoked *time.Time
	err := tx.QueryRow(ctx, `
SELECT c.id, c.agent, c.client_id, c.client_host, c.created_at, c.last_used_at, c.revoked_at,
       EXISTS (SELECT 1 FROM agent_suspension AS s WHERE s.agent = c.agent)
FROM oauth_connection AS c WHERE c.id = $1 FOR UPDATE OF c`, id).
		Scan(&conn.ID, &conn.Agent, &conn.ClientID, &conn.ClientHost, &conn.Created, &lastUsed, &revoked, &suspended)
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, false, nil
	}
	if err != nil {
		return Connection{}, false, err
	}
	if lastUsed != nil {
		conn.LastUsed = *lastUsed
	}
	if revoked != nil {
		conn.Revoked = *revoked
	}
	return conn, suspended, nil
}

// applyGrant carries out a GrantAction for connection. replaced is the refresh token the
// request presented, or nil for a code. next.Issued is the time of the action.
func applyGrant(ctx context.Context, tx pgx.Tx, action GrantAction, connection string, replaced []byte, next RefreshToken) error {
	switch action {
	case GrantIssue:
		if replaced != nil {
			if _, err := tx.Exec(ctx, `UPDATE oauth_refresh SET replaced_at = $2 WHERE token_hash = $1`, replaced, next.Issued); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO oauth_refresh (token_hash, connection_id, issued_at, expires_at) VALUES ($1, $2, $3, $4)`,
			next.Hash, connection, next.Issued, next.Expires); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE oauth_connection SET last_used_at = $2 WHERE id = $1`, connection, next.Issued)
		return err
	case GrantRevoke:
		_, err := revokeConnection(ctx, tx, connection, next.Issued)
		return err
	}
	return nil
}

// revokeConnection sets revoked_at on a connection that is not revoked and deletes its
// refresh tokens. changed is false when the connection was already revoked or is gone.
func revokeConnection(ctx context.Context, tx pgx.Tx, id string, at time.Time) (changed bool, err error) {
	tag, err := tx.Exec(ctx, `UPDATE oauth_connection SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL`, id, at)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM oauth_refresh WHERE connection_id = $1`, id); err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ConnectionActive reports, in one query, whether the connection exists for agent, is not
// revoked, and its agent is not suspended.
func (p *Postgres) ConnectionActive(ctx context.Context, id, agent string) (bool, error) {
	var active bool
	err := p.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM oauth_connection AS c
    WHERE c.id = $1 AND c.agent = $2 AND c.revoked_at IS NULL
      AND NOT EXISTS (SELECT 1 FROM agent_suspension AS s WHERE s.agent = c.agent))`, id, agent).Scan(&active)
	return active, err
}

// Connections returns up to limit connections with an id after after, in id order, revoked
// ones included. agent, when not empty, keeps the connections of that agent only.
func (p *Postgres) Connections(ctx context.Context, agent, after string, limit int) ([]Connection, error) {
	rows, err := p.pool.Query(ctx, `
SELECT `+connectionColumns+` FROM oauth_connection
WHERE ($1 = '' OR agent = $1) AND id > $2
ORDER BY id LIMIT $3`, agent, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Connection, error) {
		var conn Connection
		err := scanConnection(row, &conn)
		return conn, err
	})
}

// RevokeConnection revokes a connection at at and deletes its refresh tokens, so its next
// refresh and its next access token are refused. found is false when no connection has the
// id. A connection that is already revoked is found and keeps its first revocation time.
func (p *Postgres) RevokeConnection(ctx context.Context, id string, at time.Time) (conn Connection, found bool, err error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return Connection{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := revokeConnection(ctx, tx, id, at); err != nil {
		return Connection{}, false, err
	}
	err = scanConnection(tx.QueryRow(ctx, `SELECT `+connectionColumns+` FROM oauth_connection WHERE id = $1`, id), &conn)
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, false, nil
	}
	if err != nil {
		return Connection{}, false, err
	}
	return conn, true, tx.Commit(ctx)
}

// readSignIn adds the registered clients and the connections to a backup. Authorization codes
// and refresh tokens stay out of it.
func readSignIn(ctx context.Context, tx pgx.Tx, snap *Snapshot) error {
	rows, err := tx.Query(ctx, `SELECT `+oauthClientColumns+` FROM oauth_client ORDER BY client_id`)
	if err != nil {
		return err
	}
	clients, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OAuthClient, error) {
		var client OAuthClient
		err := scanOAuthClient(row, &client)
		return client, err
	})
	if err != nil {
		return err
	}
	snap.OAuthClients = append(snap.OAuthClients, clients...)
	rows, err = tx.Query(ctx, `SELECT `+connectionColumns+` FROM oauth_connection ORDER BY id`)
	if err != nil {
		return err
	}
	conns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Connection, error) {
		var conn Connection
		err := scanConnection(row, &conn)
		return conn, err
	})
	if err != nil {
		return err
	}
	snap.Connections = append(snap.Connections, conns...)
	return nil
}

// writeSignIn restores the registered clients and the connections, which writeGrants emptied
// with the other credentials.
func writeSignIn(ctx context.Context, tx pgx.Tx, snap Snapshot) error {
	for _, client := range snap.OAuthClients {
		raw, err := json.Marshal(client.RedirectURIs)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO oauth_client (client_id, redirect_uris, client_name, created_at, last_used_at) VALUES ($1, $2, $3, $4, $5)`,
			client.ID, raw, client.Name, client.Created, optionalTime(client.LastUsed)); err != nil {
			return err
		}
	}
	for _, conn := range snap.Connections {
		if _, err := tx.Exec(ctx, `INSERT INTO oauth_connection (`+connectionColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			conn.ID, conn.Agent, conn.ClientID, conn.ClientHost, conn.Created, optionalTime(conn.LastUsed), optionalTime(conn.Revoked)); err != nil {
			return err
		}
	}
	return nil
}

// optionalTime is nil for the zero time, so the column stays NULL.
func optionalTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}
