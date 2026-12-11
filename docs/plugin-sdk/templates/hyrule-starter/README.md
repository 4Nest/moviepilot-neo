# HyruleStarter — MoviePilot-Neo-Go 海拉鲁风格插件参考模板

本目录提供一个完整可编译、开箱即通过 `mp-neo plugin validate` 与 `mp-neo plugin pack` 验收的 Plugin API v1 参考实现。

## 包含能力演示

- **Go 后端（`main.go` + `manifest.yaml`）**：
  - 透明代理 `HTTPProxyPlugin`（`/_proxy/*`）：`/ping`（放宽 `min_role: user`）、`/status`、`/catchup`、`/upload`（流式 Multipart 字幕上传 + 写回媒体库）、`/download/{name}`（60s 短时签名下载）、`/recognize`（NeoLex 识别 + TMDB 详情）、`/refresh-emby`（Emby 按路径/计划任务刷新）；
  - 异步事件 + 游标补拉：订阅 `transfer.complete` 实时入队，并持久化 `last_transfer_id` 游标；启动与每 15 分钟 Cron 自动调用 `host.ListTransferHistorySince` 补拉缺失事件；
  - 生态挂点：工作流节点 `plugin.HyruleStarter.scan_subtitles`、只读 MCP 工具 `plugin_hyrule_starter_lookup_subtitles`（授权后普通 MCP 用户可用）、跨插件 `exports`；
  - 一致性测试接入（`main_test.go`）：一行 `conformance.Assert(t, ...)`。
- **Vue 3 前端（`ui/`）**：
  - **Shadow DOM 入口**（`ui/dist/index.mjs` + `ui/dist/style.css`，源码见 `ui/src/main-shadow.ts` & `App.vue`）：`official` / `verified` 信任等级加载，演示 `<Teleport :to="ctx.portalRoot">` 弹窗与主题同步；
  - **Sandbox iframe 入口**（`ui/index.html`，源码见 `ui/src/main-iframe.ts`）：`community` 信任等级在无 `allow-same-origin` 沙箱内运行，通过 `mp-plugin-bridge` v1 `postMessage` 完成代理请求、Multipart 上传、短时签名与 `ResizeObserver` 高度自适应。

## 本地验证与打包命令

```bash
# 1. 运行插件自带 conformance 一致性测试
CGO_ENABLED=0 go test -v ./...

# 2. 使用 mp-neo CLI 一键校验并输出权限风险报告
mp-neo plugin validate --build .

# 3. 交叉编译多架构并生成 registry.json（可附 --sign-key 签出 registry.json.sig）
mp-neo plugin pack --out ./dist --base-url https://github.com/<org>/<repo>/releases/download/v1.0.0 .
```
