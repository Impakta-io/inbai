Status: current

# ADR 0014: Authorization code sign-in for MCP clients

- Status: accepted
- Date: 2026-12-07

## Context

Hosted MCP clients add a server by its URL and then open a browser for an OAuth sign-in. They use the authorization code grant with PKCE. They do not use client credentials, and some accept no fixed token either, so [ADR 0013](0013-agent-keys.md) does not reach them. Their requests come from the vendor's network to a public HTTPS address.

[ADR 0006](0006-oauth-client-credentials.md) made `inbaid` its own authorization server and left human sign-in through an external OIDC provider for later. inbAI has no user accounts. The only people are the operator and whoever the operator gave the connect code to.

## Decision

`inbaid` stays the authorization server and adds the authorization code grant. The sign-in is the connect code of [ADR 0012](0012-connect-code-registration.md). There are no user accounts, no passwords, and no external identity provider.

- **Clients** are public and have no secret. A client identifies itself with a client ID metadata document or registers at `POST /oauth/register`. `inbaid` fetches a metadata document under the rules that guard webhook targets: `https` only, public addresses only, no redirects, a size limit, and a time limit.
- **Redirect URIs** match exactly one the client registered. `http` is accepted only for a loopback host, and there the port is ignored.
- **PKCE** with `S256` is required. A request without it is refused.
- **The page** at `GET /oauth/authorize` has one field, for a connect code or a reconnect code. It names the host of the redirect URI and the host of the client id. It carries a CSRF token and cannot be framed. A correct code registers an agent, or binds to an existing one, and redirects with `code`, `state`, and `iss`.
- **An authorization code** is single use, lives 60 seconds, and is bound to the client, the redirect URI, the challenge, and the resource.
- **The resource** is the MCP URL, `<public URL>/mcp`. A `resource` parameter that names anything else is refused. The access token carries it as its audience. `/mcp` accepts that token. `/v1/*` does not.
- **Access tokens** keep the signed format and the ten-minute life. Each also carries the id of its connection, which is checked on every request.
- **Refresh tokens** are opaque, stored as hashes, and replaced on every use. A replaced token presented again, after a short allowance for a retried request, revokes the connection. A refresh token unused for 90 days expires.
- **A connection** is one client's authorization for one agent. The operator lists and revokes connections. Suspending the agent stops them all.
- **Metadata** is served for the authorization server, and for the protected resource both at the root and under the `/mcp` path. It advertises `S256`, the `none` client authentication method, metadata documents, the registration endpoint, the `iss` parameter, and `offline_access`. Scopes carry no permission. Grants decide access, as before.

This record replaces one sentence of 0006: sign-in through an external OIDC provider is no longer a later decision. It is declined. Client credentials stay for the CLI, `inbai mcp serve`, and headless agents. [ADR 0011](0011-static-operator-token.md) stands. Nothing in this record issues an operator token, and no token from these grants sets the operator claim.

## Consequences

The project gets its first HTML page. `/oauth/authorize`, `/oauth/register`, and the token endpoint are reachable by anyone, so they are rate limited and their inputs are bounded.

Any site can register a client and send a person to the page. The page shows where the person will be sent back, and the connect code is still required. The operator can restrict redirect hosts to a list.

Fetching a metadata document is an outbound request to an address a caller chose. The webhook rules have to hold for it at connect time.

`inbaid` must know its public URL, and that URL must be `https`. The issuer, the resource, and the URL a person pastes have to agree to the character.

Clients differ in registration method, redirect URI, and refresh behaviour. A unit test cannot show that a given client connects. Each supported client is tested against a deployed server.

All of this uses the standard library. No dependency is added.

## Notes

- 2026-12-07: `POST /oauth/register` is no longer rate limited. A server-wide limit let anyone stop new clients from registering, the weakness [ADR 0012](0012-connect-code-registration.md) avoids by having no lockout on the connect code. The endpoint is bounded instead: the server keeps at most 10,000 registered clients, and a full table makes room by removing the oldest client that no sign-in used. The limits on fetching client ID metadata documents stay.
- 2026-12-14: the first try with a real client, Grok Build, the desktop app formerly called Cursor, on a deployed server stopped at the sign-in page. The form's POST answered with a `303` to the redirect URI, and the page's `form-action` listed this server and the origin of that URI. Grok Build's redirect URI on `www.cursor.com` redirects on to `cursor.com`, and a Chromium browser applies `form-action` to every redirect after a form post, so it blocked the second one and nothing happened. No list of sources can name the hops a client makes. The POST now answers with a page that moves on by a refresh and has a link, and `form-action` is `'self'` alone. A request the page refuses by redirect on GET is still a `303`.
- 2026-12-19: the Consequences say `/oauth/authorize`, `/oauth/register`, and the token endpoint are rate limited. That is no longer true of any of them as a whole. Failed credentials are now limited per client address: a wrong code on `POST /oauth/authorize` or `POST /v1/register`, and a bearer that `/v1` or `/mcp` refuses with `401`. An address with 10 failures in one minute is refused with `429` on those routes for the rest of that minute. Loopback and private addresses are never limited. The count lives in memory in one `inbaid` process, and a table of 4,096 addresses forgets the oldest first. `GET /oauth/authorize` and the token endpoint have no limit. `POST /oauth/register` is bounded by its table of clients, as the 2026-12-07 note says.
