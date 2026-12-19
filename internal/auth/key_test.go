// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

func keyDirectory(t *testing.T) (*Directory, *fakeStore) {
	t.Helper()
	db := newFakeStore()
	dir := NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787")
	dir.SetDB(db)
	return dir, db
}

func TestKeyIsShownOnceAndOnlyItsHashIsStored(t *testing.T) {
	dir, db := keyDirectory(t)
	record, key, err := dir.IssueKey("ada", "laptop", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, KeyPrefix) || len(key) != len(KeyPrefix)+43 || !wellFormedKey(key) {
		t.Fatalf("key shape %q", key)
	}
	if record.ID == "" || record.Agent != "ada" || record.Label != "laptop" || record.Created.IsZero() {
		t.Fatalf("record %+v", record)
	}
	stored := db.keys[record.ID]
	sum := sha256.Sum256([]byte(key))
	if !bytes.Equal(stored.hash, sum[:]) {
		t.Fatal("the stored value is not the SHA-256 of the key")
	}
	if strings.Contains(record.ID, strings.TrimPrefix(key, KeyPrefix)[:8]) {
		t.Fatalf("the key id %q is derived from the key", record.ID)
	}
	agent, id, err := dir.VerifyKey(key)
	if err != nil || agent != "ada" || id != record.ID {
		t.Fatalf("verify agent %q id %q err %v", agent, id, err)
	}
	_, second, err := dir.IssueKey("ada", "", 10)
	if err != nil || second == key {
		t.Fatalf("a second key repeated the first: err %v", err)
	}
}

