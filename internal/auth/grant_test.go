// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

// fakeGrants is fakeStore with the sign-in grant state, carrying out decide as PostgreSQL does.
type fakeGrants struct {
	*fakeStore
	codes    map[string]fakeCode
	refresh  map[string]fakeRefresh
	conns    map[string]store.Connection
	calls    int
	grantErr error
}

type fakeCode struct {
	code store.AuthCode
	used time.Time
}

type fakeRefresh struct {
	token    store.RefreshToken
	replaced time.Time
}

func newFakeGrants() *fakeGrants {
	return &fakeGrants{fakeStore: newFakeStore(), codes: map[string]fakeCode{}, refresh: map[string]fakeRefresh{}, conns: map[string]store.Connection{}}
}

func (f *fakeGrants) RedeemCode(_ context.Context, hash []byte, next store.RefreshToken, decide func(store.CodeState) store.GrantAction) (store.CodeState, store.GrantAction, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.grantErr != nil {
		return store.CodeState{}, store.GrantRefuse, false, f.grantErr
	}
	row, ok := f.codes[string(hash)]
	if !ok {
		return store.CodeState{}, store.GrantRefuse, false, nil
	}
	state := store.CodeState{Code: row.code, Used: row.used, Connection: f.conns[row.code.Connection]}
	state.Suspended = f.suspended[state.Connection.Agent]
	if row.used.IsZero() {
		row.used = next.Issued
		f.codes[string(hash)] = row
	}
	action := decide(state)
	f.apply(action, row.code.Connection, nil, next)
	return state, action, true, nil
}

func (f *fakeGrants) RotateRefresh(_ context.Context, hash []byte, next store.RefreshToken, decide func(store.RefreshState) store.GrantAction) (store.RefreshState, store.GrantAction, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.grantErr != nil {
		return store.RefreshState{}, store.GrantRefuse, false, f.grantErr
	}
	row, ok := f.refresh[string(hash)]
	if !ok {
		return store.RefreshState{}, store.GrantRefuse, false, nil
	}
	state := store.RefreshState{Connection: f.conns[row.token.Connection], Expires: row.token.Expires, Replaced: row.replaced}
	state.Suspended = f.suspended[state.Connection.Agent]
	for _, other := range f.refresh {
		if other.token.Connection == row.token.Connection && other.token.Issued.After(next.Issued.Add(-time.Minute)) {
			state.Recent++
		}
	}
	action := decide(state)
	f.apply(action, row.token.Connection, hash, next)
	return state, action, true, nil
}

func (f *fakeGrants) apply(action store.GrantAction, connection string, replaced []byte, next store.RefreshToken) {
	switch action {
	case store.GrantIssue:
		if replaced != nil {
			row := f.refresh[string(replaced)]
			row.replaced = next.Issued
			f.refresh[string(replaced)] = row
		}
		next.Connection = connection
		f.refresh[string(next.Hash)] = fakeRefresh{token: next}
		conn := f.conns[connection]
		conn.LastUsed = next.Issued
		f.conns[connection] = conn
	case store.GrantRevoke:
		conn := f.conns[connection]
		if conn.Revoked.IsZero() {
			conn.Revoked = next.Issued
		}
		f.conns[connection] = conn
		for hash, row := range f.refresh {
			if row.token.Connection == connection {
				delete(f.refresh, hash)
			}
		}
	}
}

func (f *fakeGrants) ConnectionActive(_ context.Context, id, agent string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.grantErr != nil {
		return false, f.grantErr
	}
	conn, ok := f.conns[id]
	return ok && conn.Agent == agent && conn.Revoked.IsZero() && !f.suspended[agent], nil
}

// grantEnv is a directory over fakeGrants with a clock the test moves, and one signed-in
// connection with an unused authorization code.
type grantEnv struct {
	dir      *Directory
	db       *fakeGrants
	clock    *time.Time
	code     string
	verifier string
	request  CodeExchange
}

