// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/service"
)

func TestClientAddress(t *testing.T) {
	for _, tc := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"203.0.113.7:1234", nil, "203.0.113.7"},
		{"[2001:db8::1]:1234", nil, "2001:db8::1"},
		{"[::ffff:203.0.113.7]:1234", nil, "203.0.113.7"},
		{"127.0.0.1:1234", nil, "127.0.0.1"},
		{"127.0.0.1:1234", []string{"203.0.113.7"}, "203.0.113.7"},
		{"[::1]:1234", []string{"2001:db8::7"}, "2001:db8::7"},
		{"127.0.0.1:1234", []string{"1.2.3.4, 203.0.113.7"}, "203.0.113.7"},
		{"127.0.0.1:1234", []string{"1.2.3.4", "198.51.100.1,203.0.113.7"}, "203.0.113.7"},
		{"127.0.0.1:1234", []string{"::ffff:203.0.113.7"}, "203.0.113.7"},
		{"127.0.0.1:1234", []string{"203.0.113.7, garbage"}, "127.0.0.1"},
		{"127.0.0.1:1234", []string{"203.0.113.7:443"}, "127.0.0.1"},
		{"127.0.0.1:1234", []string{""}, "127.0.0.1"},
		{"198.51.100.4:1234", []string{"203.0.113.7"}, "198.51.100.4"},
		{"10.0.0.2:1234", []string{"203.0.113.7"}, "10.0.0.2"},
		{"not an address", []string{"203.0.113.7"}, "invalid IP"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		r.RemoteAddr = tc.remote
		for _, v := range tc.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := clientAddress(r).String(); got != tc.want {
			t.Errorf("remote %q forwarded %q: %s, want %s", tc.remote, tc.xff, got, tc.want)
		}
	}
}

func TestLimitKey(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.0.5", "192.168.1.1", "169.254.1.1",
		"fd00::1", "fe80::1", "100.64.0.1", "100.127.255.254", "0.0.0.0", "::",
	} {
		if key, ok := limitKey(netip.MustParseAddr(addr)); ok {
			t.Errorf("%s is limited as %s", addr, key)
		}
	}
	for addr, want := range map[string]string{
		"203.0.113.7":            "203.0.113.7",
		"::ffff:203.0.113.7":     "203.0.113.7",
		"100.128.0.1":            "100.128.0.1",
		"2001:db8:1:2::1":        "2001:db8:1:2::",
		"2001:db8:1:2:ffff::9":   "2001:db8:1:2::",
		"2001:db8:1:3:1:2:3:4":   "2001:db8:1:3::",
		"2001:db8:1:2::1%eth0":   "2001:db8:1:2::",
		"::ffff:100.64.0.1":      "",
		"::ffff:192.168.0.1":     "",
		"2001:db8:ffff:ffff::ab": "2001:db8:ffff:ffff::",
	} {
		key, ok := limitKey(netip.MustParseAddr(addr))
		if want == "" {
			if ok {
				t.Errorf("%s is limited as %s", addr, key)
			}
			continue
		}
		if !ok || key.String() != want {
			t.Errorf("%s: key %s %v, want %s", addr, key, ok, want)
		}
	}
}

// limitClock is a clock a test moves by hand.
type limitClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *limitClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *limitClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newLimitClock() *limitClock {
	return &limitClock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
}

// limitServer is a server with an operator token and a limiter on clock.
func limitServer(t *testing.T, clock *limitClock) (*Server, http.Handler) {
	t.Helper()
	s := &Server{Service: service.New(&fakeMail{}), Token: "operator-token", Domain: "example.com"}
	s.failures = newFailureCounter(clock.Now, failureTableSize)
	return s, s.Handler()
}

// limitCall sends one request from remote, with forwarded as X-Forwarded-For when it is set.
func limitCall(h http.Handler, method, path, remote, forwarded, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	r.RemoteAddr = remote
	if forwarded != "" {
		r.Header.Set("X-Forwarded-For", forwarded)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func expectCode(t *testing.T, rec *httptest.ResponseRecorder, want int, what string) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s: %d, want %d: %s", what, rec.Code, want, rec.Body.String())
	}
}

func expectLimited(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	expectCode(t, rec, http.StatusTooManyRequests, what)
	if rec.Header().Get("Retry-After") != "60" || rec.Header().Get("Content-Type") != "application/problem+json" ||
		!strings.Contains(rec.Body.String(), `"status":429`) {
		t.Fatalf("%s: headers %v body %s", what, rec.Header(), rec.Body.String())
	}
}

