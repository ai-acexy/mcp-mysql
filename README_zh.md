<p align="center">
  <img src="asserts/mysql-mcp-logo.png" width="160" alt="MySQL MCP 标志，两个方形眼睛和一只弯成微笑的海豚组成对话框里的笑脸">
</p>

<h1 align="center">MySQL MCP Server</h1>

<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

[![npm 版本](https://img.shields.io/npm/v/@acexy/mysql-mcp.svg)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![npm 月下载量](https://img.shields.io/npm/dm/@acexy/mysql-mcp.svg?label=npm%20%E6%9C%88%E4%B8%8B%E8%BD%BD%E9%87%8F)](https://www.npmjs.com/package/@acexy/mysql-mcp)
[![PR 检查](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml/badge.svg?event=pull_request)](https://github.com/ai-acexy/mcp-mysql/actions/workflows/package-check.yml)
[![M8ven 评分](https://m8ven.ai/badge/mcp/ai-acexy-mcp-mysql-e2qpte?v=3467ac14e629787187377f05aaaaf06f)](https://m8ven.ai/mcp/ai-acexy-mcp-mysql-e2qpte?s=readme)

**MySQL MCP 让 AI 助手在当前对话中热更新数据库连接，执行前严格检查 SQL 权限，并通过代理、SSH 或两者组合访问内网 MySQL。一个服务最多配置 32 个连接。**

[快速开始](#快速开始) · [配置指南](asserts/configuration.zh-CN.md) · [npm](https://www.npmjs.com/package/@acexy/mysql-mcp)

## WHY

### 1. 排查还没结束，又要临时加一个库

你正在让 AI 对比开发和生产的表结构，发现还需要查测试库。不用回去改客户端的 MCP 配置，也不用重新开对话。把测试库写进同一份 YAML，让助手调用 `reload_database`，它便能拿到更新后的连接列表，在原对话里继续。

新增、删除连接，切换地址或账号，调整授权库、读写权限和连接路径，都能用这种方式更新。**保存文件后需要主动触发热重载。** 修改 MCP 传输方式或 HTTP 服务设置仍需重启。 [热重载细节](asserts/configuration.zh-CN.md#工具调用与热重载)

### 2. 生产库默认只读，只给少数表开放写入

例如你只想让 AI 查询生产实例的 `orders` 库，不允许更新，也不允许读其他库。MCP 在把 SQL 发给 MySQL 之前，检查单条语句直接引用的数据库和所需操作权限。**默认只读**，可按连接单独授权 SELECT、INSERT、UPDATE、DELETE 和 DDL。服务会检查嵌套查询和组合语句涉及的每项权限，无法确认授权就拒绝整条 SQL。

例如，允许 AI 查询商品、更新订单、向审计表追加记录。在支持 [YAML 表权限组](asserts/configuration.zh-CN.md#单库表权限)的服务端，组内权限完整替换指定表的默认权限，未列出的表继续继承默认权限。视图、触发器和外键级联由 MySQL 控制，请使用最小权限账号并了解[授权边界](asserts/configuration.zh-CN.md#授权边界)。

### 3. 能到代理，却不能直接连数据库或跳板机

本地库可以直连，受限网络里的库可以走 SOCKS5、HTTP CONNECT、HTTPS CONNECT 或 SSH；如果本机只能经代理访问跳板机，不用另起 SSH 转发进程，直接在同一连接里把两段拼起来：

`MySQL MCP → 代理 → SSH 跳板机 → MySQL`

路由连接失败时不会自动退回直连。生产环境请配置 SSH 主机密钥校验，并根据链路启用 MySQL TLS；代理或 SSH 不会自动加密数据库最后一跳。[代理与 SSH 配置](asserts/configuration.zh-CN.md#代理与跳板机)

### 4. 有多套环境，但不想每个库配一个 MCP

开发、测试、生产、报表都可以放在一份 YAML 里。一个 MCP 进程最多管理 **32 个命名连接（profile）**，每个连接独立设置账号、网络路径、连接池和权限。让 AI 用 `dev` 准备测试数据、用 `prod` 只读排查、用 `reports` 做报表，不用在客户端登记三套 MCP。

上限按连接配置计，不是按 schema 计。同一个连接可授权同一 MySQL 实例的多个库，但不支持一条 SQL 跨实例 JOIN。[多连接与跨库联查](asserts/configuration.zh-CN.md#多连接与跨库联查)

## 快速开始

希望直接在客户端填写参数，可以使用[只用环境变量的 JSON 或 TOML 示例](asserts/configuration.zh-CN.md#只用环境变量)。需要热重载或表级权限时，按下面的步骤配置 YAML。

需要 Node.js 20+，并启用 npm 可选依赖。使用 MySQL 8.x 和最小权限账号。请妥善保管 YAML 文件，避免将凭据提交到代码仓库。

### 用 `gen` 交互生成 `mysql.yaml`

在私有目录中使用 `npx` 启动[交互式配置生成器](asserts/configuration.zh-CN.md#gen)。

```sh
npx -y @acexy/mysql-mcp gen
```

1. 选择连接数量，逐个输入连接名称和授权库名。多个库名用逗号分隔。
2. 选择默认权限，按需为指定表设置独立权限。单库只读场景只需输入连接名 `dev` 和库名 `shop_dev`，其余问题按回车即可。
3. 核对权限预览并确认。生成器会在当前目录创建 `mysql.yaml`，输出文件的绝对路径。已有文件不会被覆盖。
4. 打开文件，为每个连接补全 `host`、`user` 和 `password`。端口不是 3306 时再填写 `port`。生成过程离线运行，不会询问凭据。

可用 `--output mysql-dev.yaml` 指定文件名。提示语言默认跟随系统，中文地区统一使用简体中文，其他语言使用英文。也可用 `--lang zh` 或 `--lang en` 手动切换。

### 也可以手动创建文件

将下方示例保存为 `mysql.yaml`，按实际情况替换示例值。

```yaml
databases:
  dev:
    host: 127.0.0.1
    database: shop_dev
    user: shop_reader
    password: "YOUR_DEV_PASSWORD"
```

### 给 Agent 注册一次

以下命令适用于 macOS/Linux。将示例路径替换为 `gen` 输出的绝对路径或手动创建的文件路径。启动服务时去掉 `gen`。客户端只保存 YAML 路径。

**Codex**

```sh
codex mcp add mysql --env "MCP_MYSQL_CONFIG_YAML=$HOME/.config/mysql-mcp/mysql.yaml" -- npx -y @acexy/mysql-mcp
```

**Claude Code**（`local`：仅当前项目、当前用户）

```sh
claude mcp add --scope local --env "MCP_MYSQL_CONFIG_YAML=$HOME/.config/mysql-mcp/mysql.yaml" --transport stdio mysql -- npx -y @acexy/mysql-mcp
```

**Claude Desktop / 兼容 JSON 的客户端**：展开下方示例，将 `mysql` 条目合并进现有 `mcpServers`。

<details>
<summary>查看 YAML 模式 JSON 配置</summary>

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

### 验证连接并试一次热重载

首次在客户端加载 MCP 后，先请助手列出连接，再用 `dev` 执行 `SELECT DATABASE()`。之后在同一份 YAML 里增加一个连接，让助手调用 `reload_database` 并检查新连接状态。日常改数据库连接时，不需要再运行注册命令。

## 让 AI 配置

把下面这段话复制给你的 AI 助手。它会根据当前客户端生成配置，并告诉你在哪里填写密码。请勿在聊天中发送密码或私钥。

```text
Read https://raw.githubusercontent.com/ai-acexy/mcp-mysql/main/asserts/agent-setup.md
Configure MySQL MCP for my current client. Prefer project settings and preserve existing servers.
Start with read-only access. Ask for missing connection details, then list authorized profiles and databases.
```

如果助手无法打开链接，请将[英文配置提示词](asserts/agent-setup.md)全文复制给它。

## 使用指南

[完整中文配置指南](asserts/configuration.zh-CN.md) · [English](asserts/configuration.md)

| 配置专题 | 示例场景 |
| --- | --- |
| [只用环境变量](asserts/configuration.zh-CN.md#只用环境变量) | 在 JSON 或 TOML 中直接配置只读连接。 |
| [交互生成配置](asserts/configuration.zh-CN.md#gen) | 用 `gen` 选择授权数据库和权限，生成 YAML 文件。 |
| [指定 YAML 文件](asserts/configuration.zh-CN.md#yaml) | 在客户端指定私有文件路径，后续按需热重载。 |
| [整库权限](asserts/configuration.zh-CN.md#整库权限) | 开发库允许更新，生产库只读。 |
| [单库表权限](asserts/configuration.zh-CN.md#单库表权限) | 为同一个库中的一批表设置例外权限。 |
| [多库表权限](asserts/configuration.zh-CN.md#多库表权限) | 跨库共用权限组，或为不同库的同名表分别授权。 |
| [默认拒绝](asserts/configuration.zh-CN.md#默认拒绝) | 只开放明确列出的表。 |
| [热重载错误定位](asserts/configuration.zh-CN.md#定位重载失败的原因) | 根据字段路径和行号查找冲突规则。 |

- [多连接与跨库联查](asserts/configuration.zh-CN.md#多连接与跨库联查)
- [写入权限与 DDL 限制](asserts/configuration.zh-CN.md#写入权限与结构变更)
- [代理与 SSH 隧道](asserts/configuration.zh-CN.md#代理与跳板机)
- [Streamable HTTP 与身份认证](asserts/configuration.zh-CN.md#本地服务与令牌认证)
- [环境变量、YAML 字段与默认值](asserts/configuration.zh-CN.md#环境变量与默认值)
- [查询语句与返回结果](asserts/configuration.zh-CN.md#查询语句与返回结果)
- [常见问题](asserts/configuration.zh-CN.md#常见问题)

具有 SELECT 权限的连接可在授权库内[查询表结构](asserts/configuration.zh-CN.md#表结构查询)。可以看到表名，仍可能没有读取表数据的权限。

## 运行方式与配置更新

默认使用 stdio。启用 [Streamable HTTP](asserts/configuration.zh-CN.md#本地服务与令牌认证) 后默认监听 `127.0.0.1`，可通过 `http.host` 指定其他 IP。同一 Bearer 令牌的持有者共享权限。跨主机访问时请使用 TLS 或加密隧道。

修改 YAML 后调用 `reload_database`，即可在不重启 MCP 服务的情况下增删连接或调整数据库范围和 SQL 权限。重载成功表示有效配置已生效，不保证每个数据库都能连通，请查看各连接的状态。环境变量直配和 HTTP 传输设置变更需要重启服务。

## MCP 工具

使用 `list_database_profiles` 查看可用环境和权限，再调用 `sql_execute`。YAML 模式额外提供 `reload_database`，重载成功后直接使用返回的完整授权列表 `profiles` 和版本 `revision`。详见[文件配置](asserts/configuration.zh-CN.md#yaml)。

只重连 `dev` 时，用当前版本号替换 `1`，向 `reload_database` 传入 `{"profile":"dev","revision":1}`。定向重连保留当前配置和版本。临时网络故障阻塞任务时，助手可自主尝试一次。只有需要应用整份 YAML 的改动时才传 `{}`。

```json
{
  "profile": "dev",
  "revision": 1,
  "sql": "SELECT DATABASE() AS current_db"
}
```

请将 `1` 替换为最近响应中的 `revision`。每次启动随机生成初始版本号。写入和 DDL 必须传入最新版本号，查询也建议传入。固定 SQL 可直接执行，省略 `params`。动态值或不可信的输入用不加引号的 `?` 占位，按顺序放入 `params` 字符串数组。连续查询或切换已知连接时，复用最近一次列举或重载返回的列表及版本。连接状态缓存 30 秒，全量重载时所有连接的并行探测共享 5 秒预算。如果响应丢失，请列举一次确认当前版本。

查看各连接的 `available` 和失败时的 `error` 对象（`layer`、`code`、`message`、`hint`）。当 `status` 为 `unknown` 时，`available: false` 表示暂时无法确认连接状态，请稍后再检查。单个连接不可用不影响其他连接。

## 许可证

本项目采用 Apache 许可证 2.0 版。查看[许可证英文原文](LICENSE)。