const (
	grantIssuer   = "https://inbai.example.com"
	grantClient   = "https://claude.ai/oauth/client.json"
	grantRedirect = "https://claude.ai/api/mcp/auth_callback"
)

func newGrantEnv(t *testing.T) *grantEnv {
	t.Helper()
	clock := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	env := &grantEnv{dir: NewDirectory([]byte("signing-key"), grantIssuer), db: newFakeGrants(), clock: &clock}
	env.dir.now = func() time.Time { return *env.clock }
	env.dir.SetDB(env.db)
	if !env.dir.SignInEnabled() {
		t.Fatal("a grant store does not turn sign-in on")
	}
	env.db.conns["conn-a"] = store.Connection{ID: "conn-a", Agent: "agent-a", ClientID: grantClient, ClientHost: "claude.ai", Created: clock}
	env.code, env.verifier = env.newCode(t, "conn-a", "agent-a")
	env.request = CodeExchange{Code: env.code, ClientID: grantClient, RedirectURI: grantRedirect, Verifier: env.verifier, Resource: grantIssuer + "/mcp"}
	return env
}

func (e *grantEnv) newCode(t *testing.T, connection, agent string) (code, verifier string) {
	t.Helper()
	code, hash, err := NewAuthorizationCode()
	if err != nil {
		t.Fatal(err)
	}
	verifier = strings.Repeat("v", 20) + connection + strings.Repeat("-", 20)
	sum := sha256.Sum256([]byte(verifier))
	e.db.codes[string(hash)] = fakeCode{code: store.AuthCode{
		Hash: hash, ClientID: grantClient, RedirectURI: grantRedirect, Challenge: base64.RawURLEncoding.EncodeToString(sum[:]),
		Resource: grantIssuer + "/mcp", Agent: agent, Connection: connection, Expires: e.clock.Add(AuthorizationCodeTTL),
	}}
	return code, verifier
}

func TestExchangeCodeIssuesAConnectionToken(t *testing.T) {
	env := newGrantEnv(t)
	ctx := context.Background()
	tokens, err := env.dir.ExchangeCode(ctx, env.request)
	if err != nil {
		t.Fatal(err)
	}
	if tokens.ExpiresIn != 600 || !strings.HasPrefix(tokens.Refresh, RefreshPrefix) || !wellFormedSecret(tokens.Refresh, RefreshPrefix, refreshBytes) {
		t.Fatalf("tokens %+v", tokens)
	}
	body, err := env.dir.parse(tokens.Access)
	if err != nil || body.Subject != "agent-a" || body.Audience != grantIssuer+"/mcp" || body.Connection != "conn-a" || body.Operator {
		t.Fatalf("claims %+v err %v", body, err)
	}
	// The token works on /mcp and nowhere else.
	if agent, operator, err := env.dir.VerifyMCP(ctx, tokens.Access); err != nil || agent != "agent-a" || operator {
		t.Fatalf("mcp agent %q operator %v err %v", agent, operator, err)
	}
	if _, _, err := env.dir.Verify(tokens.Access); !errors.Is(err, ErrRejected) {
		t.Fatalf("a connection token passed the REST check: %v", err)
	}
	if !env.db.conns["conn-a"].LastUsed.Equal(*env.clock) {
		t.Fatal("the connection was not marked used")
	}
	// Only the hash of the refresh token is kept.
	if _, ok := env.db.refresh[string(HashSecret(tokens.Refresh))]; !ok {
		t.Fatal("the refresh token was not stored by its hash")
	}
	for hash := range env.db.refresh {
		if strings.Contains(hash, tokens.Refresh) {
			t.Fatal("the refresh token was stored as it is")
		}
	}
	// No resource in the request is the MCP URL.
	code, verifier := env.newCode(t, "conn-a", "agent-a")
	req := env.request
	req.Code, req.Verifier, req.Resource = code, verifier, ""
	if _, err := env.dir.ExchangeCode(ctx, req); err != nil {
		t.Fatalf("no resource: %v", err)
	}
}

