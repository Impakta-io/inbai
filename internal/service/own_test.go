// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// ownMail is fakeMail with accounts: CreateInbox makes prefix+local and refuses a repeat,
// and DeleteInbox removes it. entered and gate, when set, hold each create in CreateInbox.
type ownMail struct {
	*fakeMail
	mu       sync.Mutex
	prefix   string
	accounts map[string]string
	creates  int
	dropped  []string
	entered  chan struct{}
	gate     chan struct{}
	onCreate func()
}

func (m *ownMail) CreateInbox(_ context.Context, spec mailbackend.InboxSpec) (string, error) {
	if m.entered != nil {
		m.entered <- struct{}{}
	}
	if m.gate != nil {
		<-m.gate
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.creates++
	id := m.prefix + spec.Local
	if _, ok := m.accounts[id]; ok {
		return "", mailbackend.ErrExists
	}
	m.accounts[id] = spec.Local
	if m.onCreate != nil {
		m.onCreate()
	}
	return id, nil
}

func (m *ownMail) DeleteInbox(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropped = append(m.dropped, id)
	delete(m.accounts, id)
	return nil
}

func (m *ownMail) SenderAddresses(_ context.Context, id string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if local, ok := m.accounts[id]; ok {
		return []string{local + "@example.com"}, nil
	}
	return []string{id + "@example.com"}, nil
}

func (m *ownMail) state() (creates int, accounts int, dropped []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.creates, len(m.accounts), append([]string(nil), m.dropped...)
}

// ownEnv is a service over ownMail, in memory or on PostgreSQL. Agent names and account ids
// carry a suffix on PostgreSQL, so rows an earlier run left do not match.
type ownEnv struct {
	svc      *Service
	mail     *ownMail
	ids      *fakeIdentities
	name     func(string) string
	warnings *syncBuffer
}

func ownBackends(t *testing.T, run func(t *testing.T, env ownEnv)) {
	t.Run("memory", func(t *testing.T) {
		run(t, newOwnEnv(nil, ""))
	})
	t.Run("postgres", func(t *testing.T) {
		db := openOwnDB(t)
		run(t, newOwnEnv(db, "-"+strconv.FormatInt(time.Now().UnixNano(), 36)))
	})
}

// openOwnDB opens the test database and holds the lock the other database tests take.
func openOwnDB(t *testing.T) *store.Postgres {
	t.Helper()
	dsn := os.Getenv("INBAI_TEST_DATABASE")
	if dsn == "" {
		t.Skip("INBAI_TEST_DATABASE is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(424242)`); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(424242)`)
		conn.Release()
	})
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	// These tests write many audit rows. Other tests read the first page of the log.
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `TRUNCATE audit_event`) })
	return db
}

func newOwnEnv(db *store.Postgres, suffix string) ownEnv {
	mail := &ownMail{
		fakeMail: &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "hello", From: "x@example.org"}}},
		prefix:   "id" + suffix + "-",
		accounts: map[string]string{},
	}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	if db != nil {
		svc.SetDB(db)
	}
	warnings := &syncBuffer{}
	svc.notices = slog.New(slog.NewTextHandler(warnings, nil))
	name := func(s string) string { return s + suffix }
	ids := &fakeIdentities{known: map[string]bool{}}
	for _, agent := range []string{"ada", "bob", "carol"} {
		ids.known[name(agent)] = true
	}
	return ownEnv{svc: svc, mail: mail, ids: ids, name: name, warnings: warnings}
}

func (e ownEnv) agent(name string) Caller {
	return Caller{Agent: e.name(name)}
}

func (e ownEnv) grant(t *testing.T, caller Caller, inbox string, perm Permission) {
	t.Helper()
	if err := e.svc.Grant(operator, caller.Agent, inbox, perm); err != nil {
		t.Fatal(err)
	}
}

func (e ownEnv) create(t *testing.T, caller Caller, local string) string {
	t.Helper()
	id, err := e.svc.CreateInbox(context.Background(), caller, mailbackend.InboxSpec{Local: local}, "")
	if err != nil {
		t.Fatalf("create %s: %v", local, err)
	}
	return id.ID
}

// held is what ListInboxes returns to an agent, every page, as inbox id to permissions.
func (e ownEnv) held(t *testing.T, caller Caller) map[string][]Permission {
	t.Helper()
	out := map[string][]Permission{}
	page := mailbackend.Page{Limit: 1}
	for {
		inboxes, next, err := e.svc.ListInboxes(context.Background(), caller, "example.com", page)
		if err != nil {
			t.Fatal(err)
		}
		for _, inbox := range inboxes {
			out[inbox.ID] = inbox.Permissions
		}
		if next == "" {
			return out
		}
		page.After = next
	}
}

