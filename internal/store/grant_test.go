// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"strconv"
	"sync"
	"testing"
	"time"
)

// signedIn stores a client when there is none, and a registration with a sign-in for agent
// through connection. It returns the authorization code hash.
func signedIn(t *testing.T, db *Postgres, agent, connection string, at time.Time) []byte {
	t.Helper()
	ctx := context.Background()
	_, ok, err := db.OAuthClientByID(ctx, "client")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		if err := db.RotateConnectCode(ctx, keyHash("code"), at); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "client", RedirectURIs: []string{"https://claude.ai/cb"}, Created: at}, 10, at); err != nil {
			t.Fatal(err)
		}
	}
	hash := keyHash("auth " + connection)
	sign := &SignIn{
		Connection: Connection{ID: connection, ClientID: "client", ClientHost: "claude.ai", Created: at},
		Code:       AuthCode{Hash: hash, ClientID: "client", RedirectURI: "https://claude.ai/cb", Challenge: "c", Resource: "r", Expires: at.Add(time.Minute)},
	}
	if err := db.RegisterAgent(ctx, Registration{Agent: agent, CodeHash: keyHash("code"), GrantInbox: "*", GrantPermission: "inbox:create", At: at, SignIn: sign}); err != nil {
		t.Fatal(err)
	}
	return hash
}

func refreshAt(name string, at time.Time) RefreshToken {
	return RefreshToken{Hash: keyHash(name), Issued: at, Expires: at.Add(24 * time.Hour)}
}

func always(action GrantAction) func(CodeState) GrantAction {
	return func(CodeState) GrantAction { return action }
}

func rotateAlways(action GrantAction) func(RefreshState) GrantAction {
	return func(RefreshState) GrantAction { return action }
}

func TestPostgresRedeemCodeMarksItUsedOnce(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	hash := signedIn(t, db, "agent-a", "conn-a", at)
	var seen CodeState
	state, action, found, err := db.RedeemCode(ctx, hash, refreshAt("r1", at), func(s CodeState) GrantAction { seen = s; return GrantIssue })
	if err != nil || !found || action != GrantIssue {
		t.Fatalf("found %v action %v err %v", found, action, err)
	}
	if !seen.Used.IsZero() || seen.Code.Agent != "agent-a" || seen.Code.Connection != "conn-a" || seen.Connection.Agent != "agent-a" || seen.Suspended ||
		!bytes.Equal(state.Code.Hash, hash) || !state.Code.Expires.Equal(at.Add(time.Minute)) {
		t.Fatalf("state %+v", seen)
	}
	conn, _, err := db.ConnectionByID(ctx, "conn-a")
	if err != nil || !conn.LastUsed.Equal(at) {
		t.Fatalf("connection %+v err %v", conn, err)
	}
	// The second redemption sees the first one's time.
	later := at.Add(time.Second)
	state, _, found, err = db.RedeemCode(ctx, hash, refreshAt("r2", later), always(GrantRefuse))
	if err != nil || !found || !state.Used.Equal(at) {
		t.Fatalf("second: %+v found %v err %v", state, found, err)
	}
	// A refused redemption stores no token; a revoking one revokes and deletes the tokens.
	if _, _, found, err := db.RotateRefresh(ctx, keyHash("r2"), refreshAt("r3", later), rotateAlways(GrantRefuse)); err != nil || found {
		t.Fatalf("a refused redemption stored a token: %v %v", found, err)
	}
	if _, _, _, err := db.RedeemCode(ctx, hash, refreshAt("r4", later), always(GrantRevoke)); err != nil {
		t.Fatal(err)
	}
	conn, _, err = db.ConnectionByID(ctx, "conn-a")
	if err != nil || !conn.Revoked.Equal(later) {
		t.Fatalf("not revoked: %+v err %v", conn, err)
	}
	if _, _, found, err := db.RotateRefresh(ctx, keyHash("r1"), refreshAt("r5", later), rotateAlways(GrantIssue)); err != nil || found {
		t.Fatalf("the revoked connection kept its refresh token: %v %v", found, err)
	}
	if _, _, found, err := db.RedeemCode(ctx, keyHash("unknown"), refreshAt("r6", later), always(GrantIssue)); err != nil || found {
		t.Fatalf("unknown code found %v err %v", found, err)
	}
}

