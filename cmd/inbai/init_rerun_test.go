// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
)

// recoveryState is what the fake recovery API saw and how it answers.
type recoveryState struct {
	mu             sync.Mutex
	accountsExist  bool
	keySecret      string
	apiKeys        int
	operatorCreate map[string]any
	operatorUpdate map[string]any
	// defaultHostname is the mail host name init last set in Stalwart's settings.
	defaultHostname string
}

// operatorSecret is the password the fake recovery API was last asked to set
// on the operator, by create or by update.
func (s *recoveryState) operatorSecret() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, body := range []map[string]any{s.operatorUpdate, s.operatorCreate} {
		creds, _ := body["credentials"].(map[string]any)
		first, _ := creds["0"].(map[string]any)
		if secret, _ := first["secret"].(string); secret != "" {
			return secret
		}
	}
	return ""
}

func fakeRecovery(t *testing.T, st *recoveryState) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if user, _, ok := r.BasicAuth(); !ok || user != "admin" {
			t.Errorf("recovery basic auth user %q ok=%v", user, ok)
		}
		var req struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		var name string
		var args map[string]any
		_ = json.Unmarshal(req.MethodCalls[0][0], &name)
		_ = json.Unmarshal(req.MethodCalls[0][1], &args)
		st.mu.Lock()
		defer st.mu.Unlock()
		switch name {
		case "x:Domain/set":
			writeInit(w, name, "d", map[string]any{"created": map[string]any{"d1": map[string]any{"id": "dom"}}})
		case "x:SystemSettings/set":
			update, _ := args["update"].(map[string]any)
			singleton, _ := update["singleton"].(map[string]any)
			st.defaultHostname, _ = singleton["defaultHostname"].(string)
			writeInit(w, name, "s", map[string]any{"updated": map[string]any{}})
		case "x:MtaStageData/set":
			writeInit(w, name, "m", map[string]any{"updated": map[string]any{"singleton": nil}})
		case "x:Role/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{}})
		case "x:Role/set":
			writeInit(w, name, "r", map[string]any{"created": map[string]any{
				"inbox": map[string]any{"id": "inbox-role"},
				"svc":   map[string]any{"id": "service-role"},
				"op":    map[string]any{"id": "operator-role"},
			}})
		case "x:Account/set":
			if update, ok := args["update"].(map[string]any); ok {
				st.operatorUpdate, _ = update["op"].(map[string]any)
				writeInit(w, name, "u", map[string]any{"updated": map[string]any{"op": nil}})
				return
			}
			create := args["create"].(map[string]any)
			st.operatorCreate, _ = create["operator"].(map[string]any)
			if st.accountsExist {
				writeInit(w, name, "a", map[string]any{"notCreated": map[string]any{
					"operator": map[string]any{"type": "alreadyExists", "objectId": map[string]any{"id": "op"}},
					"svc":      map[string]any{"type": "alreadyExists", "objectId": map[string]any{"id": "svc-id"}},
				}})
				return
			}
			writeInit(w, name, "a", map[string]any{"created": map[string]any{
				"operator": map[string]any{"id": "op"},
				"svc":      map[string]any{"id": "svc-id"},
			}})
		case "x:ApiKey/set":
			st.apiKeys++
			if args["accountId"] != "svc-id" {
				t.Errorf("api key for %v", args["accountId"])
			}
			writeInit(w, name, "k", map[string]any{"created": map[string]any{"k1": map[string]any{"secret": st.keySecret}}})
		default:
			t.Errorf("unexpected method %s", name)
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeHTTPS is Stalwart in normal mode. A bearer token is the API key check.
// Basic auth is domain relay signing in as the operator.
func fakeHTTPS(t *testing.T, keyStatus func(key string) int, onBasic func(user, pass string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			return
		}
		if key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			status := keyStatus(key)
			if status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			writeInit(w, "Core/echo", "e", map[string]any{})
			return
		}
		user, pass, _ := r.BasicAuth()
		if onBasic != nil {
			onBasic(user, pass)
		}
		var req struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		responses := make([]any, 0, len(req.MethodCalls))
		for _, call := range req.MethodCalls {
			var name, id string
			_ = json.Unmarshal(call[0], &name)
			_ = json.Unmarshal(call[2], &id)
			var payload any = map[string]any{}
			switch name {
			case "x:MtaRoute/query":
				payload = map[string]any{"ids": []any{}}
			case "x:MtaRoute/get":
				payload = map[string]any{"list": []any{}}
			case "x:MtaRoute/set":
				payload = map[string]any{"created": map[string]any{"sm": map[string]any{"id": "route-1"}}}
			case "x:MtaOutboundStrategy/set":
				payload = map[string]any{"updated": map[string]any{"singleton": nil}}
			case "x:Action/ReloadSettings/set":
				payload = map[string]any{"created": map[string]any{"a": nil}}
			}
			responses = append(responses, []any{name, payload, id})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": responses})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeCompose records docker compose calls and answers "logs" with logs.
func fakeCompose(t *testing.T, logs string) *[]composeCall {
	t.Helper()
	var (
		mu    sync.Mutex
		calls []composeCall
	)
	origRun, origWait := runCompose, waitForURL
	t.Cleanup(func() { runCompose, waitForURL = origRun, origWait })
	runCompose = func(_ context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error) {
		if isCaddyLookup(args) {
			return nil, nil // no Caddy container; not a call these tests count
		}
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, composeCall{dir: dir, env: append([]string(nil), env...), args: append([]string(nil), args...), out: out})
		if len(args) > 2 && args[2] == "logs" {
			return []byte(logs), nil
		}
		return []byte("ok"), nil
	}
	return &calls
}

func dockerInitArgs(cfgPath string, recovery, https *httptest.Server, extra ...string) []string {
	return append([]string{
		"init",
		"--domain", "example.com",
		"--config", cfgPath,
		"--recovery-port", portOf(recovery.URL),
		"--https-port", portOf(https.URL),
	}, extra...)
}

func portOf(rawURL string) string {
	return rawURL[strings.LastIndex(rawURL, ":")+1:]
}

func writeStored(t *testing.T, path string, cfg storedConfig) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func noEnv(string) string { return "" }

func TestInitDockerStoresOperatorPasswordForDomainRelay(t *testing.T) {
	st := &recoveryState{keySecret: "shown-once"}
	recovery := fakeRecovery(t, st)
	var relayUser, relayPass string
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, func(user, pass string) {
		relayUser, relayPass = user, pass
	})
	calls := fakeCompose(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.json")

	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	stored, err := readStoredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if stored.OperatorPassword == "" || stored.OperatorPassword != st.operatorSecret() {
		t.Fatalf("stored operator password %q, Stalwart was given %q", stored.OperatorPassword, st.operatorSecret())
	}
	for _, call := range *calls {
		for _, kv := range call.env {
			if strings.Contains(kv, stored.OperatorPassword) {
				t.Fatalf("operator password is the recovery password: %s", kv)
			}
		}
	}
	if strings.Contains(stdout.String()+stderr.String(), stored.OperatorPassword) {
		t.Fatalf("init printed the operator password: %s %s", stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--json"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun exit %d stderr %s", code, stderr.String())
	}
	again, err := readStoredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if again.OperatorPassword != stored.OperatorPassword {
		t.Fatal("rerun changed the stored operator password")
	}
	if st.operatorUpdate["credentials"] != nil {
		t.Fatalf("rerun reset a password the config already had: %v", st.operatorUpdate)
	}
	if strings.Contains(stdout.String(), stored.OperatorPassword) || strings.Contains(stdout.String(), "operatorPassword") {
		t.Fatalf("json printed the operator password: %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	relayEnv := func(key string) string {
		if key == relayPasswordEnv {
			return "relay-secret"
		}
		return ""
	}
	if code := run([]string{"domain", "relay", "--host", "smtp.example.net", "--user", "mailer", "--config", cfgPath}, &stdout, &stderr, relayEnv); code != 0 {
		t.Fatalf("domain relay exit %d stderr %s", code, stderr.String())
	}
	if relayUser != "operator@example.com" || relayPass != stored.OperatorPassword {
		t.Fatalf("domain relay signed in as %q with the wrong password", relayUser)
	}
}

func TestInitDockerRerunSetsOperatorPasswordOnOlderInstall(t *testing.T) {
	st := &recoveryState{accountsExist: true}
	recovery := fakeRecovery(t, st)
	https := fakeHTTPS(t, func(key string) int {
		if key != "kept-key" {
			t.Errorf("checked key %q", key)
		}
		return http.StatusOK
	}, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	writeStored(t, cfgPath, storedConfig{File: config.File{
		Domain:        "example.com",
		APIKey:        "kept-key",
		StackDir:      filepath.Join(dir, "stack"),
		RetentionDays: 7,
	}})

	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	stored, err := readStoredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.operatorUpdate == nil || st.operatorUpdate["credentials"] == nil {
		t.Fatalf("existing operator did not get a password: %v", st.operatorUpdate)
	}
	if stored.OperatorPassword == "" || stored.OperatorPassword != st.operatorSecret() {
		t.Fatalf("stored %q, set %q", stored.OperatorPassword, st.operatorSecret())
	}
	if stored.APIKey != "kept-key" || st.apiKeys != 0 {
		t.Fatalf("api key %q, keys issued %d", stored.APIKey, st.apiKeys)
	}
	if stored.RetentionDays != 7 {
		t.Fatalf("retention %d", stored.RetentionDays)
	}
}

// An older inbai published Stalwart's HTTPS on port 443 of every interface and
// stored https://127.0.0.1 as the Stalwart URL. A rerun with --public moves
// Stalwart to loopback, adds Caddy, and keeps the database password, the API
// key, and the volumes.
func TestInitDockerRerunMovesAnOlderPublicInstallToCaddy(t *testing.T) {
	st := &recoveryState{accountsExist: true}
	recovery := fakeRecovery(t, st)
	https := fakeHTTPS(t, func(key string) int {
		if key != "kept-key" {
			t.Errorf("checked key %q", key)
		}
		return http.StatusOK
	}, nil)
	calls := fakeCompose(t, "")
	dir := t.TempDir()
	stack := filepath.Join(dir, "stack")
	if err := os.MkdirAll(stack, 0o700); err != nil {
		t.Fatal(err)
	}
	oldEnv := "COMPOSE_PROJECT_NAME=inbai\nPG_PASSWORD=old-pg\nPG_PORT=5433\nSMTP_BIND=25\nHTTPS_BIND=443\nRECOVERY_PORT=8080\nSTALWART_RECOVERY_MODE=0\n"
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte(oldEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	writeStored(t, cfgPath, storedConfig{File: config.File{
		Domain:        "example.com",
		Hostname:      "mail.example.com",
		StalwartURL:   "https://127.0.0.1",
		APIKey:        "kept-key",
		OperatorToken: "inb_" + strings.Repeat("a", 64),
		DatabaseURL:   "postgres://stalwart:old-pg@127.0.0.1:5433/inbai?sslmode=disable",
		StackDir:      stack,
		RetentionDays: 7,
	}, OperatorPassword: "op-secret"})

	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--public"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	env := filepath.Join(stack, ".env")
	for key, want := range map[string]string{
		"PG_PASSWORD":      "old-pg",
		"SMTP_BIND":        "25",
		"HTTPS_BIND":       "127.0.0.1:" + portOf(https.URL),
		"COMPOSE_PROFILES": "public",
	} {
		if got := readEnvValue(env, key); got != want {
			t.Errorf("%s=%q, want %q", key, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(stack, "Caddyfile")); err != nil {
		t.Fatalf("no Caddyfile: %v", err)
	}
	stored, err := readStoredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if stored.StalwartURL != "https://127.0.0.1:"+portOf(https.URL) {
		t.Errorf("stalwartUrl %q", stored.StalwartURL)
	}
	if stored.PublicURL != "https://api.example.com" {
		t.Errorf("publicUrl %q", stored.PublicURL)
	}
	if stored.APIKey != "kept-key" || st.apiKeys != 0 || stored.OperatorPassword != "op-secret" || stored.RetentionDays != 7 {
		t.Errorf("rerun changed kept values: %+v", stored)
	}
	if stored.DatabaseURL != "postgres://stalwart:old-pg@127.0.0.1:5433/inbai?sslmode=disable" {
		t.Errorf("databaseUrl %q", stored.DatabaseURL)
	}
	for _, call := range *calls {
		joined := strings.Join(call.args, " ")
		if strings.Contains(joined, "down") || strings.Contains(joined, " -v") || strings.Contains(joined, "volume") {
			t.Errorf("rerun ran %q", joined)
		}
	}
}

func TestInitDockerRerunKeepsAPublicURLItDidNotSet(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{accountsExist: true})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	writeStored(t, cfgPath, storedConfig{File: config.File{
		Domain:    "example.com",
		APIKey:    "key",
		StackDir:  filepath.Join(dir, "stack"),
		PublicURL: "https://own-proxy.example.com",
	}, OperatorPassword: "op-secret"})
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	cfg, _ := readConfig(cfgPath)
	if cfg.PublicURL != "https://own-proxy.example.com" {
		t.Fatalf("publicUrl %q", cfg.PublicURL)
	}
}

func TestInitDockerReplacesAPIKeyStalwartRejects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		wantKey string
		wantMsg string
	}{
		{"rejected", http.StatusUnauthorized, "fresh-key", "rejected the stored API key"},
		{"unchecked", http.StatusInternalServerError, "stale-key", "Could not check the stored API key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &recoveryState{keySecret: "fresh-key"}
			recovery := fakeRecovery(t, st)
			https := fakeHTTPS(t, func(key string) int {
				if key == "fresh-key" {
					return http.StatusOK
				}
				return tc.status
			}, nil)
			calls := fakeCompose(t, "")
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			writeStored(t, cfgPath, storedConfig{
				File: config.File{
					Domain:        "example.com",
					APIKey:        "stale-key",
					StackDir:      filepath.Join(dir, "stack"),
					RetentionDays: 30,
				},
				OperatorPassword: "op-secret",
			})

			var stdout, stderr bytes.Buffer
			if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			stored, err := readStoredConfig(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if stored.APIKey != tc.wantKey {
				t.Fatalf("api key %q, want %q", stored.APIKey, tc.wantKey)
			}
			if !strings.Contains(stderr.String(), tc.wantMsg) {
				t.Fatalf("stderr %s", stderr.String())
			}
			if stored.OperatorPassword != "op-secret" || st.operatorSecret() != "op-secret" {
				t.Fatalf("operator password %q, Stalwart got %q", stored.OperatorPassword, st.operatorSecret())
			}
			last := (*calls)[len(*calls)-1]
			if !containsEnv(last.env, "STALWART_RECOVERY_MODE=0") {
				t.Fatalf("init ended in recovery mode: %+v", *calls)
			}
			if tc.status == http.StatusUnauthorized {
				if st.apiKeys != 1 || len(*calls) != 6 || !containsEnv((*calls)[4].env, "STALWART_RECOVERY_MODE=1") {
					t.Fatalf("keys %d calls %+v", st.apiKeys, *calls)
				}
			} else if st.apiKeys != 0 {
				t.Fatalf("issued a key without a rejection")
			}
		})
	}
}

func TestInitKeepsRetentionOnRerun(t *testing.T) {
	for _, days := range []int{0, 7} {
		t.Run(fmt.Sprint(days), func(t *testing.T) {
			recovery := fakeRecovery(t, &recoveryState{accountsExist: true})
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			writeStored(t, cfgPath, storedConfig{File: config.File{Domain: "example.com", APIKey: "key", RetentionDays: days}})
			var stdout, stderr bytes.Buffer
			code := run([]string{"init", "--url", recovery.URL, "--domain", "example.com", "--config", cfgPath}, &stdout, &stderr, func(key string) string {
				if key == recoveryPasswordEnv {
					return "recovery-secret"
				}
				return ""
			})
			if code != 0 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			cfg, err := readConfig(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.RetentionDays != days {
				t.Fatalf("retention %d, want %d", cfg.RetentionDays, days)
			}
		})
	}
}

func TestInitCreatesConfigDirPrivate(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	cfgDir := filepath.Join(t.TempDir(), "new", "inbai")
	cfgPath := filepath.Join(cfgDir, "config.json")

	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not use Unix modes")
	}
	info, err := os.Stat(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("config dir mode %o", info.Mode().Perm())
	}
}

func TestInitLeavesAnExistingConfigDirMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not use Unix modes")
	}
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	cfgDir := filepath.Join(t.TempDir(), "mine")
	if err := os.Mkdir(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(filepath.Join(cfgDir, "config.json"), recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	info, err := os.Stat(cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("init changed the mode of a directory it did not create: %o", info.Mode().Perm())
	}
}

// timeoutRun runs init against a Stalwart that never answers. Compose answers
// each service's logs and the stalwart ps call with the text given.
func timeoutRun(t *testing.T, stalwartLog, postgresLog, psJSON string) (stderr string, calls *[]composeCall, composePath string) {
	t.Helper()
	calls = fakeCompose(t, "")
	base := runCompose
	runCompose = func(ctx context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error) {
		got, err := base(ctx, dir, env, out, args...)
		if len(args) > 2 && args[2] == "logs" {
			switch args[len(args)-1] {
			case "stalwart":
				return []byte(stalwartLog), err
			case "postgres":
				return []byte(postgresLog), err
			}
		}
		if len(args) > 2 && args[2] == "ps" {
			return []byte(psJSON), err
		}
		return got, err
	}
	origTimeout := readyTimeout
	t.Cleanup(func() { readyTimeout = origTimeout })
	readyTimeout = 50 * time.Millisecond
	waitForURL = func(ctx context.Context, _ string, _ bool) error {
		<-ctx.Done()
		return fmt.Errorf("%w (last error: connection refused)", ctx.Err())
	}
	dir := t.TempDir()
	var stdout, errBuf bytes.Buffer
	code := run([]string{"init", "--domain", "example.com", "--config", filepath.Join(dir, "config.json")}, &stdout, &errBuf, noEnv)
	if code != 1 {
		t.Fatalf("exit %d stderr %s", code, errBuf.String())
	}
	return errBuf.String(), calls, filepath.Join(dir, "stack", "compose.yaml")
}

func TestInitDockerTimeoutPermissionDenied(t *testing.T) {
	stderr, calls, _ := timeoutRun(t,
		"stalwart-1  | /entrypoint.sh: 4: cannot create /etc/stalwart/config.json: Permission denied\n",
		"postgres-1  | database system is ready to accept connections\n",
		`{"Service":"stalwart","State":"exited","ExitCode":2}`+"\n")
	for _, want := range []string{
		"Stalwart recovery API did not answer",
		"stalwart exited with code 2",
		"Permission denied",
		"not writable by the container user",
	} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	for _, bad := range []string{"down -v", "different PostgreSQL password"} {
		if strings.Contains(stderr, bad) {
			t.Fatalf("stderr has %q:\n%s", bad, stderr)
		}
	}
	if strings.Index(stderr, "Permission denied") > strings.Index(stderr, "database system is ready") {
		t.Fatalf("the Stalwart log must come first:\n%s", stderr)
	}
	logsAt, leaveAt := -1, -1
	for i, call := range *calls {
		if len(call.args) > 2 && call.args[2] == "logs" && logsAt < 0 {
			logsAt = i
		}
		if containsEnv(call.env, "STALWART_RECOVERY_MODE=0") {
			leaveAt = i
		}
	}
	if logsAt < 0 || leaveAt < logsAt {
		t.Fatalf("logs must be read before Stalwart is restarted: %+v", *calls)
	}
}

func TestInitDockerTimeoutPasswordHint(t *testing.T) {
	stderr, _, composePath := timeoutRun(t,
		"stalwart-1  | waiting for database\n",
		"postgres-1  | FATAL:  password authentication failed for user \"stalwart\"\n",
		`[{"Service":"stalwart","State":"restarting","ExitCode":1}]`)
	for _, want := range []string{
		"stalwart is restarting",
		"password authentication failed",
		"Compose project inbai",
		"different PostgreSQL password",
		"deletes that install's mail and accounts",
		fmt.Sprintf("docker compose -p inbai -f \"%s\" down -v", composePath),
	} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "not writable") {
		t.Fatalf("wrong hint:\n%s", stderr)
	}
}

func TestInitDockerTimeoutGenericHint(t *testing.T) {
	stderr, _, _ := timeoutRun(t, "stalwart-1  | starting\n", "postgres-1  | ready\n", "")
	if !strings.Contains(stderr, "Stalwart did not answer in time; see the logs above.") {
		t.Fatalf("stderr:\n%s", stderr)
	}
	for _, bad := range []string{"down -v", "not writable", "exited"} {
		if strings.Contains(stderr, bad) {
			t.Fatalf("stderr has %q:\n%s", bad, stderr)
		}
	}
	stderr, _, _ = timeoutRun(t, "stalwart-1  | bye\n", "postgres-1  | ready\n", `{"State":"exited","ExitCode":1}`)
	if !strings.Contains(stderr, "Stalwart exited; see its log above.") || strings.Contains(stderr, "down -v") {
		t.Fatalf("stderr:\n%s", stderr)
	}
}

func TestWriteConfigLeavesTheOldFileWhenTheWriteFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := writeStoredConfig(path, storedConfig{File: config.File{Domain: "old.example.com"}, OperatorPassword: "kept"}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	orig := syncConfigFile
	t.Cleanup(func() { syncConfigFile = orig })
	syncConfigFile = func(*os.File) error { return errors.New("disk full") }
	if err := writeConfig(path, config.File{Domain: "new.example.com"}); err == nil {
		t.Fatal("write succeeded")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("config changed:\n%s\n%s", before, after)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("left files behind: %v", entries)
	}

	syncConfigFile = orig
	if err := writeConfig(path, config.File{Domain: "new.example.com"}); err != nil {
		t.Fatal(err)
	}
	stored, err := readStoredConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Domain != "new.example.com" || stored.OperatorPassword != "kept" {
		t.Fatalf("stored %+v", stored)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %o", info.Mode().Perm())
		}
	}
}

// changeLines returns the lines init printed because a flag changes a stored value.
func changeLines(stderr string) []string {
	var got []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "init: ") && strings.Contains(line, " changes from ") {
			got = append(got, line)
		}
	}
	return got
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// assertNoSecrets fails when init printed a secret the config holds.
func assertNoSecrets(t *testing.T, cfgPath, printed string) {
	t.Helper()
	stored, err := readStoredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{
		"operator token":    stored.OperatorToken,
		"operator password": stored.OperatorPassword,
		"API key":           stored.APIKey,
		"database URL":      stored.DatabaseURL,
	} {
		if secret != "" && strings.Contains(printed, secret) {
			t.Fatalf("init printed the %s", name)
		}
	}
}

