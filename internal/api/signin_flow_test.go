// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// tokenResponse is a POST /oauth/token answer, success or error.
type tokenResponse struct {
	Status      int
	CacheCtl    string
	Access      string `json:"access_token"`
	Type        string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
	Refresh     string `json:"refresh_token"`
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

func postToken(t *testing.T, endpoint string, form url.Values) tokenResponse {
	t.Helper()
	res, err := http.PostForm(endpoint, form)
	if err != nil {
		t.Fatal(err)
	}
	var out tokenResponse
	mustJSON(t, res, &out)
	out.Status, out.CacheCtl = res.StatusCode, res.Header.Get("Cache-Control")
	return out
}

func expectGrantError(t *testing.T, got tokenResponse, status int, code, what string) {
	t.Helper()
	if got.Status != status || got.Error != code || got.Access != "" || got.Refresh != "" || got.CacheCtl != "no-store" {
		t.Fatalf("%s: %+v", what, got)
	}
}

// mcpStatus calls whoami on /mcp with a bearer and returns the HTTP status and the tool text.
func mcpStatus(t *testing.T, base, token string) (int, string) {
	t.Helper()
	res := agentJSON(t, base, token, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`)
	return res.StatusCode, readBody(t, res)
}

var resourceMetadataHeader = regexp.MustCompile(`^Bearer resource_metadata="([^"]+)"$`)

// discover follows what a client does with the MCP URL: a 401, the protected resource
// metadata it names, and the authorization server metadata that names.
func discover(t *testing.T, mcpURL string) (authorize, token, register string) {
	t.Helper()
	res, err := http.Post(mcpURL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	m := resourceMetadataHeader.FindStringSubmatch(res.Header.Get("WWW-Authenticate"))
	if res.StatusCode != http.StatusUnauthorized || m == nil {
		t.Fatalf("discovery 401: %d %q", res.StatusCode, res.Header.Get("WWW-Authenticate"))
	}
	res, err = http.Get(m[1])
	if err != nil {
		t.Fatal(err)
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	mustJSON(t, res, &resource)
	if resource.Resource != mcpURL || len(resource.Servers) != 1 {
		t.Fatalf("resource metadata %+v", resource)
	}
	res, err = http.Get(resource.Servers[0] + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Issuer     string   `json:"issuer"`
		Authorize  string   `json:"authorization_endpoint"`
		Token      string   `json:"token_endpoint"`
		Register   string   `json:"registration_endpoint"`
		Grants     []string `json:"grant_types_supported"`
		AuthMethod []string `json:"token_endpoint_auth_methods_supported"`
		Documents  bool     `json:"client_id_metadata_document_supported"`
	}
	mustJSON(t, res, &meta)
	if meta.Issuer != resource.Servers[0] || meta.Authorize == "" || meta.Token == "" || meta.Register == "" || !meta.Documents ||
		strings.Join(meta.Grants, " ") != "client_credentials authorization_code refresh_token" || !strings.Contains(strings.Join(meta.AuthMethod, " "), "none") {
		t.Fatalf("authorization server metadata %+v", meta)
	}
	return meta.Authorize, meta.Token, meta.Register
}

// signInFlow runs the authorize page and the connect code for client and returns the
// authorization code and the PKCE verifier.
func signInFlow(t *testing.T, authorize, mcpURL, client, connectCode, seed string) (code, verifier string) {
	t.Helper()
	verifier, challenge := pkce(seed)
	q := authorizeQuery(strings.TrimSuffix(mcpURL, "/mcp"), client, challenge, nil)
	res, err := browser.Get(authorize + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	page := readBody(t, res)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("page %d %s", res.StatusCode, page)
	}
	form := formOf(t, page)
	form.Set("code", connectCode)
	res, err = browser.PostForm(authorize, form)
	if err != nil {
		t.Fatal(err)
	}
	back := expectContinue(t, res, strings.TrimSuffix(mcpURL, "/mcp"), "sign-in")
	return back.Get("code"), verifier
}

// reconnectCode issues a reconnect code for agent as the operator.
func reconnectCode(t *testing.T, base, agent string) string {
	t.Helper()
	res := operatorJSON(t, base, http.MethodPost, "/v1/agents/"+agent+"/reconnect", "")
	if res.StatusCode != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("reconnect %d %s", res.StatusCode, readBody(t, res))
	}
	var got struct {
		Agent string `json:"agent"`
		Code  string `json:"code"`
	}
	mustJSON(t, res, &got)
	if got.Agent != agent || len(got.Code) != 19 {
		t.Fatalf("reconnect %+v", got)
	}
	return got.Code
}

func mustGet(t *testing.T, target string) *http.Response {
	t.Helper()
	res, err := browser.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func codeForm(client, code, verifier, resource string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "client_id": {client}, "code": {code},
		"redirect_uri": {claudeRedirect}, "code_verifier": {verifier}, "resource": {resource},
	}
}

func refreshForm(client, refresh, resource string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "client_id": {client}, "refresh_token": {refresh}, "resource": {resource}}
}

// connectionOf returns the id and agent of the one connection client holds that is not revoked.
func connectionOf(t *testing.T, conn *pgx.Conn, client string) (id, agent string) {
	t.Helper()
	err := conn.QueryRow(context.Background(), `SELECT id, agent FROM oauth_connection WHERE client_id = $1 AND revoked_at IS NULL`, client).Scan(&id, &agent)
	if err != nil {
		t.Fatal(err)
	}
	return id, agent
}

// TestSignInEndToEnd is a hosted MCP client from discovery to revocation, once with dynamic
// client registration and once with a metadata document.
func TestSignInEndToEnd(t *testing.T) {
	db, conn := openSignInDB(t)
	docs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"https://` + r.Host + r.URL.Path + `","client_name":"Docs client","redirect_uris":["` + claudeRedirect + `"],"token_endpoint_auth_method":"none"}`))
	}))
	defer docs.Close()
	logs := &syncLog{}
	srv := signInServer(t, db, logs, docs.Client())
	mcpURL := srv.URL + "/mcp"
	connectCode := rotateCode(t, srv.URL)
	var secrets []string

	authorize, tokenURL, register := discover(t, mcpURL)
	registered := registerClient(t, strings.TrimSuffix(register, "/oauth/register"), `{"redirect_uris":["`+claudeRedirect+`"],"client_name":"Claude","token_endpoint_auth_method":"none"}`)
	for i, client := range []string{registered, docs.URL + "/oauth/client.json"} {
		code, verifier := signInFlow(t, authorize, mcpURL, client, connectCode, string(rune('a'+i)))
		connection, agent := connectionOf(t, conn, client)

		// The code buys an access token for /mcp and a refresh token.
		first := postToken(t, tokenURL, codeForm(client, code, verifier, mcpURL))
		if first.Status != http.StatusOK || first.Type != "bearer" || first.ExpiresIn != 600 || first.Access == "" ||
			!strings.HasPrefix(first.Refresh, "inbai_rt_") || first.CacheCtl != "no-store" {
			t.Fatalf("%s: code exchange %+v", client, first)
		}
		secrets = append(secrets, connectCode, code, verifier, first.Access, first.Refresh)
		if status, body := mcpStatus(t, srv.URL, first.Access); status != http.StatusOK || !strings.Contains(body, agent) {
			t.Fatalf("%s: whoami %d %s", client, status, body)
		}
		own := "own-" + string(rune('a'+i))
		mustSucceed(t, srv.URL, first.Access, "create_inbox", `{"name":"`+own+`"}`)
		// The token is for /mcp only.
		if res := agentGet(t, srv.URL, first.Access, "/v1/me"); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: a connection token on /v1/me is %d", client, res.StatusCode)
		}
		if res := agentGet(t, srv.URL, first.Access, "/v1/connections"); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: a connection token on /v1/connections is %d", client, res.StatusCode)
		}

		// A refresh rotates the refresh token.
		second := postToken(t, tokenURL, refreshForm(client, first.Refresh, mcpURL))
		if second.Status != http.StatusOK || second.Refresh == first.Refresh || second.Access == "" {
			t.Fatalf("%s: refresh %+v", client, second)
		}
		secrets = append(secrets, second.Access, second.Refresh)
		if status, _ := mcpStatus(t, srv.URL, second.Access); status != http.StatusOK {
			t.Fatalf("%s: refreshed token %d", client, status)
		}
		// The replaced token sent again at once is refused and the connection stays.
		expectGrantError(t, postToken(t, tokenURL, refreshForm(client, first.Refresh, mcpURL)), http.StatusBadRequest, "invalid_grant", "retry")
		if status, _ := mcpStatus(t, srv.URL, second.Access); status != http.StatusOK {
			t.Fatalf("%s: a retry inside the allowance cost the connection: %d", client, status)
		}

		if i == 0 {
			// Later, the replaced token is reuse: the connection is revoked.
			if _, err := conn.Exec(context.Background(), `UPDATE oauth_refresh SET replaced_at = replaced_at - interval '1 minute' WHERE replaced_at IS NOT NULL`); err != nil {
				t.Fatal(err)
			}
			reuse := postToken(t, tokenURL, refreshForm(client, first.Refresh, mcpURL))
			expectGrantError(t, reuse, http.StatusBadRequest, "invalid_grant", "reuse")
			if !strings.Contains(reuse.Description, "revoked") {
				t.Fatalf("reuse description %q", reuse.Description)
			}
			audit := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/audit"))
			if !strings.Contains(audit, `"actor":"`+agent+`","action":"connection.revoke","target":"`+connection) {
				t.Fatalf("audit %s", audit)
			}
		} else {
			// The operator lists the connection and revokes it.
			res := agentGet(t, srv.URL, "operator-token", "/v1/connections?agent="+agent)
			body := readBody(t, res)
			if res.StatusCode != http.StatusOK || !strings.Contains(body, `"id":"`+connection+`"`) || !strings.Contains(body, `"clientHost":"127.0.0.1"`) ||
				!strings.Contains(body, `"lastUsedAt"`) || strings.Contains(body, "revokedAt") {
				t.Fatalf("list %d %s", res.StatusCode, body)
			}
			expectStatus(t, operatorJSON(t, srv.URL, http.MethodDelete, "/v1/connections/"+connection, ""), http.StatusNoContent, "revoke")
			expectStatus(t, operatorJSON(t, srv.URL, http.MethodDelete, "/v1/connections/conn-unknown", ""), http.StatusNotFound, "revoke unknown")
		}
		// Revoked: the newest access token and refresh token both stop at once.
		if status, _ := mcpStatus(t, srv.URL, second.Access); status != http.StatusUnauthorized {
			t.Fatalf("%s: the access token outlived its connection: %d", client, status)
		}
		expectGrantError(t, postToken(t, tokenURL, refreshForm(client, second.Refresh, mcpURL)), http.StatusBadRequest, "invalid_grant", "after revocation")
		// The agent stays, and a new sign-in is a new agent.
		code, verifier = signInFlow(t, authorize, mcpURL, client, connectCode, string(rune('x'+i)))
		_, other := connectionOf(t, conn, client)
		if other == agent {
			t.Fatal("a second sign-in reused the agent")
		}
		third := postToken(t, tokenURL, codeForm(client, code, verifier, ""))
		if third.Status != http.StatusOK {
			t.Fatalf("%s: second sign-in %+v", client, third)
		}
		secrets = append(secrets, code, verifier, third.Access, third.Refresh)
		otherBox := "other-" + string(rune('a'+i))
		mustSucceed(t, srv.URL, third.Access, "create_inbox", `{"name":"`+otherBox+`"}`)
		// The code again revokes the new connection.
		expectGrantError(t, postToken(t, tokenURL, codeForm(client, code, verifier, "")), http.StatusBadRequest, "invalid_grant", "code replay")
		if status, _ := mcpStatus(t, srv.URL, third.Access); status != http.StatusUnauthorized {
			t.Fatalf("%s: a replayed code left its connection: %d", client, status)
		}

		// A reconnect code signs the client in as the first agent again, with its inbox.
		reconnect := reconnectCode(t, srv.URL, agent)
		code, verifier = signInFlow(t, authorize, mcpURL, client, reconnect, string(rune('m'+i)))
		again, same := connectionOf(t, conn, client)
		if same != agent || again == connection {
			t.Fatalf("%s: the reconnect signed in %s on %s, want %s on a new connection", client, same, again, agent)
		}
		back := postToken(t, tokenURL, codeForm(client, code, verifier, mcpURL))
		if back.Status != http.StatusOK {
			t.Fatalf("%s: reconnect exchange %+v", client, back)
		}
		secrets = append(secrets, reconnect, strings.ReplaceAll(reconnect, "-", ""), code, verifier, back.Access, back.Refresh)
		listed := mustSucceed(t, srv.URL, back.Access, "list_inboxes", `{}`)
		if !strings.Contains(listed, "box-"+own) || strings.Contains(listed, otherBox) {
			t.Fatalf("%s: the reconnected connection lists %s", client, listed)
		}
		// The code is used up.
		_, challenge := pkce("z")
		form := formOf(t, readBody(t, mustGet(t, authorize+"?"+authorizeQuery(srv.URL, client, challenge, nil).Encode())))
		form.Set("code", reconnect)
		res, err := browser.PostForm(authorize, form)
		if err != nil {
			t.Fatal(err)
		}
		if page := readBody(t, res); res.StatusCode != http.StatusBadRequest || !strings.Contains(page, "That code is not right") {
			t.Fatalf("%s: a used reconnect code %d %s", client, res.StatusCode, page)
		}
		audit := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/audit"))
		if !strings.Contains(audit, `"actor":"`+agent+`","action":"agent.reconnect.use","target":"`+agent+` connection `+again+`"`) {
			t.Fatalf("%s: audit %s", client, audit)
		}
	}
	text := logs.String()
	if !strings.Contains(text, `"path":"/oauth/token"`) {
		t.Fatalf("log %s", text)
	}
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("a secret is in the request log:\n%s", text)
		}
	}
}

