Status: current

# Deploy

There are two ways to run the stack. Most readers want the first.

- `inbai init` writes and starts its own stack of PostgreSQL and Stalwart (and Caddy with `--public`), and you run `inbaid` on the host. No clone of this repository is needed. See the [quickstart](../docs/guides/quickstart.md) for a trial and [Run inbAI on a public host](../docs/guides/public-host.md) for a server.
- The [Compose stack](compose/README.md) in this directory also runs `inbaid` in a container. It needs a clone of this repository. Stalwart's HTTPS stays on `127.0.0.1:8443`, and an optional `caddy` service (`docker compose --profile public up -d`) serves the API over HTTPS. The steps are in [Public API host with HTTPS](compose/README.md#public-api-host-with-https).