func TestFailedCredentialsLimitAnAddress(t *testing.T) {
	clock := newLimitClock()
	_, h := limitServer(t, clock)
	const guesser = "203.0.113.7:4000"
	for i := range failureLimit {
		path := "/v1/inboxes"
		if i%2 == 1 {
			path = "/mcp"
		}
		expectCode(t, limitCall(h, http.MethodGet, path, guesser, "", fmt.Sprintf("wrong-%d", i)), http.StatusUnauthorized, "wrong token")
	}
	expectLimited(t, limitCall(h, http.MethodGet, "/v1/inboxes", guesser, "", "wrong"), "eleventh wrong token")
	// The address is refused before its credential is checked, so the right token is refused too.
	expectLimited(t, limitCall(h, http.MethodGet, "/v1/inboxes", "203.0.113.7:4001", "", "operator-token"), "right token while limited")

	// Another address is served.
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "198.51.100.9:4000", "", "operator-token"), http.StatusOK, "other address")
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "198.51.100.9:4000", "", "wrong"), http.StatusUnauthorized, "other address, wrong token")

	clock.Add(failureWindow - time.Second)
	expectLimited(t, limitCall(h, http.MethodGet, "/v1/inboxes", guesser, "", "operator-token"), "inside the window")
	clock.Add(time.Second)
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", guesser, "", "operator-token"), http.StatusOK, "after the window")
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", guesser, "", "wrong"), http.StatusUnauthorized, "a new window")
}

func TestARightTokenAndNoTokenAreNotCounted(t *testing.T) {
	_, h := limitServer(t, newLimitClock())
	const client = "203.0.113.8:4000"
	for range 3 * failureLimit {
		expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", client, "", "operator-token"), http.StatusOK, "right token")
		expectCode(t, limitCall(h, http.MethodGet, "/mcp", client, "", ""), http.StatusUnauthorized, "no token")
	}
	for range failureLimit - 1 {
		expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", client, "", "wrong"), http.StatusUnauthorized, "wrong token")
	}
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", client, "", "operator-token"), http.StatusOK, "nine failures")
}

func TestLoopbackAndPrivateAddressesAreNeverLimited(t *testing.T) {
	_, h := limitServer(t, newLimitClock())
	for _, tc := range []struct{ remote, forwarded string }{
		{"127.0.0.1:5000", ""},
		{"[::1]:5000", ""},
		{"10.1.2.3:5000", ""},
		{"172.16.0.5:5000", ""},
		{"192.168.1.1:5000", ""},
		{"169.254.1.1:5000", ""},
		{"[fd00::1]:5000", ""},
		{"[fe80::1]:5000", ""},
		{"100.64.0.1:5000", ""},
		{"127.0.0.1:5000", "10.9.8.7"},
		{"127.0.0.1:5000", "100.100.1.1"},
		{"127.0.0.1:5000", "garbage"},
	} {
		for range 3 * failureLimit {
			expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", tc.remote, tc.forwarded, "wrong"), http.StatusUnauthorized, tc.remote+" "+tc.forwarded)
		}
		expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", tc.remote, tc.forwarded, "operator-token"), http.StatusOK, tc.remote+" "+tc.forwarded)
	}
}

// Behind the proxy on this host, the forwarded address is the one counted.
func TestTheForwardedAddressIsLimited(t *testing.T) {
	_, h := limitServer(t, newLimitClock())
	for range failureLimit {
		expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "127.0.0.1:5000", "203.0.113.20", "wrong"), http.StatusUnauthorized, "wrong token")
	}
	expectLimited(t, limitCall(h, http.MethodGet, "/v1/inboxes", "127.0.0.1:5001", "1.2.3.4, 203.0.113.20", "operator-token"), "forwarded")
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "127.0.0.1:5000", "", "operator-token"), http.StatusOK, "loopback without the header")
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "127.0.0.1:5000", "203.0.113.21", "operator-token"), http.StatusOK, "another forwarded address")
	// A peer that is not loopback cannot name the limited address.
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "198.51.100.30:5000", "203.0.113.20", "operator-token"), http.StatusOK, "header from a remote peer")
}