func TestExchangeCodeRefusals(t *testing.T) {
	for name, change := range map[string]func(*grantEnv, *CodeExchange){
		"unknown":     func(_ *grantEnv, r *CodeExchange) { r.Code = strings.Repeat("A", 43) },
		"client":      func(_ *grantEnv, r *CodeExchange) { r.ClientID = "https://evil.example/client.json" },
		"redirect":    func(_ *grantEnv, r *CodeExchange) { r.RedirectURI = grantRedirect + "x" },
		"verifier":    func(_ *grantEnv, r *CodeExchange) { r.Verifier = strings.Repeat("w", 43) },
		"no verifier": func(_ *grantEnv, r *CodeExchange) { r.Verifier = "" },
		"plain":       func(e *grantEnv, r *CodeExchange) { r.Verifier = e.db.codes[string(HashSecret(r.Code))].code.Challenge },
		"resource":    func(_ *grantEnv, r *CodeExchange) { r.Resource = "https://other.example.com/mcp" },
		"expired":     func(e *grantEnv, _ *CodeExchange) { *e.clock = e.clock.Add(AuthorizationCodeTTL) },
		"suspended":   func(e *grantEnv, _ *CodeExchange) { e.db.suspended["agent-a"] = true },
		"revoked": func(e *grantEnv, _ *CodeExchange) {
			c := e.db.conns["conn-a"]
			c.Revoked = *e.clock
			e.db.conns["conn-a"] = c
		},
		"no connection": func(e *grantEnv, _ *CodeExchange) { delete(e.db.conns, "conn-a") },
	} {
		env := newGrantEnv(t)
		req := env.request
		change(env, &req)
		_, err := env.dir.ExchangeCode(context.Background(), req)
		var revoked *RevokedError
		if !errors.Is(err, ErrGrant) || errors.As(err, &revoked) {
			t.Fatalf("%s: %v", name, err)
		}
		if len(env.db.refresh) != 0 {
			t.Fatalf("%s: a refresh token was stored", name)
		}
		// A refused code is used up all the same: the right request after it is a replay.
		if name != "unknown" && name != "no connection" && name != "revoked" {
			_, err := env.dir.ExchangeCode(context.Background(), env.request)
			if !errors.As(err, &revoked) {
				t.Fatalf("%s: the code was not used up: %v", name, err)
			}
		}
	}
	// One second before expiry is still in time.
	env := newGrantEnv(t)
	*env.clock = env.clock.Add(AuthorizationCodeTTL - time.Second)
	if _, err := env.dir.ExchangeCode(context.Background(), env.request); err != nil {
		t.Fatalf("a code a second before expiry: %v", err)
	}
	// A value that cannot be a code is refused before the store is read.
	env = newGrantEnv(t)
	for _, bad := range []string{"", "short", env.code + "x", RefreshPrefix + env.code} {
		req := env.request
		req.Code = bad
		if _, err := env.dir.ExchangeCode(context.Background(), req); !errors.Is(err, ErrGrant) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if env.db.calls != 0 {
		t.Fatalf("the store was read %d times for malformed codes", env.db.calls)
	}
	env.db.grantErr = errors.New("down")
	if _, err := env.dir.ExchangeCode(context.Background(), env.request); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrGrant) {
		t.Fatalf("store down: %v", err)
	}
}

func TestACodePresentedTwiceRevokesItsConnection(t *testing.T) {
	env := newGrantEnv(t)
	ctx := context.Background()
	tokens, err := env.dir.ExchangeCode(ctx, env.request)
	if err != nil {
		t.Fatal(err)
	}
	*env.clock = env.clock.Add(time.Second)
	_, err = env.dir.ExchangeCode(ctx, env.request)
	var revoked *RevokedError
	if !errors.As(err, &revoked) || !errors.Is(err, ErrGrant) || revoked.Connection.ID != "conn-a" || revoked.Reason == "" {
		t.Fatalf("second use: %v", err)
	}
	if env.db.conns["conn-a"].Revoked.IsZero() || len(env.db.refresh) != 0 {
		t.Fatal("the connection or its refresh token survived")
	}
	if _, _, err := env.dir.VerifyMCP(ctx, tokens.Access); !errors.Is(err, ErrRejected) {
		t.Fatalf("the first access token still works: %v", err)
	}
	if _, err := env.dir.Refresh(ctx, tokens.Refresh, grantClient); !errors.Is(err, ErrGrant) {
		t.Fatalf("the first refresh token still works: %v", err)
	}
	// A third use is refused and does not report a second revocation.
	if _, err := env.dir.ExchangeCode(ctx, env.request); !errors.Is(err, ErrGrant) || errors.As(err, &revoked) {
		t.Fatalf("third use: %v", err)
	}
	if strings.Contains(err.Error(), env.code) {
		t.Fatal("the error holds the code")
	}
}

