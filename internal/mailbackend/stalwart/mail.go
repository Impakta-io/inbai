// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package stalwart

import (
	"context"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
)

// Mail is the Stalwart implementation of mailbackend.Backend.
type Mail struct {
	Client *Client
	// AuthservID is the authserv-id Stalwart writes in the
	// Authentication-Results fields it adds: its default hostname, which
	// inbai init sets and stores as hostname in config.json. When it is
	// empty, messages carry no SPF, DKIM, or DMARC result.
	AuthservID string
	// DomainID is the Stalwart id of the config domain. An inbox whose spec
	// names no domain is created in it. LookupDomainID finds it from the
	// domain name.
	DomainID string
	// RoleID is the Stalwart role every new inbox account gets: the inbox
	// role inbai init creates and stores as inboxRoleId in config.json.
	RoleID string
}

func (m Mail) CreateInbox(ctx context.Context, spec mailbackend.InboxSpec) (string, error) {
	in, err := m.inputs(ctx, []mailbackend.InboxSpec{spec})
	if err != nil {
		return "", err
	}
	return CreateInbox(ctx, m.Client, in[0])
}

func (m Mail) CreateInboxes(ctx context.Context, specs []mailbackend.InboxSpec) ([]string, error) {
	in, err := m.inputs(ctx, specs)
	if err != nil {
		return nil, err
	}
	return CreateInboxes(ctx, m.Client, in)
}

// inputs places each spec in its domain and in the role this Mail was built
// with. A spec that names no domain goes to DomainID, with no call to the
// server. Any other domain name is looked up on the server, once per call
// for each name, so a change to the domains needs no restart.
func (m Mail) inputs(ctx context.Context, specs []mailbackend.InboxSpec) ([]InboxInput, error) {
	found := map[string]string{}
	in := make([]InboxInput, len(specs))
	for i, spec := range specs {
		id := m.DomainID
		if spec.Domain != "" {
			looked, ok := found[spec.Domain]
			if !ok {
				var err error
				if looked, err = LookupDomainID(ctx, m.Client, spec.Domain); err != nil {
					return nil, err
				}
				found[spec.Domain] = looked
			}
			id = looked
		}
		in[i] = InboxInput{DomainID: id, RoleID: m.RoleID, Local: spec.Local, QuotaBytes: spec.QuotaBytes}
	}
	return in, nil
}

// InboxPlacement returns the config domain's id and the role id new inboxes
// are created with. The service binds a create's Idempotency-Key to them, as
// it did when it passed them in each InboxSpec, so a key stored then still matches.
func (m Mail) InboxPlacement() (string, string) {
	return m.DomainID, m.RoleID
}

func (m Mail) GetStorageQuota(ctx context.Context, accountID string) (mailbackend.StorageQuota, error) {
	return GetStorageQuota(ctx, m.Client, accountID)
}

func (m Mail) SetStorageQuota(ctx context.Context, accountID string, limitBytes int64) error {
	return SetStorageQuota(ctx, m.Client, accountID, limitBytes)
}

func (m Mail) Deliver(ctx context.Context, msg mailbackend.Outbound) error {
	return Deliver(ctx, m.Client, Delivery{
		AccountID:   msg.AccountID,
		From:        msg.From,
		To:          msg.To,
		Subject:     msg.Subject,
		Body:        msg.Body,
		InReplyTo:   msg.InReplyTo,
		References:  msg.References,
		Attachments: msg.Attachments,
	})
}

func (m Mail) SenderAddresses(ctx context.Context, accountID string) ([]string, error) {
	return SenderAddresses(ctx, m.Client, accountID)
}

func (m Mail) List(ctx context.Context, accountID string, page mailbackend.Page) ([]mailbackend.Message, string, error) {
	raw, next, err := queryMessages(ctx, m.Client, accountID, nil, page, false)
	if err != nil {
		return nil, "", err
	}
	return toMessages(raw), next, nil
}

func (m Mail) Search(ctx context.Context, accountID, query string, page mailbackend.Page) ([]mailbackend.Message, string, error) {
	raw, next, err := queryMessages(ctx, m.Client, accountID, map[string]any{"text": query}, page, false)
	if err != nil {
		return nil, "", err
	}
	return toMessages(raw), next, nil
}

func (m Mail) Get(ctx context.Context, accountID, messageID string) (mailbackend.Message, error) {
	raw, err := GetMessage(ctx, m.Client, accountID, messageID, m.AuthservID)
	if err != nil {
		return mailbackend.Message{}, err
	}
	return toMessage(raw), nil
}

func (m Mail) Delete(ctx context.Context, accountID, messageID string) error {
	return DeleteMessage(ctx, m.Client, accountID, messageID)
}

// ListInboxes returns one page of accounts. An account in the config domain
// has its local part as Local. An account in another domain has its address,
// so the caller does not need the server's domain ids.
func (m Mail) ListInboxes(ctx context.Context, page mailbackend.Page) ([]mailbackend.Account, string, error) {
	raw, next, err := ListInboxes(ctx, m.Client, page)
	if err != nil {
		return nil, "", err
	}
	var other []string
	for _, account := range raw {
		if account.DomainID != "" && account.DomainID != m.DomainID {
			other = append(other, account.DomainID)
		}
	}
	names, err := domainNames(ctx, m.Client, other)
	if err != nil {
		return nil, "", err
	}
	out := make([]mailbackend.Account, len(raw))
	for i, account := range raw {
		out[i] = mailbackend.Account{ID: account.ID, Local: account.Local}
		if name := names[account.DomainID]; name != "" {
			out[i].Local = account.Local + "@" + name
		}
	}
	return out, next, nil
}

func (m Mail) DeleteInbox(ctx context.Context, id string) error {
	return DeleteInbox(ctx, m.Client, id)
}

func (m Mail) Download(ctx context.Context, accountID, blobID string) ([]byte, error) {
	return m.Client.download(ctx, accountID, blobID)
}

func (m Mail) MailState(ctx context.Context, accountID string) (string, error) {
	return MailState(ctx, m.Client, accountID)
}

// InboxExists reports whether the account is still on the server.
func (m Mail) InboxExists(ctx context.Context, accountID string) (bool, error) {
	return InboxExists(ctx, m.Client, accountID)
}

func (m Mail) MailChanges(ctx context.Context, accountID, since string) (mailbackend.Delta, error) {
	delta, err := MailChanges(ctx, m.Client, accountID, since)
	if err != nil {
		return mailbackend.Delta{}, err
	}
	return mailbackend.Delta{State: delta.State, Created: delta.Created, Destroyed: delta.Destroyed, More: delta.More}, nil
}

func toMessages(raw []Message) []mailbackend.Message {
	out := make([]mailbackend.Message, len(raw))
	for i, message := range raw {
		out[i] = toMessage(message)
	}
	return out
}

func toMessage(message Message) mailbackend.Message {
	files := make([]mailbackend.Attachment, len(message.Attachments))
	for i, file := range message.Attachments {
		files[i] = mailbackend.Attachment{Name: file.Name, Type: file.Type, Size: file.Size, BlobID: file.BlobID}
	}
	return mailbackend.Message{
		ID:             message.ID,
		Subject:        message.Subject,
		Preview:        message.Preview,
		Text:           message.Text,
		TextTruncated:  message.TextTruncated,
		MessageID:      message.MessageID,
		InReplyTo:      message.InReplyTo,
		References:     message.References,
		ReceivedAt:     message.ReceivedAt,
		From:           message.From,
		ReplyTo:        message.ReplyTo,
		Attachments:    files,
		Authentication: message.Authentication,
	}
}
