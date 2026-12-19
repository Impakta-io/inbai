// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDoctorRequiresConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--config", filepath.Join(t.TempDir(), "missing.json")}, &stdout, &stderr, func(string) string { return "" })
	if code != 2 || !strings.Contains(stderr.String(), "init") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

func TestDoctorPrintsFixesAndExitsUnhealthy(t *testing.T) {
	const zone = "example.com. MX 10 mail.example.com.\nexample.com. TXT \"v=spf1 mx -all\"\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		switch name {
		case "x:Domain/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{"dom"}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "dom", "name": "example.com", "dnsZoneFile": zone},
			}})
		default:
			t.Errorf("method %s", name)
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"domain":"example.com","hostname":"mail.example.com","stalwartUrl":"` + srv.URL + `","apiKey":"shown-once"}` + "\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := doctorProbe
	doctorProbe = refusedProbe{}
	t.Cleanup(func() { doctorProbe = previous })

	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--config", path}, &stdout, &stderr, func(string) string { return "" })
	if code != 1 {
		t.Fatalf("exit %d stderr %s\n%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "Port 25 mail.example.com: fix: allow inbound TCP from the internet") {
		t.Fatalf("stdout %s", stdout.String())
	}
	stdout.Reset()
	code = run([]string{"doctor", "--json", "--config", path}, &stdout, &stderr, func(string) string { return "" })
	if code != 1 {
		t.Fatalf("json exit %d %s", code, stdout.String())
	}
	var printed struct {
		Healthy bool `json:"healthy"`
		Checks  []struct {
			OK   bool   `json:"ok"`
			Text string `json:"text"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("json %s", stdout.String())
	}
	if printed.Healthy {
		t.Fatal("json reported a healthy host")
	}
	found := false
	for _, check := range printed.Checks {
		if strings.Contains(check.Text, "Port 25") {
			found = true
		}
	}
	if !found {
		t.Fatalf("printed %+v", printed)
	}
}

func TestDoctorChecksThePublicURLFromTheConfig(t *testing.T) {
	const zone = "example.com. MX 10 mail.example.com.\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		switch name {
		case "x:Domain/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{"dom"}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "dom", "name": "example.com", "dnsZoneFile": zone},
			}})
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"domain":"example.com","hostname":"mail.example.com","stalwartUrl":"` + srv.URL + `","apiKey":"k","publicUrl":"https://api.example.com"}` + "\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := doctorProbe
	doctorProbe = refusedProbe{}
	t.Cleanup(func() { doctorProbe = previous })

	var stdout, stderr bytes.Buffer
	if code := run([]string{"doctor", "--config", path}, &stdout, &stderr, noEnv); code != 1 {
		t.Fatalf("exit %d stderr %s\n%s", code, stderr.String(), stdout.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "API address api.example.com: fix: publish an A record") || !strings.Contains(out, "TLS api.example.com:443: ok") {
		t.Fatalf("stdout %s", out)
	}
	if strings.Contains(out, "TLS mail.example.com:443") {
		t.Fatalf("doctor checked Stalwart's port 443: %s", out)
	}
}

type refusedProbe struct{}

func (refusedProbe) LookupMX(context.Context, string) ([]*net.MX, error) {
	return []*net.MX{{Host: "mail.example.com.", Pref: 10}}, nil
}

func (refusedProbe) LookupTXT(context.Context, string) ([]string, error) {
	return []string{"v=spf1 mx -all"}, nil
}

func (refusedProbe) LookupIP(_ context.Context, host string) ([]net.IP, error) {
	if host == "mail.example.com" {
		return []net.IP{net.ParseIP("203.0.113.10")}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func (refusedProbe) LookupAddr(context.Context, string) ([]string, error) {
	return []string{"mail.example.com."}, nil
}

func (refusedProbe) Dial(context.Context, string) error { return errRefused{} }

func (refusedProbe) TLS(context.Context, string, string) error { return nil }

type errRefused struct{}

func (errRefused) Error() string { return "connection refused" }

func TestDoctorReportsAMissingDomainWithoutCreatingIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		if name != "x:Domain/query" {
			t.Errorf("doctor called %s", name)
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		writeInit(w, name, "q", map[string]any{"ids": []string{}})
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"domain":"example.com","hostname":"mail.example.com","stalwartUrl":"` + srv.URL + `","apiKey":"shown-once"}` + "\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--domain", "gmail.com", "--config", path}, &stdout, &stderr, func(string) string { return "" })
	if code != 1 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	want := "domain is not configured in Stalwart; fix: run inbai domain add --domain gmail.com"
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("stdout %s", stdout.String())
	}
}

// openProbe is refusedProbe with port 25 open, so every check passes.
type openProbe struct{ refusedProbe }

func (openProbe) Dial(context.Context, string) error { return nil }

