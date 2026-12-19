// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/packaging/systemd"
)

const (
	serviceName    = "inbaid"
	serviceUnitDir = "/etc/systemd/system"
	// defaultInbaidPath is the ExecStart path the packaged unit already has.
	defaultInbaidPath = "/usr/local/bin/inbaid"
	// serviceLogCommand reads the service's log.
	serviceLogCommand = "journalctl -u inbaid -e"
	// serviceInstallCommand is the command init points to when it did not install the service.
	serviceInstallCommand = "inbai service install"
)

var (
	serviceUnitPath  = serviceUnitDir + "/" + serviceName + ".service"
	serviceDropInDir = serviceUnitPath + ".d"
	serviceDropIn    = serviceDropInDir + "/10-inbai.conf"
)

// serviceHost is everything the service commands ask of the machine. Tests replace
// serviceEnv, so no test runs a command or looks at the real host.
type serviceHost struct {
	goos string
	// hasSystemd reports whether systemd runs as the init system.
	hasSystemd func() bool
	// euid is the effective user id, or -1 where there is none.
	euid       func() int
	userName   func() (string, error)
	executable func() (string, error)
	lookPath   func(string) (string, error)
	abs        func(string) (string, error)
	isFile     func(string) bool
	// run runs a command with its output, and with the terminal on stdin so sudo can prompt.
	run func(ctx context.Context, out io.Writer, name string, args ...string) error

	healthTimeout  time.Duration
	healthInterval time.Duration
}

var serviceEnv = defaultServiceHost()

func defaultServiceHost() serviceHost {
	return serviceHost{
		goos: runtime.GOOS,
		hasSystemd: func() bool {
			info, err := os.Stat("/run/systemd/system")
			return err == nil && info.IsDir()
		},
		euid: os.Geteuid,
		userName: func() (string, error) {
			u, err := user.Current()
			if err != nil {
				return "", err
			}
			return u.Username, nil
		},
		executable: os.Executable,
		lookPath:   exec.LookPath,
		abs:        filepath.Abs,
		isFile: func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && info.Mode().IsRegular()
		},
		run: func(ctx context.Context, out io.Writer, name string, args ...string) error {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Stdin = os.Stdin
			cmd.Stdout = out
			cmd.Stderr = out
			return cmd.Run()
		},
		healthTimeout:  30 * time.Second,
		healthInterval: 500 * time.Millisecond,
	}
}

// serviceError is a failure with a one-line reason. extra holds more lines that only
// inbai service install prints. init prints the reason alone.
type serviceError struct {
	reason string
	extra  string
}

func (e *serviceError) Error() string {
	if e.extra == "" {
		return e.reason
	}
	return e.reason + "\n" + e.extra
}

func serviceFail(format string, args ...any) *serviceError {
	return &serviceError{reason: fmt.Sprintf(format, args...)}
}

// serviceOptions are the inputs of an installation.
type serviceOptions struct {
	// ConfigPath is the --config value, or empty for the default path.
	ConfigPath string
	// Inbaid is the --inbaid value, or empty to look for it.
	Inbaid string
	DryRun bool
	// NoPrompt makes the installation skip when sudo would ask for a password.
	NoPrompt bool
}

// serviceStep is one command. Privileged steps get sudo in front when the user is not root.
type serviceStep struct {
	args       []string
	privileged bool
}

// servicePlan is what an installation writes and runs.
type servicePlan struct {
	User    string
	Config  string
	Inbaid  string
	APIURL  string
	Unit    []byte
	DropIn  string
	Root    bool
	steps   []serviceStep
	restart serviceStep
}

// serviceReport is the result of an installation, as JSON and as the text init summarises.
type serviceReport struct {
	Installed bool     `json:"installed"`
	Healthy   bool     `json:"healthy"`
	DryRun    bool     `json:"dryRun,omitempty"`
	User      string   `json:"user,omitempty"`
	Config    string   `json:"config,omitempty"`
	Inbaid    string   `json:"inbaid,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	DropIn    string   `json:"dropIn,omitempty"`
	APIURL    string   `json:"apiUrl,omitempty"`
	Commands  []string `json:"commands,omitempty"`
	Detail    string   `json:"detail"`
}

// checkSystemdValue refuses a value that systemd would read differently from how it is
// written here. It does not escape: a path with these characters is not supported.
func checkSystemdValue(what, value string) error {
	if value == "" {
		return fmt.Errorf("%s is empty", what)
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("%$\"'`\\", r) {
			return fmt.Errorf("%s %q contains %q, which systemd reads as more than text and this command does not escape; use one without whitespace, %%, $, quotes, or backslashes", what, value, r)
		}
	}
	return nil
}

