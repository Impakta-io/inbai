Status: current

# Compose stack

This Compose file runs PostgreSQL 16, Stalwart, and `inbaid` in Docker, all three, and Caddy as a fourth service when you ask for it. Use it when you want `inbaid` in a container too.

Most readers do not need it. `inbai init` already starts PostgreSQL and Stalwart for you, and you run `inbaid` on the host. That path is the [Quickstart](../../docs/guides/quickstart.md) for a trial and [Run inbAI on a public host](../../docs/guides/public-host.md) for a real server, and the public-host path also gives you HTTPS. This stack gives you HTTPS for the API only after the optional [public steps](#public-api-host-with-https). Read [What this stack does not do](#what-this-stack-does-not-do) before you choose it.

Stalwart's data store is PostgreSQL. That layout was exercised in the spike recorded in [ADR 0008](../../docs/adr/0008-stalwart-postgresql-store.md).

## What you need

- A Linux or macOS computer with Docker Engine and the Compose plugin. Check with `docker compose version`.
- `inbai` on the host, for `inbai init`. See [Install](../../docs/guides/install.md).
- A clone of this repository. The `inbaid` image is built from it, so the first start compiles Go code and takes a few minutes.
- `openssl`, to make random passwords.
- Port 25 free on the host. This file publishes it on all interfaces. For the public steps you also need ports 80 and 443 free and a DNS name for the API.

## Steps

Run every command from this directory (`deploy/compose`) in one shell, so the variables you export stay set.

### 1. Choose the passwords

```sh
export PG_PASSWORD="$(openssl rand -hex 24)"
export STALWART_RECOVERY_ADMIN_PASSWORD="$(openssl rand -hex 24)"
export INBAI_CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/inbai"
mkdir -p "$INBAI_CONFIG_DIR"
```

Keep the two passwords somewhere safe. `docker compose` stops with a message when either one is unset. The two must differ, and [why](#why-three-separate-passwords) is at the end of this page.

On macOS, set `INBAI_CONFIG_DIR` to `"$HOME/Library/Application Support/inbai"` instead. That is the folder `inbai init` writes to unless `--config` selects another file. `INBAI_CONFIG_DIR` must be that folder, and the file inside it must be named `config.json`.

### 2. Start the stack in recovery mode

```sh
export STALWART_RECOVERY_MODE=1
docker compose up -d
```

Expected: Docker builds the `inbaid` image, then reports `postgres`, `stalwart`, and `inbaid` as started. `docker compose logs inbaid` shows `waiting for /config/config.json`. That is correct: `inbaid` waits until step 3 has written the config.

Recovery mode serves Stalwart's management API on port 8080 inside the container. This file publishes that port on `127.0.0.1` only. Do not publish it on a public address.

### 3. Set up the domain

```sh
export INBAI_RECOVERY_PASSWORD="$STALWART_RECOVERY_ADMIN_PASSWORD"
inbai init --url http://127.0.0.1:8080 --stalwart-url https://127.0.0.1:8443 --domain example.com
```

`--stalwart-url` stores the address where this file publishes Stalwart's HTTPS, on the loopback interface. Replace `example.com` with your domain. If the domain already receives mail at another provider, use a subdomain: see [A domain that already has mail](../../docs/guides/domain-setup.md#a-domain-that-already-has-mail).

Expected: output that ends like this (the path differs on your computer):

```text
Domain example.com is ready.
Operator login is operator@example.com.
Service account is service@example.com.
Message retention is 30 days.
API URL is http://127.0.0.1:8787.
Wrote /home/you/.config/inbai/config.json
No connect code yet: init has no inbAI database URL. After inbaid starts, run: inbai connect-code rotate
Set STALWART_RECOVERY_MODE=0 and start the stack again before sending mail.
```

`init` creates the domain, the login `operator@example.com`, and a service account, and writes the service API key to `config.json`. It does not print the key. Message retention defaults to 30 days.

`init` has one password input, so the operator login starts with the same value as `STALWART_RECOVERY_ADMIN_PASSWORD`. It never equals `PG_PASSWORD`. Change the operator password in Stalwart afterwards if you want the two to differ.

The line about the connect code is expected here. In this stack only the `inbaid` container knows the inbAI database, so `init` cannot make the code that lets agents register themselves. After step 4, `inbai connect-code rotate` makes one and prints it once. See [Connect code](../../docs/guides/agents.md#connect-code).

If it fails with a connection error, step 2 is not finished. Run `docker compose ps` and wait until `stalwart` is running.

### 4. Leave recovery mode

```sh
export STALWART_RECOVERY_MODE=0
docker compose up -d
```

Expected: `stalwart` is recreated, and `inbaid` is running. `docker compose logs inbaid` no longer shows the waiting line.

The log also shows a warning that `inbaid` listens on `0.0.0.0:8787`, which other machines can reach. That is expected here: the address is inside the container, and Docker publishes it on `127.0.0.1:8787` only. Check that the `ports` line of `inbaid` in `compose.yaml` still starts with `127.0.0.1:`. A second warning about the sign-in issuer goes away once step 8 sets `INBAI_PUBLIC_URL`.

Leave recovery mode before you create an inbox. `inbaid` answers mail routes only after Stalwart serves HTTPS.

### 5. Publish the DNS records

```sh
inbai domain add
```

Expected: a zone file, then one status line per record. Copy the records into DNS and run the command again until each says `published`. The records and statuses are in [Domain setup](../../docs/guides/domain-setup.md).

The certificate on `127.0.0.1:8443` is the one Stalwart generates, so `domain add` skips certificate verification for the stored `127.0.0.1` URL.

### 6. Create an inbox and send a message

```sh
inbai inbox create alice
inbai message send --from alice@example.com --to alice@example.com --subject hello --body hello
inbai message list alice@example.com
```

Expected: `Created alice@example.com`, `Sent hello to alice@example.com`, then a line with the subject and a preview. `inbai` reads the operator token from `config.json`.

Do not export `INBAI_OPERATOR_TOKEN`. `init` stores a generated token, the `inbaid` container reads it from the config, and `inbai` on the host reads it from the same file. An exported value that differs from the stored token makes `inbai` fail with 401. To choose the token yourself, export it before step 3 and before step 2's `docker compose up -d`. It must be at least 32 characters, for example `openssl rand -hex 32`.

## Public API host with HTTPS

Do these steps after step 6 when remote agents, or a hosted MCP client that signs in by URL, must reach the API. They start the `caddy` service, which is in the `public` profile and does not start otherwise. Caddy gets a certificate for your API host name and proxies `/mcp`, `/v1/*`, `/oauth/*`, `/.well-known/*`, and `/healthz` to the `inbaid` container over the Compose network. It answers `404` for every other path, so `/metrics`, `/readyz`, and `/v1/hooks/ingest` stay local. The route list is the one `inbai init --public` uses, and a test keeps the two equal. The sign-in design is in [ADR 0014](../../docs/adr/0014-authorization-code-sign-in.md), and the host requirements are in [Run inbAI on a public host](../../docs/guides/public-host.md).

Stalwart's own HTTPS stays on `127.0.0.1:8443` (`HTTPS_BIND`) in both cases, so its JMAP and management API are never public. Do not set `HTTPS_BIND` to a public address.

With Caddy started, every `/v1/*` route except `/v1/hooks/ingest` answers from the internet, operator routes included, and the operator token and the connect code are what guard them. See [What public mode puts on the internet](../../docs/guides/public-host.md#what-public-mode-puts-on-the-internet).

### 7. Point a DNS name at the server

Create an `A` record for the API host name, for example `mcp.example.com`, that points at this server's public IPv4 address. Open ports 80 and 443 in the firewall. Caddy needs port 80 for its certificate. Use a name that is not your mail host, because port 443 is Caddy's now.

### 8. Start Caddy and tell `inbaid` its public URL

```sh
export API_HOST=mcp.example.com
export INBAI_PUBLIC_URL=https://mcp.example.com
docker compose --profile public up -d
```

Replace `mcp.example.com` with your name. `INBAI_PUBLIC_URL` must be the `https` URL with no path, and must match `API_HOST`. Compose recreates `inbaid`, which now reports that URL as the issuer in the OAuth metadata.

Expected: `caddy` is started and `docker compose logs caddy` shows a certificate was obtained. Keep both variables exported on every later `docker compose` command, or the services are recreated without them.

Caddy writes an access log line for each request to the same container log, and Docker keeps at most five files of 10 MB each. Each line holds the caller's IP address, so the log holds personal data. In this setup `inbaid` sees Caddy's container address, so the `client` field of the `inbaid` [request log](../../docs/guides/troubleshooting.md#request-logs) is that address, and the limit on failed credentials per address does not apply. Read the caller's address in the Caddy log.

### 9. Check it

```sh
curl https://mcp.example.com/healthz
curl -i https://mcp.example.com/readyz
inbai doctor
```

Expected: `healthz` answers `ok`, `readyz` answers `404`, and the TLS line of `inbai doctor` passes once the config knows the public URL. Set `publicUrl` in `config.json` to the same URL if `doctor` or `inbai connect` still print `http://127.0.0.1:8787`.

### Upgrade a stack you already run

Earlier versions of this file published Stalwart's HTTPS on port 443 of every interface, which exposed Stalwart's JMAP and management API. Now port 443 is Caddy's and Stalwart's HTTPS is on `127.0.0.1:8443`. To upgrade:

1. Pull this change and export `PG_PASSWORD`, `STALWART_RECOVERY_ADMIN_PASSWORD`, and `INBAI_CONFIG_DIR` again.
2. Run `docker compose up -d`. Compose recreates `stalwart` with the new binding. Nothing else changes: `inbaid` reaches Stalwart at `https://stalwart` on the Compose network.
3. Change `stalwartUrl` in `$INBAI_CONFIG_DIR/config.json` from `https://127.0.0.1` to `https://127.0.0.1:8443`, or `inbai domain`, `inbai doctor`, and `inbai domain relay` stop reaching Stalwart. To keep the old address instead, set `HTTPS_BIND=127.0.0.1:443`, and do not start `caddy` on the same host.
4. Anything Stalwart served on public port 443, such as an MTA-STS policy, is no longer reachable from outside. See [Ports and MTA-STS](../../docs/guides/domain-setup.md#ports-and-mta-sts).
5. For HTTPS on the API, follow steps 7 to 9.

## What this stack does not do

- **No HTTPS for the API by default.** `inbaid` publishes only `127.0.0.1:8787`. Without the [public steps](#public-api-host-with-https) remote agents cannot reach it, `INBAI_PUBLIC_URL` stays unset, and sign-in by URL does not work. `inbai doctor` keeps its TLS line as a fix until a certificate that public clients trust is in place.
- **No relay.** After Stalwart has left recovery mode, `inbai domain relay` points other domains at an authenticated SMTP server. See [Outbound mail](../../docs/guides/domain-setup.md#outbound-mail). `INBAI_OPERATOR_PASSWORD` is the operator password from step 3, which is `STALWART_RECOVERY_ADMIN_PASSWORD` unless you changed it.
- **No second `inbaid` on the host.** Do not run `inbaid serve` next to the container. Port 5432 is not published, so a host process cannot reach this database. Tokens carry the listen address as their audience. The container listens on `0.0.0.0:8787` and a host process on `127.0.0.1:8787`, so one does not accept the other's tokens. A second replica that shares tokens and queues needs the same database and the same `--addr`.

## Upgrade Stalwart

This file pins `stalwartlabs/stalwart:v1`.

1. Stop `inbaid` and back up the inbAI database (`inbai backup`) and Stalwart's `stalwart` database and volume. See [Backup](../../docs/guides/backup.md).
2. Pull a newer image on the same tag, or change the tag in `compose.yaml`. Then recreate the containers. Export `PG_PASSWORD`, `STALWART_RECOVERY_ADMIN_PASSWORD`, and `INBAI_CONFIG_DIR` again first, because Compose needs them even to restart:

   ```sh
   docker compose pull stalwart
   docker compose up -d
   ```

3. Check `inbai doctor`, and `curl http://127.0.0.1:8787/healthz` and `curl http://127.0.0.1:8787/readyz` on the host.

## Restart after a reboot

Every service, `caddy` included, sets `restart: unless-stopped`. After a reboot or a Docker restart, Docker starts them again if the Docker service starts at boot. They stay stopped after `docker compose stop` or `docker compose down`. A container keeps the environment it was created with, so a reboot between step 2 and step 4 starts Stalwart in recovery mode again. Finish step 4 first.

## Stop and remove

With the same three variables exported (and `--profile public` if you started Caddy), stop the containers and keep the data:

```sh
docker compose down
```

Add `-v` to delete the `postgres` and `stalwart` volumes. That deletes all mail, inboxes, accounts, and inbAI state. Remove `$INBAI_CONFIG_DIR/config.json` as well if you are decommissioning the host, and also before you run `inbai init` again after `down -v`: with an external Stalwart, `init` does not check the saved API key.

## Why three separate passwords

| Variable | What it protects | Why it is its own value |
| --- | --- | --- |
| `PG_PASSWORD` | The PostgreSQL superuser `stalwart`, which owns every mailbox record and the inbAI database. | Only `postgres`, `stalwart`, and `inbaid` need it, on the Compose network. Port 5432 is not published. |
| `STALWART_RECOVERY_ADMIN_PASSWORD` | The Stalwart recovery administrator `admin`, which can change any account, domain, and route. | It is the master key to the mail server, and the stack publishes port 25 on all interfaces. It should not also open the database. |
| `INBAI_RECOVERY_PASSWORD` | `inbai init` signs in with it, and then sets the same value as the password of `operator@<domain>`, the login that can change the outbound route. | `init` has one password input, so it equals the recovery administrator password at first. |

A leaked value then opens one door and not all of them.

The entrypoints accept any characters in `PG_PASSWORD` except a newline, carriage return, or tab. They escape the value for the Stalwart JSON file and percent-encode it for the `inbaid` database URL. `openssl rand -hex 24` avoids the question.

The service account uses the service role from [ADR 0009](../../docs/adr/0009-impersonating-service-account.md). That role can impersonate inboxes. The operator account can also change the outbound route. The service account cannot.

The Postgres service also creates a database named `inbai` for the event log. The `inbaid` entrypoint builds the database URL `postgres://stalwart:<percent-encoded password>@postgres:5432/inbai?sslmode=disable` on the Compose network. Inside the container, `INBAI_STALWART_URL` is `https://stalwart`, so the server does not use the `https://127.0.0.1` address stored for the host CLI. `INBAI_TLS_INSECURE=1` skips verification of the certificate Stalwart generates.

The access-token signing key is stored in the `inbai` database, so another `inbaid` process that uses the same database and `--addr` verifies the same tokens. Set `INBAI_SIGNING_KEY` on every process only when you want to choose the key. That value must match the key already stored, and it must be at least 32 bytes, for example `openssl rand -hex 32`. Without a database, a missing key is generated in memory and never printed.
