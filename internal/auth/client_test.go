// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Impakta-io/inbai/internal/store"
)

// fakeClients is the client store in memory, with the registration buckets counted.
type fakeClients struct {
	mu      sync.Mutex
	rows    map[string]store.OAuthClient
	buckets map[string]int
	full    bool
	readErr error
}

func newFakeClients() *fakeClients {
	return &fakeClients{rows: map[string]store.OAuthClient{}, buckets: map[string]int{}}
}

func (f *fakeClients) SaveOAuthClient(_ context.Context, client store.OAuthClient, _ int, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.full {
		return store.ErrClientLimit
	}
	f.rows[client.ID] = client
	return nil
}

func (f *fakeClients) OAuthClientByID(_ context.Context, id string) (store.OAuthClient, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return store.OAuthClient{}, false, f.readErr
	}
	row, ok := f.rows[id]
	return row, ok, nil
}

func (f *fakeClients) ConsumeBuckets(_ context.Context, buckets []store.BucketLimit) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range buckets {
		if f.buckets[b.Key] >= b.Limit {
			return false, nil
		}
	}
	for _, b := range buckets {
		f.buckets[b.Key]++
	}
	return true, nil
}

// documentServer serves client metadata documents over TLS. body maps a path to the JSON it
// serves; "{id}" in it is replaced by the document's own URL. fetches counts requests.
type documentServer struct {
	srv     *httptest.Server
	fetches atomic.Int32
	mu      sync.Mutex
	body    map[string]string
	header  map[string]string
}

func newDocumentServer(t *testing.T) *documentServer {
	t.Helper()
	d := &documentServer{body: map[string]string{}, header: map[string]string{}}
	d.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.fetches.Add(1)
		d.mu.Lock()
		body, ok := d.body[r.URL.Path]
		cache := d.header[r.URL.Path]
		d.mu.Unlock()
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, d.srv.URL+"/client.json", http.StatusFound)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if cache != "" {
			w.Header().Set("Cache-Control", cache)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "{id}", d.srv.URL+r.URL.Path)))
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *documentServer) serve(path, body string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.body[path] = body
	return d.srv.URL + path
}

func (d *documentServer) clients(db ClientStore) *Clients {
	client := d.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return NewClients(db, client, nil)
}

