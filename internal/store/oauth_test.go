// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestPostgresOAuthClientsStayUnderTheLimit(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	save := func(id string, at time.Time, limit int) error {
		return db.SaveOAuthClient(ctx, OAuthClient{ID: id, RedirectURIs: []string{"https://claude.ai/cb"}, Name: "n", Created: at}, limit)
	}
	for i := range 3 {
		if err := save("c"+strconv.Itoa(i), start.Add(time.Duration(i)*time.Minute), 3); err != nil {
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
	kept := func(want map[string]bool) {
		t.Helper()
		for id, keep := range want {
			if _, ok, err := db.OAuthClientByID(ctx, id); err != nil || ok != keep {
				t.Errorf("%s kept %v err %v", id, ok, err)
			}
		}
		var count int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM oauth_client`).Scan(&count); err != nil || count != 3 {
			t.Errorf("%d clients err %v", count, err)
		}
	}
	// At the limit, the oldest client no sign-in used makes room, however young: c1 is two
	// minutes old. c0 is older but a sign-in used it.
	if _, err := db.pool.Exec(ctx, `UPDATE oauth_client SET last_used_at = $1 WHERE client_id = 'c0'`, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := save("c3", start.Add(3*time.Minute), 3); err != nil {
		t.Fatal(err)
	}
	kept(map[string]bool{"c0": true, "c1": false, "c2": true, "c3": true})
	// With every client used by a sign-in, a full table refuses and changes nothing.
	if _, err := db.pool.Exec(ctx, `UPDATE oauth_client SET last_used_at = $1`, start.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := save("c4", start.Add(5*time.Minute), 3); !errors.Is(err, ErrClientLimit) {
		t.Fatalf("full: %v", err)
	}
	kept(map[string]bool{"c0": true, "c2": true, "c3": true, "c4": false})
	// A table over the limit removes as many as bring it under, or refuses and removes none.
	if _, err := db.pool.Exec(ctx, `UPDATE oauth_client SET last_used_at = NULL WHERE client_id = 'c3'`); err != nil {
		t.Fatal(err)
	}
	if err := save("c5", start.Add(6*time.Minute), 2); !errors.Is(err, ErrClientLimit) {
		t.Fatalf("over the limit with one unused: %v", err)
	}
	kept(map[string]bool{"c0": true, "c2": true, "c3": true, "c5": false})
}

// TestPostgresOAuthClientSkipsAClientASignInHolds checks that a full table does not remove a
// client a sign-in is marking used, and that a sign-in whose client a full table removed
// writes nothing.
func TestPostgresOAuthClientSkipsAClientASignInHolds(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"oldest", "next"} {
		if err := db.SaveOAuthClient(ctx, OAuthClient{ID: id, RedirectURIs: []string{"https://claude.ai/cb"}, Created: at.Add(time.Duration(i) * time.Minute)}, 2); err != nil {
			t.Fatal(err)
		}
	}
	// A sign-in has marked the oldest client used but not committed yet.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE oauth_client SET last_used_at = $1 WHERE client_id = 'oldest'`, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "new", RedirectURIs: []string{"https://claude.ai/cb"}, Created: at.Add(time.Hour)}, 2); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"oldest": true, "next": false, "new": true} {
		if _, ok, err := db.OAuthClientByID(ctx, id); err != nil || ok != want {
			t.Errorf("%s kept %v err %v", id, ok, err)
		}
	}

	// A sign-in whose registered client is gone writes no agent, connection, or code. One whose
	// client is a metadata document URL has no row to find.
	if err := db.RotateConnectCode(ctx, keyHash("code"), at); err != nil {
		t.Fatal(err)
	}
	reg := func(agent, client string) Registration {
		return Registration{Agent: agent, CodeHash: keyHash("code"), GrantInbox: "*", GrantPermission: "inbox:create", At: at, SignIn: &SignIn{
			Connection: Connection{ID: "conn-" + agent, ClientID: client, ClientHost: "claude.ai", Created: at},
			Code:       AuthCode{Hash: keyHash("auth-" + agent), ClientID: client, RedirectURI: "https://claude.ai/cb", Challenge: "c", Resource: "r", Expires: at.Add(time.Minute)},
		}}
	}
	if err := db.RegisterAgent(ctx, reg("agent-gone", "next")); !errors.Is(err, ErrClientGone) {
		t.Fatalf("removed client: %v", err)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM registered_agent) + (SELECT count(*) FROM oauth_connection) + (SELECT count(*) FROM oauth_code) + (SELECT count(*) FROM access_grant)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a sign-in for a removed client wrote %d rows, err %v", rows, err)
	}
	if err := db.RegisterAgent(ctx, reg("agent-doc", "https://claude.ai/oauth/client.json")); err != nil {
		t.Fatalf("metadata document client: %v", err)
	}
}

// TestPostgresOAuthClientsAtTheLimitConcurrently registers from two stores on one database, as
// two inbaid processes would, from a few clients under the limit to past it. The table never
// holds more than the limit, no client a sign-in used is removed, and each save that found the
// table full removed a different client.
func TestPostgresOAuthClientsAtTheLimitConcurrently(t *testing.T) {
	first := openKeyDB(t)
	second, err := Open(context.Background(), os.Getenv("INBAI_TEST_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	ctx := context.Background()
	const limit, used, saves = 40, 30, 60
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for i := range limit - 5 {
		if err := first.SaveOAuthClient(ctx, OAuthClient{ID: "seed-" + strconv.Itoa(i), RedirectURIs: []string{"https://claude.ai/cb"}, Created: at.Add(time.Duration(i) * time.Second)}, limit); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.pool.Exec(ctx, `UPDATE oauth_client SET last_used_at = $1 WHERE client_id IN (SELECT client_id FROM oauth_client ORDER BY created_at LIMIT $2)`, at.Add(time.Hour), used); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	most := make(chan int, 1)
	go func() {
		highest := 0
		for {
			var count int
			if err := first.pool.QueryRow(ctx, `SELECT count(*) FROM oauth_client`).Scan(&count); err == nil && count > highest {
				highest = count
			}
			select {
			case <-done:
				most <- highest
				return
			default:
			}
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, saves)
	for i := range saves {
		db := first
		if i%2 == 1 {
			db = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- db.SaveOAuthClient(ctx, OAuthClient{ID: "new-" + strconv.Itoa(i), RedirectURIs: []string{"https://claude.ai/cb"}, Created: at.Add(2*time.Hour + time.Duration(i)*time.Millisecond)}, limit)
		}()
	}
	wg.Wait()
	close(done)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if highest := <-most; highest > limit {
		t.Fatalf("the table held %d clients, over the limit of %d", highest, limit)
	}
	var count, usedLeft int
	if err := first.pool.QueryRow(ctx, `SELECT count(*), count(last_used_at) FROM oauth_client`).Scan(&count, &usedLeft); err != nil {
		t.Fatal(err)
	}
	// The first five saves filled the table and every later one removed exactly one other
	// client: the count is the limit, and the used ones stayed.
	if count != limit || usedLeft != used {
		t.Fatalf("%d clients, %d used; want %d and %d", count, usedLeft, limit, used)
	}
}

func TestPostgresSignInWritesAConnectionAndACodeWithTheRegistration(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.RotateConnectCode(ctx, keyHash("code"), at); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "client", RedirectURIs: []string{"https://claude.ai/cb"}, Created: at}, 10); err != nil {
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
