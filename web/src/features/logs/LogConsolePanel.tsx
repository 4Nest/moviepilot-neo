import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useVirtualizer } from '@tanstack/react-virtual'
import {
  ArrowDownUp,
  Bell,
  Bug,
  ChevronDown,
  ChevronRight,
  Cloud,
  Cpu,
  Download,
  FileArchive,
  FileText,
  FolderInput,
  GitBranch,
  HardDrive,
  Pause,
  Play,
  Puzzle,
  RefreshCw,
  Rss,
  Search,
  Server,
  Sparkles,
  Trash2,
  Workflow,
  X,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  CodeBlock,
  EmptyState,
  Input,
  Select,
  cn,
  formatBytes,
  formatTimeMs,
  toast,
} from '@/design-system'
import { api, apiRequest } from '@/lib/api/client'
import { createFetchSSE } from '@/lib/api/sse'
import type { NeoLogRecord, NeoLogScopeInfo } from '@/lib/api/types'
import {
  STANDARD_LOG_SCOPES,
  formatDebugRemaining,
  normalizeLogScopesResponse,
  type RawLogScopesPayload,
} from './logScopes'
import { extractHighValueFieldPills, type LogFieldPillTone } from './logFieldSummary'

export { STANDARD_LOG_SCOPES }

const LEVEL_SEGMENTS = ['ALL', 'DEBUG', 'INFO', 'WARN', 'ERROR'] as const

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
  if (k === 'DEBUG') return 'text-[var(--accent-primary)]'
  return 'text-[var(--status-info)]'
}

function fieldPillToneClass(tone: LogFieldPillTone): string {
  if (tone === 'err') {
    return 'bg-[var(--status-err-soft)] text-[var(--status-err)] border-[color-mix(in_srgb,var(--status-err)_28%,transparent)]'
  }
  if (tone === 'warn') {
    return 'bg-[var(--status-warn-soft)] text-[var(--status-warn)] border-[color-mix(in_srgb,var(--status-warn)_28%,transparent)]'
  }
  if (tone === 'accent') {
    return 'bg-[color-mix(in_srgb,var(--accent-primary)_8%,transparent)] text-[var(--fg-secondary)] border-[color-mix(in_srgb,var(--accent-primary)_20%,transparent)]'
  }
  return 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-[var(--mp-hairline)]'
}

