import { MarkerType, type Edge, type Node } from '@xyflow/react'

export const WORKFLOW_HANDLE_IN = 'in'
export const WORKFLOW_HANDLE_OUT = 'out'

export type WorkflowActionCategory = 'source' | 'filter' | 'action' | 'utility'

export interface WorkflowCategoryMeta {
  id: WorkflowActionCategory
  label: string
  shortLabel: string
  accentVar: string
  softBgVar: string
  dotClass: string
  badgeClass: string
  barStyle: string
}

export const WORKFLOW_CATEGORY_ORDER: WorkflowActionCategory[] = ['source', 'filter', 'action', 'utility']

export const WORKFLOW_CATEGORY_META: Record<WorkflowActionCategory, WorkflowCategoryMeta> = {
  source: {
    id: 'source',
    label: '数据获取',
    shortLabel: '获取',
    accentVar: 'var(--status-info)',
    softBgVar: 'var(--status-info-soft)',
    dotClass: 'bg-[var(--status-info)]',
    badgeClass: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
    barStyle: 'var(--status-info)',
  },
  filter: {
    id: 'filter',
    label: '智能过滤',
    shortLabel: '过滤',
    accentVar: 'var(--tone-violet)',
    softBgVar: 'var(--tone-violet-soft)',
    dotClass: 'bg-[var(--tone-violet)]',
    badgeClass: 'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]',
    barStyle: 'var(--tone-violet)',
  },
  action: {
    id: 'action',
    label: '执行动作',
    shortLabel: '动作',
    accentVar: 'var(--status-ok)',
    softBgVar: 'var(--status-ok-soft)',
    dotClass: 'bg-[var(--status-ok)]',
    badgeClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
    barStyle: 'var(--status-ok)',
  },
  utility: {
    id: 'utility',
    label: '辅助工具',
    shortLabel: '辅助',
    accentVar: 'var(--fg-muted)',
    softBgVar: 'var(--tile-bg)',
    dotClass: 'bg-[var(--fg-muted)]',
    badgeClass: 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
    barStyle: 'var(--fg-muted)',
  },
}

export interface WorkflowActionCatalogItem {
  type: string
  name: string
  category: WorkflowActionCategory
  description: string
  defaultData: Record<string, unknown>
}

// 全量 15 个内置工作流 Action 节点目录（与 Go 后端 internal/workflow 1:1 对齐）
export const WORKFLOW_ACTION_CATALOG: WorkflowActionCatalogItem[] = [
  {
    type: 'FetchMediasAction',
    name: '获取媒体数据',
    category: 'source',
    description: '从 TMDB/豆瓣/榜单拉取待处理媒体列表',
    defaultData: { source_type: 'ranking', sources: ['recommend/tmdb_trending'], api_path: '' },
  },
  {
    type: 'FetchRssAction',
    name: '获取 RSS 资源',
    category: 'source',
    description: '抓取指定 RSS 源并支持 only_new 增量去重',
    defaultData: { url: '', proxy: false, timeout: 15, match_media: false, only_new: true },
  },
  {
    type: 'FetchTorrentsAction',
    name: '搜索站点资源',
    category: 'source',
    description: '按上下文媒体或关键词并发搜种',
    defaultData: {
      search_type: 'keyword',
      name: '',
      year: '',
      type: '',
      season: null,
      sites: [],
      match_media: true,
      only_new: false,
    },
  },
  {
    type: 'FetchDownloadsAction',
    name: '获取下载任务',
    category: 'source',
    description: '拉取下载器在途与完成任务列表',
    defaultData: { downloader: '', loop: false, loop_interval: 0 },
  },
  {
    type: 'ScanFileAction',
    name: '扫描目录',
    category: 'source',
    description: '扫描本地或 115 目录生成待整理文件队列',
    defaultData: { storage: 'local', directory: '' },
  },
  {
    type: 'FilterMediasAction',
    name: '过滤媒体数据',
    category: 'filter',
    description: '按评分、年份或类型筛选媒体',
    defaultData: { type: '', vote: 7.0, year: '' },
  },
  {
    type: 'FilterTorrentsAction',
    name: 'L1-L3 过滤资源',
    category: 'filter',
    description: '直接对接 L1+L2+L3 三层过滤与洗版打分引擎',
    defaultData: {
      rule_groups: [],
      quality: '',
      resolution: '',
      effect: '',
      include: '',
      exclude: '',
      size: '',
      max_age_hours: null,
    },
  },
  {
    type: 'AddDownloadAction',
    name: '添加下载',
    category: 'action',
    description: '将命中的种子推送至下载器或 115 离线',
    defaultData: { downloader: '', save_path: '', labels: '', only_lack: false, max_downloads: null },
  },
  {
    type: 'AddSubscribeAction',
    name: '添加订阅',
    category: 'action',
    description: '将过滤后的影视自动加入订阅追更',
    defaultData: { filter_groups: [] },
  },
  {
    type: 'TransferFileAction',
    name: '整理文件',
    category: 'action',
    description: '按路径投影执行整理上云与 STRM 生成',
    defaultData: { source: 'downloads' },
  },
  {
    type: 'ScrapeFileAction',
    name: '刮削文件',
    category: 'action',
    description: '补齐媒体元数据与 NFO/海报',
    defaultData: { storage: 'local' },
  },
  {
    type: 'SendMessageAction',
    name: '发送消息',
    category: 'action',
    description: '通过 Telegram / WeCom / AppPush 推送结果',
    defaultData: { client: [], userid: '' },
  },
  {
    type: 'SendEventAction',
    name: '发送事件',
    category: 'action',
    description: '向内核 EventBus 广播自定义事件',
    defaultData: { event_type: '' },
  },
  {
    type: 'InvokePluginAction',
    name: '调用插件',
    category: 'action',
    description: '经 Unix Socket 调用已装载 Go 外挂插件动作',
    defaultData: { plugin_id: '', action_id: '', action_params: {} },
  },
  {
    type: 'NoteAction',
    name: '备注节点',
    category: 'utility',
    description: '画布逻辑注释与流程分组说明',
    defaultData: { text: '' },
  },
]

