---
name: MoviePilot Neo
description: The Quiet Workbench — matte charcoal four-tier surfaces and restrained Iris Violet accents for self-hosted media operations.
colors:
  iris-violet: "#6C5AE0"
  iris-violet-text: "#A78BFA"
  accent-fg: "#FFFFFF"
  matte-sidebar: "#0E1014"
  matte-canvas: "#121418"
  matte-surface: "#181A20"
  matte-elevated: "#20232B"
  recessed-well: "#14161B"
  field-well: "#111318"
  tile-neutral: "#1C1F26"
  tile-hover: "#232730"
  tab-active: "#242731"
  ink-primary: "#F4F4F6"
  ink-secondary: "#B2B7C4"
  ink-muted: "#969CAA"
  surface-disabled: "#262830"
  status-info: "#60AEFF"
  status-ok: "#34D399"
  status-warn: "#F5B74F"
  status-err: "#F87171"
  status-err-solid: "#DC2626"
  cinema-stage: "#10121A"
typography:
  headline:
    fontFamily: "\"Inter\", \"Noto Sans SC\", -apple-system, BlinkMacSystemFont, \"SF Pro Text\", \"Segoe UI\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", sans-serif"
    fontSize: "20px"
    fontWeight: 600
    lineHeight: 1.4
    letterSpacing: "-0.02em"
  title:
    fontFamily: "\"Inter\", \"Noto Sans SC\", -apple-system, BlinkMacSystemFont, \"SF Pro Text\", \"Segoe UI\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", sans-serif"
    fontSize: "16px"
    fontWeight: 600
    lineHeight: 1.5
    letterSpacing: "-0.01em"
  section-title:
    fontFamily: "\"Inter\", \"Noto Sans SC\", -apple-system, BlinkMacSystemFont, \"SF Pro Text\", \"Segoe UI\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", sans-serif"
    fontSize: "13.5px"
    fontWeight: 600
    lineHeight: 1.48
    letterSpacing: "-0.01em"
  body:
    fontFamily: "\"Inter\", \"Noto Sans SC\", -apple-system, BlinkMacSystemFont, \"SF Pro Text\", \"Segoe UI\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", sans-serif"
    fontSize: "13px"
    fontWeight: 400
    lineHeight: 1.54
    letterSpacing: "0em"
  label:
    fontFamily: "\"Inter\", \"Noto Sans SC\", -apple-system, BlinkMacSystemFont, \"SF Pro Text\", \"Segoe UI\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", sans-serif"
    fontSize: "12px"
    fontWeight: 500
    lineHeight: 1.35
    letterSpacing: "0em"
  mono:
    fontFamily: "\"SF Mono\", \"Cascadia Mono\", \"Cascadia Code\", Menlo, Consolas, \"Liberation Mono\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", \"Noto Sans SC\", ui-monospace, monospace"
    fontSize: "12px"
    fontWeight: 400
    lineHeight: 1.65
    letterSpacing: "0em"
rounded:
  xs: "4px"
  sm: "6px"
  control: "8px"
  groove: "9px"
  well: "10px"
  card: "12px"
  dialog: "14px"
  drawer: "16px"
  pill: "9999px"
spacing:
  xs: "4px"
  sm: "8px"
  md: "12px"
  lg: "16px"
  xl: "20px"
  2xl: "24px"