function formatCompactLogTs(rec: NeoLogRecord): { short: string; full: string } {
  if (rec.ts_ms) {
    const d = new Date(rec.ts_ms)
    const pad = (n: number, l = 2) => String(n).padStart(l, '0')
    const md = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
    const hms = `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
    const ms = pad(d.getMilliseconds(), 3)
    return {
      short: `${md} ${hms}`,
      full: `${d.getFullYear()}-${md} ${hms}.${ms}`,
    }
  }
  const raw = rec.timestamp || '—'
  return { short: raw.length > 14 ? raw.slice(5, 19) : raw, full: raw }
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
  const [scope, setScope] = useState<string>(initialScope || 'all')
  const [levelFilter, setLevelFilter] = useState<string>('ALL')
  const [search, setSearch] = useState<string>(initialSearch || '')
  const [traceIdFilter, setTraceIdFilter] = useState<string>(initialTraceId || '')
  const [viewMode, setViewMode] = useState<'stream' | 'trace'>(initialTraceId ? 'trace' : 'stream')
  const [reverseOrder, setReverseOrder] = useState<boolean>(true)
  const [streaming, setStreaming] = useState<boolean>(!initialTraceId)
  const [sseState, setSseState] = useState<'connecting' | 'live' | 'paused' | 'error'>(
    initialTraceId ? 'paused' : 'connecting',
  )
  const [records, setRecords] = useState<NeoLogRecord[]>([])
  const [expandedSeqs, setExpandedSeqs] = useState<Record<number, boolean>>({})
  const [expandedTraces, setExpandedTraces] = useState<Record<string, boolean>>({})
  const [debugBusy, setDebugBusy] = useState(false)
  const [exportBusy, setExportBusy] = useState(false)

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

  const scopesQuery = useQuery({
    queryKey: ['logging', 'scopes'],
    queryFn: () => api.get<RawLogScopesPayload>('system/logging/scopes'),
    refetchInterval: 15000,
  })

  const { scopes: mergedScopes, totalSize, totalQuotaMb } = useMemo(
    () => normalizeLogScopesResponse(scopesQuery.data),
    [scopesQuery.data],
  )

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
  const resolveScopeLabel = (scopeId?: string) => {
    if (!scopeId) return '全局摘要'
    const found = scopeLabelMap.get(scopeId)
    if (found) return found
    if (scopeId.startsWith('plugin:')) return scopeId.slice('plugin:'.length) || '插件宿主'
    return scopeId
  }
  const debugRemaining = formatDebugRemaining(activeScopeMeta.debug_ttl_until)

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
      setRecords(historyQuery.data)
    }
  }, [historyQuery.data])

  // 实时日志流
  useEffect(() => {
    if (!streaming || traceIdFilter.trim()) {
      setSseState('paused')
      return
    }
    setSseState('connecting')
    const handle = createFetchSSE('system/logging/stream', {
      params: { scope },
      reconnect: true,
      onOpen: () => setSseState('live'),
      onEvent: evt => {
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
          setRecords(prev => {
            const seen = new Set(prev.map(r => r.seq))
            const merged = [...prev]
            for (const item of batch) {
              if (!seen.has(item.seq)) {
                merged.push(item)
                seen.add(item.seq)
              }
            }
            return merged.length > 5000 ? merged.slice(merged.length - 5000) : merged
          })
        } catch {
          // 忽略心跳事件
        }
      },
      onError: () => setSseState('error'),
    })
    return () => handle.close()
  }, [scope, streaming, traceIdFilter])

  const filteredRecords = useMemo(() => {
    const q = search.trim().toLowerCase()
    const tid = traceIdFilter.trim().toLowerCase()
    const list = records.filter(rec => {
      if (levelFilter !== 'ALL' && normalizeLevelKey(rec.level) !== levelFilter) return false
      if (tid && !(rec.trace_id || '').toLowerCase().includes(tid)) return false
      if (!q) return true
      const text = `${rec.msg || rec.message || ''} ${rec.scope} ${rec.source || ''} ${rec.trace_id || ''} ${JSON.stringify(rec.fields || {})}`.toLowerCase()
      return text.includes(q)
    })
    return reverseOrder ? [...list].reverse() : list
  }, [records, levelFilter, search, traceIdFilter, reverseOrder])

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
  const listParentRef = useRef<HTMLDivElement>(null)
  const rowVirtualizer = useVirtualizer({
    count: filteredRecords.length,
    getScrollElement: () => listParentRef.current,
    estimateSize: idx => {
      const rec = filteredRecords[idx]
      return rec && expandedSeqs[rec.seq] ? 168 : 34
    },
    overscan: 18,
  })

  const toggleTempDebug = async () => {
    setDebugBusy(true)
    const isDebug = activeScopeMeta.level === 'DEBUG'
    try {
      await api.put('system/logging/level', {
        scope,
        level: isDebug ? 'INFO' : 'DEBUG',
        ttl_minutes: isDebug ? 0 : 30,
      })
      toast.success(
        isDebug ? `已恢复 ${activeScopeMeta.name} 为 INFO` : `已开启 ${activeScopeMeta.name} 临时 DEBUG（30 分钟）`,
      )
      void queryClient.invalidateQueries({ queryKey: ['logging', 'scopes'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '调整日志级别失败')
    } finally {
      setDebugBusy(false)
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

  const quotaBytes = Math.max(1, totalQuotaMb) * 1024 * 1024
  const quotaPct = Math.min(100, Math.round((totalSize / quotaBytes) * 100))
  const quotaBarColor =
    quotaPct >= 95
      ? 'bg-[var(--status-err)]'
      : quotaPct >= 80
        ? 'bg-[var(--status-warn)]'
        : 'bg-[var(--accent-primary)]'

  const liveBadgeMeta = {
    live: { label: '实时', dot: 'bg-[var(--status-ok)] mp-dot-pulse', box: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]' },
    paused: { label: '暂停', dot: 'bg-[var(--fg-muted)]', box: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]' },
    connecting: { label: '同步', dot: 'bg-[var(--status-warn)] mp-dot-pulse', box: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]' },
    error: { label: '重连', dot: 'bg-[var(--status-err)]', box: 'bg-[var(--status-err-soft)] text-[var(--status-err)]' },
  }[sseState]

  return (
    <div
      className={cn(
        'overflow-hidden grid grid-cols-1 gap-0',
        embedded ? 'h-full min-h-0' : 'mp-card',
        !hideSidebar && 'lg:grid-cols-[220px_1fr]',
        !embedded && (compact ? 'h-full min-h-[460px]' : 'h-[calc(100vh-116px)] min-h-[560px]'),
      )}
    >
      {/* ==================== 左侧 220px 板块侧栏（含 1h 错误徽标与底部磁盘配额条） ==================== */}
      {!hideSidebar && (
        <aside className="bg-[var(--surface-recessed)] border-b lg:border-b-0 lg:border-r border-[var(--mp-hairline)] flex flex-col overflow-hidden">
          <div className="px-3.5 h-10 border-b border-[var(--mp-hairline)] flex items-center justify-between shrink-0">
            <span className="text-xs font-semibold text-[var(--fg-primary)]">日志板块</span>
            <button
              type="button"
              onClick={() => void scopesQuery.refetch()}
              title="刷新板块统计"
              className="h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
            >
              <RefreshCw className={cn('h-3 w-3', scopesQuery.isFetching && 'animate-spin')} />
            </button>
          </div>

          {/* 桌面端分组列表 / 移动端横向可滑药丸条 */}
          <div className="flex lg:flex-col overflow-x-auto lg:overflow-y-auto p-2 gap-1 lg:gap-3 flex-1 mp-no-scrollbar">
            {groupedScopes.map(group => (
              <div key={group.key} className="flex lg:flex-col gap-0.5 shrink-0">
                <div className="hidden lg:block px-2 pb-1 text-[10.5px] font-medium uppercase tracking-wider text-[var(--fg-muted)]">
                  {group.label}
                </div>
                {group.items.map(item => {
                  const active = item.id === scope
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
                        'mp-tile rounded-[7px] px-2 py-1.5 flex items-center justify-between gap-2 text-left text-xs shrink-0 cursor-pointer',
                        active ? 'is-selected text-[var(--fg-primary)] font-medium' : 'bg-transparent text-[var(--fg-secondary)]',
                      )}
                    >
                      <div className="flex items-center gap-1.5 min-w-0">
                        <span className={cn('shrink-0', active ? 'text-[var(--accent-primary)]' : 'text-[var(--fg-muted)]')}>
                          {scopeIcon(item.id)}
                        </span>
                        <span className="truncate">{item.name}</span>
                      </div>

                      <div className="flex items-center gap-1 shrink-0 tabular-nums">
                        {item.level === 'DEBUG' && (
                          <span className="rounded bg-[var(--accent-soft)] px-1 text-[9.5px] font-mono text-[var(--accent-primary)]">
                            DBG
                          </span>
                        )}
                        {item.error_count_1h > 0 && (
                          <span
                            title={`近 1 小时错误：${item.error_count_1h}`}
                            className="min-w-[16px] h-4 px-1 rounded-full bg-[var(--status-err-soft)] text-[var(--status-err)] text-[10px] font-mono font-semibold inline-flex items-center justify-center"
                          >
                            {item.error_count_1h}
                          </span>
                        )}
                        {item.warn_count_1h > 0 && (
                          <span
                            title={`近 1 小时警告：${item.warn_count_1h}`}
                            className="min-w-[16px] h-4 px-1 rounded-full bg-[var(--status-warn-soft)] text-[var(--status-warn)] text-[10px] font-mono font-semibold inline-flex items-center justify-center"
                          >
                            {item.warn_count_1h}
                          </span>
                        )}
                        {item.error_count_1h === 0 && item.warn_count_1h === 0 && item.file_size > 0 && (
                          <span className="hidden lg:inline text-[10px] font-mono text-[var(--fg-muted)]">
                            {formatBytes(item.file_size, 0)}
                          </span>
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
            <div className="flex items-center justify-between text-[11px] tabular-nums">
              <span className="text-[var(--fg-muted)]">日志配额</span>
              <span className="font-mono text-[var(--fg-secondary)]">
                {formatBytes(totalSize, 1)} / {totalQuotaMb} MB
              </span>
            </div>
            <div className="h-1 w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
              <div className={cn('h-full rounded-full transition-all', quotaBarColor)} style={{ width: `${Math.max(totalSize > 0 ? 3 : 0, quotaPct)}%` }} />
            </div>
          </div>
        </aside>
      )}

      {/* ==================== 右侧主日志区 ==================== */}
      <div className="flex flex-col min-w-0 overflow-hidden bg-[var(--bg-surface)]">
        {/* 顶部 32px 紧凑工具栏 */}
        <div className="px-3 py-2 border-b border-[var(--mp-hairline)] flex flex-wrap items-center gap-2 shrink-0">
          {/* LIVE 状态灯胶囊 */}
          <button
            type="button"
            onClick={() => setStreaming(s => !s)}
            title={streaming ? '点击暂停实时推送' : '点击恢复实时推送'}
            className={cn(
              'h-8 px-2.5 rounded-lg inline-flex items-center gap-1.5 text-[11.5px] font-semibold cursor-pointer shrink-0 transition-opacity hover:opacity-90',
              liveBadgeMeta.box,
            )}
          >
            <span className={cn('h-[7px] w-[7px] rounded-full shrink-0', liveBadgeMeta.dot)} />
            {liveBadgeMeta.label}
          </button>

          {/* 桌面端分段级别按钮（ALL / DEBUG / INFO / WARN / ERROR） */}
          <div className="hidden md:inline-flex mp-tab-groove items-center gap-0.5 shrink-0">
            {LEVEL_SEGMENTS.map(lvl => {
              const active = levelFilter === lvl
              const colorClass =
                lvl === 'ERROR'
                  ? 'text-[var(--status-err)]'
                  : lvl === 'WARN'
                    ? 'text-[var(--status-warn)]'
                    : lvl === 'DEBUG'
                      ? 'text-[var(--accent-primary)]'
                      : lvl === 'INFO'
                        ? 'text-[var(--status-info)]'
                        : 'text-[var(--fg-secondary)]'
              return (
                <button
                  key={lvl}
                  type="button"
                  onClick={() => setLevelFilter(lvl)}
                  className={cn(
                    'h-[24px] px-2 rounded-[5px] text-[11px] font-mono font-semibold cursor-pointer transition-all border',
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

          {/* 移动端级别下拉 */}
          <div className="md:hidden w-24">
            <Select
              value={levelFilter}
              onValueChange={setLevelFilter}
              options={LEVEL_SEGMENTS.map(l => ({ value: l, label: l === 'ALL' ? '全部' : l }))}
              className="h-8 text-xs font-mono"
            />
          </div>

          {/* 搜索框 */}
          <div className="relative flex-1 min-w-[140px]">
            <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
            <Input
              value={search}
              onChange={e => setSearch(e.target.value)}
              placeholder="搜索日志内容、来源、字段..."
              className="pl-8 h-8 text-xs"
            />
          </div>

          {/* 视图切换（实时流 / 链路树） */}
          <div className="mp-tab-groove inline-flex items-center gap-0.5 shrink-0">
            <button
              type="button"
              onClick={() => setViewMode('stream')}
              className={cn(
                'h-[24px] px-2 rounded-[5px] text-xs cursor-pointer border',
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
                'h-[24px] px-2 rounded-[5px] text-xs inline-flex items-center gap-1 cursor-pointer border',
                viewMode === 'trace'
                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-medium border-[var(--mp-tab-active-border)]'
                  : 'border-transparent text-[var(--fg-muted)]',
              )}
            >
              <GitBranch className="h-3 w-3" />
              链路
            </button>
          </div>

          {/* 动态调级 + 排序 + 暂停 + 下载 */}
          <div className="flex items-center gap-1 shrink-0">
            <Button
              size="sm"
              variant={activeScopeMeta.level === 'DEBUG' ? 'primary' : 'secondary'}
              loading={debugBusy}
              onClick={() => void toggleTempDebug()}
              title="开启/关闭当前板块 30 分钟临时 DEBUG 级别"
            >
              <Bug className="h-3.5 w-3.5" />
              <span className="font-mono text-[11px]">
                {activeScopeMeta.level === 'DEBUG' ? `DEBUG${debugRemaining ? ` ${debugRemaining}` : ''}` : 'DEBUG'}
              </span>
            </Button>

            <Button
              size="icon"
              variant="ghost"
              onClick={() => setReverseOrder(r => !r)}
              title={reverseOrder ? '当前最新在前，点击切正序' : '当前最早在前，点击切倒序'}
            >
              <ArrowDownUp className="h-3.5 w-3.5" />
            </Button>

            <Button
              size="icon"
              variant="ghost"
              onClick={() => setStreaming(s => !s)}
              title={streaming ? '暂停实时流' : '恢复实时流'}
            >
              {streaming ? <Pause className="h-3.5 w-3.5" /> : <Play className="h-3.5 w-3.5" />}
            </Button>

            <Button size="icon" variant="ghost" onClick={() => setRecords([])} title="清屏">
              <Trash2 className="h-3.5 w-3.5" />
            </Button>

            <Button
              size="icon"
              variant="ghost"
              loading={exportBusy}
              onClick={() => void handleDownload('log')}
              title={`下载 ${scope}.log`}
            >
              <Download className="h-3.5 w-3.5" />
            </Button>

            <Button
              size="icon"
              variant="ghost"
              loading={exportBusy}
              onClick={() => void handleDownload('bundle')}
              title="导出完整诊断包 (.zip)"
            >
              <FileArchive className="h-3.5 w-3.5" />
            </Button>
          </div>
        </div>

        {/* 链路关联筛选横条（仅激活 trace_id 时显示） */}
        {traceIdFilter.trim() && (
          <div className="px-3.5 py-1.5 bg-[var(--accent-soft)] border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2 text-xs shrink-0">
            <div className="flex items-center gap-2 min-w-0">
              <span className="inline-flex items-center gap-1 rounded-md bg-[var(--bg-surface)] px-2 py-0.5 font-mono text-[11px] text-[var(--accent-primary)]">
                trace:{traceIdFilter.trim()}
                <button
                  type="button"
                  onClick={() => setTraceIdFilter('')}
                  className="ml-0.5 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </span>
              {scope !== 'all' && (
                <button
                  type="button"
                  onClick={() => setScope('all')}
                  className="text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                >
                  切到全部板块查看完整链路
                </button>
              )}
            </div>
            <button
              type="button"
              onClick={() => setTraceIdFilter('')}
              className="text-[11px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer"
            >
              清除筛选
            </button>
          </div>
        )}

        {/* 日志内容主体（.mp-well 视口） */}
        <div className="flex-1 min-h-0 flex flex-col bg-[var(--bg-canvas)] overflow-hidden">
          {filteredRecords.length === 0 ? (
            <div className="flex-1 flex items-center justify-center">
              <EmptyState title="暂无匹配日志记录" description={activeScopeMeta.description} />
            </div>
          ) : viewMode === 'trace' ? (
            <div className="flex-1 overflow-y-auto p-3 space-y-2">
              {traceGroups.map(group => {
                const isOpen = expandedTraces[group.traceId] ?? Boolean(traceIdFilter)
                return (
                  <div key={group.traceId} className="mp-well overflow-hidden bg-[var(--bg-surface)] border border-[var(--mp-hairline)]">
                    <button
                      type="button"
                      onClick={() => setExpandedTraces(prev => ({ ...prev, [group.traceId]: !isOpen }))}
                      className="w-full px-3.5 py-2 flex items-center justify-between gap-2 hover:bg-[var(--tile-bg)] text-left cursor-pointer transition-colors"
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
                              className="rounded px-1.5 py-0.5 text-[10px] font-sans bg-[var(--tile-bg)] text-[var(--fg-secondary)]"
                            >
                              {resolveScopeLabel(sc)}
                            </span>
                          ))}
                        </div>
                      </div>
                      <div className="flex items-center gap-3 shrink-0 font-mono text-[11px] tabular-nums text-[var(--fg-muted)]">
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
                            <div key={rec.seq} className="px-3.5 py-2 text-[12.5px] font-mono space-y-1.5">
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
                                  className="px-1.5 rounded bg-[var(--tile-bg)] text-[11px] font-sans text-[var(--fg-secondary)] hover:text-[var(--accent-primary)] shrink-0 cursor-pointer"
                                >
                                  {resolveScopeLabel(rec.scope)}
                                </button>
                                <span className="text-[var(--fg-primary)] break-all flex-1 min-w-[160px]">
                                  {msgText}
                                </span>
                                {tracePills.length > 0 && (
                                  <div className="flex items-center gap-1 flex-wrap shrink-0">
                                    {tracePills.map(pill => (
                                      <span
                                        key={pill.key}
                                        title={`${pill.key}=${pill.fullValue}`}
                                        className={cn(
                                          'px-1.5 h-[19px] rounded border inline-flex items-center gap-0.5 text-[10.5px] font-mono tabular-nums max-w-[180px] truncate',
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
                                <CodeBlock className="py-1.5 px-2.5 text-[11px]">
                                  {JSON.stringify(rec.fields, null, 2)}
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
            <div ref={listParentRef} className="flex-1 overflow-y-auto font-mono text-[12.5px]">
              <div style={{ height: `${rowVirtualizer.getTotalSize()}px`, width: '100%', position: 'relative' }}>
                {rowVirtualizer.getVirtualItems().map(vRow => {
                  const rec = filteredRecords[vRow.index]
                  if (!rec) return null
                  const isExpanded = Boolean(expandedSeqs[rec.seq])
                  const lvlKey = normalizeLevelKey(rec.level)
                  const ts = formatCompactLogTs(rec)
                  const msgText = rec.msg || rec.message || ''
                  const fieldPills = extractHighValueFieldPills(rec.fields, msgText, compact ? 3 : 4)

                  // 左侧 2px 级别色条 + 极轻语义底色 + 斑马纹
                  const rowToneClass =
                    lvlKey === 'ERROR'
                      ? 'border-l-[2px] border-l-[var(--status-err)] bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]'
                      : lvlKey === 'WARN'
                        ? 'border-l-[2px] border-l-[var(--status-warn)] bg-[color-mix(in_srgb,var(--status-warn)_4.5%,transparent)]'
                        : lvlKey === 'DEBUG'
                          ? 'border-l-[2px] border-l-[var(--accent-primary)]'
                          : vRow.index % 2 === 1
                            ? 'border-l-[2px] border-l-transparent bg-[var(--surface-recessed)]'
                            : 'border-l-[2px] border-l-transparent'

                  return (
                    <div
                      key={rec.seq}
                      data-index={vRow.index}
                      ref={rowVirtualizer.measureElement}
                      style={{
                        position: 'absolute',
                        top: 0,
                        left: 0,
                        width: '100%',
                        transform: `translateY(${vRow.start}px)`,
                      }}
                      className={cn(
                        'border-b border-[var(--mp-hairline)] hover:bg-[var(--tile-bg)] transition-colors',
                        rowToneClass,
                      )}
                    >
                      <div
                        onClick={() => setExpandedSeqs(prev => ({ ...prev, [rec.seq]: !isExpanded }))}
                        className="min-h-[34px] px-3 py-1.5 flex items-center gap-2 cursor-pointer select-text"
                      >
                        <span
                          title={ts.full}
                          className="w-[108px] text-[11.5px] text-[var(--fg-muted)] tabular-nums shrink-0"
                        >
                          {ts.short}
                        </span>

                        <span className={cn('w-[44px] text-[11.5px] font-bold shrink-0', levelTextColor(rec.level))}>
                          {lvlKey}
                        </span>

                        <button
                          type="button"
                          onClick={e => {
                            e.stopPropagation()
                            setScope(rec.scope)
                          }}
                          title={`切换到 ${resolveScopeLabel(rec.scope)} 板块`}
                          className="px-1.5 h-[20px] rounded bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[11px] font-sans text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] shrink-0 cursor-pointer"
                        >
                          {resolveScopeLabel(rec.scope)}
                        </button>

                        <span className="text-[var(--fg-primary)] truncate flex-1 min-w-0" title={msgText}>
                          {msgText}
                        </span>

                        {fieldPills.length > 0 && (
                          <div
                            data-testid="log-field-pills"
                            className="hidden md:flex items-center gap-1 shrink-0 max-w-[44%] overflow-hidden"
                          >
                            {fieldPills.map(pill => (
                              <span
                                key={pill.key}
                                title={`${pill.key}=${pill.fullValue}`}
                                className={cn(
                                  'px-1.5 h-[19px] rounded border inline-flex items-center gap-0.5 text-[10.5px] font-mono tabular-nums max-w-[168px] truncate shrink-0',
                                  fieldPillToneClass(pill.tone),
                                )}
                              >
                                <span className="opacity-65 shrink-0">{pill.label}:</span>
                                <span className="truncate">{pill.value}</span>
                              </span>
                            ))}
                          </div>
                        )}

                        {rec.suppressed_count && rec.suppressed_count > 0 ? (
                          <Badge tone="warn">+{rec.suppressed_count}</Badge>
                        ) : null}

                        {rec.source && (
                          <span
                            title={rec.source}
                            className="hidden xl:inline text-[11px] text-[var(--fg-muted)] max-w-[140px] truncate shrink-0 opacity-75"
                          >
                            {rec.source}
                          </span>
                        )}

                        {rec.span_ms !== undefined && rec.span_ms !== null && rec.span_ms > 0 && (
                          <span className="text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">
                            {formatTimeMs(rec.span_ms)}
                          </span>
                        )}

                        {rec.trace_id && (
                          <button
                            type="button"
                            onClick={e => {
                              e.stopPropagation()
                              setTraceIdFilter(rec.trace_id || '')
                            }}
                            title={`按 trace:${rec.trace_id} 筛选完整链路`}
                            className="px-1.5 h-[20px] rounded bg-[var(--accent-soft)] text-[10.5px] text-[var(--accent-primary)] hover:brightness-110 shrink-0 cursor-pointer"
                          >
                            trace:{rec.trace_id.slice(0, 8)}
                          </button>
                        )}
                      </div>

                      {isExpanded && (
                        <div className="px-4 pb-2.5 pt-1.5 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)] space-y-1.5">
                          <div className="text-[12px] text-[var(--fg-primary)] whitespace-pre-wrap break-all">
                            {rec.msg || rec.message}
                          </div>
                          <div className="flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-[var(--fg-muted)]">
                            <span>seq: #{rec.seq}</span>
                            <span>time: {ts.full}</span>
                            {rec.source && <span>source: {rec.source}</span>}
                            {rec.trace_id && <span>trace_id: {rec.trace_id}</span>}
                            {rec.span_ms !== undefined && rec.span_ms !== null && (
                              <span>耗时: {formatTimeMs(rec.span_ms)}</span>
                            )}
                          </div>
                          {rec.fields && Object.keys(rec.fields).length > 0 && (
                            <CodeBlock className="py-1.5 px-2.5 text-[11px]">
                              {JSON.stringify(rec.fields, null, 2)}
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
          <div className="px-3.5 h-7 border-t border-[var(--mp-hairline)] bg-[var(--bg-surface)] flex items-center justify-between text-[11px] text-[var(--fg-muted)] shrink-0">
            <span className="truncate">
              当前板块：<strong className="text-[var(--fg-secondary)] font-medium">{activeScopeMeta.name}</strong>
              {activeScopeMeta.description ? ` · ${activeScopeMeta.description}` : ''}
            </span>
            <span className="font-mono tabular-nums shrink-0">{filteredRecords.length} 条记录</span>
          </div>
        </div>
      </div>
    </div>
  )
}
