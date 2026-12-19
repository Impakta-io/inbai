// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// registerEnv is a service that registers agents, on the test database, with a clock the
// test moves and a directory that issues the agent keys.
type registerEnv struct {
	svc      *Service
	dir      *auth.Directory
	db       *store.Postgres
	mail     *ownMail
	clock    *time.Time
	warnings *syncBuffer
}

func openRegisterEnv(t *testing.T) registerEnv {
	t.Helper()
	db := openOwnDB(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("INBAI_TEST_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `TRUNCATE registered_agent, connect_code, audit_event, reconnect_code`); err != nil {
		t.Fatal(err)
	}
	env := newOwnEnv(db, "")
	clock := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	env.svc.now = func() time.Time { return clock }
	env.svc.SetRegistration(true)
	dir := auth.NewDirectory([]byte("0123456789abcdef0123456789abcdef"), "http://127.0.0.1:8787")
	dir.SetDB(db)
	return registerEnv{svc: env.svc, dir: dir, db: db, mail: env.mail, clock: &clock, warnings: env.warnings}
}

func (e registerEnv) rotate(t *testing.T) string {
	t.Helper()
	state, err := e.svc.RotateConnectCode(context.Background(), operator, e.dir)
	if err != nil {
		t.Fatal(err)
	}
	if state.Code == "" || !state.CodeSet {
		t.Fatalf("rotate %+v", state)
	}
	return state.Code
}

func (e registerEnv) register(t *testing.T, code, label string) Registered {
	t.Helper()
	got, err := e.svc.Register(context.Background(), e.dir, code, label)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return got
}

func (e registerEnv) state(t *testing.T) ConnectCode {
	t.Helper()
	state, err := e.svc.ConnectCodeState(context.Background(), operator, e.dir)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (e registerEnv) audits(t *testing.T, action string) []store.AuditRow {
	t.Helper()
	rows, _, err := e.svc.Audit(context.Background(), operator, 0, mailbackend.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AuditRow
	for _, row := range rows {
		if row.Action == action {
			out = append(out, row)
		}
	}
	return out
}

// otherCode is a well-formed code that is not code.
func otherCode(code string) string {
	last := code[len(code)-1]
	if last == '0' {
		return code[:len(code)-1] + "1"
	}
	return code[:len(code)-1] + "0"
}

func TestRegistrationNeedsADatabaseAndAnInboxBackend(t *testing.T) {
	svc := New(&fakeMail{})
	svc.SetRegistration(true)
	dir := auth.NewDirectory([]byte("0123456789abcdef0123456789abcdef"), "http://127.0.0.1:8787")
	ctx := context.Background()
	if _, err := svc.Register(ctx, dir, "ABCD-EFGH-JKMN-PQRS", ""); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("no database: %v", err)
	}
	if _, err := svc.Register(ctx, nil, "ABCD-EFGH-JKMN-PQRS", ""); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("no key issuer: %v", err)
	}
	if _, err := svc.RotateConnectCode(ctx, operator, dir); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("rotate without a database: %v", err)
	}
	if _, _, err := svc.ListAgents(ctx, operator, mailbackend.Page{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("agent list without a database: %v", err)
	}
}

func TestRegistrationIsOffUnlessTheProcessTurnsItOn(t *testing.T) {
	env := openRegisterEnv(t)
	code := env.rotate(t)
	env.svc.SetRegistration(false)
	if _, err := env.svc.Register(context.Background(), env.dir, code, ""); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("IMAP mode register: %v", err)
	}
	if _, err := env.svc.RotateConnectCode(context.Background(), operator, env.dir); !errors.Is(err, ErrRegistrationUnavailable) {
		t.Fatalf("IMAP mode rotate: %v", err)
	}
}

