# MoviePilot-Neo-Go Plugin API v1 完整开发规范（AI-Friendly Single-File Spec）

> **适用版本**：MoviePilot-Neo-Go `v2.x`（`api_version: 1`）
> **运行形态**：一期统一采用 `runtime: binary`（独立子进程 + Unix Domain Socket 双向 HTTP/JSON 通信；任何语言只要实现本协议均可开发，Go 开发者推荐使用 `github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`）。
> **架构红线**：插件**严禁**直连宿主 SQLite/PostgreSQL 数据库、**严禁**读取宿主 `app.env` 或站点 Cookie / 115 凭据 / Emby API Key / TMDB Key；全部受权能力必须经由宿主 UDS `/host/v1/*` 能力桥按「`manifest.yaml` 声明 ∩ 用户授权快照」最小权限原则调用。

---

## 1. 信任模型与安全隔离

| 信任等级 | 来源判定 | 包完整性校验 | 自定义前端执行方式 | 安装提示 |
|---|---|---|---|---|
| `official` | 内置官方源，由 `mp-neo` 二进制内置 ed25519 公钥验签 | ed25519 签名 + `sha256` | 同源 Shadow DOM（`mount(el, ctx)`；官方插件额外向下兼容 React 直挂导出） | 普通 |
| `verified` | 出现在官方签名的 `verified_publishers` 中，且作者 `registry.json.sig` 通过对应公钥验签 | ed25519 签名 + `sha256` | 同源 Shadow DOM（`mount(el, ctx)`） | 普通，标注已认证作者 |
| `community` | 任意第三方自添源或本地上传的 `.tar.gz`/`.zip` 包 | 仅 `sha256` | `<iframe sandbox="allow-scripts allow-forms">`（**严禁** `allow-same-origin`）+ `postMessage` 桥 | 红色风险警告，逐项勾选确认高危权限 |

> **安全边界说明**：Shadow DOM 只隔离样式、不隔离脚本。因为主站登录态存在 `localStorage`，`community` 级插件必须运行在无 `allow-same-origin` 的 `sandbox` iframe 中，彻底隔离主站存储与 DOM，所有接口请求通过 `postMessage` 经宿主代发并限定在本插件 `/api/v1/plugin/proxy/<id>/` 前缀内。

---

## 2. 目录结构与 `manifest.yaml`（`api_version: 1`）

安装目录位于 `<CONFIG_DIR>/plugins/<id>/`：

```text
<id>/
├── manifest.yaml         # 必需：插件清单（API v1）
├── <binary>              # 必需：可执行文件（与当前 GOOS/GOARCH 匹配）
├── icon.png              # 可选：插件图标
├── bin/                  # 可选：随包附带的辅助二进制（宿主会优先于系统 PATH 探测）
└── ui/
    ├── index.html        # community(iframe) 模式入口
    └── dist/
        ├── index.mjs     # official/verified(Shadow DOM) ESM 入口
        └── style.css     # 可选：自动注入 ShadowRoot 的样式表
```

### 2.1 `manifest.yaml` 完整字段示例

