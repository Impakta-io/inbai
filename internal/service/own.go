// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// DefaultInboxLimit is how many inboxes one agent may own unless the operator sets another limit.
const DefaultInboxLimit = 10

// errInboxLimit maps to ErrQuota, which transports answer with 429.
type errInboxLimit struct{ limit int }

func (e errInboxLimit) Error() string {
	return fmt.Sprintf("inbox limit reached: an agent may own %d inboxes; delete one first", e.limit)
}

func (errInboxLimit) Is(target error) bool { return target == ErrQuota }

// roleLocals are local parts that receive mail for a role, not for one agent. An agent may not
// create them through inbox:create. An operator may.
var roleLocals = map[string]bool{
	"abuse": true, "admin": true, "administrator": true, "hostmaster": true, "info": true,
	"mailer-daemon": true, "no-reply": true, "noc": true, "noreply": true, "postmaster": true,
	"root": true, "security": true, "support": true, "webmaster": true,
}

// sharePerms are the permissions an owner may grant to another agent on its inbox.
var sharePerms = map[Permission]bool{PermRead: true, PermSend: true, PermReply: true, PermDelete: true}

// SetInboxLimit sets how many inboxes one agent may own. Zero lets no agent create one through
// inbox:create. A negative value is zero.
func (s *Service) SetInboxLimit(n int) {
	if n < 0 {
		n = 0
	}
	s.inboxLimit = n
}

// SetOwnerSends sets whether an agent that creates an inbox through inbox:create also gets send
// and reply on it. It is on unless the operator turns it off. It changes only inboxes created later.
func (s *Service) SetOwnerSends(on bool) {
	s.ownerSends = on
}

// agentInboxLimit is the limit for one agent: the limit stored when it registered with the
// connect code, else the server's limit.
func (s *Service) agentInboxLimit(ctx context.Context, agent string) (int, error) {
	reg, ok, err := s.registeredAgent(ctx, agent)
	if err != nil {
		return 0, err
	}
	if ok {
		return reg.InboxLimit, nil
	}
	return s.inboxLimit, nil
}

// ownerPermissions are the grants written for the agent that creates an inbox through inbox:create.
func (s *Service) ownerPermissions() []Permission {
	perms := []Permission{PermOwner, PermRead}
	if s.ownerSends {
		perms = append(perms, PermSend, PermReply)
	}
	return append(perms, PermDelete, PermManage)
}

// createsOwned reports whether a create by caller makes an owned inbox: true for an agent that
// holds inbox:create on *. An operator and an agent with only inbox:provision create inboxes
// that have no owner.
func (s *Service) createsOwned(ctx context.Context, caller Caller) (bool, error) {
	if caller.Operator {
		return false, nil
	}
	return s.allowed(ctx, caller, provisionScope, PermCreate)
}

// ownedLocal normalizes and checks a local part an agent asks for through inbox:create.
// It is 3 to 40 characters of a-z, 0-9, '.', '-', and '_', starts and ends with a letter or
// digit, and has no "..". Role names and the names ReserveAccounts named are ErrConflict.
func (s *Service) ownedLocal(raw string) (string, error) {
	local := strings.ToLower(strings.TrimSpace(raw))
	valid := len(local) >= 3 && len(local) <= 40 && !strings.Contains(local, "..") &&
		alnum(local[0]) && alnum(local[len(local)-1])
	for i := 0; valid && i < len(local); i++ {
		c := local[i]
		valid = alnum(c) || c == '.' || c == '-' || c == '_'
	}
	if !valid {
		return "", fmt.Errorf("%w: an inbox name is 3 to 40 of a-z, 0-9, '.', '-', and '_', and starts and ends with a letter or digit", ErrInvalid)
	}
	if roleLocals[local] {
		return "", fmt.Errorf("%w: %s is a role address and is not available to an agent", ErrConflict, local)
	}
	if s.reservedLocals[local] {
		return "", fmt.Errorf("%w: %s is reserved for an inbAI account and is not an inbox", ErrConflict, local)
	}
	return local, nil
}

