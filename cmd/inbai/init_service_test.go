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
)

// serviceInit runs init in Docker mode with the service host h, and returns the exit code and
// the output. extra are more init flags. The API URL is a local test server, so the health
// wait has something to ask. stdout is created by the caller so that a fake command can read
// what init had printed when it ran.
func serviceInit(t *testing.T, h serviceHost, stdout *bytes.Buffer, extra ...string) (int, *bytes.Buffer) {
	t.Helper()
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	health := healthServer(t, 0)
	useServiceHost(t, h)
	args := dockerInitArgs(filepath.Join(t.TempDir(), "config.json"), recovery, https, append([]string{"--api-url", health.URL}, extra...)...)
	var stderr bytes.Buffer
	return run(args, stdout, &stderr, noEnv), &stderr
}

func countCalls(f *fakeRun, part string) int {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

func decodePayload(t *testing.T, stdout *bytes.Buffer) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("json %q: %v", stdout.String(), err)
	}
	return payload
}

func TestInitPublicInstallsTheServiceAfterTheOnceOnlyOutput(t *testing.T) {
	orig := firstConnectCode
	firstConnectCode = func(context.Context, string) (string, bool, error) { return "CODE-ONCE", true, nil }
	t.Cleanup(func() { firstConnectCode = orig })

	stdout := &bytes.Buffer{}
	f := &fakeRun{}
	var before string
	f.onCall = func(call string) {
		if before == "" && strings.Contains(call, "daemon-reload") {
			before = stdout.String()
		}
	}
	h := fakeServiceHostValue("linux", f)
	h.euid = func() int { return 0 }
	code, stderr := serviceInit(t, h, stdout, "--public")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if n := countCalls(f, "enable --now inbaid"); n != 1 {
		t.Fatalf("the service was installed %d times: %v", n, f.calls)
	}
	for _, want := range []string{"Connect code, shown once: CODE-ONCE", "Wrote ", "MCP connector URL"} {
		if !strings.Contains(before, want) {
			t.Errorf("before the service step, init had not printed %q:\n%s", want, before)
		}
	}
	out := stdout.String()
	if !strings.Contains(out, "inbaid runs as the systemd service inbaid and starts at boot.\n") {
		t.Fatalf("stdout:\n%s", out)
	}
	if strings.Contains(out, "Start the server with: inbaid serve") {
		t.Fatalf("init still says to start inbaid by hand:\n%s", out)
	}
	if !strings.Contains(out, "Stop the stack with:") {
		t.Fatalf("stdout:\n%s", out)
	}
}

func TestInitPublicSurvivesAnInstallerError(t *testing.T) {
	cases := []struct {
		name  string
		tweak func(*serviceHost, *fakeRun)
		want  string
	}{
		{"no systemd", func(h *serviceHost, _ *fakeRun) { h.hasSystemd = func() bool { return false } }, "does not run systemd"},
		{"not linux", func(h *serviceHost, _ *fakeRun) { h.goos = "darwin" }, "this host is darwin"},
		{"no sudo", func(h *serviceHost, _ *fakeRun) {
			h.lookPath = func(name string) (string, error) {
				if name == "sudo" {
					return "", errors.New("not found")
				}
				return fakeInbaidPath, nil
			}
		}, "sudo is not installed"},
		{"sudo refused", func(_ *serviceHost, f *fakeRun) {
			f.fail = map[string]error{"sudo install": errors.New("exit status 1")}
		}, "failed: exit status 1"},
		{"no inbaid", func(h *serviceHost, _ *fakeRun) {
			h.isFile = func(p string) bool { return p == fakeConfigPath }
			h.lookPath = func(name string) (string, error) {
				if name == "sudo" {
					return "/usr/bin/sudo", nil
				}
				return "", errors.New("not found")
			}
		}, "inbaid was not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRun{}
			h := fakeServiceHostValue("linux", f)
			tc.tweak(&h, f)
			stdout := &bytes.Buffer{}
			code, stderr := serviceInit(t, h, stdout, "--public")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			out := stdout.String()
			for _, want := range []string{
				"inbaid is not installed as a service: ",
				tc.want,
				"Start the server with: inbaid serve\n",
				"or run: inbai service install\n",
				"Wrote ", "onnect code", "Stop the stack with:",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("stdout lacks %q:\n%s", want, out)
				}
			}
			if n := strings.Count(out, "inbaid is not installed as a service"); n != 1 {
				t.Errorf("the reason is printed %d times", n)
			}
		})
	}
}

