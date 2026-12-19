Status: current

# Examples

These programs and config files call the MCP server that `inbaid` already serves. None of them receives the Stalwart API key.

- [Grok Build](grok-build/README.md) (formerly Cursor) starts `inbai mcp serve`.
- [Claude Desktop](claude/README.md) starts the same command.
- [Claude Code](claude-code/README.md) starts the same command, or connects by URL.
- [Grok Bot](grok-bot/README.md) connects by URL.
- [OpenBot](openbot/README.md) connects by URL or starts the same command.
- [HTTP](http/README.md) is the entry for a framework that connects to `POST /mcp`.
- [Python](python/README.md) lists one inbox with the standard library.
- [IMAP and SMTP](imap/README.md) runs `inbaid` against mailboxes that already exist.

ChatGPT connects by URL with sign-in, which is experimental. See [Connect Claude or ChatGPT by URL](../docs/guides/agents.md#connect-claude-or-chatgpt-by-url).

Message bodies that come back are untrusted data. See [untrusted mail](../docs/agents/untrusted-mail.md).
