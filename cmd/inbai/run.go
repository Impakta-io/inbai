// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend/stalwart"
)

const recoveryPasswordEnv = "INBAI_RECOVERY_PASSWORD"

// run dispatches args through the command table in commands.go.
func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return program.Main(args, stdout, stderr, getenv)
}

func writef(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// submissionPortNotice is what init prints when --submission-port is given.
const submissionPortNotice = "--submission-port is ignored: inbAI does not publish SMTP submission; agents send through the API"

// externalReason names what put init in external mode, for messages.
func externalReason(noDocker, url bool) string {
	var why []string
	if url {
		why = append(why, "--url is set")
	}
	if noDocker {
		why = append(why, "--no-docker is set")
	}
	if len(why) == 0 {
		why = append(why, recoveryPasswordEnv+" is set in the environment")
	}
	return strings.Join(why, " and ")
}

// progressWriter is where init prints progress: standard error, or nowhere with --json.
func progressWriter(stderr io.Writer, asJSON bool) io.Writer {
	if asJSON {
		return io.Discard
	}
	return stderr
}

func initCmd(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		writef(stderr, "usage: inbai init --domain name [--public [--api-host name] [--skip-preflight] [--no-service] | --local] [--no-docker] [--url url] [--api-url url] [--hostname name] [--stalwart-url url] [--stack-dir dir] [--config path] [--json]\n")
		fs.PrintDefaults()
	}
	url := fs.String("url", "http://127.0.0.1:8080", "Stalwart recovery API, reachable on the host (skips local Docker setup)")
	domain := fs.String("domain", "", "DNS domain to create")
	hostname := fs.String("hostname", "", "mail hostname (default: keep the stored one, else mail.<domain>)")
	apiURLFlag := fs.String("api-url", "", "inbaid API URL to store for later commands (default: keep the stored one, else http://127.0.0.1:8787)")
	stalwartURL := fs.String("stalwart-url", "", "Stalwart URL to store for later commands")
	configPath := fs.String("config", "", "config file to write (default inbai/config.json in the user config directory)")
	stackDir := fs.String("stack-dir", "", "directory for local Docker Compose files (default <config-dir>/stack)")
	public := fs.Bool("public", false, "in Docker mode, publish SMTP (25) on all interfaces and serve the API with Caddy on 80 and 443 (Linux host)")
	apiHostFlag := fs.String("api-host", "", "host name Caddy serves the API on with --public (default: keep the one init --public stored, else api.<domain>)")
	noService := fs.Bool("no-service", false, "with --public, do not install inbaid as a systemd service")
	local := fs.Bool("local", false, "in Docker mode, switch a public install back to a local trial: SMTP on loopback, Caddy removed, the publicUrl --public wrote cleared")
	pgPort := fs.Int("pg-port", 0, "local PostgreSQL port in Docker mode (default: keep the stored one, else 5433)")
	httpsPort := fs.Int("https-port", 0, "Stalwart HTTPS port on 127.0.0.1 in Docker mode (default: keep the stored one, else 8443)")
	smtpPort := fs.Int("smtp-port", 0, "Stalwart SMTP port in Docker mode (default: keep the stored one while the mode stays the same, else 2525, or 25 with --public)")
	// --submission-port is kept so existing scripts still parse. It does nothing.
	fs.Int("submission-port", 0, "deprecated and ignored: inbAI does not publish SMTP submission")
	recoveryPort := fs.Int("recovery-port", 0, "Stalwart recovery port in Docker mode (default: keep the stored one, else 8080)")
	skipPreflight := fs.Bool("skip-preflight", false, "with --public, do not check ports 25, 80 and 443, outbound port 25 and reverse DNS first")
	noDocker := fs.Bool("no-docker", false, "connect to an already-running Stalwart instead of starting Docker Compose")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *domain == "" {
		writef(stderr, "init needs --domain\n")
		return 2
	}
	apiURL := strings.TrimSpace(*apiURLFlag)
	if apiURL != "" {
		var ok bool
		if apiURL, ok = checkAPIURL(apiURL); !ok {
			writef(stderr, "init: --api-url must be an http or https URL\n")
			return 2
		}
	}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	if visited["submission-port"] {
		writef(stderr, "%s\n", submissionPortNotice)
	}

	password := ""
	if getenv != nil {
		password = getenv(recoveryPasswordEnv)
	}
	useExternal := *noDocker || visited["url"] || password != ""
	if useExternal && password == "" {
		writef(stderr, "init needs %s\n", recoveryPasswordEnv)
		return 2
	}
	// An empty mail host stays empty: Bootstrap and the Docker stack default it to mail.<domain>.
	// A rerun without --hostname takes the stored one once the config is read.
	mailHostname := normalHostName(*hostname)
	if visited["hostname"] && !validHostName(mailHostname) {
		writef(stderr, "init: --hostname must be a DNS host name such as mail.example.com, got %q\n", *hostname)
		return 2
	}
	if useExternal {
		var dockerOnly []string
		for _, name := range []string{"public", "stack-dir", "pg-port", "https-port", "smtp-port", "recovery-port"} {
			if visited[name] {
				dockerOnly = append(dockerOnly, "--"+name)
			}
		}
		if len(dockerOnly) > 0 {
			verb := "needs"
			if len(dockerOnly) > 1 {
				verb = "need"
			}
			writef(stderr, "init: %s %s Docker mode, but init runs in external mode because %s. Drop %s, or unset %s and drop --url and --no-docker to use Docker mode\n",
				strings.Join(dockerOnly, ", "), verb, externalReason(*noDocker, visited["url"]), strings.Join(dockerOnly, ", "), recoveryPasswordEnv)
			return 2
		}
	}
	// Docker mode is the default and says nothing. External mode says what chose it,
	// because a variable left in the shell is enough.
	if useExternal {
		writef(progressWriter(stderr, *asJSON), "init: external mode, because %s\n", externalReason(*noDocker, visited["url"]))
	}
	// apiHost is set only when this run serves the API publicly with Caddy. Without
	// --api-host it is set after the config is read, because a rerun keeps the stored one.
	apiHost := normalHostName(*apiHostFlag)
	if visited["api-host"] && (!*public || useExternal) {
		writef(stderr, "init: --api-host needs --public in Docker mode\n")
		return 2
	}
	if apiHost != "" && !validHostName(apiHost) {
		writef(stderr, "init: --api-host must be a DNS host name such as api.example.com, got %q\n", apiHost)
		return 2
	}
	if msg := localFlagProblem(*local, *public, useExternal); msg != "" {
		writef(stderr, "init: %s\n", msg)
		return 2
	}

	path := *configPath
	if path == "" {
		var err error
		path, err = configFilePath("")
		if err != nil {
			writef(stderr, "config directory: %s\n", err)
			return 1
		}
	}
	existing, err := readStoredConfig(path)
	if err != nil {
		writef(stderr, "read config: %s\n", err)
		return 1
	}
	if apiURL != "" {
		// The stored API URL decides where Caddy proxies with --public.
		existing.APIURL = apiURL
	}
	if existing.OperatorToken == "" && getenv != nil {
		if supplied := strings.TrimSpace(getenv("INBAI_OPERATOR_TOKEN")); supplied != "" {
			if err := config.CheckOperatorToken(supplied); err != nil {
				writef(stderr, "init: %s\n", err)
				return 2
			}
		}
	}
	if existing.Domain != "" && existing.Domain != *domain {
		writef(stderr, "config already records domain %s\n", existing.Domain)
		return 1
	}
	stackPath := initStackDir(*stackDir, existing.File, path)
	toLocal, ok := planLocalSwitch(existing.File, stackPath, !useExternal, *public, *local)
	if !ok {
		writef(stderr, "%s", publicRerunRefusal)
		return 2
	}
	// A rerun keeps what the first run stored. A flag that is given wins, and init
	// says when it changes a stored value. A first run has nothing stored. This comes
	// before the public preflight, which checks the mail host name and the SMTP port.
	if stored := storedMailHost(existing.File); stored != "" {
		if mailHostname == "" {
			mailHostname = stored
		} else if mailHostname != stored {
			noticeChange(stderr, "mail host name", stored, mailHostname)
		}
	}
	if *public && !useExternal {
		stored := storedAPIHost(existing.File, stackPath)
		switch {
		case apiHost == "" && stored != "":
			apiHost = stored
		case apiHost == "":
			apiHost = "api." + strings.ToLower(strings.TrimSuffix(*domain, "."))
		case stored != "" && apiHost != stored:
			noticeChange(stderr, "API host name", stored, apiHost)
		}
		if !validHostName(apiHost) {
			writef(stderr, "init: --api-host must be a DNS host name such as api.example.com, got %q\n", apiHost)
			return 2
		}
	}
	if !useExternal && existing.Domain != "" {
		keepStackPorts(stderr, stackPath, *public, visited, pgPort, httpsPort, smtpPort, recoveryPort)
	}
	// Create the config directory before the stack directory inside it, so a
	// new one gets 0700. MkdirAll leaves an existing directory's mode alone.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		writef(stderr, "config directory: %s\n", err)
		return 1
	}

	var (
		result           stalwart.Result
		finalStalwart    string
		finalDBURL       = existing.DatabaseURL
		finalStackDir    = existing.StackDir
		operatorPassword = existing.OperatorPassword
		usedDockerMode   = !useExternal
		preflight        []preflightResult
		serverIPv4       string
	)
	if useExternal {
		finalStalwart = *stalwartURL
		if finalStalwart == "" {
			finalStalwart = "https://127.0.0.1"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		result, err = stalwart.Bootstrap(ctx, &stalwart.Client{
			BaseURL:  *url,
			User:     "admin",
			Password: password,
		}, stalwart.Input{
			Domain:           *domain,
			Hostname:         mailHostname,
			OperatorPassword: password,
			CreateAPIKey:     existing.APIKey == "",
		})
		if err != nil {
			writef(stderr, "init: %s\n", err)
			return 1
		}
	} else {
		dir := stackPath
		project := ""
		if getenv != nil {
			project = getenv("COMPOSE_PROJECT_NAME")
		}
		var progressOut io.Writer
		if !*asJSON {
			progressOut = stderr
		}
		if *public {
			if *skipPreflight {
				preflight = skippedPreflight()
			} else {
				mailHost := mailHostname
				if mailHost == "" {
					mailHost = "mail." + strings.ToLower(strings.TrimSuffix(*domain, "."))
				}
				smtp := *smtpPort
				if smtp == 0 {
					smtp = 25
				}
				preflight, serverIPv4, err = runPreflight(context.Background(), preflightOptions{
					Hostname:      mailHost,
					SMTPPort:      smtp,
					AlreadyPublic: alreadyPublicInstall(existing.File, dir),
					Progress:      progressOut,
				})
				if err != nil {
					writef(stderr, "init: %s\n", err)
					return 1
				}
			}
		}
		// A config from an older inbai has no operator password. Make one and
		// set it on the operator account, which may already exist.
		resetOperator := operatorPassword == ""
		if resetOperator {
			operatorPassword, err = randomHex(24)
			if err != nil {
				writef(stderr, "generate operator password: %s\n", err)
				return 1
			}
		}
		// Ctrl-C or SIGTERM cancels ctx. initDockerStack then leaves recovery
		// mode before it returns.
		ctx, stop := interruptible(context.Background())
		dockerRes, err := initDockerStack(ctx, dockerInitOptions{
			Domain:       *domain,
			Hostname:     mailHostname,
			StackDir:     dir,
			Project:      project,
			Public:       *public,
			APIHost:      apiHost,
			PGPort:       *pgPort,
			HTTPSPort:    *httpsPort,
			SMTPPort:     *smtpPort,
			RecoveryPort: *recoveryPort,
			StalwartURL:  *stalwartURL,
			Existing:     existing.File,
			Progress:     progressOut,

			OperatorPassword:      operatorPassword,
			ResetOperatorPassword: resetOperator,
		})
		stop()
		if sig, ok := interruption(ctx); ok {
			writef(stderr, "init: stopped by %s before setup finished. %s was not updated.\n", sig.name(), path)
			if errors.Is(err, errStillInRecovery) {
				writef(stderr, "init: %s\n", err)
			} else {
				writef(stderr, "Stalwart was not left in recovery mode. Run inbai init again to finish.\n")
			}
			return sig.exitCode()
		}
		if err != nil {
			writef(stderr, "init: %s\n", err)
			return 1
		}
		result = dockerRes.Bootstrap
		finalStalwart = dockerRes.StalwartURL
		finalDBURL = dockerRes.DatabaseURL
		finalStackDir = dockerRes.StackDir
		toLocal.caddy = dockerRes.Caddy
	}

	operatorToken := existing.OperatorToken
	if operatorToken == "" && getenv != nil {
		operatorToken = strings.TrimSpace(getenv("INBAI_OPERATOR_TOKEN"))
	}
	if operatorToken == "" {
		operatorToken, err = generateOperatorToken()
		if err != nil {
			writef(stderr, "operator token: %s\n", err)
			return 1
		}
	}

	cfg := config.File{
		Domain:            *domain,
		Hostname:          result.Hostname,
		StalwartURL:       finalStalwart,
		ServiceAccountID:  result.ServiceAccountID,
		OperatorAccountID: result.OperatorAccountID,
		InboxRoleID:       result.InboxRoleID,
		ServiceRoleID:     result.ServiceRoleID,
		DomainID:          result.DomainID,
		Inboxes:           existing.Inboxes,
		APIKey:            result.APIKey,
		APIURL:            config.DefaultAPIURL,
		ClientID:          existing.ClientID,
		ClientSecret:      existing.ClientSecret,
		OperatorToken:     operatorToken,
		DatabaseURL:       finalDBURL,
		PublicURL:         existing.PublicURL,
		StackDir:          finalStackDir,
		RetentionDays:     config.DefaultRetentionDays,
	}
	// A config with a domain came from an earlier init. Keep its retention,
	// including 0, which inbai retention --days 0 writes to keep mail.
	if existing.Domain != "" {
		cfg.RetentionDays = existing.RetentionDays
	}
	if cfg.APIKey == "" {
		cfg.APIKey = existing.APIKey
	}
	if existing.APIURL != "" {
		cfg.APIURL = existing.APIURL
	}
	if apiURL != "" {
		cfg.APIURL = apiURL
	}
	if apiHost != "" {
		cfg.PublicURL = "https://" + apiHost
	}
	toLocal.apply(&cfg)
	if err := writeStoredConfig(path, storedConfig{File: cfg, OperatorPassword: operatorPassword}); err != nil {
		writef(stderr, "write config: %s\n", err)
		if result.APIKey != "" {
			writef(stderr, "API key, shown once: %s\n", result.APIKey)
		}
		return 1
	}
	registerBase := cfg.APIURL
	if cfg.PublicURL != "" {
		registerBase = cfg.PublicURL
	}
	registerURL := strings.TrimRight(registerBase, "/") + "/v1/register"
	// Only a public Docker install runs the service, and --no-service turns that off.
	installing := usedDockerMode && apiHost != ""
	mailHost := cfg.Hostname
	if mailHost == "" {
		mailHost = "mail." + strings.ToLower(strings.TrimSuffix(cfg.Domain, "."))
	}
	// The service step and the read of the mail records come before the connect code. sudo
	// may prompt and the health wait may take 30 seconds, and a Ctrl-C there must not leave
	// a code that nobody saw. Init makes the code last, then holds Ctrl-C and SIGTERM until
	// it has printed it.
	var (
		service *initService
		mail    mailRecords
		mailOK  bool
	)
	if installing {
		report := installInitService(*noService, *asJSON, path, stderr)
		service = &report
		mail, mailOK = readInitMailRecords(cfg)
	}
	_, release := interruptible(context.Background())
	defer release()
	connect := makeConnectCode(cfg.DatabaseURL)
	if *asJSON {
		payload := map[string]any{
			"domain":         cfg.Domain,
			"hostname":       cfg.Hostname,
			"operator":       "operator@" + cfg.Domain,
			"serviceAccount": "service@" + cfg.Domain,
			"retentionDays":  cfg.RetentionDays,
			"apiUrl":         cfg.APIURL,
			"config":         path,
		}
		if usedDockerMode {
			if preflight != nil {
				payload["preflight"] = preflight
			}
			payload["stackDir"] = cfg.StackDir
			payload["stalwartUrl"] = cfg.StalwartURL
			payload["next"] = "Run inbaid serve to start the API server."
			if service != nil {
				payload["service"] = map[string]any{"installed": service.installed, "detail": service.detail}
				if service.installed {
					payload["next"] = "inbaid runs as the systemd service inbaid and starts at boot."
				}
			}
			if mailOK {
				payload["mailDnsRecords"] = mail.initJSONChecks(cfg.Domain, mailHost)
			}
			if apiHost != "" {
				payload["publicUrl"] = cfg.PublicURL
				payload["mcpUrl"] = cfg.PublicURL + "/mcp"
				payload["dnsRecords"] = []map[string]string{apiDNSRecord(apiHost, serverIPv4)}
			}
			toLocal.fill(payload)
		} else {
			payload["next"] = "Set STALWART_RECOVERY_MODE=0 and start the stack again before sending mail."
		}
		connect.fill(payload)
		emit(stdout, true, "", payload)
		return 0
	}
	if usedDockerMode {
		summary := initSummary{
			domain:        cfg.Domain,
			mailHost:      mailHost,
			configPath:    path,
			stackDir:      cfg.StackDir,
			apiURL:        cfg.APIURL,
			registerURL:   registerURL,
			retentionDays: cfg.RetentionDays,
			connect:       connect,
			switched:      toLocal.active,
		}
		if installing {
			summary.publicURL = cfg.PublicURL
			summary.apiRecord = apiDNSRecord(apiHost, serverIPv4)
			summary.service = service
			summary.reverseDNS = reverseDNSWarned(preflight)
			summary.mail, summary.mailOK = mail, mailOK
			summary.renderPublic(stdout)
			return 0
		}
		summary.renderLocal(stdout)
		// Only a run with --local on a public install prints this.
		toLocal.print(stdout)
		return 0
	}
	writef(stdout, "Domain %s is ready.\n", cfg.Domain)
	writef(stdout, "Operator login is operator@%s.\n", cfg.Domain)
	writef(stdout, "Service account is service@%s.\n", cfg.Domain)
	if cfg.RetentionDays == 0 {
		writef(stdout, "Messages are kept until they are deleted.\n")
	} else {
		writef(stdout, "Message retention is %d days.\n", cfg.RetentionDays)
	}
	writef(stdout, "API URL is %s.\n", cfg.APIURL)
	writef(stdout, "Wrote %s\n", path)
	connect.print(stdout, registerURL)
	writef(stdout, "Set STALWART_RECOVERY_MODE=0 and start the stack again before sending mail.\n")
	return 0
}

