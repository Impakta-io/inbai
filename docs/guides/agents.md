Status: current

# Agent credentials

This guide is for the operator. It covers issuing a client credential or an agent key to an AI agent, letting agents register themselves with a connect code, reconnecting a client to an existing agent, granting inboxes, letting an agent create its own, and suspending it.

The agent's side, exchanging the credential and calling the API, is in [Agents that use inbAI](../agents/overview.md).

Every command and route in this guide needs the operator token. Do not give that token to an agent.

## Operator token

The operator token is `operatorToken` in the config file, which `inbai init` generates. `INBAI_OPERATOR_TOKEN` overrides it when set before starting the server, and must be at least 32 characters, for example the output of `openssl rand -hex 32`.

That bearer token acts as the operator. It is a fixed value, not an OAuth credential. The decision is in [ADR 0011](../adr/0011-static-operator-token.md).

### Use the token

The `inbai agent` commands read the token from the file, with nothing to export. To use it with `curl`, copy `operatorToken` from the config file into `INBAI_OPERATOR_TOKEN`. The examples below do that.

### Keep the token away from agents

Give an agent its own client credential.

> [!WARNING]
> Anyone who can read `config.json` is the operator. An AI agent with shell access on the same host can read it too, and then holds every permission on every inbox. Run an agent that has a shell as a user that cannot read the config file.

