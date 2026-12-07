// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/Impakta-io/inbai/internal/auth"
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
