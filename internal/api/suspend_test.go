// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

const mcpList = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_messages","arguments":{"inbox":"inbox-a"}}}`

func TestSuspendedAgentIsRejectedOnRESTAndMCP(t *testing.T) {
	db := newCredentialStore()
	srv, mail := suspendServer(t, db)
	token := suspendTestAgentToken(t, srv.URL, "ada")

	unknown := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/bob/suspend", "")
	if unknown.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown agent %d %s", unknown.StatusCode, readBody(t, unknown))
	}
	stopped := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/suspend", "")
	if stopped.StatusCode != http.StatusNoContent {
		t.Fatalf("suspend %d %s", stopped.StatusCode, readBody(t, stopped))
	}
	if res := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized || mail.listed {
		t.Fatalf("rest %d listed %v", res.StatusCode, mail.listed)
	}
	if res := agentJSON(t, srv.URL, token, http.MethodPost, "/mcp", mcpList); res.StatusCode != http.StatusUnauthorized || mail.listed {
		t.Fatalf("mcp %d listed %v", res.StatusCode, mail.listed)
	}
	if got := auditActions(t, srv.URL); got != "agent.create grant agent.suspend" {
		t.Fatalf("audit %q", got)
	}
}

func TestSuspendThatIsNotStoredFailsWithoutAudit(t *testing.T) {
	db := newCredentialStore()
	srv, _ := suspendServer(t, db)
	token := suspendTestAgentToken(t, srv.URL, "ada")

	db.setErrors(errors.New("connection refused"), nil)
	res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/suspend", "")
	if res.StatusCode < 400 {
		t.Fatalf("suspend %d", res.StatusCode)
	}
	db.setErrors(nil, nil)
	if got := auditActions(t, srv.URL); strings.Contains(got, "agent.suspend") {
		t.Fatalf("audit %q", got)
	}
	if res := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK {
		t.Fatalf("agent %d", res.StatusCode)
	}
}

func TestResumedAgentIsAcceptedOnRESTAndMCP(t *testing.T) {
	db := newCredentialStore()
	srv, _ := suspendServer(t, db)
	cred := suspendTestAgentCredential(t, srv.URL, "ada")
	token := exchangeTestToken(t, srv.URL, cred)

	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/bob/resume", ""); res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown agent %d %s", res.StatusCode, readBody(t, res))
	}
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/resume", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("resume when not suspended %d %s", res.StatusCode, readBody(t, res))
	}
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/suspend", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("suspend %d", res.StatusCode)
	}
	if res := agentJSON(t, srv.URL, token, http.MethodPost, "/v1/agents/ada/resume", ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("suspended agent resumed itself %d", res.StatusCode)
	}
	other := exchangeTestToken(t, srv.URL, suspendTestAgentCredential(t, srv.URL, "bob"))
	if res := agentJSON(t, srv.URL, other, http.MethodPost, "/v1/agents/ada/resume", ""); res.StatusCode != http.StatusForbidden {
		t.Fatalf("agent caller %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("still suspended %d", res.StatusCode)
	}

	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/resume", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("resume %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK {
		t.Fatalf("rest with the token issued before the suspension %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentJSON(t, srv.URL, token, http.MethodPost, "/mcp", mcpList); res.StatusCode != http.StatusOK {
		t.Fatalf("mcp %d %s", res.StatusCode, readBody(t, res))
	}
	if res := agentGet(t, srv.URL, exchangeTestToken(t, srv.URL, cred), "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusOK {
		t.Fatalf("rest with a new token %d", res.StatusCode)
	}
	if got := auditActions(t, srv.URL); got != "agent.create grant agent.resume agent.suspend agent.create grant agent.resume" {
		t.Fatalf("audit %q", got)
	}
}

func TestResumeThatIsNotStoredFailsWithoutAudit(t *testing.T) {
	db := newCredentialStore()
	srv, _ := suspendServer(t, db)
	token := suspendTestAgentToken(t, srv.URL, "ada")
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/suspend", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("suspend %d", res.StatusCode)
	}

	db.setResumeError(errors.New("connection refused"))
	res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/resume", "")
	if res.StatusCode < 500 {
		t.Fatalf("resume %d", res.StatusCode)
	}
	db.setResumeError(nil)
	if got := auditActions(t, srv.URL); strings.Contains(got, "agent.resume") {
		t.Fatalf("audit %q", got)
	}
	if res := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages"); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("agent %d", res.StatusCode)
	}
}

func TestTokenIsNotAcceptedWhenSuspensionCannotBeRead(t *testing.T) {
	db := newCredentialStore()
	srv, mail := suspendServer(t, db)
	token := suspendTestAgentToken(t, srv.URL, "ada")
	if res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/suspend", ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("suspend %d", res.StatusCode)
	}

	db.setErrors(nil, errors.New("connection refused"))
	rest := agentGet(t, srv.URL, token, "/v1/inboxes/inbox-a/messages")
	if rest.StatusCode != http.StatusServiceUnavailable || mail.listed {
		t.Fatalf("rest %d listed %v %s", rest.StatusCode, mail.listed, readBody(t, rest))
	}
	if rest.Header.Get("WWW-Authenticate") != "" {
		t.Fatal("an unavailable store should not be an authentication challenge")
	}
	mcp := agentJSON(t, srv.URL, token, http.MethodPost, "/mcp", mcpList)
	if mcp.StatusCode != http.StatusServiceUnavailable || mail.listed {
		t.Fatalf("mcp %d listed %v %s", mcp.StatusCode, mail.listed, readBody(t, mcp))
	}
}

