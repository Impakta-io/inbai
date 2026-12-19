// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
)

func (e registerEnv) reconnect(t *testing.T, agent string) string {
	t.Helper()
	got, err := e.svc.IssueReconnectCode(context.Background(), operator, e.dir, agent)
	if err != nil {
		t.Fatalf("reconnect %s: %v", agent, err)
	}
	if got.Agent != agent || len(got.Code) != 19 || !got.Expires.Equal(e.clock.Add(auth.ReconnectCodeTTL)) {
		t.Fatalf("issued %+v", got)
	}
	return got.Code
}

// inboxIDs lists the inboxes caller holds a grant on.
func (e registerEnv) inboxIDs(t *testing.T, caller Caller) []string {
	t.Helper()
	inboxes, _, err := e.svc.ListInboxes(context.Background(), caller, "", mailbackend.Page{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, inbox := range inboxes {
		out = append(out, inbox.ID)
	}
	return out
}

func TestReconnectCodeGivesTheSameAgentANewKey(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	ada := env.register(t, code, "laptop")
	bob := env.register(t, code, "desktop")
	adaBox, err := env.svc.CreateInbox(ctx, Caller{Agent: ada.Agent}, mailbackend.InboxSpec{Local: "ada-box"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateInbox(ctx, Caller{Agent: bob.Agent}, mailbackend.InboxSpec{Local: "bob-box"}, ""); err != nil {
		t.Fatal(err)
	}

	reconnect := env.reconnect(t, ada.Agent)
	// The code reads as a connect code does, and the label is ignored.
	got := env.register(t, strings.ToLower(strings.ReplaceAll(reconnect, "-", " ")), "renamed")
	if got.Agent != ada.Agent || got.Key == ada.Key || got.KeyID == ada.KeyID {
		t.Fatalf("reconnected %+v, first %+v", got, ada)
	}
	agent, keyID, err := env.dir.VerifyKey(got.Key)
	if err != nil || agent != ada.Agent || keyID != got.KeyID {
		t.Fatalf("new key names %q %q %v", agent, keyID, err)
	}
	if _, _, err := env.dir.VerifyKey(ada.Key); err != nil {
		t.Fatalf("the earlier key stopped: %v", err)
	}
	keys, err := env.dir.Keys(ada.Agent)
	labels := map[string]string{}
	for _, key := range keys {
		labels[key.ID] = key.Label
	}
	if err != nil || len(keys) != 2 || labels[got.KeyID] != "reconnect" || labels[ada.KeyID] != "registration" {
		t.Fatalf("keys %+v %v", keys, err)
	}
	caller := Caller{Agent: agent, Key: keyID}
	if me, err := env.svc.WhoAmI(ctx, caller); err != nil || me.Label != "laptop" || me.InboxesOwned != 1 {
		t.Fatalf("me %+v %v", me, err)
	}
	if ids := env.inboxIDs(t, caller); len(ids) != 1 || ids[0] != adaBox.ID {
		t.Fatalf("the reconnected key lists %v, want only %s", ids, adaBox.ID)
	}
	// No agent was registered.
	if state := env.state(t); state.Agents != 2 || state.Refused != 0 {
		t.Fatalf("state %+v", state)
	}

	issued := env.audits(t, "agent.reconnect.issue")
	used := env.audits(t, "agent.reconnect.use")
	if len(issued) != 1 || issued[0].Actor != "operator" || issued[0].Target != ada.Agent {
		t.Fatalf("issue audit %+v", issued)
	}
	if len(used) != 1 || used[0].Actor != ada.Agent || used[0].Target != ada.Agent+" key "+got.KeyID {
		t.Fatalf("use audit %+v", used)
	}
	rows, _, err := env.svc.Audit(ctx, operator, 0, mailbackend.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if strings.Contains(row.Target, reconnect) || strings.Contains(row.Target, strings.ReplaceAll(reconnect, "-", "")) || strings.Contains(row.Target, got.Key) {
			t.Fatalf("audit holds a secret: %+v", row)
		}
	}
	if text := env.warnings.String(); strings.Contains(text, strings.ReplaceAll(reconnect, "-", "")) || strings.Contains(text, reconnect) {
		t.Fatalf("a warning holds the code: %s", text)
	}
}

func TestReconnectCodeWorksOnce(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	reconnect := env.reconnect(t, ada.Agent)
	env.register(t, reconnect, "")
	if _, err := env.svc.Register(ctx, env.dir, reconnect, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second use: %v", err)
	}
	if _, err := env.svc.SignIn(ctx, reconnect, signInRequest); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second use at sign-in: %v", err)
	}
	// A used code is refused and counted like a wrong one.
	if state := env.state(t); state.Refused != 2 || state.Agents != 1 {
		t.Fatalf("state %+v", state)
	}
	if rows := env.audits(t, "connect-code.refused"); len(rows) != 1 {
		t.Fatalf("refusal audit %+v", rows)
	}
}

func TestReconnectCodeExpiresAfterFifteenMinutes(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	reconnect := env.reconnect(t, ada.Agent)
	*env.clock = env.clock.Add(auth.ReconnectCodeTTL)
	if _, err := env.svc.Register(ctx, env.dir, reconnect, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired code: %v", err)
	}
	if state := env.state(t); state.Refused != 1 {
		t.Fatalf("an expired code is not counted: %+v", state)
	}
	// One minute short of its end, a new code still works.
	reconnect = env.reconnect(t, ada.Agent)
	*env.clock = env.clock.Add(auth.ReconnectCodeTTL - time.Minute)
	if got := env.register(t, reconnect, ""); got.Agent != ada.Agent {
		t.Fatalf("reconnected %s", got.Agent)
	}
}

func TestReconnectCodeBindsToItsOwnAgent(t *testing.T) {
	env := openRegisterEnv(t)
	code := env.rotate(t)
	ada := env.register(t, code, "")
	bob := env.register(t, code, "")
	forAda := env.reconnect(t, ada.Agent)
	forBob := env.reconnect(t, bob.Agent)
	if got := env.register(t, forBob, ""); got.Agent != bob.Agent {
		t.Fatalf("bob's code made a key for %s", got.Agent)
	}
	if got := env.register(t, forAda, ""); got.Agent != ada.Agent {
		t.Fatalf("ada's code made a key for %s", got.Agent)
	}
}

func TestANewReconnectCodeReplacesTheUnusedOne(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	first := env.reconnect(t, ada.Agent)
	second := env.reconnect(t, ada.Agent)
	if first == second {
		t.Fatal("two codes are the same")
	}
	if _, err := env.svc.Register(ctx, env.dir, first, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("replaced code: %v", err)
	}
	env.register(t, second, "")
	if rows := env.audits(t, "agent.reconnect.issue"); len(rows) != 2 {
		t.Fatalf("issue audit %+v", rows)
	}
}

func TestReconnectIgnoresTheAgentLimitAndRegistrationOff(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	ada := env.register(t, code, "")
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Register(ctx, env.dir, code, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("connect code at the limit: %v", err)
	}
	if got := env.register(t, env.reconnect(t, ada.Agent), ""); got.Agent != ada.Agent {
		t.Fatalf("at the limit: %s", got.Agent)
	}
	if _, err := env.svc.SetConnectCodeEnabled(ctx, operator, env.dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Register(ctx, env.dir, code, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("connect code while off: %v", err)
	}
	if got := env.register(t, env.reconnect(t, ada.Agent), ""); got.Agent != ada.Agent {
		t.Fatalf("while off: %s", got.Agent)
	}
	got, err := env.svc.SignIn(ctx, env.reconnect(t, ada.Agent), signInRequest)
	if err != nil || got.Agent != ada.Agent {
		t.Fatalf("sign-in while off and at the limit: %+v %v", got, err)
	}
	if state := env.state(t); state.Agents != 1 {
		t.Fatalf("agents %d", state.Agents)
	}
	// It still needs what registration needs.
	env.svc.SetRegistration(false)
	if _, err := env.svc.IssueReconnectCode(ctx, operator, env.dir, ada.Agent); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("issue without registration: %v", err)
	}
}

func TestReconnectRefusesASuspendedAgent(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	reconnect := env.reconnect(t, ada.Agent)
	if err := env.svc.SuspendAgent(operator, env.dir, ada.Agent); err != nil {
		t.Fatal(err)
	}
	// Issued before the suspension, used after it: refused, and no credential is made.
	if _, err := env.svc.Register(ctx, env.dir, reconnect, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("use while suspended: %v", err)
	}
	if _, err := env.svc.SignIn(ctx, reconnect, signInRequest); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("sign-in while suspended: %v", err)
	}
	if keys, err := env.dir.Keys(ada.Agent); err != nil || len(keys) != 1 {
		t.Fatalf("keys %+v %v", keys, err)
	}
	if conns, err := env.db.Connections(ctx, ada.Agent, "", 10); err != nil || len(conns) != 0 {
		t.Fatalf("connections %+v %v", conns, err)
	}
	_, err := env.svc.IssueReconnectCode(ctx, operator, env.dir, ada.Agent)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "suspended") {
		t.Fatalf("issue while suspended: %v", err)
	}
	if rows := env.audits(t, "agent.reconnect.issue"); len(rows) != 1 {
		t.Fatalf("a refused issue was audited: %+v", rows)
	}
}

func TestReconnectIssueRefusals(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	for _, name := range []string{"agent-nobodyhere1", "operator", "anonymous"} {
		if _, err := env.svc.IssueReconnectCode(ctx, operator, env.dir, name); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%q: %v", name, err)
		}
	}
	if _, err := env.svc.IssueReconnectCode(ctx, operator, env.dir, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name: %v", err)
	}
	if _, err := env.svc.IssueReconnectCode(ctx, Caller{Agent: ada.Agent, Key: ada.KeyID}, env.dir, ada.Agent); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an agent issued a code: %v", err)
	}
	// An agent that an operator made with a key, not a registration, can reconnect too.
	if _, _, err := env.svc.IssueAgentKey(operator, env.dir, "reconnect-ada", ""); err != nil {
		t.Fatal(err)
	}
	if got := env.register(t, env.reconnect(t, "reconnect-ada"), ""); got.Agent != "reconnect-ada" {
		t.Fatalf("reconnected %s", got.Agent)
	}
}

