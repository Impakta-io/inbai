// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/service"
)

// ServiceBox calls the service layer for one caller.
type ServiceBox struct {
	Service *service.Service
	Caller  service.Caller
	// Public, when set, replaces a service error with the error the tool
	// caller sees. A tool result shows the error text, and the text of an
	// unexpected backend error can name hosts and accounts. The HTTP
	// transport sets it so MCP hides what REST hides.
	Public func(error) error
	// Domain is the server's primary mail domain. An operator's inbox list names accounts in it
	// by local part, and Inboxes adds the domain.
	Domain string
	// Identities names the agents a share may point at. It is nil when credentials are not configured.
	Identities service.Identities
}

func (s ServiceBox) public(err error) error {
	if err == nil || s.Public == nil {
		return err
	}
	return s.Public(err)
}

func (s ServiceBox) List(ctx context.Context, inbox, query, cursor string) ([]mailbackend.Message, string, error) {
	page := mailbackend.Page{After: cursor}
	if query != "" {
		messages, next, err := s.Service.Search(ctx, s.Caller, inbox, query, page)
		return messages, next, s.public(err)
	}
	messages, next, err := s.Service.List(ctx, s.Caller, inbox, page)
	return messages, next, s.public(err)
}

func (s ServiceBox) Get(ctx context.Context, inbox, messageID string) (mailbackend.Message, error) {
	message, err := s.Service.Get(ctx, s.Caller, inbox, messageID)
	return message, s.public(err)
}

func (s ServiceBox) Send(ctx context.Context, inbox string, msg mailbackend.Outbound) error {
	msg.AccountID = inbox
	return s.public(s.Service.Deliver(ctx, s.Caller, msg, ""))
}

func (s ServiceBox) Reply(ctx context.Context, inbox, messageID string, msg mailbackend.Outbound) error {
	return s.public(s.Service.Reply(ctx, s.Caller, inbox, messageID, msg, ""))
}

func (s ServiceBox) Delete(ctx context.Context, inbox, messageID string) error {
	return s.public(s.Service.Delete(ctx, s.Caller, inbox, messageID))
}

// Wait reads the event feed. A nil after starts from the newest event when the call begins,
// so a change recorded while it waits is returned and older history is not.
func (s ServiceBox) Wait(ctx context.Context, inbox string, after *int64, timeout time.Duration) ([]Change, int64, error) {
	var from int64
	if after != nil {
		from = *after
	} else {
		head, err := s.Service.EventHead(ctx, s.Caller, inbox)
		if err != nil {
			return nil, 0, s.public(err)
		}
		from = head
	}
	records, err := s.Service.Events(ctx, s.Caller, inbox, from, timeout)
	if err != nil {
		return nil, 0, s.public(err)
	}
	out := make([]Change, len(records))
	for i, record := range records {
		out[i] = Change{ID: record.MessageID, Kind: record.Kind, Subject: record.Kind}
		from = record.ID
	}
	return out, from, nil
}

func (s ServiceBox) WhoAmI(ctx context.Context) (Me, error) {
	me, err := s.Service.WhoAmI(ctx, s.Caller)
	return me, s.public(err)
}

func (s ServiceBox) Inboxes(ctx context.Context, cursor string) ([]Inbox, string, error) {
	inboxes, next, err := s.Service.ListInboxes(ctx, s.Caller, s.Domain, mailbackend.Page{After: cursor})
	return inboxes, next, s.public(err)
}

// CreateInbox does what POST /v1/inboxes does: it creates the account, then binds the address
// the service returned for it. An empty domain is the server's primary domain.
func (s ServiceBox) CreateInbox(ctx context.Context, local, domain, idempotencyKey string) (Inbox, error) {
	inbox, err := s.Service.CreateInbox(ctx, s.Caller, mailbackend.InboxSpec{Local: local, Domain: domain}, idempotencyKey)
	if err != nil {
		return Inbox{}, s.public(err)
	}
	if err := s.Service.BindInbox(ctx, inbox.ID, inbox.Address); err != nil {
		return Inbox{}, s.public(err)
	}
	return Inbox{ID: inbox.ID, Address: inbox.Address}, nil
}

func (s ServiceBox) DeleteInbox(ctx context.Context, inbox string) error {
	return s.public(s.Service.DeleteInbox(ctx, s.Caller, inbox))
}

func (s ServiceBox) Share(ctx context.Context, inbox, agent, permission string) error {
	return s.public(s.Service.Share(ctx, s.Caller, s.Identities, inbox, agent, service.Permission(permission)))
}

func (s ServiceBox) Unshare(ctx context.Context, inbox, agent, permission string) error {
	return s.public(s.Service.Unshare(ctx, s.Caller, inbox, agent, service.Permission(permission)))
}

func (s ServiceBox) Allowlist(ctx context.Context, inbox string) ([]string, bool, error) {
	senders, set, err := s.Service.Allowlist(ctx, s.Caller, inbox)
	return senders, set, s.public(err)
}

// SetAllowlist replaces the list and returns what is stored, as PUT /v1/inboxes/{id}/allowlist does.
func (s ServiceBox) SetAllowlist(ctx context.Context, inbox string, senders []string) ([]string, bool, error) {
	if err := s.Service.SetAllowlist(ctx, s.Caller, inbox, senders); err != nil {
		return nil, false, s.public(err)
	}
	return s.Allowlist(ctx, inbox)
}

func (s ServiceBox) Quota(ctx context.Context, inbox string) (mailbackend.StorageQuota, error) {
	quota, err := s.Service.GetStorageQuota(ctx, s.Caller, inbox)
	return quota, s.public(err)
}
