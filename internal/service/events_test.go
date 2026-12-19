// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/events"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

func TestEventsWithoutAGrantDoNotReadTheLog(t *testing.T) {
	log := &countingLog{Log: &store.Memory{}}
	svc := New(&eventMail{})
	svc.SetFeed(events.New(log))
	if _, err := svc.Events(context.Background(), Caller{Agent: "ada"}, "inbox-b", 0, 0); !errors.Is(err, ErrForbidden) || log.since != 0 {
		t.Fatalf("err %v reads %d", err, log.since)
	}
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	if err := log.Put(context.Background(), "inbox-a", "", "s1", []store.Record{{MessageID: "m", Kind: "created"}}); err != nil {
		t.Fatal(err)
	}
	records, err := svc.Events(context.Background(), Caller{Agent: "ada"}, "inbox-a", 0, 0)
	if err != nil || len(records) != 1 || records[0].MessageID != "m" || log.since != 1 {
		t.Fatalf("records %+v err %v reads %d", records, err, log.since)
	}
}

func TestEventHeadWithoutAGrantDoesNotReadTheLog(t *testing.T) {
	log := &countingLog{Log: &store.Memory{}}
	svc := New(&eventMail{})
	svc.SetFeed(events.New(log))
	if err := log.Put(context.Background(), "inbox-a", "", "s1", []store.Record{{MessageID: "m1", Kind: "created"}, {MessageID: "m2", Kind: "created"}}); err != nil {
		t.Fatal(err)
	}
	if err := log.Put(context.Background(), "inbox-b", "", "s1", []store.Record{{MessageID: "m3", Kind: "created"}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EventHead(context.Background(), Caller{Agent: "ada"}, "inbox-b"); !errors.Is(err, ErrForbidden) || log.heads != 0 {
		t.Fatalf("err %v heads %d", err, log.heads)
	}
	head, err := svc.EventHead(context.Background(), Caller{Agent: "ada"}, "inbox-a")
	if err != nil || head != 2 || log.heads != 1 {
		t.Fatalf("head %d err %v heads %d", head, err, log.heads)
	}
	if _, err := New(&eventMail{}).EventHead(context.Background(), Caller{Operator: true}, "inbox-a"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no feed %v", err)
	}
}

func TestIngestHintAppendsAChange(t *testing.T) {
	log := &store.Memory{}
	feed := events.New(log)
	svc := New(&eventMail{state: "s0", next: mailbackend.Delta{State: "s1", Created: []string{"m"}}})
	svc.SetFeed(feed)
	if err := svc.BindInbox(context.Background(), "inbox-a", "ada@example.com"); err != nil {
		t.Fatal(err)
	}
	synced, err := svc.Ingest(context.Background(), []string{"ada@example.com"})
	if err != nil || synced != 1 {
		t.Fatalf("synced %d err %v", synced, err)
	}
	records, err := feed.Since(context.Background(), "inbox-a", 0, 10)
	if err != nil || len(records) != 1 || records[0].MessageID != "m" {
		t.Fatalf("records %+v err %v", records, err)
	}
	restarted := events.New(log)
	again, err := restarted.Since(context.Background(), "inbox-a", 0, 10)
	if err != nil || len(again) != 1 {
		t.Fatalf("after restart %+v err %v", again, err)
	}
}

func TestWebhookRequiresAReadGrant(t *testing.T) {
	svc := New(&eventMail{})
	svc.SetFeed(events.New(&store.Memory{}))
	if _, _, err := svc.SubscribeWebhook(context.Background(), Caller{Agent: "ada"}, "inbox-a", "http://127.0.0.1/hook"); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
}

func TestWebhookRefusesInternalURLs(t *testing.T) {
	svc := New(&eventMail{})
	svc.SetFeed(events.New(&store.Memory{}))
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"http://127.0.0.1/hook",
		"https://127.0.0.1/hook",
		"https://169.254.169.254/latest",
		"https://10.0.0.2:5432/",
		"https://[::1]/hook",
		"https://agent.example@127.0.0.1/hook",
		"http://agent.example/hook",
	} {
		if _, _, err := svc.SubscribeWebhook(context.Background(), Caller{Agent: "ada"}, "inbox-a", raw); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", raw, err)
		}
	}
}

func TestWebhookAllowPrivateIsAnOperatorSetting(t *testing.T) {
	feed := events.New(&store.Memory{})
	svc := New(&eventMail{})
	svc.SetFeed(feed)
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	feed.SetAllowPrivate(true)
	if _, _, err := svc.SubscribeWebhook(context.Background(), Caller{Agent: "ada"}, "inbox-a", "http://127.0.0.1:9000/hook"); err != nil {
		t.Fatal(err)
	}
}

