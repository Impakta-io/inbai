Status: current

# Architecture

inbAI is a control plane in front of a mail server. It provisions domains and inboxes, holds agent identity and grants, enforces quotas, and delivers events. It does not implement SMTP, IMAP, or spam filtering.

`inbai init` creates the Stalwart domain, operator, and service account described below. Inbox and message commands call `inbaid`, and `inbaid` calls the service layer. The service layer calls the configured `MailBackend`: Stalwart over JMAP by default, or IMAP/SMTP when `INBAI_MAIL=imap`.

Grants are checked in that service layer. They are stored in PostgreSQL when `inbaid` has a database (`databaseUrl` in `config.json`, or `INBAI_DATABASE_URL`), or in memory without one.

How callers identify themselves:

- An operator uses the operator token, `operatorToken` in `config.json` or `INBAI_OPERATOR_TOKEN`, and can save it on another machine with `inbai login`.
- An agent uses an OAuth client credential, whose access token only names that agent, or an agent key.
- An agent with the server's connect code registers itself and gets a key.

MCP is served at `/mcp` and by `inbai mcp serve`.

## Components

```mermaid
flowchart LR
  operator[Operator CLI]
  agents[Agents]
  subgraph inbaid [inbaid replicas]
    transports["REST and MCP"]
    service["Service layer"]
    workers[Job workers]
    backend[MailBackend]
  end
  pg[(PostgreSQL)]
  stalwart[Stalwart]
  blobs[(Blob store)]
  relay[Optional SMTP relay]
  internet[Other mail servers]
  operator --> transports
  agents --> transports
  transports --> service
  service --> pg
  service --> backend
  workers --> pg
  workers --> backend
  workers -->|webhooks| agents
  backend -->|JMAP| stalwart
  stalwart -->|"ingest hint"| transports
  stalwart --> pg
  stalwart --> blobs
  stalwart --> relay
  stalwart --> internet
  internet --> stalwart
```

- `inbai` is the operator CLI. `init`, `domain add`, `domain relay`, and `doctor` talk to Stalwart. `domain add` for a domain other than the config domain also calls `inbaid`. `backup` and `restore` open the inbAI database, and so does `init` to store the first connect code. The other commands call the REST API on `inbaid`.
- `inbaid` is the server. REST and MCP are transports over one service layer.
- The service layer is the only place that checks grants.
- PostgreSQL holds inbAI state and the job queue. Stalwart holds messages.
- Stalwart Community Edition runs as its own process. inbAI reaches it only over JMAP. No Stalwart source is vendored or linked, and no Enterprise feature is required.

## Identity and isolation

Agents use OAuth 2.1 client credentials issued by `inbaid`. The operator uses one static operator token.

### Operator token

The operator token is at least 32 characters, and `inbai init` generates it or `INBAI_OPERATOR_TOKEN` sets it. `inbaid` compares it with the bearer token on each request. It is not exchanged and does not expire.

