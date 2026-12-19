// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend/stalwart"
)

//go:embed stack/compose.yaml
var stackCompose []byte

//go:embed stack/entrypoint.sh
var stackEntrypoint []byte

//go:embed stack/01-inbai.sql
var stackInitSQL []byte

// composeRunner runs docker compose. With out set, it streams the command's
// output there and returns no bytes. Otherwise it returns the combined output.
type composeRunner func(ctx context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error)

type urlWaiter func(ctx context.Context, rawURL string, insecure bool) error

var (
	runCompose   composeRunner = execDockerCompose
	waitForURL   urlWaiter     = pollURL
	pollInterval               = 500 * time.Millisecond
	// pullTimeout bounds the image pull. readyTimeout bounds everything after it.
	pullTimeout  = 30 * time.Minute
	readyTimeout = 5 * time.Minute
)

type dockerInitOptions struct {
	Domain       string
	Hostname     string
	StackDir     string
	Project      string
	Public       bool
	APIHost      string // the host name Caddy serves for inbaid in public mode
	PGPort       int
	HTTPSPort    int
	SMTPPort     int
	RecoveryPort int
	StalwartURL  string
	Existing     config.File
	Progress     io.Writer

	// OperatorPassword is set on operator@<domain>. ResetOperatorPassword
	// also sets it when that account already exists.
	OperatorPassword      string
	ResetOperatorPassword bool
}

type dockerInitResult struct {
	Bootstrap   stalwart.Result
	DatabaseURL string
	StalwartURL string
	StackDir    string
	// Caddy is what a run without --public did with a Caddy container left by
	// an earlier --public run: caddyNone, caddyRemoved or caddyFailed.
	Caddy string
}

func (o *dockerInitOptions) applyDefaults() error {
	if o.PGPort == 0 {
		o.PGPort = 5433
	}
	if o.RecoveryPort == 0 {
		o.RecoveryPort = 8080
	}
	// Stalwart's HTTPS stays on loopback in both modes. In public mode Caddy
	// holds the host's port 443, so Stalwart cannot use it there either.
	if o.HTTPSPort == 0 {
		o.HTTPSPort = 8443
	}
	if o.SMTPPort == 0 {
		o.SMTPPort = 2525
		if o.Public {
			o.SMTPPort = 25
		}
	}
	if o.Public && o.APIHost == "" {
		return fmt.Errorf("public mode needs an API host name")
	}
	for _, p := range []struct {
		name string
		port int
	}{
		{"pg-port", o.PGPort},
		{"https-port", o.HTTPSPort},
		{"smtp-port", o.SMTPPort},
		{"recovery-port", o.RecoveryPort},
	} {
		if p.port < 1 || p.port > 65535 {
			return fmt.Errorf("--%s must be between 1 and 65535", p.name)
		}
		if o.Public && (p.port == 80 || p.port == 443) {
			return fmt.Errorf("--%s %d is taken by Caddy with --public; choose another port", p.name, p.port)
		}
	}
	if o.StalwartURL == "" {
		o.StalwartURL = httpsURLForPort(o.HTTPSPort)
	}
	return nil
}

