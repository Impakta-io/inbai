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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/internal/doctor"
)

// preflightFakes replaces every network access of the preflight checks. The
// zero value is a healthy host: no port is taken, outbound port 25 is open, and
// mail.example.com resolves to 192.0.2.10 with a matching PTR.
type preflightFakes struct {
	doctor.Probe // the methods preflight does not use stay nil

	busy map[int]bool // ports something listens on, by number
	// busyHosts limits busy to these addresses. Nil means every address, as
	// a listener on 0.0.0.0 does.
	busyHosts  map[string]bool
	dialErr    error // outbound port 25
	ips        []net.IP
	ipsErr     error
	ptr        []string
	ptrErr     error
	hostIPs    []net.IP // the host's interface addresses; none by default
	hostIPsErr error
	hostSeen   string

	mu         sync.Mutex // the preflight dials in parallel
	localDials []string
	outDials   []string
	lookups    int
	ptrLookups int
}

func (f *preflightFakes) LookupIP(_ context.Context, host string) ([]net.IP, error) {
	f.lookups++
	f.hostSeen = host
	return f.ips, f.ipsErr
}

func (f *preflightFakes) LookupAddr(context.Context, string) ([]string, error) {
	f.ptrLookups++
	return f.ptr, f.ptrErr
}

func (f *preflightFakes) Dial(_ context.Context, address string) error {
	f.outDials = append(f.outDials, address)
	return f.dialErr
}

func (f *preflightFakes) calls() int {
	return len(f.localDials) + len(f.outDials) + f.lookups + f.ptrLookups
}

func newPreflightFakes(t *testing.T) *preflightFakes {
	t.Helper()
	origDial, origIPs, origProbe, origTarget, origOut := preflightDialLocal, preflightHostIPs, preflightProbe, preflightMXTarget, preflightDialOutbound
	t.Cleanup(func() {
		preflightDialLocal, preflightHostIPs, preflightProbe, preflightMXTarget, preflightDialOutbound = origDial, origIPs, origProbe, origTarget, origOut
	})
	return installPreflightFakes()
}

// installPreflightFakes points the preflight at a healthy fake host. TestMain
// calls it so no test reaches a real port or name server.
func installPreflightFakes() *preflightFakes {
	f := &preflightFakes{
		ips: []net.IP{net.ParseIP("192.0.2.10")},
		ptr: []string{"mail.example.com."},
	}
	preflightDialLocal = func(_ context.Context, address string) error {
		host, port, _ := net.SplitHostPort(address)
		f.mu.Lock()
		f.localDials = append(f.localDials, address)
		f.mu.Unlock()
		n, _ := strconv.Atoi(port)
		if f.busy[n] && (f.busyHosts == nil || f.busyHosts[host]) {
			return nil
		}
		return errors.New("connection refused")
	}
	preflightHostIPs = func() ([]net.IP, error) { return f.hostIPs, f.hostIPsErr }
	preflightProbe = f
	preflightDialOutbound = f.Dial
	preflightMXTarget = "mx.test.invalid:25"
	return f
}

func publicInit(t *testing.T, extra ...string) (code int, stdout, stderr string, cfgPath string) {
	t.Helper()
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	cfgPath = filepath.Join(t.TempDir(), "config.json")
	var out, errOut bytes.Buffer
	code = run(dockerInitArgs(cfgPath, recovery, https, append([]string{"--public"}, extra...)...), &out, &errOut, noEnv)
	return code, out.String(), errOut.String(), cfgPath
}

