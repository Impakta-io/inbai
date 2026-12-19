// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend/stalwart"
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

// zoneMailRecords is zone with a finding for each MX and TXT record. The MX record is
// published and the others are not.
func zoneMailRecords(t *testing.T, zone string) mailRecords {
	t.Helper()
	records, err := stalwart.ParseZone(zone)
	if err != nil {
		t.Fatal(err)
	}
	m := mailRecords{Zone: zone}
	for _, record := range records {
		status := "not published"
		if record.Type == "MX" {
			status = "published"
		}
		m.Findings = append(m.Findings, stalwart.Finding{Name: record.Name + ".", Type: record.Type, Status: status})
	}
	return m
}

func TestInitPublicPrintsTheMailRecordsAndWhatToDoNext(t *testing.T) {
	fakeCompose(t, "")
	calls := useMailRecords(t, func(int) (mailRecords, error) { return zoneMailRecords(t, stalwartZone), nil })
	code, stdout, stderr, _ := publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if *calls != 1 {
		t.Fatalf("zone read %d times", *calls)
	}
	want := `
Required DNS records
  status         record
  not checked    api.example.com. IN A <this server's public IPv4 address>
  published      example.com. IN MX 10 mail.example.com.
  not published  example.com. IN TXT "v=spf1 mx -all"
  not published  mail.example.com. IN TXT "v=spf1 a -all"
  not published  v1-ed25519-20261216._domainkey.example.com. IN TXT "v=DKIM1; k=ed25519; h=sha256; p=MCowBQYDK2VwAyEAmadeupmadeupmadeup"
  not published  v1-rsa-20261216._domainkey.example.com. IN TXT (
                     "v=DKIM1; k=rsa; h=sha256; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAmadeup"
                     "madeupmadeupmadeupIDAQAB"
                 )
  not published  _dmarc.example.com. IN TXT "v=DMARC1; p=reject; rua=mailto:postmaster@example.com; ruf=mailto:postmaster@example.com"
Optional: _smtp._tls.example.com. TXT (TLS reports only).
Not needed on this host: 12 records for mail clients and MTA-STS. inbai domain add --domain example.com prints the full zone.

Server
`
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout lacks the records:\n%s", stdout)
	}
	for _, unwanted := range []string{"SRV", "CNAME", "_imaps", "autodiscover", "_mta-sts", "$ORIGIN", ": not published"} {
		if strings.Contains(stdout, unwanted) {
			t.Errorf("stdout has %q:\n%s", unwanted, stdout)
		}
	}
	assertInOrder(t, stdout,
		"\nDo next\n",
		"  1. Publish the required DNS records below at your DNS provider.\n",
		"  2. Open inbound TCP ports 25, 80 and 443.\n",
		"  3. Start the server.",
		"  4. After inbaid starts, make a connect code: inbai connect-code rotate\n",
		"  5. Run: inbai doctor --wait 30m\n",
		"\nRequired DNS records\n",
	)
}

