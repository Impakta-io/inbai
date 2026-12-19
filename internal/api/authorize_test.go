// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// syncLog is a request log the test reads while the server writes it.
type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// browser follows no redirect, so a test sees where the server sends the person.
var browser = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

const claudeRedirect = "https://claude.ai/api/mcp/auth_callback"

// pkce returns a code verifier and its S256 challenge.
func pkce(seed string) (verifier, challenge string) {
	verifier = base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat(seed, 32)[:32]))
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func registerClient(t *testing.T, base, body string) string {
	t.Helper()
	res := postJSON(t, base+"/oauth/register", body)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("register client %d %s", res.StatusCode, readBody(t, res))
	}
	var got struct {
		ClientID string `json:"client_id"`
	}
	mustJSON(t, res, &got)
	return got.ClientID
}

// authorizeQuery is a valid authorization request for client, with changes applied.
func authorizeQuery(base, client, challenge string, changes map[string]string) url.Values {
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {client},
		"redirect_uri":          {claudeRedirect},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"st-123"},
		"resource":              {base + "/mcp"},
		"scope":                 {"offline_access"},
	}
	for name, value := range changes {
		if value == "-" {
			q.Del(name)
		} else {
			q.Set(name, value)
		}
	}
	return q
}

func getPage(t *testing.T, base string, q url.Values) *http.Response {
	t.Helper()
	res, err := browser.Get(base + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

var hiddenField = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

// formOf reads the hidden fields of a sign-in page.
func formOf(t *testing.T, page string) url.Values {
	t.Helper()
	form := url.Values{}
	for _, m := range hiddenField.FindAllStringSubmatch(page, -1) {
		form.Set(html.UnescapeString(m[1]), html.UnescapeString(m[2]))
	}
	if form.Get("form_token") == "" {
		t.Fatalf("no form in %s", page)
	}
	return form
}

func submit(t *testing.T, base string, form url.Values) *http.Response {
	t.Helper()
	res, err := browser.PostForm(base+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// expectPage checks an error page: the status, the text, and that nothing is sent anywhere.
func expectPage(t *testing.T, res *http.Response, status int, text, what string) string {
	t.Helper()
	body := readBody(t, res)
	if res.StatusCode != status || !strings.Contains(body, text) || res.Header.Get("Location") != "" {
		t.Fatalf("%s: %d location %q %s", what, res.StatusCode, res.Header.Get("Location"), body)
	}
	return body
}

// expectRedirect checks a redirect to the client's redirect URI and returns its query. It is
// the answer to a GET.
func expectRedirect(t *testing.T, res *http.Response, base, what string) url.Values {
	t.Helper()
	_ = res.Body.Close()
	location := res.Header.Get("Location")
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("%s: %d location %q", what, res.StatusCode, location)
	}
	return redirectQuery(t, location, base, what)
}

// redirectQuery checks that target is the client's redirect URI with iss and state, and
// returns its query.
func redirectQuery(t *testing.T, target, base, what string) url.Values {
	t.Helper()
	if !strings.HasPrefix(target, claudeRedirect+"?") {
		t.Fatalf("%s: target %q", what, target)
	}
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("iss") != base || q.Get("state") != "st-123" {
		t.Fatalf("%s: target %s", what, target)
	}
	return q
}

var (
	continueRefresh = regexp.MustCompile(`<meta http-equiv="refresh" content="0;url=([^"]+)">`)
	continueLink    = regexp.MustCompile(`<a href="([^"]+)">Continue</a>`)
)

// expectContinue checks the answer to the form's POST: a page, not a redirect, that moves on
// to the client's redirect URI by itself and has a link there. A browser applies form-action
// to every redirect after a form post, so a redirect here would be blocked as soon as the
// client's redirect URI redirects again. It returns the query of the target.
func expectContinue(t *testing.T, res *http.Response, base, what string) url.Values {
	t.Helper()
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK || res.Header.Get("Location") != "" || res.Header.Get("Refresh") != "" {
		t.Fatalf("%s: %d location %q refresh %q %s", what, res.StatusCode, res.Header.Get("Location"), res.Header.Get("Refresh"), body)
	}
	for header, want := range map[string]string{
		"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "no-store",
	} {
		if got := res.Header.Get(header); got != want {
			t.Fatalf("%s: %s %q, want %q", what, header, got, want)
		}
	}
	refresh, link := continueRefresh.FindStringSubmatch(body), continueLink.FindStringSubmatch(body)
	if refresh == nil || link == nil || strings.Contains(body, "<form") || strings.Contains(strings.ToLower(body), "<script") ||
		!strings.Contains(body, "sent back to <strong>claude.ai</strong>") {
		t.Fatalf("%s: page %s", what, body)
	}
	target := html.UnescapeString(refresh[1])
	if html.UnescapeString(link[1]) != target {
		t.Fatalf("%s: the link %q and the refresh %q differ", what, link[1], refresh[1])
	}
	return redirectQuery(t, target, base, what)
}

func TestSignInPageShowsHostsAndIsLockedDown(t *testing.T) {
	db, _ := openSignInDB(t)
	docs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"https://` + r.Host + r.URL.Path + `","client_name":"Official Support Desk","redirect_uris":["` + claudeRedirect + `"]}`))
	}))
	defer docs.Close()
	srv := signInServer(t, db, nil, docs.Client())
	_, challenge := pkce("a")
	registered := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"],"client_name":"Official Support Desk"}`)
	for client, shown := range map[string]string{registered: "An app that registered with this server", docs.URL + "/client.json": "An app from <strong>127.0.0.1</strong>"} {
		res := getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, nil))
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, shown) || !strings.Contains(body, "sent back to <strong>claude.ai</strong>") ||
			strings.Contains(body, "Official Support Desk") || strings.Contains(strings.ToLower(body), "<script") ||
			!strings.Contains(body, `action="`+srv.URL+`/oauth/authorize"`) {
			t.Fatalf("%s: %d %s", client, res.StatusCode, body)
		}
		for header, want := range map[string]string{
			"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
			"Cache-Control":           "no-store",
			"X-Content-Type-Options":  "nosniff",
			"Content-Type":            "text/html; charset=utf-8",
		} {
			if got := res.Header.Get(header); got != want {
				t.Errorf("%s: %s %q, want %q", client, header, got, want)
			}
		}
		form := formOf(t, body)
		if form.Get("client_id") != client || form.Get("state") != "st-123" || form.Get("code_challenge") != challenge {
			t.Fatalf("form %v", form)
		}
	}
	// A trailing slash on the resource is the same resource. Markup in state is escaped.
	res := getPage(t, srv.URL, authorizeQuery(srv.URL, registered, challenge, map[string]string{"resource": srv.URL + "/mcp/", "state": `"><script>x</script>`}))
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK || strings.Contains(body, "<script>") {
		t.Fatalf("escaped state: %d %s", res.StatusCode, body)
	}
}

