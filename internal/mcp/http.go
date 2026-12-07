// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
