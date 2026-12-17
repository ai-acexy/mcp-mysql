<p align="center">
  <img src="https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/mysql-mcp-smile-v2.png" width="160" alt="MySQL MCP logo, a chat bubble with two square eyes and a dolphin forming a smile">
</p>

<h1 align="center">MySQL MCP Server</h1>

<p align="center"><strong>English</strong> · <a href="README_zh.md">简体中文</a></p>

[![npm version](https://img.shields.io/npm/v/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![npm downloads](https://img.shields.io/npm/dm/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![PR checks](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml/badge.svg?event=pull_request)](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml)
[![M8ven Score](https://m8ven.ai/badge/mcp/ai-acexy-mcp-mysql-e2qpte?v=3467ac14e629787187377f05aaaaf06f)](https://m8ven.ai/mcp/ai-acexy-mcp-mysql-e2qpte?s=readme)

**Query development, production, and reporting databases from Codex, Claude Desktop, or another MCP client without running a separate MCP server for each environment.** Each connection starts read-only, with its own database scope and SQL permissions. Reach private MySQL instances through a proxy or SSH jump host without opening a public database port.

[Quick start](#quick-start) · [AI setup](#ask-your-ai-to-set-it-up) · [Configuration guide](asserts/configuration.md) · [View on npm](https://www.npmjs.com/package/@acexy/mysql-mcp)

## Highlights

### Write in development, read in production

A single configuration supports 1–32 named connections (profiles). Each has its own database account, connection pool, network route, database allowlist, and SQL permissions. For instance, let your assistant compare development and production schemas without granting write access to production.

| Profile | Allowed databases | Example permissions | Typical use |
| --- | --- | --- | --- |
| `dev` | `shop_dev` | SELECT, INSERT, UPDATE | Prepare test data |
| `prod` | `shop` | Read-only | Investigate production issues and compare schemas |
| `reports` | `orders`, `users` | Read-only | Join orders with user records |

A query can join allowed databases **within one profile on one MySQL instance**, not across instances. MCP checks the databases directly referenced by the SQL and the required operations. Views, triggers, and foreign-key cascades are still governed by MySQL. Use a least-privilege account rather than relying on the MCP allowlist alone. [Multi-profile example](asserts/configuration.md#multiple-connections-and-databases) · [Write permissions and scope](asserts/configuration.md#sql-permissions)

### Reach private databases without managing a separate SSH forward

Each profile can connect directly or use SOCKS5, HTTP(S) CONNECT, SSH, or a proxy and SSH together. If your laptop can only reach the jump host through a proxy and MySQL is only reachable from that host, use this route:

`MCP client → MySQL MCP → Proxy → SSH jump host → MySQL`

For production, set `ssh.knownHosts` to verify the jump host and enable MySQL TLS as appropriate (`tls: true` in YAML). Omitting `ssh.knownHosts` accepts any jump-host key. MySQL TLS is off by default; SSH and HTTPS proxies do not automatically encrypt the final hop. [Proxy and SSH setup](asserts/configuration.md#proxy-and-ssh)

### Keep complex queries and bind values without manual escaping

Use joins, subqueries, CTEs, and unions in a single statement. Approved SQL runs without splitting or appending `LIMIT`. Pass values such as `O'Reilly` or strings containing semicolons, backslashes, or Unicode using `?` and `params` instead of building SQL strings. You can bind values, not table or column names. Unsupported statements or statements with unverifiable access are rejected. [SQL examples and limits](asserts/configuration.md#sql-and-results)

## Quick start

This example uses Codex, YAML, and a local MySQL instance to run a read-only query. The npm launcher requires Node.js 20+ and npm optional dependencies. First, run:

```sh
npx -y @acexy/mysql-mcp --version
```

- macOS or Linux (x64 or ARM64), or Windows x64. On Windows, use a key file for SSH. Native Windows SSH Agent named
  pipes are currently unsupported.
- MySQL 8.x with `utf8mb4` and a dedicated account with the minimum required privileges.

### YAML configuration file

Add this entry to Codex's `config.toml`. Use an absolute YAML path, and keep credentials in a private local file outside version control.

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

## Ask your AI to set it up

Copy this request into your assistant. It will generate configuration for your client and explain where to supply
credentials. Keep passwords and private keys out of chat.

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for my current client. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list authorized profiles and databases.
```

If your assistant cannot open links, paste the [full setup prompt](asserts/agent-setup.md) into the conversation.

## Environment variables

Use this option if your client manages the connection settings. Restart the MCP server after changing environment variables.

<details>
<summary>Show Codex and Claude Desktop examples</summary>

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

</details>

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

## Transports and configuration updates

The default transport is stdio. You can also use [loopback-only Streamable HTTP](asserts/configuration.md#streamable-http) with bearer authentication to expose selected profiles. Clients using the same token share permissions.

After editing YAML, call `reload_database` to add or remove profiles or change database scope and SQL permissions without restarting the MCP server. A successful reload applies valid settings but does not guarantee that every database is reachable; check each profile's status. Changes to environment-based settings or HTTP transport settings require a restart.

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
