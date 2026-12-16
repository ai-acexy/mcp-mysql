# MySQL MCP 配置指南

<p align="center"><a href="configuration.md">English</a> · <strong>简体中文</strong></p>

[返回项目首页](../README_zh.md) · [快速开始](../README_zh.md#快速开始)

先选择 [YAML](#yaml) 或[环境变量](#多连接与跨库联查)，再查看[工具调用与热重载](#工具调用与热重载)。已有可用连接，可以直接查看[写入权限](#写入权限与结构变更)、[代理与 SSH](#代理与跳板机)、[HTTP](#本地服务与令牌认证)、[SQL](#查询语句与返回结果)、[常见问题](#常见问题)或[环境变量速查](#环境变量与默认值)。

> **远程连接**　所有连接路径默认关闭 MySQL TLS。建议在 YAML 设置 `tls: true`，或按连接别名设置 `MCP_MYSQL_PROD_TLS_ENABLED=true`。证书校验失败时不会降级。

## YAML

使用 Node.js 20 或更高版本并启用 npm 可选依赖。运行 `npx -y @acexy/mysql-mcp --version` 验证安装。下面的 Codex 示例只需一个 MySQL MCP 配置变量。服务端忽略其他 MCP 配置变量。路径必须是绝对路径，文件限单个 YAML 文档、最大 1 MiB。文件无效则启动失败。限制文件读写权限，不要提交凭据。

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

最少指定 `host`、`database`、`user` 和 `password`。默认端口 3306、只读、MySQL TLS 关闭，默认库取首项。可设置 `description`、`port`、`defaultDatabase`。`permissions` 替换默认权限，可选 `select`、`insert`、`update`、`delete`、`ddl`。空列表隐藏该连接，至少保留一个可用连接。

允许 1 至 32 个别名，格式为 `^[a-z][a-z0-9_]{0,47}$`。避开保留名 `http` 和可能与路由字段冲突的组合，例如 `dev` 与 `dev_ssh`。证书、密钥和主机校验文件使用绝对路径。密码直接写入私有文件，YAML 不展开环境变量。连接描述对客户端可见。

完整参数见[环境变量与 YAML 字段对照](#环境变量与默认值)。启动时先检查 `MCP_MYSQL_CONFIG_YAML`。仅在未设置时读取环境直配，不自动查找文件。路径为空、文件不可读、存在重复键或未知字段都会报错，不回退到环境直配。

使用 HTTP 时，在文件顶层与 `databases` 并列添加以下配置。

```yaml
transport: http
http:
  token: "YOUR_RANDOM_TOKEN"
  profiles: [dev]
```

所有令牌持有者都能触发重载。变更传输方式或 HTTP 设置需重启 MCP 服务。新增连接不在 `http.profiles` 中时仍不可见。删除仍在该列表中的别名会导致重载失败。

## 工具调用与热重载

| 工具 | 参数 | 调用时机 |
| --- | --- | --- |
| `list_database_profiles` | `{}` | 首次使用、连接异常、收到 `CONFIGURATION_CHANGED` 或用户要求查看状态时列举 |
| `sql_execute` | 必填 `profile`、`sql`，写入和 DDL 另需 `revision`，`params` 可选 | 检查目标库和权限后执行一条语句。使用最近一次成功列举或重载返回的 `profiles[].name` 原值及顶层 `revision` |
| `reload_database` | `{}`，仅 YAML | 按用户要求热加载 YAML，可新增、移除或更新连接配置，按需重建连接池。不能传入文件名、凭据或权限 |

例如，将 YAML 中的 `dev` 改为 `staging`，保留 `prod`，首次成功重载可返回以下内容。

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

直接用 `profiles` 替换旧列表，无需再次列举。进程启动时随机生成正整数 `revision`，示例数值仅供说明，每次成功重载都会递增，即使内容未变。写入和 DDL 必须使用最新版本号。查询可省略入参版本。切换后新请求立即使用新配置，等待连接的旧请求会被唤醒并返回 `CONFIGURATION_CHANGED`。执行和重试前均复核版本。已通过最终校验的语句可以按原权限完成，旧池在后台排空并关闭。配置格式或授权校验失败时保留原配置。若重载调用超时或响应丢失，先调用 `list_database_profiles` 确认当前版本。

工具注册不要求数据库在线。同一会话连续执行 SQL 或切换已知连接时，复用最近一次列举或重载返回的列表和版本。语法错误和权限拒绝无需重新列举。

每个连接池独立缓存探测结果 30 秒，包括成功和失败。并发列举共享正在进行的探测。缓存到期无需主动列举。列举只对没有有效缓存的可见连接池并行执行 Ping，无空闲连接时使用各自的 `connectTimeout`，有空闲连接时限时 3 秒。普通列举的所有探测共享 3 秒总预算。未完成的探测返回 `PROBE_TIMEOUT` 和未知状态，本次超时不写入缓存。重载保留各池独立时限。SQL 执行成功会刷新状态，连接异常会使缓存失效。重载会强制重新探测所有可见连接池。连接池初始化或探测失败的连接返回 `available: false` 和脱敏的 `error`，其他连接仍可使用。仅当所有可见连接探测成功时，重载结果中的 `connectionVerified` 才为真。若 `status` 为 `unknown`，则 `available: false` 表示暂时无法确认，请稍后重查。Ping 只反映当前连通性，不能证明 SQL 权限。

即使所有连接都不可用，有效配置也会在重载后生效，不会回退到旧凭据。网络恢复后，失败状态最多可能保留 30 秒，可等缓存过期后再查看状态。建池失败时，请修正文件或凭据，再重载 YAML 或重启服务。

## 多连接与跨库联查

每个服务支持 **1–32 份连接配置**。每份配置有独立的主机、账号、网络路径和权限。单份配置内的授权库列表没有单独的数量上限。

- `MCP_MYSQL_PROFILES` 决定可用连接。例如 `dev,test,prod,reports` 对应开发、测试、生产和报表四个环境。
- `MCP_MYSQL_PROD_DATABASE` 决定生产连接能访问同一实例上的哪些库。默认使用列表中的第一个库，也可以用 `MCP_MYSQL_PROD_DEFAULT_DATABASE` 指定列表中的其他库。

环境直配时移除 `MCP_MYSQL_CONFIG_YAML`，使用下方 `env` 对象。按需保留别名，并删除未使用别名对应的整组变量。所有连接默认只读。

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

| 连接 | 默认库 | 授权库 |
| --- | --- | --- |
| `dev` | `shop_dev` | `shop_dev` |
| `test` | `shop_test` | `shop_test` |
| `prod` | `orders` | `orders`, `users`, `payment` |
| `reports` | `analytics` | `analytics`, `metrics` |

在生产连接中，`FROM purchases` 指向 `orders.purchases`，同一条 SQL 还可以关联 `users.customers`。即使开发连接能访问 `shop_dev`，生产连接也不能引用它。同一实例上的不同库如果需要不同权限，请拆成独立连接。

### 对比不同环境的表结构

假设开发库和生产库都有 `purchases` 表。让 AI 分别通过 `dev` 和 `prod` 执行下面的语句，就能对比各环境的索引。每次查询都使用对应连接的默认库。

```sql
SHOW INDEX FROM purchases;
SHOW CREATE TABLE purchases;
```

### 在生产实例内跨库联查

生产连接授权了 `orders`、`users` 和 `payment`。假设存在下方示例表，可将这段输入交给 `sql_execute`。一条 SQL 只能使用当前连接的授权范围。

```json
{
  "profile": "prod",
  "sql": "SELECT p.id, c.name FROM orders.purchases p JOIN users.customers c ON c.id = p.customer_id WHERE p.id = ?",
  "params": [
    "42"
  ]
}
```

## 写入权限与结构变更

> `0.1.4` 版新增对 `JSON_TABLE`、`RENAME TABLE`、外键定义、创建分区表、`CREATE TABLE … LIKE` 和 `CREATE TABLE … SELECT` 的支持。

将以下配置加入 `env` 对象并重启。只有 `dev` 会增加 UPDATE 权限，新增、删除和 DDL 仍然关闭。生产连接保持只读。同一连接下的所有库共享一组权限。

```json
{
  "MCP_MYSQL_DEV_ALLOW_UPDATE": "true"
}
```

开发库使用 `MCP_MYSQL_DEV_` 前缀，生产库将其中的 `DEV` 换成 `PROD`。

YAML 可在 `dev` 下写 `permissions: [select, update]`。详见[环境变量与 YAML 字段对照](#环境变量与默认值)。

五项都关闭时，该连接不显示。至少需要保留一个可用连接。组合语句需要同时满足相关权限。写入中包含子查询时还需 SELECT。

| SQL | 所需权限（省略 `ALLOW_` 前缀） |
| --- | --- |
| `SELECT`、支持的 `SHOW`、`DESCRIBE` 和 `EXPLAIN SELECT` | SELECT |
| `INSERT … VALUES` | INSERT |
| 单表 `UPDATE t …` / `DELETE FROM t …` | 对应的 UPDATE 或 DELETE |
| 多表 `UPDATE` / `DELETE` 语法，包括 `DELETE x FROM t AS x …` | 对应的 UPDATE 或 DELETE 加 SELECT |
| `INSERT … SELECT` | INSERT + SELECT |
| `INSERT … ON DUPLICATE KEY UPDATE` | INSERT + UPDATE |
| `REPLACE` | INSERT + DELETE，`REPLACE … SELECT` 还需 SELECT |
| `CREATE TABLE … LIKE` | DDL + SELECT |
| `CREATE TABLE … SELECT` | DDL + INSERT + SELECT，使用 `REPLACE` 时还需 DELETE |
| `RENAME TABLE`、定义外键、在 `CREATE TABLE` 中定义分区 | DDL |
| 创建普通表、添加列、重命名列、设置或删除默认值、变更检查约束 | DDL |
| 创建、删除或重命名索引，包括 `ALTER TABLE … ADD INDEX` 和 `ADD UNIQUE KEY` | DDL |
| 设置 `AUTO_INCREMENT`、`ROW_FORMAT`、`COMMENT`、默认字符集等普通表选项 | DDL |
| `DROP TABLE`, `TRUNCATE TABLE`, `ALTER TABLE … DROP COLUMN` | DDL + DELETE |
| `ALTER TABLE` 中的 `MODIFY COLUMN`、`CHANGE COLUMN`、`CONVERT TO CHARACTER SET` 或 `ENGINE` | DDL + DELETE |

MCP 会逐项检查复合 `ALTER TABLE` 的每个子句。重新定义列和转换数据可能改变已有值，即使某次变更能保留数据，也需要 DELETE 权限。仅修改列名时可使用 `RENAME COLUMN`。

以下两条语句都需要 DDL 权限和当前版本号，请分别提交。

```sql
CREATE TABLE items (id BIGINT AUTO_INCREMENT PRIMARY KEY, label VARCHAR(100))
  ENGINE=InnoDB AUTO_INCREMENT=100000000 ROW_FORMAT=DYNAMIC;
ALTER TABLE items ADD INDEX idx_label (label);
```

所有来源库和目标库都必须在当前连接的授权范围内，包括每组表重命名的两端和外键引用的表所在的库。显式指定的存储引擎限 InnoDB、MyISAM、MEMORY、CSV 和 ARCHIVE。外部连接、目录选项、临时表和通过 `ALTER TABLE` 修改分区仍受限制。请使用 `RENAME TABLE` 重命名表。MCP 无法确认所需权限时会拒绝执行，可查看返回的 `hint` 定位受限操作或选项。

`JSON_TABLE` 可以读取绑定的 JSON 文档或授权范围内的表列。例如，给下面的查询绑定字符串 `[1,2]`。

```sql
SELECT j.v FROM JSON_TABLE(?, '$[*]' COLUMNS (v INT PATH '$')) AS j;
```

遇到无法识别的会话 SQL 模式时，MCP 会拒绝执行。解析时会考虑 `ANSI_QUOTES` 和 `NO_BACKSLASH_ESCAPES`，执行时将 SQL 原文和绑定值分别发送给 MySQL。由于解析器对运算符的解释有差异，启用 `PIPES_AS_CONCAT` 时使用 `||`、启用 `HIGH_NOT_PRECEDENCE` 时使用 `NOT` 的语句会被拒绝。

**授权边界**：MCP 在本地解析单条 SQL，校验直接引用的数据库、操作权限和参数数量。授权库中的表和视图均可访问，不逐表查询元数据。视图可能按定义者权限读取其他库。触发器、外键级联和存储引擎行为由 MySQL 控制。请使用最小权限账号并审查对象定义。每条物理连接首次执行时检查会话并确保开启自动提交。写入结果不明时禁止自动重试，非事务表可能部分生效，重复键等服务端错误也可能附带 `outcomeUnknown: true`。

## 代理与跳板机

`MCP_MYSQL_PROD_HOST` 始终填写最终 MySQL 主机。把需要的配置组加入同一个 `env` 对象。如果跳板机只能通过 SOCKS5 访问，就把下面两组都加上。文件路径使用绝对路径。

| 启用的配置组 | 连接路径 |
| --- | --- |
| 均不启用 | MCP → MySQL |
| `PROXY_*` | MCP → Proxy → MySQL |
| `SSH_*` | MCP → SSH → MySQL |
| `PROXY_*` + `SSH_*` | MCP → Proxy → SSH → MySQL |

### 代理

```json
{
  "MCP_MYSQL_PROD_PROXY_TYPE": "socks5",
  "MCP_MYSQL_PROD_PROXY_HOST": "127.0.0.1",
  "MCP_MYSQL_PROD_PROXY_PORT": "1080"
}
```

类型可选 `socks5`、`http-connect` 或 `https-connect`。认证时同时提供 `PROXY_USER` 和 `PROXY_PASSWORD`。明文 HTTP CONNECT 禁止携带凭据。SOCKS5 不加密代理登录信息，请使用可信本机代理或受保护的链路。HTTPS CONNECT 会独立校验代理证书。

### SSH 跳板

```json
{
  "MCP_MYSQL_PROD_SSH_HOST": "jump.example.com",
  "MCP_MYSQL_PROD_SSH_USER": "tunnel",
  "MCP_MYSQL_PROD_SSH_KNOWN_HOSTS": "/absolute/path/to/known_hosts",
  "MCP_MYSQL_PROD_SSH_AGENT": "true"
}
```

省略 `ssh.knownHosts`（环境变量后缀 `SSH_KNOWN_HOSTS`）时接受任意主机密钥，不读取或写入默认 known_hosts 文件。此时无法识别冒充跳板机的服务器。生产环境建议显式指定已核实主机密钥的文件绝对路径。指定后，文件不存在、主机未知或密钥不匹配都会失败，不会降级。SSH 默认端口为 22。以下两种认证方式二选一。

- **SSH Agent** — 设置 `SSH_AGENT=true`，确保 MCP 进程可以访问 `SSH_AUTH_SOCK`。
- **私钥文件** — 省略 `SSH_AGENT`，配置 `SSH_KEY_FILE`。加密私钥还需设置 `SSH_KEY_PASSPHRASE`。

同时配置两组时，代理连接跳板机，再由跳板机建立到 MySQL 的转发通道。无需手动开启本地转发端口。任何一跳失败都会终止连接。MySQL TLS 默认关闭。HTTPS 代理证书校验独立于可选的 SSH 主机密钥校验，最后一跳可能未加密。

## 本地服务与令牌认证

使用 Streamable HTTP 时，单独启动服务进程。在该进程的环境中保留多连接示例里的数据库变量，添加以下配置，只开放开发连接。

```json
{
  "MCP_MYSQL_TRANSPORT": "http",
  "MCP_MYSQL_HTTP_TOKEN": "YOUR_RANDOM_TOKEN",
  "MCP_MYSQL_HTTP_PROFILES": "dev"
}
```

运行 `npx -y @acexy/mysql-mcp` 启动服务，在客户端连接 `http://127.0.0.1:8080/mcp`。每次请求都需携带 `Authorization: Bearer YOUR_RANDOM_TOKEN`。请使用独立的高强度随机令牌，持有同一令牌的客户端共享权限。切回 stdio 时省略 HTTP 专用变量。

监听地址、路径和来源限制见[HTTP 参数](#http)。

## 表结构查询

具有 `SELECT` 权限的连接可直接查询下表中的 `information_schema` 元数据，无需把系统库加入配置。每次使用一张表，按当前连接授权库限定范围。例如，向 `sql_execute` 传入以下语句和 `params: ["purchases"]`。

```sql
SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_COMMENT
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
ORDER BY ORDINAL_POSITION
```

| 元数据表 | 必须限制的列 |
| --- | --- |
| `SCHEMATA` | `SCHEMA_NAME` |
| `TABLES`, `COLUMNS`, `STATISTICS`, `TABLE_CONSTRAINTS`, `PARTITIONS` | `TABLE_SCHEMA` |
| `CHECK_CONSTRAINTS` | `CONSTRAINT_SCHEMA` |
| `KEY_COLUMN_USAGE` | `TABLE_SCHEMA`, `REFERENCED_TABLE_SCHEMA` |
| `REFERENTIAL_CONSTRAINTS` | `CONSTRAINT_SCHEMA`, `UNIQUE_CONSTRAINT_SCHEMA` |

每个必填列都必须通过 `=` 或 `IN` 限定为授权库，可使用 `DATABASE()`、字符串或 `?` 绑定值。每个 `OR` 分支都要满足范围限制。查询非外键时，`REFERENCED_TABLE_SCHEMA IS NULL` 也有效。此入口不支持 JOIN、子查询、CTE 或 UNION。收到 `METADATA_SCOPE_REQUIRED` 时按提示补充条件，收到 `PERMISSION_DENIED` 时停止。

## 查询语句与返回结果

固定 SQL 可直接传给 `sql_execute`，省略 `params`。

```json
{"profile": "dev", "revision": 1, "sql": "SELECT DATABASE() AS current_db"}
```

动态值或不可信的输入用不加引号的 `?` 占位，按顺序将字符串放入 `params`。两个示例中的 `1` 都应替换为最近一次列举或重载返回的版本。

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

工具会以文本形式返回下面的 JSON。使用查询结果前，请通过 `truncated` 确认是否被截断。

```json
{"columns":["sample"],"rows":[["O'Reilly"]],"truncated":false}
```

- `sql` 为单条 UTF-8 语句，最多 64 KiB。可选的 `params` 最多接受 128 个按位置绑定的字符串，每个最多 64 KiB。标识符不能作为值绑定。
- 可用 `SHOW TABLES`、`SHOW COLUMNS FROM purchases`、`SHOW INDEX FROM purchases` 或 `EXPLAIN SELECT …` 查看结构和计划。从已缓存的连接列表查看授权库。`SHOW DATABASES`、`USE`、可执行注释、优化器提示、例程及未经许可的函数会被拒绝。
- 遇到临时连接故障，服务端可在原超时内用同一连接配置重新获取连接，对已授权的查询最多重试一次。重试会丢弃之前读取的部分结果，从头执行。再次失败时，最终错误包含 `retryCount: 1`。写入和 DDL 不自动重试。
- 查询返回 JSON 文本，包含 `columns`、`rows` 和 `truncated`。每行是数组，可保留同名列。整数以字符串表示，非 UTF-8 字节使用 `base64` 对象。数据库返回值应当作不可信数据处理。
- 写入返回字符串形式的 `affectedRows` 和可选的 `lastInsertId`。`MAX_ROWS` 只限制返回行数，不限制 UPDATE 或 DELETE 的作用范围。

服务同时受理最多 16 个 SQL 调用（含等待连接的请求）和 8 个其他工具调用，原始参数合计最多 64 MiB。连接池满时排队，等待时间计入查询时限。结果大小按单次响应限制，多条大结果查询并发时内存占用会增加。HTTP 请求体最多 10 MiB。客户端断开会取消工具上下文，写入仍可能已经生效。

探索性查询建议主动使用 `LIMIT`。结果截断时会关闭物理连接以停止读取剩余数据。字节预算限制返回 JSON，驱动仍可能读取完整行。HTTP 每次写入或刷新时重新设置 15 秒写入期限。

## 常见问题

列举和重载时，仅不可用的连接附带 `profiles[].error`。工具执行失败时，诊断直接位于 MCP 错误结果的 `structuredContent` 和 JSON 文本中。读取 `layer`、`code`、`message` 和 `hint`。MySQL 服务端错误附带 `mysqlCode` 和有效的 `sqlState`。例如 `MYSQL_PERMISSION_DENIED` 表示数据库账号授权不足，`POLICY` 层的 `PERMISSION_DENIED` 表示 MCP 策略拒绝。

在与 MCP 客户端相同的环境下执行 `npx -y @acexy/mysql-mcp --check dev`。该命令执行认证连接检查后退出，总时限为 12 秒，不验证 SQL 权限。

| 现象 | 排查方法 |
| --- | --- |
| `REVISION_REQUIRED` | 写入与 DDL 必须传入目标连接所在列表的顶层版本号。 |
| `PROBE_TIMEOUT` | 列举连接的 3 秒总预算已用尽，请稍后再检查该连接。 |
| `SQL_UNSUPPORTED` | 根据 `hint` 检查语法、会话 SQL 模式或不受支持的语句选项。 |
| `RESULT_ERROR` | 检查结果预算和返回列数。执行写入和 DDL 前至少需要 96 字节预算。 |
| `POOL_BUSY` / `HEALTH_CHANGED` | 池已满或探测期间状态变化时无法确认状态，返回 available=false 和原因，不缓存为故障。稍后重查。 |
| `PROXY` | 检查代理可达性、认证、HTTPS 证书或 CONNECT 策略。 |
| `SSH` | 根据错误码检查跳板机、主机密钥、私钥、登录认证或转发权限。 |
| `MYSQL` | 检查 MySQL 监听、认证、TLS、数据库名称及账号授权。 |
| `TRANSPORT` | 传输异常，无法确认具体故障节点。检查整条连接路径。 |
| `QUERY_TIMEOUT` | 检查执行计划和锁等待。 |
| `INVALID_PARAMS` | 核对参数数量、顺序及长度，字符串和注释中的问号不计入。 |
| `outcomeUnknown: true` / `OUTCOME_UNKNOWN` | 先核实写入结果，不要自动重试。即使出现重复键等服务端错误，部分写入也可能已经生效。 |
| `SERVER_BUSY` | 调用数量或参数总量超限。连接池满且等待超时返回 `POOL_BUSY`。请等待已有调用完成。 |
| HTTP 429 | 最多并发处理 32 个已认证请求。按 Retry-After 等待。 |
| `CONFIGURATION_CHANGED` | 重新列举并确认目标。不要自动重试结果不明的写入。 |
| `PERMISSION_DENIED` | 停止调用。核对 MCP 环境、数据库范围和操作权限。 |
| `RELOAD_BUSY` / `RELOAD_FAILED` | 已有重载进行中、两批旧池尚未排空，或文件校验失败。检查原因并确认当前版本。 |
| `RESTART_REQUIRED` | 传输方式或 HTTP 设置发生变化，需要重启服务。 |
| MySQL 1045 / 3159 | 分别核对认证与允许的来源，或服务端对安全传输的要求。 |
| 找不到连接 | 检查当前配置来源、连接别名、权限开关和 HTTP 可见列表。修改 YAML 后重载，修改环境变量后重启。 |
| 能连上但查询失败 | 检查 MySQL 8.x 会话、`utf8mb4`、库名大小写、对象是否存在及账号授权。 |
| 经 SSH 连接时 TLS 报错 | 独立核对 MySQL 证书对应的 CA 和 `TLS_SERVER_NAME`，以及 SSH 主机密钥。 |
| HTTP 401 / 403 / 404 | 依次核对令牌、Origin、Host、端口和路径。 |

## 环境变量与默认值

环境直配时省略 `MCP_MYSQL_CONFIG_YAML`。服务启动时读取环境变量，修改后需重启。客户端 `env` 中的值均为字符串。未使用的配置直接省略。空值、未知的 `MCP_MYSQL_*` 变量和名称冲突会导致启动失败。布尔值只接受小写 `true` 和 `false`。

环境变量中的列表用逗号分隔，YAML 中使用列表。文件使用绝对路径，端口为 1 至 65535，数量和字节数为正整数，时长使用带单位的正值，如 `500ms` 或 `15s`。标为 — 的可选项不用时直接省略。

| 变量 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `MCP_MYSQL_CONFIG_YAML` | — | — | 唯一配置文件的绝对路径。 |
| `MCP_MYSQL_TRANSPORT` | `transport` | `stdio` | 可选 `stdio` 或 `http`。 |
| `MCP_MYSQL_PROFILES` | `databases` | 必填 | 1 至 32 个不同的别名。YAML 使用映射的键作为别名。 |

### HTTP

仅在 `transport: http` 时使用。stdio 模式省略整组。

| 变量 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `MCP_MYSQL_HTTP_TOKEN` | `http.token` | 必填 | 不含空白字符的 Bearer 令牌。 |
| `MCP_MYSQL_HTTP_PROFILES` | `http.profiles` | 必填 | 令牌持有者可见的已配置别名列表。 |
| `MCP_MYSQL_HTTP_HOST` | `http.host` | `127.0.0.1` | 仅允许数字回环地址。请求 Host 必须匹配监听地址和端口。 |
| `MCP_MYSQL_HTTP_PORT` | `http.port` | `8080` | 监听端口。 |
| `MCP_MYSQL_HTTP_PATH` | `http.path` | `/mcp` | 以斜杠开头的端点路径，不含查询参数或片段。 |
| `MCP_MYSQL_HTTP_ALLOWED_ORIGINS` | `http.allowedOrigins` | — | 精确来源列表，如 `https://client.example.com`。默认拒绝带 Origin 的请求。 |

环境变量中的别名转为大写。例如 `prod` 的每个后缀都要加 `MCP_MYSQL_PROD_` 前缀。各连接独立应用默认值，不继承其他连接的配置。下表的 YAML 路径相对于 `databases.prod`，例如 `limits.maxRows` 表示在 `limits` 下填写 `maxRows`。

### MySQL

库名区分大小写，最多 64 个字符。禁止重复、通配符和系统库（`mysql`、`sys`、`information_schema`、`performance_schema`）。指定 CA 或证书名会自动启用 TLS，此时显式关闭会导致校验失败。

| 后缀 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `HOST` | `host` | 必填 | MySQL 主机，不含协议和端口。 |
| `PORT` | `port` | `3306` | MySQL 端口。 |
| `USER` | `user` | 必填 | MySQL 用户名。 |
| `PASSWORD` | `password` | 必填 | MySQL 密码。 |
| `DATABASE` | `database` | 必填 | 精确库名。YAML 接受单个库名或列表。 |
| `DEFAULT_DATABASE` | `defaultDatabase` | 首个库 | 必须属于授权库列表。 |
| `DESCRIPTION` | `description` | 别名 | 客户端可见，不要包含敏感信息。 |
| `TLS_ENABLED` | `tls` | `false` | 设为 true 启用 MySQL TLS 并验证证书。YAML 可写 `tls: true` 或在映射中设置 `tls.enabled`。 |
| `TLS_CA_FILE` | `tls.caFile` | 系统信任库 | PEM 格式的可信 CA 文件，替代系统信任库。 |
| `TLS_SERVER_NAME` | `tls.serverName` | `HOST` | MySQL 证书预期名称。 |

### 操作权限

环境变量分别开关各项权限。YAML 列表覆盖默认权限，同时允许查询和更新时写 `permissions: [select, update]`。

| 后缀 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `ALLOW_SELECT` | `permissions: [select]` | `true` | 查询及支持的元数据语句。 |
| `ALLOW_INSERT` | `permissions: [insert]` | `false` | 新增数据。 |
| `ALLOW_UPDATE` | `permissions: [update]` | `false` | 修改数据。 |
| `ALLOW_DELETE` | `permissions: [delete]` | `false` | 删除数据。 |
| `ALLOW_DDL` | `permissions: [ddl]` | `false` | 支持的表和索引变更。 |

### 资源限制

| 后缀 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `CONNECT_TIMEOUT` | `limits.connectTimeout` | `8s` | 拨号超时。 上限 2m。 |
| `QUERY_TIMEOUT` | `limits.queryTimeout` | `15s` | 包括等待连接和读取结果的时间。 上限 30m。 |
| `MAX_OPEN_CONNS` | `limits.maxOpenConns` | `4` | 每个池最多打开的连接数。 上限 128。 |
| `MAX_ROWS` | `limits.maxRows` | `500` | 最多返回的行数。 上限 100000。 |
| `MAX_RESULT_BYTES` | `limits.maxResultBytes` | `524288` | 结果 JSON 的字节预算，不含 MCP 外层封装。上限 33554432 字节（32 MiB）。写入和 DDL 至少需要 96 字节。 |

空闲期间不会周期性发送 MySQL Ping。每个连接池最多保留两个空闲连接，空闲回收时间为 2 分钟，连接总寿命为 15 分钟。若代理或跳板机关闭了空闲连接，下次访问可能需要重新建连。仅符合条件的读取可重试一次。

### 代理参数

不使用代理时省略整组。

| 后缀 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `PROXY_TYPE` | `proxy.type` | 必填 | 可选 `socks5`、`http-connect`、`https-connect`。 |
| `PROXY_HOST` | `proxy.host` | 必填 | 代理主机。 |
| `PROXY_PORT` | `proxy.port` | 必填 | 代理端口。 |
| `PROXY_USER` | `proxy.user` | — | 与代理密码一起提供，禁止用于 `http-connect`。 |
| `PROXY_PASSWORD` | `proxy.password` | — | 与代理用户名一起提供。 |

### SSH

不使用 SSH 时省略整组。

| 后缀 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `SSH_HOST` | `ssh.host` | 必填 | 跳板主机。 |
| `SSH_PORT` | `ssh.port` | `22` | 跳板端口。 |
| `SSH_USER` | `ssh.user` | 必填 | SSH 登录用户名。 |
| `SSH_KNOWN_HOSTS` | `ssh.knownHosts` | — | 主机密钥校验文件的绝对路径。省略时不验证主机身份。 |
| `SSH_AGENT` | `ssh.agent` | `false` | 使用 `SSH_AUTH_SOCK` 指定的代理程序，与私钥文件互斥。 |
| `SSH_KEY_FILE` | `ssh.keyFile` | — | 未使用 SSH Agent 时必填。 |
| `SSH_KEY_PASSPHRASE` | `ssh.keyPassphrase` | — | 仅用于加密私钥文件。 |
