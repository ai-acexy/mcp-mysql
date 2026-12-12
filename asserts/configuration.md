# MySQL MCP configuration

<p align="center"><strong>English</strong> · <a href="configuration.zh-CN.md">简体中文</a></p>

[Project overview](../README.md) · [Quick start](../README.md#quick-start)

Follow the examples in order or jump to [permissions](#sql-permissions), [proxy and SSH](#proxy-and-ssh), [HTTP](#streamable-http), [SQL](#sql-and-results), [troubleshooting](#troubleshooting) or the [variable reference](#environment-variables).

## Multiple connections and databases

A server supports **1–32 connection profiles**. Each profile has its own host, account, route and permissions. The database list within a profile has no separate count limit in the server configuration.

- `MCP_MYSQL_PROFILES` lists the tools to create. For example, `dev,test,prod,reports` defines four profiles.
- `MCP_MYSQL_PROD_DATABASE` lists the databases accessible through `mysql_prod_execute` on one instance. The first is the default unless you set `MCP_MYSQL_PROD_DEFAULT_DATABASE`.

Replace the JSON client's [quick start](../README.md#quick-start) `env` object with the example below. Keep only the aliases you need and remove the variables for unused profiles. All profiles start read-only.

```json
{
  "MCP_MYSQL_PROFILES": "dev,test,prod,reports",
  "MCP_MYSQL_DEV_HOST": "127.0.0.1",
  "MCP_MYSQL_DEV_PORT": "3306",
  "MCP_MYSQL_DEV_DATABASE": "shop_dev",
  "MCP_MYSQL_DEV_USER": "shop_reader",
  "MCP_MYSQL_DEV_PASSWORD": "YOUR_DEV_PASSWORD",
  "MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS": "true",
  "MCP_MYSQL_DEV_DESCRIPTION": "Local development",
  "MCP_MYSQL_TEST_HOST": "test.example.com",
  "MCP_MYSQL_TEST_DATABASE": "shop_test",
  "MCP_MYSQL_TEST_USER": "test_reader",
  "MCP_MYSQL_TEST_PASSWORD": "YOUR_TEST_PASSWORD",
  "MCP_MYSQL_PROD_HOST": "db.example.com",
  "MCP_MYSQL_PROD_DATABASE": "orders,users,payment",
  "MCP_MYSQL_PROD_DEFAULT_DATABASE": "orders",
  "MCP_MYSQL_PROD_USER": "report_reader",
  "MCP_MYSQL_PROD_PASSWORD": "YOUR_PROD_PASSWORD",
  "MCP_MYSQL_PROD_DESCRIPTION": "Read-only order reports",
  "MCP_MYSQL_REPORTS_HOST": "reports.example.com",
  "MCP_MYSQL_REPORTS_DATABASE": "analytics,metrics",
  "MCP_MYSQL_REPORTS_USER": "analytics_reader",
  "MCP_MYSQL_REPORTS_PASSWORD": "YOUR_REPORTS_PASSWORD"
}
```

| Tool | Default database | Accessible databases |
| --- | --- | --- |
| `mysql_dev_execute` | `shop_dev` | `shop_dev` |
| `mysql_test_execute` | `shop_test` | `shop_test` |
| `mysql_prod_execute` | `orders` | `orders`, `users`, `payment` |
| `mysql_reports_execute` | `analytics` | `analytics`, `metrics` |

In the production tool, `FROM purchases` resolves to `orders.purchases`. You can join `users.customers` in the same statement. A reference to `shop_dev` is denied even though a separate tool can access it. Use separate profiles on the same host if databases need different permissions.

### Compare schemas across environments

Assume development and production each have a `purchases` table. Ask the assistant to run the same statement once with `mysql_dev_execute` and once with `mysql_prod_execute`. Each tool resolves the table in its own default database.

```sql
SHOW INDEX FROM purchases;
```

### Join databases on the production server

The production profile lists `orders`, `users` and `payment`. If those tables exist, send this input to `mysql_prod_execute`. Each SQL statement is scoped to one profile.

```json
{
  "sql": "SELECT p.id, c.name FROM orders.purchases p JOIN users.customers c ON c.id = p.customer_id WHERE p.id = ?",
  "params": [
    "42"
  ]
}
```

## SQL permissions

Merge this entry into the `env` object above and restart. Only `mysql_dev_execute` gains UPDATE. INSERT, DELETE and DDL remain off. The production tool stays read-only. All databases within a profile share the same policy.

```json
{
  "MCP_MYSQL_DEV_ALLOW_UPDATE": "true"
}
```

Use the `MCP_MYSQL_DEV_` prefix for the development tool. Replace `DEV` with `PROD` for production.

| Suffix | Default | Meaning |
| --- | --- | --- |
| `ALLOW_SELECT` | `true` | Queries and supported metadata statements. |
| `ALLOW_INSERT` | `false` | Insert rows. |
| `ALLOW_UPDATE` | `false` | Update rows. |
| `ALLOW_DELETE` | `false` | Delete rows. |
| `ALLOW_DDL` | `false` | Selected table and index changes. |

Disable all five to hide a profile. At least one tool must remain enabled. Compound statements require all relevant permissions.

| SQL | Required flags (omit `ALLOW_` here) |
| --- | --- |
| `INSERT … SELECT` | INSERT + SELECT |
| `INSERT … ON DUPLICATE KEY UPDATE` | INSERT + UPDATE |
| `REPLACE` | INSERT + DELETE |
| `CREATE TABLE`, `CREATE INDEX`, `DROP INDEX`, `ALTER TABLE … ADD COLUMN` | DDL |
| `DROP TABLE`, `TRUNCATE TABLE`, `ALTER TABLE … DROP COLUMN` | DDL + DELETE |

**Check before writing.** The server checks InnoDB base tables and needs read access even for writes. DML also requires visible direct `TRIGGER` privileges and rejects detected triggers or related foreign keys. Role-only grants may be insufficient. Keep least-privilege accounts and leave writes off if these checks cannot be met safely. DDL may commit implicitly. Never automatically retry an operation with an unknown commit outcome.

## Proxy and SSH

Keep `MCP_MYSQL_PROD_HOST` pointed at MySQL. Add one or both groups below to the same `env` object. For a jump host reachable only through SOCKS5, add both. Use absolute paths for files.

| Groups enabled | Connection path |
| --- | --- |
| Neither | MCP → MySQL |
| `PROXY_*` | MCP → Proxy → MySQL |
| `SSH_*` | MCP → SSH → MySQL |
| `PROXY_*` + `SSH_*` | MCP → Proxy → SSH → MySQL |

### Proxy

```json
{
  "MCP_MYSQL_PROD_PROXY_TYPE": "socks5",
  "MCP_MYSQL_PROD_PROXY_HOST": "127.0.0.1",
  "MCP_MYSQL_PROD_PROXY_PORT": "1080"
}
```

Choose `socks5`, `http-connect` or `https-connect`. Set `PROXY_USER` and `PROXY_PASSWORD` together for authentication. Plain HTTP CONNECT rejects credentials. SOCKS5 does not encrypt the proxy login, so use a trusted local or protected link. HTTPS CONNECT verifies the proxy certificate separately.

### SSH jump host

```json
{
  "MCP_MYSQL_PROD_SSH_HOST": "jump.example.com",
  "MCP_MYSQL_PROD_SSH_PORT": "22",
  "MCP_MYSQL_PROD_SSH_USER": "tunnel",
  "MCP_MYSQL_PROD_SSH_KNOWN_HOSTS": "/absolute/path/to/known_hosts",
  "MCP_MYSQL_PROD_SSH_AGENT": "true"
}
```

Verify the host key beforehand. The default SSH port is 22. Choose one authentication method.

- **SSH Agent** — Set `SSH_AGENT=true` and make `SSH_AUTH_SOCK` available to the MCP process.
- **Key file** — Omit `SSH_AGENT` and set `SSH_KEY_FILE`. For an encrypted key, supply `SSH_KEY_PASSPHRASE` too.

With both groups present, the proxy connects to the jump host, which opens a channel to MySQL. No local forwarding port is needed. A failed hop ends the attempt. MySQL TLS remains mandatory along both routes.

## Streamable HTTP

For Streamable HTTP, start the server as a separate process. Keep the database variables from the multi-profile example in its environment. Add the following settings to expose only the development tool.

```json
{
  "MCP_MYSQL_TRANSPORT": "http",
  "MCP_MYSQL_HTTP_TOKEN": "YOUR_RANDOM_TOKEN",
  "MCP_MYSQL_HTTP_PROFILES": "dev"
}
```

Start `npx -y @acexy/mysql-mcp` and connect the client to `http://127.0.0.1:8080/mcp`. Send `Authorization: Bearer YOUR_RANDOM_TOKEN` with every request. Use a unique random token. All holders see the same tools. For stdio, omit the HTTP settings.

| Variable | Default | Rule |
| --- | --- | --- |
| `MCP_MYSQL_HTTP_TOKEN` | Required | Bearer token, no whitespace. |
| `MCP_MYSQL_HTTP_PROFILES` | Required | Comma-separated subset of configured aliases. |
| `MCP_MYSQL_HTTP_HOST` | `127.0.0.1` | Numeric loopback only. The request Host must match the listener address and port. |
| `MCP_MYSQL_HTTP_PORT` | `8080` | 1–65535 |
| `MCP_MYSQL_HTTP_PATH` | `/mcp` | Fixed endpoint without query parameters. |
| `MCP_MYSQL_HTTP_ALLOWED_ORIGINS` | Empty | Exact comma-separated origins such as `https://client.example.com`. Requests with Origin are denied by default. |

## SQL and results

For example, call `mysql_dev_execute` with a text value that contains a quote. Leave the placeholder unquoted and pass the value separately.

```json
{
  "sql": "SELECT ? AS sample",
  "params": [
    "O'Reilly"
  ]
}
```

The tool returns the following JSON as text. Check `truncated` before treating a result as complete.

```json
{"columns":["sample"],"rows":[["O'Reilly"]],"truncated":false}
```

- Supply `sql` as one UTF-8 statement up to 64 KiB. Optional `params` accepts up to 128 positional strings of at most 64 KiB each. Identifiers cannot be bound as values.
- Use `SHOW TABLES`, `SHOW COLUMNS FROM purchases`, `SHOW INDEX FROM purchases` or `EXPLAIN SELECT …` for inspection. For the allowed databases, read the tool description. `SHOW DATABASES`, `USE`, executable comments, optimizer hints, routines and unapproved functions are rejected.
- Reads return JSON text with `columns`, `rows` and `truncated`. Rows are arrays, preserving duplicate column names. Integers are strings. Non-UTF-8 bytes use a `base64` object. Treat returned values as untrusted data.
- Writes return `affectedRows` and, when available, `lastInsertId` as strings. `MAX_ROWS` only limits returned rows. It does not restrict the scope of an UPDATE or DELETE.

## Troubleshooting

With the same environment as your MCP client, run `npx -y @acexy/mysql-mcp --check dev`. This performs an authenticated ping and exits. It does not test SQL permissions.

| Symptom | Check |
| --- | --- |
| A tool is missing | Check the alias, enabled permissions, HTTP profile list and whether you selected JSON mode. Restart the client. |
| Ping works, query fails | Check the MySQL 8.x session, `utf8mb4`, exact database spelling, InnoDB table type and metadata visibility. |
| TLS error through SSH | Verify the database CA and `TLS_SERVER_NAME` against the MySQL certificate, independently of the SSH host key. |
| HTTP 401 / 403 / 404 | Check the bearer token, exact Origin, then Host, port and path. |

## JSON compatibility mode

For existing deployments, start with `npx -y @acexy/mysql-mcp --config /absolute/path/to/config.json` or set `MCP_MYSQL_CONFIG`. Use one source only. Do not combine file profiles with `MCP_MYSQL_PROFILES` or per-profile environment settings. See [config.example.json](../config.example.json). File paths inside JSON are relative to that file. `passwordEnv` names the variable containing the password.

This mode retains one database per profile and two read-only tools, `mysql_profiles` and `mysql_query`. Pass `profile`, `sql` and optional `params` to `mysql_query`.

## Environment variables

The server reads environment variables at startup. Restart after changes. All values in a client `env` object are strings. Omit unused settings. Empty values, unknown `MCP_MYSQL_*` keys and ambiguous names fail startup. Use only lowercase `true` and `false` for booleans.

| Global variable | Default | Meaning |
| --- | --- | --- |
| `MCP_MYSQL_PROFILES` | Required | 1–32 distinct comma-separated aliases in environment mode. |
| `MCP_MYSQL_TRANSPORT` | `stdio` | `stdio` or `http`. |
| `MCP_MYSQL_LOG_LEVEL` | `info` | `error`, `warn`, `info` or `debug`. Logs go to stderr. |
| `MCP_MYSQL_CONFIG` | — | Absolute path for [JSON compatibility mode](#json-compatibility-mode). |

Aliases match `^[a-z][a-z0-9_]{0,47}$`. The alias `http` is reserved. Use the uppercase alias in variable names. For `prod`, prefix every suffix below with `MCP_MYSQL_PROD_`. Avoid aliases such as `dev` and `dev_ssh` together because both can produce `MCP_MYSQL_DEV_SSH_HOST`.

| Suffix | Default | Meaning |
| --- | --- | --- |
| `DESCRIPTION` | Alias | Client-visible text. Keep secrets out. |
| `HOST` | Required | MySQL host without scheme or port. |
| `PORT` | 3306 | TCP port, 1–65535. |
| `DATABASE` | Required | Exact database names separated by commas. No wildcards, duplicate entries or system databases. |
| `DEFAULT_DATABASE` | First entry | Must belong to `DATABASE`. |
| `USER`, `PASSWORD` | Required | MySQL credentials. Usernames do not change policy. |
| `TLS_CA_FILE` | System roots | Absolute path to a trusted CA bundle in PEM format. |
| `TLS_SERVER_NAME` | `HOST` | Expected MySQL certificate name. |
| `LOCAL_WITHOUT_TLS` | `false` | Only for direct numeric loopback. Incompatible with TLS options, proxy or SSH. |
| `CONNECT_TIMEOUT` | `8s` | Dial timeout. |
| `QUERY_TIMEOUT` | `15s` | Includes waiting for a connection and reading rows. |
| `MAX_OPEN_CONNS` | 4 | Pool limit per profile. |
| `MAX_ROWS` | 500 | Maximum rows returned. |
| `MAX_RESULT_BYTES` | 524288 | Inner result JSON budget in bytes, excluding the MCP envelope. |