On a public host the operator routes answer from the internet, and this token is their only guard. See [What public mode puts on the internet](public-host.md#what-public-mode-puts-on-the-internet).

## Create an agent

Create the client while `inbaid serve` is running:

```sh
curl -s -X POST -H "Authorization: Bearer $INBAI_OPERATOR_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"ada"}' \
  http://127.0.0.1:8787/v1/agents
```

`inbai agent create ada` does the same. The response includes `id` and `secret`. The secret is shown once. An agent token on this route is `403`.

### Give the credential to the agent

Give the id and secret to the agent. For `inbai mcp serve`, put them in the MCP client's config as `INBAI_CLIENT_ID` and `INBAI_CLIENT_SECRET`, as in the [examples](../../examples/README.md).

The agent exchanges them at `POST /oauth/token` for a token that lives ten minutes, as in [the agent overview](../agents/overview.md#access-token).

## Grant an inbox

```sh
curl -s -X POST -H "Authorization: Bearer $INBAI_OPERATOR_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"agent":"ada","inbox":"ACCOUNT_ID","permission":"read"}' \
  http://127.0.0.1:8787/v1/grants
```

`inbai agent grant ada ACCOUNT_ID read` does the same. `ACCOUNT_ID` is the inbox's account id. Give it to the agent with the grant.

`inbai inbox list` prints the id after each address. `inbai inbox list --json` and `POST /v1/inboxes` return it as `id`.

### Permissions

Permissions on an inbox are `read`, `send`, `reply`, `delete`, `manage`, and `owner`. What each allows is in [the agent overview](../agents/overview.md#permissions). A grant for one inbox does not apply to another.

### Bulk provisioning

`inbox:provision` is granted on `*`, as in `inbai agent grant ada '*' inbox:provision`. It lets that agent create inboxes and generate them in bulk. It does not grant read or send, and the agent gets no grant on the inboxes it creates.

## Let an agent create its own inboxes

`inbai agent grant ada '*' inbox:create` lets that agent create inboxes that it owns. It does not allow bulk generation.

Each inbox it creates gets `owner`, `read`, `send`, `reply`, `delete`, and `manage` for that agent, and an `inbox.create` audit row with the agent as the actor. An inbox the operator creates has no owner.

### Rules for created inboxes

- An agent owns at most 10 inboxes. `INBAI_AGENT_INBOX_LIMIT` sets another limit for every agent. Zero stops agents from creating any. The existing send limits apply to these inboxes too.
- `INBAI_OWNER_SENDS=false` gives new owners no `send` and no `reply`. Inboxes created before the change keep their grants.
- The agent's inbox name is 3 to 40 characters of lowercase letters, digits, `.`, `-`, and `_`, and starts and ends with a letter or a digit. Role names such as `postmaster`, `abuse`, `admin`, and `security` are refused. The operator can still create any name.
- The agent cannot ask for a storage quota above the server default. The same holds for an agent with `inbox:provision`.
- The agent creates inboxes in the config domain and in each domain you opened with `inbai domain open`. The same holds for an agent with `inbox:provision`. See [More mail domains](public-host.md#more-mail-domains).

### What an owner can do

- An owner can delete its inbox.
- It can share `read`, `send`, `reply`, or `delete` on it with another agent and take that back.
- It shares only a permission it holds itself on that inbox, so an owner without `send` cannot give `send` to another agent. It can still take back a share it no longer holds.
- It cannot share `owner` or `manage`, or anything on `*`.

Shares are audited as `inbox.share` and `inbox.unshare`.

Revoking a share yourself works as for any grant. Revoking `owner` takes the inbox away from the agent, and a repeat of its create request does not give it back.

### When a create fails halfway

The mail server creates the account before inbAI writes the owner's grants. If inbAI fails between the two, the create returns an error and `inbaid` logs a warning that names the account.

- A repeat of the request with the same `Idempotency-Key` writes the grants.
- Without a key, the account has no owner: delete it with `inbai inbox delete`, or grant the agent `owner` and the other permissions on it yourself.

## Storage quota

An agent with `manage` can set an inbox's storage quota from 1 byte up to the server default for new inboxes (`INBAI_STORAGE_QUOTA_BYTES`, 100 MiB unless set). It cannot clear the quota or raise it above that default. Before this release an agent with `manage` could.

Only the operator sets a larger quota or none. When the server default is `0`, no default cap applies, and neither does this limit.

## Revoke a grant

`DELETE /v1/grants/ada/ACCOUNT_ID/read` removes that permission. `inbai agent revoke ada ACCOUNT_ID read` does the same.

## Suspend and resume

### Suspend an agent

`POST /v1/agents/ada/suspend`, or `inbai agent suspend ada`, stops the agent on the next call, with an access token or with a key.

- A name that no client credential and no key names is `404`.
- If the suspension cannot be stored, the call fails and no audit row is written.

### Resume an agent

`POST /v1/agents/ada/resume`, or `inbai agent resume ada`, lifts the suspension. Then:

- The agent can exchange its secret again, and its keys work again.
- An access token issued before the suspension is accepted again until its ten minutes run out: a suspension blocks tokens and keys, it does not revoke them.
- Grants are unchanged.
- A webhook the suspension disabled stays disabled, so the agent deletes it and creates a new one.

These cases answer differently:

| Case | Result |
| --- | --- |
| Resuming an agent that is not suspended | `204`, and it still writes an audit row |
| A name that no client credential and no key names | `404` |
| An agent token or key calls the route | `403` |
| The change cannot be stored | The call fails, the agent stays suspended, and no audit row is written |

The five `inbai agent` commands call these routes. `--json` prints the result. See [CLI](cli.md#agent).

## Agent keys

Some MCP clients cannot exchange a secret. They are set up with one bearer token or one request header and send it unchanged on every call, so a ten-minute access token stops them.

Give such a client an agent key. A client that can exchange a secret keeps using its client credential. The decision is in [ADR 0013](../adr/0013-agent-keys.md).

```sh
curl -s -X POST -H "Authorization: Bearer $INBAI_OPERATOR_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"label":"hosted client"}' \
  http://127.0.0.1:8787/v1/agents/ada/keys
```

`inbai agent key create --label 'hosted client' ada` does the same. The response has `id` and `key`.

- The key starts with `inbai_ak_` and is shown once: the server keeps only its SHA-256 hash.
- The id is not secret. It names the key in the list, in the audit log, and when you revoke it.
- The label is optional display text of at most 100 characters.

### How a key behaves

- A key names its agent and carries that agent's grants, exactly as the agent's access token does. It never acts as the operator: an operator-only route answers `403` to a key.
- The agent does not need a client credential. A key for a new name makes an agent that has only the key and no grants. Grant it inboxes as above. The name `operator` cannot hold a key.
- A key does not expire. It works until you revoke it or suspend its agent.
- An agent holds at most ten keys that are not revoked. Another create is `429` until you revoke one.
- An agent cannot issue a key, and no MCP tool returns or creates one.
- Keys need PostgreSQL. When `inbaid` runs without a database, these routes answer `501` and no key is accepted.

### List and revoke keys

`GET /v1/agents/ada/keys`, or `inbai agent key list ada`, lists the agent's keys with their id, label, creation time, last use, and revocation time. It never shows a key. The last use is written at most about once a minute.

`DELETE /v1/keys/KEY_ID`, or `inbai agent key revoke KEY_ID`, revokes a key. The next request with it is `401`. Revoking a key that is already revoked is `204`. An agent can revoke the key it is calling with, and no other key.

### Leaked keys and the audit log

- A leaked key works until you revoke it. The `inbai_ak_` prefix lets a secret scanner find one in a repository or a log.
- A key you put in a hosted client's settings is held by that client's vendor.
- The audit log records `agent.key.create` and `agent.key.revoke` with the agent and the key id, never the key.
- `inbai backup` stores each key's hash, not the key.

## Connect code

A connect code lets an agent register itself, without the operator creating it first. Give the code to the person who sets up the agent. The agent sends it to `POST /v1/register` and gets its own agent id and agent key. The decision is in [ADR 0012](../adr/0012-connect-code-registration.md).

Registration needs PostgreSQL and the Stalwart mail backend. Without a database, or with `INBAI_MAIL=imap`, `POST /v1/register` and the connect code routes answer `503`.

### Get the first code

`inbai init` makes the first code when it can reach the inbAI database, which Docker mode can. It prints the code once and writes it to no file and no log.

When init cannot make a code, it says why and prints `inbai connect-code rotate`. Run that command once `inbaid` is running. A rerun of init keeps the existing code and does not show it again.

### Code format

A code is 16 Crockford base32 characters, 80 random bits, shown as `XXXX-XXXX-XXXX-XXXX`. The server keeps only its SHA-256 hash, so a lost code cannot be shown again: make a new one. `inbaid` never logs a code.

### Rotate, switch off, and check

```sh
inbai connect-code rotate
```

| Command | What it does |
| --- | --- |
| `inbai connect-code rotate` | Makes a new code and prints it once. The earlier code stops working at once. Agents that registered with it keep their ids, keys, and inboxes. |
| `inbai connect-code off` | Refuses every code and keeps the current one. |
| `inbai connect-code on` | Accepts the current code again. |
| `inbai connect-code status` | Prints whether registration is on, when the code was made, how many agents registered, the agent limit, and how many codes were refused. |

The routes are `POST /v1/connect-code/rotate`, `POST /v1/connect-code/off`, `POST /v1/connect-code/on`, `PUT /v1/connect-code/limit`, and `GET /v1/connect-code`. Each is operator only.

### What a registered agent gets

- An id the server generates, `agent-` and 12 characters, such as `agent-7k2m9x4q1d8f`. Nothing in the request chooses it. The label the agent sends, at most 60 characters, is display text only.
- One agent key, labelled `registration`. It works as any agent key does, described above.
- `inbox:create` on `*`, so it can create and own inboxes, and no grant on any other inbox.
- The inbox limit in force when it registered (`INBAI_AGENT_INBOX_LIMIT`, 10 unless set). A later change to that setting does not change the limit of an agent that already registered.

### Agent limit

At most 100 agents register unless you set another limit. `inbai connect-code limit 500` sets it, and `inbai connect-code limit 0` removes it. At the limit, registration answers `403`. A lower limit removes no agent that already registered.

### Wrong codes

- A wrong code, and any code while registration is off, is `401`.
- Registration is never locked for everyone: the 80 random bits make guessing impractical.
- One address is limited: after 10 wrong codes or refused bearers from it in a minute, that address gets `429` with `Retry-After: 60` at `POST /v1/register` and on the sign-in page until the minute has passed, and every other address can still register.
- Loopback and private addresses are never limited.
- Each refusal is counted, and `status` shows the count. The audit log gets at most one `connect-code.refused` row a minute, with the count so far, also when several `inbaid` processes share one database.
- A count that keeps rising means someone is guessing. Rotate the code, or turn registration off.

### Audit log and backup

The audit log records `agent.register` with the new agent as the actor and its label, and `connect-code.rotate`, `connect-code.on`, `connect-code.off`, and `connect-code.limit` with the operator as the actor. It never records a code.

`inbai backup` stores each registration and the hash of the code, so a restore keeps registered agents and the current code.

### List and manage registered agents

`inbai agent list`, or `GET /v1/agents`, lists every agent with a client credential, a key, or a registration: its id, when it registered, whether it is suspended, how many inboxes it owns, and its label. The command escapes a label that holds a control character.

- A registered agent is suspended, resumed, granted, and revoked by its id like any other agent.
- Revoking its key with `inbai agent key revoke` stops it.
- Registering again with the connect code makes a new agent with a new id. To give the same agent a new key, use a [reconnect code](#reconnect-an-agent).

The names `operator` and `anonymous`, and those that start with `agent-`, are reserved. `inbai agent create` refuses them.

## Sign-in clients

**Experimental.** This can change or go away between beta versions without an Upgrade line. See [What beta promises](../contributing/releasing.md#what-beta-promises).

Hosted MCP clients add a server by its URL and sign in in a browser. The decision is in [ADR 0014](../adr/0014-authorization-code-sign-in.md). Such a client first identifies itself in one of two ways.

### Client ID metadata document

The client's `client_id` is the `https` URL of a client ID metadata document. `inbaid` fetches the document under the rules for webhook targets:

- Public addresses only, checked when it connects. No redirects, no proxy, at most 64 KiB, and 5 seconds.
- It keeps a document for its `Cache-Control` max-age, at least 5 minutes and at most a day, and a failed fetch for a minute.
- Each process fetches from one host at most 10 times a minute and from all hosts at most 60 times.
- When a fetch fails, or those limits are reached, it keeps using the last document it fetched, for up to seven days after that fetch; a client whose document it never fetched is refused until the limits allow a fetch.
- The fetch is not cut short when the person's request ends. `INBAI_WEBHOOK_ALLOW_PRIVATE` does not apply to these fetches.

### Registered client

The client registers at `POST /oauth/register` and gets a `client_id`, with no secret.

- There is no limit on registrations a minute or a day.
- The server keeps at most 10000 registered clients. When it holds that many, a new registration removes the oldest client that no sign-in used, whatever its age, so a client that registered and has not signed in yet may have to register again. When a sign-in used every one of them, registration answers `429`.

### Redirect URIs

- A redirect URI must be `https`, or `http` on `localhost`, `127.0.0.1`, or `[::1]`.
- A sign-in sends the person back only to a URI the client listed, compared as the whole string. On a loopback host the port is not compared, because a desktop client picks a free one.
- `INBAI_OAUTH_REDIRECT_HOSTS` restricts the hosts, for example `INBAI_OAUTH_REDIRECT_HOSTS=claude.ai,chatgpt.com`. A loopback host must then be listed as well.

### The sign-in page

The client then sends the person to `GET /oauth/authorize`, the sign-in page. The page asks for one thing, the connect code or a [reconnect code](#reconnect-an-agent).

- It names the host of the client's metadata document URL, or says that the client registered with this server, and the host the person will be sent back to. It never shows a name the client chose.
- A request for an unknown client, or for a redirect URI the client did not list, gets an error page and sends the person nowhere.
- The client must use PKCE with `S256`.

### Sign in with a connect code

A correct connect code registers a new agent, as `POST /v1/register` does: a generated id, `inbox:create` on `*`, and the inbox limit in force. Its label is the client's host, such as `claude.ai`. It gets no agent key.

- The sign-in also creates a connection, which ties that client to that agent, and the person is sent back to the client with an authorization code that is single use and lives 60 seconds.
- The page that follows the form moves on by itself and has a `Continue` link.
- Each sign-in with the connect code is a new agent with its own inboxes.
- A wrong code shows the page again and is counted and audited as for `POST /v1/register`. The same limit per address applies, and sign-in is never locked for everyone.
- At the agent limit the page says so.
- The audit log records `agent.register` and `connection.create` with the new agent as the actor.

### Tokens

The client exchanges the authorization code at `POST /oauth/token` for an access token and a refresh token.

- The access token lives ten minutes and works on `/mcp` only: on `/v1/*` it is `401`. It names the agent, never the operator.
- The refresh token lives 90 days and is replaced at each refresh, so a client that keeps working stays signed in, and one unused for 90 days signs in again.
- The server keeps only the SHA-256 hash of a code or a refresh token.

### Replayed codes and refresh limits

- A code presented a second time, or a refresh token presented again more than 30 seconds after it was replaced, revokes the connection.
- Within those 30 seconds it is refused and the connection stays, so a client that lost an answer and retries keeps working.

Either way the client then signs in again.

A connection is issued at most 30 refresh tokens a minute, the code exchange included; past that a refresh is refused, the connection stays, and the same refresh token works once the minute has passed.

The audit log records `connection.revoke` with the agent as the actor and the reason.

### List and revoke connections

`inbai connection list`, or `GET /v1/connections`, lists connections with their id, agent, client host, creation time, last use, and revocation time. `--agent` keeps one agent's connections.

`inbai connection revoke <connection-id>`, or `DELETE /v1/connections/{id}`, revokes one.

- The client's next call on `/mcp` is `401` and its next refresh is refused; the agent and its inboxes stay.
- The audit log records `connection.revoke` with the operator as the actor.
- Suspending the agent stops all its connections on their next call, and resuming it lets them back.
- Both routes are operator only.

### Pruning

The hourly prune deletes:

- An authorization code an hour after it expired.
- A refresh token when it expired or seven days after it was replaced.
- A revoked connection 30 days after it was revoked.
- A registered client that no sign-in used within a day.
- A registered client whose connections are all revoked 30 days after its last sign-in.

### What sign-in needs

Sign-in needs PostgreSQL, the Stalwart mail backend, and `INBAI_PUBLIC_URL` set to an `https` URL, or `http` on a loopback host. Without them the page says that sign-in is not available, and the metadata does not offer it.

## Connect Claude or ChatGPT by URL

**Experimental.** This can change or go away between beta versions without an Upgrade line. See [What beta promises](../contributing/releasing.md#what-beta-promises).

This has not been tested against the real Claude or ChatGPT clients yet. It follows their published requirements, and the tests run a client written to those requirements against a local server.

A first try with Grok Build on 2026-12-14 reached the sign-in page and was then stopped by the browser; the fix for that has not been tried with Grok Build again.

1. Run `inbaid` with PostgreSQL and Stalwart behind a reverse proxy with a certificate, as `inbai init --public` sets up.
   - The proxy forwards `/mcp`, `/v1/*`, `/oauth/*`, `/.well-known/*`, and `/healthz`, and does not redirect `/mcp`.
   - The public URL, `publicUrl` in `config.json` or `INBAI_PUBLIC_URL`, is the URL people reach, such as `https://api.example.com`.
2. Run `inbai connect-code rotate` and keep the code it prints.
3. In the client, add the server by its URL `https://api.example.com/mcp`.
   - Claude calls this a custom connector.
   - ChatGPT calls it a custom MCP server: open Plugins, choose the plus button, choose "Add custom MCP server", then "Create as a plugin".
   - Leave the client id and secret fields empty.
   - In ChatGPT this is on the web only, and for Business and Enterprise/Edu workspaces.
4. The client opens the sign-in page. Check that the page names the client you expect, such as `claude.ai` or `chatgpt.com`, enter the connect code, and continue.

### After you connect

- Claude sends the person back to `https://claude.ai/api/mcp/auth_callback`, and ChatGPT to `https://chatgpt.com/connector_platform_oauth_redirect`. To accept only those two clients, set `INBAI_OAUTH_REDIRECT_HOSTS=claude.ai,chatgpt.com`.
- Each connection is a new agent labelled with the client's host. `inbai agent list` and `inbai connection list` show it.
- Removing the connector in the client does not tell the server: revoke the connection with `inbai connection revoke`.
- To add the connector again as the same agent, enter a reconnect code in step 4.

## Reconnect an agent

The connect code always makes a new agent. The next sign-in or registration with the connect code is a new agent without the old agent's inboxes when:

- a person removes a connector and adds it again,
- a client loses its agent key, or
- a restore deleted a client's refresh token.

A reconnect code gives the new key or connection to the existing agent instead.

```sh
inbai agent reconnect agent-7k2m9x4q1d8f
```

### Issue and use the code

The command prints the code once. `POST /v1/agents/{name}/reconnect` does the same and answers with `agent`, `code`, and `expiresAt`, with `Cache-Control: no-store`. Give the code to the person who sets up the client. They enter it where the connect code goes:

- At `POST /v1/register` it returns the agent's id and a new agent key for it, labelled `reconnect`. The `label` in the request is ignored.
- On the sign-in page it creates a connection for the agent.

Either way no agent is created, and the agent keeps its id, grants, and inboxes.

### Rules for a reconnect code

- The code has the connect code's format, works once, and expires 15 minutes after it was made. The server keeps only its SHA-256 hash. A used or expired code is refused like a wrong code, and counted the same way.
- A new code for the same agent replaces an unused earlier one.
- It works while registration is off and when the server is at its agent limit, and it adds no agent to the count. It still needs PostgreSQL and the Stalwart mail backend; without them the route answers `503`.
- A client credential that is not the operator's, an agent key, a registration, or a connection must name the agent. Any other name is `404`.
- A suspended agent gets no code: the route answers `409`. A code made before a suspension is refused while the agent is suspended.
- At `POST /v1/register`, an agent that holds ten keys that are not revoked gets `429`. The code stays unused until it expires, so revoke a key and the same code works.
- A `429` with `Retry-After: 60` is the limit on wrong codes from one address, described under [Connect code](#connect-code): the same code works after that minute.
- The agent's earlier keys and connections keep working. When the old client is gone because a device was lost or a key leaked, revoke them with `inbai agent key revoke` and `inbai connection revoke`.

### Keep the code private

> [!WARNING]
> A reconnect code grants an existing agent's inboxes, so it is more sensitive than the connect code. Give it only to the person who runs that agent's client, over a channel others cannot read.

`inbaid` never logs it, and a backup holds none. The audit log records `agent.reconnect.issue` with the operator as the actor and the agent as the target, and `agent.reconnect.use` with the agent as the actor and the key id or connection id it made. It never records the code.

## An agent's MCP setup

`inbai mcp serve` uses the first credential that is set, in the order in [MCP](../agents/mcp.md#connect-over-stdio). That order includes the operator token so that the operator can run the tools with the operator's own credential.

An agent's MCP entry sets `INBAI_CLIENT_ID` and `INBAI_CLIENT_SECRET` to the agent's credential, or `INBAI_ACCESS_TOKEN` to its access token or its agent key. Without them, `inbai mcp serve` falls back to `INBAI_OPERATOR_TOKEN` and then to the credentials in `config.json`.

> [!WARNING]
> On the operator's host, the agent then acts as the operator. Do not put the operator token in an MCP client's config.

## Next steps

- [Agents that use inbAI](../agents/overview.md): the agent's side of these credentials.
- [CLI](cli.md#agent): the `inbai agent` commands.
- [MCP](../agents/mcp.md#connect-over-stdio): the credential order for `inbai mcp serve`.
- [What public mode puts on the internet](public-host.md#what-public-mode-puts-on-the-internet): what guards the operator routes.
