// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Impakta-io/inbai/internal/config"
	"github.com/Impakta-io/inbai/internal/doctor"
)

// Preflight statuses in the init --json payload.
const (
	preflightOK      = "ok"
	preflightWarning = "warning"
	preflightSkipped = "skipped"
)

const (
	preflightBudget      = 15 * time.Second
	preflightPortTimeout = time.Second
	preflightMXTimeout   = 5 * time.Second
)

// Network access for the preflight checks. Tests replace these.
var (
	// preflightMXTarget is a well-known public mail server. The check opens a
	// TCP connection to it and closes it. It reads and sends nothing.
	preflightMXTarget = "gmail-smtp-in.l.google.com:25"
	// preflightDialLocal returns nil when something accepts connections at
	// address on this host.
	preflightDialLocal = dialLocal
	// preflightProbe resolves names and dials the outbound target.
	preflightProbe doctor.Probe = doctor.Live()
)

func dialLocal(ctx context.Context, address string) error {
	conn, err := (&net.Dialer{Timeout: preflightPortTimeout}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

// preflightResult is one entry of the "preflight" array in init --json.
type preflightResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// portsBusyError is the hard failure of the port check.
type portsBusyError struct{ ports []int }

func (e *portsBusyError) Error() string {
	var b strings.Builder
	for _, p := range e.ports {
		hint := ""
		if p != 80 && p != 443 {
			hint = " (SMTP; --smtp-port moves it)"
		}
		fmt.Fprintf(&b, "port %d is already in use on this host%s. See what holds it: sudo ss -ltnp 'sport = :%d'\n", p, hint, p)
	}
	b.WriteString("Free the port and run init again. Nothing was started, and no stack files were written.")
	return b.String()
}

type preflightOptions struct {
	Hostname string // mail hostname, already defaulted
	SMTPPort int    // the port SMTP is published on
	// AlreadyPublic skips the port check: the stack's own containers hold the ports.
	AlreadyPublic bool
	Progress      io.Writer // nil prints nothing
}

// alreadyPublicInstall reports whether this host already runs a public stack
// made by init, so its own containers hold ports 25, 80 and 443. A config with
// the public URL init --public wrote, which matches the stack's Caddyfile,
// says so. A public URL set by hand for the operator's own reverse proxy does
// not. An older inbai wrote no public URL, so the stack's .env is read too:
// the public profile, or an SMTP or HTTPS port published on every interface,
// means the same. A local install binds both to 127.0.0.1. init without
// --public uses the same test to refuse to switch a public host to local.
func alreadyPublicInstall(existing config.File, stackDir string) bool {
	if stackDir == "" {
		return false
	}
	if existing.StackDir != "" && initWrotePublicURL(existing.PublicURL, stackDir) {
		return true
	}
	env := filepath.Join(stackDir, ".env")
	if readEnvValue(env, "COMPOSE_PROFILES") == "public" {
		return true
	}
	for _, key := range []string{"SMTP_BIND", "HTTPS_BIND"} {
		if v := readEnvValue(env, key); v != "" && !strings.HasPrefix(v, "127.0.0.1:") {
			return true
		}
	}
	return false
}

// runPreflight checks the host for init --public. It returns an error only
// when a port is taken. Everything else is a warning in the results.
func runPreflight(ctx context.Context, opts preflightOptions) ([]preflightResult, error) {
	ctx, cancel := context.WithTimeout(ctx, preflightBudget)
	defer cancel()
	var results []preflightResult
	add := func(r preflightResult) {
		results = append(results, r)
		if r.Status == preflightWarning {
			progress(opts.Progress, "Preflight warning: %s\n", r.Detail)
		} else {
			progress(opts.Progress, "Preflight %s: %s\n", r.Name, r.Detail)
		}
	}

	ports := []int{opts.SMTPPort, 80, 443}
	if opts.AlreadyPublic {
		add(preflightResult{"ports", preflightSkipped, "this host already runs a public install, so its own containers hold the ports"})
	} else if busy := busyPorts(ctx, ports); len(busy) > 0 {
		return results, &portsBusyError{ports: busy}
	} else if ctx.Err() != nil {
		add(preflightResult{"ports", preflightSkipped, "ran out of time"})
	} else {
		add(preflightResult{"ports", preflightOK, "ports " + portList(ports) + " are free"})
	}

	add(checkOutboundSMTP(ctx))
	add(checkReverseDNS(ctx, opts.Hostname))
	return results, nil
}

// skippedPreflight is the payload when --skip-preflight is set.
func skippedPreflight() []preflightResult {
	const detail = "--skip-preflight"
	return []preflightResult{
		{"ports", preflightSkipped, detail},
		{"outbound-smtp", preflightSkipped, detail},
		{"reverse-dns", preflightSkipped, detail},
	}
}

func portList(ports []int) string {
	var names []string
	seen := map[int]bool{}
	for _, p := range ports {
		if !seen[p] {
			seen[p] = true
			names = append(names, strconv.Itoa(p))
		}
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// busyPorts returns the ports something already listens on. init usually runs
// as a normal user, who cannot bind ports below 1024, so it dials loopback: an
// accepted connection means a listener.
func busyPorts(ctx context.Context, ports []int) []int {
	var busy []int
	seen := map[int]bool{}
	for _, p := range ports {
		if seen[p] || ctx.Err() != nil {
			continue
		}
		seen[p] = true
		if preflightDialLocal(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(p))) == nil {
			busy = append(busy, p)
		}
	}
	return busy
}

func checkOutboundSMTP(ctx context.Context) preflightResult {
	const name = "outbound-smtp"
	if ctx.Err() != nil {
		return preflightResult{name, preflightSkipped, "ran out of time"}
	}
	dialCtx, cancel := context.WithTimeout(ctx, preflightMXTimeout)
	defer cancel()
	if err := preflightProbe.Dial(dialCtx, preflightMXTarget); err != nil {
		return preflightResult{name, preflightWarning, "outbound port 25 looks blocked. Mail to other servers will not be delivered until your provider opens it or you set a relay with inbai domain relay. See \"If outbound port 25 is blocked\" in docs/guides/public-host.md."}
	}
	return preflightResult{name, preflightOK, "outbound port 25 is open"}
}

func checkReverseDNS(ctx context.Context, host string) preflightResult {
	const name = "reverse-dns"
	if ctx.Err() != nil {
		return preflightResult{name, preflightSkipped, "ran out of time"}
	}
	ips, err := doctor.IPv4Addresses(ctx, host, preflightProbe)
	if err != nil {
		return preflightResult{name, preflightWarning, fmt.Sprintf("could not look up %s (%v). Run inbai doctor after init to check reverse DNS.", host, err)}
	}
	if len(ips) == 0 {
		return preflightResult{name, preflightWarning, fmt.Sprintf("%s does not resolve yet. DNS is not published yet; inbai doctor checks reverse DNS later.", host)}
	}
	var problems []string
	for _, ip := range ips {
		names, match, err := doctor.ReverseDNS(ctx, host, ip, preflightProbe)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("the reverse DNS lookup of %s failed (%v)", ip, err))
		case match:
		case len(names) == 0:
			problems = append(problems, fmt.Sprintf("%s has no reverse DNS (PTR) record", ip))
		default:
			problems = append(problems, fmt.Sprintf("the reverse DNS of %s is %s, not %s", ip, strings.Join(names, ", "), host))
		}
	}
	if len(problems) > 0 {
		return preflightResult{name, preflightWarning, strings.Join(problems, "; ") + ". Receivers such as Gmail reject or junk mail from a host without matching reverse DNS. Set it to " + host + " at your VPS provider."}
	}
	return preflightResult{name, preflightOK, "reverse DNS of " + ipList(ips) + " matches " + host}
}

func ipList(ips []net.IP) string {
	var s []string
	for _, ip := range ips {
		s = append(s, ip.String())
	}
	return strings.Join(s, ", ")
}
