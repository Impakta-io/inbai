Status: current

# Agent credentials

This guide is for the operator. It covers issuing a client credential to an AI agent, granting it inboxes, letting it create its own, and suspending it. The agent's side, exchanging the credential and calling the API, is in [Agents that use inbAI](../agents/overview.md).

Every command and route in this guide needs the operator token. Do not give that token to an agent.

## Operator token

The operator token is `operatorToken` in the config file, which `inbai init` generates. `INBAI_OPERATOR_TOKEN` overrides it when set before starting the server, and must be at least 32 characters, for example the output of `openssl rand -hex 32`. That bearer token acts as the operator. It is a fixed value, not an OAuth credential. The decision is in [ADR 0011](../adr/0011-static-operator-token.md).

The `inbai agent` commands read the token from the file, with nothing to export. To use it with `curl`, copy `operatorToken` from the config file into `INBAI_OPERATOR_TOKEN`. The examples below do that.

Anyone who can read `config.json` is the operator. An AI agent with shell access on the same host can read it too, and then holds every permission on every inbox. Give an agent its own client credential. Run an agent that has a shell as a user that cannot read the config file.

## Create an agent

Create the client while `inbaid serve` is running:

```sh
curl -s -X POST -H "Authorization: Bearer $INBAI_OPERATOR_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"ada"}' \
  http://127.0.0.1:8787/v1/agents
```

`inbai agent create ada` does the same. The response includes `id` and `secret`. The secret is shown once. An agent token on this route is `403`.

Give the id and secret to the agent. For `inbai mcp serve`, put them in the MCP client's config as `INBAI_CLIENT_ID` and `INBAI_CLIENT_SECRET`, as in the [examples](../../examples/README.md). The agent exchanges them at `POST /oauth/token` for a token that lives ten minutes, as in [the agent overview](../agents/overview.md#access-token).

## Grant an inbox

```sh
curl -s -X POST -H "Authorization: Bearer $INBAI_OPERATOR_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"agent":"ada","inbox":"ACCOUNT_ID","permission":"read"}' \
  http://127.0.0.1:8787/v1/grants
```

`inbai agent grant ada ACCOUNT_ID read` does the same. `ACCOUNT_ID` is the inbox's account id. `inbai inbox list` prints it after each address, and `inbai inbox list --json` and `POST /v1/inboxes` return it as `id`. Give it to the agent with the grant.

Permissions on an inbox are `read`, `send`, `reply`, `delete`, `manage`, and `owner`. What each allows is in [the agent overview](../agents/overview.md#permissions). A grant for one inbox does not apply to another.

`inbox:provision` is granted on `*`, as in `inbai agent grant ada '*' inbox:provision`. It lets that agent create inboxes and generate them in bulk. It does not grant read or send, and the agent gets no grant on the inboxes it creates.

## Let an agent create its own inboxes

`inbai agent grant ada '*' inbox:create` lets that agent create inboxes that it owns. It does not allow bulk generation. Each inbox it creates gets `owner`, `read`, `send`, `reply`, `delete`, and `manage` for that agent, and an `inbox.create` audit row with the agent as the actor. An inbox the operator creates has no owner.

- An agent owns at most 10 inboxes. `INBAI_AGENT_INBOX_LIMIT` sets another limit for every agent. Zero stops agents from creating any. The existing send limits apply to these inboxes too.
- `INBAI_OWNER_SENDS=false` gives new owners no `send` and no `reply`. Inboxes created before the change keep their grants.
- The agent's inbox name is 3 to 40 characters of lowercase letters, digits, `.`, `-`, and `_`, and starts and ends with a letter or a digit. Role names such as `postmaster`, `abuse`, `admin`, and `security` are refused. The operator can still create any name.
- The agent cannot ask for a storage quota above the server default. The same holds for an agent with `inbox:provision`.

An owner can delete its inbox, and can share `read`, `send`, `reply`, or `delete` on it with another agent and take that back. It cannot share `owner` or `manage`, or anything on `*`. Shares are audited as `inbox.share` and `inbox.unshare`. Revoking a share yourself works as for any grant. Revoking `owner` takes the inbox away from the agent, and a repeat of its create request does not give it back.

The mail server creates the account before inbAI writes the owner's grants. If inbAI fails between the two, the create returns an error and `inbaid` logs a warning that names the account. A repeat of the request with the same `Idempotency-Key` writes the grants. Without a key, the account has no owner: delete it with `inbai inbox delete`, or grant the agent `owner` and the other permissions on it yourself.

## Storage quota

An agent with `manage` can set an inbox's storage quota from 1 byte up to the server default for new inboxes (`INBAI_STORAGE_QUOTA_BYTES`, 100 MiB unless set). It cannot clear the quota or raise it above that default. Before this release an agent with `manage` could. Only the operator sets a larger quota or none. When the server default is `0`, no default cap applies, and neither does this limit.

## Revoke a grant

`DELETE /v1/grants/ada/ACCOUNT_ID/read` removes that permission. `inbai agent revoke ada ACCOUNT_ID read` does the same.

## Suspend and resume

`POST /v1/agents/ada/suspend`, or `inbai agent suspend ada`, stops the agent on the next call. A name with no credential is `404`. If the suspension cannot be stored, the call fails and no audit row is written.

`POST /v1/agents/ada/resume`, or `inbai agent resume ada`, lifts the suspension. The agent can exchange its secret again, and an access token issued before the suspension is accepted again until its ten minutes run out: a suspension blocks tokens, it does not revoke them. Grants are unchanged. A webhook the suspension disabled stays disabled, so the agent deletes it and creates a new one. Resuming an agent that is not suspended is `204` and still writes an audit row. A name with no credential is `404`, and an agent token is `403`. If the change cannot be stored, the call fails, the agent stays suspended, and no audit row is written.

The five `inbai agent` commands call these routes. `--json` prints the result. See [CLI](cli.md#agent).

## An agent's MCP setup

`inbai mcp serve` uses the first credential that is set, in the order in [MCP](../agents/mcp.md#stdio). That order includes the operator token so that the operator can run the tools with the operator's own credential. An agent's MCP entry sets `INBAI_CLIENT_ID` and `INBAI_CLIENT_SECRET` to the agent's credential, or `INBAI_ACCESS_TOKEN` to its access token. Without them, `inbai mcp serve` falls back to `INBAI_OPERATOR_TOKEN` and then to the credentials in `config.json`. On the operator's host, the agent then acts as the operator. Do not put the operator token in an MCP client's config.
