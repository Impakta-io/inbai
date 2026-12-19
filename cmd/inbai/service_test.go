// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
	"github.com/keystonelabs-hub/inbai/packaging/systemd"
)

const (
	fakeConfigPath = "/home/ops/.config/inbai/config.json"
	fakeInbaidPath = "/usr/local/bin/inbaid"
)

// fakeRun records the commands the service code runs. It never runs one.
type fakeRun struct {
	mu     sync.Mutex
	calls  []string
	files  map[string]string // destination of an install -> content of its source
	fail   map[string]error  // a substring of a call -> its error
	onCall func(call string)
}

func (f *fakeRun) run(_ context.Context, _ io.Writer, name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	argv := append([]string{name}, args...)
	call := strings.Join(argv, " ")
	start := 0
	if argv[0] == "sudo" {
		start = 1
	}
	if len(argv) >= start+3 && argv[start] == "install" {
		src, dest := argv[len(argv)-2], argv[len(argv)-1]
		if raw, err := os.ReadFile(src); err == nil {
			if f.files == nil {
				f.files = map[string]string{}
			}
			f.files[dest] = string(raw)
		}
		call = strings.Replace(call, src, "<"+filepath.Base(src)+">", 1)
	}
	f.calls = append(f.calls, call)
	if f.onCall != nil {
		f.onCall(call)
	}
	for part, err := range f.fail {
		if strings.Contains(call, part) {
			return err
		}
	}
	return nil
}

// fakeServiceHostValue is a Linux host with systemd, user ops, and inbaid in /usr/local/bin.
// A nil run panics, so a test that forgets to fake the commands fails loudly.
func fakeServiceHostValue(goos string, f *fakeRun) serviceHost {
	run := func(context.Context, io.Writer, string, ...string) error { panic("a test ran a host command") }
	if f != nil {
		run = f.run
	}
	present := map[string]bool{fakeConfigPath: true, fakeInbaidPath: true, "/opt/inbai/bin/inbaid": true}
	return serviceHost{
		goos:       goos,
		hasSystemd: func() bool { return true },
		euid:       func() int { return 1000 },
		userName:   func() (string, error) { return "ops", nil },
		executable: func() (string, error) { return "/usr/local/bin/inbai", nil },
		lookPath: func(name string) (string, error) {
			switch name {
			case "sudo":
				return "/usr/bin/sudo", nil
			case "inbaid":
				return fakeInbaidPath, nil
			}
			return "", errors.New("not found")
		},
		// A config path in a test is a real temporary file, which may have backslashes
		// on Windows. The plan sees a fixed Linux path instead.
		abs: func(p string) (string, error) {
			if strings.HasSuffix(p, "config.json") {
				return fakeConfigPath, nil
			}
			return p, nil
		},
		isFile:         func(p string) bool { return present[p] },
		run:            run,
		healthTimeout:  300 * time.Millisecond,
		healthInterval: 10 * time.Millisecond,
	}
}

func useServiceHost(t *testing.T, h serviceHost) {
	t.Helper()
	orig := serviceEnv
	serviceEnv = h
	t.Cleanup(func() { serviceEnv = orig })
}

// serviceTestConfig writes a config whose API URL is apiURL and returns its path.
func serviceTestConfig(t *testing.T, apiURL string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	writeStored(t, path, storedConfig{File: config.File{Domain: "example.com", APIURL: apiURL}})
	return path
}

