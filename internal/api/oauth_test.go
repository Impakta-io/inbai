// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// oauthTables are the tables sign-in reads and writes, emptied before each test.
const oauthTables = `registered_agent, connect_code, agent_key, agent_credential, agent_suspension, access_grant, audit_event, idempotency, inbox_cursor, quota_counter, oauth_client, oauth_connection, oauth_code, oauth_refresh, reconnect_code`

// openSignInDB opens the test database under the lock the other database tests take and
// empties the tables sign-in reads. It returns the store and a connection for checks.
func openSignInDB(t *testing.T) (*store.Postgres, *pgx.Conn) {
	t.Helper()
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
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := conn.Exec(ctx, `TRUNCATE `+oauthTables); err != nil {
		t.Fatal(err)
	}
	return db, conn
}

// signInServer is inbaid in Stalwart mode with a database and sign-in, as cmd/inbaid wires
// it. Its public URL is its own loopback http address. fetch gets metadata documents.
func signInServer(t *testing.T, db *store.Postgres, logs io.Writer, fetch *http.Client) *httptest.Server {
	t.Helper()
	return signInServerWith(t, db, db, logs, fetch)
}

// signInServerWith is signInServer with registered clients read from clients.
func signInServerWith(t *testing.T, db *store.Postgres, clients auth.ClientStore, logs io.Writer, fetch *http.Client) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	issuer := "http://" + srv.Listener.Addr().String()
	svc := service.New(&boxMail{fakeMail: fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "secret", Preview: "body"}}}})
	svc.SetRegistration(true)
	dir := auth.NewDirectory([]byte("0123456789abcdef0123456789abcdef"), issuer)
	svc.SetDB(db)
	dir.SetDB(db)
	srv.Config.Handler = (&Server{
		Service:   svc,
		Directory: dir,
		Clients:   auth.NewClients(clients, fetch, nil),
		Token:     "operator-token",
		Issuer:    issuer,
		Domain:    "example.com",
		Log:       logs,
	}).Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func postJSON(t *testing.T, url, body string) *http.Response {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRegisterAPublicClient(t *testing.T) {
	db, _ := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	res := postJSON(t, srv.URL+"/oauth/register", `{"redirect_uris":["https://claude.ai/api/mcp/auth_callback"],"client_name":"Claude",
		"token_endpoint_auth_method":"client_secret_basic","grant_types":["client_credentials"],"response_types":["token"],"scope":"x","jwks":{}}`)
	if res.StatusCode != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("register %d %s", res.StatusCode, readBody(t, res))
	}
	var got struct {
		ClientID     string   `json:"client_id"`
		IssuedAt     int64    `json:"client_id_issued_at"`
		Secret       *string  `json:"client_secret"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
		GrantTypes   []string `json:"grant_types"`
		Response     []string `json:"response_types"`
		Name         string   `json:"client_name"`
	}
	mustJSON(t, res, &got)
	if got.ClientID == "" || got.IssuedAt == 0 || got.Secret != nil || got.AuthMethod != "none" || got.Name != "Claude" ||
		strings.Join(got.GrantTypes, " ") != "authorization_code refresh_token" || strings.Join(got.Response, " ") != "code" ||
		len(got.RedirectURIs) != 1 {
		t.Fatalf("registered %+v", got)
	}
	if _, ok, err := db.OAuthClientByID(context.Background(), got.ClientID); err != nil || !ok {
		t.Fatalf("stored %v err %v", ok, err)
	}
	for body, want := range map[string]string{
		`{"redirect_uris":["http://example.com/cb"]}`:  "invalid_redirect_uri",
		`{"redirect_uris":["https://x.example/cb#f"]}`: "invalid_redirect_uri",
		`{"redirect_uris":[]}`:                         "invalid_redirect_uri",
		`{}`:                                           "invalid_redirect_uri",
		`not json`:                                     "invalid_client_metadata",
	} {
		res := postJSON(t, srv.URL+"/oauth/register", body)
		if text := readBody(t, res); res.StatusCode != http.StatusBadRequest || !strings.Contains(text, `"error":"`+want+`"`) {
			t.Errorf("%s: %d %s", body, res.StatusCode, text)
		}
	}
	res = postJSON(t, srv.URL+"/oauth/register", `{"redirect_uris":["https://claude.ai/cb"],"client_name":"`+strings.Repeat("x", 17<<10)+`"}`)
	expectStatus(t, res, http.StatusRequestEntityTooLarge, "large body")
}

func TestMetadataNamesRegistrationOnlyWithSignIn(t *testing.T) {
	db, _ := openSignInDB(t)
	srv := signInServer(t, db, nil, nil)
	var meta map[string]any
	res, err := http.Get(srv.URL + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	mustJSON(t, res, &meta)
	if meta["registration_endpoint"] != srv.URL+"/oauth/register" || meta["client_id_metadata_document_supported"] != true || meta["issuer"] != srv.URL {
		t.Fatalf("metadata %v", meta)
	}

	// Without a client directory, or with a public URL a browser cannot be sent to, there is
	// no registration.
	for _, issuer := range []string{"https://inbai.example.com", "http://0.0.0.0:8787"} {
		server := &Server{Service: service.New(&fakeMail{}), Issuer: issuer}
		if issuer != "https://inbai.example.com" {
			server.Clients = auth.NewClients(db, nil, nil)
		}
		plain := httptest.NewServer(server.Handler())
		res, err := http.Get(plain.URL + "/.well-known/oauth-authorization-server")
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, res)
		if strings.Contains(body, "registration_endpoint") || strings.Contains(body, "client_id_metadata_document") {
			t.Fatalf("%s: metadata %s", issuer, body)
		}
		res = postJSON(t, plain.URL+"/oauth/register", `{"redirect_uris":["https://claude.ai/cb"]}`)
		if text := readBody(t, res); res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(text, "temporarily_unavailable") {
			t.Fatalf("%s: register %d %s", issuer, res.StatusCode, text)
		}
		plain.Close()
	}
}
