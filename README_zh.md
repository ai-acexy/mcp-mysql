<p align="center">
  <img src="https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/mysql-mcp-smile-v2.png" width="160" alt="MySQL MCP 标志，两个方形眼睛和一只弯成微笑的海豚组成对话框里的笑脸">
</p>

<h1 align="center">MySQL MCP Server</h1>

<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

[![npm 版本](https://img.shields.io/npm/v/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![npm 月下载量](https://img.shields.io/npm/dm/@acexy/mysql-mcp.svg?label=npm%20%E6%9C%88%E4%B8%8B%E8%BD%BD%E9%87%8F)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![PR 检查](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml/badge.svg?event=pull_request)](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml)
[![M8ven 评分](https://m8ven.ai/badge/mcp/ai-acexy-mcp-mysql-e2qpte?v=3467ac14e629787187377f05aaaaf06f)](https://m8ven.ai/mcp/ai-acexy-mcp-mysql-e2qpte?s=readme)

**一个 MCP 服务连接多个 MySQL 实例，按环境控制可访问的数据库和 SQL 权限。**

[在 npm 查看](https://www.npmjs.com/package/@acexy/mysql-mcp) · [让 AI 配置](#让-ai-配置) · [手动配置](#快速开始) · [完整配置指南](asserts/configuration.zh-CN.md)

## 核心亮点

- **无需重启 Agent 即可热更新** — 修改 [YAML 配置](asserts/configuration.zh-CN.md#yaml)后，调用 `reload_database` 即可在当前会话中增删连接、切换数据库或调整权限。
- **一个 MCP 服务连接多个实例** — 用一份配置管理 1–32 个连接，分别设置账号、连接池和访问权限。
- **按连接限定数据库范围** — 每个连接可授权多个库，允许在同一连接的授权范围内跨库联查。
- **默认只读，按需授权** — 每个连接可独立控制查询、新增、修改、删除和 DDL 权限。
- **执行前预检 SQL** — 服务在向 MySQL 发送语句前，用 Vitess 解析 SQL，核对直接引用的数据库和所需操作权限。无法确认授权时，服务会拒绝整条语句。例如，`INSERT … SELECT` 需要同时具备新增和查询权限，嵌套子查询中直接引用的库也须在授权范围内。
- **复杂 SQL 原样执行** — 支持 JOIN、子查询、CTE 和 UNION，通过校验的 SQL 不会被拆分或追加 `LIMIT`。
- **参数绑定防止值注入** — 用 `?` 和 `params` 单独传值，保留引号、分号、反斜杠、中文和表情符号，无需手动拼接 SQL。
- **代理与 SSH 隧道** — 支持 SOCKS5、HTTP CONNECT、HTTPS CONNECT 和 SSH，也可[通过代理连接 SSH 跳板机](asserts/configuration.zh-CN.md#代理与跳板机)。
- **两种传输方式** — 默认使用 stdio，也可通过带令牌认证的本地 Streamable HTTP 服务开放指定连接。

> **0.1.4 新增** — 在授权范围内查询时可使用 `JSON_TABLE` 和 `JSON_VALUE`。

### 多连接示例

以下三个连接可以在同一服务中使用。

| 连接 | 连接别名 | 授权数据库 | 示例权限 |
| --- | --- | --- | --- |
| 开发 | `dev` | `shop_dev` | 查询、新增、修改 |
| 生产 | `prod` | `shop` | 只读 |
| 报表 | `reports` | `orders,users` | 只读，可跨库联查 |

## 让 AI 配置

把下面这段话复制给你的 AI 助手。它会根据当前客户端生成配置，并告诉你在哪里填写密码。请勿在聊天中发送密码或私钥。

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for my current client. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list authorized profiles and databases.
```

如果助手无法打开链接，请将[英文配置提示词](asserts/agent-setup.md)全文复制给它。

## 运行要求

- macOS 或 Linux（x64、ARM64），或 Windows x64。在 Windows 上连接 SSH 时请使用私钥文件，暂不支持 Windows 原生 SSH Agent 命名管道。
- MySQL 8.x，使用 `utf8mb4`。建议使用最小权限的专用账号。

**授权边界**：MCP 检查 SQL 直接引用的数据库和操作权限。授权库内的视图可以查询。视图读取的其他库、触发器和外键级联由 MySQL 控制，请审查对象定义及账号权限。

## 快速开始

两种配置方式都支持多连接和按连接授权。需要在会话中更新连接时，选 **YAML 配置文件**。由客户端管理连接参数时，选 **环境变量直配**，修改后重启 MCP 服务。

使用 Node.js 20 或更高版本，启用 npm 可选依赖。运行 `npx -y @acexy/mysql-mcp --version` 验证安装。npm 会自动选择当前平台的二进制文件。

所有连接路径默认关闭 MySQL TLS。远程连接建议设置 `tls: true` 或 `MCP_MYSQL_DEV_TLS_ENABLED = "true"`。即使使用 SSH 或 HTTPS 代理，最后一跳也可能未加密。

### YAML 配置文件

在 Codex 的 `config.toml` 中填写私有配置文件的绝对路径。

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

只需这一个 MCP 配置变量。服务端忽略其他 MCP 配置，路径为空或文件无效时启动失败，不回退到环境直配。初次启动后，调用 `list_database_profiles` 查看可用环境和版本。编辑文件后，明确要求助手执行 `reload_database`。成功时即可使用返回的完整列表和新版本，无需重启客户端。

### 环境变量直配

省略 `MCP_MYSQL_CONFIG_YAML`，从以下两个客户端示例中任选一个。替换库名和账号，在私有配置中提供密码。

#### Codex

将以下内容加入 `config.toml`。示例在本机私有配置中直接填写测试密码。如果配置会被共享，请删除密码行，在 `[mcp_servers.mysql]` 下添加 `env_vars = ["MCP_MYSQL_DEV_PASSWORD"]`，并在启动 Codex 的环境中设置该变量。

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

#### Claude Desktop 等使用 JSON 的客户端

将下面的 `mysql` 条目合并到客户端的 `mcpServers` 中。请在本机填写密码，勿将真实凭据提交到版本库。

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

### 验证连接

首次配置后启动 MCP 服务，确认客户端能发现[对应工具](#mcp-工具)，然后让助手执行一次只读查询。

> 用 dev 连接查看当前数据库，并列出其中的表。

你应该能看到 `shop_dev` 和它的表。

### 添加更多连接

YAML 模式下，在 `databases` 中增加连接后调用 `reload_database`。环境变量模式下，在 `MCP_MYSQL_PROFILES` 中用逗号列出需要的别名，例如 `dev,test,prod,reports`。每个别名单独配置主机、库名和账号，例如测试环境使用 `MCP_MYSQL_TEST_` 前缀。查看[多连接完整配置](asserts/configuration.zh-CN.md#多连接与跨库联查)。

所有连接默认只读。开放写入前请先查看[写入条件](asserts/configuration.zh-CN.md#写入权限与结构变更)。

## 使用指南

[打开完整中文配置指南](asserts/configuration.zh-CN.md)

- [多连接与跨库联查](asserts/configuration.zh-CN.md#多连接与跨库联查)
- [写入权限与 DDL 限制](asserts/configuration.zh-CN.md#写入权限与结构变更)
- [代理与 SSH 隧道](asserts/configuration.zh-CN.md#代理与跳板机)
- [Streamable HTTP 与身份认证](asserts/configuration.zh-CN.md#本地服务与令牌认证)
- [环境变量、YAML 字段与默认值](asserts/configuration.zh-CN.md#环境变量与默认值)
- [查询语句与返回结果](asserts/configuration.zh-CN.md#查询语句与返回结果)
- [YAML 配置与热重载](asserts/configuration.zh-CN.md#yaml)
- [常见问题](asserts/configuration.zh-CN.md#常见问题)

具有 `SELECT` 权限的连接可使用 [information_schema 查询表结构](asserts/configuration.zh-CN.md#表结构查询)，范围限定在该连接的授权库内。

## MCP 工具

使用 `list_database_profiles` 查看可用环境和权限，再调用 `sql_execute`。YAML 模式额外提供 `reload_database`，重载成功后直接使用返回的完整授权列表 `profiles` 和版本 `revision`。详见[文件配置](asserts/configuration.zh-CN.md#yaml)。

```json
{
  "profile": "dev",
  "revision": 1,
  "sql": "SELECT DATABASE() AS current_db"
}
```

请将 `1` 替换为最近响应中的 `revision`。每次启动随机生成初始版本号。写入和 DDL 必须传入最新版本号，查询也建议传入。固定 SQL 可直接执行，省略 `params`。动态值或不可信的输入用不加引号的 `?` 占位，按顺序放入 `params` 字符串数组。连续查询或切换已知连接时，复用最近一次列举或重载返回的列表及版本。连接状态缓存 30 秒，重载会强制重新探测。如果重载响应丢失，请重新列举以确认当前版本。

查看各连接的 `available` 和失败时的 `error` 对象（`layer`、`code`、`message`、`hint`）。当 `status` 为 `unknown` 时，`available: false` 表示暂时无法确认连接状态，请稍后再检查。单个连接不可用不影响其他连接。

## 许可证

本项目采用 Apache 许可证 2.0 版。查看[许可证英文原文](LICENSE)。
