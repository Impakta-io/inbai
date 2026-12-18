// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestInitDockerPublicJSONWithAPIHost(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	var stdout, stderr bytes.Buffer
	args := dockerInitArgs(cfgPath, recovery, https, "--public", "--api-host", "MCP.Example.COM.", "--json")
	if code := run(args, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	var printed struct {
		PublicURL  string              `json:"publicUrl"`
		MCPURL     string              `json:"mcpUrl"`
		DNSRecords []map[string]string `json:"dnsRecords"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("json %q: %v", stdout.String(), err)
	}
	if printed.PublicURL != "https://mcp.example.com" || printed.MCPURL != "https://mcp.example.com/mcp" {
		t.Fatalf("printed %s", stdout.String())
	}
	if len(printed.DNSRecords) != 1 || printed.DNSRecords[0]["name"] != "mcp.example.com." || printed.DNSRecords[0]["type"] != "A" {
		t.Fatalf("dnsRecords %v", printed.DNSRecords)
	}
	cfg, err := readConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicURL != "https://mcp.example.com" {
		t.Fatalf("publicUrl %q", cfg.PublicURL)
	}
	caddy, err := os.ReadFile(filepath.Join(dir, "stack", "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(caddy), "\nmcp.example.com {\n") {
		t.Fatalf("Caddyfile:\n%s", caddy)
	}
}

func TestInitDockerLocalHasNoCaddy(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	stack := filepath.Join(dir, "stack")
	env := filepath.Join(stack, ".env")
	if got := readEnvValue(env, "COMPOSE_PROFILES"); got != "" {
		t.Fatalf("COMPOSE_PROFILES=%q", got)
	}
	if got := readEnvValue(env, "SMTP_BIND"); got != "127.0.0.1:2525" {
		t.Fatalf("SMTP_BIND=%q", got)
	}
	if got := readEnvValue(env, "HTTPS_BIND"); got != "127.0.0.1:"+portOf(https.URL) {
		t.Fatalf("HTTPS_BIND=%q", got)
	}
	if _, err := os.Stat(filepath.Join(stack, "Caddyfile")); !os.IsNotExist(err) {
		t.Fatalf("local mode wrote a Caddyfile: %v", err)
	}
	cfg, _ := readConfig(cfgPath)
	if cfg.PublicURL != "" {
		t.Fatalf("publicUrl %q", cfg.PublicURL)
	}
	for _, unwanted := range []string{"MCP URL", "https://api.", "Required DNS records", "and Caddy"} {
		if strings.Contains(stdout.String()+stderr.String(), unwanted) {
			t.Fatalf("local init printed %q:\n%s%s", unwanted, stdout.String(), stderr.String())
		}
	}
}

func TestInitRejectsAPIHostMisuse(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"without public", []string{"--api-host", "api.example.com"}, "--api-host needs --public"},
		{"external mode", []string{"--no-docker", "--api-host", "api.example.com"}, "--api-host needs --public"},
		{"IP address", []string{"--public", "--api-host", "192.0.2.1"}, "--api-host must be a DNS host name"},
		{"single label", []string{"--public", "--api-host", "localhost"}, "--api-host must be a DNS host name"},
		{"underscore", []string{"--public", "--api-host", "my_api.example.com"}, "--api-host must be a DNS host name"},
		{"with scheme", []string{"--public", "--api-host", "https://api.example.com"}, "--api-host must be a DNS host name"},
		{"Caddyfile injection", []string{"--public", "--api-host", "api.example.com {\n}"}, "--api-host must be a DNS host name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := fakeCompose(t, "")
			var stdout, stderr bytes.Buffer
			args := append([]string{"init", "--domain", "example.com", "--config", filepath.Join(t.TempDir(), "config.json")}, tc.args...)
			env := noEnv
			if tc.name == "external mode" {
				env = func(key string) string {
					if key == recoveryPasswordEnv {
						return "recovery-secret"
					}
					return ""
				}
			}
			if code := run(args, &stdout, &stderr, env); code != 2 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("stderr %s", stderr.String())
			}
			if len(*calls) != 0 {
				t.Fatalf("docker compose ran: %+v", *calls)
			}
		})
	}
}

func TestInitDockerPublicRejectsPortsCaddyHolds(t *testing.T) {
	for _, flag := range []string{"--https-port", "--recovery-port", "--pg-port"} {
		for _, port := range []string{"80", "443"} {
			fakeCompose(t, "")
			var stdout, stderr bytes.Buffer
			args := []string{"init", "--public", "--domain", "example.com", "--config", filepath.Join(t.TempDir(), "config.json"), flag, port}
			if code := run(args, &stdout, &stderr, noEnv); code != 1 {
				t.Fatalf("%s %s: exit %d stderr %s", flag, port, code, stderr.String())
			}
			if !strings.Contains(stderr.String(), flag+" "+port+" is taken by Caddy") {
				t.Fatalf("%s %s: stderr %s", flag, port, stderr.String())
			}
		}
	}
}

func TestValidHostName(t *testing.T) {
	for name, want := range map[string]bool{
		"api.example.com":                        true,
		"a-1.b2.example.com":                     true,
		"xn--bcher-kva.de":                       true,
		"example":                                false,
		"":                                       false,
		"-api.example.com":                       false,
		"api-.example.com":                       false,
		"api..example.com":                       false,
		"API.example.com":                        false, // init lowers the case first
		"192.0.2.1":                              false,
		"api.example.com:80":                     false,
		strings.Repeat("a", 64) + ".example.com": false,
	} {
		if got := validHostName(name); got != want {
			t.Errorf("validHostName(%q) = %v, want %v", name, got, want)
		}
	}
}

// The caddy service runs only in public mode, binds the host's ports through
// host networking, and keeps its certificates in a named volume.
func TestStackComposeCaddyService(t *testing.T) {
	svc := string(regexp.MustCompile(`(?s)\n  caddy:\n.*?(\n\S|\z)`).Find(stackCompose))
	for _, want := range []string{
		"    image: caddy:2\n",
		`    profiles: ["public"]` + "\n",
		"    network_mode: host\n",
		"      - ./Caddyfile:/etc/caddy/Caddyfile:ro\n",
		"      - caddy:/data\n",
		"      - stalwart\n",
	} {
		if !strings.Contains(svc, want) {
			t.Errorf("caddy service lacks %q:\n%s", want, svc)
		}
	}
	if strings.Contains(svc, "ports:") {
		t.Errorf("a host-network service must not list ports:\n%s", svc)
	}
	if !regexp.MustCompile(`(?m)^volumes:\n(  \w+:\n)*  caddy:$`).Match(stackCompose) {
		t.Error("compose.yaml does not declare the caddy volume")
	}
}

// The proxy passes the routes remote clients use and answers 404 for the
// rest, which keeps /metrics, /readyz, and the ingest hook local.
func TestCaddyfileExposesOnlyRemoteRoutes(t *testing.T) {
	got := caddyfile("api.example.com")
	for _, want := range []string{
		"\tadmin off\n",
		"\napi.example.com {\n",
		"\t\tpath /mcp /v1/* /oauth/* /.well-known/* /healthz\n",
		"\t\tnot path /v1/hooks /v1/hooks/*\n",
		"\thandle @remote {\n\t\treverse_proxy 127.0.0.1:8787\n\t}\n",
		"\thandle {\n\t\trespond 404\n\t}\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Caddyfile lacks %q:\n%s", want, got)
		}
	}
	for _, local := range []string{"/metrics", "/readyz", "/v1/hooks/ingest"} {
		if strings.Contains(got, " "+local+" ") || strings.Contains(got, " "+local+"\n") {
			t.Errorf("Caddyfile lets %s through:\n%s", local, got)
		}
	}
	if strings.Count(got, "reverse_proxy") != 1 {
		t.Errorf("more than one proxy route:\n%s", got)
	}
}

func TestLoopbackListenAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:8787":    "127.0.0.1:8787",
		"http://127.0.0.1:9000/":   "127.0.0.1:9000",
		"http://localhost:9000":    "localhost:9000",
		"http://[::1]:9000":        "[::1]:9000",
		"http://127.0.0.2:00090":   "127.0.0.2:90",
		"https://127.0.0.1:9000":   "",
		"http://127.0.0.1":         "",
		"http://10.0.0.5:9000":     "",
		"http://api.example.com:1": "",
		"http://127.0.0.1:0":       "",
		"http://127.0.0.1:99999":   "",
		"http://127.0.0.1:+90":     "",
		"http://127.0.0.1:9000/x":  "",
		"http://a@127.0.0.1:9000":  "",
		"http://127.0.0.1:9000?x":  "",
		"http://[::1%25lo]:9000":   "",
		"":                         "",
	} {
		got, ok := loopbackListenAddr(raw)
		if got != want || ok != (want != "") {
			t.Errorf("loopbackListenAddr(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
}

func TestCaddyfileFollowsTheUpstream(t *testing.T) {
	if caddyfile("api.example.com") != caddyfileFor("api.example.com", "127.0.0.1:8787") {
		t.Error("caddyfile is not the default upstream")
	}
	got := caddyfileFor("api.example.com", "127.0.0.1:9000")
	if !strings.Contains(got, "\t\treverse_proxy 127.0.0.1:9000\n") || strings.Contains(got, "8787") {
		t.Errorf("Caddyfile:\n%s", got)
	}
}

func TestInitPublicCaddyFollowsAPIURL(t *testing.T) {
	for _, tc := range []struct {
		apiURL, upstream string
		note             bool
	}{
		{"http://127.0.0.1:9100", "127.0.0.1:9100", false},
		{"", "127.0.0.1:8787", false},
		{"https://127.0.0.1:9100", "127.0.0.1:8787", true},
		{"http://10.0.0.5:9100", "127.0.0.1:8787", true},
		{"http://127.0.0.1", "127.0.0.1:8787", true},
	} {
		recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
		https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
		fakeCompose(t, "")
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		extra := []string{"--public", "--api-host", "api.example.com"}
		if tc.apiURL != "" {
			extra = append(extra, "--api-url", tc.apiURL)
		}
		var stdout, stderr bytes.Buffer
		if code := run(dockerInitArgs(cfgPath, recovery, https, extra...), &stdout, &stderr, noEnv); code != 0 {
			t.Fatalf("%s: exit %d stderr %s", tc.apiURL, code, stderr.String())
		}
		caddy, err := os.ReadFile(filepath.Join(dir, "stack", "Caddyfile"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(caddy), "reverse_proxy "+tc.upstream+"\n") {
			t.Errorf("%s: Caddyfile:\n%s", tc.apiURL, caddy)
		}
		if got := strings.Contains(stderr.String(), "Caddy proxies to 127.0.0.1:8787 and inbaid must listen there"); got != tc.note {
			t.Errorf("%s: note %v, stderr %q", tc.apiURL, got, stderr.String())
		}
	}
}

// publicRerun runs init --public against a stack dir that holds prev as its
// Caddyfile (none when prev is empty) and returns the Compose calls, stderr,
// and the exit code. fail makes a restart call fail.
func publicRerun(t *testing.T, prev string, fail bool, extra ...string) ([]composeCall, string, int) {
	t.Helper()
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	calls := fakeCompose(t, "")
	if fail {
		inner := runCompose
		runCompose = func(ctx context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error) {
			if slices.Contains(args, "restart") {
				_, _ = inner(ctx, dir, env, out, args...)
				return []byte("no such service"), errors.New("exit status 1")
			}
			return inner(ctx, dir, env, out, args...)
		}
	}
	dir := t.TempDir()
	if prev != "" {
		if err := os.MkdirAll(filepath.Join(dir, "stack"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stack", "Caddyfile"), []byte(prev), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := dockerInitArgs(filepath.Join(dir, "config.json"), recovery, https, append([]string{"--public"}, extra...)...)
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, noEnv)
	return *calls, stderr.String(), code
}

func restartCalls(calls []composeCall) (n, last int) {
	for i, c := range calls {
		if slices.Contains(c.args, "restart") {
			n++
			last = i
		}
	}
	return n, last
}

func TestInitPublicRestartsCaddyOnlyWhenTheCaddyfileChanges(t *testing.T) {
	same := caddyfileFor("api.example.com", "127.0.0.1:8787")
	t.Run("first run", func(t *testing.T) {
		calls, errOut, code := publicRerun(t, "", false)
		if n, _ := restartCalls(calls); code != 0 || n != 0 || strings.Contains(errOut, "Restarting Caddy") {
			t.Fatalf("code %d restarts %d stderr %s", code, n, errOut)
		}
	})
	t.Run("unchanged", func(t *testing.T) {
		calls, _, code := publicRerun(t, same, false)
		if n, _ := restartCalls(calls); code != 0 || n != 0 {
			t.Fatalf("code %d restarts %d", code, n)
		}
	})
	for name, extra := range map[string][]string{
		"changed upstream": {"--api-url", "http://127.0.0.1:9100"},
		"changed api host": {"--api-host", "mcp.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			calls, errOut, code := publicRerun(t, same, false, extra...)
			n, last := restartCalls(calls)
			if code != 0 || n != 1 || last != len(calls)-1 {
				t.Fatalf("code %d restarts %d at %d of %d calls", code, n, last, len(calls))
			}
			got := strings.Join(calls[last].args, " ")
			if got != "-f compose.yaml restart caddy" || calls[last].dir == "" {
				t.Fatalf("restart call %q in %q", got, calls[last].dir)
			}
			if !strings.Contains(errOut, "Restarting Caddy to read the new Caddyfile...") {
				t.Fatalf("stderr %s", errOut)
			}
			for i := 0; i < last; i++ {
				if slices.Contains(calls[i].args, "up") {
					return
				}
			}
			t.Fatal("no up call before the restart")
		})
	}
	t.Run("restart fails", func(t *testing.T) {
		_, errOut, code := publicRerun(t, same, true, "--api-url", "http://127.0.0.1:9100")
		if code != 0 || !strings.Contains(errOut, "Warning: Caddy was not restarted") || !strings.Contains(errOut, "docker compose -f compose.yaml restart caddy") {
			t.Fatalf("code %d stderr %s", code, errOut)
		}
	})
}
