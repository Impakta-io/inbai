// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

func TestPostgresOAuthClientsStayUnderTheLimit(t *testing.T) {
	db := openKeyDB(t)
	ctx := context.Background()
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	save := func(id string, at time.Time) error {
		return db.SaveOAuthClient(ctx, OAuthClient{ID: id, RedirectURIs: []string{"https://claude.ai/cb"}, Name: "n", Created: at}, 3, start.Add(time.Hour))
	}
	for i := range 3 {
		if err := save("c"+strconv.Itoa(i), start.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := db.OAuthClientByID(ctx, "c1")
	if err != nil || !ok || got.Name != "n" || len(got.RedirectURIs) != 1 || !got.Created.Equal(start.Add(time.Minute)) || !got.LastUsed.IsZero() {
		t.Fatalf("client %+v ok %v err %v", got, ok, err)
	}
	if _, ok, err := db.OAuthClientByID(ctx, "missing"); err != nil || ok {
		t.Fatalf("missing ok %v err %v", ok, err)
	}
	// At the limit, the clients no sign-in used that are older than stale make room.
	if _, err := db.pool.Exec(ctx, `UPDATE oauth_client SET last_used_at = now() WHERE client_id = 'c0'`); err != nil {
		t.Fatal(err)
	}
	if err := save("c3", start.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"c0": true, "c1": false, "c2": false, "c3": true} {
		if _, ok, err := db.OAuthClientByID(ctx, id); err != nil || ok != want {
			t.Errorf("%s kept %v err %v", id, ok, err)
		}
	}
	// With nothing to remove, a full table refuses.
	if err := db.SaveOAuthClient(ctx, OAuthClient{ID: "c4", RedirectURIs: []string{"https://claude.ai/cb"}, Created: start}, 2, start); !errors.Is(err, ErrClientLimit) {
		t.Fatalf("full: %v", err)
	}
}
