import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useIsFetching, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Check,
  EyeOff,
  GripVertical,
  LayoutGrid,
  Minus,
  Plus,
  RefreshCw,
  RotateCcw,
  SlidersHorizontal,
  Undo2,
  Wand2,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  EmptyState,
  PageHeader,
  Popover,
  PopoverContent,
  PopoverTrigger,
  Surface,
  cn,
  toast,
} from '@/design-system'
import type { ActiveShortcutModal } from '@/app/ShortcutModals'
import { api } from '@/lib/api/client'
import { normalizeNeoWarpMetrics, type RawNeoWarpMetrics } from '@/lib/formatMetrics'
import type {
  Cloud115AccountInfo,
  CloudGuardStatus,
  DownloaderInfo,
  DownloadingTask,
  MediaItem,
  MediaStatistic,
  SiteStatisticItem,
  StorageStat,
  SubscribeCalendarItem,
  SubscribeItem,
  TransferHistoryItem,
} from '@/lib/api/types'
import { type BentoWidgetId, DEFAULT_BENTO_WIDGETS, useUIStore } from '@/stores/uiStore'
import {
  AiringTodayWidget,
  Cloud115Widget,
  CpuWidget,
  DASHBOARD_RECOMMEND_SOURCES,
  type DashboardMemoryPayload,
  type DashboardScheduleItem,
  type DashboardSystemPayload,
  MediaRecommendHeroWidget,
  MediaServerLatestWidget,
  MediaServerLibraryWidget,
  type MediaServerLatestItem,
  type MediaServerLibraryItem,
  type MediaServerPlayingItem,
  MediaStatisticWidget,
  MemoryWidget,
  NeoWarpWidget,
  NetworkWidget,
  OpsStatusStrip,
  PlayingWidget,
  QuickActionsWidget,
  RecentImportsWidget,
  SchedulerWidget,
  SpeedWidget,
  StorageWidget,
  SystemInfoWidget,
  WeeklyOverviewWidget,
} from './DashboardWidgets'

const RECOMMEND_SOURCE_KEY = 'mp-neo-dashboard-recommend-source'
const GRID_LAYOUT_STORAGE_KEY = 'mp-neo-dashboard-grid-layout'

type WidgetColSpan = 4 | 6 | 8 | 12

const MIN_WIDGET_HEIGHT = 144
const MAX_WIDGET_HEIGHT = 768
const WIDGET_HEIGHT_STEP = 16

function clampWidgetHeight(px: number, snap = true): number {
  const clamped = Math.max(MIN_WIDGET_HEIGHT, Math.min(MAX_WIDGET_HEIGHT, Math.round(px)))
  if (!snap) return clamped
  return Math.round(clamped / WIDGET_HEIGHT_STEP) * WIDGET_HEIGHT_STEP
}

function isValidHeight(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v) && v >= MIN_WIDGET_HEIGHT && v <= MAX_WIDGET_HEIGHT
}

interface WidgetErrorBoundaryProps {
  widgetTitle: string
  children: React.ReactNode
}

interface WidgetErrorBoundaryState {
  hasError: boolean
  errorMessage: string
}

/**
 * 轻量卡片级错误边界：单个 Bento 卡片遇到脏数据或渲染异常时仅就地降级，
 * 提供卡片级重试按钮，防止冲垮整个仪表板页面。
 */
class WidgetErrorBoundary extends React.Component<WidgetErrorBoundaryProps, WidgetErrorBoundaryState> {
  state: WidgetErrorBoundaryState = { hasError: false, errorMessage: '' }

  static getDerivedStateFromError(error: unknown): WidgetErrorBoundaryState {
    const msg = error instanceof Error && error.message.trim() ? error.message.trim() : '卡片渲染出现意外异常'
    return { hasError: true, errorMessage: msg }
  }

  componentDidCatch(error: unknown) {
    // 仅在开发/诊断控制台输出，不影响其余仪表板卡片渲染
    if (typeof console !== 'undefined' && typeof console.error === 'function') {
      console.error(`[Dashboard WidgetErrorBoundary:${this.props.widgetTitle}]`, error)
    }
  }

  private handleRetry = () => {
    this.setState({ hasError: false, errorMessage: '' })
  }

  render() {
    if (this.state.hasError) {
      return (
        <div
          role="alert"
          className="mp-card h-full min-h-[168px] p-4 flex flex-col items-center justify-center text-center gap-2.5"
        >
          <span className="h-9 w-9 rounded-xl bg-[var(--status-err-soft)] text-[var(--status-err)] inline-flex items-center justify-center">
            <AlertTriangle className="h-4.5 w-4.5" />
          </span>
          <div className="space-y-0.5 max-w-[260px]">
            <div className="text-xs font-semibold text-[var(--fg-primary)]">
              「{this.props.widgetTitle}」渲染异常
            </div>
            <p className="text-xs text-[var(--fg-muted)] break-words line-clamp-2">
              {this.state.errorMessage}
            </p>
          </div>
          <Button size="xs" variant="secondary" onClick={this.handleRetry}>
            <RefreshCw className="h-3 w-3" />
            重试
          </Button>
        </div>
      )
    }
    return this.props.children
  }
}

interface PersistedGridLayout {
  order?: BentoWidgetId[]
  spans?: Partial<Record<BentoWidgetId, WidgetColSpan>>
  heights?: Partial<Record<BentoWidgetId, number>>
  hidden?: BentoWidgetId[]
}

interface LayoutSnapshot {
  order: BentoWidgetId[]
  spans: Partial<Record<BentoWidgetId, WidgetColSpan>>
  heights: Partial<Record<BentoWidgetId, number>>
  visibleIds: BentoWidgetId[]
}

const DEFAULT_WIDGET_SPANS: Partial<Record<BentoWidgetId, WidgetColSpan>> = {
  storage: 4,
  mediaStatistic: 8,
  cloud115: 4,
  neowarp: 8,
  recentImports: 6,
  airingToday: 6,
  scheduler: 8,
  speed: 4,
  mediaRecommend: 8,
  library: 12,
  latest: 12,
  playing: 12,
  weeklyOverview: 4,
  cpu: 4,
  memory: 4,
  network: 4,
  quickActions: 4,
  systemInfo: 4,
}

const DEFAULT_LAYOUT_ORDER: BentoWidgetId[] = [
  'storage',
  'mediaStatistic',
  'cloud115',
  'neowarp',
  'recentImports',
  'airingToday',
  'scheduler',
  'speed',
  'mediaRecommend',
  'library',
  'latest',
  'playing',
  'weeklyOverview',
  'cpu',
  'memory',
  'network',
  'quickActions',
  'systemInfo',
]

const LAYOUT_PRESETS: Array<{
  id: string
  label: string
  visible: BentoWidgetId[]
  spans: Partial<Record<BentoWidgetId, WidgetColSpan>>
}> = [
  {
    id: 'default',
    label: '默认精简',
    visible: ['storage', 'mediaStatistic', 'cloud115', 'neowarp', 'recentImports', 'airingToday'],
    spans: DEFAULT_WIDGET_SPANS,
  },
  {
    id: 'cloud_media',
    label: '云盘影音',
    visible: [
      'cloud115',
      'neowarp',
      'airingToday',
      'recentImports',
      'mediaRecommend',
      'library',
      'latest',
      'playing',
    ],
    spans: {
      ...DEFAULT_WIDGET_SPANS,
      cloud115: 4,
      neowarp: 8,
      airingToday: 6,
      recentImports: 6,
      mediaRecommend: 12,
      library: 12,
      latest: 12,
      playing: 12,
    },
  },
  {
    id: 'ops',
    label: '运维监控',
    visible: [
      'storage',
      'cloud115',
      'systemInfo',
      'cpu',
      'memory',
      'network',
      'speed',
      'scheduler',
      'neowarp',
      'weeklyOverview',
      'quickActions',
    ],
    spans: {
      ...DEFAULT_WIDGET_SPANS,
      storage: 4,
      cloud115: 4,
      systemInfo: 4,
      cpu: 4,
      memory: 4,
      network: 4,
      speed: 4,
      scheduler: 8,
      neowarp: 12,
      weeklyOverview: 8,
      quickActions: 4,
    },
  },
]

const COL_SPAN_OPTIONS: Array<{ value: WidgetColSpan; label: string }> = [
  { value: 4, label: '1/3' },
  { value: 6, label: '1/2' },
  { value: 8, label: '2/3' },
  { value: 12, label: '满宽' },
]

