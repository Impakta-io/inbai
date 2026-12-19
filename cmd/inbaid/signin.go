// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"strings"
	"time"

	"github.com/keystonelabs-hub/inbai/internal/auth"
	"github.com/keystonelabs-hub/inbai/internal/events"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// documentFetchTimeout bounds one client metadata document fetch, connection included.
const documentFetchTimeout = 5 * time.Second

// newClients is client identification for sign-in. Metadata documents are fetched with the
// client that delivers webhooks, built without the operator's private-address setting: it
// connects only to public addresses, checked when it dials, follows no redirect, and ignores
// proxy variables.
func newClients(db *store.Postgres, getenv func(string) string) (*auth.Clients, error) {
	hosts, err := redirectHosts(getenv)
	if err != nil {
		return nil, err
	}
	fetch := events.NewWebhookClient(false)
	fetch.Timeout = documentFetchTimeout
	return auth.NewClients(db, fetch, hosts), nil
}

// redirectHosts reads INBAI_OAUTH_REDIRECT_HOSTS: host names, separated by commas, that a
// sign-in may send a person back to. Empty allows any host.
func redirectHosts(getenv func(string) string) ([]string, error) {
	if getenv == nil {
		return nil, nil
	}
	var hosts []string
	for _, field := range strings.Split(getenv("INBAI_OAUTH_REDIRECT_HOSTS"), ",") {
		host := strings.ToLower(strings.TrimSpace(field))
		if host == "" {
			continue
		}
		if strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789.-:[]") != "" {
			return nil, errors.New("INBAI_OAUTH_REDIRECT_HOSTS must be host names separated by commas, such as claude.ai,chatgpt.com")
		}
		hosts = append(hosts, strings.Trim(host, "[]"))
	}
	return hosts, nil
}
