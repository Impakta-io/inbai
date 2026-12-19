// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// DefaultAgentLimit is how many agents may register with the connect code unless the
// operator sets another limit. Zero is no limit.
const DefaultAgentLimit = store.DefaultAgentLimit

// MaxLabel is the longest label, in characters, an agent may give itself when it registers.
const MaxLabel = 60

// registeredKeyLabel is the label of the agent key a registration issues.
const registeredKeyLabel = "registration"

// reconnectKeyLabel is the label of the agent key a reconnect code issues.
const reconnectKeyLabel = "reconnect"

// refusedActor is the audit actor for a refused connect code. The caller is not known.
const refusedActor = "anonymous"

// nameAttempts is how many generated ids a registration tries before it gives up. A clash
// of two 60-bit ids is not expected, so more than one attempt means something is wrong.
const nameAttempts = 3

// ErrUnauthorized is returned when a presented connect code is wrong, or registration is off,
// and when a reconnect code is wrong, used, expired, or its agent is suspended. None of these
// is told apart.
var ErrUnauthorized = errors.New("the connect code is wrong or registration is off")

// ErrRegistrationUnavailable is returned when this server cannot register agents: it has no
// database, it uses a mail backend that does not create inboxes, or agent keys are off.
var ErrRegistrationUnavailable = errors.New("registration is not available on this server: it needs PostgreSQL and the Stalwart mail backend")

// errAgentLimit maps to ErrForbidden, which transports answer with 403.
type errAgentLimit struct{}

func (errAgentLimit) Error() string {
	return "agent limit reached: this server registers no more agents; ask the operator"
}

func (errAgentLimit) Is(target error) bool { return target == ErrForbidden }

// errAgentsNeedDatabase maps to ErrUnsupported, which transports answer with 501.
type errAgentsNeedDatabase struct{}

func (errAgentsNeedDatabase) Error() string {
	return "the agent list needs PostgreSQL: start inbaid with INBAI_DATABASE_URL"
}

func (errAgentsNeedDatabase) Is(target error) bool { return target == ErrUnsupported }

// SetRegistration turns registration with the connect code on for this process. It is off
// unless the process turns it on, and it also needs a database: see SetDB. inbaid turns it
// on with the Stalwart mail backend, which creates inboxes, and leaves it off with IMAP.
func (s *Service) SetRegistration(on bool) {
	s.registers = on
}

func (s *Service) registrationReady(keys AgentKeys) bool {
	return s.registers && s.db != nil && keys != nil && keys.KeysEnabled()
}

// codeKind is what a presented code turned out to be.
type codeKind int

const (
	// codeRefused is a code that matched nothing, or matched while registration is off.
	codeRefused codeKind = iota
	// codeConnect is the server's connect code. It registers a new agent.
	codeConnect
	// codeReconnect is a reconnect code. It adds a key or a connection to an existing agent.
	codeReconnect
)

// codeMatch is a checked code: its kind, and the hash of the code as it was presented.
type codeMatch struct {
	kind codeKind
	hash []byte
}

// checkCode is the one place a presented code is checked. It hashes the code, then reads the
// connect code and looks the hash up among the reconnect codes in one query whose shape does
// not depend on the code. It compares the connect code hash in constant time, and only then
// decides. A wrong code, the right connect code while registration is off, and a reconnect
// code that is used, expired, or whose agent is suspended take the same path: each is counted
// as refused and is ErrUnauthorized. A refusal writes an audit row at most once a minute. See
// store.ConnectFailure. A reconnect code works while registration is off: the operator issued
// it for one agent.
func (s *Service) checkCode(ctx context.Context, code string) (codeMatch, error) {
	hash := auth.HashConnectCode(code)
	found, err := s.db.LookupCode(ctx, hash, s.now().UTC())
	if err != nil {
		return codeMatch{}, err
	}
	same := auth.SameCodeHash(hash, found.Connect.Hash)
	switch {
	case same && found.Connect.Enabled:
		return codeMatch{kind: codeConnect, hash: hash}, nil
	case found.Reconnect:
		return codeMatch{kind: codeReconnect, hash: hash}, nil
	}
	s.countRefusal(ctx)
	return codeMatch{kind: codeRefused, hash: hash}, ErrUnauthorized
}