// audits counts the audit rows with that action, actor, and a target that starts with target.
func (e ownEnv) audits(t *testing.T, action, actor, target string) int {
	t.Helper()
	n := 0
	var after int64
	for {
		rows, next, err := e.svc.Audit(context.Background(), operator, after, mailbackend.MaxLimit)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Action == action && row.Actor == actor && strings.HasPrefix(row.Target, target) {
				n++
			}
		}
		if next == 0 {
			return n
		}
		after = next
	}
}

var ownerGrants = []Permission{PermDelete, PermManage, PermOwner, PermRead, PermReply, PermSend}

func TestInboxCreateMakesTheCreatorTheOwner(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada := env.agent("ada")
		env.grant(t, ada, "*", PermCreate)
		id := env.create(t, ada, " Ada-Box ")
		if id != env.mail.prefix+"ada-box" {
			t.Fatalf("id %s: the name was not normalized", id)
		}
		if got := env.held(t, ada); !reflect.DeepEqual(got, map[string][]Permission{id: ownerGrants}) {
			t.Fatalf("owner holds %v, want exactly %v on %s", got, ownerGrants, id)
		}
		inboxes, _, err := env.svc.ListInboxes(ctx, ada, "example.com", mailbackend.Page{})
		if err != nil || len(inboxes) != 1 || inboxes[0].Address != "ada-box@example.com" {
			t.Fatalf("inboxes %+v err %v", inboxes, err)
		}
		if n := env.audits(t, "inbox.create", ada.Agent, id); n != 1 {
			t.Fatalf("inbox.create rows %d", n)
		}
		if _, _, err := env.svc.List(ctx, ada, id, mailbackend.Page{}); err != nil {
			t.Fatalf("owner read: %v", err)
		}
		if err := env.svc.Deliver(ctx, ada, mailbackend.Outbound{AccountID: id, To: "x@example.org", Subject: "hi"}, ""); err != nil {
			t.Fatalf("owner send: %v", err)
		}

		// With owner sends turned off, a new owner gets no send and no reply.
		env.svc.SetOwnerSends(false)
		quiet := env.create(t, ada, "ada-quiet")
		want := []Permission{PermDelete, PermManage, PermOwner, PermRead}
		if got := env.held(t, ada)[quiet]; !reflect.DeepEqual(got, want) {
			t.Fatalf("quiet owner holds %v, want %v", got, want)
		}
		if err := env.svc.Deliver(ctx, ada, mailbackend.Outbound{AccountID: quiet, To: "x@example.org", Subject: "hi"}, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("send without send err %v", err)
		}
		if got := env.held(t, ada)[id]; !reflect.DeepEqual(got, ownerGrants) {
			t.Fatalf("the setting changed an inbox created before it: %v", got)
		}
	})
}

func TestOnlyInboxCreateMakesAnOwnedInbox(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")

		// The operator and an inbox:provision holder create inboxes with no owner.
		opBox := env.create(t, operator, "op-box")
		env.grant(t, bob, "*", PermProvision)
		bobBox := env.create(t, bob, "bob-box")
		if got := env.held(t, bob); len(got) != 0 {
			t.Fatalf("inbox:provision holder got grants %v", got)
		}

		// Every inbox permission, owner on another inbox included, is not inbox:create.
		for _, perm := range []Permission{PermRead, PermSend, PermReply, PermDelete, PermManage} {
			env.grant(t, carol, opBox, perm)
		}
		env.grant(t, carol, bobBox, PermOwner)
		creates, _, _ := env.mail.state()
		if _, err := env.svc.CreateInbox(ctx, carol, mailbackend.InboxSpec{Local: "carol-box"}, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("create without inbox:create err %v", err)
		}
		if after, _, _ := env.mail.state(); after != creates {
			t.Fatal("the mail server was called without inbox:create")
		}

		// inbox:create does not allow bulk generation.
		env.grant(t, ada, "*", PermCreate)
		if _, err := env.svc.Generate(ctx, ada, GenerateRequest{Prefix: "ada", Domain: "example.com", Count: 2, Wait: true}, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("generate with inbox:create err %v", err)
		}
		if len(env.mail.batches) != 0 {
			t.Fatal("generate reached the mail server")
		}
	})
}

