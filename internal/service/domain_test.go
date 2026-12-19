// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// memDomains is the domain list in memory, for the tests that run without PostgreSQL.
// reads counts the calls to Domain.
type memDomains struct {
	mu    sync.Mutex
	rows  map[string]bool
	reads int
}

func (m *memDomains) AddDomain(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]bool{}
	}
	if _, ok := m.rows[name]; !ok {
		m.rows[name] = false
	}
	return nil
}

func (m *memDomains) SaveDomain(_ context.Context, name string, open bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]bool{}
	}
	m.rows[name] = open
	return nil
}

func (m *memDomains) Domain(_ context.Context, name string) (bool, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	open, ok := m.rows[name]
	return open, ok, nil
}

func (m *memDomains) ListDomains(context.Context) ([]store.DomainRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.DomainRow, 0, len(m.rows))
	for name, open := range m.rows {
		out = append(out, store.DomainRow{Name: name, Open: open})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// domainEnv is a service with the primary domain example.com and a domain list, in memory or
// on PostgreSQL. Agent names and account ids carry a suffix on PostgreSQL, so rows an earlier
// run left do not match.
type domainEnv struct {
	svc    *Service
	mail   *specMail
	suffix string
}

func domainBackends(t *testing.T, run func(t *testing.T, env domainEnv)) {
	t.Run("memory", func(t *testing.T) {
		run(t, newDomainEnv(nil, &memDomains{}, ""))
	})
	t.Run("postgres", func(t *testing.T) {
		db := openDomainDB(t)
		run(t, newDomainEnv(db, nil, "-"+strconv.FormatInt(time.Now().UnixNano(), 36)))
	})
}

// openDomainDB is openOwnDB with an empty domain list, before the test and after it. Other
// database tests expect the primary domain to be open.
func openDomainDB(t *testing.T) *store.Postgres {
	t.Helper()
	db := openOwnDB(t)
	pool, err := pgxpool.New(context.Background(), os.Getenv("INBAI_TEST_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	clear := func() { _, _ = pool.Exec(context.Background(), `TRUNCATE mail_domain`) }
	clear()
	t.Cleanup(func() {
		clear()
		pool.Close()
	})
	return db
}

func newDomainEnv(db *store.Postgres, list domainStore, suffix string) domainEnv {
	mail := &specMail{fakeMail: &fakeMail{
		messages: []mailbackend.Message{{ID: "m", Subject: "hello", From: "x@example.org"}},
		senders:  map[string][]string{},
	}}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	if db != nil {
		svc.SetDB(db)
	}
	if list != nil {
		svc.domainList = list
	}
	return domainEnv{svc: svc, mail: mail, suffix: suffix}
}

// agent returns a caller that holds the grants on *, and no other grant.
func (e domainEnv) agent(t *testing.T, name string, grants ...Permission) Caller {
	t.Helper()
	caller := Caller{Agent: name + e.suffix}
	for _, perm := range grants {
		if err := e.svc.Grant(operator, caller.Agent, provisionScope, perm); err != nil {
			t.Fatal(err)
		}
	}
	return caller
}

// create asks for one inbox. The backend answers with an id made of the local part and the domain.
func (e domainEnv) create(caller Caller, local, domain, key string) (Inbox, error) {
	id := "id-" + local + "-" + strings.ToLower(domain) + e.suffix
	e.mail.created = id
	inbox, err := e.svc.CreateInbox(context.Background(), caller, mailbackend.InboxSpec{Local: local, Domain: domain}, key)
	if err == nil {
		e.mail.senders[id] = []string{inbox.Address}
	}
	return inbox, err
}

func (e domainEnv) generate(caller Caller, prefix, domain, key string) (GenerateResult, error) {
	return e.svc.Generate(context.Background(), caller, GenerateRequest{Prefix: prefix, Domain: domain, Count: 2, Wait: true}, key)
}

// set adds a domain when open is nil, and opens or closes it otherwise.
func (e domainEnv) set(t *testing.T, name string, open *bool) Domain {
	t.Helper()
	domain, err := e.svc.SetDomain(context.Background(), operator, name, open)
	if err != nil {
		t.Fatalf("set domain %s: %v", name, err)
	}
	return domain
}

// backendCalls is how many inboxes the backend was asked to create, one at a time or in a batch.
func (e domainEnv) backendCalls() int {
	return e.mail.creates + len(e.mail.batches) + len(e.mail.specs)
}

func flag(open bool) *bool { return &open }

// domainAttempts are the three ways an agent creates inboxes: each grant on create, and generate.
var domainAttempts = []struct {
	name  string
	grant Permission
	try   func(e domainEnv, caller Caller, domain, key string) (string, error)
}{
	{"inbox:create", PermCreate, func(e domainEnv, caller Caller, domain, key string) (string, error) {
		inbox, err := e.create(caller, "hello", domain, key)
		return inbox.Address, err
	}},
	{"inbox:provision", PermProvision, func(e domainEnv, caller Caller, domain, key string) (string, error) {
		inbox, err := e.create(caller, "hello", domain, key)
		return inbox.Address, err
	}},
	{"generate", PermProvision, func(e domainEnv, caller Caller, domain, key string) (string, error) {
		got, err := e.generate(caller, "hello", domain, key)
		if err != nil {
			return "", err
		}
		return got.Inboxes[0].Address, nil
	}},
}

// An agent that may create inboxes gets one refusal for a domain the server does not have and
// for a domain that is operator-only, and the backend is not asked to create anything.
func TestAgentIsRefusedADomainThatIsNotOpen(t *testing.T) {
	for _, attempt := range domainAttempts {
		t.Run(attempt.name, func(t *testing.T) {
			domainBackends(t, func(t *testing.T, env domainEnv) {
				ada := env.agent(t, "ada", attempt.grant)

				_, unknown := attempt.try(env, ada, "second.example", "key-1")
				env.set(t, "second.example", nil)
				_, closed := attempt.try(env, ada, "second.example", "key-1")
				_, other := attempt.try(env, ada, "third.example", "key-2")

				for _, err := range []error{unknown, closed, other} {
					if !errors.Is(err, ErrForbidden) {
						t.Fatalf("err = %v, want ErrForbidden", err)
					}
				}
				if unknown.Error() != closed.Error() {
					t.Fatalf("a domain that is not listed answers %q, an operator-only one %q", unknown, closed)
				}
				if got := strings.ReplaceAll(other.Error(), "third.example", "second.example"); got != closed.Error() {
					t.Fatalf("another unknown domain answers %q, want %q", other, closed)
				}
				if n := env.backendCalls(); n != 0 {
					t.Fatalf("the backend was asked to create %d times for a refused domain", n)
				}

				// The refused requests reserved no key: the same key now names a request in the primary domain.
				if address, err := attempt.try(env, ada, "", "key-1"); err != nil || !strings.HasSuffix(address, "@example.com") {
					t.Fatalf("primary domain with the refused key: %q %v", address, err)
				}
			})
		})
	}
}

// Opening a domain lets each kind of create through, with the address in that domain.
func TestAgentCreatesInAnOpenDomain(t *testing.T) {
	for _, attempt := range domainAttempts {
		t.Run(attempt.name, func(t *testing.T) {
			domainBackends(t, func(t *testing.T, env domainEnv) {
				ada := env.agent(t, "ada", attempt.grant)
				env.set(t, "second.example", flag(true))

				address, err := attempt.try(env, ada, "Second.Example", "")
				if err != nil || !strings.HasPrefix(address, "hello") || !strings.HasSuffix(address, "@second.example") {
					t.Fatalf("address %q err %v", address, err)
				}
				for _, spec := range env.mail.specs {
					if spec.Domain != "second.example" {
						t.Fatalf("the backend got domain %q, want second.example", spec.Domain)
					}
				}
				if len(env.mail.specs) == 0 {
					t.Fatal("the backend was not asked to create an inbox")
				}
			})
		})
	}
}

func TestAgentOwnsTheInboxItCreatesInAnOpenDomain(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		ctx := context.Background()
		ada := env.agent(t, "ada", PermCreate)
		env.set(t, "second.example", flag(true))

		inbox, err := env.create(ada, "hello", "second.example", "")
		if err != nil || inbox.Address != "hello@second.example" {
			t.Fatalf("create %+v err %v", inbox, err)
		}
		held, _, err := env.svc.ListInboxes(ctx, ada, "example.com", mailbackend.Page{})
		if err != nil || len(held) != 1 || held[0].ID != inbox.ID || held[0].Address != "hello@second.example" {
			t.Fatalf("held %+v err %v", held, err)
		}
		owner := false
		for _, perm := range held[0].Permissions {
			owner = owner || perm == PermOwner
		}
		if !owner {
			t.Fatalf("permissions %v, want owner", held[0].Permissions)
		}

		// No domain, and the primary domain by name, are both the primary domain.
		plain, err := env.create(ada, "plain", "", "")
		if err != nil || plain.Address != "plain@example.com" {
			t.Fatalf("no domain: %+v err %v", plain, err)
		}
		named, err := env.create(ada, "named", "EXAMPLE.com", "")
		if err != nil || named.Address != "named@example.com" {
			t.Fatalf("primary by name: %+v err %v", named, err)
		}
		want := []string{"second.example", "", ""}
		for i, spec := range env.mail.specs {
			if spec.Domain != want[i] {
				t.Fatalf("spec %d has domain %q, want %q", i, spec.Domain, want[i])
			}
		}
	})
}

func TestAgentWithoutACreateGrantIsRefusedInEveryDomain(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		bob := env.agent(t, "bob")
		if err := env.svc.Grant(operator, bob.Agent, "some-inbox"+env.suffix, PermRead); err != nil {
			t.Fatal(err)
		}
		env.set(t, "second.example", flag(true))
		for _, domain := range []string{"second.example", "", "third.example"} {
			if _, err := env.create(bob, "hello", domain, ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("create in %q err = %v, want ErrForbidden", domain, err)
			}
			if _, err := env.generate(bob, "hello", domain, ""); !errors.Is(err, ErrForbidden) {
				t.Fatalf("generate in %q err = %v, want ErrForbidden", domain, err)
			}
		}
		if n := env.backendCalls(); n != 0 {
			t.Fatalf("the backend was asked to create %d times", n)
		}
	})
}

