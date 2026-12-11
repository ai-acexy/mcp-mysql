# mcp-mysql
MCP for MySQL.

A local, read-only MySQL MCP server with per-profile connection routing.
The core is a Go executable. The npm package is a small launcher, not a database client written in JavaScript.

Status: unpublished starter. Do not use with production credentials until the
connection and SQL test matrix in RELEASE.md passes for your environment.

## Proposed use after publication

    npx -y @acexy/mysql-mcp@0.1.0 --version
    npx -y @acexy/mysql-mcp@0.1.0 --config /absolute/path/to/mysql-mcp.json

MCP clients should run the second command through stdio, not through an HTTP endpoint.
Use a dedicated MySQL account granted only the tables or views the model may read.
A separate account per profile is recommended. The configured passwords come from
environment variables; no credentials should be put in this repository.

Goals for 0.1:
- local stdio with pre-configured target aliases and independent pools;
- direct, SOCKS5 / HTTP CONNECT, SSH, and proxy to SSH;
- a single original MySQL statement, bound values, finite time and output;
- verified MySQL TLS by default and verified SSH host keys;
- no public HTTP listener, no write/admin tool, no shell execution from SQL.

See RELEASE.md for npm layout, dry-run checks, and acceptance criteria.

## Configuration

Copy `config.example.json` to a file you control. Remove example profiles you
are not using. Set each configured `passwordEnv` in the MCP client environment.
Use a configuration path the client can access. Do not put live values in sample
configurations, commit them, pass them on the command line, or expose this MCP
process to untrusted clients.

| Route | Profile fields | Path |
| --- | --- | --- |
| Direct | neither `proxy` nor `ssh` | MCP → MySQL |
| Proxy | `proxy` only | MCP → proxy → MySQL |
| SSH | `ssh` only | MCP → SSH jump → MySQL |
| Proxy then SSH | both | MCP → proxy → SSH jump → MySQL |

Proxy types: `socks5`, `http-connect`, `https-connect`. No implicit fallback
and no automatic use of system proxy settings. For SOCKS5 authentication, the
proxy leg does not itself provide encryption: use a trusted local proxy or a
protected link. Authenticated HTTP CONNECT requires `https-connect`. SSH
accepts `agent: true` or an explicit `keyFile`; it does not auto-load
`~/.ssh/config`. Verify the jump host with a trusted `knownHosts` file.
SSH does not replace MySQL TLS: MySQL TLS verifies against system roots or the
configured `caFile`; `tlsServerName` overrides the expected certificate
hostname only when explicitly needed. TLS off is allowed only for direct
numeric loopback. Relative file paths are relative to the config.

The `mysql_profiles` tool lists aliases. `mysql_query` takes `profile`, `sql`
and optional `params` (a list of strings for positional placeholders). One
statement only. It does not rewrite SQL text; the policy is conservative and
does not implement the mysql client command language. `DELIMITER`, `\G`,
version-executable comments and optimizer hints are not supported in this
prototype. Supported examples: `SHOW TABLE STATUS`, `SELECT`, `SELECT` CTEs,
`DESCRIBE` and `EXPLAIN FORMAT=JSON SELECT ...`. Rows are arrays so duplicate
column names are retained; integer values and DECIMAL text preserve precision.
Query context is limited to 15 seconds and output is capped at 500 rows and
approximately 512 KiB of encoded rows.

Application checks are not authorization. Use least-privilege MySQL grants
and expose model-approved columns through views when appropriate. The account
must not have write, routine execution, FILE, PROCESS or administration grants.
A read-only transaction is defense in depth, not a substitute for grants.
Run `--config /path/to/config.json --check local` to diagnose the connection
without starting the stdio session.
