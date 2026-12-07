// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Impakta-io/inbai/internal/store"
)

// Limits on clients. A registration and a metadata document fetch are both reachable by anyone.
const (
	// MaxRedirectURIs is the most redirect URIs one client registers.
	MaxRedirectURIs = 10
	// MaxClientName is the longest client name kept, in characters. A longer one is cut.
	MaxClientName = 100
	// MaxClientIDURL is the longest metadata document URL accepted as a client id, in bytes.
	MaxClientIDURL = 2000
	// ClientLimit is the most registered clients the server keeps.
	ClientLimit = 10000
	// clientStaleAfter is how old a registered client that no sign-in used must be before a
	// full table makes room by removing it.
	clientStaleAfter = time.Hour
	// registerPerMinute and registerPerDay bound registrations across the server.
	registerPerMinute = 20
	registerPerDay    = 1000

	// documentLimit is the largest metadata document read, in bytes.
	documentLimit = 64 << 10
	// documentTimeout bounds one metadata document fetch.
	documentTimeout = 5 * time.Second
	// documentMinTTL and documentMaxTTL bound how long a fetched document is kept. Its
	// Cache-Control max-age chooses within them; without one it is kept documentMinTTL.
	documentMinTTL = 5 * time.Minute
	documentMaxTTL = 24 * time.Hour
	// documentFailTTL is how long a failed fetch is remembered.
	documentFailTTL = time.Minute
	// documentStaleMax is how long after its last successful fetch a document is still served
	// when a later fetch fails or the fetch budget is spent.
	documentStaleMax = 7 * 24 * time.Hour
	// documentCacheSize is the most documents and failures remembered at once.
	documentCacheSize = 1000
	// fetchesPerHost and fetchesPerMinute bound document fetches in one minute, to one host
	// and to all hosts, in this process.
	fetchesPerHost   = 10
	fetchesPerMinute = 60

	// registeredIDBytes is the random part of a registered client id.
	registeredIDBytes = 16
)

// ErrClient is returned when a client id names no client this server accepts: an unknown
// registration, or a metadata document that cannot be fetched or breaks the rules.
var ErrClient = errors.New("client is not known")

// ErrClientMetadata is returned when a registration asks for something this server does not offer.
var ErrClientMetadata = errors.New("client metadata is not accepted")

// ErrBusy is returned when registrations or document fetches are at their limit. The caller
// may try again in a minute.
var ErrBusy = errors.New("too many client registrations or document fetches; try again in a minute")

// ClientStore is the PostgreSQL state registered clients live in. *store.Postgres implements it.
type ClientStore interface {
	SaveOAuthClient(ctx context.Context, client store.OAuthClient, limit int, stale time.Time) error
	OAuthClientByID(ctx context.Context, id string) (store.OAuthClient, bool, error)
	ConsumeBuckets(ctx context.Context, buckets []store.BucketLimit) (bool, error)
}

// Client is an OAuth client as sign-in sees it. A client is public: it has no secret.
//
// A client identifies itself in one of two ways. Its id is the https URL of a client ID
// metadata document, which this server fetches, or an id this server issued at
// POST /oauth/register. Host is the host of the document URL, and empty for a registered
// client: a page names a client by that host and never by a name the client chose.
type Client struct {
	ID           string
	RedirectURIs []string
	Host         string
}

// Clients identifies OAuth clients. It fetches metadata documents with the client it was
// given, which must refuse non-public addresses and redirects, and it keeps registered clients
// in the store.
type Clients struct {
	db    ClientStore
	fetch *http.Client
	hosts []string
	now   func() time.Time

	mu      sync.Mutex
	cache   map[string]cachedDocument
	fetched map[string][]time.Time
	all     []time.Time
}

// cachedDocument is what is known about one client id. client is the last document fetched
// successfully, fresh until until; its ID is empty when no fetch has succeeded. err is the last
// failed fetch, remembered until failUntil. used is the last lookup that returned client.
type cachedDocument struct {
	client    Client
	fetched   time.Time
	until     time.Time
	err       error
	failUntil time.Time
	used      time.Time
}

// usable reports whether the entry holds a document that may still be served at now, fresh or
// stale: one fetched successfully at most documentStaleMax ago.
func (e cachedDocument) usable(now time.Time) bool {
	return e.client.ID != "" && now.Sub(e.fetched) <= documentStaleMax
}

