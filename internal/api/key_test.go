// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

type issuedKey struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	Label string `json:"label"`
	Key   string `json:"key"`
}

func keyServer(t *testing.T, db auth.Store, logs io.Writer) (*httptest.Server, *fakeMail) {
	t.Helper()
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "secret", Preview: "body"}}}
	dir := auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787")
	if db != nil {
		dir.SetDB(db)
	}
	srv := httptest.NewServer((&Server{
		Service:   service.New(mail),
		Directory: dir,
		Token:     "operator-token",
		Issuer:    "http://127.0.0.1:8787",
		Domain:    "example.com",
		Log:       logs,
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, mail
}

// issueKey has the operator issue a key for agent and fails the test when it is refused.
func issueKey(t *testing.T, base, agent, label string) issuedKey {
	t.Helper()
	res := operatorJSON(t, base, http.MethodPost, "/v1/agents/"+agent+"/keys", `{"label":"`+label+`"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("issue key for %s %d %s", agent, res.StatusCode, readBody(t, res))
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("key response may be cached: %q", res.Header.Get("Cache-Control"))
	}
	var key issuedKey
	mustJSON(t, res, &key)
	if !strings.HasPrefix(key.Key, auth.KeyPrefix) || key.ID == "" || key.Agent != agent || key.Label != label {
		t.Fatalf("issued %+v", key)
	}
	return key
}

func grantRead(t *testing.T, base, agent, inbox string) {
	t.Helper()
	res := operatorJSON(t, base, http.MethodPost, "/v1/grants", `{"agent":"`+agent+`","inbox":"`+inbox+`","permission":"read"}`)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("grant %d %s", res.StatusCode, readBody(t, res))
	}
}

func mcpListOf(inbox string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_messages","arguments":{"inbox":"` + inbox + `"}}}`
}

func TestAgentKeyWorksOnRESTAndMCPUntilRevoked(t *testing.T) {
	srv, mail := keyServer(t, newCredentialStore(), nil)
	key := issueKey(t, srv.URL, "ada", "laptop")
	grantRead(t, srv.URL, "ada", "inbox-a")

	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK || !strings.Contains(readBody(t, res), "secret") {
		t.Fatalf("rest %d", res.StatusCode)
	}
	if res := agentJSON(t, srv.URL, key.Key, http.MethodPost, "/mcp", mcpListOf("inbox-a")); res.StatusCode != http.StatusOK || !strings.Contains(readBody(t, res), "secret") {
		t.Fatalf("mcp %d", res.StatusCode)
	}

	if res := operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/"+key.ID, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke %d %s", res.StatusCode, readBody(t, res))
	}
	mail.listed = false
	rest := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages")
	if rest.StatusCode != http.StatusUnauthorized || mail.listed || rest.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("revoked key on rest %d listed %v", rest.StatusCode, mail.listed)
	}
	if res := agentJSON(t, srv.URL, key.Key, http.MethodPost, "/mcp", mcpListOf("inbox-a")); res.StatusCode != http.StatusUnauthorized || mail.listed {
		t.Fatalf("revoked key on mcp %d listed %v", res.StatusCode, mail.listed)
	}
	if got := auditActions(t, srv.URL); got != "agent.key.create grant agent.key.revoke" {
		t.Fatalf("audit %q", got)
	}
}

