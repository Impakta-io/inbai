// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/config"
)

const refusal = "init: this host is a public install; add --public to keep it, or --local to switch it back to a local trial.\nNothing was written or changed.\n"

// initOut runs a Docker-mode init against fakes and returns stdout and stderr apart.
func initOut(t *testing.T, cfgPath string, extra ...string) (code int, stdout, stderr string) {
	t.Helper()
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	var out, errOut bytes.Buffer
	code = run(dockerInitArgs(cfgPath, recovery, https, extra...), &out, &errOut, noEnv)
	return code, out.String(), errOut.String()
}

// stackSnapshot is every file init writes, by path, so a test can see that a
// refused run changed none of them.
func stackSnapshot(t *testing.T, cfgPath string) map[string]string {
	t.Helper()
	got := map[string]string{}
	root := filepath.Dir(cfgPath)
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		got[path] = string(raw) + info.ModTime().String()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// publicHost runs init --public with a Caddy container left running, as on a
// real public host, and returns the config path and the stack directory.
func publicHost(t *testing.T, st *caddyStack) (cfgPath, stack string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath = filepath.Join(dir, "config.json")
	if code, out, errOut := initOut(t, cfgPath, "--public"); code != 0 {
		t.Fatalf("public init exit %d: %s%s", code, out, errOut)
	}
	st.present = true
	return cfgPath, filepath.Join(dir, "stack")
}

func TestInitWithoutPublicOnAPublicHostIsRefused(t *testing.T) {
	for _, extra := range [][]string{nil, {"--json"}} {
		t.Run(strings.Join(append([]string{"plain"}, extra...), " "), func(t *testing.T) {
			st := &caddyStack{}
			calls := fakeCaddy(t, st)
			cfgPath, _ := publicHost(t, st)
			before := stackSnapshot(t, cfgPath)
			n := len(*calls)

			code, stdout, stderr := initOut(t, cfgPath, extra...)
			if code != 2 || stdout != "" || stderr != refusal {
				t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
			}
			if len(*calls) != n {
				t.Fatalf("a refused init ran docker compose: %+v", (*calls)[n:])
			}
			after := stackSnapshot(t, cfgPath)
			if len(after) != len(before) {
				t.Fatalf("files before %d, after %d", len(before), len(after))
			}
			for path, was := range before {
				if after[path] != was {
					t.Fatalf("a refused init changed %s", path)
				}
			}
		})
	}
}

func TestInitLocalSwitchesAPublicHostBack(t *testing.T) {
	st := &caddyStack{}
	calls := fakeCaddy(t, st)
	cfgPath, stack := publicHost(t, st)
	if cfg, _ := readConfig(cfgPath); cfg.PublicURL != "https://api.example.com" {
		t.Fatalf("public init wrote publicUrl %q", cfg.PublicURL)
	}
	f := &fakeRun{}
	useServiceHost(t, fakeServiceHostValue("linux", f))

	code, stdout, stderr := initOut(t, cfgPath, "--local")
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	env := filepath.Join(stack, ".env")
	if got := readEnvValue(env, "COMPOSE_PROFILES"); got != "" {
		t.Errorf("COMPOSE_PROFILES=%q", got)
	}
	if got := readEnvValue(env, "SMTP_BIND"); got != "127.0.0.1:2525" {
		t.Errorf("SMTP_BIND=%q", got)
	}
	if len(caddyCalls(*calls, "rm")) != 1 || st.present {
		t.Fatalf("Caddy not removed: %+v", *calls)
	}
	if _, err := os.Stat(filepath.Join(stack, "Caddyfile")); err != nil {
		t.Fatalf("Caddyfile removed: %v", err)
	}
	cfg, err := readConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicURL != "" {
		t.Errorf("publicUrl %q kept", cfg.PublicURL)
	}
	if len(f.calls) != 0 {
		t.Errorf("--local ran service commands: %v", f.calls)
	}
	for _, want := range []string{
		"This host is a local trial again:\n",
		"  Stalwart's SMTP port is on 127.0.0.1:2525 again, so mail from outside no longer arrives.\n",
		"  The Caddy container is removed, so ports 80 and 443 are free.\n",
		"  publicUrl https://api.example.com is removed from config.json.\n",
		"  If init --public installed inbaid as a systemd service, it stays installed. Restart it with sudo systemctl restart inbaid so it reads the new config, or remove it with: inbai service uninstall\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	for _, unwanted := range []string{"MCP URL", "https://api.example.com/v1/register", "Do next", "inbaid serve", "This setup is local"} {
		if strings.Contains(stdout, unwanted) {
			t.Errorf("stdout has %q:\n%s", unwanted, stdout)
		}
	}
	// The local summary comes first and what --local changed ends the output.
	assertInOrder(t, stdout, "\ninbAI is set up for example.com on this computer.\n", "\nServer\n", "\nThis host is a local trial again:\n")
	if !strings.HasSuffix(stdout, "inbai service uninstall\n") {
		t.Errorf("stdout does not end with what --local changed:\n%s", stdout)
	}

	// The host is local now, so a plain rerun is a normal local init.
	code, stdout, stderr = initOut(t, cfgPath)
	if code != 0 || strings.Contains(stdout, "local trial again") {
		t.Fatalf("plain rerun after --local: exit %d stdout %s stderr %s", code, stdout, stderr)
	}
}

func TestInitLocalJSONReportsTheSwitch(t *testing.T) {
	st := &caddyStack{}
	fakeCaddy(t, st)
	cfgPath, _ := publicHost(t, st)

	code, stdout, stderr := initOut(t, cfgPath, "--local", "--json")
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	var payload struct {
		PublicURL       *string `json:"publicUrl"`
		SwitchedToLocal struct {
			SMTPBind  string `json:"smtpBind"`
			Caddy     string `json:"caddy"`
			PublicURL struct {
				Value   string `json:"value"`
				Cleared bool   `json:"cleared"`
				Detail  string `json:"detail"`
			} `json:"publicUrl"`
			Service struct {
				Removed bool   `json:"removed"`
				Detail  string `json:"detail"`
			} `json:"service"`
		} `json:"switchedToLocal"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("json %q: %v", stdout, err)
	}
	s := payload.SwitchedToLocal
	if s.SMTPBind != "127.0.0.1:2525" || s.Caddy != "removed" {
		t.Errorf("switchedToLocal %+v", s)
	}
	if s.PublicURL.Value != "https://api.example.com" || !s.PublicURL.Cleared {
		t.Errorf("publicUrl %+v", s.PublicURL)
	}
	if s.Service.Removed || !strings.Contains(s.Service.Detail, "inbai service uninstall") {
		t.Errorf("service %+v", s.Service)
	}
	if payload.PublicURL != nil {
		t.Errorf("payload still has publicUrl %q", *payload.PublicURL)
	}
	if strings.Contains(stdout, "local trial again") {
		t.Errorf("--json printed the prose notice: %s", stdout)
	}
}

func TestInitLocalKeepsAPublicURLSetByHand(t *testing.T) {
	st := &caddyStack{}
	fakeCaddy(t, st)
	cfgPath, _ := publicHost(t, st)
	stored, err := readStoredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	stored.PublicURL = "https://own-proxy.example.com"
	writeStored(t, cfgPath, stored)

	// The stack's .env still has the public profile, so this is a public host.
	if code, stdout, stderr := initOut(t, cfgPath); code != 2 || stderr != refusal {
		t.Fatalf("plain rerun: exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr := initOut(t, cfgPath, "--local")
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr)
	}
	cfg, _ := readConfig(cfgPath)
	if cfg.PublicURL != "https://own-proxy.example.com" {
		t.Fatalf("publicUrl %q", cfg.PublicURL)
	}
	want := "  publicUrl https://own-proxy.example.com stays in config.json: init --public did not write it.\n"
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout lacks %q:\n%s", want, stdout)
	}
}

func TestInitLocalAndPublicTogetherIsAUsageError(t *testing.T) {
	calls := fakeCompose(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	code, stdout, stderr := initOut(t, cfgPath, "--local", "--public")
	if code != 2 || stdout != "" || stderr != "init: give --public or --local, not both\n" {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if len(*calls) != 0 {
		t.Fatalf("docker compose ran: %+v", *calls)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("config written: %v", err)
	}
}

func TestInitLocalOnANeverPublicHostIsANormalInit(t *testing.T) {
	st := &caddyStack{}
	calls := fakeCaddy(t, st)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	for _, extra := range [][]string{{"--local"}, {"--local"}, {"--local", "--json"}} {
		code, stdout, stderr := initOut(t, cfgPath, extra...)
		if code != 0 {
			t.Fatalf("%v: exit %d stderr %s", extra, code, stderr)
		}
		if strings.Contains(stdout, "local trial again") || strings.Contains(stdout, "switchedToLocal") {
			t.Fatalf("%v: a local host reported a switch:\n%s", extra, stdout)
		}
	}
	if len(caddyCalls(*calls, "rm")) != 0 {
		t.Fatal("rm ran with no Caddy container")
	}
	stack := filepath.Join(filepath.Dir(cfgPath), "stack")
	if got := readEnvValue(filepath.Join(stack, ".env"), "SMTP_BIND"); got != "127.0.0.1:2525" {
		t.Fatalf("SMTP_BIND=%q", got)
	}
}

func TestInitLocalInExternalModeIsAUsageError(t *testing.T) {
	env := func(key string) string {
		if key == recoveryPasswordEnv {
			return "recovery-secret"
		}
		return ""
	}
	for name, extra := range map[string][]string{
		"no-docker":         {"--no-docker"},
		"url":               {"--url", "http://127.0.0.1:1"},
		"recovery password": nil,
	} {
		t.Run(name, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			args := append([]string{"init", "--domain", "example.com", "--config", cfgPath, "--local"}, extra...)
			var stdout, stderr bytes.Buffer
			code := run(args, &stdout, &stderr, env)
			want := "init: --local needs Docker mode, without --url, --no-docker or INBAI_RECOVERY_PASSWORD\n"
			// The usage error is the last line: init may say first which mode it runs in.
			if code != 2 || stdout.String() != "" || !strings.HasSuffix(stderr.String(), want) {
				t.Fatalf("exit %d stdout %q stderr %q", code, stdout.String(), stderr.String())
			}
			if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
				t.Fatalf("config written: %v", err)
			}
		})
	}
}

// An install made before init used Caddy has no public profile and no
// publicUrl. Its .env publishes SMTP on every interface.
func TestInitRecognisesAPublicInstallOlderThanCaddy(t *testing.T) {
	st := &caddyStack{}
	calls := fakeCaddy(t, st)
	dir := t.TempDir()
	stack := filepath.Join(dir, "stack")
	if err := os.MkdirAll(stack, 0o700); err != nil {
		t.Fatal(err)
	}
	oldEnv := "COMPOSE_PROJECT_NAME=inbai\nPG_PASSWORD=old-pg\nPG_PORT=5433\nSMTP_BIND=25\nHTTPS_BIND=127.0.0.1:8443\nRECOVERY_PORT=8080\nSTALWART_RECOVERY_MODE=0\n"
	if err := os.WriteFile(filepath.Join(stack, ".env"), []byte(oldEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	writeStored(t, cfgPath, storedConfig{File: config.File{
		Domain:        "example.com",
		Hostname:      "mail.example.com",
		APIKey:        "kept-key",
		OperatorToken: "inb_" + strings.Repeat("a", 64),
		StackDir:      stack,
		RetentionDays: 7,
	}, OperatorPassword: "op-secret"})
	before := stackSnapshot(t, cfgPath)

	code, stdout, stderr := initOut(t, cfgPath)
	if code != 2 || stdout != "" || stderr != refusal {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if len(*calls) != 0 {
		t.Fatalf("docker compose ran: %+v", *calls)
	}
	for path, was := range stackSnapshot(t, cfgPath) {
		if before[path] != was {
			t.Fatalf("a refused init changed %s", path)
		}
	}

	code, stdout, stderr = initOut(t, cfgPath, "--local")
	if code != 0 {
		t.Fatalf("--local exit %d stderr %s", code, stderr)
	}
	if got := readEnvValue(filepath.Join(stack, ".env"), "SMTP_BIND"); got != "127.0.0.1:2525" {
		t.Errorf("SMTP_BIND=%q", got)
	}
	for _, want := range []string{"  No Caddy container was running.\n", "  config.json has no publicUrl.\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
}

func TestInitWrotePublicURL(t *testing.T) {
	stack := t.TempDir()
	if initWrotePublicURL("https://api.example.com", stack) {
		t.Fatal("matched without a Caddyfile")
	}
	if err := os.WriteFile(filepath.Join(stack, "Caddyfile"), []byte(caddyfile("api.example.com")), 0o644); err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]bool{
		"https://api.example.com":       true,
		"https://API.example.com/":      true,
		"https://own-proxy.example.com": false,
		"http://api.example.com":        false,
		"https://api.example.com/v1":    false,
		"":                              false,
	} {
		if got := initWrotePublicURL(url, stack); got != want {
			t.Errorf("initWrotePublicURL(%q) = %v, want %v", url, got, want)
		}
	}
}
