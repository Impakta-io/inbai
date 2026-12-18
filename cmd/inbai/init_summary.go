// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

// publicHostGuideURL is the guide for a mail server that other servers can reach.
const publicHostGuideURL = "https://github.com/keystonelabs-hub/inbai/blob/main/docs/guides/public-host.md"

// initSummary is what a Docker-mode init prints when it is done.
type initSummary struct {
	domain        string
	mailHost      string
	configPath    string
	stackDir      string
	apiURL        string
	registerURL   string
	retentionDays int
	connect       initConnect

	// The rest is for a public install. publicURL is empty on a local one.
	publicURL string
	apiRecord map[string]string
	// service is nil when init did not run the service step.
	service    *initService
	reverseDNS bool
	mail       mailRecords
	mailOK     bool

	// switched is true when --local turned a public install back into a local one.
	switched bool
}

// summaryWriter writes the groups of the summary, each after a blank line.
type summaryWriter struct{ w io.Writer }

func (s summaryWriter) group(title string) { writef(s.w, "\n%s\n", title) }

func (s summaryWriter) line(format string, args ...any) {
	writef(s.w, "  "+format+"\n", args...)
}

func (s summaryWriter) steps(steps []string) {
	s.group("Do next")
	for i, step := range steps {
		s.line("%d. %s", i+1, step)
	}
}

// saveNow writes the connect code when init made one. It reports whether it did.
func (s initSummary) saveNow(out summaryWriter) bool {
	if s.connect.code == "" {
		return false
	}
	out.group("Save now")
	out.line("Connect code, shown once: %s", s.connect.code)
	out.line("An agent registers with it at POST %s. %s makes a new one.", s.registerURL, rotateCommand)
	return true
}

// connectLine is the connect code line of Connect agents when init did not show a code.
func (s initSummary) connectLine() string {
	if s.connect.exists {
		return "Connect code: already set, not shown again. " + rotateCommand + " replaces it."
	}
	return "No connect code yet: " + s.connect.reason + "."
}

// connectStep is the Do next step that makes a connect code, or "" when one is set.
func (s initSummary) connectStep() string {
	if s.connect.code != "" || s.connect.exists {
		return ""
	}
	return "After inbaid starts, make a connect code: " + rotateCommand
}

// serveCommand starts inbaid where the CLI looks for it.
func (s initSummary) serveCommand() string {
	if addr, ok := loopbackListenAddr(s.apiURL); ok && addr != inbaidUpstream {
		return "inbaid serve --addr " + addr
	}
	return "inbaid serve"
}

func (s initSummary) server(out summaryWriter) {
	out.group("Server")
	if s.service != nil {
		switch {
		case !s.service.installed:
			out.line("inbaid: not installed as a service: %s", s.service.detail)
		case s.service.healthy:
			out.line("inbaid: systemd service inbaid, healthy, starts at boot")
		default:
			out.line("inbaid: %s", s.service.detail)
		}
	}
	out.line("Config: %s (operator token and password)", s.configPath)
	out.line("Stack:  %s", s.stackDir)
	out.line("        Stop with: docker compose -f \"%s\" down", filepath.Join(s.stackDir, "compose.yaml"))
	if loopback(s.apiURL) {
		out.line("Local API (this host only): %s", s.apiURL)
	} else {
		out.line("API: %s", s.apiURL)
	}
	out.line("Operator login: operator@%s", s.domain)
	if s.retentionDays == 0 {
		out.line("Retention: messages are kept until they are deleted")
	} else {
		out.line("Retention: %d days", s.retentionDays)
	}
}

// renderPublic writes the summary of a public install.
func (s initSummary) renderPublic(w io.Writer) {
	out := summaryWriter{w}
	writef(w, "\ninbAI is installed for %s.\n", s.domain)
	saved := s.saveNow(out)

	out.group("Connect agents")
	out.line("MCP URL:      %s/mcp", s.publicURL)
	out.line("Register URL: %s", s.registerURL)
	if !saved {
		out.line("%s", s.connectLine())
	}

	steps := []string{"Publish the required DNS records below at your DNS provider."}
	if s.reverseDNS {
		steps = append(steps, fmt.Sprintf("Point %s at this server with an A record, and set the server's reverse DNS (PTR) to %s at your VPS provider.", s.mailHost, s.mailHost))
	}
	steps = append(steps, "Open inbound TCP ports 25, 80 and 443.")
	switch {
	case s.service == nil || !s.service.installed:
		steps = append(steps, "Start the server. Run "+serviceInstallCommand+", or run "+s.serveCommand()+" and leave it running.")
	case !s.service.healthy:
		steps = append(steps, "Find out why inbaid does not answer: "+serviceLogCommand)
	}
	if step := s.connectStep(); step != "" {
		steps = append(steps, step)
	}
	steps = append(steps, "Run: inbai doctor --wait 30m")
	out.steps(steps)

	s.dnsRecords(out)
	s.server(out)
}

