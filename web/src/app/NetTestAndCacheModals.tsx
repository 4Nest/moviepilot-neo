import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertCircle,
  CheckCircle2,
  Database,
  Globe,
  Loader2,
  MinusCircle,
  Network,
  Play,
  RefreshCw,
  Server,
  ShieldCheck,
  Trash2,
  Wifi,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Skeleton,
  Well,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'

/* ==================== 1. 网络测试弹窗 ==================== */

interface RawNetTestTarget {
  id?: string
  name: string
  icon?: string
  url: string
  category?: string
  proxy?: boolean
}

interface NetTestTargetRow {
  id: string
  name: string
  url: string
  category: string
  proxy: boolean
  status: 'idle' | 'testing' | 'ok' | 'fail'
  latencyMs?: number
  statusCode?: number
  message: string
}

interface RawNetTestResult {
  success?: boolean
  message?: string
  data?: {
    url?: string
    ok?: boolean
    status_code?: number
    latency_ms?: number
    time?: number
    message?: string
  }
}

function getLatencyColorClass(ms?: number): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms)) return 'text-[var(--fg-muted)]'
  if (ms < 300) return 'text-[var(--status-ok)]'
  if (ms < 1000) return 'text-[var(--status-warn)]'
  return 'text-[var(--status-err)]'
}

const NET_CATEGORY_LABEL: Record<string, string> = {
  metadata: '元数据',
  mediaserver: '媒体服务器',
  downloader: '下载器',
  system: '系统',
}

/**
 * 顶栏快捷工具：网络连通性测试弹窗
 * 对接 GET /api/v1/system/nettest/targets 与 GET /api/v1/system/nettest
 */
