// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/keystonelabs-hub/inbai/internal/mailbackend"
	"github.com/keystonelabs-hub/inbai/internal/store"
)

// errConnectionsNeedDatabase maps to ErrUnsupported, which transports answer with 501.
type errConnectionsNeedDatabase struct{}

func (errConnectionsNeedDatabase) Error() string {
	return "connections need PostgreSQL: start inbaid with INBAI_DATABASE_URL"
}

func (errConnectionsNeedDatabase) Is(target error) bool { return target == ErrUnsupported }

// ListConnections returns the connections sign-in made, revoked ones included, in id order.
// agent, when not empty, keeps one agent's connections. Only an operator may list them. next
// is the last returned id when another page remains.
func (s *Service) ListConnections(ctx context.Context, caller Caller, agent string, page mailbackend.Page) ([]store.Connection, string, error) {
	if !caller.Operator {
		return nil, "", ErrForbidden
	}
	size, err := page.Bound()
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if s.db == nil {
		return nil, "", errConnectionsNeedDatabase{}
	}
	rows, err := s.db.Connections(ctx, strings.TrimSpace(agent), page.After, size+1)
	if err != nil {
		return nil, "", err
	}
	var next string
	if len(rows) > size {
		rows = rows[:size]
		next = rows[len(rows)-1].ID
	}
	return rows, next, nil
}

// RevokeConnection revokes a connection and deletes its refresh tokens. The client's next
// refresh and next call with an access token are refused; the agent, its inboxes, and its other
// connections stay. Only an operator may revoke one. A connection that is already revoked is
// still a success. The audit row is written after the revocation is stored.
func (s *Service) RevokeConnection(ctx context.Context, caller Caller, id string) (store.Connection, error) {
	if !caller.Operator {
		return store.Connection{}, ErrForbidden
	}
	if strings.TrimSpace(id) == "" {
		return store.Connection{}, fmt.Errorf("%w: connection id is empty", ErrInvalid)
	}
	if s.db == nil {
		return store.Connection{}, errConnectionsNeedDatabase{}
	}
	conn, found, err := s.db.RevokeConnection(ctx, id, s.now().UTC())
	if err != nil {
		return store.Connection{}, err
	}
	if !found {
		return store.Connection{}, fmt.Errorf("%w: no connection has id %s", ErrNotFound, id)
	}
	if err := s.record(context.WithoutCancel(ctx), caller, "connection.revoke", connectionTarget(conn)); err != nil {
		return conn, err
	}
	return conn, nil
}

// ConnectionRevokedForReuse writes the audit row for a connection the token endpoint revoked
// because an authorization code or a refresh token was presented again. The actor is the
// connection's agent. reason holds no secret. A failure to write is logged, not returned.
func (s *Service) ConnectionRevokedForReuse(ctx context.Context, conn store.Connection, reason string) {
	target := connectionTarget(conn) + ": " + reason
	if err := s.record(context.WithoutCancel(ctx), Caller{Agent: conn.Agent}, "connection.revoke", target); err != nil {
		s.logger().Warn("a connection was revoked, but its audit row was not written", "connection", conn.ID, "error", err.Error())
	}
}

func connectionTarget(conn store.Connection) string {
	return conn.ID + " " + strconv.Quote(conn.ClientHost)
}
