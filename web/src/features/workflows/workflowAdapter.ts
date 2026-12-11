import type { Edge, Node } from '@xyflow/react'

export interface WorkflowActionCatalogItem {
  type: string
  name: string
  category: 'source' | 'filter' | 'action' | 'utility'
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
    defaultData: { search_type: 'keyword', name: '', year: '', type: '', season: null, sites: [], match_media: true, only_new: false },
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
    defaultData: { rule_groups: [], quality: '', resolution: '', effect: '', include: '', exclude: '', size: '', max_age_hours: null },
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

/**
 * 将后端存量 @vue-flow 格式的 actions/flows 无损转换为 React Flow 节点与边。
 */
export function backendToReactFlow(
  actions: BackendAction[] = [],
  flows: BackendFlow[] = [],
): { nodes: Node<WorkflowNodeData>[]; edges: Edge<WorkflowEdgeData>[] } {
  const nodes: Node<WorkflowNodeData>[] = actions.map((action, index) => {
    const { position, data, ...restTopLevel } = action
    const safePos =
      position && typeof position.x === 'number' && typeof position.y === 'number'
        ? { x: position.x, y: position.y }
        : { x: 80 + (index % 3) * 280, y: 80 + Math.floor(index / 3) * 150 }

    const catalog = WORKFLOW_ACTION_CATALOG.find(c => c.type === action.type)
    const clonedMeta: Record<string, any> = structuredClone(restTopLevel)
    const clonedParams: Record<string, any> = data && typeof data === 'object' ? structuredClone(data) : {}

    return {
      id: String(action.id),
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

  const edges: Edge<WorkflowEdgeData>[] = flows.map((flow, index) => {
    const { id, source, target, sourceHandle, targetHandle, label, animated, condition, ...restTopLevel } = flow
    const edgeId = id ? String(id) : `e-${source}-${target}-${index}`
    const clonedMeta: Record<string, any> = structuredClone({
      ...restTopLevel,
      ...(id !== undefined ? { id } : {}),
      ...(animated !== undefined ? { animated } : {}),
      ...(label !== undefined ? { label } : {}),
    })

    return {
      id: edgeId,
      source: String(source),
      target: String(target),
      sourceHandle: sourceHandle ?? undefined,
      targetHandle: targetHandle ?? undefined,
      label: condition || label,
      animated: Boolean(animated),
      data: {
        condition,
        __meta: clonedMeta,
      },
    }
  })

  return { nodes, edges }
}

/**
 * 将 React Flow 节点与边 100% 无损摊回后端 Action/Flow Schema，
 * 严禁丢弃 join_policy/fail_policy/branch_policy/concurrency_key/timeout/retry 或任何未知扩展键。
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
    const out: BackendFlow = {
      ...meta,
      id: edge.id,
      source: edge.source,
      target: edge.target,
    }
    if (edge.sourceHandle !== undefined && edge.sourceHandle !== null) out.sourceHandle = edge.sourceHandle
    if (edge.targetHandle !== undefined && edge.targetHandle !== null) out.targetHandle = edge.targetHandle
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
