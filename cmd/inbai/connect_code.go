// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode"
)

// apiConnectCode is the state of registration as the API returns it. Code is set only in
// the answer to a rotation.
type apiConnectCode struct {
	Code       string     `json:"code,omitempty"`
	CodeSet    bool       `json:"codeSet"`
	Enabled    bool       `json:"enabled"`
	RotatedAt  *time.Time `json:"rotatedAt,omitempty"`
	AgentLimit int        `json:"agentLimit"`
	Agents     int        `json:"agents"`
	Refused    int64      `json:"refusedCodes"`
}

// apiAgent is one agent as GET /v1/agents lists it.
type apiAgent struct {
	Agent        string     `json:"agent"`
	Label        string     `json:"label,omitempty"`
	Registered   bool       `json:"registered"`
	CreatedAt    *time.Time `json:"createdAt,omitempty"`
	Suspended    bool       `json:"suspended"`
	InboxesOwned int        `json:"inboxesOwned"`
}

// apiReconnectCode is a reconnect code as POST /v1/agents/{name}/reconnect returns it, once.
type apiReconnectCode struct {
	Agent     string    `json:"agent"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (c apiClient) reconnectAgent(ctx context.Context, agent string) (apiReconnectCode, error) {
	var out apiReconnectCode
	_, err := c.call(ctx, http.MethodPost, "/v1/agents/"+pathSegment(agent)+"/reconnect", map[string]string{}, &out)
	return out, err
}

func (c apiClient) connectCode(ctx context.Context, method, path string, in any) (apiConnectCode, error) {
	var out apiConnectCode
	_, err := c.call(ctx, method, path, in, &out)
	return out, err
}

func (c apiClient) agents(ctx context.Context, cursor string, limit int) ([]apiAgent, string, error) {
	var out struct {
		Agents []apiAgent `json:"agents"`
		Next   string     `json:"next"`
	}
	_, err := c.call(ctx, http.MethodGet, withPage("/v1/agents", map[string]string{"cursor": cursor}, limit), nil, &out)
	return out.Agents, out.Next, err
}

// printable returns s as it is when every character prints, and as a quoted Go string
// otherwise, so text an agent chose cannot move the cursor, clear the screen, or reorder
// what the terminal shows.
func printable(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
			return strconv.QuoteToASCII(s)
		}
	}
	return s
}

// connectCodeCmd runs one connect-code subcommand: status, rotate, on, off, or limit.
func connectCodeCmd(name string, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("connect-code "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wantArgs := 0
	if name == "limit" {
		wantArgs = 1
	}
	if fs.NArg() != wantArgs {
		usage := map[string]string{
			"status": "usage: inbai connect-code status [--config path] [--json]\n",
			"rotate": "usage: inbai connect-code rotate [--config path] [--json]\n",
			"on":     "usage: inbai connect-code on [--config path] [--json]\n",
			"off":    "usage: inbai connect-code off [--config path] [--json]\n",
			"limit":  "usage: inbai connect-code limit [--config path] [--json] <n>\n",
		}
		writef(stderr, "%s", usage[name])
		return 2
	}
	var limit int
	if name == "limit" {
		n, err := strconv.Atoi(fs.Arg(0))
		if err != nil || n < 0 {
			writef(stderr, "connect-code limit: <n> is a whole number, 0 or more; 0 is no limit\n")
			return 2
		}
		limit = n
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var state apiConnectCode
	var err error
	switch name {
	case "status":
		state, err = client.connectCode(ctx, http.MethodGet, "/v1/connect-code", nil)
	case "rotate":
		state, err = client.connectCode(ctx, http.MethodPost, "/v1/connect-code/rotate", map[string]string{})
	case "on":
		state, err = client.connectCode(ctx, http.MethodPost, "/v1/connect-code/on", map[string]string{})
	case "off":
		state, err = client.connectCode(ctx, http.MethodPost, "/v1/connect-code/off", map[string]string{})
	case "limit":
		state, err = client.connectCode(ctx, http.MethodPut, "/v1/connect-code/limit", map[string]int{"limit": limit})
	}
	if err != nil {
		writef(stderr, "connect-code %s: %s\n", name, err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", state)
		return 0
	}
	if state.Code != "" {
		writef(stdout, "Connect code, shown once: %s\n", state.Code)
		writef(stdout, "The earlier code no longer registers agents. Agents that registered with it keep working.\n")
	}
	printConnectState(stdout, state)
	return 0
}

func printConnectState(stdout io.Writer, state apiConnectCode) {
	switch {
	case !state.CodeSet:
		writef(stdout, "Registration: no connect code yet. Run inbai connect-code rotate to make one.\n")
	case state.Enabled:
		writef(stdout, "Registration: on\n")
	default:
		writef(stdout, "Registration: off\n")
	}
	if state.RotatedAt != nil {
		writef(stdout, "Code made: %s\n", state.RotatedAt.UTC().Format(time.RFC3339))
	}
	if state.AgentLimit == 0 {
		writef(stdout, "Registered agents: %d, no limit\n", state.Agents)
	} else {
		writef(stdout, "Registered agents: %d of %d\n", state.Agents, state.AgentLimit)
	}
	writef(stdout, "Refused codes: %d\n", state.Refused)
}

func agentReconnect(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("agent reconnect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai agent reconnect [--config path] [--json] <agent>\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	got, err := client.reconnectAgent(ctx, fs.Arg(0))
	if err != nil {
		writef(stderr, "agent reconnect: %s\n", err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", got)
		return 0
	}
	writef(stdout, "Reconnect code for %s, shown once: %s\n", printable(got.Agent), got.Code)
	writef(stdout, "It works once, until %s. Enter it where the connect code goes.\n", got.ExpiresAt.UTC().Format(time.RFC3339))
	return 0
}

func agentList(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("agent list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	limit := fs.Int("limit", 0, "page size, from 1 to 100")
	cursor := fs.String("cursor", "", "cursor from the previous page")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		writef(stderr, "usage: inbai agent list [--limit n] [--cursor token] [--config path] [--json]\n")
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	agents, next, err := client.agents(ctx, *cursor, *limit)
	if err != nil {
		writef(stderr, "agent list: %s\n", err)
		return 1
	}
	if *asJSON {
		if agents == nil {
			agents = []apiAgent{}
		}
		body := map[string]any{"agents": agents}
		if next != "" {
			body["next"] = next
		}
		emit(stdout, true, "", body)
		return 0
	}
	if len(agents) == 0 {
		writef(stdout, "No agents.\n")
		return 0
	}
	writef(stdout, "AGENT\tCREATED\tSTATE\tINBOXES\tLABEL\n")
	for _, agent := range agents {
		created, state := "-", "active"
		if agent.CreatedAt != nil {
			created = agent.CreatedAt.UTC().Format(time.RFC3339)
		}
		if agent.Suspended {
			state = "suspended"
		}
		writef(stdout, "%s\t%s\t%s\t%d\t%s\n", printable(agent.Agent), created, state, agent.InboxesOwned, printable(agent.Label))
	}
	if next != "" {
		writef(stdout, "next %s\n", next)
	}
	return 0
}