func TestInboxLimitIsEnforced(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob := env.agent("ada"), env.agent("bob")
		env.grant(t, ada, "*", PermCreate)
		env.grant(t, bob, "*", PermCreate)
		env.svc.SetInboxLimit(2)
		first := env.create(t, ada, "ada-one")
		env.create(t, ada, "ada-two")
		creates, _, _ := env.mail.state()
		if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "ada-three"}, ""); !errors.Is(err, ErrQuota) {
			t.Fatalf("create over the limit err %v", err)
		}
		if after, _, _ := env.mail.state(); after != creates {
			t.Fatal("the mail server was called over the limit")
		}
		me, err := env.svc.WhoAmI(ctx, ada)
		if err != nil || me.InboxesOwned != 2 || me.InboxLimit != 2 || !me.CreateInboxes || me.Agent != ada.Agent {
			t.Fatalf("me %+v err %v", me, err)
		}
		// The limit is per agent.
		env.create(t, bob, "bob-one")
		// Deleting an owned inbox frees its place.
		if err := env.svc.DeleteInbox(ctx, ada, first); err != nil {
			t.Fatal(err)
		}
		env.create(t, ada, "ada-three")
	})
}

func TestConcurrentCreatesStayWithinTheLimit(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada := env.agent("ada")
		env.grant(t, ada, "*", PermCreate)
		env.svc.SetInboxLimit(2)
		env.create(t, ada, "ada-first")

		// Every create passes the first check before any writes its grants.
		const n = 5
		env.mail.entered = make(chan struct{}, n)
		env.mail.gate = make(chan struct{})
		errs := make(chan error, n)
		for i := range n {
			go func() {
				_, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "ada-race-" + strconv.Itoa(i)}, "")
				errs <- err
			}()
		}
		for range n {
			<-env.mail.entered
		}
		close(env.mail.gate)
		ok, limited := 0, 0
		for range n {
			switch err := <-errs; {
			case err == nil:
				ok++
			case errors.Is(err, ErrQuota):
				limited++
			default:
				t.Fatalf("create err %v", err)
			}
		}
		if ok != 1 || limited != n-1 {
			t.Fatalf("%d creates passed and %d hit the limit", ok, limited)
		}
		if got := env.held(t, ada); len(got) != 2 {
			t.Fatalf("ada owns %d inboxes, limit 2: %v", len(got), got)
		}
		if _, accounts, dropped := env.mail.state(); accounts != 2 || len(dropped) != n-1 {
			t.Fatalf("%d accounts left, %d deleted", accounts, len(dropped))
		}
	})
}

func TestOwnedInboxNames(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada := env.agent("ada")
		env.grant(t, ada, "*", PermCreate)
		env.svc.ReserveAccounts([]string{"operator", "service"}, nil)
		for _, local := range []string{"", "ab", strings.Repeat("a", 41), "-ab", "ab-", ".ab", "ab_", "a..b", "a b", "a+b", "ada@example.com", "ädá"} {
			if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: local}, ""); !errors.Is(err, ErrInvalid) {
				t.Fatalf("name %q err %v", local, err)
			}
		}
		for _, local := range []string{"postmaster", "Abuse", "admin", "security", "operator", "service"} {
			if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: local}, ""); !errors.Is(err, ErrConflict) {
				t.Fatalf("name %q err %v", local, err)
			}
		}
		if creates, _, _ := env.mail.state(); creates != 0 {
			t.Fatal("a refused name reached the mail server")
		}
		for _, local := range []string{"a.b", "a_b-1", strings.Repeat("a", 40)} {
			env.create(t, ada, local)
		}
		// The name rule is for agents. The operator still chooses any name.
		env.create(t, operator, "postmaster")
	})
}

func TestOwnerCannotCreateAboveTheDefaultQuota(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada := env.agent("ada")
		env.grant(t, ada, "*", PermCreate)
		spec := mailbackend.InboxSpec{Local: "ada-big", QuotaBytes: DefaultStorageQuotaBytes + 1}
		if _, err := env.svc.CreateInbox(ctx, ada, spec, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("create above the default err %v", err)
		}
		if creates, _, _ := env.mail.state(); creates != 0 {
			t.Fatal("the mail server was called")
		}
		spec.QuotaBytes = DefaultStorageQuotaBytes
		if _, err := env.svc.CreateInbox(ctx, ada, spec, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := env.svc.CreateInbox(ctx, operator, mailbackend.InboxSpec{Local: "op-big", QuotaBytes: DefaultStorageQuotaBytes * 10}, ""); err != nil {
			t.Fatal(err)
		}
	})
}