func TestTokenEndpointRefusals(t *testing.T) {
	db, conn := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	tokenURL := srv.URL + "/oauth/token"
	client := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"]}`)
	connectCode := rotateCode(t, srv.URL)
	code, verifier := signInFlow(t, srv.URL+"/oauth/authorize", srv.URL+"/mcp", client, connectCode, "a")
	good := codeForm(client, code, verifier, srv.URL+"/mcp")
	change := func(name, value string) url.Values {
		form := url.Values{}
		for k, v := range good {
			form[k] = append([]string(nil), v...)
		}
		if value == "-" {
			form.Del(name)
		} else {
			form.Set(name, value)
		}
		return form
	}
	for what, tc := range map[string]struct {
		form   url.Values
		status int
		code   string
	}{
		"no client":     {change("client_id", "-"), http.StatusBadRequest, "invalid_request"},
		"no code":       {change("code", "-"), http.StatusBadRequest, "invalid_request"},
		"no verifier":   {change("code_verifier", "-"), http.StatusBadRequest, "invalid_request"},
		"no redirect":   {change("redirect_uri", "-"), http.StatusBadRequest, "invalid_request"},
		"resource":      {change("resource", "https://other.example/mcp"), http.StatusBadRequest, "invalid_target"},
		"resource root": {change("resource", srv.URL), http.StatusBadRequest, "invalid_target"},
		"no refresh":    {url.Values{"grant_type": {"refresh_token"}, "client_id": {client}}, http.StatusBadRequest, "invalid_request"},
		"bad refresh":   {refreshForm(client, "inbai_rt_x", ""), http.StatusBadRequest, "invalid_grant"},
		"other grant":   {change("grant_type", "password"), http.StatusBadRequest, "unsupported_grant_type"},
	} {
		got := postToken(t, tokenURL, tc.form)
		if got.Status != tc.status || got.Error != tc.code {
			t.Fatalf("%s: %+v", what, got)
		}
	}
	repeated := change("code", code)
	repeated.Add("code", code)
	expectGrantError(t, postToken(t, tokenURL, repeated), http.StatusBadRequest, "invalid_request", "repeated")
	// None of those used the code up: a wrong verifier does, and the right one after it is
	// a replay that revokes the connection.
	expectGrantError(t, postToken(t, tokenURL, change("code_verifier", strings.Repeat("v", 43))), http.StatusBadRequest, "invalid_grant", "verifier")
	expectGrantError(t, postToken(t, tokenURL, good), http.StatusBadRequest, "invalid_grant", "after a wrong verifier")
	var revoked int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM oauth_connection WHERE revoked_at IS NOT NULL`).Scan(&revoked); err != nil || revoked != 1 {
		t.Fatalf("revoked %d err %v", revoked, err)
	}
	// The form is bounded.
	big := change("code", strings.Repeat("a", 9<<10))
	res, err := http.PostForm(tokenURL, big)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("large form %d", res.StatusCode)
	}
	// A server that does not offer sign-in has no such grants.
	plain := registerServer(t, nil, nil)
	expectGrantError(t, postToken(t, plain.URL+"/oauth/token", good), http.StatusBadRequest, "unsupported_grant_type", "no sign-in")
}

// TestConnectionTokensAndOtherCredentials checks the audience rules next to the credentials
// that came before sign-in, and that a suspended agent's connection stops on its next call.
func TestConnectionTokensAndOtherCredentials(t *testing.T) {
	db, conn := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	tokenURL := srv.URL + "/oauth/token"
	client := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"]}`)
	connectCode := rotateCode(t, srv.URL)
	code, verifier := signInFlow(t, srv.URL+"/oauth/authorize", srv.URL+"/mcp", client, connectCode, "a")
	tokens := postToken(t, tokenURL, codeForm(client, code, verifier, ""))
	if tokens.Status != http.StatusOK {
		t.Fatalf("exchange %+v", tokens)
	}
	_, agent := connectionOf(t, conn, client)

	// A client credential token and an agent key work on /v1 and /mcp as before.
	ada := agentToken(t, srv.URL, "ada")
	keyRes := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/bob/keys", `{}`)
	var key struct {
		Key string `json:"key"`
	}
	mustJSON(t, keyRes, &key)
	for name, bearer := range map[string]string{"client credential": ada, "agent key": key.Key} {
		if res := agentGet(t, srv.URL, bearer, "/v1/me"); res.StatusCode != http.StatusOK {
			t.Fatalf("%s on /v1/me: %d", name, res.StatusCode)
		}
		if status, _ := mcpStatus(t, srv.URL, bearer); status != http.StatusOK {
			t.Fatalf("%s on /mcp: %d", name, status)
		}
	}
	// The operator token is not a connection: its powers are unchanged.
	if res := agentGet(t, srv.URL, "operator-token", "/v1/connections"); res.StatusCode != http.StatusOK {
		t.Fatalf("operator list %d", res.StatusCode)
	}
	// The connection token works on /mcp, never on /v1, and never as the operator.
	if status, _ := mcpStatus(t, srv.URL, tokens.Access); status != http.StatusOK {
		t.Fatalf("connection token on /mcp: %d", status)
	}
	for _, path := range []string{"/v1/me", "/v1/agents", "/v1/audit", "/v1/connect-code"} {
		res := agentGet(t, srv.URL, tokens.Access, path)
		if res.StatusCode != http.StatusUnauthorized || !strings.Contains(res.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource\"") {
			t.Fatalf("connection token on %s: %d %q", path, res.StatusCode, res.Header.Get("WWW-Authenticate"))
		}
	}
	text := ""
	if _, text = mcpStatus(t, srv.URL, tokens.Access); strings.Contains(text, "operator") {
		t.Fatalf("whoami as the operator: %s", text)
	}
	// Suspension stops the connection on its next call and its next refresh; resume lets it back.
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/"+agent+"/suspend", ""), http.StatusNoContent, "suspend")
	if status, _ := mcpStatus(t, srv.URL, tokens.Access); status != http.StatusUnauthorized {
		t.Fatalf("suspended connection on /mcp: %d", status)
	}
	expectGrantError(t, postToken(t, tokenURL, refreshForm(client, tokens.Refresh, "")), http.StatusBadRequest, "invalid_grant", "suspended refresh")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/"+agent+"/resume", ""), http.StatusNoContent, "resume")
	if status, _ := mcpStatus(t, srv.URL, tokens.Access); status != http.StatusOK {
		t.Fatalf("resumed connection on /mcp: %d", status)
	}
	if got := postToken(t, tokenURL, refreshForm(client, tokens.Refresh, "")); got.Status != http.StatusOK {
		t.Fatalf("resumed refresh %+v", got)
	}
	// Another client's id cannot use the refresh token.
	other := registerClient(t, srv.URL, `{"redirect_uris":["`+claudeRedirect+`"]}`)
	expectGrantError(t, postToken(t, tokenURL, refreshForm(other, tokens.Refresh, "")), http.StatusBadRequest, "invalid_grant", "other client")
}

