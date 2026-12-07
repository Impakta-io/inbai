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

// apiAgentKey is an agent key as the API lists it. Key is set only in the response that
// issued it.
type apiAgentKey struct {
	ID         string     `json:"id"`
	Agent      string     `json:"agent"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
	Key        string     `json:"key,omitempty"`
}

func (c apiClient) createAgentKey(ctx context.Context, agent, label string) (apiAgentKey, error) {
	var out apiAgentKey
	_, err := c.call(ctx, http.MethodPost, "/v1/agents/"+pathSegment(agent)+"/keys", map[string]string{"label": label}, &out)
	return out, err
}

func (c apiClient) agentKeys(ctx context.Context, agent string) ([]apiAgentKey, error) {
	var out struct {
		Keys []apiAgentKey `json:"keys"`
	}
	_, err := c.call(ctx, http.MethodGet, "/v1/agents/"+pathSegment(agent)+"/keys", nil, &out)
	return out.Keys, err
}

func (c apiClient) revokeAgentKey(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/v1/keys/"+pathSegment(id), nil, nil)
	return err
}

func agentKeyCreate(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("agent key create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	label := fs.String("label", "", "text that says where the key is used")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai agent key create [--label text] [--config path] [--json] <agent>\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	key, err := client.createAgentKey(ctx, fs.Arg(0), *label)
	if err != nil {
		writef(stderr, "agent key create: %s\n", err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", key)
		return 0
	}
	writef(stdout, "Agent %s key id %s\n", key.Agent, key.ID)
	writef(stdout, "Key, shown once: %s\n", key.Key)
	return 0
}

func agentKeyList(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("agent key list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai agent key list [--config path] [--json] <agent>\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	keys, err := client.agentKeys(ctx, fs.Arg(0))
	if err != nil {
		writef(stderr, "agent key list: %s\n", err)
		return 1
	}
	if *asJSON {
		if keys == nil {
			keys = []apiAgentKey{}
		}
		emit(stdout, true, "", map[string]any{"keys": keys})
		return 0
	}
	if len(keys) == 0 {
		writef(stdout, "No keys for %s.\n", fs.Arg(0))
		return 0
	}
	writef(stdout, "ID\tCREATED\tLAST USED\tSTATE\tLABEL\n")
	for _, key := range keys {
		used, state := "never", "active"
		if key.LastUsedAt != nil {
			used = key.LastUsedAt.UTC().Format(time.RFC3339)
		}
		if key.RevokedAt != nil {
			state = "revoked " + key.RevokedAt.UTC().Format(time.RFC3339)
		}
		writef(stdout, "%s\t%s\t%s\t%s\t%s\n", key.ID, key.CreatedAt.UTC().Format(time.RFC3339), used, state, key.Label)
	}
	return 0
}

func agentKeyRevoke(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("agent key revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai agent key revoke [--config path] [--json] <key-id>\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := client.revokeAgentKey(ctx, fs.Arg(0)); err != nil {
		writef(stderr, "agent key revoke: %s\n", err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", map[string]string{"revoked": fs.Arg(0)})
		return 0
	}
	writef(stdout, "Revoked key %s\n", fs.Arg(0))
	return 0
}
