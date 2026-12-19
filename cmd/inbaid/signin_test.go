// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/auth"
)

func TestRedirectHosts(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name == "INBAI_OAUTH_REDIRECT_HOSTS" {
				return value
			}
			return ""
		}
	}
	for value, want := range map[string]string{
		"":                            "",
		" Claude.ai , chatgpt.com,, ": "claude.ai chatgpt.com",
		"localhost,127.0.0.1,[::1]":   "localhost 127.0.0.1 ::1",
	} {
		hosts, err := redirectHosts(env(value))
		if err != nil || strings.Join(hosts, " ") != want {
			t.Errorf("%q: %v err %v", value, hosts, err)
		}
	}
	for _, value := range []string{"https://claude.ai", "claude.ai/cb", "a b"} {
		if _, err := redirectHosts(env(value)); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
}

// The client that fetches metadata documents refuses an address that is not public, so a
// client id cannot make the server call itself or its own network.
func TestMetadataDocumentsComeOnlyFromPublicAddresses(t *testing.T) {
	var fetched atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched.Store(true)
		_, _ = w.Write([]byte(`{"client_id":"https://` + r.Host + r.URL.Path + `","redirect_uris":["https://claude.ai/cb"]}`))
	}))
	defer srv.Close()
	clients, err := newClients(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{srv.URL + "/client.json", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/client.json"} {
		if _, err := clients.Lookup(context.Background(), id); !errors.Is(err, auth.ErrClient) {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if fetched.Load() {
		t.Fatal("a document was fetched from a loopback address")
	}
}