// A rerun without --hostname keeps the mail host name the first run stored.
// --hostname still changes it, and init prints one line that says so.
func TestInitRerunKeepsTheStoredMailHostName(t *testing.T) {
	st := &recoveryState{keySecret: "shown-once"}
	recovery := fakeRecovery(t, st)
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--hostname", "mx.example.com"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if st.defaultHostname != "mx.example.com" {
		t.Fatalf("first run set defaultHostname %q", st.defaultHostname)
	}
	before := readFile(t, cfgPath)

	stdout.Reset()
	stderr.Reset()
	st.defaultHostname = ""
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun exit %d stderr %s", code, stderr.String())
	}
	if st.defaultHostname != "mx.example.com" {
		t.Fatalf("rerun without --hostname set defaultHostname %q", st.defaultHostname)
	}
	if after := readFile(t, cfgPath); after != before {
		t.Fatal("rerun changed config.json")
	}
	if lines := changeLines(stderr.String()); len(lines) != 0 {
		t.Fatalf("rerun printed %q", lines)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--hostname", "mail.example.com"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun with --hostname exit %d stderr %s", code, stderr.String())
	}
	want := []string{"init: mail host name changes from mx.example.com to mail.example.com"}
	if got := changeLines(stderr.String()); !slices.Equal(got, want) {
		t.Fatalf("change lines %q, want %q", got, want)
	}
	if st.defaultHostname != "mail.example.com" {
		t.Fatalf("defaultHostname %q", st.defaultHostname)
	}
	if cfg, _ := readConfig(cfgPath); cfg.Hostname != "mail.example.com" {
		t.Fatalf("hostname %q", cfg.Hostname)
	}
	assertNoSecrets(t, cfgPath, stdout.String()+stderr.String())
}