// The storage cap rule holds for every caller that is not the operator, so an agent with
// inbox:provision cannot get around it with a create or a bulk generate.
func TestProvisionerCannotCreateAboveTheDefaultQuota(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada := env.agent("ada")
		env.grant(t, ada, "*", PermProvision)
		big := DefaultStorageQuotaBytes + 1
		if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "ada-big", QuotaBytes: big}, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("create above the default err %v", err)
		}
		req := GenerateRequest{Domain: "example.com", Prefix: "bulk", Count: 2, QuotaBytes: big}
		if _, err := env.svc.Generate(ctx, ada, req, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("generate above the default err %v", err)
		}
		if creates, _, _ := env.mail.state(); creates != 0 {
			t.Fatal("the mail server was called")
		}
		if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "ada-fits", QuotaBytes: DefaultStorageQuotaBytes}, ""); err != nil {
			t.Fatal(err)
		}
	})
}

// sharedActions runs the action each share permission allows, as caller on inbox.
func sharedActions(svc *Service, caller Caller, inbox string) map[Permission]error {
	ctx := context.Background()
	_, _, read := svc.List(ctx, caller, inbox, mailbackend.Page{})
	return map[Permission]error{
		PermRead:   read,
		PermSend:   svc.Deliver(ctx, caller, mailbackend.Outbound{AccountID: inbox, To: "x@example.org", Subject: "hi"}, ""),
		PermReply:  svc.Reply(ctx, caller, inbox, "m", mailbackend.Outbound{Body: "thanks"}, ""),
		PermDelete: svc.Delete(ctx, caller, inbox, "m"),
	}
}

func TestOwnerSharesEachAllowedPermission(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob := env.agent("ada"), env.agent("bob")
		env.grant(t, ada, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		for perm, err := range sharedActions(env.svc, bob, box) {
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("bob %s before a share err %v", perm, err)
			}
		}
		for _, perm := range []Permission{PermRead, PermSend, PermReply, PermDelete} {
			if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, perm); err != nil {
				t.Fatalf("share %s: %v", perm, err)
			}
		}
		// A repeat is the same share.
		if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, PermRead); err != nil {
			t.Fatal(err)
		}
		for perm, err := range sharedActions(env.svc, bob, box) {
			if err != nil {
				t.Fatalf("bob %s after the share err %v", perm, err)
			}
		}
		want := map[string][]Permission{box: {PermDelete, PermRead, PermReply, PermSend}}
		if got := env.held(t, bob); !reflect.DeepEqual(got, want) {
			t.Fatalf("bob holds %v, want %v", got, want)
		}
		if n := env.audits(t, "inbox.share", ada.Agent, bob.Agent+" "+box); n != 5 {
			t.Fatalf("inbox.share rows %d", n)
		}
	})
}

func TestOwnerCannotShareOwnerManageOrStar(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob := env.agent("ada"), env.agent("bob")
		env.grant(t, ada, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		for _, perm := range []Permission{PermOwner, PermManage, PermCreate, PermProvision} {
			if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, perm); !errors.Is(err, ErrForbidden) {
				t.Fatalf("share %s err %v", perm, err)
			}
		}
		for _, perm := range []Permission{PermRead, PermCreate, PermProvision} {
			if err := env.svc.Share(ctx, ada, env.ids, "*", bob.Agent, perm); !errors.Is(err, ErrInvalid) {
				t.Fatalf("share %s on * err %v", perm, err)
			}
		}
		cases := []struct {
			agent string
			perm  Permission
			want  error
		}{
			{bob.Agent, "everything", ErrInvalid},
			{ada.Agent, PermRead, ErrInvalid},
			{"", PermRead, ErrInvalid},
			{env.name("nobody"), PermRead, ErrNotFound},
		}
		for _, c := range cases {
			if err := env.svc.Share(ctx, ada, env.ids, box, c.agent, c.perm); !errors.Is(err, c.want) {
				t.Fatalf("share %s to %q err %v, want %v", c.perm, c.agent, err, c.want)
			}
		}
		if got := env.held(t, bob); len(got) != 0 {
			t.Fatalf("bob got %v", got)
		}
		for _, perm := range []Permission{PermCreate, PermProvision} {
			if ok, err := env.svc.allowed(ctx, bob, "*", perm); err != nil || ok {
				t.Fatalf("bob holds %s on * (%v)", perm, err)
			}
		}
		if n := env.audits(t, "inbox.share", ada.Agent, ""); n != 0 {
			t.Fatalf("refused shares wrote %d audit rows", n)
		}
	})
}