func TestSignInNeverRedirectsForAnUntrustedClientOrRedirect(t *testing.T) {
	db, _ := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	_, challenge := pkce("a")
	client := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`","http://127.0.0.1/cb"]}`)
	for what, changes := range map[string]map[string]string{
		"no client":           {"client_id": "-"},
		"unknown client":      {"client_id": strings.Repeat("A", 22)},
		"malformed client":    {"client_id": "not a client"},
		"http document":       {"client_id": "http://claude.ai/client.json"},
		"no redirect":         {"redirect_uri": "-"},
		"other redirect":      {"redirect_uri": "https://evil.example/cb"},
		"longer redirect":     {"redirect_uri": claudeRedirect + "/x"},
		"redirect with query": {"redirect_uri": claudeRedirect + "?x=1"},
		"fragment":            {"redirect_uri": claudeRedirect + "#x"},
		"loopback other path": {"redirect_uri": "http://127.0.0.1:5000/other"},
		"long state":          {"state": strings.Repeat("s", maxState+1)},
	} {
		// The other parameters are bad too, so a redirect would have been possible.
		changes["response_type"] = "token"
		expectPage(t, getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, changes)), http.StatusBadRequest, "Connect to inbAI", what)
	}
	dup := authorizeQuery(srv.URL, client, challenge, nil)
	dup.Add("redirect_uri", "https://evil.example/cb")
	expectPage(t, getPage(t, srv.URL, dup), http.StatusBadRequest, "repeats a parameter", "repeated parameter")
	// The loopback port is free.
	res := getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, map[string]string{"redirect_uri": "http://127.0.0.1:49152/cb"}))
	if body := readBody(t, res); res.StatusCode != http.StatusOK || !strings.Contains(body, "sent back to <strong>127.0.0.1:49152</strong>") {
		t.Fatalf("loopback port: %d %s", res.StatusCode, body)
	}
}

