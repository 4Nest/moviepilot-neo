import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useInRouterContext, useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useVirtualizer } from '@tanstack/react-virtual'
import {
  AlertCircle,
  ArrowDownUp,
  ArrowRight,
  ArrowUp,
  Bell,
  Bug,
  CheckCheck,
  ChevronDown,
  ChevronRight,
  Cloud,
  Copy,
  Cpu,
  Download,
  FileArchive,
  FileText,
  Filter,
  FolderInput,
  GitBranch,
  HardDrive,
  Layers,
  MoreHorizontal,
  Puzzle,
  RefreshCw,
  Rss,
  Search,
  Server,
  SlidersHorizontal,
  Sparkles,
  Tags,
  Trash2,
  Workflow,
  X,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  CodeBlock,
  DangerConfirmDialog,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  InlineNote,
  Popover,
  PopoverContent,
  PopoverTrigger,
  QueryErrorState,
  SearchInput,
  Select,
  Skeleton,
  cn,
  formatBytes,
  formatTimeMs,
  toast,
} from '@/design-system'
import { api, apiRequest } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import { createFetchSSE } from '@/lib/api/sse'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { NeoLogRecord, NeoLogScopeInfo } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import {
  STANDARD_LOG_SCOPES,
  formatDebugRemaining,
  normalizeLogScopesResponse,
  type RawLogScopesPayload,
} from './logScopes'
import {
  extractHighValueFieldPills,
  sanitizeLogFields,
  type LogFieldPillTone,
} from './logFieldSummary'
import { resolveLogTroubleshootingHint } from './logTroubleshooting'

export { STANDARD_LOG_SCOPES }

/**
 * 路由感知动作按钮：在 Router 上下文中使用无刷新 navigate，在独立挂载单测中安全降级。
 */
function RouterActionButton({
  to,
  label,
  className,
}: {
  to: string
  label: string
  className?: string
}) {
  const inRouter = useInRouterContext()
  if (inRouter) {
    return <InnerRouterActionButton to={to} label={label} className={className} />
  }
  return (
    <a
      href={to}
      onClick={e => {
        e.preventDefault()
        useUIStore.getState().closeLogModal()
      }}
      className={className}
    >
      <span>{label}</span>
      <ArrowRight className="h-3 w-3" />
    </a>
  )
}

function InnerRouterActionButton({
  to,
  label,
  className,
}: {
  to: string
  label: string
  className?: string
}) {
  const navigate = useNavigate()
  return (
    <button
      type="button"
      onClick={e => {
        e.stopPropagation()
        useUIStore.getState().closeLogModal()
        navigate(to)
      }}
      className={className}
    >
      <span>{label}</span>
      <ArrowRight className="h-3 w-3" />
    </button>
  )
}

const LEVEL_SEGMENTS = ['ALL', 'DEBUG', 'INFO', 'WARN', 'ERROR'] as const

type LogSseState = 'connecting' | 'live' | 'paused' | 'error' | 'disconnected'

function normalizeLevelKey(level: string): 'DEBUG' | 'INFO' | 'WARN' | 'ERROR' {
  const up = (level || 'INFO').toUpperCase()
  if (up === 'ERROR' || up === 'FATAL' || up === 'CRIT' || up === 'CRITICAL') return 'ERROR'
  if (up === 'WARN' || up === 'WARNING') return 'WARN'
  if (up === 'DEBUG') return 'DEBUG'
  return 'INFO'
}

function levelBadgeTone(level: string): 'err' | 'warn' | 'accent' | 'neutral' {
  const k = normalizeLevelKey(level)
  if (k === 'ERROR') return 'err'
  if (k === 'WARN') return 'warn'
  if (k === 'DEBUG') return 'accent'
  return 'neutral'
}

function levelTextColor(level: string): string {
  const k = normalizeLevelKey(level)
  if (k === 'ERROR') return 'text-[var(--status-err)]'
  if (k === 'WARN') return 'text-[var(--status-warn)]'
  if (k === 'DEBUG') return 'text-[var(--accent-text)]'
  return 'text-[var(--status-info)]'
}

function levelDotColor(level: string): string {
  const k = normalizeLevelKey(level)
  if (k === 'ERROR') return 'bg-[var(--status-err)]'
  if (k === 'WARN') return 'bg-[var(--status-warn)]'
  if (k === 'DEBUG') return 'bg-[var(--accent-primary)]'
  return 'bg-[var(--status-info)]'
}

function fieldPillToneClass(tone: LogFieldPillTone): string {
  if (tone === 'err') {
    return 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)] text-[var(--status-err)] border-transparent'
  }
  return 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-[var(--mp-hairline)]'
}

interface DisplayLogRow {
  key: string
  primary: NeoLogRecord
  items: NeoLogRecord[]
  count: number
}

function logRepeatSignature(rec: NeoLogRecord): string {
  return `${rec.scope}\u0000${normalizeLevelKey(rec.level)}\u0000${rec.msg || rec.message || ''}`
}

/**
 * 将连续相邻且 scope + level + msg 完全相同的日志折叠为单行展示：
 * - primary 始终指向同组最新一条，便于展开直接定位最近报错；
 * - key 取同组最早 seq，SSE 追加同错日志时不会打断当前展开态。
 */
function buildDisplayLogRows(records: NeoLogRecord[], collapseRepeats: boolean): DisplayLogRow[] {
  if (!collapseRepeats) {
    return records.map(rec => ({
      key: String(rec.seq),
      primary: rec,
      items: [rec],
      count: 1,
    }))
  }
  const rows: DisplayLogRow[] = []
  let prevSig = ''
  for (const rec of records) {
    const sig = logRepeatSignature(rec)
    const last = rows[rows.length - 1]
    if (last && sig === prevSig) {
      last.items.push(rec)
      last.count += 1
      if (compareLogRecAsc(rec, last.primary) > 0) {
        last.primary = rec
      }
      const prevMinSeq = Number(last.key)
      if (Number.isFinite(prevMinSeq) && rec.seq < prevMinSeq) {
        last.key = String(rec.seq)
      }
    } else {
      rows.push({
        key: String(rec.seq),
        primary: rec,
        items: [rec],
        count: 1,
      })
      prevSig = sig
    }
  }
  return rows
}

function compareLogRecAsc(a: NeoLogRecord, b: NeoLogRecord): number {
  const tsDiff = (a.ts_ms ?? 0) - (b.ts_ms ?? 0)
  if (tsDiff !== 0) return tsDiff
  return (a.seq ?? 0) - (b.seq ?? 0)
}

function normalizeRecordsAsc(items: NeoLogRecord[]): NeoLogRecord[] {
  const map = new Map<string, NeoLogRecord>()
  for (const rec of items) {
    map.set(`${rec.ts_ms ?? 0}:${rec.seq}`, rec)
  }
  const sorted = Array.from(map.values()).sort(compareLogRecAsc)
  return sorted.length > 5000 ? sorted.slice(sorted.length - 5000) : sorted
}

function mergeLogBatchAsc(prev: NeoLogRecord[], batch: NeoLogRecord[]): NeoLogRecord[] {
  if (batch.length === 0) return prev
  const seen = new Set(prev.map(r => r.seq))
  const merged = [...prev]
  let needsSort = false
  let lastSeq = merged.length > 0 ? merged[merged.length - 1].seq : -Infinity
  for (const item of batch) {
    if (!seen.has(item.seq)) {
      if (item.seq < lastSeq) needsSort = true
      else lastSeq = item.seq
      merged.push(item)
      seen.add(item.seq)
    }
  }
  if (needsSort) merged.sort(compareLogRecAsc)
  return merged.length > 5000 ? merged.slice(merged.length - 5000) : merged
}

