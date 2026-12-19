// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend/stalwart"
)

// TestMain keeps init from opening a database at the URL a test's config names. A test that
// checks the connect code replaces firstConnectCode itself. It also points the init
// preflight at fakes, so no test dials a real port or name server.
func TestMain(m *testing.M) {
	firstConnectCode = func(context.Context, string) (string, bool, error) {
		return "", false, errors.New("no database in this test")
	}
	// No test runs Docker. A test that reaches docker compose without fakeCompose fails here
	// instead of starting containers on the machine that runs the tests.
	runCompose = func(_ context.Context, _ string, _ []string, _ io.Writer, args ...string) ([]byte, error) {
		return nil, fmt.Errorf("a test ran docker compose %v without fakeCompose", args)
	}
	installPreflightFakes()
	// No test installs a service or runs a command on the host. A test that checks the
	// service replaces serviceEnv with fakeServiceHost.
	serviceEnv = fakeServiceHostValue("plan9", nil)
	// No test reads a zone from Stalwart or looks up DNS during init. A test that checks the
	// records replaces initMailRecordsRead.
	initMailRecordsRead = func(context.Context, *stalwart.Client, string) (mailRecords, error) {
		return fakeMailRecords(), nil
	}
	initMailRecordsPause = func(time.Duration) {}
	os.Exit(m.Run())
}

func TestInitSaysHowToMakeAConnectCodeWhenItCannot(t *testing.T) {
	cases := []struct {
		name string
		dsn  string
		want string
	}{
		{"no database", "", "No connect code yet: init has no inbAI database URL. After inbaid starts, run: inbai connect-code rotate\n"},
		{"unreachable", "postgres://example", "No connect code yet: the inbAI database could not be reached: no database in this test. After inbaid starts, run: inbai connect-code rotate\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			got := makeConnectCode(tc.dsn)
			got.print(&out, "https://inbai.example.com/v1/register")
			if out.String() != tc.want {
				t.Fatalf("printed %q", out.String())
			}
			payload := map[string]any{}
			got.fill(payload)
			if payload["connectCodeNext"] != "inbai connect-code rotate" || payload["connectCode"] != nil {
				t.Fatalf("json %v", payload)
			}
		})
	}
}

func TestInitShowsANewConnectCodeOnceWithTheRegisterURL(t *testing.T) {
	orig := firstConnectCode
	t.Cleanup(func() { firstConnectCode = orig })
	firstConnectCode = func(context.Context, string) (string, bool, error) {
		return "ABCD-EFGH-JKMN-PQRS", true, nil
	}
	var out bytes.Buffer
	got := makeConnectCode("postgres://example")
	got.print(&out, "https://inbai.example.com/v1/register")
	want := "Connect code, shown once: ABCD-EFGH-JKMN-PQRS\n" +
		"An agent registers with it at POST https://inbai.example.com/v1/register. inbai connect-code rotate replaces it.\n"
	if out.String() != want {
		t.Fatalf("printed %q", out.String())
	}
	if strings.Count(out.String(), "ABCD-EFGH-JKMN-PQRS") != 1 {
		t.Fatal("code shown more than once")
	}
	payload := map[string]any{}
	got.fill(payload)
	if payload["connectCode"] != "ABCD-EFGH-JKMN-PQRS" {
		t.Fatalf("json %v", payload)
	}
}
