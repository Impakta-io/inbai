// Copyright 2026 Impakta-io
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const snapshotVersion = 1

// CursorRow is the JMAP state stored for one inbox.
type CursorRow struct {
	Inbox   string `json:"inbox"`
	Address string `json:"address"`
	State   string `json:"state"`
}

// DeliveryRow is one webhook delivery, including whether it finished.
// Reason is why a failed delivery was dropped without being sent. An older file has none.
type DeliveryRow struct {
	ID             int64     `json:"id"`
	SubscriptionID string    `json:"subscriptionId"`
	EventID        int64     `json:"eventId"`
	Attempt        int       `json:"attempt"`
	Next           time.Time `json:"next"`
	Done           bool      `json:"done"`
	Failed         bool      `json:"failed"`
	Reason         string    `json:"reason,omitempty"`
}

// EventRow is one event and when it was logged. A file written before events had a time
// has no at, and the event counts from the restore when old events are pruned.
type EventRow struct {
	Record
	At time.Time `json:"at,omitzero"`
}

// legacyOperatorAgent is the agent name the server stored for an operator's subscription
// before subscriptions recorded who created them.
const legacyOperatorAgent = "operator"

// UnmarshalJSON reads a subscription from a backup. A file written before subscriptions
// recorded who created them has no operator field. Such a row counts as an operator's
// when its agent is legacyOperatorAgent, the same rule the database migration applies.
func (s *Subscription) UnmarshalJSON(raw []byte) error {
	type plain Subscription
	var row struct {
		plain
		Operator *bool `json:"operator"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&row); err != nil {
		return err
	}
	*s = Subscription(row.plain)
	if row.Operator != nil {
		s.Operator = *row.Operator
	} else {
		s.Operator = s.Agent == legacyOperatorAgent
	}
	return nil
}

// GrantRow is one inbox permission.
type GrantRow struct {
	Agent      string `json:"agent"`
	Inbox      string `json:"inbox"`
	Permission string `json:"permission"`
}

// QuotaRow is one daily send counter.
type QuotaRow struct {
	Bucket string `json:"bucket"`
	Used   int    `json:"used"`
}

// IdempotencyRow is one request key. State is IdempotencyDone or IdempotencyInProgress.
// RequestHash binds the key to the request that first used it.
// A file written before keys were reserved omits State, RequestHash, and ReservedAt.
// Such a row restores as done, with no hash, so a repeat of any request with that key is a success.
type IdempotencyRow struct {
	Kind        string    `json:"kind"`
	Key         string    `json:"key"`
	Payload     string    `json:"payload"`
	State       string    `json:"state,omitempty"`
	RequestHash string    `json:"requestHash,omitempty"`
	ReservedAt  time.Time `json:"reservedAt,omitzero"`
}

// JobSnap is one bulk-create job. Inboxes is the JSON array stored with the job.
// Agent is the agent that started it. A file written before jobs recorded their agent omits it,
// and such a job restores as one only an operator can read.
type JobSnap struct {
	ID      string          `json:"id"`
	Status  string          `json:"status"`
	Total   int             `json:"total"`
	Created int             `json:"created"`
	Error   string          `json:"error,omitempty"`
	Inboxes json.RawMessage `json:"inboxes"`
	Agent   string          `json:"agent,omitempty"`
}

// RetentionRow is the number of days one scope keeps mail. Zero disables deletion.
type RetentionRow struct {
	Scope string `json:"scope"`
	Days  int    `json:"days"`
}

// DomainRow is one mail domain inboxes can be created in. Open is true when agents may
// create inboxes in it. The config domain has a row only after it was opened or closed.
type DomainRow struct {
	Name    string    `json:"name"`
	Open    bool      `json:"open"`
	Created time.Time `json:"created"`
}

// AuditRow is one operator action. It does not contain secrets or message bodies.
type AuditRow struct {
	ID     int64     `json:"id"`
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target"`
}

// ClientRow is one hashed client credential. The plaintext secret is not stored.
type ClientRow struct {
	ID         string `json:"id"`
	Agent      string `json:"agent"`
	SecretHash []byte `json:"secretHash"`
	Operator   bool   `json:"operator"`
}

// ConnectCodeRow is the connect code in a backup: the hash, never the code. Hash is empty
// when no code was made, and RotatedAt is zero then.
type ConnectCodeRow struct {
	Hash       []byte    `json:"hash,omitempty"`
	Enabled    bool      `json:"enabled"`
	AgentLimit int       `json:"agentLimit"`
	RotatedAt  time.Time `json:"rotatedAt,omitzero"`
	Failures   int64     `json:"failures"`
}

// Snapshot is the inbAI database. Message bodies are not in it.
// A nil slice was written by an older file that did not include that table.
// An empty slice means the table was empty.
type Snapshot struct {
	Version       int              `json:"version"`
	Cursors       []CursorRow      `json:"cursors"`
	Events        []EventRow       `json:"events"`
	Subscriptions []Subscription   `json:"subscriptions"`
	Deliveries    []DeliveryRow    `json:"deliveries"`
	Suppressions  []Suppression    `json:"suppressions"`
	Grants        []GrantRow       `json:"grants"`
	Quotas        []QuotaRow       `json:"quotas"`
	Idempotency   []IdempotencyRow `json:"idempotency"`
	Jobs          []JobSnap        `json:"jobs"`
	Clients       []ClientRow      `json:"clients"`
	Suspensions   []string         `json:"suspensions"`
	Audits        []AuditRow       `json:"audits"`
	Retention     []RetentionRow   `json:"retention"`
	Allowlists    []AllowlistRow   `json:"allowlists"`
	SigningKey    []byte           `json:"signingKey"`
	Queue         []QueueJob       `json:"queue"`
	// Domains are the mail domains and whether each is open to agents. A file written before
	// the list existed has none, and the restore leaves the server's list as it is.
	Domains []DomainRow `json:"domains"`
	// Keys are agent keys by hash, never the keys. They are replaced with Clients and
	// Suspensions, so a file that has those but no keys leaves no key.
	Keys []KeyRow `json:"keys"`
	// Registrations are the agents that registered with the connect code. They are replaced
	// with Clients and Keys, so a file that has those but no registrations leaves none.
	Registrations []RegisteredAgent `json:"registrations"`
	// ConnectCode is the connect code by hash, never the code, with registration on or off,
	// the agent limit, and the count of refused codes. A file written before connect codes
	// has none, and the restore leaves the server's connect code as it is.
	ConnectCode *ConnectCodeRow `json:"connectCode,omitempty"`
	// OAuthClients are the clients that registered at POST /oauth/register, and Connections
	// the sign-ins, revoked ones included. They are replaced with Clients and Keys. A backup
	// holds no authorization code and no refresh token, and a restore deletes them, so every
	// client that signed in signs in again.
	OAuthClients []OAuthClient `json:"oauthClients"`
	Connections  []Connection  `json:"connections"`
	// EventSequence is the last event id handed out. Pruning can remove the newest events of
	// an idle server, so a restore starts new ids after this, never below a consumer's cursor.
	// An older file has none and the restore uses the highest event id in the file.
	EventSequence int64 `json:"eventSequence,omitempty"`
}

// Export copies the log. Postgres reads it in one transaction.
func (m *Memory) Export(context.Context) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	snap := emptySnapshot()
	for inbox, cur := range m.cursors {
		snap.Cursors = append(snap.Cursors, CursorRow{Inbox: inbox, Address: cur.address, State: cur.state})
	}
	sort.Slice(snap.Cursors, func(i, j int) bool { return snap.Cursors[i].Inbox < snap.Cursors[j].Inbox })
	for _, event := range m.events {
		snap.Events = append(snap.Events, EventRow{Record: event.Record, At: event.at})
	}
	snap.EventSequence = m.nextEvent
	for _, sub := range m.subs {
		snap.Subscriptions = append(snap.Subscriptions, sub)
	}
	sort.Slice(snap.Subscriptions, func(i, j int) bool { return snap.Subscriptions[i].ID < snap.Subscriptions[j].ID })
	for _, item := range m.deliveries {
		snap.Deliveries = append(snap.Deliveries, DeliveryRow{
			ID: item.id, SubscriptionID: item.subID, EventID: item.eventID,
			Attempt: item.attempt, Next: item.next, Done: item.done, Failed: item.failed, Reason: item.reason,
		})
	}
	for address, reason := range m.blocked {
		snap.Suppressions = append(snap.Suppressions, Suppression{Address: address, Reason: reason})
	}
	sort.Slice(snap.Suppressions, func(i, j int) bool { return snap.Suppressions[i].Address < snap.Suppressions[j].Address })
	return snap, nil
}

