# MCP 接入说明

MoviePilot Neo 内置生产级 MCP（Model Context Protocol）服务端，外部 AI Agent 与 MCP 客户端（Claude Desktop / Claude Code / Cursor / Codex / MCP Inspector 等）可通过标准 JSON-RPC 2.0 over Streamable HTTP 调用影视识别、站源检索、订阅（含综艺衍生内容）、下载、整理预览、站点/工作流与结构化日志排查能力。

## 连接与认证

| 配置项 | 值 |
| --- | --- |
| 服务地址 | `https://<后端地址>/api/v1/mcp`（反向代理有前缀时需一并保留） |
| 传输方式 | Streamable HTTP（`POST /api/v1/mcp` JSON-RPC 2.0；`GET /api/v1/mcp` 返回 `405`；`DELETE /api/v1/mcp` 返回 `204`） |
| 认证方式（三选一） | `X-API-KEY: <API_TOKEN>`、`Authorization: Bearer <API_TOKEN>` 或 `?apikey=<API_TOKEN>` |
| 协议版本 | `2025-11-25`、`2025-06-18`、`2024-11-05`（按客户端请求自动协商） |
| 支持能力 | `tools`（含 `annotations` 与 `structuredContent`）、`resources`（只读）、`prompts`、`ping`、`notifications/*` |

> 工具命名兼容：规范工具名使用点号（如 `media.search`），同时 `tools/call` 与 `/tools/{name}` 透明兼容下划线别名（如 `media_search`），适配仅允许 `[a-zA-Z0-9_-]` 的客户端框架。

## 客户端配置示例

```json
{
  "mcpServers": {
    "moviepilot": {
      "type": "http",
      "url": "http://127.0.0.1:3001/api/v1/mcp",
      "headers": {
        "Authorization": "Bearer <你的 API_TOKEN>"
      }
    }
  }
}
```

## 工具清单（共 22 个）

| 分组 | 工具名 | 性质 | 说明 |
| --- | --- | :---: | --- |
| 媒体识别与库存 | `media.search` | 只读 | 按标题搜索媒体信息，返回 TMDB/豆瓣/Bangumi ID 与初步解析的 `content_variant` |
| | `media.recognize` | 只读 | 识别种子标题/副标题/路径，返回完整元数据（含 `content_variant`/`part`/编码/制作组）与匹配媒体 |
| | `media.exists` | 只读 | 检查指定影视或季在 Emby/Jellyfin/Plex 媒体库中的入库状态与已存在集数 |
| 站源资源检索 | `torrent.search` | 只读 | 按 TMDB/豆瓣/Bangumi ID 或关键词检索站点种子，返回体积、做种、促销、链接与 `content_variant` |
| 订阅管理 | `subscribe.list` | 只读 | 查询订阅列表，支持 `state`/`type`/`keyword`/`compact`/`limit` 筛选与精简投影 |
| | `subscribe.add` | 写 | 添加订阅，支持 `include_variants`、`include_variant_types`、`best_version`、`filter_groups`、`episode_group` 等 |
| | `subscribe.update` | 写 | 按 `id` 更新订阅状态（暂停/恢复）及内容变体、清晰度、正则、规则组等策略 |
| | `subscribe.search` | 写 | 在后台立即触发单条订阅或全部运行中订阅执行站点搜索 |
| | `subscribe.delete` | 高危删除 | 按 `id` 删除订阅并广播 `SubscribeDeleted` 事件 |
| 下载管理 | `download.list` | 只读 | 查询正在下载的任务列表 |
| | `download.add` | 写 | 手动添加种子 URL、磁力链或 Base64 种子内容下载并自动识别媒体 |
| | `download.control` | 高危删除 | 控制下载任务：`start` / `stop` / `delete` |
| | `download.history` | 只读 | 分页查询近期下载历史记录 |
| 整理与重命名 | `transfer.preview` | 只读 | 按当前重命名格式与分类配置预览整理目标目录、文件名与 `content_variant` |
| | `transfer.history` | 只读 | 分页查询整理历史，支持 `title` 与 `status=false` 快速排查整理失败 |
| | `transfer.queue` | 只读 | 查询当前待整理/整理中队列 |
| | `transfer.run` | 写 | 在后台立即触发下载器已完成文件扫描与整理 |
| 站点与工作流 | `site.list` | 只读 | 列出站点启用状态、优先级与流控配置（已脱敏，不含 Cookie/Token） |
| | `workflow.list` | 只读 | 查询全部工作流及触发器/运行结果 |
| | `workflow.run` | 写 | 按工作流 `id` 立即触发执行 |
| 系统与诊断 | `system.status` | 只读 | 版本、订阅数、下载中任务数、启用站点数、整理队列、重命名变体支持与 Rust 加速状态 |
| | `system.logs` | 只读 | 按 `scope`/`level`/`q`/`subscribe_id`/`workflow_id` 查询结构化日志 |

## 只读资源（`resources/list` · `resources/read`）

| URI | 说明 |
| --- | --- |
| `moviepilot://system/status` | 系统运行状态摘要 |
| `moviepilot://subscribes/active` | 运行中（`R`）订阅精简列表 |
| `moviepilot://sites/status` | 站点启用与流控概览（已脱敏） |
| `moviepilot://logs/errors` | 最近 30 条 WARNING 及以上结构化日志 |

## 提示词模板（`prompts/list` · `prompts/get`）

- `diagnose_subscribe`：排查指定影视/综艺订阅未下载、漏集或衍生筛选异常。
- `search_and_subscribe`：按标准流程搜索 TMDB 身份、检查媒体库后创建订阅。
- `check_transfer_failures`：排查近期文件整理失败或重命名冲突原因。

## REST 便捷入口

同样支持 `X-API-KEY`、`Authorization: Bearer` 与 `?apikey=` 认证：

- `GET /api/v1/mcp/tools`：工具列表（含 `annotations`）
- `GET /api/v1/mcp/tools/{name}`：工具详情（兼容下划线别名）
- `POST /api/v1/mcp/tools/call`：调用工具，请求体 `{"tool_name": "...", "arguments": {...}}`
- `GET /api/v1/mcp/resources`：只读资源列表
- `GET /api/v1/mcp/prompts`：提示词模板列表
