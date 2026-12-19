// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

func TestApplySendLimitsFromEnv(t *testing.T) {
	svc := service.New(&stubWorkerMail{})
	env := map[string]string{
		"INBAI_QUOTA_INBOX_DAILY":         "2",
		"INBAI_QUOTA_DOMAIN_DAILY":        "2",
		"INBAI_QUOTA_WORKSPACE_DAILY":     "1",
		"INBAI_RATE_RECIPIENT_PER_MINUTE": "2",
	}
	if err := applySendLimits(svc, func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
	msg := mailbackend.Outbound{AccountID: "a", From: "a@one.test", To: "x@two.test", Subject: "hi"}
	if err := svc.Deliver(context.Background(), service.Caller{Operator: true}, msg, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.Deliver(context.Background(), service.Caller{Operator: true}, msg, ""); !errors.Is(err, service.ErrQuota) {
		t.Fatalf("second send err %v", err)
	}
	if err := applySendLimits(svc, func(k string) string {
		if k == "INBAI_RATE_RECIPIENT_PER_MINUTE" {
			return "-1"
		}
		return ""
	}); err == nil {
		t.Fatal("expected error for negative rate limit")
	}
	if err := applySendLimits(svc, func(k string) string {
		if k == "INBAI_STORAGE_QUOTA_BYTES" {
			return "-10"
		}
		return ""
	}); err == nil {
		t.Fatal("expected error for negative storage quota")
	}
	for name, value := range map[string]string{"INBAI_AGENT_INBOX_LIMIT": "-1", "INBAI_OWNER_SENDS": "maybe"} {
		if err := applySendLimits(svc, func(k string) string {
			if k == name {
				return value
			}
			return ""
		}); err == nil {
			t.Fatalf("expected error for %s=%s", name, value)
		}
	}
}

func TestApplyOwnerSettingsFromEnv(t *testing.T) {
	svc := service.New(&stubWorkerMail{})
	env := map[string]string{"INBAI_AGENT_INBOX_LIMIT": "1", "INBAI_OWNER_SENDS": "false"}
	if err := applySendLimits(svc, func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
	ada := service.Caller{Agent: "ada"}
	if err := svc.Grant(service.Caller{Operator: true}, "ada", "*", service.PermCreate); err != nil {
		t.Fatal(err)
	}
	me, err := svc.WhoAmI(context.Background(), ada)
	if err != nil || me.InboxLimit != 1 || !me.CreateInboxes {
		t.Fatalf("me %+v err %v", me, err)
	}
	id, err := svc.CreateInbox(context.Background(), ada, mailbackend.InboxSpec{Local: "ada-box"}, "")
	if err != nil {
		t.Fatal(err)
	}
	inboxes, _, err := svc.ListInboxes(context.Background(), ada, "", mailbackend.Page{})
	if err != nil || len(inboxes) != 1 || inboxes[0].ID != id.ID {
		t.Fatalf("inboxes %+v err %v", inboxes, err)
	}
	for _, perm := range inboxes[0].Permissions {
		if perm == service.PermSend || perm == service.PermReply {
			t.Fatalf("owner got %s with INBAI_OWNER_SENDS=false: %v", perm, inboxes[0].Permissions)
		}
	}
	if _, err := svc.CreateInbox(context.Background(), ada, mailbackend.InboxSpec{Local: "ada-two"}, ""); !errors.Is(err, service.ErrQuota) {
		t.Fatalf("second create err %v", err)
	}
}
