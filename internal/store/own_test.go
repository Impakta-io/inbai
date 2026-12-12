// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestOwnershipGrantsInPostgres(t *testing.T) {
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
	defer db.Close()
	if err := reset(ctx, db); err != nil {
		t.Fatal(err)
	}
	perms := []string{"owner", "read", "manage"}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if reserved, _, err := db.ReserveIdempotency(ctx, "created", "ada\nbox\nk", "h", at, at.Add(-time.Hour)); err != nil || !reserved {
		t.Fatalf("reserve %v %v", reserved, err)
	}
	if err := db.NoteIdempotency(ctx, "created", "ada\nbox\nk", at, "inbox-a"); err != nil {
		t.Fatal(err)
	}
	// A key in progress with a payload is not taken over.
	later := at.Add(time.Hour)
	reserved, found, err := db.ReserveIdempotency(ctx, "created", "ada\nbox\nk", "h", later, later.Add(-time.Minute))
	if err != nil || reserved || found.State != IdempotencyInProgress || found.Payload != "inbox-a" {
		t.Fatalf("takeover reserved %v found %+v err %v", reserved, found, err)
	}
	own := Ownership{Agent: "ada", Inbox: "inbox-a", Owner: "owner", Perms: perms, Limit: 1, Kind: "created", Key: "ada\nbox\nk"}
	if wrote, err := db.CreateOwned(ctx, own); err != nil || !wrote {
		t.Fatalf("create owned wrote %v err %v", wrote, err)
	}
	if _, found, _ := db.ReserveIdempotency(ctx, "created", "ada\nbox\nk", "h", later, later); found.State != IdempotencyDone {
		t.Fatalf("key after the grants %+v", found)
	}
	// A repeat for an inbox it owns writes nothing, so a revoked grant stays revoked.
	if err := db.DeleteGrant(ctx, "ada", "inbox-a", "read"); err != nil {
		t.Fatal(err)
	}
	if wrote, err := db.CreateOwned(ctx, own); err != nil || wrote {
		t.Fatalf("repeat wrote %v err %v", wrote, err)
	}
	if ok, _ := db.HasGrant(ctx, "ada", "inbox-a", "read"); ok {
		t.Fatal("a repeat restored a revoked grant")
	}
	// The limit counts owner grants.
	own.Inbox, own.Key = "inbox-b", ""
	if _, err := db.CreateOwned(ctx, own); !errors.Is(err, ErrLimit) {
		t.Fatalf("over the limit err %v", err)
	}
	if n, err := db.CountGrants(ctx, "ada", "owner"); err != nil || n != 1 {
		t.Fatalf("owned %d err %v", n, err)
	}

	// A share is written only while the sharing agent holds owner on that inbox.
	if err := db.ShareGrant(ctx, "bob", "owner", "carol", "inbox-a", "read"); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("share by a non-owner err %v", err)
	}
	if ok, _ := db.HasGrant(ctx, "carol", "inbox-a", "read"); ok {
		t.Fatal("a refused share was written")
	}
	// The owner shares only a permission it holds itself: ada's read was revoked above.
	if err := db.ShareGrant(ctx, "ada", "owner", "bob", "inbox-a", "read"); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("share of a permission the owner lacks err %v", err)
	}
	if ok, _ := db.HasGrant(ctx, "bob", "inbox-a", "read"); ok {
		t.Fatal("a share of a permission the owner lacks was written")
	}
	if err := db.SaveGrant(ctx, "ada", "inbox-a", "read"); err != nil {
		t.Fatal(err)
	}
	if err := db.ShareGrant(ctx, "ada", "owner", "bob", "inbox-a", "read"); err != nil {
		t.Fatal(err)
	}
	// An empty owner, the operator, shares anything.
	if err := db.ShareGrant(ctx, "", "owner", "carol", "inbox-a", "send"); err != nil {
		t.Fatal(err)
	}

	if err := db.Remember(ctx, "inbox-a", "Box@Example.com"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveGrant(ctx, "bob", "*", "inbox:create"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveGrant(ctx, "bob", "inbox-0", "delete"); err != nil {
		t.Fatal(err)
	}
	got, err := db.GrantedInboxes(ctx, "bob", "", 10)
	want := []GrantedInbox{
		{Inbox: "inbox-0", Permissions: []string{"delete"}},
		{Inbox: "inbox-a", Address: "box@example.com", Permissions: []string{"read"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("bob's inboxes %+v err %v", got, err)
	}
	if got, err := db.GrantedInboxes(ctx, "bob", "inbox-0", 10); err != nil || len(got) != 1 || got[0].Inbox != "inbox-a" {
		t.Fatalf("after inbox-0 %+v err %v", got, err)
	}

	// Deleting the inbox removes every grant on it.
	if err := db.ForgetInbox(ctx, InboxKeys{Inbox: "inbox-a", RetentionScope: "inbox:inbox-a", CreateKind: "created"}); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"ada", "bob", "carol"} {
		if got, err := db.GrantedInboxes(ctx, agent, "", 10); err != nil || (agent != "bob" && len(got) != 0) || (agent == "bob" && len(got) != 1) {
			t.Fatalf("%s after delete %+v err %v", agent, got, err)
		}
	}
	if err := db.ShareGrant(ctx, "ada", "owner", "bob", "inbox-a", "read"); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("share after delete err %v", err)
	}
}
