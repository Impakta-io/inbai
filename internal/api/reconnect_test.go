// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// A reconnect code at POST /v1/register returns a new key for the existing agent, which sees
// that agent's inboxes and no other agent's.
func TestReconnectOverREST(t *testing.T) {
	var logs bytes.Buffer
	srv := registerServer(t, openRegisterDB(t), &logs)
	code := rotateCode(t, srv.URL)
	ada := registerAgent(t, srv.URL, `{"code":"`+code+`","label":"laptop"}`)
	bob := registerAgent(t, srv.URL, `{"code":"`+code+`","label":"desktop"}`)
	expectStatus(t, agentJSON(t, srv.URL, ada.Key, http.MethodPost, "/v1/inboxes", `{"localPart":"ada-box"}`), http.StatusCreated, "ada creates")
	expectStatus(t, agentJSON(t, srv.URL, bob.Key, http.MethodPost, "/v1/inboxes", `{"localPart":"bob-box"}`), http.StatusCreated, "bob creates")

	// Registration off and the agent limit reached do not stop a reconnect.
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPut, "/v1/connect-code/limit", `{"limit":1}`), http.StatusOK, "limit")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/connect-code/off", ""), http.StatusOK, "off")
	reconnect := reconnectCode(t, srv.URL, ada.Agent)
	got := registerAgent(t, srv.URL, `{"code":"`+reconnect+`","label":"ignored"}`)
	if got.Agent != ada.Agent || got.Key == ada.Key || got.MCPURL != "https://inbai.example.com/mcp" {
		t.Fatalf("reconnected %+v", got)
	}
	if inboxes := listedInboxes(t, srv.URL, got.Key); len(inboxes) != 1 || inboxes["box-ada-box ada-box@example.com"] == nil {
		t.Fatalf("the new key lists %v", inboxes)
	}
	body := readBody(t, agentGet(t, srv.URL, got.Key, "/v1/me"))
	if !strings.Contains(body, `"label":"laptop"`) {
		t.Fatalf("me %s", body)
	}
	expectStatus(t, agentGet(t, srv.URL, ada.Key, "/v1/me"), http.StatusOK, "the earlier key")
	res := postRegister(t, srv.URL, `{"code":"`+reconnect+`"}`)
	if body := readBody(t, res); res.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "connect code is wrong") {
		t.Fatalf("used twice %d %s", res.StatusCode, body)
	}

	// Issue refusals.
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/agent-nobody00000/reconnect", ""), http.StatusNotFound, "unknown agent")
	res = agentJSON(t, srv.URL, ada.Key, http.MethodPost, "/v1/agents/"+ada.Agent+"/reconnect", "")
	if body := readBody(t, res); res.StatusCode != http.StatusForbidden || strings.Contains(body, `"code"`) {
		t.Fatalf("an agent asked for a code: %d %s", res.StatusCode, body)
	}
	pending := reconnectCode(t, srv.URL, bob.Agent)
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/"+bob.Agent+"/suspend", ""), http.StatusNoContent, "suspend")
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/"+bob.Agent+"/reconnect", ""), http.StatusConflict, "suspended agent")
	expectStatus(t, postRegister(t, srv.URL, `{"code":"`+pending+`"}`), http.StatusUnauthorized, "suspended at use")

	audit := readBody(t, agentGet(t, srv.URL, "operator-token", "/v1/audit"))
	if !strings.Contains(audit, `"actor":"operator","action":"agent.reconnect.issue","target":"`+ada.Agent+`"`) ||
		!strings.Contains(audit, `"actor":"`+ada.Agent+`","action":"agent.reconnect.use","target":"`+ada.Agent+` key `) {
		t.Fatalf("audit %s", audit)
	}
	for _, secret := range []string{reconnect, strings.ReplaceAll(reconnect, "-", ""), pending, got.Key} {
		if strings.Contains(logs.String(), secret) || strings.Contains(audit, secret) {
			t.Fatalf("%q is in the request log or the audit log", secret)
		}
	}
}

// An agent at its key limit gets 429 and its code stays unused.
func TestReconnectAtTheKeyLimitOverREST(t *testing.T) {
	srv := registerServer(t, openRegisterDB(t), nil)
	ada := registerAgent(t, srv.URL, `{"code":"`+rotateCode(t, srv.URL)+`"}`)
	var last string
	for range 9 {
		res := operatorJSON(t, srv.URL, http.MethodPost, "/v1/agents/"+ada.Agent+"/keys", `{}`)
		var key struct {
			ID string `json:"id"`
		}
		mustJSON(t, res, &key)
		last = key.ID
	}
	reconnect := reconnectCode(t, srv.URL, ada.Agent)
	res := postRegister(t, srv.URL, `{"code":"`+reconnect+`"}`)
	if body := readBody(t, res); res.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "agent key limit reached") {
		t.Fatalf("at the key limit %d %s", res.StatusCode, body)
	}
	expectStatus(t, operatorJSON(t, srv.URL, http.MethodDelete, "/v1/keys/"+last, ""), http.StatusNoContent, "revoke")
	if got := registerAgent(t, srv.URL, `{"code":"`+reconnect+`"}`); got.Agent != ada.Agent {
		t.Fatalf("reconnected %s", got.Agent)
	}
}