func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

// quotaAllowed reports whether caller may give an inbox a storage cap of limitBytes.
// An operator may set any cap. Any other caller may not clear the cap or raise it above the
// server's default for new inboxes. With no default cap, any cap is at or below it.
func (s *Service) quotaAllowed(caller Caller, limitBytes int64) bool {
	if caller.Operator || s.storageQuota == 0 {
		return true
	}
	return limitBytes > 0 && limitBytes <= s.storageQuota
}

// createOwned creates an inbox for an agent that holds inbox:create and makes it the owner.
// The name follows ownedLocal. quotaBytes zero is the server default, and a larger cap than
// the default is ErrForbidden. An agent that already owns its limit is ErrQuota, and the
// mail server is not called.
//
// The account is created first and the grants after, in one transaction with the limit
// check. See own. The account id is noted on the Idempotency-Key between the two, so when the
// grants are not written a repeat with the same key writes them instead of creating again.
// Without a key that account has no owner: the error is returned, a warning names the account,
// and an operator deletes it. When another create by the same agent took the last place after
// the first check, this request deletes the account it made and returns ErrQuota.
//
// spec.Domain must be a domain that is open to agents. See createDomain.
func (s *Service) createOwned(ctx context.Context, caller Caller, spec mailbackend.InboxSpec, idemKey string) (Inbox, error) {
	domain, err := s.createDomain(ctx, caller, spec.Domain)
	if err != nil {
		return Inbox{}, err
	}
	spec.Domain = domain
	id, err := s.createOwner(ctx, caller, spec, idemKey)
	if err != nil {
		return Inbox{}, err
	}
	return Inbox{ID: id, Address: s.addressIn(spec.Local, spec.Domain)}, nil
}

// createOwner is createOwned after the domain is checked.
func (s *Service) createOwner(ctx context.Context, caller Caller, spec mailbackend.InboxSpec, idemKey string) (string, error) {
	local, err := s.ownedLocal(spec.Local)
	if err != nil {
		return "", err
	}
	spec.Local = local
	if spec.QuotaBytes < 0 {
		return "", fmt.Errorf("%w: quotaBytes must be zero or greater", ErrInvalid)
	}
	if spec.QuotaBytes != 0 && !s.quotaAllowed(caller, spec.QuotaBytes) {
		return "", fmt.Errorf("%w: an agent may not set quotaBytes above the server default of %d", ErrForbidden, s.storageQuota)
	}
	hash := createHash(s.mail, spec, true)
	if spec.QuotaBytes == 0 && s.storageQuota > 0 {
		spec.QuotaBytes = s.storageQuota
	}
	limit, err := s.agentInboxLimit(ctx, caller.Agent)
	if err != nil {
		return "", err
	}
	key := idempotencyKey(caller, spec.Local, idemKey)
	hold, id, done, err := s.reserve(ctx, kindCreate, key, hash)
	if errors.Is(err, ErrInProgress) && id != "" {
		// An earlier request with this key created the account. Write its grants now.
		if err := s.own(ctx, caller, id, key, limit); err != nil {
			return "", err
		}
		return id, nil
	}
	if err != nil {
		return "", err
	}
	if done {
		return id, nil
	}
	owned, err := s.ownedCount(ctx, caller.Agent)
	if err == nil && owned >= limit {
		err = errInboxLimit{limit}
	}
	if err != nil {
		s.release(ctx, hold)
		return "", err
	}
	id, err = s.mail.CreateInbox(ctx, spec)
	if err != nil {
		s.release(ctx, hold)
		if errors.Is(err, mailbackend.ErrExists) {
			return "", fmt.Errorf("%w: an account named %s already exists", ErrConflict, local)
		}
		return "", err
	}
	if err := s.note(ctx, hold, id); err != nil {
		s.warnOrphan(caller, id, err)
		return "", err
	}
	err = s.own(ctx, caller, id, key, limit)
	if errors.Is(err, ErrQuota) {
		if dropErr := s.mail.DeleteInbox(context.WithoutCancel(ctx), id); dropErr != nil {
			s.warnOrphan(caller, id, dropErr)
			return "", err
		}
		s.release(ctx, hold)
		return "", err
	}
	if err != nil {
		s.warnOrphan(caller, id, err)
		return "", err
	}
	return id, nil
}

