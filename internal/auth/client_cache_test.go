// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// roundTrip is an http.RoundTripper made of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestACallerThatHangsUpDoesNotSpoilTheDocument(t *testing.T) {
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-release
		if r.URL.Path == "/fail.json" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"https://` + r.Host + r.URL.Path + `","redirect_uris":["https://claude.ai/cb"]}`))
	}))
	defer srv.Close()
	c := NewClients(newFakeClients(), srv.Client(), nil)

	// The caller hangs up while the document is on its way: the fetch finishes, and the
	// document is kept.
	id := srv.URL + "/client.json"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Lookup(ctx, id)
		done <- err
	}()
	<-arrived
	cancel()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the hung-up lookup: %v", err)
	}
	if client, err := c.Lookup(context.Background(), id); err != nil || client.ID != id || fetches.Load() != 1 {
		t.Fatalf("next lookup %+v err %v after %d fetches", client, err, fetches.Load())
	}

	// A fetch that fails while its caller is gone is not remembered: the next lookup fetches.
	failing := srv.URL + "/fail.json"
	gone, stop := context.WithCancel(context.Background())
	stop()
	if _, err := c.Lookup(gone, failing); !errors.Is(err, ErrClient) {
		t.Fatalf("failing lookup: %v", err)
	}
	before := fetches.Load()
	if _, err := c.Lookup(context.Background(), failing); !errors.Is(err, ErrClient) || fetches.Load() != before+1 {
		t.Fatalf("the failure of a gone caller was remembered: %v, %d fetches", err, fetches.Load()-before)
	}
	// The failure of a caller that stayed is remembered as before.
	if _, err := c.Lookup(context.Background(), failing); !errors.Is(err, ErrClient) || fetches.Load() != before+1 {
		t.Fatalf("a failure was not remembered: %v, %d fetches", err, fetches.Load()-before)
	}
}

// budgetEnv is a client that was fetched once from the document server, whose fresh time has
// run out, and a clock the test moves.
type budgetEnv struct {
	docs  *documentServer
	c     *Clients
	clock *time.Time
	good  string
}

func newBudgetEnv(t *testing.T) budgetEnv {
	t.Helper()
	docs := newDocumentServer(t)
	clock := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	env := budgetEnv{docs: docs, clock: &clock}
	// Hosts other than the document server fail at once, without a network.
	local := docs.srv.Client().Transport
	env.c = NewClients(newFakeClients(), &http.Client{
		Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "127.0.0.1" {
				return nil, errors.New("no such host")
			}
			return local.RoundTrip(r)
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil)
	env.c.now = func() time.Time { return *env.clock }
	env.good = docs.serve("/client.json", `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"]}`)
	if _, err := env.c.Lookup(context.Background(), env.good); err != nil {
		t.Fatal(err)
	}
	*env.clock = clock.Add(documentMinTTL + time.Second)
	return env
}

func (e budgetEnv) expectGood(t *testing.T, what string) {
	t.Helper()
	before := e.docs.fetches.Load()
	client, err := e.c.Lookup(context.Background(), e.good)
	if err != nil || client.ID != e.good || e.docs.fetches.Load() != before {
		t.Fatalf("%s: %+v err %v, %d fetches", what, client, err, e.docs.fetches.Load()-before)
	}
}

func TestAGoodClientResolvesWhenItsHostBudgetIsSpent(t *testing.T) {
	env := newBudgetEnv(t)
	ctx := context.Background()
	// Made-up paths on the client's own host spend that host's budget.
	for i := range fetchesPerHost {
		if _, err := env.c.Lookup(ctx, env.docs.srv.URL+"/made-up-"+strconv.Itoa(i)); !errors.Is(err, ErrClient) {
			t.Fatalf("made-up %d: %v", i, err)
		}
	}
	if _, err := env.c.Lookup(ctx, env.docs.srv.URL+"/never-fetched"); !errors.Is(err, ErrBusy) {
		t.Fatalf("the budget is not spent: %v", err)
	}
	env.expectGood(t, "host budget spent")
}