func TestPostgresRedeemCodeConcurrentlyHasOneFirstUse(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	hash := signedIn(t, db, "agent-a", "conn-a", at)
	const tries = 8
	var mu sync.Mutex
	first := 0
	var wg sync.WaitGroup
	for i := range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, err := db.RedeemCode(ctx, hash, refreshAt("r"+strconv.Itoa(i), at), func(s CodeState) GrantAction {
				if !s.Used.IsZero() {
					return GrantRefuse
				}
				mu.Lock()
				first++
				mu.Unlock()
				return GrantIssue
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if first != 1 {
		t.Fatalf("%d redemptions saw an unused code", first)
	}
}

func TestPostgresRotateRefresh(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	hash := signedIn(t, db, "agent-a", "conn-a", at)
	if _, _, _, err := db.RedeemCode(ctx, hash, refreshAt("r1", at), always(GrantIssue)); err != nil {
		t.Fatal(err)
	}
	later := at.Add(time.Hour)
	var seen RefreshState
	_, action, found, err := db.RotateRefresh(ctx, keyHash("r1"), refreshAt("r2", later), func(s RefreshState) GrantAction { seen = s; return GrantIssue })
	if err != nil || !found || action != GrantIssue {
		t.Fatalf("rotate found %v action %v err %v", found, action, err)
	}
	if !seen.Replaced.IsZero() || !seen.Expires.Equal(at.Add(24*time.Hour)) || seen.Connection.ID != "conn-a" || seen.Connection.ClientID != "client" || seen.Suspended {
		t.Fatalf("state %+v", seen)
	}
	state, _, _, err := db.RotateRefresh(ctx, keyHash("r1"), refreshAt("r3", later), rotateAlways(GrantRefuse))
	if err != nil || !state.Replaced.Equal(later) {
		t.Fatalf("replaced token %+v err %v", state, err)
	}
	if err := db.SuspendAgent(ctx, "agent-a"); err != nil {
		t.Fatal(err)
	}
	state, _, found, err = db.RotateRefresh(ctx, keyHash("r2"), refreshAt("r4", later), rotateAlways(GrantRefuse))
	if err != nil || !found || !state.Suspended || !state.Replaced.IsZero() {
		t.Fatalf("suspended state %+v err %v", state, err)
	}
	if active, err := db.ConnectionActive(ctx, "conn-a", "agent-a"); err != nil || active {
		t.Fatalf("a suspended agent's connection is active: %v", err)
	}
	if err := db.ResumeAgent(ctx, "agent-a"); err != nil {
		t.Fatal(err)
	}
	if active, err := db.ConnectionActive(ctx, "conn-a", "agent-a"); err != nil || !active {
		t.Fatalf("active %v err %v", active, err)
	}
	if active, err := db.ConnectionActive(ctx, "conn-a", "agent-b"); err != nil || active {
		t.Fatalf("another agent's connection is active: %v", err)
	}
	if _, _, _, err := db.RotateRefresh(ctx, keyHash("r1"), refreshAt("r5", later), rotateAlways(GrantRevoke)); err != nil {
		t.Fatal(err)
	}
	if active, err := db.ConnectionActive(ctx, "conn-a", "agent-a"); err != nil || active {
		t.Fatalf("a revoked connection is active: %v", err)
	}
	var tokens int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM oauth_refresh`).Scan(&tokens); err != nil || tokens != 0 {
		t.Fatalf("%d refresh tokens survived the revocation, err %v", tokens, err)
	}
}

func TestPostgresListAndRevokeConnections(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	signedIn(t, db, "agent-a", "conn-a", at)
	signedIn(t, db, "agent-b", "conn-b", at)
	signedIn(t, db, "agent-c", "conn-c", at)
	page, err := db.Connections(ctx, "", "", 2)
	if err != nil || len(page) != 2 || page[0].ID != "conn-a" || page[1].ID != "conn-b" {
		t.Fatalf("page %+v err %v", page, err)
	}
	page, err = db.Connections(ctx, "", "conn-b", 2)
	if err != nil || len(page) != 1 || page[0].ID != "conn-c" {
		t.Fatalf("next page %+v err %v", page, err)
	}
	page, err = db.Connections(ctx, "agent-b", "", 10)
	if err != nil || len(page) != 1 || page[0].ID != "conn-b" || page[0].ClientHost != "claude.ai" {
		t.Fatalf("agent-b %+v err %v", page, err)
	}
	conn, found, err := db.RevokeConnection(ctx, "conn-b", at.Add(time.Hour))
	if err != nil || !found || !conn.Revoked.Equal(at.Add(time.Hour)) {
		t.Fatalf("revoke %+v found %v err %v", conn, found, err)
	}
	conn, found, err = db.RevokeConnection(ctx, "conn-b", at.Add(2*time.Hour))
	if err != nil || !found || !conn.Revoked.Equal(at.Add(time.Hour)) {
		t.Fatalf("second revoke %+v found %v err %v", conn, found, err)
	}
	if _, found, err := db.RevokeConnection(ctx, "conn-x", at); err != nil || found {
		t.Fatalf("unknown found %v err %v", found, err)
	}
}

func TestPostgresPrunesSignInRows(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	codeA := signedIn(t, db, "agent-a", "conn-a", at)
	signedIn(t, db, "agent-b", "conn-b", at)
	if _, _, _, err := db.RedeemCode(ctx, codeA, RefreshToken{Hash: keyHash("r1"), Issued: at, Expires: at.Add(30 * 24 * time.Hour)}, always(GrantIssue)); err != nil {
		t.Fatal(err)
	}
	// r1 lives 30 days; r2 replaces it at once and lives 24 hours.
	if _, _, _, err := db.RotateRefresh(ctx, keyHash("r1"), refreshAt("r2", at), rotateAlways(GrantIssue)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RevokeConnection(ctx, "conn-b", at); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "never-used", RedirectURIs: []string{"https://x.example/cb"}, Created: at}, 10, at); err != nil {
		t.Fatal(err)
	}
	count := func(query string) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// An hour past their expiry both codes go; the rest stays.
	if _, err := db.Prune(ctx, at.Add(time.Hour+2*time.Minute), Retention{}); err != nil {
		t.Fatal(err)
	}
	if count(`SELECT count(*) FROM oauth_code`) != 0 || count(`SELECT count(*) FROM oauth_refresh`) != 2 || count(`SELECT count(*) FROM oauth_client`) != 2 {
		t.Fatal("the first prune removed the wrong rows")
	}
	// After a day the unused client and the expired refresh token go.
	if _, err := db.Prune(ctx, at.Add(25*time.Hour), Retention{}); err != nil {
		t.Fatal(err)
	}
	if count(`SELECT count(*) FROM oauth_refresh`) != 1 || count(`SELECT count(*) FROM oauth_client WHERE client_id = 'never-used'`) != 0 {
		t.Fatalf("the day prune removed the wrong rows: %d refresh, %d clients", count(`SELECT count(*) FROM oauth_refresh`), count(`SELECT count(*) FROM oauth_client`))
	}
	// Seven days after its replacement the replaced token goes.
	if _, err := db.Prune(ctx, at.Add(8*24*time.Hour), Retention{}); err != nil {
		t.Fatal(err)
	}
	if count(`SELECT count(*) FROM oauth_refresh`) != 0 || count(`SELECT count(*) FROM oauth_connection`) != 2 {
		t.Fatal("the week prune removed the wrong rows")
	}
	// 30 days after its revocation the revoked connection goes; the client keeps its live one.
	got, err := db.Prune(ctx, at.Add(31*24*time.Hour), Retention{})
	if err != nil || got.SignIn != 1 {
		t.Fatalf("pruned %+v err %v", got, err)
	}
	if count(`SELECT count(*) FROM oauth_connection`) != 1 || count(`SELECT count(*) FROM oauth_client`) != 1 {
		t.Fatal("the month prune removed the wrong rows")
	}
	// A client whose connections are all revoked goes 30 days after its last sign-in.
	if _, _, err := db.RevokeConnection(ctx, "conn-a", at.Add(31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Prune(ctx, at.Add(32*24*time.Hour), Retention{}); err != nil {
		t.Fatal(err)
	}
	if count(`SELECT count(*) FROM oauth_client`) != 0 {
		t.Fatal("an idle client stayed")
	}
}

func TestPostgresBackupKeepsClientsAndConnectionsAndDropsSecrets(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	code := signedIn(t, db, "agent-a", "conn-a", at)
	signedIn(t, db, "agent-b", "conn-b", at)
	if _, _, _, err := db.RedeemCode(ctx, code, refreshAt("r1", at), always(GrantIssue)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RevokeConnection(ctx, "conn-b", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	snap, err := db.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.OAuthClients) != 1 || len(snap.Connections) != 2 {
		t.Fatalf("backup has %d clients and %d connections", len(snap.OAuthClients), len(snap.Connections))
	}
	raw, err := Encode(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range [][]byte{keyHash("r1"), code} {
		for _, form := range [][]byte{secret, []byte(strconv.Quote(string(secret)))} {
			if bytes.Contains(raw, form) {
				t.Fatal("the backup holds a code or a refresh token hash")
			}
		}
	}
	if err := reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Rows written after the backup are removed by the restore.
	signedIn(t, db, "agent-c", "conn-c", at)
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Import(ctx, decoded); err != nil {
		t.Fatal(err)
	}
	client, ok, err := db.OAuthClientByID(ctx, "client")
	if err != nil || !ok || client.RedirectURIs[0] != "https://claude.ai/cb" || !client.LastUsed.Equal(at) {
		t.Fatalf("client %+v ok %v err %v", client, ok, err)
	}
	a, _, err := db.ConnectionByID(ctx, "conn-a")
	if err != nil || a.Agent != "agent-a" || !a.LastUsed.Equal(at) || !a.Revoked.IsZero() {
		t.Fatalf("conn-a %+v err %v", a, err)
	}
	b, _, err := db.ConnectionByID(ctx, "conn-b")
	if err != nil || !b.Revoked.Equal(at.Add(time.Minute)) {
		t.Fatalf("conn-b %+v err %v", b, err)
	}
	if _, ok, err := db.ConnectionByID(ctx, "conn-c"); err != nil || ok {
		t.Fatalf("a connection made after the backup stayed: %v %v", ok, err)
	}
	var codes, tokens int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM oauth_code), (SELECT count(*) FROM oauth_refresh)`).Scan(&codes, &tokens); err != nil {
		t.Fatal(err)
	}
	if codes != 0 || tokens != 0 {
		t.Fatalf("the restore left %d codes and %d refresh tokens", codes, tokens)
	}
}

func TestSnapshotChecksSignInRows(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	client := OAuthClient{ID: "c", RedirectURIs: []string{"https://x.example/cb"}, Created: at}
	conn := Connection{ID: "conn-a", Agent: "a", ClientID: "c", ClientHost: "x.example", Created: at}
	for name, change := range map[string]func(*Snapshot){
		"client id":        func(s *Snapshot) { c := client; c.ID = ""; s.OAuthClients = []OAuthClient{c} },
		"client uris":      func(s *Snapshot) { c := client; c.RedirectURIs = nil; s.OAuthClients = []OAuthClient{c} },
		"client time":      func(s *Snapshot) { c := client; c.Created = time.Time{}; s.OAuthClients = []OAuthClient{c} },
		"client twice":     func(s *Snapshot) { s.OAuthClients = []OAuthClient{client, client} },
		"connection id":    func(s *Snapshot) { c := conn; c.ID = ""; s.Connections = []Connection{c} },
		"agent":            func(s *Snapshot) { c := conn; c.Agent = ""; s.Connections = []Connection{c} },
		"host":             func(s *Snapshot) { c := conn; c.ClientHost = ""; s.Connections = []Connection{c} },
		"connection twice": func(s *Snapshot) { s.Connections = []Connection{conn, conn} },
	} {
		snap := emptySnapshot()
		change(&snap)
		if _, err := Encode(snap); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	snap := emptySnapshot()
	snap.OAuthClients, snap.Connections = []OAuthClient{client}, []Connection{conn}
	if _, err := Encode(snap); err != nil {
		t.Fatal(err)
	}
}