components:
  button-primary:
    backgroundColor: "{colors.iris-violet}"
    textColor: "{colors.accent-fg}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    height: "34px"
    padding: "0 12px"
  button-tonal:
    backgroundColor: "{colors.tile-neutral}"
    textColor: "{colors.iris-violet-text}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    height: "34px"
    padding: "0 12px"
  button-secondary:
    backgroundColor: "{colors.tile-neutral}"
    textColor: "{colors.ink-primary}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    height: "34px"
    padding: "0 12px"
  button-danger:
    backgroundColor: "{colors.status-err-solid}"
    textColor: "{colors.accent-fg}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    height: "34px"
    padding: "0 12px"
  input-field:
    backgroundColor: "{colors.field-well}"
    textColor: "{colors.ink-primary}"
    typography: "{typography.body}"
    rounded: "{rounded.control}"
    height: "34px"
    padding: "0 10px"
  card-surface:
    backgroundColor: "{colors.matte-surface}"
    textColor: "{colors.ink-primary}"
    rounded: "{rounded.card}"
    padding: "16px 20px"
  well-recessed:
    backgroundColor: "{colors.recessed-well}"
    textColor: "{colors.ink-primary}"
    rounded: "{rounded.well}"
    padding: "12px"
  badge-neutral:
    backgroundColor: "{colors.tile-neutral}"
    textColor: "{colors.ink-secondary}"
    typography: "{typography.label}"
    rounded: "{rounded.sm}"
    padding: "2px 6px"
  tab-active:
    backgroundColor: "{colors.tab-active}"
    textColor: "{colors.ink-primary}"
    typography: "{typography.body}"
    rounded: "{rounded.sm}"
    height: "30px"
    padding: "0 11px"
---

# Design System: MoviePilot Neo

## Overview

**Creative North Star: "The Quiet Workbench"**

MoviePilot Neo 的界面是为长时间高密度 NAS 影音运维打造的哑光精密工作台。系统以四阶中性炭黑表面与极细发丝分隔构建安静、克制的底盘，刻意退居幕后，让下载进度、日志流、订阅状态与彩色影视海报成为真正的前景主角。

整套体验奉行克制精密（Refined & Restrained）的交互哲学：控件保持紧凑的 32–34px 桌面操作高度，借助凹槽滑块、微缩按压与实色层级变化传递确定感，绝不依赖浮夸的视觉效果吸引注意力。系统同时明确拒绝三种设计反模式：拒绝卡片套娃（卡片内层层嵌套实线描边小卡）、拒绝花哨渐变字与霓虹发光/镜面高光线、拒绝营销落地页式的超大留白，确保 18 个业务模块在桌面端与移动端 PWA 下均保持稳定密度与高信噪比。

**Key Characteristics:**
- 暗色四阶哑光炭黑（`#0E1014` → `#121418` → `#181A20` → `#20232B`）为主力默认，亮色素纸主题（`#ECEEF4` → `#F3F4F8` → `#FFFFFF`）保持完整语义映射。
- 单一鸢尾紫强调色（Iris Violet）配合 12 色自定义预设，严格克制地用于主操作、激活态与焦点环。
- L1 `Surface` 卡片 + L2/L3 无框 `Well` / `Tile` 凹槽构建反套娃层级，暗色静态卡片零投影。
- 面向简体中文优化的双字体栈（无衬线正文 + 中文回退现代黑体的等宽字体），数据统一等宽数字（`tabular-nums`）。
- 桌面端三档同轨宽度与双密度切换，移动端自动扩展触控热区至 44×44px 并保护 16px 输入字号。

## Colors

以低饱和中性炭黑四阶表面承托高信噪比信息，单一鸢尾紫负责视觉锚定，四组状态色仅在表达系统状态时介入。

### Primary
- **Iris Violet (`iris-violet`)**：主操作按钮底色、开关开启态、复选框勾选态、进度条主色、焦点轮廓线与文本光标（`caret-color`）。在亮色模式下映射为更深沉的 `#6450C8` 以确保白字 WCAG AA 对比度；用户也可在外观抽屉中选择 12 套预设强调色动态覆盖 `--accent-primary`。
- **Iris Violet Text (`iris-violet-text`)**：暗色表面上的紫色文本、Tonal 按钮文字、选中页签图标与徽章前景，保证在深炭黑底色上具备 ≥5.5:1 可读性（亮色模式映射为 `#5B47C2`）。
- **Pure White On-Accent (`accent-fg`)**：实底强调色按钮与徽章上的高对比文字。

