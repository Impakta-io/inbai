// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func openKeyDB(t *testing.T) *Postgres {
	t.Helper()
	dsn := os.Getenv("INBAI_TEST_DATABASE")
	if dsn == "" {
		t.Skip("INBAI_TEST_DATABASE is not set")
	}
	ctx := context.Background()
	lockTestDB(t, dsn)
	db, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db
}

func keyHash(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

func TestPostgresAgentKeys(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	created := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "k1", Agent: "kai", Label: "laptop", Created: created}, keyHash("one"), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "k2", Agent: "kai", Created: created.Add(time.Second)}, keyHash("two"), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "k3", Agent: "other", Created: created}, keyHash("one"), 10); err == nil {
		t.Fatal("a second key with the same hash was stored")
	}
	exists, err := db.AgentExists(ctx, "kai")
	if err != nil || !exists {
		t.Fatalf("a key-only agent does not exist: %v err %v", exists, err)
	}

	key, ok, err := db.AgentKeyByHash(ctx, keyHash("one"))
	if err != nil || !ok || key.ID != "k1" || key.Agent != "kai" || key.Label != "laptop" || !key.Created.Equal(created) || !key.LastUsed.IsZero() || !key.Revoked.IsZero() {
		t.Fatalf("by hash %+v ok %v err %v", key, ok, err)
	}
	if _, ok, err := db.AgentKeyByHash(ctx, keyHash("none")); err != nil || ok {
		t.Fatalf("unknown hash ok %v err %v", ok, err)
	}

	used := created.Add(time.Hour)
	if err := db.TouchAgentKey(ctx, "k1", used, used.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchAgentKey(ctx, "k1", used.Add(30*time.Second), used.Add(-30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if key, _, _ := db.AgentKeyByHash(ctx, keyHash("one")); !key.LastUsed.Equal(used) {
		t.Fatalf("a touch within the minute was written: %v", key.LastUsed)
	}

	revokedAt := created.Add(2 * time.Hour)
	key, ok, err = db.RevokeAgentKey(ctx, "k1", revokedAt)
	if err != nil || !ok || !key.Revoked.Equal(revokedAt) || key.Agent != "kai" {
		t.Fatalf("revoke %+v ok %v err %v", key, ok, err)
	}
	if key, _, _ = db.RevokeAgentKey(ctx, "k1", revokedAt.Add(time.Hour)); !key.Revoked.Equal(revokedAt) {
		t.Fatalf("a second revoke moved the time: %v", key.Revoked)
	}
	if _, ok, err := db.RevokeAgentKey(ctx, "nope", revokedAt); err != nil || ok {
		t.Fatalf("unknown revoke ok %v err %v", ok, err)
	}
	list, err := db.AgentKeys(ctx, "kai")
	if err != nil || len(list) != 2 || list[0].ID != "k1" || list[1].ID != "k2" || list[0].Revoked.IsZero() || !list[0].LastUsed.Equal(used) {
		t.Fatalf("list %+v err %v", list, err)
	}
	if list, err := db.AgentKeys(ctx, "nobody"); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("empty list %+v err %v", list, err)
	}
}

func TestPostgresKeyLimitHoldsUnderConcurrentCreates(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	const limit, tries = 10, 25
	var wg sync.WaitGroup
	results := make([]error, tries)
	for i := range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := "c" + strconv.Itoa(i)
			results[i] = db.SaveAgentKey(ctx, AgentKey{ID: id, Agent: "ada", Created: time.Now().UTC()}, keyHash(id), limit)
		}()
	}
	wg.Wait()
	stored, refused := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			stored++
		case errors.Is(err, ErrKeyLimit):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if stored != limit || refused != tries-limit {
		t.Fatalf("stored %d refused %d", stored, refused)
	}
	list, err := db.AgentKeys(ctx, "ada")
	if err != nil || len(list) != limit {
		t.Fatalf("held %d err %v", len(list), err)
	}
	if _, _, err := db.RevokeAgentKey(ctx, list[0].ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "after", Agent: "ada", Created: time.Now().UTC()}, keyHash("after"), limit); err != nil {
		t.Fatalf("a revoked key still counted: %v", err)
	}
}

func TestPostgresBackupKeepsAgentKeysByHash(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	created := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "live", Agent: "kai", Label: "ci", Created: created}, keyHash("live"), 10); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAgentKey(ctx, AgentKey{ID: "gone", Agent: "kai", Created: created}, keyHash("gone"), 10); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RevokeAgentKey(ctx, "gone", created.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	snap, err := db.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Encode(snap)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("inbai_ak_")) {
		t.Fatal("backup holds a key")
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Import(ctx, emptySnapshot()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.AgentKeyByHash(ctx, keyHash("live")); ok {
		t.Fatal("an empty restore kept a key")
	}
	if err := db.Import(ctx, decoded); err != nil {
		t.Fatal(err)
	}
	live, ok, err := db.AgentKeyByHash(ctx, keyHash("live"))
	if err != nil || !ok || live.Agent != "kai" || live.Label != "ci" || !live.Revoked.IsZero() {
		t.Fatalf("live key restored %+v ok %v err %v", live, ok, err)
	}
	gone, ok, err := db.AgentKeyByHash(ctx, keyHash("gone"))
	if err != nil || !ok || gone.Revoked.IsZero() {
		t.Fatalf("revoked key restored %+v ok %v err %v", gone, ok, err)
	}

	old, err := Decode([]byte(oldJobBackup))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Import(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.AgentKeyByHash(ctx, keyHash("live")); ok {
		t.Fatal("restoring a file from before keys kept a key its suspensions know nothing about")
	}
}

func TestSnapshotRefusesAnIncompleteAgentKey(t *testing.T) {
	created := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	good := KeyRow{AgentKey: AgentKey{ID: "k", Agent: "kai", Created: created}, Hash: keyHash("k")}
	for name, rows := range map[string][]KeyRow{
		"short hash": {{AgentKey: good.AgentKey, Hash: []byte("short")}},
		"no agent":   {{AgentKey: AgentKey{ID: "k", Created: created}, Hash: good.Hash}},
		"no id":      {{AgentKey: AgentKey{Agent: "kai", Created: created}, Hash: good.Hash}},
		"duplicate":  {good, good},
	} {
		snap := emptySnapshot()
		snap.Keys = rows
		if _, err := Encode(snap); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	snap := emptySnapshot()
	snap.Keys = []KeyRow{good}
	raw, err := Encode(snap)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil || len(decoded.Keys) != 1 || !bytes.Equal(decoded.Keys[0].Hash, good.Hash) || decoded.Keys[0].Agent != "kai" {
		t.Fatalf("decoded %+v err %v", decoded.Keys, err)
	}
}
