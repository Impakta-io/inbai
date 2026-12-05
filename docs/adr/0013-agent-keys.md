Status: current

# ADR 0013: Agent keys

- Status: proposed
- Date: 2026-12-05

## Context

An agent's access token lives ten minutes. A caller renews it by exchanging a client secret at `POST /oauth/token`, as [ADR 0006](0006-oauth-client-credentials.md) decided. `inbai mcp serve` does that exchange for the agent.

Some MCP clients cannot exchange anything. They are configured with one bearer token or one request header and send it unchanged on every call. A ten-minute token stops such a client after ten minutes. A signed token with a long life is not an answer: one token cannot be revoked without a list of revoked tokens, and the signing key is shared by all of them.

## Decision

An agent key is an opaque bearer token: the prefix `inbai_ak_` and 32 random bytes in base64url. PostgreSQL stores its SHA-256 hash, the agent it names, a label, and when it was created, last used, and revoked. The key is shown once.

`inbaid` accepts a key wherever it accepts an agent's access token, on `/v1/*` and on `/mcp`. It looks the hash up on each request. A key names an agent and never an operator. A suspended agent's key is refused, as its token is. A key does not expire. Revoking it takes effect on the next request.

Two things issue a key: the operator, with `inbai agent key create <agent>`, and registration in [ADR 0012](0012-connect-code-registration.md), which returns one. An agent cannot issue a key. It can revoke the key it is calling with. No MCP tool returns or creates a key. The operator lists and revokes any key. An agent holds at most ten keys.

Client credentials stay as they are. A client that can exchange a secret should still do that.

Keys need PostgreSQL.

## Consequences

A leaked key works until someone revokes it. The prefix lets a secret scanner find one. A key must never be written to a log, an audit row, or an error.

Each request with a key reads the database once more than a signed token does.

A key placed in a hosted client's settings is held by that client's vendor.

Because an agent cannot issue keys, a message that tricks an agent cannot make it mint a credential and send it away. The cost is that a second key for the same agent needs the operator.