const ACTION_TYPE_ALIASES: Record<string, string> = {
  fetch_medias: 'FetchMediasAction',
  fetchmediasaction: 'FetchMediasAction',
  fetch_rss: 'FetchRssAction',
  fetchrssaction: 'FetchRssAction',
  fetch_torrents: 'FetchTorrentsAction',
  fetchtorrentsaction: 'FetchTorrentsAction',
  fetch_downloads: 'FetchDownloadsAction',
  fetchdownloadsaction: 'FetchDownloadsAction',
  scan_file: 'ScanFileAction',
  scanfileaction: 'ScanFileAction',
  filter_medias: 'FilterMediasAction',
  filtermediasaction: 'FilterMediasAction',
  filter_torrents: 'FilterTorrentsAction',
  filtertorrentsaction: 'FilterTorrentsAction',
  add_download: 'AddDownloadAction',
  adddownloadaction: 'AddDownloadAction',
  add_subscribe: 'AddSubscribeAction',
  addsubscribeaction: 'AddSubscribeAction',
  transfer_file: 'TransferFileAction',
  transferfileaction: 'TransferFileAction',
  scrape_file: 'ScrapeFileAction',
  scrapefileaction: 'ScrapeFileAction',
  send_message: 'SendMessageAction',
  sendmessageaction: 'SendMessageAction',
  send_event: 'SendEventAction',
  sendeventaction: 'SendEventAction',
  invoke_plugin: 'InvokePluginAction',
  invokepluginaction: 'InvokePluginAction',
  note: 'NoteAction',
  noteaction: 'NoteAction',
}

export function normalizeWorkflowActionType(rawType?: string): string {
  const s = (rawType || '').trim()
  if (!s) return ''
  return ACTION_TYPE_ALIASES[s.toLowerCase()] || s
}

export function findWorkflowActionCatalog(actionType?: string): WorkflowActionCatalogItem | undefined {
  const norm = normalizeWorkflowActionType(actionType)
  return WORKFLOW_ACTION_CATALOG.find(item => item.type === norm)
}

export function getWorkflowActionCategory(actionType?: string): WorkflowActionCategory {
  const catalog = findWorkflowActionCatalog(actionType)
  if (catalog) return catalog.category
  if ((actionType || '').trim().toLowerCase().startsWith('plugin.')) return 'action'
  return 'utility'
}

export interface NodeRuntimePolicy {
  fail_policy: 'continue' | 'abort'
  max_attempts: number
  retry_interval: number
  timeout: number
}

/** 从节点 __meta 读取标准化的节点运行策略（兼容老版 stop / abort 及数字或对象 retry）。 */
export function readNodeRuntimePolicy(meta?: Record<string, any>): NodeRuntimePolicy {
  const rawFail = String(meta?.fail_policy || '').toLowerCase()
  const fail_policy: 'continue' | 'abort' = rawFail === 'continue' ? 'continue' : 'abort'
  const rawRetry = meta?.retry
  let max_attempts = 0
  let retry_interval = 0
  if (typeof rawRetry === 'number' && Number.isFinite(rawRetry)) {
    max_attempts = Math.max(0, Math.floor(rawRetry))
  } else if (rawRetry && typeof rawRetry === 'object') {
    const ma = Number((rawRetry as Record<string, any>).max_attempts ?? 0)
    const iv = Number((rawRetry as Record<string, any>).interval ?? 0)
    max_attempts = Number.isFinite(ma) && ma > 0 ? Math.floor(ma) : 0
    retry_interval = Number.isFinite(iv) && iv > 0 ? iv : 0
  }
  const rawTimeout = Number(meta?.timeout ?? 0)
  const timeout = Number.isFinite(rawTimeout) && rawTimeout > 0 ? Math.floor(rawTimeout) : 0
  return { fail_policy, max_attempts, retry_interval, timeout }
}