func healthServer(t *testing.T, failFirst int32) *httptest.Server {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || n.Add(1) <= failFirst {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRenderDropIn(t *testing.T) {
	const header = "# Written by inbai service install. Running it again replaces this file.\n"
	got := renderDropIn("ops", fakeConfigPath, fakeInbaidPath)
	want := header + "[Service]\nUser=ops\nEnvironment=INBAI_CONFIG=" + fakeConfigPath + "\n"
	if got != want {
		t.Fatalf("default drop-in:\n%s", got)
	}
	got = renderDropIn("ops", fakeConfigPath, "/opt/inbai/bin/inbaid")
	want += "ExecStart=\nExecStart=/opt/inbai/bin/inbaid serve --config ${INBAI_CONFIG}\n"
	if got != want {
		t.Fatalf("prefixed drop-in:\n%s", got)
	}
}

func TestCheckSystemdValueRefusesWhatSystemdReadsDifferently(t *testing.T) {
	for _, bad := range []string{"", "my user", "a\tb", "a\nb", "a%h", "a$b", `a"b`, "a'b", "a`b", `a\b`, "a\x00b"} {
		if err := checkSystemdValue("path", bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	for _, good := range []string{"ops", "/home/ops/.config/inbai/config.json", "/opt/inbai-1.2/bin/inbaid", "deploy_user", "svc.user"} {
		if err := checkSystemdValue("path", good); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
}

func TestServicePlanRefusesUnsafeNames(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	cases := []struct {
		name  string
		tweak func(*serviceHost)
		opts  serviceOptions
		want  string
	}{
		{"user with a space", func(h *serviceHost) { h.userName = func() (string, error) { return "my user", nil } }, serviceOptions{ConfigPath: cfg}, "user name"},
		{"user with a percent", func(h *serviceHost) { h.userName = func() (string, error) { return "a%b", nil } }, serviceOptions{ConfigPath: cfg}, "user name"},
		{"inbaid path with a dollar", func(h *serviceHost) {
			h.isFile = func(string) bool { return true }
		}, serviceOptions{ConfigPath: cfg, Inbaid: "/opt/in$baid/inbaid"}, "inbaid path"},
		{"config path with a quote", func(h *serviceHost) {
			h.abs = func(string) (string, error) { return `/home/o"ps/config.json`, nil }
			h.isFile = func(string) bool { return true }
		}, serviceOptions{ConfigPath: cfg}, "config path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRun{}
			h := fakeServiceHostValue("linux", f)
			tc.tweak(&h)
			useServiceHost(t, h)
			_, err := installService(context.Background(), tc.opts, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "escape") {
				t.Fatalf("error %v", err)
			}
			if len(f.calls) != 0 {
				t.Fatalf("ran %v", f.calls)
			}
		})
	}
}

func TestInstallServiceAsRoot(t *testing.T) {
	srv := healthServer(t, 0)
	cfg := serviceTestConfig(t, srv.URL)
	f := &fakeRun{fail: map[string]error{"is-active": errors.New("inactive")}}
	h := fakeServiceHostValue("linux", f)
	h.euid = func() int { return 0 }
	useServiceHost(t, h)
	var out bytes.Buffer
	rep, err := installService(context.Background(), serviceOptions{ConfigPath: cfg}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Installed || !rep.Healthy || rep.User != "ops" || rep.Config != fakeConfigPath || rep.Inbaid != fakeInbaidPath {
		t.Fatalf("report %+v", rep)
	}
	want := []string{
		"systemctl is-active --quiet inbaid",
		"install -D -m 0644 <inbaid.service> /etc/systemd/system/inbaid.service",
		"install -D -m 0644 <10-inbai.conf> /etc/systemd/system/inbaid.service.d/10-inbai.conf",
		"systemctl daemon-reload",
		"systemctl enable --now inbaid",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s", strings.Join(f.calls, "\n"))
	}
	if f.files["/etc/systemd/system/inbaid.service"] != string(systemd.Unit) {
		t.Fatal("the installed unit is not the packaged unit, byte for byte")
	}
	if got := f.files["/etc/systemd/system/inbaid.service.d/10-inbai.conf"]; got != renderDropInAddr("ops", fakeConfigPath, fakeInbaidPath, strings.TrimPrefix(srv.URL, "http://")) {
		t.Fatalf("drop-in:\n%s", got)
	}
}

func TestInstallServiceThroughSudoRestartsAnActiveService(t *testing.T) {
	srv := healthServer(t, 0)
	cfg := serviceTestConfig(t, srv.URL)
	f := &fakeRun{}
	h := fakeServiceHostValue("linux", f)
	h.lookPath = func(name string) (string, error) {
		switch name {
		case "sudo":
			return "/usr/bin/sudo", nil
		case "inbaid":
			return "/opt/inbai/bin/inbaid", nil
		}
		return "", errors.New("not found")
	}
	useServiceHost(t, h)
	// is-active succeeds, so the service was running before.
	if _, err := installService(context.Background(), serviceOptions{ConfigPath: cfg, Inbaid: "/opt/inbai/bin/inbaid"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"systemctl is-active --quiet inbaid",
		"sudo install -D -m 0644 <inbaid.service> /etc/systemd/system/inbaid.service",
		"sudo install -D -m 0644 <10-inbai.conf> /etc/systemd/system/inbaid.service.d/10-inbai.conf",
		"sudo systemctl daemon-reload",
		"sudo systemctl enable --now inbaid",
		"sudo systemctl restart inbaid",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s", strings.Join(f.calls, "\n"))
	}
	if got := f.files["/etc/systemd/system/inbaid.service.d/10-inbai.conf"]; !strings.Contains(got, "ExecStart=\nExecStart=/opt/inbai/bin/inbaid serve --config ${INBAI_CONFIG} --addr 127.0.0.1:") {
		t.Fatalf("drop-in:\n%s", got)
	}
}

func TestInstallServiceFindsInbaidNextToInbai(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	f := &fakeRun{}
	h := fakeServiceHostValue("linux", f)
	h.executable = func() (string, error) { return "/opt/inbai/bin/inbai", nil }
	h.lookPath = func(string) (string, error) { return "/usr/bin/sudo", nil }
	h.healthTimeout = time.Millisecond
	useServiceHost(t, h)
	rep, err := installService(context.Background(), serviceOptions{ConfigPath: cfg}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Inbaid != "/opt/inbai/bin/inbaid" {
		t.Fatalf("inbaid %q", rep.Inbaid)
	}
}

func TestInstallServiceDryRunRunsNothing(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	f := &fakeRun{}
	useServiceHost(t, fakeServiceHostValue("linux", f))
	var stdout, stderr bytes.Buffer
	code := run([]string{"service", "install", "--dry-run", "--config", cfg}, &stdout, &stderr, noEnv)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if len(f.calls) != 0 {
		t.Fatalf("a dry run ran %v", f.calls)
	}
	out := stdout.String()
	for _, want := range []string{
		"[Unit]", "ExecStart=/usr/local/bin/inbaid serve", // the packaged unit
		"User=ops\n", "Environment=INBAI_CONFIG=" + fakeConfigPath,
		"sudo install -D -m 0644 <tmp>/inbaid.service /etc/systemd/system/inbaid.service",
		"sudo systemctl enable --now inbaid",
		"sudo systemctl restart inbaid",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out)
		}
	}
}

func TestInstallServiceFailsBeforeChangingAnything(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	cases := []struct {
		name  string
		tweak func(*serviceHost)
		want  string
	}{
		{"missing config", func(h *serviceHost) { h.isFile = func(p string) bool { return p != fakeConfigPath } }, "run inbai init first"},
		{"missing inbaid", func(h *serviceHost) {
			h.isFile = func(p string) bool { return p == fakeConfigPath }
			h.lookPath = func(string) (string, error) { return "", errors.New("not found") }
		}, "inbaid was not found"},
		{"inbaid flag is not a file", func(h *serviceHost) { h.isFile = func(p string) bool { return p == fakeConfigPath } }, "--inbaid /nowhere/inbaid is not a file"},
		{"no systemd", func(h *serviceHost) { h.hasSystemd = func() bool { return false } }, "does not run systemd"},
		{"macOS", func(h *serviceHost) { h.goos = "darwin" }, "needs Linux with systemd; this host is darwin"},
		{"Windows", func(h *serviceHost) { h.goos = "windows" }, "this host is windows"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRun{}
			h := fakeServiceHostValue("linux", f)
			tc.tweak(&h)
			useServiceHost(t, h)
			args := []string{"service", "install", "--config", cfg}
			if tc.name == "inbaid flag is not a file" {
				args = append(args, "--inbaid", "/nowhere/inbaid")
			}
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr, noEnv); code != 1 {
				t.Fatalf("exit %d", code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("stderr %q lacks %q", stderr.String(), tc.want)
			}
			if len(f.calls) != 0 || stdout.Len() != 0 {
				t.Fatalf("ran %v, printed %q", f.calls, stdout.String())
			}
		})
	}
}

func TestInstallServiceWithoutSudoPrintsTheRootCommands(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	f := &fakeRun{}
	h := fakeServiceHostValue("linux", f)
	h.lookPath = func(name string) (string, error) {
		if name == "inbaid" {
			return fakeInbaidPath, nil
		}
		return "", errors.New("not found")
	}
	useServiceHost(t, h)
	_, err := installService(context.Background(), serviceOptions{ConfigPath: cfg}, io.Discard)
	var serr *serviceError
	if !errors.As(err, &serr) {
		t.Fatalf("error %v", err)
	}
	if !strings.HasPrefix(serr.reason, "sudo is not installed") || strings.Contains(serr.reason, "\n") {
		t.Fatalf("reason %q", serr.reason)
	}
	for _, want := range []string{"Run these as root", " /etc/systemd/system/inbaid.service\n", "systemctl daemon-reload", "systemctl enable --now inbaid", "systemctl restart inbaid"} {
		if !strings.Contains(serr.extra, want) {
			t.Errorf("extra lacks %q:\n%s", want, serr.extra)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("ran %v", f.calls)
	}
	// The staged files are left for the root commands. Remove them.
	line := strings.SplitN(serr.extra, "\n", 2)[0]
	dir := strings.TrimSuffix(strings.TrimPrefix(line, "Run these as root. The files are in "), ":")
	if _, err := os.Stat(filepath.Join(dir, "inbaid.service")); err != nil {
		t.Fatalf("staged unit: %v", err)
	}
	_ = os.RemoveAll(dir)
}

func TestInstallServiceNoPromptNeedsPasswordlessSudo(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	f := &fakeRun{fail: map[string]error{"sudo -n true": errors.New("exit status 1")}}
	useServiceHost(t, fakeServiceHostValue("linux", f))
	_, err := installService(context.Background(), serviceOptions{ConfigPath: cfg, NoPrompt: true}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("error %v", err)
	}
	if strings.Join(f.calls, "|") != "sudo -n true" {
		t.Fatalf("ran %v", f.calls)
	}
}

func TestInstallServiceStopsAtTheFirstFailedCommand(t *testing.T) {
	cfg := serviceTestConfig(t, "")
	f := &fakeRun{fail: map[string]error{"daemon-reload": errors.New("exit status 1")}}
	useServiceHost(t, fakeServiceHostValue("linux", f))
	_, err := installService(context.Background(), serviceOptions{ConfigPath: cfg}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "sudo systemctl daemon-reload failed") {
		t.Fatalf("error %v", err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "enable") {
			t.Fatalf("ran %q after a failure", c)
		}
	}
}

func TestInstallServiceWaitsForHealth(t *testing.T) {
	srv := healthServer(t, 3)
	cfg := serviceTestConfig(t, srv.URL)
	h := fakeServiceHostValue("linux", &fakeRun{})
	h.healthTimeout = 5 * time.Second
	useServiceHost(t, h)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"service", "install", "--config", cfg}, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "answers at "+srv.URL+"/healthz") || !strings.Contains(stdout.String(), "starts at boot") {
		t.Fatalf("stdout %q", stdout.String())
	}
}

func TestInstallServiceHealthTimeoutExitsOne(t *testing.T) {
	srv := healthServer(t, 1<<20)
	cfg := serviceTestConfig(t, srv.URL)
	useServiceHost(t, fakeServiceHostValue("linux", &fakeRun{}))
	var stdout, stderr bytes.Buffer
	code := run([]string{"service", "install", "--config", cfg}, &stdout, &stderr, noEnv)
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "journalctl -u inbaid -e") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestInstallServiceJSON(t *testing.T) {
	srv := healthServer(t, 0)
	cfg := serviceTestConfig(t, srv.URL)
	useServiceHost(t, fakeServiceHostValue("linux", &fakeRun{}))
	var stdout, stderr bytes.Buffer
	if code := run([]string{"service", "install", "--json", "--config", cfg}, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got serviceReport
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("json %q: %v", stdout.String(), err)
	}
	if !got.Installed || !got.Healthy || got.User != "ops" || got.Unit != "/etc/systemd/system/inbaid.service" || got.APIURL != srv.URL {
		t.Fatalf("report %+v", got)
	}
}

func TestServiceUninstall(t *testing.T) {
	f := &fakeRun{}
	h := fakeServiceHostValue("linux", f)
	h.isFile = func(p string) bool { return p == "/etc/systemd/system/inbaid.service" }
	useServiceHost(t, h)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"service", "uninstall"}, &stdout, &stderr, noEnv); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := []string{
		"sudo systemctl disable --now inbaid",
		"sudo rm -f /etc/systemd/system/inbaid.service.d/10-inbai.conf /etc/systemd/system/inbaid.service",
		"sudo rmdir --ignore-fail-on-non-empty /etc/systemd/system/inbaid.service.d",
		"sudo systemctl daemon-reload",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s", strings.Join(f.calls, "\n"))
	}
	// A dry run runs nothing.
	f.calls = nil
	if code := run([]string{"service", "uninstall", "--dry-run"}, &stdout, &stderr, noEnv); code != 0 || len(f.calls) != 0 {
		t.Fatalf("dry run: exit %d, ran %v", code, f.calls)
	}
}

func TestServiceStatus(t *testing.T) {
	srv := healthServer(t, 0)
	cfg := serviceTestConfig(t, srv.URL)
	useServiceHost(t, fakeServiceHostValue("linux", &fakeRun{}))
	var stdout, stderr bytes.Buffer
	// The fake prints nothing, so systemctl's answer is empty and the service is not active.
	if code := run([]string{"service", "status", "--config", cfg}, &stdout, &stderr, noEnv); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), srv.URL+"/healthz: ok") {
		t.Fatalf("stdout %q", stdout.String())
	}
}

