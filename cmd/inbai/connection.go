// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"io"
	"net/http"
	"time"
)

// apiConnection is a connection as the API lists it.
type apiConnection struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	ClientID   string     `json:"clientId"`
	ClientHost string     `json:"clientHost"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

func (c apiClient) connections(ctx context.Context, agent, cursor string, limit int) ([]apiConnection, string, error) {
	var out struct {
		Connections []apiConnection `json:"connections"`
		Next        string          `json:"next"`
	}
	_, err := c.call(ctx, http.MethodGet, withPage("/v1/connections", map[string]string{"agent": agent, "cursor": cursor}, limit), nil, &out)
	return out.Connections, out.Next, err
}

func (c apiClient) revokeConnection(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/v1/connections/"+pathSegment(id), nil, nil)
	return err
}

func connectionList(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("connection list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	agent := fs.String("agent", "", "only this agent's connections")
	limit := fs.Int("limit", 0, "page size, from 1 to 100")
	cursor := fs.String("cursor", "", "cursor from the previous page")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		writef(stderr, "usage: inbai connection list [--agent name] [--limit n] [--cursor token] [--config path] [--json]\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conns, next, err := client.connections(ctx, *agent, *cursor, *limit)
	if err != nil {
		writef(stderr, "connection list: %s\n", err)
		return 1
	}
	if *asJSON {
		if conns == nil {
			conns = []apiConnection{}
		}
		body := map[string]any{"connections": conns}
		if next != "" {
			body["next"] = next
		}
		emit(stdout, true, "", body)
		return 0
	}
	if len(conns) == 0 {
		writef(stdout, "No connections.\n")
		return 0
	}
	writef(stdout, "ID\tAGENT\tCLIENT\tCREATED\tLAST USED\tSTATE\n")
	for _, conn := range conns {
		used, state := "never", "active"
		if conn.LastUsedAt != nil {
			used = conn.LastUsedAt.UTC().Format(time.RFC3339)
		}
		if conn.RevokedAt != nil {
			state = "revoked " + conn.RevokedAt.UTC().Format(time.RFC3339)
		}
		writef(stdout, "%s\t%s\t%s\t%s\t%s\t%s\n", printable(conn.ID), printable(conn.Agent), printable(conn.ClientHost),
			conn.CreatedAt.UTC().Format(time.RFC3339), used, state)
	}
	if next != "" {
		writef(stdout, "next %s\n", next)
	}
	return 0
}

func connectionRevoke(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("connection revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai connection revoke [--config path] [--json] <connection-id>\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := client.revokeConnection(ctx, fs.Arg(0)); err != nil {
		writef(stderr, "connection revoke: %s\n", err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", map[string]string{"revoked": fs.Arg(0)})
		return 0
	}
	writef(stdout, "Revoked connection %s\n", fs.Arg(0))
	return 0
}
