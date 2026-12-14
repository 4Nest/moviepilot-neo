# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

- **核心用户**：自托管影音库的个人 / 极客 NAS 运维超管。
- **使用场景与任务分工**：
  - **桌面端（主力高频）**：高密度批量管理、站点与订阅配置、下载与整理排障、多域实时日志监控、云盘与文件系统维护。
  - **手机 PWA（轻量高频）**：碎片时间查看 7 天播出日历、追更进度、快速找片与提交/检查订阅状态。

## Product Purpose

MoviePilot Neo（简称 MP Neo）是一个自托管影视媒体自动化管理与极速 302 播放平台，将“找片 → 订阅/RSS 追踪 → 下载 → 整理/115 网盘 STRM 入库 → 极速 302 播放与状态巡检”收口在一个轻量、稳定、低噪的单体工作台内。成功意味着超管能用极少的人工干预维持媒体库准确运转，并在异常发生时快速定位和处置。

## Positioning

- **Go 单二进制低占用一体化工作台**：相比 Python 版 MoviePilot 或分散部署 Sonarr / Radarr / Jackett 等多套工具，以单一 Go 二进制与统一前端承载全链路媒体管理，部署更轻、响应更快。
- **115 网盘 / STRM 极速 302 播放与入库闭环**：原生打通网盘文件、STRM 生成与 302 直链播放链路，而不只是传统本地磁盘下载管理工具。
- **低噪高效的 RSS / 订阅 / 7 天播出日历闭环**：用精简高信噪比的日志、7 天播出日历与四任务订阅/RSS 调度替代冗杂告警与手动巡检。

## Operating Context

- 部署于家庭 NAS / 自托管服务器（如 Unraid / Docker），通过局域网或反向代理访问；支持桌面浏览器与手机安装为 PWA（`standalone` 模式）。
- 与外部影音基础设施协同工作：PT/BT 站点、下载器、115 网盘、Emby/Plex 媒体服务器、TMDB 等元数据服务。
- 本地开发入口：`web/` 下 `npm run dev`（Vite 默认端口 `5173`，代理 `/api` 与 `/redirect` 至后端 `127.0.0.1:3001`）。

## Capabilities and Constraints

- **已涵盖的功能域**：仪表盘（`/`）、推荐/发现/媒体浏览（`/recommend`、`/discover`、`/browse/*`）、7 天播出日历（`/calendar`）、搜索（`/search`）、媒体与人物详情（`/media/:id`、`/person/:id`）、订阅管理（`/subscribe`）、下载监控（`/downloads`）、文件管理（`/files`）、历史记录（`/history`）、云盘/STRM 工作台（`/cloud`）、站点管理（`/sites`）、可视化工作流（`/workflows`）、插件管理与详情（`/plugins`）、多域实时日志（`/logs`）、系统设置（`/settings`）、个人中心（`/profile`）、登录与初次装机向导（`/login`、`/setup`）。
- **语言范围**：仅面向简体中文（`zh-CN`），暂不做多语言 i18n。
- **双端与模式约束**：桌面端与移动端 PWA 必须双端可用；暗色模式为默认主力环境，同时保留明暗切换能力；第三方/内置插件渲染视图必须与主站界面样式保持隔离，避免互相污染。
- **代码架构现实**：前后端一体单仓（Go 后端 + `web/` React 19 / Vite 6 / Tailwind v4 前端），静态前端由 Go 单二进制托管。

## Brand Commitments

- **产品名称**：全称 `MoviePilot Neo`，短称 `MP Neo`。
- **现有品牌图标资产**：`web/public/icons/logo.png`、`web/public/icons/logo.svg`、`web/public/icons/icon-192.png`、`web/public/icons/icon-192.svg`、`web/public/icons/icon-512.png`、`web/public/icons/icon-512.svg`。
- **语言风格**：面向技术向 NAS 用户的清晰、克制、低噪中文工具表达，术语贴合影视/PT/NAS 生态习惯。

## Evidence on Hand

- 完整可运行的前端源码与设计系统基础位于 `web/src/`（`web/src/app/`、`web/src/design-system/`、`web/src/features/`）。
- PWA 清单与品牌图标已落地于 `web/vite.config.ts` 与 `web/public/icons/`。
- 暂无外部公开用户证言、商业定价或市场基准数据；后续工作不得虚构此类内容。

## Product Principles

1. **操作效率与信噪比优先**：高频状态与关键异常一眼可读，减少无意义的装饰噪声与冗余点击。
2. **双端各司其职而不降级可用性**：桌面端承接高密度批量配置与排障，手机 PWA 聚焦追更、查日历与轻量操作，但核心链路在窄屏下保持完整可用。
3. **系统一致性高于局部花样**：跨 18 个业务模块保持统一的交互语义与结构习惯，插件内容严格边界隔离。
4. **暗色主力下的长时间可读性**：默认暗色环境与亮色模式都必须保持清晰层级与稳定对比度，兼顾长时间运维浏览。

## Accessibility & Inclusion

- 遵循 **WCAG AA** 文本与控件对比度标准（兼顾暗色主力模式与亮色模式）。
- 保障基础键盘可达性（合理的焦点顺序、可见焦点态、表单与弹窗键盘操作不陷入死循环）。
