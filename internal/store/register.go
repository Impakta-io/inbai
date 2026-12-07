// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultAgentLimit is how many agents may register while the operator has set no other
// limit. It is also the column default of connect_code.agent_limit.
const DefaultAgentLimit = 100

// ErrAgentLimit is returned by RegisterAgent when as many agents have registered as the limit.
var ErrAgentLimit = errors.New("registered agent limit reached")

// ErrNameTaken is returned by RegisterAgent when a credential, key, registration, grant,
// or suspension already names the agent.
var ErrNameTaken = errors.New("agent name is taken")

// ErrCodeChanged is returned by RegisterAgent when the connect code is not the one the
// registration presented, or registration is off. Either changed after the code was checked.
var ErrCodeChanged = errors.New("connect code changed")

// ConnectState is the server's connect code and registration counts. Hash is the SHA-256
// hash of the code and is empty when no code was made. RotatedAt is zero then.
// Failures counts every code refused since the database was created.
type ConnectState struct {
	Hash       []byte
	Enabled    bool
	AgentLimit int
	RotatedAt  time.Time
	Failures   int64
	Agents     int
}

// Registration is one agent that registers with the connect code. CodeHash is the hash of
// the code it presented. GrantInbox and GrantPermission are the one grant it receives.
// SignIn, when set, is the sign-in that registers it: its connection and authorization code
// are written in the same transaction, for the same agent.
type Registration struct {
	Agent           string
	Label           string
	InboxLimit      int
	CodeHash        []byte
	GrantInbox      string
	GrantPermission string
	At              time.Time
	SignIn          *SignIn
}

// RegisteredAgent is one agent that registered with the connect code.
type RegisteredAgent struct {
	Agent      string    `json:"agent"`
	Label      string    `json:"label"`
	Created    time.Time `json:"createdAt"`
	InboxLimit int       `json:"inboxLimit"`
}

// AgentRow is one agent as the operator lists it. Registered is true when it registered
// with the connect code; Label and Created are set only then.
type AgentRow struct {
	Agent        string
	Label        string
	Created      time.Time
	Registered   bool
	Suspended    bool
	InboxesOwned int
}

// ConnectState reads the connect code row and the number of registered agents in one query.
// With no row, the state is on, has no code, and has the default limit.
func (p *Postgres) ConnectState(ctx context.Context) (ConnectState, error) {
	found, err := p.LookupCode(ctx, nil, time.Time{})
	return found.Connect, err
}

// CodeLookup is what LookupCode found for one presented code. Reconnect is true when a
// reconnect code has the presented hash, is unused, has not expired, and its agent is not
// suspended.
type CodeLookup struct {
	Connect   ConnectState
	Reconnect bool
}

// LookupCode reads, in one query, the connect code state as ConnectState does and whether a
// reconnect code that can be used at at has hash. A nil hash matches no reconnect code. The
// query is the same whatever the hash is, so a wrong code costs the same round trip as either
// kind of right one.
func (p *Postgres) LookupCode(ctx context.Context, hash []byte, at time.Time) (CodeLookup, error) {
	var found CodeLookup
	state := &found.Connect
	var rotated *time.Time
	err := p.pool.QueryRow(ctx, `
SELECT c.code_hash, COALESCE(c.enabled, true), COALESCE(c.agent_limit, $1), c.rotated_at,
       COALESCE(c.failures, 0), (SELECT count(*) FROM registered_agent),
       EXISTS(SELECT 1 FROM reconnect_code r
              WHERE r.code_hash = $2 AND r.used_at IS NULL AND r.expires_at > $3
                AND NOT EXISTS (SELECT 1 FROM agent_suspension s WHERE s.agent = r.agent))
FROM (SELECT 1) AS one LEFT JOIN connect_code c ON c.id = 1`, DefaultAgentLimit, hash, at).
		Scan(&state.Hash, &state.Enabled, &state.AgentLimit, &rotated, &state.Failures, &state.Agents, &found.Reconnect)
	if err != nil {
		return CodeLookup{}, err
	}
	if rotated != nil {
		state.RotatedAt = *rotated
	}
	return found, nil
}

// RotateConnectCode stores hash as the connect code, in place of any earlier one, and
// leaves registration on or off as it was. The code it replaces stops working at once.
func (p *Postgres) RotateConnectCode(ctx context.Context, hash []byte, at time.Time) error {
	_, err := p.pool.Exec(ctx, `
INSERT INTO connect_code (id, code_hash, rotated_at) VALUES (1, $1, $2)
ON CONFLICT (id) DO UPDATE SET code_hash = EXCLUDED.code_hash, rotated_at = EXCLUDED.rotated_at`, hash, at)
	return err
}

