// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// boxMail creates an account per local part, as box-<local>, so two agents get two inboxes.
type boxMail struct {
	fakeMail
	mu sync.Mutex
}

func (b *boxMail) CreateInbox(_ context.Context, spec mailbackend.InboxSpec) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return "box-" + spec.Local, nil
}

func (b *boxMail) SenderAddresses(_ context.Context, account string) ([]string, error) {
	return []string{strings.TrimPrefix(account, "box-") + "@example.com"}, nil
}

type registered struct {
	Agent  string `json:"agent"`
	Key    string `json:"key"`
	MCPURL string `json:"mcpUrl"`
}

// openRegisterDB opens the test database under the lock the other database tests take and
// empties the tables registration reads.
func openRegisterDB(t *testing.T) *store.Postgres {
	t.Helper()
	dsn := os.Getenv("INBAI_TEST_DATABASE")
	if dsn == "" {
		t.Skip("INBAI_TEST_DATABASE is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(424242)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(424242)`)
		_ = conn.Close(context.Background())
	})
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := conn.Exec(ctx, `TRUNCATE registered_agent, connect_code, agent_key, agent_credential, agent_suspension, access_grant, audit_event, idempotency, inbox_cursor, reconnect_code`); err != nil {
		t.Fatal(err)
	}
	return db
}

// registerServer is inbaid in Stalwart mode with a database, as cmd/inbaid wires it.
func registerServer(t *testing.T, db *store.Postgres, logs io.Writer) *httptest.Server {
	t.Helper()
	svc := service.New(&boxMail{fakeMail: fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "secret", Preview: "body"}}}})
	svc.SetRegistration(true)
	dir := auth.NewDirectory([]byte("0123456789abcdef0123456789abcdef"), "https://inbai.example.com")
	if db != nil {
		svc.SetDB(db)
		dir.SetDB(db)
	}
	srv := httptest.NewServer((&Server{
		Service:   svc,
		Directory: dir,
		Token:     "operator-token",
		Issuer:    "https://inbai.example.com",
		Domain:    "example.com",
		Log:       logs,
	}).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func postRegister(t *testing.T, base, body string) *http.Response {
	t.Helper()
	res, err := http.Post(base+"/v1/register", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func rotateCode(t *testing.T, base string) string {
	t.Helper()
	res := operatorJSON(t, base, http.MethodPost, "/v1/connect-code/rotate", "")
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("rotate %d %s", res.StatusCode, readBody(t, res))
	}
	var state struct {
		Code string `json:"code"`
	}
	mustJSON(t, res, &state)
	return state.Code
}

func registerAgent(t *testing.T, base, body string) registered {
	t.Helper()
	res := postRegister(t, base, body)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("register %d %s", res.StatusCode, readBody(t, res))
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("registration may be cached: %q", res.Header.Get("Cache-Control"))
	}
	var got registered
	mustJSON(t, res, &got)
	return got
}

func TestRegisterOverRESTRefusesIDFieldsAndReturnsTheMCPURL(t *testing.T) {
	var logs bytes.Buffer
	srv := registerServer(t, openRegisterDB(t), &logs)
	code := rotateCode(t, srv.URL)
	// A body that tries to name the agent is refused, and it registers nobody.
	for _, field := range []string{"name", "agent", "id", "sub"} {
		res := postRegister(t, srv.URL, `{"code":"`+code+`","label":"laptop","`+field+`":"ada"}`)
		body := readBody(t, res)
		if res.StatusCode != http.StatusBadRequest || !strings.Contains(body, `unknown field \"`+field+`\"`) {
			t.Fatalf("%s: %d %s", field, res.StatusCode, body)
		}
	}
	if agents := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/agents")); !strings.Contains(agents, `"agents":[]`) {
		t.Fatalf("a refused body registered an agent: %s", agents)
	}
	got := registerAgent(t, srv.URL, `{"code":"`+code+`","label":"laptop"}`)
	if !strings.HasPrefix(got.Agent, auth.AgentIDPrefix) || !strings.HasPrefix(got.Key, auth.KeyPrefix) || got.MCPURL != "https://inbai.example.com/mcp" {
		t.Fatalf("registered %+v", got)
	}
	for _, chosen := range []string{"ada", "operator", "bob"} {
		if got.Agent == chosen {
			t.Fatalf("a body field named the agent %q", chosen)
		}
	}
	res := agentGet(t, srv.URL, got.Key, "/v1/me")
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, `"agent":"`+got.Agent+`"`) || !strings.Contains(body, `"label":"laptop"`) ||
		!strings.Contains(body, `"createInboxes":true`) || strings.Contains(body, `"operator"`) {
		t.Fatalf("me %d %s", res.StatusCode, body)
	}
	// The key works on /mcp as well.
	if res := agentJSON(t, srv.URL, got.Key, http.MethodPost, "/mcp", mcpListOf("box-none")); res.StatusCode != http.StatusOK {
		t.Fatalf("mcp %d", res.StatusCode)
	}

	// Neither the code nor the key reaches the request log or the audit log.
	if res := postRegister(t, srv.URL, `{"code":"`+otherCodeOf(code)+`"}`); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong code %d", res.StatusCode)
	}
	audit := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/audit"))
	for _, secret := range []string{code, strings.ReplaceAll(code, "-", ""), otherCodeOf(code), got.Key} {
		if strings.Contains(logs.String(), secret) || strings.Contains(audit, secret) {
			t.Fatalf("%q is in the request log or the audit log:\n%s\n%s", secret, logs.String(), audit)
		}
	}
	if !strings.Contains(audit, `"actor":"`+got.Agent+`","action":"agent.register","target":"`+got.Agent+` \"laptop\""`) ||
		!strings.Contains(audit, `"action":"connect-code.refused"`) {
		t.Fatalf("audit %s", audit)
	}
}

