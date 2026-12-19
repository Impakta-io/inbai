// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/service"
)

func operatorEnv(key string) string {
	if key == "INBAI_OPERATOR_TOKEN" {
		return "operator-token"
	}
	return ""
}

// domainStalwart is a Stalwart that creates each domain it is asked for and returns a zone for it.
func domainStalwart(t *testing.T) *httptest.Server {
	t.Helper()
	exists := map[string]bool{}
	asked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.MethodCalls) != 1 || len(req.MethodCalls[0]) != 3 {
			t.Errorf("request %v", err)
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		var name string
		var args struct {
			Filter struct {
				Name string `json:"name"`
			} `json:"filter"`
		}
		_ = json.Unmarshal(req.MethodCalls[0][0], &name)
		_ = json.Unmarshal(req.MethodCalls[0][1], &args)
		switch name {
		case "x:Domain/query":
			asked = args.Filter.Name
			ids := []string{}
			if exists[asked] {
				ids = []string{"id-" + asked}
			}
			writeInit(w, name, "q", map[string]any{"ids": ids})
		case "x:Domain/set":
			exists[asked] = true
			writeInit(w, name, "d", map[string]any{"created": map[string]any{"d1": map[string]any{"id": "id-" + asked}}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "id-" + asked, "name": asked, "dnsZoneFile": asked + ". MX 10 mail.example.com.\n"},
			}})
		default:
			t.Errorf("method %s", name)
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// writeDomainConfig writes a config file whose Stalwart and inbaid are the two test servers.
// It always names apiURL, so no test reaches the default inbaid address.
func writeDomainConfig(t *testing.T, stalwartURL, apiURL string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	raw, err := json.Marshal(map[string]any{
		"domain": "example.com", "hostname": "mail.example.com", "stalwartUrl": stalwartURL, "apiKey": "shown-once", "apiUrl": apiURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := lookupDNS
	lookupDNS = emptyDNS{}
	t.Cleanup(func() { lookupDNS = previous })
	return path
}

// domainListServer is an inbaid that keeps a domain list in memory. puts gets each PUT body.
func domainListServer(t *testing.T, puts *[]string) *httptest.Server {
	t.Helper()
	open := map[string]bool{}
	order := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer operator-token" {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		name, isDomain := strings.CutPrefix(r.URL.Path, "/v1/domains/")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/domains":
			list := []service.Domain{{Name: "example.com", Open: true, Primary: true}}
			for _, listed := range order {
				list = append(list, service.Domain{Name: listed, Open: open[listed]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"domains": list})
		case r.Method == http.MethodPut && isDomain:
			raw, _ := io.ReadAll(r.Body)
			*puts = append(*puts, name+" "+string(raw))
			var body struct {
				Open *bool `json:"open"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("put body %s", raw)
			}
			if _, listed := open[name]; !listed {
				order = append(order, name)
				open[name] = false
			}
			if body.Open != nil {
				open[name] = *body.Open
			}
			_ = json.NewEncoder(w).Encode(service.Domain{Name: name, Open: open[name]})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDomainAddPutsAnotherDomainOnTheServersList(t *testing.T) {
	var puts []string
	inbaid := domainListServer(t, &puts)
	path := writeDomainConfig(t, domainStalwart(t).URL, inbaid.URL)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"domain", "add", "--domain", "Second.Example", "--config", path}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	for _, want := range []string{"Created domain second.example in Stalwart.", "MX 10 mail.example.com.", "second.example is operator-only"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout lacks %q: %s", want, stdout.String())
		}
	}
	// A rerun sends no setting, so it cannot close a domain that was opened in between.
	stdout.Reset()
	if code := run([]string{"domain", "open", "--config", path, "second.example"}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("open exit %d stderr %s", code, stderr.String())
	}
	stdout.Reset()
	if code := run([]string{"domain", "add", "--domain", "second.example", "--json", "--config", path}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("rerun exit %d stderr %s", code, stderr.String())
	}
	var printed struct {
		Zone    string         `json:"zone"`
		Created bool           `json:"created"`
		Domain  service.Domain `json:"domain"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("json %s", stdout.String())
	}
	if printed.Created || !strings.Contains(printed.Zone, "second.example. MX") || printed.Domain != (service.Domain{Name: "second.example", Open: true}) {
		t.Fatalf("rerun printed %+v", printed)
	}
	want := []string{`second.example {}`, `second.example {"open":true}`, `second.example {}`}
	if strings.Join(puts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("puts %q", puts)
	}

	puts = nil
	stdout.Reset()
	if code := run([]string{"domain", "add", "--domain", "third.example", "--open", "--config", path}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("--open exit %d stderr %s", code, stderr.String())
	}
	if len(puts) != 1 || puts[0] != `third.example {"open":true}` || !strings.Contains(stdout.String(), "third.example is open") {
		t.Fatalf("--open puts %q stdout %s", puts, stdout.String())
	}
}

func TestDomainAddForTheConfigDomainDoesNotAskInbaid(t *testing.T) {
	var puts []string
	inbaid := domainListServer(t, &puts)
	path := writeDomainConfig(t, domainStalwart(t).URL, inbaid.URL)
	var stdout, stderr bytes.Buffer
	// No token is set: the command must not need one.
	if code := run([]string{"domain", "add", "--config", path}, &stdout, &stderr, func(string) string { return "" }); code != 0 || len(puts) != 0 {
		t.Fatalf("exit %d puts %q stderr %s", code, puts, stderr.String())
	}
}

func TestDomainAddSaysWhenInbaidDoesNotAnswer(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	path := writeDomainConfig(t, domainStalwart(t).URL, down.URL)

	var stdout, stderr bytes.Buffer
	code := run([]string{"domain", "add", "--domain", "second.example", "--config", path}, &stdout, &stderr, operatorEnv)
	if code != 1 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	for _, want := range []string{"inbaid did not answer at " + down.URL, "Run the command again: that is safe."} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr lacks %q: %s", want, stderr.String())
		}
	}
	// The records are still printed: the domain is in Stalwart and DNS can be published.
	if !strings.Contains(stdout.String(), "MX 10 mail.example.com.") || strings.Contains(stdout.String(), "operator-only") {
		t.Fatalf("stdout %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"domain", "add", "--domain", "second.example", "--json", "--config", path}, &stdout, &stderr, operatorEnv); code != 1 {
		t.Fatalf("json exit %d stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"zone"`) || strings.Contains(stdout.String(), `"domain"`) {
		t.Fatalf("json stdout %s", stdout.String())
	}
}

func TestDomainAddSaysWhenInbaidRefuses(t *testing.T) {
	inbaid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"title":"Domain list unavailable","status":503,"detail":"the domain list needs PostgreSQL"}`))
	}))
	defer inbaid.Close()
	path := writeDomainConfig(t, domainStalwart(t).URL, inbaid.URL)

	var stdout, stderr bytes.Buffer
	code := run([]string{"domain", "add", "--domain", "second.example", "--config", path}, &stdout, &stderr, operatorEnv)
	if code != 1 || !strings.Contains(stderr.String(), "inbaid did not add second.example to its domain list") || !strings.Contains(stderr.String(), "PostgreSQL") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "did not answer") {
		t.Fatalf("stderr %s", stderr.String())
	}
}

func TestDomainListOpenAndClose(t *testing.T) {
	var puts []string
	inbaid := domainListServer(t, &puts)
	path := writeOperatorConfig(t, inbaid.URL)
	var stdout, stderr bytes.Buffer

	if code := run([]string{"domain", "open", "--config", path, "second.example"}, &stdout, &stderr, operatorEnv); code != 1 || len(puts) != 0 {
		t.Fatalf("open a domain that was never added: exit %d puts %q", code, puts)
	}
	if !strings.Contains(stderr.String(), "inbai domain add --domain second.example") {
		t.Fatalf("stderr %s", stderr.String())
	}
	// domain add puts the name on the list. Here the test does that directly.
	res, err := http.NewRequest(http.MethodPut, inbaid.URL+"/v1/domains/second.example", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Header.Set("Authorization", "Bearer operator-token")
	if got, err := http.DefaultClient.Do(res); err != nil || got.StatusCode != http.StatusOK {
		t.Fatalf("add %v", err)
	} else {
		_ = got.Body.Close()
	}
	puts = nil

	stdout.Reset()
	if code := run([]string{"domain", "list", "--config", path}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("list exit %d stderr %s", code, stderr.String())
	}
	wantList := "example.com is open: agents may create inboxes in it (config domain)\n" +
		"second.example is operator-only: only the operator creates inboxes in it\n"
	if stdout.String() != wantList {
		t.Fatalf("list %q", stdout.String())
	}

	stdout.Reset()
	if code := run([]string{"domain", "open", "--config", path, "Second.Example"}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("open exit %d stderr %s", code, stderr.String())
	}
	if stdout.String() != "second.example is open: agents may create inboxes in it\n" {
		t.Fatalf("open %q", stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"domain", "list", "--json", "--config", path}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("list --json exit %d", code)
	}
	if got := strings.TrimSpace(stdout.String()); got != `{"domains":[{"name":"example.com","open":true,"primary":true},{"name":"second.example","open":true}]}` {
		t.Fatalf("list --json %s", got)
	}
	stdout.Reset()
	if code := run([]string{"domain", "close", "--json", "--config", path, "second.example"}, &stdout, &stderr, operatorEnv); code != 0 {
		t.Fatalf("close exit %d stderr %s", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != `{"name":"second.example","open":false}` {
		t.Fatalf("close %s", got)
	}
	if strings.Join(puts, "\n") != `second.example {"open":true}`+"\n"+`second.example {"open":false}` {
		t.Fatalf("puts %q", puts)
	}

	for _, verb := range []string{"open", "close"} {
		stderr.Reset()
		if code := run([]string{"domain", verb, "--config", path}, &stdout, &stderr, operatorEnv); code != 2 || !strings.Contains(stderr.String(), "usage: inbai domain "+verb) {
			t.Fatalf("%s without a domain: exit %d stderr %s", verb, code, stderr.String())
		}
	}
}

func TestInboxCreateAndGenerateSendTheDomain(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.URL.Path+" "+string(raw))
		var body struct {
			LocalPart, Prefix, Domain string
		}
		_ = json.Unmarshal(raw, &body)
		if body.Domain == "" {
			body.Domain = "example.com"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		if r.URL.Path == "/v1/inboxes/generate" {
			_, _ = w.Write([]byte(`{"inboxes":[{"id":"g-id","address":"` + body.Prefix + `00000@` + body.Domain + `"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"` + body.LocalPart + `-id","address":"` + body.LocalPart + `@` + body.Domain + `"}`))
	}))
	defer srv.Close()
	path := writeOperatorConfig(t, srv.URL)

	var stdout, stderr bytes.Buffer
	steps := []struct {
		args       []string
		body, said string
	}{
		{[]string{"inbox", "create", "--config", path, "alice"}, `/v1/inboxes {"localPart":"alice"}`, "Created alice@example.com\n"},
		{[]string{"inbox", "create", "--config", path, "--domain", "Second.Example", "hello"}, `/v1/inboxes {"domain":"second.example","localPart":"hello"}`, "Created hello@second.example\n"},
		{[]string{"inbox", "generate", "--config", path, "--count", "1"}, `/v1/inboxes/generate {"count":1,"prefix":"u"}`, "Created 1 addresses with prefix u."},
		{[]string{"inbox", "generate", "--config", path, "--count", "1", "--prefix", "t", "--domain", "second.example"}, `/v1/inboxes/generate {"count":1,"domain":"second.example","prefix":"t"}`, "Created 1 addresses with prefix t."},
	}
	for _, step := range steps {
		bodies = nil
		stdout.Reset()
		stderr.Reset()
		if code := run(step.args, &stdout, &stderr, operatorEnv); code != 0 {
			t.Fatalf("%v: exit %d stderr %s", step.args, code, stderr.String())
		}
		if len(bodies) != 1 || bodies[0] != step.body {
			t.Fatalf("%v sent %q, want %q", step.args, bodies, step.body)
		}
		if !strings.Contains(stdout.String(), step.said) {
			t.Fatalf("%v printed %q", step.args, stdout.String())
		}
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"alice@example.com", "hello@second.example", "u00000@example.com", "t00000@second.example"} {
		if !strings.Contains(string(saved), want) {
			t.Fatalf("config lacks %s: %s", want, saved)
		}
	}
}

func TestMCPStdioCreateInboxPassesTheDomain(t *testing.T) {
	stdio, direct, svc := inboxBoxes(t)
	if err := svc.Grant(service.Caller{Operator: true}, "ada", "*", service.PermCreate); err != nil {
		t.Fatal(err)
	}
	// The refusal names the domain, so the same text from both means stdio sent it.
	refused := sameResult(t, stdio, direct, "create_inbox", `{"name":"ada-box","domain":"second.example"}`)
	if !strings.Contains(refused, `"isError":true`) || !strings.Contains(refused, "second.example is not open to agents") {
		t.Fatalf("create in a domain that is not open %s", refused)
	}
	one := toolCall(t, stdio, "create_inbox", `{"name":"ada-one","domain":"example.com"}`)
	two := toolCall(t, direct, "create_inbox", `{"name":"ada-two","domain":"example.com"}`)
	if strings.Contains(one, `"isError"`) || strings.ReplaceAll(two, "ada-two", "ada-one") != one || !strings.Contains(one, `ada-one@example.com`) {
		t.Fatalf("create\nstdio %s\nhttp  %s", one, two)
	}
	if me := sameResult(t, stdio, direct, "whoami", `{}`); !strings.Contains(me, `\"domains\":[\"example.com\"]`) {
		t.Fatalf("whoami %s", me)
	}
}
