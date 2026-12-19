// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/events"
	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

func TestAgentCannotGrantItself(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "secret"}}}
	svc := New(mail)
	if err := svc.Grant(Caller{Agent: "ada"}, "ada", "inbox-a", PermRead); !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{}); !errors.Is(err, ErrForbidden) || mail.listed {
		t.Fatalf("list err %v listed %v", err, mail.listed)
	}
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{}); err != nil || !mail.listed {
		t.Fatalf("granted list err %v listed %v", err, mail.listed)
	}
}

func TestAgentWithoutAGrantCannotRead(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "secret"}}}
	svc := New(mail)
	_, _, err := svc.List(context.Background(), Caller{Agent: "eve"}, "inbox-a", mailbackend.Page{})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if mail.listed {
		t.Fatal("the mail backend was called without a grant")
	}
}

func TestReadGrantAllowsOnlyThatInbox(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "hello"}}}
	svc := New(mail)
	svc.Allow("ada", "inbox-a", PermRead)
	got, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{})
	if err != nil || len(got) != 1 {
		t.Fatalf("list %+v %v", got, err)
	}
	if _, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-b", mailbackend.Page{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("other inbox err = %v", err)
	}
	if err := svc.Deliver(context.Background(), Caller{Agent: "ada"}, mailbackend.Outbound{AccountID: "inbox-a"}, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("send without send grant err = %v", err)
	}
}

func TestAllowlistIsASignalOnTheMessage(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", From: "Ada <ada@example.com>", Text: "hi"}}}
	svc := New(mail)
	svc.Allow("ada", "inbox-a", PermRead)
	if err := svc.SetAllowlist(context.Background(), Caller{Agent: "ada"}, "inbox-a", []string{"ada@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read grant set err %v", err)
	}
	svc.Allow("ada", "inbox-b", PermManage)
	if err := svc.SetAllowlist(context.Background(), Caller{Agent: "ada"}, "inbox-a", []string{"ada@example.com"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("other inbox set err %v", err)
	}
	if err := svc.SetAllowlist(context.Background(), Caller{Operator: true}, "inbox-a", []string{"not an address"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad sender err %v", err)
	}
	if err := svc.SetAllowlist(context.Background(), Caller{Operator: true}, "inbox-a", []string{"Example.com"}); err != nil {
		t.Fatal(err)
	}
	msg, err := svc.Get(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m")
	if err != nil || msg.SenderAllowed == nil || !*msg.SenderAllowed {
		t.Fatalf("match %+v err %v", msg.SenderAllowed, err)
	}
	mail.messages[0].From = "other@elsewhere.test"
	msg, err = svc.Get(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m")
	if err != nil || msg.SenderAllowed == nil || *msg.SenderAllowed {
		t.Fatalf("miss %+v err %v", msg.SenderAllowed, err)
	}
	list, set, err := svc.Allowlist(context.Background(), Caller{Agent: "ada"}, "inbox-a")
	if err != nil || !set || len(list) != 1 || list[0] != "example.com" {
		t.Fatalf("list %+v set %v err %v", list, set, err)
	}
	if _, _, err := svc.Allowlist(context.Background(), Caller{Agent: "bea"}, "inbox-a"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger read err %v", err)
	}
	if err := svc.SetAllowlist(context.Background(), Caller{Operator: true}, "inbox-a", nil); err != nil {
		t.Fatal(err)
	}
	msg, err = svc.Get(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m")
	if err != nil || msg.SenderAllowed != nil {
		t.Fatalf("cleared %+v err %v", msg.SenderAllowed, err)
	}
}

func TestOperatorCanCreateAnInbox(t *testing.T) {
	mail := &fakeMail{created: "id-1"}
	svc := New(mail)
	id, err := svc.CreateInbox(context.Background(), Caller{Operator: true}, mailbackend.InboxSpec{Local: "alice"}, "")
	if err != nil || id.ID != "id-1" {
		t.Fatalf("create %s %v", id.ID, err)
	}
	if _, err := svc.CreateInbox(context.Background(), Caller{Agent: "ada"}, mailbackend.InboxSpec{Local: "bob"}, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent create err = %v", err)
	}
}

func TestProvisionGrantCreatesAnInbox(t *testing.T) {
	mail := &fakeMail{created: "id-2"}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	svc.Allow("ada", "inbox-a", PermRead)
	if _, err := svc.CreateInbox(context.Background(), Caller{Agent: "ada"}, mailbackend.InboxSpec{Local: "bob"}, ""); !errors.Is(err, ErrForbidden) || mail.creates != 0 {
		t.Fatalf("read grant created err %v calls %d", err, mail.creates)
	}
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermProvision); !errors.Is(err, ErrInvalid) {
		t.Fatalf("scope err %v", err)
	}
	if err := svc.Grant(Caller{Operator: true}, "ada", "*", PermProvision); err != nil {
		t.Fatal(err)
	}
	id, err := svc.CreateInbox(context.Background(), Caller{Agent: "ada"}, mailbackend.InboxSpec{Local: "ada"}, "")
	if err != nil || id.ID != "id-2" || mail.creates != 1 {
		t.Fatalf("create %s calls %d err %v", id.ID, mail.creates, err)
	}
	if _, err := svc.Get(context.Background(), Caller{Agent: "ada"}, "inbox-b", "m"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("provision read err %v", err)
	}
	got, err := svc.Generate(context.Background(), Caller{Agent: "ada"}, GenerateRequest{
		Prefix: "p", Domain: "example.com", Count: 1, Wait: true,
	}, "")
	if err != nil || len(got.Inboxes) != 1 || got.Inboxes[0].Address != "p00000@example.com" {
		t.Fatalf("generate %+v err %v", got, err)
	}
}

func TestSendQuotaAndIdempotency(t *testing.T) {
	mail := &fakeMail{}
	svc := New(mail)
	svc.inboxDaily = 1
	svc.domainDaily = 2
	msg := mailbackend.Outbound{AccountID: "inbox-a", To: "b@example.com", Subject: "hi"}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, msg, "key-1"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, msg, "key-1"); err != nil {
		t.Fatal(err)
	}
	if mail.sent != 1 {
		t.Fatalf("backend sends = %d", mail.sent)
	}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, msg, "key-2"); !errors.Is(err, ErrQuota) {
		t.Fatalf("quota err = %v", err)
	}
	if mail.sent != 1 {
		t.Fatalf("quota still called the backend, sends = %d", mail.sent)
	}
}

func TestWorkspaceQuotaAndRecipientDomainRateLimit(t *testing.T) {
	mail := &fakeMail{}
	svc := New(mail)
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	svc.SetSendLimits(10, 10, 3, 2)

	// Two sends to target.test succeed; third in same minute hits recipient-domain rate limit.
	mail.senders = map[string][]string{"inbox-a": {"a@dom1.test"}, "inbox-b": {"b@dom2.test"}, "inbox-c": {"c@dom3.test"}}
	m1 := mailbackend.Outbound{AccountID: "inbox-a", From: "a@dom1.test", To: "u1@target.test", Subject: "1"}
	m2 := mailbackend.Outbound{AccountID: "inbox-b", From: "b@dom2.test", To: "u2@target.test", Subject: "2"}
	m3 := mailbackend.Outbound{AccountID: "inbox-c", From: "c@dom3.test", To: "u3@target.test", Subject: "3"}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, m1, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, m2, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, m3, ""); !errors.Is(err, ErrQuota) {
		t.Fatalf("recipient rate limit err = %v", err)
	}

	// A different recipient domain still works in the same minute, consuming the 3rd workspace send.
	mOther := mailbackend.Outbound{AccountID: "inbox-c", From: "c@dom3.test", To: "u@other.test", Subject: "other"}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, mOther, ""); err != nil {
		t.Fatal(err)
	}

	// Advancing to the next minute clears recipient rate limit, but workspace daily quota (3) still blocks.
	now = now.Add(time.Minute)
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, m3, ""); !errors.Is(err, ErrQuota) {
		t.Fatalf("workspace daily quota err = %v", err)
	}
	if mail.sent != 3 {
		t.Fatalf("backend sends = %d, want 3", mail.sent)
	}
}

