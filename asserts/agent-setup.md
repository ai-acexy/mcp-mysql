# Configure MySQL MCP for the agent you are running in

Help me configure `@acexy/mysql-mcp` in my current MCP client. Respond in my language. Generate a working client configuration with the narrowest access I requested. Follow my workspace rules and preserve existing settings.

## Identify the client and scope

1. Identify the host client, operating system, supported MCP transports, and configuration format. Check the client's current documentation or built-in help if needed. If you cannot tell which client I use or where it loads MCP settings, ask. Do not guess a file path or assume all JSON clients use the same schema.
2. Prefer project scope when supported. Confirm the destination before changing user-wide settings. Inspect only the relevant, authorized configuration. Do not read credential files or print existing secrets.
3. Ask once for missing non-secret details. For each connection, collect an alias, MySQL host, port (default 3306), exact database names, optional default database, username, and any required TLS, proxy or SSH settings. Offer read-only access by default. Ask which operations to enable only if I request writes. Never ask me to paste a password, token or private key into chat.

## Generate the configuration

Use the [configuration guide](https://github.com/ai-acexy/mcp-mysql/blob/main/asserts/configuration.md) for supported variables, routing and permission requirements. If a local checkout is available, use the matching version of `asserts/configuration.md`.

- For stdio, register one server called `mysql` with command `npx` and arguments `["-y", "@acexy/mysql-mcp"]`. Use Node.js 20+ with npm optional dependencies enabled. Keep all profiles in this one server.
- For Codex, use `[mcp_servers.mysql]` for the command, arguments and forwarded `env_vars`, and `[mcp_servers.mysql.env]` for literal settings. For a client using `mcpServers`, merge a `mysql` entry with `command`, `args` and `env`. Adapt these examples to the actual client.
- Set `MCP_MYSQL_PROFILES` to 1–32 unique comma-separated aliases such as `dev,prod`. Use lowercase aliases matching `^[a-z][a-z0-9_]{0,47}$`. Avoid `http` and ambiguous combinations such as `dev` and `dev_ssh`.
- For each alias, use its uppercase prefix. For example, a read-only development profile needs these environment values plus a password supplied separately.

```json
{
  "MCP_MYSQL_PROFILES": "dev",
  "MCP_MYSQL_DEV_HOST": "db.example.com",
  "MCP_MYSQL_DEV_PORT": "3306",
  "MCP_MYSQL_DEV_DATABASE": "orders,users",
  "MCP_MYSQL_DEV_USER": "shop_reader"
}
```

- Supply `MCP_MYSQL_DEV_PASSWORD` through a client-supported secret reference or forwarded environment variable. In Codex, use `env_vars = ["MCP_MYSQL_DEV_PASSWORD"]` in the server table. If forwarding is unavailable, use a clearly marked placeholder in a private template and tell me how to populate it locally. Never put real secrets in arguments, shared files or logs. Do not assume shell interpolation works inside JSON.
- The first database is the default unless `DEFAULT_DATABASE` is set to another listed database. All databases in a profile share permissions. Split profiles if permissions differ. Use string values throughout the environment and omit unused options.
- Only `ALLOW_SELECT` defaults to `"true"`. Keep `ALLOW_INSERT`, `ALLOW_UPDATE`, `ALLOW_DELETE` and `ALLOW_DDL` disabled unless explicitly requested for that profile. Check write prerequisites in the guide. Never change MySQL grants or schema as part of setup.
- Keep TLS verification enabled. Only set `LOCAL_WITHOUT_TLS` to `"true"` for an explicitly requested direct connection to a numeric loopback address without TLS. For SSH or proxies, follow the guide and preserve host verification. Never silently fall back to a direct connection.
- If I request Streamable HTTP, configure a separately running server and a client URL with bearer authentication. Keep database credentials on the server. Use the guide's HTTP settings and restrict exposed profiles.

## Apply and verify

If authorized, merge only the relevant entry into the client's configuration. Preserve other servers, unrelated keys and existing permissions. Resolve conflicts with me before replacing an existing server. Otherwise, return a ready-to-merge snippet and its exact destination. Validate the syntax and list any placeholders still required.

Explain how to reload the client. If authorized and credentials are available, verify tool discovery and run `SELECT DATABASE() AS current_db` once per requested profile with SELECT enabled, using its own `mysql_{alias}_execute` tool. Never test with writes. Report the file changed, expected tools, database scope, permissions and actual verification results. Distinguish untested steps from failures and redact sensitive details.
