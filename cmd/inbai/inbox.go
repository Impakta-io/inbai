// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/config"
)

func inboxCreate(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("inbox create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default inbai/config.json in the user config directory)")
	asJSON := fs.Bool("json", false, "print JSON")
	quotaBytes := fs.Int64("quota-bytes", 0, "optional per-inbox disk storage cap in bytes")
	domain := fs.String("domain", "", "domain to create the inbox in (default is the config domain)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 || *quotaBytes < 0 {
		writef(stderr, "usage: inbai inbox create [--domain name] [--quota-bytes n] <local-part>\n")
		return 2
	}
	local := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	cfg, path, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	created, err := client.createInbox(ctx, local, strings.ToLower(strings.TrimSpace(*domain)), *quotaBytes)
	if err != nil {
		writef(stderr, "inbox create: %s\n", err)
		return 1
	}
	if cfg.Inboxes == nil {
		cfg.Inboxes = map[string]string{}
	}
	cfg.Inboxes[created.Address] = created.ID
	if err := writeConfig(path, cfg); err != nil {
		writef(stderr, "write config: %s\n", err)
		return 1
	}
	emit(stdout, *asJSON, "Created "+created.Address+"\n", created)
	return 0
}

func inboxList(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("inbox list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		writef(stderr, "usage: inbai inbox list [--limit n] [--cursor token] [--config path] [--json]\n")
		fs.PrintDefaults()
	}
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON")
	cursor := fs.String("cursor", "", "opaque cursor from the previous page")
	limit := fs.Int("limit", 0, "page size, from 1 to 100")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	_, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inboxes, next, err := client.listInboxes(ctx, *cursor, *limit)
	if err != nil {
		writef(stderr, "inbox list: %s\n", err)
		return 1
	}
	if *asJSON {
		body := map[string]any{"inboxes": inboxes}
		if next != "" {
			body["next"] = next
		}
		emit(stdout, true, "", body)
		return 0
	}
	if len(inboxes) == 0 {
		writef(stdout, "No inboxes.\n")
	} else {
		for _, inbox := range inboxes {
			writef(stdout, "%s\t%s\n", inbox.Address, inbox.ID)
		}
	}
	if next != "" {
		writef(stdout, "next %s\n", next)
	}
	return 0
}

