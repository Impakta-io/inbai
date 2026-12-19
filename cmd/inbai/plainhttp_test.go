// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const plainHTTPWarning = "warning: %s is plain http on another machine. Your token travels unencrypted. Use an https URL.\n"

func TestPlainHTTPWarning(t *testing.T) {
	cases := []struct {
		url  string
		warn bool
	}{
		{"http://inbai.example.com:8787", true},
		{"http://192.168.1.5:8787", true},
		{"http://[2001:db8::1]:8787", true},
		{"http://inbai.example.com", true},
		{"https://inbai.example.com", false},
		{"https://192.168.1.5:8787", false},
		{"http://127.0.0.1:8787", false},
		{"http://localhost:8787", false},
		{"http://LOCALHOST:8787", false},
		{"http://[::1]:8787", false},
		{"http://127.0.0.2:8787", false},
	}
	for _, tc := range cases {
		t.Run(tc.url, func(t *testing.T) {
			var stderr bytes.Buffer
			(&plainHTTPWarner{}).check(tc.url, &stderr)
			want := ""
			if tc.warn {
				want = strings.Replace(plainHTTPWarning, "%s", tc.url, 1)
			}
			if stderr.String() != want {
				t.Fatalf("stderr %q, want %q", stderr.String(), want)
			}
		})
	}
}

func TestPlainHTTPWarningOncePerProcess(t *testing.T) {
	previous := plainHTTP
	plainHTTP = &plainHTTPWarner{}
	t.Cleanup(func() { plainHTTP = previous })

	var stderr bytes.Buffer
	if got := apiBaseURL("http://inbai.example.com:8787", &stderr); got != "http://inbai.example.com:8787" {
		t.Fatalf("base %q", got)
	}
	apiBaseURL("http://other.example.com:8787", &stderr)
	apiBaseURL("http://inbai.example.com:8787", &stderr)
	if got := strings.Count(stderr.String(), "warning:"); got != 1 {
		t.Fatalf("warned %d times: %q", got, stderr.String())
	}
	stderr.Reset()
	plainHTTP = &plainHTTPWarner{}
	if got := apiBaseURL("", &stderr); got != "http://127.0.0.1:8787" || stderr.Len() != 0 {
		t.Fatalf("default base %q stderr %q", got, stderr.String())
	}
}

// remoteTransport sends every request to target, whatever host the URL names, so a test can
// use an http URL on another machine.
type remoteTransport struct{ target *url.URL }

func (rt remoteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme = rt.target.Scheme
	r.URL.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func TestPlainHTTPWarningLeavesJSONStdoutUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /v1/connect-code" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"enabled":true,` + connectState + `}`))
	}))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	previousClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: remoteTransport{target: target}}
	previous := plainHTTP
	t.Cleanup(func() {
		http.DefaultClient = previousClient
		plainHTTP = previous
	})
	env := func(string) string { return "operator-token" }

	statusJSON := func(apiURL string) (string, string) {
		t.Helper()
		plainHTTP = &plainHTTPWarner{}
		var stdout, stderr bytes.Buffer
		path := writeOperatorConfig(t, apiURL)
		if code := run([]string{"connect-code", "status", "--json", "--config", path}, &stdout, &stderr, env); code != 0 {
			t.Fatalf("%s exit %d stderr %s", apiURL, code, stderr.String())
		}
		return stdout.String(), stderr.String()
	}
	localOut, localErr := statusJSON(srv.URL)
	remoteOut, remoteErr := statusJSON("http://inbai.example.com:8787")
	if localErr != "" {
		t.Fatalf("loopback stderr %q", localErr)
	}
	if want := strings.Replace(plainHTTPWarning, "%s", "http://inbai.example.com:8787", 1); remoteErr != want {
		t.Fatalf("remote stderr %q, want %q", remoteErr, want)
	}
	if remoteOut != localOut || !strings.Contains(remoteOut, `"enabled":true`) {
		t.Fatalf("stdout changed:\n%s\n%s", localOut, remoteOut)
	}
}
