// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/keystonelabs-hub/inbai/internal/store"
)

// ErrDomainsUnavailable is returned when the domain list is asked for on a server without a
// database. Such a server serves its primary domain only.
var ErrDomainsUnavailable = errors.New("the domain list needs PostgreSQL: without it this server serves its config domain only")

// domainStore is the domain list. It is the database: a service without one has no list.
// Tests replace it with a list in memory.
type domainStore interface {
	AddDomain(ctx context.Context, name string) error
	SaveDomain(ctx context.Context, name string, open bool) error
	Domain(ctx context.Context, name string) (open, ok bool, err error)
	ListDomains(ctx context.Context) ([]store.DomainRow, error)
}

// Domain is one mail domain inboxes can be created in.
// Open is true when an agent may create inboxes in it. Primary marks the config domain.
type Domain struct {
	Name    string `json:"name"`
	Open    bool   `json:"open"`
	Primary bool   `json:"primary,omitempty"`
}

// SetPrimaryDomain names the config domain. An inbox created with no domain is in it, it
// needs no row in the domain list, and it is open to agents until SetDomain closes it.
// Call it before the service handles requests and before a worker runs jobs. A call that
// names the domain already set writes nothing, so it is safe while they run.
func (s *Service) SetPrimaryDomain(name string) {
	if name = strings.ToLower(strings.TrimSpace(name)); name != s.primary {
		s.primary = name
	}
}

// mailDomainName normalizes and checks a domain name. It is lower case, at most 253 characters,
// and two or more labels of a-z, 0-9, and '-'. A label is 1 to 63 characters and does not
// start or end with '-'. The last label has a letter, so an IP address is not a domain name.
func mailDomainName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	labels := strings.Split(name, ".")
	valid := len(name) <= 253 && len(labels) >= 2
	for _, label := range labels {
		valid = valid && label != "" && len(label) <= 63 && label[0] != '-' && label[len(label)-1] != '-'
		for i := 0; valid && i < len(label); i++ {
			valid = alnum(label[i]) || label[i] == '-'
		}
	}
	if valid {
		valid = strings.ContainsAny(labels[len(labels)-1], "abcdefghijklmnopqrstuvwxyz")
	}
	if !valid {
		return "", fmt.Errorf("%w: domain is not a domain name", ErrInvalid)
	}
	return name, nil
}

// listedDomain reads one row of the domain list. It reads the database on every call, so a
// change another inbaid made applies to the next request. Without a database the list is empty.
func (s *Service) listedDomain(ctx context.Context, name string) (open, listed bool, err error) {
	if s.domainList == nil || name == "" {
		return false, false, nil
	}
	return s.domainList.Domain(ctx, name)
}

// createDomain decides whether caller may create an inbox in the domain a request asked for.
// It is the only place that decides this. CreateInbox, createOwned, and Generate call it
// before an Idempotency-Key is reserved and before the mail server is called.
// asked is empty for the primary domain. The answer is the normalized name, or empty for the
// primary domain.
//
// An operator may use the primary domain and any domain on the list. A name that is not on
// the list is ErrInvalid. An agent may use a domain that is open: the primary domain until a
// row closes it, and any other domain only while its row says open. Every other name is
// ErrForbidden with one text, so an agent cannot tell a domain that is operator-only from one
// the server does not have. The caller's grant to create inboxes is checked before this.
func (s *Service) createDomain(ctx context.Context, caller Caller, asked string) (string, error) {
	name := ""
	if strings.TrimSpace(asked) != "" {
		var err error
		if name, err = mailDomainName(asked); err != nil {
			return "", err
		}
	}
	if name == s.primary {
		name = ""
	}
	row := name
	if row == "" {
		row = s.primary
	}
	open, listed, err := s.listedDomain(ctx, row)
	if err != nil {
		return "", err
	}
	if caller.Operator {
		if name != "" && !listed {
			return "", fmt.Errorf("%w: domain %s has not been added to this server", ErrInvalid, name)
		}
		return name, nil
	}
	if name == "" {
		open = open || !listed
	}
	if !open {
		if strings.TrimSpace(asked) == "" {
			return "", errDefaultDomainClosed
		}
		return "", notOpen(row)
	}
	return name, nil
}

