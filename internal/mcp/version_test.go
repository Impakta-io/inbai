// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/version"
)

func TestInitializeNegotiatesTheRevision(t *testing.T) {
	newest := ProtocolVersions[0]
	cases := map[string]struct{ params, want string }{
		"2025-11-25":         {`{"protocolVersion":"2025-11-25"}`, "2025-11-25"},
		"2025-06-18":         {`{"protocolVersion":"2025-06-18"}`, "2025-06-18"},
		"2025-03-26":         {`{"protocolVersion":"2025-03-26"}`, "2025-03-26"},
		"2026-07-28":         {`{"protocolVersion":"2026-07-28"}`, newest},
		"2024-11-05":         {`{"protocolVersion":"2024-11-05"}`, newest},
		"unknown":            {`{"protocolVersion":"1900-01-01"}`, newest},
		"missing version":    {`{"capabilities":{}}`, newest},
		"version not string": {`{"protocolVersion":20250618}`, newest},
		"missing params":     {``, newest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
			if tc.params != "" {
				req = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` + tc.params + `}`
			}
			raw, ok := Dispatch(context.Background(), []byte(req), nil)
			var resp struct {
				Result struct {
					ProtocolVersion string         `json:"protocolVersion"`
					Capabilities    map[string]any `json:"capabilities"`
					ServerInfo      struct {
						Name    string `json:"name"`
						Version string `json:"version"`
					} `json:"serverInfo"`
				} `json:"result"`
			}
			if err := json.Unmarshal(raw, &resp); !ok || err != nil {
				t.Fatalf("initialize %s %v", raw, err)
			}
			if resp.Result.ProtocolVersion != tc.want || resp.Result.Capabilities["tools"] == nil || resp.Result.ServerInfo.Name == "" || resp.Result.ServerInfo.Version == "" {
				t.Fatalf("initialize %s, want version %s", raw, tc.want)
			}
		})
	}
}

func TestHTTPRejectsAnUnsupportedProtocolVersionHeader(t *testing.T) {
	post := func(header, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		if header != "" {
			req.Header.Set("MCP-Protocol-Version", header)
		}
		rec := httptest.NewRecorder()
		ServeHTTP(rec, req, nil)
		return rec
	}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, version := range append([]string{""}, ProtocolVersions...) {
		if rec := post(version, list); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"list_messages"`) {
			t.Fatalf("header %q: %d %s", version, rec.Code, rec.Body.String())
		}
	}
	for _, version := range []string{"2026-07-28", "2024-11-05", "garbage"} {
		rec := post(version, list)
		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "jsonrpc") || !strings.Contains(rec.Body.String(), ProtocolVersions[0]) {
			t.Fatalf("header %q: %d %s", version, rec.Code, rec.Body.String())
		}
	}
	// initialize negotiates from its body, so a stray header does not block it.
	rec := post("2026-07-28", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28"}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"protocolVersion":"`+ProtocolVersions[0]+`"`) {
		t.Fatalf("initialize %d %s", rec.Code, rec.Body.String())
	}
	if rec := post("2025-11-25", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("notification %d %s", rec.Code, rec.Body.String())
	}
}

// Revision 2025-03-26 requires receiving batches. Later revisions removed them.
func TestBatchesOverHTTPAndStdio(t *testing.T) {
	batch := `[{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"nope"},[1]]`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(batch))
	rec := httptest.NewRecorder()
	ServeHTTP(rec, req, nil)
	var replies []struct {
		ID    json.RawMessage `json:"id"`
		Error *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &replies); rec.Code != http.StatusOK || err != nil || len(replies) != 3 ||
		string(replies[0].ID) != "1" || replies[0].Error != nil ||
		string(replies[1].ID) != "2" || replies[1].Error == nil || replies[1].Error.Code != -32601 ||
		string(replies[2].ID) != "null" || replies[2].Error == nil || replies[2].Error.Code != -32600 {
		t.Fatalf("http batch %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`[{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":9,"result":{}}]`))
	rec = httptest.NewRecorder()
	ServeHTTP(rec, req, nil)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("notifications and responses only %d %s", rec.Code, rec.Body.String())
	}

	in := strings.NewReader(batch + "\n[]\n{\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{}}\n")
	var out bytes.Buffer
	if err := Serve(context.Background(), in, &out, nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], `[{"id":1,`) || !strings.Contains(lines[1], `"code":-32600`) {
		t.Fatalf("stdio batch %s", out.String())
	}
}

func TestBatchSizeIsCapped(t *testing.T) {
	batch := func(n int) []byte {
		items := make([]string, n)
		for i := range items {
			items[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i+1)
		}
		return []byte("[" + strings.Join(items, ",") + "]")
	}
	atLimit, ok := Dispatch(context.Background(), batch(MaxBatch), nil)
	var replies []json.RawMessage
	if err := json.Unmarshal(atLimit, &replies); !ok || err != nil || len(replies) != MaxBatch {
		t.Fatalf("batch of %d: %d replies %v", MaxBatch, len(replies), err)
	}
	over, ok := Dispatch(context.Background(), batch(MaxBatch+1), nil)
	var single struct {
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(over, &single); !ok || err != nil || single.Error == nil || single.Error.Code != -32600 ||
		!strings.Contains(single.Error.Message, fmt.Sprint(MaxBatch)) {
		t.Fatalf("batch of %d: %s", MaxBatch+1, over)
	}
}

func TestInitializeReportsTheBuildVersion(t *testing.T) {
	orig := version.Version
	t.Cleanup(func() { version.Version = orig })
	version.Version = "9.8.7-test"

	req := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	raw, ok := Dispatch(context.Background(), []byte(req), nil)
	var resp struct {
		Result struct {
			ServerInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); !ok || err != nil {
		t.Fatalf("initialize %s %v", raw, err)
	}
	if resp.Result.ServerInfo.Version != "9.8.7-test" {
		t.Fatalf("serverInfo.version = %q, want the build version 9.8.7-test: %s", resp.Result.ServerInfo.Version, raw)
	}
}
