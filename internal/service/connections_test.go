// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
)

func TestOperatorListsAndRevokesConnections(t *testing.T) {
	env, _ := openSignInEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	first, err := env.svc.SignIn(ctx, code, signInRequest)
	if err != nil {
		t.Fatal(err)
	}
	second, err := env.svc.SignIn(ctx, code, signInRequest)
	if err != nil {
		t.Fatal(err)
	}
	all, next, err := env.svc.ListConnections(ctx, operator, "", mailbackend.Page{Limit: 1})
	if err != nil || len(all) != 1 || next == "" {
		t.Fatalf("first page %+v next %q err %v", all, next, err)
	}
	rest, next, err := env.svc.ListConnections(ctx, operator, "", mailbackend.Page{Limit: 1, After: next})
	if err != nil || len(rest) != 1 || next != "" || rest[0].ID == all[0].ID {
		t.Fatalf("second page %+v next %q err %v", rest, next, err)
	}
	mine, _, err := env.svc.ListConnections(ctx, operator, second.Agent, mailbackend.Page{})
	if err != nil || len(mine) != 1 || mine[0].ID != second.Connection {
		t.Fatalf("filtered %+v err %v", mine, err)
	}
	// An agent, the signed-in one included, may neither list nor revoke.
	for _, caller := range []Caller{{Agent: first.Agent}, {Agent: "ada", Key: "key-1"}} {
		if _, _, err := env.svc.ListConnections(ctx, caller, "", mailbackend.Page{}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%+v listed: %v", caller, err)
		}
		if _, err := env.svc.RevokeConnection(ctx, caller, first.Connection); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%+v revoked: %v", caller, err)
		}
	}
	conn, err := env.svc.RevokeConnection(ctx, operator, first.Connection)
	if err != nil || conn.Revoked.IsZero() || conn.Agent != first.Agent {
		t.Fatalf("revoke %+v err %v", conn, err)
	}
	if _, err := env.svc.RevokeConnection(ctx, operator, first.Connection); err != nil {
		t.Fatalf("revoking again: %v", err)
	}
	if _, err := env.svc.RevokeConnection(ctx, operator, "conn-unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := env.svc.RevokeConnection(ctx, operator, " "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	rows := env.audits(t, "connection.revoke")
	if len(rows) != 2 || rows[0].Actor != "operator" || rows[0].Target != first.Connection+` "claude.ai"` {
		t.Fatalf("audit %+v", rows)
	}
	// The agent and its other connections stay.
	if exists, err := env.dir.Exists(first.Agent); err != nil || !exists {
		t.Fatalf("the agent went with its connection: %v %v", exists, err)
	}
	env.svc.ConnectionRevokedForReuse(ctx, conn, "the refresh token was replaced before")
	rows = env.audits(t, "connection.revoke")
	if len(rows) != 3 || rows[2].Actor != first.Agent || rows[2].Target != first.Connection+` "claude.ai": the refresh token was replaced before` {
		t.Fatalf("reuse audit %+v", rows)
	}
	none := New(&fakeMail{})
	if _, _, err := none.ListConnections(ctx, operator, "", mailbackend.Page{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("no database: %v", err)
	}
	if _, err := none.RevokeConnection(ctx, operator, "conn-a"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("no database: %v", err)
	}
}