// own writes the owner grants for caller on inbox and marks key done, then records inbox.create.
// When caller already owns the inbox nothing is written or recorded. See store.CreateOwned.
func (s *Service) own(ctx context.Context, caller Caller, inbox, key string, limit int) error {
	perms := s.ownerPermissions()
	var wrote bool
	var err error
	if s.db != nil {
		names := make([]string, len(perms))
		for i, perm := range perms {
			names[i] = string(perm)
		}
		wrote, err = s.db.CreateOwned(context.WithoutCancel(ctx), store.Ownership{
			Agent: caller.Agent, Inbox: inbox, Owner: string(PermOwner), Perms: names,
			Limit: limit, Kind: kindCreate, Key: key,
		})
		if errors.Is(err, store.ErrLimit) {
			err = errInboxLimit{limit}
		}
	} else {
		wrote, err = s.ownInMemory(caller.Agent, inbox, key, perms, limit)
	}
	if err != nil || !wrote {
		return err
	}
	return s.record(ctx, caller, "inbox.create", inbox)
}

// ownInMemory is store.CreateOwned for a service without a database.
func (s *Service) ownInMemory(agent, inbox, key string, perms []Permission, limit int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held, owned := false, 0
	for _, item := range s.grants {
		if item.agent == agent && item.perm == PermOwner {
			owned++
			held = held || item.inbox == inbox
		}
	}
	if !held {
		if owned >= limit {
			return false, errInboxLimit{limit}
		}
		for _, perm := range perms {
			s.grants = append(s.grants, grant{agent: agent, inbox: inbox, perm: perm})
		}
	}
	if key != "" {
		id := kindCreate + "\n" + key
		if entry, ok := s.idem[id]; ok && !entry.done && entry.payload == inbox {
			entry.done = true
			s.idem[id] = entry
		}
	}
	return !held, nil
}

func (s *Service) warnOrphan(caller Caller, inbox string, err error) {
	s.logger().Warn("inbox created, but its owner grants were not written; repeat the create with the same Idempotency-Key, or delete the inbox",
		"inbox", inbox, "agent", caller.Agent, "error", err.Error())
}