/** 将节点运行策略无损写回 __meta（保留 retry 既有 backoff 等未知字段）。 */
export function applyNodeRuntimePolicy(
  meta: Record<string, any> | undefined,
  patch: Partial<NodeRuntimePolicy>,
): Record<string, any> {
  const next = meta ? structuredClone(meta) : {}
  const cur = readNodeRuntimePolicy(next)
  const merged: NodeRuntimePolicy = { ...cur, ...patch }

  next.fail_policy = merged.fail_policy === 'continue' ? 'continue' : 'abort'

  if (merged.timeout > 0) {
    next.timeout = Math.floor(merged.timeout)
  } else {
    delete next.timeout
  }

  if (merged.max_attempts > 0 || merged.retry_interval > 0) {
    const prevRetryObj =
      next.retry && typeof next.retry === 'object' ? structuredClone(next.retry as Record<string, any>) : {}
    next.retry = {
      ...prevRetryObj,
      max_attempts: Math.max(0, Math.floor(merged.max_attempts)),
      interval: Math.max(0, Number(merged.retry_interval) || 0),
    }
  } else {
    delete next.retry
  }

  return next
}

export interface BackendAction extends Record<string, any> {
  id: string
  type: string
  name?: string
  description?: string
  position?: { x: number; y: number }
  data?: Record<string, any>
  join_policy?: string
  fail_policy?: string
  branch_policy?: string
  concurrency_key?: string
  timeout?: number
  retry?: number | Record<string, any>
}

export interface BackendFlow extends Record<string, any> {
  id?: string
  source: string
  target: string
  sourceHandle?: string | null
  targetHandle?: string | null
  condition?: string
  label?: string
  animated?: boolean
}

export interface WorkflowNodeData extends Record<string, unknown> {
  label: string
  actionType: string
  description?: string
  params: Record<string, any>
  simState?: 'success' | 'failed' | 'skipped' | 'unreached'
  simMessage?: string
  // 完整保留存量后端 Action 顶层字段与所有未知透传键，保障 100% 无损双向往返
  __meta: Record<string, any>
}

export interface WorkflowEdgeData extends Record<string, unknown> {
  condition?: string
  simState?: 'matched' | 'unmatched' | 'skipped' | 'failed'
  // 完整保留存量后端 Flow 顶层字段与所有未知透传键
  __meta: Record<string, any>
}

export interface WorkflowNodeParamChip {
  label: string
  tone?: 'default' | 'info' | 'violet' | 'ok' | 'warn'
}

export interface WorkflowNodeSummary {
  chips: WorkflowNodeParamChip[]
  noteText?: string
}

const RANKING_LABEL_MAP: Record<string, string> = {
  'recommend/tmdb_trending': 'TMDB 流行',
  'recommend/tmdb_movies': 'TMDB 热门电影',
  'recommend/tmdb_tvs': 'TMDB 热门剧集',
  'recommend/douban_movie_hot': '豆瓣热映',
  'recommend/douban_tv_hot': '豆瓣热剧',
  'recommend/douban_tv_animation': '豆瓣动画',
  'recommend/bangumi_calendar': 'Bangumi 放送',
}

