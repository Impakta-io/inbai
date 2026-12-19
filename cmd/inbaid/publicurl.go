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
	raw, name := publicURLSetting(fromConfig, getenv)
	if raw == "" {
		return "http://" + addr, nil
	}
	u, err := parsePublicURL(raw)
	if err != nil {
		return "", errors.New(name + " " + err.Error())
	}
	return u, nil
}

// publicURLSetting returns the public URL as set, and the name of the setting it came
// from. INBAI_PUBLIC_URL wins over publicUrl in the config file. raw is empty when neither
// is set.
func publicURLSetting(fromConfig string, getenv func(string) string) (raw, name string) {
	raw = strings.TrimSpace(fromConfig)
	name = "publicUrl"
	if getenv != nil {
		if v := strings.TrimSpace(getenv("INBAI_PUBLIC_URL")); v != "" {
			raw, name = v, "INBAI_PUBLIC_URL"
		}
	}
	return raw, name
}

// listenWarnings is what inbaid prints to stderr when it starts listening on addr. A host
// that is not loopback, including an empty host, 0.0.0.0, and [::], lets other machines
// connect over plain http. Without a public URL the sign-in issuer is then http://addr as
// well, so a second line says so.
func listenWarnings(addr, publicURL string) []string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if loopbackHost(host) {
		return nil
	}
	lines := []string{"warning: inbaid listens on " + addr + ", which other machines can reach. It serves plain http. Make sure only this machine or an HTTPS proxy can connect."}
	if strings.TrimSpace(publicURL) == "" {
		lines = append(lines, "warning: no public URL is set, so sign-in names http://"+addr+" as its issuer. Set publicUrl in the config file or INBAI_PUBLIC_URL to the https URL clients use.")
	}
	return lines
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
