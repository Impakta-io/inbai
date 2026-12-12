// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ServeHTTP handles one Streamable HTTP request.
// There is no protocol session. A POST carries one JSON-RPC message, or a batch,
// and the response is JSON.
//
// A request other than initialize that names a revision this server does not speak
// in MCP-Protocol-Version is 400, as revisions 2025-06-18 and 2025-11-25 require.
// The body is plain text, not a JSON-RPC error, so a client that also speaks
// 2026-07-28 falls back to initialize. A request without the header is served:
// those revisions say to assume 2025-03-26, which this server speaks.
func ServeHTTP(w http.ResponseWriter, r *http.Request, box Box) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	_ = r.Body.Close()
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if version := r.Header.Get("MCP-Protocol-Version"); version != "" && !SupportsProtocolVersion(version) && !isInitialize(raw) {
		http.Error(w, "unsupported MCP-Protocol-Version "+version+"; supported: "+strings.Join(ProtocolVersions, ", "), http.StatusBadRequest)
		return
	}
	resp, ok := Dispatch(r.Context(), raw, box)
	if !ok {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(resp)
}

// AllowOrigin reports whether a Streamable HTTP request may be served, given its Origin
// header. Every revision this server speaks requires the check, against DNS rebinding.
// A request without Origin is allowed: the CLI, server-side agents, and hosted MCP clients
// send none. One Origin is allowed when it is the origin of publicURL, or when its host is
// localhost, 127.0.0.1, or [::1] on any port. Anything else, including "null", is refused.
// The Host header is not consulted: in a rebinding attack it carries the attacker's name too.
func AllowOrigin(r *http.Request, publicURL string) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 {
		return false
	}
	u, err := url.Parse(values[0])
	if err != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	got, ok := originOf(u)
	if !ok {
		return false
	}
	switch got.host {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	public, err := url.Parse(publicURL)
	if err != nil {
		return false
	}
	want, ok := originOf(public)
	return ok && got == want
}

type origin struct{ scheme, host, port string }

// originOf is the scheme, host, and port of an http or https URL, with the scheme and host
// in lower case and the default port filled in.
func originOf(u *url.URL) (origin, bool) {
	o := origin{scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Hostname()), port: u.Port()}
	if u.Opaque != "" || u.User != nil || o.host == "" {
		return origin{}, false
	}
	switch o.scheme {
	case "http":
		if o.port == "" {
			o.port = "80"
		}
	case "https":
		if o.port == "" {
			o.port = "443"
		}
	default:
		return origin{}, false
	}
	return o, true
}

func isInitialize(raw []byte) bool {
	var req struct {
		Method string `json:"method"`
	}
	return json.Unmarshal(raw, &req) == nil && req.Method == "initialize"
}

// Serve reads newline-delimited JSON-RPC from in and writes responses to out.
func Serve(ctx context.Context, in io.Reader, out io.Writer, box Box) error {
	dec := json.NewDecoder(in)
	enc := json.NewEncoder(out)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		resp, ok := Dispatch(ctx, raw, box)
		if !ok {
			continue
		}
		if err := enc.Encode(json.RawMessage(resp)); err != nil {
			return err
		}
	}
}