func TestDoctorReportsRegistration(t *testing.T) {
	const zone = "example.com. MX 10 mail.example.com.\nexample.com. TXT \"v=spf1 mx -all\"\n"
	stalwartSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		switch name {
		case "x:Domain/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{"dom"}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "dom", "name": "example.com", "dnsZoneFile": zone},
			}})
		}
	}))
	defer stalwartSrv.Close()
	previous := doctorProbe
	doctorProbe = openProbe{}
	t.Cleanup(func() { doctorProbe = previous })

	answer := func(status int, body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method+" "+r.URL.Path != "GET /v1/connect-code" || r.Header.Get("Authorization") != "Bearer operator-token" {
				t.Errorf("unexpected %s %s %s", r.Method, r.URL.Path, r.Header.Get("Authorization"))
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	stopped := httptest.NewServer(http.NotFoundHandler())
	stoppedURL := stopped.URL
	stopped.Close()

	token := func(k string) string {
		if k == "INBAI_OPERATOR_TOKEN" {
			return "operator-token"
		}
		return ""
	}
	on := answer(http.StatusOK, `{"enabled":true,"codeSet":true,"agentLimit":100,"agents":3,"refusedCodes":0}`)
	noLimit := answer(http.StatusOK, `{"enabled":true,"codeSet":true,"agentLimit":0,"agents":3,"refusedCodes":0}`)
	off := answer(http.StatusOK, `{"enabled":false,"codeSet":true,"agentLimit":100,"agents":3,"refusedCodes":0}`)
	refused := answer(http.StatusUnauthorized, `{"detail":"bad token"}`)
	unavailable := answer(http.StatusServiceUnavailable, `{"detail":"registration needs PostgreSQL"}`)
	cases := []struct {
		name, apiURL string
		env          func(string) string
		want         string
	}{
		{"on", on, token, "Registration: on. Anyone with the connect code can register an agent (3 of 100 registered). Turn it off with: inbai connect-code off"},
		{"on without limit", noLimit, token, "Registration: on. Anyone with the connect code can register an agent (3 registered, no limit). Turn it off with: inbai connect-code off"},
		{"off", off, token, "Registration: off"},
		{"401", refused, token, "Registration: not checked (inbaid at " + refused + " refused the token)"},
		{"503", unavailable, token, "Registration: not checked (inbaid at " + unavailable + " answered 503)"},
		{"not running", stoppedURL, token, "Registration: not checked (inbaid does not answer at " + stoppedURL + ")"},
		{"no token", on, noEnv, "Registration: not checked (no operator token or client credentials)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			raw, err := json.Marshal(map[string]any{
				"domain": "example.com", "hostname": "mail.example.com",
				"stalwartUrl": stalwartSrv.URL, "apiKey": "k", "apiUrl": tc.apiURL,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := run([]string{"doctor", "--config", path}, &stdout, &stderr, tc.env); code != 0 {
				t.Fatalf("exit %d stderr %s\n%s", code, stderr.String(), stdout.String())
			}
			if !strings.Contains(stdout.String(), tc.want+"\n") {
				t.Fatalf("stdout %s\nwant %s", stdout.String(), tc.want)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr %q", stderr.String())
			}
			stdout.Reset()
			if code := run([]string{"doctor", "--json", "--config", path}, &stdout, &stderr, tc.env); code != 0 {
				t.Fatalf("json exit %d stderr %s", code, stderr.String())
			}
			var printed struct {
				Healthy bool `json:"healthy"`
				Checks  []struct {
					OK   bool   `json:"ok"`
					Text string `json:"text"`
				} `json:"checks"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
				t.Fatalf("json %s", stdout.String())
			}
			last := printed.Checks[len(printed.Checks)-1]
			if !printed.Healthy || !last.OK || last.Text != tc.want {
				t.Fatalf("printed %+v", printed)
			}
		})
	}
}

// A token exchange that hangs must end with the registration timeout, not with the longer
// timeout a normal command gives the exchange.
func TestDoctorRegistrationTimeoutBoundsTokenExchange(t *testing.T) {
	const zone = "example.com. MX 10 mail.example.com.\nexample.com. TXT \"v=spf1 mx -all\"\n"
	stalwartSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		switch name {
		case "x:Domain/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{"dom"}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "dom", "name": "example.com", "dnsZoneFile": zone},
			}})
		}
	}))
	defer stalwartSrv.Close()
	previousProbe := doctorProbe
	doctorProbe = openProbe{}
	previousTimeout := doctorRegistrationTimeout
	doctorRegistrationTimeout = 100 * time.Millisecond
	t.Cleanup(func() {
		doctorProbe = previousProbe
		doctorRegistrationTimeout = previousTimeout
	})

	release := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		hanging.Close()
	})

	fromEnv := func(k string) string {
		switch k {
		case "INBAI_CLIENT_ID":
			return "client"
		case "INBAI_CLIENT_SECRET":
			return "secret"
		}
		return ""
	}
	cases := []struct {
		name   string
		env    func(string) string
		config map[string]any
	}{
		{"credentials from the environment", fromEnv, nil},
		{"credentials from the config", noEnv, map[string]any{"clientId": "client", "clientSecret": "secret"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := map[string]any{
				"domain": "example.com", "hostname": "mail.example.com",
				"stalwartUrl": stalwartSrv.URL, "apiKey": "k", "apiUrl": hanging.URL,
			}
			for k, v := range tc.config {
				file[k] = v
			}
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			start := time.Now()
			if code := run([]string{"doctor", "--config", path}, &stdout, &stderr, tc.env); code != 0 {
				t.Fatalf("exit %d stderr %s\n%s", code, stderr.String(), stdout.String())
			}
			if elapsed := time.Since(start); elapsed > 10*time.Second {
				t.Fatalf("doctor took %s, want the registration timeout to end the token exchange", elapsed)
			}
			want := "Registration: not checked (no token from inbaid at " + hanging.URL + ")\n"
			if !strings.Contains(stdout.String(), want) {
				t.Fatalf("stdout %s\nwant %s", stdout.String(), want)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr %q", stderr.String())
			}
		})
	}
}
