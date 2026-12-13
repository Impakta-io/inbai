Status: current

# ADR 0006: OAuth 2.1 client credentials

- Status: accepted, replaced in part by [0011](0011-static-operator-token.md) and [0014](0014-authorization-code-sign-in.md)
- Date: 2026-11-23

## Context

Operators and headless agents both need to call the API. A protected HTTP MCP server is an OAuth resource server. Replicas must verify a caller without a shared session store.

## Decision

`inbaid` is the authorization server and the resource server. Callers use OAuth 2.1 client credentials. Access tokens are short-lived and signed, and they only identify the caller. Grants are loaded from PostgreSQL on each request. The server publishes authorization-server metadata and protected-resource metadata. The CLI and `inbai mcp serve` perform the token exchange. Human sign-in through an external OIDC provider is a later decision.

## Consequences

One mechanism covers the CLI, REST, and MCP. Revocation takes effect on the next request. The project does not embed a full identity provider in the first release.

## Notes

- 2026-12-12: Grants are read from PostgreSQL only when `inbaid` has a database. Without one it holds grants and client credentials in the server process, and signs tokens with a key that is generated in memory unless `INBAI_SIGNING_KEY` is set, so a restart loses both. See the note in [ADR 0005](0005-postgresql-for-state-and-jobs.md) and [Architecture](../architecture.md).
