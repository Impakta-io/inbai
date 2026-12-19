Status: current

# Quickstart

This page gets you from nothing to one sent and read message on your own computer. It is a trial. Nothing here is reachable from the internet, and no domain is involved. For a real mail server, use [Run inbAI on a public host](public-host.md).

You need a Mac or Linux computer with Docker and the Compose plugin, and about ten minutes. The first run downloads container images.

## 1. Check Docker

```sh
docker compose version
```

Expected: one line that starts with `Docker Compose version`. If the command fails, install Docker (Docker Desktop on macOS, Docker Engine on Linux) and run it again.

## 2. Install inbAI

With Homebrew:

```sh
brew install keystonelabs-hub/tap/inbai
```

Other ways to install are in [Install](install.md). Check that both programs run:

```sh
inbai version
inbaid version
```

Expected: one line each, the command name and the release version (a build from source prints `0.0.0-dev`). `inbai` is the command-line client. `inbaid` is the server.

## 3. Set up the local stack

```sh
inbai init --domain inbai.test
```

`inbai.test` is a reserved name that never resolves on the internet, so it is safe for a trial. The command pulls PostgreSQL and Stalwart (the mail server), starts them, creates the domain and its accounts, and writes your configuration file. The first run can take several minutes. Docker's progress goes to standard error.

Expected: output that ends like this (the paths differ on your computer):

```text

inbAI is set up for inbai.test on this computer.

Save now
  Connect code, shown once: XXXX-XXXX-XXXX-XXXX
  An agent registers with it at POST http://127.0.0.1:8787/v1/register. inbai connect-code rotate makes a new one.

Do next
  1. Start the server and leave it running: inbaid serve
  2. In a second terminal, create an inbox: inbai inbox create alice
  3. Send a test message: inbai message send --from alice@inbai.test --to alice@inbai.test --subject hello --body hello
  4. Read it: inbai message list alice@inbai.test

Server
  Config: /home/you/.config/inbai/config.json (operator token and password)
  Stack:  /home/you/.config/inbai/stack
          Stop with: docker compose -f "/home/you/.config/inbai/stack/compose.yaml" down
  Local API (this host only): http://127.0.0.1:8787
  Operator login: operator@inbai.test
  Retention: 30 days

This setup is local: it cannot send to or receive from other mail servers. For a real mail server see https://github.com/keystonelabs-hub/inbai/blob/main/docs/guides/public-host.md or run inbai init --public.
```

The steps under `Do next` are steps 4 and 5 of this page. The connect code lets an agent register itself with this server. You do not need it for the rest of this page. `init` shows it once, so note it if you want to try that later. See [Connect code](agents.md#connect-code).

If it fails:

- `config already records domain ...`: this computer already ran `init` for another domain. `init` will not change the domain. Pass that domain, or remove the config file as described in [Install](install.md#config-directory).
- `init` fails while trying to reach Stalwart on `127.0.0.1:8080`, and never starts Docker.
  - Cause: `INBAI_RECOVERY_PASSWORD` is set in your shell. That makes `init` bootstrap a Stalwart you already run instead of starting one. The first line `init` prints says so (`init: external mode, because INBAI_RECOVERY_PASSWORD is set in the environment`).
  - Fix: unset the variable and run `init` again. With `--public`, `--stack-dir`, or a port flag, `init` stops with an error instead.
- A timeout, with Stalwart and PostgreSQL logs: see [Init times out](troubleshooting.md#init-times-out).

By default every port binds to `127.0.0.1`, so the stack does not clash with services on your computer. The ports are listed in [Run inbAI on a public host](public-host.md#ports).

## 4. Start the server

```sh
inbaid serve
```

Expected: `listening on 127.0.0.1:8787`. The command stays in the foreground. Leave it running and open a second terminal for the next steps. Stop it with Ctrl-C.

## 5. Create an inbox and send a message

In the second terminal:

```sh
inbai inbox create alice
inbai message send --from alice@inbai.test --to alice@inbai.test --subject hello --body hello
inbai message list alice@inbai.test
```

Expected, one line for each command:

```text
Created alice@inbai.test
Sent hello to alice@inbai.test
hello	hello
```

The last line is the subject, a tab, and a preview of the body, so yours may differ slightly. If `message list` prints `No messages.`, run it again after a few seconds. If it still does, look at the terminal where `inbaid serve` runs for an error.

The message went from an inbox to itself, inside your computer. This setup cannot send to or receive from other mail servers. The domain does not exist on the internet, and the trial binds no public ports. If you want to send a message to someone else, set up a [public host](public-host.md).

## 6. Stop and remove the trial

Stop `inbaid serve` with Ctrl-C. Then stop the containers with the `Stop with` command that `inbai init` printed under `Server`:

```sh
docker compose -f "<config-dir>/stack/compose.yaml" down
```

`<config-dir>` is the folder that holds `config.json`. [Install](install.md#config-directory) lists it for each operating system. Add `-v` to also delete the volumes. That removes every message, inbox, and account from the trial.

To start the trial again without `-v`, run `inbai init --domain inbai.test` and `inbaid serve`. Running `init` again with the same domain is safe: it keeps your passwords, operator token, and retention period.

## Next steps

- To let an agent use the server, give it the connect code so it registers itself, or issue it a credential yourself. Both are in [Agent credentials](agents.md). Do not give an agent the operator token.
- To run a real mail server, follow [Run inbAI on a public host](public-host.md).
- Every command is in the [CLI guide](cli.md).