// ownedCount is how many inboxes the agent holds owner on.
func (s *Service) ownedCount(ctx context.Context, agent string) (int, error) {
	if s.db != nil {
		return s.db.CountGrants(ctx, agent, string(PermOwner))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, item := range s.grants {
		if item.agent == agent && item.perm == PermOwner {
			n++
		}
	}
	return n, nil
}

// grantedInboxes is ListInboxes for an agent: the inboxes it holds at least one grant on,
// ordered by id, each with its address and its permissions on that inbox. No other inbox is
// listed. The address is the one BindInbox stored, else the first the mail server lists as the
// inbox's sender address, else empty.
func (s *Service) grantedInboxes(ctx context.Context, caller Caller, page mailbackend.Page) ([]Inbox, string, error) {
	if caller.Agent == "" {
		return nil, "", ErrForbidden
	}
	size, err := page.Bound()
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	var rows []store.GrantedInbox
	if s.db != nil {
		rows, err = s.db.GrantedInboxes(ctx, caller.Agent, page.After, size+1)
		if err != nil {
			return nil, "", err
		}
	} else {
		rows = s.grantedInMemory(caller.Agent, page.After, size+1)
	}
	var next string
	if len(rows) > size {
		rows = rows[:size]
		next = rows[len(rows)-1].Inbox
	}
	out := make([]Inbox, 0, len(rows))
	for _, row := range rows {
		item := Inbox{ID: row.Inbox, Address: row.Address, Permissions: make([]Permission, len(row.Permissions))}
		for i, perm := range row.Permissions {
			item.Permissions[i] = Permission(perm)
		}
		if item.Address == "" {
			if addresses, err := s.mail.SenderAddresses(ctx, row.Inbox); err == nil && len(addresses) > 0 {
				item.Address = addresses[0]
			}
		}
		out = append(out, item)
	}
	return out, next, nil
}

func (s *Service) grantedInMemory(agent, after string, limit int) []store.GrantedInbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	perms := map[string][]string{}
	for _, item := range s.grants {
		if item.agent == agent && item.inbox != provisionScope && item.inbox > after {
			perms[item.inbox] = append(perms[item.inbox], string(item.perm))
		}
	}
	ids := make([]string, 0, len(perms))
	for id := range perms {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	out := make([]store.GrantedInbox, len(ids))
	for i, id := range ids {
		sort.Strings(perms[id])
		out[i] = store.GrantedInbox{Inbox: id, Permissions: perms[id]}
	}
	return out
}

// Share grants perm on inbox to agent. An operator may do that, and so may an agent that holds
// owner on that exact inbox. perm is read, send, reply, or delete: owner, manage, inbox:create,
// and inbox:provision are ErrForbidden, and so is * as the inbox. The owner check comes first,
// so a caller that does not own the inbox learns nothing about agent. agent must be another
// agent that a credential names. An owner shares only a permission it holds itself on that
// inbox, so an owner without send, as INBAI_OWNER_SENDS=false makes it, cannot give send away.
// Both grants are checked again in the transaction that writes the share, so a share cannot
// outlive a delete or a revoke that runs at the same time.
func (s *Service) Share(ctx context.Context, caller Caller, identities Identities, inbox, agent string, perm Permission) error {
	if err := s.permitShare(ctx, caller, inbox, agent, perm); err != nil {
		return err
	}
	// Not in permitShare: Unshare uses it, and an owner may take back a share it no longer holds.
	if err := s.permit(ctx, caller, inbox, perm); err != nil {
		return err
	}
	if identities == nil {
		return fmt.Errorf("%w: credentials are not configured", ErrInvalid)
	}
	found, err := identities.Exists(agent)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: no agent named %s", ErrNotFound, agent)
	}
	if err := s.writeShare(ctx, caller, inbox, agent, perm); err != nil {
		return err
	}
	return s.record(ctx, caller, "inbox.share", agent+" "+inbox+" "+string(perm))
}

// Unshare removes perm on inbox from agent. The same callers and permissions as Share apply.
// A grant that is already gone is still a success.
func (s *Service) Unshare(ctx context.Context, caller Caller, inbox, agent string, perm Permission) error {
	if err := s.permitShare(ctx, caller, inbox, agent, perm); err != nil {
		return err
	}
	if s.db != nil {
		if err := s.db.DeleteGrant(ctx, agent, inbox, string(perm)); err != nil {
			return err
		}
	} else {
		s.mu.Lock()
		kept := s.grants[:0]
		for _, item := range s.grants {
			if item.agent != agent || item.inbox != inbox || item.perm != perm {
				kept = append(kept, item)
			}
		}
		s.grants = kept
		s.mu.Unlock()
	}
	return s.record(ctx, caller, "inbox.unshare", agent+" "+inbox+" "+string(perm))
}

func (s *Service) permitShare(ctx context.Context, caller Caller, inbox, agent string, perm Permission) error {
	if inbox == "" || inbox == provisionScope {
		return fmt.Errorf("%w: a share names one inbox id", ErrInvalid)
	}
	if err := s.permit(ctx, caller, inbox, PermOwner); err != nil {
		return err
	}
	if !knownPermission(perm) {
		return fmt.Errorf("%w: permission %q is not known", ErrInvalid, perm)
	}
	if !sharePerms[perm] {
		return fmt.Errorf("%w: an owner shares read, send, reply, or delete, not %s", ErrForbidden, perm)
	}
	if agent == "" || agent == caller.Agent {
		return fmt.Errorf("%w: a share names another agent", ErrInvalid)
	}
	return nil
}

