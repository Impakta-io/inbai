// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/api"
	"github.com/keystonelabs-hub/inbai/internal/events"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/mcp"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

func TestMCPServeExchangesAClientCredential(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"agent-token","expires_in":600,"token_type":"Bearer"}`))
		case "/v1/inboxes/inbox-a/messages":
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"messages":[{"id":"m","subject":"secret","preview":"body"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)
	stdin := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_messages","arguments":{"inbox":"inbox-a"}}}`,
	}, "\n"))
	var stdout, stderr bytes.Buffer
	code := mcpCmd([]string{"serve", "--config", path}, stdin, &stdout, &stderr, func(key string) string {
		switch key {
		case "INBAI_CLIENT_ID":
			return "id"
		case "INBAI_CLIENT_SECRET":
			return "secret"
		default:
			return ""
		}
	})
	if code != 0 {
		t.Fatalf("code %d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"protocolVersion":"2025-06-18"`) || !strings.Contains(stdout.String(), "secret") || !strings.Contains(stdout.String(), "externalContent") {
		t.Fatalf("stdout %s", stdout.String())
	}
	if gotAuth != "Bearer agent-token" {
		t.Fatalf("auth %q", gotAuth)
	}
}

func TestMCPServeRequiresACredential(t *testing.T) {
	path := writeOperatorConfig(t, "http://127.0.0.1:8787")
	var stdout, stderr bytes.Buffer
	code := mcpCmd([]string{"serve", "--config", path}, strings.NewReader(""), &stdout, &stderr, func(string) string { return "" })
	if code != 2 || !strings.Contains(stderr.String(), "missing credential") {
		t.Fatalf("code %d %s", code, stderr.String())
	}
}

func TestMCPStdioWaitFollowsTheEventCursor(t *testing.T) {
	log := &signalLog{Log: &store.Memory{}, read: make(chan struct{})}
	svc := service.New(nil)
	svc.SetFeed(events.New(log))
	srv := httptest.NewServer((&api.Server{Service: svc, Token: "operator-token"}).Handler())
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "operator-token"}}
	put := func(ids ...string) {
		t.Helper()
		records := make([]store.Record, len(ids))
		for i, id := range ids {
			records[i] = store.Record{MessageID: id, Kind: "created"}
		}
		if err := log.Put(context.Background(), "inbox-a", "", "", records); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(args string) string {
		raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait_for_message","arguments":{"inbox":"inbox-a",` + args + `}}}`
		got, _ := mcp.Dispatch(context.Background(), []byte(raw), box)
		return string(got)
	}
	put("m-old-1", "m-old-2")

	done := make(chan string, 1)
	go func() { done <- wait(`"timeoutSeconds":5`) }()
	<-log.read
	put("m-new")
	got := <-done
	if strings.Contains(got, "m-old") || !strings.Contains(got, `\"id\":\"m-new\"`) || !strings.Contains(got, `\"after\":3`) {
		t.Fatalf("wait without a cursor %s", got)
	}

	put("m-next")
	start := time.Now()
	got = wait(`"after":3,"timeoutSeconds":5`)
	if time.Since(start) > time.Second || strings.Contains(got, "m-new") || !strings.Contains(got, "m-next") || !strings.Contains(got, `\"after\":4`) {
		t.Fatalf("wait with a cursor %s after %s", got, time.Since(start))
	}

	got = wait(`"after":4,"timeoutSeconds":0.1`)
	if strings.Contains(got, `"isError"`) || !strings.Contains(got, `\"messages\":[]`) || !strings.Contains(got, `\"after\":4`) {
		t.Fatalf("wait timeout %s", got)
	}
}

func TestMCPStdioWaitEntriesCarryOnlyWhatAnEventHas(t *testing.T) {
	log := &signalLog{Log: &store.Memory{}, read: make(chan struct{})}
	svc := service.New(nil)
	svc.SetFeed(events.New(log))
	srv := httptest.NewServer((&api.Server{Service: svc, Token: "operator-token"}).Handler())
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "operator-token"}}
	records := []store.Record{{MessageID: "m-1", Kind: "created"}, {Kind: "resync"}}
	if err := log.Put(context.Background(), "inbox-a", "", "", records); err != nil {
		t.Fatal(err)
	}
	raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait_for_message","arguments":{"inbox":"inbox-a","after":0,"timeoutSeconds":5}}}`
	got, _ := mcp.Dispatch(context.Background(), []byte(raw), box)
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(got, &rpc); err != nil || len(rpc.Result.Content) != 2 {
		t.Fatalf("result %s: %v", got, err)
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(rpc.Result.Content[1].Text), &payload); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"id": "m-1", "kind": "created", "subject": "created"},
		{"id": "", "kind": "resync", "subject": "resync"},
	}
	if !reflect.DeepEqual(payload.Messages, want) {
		t.Fatalf("entries %v, want %v", payload.Messages, want)
	}
}

// signalLog closes read after the first head lookup, so a test knows the waiter has its cursor.
type signalLog struct {
	store.Log
	read chan struct{}
	once sync.Once
}

func (s *signalLog) Head(ctx context.Context, inbox string) (int64, error) {
	id, err := s.Log.Head(ctx, inbox)
	s.once.Do(func() { close(s.read) })
	return id, err
}