function getColSpanClass(span: WidgetColSpan): string {
  if (span === 4) return 'md:col-span-3 lg:col-span-4'
  if (span === 6) return 'md:col-span-3 lg:col-span-6'
  if (span === 8) return 'md:col-span-6 lg:col-span-8'
  return 'md:col-span-6 lg:col-span-12'
}

function getColSpanLabel(span: WidgetColSpan): string {
  return COL_SPAN_OPTIONS.find(opt => opt.value === span)?.label ?? '1/3'
}

/**
 * 智能 12 列紧凑装箱算法：
 * 1. 按当前可见卡片顺序执行 First-Fit 贪心装箱（优先精确凑满 12 列，其次用 4 列卡填补 8 列空洞，最后尝试任意可塞入卡片）；
 * 2. 对未凑满 12 列的孤立行微调卡片跨度（单张拉满 12 列，两张均分为 6+6 列），确保每行严丝合缝加满 12 列；
 * 3. 不增删任何已启用卡片。
 */
function autoArrangeWidgets(
  visibleIds: BentoWidgetId[],
  currentSpans: Partial<Record<BentoWidgetId, WidgetColSpan>>,
): { order: BentoWidgetId[]; spans: Partial<Record<BentoWidgetId, WidgetColSpan>> } {
  const rows: Array<Array<{ id: BentoWidgetId; span: WidgetColSpan }>> = []
  const pinnedTop = new Set<BentoWidgetId>()

  // 顶行核心概览约定：若「存储空间」与「媒体统计」均可见，自动排版优先将两者配对置顶（4 + 8 = 12 列）
  if (visibleIds.includes('storage') && visibleIds.includes('mediaStatistic')) {
    rows.push([
      { id: 'storage', span: 4 },
      { id: 'mediaStatistic', span: 8 },
    ])
    pinnedTop.add('storage')
    pinnedTop.add('mediaStatistic')
  }

  const remaining = visibleIds
    .filter(id => !pinnedTop.has(id))
    .map(id => ({
      id,
      span: (currentSpans[id] ?? DEFAULT_WIDGET_SPANS[id] ?? 4) as WidgetColSpan,
    }))

  while (remaining.length > 0) {
    const first = remaining.shift()!
    const row = [first]
    let used: number = first.span

    while (used < 12) {
      const left = 12 - used
      // 1. 优先精确填满本行剩余列数
      let matchIdx = remaining.findIndex(item => item.span === left)
      // 2. 剩余 8 列且无 8 列卡时，优先挑选 4 列卡以便后续凑成 4+4+4
      if (matchIdx === -1 && left === 8) {
        matchIdx = remaining.findIndex(item => item.span === 4)
      }
      // 3. 退而求其次，挑选任意能放进剩余空位的卡片
      if (matchIdx === -1) {
        matchIdx = remaining.findIndex(item => item.span <= left)
      }
      if (matchIdx === -1) break
      const [picked] = remaining.splice(matchIdx, 1)
      row.push(picked)
      used += picked.span
    }

    rows.push(row)
  }

  // 防小卡过度拉伸：若存在单张 4 列孤立行，尝试从某张 4+8 行拆出 4 列卡凑成 6+6，并让 8 列大卡自然扩为 12 列
  const loneFourIdx = rows.findIndex(r => r.length === 1 && r[0].span === 4)
  if (loneFourIdx >= 0) {
    const pairIdx = rows.findIndex(
      (r, idx) => idx !== loneFourIdx && r.length === 2 && r.some(item => item.span === 4) && r.some(item => item.span === 8),
    )
    if (pairIdx >= 0) {
      const donorRow = rows[pairIdx]
      const fourItemIdx = donorRow.findIndex(item => item.span === 4)
      const [fourItem] = donorRow.splice(fourItemIdx, 1)
      rows[loneFourIdx].push(fourItem)
    }
  }

  // 对孤立未满行微调 span，确保每一行严格加满 12 列
  for (const row of rows) {
    const sum = row.reduce((acc, item) => acc + item.span, 0)
    if (sum === 12) continue
    if (row.length === 1) {
      row[0].span = 12
    } else if (row.length === 2) {
      row[0].span = 6
      row[1].span = 6
    }
  }

  const nextOrder: BentoWidgetId[] = []
  const nextSpans: Partial<Record<BentoWidgetId, WidgetColSpan>> = { ...currentSpans }
  for (const row of rows) {
    for (const item of row) {
      nextOrder.push(item.id)
      nextSpans[item.id] = item.span
    }
  }
  return { order: nextOrder, spans: nextSpans }
}

function isValidSpan(v: unknown): v is WidgetColSpan {
  return v === 4 || v === 6 || v === 8 || v === 12
}

function loadLocalGridLayout(): PersistedGridLayout | null {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return null
    const raw = window.localStorage.getItem(GRID_LAYOUT_STORAGE_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw) as PersistedGridLayout
    return parsed && typeof parsed === 'object' ? parsed : null
  } catch {
    return null
  }
}

function saveLocalGridLayout(layout: PersistedGridLayout) {
  try {
    if (typeof window !== 'undefined' && typeof window.localStorage?.setItem === 'function') {
      window.localStorage.setItem(GRID_LAYOUT_STORAGE_KEY, JSON.stringify(layout))
    }
  } catch {
    // ignore storage errors
  }
}

function unwrapArray<T>(res: unknown): T[] {
  if (Array.isArray(res)) return res as T[]
  if (res && typeof res === 'object') {
    const obj = res as Record<string, unknown>
    if (Array.isArray(obj.data)) return obj.data as T[]
    if (Array.isArray(obj.items)) return obj.items as T[]
    if (Array.isArray(obj.list)) return obj.list as T[]
  }
  return []
}

/**
 * 一体化所见即所得仪表板：
 * 支持实时拖拽换位、单卡宽度调节（1/3 · 1/2 · 2/3 · 满宽）、一键显隐/恢复卡片与 3 套快捷预设，
 * 并自动持久化至 /user/config/DashboardGridLayout（本地 localStorage 兜底）。
 */