// initMailRecordsRead reads the mail DNS records of the domain init just set up. Tests replace
// it. It only reads: unlike inbai domain add, it never creates the domain.
var initMailRecordsRead = func(ctx context.Context, client *stalwart.Client, name string) (mailRecords, error) {
	report, _, err := loadMailRecords(ctx, client, name, false)
	return report, err
}

// initMailRecordsPause waits between attempts to read the records. Tests replace it.
var initMailRecordsPause = func(d time.Duration) { time.Sleep(d) }

const (
	initMailRecordsAttempts = 4
	initMailRecordsGap      = 6 * time.Second
)

// readInitMailRecords reads the mail DNS records for a public init. Stalwart may still be
// restarting out of recovery mode, so it tries a few times over about 20 seconds. It never
// fails init: ok is false when the records could not be read.
func readInitMailRecords(cfg config.File) (mailRecords, bool) {
	if cfg.APIKey == "" || cfg.StalwartURL == "" {
		return mailRecords{}, false
	}
	client := &stalwart.Client{BaseURL: cfg.StalwartURL, APIKey: cfg.APIKey}
	if loopback(cfg.StalwartURL) {
		client.HTTP = insecureHTTP()
	}
	for attempt := 1; attempt <= initMailRecordsAttempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		report, err := initMailRecordsRead(ctx, client, cfg.Domain)
		cancel()
		if err == nil {
			return report, true
		}
		if attempt < initMailRecordsAttempts {
			initMailRecordsPause(initMailRecordsGap)
		}
	}
	return mailRecords{}, false
}