```yaml
api_version: 1
runtime: binary
id: HyruleSubtitleStarter         # 必需：^[A-Za-z][A-Za-z0-9_-]{1,63}$
storage_namespace: HyruleSubtitleStarter # 可选，默认同 id（用于 plugindata / PluginConfig:<ns> 隔离）
name: 海拉鲁字幕工坊示例
version: 1.0.0                    # 必需：SemVer（如 1.0.0 / 1.2.3-rc.1）
min_core_version: "2.0.0"         # 可选：最低兼容核心版本（兼容 v2.0.0-go 后缀）
max_core_version: "3.0.0"         # 可选：最高兼容核心版本
description: 演示 Multipart 上传、事件与游标补拉、识别/TMDB、Emby 局部刷新、字幕写回、工作流节点与 MCP 工具
author: CommunityDev
author_url: https://github.com/example/hyrule-starter
icon: icon.png
label: 字幕,自动化,参考模板
order: 50
auth_level: 1
binary: hyrule-starter            # 必需：相对插件目录的可执行文件路径（禁止绝对路径与 ..）

# 最小权限声明（安装与升级时由管理员审批写入 PluginGrants:<id> 快照）
permissions:
  - kv:read
  - kv:write
  - config:read
  - config:write
  - storage:read
  - storage:write
  - media:recognize
  - metadata:read
  - transfer:read
  - site:read
  - mediaserver:write
  - notify:send
  - ui:esm
  # 跨插件 RPC 需显式指定目标插件 ID，禁止通配符：
  # - plugin:call:OtherPluginID

# 订阅的异步系统事件白名单（投递至插件 UDS /_internal/event）
events:
  - transfer.complete
  - media.scraped

# 同步拦截 Hook（800ms 硬超时熔断，超管无条件豁免）
hooks: []
  # 可选：auth.intercept | subscribe.intercept | message.action

# 外部二进制依赖探测（先查 <pluginDir>/bin，再查 PATH；结果经 MP_PLUGIN_BIN_<UPPER_NAME> 注入）
requires:
  binaries:
    - ffmpeg

# 资源护栏（宿主每 15s 采样整棵进程组 RSS，含子进程；连续 2 次超限终止并计入 3 次熔断）
resources:
  max_memory_mb: 512              # 默认 512

# HTTP 透明代理（/api/v1/plugin/proxy/{id}/{rest...} -> 插件 UDS /_proxy/{rest}）
http_proxy:
  enabled: true
  max_body_mb: 64                 # 默认 64，硬上限 256
  max_concurrency: 8              # 默认 8
  routes:
    - prefix: /public/            # 默认全路由要求 admin；可按前缀放宽到 user
      min_role: user              # admin | user

# 跨插件 RPC 导出白名单（被调方必须显式声明）
exports:
  - sync_subtitle

# 声明式定时任务（标准 5 段 Cron）
cron_jobs:
  - id: catchup_transfers
    name: 整理历史游标补拉
    expr: "*/10 * * * *"
    action: /catchup
    description: 按 transfer_id 游标补拉可能错过的整理完成记录

# 工作流节点注册（宿主自动映射为 plugin.<ID>.<ActionID>）
workflow_actions:
  - id: scan_subtitles
    name: 扫描并写入外挂字幕
    description: 识别目标路径并触发媒体服按路径刷新
    inputs:
      - name: fileitems
        label: 文件列表
        kind: list
    outputs:
      - name: subtitle_count
        label: 匹配字幕数
        kind: number

# MCP 工具注册（宿主自动映射为 plugin_<id>_<tool>，仅含 [a-zA-Z0-9_-] 且 ≤ 64 字符）
mcp_tools:
  - name: lookup_subtitles
    description: 按媒体路径或标题查询字幕任务队列状态
    read_only: true               # 仅声明 read_only: true 且获授权后对普通 MCP 用户开放；否则仅限 admin
    input_schema:
      type: object
      properties:
        path:
          type: string
          description: 媒体文件或目录路径
      required:
        - path

# 主站侧边栏导航入口
sidebar_nav:
  - nav_key: main
    title: 海拉鲁字幕
    icon: subtitles
    section: organize             # organize | system | automation | cloud
    permission: admin             # admin | manage | user
    order: 50

# 自定义 UI 声明
ui:
  mode: hybrid                    # json_schema | esm | hybrid
  esm_entry: ui/dist/index.mjs    # Shadow DOM ESM 入口（相对插件目录）
  esm_css: ui/dist/style.css      # 可选：自动注入 ShadowRoot 的样式
  iframe_entry: ui/index.html     # 可选：community 等级 iframe 入口（默认 ui/index.html）
  mount_protocol: mount           # mount | legacy_react | iframe
```

### 2.2 全量权限与风险目录

| 权限标识 | 中文名 | 风险级别 | 说明 |
|---|---|---|---|
| `kv:read` | 读取插件存储 | low | 读取本插件专属 `plugindata` 命名空间键值 |
| `kv:write` | 写入插件存储 | low | 写入/删除本插件专属 `plugindata` 命名空间键值 |
| `config:read` | 读取插件配置 | low | 读取 `PluginConfig:<ns>` 配置字典 |
| `config:write` | 修改插件配置 | medium | 修改 `PluginConfig:<ns>` 配置字典 |
| `storage:read` | 读取媒体库文件 | medium | 查看目录映射、列出媒体库文件、流式 Range 读取本地/115 文件 |
| `storage:write` | 写入媒体库文件 | **high** | 向本地媒体库、STRM 目录或 115 云盘写入白名单伴生文件（字幕/封面/NFO） |
| `media:recognize` | 媒体识别 | low | 调用宿主 NeoLex v2 词法与识别引擎 |
| `metadata:read` | 读取元数据 | low | 复用宿主 TMDB 缓存与代理查询影视详情 |
| `transfer:read` | 读取整理历史 | low | 查询整理历史与上云安全锁游标 |
| `site:read` | 读取站点摘要 | low | 读取脱敏站点 ID/名称/域名/启用态（严禁含 Cookie/UA/Token） |
| `downloader:read` | 读取下载器状态 | medium | 获取下载器任务快照与磁盘空间 |
| `downloader:write` | 操作下载器任务 | **high** | 删除下载器种子及可选本地文件 |
| `mediaserver:read` | 读取媒体服务器 | medium | 读取 Emby/Jellyfin 用户与媒体库列表 |
| `mediaserver:write` | 操作媒体服务器 | medium | 刷新媒体库路径/条目/计划任务或管理 Emby 用户 |
| `subscribe:read` | 读取订阅列表 | low | 查询活跃订阅状态 |
| `subscribe:write` | 修改订阅 | medium | 新增/归档/删除订阅记录 |
| `user:read` | 读取本地用户 | medium | 获取本地用户摘要（不含密码哈希） |
| `user:write` | 修改本地用户 | **high** | 启停、改名或删除本地非超管用户 |
| `notify:send` | 发送通知消息 | medium | 经宿主向 Telegram/微信/Webhook 发信与编辑消息 |
| `event:emit` | 发送系统事件 | medium | 向宿主 EventBus 广播自定义/业务事件 |
| `ui:esm` | 加载自定义前端 | **high** | 加载插件自定义前端界面（`official`/`verified` 走 Shadow DOM，`community` 走 sandbox iframe） |
| `plugin:call:<TargetID>` | 跨插件调用 | **high** | 调用指定目标插件的已导出 RPC 动作（**严禁通配符 `*`**） |

