// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// caddyCompose wraps fakeCompose. A caddy container "exists" while present is
// true: "ps -q caddy" prints an id, and "rm" removes it unless rmErr is set.
type caddyStack struct {
	present bool
	rmErr   error
	psErr   error
}

func fakeCaddy(t *testing.T, st *caddyStack) *[]composeCall {
	t.Helper()
	calls := fakeCompose(t, "")
	inner := runCompose
	runCompose = func(ctx context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error) {
		if slices.Contains(args, "caddy") {
			*calls = append(*calls, composeCall{dir: dir, env: env, args: append([]string(nil), args...), out: out})
			switch {
			case slices.Contains(args, "ps"):
				if st.psErr != nil {
					return nil, st.psErr
				}
				if st.present {
					return []byte("abc123\n"), nil
				}
				return nil, nil
			case slices.Contains(args, "rm"):
				if st.rmErr != nil {
					return []byte("boom"), st.rmErr
				}
				st.present = false
				return nil, nil
			}
		}
		return inner(ctx, dir, env, out, args...)
	}
	return calls
}

func caddyCalls(calls []composeCall, verb string) []composeCall {
	var got []composeCall
	for _, c := range calls {
		if slices.Contains(c.args, "caddy") && slices.Contains(c.args, verb) {
			got = append(got, c)
		}
	}
	return got
}

func runInit(t *testing.T, cfgPath string, extra ...string) (int, string) {
	t.Helper()
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, func(string) int { return http.StatusOK }, nil)
	var stdout, stderr bytes.Buffer
	code := run(dockerInitArgs(cfgPath, recovery, https, extra...), &stdout, &stderr, noEnv)
	return code, stdout.String() + stderr.String()
}

func TestInitLocalAfterPublicRemovesCaddy(t *testing.T) {
	st := &caddyStack{}
	calls := fakeCaddy(t, st)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	st.present = true // what --public leaves running
	if code, out := runInit(t, cfgPath, "--public"); code != 0 {
		t.Fatalf("public init exit %d: %s", code, out)
	}
	if n := len(caddyCalls(*calls, "rm")); n != 0 {
		t.Fatalf("--public removed Caddy %d times", n)
	}

	code, out := runInit(t, cfgPath, "--local")
	if code != 0 {
		t.Fatalf("local init exit %d: %s", code, out)
	}
	rm := caddyCalls(*calls, "rm")
	if len(rm) != 1 {
		t.Fatalf("rm calls %d, want 1", len(rm))
	}
	want := []string{"-f", "compose.yaml", "--profile", "public", "rm", "--stop", "--force", "caddy"}
	if !slices.Equal(rm[0].args, want) || rm[0].dir != filepath.Join(dir, "stack") {
		t.Fatalf("rm call %v in %s", rm[0].args, rm[0].dir)
	}
	if st.present {
		t.Fatal("Caddy still present")
	}
	if !strings.Contains(out, "Stopping and removing the Caddy container") {
		t.Fatalf("no progress line:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "stack", "Caddyfile")); err != nil {
		t.Fatalf("Caddyfile removed: %v", err)
	}
	for _, c := range *calls {
		if slices.Contains(c.args, "down") || slices.Contains(c.args, "-v") || slices.Contains(c.args, "--volumes") {
			t.Fatalf("a call could drop the caddy volume: %v", c.args)
		}
	}
}

func TestInitLocalWithoutCaddyIsQuiet(t *testing.T) {
	st := &caddyStack{}
	calls := fakeCaddy(t, st)
	code, out := runInit(t, filepath.Join(t.TempDir(), "config.json"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if len(caddyCalls(*calls, "rm")) != 0 {
		t.Fatal("rm ran with no Caddy container")
	}
	if strings.Contains(out, "Caddy container") || strings.Contains(out, "Warning") {
		t.Fatalf("output mentions Caddy:\n%s", out)
	}
}

func TestInitLocalCaddyRemovalFailureWarns(t *testing.T) {
	st := &caddyStack{present: true, rmErr: errors.New("exit status 1")}
	fakeCaddy(t, st)
	code, out := runInit(t, filepath.Join(t.TempDir(), "config.json"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !strings.Contains(out, "Warning: could not remove the Caddy container") {
		t.Fatalf("no warning:\n%s", out)
	}
}

func TestInitLocalCaddyLookupFailureWarns(t *testing.T) {
	fakeCaddy(t, &caddyStack{psErr: errors.New("exit status 1")})
	code, out := runInit(t, filepath.Join(t.TempDir(), "config.json"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !strings.Contains(out, "Warning: could not look for a Caddy container") {
		t.Fatalf("no warning:\n%s", out)
	}
}