// countRefusal counts one refused code, and writes its audit row when it is the first this minute.
func (s *Service) countRefusal(ctx context.Context) {
	if _, err := s.db.ConnectFailure(context.WithoutCancel(ctx), s.now(), refusedActor, "connect-code.refused"); err != nil {
		s.logger().Warn("a refused connect code was not counted", "error", err.Error())
	}
}

// useReconnect uses a reconnect code that checkCode accepted, and returns its agent. A code
// that another use took first, that expired since the check, or whose agent was suspended
// since then is counted and is ErrUnauthorized, as checkCode refuses it. An agent at its key
// limit is errKeyLimit, and the code stays unused.
func (s *Service) useReconnect(ctx context.Context, use store.ReconnectUse) (string, error) {
	agent, err := s.db.UseReconnectCode(ctx, use)
	switch {
	case errors.Is(err, store.ErrReconnectRefused):
		s.countRefusal(ctx)
		return "", ErrUnauthorized
	case errors.Is(err, store.ErrKeyLimit):
		return "", errKeyLimit{}
	}
	return agent, err
}

// recordReconnect writes the agent.reconnect.use audit row. made says what the use made, such
// as "key" and its id. A failure to write is logged.
func (s *Service) recordReconnect(ctx context.Context, agent, made string) {
	if err := s.record(context.WithoutCancel(ctx), Caller{Agent: agent}, "agent.reconnect.use", agent+" "+made); err != nil {
		s.logger().Warn("an agent reconnected, but its audit row was not written", "agent", agent, "error", err.Error())
	}
}

// Registered is what a registration returns, once. Key is the agent key.
type Registered struct {
	Agent string
	KeyID string
	Key   string
}

// Register registers a new agent with the connect code. Anyone may call it: the code is the
// credential. The server generates the agent id; nothing the caller sends reaches it. label
// is display text for the operator: control characters are removed and it is at most
// MaxLabel characters. The agent gets inbox:create on *, the server's inbox limit, and one
// agent key, which is returned once. The audit row names the agent and its label, never
// the code or the key.
//
// A reconnect code in place of the connect code registers no agent. It issues an agent key,
// labelled reconnect, to the code's agent and returns that agent; a valid label is ignored. It works
// while registration is off and at the agent limit. An agent that holds MaxAgentKeys keys is
// ErrQuota, and the code stays unused. The audit row is agent.reconnect.use with the key id.
//
// A wrong code, or any code while registration is off, is ErrUnauthorized. A server that
// registered as many agents as its limit is ErrForbidden. A server that cannot register is
// ErrRegistrationUnavailable.
func (s *Service) Register(ctx context.Context, keys AgentKeys, code, label string) (Registered, error) {
	if !s.registrationReady(keys) {
		return Registered{}, ErrRegistrationUnavailable
	}
	label, err := registrationLabel(label)
	if err != nil {
		return Registered{}, err
	}
	match, err := s.checkCode(ctx, code)
	if err != nil {
		return Registered{}, err
	}
	switch match.kind {
	case codeConnect:
	case codeReconnect:
		return s.reconnectKey(ctx, match.hash)
	default:
		return Registered{}, ErrUnauthorized
	}
	agent, err := s.registerAgent(ctx, match.hash, label, nil)
	if err != nil {
		return Registered{}, err
	}
	record, key, err := keys.IssueKey(agent, registeredKeyLabel, MaxAgentKeys)
	if err != nil {
		if undoErr := s.db.ForgetRegistration(context.WithoutCancel(ctx), agent); undoErr != nil {
			s.logger().Warn("an agent registered, but its key was not issued and the registration was not removed",
				"agent", agent, "error", undoErr.Error())
		}
		return Registered{}, err
	}
	target := agent
	if label != "" {
		target += " " + strconv.Quote(label)
	}
	if err := s.record(context.WithoutCancel(ctx), Caller{Agent: agent}, "agent.register", target); err != nil {
		s.logger().Warn("an agent registered, but its audit row was not written", "agent", agent, "error", err.Error())
	}
	return Registered{Agent: agent, KeyID: record.ID, Key: key}, nil
}