> **授权快照机制**：宿主将用户批准的权限持久化在 `systemconfig` 的 `PluginGrants:<id>`（含 `version`、`granted[]`、`granted_at`、`granted_by`）。运行期宿主能力桥校验「`manifest.yaml` 声明 ∩ 用户授权快照」。插件升级后若新增未授权权限，对应端点立即返回 `403`，插件列表呈现 `grant_status: "pending_grant"`（待授权），待管理员重新确认后自动生效。

---

## 3. 进程生命周期、环境变量与孤儿进程双保险

### 3.1 宿主注入的环境变量

| 环境变量 | 说明 |
|---|---|
| `MP_PLUGIN_ID` | 插件规范 `manifest.id` |
| `MP_PLUGIN_SOCKET` | 插件必须监听的 Unix Domain Socket 绝对路径（权限 `0600`） |
| `MP_HOST_SOCKET` | 宿主能力桥监听的 Unix Domain Socket 绝对路径 |
| `MP_HOST_TOKEN` | 每次拉起随机生成的 64 字符 Hex Scoped Token（调用宿主与校验入站均必填） |
| `MP_PLUGIN_DIR` | 插件安装目录绝对路径 |
| `MP_PLUGIN_DATA_DIR` | 插件私有持久化数据目录 `<CONFIG_DIR>/plugin_data/<id>`（升级/卸载默认保留） |
| `MP_PLUGIN_TEMP_DIR` | 插件临时目录 `<CONFIG_DIR>/plugin_tmp/<id>`（宿主启动时自动清理 24h 前旧文件） |
| `MP_CORE_VERSION` | 宿主核心版本（如 `v2.0.0-go`） |
| `MP_PARENT_WATCH` | 值为 `stdin` 时，插件必须在 stdin 收到 EOF 时 ≤ 1 秒优雅退出；未设置时不得因 `/dev/null` 自杀 |
| `MP_PLUGIN_BIN_<NAME>` | `requires.binaries` 探测到的外部二进制绝对路径（如 `MP_PLUGIN_BIN_FFMPEG=/usr/bin/ffmpeg`） |

### 3.2 握手、心跳与停机时序

1. **启动与监听**：宿主拉起插件进程后（独占进程组 PGID，Linux 附加 `Pdeathsig=SIGKILL`，并写 `<runDir>/pids/<id>.json`），轮询插件 UDS `GET /_internal/health`（请求头 `X-Plugin-Token: <MP_HOST_TOKEN>`）。
2. **初始化**：健康握手返回 `{"ok": true}` 后，宿主发送 `POST /_internal/init`，载荷含 `plugin_id`、`storage_namespace`、`superuser`、`config`。
3. **运行监控**：
   - 健康心跳默认每 `10s` 探测 `/_internal/health`，连续失败 `3` 次强杀重启；
   - 资源看门狗每 `15s` 采样整个进程组（含 ffmpeg 等子进程）RSS 总和，连续 `2` 次超出 `resources.max_memory_mb` 终止并计入崩溃计数；
   - 短时间连续崩溃 `3` 次进入 `circuit_open`（熔断标红），稳定运行 `30s` 后重置计数。
