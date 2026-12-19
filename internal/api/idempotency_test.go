// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// heldMail holds every send until release is closed.
type heldMail struct {
	*fakeMail
	entered chan struct{}
	release chan struct{}
	sends   atomic.Int32
}

func (h *heldMail) Deliver(context.Context, mailbackend.Outbound) error {
	h.entered <- struct{}{}
	<-h.release
	h.sends.Add(1)
	return nil
}

func TestIdempotencyKeyInProgressAndReused(t *testing.T) {
	mail := &heldMail{fakeMail: &fakeMail{}, entered: make(chan struct{}, 8), release: make(chan struct{})}
	handler := (&Server{Service: service.New(mail), Token: "operator-token", Domain: "example.com"}).Handler()
	send := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/inboxes/alice-id/messages", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer operator-token")
		req.Header.Set("Idempotency-Key", "key-1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- send(sendJSON) }()
	select {
	case <-mail.entered:
	case <-time.After(5 * time.Second):
		close(mail.release)
		t.Fatal("the first send did not reach the backend")
	}
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- send(sendJSON) }()
	var busy *httptest.ResponseRecorder
	select {
	case busy = <-second:
	case <-mail.entered:
		close(mail.release)
		t.Fatal("a repeat with the same key reached the backend while the first was in flight")
	case <-time.After(5 * time.Second):
		close(mail.release)
		t.Fatal("the repeat did not answer")
	}
	close(mail.release)
	if busy.Code != http.StatusConflict || !strings.Contains(busy.Body.String(), "still in progress; retry later") {
		t.Fatalf("repeat in flight %d %s", busy.Code, busy.Body.String())
	}
	if done := <-first; done.Code != http.StatusAccepted {
		t.Fatalf("first send %d %s", done.Code, done.Body.String())
	}
	if again := send(sendJSON); again.Code != http.StatusAccepted {
		t.Fatalf("repeat after done %d %s", again.Code, again.Body.String())
	}
	reused := send(strings.Replace(sendJSON, `"hi"`, `"other"`, 1))
	if reused.Code != http.StatusUnprocessableEntity || !strings.Contains(reused.Body.String(), "used for a different request") {
		t.Fatalf("reused key %d %s", reused.Code, reused.Body.String())
	}
	if got := mail.sends.Load(); got != 1 {
		t.Fatalf("sends = %d, want 1", got)
	}
}

func TestGenerateIdempotencyKeyIsBoundToTheRequest(t *testing.T) {
	svc := service.New(&fakeMail{})
	svc.SetSyncLimit(1)
	srv := httptest.NewServer((&Server{
		Service: svc, Token: "operator-token", Domain: "example.com",
	}).Handler())
	defer srv.Close()
	generate := func(body, key string) (int, string) {
		res := call(t, srv.URL, http.MethodPost, "/v1/inboxes/generate", "operator-token", body, key)
		return res.StatusCode, readBody(t, res)
	}
	code, first := generate(`{"prefix":"u","count":1}`, "sync")
	if code != http.StatusCreated {
		t.Fatalf("generate %d %s", code, first)
	}
	if code, again := generate(`{"prefix":"u","count":1}`, "sync"); code != http.StatusCreated || again != first {
		t.Fatalf("repeat %d %s, want %s", code, again, first)
	}
	if code, body := generate(`{"prefix":"v","count":1}`, "sync"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "used for a different request") {
		t.Fatalf("other prefix %d %s", code, body)
	}
	code, queued := generate(`{"prefix":"q","count":2}`, "async")
	if code != http.StatusAccepted || !strings.Contains(queued, `"jobId"`) {
		t.Fatalf("queued %d %s", code, queued)
	}
	if code, again := generate(`{"prefix":"q","count":2}`, "async"); code != http.StatusAccepted || again != queued {
		t.Fatalf("queued repeat %d %s, want %s", code, again, queued)
	}
	if code, body := generate(`{"prefix":"q","count":3}`, "async"); code != http.StatusUnprocessableEntity {
		t.Fatalf("other count %d %s", code, body)
	}
}