func suspendServer(t *testing.T, db auth.Store) (*httptest.Server, *fakeMail) {
	t.Helper()
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "hello"}}}
	dir := auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787")
	dir.SetDB(db)
	srv := httptest.NewServer((&Server{
		Service:   service.New(mail),
		Directory: dir,
		Token:     "operator-token",
		Issuer:    "http://127.0.0.1:8787",
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, mail
}

func suspendTestAgentToken(t *testing.T, base, name string) string {
	t.Helper()
	return exchangeTestToken(t, base, suspendTestAgentCredential(t, base, name))
}

type testCredential struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// suspendTestAgentCredential creates an agent with read on inbox-a.
func suspendTestAgentCredential(t *testing.T, base, name string) testCredential {
	t.Helper()
	create := operatorJSON(t, base, http.MethodPost, "/v1/agents", `{"name":"`+name+`"}`)
	if create.StatusCode != http.StatusCreated {
		t.Fatalf("agent %d %s", create.StatusCode, readBody(t, create))
	}
	var cred testCredential
	mustJSON(t, create, &cred)
	grant := operatorJSON(t, base, http.MethodPost, "/v1/grants", `{"agent":"`+name+`","inbox":"inbox-a","permission":"read"}`)
	if grant.StatusCode != http.StatusCreated {
		t.Fatalf("grant %d %s", grant.StatusCode, readBody(t, grant))
	}
	return cred
}

// exchangeTestToken exchanges a client secret at /oauth/token and fails the test when it is refused.
func exchangeTestToken(t *testing.T, base string, cred testCredential) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {cred.ID}, "client_secret": {cred.Secret}}
	res, err := http.Post(base+"/oauth/token", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("token %d %s", res.StatusCode, readBody(t, res))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	mustJSON(t, res, &tok)
	if tok.AccessToken == "" {
		t.Fatal("no access token")
	}
	return tok.AccessToken
}

func auditActions(t *testing.T, base string) string {
	t.Helper()
	var page struct {
		Events []struct {
			Action string `json:"action"`
		} `json:"events"`
	}
	mustJSON(t, agentGet(t, base, "operator-token", "/v1/audit"), &page)
	var actions []string
	for _, row := range page.Events {
		actions = append(actions, row.Action)
	}
	return strings.Join(actions, " ")
}

// credentialStore is an auth.Store in memory that fails on demand.
type credentialStore struct {
	mu         sync.Mutex
	clients    map[string]string
	hashes     map[string][]byte
	suspended  map[string]bool
	keys       map[string]store.AgentKey
	keyHashes  map[string][]byte
	suspendErr error
	resumeErr  error
	readErr    error
	keyErr     error
}

func newCredentialStore() *credentialStore {
	return &credentialStore{
		clients: map[string]string{}, hashes: map[string][]byte{}, suspended: map[string]bool{},
		keys: map[string]store.AgentKey{}, keyHashes: map[string][]byte{},
	}
}

func (c *credentialStore) setKeyError(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keyErr = err
}

func (c *credentialStore) setErrors(suspend, read error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.suspendErr, c.readErr = suspend, read
}

func (c *credentialStore) setResumeError(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resumeErr = err
}

func (c *credentialStore) SaveClient(_ context.Context, id, agent string, hash []byte, _ bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clients[id], c.hashes[id] = agent, hash
	return nil
}

func (c *credentialStore) Client(_ context.Context, id string) (string, []byte, bool, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	agent, ok := c.clients[id]
	return agent, c.hashes[id], false, ok, nil
}

func (c *credentialStore) AgentExists(_ context.Context, agent string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range c.clients {
		if name == agent {
			return true, nil
		}
	}
	for _, key := range c.keys {
		if key.Agent == agent {
			return true, nil
		}
	}
	return false, nil
}

func (c *credentialStore) SuspendAgent(_ context.Context, agent string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.suspendErr != nil {
		return c.suspendErr
	}
	c.suspended[agent] = true
	return nil
}

func (c *credentialStore) ResumeAgent(_ context.Context, agent string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resumeErr != nil {
		return c.resumeErr
	}
	delete(c.suspended, agent)
	return nil
}

func (c *credentialStore) AgentSuspended(_ context.Context, agent string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readErr != nil {
		return false, c.readErr
	}
	return c.suspended[agent], nil
}

func (c *credentialStore) SaveAgentKey(_ context.Context, key store.AgentKey, hash []byte, limit int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := 0
	for _, k := range c.keys {
		if k.Agent == key.Agent && k.Revoked.IsZero() {
			held++
		}
	}
	if held >= limit {
		return store.ErrKeyLimit
	}
	c.keys[key.ID], c.keyHashes[key.ID] = key, hash
	return nil
}

func (c *credentialStore) AgentKeyByHash(_ context.Context, hash []byte) (store.AgentKey, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keyErr != nil {
		return store.AgentKey{}, false, c.keyErr
	}
	for id, h := range c.keyHashes {
		if bytes.Equal(h, hash) {
			return c.keys[id], true, nil
		}
	}
	return store.AgentKey{}, false, nil
}

func (c *credentialStore) AgentKeys(_ context.Context, agent string) ([]store.AgentKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []store.AgentKey
	for _, k := range c.keys {
		if k.Agent == agent {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

func (c *credentialStore) RevokeAgentKey(_ context.Context, id string, at time.Time) (store.AgentKey, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k, ok := c.keys[id]
	if !ok {
		return store.AgentKey{}, false, nil
	}
	if k.Revoked.IsZero() {
		k.Revoked = at
		c.keys[id] = k
	}
	return k, true, nil
}

func (c *credentialStore) TouchAgentKey(_ context.Context, id string, at, since time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, ok := c.keys[id]; ok && (k.LastUsed.IsZero() || k.LastUsed.Before(since)) {
		k.LastUsed = at
		c.keys[id] = k
	}
	return nil
}