4. **优雅停机**：宿主调用 `POST /_internal/stop`，超时后向进程组发送 `SIGTERM` / `SIGKILL`。
5. **孤儿进程回收**：若宿主异常 `kill -9`，插件监听 `MP_PARENT_WATCH=stdin` 的 EOF 立即退出；宿主下次重启时读取 `<runDir>/pids/<id>.json` 校验存活且可执行文件路径匹配后回收整个残余进程组。
6. **日志接入**：插件 `stdout`/`stderr` 自动按行汇入宿主 NeoLog v2 专属板块 `plugin:<id>`；推荐输出单行 JSON `{"level":"INFO","msg":"...","fields":{...}}`。

---

## 4. 插件侧 UDS 服务端端点契约

插件监听 `MP_PLUGIN_SOCKET`，所有内部端点必须校验 `X-Plugin-Token`（`/_proxy/*` 校验 `X-MP-Plugin-Token`）：

| 方法与路径 | 说明 |
|---|---|
| `GET /_internal/health` | 必需。返回 `{"ok":true,"plugin_id":"...","version":"...","enabled":true,"uptime_sec":12,"sidebar_nav":[...],"cron_jobs":[...]}` |
| `POST /_internal/init` | 必需。接收 `InitRequest`，返回 `InitResponse` |
| `POST /_internal/stop` | 必需。释放资源并返回 `{"success":true}` 后退出 |
| `GET /_internal/ui-schema` | 可选。返回声明式 JSON UI Schema |
| `POST /_internal/event` | 可选。接收宿主转发的 `PluginEvent`（见第 6 节） |
| `POST /_internal/cron/{job_id}` | 可选。触发声明的 Cron 任务 |
| `POST /_internal/hook/auth` | 可选。同步登录拦截（800ms 硬超时熔断放行） |
| `POST /_internal/hook/subscribe` | 可选。同步订阅拦截（800ms 硬超时熔断放行） |
| `POST /action/workflow/{action_id}` | 声明 `workflow_actions` 时必需（可通过 `workflow_actions[].action` 覆盖路径）。在插件 `HandleAction` 中处理，接收 `{"action_id":"...","params":{...},"context":{...}}`，返回 JSON 对象 |
| `POST /action/mcp/{tool_name}` | 声明 `mcp_tools` 时必需（可通过 `mcp_tools[].action` 覆盖路径）。在插件 `HandleAction` 中处理，接收 MCP 工具 `arguments` JSON 并透传 `X-MP-Actor`/`X-MP-Role`，返回结构化 JSON 结果 |
| `POST /action/{export_action}` | 声明 `exports` 时必需。跨插件 RPC 入口（经 `HandleAction` 路由），请求头含 `X-MP-Caller-Plugin` 与 `X-MP-Call-Depth` |
| `ANY /action/{path...}` | 兼容传统 JSON Action 路由（由 `/api/v1/plugin/{id}/action/{path...}` 转发） |
| `ANY /_proxy/{rest...}` | `http_proxy.enabled: true` 时的透明流式反代入口（支持 `multipart/form-data`、Range、文件下载等） |

---

## 5. 宿主侧能力桥端点总表（`/host/v1/*`）

通过 `MP_HOST_SOCKET`（Unix Domain Socket）访问，所有请求必须携带 `X-Plugin-Token: <MP_HOST_TOKEN>`。旧版 `/host/*` 已完全移除。

### 5.1 存储、KV 与配置

| 端点 | 所需权限 | 说明与约束 |
|---|---|---|
| `GET /host/v1/kv/{key}` | `kv:read` | 读取本插件命名空间 KV，返回 `{"key":"...","found":true,"value":...}` |
| `PUT /host/v1/kv/{key}` | `kv:write` | 写入 `{"value": ...}`（最大 8 MB） |
| `DELETE /host/v1/kv/{key}` | `kv:write` | 删除键 |
| `GET /host/v1/config` | `config:read` | 读取 `PluginConfig:<ns>` 字典 |
| `PUT /host/v1/config` | `config:write` | 保存插件配置字典（最大 4 MB） |

### 5.2 目录映射与文件存储（海拉鲁级能力）