func TestAgentKeyNeverActsAsTheOperator(t *testing.T) {
	srv, mail := keyServer(t, newCredentialStore(), nil)
	key := issueKey(t, srv.URL, "ada", "")
	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/agents", `{"name":"eve"}`},
		{http.MethodPost, "/v1/agents/ada/keys", `{}`},
		{http.MethodGet, "/v1/agents/ada/keys", ""},
		{http.MethodPost, "/v1/agents/bob/suspend", ""},
		{http.MethodPost, "/v1/agents/ada/resume", ""},
		{http.MethodPost, "/v1/grants", `{"agent":"ada","inbox":"inbox-b","permission":"read"}`},
		{http.MethodDelete, "/v1/grants/bob/inbox-b/read", ""},
		{http.MethodGet, "/v1/audit", ""},
		{http.MethodDelete, "/v1/inboxes/inbox-b", ""},
		{http.MethodPost, "/v1/inboxes", `{"localPart":"eve"}`},
		{http.MethodPost, "/v1/retention/run", ""},
		{http.MethodGet, "/v1/inboxes/inbox-b/messages", ""},
	} {
		res := agentJSON(t, srv.URL, key.Key, route.method, route.path, route.body)
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s with a key: %d %s", route.method, route.path, res.StatusCode, readBody(t, res))
		}
		_ = res.Body.Close()
	}
	if mail.listed {
		t.Fatal("a key listed mail without a grant")
	}
	// The inbox directory answers an agent with the inboxes it holds a grant on, and ada holds none.
	res := agentJSON(t, srv.URL, key.Key, http.MethodGet, "/v1/inboxes", "")
	if body := readBody(t, res); res.StatusCode != http.StatusOK || strings.Contains(body, "inbox-") {
		t.Fatalf("GET /v1/inboxes with a key: %d %s", res.StatusCode, body)
	}
}

func TestPrefixedBearerThatIsNotAKeyIsUnauthorized(t *testing.T) {
	db := newCredentialStore()
	srv, mail := keyServer(t, db, nil)
	token := suspendTestAgentToken(t, srv.URL, "ada")
	key := issueKey(t, srv.URL, "ada", "")
	for name, bearer := range map[string]string{
		"unknown key":             auth.KeyPrefix + strings.Repeat("A", 43),
		"malformed key":           auth.KeyPrefix + "nope",
		"prefixed access token":   auth.KeyPrefix + token,
		"prefixed operator token": auth.KeyPrefix + "operator-token",
		"key with a suffix":       key.Key + "x",
	} {
		for _, path := range []string{"/v1/inboxes/inbox-a/messages", "/mcp"} {
			method, body := http.MethodGet, ""
			if path == "/mcp" {
				method, body = http.MethodPost, mcpListOf("inbox-a")
			}
			res := agentJSON(t, srv.URL, bearer, method, path, body)
			if res.StatusCode != http.StatusUnauthorized || mail.listed {
				t.Fatalf("%s on %s: %d listed %v", name, path, res.StatusCode, mail.listed)
			}
			_ = res.Body.Close()
		}
	}
	// The token without the prefix still works: the prefix, not the token, was refused.
	if res := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK {
		t.Fatalf("token %d", res.StatusCode)
	}
}

func TestKeyOnlyAgentIsSuspendedAndAStoreFailureIs503(t *testing.T) {
	db := newCredentialStore()
	srv, mail := keyServer(t, db, nil)
	key := issueKey(t, srv.URL, "kai", "")
	grantRead(t, srv.URL, "kai", "inbox-a")

	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/kai/suspend", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("suspend a key-only agent %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized || mail.listed {
		t.Fatalf("suspended key on rest %d listed %v", res.StatusCode, mail.listed)
	}
	if res := agentJSON(t, srv.URL, key.Key, http.MethodPost, "/mcp", mcpListOf("inbox-a")); res.StatusCode != http.StatusUnauthorized || mail.listed {
		t.Fatalf("suspended key on mcp %d listed %v", res.StatusCode, mail.listed)
	}

	db.setErrors(nil, errors.New("connection refused"))
	for _, path := range []string{"/v1/inboxes/inbox-a/messages", "/mcp"} {
		method, body := http.MethodGet, ""
		if path == "/mcp" {
			method, body = http.MethodPost, mcpListOf("inbox-a")
		}
		res := agentJSON(t, srv.URL, key.Key, method, path, body)
		if res.StatusCode != http.StatusServiceUnavailable || mail.listed || res.Header.Get("WWW-Authenticate") != "" {
			t.Fatalf("unreadable suspension on %s: %d listed %v", path, res.StatusCode, mail.listed)
		}
		_ = res.Body.Close()
	}
	db.setErrors(nil, nil)
	db.setKeyError(errors.New("connection refused"))
	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusServiceUnavailable || mail.listed {
		t.Fatalf("unreadable key %d listed %v", res.StatusCode, mail.listed)
	}
	db.setKeyError(nil)

	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/kai/resume", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("resume %d", res.StatusCode)
	}
	if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK {
		t.Fatalf("resumed key %d", res.StatusCode)
	}
}

