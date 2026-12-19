Status: current

# Run inbAI on a public host

This guide sets up inbAI on a Linux server with a real domain, so that agents can send mail to the internet and receive mail from it. The server is ready when `inbai doctor` passes in step 7. The last step connects an agent.

For a trial on your own computer, with no domain, use the [Quickstart](quickstart.md) instead.

## What this setup needs

Check each item before you start. Items 1 to 3 depend on the provider, so check them before you rent the server.

1. **A Linux server with a public IPv4 address** that is yours alone. A virtual private server (VPS) is enough.
2. **Inbound and outbound TCP port 25 open.** Many providers block outbound port 25 on new accounts. Ask your provider, or test it from the server (this command is a generic network test, not part of inbAI):

   ```sh
   nc -4 -vz -w 5 gmail-smtp-in.l.google.com 25
   ```

   Expected: a line that says the connection succeeded. `-4` makes the test use IPv4, as the mail server does. If it times out, outbound port 25 is blocked. You can still receive mail, but you must send through a relay. See [If outbound port 25 is blocked](#if-outbound-port-25-is-blocked).
3. **Reverse DNS you can set.** The provider must let you set the PTR record of the server's IP address, to your mail host name (step 1).
4. **Ports 25, 80, and 443 free.** Run `sudo ss -ltn 'sport = :25 or sport = :80 or sport = :443'` on the server. Expected: no output. If a web server or mail server already uses one of these ports, stop it or use another machine.
5. **Docker Engine with the Compose plugin**, and a user who can run `docker`. [Step 3](#3-install-docker-and-inbai) shows how to check and install it.
6. **A domain you control**, and access to its DNS records.

This setup does not work on a home connection. Home providers usually block port 25, give you a changing IP address, and do not let you set reverse DNS. A provider that blocks outbound port 25 cannot send directly; use the relay fallback below.

The host runs Linux only. `inbai init --public` starts Caddy, a web server that obtains the HTTPS certificate, with host networking, and Docker offers that on Linux only.

## 1. Choose your names

You need three names. The table uses `agents.example.com` as the domain. Replace it with yours.

| Name | Example | Used for |
| --- | --- | --- |
| Domain | `agents.example.com` | Addresses such as `support@agents.example.com`. |
| Mail host | `mail.agents.example.com` | The host that other mail servers connect to. `init` uses `mail.<domain>` unless you pass `--hostname`. A rerun keeps the stored one. |
| API host | `api.agents.example.com` | The HTTPS address of the inbAI API and the MCP server. `init` uses `api.<domain>` unless you pass `--api-host`. |

**If `example.com` already receives mail** at another provider, such as Google Workspace or Microsoft 365, do not use `example.com` as the domain. Changing its MX records would move all of its mail to inbAI. Use a subdomain as in the table. The reasons and the records are in [A domain that already has mail](domain-setup.md#a-domain-that-already-has-mail). Read that section now, then come back.

`init` refuses to change the domain later. Decide now.

## 2. Point DNS at the server and set reverse DNS

In your DNS provider, create two `A` records. Use the server's public IPv4 address as the value:

```text
mail.agents.example.com.   A   <server IPv4 address>
api.agents.example.com.    A   <server IPv4 address>
```

Many DNS providers add the zone name for you. If your zone is `example.com`, enter `mail.agents` and `api.agents`.

Then, in the server provider's control panel, set the reverse DNS (PTR) of that IPv4 address to `mail.agents.example.com`.

Check the records from your own computer once they have had time to spread:

```sh
dig +short A mail.agents.example.com
dig +short A api.agents.example.com
dig +short -x <server IPv4 address>
```

Expected: the first two print the server's address. The third prints `mail.agents.example.com.`. `inbai doctor` checks all three in step 7, so you can also leave this check for then. Caddy asks for the API host's certificate when it starts, so the API `A` record should resolve before step 4.

The other records (MX, SPF, DKIM, DMARC) come from inbAI in step 5.

## 3. Install Docker and inbAI

On the server, check Docker:

```sh
docker compose version
```

Expected: a line that starts with `Docker Compose version`. If Docker is missing, the install script can add it.

Install the programs:

```sh
curl --fail --location --proto '=https' --tlsv1.2 -o install.sh https://raw.githubusercontent.com/keystonelabs-hub/inbai/main/packaging/install.sh
less install.sh
sh install.sh --docker
inbai version
```

Leave out `--docker` if Docker is already installed. The flags, the other ways to install, and what the script checks are in [Install](install.md). If `sh install.sh --docker` installs Docker, your user may need to log in again before it can run `docker`.

## 4. Set up the server

Run this as the Linux user that will own the configuration. Make sure `INBAI_RECOVERY_PASSWORD` is not set in your shell: when it is set, `init` skips Docker and tries to reach a Stalwart you run yourself. With `--public` it stops with an error that names the variable.

```sh
inbai init --public --domain agents.example.com
```

Add `--api-host <name>` for another API host name, or `--hostname <name>` for another mail host name. Whatever mail host name you use must have the `A` record and the reverse DNS from step 2.

`init` writes a Docker Compose stack, pulls images, starts PostgreSQL, Stalwart (the mail server), and Caddy, creates the domain and its accounts, and writes `config.json`. The first run takes several minutes. Docker's progress goes to standard error.

Before it writes or starts anything, `init --public` checks the host and prints one line per check to standard error:

- **Ports 25, 80, and 443 are free.**
  - `init` connects to each port on `127.0.0.1` and on each address of the host's network interfaces (IPv4, and IPv6 other than link-local), so a server bound to one address is found too.
  - If something answers, `init` names the port and the address. It prints `sudo ss -ltnp 'sport = :25'` (with that port) so you can see what holds it, and stops without writing anything.
  - With `--smtp-port`, it checks that port instead of 25.
  - A rerun on a host that already runs a public install skips this check, because the stack's own containers hold the ports.
- **Outbound port 25 is open.**
  - `init` opens a connection to a public mail server on port 25 over IPv4 and closes it at once. It uses IPv4 because the mail server's container sends over IPv4, so an open IPv6 route does not count.
  - If that fails, `init` warns and goes on. Mail to other servers is not delivered until your provider opens the port or you set a relay; see [If outbound port 25 is blocked](#if-outbound-port-25-is-blocked).
- **Reverse DNS.**
  - `init` looks up the mail host name and the PTR record of its address. A name that does not resolve yet, or a PTR that is missing or is not the mail host name, gives a warning.
  - Receivers such as Gmail reject or junk mail from a host without matching reverse DNS. Fix it at your VPS provider; `inbai doctor` checks it again in step 7.

The checks together take at most 15 seconds. Pass `--skip-preflight` to skip them. `--json` adds a `preflight` array to the final output, with `name`, `status` (`ok`, `warning`, or `skipped`), and `detail` for each check.

Expected: output that ends like this. It comes after the service step, so a `sudo` password prompt may come first. The addresses, keys, and the number of records differ on your server:

```text

inbAI is installed for agents.example.com.

Save now
  Connect code, shown once: XXXX-XXXX-XXXX-XXXX
  An agent registers with it at POST https://api.agents.example.com/v1/register. inbai connect-code rotate makes a new one.

Connect agents
  MCP URL:      https://api.agents.example.com/mcp
  Register URL: https://api.agents.example.com/v1/register

Do next
  1. Publish the required DNS records below at your DNS provider.
  2. Open inbound TCP ports 25, 80 and 443.
  3. Run: inbai doctor --wait 30m

Required DNS records
  status         record
  not checked    api.agents.example.com. IN A 203.0.113.10
  not published  agents.example.com. IN MX 10 mail.agents.example.com.
  not published  agents.example.com. IN TXT "v=spf1 mx -all"
  not published  mail.agents.example.com. IN TXT "v=spf1 a -all"
  not published  v1-ed25519-20261216._domainkey.agents.example.com. IN TXT "v=DKIM1; k=ed25519; h=sha256; p=..."
  not published  v1-rsa-20261216._domainkey.agents.example.com. IN TXT (
                     "v=DKIM1; k=rsa; h=sha256; p=..."
                     "..."
                 )
  not published  _dmarc.agents.example.com. IN TXT "v=DMARC1; p=reject; ..."
Optional: _smtp._tls.agents.example.com. TXT (TLS reports only).
Not needed on this host: 12 records for mail clients and MTA-STS. inbai domain add --domain agents.example.com prints the full zone.

Server
  inbaid: systemd service inbaid, healthy, starts at boot
  Config: /home/ops/.config/inbai/config.json (operator token and password)
  Stack:  /home/ops/.config/inbai/stack
          Stop with: docker compose -f "/home/ops/.config/inbai/stack/compose.yaml" down
  Local API (this host only): http://127.0.0.1:8787
  Operator login: operator@agents.example.com
  Retention: 30 days
```

Write the connect code down now. `init` shows it once and stores only its hash. An agent uses it to register itself in [step 9](#9-connect-an-agent).

- If you lose it, `inbai connect-code rotate` makes a new one once `inbaid` runs.
- A rerun of `init` keeps the code and does not show it again. It says `Connect code: already set` under `Connect agents` instead.
- `init` makes the code after the service step, so a Ctrl-C during that step leaves no code behind. Run `init` again to get one.

Anyone with the code can register an agent. Once your agents are connected, run `inbai connect-code off`. See [What public mode puts on the internet](#what-public-mode-puts-on-the-internet).

`Do next` can have more steps:

- If the reverse DNS check warned, a step says to point the mail host at this server and to set its reverse DNS (PTR) at your VPS provider.
- If the service was not installed, `Server` says why, and a step says to run `inbai service install`, or `inbaid serve`.
- If `init` could not reach the inbAI database, there is no `Save now`, and a step says to run `inbai connect-code rotate` after `inbaid` starts.

The `A` record for the API host shows this server's address when `init` is sure of it. That means two things hold: the mail host name resolves to exactly one public IPv4 address, and this server has that address on a network interface.

Otherwise it shows `<this server's public IPv4 address>`, as it does before DNS is published, on a server behind NAT, and with `--skip-preflight`. Its status is `not checked`: `init` does not look it up.

If `init` could not read the mail records yet, `Required DNS records` has only that `A` record and a line that says to run `inbai domain add`.

If it fails:

- **A port is already in use:** the port check above found something on port 25, 80, or 443. Stop it, then run `init` again. It is safe to run again with the same domain. See [Troubleshooting](troubleshooting.md#init-says-port-25-80-or-443-is-in-use).
- **A timeout with Stalwart and PostgreSQL logs:** see [Init times out](troubleshooting.md#init-times-out).
- **`config already records domain ...`:** this user already ran `init` for another domain, for example the quickstart's `inbai.test`. Use a different user, or a different `--config` path, or remove the old config as described in [Install](install.md#config-directory).

Open inbound TCP ports 25, 80, and 443 in the provider's firewall and in the host's firewall, if it has one. From another machine, check port 25:

```sh
nc -vz -w 5 mail.agents.example.com 25
```

Expected: a line that says the connection succeeded.

### Ports

Public mode changes which ports the stack publishes. This is the one list of ports; other pages link here.

| Port | Local trial | With `--public` | What it is |
| --- | --- | --- | --- |
| SMTP | `127.0.0.1:2525` | `25` on all interfaces | Stalwart receives inbound mail. |
| HTTP | none | `80` on all interfaces | Caddy, for its certificate and for redirects to HTTPS. |
| HTTPS | `127.0.0.1:8443` | `443` on all interfaces | Caddy serves the API host. Stalwart's own HTTPS stays on `127.0.0.1:8443` in both modes. |
| Recovery | `127.0.0.1:8080` | `127.0.0.1:8080` | Stalwart's management API in recovery mode. Only `inbai init` uses it. |
| PostgreSQL | `127.0.0.1:5433` | `127.0.0.1:5433` | The inbAI database and Stalwart's database. |
| `inbaid` | `127.0.0.1:8787` | `127.0.0.1:8787` | The REST API and MCP. `inbaid serve` runs on the host. In public mode Caddy proxies to it. Another loopback port: see below. |

`--pg-port`, `--https-port`, `--smtp-port`, and `--recovery-port` change the ports in the table. With `--public`, none of them may be 80 or 443.

Agents send through the inbAI API, so the stack publishes no SMTP submission port. Stalwart also listens on port 465 inside its container, and that port is not published. `init --public` checks the SMTP port, 80, and 443 before it starts the stack, as described in step 4.

The `inbaid` row follows the API URL that `init` stores.

With `--public`, when that URL is `http`, on a loopback host (`127.0.0.1`, `localhost`, or `[::1]`), with a port, Caddy proxies to that host and port. `inbai service install` starts `inbaid serve --addr` with the same address. For example, `inbai init --public --domain agents.example.com --api-url http://127.0.0.1:9000` makes Caddy proxy to `127.0.0.1:9000` and the service listen there.

Any other API URL (a remote host, `https`, or no port) leaves Caddy on `127.0.0.1:8787`, and `init` prints one line saying so: `inbaid` must listen on `127.0.0.1:8787`. If you start `inbaid` yourself, pass the same address as `--addr`.

If you change `apiUrl` later, run `inbai init --public` again with `--api-url` and then `inbai service install`, so Caddy and the service both follow.

When a rerun of `inbai init --public` changes the Caddyfile (another API URL or `--api-host`), `init` restarts the Caddy container at the end, because Docker Compose does not restart it for a changed file. If that restart fails, `init` warns and prints the command to run by hand: `docker compose -f compose.yaml restart caddy` in the stack directory.

Caddy proxies `/mcp`, `/v1/*`, `/oauth/*`, `/.well-known/*`, and `/healthz`, and answers `404` for every other path. That keeps `/metrics`, `/readyz`, and `/v1/hooks/ingest` reachable from the host only. `/healthz` is public and returns a fixed answer. Caddy's admin API is off, so restart the `caddy` container after you edit `<config-dir>/stack/Caddyfile`. A rerun of `init` replaces that file.

Caddy writes an access log line for each request to the container log. Read it with `docker compose -f "<config-dir>/stack/compose.yaml" logs caddy`. Docker keeps at most five files of 10 MB each.

Caddy writes the `Authorization` and `Cookie` headers as `REDACTED`. Each line holds the caller's IP address, so the log holds personal data. `inbaid` writes the same address in the `client` field of its [request log](troubleshooting.md#request-logs).

### What public mode puts on the internet

With `--public`, anyone on the internet can call the inbAI API on your API host. Know what guards it.

- **Every `/v1/*` route answers from the internet,** the operator routes included. Caddy passes `/mcp`, `/v1/*`, `/oauth/*`, `/.well-known/*`, and `/healthz` to `inbaid`. Only `/v1/hooks/ingest` stays on the host.
- **The operator token is the only guard on the operator routes.** A caller with it acts as you: it creates agents, grants inboxes, and reads, sends, and deletes mail in every inbox. The token is fixed and does not expire. Anyone who can read `config.json` holds it.
- **Registration is on after `init`.** The connect code is the only guard on it. Anyone with the code can register an agent, up to 100 agents unless you set another limit. Each such agent can create its own inboxes and send mail from them.

What to do:

1. Keep `config.json` private. Do not copy it to a machine or a user an agent can use.
2. Run `inbai connect-code off` when your agents are connected. `inbai connect-code on` turns registration back on.
3. Run `inbai connect-code rotate` if the code got out. The old code stops working at once.

`inbai doctor` prints a `Registration` line that says whether registration is on. The details are in [Agent credentials](agents.md#connect-code).

## 5. Publish the mail DNS records

Publish the records under `Required DNS records` that `inbai init` printed at the end of step 4. Mail does not work without them: the MX record, the two SPF records, the DKIM records, and DMARC. The `Optional` line names records that help but are not needed, such as the TLS report address. The records that are not needed on this host are for mail clients and MTA-STS. inbAI agents do not use them.

To see the whole zone, or the current status of each record, run:

```sh
inbai domain add
```

Expected: the zone file, then one status line per MX and TXT record. Until you publish a record, its status is `not published`; after DNS has spread, it is `published`. The meaning of each record, which ones are required, and the other statuses are in [Domain setup](domain-setup.md#the-records).

The `A` record for the API host is the first required record that `init` printed in step 4. Step 2 already created it.

## 6. Start inbaid

`inbaid` is the API server. On a Linux host with systemd, `init` in step 4 installed it as the systemd service `inbaid`, started it, and enabled it at boot. Check it:

```sh
systemctl status inbaid
```

Expected: `Active: active (running)`.

If `init` said under `Server` that inbaid is not installed as a service, it also said why. Fix that, then run `inbai service install`. See [Run inbaid as a service](install.md#run-inbaid-as-a-service). To try `inbaid` in a terminal first, or on a host without systemd, run `inbaid serve` and expect `listening on 127.0.0.1:8787`.

From another machine, check the public path:

```sh
curl https://api.agents.example.com/healthz
```

Expected: `{"status":"ok"}`. If `curl` reports a certificate error, Caddy has not obtained its certificate yet. Check that the API `A` record resolves to this server and that ports 80 and 443 are open. Then read why with:

```sh
docker compose -f "<config-dir>/stack/compose.yaml" logs caddy
```

`<config-dir>` is [listed in Install](install.md#config-directory).

## 7. Run the check

```sh
inbai doctor --wait 30m
```

Expected, when everything is right. The IP addresses and the number of `DNS` lines depend on your server and zone:

```text
DNS agents.example.com MX: ok
DNS agents.example.com TXT: ok
(more DNS lines, one for each MX and TXT record)
PTR <server IPv4 address>: ok
Blocklist <server IPv4 address> zen.spamhaus.org: ok
Blocklist <server IPv4 address> bl.spamcop.net: ok
Port 25 mail.agents.example.com: ok
API address api.agents.example.com: ok
TLS api.agents.example.com:443: ok
Registration: on. Anyone with the connect code can register an agent (0 of 100 registered). Turn it off with: inbai connect-code off
```

The `Registration` line says whether agents can register with the connect code. It is not a check: it is neither `ok` nor `fix:`, and it changes neither the exit code nor what `--wait` waits for. When `doctor` cannot ask `inbaid`, it says `Registration: not checked` and why.

The command exits 0 only when every check line is `ok`. A check line that is not `ok` ends in `fix:` and says what to change. [Troubleshooting](troubleshooting.md#inbai-doctor) explains each kind of line.

DNS and reverse DNS changes can take a while to spread, so `--wait 30m` keeps checking:

- It prints every line once, then checks again every 20 seconds and prints only the lines that changed, for example a `fix:` line that turns `ok`.
- When every check line is `ok` it prints one summary line and exits 0.
- If 30 minutes pass first, it prints the lines that are still open and exits 1.
- Press Ctrl-C to stop earlier.

`doctor` runs on the machine where you start it, so run it on the server. Its port 25 check does not prove that the internet can reach the port. Use the `nc` test from step 4 for that.

## 8. Send and receive a first message

Create an inbox and read mail sent to it:

```sh
inbai inbox create support
```

Expected: `Created support@agents.example.com`. Send a message to that address from an account at another provider. Then run:

```sh
inbai message list support@agents.example.com
```

Expected: a line with the message's subject and a preview. Send one the other way too:

```sh
inbai message send --from support@agents.example.com --to you@example.net --subject hello --body hello
```

Expected: `Sent hello to you@example.net`. Whether the receiving provider accepts it depends on the DNS records and the server's reputation. If it lands in spam, or does not arrive, see [Deliverability](domain-setup.md#deliverability).

## 9. Connect an agent

An agent registers itself with the connect code from step 4. You do not create it first. There are two ways, and both use the same code.

### An app that takes a URL

**Experimental.** This can change or go away between beta versions without an Upgrade line. See [What beta promises](../contributing/releasing.md#what-beta-promises).

Claude, ChatGPT, and other apps that add a connector by its URL sign in through a page on your server.

1. In the app, add a custom connector, or MCP server, with the URL `https://api.agents.example.com/mcp`. Leave the client id and secret fields empty.
2. The app opens the sign-in page of your server in a browser. Check that the page names the app you expect, such as `claude.ai`.
3. Enter the connect code and continue. The app is connected.

This has not been tested against the real Claude or ChatGPT apps yet. [Connect Claude or ChatGPT by URL](agents.md#connect-claude-or-chatgpt-by-url) has the details, and says how to accept only certain apps.

### An agent that sends a key

An agent that can send an `Authorization` header registers with one request. Give it, or the person who sets it up, two things: the connect code and the server's address, `https://api.agents.example.com`.

The agent sends the code once. To try it yourself from any machine:

```sh
curl -X POST https://api.agents.example.com/v1/register \
  -H 'Content-Type: application/json' \
  -d '{"code":"XXXX-XXXX-XXXX-XXXX","label":"my first agent"}'
```

Expected: status `201` and a JSON answer with three fields. `agent` is the id the server gave this agent, such as `agent-7k2m9x4q1d8f`. `key` is its agent key, shown once. `mcpUrl` is `https://api.agents.example.com/mcp`. The agent then sends the key as `Authorization: Bearer <key>` to the MCP URL or the REST API.

Each registration, and each sign-in from an app, is a separate agent. It can create and own its own inboxes, 10 unless you set another limit, and it cannot see the inboxes of any other agent, including `support` from step 8. A wrong code is `401`.

On the server, these commands show and control who connected:

- `inbai agent list` shows who registered.
- `inbai connect-code status` shows whether registration is on and how many agents registered.
- `inbai connection list` shows the apps that signed in, and `inbai connection revoke <connection-id>` disconnects one.
- `inbai connect-code off` stops new registrations.

The limits, the audit rows, and how to suspend an agent are in [Agent credentials](agents.md#connect-code). That page also covers the other way, where you create an agent and grant it an inbox yourself.

You are done. To use the CLI from another machine, see [login](cli.md#login). To serve a second domain from this server, see [More mail domains](#more-mail-domains).

## More mail domains

One server can serve more than one mail domain. The domain you gave `inbai init` stays the default: an inbox created without a domain goes there. Each domain you add is open to agents or operator-only, and you can change that while `inbaid` runs. The steps use `example.org` as the new domain.

1. Add the domain. `inbaid` must be running.

   ```sh
   inbai domain add --domain example.org
   ```

   Expected: `Created domain example.org in Stalwart.`, the zone file, one status line per MX and TXT record, and `example.org is operator-only: only the operator creates inboxes in it`.

2. Publish the records from the zone file at your DNS provider. Run the same command again to see each record's status, and `inbai doctor --domain example.org` for the full check. A rerun changes nothing on the server.

3. Open the domain to agents.

   ```sh
   inbai domain open example.org
   ```

   Expected: `example.org is open: agents may create inboxes in it`. The next request sees the change. You do not restart `inbaid`.

4. An agent can now create `hello@example.org`. It passes `example.org` as `domain` to the MCP tool `create_inbox`, or to `POST /v1/inboxes`. Without a domain it still gets an address in the default domain.

5. To stop agents from creating inboxes there, close the domain.

   ```sh
   inbai domain close example.org
   ```

   The inboxes in the domain keep sending and receiving, and their grants do not change.

`inbai domain list` prints every domain and its state.

> [!NOTE]
> Opening a domain opens it to every agent that may create inboxes. To give one agent an address in a domain, leave the domain operator-only, create the inbox yourself with `inbai inbox create --domain example.org hello`, and run `inbai agent grant <agent> <inbox-id> <permission>` for each permission.

An agent sees the open domains in `whoami` and `GET /v1/me`. It never sees an operator-only domain, and asking for one gets the same answer as asking for a domain the server does not have.

> [!IMPORTANT]
> If the domain already receives mail at another provider, add a subdomain such as `agents.example.com` instead. The domain's MX records point at the other provider, so mail for it never reaches this server. The reasons are in [A domain that already has mail](domain-setup.md#a-domain-that-already-has-mail).

Additional domains need the PostgreSQL database, which `inbai init` sets up. A domain cannot be removed: close it instead. The commands are in [CLI](cli.md#domain-list-open-and-close).

## If outbound port 25 is blocked

Outbound mail can go through an authenticated SMTP relay that your provider allows, on port 587 or 465. See [Outbound mail](domain-setup.md#outbound-mail) for `inbai domain relay`. The relay changes only outbound mail for other domains. Inbound mail still arrives on port 25 of your server, so inbound port 25 must be open.

## After a reboot

The Compose file that `init` writes sets `restart: unless-stopped` on PostgreSQL, Stalwart, and Caddy. After a reboot or a Docker restart, Docker starts them again by itself, and `inbaid` starts through its systemd unit (see [Run inbaid as a service](install.md#run-inbaid-as-a-service)).

Two kinds of container stay stopped:

- A container you stopped yourself with `docker compose stop` or `docker compose down`.
- A Stalwart container that an interrupted `init` left in recovery mode; see [Init was interrupted](troubleshooting.md#init-was-interrupted).

If something is down after a reboot, check these in order:

```sh
sudo systemctl is-enabled docker
cd <config-dir>/stack
docker compose ps -a
sudo systemctl status inbaid
```

What to do with each result:

- Docker must start at boot, so `docker` must be enabled.
- If a container is stopped because someone stopped it, run `docker compose up -d`.
- If Stalwart is stopped and nobody stopped it, an interrupted `init` may have left it in recovery mode. Run `inbai init` again with the same domain and `--public` to finish the setup. A flag you leave out keeps its stored value.

The unit does not wait for the containers to be ready. If PostgreSQL does not answer within 10 seconds of `inbaid` starting, `inbaid` exits with an error, and systemd starts it again every 5 seconds until PostgreSQL answers, so you do not need to restart it. If it keeps failing, read why with `journalctl -u inbaid -e`.

An install made by an older `inbai` has no restart policy. Run `inbai init` again with the same domain and `--public` to add it. A flag you leave out keeps its stored value. A flag you give changes it, and `init` says so.

## Upgrade

Read the **Upgrade:** lines in the [changelog](../../CHANGELOG.md) for every version you skip.

1. Back up first. See [Back up an install made by `inbai init`](backup.md#back-up-an-install-made-by-inbai-init).
2. Upgrade the programs as in [Install](install.md#upgrade), and run `inbai init --public --domain agents.example.com` again with the same domain.

   You do not need to repeat `--hostname`, `--api-host`, or a port flag: a flag you leave out keeps its stored value. A flag you give changes it, and `init` prints one line that says what changes, such as `init: mail host name changes from mx.agents.example.com to mail.agents.example.com`.

If the new version does not work, see [Roll back an upgrade](backup.md#roll-back-an-upgrade).

A public install made by an earlier version of `inbai` published Stalwart's HTTPS on port 443 of every interface. Running `init` again with `--public` and the same domain fixes that. The new run:

- rewrites `<config-dir>/stack`
- moves Stalwart's HTTPS to `127.0.0.1:8443`
- starts Caddy on ports 80 and 443
- writes `stalwartUrl` and `publicUrl` into `config.json`

It keeps the domain, accounts, passwords, API key, operator token, retention, and the `postgres` and `stalwart` volumes. Then publish the `A` record it prints, open port 80, restart `inbaid`, and run `inbai doctor`.

Anything Stalwart served on port 443, such as an MTA-STS policy, is no longer reachable from outside; see [Ports and MTA-STS](domain-setup.md#ports-and-mta-sts).

### Upgrade Stalwart

The stack pins the image `stalwartlabs/stalwart:v1`. A new `inbai` may pin a newer tag, and `init` does not pull an image it already has. To get the newest image on the pinned tag:

1. Stop `inbaid`, and back up both the inbAI database (`inbai backup`) and Stalwart's `stalwart` database and volume. See [Backup](backup.md).
2. Pull the image and recreate the containers:

   ```sh
   cd <config-dir>/stack
   docker compose pull stalwart
   docker compose up -d
   ```

3. Start `inbaid`. Check `https://api.agents.example.com/healthz`, `curl http://127.0.0.1:8787/readyz` on the server, and `inbai doctor`.

Do not edit `<config-dir>/stack/compose.yaml` to change the tag. Every `inbai init` rewrites that file from the copy inside the `inbai` program.

## Switch back to a local trial

`inbai init` without `--public` refuses to run on a public host. It stops before it writes or starts anything:

```text
init: this host is a public install; add --public to keep it, or --local to switch it back to a local trial.
Nothing was written or changed.
```

So an upgrade or a repair that forgets `--public` cannot take the server offline. To switch the host back on purpose, run `init` with the same domain and `--local`:

```sh
inbai init --domain agents.example.com --local
```

It rewrites the stack without the `public` profile, so Stalwart's SMTP port goes back to `127.0.0.1:2525` and mail from outside no longer arrives. It stops and removes the Caddy container, so ports 80 and 443 are free and the API host is no longer served.

It removes `publicUrl` from `config.json` when it is the URL `--public` wrote, `https://` and the host in `<config-dir>/stack/Caddyfile`. A `publicUrl` you set by hand for your own reverse proxy stays.

The systemd service for `inbaid` stays installed. Restart it with `sudo systemctl restart inbaid` so it reads the new `config.json`, or remove it with `inbai service uninstall`.

`init` lists each of these when it is done. With `--json` it adds a `switchedToLocal` object with these fields:

- `smtpBind`
- `caddy` (`removed`, `none`, or `failed`)
- `publicUrl` (`value`, `cleared`, `detail`)
- `service` (`removed`, `detail`)

If Docker cannot remove the Caddy container, `init` prints a warning and carries on. Then run `docker compose -f "<config-dir>/stack/compose.yaml" --profile public rm --stop --force caddy` yourself.

The `caddy` volume, which holds the certificate, and `<config-dir>/stack/Caddyfile` stay, and a later `--public` run reuses them. `--local` on a host that is not public changes nothing, so a script can always pass it.

## Stop and remove the stack

Stop `inbaid` first. Then stop the containers and keep their data:

```sh
docker compose -f "<config-dir>/stack/compose.yaml" down
```

Add `-v` to delete the `postgres`, `stalwart`, and `caddy` volumes too. That deletes all mail, inboxes, accounts, and inbAI state, and the stored certificate. After `down -v`, `inbai init` can be run again with the same domain: it sees that the new Stalwart refuses the saved API key and saves a new one. Restart `inbaid` afterwards.

To decommission the host, also remove `<config-dir>/config.json`, and the service as described under [Uninstall](install.md#uninstall).

## Next steps

- [Connect code](agents.md#connect-code)
- [Deliverability](domain-setup.md#deliverability)
- [Backup](backup.md)
- [`inbai doctor`](troubleshooting.md#inbai-doctor)