| 端点 | 所需权限 | 参数 / 响应与安全约束 |
|---|---|---|
| `GET /host/v1/directories` | `storage:read` | 返回已配置的下载目录、本地/云端媒体库目录与 STRM 映射（仅路径与存储类型，无任何网盘凭据） |
| `GET /host/v1/storage/list?storage=local&path=...` | `storage:read` | 列出目录条目（`storage` 取 `local`/`strm`/`u115`）；**硬约束**：路径必须位于已配置的媒体库/STRM 根之内，拒绝 `..` 与越界访问 |
| `GET /host/v1/storage/read?storage=local&path=...` | `storage:read` | 流式读取文件内容，**完整支持 `Range` 请求头**（如音频抽轨调轴）。当 `storage=u115` 时，宿主返回/转发 5 分钟短时签名 Range 流（经 Neo-Warp / 宿主代理），**永不暴露 115 Cookie 或长期直链** |
| `POST /host/v1/storage/write` | `storage:write` | 写入字幕、封面、NFO 等伴生文件。支持 `multipart/form-data` 或 JSON（含 base64 `content`）指定 `target`（`library_local` \| `strm_dir` \| `cloud`）与 `path`。**安全护栏**：仅允许白名单扩展名（`.srt .ass .ssa .vtt .sup .sub .idx .jpg .png .webp .nfo`）、单文件 ≤ `20 MB`、拒绝 `..`、必须在已配置媒体库/STRM 根内；`target=cloud` 自动走宿主 115 限速上传队列 |

### 5.3 媒体识别、元数据、整理历史、站点与媒体服务器

| 端点 | 所需权限 | 说明与安全约束 |
|---|---|---|
| `POST /host/v1/media/recognize` | `media:recognize` | 调用宿主 NeoLex v2 识别文件名/路径/标题，返回结构化解析结果与匹配媒体信息 |
| `GET /host/v1/metadata/tmdb/{type}/{id}` | `metadata:read` | `type` 取 `movie` 或 `tv`，复用宿主 TMDB 缓存与代理，不返回 TMDB API Key |
| `GET /host/v1/transfer/history?since_id=0&limit=50` | `transfer:read` | 按单调递增 `id > since_id` 游标分页查询整理历史（含 `id`、`src`、`dest`、`dest_storage`、`cloud_path`、`strm_path`、`tmdbid`、`title`、`seasons`、`episodes`、`status`），供事件漏收补偿 |
| `GET /host/v1/transfer/safety-index` | `transfer:read` | 单次 SQL 获取已整理且已上 115 云端的安全记录 |
| `GET /host/v1/sites` | `site:read` | 返回脱敏站点列表（`id`、`name`、`domain`、`is_active`），**严禁包含 Cookie、UA、Token、代理** |
| `POST /host/v1/mediaserver/refresh` | `mediaserver:write` | 请求体 `{"server":"","mode":"by_path\|item\|library\|scheduled_task","path":"...","item_id":"...","library_id":"...","task_name":"ScanExternalTrackTask"}`；API Key 留在宿主 |
| `GET /host/v1/mediaserver/emby/servers` | `mediaserver:read` | 查询 Emby 服务器、用户与媒体库目录 |
| `GET /host/v1/mediaserver/emby/user` | `mediaserver:read` | 查询单个 Emby 用户 |
| `POST /host/v1/mediaserver/emby/user/{create\|update\|delete}` | `mediaserver:write` | Emby 用户管理 CRUD |

### 5.4 下载器、订阅、本地用户、通知、事件与跨插件 RPC

| 端点 | 所需权限 | 说明 |
|---|---|---|
| `GET /host/v1/downloaders` | `downloader:read` | 下载器任务与空间快照 |
| `POST /host/v1/downloaders/delete` | `downloader:write` | 删除指定种子 |
| `GET /host/v1/subscribes` | `subscribe:read` | 查询活跃订阅 |
| `POST /host/v1/subscribes/{exists\|add\|history\|delete}` | `subscribe:read` / `subscribe:write` | 订阅查重、提交、归档与清理 |
| `GET /host/v1/users` / `POST /host/v1/users/{status\|rename\|delete}` | `user:read` / `user:write` | 本地非超管用户管理 |
| `POST /host/v1/notify/{send\|edit\|tg-approvers}` | `notify:send` | 发送/编辑通知与校验 TG 审批人 |
| `POST /host/v1/events/emit` | `event:emit` | 向宿主 EventBus 广播事件 |
| `POST /host/v1/plugins/{target}/call/{action}` | `plugin:call:<target>` | 跨插件 RPC；校验被调方 `exports` 白名单；宿主注入 `X-MP-Caller-Plugin`；调用深度上限 `4`；单次超时 `30s` |

---

## 6. 异步事件模型（至多一次 + 游标补偿）

### 6.1 标准事件 DTO

宿主订阅 L1 `eventbus`，按 `manifest.events` 白名单经每插件独立有界队列（容量 `64`，单次投递超时 `2s`）异步推送到插件 UDS `POST /_internal/event`：