export default function DashboardPage() {
  const queryClient = useQueryClient()
  const isFetchingCount = useIsFetching()
  const isFetching = isFetchingCount > 0
  const [editLayout, setEditLayout] = useState(false)
  const [addCardOpen, setAddCardOpen] = useState(false)
  const [runningJobIds, setRunningJobIds] = useState<Set<string>>(() => new Set())
  const [undoToast, setUndoToast] = useState<{ id: string; message: string; snapshot: LayoutSnapshot } | null>(null)
  const [lastRefreshedAt, setLastRefreshedAt] = useState<number>(() => Date.now())
  const [draggingId, setDraggingId] = useState<BentoWidgetId | null>(null)
  const [dragOverId, setDragOverId] = useState<BentoWidgetId | null>(null)
  const [resizingState, setResizingState] = useState<{ id: BentoWidgetId; height: number } | null>(null)
  const lastLiveSwapRef = useRef<number>(0)
  const cardBodyRefs = useRef<Partial<Record<BentoWidgetId, HTMLDivElement | null>>>({})
  const undoTimerRef = useRef<number | null>(null)

  const [recommendSource, setRecommendSource] = useState<string>(() => {
    try {
      const saved = localStorage.getItem(RECOMMEND_SOURCE_KEY)
      if (saved && DASHBOARD_RECOMMEND_SOURCES.some(s => s.id === saved)) return saved
    } catch {
      // ignore
    }
    return DASHBOARD_RECOMMEND_SOURCES[0].id
  })

  const [cpuHistory, setCpuHistory] = useState<number[]>([0, 0])
  const [memHistory, setMemHistory] = useState<number[]>([0, 0])
  const [netUpHistory, setNetUpHistory] = useState<number[]>([0, 0])
  const [netDownHistory, setNetDownHistory] = useState<number[]>([0, 0])

  const bentoWidgets = useUIStore(s => s.bentoWidgets)
  const toggleBentoWidget = useUIStore(s => s.toggleBentoWidget)
  const setBentoWidgetsVisible = useUIStore(s => s.setBentoWidgetsVisible)
  const resetBentoWidgets = useUIStore(s => s.resetBentoWidgets)
  const openLogModal = useUIStore(s => s.openLogModal)

  // 自定义排序与跨宽状态（本地优先初始化，后台同步 /user/config/DashboardGridLayout）
  // 仅在未自定义布局时采用新的默认顺序与紧凑横幅跨度，已保存布局完全保留
  const [layoutOrder, setLayoutOrder] = useState<BentoWidgetId[]>(() => {
    const saved = loadLocalGridLayout()
    const baseIds = DEFAULT_LAYOUT_ORDER
    if (saved?.order && Array.isArray(saved.order) && saved.order.length > 0) {
      const valid = saved.order.filter(id => baseIds.includes(id))
      for (const id of baseIds) {
        if (!valid.includes(id)) valid.push(id)
      }
      return valid
    }
    return baseIds
  })

  const [layoutSpans, setLayoutSpans] = useState<Partial<Record<BentoWidgetId, WidgetColSpan>>>(() => {
    const saved = loadLocalGridLayout()
    const merged: Partial<Record<BentoWidgetId, WidgetColSpan>> = { ...DEFAULT_WIDGET_SPANS }
    if (saved?.spans && typeof saved.spans === 'object') {
      for (const [k, v] of Object.entries(saved.spans)) {
        if (isValidSpan(v)) merged[k as BentoWidgetId] = v
      }
    }
    return merged
  })

  const [layoutHeights, setLayoutHeights] = useState<Partial<Record<BentoWidgetId, number>>>(() => {
    const saved = loadLocalGridLayout()
    const out: Partial<Record<BentoWidgetId, number>> = {}
    if (saved?.heights && typeof saved.heights === 'object') {
      for (const [k, v] of Object.entries(saved.heights)) {
        if (isValidHeight(v)) out[k as BentoWidgetId] = clampWidgetHeight(v)
      }
    }
    return out
  })

  const saveTimerRef = useRef<number | null>(null)
  const resizeCleanupRef = useRef<(() => void) | null>(null)
  const unmountedRef = useRef(false)

  useEffect(() => {
    unmountedRef.current = false
    return () => {
      unmountedRef.current = true
      resizeCleanupRef.current?.()
      resizeCleanupRef.current = null
      if (undoTimerRef.current) {
        window.clearTimeout(undoTimerRef.current)
        undoTimerRef.current = null
      }
    }
  }, [])

  // 编辑态支持按 Esc 退出（添加卡片浮层打开时交由 Popover 优先消费 Esc）
  useEffect(() => {
    if (!editLayout) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || addCardOpen) return
      setEditLayout(false)
      setAddCardOpen(false)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [editLayout, addCardOpen])

  const persistLayout = useCallback(
    (
      nextOrder: BentoWidgetId[],
      nextSpans: Partial<Record<BentoWidgetId, WidgetColSpan>>,
      nextHeights?: Partial<Record<BentoWidgetId, number>>,
      nextHidden?: BentoWidgetId[],
    ) => {
      if (unmountedRef.current) return
      const hidden =
        nextHidden ??
        useUIStore
          .getState()
          .bentoWidgets.filter(w => !w.visible)
          .map(w => w.id)
      const payload: PersistedGridLayout = {
        order: nextOrder,
        spans: nextSpans,
        heights: nextHeights,
        hidden,
      }
      saveLocalGridLayout(payload)
      if (saveTimerRef.current) window.clearTimeout(saveTimerRef.current)
      saveTimerRef.current = window.setTimeout(() => {
        void api.post('user/config/DashboardGridLayout', payload).catch(err => {
          if (unmountedRef.current) return
          toast.warning(
            '布局云端同步失败，已暂存本地',
            err instanceof Error && err.message.trim() ? err.message.trim() : '稍后刷新或再次调整将重试同步',
          )
        })
      }, 350)
    },
    [],
  )

  useEffect(() => {
    let cancelled = false
    void api
      .get<{ data?: { value?: PersistedGridLayout } }>('user/config/DashboardGridLayout')
      .then(res => {
        if (cancelled) return
        const remote = res?.data?.value
        if (!remote || typeof remote !== 'object') return
        const baseIds = DEFAULT_BENTO_WIDGETS.map(w => w.id)
        if (Array.isArray(remote.order) && remote.order.length > 0) {
          const valid = remote.order.filter(id => baseIds.includes(id))
          for (const id of baseIds) {
            if (!valid.includes(id)) valid.push(id)
          }
          setLayoutOrder(valid)
        }
        if (remote.spans && typeof remote.spans === 'object') {
          const nextSpans: Partial<Record<BentoWidgetId, WidgetColSpan>> = { ...DEFAULT_WIDGET_SPANS }
          for (const [k, v] of Object.entries(remote.spans)) {
            if (isValidSpan(v)) nextSpans[k as BentoWidgetId] = v
          }
          setLayoutSpans(nextSpans)
        }
        if (remote.heights && typeof remote.heights === 'object') {
          const nextHeights: Partial<Record<BentoWidgetId, number>> = {}
          for (const [k, v] of Object.entries(remote.heights)) {
            if (isValidHeight(v)) nextHeights[k as BentoWidgetId] = clampWidgetHeight(v)
          }
          setLayoutHeights(nextHeights)
        }
        if (Array.isArray(remote.hidden)) {
          const hiddenSet = new Set(remote.hidden)
          const current = useUIStore.getState().bentoWidgets
          for (const w of current) {
            const shouldVisible = !hiddenSet.has(w.id)
            if (w.visible !== shouldVisible) {
              useUIStore.getState().toggleBentoWidget(w.id)
            }
          }
        }
        saveLocalGridLayout(remote)
      })
      .catch(() => {
        // 远端无配置时保持本地兜底
      })
    return () => {
      cancelled = true
      if (saveTimerRef.current) window.clearTimeout(saveTimerRef.current)
    }
  }, [])

  const widgetMap = useMemo(() => new Map(bentoWidgets.map(w => [w.id, w])), [bentoWidgets])

  const orderedWidgets = useMemo(() => {
    const out = layoutOrder.map(id => widgetMap.get(id)).filter((w): w is (typeof bentoWidgets)[number] => Boolean(w))
    for (const w of bentoWidgets) {
      if (!out.some(x => x.id === w.id)) out.push(w)
    }
    return out
  }, [layoutOrder, widgetMap, bentoWidgets])

  const visibleWidgets = useMemo(() => orderedWidgets.filter(w => w.visible), [orderedWidgets])
  const hiddenWidgets = useMemo(() => orderedWidgets.filter(w => !w.visible), [orderedWidgets])
  const visibleSet = useMemo(() => new Set(visibleWidgets.map(w => w.id)), [visibleWidgets])

  const reorderWidgets = (sourceId: BentoWidgetId, targetId: BentoWidgetId) => {
    if (sourceId === targetId) return
    const next = [...orderedWidgets.map(w => w.id)]
    const fromIdx = next.indexOf(sourceId)
    const toIdx = next.indexOf(targetId)
    if (fromIdx < 0 || toIdx < 0) return
    const [moved] = next.splice(fromIdx, 1)
    next.splice(toIdx, 0, moved)
    setLayoutOrder(next)
    persistLayout(next, layoutSpans, layoutHeights)
  }

  /** 仅在当前可见卡片间精确前移/后移 1 格，绝不会被中间隐藏卡片吃掉步数 */
  const moveVisibleWidget = (id: BentoWidgetId, delta: -1 | 1) => {
    const visIds = visibleWidgets.map(w => w.id)
    const curVisIdx = visIds.indexOf(id)
    const targetVisIdx = curVisIdx + delta
    if (curVisIdx < 0 || targetVisIdx < 0 || targetVisIdx >= visIds.length) return
    const targetId = visIds[targetVisIdx]
    const allIds = [...orderedWidgets.map(w => w.id)]
    const fromAll = allIds.indexOf(id)
    const toAll = allIds.indexOf(targetId)
    if (fromAll < 0 || toAll < 0) return
    ;[allIds[fromAll], allIds[toAll]] = [allIds[toAll], allIds[fromAll]]
    setLayoutOrder(allIds)
    persistLayout(allIds, layoutSpans, layoutHeights)
  }

  const updateWidgetSpan = (id: BentoWidgetId, span: WidgetColSpan) => {
    const nextSpans = { ...layoutSpans, [id]: span }
    setLayoutSpans(nextSpans)
    persistLayout(
      orderedWidgets.map(w => w.id),
      nextSpans,
      layoutHeights,
    )
  }

  const updateWidgetHeight = useCallback(
    (id: BentoWidgetId, heightPx: number | null) => {
      const next = { ...layoutHeights }
      if (heightPx === null) {
        delete next[id]
      } else {
        next[id] = clampWidgetHeight(heightPx)
      }
      setLayoutHeights(next)
      persistLayout(
        orderedWidgets.map(w => w.id),
        layoutSpans,
        next,
      )
    },
    [layoutHeights, layoutSpans, orderedWidgets, persistLayout],
  )

  const stepWidgetHeight = (id: BentoWidgetId, delta: number) => {
    const currentExplicit = layoutHeights[id]
    const measured = cardBodyRefs.current[id]?.getBoundingClientRect().height
    const base = currentExplicit ?? (measured && measured > 80 ? clampWidgetHeight(measured) : 320)
    updateWidgetHeight(id, clampWidgetHeight(base + delta))
  }

  const startHeightResize = (id: BentoWidgetId, e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    e.stopPropagation()
    resizeCleanupRef.current?.()
    resizeCleanupRef.current = null

    const handleEl = e.currentTarget
    const pointerId = e.pointerId
    try {
      handleEl.setPointerCapture?.(pointerId)
    } catch {
      // 合成事件或不支持 pointer capture 时安全降级为 window 监听
    }
    const startY = e.clientY
    const measured = cardBodyRefs.current[id]?.getBoundingClientRect().height
    const initialH = layoutHeights[id] ?? (measured && measured > 80 ? Math.round(measured) : 320)
    let latestH = clampWidgetHeight(initialH, false)
    setResizingState({ id, height: latestH })

    const onMove = (ev: PointerEvent) => {
      if (unmountedRef.current || ev.pointerId !== pointerId) return
      latestH = clampWidgetHeight(initialH + (ev.clientY - startY), false)
      setResizingState({ id, height: latestH })
    }
    const cleanupListeners = () => {
      window.removeEventListener('pointermove', onMove)
      window.removeEventListener('pointerup', finish)
      window.removeEventListener('pointercancel', finish)
      window.removeEventListener('blur', finish)
      try {
        if (handleEl.hasPointerCapture?.(pointerId)) {
          handleEl.releasePointerCapture(pointerId)
        }
      } catch {
        // ignore
      }
    }
    const finish = () => {
      cleanupListeners()
      if (resizeCleanupRef.current === cleanupListeners) {
        resizeCleanupRef.current = null
      }
      if (unmountedRef.current) return
      const snapped = clampWidgetHeight(latestH, true)
      setResizingState(null)
      updateWidgetHeight(id, snapped)
    }
    resizeCleanupRef.current = cleanupListeners
    window.addEventListener('pointermove', onMove)
    window.addEventListener('pointerup', finish)
    window.addEventListener('pointercancel', finish)
    window.addEventListener('blur', finish)
  }

  const handleToggleVisible = (id: BentoWidgetId, insertPosition?: 'start' | 'end') => {
    const wasVisible = visibleSet.has(id)
    toggleBentoWidget(id)
    let nextOrder = orderedWidgets.map(w => w.id)
    if (!wasVisible && insertPosition) {
      // 新添加的卡片可置顶（立即可见）或放至可见列表末尾
      const otherVis = nextOrder.filter(x => x !== id && visibleSet.has(x))
      const otherHidden = nextOrder.filter(x => x !== id && !visibleSet.has(x))
      nextOrder = insertPosition === 'start' ? [id, ...otherVis, ...otherHidden] : [...otherVis, id, ...otherHidden]
      setLayoutOrder(nextOrder)
      if (otherHidden.length === 0) {
        setAddCardOpen(false)
      }
    }
    const hidden = useUIStore
      .getState()
      .bentoWidgets.filter(w => !w.visible)
      .map(w => w.id)
    persistLayout(nextOrder, layoutSpans, layoutHeights, hidden)
  }

  const captureLayoutSnapshot = useCallback((): LayoutSnapshot => {
    return {
      order: [...orderedWidgets.map(w => w.id)],
      spans: { ...layoutSpans },
      heights: { ...layoutHeights },
      visibleIds: visibleWidgets.map(w => w.id),
    }
  }, [orderedWidgets, layoutSpans, layoutHeights, visibleWidgets])

  const showUndoToast = useCallback((message: string, snapshot: LayoutSnapshot) => {
    if (undoTimerRef.current) window.clearTimeout(undoTimerRef.current)
    setUndoToast({
      id: `${Date.now()}-${Math.random().toString(36).slice(2, 6)}`,
      message,
      snapshot,
    })
    undoTimerRef.current = window.setTimeout(() => {
      setUndoToast(null)
      undoTimerRef.current = null
    }, 6000)
  }, [])

  const handleUndoLayout = useCallback(() => {
    if (!undoToast) return
    const { snapshot } = undoToast
    if (undoTimerRef.current) {
      window.clearTimeout(undoTimerRef.current)
      undoTimerRef.current = null
    }
    setUndoToast(null)
    const allIds = DEFAULT_BENTO_WIDGETS.map(w => w.id)
    const nextHidden = allIds.filter(id => !snapshot.visibleIds.includes(id))
    setBentoWidgetsVisible(snapshot.visibleIds)
    setLayoutOrder(snapshot.order)
    setLayoutSpans(snapshot.spans)
    setLayoutHeights(snapshot.heights)
    persistLayout(snapshot.order, snapshot.spans, snapshot.heights, nextHidden)
    toast.info('已撤销布局更改')
  }, [undoToast, setBentoWidgetsVisible, persistLayout])

  const dismissUndoToast = useCallback(() => {
    if (undoTimerRef.current) {
      window.clearTimeout(undoTimerRef.current)
      undoTimerRef.current = null
    }
    setUndoToast(null)
  }, [])

  const handleAutoArrange = () => {
    if (visibleWidgets.length === 0) return
    const prevSnapshot = captureLayoutSnapshot()
    const { order: arrangedVisible, spans: arrangedSpans } = autoArrangeWidgets(
      visibleWidgets.map(w => w.id),
      layoutSpans,
    )
    const nextOrder: BentoWidgetId[] = [...arrangedVisible, ...hiddenWidgets.map(w => w.id)]
    const nextHeights: Partial<Record<BentoWidgetId, number>> = {}
    setLayoutOrder(nextOrder)
    setLayoutSpans(arrangedSpans)
    setLayoutHeights(nextHeights)
    persistLayout(nextOrder, arrangedSpans, nextHeights)
    showUndoToast('已按 12 列自动整齐排版', prevSnapshot)
  }

  const applyPreset = (presetId: string) => {
    const preset = LAYOUT_PRESETS.find(p => p.id === presetId)
    if (!preset) return
    const prevSnapshot = captureLayoutSnapshot()
    const allIds = DEFAULT_BENTO_WIDGETS.map(w => w.id)
    const nextOrder: BentoWidgetId[] = [
      ...preset.visible,
      ...allIds.filter(id => !preset.visible.includes(id)),
    ]
    const nextSpans: Partial<Record<BentoWidgetId, WidgetColSpan>> = {
      ...DEFAULT_WIDGET_SPANS,
      ...preset.spans,
    }
    const nextHidden = allIds.filter(id => !preset.visible.includes(id))
    setBentoWidgetsVisible(preset.visible)
    setLayoutOrder(nextOrder)
    setLayoutSpans(nextSpans)
    setLayoutHeights({})
    persistLayout(nextOrder, nextSpans, {}, nextHidden)
    showUndoToast(`已套用「${preset.label}」布局`, prevSnapshot)
  }

  const handleResetAllLayout = () => {
    const prevSnapshot = captureLayoutSnapshot()
    resetBentoWidgets()
    const defaultOrder = [...DEFAULT_LAYOUT_ORDER]
    const defaultSpans = { ...DEFAULT_WIDGET_SPANS }
    const defaultHidden = DEFAULT_BENTO_WIDGETS.filter(w => !w.visible).map(w => w.id)
    setLayoutOrder(defaultOrder)
    setLayoutSpans(defaultSpans)
    setLayoutHeights({})
    persistLayout(defaultOrder, defaultSpans, {}, defaultHidden)
    showUndoToast('已恢复默认仪表板布局', prevSnapshot)
  }

  const storageQ = useQuery({
    queryKey: ['dashboard', 'storage'],
    queryFn: () => api.get<StorageStat>('dashboard/storage'),
  })

  const cloud115UsageQ = useQuery({
    queryKey: ['storage', 'usage', 'u115'],
    queryFn: () => api.get<Cloud115AccountInfo>('storage/usage/u115'),
    retry: false,
    staleTime: 60_000,
  })

  const cloudGuardQ = useQuery({
    queryKey: ['cloud', 'guard'],
    queryFn: async () => {
      const res: any = await api.get('cloud/guard')
      return (res?.data || res || null) as (CloudGuardStatus & { tripped?: boolean; reason?: string; cooldown_end?: string }) | null
    },
    refetchInterval: 30_000,
    retry: false,
  })

  const subscribesQ = useQuery({
    queryKey: ['subscribes'],
    queryFn: async () => unwrapArray<SubscribeItem>(await api.get('subscribe/')),
    staleTime: 30_000,
    retry: false,
  })

  const calendarQ = useQuery({
    queryKey: ['subscribe', 'calendar'],
    queryFn: async () => unwrapArray<SubscribeCalendarItem>(await api.get('subscribe/calendar')),
    enabled: visibleSet.has('airingToday'),
    staleTime: 60_000,
    retry: false,
  })

  const activeDownloadsQ = useQuery({
    queryKey: ['dashboard', 'activeDownloads'],
    queryFn: async () => unwrapArray<DownloadingTask>(await api.get('download/', { status: 'active' })),
    refetchInterval: 15_000,
    retry: false,
  })

  const siteStatsQ = useQuery({
    queryKey: ['dashboard', 'siteStats'],
    queryFn: async () => unwrapArray<SiteStatisticItem>(await api.get('site/statistic')),
    staleTime: 60_000,
    retry: false,
  })

  const statQ = useQuery({
    queryKey: ['dashboard', 'statistic'],
    queryFn: () => api.get<MediaStatistic>('dashboard/statistic'),
    enabled: visibleSet.has('mediaStatistic'),
  })

  const recommendQ = useQuery({
    queryKey: ['dashboard', 'recommend', recommendSource],
    queryFn: async () => unwrapArray<MediaItem>(await api.get(recommendSource)),
    enabled: visibleSet.has('mediaRecommend'),
    placeholderData: keepPreviousData,
    staleTime: 5 * 60_000,
    retry: false,
  })

  const recentImportsQ = useQuery({
    queryKey: ['history', 'transfer', 'dashboard'],
    queryFn: async () => {
      const res = await api.get<{ data?: { list?: TransferHistoryItem[] }; list?: TransferHistoryItem[] }>(
        'history/transfer',
        { page: 1, count: 5 },
      )
      return res?.data?.list || res?.list || (Array.isArray(res) ? res : [])
    },
    enabled: visibleSet.has('recentImports'),
  })

  const dlQ = useQuery({
    queryKey: ['dashboard', 'downloader'],
    queryFn: () => api.get<DownloaderInfo>('dashboard/downloader'),
    refetchInterval: 5000,
  })

  const scheduleQ = useQuery({
    queryKey: ['dashboard', 'schedule'],
    queryFn: async () => unwrapArray<DashboardScheduleItem>(await api.get('dashboard/schedule')),
    enabled: visibleSet.has('scheduler'),
    refetchInterval: 15000,
  })

  const warpQ = useQuery({
    queryKey: ['mediaproxy', 'metrics'],
    queryFn: async () => normalizeNeoWarpMetrics(await api.get<RawNeoWarpMetrics>('mediaproxy/metrics')),
    enabled: visibleSet.has('neowarp'),
    refetchInterval: 15000,
  })

  const libraryQ = useQuery({
    queryKey: ['mediaserver', 'library'],
    queryFn: async () => unwrapArray<MediaServerLibraryItem>(await api.get('mediaserver/library')),
    enabled: visibleSet.has('library'),
    retry: false,
  })

  const latestQ = useQuery({
    queryKey: ['mediaserver', 'latest'],
    queryFn: async () => unwrapArray<MediaServerLatestItem>(await api.get('mediaserver/latest')),
    enabled: visibleSet.has('latest'),
    retry: false,
  })

  const playingQ = useQuery({
    queryKey: ['mediaserver', 'playing'],
    queryFn: async () => unwrapArray<MediaServerPlayingItem>(await api.get('mediaserver/playing')),
    enabled: visibleSet.has('playing'),
    refetchInterval: 20000,
    retry: false,
  })

  const weeklyQ = useQuery({
    queryKey: ['dashboard', 'transfer', 7],
    queryFn: async () => {
      const res = await api.get<number[]>('dashboard/transfer', { days: 7 })
      return Array.isArray(res) ? res : []
    },
    enabled: visibleSet.has('weeklyOverview'),
  })

  const cpuQ = useQuery({
    queryKey: ['dashboard', 'cpu'],
    queryFn: () => api.get<number>('dashboard/cpu'),
    enabled: visibleSet.has('cpu'),
    refetchInterval: 4000,
  })

  const memoryQ = useQuery({
    queryKey: ['dashboard', 'memory'],
    queryFn: () => api.get<DashboardMemoryPayload>('dashboard/memory'),
    enabled: visibleSet.has('memory'),
    refetchInterval: 4000,
  })

  const networkQ = useQuery({
    queryKey: ['dashboard', 'network'],
    queryFn: () => api.get<number[]>('dashboard/network'),
    enabled: visibleSet.has('network'),
    refetchInterval: 4000,
  })

  const systemQ = useQuery({
    queryKey: ['dashboard', 'system'],
    queryFn: () => api.get<DashboardSystemPayload>('dashboard/system'),
    enabled: visibleSet.has('systemInfo'),
  })

  // 聚合最新刷新时间（供顶栏低噪展示）
  const latestDataUpdatedAt = Math.max(
    lastRefreshedAt,
    storageQ.dataUpdatedAt,
    cloud115UsageQ.dataUpdatedAt,
    cloudGuardQ.dataUpdatedAt,
    dlQ.dataUpdatedAt,
    statQ.dataUpdatedAt,
    recentImportsQ.dataUpdatedAt,
    warpQ.dataUpdatedAt,
    calendarQ.dataUpdatedAt,
    scheduleQ.dataUpdatedAt,
  )

  const refreshedTimeLabel = useMemo(() => {
    const d = new Date(latestDataUpdatedAt)
    if (Number.isNaN(d.getTime())) return ''
    return d.toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })
  }, [latestDataUpdatedAt])

  // OpsStatusStrip 实时态势聚合
  const activeSubCount = useMemo(
    () => (subscribesQ.data || []).filter(s => s.state === 'R' || s.state === 'N').length,
    [subscribesQ.data],
  )
  const totalSubCount = subscribesQ.data?.length ?? 0
  const activeDownloadCount = activeDownloadsQ.data?.length ?? 0
  const failedSiteCount = useMemo(
    () =>
      (siteStatsQ.data || []).filter(
        s => Boolean(s.circuit_open) || s.lst_state === 0 || (typeof s.consecutive_fails === 'number' && s.consecutive_fails > 0),
      ).length,
    [siteStatsQ.data],
  )
  const cloud115IssueLabel = useMemo(() => {
    const g = cloudGuardQ.data
    if (g?.tripped || g?.state === 'cooldown' || g?.state === 'openapi_cooldown') return '115 冷却中'
    if (g?.state === 'degraded') return '115 通道降级'
    if (cloudGuardQ.isError) return '115 状态异常'
    return null
  }, [cloudGuardQ.data, cloudGuardQ.isError])

  useEffect(() => {
    if (typeof cpuQ.data === 'number' && Number.isFinite(cpuQ.data)) {
      setCpuHistory(prev => [...prev.slice(-29), cpuQ.data!])
    }
  }, [cpuQ.data, cpuQ.dataUpdatedAt])

  useEffect(() => {
    if (memoryQ.data) {
      const val =
        typeof memoryQ.data.memory_usage === 'number' && memoryQ.data.memory_usage > 0
          ? memoryQ.data.memory_usage
          : memoryQ.data.process_sys && memoryQ.data.process_memory
            ? (memoryQ.data.process_memory / memoryQ.data.process_sys) * 100
            : 0
      setMemHistory(prev => [...prev.slice(-29), val])
    }
  }, [memoryQ.data, memoryQ.dataUpdatedAt])

  useEffect(() => {
    if (Array.isArray(networkQ.data) && networkQ.data.length >= 2) {
      setNetUpHistory(prev => [...prev.slice(-29), Number(networkQ.data![0]) || 0])
      setNetDownHistory(prev => [...prev.slice(-29), Number(networkQ.data![1]) || 0])
    }
  }, [networkQ.data, networkQ.dataUpdatedAt])

  const triggerJobMut = useMutation({
    mutationFn: (jobid: string) => api.get<{ success?: boolean; message?: string }>('system/runscheduler', { jobid }),
    onMutate: jobid => {
      setRunningJobIds(prev => {
        const next = new Set(prev)
        next.add(jobid)
        return next
      })
    },
    onSuccess: res => {
      if (res?.success === false) toast.warning(res.message || '触发任务失败')
      else toast.success(res?.message || '后台任务已触发')
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'schedule'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发任务失败'),
    onSettled: (_data, _err, jobid) => {
      setRunningJobIds(prev => {
        if (!prev.has(jobid)) return prev
        const next = new Set(prev)
        next.delete(jobid)
        return next
      })
    },
  })

  const handleTriggerJob = useCallback(
    (jobId: string) => {
      if (runningJobIds.has(jobId)) return
      triggerJobMut.mutate(jobId)
    },
    [runningJobIds, triggerJobMut],
  )

  const handleChangeRecommendSource = (next: string) => {
    setRecommendSource(next)
    try {
      localStorage.setItem(RECOMMEND_SOURCE_KEY, next)
    } catch {
      // ignore
    }
  }

  const openGlobalShortcut = (modal: ActiveShortcutModal) => {
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('mp:open-shortcut', { detail: modal }))
    }
  }

  const refreshAll = () => {
    setLastRefreshedAt(Date.now())
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
    void queryClient.invalidateQueries({ queryKey: ['mediaproxy'] })
    void queryClient.invalidateQueries({ queryKey: ['mediaserver'] })
    void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
    void queryClient.invalidateQueries({ queryKey: ['history', 'transfer', 'dashboard'] })
    void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
    void queryClient.invalidateQueries({ queryKey: ['subscribes'] })
    void queryClient.invalidateQueries({ queryKey: ['subscribe', 'calendar'] })
  }

  const renderWidgetContent = (id: BentoWidgetId, hasCustomHeight: boolean): React.ReactNode => {
    switch (id) {
      case 'storage':
        return (
          <StorageWidget
            storage={storageQ.data}
            cloud115={cloud115UsageQ.data}
            hideCloud115Summary={visibleSet.has('cloud115')}
            loading={storageQ.isLoading}
            error={storageQ.isError ? storageQ.error || true : null}
            retrying={storageQ.isFetching && !storageQ.isLoading}
            onRetry={() => void storageQ.refetch()}
          />
        )
      case 'cloud115':
        return (
          <Cloud115Widget
            account={cloud115UsageQ.data}
            guard={cloudGuardQ.data}
            loading={cloud115UsageQ.isLoading && !cloudGuardQ.data && !cloud115UsageQ.isError}
            error={cloud115UsageQ.isError ? cloud115UsageQ.error || true : null}
            guardError={cloudGuardQ.isError ? cloudGuardQ.error || true : null}
            retrying={(cloud115UsageQ.isFetching || cloudGuardQ.isFetching) && !cloud115UsageQ.isLoading}
            onRetry={() => {
              void cloud115UsageQ.refetch()
              void cloudGuardQ.refetch()
            }}
          />
        )
      case 'mediaStatistic':
        return (
          <MediaStatisticWidget
            stat={statQ.data}
            loading={statQ.isLoading}
            error={statQ.isError ? statQ.error || true : null}
            retrying={statQ.isFetching && !statQ.isLoading}
            onRetry={() => void statQ.refetch()}
          />
        )
      case 'mediaRecommend':
        return (
          <MediaRecommendHeroWidget
            items={recommendQ.data || []}
            loading={recommendQ.isLoading}
            fetching={recommendQ.isFetching && !recommendQ.isLoading}
            error={recommendQ.isError}
            hasCustomHeight={hasCustomHeight}
            sourcePath={recommendSource}
            onChangeSource={handleChangeRecommendSource}
            onRetry={() => void recommendQ.refetch()}
          />
        )
      case 'recentImports':
        return (
          <RecentImportsWidget
            items={recentImportsQ.data || []}
            loading={recentImportsQ.isLoading}
            error={recentImportsQ.isError ? recentImportsQ.error || true : null}
            retrying={recentImportsQ.isFetching && !recentImportsQ.isLoading}
            onRetry={() => void recentImportsQ.refetch()}
          />
        )
      case 'airingToday':
        return (
          <AiringTodayWidget
            calendarItems={calendarQ.data || []}
            subscribes={subscribesQ.data || []}
            loading={calendarQ.isLoading && subscribesQ.isLoading}
            error={calendarQ.isError && subscribesQ.isError ? calendarQ.error || subscribesQ.error || true : null}
            retrying={(calendarQ.isFetching || subscribesQ.isFetching) && !calendarQ.isLoading}
            onRetry={() => {
              void calendarQ.refetch()
              void subscribesQ.refetch()
            }}
          />
        )
      case 'speed':
        return (
          <SpeedWidget
            dl={dlQ.data}
            loading={dlQ.isLoading}
            error={dlQ.isError ? dlQ.error || true : null}
            retrying={dlQ.isFetching && !dlQ.isLoading}
            onRetry={() => void dlQ.refetch()}
          />
        )
      case 'scheduler':
        return (
          <SchedulerWidget
            jobs={scheduleQ.data || []}
            loading={scheduleQ.isLoading}
            runningJobIds={runningJobIds}
            hasCustomHeight={hasCustomHeight}
            onTrigger={handleTriggerJob}
            error={scheduleQ.isError ? scheduleQ.error || true : null}
            retrying={scheduleQ.isFetching && !scheduleQ.isLoading}
            onRetry={() => void scheduleQ.refetch()}
          />
        )
      case 'neowarp':
        return (
          <NeoWarpWidget
            warp={warpQ.data}
            loading={warpQ.isLoading}
            error={warpQ.isError ? warpQ.error || true : null}
            retrying={warpQ.isFetching && !warpQ.isLoading}
            onRetry={() => void warpQ.refetch()}
          />
        )
      case 'library':
        return (
          <MediaServerLibraryWidget
            items={libraryQ.data || []}
            loading={libraryQ.isLoading}
            error={libraryQ.isError ? libraryQ.error || true : null}
            retrying={libraryQ.isFetching && !libraryQ.isLoading}
            onRetry={() => void libraryQ.refetch()}
          />
        )
      case 'latest':
        return (
          <MediaServerLatestWidget
            items={latestQ.data || []}
            loading={latestQ.isLoading}
            error={latestQ.isError ? latestQ.error || true : null}
            retrying={latestQ.isFetching && !latestQ.isLoading}
            onRetry={() => void latestQ.refetch()}
          />
        )
      case 'playing':
        return (
          <PlayingWidget
            items={playingQ.data || []}
            loading={playingQ.isLoading}
            error={playingQ.isError ? playingQ.error || true : null}
            retrying={playingQ.isFetching && !playingQ.isLoading}
            onRetry={() => void playingQ.refetch()}
          />
        )
      case 'weeklyOverview':
        return (
          <WeeklyOverviewWidget
            counts={weeklyQ.data || []}
            loading={weeklyQ.isLoading}
            error={weeklyQ.isError ? weeklyQ.error || true : null}
            retrying={weeklyQ.isFetching && !weeklyQ.isLoading}
            onRetry={() => void weeklyQ.refetch()}
          />
        )
      case 'cpu':
        return (
          <CpuWidget
            history={cpuHistory}
            error={cpuQ.isError ? cpuQ.error || true : null}
            retrying={cpuQ.isFetching && !cpuQ.isLoading}
            onRetry={() => void cpuQ.refetch()}
          />
        )
      case 'memory':
        return (
          <MemoryWidget
            history={memHistory}
            latest={memoryQ.data}
            error={memoryQ.isError ? memoryQ.error || true : null}
            retrying={memoryQ.isFetching && !memoryQ.isLoading}
            onRetry={() => void memoryQ.refetch()}
          />
        )
      case 'network':
        return (
          <NetworkWidget
            upHistory={netUpHistory}
            downHistory={netDownHistory}
            error={networkQ.isError ? networkQ.error || true : null}
            retrying={networkQ.isFetching && !networkQ.isLoading}
            onRetry={() => void networkQ.refetch()}
          />
        )
      case 'quickActions':
        return (
          <QuickActionsWidget
            onOpenLogs={() => openLogModal({ scope: 'all' })}
            onOpenShortcut={openGlobalShortcut}
          />
        )
      case 'systemInfo':
        return (
          <SystemInfoWidget
            sys={systemQ.data}
            loading={systemQ.isLoading}
            error={systemQ.isError ? systemQ.error || true : null}
            retrying={systemQ.isFetching && !systemQ.isLoading}
            onRetry={() => void systemQ.refetch()}
          />
        )
      default:
        return null
    }
  }

  return (
    <div className="space-y-4">
      <PageHeader
        title="仪表板"
        actions={
          <>
            {refreshedTimeLabel && (
              <span
                data-testid="dashboard-last-refreshed"
                className="hidden md:inline-flex items-center text-[11px] text-[var(--fg-muted)] tabular-nums"
              >
                更新于 {refreshedTimeLabel}
              </span>
            )}
            <Button
              variant="ghost"
              size="sm"
              onClick={refreshAll}
              aria-label="刷新仪表板"
              aria-busy={isFetching}
            >
              <RefreshCw className={cn('h-3.5 w-3.5', isFetching && 'animate-spin')} />
              <span className="hidden sm:inline">{isFetching ? '刷新中' : '刷新'}</span>
            </Button>
            <Button
              variant={editLayout ? 'primary' : 'secondary'}
              size="sm"
              onClick={() =>
                setEditLayout(v => {
                  if (v) setAddCardOpen(false)
                  return !v
                })
              }
            >
              {editLayout ? <Check className="h-3.5 w-3.5" /> : <LayoutGrid className="h-3.5 w-3.5" />}
              <span>{editLayout ? '完成编辑' : '自定义'}</span>
            </Button>
          </>
        }
      />

      {/* 首屏顶部固定挂载运行态势带：速率 · 活跃任务 · 异常告警 · 存储水位 */}
      <OpsStatusStrip
        dl={dlQ.data}
        activeSubCount={activeSubCount}
        totalSubCount={totalSubCount}
        activeDownloadCount={activeDownloadCount}
        failedSiteCount={failedSiteCount}
        cloud115IssueLabel={cloud115IssueLabel}
        storage={storageQ.data}
        cloud115={cloud115UsageQ.data}
        loading={subscribesQ.isLoading && activeDownloadsQ.isLoading}
      />

      {/* 布局变更撤销浮动 Toast（支持一键回滚预设 / 自动排版 / 恢复默认） */}
      {undoToast && (
        <div
          role="status"
          aria-live="polite"
          data-testid="dashboard-undo-toast"
          className="fixed bottom-[calc(var(--safe-bottom)+18px)] left-1/2 xl:left-[calc(50%+var(--mp-sidebar-offset,0px)/2)] -translate-x-1/2 z-[var(--z-toast)] mp-anim-toast-in flex items-center gap-2.5 rounded-full pl-3.5 pr-2 py-1.5 bg-[var(--bg-elevated)] border border-[var(--border-strong)] [box-shadow:var(--menu-shadow)] text-[12.5px] max-w-[calc(100vw-24px)]"
        >
          <span className="font-medium text-[var(--fg-primary)] truncate">{undoToast.message}</span>
          <button
            type="button"
            onClick={handleUndoLayout}
            className="mp-touch-target inline-flex items-center gap-1 h-7 px-2.5 rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] hover:bg-[var(--accent-primary)] hover:text-[var(--accent-fg)] text-xs font-semibold transition-colors cursor-pointer shrink-0 focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
          >
            <Undo2 className="h-3 w-3" />
            <span>撤销</span>
          </button>
          <button
            type="button"
            aria-label="关闭撤销提示"
            onClick={dismissUndoToast}
            className="mp-touch-target h-6 w-6 rounded-full inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer shrink-0 focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* 一体化所见即所得编辑工具条 */}
      {editLayout && (
        <div className="mp-card px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2.5 border-[var(--tile-selected-border)]">
          <div className="flex items-center gap-2 flex-wrap">
            <span className="text-xs font-medium text-[var(--fg-secondary)]">布局预设</span>
            <div className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px]">
              {LAYOUT_PRESETS.map(p => (
                <button
                  key={p.id}
                  type="button"
                  onClick={() => applyPreset(p.id)}
                  className="mp-touch-target h-6 px-2.5 rounded-[5px] text-[12px] font-medium text-[var(--fg-secondary)] hover:bg-[var(--mp-tab-active-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                >
                  {p.label}
                </button>
              ))}
            </div>
            <Badge tone="neutral">
              已启用 {visibleWidgets.length} / {orderedWidgets.length}
            </Badge>
            <span className="hidden md:inline text-[11px] text-[var(--fg-muted)]">按 Esc 退出编辑</span>
          </div>
          <div className="flex items-center gap-1.5 flex-wrap">
            {hiddenWidgets.length > 0 ? (
              <Popover open={addCardOpen} onOpenChange={setAddCardOpen}>
                <PopoverTrigger asChild>
                  <Button size="xs" variant="tonal" className="mp-touch-target">
                    <Plus className="h-3 w-3" />
                    <span>添加卡片 ({hiddenWidgets.length})</span>
                  </Button>
                </PopoverTrigger>
                <PopoverContent align="end" className="w-[min(336px,calc(100vw-24px))] sm:w-[388px] p-3 space-y-2.5">
                  <div className="flex items-center justify-between gap-2 pb-1 border-b border-[var(--mp-hairline)]">
                    <span className="text-xs font-semibold text-[var(--fg-primary)]">可添加的卡片</span>
                    <span className="text-[11px] text-[var(--fg-muted)]">点击加入画布顶部</span>
                  </div>
                  <div className="grid grid-cols-2 gap-1.5 max-h-[300px] overflow-y-auto pr-0.5">
                    {hiddenWidgets.map(w => {
                      const recommendedSpan = (layoutSpans[w.id] ?? DEFAULT_WIDGET_SPANS[w.id] ?? 4) as WidgetColSpan
                      return (
                        <button
                          key={w.id}
                          type="button"
                          onClick={() => handleToggleVisible(w.id, 'start')}
                          className="group/add mp-tile mp-touch-target h-10 px-2.5 rounded-[8px] flex items-center justify-between gap-1.5 text-left hover:border-[var(--accent-primary)] transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                        >
                          <div className="min-w-0 flex flex-col">
                            <span className="text-xs font-medium text-[var(--fg-primary)] group-hover/add:text-[var(--accent-text)] truncate">
                              {w.label}
                            </span>
                            <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                              推荐 {getColSpanLabel(recommendedSpan)}
                            </span>
                          </div>
                          <Plus className="h-3.5 w-3.5 text-[var(--fg-muted)] group-hover/add:text-[var(--accent-text)] shrink-0 transition-colors" />
                        </button>
                      )
                    })}
                  </div>
                </PopoverContent>
              </Popover>
            ) : (
              <Button size="xs" variant="ghost" disabled>
                已全部添加
              </Button>
            )}

            <Button
              size="xs"
              variant="secondary"
              disabled={visibleWidgets.length === 0}
              onClick={handleAutoArrange}
              title="清除自定义高度并按 12 列紧凑整齐排版"
              className="mp-touch-target"
            >
              <Wand2 className="h-3 w-3" /> 自动排版
            </Button>

            <Button size="xs" variant="ghost" onClick={handleResetAllLayout} className="mp-touch-target">
              <RotateCcw className="h-3 w-3" /> 恢复默认
            </Button>
          </div>
        </div>
      )}

      {visibleWidgets.length === 0 ? (
        <Surface>
          <EmptyState
            icon={<SlidersHorizontal className="h-6 w-6" />}
            title="仪表板卡片已全部隐藏"
            action={
              <Button variant="secondary" size="sm" onClick={handleResetAllLayout}>
                恢复默认卡片
              </Button>
            }
          />
        </Surface>
      ) : (
        <div className="grid grid-cols-1 md:grid-cols-6 lg:grid-cols-12 gap-4 items-stretch">
          {visibleWidgets.map((w, visIdx) => {
            const span = layoutSpans[w.id] ?? DEFAULT_WIDGET_SPANS[w.id] ?? 4
            const activeResizeH = resizingState?.id === w.id ? resizingState.height : undefined
            const explicitHeight = activeResizeH ?? layoutHeights[w.id]
            const hasCustomHeight = typeof explicitHeight === 'number' && explicitHeight > 0
            const isDragging = draggingId === w.id
            const isDragOver = dragOverId === w.id && draggingId !== null && draggingId !== w.id
            const isResizingThis = resizingState?.id === w.id
            return (
              <div
                key={w.id}
                draggable={editLayout && !resizingState}
                onDragStart={e => {
                  if (!editLayout || resizingState) return
                  setDraggingId(w.id)
                  e.dataTransfer.effectAllowed = 'move'
                  e.dataTransfer.setData('text/plain', w.id)
                }}
                onDragOver={e => {
                  if (!editLayout || !draggingId || draggingId === w.id) return
                  e.preventDefault()
                  e.dataTransfer.dropEffect = 'move'
                  if (dragOverId !== w.id) setDragOverId(w.id)
                  const now = Date.now()
                  if (now - lastLiveSwapRef.current > 140) {
                    lastLiveSwapRef.current = now
                    reorderWidgets(draggingId, w.id)
                  }
                }}
                onDragLeave={() => {
                  if (dragOverId === w.id) setDragOverId(null)
                }}
                onDrop={e => {
                  if (!editLayout) return
                  e.preventDefault()
                  const srcId = (e.dataTransfer.getData('text/plain') as BentoWidgetId) || draggingId
                  if (srcId) reorderWidgets(srcId, w.id)
                  setDraggingId(null)
                  setDragOverId(null)
                }}
                onDragEnd={() => {
                  setDraggingId(null)
                  setDragOverId(null)
                }}
                className={cn(
                  'relative flex flex-col min-w-0 transition-all duration-150',
                  getColSpanClass(span),
                  hasCustomHeight && 'self-start',
                  editLayout &&
                    'rounded-[14px] p-1.5 bg-[var(--surface-recessed)] border border-dashed border-[var(--border-strong)] cursor-grab active:cursor-grabbing',
                  isDragging && 'opacity-45 scale-[0.985]',
                  isDragOver && 'border-solid border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/35',
                  isResizingThis && 'border-solid border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/35 transition-none',
                )}
              >
                {/* 编辑态卡片专属顶部控制栏（不遮挡卡片主体内容） */}
                {editLayout && (
                  <div className="mb-1.5 px-2 min-h-[34px] py-1 rounded-[9px] bg-[var(--bg-elevated)] border border-[var(--border-subtle)] flex items-center justify-between gap-2 shrink-0 select-none">
                    <div className="flex items-center gap-1.5 min-w-0">
                      <GripVertical className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                      <span className="text-[12px] font-semibold text-[var(--fg-primary)] truncate">{w.label}</span>
                    </div>

                    <div className="flex items-center gap-1 shrink-0">
                      {/* 4 档宽度快捷切换（≥24×24px + 触控热区 44px） */}
                      <div className="hidden sm:inline-flex items-center gap-0.5 rounded-[6px] bg-[var(--mp-tab-groove-bg)] p-[2px]">
                        {COL_SPAN_OPTIONS.map(opt => (
                          <button
                            key={opt.value}
                            type="button"
                            onClick={e => {
                              e.stopPropagation()
                              updateWidgetSpan(w.id, opt.value)
                            }}
                            className={cn(
                              'mp-touch-target h-6 min-w-6 px-1.5 rounded-[4px] text-[11px] tabular-nums cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1',
                              span === opt.value
                                ? 'bg-[var(--accent-primary)] text-[var(--accent-fg)] font-semibold'
                                : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                            )}
                          >
                            {opt.label}
                          </button>
                        ))}
                      </div>

                      {/* 可见顺序微调 */}
                      <button
                        type="button"
                        disabled={visIdx === 0}
                        onClick={e => {
                          e.stopPropagation()
                          moveVisibleWidget(w.id, -1)
                        }}
                        aria-label={`前移 ${w.label}`}
                        title="前移"
                        className="mp-touch-target h-6 w-6 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-30 cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                      >
                        <ArrowLeft className="h-3.5 w-3.5" />
                      </button>
                      <button
                        type="button"
                        disabled={visIdx === visibleWidgets.length - 1}
                        onClick={e => {
                          e.stopPropagation()
                          moveVisibleWidget(w.id, 1)
                        }}
                        aria-label={`后移 ${w.label}`}
                        title="后移"
                        className="mp-touch-target h-6 w-6 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-30 cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                      >
                        <ArrowRight className="h-3.5 w-3.5" />
                      </button>

                      {/* 一键隐藏 */}
                      <button
                        type="button"
                        onClick={e => {
                          e.stopPropagation()
                          handleToggleVisible(w.id)
                        }}
                        aria-label={`隐藏 ${w.label}`}
                        title="隐藏此卡片"
                        className="mp-touch-target h-6 w-6 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--status-err-soft)] hover:text-[var(--status-err)] cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                      >
                        <EyeOff className="h-3.5 w-3.5" />
                      </button>
                    </div>
                  </div>
                )}

                <div
                  ref={el => {
                    cardBodyRefs.current[w.id] = el
                  }}
                  style={hasCustomHeight ? { height: `${explicitHeight}px` } : undefined}
                  className={cn(
                    'min-h-0 flex flex-col relative',
                    hasCustomHeight
                      ? 'flex-none overflow-hidden [&>*]:!h-full [&>*]:!min-h-0 [&>*]:!max-h-none'
                      : 'flex-1',
                    editLayout && 'pointer-events-none select-none opacity-92',
                  )}
                >
                  <WidgetErrorBoundary widgetTitle={w.label}>
                    {renderWidgetContent(w.id, hasCustomHeight)}
                  </WidgetErrorBoundary>
                </div>

                {/* 拖拽调高实时像素浮标：挂载在卡片外层容器，避免被内容区 [&>*]:!h-full 规则拉成竖条 */}
                {isResizingThis && (
                  <span
                    data-testid="dashboard-resize-height-badge"
                    className="pointer-events-none absolute right-4 bottom-10 z-[var(--z-dropdown)] inline-flex items-center px-2 py-0.5 rounded-full bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[11px] font-semibold leading-tight tabular-nums shadow"
                  >
                    {explicitHeight}px
                  </span>
                )}

                {/* 编辑态底部高度调节条：桌面端可上下拖拉自由调高 + ±32px 快捷步进 + 一键恢复自动；触屏端自动隐藏防误触 */}
                {editLayout && (
                  <div
                    draggable={false}
                    onDragStart={e => {
                      e.preventDefault()
                      e.stopPropagation()
                    }}
                    onPointerDown={e => startHeightResize(w.id, e)}
                    onDoubleClick={e => {
                      e.stopPropagation()
                      updateWidgetHeight(w.id, null)
                    }}
                    title="按住上下拖拽调节高度，双击恢复自动"
                    className="group/resize [@media(pointer:coarse)]:hidden mt-1.5 min-h-7 py-0.5 px-2 rounded-[7px] hover:bg-[var(--tile-hover-bg)] flex items-center justify-between gap-2 cursor-ns-resize select-none touch-none transition-colors"
                  >
                    <span className="text-[11px] text-[var(--fg-muted)] shrink-0">高度</span>
                    <span
                      aria-hidden="true"
                      className="h-[3px] w-10 rounded-full bg-[var(--border-strong)] group-hover/resize:bg-[var(--accent-primary)] group-hover/resize:w-14 transition-[width,background-color]"
                    />
                    <div
                      className="inline-flex items-center gap-0.5 shrink-0"
                      onPointerDown={e => e.stopPropagation()}
                    >
                      <button
                        type="button"
                        onClick={e => {
                          e.stopPropagation()
                          stepWidgetHeight(w.id, -32)
                        }}
                        aria-label={`降低 ${w.label} 高度`}
                        title="降低高度 (-32px)"
                        className="mp-touch-target h-6 w-6 rounded-[4px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--bg-elevated)] hover:text-[var(--fg-primary)] cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                      >
                        <Minus className="h-3 w-3" />
                      </button>
                      <button
                        type="button"
                        onClick={e => {
                          e.stopPropagation()
                          if (hasCustomHeight) updateWidgetHeight(w.id, null)
                        }}
                        aria-label={hasCustomHeight ? `恢复 ${w.label} 自动高度` : `${w.label} 当前自动高度`}
                        title={hasCustomHeight ? '点击恢复自动高度' : '当前自动高度'}
                        className={cn(
                          'mp-touch-target h-6 min-w-[44px] px-1.5 rounded-[4px] text-[11px] tabular-nums transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1',
                          hasCustomHeight
                            ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] hover:bg-[var(--accent-primary)] hover:text-[var(--accent-fg)] cursor-pointer font-semibold'
                            : 'text-[var(--fg-muted)] cursor-default',
                        )}
                      >
                        {hasCustomHeight ? `${explicitHeight}px` : '自动'}
                      </button>
                      <button
                        type="button"
                        onClick={e => {
                          e.stopPropagation()
                          stepWidgetHeight(w.id, 32)
                        }}
                        aria-label={`增加 ${w.label} 高度`}
                        title="增加高度 (+32px)"
                        className="mp-touch-target h-6 w-6 rounded-[4px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--bg-elevated)] hover:text-[var(--fg-primary)] cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                      >
                        <Plus className="h-3 w-3" />
                      </button>
                    </div>
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
