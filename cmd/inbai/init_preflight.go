// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/internal/doctor"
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
	// preflightHostIPs lists the unicast addresses of this host's interfaces.
	preflightHostIPs = hostIPs
	// preflightDialOutbound returns nil when the outbound target accepts a
	// connection.
	preflightDialOutbound = dialOutbound
	// preflightProbe resolves names for the reverse DNS check.
	preflightProbe doctor.Probe = doctor.Live()
)

// dialOutbound connects to address over IPv4 only. Stalwart sends from a
// container on a Compose network without IPv6, so its mail leaves over IPv4,
// and a host whose IPv6 route is open says nothing about that path.
func dialOutbound(ctx context.Context, address string) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

func dialLocal(ctx context.Context, address string) error {
	conn, err := (&net.Dialer{Timeout: preflightPortTimeout}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

// hostIPs returns the IP address of every interface of this host.
func hostIPs() ([]net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	for _, a := range addrs {
		switch v := a.(type) {
		case *net.IPNet:
			ips = append(ips, v.IP)
		case *net.IPAddr:
			ips = append(ips, v.IP)
		}
	}
	return ips, nil
}

// maxExtraAddresses bounds how many host addresses besides loopback are
// dialled per port, so a host with thousands of addresses cannot make the
// check slow. Addresses past the bound are not checked.
const maxExtraAddresses = 32

// preflightHosts returns the addresses the port check dials, loopback first.
// Docker publishes a port on 0.0.0.0 and on [::], so a listener on any
// address of the host stops it. A listener on 0.0.0.0 answers on 127.0.0.1
// already; the other addresses catch a listener bound to one address only.
// It takes the IPv4 and IPv6 addresses that need no zone: global and
// unique-local unicast, and ::1. Link-local addresses need a zone and are
// skipped. When the interfaces cannot be listed, only loopback is checked.
func preflightHosts() []string {
	hosts := []string{"127.0.0.1"}
	ips, err := preflightHostIPs()
	if err != nil {
		return hosts
	}
	seen := map[string]bool{"127.0.0.1": true}
	var v4, v6 []string
	for _, ip := range ips {
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() {
			continue
		}
		s := ip.String()
		switch {
		case ip.To4() != nil:
			if ip.IsLoopback() {
				continue // all of 127.0.0.0/8 is the loopback 127.0.0.1 covers
			}
			if !seen[s] {
				seen[s] = true
				v4 = append(v4, s)
			}
		case ip.IsLoopback() || ip.IsGlobalUnicast():
			if !seen[s] {
				seen[s] = true
				v6 = append(v6, s)
			}
		}
	}
	extra := append(v4, v6...)
	if len(extra) > maxExtraAddresses {
		extra = extra[:maxExtraAddresses]
	}
	return append(hosts, extra...)
}

// preflightResult is one entry of the "preflight" array in init --json.
type preflightResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// portsBusyError is the hard failure of the port check.
type portsBusyError struct{ busy []busyPort }

func (e *portsBusyError) Error() string {
	var b strings.Builder
	for _, bp := range e.busy {
		p := bp.port
		hint := ""
		if p != 80 && p != 443 {
			hint = " (SMTP; --smtp-port moves it)"
		}
		fmt.Fprintf(&b, "port %d is already in use on this host%s: something answers on %s. See what holds it: sudo ss -ltnp 'sport = :%d'\n", p, hint, bp.address, p)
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
// when a port is taken. Everything else is a warning in the results. serverIPv4
// is the address the mail host name resolves to, when that is exactly one public
// IPv4 address and an interface of this host has it, and "" otherwise.
func runPreflight(ctx context.Context, opts preflightOptions) (results []preflightResult, serverIPv4 string, err error) {
	ctx, cancel := context.WithTimeout(ctx, preflightBudget)
	defer cancel()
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
		return results, "", &portsBusyError{busy: busy}
	} else if ctx.Err() != nil {
		add(preflightResult{"ports", preflightSkipped, "ran out of time"})
	} else {
		add(preflightResult{"ports", preflightOK, "ports " + portList(ports) + " are free"})
	}

	add(checkOutboundSMTP(ctx))
	reverse, ips := checkReverseDNS(ctx, opts.Hostname)
	add(reverse)
	return results, ownPublicIPv4(ips), nil
}

// notPublicIPv4 lists IPv4 ranges that are not public and that net.IP does not
// classify. It mirrors the IPv4 entries of blockedPrefixes in
// internal/events/webhook.go.
var notPublicIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved, includes broadcast
}

// ownPublicIPv4 returns the address when ips holds exactly one, it is a public
// IPv4 address, and an interface of this host has it. Otherwise it returns "".
// A private, carrier-grade NAT, or reserved address is not public.
// The name may still point at another server, for example the old one during a
// move, and init must not tell the operator to publish that address. A host
// behind NAT does not have its public address on an interface, so it gets "".
func ownPublicIPv4(ips []net.IP) string {
	if len(ips) != 1 {
		return ""
	}
	ip := ips[0].To4()
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return ""
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return ""
	}
	for _, prefix := range notPublicIPv4 {
		if prefix.Contains(addr) {
			return ""
		}
	}
	own, err := preflightHostIPs()
	if err != nil {
		return ""
	}
	for _, candidate := range own {
		if candidate.Equal(ip) {
			return ip.String()
		}
	}
	return ""
}

// reverseDNSWarned reports whether the preflight warned about the mail host's
// address or its reverse DNS.
func reverseDNSWarned(results []preflightResult) bool {
	for _, r := range results {
		if r.Name == "reverse-dns" && r.Status == preflightWarning {
			return true
		}
	}
	return false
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

// busyPort is a port something listens on, and the address that answered.
type busyPort struct {
	port    int
	address string // host:port of the first address in preflightHosts order that answered
}

// busyPorts returns the ports something already listens on, in the order of
// ports. init usually runs as a normal user, who cannot bind ports below
// 1024, so it dials instead of listening: an accepted connection means a
// listener. It dials every port on every address of preflightHosts at once.
// The dials share ctx, and each also stops after preflightPortTimeout.
func busyPorts(ctx context.Context, ports []int) []busyPort {
	hosts := preflightHosts()
	var uniq []int
	seen := map[int]bool{}
	for _, p := range ports {
		if !seen[p] {
			seen[p] = true
			uniq = append(uniq, p)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	hit := make([][]bool, len(uniq))
	var wg sync.WaitGroup
	for i, p := range uniq {
		hit[i] = make([]bool, len(hosts))
		for j, h := range hosts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				hit[i][j] = preflightDialLocal(ctx, net.JoinHostPort(h, strconv.Itoa(p))) == nil
			}()
		}
	}
	wg.Wait()
	var busy []busyPort
	for i, p := range uniq {
		for j, h := range hosts {
			if hit[i][j] {
				busy = append(busy, busyPort{p, net.JoinHostPort(h, strconv.Itoa(p))})
				break
			}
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
	if err := preflightDialOutbound(dialCtx, preflightMXTarget); err != nil {
		return preflightResult{name, preflightWarning, "outbound port 25 looks blocked over IPv4. Mail to other servers will not be delivered until your provider opens it or you set a relay with inbai domain relay. See \"If outbound port 25 is blocked\" in docs/guides/public-host.md."}
	}
	return preflightResult{name, preflightOK, "outbound port 25 is open over IPv4"}
}

// checkReverseDNS checks the reverse DNS of the mail host's addresses. It also
// returns the IPv4 addresses the mail host resolves to.
func checkReverseDNS(ctx context.Context, host string) (preflightResult, []net.IP) {
	const name = "reverse-dns"
	if ctx.Err() != nil {
		return preflightResult{name, preflightSkipped, "ran out of time"}, nil
	}
	ips, err := doctor.IPv4Addresses(ctx, host, preflightProbe)
	if err != nil {
		return preflightResult{name, preflightWarning, fmt.Sprintf("could not look up %s (%v). Run inbai doctor after init to check reverse DNS.", host, err)}, nil
	}
	if len(ips) == 0 {
		return preflightResult{name, preflightWarning, fmt.Sprintf("%s does not resolve yet. DNS is not published yet; inbai doctor checks reverse DNS later.", host)}, nil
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
		return preflightResult{name, preflightWarning, strings.Join(problems, "; ") + ". Receivers such as Gmail reject or junk mail from a host without matching reverse DNS. Set it to " + host + " at your VPS provider."}, ips
	}
	return preflightResult{name, preflightOK, "reverse DNS of " + ipList(ips) + " matches " + host}, ips
}

func ipList(ips []net.IP) string {
	var s []string
	for _, ip := range ips {
		s = append(s, ip.String())
	}
	return strings.Join(s, ", ")
}