function formatCompactLogTs(rec: NeoLogRecord): { short: string; full: string } {
  if (typeof rec.ts_ms === 'number' && Number.isFinite(rec.ts_ms)) {
    const d = new Date(rec.ts_ms)
    if (!Number.isNaN(d.getTime())) {
      const pad = (n: number, l = 2) => String(n).padStart(l, '0')
      const md = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
      const hms = `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
      const ms = pad(d.getMilliseconds(), 3)
      return {
        short: `${md} ${hms}`,
        full: `${d.getFullYear()}-${md} ${hms}.${ms}`,
      }
    }
  }
  const raw = rec.timestamp || '—'
  return { short: raw.length > 14 ? raw.slice(5, 19) : raw, full: raw }
}

function formatSanitizedFieldsJson(fields?: Record<string, unknown>): string {
  const sanitized = sanitizeLogFields(fields)
  if (!sanitized) return '{}'
  return JSON.stringify(sanitized, null, 2)
}

function buildCopyableLogText(rec: NeoLogRecord, scopeLabel: string): string {
  const ts = formatCompactLogTs(rec)
  const header = `[${ts.full}] [${normalizeLevelKey(rec.level)}] [${scopeLabel}] #${rec.seq}`
  const msg = rec.msg || rec.message || ''
  const metaParts: string[] = []
  if (rec.source) metaParts.push(`来源: ${rec.source}`)
  if (rec.trace_id) metaParts.push(`链路: ${rec.trace_id}`)
  if (rec.span_ms !== undefined && rec.span_ms !== null) metaParts.push(`耗时: ${formatTimeMs(rec.span_ms)}`)
  const lines = [header, msg]
  if (metaParts.length > 0) lines.push(metaParts.join(' · '))
  if (rec.fields && Object.keys(rec.fields).length > 0) {
    lines.push(formatSanitizedFieldsJson(rec.fields))
  }
  return lines.join('\n')
}

function scopeIcon(id: string) {
  if (id === 'all') return <FileText className="h-3.5 w-3.5" />
  if (id === 'subscribe') return <Rss className="h-3.5 w-3.5" />
  if (id === 'search') return <Search className="h-3.5 w-3.5" />
  if (id === 'download') return <HardDrive className="h-3.5 w-3.5" />
  if (id === 'transfer') return <FolderInput className="h-3.5 w-3.5" />
  if (id === 'cloud115') return <Cloud className="h-3.5 w-3.5" />
  if (id === 'mediaproxy') return <Zap className="h-3.5 w-3.5" />
  if (id === 'metadata') return <Sparkles className="h-3.5 w-3.5" />
  if (id === 'mediaserver') return <Server className="h-3.5 w-3.5" />
  if (id === 'workflow') return <Workflow className="h-3.5 w-3.5" />
  if (id === 'notification') return <Bell className="h-3.5 w-3.5" />
  if (id === 'plugin' || id.startsWith('plugin:')) return <Puzzle className="h-3.5 w-3.5" />
  return <Cpu className="h-3.5 w-3.5" />
}

export interface LogConsolePanelProps {
  initialScope?: string
  initialTraceId?: string
  initialSearch?: string
  compact?: boolean
  embedded?: boolean
  hideSidebar?: boolean
}

export function LogConsolePanel({
  initialScope = 'all',
  initialTraceId,
  initialSearch = '',
  compact = false,
  embedded = false,
  hideSidebar = false,
}: LogConsolePanelProps) {
  const queryClient = useQueryClient()
  const privacyMode = useUIStore(s => s.privacyMode)
  const safeTitle = (val?: string | null) => (privacyMode || !val ? undefined : val)

  const [scope, setScope] = useState<string>(initialScope || 'all')
  const [levelFilter, setLevelFilter] = useState<string>('ALL')
  const [search, setSearch] = useState<string>(initialSearch || '')
  const [traceIdFilter, setTraceIdFilter] = useState<string>(initialTraceId || '')
  const [viewMode, setViewMode] = useState<'stream' | 'trace'>(initialTraceId ? 'trace' : 'stream')
  const [reverseOrder, setReverseOrder] = useState<boolean>(true)
  const [showFieldPills, setShowFieldPills] = useState<boolean>(false)
  const [collapseRepeats, setCollapseRepeats] = useState<boolean>(true)
  const [streaming, setStreaming] = useState<boolean>(!initialTraceId)
  const [sseState, setSseState] = useState<LogSseState>(initialTraceId ? 'paused' : 'connecting')
  const [sseReconnectNonce, setSseReconnectNonce] = useState<number>(0)
  const [records, setRecords] = useState<NeoLogRecord[]>([])
  const [pendingBuffer, setPendingBuffer] = useState<NeoLogRecord[]>([])
  const [expandedRows, setExpandedRows] = useState<Record<string, boolean>>({})
  const [selectedGroupSeqs, setSelectedGroupSeqs] = useState<Record<string, number>>({})
  const [expandedTraces, setExpandedTraces] = useState<Record<string, boolean>>({})
  const [debugBusy, setDebugBusy] = useState(false)
  const [ackBusy, setAckBusy] = useState(false)
  const [clearBusy, setClearBusy] = useState(false)
  const [clearConfirmOpen, setClearConfirmOpen] = useState(false)
  const [exportBusy, setExportBusy] = useState(false)

  const listParentRef = useRef<HTMLDivElement>(null)
  const lastEventIdRef = useRef<string | undefined>(undefined)
  const isReadingHistoryRef = useRef<boolean>(false)
  const reverseOrderRef = useRef<boolean>(reverseOrder)
  const viewModeRef = useRef<'stream' | 'trace'>(viewMode)
  const pendingBufferRef = useRef<NeoLogRecord[]>(pendingBuffer)

  reverseOrderRef.current = reverseOrder
  viewModeRef.current = viewMode
  pendingBufferRef.current = pendingBuffer

  useEffect(() => {
    if (initialScope) setScope(initialScope)
  }, [initialScope])

  useEffect(() => {
    if (initialTraceId !== undefined) {
      setTraceIdFilter(initialTraceId)
      if (initialTraceId) {
        setViewMode('trace')
        setStreaming(false)
      }
    }
  }, [initialTraceId])

  useEffect(() => {
    if (initialSearch !== undefined) setSearch(initialSearch)
  }, [initialSearch])

  // 切换板块或链路筛选时复位续传游标与未读暂存区，防止跨板块串日志
  useEffect(() => {
    lastEventIdRef.current = undefined
    isReadingHistoryRef.current = false
    setPendingBuffer([])
    setRecords([])
    setExpandedRows({})
    setSelectedGroupSeqs({})
  }, [scope, traceIdFilter])

  const scopesQuery = useQuery({
    queryKey: ['logging', 'scopes'],
    queryFn: () => api.get<RawLogScopesPayload>('system/logging/scopes'),
    refetchInterval: 15000,
  })

  const { scopes: mergedScopes, totalSize, totalQuotaMb, errorCount1h: globalUnreadErrCount } = useMemo(
    () => normalizeLogScopesResponse(scopesQuery.data),
    [scopesQuery.data],
  )

  const globalUnreadWarnCount = useMemo(() => {
    const allItem = mergedScopes.find(s => s.id === 'all')
    if (allItem && (allItem.warn_count_1h ?? 0) > 0) return allItem.warn_count_1h
    return mergedScopes.filter(s => s.id !== 'all').reduce((acc, s) => acc + (s.warn_count_1h || 0), 0)
  }, [mergedScopes])

  const groupedScopes = useMemo(() => {
    const overview: NeoLogScopeInfo[] = []
    const business: NeoLogScopeInfo[] = []
    const systemAndPlugin: NeoLogScopeInfo[] = []
    for (const s of mergedScopes) {
      if (s.category === 'overview' || s.id === 'all') overview.push(s)
      else if (s.category === 'business') business.push(s)
      else systemAndPlugin.push(s)
    }
    return [
      { key: 'overview', label: '总览', items: overview },
      { key: 'business', label: '业务板块', items: business },
      { key: 'system', label: '系统与插件', items: systemAndPlugin },
    ].filter(g => g.items.length > 0)
  }, [mergedScopes])

  const activeScopeMeta = useMemo(
    () => mergedScopes.find(s => s.id === scope) || STANDARD_LOG_SCOPES[0],
    [mergedScopes, scope],
  )
  const scopeLabelMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const s of STANDARD_LOG_SCOPES) map.set(s.id, s.name)
    for (const s of mergedScopes) map.set(s.id, s.name)
    return map
  }, [mergedScopes])
  const resolveScopeLabel = useCallback(
    (scopeId?: string) => {
      if (!scopeId) return '全局摘要'
      const found = scopeLabelMap.get(scopeId)
      if (found) return found
      if (scopeId.startsWith('plugin:')) return scopeId.slice('plugin:'.length) || '插件宿主'
      return scopeId
    },
    [scopeLabelMap],
  )
  const debugRemaining = formatDebugRemaining(activeScopeMeta.debug_ttl_until)

  const activeErrCount = scope === 'all' ? globalUnreadErrCount : (activeScopeMeta.error_count_1h || 0)
  const activeWarnCount = scope === 'all' ? globalUnreadWarnCount : (activeScopeMeta.warn_count_1h || 0)
  const hasActiveAlerts = activeErrCount > 0 || activeWarnCount > 0

  // 加载历史记录或特定 trace_id 链路树
  const historyQuery = useQuery({
    queryKey: ['logging', 'query', scope, traceIdFilter],
    queryFn: async () => {
      if (traceIdFilter.trim()) {
        const res = await api.get<{ items?: NeoLogRecord[]; data?: NeoLogRecord[] }>(
          `system/logging/trace/${encodeURIComponent(traceIdFilter.trim())}`,
        )
        return res.items || res.data || []
      }
      const res = await api.get<{ items?: NeoLogRecord[] }>('system/logging/query', {
        scope,
        limit: 300,
      })
      return res.items || []
    },
  })

  useEffect(() => {
    if (historyQuery.data) {
      const normalized = normalizeRecordsAsc(historyQuery.data)
      setRecords(normalized)
      const latest = normalized[normalized.length - 1]
      if (latest && lastEventIdRef.current === undefined) {
        lastEventIdRef.current = String(latest.seq)
      }
    }
  }, [historyQuery.data])

  // 实时日志流（监听 onClose 区分永久断连，重连时自动携带 lastEventId）
  useEffect(() => {
    if (!streaming || traceIdFilter.trim()) {
      setSseState('paused')
      return
    }
    let effectClosed = false
    setSseState('connecting')
    const handle = createFetchSSE('system/logging/stream', {
      params: { scope },
      lastEventId: lastEventIdRef.current,
      reconnect: true,
      onOpen: () => {
        if (!effectClosed) setSseState('live')
      },
      onEvent: evt => {
        if (evt.id !== undefined) {
          lastEventIdRef.current = evt.id
        }
        try {
          const parsed = JSON.parse(evt.data)
          const batch: NeoLogRecord[] = Array.isArray(parsed)
            ? parsed
            : Array.isArray(parsed.items)
              ? parsed.items
              : parsed && typeof parsed === 'object'
                ? [parsed]
                : []
          if (batch.length === 0) return
          const maxBatchSeq = batch.reduce((max, item) => Math.max(max, item.seq ?? -Infinity), -Infinity)
          if (Number.isFinite(maxBatchSeq) && evt.id === undefined) {
            lastEventIdRef.current = String(maxBatchSeq)
          }

          if (viewModeRef.current === 'stream' && isReadingHistoryRef.current) {
            setPendingBuffer(prev => mergeLogBatchAsc(prev, batch))
          } else {
            setRecords(prev => mergeLogBatchAsc(prev, batch))
          }
        } catch {
          // 忽略心跳事件
        }
      },
      onError: () => {
        if (!effectClosed) setSseState('error')
      },
      onClose: () => {
        if (!effectClosed) setSseState('disconnected')
      },
    })
    return () => {
      effectClosed = true
      const lastId = handle.getLastEventId()
      if (lastId) {
        const curNum = Number(lastEventIdRef.current)
        const nextNum = Number(lastId)
        if (!lastEventIdRef.current || (Number.isFinite(nextNum) && (!Number.isFinite(curNum) || nextNum > curNum))) {
          lastEventIdRef.current = lastId
        }
      }
      handle.close()
    }
  }, [scope, streaming, traceIdFilter, sseReconnectNonce])

  const handleLiveBadgeClick = () => {
    if (traceIdFilter.trim()) return
    // 断连或重连异常态：单次点击立即携带 lastEventId 重连
    if (sseState === 'disconnected' || sseState === 'error') {
      setStreaming(true)
      setSseReconnectNonce(n => n + 1)
      return
    }
    setStreaming(s => !s)
  }

  const flushPendingLogs = useCallback(() => {
    const queued = pendingBufferRef.current
    if (queued.length > 0) {
      setRecords(prev => mergeLogBatchAsc(prev, queued))
      setPendingBuffer([])
    }
    isReadingHistoryRef.current = false
  }, [])

  const scrollToLatestAndFlush = useCallback(() => {
    flushPendingLogs()
    const el = listParentRef.current
    if (!el) return
    if (reverseOrderRef.current) {
      el.scrollTop = 0
    } else {
      el.scrollTop = el.scrollHeight
    }
  }, [flushPendingLogs])

  const handleStreamScroll = useCallback(() => {
    const el = listParentRef.current
    if (!el) return
    const away = reverseOrderRef.current
      ? el.scrollTop > 40
      : el.scrollHeight - el.scrollTop - el.clientHeight > 40
    isReadingHistoryRef.current = away
    if (!away && pendingBufferRef.current.length > 0) {
      flushPendingLogs()
    }
  }, [flushPendingLogs])

  // 切回链路树或修改排序方向时，若暂存区有新日志则合并以免遗漏
  useEffect(() => {
    if (viewMode === 'trace' && pendingBufferRef.current.length > 0) {
      flushPendingLogs()
    }
  }, [viewMode, flushPendingLogs])

  const filteredRecords = useMemo(() => {
    const q = search.trim().toLowerCase()
    const tid = traceIdFilter.trim().toLowerCase()
    const list = records.filter(rec => {
      if (levelFilter !== 'ALL' && normalizeLevelKey(rec.level) !== levelFilter) return false
      if (tid && !(rec.trace_id || '').toLowerCase().includes(tid)) return false
      if (!q) return true
      const text = `${rec.msg || rec.message || ''} ${rec.scope} ${rec.source || ''} ${rec.trace_id || ''} ${JSON.stringify(sanitizeLogFields(rec.fields) || {})}`.toLowerCase()
      return text.includes(q)
    })
    return reverseOrder ? [...list].reverse() : list
  }, [records, levelFilter, search, traceIdFilter, reverseOrder])

  // 相邻同类/同错日志自动折叠
  const displayRows = useMemo(
    () => buildDisplayLogRows(filteredRecords, collapseRepeats),
    [filteredRecords, collapseRepeats],
  )

  // 按 trace_id 聚合
  const traceGroups = useMemo(() => {
    const map = new Map<
      string,
      {
        traceId: string
        items: NeoLogRecord[]
        scopes: string[]
        maxLevel: string
        totalSpanMs: number
        latestTs: number
      }
    >()
    const rank = (lvl: string) => {
      const k = normalizeLevelKey(lvl)
      return k === 'ERROR' ? 4 : k === 'WARN' ? 3 : k === 'INFO' ? 2 : 1
    }
    for (const rec of filteredRecords) {
      const key = rec.trace_id || `standalone-${rec.seq}`
      let group = map.get(key)
      if (!group) {
        group = {
          traceId: rec.trace_id || '无 trace_id',
          items: [],
          scopes: [],
          maxLevel: rec.level,
          totalSpanMs: 0,
          latestTs: rec.ts_ms || 0,
        }
        map.set(key, group)
      }
      group.items.push(rec)
      if (!group.scopes.includes(rec.scope)) group.scopes.push(rec.scope)
      if (rank(rec.level) > rank(group.maxLevel)) group.maxLevel = rec.level
      if (rec.span_ms) group.totalSpanMs += rec.span_ms
      if ((rec.ts_ms || 0) > group.latestTs) group.latestTs = rec.ts_ms || 0
    }
    return Array.from(map.values()).sort((a, b) => b.latestTs - a.latestTs)
  }, [filteredRecords])

  // 虚拟滚动（固定行高 34px，展开自适应）
  const rowVirtualizer = useVirtualizer({
    count: displayRows.length,
    getScrollElement: () => listParentRef.current,
    estimateSize: idx => {
      const row = displayRows[idx]
      if (!row || !expandedRows[row.key]) return 34
      return row.count > 1 ? 240 : 168
    },
    overscan: 18,
  })

  const toggleTempDebug = async () => {
    setDebugBusy(true)
    const isDebug = activeScopeMeta.level === 'DEBUG'
    try {
      const res = await api.put('system/logging/level', {
        scope,
        level: isDebug ? 'INFO' : 'DEBUG',
        ttl_minutes: isDebug ? 0 : 30,
      })
      assertApiSuccess(res, '调整日志级别失败，请稍后重试')
      toast.success(
        isDebug ? `已恢复 ${activeScopeMeta.name} 为 INFO` : `已开启 ${activeScopeMeta.name} 临时 DEBUG（30 分钟）`,
      )
      void queryClient.invalidateQueries({ queryKey: ['logging', 'scopes'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '调整日志级别失败，请稍后重试')
    } finally {
      setDebugBusy(false)
    }
  }

  const handleAckLogs = async (targetScope: string = scope) => {
    if (ackBusy) return
    setAckBusy(true)
    try {
      const res = await api.post<{ success?: boolean; message?: string }>('system/logging/ack', {
        scope: targetScope,
      })
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || '确认已读失败')
        return
      }
      toast.success(
        res?.message ||
          (targetScope === 'all'
            ? '已将全部异常标为已读（日志记录保留不变）'
            : `已消除「${resolveScopeLabel(targetScope)}」红点（日志记录保留不变）`),
      )
      await queryClient.invalidateQueries({ queryKey: ['logging', 'scopes'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '标为已读失败')
    } finally {
      setAckBusy(false)
    }
  }

  const handleClearLogs = async () => {
    if (clearBusy) return
    setClearBusy(true)
    try {
      const res = await api.post<{ success?: boolean; message?: string }>('system/logging/clear', { scope })
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || '清空日志失败')
        return
      }
      lastEventIdRef.current = undefined
      isReadingHistoryRef.current = false
      setPendingBuffer([])
      setRecords([])
      setExpandedRows({})
      setSelectedGroupSeqs({})
      setClearConfirmOpen(false)
      queryClient.setQueryData(['logging', 'query', scope, traceIdFilter], [])
      if (listParentRef.current) {
        listParentRef.current.scrollTop = 0
      }
      toast.success(
        res?.message || (scope === 'all' ? '已清空全部日志' : `已清空 ${activeScopeMeta.name} 日志`),
      )
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['logging', 'scopes'] }),
        queryClient.invalidateQueries({ queryKey: ['logging', 'query'] }),
      ])
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '清空日志失败')
    } finally {
      setClearBusy(false)
    }
  }

  const handleDownload = async (mode: 'log' | 'bundle') => {
    setExportBusy(true)
    try {
      const target = mode === 'bundle' ? 'diagnostic-bundle.zip' : `${scope}.log`
      const endpoint = `system/logging/download/${encodeURIComponent(target)}${mode === 'log' ? '?format=log' : ''}`
      const res = await apiRequest<Response>(endpoint, {
        method: 'GET',
        rawResponse: true,
      })
      const blob = await res.blob()
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = mode === 'bundle' ? `mp-neo-diagnostic-${Date.now()}.zip` : `${scope}-${Date.now()}.log`
      a.click()
      URL.revokeObjectURL(url)
      toast.success(mode === 'bundle' ? '已导出诊断包' : `已下载 ${scope}.log`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '导出失败')
    } finally {
      setExportBusy(false)
    }
  }

  const handleCopyLogRecord = (rec: NeoLogRecord) => {
    const text = buildCopyableLogText(rec, resolveScopeLabel(rec.scope))
    void copyTextToClipboard(text).then(ok => {
      if (ok) {
        toast.success('已复制日志内容')
      } else {
        toast.error('复制日志失败，请手动复制')
      }
    })
  }

  const quotaBytes = Math.max(1, totalQuotaMb) * 1024 * 1024
  const quotaPct = Math.min(100, Math.round((totalSize / quotaBytes) * 100))
  const quotaBarColor =
    quotaPct >= 95
      ? 'bg-[var(--status-err)]'
      : quotaPct >= 80
        ? 'bg-[var(--status-warn)]'
        : 'bg-[var(--accent-primary)]'

  const liveBadgeMeta = {
    live: {
      label: '实时',
      dot: 'bg-[var(--status-ok)] mp-dot-pulse',
      box: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
      actionHint: '点击暂停实时推送',
    },
    paused: {
      label: '暂停',
      dot: 'bg-[var(--fg-muted)]',
      box: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
      actionHint: '点击恢复实时推送',
    },
    connecting: {
      label: '同步',
      dot: 'bg-[var(--status-warn)] mp-dot-pulse',
      box: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
      actionHint: '点击暂停实时推送',
    },
    error: {
      label: '重连中',
      dot: 'bg-[var(--status-err)] mp-dot-pulse',
      box: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
      actionHint: '点击立即重新连接',
    },
    disconnected: {
      label: '已断开 · 点击重连',
      dot: 'bg-[var(--status-err)]',
      box: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
      actionHint: '日志流已断开，点击立即重连',
    },
  }[sseState]

  const viewOptionsActive = showFieldPills || !collapseRepeats || !reverseOrder

  return (
    <div
      className={cn(
        'overflow-hidden overflow-x-clip grid grid-cols-1 gap-0 w-full min-w-0 [contain:layout]',
        embedded ? 'h-full min-h-0' : 'mp-card',
        !hideSidebar
          ? 'grid-rows-[auto_minmax(0,1fr)] lg:grid-rows-1 lg:grid-cols-[220px_1fr]'
          : 'grid-rows-1',
        !embedded &&
          (compact
            ? 'h-full min-h-[420px]'
            : 'h-[calc(100dvh-176px-var(--safe-top)-var(--safe-bottom))] min-h-[380px] lg:h-[calc(100dvh-116px-var(--safe-top)-var(--safe-bottom))] lg:min-h-[540px]'),
      )}
    >
      {/* ==================== 左侧 220px 板块侧栏（含 1h 错误徽标与底部磁盘配额条） ==================== */}
      {!hideSidebar && (
        <aside className="min-w-0 w-full bg-[var(--surface-recessed)] border-b lg:border-b-0 lg:border-r border-[var(--mp-hairline)] flex flex-col overflow-hidden overflow-x-clip">
          <div className="px-3.5 h-12 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2 shrink-0">
            <span className="text-xs font-semibold text-[var(--fg-primary)]">日志板块</span>
            <div className="flex items-center gap-1">
              {(globalUnreadErrCount > 0 || globalUnreadWarnCount > 0) && (
                <button
                  type="button"
                  disabled={ackBusy}
                  onClick={() => void handleAckLogs('all')}
                  title="全部标为已读（消除全部红点，日志全文仍保留）"
                  aria-label="全部标为已读"
                  className="mp-touch-target h-6 px-1.5 rounded-md inline-flex items-center gap-1 text-[11px] font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors disabled:opacity-50"
                >
                  <CheckCheck className="h-3 w-3 text-[var(--accent-text)]" />
                  <span>全已读</span>
                </button>
              )}
              <button
                type="button"
                onClick={() => void scopesQuery.refetch()}
                title="刷新板块统计"
                aria-label="刷新板块统计"
                className="mp-touch-target h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
              >
                <RefreshCw className={cn('h-3 w-3', scopesQuery.isFetching && 'animate-spin')} />
              </button>
            </div>
          </div>

          {/* 桌面端分组列表 / 移动端横向可滑药丸条 */}
          <div className="flex lg:flex-col overflow-x-auto lg:overflow-y-auto p-2 gap-1 lg:gap-3 lg:flex-1 min-w-0 w-full mp-no-scrollbar [contain:layout]">
            {groupedScopes.map(group => (
              <div key={group.key} className="flex lg:flex-col gap-0.5 shrink-0">
                <div className="hidden lg:block px-2 pb-1 text-[11px] font-medium tracking-wider text-[var(--fg-muted)]">
                  {group.label}
                </div>
                {group.items.map(item => {
                  const active = item.id === scope
                  const errCount = item.error_count_1h || 0
                  const warnCount = item.warn_count_1h || 0
                  return (
                    <button
                      key={item.id}
                      type="button"
                      onClick={() => {
                        setScope(item.id)
                        setTraceIdFilter('')
                      }}
                      title={item.description || item.name}
                      className={cn(
                        'mp-touch-target mp-tile rounded-[7px] px-2.5 py-1.5 flex items-center justify-between gap-2 text-left text-xs shrink-0 cursor-pointer transition-colors',
                        active
                          ? 'is-selected text-[var(--fg-primary)] font-medium'
                          : 'bg-transparent text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)]/60',
                      )}
                    >
                      <div className="flex items-center gap-1.5 min-w-0">
                        <span className={cn('shrink-0', active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)]')}>
                          {scopeIcon(item.id)}
                        </span>
                        <span className="truncate">{item.name}</span>
                      </div>

                      <div className="flex items-center gap-1.5 shrink-0 tabular-nums">
                        {item.level === 'DEBUG' && (
                          <span className="rounded bg-[var(--accent-soft)] px-1 text-[11px] font-mono text-[var(--accent-text)]">
                            DBG
                          </span>
                        )}
                        {errCount > 0 ? (
                          <span
                            title={`未读错误：${errCount}`}
                            className="inline-flex items-center gap-1 text-[11px] font-semibold text-[var(--status-err)]"
                          >
                            <span className="h-1.5 w-1.5 rounded-full bg-[var(--status-err)]" />
                            <span className="sr-only">错误 </span>
                            {errCount}
                          </span>
                        ) : warnCount > 0 ? (
                          <span
                            title={`近期警告：${warnCount}`}
                            className="inline-flex items-center gap-1 text-[11px] font-medium text-[var(--status-warn)]"
                          >
                            <span className="h-1.5 w-1.5 rounded-full bg-[var(--status-warn)]" />
                            <span className="sr-only">警告 </span>
                            {warnCount}
                          </span>
                        ) : (
                          item.file_size > 0 && (
                            <span className="hidden lg:inline text-[11px] text-[var(--fg-muted)]">
                              {formatBytes(item.file_size, 0)}
                            </span>
                          )
                        )}
                      </div>
                    </button>
                  )
                })}
              </div>
            ))}
          </div>

          {/* 底部固定磁盘配额区 */}
          <div className="hidden lg:block px-3.5 py-2.5 border-t border-[var(--mp-hairline)] space-y-1.5 shrink-0">
            <div className="flex items-center justify-between text-xs tabular-nums">
              <span className="text-[var(--fg-muted)]">日志配额</span>
              <span className="text-[var(--fg-secondary)]">
                {formatBytes(totalSize, 1)} / {totalQuotaMb} MB
              </span>
            </div>
            <div className="h-1 w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
              <div
                className={cn('h-full rounded-full transition-all', quotaBarColor)}
                style={{ width: `${Math.max(totalSize > 0 ? 3 : 0, quotaPct)}%` }}
              />
            </div>
          </div>
        </aside>
      )}

      {/* ==================== 右侧主日志区 ==================== */}
      <div className="flex flex-col min-w-0 w-full overflow-hidden bg-[var(--bg-surface)]">
        {/* 顶部 48px 紧凑单行工具栏（≤7 组，保证搜索框充裕宽度） */}
        <div className="px-3 min-h-[48px] py-1.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center gap-1.5 shrink-0">
          {/* 1. LIVE 状态灯胶囊（暂停 / 恢复 / 断连一键重连） */}
          <button
            type="button"
            onClick={handleLiveBadgeClick}
            aria-pressed={streaming && sseState !== 'disconnected'}
            aria-label={`${liveBadgeMeta.label}，${liveBadgeMeta.actionHint}`}
            title={liveBadgeMeta.actionHint}
            data-testid="log-sse-status-btn"
            className={cn(
              'mp-touch-target h-7 px-2 rounded-md inline-flex items-center gap-1.5 text-[11px] font-semibold cursor-pointer shrink-0 transition-opacity hover:opacity-90',
              liveBadgeMeta.box,
            )}
          >
            <span className={cn('h-[7px] w-[7px] rounded-full shrink-0', liveBadgeMeta.dot)} />
            {liveBadgeMeta.label}
          </button>

          {/* 2. 桌面端分段级别按钮 / 移动端级别下拉 */}
          <div
            role="group"
            aria-label="筛选日志级别"
            className="hidden md:inline-flex mp-tab-groove items-center gap-0.5 shrink-0"
          >
            {LEVEL_SEGMENTS.map(lvl => {
              const active = levelFilter === lvl
              const colorClass =
                lvl === 'ERROR'
                  ? 'text-[var(--status-err)]'
                  : lvl === 'WARN'
                    ? 'text-[var(--status-warn)]'
                    : lvl === 'DEBUG'
                      ? 'text-[var(--accent-text)]'
                      : lvl === 'INFO'
                        ? 'text-[var(--status-info)]'
                        : 'text-[var(--fg-secondary)]'
              return (
                <button
                  key={lvl}
                  type="button"
                  aria-pressed={active}
                  title={lvl === 'ALL' ? '筛选级别：显示全部日志' : `筛选级别：仅显示 ${lvl} 日志`}
                  onClick={() => setLevelFilter(lvl)}
                  className={cn(
                    'mp-touch-target h-[26px] px-2 rounded-[5px] text-[11px] font-semibold cursor-pointer transition-all border',
                    active
                      ? 'bg-[var(--mp-tab-active-bg)] border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                      : 'border-transparent opacity-75 hover:opacity-100',
                    colorClass,
                  )}
                >
                  {lvl}
                </button>
              )
            })}
          </div>

          <div className="md:hidden w-[82px] shrink-0">
            <Select
              value={levelFilter}
              onValueChange={setLevelFilter}
              options={LEVEL_SEGMENTS.map(l => ({ value: l, label: l === 'ALL' ? '全部' : l }))}
              aria-label="筛选日志级别"
              className="h-7 text-xs"
            />
          </div>

          {/* 3. 设计系统 SearchInput 搜索框 */}
          <SearchInput
            size="sm"
            value={search}
            onValueChange={setSearch}
            aria-label="搜索日志"
            placeholder="搜索日志内容、字段..."
            className="flex-1 min-w-[140px]"
          />

          {/* 4. 桌面端视图切换（日志流 / 链路） */}
          <div className="hidden md:inline-flex mp-tab-groove items-center gap-0.5 shrink-0">
            <button
              type="button"
              onClick={() => setViewMode('stream')}
              className={cn(
                'mp-touch-target h-[26px] px-2 rounded-[5px] text-[11px] cursor-pointer border whitespace-nowrap',
                viewMode === 'stream'
                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-medium border-[var(--mp-tab-active-border)]'
                  : 'border-transparent text-[var(--fg-muted)]',
              )}
            >
              日志流
            </button>
            <button
              type="button"
              onClick={() => setViewMode('trace')}
              className={cn(
                'mp-touch-target h-[26px] px-2 rounded-[5px] text-[11px] inline-flex items-center gap-1 cursor-pointer border whitespace-nowrap',
                viewMode === 'trace'
                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-medium border-[var(--mp-tab-active-border)]'
                  : 'border-transparent text-[var(--fg-muted)]',
              )}
            >
              <GitBranch className="h-3 w-3" />
              链路
            </button>
          </div>

          {/* 5/6/7. 视图选项 Popover（字段/折叠/排序统一收拢）+ 桌面调试采集 + 更多操作 */}
          <div className="flex items-center gap-1 shrink-0">
            <Popover>
              <PopoverTrigger asChild>
                <Button
                  size="xs"
                  variant={
                    viewOptionsActive ||
                    activeScopeMeta.level === 'DEBUG' ||
                    viewMode === 'trace'
                      ? 'tonal'
                      : 'secondary'
                  }
                  className="mp-touch-target"
                  aria-label="视图选项"
                  title="视图选项：行内字段、折叠重复与排序"
                >
                  <SlidersHorizontal className="h-3 w-3" />
                  <span>视图</span>
                </Button>
              </PopoverTrigger>
              <PopoverContent align="end" className="w-60 p-3 space-y-2.5">
                {/* 移动端展示模式切换 */}
                <div className="md:hidden space-y-1.5 pb-2 border-b border-[var(--mp-hairline)]">
                  <div className="text-[11px] font-medium text-[var(--fg-muted)]">展示模式</div>
                  <div className="mp-tab-groove grid grid-cols-2 gap-0.5">
                    <button
                      type="button"
                      onClick={() => setViewMode('stream')}
                      className={cn(
                        'mp-touch-target h-7 rounded-[5px] text-xs cursor-pointer border',
                        viewMode === 'stream'
                          ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-medium border-[var(--mp-tab-active-border)]'
                          : 'border-transparent text-[var(--fg-muted)]',
                      )}
                    >
                      日志流
                    </button>
                    <button
                      type="button"
                      onClick={() => setViewMode('trace')}
                      className={cn(
                        'mp-touch-target h-7 rounded-[5px] text-xs inline-flex items-center justify-center gap-1 cursor-pointer border',
                        viewMode === 'trace'
                          ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-medium border-[var(--mp-tab-active-border)]'
                          : 'border-transparent text-[var(--fg-muted)]',
                      )}
                    >
                      <GitBranch className="h-3 w-3" />
                      链路
                    </button>
                  </div>
                </div>

                <div className="space-y-1.5">
                  <div className="text-[11px] font-medium text-[var(--fg-muted)]">阅读与排序</div>
                  <div className="grid grid-cols-2 gap-1.5">
                    <Button
                      size="xs"
                      variant={showFieldPills ? 'tonal' : 'secondary'}
                      className="mp-touch-target"
                      aria-pressed={showFieldPills}
                      onClick={() => setShowFieldPills(v => !v)}
                    >
                      <Tags className="h-3 w-3" />
                      行内字段
                    </Button>
                    <Button
                      size="xs"
                      variant={collapseRepeats ? 'tonal' : 'secondary'}
                      className="mp-touch-target"
                      aria-pressed={collapseRepeats}
                      onClick={() => setCollapseRepeats(v => !v)}
                    >
                      <Layers className="h-3 w-3" />
                      折叠重复
                    </Button>
                  </div>
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target w-full justify-between"
                    title={reverseOrder ? '当前最新在前，点击切正序' : '当前最早在前，点击切倒序'}
                    onClick={() => setReverseOrder(r => !r)}
                  >
                    <span className="inline-flex items-center gap-1.5">
                      <ArrowDownUp className="h-3 w-3" />
                      时间排序
                    </span>
                    <span className="text-[11px] text-[var(--fg-muted)]">
                      {reverseOrder ? '最新在前' : '最早在前'}
                    </span>
                  </Button>
                </div>

                {/* 移动端服务端采集深度开关 */}
                <div className="md:hidden space-y-1.5 pt-2 border-t border-[var(--mp-hairline)]">
                  <div className="text-[11px] font-medium text-[var(--fg-muted)]">服务端采集深度</div>
                  <Button
                    size="xs"
                    variant={activeScopeMeta.level === 'DEBUG' ? 'primary' : 'secondary'}
                    className="mp-touch-target w-full justify-between"
                    aria-pressed={activeScopeMeta.level === 'DEBUG'}
                    loading={debugBusy}
                    onClick={() => void toggleTempDebug()}
                  >
                    <span className="inline-flex items-center gap-1.5">
                      <Bug className="h-3 w-3" />
                      调试采集（30分钟）
                    </span>
                    <span className="text-[11px] tabular-nums">
                      {activeScopeMeta.level === 'DEBUG' ? debugRemaining || '已开启' : '关闭'}
                    </span>
                  </Button>
                </div>
              </PopoverContent>
            </Popover>

            <Button
              size="xs"
              variant={activeScopeMeta.level === 'DEBUG' ? 'primary' : 'secondary'}
              className="hidden md:inline-flex mp-touch-target"
              aria-pressed={activeScopeMeta.level === 'DEBUG'}
              loading={debugBusy}
              onClick={() => void toggleTempDebug()}
              title="开启/关闭当前板块 30 分钟后端 DEBUG 调试日志采集（仅控制服务端记录深度，不影响左侧级别筛选）"
            >
              <Bug className="h-3 w-3" />
              <span className="tabular-nums">
                {activeScopeMeta.level === 'DEBUG'
                  ? `调试采集${debugRemaining ? ` ${debugRemaining}` : ''}`
                  : '调试采集'}
              </span>
            </Button>

            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  size="icon-sm"
                  variant="ghost"
                  loading={clearBusy || exportBusy}
                  aria-label="更多日志操作"
                  title="更多：下载 / 导出 / 清空"
                >
                  <MoreHorizontal className="h-3.5 w-3.5" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-52">
                <DropdownMenuItem disabled={exportBusy} onSelect={() => void handleDownload('log')}>
                  <Download />
                  下载当前板块日志 (.log)
                </DropdownMenuItem>
                <DropdownMenuItem disabled={exportBusy} onSelect={() => void handleDownload('bundle')}>
                  <FileArchive />
                  导出完整诊断包 (.zip)
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem disabled={ackBusy} onSelect={() => void handleAckLogs(scope)}>
                  <CheckCheck />
                  {scope === 'all' ? '将全部异常标为已读（保留日志）' : `将「${activeScopeMeta.name}」标为已读`}
                </DropdownMenuItem>
                <DropdownMenuItem danger disabled={clearBusy} onSelect={() => setClearConfirmOpen(true)}>
                  <Trash2 />
                  {scope === 'all' ? '清空全部板块日志…' : `清空「${activeScopeMeta.name}」日志…`}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        {/* 板块统计拉取失败轻量提示条 */}
        {scopesQuery.isError && (
          <div className="px-3 py-1.5 border-b border-[var(--mp-hairline)] shrink-0">
            <InlineNote tone="warn" data-testid="log-scopes-error" className="py-1.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>板块统计同步失败，当前展示本地默认板块列表。</span>
                <Button
                  size="xs"
                  variant="secondary"
                  className="mp-touch-target shrink-0"
                  loading={scopesQuery.isFetching}
                  onClick={() => void scopesQuery.refetch()}
                >
                  重试
                </Button>
              </div>
            </InlineNote>
          </div>
        )}

        {/* 历史查询失败但已有实时/缓存日志时的顶部降级提示条 */}
        {historyQuery.isError && records.length > 0 && (
          <div className="px-3 py-1.5 border-b border-[var(--mp-hairline)] shrink-0">
            <InlineNote tone="warn" data-testid="log-history-error" className="py-1.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span>
                  历史日志刷新失败：
                  {historyQuery.error instanceof Error && historyQuery.error.message
                    ? historyQuery.error.message
                    : '请检查服务连接'}
                </span>
                <Button
                  size="xs"
                  variant="secondary"
                  className="mp-touch-target shrink-0"
                  loading={historyQuery.isFetching}
                  onClick={() => void historyQuery.refetch()}
                >
                  重试
                </Button>
              </div>
            </InlineNote>
          </div>
        )}

        {/* 待关注异常协同条：可一键过滤仅看报错，或标为已读消除红点而不删除排查日志 */}
        {hasActiveAlerts && !traceIdFilter.trim() && (
          <div
            data-testid="log-alert-banner"
            className="px-3.5 py-2 bg-[var(--surface-recessed)] border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2.5 text-xs shrink-0"
          >
            <div className="flex items-center gap-2 min-w-0">
              <AlertCircle
                className={cn(
                  'h-3.5 w-3.5 shrink-0',
                  activeErrCount > 0 ? 'text-[var(--status-err)]' : 'text-[var(--status-warn)]',
                )}
              />
              <span className="text-[var(--fg-primary)] truncate">
                {scope === 'all' ? '全站近期未处理' : `「${activeScopeMeta.name}」近期未处理`}：
                {activeErrCount > 0 && (
                  <strong className="ml-1 font-semibold tabular-nums text-[var(--status-err)]">
                    {activeErrCount} 条错误
                  </strong>
                )}
                {activeErrCount > 0 && activeWarnCount > 0 && <span className="mx-1 text-[var(--fg-muted)]">·</span>}
                {activeWarnCount > 0 && (
                  <strong className="font-medium tabular-nums text-[var(--status-warn)]">
                    {activeWarnCount} 条警告
                  </strong>
                )}
              </span>
              <span className="hidden xl:inline text-[11px] text-[var(--fg-muted)]">
                点开单条报错可直达排查入口，或直接标为已读消除角标
              </span>
            </div>

            <div className="flex items-center gap-1.5 shrink-0">
              {activeErrCount > 0 && (
                <Button
                  size="xs"
                  variant={levelFilter === 'ERROR' ? 'tonal' : 'ghost'}
                  className="mp-touch-target"
                  onClick={() => setLevelFilter(prev => (prev === 'ERROR' ? 'ALL' : 'ERROR'))}
                >
                  <Filter className="h-3 w-3" />
                  {levelFilter === 'ERROR' ? '显示全部级别' : '仅看报错'}
                </Button>
              )}
              <Button
                size="xs"
                variant="secondary"
                className="mp-touch-target"
                data-testid="log-ack-btn"
                loading={ackBusy}
                onClick={() => void handleAckLogs(scope)}
                title="消除未读异常红点（完整保留历史日志供后续追溯）"
              >
                <CheckCheck className="h-3 w-3 text-[var(--accent-text)]" />
                标为已读
              </Button>
            </div>
          </div>
        )}

        {/* 链路关联筛选横条（仅激活 trace_id 时显示） */}
        {traceIdFilter.trim() && (
          <div className="px-3.5 py-1.5 bg-[var(--accent-soft)] border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2 text-xs shrink-0">
            <div className="flex items-center gap-2 min-w-0">
              <span className="inline-flex items-center gap-1 rounded-md bg-[var(--bg-surface)] px-2 py-0.5 font-mono text-[11px] text-[var(--accent-text)]">
                链路：{traceIdFilter.trim()}
                <button
                  type="button"
                  onClick={() => setTraceIdFilter('')}
                  aria-label="移除链路筛选"
                  className="mp-touch-target ml-0.5 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </span>
              {scope !== 'all' && (
                <button
                  type="button"
                  onClick={() => setScope('all')}
                  className="mp-touch-target text-[11px] text-[var(--accent-text)] hover:underline cursor-pointer"
                >
                  切到全部板块查看完整链路
                </button>
              )}
            </div>
            <button
              type="button"
              onClick={() => setTraceIdFilter('')}
              className="mp-touch-target text-[11px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer"
            >
              清除筛选
            </button>
          </div>
        )}

        {/* 日志内容主体（.mp-well 视口） */}
        <div className="relative flex-1 min-h-0 flex flex-col bg-[var(--bg-canvas)] overflow-hidden">
          {/* 滚动阅读历史时暂停顶移的新日志提醒浮条 */}
          {pendingBuffer.length > 0 && viewMode === 'stream' && (
            <div className="absolute top-2.5 left-1/2 -translate-x-1/2 z-20 pointer-events-auto">
              <Button
                size="xs"
                variant="primary"
                data-testid="log-pending-banner"
                onClick={scrollToLatestAndFlush}
                className="mp-touch-target rounded-full px-3 shadow-md tabular-nums"
              >
                <ArrowUp className={cn('h-3 w-3', !reverseOrder && 'rotate-180')} />
                有 {pendingBuffer.length} 条新日志 · 点击回到最新
              </Button>
            </div>
          )}

          {historyQuery.isLoading && records.length === 0 ? (
            <div data-testid="log-loading-skeleton" className="flex-1 p-3 space-y-2 bg-[var(--bg-surface)] overflow-hidden">
              {Array.from({ length: 10 }).map((_, idx) => (
                <div key={idx} className="flex items-center gap-2.5 h-7">
                  <Skeleton className="h-3.5 w-24 shrink-0" />
                  <Skeleton className="h-3.5 w-12 shrink-0" />
                  <Skeleton className="h-3.5 flex-1" />
                  <Skeleton className="h-4 w-16 shrink-0 hidden sm:block" />
                </div>
              ))}
            </div>
          ) : historyQuery.isError && records.length === 0 ? (
            <div className="flex-1 flex items-center justify-center bg-[var(--bg-surface)]">
              <QueryErrorState
                framed={false}
                title="加载日志记录失败"
                error={historyQuery.error}
                onRetry={() => void historyQuery.refetch()}
                retrying={historyQuery.isFetching}
              />
            </div>
          ) : filteredRecords.length === 0 ? (
            <div className="flex-1 flex items-center justify-center">
              <EmptyState title="暂无匹配日志记录" description={activeScopeMeta.description} />
            </div>
          ) : viewMode === 'trace' ? (
            <div className="flex-1 overflow-y-auto p-3 space-y-2">
              {traceGroups.map(group => {
                const isOpen = expandedTraces[group.traceId] ?? Boolean(traceIdFilter)
                return (
                  <div key={group.traceId} className="mp-well overflow-hidden">
                    <button
                      type="button"
                      aria-expanded={isOpen}
                      onClick={() => setExpandedTraces(prev => ({ ...prev, [group.traceId]: !isOpen }))}
                      className="w-full px-3.5 py-2 flex items-center justify-between gap-2 hover:bg-[var(--tile-hover-bg)]/55 text-left cursor-pointer transition-colors"
                    >
                      <div className="flex items-center gap-2 min-w-0">
                        {isOpen ? (
                          <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                        ) : (
                          <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                        )}
                        <Badge tone={levelBadgeTone(group.maxLevel)}>{normalizeLevelKey(group.maxLevel)}</Badge>
                        <span className="font-mono text-xs text-[var(--fg-primary)] truncate">{group.traceId}</span>
                        <div className="hidden sm:flex items-center gap-1">
                          {group.scopes.map(sc => (
                            <span
                              key={sc}
                              title={sc}
                              className="rounded px-1.5 py-0.5 text-[11px] font-sans bg-[var(--tile-bg)] text-[var(--fg-secondary)]"
                            >
                              {resolveScopeLabel(sc)}
                            </span>
                          ))}
                        </div>
                      </div>
                      <div className="flex items-center gap-3 shrink-0 text-[11px] tabular-nums text-[var(--fg-muted)]">
                        <span>{group.items.length} 条</span>
                        {group.totalSpanMs > 0 && <span>{formatTimeMs(group.totalSpanMs)}</span>}
                      </div>
                    </button>
                    {isOpen && (
                      <div className="border-t border-[var(--mp-hairline)] divide-y divide-[var(--mp-hairline)]">
                        {group.items.map(rec => {
                          const ts = formatCompactLogTs(rec)
                          const msgText = rec.msg || rec.message || ''
                          const tracePills = extractHighValueFieldPills(rec.fields, msgText, 4)
                          return (
                            <div key={rec.seq} className="px-3.5 py-2 text-xs font-mono space-y-1.5">
                              <div className="flex items-start gap-2 flex-wrap">
                                <span className="text-[var(--fg-muted)] tabular-nums shrink-0" title={ts.full}>
                                  {ts.short}
                                </span>
                                <span className={cn('w-12 font-semibold shrink-0', levelTextColor(rec.level))}>
                                  {normalizeLevelKey(rec.level)}
                                </span>
                                <button
                                  type="button"
                                  onClick={() => setScope(rec.scope)}
                                  title={`切换到 ${resolveScopeLabel(rec.scope)} 板块`}
                                  className="mp-touch-target px-1.5 rounded bg-[var(--tile-bg)] text-[11px] font-sans text-[var(--fg-secondary)] hover:text-[var(--accent-text)] shrink-0 cursor-pointer"
                                >
                                  {resolveScopeLabel(rec.scope)}
                                </button>
                                <span className="text-[var(--fg-primary)] break-all flex-1 min-w-[160px] mp-privacy">
                                  {msgText}
                                </span>
                                {showFieldPills && tracePills.length > 0 && (
                                  <div className="flex items-center gap-1 flex-wrap shrink-0">
                                    {tracePills.map(pill => (
                                      <span
                                        key={pill.key}
                                        title={safeTitle(`${pill.key}=${pill.fullValue}`)}
                                        className={cn(
                                          'px-1.5 h-[19px] rounded border inline-flex items-center gap-0.5 text-[11px] font-mono tabular-nums max-w-[180px] truncate mp-privacy',
                                          fieldPillToneClass(pill.tone),
                                        )}
                                      >
                                        <span className="opacity-65">{pill.label}:</span>
                                        <span className="truncate">{pill.value}</span>
                                      </span>
                                    ))}
                                  </div>
                                )}
                                {rec.span_ms !== undefined && rec.span_ms !== null && rec.span_ms > 0 && (
                                  <span className="text-[var(--fg-muted)] tabular-nums shrink-0">
                                    {formatTimeMs(rec.span_ms)}
                                  </span>
                                )}
                              </div>
                              {rec.fields && Object.keys(rec.fields).length > 0 && (
                                <CodeBlock className="py-1.5 px-2.5 text-[11px] mp-privacy-block">
                                  {formatSanitizedFieldsJson(rec.fields)}
                                </CodeBlock>
                              )}
                            </div>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )
              })}
            </div>
          ) : (
            <div
              ref={listParentRef}
              onScroll={handleStreamScroll}
              data-testid="log-stream-viewport"
              className="flex-1 overflow-y-auto font-mono text-xs bg-[var(--bg-surface)]"
            >
              <div style={{ height: `${rowVirtualizer.getTotalSize()}px`, width: '100%', position: 'relative' }}>
                {rowVirtualizer.getVirtualItems().map(vRow => {
                  const row = displayRows[vRow.index]
                  if (!row) return null
                  const rec = row.primary
                  const isExpanded = Boolean(expandedRows[row.key])
                  const lvlKey = normalizeLevelKey(rec.level)
                  const ts = formatCompactLogTs(rec)
                  const msgText = rec.msg || rec.message || ''
                  const fieldPills = showFieldPills
                    ? extractHighValueFieldPills(rec.fields, msgText, compact ? 3 : 4)
                    : []

                  // 展开态支持切换查看同组内任意一条历史记录（默认展示最新一条）
                  const selectedSeq = selectedGroupSeqs[row.key]
                  const activeRec =
                    (selectedSeq !== undefined ? row.items.find(item => item.seq === selectedSeq) : undefined) || rec
                  const activeTs = formatCompactLogTs(activeRec)
                  const orderedGroupItems =
                    row.count > 1 ? [...row.items].sort((a, b) => compareLogRecAsc(b, a)) : row.items

                  // 克制整行微染 + 等级微圆点对齐（无硬竖条）
                  const rowToneClass =
                    lvlKey === 'ERROR'
                      ? 'bg-[color-mix(in_srgb,var(--status-err)_3.5%,transparent)] hover:bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]'
                      : isExpanded
                        ? 'bg-[var(--tile-bg)]/45'
                        : 'bg-[var(--bg-surface)] hover:bg-[var(--tile-bg)]/55'

                  const actionHint =
                    isExpanded && (lvlKey === 'ERROR' || lvlKey === 'WARN')
                      ? resolveLogTroubleshootingHint(activeRec)
                      : null

                  return (
                    <div
                      key={row.key}
                      data-index={vRow.index}
                      ref={rowVirtualizer.measureElement}
                      style={{
                        position: 'absolute',
                        top: 0,
                        left: 0,
                        width: '100%',
                        transform: `translateY(${vRow.start}px)`,
                      }}
                      className={cn('group border-b border-[var(--mp-hairline)] transition-colors', rowToneClass)}
                    >
                      {/* 扁平兄弟节点布局：独立主干 <button aria-expanded> 与板块/trace 同级并排，杜绝嵌套交互 */}
                      <div className="min-h-[34px] px-3 py-1 flex flex-wrap sm:flex-nowrap items-center gap-x-2 gap-y-1">
                        <button
                          type="button"
                          aria-expanded={isExpanded}
                          onClick={() => setExpandedRows(prev => ({ ...prev, [row.key]: !isExpanded }))}
                          className="flex-1 min-w-0 py-0.5 flex flex-wrap sm:flex-nowrap items-center gap-x-2.5 gap-y-1 text-left cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--accent-primary)]/45 rounded"
                        >
                          <span
                            title={ts.full}
                            className="w-auto sm:w-[108px] text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0"
                          >
                            {ts.short}
                          </span>

                          <span
                            className={cn(
                              'w-auto sm:w-[58px] text-[11px] font-bold inline-flex items-center gap-1.5 shrink-0',
                              levelTextColor(rec.level),
                            )}
                          >
                            <span className={cn('h-1.5 w-1.5 rounded-full shrink-0', levelDotColor(rec.level))} />
                            {lvlKey}
                          </span>

                          <span
                            className="order-last sm:order-none basis-full sm:basis-auto text-[var(--fg-primary)] break-words sm:truncate flex-1 min-w-0 leading-snug mp-privacy"
                            title={safeTitle(msgText)}
                          >
                            {msgText}
                          </span>

                          {showFieldPills && fieldPills.length > 0 && (
                            <div
                              data-testid="log-field-pills"
                              className="hidden md:flex items-center gap-1 shrink-0 max-w-[38%] overflow-hidden"
                            >
                              {fieldPills.map(pill => (
                                <span
                                  key={pill.key}
                                  title={safeTitle(`${pill.key}=${pill.fullValue}`)}
                                  className={cn(
                                    'px-1.5 h-[19px] rounded border inline-flex items-center gap-0.5 text-[11px] font-mono tabular-nums max-w-[160px] truncate shrink-0 mp-privacy',
                                    fieldPillToneClass(pill.tone),
                                  )}
                                >
                                  <span className="opacity-65 shrink-0">{pill.label}:</span>
                                  <span className="truncate">{pill.value}</span>
                                </span>
                              ))}
                            </div>
                          )}

                          {row.count > 1 && (
                            <span
                              data-testid="log-repeat-badge"
                              title={`已自动折叠 ${row.count} 条相邻同类日志，点击展开查看详情与历史时间`}
                              className="px-1.5 h-[19px] rounded-full bg-[var(--tile-bg)] border border-[var(--mp-hairline)] text-[11px] font-mono font-medium text-[var(--fg-secondary)] tabular-nums inline-flex items-center shrink-0"
                            >
                              ×{row.count}
                            </span>
                          )}

                          {rec.suppressed_count && rec.suppressed_count > 0 ? (
                            <span
                              title={`后端抑制 ${rec.suppressed_count} 条高频日志`}
                              className="px-1.5 h-[19px] rounded bg-[var(--tile-bg)] text-[11px] font-mono text-[var(--fg-muted)] tabular-nums inline-flex items-center shrink-0"
                            >
                              +{rec.suppressed_count}
                            </span>
                          ) : null}

                          {rec.span_ms !== undefined && rec.span_ms !== null && rec.span_ms > 0 && (
                            <span className="text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">
                              {formatTimeMs(rec.span_ms)}
                            </span>
                          )}
                        </button>

                        <button
                          type="button"
                          onClick={() => setScope(rec.scope)}
                          title={`切换到 ${resolveScopeLabel(rec.scope)} 板块`}
                          className="mp-touch-target max-w-[96px] sm:w-[76px] truncate text-center px-1.5 h-[20px] rounded bg-[var(--tile-bg)]/75 hover:bg-[var(--tile-hover-bg)] text-[11px] font-sans text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] shrink-0 cursor-pointer transition-colors"
                        >
                          {resolveScopeLabel(rec.scope)}
                        </button>

                        {rec.trace_id && (
                          <button
                            type="button"
                            onClick={() => setTraceIdFilter(rec.trace_id || '')}
                            title={`按 trace:${rec.trace_id} 筛选完整链路`}
                            className={cn(
                              'mp-touch-target hidden sm:inline-flex items-center px-1.5 h-[20px] rounded font-mono text-[11px] text-[var(--fg-muted)] hover:text-[var(--accent-text)] hover:bg-[var(--tile-hover-bg)] shrink-0 cursor-pointer transition-opacity',
                              isExpanded || Boolean(traceIdFilter.trim())
                                ? 'opacity-100'
                                : 'opacity-0 group-hover:opacity-100 focus-visible:opacity-100',
                            )}
                          >
                            {rec.trace_id.slice(0, 8)}
                          </button>
                        )}
                      </div>

                      {isExpanded && (
                        <div className="px-4 pb-3 pt-2.5 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)] space-y-2.5">
                          {actionHint && (
                            <InlineNote tone="warn" data-testid="log-action-hint" className="font-sans">
                              <div className="flex flex-wrap items-center justify-between gap-2">
                                <span className="text-[12px] text-[var(--fg-primary)]">{actionHint.title}</span>
                                <div className="flex items-center gap-2 shrink-0">
                                  {(activeErrCount > 0 || activeWarnCount > 0) && (
                                    <Button
                                      size="xs"
                                      variant="secondary"
                                      className="mp-touch-target"
                                      onClick={() => void handleAckLogs(activeRec.scope || scope)}
                                    >
                                      标为已读
                                    </Button>
                                  )}
                                  <RouterActionButton
                                    to={actionHint.to}
                                    label={actionHint.actionLabel}
                                    className="mp-touch-target h-7 px-2.5 rounded-md bg-[var(--accent-soft)] text-[var(--accent-text)] hover:opacity-90 text-xs font-medium inline-flex items-center gap-1 cursor-pointer transition-opacity"
                                  />
                                </div>
                              </div>
                            </InlineNote>
                          )}

                          <div className="text-[12px] text-[var(--fg-primary)] whitespace-pre-wrap break-all mp-privacy">
                            {activeRec.msg || activeRec.message}
                          </div>

                          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--fg-muted)] tabular-nums">
                            <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                              <span>序号：#{activeRec.seq}</span>
                              <span>时间：{activeTs.full}</span>
                              {activeRec.source && <span>来源：{activeRec.source}</span>}
                              {activeRec.trace_id && (
                                <button
                                  type="button"
                                  onClick={() => setTraceIdFilter(activeRec.trace_id || '')}
                                  title={`按 trace:${activeRec.trace_id} 筛选完整链路`}
                                  className="mp-touch-target inline-flex items-center gap-1 text-[var(--fg-secondary)] hover:text-[var(--accent-text)] hover:underline cursor-pointer"
                                >
                                  链路：{activeRec.trace_id}
                                </button>
                              )}
                              {activeRec.span_ms !== undefined && activeRec.span_ms !== null && (
                                <span>耗时：{formatTimeMs(activeRec.span_ms)}</span>
                              )}
                            </div>

                            <Button
                              size="xs"
                              variant="ghost"
                              className="mp-touch-target font-sans shrink-0"
                              onClick={() => handleCopyLogRecord(activeRec)}
                            >
                              <Copy className="h-3 w-3" />
                              复制日志
                            </Button>
                          </div>

                          {row.count > 1 && (
                            <div
                              data-testid="log-repeat-group-list"
                              className="mp-well px-2.5 py-2 space-y-1.5"
                            >
                              <div className="flex items-center justify-between text-[11px] font-sans text-[var(--fg-muted)] tabular-nums">
                                <span>同组折叠记录（共 {row.count} 条，点击切换详情）</span>
                                {orderedGroupItems.length > 20 && <span>仅展示最近 20 条</span>}
                              </div>
                              <div className="flex flex-wrap gap-1.5">
                                {orderedGroupItems.slice(0, 20).map((item, idx) => {
                                  const itemTs = formatCompactLogTs(item)
                                  const isCurrent = item.seq === activeRec.seq
                                  return (
                                    <div
                                      key={item.seq}
                                      className={cn(
                                        'mp-tile inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-mono tabular-nums transition-colors',
                                        isCurrent
                                          ? 'is-selected text-[var(--fg-primary)]'
                                          : 'text-[var(--fg-secondary)]',
                                      )}
                                    >
                                      <button
                                        type="button"
                                        onClick={() =>
                                          setSelectedGroupSeqs(prev => ({ ...prev, [row.key]: item.seq }))
                                        }
                                        className="mp-touch-target inline-flex items-center gap-1 cursor-pointer"
                                      >
                                        <span>{itemTs.short}</span>
                                        <span className="text-[var(--fg-muted)]">#{item.seq}</span>
                                        {idx === 0 && (
                                          <span className="font-sans text-[11px] text-[var(--accent-text)]">最新</span>
                                        )}
                                      </button>
                                      {item.trace_id && (
                                        <button
                                          type="button"
                                          onClick={() => setTraceIdFilter(item.trace_id || '')}
                                          title={`按 trace:${item.trace_id} 筛选完整链路`}
                                          className="mp-touch-target ml-0.5 pl-1 border-l border-[var(--mp-hairline)] text-[var(--fg-muted)] hover:text-[var(--accent-text)] cursor-pointer"
                                        >
                                          {item.trace_id.slice(0, 8)}
                                        </button>
                                      )}
                                    </div>
                                  )
                                })}
                              </div>
                            </div>
                          )}

                          {activeRec.fields && Object.keys(activeRec.fields).length > 0 && (
                            <CodeBlock className="py-1.5 px-2.5 text-[11px] mp-privacy-block">
                              {formatSanitizedFieldsJson(activeRec.fields)}
                            </CodeBlock>
                          )}
                        </div>
                      )}
                    </div>
                  )
                })}
              </div>
            </div>
          )}

          {/* 底部轻量状态条 */}
          <div className="px-3.5 h-7 border-t border-[var(--mp-hairline)] bg-[var(--bg-surface)] flex items-center justify-between text-xs text-[var(--fg-muted)] shrink-0">
            <span className="truncate">
              当前板块：<strong className="text-[var(--fg-secondary)] font-medium">{activeScopeMeta.name}</strong>
              {activeScopeMeta.description ? ` · ${activeScopeMeta.description}` : ''}
            </span>
            <span className="tabular-nums shrink-0">
              {collapseRepeats && displayRows.length < filteredRecords.length
                ? `${displayRows.length} 行 · 共 ${filteredRecords.length} 条记录`
                : `${filteredRecords.length} 条记录`}
            </span>
          </div>
        </div>
      </div>

      <DangerConfirmDialog
        open={clearConfirmOpen}
        onOpenChange={setClearConfirmOpen}
        title={scope === 'all' ? '清空全部板块日志？' : `清空「${activeScopeMeta.name}」日志？`}
        description="清空后历史排查记录将无法找回，请确认已导出所需日志。"
        impacts={
          scope === 'all'
            ? ['清空全局摘要及全站所有业务与系统板块的历史日志', '清空操作不可撤销，不影响正在产生的新实时日志']
            : [`仅清空「${activeScopeMeta.name}」板块（${scope}）的历史日志`, '其他板块的日志记录保留不受影响']
        }
        confirmText={scope === 'all' ? '清空全部日志' : '清空当前板块'}
        loading={clearBusy}
        onConfirm={handleClearLogs}
      />
    </div>
  )
}