// errDefaultDomainClosed is the answer an agent gets when it named no domain and the primary
// domain is closed. It carries no domain name: the caller did not type one, so the answer
// must not tell it one.
var errDefaultDomainClosed = fmt.Errorf("%w: the default domain is not open to agents on this server", ErrForbidden)

// notOpen is the one answer an agent gets for a domain it named and may not create inboxes
// in. It repeats only the name the caller typed.
func notOpen(name string) error {
	return fmt.Errorf("%w: domain %s is not open to agents on this server", ErrForbidden, name)
}

// placed returns the full name of the domain createDomain answered with: the primary
// domain's name for an empty one.
func (s *Service) placed(domain string) string {
	if domain == "" {
		return s.primary
	}
	return domain
}

// specDomain is the InboxSpec.Domain for a full domain name: empty for the primary domain.
func (s *Service) specDomain(full string) string {
	if full == s.primary {
		return ""
	}
	return full
}

// addressIn is local in the domain createDomain answered with. A service that was given no
// primary domain returns the local part alone for it, as ListInboxes does.
func (s *Service) addressIn(local, domain string) string {
	local = strings.ToLower(strings.TrimSpace(local))
	if domain = s.placed(domain); domain == "" {
		return local
	}
	return local + "@" + domain
}

// SetDomain adds a mail domain to the list, and opens or closes it to agents when open is
// not nil. Only an operator may do that. A domain that is new to the list is operator-only
// until it is opened, and a nil open leaves a domain already on the list as it is. The
// primary domain needs no row: it gets one when it is opened or closed.
// The mail server is not asked whether it has the domain. inbai domain add creates it there first.
// Closing a domain stops agents from creating inboxes in it and changes nothing else.
func (s *Service) SetDomain(ctx context.Context, caller Caller, name string, open *bool) (Domain, error) {
	if !caller.Operator {
		return Domain{}, ErrForbidden
	}
	if s.domainList == nil {
		return Domain{}, ErrDomainsUnavailable
	}
	name, err := mailDomainName(name)
	if err != nil {
		return Domain{}, err
	}
	primary := name == s.primary
	switch {
	case open != nil:
		if err := s.domainList.SaveDomain(ctx, name, *open); err != nil {
			return Domain{}, err
		}
		state := "operator-only"
		if *open {
			state = "open"
		}
		if err := s.record(ctx, caller, "domain.set", name+" "+state); err != nil {
			return Domain{}, err
		}
	case !primary:
		if err := s.domainList.AddDomain(ctx, name); err != nil {
			return Domain{}, err
		}
		if err := s.record(ctx, caller, "domain.add", name); err != nil {
			return Domain{}, err
		}
	}
	now, listed, err := s.domainList.Domain(ctx, name)
	if err != nil {
		return Domain{}, err
	}
	return Domain{Name: name, Open: now || (primary && !listed), Primary: primary}, nil
}

// ListDomains returns the primary domain, then the other domains on the list by name.
// Only an operator may read it. An agent reads the domains it may use from WhoAmI.
func (s *Service) ListDomains(ctx context.Context, caller Caller) ([]Domain, error) {
	if !caller.Operator {
		return nil, ErrForbidden
	}
	if s.domainList == nil {
		return nil, ErrDomainsUnavailable
	}
	return s.domains(ctx)
}

// domains is the primary domain, then the other domains on the list by name. Without a
// database it is the primary domain alone.
func (s *Service) domains(ctx context.Context) ([]Domain, error) {
	var out []Domain
	if s.primary != "" {
		out = append(out, Domain{Name: s.primary, Open: true, Primary: true})
	}
	if s.domainList == nil {
		return out, nil
	}
	rows, err := s.domainList.ListDomains(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Name == s.primary {
			out[0].Open = row.Open
			continue
		}
		out = append(out, Domain{Name: row.Name, Open: row.Open})
	}
	return out, nil
}

// usableDomains lists the domains WhoAmI shows caller, the primary domain first: every
// domain for an operator, and the open ones for an agent that may create inboxes. It follows
// the rule in createDomain and decides nothing itself.
func (s *Service) usableDomains(ctx context.Context, caller Caller, creates bool) ([]string, error) {
	names := []string{}
	if !caller.Operator && !creates {
		return names, nil
	}
	all, err := s.domains(ctx)
	if err != nil {
		return nil, err
	}
	for _, domain := range all {
		if caller.Operator || domain.Open {
			names = append(names, domain.Name)
		}
	}
	return names, nil
}
