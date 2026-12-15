// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"image/png"
	"io"
	"strings"
	"testing"
)

// serverInfoFor returns serverInfo from an initialize that asks for revision.
func serverInfoFor(t *testing.T, revision string) map[string]json.RawMessage {
	t.Helper()
	req := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + revision + `"}}`
	raw, ok := Dispatch(context.Background(), []byte(req), nil)
	var resp struct {
		Result struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			ServerInfo      map[string]json.RawMessage `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); !ok || err != nil || resp.Result.ProtocolVersion != revision {
		t.Fatalf("initialize %s %v", raw, err)
	}
	return resp.Result.ServerInfo
}

// A revision gets only the serverInfo fields it defines: title since 2025-06-18, icons since
// 2025-11-25. The name stays inbai in each, because clients use it as an identifier.
func TestServerInfoHasTheFieldsOfTheRevision(t *testing.T) {
	for revision, want := range map[string]struct{ title, icons bool }{
		"2025-03-26": {false, false},
		"2025-06-18": {true, false},
		"2025-11-25": {true, true},
	} {
		info := serverInfoFor(t, revision)
		if string(info["name"]) != `"inbai"` || len(info["version"]) == 0 {
			t.Errorf("%s: name %s version %s", revision, info["name"], info["version"])
		}
		if _, ok := info["title"]; ok != want.title || (ok && string(info["title"]) != `"inbAI"`) {
			t.Errorf("%s: title %s, want present %v", revision, info["title"], want.title)
		}
		if _, ok := info["icons"]; ok != want.icons {
			t.Errorf("%s: icons present %v, want %v", revision, ok, want.icons)
		}
		for field := range info {
			if field != "name" && field != "version" && field != "title" && field != "icons" {
				t.Errorf("%s: unexpected field %s", revision, field)
			}
		}
	}
}

// The icons are data URIs a client can show without a request: a PNG of the size it states,
// which every client that shows icons supports, and an SVG that carries nothing active.
func TestServerIconsAreSelfContainedImages(t *testing.T) {
	var icons []struct {
		Src      string   `json:"src"`
		MimeType string   `json:"mimeType"`
		Sizes    []string `json:"sizes"`
		Theme    string   `json:"theme"`
	}
	if err := json.Unmarshal(serverInfoFor(t, "2025-11-25")["icons"], &icons); err != nil || len(icons) != 2 {
		t.Fatalf("icons %v %v", icons, err)
	}
	decode := func(src, mime string) []byte {
		t.Helper()
		data, ok := strings.CutPrefix(src, "data:"+mime+";base64,")
		if !ok {
			t.Fatalf("src %.40s is not a %s data URI", src, mime)
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	pngIcon, svgIcon := icons[0], icons[1]
	if pngIcon.MimeType != "image/png" || len(pngIcon.Sizes) != 1 || pngIcon.Sizes[0] != "64x64" || pngIcon.Theme != "" {
		t.Fatalf("png icon %+v", pngIcon)
	}
	img, err := png.Decode(bytes.NewReader(decode(pngIcon.Src, "image/png")))
	if err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("png %v %v", img, err)
	}
	if svgIcon.MimeType != "image/svg+xml" || len(svgIcon.Sizes) != 1 || svgIcon.Sizes[0] != "any" || svgIcon.Theme != "" {
		t.Fatalf("svg icon %+v", svgIcon)
	}
	svg := decode(svgIcon.Src, "image/svg+xml")
	dec := xml.NewDecoder(bytes.NewReader(svg))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("svg is not well-formed: %v", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "svg", "rect", "path":
		default:
			t.Fatalf("svg has element %s", start.Name.Local)
		}
		for _, attr := range start.Attr {
			if name := strings.ToLower(attr.Name.Local); strings.HasPrefix(name, "on") || name == "href" || name == "style" {
				t.Fatalf("svg has attribute %s", attr.Name.Local)
			}
		}
	}
	// Each initialize carries both icons, so they stay small.
	if total := len(pngIcon.Src) + len(svgIcon.Src); total > 4096 {
		t.Fatalf("icons are %d bytes", total)
	}
}