func TestOperatorCreatesInAnyAddedDomain(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		env.set(t, "second.example", nil)

		inbox, err := env.create(operator, "ops", "second.example", "")
		if err != nil || inbox.Address != "ops@second.example" {
			t.Fatalf("operator-only domain: %+v err %v", inbox, err)
		}
		made, err := env.generate(operator, "u", "second.example", "")
		if err != nil || len(made.Inboxes) != 2 || made.Inboxes[0].Address != "u00000@second.example" {
			t.Fatalf("generate in an operator-only domain: %+v err %v", made, err)
		}
		for _, spec := range env.mail.specs {
			if spec.Domain != "second.example" {
				t.Fatalf("the backend got domain %q", spec.Domain)
			}
		}

		before := env.backendCalls()
		if _, err := env.create(operator, "ops", "third.example", ""); !errors.Is(err, ErrInvalid) {
			t.Fatalf("a domain that was not added: err = %v, want ErrInvalid", err)
		}
		if _, err := env.generate(operator, "u", "third.example", ""); !errors.Is(err, ErrInvalid) {
			t.Fatalf("generate in a domain that was not added: err = %v, want ErrInvalid", err)
		}
		if env.backendCalls() != before {
			t.Fatal("the backend was called for a domain that was not added")
		}
	})
}