> [!WARNING]
> On a public host the operator routes answer from the internet, and the operator token is their only guard. See [What public mode puts on the internet](guides/public-host.md#what-public-mode-puts-on-the-internet).

### Agent credentials

An agent credential is a client ID and a secret. The secret is stored hashed and shown once.

The access token is short-lived, signed, and names this server as its audience. Any replica can verify it from the signature.

The token identifies the caller. Grants are read from PostgreSQL on every request, so a revocation takes effect immediately.

### Agent keys

An agent key is for a client that can only send one fixed header: `inbai_ak_` and 32 random bytes. PostgreSQL stores its SHA-256 hash, and `inbaid` looks the hash up on each request, so revoking the key or suspending its agent takes effect on the next request.

A key names an agent and never the operator, does not expire, and needs the database. The decision is in [ADR 0013](adr/0013-agent-keys.md).

### Connect code registration

An agent can also register itself at `POST /v1/register` with the server's connect code, 80 random bits that the operator hands out. PostgreSQL stores these in one row:

- the code's SHA-256 hash,
- whether registration is on,
- the agent limit,
- a count of refused codes.

`inbaid` hashes the presented code, reads that row, and compares the hashes in constant time before it decides. A wrong code and a code sent while registration is off follow the same path and get the same `401`.

Registration is never locked for everyone. One address that sends 10 refused credentials in a minute gets `429` until the minute has passed. One upsert counts the refusal and writes an audit row only for the first refusal in a minute, so several replicas write at most one row a minute between them.

An accepted code registers the agent in one transaction that holds an advisory lock. That transaction:

- checks the code again,
- counts registered agents against the limit,
- writes the registration and the `inbox:create` grant.

The server generates the agent id; nothing in the request names it. The agent then gets one agent key.

Registration needs the database and the Stalwart backend. The decision is in [ADR 0012](adr/0012-connect-code-registration.md).

### Hosted MCP clients

A hosted MCP client that signs in identifies itself with the `https` URL of a client ID metadata document or with an id it got from `POST /oauth/register`.

`inbaid` fetches a document with the client that delivers webhooks, built without the operator's private-address setting. That client:

- resolves the host, and refuses any address that is not public when it dials,
- follows no redirect,
- ignores proxy variables,
- reads at most 64 KiB,
- gives up after 5 seconds.

Fetched documents are kept in the process for 5 minutes to a day.

A registered client is a row in PostgreSQL with its redirect URIs and no secret. Registration has no budget per minute or per day; the table is what is bounded, at 10000 rows.

A registration into a full table runs in one transaction under an advisory lock that every `inbaid` process takes. It removes the oldest client that no sign-in used, whatever its age, and skips a client a sign-in is marking used at that moment. When a sign-in used every client it answers `429`.

A sign-in whose client was removed after the page checked it writes nothing and shows an error page. Redirect URIs are compared as whole strings.

### Inboxes and grants

The inbox is the isolation boundary. A grant is a tuple of agent, inbox, and permissions. One agent may hold many inboxes, and one inbox may be granted to many agents.

The permissions are `read`, `send`, `reply`, `delete`, `manage`, and `owner`. `owner` allows deleting and sharing that inbox and nothing else. A `reply` grant answers only the original message's sender.

Mail is always sent as the inbox: its own address, or another address the mail server lets that account send as.

Only an operator can create domains and inboxes, unless an agent is granted `inbox:create`, which makes it the owner of each inbox it creates up to a limit, or `inbox:provision`. An owner can share `read`, `send`, `reply`, or `delete` on its inbox with another agent. Every other grant comes from the operator.

Deleting an inbox removes every grant on it, with its webhooks, allowlist, retention setting, and event cursor, in one PostgreSQL transaction, so an account that later gets the same id starts with no access. Its events and audit rows stay.

### Workspace

Every row in the inbAI database stores `workspace_id`. This server has one workspace, `default`. There is no workspace command. The column is an inbAI value and does not use a Stalwart tenant.

### Sign-in by URL

Hosted MCP clients sign in with the authorization code grant and PKCE. This sign-in by URL is experimental. See [What beta promises](contributing/releasing.md#what-beta-promises).

There are no user accounts, no passwords, and no external identity provider. The sign-in page asks for the connect code, or a reconnect code that the operator made for one existing agent.

A correct connect code registers a new agent in the same transaction as registration with `POST /v1/register`. That transaction also writes a connection, which ties the client to the agent, and an authorization code.

The code is 32 random bytes. PostgreSQL stores its SHA-256 hash with the client, redirect URI, PKCE challenge, and resource it is bound to, and an expiry 60 seconds away.

The page is server-rendered HTML with no script. Its form carries a token, an HMAC under a key derived from the signing key, over the exact request parameters and an expiry ten minutes away, so a post can approve only the request the page showed. The decision is in [ADR 0014](adr/0014-authorization-code-sign-in.md).

### Token endpoint

The token endpoint redeems an authorization code in one transaction. The statement that reads the code marks it used, and the code's binding to client, redirect URI, PKCE challenge, and resource is checked in `internal/auth` against the row it returned. A code that was used before revokes its connection.

A refresh token is 32 random bytes with the prefix `inbai_rt_`, stored as a SHA-256 hash. Each refresh replaces it in one transaction, and a replaced token presented more than 30 seconds later revokes the connection.

Access tokens from these grants carry the connection id and name the MCP URL as their audience, so `/v1/*` rejects them. On `/mcp` one query checks that the connection is not revoked and its agent is not suspended.

These tokens never carry the operator flag, and a token that names the MCP URL with that flag is rejected.

## Mail

Each inbox is one account in the mail server. The service layer talks to a `MailBackend` interface.

- Stalwart is the implementation that provisions accounts.
- A second implementation reads an existing mailbox over IMAP and submits mail over SMTP. It does not create accounts. `inbaid` uses it when `INBAI_MAIL=imap`.

IMAP mode is experimental. See [What beta promises](contributing/releasing.md#what-beta-promises).

### Domain setup, delivery, and send limits

Domain setup prints the zone file Stalwart computes, including MX, SPF, DKIM, and DMARC. `inbai domain add` does that and checks the MX and TXT records.

`inbai doctor` also checks:

- reverse DNS,
- port 25,
- TLS on port 443 of the public API host (or of the mail host when no public URL is set),
- the Spamhaus ZEN and SpamCop blocklists.

Direct delivery is the default. `inbai domain relay` sends other domains through an authenticated SMTP relay, and `--off` restores MX delivery. The service account cannot change that route.

Sending has:

- quotas per inbox, per domain, and per workspace,
- a rate limit per recipient domain,
- a suppression list fed by hard bounces,
- a way to suspend an agent.

### Mail domains

One server serves several mail domains. The config domain is the primary one: it needs no setup beyond `inbai init`, and an inbox created without a domain goes there. `inbai domain add --domain example.org` creates another domain in Stalwart and puts it on a list in PostgreSQL.

A domain on the list is open to agents or operator-only, and a new one is operator-only until `inbai domain open`. The service layer reads the list on every inbox create, so a change applies to the next request on every replica, with no restart. Closing a domain stops agents from creating inboxes there and changes nothing for the inboxes it holds.

The operator creates inboxes in any domain on the list. An agent that may create inboxes creates them in open domains only, and a domain that is not open gets the same `403` as one the server does not have. Without a database the server has the primary domain only, and the domain routes answer `503`. The decision is in [ADR 0016](adr/0016-mail-domain-list.md).

### Headers and inbound mail

The API preserves `Message-ID`, `In-Reply-To`, and `References`. Inbound mail is untrusted input.

A message read includes `authentication` with SPF, DKIM, and DMARC results, and `spam` when the message is marked junk. The results come only from the top-most `Authentication-Results` header, when our own mail server wrote it at the top of the trace block.

Mail submitted on our own server carries no verified results. The rule is in [untrusted mail](agents/untrusted-mail.md). A result that was not recorded is absent.

An inbox can carry a sender allowlist. When it does, the same read includes `senderAllowed`. The list does not reject mail.

MCP results mark message bodies as external content.

## Events and jobs

### Event feed and webhooks

`GET /v1/events` long-polls an ordered, at-least-once feed for one inbox. `POST /v1/webhooks` registers a consumer. Deliveries are signed with `X-Inbai-Signature`.

Each process posts up to `INBAI_WEBHOOK_WORKERS` webhooks at once (default 16). A claim marks the webhook busy in PostgreSQL, so each webhook has at most one POST in flight across all replicas and a slow receiver delays only itself.

A failed delivery is retried after 30 seconds, 2 and 10 minutes, and 1, 6 and 24 hours, at a time stored with the delivery.

The record is a JMAP state cursor in PostgreSQL, in the database named by `INBAI_DATABASE_URL` or `databaseUrl` in `config.json`.

### Job queues

When that database is configured, these run from PostgreSQL queues claimed with `FOR UPDATE SKIP LOCKED`, so any `inbaid` replica can run them without running the same job twice:

- webhook deliveries,
- bulk generation,
- cursor sweeps,
- retention sweeps,
- an hourly prune.

The prune deletes, a thousand rows per statement:

| Rows | Deleted |
| --- | --- |
| Finished jobs | after a day |
| Failed jobs | after 7 days |
| Finished webhook deliveries | after `INBAI_DELIVERY_RETENTION_DAYS` (default 7) |
| Events | after `INBAI_EVENT_RETENTION_DAYS` (default 30) |
| Send counters | once their day or minute has passed |

### Ingest hint and bounces

`POST /v1/hooks/ingest` accepts a Stalwart `message-ingest` hint and matches the recipient address.

A `delivery.dsn-perm-fail` event suppresses that recipient, and a later send is rejected before quota is consumed. Temporary delivery failures are not recorded.

### What survives a stop

Stopping `inbaid` does not drop events, suppressions, grants, quota counters, idempotency keys, jobs, client credentials, or audit events that have been written.

Without a database the event routes answer 503, and grants, quotas, idempotency keys, jobs, credentials, and the audit log stay in that process.

### Listener and request logs

`/healthz`, `/readyz`, and `/metrics` are served on the same listener. The listener allows:

| Part | Time |
| --- | --- |
| Request headers | 10 seconds |
| The whole request | two minutes |
| The response | five minutes |

It closes a keep-alive connection that is idle for a minute.

Each request writes one JSON line to standard error with the time, request ID, method, path, status, and duration. The line does not include headers or the body.

When a request fails for a reason the caller is not shown, such as a backend or database error, the line also has an `error` field with the full error text. The caller gets that request ID in the problem `detail` instead of the text.

`/readyz` answers `503` with `event database is not reachable` and logs the ping error the same way.

A caller may send `X-Request-Id`. The response repeats that ID when it is a short token, and `inbaid` chooses one otherwise.

### Message retention

Message retention defaults to 30 days. In IMAP mode it defaults to zero, because those mailboxes already hold mail, and `INBAI_RETENTION_DAYS` turns it on.

`inbai retention` reads or changes that period for the server or one inbox. Zero keeps mail.

`inbaid` deletes a message once it is older than the period. A message with no received time is kept.

With a database, the period is in PostgreSQL. Without it, the period stays in that process and the config file still holds the server value.

## API

### Routes

`api/openapi.yaml` is the contract. `inbaid serve` listens on `127.0.0.1:8787` and serves:

- inbox create, list, delete, and bulk generate,
- message list, search, read, send, reply, delete, and attachment download.

Send and reply accept attachments. A generate of more than 50 addresses returns a job. With a database, that job is in PostgreSQL; without one the job stays in the server process.

The operator presents the operator token as a bearer token, and an agent presents its access token.

### Idempotency keys

Create, bulk generate, send, and reply accept an `Idempotency-Key`. A completed key returns the first result (a repeated queued generate returns the same job) and does not create or send again.

The key is held while the request runs and bound to the request, so a concurrent repeat is `409` and the same key with a different request is `422`.

A failed request releases the key, and a key left by a server that stopped is taken over after 10 minutes.

### Quotas

These are product defaults and can be overridden:

| Limit | Default | Override |
| --- | --- | --- |
| Send quota per inbox | 50 messages per day | `INBAI_QUOTA_INBOX_DAILY` |
| Send quota per sender domain | 500 per day | `INBAI_QUOTA_DOMAIN_DAILY` |
| Send quota per workspace | 5000 per day | `INBAI_QUOTA_WORKSPACE_DAILY` |
| Rate limit per recipient domain | 30 messages per minute | `INBAI_RATE_RECIPIENT_PER_MINUTE` |
| Disk storage quota per new inbox on Stalwart | 100 MiB | `INBAI_STORAGE_QUOTA_BYTES` |

### Errors and paging

Errors use RFC 9457 problem details.

List responses page with `limit` and an opaque `cursor`, and include `next` when another page remains.

### Counters and idempotency keys

With a database, quota counters and idempotency keys are in PostgreSQL. Without it they stay in the server process, an hourly sweep drops counters whose day or minute has passed, and an idempotency key is remembered for 24 hours where PostgreSQL keeps a finished key.

### Credentials and the signing key

Client credentials are in that same database when there is one. The signing key is stored there too, and another process that opens the database verifies the same tokens. `INBAI_SIGNING_KEY` must match the stored key when it is set.

`INBAI_SIGNING_KEY` must be at least 32 bytes and the operator token at least 32 characters, or `inbaid serve` exits with code 2. A key stored in the database that is shorter than 32 bytes also stops startup.

Without the database, a missing key is generated in memory and never printed, so access tokens stop working when the process restarts. Set `INBAI_SIGNING_KEY` to keep them.

### MCP transports

MCP tools are defined once and served two ways: Streamable HTTP at `/mcp` on `inbaid`, and stdio from `inbai mcp serve`. The HTTP transport has no protocol-level session, so it works behind a load balancer.

## Scaling rules

- With a database, `inbaid` keeps no state on disk or in memory between requests. Without one, the state named above stays in the process, so only one `inbaid` can run.
- Coordination goes through PostgreSQL.
- Stalwart is reached only through `MailBackend`.
- Nothing in inbAI depends on a Stalwart Enterprise feature.

### Supported deployment

The supported deployment is one Linux host running `inbaid`, PostgreSQL, and Stalwart. The Compose file starts all three.

More `inbaid` replicas can sit behind a load balancer without a code change. Running several replicas is experimental. See [What beta promises](contributing/releasing.md#what-beta-promises).

Several Stalwart nodes can share PostgreSQL and object storage later. That clustered layout is not part of the first release.

### Public ports

With `inbai init --public`, only ports 25, 80, and 443 are public:

| Port | What answers |
| --- | --- |
| 25 | Stalwart. It receives inbound mail. |
| 80 and 443 | A Caddy container that holds a publicly trusted certificate for the API host name and proxies `/mcp`, `/v1/*`, `/oauth/*`, `/.well-known/*`, and `/healthz` to `inbaid` on `127.0.0.1:8787`. |

`/metrics`, `/readyz`, and the ingest hook stay local. Agents send through the REST and MCP API, so no SMTP submission port is published.

Stalwart's HTTPS listener is bound to `127.0.0.1`, and its other client and admin listeners, including submission with implicit TLS on port 465, stay inside the container or on the internal network.

The repository Compose file still publishes Stalwart's port 443 and has no proxy.

## Validated with Stalwart

A spike against Stalwart 1.1.1 accepted three choices. The records are [0008](adr/0008-stalwart-postgresql-store.md), [0009](adr/0009-impersonating-service-account.md), and [0010](adr/0010-event-cursors.md).

- Stalwart stores its own data in PostgreSQL, in a separate database. The spike left message blobs in that same database.
- `inbaid` uses one Stalwart service account with `impersonate`. Inbox accounts need `emailReceive`, and the service account must hold every permission it grants.
- A `message-ingest` webhook is a hint. It names the recipient address in `to`. The numeric `accountId` in the payload is not the JMAP account id. The durable record is a per-inbox JMAP cursor.