func TestFailedSendDoesNotConsumeQuota(t *testing.T) {
	mail := &fakeMail{sendErr: errors.New("down")}
	svc := New(mail)
	svc.inboxDaily = 1
	msg := mailbackend.Outbound{AccountID: "inbox-a", To: "b@example.com"}
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, msg, ""); err == nil {
		t.Fatal("expected send error")
	}
	mail.sendErr = nil
	if err := svc.Deliver(context.Background(), Caller{Operator: true}, msg, ""); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateRequiresAnOperatorAndBatches(t *testing.T) {
	mail := &fakeMail{}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	_, err := svc.Generate(context.Background(), Caller{Agent: "ada"}, GenerateRequest{
		Prefix: "u", Domain: "example.com", Count: 2, Wait: true,
	}, "")
	if !errors.Is(err, ErrForbidden) || len(mail.batches) != 0 {
		t.Fatalf("err %v batches %v", err, mail.batches)
	}
	got, err := svc.Generate(context.Background(), Caller{Operator: true}, GenerateRequest{
		Prefix: "u", Domain: "example.com", Count: 2, Wait: true,
	}, "gen-1")
	if err != nil || len(got.Inboxes) != 2 || got.Inboxes[0].Address != "u00000@example.com" {
		t.Fatalf("generate %+v %v", got, err)
	}
	again, err := svc.Generate(context.Background(), Caller{Operator: true}, GenerateRequest{
		Prefix: "u", Domain: "example.com", Count: 2, Wait: true,
	}, "gen-1")
	if err != nil || again.Inboxes[0].ID != got.Inboxes[0].ID || len(mail.batches) != 1 {
		t.Fatalf("replay %+v batches %v err %v", again, mail.batches, err)
	}
}