```json
{
  "seq": 42,
  "id": "evt-01abc",
  "type": "transfer.complete",
  "source": "transfer",
  "trace_id": "tr-98f1a2",
  "timestamp": "2026-12-11T12:00:00Z",
  "payload": {
    "transfer_id": 108,
    "title": "星际穿越",
    "year": "2014",
    "type": "电影",
    "tmdbid": 157336,
    "src": "/downloads/Interstellar.mkv",
    "dest": "/media/外语电影/星际穿越 (2014)/星际穿越.mkv",
    "dest_storage": "u115",
    "cloud_path": "/media/外语电影/星际穿越 (2014)/星际穿越.mkv",
    "strm_path": "/strm/外语电影/星际穿越 (2014)/星际穿越.strm"
  }
}
```

支持的公共事件类型：`transfer.complete`、`subscribe.matched`、`download.added`、`media.scraped`（以及 `message.action`）。

### 6.2 可靠消费模式（必读）

> **投递语义为「至多一次」（Best-Effort）**：当插件正在重启、崩溃熔断或有界队列（64）满时，实时推送的事件可能丢失。
> **推荐做法**（海拉鲁自动字幕队列范式）：
> 1. 收到 `transfer.complete` 后完成处理，并将 `last_transfer_id` 持久化到 `/host/v1/kv/last_transfer_id`；
> 2. 在插件启动完成 `Init` 后及 Cron 定时任务中，调用 `GET /host/v1/transfer/history?since_id=<last_transfer_id>&limit=50` 补拉所有遗漏的整理记录，幂等处理并推进游标。

---

## 7. HTTP 透明代理与短时签名 URL

### 7.1 透明代理契约

- 外部入口：`ANY /api/v1/plugin/proxy/{id}/{rest...}`
- 转发目标：插件 UDS `/_proxy/{rest}`（流式 `httputil.ReverseProxy`，天然支持大体积 `multipart/form-data` 上传、SSE 与二进制文件流）
- 鉴权：默认要求管理员；若 `manifest.http_proxy.routes` 中有匹配 `/{rest}` 的前缀规则且 `min_role: user`，则放宽至普通登录用户；亦支持通过 `?sig=` 携带短时签名令牌免 Bearer 头访问。
- 体积与并发限制：`http.MaxBytesReader` 限制请求体（默认 `64 MB`，上限 `256 MB`，超限返回 `413`）；每插件并发上限默认 `8`（超限返回 `429`）。
- **入站头清洗**：宿主转发前**强制剥离** `Authorization`、`Cookie` 及全部客户端伪造的 `X-MP-*` 头，然后由宿主重新注入：
  - `X-MP-Plugin-Token`: 当前插件 Scoped Token
  - `X-MP-Actor`: 当前操作用户名
  - `X-MP-Role`: `admin` 或 `user`
  - `X-MP-Trace-ID`: 链路追踪 ID
- **响应头加固**：宿主对代理响应强制附加 `X-Content-Type-Options: nosniff`、`Content-Security-Policy: sandbox`；若 `Content-Type` 包含 `text/html`，强制改写 `Content-Disposition: attachment` 防止存储型 XSS。

### 7.2 短时签名令牌（供 `<img>`、`<audio>`、浏览器直接下载）

浏览器原生标签无法附带 `Authorization: Bearer` 头。前端可调用：

- `POST /api/v1/plugin/proxy-sign`
  - 请求体：`{"plugin_id": "HyruleSubtitleStarter", "path": "/preview/123.srt"}`
  - 响应：`{"success": true, "data": {"sig": "...", "url": "/api/v1/plugin/proxy/HyruleSubtitleStarter/preview/123.srt?sig=...", "expires_at": 1765454460}}`
- 令牌默认有效期 **60 秒**，强绑定 `plugin_id + path + actor + role + expires_at`，过期或篡改返回 `401/403`。

---

## 8. 前端自定义 UI 两种挂载方式

主站自动为插件静态资产附加版本参数 `?v=<version>-<sha8>` 防 HTTP 缓存命中旧版；`resolvePluginEsmUrl` 严格拒绝 `http://`/`https://` 远程脚本，仅允许 `/api/v1/plugin/assets/<id>/...`。

### 8.1 `official` / `verified`：同源 Shadow DOM（`mount(container, ctx)`）

ESM 模块需导出 `mount(container: HTMLElement, ctx: PluginMountContext): void | (() => void)`（或返回带 `unmount()` 的句柄）：

