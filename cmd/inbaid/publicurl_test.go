// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/config"
)

func TestIssuerURL(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "INBAI_PUBLIC_URL" {
				return v
			}
			return ""
		}
	}
	cases := []struct {
		name, cfg, env, want string
	}{
		{name: "unset", want: "http://127.0.0.1:8787"},
		{name: "env", env: "https://inbai.example.com", want: "https://inbai.example.com"},
		{name: "config", cfg: "https://cfg.example.com", want: "https://cfg.example.com"},
		{name: "env wins", cfg: "https://cfg.example.com", env: "https://env.example.com", want: "https://env.example.com"},
		{name: "trailing slash", env: "https://inbai.example.com/", want: "https://inbai.example.com"},
		{name: "port", env: "https://inbai.example.com:8443", want: "https://inbai.example.com:8443"},
		{name: "loopback http", env: "http://localhost:8787", want: "http://localhost:8787"},
		{name: "loopback 127.0.0.2", env: "http://127.0.0.2:8787", want: "http://127.0.0.2:8787"},
		{name: "loopback ipv6", env: "http://[::1]:8787", want: "http://[::1]:8787"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := issuerURL(tc.cfg, env(tc.env), "127.0.0.1:8787")
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	bad := map[string]string{
		"relative":        "inbai.example.com",
		"no scheme":       "//inbai.example.com",
		"http remote":     "http://inbai.example.com",
		"http private ip": "http://192.168.1.5",
		"ftp":             "ftp://inbai.example.com",
		"path":            "https://inbai.example.com/inbai",
		"query":           "https://inbai.example.com?a=b",
		"empty query":     "https://inbai.example.com/?",
		"fragment":        "https://inbai.example.com/#x",
		"userinfo":        "https://user:pw@inbai.example.com",
		"no host":         "https://",
	}
	for name, raw := range bad {
		t.Run("rejects "+name, func(t *testing.T) {
			_, err := issuerURL("", env(raw), "127.0.0.1:8787")
			if err == nil || !strings.HasPrefix(err.Error(), "INBAI_PUBLIC_URL ") {
				t.Fatalf("err %v", err)
			}
			if _, err := issuerURL(raw, env(""), "127.0.0.1:8787"); err == nil || !strings.HasPrefix(err.Error(), "publicUrl ") {
				t.Fatalf("config err %v", err)
			}
		})
	}
}

func TestServeStopsOnInvalidPublicURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw, err := json.Marshal(config.File{
		OperatorToken: "0123456789abcdef0123456789abcdef0123",
		APIKey:        "k", StalwartURL: "https://127.0.0.1:8443", Domain: "example.com", InboxRoleID: "r",
		PublicURL: "http://inbai.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"INBAI_SIGNING_KEY": strings.Repeat("k", 32)}
	var stdout, stderr bytes.Buffer
	code := run([]string{"serve", "--config", path}, &stdout, &stderr, func(k string) string { return env[k] })
	if code != 2 || !strings.Contains(stderr.String(), "publicUrl must use https") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	env["INBAI_PUBLIC_URL"] = "https://inbai.example.com/x"
	stderr.Reset()
	code = run([]string{"serve", "--config", path}, &stdout, &stderr, func(k string) string { return env[k] })
	if code != 2 || !strings.Contains(stderr.String(), "INBAI_PUBLIC_URL must not contain a path") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

func TestIMAPServeRejectsInvalidPublicURL(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := map[string]string{
		"INBAI_MAIL": "imap", "INBAI_DOMAIN": "example.com",
		"INBAI_OPERATOR_TOKEN": "0123456789abcdef0123456789abcdef0123",
		"INBAI_PUBLIC_URL":     "http://inbai.example.com",
	}
	code := run([]string{"serve"}, &stdout, &stderr, func(k string) string { return env[k] })
	if code != 2 || !strings.Contains(stderr.String(), "INBAI_PUBLIC_URL must use https") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

func TestIMAPServeAdvertisesPublicURL(t *testing.T) {
	cases := []struct {
		name, env, want string
	}{
		{name: "unset", want: ""},
		{name: "set", env: "https://inbai.example.com/", want: "https://inbai.example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := startIMAPServeEnv(t, fakeIMAP(t, new(atomic.Int32)), map[string]string{"INBAI_PUBLIC_URL": tc.env})
			want := tc.want
			if want == "" {
				want = base
			}
			var as struct {
				Issuer        string `json:"issuer"`
				TokenEndpoint string `json:"token_endpoint"`
			}
			getJSON(t, base+"/.well-known/oauth-authorization-server", &as)
			if as.Issuer != want || as.TokenEndpoint != want+"/oauth/token" {
				t.Fatalf("authorization metadata %+v, want base %s", as, want)
			}
			var rm struct {
				Resource string   `json:"resource"`
				Servers  []string `json:"authorization_servers"`
			}
			for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
				getJSON(t, base+path, &rm)
				if rm.Resource != want+"/mcp" || len(rm.Servers) != 1 || rm.Servers[0] != want {
					t.Fatalf("%s: resource metadata %+v, want %s", path, rm, want)
				}
			}
			for path, metadata := range map[string]string{"/v1/inboxes": "/.well-known/oauth-protected-resource", "/mcp": "/.well-known/oauth-protected-resource/mcp"} {
				resp, err := http.Get(base + path)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				wantHeader := `Bearer resource_metadata="` + want + metadata + `"`
				if got := resp.Header.Get("WWW-Authenticate"); got != wantHeader {
					t.Fatalf("%s: WWW-Authenticate %q, want %q", path, got, wantHeader)
				}
			}
		})
	}
}

func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: status %d", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

func TestListenWarnings(t *testing.T) {
	const reach = "warning: inbaid listens on %s, which other machines can reach. It serves plain http. Make sure only this machine or an HTTPS proxy can connect."
	const issuer = "warning: no public URL is set, so sign-in names http://%s as its issuer. Set publicUrl in the config file or INBAI_PUBLIC_URL to the https URL clients use."
	cases := []struct {
		name, addr, public string
		want               int
	}{
		{name: "ipv4 loopback", addr: "127.0.0.1:8787"},
		{name: "localhost", addr: "localhost:8787"},
		{name: "ipv6 loopback", addr: "[::1]:8787"},
		{name: "other loopback", addr: "127.0.0.2:8787"},
		{name: "loopback without public url stays silent", addr: "127.0.0.1:9000", public: ""},
		{name: "all ipv4", addr: "0.0.0.0:8787", want: 2},
		{name: "empty host", addr: ":8787", want: 2},
		{name: "all ipv6", addr: "[::]:8787", want: 2},
		{name: "lan address", addr: "192.168.1.5:8787", want: 2},
		{name: "all ipv4 with public url", addr: "0.0.0.0:8787", public: "https://inbai.example.com", want: 1},
		{name: "lan address with public url", addr: "192.168.1.5:8787", public: "https://inbai.example.com", want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listenWarnings(tc.addr, tc.public)
			if len(got) != tc.want {
				t.Fatalf("got %q, want %d lines", got, tc.want)
			}
			if tc.want >= 1 && got[0] != fmt.Sprintf(reach, tc.addr) {
				t.Fatalf("first line %q", got[0])
			}
			if tc.want == 2 && got[1] != fmt.Sprintf(issuer, tc.addr) {
				t.Fatalf("second line %q", got[1])
			}
		})
	}
}
