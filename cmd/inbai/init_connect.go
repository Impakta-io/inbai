// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// rotateCommand is the command that makes a connect code when init could not.
const rotateCommand = "inbai connect-code rotate"

// firstConnectCode stores a new connect code in the inbAI database at dsn when the database
// has none, and returns the code. created is false when a code already exists: it is not
// shown again, because only its hash is stored. Tests replace it.
var firstConnectCode = storeFirstConnectCode

func storeFirstConnectCode(ctx context.Context, dsn string) (code string, created bool, err error) {
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return "", false, err
	}
	defer db.Close()
	code, hash, err := auth.NewConnectCode()
	if err != nil {
		return "", false, err
	}
	created, err = db.FirstConnectCode(ctx, hash, time.Now().UTC(), "operator", "connect-code.rotate", "connect code")
	if err != nil || !created {
		return "", false, err
	}
	return code, true, nil
}

// initConnect is what init did about the connect code. code is set when init made one.
// exists is true when the database already had one. reason says why there is none.
type initConnect struct {
	code   string
	exists bool
	reason string
}

// makeConnectCode makes the server's first connect code when init knows the inbAI database.
// It never fails init: without a database, or when the database cannot be reached, init
// says to run rotateCommand once inbaid runs. The code is printed by init and is written to
// no file and no log.
func makeConnectCode(dsn string) initConnect {
	if dsn == "" {
		return initConnect{reason: "init has no inbAI database URL"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code, created, err := firstConnectCode(ctx, dsn)
	switch {
	case err != nil:
		return initConnect{reason: "the inbAI database could not be reached: " + err.Error()}
	case !created:
		return initConnect{exists: true}
	}
	return initConnect{code: code}
}

// print tells the operator the connect code, once, or how to make one.
func (c initConnect) print(stdout io.Writer, registerURL string) {
	switch {
	case c.code != "":
		writef(stdout, "Connect code, shown once: %s\n", c.code)
		writef(stdout, "An agent registers with it at POST %s. %s replaces it.\n", registerURL, rotateCommand)
	case c.exists:
		writef(stdout, "A connect code is already set and is not shown again. %s replaces it.\n", rotateCommand)
	default:
		writef(stdout, "No connect code yet: %s. After inbaid starts, run: %s\n", c.reason, rotateCommand)
	}
}

// fill adds the connect code, or the command that makes one, to init's JSON output.
func (c initConnect) fill(payload map[string]any) {
	switch {
	case c.code != "":
		payload["connectCode"] = c.code
	case c.exists:
		payload["connectCodeSet"] = true
	default:
		payload["connectCodeNext"] = rotateCommand
	}
}