func TestInitNeverCallsTheInstallerWhenItShouldNot(t *testing.T) {
	t.Run("--no-service", func(t *testing.T) {
		f := &fakeRun{}
		stdout := &bytes.Buffer{}
		code, stderr := serviceInit(t, fakeServiceHostValue("linux", f), stdout, "--public", "--no-service")
		if code != 0 || len(f.calls) != 0 {
			t.Fatalf("exit %d, ran %v: %s", code, f.calls, stderr.String())
		}
		if !strings.Contains(stdout.String(), "Start the server with: inbaid serve\n") || !strings.Contains(stdout.String(), "--no-service") {
			t.Fatalf("stdout:\n%s", stdout.String())
		}
	})
	t.Run("local init", func(t *testing.T) {
		f := &fakeRun{}
		stdout := &bytes.Buffer{}
		code, stderr := serviceInit(t, fakeServiceHostValue("linux", f), stdout)
		if code != 0 || len(f.calls) != 0 {
			t.Fatalf("exit %d, ran %v: %s", code, f.calls, stderr.String())
		}
		if strings.Contains(stdout.String(), "as a service") || strings.Contains(stdout.String(), "systemd") {
			t.Fatalf("local init mentions the service:\n%s", stdout.String())
		}
	})
	t.Run("external mode", func(t *testing.T) {
		f := &fakeRun{}
		useServiceHost(t, fakeServiceHostValue("linux", f))
		recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
		var stdout, stderr bytes.Buffer
		args := []string{"init", "--url", recovery.URL, "--public", "--domain", "example.com", "--config", filepath.Join(t.TempDir(), "config.json")}
		code := run(args, &stdout, &stderr, func(key string) string {
			if key == recoveryPasswordEnv {
				return "recovery-secret"
			}
			return ""
		})
		if code != 0 || len(f.calls) != 0 {
			t.Fatalf("exit %d, ran %v: %s", code, f.calls, stderr.String())
		}
		if strings.Contains(stdout.String(), "as a service") || strings.Contains(stdout.String(), "systemd") {
			t.Fatalf("external init mentions the service:\n%s", stdout.String())
		}
	})
}

func TestInitPublicJSONReportsTheService(t *testing.T) {
	t.Run("root installs", func(t *testing.T) {
		f := &fakeRun{}
		h := fakeServiceHostValue("linux", f)
		h.euid = func() int { return 0 }
		stdout := &bytes.Buffer{}
		code, stderr := serviceInit(t, h, stdout, "--public", "--json")
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		service, _ := decodePayload(t, stdout)["service"].(map[string]any)
		if service["installed"] != true || !strings.Contains(service["detail"].(string), "starts at boot") {
			t.Fatalf("service %v", service)
		}
		if countCalls(f, "sudo") != 0 {
			t.Fatalf("root used sudo: %v", f.calls)
		}
	})
	t.Run("sudo needs a password", func(t *testing.T) {
		f := &fakeRun{fail: map[string]error{"sudo -n true": errors.New("exit status 1")}}
		stdout := &bytes.Buffer{}
		code, stderr := serviceInit(t, fakeServiceHostValue("linux", f), stdout, "--public", "--json")
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		payload := decodePayload(t, stdout)
		service, _ := payload["service"].(map[string]any)
		if service["installed"] != false || !strings.Contains(service["detail"].(string), "password") {
			t.Fatalf("service %v", service)
		}
		if payload["connectCodeNext"] == nil {
			t.Fatalf("the payload lost the connect code fields: %v", payload)
		}
		if strings.Join(f.calls, "|") != "sudo -n true" {
			t.Fatalf("ran %v", f.calls)
		}
	})
	t.Run("--no-service", func(t *testing.T) {
		f := &fakeRun{}
		stdout := &bytes.Buffer{}
		code, _ := serviceInit(t, fakeServiceHostValue("linux", f), stdout, "--public", "--no-service", "--json")
		service, _ := decodePayload(t, stdout)["service"].(map[string]any)
		if code != 0 || service["installed"] != false || len(f.calls) != 0 {
			t.Fatalf("exit %d, service %v, ran %v", code, service, f.calls)
		}
	})
	t.Run("local init has no service object", func(t *testing.T) {
		f := &fakeRun{}
		stdout := &bytes.Buffer{}
		serviceInit(t, fakeServiceHostValue("linux", f), stdout, "--json")
		if _, has := decodePayload(t, stdout)["service"]; has || len(f.calls) != 0 {
			t.Fatalf("payload %s, ran %v", stdout.String(), f.calls)
		}
	})
}
