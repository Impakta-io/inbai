Status: current — `inbai doctor` reports DNS, reverse DNS, port 25, TLS, blocklists, and whether agent registration is on. `inbaid` writes one JSON line per request. Common relay, init, and startup errors are covered below.

# Troubleshooting

## inbai doctor

`inbai doctor` is the first check when mail does not flow. It reads the zone file from the server named in the config file and compares it with what this machine can see.

```sh
inbai doctor
```

Each check line is `ok` or `fix`. The command exits 0 only when every check line is `ok`. The last line, `Registration`, is not a check: it is neither `ok` nor `fix`, and it does not change the exit code. After you publish DNS records, run `inbai doctor --wait 30m` to keep checking until every check line is `ok`.

| Line | A fix means |
| --- | --- |
| `DNS` | Publish the quoted MX or TXT record. TXT is where SPF, DKIM, and DMARC live. |
| `PTR` | Ask the host's IP provider to set reverse DNS to the mail hostname. |
| `Port 25` | Allow inbound TCP 25 from the internet to the mail host. |
| `API address` | Shown when `config.json` has `publicUrl`. Publish an `A` record for the API host name with the server's public IPv4 address. Remote MCP clients need IPv4. |
| `TLS`, with `publicUrl` | The API host name must present a certificate public clients trust. After `inbai init --public`, Caddy obtains one once the `A` record resolves and inbound TCP 80 and 443 reach the host. `docker compose -f <config-dir>/stack/compose.yaml logs caddy` shows why it has not. |
| `TLS`, without `publicUrl` | The check is on port 443 of the mail host, and the certificate Stalwart generates does not pass. A local trial keeps this line as a fix. |
| `Blocklist` | The address is listed, or the list refused the query. Request removal before sending mail. |
| `Registration` | Not a check: never a fix, and it does not change the exit code or what `--wait` waits for. It says whether anyone with the connect code can register an agent. Run `inbai connect-code off` once your agents are connected. `not checked` says why, for example no token, or no answer from `inbaid` at the API URL. |

`doctor` checks Spamhaus ZEN and SpamCop. It does not send a message.

