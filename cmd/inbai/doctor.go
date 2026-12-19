// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/internal/doctor"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend/stalwart"
)

// doctorProbe is the network access inbai doctor uses. Tests replace it.
var doctorProbe doctor.Probe = doctor.Live()

// doctorRoundTimeout is how long one round of checks may take.
const doctorRoundTimeout = 2 * time.Minute

// These are the clock and the pause between rounds of doctor --wait. Tests replace them, so
// no test sleeps for real.
var (
	doctorInterval = 20 * time.Second
	doctorNow      = time.Now
	doctorSleep    = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
)

func doctorCmd(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		writef(stderr, "usage: inbai doctor [--domain name] [--config path] [--tls-insecure] [--wait duration] [--json]\n")
		fs.PrintDefaults()
	}
	domain := fs.String("domain", "", "domain to check (default is the domain in the config file)")
	configPath := fs.String("config", "", "config file written by inbai init")
	tlsInsecure := fs.Bool("tls-insecure", false, "skip TLS verification for a server that is not on localhost")
	wait := fs.Duration("wait", 0, "keep checking every 20 seconds until every check is ok or this long has passed, such as 30m (0 checks once)")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *wait < 0 {
		writef(stderr, "doctor: --wait must not be negative\n")
		return 2
	}
	path, err := configFilePath(*configPath)
	if err != nil {
		writef(stderr, "config directory: %s\n", err)
		return 1
	}
	cfg, err := readConfig(path)
	if err != nil {
		writef(stderr, "read config: %s\n", err)
		return 1
	}
	if cfg.APIKey == "" || cfg.StalwartURL == "" {
		writef(stderr, "run inbai init before doctor\n")
		return 2
	}
	name := *domain
	if name == "" {
		name = cfg.Domain
	}
	if name == "" {
		writef(stderr, "doctor needs --domain\n")
		return 2
	}
	client := &stalwart.Client{BaseURL: cfg.StalwartURL, APIKey: cfg.APIKey}
	if *tlsInsecure || loopback(cfg.StalwartURL) {
		client.HTTP = insecureHTTP()
	}
	api := doctorAPI{base: apiBaseURL(cfg.APIURL, stderr), getenv: getenv}
	round := func(ctx context.Context) ([]doctor.Line, error) {
		return doctorRound(ctx, client, cfg, name, api)
	}
	if *wait > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return doctorWait(ctx, round, *wait, *asJSON, stdout, stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), doctorRoundTimeout)
	defer cancel()
	lines, err := round(ctx)
	if err != nil {
		writef(stderr, "doctor: %s\n", err)
		return 1
	}
	printDoctor(stdout, *asJSON, lines)
	if !doctor.Healthy(lines) {
		return 1
	}
	return 0
}

// doctorAPI is where doctor asks inbaid about registration: the base URL and the
// environment the token comes from.
type doctorAPI struct {
	base   string
	getenv func(string) string
}

// doctorRegistrationTimeout bounds the token exchange and the call to inbaid together, so
// a server that hangs does not hold up the other checks. Tests shorten it.
var doctorRegistrationTimeout = 10 * time.Second

// doctorRound runs every check once. An error means the checks could not run at all.
func doctorRound(ctx context.Context, client *stalwart.Client, cfg config.File, name string, api doctorAPI) ([]doctor.Line, error) {
	zone, err := stalwart.ZoneFile(ctx, client, name)
	if errors.Is(err, stalwart.ErrDomainNotConfigured) {
		return []doctor.Line{{Text: fmt.Sprintf("Domain %s: domain is not configured in Stalwart; fix: run inbai domain add --domain %s", name, name)}}, nil
	}
	if err != nil {
		return nil, stalwartDownHint(err, cfg)
	}
	parsed, err := stalwart.ParseZone(zone)
	if err != nil {
		return nil, err
	}
	records := make([]doctor.Record, len(parsed))
	for i, record := range parsed {
		records[i] = doctor.Record{Name: record.Name, Type: record.Type, Value: record.Value}
	}
	lines := doctor.Run(ctx, records, cfg.Hostname, cfg.PublicURL, doctorProbe)
	return append(lines, registrationLine(ctx, cfg, api)), nil
}

// registrationLine says whether agents can register with the connect code. It is always
// ok: registration is on by default, so it informs and never changes the exit code. It
// prints nothing to stderr when it cannot ask inbaid.
func registrationLine(ctx context.Context, cfg config.File, api doctorAPI) doctor.Line {
	notChecked := func(why string) doctor.Line {
		return doctor.Line{OK: true, Text: "Registration: not checked (" + why + ")"}
	}
	ctx, cancel := context.WithTimeout(ctx, doctorRegistrationTimeout)
	defer cancel()
	token, code, _ := lookupAPIToken(ctx, api.base, cfg, api.getenv)
	switch code {
	case 0:
	case 2:
		return notChecked("no operator token or client credentials")
	default:
		return notChecked("no token from inbaid at " + api.base)
	}
	var state apiConnectCode
	status, err := apiClient{base: api.base, token: token}.call(ctx, http.MethodGet, "/v1/connect-code", nil, &state)
	switch {
	case err == nil:
	case status == http.StatusUnauthorized:
		return notChecked("inbaid at " + api.base + " refused the token")
	case status != 0:
		return notChecked(fmt.Sprintf("inbaid at %s answered %d", api.base, status))
	default:
		return notChecked("inbaid does not answer at " + api.base)
	}
	if !state.Enabled {
		return doctor.Line{OK: true, Text: "Registration: off"}
	}
	count := fmt.Sprintf("%d of %d registered", state.Agents, state.AgentLimit)
	if state.AgentLimit == 0 {
		count = fmt.Sprintf("%d registered, no limit", state.Agents)
	}
	return doctor.Line{OK: true, Text: "Registration: on. Anyone with the connect code can register an agent (" + count + "). Turn it off with: inbai connect-code off"}
}