func TestMetadataDocumentIdentifiesAClient(t *testing.T) {
	docs := newDocumentServer(t)
	id := docs.serve("/client.json", `{"client_id":"{id}","client_name":"Totally Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback","myapp:/cb","http://example.com/cb"],"token_endpoint_auth_method":"none"}`)
	c := docs.clients(newFakeClients())
	client, err := c.Lookup(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if client.ID != id || client.Host != "127.0.0.1" || len(client.RedirectURIs) != 1 || client.RedirectURIs[0] != "https://claude.ai/api/mcp/auth_callback" {
		t.Fatalf("client %+v", client)
	}
	// A second lookup comes from the cache.
	if _, err := c.Lookup(context.Background(), id); err != nil || docs.fetches.Load() != 1 {
		t.Fatalf("fetches %d err %v", docs.fetches.Load(), err)
	}
	// After the minimum time it is fetched again.
	c.now = func() time.Time { return time.Now().Add(documentMinTTL + time.Second) }
	if _, err := c.Lookup(context.Background(), id); err != nil || docs.fetches.Load() != 2 {
		t.Fatalf("fetches after expiry %d err %v", docs.fetches.Load(), err)
	}
	// private_key_jwt is read as a public client; the token endpoint then checks no assertion.
	jwt := docs.serve("/jwt.json", `{"client_id":"{id}","redirect_uris":["https://chatgpt.com/connector_platform_oauth_redirect"],"token_endpoint_auth_method":"private_key_jwt"}`)
	if _, err := c.Lookup(context.Background(), jwt); err != nil {
		t.Fatalf("private_key_jwt document: %v", err)
	}
}

func TestMetadataDocumentRules(t *testing.T) {
	docs := newDocumentServer(t)
	big := `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"],"pad":"` + strings.Repeat("x", documentLimit) + `"}`
	for name, body := range map[string]string{
		"another client_id": `{"client_id":"https://claude.ai/other","redirect_uris":["https://claude.ai/cb"]}`,
		"no redirect":       `{"client_id":"{id}","redirect_uris":[]}`,
		"only bad redirect": `{"client_id":"{id}","redirect_uris":["http://example.com/cb","https://x/cb#f"]}`,
		"a secret":          `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"],"client_secret":"s"}`,
		"secret auth":       `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"],"token_endpoint_auth_method":"client_secret_basic"}`,
		"not json":          `<html>`,
		"too large":         big,
	} {
		id := docs.serve("/"+strings.ReplaceAll(name, " ", "-"), body)
		c := docs.clients(newFakeClients())
		if _, err := c.Lookup(context.Background(), id); !errors.Is(err, ErrClient) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := docs.clients(newFakeClients())
	for _, id := range []string{
		docs.srv.URL + "/missing",
		docs.srv.URL + "/redirect",
		docs.srv.URL + "/",
		docs.srv.URL,
		docs.srv.URL + "/a/../client.json",
		docs.srv.URL + "/a/%2e%2e/client.json",
		docs.srv.URL + "/client.json#x",
		strings.Replace(docs.srv.URL, "https://", "https://user@", 1) + "/client.json",
		strings.Replace(docs.srv.URL, "https://", "http://", 1) + "/client.json",
		docs.srv.URL + "/" + strings.Repeat("a", MaxClientIDURL),
	} {
		if _, err := c.Lookup(context.Background(), id); !errors.Is(err, ErrClient) {
			t.Errorf("%s: %v", id, err)
		}
	}
	// A redirect is not followed: the document was never fetched from its target.
	before := docs.fetches.Load()
	docs.serve("/client.json", `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"]}`)
	if _, err := docs.clients(newFakeClients()).Lookup(context.Background(), docs.srv.URL+"/redirect"); !errors.Is(err, ErrClient) || docs.fetches.Load() != before+1 {
		t.Fatalf("redirect followed: fetches %d err %v", docs.fetches.Load()-before, err)
	}
}

func TestMetadataDocumentCacheAndFetchLimits(t *testing.T) {
	docs := newDocumentServer(t)
	c := docs.clients(newFakeClients())
	clock := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }
	ctx := context.Background()

	// A failure is remembered for a minute.
	missing := docs.srv.URL + "/later.json"
	if _, err := c.Lookup(ctx, missing); !errors.Is(err, ErrClient) {
		t.Fatal(err)
	}
	docs.serve("/later.json", `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"]}`)
	if _, err := c.Lookup(ctx, missing); !errors.Is(err, ErrClient) || docs.fetches.Load() != 1 {
		t.Fatalf("failure not remembered: fetches %d err %v", docs.fetches.Load(), err)
	}
	clock = clock.Add(documentFailTTL + time.Second)
	if _, err := c.Lookup(ctx, missing); err != nil {
		t.Fatalf("after a minute: %v", err)
	}

	// max-age decides between five minutes and a day.
	docs.mu.Lock()
	docs.header["/long.json"] = "public, max-age=999999"
	docs.mu.Unlock()
	long := docs.serve("/long.json", `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"]}`)
	if _, err := c.Lookup(ctx, long); err != nil {
		t.Fatal(err)
	}
	if until := c.cache[long].until; !until.Equal(clock.Add(documentMaxTTL)) {
		t.Fatalf("kept until %v", until)
	}
	for header, want := range map[string]time.Duration{"": documentMinTTL, "max-age=10": documentMinTTL, "no-store": documentMinTTL, "max-age=3600": time.Hour, `max-age="7200"`: 2 * time.Hour} {
		if got := documentTTL(header); got != want {
			t.Errorf("%q: %v", header, got)
		}
	}

	// One host gets at most ten fetches a minute. Cached lookups do not count.
	clock = clock.Add(time.Hour)
	for i := range fetchesPerHost + 2 {
		_, err := c.Lookup(ctx, docs.srv.URL+"/none-"+string(rune('a'+i)))
		if i < fetchesPerHost-1 && !errors.Is(err, ErrClient) {
			t.Fatalf("fetch %d: %v", i, err)
		}
		if i >= fetchesPerHost && !errors.Is(err, ErrBusy) {
			t.Fatalf("fetch %d past the host limit: %v", i, err)
		}
	}
	clock = clock.Add(time.Minute)
	if _, err := c.Lookup(ctx, docs.srv.URL+"/none-z"); !errors.Is(err, ErrClient) {
		t.Fatalf("a minute later: %v", err)
	}
}

func TestDocumentCacheStaysBounded(t *testing.T) {
	c := NewClients(newFakeClients(), nil, nil)
	for i := range documentCacheSize + 50 {
		c.remember(strings.Repeat("x", i), cachedDocument{until: time.Now().Add(time.Hour)})
	}
	if len(c.cache) > documentCacheSize {
		t.Fatalf("cache holds %d", len(c.cache))
	}
}

func TestRegisterClient(t *testing.T) {
	db := newFakeClients()
	c := NewClients(db, nil, nil)
	ctx := context.Background()
	client, err := c.Register(ctx, ClientRequest{
		RedirectURIs: []string{"https://claude.ai/api/mcp/auth_callback", "https://claude.ai/api/mcp/auth_callback", "http://127.0.0.1/cb"},
		ClientName:   "  Claude\x00\u202e  " + strings.Repeat("n", 200),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !registeredID(client.ID) || len(client.RedirectURIs) != 2 || client.Created.IsZero() {
		t.Fatalf("client %+v", client)
	}
	if strings.ContainsAny(client.Name, "\x00\u202e") || len([]rune(client.Name)) != MaxClientName || !strings.HasPrefix(client.Name, "Claude ") {
		t.Fatalf("name %q", client.Name)
	}
	found, err := c.Lookup(ctx, client.ID)
	if err != nil || found.ID != client.ID || found.Host != "" || len(found.RedirectURIs) != 2 {
		t.Fatalf("lookup %+v err %v", found, err)
	}
	for name, req := range map[string]ClientRequest{
		"none":     {},
		"too many": {RedirectURIs: strings.Split(strings.Repeat("https://a.example/cb,", MaxRedirectURIs+1), ",")[:MaxRedirectURIs+1]},
		"http":     {RedirectURIs: []string{"http://example.com/cb"}},
		"custom":   {RedirectURIs: []string{"com.example:/cb"}},
		"fragment": {RedirectURIs: []string{"https://claude.ai/cb#x"}},
	} {
		if _, err := c.Register(ctx, req); !errors.Is(err, ErrRedirect) {
			t.Errorf("%s: %v", name, err)
		}
	}
	listed := NewClients(db, nil, []string{"claude.ai"})
	if _, err := listed.Register(ctx, ClientRequest{RedirectURIs: []string{"https://chatgpt.com/cb"}}); !errors.Is(err, ErrRedirect) {
		t.Fatalf("host list: %v", err)
	}
	for _, id := range []string{"", "unknown", strings.Repeat("A", 22), "https", client.ID + "x"} {
		if _, err := c.Lookup(ctx, id); !errors.Is(err, ErrClient) {
			t.Errorf("%q: %v", id, err)
		}
	}
	db.readErr = errors.New("down")
	if _, err := c.Lookup(ctx, client.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("store down: %v", err)
	}
}

func TestRegistrationsAreLimited(t *testing.T) {
	db := newFakeClients()
	c := NewClients(db, nil, nil)
	clock := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }
	ctx := context.Background()
	req := ClientRequest{RedirectURIs: []string{"https://claude.ai/cb"}}
	for i := range registerPerMinute {
		if _, err := c.Register(ctx, req); err != nil {
			t.Fatalf("registration %d: %v", i, err)
		}
	}
	if _, err := c.Register(ctx, req); !errors.Is(err, ErrBusy) {
		t.Fatalf("past the minute limit: %v", err)
	}
	clock = clock.Add(time.Minute)
	if _, err := c.Register(ctx, req); err != nil {
		t.Fatalf("next minute: %v", err)
	}
	db.full = true
	clock = clock.Add(time.Minute)
	if _, err := c.Register(ctx, req); !errors.Is(err, ErrBusy) {
		t.Fatalf("full table: %v", err)
	}
	if got := db.buckets["oauth-register\n2026-12-07"]; got != registerPerMinute+2 {
		t.Fatalf("day bucket %d", got)
	}
}
