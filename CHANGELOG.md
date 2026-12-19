Status: current

# Changelog

Versions follow semantic versioning. What stays stable during beta is in [What beta promises](docs/contributing/releasing.md#what-beta-promises). A change that needs action from you has a bold **Upgrade:** line. The release process is in [releasing.md](docs/contributing/releasing.md).

## Unreleased

Changes since `v0.1.0-alpha.8`. Read the **Upgrade** line under Changed before upgrading.

### Added

- The `inbaid` request log has a `client` field with the caller's IP address: the peer address, or the right-most `X-Forwarded-For` entry when the peer is loopback, such as Caddy. The log now holds personal data. See [Request logs](docs/guides/troubleshooting.md#request-logs).
- Failed credentials are limited per client address. A bearer that `/v1` or `/mcp` refuses with `401`, and a wrong code on `POST /v1/register` or the sign-in page, count as failures. An address with 10 failures in one minute gets `429` with `Retry-After: 60` on those routes until the minute has passed. Registration stays open for every other address. Loopback and private addresses are never limited, and an IPv6 address counts with its `/64`. The notes in [ADR 0012](docs/adr/0012-connect-code-registration.md) and [ADR 0014](docs/adr/0014-authorization-code-sign-in.md) say what is limited and what is not.
- `inbai doctor` ends with a `Registration` line that says whether anyone with the connect code can register an agent, and how many have. It reads `GET /v1/connect-code` and never changes the exit code. A new section, [What public mode puts on the internet](docs/guides/public-host.md#what-public-mode-puts-on-the-internet), says which routes a public host serves and what guards them.
- `inbai` warns on standard error when its API URL is `http` on a host that is not loopback, because the token travels unencrypted. `inbaid serve` warns on standard error when `--addr` is not a loopback address, and again when no public URL is set. Both are warnings only: standard output and exit codes do not change.

### Changed

- **Upgrade:** with `--public`, Caddy writes an access log line for each request to the container log, and Docker keeps at most five files of 10 MB each for the `caddy` container. Caddy writes `Authorization` and `Cookie` as `REDACTED`. The log holds IP addresses. Run `inbai init --public` again on an existing public install to get the access log and the cap. See [Run inbAI on a public host](docs/guides/public-host.md#4-set-up-the-server).

- The release doc now says what beta promises: what stays stable, what can change in any release, what is experimental, and which version gets security fixes.
- Docs and examples say Grok Build where they said Cursor. The product was renamed. The config folder `.cursor` and the paging and event cursors keep their names.
- `examples/cursor/` moved to `examples/grok-build/`, so a link to the old folder no longer resolves.
- New example pages for Claude Code, Grok Bot and OpenBot.
- The install script, the Homebrew formula and the help text now use the new GitHub organisation `keystonelabs-hub`. The documented brew command is now `brew install keystonelabs-hub/tap/inbai`. Existing installs need no step, and the old tap name keeps working through GitHub's redirect.
- `inbai backup` and `inbai restore` read `databaseUrl` from the config file when `INBAI_DATABASE_URL` is not set, so after Docker-mode `inbai init` they need no variable. The variable still wins. Both take `--config`, and neither prints the database address, not in an error either. The [backup guide](docs/guides/backup.md) now starts with an install made by `inbai init` and has a section on rolling back an upgrade.
- The docs and the `inbaid` help text now label IMAP mode, sign-in by URL, and running several `inbaid` replicas as experimental. What that means is in [What beta promises](docs/contributing/releasing.md#what-beta-promises).
- The Go module path is now `github.com/keystonelabs-hub/inbai`. Nothing changes for installs; only people who build from source with their own tooling notice.
- **Upgrade:** `POST /v1/register` refuses a field other than `code` and `label` with `400` and `unknown field "<name>"`, as every other `/v1` route does. Before, it ignored the field. An MCP tool refuses an argument its `inputSchema` does not list with the tool error `unknown argument "<name>"` and does nothing. Before, it ignored the argument. A client must send only the documented fields and arguments. `POST /oauth/register` and the Stalwart ingest hook still ignore fields they do not know.

### Fixed

- A rerun of `inbai init` without `--hostname`, `--api-host`, `--pg-port`, `--https-port`, `--smtp-port`, or `--recovery-port` keeps the value the first run stored. It used to go back to the default, such as `mail.<domain>` or `api.<domain>`. A flag you give still changes the value, and `init` prints one line that says what changes. The SMTP port still moves to 25 with a first `--public` and back with `--local`.
- Reading, downloading an attachment of, or replying to a message the inbox does not have is `404` with `message was not found: <messageId>`, and the MCP tools show the same text. Before, it was `502` with `internal error`. Any other mail server failure is still `502`.
- A JSON body with a field the route does not have is `400` with `unknown field "<name>"`. Before, the detail said `request body is not JSON`.
- `inbai init --public` no longer shows a carrier-grade NAT or reserved address (such as one in `100.64.0.0/10`) as the value of the API `A` record. It shows the placeholder, as it does for a private address.

## v0.1.0-alpha.8 (2026-12-18)

Pre-alpha release. Changes since `v0.1.0-alpha.7`. Read the **Upgrade** line under Changed before upgrading.

### Added

- **More mail domains.** One server serves several mail domains. `inbai domain add --domain example.org` adds a domain, which starts operator-only: the operator creates inboxes in it and agents do not. `inbai domain open` and `inbai domain close` change that on the next request, with no restart, and `inbai domain list` prints each domain. `POST /v1/inboxes`, `POST /v1/inboxes/generate`, the MCP tool `create_inbox`, `inbai inbox create`, and `inbai inbox generate` take an optional `domain`; without it the inbox is in the config domain as before. `GET /v1/me` and `whoami` list the domains the caller may create inboxes in as `domains`. An agent that names a domain that is not open gets `403`, with the same answer for a domain the server does not have. Closing a domain leaves its inboxes working. The routes are `GET /v1/domains` and `PUT /v1/domains/{name}`, operator only, and the list needs PostgreSQL. The decision is in [ADR 0016](docs/adr/0016-mail-domain-list.md).
- MCP `initialize` gives a client a title and icons to show for the server. `serverInfo.title` is `inbAI` from revision `2025-06-18` on, and with revision `2025-11-25` `serverInfo.icons` holds a 64 by 64 pixel PNG and an SVG as `data:` URIs. `serverInfo.name` stays `inbai`. Whether an app shows them is up to the app (#152).

### Changed

- **Upgrade:** `inbai domain add --domain <name>` for a domain other than the config domain also asks the running `inbaid` to put the domain on its list. When `inbaid` does not answer, or runs without PostgreSQL, the command still creates the domain in Stalwart and prints the records, and then exits 1. Before, it exited 0 and did not need `inbaid`. `inbai domain add` for the config domain is unchanged.
- A backup also holds the mail domain list. A file written by an earlier version restores and leaves the list as it is.
- `inbai init` in Docker mode ends with one grouped summary: `Save now` (the connect code), `Connect agents`, numbered `Do next` steps, and `Server`. `init --public` adds `Required DNS records`, with each record that mail needs in full and its status, names the optional records, and counts the ones an inbAI host does not need. The API `A` record shows this server's address when the mail host name already resolves to one public IPv4 address that this server has; otherwise it keeps the placeholder. `init --public` now makes the connect code after the service step, so a Ctrl-C there leaves no code that nobody saw. The flat lines such as `Domain ... is ready.`, `Public URL is ...`, and `Next: publish ...` are gone from Docker mode; a script that read them must read `--json` instead. `--json` keeps its keys and adds `required` to each `mailDnsRecords` item. External mode and `inbai domain add` print what they did before.
- The operator's `GET /v1/inboxes` and `inbai inbox list` show an inbox in another domain with its own address. Before, every address ended in the config domain.

### Fixed

- `wait_for_message` returns each change as `id`, `kind`, and `subject`. Before, it returned a full message with an empty `preview`, a zero `receivedAt`, and an empty `authentication`, and `subject` held the kind. `subject` still repeats `kind`, so a caller that reads `id` or `subject` is not affected. `get_message` reads the message.
- The MCP tools `list_messages` and `search_messages`, and the REST list and search routes, no longer return `"authentication":{}` for every message. Before, that empty object read as "no SPF, DKIM, or DMARC result" when the real results were `pass`. List and search entries now have no `authentication` key, and `get_message` and `GET /v1/inboxes/{id}/messages/{messageId}` return it as before, with an empty object meaning nothing was recorded. A caller that read `authentication` from a list entry now finds the key absent: read the message to get the results.

## v0.1.0-alpha.7 (2026-12-14)

Pre-alpha release. Changes since `v0.1.0-alpha.6`. Read the **Upgrade** line under Changed before upgrading.

### Changed

- **Upgrade:** `POST /oauth/authorize` answers a correct code with status `200` and a page that sends the browser on to the redirect URI, by a refresh and a link. Before, it answered `303`. A browser is not affected. A program that read the `Location` header of that answer must read the target from the page, or register with `POST /v1/register` (#150).

### Fixed

- Sign-in by URL works with an app whose redirect URI redirects again, such as Grok Build. Before, the browser blocked the second redirect under the page's `form-action` rule, and pressing Connect did nothing (#150).
- The outbound port 25 check of `inbai init --public` connects over IPv4 only, as the mail server does. Before, on a host with IPv6 it could connect over IPv6 and report the port open while IPv4 was blocked (#149).

## v0.1.0-alpha.6 (2026-12-14)

Pre-alpha release. Changes since `v0.1.0-alpha.5`. Read the **Upgrade** lines under Changed before upgrading.

### Changed

- **Upgrade:** MCP `initialize` answers with the revision the client asked for when it is `2025-11-25`, `2025-06-18`, or `2025-03-26`, and with `2025-11-25` otherwise. Before, every client was answered `2026-07-28`, which this server does not implement (it needs `server/discover` and no `initialize`). A client that pinned `2026-07-28` now negotiates `2025-11-25` (#106).
- **Upgrade:** Over HTTP, a request other than `initialize` whose `MCP-Protocol-Version` header names another revision is `400` with a plain-text body. A request without the header is served as before (#106).
- **Upgrade:** `/mcp` and `inbai mcp serve` accept a JSON-RPC batch of at most 50 messages. A longer batch is refused with error `-32600`. A JSON-RPC response sent by a client gets no reply (#106).
- **Upgrade:** `inbai init --public` now serves the API over HTTPS at `https://api.<domain>` through a Caddy container (`caddy:2`, host networking, so public mode needs a Linux host). Stalwart's HTTPS listens on `127.0.0.1:8443` instead of public port 443, and `--public` rejects 80 and 443 for any of its port flags. Port 25 stays public. Run `inbai init --public` again on an existing public install: it rewrites the stack, moves Stalwart off public 443 and starts Caddy, and keeps the data, passwords, API key, and tokens. Then publish the A record it prints, open port 80, restart `inbaid serve` to read the new `publicUrl`, and run `inbai doctor`. Anything Stalwart served on public 443, such as an MTA-STS policy, is no longer reachable there. `--api-host` is optional and defaults to `api.<domain>`. A local install, one without `--public`, is unchanged (#109).
- **Upgrade:** A rerun of `inbai init` in Docker mode creates a connect code when the server has none, and prints it once. Registration is open once a code exists: anyone who holds the code can register an agent, up to the agent limit. `inbai connect-code off` closes registration, and `inbai connect-code rotate` replaces the code (#115).
- **Upgrade:** No caller but the operator can set a storage quota above the server default or clear it. This applies to an agent with `manage` when it sets a quota, and to an agent with `inbox:create` or `inbox:provision` when it creates an inbox (#113).
- **Upgrade:** An agent that calls `GET /v1/inboxes` gets the inboxes it holds a grant on, with its permissions. Before, it got `403`. `DELETE /v1/inboxes/{id}` is allowed for the inbox's owner as well as the operator (#113).
- **Upgrade:** `inbai agent create` and `POST /v1/agents` refuse the names `operator` and `anonymous`, and names that start with `agent-`. An existing agent with such a name keeps working (#115).
- **Upgrade:** The protected-resource metadata names `<public URL>/mcp` as `resource`. Before, it named the bare public URL. It is also served at `/.well-known/oauth-protected-resource/mcp`, and a `401` on `/mcp` points there (#119).
- **Upgrade:** A rerun of `inbai init --public` on a Linux host with systemd installs or replaces `/etc/systemd/system/inbaid.service`, writes a drop-in beside it, and restarts `inbaid`. An override made with `systemctl edit` is kept and still wins. A unit file edited in place is replaced. `--no-service` skips this (#124).
- **Upgrade:** The Compose stack sets `restart: unless-stopped` on its containers, so they start again after a reboot. An existing install gets this when `inbai init` runs again with the same domain and flags; the rerun recreates the containers and keeps the volumes (#122).
- **Upgrade:** `inbai init --public` checks first that the SMTP port, 80, and 443 are free, and stops before it writes anything when one is taken. A rerun on a host that is already a public install skips the check. `--skip-preflight` turns it off (#123).
- **Upgrade:** The hand-run Compose stack in `deploy/compose` binds Stalwart's HTTPS to `127.0.0.1:8443` (`HTTPS_BIND`). Before, it published port 443 on every interface, which exposed Stalwart's own JMAP and management API. After `docker compose up -d`, change `stalwartUrl` in `config.json` from `https://127.0.0.1` to `https://127.0.0.1:8443`, or `inbai domain` and `inbai doctor` no longer reach Stalwart. Anything Stalwart served on public port 443 is no longer reachable from outside. The steps are in the [Compose stack README](deploy/compose/README.md) (#134).
- **Upgrade:** `/mcp` checks the `Origin` header before the token, as MCP requires against DNS rebinding. A request with an `Origin` that is neither the origin of the public URL nor a loopback origin (`localhost`, `127.0.0.1`, or `[::1]`, any port) is `403`. A request without `Origin` is served as before, which covers the CLI, server-side agents, and hosted clients (#130).
- **Upgrade:** On a host that is a public install, `inbai init` without `--public` refuses before it changes anything, with exit code 2. Before, it silently switched the host back to a local trial: SMTP returned to loopback and outside mail stopped. Give `--public` to keep the host public, or the new `--local` to switch it back. `--local` removes Caddy and clears the `publicUrl` that `--public` wrote; a `publicUrl` set by hand and the `inbaid` service stay. A local install with a `publicUrl` set by hand no longer counts as a public install, so `init --public` checks the ports on it (#136).
- **Upgrade:** In external mode, `inbai init` refuses `--public`, `--stack-dir`, `--pg-port`, `--https-port`, `--smtp-port`, and `--recovery-port` with exit code 2. Before, it ignored them, so `--public` with `INBAI_RECOVERY_PASSWORD` left in the shell set up no Caddy, no public URL, and no service, without a word. In external mode the first line on standard error says what selected it. `--hostname` must be a DNS host name and is lowercased (#138).
- **Upgrade:** `inbai init --public` and `inbai service install` follow the stored `apiUrl`. When it is an `http` URL on a loopback host with a port, Caddy proxies to that address and the service starts `inbaid serve --addr` with it. Before, both used `127.0.0.1:8787` whatever the URL said. An install whose `apiUrl` names another loopback port gets the new address the next time either command runs (#137).
- The `401` detail on `/v1/*` and `/mcp` names `POST <public URL>/v1/register` (#115).
- A backup also holds agent registrations, the connect code hash, agent key hashes, registered OAuth clients, and connections. It never holds an authorization code, a refresh token, or a reconnect code, so after a restore every client that signed in through the browser signs in again (#114, #115, #119, #120).
- `inbai mcp serve` returns the same message fields as `/mcp`: `from`, `replyTo`, `receivedAt`, `messageId`, `inReplyTo`, `references`, the attachment `blobId`, and `authentication` and `senderAllowed`, which an agent uses to judge untrusted mail. An agent on stdio no longer sees an empty `authentication` object (#112).
- `inbai doctor` checks that the public URL's host has an IPv4 address and a trusted certificate, instead of checking the mail host on port 443. Without a public URL it checks as before (#109).

### Fixed

- `inbai init` in Docker mode catches Ctrl-C and `SIGTERM`, switches Stalwart out of recovery mode, and exits with code 130 or 143 without writing `config.json`. Before, an interrupted `init` left Stalwart in recovery mode, and the restart policy brought it back that way after a reboot. A Stalwart container in recovery mode now has no restart policy, so one left by `kill -9` or a power cut stays stopped. When Stalwart does not answer, `inbai doctor` names the command that shows the stack's state and says to run `inbai init` again (#132).
- A rerun of `inbai init` without `--public` stops and removes the Caddy container that an earlier `--public` run started. Before, it kept ports 80 and 443 and kept serving the API host. The certificate volume and the `Caddyfile` are kept (#133).
- The hand-run Compose stack in `deploy/compose` has an optional `caddy` service (`docker compose --profile public up -d` with `API_HOST` set) that serves the API over HTTPS with the same route list as `inbai init --public`, and it passes `INBAI_PUBLIC_URL` to `inbaid`, so sign-in by URL works there (#134).
- MCP `initialize` reports the build version in `serverInfo.version`. Before, it was always `0.0.0-dev` (#131).
- A rerun of `inbai init --public` that changes the Caddyfile, for another API host or API URL, restarts Caddy. Before, the running Caddy kept the old file (#137).
- The port check of `inbai init --public` looks at every address of the host, IPv4 and IPv6, and names the address that answered. Before, it dialled `127.0.0.1` only and missed a listener bound to one other address (#139).
- In IMAP mode a message's text is at most 1 MiB and `textTruncated` marks a cut body, as on Stalwart. Before, the IMAP backend returned the whole body (#140).
- `inbaid serve` without a config file names the file it looked for and says to run `inbai init`. Before, it said `INBAI_OPERATOR_TOKEN is required` (#141).
- The `reply_message` tool declares its optional `subject` argument (#142).
- `inbai init` prints the stack's path as it is in the commands it suggests. Before, backslashes were doubled on Windows (#143).

### Added

- **Connect code.** One code per server lets an agent register itself: `POST /v1/register` with the code answers with a new agent id, an agent key, and the MCP URL. The server chooses the id. A wrong code is `401`; there is no lockout, and refusals are counted and audited at most once a minute. The server holds at most 100 registered agents by default (`inbai connect-code limit <n>`, `0` for no limit). `inbai init` prints the first code, and `inbai connect-code status|rotate|on|off|limit` and `inbai agent list` manage it. Registration needs PostgreSQL and the Stalwart backend. See [ADR 0012](docs/adr/0012-connect-code-registration.md) (#115).
- **Agent keys.** A long-lived credential, `inbai_ak_…`, for a client that can only send one fixed `Authorization` header. It works on `/v1/*` and `/mcp` with its agent's grants and never as the operator. An agent has at most 10 keys that are not revoked. The operator issues, lists, and revokes them with `inbai agent key create|list|revoke`. See [ADR 0013](docs/adr/0013-agent-keys.md) (#114).
- **Sign-in by URL.** A hosted MCP client that takes only a URL signs in through a page on the server that asks for the connect code. Each sign-in becomes its own agent. It uses the authorization code grant with PKCE, client ID metadata documents or dynamic client registration (`POST /oauth/register`), and rotating refresh tokens. The tokens work on `/mcp` only. `INBAI_OAUTH_REDIRECT_HOSTS` restricts where a sign-in may send a person back to. The server keeps at most 10,000 registered clients; when that is full, the oldest client that no sign-in used makes room. Registration has no rate limit. The operator lists and revokes sign-ins with `inbai connection list|revoke`. Sign-in needs PostgreSQL, the Stalwart backend, and a public URL that is `https`, or `http` on a loopback host. See [ADR 0014](docs/adr/0014-authorization-code-sign-in.md) (#119, #126).
- **Reconnect codes.** `inbai agent reconnect <agent>` prints a code that works once within 15 minutes. Used where the connect code goes, it adds a key or a sign-in to that agent instead of making a new one. It is for a client that lost its key, was removed and added again, or must sign in again after a restore (#120).
- **Inbox ownership and sharing.** An agent with `inbox:create` creates inboxes it then owns, at most 10 by default (`INBAI_AGENT_INBOX_LIMIT`). The owner may send from them unless `INBAI_OWNER_SENDS=false`, may delete them, and may share `read`, `send`, `reply`, or `delete` that it holds itself with another agent and take it back. `GET /v1/me` returns the caller's id, limits, and inbox count. See [ADR 0015](docs/adr/0015-inbox-ownership-and-sharing.md) (#113).
- MCP tools for an agent's own inboxes, on `/mcp` and `inbai mcp serve`: `whoami`, `list_inboxes`, `create_inbox`, `delete_inbox`, `share_inbox`, `unshare_inbox`, `get_allowlist`, `set_allowlist`, and `get_quota`. Tools that delete or share carry `destructiveHint`, and read tools carry `readOnlyHint` (#116).
- `inbai service install` installs `inbaid` as a systemd service: the packaged unit, a drop-in with the user and the config path, `enable --now`, and a wait for `/healthz`. It uses `sudo` when the user is not root. `inbai init --public` runs it and still succeeds when the service cannot be installed. `inbai service status` and `inbai service uninstall` go with it (#124).
- `inbai init --public` also warns when outbound port 25 looks blocked and when the mail host's reverse DNS is missing or does not match (#123).
- `inbai init --public` prints the mail DNS records to publish, and `inbai doctor --wait <duration>` repeats the checks every 20 seconds until every line is `ok` or the time runs out (#125).
- `INBAI_PUBLIC_URL`, or `publicUrl` in the config file, sets the base URL `inbaid` advertises as the OAuth issuer and in `resource_metadata`. Set it to the HTTPS URL of a reverse proxy so remote MCP clients accept the metadata. The variable wins, and IMAP mode reads only the variable. The value is `https`, or `http` on a loopback host, with no path, and a bad value stops `inbaid` with exit code 2. Unset, behavior is unchanged (#105).
- `inbai init --api-host` sets the API host name for `--public` (#109).
- `packaging/install.sh` installs `inbai` and `inbaid` from a release archive after it checks the SHA-256, and `packaging/systemd/inbaid.service` runs `inbaid serve` as a service. See [Install](docs/guides/install.md) (#107).

### Project

- Decision records 0012 to 0015 are accepted. They describe connect codes, agent keys, authorization code sign-in, and inbox ownership (#108).
- The setup guides show the connect code and how to connect a first agent, by URL from an app or with one request (#121, #127).
- Documentation corrections for the operator, agent, and contributor guides (#110, #111).
- Decision records 0005 and 0006 carry a dated note on what `inbaid` holds in the process without a database. The MCP guide says the paging cursor is opaque, and the public host guide says systemd restarts `inbaid` until PostgreSQL answers (#144, #145, #146).

## v0.1.0-alpha.5 (2026-11-24)

Pre-alpha release. Changes since `v0.1.0-alpha.4`. No upgrade steps.

### Changed

- The agent guide in `docs/agents` is written for agents and tells them never to use the operator token. The operator's steps for issuing and managing agent credentials moved to [Agent credentials](docs/guides/agents.md). The MCP `initialize` result carries the same rule as `instructions` (#102).

## v0.1.0-alpha.4 (2026-11-24)

Pre-alpha release. Changes since `v0.1.0-alpha.3`. Read the **Upgrade** lines under Changed before upgrading.

### Security

- A message read reports SPF, DKIM, and DMARC only from the top-most `Authentication-Results` header our own server wrote. Mail submitted on our own server carries no verified results (#76, #86).
- Mail is sent only as the inbox: its own address or one the mail server lets it send as. A `reply` grant answers only the original sender. Another `to` also needs `send` (#71).
- `inbaid` refuses short signing keys and operator tokens, and no longer prints a generated signing key (#73).
- A webhook stops when its creator loses `read` on the inbox or is suspended (#72).
- An agent token is refused with `503` when the server cannot read whether the agent is suspended (#68).
- Only the agent that started a bulk job, or an operator, can read it (#67).
- Unexpected errors return a request id instead of their text. The listener limits header, request, response, and idle time, and `POST /oauth/token` accepts at most 4 KiB (#66).
- IMAP mode verifies certificates, supports STARTTLS, and refuses a plaintext login to a host that is not loopback unless `INBAI_ALLOW_PLAINTEXT_AUTH=1` (#77).
- The CLI escapes ids it puts in API paths (#52).
- The Compose stack uses a separate secret for PostgreSQL and the Stalwart recovery administrator, and quotes them safely (#70).

### Changed

- **Upgrade:** Run `inbai init` again with the same domain. The rerun gives the inbox, service, and operator roles the delete permissions they lacked (#82), sets Stalwart to write its own `Authentication-Results` header on every message (#86), stores an operator password for `domain relay` in Docker mode (#69), and rewrites the Docker-mode stack without port 587 (#85). An external Stalwart must be in recovery mode for the rerun.
- **Upgrade:** `inbaid serve` exits with code 2 when `INBAI_SIGNING_KEY` is shorter than 32 bytes or the operator token is shorter than 32 characters. A short key already in the database also stops startup. Values that `inbai init` and `inbaid` generate pass. The fix is in [troubleshooting](docs/guides/troubleshooting.md#secret-too-short-on-startup) (#73).
- **Upgrade:** In `deploy/compose`, replace `STALWART_RECOVERY_ADMIN=admin:<password>` with `STALWART_RECOVERY_ADMIN_PASSWORD=<password>`. It and `PG_PASSWORD` are now required (#70).
- **Upgrade:** IMAP mode: `INBAI_IMAP_TLS=1` is deprecated and prints a notice. Set `INBAI_IMAP_SECURITY` and `INBAI_SMTP_SECURITY` instead. Without them, ports 143, 587, and 25 use STARTTLS. A deployment that sends on port 587 with `INBAI_IMAP_TLS=1` needs `INBAI_SMTP_SECURITY=starttls` (#77).
- The stacks no longer publish port 587. Agents send through the API. `inbai init --submission-port` is ignored (#85).
- Events are deleted 30 days after they are logged (`INBAI_EVENT_RETENTION_DAYS`, `0` keeps them). Finished webhook deliveries are deleted after 7 days (`INBAI_DELIVERY_RETENTION_DAYS`). Done and failed jobs and old send counters are pruned too (#83).
- Webhooks are delivered concurrently, one POST at a time per webhook (`INBAI_WEBHOOK_WORKERS`, default 16). A failed delivery is retried for about 31 hours. After a failure, events for one webhook can arrive out of `id` order (#83).
- IMAP mode keeps mail unless `INBAI_RETENTION_DAYS` or `inbai retention` turns retention on (#51).
- Message lists are newest first (#74).
- An `Idempotency-Key` is held while its request runs and bound to that request. A concurrent repeat is `409`, and the same key with a different request is `422` (#78).
- Creating an inbox whose address exists is `409`. The `operator` and `service` accounts are not listed, created, or deleted as inboxes (#82).
- `wait_for_message` takes an `after` cursor and returns one. Without `after` it waits for new changes only. It needs a database (#56).
- `inbai doctor` only reads. It reports a domain Stalwart does not have instead of creating it, and does not fail on an IPv6 address (#65).
- `inbai login --client-id` and `inbai login --clear` keep `operatorToken` (#62).
- `inbai help`, `inbai help <command>` and `--help` on every command print full help; `inbai` and `inbaid` with no arguments print help instead of the version (#97).
- Commands that take an inbox address, such as `message list`, `message send --from`, and `inbox delete`, also accept a bare local part like `alice` and use the config domain, as `inbox create` does (#99).
- **Upgrade:** with several `inbaid` replicas, upgrade them together. A bulk job queued by this version and claimed by an older replica fails (#94).
- When `inbai init` times out, it prints Stalwart's state and log first and a hint that matches the cause (#92).

### Fixed

- `POST /v1/inboxes/generate` holds its `Idempotency-Key` while it runs and binds it to the prefix and count, like create, send, and reply. A concurrent repeat is `409` instead of a second batch or job, and the same key with another prefix or count is `422` instead of the first result (#98).
- Message delete, the retention sweep, and `inbai inbox delete` work on Stalwart after the `inbai init` rerun (#82).
- Deleting an inbox removes its grants, webhooks, allowlist, retention setting, event cursor, and create `Idempotency-Key` (#84).
- `docker compose down -v` removes every volume the stacks create. Stalwart's generated configuration lives in a temporary filesystem instead of a new anonymous volume per container (#87).
- A refused send or delete is `502` with the mail server's reason, and a refused send gives its quota back (#53).
- When the mail server can no longer report changes, the feed records a `resync` event and continues (#75).
- The event sweep continues past an inbox that fails (#54).
- `inbai init` is safe to rerun: it replaces an API key Stalwart refuses after `down -v`, keeps the retention period, writes `config.json` atomically, and prints the container logs on a timeout (#69).
- Large messages are read instead of failing on a truncated response (#64).
- `inbai mcp serve` renews its client-credential token (#55).
- IMAP mode selects the mailbox before searching, parses responses strictly, and names the account and step when a login fails (#63, #80).
- `inbai message reply` usage shows flags before arguments (#57).
- With several `inbaid` replicas, a webhook delivery is no longer claimed and posted twice when another replica finished it during the claim, and a late result from a sender whose lease ended no longer marks a delivered webhook as failed (#100).
- Without a database, send-quota counters are pruned once their window has passed and idempotency keys after 24 hours, so a long-running `inbaid` no longer grows without bound (#91).

### Added

- `textTruncated` on a message whose body was cut at 1 MiB (#79).
- `GET /v1/webhooks` and `DELETE /v1/webhooks/{id}`. An agent may hold 10 webhooks per inbox (#72).
- MCP `list_messages` and `search_messages` take a `cursor` and return `next` (#74).
- `GET /v1/events?latest=true` (#56).
- `existing` in the bulk-generate result, which `inbai inbox generate` reports (#81, #82).
- `INBAI_AUTHSERV_ID` for IMAP mode (#76).
- `INBAI_IMAP_SECURITY`, `INBAI_SMTP_SECURITY`, `INBAI_ALLOW_PLAINTEXT_AUTH`, and `INBAI_IMAP_TLS_INSECURE` (#77).
- `inbai init --api-url` sets the `inbaid` address later commands use. A rerun keeps it (#87).
- `POST /v1/agents/{name}/resume` and `inbai agent resume <name>` let an operator undo a suspension (#93).

### Project

- CI runs the PostgreSQL-backed tests on every pull request, and `main` merges through a merge queue (#89, #96).
- ADR 0011 records that operators authenticate with a static token, replacing that part of ADR 0006 (#90).
- `mailbackend.InboxSpec` no longer carries Stalwart's domain and role ids; the Stalwart backend owns them (#94).

## v0.1.0-alpha.3 (2026-11-24)

Pre-alpha release.

- Mail sent through the Stalwart backend is filed in the sender's `Sent` mailbox, marked read, instead of as a draft in `Inbox`. It falls back to `Drafts`, then `Inbox`, only if `Sent` does not exist. Existing installs do not need to run `inbai init` again.
- `message list` and `message search` return only received mail from `Inbox`. Sending to yourself no longer shows two copies.
- Sending to another recipient no longer adds an outbound message to the sender's event feed.

## v0.1.0-alpha.2 (2026-11-24)

Pre-alpha release.

- `inbai init --domain <name>` starts a local PostgreSQL and Stalwart stack in Docker, bootstraps it, and writes the config. It needs no environment variables and no repository clone.
- Local Docker mode binds loopback-only ports (`8443`, `2525`, `5870`, `5433`, `8080`). `--public` binds `25`, `587`, and `443` on all interfaces.
- `inbai init` generates an operator token and stores it, with the database URL, in `config.json` (mode `0600`). `inbaid serve` and `inbai` read both from there. `INBAI_OPERATOR_TOKEN` and `INBAI_DATABASE_URL` still override them.
- The README has an install section, and the install, quickstart, and agent guides match the published release.

## v0.1.0-alpha.1 (2026-11-24)

Pre-alpha release.

- Operator CLI (`inbai`) and control-plane server (`inbaid`) published for macOS, Linux, and Windows, and via Homebrew (`brew install impakta-io/tap/inbai`).
- Stalwart JMAP integration: `init`, `domain add`, `domain relay`, `doctor`, inbox create/list/delete/generate, sender allowlists, per-inbox disk storage quotas, message send/list/search/get/reply/delete, and attachment upload/download.
- OAuth 2.1 client credentials, per-inbox grants (`read`, `send`, `reply`, `delete`, `manage`, `inbox:provision`), `inbai login`, audit log, retention sweeps, and send/rate quotas.
- Streamable HTTP MCP (`/mcp`) and stdio MCP (`inbai mcp serve`) with untrusted external-content markers.
- PostgreSQL-backed durable state, `FOR UPDATE SKIP LOCKED` job queue, event feed, signed webhooks (with private-address SSRF protection), Stalwart ingest hint, hard-bounce suppression, metrics, and `inbai backup`/`restore`.
- Generic IMAP/SMTP `MailBackend` (`INBAI_MAIL=imap`), framework examples, and `tools/load`.
