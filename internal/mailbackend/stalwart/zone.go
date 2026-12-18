// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package stalwart

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"
)

// Record is one mail-related entry from a Stalwart zone file.
type Record struct {
	Name  string
	Type  string
	Value string
}

// Finding is the result of comparing one record with public DNS.
type Finding struct {
	Name   string
	Type   string
	Status string
}

// Resolver looks up the records domain add checks.
type Resolver interface {
	LookupMX(context.Context, string) ([]*net.MX, error)
	LookupTXT(context.Context, string) ([]string, error)
}

// ParseZone reads a BIND zone file and returns its MX and TXT records.
func ParseZone(text string) ([]Record, error) {
	entries, err := Entries(text)
	if err != nil {
		return nil, err
	}
	var records []Record
	for _, entry := range entries {
		if entry.Type == "MX" || entry.Type == "TXT" {
			records = append(records, Record{Name: entry.Name, Type: entry.Type, Value: entry.Value})
		}
	}
	return records, nil
}

// Entry is one record of a zone file, of any type, with the text it was written as.
type Entry struct {
	// Name is the owner name, lower case, without the trailing dot.
	Name string
	// Type is the record type in upper case, such as MX, TXT, SRV or CNAME.
	Type  string
	Value string
	// Data is the record data as the zone file writes it: the rest of the line after the
	// type, then each further line of a record in parentheses. Each line is trimmed and has
	// no comment.
	Data []string
}

// Entries reads a BIND zone file and returns every record in it, in order. A record in
// parentheses may span several lines.
func Entries(text string) ([]Entry, error) {
	origin := ""
	var entries []Entry
	var lines []string
	depth := 0
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := stripComment(strings.TrimSpace(raw))
		if line == "" {
			continue
		}
		lines = append(lines, line)
		depth += parenDepth(line)
		if depth > 0 {
			continue
		}
		depth = 0
		record := lines
		lines = nil
		if strings.HasPrefix(record[0], "$") {
			fields := strings.Fields(record[0])
			if len(fields) >= 2 && strings.EqualFold(fields[0], "$ORIGIN") {
				origin = normalizeName(fields[1])
			}
			continue
		}
		entry, ok, err := parseEntry(record, origin)
		if err != nil {
			return nil, err
		}
		if ok {
			entries = append(entries, entry)
		}
	}
	if len(lines) > 0 {
		// A parenthesis that never closes runs to the end of the file.
		entry, ok, err := parseEntry(lines, origin)
		if err != nil {
			return nil, err
		}
		if ok {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// parseEntry reads one record from its lines. ok is false for a line that is not a record.
func parseEntry(lines []string, origin string) (Entry, bool, error) {
	tokens := tokenize(flattenParentheses(strings.Join(lines, "\n")))
	if len(tokens) < 2 {
		return Entry{}, false, nil
	}
	name := qualify(tokens[0].text, origin)
	i := 1
	if i < len(tokens) && isTTL(tokens[i].text) {
		i++
	}
	if i < len(tokens) && strings.EqualFold(tokens[i].text, "IN") {
		i++
	}
	if i >= len(tokens) {
		return Entry{}, false, nil
	}
	kind := strings.ToUpper(tokens[i].text)
	value, err := rdata(kind, tokens[i+1:])
	if err != nil && (kind == "MX" || kind == "TXT") {
		return Entry{}, false, err
	}
	return Entry{Name: name, Type: kind, Value: value, Data: entryData(lines, i)}, true, nil
}

// entryData is the text of a record after its type token, which is token number typeIndex
// of the first line.
func entryData(lines []string, typeIndex int) []string {
	first := lines[0]
	for n := 0; n <= typeIndex; n++ {
		first = strings.TrimLeftFunc(first, unicode.IsSpace)
		end := strings.IndexFunc(first, unicode.IsSpace)
		if end < 0 {
			first = ""
			break
		}
		first = first[end:]
	}
	data := []string{strings.TrimSpace(first)}
	return append(data, lines[1:]...)
}

// parenDepth is how much line opens parentheses, outside quoted strings.
func parenDepth(line string) int {
	depth := 0
	quoted := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			quoted = !quoted
		case '(':
			if !quoted {
				depth++
			}
		case ')':
			if !quoted {
				depth--
			}
		}
	}
	return depth
}

