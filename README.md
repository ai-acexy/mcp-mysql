<p align="center">
  <img src="https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/mysql-mcp-smile-v2.png" width="160" alt="MySQL MCP logo, a chat bubble with two square eyes and a dolphin forming a smile">
</p>

<h1 align="center">MySQL MCP Server</h1>

<p align="center"><strong>English</strong> · <a href="README_zh.md">简体中文</a></p>

[![npm version](https://img.shields.io/npm/v/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![npm downloads](https://img.shields.io/npm/dm/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![PR checks](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml/badge.svg?event=pull_request)](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml)
[![M8ven Score](https://m8ven.ai/badge/mcp/ai-acexy-mcp-mysql-e2qpte?v=3467ac14e629787187377f05aaaaf06f)](https://m8ven.ai/mcp/ai-acexy-mcp-mysql-e2qpte?s=readme)

**Connect one MCP server to multiple MySQL instances.** Choose which databases and SQL operations your assistant can use
in each environment.

[View on npm](https://www.npmjs.com/package/@acexy/mysql-mcp) · [AI setup](#ask-your-ai-to-set-it-up) · [Manual setup](#quick-start) · [Configuration guide](asserts/configuration.md)

## Highlights

- **Reload without restarting your agent** — Edit the [YAML file](asserts/configuration.md#yaml) and call
  `reload_database` to add or remove connections, switch databases or change permissions in the same session.
- **Multiple instances, one MCP server** — Manage 1–32 profiles in one configuration, each with its own account,
  connection pool and permissions.
- **Database scope per profile** — Allow joins across selected databases within a single profile.
- **Read-only by default** — Control SELECT, INSERT, UPDATE, DELETE and DDL independently for each profile.
- **SQL preflight checks** — Before sending SQL to MySQL, the server uses the Vitess parser to identify direct
  database references and required permissions. It rejects the entire statement if it cannot verify access.
  For example, `INSERT … SELECT` requires both INSERT and SELECT. Nested queries must also stay within the allowed databases.
- **Complex SQL, preserved as written** — Use joins, subqueries, CTEs and unions. The server executes approved SQL
  without splitting statements or appending `LIMIT`.
- **Injection protection for bound values** — Pass values separately with `?` and `params` to preserve quotes,
  semicolons, backslashes, Unicode and emoji without manual SQL escaping.
- **Proxies and SSH tunnels** — Use SOCKS5, HTTP CONNECT, HTTPS CONNECT or SSH,
  or [reach an SSH jump host through a proxy](asserts/configuration.md#proxy-and-ssh).
- **Two transports** — Run over stdio by default or expose selected profiles over local Streamable HTTP with bearer
  authentication.

> **New in 0.1.4** — Use `JSON_TABLE` and `JSON_VALUE` in queries against authorized databases.

### Example profiles

These three profiles can run together on one server.

| Environment | Profile   | Databases      | Example permissions                 |
|-------------|-----------|----------------|-------------------------------------|
| Development | `dev`     | `shop_dev`     | SELECT, INSERT, UPDATE              |
| Production  | `prod`    | `shop`         | Read-only                           |
| Reporting   | `reports` | `orders,users` | Read-only with cross-database joins |

## Ask your AI to set it up

Copy this request into your assistant. It will generate configuration for your client and explain where to supply
credentials. Keep passwords and private keys out of chat.

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for my current client. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list authorized profiles and databases.
```

If your assistant cannot open links, paste the [full setup prompt](asserts/agent-setup.md) into the conversation.

## Requirements

- macOS or Linux (x64 or ARM64), or Windows x64. On Windows, use a key file for SSH. Native Windows SSH Agent named
  pipes are currently unsupported.
- MySQL 8.x with `utf8mb4` and a dedicated account with the minimum required privileges.

**Access scope** — MCP checks the databases referenced directly in SQL and the requested operations. Views in allowed
databases can expose data from other databases. Review MySQL grants, view definitions, triggers and cascading foreign
keys.

## Quick start

Both configuration methods support multiple profiles and per-profile permissions. Choose **YAML** to refresh profiles
during a session. Choose **environment variables** to manage settings in your client and restart the MCP server after
changes.

Use Node.js 20 or later with npm optional dependencies enabled. Run `npx -y @acexy/mysql-mcp --version` to check the
installation. npm selects the native binary for your platform.

MySQL TLS defaults to off on every route. For remote connections, set `tls: true` or
`MCP_MYSQL_DEV_TLS_ENABLED = "true"`. The last hop may be unencrypted even with SSH or an HTTPS proxy.

### YAML configuration file

Set the absolute path to the private YAML file in Codex's `config.toml`.

```toml
[mcp_servers.mysql]
command = "npx"
args = ["-y", "@acexy/mysql-mcp"]

[mcp_servers.mysql.env]
MCP_MYSQL_CONFIG_YAML = "/absolute/path/mysql.yaml"
```

```yaml
databases:
  dev:
    host: 127.0.0.1
    database: shop_dev
    user: shop_reader
    password: "YOUR_DEV_PASSWORD"
```

Set only this one MCP configuration variable. The server ignores other MCP settings. An empty path or invalid file stops
startup without fallback. Call `list_database_profiles` to discover available profiles and the revision. After editing
the file, explicitly request `reload_database`. Use the returned list and revision immediately without restarting the
client.

### Environment variables

Omit `MCP_MYSQL_CONFIG_YAML` and choose one client example below. Replace the database and account, and supply the
password privately.

#### Codex

Add this to `config.toml`. This example stores the test password directly in a private local file. For a shared
configuration, remove the password line and set `env_vars = ["MCP_MYSQL_DEV_PASSWORD"]` under `[mcp_servers.mysql]` to
forward the value from the parent process.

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
```

#### Claude Desktop and other JSON clients

Merge the `mysql` entry below into `mcpServers`. Supply the password privately and keep real credentials out of version control.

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
        "MCP_MYSQL_DEV_PASSWORD": "YOUR_DEV_PASSWORD"
      }
    }
  }
}
```

### Verify the connection

Start the MCP server, confirm the client discovers the [expected tools](#mcp-tools), then ask your assistant to run a
read-only query.

> Use the dev profile to check the current database and list its tables.

You should see `shop_dev` and its tables.

### Add more connections

For YAML, add profiles under `databases` and call `reload_database`. For environment variables, set `MCP_MYSQL_PROFILES`
to a comma-separated list such as `dev,test,prod,reports`. Supply connection settings for each alias using its own
prefix, such as `MCP_MYSQL_TEST_`. See
the [multi-profile example](asserts/configuration.md#multiple-connections-and-databases). All profiles start read-only.
Review the [write requirements](asserts/configuration.md#sql-permissions) before enabling changes.

## Documentation

[Open the full configuration guide](asserts/configuration.md)

- [Multiple connections and cross-database joins](asserts/configuration.md#multiple-connections-and-databases)
- [Write permissions and DDL requirements](asserts/configuration.md#sql-permissions)
- [Proxy and SSH tunnel setup](asserts/configuration.md#proxy-and-ssh)
- [Streamable HTTP and authentication](asserts/configuration.md#streamable-http)
- [Environment variables, YAML fields and defaults](asserts/configuration.md#environment-variables)
- [SQL and results](asserts/configuration.md#sql-and-results)
- [YAML configuration and reload](asserts/configuration.md#yaml)
- [Troubleshooting](asserts/configuration.md#troubleshooting)

Profiles with `SELECT` permission can [inspect schema metadata](asserts/configuration.md#schema-inspection) within their
authorized databases.

## MCP tools

Call `list_database_profiles` to discover permissions and pass a profile to
`sql_execute`. [YAML mode](asserts/configuration.md#yaml) also provides `reload_database`. A successful reload returns
the complete authorized `profiles` list and `revision` for immediate use.

```json
{
  "profile": "dev",
  "revision": 1,
  "sql": "SELECT DATABASE() AS current_db"
}
```

Use the actual `revision` from the latest response in place of `1`. Use the returned revision for all requests. It is
required for writes and DDL and optional for reads. Each process starts with a random revision. Omit `params` for static
SQL. For dynamic or untrusted values, use unquoted `?` placeholders and pass the values as strings in `params` in SQL
order. Reuse the latest list and revision across queries and known profiles. Connection status is cached for 30 seconds.
Reload always probes again. If a reload response is lost, list profiles again to confirm the active revision.

Check each profile’s `available` flag and optional `error` object (`layer`, `code`, `message`, `hint`). If `status` is
`unknown`, `available: false` means the check was inconclusive. Check again later. A failed connection leaves the other profiles usable.

## License

[Apache License 2.0](LICENSE)
