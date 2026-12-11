import type { NeoLogScopeInfo } from '@/lib/api/types'

export const STANDARD_LOG_SCOPES: NeoLogScopeInfo[] = [
  { id: 'all', name: '全局摘要', description: '全站主日志（高频域仅 WARN/ERROR 镜像）', category: 'overview', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'subscribe', name: '订阅追更', description: '播出日历调度、在途租约与洗版决策', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'search', name: '资源聚搜', description: '多站并发搜索、早停与 L1-L3 过滤', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'download', name: '下载器', description: 'qB / TR / rTorrent 推送与状态同步', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'transfer', name: '整理入库', description: 'NeoLex v2 识别、重命名与上云整理', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'cloud115', name: '115 与 STRM', description: '双通道 QoS、秒传续传、LifeEvent 与 CloudGuard', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'mediaproxy', name: 'Neo-Warp 302', description: 'Emby/Jellyfin 302 反代、预热与 MediaStreams 回填', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'metadata', name: '元数据刮削', description: 'TMDB / 豆瓣 / Bangumi / TSLM 识别请求', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'mediaserver', name: '媒体服务器', description: 'Emby/Plex 局部刷新与 Webhook 删片审批', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'workflow', name: '工作流', description: 'DAG 节点调度与 Simulate 沙盒', category: 'business', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'notification', name: '消息通知', description: 'Telegram Rich HTML / WeCom / AppPush 回调', category: 'system', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'plugin', name: '插件宿主', description: 'Unix Socket 守护与子进程 stdout/stderr 捕获', category: 'plugin', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
  { id: 'system', name: '系统内核', description: 'DB 双池、认证、调度器与全局错误镜像', category: 'system', file_size: 0, latest_seq: 0, error_count_1h: 0, warn_count_1h: 0 },
]

export interface RawLogScopeStatus {
  // Go NeoLog v2 真实字段（internal/domain/logging.go）
  scope?: string
  label?: string
  level?: string
  default_level?: string
  override_until?: string | null
  error_count_1h?: number
  warning_count_1h?: number
  total_buffered?: number
  // 兼容旧版 / 别名字段
  id?: string
  name?: string
  description?: string
  category?: string
  file_size?: number
  latest_seq?: number
  warn_count_1h?: number
  debug_ttl_until?: string | null
}

export interface RawLogScopesPayload {
  scopes?: RawLogScopeStatus[]
  data?: RawLogScopeStatus[]
  plugins?: RawLogScopeStatus[]
  total_size?: number
  total_quota_mb?: number
}

function normalizeSingleScope(raw: RawLogScopeStatus): NeoLogScopeInfo | null {
  const id = (raw.id || raw.scope || '').trim()
  if (!id) return null
  const isPlugin = id.startsWith('plugin:')
  return {
    id,
    name: raw.name || raw.label || (isPlugin ? id.slice('plugin:'.length) : id),
    description: raw.description,
    category: raw.category || (isPlugin ? 'plugin' : undefined),
    file_size: raw.file_size ?? 0,
    latest_seq: raw.latest_seq ?? raw.total_buffered ?? 0,
    error_count_1h: raw.error_count_1h ?? 0,
    warn_count_1h: raw.warn_count_1h ?? raw.warning_count_1h ?? 0,
    level: raw.level ? (raw.level.toUpperCase() as NeoLogScopeInfo['level']) : undefined,
    debug_ttl_until: raw.debug_ttl_until ?? raw.override_until ?? null,
  }
}

/**
 * 归一化后端 /api/v1/system/logging/scopes 响应：
 * 同时兼容 Go NeoLog v2 (`scope`/`label`/`warning_count_1h`/`override_until` 及 `scopes` 内联 `plugin:*`)
 * 与旧版 (`id`/`name`/`warn_count_1h`/`plugins`) 格式。
 */
export function normalizeLogScopesResponse(payload?: RawLogScopesPayload | null): {
  scopes: NeoLogScopeInfo[]
  totalSize: number
  totalQuotaMb: number
  errorCount1h: number
} {
  const rawScopes = Array.isArray(payload?.scopes)
    ? payload!.scopes
    : Array.isArray(payload?.data)
      ? payload!.data
      : []
  const rawPlugins = Array.isArray(payload?.plugins) ? payload!.plugins : []

  const coreIds = new Set(STANDARD_LOG_SCOPES.map(s => s.id))
  const serverMap = new Map<string, NeoLogScopeInfo>()
  const extraPlugins = new Map<string, NeoLogScopeInfo>()

  for (const item of rawScopes) {
    const norm = normalizeSingleScope(item)
    if (!norm) continue
    if (coreIds.has(norm.id)) {
      serverMap.set(norm.id, norm)
    } else if (norm.id.startsWith('plugin:')) {
      extraPlugins.set(norm.id, { ...norm, category: 'plugin' })
    } else {
      serverMap.set(norm.id, norm)
    }
  }

  for (const item of rawPlugins) {
    const norm = normalizeSingleScope(item)
    if (!norm) continue
    const pid = norm.id.startsWith('plugin:') ? norm.id : `plugin:${norm.id}`
    if (!extraPlugins.has(pid)) {
      extraPlugins.set(pid, { ...norm, id: pid, category: 'plugin' })
    }
  }

  const mergedCore = STANDARD_LOG_SCOPES.map(base => {
    const srv = serverMap.get(base.id)
    if (!srv) return base
    return {
      ...base,
      ...srv,
      // 保留前端默认清晰描述，避免后端未下发 description 时覆盖成 undefined
      description: srv.description || base.description,
      name: srv.name || base.name,
    }
  })

  const allScopes = [...mergedCore, ...Array.from(extraPlugins.values())]
  const allItem = mergedCore.find(s => s.id === 'all')
  const errorCount1h =
    allItem && allItem.error_count_1h > 0
      ? allItem.error_count_1h
      : allScopes.filter(s => s.id !== 'all').reduce((acc, s) => acc + (s.error_count_1h || 0), 0)

  const computedSize = allScopes.reduce((acc, s) => acc + (s.id === 'all' ? 0 : s.file_size || 0), 0)
  return {
    scopes: allScopes,
    totalSize: payload?.total_size ?? computedSize,
    totalQuotaMb: payload?.total_quota_mb && payload.total_quota_mb > 0 ? payload.total_quota_mb : 200,
    errorCount1h,
  }
}

export function formatDebugRemaining(until?: string | null): string | null {
  if (!until) return null
  const ms = Date.parse(until) - Date.now()
  if (Number.isNaN(ms) || ms <= 0) return null
  const mins = Math.max(1, Math.ceil(ms / 60000))
  return `${mins}m`
}
