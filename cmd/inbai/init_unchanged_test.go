// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stalwartZone is a zone file in the form Stalwart computes for example.com, with a
// DKIM record that spans several lines. Its values are made up.
const stalwartZone = `example.com. IN MX 10 mail.example.com.
example.com. IN TXT "v=spf1 mx -all"
mail.example.com. IN TXT "v=spf1 a -all"
v1-ed25519-20261216._domainkey.example.com. IN TXT "v=DKIM1; k=ed25519; h=sha256; p=MCowBQYDK2VwAyEAmadeupmadeupmadeup"
v1-rsa-20261216._domainkey.example.com. IN TXT (
	"v=DKIM1; k=rsa; h=sha256; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAmadeup"
	"madeupmadeupmadeupIDAQAB"
)
_dmarc.example.com. IN TXT "v=DMARC1; p=reject; rua=mailto:postmaster@example.com; ruf=mailto:postmaster@example.com"
_smtp._tls.example.com. IN TXT "v=TLSRPTv1; rua=mailto:postmaster@example.com"
_mta-sts.example.com. IN TXT "v=STSv1; id=12345678"
mta-sts.example.com. IN CNAME mail.example.com.
autoconfig.example.com. IN CNAME mail.example.com.
autodiscover.example.com. IN CNAME mail.example.com.
ua-auto-config.example.com. IN CNAME mail.example.com.
_ua-auto-config.example.com. IN TXT "v=UAAC1; a=sha256; d=madeup"
_jmap._tcp.example.com. IN SRV 0 1 443 mail.example.com.
_caldavs._tcp.example.com. IN SRV 0 1 443 mail.example.com.
_carddavs._tcp.example.com. IN SRV 0 1 443 mail.example.com.
_imaps._tcp.example.com. IN SRV 0 1 993 mail.example.com.
_pop3s._tcp.example.com. IN SRV 0 1 995 mail.example.com.
_submissions._tcp.example.com. IN SRV 0 1 465 mail.example.com.
`

// TestDomainAddOutputIsUnchanged pins the whole text output of inbai domain add: the zone
// as Stalwart wrote it, a blank line, then one status line per MX and TXT record.
func TestDomainAddOutputIsUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		switch name {
		case "x:Domain/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{"dom"}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "dom", "name": "example.com", "dnsZoneFile": stalwartZone},
			}})
		default:
			t.Errorf("method %s", name)
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"domain":"example.com","hostname":"mail.example.com","stalwartUrl":"` + srv.URL + `","apiKey":"shown-once"}` + "\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := lookupDNS
	lookupDNS = emptyDNS{}
	t.Cleanup(func() { lookupDNS = previous })

	var stdout, stderr bytes.Buffer
	if code := run([]string{"domain", "add", "--config", path}, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	want := stalwartZone + "\n" +
		"example.com MX: not published\n" +
		"example.com TXT: not published\n" +
		"mail.example.com TXT: not published\n" +
		"v1-ed25519-20261216._domainkey.example.com TXT: not published\n" +
		"v1-rsa-20261216._domainkey.example.com TXT: not published\n" +
		"_dmarc.example.com TXT: not published\n" +
		"_smtp._tls.example.com TXT: not published\n" +
		"_mta-sts.example.com TXT: not published\n" +
		"_ua-auto-config.example.com TXT: not published\n"
	if stdout.String() != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
	}
}

// TestInitExternalOutputIsUnchanged pins the whole text output of init in external mode.
func TestInitExternalOutputIsUnchanged(t *testing.T) {
	useMailRecords(t, func(int) (mailRecords, error) { return fakeMailRecords(), nil })
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	path := filepath.Join(t.TempDir(), "config.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{"init", "--url", recovery.URL, "--domain", "example.com", "--config", path}, &stdout, &stderr, func(key string) string {
		if key == recoveryPasswordEnv {
			return "recovery-secret"
		}
		return ""
	})
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	want := strings.Join([]string{
		"Domain example.com is ready.",
		"Operator login is operator@example.com.",
		"Service account is service@example.com.",
		"Message retention is 30 days.",
		"API URL is http://127.0.0.1:8787.",
		"Wrote " + path,
		"No connect code yet: init has no inbAI database URL. After inbaid starts, run: inbai connect-code rotate",
		"Set STALWART_RECOVERY_MODE=0 and start the stack again before sending mail.",
		"",
	}, "\n")
	if stdout.String() != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
	}
}