// reconnectKey uses a reconnect code to issue an agent key to the code's agent.
func (s *Service) reconnectKey(ctx context.Context, hash []byte) (Registered, error) {
	now := s.now().UTC()
	record, key, keyHash, err := auth.NewAgentKey("", reconnectKeyLabel, now)
	if err != nil {
		return Registered{}, err
	}
	agent, err := s.useReconnect(ctx, store.ReconnectUse{Hash: hash, At: now, Key: &record, KeyHash: keyHash, KeyLimit: MaxAgentKeys})
	if err != nil {
		return Registered{}, err
	}
	s.recordReconnect(ctx, agent, "key "+record.ID)
	return Registered{Agent: agent, KeyID: record.ID, Key: key}, nil
}

// registerAgent stores a registration under a new generated id, with inbox:create on * and
// the server's inbox limit, and the sign-in's connection and code when sign is not nil, in one
// transaction. See store.RegisterAgent.
func (s *Service) registerAgent(ctx context.Context, hash []byte, label string, sign *store.SignIn) (string, error) {
	for range nameAttempts {
		agent, err := auth.NewAgentID()
		if err != nil {
			return "", err
		}
		err = s.db.RegisterAgent(ctx, store.Registration{
			Agent: agent, Label: label, InboxLimit: s.inboxLimit, CodeHash: hash,
			GrantInbox: provisionScope, GrantPermission: string(PermCreate), At: s.now().UTC(),
			SignIn: sign,
		})
		switch {
		case err == nil:
			return agent, nil
		case errors.Is(err, store.ErrNameTaken):
			continue
		case errors.Is(err, store.ErrAgentLimit):
			return "", errAgentLimit{}
		case errors.Is(err, store.ErrCodeChanged):
			return "", ErrUnauthorized
		default:
			return "", err
		}
	}
	return "", fmt.Errorf("no free agent id after %d tries", nameAttempts)
}

// SignInRequest is an authorization request a person approves with a code on the sign-in
// page. The transport has checked the client and the redirect URI. ClientHost is the host the
// page named for the client.
type SignInRequest struct {
	ClientID    string
	ClientHost  string
	RedirectURI string
	Challenge   string
	Resource    string
}

// SignedIn is what a sign-in returns, once. Code is the authorization code; only its hash is
// stored.
type SignedIn struct {
	Agent      string
	Connection string
	Code       string
}

