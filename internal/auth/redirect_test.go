// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestRedirectURIRules(t *testing.T) {
	for _, uri := range []string{
		"https://claude.ai/api/mcp/auth_callback",
		"https://chatgpt.com/connector_platform_oauth_redirect",
		"https://example.com:8443/cb?x=1",
		"http://localhost/callback",
		"http://localhost:33418/callback",
		"http://127.0.0.1:5000/cb",
		"http://[::1]:5000/cb",
		"https://[2001:4860::8888]/cb",
	} {
		if err := CheckRedirectURI(uri, nil); err != nil {
			t.Errorf("%s refused: %v", uri, err)
		}
	}
	for _, uri := range []string{
		"",
		"http://example.com/cb",
		"http://127.0.0.2/cb",
		"http://localhost.example.com/cb",
		"HTTPS://claude.ai/cb",
		"https://claude.ai/cb#frag",
		"https://claude.ai/cb#",
		"https://user@claude.ai/cb",
		"https://user:pass@claude.ai/cb",
		"https:///cb",
		"https:claude.ai/cb",
		"/cb",
		"com.example.app:/oauth",
		"javascript:alert(1)",
		"data:text/html,x",
		"ftp://claude.ai/cb",
		"https://claude.ai/c b",
		"https://claude.ai/cb\n",
		"https://claudé.ai/cb",
		"https://claude_ai.com/cb",
		"https://claude.ai;evil/cb",
		"https://claude.ai:99999999/cb",
		"https://-claude.ai/cb",
		"https://claude.ai/" + strings.Repeat("a", MaxRedirectURI),
	} {
		if err := CheckRedirectURI(uri, nil); !errors.Is(err, ErrRedirect) {
			t.Errorf("%q accepted: %v", uri, err)
		}
	}
	hosts := []string{"claude.ai", "localhost"}
	if err := CheckRedirectURI("https://Claude.AI/cb", hosts); err != nil {
		t.Errorf("a listed host in another case is refused: %v", err)
	}
	if err := CheckRedirectURI("http://localhost:4000/cb", hosts); err != nil {
		t.Errorf("listed loopback refused: %v", err)
	}
	for _, uri := range []string{"https://chatgpt.com/cb", "https://evil.claude.ai/cb", "http://127.0.0.1/cb"} {
		if err := CheckRedirectURI(uri, hosts); !errors.Is(err, ErrRedirect) {
			t.Errorf("%s passed the host list: %v", uri, err)
		}
	}
}

func TestRedirectMatchIsExactExceptTheLoopbackPort(t *testing.T) {
	registered := []string{"https://claude.ai/api/mcp/auth_callback", "http://127.0.0.1/cb", "http://[::1]:9/cb?a=1", "http://localhost:1/x"}
	for _, uri := range []string{
		"https://claude.ai/api/mcp/auth_callback",
		"http://127.0.0.1/cb",
		"http://127.0.0.1:61234/cb",
		"http://[::1]/cb?a=1",
		"http://[::1]:4/cb?a=1",
		"http://localhost/x",
	} {
		if !RedirectMatches(registered, uri) {
			t.Errorf("%s does not match", uri)
		}
	}
	for _, uri := range []string{
		"https://claude.ai/api/mcp/auth_callback/",
		"https://claude.ai/api/mcp/auth_callback?x=1",
		"https://claude.ai/api/mcp",
		"https://CLAUDE.ai/api/mcp/auth_callback",
		"https://claude.ai:443/api/mcp/auth_callback",
		"https://claude.ai.evil.com/api/mcp/auth_callback",
		"http://claude.ai/api/mcp/auth_callback",
		"https://127.0.0.1/cb",
		"http://127.0.0.1:1/cb2",
		"http://localhost/cb",
		"http://[::1]/cb",
		"http://127.0.0.1:/cb",
		"http://127.0.0.1:x/cb",
		"http://user@127.0.0.1/cb",
		"",
	} {
		if RedirectMatches(registered, uri) {
			t.Errorf("%q matches", uri)
		}
	}
}

// FuzzRedirectMatches holds the matcher to its rule: a requested URI that passes the checks
// matches a registered one only when the two are the same string, or both are http on the same
// loopback host with the same path and query and differ in the port alone. Either way the
// person is sent to the scheme, host, path, and query that were registered.
func FuzzRedirectMatches(f *testing.F) {
	for _, seed := range [][2]string{
		{"https://claude.ai/api/mcp/auth_callback", "https://claude.ai/api/mcp/auth_callback"},
		{"http://127.0.0.1/cb", "http://127.0.0.1:5555/cb"},
		{"http://[::1]:1/cb", "http://[::1]:2/cb"},
		{"http://localhost/cb", "http://localhost.evil/cb"},
		{"https://a.example/cb", "https://a.example/cb#x"},
		{"http://127.0.0.1/cb", "http://127.0.0.1@evil.com/cb"},
		{"http://localhost:80/a?b", "http://localhost:99/a?b"},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, registered, requested string) {
		if !RedirectMatches([]string{registered}, requested) || CheckRedirectURI(requested, nil) != nil {
			return
		}
		if registered == requested {
			return
		}
		got, err := url.Parse(requested)
		if err != nil {
			t.Fatalf("a matched URI does not parse: %q", requested)
		}
		want, err := url.Parse(registered)
		if err != nil {
			t.Fatalf("%q matched %q, which does not parse", requested, registered)
		}
		if got.Scheme != "http" || want.Scheme != "http" || !loopbackRedirectHosts[got.Hostname()] {
			t.Fatalf("%q matched %q but is not http on a loopback host", requested, registered)
		}
		if got.Hostname() != want.Hostname() || got.EscapedPath() != want.EscapedPath() || got.RawQuery != want.RawQuery ||
			got.User != nil || want.User != nil || got.Fragment != "" {
			t.Fatalf("%q matched %q with another host, path, query, or credentials", requested, registered)
		}
	})
}