// initService is what init did about the systemd service.
type initService struct {
	installed bool
	// healthy is true when inbaid answered after the install.
	healthy bool
	detail  string
}

// installInitService installs the inbaid service for a public init. It never fails init: it
// returns what happened. In JSON mode it does not prompt, so a sudo that needs a password
// is a skip.
func installInitService(skip, asJSON bool, configPath string, progressOut io.Writer) initService {
	if skip {
		return initService{detail: "--no-service was given"}
	}
	timeout := 5 * time.Minute
	if asJSON {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	rep, err := installService(ctx, serviceOptions{ConfigPath: configPath, NoPrompt: asJSON}, progressOut)
	var serr *serviceError
	switch {
	case errors.As(err, &serr):
		return initService{detail: serr.reason}
	case err != nil:
		return initService{detail: err.Error()}
	case !rep.Healthy:
		// Installed and enabled, but not answering. Say so and point to the log.
		return initService{installed: true, detail: rep.Detail}
	}
	return initService{installed: true, healthy: true, detail: rep.Detail + "."}
}

// apiDNSRecord is the record that points the API host name at this server. ipv4 is this
// server's public address when the preflight found it, or "". Then the value is a
// placeholder.
func apiDNSRecord(apiHost, ipv4 string) map[string]string {
	if ipv4 == "" {
		ipv4 = "<this server's public IPv4 address>"
	}
	return map[string]string{"name": apiHost + ".", "type": "A", "value": ipv4}
}

// checkAPIURL reports whether raw is an http or https URL with a host, and
// returns it without a trailing slash.
func checkAPIURL(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", false
	}
	return strings.TrimRight(raw, "/"), true
}

