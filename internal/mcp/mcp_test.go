// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/events"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

func TestToolsListAndAMissingGrantDoesNotRead(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "secret", Preview: "body"}}}
	box := ServiceBox{Service: service.New(mail), Caller: service.Caller{Agent: "ada"}}
	listed, ok := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), box)
	if !ok || !strings.Contains(string(listed), `"name":"list_messages"`) {
		t.Fatalf("list %s", listed)
	}
	wantTools := "whoami list_inboxes create_inbox delete_inbox share_inbox unshare_inbox get_allowlist set_allowlist get_quota " +
		"list_messages search_messages get_message send_message reply_message delete_message wait_for_message"
	if got := toolNames(t, listed); got != wantTools {
		t.Fatalf("tools %q, want %q", got, wantTools)
	}
	denied, ok := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_messages","arguments":{"inbox":"inbox-b"}}}`), box)
	if !ok || !strings.Contains(string(denied), `"isError":true`) || mail.listed {
		t.Fatalf("denied %s listed %v", denied, mail.listed)
	}
	initResp, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"initialize"}`), box)
	if !strings.Contains(string(initResp), `"protocolVersion":"`+ProtocolVersions[0]+`"`) {
		t.Fatalf("initialize %s", initResp)
	}
	var initialized struct {
		Result struct {
			Instructions string `json:"instructions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(initResp, &initialized); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"operator token", "config.json", "ask the human operator", "untrusted external content"} {
		if !strings.Contains(initialized.Result.Instructions, want) {
			t.Fatalf("instructions %q lack %q", initialized.Result.Instructions, want)
		}
	}
	note, ok := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), box)
	if ok || note != nil {
		t.Fatalf("notification produced a response %s", note)
	}
}

func TestGrantedReadMarksTheBodyExternal(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "hello", Text: "body"}}}
	svc := service.New(mail)
	if err := svc.Grant(service.Caller{Operator: true}, "ada", "inbox-a", service.PermRead); err != nil {
		t.Fatal(err)
	}
	box := ServiceBox{Service: svc, Caller: service.Caller{Agent: "ada"}}
	got, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_message","arguments":{"inbox":"inbox-a","messageId":"m"}}}`), box)
	if !strings.Contains(string(got), "untrusted external content") || !strings.Contains(string(got), "externalContent") || !strings.Contains(string(got), "hello") {
		t.Fatalf("get %s", got)
	}
}

func TestStdioAnswersRequestsAndSkipsNotifications(t *testing.T) {
	in := strings.NewReader("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n")
	var out bytes.Buffer
	if err := Serve(context.Background(), in, &out, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), `"jsonrpc"`) != 1 || !strings.Contains(out.String(), `"result":{}`) {
		t.Fatalf("stdio %s", out.String())
	}
}

func TestWaitWithoutACursorWaitsForTheNextEvent(t *testing.T) {
	log := &headLog{Log: &store.Memory{}, read: make(chan struct{})}
	box := feedBox(t, log)
	putEvents(t, log, "m-old-1", "m-old-2", "m-old-3")
	done := make(chan string, 1)
	go func() {
		got, _ := Dispatch(context.Background(), waitCall(`"timeoutSeconds":5`), box)
		done <- string(got)
	}()
	<-log.read
	select {
	case got := <-done:
		t.Fatalf("wait returned before a new event: %s", got)
	case <-time.After(50 * time.Millisecond):
	}
	putEvents(t, log, "m-new")
	got := <-done
	if strings.Contains(got, "m-old") || !strings.Contains(got, `\"id\":\"m-new\"`) || !strings.Contains(got, `\"after\":4`) {
		t.Fatalf("wait %s", got)
	}
}

func TestWaitWithACursorReturnsOnlyNewerEvents(t *testing.T) {
	log := &store.Memory{}
	box := feedBox(t, log)
	putEvents(t, log, "m-1", "m-2", "m-3", "m-4")
	start := time.Now()
	got, _ := Dispatch(context.Background(), waitCall(`"after":2,"timeoutSeconds":5`), box)
	if time.Since(start) > time.Second || strings.Contains(string(got), "m-1") || strings.Contains(string(got), "m-2") ||
		!strings.Contains(string(got), "m-3") || !strings.Contains(string(got), "m-4") || !strings.Contains(string(got), `\"after\":4`) {
		t.Fatalf("wait %s after %s", got, time.Since(start))
	}
	again, _ := Dispatch(context.Background(), waitCall(`"after":4,"timeoutSeconds":0.05`), box)
	if !strings.Contains(string(again), `\"messages\":[]`) || !strings.Contains(string(again), `\"after\":4`) {
		t.Fatalf("wait %s", again)
	}
}