// dnsRecords writes the records the operator must publish, then the optional ones and how
// many are not needed.
func (s initSummary) dnsRecords(out summaryWriter) {
	out.group("Required DNS records")
	out.line("%-13s  %s", "status", "record")
	out.line("%-13s  %s IN %s %s", "not checked", s.apiRecord["name"], s.apiRecord["type"], s.apiRecord["value"])
	addCommand := "inbai domain add --domain " + s.domain
	var records []zoneRecord
	ok := s.mailOK
	if ok {
		var err error
		records, err = s.mail.classify(s.domain, s.mailHost)
		ok = err == nil
	}
	if !ok {
		writef(out.w, "The mail DNS records could not be read yet. Run %s to see them.\n", addCommand)
		return
	}
	var optional []string
	notNeeded := 0
	for _, record := range records {
		switch record.need {
		case needRequired:
			writeRequiredRecord(out, record)
		case needNotNeeded:
			notNeeded++
		default:
			item := record.entry.Name + ". " + record.entry.Type
			if record.entry.Name == "_smtp._tls."+dnsName(s.domain) {
				item += " (TLS reports only)"
			}
			optional = append(optional, item)
		}
	}
	if len(optional) > 0 {
		writef(out.w, "Optional: %s.\n", strings.Join(optional, ", "))
	}
	switch notNeeded {
	case 0:
		writef(out.w, "%s prints the full zone.\n", addCommand)
	case 1:
		writef(out.w, "Not needed on this host: 1 record for mail clients and MTA-STS. %s prints the full zone.\n", addCommand)
	default:
		writef(out.w, "Not needed on this host: %d records for mail clients and MTA-STS. %s prints the full zone.\n", notNeeded, addCommand)
	}
}

// writeRequiredRecord writes a record as a BIND line after its status. A record in
// parentheses keeps its lines, indented under the first.
func writeRequiredRecord(out summaryWriter, record zoneRecord) {
	const indent = "                 " // the width of "  " + status column + "  "
	entry := record.entry
	first := entry.Name + ". IN " + entry.Type
	if len(entry.Data) > 0 && entry.Data[0] != "" {
		first += " " + entry.Data[0]
	}
	out.line("%-13s  %s", record.status, first)
	for _, more := range entry.Data[1:] {
		if strings.HasPrefix(more, ")") {
			writef(out.w, "%s%s\n", indent, more)
		} else {
			writef(out.w, "%s    %s\n", indent, more)
		}
	}
}

// renderLocal writes the summary of an install on this computer.
func (s initSummary) renderLocal(w io.Writer) {
	out := summaryWriter{w}
	writef(w, "\ninbAI is set up for %s on this computer.\n", s.domain)
	if !s.saveNow(out) {
		out.group("Connect agents")
		out.line("Register URL: %s", s.registerURL)
		out.line("%s", s.connectLine())
	}
	if !s.switched {
		inbox := "alice@" + s.domain
		steps := []string{
			"Start the server and leave it running: " + s.serveCommand(),
			"In a second terminal, create an inbox: inbai inbox create alice",
			fmt.Sprintf("Send a test message: inbai message send --from %s --to %s --subject hello --body hello", inbox, inbox),
			"Read it: inbai message list " + inbox,
		}
		if step := s.connectStep(); step != "" {
			steps = append(steps, step)
		}
		out.steps(steps)
	}
	s.server(out)
	if !s.switched {
		writef(w, "\nThis setup is local: it cannot send to or receive from other mail servers. For a real mail server see %s or run inbai init --public.\n", publicHostGuideURL)
	}
}