func initDockerStack(ctx context.Context, opts dockerInitOptions) (dockerInitResult, error) {
	if err := opts.applyDefaults(); err != nil {
		return dockerInitResult{}, err
	}
	if opts.OperatorPassword == "" {
		return dockerInitResult{}, fmt.Errorf("operator password is empty")
	}
	if out, err := runCompose(ctx, ".", nil, nil, "version"); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return dockerInitResult{}, fmt.Errorf("docker compose is required to start the local stack (%v: %s); install Docker or pass --url with %s", err, msg, recoveryPasswordEnv)
		}
		return dockerInitResult{}, fmt.Errorf("docker compose is required to start the local stack (%v); install Docker or pass --url with %s", err, recoveryPasswordEnv)
	}

	pgPassword, err := resolvePGPassword(opts.StackDir, opts.Existing)
	if err != nil {
		return dockerInitResult{}, err
	}
	project := strings.TrimSpace(opts.Project)
	if project == "" {
		project = readEnvValue(filepath.Join(opts.StackDir, ".env"), "COMPOSE_PROJECT_NAME")
	}
	if project == "" {
		project = "inbai"
	}

	caddy := ""
	restartCaddy := false
	services := "PostgreSQL and Stalwart"
	if opts.Public {
		upstream, note := caddyUpstream(opts.Existing.APIURL)
		if note != "" {
			progress(opts.Progress, "%s\n", note)
		}
		caddy = caddyfileFor(opts.APIHost, upstream)
		// Compose does not recreate Caddy when only the bind-mounted file
		// changed, so a rerun that rewrites it restarts Caddy at the end.
		if prev, err := os.ReadFile(filepath.Join(opts.StackDir, "Caddyfile")); err == nil {
			restartCaddy = string(prev) != caddy
		}
		services = "PostgreSQL, Stalwart, and Caddy"
	}
	if err := writeStackFiles(opts.StackDir, stackEnv(project, pgPassword, opts), caddy); err != nil {
		return dockerInitResult{}, fmt.Errorf("write stack files: %w", err)
	}
	caddyState := ""
	if !opts.Public {
		caddyState = stopCaddy(ctx, opts.StackDir, opts.Progress)
	}

	// Pull first, with its own timeout, so a slow download is visible and
	// does not use up the time Stalwart has to start.
	progress(opts.Progress, "Pulling the %s images...\n", services)
	pullCtx, cancelPull := context.WithTimeout(ctx, pullTimeout)
	out, err := runCompose(pullCtx, opts.StackDir, nil, opts.Progress, "-f", "compose.yaml", "pull", "--policy", "missing")
	cancelPull()
	if err != nil {
		return dockerInitResult{}, fmt.Errorf("docker compose pull: %w\n%s", err, trimTail(string(out), 2000))
	}

	recoveryPassword, err := randomHex(24)
	if err != nil {
		return dockerInitResult{}, fmt.Errorf("generate recovery password: %w", err)
	}
	stack := dockerStack{
		dir:              opts.StackDir,
		project:          project,
		recoveryURL:      fmt.Sprintf("http://127.0.0.1:%d", opts.RecoveryPort),
		httpsURL:         strings.TrimRight(opts.StalwartURL, "/"),
		recoveryPassword: recoveryPassword,
		progress:         opts.Progress,
	}

	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()

	var boot stalwart.Result
	progress(opts.Progress, "Starting %s with Docker Compose...\n", services)
	err = stack.inRecovery(ctx, []string{"up", "-d"}, func() error {
		progress(opts.Progress, "Bootstrapping domain %s...\n", opts.Domain)
		var err error
		boot, err = stalwart.Bootstrap(ctx, stack.admin(), stalwart.Input{
			Domain:                opts.Domain,
			Hostname:              opts.Hostname,
			OperatorPassword:      opts.OperatorPassword,
			ResetOperatorPassword: opts.ResetOperatorPassword,
			CreateAPIKey:          opts.Existing.APIKey == "",
		})
		return err
	})
	if err != nil {
		return dockerInitResult{}, err
	}

	// The stored key belongs to the Stalwart database that issued it. After
	// docker compose down -v that database is gone. Issue a new key only when
	// Stalwart answers and refuses the old one.
	if opts.Existing.APIKey != "" {
		err := stalwart.CheckAPIKey(ctx, &stalwart.Client{BaseURL: stack.httpsURL, APIKey: opts.Existing.APIKey, HTTP: insecureHTTP()})
		switch {
		case err == nil:
		case errors.Is(err, stalwart.ErrAPIKeyRejected):
			progress(opts.Progress, "Stalwart rejected the stored API key. Issuing a new one...\n")
			err = stack.inRecovery(ctx, []string{"up", "-d", "--force-recreate", "stalwart"}, func() error {
				key, err := stalwart.CreateAPIKey(ctx, stack.admin(), boot.ServiceAccountID)
				boot.APIKey = key
				return err
			})
			if err != nil {
				return dockerInitResult{}, fmt.Errorf("replace the API key Stalwart rejected: %w", err)
			}
		default:
			progress(opts.Progress, "Could not check the stored API key, so it is kept: %v\n", err)
		}
	}

	if restartCaddy {
		restartCaddyService(ctx, opts.StackDir, opts.Progress)
	}

	return dockerInitResult{
		Bootstrap:   boot,
		DatabaseURL: fmt.Sprintf("postgres://stalwart:%s@127.0.0.1:%d/inbai?sslmode=disable", url.QueryEscape(pgPassword), opts.PGPort),
		StalwartURL: opts.StalwartURL,
		StackDir:    opts.StackDir,
		Caddy:       caddyState,
	}, nil
}