func TestRefreshRotatesTheToken(t *testing.T) {
	env := newGrantEnv(t)
	ctx := context.Background()
	first, err := env.dir.ExchangeCode(ctx, env.request)
	if err != nil {
		t.Fatal(err)
	}
	*env.clock = env.clock.Add(time.Hour)
	second, err := env.dir.Refresh(ctx, first.Refresh, grantClient)
	if err != nil {
		t.Fatal(err)
	}
	if second.Refresh == first.Refresh || second.Access == first.Access {
		t.Fatal("refresh did not rotate")
	}
	row := env.db.refresh[string(HashSecret(second.Refresh))]
	if !row.token.Expires.Equal(env.clock.Add(RefreshTokenTTL)) || row.token.Connection != "conn-a" {
		t.Fatalf("new refresh row %+v", row)
	}
	if !env.db.refresh[string(HashSecret(first.Refresh))].replaced.Equal(*env.clock) {
		t.Fatal("the presented token was not marked replaced")
	}
	if agent, operator, err := env.dir.VerifyMCP(ctx, second.Access); err != nil || agent != "agent-a" || operator {
		t.Fatalf("refreshed token: %q %v %v", agent, operator, err)
	}
	// Sliding: a token used within its 90 days keeps the connection going past the first 90.
	*env.clock = env.clock.Add(RefreshTokenTTL - time.Second)
	third, err := env.dir.Refresh(ctx, second.Refresh, grantClient)
	if err != nil {
		t.Fatal(err)
	}
	*env.clock = env.clock.Add(RefreshTokenTTL)
	if _, err := env.dir.Refresh(ctx, third.Refresh, grantClient); !errors.Is(err, ErrGrant) {
		t.Fatalf("an expired refresh token: %v", err)
	}
}

func TestRefreshReuseAllowance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		after  time.Duration
		revoke bool
	}{
		{"at once", 0, false},
		{"at the allowance", RefreshReuseAllowance, false},
		{"just past the allowance", RefreshReuseAllowance + time.Nanosecond, true},
		{"a day later", 24 * time.Hour, true},
	} {
		env := newGrantEnv(t)
		ctx := context.Background()
		first, err := env.dir.ExchangeCode(ctx, env.request)
		if err != nil {
			t.Fatal(err)
		}
		second, err := env.dir.Refresh(ctx, first.Refresh, grantClient)
		if err != nil {
			t.Fatal(err)
		}
		*env.clock = env.clock.Add(tc.after)
		_, err = env.dir.Refresh(ctx, first.Refresh, grantClient)
		var revoked *RevokedError
		if !errors.Is(err, ErrGrant) || errors.As(err, &revoked) != tc.revoke {
			t.Fatalf("%s: %v", tc.name, err)
		}
		_, err = env.dir.Refresh(ctx, second.Refresh, grantClient)
		if tc.revoke {
			if err == nil || env.db.conns["conn-a"].Revoked.IsZero() {
				t.Fatalf("%s: the connection survived reuse: %v", tc.name, err)
			}
			if _, _, err := env.dir.VerifyMCP(ctx, second.Access); !errors.Is(err, ErrRejected) {
				t.Fatalf("%s: the newest access token still works: %v", tc.name, err)
			}
		} else if err != nil {
			t.Fatalf("%s: the newer token stopped working inside the allowance: %v", tc.name, err)
		}
	}
}