// TestSignInWhenAFullTableRemovesItsClient follows sign-ins whose registered client a full
// client table removes, or whose client row is gone, at each step after the page was shown.
func TestSignInWhenAFullTableRemovesItsClient(t *testing.T) {
	db, conn := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	ctx := context.Background()
	tokenURL := srv.URL + "/oauth/token"
	connectCode := rotateCode(t, srv.URL)
	body := `{"redirect_uris":["` + claudeRedirect + `"]}`
	removed := registerClient(t, srv.URL, body)
	used := registerClient(t, srv.URL, body)
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := conn.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// One person has the page open for removed. Another finished the form for used, so a
	// sign-in used that client, and it is made the oldest.
	_, challenge := pkce("r")
	res := getPage(t, srv.URL, authorizeQuery(srv.URL, removed, challenge, nil))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("page %d", res.StatusCode)
	}
	pending := formOf(t, readBody(t, res))
	code, verifier := signInFlow(t, srv.URL+"/oauth/authorize", srv.URL+"/mcp", used, connectCode, "u")
	if _, err := conn.Exec(ctx, `UPDATE oauth_client SET created_at = created_at - interval '1 hour' WHERE client_id = $1`, used); err != nil {
		t.Fatal(err)
	}
	// Younger clients that no sign-in used fill the table; the next registration makes room by
	// removing the oldest unused client, removed, though it is seconds old.
	if _, err := conn.Exec(ctx, `
INSERT INTO oauth_client (client_id, redirect_uris, created_at)
SELECT 'filler-' || n, '["https://claude.ai/cb"]', now() + n * interval '1 second' FROM generate_series(1, $1::int) AS n`, auth.ClientLimit-2); err != nil {
		t.Fatal(err)
	}
	newest := registerClient(t, srv.URL, body)
	if got := count(`SELECT count(*) FROM oauth_client`); got != auth.ClientLimit {
		t.Fatalf("%d clients", got)
	}
	if count(`SELECT count(*) FROM oauth_client WHERE client_id = $1`, removed) != 0 ||
		count(`SELECT count(*) FROM oauth_client WHERE client_id = ANY($1)`, []string{used, newest}) != 2 {
		t.Fatal("the full table removed the wrong client")
	}

	// The form for the removed client is refused on the page: no redirect, nothing written.
	pending.Set("code", connectCode)
	expectPage(t, submit(t, srv.URL, pending), http.StatusBadRequest, "does not accept the app", "removed client")
	if count(`SELECT count(*) FROM oauth_connection WHERE client_id = $1`, removed) != 0 || count(`SELECT count(*) FROM registered_agent`) != 1 {
		t.Fatal("a sign-in for a removed client wrote a connection or an agent")
	}

	// A client is used from the form post on, so a full table never removes it before the
	// exchange: the code still buys tokens.
	if got := postToken(t, tokenURL, codeForm(used, code, verifier, "")); got.Status != http.StatusOK || got.Access == "" {
		t.Fatalf("exchange for a used client %+v", got)
	}

	// Were the row gone anyway, the exchange is not refused: the code is bound to the client id,
	// the redirect URI checked when it was issued, and the PKCE verifier, and the token
	// endpoint sends nothing to any redirect URI.
	code, verifier = signInFlow(t, srv.URL+"/oauth/authorize", srv.URL+"/mcp", newest, connectCode, "n")
	if _, err := conn.Exec(ctx, `DELETE FROM oauth_client WHERE client_id = $1`, newest); err != nil {
		t.Fatal(err)
	}
	if got := postToken(t, tokenURL, codeForm(newest, code, verifier, "")); got.Status != http.StatusOK || got.Access == "" {
		t.Fatalf("exchange after the client row is gone %+v", got)
	}
	// A code whose client row is gone still names its client: another client id is invalid_grant.
	code, verifier = signInFlow(t, srv.URL+"/oauth/authorize", srv.URL+"/mcp", used, connectCode, "w")
	if _, err := conn.Exec(ctx, `DELETE FROM oauth_client WHERE client_id = $1`, used); err != nil {
		t.Fatal(err)
	}
	expectGrantError(t, postToken(t, tokenURL, codeForm(newest, code, verifier, "")), http.StatusBadRequest, "invalid_grant", "other client after removal")
}