### Tertiary
- **Signal Blue (`status-info`)**：信息提示、常规元数据标识与进行中状态（搭配 14% 透明柔和底 `--status-info-soft`，亮色映射 `#1D4ED8`）。
- **Emerald OK (`status-ok`)**：入库成功、站点在线、任务健康与订阅进度填充（亮色映射 `#147437`）。
- **Amber Warn (`status-warn`)**：限速、待确认警告与部分缺失提醒（亮色映射 `#A14A08`）。
- **Coral Error (`status-err`) & Solid Alert Red (`status-err-solid`)**：`status-err` 用于错误文本、危险按钮默认态与柔底告警条；`status-err-solid` 专用于实底白字通知红点与危险按钮悬停态（满足 ≥4.5:1 对比度，亮色均映射 `#C81E1E`）。

### Neutral
- **Matte Charcoal Sidebar (`matte-sidebar`)**：L0 最深层，用于侧边导航栏与 React Flow 缩略图底色（亮色 `#ECEEF4`）。
- **Matte Charcoal Canvas (`matte-canvas`)**：L1 主画布背景，承载所有工作区页面（亮色 `#F3F4F8`）。
- **Matte Charcoal Surface (`matte-surface`)**：L2 主容器卡片、弹窗与抽屉主体（亮色 `#FFFFFF`）。
- **Matte Charcoal Elevated (`matte-elevated`)**：L3 浮层表面，用于下拉菜单、Popover、Tooltip 与全局搜索浮窗（亮色 `#FFFFFF`）。
- **Recessed Well (`recessed-well`) & Field Well (`field-well`)**：卡片内部凹陷分区、表头底、Tab 凹槽底座及输入框凹槽，用于在不使用硬描边的前提下区分次级区域（亮色分别为 `rgba(15, 23, 42, 0.035)` 与 `#F6F7FB`）。
- **Neutral Tile (`tile-neutral`) & Tile Hover (`tile-hover`)**：次级按钮、交互瓦片、表格行悬停与骨架屏底色。
- **Tab Active (`tab-active`)**：凹槽分段控件和 `HeaderTab` 的激活滑块表面（亮色 `#FFFFFF`）。
- **Ink Ramp (`ink-primary` / `ink-secondary` / `ink-muted`)**：三级中性文字色阶，亮色对应 `#181A22` / `#4B5162` / `#52596B`，兼顾暗/亮双模式 WCAG AA 对比度。
- **Cinema Stage (`cinema-stage`)**：海报墙、媒体详情 Hero 与剧照卡片的专用深暗舞台底色，在明暗双主题下统一保持深色高对比以衬托影视画面。
- **Hairline Borders**：三级半透明发丝边（暗色白透 `6% / 8.5% / 15%`；亮色深蓝灰透 `8% / 9.5% / 17.5%`），用于弱分隔、卡片轮廓与强边框。

### Named Rules
**The Earned Accent Rule.** 强调色（`iris-violet`）仅用于页面首要操作、当前激活导航/开关与焦点指示；同一视口内非必要元素一律回退中性色阶，让彩色影视海报和真实异常告警保持最高视觉优先级。

**The Separate Text-Accent Rule.** 暗色表面上的紫色文字与图标必须使用提亮后的 `iris-violet-text`（`--accent-text`），禁止直接将深底按钮专用的 `--accent-primary` 用于小号正文或链接，以守住 WCAG AA 对比度底线。

## Typography

**Display / Body Font:** Inter 与 Noto Sans SC（回退系统无衬线 `-apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif`）
**Label/Mono Font:** SF Mono / Cascadia Mono / Menlo / Consolas，并在 `ui-monospace` 之前显式挂载现代中文黑体（`"PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", "Noto Sans SC"`），彻底杜绝 Windows 端中文落回宋体。

**Character:** 高可读、零装饰性的现代无衬线技术字阶；中文排布紧致平稳，数字与路径日志具备精准对齐感。