func otherCodeOf(code string) string {
	if strings.HasSuffix(code, "0") {
		return code[:len(code)-1] + "1"
	}
	return code[:len(code)-1] + "0"
}

func TestRegisterRefusalsOverREST(t *testing.T) {
	srv := registerServer(t, openRegisterDB(t), nil)
	// Before any code exists, every code is refused.
	res := postRegister(t, srv.URL, `{"code":"ABCD-EFGH-JKMN-PQRS"}`)
	expectStatus(t, res, http.StatusUnauthorized, "no code yet")
	code := rotateCode(t, srv.URL)

	res = postRegister(t, srv.URL, `{"code":"`+otherCodeOf(code)+`"}`)
	if body := readBody(t, res); res.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "connect code is wrong or registration is off") || res.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("wrong code %d %s", res.StatusCode, body)
	}
	expectStatus(t, postRegister(t, srv.URL, `not json`), http.StatusBadRequest, "not JSON")
	expectStatus(t, postRegister(t, srv.URL, `{"code":"`+code+`","label":"`+strings.Repeat("x", 61)+`"}`), http.StatusBadRequest, "long label")
	expectStatus(t, postRegister(t, srv.URL, `{"code":"`+code+`","label":"`+strings.Repeat("x", 5000)+`"}`), http.StatusRequestEntityTooLarge, "large body")

	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/connect-code/limit", `{"limit":1}`), http.StatusOK, "limit")
	registerAgent(t, srv.URL, `{"code":"`+code+`"}`)
	res = postRegister(t, srv.URL, `{"code":"`+code+`"}`)
	if body := readBody(t, res); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "agent limit reached") {
		t.Fatalf("limit %d %s", res.StatusCode, body)
	}
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/connect-code/limit", `{"limit":0}`), http.StatusOK, "no limit")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/connect-code/off", ""), http.StatusOK, "off")
	expectStatus(t, postRegister(t, srv.URL, `{"code":"`+code+`"}`), http.StatusUnauthorized, "right code while off")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/connect-code/on", ""), http.StatusOK, "on")
	registerAgent(t, srv.URL, `{"code":"`+code+`"}`)

	res = agentGet(t, srv.URL, "operator-token", "/v1/connect-code")
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, `"agents":2`) || !strings.Contains(body, `"refusedCodes":3`) ||
		!strings.Contains(body, `"agentLimit":0`) || !strings.Contains(body, `"enabled":true`) || strings.Contains(body, code) {
		t.Fatalf("state %d %s", res.StatusCode, body)
	}
}

