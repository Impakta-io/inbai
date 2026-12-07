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