func TestOnlyTheOwnerOfThatInboxSharesOrDeletes(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")
		env.grant(t, ada, "*", PermCreate)
		env.grant(t, carol, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		other := env.create(t, carol, "carol-box")
		// bob holds every inbox permission on ada's inbox except owner.
		for _, perm := range []Permission{PermRead, PermSend, PermReply, PermDelete, PermManage} {
			env.grant(t, bob, box, perm)
		}
		// carol owns another inbox. Neither shares, unshares, or deletes ada's. A caller that does
		// not own the inbox gets ErrForbidden for an unknown agent too, and learns nothing about it.
		for _, caller := range []Caller{bob, carol} {
			for _, target := range []string{ada.Agent, bob.Agent, carol.Agent, env.name("nobody")} {
				for _, perm := range []Permission{PermRead, PermSend} {
					if err := env.svc.Share(ctx, caller, env.ids, box, target, perm); !errors.Is(err, ErrForbidden) {
						t.Fatalf("%s shares %s with %s err %v", caller.Agent, perm, target, err)
					}
				}
			}
			if err := env.svc.Unshare(ctx, caller, box, ada.Agent, PermRead); !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s unshare err %v", caller.Agent, err)
			}
			if err := env.svc.DeleteInbox(ctx, caller, box); !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s delete err %v", caller.Agent, err)
			}
		}
		if _, _, dropped := env.mail.state(); len(dropped) != 0 {
			t.Fatalf("deleted %v", dropped)
		}
		if got := env.held(t, carol); !reflect.DeepEqual(got, map[string][]Permission{other: ownerGrants}) {
			t.Fatalf("carol holds %v", got)
		}
		if got := env.held(t, ada)[box]; !reflect.DeepEqual(got, ownerGrants) {
			t.Fatalf("ada holds %v", got)
		}
		if got := env.held(t, bob)[box]; len(got) != 5 {
			t.Fatalf("bob holds %v", got)
		}
	})
}

func TestSharedAgentCannotReshareOrDelete(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")
		env.grant(t, ada, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		for _, perm := range []Permission{PermRead, PermDelete} {
			if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, perm); err != nil {
				t.Fatal(err)
			}
		}
		if err := env.svc.Share(ctx, bob, env.ids, box, carol.Agent, PermRead); !errors.Is(err, ErrForbidden) {
			t.Fatalf("reshare err %v", err)
		}
		if err := env.svc.DeleteInbox(ctx, bob, box); !errors.Is(err, ErrForbidden) {
			t.Fatalf("shared delete err %v", err)
		}
		if got := env.held(t, carol); len(got) != 0 {
			t.Fatalf("carol holds %v", got)
		}
	})
}

func TestOnlyTheOwnerOrOperatorUnshares(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")
		env.grant(t, ada, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, PermRead); err != nil {
			t.Fatal(err)
		}
		if err := env.svc.Unshare(ctx, carol, box, bob.Agent, PermRead); !errors.Is(err, ErrForbidden) {
			t.Fatalf("stranger unshare err %v", err)
		}
		if err := env.svc.Unshare(ctx, bob, box, ada.Agent, PermRead); !errors.Is(err, ErrForbidden) {
			t.Fatalf("shared agent unshare err %v", err)
		}
		if _, _, err := env.svc.List(ctx, bob, box, mailbackend.Page{}); err != nil {
			t.Fatalf("a refused unshare removed the share: %v", err)
		}
		// An owner takes back only what it may share.
		env.grant(t, bob, box, PermManage)
		if err := env.svc.Unshare(ctx, ada, box, bob.Agent, PermManage); !errors.Is(err, ErrForbidden) {
			t.Fatalf("unshare manage err %v", err)
		}
		if ok, _ := env.svc.allowed(ctx, bob, box, PermManage); !ok {
			t.Fatal("a refused unshare removed manage")
		}
		if err := env.svc.Unshare(ctx, ada, box, bob.Agent, PermRead); err != nil {
			t.Fatal(err)
		}
		if _, _, err := env.svc.List(ctx, bob, box, mailbackend.Page{}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("read after unshare err %v", err)
		}
		if err := env.svc.Unshare(ctx, ada, box, bob.Agent, PermRead); err != nil {
			t.Fatalf("repeat unshare: %v", err)
		}
		// The operator takes back a share too.
		if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, PermSend); err != nil {
			t.Fatal(err)
		}
		if err := env.svc.Unshare(ctx, operator, box, bob.Agent, PermSend); err != nil {
			t.Fatal(err)
		}
		if ok, _ := env.svc.allowed(ctx, bob, box, PermSend); ok {
			t.Fatal("operator unshare left send")
		}
		if n := env.audits(t, "inbox.unshare", ada.Agent, bob.Agent+" "+box); n != 2 {
			t.Fatalf("owner inbox.unshare rows %d", n)
		}
		if n := env.audits(t, "inbox.unshare", "operator", bob.Agent+" "+box); n != 1 {
			t.Fatalf("operator inbox.unshare rows %d", n)
		}
	})
}