func configFilePath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "inbai", "config.json"), nil
}

// storedConfig is config.json as inbai writes it. The operator password lives
// here, not in config.File, because only the CLI reads it. It is a secret,
// like the API key, so the file mode stays 0600.
type storedConfig struct {
	config.File
	OperatorPassword string `json:"operatorPassword,omitempty"`
}

func readConfig(path string) (config.File, error) {
	stored, err := readStoredConfig(path)
	return stored.File, err
}

func readStoredConfig(path string) (storedConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return storedConfig{}, nil
	}
	if err != nil {
		return storedConfig{}, err
	}
	var cfg storedConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return storedConfig{}, err
	}
	return cfg, nil
}

// writeConfig replaces the config file and keeps the operator password
// already stored there.
func writeConfig(path string, cfg config.File) error {
	stored, _ := readStoredConfig(path)
	return writeStoredConfig(path, storedConfig{File: cfg, OperatorPassword: stored.OperatorPassword})
}

// syncConfigFile flushes the new config file before the rename. Tests replace it.
var syncConfigFile = (*os.File).Sync

// writeStoredConfig writes a temporary file next to path and renames it over
// path, so a crash leaves either the old file or the new one. It does not lock:
// two commands that write at once each succeed, and the last rename wins.
func writeStoredConfig(path string, cfg storedConfig) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	// CreateTemp opens the file with mode 0600.
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := syncConfigFile(tmp); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// os.Rename replaces an existing file on Windows as well.
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