func TestInitPublicPortInUseFailsBeforeAnythingIsWritten(t *testing.T) {
	for _, tc := range []struct {
		name  string
		busy  []int
		extra []string
		taken []int
		free  []int
	}{
		{"smtp", []int{25}, nil, []int{25}, nil},
		{"http", []int{80}, nil, []int{80}, nil},
		{"https", []int{443}, nil, []int{443}, nil},
		{"several", []int{25, 443}, nil, []int{25, 443}, []int{80}},
		{"moved smtp port is checked", []int{2526}, []string{"--smtp-port", "2526"}, []int{2526}, nil},
		{"moved smtp port leaves 25 alone", []int{25}, []string{"--smtp-port", "2526"}, nil, []int{25}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreflightFakes(t)
			f.busy = map[int]bool{}
			for _, p := range tc.busy {
				f.busy[p] = true
			}
			calls := fakeCompose(t, "")
			code, stdout, stderr, cfgPath := publicInit(t, tc.extra...)
			if len(tc.taken) == 0 {
				if code != 0 {
					t.Fatalf("exit %d stderr %s", code, stderr)
				}
				return
			}
			if code != 1 {
				t.Fatalf("exit %d stdout %s stderr %s", code, stdout, stderr)
			}
			for _, p := range tc.taken {
				n := strconv.Itoa(p)
				if !strings.Contains(stderr, "port "+n+" is already in use") || !strings.Contains(stderr, "sudo ss -ltnp 'sport = :"+n+"'") {
					t.Fatalf("stderr does not name port %d and the ss command:\n%s", p, stderr)
				}
			}
			for _, p := range tc.free {
				if strings.Contains(stderr, "port "+strconv.Itoa(p)+" is already") {
					t.Fatalf("stderr blames free port %d:\n%s", p, stderr)
				}
			}
			if stdout != "" {
				t.Fatalf("stdout %q", stdout)
			}
			if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
				t.Fatalf("config file written: %v", err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(cfgPath), "stack")); !os.IsNotExist(err) {
				t.Fatalf("stack directory created: %v", err)
			}
			if len(*calls) != 0 {
				t.Fatalf("docker compose ran: %+v", *calls)
			}
			if len(f.outDials) != 0 || f.lookups != 0 {
				t.Fatalf("later checks ran after a hard failure: %+v", f)
			}
		})
	}
}

func TestInitPublicPortInUseWithJSONKeepsTheErrorConvention(t *testing.T) {
	f := newPreflightFakes(t)
	f.busy = map[int]bool{80: true}
	fakeCompose(t, "")
	code, stdout, stderr, _ := publicInit(t, "--json")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "init: port 80 is already in use") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
}

func TestInitPublicRerunSkipsThePortCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		env   string // stack .env of the existing install, or ""
		caddy string // the stack's Caddyfile, or ""
		cfg   config.File
		want  bool // port check skipped
	}{
		{"public install made by init", "", caddyfile("api.example.com"), config.File{PublicURL: "https://api.example.com", StackDir: "STACK"}, true},
		{"older public install without a public URL", "COMPOSE_PROJECT_NAME=inbai\nSMTP_BIND=25\nHTTPS_BIND=443\n", "", config.File{StackDir: "STACK"}, true},
		{"public profile", "COMPOSE_PROFILES=public\nSMTP_BIND=127.0.0.1:2525\n", "", config.File{StackDir: "STACK"}, true},
		{"local install", "COMPOSE_PROJECT_NAME=inbai\nSMTP_BIND=127.0.0.1:2525\nHTTPS_BIND=127.0.0.1:8443\n", "", config.File{StackDir: "STACK"}, false},
		{"local install without a stack env", "", "", config.File{StackDir: "STACK"}, false},
		{"local install with a public URL set by hand", "SMTP_BIND=127.0.0.1:2525\n", "", config.File{PublicURL: "https://own-proxy.example.com", StackDir: "STACK"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreflightFakes(t)
			f.busy = map[int]bool{25: true, 80: true, 443: true}
			fakeCompose(t, "")
			recovery := fakeRecovery(t, &recoveryState{accountsExist: true})
			https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
			dir := t.TempDir()
			stack := filepath.Join(dir, "stack")
			if err := os.MkdirAll(stack, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.env != "" {
				if err := os.WriteFile(filepath.Join(stack, ".env"), []byte(tc.env), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.caddy != "" {
				if err := os.WriteFile(filepath.Join(stack, "Caddyfile"), []byte(tc.caddy), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			tc.cfg.Domain = "example.com"
			tc.cfg.Hostname = "mail.example.com"
			tc.cfg.StackDir = stack
			tc.cfg.APIKey = "kept-key"
			tc.cfg.OperatorToken = "inb_" + strings.Repeat("a", 64)
			cfgPath := filepath.Join(dir, "config.json")
			writeStored(t, cfgPath, storedConfig{File: tc.cfg, OperatorPassword: "op-secret"})
			before, _ := os.ReadFile(cfgPath)

			var stdout, stderr bytes.Buffer
			code := run(dockerInitArgs(cfgPath, recovery, https, "--public", "--json"), &stdout, &stderr, noEnv)
			if tc.want {
				if code != 0 {
					t.Fatalf("exit %d stderr %s", code, stderr.String())
				}
				if len(f.localDials) != 0 {
					t.Fatalf("port check ran on a public install: %v", f.localDials)
				}
				var printed struct{ Preflight []preflightResult }
				if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
					t.Fatal(err)
				}
				if len(printed.Preflight) != 3 || printed.Preflight[0].Name != "ports" || printed.Preflight[0].Status != preflightSkipped {
					t.Fatalf("preflight %+v", printed.Preflight)
				}
				if f.outDials == nil || f.lookups == 0 {
					t.Fatalf("the other checks did not run: %+v", f)
				}
				return
			}
			if code != 1 || !strings.Contains(stderr.String(), "port 25 is already in use") {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			after, _ := os.ReadFile(cfgPath)
			if !bytes.Equal(before, after) {
				t.Fatalf("a failed preflight changed the config")
			}
		})
	}
}

func TestInitPublicBlockedOutboundPortWarnsAndContinues(t *testing.T) {
	f := newPreflightFakes(t)
	f.dialErr = errors.New("i/o timeout")
	fakeCompose(t, "")
	code, stdout, stderr, cfgPath := publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	for _, want := range []string{
		"Preflight warning: outbound port 25 looks blocked over IPv4",
		"will not be delivered",
		"If outbound port 25 is blocked",
		"inbai domain relay",
	} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr has no %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stdout, "Preflight") {
		t.Fatalf("preflight text on stdout:\n%s", stdout)
	}
	if len(f.outDials) != 1 || f.outDials[0] != "mx.test.invalid:25" {
		t.Fatalf("dials %v", f.outDials)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("init did not finish: %v", err)
	}
}

func TestInitPublicReverseDNS(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", IsNotFound: true}
	for _, tc := range []struct {
		name   string
		mutate func(*preflightFakes)
		extra  []string
		status string
		want   string
		host   string
	}{
		{"match", func(f *preflightFakes) {}, nil, preflightOK, "matches mail.example.com", "mail.example.com"},
		{"match ignores case and the final dot", func(f *preflightFakes) { f.ptr = []string{"MAIL.Example.com."} }, nil, preflightOK, "matches", "mail.example.com"},
		{"hostname flag", func(f *preflightFakes) { f.ptr = []string{"smtp.example.org."} }, []string{"--hostname", "SMTP.example.org."}, preflightOK, "matches smtp.example.org", "smtp.example.org"},
		{"missing", func(f *preflightFakes) { f.ptr = nil; f.ptrErr = notFound }, nil, preflightWarning, "192.0.2.10 has no reverse DNS", "mail.example.com"},
		{"mismatch", func(f *preflightFakes) { f.ptr = []string{"static.provider.net."} }, nil, preflightWarning, "reverse DNS of 192.0.2.10 is static.provider.net, not mail.example.com", "mail.example.com"},
		{"hostname does not resolve", func(f *preflightFakes) { f.ips = nil; f.ipsErr = notFound }, nil, preflightWarning, "mail.example.com does not resolve yet. DNS is not published yet; inbai doctor", "mail.example.com"},
		{"hostname has only IPv6", func(f *preflightFakes) { f.ips = []net.IP{net.ParseIP("2001:db8::1")} }, nil, preflightWarning, "does not resolve yet", "mail.example.com"},
		{"lookup fails", func(f *preflightFakes) { f.ips = nil; f.ipsErr = errors.New("server misbehaving") }, nil, preflightWarning, "could not look up mail.example.com", "mail.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreflightFakes(t)
			tc.mutate(f)
			fakeCompose(t, "")
			code, stdout, stderr, _ := publicInit(t, append([]string{"--json"}, tc.extra...)...)
			if code != 0 {
				t.Fatalf("exit %d stderr %s", code, stderr)
			}
			if f.hostSeen != tc.host {
				t.Fatalf("resolved %q, want %q", f.hostSeen, tc.host)
			}
			var printed struct{ Preflight []preflightResult }
			if err := json.Unmarshal([]byte(stdout), &printed); err != nil {
				t.Fatalf("json %q: %v", stdout, err)
			}
			var got *preflightResult
			for i, r := range printed.Preflight {
				if r.Name == "reverse-dns" {
					got = &printed.Preflight[i]
				}
			}
			if got == nil || got.Status != tc.status || !strings.Contains(got.Detail, tc.want) {
				t.Fatalf("reverse-dns %+v, want %s containing %q", got, tc.status, tc.want)
			}
			if tc.status == preflightWarning && tc.name != "hostname does not resolve" && tc.name != "hostname has only IPv6" && tc.name != "lookup fails" && !strings.Contains(got.Detail, "Gmail") {
				t.Fatalf("no reason in %q", got.Detail)
			}
		})
	}
}

func TestInitPublicHumanOutputGoesToStderr(t *testing.T) {
	newPreflightFakes(t)
	fakeCompose(t, "")
	code, stdout, stderr, _ := publicInit(t)
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	for _, want := range []string{
		"Preflight ports: ports 25, 80 and 443 are free",
		"Preflight outbound-smtp: outbound port 25 is open over IPv4",
		"Preflight reverse-dns: reverse DNS of 192.0.2.10 matches mail.example.com",
	} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr has no %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stdout, "Preflight") {
		t.Fatalf("stdout:\n%s", stdout)
	}
}

func TestInitPublicJSONHasPreflightAndNothingElseExtra(t *testing.T) {
	f := newPreflightFakes(t)
	f.dialErr = errors.New("timeout")
	fakeCompose(t, "")
	code, stdout, stderr, _ := publicInit(t, "--json")
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	if strings.Contains(stderr, "Preflight") {
		t.Fatalf("--json printed progress:\n%s", stderr)
	}
	var printed struct {
		Preflight []map[string]string `json:"preflight"`
	}
	if err := json.Unmarshal([]byte(stdout), &printed); err != nil {
		t.Fatalf("stdout is not one JSON document: %q: %v", stdout, err)
	}
	var names, statuses []string
	for _, e := range printed.Preflight {
		if e["detail"] == "" {
			t.Fatalf("entry without detail: %v", e)
		}
		names = append(names, e["name"])
		statuses = append(statuses, e["status"])
	}
	if strings.Join(names, ",") != "ports,outbound-smtp,reverse-dns" || strings.Join(statuses, ",") != "ok,warning,ok" {
		t.Fatalf("names %v statuses %v", names, statuses)
	}
}

func TestInitPublicSkipPreflight(t *testing.T) {
	f := newPreflightFakes(t)
	f.busy = map[int]bool{25: true, 80: true, 443: true}
	f.dialErr = errors.New("blocked")
	fakeCompose(t, "")
	code, stdout, stderr, _ := publicInit(t, "--skip-preflight", "--json")
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	if f.calls() != 0 {
		t.Fatalf("--skip-preflight made calls: %+v", f)
	}
	if strings.Contains(stderr, "Preflight") {
		t.Fatalf("stderr:\n%s", stderr)
	}
	var printed struct{ Preflight []preflightResult }
	if err := json.Unmarshal([]byte(stdout), &printed); err != nil {
		t.Fatal(err)
	}
	if len(printed.Preflight) != 3 {
		t.Fatalf("preflight %+v", printed.Preflight)
	}
	for _, r := range printed.Preflight {
		if r.Status != preflightSkipped {
			t.Fatalf("entry %+v", r)
		}
	}
}

func TestInitWithoutPublicOrInExternalModeMakesNoPreflightCall(t *testing.T) {
	for _, tc := range []struct {
		name     string
		external bool
		extra    []string
	}{
		{"local docker", false, nil},
		{"local docker json", false, []string{"--json"}},
		{"external", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreflightFakes(t)
			f.busy = map[int]bool{25: true, 80: true, 443: true}
			f.dialErr = errors.New("blocked")
			fakeCompose(t, "")
			recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			var stdout, stderr bytes.Buffer
			var code int
			if tc.external {
				args := append([]string{"init", "--url", recovery.URL, "--domain", "example.com", "--config", cfgPath}, tc.extra...)
				code = run(args, &stdout, &stderr, func(key string) string {
					if key == recoveryPasswordEnv {
						return "recovery-secret"
					}
					return ""
				})
			} else {
				https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
				code = run(dockerInitArgs(cfgPath, recovery, https, tc.extra...), &stdout, &stderr, noEnv)
			}
			if code != 0 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			if f.calls() != 0 {
				t.Fatalf("preflight made calls: %+v", f)
			}
			if out := stdout.String() + stderr.String(); strings.Contains(out, "Preflight ") || strings.Contains(out, `"preflight"`) {
				t.Fatalf("output mentions preflight:\n%s%s", stdout.String(), stderr.String())
			}
		})
	}
}

func TestDialLocalSeesARealListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on loopback: %v", err)
	}
	addr := ln.Addr().String()
	origDial := preflightDialLocal
	t.Cleanup(func() { preflightDialLocal = origDial })
	preflightDialLocal = dialLocal // the real one, not the fake from TestMain
	port := ln.Addr().(*net.TCPAddr).Port
	if got := busyPorts(context.Background(), []int{port, port}); len(got) != 1 || got[0].port != port {
		t.Fatalf("busy %v with a listener on %s", got, addr)
	}
	_ = ln.Close()
	if got := busyPorts(context.Background(), []int{port}); len(got) != 0 {
		t.Fatalf("busy %v after the listener closed", got)
	}
}

func ips(s ...string) []net.IP {
	var out []net.IP
	for _, v := range s {
		out = append(out, net.ParseIP(v))
	}
	return out
}

func TestBusyPortsSeesAListenerOnAnyHostAddress(t *testing.T) {
	const eth = "203.0.113.7"
	cases := []struct {
		name  string
		host  []net.IP
		hosts []string // listener addresses; nil means every address
		want  []string // addresses reported, by port order 25, 80, 443
	}{
		{"nothing listens", ips(eth, "2001:db8::7"), []string{}, nil},
		{"loopback only", ips(eth), []string{"127.0.0.1"}, []string{"127.0.0.1:443"}},
		{"public address only", ips("127.0.0.1", eth), []string{eth}, []string{eth + ":443"}},
		{"wildcard is found on loopback", ips(eth), nil, []string{"127.0.0.1:443"}},
		{"global IPv6 only", ips(eth, "2001:db8::7"), []string{"2001:db8::7"}, []string{"[2001:db8::7]:443"}},
		{"unique-local IPv6 only", ips("fd00::7"), []string{"fd00::7"}, []string{"[fd00::7]:443"}},
		{"IPv6 loopback only", ips("::1"), []string{"::1"}, []string{"[::1]:443"}},
		{"link-local is never dialled", ips("fe80::1", "169.254.1.1"), []string{"fe80::1", "169.254.1.1"}, nil},
		{"loopback wins over another address", ips(eth), []string{"127.0.0.1", eth}, []string{"127.0.0.1:443"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPreflightFakes(t)
			f.busy = map[int]bool{443: true}
			f.busyHosts = map[string]bool{}
			for _, h := range tc.hosts {
				f.busyHosts[h] = true
			}
			if tc.hosts == nil {
				f.busyHosts = nil
			}
			f.hostIPs = tc.host
			var got []string
			for _, b := range busyPorts(context.Background(), []int{25, 80, 443}) {
				got = append(got, b.address)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("busy %v, want %v", got, tc.want)
			}
			for _, d := range f.localDials {
				if strings.Contains(d, "fe80") || strings.Contains(d, "169.254") {
					t.Fatalf("dialled link-local address %s", d)
				}
			}
		})
	}
}

