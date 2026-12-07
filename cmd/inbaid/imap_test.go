// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIMAPRetentionIsOffUnlessTheOperatorOptsIn(t *testing.T) {
	cases := []struct {
		name    string
		env     string
		stored  string
		days    int
		deleted int
	}{
		{name: "default keeps mail", days: 0, deleted: 0},
		{name: "env opts in", env: "30", days: 30, deleted: 1},
		{name: "stored period opts in", stored: `{"days":14}`, days: 14, deleted: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stores atomic.Int32
			imapAddr := fakeIMAP(t, &stores)
			base := startIMAPServe(t, imapAddr, tc.env)
			if tc.stored != "" {
				call(t, http.MethodPut, base+"/v1/retention", tc.stored, nil)
			}
			var run struct {
				Deleted int `json:"deleted"`
			}
			call(t, http.MethodPost, base+"/v1/retention/run", "", &run)
			if run.Deleted != tc.deleted {
				t.Fatalf("deleted %d, want %d", run.Deleted, tc.deleted)
			}
			if tc.deleted == 0 && stores.Load() != 0 {
				t.Fatalf("flagged %d messages deleted", stores.Load())
			}
			var got struct {
				Days int `json:"days"`
			}
			call(t, http.MethodGet, base+"/v1/retention", "", &got)
			if got.Days != tc.days {
				t.Fatalf("reported %d days, want %d", got.Days, tc.days)
			}
		})
	}
}

func TestIMAPRetentionRejectsABadValue(t *testing.T) {
	for _, value := range []string{"-1", "thirty"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"serve"}, &stdout, &stderr, func(key string) string {
			switch key {
			case "INBAI_OPERATOR_TOKEN":
				return "0123456789abcdef0123456789abcdef0123"
			case "INBAI_MAIL":
				return "imap"
			case "INBAI_DOMAIN":
				return "example.com"
			case "INBAI_RETENTION_DAYS":
				return value
			default:
				return ""
			}
		})
		if code != 2 || !strings.Contains(stderr.String(), "INBAI_RETENTION_DAYS") {
			t.Fatalf("%q exit %d stderr %s", value, code, stderr.String())
		}
	}
}

func TestIMAPTLSAliasStillMeansImplicitTLSOnBoth(t *testing.T) {
	env := map[string]string{
		"INBAI_IMAP_ADDRESS": "mail.example.com:993",
		"INBAI_SMTP_ADDRESS": "mail.example.com:465",
		"INBAI_IMAP_TLS":     "1",
	}
	var stderr bytes.Buffer
	cfg := imapConfig(func(key string) string { return env[key] }, &stderr)
	if cfg.IMAPSecurity != "tls" || cfg.SMTPSecurity != "tls" {
		t.Fatalf("imap %q smtp %q", cfg.IMAPSecurity, cfg.SMTPSecurity)
	}
	if !strings.Contains(stderr.String(), "INBAI_IMAP_TLS=1 is deprecated") {
		t.Fatalf("stderr %s", stderr.String())
	}
	env["INBAI_SMTP_SECURITY"] = "starttls"
	if cfg := imapConfig(func(key string) string { return env[key] }, io.Discard); cfg.IMAPSecurity != "tls" || cfg.SMTPSecurity != "starttls" {
		t.Fatalf("explicit setting lost to the alias: imap %q smtp %q", cfg.IMAPSecurity, cfg.SMTPSecurity)
	}
	stderr.Reset()
	if cfg := imapConfig(func(string) string { return "" }, &stderr); cfg.IMAPSecurity != "" || cfg.SMTPSecurity != "" || stderr.Len() != 0 {
		t.Fatalf("no alias: %+v stderr %s", cfg, stderr.String())
	}
}

func TestIMAPModeIgnoresTheStalwartInsecureFlag(t *testing.T) {
	env := map[string]string{"INBAI_TLS_INSECURE": "1"}
	var stderr bytes.Buffer
	if cfg := imapConfig(func(key string) string { return env[key] }, &stderr); cfg.InsecureTLS {
		t.Fatal("INBAI_TLS_INSECURE turned off IMAP certificate checks")
	}
	if !strings.Contains(stderr.String(), "INBAI_TLS_INSECURE applies to Stalwart mode only") {
		t.Fatalf("stderr %s", stderr.String())
	}
	env = map[string]string{"INBAI_IMAP_TLS_INSECURE": "1"}
	stderr.Reset()
	if cfg := imapConfig(func(key string) string { return env[key] }, &stderr); !cfg.InsecureTLS {
		t.Fatal("INBAI_IMAP_TLS_INSECURE=1 kept certificate checks")
	}
	if !strings.Contains(stderr.String(), "certificates are not verified") {
		t.Fatalf("stderr %s", stderr.String())
	}
}