// Check compares MX and TXT records with a resolver.
func Check(ctx context.Context, records []Record, resolver Resolver) []Finding {
	var findings []Finding
	seen := map[string][]string{}
	mxSeen := map[string][]*net.MX{}
	mxErr := map[string]error{}
	txtErr := map[string]error{}
	for _, record := range records {
		if record.Type != "MX" && record.Type != "TXT" {
			continue
		}
		finding := Finding{Name: record.Name, Type: record.Type, Status: "not published"}
		switch record.Type {
		case "MX":
			hosts, ok := mxSeen[record.Name]
			err, looked := mxErr[record.Name]
			if !ok && !looked {
				hosts, err = resolver.LookupMX(ctx, record.Name)
				mxSeen[record.Name] = hosts
				mxErr[record.Name] = err
			}
			finding.Status = mxStatus(record.Value, hosts, err)
		case "TXT":
			values, ok := seen[record.Name]
			err, looked := txtErr[record.Name]
			if !ok && !looked {
				values, err = resolver.LookupTXT(ctx, record.Name)
				seen[record.Name] = values
				txtErr[record.Name] = err
			}
			finding.Status = txtStatus(record.Value, values, err)
		}
		findings = append(findings, finding)
	}
	return findings
}

func mxStatus(want string, hosts []*net.MX, err error) string {
	if notFound(err) {
		return "not published"
	}
	if err != nil {
		return "lookup failed"
	}
	for _, host := range hosts {
		got := fmt.Sprintf("%d %s", host.Pref, normalizeName(host.Host))
		if got == want {
			return "published"
		}
	}
	if len(hosts) == 0 {
		return "not published"
	}
	return "mismatch"
}

func txtStatus(want string, values []string, err error) string {
	if notFound(err) {
		return "not published"
	}
	if err != nil {
		return "lookup failed"
	}
	for _, value := range values {
		if value == want {
			return "published"
		}
	}
	if len(values) == 0 {
		return "not published"
	}
	return "mismatch"
}

func notFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

type word struct {
	text   string
	quoted bool
}

func tokenize(line string) []word {
	var words []word
	for i := 0; i < len(line); {
		if unicode.IsSpace(rune(line[i])) {
			i++
			continue
		}
		if line[i] == '"' {
			j := i + 1
			var b strings.Builder
			for j < len(line) && line[j] != '"' {
				b.WriteByte(line[j])
				j++
			}
			words = append(words, word{text: b.String(), quoted: true})
			i = j + 1
			continue
		}
		j := i
		for j < len(line) && !unicode.IsSpace(rune(line[j])) {
			j++
		}
		words = append(words, word{text: line[i:j]})
		i = j
	}
	return words
}

func rdata(kind string, tokens []word) (string, error) {
	if len(tokens) == 0 {
		return "", fmt.Errorf("zone record %s has no value", kind)
	}
	if kind == "TXT" {
		var b strings.Builder
		for _, token := range tokens {
			b.WriteString(token.text)
		}
		return b.String(), nil
	}
	parts := make([]string, len(tokens))
	for i, token := range tokens {
		parts[i] = token.text
	}
	if kind == "MX" && len(parts) >= 2 {
		return parts[0] + " " + normalizeName(parts[1]), nil
	}
	return strings.Join(parts, " "), nil
}

func qualify(name, origin string) string {
	if name == "@" {
		return origin
	}
	if strings.HasSuffix(name, ".") {
		return normalizeName(name)
	}
	if origin == "" {
		return normalizeName(name)
	}
	return normalizeName(name + "." + origin)
}

func normalizeName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
}

func isTTL(text string) bool {
	_, err := strconv.Atoi(text)
	return err == nil
}

func flattenParentheses(text string) string {
	var b strings.Builder
	depth := 0
	for _, r := range text {
		switch r {
		case '(':
			depth++
			b.WriteByte(' ')
		case ')':
			if depth > 0 {
				depth--
			}
			b.WriteByte(' ')
		case '\n':
			if depth > 0 {
				b.WriteByte(' ')
			} else {
				b.WriteByte('\n')
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func stripComment(line string) string {
	var b strings.Builder
	quoted := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' {
			quoted = !quoted
		}
		if line[i] == ';' && !quoted {
			break
		}
		b.WriteByte(line[i])
	}
	return strings.TrimSpace(b.String())
}
