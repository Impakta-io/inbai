// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// missingMail is a mail backend that has no message: Get answers the wrapped
// mailbackend.ErrNotFound a real backend returns, and counts its calls.
type missingMail struct {
	*fakeMail
	gets atomic.Int32
}

func (m *missingMail) Get(_ context.Context, _, messageID string) (mailbackend.Message, error) {
	m.gets.Add(1)
	return mailbackend.Message{}, fmt.Errorf("%w: %s", mailbackend.ErrNotFound, messageID)
}

// A message the backend does not have is 404 on get, attachment, and reply,
// over REST, and the same text over MCP, with nothing logged as a failure.
func TestMissingMessageIsNotFound(t *testing.T) {
	var logs bytes.Buffer
	mail := &missingMail{fakeMail: &fakeMail{id: "alice-id"}}
	handler := (&Server{Service: service.New(mail), Token: "operator-token", Domain: "example.com", Log: &logs}).Handler()

	const want = "message was not found: gone"
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/inboxes/alice-id/messages/gone", ""},
		{http.MethodGet, "/v1/inboxes/alice-id/messages/gone/attachments/blob-1", ""},
		{http.MethodPost, "/v1/inboxes/alice-id/messages/gone/reply", `{"text":"hi"}`},
	} {
		rec := serveOnce(t, handler, route.method, route.path, route.body, "nf")
		var problem struct {
			Title  string `json:"title"`
			Status int    `json:"status"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != http.StatusNotFound ||
			problem.Status != http.StatusNotFound || problem.Title != "Not found" || problem.Detail != want {
			t.Fatalf("%s %s: %d %s", route.method, route.path, rec.Code, rec.Body.String())
		}
	}
	if mail.sent != 0 {
		t.Fatalf("a reply to a missing message was sent")
	}

	for _, tool := range []string{"get_message", "reply_message"} {
		call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":{"inbox":"alice-id","messageId":"gone"}}}`
		rec := serveOnce(t, handler, http.MethodPost, "/mcp", call, "nf-mcp")
		body := rec.Body.String()
		if !strings.Contains(body, `"isError":true`) || !strings.Contains(body, want) || strings.Contains(body, "internal error") {
			t.Fatalf("mcp %s: %d %s", tool, rec.Code, body)
		}
	}
	if strings.Contains(logs.String(), `"error"`) {
		t.Fatalf("a missing message was logged as a failure: %s", logs.String())
	}
}

// An agent without a read grant gets 403 for a message id, and the backend is
// not asked for it: whether the message exists is not shown.
func TestMissingMessageWithoutAGrantIsForbidden(t *testing.T) {
	mail := &missingMail{fakeMail: &fakeMail{id: "alice-id"}}
	srv := httptest.NewServer((&Server{
		Service:   service.New(mail),
		Directory: auth.NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787"),
		Token:     "operator-token",
		Issuer:    "http://127.0.0.1:8787",
		Domain:    "example.com",
	}).Handler())
	defer srv.Close()
	token := agentToken(t, srv.URL, "ada")
	expectStatus(t, agentGet(t, srv.URL, token, "/v1/inboxes/alice-id/messages/gone"), http.StatusForbidden, "get")
	expectStatus(t, agentGet(t, srv.URL, token, "/v1/inboxes/alice-id/messages/gone/attachments/blob-1"), http.StatusForbidden, "attachment")
	expectStatus(t, agentJSON(t, srv.URL, token, http.MethodPost, "/v1/inboxes/alice-id/messages/gone/reply", `{"text":"hi"}`), http.StatusForbidden, "reply")
	if got := mail.gets.Load(); got != 0 {
		t.Fatalf("backend Get called %d times without a grant", got)
	}
}

// brokenGetMail is a mail backend whose Get fails with a plain error.
type brokenGetMail struct{ *fakeMail }

func (brokenGetMail) Get(context.Context, string, string) (mailbackend.Message, error) {
	return mailbackend.Message{}, errors.New(internalFailure)
}

// A read that fails for any other reason is still 502 with the detail hidden
// and logged, so only a missing message becomes 404.
func TestFailedGetIsStillBadGateway(t *testing.T) {
	var logs bytes.Buffer
	handler := (&Server{Service: service.New(brokenGetMail{&fakeMail{id: "alice-id"}}), Token: "operator-token", Domain: "example.com", Log: &logs}).Handler()
	rec := serveOnce(t, handler, http.MethodGet, "/v1/inboxes/alice-id/messages/m", "", "broken-get")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	assertHidden(t, rec.Body.String())
	if line := logFor(t, &logs, "broken-get"); !strings.Contains(line.Error, "stalwart.internal.example") {
		t.Fatalf("log %+v", line)
	}
}
