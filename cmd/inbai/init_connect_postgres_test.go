// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/keystonelabs-hub/inbai/internal/auth"
)

// TestInitStoresOnlyTheHashOfItsConnectCode runs the database half of init against
// INBAI_TEST_DATABASE: the first run stores a code, a second run keeps it.
func TestInitStoresOnlyTheHashOfItsConnectCode(t *testing.T) {
	dsn := os.Getenv("INBAI_TEST_DATABASE")
	if dsn == "" {
		t.Skip("INBAI_TEST_DATABASE is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(424242)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(424242)`)
		_ = conn.Close(context.Background())
	})
	// The schema exists once any store test or inbaid ran; init creates it otherwise.
	_, _ = conn.Exec(ctx, `TRUNCATE connect_code, audit_event`)

	code, created, err := storeFirstConnectCode(ctx, dsn)
	if err != nil || !created || code == "" {
		t.Fatalf("first run code %q created %v err %v", code, created, err)
	}
	var stored []byte
	if err := conn.QueryRow(ctx, `SELECT code_hash FROM connect_code WHERE id = 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, auth.HashConnectCode(code)) {
		t.Fatal("the stored value is not the hash of the printed code")
	}
	var audits int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action = 'connect-code.rotate' AND actor = 'operator'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit rows %d err %v", audits, err)
	}
	again, created, err := storeFirstConnectCode(ctx, dsn)
	if err != nil || created || again != "" {
		t.Fatalf("second run code %q created %v err %v", again, created, err)
	}
	var after []byte
	if err := conn.QueryRow(ctx, `SELECT code_hash FROM connect_code WHERE id = 1`).Scan(&after); err != nil || !bytes.Equal(after, stored) {
		t.Fatalf("a second init replaced the code (err %v)", err)
	}
}