func TestInitPublicListsRecordsItDoesNotKnowAsOptional(t *testing.T) {
	fakeCompose(t, "")
	zone := "example.com. IN MX 10 mail.example.com.\n" +
		"_imaps._tcp.example.com. IN SRV 0 1 993 mail.example.com.\n" +
		"_custom.example.com. IN TXT \"made-up\"\n" +
		"www.example.com. IN A 192.0.2.99\n"
	useMailRecords(t, func(int) (mailRecords, error) { return zoneMailRecords(t, zone), nil })
	code, stdout, stderr, _ := publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{
		"  published      example.com. IN MX 10 mail.example.com.\n",
		"\nOptional: _custom.example.com. TXT, www.example.com. A.\n",
		"\nNot needed on this host: 1 record for mail clients and MTA-STS. inbai domain add --domain example.com prints the full zone.\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "made-up") || strings.Contains(stdout, "192.0.2.99") {
		t.Errorf("an optional record is printed in full:\n%s", stdout)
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
	if code != 0 || *calls != 3 || !strings.Contains(stdout, "  not published  example.com. IN MX 10 mail.example.com.\n") {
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
	want := "  not checked    api.example.com. IN A <this server's public IPv4 address>\n" +
		"The mail DNS records could not be read yet. Run inbai domain add --domain example.com to see them.\n" +
		"\nServer\n"
	if !strings.Contains(stdout, want) || strings.Contains(stdout, "$ORIGIN") || strings.Contains(stdout, "IN MX") {
		t.Fatalf("stdout:\n%s", stdout)
	}
	if !strings.Contains(stdout, ". Run: inbai doctor --wait 30m\n") {
		t.Fatalf("stdout:\n%s", stdout)
	}
}

func TestInitPublicAddsAStepWhenReverseDNSIsWrong(t *testing.T) {
	fakeCompose(t, "")
	step := "Point mail.example.com at this server with an A record, and set the server's reverse DNS (PTR) to mail.example.com at your VPS provider."
	code, stdout, stderr, _ := publicInit(t)
	if code != 0 || strings.Contains(stdout, "PTR") {
		t.Fatalf("exit %d, stderr %s, a step for good reverse DNS:\n%s", code, stderr, stdout)
	}

	f := newPreflightFakes(t)
	f.ptr = []string{"static.provider.net."}
	code, stdout, stderr, _ = publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	assertInOrder(t, stdout, "  1. Publish the required DNS records", "  2. "+step+"\n", "  3. Open inbound TCP ports 25, 80 and 443.\n")
}

func TestInitPublicUsesTheAddressThePreflightFound(t *testing.T) {
	const placeholder = "<this server's public IPv4 address>"
	own := []net.IP{net.ParseIP("192.0.2.10")}
	cases := []struct {
		name  string
		tweak func(*preflightFakes)
		extra []string
		want  string
	}{
		{"one address, on this host", func(f *preflightFakes) { f.hostIPs = own }, nil, "192.0.2.10"},
		{"one address, of another host", func(f *preflightFakes) { f.hostIPs = []net.IP{net.ParseIP("192.0.2.77")} }, nil, placeholder},
		{"one address, behind NAT", func(*preflightFakes) {}, nil, placeholder},
		{"interfaces cannot be listed", func(f *preflightFakes) { f.hostIPs, f.hostIPsErr = own, errors.New("permission denied") }, nil, placeholder},
		{"two addresses", func(f *preflightFakes) {
			f.ips = append(f.ips, net.ParseIP("192.0.2.11"))
			f.hostIPs = f.ips
		}, nil, placeholder},
		{"private address", func(f *preflightFakes) {
			f.ips = []net.IP{net.ParseIP("10.0.0.5")}
			f.hostIPs = f.ips
		}, nil, placeholder},
		{"shared carrier address", func(f *preflightFakes) {
			f.ips = []net.IP{net.ParseIP("100.64.0.5")}
			f.hostIPs = f.ips
		}, nil, placeholder},
		{"no address", func(f *preflightFakes) { f.ips = nil }, nil, placeholder},
		{"no preflight", func(f *preflightFakes) { f.hostIPs = own }, []string{"--skip-preflight"}, placeholder},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCompose(t, "")
			tc.tweak(newPreflightFakes(t))
			code, stdout, stderr, _ := publicInit(t, tc.extra...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			if want := "  not checked    api.example.com. IN A " + tc.want + "\n"; !strings.Contains(stdout, want) {
				t.Fatalf("stdout lacks %q:\n%s", want, stdout)
			}
			code, stdout, stderr, _ = publicInit(t, append([]string{"--json"}, tc.extra...)...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			dns, _ := decodePayload(t, bytes.NewBufferString(stdout))["dnsRecords"].([]any)
			record, _ := dns[0].(map[string]any)
			if record["name"] != "api.example.com." || record["type"] != "A" || record["value"] != tc.want {
				t.Fatalf("dnsRecords %v", dns)
			}
		})
	}
}

func TestInitPublicDoesNotShowAnExistingCodeAgain(t *testing.T) {
	fakeCompose(t, "")
	useConnectCodes(t, "MADE-UP-CODE-0005")
	if code, stdout, stderr, _ := publicInit(t); code != 0 || !strings.Contains(stdout, "\nSave now\n") {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	code, stdout, stderr, _ := publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, unwanted := range []string{"Save now", "MADE-UP-CODE-0005", "shown once", "make a connect code"} {
		if strings.Contains(stdout, unwanted) {
			t.Errorf("stdout has %q:\n%s", unwanted, stdout)
		}
	}
	assertInOrder(t, stdout, "\nConnect agents\n", "  Register URL: https://api.example.com/v1/register\n",
		"  Connect code: already set, not shown again. inbai connect-code rotate replaces it.\n", "\nDo next\n")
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
	if first["name"] != "example.com." || first["type"] != "MX" || first["status"] != "not published" || first["required"] != true {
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

func TestInitPublicJSONMarksTheRequiredRecords(t *testing.T) {
	fakeCompose(t, "")
	zone := zoneMailRecords(t, stalwartZone)
	useMailRecords(t, func(int) (mailRecords, error) { return zone, nil })
	code, stdout, stderr, _ := publicInit(t, "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	payload := decodePayload(t, bytes.NewBufferString(stdout))
	var keys []string
	for key := range payload {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	wantKeys := "apiUrl config connectCodeNext dnsRecords domain hostname mailDnsRecords mcpUrl next operator preflight publicUrl retentionDays service serviceAccount stackDir stalwartUrl"
	if strings.Join(keys, " ") != wantKeys {
		t.Fatalf("keys %v", keys)
	}
	mail, _ := payload["mailDnsRecords"].([]any)
	if len(mail) != len(zone.Findings) {
		t.Fatalf("mailDnsRecords %v", mail)
	}
	var got []string
	for i, item := range mail {
		record, _ := item.(map[string]any)
		if len(record) != 4 || record["name"] != zone.Findings[i].Name || record["type"] != zone.Findings[i].Type || record["status"] != zone.Findings[i].Status {
			t.Fatalf("record %d: %v", i, record)
		}
		if record["required"] == true {
			got = append(got, record["name"].(string))
		} else if record["required"] != false {
			t.Fatalf("record %d: %v", i, record)
		}
	}
	want := "example.com. example.com. mail.example.com. v1-ed25519-20261216._domainkey.example.com. v1-rsa-20261216._domainkey.example.com. _dmarc.example.com."
	if strings.Join(got, " ") != want {
		t.Fatalf("required %v", got)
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
