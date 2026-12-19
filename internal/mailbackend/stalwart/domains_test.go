// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package stalwart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
)

// domainServer fakes Stalwart with the domains in ids, as name to id. It records the domain
// names that were looked up, the ids x:Domain/get was asked for, and the accounts created.
type domainServer struct {
	mu       sync.Mutex
	ids      map[string]string
	queries  []string
	gets     [][]string
	accounts map[string]string
	listed   []map[string]any
}

func (d *domainServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		names, args := allCalls(t, r.Body)
		d.mu.Lock()
		defer d.mu.Unlock()
		if len(names) != 1 {
			t.Errorf("methods %v", names)
			return
		}
		switch names[0] {
		case "x:Domain/query":
			name, _ := args[0]["filter"].(map[string]any)["name"].(string)
			d.queries = append(d.queries, name)
			found := []string{}
			if id, ok := d.ids[name]; ok {
				found = append(found, id)
			}
			writeMethods(w, []any{[]any{"x:Domain/query", map[string]any{"ids": found}, "q"}})
		case "x:Domain/get":
			var asked []string
			var list []any
			for _, raw := range args[0]["ids"].([]any) {
				asked = append(asked, raw.(string))
				for name, id := range d.ids {
					if id == raw {
						list = append(list, map[string]any{"id": id, "name": name})
					}
				}
			}
			d.gets = append(d.gets, asked)
			writeMethods(w, []any{[]any{"x:Domain/get", map[string]any{"list": list}, "g"}})
		case "x:Account/set":
			create := args[0]["create"].(map[string]any)
			made := map[string]any{}
			call := "b"
			for key, raw := range create {
				account := raw.(map[string]any)
				d.accounts[account["name"].(string)] = account["domainId"].(string)
				made[key] = map[string]any{"id": "id-" + key}
				if key == "a" {
					call = "a"
				}
			}
			writeMethods(w, []any{[]any{"x:Account/set", map[string]any{"created": made}, call}})
		case "x:Account/query":
			ids := make([]string, len(d.listed))
			for i, account := range d.listed {
				ids[i] = account["id"].(string)
			}
			writeMethods(w, []any{[]any{"x:Account/query", map[string]any{"ids": ids}, "q"}})
		case "x:Account/get":
			properties, _ := args[0]["properties"].([]any)
			if !reflect.DeepEqual(properties, []any{"name", "domainId"}) {
				t.Errorf("account properties %v", properties)
			}
			list := make([]any, len(d.listed))
			for i, account := range d.listed {
				list[i] = account
			}
			writeMethods(w, []any{[]any{"x:Account/get", map[string]any{"list": list}, "g"}})
		default:
			t.Errorf("method %s", names[0])
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMailCreatesEachInboxInTheDomainOfItsSpec(t *testing.T) {
	server := &domainServer{
		ids:      map[string]string{"example.com": "dom", "second.example": "dom-2", "third.example": "dom-3"},
		accounts: map[string]string{},
	}
	srv := server.start(t)
	mail := Mail{Client: &Client{BaseURL: srv.URL, APIKey: "key"}, DomainID: "dom", RoleID: "inbox-role"}
	ctx := context.Background()

	// No domain is the config domain. Its id is known, so nothing is looked up.
	if _, err := mail.CreateInbox(ctx, mailbackend.InboxSpec{Local: "alice"}); err != nil {
		t.Fatal(err)
	}
	if len(server.queries) != 0 || server.accounts["alice"] != "dom" {
		t.Fatalf("lookups %v accounts %v", server.queries, server.accounts)
	}

	if _, err := mail.CreateInbox(ctx, mailbackend.InboxSpec{Local: "hello", Domain: "second.example"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(server.queries, []string{"second.example"}) || server.accounts["hello"] != "dom-2" {
		t.Fatalf("lookups %v accounts %v", server.queries, server.accounts)
	}

	// One batch looks each domain name up once, however many inboxes it holds.
	server.queries, server.gets = nil, nil
	batch := []mailbackend.InboxSpec{
		{Local: "u00000", Domain: "second.example"},
		{Local: "u00001", Domain: "second.example"},
		{Local: "u00002"},
		{Local: "u00003", Domain: "third.example"},
		{Local: "u00004", Domain: "second.example"},
	}
	ids, err := mail.CreateInboxes(ctx, batch)
	if err != nil || len(ids) != len(batch) {
		t.Fatalf("ids %v err %v", ids, err)
	}
	if !reflect.DeepEqual(server.queries, []string{"second.example", "third.example"}) || len(server.gets) != 2 {
		t.Fatalf("lookups %v gets %v, want one for each domain name", server.queries, server.gets)
	}
	want := map[string]string{
		"alice": "dom", "hello": "dom-2",
		"u00000": "dom-2", "u00001": "dom-2", "u00002": "dom", "u00003": "dom-3", "u00004": "dom-2",
	}
	if !reflect.DeepEqual(server.accounts, want) {
		t.Fatalf("accounts %v, want %v", server.accounts, want)
	}

	// A domain the server gains later is found by the next call, with the same Mail.
	if _, err := mail.CreateInbox(ctx, mailbackend.InboxSpec{Local: "early", Domain: "later.example"}); err == nil {
		t.Fatal("created an inbox in a domain the server does not have")
	}
	if _, err := mail.CreateInboxes(ctx, []mailbackend.InboxSpec{{Local: "u00005"}, {Local: "u00006", Domain: "later.example"}}); err == nil {
		t.Fatal("created inboxes in a domain the server does not have")
	}
	if !reflect.DeepEqual(server.accounts, want) {
		t.Fatalf("accounts %v after a refused domain, want no new account", server.accounts)
	}
	server.mu.Lock()
	server.ids["later.example"] = "dom-4"
	server.mu.Unlock()
	if _, err := mail.CreateInbox(ctx, mailbackend.InboxSpec{Local: "late", Domain: "later.example"}); err != nil || server.accounts["late"] != "dom-4" {
		t.Fatalf("after the domain was added: accounts %v err %v", server.accounts, err)
	}
}

func TestMailListsAnInboxInAnotherDomainWithItsAddress(t *testing.T) {
	server := &domainServer{
		ids:      map[string]string{"example.com": "dom", "second.example": "dom-2", "third.example": "dom-3"},
		accounts: map[string]string{},
		listed: []map[string]any{
			{"id": "a-id", "name": "alice", "domainId": "dom"},
			{"id": "b-id", "name": "hello", "domainId": "dom-2"},
			{"id": "c-id", "name": "ops", "domainId": "dom-2"},
			{"id": "d-id", "name": "info", "domainId": "dom-3"},
			{"id": "e-id", "name": "old"},
			{"id": "f-id", "name": "lost", "domainId": "dom-9"},
		},
	}
	srv := server.start(t)
	mail := Mail{Client: &Client{BaseURL: srv.URL, APIKey: "key"}, DomainID: "dom", RoleID: "inbox-role"}
	got, next, err := mail.ListInboxes(context.Background(), mailbackend.Page{})
	want := []mailbackend.Account{
		{ID: "a-id", Local: "alice"},
		{ID: "b-id", Local: "hello@second.example"},
		{ID: "c-id", Local: "ops@second.example"},
		{ID: "d-id", Local: "info@third.example"},
		{ID: "e-id", Local: "old"},
		{ID: "f-id", Local: "lost"},
	}
	if err != nil || next != "" || !reflect.DeepEqual(got, want) {
		t.Fatalf("list %+v next %q err %v, want %+v", got, next, err, want)
	}
	// One call names every other domain on the page. The config domain is not asked for.
	if !reflect.DeepEqual(server.gets, [][]string{{"dom-2", "dom-3", "dom-9"}}) {
		t.Fatalf("domain gets %v", server.gets)
	}

	// A page with only config-domain accounts asks for no domain.
	server.listed, server.gets = server.listed[:1], nil
	if got, _, err := mail.ListInboxes(context.Background(), mailbackend.Page{}); err != nil || len(got) != 1 || got[0].Local != "alice" || len(server.gets) != 0 {
		t.Fatalf("list %+v err %v domain gets %v", got, err, server.gets)
	}
}