func TestOnlyTheOperatorUsesTheConnectCodeAndAgentRoutes(t *testing.T) {
	srv := registerServer(t, openRegisterDB(t), nil)
	code := rotateCode(t, srv.URL)
	got := registerAgent(t, srv.URL, `{"code":"`+code+`"}`)
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/connect-code", ""},
		{http.MethodPost, "/v1/connect-code/rotate", ""},
		{http.MethodPost, "/v1/connect-code/on", ""},
		{http.MethodPost, "/v1/connect-code/off", ""},
		{http.MethodPut, "/v1/connect-code/limit", `{"limit":0}`},
		{http.MethodGet, "/v1/agents", ""},
		{http.MethodPost, "/v1/agents", `{"name":"eve"}`},
		{http.MethodPost, "/v1/agents/" + got.Agent + "/keys", `{}`},
	} {
		res := agentJSON(t, srv.URL, got.Key, route.method, route.path, route.body)
		if body := readBody(t, res); res.StatusCode != http.StatusForbidden || strings.Contains(body, `"code"`) {
			t.Fatalf("%s %s with a registered key: %d %s", route.method, route.path, res.StatusCode, body)
		}
	}
	var list struct {
		Agents []struct {
			Agent      string `json:"agent"`
			Registered bool   `json:"registered"`
		} `json:"agents"`
	}
	res := agentGet(t, srv.URL, "operator-token", "/v1/agents")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list %d", res.StatusCode)
	}
	mustJSON(t, res, &list)
	if len(list.Agents) != 1 || list.Agents[0].Agent != got.Agent || !list.Agents[0].Registered {
		t.Fatalf("agents %+v", list.Agents)
	}
	// The operator suspends a registered agent like any other.
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/"+got.Agent+"/suspend", ""), http.StatusNoContent, "suspend")
	expectStatus(t, agentGet(t, srv.URL, got.Key, "/v1/me"), http.StatusUnauthorized, "suspended key")
}

func TestRegistrationIsUnavailableWithoutADatabase(t *testing.T) {
	srv := registerServer(t, nil, nil)
	res := postRegister(t, srv.URL, `{"code":"ABCD-EFGH-JKMN-PQRS","label":"x"}`)
	if body := readBody(t, res); res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "PostgreSQL") {
		t.Fatalf("register %d %s", res.StatusCode, body)
	}
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/connect-code/rotate", ""), http.StatusServiceUnavailable, "rotate")
	expectStatus(t, agentGet(t, srv.URL, "operator-token", "/v1/agents"), http.StatusNotImplemented, "agent list")
}

func TestUnauthorizedNamesTheRegisterRoute(t *testing.T) {
	srv := registerServer(t, nil, nil)
	for _, path := range []string{"/mcp", "/v1/me", "/v1/inboxes"} {
		res := agentGet(t, srv.URL, "not-a-token", path)
		body := readBody(t, res)
		if res.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "POST https://inbai.example.com/v1/register") {
			t.Fatalf("%s %d %s", path, res.StatusCode, body)
		}
	}
}