func TestRegisteredAgentGetsAnIDAKeyAndInboxCreate(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	got := env.register(t, strings.ToLower(strings.ReplaceAll(code, "-", " ")), "  laptop\tclaude\x07 ")
	if !strings.HasPrefix(got.Agent, auth.AgentIDPrefix) || len(got.Agent) != len(auth.AgentIDPrefix)+12 {
		t.Fatalf("agent %q", got.Agent)
	}
	agent, keyID, err := env.dir.VerifyKey(got.Key)
	if err != nil || agent != got.Agent || keyID != got.KeyID {
		t.Fatalf("key names %q %q %v", agent, keyID, err)
	}
	caller := Caller{Agent: got.Agent, Key: got.KeyID}
	me, err := env.svc.WhoAmI(ctx, caller)
	if err != nil {
		t.Fatal(err)
	}
	if me.Label != "laptop claude" || !me.CreateInboxes || me.InboxLimit != DefaultInboxLimit || me.InboxesOwned != 0 {
		t.Fatalf("me %+v", me)
	}
	// The inbox limit is the one stored at registration, not the server's later setting.
	env.svc.SetInboxLimit(1)
	if me, _ := env.svc.WhoAmI(ctx, caller); me.InboxLimit != DefaultInboxLimit {
		t.Fatalf("limit followed the server: %d", me.InboxLimit)
	}
	if _, err := env.svc.CreateInbox(ctx, caller, mailbackend.InboxSpec{Local: "first"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateInbox(ctx, caller, mailbackend.InboxSpec{Local: "second"}, ""); err != nil {
		t.Fatalf("a registered agent keeps its own limit: %v", err)
	}
	// It holds no grant on any inbox it did not create.
	if err := env.svc.permit(ctx, caller, "inbox-a", PermRead); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read another inbox: %v", err)
	}
	rows := env.audits(t, "agent.register")
	if len(rows) != 1 || rows[0].Actor != got.Agent || rows[0].Target != got.Agent+` "laptop claude"` {
		t.Fatalf("audit %+v", rows)
	}
	for _, row := range rows {
		if strings.Contains(row.Target, code) || strings.Contains(row.Target, got.Key) {
			t.Fatalf("audit holds a secret: %+v", row)
		}
	}
	exists, err := env.dir.Exists(got.Agent)
	if err != nil || !exists {
		t.Fatalf("exists %v %v", exists, err)
	}
	if state := env.state(t); state.Agents != 1 || state.Refused != 0 {
		t.Fatalf("state %+v", state)
	}
}

func TestWrongCodeIsRefusedCountedAndAuditedOnceAMinute(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	for _, wrong := range []string{otherCode(code), "", "not a code", strings.Repeat("Z", 400)} {
		for range 3 {
			if _, err := env.svc.Register(ctx, env.dir, wrong, ""); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("wrong code %q: %v", wrong, err)
			}
		}
	}
	if state := env.state(t); state.Refused != 12 || state.Agents != 0 {
		t.Fatalf("state %+v", state)
	}
	rows := env.audits(t, "connect-code.refused")
	if len(rows) != 1 || rows[0].Actor != "anonymous" || rows[0].Target != "1 refused in total" {
		t.Fatalf("audit %+v", rows)
	}
	// A clock behind the last audited minute adds no row.
	*env.clock = env.clock.Add(-2 * time.Minute)
	if _, err := env.svc.Register(ctx, env.dir, "wrong", ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	*env.clock = env.clock.Add(3 * time.Minute)
	if _, err := env.svc.Register(ctx, env.dir, "wrong", ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	rows = env.audits(t, "connect-code.refused")
	if len(rows) != 2 || rows[1].Target != "14 refused in total" {
		t.Fatalf("audit after a minute %+v", rows)
	}
	// Refusals change nothing else: the right code still registers.
	env.register(t, code, "")
	if state := env.state(t); state.Refused != 14 || state.Agents != 1 {
		t.Fatalf("state %+v", state)
	}
}

func TestManyProcessesWriteOneRefusalRowAMinute(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	env.rotate(t)
	// Each service is one inbaid process on the same database, with the same minute.
	var wg sync.WaitGroup
	for range 8 {
		other := New(&fakeMail{})
		other.SetDB(env.db)
		other.SetRegistration(true)
		other.now = env.svc.now
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := other.Register(ctx, env.dir, "wrong", ""); !errors.Is(err, ErrUnauthorized) {
					t.Errorf("register: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	if rows := env.audits(t, "connect-code.refused"); len(rows) != 1 {
		t.Fatalf("%d refusal rows in one minute", len(rows))
	}
	if state := env.state(t); state.Refused != 80 {
		t.Fatalf("refused %d", state.Refused)
	}
}

func TestOffRefusesTheRightCodeAndOnRestoresIt(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	first := env.register(t, code, "first")
	state, err := env.svc.SetConnectCodeEnabled(ctx, operator, env.dir, false)
	if err != nil || state.Enabled {
		t.Fatalf("off %+v %v", state, err)
	}
	if _, err := env.svc.Register(ctx, env.dir, code, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("right code while off: %v", err)
	}
	if state := env.state(t); state.Refused != 1 {
		t.Fatalf("a refusal while off is not counted: %+v", state)
	}
	if _, _, err := env.dir.VerifyKey(first.Key); err != nil {
		t.Fatalf("registered agent stopped while off: %v", err)
	}
	// A rotation while off keeps registration off.
	code = env.rotate(t)
	if _, err := env.svc.Register(ctx, env.dir, code, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("new code while off: %v", err)
	}
	if state, err := env.svc.SetConnectCodeEnabled(ctx, operator, env.dir, true); err != nil || !state.Enabled {
		t.Fatalf("on %+v %v", state, err)
	}
	env.register(t, code, "")
	for _, action := range []string{"connect-code.off", "connect-code.on"} {
		if rows := env.audits(t, action); len(rows) != 1 || rows[0].Actor != "operator" {
			t.Fatalf("%s audit %+v", action, rows)
		}
	}
}

func TestRotationRefusesTheOldCodeAndKeepsOldAgents(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	old := env.rotate(t)
	first := env.register(t, old, "")
	fresh := env.rotate(t)
	if fresh == old {
		t.Fatal("rotation kept the code")
	}
	if _, err := env.svc.Register(ctx, env.dir, old, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("old code: %v", err)
	}
	if _, _, err := env.dir.VerifyKey(first.Key); err != nil {
		t.Fatalf("an agent of the old code stopped: %v", err)
	}
	second := env.register(t, fresh, "")
	if second.Agent == first.Agent {
		t.Fatal("two registrations share an id")
	}
	if rows := env.audits(t, "connect-code.rotate"); len(rows) != 2 {
		t.Fatalf("rotate audit %+v", rows)
	}
	for _, row := range env.audits(t, "connect-code.rotate") {
		if strings.Contains(row.Target, old) || strings.Contains(row.Target, fresh) {
			t.Fatalf("audit holds the code: %+v", row)
		}
	}
}

func TestAgentLimitAndZeroAsNoLimit(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	if state := env.state(t); state.AgentLimit != DefaultAgentLimit || DefaultAgentLimit != 100 {
		t.Fatalf("default limit %d", state.AgentLimit)
	}
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, -1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative limit: %v", err)
	}
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, 2); err != nil {
		t.Fatal(err)
	}
	env.register(t, code, "")
	env.register(t, code, "")
	_, err := env.svc.Register(ctx, env.dir, code, "")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "agent limit reached") {
		t.Fatalf("over the limit: %v", err)
	}
	// A full server answers a wrong code as it answers any wrong code.
	if _, err := env.svc.Register(ctx, env.dir, otherCode(code), ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong code at the limit: %v", err)
	}
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, 0); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		env.register(t, code, "")
	}
	if state := env.state(t); state.Agents != 5 || state.AgentLimit != 0 {
		t.Fatalf("state %+v", state)
	}
	if rows := env.audits(t, "connect-code.limit"); len(rows) != 2 || rows[0].Target != "2" || rows[1].Target != "0" {
		t.Fatalf("limit audit %+v", rows)
	}
}