func TestInitExternalRerunKeepsTheStoredMailHostName(t *testing.T) {
	st := &recoveryState{accountsExist: true}
	recovery := fakeRecovery(t, st)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	writeStored(t, cfgPath, storedConfig{File: config.File{Domain: "example.com", Hostname: "mx.example.com", APIKey: "key", RetentionDays: 30}})
	var stdout, stderr bytes.Buffer
	code := run([]string{"init", "--url", recovery.URL, "--domain", "example.com", "--config", cfgPath}, &stdout, &stderr, func(key string) string {
		if key == recoveryPasswordEnv {
			return "recovery-secret"
		}
		return ""
	})
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if st.defaultHostname != "mx.example.com" {
		t.Fatalf("defaultHostname %q", st.defaultHostname)
	}
	if cfg, _ := readConfig(cfgPath); cfg.Hostname != "mx.example.com" {
		t.Fatalf("hostname %q", cfg.Hostname)
	}
}

// A --public rerun without --api-host keeps the API host the first run set up,
// and its preflight checks the stored mail host name. --api-host still changes
// the API host, and init prints one line that says so.
func TestInitPublicRerunKeepsTheStoredHosts(t *testing.T) {
	pf := newPreflightFakes(t)
	st := &recoveryState{keySecret: "shown-once"}
	recovery := fakeRecovery(t, st)
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	caddyPath := filepath.Join(dir, "stack", "Caddyfile")
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--public", "--hostname", "mx.example.com", "--api-host", "mcp.example.com"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	before := readFile(t, cfgPath)
	caddyBefore := readFile(t, caddyPath)

	stdout.Reset()
	stderr.Reset()
	pf.hostSeen = ""
	st.defaultHostname = ""
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--public"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun exit %d stderr %s", code, stderr.String())
	}
	if pf.hostSeen != "mx.example.com" {
		t.Errorf("preflight checked %q", pf.hostSeen)
	}
	if st.defaultHostname != "mx.example.com" {
		t.Errorf("defaultHostname %q", st.defaultHostname)
	}
	if got := readFile(t, caddyPath); got != caddyBefore || !strings.Contains(got, "\nmcp.example.com {\n") {
		t.Errorf("Caddyfile:\n%s", got)
	}
	if after := readFile(t, cfgPath); after != before {
		t.Error("rerun changed config.json")
	}
	if cfg, _ := readConfig(cfgPath); cfg.PublicURL != "https://mcp.example.com" {
		t.Errorf("publicUrl %q", cfg.PublicURL)
	}
	if lines := changeLines(stderr.String()); len(lines) != 0 {
		t.Errorf("rerun printed %q", lines)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--public", "--api-host", "api.example.com"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun with --api-host exit %d stderr %s", code, stderr.String())
	}
	want := []string{"init: API host name changes from mcp.example.com to api.example.com"}
	if got := changeLines(stderr.String()); !slices.Equal(got, want) {
		t.Fatalf("change lines %q, want %q", got, want)
	}
	if got := readFile(t, caddyPath); !strings.Contains(got, "\napi.example.com {\n") {
		t.Errorf("Caddyfile:\n%s", got)
	}
	if cfg, _ := readConfig(cfgPath); cfg.PublicURL != "https://api.example.com" || cfg.Hostname != "mx.example.com" {
		t.Errorf("publicUrl %q hostname %q", cfg.PublicURL, cfg.Hostname)
	}
	assertNoSecrets(t, cfgPath, stdout.String()+stderr.String())
}