### Hierarchy
- **Headline (`headline`)**：半粗 `600`、`20px`、行高 `28px (1.4)`、字距 `-0.02em` —— 用于 `PageHeader` 与可见 `PageTitle` 的主页面 `<h1>`。
- **Title (`title`)**：半粗 `600`、`16px`、行高 `24px (1.5)`、字距 `-0.01em` —— 用于 `DialogTitle` 与 `Drawer` 标题。
- **Section Title (`section-title`)**：半粗 `600`、`13.5px`、行高 `20px (1.48)`、字距 `-0.01em` —— 用于卡片与配置块内部的 `SectionHeader` `<h2>`。
- **Body (`body`)**：常规 `400`（按钮/导航激活态 `500`–`600`）、`13px`、行高 `20px (1.54)` —— 全站主力正文、表单输入值、下拉项与表格单元格；正文下限锁定 `12px`（`--text-body-min: 0.75rem` / `.mp-text-body`）。
- **Label (`label`)**：中等 `500`、`11px–12px`、行高 `1.35` —— 用于表单 `Label`（`12px`）、`DataTable` 表头、`Badge` 胶囊与辅助说明；功能文字下限锁定 `11px`（`--text-ui-min: 0.6875rem` / `.mp-text-ui`）。
- **Mono (`mono`)**：常规 `400`、`12px`、行高 `20px (1.65)` —— 用于 `CodeBlock`、文件路径、日志流、快捷键 `<kbd>` 与正则/规则表达式；占位提示（`::placeholder`）强制回退无衬线栈，避免中英文割裂。

### Named Rules
**The 11/12 Floor Rule.** 功能性 UI 标签与徽章字号不得低于 `11px`（`.mp-text-ui`），正文与说明文案不得低于 `12px`（`.mp-text-body`），严禁出现 `9px`/`10px` 不可读微字。

**The Tabular Data Rule.** 所有动态数值、下载速率、集数进度、表格统计、徽章计数与 `NumberInput` 均须启用 `tabular-nums`，防止实时刷新时数字横向抖动。

**The Mobile 16px Input Guard.** 在触控设备（`pointer: coarse` 且 `hover: none`）上，所有文本/数字输入框、文本域与选择器自动保底 `max(16px, 1em)`，杜绝 iOS Safari / PWA 聚焦时强制放大视口。

## Layout

系统由 `AppShell` 统一调度空间骨架，确保所有子页面与顶部导航严格同轨：

- **内容轨道三档宽度**：由用户外观设置全局控制 —— `standard`（`1440px`）、`wide`（`1920px`）、`full`（`100%`）；窄屏移动端收敛至 `max-w-[768px]`（左右内边距 `16px`）。子页面禁止私自叠加独立的 `max-w-[...]` 导致与顶栏错轨。
- **导航三态**：`vertical`（左侧粘性侧栏 `260px`）、`collapsed`（折叠图标栏 `68px`）、`horizontal`（`56px` 顶栏下方挂载 `48px` 桌面水平导航条）。页面内页签统一通过 `HeaderTab` Portal 注入顶栏第二行（`#mp-header-tab-slot`），保持正文区首屏高度充裕。
- **双密度模式**：默认密度基于 `16px` 根字号；开启紧凑模式（`html[data-density="compact"]`）将根字号收敛至 `13.5px`，实现整站等比紧缩而不破坏对齐。
- **网格与节奏**：间距基于 `4px` 增量（常用 `8px / 12px / 16px / 20px / 24px`）。卡片流使用 `ProgressiveGrid`（默认最小列宽 `240px`，间距 `16px`），仪表盘采用 12 列对齐 Bento 栅格，桌面端 `≥960px` 启用 `scrollbar-gutter: stable` 消除切页滚动条跳动。
- **移动端与 PWA 安全区**：全面消费 `--safe-top/bottom/left/right` 与 standalone 模式 `--pwa-top-buffer: 6px`（避让状态栏并锁定纵轴 `overscroll-behavior-y: none`）；`pointer: coarse` 下所有 `.mp-touch-target` 通过伪元素将可点热区无感外扩至 `44×44px`，窄屏（`≤767px`）`NumberInput` 同步拉高至 `44–46px`。

## Elevation & Depth

系统采用**哑光实色分层（Tonal Layering）**而非拟物浮雕。在主力暗色模式下，所有静态卡片与容器均保持零阴影（`--card-shadow: none`），完全依靠四阶中性炭黑底色差（Sidebar → Canvas → Surface → Elevated）与微弱发丝边确立空间前后关系，并刻意去除镜面顶部高光线；弹窗遮罩采用无模糊冷黑半透明（`rgba(7, 8, 10, 0.66)`），保持干净冷静与高性能。阴影仅在交互悬停或真正脱离文档流的浮层（菜单、Popover、弹窗、抽屉）出现。在亮色模式下，因白色卡片与浅灰画布对比柔和，辅以极轻双层弥散纸感投影增强边界识别。

