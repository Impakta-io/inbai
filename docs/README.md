Status: current

# Documentation

The operator CLI calls `inbaid` for inbox, message, agent, connect-code, connection, audit, and retention commands, and for `domain list`, `domain open`, and `domain close`. `init`, `domain add`, `domain relay`, and `doctor` talk to Stalwart. `backup` and `restore` open the inbAI database.

Pages marked `Status: planned` name the work that will fill them in. Pages marked `Status: current` describe the repository as it is, or a rule that is already in force. Pages marked `Status: partial` describe what works today, and their status line says what is not proven yet.

## Use cases

- [Use cases](use-cases.md)

## Design

- [Architecture](architecture.md)
- [Decision records](adr/README.md)

## Operators

Install, the public host guide, domain setup, the CLI, agent credentials, troubleshooting, backup, and the quickstart describe the commands that exist. Scaling describes how to measure a host and what a second `inbaid` process shares. It does not publish a measured result.

- [Quickstart](guides/quickstart.md)
- [Install](guides/install.md)
- [Run inbAI on a public host](guides/public-host.md)
- [Domain setup](guides/domain-setup.md)
- [CLI](guides/cli.md)
- [Agent credentials](guides/agents.md)
- [Backup](guides/backup.md)
- [Troubleshooting](guides/troubleshooting.md)
- [Scaling](guides/scaling.md)

## Agents that use inbAI

These pages are written for the agent. The agent overview states the rules: use the credential the operator issued, and never read config files or use the operator token.

The REST guide, the agent overview, the MCP guide, and the events guide describe the routes, client credentials, tools, and feed that exist.

Untrusted mail describes the external-content marker and the authentication fields a message read returns.

- [Overview](agents/overview.md)
- [MCP](agents/mcp.md)
- [REST](agents/rest.md)
- [Events](agents/events.md)
- [Untrusted mail](agents/untrusted-mail.md)

## Contributors

- [Development](contributing/development.md)
- [Testing](contributing/testing.md)
- [Contributing with AI](contributing/ai-assisted.md)
- [Proposals](contributing/proposals.md)
- [Releases](contributing/releasing.md)
- [Mail backends](contributing/mail-backends.md)

## Reference

Generated from the CLI usage lines and from [api/openapi.yaml](../api/openapi.yaml). See [reference](reference/README.md).
