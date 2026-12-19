Status: current

# CLI

This page covers each `inbai` command group: what it does, its flags, and what it prints.

- `inbai help`, or `inbai` with no arguments, lists every command.
- `inbai help <command>`, or `--help` after any command, prints its usage, flags, and examples. The [CLI reference](../reference/cli.md) also collects them.
- `inbai version` prints `inbai` and the release version. A build from source prints `inbai 0.0.0-dev`.

Every command except `backup` and `restore` reads `<config-dir>/config.json` unless `--config` names another file. The path for each OS is in [install](install.md#config-directory).

Commands that call `inbaid` authenticate with the first of these that is set:

1. `INBAI_OPERATOR_TOKEN`
2. `INBAI_CLIENT_ID` with `INBAI_CLIENT_SECRET`
3. The client credentials `inbai login` stored
4. `operatorToken` from that file

After `inbai init`, that is the operator token, with nothing to export.

Flags go before the arguments, as in `inbai message get --json alice@example.com <message-id>`.

## init

`inbai init` sets up PostgreSQL, Stalwart, your domain, and `config.json` in one command when Docker Compose is available:

```sh
inbai init --domain example.com
```

### What Docker mode does

By default, Docker mode:

1. Writes a Compose stack into `<config-dir>/stack`.
2. Generates a PostgreSQL password, an operator password, and an operator token.
3. Pulls any missing images.
4. Starts Stalwart in recovery mode with an ephemeral password. The password is never written to disk.
5. Bootstraps the domain.
6. Writes `config.json` (mode `0600`).
7. Restarts Stalwart out of recovery mode.

> [!NOTE]
> Stopped with Ctrl-C or `SIGTERM`, init also restarts Stalwart out of recovery mode before it exits. Run it again to finish. See [Init was interrupted](troubleshooting.md#init-was-interrupted).

A config directory that init creates gets mode `0700`. An existing directory keeps its mode.

The stack keeps Stalwart's generated configuration in a temporary filesystem, so `docker compose down -v` removes every volume the stack creates.

### Ports

Loopback-only ports (`8443`, `2525`, `5433`, `8080`) are used by default. To change that:

- Pass `--public` on a server to bind port `25` on all interfaces and start a Caddy proxy on ports `80` and `443`. Stalwart's HTTPS port stays on loopback.
- Or override ports with `--pg-port`, `--https-port`, `--smtp-port`, and `--recovery-port`.

The stack publishes no SMTP submission port, because agents send through the API. `--submission-port` is deprecated and ignored. Init prints a notice when it is given.

`--stack-dir` chooses another directory for the Compose files.

### Checks before a public install

With `--public`, init first runs three checks:

| Check | When it fails |
| --- | --- |
| Ports 25 (or `--smtp-port`), 80, and 443 are free | A taken port stops init before it writes any file. |
| Outbound port 25 is open | Init only warns. |
| The mail host's reverse DNS matches | Init only warns. |

`--skip-preflight` skips all three. With `--json`, the output has a `preflight` array of `name`, `status` (`ok`, `warning`, or `skipped`), and `detail`. See [Set up the server](public-host.md#4-set-up-the-server).

### External mode

To bootstrap an already-running Stalwart instance instead of starting Docker Compose, pass `--url` (or `--no-docker`) with `INBAI_RECOVERY_PASSWORD`:

```sh
export INBAI_RECOVERY_PASSWORD='the-recovery-password'
inbai init --url http://127.0.0.1:8080 --domain example.com
```

In external mode, init says so on the first line of standard error (not with `--json`). The line names what chose it:

- `init: external mode, because INBAI_RECOVERY_PASSWORD is set in the environment`
- or `--url is set`
- or `--no-docker is set`

Docker mode is the default and prints no such line. A variable left in your shell therefore still selects external mode, but not silently.

In external mode, `--public`, `--stack-dir`, `--pg-port`, `--https-port`, `--smtp-port`, and `--recovery-port` are an error (exit 2, nothing written). Only Docker mode uses them.

### Flags

| Flag | What it does |
| --- | --- |
| `--hostname` | The mail host name. It defaults to `mail.<domain>` on a first run. A rerun keeps the stored mail host name unless you pass the flag. |
| `--stalwart-url` | The HTTPS URL stored for later commands: `https://127.0.0.1:8443` in Docker mode, with or without `--public`, and `https://127.0.0.1` in external mode. |
| `--api-url` | The address of `inbaid` that every later command uses (`http://127.0.0.1:8787` when you do not set it). It must be an http or https URL with a host. A rerun keeps the stored address unless you pass the flag. |
| `--config` | Sets the file path. |
| `--json` | Prints the domain, the operator login, the retention period, the API URL, and the config path. |

A `--hostname` value you pass is trimmed, lowercased, and stripped of one trailing dot. It must be a DNS host name with at least two labels (`mx.example.com`), or init exits with an error before it writes anything.

Use `--api-url` when `inbaid` listens on another address or port. Also use it to keep a second config apart from a server that already answers on 8787.

`--json` never prints the service API key, the operator token, the operator password, or the database URL.

The command prints the retention period. A new install gets 30 days.

### Pull and start-up timeouts

Docker's pull progress goes to standard error. The pull has 30 minutes. After it, Stalwart has 5 minutes to answer.

On a timeout, init prints:

- the Stalwart container's state
- the last 40 lines of the Stalwart log
- the last 15 lines of the PostgreSQL log

When the PostgreSQL log shows a password failure, it also prints the command that removes volumes left by an earlier install with the same Compose project.

### The first connect code

After writing `config.json`, init makes the server's first [connect code](agents.md#connect-code) when it can reach the inbAI database, as it can in Docker mode.

- It prints the code once, with the URL agents register at. It writes it to no file and no log.
- With `--public`, it makes the code after the service step. It holds Ctrl-C and SIGTERM until it has printed the code, so a code is never made without being shown.
- `--json` returns it as `connectCode`.
- A rerun keeps the code and says one is set (`connectCodeSet` in JSON).
- When init has no database URL or cannot reach the database, it prints why. It also prints the command to run once `inbaid` is up, `inbai connect-code rotate` (`connectCodeNext` in JSON).

### Service install on a public host

With `--public` in Docker mode, init runs [`inbai service install`](#service) when the host is Linux with systemd. Then `inbaid` runs as a service and starts at boot.

It does this before it prints its result, because `sudo` may prompt for a password and the health check may take 30 seconds. `--no-service` skips it.

If the service cannot be installed, init still succeeds. That covers no systemd, not Linux, `sudo` missing or refused, and `inbaid` not found. The `Server` group says why, and `Do next` has a step to run `inbai service install`, or `inbaid serve`.

With `--json`, init does not prompt. It installs the service only when it is root or `sudo -n true` succeeds. It adds a `service` object (`installed`, `detail`) to the output.

Local init and external mode never touch systemd.

### The summary

In Docker mode, init ends with one summary on standard output, in groups:

| Group | What it has |
| --- | --- |
| `Save now` | The connect code, when init made one. |
| `Connect agents` | The URLs agents use. It says when a code is already set. |
| `Do next` | The steps left, numbered. A local init lists how to start `inbaid serve` and send a first message. A public init lists the DNS records, the ports, and `inbai doctor --wait 30m`. |
| `Required DNS records` | Public only. Each record that mail needs, with its status. It names the optional ones. Which records are required is in [Domain setup](domain-setup.md#the-records). |
| `Server` | The service, the config path, the stack and how to stop it, the API URL, the operator login, and the retention period. |

External mode prints one line per fact instead. It ends with `Set STALWART_RECOVERY_MODE=0 and start the stack again before sending mail.`

### Public and local hosts

On a host that is a public install, init without `--public` refuses before it writes or starts anything, and exits 2: `this host is a public install; add --public to keep it, or --local to switch it back to a local trial.`

A host counts as public when one of these is true:

- `config.json` has the `publicUrl` that `--public` wrote.
- The stack's `.env` has the `public` profile.
- The stack's `.env` publishes SMTP or HTTPS on every interface, as an install older than Caddy does.

`--local` states that you mean to switch back. Init then:

- writes a local stack
- removes the Caddy container
- clears `publicUrl` if `--public` wrote it, that is if it is `https://` and the host in the stack's `Caddyfile`

A `publicUrl` set by hand stays. The `inbaid` service stays installed; `inbai service uninstall` removes it. Init lists what changed, or adds a `switchedToLocal` object to the `--json` output.

`--local` on a host that is not public changes nothing. `--local` with `--public`, and `--local` in external mode, are usage errors. See [Switch back to a local trial](public-host.md#switch-back-to-a-local-trial).

### Run init again

Running init again reuses what is already saved on disk: the domain, the roles, the accounts, the PostgreSQL password, the operator password, the operator token, and the retention period.

It also brings the Stalwart side up to date:

- A role missing a permission inbAI needs gets it. Permissions added by hand are kept.
- Stalwart is set to write its own `Authentication-Results` header on every message it accepts.

A config without an operator password gets a new one, and Docker mode sets it on `operator@<domain>`.

In Docker mode, a rerun also checks the saved API key against Stalwart:

| Stalwart's answer | What init does |
| --- | --- |
| 401 or 403, as after `docker compose down -v` | Issues a new key and saves it. |
| The check fails any other way | Keeps the key and says so. |

## service

`inbai service install` makes `inbaid` run as a systemd service that starts at boot. Run it as the user that ran `inbai init`, after `init` has written `config.json`. `inbai init --public` already runs it.

```sh
inbai service install
```

On Linux with systemd, it:

1. Finds the user, the config file, and `inbaid`:
   - the user is the current user
   - the absolute path of `config.json` comes from `--config`, else the default path
   - the absolute path of `inbaid` comes from `--inbaid`, else the `inbaid` next to `inbai`, else the one on `PATH`

   It stops with a message if the config file does not exist or `inbaid` is not found. It refuses a user name or path that has whitespace, `%`, `$`, a quote, or a backslash, because it does not escape them for systemd.
2. Writes the packaged unit, unchanged, to `/etc/systemd/system/inbaid.service`. It also writes a drop-in, `/etc/systemd/system/inbaid.service.d/10-inbai.conf`, that always sets `User=` and `Environment=INBAI_CONFIG=`.

   The drop-in adds `ExecStart=` in two cases, both described in [install](install.md#run-inbaid-as-a-service): `inbaid` is not at `/usr/local/bin/inbaid`, or `apiUrl` is an `http` loopback address with a port, other than `http://127.0.0.1:8787`. In the second case `ExecStart=` carries `--addr` with that address.
3. Runs `systemctl daemon-reload` and `systemctl enable --now inbaid`. When the service was already running, it also runs `systemctl restart inbaid`, so a changed drop-in takes effect.
4. Waits up to 30 seconds for `GET <apiUrl>/healthz` to answer 200. On a timeout it prints `journalctl -u inbaid -e` and exits 1.

When the user is not root, each privileged step runs through `sudo`, which may prompt. If `sudo` is not installed, the command prints the commands to run as root.

| Flag | What it does |
| --- | --- |
| `--dry-run` | Prints the two files and every command, and changes nothing. |
| `--json` | Prints the result. |

On macOS, Windows, or a Linux host without systemd, it changes nothing and exits 1.

### Status and uninstall

- `inbai service status` prints whether the service is active and enabled, and whether `/healthz` answers. It exits 1 unless the service is active and answering.
- `inbai service uninstall` stops and disables the service and removes the unit and the drop-in. It leaves `config.json` and the containers alone.

## login

`inbai login` verifies credentials against `inbaid` and saves them in the config file (mode `0600`). Later commands then do not require exporting tokens on every run.

With an operator token:

```sh
# The token inbaid runs with: operatorToken in the server's config.json,
# or the INBAI_OPERATOR_TOKEN it was started with.
export INBAI_OPERATOR_TOKEN='the-operator-token'
inbai login --url http://127.0.0.1:8787
```

With an OAuth client credential:

```sh
export INBAI_CLIENT_SECRET='the-client-secret'
inbai login --url http://127.0.0.1:8787 --client-id <client-id>
```

### Run the CLI on another machine

On the host where `inbai init` ran, the CLI already has the token and no login is needed. Use `login` to run the CLI on another machine:

1. Put a TLS reverse proxy in front of `inbaid`.
2. Run `inbai login --url https://inbai.example.com` on the other machine.

With an `http` URL on another machine, `login` and later commands print a warning to standard error, because the token travels unencrypted. They still run. `localhost` and loopback addresses get no warning.

That writes a config file with only `apiUrl` and the credential. So `init`, `domain add`, `domain relay`, and `doctor` stay on the server host.

Message commands and `inbox delete` look an address up in the `inboxes` map of the local config. `inbox create` and `inbox generate` fill that map on the machine that ran them.

### Flags

| Flag | What it does |
| --- | --- |
| `--url` | Updates `apiUrl` in the config file. It defaults to the saved `apiUrl` or `http://127.0.0.1:8787`. |
| `--client-id` | The client id to log in with. `INBAI_CLIENT_ID` may be used instead. |
| `--json` | Prints the API URL, auth mode, client id (when set), and config path. It does not print secrets or bearer tokens. |
| `--clear` | Removes the stored `clientId` and `clientSecret` only, and leaves `operatorToken`. |

### What login stores

- Logging in with a client id stores `clientId` and `clientSecret`. It leaves `operatorToken` in the config file, because `inbaid serve` reads its operator token from that file.
- The CLI then acts as that client, since stored client credentials come before the stored `operatorToken`.
- Logging in with `INBAI_OPERATOR_TOKEN` stores that token and removes the stored client credentials.

Environment variables (`INBAI_OPERATOR_TOKEN`, `INBAI_CLIENT_ID`/`INBAI_CLIENT_SECRET`) still take precedence over stored credentials when set.

## domain add

`inbai domain add` prints the DNS zone file for the domain in the config file and checks the MX and TXT records. The details are in [domain setup](domain-setup.md).

| Flag | What it does |
| --- | --- |
| `--json` | Prints the zone and each check. |
| `--tls-insecure` | Skips certificate verification for a Stalwart URL that is not on localhost. `domain relay` and `doctor` take the same flag. |

### Add another mail domain

`inbai domain add --domain example.org` adds another mail domain to the server:

```sh
inbai domain add --domain example.org
```

It does three things:

1. Creates the domain in Stalwart.
2. Prints its DNS records.
3. Asks the running `inbaid` to put the domain on its list. `inbaid` needs PostgreSQL for that list.

The new domain is operator-only: you can create inboxes in it, and agents cannot. `--open` opens it to agents in the same run, as `inbai domain open` does.

When `inbaid` does not answer, the command still prints the records, says that `inbaid` does not list the domain yet, and exits 1. Start `inbaid` and run the command again. A rerun is safe, and it does not close a domain that is open.

## domain list, open, and close

These three commands call `inbaid` with the operator token. They need `inbaid` to have a database.

| Command | What it does |
| --- | --- |
| `inbai domain list` | Prints each mail domain and whether it is open to agents or operator-only. The config domain is first. `--json` prints the API response. |
| `inbai domain open example.org` | Lets every agent that may create inboxes create them in that domain. |
| `inbai domain close example.org` | Makes the domain operator-only again. |

Open and close both apply to the next request, with no restart of `inbaid`.

- Publish the domain's DNS records before you open it. Mail to an address in a domain without them does not arrive.
- Closing a domain stops agents from creating inboxes in it. The inboxes it holds keep sending and receiving, and their grants do not change.
- Opening a domain opens it to every agent with `inbox:create` or `inbox:provision`. To give one agent an address in an operator-only domain, create the inbox yourself and run `inbai agent grant <agent> <inbox-id> <permission>`.
- The config domain is open unless you run `inbai domain close` for it.
- A domain cannot be removed. Close it instead.

The whole flow is in [more mail domains](public-host.md#more-mail-domains).

## domain relay

`inbai domain relay` sends mail for other domains through an authenticated SMTP relay. Mail for a domain this server hosts stays local.

```sh
export INBAI_RELAY_PASSWORD='the-relay-password'
inbai domain relay --host smtp.example.net --user mailer
```

### Passwords

- The relay password is `INBAI_RELAY_PASSWORD`.
- The command signs in as `operator@<domain>`. It does not use the service API key.
- The operator password is `INBAI_OPERATOR_PASSWORD` when it is set. Otherwise the command uses the operator password that Docker-mode `inbai init` stored in `config.json`.
- After external-mode init, the operator password is the value init used as `INBAI_RECOVERY_PASSWORD`, so export one of the two.

### Flags

| Flag | What it does |
| --- | --- |
| `--port` | Defaults to 587. |
| `--implicit-tls` | For a relay that uses TLS from the first byte. |
| `--allow-invalid-certs` | Accepts a certificate that does not validate. |
| `--json` | Prints the host, port, and user. It does not print the password. |
| `--off` | Sends other domains to their MX hosts again. |

### If Stalwart refuses the change

The operator role holds the route permissions. The service account does not receive them.

If Stalwart refuses the change, run `inbai init` again: a rerun adds any permission a role is missing. Docker mode starts recovery mode itself. An external Stalwart must be in recovery mode first.

## doctor

`inbai doctor` checks the same MX and TXT records, then checks:

- reverse DNS
- port 25
- TLS on port 443
- the Spamhaus ZEN and SpamCop blocklists
- whether agents can register with the connect code, in a `Registration` line that never changes the exit code

| Flag | What it does |
| --- | --- |
| `--json` | Prints each check and whether the report is healthy. |
| `--wait 30m` | Keeps checking every 20 seconds until every check passes or the time runs out. After the first list, it prints only the lines that changed. It exits 1 when the time runs out, and `--json` then prints once at the end. |

| Exit code | When |
| --- | --- |
| `0` | The report is healthy. |
| `1` | Any check needs a fix. |

How to read a line is in [troubleshooting](troubleshooting.md).

## inbox create

`inbai inbox create <local-part>` asks `inbaid` to create one address. It finds a token in the order listed at the top of this page: the environment first, then the config file. It uses `apiUrl` from the config file, or `http://127.0.0.1:8787`.

```sh
inbai inbox create alice
```

That creates `alice@example.com` when the config domain is `example.com`. The address and account id are written into the config file.

| Flag | What it does |
| --- | --- |
| `--quota-bytes` | Sets the inbox's storage cap. |
| `--domain` | `inbai inbox create --domain example.org hello` creates `hello@example.org`, in a domain that `inbai domain add --domain` added. |
| `--json` | Prints the API response instead of a sentence. |

When an account already has that address, the command fails with a conflict and changes nothing. `operator` and `service` are refused the same way: `inbai init` created those accounts for itself, and they are not inboxes.

### inbox list and delete

`inbai inbox list` prints each address and account id, separated by a tab. It leaves out the operator and service accounts.

- The account id is the `<inbox-id>` the commands below take, and the `ACCOUNT_ID` in the agent guides.
- `--limit` sets the page size and `--cursor` asks for the next page. A line that starts with `next` is the cursor to pass back.
- `--json` prints the API response.

`inbai inbox delete alice@example.com` removes that account and the address from the config file. The server refuses to delete the operator or service account, and the config file is not changed.

Both commands use the operator token.

### inbox generate

`inbai inbox generate --count 10` asks `inbaid` to create `u00000@example.com` through `u00009@example.com`.

- `--prefix` changes the local-part prefix.
- `--domain` names another domain that `inbai domain add --domain` added.

When the server returns a job, the command polls it and prints progress. It records every address it created in the config file. It reports any it skipped because they already exist (`--json` lists them under `existing`). If every address already exists, the command fails.

### inbox allowlist

`inbai inbox allowlist set <inbox-id> ada@example.com example.com` stores a sender allowlist. An entry is one address or one domain. The list holds at most 100 entries.

- `inbai inbox allowlist get <inbox-id>` prints it.
- `inbai inbox allowlist clear <inbox-id>` removes it.

An operator can do this, and so can an agent with `manage` on that inbox.

> [!NOTE]
> The list does not stop mail from arriving. A later message read reports whether the sender matched.

### inbox quota

- `inbai inbox quota get <inbox-id>` prints the disk storage quota and current usage in bytes.
- `inbai inbox quota set <inbox-id> <limit-bytes>` sets the storage cap (`0` clears the cap).

New inboxes receive the server's product default of 100 MiB unless `--quota-bytes` is passed to `inbai inbox create` or `INBAI_STORAGE_QUOTA_BYTES` is changed on `inbaid`. An operator or an agent with `manage` on that inbox may change the quota.

An agent may set it from 1 byte up to the server default and may not clear it. When the server default is `0`, neither limit applies. See [Storage quota](agents.md#storage-quota).

## message send and message list

`inbai message send` submits one plain-text message as an address created with `inbox create`. `inbaid serve` must be running.

```sh
inbai message send --from alice@example.com --to bob@example.com --subject hello --body 'hello'
inbai message list alice@example.com
inbai message get alice@example.com <message-id>
```

Delivery to another server still depends on the DNS records from `domain add` and on Stalwart accepting the message.

### Which address you can use

The message commands look the address up in the `inboxes` map of the config file, which `inbox create` and `inbox generate` fill.

- A bare local part such as `alice` stands for `alice@` and the config domain, the way `inbox create` reads it. So `inbai message list alice` and `inbai message list alice@example.com` are the same.
- `inbox delete` and `inbox quota` take it too.
- Any other address fails with `is not in the config`, and the error names the full address.
- `inbox allowlist` takes the account id only.

### Commands and flags

| Command or flag | What it does |
| --- | --- |
| `--attach` | Adds one file. |
| `inbai message list` | Prints the subject and preview. |
| `--query` | Searches message text. |
| `--limit` and `--cursor` | Page the result. |
| `inbai message get` | Prints one message and each attachment as `blobId` and name. |
| `inbai message attachment --output note.txt alice@example.com <message-id> <blob-id>` | Writes that file. |
| `inbai message reply` | Answers a message. |
| `inbai message delete` | Removes a message. |
| `--json` | Prints the API document. `message send` and `message reply` print `{"status":"submitted"}`, and `message delete` prints `{"deleted":"<id>"}`. |

## agent

`inbai agent` creates agents, grants them permissions, and manages their keys. The permissions on an inbox are `read`, `send`, `reply`, `delete`, `manage`, and `owner`.

### Create, grant, and suspend

| Command | What it does |
| --- | --- |
| `inbai agent create ada` | Asks `inbaid` for a client id and a secret. The secret is shown once. |
| `inbai agent grant ada <inbox-id> read` | Records one permission. |
| `inbai agent grant ada '*' inbox:create` | Lets that agent create inboxes it owns, up to its limit. |
| `inbai agent grant ada '*' inbox:provision` | Lets that agent create inboxes and generate them in bulk. |
| `inbai agent revoke ada <inbox-id> read` | Removes one permission. |
| `inbai agent suspend ada` | Stops that agent from exchanging a secret or using an access token. |
| `inbai agent resume ada` | Lifts the suspension. |

The inbox id for `inbox:provision` is `*`. A read grant does not include it.

After `inbai agent resume ada`:

- The agent's secret works again, and so does an access token it got before the suspension, until that token expires.
- Grants are unchanged.
- A webhook the suspension disabled stays disabled, and the agent creates a new one.

Resuming an agent that is not suspended succeeds. `--json` prints the result. All five commands use the operator token.

`inbai agent create` refuses the names `operator` and `anonymous`, and those that start with `agent-`, which registration uses.

### Agent keys

`inbai agent key create ada` issues an agent key for a client that cannot exchange a secret and prints it once. `--label` adds display text.

- `inbai agent key list ada` prints each key's id, creation time, last use, state, and label, never the key.
- `inbai agent key revoke <key-id>` revokes one key; the next request with it is refused.

An agent holds at most ten keys that are not revoked. The key commands need `inbaid` to have a database and use the operator token.

The REST equivalents, and how to hand the credential to an agent without giving it the operator token, are in [Agent credentials](agents.md).

### Reconnect

`inbai agent reconnect <agent>` prints a reconnect code once. Entered where the connect code goes, it gives that existing agent a new key or connection and makes no agent.

- It works once, for 15 minutes, also while registration is off.
- `--json` prints the API response.
- The command uses the operator token and needs what registration needs.

When to use it is in [Agent credentials](agents.md#reconnect-an-agent).

### List agents

`inbai agent list` prints each agent's id, registration time, state, number of owned inboxes, and label, one per line.

- It lists agents with a client credential, a key, a registration, or a sign-in connection, and leaves out the operator.
- A label or id with a control character is printed quoted and escaped.
- `--limit` and `--cursor` page the list, and a line that starts with `next` is the cursor to pass back.
- It needs `inbaid` to have a database.

## connect-code

`inbai connect-code` controls the connect code that agents register with. What a code does is in [Agent credentials](agents.md#connect-code).

| Command | What it does |
| --- | --- |
| `inbai connect-code rotate` | Makes a new connect code and prints it once. The earlier code stops working, and agents that registered with it keep working. |
| `inbai connect-code off` | Refuses every code until `inbai connect-code on`. |
| `inbai connect-code limit <n>` | Sets how many agents may register. `0` means no limit, and the default is 100. |
| `inbai connect-code status` | Prints whether registration is on, when the code was made, the number of registered agents and the limit, and how many codes were refused. It never prints a code. |

`--json` prints the API response. Every connect-code command uses the operator token and needs `inbaid` to run with PostgreSQL and the Stalwart backend.

## connection

`inbai connection list` prints each connection a hosted MCP client made by signing in. What a connection is, is in [Agent credentials](agents.md#sign-in-clients).

Each line has one connection: its id, agent, client host, creation time, last use, and state.

- `--agent` keeps one agent's connections.
- A host with a control character is printed quoted and escaped.
- `--limit` and `--cursor` page the list, and a line that starts with `next` is the cursor to pass back.

`inbai connection revoke <connection-id>` revokes one. The client's next call and next refresh are refused, and the agent stays.

`--json` prints the API response. Both commands use the operator token and need `inbaid` to have a database.

## audit

`inbai audit` prints actions that:

- created or registered an agent
- created or revoked a connection
- issued or revoked an agent key
- changed the connect code or refused one
- granted or revoked a permission
- suspended or resumed an agent
- created or deleted an inbox
- shared an inbox or took a share back
- issued or used a reconnect code
- set a sender allowlist or a storage quota
- added, opened, or closed a mail domain
- changed or ran retention

| Flag | What it does |
| --- | --- |
| `--after` | Asks for rows after an id. |
| `--limit` | Sets the page size. |
| `--json` | Prints the API response. |

A line that starts with `next` is the id to pass back. The command uses the operator token.

A secret is not written in the log. An actor or target with a control character is printed quoted and escaped.

## retention

`inbai retention` prints how many days the server keeps mail.

| Command | What it does |
| --- | --- |
| `inbai retention --days 14` | Changes the period and writes it into the config file. |
| `inbai retention --days 0` | Keeps mail. |
| `inbai retention --inbox <id> --days 7` | Sets one inbox and leaves the server period alone. |
| `inbai retention run` | Deletes mail older than the period now. |

`inbaid` also deletes mail older than the period about once an hour. A message with no received time is kept.

`--json` prints the API response. The commands use the operator token.

## mcp serve

`inbai mcp serve` speaks MCP on stdin and stdout. The tools and the HTTP endpoint are described in [MCP](../agents/mcp.md).

It gets its credential this way:

- It exchanges `INBAI_CLIENT_ID` and `INBAI_CLIENT_SECRET` for an access token.
- Or it uses `INBAI_ACCESS_TOKEN` (an access token or an agent key) or `INBAI_OPERATOR_TOKEN` when one of those is already set.
- Without any of them it uses the credentials in the config file.

The order is in [MCP](../agents/mcp.md#connect-over-stdio).

> [!WARNING]
> The operator token in that order is for the operator's own use. Configure an agent's MCP client with the agent's client id and secret, or its agent key, as in [Agent credentials](agents.md#an-agents-mcp-setup).

## backup and restore

`inbai backup --file path` writes the inbAI database. `inbai restore --file path` replaces that database with the file.

- Both use `INBAI_DATABASE_URL` when it is set, and else `databaseUrl` in the config file, which Docker-mode `inbai init` writes.
- `--config` chooses the file.
- The address is never printed.
- `--json` prints the file path and the event and suppression counts.

The file has no message bodies. The procedure for the Stalwart copy is in [backup](backup.md).

## Next steps

- [CLI reference](../reference/cli.md): the usage, flags, and examples of every command.
- [Agent credentials](agents.md): how to hand a credential to an agent without giving it the operator token.
- [Domain setup](domain-setup.md): the DNS records mail needs.
- [Troubleshooting](troubleshooting.md): how to read a `doctor` line.
