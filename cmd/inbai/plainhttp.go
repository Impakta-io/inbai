// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"net"
	"net/url"
	"strings"
	"sync"

	"github.com/keystonelabs-hub/inbai/internal/config"
)

// plainHTTPWarner writes the plain http warning at most once.
type plainHTTPWarner struct {
	once sync.Once
}

// plainHTTP is the warner for this process, so a command that calls inbaid several times
// warns once. Tests replace it.
var plainHTTP = &plainHTTPWarner{}

// apiBaseURL returns the inbaid URL a command calls: configured, or the default when that
// is empty. When the URL sends a token over plain http to another machine, it writes one
// warning to stderr, once per process. It never refuses the URL.
func apiBaseURL(configured string, stderr io.Writer) string {
	base := configured
	if base == "" {
		base = config.DefaultAPIURL
	}
	plainHTTP.check(base, stderr)
	return base
}

// check writes the warning when base is http and its host is not loopback.
func (w *plainHTTPWarner) check(base string, stderr io.Writer) {
	if !plainRemoteHTTP(base) {
		return
	}
	w.once.Do(func() {
		writef(stderr, "warning: %s is plain http on another machine. Your token travels unencrypted. Use an https URL.\n", base)
	})
}

// plainRemoteHTTP reports whether raw is an http URL whose host is not localhost or a
// loopback address.
func plainRemoteHTTP(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}
