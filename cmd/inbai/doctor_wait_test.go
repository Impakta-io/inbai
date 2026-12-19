// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/doctor"
)

// useFakeClock replaces the clock and the pause of doctor --wait. A pause moves the clock
// forward and takes no real time. It returns the number of pauses so far.
func useFakeClock(t *testing.T) *int {
	t.Helper()
	oldNow, oldSleep, oldInterval := doctorNow, doctorSleep, doctorInterval
	t.Cleanup(func() { doctorNow, doctorSleep, doctorInterval = oldNow, oldSleep, oldInterval })
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pauses := 0
	doctorNow = func() time.Time { return now }
	doctorSleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		pauses++
		now = now.Add(d)
		return nil
	}
	doctorInterval = 20 * time.Second
	return &pauses
}

type roundResult struct {
	lines []doctor.Line
	err   error
}

// script returns a round function that plays results in order and repeats the last one.
func script(results ...roundResult) (func(context.Context) ([]doctor.Line, error), *int) {
	calls := 0
	return func(context.Context) ([]doctor.Line, error) {
		r := results[min(calls, len(results)-1)]
		calls++
		return r.lines, r.err
	}, &calls
}

func okLine(text string) doctor.Line  { return doctor.Line{OK: true, Text: text} }
func badLine(text string) doctor.Line { return doctor.Line{Text: text} }

func TestDoctorWaitPrintsChangedLinesThenTheSummary(t *testing.T) {
	pauses := useFakeClock(t)
	round, calls := script(
		roundResult{lines: []doctor.Line{okLine("A: ok"), badLine("B: fix: publish it"), badLine("C: fix: publish it")}},
		roundResult{lines: []doctor.Line{okLine("A: ok"), badLine("B: fix: publish it"), badLine("C: fix: publish it")}},
		roundResult{lines: []doctor.Line{okLine("A: ok"), okLine("B: ok"), badLine("C: fix: publish it")}},
		roundResult{lines: []doctor.Line{okLine("A: ok"), okLine("B: ok"), okLine("C: ok")}},
	)
	var stdout, stderr bytes.Buffer
	code := doctorWait(context.Background(), round, 30*time.Minute, false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	want := "A: ok\nB: fix: publish it\nC: fix: publish it\n" +
		"2 checks still open. Waiting up to 30m0s, checking every 20s.\n" +
		"B: ok\n" +
		"C: ok\n" +
		"All 3 checks pass.\n"
	if stdout.String() != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
	}
	if *calls != 4 || *pauses != 3 {
		t.Fatalf("%d rounds, %d pauses", *calls, *pauses)
	}
}

func TestDoctorWaitHealthyOnTheFirstRoundDoesNotWait(t *testing.T) {
	pauses := useFakeClock(t)
	round, _ := script(roundResult{lines: []doctor.Line{okLine("A: ok")}})
	var stdout, stderr bytes.Buffer
	if code := doctorWait(context.Background(), round, time.Minute, false, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if stdout.String() != "A: ok\nAll 1 checks pass.\n" || *pauses != 0 {
		t.Fatalf("stdout %q, %d pauses", stdout.String(), *pauses)
	}
}

func TestDoctorWaitTimesOutAndPrintsTheOpenLines(t *testing.T) {
	pauses := useFakeClock(t)
	round, calls := script(roundResult{lines: []doctor.Line{okLine("A: ok"), badLine("B: fix: publish it")}})
	var stdout, stderr bytes.Buffer
	code := doctorWait(context.Background(), round, time.Minute, false, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d", code)
	}
	want := "A: ok\nB: fix: publish it\n" +
		"1 checks still open. Waiting up to 1m0s, checking every 20s.\n" +
		"Time ran out after 1m0s with 1 checks still open:\n" +
		"B: fix: publish it\n"
	if stdout.String() != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
	}
	// Three pauses of 20s, then a fourth round at the deadline.
	if *pauses != 3 || *calls != 4 {
		t.Fatalf("%d rounds, %d pauses", *calls, *pauses)
	}
}

