// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// domainMail is fakeMail that keeps the spec of every inbox it is asked to create.
type domainMail struct {
	*fakeMail
	specs []mailbackend.InboxSpec
}

func (m *domainMail) CreateInbox(_ context.Context, spec mailbackend.InboxSpec) (string, error) {
	m.specs = append(m.specs, spec)
	return "id-" + spec.Local + "-" + spec.Domain, nil
}

func (m *domainMail) CreateInboxes(_ context.Context, specs []mailbackend.InboxSpec) ([]string, error) {
	ids := make([]string, len(specs))
	for i, spec := range specs {
		m.specs = append(m.specs, spec)
		ids[i] = "id-" + spec.Local + "-" + spec.Domain
	}
	return ids, nil
}

// domainServer is inbaid with example.com as its config domain. db is nil for a server
// without a database.
func domainServer(t *testing.T, db *store.Postgres) (*httptest.Server, *domainMail) {
	t.Helper()
	mail := &domainMail{fakeMail: &fakeMail{}}
	svc := service.New(mail)
	if db != nil {
		svc.SetDB(db)
	}
	srv := httptest.NewServer((&Server{
		Service:   svc,
		Directory: auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787"),
		Token:     "operator-token",
		Issuer:    "http://127.0.0.1:8787",
		Domain:    "example.com",
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, mail
}

// creator returns the token of a new agent that holds permission on every inbox.
func creator(t *testing.T, base, name, permission string) string {
	t.Helper()
	token := agentToken(t, base, name)
	expectStatus(t, operatorJSON(t, base, http.MethodPost, "/v1/grants", `{"agent":"`+name+`","inbox":"*","permission":"`+permission+`"}`), http.StatusCreated, "grant "+permission)
	return token
}

func createdAddress(t *testing.T, res *http.Response, what string) string {
	t.Helper()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("%s: %d %s", what, res.StatusCode, readBody(t, res))
	}
	var out struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}
	mustJSON(t, res, &out)
	if out.ID == "" {
		t.Fatalf("%s: no id", what)
	}
	return out.Address
}

func TestCreateWithoutADomainUsesTheConfigDomain(t *testing.T) {
	srv, mail := domainServer(t, nil)
	ada := creator(t, srv.URL, "ada", "inbox:create")

	if got := createdAddress(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/inboxes", `{"localPart":"Hello"}`), "operator"); got != "hello@example.com" {
		t.Fatalf("operator address %q", got)
	}
	if got := createdAddress(t, agentJSON(t, srv.URL, ada, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`), "agent"); got != "ada-box@example.com" {
		t.Fatalf("agent address %q", got)
	}
	if got := createdAddress(t, agentJSON(t, srv.URL, ada, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-two","domain":"Example.COM"}`), "agent names the config domain"); got != "ada-two@example.com" {
		t.Fatalf("named config domain address %q", got)
	}
	for _, spec := range mail.specs {
		if spec.Domain != "" {
			t.Fatalf("the backend was given a domain for the config domain: %+v", mail.specs)
		}
	}

	res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/inboxes/generate", `{"prefix":"u","count":1}`)
	if body := readBody(t, res); res.StatusCode != http.StatusCreated || !strings.Contains(body, `"u00000@example.com"`) {
		t.Fatalf("generate %d %s", res.StatusCode, body)
	}
}

func TestCreateInAnotherDomainWithoutADatabaseIsRefused(t *testing.T) {
	srv, mail := domainServer(t, nil)
	ada := creator(t, srv.URL, "ada", "inbox:create")
	pat := creator(t, srv.URL, "pat", "inbox:provision")

	cases := []struct {
		what, token, path, body string
		status                  int
		detail                  string
	}{
		{"operator create", "operator-token", "/v1/inboxes", `{"localPart":"hello","domain":"second.example"}`, http.StatusBadRequest, "second.example has not been added"},
		{"operator generate", "operator-token", "/v1/inboxes/generate", `{"prefix":"u","count":1,"domain":"second.example"}`, http.StatusBadRequest, "second.example has not been added"},
		{"operator bad name", "operator-token", "/v1/inboxes", `{"localPart":"hello","domain":"not a domain"}`, http.StatusBadRequest, "not a domain name"},
		{"agent create", ada, "/v1/inboxes", `{"localPart":"hello","domain":"second.example"}`, http.StatusForbidden, "second.example is not open to agents"},
		{"agent with provision create", pat, "/v1/inboxes", `{"localPart":"hello","domain":"second.example"}`, http.StatusForbidden, "second.example is not open to agents"},
		{"agent generate", pat, "/v1/inboxes/generate", `{"prefix":"u","count":1,"domain":"second.example"}`, http.StatusForbidden, "second.example is not open to agents"},
	}
	for _, c := range cases {
		res := agentJSON(t, srv.URL, c.token, http.MethodPost, c.path, c.body)
		body := readBody(t, res)
		if res.StatusCode != c.status || !strings.Contains(body, c.detail) {
			t.Fatalf("%s: %d %s", c.what, res.StatusCode, body)
		}
	}
	// The MCP tool passes the domain on and gets the answer REST gives.
	mustRefuse(t, srv.URL, ada, "create_inbox", `{"name":"hello","domain":"second.example"}`, http.MethodPost, "/v1/inboxes", `{"localPart":"hello","domain":"second.example"}`)
	if len(mail.specs) != 0 {
		t.Fatalf("the backend was asked to create %+v", mail.specs)
	}
	if got := mustSucceed(t, srv.URL, ada, "create_inbox", `{"name":"hello","domain":"example.com"}`); got != `{"address":"hello@example.com","id":"id-hello-"}` {
		t.Fatalf("create_inbox in the config domain %s", got)
	}
}

func TestDomainRoutesNeedADatabaseAndTheOperator(t *testing.T) {
	srv, _ := domainServer(t, nil)
	ada := creator(t, srv.URL, "ada", "inbox:create")

	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/domains", ""},
		{http.MethodPut, "/v1/domains/second.example", `{}`},
		{http.MethodPut, "/v1/domains/second.example", `{"open":true}`},
	} {
		res := agentJSON(t, srv.URL, ada, c.method, c.path, c.body)
		if body := readBody(t, res); res.StatusCode != http.StatusForbidden {
			t.Fatalf("agent %s %s: %d %s", c.method, c.path, res.StatusCode, body)
		}
		res = operatorJSON(t, srv.URL, c.method, c.path, c.body)
		if body := readBody(t, res); res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Domain list unavailable") {
			t.Fatalf("operator %s %s: %d %s", c.method, c.path, res.StatusCode, body)
		}
	}
	expectStatus(t, call(t, srv.URL, http.MethodGet, "/v1/domains", "", "", ""), http.StatusUnauthorized, "no token")
}