// stopCaddy stops and removes the stack's Caddy container after a rerun of init
// without --public. The new .env has no COMPOSE_PROFILES, so Compose no longer
// manages caddy, and the old container would keep ports 80 and 443 and keep
// proxying the API host. "--profile public" makes Compose see the service. The
// caddy volume and the Caddyfile stay for a later --public run. Nothing here
// fails init: no container is the normal local case. It returns caddyNone,
// caddyRemoved or caddyFailed.
func stopCaddy(ctx context.Context, dir string, out io.Writer) string {
	base := []string{"-f", "compose.yaml", "--profile", "public"}
	ids, err := runCompose(ctx, dir, nil, nil, append(base, "ps", "-a", "-q", "caddy")...)
	if err != nil {
		progress(out, "Warning: could not look for a Caddy container from an earlier --public run: %v\n", err)
		return caddyFailed
	}
	if strings.TrimSpace(string(ids)) == "" {
		return caddyNone
	}
	progress(out, "Stopping and removing the Caddy container from an earlier --public run...\n")
	if msg, err := runCompose(ctx, dir, nil, nil, append(base, "rm", "--stop", "--force", "caddy")...); err != nil {
		progress(out, "Warning: could not remove the Caddy container, so it may still serve ports 80 and 443: %v\n%s", err, trimTail(string(msg), 500))
		return caddyFailed
	}
	progress(out, "Caddy is stopped. Its certificate volume and Caddyfile are kept for a later --public run.\n")
	return caddyRemoved
}

// dockerStack is the local Compose stack while init runs.
type dockerStack struct {
	dir              string
	project          string
	recoveryURL      string
	httpsURL         string
	recoveryPassword string
	progress         io.Writer
}

func (s dockerStack) admin() *stalwart.Client {
	return &stalwart.Client{BaseURL: s.recoveryURL, User: "admin", Password: s.recoveryPassword}
}

// inRecovery runs docker compose with upArgs in recovery mode, waits for the
// recovery API, calls fn, and restarts Stalwart in normal mode. It leaves
// recovery mode when a step fails or ctx is cancelled, too.
//
// The recovery container has no restart policy. If init dies before it leaves
// recovery mode, as with kill -9 or a power cut, the container stays stopped
// after a reboot instead of serving the recovery API.
func (s dockerStack) inRecovery(ctx context.Context, upArgs []string, fn func() error) error {
	recoveryEnv := []string{
		"STALWART_RECOVERY_MODE=1",
		"STALWART_RECOVERY_ADMIN=admin:" + s.recoveryPassword,
		"STALWART_RESTART=no",
	}
	fail := func(err error) error {
		progress(s.progress, "Switching Stalwart out of recovery mode...\n")
		if leaveErr := s.leaveRecovery(ctx); leaveErr != nil {
			return errors.Join(err, leaveErr)
		}
		return err
	}
	if out, err := runCompose(ctx, s.dir, recoveryEnv, nil, append([]string{"-f", "compose.yaml"}, upArgs...)...); err != nil {
		err = fmt.Errorf("docker compose up: %w\n%s", err, trimTail(string(out), 2000))
		// Cut short, Compose may have created Stalwart in recovery mode.
		if ctx.Err() != nil {
			return fail(err)
		}
		return err
	}
	progress(s.progress, "Waiting for Stalwart recovery API...\n")
	if err := s.wait(ctx, "Stalwart recovery API", s.recoveryURL+"/jmap/", false); err != nil {
		return fail(err)
	}
	if err := fn(); err != nil {
		return fail(err)
	}
	progress(s.progress, "Switching Stalwart to normal mode...\n")
	if err := s.leaveRecovery(ctx); err != nil {
		return err
	}
	return s.wait(ctx, "Stalwart HTTPS API", s.httpsURL+"/jmap/", true)
}