func TestStoredAPIHost(t *testing.T) {
	stack := t.TempDir()
	if err := os.WriteFile(filepath.Join(stack, "Caddyfile"), []byte(caddyfile("mcp.example.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	for publicURL, want := range map[string]string{
		"https://mcp.example.com":       "mcp.example.com",
		"https://MCP.example.com/":      "mcp.example.com",
		"https://own-proxy.example.com": "", // set by hand: the default applies
		"":                              "",
	} {
		if got := storedAPIHost(config.File{PublicURL: publicURL}, stack); got != want {
			t.Errorf("storedAPIHost(%q) = %q, want %q", publicURL, got, want)
		}
	}
	if got := storedAPIHost(config.File{PublicURL: "https://mcp.example.com"}, t.TempDir()); got != "" {
		t.Errorf("no Caddyfile: %q", got)
	}
}

func stackPorts(t *testing.T, stack string) map[string]string {
	t.Helper()
	env := filepath.Join(stack, ".env")
	got := map[string]string{}
	for _, key := range []string{"PG_PORT", "HTTPS_BIND", "RECOVERY_PORT", "SMTP_BIND"} {
		got[key] = readEnvValue(env, key)
	}
	return got
}

// A rerun without port flags keeps the ports in the stack's .env, the Stalwart
// URL, and the database URL. A port flag still changes its port, and init
// prints one line that says so.
func TestInitRerunKeepsTheStackPorts(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	stack := filepath.Join(dir, "stack")
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--pg-port", "5544", "--smtp-port", "2626"), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	want := map[string]string{
		"PG_PORT":       "5544",
		"HTTPS_BIND":    "127.0.0.1:" + portOf(https.URL),
		"RECOVERY_PORT": portOf(recovery.URL),
		"SMTP_BIND":     "127.0.0.1:2626",
	}
	if got := stackPorts(t, stack); !maps.Equal(got, want) {
		t.Fatalf("first run .env %v, want %v", got, want)
	}
	first, err := readConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first.DatabaseURL, "@127.0.0.1:5544/") {
		t.Fatal("first run database URL lacks port 5544")
	}

	// No port flag at all: the recovery and HTTPS ports must come from the
	// .env, or init cannot reach the fake Stalwart.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"init", "--domain", "example.com", "--config", cfgPath}, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun exit %d stderr %s", code, stderr.String())
	}
	if got := stackPorts(t, stack); !maps.Equal(got, want) {
		t.Fatalf("rerun .env %v, want %v", got, want)
	}
	again, err := readConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if again.DatabaseURL != first.DatabaseURL || again.StalwartURL != first.StalwartURL {
		t.Fatalf("rerun changed the database URL or the Stalwart URL %q to %q", first.StalwartURL, again.StalwartURL)
	}
	if lines := changeLines(stderr.String()); len(lines) != 0 {
		t.Fatalf("rerun printed %q", lines)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"init", "--domain", "example.com", "--config", cfgPath, "--pg-port", "5545", "--smtp-port", "2626"}, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("rerun with --pg-port exit %d stderr %s", code, stderr.String())
	}
	wantLines := []string{"init: PostgreSQL port changes from 5544 to 5545"}
	if got := changeLines(stderr.String()); !slices.Equal(got, wantLines) {
		t.Fatalf("change lines %q, want %q", got, wantLines)
	}
	want["PG_PORT"] = "5545"
	if got := stackPorts(t, stack); !maps.Equal(got, want) {
		t.Fatalf(".env %v, want %v", got, want)
	}
	if cfg, _ := readConfig(cfgPath); !strings.Contains(cfg.DatabaseURL, "@127.0.0.1:5545/") {
		t.Fatal("database URL lacks the new port 5545")
	}
	assertNoSecrets(t, cfgPath, stdout.String()+stderr.String())
}