// ghostClients is the client store with one registered client that has no row, as the
// sign-in page sees a client that a full table removes between the page's check and the
// sign-in's write.
type ghostClients struct {
	*store.Postgres
}

const ghostClient = "AAAAAAAAAAAAAAAAAAAAAA"

func (g ghostClients) OAuthClientByID(ctx context.Context, id string) (store.OAuthClient, bool, error) {
	if id == ghostClient {
		return store.OAuthClient{ID: id, RedirectURIs: []string{claudeRedirect}}, true, nil
	}
	return g.Postgres.OAuthClientByID(ctx, id)
}

func TestSignInWhoseClientIsRemovedDuringTheFormPost(t *testing.T) {
	db, conn := openSignInDB(t)
	srv := signInServerWith(t, db, ghostClients{db}, nil, nil)
	connectCode := rotateCode(t, srv.URL)
	_, challenge := pkce("g")
	res := getPage(t, srv.URL, authorizeQuery(srv.URL, ghostClient, challenge, nil))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("page %d", res.StatusCode)
	}
	form := formOf(t, readBody(t, res))
	form.Set("code", connectCode)
	expectPage(t, submit(t, srv.URL, form), http.StatusBadRequest, "no longer knows the app", "client removed during the post")
	var rows int
	err := conn.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM registered_agent) + (SELECT count(*) FROM oauth_connection) + (SELECT count(*) FROM oauth_code)`).Scan(&rows)
	if err != nil || rows != 0 {
		t.Fatalf("the sign-in wrote %d rows, err %v", rows, err)
	}
}
