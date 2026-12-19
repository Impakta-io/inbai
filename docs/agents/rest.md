Status: current — `inbaid serve` creates, lists, shares, and deletes inboxes, manages sender allowlists and retention, and can list, search, read, send, reply, and delete messages, including attachment upload and download. Operators and agents authenticate as described below, and an agent with a connect code registers at `POST /v1/register`. MCP is a separate transport, described in [MCP](mcp.md).

# REST API

This page lists the HTTP routes of `inbaid serve`, who may call each one, and what each answers.

The contract is [api/openapi.yaml](../../api/openapi.yaml). `inbaid serve` listens on `127.0.0.1:8787` unless `--addr` is set. It reads the config file written by `inbai init`.

## Agent tokens and the operator token

Use the client credential the operator issued you. Do not read the config file, and do not use the operator token. See [the rules](overview.md#rules).

An agent exchanges a client id and secret at `POST /oauth/token` with `grant_type=client_credentials`. It then sends the access token as `Authorization: Bearer`. The token lives ten minutes and only names the agent. Grants decide what the agent may do.

| Status | When |
| --- | --- |
| `401` | The token is missing or rejected. The answer is a problem document with a `WWW-Authenticate` header that points at the protected-resource metadata. |
| `503` | The server cannot read whether the agent is suspended, so the token is not accepted. Retry the same token later. |

An [agent key](overview.md#agent-key) is sent the same way, needs no exchange, and gets the same answers.

The operator calls the API with the operator token. It is a fixed bearer value, not an OAuth credential. An agent never holds it.

Routes marked operator only answer `403` to an agent token. How the operator uses that token is in [Agent credentials](../guides/agents.md#operator-token).

## Exchange a client credential

An agent obtains an access token from `POST /oauth/token` using `grant_type=client_credentials`. The server accepts the client id and secret either in HTTP Basic auth (`client_secret_basic`) or in the form body (`client_secret_post`):

```sh
curl -s -X POST \
  -u "$INBAI_CLIENT_ID:$INBAI_CLIENT_SECRET" \
  -d 'grant_type=client_credentials' \
  http://127.0.0.1:8787/oauth/token
```

The response is JSON with `access_token`, `token_type` (`bearer`), and `expires_in` (`600` seconds). Pass `access_token` in `Authorization: Bearer <token>` on `/v1/*` and `/mcp` calls, and request a fresh token before it expires.

If the credential is unknown or the agent has been suspended, `POST /oauth/token` answers `401` with `{"error":"invalid_client"}`.

When an operator resumes the agent with `POST /v1/agents/{name}/resume`, the same credential is accepted again. So is an access token issued before the suspension that has not expired. A webhook the suspension disabled stays disabled.

See [the overview](overview.md#status-codes) for the statuses. Discovery metadata is served at `GET /.well-known/oauth-authorization-server` and `GET /.well-known/oauth-protected-resource`.

## Routes

| Route | Who may call it |
| --- | --- |
| `POST /v1/agents`, `GET /v1/agents` | Operator only. An agent gets `403`. |
| `GET /v1/connections`, `DELETE /v1/connections/{id}` | Operator only. An agent gets `403`. |
| `POST /v1/agents/{name}/suspend`, `POST /v1/agents/{name}/resume`, `POST /v1/agents/{name}/reconnect` | Operator only. An agent gets `403`. |
| `POST /v1/grants`, `DELETE /v1/grants/{agent}/{inbox}/{permission}` | Operator only. An agent gets `403`. |
| `GET /v1/audit` | Operator only. An agent gets `403`. |
| `GET /v1/domains`, `PUT /v1/domains/{name}` | Operator only. An agent gets `403`. |
| `GET /v1/retention`, `PUT /v1/retention`, `POST /v1/retention/run` | Operator only. An agent gets `403`. |
| `GET /v1/suppressions` | Operator only. An agent gets `403`. |
| The `/v1/connect-code` routes | Operator only. An agent gets `403`. |
| `POST /v1/register` | Takes no bearer. |
| `POST /v1/inboxes` | The operator, or an agent with `inbox:create` or `inbox:provision`. |
| `POST /v1/inboxes/generate` | The operator, or an agent with `inbox:provision`. |
| `DELETE /v1/inboxes/{id}`, `POST /v1/inboxes/{id}/shares`, `DELETE /v1/inboxes/{id}/shares/{agent}/{permission}` | The operator, or an agent with `owner` on that inbox. |
| `GET /v1/inboxes`, `GET /v1/me` | Any token. |

Every other route below takes an agent token, and the agent's grants decide the answer.

## Create an inbox

`POST /v1/inboxes` with `{"localPart":"alice"}` creates `alice@<domain>` in the server's primary domain and returns the account id and the address. Optional `domain` names another domain, as described under [Domains](#domains).

Optional `quotaBytes` overrides the server's default per-inbox disk storage cap (100 MiB, configurable with `INBAI_STORAGE_QUOTA_BYTES`).

An agent with `inbox:create` owns the inbox it creates. It gets `owner`, `read`, `send`, `reply`, `delete`, and `manage` on it, or no `send` and `reply` when the operator set `INBAI_OWNER_SENDS=false`. An agent with only `inbox:provision` gets no grant on the inbox.

Its local part is 3 to 40 of `a-z`, `0-9`, `.`, `-`, and `_`, and starts and ends with a letter or digit (`400` otherwise). A role name such as `postmaster` is `409`.

| Status | When |
| --- | --- |
| `409` | An account already has that local part, and nothing is created. The same holds for `operator` and `service`, the accounts `inbai init` creates for itself. |
| `429` | The agent is at its limit, 10 unless `INBAI_AGENT_INBOX_LIMIT` sets another. The mail server is not called. |
| `403` | A `quotaBytes` above the server default, for every agent, with `inbox:create` or with `inbox:provision`. |

When the account was created but the grants were not written, the call fails. A repeat with the same `Idempotency-Key` writes them.

## Domains

A server has a primary domain and may have more. `GET /v1/me` lists the ones you may create inboxes in as `domains`, with the primary domain first when you may use it. The list is empty when you may not create inboxes.

`POST /v1/inboxes` and `POST /v1/inboxes/generate` take an optional `domain`. Without it the inbox is in the primary domain. With `{"localPart":"hello","domain":"example.org"}` the answer has `"address":"hello@example.org"`.

- A `domain` that is not in your `domains` is `403` with `domain <name> is not open to agents on this server`. The answer is the same whether the server has that domain or not.
- Without a `domain`, when the operator has closed the primary domain, the answer is `403` with `the default domain is not open to agents on this server`.
- A `domain` that is not a domain name is `400`.
- The operator may close a domain later. You then cannot create inboxes in it, and the inboxes you hold there work as before.
- The local part rules and your inbox limit are the same in every domain.

The operator adds domains and opens them to agents: see [more mail domains](../guides/public-host.md#more-mail-domains). `GET /v1/domains` and `PUT /v1/domains/{name}` are operator only.

## List inboxes

`GET /v1/inboxes` lists every inbox for an operator. It leaves out the operator and service accounts.

For an agent it lists only the inboxes the agent holds a grant on, ordered by id. Each has `permissions`, the agent's grants there.

- `limit` defaults to 50 and cannot be more than 100.
- The response includes `next` when another page remains, and a page can hold fewer inboxes than `limit`.
- Pass that opaque value as `cursor`.

## Storage quota

`GET /v1/inboxes/{id}/quota` reads the storage quota and current usage in bytes (`limitBytes`, `usedBytes`).

`PUT /v1/inboxes/{id}/quota` with `{"limitBytes":...}` sets or clears it. `0` clears the cap. Backends without storage quota support return `501`.

An agent with `manage` may set a cap from 1 byte up to the server default and gets `403` for `0` or a larger cap, unless the server default is `0`.

## Share an inbox

`POST /v1/inboxes/{id}/shares` with `{"agent":"bob","permission":"read"}` grants `read`, `send`, `reply`, or `delete` on that inbox to another agent and answers `201`.

| Status | When |
| --- | --- |
| `403` | The permission is `owner`, `manage`, `inbox:create`, or `inbox:provision`. So is a caller that does not own the inbox, before the agent is looked up. |
| `404` | No credential names the agent. |

`DELETE /v1/inboxes/{id}/shares/{agent}/{permission}` takes a share back and answers `204`, also when it was already gone.

## Delete an inbox

`DELETE /v1/inboxes/{id}` removes one inbox. The operator or the agent that holds `owner` on it may call it. The id of the operator or service account is `409`, and that account is not deleted.

After the mail server deletes the account, `inbaid` also removes:

- every agent's grants on that inbox
- its webhooks and their queued deliveries
- its sender allowlist
- its retention setting
- its event cursor
- the `Idempotency-Key` of the create that made it, so a repeat of that create makes a new inbox

A new inbox that gets the same id starts with none of them. Events already on the feed and the audit log stay.

If that cleanup fails, the call still succeeds, because the account is gone. `inbaid` logs a warning naming the inbox. Delete the inbox again to finish.

> [!NOTE]
> That second call is `502`, because the mail server has no such account to delete. But when Stalwart confirms the account does not exist, `inbaid` runs the cleanup again first.

## Read your own agent

`GET /v1/me` returns:

- the caller's agent id
- its `label`, when it registered with one
- `createInboxes`, `inboxLimit`, and `inboxesOwned`
- the daily send limits
- the default storage quota

## Generate inboxes in bulk

`POST /v1/inboxes/generate` with `{"prefix":"u","count":10}` creates `u00000` through `u00009`. An address that an account already has is skipped and listed in `existing`, not in `inboxes`. When every address is taken the call is `409`.

A count from 51 to 10000 returns `202` and a job id. `GET /v1/jobs/{id}` reports `running`, `done`, or `failed`, and a done job has the same `existing` list.

- An operator can read any job.
- An agent can read a job it started while it holds `inbox:provision`.
- Any other caller gets `404`, the same as for an unknown id.

## Read and delete messages

`GET /v1/inboxes/{id}/messages` returns id, subject, and preview, newest first. Add `?q=` to search message text; results are newest first too.

`limit` and `cursor` page the list, and each page continues with older messages. `next` is omitted on the last page.

`GET /v1/inboxes/{id}/messages/{messageId}` adds the plain-text body, threading headers, and attachment names with `blobId`. The body is at most 1 MiB. A longer body is cut and the message has `"textTruncated":true`, and Stalwart may end the cut body with `...`.

`GET /v1/inboxes/{id}/messages/{messageId}/attachments/{blobId}` returns the file bytes.

`DELETE /v1/inboxes/{id}/messages/{messageId}` removes that message.

## Send and reply

`POST /v1/inboxes/{id}/messages` submits `to`, `subject`, `text`, optional `from`, and optional base64 `attachments`. Without `from` the message is sent as the inbox's own address.

Any other `from` must be an address the mail server lets that inbox send as, compared without case, or the call is `403`. That applies to the operator too.

`POST /v1/inboxes/{id}/messages/{messageId}/reply` takes the same fields and sets `In-Reply-To` and `References` from the original message. The reply goes to the original message's first `Reply-To` address, or to its `From` when it has no `Reply-To`.

- `to` may be omitted or set to that address.
- A different `to` also needs `send` on the inbox, or the call is `403`.
- A message with neither header is `400`.
- An empty `subject` becomes `Re:` and the original subject.

## Webhooks

`POST /v1/webhooks`, `GET /v1/webhooks?inbox=`, and `DELETE /v1/webhooks/{id}` create, list, and delete signed webhooks. See [Events](events.md#webhooks).

## Idempotency keys

Create, bulk generate, send, and reply take an optional `Idempotency-Key` header. Repeating a completed key with the same request returns the first result and does not create or send again. A repeated send does not use quota.

A repeated generate returns the same `inboxes` and `existing`, or `202` with the same `jobId` when the first call became a job.

The key is bound to the request:

| Call | The key is bound to |
| --- | --- |
| Send | The inbox, `from`, `to`, `subject`, `text`, and each attachment's name, type, and bytes. |
| Reply | The same as a send, and the message id as well. |
| Create | `localPart`, `quotaBytes`, and `domain`. |
| Generate | `prefix`, `count`, and `domain`. |

Send, reply, create, and generate keep separate keys, so a reply is not answered by a send that used the same key.

The key is held from the moment the request starts.

| Case | Answer |
| --- | --- |
| A repeat while the first request is still running | `409` with `a request with this Idempotency-Key is still in progress; retry later`. |
| The same key with a different request | `422` with `this Idempotency-Key was used for a different request`. Nothing is created or sent. |
| The first request failed | The key is given back, so a retry with that key runs again. |
| A server stopped mid-request and left the key running | A retry takes the key over after 10 minutes. |
| A key stored by an older server, before keys were bound to a request | The key still answers any repeat with its first result. |

## Send limits

The server's product defaults allow these submitted messages:

| Limit | Default | Variable |
| --- | --- | --- |
| Per inbox per UTC day | 50 | `INBAI_QUOTA_INBOX_DAILY` |
| Per sender domain per UTC day (the domain of the address the message is sent as) | 500 | `INBAI_QUOTA_DOMAIN_DAILY` |
| Per workspace per UTC day | 5000 | `INBAI_QUOTA_WORKSPACE_DAILY` |
| Per recipient domain per UTC minute | 30 | `INBAI_RATE_RECIPIENT_PER_MINUTE` |

An operator can adjust those limits with those variables. Once a limit is reached, the next send is `429`. A failed submit does not consume the quota.

With a database, the counters are in PostgreSQL and stay there after `inbaid` restarts. Without one they stay in the process.

## Retention

`GET /v1/retention` and `PUT /v1/retention`, operator only, read and set how many days mail is kept. Zero keeps it.

`POST /v1/retention/run` deletes mail older than that period. A message with no received time is kept.

## Audit log

`GET /v1/audit` lists actions that:

- created an agent
- changed a grant
- suspended or resumed an agent
- created an inbox with `POST /v1/inboxes` or deleted one
- shared an inbox or took a share back (`inbox.share`, `inbox.unshare`)
- set a sender allowlist, a storage quota, or a retention period
- deleted mail by retention

An agent that creates, deletes, or shares an inbox, or sets an allowlist or a quota, is recorded under its own id. A bulk generate is not recorded.

`after` is the last id the caller has seen. The response includes `next` when another page remains. An agent token is `403`.

The log does not contain secrets or message bodies. When `inbaid` has a database (`databaseUrl` in the config file, or `INBAI_DATABASE_URL`), the log is in PostgreSQL. Without one it stays in the process.

## Errors

Errors use `application/problem+json` with `type`, `title`, `status`, and `detail`. A `400`, `403`, `404`, `409`, `422`, `429`, `501`, or event-store `503` says why in `detail`.

A JSON body may hold only the fields its route documents.

| Status | When | `detail` |
| --- | --- | --- |
| `400` | A JSON body has any other field. | `unknown field "<name>"` |
| `400` | The body is not JSON. | `request body is not JSON` |
| `404` | The inbox does not have that message id, on get, attachment, and reply, after the grant check. | `message was not found: <messageId>` |
| `502` | The mail server refuses a send or a delete. | `mail server refused the request:` followed by the server's reason, such as `overQuota` or `forbiddenFrom` |
| `502` | Any other failure. | `internal error, see the server log for request id <id>` |

The id is the response's `X-Request-Id`, and the operator finds the cause on that request's log line. An MCP tool error shows the same text.

> [!NOTE]
> After 10 refused bearers or wrong connect codes from one address in a minute, that address gets `429` with `Retry-After: 60`. This applies on `/v1/*`, `/mcp`, `POST /v1/register`, and the sign-in page until the minute has passed.

The token form at `POST /oauth/token` is at most 8 KiB. A larger body is `413` with `{"error":"invalid_request"}`.

## Register with a connect code

`POST /v1/register` with `{"code":"7K2M-9X4Q-1D8F-3HJW","label":"research assistant"}` registers a new agent. It needs no bearer.

The answer is `201` with `Cache-Control: no-store` and these fields:

- `agent`, the id the server generated. The id is `agent-` and 12 characters.
- `key`, an agent key shown once.
- `mcpUrl`, the server's public URL followed by `/mcp`.

The agent holds `inbox:create` on `*` and nothing else. `label` is optional, at most 60 characters after control characters are removed (`400` otherwise), and is shown to the operator.

The code is compared without case, and dashes and spaces are ignored. `O` reads as `0`, and `I` and `L` read as `1`.

The body is at most 4 KiB.

| Status | When |
| --- | --- |
| `400` | The body has a `name`, `agent`, `id`, or any other field. The `detail` is `unknown field "<name>"`, and nothing is registered. |
| `400` | The body is not JSON. The answer is `request body is not JSON with "code" and "label"`. |
| `401` | A wrong code, and any code while the operator has turned registration off. The answer is `the connect code is wrong or registration is off`. That `401` has no `WWW-Authenticate` header. |
| `403` | The server is at its agent limit. |
| `413` | The body is larger than 4 KiB. |
| `503` | The server has no PostgreSQL, or runs the IMAP backend. |

A missing or rejected bearer on `/v1/*` or `/mcp` is `401` with a `detail` that names `POST <public URL>/v1/register`.

### Reconnect an agent

A reconnect code from `POST /v1/agents/{name}/reconnect` is sent as `code` too. It registers no agent. The answer is `201` with the code's existing agent as `agent` and a new agent key for it, labelled `reconnect`.

`label` is ignored, though more than 60 characters is still `400`. The code works once, within 15 minutes, while registration is off and at the agent limit.

- A used or expired code, or one whose agent is suspended, gets the same `401` as a wrong code.
- An agent that already holds ten keys that are not revoked gets `429`, and the code stays unused.

`POST /v1/agents/{name}/reconnect`, operator only, makes that code and answers `201` with `agent`, `code`, and `expiresAt`, with `Cache-Control: no-store`. A new code replaces the agent's unused earlier one.

| Status | When |
| --- | --- |
| `404` | No client credential, key, registration, or connection names the agent. |
| `409` | The agent is suspended. |
| `503` | Registration is not available. |

### List agents

`GET /v1/agents`, operator only, lists agents by name. Each has `agent`, `label`, `registered`, `createdAt`, `suspended`, and `inboxesOwned`. It pages with `limit` and `cursor` as the inbox list does, and is `501` without PostgreSQL.

## Sign-in clients

**Experimental.** This can change or go away between beta versions without an Upgrade line. See [What beta promises](../contributing/releasing.md#what-beta-promises).

### Register a sign-in client

`POST /oauth/register` registers a public OAuth client for sign-in, as RFC 7591 describes. It needs no bearer. The server reads `redirect_uris`, 1 to 10 of them, and `client_name`, and ignores every other field.

The answer is `201` with `client_id` and no secret. It always names `token_endpoint_auth_method` `none`, the `authorization_code` and `refresh_token` grants, and the `code` response type, whatever the request asked for.

A redirect URI is `https`, or `http` on `localhost`, `127.0.0.1`, or `[::1]`. It has no fragment and no user name or password, and its host is a DNS name or an IP address.

There is no limit on registrations a minute or a day. The server keeps at most 10000 clients. When it holds that many, a registration removes the oldest client that no sign-in used, whatever its age.

| Status | When |
| --- | --- |
| `400` with `{"error":"invalid_redirect_uri"}` | Any other redirect URI. |
| `400` with `invalid_client_metadata` | The body is not JSON. |
| `413` | The body is over 16 KiB. |
| `429` with `Retry-After: 60` | The server holds 10000 clients and a sign-in used every one of them. |

A client can skip registration: its `client_id` is then the `https` URL of a client ID metadata document. That document's `client_id` is its own URL, it lists `redirect_uris`, and it has no client secret.

### The sign-in page

`GET /oauth/authorize` is the sign-in page of the authorization code grant. A request needs `response_type=code`, `client_id`, `redirect_uri`, `code_challenge`, and `code_challenge_method=S256`, and may carry `state` and `resource`.

`resource`, when present, is the public URL followed by `/mcp`. `scope` is ignored: scopes carry no permission.

| Fault | Answer |
| --- | --- |
| The client or the redirect URI cannot be trusted, or a parameter is repeated, or `state` is over 1000 characters | An error page and no redirect. |
| Any other fault | A `303` to the redirect URI with `error`, `state`, and `iss`: `unsupported_response_type`, `invalid_request` for missing or bad PKCE, or `invalid_target`. |

The page posts the connect code, or a reconnect code, to `POST /oauth/authorize`. A correct code is answered with status `200` and a page that sends the browser on to the redirect URI with `code`, `state`, and `iss`, by a refresh and a link. `iss` is the public URL.

The answer to the form is a page and not a redirect. This is because a browser applies the page's `form-action` rule to every redirect that follows a form post, and a client's redirect URI often redirects again. The page allows its form to post to this server only.

### What sign-in needs

Sign-in needs PostgreSQL, the Stalwart backend, and a public URL that is `https` or `http` on a loopback host. Without them:

- `POST /oauth/register` is `503`.
- The page says sign-in is not available.
- The metadata names no `authorization_endpoint` or `registration_endpoint`.

### Protected-resource metadata

`/.well-known/oauth-protected-resource` and `/.well-known/oauth-protected-resource/mcp` both name the public URL followed by `/mcp` as `resource`. A `401` on `/mcp` points at the second in `WWW-Authenticate`, and a `401` on `/v1/*` at the first.

### Exchange the code and refresh

`POST /oauth/token` with `grant_type=authorization_code` takes `client_id`, `code`, `redirect_uri`, and `code_verifier`, and may take `resource`. The code must be unused, at most 60 seconds old, and issued to that client and redirect URI. `code_verifier` must be the PKCE verifier of the challenge the authorization request sent.

The answer has `access_token`, `token_type` (`bearer`), `expires_in` (`600`), and `refresh_token`, with `Cache-Control: no-store`.

`grant_type=refresh_token` takes `client_id` and `refresh_token`, and may take `resource`. It answers the same way, with a new refresh token in place of the one sent. A refresh token lives 90 days.

- A code sent a second time revokes the connection it made. So does a replaced refresh token sent more than 30 seconds after it was replaced.
- A connection that was issued 30 refresh tokens in the last minute, the code exchange included, gets `invalid_grant` on its next refresh. The connection stays, and the same refresh token works once the minute has passed.

| Answer | When |
| --- | --- |
| `400` with `{"error":"invalid_grant"}` and an `error_description` | A code or refresh token is refused. |
| `400` with `invalid_target` | A `resource` other than the public URL followed by `/mcp`. |
| `400` with `invalid_request` | A parameter is missing or repeated. |
| `400` with `unsupported_grant_type` | Both grants, on a server that does not offer sign-in. |
| `503` with `temporarily_unavailable` | The server cannot read the sign-in state. |

### Sign-in tokens

The access token from these grants names the public URL followed by `/mcp` as its audience. It works on `/mcp` and is `401` on every `/v1/*` route. On `/mcp` it is `401` once its connection is revoked or its agent is suspended.

A client credential token and an agent key work on both, as before.

### Connections

`GET /v1/connections`, operator only, lists the connections sign-in made, revoked ones included. Each has `id`, `agent`, `clientId`, `clientHost`, `createdAt`, `lastUsedAt`, and `revokedAt`. `agent` keeps one agent's connections, and `limit` and `cursor` page the list.

`DELETE /v1/connections/{id}` revokes one and answers `204`, also when it was already revoked. An unknown id is `404`. Both are `501` without PostgreSQL.

## Next steps

- [MCP](mcp.md): the separate MCP transport.
- [Events](events.md#webhooks): signed webhooks.
- [Agent credentials](../guides/agents.md#operator-token): how the operator uses the operator token.
- [More mail domains](../guides/public-host.md#more-mail-domains): how the operator adds and opens domains.
