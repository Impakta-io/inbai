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
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

func backupCmd(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return snapshotCmd(args, stdout, stderr, getenv, "backup")
}

func restoreCmd(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return snapshotCmd(args, stdout, stderr, getenv, "restore")
}

func snapshotCmd(args []string, stdout, stderr io.Writer, getenv func(string) string, name string) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fileFlag := fs.String("file", "", "snapshot file")
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *fileFlag == "" {
		if name == "restore" {
			writef(stderr, "usage: inbai restore --file path [--config path] [--json]\n")
		} else {
			writef(stderr, "usage: inbai backup --file path [--config path] [--json]\n")
		}
		return 2
	}
	dsn, code := snapshotDatabaseURL(*configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		writef(stderr, "%s: %s\n", name, databaseError(err, dsn))
		return 1
	}
	defer db.Close()
	switch name {
	case "backup":
		snap, err := db.Export(ctx)
		if err != nil {
			writef(stderr, "backup: %s\n", databaseError(err, dsn))
			return 1
		}
		raw, err := store.Encode(snap)
		if err != nil {
			writef(stderr, "backup: %s\n", err)
			return 1
		}
		if err := os.WriteFile(*fileFlag, raw, 0o600); err != nil {
			writef(stderr, "backup: %s\n", err)
			return 1
		}
		reportSnapshot(stdout, *asJSON, "backup", *fileFlag, len(snap.Events), len(snap.Suppressions))
	case "restore":
		raw, err := os.ReadFile(*fileFlag)
		if err != nil {
			writef(stderr, "restore: %s\n", err)
			return 1
		}
		snap, err := store.Decode(raw)
		if err != nil {
			writef(stderr, "restore: %s\n", err)
			return 1
		}
		if err := db.Import(ctx, snap); err != nil {
			writef(stderr, "restore: %s\n", databaseError(err, dsn))
			return 1
		}
		reportSnapshot(stdout, *asJSON, "restore", *fileFlag, len(snap.Events), len(snap.Suppressions))
	default:
		writef(stderr, "unknown command %q\n", name)
		return 2
	}
	return 0
}

// snapshotDatabaseURL returns the inbAI database address for backup and
// restore. INBAI_DATABASE_URL wins. Without it, the address is databaseUrl in
// the config file, found as every other command finds it. The address is never
// written to stderr: it holds the database password.
func snapshotDatabaseURL(configFlag string, stderr io.Writer, getenv func(string) string) (string, int) {
	if getenv != nil {
		if dsn := strings.TrimSpace(getenv("INBAI_DATABASE_URL")); dsn != "" {
			return dsn, 0
		}
	}
	path, err := configFilePath(configFlag)
	if err != nil {
		writef(stderr, "config: %s\n", err)
		return "", 1
	}
	cfg, err := readConfig(path)
	if err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			// The message quotes a character of the file, which may be part
			// of the address, so only the offset is shown.
			writef(stderr, "read config %s: not valid JSON at byte %d\n", path, syntax.Offset)
		} else {
			writef(stderr, "read config %s: %s\n", path, err)
		}
		return "", 1
	}
	if dsn := strings.TrimSpace(cfg.DatabaseURL); dsn != "" {
		return dsn, 0
	}
	writef(stderr, "No inbAI database address. Set INBAI_DATABASE_URL, or set databaseUrl in %s (inbai init writes it in Docker mode; --config chooses another file). It is the inbAI database, not the Stalwart database.\n", path)
	return "", 2
}

// databaseError describes err from the inbAI database without the address.
// pgx puts the connection string, without the password, in a parse error, and
// the host and port in a network error, so those become fixed text. Any other
// message has the address, its password, and its host removed.
func databaseError(err error, dsn string) string {
	var parseErr *pgconn.ParseConfigError
	if errors.As(err, &parseErr) {
		return "the database address is not valid"
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return redactDatabaseURL(fmt.Sprintf("%s (SQLSTATE %s)", pgErr.Message, pgErr.Code), dsn)
	}
	var connErr *pgconn.ConnectError
	if errors.As(err, &connErr) {
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			return "cannot connect to the database: connection refused. Check that PostgreSQL runs."
		case errors.Is(err, context.DeadlineExceeded):
			return "cannot connect to the database: timed out. Check that PostgreSQL runs."
		}
		return "cannot connect to the database. Check that PostgreSQL runs and that the address is right."
	}
	return redactDatabaseURL(err.Error(), dsn)
}

// redactDatabaseURL replaces dsn, its password, and its host in msg.
func redactDatabaseURL(msg, dsn string) string {
	secrets := []string{dsn}
	if u, err := url.Parse(dsn); err == nil {
		if u.User != nil {
			if pw, ok := u.User.Password(); ok {
				secrets = append(secrets, pw, url.QueryEscape(pw), url.PathEscape(pw))
			}
		}
		secrets = append(secrets, u.Host, u.Hostname())
	}
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "[redacted]")
		}
	}
	return msg
}

func reportSnapshot(stdout io.Writer, asJSON bool, name, file string, events, suppressed int) {
	body := map[string]any{"file": file, "events": events, "suppressions": suppressed}
	if name == "backup" {
		emit(stdout, asJSON, fmt.Sprintf("backed up %d events and %d suppressed recipients\n", events, suppressed), body)
		if !asJSON {
			writef(stdout, "This file has no message bodies. Dump the Stalwart database and its volume as well.\n")
		}
		return
	}
	emit(stdout, asJSON, fmt.Sprintf("restored %d events and %d suppressed recipients\n", events, suppressed), body)
}
