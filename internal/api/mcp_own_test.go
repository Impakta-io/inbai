// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// ownMail counts account creates and records account deletes.
type ownMail struct {
	quotaMail
	mu      sync.Mutex
	creates int
	deleted []string
}

func (m *ownMail) CreateInbox(ctx context.Context, spec mailbackend.InboxSpec) (string, error) {
	m.mu.Lock()
	m.creates++
	m.mu.Unlock()
	return m.quotaMail.CreateInbox(ctx, spec)
}

func (m *ownMail) DeleteInbox(_ context.Context, id string) error {
	m.mu.Lock()
	m.deleted = append(m.deleted, id)
	m.mu.Unlock()
	return nil
}

func mcpOwnServer(t *testing.T) (*httptest.Server, *ownMail) {
	t.Helper()
	mail := &ownMail{quotaMail: quotaMail{
		fakeMail: fakeMail{id: "box-id", senders: map[string][]string{"box-id": {"ada-box@example.com"}}},
		quotas:   map[string]mailbackend.StorageQuota{"box-id": {LimitBytes: 1000, UsedBytes: 10}, "inbox-b": {LimitBytes: 2000, UsedBytes: 20}},
	}}
	srv := httptest.NewServer((&Server{
		Service:   service.New(mail),
		Directory: auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787"),
		Token:     "operator-token",
		Issuer:    "http://127.0.0.1:8787",
		Domain:    "example.com",
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, mail
}

// callTool calls one MCP tool and returns the first text block and whether the call was a tool error.
func callTool(t *testing.T, base, token, name, args string) (string, bool) {
	t.Helper()
	res := agentJSON(t, base, token, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s: status %d", name, res.StatusCode)
	}
	var out struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	mustJSON(t, res, &out)
	if len(out.Result.Content) == 0 {
		t.Fatalf("%s: no content", name)
	}
	return out.Result.Content[0].Text, out.Result.IsError
}

func mustSucceed(t *testing.T, base, token, name, args string) string {
	t.Helper()
	text, isErr := callTool(t, base, token, name, args)
	if isErr {
		t.Fatalf("%s %s: %s", name, args, text)
	}
	return text
}

// mustRefuse expects a tool error. When method is set, the error text must be the REST problem
// detail for the same call.
func mustRefuse(t *testing.T, base, token, name, args, method, path, body string) {
	t.Helper()
	text, isErr := callTool(t, base, token, name, args)
	if !isErr {
		t.Fatalf("%s %s was not refused: %s", name, args, text)
	}
	if method == "" {
		return
	}
	res := agentJSON(t, base, token, method, path, body)
	var problem struct {
		Detail string `json:"detail"`
	}
	status := res.StatusCode
	mustJSON(t, res, &problem)
	if status < 400 || problem.Detail != text {
		t.Fatalf("%s: tool error %q, REST %d detail %q", name, text, status, problem.Detail)
	}
}

func grantOverREST(t *testing.T, base, agent, inbox, perm string) {
	t.Helper()
	expectStatus(t, operatorJSON(t, base, http.MethodPost, "/v1/grants", `{"agent":"`+agent+`","inbox":"`+inbox+`","permission":"`+perm+`"}`), http.StatusCreated, "grant "+perm)
}

func TestMCPInboxToolsWorkWithTheGrantAndAreRefusedWithout(t *testing.T) {
	s, mail := mcpOwnServer(t)
	ada := agentToken(t, s.URL, "ada")
	bob := agentToken(t, s.URL, "bob")

	// No grant: whoami and list_inboxes still answer about the caller itself. Creating is refused.
	var me service.Me
	if err := json.Unmarshal([]byte(mustSucceed(t, s.URL, ada, "whoami", `{}`)), &me); err != nil || me.Agent != "ada" || me.CreateInboxes {
		t.Fatalf("whoami %+v %v", me, err)
	}
	if got := mustSucceed(t, s.URL, ada, "list_inboxes", `{}`); got != `{"inboxes":[],"next":""}` {
		t.Fatalf("list_inboxes %s", got)
	}
	mustRefuse(t, s.URL, ada, "create_inbox", `{"name":"ada-box"}`, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`)
	if mail.creates != 0 {
		t.Fatal("a create without inbox:create reached the mail server")
	}

	grantOverREST(t, s.URL, "ada", "*", "inbox:create")
	created := mustSucceed(t, s.URL, ada, "create_inbox", `{"name":"ada-box","idempotencyKey":"k1"}`)
	if created != `{"address":"ada-box@example.com","id":"box-id"}` {
		t.Fatalf("create_inbox %s", created)
	}
	// A retry with the same key finishes at the same inbox and does not create another account.
	if again := mustSucceed(t, s.URL, ada, "create_inbox", `{"name":"ada-box","idempotencyKey":"k1"}`); again != created || mail.creates != 1 {
		t.Fatalf("retry %s after %d creates", again, mail.creates)
	}
	if err := json.Unmarshal([]byte(mustSucceed(t, s.URL, ada, "whoami", `{}`)), &me); err != nil || !me.CreateInboxes || me.InboxesOwned != 1 || me.InboxLimit != service.DefaultInboxLimit {
		t.Fatalf("whoami after create %+v %v", me, err)
	}
	listed := mustSucceed(t, s.URL, ada, "list_inboxes", `{}`)
	for _, want := range []string{`"id":"box-id"`, `"address":"ada-box@example.com"`, `"owner"`, `"manage"`} {
		if !strings.Contains(listed, want) {
			t.Fatalf("list_inboxes lacks %s: %s", want, listed)
		}
	}

	// The owner holds manage and read: quota and allowlist work.
	if got := mustSucceed(t, s.URL, ada, "get_quota", `{"inbox":"box-id"}`); got != `{"limitBytes":1000,"usedBytes":10}` {
		t.Fatalf("get_quota %s", got)
	}
	if got := mustSucceed(t, s.URL, ada, "get_allowlist", `{"inbox":"box-id"}`); got != `{"senders":[],"set":false}` {
		t.Fatalf("get_allowlist %s", got)
	}
	if got := mustSucceed(t, s.URL, ada, "set_allowlist", `{"inbox":"box-id","senders":["Example.com"]}`); got != `{"senders":["example.com"],"set":true}` {
		t.Fatalf("set_allowlist %s", got)
	}

	// Bob holds nothing on the inbox.
	mustRefuse(t, s.URL, bob, "get_quota", `{"inbox":"box-id"}`, http.MethodGet, "/v1/inboxes/box-id/quota", "")
	mustRefuse(t, s.URL, bob, "get_allowlist", `{"inbox":"box-id"}`, http.MethodGet, "/v1/inboxes/box-id/allowlist", "")
	mustRefuse(t, s.URL, bob, "set_allowlist", `{"inbox":"box-id","senders":[]}`, http.MethodPut, "/v1/inboxes/box-id/allowlist", `{"senders":[]}`)
	mustRefuse(t, s.URL, bob, "share_inbox", `{"inbox":"box-id","agent":"bob","permission":"read"}`, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"bob","permission":"read"}`)
	mustRefuse(t, s.URL, bob, "unshare_inbox", `{"inbox":"box-id","agent":"bob","permission":"read"}`, http.MethodDelete, "/v1/inboxes/box-id/shares/bob/read", "")
	mustRefuse(t, s.URL, bob, "delete_inbox", `{"inbox":"box-id"}`, http.MethodDelete, "/v1/inboxes/box-id", "")
	if len(mail.deleted) != 0 {
		t.Fatal("a refused delete reached the mail server")
	}

	// Share read: bob may read the allowlist and quota, and still may not change, share, or delete.
	mustRefuse(t, s.URL, ada, "share_inbox", `{"inbox":"box-id","agent":"bob","permission":"manage"}`, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"bob","permission":"manage"}`)
	mustRefuse(t, s.URL, ada, "share_inbox", `{"inbox":"box-id","agent":"nobody","permission":"read"}`, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"nobody","permission":"read"}`)
	mustSucceed(t, s.URL, ada, "share_inbox", `{"inbox":"box-id","agent":"bob","permission":"read"}`)
	mustSucceed(t, s.URL, bob, "get_allowlist", `{"inbox":"box-id"}`)
	mustSucceed(t, s.URL, bob, "get_quota", `{"inbox":"box-id"}`)
	if got := mustSucceed(t, s.URL, bob, "list_inboxes", `{}`); !strings.Contains(got, `"permissions":["read"]`) {
		t.Fatalf("bob lists %s", got)
	}
	mustRefuse(t, s.URL, bob, "set_allowlist", `{"inbox":"box-id","senders":[]}`, http.MethodPut, "/v1/inboxes/box-id/allowlist", `{"senders":[]}`)
	mustRefuse(t, s.URL, bob, "share_inbox", `{"inbox":"box-id","agent":"ada","permission":"send"}`, http.MethodPost, "/v1/inboxes/box-id/shares", `{"agent":"ada","permission":"send"}`)
	mustRefuse(t, s.URL, bob, "delete_inbox", `{"inbox":"box-id"}`, http.MethodDelete, "/v1/inboxes/box-id", "")
	mustSucceed(t, s.URL, ada, "unshare_inbox", `{"inbox":"box-id","agent":"bob","permission":"read"}`)
	mustRefuse(t, s.URL, bob, "get_allowlist", `{"inbox":"box-id"}`, http.MethodGet, "/v1/inboxes/box-id/allowlist", "")

	mustSucceed(t, s.URL, ada, "delete_inbox", `{"inbox":"box-id"}`)
	if len(mail.deleted) != 1 || mail.deleted[0] != "box-id" {
		t.Fatalf("deleted %v", mail.deleted)
	}
	if got := mustSucceed(t, s.URL, ada, "list_inboxes", `{}`); got != `{"inboxes":[],"next":""}` {
		t.Fatalf("list after delete %s", got)
	}
	if got := auditActions(t, s.URL); !strings.Contains(got, "inbox.create allowlist.set inbox.share inbox.unshare inbox.delete") {
		t.Fatalf("audit %q", got)
	}
}

func TestMCPAgentCannotTouchAnotherAgentsInbox(t *testing.T) {
	s, mail := mcpOwnServer(t)
	ada := agentToken(t, s.URL, "ada")
	bob := agentToken(t, s.URL, "bob")
	for _, perm := range []string{"owner", "read", "manage", "delete"} {
		grantOverREST(t, s.URL, "ada", "inbox-a", perm)
		grantOverREST(t, s.URL, "bob", "inbox-b", perm)
	}
	mustSucceed(t, s.URL, bob, "set_allowlist", `{"inbox":"inbox-b","senders":["bob.example"]}`)

	listed := mustSucceed(t, s.URL, ada, "list_inboxes", `{}`)
	if !strings.Contains(listed, "inbox-a") || strings.Contains(listed, "inbox-b") {
		t.Fatalf("ada lists %s", listed)
	}
	mustRefuse(t, s.URL, ada, "get_quota", `{"inbox":"inbox-b"}`, http.MethodGet, "/v1/inboxes/inbox-b/quota", "")
	mustRefuse(t, s.URL, ada, "get_allowlist", `{"inbox":"inbox-b"}`, http.MethodGet, "/v1/inboxes/inbox-b/allowlist", "")
	mustRefuse(t, s.URL, ada, "set_allowlist", `{"inbox":"inbox-b","senders":[]}`, http.MethodPut, "/v1/inboxes/inbox-b/allowlist", `{"senders":[]}`)
	mustRefuse(t, s.URL, ada, "share_inbox", `{"inbox":"inbox-b","agent":"ada","permission":"read"}`, http.MethodPost, "/v1/inboxes/inbox-b/shares", `{"agent":"ada","permission":"read"}`)
	mustRefuse(t, s.URL, ada, "unshare_inbox", `{"inbox":"inbox-b","agent":"bob","permission":"read"}`, http.MethodDelete, "/v1/inboxes/inbox-b/shares/bob/read", "")
	mustRefuse(t, s.URL, ada, "delete_inbox", `{"inbox":"inbox-b"}`, http.MethodDelete, "/v1/inboxes/inbox-b", "")
	mustRefuse(t, s.URL, ada, "delete_inbox", `{"inbox":"*"}`, http.MethodDelete, "/v1/inboxes/*", "")

	if len(mail.deleted) != 0 {
		t.Fatalf("a refused delete reached the mail server: %v", mail.deleted)
	}
	if got := mustSucceed(t, s.URL, bob, "get_allowlist", `{"inbox":"inbox-b"}`); got != `{"senders":["bob.example"],"set":true}` {
		t.Fatalf("bob's allowlist changed: %s", got)
	}
	if got := mustSucceed(t, s.URL, bob, "list_inboxes", `{}`); !strings.Contains(got, "inbox-b") {
		t.Fatalf("bob lists %s", got)
	}
}