// errStillInRecovery marks an error after which Stalwart may still run in
// recovery mode.
var errStillInRecovery = errors.New("the Stalwart container may still be in recovery mode; run inbai init again to switch it to normal mode")

// leaveRecoveryTimeout bounds the restart out of recovery mode.
const leaveRecoveryTimeout = time.Minute

// leaveRecovery recreates Stalwart in normal mode. It runs to the end even when
// ctx is cancelled, because an interrupted init must not leave recovery mode on.
func (s dockerStack) leaveRecovery(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveRecoveryTimeout)
	defer cancel()
	normalEnv := []string{
		"STALWART_RECOVERY_MODE=0",
		"STALWART_RECOVERY_ADMIN=",
		"STALWART_RESTART=unless-stopped",
	}
	out, err := runCompose(ctx, s.dir, normalEnv, nil, "-f", "compose.yaml", "up", "-d", "--force-recreate", "stalwart")
	if err != nil {
		return fmt.Errorf("restart stalwart out of recovery mode: %w\n%s\n%w", err, trimTail(string(out), 2000), errStillInRecovery)
	}
	return nil
}

// wait waits for rawURL. When the time runs out, the error carries the end of
// the stack's logs. They are read here, before a restart replaces the container.
func (s dockerStack) wait(ctx context.Context, what, rawURL string, insecure bool) error {
	err := waitForURL(ctx, rawURL, insecure)
	if err == nil {
		return nil
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("wait for %s: %w", what, err)
	}
	logCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state := s.stalwartState(logCtx)
	stalwartLog, stalwartErr := s.serviceLogs(logCtx, "stalwart", 40)
	postgresLog, postgresErr := s.serviceLogs(logCtx, "postgres", 15)

	var b strings.Builder
	fmt.Fprintf(&b, "%s did not answer within %s: %v\n", what, readyTimeout, err)
	if state.text != "" {
		fmt.Fprintf(&b, "%s\n", state.text)
	}
	writeLogSection(&b, "Stalwart log (last 40 lines):", stalwartLog, stalwartErr)
	writeLogSection(&b, "PostgreSQL log (last 15 lines):", postgresLog, postgresErr)

	switch {
	case strings.Contains(postgresLog, "password authentication failed"):
		fmt.Fprintf(&b, "PostgreSQL rejected the password. If an earlier install used Compose project %s, its volumes may hold a different PostgreSQL password.\n", s.project)
		b.WriteString("Removing them deletes that install's mail and accounts. To remove them, run:\n")
		fmt.Fprintf(&b, "  docker compose -p %s -f \"%s\" down -v\n", s.project, filepath.Join(s.dir, "compose.yaml"))
		b.WriteString("Then run inbai init again.")
	case strings.Contains(stalwartLog, "Permission denied"):
		b.WriteString("Stalwart could not write to a path it needs: a mount is not writable by the container user. Check the owner and mode of the mounted directory and of the stack directory, then run inbai init again.")
	case state.exited:
		b.WriteString("Stalwart exited; see its log above.")
	default:
		b.WriteString("Stalwart did not answer in time; see the logs above.")
	}
	return errors.New(b.String())
}

func (s dockerStack) serviceLogs(ctx context.Context, service string, tail int) (string, error) {
	out, err := runCompose(ctx, s.dir, nil, nil, "-f", "compose.yaml", "logs", "--no-color", "--tail", strconv.Itoa(tail), service)
	return lastLines(string(out), tail), err
}

func writeLogSection(b *strings.Builder, heading, log string, err error) {
	b.WriteString(heading + "\n")
	if err != nil {
		fmt.Fprintf(b, "docker compose logs failed: %v\n", err)
	}
	if log == "" {
		log = "(no output)"
	}
	b.WriteString(log + "\n\n")
}

type serviceState struct {
	text   string
	exited bool
}

type composePS struct {
	State    string
	ExitCode int
}

