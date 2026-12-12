# MySQL MCP 配置指南

<p align="center"><a href="configuration.md">English</a> · <strong>简体中文</strong></p>

[返回项目首页](../README_zh.md) · [快速开始](../README_zh.md#快速开始)

第一次配置，建议先看[多连接示例](#多连接与跨库联查)。已有可用连接，可以直接查看[写入权限](#写入权限与结构变更)、[代理与 SSH](#代理与跳板机)、[HTTP](#本地服务与令牌认证)、[SQL](#查询语句与返回结果)、[常见问题](#常见问题)或[环境变量速查](#环境变量与默认值)。

## 多连接与跨库联查

每个服务支持 **1–32 份连接配置**。每份配置有独立的主机、账号、网络路径和权限。单份配置内的授权库列表没有单独的数量上限。

- `MCP_MYSQL_PROFILES` 决定创建哪些工具。例如 `dev,test,prod,reports` 对应开发、测试、生产和报表四个环境。
- `MCP_MYSQL_PROD_DATABASE` 决定生产工具能访问同一实例上的哪些库。默认使用列表中的第一个库，也可以用 `MCP_MYSQL_PROD_DEFAULT_DATABASE` 指定列表中的其他库。

下面是[快速开始](../README_zh.md#快速开始)中 JSON 客户端的完整 `env` 示例。按需保留别名，并删除未使用别名对应的整组变量。所有连接默认只读。

```json
{
  "MCP_MYSQL_PROFILES": "dev,test,prod,reports",
  "MCP_MYSQL_DEV_HOST": "127.0.0.1",
  "MCP_MYSQL_DEV_PORT": "3306",
  "MCP_MYSQL_DEV_DATABASE": "shop_dev",
  "MCP_MYSQL_DEV_USER": "shop_reader",
  "MCP_MYSQL_DEV_PASSWORD": "YOUR_DEV_PASSWORD",
  "MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS": "true",
  "MCP_MYSQL_DEV_DESCRIPTION": "本地开发库",
  "MCP_MYSQL_TEST_HOST": "test.example.com",
  "MCP_MYSQL_TEST_DATABASE": "shop_test",
  "MCP_MYSQL_TEST_USER": "test_reader",
  "MCP_MYSQL_TEST_PASSWORD": "YOUR_TEST_PASSWORD",
  "MCP_MYSQL_PROD_HOST": "db.example.com",
  "MCP_MYSQL_PROD_DATABASE": "orders,users,payment",
  "MCP_MYSQL_PROD_DEFAULT_DATABASE": "orders",
  "MCP_MYSQL_PROD_USER": "report_reader",
  "MCP_MYSQL_PROD_PASSWORD": "YOUR_PROD_PASSWORD",
  "MCP_MYSQL_PROD_DESCRIPTION": "只读订单报表",
  "MCP_MYSQL_REPORTS_HOST": "reports.example.com",
  "MCP_MYSQL_REPORTS_DATABASE": "analytics,metrics",
  "MCP_MYSQL_REPORTS_USER": "analytics_reader",
  "MCP_MYSQL_REPORTS_PASSWORD": "YOUR_REPORTS_PASSWORD"
}
```

| 工具 | 默认库 | 授权库 |
| --- | --- | --- |
| `mysql_dev_execute` | `shop_dev` | `shop_dev` |
| `mysql_test_execute` | `shop_test` | `shop_test` |
| `mysql_prod_execute` | `orders` | `orders`, `users`, `payment` |
| `mysql_reports_execute` | `analytics` | `analytics`, `metrics` |

在生产工具中，`FROM purchases` 指向 `orders.purchases`，同一条 SQL 还可以关联 `users.customers`。即使开发工具能访问 `shop_dev`，生产工具也不能引用它。同一实例上的不同库如果需要不同权限，请拆成独立连接。

### 对比不同环境的表结构

假设开发库和生产库都有 `purchases` 表。让 AI 分别通过 `mysql_dev_execute` 和 `mysql_prod_execute` 执行下面的语句，就能对比各环境的索引。每次查询都使用对应工具的默认库。

```sql
SHOW INDEX FROM purchases;
```

### 在生产实例内跨库联查

生产连接授权了 `orders`、`users` 和 `payment`。假设存在下方示例表，可将这段输入交给 `mysql_prod_execute`。一条 SQL 只能使用当前连接的授权范围。

```json
{
  "sql": "SELECT p.id, c.name FROM orders.purchases p JOIN users.customers c ON c.id = p.customer_id WHERE p.id = ?",
  "params": [
    "42"
  ]
}
```

## 写入权限与结构变更

将以下配置加入 `env` 对象并重启。只有 `mysql_dev_execute` 会增加 UPDATE 权限，新增、删除和 DDL 仍然关闭。生产工具保持只读。同一连接下的所有库共享一组权限。

```json
{
  "MCP_MYSQL_DEV_ALLOW_UPDATE": "true"
}
```

开发库使用 `MCP_MYSQL_DEV_` 前缀，生产库将其中的 `DEV` 换成 `PROD`。

| 后缀 | 默认值 | 说明 |
| --- | --- | --- |
| `ALLOW_SELECT` | `true` | 查询及支持的元数据语句。 |
| `ALLOW_INSERT` | `false` | 插入数据。 |
| `ALLOW_UPDATE` | `false` | 修改数据。 |
| `ALLOW_DELETE` | `false` | 删除数据。 |
| `ALLOW_DDL` | `false` | 部分表和索引结构变更。 |

五项都关闭时，该工具不注册。至少需要保留一个可用工具。组合语句需要同时满足相关权限。

| SQL | 所需权限（省略 `ALLOW_` 前缀） |
| --- | --- |
| `INSERT … SELECT` | INSERT + SELECT |
| `INSERT … ON DUPLICATE KEY UPDATE` | INSERT + UPDATE |
| `REPLACE` | INSERT + DELETE |
| `CREATE TABLE`, `CREATE INDEX`, `DROP INDEX`, `ALTER TABLE … ADD COLUMN` | DDL |
| `DROP TABLE`, `TRUNCATE TABLE`, `ALTER TABLE … DROP COLUMN` | DDL + DELETE |

**写入前请确认。** 服务会核验 InnoDB 基础表，即使写入也需要账号具备读取权限。DML 还要求能确认直接授予的 `TRIGGER` 权限，并拒绝检测到触发器或相关外键的表。仅通过角色授权可能无法通过核验。请坚持最小权限原则，无法安全满足条件时保持只读。DDL 可能隐式提交，提交结果不明时不要自动重试。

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
  "MCP_MYSQL_PROD_SSH_PORT": "22",
  "MCP_MYSQL_PROD_SSH_USER": "tunnel",
  "MCP_MYSQL_PROD_SSH_KNOWN_HOSTS": "/absolute/path/to/known_hosts",
  "MCP_MYSQL_PROD_SSH_AGENT": "true"
}
```

使用前请核对跳板机的主机密钥。SSH 默认端口为 22。以下两种认证方式二选一。

- **SSH Agent** — 设置 `SSH_AGENT=true`，确保 MCP 进程可以访问 `SSH_AUTH_SOCK`。
- **私钥文件** — 省略 `SSH_AGENT`，配置 `SSH_KEY_FILE`。加密私钥还需设置 `SSH_KEY_PASSPHRASE`。

同时配置两组时，代理连接跳板机，再由跳板机建立到 MySQL 的转发通道。无需手动开启本地转发端口。任何一跳失败都会终止连接。使用代理或 SSH 时必须保留 MySQL TLS。

## 本地服务与令牌认证

使用 Streamable HTTP 时，单独启动服务进程。在该进程的环境中保留多连接示例里的数据库变量，添加以下配置，只开放开发工具。

```json
{
  "MCP_MYSQL_TRANSPORT": "http",
  "MCP_MYSQL_HTTP_TOKEN": "YOUR_RANDOM_TOKEN",
  "MCP_MYSQL_HTTP_PROFILES": "dev"
}
```

运行 `npx -y @acexy/mysql-mcp`，在客户端连接 `http://127.0.0.1:8080/mcp`。每次请求都需携带 `Authorization: Bearer YOUR_RANDOM_TOKEN`。请使用独立的高强度随机令牌，持有同一令牌的客户端共享权限。切回 stdio 时省略 HTTP 专用变量。

| 变量 | 默认值 | 规则 |
| --- | --- | --- |
| `MCP_MYSQL_HTTP_TOKEN` | 必填 | Bearer 令牌，不能包含空白字符。 |
| `MCP_MYSQL_HTTP_PROFILES` | 必填 | 以逗号分隔的已配置别名子集。 |
| `MCP_MYSQL_HTTP_HOST` | `127.0.0.1` | 只允许数字回环地址。请求 Host 必须与监听地址及端口一致。 |
| `MCP_MYSQL_HTTP_PORT` | `8080` | 1–65535 |
| `MCP_MYSQL_HTTP_PATH` | `/mcp` | 固定端点，不带查询参数。 |
| `MCP_MYSQL_HTTP_ALLOWED_ORIGINS` | 空 | 逗号分隔的精确来源，例如 `https://client.example.com`。默认拒绝带 Origin 的请求。 |

## 查询语句与返回结果

例如，需要查询带单引号的文本时，可以这样调用 `mysql_dev_execute`。SQL 里的占位符不加引号，值通过参数单独传入。

```json
{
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
- 可用 `SHOW TABLES`、`SHOW COLUMNS FROM purchases`、`SHOW INDEX FROM purchases` 或 `EXPLAIN SELECT …` 查看结构和计划。授权库列表见工具描述。`SHOW DATABASES`、`USE`、可执行注释、优化器提示、例程及未经许可的函数会被拒绝。
- 查询返回 JSON 文本，包含 `columns`、`rows` 和 `truncated`。每行是数组，可保留同名列。整数以字符串表示，非 UTF-8 字节使用 `base64` 对象。数据库返回值应当作不可信数据处理。
- 写入返回字符串形式的 `affectedRows` 和可选的 `lastInsertId`。`MAX_ROWS` 只限制返回行数，不限制 UPDATE 或 DELETE 的作用范围。

## 常见问题

在与 MCP 客户端相同的环境下执行 `npx -y @acexy/mysql-mcp --check dev`。该命令执行认证连接检查后退出，不验证 SQL 权限。

| 现象 | 排查方法 |
| --- | --- |
| 找不到工具 | 检查连接别名、权限开关、HTTP 可见列表以及是否使用了 JSON 模式，然后重启客户端。 |
| 能连上但查询失败 | 检查 MySQL 8.x 会话、`utf8mb4`、库名大小写、InnoDB 基础表类型与元数据可见性。 |
| 经 SSH 连接时 TLS 报错 | 独立核对 MySQL 证书对应的 CA 和 `TLS_SERVER_NAME`，以及 SSH 主机密钥。 |
| HTTP 401 / 403 / 404 | 依次核对令牌、Origin、Host、端口和路径。 |

## 旧版配置文件

已有部署可使用 `npx -y @acexy/mysql-mcp --config /absolute/path/to/config.json` 或设置 `MCP_MYSQL_CONFIG`，两者选一。不要混用文件配置和 `MCP_MYSQL_PROFILES` 或各连接的环境变量配置。[配置示例文件](../config.example.json)中的 `profiles` 以连接别名为键，每个连接的 `address` 填写主机和端口，`database` 填写单个库名。JSON 中的相对路径基于配置文件所在目录，`passwordEnv` 指向保存密码的环境变量名。

该模式每个连接只对应一个数据库，保留 `mysql_profiles` 和 `mysql_query` 两个只读工具。调用 `mysql_query` 时传入 `profile`、`sql` 和可选的 `params`。

## 环境变量与默认值

服务启动时读取环境变量，修改后需重启。客户端 `env` 中的值均为字符串。未使用的配置直接省略。空值、未知的 `MCP_MYSQL_*` 变量和名称冲突会导致启动失败。布尔值只接受小写 `true` 和 `false`。

| 全局变量 | 默认值 | 说明 |
| --- | --- | --- |
| `MCP_MYSQL_PROFILES` | 必填 | 环境变量模式必填，1 至 32 个不同的连接别名，用逗号分隔。 |
| `MCP_MYSQL_TRANSPORT` | `stdio` | 可选 `stdio` 或 `http`。 |
| `MCP_MYSQL_LOG_LEVEL` | `info` | 可选 `error`、`warn`、`info`、`debug`。日志写入标准错误。 |
| `MCP_MYSQL_CONFIG` | — | [JSON 兼容模式](#旧版配置文件)的配置文件绝对路径。 |

别名须匹配 `^[a-z][a-z0-9_]{0,47}$`，保留名 `http` 不可用。环境变量中的别名转为大写。例如 `prod` 的每个后缀前都加 `MCP_MYSQL_PROD_`。不要同时使用 `dev` 和 `dev_ssh`，两者可能生成同一个 `MCP_MYSQL_DEV_SSH_HOST`。

| 后缀 | 默认值 | 说明 |
| --- | --- | --- |
| `DESCRIPTION` | 别名 | 客户端可见，请勿放入敏感信息。 |
| `HOST` | 必填 | MySQL 主机，不带协议或端口。 |
| `PORT` | 3306 | TCP 端口，范围 1 至 65535。 |
| `DATABASE` | 必填 | 逗号分隔，精确匹配库名。不支持通配符、重复项或系统库。 |
| `DEFAULT_DATABASE` | 首个库 | 必须属于 `DATABASE` 列表。 |
| `USER`, `PASSWORD` | 必填 | MySQL 用户名和密码。用户名不影响工具授权。 |
| `TLS_CA_FILE` | 系统信任库 | 可信 CA 证书文件的绝对路径，PEM 格式。 |
| `TLS_SERVER_NAME` | `HOST` | MySQL 证书预期主机名。 |
| `LOCAL_WITHOUT_TLS` | `false` | 仅限直连数字回环地址，不能与 TLS 参数、代理或 SSH 组合。 |
| `CONNECT_TIMEOUT` | `8s` | 拨号超时。 |
| `QUERY_TIMEOUT` | `15s` | 包括等待连接和读取结果的时间。 |
| `MAX_OPEN_CONNS` | 4 | 每个连接池最多打开的连接数。 |
| `MAX_ROWS` | 500 | 最多返回的行数。 |
| `MAX_RESULT_BYTES` | 524288 | 结果 JSON 的字节预算，不含 MCP 外层封装。 |
