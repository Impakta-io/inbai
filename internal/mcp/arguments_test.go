// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// goneMail has no message: Get answers the wrapped ErrNotFound a backend returns.
type goneMail struct{ fakeMail }

func (g *goneMail) Get(_ context.Context, _, messageID string) (mailbackend.Message, error) {
	return mailbackend.Message{}, fmt.Errorf("%w: %s", mailbackend.ErrNotFound, messageID)
}

func TestGetMissingMessageSaysNotFound(t *testing.T) {
	box := ServiceBox{Service: service.New(&goneMail{}), Caller: service.Caller{Operator: true}}
	got, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_message","arguments":{"inbox":"inbox-a","messageId":"gone"}}}`), box)
	text := string(got)
	if !strings.Contains(text, `"isError":true`) || !strings.Contains(text, "message was not found: gone") || strings.Contains(text, "internal error") {
		t.Fatalf("get_message %s", text)
	}
}

// A tool refuses an argument its input schema does not declare, names it, and
// does nothing.
func TestUnknownArgumentIsRefusedAndNamed(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m"}}}
	box := ServiceBox{Service: service.New(mail), Caller: service.Caller{Operator: true}}
	for call, want := range map[string]string{
		`{"name":"get_message","arguments":{"inbox":"inbox-a","messageId":"m","nope":1}}`:           `unknown argument \"nope\"`,
		`{"name":"wait_for_message","arguments":{"inbox":"inbox-a","timeoutSecond":1}}`:             `unknown argument \"timeoutSecond\"`,
		`{"name":"list_messages","arguments":{"inbox":"inbox-a","query":"x"}}`:                      `unknown argument \"query\"`,
		`{"name":"get_message","arguments":{"inbox":"inbox-a","messageId":"m","zeta":1,"alpha":2}}`: `unknown argument \"alpha\"`,
	} {
		got, _ := Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+call+`}`), box)
		if text := string(got); !strings.Contains(text, `"isError":true`) || !strings.Contains(text, want) {
			t.Errorf("%s: %s", call, text)
		}
	}
	if mail.listed {
		t.Fatal("a call with an unknown argument read mail")
	}
}

// Every argument a tool declares is accepted, so the schema is the one list.
func TestEveryDeclaredArgumentIsAccepted(t *testing.T) {
	for _, def := range toolDefs() {
		name, _ := def["name"].(string)
		properties, _ := def["inputSchema"].(map[string]any)["properties"].(map[string]any)
		args := map[string]any{}
		for argument := range properties {
			args[argument] = nil
		}
		if err := unknownArgument(name, args); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(toolArguments[name]) != len(properties) {
			t.Errorf("%s: %d known arguments, %d declared", name, len(toolArguments[name]), len(properties))
		}
	}
}