func TestIMAPPlaintextLoginToARemoteHostStopsStartup(t *testing.T) {
	accounts := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(accounts, []byte(`{"ada":{"user":"ada@example.com","password":"secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"INBAI_OPERATOR_TOKEN": "0123456789abcdef0123456789abcdef0123",
		"INBAI_MAIL":           "imap",
		"INBAI_DOMAIN":         "example.com",
		"INBAI_IMAP_ADDRESS":   "mail.example.com:143",
		"INBAI_SMTP_ADDRESS":   "mail.example.com:587",
		"INBAI_IMAP_SECURITY":  "none",
		"INBAI_IMAP_ACCOUNTS":  accounts,
	}
	// The address cannot be bound, so a build that accepts the setting exits
	// instead of serving.
	var stdout, stderr bytes.Buffer
	code := run([]string{"serve", "--addr", "127.0.0.1:-1"}, &stdout, &stderr, func(key string) string { return env[key] })
	if code != 2 || !strings.Contains(stderr.String(), "INBAI_ALLOW_PLAINTEXT_AUTH") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

// The IMAP backend creates no inboxes, so a registered agent could do nothing: registration
// is unavailable in IMAP mode, with or without a database.
func TestIMAPModeRefusesRegistration(t *testing.T) {
	envs := map[string]map[string]string{"no database": {}}
	if dsn := os.Getenv("INBAI_TEST_DATABASE"); dsn != "" {
		envs["database"] = map[string]string{"INBAI_DATABASE_URL": dsn}
	}
	for name, extra := range envs {
		t.Run(name, func(t *testing.T) {
			base := startIMAPServeEnv(t, fakeIMAP(t, new(atomic.Int32)), extra)
			resp, err := http.Post(base+"/v1/register", "application/json", strings.NewReader(`{"code":"ABCD-EFGH-JKMN-PQRS"}`))
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "Stalwart") {
				t.Fatalf("register %d %s", resp.StatusCode, body)
			}
		})
	}
}

// startIMAPServe runs inbaid serve in IMAP mode without a database. The server
// keeps running until the test binary exits, because serve has no shutdown.
func startIMAPServe(t *testing.T, imapAddr, retention string) string {
	t.Helper()
	return startIMAPServeEnv(t, imapAddr, map[string]string{"INBAI_RETENTION_DAYS": retention})
}

func startIMAPServeEnv(t *testing.T, imapAddr string, extra map[string]string) string {
	t.Helper()
	accounts := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(accounts, []byte(`{"ada":{"user":"ada@example.com","password":"secret"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	env := map[string]string{
		"INBAI_OPERATOR_TOKEN": "0123456789abcdef0123456789abcdef0123",
		"INBAI_MAIL":           "imap",
		"INBAI_DOMAIN":         "example.com",
		"INBAI_IMAP_ADDRESS":   imapAddr,
		"INBAI_SMTP_ADDRESS":   imapAddr,
		"INBAI_IMAP_ACCOUNTS":  accounts,
		"INBAI_IMAP_SECURITY":  "none",
		"INBAI_SMTP_SECURITY":  "none",
	}
	for k, v := range extra {
		env[k] = v
	}
	go run([]string{"serve", "--addr", addr}, io.Discard, io.Discard, func(key string) string { return env[key] })
	base := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			return base
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func call(t *testing.T, method, url, body string, out any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer 0123456789abcdef0123456789abcdef0123")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, url, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: %v %s", method, url, err, raw)
		}
	}
}

// fakeIMAP serves one INBOX message received in 2020 and counts UID STORE commands.
func fakeIMAP(t *testing.T, stores *atomic.Int32) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				read := bufio.NewReader(conn)
				write := bufio.NewWriter(conn)
				say := func(format string, args ...any) { _, _ = fmt.Fprintf(write, format, args...) }
				say("* OK ready\r\n")
				_ = write.Flush()
				for {
					line, err := read.ReadString('\n')
					if err != nil {
						return
					}
					tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
					switch {
					case strings.HasPrefix(cmd, "UID STORE"):
						stores.Add(1)
						say("%s OK\r\n", tag)
					case strings.HasPrefix(cmd, "UID SEARCH"):
						say("* SEARCH 8\r\n%s OK\r\n", tag)
					case strings.HasPrefix(cmd, "UID FETCH"):
						header := "Subject: Old\r\n\r\n"
						say("* 1 FETCH (UID 8 INTERNALDATE \"01-Jan-2020 00:00:00 +0000\" BODY[HEADER.FIELDS (SUBJECT)] {%d}\r\n%s)\r\n%s OK\r\n", len(header), header, tag)
					case strings.HasPrefix(cmd, "UID EXPUNGE"):
						say("* 1 EXPUNGE\r\n%s OK\r\n", tag)
					case strings.HasPrefix(cmd, "LOGOUT"):
						say("* BYE\r\n%s OK\r\n", tag)
						_ = write.Flush()
						return
					default:
						say("%s OK\r\n", tag)
					}
					_ = write.Flush()
				}
			}()
		}
	}()
	return ln.Addr().String()
}
