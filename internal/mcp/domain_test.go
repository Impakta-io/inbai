// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// createBox keeps what create_inbox passed on.
type createBox struct {
	Box
	calls                  int
	local, domain, idemKey string
}

func (b *createBox) CreateInbox(_ context.Context, local, domain, idempotencyKey string) (Inbox, error) {
	b.calls++
	b.local, b.domain, b.idemKey = local, domain, idempotencyKey
	return Inbox{ID: "id-1", Address: local + "@" + domain}, nil
}

func createCall(args string) []byte {
	return []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_inbox","arguments":` + args + `}}`)
}

func TestCreateInboxPassesTheDomainOn(t *testing.T) {
	box := &createBox{}
	got, _ := Dispatch(context.Background(), createCall(`{"name":"hello","domain":"second.example","idempotencyKey":"k1"}`), box)
	if box.local != "hello" || box.domain != "second.example" || box.idemKey != "k1" || !strings.Contains(string(got), `hello@second.example`) {
		t.Fatalf("passed %q %q %q, answered %s", box.local, box.domain, box.idemKey, got)
	}
	if _, _ = Dispatch(context.Background(), createCall(`{"name":"hello"}`), box); box.domain != "" || box.idemKey != "" {
		t.Fatalf("no domain passed %q %q", box.domain, box.idemKey)
	}
	got, _ = Dispatch(context.Background(), createCall(`{"name":"hello","domain":7}`), box)
	if !strings.Contains(string(got), `"isError":true`) || box.calls != 2 {
		t.Fatalf("a domain that is not a string: %s after %d calls", got, box.calls)
	}
}

func TestCreateInboxSchemaDeclaresTheDomain(t *testing.T) {
	listed, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), &createBox{})
	var out struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Required   []string                   `json:"required"`
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listed, &out); err != nil {
		t.Fatal(err)
	}
	for _, tool := range out.Result.Tools {
		if tool.Name != "create_inbox" {
			continue
		}
		if _, ok := tool.InputSchema.Properties["domain"]; !ok {
			t.Error("create_inbox reads domain but its schema does not declare it")
		}
		if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "name" {
			t.Errorf("create_inbox requires %v", tool.InputSchema.Required)
		}
		return
	}
	t.Fatal("create_inbox is not listed")
}

// domainMail keeps the spec of each inbox it is asked to create.
type domainMail struct {
	fakeMail
	specs []mailbackend.InboxSpec
}

func (m *domainMail) CreateInbox(_ context.Context, spec mailbackend.InboxSpec) (string, error) {
	m.specs = append(m.specs, spec)
	return "id-" + spec.Local, nil
}

func TestServiceBoxReturnsTheAddressTheServiceGave(t *testing.T) {
	mail := &domainMail{}
	svc := service.New(mail)
	svc.SetPrimaryDomain("example.com")
	if err := svc.Grant(service.Caller{Operator: true}, "ada", "*", service.PermCreate); err != nil {
		t.Fatal(err)
	}
	// Domain is left empty: the address comes from the service, not from the box.
	box := ServiceBox{Service: svc, Caller: service.Caller{Agent: "ada"}}

	got, _ := Dispatch(context.Background(), createCall(`{"name":"Ada-Box"}`), box)
	if !strings.Contains(string(got), `ada-box@example.com`) || strings.Contains(string(got), `"isError"`) {
		t.Fatalf("no domain: %s", got)
	}
	got, _ = Dispatch(context.Background(), createCall(`{"name":"ada-two","domain":"example.com"}`), box)
	if !strings.Contains(string(got), `ada-two@example.com`) || strings.Contains(string(got), `"isError"`) {
		t.Fatalf("the primary domain by name: %s", got)
	}
	if len(mail.specs) != 2 || mail.specs[0].Domain != "" || mail.specs[1].Domain != "" {
		t.Fatalf("backend specs %+v", mail.specs)
	}

	got, _ = Dispatch(context.Background(), createCall(`{"name":"ada-three","domain":"second.example"}`), box)
	if !strings.Contains(string(got), `"isError":true`) || !strings.Contains(string(got), "second.example is not open to agents") || len(mail.specs) != 2 {
		t.Fatalf("a domain that is not open: %s, specs %+v", got, mail.specs)
	}

	whoami, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`), box)
	if !strings.Contains(string(whoami), `\"domains\":[\"example.com\"]`) {
		t.Fatalf("whoami %s", whoami)
	}
}
