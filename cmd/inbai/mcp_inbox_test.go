// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/api"
	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/mcp"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// inboxMail is the mail backend the inbox tools reach. Any other call panics on the nil embed.
type inboxMail struct {
	mailbackend.Backend
}

func (inboxMail) CreateInbox(_ context.Context, spec mailbackend.InboxSpec) (string, error) {
	return "id-" + spec.Local, nil
}
func (inboxMail) DeleteInbox(context.Context, string) error { return nil }
func (inboxMail) SenderAddresses(context.Context, string) ([]string, error) {
	return nil, nil
}
func (inboxMail) GetStorageQuota(context.Context, string) (mailbackend.StorageQuota, error) {
	return mailbackend.StorageQuota{LimitBytes: 1000, UsedBytes: 10}, nil
}
func (inboxMail) SetStorageQuota(context.Context, string, int64) error { return nil }

// inboxBoxes returns the two transports' boxes for the agent "ada" over one service, and the service.
// The stdio box goes through the REST API. The HTTP box calls the service the way /mcp does.
func inboxBoxes(t *testing.T) (stdio, direct mcp.Box, svc *service.Service) {
	t.Helper()
	dir := auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787")
	svc = service.New(inboxMail{})
	srv := httptest.NewServer((&api.Server{Service: svc, Directory: dir, Token: "operator-token", Issuer: "http://127.0.0.1:8787", Domain: "example.com"}).Handler())
	t.Cleanup(srv.Close)
	id, secret, err := dir.Create("ada", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := dir.Create("bob", false); err != nil {
		t.Fatal(err)
	}
	token, err := exchangeToken(context.Background(), srv.URL, id, secret)
	if err != nil {
		t.Fatal(err)
	}
	stdio = apiBox{client: apiClient{base: srv.URL, token: token}}
	direct = mcp.ServiceBox{
		Service: svc, Caller: service.Caller{Agent: "ada"}, Domain: "example.com", Identities: dir,
		Public: func(err error) error { return err },
	}
	return stdio, direct, svc
}

func toolCall(t *testing.T, box mcp.Box, name, args string) string {
	t.Helper()
	raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
	got, _ := mcp.Dispatch(context.Background(), []byte(raw), box)
	return string(got)
}

// sameResult calls a tool on both boxes and requires the same response.
func sameResult(t *testing.T, stdio, direct mcp.Box, name, args string) string {
	t.Helper()
	got, want := toolCall(t, stdio, name, args), toolCall(t, direct, name, args)
	if got != want {
		t.Fatalf("%s %s\nstdio %s\nhttp  %s", name, args, got, want)
	}
	return got
}

func TestMCPStdioToolListMatchesTheHTTPList(t *testing.T) {
	stdio, direct, _ := inboxBoxes(t)
	list := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	a, _ := mcp.Dispatch(context.Background(), list, stdio)
	b, _ := mcp.Dispatch(context.Background(), list, direct)
	if string(a) != string(b) {
		t.Fatalf("stdio %s\nhttp  %s", a, b)
	}
	for _, name := range []string{"whoami", "list_inboxes", "create_inbox", "delete_inbox", "share_inbox", "unshare_inbox", "get_allowlist", "set_allowlist", "get_quota"} {
		if !strings.Contains(string(a), `"name":"`+name+`"`) {
			t.Errorf("no tool %s", name)
		}
	}
	for _, name := range []string{"set_quota", "set_storage_quota", "create_agent", "create_key", "grant", "register"} {
		if strings.Contains(string(a), `"name":"`+name+`"`) {
			t.Errorf("unexpected tool %s", name)
		}
	}
}

func TestMCPStdioInboxToolsMatchTheHTTPShape(t *testing.T) {
	stdio, direct, svc := inboxBoxes(t)
	op := service.Caller{Operator: true}

	// Without inbox:create both refuse the create with the same text.
	denied := sameResult(t, stdio, direct, "create_inbox", `{"name":"ada-box"}`)
	if !strings.Contains(denied, `"isError":true`) {
		t.Fatalf("create without the grant %s", denied)
	}
	if err := svc.Grant(op, "ada", "*", service.PermCreate); err != nil {
		t.Fatal(err)
	}
	sameResult(t, stdio, direct, "whoami", `{}`)
	sameResult(t, stdio, direct, "list_inboxes", `{}`)

	// Each side creates a different inbox. The results match once the names are made equal.
	one := toolCall(t, stdio, "create_inbox", `{"name":"ada-one","idempotencyKey":"k1"}`)
	two := toolCall(t, direct, "create_inbox", `{"name":"ada-two","idempotencyKey":"k2"}`)
	if strings.Contains(one, `"isError"`) || strings.ReplaceAll(two, "ada-two", "ada-one") != one || !strings.Contains(one, `ada-one@example.com`) {
		t.Fatalf("create\nstdio %s\nhttp  %s", one, two)
	}
	// The same key finds the same inbox again over stdio. That is the header reaching the server.
	if again := toolCall(t, stdio, "create_inbox", `{"name":"ada-one","idempotencyKey":"k1"}`); again != one {
		t.Fatalf("retry %s", again)
	}
	listed := sameResult(t, stdio, direct, "list_inboxes", `{}`)
	for _, want := range []string{`id-ada-one`, `id-ada-two`, `owner`} {
		if !strings.Contains(listed, want) {
			t.Fatalf("list_inboxes lacks %s: %s", want, listed)
		}
	}
	sameResult(t, stdio, direct, "get_quota", `{"inbox":"id-ada-one"}`)
	sameResult(t, stdio, direct, "get_allowlist", `{"inbox":"id-ada-one"}`)
	set := sameResult(t, stdio, direct, "set_allowlist", `{"inbox":"id-ada-one","senders":["Example.com","ada@example.org"]}`)
	if !strings.Contains(set, `example.com`) {
		t.Fatalf("set_allowlist %s", set)
	}
	sameResult(t, stdio, direct, "get_allowlist", `{"inbox":"id-ada-one"}`)
	sameResult(t, stdio, direct, "set_allowlist", `{"inbox":"id-ada-one","senders":[]}`)
	sameResult(t, stdio, direct, "set_allowlist", `{"inbox":"id-ada-one","senders":"example.com"}`)

	// A share, a refused share, a repeat unshare, and deletes. Both sides give the same answer.
	if got := sameResult(t, stdio, direct, "share_inbox", `{"inbox":"id-ada-one","agent":"bob","permission":"read"}`); !strings.Contains(got, "shared") {
		t.Fatalf("share %s", got)
	}
	for _, args := range []string{
		`{"inbox":"id-ada-one","agent":"bob","permission":"manage"}`,
		`{"inbox":"id-ada-one","agent":"nobody","permission":"read"}`,
		`{"inbox":"id-ada-one","agent":"bob","permission":"owner"}`,
		`{"inbox":"id-ada-one","agent":"bob","permission":"nonsense"}`,
	} {
		if got := sameResult(t, stdio, direct, "share_inbox", args); !strings.Contains(got, `"isError":true`) {
			t.Fatalf("share %s was not refused: %s", args, got)
		}
	}
	sameResult(t, stdio, direct, "unshare_inbox", `{"inbox":"id-ada-one","agent":"bob","permission":"read"}`)
	sameResult(t, stdio, direct, "unshare_inbox", `{"inbox":"id-ada-one","agent":"bob","permission":"read"}`)
	for _, args := range []string{`{"inbox":"id-not-ada"}`, `{"inbox":"*"}`} {
		if got := sameResult(t, stdio, direct, "delete_inbox", args); !strings.Contains(got, `"isError":true`) {
			t.Fatalf("delete %s was not refused: %s", args, got)
		}
	}
	if got := toolCall(t, stdio, "delete_inbox", `{"inbox":"id-ada-one"}`); strings.Contains(got, `"isError"`) || !strings.Contains(got, "deleted") {
		t.Fatalf("delete %s", got)
	}
	if got := toolCall(t, direct, "delete_inbox", `{"inbox":"id-ada-two"}`); strings.Contains(got, `"isError"`) || !strings.Contains(got, "deleted") {
		t.Fatalf("delete %s", got)
	}
	if got := sameResult(t, stdio, direct, "list_inboxes", `{}`); !strings.Contains(got, `\"inboxes\":[]`) {
		t.Fatalf("list after delete %s", got)
	}
}

// A refused call over stdio carries the REST problem detail, which is the text the HTTP tool gives.
func TestMCPStdioRefusalIsTheRESTDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"title":"Forbidden","status":403,"detail":"agent ada lacks owner on inbox-b"}`))
	}))
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "t"}}
	got := toolCall(t, box, "delete_inbox", `{"inbox":"inbox-b"}`)
	var out struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil || !out.Result.IsError || out.Result.Content[0].Text != "agent ada lacks owner on inbox-b" {
		t.Fatalf("got %s %v", got, err)
	}
}