func TestDomainNamesAreChecked(t *testing.T) {
	env := newDomainEnv(nil, &memDomains{}, "")
	ctx := context.Background()
	ada := env.agent(t, "ada", PermCreate)
	bad := []string{
		"second", "second..example", ".second.example", "-second.example", "second-.example",
		"second.example/x", "sec ond.example", "hello@second.example", "192.0.2.1",
		strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 127) + "example",
	}
	for _, name := range bad {
		if _, err := env.svc.SetDomain(ctx, operator, name, flag(true)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("add %q err = %v, want ErrInvalid", name, err)
		}
		for _, caller := range []Caller{operator, ada} {
			if _, err := env.create(caller, "hello", name, ""); !errors.Is(err, ErrInvalid) {
				t.Fatalf("create in %q as %+v err = %v, want ErrInvalid", name, caller, err)
			}
		}
	}
	if _, err := env.svc.SetDomain(ctx, operator, " ", nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("add an empty name err = %v, want ErrInvalid", err)
	}
	if rows, _ := env.svc.domainList.ListDomains(ctx); len(rows) != 0 || env.backendCalls() != 0 {
		t.Fatalf("rows %+v backend calls %d, want none", rows, env.backendCalls())
	}
	got := env.set(t, " Second.Example ", nil)
	if got != (Domain{Name: "second.example"}) {
		t.Fatalf("added %+v", got)
	}
}