// FirstConnectCode stores hash as the connect code only when the server has none, and
// records it in the audit log as actor in the same transaction. created is false, and
// nothing changes, when a code already exists.
func (p *Postgres) FirstConnectCode(ctx context.Context, hash []byte, at time.Time, actor, action, target string) (created bool, err error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
INSERT INTO connect_code (id, code_hash, rotated_at) VALUES (1, $1, $2)
ON CONFLICT (id) DO UPDATE SET code_hash = EXCLUDED.code_hash, rotated_at = EXCLUDED.rotated_at
WHERE connect_code.code_hash IS NULL`, hash, at)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_event (actor, action, target) VALUES ($1, $2, $3)`, actor, action, target); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// SetConnectEnabled turns registration with the connect code on or off.
func (p *Postgres) SetConnectEnabled(ctx context.Context, on bool) error {
	_, err := p.pool.Exec(ctx, `
INSERT INTO connect_code (id, enabled) VALUES (1, $1)
ON CONFLICT (id) DO UPDATE SET enabled = EXCLUDED.enabled`, on)
	return err
}

// SetAgentLimit sets how many agents may register. Zero is no limit.
func (p *Postgres) SetAgentLimit(ctx context.Context, limit int) error {
	_, err := p.pool.Exec(ctx, `
INSERT INTO connect_code (id, agent_limit) VALUES (1, $1)
ON CONFLICT (id) DO UPDATE SET agent_limit = EXCLUDED.agent_limit`, limit)
	return err
}

// ConnectFailure counts one refused code, in one statement. The first refusal in a minute
// later than the last minute that had one also writes an audit row as actor with action,
// whose target is the number of codes refused so far; logged reports that. minute is the
// caller's clock truncated to the minute. The stored minute only moves forward, so a
// process whose clock is behind never writes a second row for a minute, and several
// processes on one database write at most one row a minute between them.
func (p *Postgres) ConnectFailure(ctx context.Context, minute time.Time, actor, action string) (logged bool, err error) {
	err = p.pool.QueryRow(ctx, `
WITH counted AS (
    INSERT INTO connect_code (id, failures, failure_minute, minute_failures) VALUES (1, 1, $1, 1)
    ON CONFLICT (id) DO UPDATE SET
        failures = connect_code.failures + 1,
        minute_failures = CASE
            WHEN connect_code.failure_minute IS NULL OR EXCLUDED.failure_minute > connect_code.failure_minute THEN 1
            ELSE connect_code.minute_failures + 1 END,
        failure_minute = GREATEST(connect_code.failure_minute, EXCLUDED.failure_minute)
    RETURNING failures, minute_failures
), audited AS (
    INSERT INTO audit_event (actor, action, target)
    SELECT $2, $3, failures || ' refused in total' FROM counted WHERE minute_failures = 1
    RETURNING 1
)
SELECT EXISTS(SELECT 1 FROM audited)`, minute.UTC().Truncate(time.Minute), actor, action).Scan(&logged)
	return logged, err
}

// lockRegistration serializes registrations, so two cannot both pass the agent limit.
func lockRegistration(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('registered_agent'), 0)`)
	return err
}

// RegisterAgent records a registered agent and its one grant, in one transaction that takes
// a lock every registration takes. Inside it the presented code must still be the code and
// registration still on, or the result is ErrCodeChanged. Fewer agents than the limit may
// have registered, or the result is ErrAgentLimit; a limit of zero is no limit. No
// credential, key, registration, grant, or suspension may name the agent yet, or the
// result is ErrNameTaken. Nothing is written on an error.
func (p *Postgres) RegisterAgent(ctx context.Context, reg Registration) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockRegistration(ctx, tx); err != nil {
		return err
	}
	var current bool
	var limit, count int
	var taken bool
	err = tx.QueryRow(ctx, `
SELECT COALESCE(c.enabled AND c.code_hash = $1, false), COALESCE(c.agent_limit, $2),
       (SELECT count(*) FROM registered_agent),
       EXISTS(SELECT 1 FROM agent_credential WHERE agent = $3)
    OR EXISTS(SELECT 1 FROM agent_key WHERE agent = $3)
    OR EXISTS(SELECT 1 FROM registered_agent WHERE agent = $3)
    OR EXISTS(SELECT 1 FROM oauth_connection WHERE agent = $3)
    OR EXISTS(SELECT 1 FROM access_grant WHERE agent = $3)
    OR EXISTS(SELECT 1 FROM agent_suspension WHERE agent = $3)
