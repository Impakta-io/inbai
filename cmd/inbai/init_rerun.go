// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/keystonelabs-hub/inbai/internal/config"
)

// A rerun of init keeps what the first run stored. A flag left out keeps the
// stored value. A flag given wins, and init prints one line when it changes
// the stored value. A first run has nothing stored and uses the defaults.

// normalHostName lowers the case of name and strips spaces and one trailing dot.
func normalHostName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// storedMailHost is the mail host name an earlier init stored, or "" when
// there is none or it is not a DNS host name.
func storedMailHost(existing config.File) string {
	host := normalHostName(existing.Hostname)
	if !validHostName(host) {
		return ""
	}
	return host
}

// storedAPIHost is the API host name an earlier init --public set up: the
// host in the stack's Caddyfile, when the stored publicUrl is the one init
// wrote for it. It is "" otherwise, as for a publicUrl set by hand.
func storedAPIHost(existing config.File, stackDir string) string {
	if !initWrotePublicURL(existing.PublicURL, stackDir) {
		return ""
	}
	host := normalHostName(caddyfileHost(filepath.Join(stackDir, "Caddyfile")))
	if !validHostName(host) {
		return ""
	}
	return host
}

// noticeChange prints the line init prints when a flag changes a stored value.
func noticeChange(w io.Writer, what, from, to string) {
	writef(w, "init: %s changes from %s to %s\n", what, from, to)
}

// envPort is the port in a value of the stack's .env: "5433", "25" or
// "127.0.0.1:8443". It is 0 when there is none.
func envPort(value string) int {
	if i := strings.LastIndex(value, ":"); i >= 0 {
		value = value[i+1:]
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

// stackPort is one Docker-mode port flag and what the stack's .env stores for it.
type stackPort struct {
	flag  string // the flag name without dashes
	what  string // what the change line calls it
	value *int   // the flag's value; 0 means the default
	def   int    // the default for this run
	// stored is the port in the .env, or 0. keep says a run without the flag
	// may use it: false when the port's form or the mode changes.
	stored int
	keep   bool
}

// keepStackPorts reads the ports a stack's .env stores. For each port flag
// that was not given, it sets the stored port. For a flag that was given and
// differs from the stored port, it prints one change line to w. SMTP keeps its
// stored port only when the mode stays the same, so a first --public still
// moves it to 25 and --local moves it back. With --public, a stored 80 or 443
// is not kept, because Caddy holds those ports.
func keepStackPorts(w io.Writer, stackDir string, public bool, visited map[string]bool, pg, https, smtp, recovery *int) {
	env := filepath.Join(stackDir, ".env")
	httpsBind := readEnvValue(env, "HTTPS_BIND")
	smtpBind := readEnvValue(env, "SMTP_BIND")
	// A local stack binds SMTP to loopback and a public one to every interface.
	smtpWasPublic := smtpBind != "" && !strings.HasPrefix(smtpBind, "127.0.0.1:")
	smtpDefault := 2525
	if public {
		smtpDefault = 25
	}
	ports := []stackPort{
		{flag: "pg-port", what: "PostgreSQL port", value: pg, def: 5433, stored: envPort(readEnvValue(env, "PG_PORT")), keep: true},
		// An older public install published HTTPS on every interface. A rerun moves it to loopback.
		{flag: "https-port", what: "Stalwart HTTPS port", value: https, def: 8443, stored: envPort(httpsBind), keep: strings.HasPrefix(httpsBind, "127.0.0.1:")},
		{flag: "smtp-port", what: "SMTP port", value: smtp, def: smtpDefault, stored: envPort(smtpBind), keep: smtpWasPublic == public},
		{flag: "recovery-port", what: "Stalwart recovery port", value: recovery, def: 8080, stored: envPort(readEnvValue(env, "RECOVERY_PORT")), keep: true},
	}
	for _, p := range ports {
		if p.stored == 0 {
			continue
		}
		if visited[p.flag] {
			given := *p.value
			if given == 0 {
				given = p.def
			}
			if given != p.stored {
				noticeChange(w, p.what, strconv.Itoa(p.stored), strconv.Itoa(given))
			}
			continue
		}
		caddyHolds := public && (p.stored == 80 || p.stored == 443)
		if p.keep && !caddyHolds {
			*p.value = p.stored
		}
	}
}