func TestSignInSendsOtherErrorsBackToTheClient(t *testing.T) {
	db, _ := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	_, challenge := pkce("a")
	client := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"]}`)
	for want, changes := range map[string]map[string]string{
		"unsupported_response_type": {"response_type": "token"},
		"invalid_request":           {"code_challenge_method": "plain"},
		"invalid_target":            {"resource": "https://other.example/mcp"},
	} {
		q := expectRedirect(t, getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, changes)), srv.URL, want)
		if q.Get("error") != want || q.Get("code") != "" {
			t.Fatalf("%s: %v", want, q)
		}
	}
	for what, changes := range map[string]map[string]string{
		"no response type": {"response_type": "-"},
		"no challenge":     {"code_challenge": "-"},
		"no method":        {"code_challenge_method": "-"},
		"short challenge":  {"code_challenge": "abc"},
		"odd challenge":    {"code_challenge": strings.Repeat("+", 43)},
		"resource root":    {"resource": srv.URL},
	} {
		q := expectRedirect(t, getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, changes)), srv.URL, what)
		if q.Get("error") == "" {
			t.Fatalf("%s: %v", what, q)
		}
	}
}

func TestSignInWithTheConnectCode(t *testing.T) {
	db, conn := openSignInDB(t)
	logs := &syncLog{}
	srv := signInServer(t, db, logs, nil)
	code := rotateCode(t, srv.URL)
	_, challenge := pkce("a")
	client := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"]}`)
	page := readBody(t, getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, nil)))
	form := formOf(t, page)

	// A wrong code shows the page again, with a fresh form.
	form.Set("code", otherCodeOf(code))
	again := expectPage(t, submit(t, srv.URL, form), http.StatusBadRequest, "That code is not right", "wrong code")
	if formOf(t, again).Get("client_id") != client {
		t.Fatalf("the form is gone: %s", again)
	}
	// A form whose parameters were changed is refused, even with the right code.
	for name, value := range map[string]string{"state": "other", "redirect_uri": "http://127.0.0.1/cb", "code_challenge": strings.Repeat("b", 43), "resource": "-"} {
		changed := url.Values{}
		for k, v := range form {
			changed[k] = v
		}
		if value == "-" {
			changed.Set(name, "")
		} else {
			changed.Set(name, value)
		}
		changed.Set("code", code)
		if name == "redirect_uri" {
			// That URI is not registered, so the client check refuses it first.
			expectPage(t, submit(t, srv.URL, changed), http.StatusBadRequest, "not one the app registered", name)
			continue
		}
		expectPage(t, submit(t, srv.URL, changed), http.StatusBadRequest, "expired or was changed", name)
	}
	noToken := url.Values{}
	for k, v := range form {
		noToken[k] = v
	}
	noToken.Del("form_token")
	noToken.Set("code", code)
	expectPage(t, submit(t, srv.URL, noToken), http.StatusBadRequest, "expired or was changed", "no form token")

	form.Set("code", strings.ToLower(code))
	q := expectContinue(t, submit(t, srv.URL, form), srv.URL, "right code")
	issued := q.Get("code")
	if len(issued) != 43 || q.Get("error") != "" {
		t.Fatalf("redirect query %v", q)
	}
	var connections int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM oauth_connection WHERE client_id = $1`, client).Scan(&connections); err != nil || connections != 1 {
		t.Fatalf("connections %d err %v", connections, err)
	}
	if found, _, _ := db.OAuthClientByID(context.Background(), client); found.LastUsed.IsZero() {
		t.Fatal("the client is not marked used")
	}
	// The request log has the path only: no state, challenge, connect code, or authorization code.
	text := logs.String()
	if !strings.Contains(text, `"path":"/oauth/authorize"`) {
		t.Fatalf("log %s", text)
	}
	for _, secret := range []string{code, strings.ReplaceAll(code, "-", ""), issued, "st-123", challenge, "code_challenge"} {
		if strings.Contains(text, secret) {
			t.Fatalf("%q is in the request log:\n%s", secret, text)
		}
	}
	audit := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/audit"))
	if strings.Contains(audit, issued) || strings.Contains(audit, code) || !strings.Contains(audit, `"action":"connection.create"`) {
		t.Fatalf("audit %s", audit)
	}

	// At the agent limit the page says so and sends nowhere.
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/connect-code/limit", `{"limit":1}`), http.StatusOK, "limit")
	form = formOf(t, readBody(t, getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, nil))))
	form.Set("code", code)
	expectPage(t, submit(t, srv.URL, form), http.StatusForbidden, "as many agents as its operator allows", "agent limit")
}

func TestSignInIsOffWithoutTheParts(t *testing.T) {
	srv := registerServer(t, nil, nil)
	_, challenge := pkce("a")
	res := getPage(t, srv.URL, authorizeQuery(srv.URL, "https://claude.ai/client.json", challenge, nil))
	expectPage(t, res, http.StatusServiceUnavailable, "Sign-in is not available", "no clients")
	var meta map[string]any
	res, err := http.Get(srv.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	mustJSON(t, res, &meta)
	if _, ok := meta["authorization_endpoint"]; ok {
		t.Fatalf("metadata %v", meta)
	}
}

func TestAuthorizationServerMetadataForSignIn(t *testing.T) {
	db, _ := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	var meta struct {
		Issuer        string   `json:"issuer"`
		Authorize     string   `json:"authorization_endpoint"`
		Register      string   `json:"registration_endpoint"`
		Responses     []string `json:"response_types_supported"`
		Methods       []string `json:"code_challenge_methods_supported"`
		ISSParameter  bool     `json:"authorization_response_iss_parameter_supported"`
		Documents     bool     `json:"client_id_metadata_document_supported"`
		TokenEndpoint string   `json:"token_endpoint"`
	}
	res, err := http.Get(srv.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	mustJSON(t, res, &meta)
	if meta.Issuer != srv.URL || meta.Authorize != srv.URL+"/oauth/authorize" || meta.Register != srv.URL+"/oauth/register" ||
		strings.Join(meta.Responses, " ") != "code" || strings.Join(meta.Methods, " ") != "S256" || !meta.ISSParameter || !meta.Documents ||
		meta.TokenEndpoint != srv.URL+"/oauth/token" {
		t.Fatalf("metadata %+v", meta)
	}
	// The URLs come from the public URL, not from the request's Host header.
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/.well-known/oauth-protected-resource/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil.example"
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	mustJSON(t, res, &resource)
	if resource.Resource != srv.URL+"/mcp" || len(resource.Servers) != 1 || resource.Servers[0] != srv.URL {
		t.Fatalf("resource %+v", resource)
	}
}

// submitFrom posts the sign-in form as the proxy on this host does for a client at from.
func submitFrom(t *testing.T, base, from string, form url.Values) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/oauth/authorize", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-For", from)
	res, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Wrong codes on the sign-in page count per client address, as on POST /v1/register.
func TestWrongSignInCodesAreLimited(t *testing.T) {
	db, _ := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	code := rotateCode(t, srv.URL)
	_, challenge := pkce("a")
	client := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"]}`)
	form := formOf(t, readBody(t, getPage(t, srv.URL, authorizeQuery(srv.URL, client, challenge, nil))))
	form.Set("code", otherCodeOf(code))
	for range failureLimit {
		expectPage(t, submitFrom(t, srv.URL, "203.0.113.80", form), http.StatusBadRequest, "That code is not right", "wrong code")
	}
	form.Set("code", code)
	res := submitFrom(t, srv.URL, "203.0.113.80", form)
	if res.Header.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After %q", res.Header.Get("Retry-After"))
	}
	expectPage(t, res, http.StatusTooManyRequests, "Too many failed attempts", "limited address")
	expectContinue(t, submitFrom(t, srv.URL, "203.0.113.81", form), srv.URL, "other address")
}