```ts
export interface PluginMountContext {
  pluginId: string
  trustLevel: 'official' | 'verified' | 'community'
  proxyBaseUrl: string           // 如 "/api/v1/plugin/proxy/HyruleSubtitleStarter"
  portalRoot: HTMLElement        // ShadowRoot 内部的弹层挂载容器（供 Vue <Teleport> / React Portal）
  theme: 'dark' | 'light'
  onThemeChange: (cb: (theme: 'dark' | 'light') => void) => () => void
  fetch: (subPath: string, init?: RequestInit) => Promise<Response> // 仅限 proxyBaseUrl 前缀内
  signUrl: (subPath: string) => Promise<string>                     // 返回带 ?sig= 的 60s 短链
  toast: { success(m: string): void; error(m: string): void; info(m: string): void }
  navigate: (to: string) => void
}
```

> **Shadow DOM 已知限制（插件前端必读）**：
> 1. **`@font-face`**：浏览器规范不允许在 ShadowRoot 内声明有效全局 `@font-face`，自定义字体必须依赖宿主声明或系统字体栈。
> 2. **Tailwind CSS v4 / CSS 变量**：将样式中的 `:root` 替换或映射为 `:host`，否则变量无法命中 ShadowRoot 内部元素。
> 3. **弹窗 / Dropdown / Tooltip 传送门**：Vue `<Teleport :to="ctx.portalRoot">` 或 React `createPortal(node, ctx.portalRoot)` 必须显式指定 `ctx.portalRoot`；若默认传送到 `document.body`，将会丢失 ShadowRoot 内的样式。

### 8.2 `community`：隔离 `sandbox` iframe + `postMessage` 桥

宿主渲染：

```html
<iframe
  sandbox="allow-scripts allow-forms"
  src="/api/v1/plugin/assets/<id>/ui/index.html?v=<version>-<sha8>"
/>
```

- **不含 `allow-same-origin`**：iframe 处于独立 opaque origin，无法访问主站 `localStorage`、Cookie 或父页面 DOM。
- **`postMessage` 协议**（双向 `mp-plugin-bridge` v1 通道）：
  - iframe -> 宿主请求：`{ channel: 'mp-plugin-bridge', version: 1, type: 'request', id, method: 'fetch' | 'signUrl' | 'toast' | 'navigate' | 'getTheme' | 'openLogModal', payload }`
  - 宿主 -> iframe 响应：`{ channel: 'mp-plugin-bridge', version: 1, type: 'response', id, ok: true, data }` 或 `{ ..., ok: false, error }`
  - iframe -> 宿主就绪/高度：`{ channel: 'mp-plugin-bridge', version: 1, type: 'ready' }`、`{ channel: 'mp-plugin-bridge', version: 1, type: 'resize', height }`
  - 宿主 -> iframe 主题推送：`{ channel: 'mp-plugin-bridge', version: 1, type: 'theme', theme: 'dark' | 'light' }`
  - 文件上传：`fetch` payload 支持 `headers: { 'Content-Type': 'multipart/form-data; boundary=...' }` + `body: '<base64>'` + `bodyEncoding: 'base64'`，由宿主还原二进制 `ArrayBuffer` 代发至 `/api/v1/plugin/proxy/<id>/...`，返回 `{ status, statusText, ok, headers, body, bodyEncoding: 'text' | 'base64' }`。

---

## 9. 工作流节点与 MCP 工具挂点

### 9.1 工作流节点

- `manifest.yaml` 中的 `workflow_actions` 自动注册为节点类型 `plugin.<ID>.<ActionID>`，并实时合并到 `GET /api/v1/workflow/actions`。
- **失效保护**：若画布引用了未安装、已停用、崩溃熔断或权限缺失的插件节点，正式执行与 `/api/v1/workflow/simulate` 模拟推演均返回明确错误 `插件 <ID> 未启用`（或未安装），前端画布标红提示。

### 9.2 MCP 工具

- `manifest.yaml` 中的 `mcp_tools` 自动挂载为 `plugin_<id>_<tool>`（宿主自动将非法字符规范为 `_` 并截断/校验 ≤ 64 字符，满足 `^[a-zA-Z0-9_-]{1,64}$`）。
- MCP `initialize` 返回 `capabilities.tools.listChanged = true`；每当插件启停、重载、安装或卸载时，宿主实时刷新工具表并向活跃客户端发送 `notifications/tools/list_changed`。
- **权限裁剪**：插件 MCP 工具默认 `adminOnly = true`；仅当 `read_only: true` 且管理员在授权快照中显式开放后，普通个人 MCP 令牌（`mpm_`）才可见并调用。

---

## 10. 去中心化分发（`registry.json`）与开发者 CLI

### 10.1 `registry.json` 规范

