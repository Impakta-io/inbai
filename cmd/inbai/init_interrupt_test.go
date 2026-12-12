// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// liveCall is a compose call and whether its context was still live when it ran.
type liveCall struct {
	composeCall
	live bool
}

// recordCompose replaces runCompose. fail, when set, decides the result of each call.
func recordCompose(t *testing.T, fail func(ctx context.Context, env []string, args []string) error) func() []liveCall {
	t.Helper()
	var (
		mu    sync.Mutex
		calls []liveCall
	)
	origRun, origWait := runCompose, waitForURL
	t.Cleanup(func() { runCompose, waitForURL = origRun, origWait })
	runCompose = func(ctx context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, liveCall{composeCall{dir: dir, env: append([]string(nil), env...), args: append([]string(nil), args...), out: out}, ctx.Err() == nil})
		mu.Unlock()
		if fail != nil {
			if err := fail(ctx, env, args); err != nil {
				return []byte("failed"), err
			}
		}
		return []byte("ok"), nil
	}
	return func() []liveCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]liveCall(nil), calls...)
	}
}

func isLeave(c liveCall) bool {
	return containsEnv(c.env, "STALWART_RECOVERY_MODE=0") && strings.Join(c.args, " ") == "-f compose.yaml up -d --force-recreate stalwart"
}

// TestInRecoveryLeavesWithALiveContext cancels init at each step of recovery
// mode. Stalwart must always be switched back with a context that still runs,
// or docker compose would be killed before it recreates the container.
func TestInRecoveryLeavesWithALiveContext(t *testing.T) {
	cases := []struct {
		name string
		// cancelAt is the step that cancels: "up", "wait", or "fn".
		cancelAt string
		wantErr  bool
	}{
		{"during up", "up", true},
		{"while waiting for the recovery API", "wait", true},
		{"during bootstrap", "fn", true},
		{"after bootstrap", "after-fn", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := recordCompose(t, func(ctx context.Context, env []string, _ []string) error {
				if tc.cancelAt == "up" && containsEnv(env, "STALWART_RECOVERY_MODE=1") {
					cancel()
					return ctx.Err()
				}
				return nil
			})
			waitForURL = func(ctx context.Context, rawURL string, _ bool) error {
				if tc.cancelAt == "wait" && strings.Contains(rawURL, "recovery") {
					cancel()
					return ctx.Err()
				}
				return nil
			}
			stack := dockerStack{dir: t.TempDir(), project: "inbai", recoveryURL: "http://recovery", httpsURL: "https://normal", recoveryPassword: "pw"}
			err := stack.inRecovery(ctx, []string{"up", "-d"}, func() error {
				switch tc.cancelAt {
				case "fn":
					cancel()
					return ctx.Err()
				case "after-fn":
					cancel()
				}
				return nil
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, want error %v", err, tc.wantErr)
			}
			got := calls()
			if len(got) != 2 {
				t.Fatalf("want the recovery up and one leave, got %+v", got)
			}
			if !containsEnv(got[0].env, "STALWART_RESTART=no") {
				t.Errorf("recovery mode must not restart by itself: %v", got[0].env)
			}
			leave := got[1]
			if !isLeave(leave) {
				t.Fatalf("second call does not leave recovery mode: %+v", leave)
			}
			if !leave.live {
				t.Fatal("recovery mode was left with a cancelled context")
			}
			if !containsEnv(leave.env, "STALWART_RESTART=unless-stopped") || !containsEnv(leave.env, "STALWART_RECOVERY_ADMIN=") {
				t.Errorf("normal mode env %v", leave.env)
			}
		})
	}
}

// A docker compose up that fails by itself, not cut short, is not followed by a leave.
func TestInRecoveryUpFailureWithoutCancelDoesNotRecreate(t *testing.T) {
	calls := recordCompose(t, func(context.Context, []string, []string) error { return errors.New("port is already allocated") })
	stack := dockerStack{dir: t.TempDir(), recoveryURL: "http://recovery", httpsURL: "https://normal", recoveryPassword: "pw"}
	err := stack.inRecovery(context.Background(), []string{"up", "-d"}, func() error { return nil })
	if err == nil || errors.Is(err, errStillInRecovery) {
		t.Fatalf("err %v", err)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls %+v", got)
	}
}

