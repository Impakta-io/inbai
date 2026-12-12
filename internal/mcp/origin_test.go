// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllowOrigin(t *testing.T) {
	const public = "https://inbai.example.com"
	cases := []struct {
		name, publicURL, host string
		origins               []string
		want                  bool
	}{
		{name: "no origin", publicURL: public, want: true},
		{name: "public origin", publicURL: public, origins: []string{"https://inbai.example.com"}, want: true},
		{name: "public origin with case and default port", publicURL: public, origins: []string{"HTTPS://Inbai.Example.COM:443"}, want: true},
		{name: "public origin with port", publicURL: "https://inbai.example.com:8443/", origins: []string{"https://inbai.example.com:8443"}, want: true},
		{name: "localhost", publicURL: public, origins: []string{"http://localhost"}, want: true},
		{name: "localhost with port", publicURL: public, origins: []string{"http://localhost:6274"}, want: true},
		{name: "127.0.0.1 over https", publicURL: public, origins: []string{"https://127.0.0.1:8443"}, want: true},
		{name: "ipv6 loopback", publicURL: public, origins: []string{"http://[::1]:3000"}, want: true},
		{name: "foreign origin", publicURL: public, origins: []string{"https://evil.example"}, want: false},
		{name: "public host over http", publicURL: public, origins: []string{"http://inbai.example.com"}, want: false},
		{name: "public host on another port", publicURL: public, origins: []string{"https://inbai.example.com:8443"}, want: false},
		{name: "subdomain of the public host", publicURL: public, origins: []string{"https://evil.inbai.example.com"}, want: false},
		{name: "loopback name as a prefix", publicURL: public, origins: []string{"http://localhost.evil.example"}, want: false},
		{name: "null", publicURL: public, origins: []string{"null"}, want: false},
		{name: "garbage", publicURL: public, origins: []string{"not an origin %%"}, want: false},
		{name: "empty", publicURL: public, origins: []string{""}, want: false},
		{name: "path", publicURL: public, origins: []string{"https://inbai.example.com/x"}, want: false},
		{name: "userinfo", publicURL: public, origins: []string{"http://localhost@evil.example"}, want: false},
		{name: "other scheme", publicURL: public, origins: []string{"file://localhost"}, want: false},
		{name: "two origins", publicURL: public, origins: []string{"http://localhost", "https://evil.example"}, want: false},
		{name: "origin equal to a foreign host header", publicURL: public, host: "evil.example:8787", origins: []string{"http://evil.example:8787"}, want: false},
		{name: "no public url allows loopback", origins: []string{"http://127.0.0.1:8787"}, want: true},
		{name: "no public url refuses others", origins: []string{"https://inbai.example.com"}, want: false},
		{name: "no public url refuses the host header origin", host: "evil.example", origins: []string{"http://evil.example"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			if tc.host != "" {
				r.Host = tc.host
			}
			for _, o := range tc.origins {
				r.Header.Add("Origin", o)
			}
			if got := AllowOrigin(r, tc.publicURL); got != tc.want {
				t.Fatalf("AllowOrigin(%q, %q) = %v, want %v", tc.origins, tc.publicURL, got, tc.want)
			}
		})
	}
}
