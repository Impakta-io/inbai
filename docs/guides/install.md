Status: current

# Install

This page covers getting the `inbai` and `inbaid` programs onto a machine, and running `inbaid` as a service. It does not set up a mail server. For that, use the [Quickstart](quickstart.md) (a trial on your computer) or [Run inbAI on a public host](public-host.md) (a real server).

`inbai` is the command-line client for the operator. `inbaid` is the server that agents call over REST and MCP. Both come in one archive.

## Where each one runs

| System | `inbai` and `inbaid` | A public mail server |
| --- | --- | --- |
| Linux (`amd64`, `arm64`) | Yes. | Yes. This is the supported server. |
| macOS (`arm64`, `amd64`) | Yes. | No. Use it for a trial and as a client. |
| Windows (`amd64`) | A release archive is published. | No. The install script and this guide do not cover Windows. |

Docker mode `inbai init` needs Docker with the Compose plugin on whichever machine runs it. `inbai init --public` needs a Linux host. The reasons are in [Run inbAI on a public host](public-host.md#ports).

## Ways to install

| Way | Systems | Use it when |
| --- | --- | --- |
| [Install script](#install-script) | Linux, macOS | You are setting up a Linux server. |
| [Homebrew](#homebrew) | macOS, Linux | You already use Homebrew. |
| [Release archive](#release-archive) | All | You want to download and check the files yourself. |
| [Build from source](#build-from-source) | Where Go runs | You are changing the code. |

### Install script

```sh
curl --fail --location --proto '=https' --tlsv1.2 -o install.sh https://raw.githubusercontent.com/keystonelabs-hub/inbai/main/packaging/install.sh
less install.sh
sh install.sh
```

Read the script before you run it. It installs the newest release of `inbai` and `inbaid` into `/usr/local/bin`. It uses `sudo` only when that directory is not writable. It installs only the two programs, and checks for Docker.

| Flag | Environment variable | Effect |
| --- | --- | --- |
| `--version X.Y.Z` | `INBAI_VERSION` | Install that release instead of the newest. |
| `--prefix DIR` | `INBAI_PREFIX` | Install into `DIR` instead of `/usr/local/bin`. |
| `--docker` | | On Linux, install Docker Engine with Docker's official convenience script when Docker is missing. |
| `--dry-run` | | Print every action without downloading, writing, or running anything privileged. |

To see the plan first, run `sh install.sh --dry-run`.

What the script does:

- Stops on an operating system other than Linux and macOS, and on an architecture other than `amd64` and `arm64`.
- Downloads the archive `inbai_<version>_<os>_<arch>.tar.gz` and `checksums.txt` over HTTPS (TLS 1.2 or newer).
- Compares the archive's SHA-256 with its line in `checksums.txt` before it extracts anything. A mismatch, or a missing line, stops the script and installs nothing. The checksum file comes from the same release as the archive, so this detects a damaged or incomplete download. It does not detect a compromised release.
- Checks for Docker Engine and the Compose plugin. When they are missing, it prints the next step and still installs the programs. It installs Docker only with `--docker`, and then it downloads Docker's script to a temporary file and runs that file.

Expected: the last lines are `installed inbai and inbaid <version> in /usr/local/bin` and `Next: inbai init --public --domain <your-domain>`. On Linux, a third line follows: `To run inbaid as a service, see docs/guides/install.md.` On macOS the output ends after the two lines. That `Next` line is for a public server. For a trial on a Linux computer, follow the [Quickstart](quickstart.md) instead.

### Homebrew

```sh
brew install keystonelabs-hub/tap/inbai
```

This installs both programs.

### Release archive

1. Open [GitHub Releases](https://github.com/keystonelabs-hub/inbai/releases) and download the archive for your system, and `checksums.txt`. Archives are named `inbai_<version>_<os>_<arch>.tar.gz`. On Windows the archive is a `.zip`.
2. Print the archive's SHA-256 and find its line in `checksums.txt`. The two values must be equal.

   ```sh
   sha256sum inbai_<version>_linux_amd64.tar.gz
   grep inbai_<version>_linux_amd64.tar.gz checksums.txt
   ```

   On macOS, use `shasum -a 256` in place of `sha256sum`.
3. Extract the two programs and put them on your `PATH`:

   ```sh
   tar -xzf inbai_<version>_linux_amd64.tar.gz inbai inbaid
   sudo install -m 0755 inbai inbaid /usr/local/bin
   ```

### Build from source

You need Go 1.27.4 or newer, and `make` on macOS or Linux.

```sh
make build
```

The programs are `bin/inbai` and `bin/inbaid`. The other `make` targets (`test`, `lint`, `fmt`, `docs-check`) are checks for contributors. `lint` needs `golangci-lint`. See [development](../contributing/development.md), which also has the Windows commands.

### Check the install

```sh
inbai version
inbaid version
```

Expected: one line each, the command name and the release version. A build from source prints `0.0.0-dev`.

## Run inbaid as a service

On a public host, `inbaid` must keep running and start again after a reboot. On a Linux host with systemd, `inbai service install` does that. `inbai init --public` already runs it, so after `init` you usually have nothing to do. Run it yourself when `init` said it could not install the service, or after you moved `inbaid`.

Run it as the user that ran `inbai init`, after `init` has written `config.json`. That user must be root or able to use `sudo`:

```sh
inbai service install
```

`inbai service install` does the following:

- Installs the unit file `packaging/systemd/inbaid.service` unchanged.
- Always writes a drop-in that sets `User=` and `INBAI_CONFIG`. It adds `ExecStart=` when `inbaid` is not at `/usr/local/bin/inbaid` or the `apiUrl` in `config.json` is an `http` loopback address with a port, other than `http://127.0.0.1:8787` (it then adds `--addr` with that address, which is also where `init --public` points Caddy).
- Runs `systemctl daemon-reload` and `systemctl enable --now inbaid`.
- Waits up to 30 seconds for `inbaid` to answer on `/healthz`.

The unit runs `inbaid serve` after Docker and the network, restarts it five seconds after a failure, and restricts what the process can do.

Add `--dry-run` to see the files and commands without changing anything. The options are in [the CLI guide](cli.md#service).

Expected: `inbaid runs as the systemd service inbaid and starts at boot.` If it prints that `inbaid` did not answer, read the log with `journalctl -u inbaid -e`. The usual causes are the PostgreSQL and Stalwart containers not running, and a config that is missing a service API key (the message says to run `inbai init`).

### By hand

Use this on a host where you cannot run `inbai service install`, or to see what it does. Run these steps as a user who can use `sudo`.

1. Download the unit:

   ```sh
   sudo curl --fail --location --proto '=https' --tlsv1.2 -o /etc/systemd/system/inbaid.service https://raw.githubusercontent.com/keystonelabs-hub/inbai/main/packaging/systemd/inbaid.service
   ```

2. Tell the unit which user owns the config. The unit's defaults are `User=inbai` and `/home/inbai/.config/inbai/config.json`. Open an override:

   ```sh
   sudo systemctl edit inbaid
   ```

   Set the user that ran `inbai init` and the absolute path of its `config.json`. For a user named `ops`:

   ```ini
   [Service]
   User=ops
   Environment=INBAI_CONFIG=/home/ops/.config/inbai/config.json
   ```

   The unit sets `ProtectHome=read-only`, so `inbaid` can read the config under `/home` and cannot write there. If you installed with `--prefix`, also override `ExecStart` to the path of `inbaid`.
3. Start it and enable it at boot:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now inbaid
   systemctl status inbaid
   ```

   Expected: `Active: active (running)`. If the unit is `failed`, read its output with `journalctl -u inbaid -e`. The usual causes are a wrong `User=` or `INBAI_CONFIG` (the message names the config file that was not found and says to run `inbai init`, or says the config is missing a service API key and to run `inbai init`), or the PostgreSQL and Stalwart containers not running.

An override you made with `systemctl edit` is `override.conf`. It is read after the `10-inbai.conf` that `inbai service install` writes, so it wins. Remove it with `sudo systemctl revert inbaid` if you switch to `inbai service install`.

Keep your own changes in such an override and not in `inbaid.service` itself: `inbai service install`, and every later `inbai init --public`, replaces that file with the packaged unit.

`inbaid` does not call Docker. It reads `config.json` and connects to Stalwart and PostgreSQL on `127.0.0.1`. systemd starts it after the Docker service, but Docker does not wait for the containers to be ready.

The Compose file that `inbai init` writes sets `restart: unless-stopped` on its containers, so Docker starts them again after a reboot. The unit does not start them. See [After a reboot](public-host.md#after-a-reboot), including what to do for an install made by an older `inbai`.

## Upgrade

Read the **Upgrade:** lines in the [changelog](../../CHANGELOG.md) for every version you skip.

1. Back up first. See [Back up an install made by `inbai init`](backup.md#back-up-an-install-made-by-inbai-init).
2. Install the newer programs the same way you installed the old ones. The install script replaces both in place.
3. Run `inbai init` again with the same domain. It keeps your domain, accounts, passwords, operator token, and retention period, and it adds any Stalwart permission or setting that the new version needs. A flag you leave out keeps its stored value, such as the mail host name, the API host name, or a port. A flag you give changes it, and `init` prints one line that says what changes.
4. Restart `inbaid`: `sudo systemctl restart inbaid`, or stop `inbaid serve` and start it again.

If the new version does not work, see [Roll back an upgrade](backup.md#roll-back-an-upgrade).

Upgrading Stalwart and the other containers is in [Run inbAI on a public host](public-host.md#upgrade-stalwart).

## Uninstall

Remove the service first, then the programs. `inbai service uninstall` stops and disables the service and removes the unit and its `10-inbai.conf` drop-in:

```sh
inbai service uninstall
sudo rm /usr/local/bin/inbai /usr/local/bin/inbaid
```

This leaves the containers, their volumes, and `config.json`. To remove those, see [Stop and remove the stack](public-host.md#stop-and-remove-the-stack).

## Config directory

`inbai init` writes `config.json` into the `inbai` folder of your user config directory. These docs call that folder `<config-dir>`:

| OS | `<config-dir>` |
| --- | --- |
| Linux | `$XDG_CONFIG_HOME/inbai`, or `~/.config/inbai` when that variable is unset |
| macOS | `~/Library/Application Support/inbai` |
| Windows | `%AppData%\inbai` |

`inbai` and `inbaid serve` read the same file. `--config` chooses another path. The file mode is `0600`, and a folder that `init` creates gets mode `0700`. The file holds the service API key, the operator token, and, in Docker mode, the operator password and the database URL. Do not commit it and do not give it to an agent.

In Docker mode, `init` also writes the Compose files into `<config-dir>/stack`. `inbai init` overwrites `compose.yaml`, `entrypoint.sh`, `initdb/01-inbai.sql`, `.env` and, with `--public`, `Caddyfile` in that folder on every run, so do not edit them. `--stack-dir` chooses another folder.

The operator token and the other settings in the file are explained where they are used. The operator token rules are in [CLI](cli.md) and [Agent credentials](agents.md).
