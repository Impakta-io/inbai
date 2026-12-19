// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

// TestAgentKeyAgainstPostgres runs a key through the real store: issue, use, list,
// suspend the key-only agent, resume, and revoke, each seen on the next request.
func TestAgentKeyAgainstPostgres(t *testing.T) {
	dsn := os.Getenv("INBAI_TEST_DATABASE")
	if dsn == "" {
		t.Skip("INBAI_TEST_DATABASE is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(424242)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(424242)`)
		_ = conn.Close(context.Background())
	})
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := conn.Exec(ctx, `TRUNCATE agent_key, agent_credential, agent_suspension, access_grant, audit_event`); err != nil {
		t.Fatal(err)
	}

	srv, mail := keyServer(t, db, nil)
	key := issueKey(t, srv.URL, "kai", "ci")
	grantRead(t, srv.URL, "kai", "inbox-a")
	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK {
		t.Fatalf("key %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-b/messages"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("other inbox %d", res.StatusCode)
	}
	list := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/agents/kai/keys"))
	if !strings.Contains(list, `"lastUsedAt"`) || strings.Contains(list, key.Key) {
		t.Fatalf("list %s", list)
	}
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/kai/suspend", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("suspend a key-only agent %d %s", res.StatusCode, readBody(t, res))
	}
	mail.listed = false
	if res := agentJSON(t, srv.URL, key.Key, http.MethodPost, "/mcp", mcpListOf("inbox-a")); res.StatusCode != http.StatusUnauthorized || mail.listed {
		t.Fatalf("suspended key on mcp %d", res.StatusCode)
	}
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/kai/resume", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("resume %d", res.StatusCode)
	}
	if res := agentJSON(t, srv.URL, key.Key, http.MethodDelete, "/v1/keys/current", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke current %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key %d", res.StatusCode)
	}
}