// SignIn approves an authorization request with a code. Anyone may call it: the code is the
// credential. A connect code registers a new agent, exactly as Register does, labelled with
// the client's host, and in the same transaction creates a connection for it and an
// authorization code bound to the request that lives auth.AuthorizationCodeTTL. No agent key
// is issued. The audit log records agent.register and connection.create, never a code.
//
// A reconnect code in place of the connect code registers no agent. It creates the connection
// and the authorization code for the code's agent, in the transaction that uses the code. It
// works while registration is off and at the agent limit. The audit log records
// agent.reconnect.use and connection.create.
//
// A wrong code, and any code while registration is off, is ErrUnauthorized and is counted as
// Register counts it. A server at its agent limit is ErrForbidden. A server that cannot
// register is ErrRegistrationUnavailable.
func (s *Service) SignIn(ctx context.Context, code string, req SignInRequest) (SignedIn, error) {
	if !s.registers || s.db == nil {
		return SignedIn{}, ErrRegistrationUnavailable
	}
	match, err := s.checkCode(ctx, code)
	if err != nil {
		return SignedIn{}, err
	}
	if match.kind != codeConnect && match.kind != codeReconnect {
		return SignedIn{}, ErrUnauthorized
	}
	connection, err := auth.NewConnectionID()
	if err != nil {
		return SignedIn{}, err
	}
	authCode, hash, err := auth.NewAuthorizationCode()
	if err != nil {
		return SignedIn{}, err
	}
	now := s.now().UTC()
	sign := &store.SignIn{
		Connection: store.Connection{ID: connection, ClientID: req.ClientID, ClientHost: req.ClientHost, Created: now},
		Code: store.AuthCode{
			Hash: hash, ClientID: req.ClientID, RedirectURI: req.RedirectURI, Challenge: req.Challenge,
			Resource: req.Resource, Expires: now.Add(auth.AuthorizationCodeTTL),
		},
	}
	audit := context.WithoutCancel(ctx)
	var agent string
	if match.kind == codeReconnect {
		if agent, err = s.useReconnect(ctx, store.ReconnectUse{Hash: match.hash, At: now, SignIn: sign}); err != nil {
			return SignedIn{}, err
		}
		s.recordReconnect(ctx, agent, "connection "+connection)
	} else {
		label, err := registrationLabel(truncateRunes(req.ClientHost, MaxLabel))
		if err != nil {
			return SignedIn{}, err
		}
		if agent, err = s.registerAgent(ctx, match.hash, label, sign); err != nil {
			return SignedIn{}, err
		}
		if err := s.record(audit, Caller{Agent: agent}, "agent.register", agent+" "+strconv.Quote(label)); err != nil {
			s.logger().Warn("an agent signed in, but its audit row was not written", "agent", agent, "error", err.Error())
		}
	}
	caller := Caller{Agent: agent}
	if err := s.record(audit, caller, "connection.create", connection+" "+strconv.Quote(req.ClientHost)); err != nil {
		s.logger().Warn("a connection was created, but its audit row was not written", "connection", connection, "error", err.Error())
	}
	return SignedIn{Agent: agent, Connection: connection, Code: authCode}, nil
}

func truncateRunes(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n])
}

// registrationLabel is the label as it is stored: control and other non-printing characters
// removed, white space as one space each, and trimmed. Longer than MaxLabel is ErrInvalid.
func registrationLabel(raw string) (string, error) {
	label := strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError:
			return -1
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, raw)
	label = strings.TrimSpace(label)
	if utf8.RuneCountInString(label) > MaxLabel {
		return "", fmt.Errorf("%w: label is at most %d characters", ErrInvalid, MaxLabel)
	}
	return label, nil
}

// reservedAgentName refuses a name an operator may not give an agent: the audit log's names
// for the operator and for a caller whose connect code was refused, and the prefix of the
// ids registration generates.
func reservedAgentName(agent string) error {
	if agent == operatorActor {
		return fmt.Errorf("%w: %s is reserved for the operator", ErrInvalid, operatorActor)
	}
	if agent == refusedActor {
		return fmt.Errorf("%w: %s is reserved for the audit rows of refused connect codes", ErrInvalid, refusedActor)
	}
	if strings.HasPrefix(strings.ToLower(agent), auth.AgentIDPrefix) {
		return fmt.Errorf("%w: names that start with %s are reserved for agents that register", ErrInvalid, auth.AgentIDPrefix)
	}
	return nil
}

// registeredAgent returns the agent's registration. ok is false when the agent did not register
// or there is no database.
func (s *Service) registeredAgent(ctx context.Context, agent string) (store.RegisteredAgent, bool, error) {
	if s.db == nil || agent == "" {
		return store.RegisteredAgent{}, false, nil
	}
	return s.db.RegisteredAgent(ctx, agent)
}