func (s *Service) writeShare(ctx context.Context, caller Caller, inbox, agent string, perm Permission) error {
	owner := caller.Agent
	if caller.Operator {
		owner = ""
	}
	if s.db != nil {
		err := s.db.ShareGrant(ctx, owner, string(PermOwner), agent, inbox, string(perm))
		if errors.Is(err, store.ErrNotHeld) {
			return ErrForbidden
		}
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	owns, holds, exists := owner == "", owner == "", false
	for _, item := range s.grants {
		owns = owns || item.agent == owner && item.inbox == inbox && item.perm == PermOwner
		holds = holds || item.agent == owner && item.inbox == inbox && item.perm == perm
		exists = exists || item.agent == agent && item.inbox == inbox && item.perm == perm
	}
	if !owns || !holds {
		return ErrForbidden
	}
	if !exists {
		s.grants = append(s.grants, grant{agent: agent, inbox: inbox, perm: perm})
	}
	return nil
}

// Me is what a caller may read about itself.
type Me struct {
	Agent    string `json:"agent,omitempty"`
	Operator bool   `json:"operator,omitempty"`
	// Label is the label an agent gave itself when it registered with the connect code.
	Label string `json:"label,omitempty"`
	// CreateInboxes is true when the agent holds inbox:create.
	CreateInboxes bool `json:"createInboxes"`
	// InboxLimit is how many inboxes the agent may own. InboxesOwned is how many it owns.
	InboxLimit   int `json:"inboxLimit"`
	InboxesOwned int `json:"inboxesOwned"`
	// InboxDaily and DomainDaily are the daily send limits per inbox and per sender domain.
	InboxDaily  int `json:"inboxDailySends"`
	DomainDaily int `json:"domainDailySends"`
	// StorageQuotaBytes is the server default storage cap for a new inbox. Zero is no cap.
	StorageQuotaBytes int64 `json:"storageQuotaBytes"`
	// Domains are the domains the caller may create inboxes in, the primary domain first.
	// An agent sees the domains that are open to agents, and none when it may not create inboxes.
	Domains []string `json:"domains"`
}

// WhoAmI returns the caller's own id and limits. It holds no secret and names no inbox.
func (s *Service) WhoAmI(ctx context.Context, caller Caller) (Me, error) {
	me := Me{
		Agent: caller.Agent, Operator: caller.Operator,
		InboxDaily: s.inboxDaily, DomainDaily: s.domainDaily, StorageQuotaBytes: s.storageQuota,
	}
	if caller.Operator {
		domains, err := s.usableDomains(ctx, caller, true)
		if err != nil {
			return Me{}, err
		}
		me.Domains = domains
		return me, nil
	}
	if caller.Agent == "" {
		return Me{}, ErrForbidden
	}
	create, err := s.allowed(ctx, caller, provisionScope, PermCreate)
	if err != nil {
		return Me{}, err
	}
	provision := create
	if !provision {
		if provision, err = s.allowed(ctx, caller, provisionScope, PermProvision); err != nil {
			return Me{}, err
		}
	}
	if me.Domains, err = s.usableDomains(ctx, caller, provision); err != nil {
		return Me{}, err
	}
	owned, err := s.ownedCount(ctx, caller.Agent)
	if err != nil {
		return Me{}, err
	}
	reg, registered, err := s.registeredAgent(ctx, caller.Agent)
	if err != nil {
		return Me{}, err
	}
	me.CreateInboxes = create
	me.InboxLimit = s.inboxLimit
	if registered {
		me.Label = reg.Label
		me.InboxLimit = reg.InboxLimit
	}
	me.InboxesOwned = owned
	return me, nil
}
