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

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend/stalwart"
)

// lookupDNS is the resolver domain add uses. Tests replace it.
var lookupDNS stalwart.Resolver = net.DefaultResolver

func domainAdd(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("domain add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	domain := fs.String("domain", "", "domain to publish (default is the domain in the config file)")
	open := fs.Bool("open", false, "let agents create inboxes in the domain")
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
	name := strings.ToLower(strings.TrimSpace(*domain))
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
	// The config domain needs no row in inbaid's domain list, so inbaid is asked only for
	// another domain, or to open the config domain.
	var listed *apiDomain
	code := 0
	if !strings.EqualFold(name, cfg.Domain) || *open {
		got, err := registerDomain(ctx, cfg, name, *open, stderr, getenv)
		if err != nil {
			code = 1
		} else {
			listed = &got
		}
	}
	if *asJSON {
		out := map[string]any{"zone": report.Zone, "created": created, "checks": report.jsonChecks()}
		if listed != nil {
			out["domain"] = *listed
		}
		emit(stdout, true, "", out)
		return code
	}
	if created {
		writef(stdout, "Created domain %s in Stalwart.\n\n", name)
	}
	report.print(stdout)
	if listed != nil {
		writef(stdout, "\n%s\n", domainLine(*listed))
	}
	return code
}

// errNotRegistered is returned by registerDomain after it wrote the reason to stderr.
var errNotRegistered = errors.New("domain is not on the server's list")

// registerDomain puts name on the domain list of the running inbaid, and opens it when open
// is true. Without open a domain already on the list keeps its setting, so a rerun is safe.
// On failure it writes what to do to stderr.
func registerDomain(ctx context.Context, cfg config.File, name string, open bool, stderr io.Writer, getenv func(string) string) (apiDomain, error) {
	base := cfg.APIURL
	if base == "" {
		base = config.DefaultAPIURL
	}
	retry := "The domain is in Stalwart, and inbaid does not list it yet. Run the command again: that is safe.\n"
	token, code := resolveAPIToken(base, cfg, stderr, getenv)
	if code != 0 {
		writef(stderr, "%s", retry)
		return apiDomain{}, errNotRegistered
	}
	var set *bool
	if open {
		set = &open
	}
	got, status, err := apiClient{base: base, token: token}.setDomain(ctx, name, set)
	if err != nil {
		if status == 0 {
			writef(stderr, "domain add: inbaid did not answer at %s: %s\n", base, err)
		} else {
			writef(stderr, "domain add: inbaid did not add %s to its domain list: %s\n", name, err)
		}
		writef(stderr, "%s", retry)
		return apiDomain{}, errNotRegistered
	}
	return got, nil
}

// domainLine is one domain as domain add, list, open, and close print it.
func domainLine(domain apiDomain) string {
	state := "operator-only: only the operator creates inboxes in it"
	if domain.Open {
		state = "open: agents may create inboxes in it"
	}
	if domain.Primary {
		state += " (config domain)"
	}
	return domain.Name + " is " + state
}

func domainList(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("domain list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		writef(stderr, "usage: inbai domain list [--config path] [--json]\n")
		fs.PrintDefaults()
	}
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	domains, err := client.domains(ctx)
	if err != nil {
		writef(stderr, "domain list: %s\n", err)
		return 1
	}
	if domains == nil {
		domains = []apiDomain{}
	}
	if *asJSON {
		emit(stdout, true, "", map[string]any{"domains": domains})
		return 0
	}
	for _, domain := range domains {
		writef(stdout, "%s\n", domainLine(domain))
	}
	return 0
}

// domainOpen is inbai domain open and inbai domain close: open says which.
func domainOpen(open bool, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	verb, usage := "close", "usage: inbai domain close [--config path] [--json] <domain>\n"
	if open {
		verb, usage = "open", "usage: inbai domain open [--config path] [--json] <domain>\n"
	}
	fs := flag.NewFlagSet("domain "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		writef(stderr, "%s", usage)
		fs.PrintDefaults()
	}
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	name := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The server adds a domain it does not list, and it does not ask Stalwart about it.
	// domain add creates the domain there, so a name that was never added stops here.
	domains, err := client.domains(ctx)
	if err != nil {
		writef(stderr, "domain %s: %s\n", verb, err)
		return 1
	}
	listed := false
	for _, domain := range domains {
		listed = listed || domain.Name == name
	}
	if !listed {
		writef(stderr, "domain %s: %s is not on this server's domain list. Run inbai domain add --domain %s first.\n", verb, name, name)
		return 1
	}
	got, _, err := client.setDomain(ctx, name, &open)
	if err != nil {
		writef(stderr, "domain %s: %s\n", verb, err)
		return 1
	}
	emit(stdout, *asJSON, domainLine(got)+"\n", got)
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

// recordNeed says whether a host that runs inbAI needs a record of the zone.
type recordNeed int

const (
	// needRequired records make mail work: MX, SPF, DKIM and DMARC.
	needRequired recordNeed = iota
	// needOptional records help but mail works without them.
	needOptional
	// needNotNeeded records serve mail clients and MTA-STS, which inbAI does not use.
	needNotNeeded
)

// clientServices are the SRV services of the zone that only mail clients use.
var clientServices = []string{"_imaps", "_pop3s", "_submissions", "_caldavs", "_carddavs", "_jmap"}

// classifyRecord says whether an inbAI host needs entry. domain is the mail domain and
// mailHost the mail server's host name, both without a trailing dot. A record it does not
// know is optional.
func classifyRecord(domain, mailHost string, entry stalwart.Entry) recordNeed {
	domain = dnsName(domain)
	name := dnsName(entry.Name)
	under := func(label string) bool { return name == label+"."+domain }
	switch entry.Type {
	case "MX":
		if name == domain {
			return needRequired
		}
	case "TXT":
		spf := strings.HasPrefix(strings.ToLower(strings.Trim(entry.Value, `"`)), "v=spf1")
		switch {
		case spf && (name == domain || name == dnsName(mailHost)):
			return needRequired
		case strings.HasSuffix(name, "._domainkey."+domain), under("_dmarc"):
			return needRequired
		case under("_mta-sts"), under("_ua-auto-config"):
			return needNotNeeded
		}
	case "SRV":
		for _, service := range clientServices {
			if under(service + "._tcp") {
				return needNotNeeded
			}
		}
	case "CNAME":
		for _, label := range []string{"autoconfig", "autodiscover", "ua-auto-config", "mta-sts"} {
			if under(label) {
				return needNotNeeded
			}
		}
	}
	return needOptional
}

// zoneRecord is one record of the zone with what DNS says about it and whether it is needed.
type zoneRecord struct {
	entry stalwart.Entry
	// status is the DNS check of an MX or TXT record, or "not checked".
	status string
	need   recordNeed
}

// classify splits the zone into records with their status and need. Each MX and TXT
// record takes the first unused finding with its name and type.
func (m mailRecords) classify(domain, mailHost string) ([]zoneRecord, error) {
	entries, err := stalwart.Entries(m.Zone)
	if err != nil {
		return nil, err
	}
	used := make([]bool, len(m.Findings))
	records := make([]zoneRecord, len(entries))
	for i, entry := range entries {
		records[i] = zoneRecord{entry: entry, status: "not checked", need: classifyRecord(domain, mailHost, entry)}
		for j, finding := range m.Findings {
			if !used[j] && finding.Type == entry.Type && dnsName(finding.Name) == dnsName(entry.Name) {
				used[j] = true
				records[i].status = finding.Status
				break
			}
		}
	}
	return records, nil
}

// initJSONChecks is jsonChecks with "required" on each record, for init --json.
func (m mailRecords) initJSONChecks(domain, mailHost string) []map[string]any {
	records, _ := m.classify(domain, mailHost)
	used := make([]bool, len(records))
	checks := make([]map[string]any, len(m.Findings))
	for i, finding := range m.Findings {
		required := false
		for j, record := range records {
			if !used[j] && record.entry.Type == finding.Type && dnsName(record.entry.Name) == dnsName(finding.Name) {
				used[j] = true
				required = record.need == needRequired
				break
			}
		}
		checks[i] = map[string]any{"name": finding.Name, "type": finding.Type, "status": finding.Status, "required": required}
	}
	return checks
}

// dnsName is name in lower case without a trailing dot.
func dnsName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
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