// A grant on one inbox in an operator-only domain lets the agent use that inbox. It does not
// let the agent create another inbox there.
func TestGrantOnAnInboxInAnOperatorOnlyDomainDoesNotAllowCreating(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		ctx := context.Background()
		ada := env.agent(t, "ada", PermCreate)
		env.set(t, "second.example", nil)
		inbox, err := env.create(operator, "ops", "second.example", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, perm := range []Permission{PermRead, PermSend} {
			if err := env.svc.Grant(operator, ada.Agent, inbox.ID, perm); err != nil {
				t.Fatal(err)
			}
		}
		if got, _, err := env.svc.List(ctx, ada, inbox.ID, mailbackend.Page{}); err != nil || len(got) != 1 {
			t.Fatalf("read the granted inbox: %+v err %v", got, err)
		}
		msg := mailbackend.Outbound{AccountID: inbox.ID, To: "x@example.org", Subject: "s", Body: "b"}
		if err := env.svc.Deliver(ctx, ada, msg, ""); err != nil || env.mail.last.From != "ops@second.example" {
			t.Fatalf("send from the granted inbox: from %q err %v", env.mail.last.From, err)
		}
		before := env.backendCalls()
		if _, err := env.create(ada, "another", "second.example", ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("create in the operator-only domain err = %v, want ErrForbidden", err)
		}
		if env.backendCalls() != before {
			t.Fatal("the backend was asked to create an inbox")
		}
	})
}

// Open and close apply to the next request on the same Service, and on another Service that
// shares the list. Closing leaves the inboxes that exist as they are.
func TestOpenAndCloseApplyToTheNextRequest(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		ctx := context.Background()
		ada := env.agent(t, "ada", PermCreate)

		if got := env.set(t, "second.example", nil); got.Open || got.Primary || got.Name != "second.example" {
			t.Fatalf("a new domain is %+v, want operator-only", got)
		}
		if _, err := env.create(ada, "early", "second.example", ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("before open err = %v, want ErrForbidden", err)
		}

		if got := env.set(t, "second.example", flag(true)); !got.Open {
			t.Fatalf("opened domain is %+v", got)
		}
		inbox, err := env.create(ada, "hello", "second.example", "")
		if err != nil || inbox.Address != "hello@second.example" {
			t.Fatalf("after open: %+v err %v", inbox, err)
		}
		// Adding a domain again does not close it.
		if got := env.set(t, "second.example", nil); !got.Open {
			t.Fatalf("added again, the domain is %+v, want open", got)
		}

		// Another inbaid reads the same list.
		other := New(env.mail)
		other.SetPrimaryDomain("example.com")
		other.db, other.domainList = env.svc.db, env.svc.domainList
		if other.db == nil {
			// Grants in memory belong to one Service. The domain list is what the two share.
			other.Allow(ada.Agent, provisionScope, PermCreate)
		}
		env.mail.created = "id-peer" + env.suffix
		peer, err := other.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "peer", Domain: "second.example"}, "")
		if err != nil || peer.Address != "peer@second.example" {
			t.Fatalf("another service after open: %+v err %v", peer, err)
		}

		if got := env.set(t, "second.example", flag(false)); got.Open {
			t.Fatalf("closed domain is %+v", got)
		}
		before := env.backendCalls()
		if _, err := env.create(ada, "late", "second.example", ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("after close err = %v, want ErrForbidden", err)
		}
		env.mail.created = "id-late" + env.suffix
		if _, err := other.CreateInbox(ctx, ada, mailbackend.InboxSpec{Local: "late", Domain: "second.example"}, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("another service after close err = %v, want ErrForbidden", err)
		}
		if env.backendCalls() != before {
			t.Fatal("the backend was asked to create an inbox in a closed domain")
		}

		// The inbox made while the domain was open still reads and sends.
		if got, _, err := env.svc.List(ctx, ada, inbox.ID, mailbackend.Page{}); err != nil || len(got) != 1 {
			t.Fatalf("read after close: %+v err %v", got, err)
		}
		msg := mailbackend.Outbound{AccountID: inbox.ID, To: "x@example.org", Subject: "s", Body: "b"}
		if err := env.svc.Deliver(ctx, ada, msg, ""); err != nil || env.mail.last.From != "hello@second.example" {
			t.Fatalf("send after close: from %q err %v", env.mail.last.From, err)
		}
		// The operator still creates there, and the agent still creates in the primary domain.
		if _, err := env.create(operator, "ops", "second.example", ""); err != nil {
			t.Fatalf("operator after close: %v", err)
		}
		if _, err := env.create(ada, "primary", "", ""); err != nil {
			t.Fatalf("primary domain after close: %v", err)
		}
	})
}