// NewClients returns client identification over db. fetch gets metadata documents: give it a
// client that connects only to public addresses, follows no redirect, and ignores proxy
// variables. hosts, when not empty, are the only hosts a redirect URI may name.
func NewClients(db ClientStore, fetch *http.Client, hosts []string) *Clients {
	return &Clients{
		db:      db,
		fetch:   fetch,
		hosts:   append([]string(nil), hosts...),
		now:     time.Now,
		cache:   map[string]cachedDocument{},
		fetched: map[string][]time.Time{},
	}
}

// RedirectHosts returns the hosts a redirect URI may name. Empty means any host.
func (c *Clients) RedirectHosts() []string {
	return append([]string(nil), c.hosts...)
}

// ClientRequest is a dynamic client registration, RFC 7591. Only these fields are read.
type ClientRequest struct {
	RedirectURIs []string `json:"redirect_uris"`
	ClientName   string   `json:"client_name"`
}

// Register stores a public client with its redirect URIs and returns it. Each URI must pass
// CheckRedirectURI; there are 1 to MaxRedirectURIs of them. The name is display text: control
// characters are removed and it is cut to MaxClientName characters. A bad URI is ErrRedirect.
// Registrations across the server are limited per minute and per day, and the table holds at
// most ClientLimit clients; past either the result is ErrBusy.
func (c *Clients) Register(ctx context.Context, req ClientRequest) (store.OAuthClient, error) {
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > MaxRedirectURIs {
		return store.OAuthClient{}, fmt.Errorf("%w: a client registers 1 to %d redirect_uris", ErrRedirect, MaxRedirectURIs)
	}
	uris := make([]string, 0, len(req.RedirectURIs))
	seen := map[string]bool{}
	for _, uri := range req.RedirectURIs {
		if err := CheckRedirectURI(uri, c.hosts); err != nil {
			return store.OAuthClient{}, err
		}
		if !seen[uri] {
			seen[uri] = true
			uris = append(uris, uri)
		}
	}
	now := c.now().UTC()
	ok, err := c.db.ConsumeBuckets(ctx, []store.BucketLimit{
		{Key: "oauth-register\n" + now.Format(time.DateOnly), Limit: registerPerDay},
		{Key: "oauth-register\n" + now.Format("2006-01-02T15:04"), Limit: registerPerMinute},
	})
	if err != nil {
		return store.OAuthClient{}, err
	}
	if !ok {
		return store.OAuthClient{}, ErrBusy
	}
	id, err := randomToken(registeredIDBytes)
	if err != nil {
		return store.OAuthClient{}, err
	}
	client := store.OAuthClient{ID: id, RedirectURIs: uris, Name: clientName(req.ClientName), Created: now}
	err = c.db.SaveOAuthClient(ctx, client, ClientLimit, now.Add(-clientStaleAfter))
	if errors.Is(err, store.ErrClientLimit) {
		return store.OAuthClient{}, ErrBusy
	}
	if err != nil {
		return store.OAuthClient{}, err
	}
	return client, nil
}