// renderDropIn is the drop-in that sets what the packaged unit leaves to the host.
func renderDropIn(userName, configPath, inbaid string) string {
	return renderDropInAddr(userName, configPath, inbaid, "")
}

// renderDropInAddr is renderDropIn with the address inbaid listens on. An addr
// that is empty or inbaid's default adds no --addr.
func renderDropInAddr(userName, configPath, inbaid, addr string) string {
	if addr == inbaidUpstream {
		addr = ""
	}
	var b strings.Builder
	b.WriteString("# Written by inbai service install. Running it again replaces this file.\n")
	b.WriteString("[Service]\n")
	fmt.Fprintf(&b, "User=%s\n", userName)
	fmt.Fprintf(&b, "Environment=INBAI_CONFIG=%s\n", configPath)
	if inbaid != defaultInbaidPath || addr != "" {
		// An empty ExecStart= clears the unit's, then the next line sets ours.
		b.WriteString("ExecStart=\n")
		fmt.Fprintf(&b, "ExecStart=%s serve --config ${INBAI_CONFIG}", inbaid)
		if addr != "" {
			fmt.Fprintf(&b, " --addr %s", addr)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// checkHost fails when this host cannot run the service.
func (h serviceHost) checkHost() error {
	if h.goos != "linux" {
		return serviceFail("the inbaid service needs Linux with systemd; this host is %s. Run inbaid serve in a terminal or under your own supervisor", h.goos)
	}
	if !h.hasSystemd() {
		return serviceFail("this Linux host does not run systemd (no /run/systemd/system). Run inbaid serve under your own supervisor")
	}
	return nil
}

// findInbaid returns the absolute path of inbaid: the flag, else the file next to this
// program, else the one on PATH.
func (h serviceHost) findInbaid(flagValue string) (string, error) {
	if flagValue != "" {
		p, err := h.abs(flagValue)
		if err != nil {
			return "", serviceFail("--inbaid %s: %v", flagValue, err)
		}
		if !h.isFile(p) {
			return "", serviceFail("--inbaid %s is not a file", p)
		}
		return p, nil
	}
	if exe, err := h.executable(); err == nil {
		if sibling := path.Join(path.Dir(exe), serviceName); h.isFile(sibling) {
			return sibling, nil
		}
	}
	if found, err := h.lookPath(serviceName); err == nil {
		p, err := h.abs(found)
		if err != nil {
			return "", serviceFail("inbaid at %s: %v", found, err)
		}
		return p, nil
	}
	return "", serviceFail("inbaid was not found next to inbai or on PATH. Install it, or pass --inbaid with its path")
}

// plan works out what to write and run. It reads the host and the config path and changes
// nothing.
func (h serviceHost) plan(opts serviceOptions) (servicePlan, error) {
	if err := h.checkHost(); err != nil {
		return servicePlan{}, err
	}
	path, err := configFilePath(opts.ConfigPath)
	if err != nil {
		return servicePlan{}, serviceFail("config directory: %v", err)
	}
	apiURL := config.DefaultAPIURL
	if cfg, err := readConfig(path); err == nil && cfg.APIURL != "" {
		apiURL = cfg.APIURL
	}
	// inbaid listens where the API URL says, so the CLI and Caddy reach it.
	listenAddr, _ := loopbackListenAddr(apiURL)
	if path, err = h.abs(path); err != nil {
		return servicePlan{}, serviceFail("config path: %v", err)
	}
	if !h.isFile(path) {
		return servicePlan{}, serviceFail("there is no config file at %s: run inbai init first, or pass --config", path)
	}
	inbaid, err := h.findInbaid(opts.Inbaid)
	if err != nil {
		return servicePlan{}, err
	}
	name, err := h.userName()
	if err != nil {
		return servicePlan{}, serviceFail("cannot tell the current user: %v", err)
	}
	for _, v := range []struct{ what, value string }{{"user name", name}, {"config path", path}, {"inbaid path", inbaid}} {
		if err := checkSystemdValue(v.what, v.value); err != nil {
			return servicePlan{}, &serviceError{reason: err.Error()}
		}
	}
	return servicePlan{
		User:   name,
		Config: path,
		Inbaid: inbaid,
		APIURL: strings.TrimRight(apiURL, "/"),
		Unit:   systemd.Unit,
		DropIn: renderDropInAddr(name, path, inbaid, listenAddr),
		Root:   h.euid() == 0,
	}, nil
}

// buildSteps fills in the commands. unitFile and dropInFile are the staged copies.
func (p *servicePlan) buildSteps(unitFile, dropInFile string) {
	p.steps = []serviceStep{
		{args: []string{"install", "-D", "-m", "0644", unitFile, serviceUnitPath}, privileged: true},
		{args: []string{"install", "-D", "-m", "0644", dropInFile, serviceDropIn}, privileged: true},
		{args: []string{"systemctl", "daemon-reload"}, privileged: true},
		{args: []string{"systemctl", "enable", "--now", serviceName}, privileged: true},
	}
	p.restart = serviceStep{args: []string{"systemctl", "restart", serviceName}, privileged: true}
}

func (p servicePlan) argv(s serviceStep) []string {
	if s.privileged && !p.Root {
		return append([]string{"sudo"}, s.args...)
	}
	return s.args
}

// sudoPresent checks, when the user is not root, that sudo exists. When it does not, the
// error holds the exact commands to run as root, with the files already staged.
func (h serviceHost) sudoPresent(p *servicePlan) error {
	if p.Root {
		return nil
	}
	if _, err := h.lookPath("sudo"); err == nil {
		return nil
	}
	dir, err := os.MkdirTemp("", "inbai-service-")
	if err != nil {
		return serviceFail("sudo is not installed, and the files could not be staged: %v", err)
	}
	unitFile, dropInFile, err := stageServiceFiles(dir, *p)
	if err != nil {
		return serviceFail("sudo is not installed, and the files could not be staged: %v", err)
	}
	p.buildSteps(unitFile, dropInFile)
	var b strings.Builder
	b.WriteString("Run these as root. The files are in " + dir + ":\n")
	for _, s := range p.steps {
		b.WriteString("  " + strings.Join(s.args, " ") + "\n")
	}
	b.WriteString("  systemctl restart inbaid   # only when inbaid was already running\n")
	return &serviceError{reason: "sudo is not installed, and this user is not root", extra: strings.TrimRight(b.String(), "\n")}
}

func stageServiceFiles(dir string, p servicePlan) (unitFile, dropInFile string, err error) {
	unitFile = filepath.Join(dir, "inbaid.service")
	dropInFile = filepath.Join(dir, "10-inbai.conf")
	if err = os.WriteFile(unitFile, p.Unit, 0o644); err != nil {
		return "", "", err
	}
	if err = os.WriteFile(dropInFile, []byte(p.DropIn), 0o644); err != nil {
		return "", "", err
	}
	return unitFile, dropInFile, nil
}

// installService installs and starts the inbaid service, and waits for it to answer. Its
// output goes to out. The report says whether the service is installed and answering.
func installService(ctx context.Context, opts serviceOptions, out io.Writer) (serviceReport, error) {
	h := serviceEnv
	p, err := h.plan(opts)
	if err != nil {
		return serviceReport{}, err
	}
	rep := serviceReport{
		DryRun: opts.DryRun, User: p.User, Config: p.Config, Inbaid: p.Inbaid,
		Unit: serviceUnitPath, DropIn: serviceDropIn, APIURL: p.APIURL,
	}
	if opts.DryRun {
		p.buildSteps("<tmp>/inbaid.service", "<tmp>/10-inbai.conf")
		for _, s := range p.steps {
			rep.Commands = append(rep.Commands, strings.Join(p.argv(s), " "))
		}
		rep.Commands = append(rep.Commands, strings.Join(p.argv(p.restart), " ")+"   # only when inbaid is already running")
		rep.Detail = "dry run: nothing was changed"
		return rep, nil
	}
	if !p.Root {
		if _, err := h.lookPath("sudo"); err != nil {
			return serviceReport{}, h.sudoPresent(&p)
		}
		if opts.NoPrompt {
			if err := h.run(ctx, io.Discard, "sudo", "-n", "true"); err != nil {
				return serviceReport{}, serviceFail("sudo needs a password and this run cannot ask for one")
			}
		}
	}
	dir, err := os.MkdirTemp("", "inbai-service-")
	if err != nil {
		return serviceReport{}, serviceFail("stage the unit files: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	unitFile, dropInFile, err := stageServiceFiles(dir, p)
	if err != nil {
		return serviceReport{}, serviceFail("stage the unit files: %v", err)
	}
	p.buildSteps(unitFile, dropInFile)

	// Read before anything changes: a running service must restart to read a new drop-in.
	wasActive := h.run(ctx, io.Discard, "systemctl", "is-active", "--quiet", serviceName) == nil
	steps := p.steps
	if wasActive {
		steps = append(append([]serviceStep(nil), steps...), p.restart)
	}
	for _, s := range steps {
		argv := p.argv(s)
		progress(out, "+ %s\n", strings.Join(argv, " "))
		if err := h.run(ctx, out, argv[0], argv[1:]...); err != nil {
			return serviceReport{}, serviceFail("%s failed: %v", strings.Join(argv, " "), err)
		}
	}
	rep.Installed = true
	progress(out, "Waiting for %s/healthz...\n", p.APIURL)
	if err := h.waitHealthy(ctx, p.APIURL); err != nil {
		rep.Detail = fmt.Sprintf("inbaid is installed as the systemd service %s and enabled at boot, but %s/healthz did not answer 200 within %s (%v). Read the log with: %s", serviceName, p.APIURL, h.healthTimeout, err, serviceLogCommand)
		return rep, nil
	}
	rep.Healthy = true
	rep.Detail = fmt.Sprintf("inbaid runs as the systemd service %s and starts at boot", serviceName)
	return rep, nil
}

// waitHealthy polls GET <apiURL>/healthz until it answers 200 or healthTimeout passes.
func (h serviceHost) waitHealthy(ctx context.Context, apiURL string) error {
	ctx, cancel := context.WithTimeout(ctx, h.healthTimeout)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}
	var last error
	for {
		last = checkHealthy(ctx, client, apiURL)
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(h.healthInterval):
		}
	}
}

func checkHealthy(ctx context.Context, client *http.Client, apiURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL+"/healthz", nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}

// serviceCmd runs one subcommand: install, status, or uninstall.
func serviceCmd(name string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("service "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file written by inbai init")
	asJSON := fs.Bool("json", false, "print JSON")
	var inbaid *string
	var dryRun *bool
	if name == "install" {
		inbaid = fs.String("inbaid", "", "path of inbaid (default: next to inbai, else on PATH)")
	}
	if name != "status" {
		dryRun = fs.Bool("dry-run", false, "print the files and commands and change nothing")
	}
	fs.Usage = func() {
		writef(stderr, "usage: %s\n", serviceUsage[name])
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	opts := serviceOptions{ConfigPath: *configPath}
	if inbaid != nil {
		opts.Inbaid = *inbaid
	}
	if dryRun != nil {
		opts.DryRun = *dryRun
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	switch name {
	case "install":
		return serviceInstallCmd(ctx, opts, *asJSON, stdout, stderr)
	case "status":
		return serviceStatusCmd(ctx, opts, *asJSON, stdout, stderr)
	default:
		return serviceUninstallCmd(ctx, opts, *asJSON, stdout, stderr)
	}
}

var serviceUsage = map[string]string{
	"install":   "inbai service install [--config path] [--inbaid path] [--dry-run] [--json]",
	"status":    "inbai service status [--config path] [--json]",
	"uninstall": "inbai service uninstall [--dry-run] [--json]",
}

func serviceInstallCmd(ctx context.Context, opts serviceOptions, asJSON bool, stdout, stderr io.Writer) int {
	rep, err := installService(ctx, opts, stderr)
	if err != nil {
		writef(stderr, "service install: %s\n", err)
		return 1
	}
	if asJSON {
		emit(stdout, true, "", rep)
	} else if rep.DryRun {
		writef(stdout, "Dry run. Nothing is changed.\n\n")
		writef(stdout, "Write %s (the packaged unit, unchanged):\n%s\n", serviceUnitPath, serviceUnitText())
		writef(stdout, "Write %s:\n%s\n", serviceDropIn, renderDropIn(rep.User, rep.Config, rep.Inbaid))
		writef(stdout, "Run, with <tmp> the staged copies of the two files:\n")
		for _, c := range rep.Commands {
			writef(stdout, "  %s\n", c)
		}
		writef(stdout, "Then wait up to %s for GET %s/healthz.\n", serviceEnv.healthTimeout, rep.APIURL)
	} else if rep.Healthy {
		writef(stdout, "Installed %s and %s.\n", serviceUnitPath, serviceDropIn)
		writef(stdout, "The service runs as user %s with config %s.\n", rep.User, rep.Config)
		writef(stdout, "%s answers at %s/healthz.\n", serviceName, rep.APIURL)
		writef(stdout, "%s.\n", rep.Detail)
	} else {
		writef(stdout, "Installed %s and %s.\n", serviceUnitPath, serviceDropIn)
	}
	if rep.Installed && !rep.Healthy {
		writef(stderr, "service install: %s\n", rep.Detail)
		return 1
	}
	return 0
}

func serviceUnitText() string {
	text := string(systemd.Unit)
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text
}

func serviceStatusCmd(ctx context.Context, opts serviceOptions, asJSON bool, stdout, stderr io.Writer) int {
	h := serviceEnv
	if err := h.checkHost(); err != nil {
		writef(stderr, "service status: %s\n", err)
		return 1
	}
	apiURL := config.DefaultAPIURL
	if path, err := configFilePath(opts.ConfigPath); err == nil {
		if cfg, err := readConfig(path); err == nil && cfg.APIURL != "" {
			apiURL = strings.TrimRight(cfg.APIURL, "/")
		}
	}
	state := func(verb string) string {
		var out bytes.Buffer
		_ = h.run(ctx, &out, "systemctl", verb, serviceName)
		return strings.TrimSpace(out.String())
	}
	active, enabled := state("is-active"), state("is-enabled")
	healthy := checkHealthy(ctx, &http.Client{Timeout: 2 * time.Second}, apiURL) == nil
	if asJSON {
		emit(stdout, true, "", map[string]any{"active": active, "enabled": enabled, "healthy": healthy, "apiUrl": apiURL})
	} else {
		writef(stdout, "%s service: %s, %s\n", serviceName, active, enabled)
		if healthy {
			writef(stdout, "%s/healthz: ok\n", apiURL)
		} else {
			writef(stdout, "%s/healthz: no answer. Read the log with: %s\n", apiURL, serviceLogCommand)
		}
	}
	if active != "active" || !healthy {
		return 1
	}
	return 0
}

func serviceUninstallCmd(ctx context.Context, opts serviceOptions, asJSON bool, stdout, stderr io.Writer) int {
	h := serviceEnv
	if err := h.checkHost(); err != nil {
		writef(stderr, "service uninstall: %s\n", err)
		return 1
	}
	p := servicePlan{Root: h.euid() == 0}
	steps := []serviceStep{
		{args: []string{"systemctl", "disable", "--now", serviceName}, privileged: true},
		{args: []string{"rm", "-f", serviceDropIn, serviceUnitPath}, privileged: true},
		{args: []string{"rmdir", "--ignore-fail-on-non-empty", serviceDropInDir}, privileged: true},
		{args: []string{"systemctl", "daemon-reload"}, privileged: true},
	}
	var commands []string
	for _, s := range steps {
		commands = append(commands, strings.Join(p.argv(s), " "))
	}
	if opts.DryRun {
		if asJSON {
			emit(stdout, true, "", map[string]any{"dryRun": true, "commands": commands})
			return 0
		}
		writef(stdout, "Dry run. Nothing is changed. Would run:\n")
		for _, c := range commands {
			writef(stdout, "  %s\n", c)
		}
		return 0
	}
	if !h.isFile(serviceUnitPath) {
		if asJSON {
			emit(stdout, true, "", map[string]any{"removed": false, "detail": "the service is not installed"})
		} else {
			writef(stdout, "The service is not installed: there is no %s.\n", serviceUnitPath)
		}
		return 0
	}
	if !p.Root {
		if _, err := h.lookPath("sudo"); err != nil {
			writef(stderr, "service uninstall: sudo is not installed, and this user is not root. Run as root:\n")
			for _, s := range steps {
				writef(stderr, "  %s\n", strings.Join(s.args, " "))
			}
			return 1
		}
	}
	for _, s := range steps {
		argv := p.argv(s)
		progress(stderr, "+ %s\n", strings.Join(argv, " "))
		if err := h.run(ctx, stderr, argv[0], argv[1:]...); err != nil {
			writef(stderr, "service uninstall: %s failed: %v\n", strings.Join(argv, " "), err)
			return 1
		}
	}
	if asJSON {
		emit(stdout, true, "", map[string]any{"removed": true, "detail": "the service is stopped, disabled, and removed"})
	} else {
		writef(stdout, "Stopped, disabled, and removed the %s service. config.json and the containers are untouched.\n", serviceName)
	}
	return 0
}
