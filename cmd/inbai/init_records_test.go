// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Impakta-io/inbai/internal/mailbackend/stalwart"
)

const fakeMailZone = "$ORIGIN example.com.\nexample.com. 3600 IN MX 10 mail.example.com.\n"

func fakeMailRecords() mailRecords {
	return mailRecords{
		Zone:     fakeMailZone,
		Findings: []stalwart.Finding{{Name: "example.com.", Type: "MX", Status: "not published"}},
	}
}

// useMailRecords replaces the zone read of init. It returns a counter of calls.
func useMailRecords(t *testing.T, read func(call int) (mailRecords, error)) *int {
	t.Helper()
	orig, origPause := initMailRecordsRead, initMailRecordsPause
	t.Cleanup(func() { initMailRecordsRead, initMailRecordsPause = orig, origPause })
	calls := 0
	initMailRecordsRead = func(context.Context, *stalwart.Client, string) (mailRecords, error) {
		calls++
		return read(calls)
	}
	initMailRecordsPause = func(time.Duration) {}
	return &calls
}

func TestInitPublicPrintsTheMailRecordsAndWhatToDoNext(t *testing.T) {
	fakeCompose(t, "")
	calls := useMailRecords(t, func(int) (mailRecords, error) { return fakeMailRecords(), nil })
	code, stdout, stderr, cfgPath := publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if *calls != 1 {
		t.Fatalf("zone read %d times", *calls)
	}
	stack := filepath.Join(filepath.Dir(cfgPath), "stack", "compose.yaml")
	wantStop := "Stop the stack with: docker compose -f \"" + stack + "\" down\n"
	if !strings.Contains(stdout, wantStop) {
		t.Errorf("stdout lacks %q:\n%s", wantStop, stdout)
	}
	stop := strings.Index(stdout, "Stop the stack with:")
	records := strings.Index(stdout, "example.com. 3600 IN MX 10 mail.example.com.\n")
	status := strings.Index(stdout, "example.com. MX: not published\n")
	if stop < 0 || records < stop || status < records {
		t.Fatalf("stdout:\n%s", stdout)
	}
	wantLast := "Next: publish the mail records and the API A record at your DNS provider, then run: inbai doctor --wait 30m\n"
	if !strings.HasSuffix(stdout, wantLast) {
		t.Fatalf("stdout does not end with the next step:\n%s", stdout)
	}
}

func TestInitPublicReadsTheZoneAgainAndThenGivesUpWithoutFailing(t *testing.T) {
	fakeCompose(t, "")
	calls := useMailRecords(t, func(call int) (mailRecords, error) {
		if call < 3 {
			return mailRecords{}, errors.New("stalwart is restarting")
		}
		return fakeMailRecords(), nil
	})
	code, stdout, stderr, _ := publicInit(t)
	if code != 0 || *calls != 3 || !strings.Contains(stdout, "example.com. MX: not published") {
		t.Fatalf("exit %d, %d reads, stderr %s\n%s", code, *calls, stderr, stdout)
	}

	calls = useMailRecords(t, func(int) (mailRecords, error) { return mailRecords{}, errors.New("stalwart is restarting") })
	code, stdout, stderr, _ = publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if *calls != initMailRecordsAttempts {
		t.Fatalf("zone read %d times", *calls)
	}
	fallback := "The mail DNS records could not be read yet. Run inbai domain add to see them.\n"
	if !strings.Contains(stdout, fallback) || strings.Contains(stdout, "$ORIGIN") {
		t.Fatalf("stdout:\n%s", stdout)
	}
	if !strings.HasSuffix(stdout, "then run: inbai doctor --wait 30m\n") {
		t.Fatalf("stdout:\n%s", stdout)
	}
}

func TestInitPublicJSONAddsTheMailRecords(t *testing.T) {
	fakeCompose(t, "")
	useMailRecords(t, func(int) (mailRecords, error) { return fakeMailRecords(), nil })
	code, stdout, stderr, _ := publicInit(t, "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("json %q: %v", stdout, err)
	}
	mail, _ := payload["mailDnsRecords"].([]any)
	if len(mail) != 1 {
		t.Fatalf("mailDnsRecords %v", payload["mailDnsRecords"])
	}
	first, _ := mail[0].(map[string]any)
	if first["name"] != "example.com." || first["type"] != "MX" || first["status"] != "not published" {
		t.Fatalf("record %v", first)
	}
	if dns, _ := payload["dnsRecords"].([]any); len(dns) != 1 {
		t.Fatalf("dnsRecords %v", payload["dnsRecords"])
	}

	useMailRecords(t, func(int) (mailRecords, error) { return mailRecords{}, errors.New("no") })
	code, stdout, _, _ = publicInit(t, "--json")
	if code != 0 || strings.Contains(stdout, "mailDnsRecords") {
		t.Fatalf("exit %d: %s", code, stdout)
	}
}

func TestInitLocalAndExternalReadNoZone(t *testing.T) {
	calls := useMailRecords(t, func(int) (mailRecords, error) { return fakeMailRecords(), nil })
	for _, extra := range [][]string{nil, {"--json"}} {
		recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
		https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
		fakeCompose(t, "")
		var stdout, stderr bytes.Buffer
		args := dockerInitArgs(filepath.Join(t.TempDir(), "config.json"), recovery, https, extra...)
		if code := run(args, &stdout, &stderr, noEnv); code != 0 {
			t.Fatalf("local %v: exit %d: %s", extra, code, stderr.String())
		}
		if strings.Contains(stdout.String(), "doctor --wait") || strings.Contains(stdout.String(), "mailDnsRecords") {
			t.Fatalf("local init printed the new lines: %s", stdout.String())
		}
	}
	for _, extra := range [][]string{nil, {"--json"}} {
		recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
		args := append([]string{"init", "--url", recovery.URL, "--domain", "example.com", "--config", filepath.Join(t.TempDir(), "config.json")}, extra...)
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr, func(key string) string {
			if key == recoveryPasswordEnv {
				return "recovery-secret"
			}
			return ""
		})
		out := stdout.String() + stderr.String()
		if code != 0 {
			t.Fatalf("external %v: exit %d: %s", extra, code, out)
		}
		if strings.Contains(out, "doctor --wait") || strings.Contains(out, "mailDnsRecords") {
			t.Fatalf("external init printed the new lines: %s", out)
		}
	}
	if *calls != 0 {
		t.Fatalf("the zone was read %d times", *calls)
	}
}