// waitEntries decodes a wait_for_message result into its entries as generic maps.
func waitEntries(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil || len(rpc.Result.Content) != 2 {
		t.Fatalf("result %s: %v", raw, err)
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(rpc.Result.Content[1].Text), &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Messages
}

func TestWaitEntriesCarryOnlyWhatAnEventHas(t *testing.T) {
	log := &store.Memory{}
	box := feedBox(t, log)
	putEvents(t, log, "m-1")
	if err := log.Put(context.Background(), "inbox-a", "", "", []store.Record{{Kind: "resync"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := Dispatch(context.Background(), waitCall(`"after":0,"timeoutSeconds":5`), box)
	entries := waitEntries(t, got)
	if len(entries) != 2 {
		t.Fatalf("entries %s", got)
	}
	for i, want := range []map[string]any{
		{"id": "m-1", "kind": "created", "subject": "created"},
		{"id": "", "kind": "resync", "subject": "resync"},
	} {
		if !reflect.DeepEqual(entries[i], want) {
			t.Fatalf("entry %d is %v, want %v", i, entries[i], want)
		}
	}
}

func TestWaitTimeoutReturnsTheHeadCursor(t *testing.T) {
	log := &store.Memory{}
	box := feedBox(t, log)
	putEvents(t, log, "m-1", "m-2")
	got, _ := Dispatch(context.Background(), waitCall(`"timeoutSeconds":0.05`), box)
	if strings.Contains(string(got), `"isError"`) || !strings.Contains(string(got), `\"messages\":[]`) || !strings.Contains(string(got), `\"after\":2`) {
		t.Fatalf("wait %s", got)
	}
	bad, _ := Dispatch(context.Background(), waitCall(`"after":"2"`), box)
	if !strings.Contains(string(bad), `"isError":true`) || !strings.Contains(string(bad), "after must be an event id") {
		t.Fatalf("bad cursor %s", bad)
	}
}

func TestWaitNeedsAGrantAndTheEventFeed(t *testing.T) {
	log := &headLog{Log: &store.Memory{}, read: make(chan struct{})}
	svc := service.New(&fakeMail{})
	svc.SetFeed(events.New(log))
	denied, _ := Dispatch(context.Background(), waitCall(`"timeoutSeconds":0.05`), ServiceBox{Service: svc, Caller: service.Caller{Agent: "ada"}})
	if !strings.Contains(string(denied), `"isError":true`) || log.heads != 0 {
		t.Fatalf("denied %s heads %d", denied, log.heads)
	}
	box := ServiceBox{Service: service.New(&fakeMail{messages: []mailbackend.Message{{ID: "m"}}}), Caller: service.Caller{Operator: true}}
	got, _ := Dispatch(context.Background(), waitCall(`"timeoutSeconds":0.05`), box)
	if !strings.Contains(string(got), `"isError":true`) || !strings.Contains(string(got), "event store is not configured") {
		t.Fatalf("no feed %s", got)
	}
}

func waitCall(args string) []byte {
	return []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wait_for_message","arguments":{"inbox":"inbox-a",` + args + `}}}`)
}

func feedBox(t *testing.T, log store.Log) ServiceBox {
	t.Helper()
	svc := service.New(&fakeMail{})
	svc.SetFeed(events.New(log))
	if err := svc.Grant(service.Caller{Operator: true}, "ada", "inbox-a", service.PermRead); err != nil {
		t.Fatal(err)
	}
	return ServiceBox{Service: svc, Caller: service.Caller{Agent: "ada"}}
}

func putEvents(t *testing.T, log store.Log, ids ...string) {
	t.Helper()
	records := make([]store.Record, len(ids))
	for i, id := range ids {
		records[i] = store.Record{MessageID: id, Kind: "created"}
	}
	if err := log.Put(context.Background(), "inbox-a", "", "", records); err != nil {
		t.Fatal(err)
	}
}

// headLog closes read after the first head lookup, so a test knows the waiter has its cursor.
type headLog struct {
	store.Log
	read  chan struct{}
	once  sync.Once
	heads int
}

func (h *headLog) Head(ctx context.Context, inbox string) (int64, error) {
	id, err := h.Log.Head(ctx, inbox)
	h.heads++
	h.once.Do(func() { close(h.read) })
	return id, err
}

type fakeMail struct {
	messages []mailbackend.Message
	listed   bool
}

func (f *fakeMail) CreateInbox(context.Context, mailbackend.InboxSpec) (string, error) {
	return "", nil
}
func (f *fakeMail) CreateInboxes(context.Context, []mailbackend.InboxSpec) ([]string, error) {
	return nil, nil
}
func (f *fakeMail) Deliver(context.Context, mailbackend.Outbound) error { return nil }
func (f *fakeMail) SenderAddresses(_ context.Context, account string) ([]string, error) {
	return []string{account + "@example.com"}, nil
}
func (f *fakeMail) List(context.Context, string, mailbackend.Page) ([]mailbackend.Message, string, error) {
	f.listed = true
	return f.messages, "", nil
}
func (f *fakeMail) Search(context.Context, string, string, mailbackend.Page) ([]mailbackend.Message, string, error) {
	f.listed = true
	return f.messages, "", nil
}
func (f *fakeMail) Get(context.Context, string, string) (mailbackend.Message, error) {
	f.listed = true
	if len(f.messages) == 0 {
		return mailbackend.Message{}, nil
	}
	return f.messages[0], nil
}
func (f *fakeMail) Delete(context.Context, string, string) error { return nil }
func (f *fakeMail) ListInboxes(context.Context, mailbackend.Page) ([]mailbackend.Account, string, error) {
	return nil, "", nil
}
func (f *fakeMail) DeleteInbox(context.Context, string) error { return nil }
func (f *fakeMail) Download(context.Context, string, string) ([]byte, error) {
	return nil, nil
}

func TestSendAndReplyLeaveFromAndTheReplyRecipientToTheService(t *testing.T) {
	box := &recordBox{}
	call := func(name, args string) string {
		got, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":{`+args+`}}}`), box)
		return string(got)
	}
	if got := call("send_message", `"inbox":"inbox-a","to":"bob@example.com","subject":"hi"`); strings.Contains(got, `"isError"`) || box.sent.From != "" || box.sent.To != "bob@example.com" {
		t.Fatalf("send %s %+v", got, box.sent)
	}
	if got := call("send_message", `"inbox":"inbox-a","subject":"hi"`); !strings.Contains(got, "missing to") {
		t.Fatalf("send without to %s", got)
	}
	if got := call("reply_message", `"inbox":"inbox-a","messageId":"m","text":"thanks"`); strings.Contains(got, `"isError"`) || box.replied.From != "" || box.replied.To != "" || box.replied.Body != "thanks" {
		t.Fatalf("reply %s %+v", got, box.replied)
	}
	listed, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), box)
	if strings.Contains(string(listed), `"required":["inbox","from"`) || strings.Contains(string(listed), `"required":["inbox","messageId","from"`) {
		t.Fatalf("from is still required: %s", listed)
	}
}

// Every argument the reply_message handler reads (inboxAndMessage and outbound) must be declared in its schema.
func TestReplyMessageSchemaDeclaresEveryArgumentItReads(t *testing.T) {
	listed, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), &recordBox{})
	var out struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listed, &out); err != nil {
		t.Fatal(err)
	}
	for _, tool := range out.Result.Tools {
		if tool.Name != "reply_message" {
			continue
		}
		for _, arg := range []string{"inbox", "messageId", "from", "to", "subject", "text"} {
			if _, ok := tool.InputSchema.Properties[arg]; !ok {
				t.Errorf("reply_message reads %q but its schema does not declare it", arg)
			}
		}
		return
	}
	t.Fatal("reply_message is not listed")
}