export function NetTestModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const [rows, setRows] = useState<NetTestTargetRow[]>([])
  const [loadingTargets, setLoadingTargets] = useState(false)
  const [batchRunning, setBatchRunning] = useState(false)
  const runGenRef = useRef(0)
  const abortSetRef = useRef<Set<AbortController>>(new Set())

  const abortAll = useCallback(() => {
    runGenRef.current += 1
    for (const ac of abortSetRef.current) {
      ac.abort()
    }
    abortSetRef.current.clear()
  }, [])

  const testSingleTarget = useCallback(async (target: NetTestTargetRow, generation: number) => {
    const ac = new AbortController()
    abortSetRef.current.add(ac)
    setRows(prev =>
      prev.map(r => (r.id === target.id ? { ...r, status: 'testing', latencyMs: undefined, message: '测活中...' } : r)),
    )
    try {
      const res = await api.get<RawNetTestResult>(
        'system/nettest',
        {
          target_id: target.id.startsWith('url:') ? undefined : target.id,
          url: target.url,
          proxy: target.proxy ? 'true' : 'false',
        },
        { signal: ac.signal },
      )
      if (generation !== runGenRef.current) return
      const payload = res?.data
      const ok = typeof payload?.ok === 'boolean' ? payload.ok : Boolean(res?.success)
      const ms = typeof payload?.latency_ms === 'number' ? payload.latency_ms : payload?.time
      const msg = payload?.message || res?.message || (ok ? '连接正常' : '连接失败')
      setRows(prev =>
        prev.map(r =>
          r.id === target.id
            ? {
                ...r,
                status: ok ? 'ok' : 'fail',
                latencyMs: typeof ms === 'number' ? ms : undefined,
                statusCode: payload?.status_code,
                message: ok ? (payload?.status_code ? `HTTP ${payload.status_code}` : '连接正常') : msg,
              }
            : r,
        ),
      )
    } catch (err) {
      if (generation !== runGenRef.current) return
      const msg = err instanceof Error && err.name !== 'AbortError' ? err.message : '连接超时或被中止'
      setRows(prev =>
        prev.map(r => (r.id === target.id ? { ...r, status: 'fail', latencyMs: undefined, message: msg } : r)),
      )
    } finally {
      abortSetRef.current.delete(ac)
    }
  }, [])

  const runBatchTest = useCallback(
    async (list: NetTestTargetRow[]) => {
      if (list.length === 0) return
      abortAll()
      const gen = runGenRef.current
      setBatchRunning(true)
      try {
        for (const item of list) {
          if (gen !== runGenRef.current) break
          await testSingleTarget(item, gen)
        }
      } finally {
        if (gen === runGenRef.current) {
          setBatchRunning(false)
        }
      }
    },
    [abortAll, testSingleTarget],
  )

  const loadTargetsAndRun = useCallback(async () => {
    abortAll()
    const gen = runGenRef.current
    setLoadingTargets(true)
    try {
      const res = await api.get<{ success?: boolean; data?: RawNetTestTarget[] } | RawNetTestTarget[]>(
        'system/nettest/targets',
      )
      if (gen !== runGenRef.current) return
      const rawList = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      const mapped: NetTestTargetRow[] = rawList.map((item, idx) => ({
        id: item.id || `url:${idx}:${item.url}`,
        name: item.name,
        url: item.url,
        category: item.category || 'system',
        proxy: Boolean(item.proxy),
        status: 'idle',
        message: '未测试',
      }))
      setRows(mapped)
      setLoadingTargets(false)
      if (mapped.length > 0) {
        void runBatchTest(mapped)
      }
    } catch (err) {
      if (gen !== runGenRef.current) return
      setLoadingTargets(false)
      toast.error(err instanceof Error ? err.message : '加载网络测试目标失败')
    }
  }, [abortAll, runBatchTest])

  useEffect(() => {
    if (open) {
      void loadTargetsAndRun()
    } else {
      abortAll()
      setBatchRunning(false)
    }
    return () => {
      abortAll()
    }
  }, [open, loadTargetsAndRun, abortAll])

  const okCount = rows.filter(r => r.status === 'ok').length
  const failCount = rows.filter(r => r.status === 'fail').length
  const anyTesting = batchRunning || rows.some(r => r.status === 'testing')

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Wifi className="h-4 w-4 text-[var(--accent-primary)]" />
            网络连通性测试
          </DialogTitle>
          <DialogDescription>检测元数据服务、下载器、媒体服务器及外部接口连通性与耗时</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-3 max-h-[64vh]">
          <Well padding="sm" className="flex items-center justify-between gap-3 flex-wrap">
            <div className="flex items-center gap-3 text-xs text-[var(--fg-secondary)] tabular-nums">
              <span>
                总计 <strong className="text-[var(--fg-primary)]">{rows.length}</strong>
              </span>
              <span>
                正常 <strong className="text-[var(--status-ok)]">{okCount}</strong>
              </span>
              {failCount > 0 && (
                <span>
                  异常 <strong className="text-[var(--status-err)]">{failCount}</strong>
                </span>
              )}
            </div>
            <Button
              size="xs"
              variant="primary"
              loading={batchRunning}
              disabled={loadingTargets || rows.length === 0 || anyTesting}
              onClick={() => void runBatchTest(rows)}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              一键全测
            </Button>
          </Well>

          {loadingTargets ? (
            <div className="space-y-2">
              {Array.from({ length: 6 }).map((_, i) => (
                <Skeleton key={i} className="h-14 w-full rounded-[10px]" />
              ))}
            </div>
          ) : rows.length === 0 ? (
            <div className="py-10 text-center text-xs text-[var(--fg-muted)]">暂无可测试的网络目标</div>
          ) : (
            <div className="rounded-[10px] border border-[var(--border-subtle)] bg-[var(--surface-recessed)] divide-y divide-[var(--mp-hairline)] overflow-hidden">
              {rows.map(row => (
                <div key={row.id} className="px-3.5 py-2.5 flex items-center justify-between gap-3">
                  <div className="flex items-center gap-2.5 min-w-0 flex-1">
                    <span
                      className={cn(
                        'h-8 w-8 rounded-[8px] flex items-center justify-center shrink-0',
                        row.status === 'ok'
                          ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                          : row.status === 'fail'
                            ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                            : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                      )}
                    >
                      {row.status === 'testing' ? (
                        <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-primary)]" />
                      ) : row.category === 'mediaserver' ? (
                        <Server className="h-4 w-4" />
                      ) : row.category === 'downloader' ? (
                        <Network className="h-4 w-4" />
                      ) : (
                        <Globe className="h-4 w-4" />
                      )}
                    </span>

                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">{row.name}</span>
                        <Badge tone="neutral">{NET_CATEGORY_LABEL[row.category] || row.category}</Badge>
                        {row.proxy && <Badge tone="accent">代理</Badge>}
                      </div>
                      <div
                        className={cn(
                          'mt-0.5 text-[11.5px] truncate',
                          row.status === 'fail' ? 'text-[var(--status-err)]' : 'text-[var(--fg-muted)]',
                        )}
                        title={row.message}
                      >
                        {row.message}
                      </div>
                    </div>
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    {typeof row.latencyMs === 'number' && (
                      <span
                        className={cn(
                          'h-6 px-2 rounded-[6px] bg-[var(--tile-bg)] text-[11.5px] font-mono font-semibold tabular-nums inline-flex items-center',
                          getLatencyColorClass(row.latencyMs),
                        )}
                      >
                        {row.latencyMs} ms
                      </span>
                    )}
                    <button
                      type="button"
                      disabled={anyTesting}
                      onClick={() => void testSingleTarget(row, runGenRef.current)}
                      aria-label={`测试 ${row.name}`}
                      title={`重新测试 ${row.name}`}
                      className="h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--accent-primary)] inline-flex items-center justify-center transition-colors disabled:opacity-45 cursor-pointer"
                    >
                      <Play className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button variant="primary" size="sm" onClick={() => onOpenChange(false)}>
            完成
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/* ==================== 2. 缓存管理弹窗 ==================== */

interface CacheStatsPayload {
  size?: number
  capacity?: number
  hits?: number
  misses?: number
  evictions?: number
  hit_rate?: number
  last_search_count?: number
  calendar_cached?: boolean
  calendar_count?: number
  scopes?: Array<{ id: string; label: string; count?: number }>
  prefixes?: Array<{ id: string; label: string; prefix?: string }>
}

const DEFAULT_CACHE_SCOPES = [
  { id: 'all', label: '全部缓存', desc: '清空所有内存缓存、识别缓存、搜索结果与日历缓存' },
  { id: 'search', label: '搜索缓存', desc: '清理最近一次站点搜索与检索索引缓存' },
  { id: 'recognize', label: '识别与海报缓存', desc: '清理 NeoLex/TMDB 媒体识别与海报元数据缓存' },
  { id: 'calendar', label: '日历与剧集组分季缓存', desc: '清理剧集播出日历、单季与剧集组分季缓存' },
  { id: 'icon', label: '站点图标缓存', desc: '清理站点 Favicon 代理缓存' },
] as const

/**
 * 顶栏快捷工具：缓存管理弹窗
 * 对接 GET /api/v1/system/cache/stats 与 DELETE /api/v1/system/cache/clear?prefix=...
 */
export function CacheManagerModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient()
  const [confirmScope, setConfirmScope] = useState<{ id: string; label: string } | null>(null)

  const statsQ = useQuery({
    queryKey: ['system', 'cache', 'stats'],
    queryFn: async () => {
      const res = await api.get<{ success?: boolean; data?: CacheStatsPayload } | CacheStatsPayload>(
        'system/cache/stats',
      )
      return (res && typeof res === 'object' && 'data' in res ? res.data : res) as CacheStatsPayload
    },
    enabled: open,
    retry: false,
  })

  const clearMut = useMutation({
    mutationFn: async (prefix: string) =>
      api.delete<{ success?: boolean; message?: string; data?: { removed?: number; prefix?: string } }>(
        'system/cache/clear',
        { params: { prefix } },
      ),
    onSuccess: (res, prefix) => {
      const removed = res?.data?.removed
      toast.success(
        res?.message ||
          (typeof removed === 'number' ? `已清理 ${prefix === 'all' ? '全部' : prefix} 缓存（移除 ${removed} 项）` : '缓存已清理'),
      )
      setConfirmScope(null)
      void queryClient.invalidateQueries({ queryKey: ['system', 'cache', 'stats'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '清理缓存失败'),
  })

  const stats = statsQ.data
  const hitRatePct = useMemo(() => {
    const raw = stats?.hit_rate
    if (typeof raw !== 'number' || !Number.isFinite(raw)) return '0.0%'
    const pct = raw <= 1 ? raw * 100 : raw
    return `${pct.toFixed(1)}%`
  }, [stats?.hit_rate])

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Database className="h-4 w-4 text-[var(--accent-primary)]" />
            缓存管理
          </DialogTitle>
          <DialogDescription>查看实时内存缓存命中率并按分区安全清理</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4 max-h-[66vh]">
          {statsQ.isLoading ? (
            <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5">
              {Array.from({ length: 4 }).map((_, i) => (
                <Skeleton key={i} className="h-16 w-full rounded-[10px]" />
              ))}
            </div>
          ) : (
            <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5">
              {[
                {
                  label: '缓存条目',
                  value: `${stats?.size ?? 0}${stats?.capacity ? ` / ${stats.capacity}` : ''}`,
                  tone: 'text-[var(--fg-primary)]',
                },
                {
                  label: '命中率',
                  value: hitRatePct,
                  tone: 'text-[var(--status-ok)]',
                },
                {
                  label: '命中 / 未命中',
                  value: `${stats?.hits ?? 0} / ${stats?.misses ?? 0}`,
                  tone: 'text-[var(--accent-primary)]',
                },
                {
                  label: '搜索 / 日历',
                  value: `${stats?.last_search_count ?? 0} / ${stats?.calendar_count ?? 0}`,
                  tone: 'text-[var(--fg-secondary)]',
                },
              ].map(card => (
                <Well key={card.label} padding="sm" className="space-y-1">
                  <div className="text-[11px] text-[var(--fg-muted)]">{card.label}</div>
                  <div className={cn('text-[16px] font-semibold font-mono tabular-nums truncate', card.tone)}>
                    {card.value}
                  </div>
                </Well>
              ))}
            </div>
          )}

          {/* 分区清理列表 */}
          <div className="rounded-[10px] border border-[var(--border-subtle)] bg-[var(--surface-recessed)] divide-y divide-[var(--mp-hairline)] overflow-hidden">
            {DEFAULT_CACHE_SCOPES.map(scope => {
              const isDanger = scope.id === 'all'
              const isConfirming = confirmScope?.id === scope.id
              return (
                <div key={scope.id} className="px-3.5 py-3 flex items-center justify-between gap-3">
                  <div className="min-w-0">
                    <div className="text-[13px] font-semibold text-[var(--fg-primary)]">{scope.label}</div>
                    <div className="mt-0.5 text-[11.5px] text-[var(--fg-muted)]">{scope.desc}</div>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    {isConfirming ? (
                      <>
                        <Button
                          size="xs"
                          variant="ghost"
                          disabled={clearMut.isPending}
                          onClick={() => setConfirmScope(null)}
                        >
                          取消
                        </Button>
                        <Button
                          size="xs"
                          variant="danger"
                          loading={clearMut.isPending}
                          onClick={() => clearMut.mutate(scope.id)}
                        >
                          确认清理
                        </Button>
                      </>
                    ) : (
                      <Button
                        size="xs"
                        variant={isDanger ? 'danger' : 'secondary'}
                        onClick={() => setConfirmScope({ id: scope.id, label: scope.label })}
                      >
                        <Trash2 className="h-3 w-3" />
                        清理
                      </Button>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        </DialogBody>
        <DialogFooter>
          <Button variant="secondary" size="sm" onClick={() => void statsQ.refetch()}>
            <RefreshCw className="h-3.5 w-3.5" />
            刷新统计
          </Button>
          <Button variant="primary" size="sm" onClick={() => onOpenChange(false)}>
            完成
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/* ==================== 3. 模块自检面板（嵌入 SystemHealthModal Tab 2） ==================== */

interface RawModuleMeta {
  id: string
  name: string
  name_i18n?: string
  description?: string
  category?: string
  configured?: boolean
}

interface ModuleCheckRow {
  id: string
  name: string
  description?: string
  status: 'pending' | 'checking' | 'ok' | 'error'
  latencyMs?: number
  message: string
}

/**
 * 8 大核心模块逐项自检面板（带总体进度条与结果统计）
 * 对接 GET /api/v1/system/modulelist 与 GET /api/v1/system/moduletest/{id}
 */
export function ModuleHealthCheckPanel({ active }: { active: boolean }) {
  const [modules, setModules] = useState<ModuleCheckRow[]>([])
  const [progress, setProgress] = useState(0)
  const [checking, setChecking] = useState(false)
  const [completed, setCompleted] = useState(false)
  const genRef = useRef(0)

  const runFullCheck = useCallback(async () => {
    const gen = ++genRef.current
    setChecking(true)
    setCompleted(false)
    setProgress(0)
    try {
      const res = await api.get<
        { success?: boolean; data?: { modules?: RawModuleMeta[] } | RawModuleMeta[] } | RawModuleMeta[]
      >('system/modulelist')
      if (gen !== genRef.current) return
      const rawData = res && typeof res === 'object' && 'data' in res ? res.data : res
      const list: RawModuleMeta[] = Array.isArray(rawData)
        ? rawData
        : rawData && typeof rawData === 'object' && 'modules' in rawData && Array.isArray(rawData.modules)
          ? rawData.modules
          : []
      const initial: ModuleCheckRow[] = list.map(m => ({
        id: m.id,
        name: m.name_i18n || m.name,
        description: m.description,
        status: 'pending',
        message: '等待自检',
      }))
      setModules(initial)
      if (initial.length === 0) {
        setChecking(false)
        setCompleted(true)
        setProgress(100)
        return
      }

      for (let i = 0; i < initial.length; i++) {
        if (gen !== genRef.current) return
        const target = initial[i]
        setModules(prev =>
          prev.map(m => (m.id === target.id ? { ...m, status: 'checking', message: '检测中...' } : m)),
        )
        try {
          const testRes = await api.get<{
            success?: boolean
            message?: string
            data?: { ok?: boolean; latency_ms?: number; message?: string }
          }>(`system/moduletest/${encodeURIComponent(target.id)}`)
          if (gen !== genRef.current) return
          const ok = typeof testRes?.data?.ok === 'boolean' ? testRes.data.ok : Boolean(testRes?.success)
          const ms = testRes?.data?.latency_ms
          const msg = testRes?.data?.message || testRes?.message || (ok ? '模块运行正常' : '自检未通过')
          setModules(prev =>
            prev.map(m =>
              m.id === target.id
                ? { ...m, status: ok ? 'ok' : 'error', latencyMs: typeof ms === 'number' ? ms : undefined, message: msg }
                : m,
            ),
          )
        } catch (err) {
          if (gen !== genRef.current) return
          setModules(prev =>
            prev.map(m =>
              m.id === target.id
                ? { ...m, status: 'error', message: err instanceof Error ? err.message : '请求失败' }
                : m,
            ),
          )
        }
        setProgress(Math.round(((i + 1) / initial.length) * 100))
      }
      if (gen === genRef.current) {
        setChecking(false)
        setCompleted(true)
      }
    } catch (err) {
      if (gen !== genRef.current) return
      setChecking(false)
      toast.error(err instanceof Error ? err.message : '加载模块列表失败')
    }
  }, [])

  useEffect(() => {
    if (active) {
      void runFullCheck()
    } else {
      genRef.current += 1
      setChecking(false)
    }
    return () => {
      genRef.current += 1
    }
  }, [active, runFullCheck])

  const okCount = modules.filter(m => m.status === 'ok').length
  const errCount = modules.filter(m => m.status === 'error').length

  return (
    <div className="space-y-3">
      <Well padding="sm" className="space-y-2.5">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <span
              className={cn(
                'h-7 w-7 rounded-[7px] flex items-center justify-center',
                completed && errCount === 0
                  ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                  : 'bg-[var(--accent-soft)] text-[var(--accent-primary)]',
              )}
            >
              {checking ? <Loader2 className="h-4 w-4 animate-spin" /> : <ShieldCheck className="h-4 w-4" />}
            </span>
            <span className="text-[13px] font-semibold text-[var(--fg-primary)]">
              {checking ? '正在逐项自检核心模块...' : completed ? '模块自检完成' : '准备自检'}
            </span>
            <Badge tone="accent">{progress}%</Badge>
          </div>
          <Button size="xs" variant="secondary" disabled={checking} onClick={() => void runFullCheck()}>
            <RefreshCw className="h-3 w-3" />
            重新自检
          </Button>
        </div>

        {/* 进度条 */}
        <div className="h-1.5 w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
          <div
            className="h-full rounded-full bg-[var(--accent-primary)] transition-all duration-300"
            style={{ width: `${progress}%` }}
          />
        </div>

        <div className="grid grid-cols-3 divide-x divide-[var(--mp-hairline)] text-center pt-1">
          <div>
            <div className="text-[17px] font-semibold tabular-nums text-[var(--fg-primary)]">{modules.length}</div>
            <div className="text-[11px] text-[var(--fg-muted)]">总模块</div>
          </div>
          <div>
            <div className="text-[17px] font-semibold tabular-nums text-[var(--status-ok)]">{okCount}</div>
            <div className="text-[11px] text-[var(--fg-muted)]">正常</div>
          </div>
          <div>
            <div className="text-[17px] font-semibold tabular-nums text-[var(--status-err)]">{errCount}</div>
            <div className="text-[11px] text-[var(--fg-muted)]">异常</div>
          </div>
        </div>
      </Well>

      {modules.length === 0 && checking ? (
        <div className="space-y-2">
          {Array.from({ length: 5 }).map((_, i) => (
            <Skeleton key={i} className="h-12 w-full rounded-[10px]" />
          ))}
        </div>
      ) : (
        <div className="rounded-[10px] border border-[var(--border-subtle)] bg-[var(--surface-recessed)] divide-y divide-[var(--mp-hairline)] overflow-hidden">
          {modules.map(mod => (
            <div
              key={mod.id}
              className={cn(
                'px-3.5 py-2.5 flex items-center justify-between gap-3',
                mod.status === 'error' && 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]',
              )}
            >
              <div className="flex items-center gap-2.5 min-w-0 flex-1">
                <span className="shrink-0">
                  {mod.status === 'checking' ? (
                    <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-primary)]" />
                  ) : mod.status === 'ok' ? (
                    <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)]" />
                  ) : mod.status === 'error' ? (
                    <AlertCircle className="h-4 w-4 text-[var(--status-err)]" />
                  ) : (
                    <MinusCircle className="h-4 w-4 text-[var(--fg-muted)]" />
                  )}
                </span>
                <div className="min-w-0 flex-1">
                  <div className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">{mod.name}</div>
                  <div
                    className={cn(
                      'text-[11.5px] truncate',
                      mod.status === 'error' ? 'text-[var(--status-err)]' : 'text-[var(--fg-muted)]',
                    )}
                    title={mod.message}
                  >
                    {mod.message}
                  </div>
                </div>
              </div>
              <div className="flex items-center gap-1.5 shrink-0">
                {typeof mod.latencyMs === 'number' && (
                  <span className="text-[11px] font-mono tabular-nums text-[var(--fg-muted)]">{mod.latencyMs}ms</span>
                )}
                <Badge
                  tone={
                    mod.status === 'ok'
                      ? 'ok'
                      : mod.status === 'error'
                        ? 'err'
                        : mod.status === 'checking'
                          ? 'accent'
                          : 'neutral'
                  }
                >
                  {mod.status === 'ok'
                    ? '正常'
                    : mod.status === 'error'
                      ? '异常'
                      : mod.status === 'checking'
                        ? '检测中'
                        : '待测'}
                </Badge>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