func inboxDelete(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("inbox delete", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai inbox delete <address|local-part>\n")
		return 2
	}
	cfg, path, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	address, id, ok := resolveInbox(cfg, fs.Arg(0))
	if !ok {
		writef(stderr, "inbox delete: %s is not in the config.\n", address)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := client.deleteInbox(ctx, id); err != nil {
		writef(stderr, "inbox delete: %s\n", err)
		return 1
	}
	delete(cfg.Inboxes, address)
	if err := writeConfig(path, cfg); err != nil {
		writef(stderr, "write config: %s\n", err)
		return 1
	}
	writef(stdout, "Deleted %s\n", address)
	return 0
}

func messageList(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("message list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default inbai/config.json in the user config directory)")
	asJSON := fs.Bool("json", false, "print JSON")
	query := fs.String("query", "", "search message text")
	cursor := fs.String("cursor", "", "opaque cursor from the previous page")
	limit := fs.Int("limit", 0, "page size, from 1 to 100")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		writef(stderr, "usage: inbai message list [--query text] <address|local-part>\n")
		return 2
	}
	cfg, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	address, accountID, ok := resolveInbox(cfg, fs.Arg(0))
	if !ok {
		writef(stderr, "message list: %s is not in the config. Create it with inbai inbox create.\n", address)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	messages, next, err := client.listMessages(ctx, accountID, *query, *cursor, *limit)
	if err != nil {
		writef(stderr, "message list: %s\n", err)
		return 1
	}
	if *asJSON {
		body := map[string]any{"messages": messages}
		if next != "" {
			body["next"] = next
		}
		emit(stdout, true, "", body)
		return 0
	}
	if len(messages) == 0 {
		writef(stdout, "No messages.\n")
	} else {
		for _, message := range messages {
			writef(stdout, "%s\t%s\n", message.Subject, message.Preview)
		}
	}
	if next != "" {
		writef(stdout, "next %s\n", next)
	}
	return 0
}

func messageSend(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("message send", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default inbai/config.json in the user config directory)")
	asJSON := fs.Bool("json", false, "print JSON")
	from := fs.String("from", "", "sender address")
	to := fs.String("to", "", "recipient address")
	subject := fs.String("subject", "", "subject")
	body := fs.String("body", "", "plain text body")
	attach := fs.String("attach", "", "file to attach")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *from == "" || *to == "" || *subject == "" {
		writef(stderr, "usage: inbai message send --from <address|local-part> --to <address> --subject <text> [--body <text>] [--attach <file>]\n")
		return 2
	}
	cfg, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	fromAddress, accountID, ok := resolveInbox(cfg, *from)
	if !ok {
		writef(stderr, "message send: %s is not in the config. Create it with inbai inbox create.\n", fromAddress)
		return 1
	}
	files, code := readAttach(*attach, stderr)
	if code != 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := client.send(ctx, accountID, apiSend{From: fromAddress, To: *to, Subject: *subject, Text: *body, Attachments: files})
	if err != nil {
		writef(stderr, "message send: %s\n", err)
		return 1
	}
	emit(stdout, *asJSON, "Sent "+*subject+" to "+*to+"\n", map[string]string{"status": "submitted"})
	return 0
}

func messageGet(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("message get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default inbai/config.json in the user config directory)")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		writef(stderr, "usage: inbai message get <address|local-part> <message-id>\n")
		return 2
	}
	cfg, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	address, accountID, ok := resolveInbox(cfg, fs.Arg(0))
	if !ok {
		writef(stderr, "message get: %s is not in the config. Create it with inbai inbox create.\n", address)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	message, err := client.getMessage(ctx, accountID, fs.Arg(1))
	if err != nil {
		writef(stderr, "message get: %s\n", err)
		return 1
	}
	if *asJSON {
		emit(stdout, true, "", message)
		return 0
	}
	writef(stdout, "%s\n%s\n", message.Subject, message.Text)
	if message.TextTruncated {
		writef(stdout, "note: the body was cut at the 1 MiB limit; the message is longer than shown\n")
	}
	for _, file := range message.Attachments {
		if file.BlobID == "" {
			writef(stdout, "attachment %s\n", file.Name)
			continue
		}
		writef(stdout, "attachment %s %s\n", file.BlobID, file.Name)
	}
	return 0
}

func messageAttachment(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("message attachment", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file")
	output := fs.String("output", "", "file to write")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 3 || *output == "" {
		writef(stderr, "usage: inbai message attachment --output <file> <address|local-part> <message-id> <blob-id>\n")
		return 2
	}
	cfg, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	address, accountID, ok := resolveInbox(cfg, fs.Arg(0))
	if !ok {
		writef(stderr, "message attachment: %s is not in the config.\n", address)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	data, err := client.download(ctx, accountID, fs.Arg(1), fs.Arg(2))
	if err != nil {
		writef(stderr, "message attachment: %s\n", err)
		return 1
	}
	if err := os.WriteFile(*output, data, 0o600); err != nil {
		writef(stderr, "message attachment: %s\n", err)
		return 1
	}
	writef(stdout, "Wrote %s\n", *output)
	return 0
}

func messageReply(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("message reply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default inbai/config.json in the user config directory)")
	asJSON := fs.Bool("json", false, "print JSON")
	to := fs.String("to", "", "recipient address")
	body := fs.String("body", "", "plain text body")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 || *to == "" {
		writef(stderr, "usage: inbai message reply --to <address> [--body <text>] <address|local-part> <message-id>\n")
		return 2
	}
	cfg, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	address, accountID, ok := resolveInbox(cfg, fs.Arg(0))
	if !ok {
		writef(stderr, "message reply: %s is not in the config. Create it with inbai inbox create.\n", address)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := client.reply(ctx, accountID, fs.Arg(1), apiSend{From: address, To: *to, Text: *body})
	if err != nil {
		writef(stderr, "message reply: %s\n", err)
		return 1
	}
	emit(stdout, *asJSON, "Replied to "+fs.Arg(1)+"\n", map[string]string{"status": "submitted"})
	return 0
}

func messageDelete(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("message delete", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default inbai/config.json in the user config directory)")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		writef(stderr, "usage: inbai message delete <address|local-part> <message-id>\n")
		return 2
	}
	cfg, _, client, code := openAPI(configPath, stderr, getenv)
	if code != 0 {
		return code
	}
	address, accountID, ok := resolveInbox(cfg, fs.Arg(0))
	if !ok {
		writef(stderr, "message delete: %s is not in the config. Create it with inbai inbox create.\n", address)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := client.deleteMessage(ctx, accountID, fs.Arg(1)); err != nil {
		writef(stderr, "message delete: %s\n", err)
		return 1
	}
	emit(stdout, *asJSON, "Deleted "+fs.Arg(1)+"\n", map[string]string{"deleted": fs.Arg(1)})
	return 0
}

func readAttach(path string, stderr io.Writer) ([]apiFile, int) {
	if path == "" {
		return nil, 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		writef(stderr, "message send: %s\n", err)
		return nil, 1
	}
	return []apiFile{{
		Name: filepath.Base(path),
		Type: mime.TypeByExtension(filepath.Ext(path)),
		Data: data,
	}}, 0
}

func openAPI(configPath *string, stderr io.Writer, getenv func(string) string) (config.File, string, apiClient, int) {
	path, err := configFilePath(*configPath)
	if err != nil {
		writef(stderr, "config: %s\n", err)
		return config.File{}, "", apiClient{}, 1
	}
	cfg, err := readConfig(path)
	if err != nil {
		writef(stderr, "read config: %s\n", err)
		return config.File{}, "", apiClient{}, 1
	}
	base := apiBaseURL(cfg.APIURL, stderr)
	token, code := resolveAPIToken(base, cfg, stderr, getenv)
	if code != 0 {
		return config.File{}, "", apiClient{}, code
	}
	return cfg, path, apiClient{base: base, token: token}, 0
}

func resolveAPIToken(base string, cfg config.File, stderr io.Writer, getenv func(string) string) (string, int) {
	token, code, problem := lookupAPIToken(context.Background(), base, cfg, getenv)
	if code != 0 {
		writef(stderr, "%s\n", problem)
	}
	return token, code
}

// lookupAPIToken finds the bearer token in the same order as resolveAPIToken, and writes
// nothing. On failure it returns the exit code and the message resolveAPIToken prints. A
// token exchange ends after 30 seconds, or earlier when ctx ends.
func lookupAPIToken(ctx context.Context, base string, cfg config.File, getenv func(string) string) (string, int, string) {
	if getenv != nil {
		if token := getenv("INBAI_OPERATOR_TOKEN"); token != "" {
			return token, 0, ""
		}
		id := getenv("INBAI_CLIENT_ID")
		secret := getenv("INBAI_CLIENT_SECRET")
		if id != "" || secret != "" {
			if id == "" || secret == "" {
				return "", 2, "INBAI_CLIENT_ID and INBAI_CLIENT_SECRET must both be set."
			}
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			token, err := exchangeToken(ctx, base, id, secret)
			if err != nil {
				return "", 1, "auth: " + err.Error()
			}
			return token, 0, ""
		}
	}
	if cfg.ClientID != "" && cfg.ClientSecret != "" {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		token, err := exchangeToken(ctx, base, cfg.ClientID, cfg.ClientSecret)
		if err != nil {
			return "", 1, "auth: " + err.Error()
		}
		return token, 0, ""
	}
	if cfg.OperatorToken != "" {
		return cfg.OperatorToken, 0, ""
	}
	return "", 2, "INBAI_OPERATOR_TOKEN is required, or run inbai login."
}

func emit(stdout io.Writer, asJSON bool, text string, value any) {
	if !asJSON {
		writef(stdout, "%s", text)
		return
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
}

// resolveInbox turns an inbox argument into the address stored in the config
// and its account id. A value with an @ is an address. A bare local part gets
// the config domain, and both are lowercased the way inbox create does. When
// the config has no domain, a bare name is looked up as given. The returned
// address is the resolved one even when it is not in the config.
func resolveInbox(cfg config.File, arg string) (address, id string, ok bool) {
	address = strings.ToLower(strings.TrimSpace(arg))
	if !strings.Contains(address, "@") && cfg.Domain != "" {
		address += "@" + strings.ToLower(cfg.Domain)
	}
	id, ok = cfg.Inboxes[address]
	return address, id, ok
}
