// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

const (
	// RefreshTokenTTL is how long a refresh token lives. Each refresh issues a new one, so a
	// connection that is used stays signed in, and one unused this long must sign in again.
	RefreshTokenTTL = 90 * 24 * time.Hour
	// RefreshReuseAllowance is how long after a refresh token was replaced it is refused without
	// revoking its connection, so a client that lost the answer to a refresh and retries does not
	// lose the connection. After it, presenting the replaced token revokes the connection.
	RefreshReuseAllowance = 30 * time.Second
	// RefreshesPerMinute is the most refresh tokens one connection is issued in a minute, the
	// code exchange included. An access token lives ten minutes, so a client refreshes about
	// once in ten; the limit stops a client that loops the grant from filling the table with
	// replaced tokens, which are kept seven days for reuse detection.
	RefreshesPerMinute = 30
	// RefreshPrefix starts every refresh token, so a secret scanner can find one.
	RefreshPrefix = "inbai_rt_"
	// refreshBytes is the random part of a refresh token.
	refreshBytes = 32
)

// ErrGrant is an authorization code or refresh token that is refused: unknown, expired, used,
// replaced, for another client, redirect URI, or resource, with a PKCE verifier that does not
// match, or whose connection is revoked or whose agent is suspended. The token endpoint answers
// invalid_grant.
var ErrGrant = errors.New("invalid grant")

// ErrNoSignIn is returned when the directory has no sign-in store.
var ErrNoSignIn = errors.New("sign-in needs PostgreSQL")

// RevokedError is the refusal of a code presented a second time, or of a refresh token
// presented after it was replaced. The connection is revoked. It matches ErrGrant.
type RevokedError struct {
	Connection store.Connection
	// Reason says why, for the audit log. It holds no secret.
	Reason string
}

func (e *RevokedError) Error() string {
	return fmt.Sprintf("%s: %s, so connection %s is revoked", ErrGrant, e.Reason, e.Connection.ID)
}

// Is makes a RevokedError match ErrGrant.
func (e *RevokedError) Is(target error) bool { return target == ErrGrant }

// GrantStore is the PostgreSQL state of sign-in grants. *store.Postgres implements it.
type GrantStore interface {
	RedeemCode(ctx context.Context, hash []byte, next store.RefreshToken, decide func(store.CodeState) store.GrantAction) (store.CodeState, store.GrantAction, bool, error)
	RotateRefresh(ctx context.Context, hash []byte, next store.RefreshToken, decide func(store.RefreshState) store.GrantAction) (store.RefreshState, store.GrantAction, bool, error)
	ConnectionActive(ctx context.Context, id, agent string) (bool, error)
}

// SignInEnabled reports whether the directory can exchange authorization codes and refresh
// tokens.
func (d *Directory) SignInEnabled() bool {
	return d.grants != nil
}

// CodeExchange is a token request with grant_type authorization_code. Resource is empty or
// the MCP URL.
type CodeExchange struct {
	Code        string
	ClientID    string
	RedirectURI string
	Verifier    string
	Resource    string
}

// Tokens is a token response: an access token for the MCP URL, its lifetime in seconds, and
// the next refresh token.
type Tokens struct {
	Access    string
	ExpiresIn int
	Refresh   string
}