type countingLog struct {
	store.Log
	since int
	heads int
}

func (c *countingLog) Head(ctx context.Context, inbox string) (int64, error) {
	c.heads++
	return c.Log.Head(ctx, inbox)
}

func (c *countingLog) Since(ctx context.Context, inbox string, after int64, limit int) ([]store.Record, error) {
	c.since++
	return c.Log.Since(ctx, inbox, after, limit)
}

type eventMail struct {
	state string
	next  mailbackend.Delta
}

func (eventMail) CreateInbox(context.Context, mailbackend.InboxSpec) (string, error) {
	return "", nil
}
func (eventMail) CreateInboxes(context.Context, []mailbackend.InboxSpec) ([]string, error) {
	return nil, nil
}
func (eventMail) Deliver(context.Context, mailbackend.Outbound) error { return nil }
func (eventMail) SenderAddresses(_ context.Context, account string) ([]string, error) {
	return []string{account + "@example.com"}, nil
}
func (eventMail) List(context.Context, string, mailbackend.Page) ([]mailbackend.Message, string, error) {
	return nil, "", nil
}
func (eventMail) Search(context.Context, string, string, mailbackend.Page) ([]mailbackend.Message, string, error) {
	return nil, "", nil
}
func (eventMail) Get(context.Context, string, string) (mailbackend.Message, error) {
	return mailbackend.Message{}, nil
}
func (eventMail) Delete(context.Context, string, string) error { return nil }
func (eventMail) ListInboxes(context.Context, mailbackend.Page) ([]mailbackend.Account, string, error) {
	return nil, "", nil
}
func (eventMail) DeleteInbox(context.Context, string) error { return nil }
func (eventMail) Download(context.Context, string, string) ([]byte, error) {
	return nil, nil
}
func (m *eventMail) MailState(context.Context, string) (string, error) {
	return m.state, nil
}
func (m *eventMail) MailChanges(_ context.Context, _, since string) (mailbackend.Delta, error) {
	if since == m.state {
		return m.next, nil
	}
	return mailbackend.Delta{State: since}, nil
}

func TestEventsWaitUntilTheDeadline(t *testing.T) {
	svc := New(&eventMail{})
	svc.SetFeed(events.New(&store.Memory{}))
	svc.Allow("ada", "inbox-a", PermRead)
	start := time.Now()
	records, err := svc.Events(context.Background(), Caller{Agent: "ada"}, "inbox-a", 0, 30*time.Millisecond)
	if err != nil || len(records) != 0 || time.Since(start) < 20*time.Millisecond {
		t.Fatalf("wait %v %+v after %s", err, records, time.Since(start))
	}
}

func TestHardBounceSuppressesTheRecipient(t *testing.T) {
	log := &store.Memory{}
	mail := &fakeMail{}
	svc := New(mail)
	svc.SetQuota(1, 500)
	svc.SetFeed(events.New(log))
	_, suppressed, err := svc.Observe(context.Background(), []Notice{
		{Type: "delivery.dsn-temp-fail", To: []string{"soft@example.com"}, Details: "451 try later"},
		{Type: "delivery.failed", To: []string{"soft@example.com"}},
		{Type: "delivery.dsn-perm-fail", To: []string{"Bad@example.com"}, Details: "550 user unknown"},
	})
	if err != nil || suppressed != 1 {
		t.Fatalf("suppressed %d err %v", suppressed, err)
	}
	err = svc.Deliver(context.Background(), Caller{Operator: true}, mailbackend.Outbound{AccountID: "a", From: "a@example.com", To: "bad@example.com", Subject: "hi"}, "")
	if !errors.Is(err, ErrSuppressed) || mail.sent != 0 {
		t.Fatalf("send %v sent %d", err, mail.sent)
	}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, mailbackend.Outbound{AccountID: "a", From: "a@example.com", To: "soft@example.com", Subject: "hi"}, ""); err != nil || mail.sent != 1 {
		t.Fatalf("soft send %v sent %d", err, mail.sent)
	}
	restarted := New(&fakeMail{})
	restarted.SetFeed(events.New(log))
	err = restarted.Deliver(context.Background(), Caller{Operator: true}, mailbackend.Outbound{AccountID: "a", From: "a@example.com", To: "bad@example.com", Subject: "again"}, "")
	if !errors.Is(err, ErrSuppressed) {
		t.Fatalf("after restart %v", err)
	}
}
