// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

func ownServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer((&Server{
		Service: service.New(&fakeMail{
			id:       "box-id",
			messages: []mailbackend.Message{{ID: "m", Subject: "secret"}},
			senders:  map[string][]string{"box-id": {"ada-box@example.com"}},
		}),
		Directory: auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787"),
		Token:     "operator-token",
		Issuer:    "http://127.0.0.1:8787",
		Domain:    "example.com",
	}).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func listedInboxes(t *testing.T, base, token string) map[string][]string {
	t.Helper()
	var page struct {
		Inboxes []struct {
			ID          string   `json:"id"`
			Address     string   `json:"address"`
			Permissions []string `json:"permissions"`
		} `json:"inboxes"`
	}
	res := agentGet(t, base, token, "/v1/inboxes")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list %d %s", res.StatusCode, readBody(t, res))
	}
	mustJSON(t, res, &page)
	out := map[string][]string{}
	for _, inbox := range page.Inboxes {
		out[inbox.ID+" "+inbox.Address] = inbox.Permissions
	}
	return out
}

func expectStatus(t *testing.T, res *http.Response, want int, what string) {
	t.Helper()
	if res.StatusCode != want {
		t.Fatalf("%s: %d, want %d: %s", what, res.StatusCode, want, readBody(t, res))
	}
	_ = res.Body.Close()
}

func TestOwnerCreatesSharesAndDeletesOverREST(t *testing.T) {
	s := ownServer(t)
	ada := agentToken(t, s.URL, "ada")
	bob := agentToken(t, s.URL, "bob")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`), http.StatusForbidden, "create without inbox:create")
	expectStatus(t, operatorJSON(t, s.URL, http.MethodPost, "/v1/grants", `{"agent":"ada","inbox":"*","permission":"inbox:create"}`), http.StatusCreated, "grant inbox:create")

	var me service.Me
	mustJSON(t, agentGet(t, s.URL, ada, "/v1/me"), &me)
	if me.Agent != "ada" || !me.CreateInboxes || me.InboxLimit != service.DefaultInboxLimit || me.InboxesOwned != 0 {
		t.Fatalf("me %+v", me)
	}
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes", `{"localPart":"postmaster"}`), http.StatusConflict, "role name")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes", `{"localPart":"x"}`), http.StatusBadRequest, "short name")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`), http.StatusCreated, "create")

	all := []string{"delete", "manage", "owner", "read", "reply", "send"}
	if got := listedInboxes(t, s.URL, ada); !reflect.DeepEqual(got, map[string][]string{"box-id ada-box@example.com": all}) {
		t.Fatalf("ada lists %v", got)
	}
	if got := listedInboxes(t, s.URL, bob); len(got) != 0 {
		t.Fatalf("bob lists %v", got)
	}
	expectStatus(t, agentGet(t, s.URL, bob, "/v1/inboxes/box-id/messages"), http.StatusForbidden, "bob reads before a share")

	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"bob","permission":"manage"}`), http.StatusForbidden, "share manage")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"nobody","permission":"read"}`), http.StatusNotFound, "share to unknown agent")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"bob","permission":"read"}`), http.StatusCreated, "share read")
	expectStatus(t, agentGet(t, s.URL, bob, "/v1/inboxes/box-id/messages"), http.StatusOK, "bob reads after the share")
	if got := listedInboxes(t, s.URL, bob); !reflect.DeepEqual(got, map[string][]string{"box-id ada-box@example.com": {"read"}}) {
		t.Fatalf("bob lists %v", got)
	}
	expectStatus(t, agentJSON(t, s.URL, bob, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"ada","permission":"send"}`), http.StatusForbidden, "bob reshares")
	expectStatus(t, agentJSON(t, s.URL, bob, http.MethodDelete, "/v1/inboxes/box-id/shares/bob/read", ""), http.StatusForbidden, "bob unshares")
	expectStatus(t, agentJSON(t, s.URL, bob, http.MethodDelete, "/v1/inboxes/box-id", ""), http.StatusForbidden, "bob deletes")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodDelete, "/v1/inboxes/box-id/shares/bob/read", ""), http.StatusNoContent, "unshare")
	expectStatus(t, agentGet(t, s.URL, bob, "/v1/inboxes/box-id/messages"), http.StatusForbidden, "bob reads after the unshare")

	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodPut, "/v1/inboxes/box-id/quota", `{"limitBytes":0}`), http.StatusForbidden, "owner clears the quota")
	expectStatus(t, agentJSON(t, s.URL, ada, http.MethodDelete, "/v1/inboxes/box-id", ""), http.StatusNoContent, "owner deletes")
	if got := listedInboxes(t, s.URL, ada); len(got) != 0 {
		t.Fatalf("ada lists %v after the delete", got)
	}
	if got := auditActions(t, s.URL); got != "agent.create agent.create grant inbox.create inbox.share inbox.unshare inbox.delete" {
		t.Fatalf("audit %q", got)
	}
	expectStatus(t, agentGet(t, s.URL, ada, "/v1/audit"), http.StatusForbidden, "agent reads the audit log")
	var op map[string]any
	mustJSON(t, agentGet(t, s.URL, "operator-token", "/v1/me"), &op)
	if raw, _ := json.Marshal(op); op["operator"] != true || op["agent"] != nil {
		t.Fatalf("operator me %s", raw)
	}
}

func TestSuspendedOwnerCanDoNoneOfIt(t *testing.T) {
	db := newCredentialStore()
	srv, _ := suspendServer(t, db)
	ada := suspendTestAgentToken(t, srv.URL, "ada")
	suspendTestAgentToken(t, srv.URL, "bob")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/grants", `{"agent":"ada","inbox":"*","permission":"inbox:create"}`), http.StatusCreated, "grant inbox:create")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/grants", `{"agent":"ada","inbox":"inbox-a","permission":"owner"}`), http.StatusCreated, "grant owner")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/ada/suspend", ""), http.StatusNoContent, "suspend")
	before := auditActions(t, srv.URL)
	calls := []struct{ method, path, body string }{
		{http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`},
		{http.MethodGet, "/v1/inboxes", ""},
		{http.MethodGet, "/v1/me", ""},
		{http.MethodPost, "/v1/inboxes/inbox-a/shares", `{"agent":"bob","permission":"read"}`},
		{http.MethodDelete, "/v1/inboxes/inbox-a/shares/bob/read", ""},
		{http.MethodDelete, "/v1/inboxes/inbox-a", ""},
	}
	for _, call := range calls {
		expectStatus(t, agentJSON(t, srv.URL, ada, call.method, call.path, call.body), http.StatusUnauthorized, call.method+" "+call.path)
	}
	if after := auditActions(t, srv.URL); after != before {
		t.Fatalf("a suspended agent changed the audit log: %q", after)
	}
}