// stalwartState asks Compose for the Stalwart container's state. It returns
// the zero value when Compose cannot say.
func (s dockerStack) stalwartState(ctx context.Context) serviceState {
	out, err := runCompose(ctx, s.dir, nil, nil, "-f", "compose.yaml", "ps", "-a", "--format", "json", "stalwart")
	if err != nil {
		return serviceState{}
	}
	// Compose prints one object, one object per line, or an array.
	var entries []composePS
	trimmed := bytes.TrimSpace(out)
	if bytes.HasPrefix(trimmed, []byte("[")) {
		if json.Unmarshal(trimmed, &entries) != nil {
			return serviceState{}
		}
	} else {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		for dec.More() {
			var e composePS
			if dec.Decode(&e) != nil {
				break
			}
			entries = append(entries, e)
		}
	}
	if len(entries) == 0 || entries[0].State == "" {
		return serviceState{}
	}
	switch e := entries[0]; e.State {
	case "exited", "dead":
		return serviceState{text: fmt.Sprintf("stalwart exited with code %d", e.ExitCode), exited: true}
	case "restarting":
		return serviceState{text: "stalwart is restarting", exited: true}
	default:
		return serviceState{text: "stalwart is " + e.State}
	}
}

// stackEnv is the stack's .env file. Public mode publishes SMTP on all
// interfaces and turns on the caddy service. Stalwart's HTTPS listener stays
// on loopback in both modes: only inbai and inbaid on this host call it.
func stackEnv(project, pgPassword string, opts dockerInitOptions) string {
	smtpBind := fmt.Sprintf("127.0.0.1:%d", opts.SMTPPort)
	if opts.Public {
		smtpBind = fmt.Sprintf("%d", opts.SMTPPort)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "COMPOSE_PROJECT_NAME=%s\n", project)
	if opts.Public {
		b.WriteString("COMPOSE_PROFILES=public\n")
	}
	fmt.Fprintf(&b, "PG_PASSWORD=%s\n", pgPassword)
	fmt.Fprintf(&b, "PG_PORT=%d\n", opts.PGPort)
	fmt.Fprintf(&b, "SMTP_BIND=%s\n", smtpBind)
	fmt.Fprintf(&b, "HTTPS_BIND=127.0.0.1:%d\n", opts.HTTPSPort)
	fmt.Fprintf(&b, "RECOVERY_PORT=%d\n", opts.RecoveryPort)
	b.WriteString("STALWART_RECOVERY_MODE=0\n")
	return b.String()
}

// inbaidUpstream is the address Caddy proxies to unless the stored API URL
// names another loopback address: inbaid serve's default listen address.
var inbaidUpstream = strings.TrimPrefix(config.DefaultAPIURL, "http://")

// loopbackListenAddr returns the host:port of apiURL when it is an http URL
// on a loopback host with a numeric port and nothing else: no user, path,
// query, or fragment. It is the address inbaid must listen on for that API
// URL to work. The result is built from the parsed parts, so it holds only an
// IP address or "localhost", and digits.
func loopbackListenAddr(apiURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	host, portText := u.Hostname(), u.Port()
	if host == "" || portText == "" {
		return "", false
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() || strings.Contains(host, "%") {
			return "", false
		}
	}
	for _, r := range portText {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), true
}

// caddyUpstream is where Caddy proxies to, given the API URL init stores. It
// is that URL's host and port when loopbackListenAddr accepts it, else
// inbaid's default address. note is one plain line for the operator when the
// stored URL is set and Caddy cannot follow it.
func caddyUpstream(apiURL string) (upstream, note string) {
	if strings.TrimSpace(apiURL) == "" {
		return inbaidUpstream, ""
	}
	if addr, ok := loopbackListenAddr(apiURL); ok {
		return addr, ""
	}
	return inbaidUpstream, fmt.Sprintf("Caddy proxies to %s and inbaid must listen there; the API URL %s is not an http loopback address with a port, so Caddy does not follow it.", inbaidUpstream, apiURL)
}

// caddyfile is the Caddy config for public mode. Caddy obtains a certificate
// for apiHost and proxies the routes remote clients use to inbaid. Every other
// path answers 404, so /metrics, /readyz, and the Stalwart ingest hook stay
// local. Caddy's path matcher decodes the path, merges repeated slashes, and
// ignores case before it compares, so an encoded path does not slip past.
// apiHost must have passed validHostName.
func caddyfile(apiHost string) string {
	return caddyfileFor(apiHost, inbaidUpstream)
}