// stalwartDownHint adds the next step when nothing answers at Stalwart's URL in
// Docker mode. A stopped container looks like that, and so does one that an
// interrupted inbai init left in recovery mode.
func stalwartDownHint(err error, cfg config.File) error {
	var dial *net.OpError
	if cfg.StackDir == "" || !errors.As(err, &dial) || dial.Op != "dial" {
		return err
	}
	return fmt.Errorf("%w\nStalwart does not answer at %s. See the stack's state with: docker compose -f \"%s\" ps -a\n"+
		"If Stalwart is stopped or inbai init was interrupted, run inbai init again with the same domain and flags", err, cfg.StalwartURL, filepath.Join(cfg.StackDir, "compose.yaml"))
}

func countOpen(lines []doctor.Line) int {
	n := 0
	for _, line := range lines {
		if !line.OK {
			n++
		}
	}
	return n
}

// doctorWait runs round until every line is ok or wait has passed. It prints the first list in
// full, then only the lines that were not in the previous round. With asJSON it prints
// nothing until the end. A round that fails is reported once and tried again.
func doctorWait(ctx context.Context, round func(context.Context) ([]doctor.Line, error), wait time.Duration, asJSON bool, stdout, stderr io.Writer) int {
	deadline := doctorNow().Add(wait)
	var (
		lines     []doctor.Line
		seen      = map[string]bool{}
		lastErr   string
		haveRun   bool
		announced bool
	)
	for first := true; ; first = false {
		timeout := doctorRoundTimeout
		if remaining := deadline.Sub(doctorNow()); !first && remaining < timeout {
			timeout = remaining
		}
		rctx, cancel := context.WithTimeout(ctx, timeout)
		got, err := round(rctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil && err.Error() != lastErr {
				writef(stderr, "doctor: %s\n", err)
			}
			lastErr = err.Error()
		} else {
			lastErr = ""
			haveRun = true
			lines = got
			next := map[string]bool{}
			for _, line := range got {
				if !asJSON && !seen[line.Text] {
					writef(stdout, "%s\n", line.Text)
				}
				next[line.Text] = true
			}
			seen = next
			if doctor.Healthy(lines) {
				if asJSON {
					printDoctor(stdout, true, lines)
				} else {
					writef(stdout, "All %d checks pass.\n", len(lines))
				}
				return 0
			}
		}
		if ctx.Err() != nil || !doctorNow().Before(deadline) {
			return doctorWaitEnd(ctx, haveRun, lines, lastErr, wait, asJSON, stdout, stderr)
		}
		if haveRun && !announced && !asJSON {
			announced = true
			writef(stdout, "%d checks still open. Waiting up to %s, checking every %s.\n", countOpen(lines), wait, doctorInterval)
		}
		pause := doctorInterval
		if remaining := deadline.Sub(doctorNow()); remaining < pause {
			pause = remaining
		}
		if doctorSleep(ctx, pause) != nil {
			return doctorWaitEnd(ctx, haveRun, lines, lastErr, wait, asJSON, stdout, stderr)
		}
	}
}

// doctorWaitEnd reports a wait that ended with checks still open, or with no round that ran.
func doctorWaitEnd(ctx context.Context, haveRun bool, lines []doctor.Line, lastErr string, wait time.Duration, asJSON bool, stdout, stderr io.Writer) int {
	if lastErr != "" && ctx.Err() == nil {
		// The last round failed, and it was reported only if it was a new error.
		writef(stderr, "doctor: last round failed: %s\n", lastErr)
	}
	if !haveRun {
		if ctx.Err() != nil {
			writef(stderr, "doctor: stopped before any check ran\n")
		}
		return 1
	}
	if asJSON {
		printDoctor(stdout, true, lines)
		return 1
	}
	why := fmt.Sprintf("Time ran out after %s", wait)
	if ctx.Err() != nil {
		why = "Stopped"
	}
	writef(stdout, "%s with %d checks still open:\n", why, countOpen(lines))
	for _, line := range lines {
		if !line.OK {
			writef(stdout, "%s\n", line.Text)
		}
	}
	return 1
}

func printDoctor(stdout io.Writer, asJSON bool, lines []doctor.Line) {
	if asJSON {
		checks := make([]map[string]any, len(lines))
		for i, line := range lines {
			checks[i] = map[string]any{"ok": line.OK, "text": line.Text}
		}
		emit(stdout, true, "", map[string]any{"healthy": doctor.Healthy(lines), "checks": checks})
	} else {
		for _, line := range lines {
			writef(stdout, "%s\n", line.Text)
		}
	}
}