func TestInitPublicNamesTheAddressOfATakenPort(t *testing.T) {
	f := newPreflightFakes(t)
	f.hostIPs = ips("203.0.113.7")
	f.busy = map[int]bool{443: true}
	f.busyHosts = map[string]bool{"203.0.113.7": true}
	calls := fakeCompose(t, "")
	code, _, stderr, cfgPath := publicInit(t)
	if code != 1 || !strings.Contains(stderr, "port 443 is already in use on this host: something answers on 203.0.113.7:443.") {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	if _, err := os.Stat(cfgPath); err == nil {
		t.Fatal("config written")
	}
	if len(*calls) != 0 {
		t.Fatalf("docker ran: %v", *calls)
	}
}

func TestBusyPortsFallsBackToLoopbackWhenInterfacesCannotBeListed(t *testing.T) {
	f := newPreflightFakes(t)
	f.hostIPsErr = errors.New("netlink: permission denied")
	f.hostIPs = ips("203.0.113.7") // ignored with the error
	if got := busyPorts(context.Background(), []int{25, 80, 443}); len(got) != 0 {
		t.Fatalf("busy %v", got)
	}
	want := map[string]bool{"127.0.0.1:25": true, "127.0.0.1:80": true, "127.0.0.1:443": true}
	if len(f.localDials) != len(want) {
		t.Fatalf("dials %v", f.localDials)
	}
	for _, d := range f.localDials {
		if !want[d] {
			t.Fatalf("dials %v", f.localDials)
		}
	}
	f.busy = map[int]bool{80: true}
	got := busyPorts(context.Background(), []int{25, 80, 443})
	if len(got) != 1 || got[0].address != "127.0.0.1:80" {
		t.Fatalf("busy %v", got)
	}
}

func TestBusyPortsKeepsItsTimeWithManyAddresses(t *testing.T) {
	newPreflightFakes(t)
	var all []net.IP
	for i := 1; i <= 500; i++ {
		all = append(all, net.IPv4(10, 0, byte(i/250), byte(i%250+1)))
	}
	preflightHostIPs = func() ([]net.IP, error) { return all, nil }
	if n := len(preflightHosts()); n != 1+maxExtraAddresses {
		t.Fatalf("%d addresses dialled", n)
	}
	var mu sync.Mutex
	dials := 0
	// A black-holed address: the dial hangs until its context ends.
	preflightDialLocal = func(ctx context.Context, _ string) error {
		mu.Lock()
		dials++
		mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Minute):
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := busyPorts(ctx, []int{25, 80, 443})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if len(got) != 0 {
		t.Fatalf("busy %v", got)
	}
	if want := 3 * (1 + maxExtraAddresses); dials != want {
		t.Fatalf("%d dials, want %d", dials, want)
	}
}

func TestPortList(t *testing.T) {
	for want, ports := range map[string][]int{"25, 80 and 443": {25, 80, 443}, "2526, 80 and 443": {2526, 80, 443}, "80 and 443": {80, 80, 443}} {
		if got := portList(ports); got != want {
			t.Errorf("portList(%v) = %q, want %q", ports, got, want)
		}
	}
}

// A config for another domain is refused before the preflight dials anything.
func TestInitPublicDomainMismatchStillFailsFirst(t *testing.T) {
	f := newPreflightFakes(t)
	f.busy = map[int]bool{25: true}
	fakeCompose(t, "")
	recovery := fakeRecovery(t, &recoveryState{})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	writeStored(t, cfgPath, storedConfig{File: config.File{Domain: "other.example"}})
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https, "--public"), &stdout, &stderr, noEnv); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "config already records domain other.example") || len(f.localDials) != 0 {
		t.Fatalf("stderr %s dials %v", stderr.String(), f.localDials)
	}
}