// The list is read for every create, so nothing a Service holds in memory decides it.
func TestTheDomainListIsReadOnEveryCreate(t *testing.T) {
	list := &memDomains{}
	env := newDomainEnv(nil, list, "")
	ada := env.agent(t, "ada", PermCreate)
	bob := env.agent(t, "bob", PermProvision)
	env.set(t, "second.example", flag(true))
	steps := []func() error{
		func() error { _, err := env.create(ada, "one", "second.example", ""); return err },
		func() error { _, err := env.create(ada, "two", "", ""); return err },
		func() error { _, err := env.create(bob, "three", "second.example", ""); return err },
		func() error { _, err := env.generate(bob, "u", "second.example", ""); return err },
		func() error { _, err := env.create(operator, "four", "second.example", ""); return err },
	}
	for i, step := range steps {
		before := list.reads
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if list.reads != before+1 {
			t.Fatalf("step %d read the list %d times, want 1", i, list.reads-before)
		}
	}
}

func TestOnlyAnOperatorChangesOrReadsTheDomainList(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		ctx := context.Background()
		ada := env.agent(t, "ada", PermCreate, PermProvision)
		env.set(t, "second.example", nil)

		for _, open := range []*bool{nil, flag(true), flag(false)} {
			for _, name := range []string{"second.example", "third.example", "example.com", "not a name"} {
				if _, err := env.svc.SetDomain(ctx, ada, name, open); !errors.Is(err, ErrForbidden) {
					t.Fatalf("agent sets %s: err = %v, want ErrForbidden", name, err)
				}
			}
		}
		if _, err := env.svc.SetDomain(ctx, Caller{}, "third.example", flag(true)); !errors.Is(err, ErrForbidden) {
			t.Fatalf("no caller: err = %v, want ErrForbidden", err)
		}
		if list, err := env.svc.ListDomains(ctx, ada); !errors.Is(err, ErrForbidden) || list != nil {
			t.Fatalf("agent lists: %+v err %v, want ErrForbidden", list, err)
		}

		got, err := env.svc.ListDomains(ctx, operator)
		want := []Domain{{Name: "example.com", Open: true, Primary: true}, {Name: "second.example"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("list %+v err %v, want %+v", got, err, want)
		}

		env.set(t, "alpha.example", flag(true))
		env.set(t, "second.example", flag(true))
		env.set(t, "second.example", flag(false))
		got, err = env.svc.ListDomains(ctx, operator)
		want = []Domain{{Name: "example.com", Open: true, Primary: true}, {Name: "alpha.example", Open: true}, {Name: "second.example"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("list %+v err %v, want %+v", got, err, want)
		}
	})
}

