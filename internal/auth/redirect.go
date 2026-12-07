// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// MaxRedirectURI is the longest redirect URI accepted, in bytes.
const MaxRedirectURI = 2000

// ErrRedirect is returned when a redirect URI breaks the rules of CheckRedirectURI.
var ErrRedirect = errors.New("redirect URI is not allowed")

// loopbackRedirectHosts are the hosts an http redirect URI may name, as url.URL.Hostname
// returns them. A native client listens on one of them on a port it picks.
var loopbackRedirectHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}

// CheckRedirectURI reports whether raw may be a redirect URI. It must be an absolute https
// URL, or an http URL whose host is localhost, 127.0.0.1, or [::1]. It has no fragment, no
// user name or password, and no character outside printable ASCII. Its host is letters,
// digits, dots, and hyphens, or an IP address. When hosts is not empty, the host must be one
// of them. Other schemes are refused.
func CheckRedirectURI(raw string, hosts []string) error {
	if raw == "" || len(raw) > MaxRedirectURI {
		return fmt.Errorf("%w: a redirect URI is 1 to %d bytes", ErrRedirect, MaxRedirectURI)
	}
	for _, r := range raw {
		if r <= ' ' || r >= 0x7f {
			return fmt.Errorf("%w: a redirect URI has no space, control, or non-ASCII character", ErrRedirect)
		}
	}
	if strings.Contains(raw, "#") {
		return fmt.Errorf("%w: a redirect URI has no fragment", ErrRedirect)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return fmt.Errorf("%w: a redirect URI is an absolute URL with a host", ErrRedirect)
	}
	if u.User != nil || strings.Contains(u.Host, "@") {
		return fmt.Errorf("%w: a redirect URI has no user name or password", ErrRedirect)
	}
	switch {
	case strings.HasPrefix(raw, "https://"):
	case strings.HasPrefix(raw, "http://"):
		if !loopbackRedirectHosts[u.Hostname()] {
			return fmt.Errorf("%w: http is allowed only for localhost, 127.0.0.1, and [::1]; use https", ErrRedirect)
		}
	default:
		return fmt.Errorf("%w: a redirect URI uses https, or http on a loopback host", ErrRedirect)
	}
	if !plainAuthority(u.Host) {
		return fmt.Errorf("%w: the host of a redirect URI is a DNS name or an IP address, with an optional port", ErrRedirect)
	}
	if len(hosts) > 0 && !hostListed(u.Hostname(), hosts) {
		return fmt.Errorf("%w: this server sends sign-ins back only to %s", ErrRedirect, strings.Join(hosts, ", "))
	}
	return nil
}

// RedirectMatches reports whether requested is one of registered. The comparison is the whole
// string, with no prefix, wildcard, or case folding, except that for an http URI on a loopback
// host the port is left out on both sides: a native client picks a free port each time.
// requested must also pass CheckRedirectURI before it is used.
func RedirectMatches(registered []string, requested string) bool {
	plain, loopback := withoutLoopbackPort(requested)
	for _, candidate := range registered {
		if candidate == requested {
			return true
		}
		if !loopback {
			continue
		}
		if other, ok := withoutLoopbackPort(candidate); ok && other == plain {
			return true
		}
	}
	return false
}

// withoutLoopbackPort returns raw without its port when raw is an http URI on a loopback host.
// ok is false for any other URI.
func withoutLoopbackPort(raw string) (string, bool) {
	rest, ok := strings.CutPrefix(raw, "http://")
	if !ok {
		return "", false
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	authority, tail := rest[:end], rest[end:]
	host, port := authority, ""
	if strings.HasPrefix(authority, "[") {
		closing := strings.Index(authority, "]")
		if closing < 0 {
			return "", false
		}
		host, port = authority[:closing+1], authority[closing+1:]
	} else if colon := strings.LastIndex(authority, ":"); colon >= 0 {
		host, port = authority[:colon], authority[colon:]
	}
	if port != "" {
		digits := strings.TrimPrefix(port, ":")
		if digits == port || digits == "" || strings.Trim(digits, "0123456789") != "" {
			return "", false
		}
	}
	if !loopbackRedirectHosts[strings.Trim(host, "[]")] {
		return "", false
	}
	return "http://" + host + tail, true
}

// plainAuthority reports whether a URL host, with its optional port, is a DNS name of letters,
// digits, dots, and hyphens, or a bracketed IPv6 address, followed by an optional port of digits.
// Such a host can be named in a Content-Security-Policy and in a page as it is.
func plainAuthority(authority string) bool {
	host, port := authority, ""
	if strings.HasPrefix(authority, "[") {
		closing := strings.Index(authority, "]")
		if closing < 0 {
			return false
		}
		host, port = authority[1:closing], authority[closing+1:]
		if host == "" || strings.Trim(strings.ToLower(host), "0123456789abcdef:.") != "" {
			return false
		}
	} else {
		if colon := strings.LastIndex(authority, ":"); colon >= 0 {
			host, port = authority[:colon], authority[colon:]
		}
		if host == "" || strings.HasPrefix(host, ".") || strings.HasPrefix(host, "-") ||
			strings.Trim(strings.ToLower(host), "abcdefghijklmnopqrstuvwxyz0123456789.-") != "" {
			return false
		}
	}
	if port == "" {
		return true
	}
	digits, ok := strings.CutPrefix(port, ":")
	return ok && digits != "" && len(digits) <= 5 && strings.Trim(digits, "0123456789") == ""
}

func hostListed(host string, hosts []string) bool {
	host = strings.ToLower(host)
	for _, allowed := range hosts {
		if strings.ToLower(allowed) == host {
			return true
		}
	}
	return false
}