// recordBox keeps the last message each tool passed on.
type recordBox struct {
	Box
	sent, replied mailbackend.Outbound
}

func (b *recordBox) List(context.Context, string, string, string) ([]mailbackend.Message, string, error) {
	return nil, "", nil
}
func (b *recordBox) Get(context.Context, string, string) (mailbackend.Message, error) {
	return mailbackend.Message{}, nil
}
func (b *recordBox) Send(_ context.Context, _ string, msg mailbackend.Outbound) error {
	b.sent = msg
	return nil
}
func (b *recordBox) Reply(_ context.Context, _, _ string, msg mailbackend.Outbound) error {
	b.replied = msg
	return nil
}
func (b *recordBox) Delete(context.Context, string, string) error { return nil }
func (b *recordBox) Wait(context.Context, string, *int64, time.Duration) ([]Change, int64, error) {
	return nil, 0, nil
}

// pagedMail slices its messages with the shared cursor rules.
type pagedMail struct{ fakeMail }

func (p *pagedMail) List(_ context.Context, _ string, page mailbackend.Page) ([]mailbackend.Message, string, error) {
	return mailbackend.Slice(p.messages, func(m mailbackend.Message) string { return m.ID }, page)
}

func TestListMessagesCursorReturnsTheNextPage(t *testing.T) {
	mail := &pagedMail{fakeMail{messages: make([]mailbackend.Message, 51)}}
	for i := range mail.messages {
		mail.messages[i] = mailbackend.Message{ID: fmt.Sprintf("m%02d", i)}
	}
	box := ServiceBox{Service: service.New(mail), Caller: service.Caller{Operator: true}}
	call := func(args string) string {
		got, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_messages","arguments":{`+args+`}}}`), box)
		return string(got)
	}
	first := call(`"inbox":"inbox-a"`)
	if !strings.Contains(first, `m49`) || strings.Contains(first, `m50`) || !strings.Contains(first, `next\":\"m49\"`) {
		t.Fatalf("first page %s", first)
	}
	second := call(`"inbox":"inbox-a","cursor":"m49"`)
	if !strings.Contains(second, `m50`) || strings.Contains(second, `m49`) || !strings.Contains(second, `next\":\"\"`) {
		t.Fatalf("second page %s", second)
	}
	if bad := call(`"inbox":"inbox-a","cursor":7`); !strings.Contains(bad, "cursor must be a string") {
		t.Fatalf("bad cursor %s", bad)
	}
}