func TestGenerateAboveTheLimitReturnsAJob(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	mail := &fakeMail{started: started, release: release}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	svc.SetSyncLimit(1)
	got, err := svc.Generate(context.Background(), Caller{Operator: true}, GenerateRequest{
		Prefix: "u", Domain: "example.com", Count: 2,
	}, "")
	if err != nil || got.JobID == "" {
		t.Fatalf("job %+v %v", got, err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("job did not start")
	}
	job, err := svc.Job(context.Background(), Caller{Operator: true}, got.JobID)
	if err != nil || job.Status != "running" {
		t.Fatalf("running %+v %v", job, err)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		job, err = svc.Job(context.Background(), Caller{Operator: true}, got.JobID)
		if err == nil && job.Status == "done" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != "done" || job.Created != 2 {
		t.Fatalf("finished %+v", job)
	}
}

func TestOnlyTheStartingAgentOrAnOperatorReadsAJob(t *testing.T) {
	ctx := context.Background()
	operator := Caller{Operator: true}
	svc := New(&fakeMail{})
	svc.SetPrimaryDomain("example.com")
	svc.SetSyncLimit(1)
	svc.Allow("ada", "*", PermProvision)
	svc.Allow("bob", "*", PermProvision)
	svc.Allow("eve", "inbox-a", PermRead)

	started, err := svc.Generate(ctx, Caller{Agent: "ada"}, GenerateRequest{
		Prefix: "a", Domain: "example.com", Count: 2,
	}, "")
	if err != nil || started.JobID == "" {
		t.Fatalf("agent job %+v %v", started, err)
	}
	waitForJob(t, svc, started.JobID)
	adaJob := started.JobID
	started, err = svc.Generate(ctx, operator, GenerateRequest{
		Prefix: "o", Domain: "example.com", Count: 2,
	}, "")
	if err != nil || started.JobID == "" {
		t.Fatalf("operator job %+v %v", started, err)
	}
	waitForJob(t, svc, started.JobID)
	operatorJob := started.JobID

	for _, id := range []string{adaJob, operatorJob} {
		if job, err := svc.Job(ctx, operator, id); err != nil || job.ID != id || len(job.Inboxes) != 2 {
			t.Fatalf("operator read %s: %+v %v", id, job, err)
		}
	}
	job, err := svc.Job(ctx, Caller{Agent: "ada"}, adaJob)
	if err != nil || job.ID != adaJob || len(job.Inboxes) != 2 || job.Inboxes[0].Address != "a00000@example.com" {
		t.Fatalf("starting agent read %+v %v", job, err)
	}
	denied := []struct {
		name   string
		caller Caller
		id     string
	}{
		{"other provisioning agent", Caller{Agent: "bob"}, adaJob},
		{"agent with a read grant only", Caller{Agent: "eve"}, adaJob},
		{"agent with no grants", Caller{Agent: "mallory"}, adaJob},
		{"caller with no name", Caller{}, adaJob},
		{"agent reading an operator job", Caller{Agent: "ada"}, operatorJob},
	}
	for _, tc := range denied {
		job, err := svc.Job(ctx, tc.caller, tc.id)
		if !errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) || job.ID != "" || job.Inboxes != nil {
			t.Fatalf("%s: job %+v err %v, want not found", tc.name, job, err)
		}
	}
	if _, err := svc.Job(ctx, Caller{Agent: "ada"}, "no-such-job"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id err %v", err)
	}

	if err := svc.Revoke(operator, "ada", "*", PermProvision); err != nil {
		t.Fatal(err)
	}
	if job, err := svc.Job(ctx, Caller{Agent: "ada"}, adaJob); !errors.Is(err, ErrNotFound) || job.ID != "" {
		t.Fatalf("revoked agent read %+v %v, want not found", job, err)
	}
	if _, err := svc.Job(ctx, operator, adaJob); err != nil {
		t.Fatalf("operator read after revoke %v", err)
	}
}

func waitForJob(t *testing.T, svc *Service, id string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		job, err := svc.Job(context.Background(), Caller{Operator: true}, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status != "running" {
			if job.Status != "done" {
				t.Fatalf("job %+v", job)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
}

func TestReplyAndDeleteUseTheirOwnGrants(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{
		ID: "m", Subject: "hello", MessageID: []string{"<a@example.com>"}, From: "b@example.com",
	}}}
	svc := New(mail)
	svc.Allow("ada", "inbox-a", PermRead)
	if _, _, err := svc.Search(context.Background(), Caller{Agent: "ada"}, "inbox-b", "hello", mailbackend.Page{}); !errors.Is(err, ErrForbidden) || mail.listed {
		t.Fatalf("search err %v listed %v", err, mail.listed)
	}
	if err := svc.Delete(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m"); !errors.Is(err, ErrForbidden) || mail.deleted {
		t.Fatalf("delete err %v deleted %v", err, mail.deleted)
	}
	reply := mailbackend.Outbound{To: "b@example.com"}
	if err := svc.Reply(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m", reply, ""); !errors.Is(err, ErrForbidden) || mail.got {
		t.Fatalf("reply err %v got %v", err, mail.got)
	}
	svc.Allow("ada", "inbox-a", PermReply)
	if err := svc.Reply(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m", reply, ""); err != nil {
		t.Fatal(err)
	}
	if mail.last.Subject != "Re: hello" || len(mail.last.InReplyTo) != 1 || mail.last.InReplyTo[0] != "<a@example.com>" {
		t.Fatalf("reply %+v", mail.last)
	}
	svc.Allow("ada", "inbox-a", PermDelete)
	if err := svc.Delete(context.Background(), Caller{Agent: "ada"}, "inbox-b", "m"); !errors.Is(err, ErrForbidden) || mail.deleted {
		t.Fatalf("other inbox err %v deleted %v", err, mail.deleted)
	}
	if err := svc.Delete(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m"); err != nil || !mail.deleted {
		t.Fatalf("delete err %v deleted %v", err, mail.deleted)
	}
}

func TestInboxDirectoryIsOperatorOnly(t *testing.T) {
	mail := &fakeMail{}
	svc := New(mail)
	// An agent never reads the mail server's directory. It gets only the inboxes it holds a grant on.
	if got, _, err := svc.ListInboxes(context.Background(), Caller{Agent: "ada"}, "example.com", mailbackend.Page{}); err != nil || len(got) != 0 || mail.dir {
		t.Fatalf("list %+v err %v called %v", got, err, mail.dir)
	}
	if err := svc.DeleteInbox(context.Background(), Caller{Agent: "ada"}, "alice-id"); !errors.Is(err, ErrForbidden) || mail.dir {
		t.Fatalf("delete err %v called %v", err, mail.dir)
	}
	got, _, err := svc.ListInboxes(context.Background(), Caller{Operator: true}, "example.com", mailbackend.Page{})
	if err != nil || len(got) != 1 || got[0].Address != "alice@example.com" || !mail.dir {
		t.Fatalf("list %+v err %v", got, err)
	}
}

func TestDeleteInboxRemovesItsCursor(t *testing.T) {
	ctx := context.Background()
	log := &store.Memory{}
	feed := events.New(log)
	for _, inbox := range []string{"alice-id", "bob-id"} {
		if err := feed.Remember(ctx, inbox, inbox+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	mail := &fakeMail{}
	svc := New(mail)
	svc.SetFeed(feed)
	svc.Allow("ada", "alice-id", PermManage)
	if err := svc.DeleteInbox(ctx, Caller{Agent: "ada"}, "alice-id"); !errors.Is(err, ErrForbidden) || mail.dir {
		t.Fatalf("agent delete err %v called %v", err, mail.dir)
	}
	if got, err := log.Inboxes(ctx); err != nil || len(got) != 2 {
		t.Fatalf("forbidden delete dropped a cursor: %v err %v", got, err)
	}
	mail.dropErr = errors.New("backend down")
	if err := svc.DeleteInbox(ctx, Caller{Operator: true}, "alice-id"); !errors.Is(err, mail.dropErr) {
		t.Fatalf("failed delete err %v", err)
	}
	if got, err := log.Inboxes(ctx); err != nil || len(got) != 2 {
		t.Fatalf("failed account delete dropped a cursor: %v err %v", got, err)
	}
	mail.dropErr = nil
	if err := svc.DeleteInbox(ctx, Caller{Operator: true}, "alice-id"); err != nil {
		t.Fatal(err)
	}
	got, err := log.Inboxes(ctx)
	if err != nil || len(got) != 1 || got[0] != "bob-id" {
		t.Fatalf("inboxes %v err %v", got, err)
	}
	if _, ok, err := log.InboxByAddress(ctx, "alice-id@example.com"); err != nil || ok {
		t.Fatalf("address still bound ok %v err %v", ok, err)
	}
}

func TestDeleteInboxSucceedsWhenTheCursorDeleteFails(t *testing.T) {
	ctx := context.Background()
	log := &forgetFails{Log: &store.Memory{}}
	feed := events.New(log)
	if err := feed.Remember(ctx, "alice-id", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	mail := &fakeMail{}
	svc := New(mail)
	svc.SetFeed(feed)
	if err := svc.DeleteInbox(ctx, Caller{Operator: true}, "alice-id"); err != nil || !mail.dir || !log.asked {
		t.Fatalf("err %v called %v forget %v", err, mail.dir, log.asked)
	}
	rows, _, err := svc.Audit(ctx, Caller{Operator: true}, 0, 0)
	if err != nil || len(rows) != 1 || rows[0].Action != "inbox.delete" || rows[0].Target != "alice-id" {
		t.Fatalf("audit %+v err %v", rows, err)
	}
}

type forgetFails struct {
	store.Log
	asked bool
}

func (f *forgetFails) Forget(context.Context, string) error {
	f.asked = true
	return errors.New("database down")
}

func TestAttachmentRequiresTheReadGrant(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{
		ID: "m", Attachments: []mailbackend.Attachment{{Name: "note.txt", Type: "text/plain", BlobID: "blob-1"}},
	}}}
	svc := New(mail)
	if _, _, err := svc.Attachment(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m", "blob-1"); !errors.Is(err, ErrForbidden) || mail.got {
		t.Fatalf("err %v got %v", err, mail.got)
	}
	svc.Allow("ada", "inbox-a", PermRead)
	data, meta, err := svc.Attachment(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m", "blob-1")
	if err != nil || string(data) != "file-bytes" || meta.Name != "note.txt" {
		t.Fatalf("data %q meta %+v err %v", data, meta, err)
	}
	if _, _, err := svc.Attachment(context.Background(), Caller{Agent: "ada"}, "inbox-a", "m", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing %v", err)
	}
}

func TestSuspendAgentReportsTheStoreErrorAndWritesNoAudit(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{"ada": true}, err: errors.New("connection refused")}
	if err := svc.SuspendAgent(Caller{Operator: true}, ids, "ada"); !errors.Is(err, ids.err) {
		t.Fatalf("err = %v", err)
	}
	if rows := auditRows(t, svc); len(rows) != 0 {
		t.Fatalf("audit %+v", rows)
	}
}

func TestSuspendUnknownAgentIsNotFound(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{"ada": true}}
	if err := svc.SuspendAgent(Caller{Operator: true}, ids, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if rows := auditRows(t, svc); len(rows) != 0 {
		t.Fatalf("audit %+v", rows)
	}
}

func TestSuspendAgentRecordsAfterTheSuspensionIsStored(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{"ada": true}}
	if err := svc.SuspendAgent(Caller{Agent: "ada"}, ids, "ada"); !errors.Is(err, ErrForbidden) || ids.suspended != "" {
		t.Fatalf("agent err %v suspended %q", err, ids.suspended)
	}
	if err := svc.SuspendAgent(Caller{Operator: true}, ids, "ada"); err != nil {
		t.Fatal(err)
	}
	rows := auditRows(t, svc)
	if ids.suspended != "ada" || len(rows) != 1 || rows[0].Action != "agent.suspend" || rows[0].Target != "ada" {
		t.Fatalf("suspended %q audit %+v", ids.suspended, rows)
	}
}

func TestResumeAgentReportsTheStoreErrorAndWritesNoAudit(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{"ada": true}, err: errors.New("connection refused")}
	if err := svc.ResumeAgent(Caller{Operator: true}, ids, "ada"); !errors.Is(err, ids.err) {
		t.Fatalf("err = %v", err)
	}
	if rows := auditRows(t, svc); len(rows) != 0 {
		t.Fatalf("audit %+v", rows)
	}
}

func TestResumeUnknownAgentIsNotFound(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{"ada": true}}
	if err := svc.ResumeAgent(Caller{Operator: true}, ids, "bob"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if rows := auditRows(t, svc); len(rows) != 0 {
		t.Fatalf("audit %+v", rows)
	}
}

func TestResumeAgentRecordsAfterTheResumeIsStored(t *testing.T) {
	svc := New(&fakeMail{})
	ids := &fakeIdentities{known: map[string]bool{"ada": true}}
	if err := svc.ResumeAgent(Caller{Agent: "ada"}, ids, "ada"); !errors.Is(err, ErrForbidden) || ids.resumed != "" {
		t.Fatalf("agent err %v resumed %q", err, ids.resumed)
	}
	if err := svc.ResumeAgent(Caller{Operator: true}, ids, "ada"); err != nil {
		t.Fatal(err)
	}
	rows := auditRows(t, svc)
	if ids.resumed != "ada" || len(rows) != 1 || rows[0].Action != "agent.resume" || rows[0].Target != "ada" {
		t.Fatalf("resumed %q audit %+v", ids.resumed, rows)
	}
}

func auditRows(t *testing.T, svc *Service) []store.AuditRow {
	t.Helper()
	rows, _, err := svc.Audit(context.Background(), Caller{Operator: true}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestCreatingAnExistingAddressIsAConflict(t *testing.T) {
	mail := &fakeMail{createErr: fmt.Errorf("stalwart a: %w", mailbackend.ErrExists)}
	svc := New(mail)
	id, err := svc.CreateInbox(context.Background(), Caller{Operator: true}, mailbackend.InboxSpec{Local: "Alice"}, "key-1")
	if id.ID != "" || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "alice already exists") {
		t.Fatalf("create %q err %v", id.ID, err)
	}
	if rows, _, _ := svc.Audit(context.Background(), Caller{Operator: true}, 0, 10); len(rows) != 0 {
		t.Fatalf("audit %+v for an inbox that was not created", rows)
	}
	// The conflict gave the key back, so the same request with the same key runs again
	// instead of being answered as still in progress.
	mail.createErr = nil
	mail.created = "alice-id"
	if id, err := svc.CreateInbox(context.Background(), Caller{Operator: true}, mailbackend.InboxSpec{Local: "Alice"}, "key-1"); err != nil || id.ID != "alice-id" {
		t.Fatalf("retry %q err %v", id.ID, err)
	}
}

func TestReservedAccountsAreNotInboxes(t *testing.T) {
	ctx := context.Background()
	operator := Caller{Operator: true}
	mail := &fakeMail{created: "new-id", accounts: []mailbackend.Account{
		{ID: "op-id", Local: "operator"},
		{ID: "svc-id", Local: "service"},
		{ID: "alice-id", Local: "alice"},
		{ID: "svc-other", Local: "Service@example.com"},
		{ID: "op-elsewhere", Local: "operator@other.example"},
	}}
	svc := New(mail)
	svc.ReserveAccounts([]string{"operator", "service"}, []string{"op-id", "svc-id"})

	got, _, err := svc.ListInboxes(ctx, operator, "example.com", mailbackend.Page{})
	if err != nil || len(got) != 2 || got[0].ID != "alice-id" || got[1].ID != "op-elsewhere" {
		t.Fatalf("list %+v err %v", got, err)
	}
	for _, local := range []string{"operator", " Service "} {
		if _, err := svc.CreateInbox(ctx, operator, mailbackend.InboxSpec{Local: local}, ""); !errors.Is(err, ErrConflict) {
			t.Fatalf("create %q err %v", local, err)
		}
	}
	if mail.creates != 0 {
		t.Fatalf("backend asked to create a reserved account %d times", mail.creates)
	}
	// A refused reserved name holds no key: the same key then creates another address
	// instead of being refused as reused for a different request.
	if _, err := svc.CreateInbox(ctx, operator, mailbackend.InboxSpec{Local: "operator"}, "key-r"); !errors.Is(err, ErrConflict) {
		t.Fatalf("reserved create with key err %v", err)
	}
	if id, err := svc.CreateInbox(ctx, operator, mailbackend.InboxSpec{Local: "bob"}, "key-r"); err != nil || id.ID != "new-id" {
		t.Fatalf("create after refused key %q err %v", id.ID, err)
	}
	mail.creates = 0
	if err := svc.Grant(operator, "ada", "*", PermProvision); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateInbox(ctx, Caller{Agent: "ada"}, mailbackend.InboxSpec{Local: "operator"}, ""); !errors.Is(err, ErrConflict) || mail.creates != 0 {
		t.Fatalf("agent create err %v calls %d", err, mail.creates)
	}
	if _, err := svc.CreateInbox(ctx, Caller{Agent: "bob"}, mailbackend.InboxSpec{Local: "operator"}, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ungranted agent err %v, want the grant checked first", err)
	}
	mail.dir = false
	for _, id := range []string{"op-id", "svc-id"} {
		if err := svc.DeleteInbox(ctx, operator, id); !errors.Is(err, ErrConflict) || mail.dir {
			t.Fatalf("delete %s err %v called %v", id, err, mail.dir)
		}
	}
	if err := svc.DeleteInbox(ctx, operator, "alice-id"); err != nil || !mail.dir {
		t.Fatalf("delete alice err %v called %v", err, mail.dir)
	}
}

func TestGenerateReportsAddressesThatExist(t *testing.T) {
	mail := &fakeMail{taken: map[string]bool{"u00001": true}}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	req := GenerateRequest{Prefix: "u", Domain: "example.com", Count: 3, Wait: true}
	got, err := svc.Generate(context.Background(), Caller{Operator: true}, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Inboxes) != 2 || got.Inboxes[0].ID != "u00000" || got.Inboxes[1].ID != "u00002" {
		t.Fatalf("inboxes %+v", got.Inboxes)
	}
	if len(got.Existing) != 1 || got.Existing[0] != "u00001@example.com" {
		t.Fatalf("existing %v", got.Existing)
	}

	mail.taken = map[string]bool{"u00000": true, "u00001": true, "u00002": true}
	if got, err := svc.Generate(context.Background(), Caller{Operator: true}, req, ""); !errors.Is(err, ErrConflict) || len(got.Inboxes) != 0 {
		t.Fatalf("all taken %+v err %v", got, err)
	}

	mail.taken = map[string]bool{"u00001": true}
	svc.SetSyncLimit(1)
	req.Wait = false
	started, err := svc.Generate(context.Background(), Caller{Operator: true}, req, "")
	if err != nil || started.JobID == "" {
		t.Fatalf("job %+v err %v", started, err)
	}
	var job Job
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		job, err = svc.Job(context.Background(), Caller{Operator: true}, started.JobID)
		if err == nil && job.Status != "running" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job.Status != "done" || job.Created != 2 || len(job.Existing) != 1 || job.Existing[0] != "u00001@example.com" {
		t.Fatalf("job %+v", job)
	}
}

// specMail records every InboxSpec the service hands the backend.
type specMail struct {
	*fakeMail
	specs []mailbackend.InboxSpec
}

func (m *specMail) CreateInbox(ctx context.Context, spec mailbackend.InboxSpec) (string, error) {
	m.specs = append(m.specs, spec)
	return m.fakeMail.CreateInbox(ctx, spec)
}

func (m *specMail) CreateInboxes(ctx context.Context, specs []mailbackend.InboxSpec) ([]string, error) {
	m.specs = append(m.specs, specs...)
	return m.fakeMail.CreateInboxes(ctx, specs)
}

func TestServiceHandsTheBackendOnlyTheLocalPartAndQuota(t *testing.T) {
	ctx := context.Background()
	mail := &specMail{fakeMail: &fakeMail{created: "alice-id"}}
	svc := New(mail)
	svc.SetPrimaryDomain("example.com")
	if _, err := svc.CreateInbox(ctx, operator, mailbackend.InboxSpec{Local: "alice"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Generate(ctx, operator, GenerateRequest{Prefix: "u", Domain: "example.com", Count: 2, Wait: true}, ""); err != nil {
		t.Fatal(err)
	}
	// A job queued by an older server still names the domain and role ids. They are ignored.
	var payload BulkPayload
	if err := json.Unmarshal([]byte(`{"jobId":"j","prefix":"q","domain":"example.com","domainId":"dom","roleId":"role","count":1,"quotaBytes":7}`), &payload); err != nil {
		t.Fatal(err)
	}
	if err := svc.RunBulkJob(ctx, payload); err != nil {
		t.Fatal(err)
	}
	want := []mailbackend.InboxSpec{
		{Local: "alice", QuotaBytes: DefaultStorageQuotaBytes},
		{Local: "u00000", QuotaBytes: DefaultStorageQuotaBytes},
		{Local: "u00001", QuotaBytes: DefaultStorageQuotaBytes},
		{Local: "q00000", QuotaBytes: 7},
	}
	if !reflect.DeepEqual(mail.specs, want) {
		t.Fatalf("specs %+v, want %+v", mail.specs, want)
	}
	// A service that was given no primary domain has no domain to put the addresses in.
	if _, err := New(mail).Generate(ctx, operator, GenerateRequest{Prefix: "v", Count: 1, Wait: true}, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("generate without a domain err = %v, want ErrInvalid", err)
	}
}

func TestJobInboxesKeepExistingAddresses(t *testing.T) {
	made := []Inbox{{ID: "a-id", Address: "a@example.com"}}
	for _, existing := range [][]string{nil, {"b@example.com"}} {
		raw, err := encodeJobInboxes(made, existing)
		if err != nil {
			t.Fatal(err)
		}
		var job Job
		if err := decodeJobInboxes(raw, &job); err != nil {
			t.Fatal(err)
		}
		if len(job.Inboxes) != 1 || !reflect.DeepEqual(job.Inboxes[0], made[0]) || len(job.Existing) != len(existing) {
			t.Fatalf("%s decoded to %+v", raw, job)
		}
	}
	var old Job
	if err := decodeJobInboxes([]byte(`[{"id":"a-id","address":"a@example.com"}]`), &old); err != nil || len(old.Inboxes) != 1 || old.Existing != nil {
		t.Fatalf("older row %+v err %v", old, err)
	}
}

type fakeIdentities struct {
	known     map[string]bool
	err       error
	suspended string
	resumed   string
}

func (f *fakeIdentities) Create(agent string, operator bool) (string, string, error) {
	return "id", "secret", nil
}

func (f *fakeIdentities) Suspend(agent string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if !f.known[agent] {
		return false, nil
	}
	f.suspended = agent
	return true, nil
}

func (f *fakeIdentities) Resume(agent string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if !f.known[agent] {
		return false, nil
	}
	f.resumed = agent
	return true, nil
}

func (f *fakeIdentities) Exists(agent string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.known[agent], nil
}

type fakeMail struct {
	created  string
	creates  int
	messages []mailbackend.Message
	listed   bool
	sent     int
	sendErr  error
	dropErr  error
	got      bool
	deleted  bool
	removed  []string
	dir      bool
	last     mailbackend.Outbound
	batches  []int
	started  chan struct{}
	release  chan struct{}
	senders  map[string][]string
	lookErr  error
	// createErr is what CreateInbox returns. taken holds the local parts
	// CreateInboxes reports as existing. accounts replaces the ListInboxes answer.
	createErr error
	taken     map[string]bool
	accounts  []mailbackend.Account
}

// SenderAddresses returns lookErr, senders[account], or <account>@example.com when the test set none.
func (f *fakeMail) SenderAddresses(_ context.Context, account string) ([]string, error) {
	if f.lookErr != nil {
		return nil, f.lookErr
	}
	if list, ok := f.senders[account]; ok {
		return list, nil
	}
	return []string{account + "@example.com"}, nil
}

func (f *fakeMail) CreateInbox(context.Context, mailbackend.InboxSpec) (string, error) {
	f.creates++
	if f.createErr != nil {
		return "", f.createErr
	}
	return f.created, nil
}

func (f *fakeMail) CreateInboxes(_ context.Context, specs []mailbackend.InboxSpec) ([]string, error) {
	if f.started != nil {
		select {
		case <-f.started:
		default:
			close(f.started)
		}
	}
	if f.release != nil {
		<-f.release
	}
	f.batches = append(f.batches, len(specs))
	ids := make([]string, len(specs))
	for i, spec := range specs {
		if !f.taken[spec.Local] {
			ids[i] = spec.Local
		}
	}
	return ids, nil
}

func (f *fakeMail) Deliver(_ context.Context, msg mailbackend.Outbound) error {
	f.sent++
	f.last = msg
	return f.sendErr
}

func (f *fakeMail) List(_ context.Context, _ string, page mailbackend.Page) ([]mailbackend.Message, string, error) {
	f.listed = true
	return mailbackend.Slice(f.messages, func(m mailbackend.Message) string { return m.ID }, page)
}

func (f *fakeMail) Search(_ context.Context, _, _ string, page mailbackend.Page) ([]mailbackend.Message, string, error) {
	f.listed = true
	return mailbackend.Slice(f.messages, func(m mailbackend.Message) string { return m.ID }, page)
}

func (f *fakeMail) Get(context.Context, string, string) (mailbackend.Message, error) {
	f.got = true
	if len(f.messages) == 0 {
		return mailbackend.Message{}, nil
	}
	return f.messages[0], nil
}

func (f *fakeMail) Delete(_ context.Context, _, id string) error {
	f.deleted = true
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeMail) ListInboxes(_ context.Context, page mailbackend.Page) ([]mailbackend.Account, string, error) {
	f.dir = true
	if f.accounts != nil {
		return f.accounts, "", nil
	}
	return []mailbackend.Account{{ID: "alice-id", Local: "alice"}}, "", nil
}

func (f *fakeMail) DeleteInbox(context.Context, string) error {
	f.dir = true
	return f.dropErr
}

func (f *fakeMail) Download(context.Context, string, string) ([]byte, error) {
	f.got = true
	return []byte("file-bytes"), nil
}

func TestRevokeRemovesTheGrant(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "m", Subject: "hello"}}}
	svc := New(mail)
	if err := svc.Grant(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(Caller{Agent: "ada"}, "ada", "inbox-a", PermRead); !errors.Is(err, ErrForbidden) || mail.listed {
		t.Fatalf("agent revoke err %v listed %v", err, mail.listed)
	}
	if err := svc.Revoke(Caller{Operator: true}, "ada", "inbox-a", PermRead); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{}); !errors.Is(err, ErrForbidden) || mail.listed {
		t.Fatalf("after revoke err %v listed %v", err, mail.listed)
	}
	rows, _, err := svc.Audit(context.Background(), Caller{Agent: "ada"}, 0, 0)
	if !errors.Is(err, ErrForbidden) || len(rows) != 0 {
		t.Fatalf("agent audit rows %d err %v", len(rows), err)
	}
	rows, _, err = svc.Audit(context.Background(), Caller{Operator: true}, 0, 0)
	if err != nil || len(rows) != 2 || rows[0].Action != "grant" || rows[1].Action != "revoke" {
		t.Fatalf("audit %+v err %v", rows, err)
	}
	if rows[0].Target != "ada inbox-a read" || rows[0].Actor != "operator" {
		t.Fatalf("grant row %+v", rows[0])
	}
}

func TestListReturnsTheNextCursor(t *testing.T) {
	mail := &fakeMail{messages: []mailbackend.Message{{ID: "a", Subject: "one"}, {ID: "b", Subject: "two"}}}
	svc := New(mail)
	svc.Allow("ada", "inbox-a", PermRead)
	first, next, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{Limit: 1})
	if err != nil || len(first) != 1 || first[0].ID != "a" || next != "a" {
		t.Fatalf("first %+v next %s err %v", first, next, err)
	}
	second, next, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{After: next, Limit: 1})
	if err != nil || len(second) != 1 || second[0].ID != "b" || next != "" {
		t.Fatalf("second %+v next %s err %v", second, next, err)
	}
	if _, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{After: "gone"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown cursor %v", err)
	}
	if _, _, err := svc.List(context.Background(), Caller{Agent: "ada"}, "inbox-a", mailbackend.Page{Limit: 1000}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("limit err %v", err)
	}
}