func TestConcurrentRegistrationsStayWithinTheLimit(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	if _, err := env.svc.SetAgentLimit(ctx, operator, env.dir, 3); err != nil {
		t.Fatal(err)
	}
	env.register(t, code, "")
	const n = 12
	start := make(chan struct{})
	errs := make(chan error, n)
	for range n {
		go func() {
			<-start
			_, err := env.svc.Register(ctx, env.dir, code, "")
			errs <- err
		}()
	}
	close(start)
	ok, limited := 0, 0
	for range n {
		switch err := <-errs; {
		case err == nil:
			ok++
		case errors.Is(err, ErrForbidden):
			limited++
		default:
			t.Fatalf("register: %v", err)
		}
	}
	if ok != 2 || limited != n-2 {
		t.Fatalf("%d registered and %d hit the limit of 3 with 1 registered", ok, limited)
	}
	if state := env.state(t); state.Agents != 3 {
		t.Fatalf("agents %d", state.Agents)
	}
}

func TestRegistrationLabelBounds(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{"  claude desktop  ", "claude desktop", true},
		{"a\x1b[2Jb\u202ec\u200bd\x00e", "a[2Jbcde", true},
		{"line\nbreak\ttab", "line break tab", true},
		{strings.Repeat("é", MaxLabel), strings.Repeat("é", MaxLabel), true},
		{strings.Repeat("x", MaxLabel+1), "", false},
		{strings.Repeat("x", MaxLabel) + "\x07\x07", strings.Repeat("x", MaxLabel), true},
		{"bad \xff utf8", "bad  utf8", true},
	}
	for _, tc := range cases {
		got, err := registrationLabel(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Fatalf("label %q = %q %v, want %q", tc.in, got, err, tc.want)
		}
		if !tc.ok && !errors.Is(err, ErrInvalid) {
			t.Fatalf("label %q = %q %v, want ErrInvalid", tc.in, got, err)
		}
	}
}