func TestRenderDropInAddr(t *testing.T) {
	const head = "# Written by inbai service install. Running it again replaces this file.\n[Service]\nUser=ops\nEnvironment=INBAI_CONFIG=" + fakeConfigPath + "\n"
	if got := renderDropInAddr("ops", fakeConfigPath, fakeInbaidPath, "127.0.0.1:8787"); got != renderDropIn("ops", fakeConfigPath, fakeInbaidPath) {
		t.Fatalf("the default address changed the drop-in:\n%s", got)
	}
	got := renderDropInAddr("ops", fakeConfigPath, fakeInbaidPath, "127.0.0.1:9000")
	if want := head + "ExecStart=\nExecStart=" + fakeInbaidPath + " serve --config ${INBAI_CONFIG} --addr 127.0.0.1:9000\n"; got != want {
		t.Fatalf("drop-in:\n%s", got)
	}
}

func TestInstallServiceListensWhereTheAPIURLSays(t *testing.T) {
	for _, tc := range []struct {
		apiURL   string
		wantAddr string
	}{
		{"http://127.0.0.1:9100", "127.0.0.1:9100"},
		{"http://127.0.0.1:8787", ""},
		{"https://api.example.com", ""},
		{"http://10.0.0.5:9100", ""},
		{"http://127.0.0.1", ""},
	} {
		f := &fakeRun{}
		h := fakeServiceHostValue("linux", f)
		useServiceHost(t, h)
		p, err := h.plan(serviceOptions{ConfigPath: serviceTestConfig(t, tc.apiURL)})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(p.DropIn, " --addr "); got != (tc.wantAddr != "") {
			t.Errorf("%s: drop-in:\n%s", tc.apiURL, p.DropIn)
		}
		if tc.wantAddr != "" && !strings.Contains(p.DropIn, " serve --config ${INBAI_CONFIG} --addr "+tc.wantAddr+"\n") {
			t.Errorf("%s: drop-in:\n%s", tc.apiURL, p.DropIn)
		}
	}
}