// ConnectCode is the state of registration as the operator sees it. Code is set only in the
// answer to a rotation, once. Agents is how many agents registered. Refused counts the codes
// refused so far.
type ConnectCode struct {
	Code       string    `json:"code,omitempty"`
	CodeSet    bool      `json:"codeSet"`
	Enabled    bool      `json:"enabled"`
	RotatedAt  time.Time `json:"rotatedAt,omitzero"`
	AgentLimit int       `json:"agentLimit"`
	Agents     int       `json:"agents"`
	Refused    int64     `json:"refusedCodes"`
}

func (s *Service) permitConnectCode(caller Caller, keys AgentKeys) error {
	if !caller.Operator {
		return ErrForbidden
	}
	if !s.registrationReady(keys) {
		return ErrRegistrationUnavailable
	}
	return nil
}

func (s *Service) connectCode(ctx context.Context) (ConnectCode, error) {
	state, err := s.db.ConnectState(ctx)
	if err != nil {
		return ConnectCode{}, err
	}
	return ConnectCode{
		CodeSet: len(state.Hash) > 0, Enabled: state.Enabled, RotatedAt: state.RotatedAt,
		AgentLimit: state.AgentLimit, Agents: state.Agents, Refused: state.Failures,
	}, nil
}

// ConnectCodeState returns the state of registration. Only an operator may read it. The code
// itself is never stored, so it is not returned.
func (s *Service) ConnectCodeState(ctx context.Context, caller Caller, keys AgentKeys) (ConnectCode, error) {
	if err := s.permitConnectCode(caller, keys); err != nil {
		return ConnectCode{}, err
	}
	return s.connectCode(ctx)
}

// RotateConnectCode makes a new connect code and returns it, once, with the new state. Only
// an operator may do that. The earlier code stops working at once. Agents that registered
// with it keep working. Registration stays on or off as it was.
func (s *Service) RotateConnectCode(ctx context.Context, caller Caller, keys AgentKeys) (ConnectCode, error) {
	if err := s.permitConnectCode(caller, keys); err != nil {
		return ConnectCode{}, err
	}
	code, hash, err := auth.NewConnectCode()
	if err != nil {
		return ConnectCode{}, err
	}
	if err := s.db.RotateConnectCode(ctx, hash, s.now().UTC()); err != nil {
		return ConnectCode{}, err
	}
	state, err := s.connectCode(ctx)
	state.Code = code
	if err != nil {
		return state, err
	}
	return state, s.record(ctx, caller, "connect-code.rotate", "connect code")
}

// SetConnectCodeEnabled turns registration on or off. Only an operator may do that. While it
// is off every code is refused, the right one included, and agents that registered keep working.
func (s *Service) SetConnectCodeEnabled(ctx context.Context, caller Caller, keys AgentKeys, on bool) (ConnectCode, error) {
	if err := s.permitConnectCode(caller, keys); err != nil {
		return ConnectCode{}, err
	}
	if err := s.db.SetConnectEnabled(ctx, on); err != nil {
		return ConnectCode{}, err
	}
	action := "connect-code.off"
	if on {
		action = "connect-code.on"
	}
	if err := s.record(ctx, caller, action, "connect code"); err != nil {
		return ConnectCode{}, err
	}
	return s.connectCode(ctx)
}

// SetAgentLimit sets how many agents may register. Zero is no limit. Only an operator may do
// that. A limit below the number already registered stops new registrations and removes none.
func (s *Service) SetAgentLimit(ctx context.Context, caller Caller, keys AgentKeys, limit int) (ConnectCode, error) {
	if err := s.permitConnectCode(caller, keys); err != nil {
		return ConnectCode{}, err
	}
	if limit < 0 {
		return ConnectCode{}, fmt.Errorf("%w: the agent limit is zero or greater; zero is no limit", ErrInvalid)
	}
	if err := s.db.SetAgentLimit(ctx, limit); err != nil {
		return ConnectCode{}, err
	}
	if err := s.record(ctx, caller, "connect-code.limit", strconv.Itoa(limit)); err != nil {
		return ConnectCode{}, err
	}
	return s.connectCode(ctx)
}

