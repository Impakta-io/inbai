// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"crypto/sha256"
	"regexp"
	"strings"
	"testing"
)

var codeShape = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}$`)

func TestConnectCodeIsSixteenCrockfordCharactersStoredAsAHash(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		code, hash, err := NewConnectCode()
		if err != nil {
			t.Fatal(err)
		}
		if !codeShape.MatchString(code) {
			t.Fatalf("code %q", code)
		}
		sum := sha256.Sum256([]byte(strings.ReplaceAll(code, "-", "")))
		if !bytes.Equal(hash, sum[:]) {
			t.Fatalf("hash of %q is not SHA-256 of the code without dashes", code)
		}
		if seen[code] {
			t.Fatalf("code %q came twice", code)
		}
		seen[code] = true
	}
}

func TestConnectCodeInputIsNormalized(t *testing.T) {
	want := HashConnectCode("0123-4567-89AB-CDEF")
	for _, typed := range []string{
		"0123456789ABCDEF",
		"0123-4567-89ab-cdef",
		" 0123 4567 89ab cdef ",
		"O123-4567-89AB-CDEF",
		"o123-4567-89AB-CDEF",
	} {
		if !bytes.Equal(HashConnectCode(typed), want) {
			t.Fatalf("%q does not match", typed)
		}
	}
	if !bytes.Equal(HashConnectCode("1111-1111-1111-1111"), HashConnectCode("IiLl-1111-1111-1111")) {
		t.Fatal("I and L do not read as 1")
	}
	for _, other := range []string{"", "0123-4567-89AB-CDEE", "0123-4567-89AB-CDEF0"} {
		if bytes.Equal(HashConnectCode(other), want) {
			t.Fatalf("%q matches", other)
		}
	}
}

func TestSameCodeHash(t *testing.T) {
	stored := HashConnectCode("ABCD-EFGH-JKMN-PQRS")
	if !SameCodeHash(HashConnectCode("abcd efgh jkmn pqrs"), stored) {
		t.Fatal("the right code was refused")
	}
	if SameCodeHash(HashConnectCode("ABCD-EFGH-JKMN-PQRT"), stored) {
		t.Fatal("a wrong code matched")
	}
	if SameCodeHash(make([]byte, sha256.Size), nil) || SameCodeHash(nil, nil) {
		t.Fatal("a code matched a server with no code")
	}
}

func TestAgentIDIsGeneratedWithThePrefix(t *testing.T) {
	shape := regexp.MustCompile(`^agent-[0-9a-hjkmnp-tv-z]{12}$`)
	seen := map[string]bool{}
	for range 200 {
		id, err := NewAgentID()
		if err != nil {
			t.Fatal(err)
		}
		if !shape.MatchString(id) || seen[id] {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
}
