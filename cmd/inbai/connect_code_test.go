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

const connectState = `"codeSet":true,"rotatedAt":"2026-12-07T12:00:00Z","agentLimit":100,"agents":3,"refusedCodes":7`

func TestConnectCodeCommandsTalkToTheAPI(t *testing.T) {
	var calls []string
	var limit int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			t.Errorf("auth %s", r.Header.Get("Authorization"))
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/connect-code", "POST /v1/connect-code/on":
			_, _ = w.Write([]byte(`{"enabled":true,` + connectState + `}`))
		case "POST /v1/connect-code/rotate":
			_, _ = w.Write([]byte(`{"code":"ABCD-EFGH-JKMN-PQRS","enabled":true,` + connectState + `}`))
		case "POST /v1/connect-code/off":
			_, _ = w.Write([]byte(`{"enabled":false,` + connectState + `}`))
		case "PUT /v1/connect-code/limit":
			var body struct {
				Limit int `json:"limit"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			limit = body.Limit
			_, _ = w.Write([]byte(`{"enabled":true,"codeSet":true,"agentLimit":0,"agents":3,"refusedCodes":7}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)
	env := func(string) string { return "operator-token" }
	var stdout, stderr bytes.Buffer

	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"status"}, []string{"Registration: on\n", "Code made: 2026-12-07T12:00:00Z\n", "Registered agents: 3 of 100\n", "Refused codes: 7\n"}},
		{[]string{"rotate"}, []string{"Connect code, shown once: ABCD-EFGH-JKMN-PQRS\n", "Agents that registered with it keep working."}},
		{[]string{"off"}, []string{"Registration: off\n"}},
		{[]string{"on"}, []string{"Registration: on\n"}},
		{[]string{"limit", "0"}, []string{"Registered agents: 3, no limit\n"}},
	}
	for _, tc := range cases {
		stdout.Reset()
		args := append([]string{"connect-code", tc.args[0], "--config", path}, tc.args[1:]...)
		if code := run(args, &stdout, &stderr, env); code != 0 {
			t.Fatalf("%v exit %d %s", tc.args, code, stderr.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(stdout.String(), want) {
				t.Fatalf("%v printed %q, want %q", tc.args, stdout.String(), want)
			}
		}
		if tc.args[0] != "rotate" && strings.Contains(stdout.String(), "ABCD") {
			t.Fatalf("%v printed a code", tc.args)
		}
	}
	if limit != 0 || strings.Join(calls, ",") != "GET /v1/connect-code,POST /v1/connect-code/rotate,POST /v1/connect-code/off,POST /v1/connect-code/on,PUT /v1/connect-code/limit" {
		t.Fatalf("calls %v limit %d", calls, limit)
	}
	stdout.Reset()
	if code := run([]string{"connect-code", "rotate", "--json", "--config", path}, &stdout, &stderr, env); code != 0 || !strings.Contains(stdout.String(), `"code":"ABCD-EFGH-JKMN-PQRS"`) {
		t.Fatalf("rotate json %d %s", code, stdout.String())
	}
	for _, bad := range [][]string{{"limit", "-1"}, {"limit", "x"}, {"limit"}, {"rotate", "extra"}} {
		stderr.Reset()
		args := append([]string{"connect-code", bad[0], "--config", path}, bad[1:]...)
		if code := run(args, &stdout, &stderr, env); code != 2 {
			t.Fatalf("%v exit %d %s", bad, code, stderr.String())
		}
	}
}

func TestAgentListEscapesTheLabel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/agents" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		// A server could send any label. The CLI must not pass terminal control to the screen.
		_, _ = w.Write([]byte(`{"agents":[` +
			`{"agent":"ada","registered":false,"suspended":true,"inboxesOwned":0},` +
			`{"agent":"agent-7k2m9x4q1d8f","label":"laptop \u001b[2J\u202eevil","registered":true,"createdAt":"2026-12-07T12:00:00Z","suspended":false,"inboxesOwned":2}` +
			`],"next":"bmV4dA"}`))
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"agent", "list", "--config", path}, &stdout, &stderr, func(string) string { return "operator-token" }); code != 0 {
		t.Fatalf("exit %d %s", code, stderr.String())
	}
	out := stdout.String()
	if strings.ContainsAny(out, "\x1b\u202e") {
		t.Fatalf("label reached the terminal unescaped: %q", out)
	}
	for _, want := range []string{
		"ada\t-\tsuspended\t0\t\n",
		"agent-7k2m9x4q1d8f\t2026-12-07T12:00:00Z\tactive\t2\t\"laptop \\x1b[2J\\u202eevil\"\n",
		"next bmV4dA\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("list %q, want %q", out, want)
		}
	}
}

func TestAgentReconnectPrintsTheCodeOnce(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			t.Errorf("auth %s", r.Header.Get("Authorization"))
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/v1/agents/agent-7k2m9x4q1d8f/reconnect":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"agent":"agent-7k2m9x4q1d8f","code":"ABCD-EFGH-JKMN-PQRS","expiresAt":"2026-12-07T12:15:00Z"}`))
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"title":"Conflict","status":409,"detail":"conflict: agent ada is suspended; resume it first"}`))
		}
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)
	env := func(string) string { return "operator-token" }
	var stdout, stderr bytes.Buffer
	if code := run([]string{"agent", "reconnect", "--config", path, "agent-7k2m9x4q1d8f"}, &stdout, &stderr, env); code != 0 {
		t.Fatalf("exit %d %s", code, stderr.String())
	}
	if out := stdout.String(); out != "Reconnect code for agent-7k2m9x4q1d8f, shown once: ABCD-EFGH-JKMN-PQRS\n"+
		"It works once, until 2026-12-07T12:15:00Z. Enter it where the connect code goes.\n" {
		t.Fatalf("printed %q", out)
	}
	stdout.Reset()
	if code := run([]string{"agent", "reconnect", "--json", "--config", path, "agent-7k2m9x4q1d8f"}, &stdout, &stderr, env); code != 0 ||
		!strings.Contains(stdout.String(), `"code":"ABCD-EFGH-JKMN-PQRS"`) || !strings.Contains(stdout.String(), `"expiresAt":"2026-12-07T12:15:00Z"`) {
		t.Fatalf("json %d %s", code, stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"agent", "reconnect", "--config", path, "ada"}, &stdout, &stderr, env); code != 1 ||
		stdout.Len() != 0 || !strings.Contains(stderr.String(), "suspended") {
		t.Fatalf("refused %d %q %q", code, stdout.String(), stderr.String())
	}
	if code := run([]string{"agent", "reconnect", "--config", path}, &stdout, &stderr, env); code != 2 {
		t.Fatalf("no agent: exit %d", code)
	}
	if strings.Join(calls, ",") != "POST /v1/agents/agent-7k2m9x4q1d8f/reconnect,POST /v1/agents/agent-7k2m9x4q1d8f/reconnect,POST /v1/agents/ada/reconnect" {
		t.Fatalf("calls %v", calls)
	}
}