### Shadow Vocabulary
- **Card Rest (`--card-shadow`)**：暗色为 `none`；亮色为 `0 1px 2px rgba(15, 23, 42, 0.05), 0 4px 12px -2px rgba(15, 23, 42, 0.045)` —— L2 静态卡片基础层次。
- **Card Hover (`--card-hover-shadow`)**：暗色 `0 4px 12px -4px rgba(0, 0, 0, 0.32)`；亮色 `0 2px 4px rgba(15, 23, 42, 0.06), 0 8px 20px -4px rgba(15, 23, 42, 0.08)` —— 仅用于可交互卡片（`.mp-card-interactive` / `.mp-hover-lift`）悬停反馈。
- **Menu & Popover (`--menu-shadow`)**：暗色 `0 8px 20px -4px rgba(0, 0, 0, 0.42)`；亮色 `0 8px 20px -4px rgba(15, 23, 42, 0.11), 0 2px 6px -1px rgba(15, 23, 42, 0.06)` —— 用于 Select 下拉、DropdownMenu、Popover、Tooltip 与全局搜索浮窗。
- **Modal & Drawer (`--overlay-shadow`)**：暗色 `0 12px 28px -6px rgba(0, 0, 0, 0.48)`；亮色 `0 14px 32px -6px rgba(15, 23, 42, 0.14), 0 4px 12px -2px rgba(15, 23, 42, 0.07)` —— 用于居中 Dialog 与侧边/底部 Drawer。
- **Primary Button (`--primary-btn-shadow`)**：暗色 `0 1px 2px rgba(0, 0, 0, 0.22)`（悬停 `0 2px 8px -2px rgba(0, 0, 0, 0.34)`）—— 为主按钮提供极克制的落座感。

全站统一 6 级 `z-index` 语义层级：`dropdown (40)` → `drawer (50)` → `modal (60)` → `popover (70)` → `toast (80)` → `system (100)`，严禁散写魔数层级。

### Named Rules
**The Flat-At-Rest Rule.** 暗色模式下静态 L2 卡片与内联组件严禁添加投影或外发光；投影只属于悬停态与真正浮起的覆盖层。

**The No-Nested-Boxes Rule.** 卡片内部的子区块一律改用无边框凹槽 `Well` 或浅底 `Tile`，禁止在已有边框的 `Surface` 内部再叠加带边框与阴影的小卡片。

## Shapes

系统采用**克制、收敛的现代圆角阶梯**，从小部件到大型浮层逐级放大 2px，保持几何秩序感：

- **微标签与选框 (`4px–5px`)**：内嵌计数小标（`4px`）、复选框与快捷键 `<kbd>`（`5px`）。
- **紧凑控件与滑块 (`6px`)**：`Badge`、`xs` / `icon-sm` 按钮、下拉选项高亮项与凹槽内部激活滑块。
- **标准交互控件 (`8px`)**：常规 `Button`、`Input`、`SearchInput`、`Select`、`NumberInput`、侧边/水平导航项与 Tooltip。
- **凹槽底座与提示条 (`9px`)**：`.mp-tab-groove` 凹槽外框与 `InlineNote` 提示条。
- **内嵌分区与菜单浮层 (`10px`)**：`Well`、`Tile`、`CodeBlock`、`DropdownMenu`、`Popover` 与 React Flow 控件面板。
- **主容器卡片 (`12px`)**：`Surface`、`.mp-card`、`DataTable` 外壳与全局搜索浮窗。
- **模态弹窗与底部抽屉 (`14px–16px`)**：居中 `Dialog`（`14px`）、移动端底部抽屉顶角（`16px`）。
- **全圆胶囊 (`9999px`)**：`Switch` 开关轨道与滑钮、`StatusDot`、`ProgressBar` 与 `Slider` 拇指。

