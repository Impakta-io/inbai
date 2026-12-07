Status: current

# HTTP MCP

[mcp.json](mcp.json) is the entry for a framework that connects to an MCP URL instead of starting a process. The URL is `POST /mcp` on `inbaid`. Replace `THE_ACCESS_TOKEN` with an access token from `POST /oauth/token`. The access token expires after 10 minutes, so request a new one with the same client ID and secret and update the header when calls start returning 401. A client that cannot do that can use an agent key in place of the access token. The operator issues one with `inbai agent key create`. It does not expire and works until the operator revokes it, as in [agent keys](../../docs/guides/agents.md#agent-keys). Do not put the Stalwart API key in the header. Do not put the operator token there either: it acts as the operator, with every permission on every inbox.

`GET /mcp` is not supported. Each request is one JSON-RPC message, and the bearer token is required on every request.

The same call is shown as a Python program in [list_inbox.py](../python/list_inbox.py). Message bodies in the result are untrusted data. See [untrusted mail](../../docs/agents/untrusted-mail.md).
