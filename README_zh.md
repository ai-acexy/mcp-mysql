<h1 align="center">MySQL MCP Server</h1>

<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

**一个 MCP 服务，连接多个 MySQL 实例。** 让 AI 只读生产库、按需修改开发库，还能通过代理和 SSH 跳板访问内网数据库。

[在 npm 查看](https://www.npmjs.com/package/@acexy/mysql-mcp) · [让 AI 配置](#让-ai-配置) · [手动配置](#快速开始) · [完整配置指南](asserts/configuration.zh-CN.md)

## 让 AI 配置

把下面这段话复制给你的 AI 助手。它会根据当前客户端生成配置，并告诉你在哪里填写密码。请勿在聊天中发送密码或私钥。

```text
请阅读 https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
为我当前使用的 AI 客户端配置 MySQL MCP。优先使用项目级配置，保留已有服务。
默认只读，缺少连接信息时先问我。配置完成后，列出可用工具和各自能访问的数据库。
```

如果助手无法打开链接，请将[英文配置提示词](asserts/agent-setup.md)全文复制给它。

## 一个服务如何管理多个连接

每个服务可以配置 **1–32 个连接**。下表展示了同一个服务中的三种访问方式。

| 连接 | AI 可用的工具 | 授权数据库 | 示例权限 |
| --- | --- | --- | --- |
| 开发 | `mysql_dev_execute` | `shop_dev` | 查询、新增、修改 |
| 生产 | `mysql_prod_execute` | `shop` | 只读 |
| 报表 | `mysql_reports_execute` | `orders,users` | 只读，可跨库联查 |

- **库级访问控制** — 即使账号拥有更多权限，服务端仍会检查 JOIN、子查询、CTE 和 UNION 中引用的库是否在当前工具的授权范围内。
- **默认只读** — 查询、新增、修改、删除和 DDL 五项权限，按连接独立开关。
- **代理与 SSH 串联** — 支持 SOCKS5、HTTP CONNECT、HTTPS CONNECT 和 SSH 隧道，也可以通过代理连接跳板机。链路失败不会回退直连。
- **两种启动方式** — 默认使用 stdio，也可通过带令牌认证的本地 Streamable HTTP 服务开放指定工具。
- **独立资源限制** — 每个连接池默认最多 4 个连接，查询超时 15 秒，最多返回 500 行。

## 运行要求

- macOS 或 Linux（x64、ARM64），或 Windows x64。在 Windows 上连接 SSH 时请使用私钥文件，暂不支持 Windows 原生 SSH Agent 命名管道。
- MySQL 8.x，使用 `utf8mb4` 和 InnoDB 基础表。建议使用最小权限的专用账号。

## 快速开始

安装 Node.js 20 或更高版本，并保留 npm 可选依赖。选择对应客户端的配置，客户端会通过 `npx -y @acexy/mysql-mcp` 启动服务。

以下示例连接 `127.0.0.1:3306` 上的 `shop_dev`。请替换库名和账号。连接远程数据库时，删除 `MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS`，保留默认的 TLS 校验。

### Codex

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
MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS = "true"
```

### Claude Desktop 等使用 JSON 的客户端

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
        "MCP_MYSQL_DEV_PASSWORD": "YOUR_DEV_PASSWORD",
        "MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS": "true"
      }
    }
  }
}
```

### 验证连接

重启客户端后，可以用下面这句话验证连接。

> 用 `mysql_dev_execute` 查看当前数据库，并列出这个库里的表。

你应该能看到 `shop_dev` 和它的表。

### 添加更多连接

在 `MCP_MYSQL_PROFILES` 中用逗号列出需要的别名，例如 `dev,test,prod,reports`。每个别名单独配置主机、库名和账号，例如测试环境使用 `MCP_MYSQL_TEST_` 前缀。查看[多连接完整配置](asserts/configuration.zh-CN.md#多连接与跨库联查)。

所有连接默认只读。开放写入前请先查看[写入条件](asserts/configuration.zh-CN.md#写入权限与结构变更)。

## 使用指南

[打开完整中文配置指南](asserts/configuration.zh-CN.md)

- [多连接与跨库联查](asserts/configuration.zh-CN.md#多连接与跨库联查)
- [写入权限与 DDL 限制](asserts/configuration.zh-CN.md#写入权限与结构变更)
- [代理与 SSH 隧道](asserts/configuration.zh-CN.md#代理与跳板机)
- [Streamable HTTP 与身份认证](asserts/configuration.zh-CN.md#本地服务与令牌认证)
- [环境变量与默认值](asserts/configuration.zh-CN.md#环境变量与默认值)
- [查询语句与返回结果](asserts/configuration.zh-CN.md#查询语句与返回结果)
- [旧版配置文件](asserts/configuration.zh-CN.md#旧版配置文件)
- [常见问题](asserts/configuration.zh-CN.md#常见问题)

## MCP 工具

每个 `mysql_{profile}_execute` 工具接收一条 SQL 和可选的字符串参数列表。工具名决定使用哪个连接。

```json
{
  "sql": "SELECT DATABASE() AS current_db, ? AS message",
  "params": ["hello"]
}
```

服务端将参数值绑定到 `?` 占位符。查看[支持的 SQL 和返回格式](asserts/configuration.zh-CN.md#查询语句与返回结果)。使用[旧版 JSON 配置文件](asserts/configuration.zh-CN.md#旧版配置文件)时，仍提供 `mysql_profiles` 和 `mysql_query`。

## 许可证

本项目采用 Apache 许可证 2.0 版。查看[许可证英文原文](LICENSE)。