func TestMCPStdioListMessagesPassesTheCursorAndReturnsNext(t *testing.T) {
	var cursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"messages":[{"id":"m2","subject":"newer"}],"next":"m2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"messages":[{"id":"m1","subject":"older"}]}`))
	}))
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "t"}}
	call := func(args string) string {
		raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_messages","arguments":{` + args + `}}}`
		got, _ := mcp.Dispatch(context.Background(), []byte(raw), box)
		return string(got)
	}
	first := call(`"inbox":"inbox-a"`)
	if !strings.Contains(first, `newer`) || !strings.Contains(first, `next\":\"m2\"`) {
		t.Fatalf("first %s", first)
	}
	second := call(`"inbox":"inbox-a","cursor":"m2"`)
	if !strings.Contains(second, `older`) || !strings.Contains(second, `next\":\"\"`) {
		t.Fatalf("second %s", second)
	}
	if strings.Join(cursors, "|") != "|m2" {
		t.Fatalf("cursors %q", cursors)
	}
}

func TestMCPStdioListInboxesPassesTheRESTCursorBack(t *testing.T) {
	var cursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursors = append(cursors, r.URL.Query().Get("cursor"))
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"inboxes":[{"id":"a1","address":"a@x.test"}],"next":"YTE"}`))
			return
		}
		_, _ = w.Write([]byte(`{"inboxes":[{"id":"a2","address":"b@x.test"}]}`))
	}))
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "t"}}
	call := func(args string) string {
		raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_inboxes","arguments":{` + args + `}}}`
		got, _ := mcp.Dispatch(context.Background(), []byte(raw), box)
		return string(got)
	}
	first := call(``)
	if !strings.Contains(first, `a@x.test`) || !strings.Contains(first, `next\":\"YTE\"`) {
		t.Fatalf("first %s", first)
	}
	second := call(`"cursor":"YTE"`)
	if !strings.Contains(second, `b@x.test`) || !strings.Contains(second, `next\":\"\"`) {
		t.Fatalf("second %s", second)
	}
	if strings.Join(cursors, "|") != "|YTE" {
		t.Fatalf("cursors %q", cursors)
	}
}

// directBox answers Get from memory, as the HTTP /mcp transport does with the service layer's message.
type directBox struct {
	apiBox
	msg mailbackend.Message
}

func (d directBox) Get(context.Context, string, string) (mailbackend.Message, error) {
	return d.msg, nil
}

func TestMCPStdioListEntriesHaveNoAuthenticationKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"messages":[{"id":"m1","subject":"s"}]}`))
	}))
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "t"}}
	// list_messages takes no query: it declares none, so it would refuse one.
	for tool, args := range map[string]string{"list_messages": `{"inbox":"inbox-a"}`, "search_messages": `{"inbox":"inbox-a","query":"s"}`} {
		raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
		got, _ := mcp.Dispatch(context.Background(), []byte(raw), box)
		var rpc struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(got, &rpc); err != nil || len(rpc.Result.Content) == 0 {
			t.Fatalf("%s: %s %v", tool, got, err)
		}
		var page struct {
			Messages []map[string]any `json:"messages"`
		}
		text := rpc.Result.Content[len(rpc.Result.Content)-1].Text
		if err := json.Unmarshal([]byte(text), &page); err != nil || len(page.Messages) != 1 {
			t.Fatalf("%s: %s %v", tool, text, err)
		}
		if _, ok := page.Messages[0]["authentication"]; ok {
			t.Fatalf("%s entry has an authentication key: %v", tool, page.Messages[0])
		}
	}
}

func TestMCPStdioGetMessageMatchesTheHTTPShape(t *testing.T) {
	denied := false
	want := mailbackend.Message{
		ID: "m1", Subject: "hi", Preview: "p", Text: "body", From: "ada@example.com", ReplyTo: "r@example.com",
		ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		MessageID:  []string{"<a@x>"}, InReplyTo: []string{"<b@x>"}, References: []string{"<b@x>"},
		SenderAllowed:  &denied,
		Authentication: &mailbackend.Authentication{SPF: "pass", DKIM: "fail", DMARC: "none", Spam: "spam"},
		Attachments:    []mailbackend.Attachment{{Name: "a.txt", Type: "text/plain", Size: 3, BlobID: "blob1"}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(want)
	}))
	defer srv.Close()
	box := apiBox{client: apiClient{base: srv.URL, token: "t"}}
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_message","arguments":{"inbox":"inbox-a","messageId":"m1"}}}`)
	got, _ := mcp.Dispatch(context.Background(), raw, box)
	direct, _ := mcp.Dispatch(context.Background(), raw, directBox{apiBox: box, msg: want})
	if string(got) != string(direct) {
		t.Fatalf("stdio %s\nhttp   %s", got, direct)
	}
	// A read with nothing recorded keeps its empty object.
	empty := want
	empty.Authentication = &mailbackend.Authentication{}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(empty)
	}))
	defer srv2.Close()
	gotEmpty, _ := mcp.Dispatch(context.Background(), raw, apiBox{client: apiClient{base: srv2.URL, token: "t"}})
	if !strings.Contains(string(gotEmpty), `authentication\":{}`) {
		t.Errorf("read with no results lost its empty object: %s", gotEmpty)
	}
	for _, field := range []string{`senderAllowed\":false`, `spf\":\"pass`, `spam\":\"spam`} {
		if !strings.Contains(string(got), field) {
			t.Errorf("missing %s in %s", field, got)
		}
	}
}