func TestInitSaysWhenStalwartMayStillBeInRecovery(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	recordCompose(t, func(_ context.Context, env []string, args []string) error {
		if containsEnv(env, "STALWART_RECOVERY_MODE=0") {
			return errors.New("exit status 1")
		}
		return nil
	})
	waitForURL = func(context.Context, string, bool) error { return nil }
	var stdout, stderr bytes.Buffer
	code := run(dockerInitArgs(filepath.Join(t.TempDir(), "config.json"), recovery, https), &stdout, &stderr, noEnv)
	if code != 1 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), errStillInRecovery.Error()) {
		t.Fatalf("stderr does not say Stalwart may be in recovery mode: %s", stderr.String())
	}
}

// TestInitSignalLeavesRecoveryMode sends a real signal while init waits for the
// recovery API. Without a handler the signal kills the test binary.
func TestInitSignalLeavesRecoveryMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot send itself SIGINT or SIGTERM on Windows")
	}
	cases := []struct {
		sig  os.Signal
		code int
		name string
	}{
		{os.Interrupt, 130, "SIGINT"},
		{syscall.SIGTERM, 143, "SIGTERM"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
			https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
			calls := recordCompose(t, nil)
			waitForURL = func(ctx context.Context, rawURL string, _ bool) error {
				if !strings.HasPrefix(rawURL, recovery.URL) {
					return nil
				}
				self, err := os.FindProcess(os.Getpid())
				if err != nil {
					return err
				}
				if err := self.Signal(tc.sig); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Second):
					t.Error("the signal did not cancel init")
					return errors.New("not cancelled")
				}
			}
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			var stdout, stderr bytes.Buffer
			code := run(dockerInitArgs(cfgPath, recovery, https), &stdout, &stderr, noEnv)
			if code != tc.code {
				t.Fatalf("exit %d, want %d; stderr %s", code, tc.code, stderr.String())
			}
			got := calls()
			last := got[len(got)-1]
			if !isLeave(last) || !last.live {
				t.Fatalf("init did not leave recovery mode with a live context: %+v", got)
			}
			for _, want := range []string{
				"Switching Stalwart out of recovery mode...",
				"init: stopped by " + tc.name + " before setup finished.",
				"Stalwart was not left in recovery mode. Run inbai init again to finish.",
			} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
				}
			}
			if _, err := os.Stat(cfgPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("an interrupted init wrote %s: %v", cfgPath, err)
			}
		})
	}
}

func TestInitSignalWhenLeavingFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot send itself SIGINT on Windows")
	}
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	recordCompose(t, func(_ context.Context, env []string, _ []string) error {
		if containsEnv(env, "STALWART_RECOVERY_MODE=0") {
			return errors.New("exit status 1")
		}
		return nil
	})
	waitForURL = func(ctx context.Context, rawURL string, _ bool) error {
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			return err
		}
		if err := self.Signal(os.Interrupt); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	var stdout, stderr bytes.Buffer
	code := run(dockerInitArgs(filepath.Join(t.TempDir(), "config.json"), recovery, https), &stdout, &stderr, noEnv)
	if code != 130 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), errStillInRecovery.Error()) || strings.Contains(stderr.String(), "was not left in recovery mode") {
		t.Fatalf("stderr %s", stderr.String())
	}
}

func TestDoctorSaysToRerunInitWhenStalwartDoesNotAnswer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "https://" + ln.Addr().String()
	_ = ln.Close()
	for name, stackDir := range map[string]string{"docker": t.TempDir(), "external": ""} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			raw, err := json.Marshal(map[string]string{"domain": "example.com", "stalwartUrl": closed, "apiKey": "k", "stackDir": stackDir})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := run([]string{"doctor", "--config", path}, &stdout, &stderr, noEnv); code != 1 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			hinted := strings.Contains(stderr.String(), "run inbai init again") &&
				strings.Contains(stderr.String(), filepath.Join(stackDir, "compose.yaml"))
			if hinted != (stackDir != "") {
				t.Fatalf("hint %v for %s:\n%s", hinted, name, stderr.String())
			}
		})
	}
}