边框普遍采用 `1px` 发丝线（`--border-hairline`），仅聚焦指示（`1.5px–2px` 轮廓或 30% 透明双像素外环）与下划线 Tab 激活指示（`2px`）加粗以明确状态。

## Components

所有组件贯彻“克制精密”手感：默认静态低噪、悬停即刻响应（`150–180ms` 标准缓动）、按下微缩（`scale(0.98)`）且严格保留 `prefers-reduced-motion` 降级保护。

### Buttons
克制紧凑的动作原语，支持 6 种语义变体与 7 档尺寸（`xs 26px` / `sm 32px` / `md 34px` / `lg 40px` / `icon 32px` / `icon-sm 28px` / `icon-xs 24px`）。
- **Shape:** 柔和小圆角（`8px`，`xs`/`icon-sm`/`icon-xs` 收敛为 `6px`）。
- **Primary:** 实底 `iris-violet` + 白色文字 + 微弱落座阴影，`md` 尺寸高 `34px`、左右内边距 `12px`、`13px` 中等字重。
- **Hover / Focus:** 悬停平滑提亮（暗色混入 14% 白，亮色混入 12% 黑）并加深轻微投影；按下 `scale(0.98)`；键盘聚焦呈现 `2px` 偏移强调色外环；`loading` 态原地将首个图标替换为同尺寸旋转指示器（纯图标按钮自动替换防双图标挤压）。
- **Secondary / Tonal / Outline / Ghost / Danger:** Secondary 采用无边框中性瓦片底（`tile-neutral`）；Tonal 采用 14% 柔和紫底配提亮紫字；Outline 透明底配强边框；Ghost 全透明仅悬停显底；Danger 常态采用柔红底配红字，悬停切换实底告警红配白字。

### Chips
轻量语义状态承载（`Badge` 与 `StatusDot`），绝不抢占正文视觉权重。
- **Style:** `Badge` 采用 `6px` 圆角、`2px 6px` 紧凑内边距、`11px` 等宽数字（`tabular-nums`），无实线边框；提供 `neutral / accent / info / violet / ok / warn / err` 七档柔底配高对比前景。
- **State:** `StatusDot` 为 `6px` 实心状态圆点，运行中任务可附加低频呼吸脉冲（`2s`，在 `prefers-reduced-motion` 下静止）。

### Cards / Containers
双层反套娃容器体系：`Surface` 为外框、`Well` 为内腔。
- **Corner Style:** `Surface` 采用 `12px` 圆角；`Well` / `Tile` 采用 `10px` 圆角。
- **Background:** `Surface` 使用 `matte-surface`（L2）；内部嵌套分区使用 `recessed-well`（凹陷）或 `tile-neutral`（可交互瓦片）。
- **Shadow Strategy:** 遵循 Elevation 的 Flat-At-Rest 规则，静态暗色无阴影；开启 `interactive` 时悬停加重边框至 `--border-strong` 并触发 `--card-hover-shadow`（媒体海报卡片配合 `.mp-hover-lift` 上浮 `3px`）。
- **Border:** `Surface` 为 `1px` 发丝边（`--border-hairline`）；`Well` 默认透明边框，选中态（`.is-selected`）呈现强调色柔和底与 42% 强调色描边。
- **Internal Padding:** `Surface` 提供 `none / sm (14px) / md (16px–20px) / lg (20px–24px)`；`Well` 提供 `none / xs (10px) / sm (12px) / md (16px) / lg (20px)`。

### Inputs / Fields
凹陷安静的表单字段家族，包含 `Input`、`SearchInput`、`Textarea`、`Select`、`NumberInput`、`Slider`、`Switch` 与 `Checkbox`。
- **Style:** 统一 `34px` 默认高（`sm 32px`）、`8px` 圆角、`field-well` 凹陷底色、`1px` 极弱边框（`--border-subtle`）与 `13px` 正文字号。`SearchInput` 内置放大镜与 `Esc` 一键清空；`NumberInput` 隐藏浏览器原生微调箭头，提供右侧并排 `- / +`（≥25×30px，触控端 ≥44×44px）与 `Shift+方向键` 10 倍快调；`Slider` 采用 `5px` 深槽轨道与 `14px` 强调色描边圆点拇指。
- **Focus:** 聚焦时背景平滑抬升至 `matte-surface`，边框切换 `iris-violet` 并叠加 `2px` 30% 透明强调色柔光环。
- **Error / Disabled:** 禁用态统一降不透明度至 `50%` 且禁止指针事件；必填与错误反馈由表单 `Label`（`12px`）与 `InlineNote` 协同呈现。

