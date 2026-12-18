// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package packaging

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func requireSh(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh needs a POSIX shell")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}
}

// runInstall runs install.sh with a minimal environment plus extra variables.
func runInstall(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"install.sh"}, args...)...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestInstallScriptSyntax(t *testing.T) {
	requireSh(t)
	if out, err := exec.Command("sh", "-n", "install.sh").CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
}

func TestInstallDryRun(t *testing.T) {
	requireSh(t)
	tests := []struct {
		name    string
		osName  string
		arch    string
		args    []string
		want    []string
		wantErr string
	}{
		{
			name: "linux amd64", osName: "Linux", arch: "x86_64",
			args: []string{"--version", "1.2.3", "--prefix", "/tmp/inbai-dry-run-bin"},
			want: []string{
				"platform: linux/amd64",
				"would download https://github.com/keystonelabs-hub/inbai/releases/download/v1.2.3/inbai_1.2.3_linux_amd64.tar.gz",
				"releases/download/v1.2.3/checksums.txt",
				"would verify the SHA-256",
				"into /tmp/inbai-dry-run-bin",
				"would check for Docker Engine and the Compose plugin",
				"Next: inbai init --public --domain <your-domain>",
			},
		},
		{
			name: "linux arm64 with docker", osName: "Linux", arch: "aarch64",
			args: []string{"--version=v1.2.3", "--prefix=/tmp/inbai-dry-run-bin", "--docker"},
			want: []string{
				"platform: linux/arm64",
				"inbai_1.2.3_linux_arm64.tar.gz",
				"would download https://get.docker.com to a temporary file and run it with sh",
			},
		},
		{
			name: "darwin arm64", osName: "Darwin", arch: "arm64",
			args: []string{"--version", "1.2.3", "--prefix", "/tmp/inbai-dry-run-bin"},
			want: []string{"platform: darwin/arm64", "inbai_1.2.3_darwin_arm64.tar.gz"},
		},
		{
			name: "unsupported os", osName: "FreeBSD", arch: "amd64",
			args:    []string{"--version", "1.2.3", "--prefix", "/tmp/inbai-dry-run-bin"},
			wantErr: "unsupported operating system: FreeBSD",
		},
		{
			name: "unsupported arch", osName: "Linux", arch: "riscv64",
			args:    []string{"--version", "1.2.3", "--prefix", "/tmp/inbai-dry-run-bin"},
			wantErr: "unsupported architecture: riscv64",
		},
		{
			name: "docker on darwin", osName: "Darwin", arch: "arm64",
			args:    []string{"--version", "1.2.3", "--docker"},
			wantErr: "--docker is supported on Linux only",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := []string{"INBAI_OS=" + tt.osName, "INBAI_ARCH=" + tt.arch}
			out, err := runInstall(t, env, append([]string{"--dry-run"}, tt.args...)...)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("want failure, got success:\n%s", out)
				}
				if !strings.Contains(out, tt.wantErr) {
					t.Fatalf("output lacks %q:\n%s", tt.wantErr, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("dry run failed: %v\n%s", err, out)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

func TestInstallDryRunWritesNothing(t *testing.T) {
	requireSh(t)
	prefix := filepath.Join(t.TempDir(), "bin")
	out, err := runInstall(t, []string{"INBAI_OS=Linux", "INBAI_ARCH=x86_64", "INBAI_VERSION=1.2.3", "INBAI_PREFIX=" + prefix}, "--dry-run")
	if err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(prefix); !os.IsNotExist(err) {
		t.Fatalf("dry run created %s", prefix)
	}
}

// fixture writes a release directory v1.2.3 holding a linux/amd64 archive and
// a checksums.txt, and returns the base URL and the archive path.
func fixture(t *testing.T, checksumOf string) (baseURL, archive string) {
	t.Helper()
	base := t.TempDir()
	rel := filepath.Join(base, "v1.2.3")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"inbai", "inbaid"} {
		body := []byte("#!/bin/sh\necho " + name + "\n")
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	const name = "inbai_1.2.3_linux_amd64.tar.gz"
	archive = filepath.Join(rel, name)
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	digest := hex.EncodeToString(sum[:])
	var sums string
	switch checksumOf {
	case "good":
		sums = digest + "  " + name + "\n"
	case "bad":
		sums = strings.Repeat("0", 64) + "  " + name + "\n"
	case "missing":
		sums = digest + "  inbai_1.2.3_linux_arm64.tar.gz\n"
	}
	if err := os.WriteFile(filepath.Join(rel, "checksums.txt"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}
	return "file://" + base, archive
}

func TestInstallFromFixture(t *testing.T) {
	requireSh(t)
	for _, tool := range []string{"curl", "tar", "install"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	tests := []struct {
		name      string
		checksum  string
		wantErr   string
		wantFiles bool
	}{
		{name: "good checksum", checksum: "good", wantFiles: true},
		{name: "checksum mismatch", checksum: "bad", wantErr: "SHA-256 mismatch"},
		{name: "missing checksum line", checksum: "missing", wantErr: "no line for inbai_1.2.3_linux_amd64.tar.gz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseURL, _ := fixture(t, tt.checksum)
			prefix := filepath.Join(t.TempDir(), "bin")
			tmpdir := t.TempDir()
			env := []string{
				"INBAI_OS=Linux", "INBAI_ARCH=x86_64", "INBAI_VERSION=1.2.3",
				"INBAI_BASE_URL=" + baseURL, "INBAI_PREFIX=" + prefix, "TMPDIR=" + tmpdir,
			}
			out, err := runInstall(t, env)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("want failure, got success:\n%s", out)
				}
				if !strings.Contains(out, tt.wantErr) {
					t.Fatalf("output lacks %q:\n%s", tt.wantErr, out)
				}
			} else if err != nil {
				t.Fatalf("install failed: %v\n%s", err, out)
			}
			for _, bin := range []string{"inbai", "inbaid"} {
				_, statErr := os.Stat(filepath.Join(prefix, bin))
				if tt.wantFiles && statErr != nil {
					t.Errorf("%s not installed: %v", bin, statErr)
				}
				if !tt.wantFiles && statErr == nil {
					t.Errorf("%s installed despite %s", bin, tt.name)
				}
			}
			left, _ := os.ReadDir(tmpdir)
			if len(left) != 0 {
				t.Errorf("temporary directory not removed: %d entries left", len(left))
			}
		})
	}
}

func TestInstallResolvedVersionIsValidated(t *testing.T) {
	requireSh(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not found")
	}
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "bad tag", body: `[{"tag_name": "v1.2.3/../x"}]`, wantErr: "invalid version"},
		{name: "good tag", body: `[{"tag_name": "v1.2.3"}]`, wantErr: "inbai_1.2.3_linux_amd64.tar.gz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			api := filepath.Join(dir, "releases.json")
			if err := os.WriteFile(api, []byte(tt.body), 0o644); err != nil {
				t.Fatal(err)
			}
			env := []string{
				"INBAI_OS=Linux", "INBAI_ARCH=x86_64",
				"INBAI_API_URL=file://" + api,
				"INBAI_BASE_URL=file://" + filepath.Join(dir, "missing"),
				"INBAI_PREFIX=" + filepath.Join(dir, "bin"),
			}
			out, err := runInstall(t, env)
			if err == nil {
				t.Fatalf("want failure, got success:\n%s", out)
			}
			if !strings.Contains(out, tt.wantErr) {
				t.Fatalf("output lacks %q:\n%s", tt.wantErr, out)
			}
		})
	}
}
