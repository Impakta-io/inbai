// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// issuerURL is the base URL inbaid advertises in its OAuth metadata and in the
// WWW-Authenticate header. INBAI_PUBLIC_URL wins over publicUrl in the config
// file. When neither is set it is the listen address over http, as before.
func issuerURL(fromConfig string, getenv func(string) string, addr string) (string, error) {
	raw := strings.TrimSpace(fromConfig)
	name := "publicUrl"
	if getenv != nil {
		if v := strings.TrimSpace(getenv("INBAI_PUBLIC_URL")); v != "" {
			raw, name = v, "INBAI_PUBLIC_URL"
		}
	}
	if raw == "" {
		return "http://" + addr, nil
	}
	u, err := parsePublicURL(raw)
	if err != nil {
		return "", errors.New(name + " " + err.Error())
	}
	return u, nil
}

// parsePublicURL accepts an https URL, or an http URL whose host is loopback,
// with no path beyond "/", no query, no fragment, and no userinfo. It returns
// the URL without a trailing slash.
func parsePublicURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("is not a valid URL")
	}
	if u.Scheme == "" || u.Host == "" || u.Opaque != "" || u.Hostname() == "" {
		return "", errors.New("must be an absolute URL such as https://inbai.example.com")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return "", errors.New("must use https unless the host is localhost, 127.0.0.0/8, or ::1")
		}
	default:
		return "", errors.New("must use https")
	}
	if u.User != nil {
		return "", errors.New("must not contain a username or password")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("must not contain a query")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return "", errors.New("must not contain a fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("must not contain a path")
	}
	return u.Scheme + "://" + u.Host, nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
