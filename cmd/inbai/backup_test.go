// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The addresses below are made up. Port 1 on loopback refuses the connection,
// so no test needs a database.
const (
	storedDSN   = "postgres://stalwart:stored-pw-example@127.0.0.1:1/inbai?sslmode=disable&connect_timeout=5"
	envDSN      = "postgres://stalwart:env-pw-example@db.example.com:5432/inbai?sslmode=disable"
	badPortDSN  = "postgres://stalwart:bad-pw-example@db.example.com:notaport/inbai"
	storedPWord = "stored-pw-example"
)

func writeSnapshotConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func envOf(vals map[string]string) func(string) string {
	return func(key string) string { return vals[key] }
}

func TestSnapshotDatabaseURLFromConfig(t *testing.T) {
	path := writeSnapshotConfig(t, `{"databaseUrl":"`+storedDSN+`"}`)
	var stderr bytes.Buffer
	dsn, code := snapshotDatabaseURL(path, &stderr, envOf(map[string]string{"INBAI_DATABASE_URL": ""}))
	if code != 0 || dsn != storedDSN {
		t.Fatalf("code %d dsn %q stderr %s", code, dsn, stderr.String())
	}
}

func TestSnapshotDatabaseURLEnvWins(t *testing.T) {
	path := writeSnapshotConfig(t, `{"databaseUrl":"`+storedDSN+`"}`)
	var stderr bytes.Buffer
	dsn, code := snapshotDatabaseURL(path, &stderr, envOf(map[string]string{"INBAI_DATABASE_URL": envDSN}))
	if code != 0 || dsn != envDSN {
		t.Fatalf("code %d dsn %q stderr %s", code, dsn, stderr.String())
	}
	// The variable wins even when the config file cannot be read.
	dsn, code = snapshotDatabaseURL(writeSnapshotConfig(t, "{not json"), &stderr, envOf(map[string]string{"INBAI_DATABASE_URL": envDSN}))
	if code != 0 || dsn != envDSN {
		t.Fatalf("broken config: code %d dsn %q", code, dsn)
	}
}

func TestSnapshotNeedsDatabaseURL(t *testing.T) {
	for _, body := range []string{"", `{"domain":"example.com"}`} {
		path := filepath.Join(t.TempDir(), "config.json")
		if body != "" {
			path = writeSnapshotConfig(t, body)
		}
		for _, name := range []string{"backup", "restore"} {
			var stdout, stderr bytes.Buffer
			code := run([]string{name, "--file", filepath.Join(t.TempDir(), "inbai.json"), "--config", path}, &stdout, &stderr, func(string) string { return "" })
			if code != 2 {
				t.Fatalf("%s: code %d %s", name, code, stderr.String())
			}
			msg := stderr.String()
			if !strings.Contains(msg, "INBAI_DATABASE_URL") || !strings.Contains(msg, "databaseUrl") || !strings.Contains(msg, path) {
				t.Fatalf("%s: message %q", name, msg)
			}
		}
	}
}

func TestSnapshotNeverPrintsDatabaseURL(t *testing.T) {
	cases := []struct {
		name   string
		config string
		env    string
		secret []string
	}{
		{"stored address, connection refused", `{"databaseUrl":"` + storedDSN + `"}`, "", []string{storedDSN, storedPWord, "127.0.0.1"}},
		{"variable, invalid address", `{}`, badPortDSN, []string{badPortDSN, "bad-pw-example", "db.example.com"}},
		{"stored address, invalid", `{"databaseUrl":"` + badPortDSN + `"}`, "", []string{badPortDSN, "bad-pw-example", "db.example.com"}},
		{"config not JSON", `{"databaseUrl":"` + storedDSN + `" x}`, "", []string{storedDSN, storedPWord, "127.0.0.1", "'x'"}},
	}
	for _, tc := range cases {
		for _, cmd := range []string{"backup", "restore"} {
			file := filepath.Join(t.TempDir(), "inbai.json")
			if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			path := writeSnapshotConfig(t, tc.config)
			var stdout, stderr bytes.Buffer
			code := run([]string{cmd, "--file", file, "--config", path}, &stdout, &stderr, envOf(map[string]string{"INBAI_DATABASE_URL": tc.env}))
			if code != 1 {
				t.Fatalf("%s %s: code %d %s", tc.name, cmd, code, stderr.String())
			}
			out := stdout.String() + stderr.String()
			for _, s := range tc.secret {
				if strings.Contains(out, s) {
					t.Fatalf("%s %s: output has %q: %s", tc.name, cmd, s, out)
				}
			}
		}
	}
}

func TestSnapshotReportPrintsJSON(t *testing.T) {
	var stdout bytes.Buffer
	reportSnapshot(&stdout, true, "backup", "inbai.json", 2, 1)
	if !strings.Contains(stdout.String(), `"events":2`) || strings.Contains(stdout.String(), "message bodies") {
		t.Fatalf("json %s", stdout.String())
	}
	stdout.Reset()
	reportSnapshot(&stdout, false, "restore", "inbai.json", 2, 1)
	if !strings.Contains(stdout.String(), "restored 2 events and 1 suppressed recipients") {
		t.Fatalf("text %s", stdout.String())
	}
	var stderr bytes.Buffer
	if code := run([]string{"backup", "--json"}, &stdout, &stderr, func(string) string { return "" }); code != 2 {
		t.Fatalf("code %d %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--json") {
		t.Fatalf("usage %s", stderr.String())
	}
}