func TestRefreshRefusals(t *testing.T) {
	for name, change := range map[string]func(*grantEnv) string{
		"client":    func(*grantEnv) string { return "https://evil.example/client.json" },
		"suspended": func(e *grantEnv) string { e.db.suspended["agent-a"] = true; return grantClient },
		"revoked": func(e *grantEnv) string {
			c := e.db.conns["conn-a"]
			c.Revoked = *e.clock
			e.db.conns["conn-a"] = c
			return grantClient
		},
		"expired": func(e *grantEnv) string { *e.clock = e.clock.Add(RefreshTokenTTL); return grantClient },
	} {
		env := newGrantEnv(t)
		ctx := context.Background()
		tokens, err := env.dir.ExchangeCode(ctx, env.request)
		if err != nil {
			t.Fatal(err)
		}
		client := change(env)
		_, err = env.dir.Refresh(ctx, tokens.Refresh, client)
		var revoked *RevokedError
		if !errors.Is(err, ErrGrant) || errors.As(err, &revoked) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	env := newGrantEnv(t)
	for _, bad := range []string{"", RefreshPrefix, RefreshPrefix + "x", strings.Repeat("A", 43), KeyPrefix + strings.Repeat("A", 43)} {
		if _, err := env.dir.Refresh(context.Background(), bad, grantClient); !errors.Is(err, ErrGrant) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if env.db.calls != 0 {
		t.Fatalf("the store was read %d times for malformed tokens", env.db.calls)
	}
	if _, err := NewDirectory([]byte("k"), grantIssuer).Refresh(context.Background(), RefreshPrefix+strings.Repeat("A", 43), grantClient); !errors.Is(err, ErrNoSignIn) {
		t.Fatalf("no store: %v", err)
	}
}

// TestNoGrantMakesAnOperator signs every shape of token a grant could make and checks that
// none passes as an operator, and that the operator flag on a connection token is refused.
func TestNoGrantMakesAnOperator(t *testing.T) {
	env := newGrantEnv(t)
	ctx := context.Background()
	expires := env.clock.Add(time.Minute).Unix()
	resource := grantIssuer + "/mcp"
	for name, body := range map[string]claims{
		"operator connection":         {Subject: "agent-a", Audience: resource, Expires: expires, Operator: true, Connection: "conn-a"},
		"resource without connection": {Subject: "agent-a", Audience: resource, Expires: expires},
		"operator on resource":        {Subject: "operator", Audience: resource, Expires: expires, Operator: true},
		"issuer with connection":      {Subject: "agent-a", Audience: grantIssuer, Expires: expires, Operator: true, Connection: "conn-a"},
		"other audience":              {Subject: "agent-a", Audience: "https://other.example.com/mcp", Expires: expires, Connection: "conn-a"},
		"connection of another agent": {Subject: "agent-b", Audience: resource, Expires: expires, Connection: "conn-a"},
	} {
		token, err := env.dir.sign(body)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := env.dir.VerifyMCP(ctx, token); !errors.Is(err, ErrRejected) {
			t.Errorf("%s: accepted on /mcp: %v", name, err)
		}
		if _, _, err := env.dir.Verify(token); !errors.Is(err, ErrRejected) {
			t.Errorf("%s: accepted on /v1: %v", name, err)
		}
	}
	// Tokens from both grants name the agent only.
	tokens, err := env.dir.ExchangeCode(ctx, env.request)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := env.dir.Refresh(ctx, tokens.Refresh, grantClient)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{tokens.Access, refreshed.Access} {
		body, err := env.dir.parse(token)
		if err != nil || body.Operator {
			t.Fatalf("claims %+v err %v", body, err)
		}
		if _, operator, err := env.dir.VerifyMCP(ctx, token); err != nil || operator {
			t.Fatalf("operator %v err %v", operator, err)
		}
	}
	// A client credential token, the operator's included, still works on both.
	id, secret, err := env.dir.Create("operator", true)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := env.dir.Exchange(id, secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, operator, err := env.dir.VerifyMCP(ctx, token); err != nil || !operator {
		t.Fatalf("operator credential on /mcp: %v %v", operator, err)
	}
	if _, operator, err := env.dir.Verify(token); err != nil || !operator {
		t.Fatalf("operator credential on /v1: %v %v", operator, err)
	}
}

func TestVerifyMCPReadsTheConnection(t *testing.T) {
	env := newGrantEnv(t)
	ctx := context.Background()
	tokens, err := env.dir.ExchangeCode(ctx, env.request)
	if err != nil {
		t.Fatal(err)
	}
	env.db.suspended["agent-a"] = true
	if _, _, err := env.dir.VerifyMCP(ctx, tokens.Access); !errors.Is(err, ErrRejected) {
		t.Fatalf("suspended: %v", err)
	}
	delete(env.db.suspended, "agent-a")
	env.db.grantErr = errors.New("down")
	if _, _, err := env.dir.VerifyMCP(ctx, tokens.Access); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("store down: %v", err)
	}
	env.db.grantErr = nil
	// A directory with no grant store accepts no connection token.
	plain := NewDirectory([]byte("signing-key"), grantIssuer)
	plain.now = env.dir.now
	plain.SetDB(newFakeStore())
	if plain.SignInEnabled() {
		t.Fatal("a store without grants turned sign-in on")
	}
	if _, _, err := plain.VerifyMCP(ctx, tokens.Access); !errors.Is(err, ErrRejected) {
		t.Fatalf("no grant store: %v", err)
	}
	*env.clock = env.clock.Add(tokenTTL)
	if _, _, err := env.dir.VerifyMCP(ctx, tokens.Access); !errors.Is(err, ErrRejected) {
		t.Fatalf("expired: %v", err)
	}
}

func TestValidPKCE(t *testing.T) {
	for value, want := range map[string]bool{
		strings.Repeat("a", 42):       false,
		strings.Repeat("a", 43):       true,
		strings.Repeat("a", 128):      true,
		strings.Repeat("a", 129):      false,
		strings.Repeat("a", 42) + "~": true,
		strings.Repeat("a", 42) + "+": false,
		strings.Repeat("a", 42) + "=": false,
		strings.Repeat("a", 42) + "é": false,
	} {
		if ValidPKCE(value) != want {
			t.Errorf("%q: want %v", value, want)
		}
	}
}

func TestRefreshesPerMinuteAreLimited(t *testing.T) {
	env := newGrantEnv(t)
	ctx := context.Background()
	tokens, err := env.dir.ExchangeCode(ctx, env.request)
	if err != nil {
		t.Fatal(err)
	}
	// The code exchange issued one token; RefreshesPerMinute-1 refreshes in the same minute
	// reach the limit and all succeed.
	start := *env.clock
	for i := range RefreshesPerMinute - 1 {
		*env.clock = start.Add(time.Duration(i) * time.Second)
		if tokens, err = env.dir.Refresh(ctx, tokens.Refresh, grantClient); err != nil {
			t.Fatalf("refresh %d: %v", i+1, err)
		}
	}
	// The next one is refused, without revoking, and the same token works a minute later.
	*env.clock = start.Add(59 * time.Second)
	_, err = env.dir.Refresh(ctx, tokens.Refresh, grantClient)
	var revoked *RevokedError
	if !errors.Is(err, ErrGrant) || errors.As(err, &revoked) || !strings.Contains(err.Error(), "retry later") {
		t.Fatalf("past the limit: %v", err)
	}
	if !env.db.conns["conn-a"].Revoked.IsZero() {
		t.Fatal("the limit revoked the connection")
	}
	if _, _, err := env.dir.VerifyMCP(ctx, tokens.Access); err != nil {
		t.Fatalf("the access token stopped: %v", err)
	}
	*env.clock = start.Add(time.Minute + time.Second)
	if _, err := env.dir.Refresh(ctx, tokens.Refresh, grantClient); err != nil {
		t.Fatalf("a minute later: %v", err)
	}
}
