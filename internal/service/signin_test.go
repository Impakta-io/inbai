// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
)

// openSignInEnv is openRegisterEnv with the sign-in tables emptied. It returns a pool for checks.
func openSignInEnv(t *testing.T) (registerEnv, *pgxpool.Pool) {
	t.Helper()
	env := openRegisterEnv(t)
	pool, err := pgxpool.New(context.Background(), os.Getenv("INBAI_TEST_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(context.Background(), `TRUNCATE oauth_connection, oauth_code, oauth_refresh, oauth_client, agent_key`); err != nil {
		t.Fatal(err)
	}
	return env, pool
}

var signInRequest = SignInRequest{
	ClientID:    "https://claude.ai/oauth/client.json",
	ClientHost:  "claude.ai",
	RedirectURI: "https://claude.ai/api/mcp/auth_callback",
	Challenge:   strings.Repeat("c", 43),
	Resource:    "https://inbai.example.com/mcp",
}

func TestSignInRegistersAnAgentWithAConnectionAndACode(t *testing.T) {
	env, pool := openSignInEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	got, err := env.svc.SignIn(ctx, code, signInRequest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Agent, auth.AgentIDPrefix) || !strings.HasPrefix(got.Connection, auth.ConnectionIDPrefix) || len(got.Code) != 43 {
		t.Fatalf("signed in %+v", got)
	}
	// The agent is a registered agent like any other: labelled with the client host, holding
	// inbox:create and no inbox, and no agent key.
	me, err := env.svc.WhoAmI(ctx, Caller{Agent: got.Agent})
	if err != nil || me.Label != "claude.ai" || !me.CreateInboxes || me.InboxesOwned != 0 {
		t.Fatalf("me %+v err %v", me, err)
	}
	if keys, err := env.dir.Keys(got.Agent); err != nil || len(keys) != 0 {
		t.Fatalf("keys %v err %v", keys, err)
	}
	if err := env.svc.permit(ctx, Caller{Agent: got.Agent}, "inbox-a", PermRead); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read another inbox: %v", err)
	}
	conn, ok, err := env.db.ConnectionByID(ctx, got.Connection)
	if err != nil || !ok || conn.Agent != got.Agent || conn.ClientID != signInRequest.ClientID || conn.ClientHost != "claude.ai" ||
		!conn.Created.Equal(*env.clock) || !conn.LastUsed.IsZero() || !conn.Revoked.IsZero() {
		t.Fatalf("connection %+v ok %v err %v", conn, ok, err)
	}
	var hash []byte
	var client, redirect, challenge, resource, agent, connection string
	var expires, created = *env.clock, *env.clock
	err = pool.QueryRow(ctx, `SELECT code_hash, client_id, redirect_uri, code_challenge, resource, agent, connection_id, expires_at FROM oauth_code`).
		Scan(&hash, &client, &redirect, &challenge, &resource, &agent, &connection, &expires)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(hash, auth.HashSecret(got.Code)) || client != signInRequest.ClientID || redirect != signInRequest.RedirectURI ||
		challenge != signInRequest.Challenge || resource != signInRequest.Resource || agent != got.Agent || connection != got.Connection ||
		!expires.Equal(created.Add(auth.AuthorizationCodeTTL)) {
		t.Fatalf("code row %x %s %s %s %s %s %s %v", hash, client, redirect, challenge, resource, agent, connection, expires)
	}
	exists, err := env.dir.Exists(got.Agent)
	if err != nil || !exists {
		t.Fatalf("exists %v err %v", exists, err)
	}
	register, create := env.audits(t, "agent.register"), env.audits(t, "connection.create")
	if len(register) != 1 || register[0].Actor != got.Agent || register[0].Target != got.Agent+` "claude.ai"` ||
		len(create) != 1 || create[0].Actor != got.Agent || create[0].Target != got.Connection+` "claude.ai"` {
		t.Fatalf("audit %+v %+v", register, create)
	}
	for _, row := range append(register, create...) {
		if strings.Contains(row.Target, code) || strings.Contains(row.Target, got.Code) {
			t.Fatalf("audit holds a secret: %+v", row)
		}
	}
	// A second sign-in with the same code is a second agent.
	again, err := env.svc.SignIn(ctx, code, signInRequest)
	if err != nil || again.Agent == got.Agent || again.Connection == got.Connection || again.Code == got.Code {
		t.Fatalf("second sign-in %+v err %v", again, err)
	}
}

func TestSignInRefusals(t *testing.T) {
	env, pool := openSignInEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	if _, err := env.svc.SignIn(ctx, otherCode(code), signInRequest); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong code: %v", err)
	}
	if _, err := env.svc.SetConnectCodeEnabled(ctx, operator, env.dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.SignIn(ctx, code, signInRequest); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("registration off: %v", err)
	}
	if _, err := env.svc.SetConnectCodeEnabled(ctx, operator, env.dir, true); err != nil {
		t.Fatal(err)
	}
	if state := env.state(t); state.Refused != 2 {
		t.Fatalf("refusals counted %d", state.Refused)
	}
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.SignIn(ctx, code, signInRequest); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.SignIn(ctx, code, signInRequest); !errors.Is(err, ErrForbidden) {
		t.Fatalf("past the agent limit: %v", err)
	}
	var connections, codes int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM oauth_connection), (SELECT count(*) FROM oauth_code)`).Scan(&connections, &codes); err != nil {
		t.Fatal(err)
	}
	if connections != 1 || codes != 1 {
		t.Fatalf("a refused sign-in left rows: %d connections, %d codes", connections, codes)
	}
	env.svc.SetRegistration(false)
	if _, err := env.svc.SignIn(ctx, code, signInRequest); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("registration unavailable: %v", err)
	}
	if _, err := New(&fakeMail{}).SignIn(ctx, code, signInRequest); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("no database: %v", err)
	}
	// A long client host is cut for the label and kept whole on the connection.
	env.svc.SetRegistration(true)
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, 0); err != nil {
		t.Fatal(err)
	}
	long := signInRequest
	long.ClientHost = strings.Repeat("a", 70) + ".example"
	got, err := env.svc.SignIn(ctx, code, long)
	if err != nil {
		t.Fatal(err)
	}
	me, err := env.svc.WhoAmI(ctx, Caller{Agent: got.Agent})
	if err != nil || me.Label != strings.Repeat("a", MaxLabel) {
		t.Fatalf("label %q err %v", me.Label, err)
	}
	rows, _, err := env.svc.ListAgents(ctx, operator, mailbackend.Page{})
	if err != nil {
		t.Fatal(err)
	}
	registered := 0
	for _, row := range rows {
		if row.Registered {
			registered++
		}
	}
	if registered != 2 {
		t.Fatalf("agents %+v", rows)
	}
}