// ExchangeCode redeems an authorization code. The code must be unused and unexpired, and
// issued to the same client and redirect URI for the same resource; the verifier must hash to
// its PKCE challenge; its connection must not be revoked and its agent not suspended. The
// code is used up whether or not the exchange succeeds. A code presented a second time
// revokes its connection: the answer is a RevokedError. Every other refusal is ErrGrant.
// err wraps ErrUnavailable when the store cannot be read.
func (d *Directory) ExchangeCode(ctx context.Context, req CodeExchange) (Tokens, error) {
	if d.grants == nil {
		return Tokens{}, ErrNoSignIn
	}
	if !wellFormedSecret(req.Code, "", authorizationCodeBytes) {
		return Tokens{}, fmt.Errorf("%w: the authorization code is not known", ErrGrant)
	}
	refresh, next, err := d.newRefresh()
	if err != nil {
		return Tokens{}, err
	}
	now := next.Issued
	var reason string
	decide := func(state store.CodeState) store.GrantAction {
		code := state.Code
		switch {
		case !state.Used.IsZero():
			reason = "the authorization code was used before"
			if state.Connection.ID != "" && state.Connection.Revoked.IsZero() {
				return store.GrantRevoke
			}
		case !now.Before(code.Expires):
			reason = "the authorization code expired"
		case code.ClientID != req.ClientID:
			reason = "the authorization code was issued to another client"
		case code.RedirectURI != req.RedirectURI:
			reason = "redirect_uri is not the one the authorization request named"
		case !pkceMatches(req.Verifier, code.Challenge):
			reason = "code_verifier does not match the code challenge"
		case (req.Resource != "" && req.Resource != code.Resource) || code.Resource != d.Resource():
			reason = "the resource is not the one the authorization request named"
		case state.Connection.ID == "" || state.Connection.Agent != code.Agent || !state.Connection.Revoked.IsZero():
			reason = "the connection is revoked"
		case state.Suspended:
			reason = "the agent is suspended"
		default:
			return store.GrantIssue
		}
		return store.GrantRefuse
	}
	state, action, found, err := d.grants.RedeemCode(ctx, HashSecret(req.Code), next, decide)
	if err != nil {
		return Tokens{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !found {
		return Tokens{}, fmt.Errorf("%w: the authorization code is not known", ErrGrant)
	}
	return d.granted(state.Connection, action, reason, refresh)
}

// Refresh exchanges a refresh token for an access token and a new refresh token, and the
// presented one is replaced. The token must be unexpired and issued to clientID, its
// connection not revoked, and its agent not suspended. A connection that was issued
// RefreshesPerMinute refresh tokens in the last minute is refused, and the token stays valid. A replaced token presented within
// RefreshReuseAllowance of its replacement is refused; after that it revokes the connection,
// and the answer is a RevokedError. Every other refusal is ErrGrant. err wraps ErrUnavailable
// when the store cannot be read.
func (d *Directory) Refresh(ctx context.Context, token, clientID string) (Tokens, error) {
	if d.grants == nil {
		return Tokens{}, ErrNoSignIn
	}
	if !wellFormedSecret(token, RefreshPrefix, refreshBytes) {
		return Tokens{}, fmt.Errorf("%w: the refresh token is not known", ErrGrant)
	}
	refresh, next, err := d.newRefresh()
	if err != nil {
		return Tokens{}, err
	}
	now := next.Issued
	var reason string
	decide := func(state store.RefreshState) store.GrantAction {
		switch {
		case state.Connection.ID == "" || !state.Connection.Revoked.IsZero():
			reason = "the connection is revoked"
		case !state.Replaced.IsZero() && now.Sub(state.Replaced) <= RefreshReuseAllowance:
			reason = "the refresh token was replaced moments ago; use the newer one"
		case !state.Replaced.IsZero():
			reason = "the refresh token was replaced before"
			return store.GrantRevoke
		case state.Connection.ClientID != clientID:
			reason = "the refresh token was issued to another client"
		case state.Recent >= RefreshesPerMinute:
			reason = "this connection refreshed too often in the last minute; retry later with the same refresh token"
		case !now.Before(state.Expires):
			reason = "the refresh token expired"
		case state.Suspended:
			reason = "the agent is suspended"
		default:
			return store.GrantIssue
		}
		return store.GrantRefuse
	}
	state, action, found, err := d.grants.RotateRefresh(ctx, HashSecret(token), next, decide)
	if err != nil {
		return Tokens{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !found {
		return Tokens{}, fmt.Errorf("%w: the refresh token is not known", ErrGrant)
	}
	return d.granted(state.Connection, action, reason, refresh)
}

// granted turns what the store did into tokens or a refusal.
func (d *Directory) granted(conn store.Connection, action store.GrantAction, reason, refresh string) (Tokens, error) {
	switch action {
	case store.GrantIssue:
	case store.GrantRevoke:
		return Tokens{}, &RevokedError{Connection: conn, Reason: reason}
	default:
		return Tokens{}, fmt.Errorf("%w: %s", ErrGrant, reason)
	}
	// A token from a grant names the connection's agent and the MCP URL, never the operator.
	access, err := d.sign(claims{
		Subject:    conn.Agent,
		Audience:   d.Resource(),
		Expires:    d.now().Add(tokenTTL).Unix(),
		Connection: conn.ID,
	})
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{Access: access, ExpiresIn: int(tokenTTL.Seconds()), Refresh: refresh}, nil
}

// newRefresh makes a refresh token and the record that is stored for it.
func (d *Directory) newRefresh() (string, store.RefreshToken, error) {
	secret, err := randomToken(refreshBytes)
	if err != nil {
		return "", store.RefreshToken{}, err
	}
	token := RefreshPrefix + secret
	now := d.now().UTC()
	return token, store.RefreshToken{Hash: HashSecret(token), Issued: now, Expires: now.Add(RefreshTokenTTL)}, nil
}

// VerifyMCP checks an access token presented at the MCP URL. A token from a client credential
// is checked as Verify does. A token from sign-in names the MCP URL as its audience and a
// connection: the connection must exist for the token's agent and not be revoked, and the agent
// must not be suspended, read in one query. Such a token never yields an operator. err wraps
// ErrUnavailable when the state cannot be read.
func (d *Directory) VerifyMCP(ctx context.Context, token string) (subject string, operator bool, err error) {
	body, err := d.parse(token)
	if err != nil {
		return "", false, err
	}
	if body.Audience == d.audience {
		return d.verified(body)
	}
	if d.grants == nil {
		return "", false, ErrRejected
	}
	active, err := d.grants.ConnectionActive(ctx, body.Connection, body.Subject)
	if err != nil {
		return "", false, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !active {
		return "", false, ErrRejected
	}
	return body.Subject, false, nil
}

// ValidPKCE reports whether value can be a PKCE code challenge or verifier: 43 to 128
// characters of A-Z, a-z, 0-9, and -._~ (RFC 7636 section 4.1).
func ValidPKCE(value string) bool {
	if len(value) < 43 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		letter := r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
		digit := r >= '0' && r <= '9'
		if !letter && !digit && !strings.ContainsRune("-._~", r) {
			return false
		}
	}
	return true
}

// pkceMatches reports whether BASE64URL(SHA256(verifier)) is challenge, the S256 method.
func pkceMatches(verifier, challenge string) bool {
	if !ValidPKCE(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(want), []byte(challenge)) == 1
}

// wellFormedSecret reports whether value is prefix and n random bytes in unpadded base64url,
// so a value that cannot be a code or a token is refused before the database is read.
func wellFormedSecret(value, prefix string, n int) bool {
	rest, ok := strings.CutPrefix(value, prefix)
	if !ok || len(rest) != base64.RawURLEncoding.EncodedLen(n) {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	return err == nil && len(raw) == n
}
