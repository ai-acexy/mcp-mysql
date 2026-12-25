<p align="center">
  <img src="asserts/mysql-mcp-logo.png" width="160" alt="MySQL MCP logo, a chat bubble with two square eyes and a dolphin forming a smile">
</p>

<h1 align="center">MySQL MCP Server</h1>

<p align="center"><strong>English</strong> · <a href="README_zh.md">简体中文</a></p>

[![npm version](https://img.shields.io/npm/v/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![npm downloads](https://img.shields.io/npm/dm/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![PR checks](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml/badge.svg?event=pull_request)](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml)
[![M8ven Score](https://m8ven.ai/badge/mcp/ai-acexy-mcp-mysql-e2qpte?v=3467ac14e629787187377f05aaaaf06f)](https://m8ven.ai/mcp/ai-acexy-mcp-mysql-e2qpte?s=readme)

**MySQL MCP lets AI assistants hot-reload database connections in the current chat, enforce SQL permissions before execution, and reach private MySQL through a proxy, SSH, or both. One server supports up to 32 profiles.**

[Quick start](#quick-start) · [Configuration guide](asserts/configuration.md) · [npm](https://www.npmjs.com/package/@acexy/mysql-mcp)

## WHY

### 1. You need another database halfway through an investigation

Your assistant is comparing development and production schemas when you realize it also needs staging. Instead of changing your client's MCP registration or starting a new chat, add staging to the same YAML file and ask the assistant to call `reload_database`. It gets the updated profile list and can keep working in the same conversation.

Use the same workflow to add or remove connections, switch hosts or credentials, or change allowed databases, permissions, and routes. **Ask the assistant to reload after saving the file.** Changes to MCP transport or HTTP server settings still require a restart. [Reload behavior](asserts/configuration.md#tool-calls-and-reload)

### 2. You want read-only production access with a few exceptions

Suppose an assistant may query the production `orders` database but cannot change it or read other databases. Before sending SQL to MySQL, the server checks the databases directly referenced by that statement and the operations it needs. **Profiles are read-only by default.** Grant SELECT, INSERT, UPDATE, DELETE, or DDL per profile. Nested queries are checked, compound operations need all applicable permissions, and the server rejects the entire statement when it cannot verify access.

For example, let the assistant read a catalog, update orders and append audit records. On servers that support [YAML table groups](asserts/configuration.md#table-permissions-in-one-database), each group replaces the default permissions for its tables. Unlisted tables inherit the default. MySQL controls access through views, triggers and cascades. Use a least-privilege account and review the [permission boundaries](asserts/configuration.md#access-scope).

### 3. You can reach a proxy, but not the database or jump host directly

Connect directly to local MySQL, or use SOCKS5, HTTP CONNECT, HTTPS CONNECT, or SSH for restricted networks. If the proxy is the only way to reach the SSH jump host, combine both in the same profile instead of running a separate port-forwarding process:

`MySQL MCP → Proxy → SSH jump host → MySQL`

A failed route does not silently fall back to a direct connection. Verify the SSH host key in production and enable MySQL TLS where needed. A proxy or SSH tunnel does not automatically encrypt the final hop to MySQL. [Proxy and SSH setup](asserts/configuration.md#proxy-and-ssh)

### 4. You have several environments, not a separate MCP for each

Keep development, staging, production, and reporting in a single YAML file. One MCP process handles **up to 32 named profiles**. Each has its own database account, network route, connection pool, and permissions. Use `dev` to prepare test data, `prod` for read-only investigation, and `reports` for analytics, all through one client registration.

The limit counts profiles, not schemas. A profile can authorize multiple databases on one instance, but a single SQL statement cannot join across instances. [Multiple profiles and databases](asserts/configuration.md#multiple-connections-and-databases)

## Quick start

For a setup without a file, use the [environment-only JSON or TOML examples](asserts/configuration.md#environment-variables-only). For live reload or table rules, follow the YAML setup below.

Use Node.js 20+ with npm optional dependencies enabled and a MySQL 8.x account with only the privileges it needs. Keep your YAML file private and out of version control.

### Generate `mysql.yaml` with `gen`

Run the [interactive generator](asserts/configuration.md#gen) with `npx` in a private directory.

```sh
npx -y @acexy/mysql-mcp gen
```

1. Choose how many connections to configure. For each one, enter a profile name and one or more database names separated by commas.
2. Choose default permissions and any table overrides. For a single read-only database, enter `dev` and `shop_dev` at the name prompts and press Enter for the other defaults.
3. Review the permissions and confirm. The generator creates `mysql.yaml` in the current directory and prints its absolute path. It never overwrites an existing file.
4. Open the file and replace `host`, `user` and `password` for each profile. Set `port` if it differs from 3306. The generator works offline and never asks for credentials.

Use `--output mysql-dev.yaml` to change the filename. Prompts follow the system language. Use `--lang en` for English or `--lang zh` for Simplified Chinese.

### Or create the file manually

Save this example as `mysql.yaml` and replace the example values.

```yaml
databases:
  dev:
    host: 127.0.0.1
    database: shop_dev
    user: shop_reader
    password: "YOUR_DEV_PASSWORD"
```

### Register once with your agent

The commands below are for macOS/Linux. Replace the example path with the absolute path printed by `gen` or the path to your own file. Leave `gen` out of the server command. Only the YAML path is stored in the client configuration.

**Codex**

```sh
codex mcp add mysql --env "MCP_MYSQL_CONFIG_YAML=$HOME/.config/mysql-mcp/mysql.yaml" -- npx -y @acexy/mysql-mcp
```

**Claude Code** (`local`: current project and user only)

```sh
claude mcp add --scope local --env "MCP_MYSQL_CONFIG_YAML=$HOME/.config/mysql-mcp/mysql.yaml" --transport stdio mysql -- npx -y @acexy/mysql-mcp
```

**Claude Desktop / other JSON clients**: expand the example and merge the `mysql` entry into your existing `mcpServers`.

<details>
<summary>Show the JSON configuration for YAML mode</summary>

```json
{
  "mcpServers": {
    "mysql": {
      "command": "npx",
      "args": [
        "-y",
        "@acexy/mysql-mcp"
      ],
      "env": {
        "MCP_MYSQL_CONFIG_YAML": "/absolute/path/mysql.yaml"
      }
    }
  }
}
```

</details>

### Verify the connection and try a reload

After the client loads the MCP server for the first time, ask it to list profiles and run `SELECT DATABASE()` using `dev`. Then add another profile to the same YAML, ask it to call `reload_database`, and check the new profile's connectivity. You do not need to run the registration command again for database profile changes.

## Ask your AI to set it up

Copy this request into your assistant. It will generate configuration for your client and explain where to supply
credentials. Keep passwords and private keys out of chat.

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for my current client. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list authorized profiles and databases.
```

If your assistant cannot open links, paste the [full setup prompt](asserts/agent-setup.md) into the conversation.

## Documentation

[Full configuration guide](asserts/configuration.md) · [简体中文](asserts/configuration.zh-CN.md)

| Configuration | Example |
| --- | --- |
| [Environment variables only](asserts/configuration.md#environment-variables-only) | Configure a read-only profile in JSON or TOML. |
| [Generate YAML](asserts/configuration.md#gen) | Choose databases and permissions interactively with `gen`. |
| [YAML file](asserts/configuration.md#yaml) | Point the client at a private file and reload changes. |
| [Whole-database permissions](asserts/configuration.md#whole-database-permissions) | Allow updates in development and reads in production. |
| [One database](asserts/configuration.md#table-permissions-in-one-database) | Give a group of tables different permissions. |
| [Multiple databases](asserts/configuration.md#table-permissions-across-databases) | Share a rule across databases or give same-named tables different permissions. |
| [Deny by default](asserts/configuration.md#deny-by-default) | Grant access only to listed tables. |
| [Reload diagnostics](asserts/configuration.md#fix-a-rejected-reload) | Find conflicting rules by line and field path. |

- [Multiple connections and cross-database joins](asserts/configuration.md#multiple-connections-and-databases)
- [Write permissions and DDL requirements](asserts/configuration.md#sql-permissions)
- [Proxy and SSH tunnel setup](asserts/configuration.md#proxy-and-ssh)
- [Streamable HTTP and authentication](asserts/configuration.md#streamable-http)
- [Environment variables, YAML fields and defaults](asserts/configuration.md#environment-variables)
- [SQL and results](asserts/configuration.md#sql-and-results)
- [Troubleshooting](asserts/configuration.md#troubleshooting)

Profiles with SELECT can [inspect schema metadata](asserts/configuration.md#schema-inspection) in authorized databases. Visible table names can include tables whose data the profile cannot read.

## Transports and configuration updates

The default transport is stdio. [Streamable HTTP](asserts/configuration.md#streamable-http) listens on `127.0.0.1` by default. Set `http.host` to choose a different IP. Clients using the same Bearer token share permissions. Protect remote connections with TLS or an encrypted tunnel.

After editing YAML, call `reload_database` to add or remove profiles or change database scope and SQL permissions without restarting the MCP server. A successful reload applies valid settings but does not guarantee that every database is reachable; check each profile's status. Changes to environment-based settings or HTTP transport settings require a restart.

## MCP tools

Call `list_database_profiles` to discover permissions and pass a profile to
`sql_execute`. [YAML mode](asserts/configuration.md#yaml) also provides `reload_database`. A successful reload returns
the complete authorized `profiles` list and `revision` for immediate use.

To reconnect just `dev`, call `reload_database` with `{"profile":"dev","revision":1}` using the current revision.
This keeps the active configuration and revision. The assistant can try once if a temporary network failure blocks a task.
Use `{}` only when you want to apply YAML edits to all profiles.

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
A full reload checks all profiles in parallel with a shared five-second probe budget. If the response is lost, list profiles once to confirm the active revision.

Check each profile’s `available` flag and optional `error` object (`layer`, `code`, `message`, `hint`). If `status` is
`unknown`, `available: false` means the check was inconclusive. Check again later. A failed connection leaves the other profiles usable.

## License

[Apache License 2.0](LICENSE)