func TestAgentRevokesOnlyTheKeyItCallsWith(t *testing.T) {
	srv, _ := keyServer(t, newCredentialStore(), nil)
	token := suspendTestAgentToken(t, srv.URL, "ada")
	first := issueKey(t, srv.URL, "ada", "one")
	second := issueKey(t, srv.URL, "ada", "two")
	bob := issueKey(t, srv.URL, "bob", "")

	for name, try := range map[string]struct{ bearer, id string }{
		"another key of the same agent": {first.Key, second.ID},
		"another agent's key":           {first.Key, bob.ID},
		"an unknown id":                 {first.Key, "unknown"},
		"its own key by access token":   {token, first.ID},
		"current by access token":       {token, "current"},
	} {
		res := agentJSON(t, srv.URL, try.bearer, http.MethodDelete, "/v1/keys/"+try.id, "")
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, res.StatusCode, readBody(t, res))
		}
		_ = res.Body.Close()
	}
	for _, key := range []issuedKey{first, second, bob} {
		if res := agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode == http.StatusUnauthorized {
			t.Fatalf("key %s stopped working after refused revokes", key.ID)
		}
	}

	if res := agentJSON(t, srv.URL, first.Key, http.MethodDelete, "/v1/keys/current", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke current %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, first.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key %d", res.StatusCode)
	}
	if res := agentJSON(t, srv.URL, second.Key, http.MethodDelete, "/v1/keys/"+second.ID, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke own key by id %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, bob.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("bob's key after ada revoked hers %d", res.StatusCode)
	}

	if res := operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/current", ""); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("operator current %d", res.StatusCode)
	}
	if res := operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/unknown", ""); res.StatusCode != http.StatusNotFound {
		t.Fatalf("operator unknown %d", res.StatusCode)
	}
	if res := operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/"+bob.ID, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("operator revoke %d", res.StatusCode)
	}
	if got := auditActions(t, srv.URL); got != "agent.create grant agent.key.create agent.key.create agent.key.create agent.key.revoke agent.key.revoke agent.key.revoke" {
		t.Fatalf("audit %q", got)
	}
}

func TestAgentHoldsAtMostTenKeys(t *testing.T) {
	srv, _ := keyServer(t, newCredentialStore(), nil)
	var keys []issuedKey
	for i := range service.MaxAgentKeys {
		keys = append(keys, issueKey(t, srv.URL, "ada", "key "+strconv.Itoa(i)))
	}
	res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/keys", `{}`)
	if body := readBody(t, res); res.StatusCode != http.StatusTooManyRequests || strings.Contains(body, auth.KeyPrefix) {
		t.Fatalf("eleventh key %d %s", res.StatusCode, body)
	}
	issueKey(t, srv.URL, "bob", "")
	if res := operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/"+keys[0].ID, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke %d", res.StatusCode)
	}
	issueKey(t, srv.URL, "ada", "after a revoke")
}

