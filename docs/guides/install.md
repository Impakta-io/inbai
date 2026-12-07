Status: current — Compose starts PostgreSQL, Stalwart, and `inbaid`. `inbai init` bootstraps Stalwart from the host. Host requirements, upgrades, and teardown steps are below.

# Install

The supported server is one Linux host with Docker Engine, a public IPv4 address, and reverse DNS. macOS, Linux, and Windows run the CLI only.

The stack file is [deploy/compose](../../deploy/compose/README.md). It starts PostgreSQL, Stalwart, and `inbaid`. `inbaid` waits until `inbai init` has written `config.json`, then listens on `127.0.0.1:8787`.

## Install script

On a fresh Linux VPS (`amd64` or `arm64`), one command installs `inbai` and `inbaid` from [GitHub Releases](https://github.com/Impakta-io/inbai/releases). The script also installs the binaries on macOS, and nothing else there.

```sh
curl --fail --location --proto '=https' --tlsv1.2 -o install.sh https://raw.githubusercontent.com/Impakta-io/inbai/main/packaging/install.sh
less install.sh
sh install.sh
```

Read the script before you run it. It installs the newest release into `/usr/local/bin`. Flags:

| Flag | Environment variable | Effect |
| --- | --- | --- |
| `--version X.Y.Z` | `INBAI_VERSION` | Install that release instead of the newest. |
| `--prefix DIR` | `INBAI_PREFIX` | Install into `DIR` instead of `/usr/local/bin`. |
| `--docker` | | On Linux, install Docker Engine with Docker's official convenience script when Docker is missing. |
| `--dry-run` | | Print every action without downloading, writing, or running anything privileged. |

The script:

- Stops on an unsupported operating system or architecture.
- Downloads the archive `inbai_<version>_<os>_<arch>.tar.gz` and `checksums.txt` over HTTPS (TLS 1.2 or newer).
- Compares the archive's SHA-256 with its line in `checksums.txt` before extracting. A mismatch, or a missing line, stops the install and installs nothing.
- Uses `sudo` only when the install directory is not writable.
- Checks for Docker Engine and the Compose plugin. When they are missing, it prints the next step and still installs the binaries. It installs Docker only with `--docker`, and then it downloads Docker's script to a temporary file and runs that file.

It ends by printing `inbai init --public --domain <your-domain>`. The checksum file comes from the same release as the archive, so it detects a damaged or incomplete download, not a compromised release.

### Run inbaid as a service

`packaging/systemd/inbaid.service` runs `inbaid serve` after Docker and the network, restarts it on failure, and hardens the process. Run `inbai init` first, as the Linux user that will own the config, because the unit reads that user's `config.json`:

```sh
inbai init --public --domain example.com
sudo curl --fail --location --proto '=https' --tlsv1.2 -o /etc/systemd/system/inbaid.service https://raw.githubusercontent.com/Impakta-io/inbai/main/packaging/systemd/inbaid.service
sudo systemctl edit inbaid
```

In the editor, set the user and the absolute config path. The unit's defaults are `User=inbai` and `/home/inbai/.config/inbai/config.json`. For a user named `ops`, the override is:

```ini
[Service]
User=ops
Environment=INBAI_CONFIG=/home/ops/.config/inbai/config.json
```

The user who runs `inbai init` needs Docker access for init. `inbaid` itself does not call Docker. It only reads `config.json` and reaches Stalwart and PostgreSQL on loopback. The unit is ordered after Docker, which does not wait for the containers to be ready. Then enable and start the unit:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now inbaid
systemctl status inbaid
```

The unit sets `ProtectHome=read-only`, so `inbaid` can read the config under `/home` and cannot write there. If you change `--prefix`, change the path in `ExecStart` as well.

## CLI binary

Install `inbai` and `inbaid` with Homebrew on macOS or Linux:

```sh
brew install impakta-io/tap/inbai
```

Prebuilt archives for macOS, Linux, and Windows are also published on [GitHub Releases](https://github.com/Impakta-io/inbai/releases). To build from source with Go 1.27.4 or newer, run `make build` (`bin/inbai` and `bin/inbaid`). See [releasing](../contributing/releasing.md) for release packaging details.

## First boot

For a standalone install (including Homebrew installs without cloning the repository), run:

```sh
inbai init --domain example.com
inbaid serve
```

`inbai init` writes the PostgreSQL and Stalwart Compose files into `<config-dir>/stack`, starts Stalwart in recovery mode, bootstraps the domain and service account, generates an operator token, writes `config.json`, and switches Stalwart out of recovery mode. Without `--public`, every port binds to loopback.

Pass `--public` on a public mail host. Stalwart then publishes port `25` on all interfaces for inbound mail, and its HTTPS listener stays on `127.0.0.1:8443`, as in local mode. The stack adds a [Caddy](https://caddyserver.com/) container on ports `80` and `443` that obtains a publicly trusted certificate for the API host name and proxies it to `inbaid serve` on `127.0.0.1:8787`. The API host name is `api.<domain>` unless `--api-host` names another. Init writes `publicUrl` as `https://<api-host>` into `config.json`, so `inbaid serve` advertises that URL as its OAuth issuer, and prints the `A` record to publish for the API host name and the MCP connector URL, `https://<api-host>/mcp`. Caddy gets its certificate once that record points at the server and ports 80 and 443 are open, and keeps it in the `caddy` volume.

Caddy runs with host networking, so it reaches `inbaid` on the host's loopback address and port 8787 stays private. Host networking works on a Linux host only, which is why public mode needs one. The proxy passes `/mcp`, `/v1/*`, `/oauth/*`, `/.well-known/*`, and `/healthz`, and answers `404` for every other path, including `/metrics`, `/readyz`, and `/v1/hooks/ingest`. Those are for callers on the host: `/metrics` has no authentication, `/readyz` queries the database on each call, and Stalwart posts the ingest hook locally. `/healthz` stays public so an outside monitor can check the whole path; it returns a fixed answer. Caddy's admin API is off, so restart the `caddy` container after you edit `<config-dir>/stack/Caddyfile`. A rerun of init replaces that file.

Agents send through the inbAI API, so the stack publishes no SMTP submission port. Stalwart also listens on port 465 inside its container, but that port is not published.

If you prefer to manage Stalwart yourself or run `inbaid` inside Docker Compose as well, follow [deploy/compose](../../deploy/compose/README.md) and pass `--url` with `INBAI_RECOVERY_PASSWORD`.

`inbai init` writes a config file. The default path is `config.json` in the `inbai` directory of the user config directory. These docs call that directory `<config-dir>`:

| OS | `<config-dir>` |
| --- | --- |
| Linux | `$XDG_CONFIG_HOME/inbai`, or `~/.config/inbai` when that variable is unset |
| macOS | `~/Library/Application Support/inbai` |
| Windows | `%AppData%\inbai` |

`inbai` and `inbaid serve` read the same path. The file mode is `0600`. A config directory that init creates gets mode `0700`. The file contains the service API key, operator token, and, in Docker mode, the operator password and database URL, so do not commit it. `--config` chooses another path.

When using an external Stalwart instance, `INBAI_RECOVERY_PASSWORD` is the recovery administrator password. Init uses it once, stores an API key, and sets the same value as the password for `operator@<domain>`. `inbai domain relay` asks for that password again as `INBAI_OPERATOR_PASSWORD`.

In the repository Compose file, the `inbaid` container reaches Stalwart at `https://stalwart` and does not verify Stalwart's generated certificate. The config file keeps the host URL (`https://127.0.0.1:8443` by default) for `inbai domain add`, `inbai doctor`, and host-run `inbaid serve`.

## Host requirements

- One Linux host with Docker Engine and the Compose plugin (`docker compose`).
- A public IPv4 address with reverse DNS (`PTR`) matching your mail hostname, and an `A` record for the API host name with the same address.
- Inbound TCP port `25` (Stalwart, SMTP) and ports `80` and `443` (Caddy, HTTP and HTTPS) reachable from the internet. Caddy uses port 80 to obtain its certificate and to redirect to HTTPS. Stalwart's HTTPS listener stays on `127.0.0.1`. Outbound TCP port `25` is required for direct delivery, or outbound TCP port `587`/`465` when using an SMTP relay (`inbai domain relay`).
- Keep port `8080` (Stalwart recovery management) and port `8787` (`inbaid`) bound to `127.0.0.1`. `inbai init --public` puts Caddy in front of `inbaid`. With the repository Compose file, which runs `inbaid` in a container and still publishes Stalwart's port 443, place your own TLS reverse proxy in front of `inbaid` if remote clients call it. Set `INBAI_PUBLIC_URL` (or `publicUrl` in `config.json`; the variable wins) to the proxy's HTTPS URL, such as `https://inbai.example.com`. `inbaid` puts that URL in `/.well-known/oauth-authorization-server`, `/.well-known/oauth-protected-resource`, and the `WWW-Authenticate` header, and remote MCP clients require it to match the URL they reached. It must be `https`, or `http` on a loopback host, with no path, query, fragment, or credentials, or `inbaid serve` exits with code 2. Unset, it is `http://` and the listen address. A CLI on another machine then runs `inbai login --url` with the proxy's URL, as described in [CLI](cli.md#login).

After DNS records are published, run `inbai doctor` to verify MX, TXT, PTR, port 25, TLS on port 443, and blocklists. With `publicUrl` in the config, the TLS check is on the API host name, which must also resolve to an IPv4 address, instead of on the mail host.

## Upgrade a public install

A public install from an earlier `inbai` published Stalwart's HTTPS on port 443 of every interface and stored `https://127.0.0.1` as `stalwartUrl`. Run init again with `--public` and the same domain:

```sh
inbai init --public --domain example.com
```

The rerun rewrites `<config-dir>/stack`, moves Stalwart's HTTPS to `127.0.0.1:8443`, starts Caddy on ports 80 and 443, and writes `stalwartUrl` as `https://127.0.0.1:8443` and `publicUrl` as `https://api.<domain>`. It keeps the domain, accounts, PostgreSQL password, API key, operator token, retention, and the `postgres` and `stalwart` volumes. Then publish the printed `A` record, open port 80, restart `inbaid serve` so it reads the new URLs, and run `inbai doctor`. Without `--public`, the rerun moves every port to loopback instead. Anything Stalwart served on port 443, such as an MTA-STS policy, is no longer reachable from outside; see [domain setup](domain-setup.md#ports).

## Upgrade Stalwart

`deploy/compose/compose.yaml` pins the Stalwart image tag (`stalwartlabs/stalwart:v1`). Before upgrading:

1. Stop `inbaid` and back up both the inbAI database (`inbai backup`) and Stalwart's `stalwart` PostgreSQL database and `stalwart` volume. See [backup](backup.md).
2. Update the image tag in `deploy/compose/compose.yaml` (or pull a newer patch release on the same tag with `docker compose pull stalwart`).
3. Recreate Stalwart and start the stack:

```sh
docker compose up -d
```

4. Check `GET /healthz`, `GET /readyz`, and `inbai doctor`.

## Stop and remove the stack

To stop the containers while keeping the `postgres` and `stalwart` volumes:

```sh
docker compose down
```

To remove the containers and delete all stored mail, accounts, and inbAI state in those volumes:

```sh
docker compose down -v
```

Remove `<config-dir>/config.json` as well if you are decommissioning the host. With the repository Compose file, that is the file in `$INBAI_CONFIG_DIR`.

The stack that `inbai init` starts in Docker mode takes the same commands with `-f <config-dir>/stack/compose.yaml`. After `down -v` there, `inbai init` can be run again with the same domain. It sees that the new Stalwart refuses the saved API key and saves a new one. With an external Stalwart, such as this Compose file, init does not check the key. Remove `config.json` before running init again after `down -v`.