// The mail server sends over IPv4, so the outbound check must not pass on the
// strength of an IPv6 route. Neither dial leaves this machine.
func TestDialOutboundUsesIPv4Only(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := dialOutbound(ctx, ln.Addr().String()); err != nil {
		t.Fatalf("IPv4 listener: %v", err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	err = dialOutbound(ctx, net.JoinHostPort("::1", port))
	var addrErr *net.AddrError
	if !errors.As(err, &addrErr) {
		t.Fatalf("IPv6 address: got %v, want an address error", err)
	}
}

func TestOwnPublicIPv4SkipsAddressesThatAreNotPublic(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"100.64.0.0", false},
		{"100.64.0.5", false},
		{"100.127.255.255", false},
		{"0.1.2.3", false},
		{"192.0.0.8", false},
		{"198.18.0.5", false},
		{"198.19.255.255", false},
		{"240.0.0.5", false},
		{"255.255.255.255", false},
		{"10.0.0.5", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"127.0.0.1", false},
		{"169.254.1.1", false},
		{"224.0.0.1", false},
		{"192.0.2.10", true},
		{"100.63.255.255", true},
		{"100.128.0.0", true},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			ip := net.ParseIP(tc.addr)
			f := newPreflightFakes(t)
			f.hostIPs = []net.IP{ip}
			want := ""
			if tc.want {
				want = tc.addr
			}
			if got := ownPublicIPv4([]net.IP{ip}); got != want {
				t.Fatalf("ownPublicIPv4(%s) = %q, want %q", tc.addr, got, want)
			}
		})
	}
}