func TestDomainChangesAreAudited(t *testing.T) {
	env := newDomainEnv(nil, &memDomains{}, "")
	env.set(t, "second.example", nil)
	env.set(t, "second.example", flag(true))
	env.set(t, "second.example", flag(false))
	rows, _, err := env.svc.Audit(context.Background(), operator, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, row.Actor+" "+row.Action+" "+row.Target)
	}
	want := []string{
		"operator domain.add second.example",
		"operator domain.set second.example open",
		"operator domain.set second.example operator-only",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audit %q, want %q", got, want)
	}
}

func TestWhoAmIListsTheDomainsTheCallerMayCreateIn(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		ctx := context.Background()
		env.set(t, "second.example", flag(true))
		env.set(t, "third.example", nil)
		domains := func(caller Caller) []string {
			t.Helper()
			me, err := env.svc.WhoAmI(ctx, caller)
			if err != nil {
				t.Fatal(err)
			}
			return me.Domains
		}
		open := []string{"example.com", "second.example"}
		for _, perm := range []Permission{PermCreate, PermProvision} {
			caller := env.agent(t, "agent-"+strings.TrimPrefix(string(perm), "inbox:"), perm)
			if got := domains(caller); !reflect.DeepEqual(got, open) {
				t.Fatalf("%s sees %q, want %q", perm, got, open)
			}
		}
		reader := env.agent(t, "reader")
		if err := env.svc.Grant(operator, reader.Agent, "some-inbox"+env.suffix, PermRead); err != nil {
			t.Fatal(err)
		}
		if got := domains(reader); got == nil || len(got) != 0 {
			t.Fatalf("an agent that may not create sees %#v, want an empty list", got)
		}
		if got, want := domains(operator), []string{"example.com", "second.example", "third.example"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("operator sees %q, want %q", got, want)
		}

		env.set(t, "second.example", flag(false))
		env.set(t, "example.com", flag(false))
		ada := env.agent(t, "ada", PermCreate)
		if got := domains(ada); got == nil || len(got) != 0 {
			t.Fatalf("with every domain closed an agent sees %#v, want an empty list", got)
		}
	})
}

// A row for the primary domain closes it to agents. Without a row it is open.
func TestThePrimaryDomainCanBeClosed(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		ada := env.agent(t, "ada", PermCreate)
		bob := env.agent(t, "bob", PermProvision)
		if got := env.set(t, "example.com", nil); !got.Open || !got.Primary {
			t.Fatalf("the primary domain is %+v, want open", got)
		}
		first, err := env.create(ada, "first", "", "")
		if err != nil {
			t.Fatal(err)
		}

		if got := env.set(t, "example.com", flag(false)); got.Open || !got.Primary {
			t.Fatalf("closed primary domain is %+v", got)
		}
		before := env.backendCalls()
		_, unnamed := env.create(ada, "second", "", "")
		_, named := env.create(ada, "second", "example.com", "")
		_, generated := env.generate(bob, "u", "", "")
		for _, err := range []error{unnamed, named, generated} {
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("closed primary domain err = %v, want forbidden", err)
			}
		}
		// A caller that typed no domain is not told the name of the primary domain.
		for _, err := range []error{unnamed, generated} {
			if strings.Contains(err.Error(), "example.com") || err.Error() != unnamed.Error() {
				t.Fatalf("closed primary domain err = %q, want one text with no domain name", err)
			}
		}
		// A caller that typed the name gets the same text as for any other name it may not use.
		_, other := env.create(ada, "second", "nowhere.example", "")
		if other == nil || named.Error() != strings.Replace(other.Error(), "nowhere.example", "example.com", 1) {
			t.Fatalf("named closed primary err = %v, other name err = %v, want the same text", named, other)
		}
		if env.backendCalls() != before {
			t.Fatal("the backend was asked to create an inbox in the closed primary domain")
		}
		if _, _, err := env.svc.List(context.Background(), ada, first.ID, mailbackend.Page{}); err != nil {
			t.Fatalf("read an inbox made before the close: %v", err)
		}
		if _, err := env.create(operator, "ops", "", ""); err != nil {
			t.Fatalf("operator in the closed primary domain: %v", err)
		}

		env.set(t, "example.com", flag(true))
		if _, err := env.create(ada, "third", "", ""); err != nil {
			t.Fatalf("after the primary domain is opened again: %v", err)
		}
	})
}