func TestAnIPv6SlashSixtyFourSharesACount(t *testing.T) {
	_, h := limitServer(t, newLimitClock())
	for i := range failureLimit {
		remote := "[2001:db8:1:2::1]:5000"
		if i%2 == 1 {
			remote = fmt.Sprintf("[2001:db8:1:2:%x::9]:5000", i)
		}
		expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", remote, "", "wrong"), http.StatusUnauthorized, remote)
	}
	expectLimited(t, limitCall(h, http.MethodGet, "/v1/inboxes", "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:5000", "", "operator-token"), "same /64")
	expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "[2001:db8:1:3::1]:5000", "", "operator-token"), http.StatusOK, "next /64")
}

func TestAnIPv4MappedAddressCountsAsIPv4(t *testing.T) {
	_, h := limitServer(t, newLimitClock())
	for range failureLimit {
		expectCode(t, limitCall(h, http.MethodGet, "/v1/inboxes", "[::ffff:203.0.113.40]:5000", "", "wrong"), http.StatusUnauthorized, "mapped")
	}
	expectLimited(t, limitCall(h, http.MethodGet, "/v1/inboxes", "203.0.113.40:5000", "", "operator-token"), "plain IPv4")
}

func TestAFullTableNeverBlocksAnUnknownAddress(t *testing.T) {
	clock := newLimitClock()
	c := newFailureCounter(clock.Now, failureTableSize)
	public := func(i int) netip.Addr { return netip.AddrFrom4([4]byte{203, 0, byte(i >> 8), byte(i)}) }
	for i := range failureTableSize {
		for range failureLimit {
			c.fail(public(i))
		}
		clock.Add(time.Millisecond)
	}
	if len(c.entries) != failureTableSize || !c.blocked(public(0)) || !c.blocked(public(failureTableSize-1)) {
		t.Fatalf("table %d", len(c.entries))
	}
	unknown := netip.MustParseAddr("192.0.2.200")
	if c.blocked(unknown) {
		t.Fatal("an address with no entry is blocked")
	}
	// A new address makes room by forgetting the oldest entry.
	for range failureLimit {
		c.fail(unknown)
	}
	if len(c.entries) != failureTableSize || c.blocked(public(0)) || !c.blocked(public(1)) || !c.blocked(unknown) {
		t.Fatalf("after a new address: table %d, oldest blocked %v", len(c.entries), c.blocked(public(0)))
	}
	// Entries whose window has passed are removed first.
	clock.Add(failureWindow)
	c.fail(netip.MustParseAddr("192.0.2.201"))
	if len(c.entries) != 1 {
		t.Fatalf("expired entries kept: %d", len(c.entries))
	}
}

func TestFailureCounterIsSafeForConcurrentUse(t *testing.T) {
	clock := newLimitClock()
	c := newFailureCounter(clock.Now, 64)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 500 {
				addr := netip.AddrFrom4([4]byte{203, 0, byte(g), byte(i % 100)})
				c.fail(addr)
				_ = c.blocked(addr)
				if i%100 == 0 {
					clock.Add(time.Second)
				}
			}
		}()
	}
	wg.Wait()
	if len(c.entries) > 64 {
		t.Fatalf("table %d", len(c.entries))
	}
}

// A blocked address is refused before the registration body is read. Counting wrong codes
// needs PostgreSQL: see TestWrongConnectCodesAreLimited.
func TestRegisterRefusesALimitedAddress(t *testing.T) {
	s, h := limitServer(t, newLimitClock())
	limited := netip.MustParseAddr("203.0.113.50")
	for range failureLimit {
		s.failures.fail(limited)
	}
	rec := limitCall(h, http.MethodPost, "/v1/register", "203.0.113.50:6000", "", "")
	expectLimited(t, rec, "limited address")
	// Registration is unavailable without a database. That answer is not a failed code and is
	// not counted.
	for range 2 * failureLimit {
		expectCode(t, limitCall(h, http.MethodPost, "/v1/register", "203.0.113.51:6000", "", ""), http.StatusServiceUnavailable, "no database")
	}
}

func TestSignInRefusesALimitedAddress(t *testing.T) {
	s, h := limitServer(t, newLimitClock())
	for range failureLimit {
		s.failures.fail(netip.MustParseAddr("203.0.113.60"))
	}
	r := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader("code=ABCD"))
	r.RemoteAddr = "127.0.0.1:7000"
	r.Header.Set("X-Forwarded-For", "203.0.113.60")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "Too many failed attempts") {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}