func TestKeyIsNotAnAccessToken(t *testing.T) {
	dir, _ := keyDirectory(t)
	_, key, err := dir.IssueKey("ada", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if subject, operator, err := dir.Verify(key); !errors.Is(err, ErrRejected) || subject != "" || operator {
		t.Fatalf("a key passed as an access token: subject %q operator %v err %v", subject, operator, err)
	}
	if !IsKey(key) || IsKey("eyJzdWIiOiJhZGEifQ.sig") {
		t.Fatal("IsKey does not tell a key from a token")
	}
}

func TestUnknownOrMalformedKeyIsRejected(t *testing.T) {
	dir, db := keyDirectory(t)
	_, key, err := dir.IssueKey("ada", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	unknown := KeyPrefix + strings.Repeat("A", 43)
	for name, value := range map[string]string{
		"unknown":      unknown,
		"prefix only":  KeyPrefix,
		"short":        key[:len(key)-1],
		"long":         key + "A",
		"not base64":   KeyPrefix + strings.Repeat("!", 43),
		"padded":       KeyPrefix + strings.Repeat("A", 42) + "=",
		"another case": strings.ToUpper(key[:9]) + key[9:],
	} {
		if agent, id, err := dir.VerifyKey(value); !errors.Is(err, ErrRejected) || agent != "" || id != "" {
			t.Fatalf("%s: agent %q id %q err %v", name, agent, id, err)
		}
	}
	// A malformed key is refused before the store is read, so a store failure cannot turn it into a 503.
	db.keyErr = errors.New("connection refused")
	if _, _, err := dir.VerifyKey(KeyPrefix + "short"); !errors.Is(err, ErrRejected) {
		t.Fatalf("malformed key during a store failure %v", err)
	}
}

func TestRevokedKeyIsRejectedOnTheNextUse(t *testing.T) {
	dir, _ := keyDirectory(t)
	record, key, err := dir.IssueKey("ada", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := dir.IssueKey("ada", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := dir.VerifyKey(key); err != nil {
		t.Fatal(err)
	}
	revoked, found, err := dir.RevokeKey(record.ID)
	if err != nil || !found || revoked.Revoked.IsZero() {
		t.Fatalf("revoke %+v found %v err %v", revoked, found, err)
	}
	if _, _, err := dir.VerifyKey(key); !errors.Is(err, ErrRejected) {
		t.Fatalf("revoked key %v", err)
	}
	if agent, _, err := dir.VerifyKey(other); err != nil || agent != "ada" {
		t.Fatalf("revoking one key stopped another: agent %q err %v", agent, err)
	}
	again, found, err := dir.RevokeKey(record.ID)
	if err != nil || !found || !again.Revoked.Equal(revoked.Revoked) {
		t.Fatalf("second revoke %+v found %v err %v", again, found, err)
	}
	if _, found, err := dir.RevokeKey("nope"); err != nil || found {
		t.Fatalf("unknown id found %v err %v", found, err)
	}
}

func TestKeyOnlyAgentCanBeSuspendedAndResumed(t *testing.T) {
	dir, _ := keyDirectory(t)
	_, key, err := dir.IssueKey("kai", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := dir.Suspend("kai"); err != nil || !found {
		t.Fatalf("suspend a key-only agent found %v err %v", found, err)
	}
	if _, _, err := dir.VerifyKey(key); !errors.Is(err, ErrRejected) {
		t.Fatalf("suspended agent's key %v", err)
	}
	if found, err := dir.Resume("kai"); err != nil || !found {
		t.Fatalf("resume found %v err %v", found, err)
	}
	if agent, _, err := dir.VerifyKey(key); err != nil || agent != "kai" {
		t.Fatalf("resumed agent's key agent %q err %v", agent, err)
	}
}

func TestKeyFailsClosedWhenTheStoreCannotBeRead(t *testing.T) {
	dir, db := keyDirectory(t)
	_, key, err := dir.IssueKey("ada", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	db.keyErr = errors.New("connection refused")
	agent, _, err := dir.VerifyKey(key)
	if !errors.Is(err, ErrUnavailable) || agent != "" || strings.Contains(err.Error(), key) {
		t.Fatalf("key lookup failure: agent %q err %v", agent, err)
	}
	db.keyErr = nil
	db.readErr = errors.New("connection refused")
	agent, _, err = dir.VerifyKey(key)
	if !errors.Is(err, ErrUnavailable) || agent != "" {
		t.Fatalf("suspension read failure: agent %q err %v", agent, err)
	}
}

func TestKeysNeedADatabase(t *testing.T) {
	dir := NewDirectory([]byte("signing-key"), "http://127.0.0.1:8787")
	if dir.KeysEnabled() {
		t.Fatal("keys enabled without a database")
	}
	if _, key, err := dir.IssueKey("ada", "", 10); !errors.Is(err, ErrNoKeyStore) || key != "" {
		t.Fatalf("issue without a database key %q err %v", key, err)
	}
	if _, _, err := dir.VerifyKey(KeyPrefix + strings.Repeat("A", 43)); !errors.Is(err, ErrRejected) {
		t.Fatalf("verify without a database %v", err)
	}
	if _, err := dir.Keys("ada"); !errors.Is(err, ErrNoKeyStore) {
		t.Fatalf("list without a database %v", err)
	}
	if _, _, err := dir.RevokeKey("id"); !errors.Is(err, ErrNoKeyStore) {
		t.Fatalf("revoke without a database %v", err)
	}
}

func TestKeyLimitCountsKeysThatAreNotRevoked(t *testing.T) {
	dir, _ := keyDirectory(t)
	first, _, err := dir.IssueKey("ada", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := dir.IssueKey("ada", "", 2); err != nil {
		t.Fatal(err)
	}
	if _, key, err := dir.IssueKey("ada", "", 2); !errors.Is(err, store.ErrKeyLimit) || key != "" {
		t.Fatalf("third key %q err %v", key, err)
	}
	if _, _, err := dir.IssueKey("bob", "", 2); err != nil {
		t.Fatalf("another agent's limit %v", err)
	}
	if _, _, err := dir.RevokeKey(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dir.IssueKey("ada", "", 2); err != nil {
		t.Fatalf("after a revoke %v", err)
	}
	if _, _, err := dir.IssueKey(" ", "", 2); !errors.Is(err, ErrRejected) {
		t.Fatalf("empty agent %v", err)
	}
}

func TestKeyLastUseIsWrittenAboutOnceAMinute(t *testing.T) {
	dir, db := keyDirectory(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	dir.now = func() time.Time { return now }
	record, key, err := dir.IssueKey("ada", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, _, err := dir.VerifyKey(key); err != nil {
			t.Fatal(err)
		}
	}
	if db.touches != 1 || !db.keys[record.ID].record.LastUsed.Equal(now) {
		t.Fatalf("touches %d last used %v", db.touches, db.keys[record.ID].record.LastUsed)
	}
	now = now.Add(30 * time.Second)
	if _, _, err := dir.VerifyKey(key); err != nil || db.touches != 1 {
		t.Fatalf("within the minute touches %d err %v", db.touches, err)
	}
	now = now.Add(31 * time.Second)
	if _, _, err := dir.VerifyKey(key); err != nil || db.touches != 2 {
		t.Fatalf("after the minute touches %d err %v", db.touches, err)
	}
	now = now.Add(2 * time.Minute)
	db.touchErr = errors.New("read-only transaction")
	if agent, _, err := dir.VerifyKey(key); err != nil || agent != "ada" {
		t.Fatalf("a failed last-use write failed the request: agent %q err %v", agent, err)
	}
}
