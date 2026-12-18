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

// useConnectCodes replaces the connect code store with one that makes code on its first call
// and then says a code exists. It returns a counter of calls.
func useConnectCodes(t *testing.T, code string) *int {
	t.Helper()
	orig := firstConnectCode
	t.Cleanup(func() { firstConnectCode = orig })
	calls := 0
	firstConnectCode = func(context.Context, string) (string, bool, error) {
		calls++
		if calls == 1 {
			return code, true, nil
		}
		return "", false, nil
	}
	return &calls
}

func TestInitPublicMakesTheConnectCodeAfterTheServiceStep(t *testing.T) {
	codes := useConnectCodes(t, "MADE-UP-CODE-0001")
	stdout := &bytes.Buffer{}
	f := &fakeRun{}
	var printed string
	codesBefore := -1
	f.onCall = func(call string) {
		if codesBefore < 0 && strings.Contains(call, "daemon-reload") {
			printed, codesBefore = stdout.String(), *codes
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
	if codesBefore != 0 || printed != "" {
		t.Fatalf("before the service step init had made %d codes and printed:\n%s", codesBefore, printed)
	}
	out := stdout.String()
	if n := strings.Count(out, "MADE-UP-CODE-0001"); n != 1 {
		t.Fatalf("the code is printed %d times:\n%s", n, out)
	}
	if !strings.Contains(out, "  Connect code, shown once: MADE-UP-CODE-0001\n") {
		t.Fatalf("stdout:\n%s", out)
	}
	if !strings.Contains(out, "  inbaid: systemd service inbaid, healthy, starts at boot\n") {
		t.Fatalf("stdout:\n%s", out)
	}
	if strings.Contains(out, "Start the server") || strings.Contains(out, "inbaid serve") {
		t.Fatalf("init still says to start inbaid by hand:\n%s", out)
	}
	assertInOrder(t, out, "\ninbAI is installed for example.com.\n", "\nSave now\n", "\nConnect agents\n", "\nDo next\n", "\nRequired DNS records\n", "\nServer\n")
	if strings.Contains(out, "Connect code: already set") {
		t.Fatalf("a new code is also called already set:\n%s", out)
	}
}

func TestInitPublicJSONMakesTheConnectCodeAfterTheServiceStep(t *testing.T) {
	codes := useConnectCodes(t, "MADE-UP-CODE-0006")
	codesBefore := -1
	f := &fakeRun{}
	f.onCall = func(call string) {
		if codesBefore < 0 && strings.Contains(call, "daemon-reload") {
			codesBefore = *codes
		}
	}
	h := fakeServiceHostValue("linux", f)
	h.euid = func() int { return 0 }
	stdout := &bytes.Buffer{}
	code, stderr := serviceInit(t, h, stdout, "--public", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if codesBefore != 0 || *codes != 1 {
		t.Fatalf("codes made before the service step %d, in all %d", codesBefore, *codes)
	}
	if got := decodePayload(t, stdout)["connectCode"]; got != "MADE-UP-CODE-0006" {
		t.Fatalf("connectCode %v", got)
	}
}

// assertInOrder fails unless each of parts is in out, each after the one before it.
func assertInOrder(t *testing.T, out string, parts ...string) {
	t.Helper()
	at := 0
	for _, part := range parts {
		i := strings.Index(out[at:], part)
		if i < 0 {
			t.Fatalf("stdout lacks %q after byte %d:\n%s", part, at, out)
		}
		at += i + len(part)
	}
}

// serviceStepKilled stands for a process that Ctrl-C kills during the service step.
type serviceStepKilled struct{}

func TestInitPublicInterruptedInTheServiceStepMakesNoCode(t *testing.T) {
	codes := useConnectCodes(t, "MADE-UP-CODE-0002")
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	health := healthServer(t, 0)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	args := dockerInitArgs(cfgPath, recovery, https, "--api-url", health.URL, "--public")

	f := &fakeRun{onCall: func(call string) {
		if strings.Contains(call, "daemon-reload") {
			panic(serviceStepKilled{})
		}
	}}
	h := fakeServiceHostValue("linux", f)
	h.euid = func() int { return 0 }
	useServiceHost(t, h)
	var stdout, stderr bytes.Buffer
	func() {
		defer func() {
			if r := recover(); r != (serviceStepKilled{}) {
				t.Fatalf("recovered %v", r)
			}
		}()
		run(args, &stdout, &stderr, noEnv)
	}()
	if *codes != 0 || stdout.Len() != 0 {
		t.Fatalf("killed in the service step, init made %d codes and printed:\n%s", *codes, stdout.String())
	}

	useServiceHost(t, fakeServiceHostValue("linux", &fakeRun{}))
	stdout.Reset()
	stderr.Reset()
	if code := run(args, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if *codes != 1 || strings.Count(stdout.String(), "Connect code, shown once: MADE-UP-CODE-0002\n") != 1 {
		t.Fatalf("the run after the interrupted one made %d codes:\n%s", *codes, stdout.String())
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
			useConnectCodes(t, "MADE-UP-CODE-0003")
			f := &fakeRun{}
			h := fakeServiceHostValue("linux", f)
			tc.tweak(&h, f)
			stdout := &bytes.Buffer{}
			code, stderr := serviceInit(t, h, stdout, "--public")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			out := stdout.String()
			assertNotInstalled(t, out, tc.want)
		})
	}
}

// assertNotInstalled checks the summary of a public init whose service step did not install
// inbaid for reason.
func assertNotInstalled(t *testing.T, out, reason string) {
	t.Helper()
	for _, want := range []string{
		"  inbaid: not installed as a service: ",
		reason,
		". Start the server. Run inbai service install, or run inbaid serve --addr 127.0.0.1:",
		" and leave it running.\n",
		"        Stop with: docker compose -f ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "not installed as a service"); n != 1 {
		t.Errorf("the reason is printed %d times", n)
	}
	if n := strings.Count(out, "MADE-UP-CODE-"); n != 1 {
		t.Errorf("the connect code is printed %d times:\n%s", n, out)
	}
	assertInOrder(t, out, "\nSave now\n", "  1. Publish the required DNS records", "  2. Open inbound TCP ports 25, 80 and 443.\n", "  3. Start the server.", "  4. Run: inbai doctor --wait 30m\n")
}

func TestInitNeverCallsTheInstallerWhenItShouldNot(t *testing.T) {
	t.Run("--no-service", func(t *testing.T) {
		useConnectCodes(t, "MADE-UP-CODE-0004")
		f := &fakeRun{}
		stdout := &bytes.Buffer{}
		code, stderr := serviceInit(t, fakeServiceHostValue("linux", f), stdout, "--public", "--no-service")
		if code != 0 || len(f.calls) != 0 {
			t.Fatalf("exit %d, ran %v: %s", code, f.calls, stderr.String())
		}
		assertNotInstalled(t, stdout.String(), "--no-service was given")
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
		if code != 2 || len(f.calls) != 0 {
			t.Fatalf("exit %d, ran %v: %s", code, f.calls, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--public needs Docker mode") || stdout.Len() != 0 {
			t.Fatalf("stdout %q stderr %q", stdout.String(), stderr.String())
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