// caddyfileFor is caddyfile with the address Caddy proxies to. upstream must
// have passed loopbackListenAddr or be inbaidUpstream.
func caddyfileFor(apiHost, upstream string) string {
	return `# Written by inbai init --public. A rerun of inbai init replaces this file.
{
	# Caddy runs on the host network, so its admin API would listen on the
	# host's loopback address. Nothing uses it; restart the container to
	# apply a change.
	admin off
}

` + apiHost + ` {
	# Access log: one JSON line per request on standard error, read with
	# docker compose logs caddy. Caddy writes Authorization and Cookie as REDACTED.
	log
	@remote {
		path /mcp /v1/* /oauth/* /.well-known/* /healthz
		not path /v1/hooks /v1/hooks/*
	}
	handle @remote {
		reverse_proxy ` + upstream + `
	}
	handle {
		respond 404
	}
}
`
}

// restartCaddyService restarts Caddy so it reads a rewritten Caddyfile. A
// failure is a warning: the stack is up, and the operator can run the command.
func restartCaddyService(ctx context.Context, dir string, w io.Writer) {
	progress(w, "Restarting Caddy to read the new Caddyfile...\n")
	if out, err := runCompose(ctx, dir, nil, nil, "-f", "compose.yaml", "restart", "caddy"); err != nil {
		progress(w, "Warning: Caddy was not restarted (%v: %s). It still serves the old Caddyfile. Run: cd \"%s\" && docker compose -f compose.yaml restart caddy\n", err, trimTail(string(out), 500), dir)
	}
}

// validHostName reports whether name is a DNS host name with at least two
// labels, of letters, digits, and hyphens. An IP address is not one.
func validHostName(name string) bool {
	if len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	// A top-level label of digits only would make 192.0.2.1 a host name.
	tld := labels[len(labels)-1]
	return strings.Trim(tld, "0123456789") != ""
}

// writeStackFiles writes the stack directory. caddy is the Caddyfile in
// public mode and empty otherwise; an existing Caddyfile is then left alone,
// because the caddy service does not run without the public profile.
func writeStackFiles(dir, envContent, caddy string) error {
	initdbDir := filepath.Join(dir, "initdb")
	if err := os.MkdirAll(initdbDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), stackCompose, 0o644); err != nil {
		return err
	}
	entryPath := filepath.Join(dir, "entrypoint.sh")
	if err := os.WriteFile(entryPath, stackEntrypoint, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(entryPath, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(initdbDir, "01-inbai.sql"), stackInitSQL, 0o644); err != nil {
		return err
	}
	if caddy != "" {
		if err := os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(caddy), 0o644); err != nil {
			return err
		}
	}
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte(envContent), 0o600); err != nil {
		return err
	}
	return os.Chmod(envPath, 0o600)
}

func resolvePGPassword(stackDir string, existing config.File) (string, error) {
	if pw := readEnvValue(filepath.Join(stackDir, ".env"), "PG_PASSWORD"); pw != "" {
		return pw, nil
	}
	if pw := passwordFromDatabaseURL(existing.DatabaseURL); pw != "" {
		return pw, nil
	}
	return randomHex(24)
}

func readEnvValue(path, key string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	prefix := key + "="
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func passwordFromDatabaseURL(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User == nil {
		return ""
	}
	pw, _ := parsed.User.Password()
	return pw
}

func httpsURLForPort(port int) string {
	if port == 443 {
		return "https://127.0.0.1"
	}
	return fmt.Sprintf("https://127.0.0.1:%d", port)
}

func generateOperatorToken() (string, error) {
	raw, err := randomHex(32)
	if err != nil {
		return "", err
	}
	return "inb_" + raw, nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func execDockerCompose(ctx context.Context, dir string, env []string, out io.Writer, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if out != nil {
		cmd.Stdout = out
		cmd.Stderr = out
		return nil, cmd.Run()
	}
	return cmd.CombinedOutput()
}

func pollURL(ctx context.Context, rawURL string, insecure bool) error {
	client := &http.Client{Timeout: 2 * time.Second}
	if insecure {
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // local Stalwart uses a self-signed certificate
		}
	}
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			_ = res.Body.Close()
			return nil
		}
		last = err
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			if last != nil {
				return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func progress(w io.Writer, format string, args ...any) {
	if w != nil {
		_, _ = fmt.Fprintf(w, format, args...)
	}
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func trimTail(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}
