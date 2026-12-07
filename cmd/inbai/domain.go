// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Impakta-io/inbai/internal/mailbackend/stalwart"
)

// lookupDNS is the resolver domain add uses. Tests replace it.
var lookupDNS stalwart.Resolver = net.DefaultResolver

func domainAdd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("domain add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	domain := fs.String("domain", "", "domain to publish (default is the domain in the config file)")
	configPath := fs.String("config", "", "config file written by inbai init")
	tlsInsecure := fs.Bool("tls-insecure", false, "skip TLS verification for a server that is not on localhost")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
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
		writef(stderr, "run inbai init before domain add\n")
		return 2
	}
	name := *domain
	if name == "" {
		name = cfg.Domain
	}
	if name == "" {
		writef(stderr, "domain add needs --domain\n")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	client := &stalwart.Client{BaseURL: cfg.StalwartURL, APIKey: cfg.APIKey}
	if *tlsInsecure || loopback(cfg.StalwartURL) {
		client.HTTP = insecureHTTP()
	}
	report, created, err := loadMailRecords(ctx, client, name, true)
	if err != nil {
		writef(stderr, "domain add: %s\n", err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", map[string]any{"zone": report.Zone, "created": created, "checks": report.jsonChecks()})
		return 0
	}
	if created {
		writef(stdout, "Created domain %s in Stalwart.\n\n", name)
	}
	report.print(stdout)
	return 0
}

// mailRecords is the zone Stalwart computed for a domain and what public DNS says about each
// MX and TXT record in it.
type mailRecords struct {
	Zone     string
	Findings []stalwart.Finding
}

// loadMailRecords reads the zone and compares its records with public DNS. With create it
// first creates the domain in Stalwart when Stalwart has none, and says so in created. Without
// create it only reads.
func loadMailRecords(ctx context.Context, client *stalwart.Client, name string, create bool) (report mailRecords, created bool, err error) {
	zone, err := stalwart.ZoneFile(ctx, client, name)
	if create && errors.Is(err, stalwart.ErrDomainNotConfigured) {
		if err = stalwart.CreateDomain(ctx, client, name); err == nil {
			created = true
			zone, err = stalwart.ZoneFile(ctx, client, name)
		}
	}
	if err != nil {
		return mailRecords{}, false, err
	}
	records, err := stalwart.ParseZone(zone)
	if err != nil {
		return mailRecords{}, false, err
	}
	if !strings.HasSuffix(zone, "\n") {
		zone += "\n"
	}
	return mailRecords{Zone: zone, Findings: stalwart.Check(ctx, records, lookupDNS)}, created, nil
}

// print writes the zone, then one status line per record.
func (m mailRecords) print(w io.Writer) {
	writef(w, "%s\n", m.Zone)
	for _, finding := range m.Findings {
		writef(w, "%s %s: %s\n", finding.Name, finding.Type, finding.Status)
	}
}

// jsonChecks is the per-record array domain add --json prints as checks.
func (m mailRecords) jsonChecks() []map[string]string {
	checks := make([]map[string]string, len(m.Findings))
	for i, finding := range m.Findings {
		checks[i] = map[string]string{"name": finding.Name, "type": finding.Type, "status": finding.Status}
	}
	return checks
}

func loopback(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func insecureHTTP() *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // Stalwart's first certificate is self-signed.
	}}
}