```json
{
  "schema_version": 1,
  "name": "MoviePilot Community Plugin Registry",
  "updated_at": "2026-12-11T12:00:00Z",
  "verified_publishers": [
    {
      "id": "hyrule-team",
      "name": "Hyrule Team",
      "registry_url": "https://raw.githubusercontent.com/example/mp-plugins/main/registry.json",
      "public_key": "<64-char-hex-ed25519-pub>"
    }
  ],
  "plugins": [
    {
      "id": "HyruleSubtitleStarter",
      "name": "海拉鲁字幕工坊示例",
      "version": "1.0.0",
      "api_version": 1,
      "min_core_version": "2.0.0",
      "description": "...",
      "author": "CommunityDev",
      "permissions": ["kv:read", "storage:read", "storage:write"],
      "artifacts": {
        "linux/amd64": {
          "url": "https://github.com/.../HyruleSubtitleStarter-1.0.0-linux-amd64.tar.gz",
          "sha256": "<64-hex>",
          "size": 12345678
        },
        "linux/arm64": { "url": "...", "sha256": "...", "size": 12000000 },
        "linux/arm/v7": { "url": "...", "sha256": "...", "size": 11500000 },
        "darwin/arm64": { "url": "...", "sha256": "...", "size": 12100000 }
      }
    }
  ]
}
```

- 签名文件：`registry.json.sig` 为对 `registry.json` 原始字节流的 Base64 编码 ed25519 签名。
- 拉取安全策略：宿主拉取 `registry.json` **默认直连**，仅在直连失败时回退加速代理并在 UI 标注「索引经代理获取」；安装包本身可走加速代理，下载后强制校验 `sha256` 与二进制 ELF/Mach-O 架构头。

### 10.2 `mp-neo plugin` CLI 工具链

- `mp-neo plugin validate <dir>`：
  1. 校验 `manifest.yaml`（`api_version`、ID、权限合法性、路径安全、MCP 工具名长度等）；
  2. 打印权限风险分级报告（高/中/低危项）；
  3. 调用 `pkg/pluginsdk/conformance` 真实拉起插件进程，验收 `/_internal/health`、init、HTTP 透明代理回显、事件投递及 `MP_PARENT_WATCH=stdin` EOF 优雅退出。
- `mp-neo plugin pack <dir>`：
  - 支持交叉编译 `linux/amd64`、`linux/arm64`、`linux/arm/v7`、`darwin/arm64`，打包 `.tar.gz`、计算 `sha256`、生成/更新 `registry.json`，并支持 `--sign-key <ed25519-priv-base64-or-file>` 生成 `registry.json.sig`。
- `mp-neo plugin dev <dir>`：
  - 开发热重启模式：监听源码与 `manifest.yaml` 变更，自动重新编译并触发本地运行中宿主热重载（或本地拉起验证）。
- Reusable GitHub Action：仓库 `.github/workflows/plugin-pack.yml` 封装 `mp-neo plugin pack`，第三方仓库可通过 `uses:` 直接构建多架构 Release 与更新 `registry.json`。
- 第三方 `go test` 集成：在插件测试中引入 `github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk/conformance` 即可在 CI 自动运行官方一致性测试套件。
- 独立子模块发布说明：`pkg/pluginsdk` 为独立 Go 子模块（`github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`），对外正式发布时需在公开主仓库打 `pkg/pluginsdk/v1.x.y` 前缀 Tag，第三方插件即可在 `go.mod` 中直接 `require github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk v1.x.y`。

---

## 11. 常见错误码与排障速查

| HTTP 状态码 | 场景 | 排查要点 |
|---|---|---|
| `401 Unauthorized` | 缺少或无效 `X-Plugin-Token` / `?sig=` 过期 | 检查插件是否正确透传 `MP_HOST_TOKEN`，或前端签名短链是否超过 60s |
| `403 Forbidden` | 权限未声明、未授权（待授权）、路径越界或扩展名不在白名单 | 检查 `manifest.yaml` `permissions` 与管理员授权快照 `PluginGrants:<id>`；确认目标路径在已配置媒体库根内 |
| `413 Payload Too Large` | 代理请求体超 `http_proxy.max_body_mb` 或 `storage/write` 超 20 MB | 调整 `http_proxy.max_body_mb`（上限 256）或拆分文件 |
| `429 Too Many Requests` | 超过插件 `http_proxy.max_concurrency` 或 115 写入限速保护 | 降低前端并发或等待退避重试 |
| `502 Bad Gateway` | 插件未运行、熔断（`circuit_open`）或 UDS 通信失败 | 查看 `plugin:<id>` 日志板块，确认未触发内存超限或连续崩溃熔断 |
| `504 Gateway Timeout` | 跨插件 RPC 超 30s、事件投递超 2s 或同步 Hook 超 800ms | 优化耗时操作改为异步队列处理 |
