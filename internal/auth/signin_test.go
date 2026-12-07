// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"
	"time"
)

func TestAuthorizationCodeIsRandomAndOnlyItsHashIsKept(t *testing.T) {
	code, hash, err := NewAuthorizationCode()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(code))
	if len(code) != 43 || !bytes.Equal(hash, sum[:]) || !bytes.Equal(HashSecret(code), hash) {
		t.Fatalf("code %q hash %x", code, hash)
	}
	other, _, err := NewAuthorizationCode()
	if err != nil || other == code {
		t.Fatalf("a second code repeated the first: %v", err)
	}
	id, err := NewConnectionID()
	if err != nil || !strings.HasPrefix(id, ConnectionIDPrefix) || len(id) != len(ConnectionIDPrefix)+12 || strings.Trim(id[5:], "0123456789abcdefghjkmnpqrstvwxyz") != "" {
		t.Fatalf("connection id %q err %v", id, err)
	}
}

func TestFormTokenBindsTheExactRequest(t *testing.T) {
	dir := NewDirectory([]byte("signing-key"), "https://inbai.example.com/")
	clock := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	dir.now = func() time.Time { return clock }
	fields := []string{"code", "https://claude.ai/client", "https://claude.ai/cb", "challenge", "S256", "state", "", ""}
	token := dir.FormToken(fields...)
	if !dir.CheckFormToken(token, fields...) {
		t.Fatal("the token does not check")
	}
	for i := range fields {
		changed := append([]string(nil), fields...)
		changed[i] += "x"
		if dir.CheckFormToken(token, changed...) {
			t.Fatalf("field %d changed and the token still checks", i)
		}
	}
	// Moving text from one field to the next is a different request.
	shifted := append([]string(nil), fields...)
	shifted[5], shifted[6] = "stat", "e"
	if dir.CheckFormToken(token, shifted...) || dir.CheckFormToken(token, fields[:7]...) {
		t.Fatal("a shifted or shorter request checks")
	}
	other := NewDirectory([]byte("other-key"), "https://inbai.example.com")
	other.now = dir.now
	if other.CheckFormToken(token, fields...) {
		t.Fatal("another signing key accepts the token")
	}
	for _, bad := range []string{"", ".", token + "x", "x" + token, strings.Replace(token, ".", "", 1)} {
		if dir.CheckFormToken(bad, fields...) {
			t.Fatalf("%q checks", bad)
		}
	}
	clock = clock.Add(FormTTL - time.Second)
	if !dir.CheckFormToken(token, fields...) {
		t.Fatal("expired early")
	}
	clock = clock.Add(time.Second)
	if dir.CheckFormToken(token, fields...) {
		t.Fatal("an expired token checks")
	}
	// A form token is not an access token.
	if _, _, err := dir.Verify(token); err == nil {
		t.Fatal("a form token verified as an access token")
	}
	if dir.Resource() != "https://inbai.example.com/mcp" {
		t.Fatalf("resource %s", dir.Resource())
	}
}
