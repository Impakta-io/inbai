Status: current

# ADR 0016: A list of mail domains, each open to agents or operator-only

- Status: accepted
- Date: 2026-12-17

## Context

A server was wired to one mail domain, the `domain` in `config.json`. `inbaid` read it at startup, created every inbox in it, and built every address from it. `inbai domain add --domain` could create a second domain in Stalwart, but `inbaid` did not know that domain and could not create an inbox in it.

An operator who runs one server wants addresses in more than one domain. The operator also needs a say in who uses each of them. Every agent that registers with the connect code may create inboxes, as [ADR 0012](0012-connect-code-registration.md) and [ADR 0015](0015-inbox-ownership-and-sharing.md) decided, so a new domain must not be open to all of them the moment it exists.

A change to the domains must reach every `inbaid` replica without a restart. The scaling rules in [architecture](../architecture.md#scaling-rules) keep no state in the process between requests.

## Decision

PostgreSQL holds a list of mail domains. Each row is a domain name and a flag that says whether the domain is open to agents. A domain that is not open is operator-only.

The config domain stays the primary domain. It needs no row and counts as open. An inbox created without a domain goes there, as before. A row for the primary domain can close it to agents.

`inbai domain add --domain <name>` creates the domain in Stalwart, as before, and then asks `inbaid` to put it on the list. A new domain is operator-only. `inbai domain open <name>` and `inbai domain close <name>` change the flag. Adding a domain that is on the list leaves its flag as it is.

`POST /v1/inboxes`, `POST /v1/inboxes/generate`, and the MCP tool `create_inbox` take an optional `domain`. One function in the service layer decides whether the caller may create an inbox in that domain. It reads the list from PostgreSQL on every create:

- The operator creates inboxes in the primary domain and in every domain on the list. Another domain is `400`.
- An agent with `inbox:create` or `inbox:provision` creates inboxes in the primary domain, unless a row closes it, and in the domains that are open. Any other domain is `403`. The answer is the same for an operator-only domain and for a domain the server does not have.

The decision is made before an `Idempotency-Key` is reserved and before the mail server is called. The domain is part of the request an `Idempotency-Key` is bound to, and a request without a domain is bound as it was before.

Closing a domain stops agents from creating inboxes in it. It changes nothing else: the inboxes it holds keep their grants and keep sending and receiving.

Opening a domain opens it to every agent that may create inboxes. There is no list of domains per agent. To give one agent an address in an operator-only domain, the operator creates the inbox and grants it to that agent.

`GET /v1/me` and the MCP tool `whoami` list the domains the caller may create inboxes in. An agent never sees an operator-only domain there.

The list needs PostgreSQL. Without a database the server has the primary domain only, and the domain routes answer `503`.

## Consequences

One server can hold addresses in several domains, and the operator decides which of them agents may use.

A change to the list applies to the next request on every replica. The cost is one more database read on each inbox create.

Two places know about a domain: Stalwart and the list. `inbai domain add` writes to Stalwart first. When `inbaid` does not answer, the domain is in Stalwart only, the command exits 1, and a rerun finishes the job. A domain on the list that Stalwart does not have fails at create with a mail backend error.

A domain cannot be removed. The service account has no permission to delete a domain in Stalwart, and the inboxes in a domain would need a decision of their own. An operator closes a domain instead.

A server without a database cannot serve a second domain.

A restore replaces the domain list with the one in the backup. A backup made before this change has no list and leaves the table as it is.