// Two agents that registered with the same code are two agents: neither reads, lists,
// shares, or deletes the other's inbox.
func TestRegisteredAgentsAreIsolated(t *testing.T) {
	srv := registerServer(t, openRegisterDB(t), nil)
	code := rotateCode(t, srv.URL)
	ada := registerAgent(t, srv.URL, `{"code":"`+code+`","label":"ada"}`)
	bob := registerAgent(t, srv.URL, `{"code":"`+code+`","label":"ada"}`)
	if ada.Agent == bob.Agent || ada.Key == bob.Key {
		t.Fatalf("two registrations share %q", ada.Agent)
	}
	expectStatus(t, agentJSON(t, srv.URL, ada.Key, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`), http.StatusCreated, "ada creates")
	expectStatus(t, agentJSON(t, srv.URL, bob.Key, http.MethodPost, "/v1/inboxes", `{"localPart":"bob-box"}`), http.StatusCreated, "bob creates")
	if got := listedInboxes(t, srv.URL, bob.Key); len(got) != 1 || got["box-bob-box bob-box@example.com"] == nil {
		t.Fatalf("bob lists %v", got)
	}
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/inboxes/box-ada-box/messages", ""},
		{http.MethodGet, "/v1/inboxes/box-ada-box/messages/m", ""},
		{http.MethodPost, "/v1/inboxes/box-ada-box/messages", `{"to":"x@example.net","subject":"s"}`},
		{http.MethodPost, "/v1/inboxes/box-ada-box/messages/m/reply", `{"text":"t"}`},
		{http.MethodDelete, "/v1/inboxes/box-ada-box/messages/m", ""},
		{http.MethodPost, "/v1/inboxes/box-ada-box/shares", `{"agent":"` + bob.Agent + `","permission":"read"}`},
		{http.MethodDelete, "/v1/inboxes/box-ada-box", ""},
		{http.MethodGet, "/v1/inboxes/box-ada-box/allowlist", ""},
	} {
		res := agentJSON(t, srv.URL, bob.Key, route.method, route.path, route.body)
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("bob: %s %s %d %s", route.method, route.path, res.StatusCode, readBody(t, res))
		}
		_ = res.Body.Close()
	}
	denied := agentJSON(t, srv.URL, bob.Key, http.MethodPost, "/mcp", mcpListOf("box-ada-box"))
	if body := readBody(t, denied); !strings.Contains(body, `"isError":true`) {
		t.Fatalf("bob over mcp %s", body)
	}
	// Ada shares read with bob by his generated id, and bob reads; that is all he gets.
	expectStatus(t, agentJSON(t, srv.URL, ada.Key, http.MethodPost, "/v1/inboxes/box-ada-box/shares", `{"agent":"`+bob.Agent+`","permission":"read"}`), http.StatusCreated, "share")
	expectStatus(t, agentGet(t, srv.URL, bob.Key, "/v1/inboxes/box-ada-box/messages"), http.StatusOK, "shared read")
	expectStatus(t, agentJSON(t, srv.URL, bob.Key, http.MethodDelete, "/v1/inboxes/box-ada-box", ""), http.StatusForbidden, "shared delete")
}

// postRegisterFrom posts to /v1/register as the proxy on this host does for a client at from.
func postRegisterFrom(t *testing.T, base, from, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/v1/register", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", from)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Wrong connect codes count per client address. The limited address is refused even with the
// right code; another address registers.
func TestWrongConnectCodesAreLimited(t *testing.T) {
	srv := registerServer(t, openRegisterDB(t), nil)
	code := rotateCode(t, srv.URL)
	for range failureLimit {
		expectStatus(t, postRegisterFrom(t, srv.URL, "203.0.113.70", `{"code":"`+otherCodeOf(code)+`"}`), http.StatusUnauthorized, "wrong code")
	}
	res := postRegisterFrom(t, srv.URL, "203.0.113.70", `{"code":"`+code+`"}`)
	if body := readBody(t, res); res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "60" {
		t.Fatalf("limited address %d %s", res.StatusCode, body)
	}
	expectStatus(t, postRegisterFrom(t, srv.URL, "203.0.113.71", `{"code":"`+code+`"}`), http.StatusCreated, "other address")
	// The operator's own calls on this host are never limited.
	for range failureLimit {
		expectStatus(t, postRegister(t, srv.URL, `{"code":"`+otherCodeOf(code)+`"}`), http.StatusUnauthorized, "wrong code from loopback")
	}
	registerAgent(t, srv.URL, `{"code":"`+code+`"}`)
}
