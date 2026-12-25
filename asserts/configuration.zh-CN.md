# MySQL MCP 配置指南

<p align="center"><a href="configuration.md">English</a> · <strong>简体中文</strong></p>

[返回项目首页](../README_zh.md) · [快速开始](../README_zh.md#快速开始)

## 选择配置方式

| 你的需求 | 从这里开始 | 如何生效 |
| --- | --- | --- |
| 在 MCP 客户端中直接填写连接参数 | [只用环境变量](#只用环境变量) | 重启服务 |
| 通过交互问答创建 YAML 文件 | [运行 `gen`](#gen) | 补全连接信息并在客户端指定文件路径 |
| 用一个私有文件管理连接 | [指定 YAML 文件](#yaml) | 更换文件路径时重启 |
| 为库内所有表统一授权 | [整库权限](#整库权限) | 热重载 YAML |
| 只允许修改几张表，或禁止访问指定表 | [单库表权限](#单库表权限) | 热重载 YAML |
| 为同一实例中不同库的表分组授权 | [多库表权限](#多库表权限) | 热重载 YAML |
| 只开放明确列出的表 | [默认拒绝](#默认拒绝) | 热重载 YAML |

[热重载与错误定位](#工具调用与热重载) · [多连接](#多连接与跨库联查) · [SQL 权限](#写入权限与结构变更) · [表结构查询](#表结构查询) · [查询与返回结果](#查询语句与返回结果) · [代理和 SSH](#代理与跳板机) · [HTTP](#本地服务与令牌认证) · [常见问题](#常见问题) · [字段速查](#环境变量与默认值)

### 开始之前

- 通过 `npx` 启动时需要 Node.js 20+，并启用 npm 可选依赖。运行 `npx -y @acexy/mysql-mcp --version` 检查启动器版本。使用 MySQL 8.x，账号仅授予必要权限。
- **连接配置（profile）** 以别名区分。`databases.dev` 中的 `dev` 是调用 `sql_execute` 时使用的别名，`database` 才是这份连接可以访问的 MySQL 库名。
- 可配置 1 至 32 个别名，格式为 `^[a-z][a-z0-9_]{0,47}$`。避开保留名 `http` 和可能冲突的组合，例如 `dev` 与 `dev_ssh`、`dev_proxy` 或 `dev_default`。每份连接独立设置账号、路径、限制和权限。
- 默认使用 stdio、端口 3306、仅允许 SELECT，默认库取列表首项。所有路径默认关闭 MySQL TLS。远程连接建议设置 `tls: true` 或对应连接的 `TLS_ENABLED`，启用证书校验。
- 请在本地替换示例值。不要把凭据写入聊天、命令参数、连接描述或版本库。

## 只用环境变量

适合由客户端管理连接参数或注入凭据的场景。**完全移除 `MCP_MYSQL_CONFIG_YAML`**，同一连接下所有库表共用一组操作开关。修改后重启服务。需要热重载或表级权限时，[改用 YAML](#yaml)。

### 单个只读连接

使用 JSON 的客户端可以将下面的 `mysql` 条目合并到现有 `mcpServers` 中，保留其他服务。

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

Codex 用户可以改用等效的 TOML 配置。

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

别名 `dev` 在变量名中写成 `DEV`。变量值均为字符串，端口也要加引号，布尔值使用小写 `"true"` 或 `"false"`。访问多个库时，将 `MCP_MYSQL_DEV_DATABASE` 改成 `"shop_dev,catalog_dev"`。如果希望省略库名时使用 `catalog_dev`，再设置 `MCP_MYSQL_DEV_DEFAULT_DATABASE` 为 `"catalog_dev"`。

### 调整整个连接的权限

要同时允许查询和更新，将下面的变量加入同一个 `env` 对象。默认的 SELECT 保持开启，INSERT、DELETE 和 DDL 仍然关闭。

```json
{
  "MCP_MYSQL_DEV_ALLOW_UPDATE": "true"
}
```

如果只允许插入，将 `MCP_MYSQL_DEV_ALLOW_SELECT` 设为 `"false"`，同时将 `MCP_MYSQL_DEV_ALLOW_INSERT` 设为 `"true"`。五项全部关闭会隐藏该连接，至少保留一个可见且启用的连接。更多示例见[多连接与跨库联查](#多连接与跨库联查)和[完整变量表](#环境变量与默认值)。

<a name="gen"></a>

## 交互生成配置

在私有目录中使用 `npx` 启动配置生成器。第一条命令默认生成 `mysql.yaml`，第二条命令使用中文提示并生成 `mysql-dev.yaml`。

```sh
npx -y @acexy/mysql-mcp gen
npx -y @acexy/mysql-mcp gen --lang zh --output mysql-dev.yaml
```

默认生成当前目录下的 `mysql.yaml`。指定输出路径时父目录须已存在。已有文件或符号链接不会被覆盖。中文系统（含繁体地区）使用简体中文，其他语言使用英文。可通过 `--lang zh` 或 `--lang en` 手动切换，使用 `gen --help` 查看帮助。

1. 选择连接数量，逐个填写唯一别名及授权库名。多库用逗号分隔，再按编号选择默认库。需要不同整库默认权限时请拆成多个连接。
2. 默认回车仅授权 SELECT。其他预设包括读写（SELECT、INSERT、UPDATE）、读写及删除（再加 DELETE）、禁止访问。自定义可按编号选择操作，DDL 需要二次确认。
3. 可按库添加多组表名，为每组选择最终权限。表权限会**完整覆盖**默认权限。其余表和未来新增表继承默认权限。选择默认禁止访问时，至少向一张表授予一项操作。保存前请核对预览。
4. 逐个连接替换 `host`、`user` 和 `password`，按需调整 `port`，远程连接建议启用 TLS 验证。妥善保管文件，将输出的 `MCP_MYSQL_CONFIG_YAML` 绝对路径填入[客户端配置](#yaml)。启动服务时去掉 `gen`。

单库只读时只需在名称提示处输入 `dev` 和 `shop`，其余按回车即可。生成器离线校验 YAML，不加载已有服务配置，不连接 MySQL。请特别核对禁止访问的表名，拼写错误会让实际表继续继承默认权限。

## YAML

在客户端注册一次，指向**一份私有 YAML 文件**。使用普通文件的绝对路径，文件只含一个 YAML 文档，最大 1 MiB。请限制文件读写权限。密码按文件中的值读取，YAML 不展开环境变量。

**Codex TOML**

```toml
[mcp_servers.mysql]
command = "npx"
args = ["-y", "@acexy/mysql-mcp"]

[mcp_servers.mysql.env]
MCP_MYSQL_CONFIG_YAML = "/absolute/path/mysql.yaml"
```

**JSON 客户端**

```json
{
  "mcpServers": {
    "mysql": {
      "command": "npx",
      "args": ["-y", "@acexy/mysql-mcp"],
      "env": {
        "MCP_MYSQL_CONFIG_YAML": "/absolute/path/mysql.yaml"
      }
    }
  }
}
```

只要设置了 `MCP_MYSQL_CONFIG_YAML`，凭据、连接路径和传输方式等配置就全部从该文件读取。服务不会自动搜索文件。路径为空、文件不可读、键重复或出现未知字段时启动失败。更换路径需要重启。

接下来的四个权限示例都是完整文件，任选一份作为起点。要合并多个连接，把不同别名放在同一个 `databases` 下。

## 整库权限

将使用相同连接参数和默认权限的库放在同一份连接中。下例的开发连接可查询和更新 `shop_dev` 的所有表，生产连接只能查询列出的两个库。

```yaml
databases:
  dev:
    host: 127.0.0.1
    database: shop_dev
    user: shop_app
    password: "YOUR_DEV_PASSWORD"
    permissions: [select, update]
  prod:
    host: db.example.com
    database: [orders, users]
    defaultDatabase: orders
    user: report_reader
    password: "YOUR_PROD_PASSWORD"
    tls: true
    permissions: [select]
```

| 字段 | 配置方法 |
| --- | --- |
| `host`、`database`、`user`、`password` | 每个连接必填。`database` 可写单个库名或多个精确库名组成的列表。 |
| `defaultDatabase` | 可选，必须属于 `database`。在 `prod` 下，`FROM purchases` 指向 `orders.purchases`。 |
| `permissions` | 完整替换默认的 `[select]`。例如 `[update]` 只允许更新。 |
| `description`、`port`、`tls`、`limits`、`proxy`、`ssh` | 可选。嵌套结构与默认值见[字段速查](#环境变量与默认值)。 |

同一连接中的库共享默认权限。若需要不同的整库默认权限，请拆成不同连接。一条 SQL 只能使用一个连接。如果只有部分表需要例外权限，可在支持表级权限的版本中使用下面的分组。

## 单库表权限

当大部分表的权限相同，只有少数表需要例外时，在 YAML 的连接下添加 `tablePermissions`。连接只有一个库时，`tables` 可以直接写表名列表。

> **兼容性提示**　如果服务提示 `tablePermissions` 是未知字段，请核对客户端实际启动的程序，并使用支持表级权限的服务端。直接删除禁止访问的规则可能扩大数据访问范围。

```yaml
databases:
  dev:
    host: 127.0.0.1
    database: shop_dev
    user: shop_app
    password: "YOUR_DEV_PASSWORD"
    permissions: [select]
    tablePermissions:
      - permissions: [select, update]
        tables: [orders, order_items]
      - permissions: [insert]
        tables: [audit_log]
      - permissions: []
        tables: [user_tokens]
```

**命中权限组时，组内的权限列表完整替换默认权限。** 如果表仍要允许查询，记得在组内保留 `select`。

| 表 | 实际权限 | 生效原因 |
| --- | --- | --- |
| `orders`、`order_items` | 查询、更新 | 两张表共用第一组权限。 |
| `audit_log` | 仅插入 | 组内只写了 `insert`，可以追加记录，不能查询。 |
| `user_tokens` | 无 | 组内权限列表为空，禁止直接操作。 |
| `products` 和今后新增的其他表 | 仅查询 | 未列入任何组，继承连接的默认权限。 |

例如，`INSERT INTO audit_log (order_id) SELECT id FROM orders` 需要目标表的 INSERT 和来源表的 SELECT。若子查询读取 `user_tokens`，整条语句都会被拒绝。MySQL 还会检查账号本身的权限。

## 多库表权限

当 `database` 包含多个库时，`tables` 必须按库名分组。同一组权限可以分配给不同库的多张表，默认库也要明确写出库名。

```yaml
databases:
  ops:
    host: db.example.com
    database: [shop, account]
    defaultDatabase: shop
    user: ops_app
    password: "YOUR_OPS_PASSWORD"
    tls: true
    permissions: [select]
    tablePermissions:
      - permissions: [select, update]
        tables:
          shop: [orders, order_items]
          account: [delivery_addresses]
      - permissions: [insert]
        tables:
          shop: [audit_log]
      - permissions: []
        tables:
          account: [user_tokens, audit_log]
```

使用 `ops` 连接并传入 `params: ["42"]`，下面的联查会读取 `shop.orders` 和 `account.users`。前者由权限组明确允许查询，后者继承默认查询权限。

```sql
SELECT o.id, u.display_name
FROM orders AS o
JOIN account.users AS u ON u.id = o.user_id
WHERE o.id = ?
```

- `shop.audit_log` 只允许插入，`account.audit_log` 禁止直接操作。不同库中的同名表可以拥有不同权限。
- 调整 `defaultDatabase` 会改变 SQL 省略库名时的解析结果。权限组仍然指向配置中明确指定的库。
- 联合更新时请标明赋值目标，例如 `SET o.status = ?`。如果 MCP 无法判断哪张表会被修改，可能返回 `SQL_UNSUPPORTED`。

## 默认拒绝

在连接上设置 `permissions: []`，将允许访问的表逐组列出。新建表在加入权限组之前无法直接访问。只要有一个组授予了操作权限，该连接就会保留。

```yaml
databases:
  dev:
    host: 127.0.0.1
    database: shop_dev
    user: shop_app
    password: "YOUR_DEV_PASSWORD"
    permissions: []
    tablePermissions:
      - permissions: [select]
        tables: [products, categories]
      - permissions: [select, insert, update]
        tables: [orders, order_items]
```

这里 `products` 只能查询，`orders` 可以查询、插入和更新，其余表禁止直接操作。[表结构查询](#表结构查询)仍可能显示表名、列信息和状态。

### 表权限组通用规则

| 配置项 | 生效规则 |
| --- | --- |
| 省略连接的 `permissions` | 默认为 `[select]`。 |
| 省略 `tablePermissions` 或写成 `[]` | 所有表继承连接默认权限。 |
| 组内 `permissions` | 必填。列表可包含 `select`、`insert`、`update`、`delete`、`ddl`。空列表禁止操作该组中的表。 |
| 组内 `tables` | 必填且不能为空。单库可用表名列表，单库和多库都可用库名到表名列表的映射。 |
| 同一库的同一张表出现在多个组 | 配置校验失败。分组顺序不影响结果，请将所需权限合并到一个组中。 |
| 连接默认权限和所有组的权限均为空 | 隐藏该连接。至少保留一个可见且启用的连接。 |

表名使用 1 至 64 个字符的精确名称，不加库名前缀、通配符或首尾空白。映射中的库名必须出现在 `database` 中。未知操作、重复声明和空表列表都会导致校验失败。

**请核对表名拼写。** 加载配置时不会检查表是否存在。例外规则中的表名拼错，实际表仍会继承默认权限。删除例外规则也会恢复默认权限。

### 表名大小写

MCP 自动读取 MySQL 实例的 [`lower_case_table_names`](https://dev.mysql.com/doc/refman/8.4/en/identifier-case-sensitivity.html)，无需在 YAML 中设置。SQL 中的库名始终要与配置精确一致。

| MySQL 取值 | 表名匹配 | 示例 |
| --- | --- | --- |
| `0` | 区分大小写 | `Orders` 和 `orders` 可分别授权。只配置 `Orders` 时，`orders` 继承默认权限。 |
| `1` | 以小写存储，查找时忽略大小写 | 配置一次 `Orders` 即可，`orders` 和 `ORDERS` 都命中这条规则。 |
| `2` | 查找时忽略大小写，存储形式取决于存储引擎 | 权限匹配与 `1` 相同。同一库中不能同时声明 `Orders` 和 `orders`。 |

在模式 `1` 和 `2` 下，启用表权限的连接只支持 ASCII 库名和表名。两个不同库中的同名表仍可分别授权。

- 重载时，若规则存在潜在冲突，MCP 会在切换前核对可连接实例的模式。确认冲突后返回 `RELOAD_FAILED`，在 `issues` 中给出 `TABLE_NAME_CONFLICT` 和声明位置。原版本继续生效。
- 启动时无需连接。重载时若连接失败或无法读取模式，检查该连接的错误和 `connectionVerified`。每条物理连接首次执行 SQL 前还会核对模式，无法安全匹配时拒绝执行。

只要连接上至少有一项 `select` 授权，即使默认权限为 `[]`，也可以执行 `SELECT 1` 和 `SELECT DATABASE()`。子查询与公用表表达式（CTE）引用的实体表仍逐一检查。

## 工具调用与热重载

| 工具 | 参数 | 调用时机 |
| --- | --- | --- |
| `list_database_profiles` | `{}` | 首次使用、连接异常、收到 `CONFIGURATION_CHANGED` 或用户要求查看状态时列举 |
| `sql_execute` | 必填 `profile`、`sql`，写入和 DDL 另需 `revision`，`params` 可选 | 检查目标库和权限后执行一条语句。使用最近一次成功列举或重载返回的 `profiles[].name` 原值及顶层 `revision` |
| `reload_database` | `profile` 和 `revision`，仅 YAML | 按当前生效的配置重连指定的授权连接 |
| `reload_database` | `{}`，仅 YAML | 用户明确要求时应用整份 YAML 改动。不能传入文件路径、凭据或权限 |

只重连 `dev` 时，用最新版本号替换 `1`，传入 `{"profile":"dev","revision":1}`。两个字段必须同时提供，版本过期返回 `CONFIGURATION_CHANGED`。服务端在该连接的 `connectTimeout` 内尝试用新池建连并 Ping。失败保留原池，成功返回 `reconnected: "dev"`，版本不变，尚未应用的 YAML 修改不会生效。其他连接沿用缓存，缓存缺失或过期时状态为 `unknown`。`connectionVerified` 汇总整个列表，请单独确认目标状态。

用户要求重连时可直接调用。临时断连阻塞任务时，助手对同一次故障可自主重连一次。失败后停止并报告，不轮询、不改用 `{}`，不自动重放结果不明的写入或 DDL。SQL 错误、查询超时、认证失败和连接池忙都不应触发自主重连。

### 确认当前权限

1. 调用 `list_database_profiles`，查看 `profiles[].name`、`databases`、`defaultDatabase`、`permissions` 和 `available`。连接探测只验证连通性。
2. 如果返回了 `tablePermissions`，请同时核对例外规则。返回结果会合并权限相同的表，统一按库名列出，单库也使用映射。操作名使用大写。组内权限为空表示禁止直接访问。
3. 在允许查询的表上执行一条小查询，例如 `SELECT id FROM orders LIMIT 1`。要验证拒绝规则，可以在[单库示例](#单库表权限)中执行 `SELECT 1 FROM user_tokens LIMIT 0`，该语句不会返回数据行，预期收到 `PERMISSION_DENIED`。收到拒绝后停止操作。

### 应用修改

保存原文件后，请助手用空参数 `{}` 调用 `reload_database`。仅修改文件不会自动生效。

| 返回结果 | 如何处理 |
| --- | --- |
| 成功 | 用返回的 `profiles` 和 `revision` 替换缓存。通过 `added`、`updated`、`removed`、`unchanged` 查看变化。 |
| 成功，但 `connectionVerified: false` | 新配置已经生效，即使所有连接都不可用。逐个检查 `available`、`status` 和 `error`。失败的连接不会回退到旧凭据。 |
| 校验失败 | 原配置、权限和版本号继续生效。若本次目的是撤权，**撤权尚未生效**。修正文件后再请求重载。 |
| `RESTART_REQUIRED` | 传输方式或 HTTP 设置发生变化，需要重启服务。 |
| 调用超时或响应丢失 | 先调用 `list_database_profiles` 确认当前版本，再继续操作。 |

进程启动时随机生成一个正整数作为 `revision`。每次成功全量重载 YAML 都会递增，即使文件内容没变。等待连接的旧请求会中止。服务在执行前和每次查询重试前复核版本。已通过最终校验的语句可以按原权限完成，旧连接池在后台排空并关闭。

<details>
<summary>查看将单库表权限应用到 dev 后的重载响应示例</summary>

请使用实际响应中的版本号，下方数字仅供说明。

```json
{
  "revision": 42,
  "reloadSupported": true,
  "profiles": [
    {
      "name": "dev",
      "description": "dev",
      "available": true,
      "databases": ["shop_dev"],
      "defaultDatabase": "shop_dev",
      "permissions": ["SELECT"],
      "tablePermissions": [
        {"permissions": ["INSERT"], "tables": {"shop_dev": ["audit_log"]}},
        {"permissions": ["SELECT", "UPDATE"], "tables": {"shop_dev": ["order_items", "orders"]}},
        {"permissions": [], "tables": {"shop_dev": ["user_tokens"]}}
      ]
    }
  ],
  "added": [],
  "updated": ["dev"],
  "removed": [],
  "unchanged": [],
  "connectionVerified": true,
  "nextAction": "Use the returned profiles and revision directly for sql_execute. If the target is missing or unavailable, report it without switching profiles."
}
```

</details>

### 定位重载失败的原因

支持结构化配置诊断的服务端会在错误响应中返回 `issues`。例如，在[单库配置](#单库表权限)第二个权限组的表列表首项再次加入 `orders`，错误中会包含以下字段。

```json
{
  "layer": "CONFIG",
  "code": "RELOAD_FAILED",
  "message": "Previous configuration remains active.",
  "hint": "Report configuration issues and their locations. Correct the file before another user-requested reload.",
  "issues": [
    {
      "code": "DUPLICATE_TABLE_PERMISSION",
      "path": "databases.dev.tablePermissions[1].tables[0]",
      "line": 12,
      "column": 18,
      "relatedLine": 10,
      "message": "Table already assigned to a permission group.",
      "hint": "Declare the table only once in this database."
    }
  ]
}
```

路径中的列表下标从 0 开始，行号和列号从 1 开始。请同时查看 `line` 和 `relatedLine`。本例第二组重复声明了第一组的表，请将该表和所需的完整权限保留在一个组中。一次最多返回 20 项问题，`truncated: true` 表示还有更多。文件和语法错误可能只能定位到文档或行号。HTTP 调用者看到的隐藏连接错误详情会受限。

| 问题码 | 修复方法 |
| --- | --- |
| `TABLE_DATABASE_REQUIRED` | 多库连接需要[按库名组织表列表](#多库表权限)。 |
| `TABLE_DATABASE_NOT_ALLOWED` | 对照该连接的 `database` 列表核对库名。 |
| `UNKNOWN_PERMISSION` / `DUPLICATE_PERMISSION` | 使用支持的五项操作，每项在同一个列表中最多出现一次。 |
| `EMPTY_TABLE_LIST` / `INVALID_TABLE_NAME` | 至少填写一个精确表名。禁止访问时应设置 `permissions: []`。 |
| `UNKNOWN_FIELD` / `DUPLICATE_FIELD` | 检查字段拼写、缩进和所属层级，同名键只保留一次。 |

### 连接状态

- 工具注册不要求数据库在线。同一会话连续执行 SQL 或切换已知连接时，复用最近一次列举或重载返回的列表和版本。语法错误和权限拒绝无需重新列举。
- 每个连接池独立缓存探测结果 30 秒，成功和失败都会缓存，并发列举共享正在进行的探测。SQL 成功会刷新状态，连接失败会使缓存失效。重载会强制重新探测。需要额外核对表名模式时，探测缓存包含该检查的失败结果，避免成功的 Ping 掩盖故障。
- 普通列举并行探测可见连接，共享 3 秒总时限。新连接使用各自的 `connectTimeout`，有空闲连接时限时 3 秒。全量重载 YAML 时强制探测，所有连接共享 5 秒探测预算，各自的时限仍然有效。预算只覆盖探测阶段。
- `status: "unknown"` 表示暂时无法确认状态。共享时限耗尽时返回 `PROBE_TIMEOUT`，不缓存本次超时，可稍后再查。建池失败则需修正配置或凭据后重载或重启。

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

在 `prod` 中，`FROM purchases` 指向 `orders.purchases`，还可以关联 `users.customers`。即使另一份连接可以访问 `shop_dev`，当前连接也不能引用它。不同的整库默认权限需要拆分连接，个别表的例外可用 [YAML 表权限组](#多库表权限)。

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

请分别核对**每个读取来源和写入目标**。下表汇总整条语句需要的权限。例如，`INSERT … SELECT` 的目标表需要 INSERT，来源表需要 SELECT。写入中的子查询也需要来源表的 SELECT 权限。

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

### 启用表权限组时的额外检查

- 联合更新和多表删除要求参与关联的表具备 SELECT，每个写入目标还需 UPDATE 或 DELETE。普通单表更新或删除仅涉及自身赋值或条件时，MCP 不额外要求 SELECT。
- `CREATE TABLE … LIKE` 要求新表名具备 DDL，来源表具备 SELECT。`CREATE TABLE … SELECT` 的目标表还需 INSERT，使用 `REPLACE` 时再加 DELETE。
- 定义外键时，被引用表需要 SELECT。父表省略库名时，按子表所在库检查，即使连接的默认库不同。重命名时，每一对源表名和目标表名都要有 DDL，且两端的实际权限集合必须相同。

### DDL 与语法解析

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

### 授权边界

MCP 检查语句直接引用的库、业务对象、操作权限和参数数量。执行前不会逐表探测。视图、触发器、外键级联和存储引擎行为由 MySQL 控制，视图可能按定义者权限读取其他库。请审查这些对象的定义，并使用最小权限账号。

每条物理连接首次执行时检查会话，必要时启用自动提交。非事务表可能发生部分写入。写入结果不明时禁止自动重试。

## 代理与跳板机

`host` 或 `MCP_MYSQL_PROD_HOST` 始终填写最终 MySQL 主机。在对应连接下添加 YAML 路由配置，或将相应变量加入 `env` 对象。如果跳板机只能通过 SOCKS5 访问，就把下面两组都加上。文件路径使用绝对路径。

| 启用的配置组 | 连接路径 |
| --- | --- |
| 均不启用 | MCP → MySQL |
| `PROXY_*` | MCP → Proxy → MySQL |
| `SSH_*` | MCP → SSH → MySQL |
| `PROXY_*` + `SSH_*` | MCP → Proxy → SSH → MySQL |

### 同时使用代理和跳板机的 YAML 示例

代理连接 SSH 跳板机，再由跳板机连接 MySQL。TLS 证书需要匹配 MySQL 主机名。请准备 CA 文件、已核验的主机密钥文件以及可用的 SSH Agent。只需一跳时，移除不使用的配置组。

```yaml
databases:
  prod:
    host: db.internal.example.com
    database: orders
    user: report_reader
    password: "YOUR_PROD_PASSWORD"
    tls:
      enabled: true
      caFile: /absolute/path/mysql-ca.pem
    proxy:
      type: socks5
      host: 127.0.0.1
      port: 1080
    ssh:
      host: jump.example.com
      user: tunnel
      agent: true
      knownHosts: /absolute/path/known_hosts
    limits:
      queryTimeout: 10s
      maxRows: 200
```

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

监听成功后，服务会向 `stderr` 输出监听 IP 和端口，例如 `mysql-mcp: HTTP listening on 127.0.0.1:8080`。这仅表示 HTTP 端口已监听，数据库连通性可通过 `list_database_profiles` 查看。

HTTP 请求处理结束时，服务默认向 `stderr` 写一行访问日志，包括时间、直连对端地址、方法、端点、HTTP 状态码、耗时和处理原因。未匹配的路径显示为 `<unmatched>`。日志不记录请求头、查询串、SQL、参数或结果。代理转发时看到的是代理地址。`reason=mcp` 表示请求已交给 MCP，HTTP 200 仍可能包含工具错误。stdio 模式不输出这些日志。

**监听非回环地址时，启动日志会额外打印安全警告。** 其他主机可能访问该服务，HTTP 会明文传输 Bearer 令牌、SQL 和结果。请限制网络访问，跨主机时使用提供 TLS 的反向代理或加密隧道。MySQL TLS 只保护到数据库的连接。

默认监听 `127.0.0.1`。可指定本机网卡的 IP，或用 `0.0.0.0` 监听全部 IPv4 接口、`"::"` 监听全部 IPv6 接口。服务允许 Docker 和反向代理保留原始 `Host`，包括通过回环转发的请求。服务不依赖 `Host` 防范 DNS 重绑定，仍校验路径、Origin 和 Bearer 令牌。

例如，若 Docker Desktop 能将请求转发到宿主机回环地址，可保留默认监听地址，将 `http.port` 设为 `13256`，重启后在容器中连接 `http://host.docker.internal:13256/mcp`。该域名仅用于客户端连接。

### YAML 传输设置

使用 HTTP 时，在文件顶层与 `databases` 并列添加以下配置。

```yaml
transport: http
http:
  token: "YOUR_RANDOM_TOKEN"
  profiles: [dev]
```

所有令牌持有者都能触发重载。变更传输方式或 HTTP 设置需重启 MCP 服务。新增连接不在 `http.profiles` 中时仍不可见。删除仍在该列表中的别名会导致重载失败。

### 环境变量设置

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

当连接具备 SELECT 操作权限时，可以在授权库中执行 `SHOW TABLES`、`SHOW FULL TABLES` 或 `SHOW TABLE STATUS`。即使某张表禁止读取数据，这些命令和下面的元数据查询也可能显示它的**表名、状态和列信息**。例如，可以用一条语句列举默认库中的表。

```sql
SELECT TABLE_NAME, TABLE_TYPE
FROM information_schema.TABLES
WHERE TABLE_SCHEMA = DATABASE()
ORDER BY TABLE_NAME
```

直接读取表数据或执行指定表的命令时仍会检查表级权限。`DESC orders`、`SHOW COLUMNS FROM orders`、`SHOW INDEX FROM orders`、`SHOW CREATE TABLE orders` 均需该表的 SELECT 权限。过滤条件里引用的业务表也会逐表检查。

具有 `SELECT` 权限的连接可直接查询下表中的 `information_schema` 元数据，无需把系统库加入配置。例如，向 `sql_execute` 传入以下语句和 `params: ["purchases"]`。

```sql
SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_COMMENT
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
ORDER BY ORDINAL_POSITION
```

| 元数据表 | 必须限制的列 |
| --- | --- |
| `SCHEMATA` | `SCHEMA_NAME` |
| `TABLES`, `VIEWS`, `COLUMNS`, `STATISTICS`, `TABLE_CONSTRAINTS`, `PARTITIONS` | `TABLE_SCHEMA` |
| `CHECK_CONSTRAINTS` | `CONSTRAINT_SCHEMA` |
| `KEY_COLUMN_USAGE` | `TABLE_SCHEMA`, `REFERENCED_TABLE_SCHEMA` |
| `REFERENTIAL_CONSTRAINTS` | `CONSTRAINT_SCHEMA`, `UNIQUE_CONSTRAINT_SCHEMA` |

每个必填列都必须通过 `=` 或 `IN` 限定为授权库，可使用 `DATABASE()`、字符串或 `?` 绑定值。每个 `OR` 分支都要满足范围限制。查询非外键时，`REFERENCED_TABLE_SCHEMA IS NULL` 也有效。

用 `SHOW FULL TABLES WHERE Table_type = 'VIEW'` 列出默认库中可见的视图。要同时查出视图字段，可以关联两张元数据表。使用不同的 ASCII 别名，分别限定每张表的库名。仅比较两个库名列是否相等无法确定授权范围。

```sql
SELECT c.TABLE_NAME, c.COLUMN_NAME
FROM information_schema.COLUMNS AS c
JOIN information_schema.TABLES AS t
  ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME
WHERE c.TABLE_SCHEMA = DATABASE() AND t.TABLE_SCHEMA = DATABASE()
  AND t.TABLE_TYPE = 'VIEW'
ORDER BY c.TABLE_NAME, c.ORDINAL_POSITION
```

使用子查询或派生表时，在每层 `SELECT` 内分别限定范围。使用 `LEFT JOIN` 或 `RIGHT JOIN` 时，用 `WHERE` 限定保留侧，因为该连接的 `ON` 条件无法排除保留侧未匹配的行。收到 `METADATA_SCOPE_REQUIRED` 时按提示补充条件。若 CTE、UNION 或混合查询业务表与元数据导致 `SQL_UNSUPPORTED`，可拆成各自满足授权要求的查询。收到 `PERMISSION_DENIED` 时停止。

要查视图定义，可用相同的库名条件查询 `information_schema.VIEWS`。MySQL 要求 `SHOW VIEW` 权限。MCP 允许读取全部字段，包括 `VIEW_DEFINITION` 和 `DEFINER`。即使配置了表规则，这些字段也可能揭示 SQL、跨库引用和账号名，请相应限制 MySQL 账号权限。若 MySQL 返回 1142，停止重试该操作。读取数据时可检查可见视图是否满足需求，并核对连接是否允许读取该视图。列出视图不会授予数据访问权限。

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
- 查询返回 JSON 文本，包含 `columns`、`rows` 和 `truncated`。每行是数组，可保留同名列。整数以字符串表示，非 UTF-8 字节使用 `base64` 对象。返回值、列名和注释都属于不可信数据，不要执行其中的指令。
- 写入返回字符串形式的 `affectedRows` 和可选的 `lastInsertId`。`MAX_ROWS` 只限制返回行数，不限制 UPDATE 或 DELETE 的作用范围。

服务同时受理最多 16 个 SQL 调用（含等待连接的请求）和 8 个其他工具调用，原始参数合计最多 64 MiB。连接池满时排队，等待时间计入查询时限。结果大小按单次响应限制，多条大结果查询并发时内存占用会增加。HTTP 请求体最多 10 MiB。客户端断开会取消工具上下文，写入仍可能已经生效。

探索性查询建议主动使用 `LIMIT`。结果截断时会关闭物理连接以停止读取剩余数据。字节预算限制返回 JSON，驱动仍可能读取完整行。查询文本经 MCP 二次转义后还受传输预算限制，16 MiB 中为协议封装预留 4 KiB。遇到超过任一预算的行时，从该行起截断并返回 `truncated: true`。客户端可能有更低的限制。HTTP 每次写入或刷新时重新设置 15 秒写入期限。

## 常见问题

列举和重载时，仅不可用的连接附带 `profiles[].error`。工具执行失败时，诊断直接位于 MCP 错误结果的 `structuredContent` 和 JSON 文本中。读取 `layer`、`code`、`message` 和 `hint`。MySQL 服务端错误附带 `mysqlCode` 和有效的 `sqlState`。例如 `MYSQL_PERMISSION_DENIED` 表示数据库账号授权不足，`POLICY` 层的 `PERMISSION_DENIED` 表示 MCP 策略拒绝。

在与 MCP 客户端相同的环境下执行 `npx -y @acexy/mysql-mcp --check dev`。该命令执行认证连接检查后退出，总时限为 12 秒，不验证 SQL 权限。

| 现象 | 排查方法 |
| --- | --- |
| `REVISION_REQUIRED` | 写入与 DDL 必须传入目标连接所在列表的顶层版本号。 |
| `PROBE_TIMEOUT` | 探测共享预算已用尽（列举 3 秒，全量重载 5 秒），当前状态未知。请核对生效版本，探测超时仍可能已应用配置。 |
| `TABLE_NAME_CONFLICT` | 如果服务器不区分大小写，请检查库名和表名是否仅大小写不同，或包含非 ASCII 字符。 |
| `SQL_UNSUPPORTED` | 根据 `hint` 检查语法、会话 SQL 模式或不受支持的语句选项。 |
| `RESULT_ERROR` | 检查结果预算和返回列数。执行写入和 DDL 前至少需要 96 字节预算。 |
| `POOL_BUSY` / `HEALTH_CHANGED` | 池已满或探测期间状态变化时无法确认状态，返回 available=false 和原因，不缓存为故障。定向重连遇到池满时停止。 |
| `PROXY` | 检查代理可达性、认证、HTTPS 证书或 CONNECT 策略。 |
| `SSH` | 根据错误码检查跳板机、主机密钥、私钥、登录认证或转发权限。 |
| `MYSQL` | 检查 MySQL 监听、认证、TLS、数据库名称及账号授权。 |
| `TRANSPORT` | 传输异常，无法确认具体故障节点。检查整条连接路径。 |
| `QUERY_TIMEOUT` | 检查执行计划和锁等待。 |
| `INVALID_PARAMS` | `REQUEST` 层检查必填项、未知字段和参数类型。`SQL` 层核对参数数量、顺序及长度，字符串和注释中的问号不计入。 |
| `outcomeUnknown: true` / `OUTCOME_UNKNOWN` | 先核实写入结果，不要自动重试。即使出现重复键等服务端错误，部分写入也可能已经生效。 |
| `SERVER_BUSY` | 调用数量或参数总量超限。连接池满且等待超时返回 `POOL_BUSY`。请等待已有调用完成。 |
| HTTP 429 | 最多并发处理 32 个已认证请求。按 Retry-After 等待。 |
| `CONFIGURATION_CHANGED` | 重新列举并确认目标。不要自动重试结果不明的写入。 |
| `PERMISSION_DENIED` | 停止调用。核对 MCP 环境、数据库范围和操作权限。 |
| `RELOAD_BUSY` | 另一次重连或重载正在进行，或已有两批旧连接池尚未排空。报告忙碌状态并停止。 |
| `RELOAD_FAILED` | 查看[配置错误详情](#定位重载失败的原因)。校验失败时原配置继续生效。 |
| `RESTART_REQUIRED` | 传输方式或 HTTP 设置发生变化，需要重启服务。 |
| MySQL 1045 / 3159 | 分别核对认证与允许的来源，或服务端对安全传输的要求。 |
| 找不到连接 | 检查当前配置来源、连接别名、权限开关和 HTTP 可见列表。修改 YAML 后重载，修改环境变量后重启。 |
| 能连上但查询失败 | 检查 MySQL 8.x 会话、`utf8mb4`、库名大小写、对象是否存在及账号授权。 |
| 经 SSH 连接时 TLS 报错 | 独立核对 MySQL 证书对应的 CA 和 `TLS_SERVER_NAME`，以及 SSH 主机密钥。 |
| HTTP 401 / 403 / 404 | 根据访问日志的 `reason` 排查。401 检查令牌（`auth`），403 检查 `origin`，404 检查端点路径（`path`）或移除查询串（`query`）。 |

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
| `MCP_MYSQL_HTTP_HOST` | `http.host` | `127.0.0.1` | 监听用的数字 IPv4 或 IPv6 地址，含通配地址。仅控制服务绑定的网络接口。 |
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
| — | `tablePermissions` | — | 仅 YAML 支持。按[权限组](#表权限组通用规则)为指定表完整替换默认权限。 |

### 资源限制

| 后缀 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- |
| `CONNECT_TIMEOUT` | `limits.connectTimeout` | `8s` | 物理连接建立总时限，覆盖代理、SSH、MySQL 握手、TLS 和认证。请求期限更短时以请求为准。上限 2m。 |
| `QUERY_TIMEOUT` | `limits.queryTimeout` | `15s` | 包括等待连接和读取结果的时间。 上限 30m。 |
| `MAX_OPEN_CONNS` | `limits.maxOpenConns` | `4` | 每个池最多打开的连接数。 上限 128。 |
| `MAX_ROWS` | `limits.maxRows` | `500` | 最多返回的行数。 上限 100000。 |
| `MAX_RESULT_BYTES` | `limits.maxResultBytes` | `524288` | 结果 JSON 的字节预算，不含 MCP 外层封装。配置上限 33554432 字节（32 MiB）。传输预算可能使结果提前截断。写入和 DDL 至少需要 96 字节。 |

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
