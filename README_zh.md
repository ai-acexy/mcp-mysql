<p align="center">
  <img src="https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/mysql-mcp-smile-v2.png" width="160" alt="MySQL MCP 标志，两个方形眼睛和一只弯成微笑的海豚组成对话框里的笑脸">
</p>

<h1 align="center">MySQL MCP Server</h1>

<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

[![npm 版本](https://img.shields.io/npm/v/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![npm 月下载量](https://img.shields.io/npm/dm/@acexy/mysql-mcp.svg?label=npm%20%E6%9C%88%E4%B8%8B%E8%BD%BD%E9%87%8F)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![PR 检查](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml/badge.svg?event=pull_request)](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml)
[![M8ven 评分](https://m8ven.ai/badge/mcp/ai-acexy-mcp-mysql-e2qpte?v=3467ac14e629787187377f05aaaaf06f)](https://m8ven.ai/mcp/ai-acexy-mcp-mysql-e2qpte?s=readme)

**让 Codex、Claude Desktop 等 MCP 客户端查询开发库、生产库和报表库，不必为每套环境单独启动一个 MCP 服务。** 每个连接默认只读，可分别限定允许访问的数据库和 SQL 操作。内网 MySQL 可通过代理或 SSH 跳板访问，无需给数据库开公网端口。

[快速开始](#快速开始) · [让 AI 配置](#让-ai-配置) · [完整配置指南](asserts/configuration.zh-CN.md) · [在 npm 查看](https://www.npmjs.com/package/@acexy/mysql-mcp)

## 核心亮点

### 开发可写，生产只读

一份配置支持 1–32 个连接。每个连接独立设置数据库账号、连接池、网络路径、库白名单和 SQL 权限。比如让 AI 对比开发库和生产库的表结构，而生产连接仍只允许读取。

| 连接别名 | 授权数据库 | 示例权限 | 典型用途 |
| --- | --- | --- | --- |
| `dev` | `shop_dev` | 查询、新增、修改 | 准备测试数据 |
| `prod` | `shop` | 只读 | 排查生产问题、对比表结构 |
| `reports` | `orders`、`users` | 只读 | 联查订单与用户 |

可以在**同一连接、同一实例**的授权库之间 JOIN，不能在一条 SQL 里跨实例联查。MCP 执行前检查 SQL 直接引用的库和所需权限；视图、触发器和外键级联仍由 MySQL 控制。请使用最小权限账号，不要用 MCP 的白名单替代数据库授权。[多连接示例](asserts/configuration.zh-CN.md#多连接与跨库联查) · [写入权限与授权边界](asserts/configuration.zh-CN.md#写入权限与结构变更)

### 连接内网库，不用手动维护 SSH 转发

每个连接可直连 MySQL，也可用 SOCKS5、HTTP(S) CONNECT、SSH 隧道或代理与 SSH 的组合。如果本机只能经代理访问跳板，而数据库只对跳板开放，可使用这条路径：

`MCP 客户端 → MySQL MCP → 代理 → SSH 跳板机 → MySQL`

生产连接请显式配置 `ssh.knownHosts` 校验跳板机身份，并按需启用 MySQL TLS（YAML 中设 `tls: true`）。省略 `ssh.knownHosts` 时会接受任意跳板机主机密钥；MySQL TLS 默认关闭，SSH 或 HTTPS 代理不会自动加密最后一跳。[代理与 SSH 配置](asserts/configuration.zh-CN.md#代理与跳板机)

### 保留复杂查询，参数不用手动转义

支持含 JOIN、子查询、CTE 和 UNION 的单条 SQL。通过预检后按原语句执行，不拆分、不追加 `LIMIT`。遇到 `O'Reilly`、分号、反斜杠或中文等输入，用 `?` 和 `params` 单独传值，不要拼接 SQL。参数只能绑定值，不能替代表名或列名；不支持或无法确认授权的语句会被拒绝。[SQL 示例及限制](asserts/configuration.zh-CN.md#查询语句与返回结果)

## 快速开始

下面用 Codex、YAML 和本地 MySQL 跑通一次只读查询。npm 启动器需要 Node.js 20+，并启用 npm 可选依赖。先运行：

```sh
npx -y @acexy/mysql-mcp --version
```

- macOS 或 Linux（x64、ARM64），或 Windows x64。在 Windows 上连接 SSH 时请使用私钥文件，暂不支持 Windows 原生 SSH Agent 命名管道。
- MySQL 8.x，使用 `utf8mb4`。建议使用最小权限的专用账号。

### YAML 配置文件

在 Codex 的 `config.toml` 中添加以下配置。YAML 路径必须是绝对路径。请在本机私有文件中填入凭据，不要提交到版本库。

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

### 验证连接

首次配置后启动 MCP 服务，确认客户端能发现[对应工具](#mcp-工具)，然后让助手执行一次只读查询。

> 用 dev 连接查看当前数据库，并列出其中的表。

你应该能看到 `shop_dev` 和它的表。

### 添加更多连接

YAML 模式下，在 `databases` 中增加连接后调用 `reload_database`。环境变量模式下，在 `MCP_MYSQL_PROFILES` 中用逗号列出需要的别名，例如 `dev,test,prod,reports`。每个别名单独配置主机、库名和账号，例如测试环境使用 `MCP_MYSQL_TEST_` 前缀。查看[多连接完整配置](asserts/configuration.zh-CN.md#多连接与跨库联查)。

所有连接默认只读。开放写入前请先查看[写入条件](asserts/configuration.zh-CN.md#写入权限与结构变更)。

## 让 AI 配置

把下面这段话复制给你的 AI 助手。它会根据当前客户端生成配置，并告诉你在哪里填写密码。请勿在聊天中发送密码或私钥。

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for my current client. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list authorized profiles and databases.
```

如果助手无法打开链接，请将[英文配置提示词](asserts/agent-setup.md)全文复制给它。

## 环境变量直配

适用于希望由客户端管理配置的场景。环境变量修改后需重启 MCP 服务。

<details>
<summary>查看 Codex 和 Claude Desktop 配置</summary>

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

</details>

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

## 运行方式与配置更新

默认使用 stdio。也可使用[仅监听回环地址的 Streamable HTTP](asserts/configuration.zh-CN.md#本地服务与令牌认证)，通过 Bearer 令牌开放指定连接。同一令牌的持有者共享权限。

修改 YAML 后调用 `reload_database`，即可在不重启 MCP 服务的情况下增删连接或调整数据库范围和 SQL 权限。重载成功表示有效配置已生效，不保证每个数据库都能连通，请查看各连接的状态。环境变量直配和 HTTP 传输设置变更需要重启服务。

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