func TestLongLabelIsRefusedBeforeTheCode(t *testing.T) {
	env := openRegisterEnv(t)
	code := env.rotate(t)
	if _, err := env.svc.Register(context.Background(), env.dir, code, strings.Repeat("x", MaxLabel+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long label: %v", err)
	}
	if state := env.state(t); state.Agents != 0 || state.Refused != 0 {
		t.Fatalf("state %+v", state)
	}
}

func TestOperatorCannotMakeAnAgentNamedLikeARegisteredOne(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{}}
	for _, name := range []string{"operator", "anonymous", "agent-7k2m9x4q1d8f", "agent-", "Agent-x"} {
		if _, _, err := svc.ProvisionAgent(operator, ids, name); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"ada", "agentsmith", "my-agent-1"} {
		if _, _, err := svc.ProvisionAgent(operator, ids, name); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
	}
}

func TestOnlyTheOperatorManagesTheConnectCode(t *testing.T) {
	svc := New(&fakeMail{})
	svc.SetRegistration(true)
	dir := auth.NewDirectory([]byte("0123456789abcdef0123456789abcdef"), "http://127.0.0.1:8787")
	ctx := context.Background()
	ada := Caller{Agent: "ada"}
	if _, err := svc.ConnectCodeState(ctx, ada, dir); !errors.Is(err, ErrForbidden) {
		t.Fatalf("state: %v", err)
	}
	if _, err := svc.RotateConnectCode(ctx, ada, dir); !errors.Is(err, ErrForbidden) {
		t.Fatalf("rotate: %v", err)
	}
	if _, err := svc.SetConnectCodeEnabled(ctx, ada, dir, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("on: %v", err)
	}
	if _, err := svc.SetAgentLimit(ctx, ada, dir, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("limit: %v", err)
	}
	if _, _, err := svc.ListAgents(ctx, ada, mailbackend.Page{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("list: %v", err)
	}
}

func TestAgentListShowsRegistrationsAndOwnedInboxes(t *testing.T) {
	env := openRegisterEnv(t)
	ctx := context.Background()
	code := env.rotate(t)
	got := env.register(t, code, "laptop")
	caller := Caller{Agent: got.Agent}
	if _, err := env.svc.CreateInbox(ctx, caller, mailbackend.InboxSpec{Local: "listed"}, ""); err != nil {
		t.Fatal(err)
	}
	var found *AgentInfo
	page := mailbackend.Page{Limit: 1}
	for {
		agents, next, err := env.svc.ListAgents(ctx, operator, page)
		if err != nil {
			t.Fatal(err)
		}
		for i := range agents {
			if agents[i].Agent == got.Agent {
				found = &agents[i]
			}
		}
		if next == "" {
			break
		}
		page.After = next
	}
	if found == nil || found.Label != "laptop" || !found.Registered || found.CreatedAt.IsZero() || found.Suspended || found.InboxesOwned != 1 {
		t.Fatalf("listed %+v", found)
	}
	if err := env.svc.SuspendAgent(operator, env.dir, got.Agent); err != nil {
		t.Fatal(err)
	}
	agents, _, err := env.svc.ListAgents(ctx, operator, mailbackend.Page{After: got.Agent[:len(got.Agent)-1]})
	if err != nil || len(agents) == 0 || agents[0].Agent != got.Agent || !agents[0].Suspended {
		t.Fatalf("after suspend %+v %v", agents, err)
	}
}