// Import replaces the log with the snapshot.
func (m *Memory) Import(_ context.Context, snap Snapshot) error {
	if err := snap.check(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cursors = map[string]memCursor{}
	m.byAddress = map[string]string{}
	m.subs = map[string]Subscription{}
	m.blocked = map[string]string{}
	m.events = nil
	m.deliveries = nil
	m.nextEvent = 0
	m.nextDel = 0
	for _, cur := range snap.Cursors {
		address := strings.ToLower(strings.TrimSpace(cur.Address))
		m.cursors[cur.Inbox] = memCursor{address: address, state: cur.State}
		if address != "" {
			m.byAddress[address] = cur.Inbox
		}
	}
	m.sending = map[string]memSending{}
	m.nextEvent = snap.EventSequence
	restored := time.Now()
	for _, event := range snap.Events {
		at := event.At
		if at.IsZero() {
			at = restored
		}
		m.events = append(m.events, memEvent{Record: event.Record, at: at})
		if event.ID > m.nextEvent {
			m.nextEvent = event.ID
		}
	}
	for _, sub := range snap.Subscriptions {
		m.subs[sub.ID] = sub
	}
	for _, item := range snap.Deliveries {
		var finished time.Time
		if item.Done || item.Failed {
			finished = item.Next
		}
		m.deliveries = append(m.deliveries, memDelivery{
			id: item.ID, subID: item.SubscriptionID, eventID: item.EventID,
			attempt: item.Attempt, next: item.Next, done: item.Done, failed: item.Failed, reason: item.Reason,
			finished: finished,
		})
		if item.ID > m.nextDel {
			m.nextDel = item.ID
		}
	}
	for _, item := range snap.Suppressions {
		m.blocked[strings.ToLower(strings.TrimSpace(item.Address))] = item.Reason
	}
	return nil
}

// Encode writes a snapshot. The caller treats the bytes as a secret because webhook secrets are included.
func Encode(snap Snapshot) ([]byte, error) {
	if err := snap.check(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(snap); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Decode reads a snapshot.
func Decode(raw []byte) (Snapshot, error) {
	var snap Snapshot
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		return Snapshot{}, err
	}
	if err := snap.check(); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// eventShape reports whether an event's kind and message id fit together.
// A created or destroyed event names a message. A resync event names none.
func eventShape(event Record) bool {
	switch event.Kind {
	case "created", "destroyed":
		return event.MessageID != ""
	case "resync":
		return event.MessageID == ""
	}
	return false
}

func (s Snapshot) check() error {
	if s.Version != snapshotVersion {
		return fmt.Errorf("snapshot version %d is not supported", s.Version)
	}
	events := map[int64]struct{}{}
	for _, event := range s.Events {
		if event.ID <= 0 || event.Inbox == "" || !eventShape(event.Record) {
			return fmt.Errorf("event %d is incomplete", event.ID)
		}
		if _, dup := events[event.ID]; dup {
			return fmt.Errorf("event %d is duplicated", event.ID)
		}
		events[event.ID] = struct{}{}
	}
	subs := map[string]struct{}{}
	for _, sub := range s.Subscriptions {
		if sub.ID == "" || sub.Inbox == "" || sub.URL == "" || sub.Secret == "" {
			return fmt.Errorf("subscription %s is incomplete", sub.ID)
		}
		if _, dup := subs[sub.ID]; dup {
			return fmt.Errorf("subscription %s is duplicated", sub.ID)
		}
		subs[sub.ID] = struct{}{}
	}
	seen := map[int64]struct{}{}
	for _, item := range s.Deliveries {
		if item.ID <= 0 {
			return fmt.Errorf("delivery %d is incomplete", item.ID)
		}
		if _, dup := seen[item.ID]; dup {
			return fmt.Errorf("delivery %d is duplicated", item.ID)
		}
		seen[item.ID] = struct{}{}
		if _, ok := events[item.EventID]; !ok {
			return fmt.Errorf("delivery %d names missing event %d", item.ID, item.EventID)
		}
		if _, ok := subs[item.SubscriptionID]; !ok {
			return fmt.Errorf("delivery %d names missing subscription %s", item.ID, item.SubscriptionID)
		}
	}
	for _, grant := range s.Grants {
		if grant.Agent == "" || grant.Inbox == "" || grant.Permission == "" {
			return fmt.Errorf("grant for %s is incomplete", grant.Agent)
		}
	}
	for _, quota := range s.Quotas {
		if quota.Bucket == "" || quota.Used < 0 {
			return fmt.Errorf("quota %q is incomplete", quota.Bucket)
		}
	}
	for _, item := range s.Idempotency {
		if item.Kind == "" || item.Key == "" {
			return fmt.Errorf("idempotency key is incomplete")
		}
		if item.State != "" && item.State != IdempotencyDone && item.State != IdempotencyInProgress {
			return fmt.Errorf("idempotency key has unknown state %q", item.State)
		}
	}
	for _, job := range s.Jobs {
		if job.ID == "" || job.Status == "" {
			return fmt.Errorf("job %s is incomplete", job.ID)
		}
	}
	for _, client := range s.Clients {
		if client.ID == "" || client.Agent == "" || len(client.SecretHash) == 0 {
			return fmt.Errorf("client %s is incomplete", client.ID)
		}
	}
	for _, agent := range s.Suspensions {
		if agent == "" {
			return fmt.Errorf("suspension is incomplete")
		}
	}
	seenKeys := map[string]struct{}{}
	for _, key := range s.Keys {
		if key.ID == "" || key.Agent == "" || len(key.Hash) != 32 || key.Created.IsZero() {
			return fmt.Errorf("agent key %s is incomplete", key.ID)
		}
		if _, dup := seenKeys[key.ID]; dup {
			return fmt.Errorf("agent key %s is duplicated", key.ID)
		}
		seenKeys[key.ID] = struct{}{}
	}
	seenRegistrations := map[string]struct{}{}
	for _, reg := range s.Registrations {
		if reg.Agent == "" || reg.Created.IsZero() || reg.InboxLimit < 0 {
			return fmt.Errorf("registration %s is incomplete", reg.Agent)
		}
		if _, dup := seenRegistrations[reg.Agent]; dup {
			return fmt.Errorf("registration %s is duplicated", reg.Agent)
		}
		seenRegistrations[reg.Agent] = struct{}{}
	}
	seenOAuth := map[string]struct{}{}
	for _, client := range s.OAuthClients {
		if client.ID == "" || len(client.RedirectURIs) == 0 || client.Created.IsZero() {
			return fmt.Errorf("oauth client %s is incomplete", client.ID)
		}
		if _, dup := seenOAuth[client.ID]; dup {
			return fmt.Errorf("oauth client %s is duplicated", client.ID)
		}
		seenOAuth[client.ID] = struct{}{}
	}
	seenConnections := map[string]struct{}{}
	for _, conn := range s.Connections {
		if conn.ID == "" || conn.Agent == "" || conn.ClientID == "" || conn.ClientHost == "" || conn.Created.IsZero() {
			return fmt.Errorf("connection %s is incomplete", conn.ID)
		}
		if _, dup := seenConnections[conn.ID]; dup {
			return fmt.Errorf("connection %s is duplicated", conn.ID)
		}
		seenConnections[conn.ID] = struct{}{}
	}
	if code := s.ConnectCode; code != nil {
		if (len(code.Hash) != 0 && len(code.Hash) != 32) || code.AgentLimit < 0 || code.Failures < 0 {
			return fmt.Errorf("connect code is incomplete")
		}
	}
	seenAudit := map[int64]struct{}{}
	for _, row := range s.Audits {
		if row.ID <= 0 || row.Actor == "" || row.Action == "" || row.Target == "" || row.At.IsZero() {
			return fmt.Errorf("audit %d is incomplete", row.ID)
		}
		if _, dup := seenAudit[row.ID]; dup {
			return fmt.Errorf("audit %d is duplicated", row.ID)
		}
		seenAudit[row.ID] = struct{}{}
	}
	for _, row := range s.Retention {
		if row.Scope == "" || row.Days < 0 {
			return fmt.Errorf("retention %q is incomplete", row.Scope)
		}
	}
	seenDomains := map[string]struct{}{}
	for _, row := range s.Domains {
		if row.Name == "" || row.Created.IsZero() {
			return fmt.Errorf("domain %q is incomplete", row.Name)
		}
		if _, dup := seenDomains[row.Name]; dup {
			return fmt.Errorf("domain %s is duplicated", row.Name)
		}
		seenDomains[row.Name] = struct{}{}
	}
	for _, row := range s.Allowlists {
		if row.Inbox == "" || len(row.Senders) == 0 {
			return fmt.Errorf("allowlist %q is incomplete", row.Inbox)
		}
	}
	seenQueue := map[int64]struct{}{}
	for _, row := range s.Queue {
		if row.ID <= 0 || row.Kind == "" {
			return fmt.Errorf("queue job %d is incomplete", row.ID)
		}
		if _, dup := seenQueue[row.ID]; dup {
			return fmt.Errorf("queue job %d is duplicated", row.ID)
		}
		seenQueue[row.ID] = struct{}{}
	}
	return nil
}

func emptySnapshot() Snapshot {
	return Snapshot{
		Version:       snapshotVersion,
		Cursors:       []CursorRow{},
		Events:        []EventRow{},
		Subscriptions: []Subscription{},
		Deliveries:    []DeliveryRow{},
		Suppressions:  []Suppression{},
		Grants:        []GrantRow{},
		Quotas:        []QuotaRow{},
		Idempotency:   []IdempotencyRow{},
		Jobs:          []JobSnap{},
		Clients:       []ClientRow{},
		Suspensions:   []string{},
		Keys:          []KeyRow{},
		Registrations: []RegisteredAgent{},
		OAuthClients:  []OAuthClient{},
		Connections:   []Connection{},
		Audits:        []AuditRow{},
		Retention:     []RetentionRow{},
		Domains:       []DomainRow{},
		Allowlists:    []AllowlistRow{},
		SigningKey:    []byte{},
		Queue:         []QueueJob{},
	}
}