// An agent at its key limit gets no key, and the code stays unused until it expires.
func TestReconnectAtTheKeyLimitKeepsTheCode(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	var last string
	for range MaxAgentKeys - 1 {
		record, _, err := env.svc.IssueAgentKey(operator, env.dir, ada.Agent, "")
		if err != nil {
			t.Fatal(err)
		}
		last = record.ID
	}
	reconnect := env.reconnect(t, ada.Agent)
	if _, err := env.svc.Register(ctx, env.dir, reconnect, ""); !errors.Is(err, ErrQuota) {
		t.Fatalf("at the key limit: %v", err)
	}
	if rows := env.audits(t, "agent.reconnect.use"); len(rows) != 0 {
		t.Fatalf("a failed use was audited: %+v", rows)
	}
	if _, err := env.svc.RevokeAgentKey(operator, env.dir, last); err != nil {
		t.Fatal(err)
	}
	if got := env.register(t, reconnect, ""); got.Agent != ada.Agent {
		t.Fatalf("after a revocation: %s", got.Agent)
	}
	if state := env.state(t); state.Refused != 0 {
		t.Fatalf("the key limit counted a refusal: %+v", state)
	}
}

// Uses that race, at both places a code is presented, make exactly one credential.
func TestConcurrentReconnectsMakeOneCredential(t *testing.T) {
	env, pool := openSignInEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "")
	reconnect := env.reconnect(t, ada.Agent)
	const n = 12
	start := make(chan struct{})
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var err error
			if i%2 == 0 {
				_, err = env.svc.Register(ctx, env.dir, reconnect, "")
			} else {
				_, err = env.svc.SignIn(ctx, reconnect, signInRequest)
			}
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	ok, refused := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrUnauthorized):
			refused++
		default:
			t.Fatalf("use: %v", err)
		}
	}
	if ok != 1 || refused != n-1 {
		t.Fatalf("%d uses succeeded and %d were refused", ok, refused)
	}
	var keys, conns int
	err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_key WHERE agent = $1), (SELECT count(*) FROM oauth_connection WHERE agent = $1)`, ada.Agent).
		Scan(&keys, &conns)
	if err != nil {
		t.Fatal(err)
	}
	// The registration key, and one key or one connection from the reconnect.
	if keys+conns != 2 {
		t.Fatalf("%d keys and %d connections", keys, conns)
	}
	if rows := env.audits(t, "agent.reconnect.use"); len(rows) != 1 {
		t.Fatalf("use audit %+v", rows)
	}
}

func TestReconnectAtSignInMakesAConnectionForTheAgent(t *testing.T) {
	env, _ := openSignInEnv(t)
	ctx := context.Background()
	ada := env.register(t, env.rotate(t), "laptop")
	got, err := env.svc.SignIn(ctx, env.reconnect(t, ada.Agent), signInRequest)
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != ada.Agent || !strings.HasPrefix(got.Connection, auth.ConnectionIDPrefix) || got.Code == "" {
		t.Fatalf("signed in %+v", got)
	}
	conn, ok, err := env.db.ConnectionByID(ctx, got.Connection)
	if err != nil || !ok || conn.Agent != ada.Agent || conn.ClientHost != "claude.ai" {
		t.Fatalf("connection %+v %v %v", conn, ok, err)
	}
	// The registration and its label stay as they were, and no key was issued.
	if me, err := env.svc.WhoAmI(ctx, Caller{Agent: ada.Agent}); err != nil || me.Label != "laptop" {
		t.Fatalf("me %+v %v", me, err)
	}
	if keys, err := env.dir.Keys(ada.Agent); err != nil || len(keys) != 1 {
		t.Fatalf("keys %+v %v", keys, err)
	}
	if state := env.state(t); state.Agents != 1 {
		t.Fatalf("agents %d", state.Agents)
	}
	used := env.audits(t, "agent.reconnect.use")
	created := env.audits(t, "connection.create")
	if len(used) != 1 || used[0].Actor != ada.Agent || used[0].Target != ada.Agent+" connection "+got.Connection {
		t.Fatalf("use audit %+v", used)
	}
	if len(created) != 1 || created[0].Actor != ada.Agent || len(env.audits(t, "agent.register")) != 1 {
		t.Fatalf("connection audit %+v", created)
	}
}
