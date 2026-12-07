// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestPostgresRotateRefreshCountsTheLastMinute(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	code := signedIn(t, db, "agent-a", "conn-a", at)
	signedIn(t, db, "agent-b", "conn-b", at)
	if _, _, _, err := db.RedeemCode(ctx, code, refreshAt("r0", at), always(GrantIssue)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		next := refreshAt("r"+strconv.Itoa(i), at.Add(time.Duration(i)*10*time.Second))
		state, _, found, err := db.RotateRefresh(ctx, keyHash("r"+strconv.Itoa(i-1)), next, rotateAlways(GrantIssue))
		if err != nil || !found || state.Recent != i {
			t.Fatalf("rotation %d: recent %d found %v err %v", i, state.Recent, found, err)
		}
	}
	// A minute after the code exchange, that token and the first rotation have left the window.
	state, _, _, err := db.RotateRefresh(ctx, keyHash("r4"), refreshAt("r5", at.Add(70*time.Second)), rotateAlways(GrantRefuse))
	if err != nil || state.Recent != 3 {
		t.Fatalf("a minute later: recent %d err %v", state.Recent, err)
	}
}

// TestPostgresRevocationAndRotationDoNotDeadlock runs an operator revocation, a rotation, a
// reuse that revokes, and a code redemption on one connection at once, many times. Each takes
// the connection before any refresh token, so none waits in a cycle.
func TestPostgresRevocationAndRotationDoNotDeadlock(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for round := range 60 {
		connection := "conn-" + strconv.Itoa(round)
		code := signedIn(t, db, "agent-"+strconv.Itoa(round), connection, at)
		first, second := "a"+connection, "b"+connection
		if _, _, _, err := db.RedeemCode(ctx, code, refreshAt(first, at), always(GrantIssue)); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := db.RotateRefresh(ctx, keyHash(first), refreshAt(second, at), rotateAlways(GrantIssue)); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		run := func(f func() error) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := f(); err != nil {
					errs <- err
				}
			}()
		}
		for i := range 2 {
			run(func() error {
				_, _, err := db.RevokeConnection(ctx, connection, at.Add(time.Minute))
				return err
			})
			run(func() error {
				_, _, _, err := db.RotateRefresh(ctx, keyHash(second), refreshAt("c"+strconv.Itoa(i)+connection, at), rotateAlways(GrantIssue))
				return err
			})
			run(func() error {
				_, _, _, err := db.RotateRefresh(ctx, keyHash(first), refreshAt("d"+strconv.Itoa(i)+connection, at), rotateAlways(GrantRevoke))
				return err
			})
			run(func() error {
				_, _, _, err := db.RedeemCode(ctx, code, refreshAt("e"+strconv.Itoa(i)+connection, at), always(GrantRevoke))
				return err
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("round %d: %v", round, err)
		}
		conn, _, err := db.ConnectionByID(ctx, connection)
		if err != nil || conn.Revoked.IsZero() {
			t.Fatalf("round %d: %+v err %v", round, conn, err)
		}
	}
}