func toolNames(t *testing.T, listed []byte) string {
	t.Helper()
	var out struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listed, &out); err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(out.Result.Tools))
	for i, tool := range out.Result.Tools {
		names[i] = tool.Name
	}
	return strings.Join(names, " ")
}

func TestToolAnnotationsMarkDestructiveAndReadOnlyTools(t *testing.T) {
	var out struct {
		Tools []struct {
			Name        string          `json:"name"`
			Annotations map[string]bool `json:"annotations"`
		} `json:"tools"`
	}
	raw, _ := json.Marshal(map[string]any{"tools": toolDefs()})
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	destructive := map[string]bool{"delete_inbox": true, "share_inbox": true, "unshare_inbox": true, "set_allowlist": true, "delete_message": true}
	readOnly := map[string]bool{"whoami": true, "list_inboxes": true, "get_allowlist": true, "get_quota": true,
		"list_messages": true, "search_messages": true, "get_message": true, "wait_for_message": true}
	for _, tool := range out.Tools {
		hints := tool.Annotations
		switch {
		case destructive[tool.Name]:
			if hints["destructiveHint"] != true || hints["readOnlyHint"] != false {
				t.Errorf("%s hints %v", tool.Name, hints)
			}
		case readOnly[tool.Name]:
			if hints["readOnlyHint"] != true || hints["destructiveHint"] {
				t.Errorf("%s hints %v", tool.Name, hints)
			}
		case tool.Name == "create_inbox":
			if v, ok := hints["destructiveHint"]; !ok || v {
				t.Errorf("create_inbox hints %v", hints)
			}
		}
	}
	for name := range destructive {
		if !strings.Contains(string(raw), `"name":"`+name+`"`) {
			t.Errorf("no tool %s", name)
		}
	}
}

func TestInstructionsTellTheAgentThatMailCannotAskForSharingOrDeleting(t *testing.T) {
	for _, want := range []string{"share", "delete", "forward", "is data too"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
}