func TestOwnerSharesOnlyWhatItHolds(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")
		env.grant(t, ada, "*", PermCreate)

		// An owner without send and reply cannot hand them to another agent.
		env.svc.SetOwnerSends(false)
		quiet := env.create(t, ada, "ada-quiet")
		for _, perm := range []Permission{PermSend, PermReply} {
			if err := env.svc.Share(ctx, ada, env.ids, quiet, bob.Agent, perm); !errors.Is(err, ErrForbidden) {
				t.Fatalf("share %s without holding it err %v", perm, err)
			}
		}
		actions := sharedActions(env.svc, bob, quiet)
		for _, perm := range []Permission{PermSend, PermReply} {
			if !errors.Is(actions[perm], ErrForbidden) {
				t.Fatalf("bob %s after a refused share err %v", perm, actions[perm])
			}
		}
		if n := env.audits(t, "inbox.share", ada.Agent, bob.Agent+" "+quiet); n != 0 {
			t.Fatalf("a refused share wrote %d inbox.share rows", n)
		}
		// What it holds it still shares.
		if err := env.svc.Share(ctx, ada, env.ids, quiet, bob.Agent, PermRead); err != nil {
			t.Fatalf("share read: %v", err)
		}
		// It can still take back a send share it could not give.
		env.grant(t, bob, quiet, PermSend)
		if err := env.svc.Unshare(ctx, ada, quiet, bob.Agent, PermSend); err != nil {
			t.Fatalf("unshare of send it does not hold: %v", err)
		}
		if ok, _ := env.svc.allowed(ctx, bob, quiet, PermSend); ok {
			t.Fatal("unshare left send")
		}
		// The operator shares what an owner may not.
		if err := env.svc.Share(ctx, operator, env.ids, quiet, carol.Agent, PermSend); err != nil {
			t.Fatalf("operator share: %v", err)
		}

		// The same holds for a grant the operator revoked from an owner by hand.
		env.svc.SetOwnerSends(true)
		box := env.create(t, ada, "ada-box")
		if err := env.svc.Revoke(operator, ada.Agent, box, PermSend); err != nil {
			t.Fatal(err)
		}
		if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, PermSend); !errors.Is(err, ErrForbidden) {
			t.Fatalf("share of a revoked send err %v", err)
		}
		if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, PermReply); err != nil {
			t.Fatalf("share of reply it holds: %v", err)
		}
	})
}

func TestOwnerDeleteRemovesEveryGrant(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")
		env.grant(t, ada, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		if err := env.svc.Share(ctx, ada, env.ids, box, bob.Agent, PermRead); err != nil {
			t.Fatal(err)
		}
		env.grant(t, carol, box, PermManage)
		if err := env.svc.DeleteInbox(ctx, ada, box); err != nil {
			t.Fatal(err)
		}
		if _, _, dropped := env.mail.state(); !reflect.DeepEqual(dropped, []string{box}) {
			t.Fatalf("deleted %v", dropped)
		}
		for _, caller := range []Caller{ada, bob, carol} {
			if got := env.held(t, caller); len(got) != 0 {
				t.Fatalf("%s still holds %v", caller.Agent, got)
			}
		}
		if n := env.audits(t, "inbox.delete", ada.Agent, box); n != 1 {
			t.Fatalf("inbox.delete rows %d", n)
		}
		if me, err := env.svc.WhoAmI(ctx, ada); err != nil || me.InboxesOwned != 0 {
			t.Fatalf("me %+v err %v", me, err)
		}
		// owner on a reserved account still does not delete it.
		env.svc.ReserveAccounts(nil, []string{"service-id"})
		env.grant(t, ada, "service-id", PermOwner)
		if err := env.svc.DeleteInbox(ctx, ada, "service-id"); !errors.Is(err, ErrConflict) {
			t.Fatalf("reserved delete err %v", err)
		}
		if err := env.svc.DeleteInbox(ctx, ada, "*"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("* delete err %v", err)
		}
	})
}

func TestAgentListsOnlyInboxesItHoldsAGrantOn(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob, carol := env.agent("ada"), env.agent("bob"), env.agent("carol")
		env.grant(t, ada, "*", PermCreate)
		first := env.create(t, ada, "ada-one")
		second := env.create(t, ada, "ada-two")
		opBox := env.create(t, operator, "op-box")
		env.grant(t, bob, opBox, PermRead)
		if got := env.held(t, ada); !reflect.DeepEqual(got, map[string][]Permission{first: ownerGrants, second: ownerGrants}) {
			t.Fatalf("ada lists %v", got)
		}
		if got := env.held(t, bob); !reflect.DeepEqual(got, map[string][]Permission{opBox: {PermRead}}) {
			t.Fatalf("bob lists %v", got)
		}
		if got := env.held(t, carol); len(got) != 0 {
			t.Fatalf("carol lists %v", got)
		}
		page, next, err := env.svc.ListInboxes(ctx, ada, "example.com", mailbackend.Page{Limit: 1})
		if err != nil || len(page) != 1 || page[0].ID != first || next != first {
			t.Fatalf("first page %+v next %q err %v", page, next, err)
		}
		if env.mail.dir {
			t.Fatal("an agent's list read the mail server's directory")
		}
	})
}

