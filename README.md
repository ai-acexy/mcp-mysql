<h1 align="center">MySQL MCP Server</h1>

<p align="center"><strong>English</strong> · <a href="README_zh.md">简体中文</a></p>

Connect your AI assistant to **multiple MySQL instances through one MCP server**. Give it read-only access to production, allow updates in development and reach private databases through a proxy and SSH.

[View on npm](https://www.npmjs.com/package/@acexy/mysql-mcp) · [AI setup](#ask-your-ai-to-set-it-up) · [Manual setup](#quick-start) · [Configuration guide](asserts/configuration.md)

## Ask your AI to set it up

Copy this request into your assistant. It will generate configuration for your client and explain where to supply credentials. Keep passwords and private keys out of chat.

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for the AI client I am using. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list the tools and databases each can access.
```

If your assistant cannot open links, paste the [full setup prompt](asserts/agent-setup.md) into the conversation.

## One server, multiple connections

Configure **1–32 profiles** per server. Here are three examples that can run together.

| Profile | Tool available to the AI | Databases | Example permissions |
| --- | --- | --- | --- |
| Development | `mysql_dev_execute` | `shop_dev` | SELECT, INSERT, UPDATE |
| Production | `mysql_prod_execute` | `shop` | Read-only |
| Reporting | `mysql_reports_execute` | `orders,users` | Read-only with cross-database joins |

- **Database isolation** — The server checks database references in joins, subqueries, CTEs and unions, even when the MySQL account has broader grants.
- **Read-only by default** — Set SELECT, INSERT, UPDATE, DELETE and DDL permissions independently for each profile.
- **Proxy and SSH chaining** — Use SOCKS5, HTTP CONNECT or HTTPS CONNECT directly or to reach an SSH jump host. Failed routes never fall back to a direct connection.
- **Two transports** — Run over stdio or expose selected tools on a local Streamable HTTP endpoint with bearer authentication.
- **Per-connection limits** — Each pool defaults to 4 connections, a 15-second query timeout and up to 500 rows per result.

## Requirements

- macOS or Linux (x64 or ARM64), or Windows x64. On Windows, use a key file for SSH. Native Windows SSH Agent named pipes are currently unsupported.
- MySQL 8.x with `utf8mb4`, InnoDB base tables and a dedicated account with the minimum required privileges.

## Quick start

Install Node.js 20 or later and keep npm optional dependencies enabled. Choose the configuration for your client below. It starts the server with `npx -y @acexy/mysql-mcp`.

Both examples connect to `shop_dev` at `127.0.0.1:3306`. Replace the database and account. For remote connections, remove `MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS` to keep TLS verification enabled.

### Codex

Add this to `config.toml`. This example stores the test password directly in a private local file. For a shared configuration, remove the password line and set `env_vars = ["MCP_MYSQL_DEV_PASSWORD"]` under `[mcp_servers.mysql]` to forward the value from the parent process.

```toml
[mcp_servers.mysql]
command = "npx"
args = ["-y", "@acexy/mysql-mcp"]

[mcp_servers.mysql.env]
MCP_MYSQL_PROFILES = "dev"
MCP_MYSQL_DEV_HOST = "127.0.0.1"
MCP_MYSQL_DEV_DATABASE = "shop_dev"
MCP_MYSQL_DEV_USER = "shop_reader"
MCP_MYSQL_DEV_PASSWORD = "YOUR_DEV_PASSWORD"
MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS = "true"
```

### Claude Desktop and other JSON clients

Merge this entry into `mcpServers`. Supply the password privately and keep real credentials out of version control.

```json
{
  "mcpServers": {
    "mysql": {
      "command": "npx",
      "args": ["-y", "@acexy/mysql-mcp"],
      "env": {
        "MCP_MYSQL_PROFILES": "dev",
        "MCP_MYSQL_DEV_HOST": "127.0.0.1",
        "MCP_MYSQL_DEV_DATABASE": "shop_dev",
        "MCP_MYSQL_DEV_USER": "shop_reader",
        "MCP_MYSQL_DEV_PASSWORD": "YOUR_DEV_PASSWORD",
        "MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS": "true"
      }
    }
  }
}
```

### Verify the connection

Restart the client and ask your assistant to try the new tool.

> Use `mysql_dev_execute` to check the current database and list its tables.

You should see `shop_dev` and its tables.

### Add more connections

Set `MCP_MYSQL_PROFILES` to a comma-separated list such as `dev,test,prod,reports`. Supply connection settings for each alias using its own prefix, such as `MCP_MYSQL_TEST_`. See the [multi-profile example](asserts/configuration.md#multiple-connections-and-databases). All profiles start read-only. Review the [write requirements](asserts/configuration.md#sql-permissions) before enabling changes.

## Documentation

[Open the full configuration guide](asserts/configuration.md)

- [Multiple connections and cross-database joins](asserts/configuration.md#multiple-connections-and-databases)
- [Write permissions and DDL requirements](asserts/configuration.md#sql-permissions)
- [Proxy and SSH tunnel setup](asserts/configuration.md#proxy-and-ssh)
- [Streamable HTTP and authentication](asserts/configuration.md#streamable-http)
- [Environment variables and defaults](asserts/configuration.md#environment-variables)
- [SQL and results](asserts/configuration.md#sql-and-results)
- [JSON compatibility mode](asserts/configuration.md#json-compatibility-mode)
- [Troubleshooting](asserts/configuration.md#troubleshooting)

## MCP tools

Each `mysql_{profile}_execute` tool accepts one SQL statement and optional positional string parameters. The tool name selects the connection.

```json
{
  "sql": "SELECT DATABASE() AS current_db, ? AS message",
  "params": ["hello"]
}
```

The server binds values to `?` placeholders. See [supported SQL and results](asserts/configuration.md#sql-and-results) for examples. The [legacy JSON configuration](asserts/configuration.md#json-compatibility-mode) retains `mysql_profiles` and `mysql_query`.

## License

[Apache License 2.0](LICENSE)
