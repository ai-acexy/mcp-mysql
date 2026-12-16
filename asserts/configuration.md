# MySQL MCP configuration

<p align="center"><strong>English</strong> · <a href="configuration.zh-CN.md">简体中文</a></p>

[Project overview](../README.md) · [Quick start](../README.md#quick-start)

Choose [YAML](#yaml) or [environment variables](#multiple-connections-and-databases), then review [tool calls](#tool-calls-and-reload). See also [permissions](#sql-permissions), [proxy and SSH](#proxy-and-ssh), [HTTP](#streamable-http), [SQL](#sql-and-results), [troubleshooting](#troubleshooting) or the [variable reference](#environment-variables).

> **Remote connections**  MySQL TLS defaults to off on every route. Use `tls: true` in YAML or set `MCP_MYSQL_PROD_TLS_ENABLED=true` with the appropriate profile alias. Verification failures never downgrade.

## YAML

Use Node.js 20+ with npm optional dependencies enabled. Run `npx -y @acexy/mysql-mcp --version` to verify the launcher. In the Codex example below, set only one MySQL MCP variable. It overrides all other MCP configuration variables. Use an absolute path to one YAML document up to 1 MiB. Invalid files stop startup. Restrict file access and keep credentials out of version control.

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
  prod:
    host: db.example.com
    database: [orders, users]
    user: report_reader
    password: "YOUR_PROD_PASSWORD"
    tls: true
```

Only `host`, `database`, `user` and `password` are required. Defaults are port 3306, SELECT only, MySQL TLS off and the first database as default. Optional fields include `description`, `port` and `defaultDatabase`. The `permissions` list replaces defaults. Choose from `select`, `insert`, `update`, `delete` and `ddl`. An empty list hides that profile. Keep at least one enabled.

Use 1–32 aliases matching `^[a-z][a-z0-9_]{0,47}$`. Avoid `http` and names that collide with route fields, such as `dev` together with `dev_ssh`. Use absolute paths for certificates, keys and known hosts. Supply literal passwords privately. YAML does not expand environment variables. Treat profile descriptions as client-visible text.

See the [environment and YAML reference](#environment-variables) for all fields. The server checks `MCP_MYSQL_CONFIG_YAML` first. Only an absent variable selects direct environment configuration. There is no file discovery. An empty path, unreadable file, duplicate key or unknown field fails startup without fallback.

For HTTP, add this block alongside the top-level `databases` mapping.

```yaml
transport: http
http:
  token: "YOUR_RANDOM_TOKEN"
  profiles: [dev]
```

All token holders can trigger reload. Restart the MCP server after changing transport or HTTP settings. New aliases outside `http.profiles` remain hidden. Removing an alias still listed there fails validation.

## Tool calls and reload

| Tool | Arguments | When to call |
| --- | --- | --- |
| `list_database_profiles` | `{}` | Check status on first use, after a connection error, after `CONFIGURATION_CHANGED` or when the user requests status. |
| `sql_execute` | Required `profile` and `sql`, plus `revision` for writes and DDL. Optional `params`. | Check the target and permissions, then execute one statement. Use the exact `profiles[].name` and top-level `revision` from the latest successful list or reload. |
| `reload_database` | `{}`, YAML only | On request, reload YAML to add, remove or update profiles and rebuild connections as needed. The caller cannot supply a path, credentials or permissions. |

For example, rename `dev` to `staging` in the YAML above and keep `prod`. The first successful reload can return the following result.

```json
{
  "revision": 2,
  "reloadSupported": true,
  "profiles": [
    {"name": "prod", "available": false, "error": {"layer": "SSH", "code": "SSH_AUTH_FAILED", "message": "SSH authentication failed.", "hint": "Check the SSH username, authorized keys and authentication methods."}, "description": "prod", "databases": ["orders", "users"], "defaultDatabase": "orders", "permissions": ["SELECT"]},
    {"name": "staging", "available": true, "description": "staging", "databases": ["shop_dev"], "defaultDatabase": "shop_dev", "permissions": ["SELECT"]}
  ],
  "added": ["staging"],
  "updated": [],
  "removed": ["dev"],
  "unchanged": ["prod"],
  "connectionVerified": false,
  "nextAction": "Use the returned profiles and revision directly for sql_execute. If the target is missing or unavailable, report it without switching profiles."
}
```

Replace the cached list with `profiles` directly. Each process starts at a random positive revision. The example numbers are illustrative. Every successful reload increments it, even with no changes. Reads may omit `revision` at admission. Writes and DDL require the current revision. New requests use the new configuration immediately after the switch. Reload interrupts calls waiting for a connection. Each statement and any read retry must pass a final revision check before execution. A reload rejects stale calls with `CONFIGURATION_CHANGED`. Statements past this check may finish under their original permissions. Invalid configuration or authorization settings leave the previous configuration active. Reload returns without waiting for old pools to drain. If the response times out or is lost, call `list_database_profiles` to confirm the active revision before continuing.

Tool registration does not require database connectivity. Reuse the latest list and revision across statements and known profiles. Syntax errors and permission denials do not require another list call.

Each pool caches successful and failed health checks for 30 seconds. Concurrent list calls share a pending probe. Expiry does not trigger a list call. Listing probes uncached visible profiles in parallel using each profile’s `connectTimeout` when no connection is idle, or three seconds when an idle connection exists. Ordinary lists give all probes a shared three-second deadline. Unfinished probes return `PROBE_TIMEOUT` with unknown status and do not cache the timeout. Reload keeps the individual probe deadlines. Successful SQL refreshes health. Connection failures invalidate it. A reload always probes visible pools again. A profile with no usable pool or a failed ping returns `available: false` and a sanitized `error`. Other profiles stay usable. Reload sets `connectionVerified` to true only if all visible profiles pass. When `status` is `unknown`, `available: false` means the check was inconclusive. Check again later. A ping checks connectivity at that moment, without testing SQL permissions.

A valid reload takes effect even if all profiles are unavailable. No failed profile falls back to previous credentials. After an outage, allow up to 30 seconds for a cached failure to expire before checking status again. For a pool setup error, correct the files or credentials and reload YAML or restart the server.

## Multiple connections and databases

A server supports **1–32 connection profiles**. Each profile has its own host, account, route and permissions. The database list within a profile has no separate count limit in the server configuration.

- `MCP_MYSQL_PROFILES` lists the available profiles. For example, `dev,test,prod,reports` defines four profiles.
- `MCP_MYSQL_PROD_DATABASE` lists the databases accessible through `prod` on one instance. The first is the default unless you set `MCP_MYSQL_PROD_DEFAULT_DATABASE`.

For direct environment configuration, remove `MCP_MYSQL_CONFIG_YAML` and use the following `env` object. Keep only the aliases you need and remove the variables for unused profiles. All profiles start read-only.

```json
{
  "MCP_MYSQL_PROFILES": "dev,test,prod,reports",
  "MCP_MYSQL_DEV_HOST": "127.0.0.1",
  "MCP_MYSQL_DEV_DATABASE": "shop_dev",
  "MCP_MYSQL_DEV_USER": "shop_reader",
  "MCP_MYSQL_DEV_PASSWORD": "YOUR_DEV_PASSWORD",
  "MCP_MYSQL_DEV_DESCRIPTION": "Local development",
  "MCP_MYSQL_TEST_HOST": "test.example.com",
  "MCP_MYSQL_TEST_TLS_ENABLED": "true",
  "MCP_MYSQL_TEST_DATABASE": "shop_test",
  "MCP_MYSQL_TEST_USER": "test_reader",
  "MCP_MYSQL_TEST_PASSWORD": "YOUR_TEST_PASSWORD",
  "MCP_MYSQL_PROD_HOST": "db.example.com",
  "MCP_MYSQL_PROD_TLS_ENABLED": "true",
  "MCP_MYSQL_PROD_DATABASE": "orders,users,payment",
  "MCP_MYSQL_PROD_USER": "report_reader",
  "MCP_MYSQL_PROD_PASSWORD": "YOUR_PROD_PASSWORD",
  "MCP_MYSQL_PROD_DESCRIPTION": "Read-only order reports",
  "MCP_MYSQL_REPORTS_HOST": "reports.example.com",
  "MCP_MYSQL_REPORTS_TLS_ENABLED": "true",
  "MCP_MYSQL_REPORTS_DATABASE": "analytics,metrics",
  "MCP_MYSQL_REPORTS_USER": "analytics_reader",
  "MCP_MYSQL_REPORTS_PASSWORD": "YOUR_REPORTS_PASSWORD"
}
```

| Profile | Default database | Accessible databases |
| --- | --- | --- |
| `dev` | `shop_dev` | `shop_dev` |
| `test` | `shop_test` | `shop_test` |
| `prod` | `orders` | `orders`, `users`, `payment` |
| `reports` | `analytics` | `analytics`, `metrics` |

In the production profile, `FROM purchases` resolves to `orders.purchases`. You can join `users.customers` in the same statement. A reference to `shop_dev` is denied even though a separate profile can access it. Use separate profiles on the same host if databases need different permissions.

### Compare schemas across environments

Assume development and production each have a `purchases` table. Ask the assistant to run the same statement once with `dev` and once with `prod`. Each profile resolves the table in its own default database.

```sql
SHOW INDEX FROM purchases;
SHOW CREATE TABLE purchases;
```

### Join databases on the production server

The production profile lists `orders`, `users` and `payment`. If those tables exist, send this input to `sql_execute`. Each SQL statement is scoped to one profile.

```json
{
  "profile": "prod",
  "sql": "SELECT p.id, c.name FROM orders.purchases p JOIN users.customers c ON c.id = p.customer_id WHERE p.id = ?",
  "params": [
    "42"
  ]
}
```

## SQL permissions

> Version `0.1.4` adds support for `JSON_TABLE`, `RENAME TABLE`, foreign key definitions, partitioned table creation, `CREATE TABLE … LIKE` and `CREATE TABLE … SELECT`.

Merge this entry into the `env` object above and restart. Only `dev` gains UPDATE. INSERT, DELETE and DDL remain off. The production profile stays read-only. All databases within a profile share the same policy.

```json
{
  "MCP_MYSQL_DEV_ALLOW_UPDATE": "true"
}
```

Use the `MCP_MYSQL_DEV_` prefix for the development profile. Replace `DEV` with `PROD` for production.

In YAML, set `permissions: [select, update]` under `dev`. See the [environment and YAML reference](#environment-variables).

Disable all five to hide a profile. At least one profile must remain enabled. Compound statements require all relevant permissions. A subquery in a write also requires SELECT.

| SQL | Required flags (omit `ALLOW_` here) |
| --- | --- |
| `SELECT`, supported `SHOW`, `DESCRIBE` and `EXPLAIN SELECT` | SELECT |
| `INSERT … VALUES` | INSERT |
| Single-table `UPDATE t …` / `DELETE FROM t …` | UPDATE or DELETE |
| Multi-table `UPDATE` / `DELETE`, including `DELETE x FROM t AS x …` | UPDATE or DELETE, plus SELECT |
| `INSERT … SELECT` | INSERT + SELECT |
| `INSERT … ON DUPLICATE KEY UPDATE` | INSERT + UPDATE |
| `REPLACE` | INSERT + DELETE, plus SELECT for `REPLACE … SELECT` |
| `CREATE TABLE … LIKE` | DDL + SELECT |
| `CREATE TABLE … SELECT` | DDL + INSERT + SELECT, plus DELETE for `REPLACE` |
| `RENAME TABLE`, foreign key definitions, partitioning in `CREATE TABLE` | DDL |
| Create an ordinary table, add a column, rename a column, set or drop a default, change a check constraint | DDL |
| Create, drop or rename an index, including `ALTER TABLE … ADD INDEX` and `ADD UNIQUE KEY` | DDL |
| Set ordinary table options such as `AUTO_INCREMENT`, `ROW_FORMAT`, `COMMENT` or the default character set | DDL |
| `DROP TABLE`, `TRUNCATE TABLE`, `ALTER TABLE … DROP COLUMN` | DDL + DELETE |
| `ALTER TABLE` with `MODIFY COLUMN`, `CHANGE COLUMN`, `CONVERT TO CHARACTER SET` or `ENGINE` | DDL + DELETE |

MCP checks every clause of a combined `ALTER TABLE`. Column redefinition and data conversion can change existing values, so they require DELETE even when a particular change would preserve the data. Use `RENAME COLUMN` for a name-only change.

For example, each of these statements requires DDL and the current revision. Submit them separately.

```sql
CREATE TABLE items (id BIGINT AUTO_INCREMENT PRIMARY KEY, label VARCHAR(100))
  ENGINE=InnoDB AUTO_INCREMENT=100000000 ROW_FORMAT=DYNAMIC;
ALTER TABLE items ADD INDEX idx_label (label);
```

All source and destination databases must belong to the selected profile, including every rename pair and every referenced table in a foreign key. Explicit engine choices are limited to InnoDB, MyISAM, MEMORY, CSV and ARCHIVE. External connections, directory options, temporary tables and partition changes in `ALTER TABLE` remain restricted. Use `RENAME TABLE` for table renames. MCP rejects statements when it cannot establish the required permissions. Check the returned `hint` for the affected operation or option.

`JSON_TABLE` can read a bound document or a column from an authorized source. For example, bind the string `[1,2]` to the single placeholder in this query.

```sql
SELECT j.v FROM JSON_TABLE(?, '$[*]' COLUMNS (v INT PATH '$')) AS j;
```

MCP rejects unknown session SQL modes. It accounts for `ANSI_QUOTES` and `NO_BACKSLASH_ESCAPES` when parsing. It sends the original SQL and bound values to MySQL. Statements using `||` under `PIPES_AS_CONCAT` or `NOT` under `HIGH_NOT_PRECEDENCE` are rejected because the parser interprets those operators differently.

**Access scope** — MCP checks direct database references, operation permissions and parameter counts locally. Tables and views in allowed databases are eligible without per-table metadata queries. Definer views may read other databases. MySQL handles triggers, cascading foreign keys and storage engine behavior. Review object definitions and use least-privilege accounts. Each physical connection checks its session and enables autocommit if needed before its first statement. Nontransactional writes can partially succeed. Never automatically retry an uncertain write.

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
  "MCP_MYSQL_PROD_SSH_USER": "tunnel",
  "MCP_MYSQL_PROD_SSH_KNOWN_HOSTS": "/absolute/path/to/known_hosts",
  "MCP_MYSQL_PROD_SSH_AGENT": "true"
}
```

Omitting `ssh.knownHosts` (environment suffix `SSH_KNOWN_HOSTS`) accepts any host key without reading or updating the system known_hosts file. This allows an impostor to pose as the jump host. For production, supply an absolute path to a file containing the verified host key. A missing file, unknown host or mismatched key fails without fallback. The default SSH port is 22. Choose one authentication method.

- **SSH Agent** — Set `SSH_AGENT=true` and make `SSH_AUTH_SOCK` available to the MCP process.
- **Key file** — Omit `SSH_AGENT` and set `SSH_KEY_FILE`. For an encrypted key, supply `SSH_KEY_PASSPHRASE` too.

With both groups present, the proxy connects to the jump host, which opens a channel to MySQL. No local forwarding port is needed. A failed hop ends the attempt. MySQL TLS defaults to off. HTTPS proxy verification is independent of optional SSH host verification. The last hop may be unencrypted.

## Streamable HTTP

For Streamable HTTP, start the server as a separate process. Keep the database variables from the multi-profile example in its environment. Add the following settings to expose only the development profile.

```json
{
  "MCP_MYSQL_TRANSPORT": "http",
  "MCP_MYSQL_HTTP_TOKEN": "YOUR_RANDOM_TOKEN",
  "MCP_MYSQL_HTTP_PROFILES": "dev"
}
```

Run `npx -y @acexy/mysql-mcp` with the server configuration and connect the client to `http://127.0.0.1:8080/mcp`. Send `Authorization: Bearer YOUR_RANDOM_TOKEN` with every request. Use a unique random token. All holders see the same tools. For stdio, omit the HTTP settings.

See [HTTP settings](#http) for binding, path and origin restrictions.

## Schema inspection

Profiles with `SELECT` permission can inspect the following `information_schema` tables without adding a system database to the configuration. Query one table at a time. For example, pass this statement and `params: ["purchases"]` to `sql_execute`.

```sql
SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_COMMENT
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
ORDER BY ORDINAL_POSITION
```

| Metadata table | Required filters |
| --- | --- |
| `SCHEMATA` | `SCHEMA_NAME` |
| `TABLES`, `COLUMNS`, `STATISTICS`, `TABLE_CONSTRAINTS`, `PARTITIONS` | `TABLE_SCHEMA` |
| `CHECK_CONSTRAINTS` | `CONSTRAINT_SCHEMA` |
| `KEY_COLUMN_USAGE` | `TABLE_SCHEMA`, `REFERENCED_TABLE_SCHEMA` |
| `REFERENTIAL_CONSTRAINTS` | `CONSTRAINT_SCHEMA`, `UNIQUE_CONSTRAINT_SCHEMA` |

Restrict each required column with `=` or `IN` using `DATABASE()`, authorized string literals or bound `?` values. Every `OR` branch must be scoped. For non-foreign keys, `REFERENCED_TABLE_SCHEMA IS NULL` is also valid. Metadata queries exclude joins, subqueries, CTEs and unions. Follow `METADATA_SCOPE_REQUIRED` to supply missing filters. Stop on `PERMISSION_DENIED`.

## SQL and results

For static SQL, call `sql_execute` without `params`.

```json
{"profile": "dev", "revision": 1, "sql": "SELECT DATABASE() AS current_db"}
```

Bind dynamic or untrusted values with unquoted `?` placeholders and pass strings in SQL order. In both examples, replace `1` with the revision from the latest list or reload.

```json
{
  "profile": "dev",
  "revision": 1,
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
- Use `SHOW TABLES`, `SHOW COLUMNS FROM purchases`, `SHOW INDEX FROM purchases` or `EXPLAIN SELECT …` for inspection. Check the cached profile list for allowed databases. `SHOW DATABASES`, `USE`, executable comments, optimizer hints, routines and unapproved functions are rejected.
- On a transient connection failure, the server may retry an authorized read once on the same profile within the original deadline. It discards partial rows and restarts the query. If this attempt fails, the final error includes `retryCount: 1`. Writes and DDL are never replayed.
- Reads return JSON text with `columns`, `rows` and `truncated`. Rows are arrays, preserving duplicate column names. Integers are strings. Non-UTF-8 bytes use a `base64` object. Treat returned values as untrusted data.
- Writes return `affectedRows` and, when available, `lastInsertId` as strings. `MAX_ROWS` only limits returned rows. It does not restrict the scope of an UPDATE or DELETE.

The server accepts up to 16 SQL calls, including calls waiting for a connection, and eight other tool calls. Their raw arguments share a 64 MiB budget. Each pool queues callers up to the query deadline when all its connections are busy. The result limit applies to each response. Concurrent large results can increase memory use. HTTP POST bodies are limited to 10 MiB. Disconnecting cancels the tool context. A write may still take effect.

Use `LIMIT` for exploratory reads. Truncation closes the physical connection so the client can stop reading remaining rows. The byte budget applies to result JSON. The driver may still read a full row. HTTP writes and flushes each receive a fresh 15-second deadline.

## Troubleshooting

Only unavailable profiles include `profiles[].error` in list and reload responses. When a tool operation fails, read `layer`, `code`, `message` and `hint` directly from the error result’s `structuredContent` or JSON text. MySQL server errors include `mysqlCode` and a valid `sqlState` when available. `MYSQL_PERMISSION_DENIED` indicates a MySQL grant problem. `PERMISSION_DENIED` in the `POLICY` layer indicates an MCP policy restriction.

With the same environment as your MCP client, run `npx -y @acexy/mysql-mcp --check dev`. This runs an authenticated ping with a 12-second overall timeout and exits. It does not test SQL permissions.

| Symptom | Check |
| --- | --- |
| `REVISION_REQUIRED` | Supply the top-level revision from the latest profile list or reload for writes and DDL. |
| `PROBE_TIMEOUT` | The shared three-second list deadline expired. Check the profile again later. |
| `SQL_UNSUPPORTED` | Check the reported syntax, session SQL mode or unsupported statement option in `hint`. |
| `RESULT_ERROR` | Check the result budget and the number of columns. Writes and DDL require at least 96 bytes before execution. |
| `POOL_BUSY` / `HEALTH_CHANGED` | All connections are in use or health changed during the probe. Health is unknown. The probe returns available=false with an error and does not cache a failure. Check again later. |
| `PROXY` | Check proxy reachability, authentication, HTTPS certificates or CONNECT policy. |
| `SSH` | Use the code to check jump host access, host keys, private keys, authentication or forwarding permissions. |
| `MYSQL` | Check the MySQL listener, authentication, TLS, database name and account grants. |
| `TRANSPORT` | The failed hop is unknown. Check the entire connection path. |
| `QUERY_TIMEOUT` | Inspect query cost and lock waits. |
| `INVALID_PARAMS` | Check parameter count, order and size. Quoted or commented question marks do not count. |
| `outcomeUnknown: true` / `OUTCOME_UNKNOWN` | Verify the write outcome before any retry. Server errors such as duplicate keys may follow partial writes. |
| `SERVER_BUSY` | Call or argument limits exceeded. Wait for active calls to finish. A timeout waiting for a full connection pool returns `POOL_BUSY`. |
| HTTP 429 | Up to 32 authenticated requests can run concurrently. Respect Retry-After. |
| `CONFIGURATION_CHANGED` | List profiles again and confirm the target. Never automatically retry a write with an unknown outcome. |
| `PERMISSION_DENIED` | Stop. Check the MCP profile, database scope and allowed operations. |
| `RELOAD_BUSY` / `RELOAD_FAILED` | Check for another reload, two batches of draining pools or invalid configuration. Check the cause and active revision. |
| `RESTART_REQUIRED` | Restart the server after changing transport or HTTP settings. |
| MySQL 1045 / 3159 | Check authentication and allowed hosts for 1045. Check secure transport requirements for 3159. |
| A profile is missing | Check the active configuration, permissions and HTTP profile list. Reload YAML or restart after environment changes. |
| Ping works, query fails | Check the MySQL 8.x session, `utf8mb4`, exact database spelling, object existence and MySQL grants. |
| TLS error through SSH | Verify the database CA and `TLS_SERVER_NAME` against the MySQL certificate, independently of the SSH host key. |
| HTTP 401 / 403 / 404 | Check the bearer token, exact Origin, then Host, port and path. |

## Environment variables

For direct environment configuration, omit `MCP_MYSQL_CONFIG_YAML`. The server reads variables at startup. Restart after changes. All values in a client `env` object are strings. Omit unused settings. Empty values, unknown `MCP_MYSQL_*` keys and ambiguous names fail startup. Use only lowercase `true` and `false` for booleans.

Use comma-separated lists in environment variables and sequences in YAML. Use absolute file paths, ports from 1 to 65535, positive integer limits and positive Go durations such as `500ms` or `15s`. Omit optional settings marked — when unused.

| Variable | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `MCP_MYSQL_CONFIG_YAML` | — | — | Absolute path to the only configuration file. |
| `MCP_MYSQL_TRANSPORT` | `transport` | `stdio` | Select stdio or Streamable HTTP (`http`). |
| `MCP_MYSQL_PROFILES` | `databases` | Required | 1–32 distinct aliases. Use mapping keys in YAML. |

### HTTP

Only for `transport: http`. Omit the entire group for stdio.

| Variable | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `MCP_MYSQL_HTTP_TOKEN` | `http.token` | Required | Bearer token without whitespace. |
| `MCP_MYSQL_HTTP_PROFILES` | `http.profiles` | Required | List of aliases visible to token holders. |
| `MCP_MYSQL_HTTP_HOST` | `http.host` | `127.0.0.1` | Numeric loopback only. Request Host must match the listener and port. |
| `MCP_MYSQL_HTTP_PORT` | `http.port` | `8080` | Listener port. |
| `MCP_MYSQL_HTTP_PATH` | `http.path` | `/mcp` | Absolute endpoint path without query or fragment. |
| `MCP_MYSQL_HTTP_ALLOWED_ORIGINS` | `http.allowedOrigins` | — | Exact origins such as `https://client.example.com`. Requests with Origin are denied by default. |

Use uppercase aliases in variable names. For `prod`, prefix each suffix below with `MCP_MYSQL_PROD_`. Profiles do not inherit settings from each other. YAML paths are relative to `databases.prod`. For example, `limits.maxRows` means `maxRows` nested under `limits`.

### MySQL

Database names are case-sensitive and limited to 64 characters. Exclude duplicates, wildcards and system databases (`mysql`, `sys`, `information_schema`, `performance_schema`). A custom CA or server name enables TLS. Explicit `false` with either option fails validation.

| Suffix | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `HOST` | `host` | Required | MySQL host without scheme or port. |
| `PORT` | `port` | `3306` | MySQL port. |
| `USER` | `user` | Required | MySQL username. |
| `PASSWORD` | `password` | Required | MySQL password. |
| `DATABASE` | `database` | Required | Exact names. YAML accepts one name or a list. |
| `DEFAULT_DATABASE` | `defaultDatabase` | First entry | Must be one of the allowed names. |
| `DESCRIPTION` | `description` | Alias | Visible to clients. Keep secrets out. |
| `TLS_ENABLED` | `tls` | `false` | Use `tls: true` or `tls.enabled` in a mapping to enable verified MySQL TLS. |
| `TLS_CA_FILE` | `tls.caFile` | System roots | PEM trust bundle replacing system roots. |
| `TLS_SERVER_NAME` | `tls.serverName` | `HOST` | Expected name on the MySQL certificate. |

### Permissions

Environment flags are independent. A YAML list replaces the defaults. To keep reads when enabling updates, use `permissions: [select, update]`.

| Suffix | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `ALLOW_SELECT` | `permissions: [select]` | `true` | Queries and supported metadata statements. |
| `ALLOW_INSERT` | `permissions: [insert]` | `false` | Insert rows. |
| `ALLOW_UPDATE` | `permissions: [update]` | `false` | Update rows. |
| `ALLOW_DELETE` | `permissions: [delete]` | `false` | Delete rows. |
| `ALLOW_DDL` | `permissions: [ddl]` | `false` | Supported table and index changes. |

### Limits

| Suffix | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `CONNECT_TIMEOUT` | `limits.connectTimeout` | `8s` | Dial timeout. Maximum 2m. |
| `QUERY_TIMEOUT` | `limits.queryTimeout` | `15s` | Includes waiting for a connection and reading results. Maximum 30m. |
| `MAX_OPEN_CONNS` | `limits.maxOpenConns` | `4` | Maximum open connections per pool. Maximum 128. |
| `MAX_ROWS` | `limits.maxRows` | `500` | Maximum returned rows. Maximum 100000. |
| `MAX_RESULT_BYTES` | `limits.maxResultBytes` | `524288` | Result JSON byte budget excluding the MCP envelope. Maximum 33554432 (32 MiB). Writes and DDL require at least 96 bytes. |

Idle connections receive no periodic MySQL pings. The pool keeps up to two idle connections per profile, with a two-minute idle limit and a 15-minute lifetime. If a proxy or jump host closes an idle connection, the next request may need to reconnect. Only eligible reads can be retried once.

### Proxy settings

Omit this group for connections without a proxy.

| Suffix | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `PROXY_TYPE` | `proxy.type` | Required | `socks5`, `http-connect` or `https-connect`. |
| `PROXY_HOST` | `proxy.host` | Required | Proxy host. |
| `PROXY_PORT` | `proxy.port` | Required | Proxy port. |
| `PROXY_USER` | `proxy.user` | — | Supply with password. Forbidden for `http-connect`. |
| `PROXY_PASSWORD` | `proxy.password` | — | Supply with username. |

### SSH

Omit this group for connections without SSH.

| Suffix | YAML | Default | Meaning |
| --- | --- | --- | --- |
| `SSH_HOST` | `ssh.host` | Required | Jump host. |
| `SSH_PORT` | `ssh.port` | `22` | Jump host port. |
| `SSH_USER` | `ssh.user` | Required | SSH login name. |
| `SSH_KNOWN_HOSTS` | `ssh.knownHosts` | — | Absolute path to the host verification file. Omission disables host verification. |
| `SSH_AGENT` | `ssh.agent` | `false` | Use the agent at `SSH_AUTH_SOCK` instead of a key file. |
| `SSH_KEY_FILE` | `ssh.keyFile` | — | Required unless using SSH Agent. |
| `SSH_KEY_PASSPHRASE` | `ssh.keyPassphrase` | — | Only for an encrypted key file. |
