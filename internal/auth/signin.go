// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"time"
)

// AuthorizationCodeTTL is how long an authorization code may be exchanged.
const AuthorizationCodeTTL = time.Minute

// FormTTL is how long a sign-in page may be submitted after it was shown.
const FormTTL = 10 * time.Minute

// ConnectionIDPrefix starts every connection id.
const ConnectionIDPrefix = "conn-"

// authorizationCodeBytes is the random part of an authorization code.
const authorizationCodeBytes = 32

// NewAuthorizationCode returns a new authorization code, 32 random bytes in base64url, and the
// SHA-256 hash that is stored in its place. The code itself is never stored.
func NewAuthorizationCode() (code string, hash []byte, err error) {
	code, err = randomToken(authorizationCodeBytes)
	if err != nil {
		return "", nil, err
	}
	return code, HashSecret(code), nil
}

// HashSecret is the SHA-256 hash of an authorization code or a refresh token, the value that
// is stored and looked up in its place.
func HashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// NewConnectionID returns a connection id: ConnectionIDPrefix and 12 lower-case Crockford
// base32 characters. It names a connection and is not secret.
func NewConnectionID() (string, error) {
	raw, err := randomCrockford(agentIDChars)
	if err != nil {
		return "", err
	}
	return ConnectionIDPrefix + strings.ToLower(raw), nil
}

// FormToken returns a token for a sign-in form that binds it to fields, the exact parameters
// of the authorization request the page shows, and expires after FormTTL. The page sends it
// back with the code, so a post can only approve the request the person saw.
func (d *Directory) FormToken(fields ...string) string {
	expires := make([]byte, 8)
	binary.BigEndian.PutUint64(expires, uint64(d.now().Add(FormTTL).Unix()))
	return base64.RawURLEncoding.EncodeToString(expires) + "." + base64.RawURLEncoding.EncodeToString(d.formMAC(expires, fields))
}

// CheckFormToken reports whether token was made by FormToken for exactly these fields and has
// not expired.
func (d *Directory) CheckFormToken(token string, fields ...string) bool {
	head, sig, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	expires, err := base64.RawURLEncoding.Strict().DecodeString(head)
	if err != nil || len(expires) != 8 {
		return false
	}
	got, err := base64.RawURLEncoding.Strict().DecodeString(sig)
	if err != nil || !hmac.Equal(got, d.formMAC(expires, fields)) {
		return false
	}
	return int64(binary.BigEndian.Uint64(expires)) > d.now().Unix()
}

// formMAC is an HMAC over the expiry and each field with its length, under a key derived from
// the signing key for this use alone, so a form token is never an access token.
func (d *Directory) formMAC(expires []byte, fields []string) []byte {
	derive := hmac.New(sha256.New, d.key)
	_, _ = derive.Write([]byte("inbai sign-in form"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	_, _ = mac.Write(expires)
	length := make([]byte, 8)
	for _, field := range fields {
		binary.BigEndian.PutUint64(length, uint64(len(field)))
		_, _ = mac.Write(length)
		_, _ = mac.Write([]byte(field))
	}
	return mac.Sum(nil)
}

// Resource is the MCP URL, the issuer with /mcp. A token from sign-in names it as its audience.
func (d *Directory) Resource() string {
	return strings.TrimRight(d.audience, "/") + "/mcp"
}