func TestDoctorWaitSurvivesAFailingRound(t *testing.T) {
	useFakeClock(t)
	boom := errors.New("stalwart is not reachable")
	round, _ := script(
		roundResult{err: boom},
		roundResult{err: boom},
		roundResult{lines: []doctor.Line{okLine("A: ok")}},
	)
	var stdout, stderr bytes.Buffer
	code := doctorWait(context.Background(), round, 30*time.Minute, false, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
	if got := strings.Count(stderr.String(), "stalwart is not reachable"); got != 1 {
		t.Fatalf("the error was printed %d times: %s", got, stderr.String())
	}
	if stdout.String() != "A: ok\nAll 1 checks pass.\n" {
		t.Fatalf("stdout %q", stdout.String())
	}
}

func TestDoctorWaitExitsOneWithTheErrorWhenNoRoundEverRan(t *testing.T) {
	useFakeClock(t)
	round, _ := script(roundResult{err: errors.New("stalwart is not reachable")})
	var stdout, stderr bytes.Buffer
	if code := doctorWait(context.Background(), round, time.Minute, false, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if stdout.Len() != 0 || strings.Count(stderr.String(), "stalwart is not reachable") != 2 {
		t.Fatalf("stdout %q stderr %q", stdout.String(), stderr.String())
	}
}

func TestDoctorWaitStopsOnCancel(t *testing.T) {
	useFakeClock(t)
	ctx, cancel := context.WithCancel(context.Background())
	round, calls := script(roundResult{lines: []doctor.Line{badLine("B: fix: publish it")}})
	wrapped := func(c context.Context) ([]doctor.Line, error) {
		lines, err := round(c)
		cancel()
		return lines, err
	}
	var stdout, stderr bytes.Buffer
	if code := doctorWait(ctx, wrapped, time.Hour, false, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if *calls != 1 || !strings.Contains(stdout.String(), "Stopped with 1 checks still open:\nB: fix: publish it\n") {
		t.Fatalf("%d rounds, stdout %q", *calls, stdout.String())
	}
}

func TestDoctorWaitJSONPrintsOnceAtTheEnd(t *testing.T) {
	useFakeClock(t)
	round, _ := script(
		roundResult{lines: []doctor.Line{okLine("A: ok"), badLine("B: fix: publish it")}},
		roundResult{lines: []doctor.Line{okLine("A: ok"), okLine("B: ok")}},
	)
	var stdout, stderr bytes.Buffer
	if code := doctorWait(context.Background(), round, time.Hour, true, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := `{"checks":[{"ok":true,"text":"A: ok"},{"ok":true,"text":"B: ok"}],"healthy":true}` + "\n"
	if stdout.String() != want {
		t.Fatalf("stdout %q", stdout.String())
	}
	round, _ = script(roundResult{lines: []doctor.Line{badLine("B: fix: publish it")}})
	stdout.Reset()
	if code := doctorWait(context.Background(), round, time.Minute, true, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if strings.Count(stdout.String(), `"healthy"`) != 1 || !strings.Contains(stdout.String(), `"healthy":false`) {
		t.Fatalf("stdout %q", stdout.String())
	}
}

func TestDoctorRejectsANegativeWait(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--wait", "-5m", "--config", filepath.Join(t.TempDir(), "missing.json")}, &stdout, &stderr, noEnv)
	if code != 2 || !strings.Contains(stderr.String(), "--wait must not be negative") {
		t.Fatalf("exit %d stderr %s", code, stderr.String())
	}
}

func TestDoctorWaitRunsThroughTheCommand(t *testing.T) {
	pauses := useFakeClock(t)
	const zone = "example.com. MX 10 mail.example.com.\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := methodName(t, r.Body)
		switch name {
		case "x:Domain/query":
			writeInit(w, name, "q", map[string]any{"ids": []string{"dom"}})
		case "x:Domain/get":
			writeInit(w, name, "g", map[string]any{"list": []any{
				map[string]any{"id": "dom", "name": "example.com", "dnsZoneFile": zone},
			}})
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"domain":"example.com","hostname":"mail.example.com","stalwartUrl":"` + srv.URL + `","apiKey":"k"}` + "\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := doctorProbe
	doctorProbe = refusedProbe{}
	t.Cleanup(func() { doctorProbe = previous })

	var stdout, stderr bytes.Buffer
	code := run([]string{"doctor", "--wait", "1m", "--config", path}, &stdout, &stderr, noEnv)
	if code != 1 {
		t.Fatalf("exit %d stderr %s\n%s", code, stderr.String(), stdout.String())
	}
	out := stdout.String()
	if strings.Count(out, "Port 25 mail.example.com: fix:") != 2 || !strings.Contains(out, "Time ran out after 1m0s with") || *pauses != 3 {
		t.Fatalf("%d pauses, stdout:\n%s", *pauses, out)
	}
}