// A first run has no config, so it uses the default ports even when a stack
// directory from somewhere else already holds a .env.
func TestInitFirstRunUsesTheDefaultPorts(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	stack := filepath.Join(dir, "stack")
	if err := os.MkdirAll(stack, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte("PG_PORT=6000\nSMTP_BIND=127.0.0.1:2626\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	got := stackPorts(t, stack)
	if got["PG_PORT"] != "5433" || got["SMTP_BIND"] != "127.0.0.1:2525" {
		t.Fatalf(".env %v", got)
	}
	if lines := changeLines(stderr.String()); len(lines) != 0 {
		t.Fatalf("first run printed %q", lines)
	}
	if cfg, _ := readConfig(cfgPath); cfg.Hostname != "mail.example.com" {
		t.Fatalf("hostname %q", cfg.Hostname)
	}
}

// SMTP keeps its stored port only while the mode stays the same: --public
// moves 2525 to 25, and --local moves it back.
func TestInitRerunMovesSMTPWithTheMode(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	env := filepath.Join(dir, "stack", ".env")
	for _, step := range []struct {
		extra []string
		want  string
	}{
		{nil, "127.0.0.1:2525"},
		{[]string{"--public"}, "25"},
		{[]string{"--public"}, "25"},
		{[]string{"--local"}, "127.0.0.1:2525"},
		{nil, "127.0.0.1:2525"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(dockerInitArgs(cfgPath, recovery, https, step.extra...), &stdout, &stderr, noEnv); code != 0 {
			t.Fatalf("%v: exit %d stderr %s", step.extra, code, stderr.String())
		}
		if got := readEnvValue(env, "SMTP_BIND"); got != step.want {
			t.Fatalf("%v: SMTP_BIND=%q, want %q", step.extra, got, step.want)
		}
		if lines := changeLines(stderr.String()); len(lines) != 0 {
			t.Fatalf("%v: printed %q", step.extra, lines)
		}
	}
}

// keepStackPorts leaves a port at 0, the default, when the stored one does not
// fit this run: an HTTPS port an older install published on every interface,
// an SMTP port from the other mode, or 80 or 443 with --public.
func TestKeepStackPortsSkipsPortsThatDoNotFit(t *testing.T) {
	stack := t.TempDir()
	env := "PG_PORT=443\nHTTPS_BIND=443\nSMTP_BIND=25\nRECOVERY_PORT=8081\n"
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		public bool
		want   [4]int
	}{
		{true, [4]int{0, 0, 25, 8081}},
		{false, [4]int{443, 0, 0, 8081}},
	} {
		var pg, https, smtp, recovery int
		var out bytes.Buffer
		keepStackPorts(&out, stack, tc.public, map[string]bool{}, &pg, &https, &smtp, &recovery)
		if got := [4]int{pg, https, smtp, recovery}; got != tc.want || out.Len() != 0 {
			t.Errorf("public %v: ports %v, want %v; printed %q", tc.public, got, tc.want, out.String())
		}
	}
}
