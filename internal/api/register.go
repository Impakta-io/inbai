// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"

	"github.com/keystonelabs-hub/inbai/internal/service"
)

// registerBodyLimit bounds the POST /v1/register body, a code and a label. The route is
// read before any caller is known.
const registerBodyLimit = 4 << 10

// register is POST /v1/register. The body is {"code", "label"}. Any other field is refused,
// as on every /v1 route, so nothing a caller sends can name the agent. A refused code counts
// as a failure of the client address, and an address with too many failures is refused
// before the body is read.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	client := clientAddress(r)
	if s.failures.blocked(client) {
		writeTooManyFailures(w)
		return
	}
	var body struct {
		Code  string `json:"code"`
		Label string `json:"label"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, registerBodyLimit)
	if err := readJSON(r, &body); err != nil {
		var tooLarge *http.MaxBytesError
		var unknown *unknownFieldError
		switch {
		case errors.As(err, &tooLarge):
			writeProblem(w, http.StatusRequestEntityTooLarge, "Request too large", "the body is larger than 4 KiB")
		case errors.As(err, &unknown):
			writeBodyError(w, err)
		default:
			writeProblem(w, http.StatusBadRequest, "Bad request", `request body is not JSON with "code" and "label"`)
		}
		return
	}
	got, err := s.Service.Register(r.Context(), s.keys(), body.Code, body.Label)
	if errors.Is(err, service.ErrUnauthorized) {
		s.failures.fail(client)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]string{
		"agent":  got.Agent,
		"key":    got.Key,
		"mcpUrl": s.issuer() + "/mcp",
	})
}

// reconnectAgent is POST /v1/agents/{name}/reconnect. The code is in this answer only.
func (s *Server) reconnectAgent(w http.ResponseWriter, r *http.Request) {
	got, err := s.Service.IssueReconnectCode(r.Context(), s.requestCaller(r), s.keys(), r.PathValue("name"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, got)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	page, err := pageFrom(r)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	agents, next, err := s.Service.ListAgents(r.Context(), s.requestCaller(r), page)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if agents == nil {
		agents = []service.AgentInfo{}
	}
	body := map[string]any{"agents": agents}
	if token := encodeCursor(next); token != "" {
		body["next"] = token
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) connectCode(w http.ResponseWriter, r *http.Request) {
	state, err := s.Service.ConnectCodeState(r.Context(), s.requestCaller(r), s.keys())
	writeConnectCode(w, state, err)
}

func (s *Server) rotateConnectCode(w http.ResponseWriter, r *http.Request) {
	state, err := s.Service.RotateConnectCode(r.Context(), s.requestCaller(r), s.keys())
	if err != nil && state.Code != "" {
		// The new code is stored. Only its audit row failed, so the code is still shown once.
		logError(w, err)
		err = nil
	}
	w.Header().Set("Cache-Control", "no-store")
	writeConnectCode(w, state, err)
}

func (s *Server) connectCodeOn(w http.ResponseWriter, r *http.Request) {
	state, err := s.Service.SetConnectCodeEnabled(r.Context(), s.requestCaller(r), s.keys(), true)
	writeConnectCode(w, state, err)
}

func (s *Server) connectCodeOff(w http.ResponseWriter, r *http.Request) {
	state, err := s.Service.SetConnectCodeEnabled(r.Context(), s.requestCaller(r), s.keys(), false)
	writeConnectCode(w, state, err)
}

func (s *Server) setAgentLimit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Limit *int `json:"limit"`
	}
	if err := readJSON(r, &body); err != nil {
		writeBodyError(w, err)
		return
	}
	if body.Limit == nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "limit is required")
		return
	}
	state, err := s.Service.SetAgentLimit(r.Context(), s.requestCaller(r), s.keys(), *body.Limit)
	writeConnectCode(w, state, err)
}

func writeConnectCode(w http.ResponseWriter, state service.ConnectCode, err error) {
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, state)
}
