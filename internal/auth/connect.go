// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"time"
)

// crockford is the Crockford base32 alphabet: digits and upper-case letters without I, L, O, and U.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// codeChars is the length of a connect code without its dashes. Each character carries
// 5 random bits, so a code carries 80.
const codeChars = 16

// AgentIDPrefix starts every agent id the server generates for a registration.
const AgentIDPrefix = "agent-"

// agentIDChars is the random part of a generated agent id: 60 bits.
const agentIDChars = 12

// ReconnectCodeTTL is how long a reconnect code can be used after it was issued.
const ReconnectCodeTTL = 15 * time.Minute

// NewConnectCode returns a new connect code as it is shown, XXXX-XXXX-XXXX-XXXX, and the
// SHA-256 hash that is stored in its place. The code itself is never stored. A reconnect
// code is made the same way, so it is read and hashed as a connect code is.
func NewConnectCode() (code string, hash []byte, err error) {
	raw, err := randomCrockford(codeChars)
	if err != nil {
		return "", nil, err
	}
	code = raw[0:4] + "-" + raw[4:8] + "-" + raw[8:12] + "-" + raw[12:16]
	return code, HashConnectCode(code), nil
}

// NormalizeConnectCode is the code a person meant: upper case, without dashes and spaces,
// with O read as 0 and I and L read as 1, as Crockford base32 reads them.
func NormalizeConnectCode(input string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(input) {
		switch r {
		case '-', ' ', '\t':
		case 'O':
			b.WriteRune('0')
		case 'I', 'L':
			b.WriteRune('1')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HashConnectCode is the SHA-256 hash of the normalized code. Any input has a hash,
// so a malformed code costs the same work as a well-formed one and is then refused.
func HashConnectCode(input string) []byte {
	sum := sha256.Sum256([]byte(NormalizeConnectCode(input)))
	return sum[:]
}

// SameCodeHash compares two code hashes in constant time. An empty stored hash matches nothing.
func SameCodeHash(presented, stored []byte) bool {
	if len(stored) == 0 {
		// Compare anyway, so a server with no code takes as long to refuse as one with a code.
		hmac.Equal(presented, make([]byte, sha256.Size))
		return false
	}
	return hmac.Equal(presented, stored)
}

// NewAgentID returns a generated agent id: AgentIDPrefix and 12 lower-case Crockford
// base32 characters, 60 random bits.
func NewAgentID() (string, error) {
	raw, err := randomCrockford(agentIDChars)
	if err != nil {
		return "", err
	}
	return AgentIDPrefix + strings.ToLower(raw), nil
}

// randomCrockford returns n random Crockford base32 characters. Each comes from one random
// byte masked to 5 bits, and 256 is a multiple of 32, so every character is equally likely.
func randomCrockford(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, n)
	for i, b := range buf {
		out[i] = crockford[b&31]
	}
	return string(out), nil
}
