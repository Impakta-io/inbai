// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// clientAddress is the address of the client that sent r. It is the peer address of the
// connection. When the peer is a loopback address, the request came through a proxy on this
// host, such as the Caddy that inbai init --public runs, and the client address is the
// right-most X-Forwarded-For entry, the one that proxy wrote. From any other peer the header
// is ignored. An entry that is not an IP address, or no entry, leaves the peer address. The
// result is the zero Addr when the peer address cannot be read.
func clientAddress(r *http.Request) netip.Addr {
	peer := peerAddress(r.RemoteAddr)
	if !peer.IsLoopback() {
		return peer
	}
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return peer
	}
	last := values[len(values)-1]
	if i := strings.LastIndexByte(last, ','); i >= 0 {
		last = last[i+1:]
	}
	got, err := netip.ParseAddr(strings.TrimSpace(last))
	if err != nil {
		return peer
	}
	return got.Unmap().WithZone("")
}

// peerAddress reads the IP address from a RemoteAddr, host and port. An IPv4-mapped IPv6
// address is returned as IPv4.
func peerAddress(remote string) netip.Addr {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap().WithZone("")
}

// The limit on failed credentials. It is fixed: there is no setting.
const (
	// failureLimit is how many failed credentials one address may send in failureWindow.
	failureLimit = 10
	// failureWindow starts at an address's first failure. When it has passed, the count starts again.
	failureWindow = time.Minute
	// failureTableSize is how many addresses the limiter remembers.
	failureTableSize = 4096
)

// carrierGradeNAT is 100.64.0.0/10. net/netip does not count it as private.
var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

// limitKey is the address the limiter counts for addr, and false when addr is never limited.
// A loopback, private, link-local, carrier-grade NAT, or unspecified address is never limited:
// behind a proxy or a NAT many callers share it, and refusing it could refuse everyone. An IPv6
// address counts as its /64, which one host usually holds in full.
func limitKey(addr netip.Addr) (netip.Addr, bool) {
	if !addr.IsValid() {
		return netip.Addr{}, false
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsUnspecified() || carrierGradeNAT.Contains(addr) {
		return netip.Addr{}, false
	}
	if addr.Is6() {
		prefix, err := addr.Prefix(64)
		if err != nil {
			return netip.Addr{}, false
		}
		return prefix.Addr(), true
	}
	return addr, true
}

// failureCounter counts failed credentials per client address. An address that sent
// failureLimit failures within failureWindow of its first is refused until that window has
// passed. It holds at most size addresses, and when full it forgets the oldest, so an address
// it has no entry for is never refused. It is safe for concurrent use. Each inbaid process
// counts on its own.
type failureCounter struct {
	mu      sync.Mutex
	now     func() time.Time
	size    int
	entries map[netip.Addr]failureEntry
}

type failureEntry struct {
	start time.Time
	count int
}

func newFailureCounter(now func() time.Time, size int) *failureCounter {
	return &failureCounter{now: now, size: size, entries: map[netip.Addr]failureEntry{}}
}

// blocked reports whether addr is refused now. It counts nothing.
func (c *failureCounter) blocked(addr netip.Addr) bool {
	if c == nil {
		return false
	}
	key, ok := limitKey(addr)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, found := c.entries[key]
	if !found {
		return false
	}
	if c.now().Sub(entry.start) >= failureWindow {
		delete(c.entries, key)
		return false
	}
	return entry.count >= failureLimit
}

// fail counts one failed credential from addr.
func (c *failureCounter) fail(addr netip.Addr) {
	if c == nil {
		return
	}
	key, ok := limitKey(addr)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry, found := c.entries[key]
	if found && now.Sub(entry.start) < failureWindow {
		entry.count++
		c.entries[key] = entry
		return
	}
	if !found && len(c.entries) >= c.size {
		c.makeRoom(now)
	}
	c.entries[key] = failureEntry{start: now, count: 1}
}

// makeRoom removes every entry whose window has passed, and the oldest entry when that
// frees nothing. The caller holds c.mu.
func (c *failureCounter) makeRoom(now time.Time) {
	var oldest netip.Addr
	var oldestStart time.Time
	for key, entry := range c.entries {
		if now.Sub(entry.start) >= failureWindow {
			delete(c.entries, key)
			continue
		}
		if !oldest.IsValid() || entry.start.Before(oldestStart) {
			oldest, oldestStart = key, entry.start
		}
	}
	if len(c.entries) >= c.size && oldest.IsValid() {
		delete(c.entries, oldest)
	}
}

// retryAfter is the Retry-After value of a refused address, in seconds.
var retryAfter = strconv.Itoa(int(failureWindow / time.Second))

// writeTooManyFailures answers 429 to an address that sent too many failed credentials.
func writeTooManyFailures(w http.ResponseWriter) {
	w.Header().Set("Retry-After", retryAfter)
	writeProblem(w, http.StatusTooManyRequests, "Too many failed attempts",
		"too many failed credentials from this address; retry after "+retryAfter+" seconds")
}
