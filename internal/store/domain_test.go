// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSnapshotKeepsTheDomainList(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	snap := emptySnapshot()
	snap.Domains = []DomainRow{
		{Name: "agents.example.com", Open: true, Created: at},
		{Name: "second.example", Created: at},
	}
	raw, err := Encode(snap)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.Domains) != 2 || !decoded.Domains[0].Open || decoded.Domains[1].Open ||
		decoded.Domains[1].Name != "second.example" || !decoded.Domains[1].Created.Equal(at) {
		t.Fatalf("domains %+v", decoded.Domains)
	}

	for name, rows := range map[string][]DomainRow{
		"no name":    {{Created: at}},
		"no time":    {{Name: "second.example"}},
		"duplicated": {{Name: "second.example", Created: at}, {Name: "second.example", Open: true, Created: at}},
	} {
		bad := emptySnapshot()
		bad.Domains = rows
		if _, err := Encode(bad); err == nil {
			t.Fatalf("a file with a domain that has %s was written", name)
		}
	}
}

// openDomainTest opens the test database with every table empty, and empties the domain list
// again when the test ends: tests in other packages expect the list to be empty.
func openDomainTest(t *testing.T) (*Postgres, string) {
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
	t.Cleanup(func() {
		_, _ = db.pool.Exec(context.Background(), `TRUNCATE mail_domain`)
		db.Close()
	})
	if err := reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db, dsn
}

func TestPostgresKeepsTheDomainList(t *testing.T) {
	db, _ := openDomainTest(t)
	ctx := context.Background()

	if open, ok, err := db.Domain(ctx, "second.example"); err != nil || ok || open {
		t.Fatalf("a domain that was not added: open %v ok %v err %v", open, ok, err)
	}
	if err := db.AddDomain(ctx, "second.example"); err != nil {
		t.Fatal(err)
	}
	if open, ok, err := db.Domain(ctx, "second.example"); err != nil || !ok || open {
		t.Fatalf("a new domain: open %v ok %v err %v, want listed and not open", open, ok, err)
	}
	if err := db.SaveDomain(ctx, "second.example", true); err != nil {
		t.Fatal(err)
	}
	// Adding a domain again does not close it.
	if err := db.AddDomain(ctx, "second.example"); err != nil {
		t.Fatal(err)
	}
	if open, ok, err := db.Domain(ctx, "second.example"); err != nil || !ok || !open {
		t.Fatalf("an opened domain added again: open %v ok %v err %v", open, ok, err)
	}
	if err := db.SaveDomain(ctx, "agents.example.com", false); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ListDomains(ctx)
	if err != nil || len(rows) != 2 || rows[0].Name != "agents.example.com" || rows[0].Open ||
		rows[1].Name != "second.example" || !rows[1].Open || rows[1].Created.IsZero() {
		t.Fatalf("list %+v err %v", rows, err)
	}
	if err := db.SaveDomain(ctx, "second.example", false); err != nil {
		t.Fatal(err)
	}
	if open, ok, err := db.Domain(ctx, "second.example"); err != nil || !ok || open {
		t.Fatalf("a closed domain: open %v ok %v err %v", open, ok, err)
	}
}

func TestPostgresBackupKeepsTheDomainList(t *testing.T) {
	db, _ := openDomainTest(t)
	ctx := context.Background()
	if err := db.SaveDomain(ctx, "second.example", true); err != nil {
		t.Fatal(err)
	}
	if err := db.AddDomain(ctx, "third.example"); err != nil {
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
	if !strings.Contains(string(raw), `"domains"`) {
		t.Fatalf("the backup has no domain list: %s", raw)
	}

	// The restore replaces the list: a row that is not in the file goes, a changed row is put back.
	if err := db.SaveDomain(ctx, "second.example", false); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDomain(ctx, "later.example", true); err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Import(ctx, decoded); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ListDomains(ctx)
	if err != nil || len(rows) != 2 || rows[0].Name != "second.example" || !rows[0].Open ||
		rows[1].Name != "third.example" || rows[1].Open || !rows[0].Created.Equal(snap.Domains[0].Created) {
		t.Fatalf("restored list %+v err %v", rows, err)
	}

	// A file written before the list existed has no domains. The server's list stays as it is.
	old, err := Decode([]byte(oldJobBackup))
	if err != nil {
		t.Fatal(err)
	}
	if old.Domains != nil {
		t.Fatalf("an old file gained domains %+v", old.Domains)
	}
	if err := db.Import(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, found, err := db.Job(ctx, "old-job"); err != nil || !found {
		t.Fatalf("the old file was not restored: found %v err %v", found, err)
	}
	rows, err = db.ListDomains(ctx)
	if err != nil || len(rows) != 2 || !rows[0].Open {
		t.Fatalf("list after an old file %+v err %v, want it unchanged", rows, err)
	}

	// A file from a server with an empty list empties it.
	if err := db.Import(ctx, emptySnapshot()); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ListDomains(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("list after an empty file %+v err %v", rows, err)
	}
}

// A database an older release made has no mail_domain table. Open adds it and leaves the
// rows of the other tables as they are.
func TestOlderDatabaseGainsTheDomainTable(t *testing.T) {
	opened, dsn := openDomainTest(t)
	ctx := context.Background()
	if err := opened.SaveGrant(ctx, "ada", "inbox-a", "read"); err != nil {
		t.Fatal(err)
	}
	if err := opened.SaveRetention(ctx, "server", 14); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.pool.Exec(ctx, `DROP TABLE mail_domain`); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if rows, err := db.ListDomains(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("new table: rows %+v err %v", rows, err)
	}
	if granted, err := db.HasGrant(ctx, "ada", "inbox-a", "read"); err != nil || !granted {
		t.Fatalf("grant kept %v err %v", granted, err)
	}
	if days, ok, err := db.Retention(ctx, "server"); err != nil || !ok || days != 14 {
		t.Fatalf("retention %d ok %v err %v", days, ok, err)
	}
	if err := db.AddDomain(ctx, "second.example"); err != nil {
		t.Fatal(err)
	}
	if open, ok, err := db.Domain(ctx, "second.example"); err != nil || !ok || open {
		t.Fatalf("a domain in the new table: open %v ok %v err %v", open, ok, err)
	}
}
