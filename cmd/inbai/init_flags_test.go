// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func recoveryEnv(key string) string {
	if key == recoveryPasswordEnv {
		return "recovery-secret"
	}
	return ""
}

func TestInitRejectsDockerOnlyFlagsInExternalMode(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		getenv func(string) string
		want   []string
	}{
		{"public with the variable", []string{"--public"}, recoveryEnv, []string{"--public needs Docker mode", "INBAI_RECOVERY_PASSWORD is set in the environment", "unset INBAI_RECOVERY_PASSWORD"}},
		{"public with url", []string{"--public", "--url", "http://127.0.0.1:1"}, recoveryEnv, []string{"--url is set"}},
		{"public with no-docker", []string{"--public", "--no-docker"}, recoveryEnv, []string{"--no-docker is set"}},
		{"stack dir and ports", []string{"--stack-dir", "x", "--smtp-port", "26", "--pg-port", "1", "--https-port", "2", "--recovery-port", "3"}, recoveryEnv, []string{"--stack-dir, --pg-port, --https-port, --smtp-port, --recovery-port need Docker mode"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			var stdout, stderr bytes.Buffer
			args := append([]string{"init", "--domain", "example.com", "--config", path}, tc.args...)
			if code := run(args, &stdout, &stderr, tc.getenv); code != 2 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			for _, w := range tc.want {
				if !strings.Contains(stderr.String(), w) {
					t.Fatalf("stderr %q lacks %q", stderr.String(), w)
				}
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("wrote the config: %v", err)
			}
		})
	}
}

func TestInitSaysWhichModeItRuns(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	path := filepath.Join(t.TempDir(), "config.json")
	var stdout, stderr bytes.Buffer
	args := []string{"init", "--domain", "example.com", "--config", path, "--url", recovery.URL}
	if code := run(args, &stdout, &stderr, recoveryEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if first, _, _ := strings.Cut(stderr.String(), "\n"); first != "init: external mode, because --url is set" {
		t.Fatalf("first line %q", first)
	}

	// The variable alone still selects external mode, and init says so.
	stderr.Reset()
	path = filepath.Join(t.TempDir(), "config.json")
	args = []string{"init", "--domain", "example.com", "--config", path}
	run(args, &stdout, &stderr, recoveryEnv)
	if first, _, _ := strings.Cut(stderr.String(), "\n"); first != "init: external mode, because INBAI_RECOVERY_PASSWORD is set in the environment" {
		t.Fatalf("first line %q", first)
	}
}

// Docker mode is the default, so it prints no mode line.
func TestInitDockerModePrintsNoModeLine(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	https := fakeHTTPS(t, nil, nil)
	fakeCompose(t, "")
	path := filepath.Join(t.TempDir(), "config.json")
	var stdout, stderr bytes.Buffer
	if code := run(dockerInitArgs(path, recovery, https), &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "mode, because") {
		t.Fatalf("stderr %s", stderr.String())
	}
}

func TestInitValidatesHostname(t *testing.T) {
	for _, bad := range []string{"mail", "-x.example.com", "mail_1.example.com", "a b.example.com", "192.0.2.1", "", ".", "mail.example.com/x"} {
		t.Run(bad, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			var stdout, stderr bytes.Buffer
			args := []string{"init", "--domain", "example.com", "--config", path, "--hostname", bad}
			if code := run(args, &stdout, &stderr, noEnv); code != 2 {
				t.Fatalf("exit %d stderr %s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "--hostname must be a DNS host name") {
				t.Fatalf("stderr %q", stderr.String())
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("wrote the config: %v", err)
			}
		})
	}
}

func TestInitLowercasesHostname(t *testing.T) {
	recovery := fakeRecovery(t, &recoveryState{keySecret: "shown-once"})
	path := filepath.Join(t.TempDir(), "config.json")
	var stdout, stderr bytes.Buffer
	args := []string{"init", "--domain", "example.com", "--config", path, "--url", recovery.URL, "--hostname", " MX.Example.COM. "}
	if code := run(args, &stdout, &stderr, recoveryEnv); code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	cfg, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hostname != "mx.example.com" {
		t.Fatalf("hostname %q", cfg.Hostname)
	}
}
