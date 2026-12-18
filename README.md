<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/inbai-logo-dark.svg">
    <img src=".github/assets/inbai-logo.svg" alt="inbAI" width="420">
  </picture>
</h1>

<p align="center"><strong>An inbox for every agent.</strong></p>

<p align="center">
  <a href="https://github.com/keystonelabs-hub/inbai/actions/workflows/ci.yml"><img src="https://github.com/keystonelabs-hub/inbai/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI status"></a>
  <a href="https://github.com/keystonelabs-hub/inbai/releases"><img src="https://img.shields.io/github/v/release/keystonelabs-hub/inbai?include_prereleases" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/keystonelabs-hub/inbai" alt="License"></a>
  <a href="https://inbai.org/docs/"><img src="https://img.shields.io/badge/docs-inbai.org-FF802B" alt="Documentation"></a>
</p>

Status: current

inbAI is open-source, self-hosted email infrastructure for AI agents. Operators use a command-line client (`inbai`). Agents use a REST API and an MCP server (`inbaid`). There is no web inbox and no admin GUI.

Connect it from [Grok Build](examples/grok-build/README.md), [Claude Desktop](examples/claude/README.md), [Claude Code](examples/claude-code/README.md), [Grok Bot](examples/grok-bot/README.md), [ChatGPT](docs/guides/agents.md#connect-claude-or-chatgpt-by-url) (sign-in by URL, experimental) or [OpenBot](examples/openbot/README.md). More in [examples](examples/README.md).

inbAI is in beta. It is ready to try on a real server, and what stays stable during beta is listed in [What beta promises](docs/contributing/releasing.md#what-beta-promises). The current version is on [GitHub Releases](https://github.com/keystonelabs-hub/inbai/releases) and in the [changelog](CHANGELOG.md). `inbai` bootstraps Stalwart (`init`), prints and checks DNS (`domain add`, `doctor`), configures an optional SMTP relay (`domain relay`), manages inboxes (create, list, delete, bulk generate, sender allowlists, disk storage quotas), sends and reads mail with attachments, manages agent credentials and grants, runs retention and backup/restore, and speaks stdio MCP (`inbai mcp serve`). `inbaid` serves the OpenAPI REST API, OAuth 2.1 client credentials, grant isolation, idempotency keys, send and rate quotas, Streamable HTTP MCP (`/mcp`), PostgreSQL-backed job queues, an event feed, signed webhooks, and hard-bounce suppression, plus an optional IMAP/SMTP backend (`INBAI_MAIL=imap`, experimental).

## Install

Install `inbai` (the operator command line) and `inbaid` (the server) with one of these. [Install](docs/guides/install.md) has the details, the script's flags, and how to run `inbaid` as a service.

```sh
# Linux or macOS, with Homebrew
brew install keystonelabs-hub/tap/inbai
```

```sh
# Linux server: download the script, read it, run it
curl --fail --location --proto '=https' --tlsv1.2 -o install.sh https://raw.githubusercontent.com/keystonelabs-hub/inbai/main/packaging/install.sh
sh install.sh
```

The script checks the release's SHA-256 before it installs into `/usr/local/bin`, and `--dry-run` prints the plan. You can also download an archive for macOS, Linux, or Windows, with `checksums.txt`, from [GitHub Releases](https://github.com/keystonelabs-hub/inbai/releases), or build from source with Go 1.27.4 or newer:

```sh
make build
```

The programs are `bin/inbai` and `bin/inbaid`. `make test`, `make lint`, and `make docs-check` are checks for contributors. Windows commands are in [development.md](docs/contributing/development.md).

Check the install with `inbai version` and `inbaid version`.

## Try it on your computer

With Docker installed, this starts PostgreSQL and Stalwart, creates a local domain, and writes your config and operator token:

```sh
inbai init --domain inbai.test
inbaid serve
```

In a second terminal:

```sh
inbai inbox create alice
inbai message send --from alice@inbai.test --to alice@inbai.test --subject hello --body hello
inbai message list alice@inbai.test
```

The [Quickstart](docs/guides/quickstart.md) shows the expected output of each step. It is a local trial and cannot reach the internet.

## Run it on a server

For a Linux server with a real domain, follow [Run inbAI on a public host](docs/guides/public-host.md). It starts with what the server needs (a public IPv4 address, port 25 open both ways, reverse DNS) and ends with a passing `inbai doctor`. [Domain setup](docs/guides/domain-setup.md) is the reference for DNS records and relays. To run `inbaid` in Docker as well, use the [Compose stack](deploy/compose/README.md).

## Read next

- [Quickstart](docs/guides/quickstart.md)
- [Install](docs/guides/install.md)
- [Run inbAI on a public host](docs/guides/public-host.md)
- [Domain setup](docs/guides/domain-setup.md)
- [Use cases](docs/use-cases.md)
- [Documentation index](docs/README.md)
- [Architecture](docs/architecture.md)
- [What beta promises](docs/contributing/releasing.md#what-beta-promises)
- [Contributing](CONTRIBUTING.md), including [work done with AI](docs/contributing/ai-assisted.md)
- [Instructions for coding agents](AGENTS.md)

## Project

- License: [Apache-2.0](LICENSE)
- Conduct: [Contributor Covenant](CODE_OF_CONDUCT.md)
- Security: [how to report a vulnerability](SECURITY.md)
- Governance: [who maintains the project](GOVERNANCE.md)