function extractSafeUrlHost(raw: unknown): string {
  const s = String(raw || '').trim()
  if (!s) return ''
  try {
    const u = new URL(s)
    const shortPath = u.pathname && u.pathname !== '/' ? u.pathname.slice(0, 18) : ''
    return `${u.hostname}${shortPath}${u.pathname.length > 18 ? '…' : ''}`
  } catch {
    const cleaned = s.replace(/[?&](passkey|authkey|apikey|api_key|token|sign|cookie|secret)=[^&#\s]+/gi, '')
    return cleaned.length > 26 ? `${cleaned.slice(0, 26)}…` : cleaned
  }
}

/** 为画布节点卡片提取 1~3 条高信息密度、已脱敏的核心参数摘要。 */
export function summarizeNodeParams(actionType: string, params?: Record<string, any>): WorkflowNodeSummary {
  const norm = normalizeWorkflowActionType(actionType)
  const p = params && typeof params === 'object' ? params : {}
  const chips: WorkflowNodeParamChip[] = []

  switch (norm) {
    case 'FetchRssAction': {
      const host = extractSafeUrlHost(p.url)
      if (host) chips.push({ label: host, tone: 'info' })
      if (p.only_new) chips.push({ label: '仅追新', tone: 'ok' })
      if (p.match_media) chips.push({ label: '识别媒体' })
      if (p.proxy) chips.push({ label: '代理', tone: 'warn' })
      break
    }
    case 'FetchTorrentsAction': {
      const mode = String(p.search_type || 'keyword')
      if (mode === 'media') {
        chips.push({ label: '按上游媒体', tone: 'info' })
      } else {
        const kw = String(p.name || '').trim()
        if (kw) chips.push({ label: `关键词: ${kw}`, tone: 'info' })
        if (p.year) chips.push({ label: `${p.year}年` })
        if (p.season !== null && p.season !== undefined && p.season !== '') chips.push({ label: `S${String(p.season).padStart(2, '0')}` })
      }
      if (Array.isArray(p.sites) && p.sites.length > 0) {
        chips.push({ label: `${p.sites.length} 个站点` })
      }
      if (p.only_new) chips.push({ label: '仅追新', tone: 'ok' })
      break
    }
    case 'FetchMediasAction': {
      const srcType = String(p.source_type || 'ranking')
      if (srcType === 'ranking') {
        const sources = Array.isArray(p.sources) ? p.sources.map(String).filter(Boolean) : []
        if (sources.length === 1) {
          chips.push({ label: RANKING_LABEL_MAP[sources[0]] || sources[0], tone: 'info' })
        } else if (sources.length > 1) {
          chips.push({ label: `${RANKING_LABEL_MAP[sources[0]] || sources[0]} +${sources.length - 1}`, tone: 'info' })
        }
      } else if (p.api_path) {
        const apiPath = String(p.api_path).replace(/^\/api\/v1\//, '')
        chips.push({ label: apiPath.length > 26 ? `${apiPath.slice(0, 26)}…` : apiPath, tone: 'info' })
      }
      break
    }
    case 'FetchDownloadsAction': {
      chips.push({ label: p.downloader ? String(p.downloader) : '默认下载器', tone: 'info' })
      if (p.loop && Number(p.loop_interval) > 0) {
        chips.push({ label: `轮询 ${p.loop_interval}s`, tone: 'warn' })
      }
      break
    }
    case 'ScanFileAction': {
      const st = String(p.storage || 'local')
      chips.push({ label: st === 'u115' ? '115 网盘' : st === 'local' ? '本地' : st, tone: 'info' })
      if (p.directory) {
        const dir = String(p.directory).trim()
        chips.push({ label: dir.length > 22 ? `…${dir.slice(-20)}` : dir })
      }
      break
    }
    case 'FilterMediasAction': {
      if (p.type) chips.push({ label: String(p.type), tone: 'violet' })
      const vote = p.vote ?? p.min_vote
      if (vote !== null && vote !== undefined && vote !== '') {
        chips.push({ label: `评分 ≥ ${vote}`, tone: 'violet' })
      }
      if (p.year) chips.push({ label: `${p.year}年` })
      break
    }
    case 'FilterTorrentsAction': {
      const groups = Array.isArray(p.rule_groups) ? p.rule_groups.map(String).filter(Boolean) : []
      if (groups.length === 1) {
        chips.push({ label: `规则组: ${groups[0]}`, tone: 'violet' })
      } else if (groups.length > 1) {
        chips.push({ label: `${groups.length} 个规则组`, tone: 'violet' })
      }
      if (p.resolution) chips.push({ label: String(p.resolution) })
      if (p.quality) chips.push({ label: String(p.quality) })
      if (p.include) chips.push({ label: `含: ${String(p.include).slice(0, 14)}` })
      if (p.exclude) chips.push({ label: `排: ${String(p.exclude).slice(0, 14)}`, tone: 'warn' })
      if (p.max_age_hours) chips.push({ label: `≤${p.max_age_hours}h` })
      break
    }
    case 'AddDownloadAction': {
      chips.push({ label: p.downloader ? String(p.downloader) : '默认下载器', tone: 'ok' })
      if (p.only_lack) chips.push({ label: '仅缺集', tone: 'info' })
      if (p.max_downloads) chips.push({ label: `上限 ${p.max_downloads}` })
      if (p.labels) chips.push({ label: `#${String(p.labels).split(',')[0]}` })
      break
    }
    case 'AddSubscribeAction': {
      const groups = Array.isArray(p.filter_groups) ? p.filter_groups.map(String).filter(Boolean) : []
      if (groups.length > 0) {
        chips.push({ label: `${groups.length} 个规则组`, tone: 'ok' })
      } else {
        chips.push({ label: '默认订阅规则', tone: 'ok' })
      }
      break
    }
    case 'TransferFileAction': {
      const src = String(p.source || 'downloads')
      chips.push({ label: src === 'fileitems' ? '来源: 扫描队列' : '来源: 下载任务', tone: 'ok' })
      break
    }
    case 'ScrapeFileAction': {
      const st = String(p.storage || 'local')
      chips.push({ label: st === 'u115' ? '115 网盘' : '本地媒体库', tone: 'ok' })
      break
    }
    case 'SendMessageAction': {
      const clients = Array.isArray(p.client) ? p.client.map(String).filter(Boolean) : p.client ? [String(p.client)] : []
      if (clients.length > 0) {
        chips.push({ label: clients.slice(0, 2).join(' · '), tone: 'ok' })
      } else {
        chips.push({ label: '全部通知渠道', tone: 'ok' })
      }
      if (p.userid) chips.push({ label: `用户: ${p.userid}` })
      break
    }
    case 'SendEventAction': {
      chips.push({ label: p.event_type ? String(p.event_type) : 'workflow.execution', tone: 'ok' })
      break
    }
    case 'InvokePluginAction': {
      if (p.plugin_id) chips.push({ label: String(p.plugin_id), tone: 'ok' })
      if (p.action_id) chips.push({ label: String(p.action_id) })
      break
    }
    case 'NoteAction': {
      const text = String(p.text || p.note || p.content || '').trim()
      return { chips: [], noteText: text || undefined }
    }
    default: {
      if (norm.toLowerCase().startsWith('plugin.')) {
        const parts = norm.split('.')
        if (parts.length >= 3) {
          chips.push({ label: parts[1], tone: 'ok' })
          chips.push({ label: parts.slice(2).join('.') })
        }
      }
      break
    }
  }

  return { chips: chips.slice(0, 3) }
}

/** 统一构造高对比度、自适应明暗双主题与模拟状态的 React Flow 连线样式。 */
export function buildStyledWorkflowEdge(
  edge: Edge<WorkflowEdgeData>,
  opts?: { selected?: boolean },
): Edge<WorkflowEdgeData> {
  const simState = edge.data?.simState
  const isSelected = Boolean(opts?.selected ?? edge.selected)

  let stroke = 'var(--fg-secondary)'
  let strokeWidth = 2
  let strokeDasharray: string | undefined
  let opacity = 0.88
  let animated = Boolean(edge.animated)

  if (simState === 'matched') {
    stroke = 'var(--status-ok)'
    strokeWidth = 2.4
    opacity = 1
    animated = true
  } else if (simState === 'failed') {
    stroke = 'var(--status-err)'
    strokeWidth = 2.4
    opacity = 1
    animated = false
  } else if (simState === 'unmatched' || simState === 'skipped') {
    stroke = 'var(--fg-muted)'
    strokeWidth = 1.75
    strokeDasharray = '5 5'
    opacity = 0.55
    animated = false
  } else if (isSelected) {
    stroke = 'var(--accent-primary)'
    strokeWidth = 2.5
    opacity = 1
  }

  const condText = edge.data?.condition || (typeof edge.label === 'string' ? edge.label : '')

  return {
    ...edge,
    type: 'smoothstep',
    sourceHandle: WORKFLOW_HANDLE_OUT,
    targetHandle: WORKFLOW_HANDLE_IN,
    animated,
    label: condText || undefined,
    markerEnd: {
      type: MarkerType.ArrowClosed,
      width: 18,
      height: 18,
      color: stroke,
    },
    style: {
      stroke,
      strokeWidth,
      opacity,
      ...(strokeDasharray ? { strokeDasharray } : {}),
    },
    labelStyle: {
      fill: simState === 'matched' ? 'var(--status-ok)' : isSelected ? 'var(--accent-primary)' : 'var(--fg-primary)',
      fontSize: 11,
      fontWeight: 500,
      fontFamily: 'var(--font-mono)',
    },
    labelBgStyle: {
      fill: 'var(--bg-surface)',
      stroke: isSelected ? 'var(--accent-primary)' : 'var(--border-strong)',
      strokeWidth: 1,
    },
    labelBgPadding: [6, 3],
    labelBgBorderRadius: 6,
  }
}

function normalizeArrayOrObjectRecords<T extends Record<string, any>>(input: unknown): T[] {
  if (Array.isArray(input)) {
    return input.filter((it): it is T => Boolean(it && typeof it === 'object'))
  }
  if (input && typeof input === 'object') {
    return Object.entries(input as Record<string, any>)
      .filter(([, v]) => Boolean(v && typeof v === 'object'))
      .map(([k, v]) => ({ id: k, ...(v as Record<string, any>) }) as unknown as T)
  }
  return []
}

/**
 * 将后端存量 @vue-flow 格式的 actions/flows 无损转换为 React Flow 节点与边：
 * - 统一把存量异构 sourceHandle/targetHandle（如 output/input/right/left）归一化为标准 'out'/'in'，
 *   根治 React Flow 找不到 Handle 而静默丢弃整条连线的 Bug；
 * - 原始 Handle 完整备份在 edge.data.__meta 中，确保 reactFlowToBackend 100% 无损往返。
 */
export function backendToReactFlow(
  actionsInput: BackendAction[] = [],
  flowsInput: BackendFlow[] = [],
): { nodes: Node<WorkflowNodeData>[]; edges: Edge<WorkflowEdgeData>[] } {
  const actions = normalizeArrayOrObjectRecords<BackendAction>(actionsInput)
  const flows = normalizeArrayOrObjectRecords<BackendFlow>(flowsInput)

  const nodeIds = new Set<string>()
  const nodes: Node<WorkflowNodeData>[] = actions.map((action, index) => {
    const { position, data, ...restTopLevel } = action
    const id = String(action.id ?? `action_${index + 1}`)
    nodeIds.add(id)
    const safePos =
      position && typeof position.x === 'number' && typeof position.y === 'number' && Number.isFinite(position.x) && Number.isFinite(position.y)
        ? { x: position.x, y: position.y }
        : { x: 80 + (index % 3) * 310, y: 80 + Math.floor(index / 3) * 150 }

    const catalog = findWorkflowActionCatalog(action.type)
    const clonedMeta: Record<string, any> = structuredClone(restTopLevel)
    const clonedParams: Record<string, any> = data && typeof data === 'object' && !Array.isArray(data) ? structuredClone(data) : {}

    return {
      id,
      type: 'workflowAction',
      position: safePos,
      data: {
        label: action.name || catalog?.name || action.type,
        actionType: action.type,
        description: action.description || catalog?.description,
        params: clonedParams,
        __meta: clonedMeta,
      },
    }
  })

  const edges: Edge<WorkflowEdgeData>[] = []
  flows.forEach((flow, index) => {
    const { id, source, target, sourceHandle, targetHandle, label, animated, condition, ...restTopLevel } = flow
    const src = String(source ?? '').trim()
    const tgt = String(target ?? '').trim()
    if (!src || !tgt) return
    if (nodeIds.size > 0 && (!nodeIds.has(src) || !nodeIds.has(tgt))) return

    const edgeId = id ? String(id) : `e-${src}-${tgt}-${index}`
    const flowCond =
      typeof condition === 'string' && condition.trim() !== ''
        ? condition
        : typeof (restTopLevel.data as Record<string, any> | undefined)?.condition === 'string'
          ? String((restTopLevel.data as Record<string, any>).condition)
          : ''

    const clonedMeta: Record<string, any> = structuredClone({
      ...restTopLevel,
      ...(id !== undefined ? { id } : {}),
      ...(animated !== undefined ? { animated } : {}),
      ...(label !== undefined ? { label } : {}),
      __origSource: src,
      __origTarget: tgt,
      ...(sourceHandle !== undefined ? { __origSourceHandle: sourceHandle } : {}),
      ...(targetHandle !== undefined ? { __origTargetHandle: targetHandle } : {}),
    })

    const baseEdge: Edge<WorkflowEdgeData> = {
      id: edgeId,
      source: src,
      target: tgt,
      sourceHandle: WORKFLOW_HANDLE_OUT,
      targetHandle: WORKFLOW_HANDLE_IN,
      label: flowCond || (typeof label === 'string' ? label : undefined),
      animated: Boolean(animated),
      data: {
        condition: flowCond,
        __meta: clonedMeta,
      },
    }
    edges.push(buildStyledWorkflowEdge(baseEdge))
  })

  return { nodes, edges }
}

/**
 * 将 React Flow 节点与边 100% 无损摊回后端 Action/Flow Schema，
 * 严禁丢弃 join_policy/fail_policy/branch_policy/concurrency_key/timeout/retry、原始 sourceHandle/targetHandle 或任何未知扩展键。
 */
export function reactFlowToBackend(
  nodes: Node<WorkflowNodeData>[],
  edges: Edge<WorkflowEdgeData>[],
): { actions: BackendAction[]; flows: BackendFlow[] } {
  const actions: BackendAction[] = nodes.map(node => {
    const meta = node.data?.__meta ? structuredClone(node.data.__meta) : {}
    const params = node.data?.params ? structuredClone(node.data.params) : {}

    return {
      ...meta,
      id: node.id,
      type: (node.data?.actionType || meta.type || 'NoteAction') as string,
      name: (node.data?.label || meta.name || node.data?.actionType) as string,
      ...(node.data?.description !== undefined ? { description: node.data.description } : {}),
      position: { x: Math.round(node.position.x), y: Math.round(node.position.y) },
      data: params,
    }
  })

  const flows: BackendFlow[] = edges.map(edge => {
    const meta = edge.data?.__meta ? structuredClone(edge.data.__meta) : {}
    const origSource = meta.__origSource
    const origTarget = meta.__origTarget
    const hasOrigSourceHandle = Object.prototype.hasOwnProperty.call(meta, '__origSourceHandle')
    const hasOrigTargetHandle = Object.prototype.hasOwnProperty.call(meta, '__origTargetHandle')
    const origSourceHandle = meta.__origSourceHandle
    const origTargetHandle = meta.__origTargetHandle
    delete meta.__origSource
    delete meta.__origTarget
    delete meta.__origSourceHandle
    delete meta.__origTargetHandle

    const out: BackendFlow = {
      ...meta,
      id: edge.id,
      source: edge.source,
      target: edge.target,
    }

    const sameEndpoints = origSource === edge.source && origTarget === edge.target
    if (sameEndpoints && hasOrigSourceHandle) {
      if (origSourceHandle !== undefined) out.sourceHandle = origSourceHandle
    } else if (edge.sourceHandle !== undefined && edge.sourceHandle !== null) {
      out.sourceHandle = edge.sourceHandle
    }
    if (sameEndpoints && hasOrigTargetHandle) {
      if (origTargetHandle !== undefined) out.targetHandle = origTargetHandle
    } else if (edge.targetHandle !== undefined && edge.targetHandle !== null) {
      out.targetHandle = edge.targetHandle
    }

    if (edge.data?.condition !== undefined && edge.data.condition !== '') {
      out.condition = edge.data.condition
    } else {
      delete out.condition
    }
    if (typeof edge.label === 'string' && edge.label && !out.condition) {
      out.label = edge.label
    }
    if (edge.animated !== undefined) {
      out.animated = edge.animated
    }
    return out
  })

  return { actions, flows }
}

/**
 * 拓扑分层（Kahn + 最长路径深度 + 重心防交叉）一键自动排版算法：
 * - 按依赖层级从左到右整齐排布（水平间距 310px，同层垂直间距 148px，列垂直居中对齐）；
 * - 孤立执行节点与独立备注节点（NoteAction）整齐排列在主流程下方，不破坏主链路对称美感。
 */
export function autoLayoutWorkflowNodes(
  nodes: Node<WorkflowNodeData>[],
  edges: Edge<WorkflowEdgeData>[],
): Node<WorkflowNodeData>[] {
  if (nodes.length === 0) return nodes

  const COL_GAP = 310
  const ROW_GAP = 148
  const START_X = 64
  const START_Y = 64

  const nodeMap = new Map(nodes.map(n => [n.id, n]))
  const orderIndex = new Map(nodes.map((n, idx) => [n.id, idx]))

  // 统计每个节点的连接度
  const degree = new Map<string, number>()
  const adj = new Map<string, string[]>()
  const parents = new Map<string, string[]>()
  const inDegree = new Map<string, number>()
  for (const n of nodes) {
    degree.set(n.id, 0)
    adj.set(n.id, [])
    parents.set(n.id, [])
    inDegree.set(n.id, 0)
  }

  const seenEdge = new Set<string>()
  for (const e of edges) {
    if (!nodeMap.has(e.source) || !nodeMap.has(e.target) || e.source === e.target) continue
    const pairKey = `${e.source}->${e.target}`
    if (seenEdge.has(pairKey)) continue
    seenEdge.add(pairKey)
    adj.get(e.source)!.push(e.target)
    parents.get(e.target)!.push(e.source)
    inDegree.set(e.target, (inDegree.get(e.target) || 0) + 1)
    degree.set(e.source, (degree.get(e.source) || 0) + 1)
    degree.set(e.target, (degree.get(e.target) || 0) + 1)
  }

  const noteIsolated: string[] = []
  const workIsolated: string[] = []
  const connectedIds: string[] = []

  for (const n of nodes) {
    const isNote = normalizeWorkflowActionType(n.data?.actionType) === 'NoteAction'
    if ((degree.get(n.id) || 0) === 0) {
      if (isNote) noteIsolated.push(n.id)
      else workIsolated.push(n.id)
    } else {
      connectedIds.push(n.id)
    }
  }

  // 如果全部都没有连线，就把非备注节点当做一行顺序流排布
  const mainIds = connectedIds.length > 0 ? connectedIds : workIsolated
  const extraIsolated = connectedIds.length > 0 ? workIsolated : []

  const layerOf = new Map<string, number>()
  if (connectedIds.length > 0) {
    // Kahn 拓扑分层（最长路径深度，合流节点落于所有上游最右侧）
    const remIn = new Map<string, number>()
    for (const id of mainIds) {
      remIn.set(id, inDegree.get(id) || 0)
    }
    const queue: string[] = mainIds.filter(id => (remIn.get(id) || 0) === 0)
    for (const id of queue) {
      layerOf.set(id, 0)
    }
    let head = 0
    while (head < queue.length) {
      const u = queue[head++]
      const uLayer = layerOf.get(u) ?? 0
      for (const v of adj.get(u) || []) {
        if (!remIn.has(v)) continue
        const nextLayer = Math.max(layerOf.get(v) ?? 0, uLayer + 1)
        layerOf.set(v, nextLayer)
        const nextIn = (remIn.get(v) || 1) - 1
        remIn.set(v, nextIn)
        if (nextIn === 0) {
          queue.push(v)
        }
      }
    }
    // 环路兜底分配，保证所有节点都有层级
    let maxLayer = 0
    for (const lv of layerOf.values()) {
      if (lv > maxLayer) maxLayer = lv
    }
    for (const id of mainIds) {
      if (!layerOf.has(id)) {
        maxLayer += 1
        layerOf.set(id, maxLayer)
      }
    }
  } else {
    mainIds.forEach((id, idx) => {
      layerOf.set(id, idx % 4)
    })
  }

  // 按层聚合
  const columns = new Map<number, string[]>()
  for (const id of mainIds) {
    const col = layerOf.get(id) ?? 0
    if (!columns.has(col)) columns.set(col, [])
    columns.get(col)!.push(id)
  }

  const sortedCols = Array.from(columns.keys()).sort((a, b) => a - b)
  const positions = new Map<string, { x: number; y: number }>()

  // 计算最大列高用于垂直居中对齐
  let maxRows = 1
  for (const col of sortedCols) {
    const list = columns.get(col)!
    if (list.length > maxRows) maxRows = list.length
  }
  const totalMainHeight = (maxRows - 1) * ROW_GAP

  // 按列推进：利用上游父节点平均 Y 重心排序减少交叉
  for (const col of sortedCols) {
    const list = columns.get(col)!
    list.sort((a, b) => {
      const avgY = (nid: string): number => {
        const ps = (parents.get(nid) || []).filter(pid => positions.has(pid))
        if (ps.length === 0) return (orderIndex.get(nid) ?? 0) * 1000
        return ps.reduce((sum, pid) => sum + (positions.get(pid)?.y ?? 0), 0) / ps.length
      }
      const diff = avgY(a) - avgY(b)
      if (Math.abs(diff) > 0.5) return diff
      return (orderIndex.get(a) ?? 0) - (orderIndex.get(b) ?? 0)
    })

    const colHeight = (list.length - 1) * ROW_GAP
    const offsetY = START_Y + Math.round((totalMainHeight - colHeight) / 2)
    list.forEach((id, rowIdx) => {
      positions.set(id, {
        x: START_X + col * COL_GAP,
        y: offsetY + rowIdx * ROW_GAP,
      })
    })
  }

  // 主流程最大底边 Y
  let bottomY = START_Y
  for (const pos of positions.values()) {
    if (pos.y > bottomY) bottomY = pos.y
  }
  let nextRowY = positions.size > 0 ? bottomY + ROW_GAP + 28 : START_Y

  // 孤立执行节点整齐排列在主流程图下方
  if (extraIsolated.length > 0) {
    extraIsolated.forEach((id, idx) => {
      const col = idx % 4
      const row = Math.floor(idx / 4)
      positions.set(id, {
        x: START_X + col * COL_GAP,
        y: nextRowY + row * ROW_GAP,
      })
    })
    nextRowY += Math.ceil(extraIsolated.length / 4) * ROW_GAP + 16
  }

  // 备注节点整齐排在底部
  if (noteIsolated.length > 0) {
    noteIsolated.forEach((id, idx) => {
      const col = idx % 4
      const row = Math.floor(idx / 4)
      positions.set(id, {
        x: START_X + col * COL_GAP,
        y: nextRowY + row * ROW_GAP,
      })
    })
  }

  return nodes.map(node => {
    const pos = positions.get(node.id)
    return pos ? { ...node, position: pos } : node
  })
}

/** 依据 flows 拓扑顺序排列动作列表，供工作流列表页极简步骤链条预览使用。 */
export function orderWorkflowActionsForPreview(
  actionsInput?: Record<string, any>[],
  flowsInput?: Record<string, any>[],
): BackendAction[] {
  const actions = normalizeArrayOrObjectRecords<BackendAction>(actionsInput)
  if (actions.length <= 1) return actions
  const flows = normalizeArrayOrObjectRecords<BackendFlow>(flowsInput)
  if (flows.length === 0) return actions

  const actionMap = new Map<string, BackendAction>()
  const inDeg = new Map<string, number>()
  const adj = new Map<string, string[]>()
  for (const act of actions) {
    const id = String(act.id || '')
    if (!id) continue
    actionMap.set(id, act)
    inDeg.set(id, 0)
    adj.set(id, [])
  }
  for (const fl of flows) {
    const s = String(fl.source || '')
    const t = String(fl.target || '')
    if (!actionMap.has(s) || !actionMap.has(t) || s === t) continue
    adj.get(s)!.push(t)
    inDeg.set(t, (inDeg.get(t) || 0) + 1)
  }

  const queue: string[] = []
  for (const act of actions) {
    const id = String(act.id || '')
    if (id && (inDeg.get(id) || 0) === 0) queue.push(id)
  }
  const ordered: BackendAction[] = []
  const visited = new Set<string>()
  let head = 0
  while (head < queue.length) {
    const cur = queue[head++]
    if (visited.has(cur)) continue
    visited.add(cur)
    const a = actionMap.get(cur)
    if (a) ordered.push(a)
    for (const nxt of adj.get(cur) || []) {
      const rem = (inDeg.get(nxt) || 1) - 1
      inDeg.set(nxt, rem)
      if (rem === 0) queue.push(nxt)
    }
  }
  for (const act of actions) {
    const id = String(act.id || '')
    if (!id || !visited.has(id)) ordered.push(act)
  }
  return ordered
}