// Without a database there is no list: the primary domain is the only domain.
func TestWithoutADatabaseOnlyThePrimaryDomainIsServed(t *testing.T) {
	env := newDomainEnv(nil, nil, "")
	ctx := context.Background()
	ada := env.agent(t, "ada", PermCreate)
	for _, open := range []*bool{nil, flag(true)} {
		if _, err := env.svc.SetDomain(ctx, operator, "second.example", open); !errors.Is(err, ErrDomainsUnavailable) {
			t.Fatalf("set err = %v, want ErrDomainsUnavailable", err)
		}
	}
	if _, err := env.svc.ListDomains(ctx, operator); !errors.Is(err, ErrDomainsUnavailable) {
		t.Fatalf("list err = %v, want ErrDomainsUnavailable", err)
	}
	if _, err := env.svc.SetDomain(ctx, ada, "second.example", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent set err = %v, want ErrForbidden", err)
	}
	if _, err := env.create(ada, "hello", "second.example", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent create err = %v, want ErrForbidden", err)
	}
	if _, err := env.create(operator, "hello", "second.example", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("operator create err = %v, want ErrInvalid", err)
	}
	if env.backendCalls() != 0 {
		t.Fatal("the backend was asked to create an inbox")
	}
	if inbox, err := env.create(ada, "hello", "", ""); err != nil || inbox.Address != "hello@example.com" {
		t.Fatalf("primary domain: %+v err %v", inbox, err)
	}
	for _, caller := range []Caller{ada, operator} {
		if me, err := env.svc.WhoAmI(ctx, caller); err != nil || !reflect.DeepEqual(me.Domains, []string{"example.com"}) {
			t.Fatalf("whoami %+v err %v", me, err)
		}
	}
}

func TestReservedNamesAreRefusedInEveryDomain(t *testing.T) {
	env := newDomainEnv(nil, &memDomains{}, "")
	env.svc.ReserveAccounts([]string{"inbai-service"}, nil)
	env.set(t, "second.example", flag(true))
	ada := env.agent(t, "ada", PermCreate)
	bob := env.agent(t, "bob", PermProvision)
	for _, caller := range []Caller{operator, ada, bob} {
		for _, domain := range []string{"", "second.example"} {
			if _, err := env.create(caller, "inbai-service", domain, ""); !errors.Is(err, ErrConflict) {
				t.Fatalf("%+v creates the reserved name in %q: err = %v, want ErrConflict", caller, domain, err)
			}
		}
	}
	if env.backendCalls() != 0 {
		t.Fatal("the backend was asked to create a reserved name")
	}
}

// A generate key an older server stored has no domain. Its inboxes are in the primary domain,
// so the same key with another domain is a different request.
func TestGenerateKeyStoredBeforeDomainsIsForThePrimaryDomain(t *testing.T) {
	domainBackends(t, func(t *testing.T, env domainEnv) {
		if env.svc.db == nil {
			t.Skip("keys held in memory do not outlive the process")
		}
		ctx := context.Background()
		env.set(t, "second.example", nil)
		key := "old" + env.suffix
		stored := `{"Inboxes":[{"id":"old-0","address":"u00000@example.com"}],"Existing":["u00001@example.com"],"JobID":""}`
		if err := env.svc.db.SaveIdempotency(ctx, "generate", "operator\nu\n2\n"+key, stored); err != nil {
			t.Fatal(err)
		}
		before := env.backendCalls()
		if got, err := env.generate(operator, "u", "second.example", key); !errors.Is(err, ErrKeyReused) {
			t.Fatalf("old key with another domain %+v err = %v, want ErrKeyReused", got, err)
		}
		got, err := env.generate(operator, "u", "", key)
		if err != nil || len(got.Inboxes) != 1 || got.Inboxes[0].ID != "old-0" {
			t.Fatalf("old key in the primary domain %+v err = %v", got, err)
		}
		if env.backendCalls() != before {
			t.Fatal("the backend was asked to create inboxes for a stored key")
		}
	})
}