func TestRepeatWithTheKeyFinishesTheGrants(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob := env.agent("ada"), env.agent("bob")
		env.grant(t, ada, "*", PermCreate)
		spec := mailbackend.InboxSpec{Local: "ada-box"}

		// The first request created the account and stopped before it wrote the grants.
		hold, _, _, err := env.svc.reserve(ctx, kindCreate, idempotencyKey(ada, spec.Local, "k1"), createHash(env.mail, spec, true))
		if err != nil {
			t.Fatal(err)
		}
		id, err := env.mail.CreateInbox(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.svc.note(ctx, hold, id); err != nil {
			t.Fatal(err)
		}
		if got := env.held(t, ada); len(got) != 0 {
			t.Fatalf("ada holds %v", got)
		}

		// The repeat is still held to the limit, and does not delete the account.
		env.svc.SetInboxLimit(0)
		if _, err := env.svc.CreateInbox(ctx, ada, spec, "k1"); !errors.Is(err, ErrQuota) {
			t.Fatalf("repeat over the limit err %v", err)
		}
		if _, accounts, dropped := env.mail.state(); accounts != 1 || len(dropped) != 0 {
			t.Fatalf("accounts %d deleted %v", accounts, dropped)
		}
		env.svc.SetInboxLimit(DefaultInboxLimit)

		// A repeat after the takeover time writes the grants. It does not create again.
		env.svc.now = func() time.Time { return time.Now().Add(idempotencyTakeover + time.Minute) }
		got, err := env.svc.CreateInbox(ctx, ada, spec, "k1")
		if err != nil || got.ID != id {
			t.Fatalf("repeat %s err %v", got.ID, err)
		}
		if creates, _, _ := env.mail.state(); creates != 1 {
			t.Fatalf("the repeat created again: %d creates", creates)
		}
		if held := env.held(t, ada); !reflect.DeepEqual(held, map[string][]Permission{id: ownerGrants}) {
			t.Fatalf("ada holds %v", held)
		}
		if n := env.audits(t, "inbox.create", ada.Agent, id); n != 1 {
			t.Fatalf("inbox.create rows %d", n)
		}

		// Once the grants are written the key is done. A repeat after the operator took the
		// inbox away does not give it back.
		for _, perm := range ownerGrants {
			if err := env.svc.Revoke(operator, ada.Agent, id, perm); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := env.svc.CreateInbox(ctx, ada, spec, "k1"); err != nil || got.ID != id {
			t.Fatalf("repeat after done %s err %v", got.ID, err)
		}
		if held := env.held(t, ada); len(held) != 0 {
			t.Fatalf("a repeat restored revoked grants: %v", held)
		}

		// The key is ada's. Another agent with the same key and name finds the address taken.
		env.grant(t, bob, "*", PermCreate)
		if _, err := env.svc.CreateInbox(ctx, bob, spec, "k1"); !errors.Is(err, ErrConflict) {
			t.Fatalf("bob err %v", err)
		}
		if held := env.held(t, bob); len(held) != 0 {
			t.Fatalf("bob holds %v", held)
		}
		// A key used for an owned create does not answer an inbox:provision create, and back.
		env.grant(t, bob, "*", PermProvision)
		if err := env.svc.Revoke(operator, bob.Agent, "*", PermCreate); err != nil {
			t.Fatal(err)
		}
		if _, err := env.svc.CreateInbox(ctx, bob, mailbackend.InboxSpec{Local: "bob-box"}, "k2"); err != nil {
			t.Fatal(err)
		}
		env.grant(t, bob, "*", PermCreate)
		if _, err := env.svc.CreateInbox(ctx, bob, mailbackend.InboxSpec{Local: "bob-box"}, "k2"); !errors.Is(err, ErrKeyReused) {
			t.Fatalf("owned repeat of a provision key err %v", err)
		}
		if held := env.held(t, bob); len(held) != 0 {
			t.Fatalf("bob took the provision inbox: %v", held)
		}
	})
}

