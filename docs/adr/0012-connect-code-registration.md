Status: current

# ADR 0012: Connect code and self-registered agents

- Status: accepted
- Date: 2026-12-07

## Context

Only an operator can create an agent. `ProvisionAgent` refuses every other caller, so each new agent costs the operator a command on the server and a secret to hand over. The goal is that the operator sets up the server once and every agent after that connects without the operator.

A server that sends mail under the operator's domain cannot let strangers register. Something has to show that an agent was invited.

An agent is not a row. It is the name in a credential, and grants are keyed by that name. `auth.Directory.Create` does not check that a name is new, so a second credential that names an existing agent holds that agent's grants.

## Decision

A server has one connect code. `inbai init` generates it and prints it once. PostgreSQL stores its SHA-256 hash. The code is 16 characters of Crockford base32 in four groups, 80 random bits. The operator replaces it with `inbai connect-code rotate` and turns registration off with `inbai connect-code off`. A rotation does not affect agents that already registered.

Presenting the connect code registers a new agent. The server generates the agent id. A caller never chooses it, because a chosen name could be the name of an existing agent. A caller may send a label, which is shown to the operator and decides nothing.

A registered agent receives one grant, `inbox:create` on `*`, described in [ADR 0015](0015-inbox-ownership-and-sharing.md). It holds no grant on any inbox, so it is isolated from every other agent from the start. Each registration writes an `agent.register` audit row.

The code is presented in two places: `POST /v1/register`, which returns the agent id and an agent key ([ADR 0013](0013-agent-keys.md)), and the sign-in page ([ADR 0014](0014-authorization-code-sign-in.md)).

The operator sets the largest number of registered agents. The default is 100, and `0` removes the limit. A wrong code is refused, and nothing else happens to registration: there is no lockout. The code has 80 random bits, so guessing does not find it, and a lockout would let anyone who can reach the server stop new agents from registering. Failures are counted, and the audit log records at most one row a minute for them, so a flood cannot fill it.

`inbai agent reconnect <agent>` prints a reconnect code: the same format, single use, valid 15 minutes. Presented in place of the connect code, it adds a credential to that existing agent and creates no new one. This is how a connection that was removed gets its inboxes back.

Registration needs PostgreSQL and a mail backend that creates inboxes. It is off with `INBAI_MAIL=imap`.

Not chosen:

- Open registration. Anyone who finds the URL could send mail as the operator's domain.
- A secret in the connector URL. Every agent would be one identity, and removing one agent would change the URL for all.
- One shared workspace where every agent sees every inbox. The maintainer chose isolation.
- A code per agent. That keeps the operator command this record removes.
- An external identity provider. See [ADR 0014](0014-authorization-code-sign-in.md).

## Consequences

Anyone who holds the connect code can register agents up to the limit, and each can send mail within the send quotas. A leaked code is rotated, and the agents it registered are suspended one by one.

The operator sees generated ids, not names an agent picked. The label is the only hint of which agent is which.

Nothing slows a caller that sends wrong codes except the size of the code. The safety of registration rests on the code staying secret and on rotating it when it leaks.

`ProvisionAgent`, `Grant`, `Revoke`, suspension, and the limits stay with the operator.

## Notes

- 2026-12-19: wrong codes are now limited per client address. This is not a lockout. An address that sends 10 wrong codes in one minute, on `POST /v1/register` or the sign-in page, gets `429` for the rest of that minute. Registration stays open for every other address, and the code is never turned off. The same count covers bearers that `/v1` and `/mcp` refuse. Loopback and private addresses are never limited. A caller that sends wrong codes from one address is now slowed to 10 a minute, so the Consequences sentence about what slows such a caller no longer holds for one address.