// ReconnectCode is a reconnect code as it is issued: the code, shown once, its agent, and
// when it stops working.
type ReconnectCode struct {
	Agent   string    `json:"agent"`
	Code    string    `json:"code"`
	Expires time.Time `json:"expiresAt"`
}

// IssueReconnectCode makes a reconnect code for an existing agent and returns it, once. Only
// an operator may do that. Presented in place of the connect code, at Register or SignIn, the
// code adds an agent key or a connection to that agent and creates no agent. It works once,
// for auth.ReconnectCodeTTL. A new code for the agent replaces an unused earlier one. The
// server keeps only its hash. The code and the agent.reconnect.issue audit row, which names
// the agent and never the code, are stored together.
//
// An agent that no client credential, agent key, registration, or connection names is
// ErrNotFound, and a suspended agent is ErrConflict. It needs what registration needs, and
// is ErrRegistrationUnavailable without it, but it works while registration is off.
func (s *Service) IssueReconnectCode(ctx context.Context, caller Caller, keys AgentKeys, agent string) (ReconnectCode, error) {
	if err := s.permitConnectCode(caller, keys); err != nil {
		return ReconnectCode{}, err
	}
	if agent == "" {
		return ReconnectCode{}, fmt.Errorf("%w: agent name is empty", ErrInvalid)
	}
	code, hash, err := auth.NewConnectCode()
	if err != nil {
		return ReconnectCode{}, err
	}
	expires := s.now().UTC().Add(auth.ReconnectCodeTTL)
	err = s.db.IssueReconnectCode(ctx, agent, hash, expires, operatorActor, "agent.reconnect.issue")
	switch {
	case errors.Is(err, store.ErrUnknownAgent):
		return ReconnectCode{}, fmt.Errorf("%w: no client credential, agent key, registration, or connection names agent %s", ErrNotFound, agent)
	case errors.Is(err, store.ErrAgentSuspended):
		return ReconnectCode{}, fmt.Errorf("%w: agent %s is suspended; resume it first", ErrConflict, agent)
	case err != nil:
		return ReconnectCode{}, err
	}
	return ReconnectCode{Agent: agent, Code: code, Expires: expires}, nil
}

// AgentInfo is one agent as the operator lists it. Label and CreatedAt are set only for an
// agent that registered with the connect code.
type AgentInfo struct {
	Agent        string    `json:"agent"`
	Label        string    `json:"label,omitempty"`
	Registered   bool      `json:"registered"`
	CreatedAt    time.Time `json:"createdAt,omitzero"`
	Suspended    bool      `json:"suspended"`
	InboxesOwned int       `json:"inboxesOwned"`
}

// ListAgents returns the agents a client credential, an agent key, or a registration names,
// ordered by id. Only an operator may list them. It needs a database.
func (s *Service) ListAgents(ctx context.Context, caller Caller, page mailbackend.Page) ([]AgentInfo, string, error) {
	if !caller.Operator {
		return nil, "", ErrForbidden
	}
	size, err := page.Bound()
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if s.db == nil {
		return nil, "", errAgentsNeedDatabase{}
	}
	rows, err := s.db.Agents(ctx, string(PermOwner), page.After, size+1)
	if err != nil {
		return nil, "", err
	}
	var next string
	if len(rows) > size {
		rows = rows[:size]
		next = rows[len(rows)-1].Agent
	}
	out := make([]AgentInfo, len(rows))
	for i, row := range rows {
		out[i] = AgentInfo{
			Agent: row.Agent, Label: row.Label, Registered: row.Registered, CreatedAt: row.Created,
			Suspended: row.Suspended, InboxesOwned: row.InboxesOwned,
		}
	}
	return out, next, nil
}
