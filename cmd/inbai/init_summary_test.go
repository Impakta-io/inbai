// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// localInit runs a local Docker-mode init with the config at cfgPath. extra are more flags.
func localInit(t *testing.T, cfgPath string, extra ...string) (int, string, string) {
	t.Helper()
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	fakeCompose(t, "")
	var stdout, stderr bytes.Buffer
	code := run(dockerInitArgs(cfgPath, recovery, https, extra...), &stdout, &stderr, noEnv)
	return code, stdout.String(), stderr.String()
}

func TestInitLocalPrintsTheSummary(t *testing.T) {
	useConnectCodes(t, "MADE-UP-CODE-0010")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	code, stdout, stderr := localInit(t, cfgPath)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	stack := filepath.Join(filepath.Dir(cfgPath), "stack")
	want := `
inbAI is set up for example.com on this computer.

Save now
  Connect code, shown once: MADE-UP-CODE-0010
  An agent registers with it at POST http://127.0.0.1:8787/v1/register. inbai connect-code rotate makes a new one.

Do next
  1. Start the server and leave it running: inbaid serve
  2. In a second terminal, create an inbox: inbai inbox create alice
  3. Send a test message: inbai message send --from alice@example.com --to alice@example.com --subject hello --body hello
  4. Read it: inbai message list alice@example.com

Server
  Config: ` + cfgPath + ` (operator token and password)
  Stack:  ` + stack + `
          Stop with: docker compose -f "` + filepath.Join(stack, "compose.yaml") + `" down
  Local API (this host only): http://127.0.0.1:8787
  Operator login: operator@example.com
  Retention: 30 days

This setup is local: it cannot send to or receive from other mail servers. For a real mail server see https://github.com/keystonelabs-hub/inbai/blob/main/docs/guides/public-host.md or run inbai init --public.
`
	if stdout != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", stdout, want)
	}

	// A second run finds the code and does not show it again.
	code, stdout, stderr = localInit(t, cfgPath)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if strings.Contains(stdout, "Save now") || strings.Contains(stdout, "MADE-UP-CODE-0010") || strings.Contains(stdout, "make a connect code") {
		t.Fatalf("rerun stdout:\n%s", stdout)
	}
	assertInOrder(t, stdout, "\nConnect agents\n", "  Register URL: http://127.0.0.1:8787/v1/register\n",
		"  Connect code: already set, not shown again. inbai connect-code rotate replaces it.\n",
		"\nDo next\n", "  4. Read it: inbai message list alice@example.com\n", "\nServer\n")
}

func TestInitLocalSaysHowToMakeACodeWhenItCannot(t *testing.T) {
	code, stdout, stderr := localInit(t, filepath.Join(t.TempDir(), "config.json"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	assertInOrder(t, stdout, "\nConnect agents\n",
		"  No connect code yet: the inbAI database could not be reached: no database in this test.\n",
		"\nDo next\n", "  4. Read it: ", "  5. After inbaid starts, make a connect code: inbai connect-code rotate\n", "\nServer\n")
	if strings.Contains(stdout, "Save now") {
		t.Fatalf("stdout:\n%s", stdout)
	}
}

func TestInitLocalStartsTheServerWhereTheAPIURLPoints(t *testing.T) {
	useConnectCodes(t, "MADE-UP-CODE-0011")
	code, stdout, stderr := localInit(t, filepath.Join(t.TempDir(), "config.json"), "--api-url", "http://127.0.0.1:9797")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{
		"  1. Start the server and leave it running: inbaid serve --addr 127.0.0.1:9797\n",
		"POST http://127.0.0.1:9797/v1/register.",
		"  Local API (this host only): http://127.0.0.1:9797\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
}

// TestInitPrintsTheCodeEvenWhenStoppedWhileMakingIt sends SIGINT to the test process while
// init makes the connect code. Init holds the signal, so the code it made is printed.
func TestInitPrintsTheCodeEvenWhenStoppedWhileMakingIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot send itself SIGINT on Windows")
	}
	orig := firstConnectCode
	t.Cleanup(func() { firstConnectCode = orig })
	firstConnectCode = func(context.Context, string) (string, bool, error) {
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			err = self.Signal(os.Interrupt)
		}
		if err != nil {
			t.Error(err)
		}
		time.Sleep(100 * time.Millisecond)
		return "MADE-UP-CODE-0012", true, nil
	}
	code, stdout, stderr := localInit(t, filepath.Join(t.TempDir(), "config.json"))
	if code != 0 || !strings.Contains(stdout, "Connect code, shown once: MADE-UP-CODE-0012\n") {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
}
