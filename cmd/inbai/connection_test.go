// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConnectionCommandsTalkToTheAPI(t *testing.T) {
	var query, revoked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			t.Errorf("auth %s", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connections":
			query = r.URL.RawQuery
			if r.URL.Query().Get("agent") == "nobody" {
				_, _ = w.Write([]byte(`{"connections":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"connections":[` +
				`{"id":"conn-a","agent":"agent-a","clientId":"https://claude.ai/c.json","clientHost":"claude.ai","createdAt":"2026-12-07T12:00:00Z","lastUsedAt":"2026-12-07T12:05:00Z"},` +
				`{"id":"conn-b","agent":"agent-b","clientId":"abc","clientHost":"evil\u001b[2J.example","createdAt":"2026-12-07T12:00:00Z","revokedAt":"2026-12-07T13:00:00Z"}` +
				`],"next":"cursor-1"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/connections/"):
			revoked = strings.TrimPrefix(r.URL.Path, "/v1/connections/")
			if revoked == "conn-x" {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"title":"Not found","status":404,"detail":"no connection has id conn-x"}`))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)
	env := func(string) string { return "operator-token" }
	var stdout, stderr bytes.Buffer

	if code := run([]string{"connection", "list", "--config", path, "--agent", "agent-a", "--limit", "2"}, &stdout, &stderr, env); code != 0 {
		t.Fatalf("list %d %s", code, stderr.String())
	}
	out := stdout.String()
	if query != "agent=agent-a&limit=2" ||
		!strings.Contains(out, "conn-a\tagent-a\tclaude.ai\t2026-12-07T12:00:00Z\t2026-12-07T12:05:00Z\tactive") ||
		!strings.Contains(out, "conn-b\tagent-b\t\"evil\\x1b[2J.example\"\t2026-12-07T12:00:00Z\tnever\trevoked 2026-12-07T13:00:00Z") ||
		!strings.Contains(out, "next cursor-1") || strings.Contains(out, "\x1b") {
		t.Fatalf("list query %q out %s", query, out)
	}
	stdout.Reset()
	if code := run([]string{"connection", "list", "--config", path, "--json"}, &stdout, &stderr, env); code != 0 ||
		!strings.Contains(stdout.String(), `"clientHost":"claude.ai"`) || !strings.Contains(stdout.String(), `"next":"cursor-1"`) {
		t.Fatalf("list json %d %s", code, stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"connection", "list", "--config", path, "--agent", "nobody"}, &stdout, &stderr, env); code != 0 || !strings.Contains(stdout.String(), "No connections.") {
		t.Fatalf("empty %d %s", code, stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"connection", "revoke", "--config", path, "conn-a"}, &stdout, &stderr, env); code != 0 || revoked != "conn-a" || !strings.Contains(stdout.String(), "Revoked connection conn-a") {
		t.Fatalf("revoke %d %q %s %s", code, revoked, stdout.String(), stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"connection", "revoke", "--config", path, "conn-x"}, &stdout, &stderr, env); code != 1 || !strings.Contains(stderr.String(), "connection revoke: no connection has id conn-x") {
		t.Fatalf("unknown %d %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"connection", "revoke", "--config", path}, &stdout, &stderr, env); code != 2 || !strings.Contains(stderr.String(), "usage: inbai connection revoke") {
		t.Fatalf("usage %d %s", code, stderr.String())
	}
}