The fix text for each line is the one `inbai doctor` prints. [Run inbAI on a public host](public-host.md#7-run-the-check) shows a passing report.

When nothing answers at Stalwart's URL after a Docker-mode `init`, `doctor` prints no lines and exits 1. It prints the connection error, the `docker compose ps -a` command for the stack, and says to run `inbai init` again if Stalwart is stopped or `init` was interrupted. See [Init was interrupted](#init-was-interrupted).

## Request logs

`inbaid` writes one JSON object per request to standard error. The fields are `time`, `requestId`, `client`, `method`, `path`, `status`, and `durationMs`.

`client` is the IP address of the caller, so the log holds personal data. It is the peer address, or the right-most `X-Forwarded-For` entry when the peer is loopback, such as the Caddy proxy.

When a proxy on another machine or in a container sits in front of `inbaid`, as in `deploy/compose`, `client` is that proxy's address, and the proxy's own access log has the caller. When that proxy has a public address, every caller behind it shares that address and one count of failed credentials, so 10 failures in a minute give all of them `429` until the minute has passed.

The path has no query string. Headers and bodies are not written, so a token in `Authorization` does not appear.

The response header `X-Request-Id` is the same value. Send that header when you want to choose the ID. Use letters, digits, `.`, `_`, and `-`, up to 64 characters. Quote `requestId` when you report a failed call.

## Relay authentication failures

`inbai domain relay` authenticates to Stalwart as `operator@<domain>`, not with the service API key. It uses `INBAI_OPERATOR_PASSWORD` when set, then the operator password Docker-mode `inbai init` stored in `config.json`, then `INBAI_RECOVERY_PASSWORD`. Common failures:

- **Permission denied from Stalwart on `domain relay`:** the operator role on `operator@<domain>` lacks the MTA route permissions. Run `inbai init` again. A rerun adds any permission a role is missing. Then retry `inbai domain relay`. Docker mode handles recovery mode itself. An external Stalwart must be started in recovery mode first and left afterwards.
- **`domain relay needs INBAI_OPERATOR_PASSWORD` after Docker-mode init:** the config was written by an older `inbai`, which did not keep the operator password. Run `inbai init` again with the same domain. It sets a new operator password and stores it.
- **401 from Stalwart on `domain relay`:** the password does not match `operator@<domain>`. Unset `INBAI_OPERATOR_PASSWORD` to use the stored one, or, after external-mode init, export the value init used as `INBAI_RECOVERY_PASSWORD`.
- **Missing relay password:** `inbai domain relay` reads the upstream SMTP password only from `INBAI_RELAY_PASSWORD`. It is not accepted as a flag.
- **Upstream relay rejects mail or TLS fails:** check `--port` (default `587`), `--implicit-tls` for port `465`, and `--allow-invalid-certs` only for a private relay whose certificate is not publicly trusted.

## Init says port 25, 80, or 443 is in use

`inbai init --public` connects to the port on `127.0.0.1` and on each address of the host's network interfaces (IPv4, and IPv6 other than link-local) before it writes anything. If something answers, it stops with `port 25 is already in use on this host`, names the address that answered, and prints a command such as `sudo ss -ltnp 'sport = :25'`.

To fix it:

1. Run that command to see the process.
2. Stop it. It is often a system mail server such as Postfix, or a web server on 80 or 443.
3. Run `init` again.

Nothing was written, so a rerun is safe.

- Port 25 can move with `--smtp-port`, but 80 and 443 cannot, because Caddy needs them.
- A rerun on a host that already has a public install skips this check. `--skip-preflight` skips it too, and Docker then fails on the port instead.

## Init says this host is a public install

`inbai init` without `--public` on a host set up with `--public` stops with:

```text
init: this host is a public install; add --public to keep it, or --local to switch it back to a local trial.
Nothing was written or changed.
```

Nothing was written, started, or stopped. To upgrade or repair the public host, run the same command again with `--public`.

To turn the host into a local trial on purpose, add `--local` instead:

- SMTP goes back to loopback, so outside mail stops arriving.
- Caddy is removed, so the API host stops answering.

See [Switch back to a local trial](public-host.md#switch-back-to-a-local-trial).

If you set `publicUrl` by hand for your own reverse proxy on a local install, `init` does not count that as public.

## Init times out

Docker-mode `inbai init` pulls images first and prints Docker's progress. Stalwart then has 5 minutes to answer. When it does not, init prints the Stalwart container's state (for example `stalwart exited with code 2`), then the last 40 lines of the Stalwart log, then the last 15 lines of the PostgreSQL log, and stops. It ends with a hint chosen from those logs:

- **`Permission denied` in the Stalwart log:** a mount is not writable by the container user. Fix the owner or mode of the mounted directory, then run `inbai init` again.
- **`password authentication failed` in the PostgreSQL log:** see the next paragraph.
- **Stalwart exited with neither:** read the Stalwart log above the hint.
- **Anything else:** Stalwart did not answer in time; read both logs.

A common cause of the password failure is a volume left by an earlier install with the same Compose project. Its PostgreSQL database keeps the password it was created with, so Stalwart cannot sign in with the new one. Init prints the exact command to remove those volumes only in this case. It has this form:

```sh
docker compose -p inbai -f "<config-dir>/stack/compose.yaml" down -v
```

That deletes the earlier install's mail, inboxes, and accounts. Run `inbai init` again afterwards.

## Init was interrupted

Docker-mode `inbai init` starts Stalwart in recovery mode, with a one-time admin password, to set up the domain. It then recreates the container in normal mode.

When init is stopped with Ctrl-C or `SIGTERM`, it switches Stalwart back to normal mode before it exits. It exits with code 130 for Ctrl-C and 143 for `SIGTERM`, and it does not write `config.json`. If the switch fails, init says that the Stalwart container may still be in recovery mode.

When init is killed outright, with `kill -9` or a power cut, it cannot switch back. The container keeps running in recovery mode until the next reboot or Docker restart. A recovery-mode container has no restart policy, so after that it stays stopped instead of serving the recovery API. `inbai doctor` then says that Stalwart does not answer.

In every case, run `inbai init` again with the same domain and flags. It starts Stalwart in recovery mode with a new password, finishes the setup, and switches it back to normal mode.

## Everything stopped after a reboot

The stack that `inbai init` writes sets `restart: unless-stopped`, so Docker starts its containers again after a reboot. A stack from an older `inbai` has no policy; run `inbai init` again with the same domain to add it.

Containers stopped with `docker compose stop` or `down` stay stopped. So does a Stalwart container that an interrupted `init` left in recovery mode; see [Init was interrupted](#init-was-interrupted). See [After a reboot](public-host.md#after-a-reboot) for what to check.

## `inbai` gets 401 from `inbaid`

An exported `INBAI_OPERATOR_TOKEN` comes before `operatorToken` in `config.json`, for `inbai` and for `inbaid serve`. When the two processes see different values, every call is `401`. Unset the variable in both shells to use the stored token, or export the same value in both.

## `/mcp` answers 403 Forbidden

`inbaid` checks the `Origin` header on `/mcp`, as MCP requires against DNS rebinding. A request is `403` before its token is read when its `Origin` is neither:

- the origin of the public URL (`publicUrl` or `INBAI_PUBLIC_URL`), nor
- a loopback origin (`localhost`, `127.0.0.1`, or `[::1]`, any port).

A request without `Origin` is not affected. A browser-based MCP client sends `Origin`: open it on `localhost`, or reach `inbaid` through the public URL.

When neither is set, the public URL is `http://` followed by the listen address. See [MCP](../agents/mcp.md).

## Requests fail with 401 after `docker compose down -v`

The service API key in `config.json` belonged to the deleted Stalwart database. Run `inbai init` again with the same domain. It sees that Stalwart refuses the key, issues a new one, and saves it. Then restart `inbaid`.

## Secret too short on startup

`inbaid serve` exits with code 2 when either of these is too short:

- **`INBAI_SIGNING_KEY` is shorter than 32 bytes.** A short signing key lets any agent holding an access token search for the key offline and then mint operator tokens.
- **The operator token is shorter than 32 characters.** The token is `INBAI_OPERATOR_TOKEN`, or `operatorToken` in the config file. A short operator token can be guessed over the network.

Generate a value that passes with `openssl rand -hex 32`. `inbai init` and `inbai login` refuse a shorter `INBAI_OPERATOR_TOKEN` for the same reason. Values that `inbai init` and `inbaid` generate are long enough.

When the database already holds a signing key shorter than 32 bytes, because an older version stored a short `INBAI_SIGNING_KEY`, `inbaid` refuses to start and says so. To fix it:

1. Stop every `inbaid` process.
2. Run `DELETE FROM signing_key;` in the `inbai` database.
3. Start again.

`inbaid` stores a new random key, or the `INBAI_SIGNING_KEY` you set if it is at least 32 bytes. Access tokens issued before that stop working, and each agent gets a new one by exchanging its client secret.

## Signing key mismatch on startup

When `inbaid` has a database (`databaseUrl` in `config.json`, or `INBAI_DATABASE_URL`), it stores the access-token signing key in PostgreSQL. If you also set `INBAI_SIGNING_KEY`, it must match the stored key. A different value stops startup with `signing key does not match the database`. Unset `INBAI_SIGNING_KEY` to adopt the stored key, or set the same value on every replica.

## Next steps

- [Run inbAI on a public host](public-host.md)
- [After a reboot](public-host.md#after-a-reboot)
- [Switch back to a local trial](public-host.md#switch-back-to-a-local-trial)
- [MCP](../agents/mcp.md)