// Lookup returns the client a client id names. An https URL is a metadata document, fetched
// and kept for a while; anything else is a registered client. An id that names no client this
// server accepts is ErrClient. Document fetches past their limit are ErrBusy.
func (c *Clients) Lookup(ctx context.Context, id string) (Client, error) {
	if strings.HasPrefix(id, "https://") {
		return c.document(ctx, id)
	}
	if !registeredID(id) {
		return Client{}, ErrClient
	}
	row, found, err := c.db.OAuthClientByID(ctx, id)
	if err != nil {
		return Client{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !found {
		return Client{}, ErrClient
	}
	return Client{ID: row.ID, RedirectURIs: row.RedirectURIs}, nil
}

// registeredID reports whether id has the shape of an id Register issues, so anything else is
// refused before the database is read.
func registeredID(id string) bool {
	if len(id) != base64.RawURLEncoding.EncodedLen(registeredIDBytes) {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && len(raw) == registeredIDBytes
}

// CheckClientIDURL reports whether raw may be a client ID metadata document URL: https, a
// host, a path other than /, no dot segment, no fragment, no user name or password, and at
// most MaxClientIDURL bytes of printable ASCII.
func CheckClientIDURL(raw string) error {
	bad := fmt.Errorf("%w: a client id URL is https with a host and a path, and no fragment, dot segment, or credentials", ErrClient)
	if len(raw) > MaxClientIDURL || !strings.HasPrefix(raw, "https://") || strings.Contains(raw, "#") {
		return bad
	}
	for _, r := range raw {
		if r <= ' ' || r >= 0x7f {
			return bad
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || !plainAuthority(u.Host) || u.Path == "" || u.Path == "/" {
		return bad
	}
	for _, segment := range strings.Split(u.EscapedPath(), "/") {
		if segment == "." || segment == ".." || strings.EqualFold(segment, "%2e") || strings.EqualFold(segment, "%2e%2e") {
			return bad
		}
	}
	return nil
}

// document returns the client a metadata document describes, from the cache or by a fetch.
//
// A document that was fetched successfully is served fresh until its max-age runs out. After
// that it is fetched again, and when that fetch fails, or the fetch budget is spent, the last
// good document is served for up to documentStaleMax after it was fetched. A failure is
// remembered for documentFailTTL. A client id that was never fetched successfully is refused
// with ErrBusy while the budget is spent: that is accepted, because the budget is what bounds
// the fetches anyone can cause.
//
// The fetch does not end when the caller's request does, so a caller that hangs up cannot turn
// a good document into a remembered failure. A failure is not remembered when the caller's
// context ended during the fetch.
func (c *Clients) document(ctx context.Context, id string) (Client, error) {
	if err := CheckClientIDURL(id); err != nil {
		return Client{}, err
	}
	u, _ := url.Parse(id)
	host := strings.ToLower(u.Hostname())
	now := c.now()
	c.mu.Lock()
	entry, ok := c.cache[id]
	switch {
	case ok && entry.client.ID != "" && now.Before(entry.until):
		client := c.served(id, entry, now)
		c.mu.Unlock()
		return client, nil
	case ok && entry.err != nil && now.Before(entry.failUntil):
		c.mu.Unlock()
		return c.staleOr(id, now, entry.err)
	}
	if !c.allowFetch(host, now) {
		c.mu.Unlock()
		return c.staleOr(id, now, ErrBusy)
	}
	c.mu.Unlock()

	client, ttl, err := c.fetchDocument(context.WithoutCancel(ctx), id, host)
	now = c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry = c.cache[id]
	if err == nil {
		c.remember(id, cachedDocument{client: client, fetched: now, until: now.Add(ttl), used: now})
		return client, nil
	}
	if ctx.Err() == nil {
		entry.err, entry.failUntil = err, now.Add(documentFailTTL)
		c.remember(id, entry)
	}
	if entry.usable(now) {
		return c.served(id, entry, now), nil
	}
	return Client{}, err
}

// staleOr returns the last good document for id when it may still be served, and err otherwise.
func (c *Clients) staleOr(id string, now time.Time, err error) (Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.cache[id]; ok && entry.usable(now) {
		return c.served(id, entry, now), nil
	}
	return Client{}, err
}

// served records that entry's document was returned at now and returns it. c.mu is held.
func (c *Clients) served(id string, entry cachedDocument, now time.Time) Client {
	entry.used = now
	c.cache[id] = entry
	return entry.client
}

// allowFetch counts a fetch from host at now, unless the host or all hosts reached their limit
// in the last minute. c.mu is held.
func (c *Clients) allowFetch(host string, now time.Time) bool {
	since := now.Add(-time.Minute)
	recent := func(times []time.Time) []time.Time {
		kept := times[:0]
		for _, at := range times {
			if at.After(since) {
				kept = append(kept, at)
			}
		}
		return kept
	}
	c.all = recent(c.all)
	for name, times := range c.fetched {
		if kept := recent(times); len(kept) > 0 {
			c.fetched[name] = kept
		} else {
			delete(c.fetched, name)
		}
	}
	if len(c.all) >= fetchesPerMinute || len(c.fetched[host]) >= fetchesPerHost {
		return false
	}
	c.all = append(c.all, now)
	c.fetched[host] = append(c.fetched[host], now)
	return true
}

// remember keeps what is known about a client id, and makes room when the cache is full. It
// removes one entry: an entry with no document that may be served goes first, the one whose
// failure is oldest; then the document that has gone longest without a lookup. So made-up
// client ids push out other failures, not documents that sign-ins use. c.mu is held.
func (c *Clients) remember(id string, entry cachedDocument) {
	if _, ok := c.cache[id]; !ok && len(c.cache) >= documentCacheSize {
		now := c.now()
		victim, victimUsable := "", false
		var victimAt time.Time
		for key, cached := range c.cache {
			usable := cached.usable(now)
			at := cached.failUntil
			if usable {
				at = cached.used
			}
			if victim == "" || (victimUsable && !usable) || (usable == victimUsable && at.Before(victimAt)) {
				victim, victimUsable, victimAt = key, usable, at
			}
		}
		delete(c.cache, victim)
	}
	c.cache[id] = entry
}

// document is the part of a client ID metadata document this server reads.
type documentBody struct {
	ClientID                string          `json:"client_id"`
	RedirectURIs            []string        `json:"redirect_uris"`
	TokenEndpointAuthMethod string          `json:"token_endpoint_auth_method"`
	ClientSecret            json.RawMessage `json:"client_secret"`
}

// fetchDocument gets and checks a metadata document. The document's client_id must be the URL
// it was fetched from. It lists at least one redirect URI that CheckRedirectURI accepts; the
// others are dropped. It has no client secret and does not ask to authenticate with one. ttl
// is how long the document may be kept.
func (c *Clients) fetchDocument(ctx context.Context, id, host string) (Client, time.Duration, error) {
	// ctx carries no cancellation from the request: documentTimeout alone bounds the fetch.
	if c.fetch == nil {
		return Client{}, 0, ErrClient
	}
	ctx, cancel := context.WithTimeout(ctx, documentTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return Client{}, 0, ErrClient
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.fetch.Do(req)
	if err != nil {
		return Client{}, 0, fmt.Errorf("%w: the client metadata document could not be fetched", ErrClient)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return Client{}, 0, fmt.Errorf("%w: the client metadata document answered %d", ErrClient, res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, documentLimit+1))
	if err != nil || len(raw) > documentLimit {
		return Client{}, 0, fmt.Errorf("%w: the client metadata document is unreadable or larger than %d KiB", ErrClient, documentLimit>>10)
	}
	var body documentBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return Client{}, 0, fmt.Errorf("%w: the client metadata document is not JSON", ErrClient)
	}
	if body.ClientID != id {
		return Client{}, 0, fmt.Errorf("%w: the client metadata document names another client_id", ErrClient)
	}
	if len(body.ClientSecret) > 0 || strings.HasPrefix(body.TokenEndpointAuthMethod, "client_secret") {
		return Client{}, 0, fmt.Errorf("%w: a client metadata document cannot use a client secret", ErrClient)
	}
	var uris []string
	for _, uri := range body.RedirectURIs {
		if len(uris) < MaxRedirectURIs && CheckRedirectURI(uri, nil) == nil {
			uris = append(uris, uri)
		}
	}
	if len(uris) == 0 {
		return Client{}, 0, fmt.Errorf("%w: the client metadata document lists no redirect URI this server accepts", ErrClient)
	}
	return Client{ID: id, RedirectURIs: uris, Host: host}, documentTTL(res.Header.Get("Cache-Control")), nil
}

// documentTTL is the max-age of a Cache-Control header, kept between documentMinTTL and
// documentMaxTTL. Without a max-age it is documentMinTTL.
func documentTTL(header string) time.Duration {
	for _, directive := range strings.Split(header, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(directive), "=")
		if !ok || !strings.EqualFold(name, "max-age") {
			continue
		}
		seconds, err := strconv.ParseInt(strings.Trim(value, `"`), 10, 64)
		if err != nil || seconds < 0 {
			break
		}
		ttl := time.Duration(min(seconds, int64(documentMaxTTL/time.Second))) * time.Second
		return max(ttl, documentMinTTL)
	}
	return documentMinTTL
}

// clientName is a registered client's name as it is kept: control and other non-printing
// characters removed, white space as one space each, trimmed, and cut to MaxClientName.
func clientName(raw string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError:
			return -1
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, raw)
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxClientName {
		name = string([]rune(name)[:MaxClientName])
	}
	return name
}