FROM (SELECT 1) AS one LEFT JOIN connect_code c ON c.id = 1`, reg.CodeHash, DefaultAgentLimit, reg.Agent).
		Scan(&current, &limit, &count, &taken)
	if err != nil {
		return err
	}
	switch {
	case !current:
		return ErrCodeChanged
	case limit > 0 && count >= limit:
		return ErrAgentLimit
	case taken:
		return ErrNameTaken
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO registered_agent (agent, label, created_at, inbox_limit) VALUES ($1, $2, $3, $4)`,
		reg.Agent, reg.Label, reg.At, reg.InboxLimit); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO access_grant (agent, inbox, permission) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		reg.Agent, reg.GrantInbox, reg.GrantPermission); err != nil {
		return err
	}
	if reg.SignIn != nil {
		if err := saveSignIn(ctx, tx, reg.Agent, *reg.SignIn); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ForgetRegistration removes a registration and every grant of the agent. It undoes a
// registration whose agent key could not be issued, before the agent could use it.
func (p *Postgres) ForgetRegistration(ctx context.Context, agent string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM registered_agent WHERE agent = $1`, agent); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM access_grant WHERE agent = $1`, agent); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RegisteredAgent returns the agent's registration. ok is false when it did not register.
func (p *Postgres) RegisteredAgent(ctx context.Context, agent string) (RegisteredAgent, bool, error) {
	var reg RegisteredAgent
	err := p.pool.QueryRow(ctx, `
SELECT agent, label, created_at, inbox_limit FROM registered_agent WHERE agent = $1`, agent).
		Scan(&reg.Agent, &reg.Label, &reg.Created, &reg.InboxLimit)
	if errors.Is(err, pgx.ErrNoRows) {
		return RegisteredAgent{}, false, nil
	}
	if err != nil {
		return RegisteredAgent{}, false, err
	}
	return reg, true, nil
}

// Agents lists the agents a client credential that is not an operator's, an agent key, a
// registration, or a sign-in connection names, ordered by name, after the name after, at most limit of them.
// InboxesOwned counts the agent's grants of ownerPermission.
func (p *Postgres) Agents(ctx context.Context, ownerPermission, after string, limit int) ([]AgentRow, error) {
	rows, err := p.pool.Query(ctx, `
WITH names AS (
    SELECT agent FROM agent_credential WHERE NOT operator
    UNION SELECT agent FROM agent_key
    UNION SELECT agent FROM registered_agent
    UNION SELECT agent FROM oauth_connection
)
SELECT n.agent, COALESCE(r.label, ''), r.created_at, r.agent IS NOT NULL,
       EXISTS(SELECT 1 FROM agent_suspension s WHERE s.agent = n.agent),
       (SELECT count(*) FROM access_grant g WHERE g.agent = n.agent AND g.permission = $1)
FROM names n LEFT JOIN registered_agent r ON r.agent = n.agent
WHERE n.agent > $2
ORDER BY n.agent
LIMIT $3`, ownerPermission, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AgentRow, error) {
		var item AgentRow
		var created *time.Time
		err := row.Scan(&item.Agent, &item.Label, &created, &item.Registered, &item.Suspended, &item.InboxesOwned)
		if created != nil {
			item.Created = *created
		}
		return item, err
	})
}

func readRegistrations(ctx context.Context, tx pgx.Tx, snap *Snapshot) error {
	rows, err := tx.Query(ctx, `SELECT agent, label, created_at, inbox_limit FROM registered_agent ORDER BY agent`)
	if err != nil {
		return err
	}
	regs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RegisteredAgent, error) {
		var reg RegisteredAgent
		err := row.Scan(&reg.Agent, &reg.Label, &reg.Created, &reg.InboxLimit)
		return reg, err
	})
	if err != nil {
		return err
	}
	snap.Registrations = append(snap.Registrations, regs...)
	var code ConnectCodeRow
	var rotated *time.Time
	err = tx.QueryRow(ctx, `SELECT code_hash, enabled, agent_limit, rotated_at, failures FROM connect_code WHERE id = 1`).
		Scan(&code.Hash, &code.Enabled, &code.AgentLimit, &rotated, &code.Failures)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if rotated != nil {
		code.RotatedAt = *rotated
	}
	snap.ConnectCode = &code
	return nil
}

// writeRegistrations restores the registrations, which writeGrants emptied with the other
// credentials, and the connect code when the file has one.
func writeRegistrations(ctx context.Context, tx pgx.Tx, snap Snapshot) error {
	for _, reg := range snap.Registrations {
		if _, err := tx.Exec(ctx, `INSERT INTO registered_agent (agent, label, created_at, inbox_limit) VALUES ($1, $2, $3, $4)`,
			reg.Agent, reg.Label, reg.Created, reg.InboxLimit); err != nil {
			return err
		}
	}
	code := snap.ConnectCode
	if code == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM connect_code`); err != nil {
		return err
	}
	var hash []byte
	var rotated any
	if len(code.Hash) > 0 {
		hash = code.Hash
	}
	if !code.RotatedAt.IsZero() {
		rotated = code.RotatedAt
	}
	_, err := tx.Exec(ctx, `INSERT INTO connect_code (id, code_hash, enabled, agent_limit, rotated_at, failures) VALUES (1, $1, $2, $3, $4, $5)`,
		hash, code.Enabled, code.AgentLimit, rotated, code.Failures)
	return err
}