func TestAGoodClientResolvesWhenTheGlobalBudgetIsSpent(t *testing.T) {
	env := newBudgetEnv(t)
	ctx := context.Background()
	// Made-up hosts spend the budget of all hosts.
	for i := range fetchesPerMinute {
		if _, err := env.c.Lookup(ctx, "https://h"+strconv.Itoa(i)+".example/client.json"); !errors.Is(err, ErrClient) {
			t.Fatalf("made-up host %d: %v", i, err)
		}
	}
	if _, err := env.c.Lookup(ctx, "https://another.example/client.json"); !errors.Is(err, ErrBusy) {
		t.Fatalf("the budget is not spent: %v", err)
	}
	if _, err := env.c.Lookup(ctx, env.docs.srv.URL+"/never-fetched"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a client never fetched was not refused: %v", err)
	}
	env.expectGood(t, "global budget spent")
}

func TestAStaleDocumentIsServedForSevenDays(t *testing.T) {
	env := newBudgetEnv(t)
	ctx := context.Background()
	// The document's host now fails. The last good document is served, and the failure is
	// remembered for a minute.
	env.docs.mu.Lock()
	delete(env.docs.body, "/client.json")
	env.docs.mu.Unlock()
	before := env.docs.fetches.Load()
	if client, err := env.c.Lookup(ctx, env.good); err != nil || client.ID != env.good || env.docs.fetches.Load() != before+1 {
		t.Fatalf("stale on error: %+v err %v", client, err)
	}
	env.expectGood(t, "failure remembered")
	*env.clock = env.clock.Add(documentStaleMax - documentMinTTL - 2*time.Second)
	if _, err := env.c.Lookup(ctx, env.good); err != nil {
		t.Fatalf("within seven days: %v", err)
	}
	*env.clock = env.clock.Add(2 * time.Minute)
	if _, err := env.c.Lookup(ctx, env.good); !errors.Is(err, ErrClient) {
		t.Fatalf("past seven days: %v", err)
	}
	// A good fetch starts the seven days again.
	env.docs.serve("/client.json", `{"client_id":"{id}","redirect_uris":["https://claude.ai/cb"]}`)
	*env.clock = env.clock.Add(documentFailTTL + time.Second)
	if _, err := env.c.Lookup(ctx, env.good); err != nil {
		t.Fatalf("after the host recovered: %v", err)
	}
}

func TestAFullCacheEvictsFailuresThenTheLeastUsed(t *testing.T) {
	c := NewClients(newFakeClients(), nil, nil)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	good := func(i int) cachedDocument {
		id := "good-" + strconv.Itoa(i)
		return cachedDocument{client: Client{ID: id}, fetched: now, until: now.Add(time.Hour), used: now.Add(time.Duration(i) * time.Second)}
	}
	for i := range documentCacheSize - 2 {
		c.remember("good-"+strconv.Itoa(i), good(i))
	}
	c.remember("fail-a", cachedDocument{err: ErrClient, failUntil: now.Add(time.Minute)})
	c.remember("fail-b", cachedDocument{err: ErrClient, failUntil: now.Add(2 * time.Minute)})
	// Two new entries push out the two failures, oldest first, and no document.
	c.remember("new-1", good(5000))
	if _, ok := c.cache["fail-a"]; ok {
		t.Fatal("the older failure stayed")
	}
	c.remember("new-2", good(5001))
	if _, ok := c.cache["fail-b"]; ok {
		t.Fatal("a failure stayed while a document went")
	}
	if len(c.cache) != documentCacheSize || c.cache["good-0"].client.ID == "" {
		t.Fatalf("cache %d", len(c.cache))
	}
	// Then the document used longest ago goes, whatever its age.
	c.served("good-0", c.cache["good-0"], now.Add(time.Hour))
	c.remember("new-3", good(5002))
	if _, ok := c.cache["good-1"]; ok {
		t.Fatal("the least used document stayed")
	}
	if _, ok := c.cache["good-0"]; !ok {
		t.Fatal("a document used a moment ago went")
	}
	// A document past the seven days counts as a failure.
	old := good(9)
	old.fetched = now.Add(-documentStaleMax - time.Second)
	c.cache["good-9"] = old
	c.remember("new-4", good(5003))
	if _, ok := c.cache["good-9"]; ok {
		t.Fatal("an expired document stayed")
	}
}
