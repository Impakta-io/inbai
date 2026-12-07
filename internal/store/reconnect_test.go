// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func reconnectKey(id string, at time.Time) ReconnectUse {
	return ReconnectUse{Key: &AgentKey{ID: id, Label: "again", Created: at}, KeyHash: keyHash(id), KeyLimit: 10}
}

func TestPostgresReconnectCodeIsUsedOnceUnderConcurrency(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "k0", Agent: "agent-a", Created: at}, keyHash("k0"), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.IssueReconnectCode(ctx, "agent-a", keyHash("code"), at.Add(15*time.Minute), "operator", "agent.reconnect.issue"); err != nil {
		t.Fatal(err)
	}
	// The sign-ins below name a registered client, which must have its row.
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "c", RedirectURIs: []string{"https://claude.ai/cb"}, Created: at}, 10); err != nil {
		t.Fatal(err)
	}
	const n = 16
	start := make(chan struct{})
	type result struct {
		agent string
		err   error
	}
	results := make(chan result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			use := reconnectKey("k"+strings.Repeat("x", i+1), at)
			if i%2 == 1 {
				use = ReconnectUse{SignIn: &SignIn{
					Connection: Connection{ID: "conn-" + strings.Repeat("x", i), ClientID: "c", ClientHost: "h", Created: at},
					Code:       AuthCode{Hash: keyHash("auth" + strings.Repeat("x", i)), ClientID: "c", RedirectURI: "r", Challenge: "x", Resource: "m", Expires: at.Add(time.Minute)},
				}}
			}
			use.Hash, use.At = keyHash("code"), at
			<-start
			agent, err := db.UseReconnectCode(ctx, use)
			results <- result{agent, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	ok := 0
	for got := range results {
		switch {
		case got.err == nil && got.agent == "agent-a":
			ok++
		case errors.Is(got.err, ErrReconnectRefused):
		default:
			t.Fatalf("use %+v", got)
		}
	}
	var keys, conns int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_key), (SELECT count(*) FROM oauth_connection)`).Scan(&keys, &conns); err != nil {
		t.Fatal(err)
	}
	if ok != 1 || keys+conns != 2 {
		t.Fatalf("%d uses succeeded, %d keys and %d connections", ok, keys, conns)
	}
}

func TestPostgresReconnectCodeRefusals(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	issue := func(agent, code string) error {
		return db.IssueReconnectCode(ctx, agent, keyHash(code), at.Add(15*time.Minute), "operator", "agent.reconnect.issue")
	}
	use := func(code string, when time.Time) (string, error) {
		u := reconnectKey("key-"+code+when.String(), when)
		u.Hash, u.At = keyHash(code), when
		return db.UseReconnectCode(ctx, u)
	}
	if err := issue("agent-a", "one"); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("unknown agent: %v", err)
	}
	if err := db.SaveClient(ctx, "op", "boss", keyHash("s"), true); err != nil {
		t.Fatal(err)
	}
	if err := issue("boss", "one"); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("an operator credential's agent: %v", err)
	}
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "k0", Agent: "agent-a", Created: at}, keyHash("k0"), 10); err != nil {
		t.Fatal(err)
	}
	if err := issue("agent-a", "one"); err != nil {
		t.Fatal(err)
	}
	// A second code replaces the first.
	if err := issue("agent-a", "two"); err != nil {
		t.Fatal(err)
	}
	if _, err := use("one", at); !errors.Is(err, ErrReconnectRefused) {
		t.Fatalf("replaced: %v", err)
	}
	if _, err := use("two", at.Add(15*time.Minute)); !errors.Is(err, ErrReconnectRefused) {
		t.Fatalf("expired: %v", err)
	}
	if err := db.SuspendAgent(ctx, "agent-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := use("two", at); !errors.Is(err, ErrReconnectRefused) {
		t.Fatalf("suspended at use: %v", err)
	}
	if err := issue("agent-a", "three"); !errors.Is(err, ErrAgentSuspended) {
		t.Fatalf("suspended at issue: %v", err)
	}
	if err := db.ResumeAgent(ctx, "agent-a"); err != nil {
		t.Fatal(err)
	}
	if agent, err := use("two", at); err != nil || agent != "agent-a" {
		t.Fatalf("use %q %v", agent, err)
	}
	if _, err := use("two", at); !errors.Is(err, ErrReconnectRefused) {
		t.Fatalf("used twice: %v", err)
	}
	var audits int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action = 'agent.reconnect.issue' AND actor = 'operator' AND target = 'agent-a'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("issue audit rows %d %v", audits, err)
	}
}

func TestPostgresReconnectKeepsTheCodeWhenTheKeyLimitIsReached(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "k0", Agent: "agent-a", Created: at}, keyHash("k0"), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.IssueReconnectCode(ctx, "agent-a", keyHash("code"), at.Add(time.Minute), "operator", "agent.reconnect.issue"); err != nil {
		t.Fatal(err)
	}
	use := reconnectKey("k1", at)
	use.Hash, use.At, use.KeyLimit = keyHash("code"), at, 1
	if _, err := db.UseReconnectCode(ctx, use); !errors.Is(err, ErrKeyLimit) {
		t.Fatalf("at the limit: %v", err)
	}
	use.KeyLimit = 2
	if agent, err := db.UseReconnectCode(ctx, use); err != nil || agent != "agent-a" {
		t.Fatalf("the code did not stay unused: %q %v", agent, err)
	}
	key, found, err := db.AgentKeyByHash(ctx, keyHash("k1"))
	if err != nil || !found || key.Agent != "agent-a" {
		t.Fatalf("key %+v %v %v", key, found, err)
	}
}

func TestPostgresPrunesAndRestoresNoReconnectCode(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, agent := range []string{"agent-a", "agent-b", "agent-c"} {
		if err := db.SaveAgentKey(ctx, AgentKey{ID: "k-" + agent, Agent: agent, Created: at}, keyHash("k-"+agent), 10); err != nil {
			t.Fatal(err)
		}
	}
	codes := func() int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM reconnect_code`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// a expires at 12:15, b at 12:30 and is used, c at 12:30 and stays.
	for agent, expires := range map[string]time.Time{"agent-a": at.Add(15 * time.Minute), "agent-b": at.Add(30 * time.Minute), "agent-c": at.Add(30 * time.Minute)} {
		if err := db.IssueReconnectCode(ctx, agent, keyHash("code-"+agent), expires, "operator", "agent.reconnect.issue"); err != nil {
			t.Fatal(err)
		}
	}
	use := reconnectKey("k-b2", at)
	use.Hash, use.At = keyHash("code-agent-b"), at
	if _, err := db.UseReconnectCode(ctx, use); err != nil {
		t.Fatal(err)
	}
	got, err := db.Prune(ctx, at.Add(20*time.Minute), Retention{})
	if err != nil || got.SignIn != 2 || codes() != 1 {
		t.Fatalf("prune %+v err %v, %d codes left", got, err, codes())
	}

	snap, err := db.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Encode(snap)
	if err != nil {
		t.Fatal(err)
	}
	if live := base64.StdEncoding.EncodeToString(keyHash("code-agent-c")); strings.Contains(string(raw), live) {
		t.Fatalf("the backup holds a reconnect code: %s", raw)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	// A code on the server at the restore is deleted with the credentials it would add to.
	if _, err := db.pool.Exec(ctx, `INSERT INTO reconnect_code (code_hash, agent, expires_at) VALUES ($1, 'agent-c', $2)`, keyHash("live"), at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.Import(ctx, decoded); err != nil {
		t.Fatal(err)
	}
	if codes() != 0 {
		t.Fatal("a reconnect code survived the restore")
	}
}
