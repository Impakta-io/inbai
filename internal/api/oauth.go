// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// clientBodyLimit bounds the POST /oauth/register body. The route needs no credential.
const clientBodyLimit = 16 << 10

// signIn reports whether this server offers client registration and sign-in: it has a client
// directory, which needs PostgreSQL, and its public URL is https or http on a loopback host,
// so the URLs it gives a browser are the ones a person reaches.
func (s *Server) signIn() bool {
	if s.Clients == nil {
		return false
	}
	u, err := url.Parse(s.issuer())
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
	}
	return false
}

// writeOAuthError writes an OAuth error body, RFC 6749 section 5.2. description is for a
// person and never holds a secret.
func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	w.WriteHeader(status)
	body := map[string]string{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	_ = json.NewEncoder(w).Encode(body)
}

// oauthRegister is POST /oauth/register, dynamic client registration (RFC 7591) for public
// clients. Only redirect_uris and client_name are read. Every client authenticates with none
// and uses the authorization_code and refresh_token grants with the code response type; the
// answer says so whatever the request asked for, as RFC 7591 section 3.2.1 allows.
func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) {
	if !s.signIn() {
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable",
			"client registration needs PostgreSQL, the Stalwart mail backend, and an https public URL")
		return
	}
	var req auth.ClientRequest
	r.Body = http.MaxBytesReader(w, r.Body, clientBodyLimit)
	// RFC 7591 section 2 tells a server to ignore client metadata it does not know, so unknown fields are not refused.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeOAuthError(w, http.StatusRequestEntityTooLarge, "invalid_client_metadata", "the body is larger than 16 KiB")
			return
		}
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "the body is not a JSON object with redirect_uris")
		return
	}
	client, err := s.Clients.Register(r.Context(), req)
	switch {
	case errors.Is(err, auth.ErrRedirect):
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
		return
	case errors.Is(err, auth.ErrBusy):
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable", err.Error())
		return
	case err != nil:
		logError(w, err)
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the client could not be stored; try again")
		return
	}
	body := map[string]any{
		"client_id":                  client.ID,
		"client_id_issued_at":        client.Created.Unix(),
		"redirect_uris":              client.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	}
	if client.Name != "" {
		body["client_name"] = client.Name
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, body)
}

// grantTimeout bounds the database work of a sign-in grant. Hosted clients give the token
// endpoint ten seconds.
const grantTimeout = 8 * time.Second

// signInToken answers POST /oauth/token for the authorization_code and refresh_token grants.
// The form is parsed. Each parameter may appear once. A public client sends client_id in the
// form; HTTP Basic is read for the id only.
func (s *Server) signInToken(w http.ResponseWriter, r *http.Request) {
	if !s.signIn() || s.Directory == nil || !s.Directory.SignInEnabled() {
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "this server does not offer sign-in")
		return
	}
	form := r.PostForm
	for name, values := range form {
		if len(values) > 1 {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", name+" is repeated")
			return
		}
	}
	clientID := form.Get("client_id")
	if basic, _, ok := r.BasicAuth(); ok && clientID == "" {
		clientID = basic
	}
	if clientID == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id is missing")
		return
	}
	if !s.mcpResource(form.Get("resource")) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource must be "+s.issuer()+"/mcp")
		return
	}
	resource := ""
	if form.Get("resource") != "" {
		resource = s.Directory.Resource()
	}
	ctx, cancel := context.WithTimeout(r.Context(), grantTimeout)
	defer cancel()
	var tokens auth.Tokens
	var err error
	if form.Get("grant_type") == "authorization_code" {
		for _, name := range []string{"code", "redirect_uri", "code_verifier"} {
			if form.Get(name) == "" {
				writeOAuthError(w, http.StatusBadRequest, "invalid_request", name+" is missing")
				return
			}
		}
		tokens, err = s.Directory.ExchangeCode(ctx, auth.CodeExchange{
			Code: form.Get("code"), ClientID: clientID, RedirectURI: form.Get("redirect_uri"),
			Verifier: form.Get("code_verifier"), Resource: resource,
		})
	} else {
		if form.Get("refresh_token") == "" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is missing")
			return
		}
		tokens, err = s.Directory.Refresh(ctx, form.Get("refresh_token"), clientID)
	}
	var revoked *auth.RevokedError
	if errors.As(err, &revoked) {
		s.Service.ConnectionRevokedForReuse(ctx, revoked.Connection, revoked.Reason)
	}
	switch {
	case errors.Is(err, auth.ErrGrant):
		logError(w, err)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", strings.TrimPrefix(err.Error(), auth.ErrGrant.Error()+": "))
		return
	case err != nil:
		logError(w, err)
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the sign-in state could not be read; retry")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  tokens.Access,
		"token_type":    "bearer",
		"expires_in":    tokens.ExpiresIn,
		"refresh_token": tokens.Refresh,
	})
}

// listConnections is GET /v1/connections, for the operator.
func (s *Server) listConnections(w http.ResponseWriter, r *http.Request) {
	page, err := pageFrom(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	conns, next, err := s.Service.ListConnections(r.Context(), s.requestCaller(r), r.URL.Query().Get("agent"), page)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if conns == nil {
		conns = []store.Connection{}
	}
	body := map[string]any{"connections": conns}
	if token := encodeCursor(next); token != "" {
		body["next"] = token
	}
	writeJSON(w, http.StatusOK, body)
}

// revokeConnection is DELETE /v1/connections/{id}, for the operator.
func (s *Server) revokeConnection(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Service.RevokeConnection(r.Context(), s.requestCaller(r), r.PathValue("id")); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