func TestDeletingAnUnownedAccountForgetsItsKey(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada := env.agent("ada")
		env.grant(t, ada, "*", PermCreate)
		spec := mailbackend.InboxSpec{Local: "ada-box"}
		hold, _, _, err := env.svc.reserve(ctx, kindCreate, idempotencyKey(ada, spec.Local, "k1"), createHash(env.mail, spec, true))
		if err != nil {
			t.Fatal(err)
		}
		id, err := env.mail.CreateInbox(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.svc.note(ctx, hold, id); err != nil {
			t.Fatal(err)
		}
		// The operator deletes the account no one owns. A repeat then creates a new account
		// and owns that one. It writes no grant for the deleted id.
		if err := env.svc.DeleteInbox(ctx, operator, id); err != nil {
			t.Fatal(err)
		}
		env.mail.prefix += "new-"
		again, err := env.svc.CreateInbox(ctx, ada, spec, "k1")
		if err != nil || again.ID == id {
			t.Fatalf("repeat %s err %v", again.ID, err)
		}
		if held := env.held(t, ada); !reflect.DeepEqual(held, map[string][]Permission{again.ID: ownerGrants}) {
			t.Fatalf("ada holds %v", held)
		}
	})
}

func TestCreateWithoutAKeyLogsTheAccountItCouldNotOwn(t *testing.T) {
	db := openOwnDB(t)
	env := newOwnEnv(db, "-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	ctx := context.Background()
	ada := env.agent("ada")
	env.grant(t, ada, "*", PermCreate)
	// The service loses its database after the mail server created the account.
	broken, err := store.Open(ctx, os.Getenv("INBAI_TEST_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	env.svc.SetDB(broken)
	env.mail.onCreate = broken.Close
	if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "ada-box"}, ""); err == nil || errors.Is(err, ErrQuota) {
		t.Fatalf("create err %v", err)
	}
	id := env.mail.prefix + "ada-box"
	if warned := env.warnings.String(); !strings.Contains(warned, "owner grants were not written") || !strings.Contains(warned, id) {
		t.Fatalf("warnings %q", warned)
	}
	env.mail.onCreate = nil
	env.svc.SetDB(db)
	if held := env.held(t, ada); len(held) != 0 {
		t.Fatalf("ada holds %v", held)
	}
	if _, accounts, _ := env.mail.state(); accounts != 1 {
		t.Fatalf("accounts %d", accounts)
	}
	// Without a key a repeat cannot tell this account from another agent's.
	if _, err := env.svc.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "ada-box"}, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("repeat err %v", err)
	}
}

func TestOperatorInboxRightsAreUnchanged(t *testing.T) {
	ownBackends(t, func(t *testing.T, env ownEnv) {
		ctx := context.Background()
		ada, bob := env.agent("ada"), env.agent("bob")
		env.grant(t, ada, "*", PermCreate)
		box := env.create(t, ada, "ada-box")
		opBox := env.create(t, operator, "op-box")
		if got := env.held(t, ada); len(got) != 1 {
			t.Fatalf("the operator's create gave ada %v", got)
		}
		if _, _, err := env.svc.ListInboxes(ctx, operator, "example.com", mailbackend.Page{}); err != nil || !env.mail.dir {
			t.Fatalf("operator directory err %v read %v", err, env.mail.dir)
		}
		// The operator shares and deletes any inbox, owned or not.
		if err := env.svc.Share(ctx, operator, env.ids, box, bob.Agent, PermRead); err != nil {
			t.Fatal(err)
		}
		if err := env.svc.DeleteInbox(ctx, operator, opBox); err != nil {
			t.Fatal(err)
		}
		if err := env.svc.DeleteInbox(ctx, operator, box); err != nil {
			t.Fatal(err)
		}
		if got := env.held(t, bob); len(got) != 0 {
			t.Fatalf("bob holds %v after the delete", got)
		}
		// The operator grants owner on an inbox and inbox:create on *, and nowhere else.
		if err := env.svc.Grant(operator, ada.Agent, "*", PermOwner); !errors.Is(err, ErrInvalid) {
			t.Fatalf("owner on * err %v", err)
		}
		if err := env.svc.Grant(operator, ada.Agent, "inbox-x", PermCreate); !errors.Is(err, ErrInvalid) {
			t.Fatalf("inbox:create on an inbox err %v", err)
		}
		if err := env.svc.Grant(operator, ada.Agent, "inbox-x", PermOwner); err != nil {
			t.Fatal(err)
		}
		if me, err := env.svc.WhoAmI(ctx, operator); err != nil || !me.Operator || me.Agent != "" {
			t.Fatalf("operator me %+v err %v", me, err)
		}
		if me, err := env.svc.WhoAmI(ctx, bob); err != nil || me.CreateInboxes || me.InboxLimit != DefaultInboxLimit || me.InboxesOwned != 0 {
			t.Fatalf("bob me %+v err %v", me, err)
		}
	})
}