### Navigation
三态桌面导航 + 顶部吸顶双行栏 + 凹槽分段滑块。
- **AppShell Sidebar & Topbar:** 侧栏项高 `33px`、`8px` 圆角、`13.5px` 字号、`17px` 图标，分组标题 `11.5px` 半粗弱色；顶栏高 `56px` 集成全局搜索框（`34px` 高 + `<kbd>` 提示）、快捷工具、通知中心与外观抽屉入口；水平模式在顶栏下方挂载 `48px` 横向导航条。
- **HeaderTab & SegmentedControl:** 采用 `.mp-tab-groove` 凹槽底座（`9px` 圆角、`3px` 内边距）配合 `ResizeObserver` 真实测距的平滑滑动激活块（`6px` 圆角、`200ms` 位移），支持鼠标滚轮横滚、渐隐遮罩与键盘方向键 / `Home` / `End` 切换。

### Signature Components
- **DataTable:** 基于 `Surface` 外壳（`12px` 圆角），表头采用 `recessed-well` 底色与 `11px` 弱色标签，行高紧凑、行间以 `1px --border-subtle` 分隔，悬停高亮为 `tile-neutral`，支持排序指示与整行键盘 `Enter/Space` 操作。
- **InlineNote:** `9px` 圆角柔和淡底内联提示条（无硬描边），用于替代卡片和弹窗内笨重的实线框 Alert。
- **Global Privacy Blur (`.mp-privacy`):** 开启隐私模式（`html[data-privacy="true"]`）后对敏感站点/凭据/海报施加 `6.5px–9px` 柔和高斯模糊；桌面端悬停停留 `180ms` 或聚焦输入框时自动平滑清晰预览，移开即刻恢复，兼顾自用效率与防截屏泄露。

## Do's and Don'ts

### Do:
- **Do** 使用 `Surface` 承载 L2 顶层分区，并使用无框 `Well` 或 `Tile` 承载其内部子分组与开关行。
- **Do** 让所有子页面遵循 `AppShell` 的三档统一内容轨道（`1440px` / `1920px` / `100%`），通过 `HeaderTab` 复用顶栏第二行空间。
- **Do** 严格遵守 `11px` 功能字号下限与 `12px` 正文字号下限，并为所有计数、速率、进度与表格数字启用 `tabular-nums`。
- **Do** 在暗色表面使用 `--accent-text`（`#A78BFA`）展示强调色文本/图标，仅在实底按钮与开关轨道上使用 `--accent-primary`（`#6C5AE0`）。
- **Do** 对所有小于 `44×44px` 的图标交互按钮添加 `.mp-touch-target`，并在 CSS 动画与过渡中同步兼容 `prefers-reduced-motion`。
- **Do** 保持插件扩展 UI 样式与主站作用域隔离，不向主站全局样式表泄漏第三方覆盖规则。

### Don't:
- **Don't** 在已有边框的卡片（`Surface` / `.mp-card`）内部继续嵌套带实线描边或阴影的子卡片（禁止卡片套娃）。
- **Don't** 使用花哨的渐变文字、霓虹发光阴影、装饰性顶部镜面高光线或无意义的大面积营销页留白。
- **Don't** 在子页面私自硬编码 `max-w-[...]` 容器宽度、原生硬编码十六进制色值或散落魔数 `z-index`。
- **Don't** 使用低于 `11px` 的字号，或在等宽字体栈中遗漏中文现代无衬线回退（防止 Windows 端回落宋体）。
- **Don't** 在暗色静态卡片上叠加投影，也不要在表单中输入框缺失可见焦点环或触控端低于 `16px` 字号保护。