func TestMeListsTheConfigDomainWithoutADatabase(t *testing.T) {
	srv, _ := domainServer(t, nil)
	ada := creator(t, srv.URL, "ada", "inbox:create")
	bob := agentToken(t, srv.URL, "bob")

	var me service.Me
	mustJSON(t, agentGet(t, srv.URL, ada, "/v1/me"), &me)
	if !reflect.DeepEqual(me.Domains, []string{"example.com"}) {
		t.Fatalf("creator domains %v", me.Domains)
	}
	mustJSON(t, agentGet(t, srv.URL, "operator-token", "/v1/me"), &me)
	if !reflect.DeepEqual(me.Domains, []string{"example.com"}) {
		t.Fatalf("operator domains %v", me.Domains)
	}
	if body := readBody(t, agentGet(t, srv.URL, bob, "/v1/me")); !strings.Contains(body, `"domains":[]`) {
		t.Fatalf("an agent that may not create inboxes sees %s", body)
	}
}

// TestDomainsAgainstPostgres runs the whole flow over HTTP against the real store: add,
// open, create, close. Each change is seen on the next request, with no new server.
func TestDomainsAgainstPostgres(t *testing.T) {
	db, conn := openSignInDB(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `TRUNCATE mail_domain`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `TRUNCATE mail_domain, access_grant, audit_event, idempotency`)
	})

	srv, mail := domainServer(t, db)
	ada := creator(t, srv.URL, "ada", "inbox:create")
	create := `{"localPart":"hello","domain":"second.example"}`
	refused := func(what string) string {
		t.Helper()
		res := agentJSON(t, srv.URL, ada, http.MethodPost, "/v1/inboxes", create)
		body := readBody(t, res)
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: %d %s", what, res.StatusCode, body)
		}
		return body
	}

	unknown := refused("before the domain is added")
	expectStatus(t, agentJSON(t, srv.URL, ada, http.MethodPut, "/v1/domains/second.example", `{"open":true}`), http.StatusForbidden, "agent opens a domain")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/domains/not%20a%20domain", `{}`), http.StatusBadRequest, "bad name")

	res := operatorJSON(t, srv.URL, http.MethodPut, "/v1/domains/Second.Example", `{}`)
	if body := readBody(t, res); res.StatusCode != http.StatusOK || !strings.Contains(body, `"name":"second.example"`) || !strings.Contains(body, `"open":false`) {
		t.Fatalf("add %d %s", res.StatusCode, body)
	}
	if got := refused("operator-only"); got != unknown {
		t.Fatalf("an operator-only domain answers %s, an unknown one %s", got, unknown)
	}
	if len(mail.specs) != 0 {
		t.Fatalf("the backend was asked to create %+v", mail.specs)
	}
	if got := createdAddress(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/inboxes", `{"localPart":"ops","domain":"second.example"}`), "operator in an operator-only domain"); got != "ops@second.example" {
		t.Fatalf("operator address %q", got)
	}

	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/domains/second.example", `{"open":true}`), http.StatusOK, "open")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/domains/second.example", `{}`), http.StatusOK, "add again")
	var list struct {
		Domains []service.Domain `json:"domains"`
	}
	mustJSON(t, agentGet(t, srv.URL, "operator-token", "/v1/domains"), &list)
	want := []service.Domain{{Name: "example.com", Open: true, Primary: true}, {Name: "second.example", Open: true}}
	if !reflect.DeepEqual(list.Domains, want) {
		t.Fatalf("list %+v", list.Domains)
	}
	expectStatus(t, agentGet(t, srv.URL, ada, "/v1/domains"), http.StatusForbidden, "agent lists domains")
	var me service.Me
	mustJSON(t, agentGet(t, srv.URL, ada, "/v1/me"), &me)
	if !reflect.DeepEqual(me.Domains, []string{"example.com", "second.example"}) {
		t.Fatalf("me domains %v", me.Domains)
	}

	if got := createdAddress(t, agentJSON(t, srv.URL, ada, http.MethodPost, "/v1/inboxes", create), "agent in an open domain"); got != "hello@second.example" {
		t.Fatalf("agent address %q", got)
	}
	if last := mail.specs[len(mail.specs)-1]; last.Local != "hello" || last.Domain != "second.example" {
		t.Fatalf("backend spec %+v", last)
	}
	if got := mustSucceed(t, srv.URL, ada, "create_inbox", `{"name":"over-mcp","domain":"second.example"}`); got != `{"address":"over-mcp@second.example","id":"id-over-mcp-second.example"}` {
		t.Fatalf("create_inbox in an open domain %s", got)
	}
	if got := mustSucceed(t, srv.URL, ada, "whoami", `{}`); !strings.Contains(got, `"domains":["example.com","second.example"]`) {
		t.Fatalf("whoami %s", got)
	}
	if got := listedInboxes(t, srv.URL, ada); len(got) != 2 {
		t.Fatalf("ada lists %v", got)
	}

	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/domains/second.example", `{"open":false}`), http.StatusOK, "close")
	create = `{"localPart":"again","domain":"second.example"}`
	refused("after close")
	mustJSON(t, agentGet(t, srv.URL, ada, "/v1/me"), &me)
	if !reflect.DeepEqual(me.Domains, []string{"example.com"}) {
		t.Fatalf("me domains after close %v", me.Domains)
	}
}
