// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

func TestPostgresOAuthClientsStayUnderTheLimit(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	save := func(id string, at time.Time) error {
		return db.SaveOAuthClient(ctx, OAuthClient{ID: id, RedirectURIs: []string{"https://claude.ai/cb"}, Name: "n", Created: at}, 3, start.Add(time.Hour))
	}
	for i := range 3 {
		if err := save("c"+strconv.Itoa(i), start.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := db.OAuthClientByID(ctx, "c1")
	if err != nil || !ok || got.Name != "n" || len(got.RedirectURIs) != 1 || !got.Created.Equal(start.Add(time.Minute)) || !got.LastUsed.IsZero() {
		t.Fatalf("client %+v ok %v err %v", got, ok, err)
	}
	if _, ok, err := db.OAuthClientByID(ctx, "missing"); err != nil || ok {
		t.Fatalf("missing ok %v err %v", ok, err)
	}
	// At the limit, the clients no sign-in used that are older than stale make room.
	if _, err := db.pool.Exec(ctx, `UPDATE oauth_client SET last_used_at = now() WHERE client_id = 'c0'`); err != nil {
		t.Fatal(err)
	}
	if err := save("c3", start.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"c0": true, "c1": false, "c2": false, "c3": true} {
		if _, ok, err := db.OAuthClientByID(ctx, id); err != nil || ok != want {
			t.Errorf("%s kept %v err %v", id, ok, err)
		}
	}
	// With nothing to remove, a full table refuses.
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "c4", RedirectURIs: []string{"https://claude.ai/cb"}, Created: start}, 2, start); !errors.Is(err, ErrClientLimit) {
		t.Fatalf("full: %v", err)
	}
}

func TestPostgresSignInWritesAConnectionAndACodeWithTheRegistration(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.RotateConnectCode(ctx, keyHash("code"), at); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "client", RedirectURIs: []string{"https://claude.ai/cb"}, Created: at}, 10, at); err != nil {
		t.Fatal(err)
	}
	sign := &SignIn{
		Connection: Connection{ID: "conn-a", ClientID: "client", ClientHost: "claude.ai", Created: at},
		Code:       AuthCode{Hash: keyHash("auth"), ClientID: "client", RedirectURI: "https://claude.ai/cb", Challenge: "c", Resource: "r", Expires: at.Add(time.Minute)},
	}
	reg := Registration{Agent: "agent-a", CodeHash: keyHash("code"), GrantInbox: "*", GrantPermission: "inbox:create", At: at, SignIn: sign}
	if err := db.RegisterAgent(ctx, reg); err != nil {
		t.Fatal(err)
	}
	conn, ok, err := db.ConnectionByID(ctx, "conn-a")
	if err != nil || !ok || conn.Agent != "agent-a" || conn.ClientHost != "claude.ai" {
		t.Fatalf("connection %+v ok %v err %v", conn, ok, err)
	}
	if client, _, err := db.OAuthClientByID(ctx, "client"); err != nil || !client.LastUsed.Equal(at) {
		t.Fatalf("client not marked used: %+v err %v", client, err)
	}
	// A second registration whose connection id is taken writes nothing at all.
	reg.Agent = "agent-b"
	sign.Code.Hash = keyHash("auth-2")
	if err := db.RegisterAgent(ctx, reg); err == nil {
		t.Fatal("a duplicate connection id was stored")
	}
	if _, ok, err := db.RegisteredAgent(ctx, "agent-b"); err != nil || ok {
		t.Fatalf("the registration stayed after its connection failed: %v %v", ok, err)
	}
	// An agent that only a connection names exists, so it can be suspended.
	if _, err := db.pool.Exec(ctx, `INSERT INTO oauth_connection (id, agent, client_id, client_host) VALUES ('conn-c', 'only-conn', 'client', 'claude.ai')`); err != nil {
		t.Fatal(err)
	}
	if exists, err := db.AgentExists(ctx, "only-conn"); err != nil || !exists {
		t.Fatalf("a connection does not make an agent exist: %v %v", exists, err)
	}
}