func TestKeyListShowsUseAndRevocationButNoKey(t *testing.T) {
	srv, _ := keyServer(t, newCredentialStore(), nil)
	used := issueKey(t, srv.URL, "ada", "used")
	revoked := issueKey(t, srv.URL, "ada", "revoked")
	issueKey(t, srv.URL, "bob", "other agent")
	if res := agentGet(t, srv.URL, used.Key, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("use %d", res.StatusCode)
	}
	if res := operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/"+revoked.ID, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke %d", res.StatusCode)
	}
	res := agentGet(t, srv.URL, "operator-token", "/v1/agents/ada/keys")
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list %d %s", res.StatusCode, body)
	}
	for _, secret := range []string{used.Key, revoked.Key, auth.KeyPrefix, `"key"`, "hash"} {
		if strings.Contains(body, secret) {
			t.Fatalf("list shows %q: %s", secret, body)
		}
	}
	var list struct {
		Keys []struct {
			ID         string `json:"id"`
			Label      string `json:"label"`
			CreatedAt  string `json:"createdAt"`
			LastUsedAt string `json:"lastUsedAt"`
			RevokedAt  string `json:"revokedAt"`
		} `json:"keys"`
	}
	mustJSON(t, agentGet(t, srv.URL, "operator-token", "/v1/agents/ada/keys"), &list)
	if len(list.Keys) != 2 {
		t.Fatalf("keys %+v", list.Keys)
	}
	for _, k := range list.Keys {
		switch k.ID {
		case used.ID:
			if k.LastUsedAt == "" || k.RevokedAt != "" || k.CreatedAt == "" || k.Label != "used" {
				t.Fatalf("used key %+v", k)
			}
		case revoked.ID:
			if k.LastUsedAt != "" || k.RevokedAt == "" {
				t.Fatalf("revoked key %+v", k)
			}
		default:
			t.Fatalf("listed another agent's key %+v", k)
		}
	}
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/keys", `{"label":"`+strings.Repeat("x", 101)+`"}`); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("long label %d", res.StatusCode)
	}
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/keys", ""); res.StatusCode != http.StatusCreated {
		t.Fatalf("no body %d %s", res.StatusCode, readBody(t, res))
	}
}

func TestKeyIsNotInTheRequestLogOrTheAuditLog(t *testing.T) {
	var logs bytes.Buffer
	db := newCredentialStore()
	srv, _ := keyServer(t, db, &logs)
	key := issueKey(t, srv.URL, "ada", "")
	grantRead(t, srv.URL, "ada", "inbox-a")
	for _, path := range []string{"/v1/inboxes/inbox-a/messages", "/v1/inboxes/inbox-b/messages", "/v1/audit"} {
		_ = agentGet(t, srv.URL, key.Key, path).Body.Close()
	}
	_ = agentJSON(t, srv.URL, key.Key, http.MethodPost, "/mcp", mcpListOf("inbox-a")).Body.Close()
	db.setKeyError(errors.New("connection refused"))
	_ = agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages").Body.Close()
	db.setKeyError(nil)
	_ = agentJSON(t, srv.URL, key.Key, http.MethodDelete, "/v1/keys/current", "").Body.Close()
	_ = agentGet(t, srv.URL, key.Key, "/v1/inboxes/inbox-a/messages").Body.Close()

	secret := strings.TrimPrefix(key.Key, auth.KeyPrefix)
	if logs.Len() == 0 || strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), auth.KeyPrefix) {
		t.Fatalf("request log holds the key: %s", logs.String())
	}
	audit := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/audit"))
	if strings.Contains(audit, secret) || strings.Contains(audit, auth.KeyPrefix) {
		t.Fatalf("audit log holds the key: %s", audit)
	}
	if !strings.Contains(audit, `"target":"ada `+key.ID+`"`) || !strings.Contains(audit, `"actor":"ada","action":"agent.key.revoke"`) {
		t.Fatalf("audit does not name the key id: %s", audit)
	}
}

func TestKeysAreOffWithoutADatabase(t *testing.T) {
	srv, _ := keyServer(t, nil, nil)
	res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/keys", `{}`)
	if body := readBody(t, res); res.StatusCode != http.StatusNotImplemented || !strings.Contains(body, "PostgreSQL") {
		t.Fatalf("issue without a database %d %s", res.StatusCode, body)
	}
	if res := agentGet(t, srv.URL, "operator-token", "/v1/agents/ada/keys"); res.StatusCode != http.StatusNotImplemented {
		t.Fatalf("list without a database %d", res.StatusCode)
	}
	if res := agentGet(t, srv.URL, auth.KeyPrefix+strings.Repeat("A", 43), "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("key without a database %d", res.StatusCode)
	}
}
