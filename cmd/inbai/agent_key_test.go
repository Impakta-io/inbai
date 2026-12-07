// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentKeyCommandsTalkToTheAPI(t *testing.T) {
	var label string
	var revoked bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			t.Errorf("auth %s", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/ada/keys":
			var body struct {
				Label string `json:"label"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			label = body.Label
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"key-1","agent":"ada","label":"ci","createdAt":"2026-12-07T12:00:00Z","key":"inbai_ak_shown-once"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/ada/keys":
			_, _ = w.Write([]byte(`{"keys":[{"id":"key-1","agent":"ada","label":"ci","createdAt":"2026-12-07T12:00:00Z","lastUsedAt":"2026-12-07T12:05:00Z"},` +
				`{"id":"key-2","agent":"ada","label":"","createdAt":"2026-12-07T12:00:00Z","revokedAt":"2026-12-07T13:00:00Z"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/bob/keys":
			_, _ = w.Write([]byte(`{"keys":[]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/keys/key-1":
			revoked = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/full/keys":
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"title":"Quota exceeded","status":429,"detail":"agent key limit reached"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)
	env := func(string) string { return "operator-token" }
	var stdout, stderr bytes.Buffer

	if code := run([]string{"agent", "key", "create", "--config", path, "--label", "ci", "ada"}, &stdout, &stderr, env); code != 0 {
		t.Fatalf("create %d %s", code, stderr.String())
	}
	if label != "ci" || !strings.Contains(stdout.String(), "Agent ada key id key-1") || !strings.Contains(stdout.String(), "Key, shown once: inbai_ak_shown-once") {
		t.Fatalf("create label %q stdout %s", label, stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"agent", "key", "create", "--config", path, "--json", "ada"}, &stdout, &stderr, env); code != 0 || !strings.Contains(stdout.String(), `"key":"inbai_ak_shown-once"`) {
		t.Fatalf("create json %d %s", code, stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"agent", "key", "list", "--config", path, "ada"}, &stdout, &stderr, env); code != 0 {
		t.Fatalf("list %d %s", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "key-1\t2026-12-07T12:00:00Z\t2026-12-07T12:05:00Z\tactive\tci") ||
		!strings.Contains(out, "key-2\t2026-12-07T12:00:00Z\tnever\trevoked 2026-12-07T13:00:00Z") {
		t.Fatalf("list %s", out)
	}
	stdout.Reset()
	if code := run([]string{"agent", "key", "list", "--config", path, "bob"}, &stdout, &stderr, env); code != 0 || !strings.Contains(stdout.String(), "No keys for bob.") {
		t.Fatalf("empty list %d %s", code, stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"agent", "key", "revoke", "--config", path, "key-1"}, &stdout, &stderr, env); code != 0 || !revoked || !strings.Contains(stdout.String(), "Revoked key key-1") {
		t.Fatalf("revoke %d %v %s %s", code, revoked, stdout.String(), stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"agent", "key", "create", "--config", path, "full"}, &stdout, &stderr, env); code != 1 || !strings.Contains(stderr.String(), "agent key create: agent key limit reached") {
		t.Fatalf("limit %d %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"agent", "key", "revoke", "--config", path}, &stdout, &stderr, env); code != 2 || !strings.Contains(stderr.String(), "usage: inbai agent key revoke") {
		t.Fatalf("usage %d %s", code, stderr.String())
	}
}
