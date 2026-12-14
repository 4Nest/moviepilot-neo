import React, { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import * as DropdownMenuPrimitive from '@radix-ui/react-dropdown-menu'
import {
  Activity,
  ArrowUpDown,
  Check,
  CheckSquare,
  ChevronDown,
  ClipboardList,
  Edit3,
  ExternalLink,
  Film,
  FolderOpen,
  History,
  Layers,
  LayoutGrid,
  MoreHorizontal,
  Pause,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  ScrollText,
  Search,
  SlidersHorizontal,
  Sparkles,
  Table2,
  Trash2,
  Tv,
  X,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
  DangerConfirmDialog,
  DataTable,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  Popover,
  PopoverContent,
  PopoverTrigger,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
  SegmentedControl,
  Skeleton,
  StatusDot,
  Surface,
  cn,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { MediaItem, SubscribeCalendarItem, SubscribeItem } from '@/lib/api/types'
import { formatEpisodeNumbersRange } from '@/lib/formatEpisodes'
import { useUIStore } from '@/stores/uiStore'
import { SubscribeCard } from './SubscribeCard'
import { SubscribeDecisionDialog } from './SubscribeDecisionDialog'
import { SubscribeFilesDialog } from './SubscribeFilesDialog'
import { SubscribeFormDialog } from './SubscribeFormDialog'
import { SubscribeVersionsDialog } from './SubscribeVersionsDialog'
import {
  extractUserNote,
  getInFlightEpisodes,
  getNextToggleState,
  getSubscribeProgress,
  getSubscribeStateMeta,
  normalizeDecisionHistory,
  type NormalizedDecisionCandidate,
} from './normalizeSubscribe'
import {
  filterAndSortSubscribes,
  formatSeasonBadge,
  resolveSubscribeMediaRoute,
  type SubscribeMediaTypeFilter,
  type SubscribeSortKey,
  type SubscribeStateFilter,
} from './subscribeHelpers'

export interface SubscribePageProps {
  defaultMediaType?: 'movie' | 'tv'
}

interface SubscribeHistoryItem {
  id: number
  name: string
  year?: string
  type?: string
  tmdbid?: number
  season?: number
  poster?: string
  date?: string
  username?: string
  episode_group?: string
  total_episode?: number
}

const STATE_FILTER_OPTIONS: Array<{ value: SubscribeStateFilter; label: string }> = [
  { value: 'all', label: '全部状态' },
  { value: 'R', label: '订阅中' },
  { value: 'H', label: '完结洗版待机' },
  { value: 'S', label: '已暂停' },
  { value: 'P', label: '待定' },
  { value: 'completed', label: '已完成' },
]

const DESKTOP_STATE_SEGMENTS: Array<{ value: SubscribeStateFilter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'R', label: '订阅中' },
  { value: 'H', label: '完结洗版待机' },
  { value: 'S', label: '已暂停' },
]

type SubscribeViewMode = 'card' | 'table'
type BatchActionKind = 'search' | 'enable' | 'pause' | 'delete' | null

const VIEW_MODE_STORAGE_KEY = 'mp_subscribe_view_mode'

function readStoredViewMode(): SubscribeViewMode {
  if (typeof window === 'undefined') return 'card'
  try {
    const raw = window.localStorage.getItem(VIEW_MODE_STORAGE_KEY)
    return raw === 'table' ? 'table' : 'card'
  } catch {
    return 'card'
  }
}

type ExtendedSubscribeSortKey = SubscribeSortKey | 'custom'

const SORT_OPTIONS: Array<{ value: ExtendedSubscribeSortKey; label: string }> = [
  { value: 'custom', label: '自定义顺序' },
  { value: 'last_update', label: '最后更新' },
  { value: 'date', label: '添加时间' },
  { value: 'lack_episode', label: '缺集数优先' },
]

interface ConfirmActionState {
  title: string
  description: string
  impacts: string[]
  confirmLabel: string
  onConfirm: () => void | Promise<void>
}

function parseSubscribeOrderValue(res: unknown): number[] {
  let payload: unknown = res
  if (payload && typeof payload === 'object' && 'data' in payload) {
    const d = (payload as Record<string, unknown>).data
    payload = d && typeof d === 'object' && 'value' in d ? (d as Record<string, unknown>).value : d
  }
  if (!Array.isArray(payload)) return []
  const ids: number[] = []
  const seen = new Set<number>()
  for (const item of payload) {
    const id =
      typeof item === 'number'
        ? item
        : item && typeof item === 'object' && 'id' in item
          ? Number((item as Record<string, unknown>).id)
          : Number(item)
    if (Number.isInteger(id) && id > 0 && !seen.has(id)) {
      seen.add(id)
      ids.push(id)
    }
  }
  return ids
}

interface ApiWriteResult {
  success?: boolean
  message?: string
}

function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

function mapDefaultMediaType(defaultMediaType?: 'movie' | 'tv'): SubscribeMediaTypeFilter {
  if (defaultMediaType === 'movie') return '电影'
  return '电视剧'
}

function useIsMobileViewport(): boolean {
  const [isMobile, setIsMobile] = useState<boolean>(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
    return window.matchMedia('(max-width: 599.98px)').matches
  })

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mql = window.matchMedia('(max-width: 599.98px)')
    const onChange = (e: MediaQueryListEvent) => setIsMobile(e.matches)
    setIsMobile(mql.matches)
    mql.addEventListener?.('change', onChange)
    return () => mql.removeEventListener?.('change', onChange)
  }, [])

  return isMobile
}

export default function SubscribePage({ defaultMediaType }: SubscribePageProps = {}) {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const isMobile = useIsMobileViewport()

  const [mediaTypeFilter, setMediaTypeFilter] = useState<SubscribeMediaTypeFilter>(() =>
    mapDefaultMediaType(defaultMediaType),
  )

  // 路由切换时同步聚焦类型
  useEffect(() => {
    setMediaTypeFilter(mapDefaultMediaType(defaultMediaType))
  }, [defaultMediaType])

  // 兼容旧链接：若仍带 ?tab=calendar，自动重定向至独立「播出日历」页面
  const queryTab = searchParams.get('tab')
  useEffect(() => {
    if (queryTab === 'calendar') {
      navigate('/calendar', { replace: true })
    }
  }, [queryTab, navigate])

  // 筛选、视图与排序（含原生 HTML5 Drag-and-Drop 自定义排序）
  const [searchKeyword, setSearchKeyword] = useState('')
  const [stateFilter, setStateFilter] = useState<SubscribeStateFilter>('all')
  const [sortBy, setSortBy] = useState<ExtendedSubscribeSortKey>('last_update')
  const [viewMode, setViewMode] = useState<SubscribeViewMode>(readStoredViewMode)
  const [filterOpen, setFilterOpen] = useState(false)
  const [sortMode, setSortMode] = useState(false)
  const [customOrderIds, setCustomOrderIds] = useState<number[]>([])
  const [draggingSubId, setDraggingSubId] = useState<number | null>(null)
  const [dragOverSubId, setDragOverSubId] = useState<number | null>(null)
  const desktopSearchRef = useRef<HTMLInputElement | null>(null)

  const handleViewModeChange = (next: SubscribeViewMode) => {
    setViewMode(next)
    if (next === 'table' && sortMode) {
      setSortMode(false)
    }
    try {
      window.localStorage.setItem(VIEW_MODE_STORAGE_KEY, next)
    } catch {
      // 忽略隐私模式或存储受限
    }
  }

  // 批量管理
  const [batchMode, setBatchMode] = useState(false)
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [batchAction, setBatchAction] = useState<BatchActionKind>(null)
  const batchBusy = batchAction !== null

  // 弹窗、应用内确认弹窗与决策追踪抽屉
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)
  const [editAddVersion, setEditAddVersion] = useState(false)
  const [editHighlightVersionId, setEditHighlightVersionId] = useState<string | null>(null)
  const [createOpen, setCreateOpen] = useState(false)
  const [createMedia, setCreateMedia] = useState<MediaItem | undefined>(undefined)
  const [defaultRuleOpen, setDefaultRuleOpen] = useState(false)
  const [versionsSubRef, setVersionsSubRef] = useState<SubscribeItem | null>(null)
  const [filesSubRef, setFilesSubRef] = useState<SubscribeItem | null>(null)
  const [confirmDialog, setConfirmDialog] = useState<ConfirmActionState | null>(null)
  const [confirmBusy, setConfirmBusy] = useState(false)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [historyType, setHistoryType] = useState<'all' | '电影' | '电视剧'>('all')
  const [pendingDeleteHistory, setPendingDeleteHistory] = useState<SubscribeHistoryItem | null>(null)
  const [decisionSubRef, setDecisionSubRef] = useState<SubscribeItem | null>(null)
  const [releasingCandId, setReleasingCandId] = useState<string | null>(null)
  const handledQueryIdRef = useRef<string | null>(null)

  const orderConfigKey = mediaTypeFilter === '电影' ? 'SubscribeMovieOrder' : 'SubscribeTvOrder'

  const orderConfigQuery = useQuery({
    queryKey: ['user', 'config', orderConfigKey],
    queryFn: async () => {
      try {
        const res = await api.get(`user/config/${orderConfigKey}`)
        return parseSubscribeOrderValue(res)
      } catch {
        return []
      }
    },
    staleTime: 60_000,
  })

  useEffect(() => {
    if (!orderConfigQuery.data) return
    setCustomOrderIds(orderConfigQuery.data)
  }, [orderConfigQuery.data])

  const listQuery = useQuery({
    queryKey: ['subscribe', 'list'],
    queryFn: async () => {
      const res = await api.get<SubscribeItem[] | { data?: SubscribeItem[] }>('subscribe/')
      return Array.isArray(res) ? res : res?.data || []
    },
  })

  const calendarQuery = useQuery({
    queryKey: ['subscribe', 'calendar'],
    queryFn: async () => {
      const res = await api.get<SubscribeCalendarItem[] | { data?: SubscribeCalendarItem[] }>('subscribe/calendar')
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: mediaTypeFilter !== '电影',
  })

  const historyQuery = useQuery({
    queryKey: ['subscribe', 'history', historyType],
    queryFn: async () => {
      const res = await api.get<SubscribeHistoryItem[] | { data?: SubscribeHistoryItem[] }>(
        `subscribe/history/${encodeURIComponent(historyType)}`,
        { page: 1, count: 200 },
      )
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: historyOpen,
    placeholderData: keepPreviousData,
  })

  const refreshMut = useMutation({
    mutationFn: () => api.get<ApiWriteResult>('subscribe/refresh'),
    onSuccess: async res => {
      const errMsg = getApiFailureMessage(res, '刷新请求失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已触发全量订阅状态刷新')
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['subscribe', 'list'] }),
        queryClient.invalidateQueries({ queryKey: ['subscribe', 'calendar'] }),
      ])
    },
    onError: err => toast.error(err instanceof Error ? err.message : '刷新请求失败'),
  })

  const toggleStateMut = useMutation({
    mutationFn: (sub: SubscribeItem) => {
      const nextState = getNextToggleState(sub.state)
      return api.put<ApiWriteResult>(`subscribe/status/${sub.id}`, null, {
        params: { state: nextState },
      })
    },
    onSuccess: (res, sub) => {
      const errMsg = getApiFailureMessage(res, '切换订阅状态失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      const nextState = getNextToggleState(sub.state)
      toast.success(nextState === 'S' ? `已暂停订阅：${sub.name}` : `已恢复订阅：${sub.name}`)
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '切换失败'),
  })

  const searchNowMut = useMutation({
    mutationFn: (subId: number) => api.get<ApiWriteResult>(`subscribe/search/${subId}`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '触发搜索失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已触发订阅立即搜索')
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发搜索失败'),
  })

  const forceReSearchMut = useMutation({
    mutationFn: (subId: number) => api.post<ApiWriteResult>(`subscribe/${subId}/force-search`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '强制重新搜索失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已触发强制重新搜索')
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '强制重新搜索失败'),
  })

  const recomputeProgressMut = useMutation({
    mutationFn: (subId: number) => api.post<ApiWriteResult>(`subscribe/${subId}/recompute-progress`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '重算进度失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '订阅进度重算完成')
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重算进度失败'),
  })

  const clearProgressMut = useMutation({
    mutationFn: (subId: number) => api.post<ApiWriteResult>(`subscribe/${subId}/clear-progress`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '清空进度失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已清空订阅进度')
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '清空进度失败'),
  })

  const deleteHistoryMut = useMutation({
    mutationFn: (historyId: number) => api.delete<ApiWriteResult>(`subscribe/history/${historyId}`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '删除订阅历史失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已删除订阅历史记录')
      setPendingDeleteHistory(null)
      void queryClient.invalidateQueries({ queryKey: ['subscribe', 'history'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除订阅历史失败'),
  })

  const deleteMut = useMutation({
    mutationFn: (subId: number) => api.delete<ApiWriteResult>(`subscribe/${subId}`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '删除订阅失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已删除订阅')
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除失败'),
  })

  const forceReleaseMut = useMutation({
    mutationFn: ({ subId, candidate }: { subId: number; candidate: NormalizedDecisionCandidate }) => {
      setReleasingCandId(candidate.candidate_id)
      return api.post<ApiWriteResult>(`subscribe/${subId}/force-release`, {
        candidate_id: candidate.candidate_id,
        title: candidate.title,
        site_name: candidate.site_name,
        enclosure: candidate.enclosure,
      })
    },
    onSuccess: (res, vars) => {
      const errMsg = getApiFailureMessage(res, '强制放行失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(`已强制放行下载：${vars.candidate.title}`)
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '强制放行失败'),
    onSettled: () => setReleasingCandId(null),
  })

  const allSubs = useMemo(() => listQuery.data || [], [listQuery.data])

  // 读取 URL ?id= 参数自动定位并打开对应订阅编辑弹窗
  const queryId = searchParams.get('id')
  useEffect(() => {
    if (!queryId) {
      handledQueryIdRef.current = null
      return
    }
    if (handledQueryIdRef.current === queryId || allSubs.length === 0) return
    const matched = allSubs.find(s => String(s.id) === queryId)
    if (matched) {
      handledQueryIdRef.current = queryId
      setEditingSub(matched)
    }
  }, [queryId, allSubs])

  const closeEditDialog = () => {
    setEditingSub(null)
    setEditAddVersion(false)
    setEditHighlightVersionId(null)
    if (searchParams.has('id')) {
      const next = new URLSearchParams(searchParams)
      next.delete('id')
      setSearchParams(next, { replace: true })
    }
  }

  const openEditWithVersion = (sub: SubscribeItem, versionId?: string, addVersion = false) => {
    setEditAddVersion(addVersion)
    setEditHighlightVersionId(versionId || null)
    setEditingSub(sub)
  }

  const filteredSubs = useMemo(() => {
    const base = filterAndSortSubscribes(allSubs, {
      mediaType: mediaTypeFilter,
      state: stateFilter,
      keyword: searchKeyword,
      sortBy: sortBy === 'custom' ? 'date' : sortBy,
    })
    if (sortBy !== 'custom' && !sortMode) return base
    if (customOrderIds.length === 0) return base
    const idxMap = new Map<number, number>(customOrderIds.map((id, idx) => [id, idx]))
    return [...base].sort((a, b) => {
      const ia = idxMap.get(a.id) ?? Number.MAX_SAFE_INTEGER
      const ib = idxMap.get(b.id) ?? Number.MAX_SAFE_INTEGER
      if (ia !== ib) return ia - ib
      return 0
    })
  }, [allSubs, mediaTypeFilter, stateFilter, searchKeyword, sortBy, sortMode, customOrderIds])

  const persistCustomOrder = async (nextIds: number[], prevIds: number[]) => {
    setCustomOrderIds(nextIds)
    setSortBy('custom')
    try {
      const res = await api.post<ApiWriteResult>(
        `user/config/${orderConfigKey}`,
        nextIds.map(id => ({ id })),
      )
      const errMsg = getApiFailureMessage(res, '保存自定义排序失败')
      if (errMsg) {
        setCustomOrderIds(prevIds)
        toast.error(errMsg)
        return
      }
      toast.success('已保存订阅排序')
    } catch (err) {
      setCustomOrderIds(prevIds)
      toast.error(err instanceof Error ? err.message : '保存自定义排序失败')
    }
  }

  const handleCardDragStart = (e: React.DragEvent, id: number) => {
    setDraggingSubId(id)
    if (e.dataTransfer) {
      e.dataTransfer.effectAllowed = 'move'
      try {
        e.dataTransfer.setData('text/plain', String(id))
      } catch {
        // 忽略测试环境 dataTransfer 限制
      }
    }
  }

  const handleCardDragOver = (e: React.DragEvent, targetId: number) => {
    e.preventDefault()
    if (draggingSubId !== null && draggingSubId !== targetId) {
      setDragOverSubId(targetId)
    }
  }

  const handleCardDrop = (e: React.DragEvent, targetId: number) => {
    e.preventDefault()
    const sourceId = draggingSubId ?? Number(e.dataTransfer?.getData('text/plain'))
    setDraggingSubId(null)
    setDragOverSubId(null)
    if (!sourceId || sourceId === targetId) return

    const currentIds = filteredSubs.map(s => s.id)
    const fromIdx = currentIds.indexOf(sourceId)
    const toIdx = currentIds.indexOf(targetId)
    if (fromIdx < 0 || toIdx < 0) return

    const reordered = [...currentIds]
    const [moved] = reordered.splice(fromIdx, 1)
    reordered.splice(toIdx, 0, moved)

    // 合并未在当前过滤视图中的其他 ID 保持尾部顺序不丢
    const visibleSet = new Set(reordered)
    const rest = customOrderIds.filter(id => !visibleSet.has(id))
    void persistCustomOrder([...reordered, ...rest], customOrderIds)
  }

  const handleCardDragEnd = () => {
    setDraggingSubId(null)
    setDragOverSubId(null)
  }

  const handleMoveSubOrder = (id: number, direction: 'up' | 'down') => {
    const currentIds = filteredSubs.map(s => s.id)
    const fromIdx = currentIds.indexOf(id)
    if (fromIdx < 0) return
    const toIdx = direction === 'up' ? fromIdx - 1 : fromIdx + 1
    if (toIdx < 0 || toIdx >= currentIds.length) return
    const reordered = [...currentIds]
    const [moved] = reordered.splice(fromIdx, 1)
    reordered.splice(toIdx, 0, moved)
    const visibleSet = new Set(reordered)
    const rest = customOrderIds.filter(itemId => !visibleSet.has(itemId))
    void persistCustomOrder([...reordered, ...rest], customOrderIds)
  }

  const calendarBySubId = useMemo(() => {
    const map = new Map<number, SubscribeCalendarItem>()
    for (const entry of calendarQuery.data || []) {
      map.set(entry.subscribe_id, entry)
    }
    return map
  }, [calendarQuery.data])

  // 实时跟踪列表更新后的当前抽屉与版本弹窗订阅对象
  const activeDecisionSub = useMemo(() => {
    if (!decisionSubRef) return null
    return allSubs.find(s => s.id === decisionSubRef.id) || decisionSubRef
  }, [allSubs, decisionSubRef])

  const activeVersionsSub = useMemo(() => {
    if (!versionsSubRef) return null
    return allSubs.find(s => s.id === versionsSubRef.id) || versionsSubRef
  }, [allSubs, versionsSubRef])

  // 按需拉取选中订阅的完整决策明细（列表接口默认裁剪 candidates 数组以缩减 98% 传输载荷）
  const decisionDetailQuery = useQuery({
    queryKey: ['subscribe', 'decisions', activeDecisionSub?.id],
    enabled: Boolean(activeDecisionSub?.id),
    staleTime: 10_000,
    queryFn: async () => {
      if (!activeDecisionSub?.id) return null
      const res = await api.get<{ success?: boolean; data?: SubscribeItem['decision_summary'] }>(
        `/api/v1/subscribe/${activeDecisionSub.id}/decisions`,
      )
      return res?.data ?? null
    },
  })

  const activeDecisionHistory = useMemo(
    () => normalizeDecisionHistory(decisionDetailQuery.data ?? activeDecisionSub?.decision_summary),
    [decisionDetailQuery.data, activeDecisionSub],
  )

  const openDecisionDrawer = (sub: SubscribeItem) => {
    setDecisionSubRef(sub)
  }

  const activeFilterCount =
    (searchKeyword.trim() ? 1 : 0) +
    (stateFilter !== 'all' ? 1 : 0) +
    (sortBy !== 'last_update' ? 1 : 0)

  const toggleSelectSub = (id: number) => {
    setSelectedIds(prev => (prev.includes(id) ? prev.filter(x => x !== id) : [...prev, id]))
  }

  const handleSelectAll = () => {
    if (selectedIds.length === filteredSubs.length && filteredSubs.length > 0) {
      setSelectedIds([])
    } else {
      setSelectedIds(filteredSubs.map(s => s.id))
    }
  }

  const exitBatchMode = () => {
    setBatchMode(false)
    setSelectedIds([])
  }

  const runBatchSearch = async () => {
    if (selectedIds.length === 0 || batchBusy) return
    setBatchAction('search')
    try {
      const settled = await Promise.allSettled(
        selectedIds.map(id => api.get<ApiWriteResult>(`subscribe/search/${id}`)),
      )
      let okCount = 0
      let failCount = 0
      let firstError = ''
      for (const r of settled) {
        if (r.status === 'fulfilled') {
          const errMsg = getApiFailureMessage(r.value, '触发搜索失败')
          if (errMsg) {
            failCount += 1
            firstError ||= errMsg
          } else {
            okCount += 1
          }
        } else {
          failCount += 1
          firstError ||= r.reason instanceof Error ? r.reason.message : '触发搜索失败'
        }
      }
      if (failCount > 0) {
        toast.error(
          okCount > 0
            ? `批量立即搜索部分失败：成功 ${okCount} 项，失败 ${failCount} 项（${firstError}）`
            : firstError || '批量立即搜索失败',
        )
      } else {
        toast.success(`已触发 ${okCount} 项订阅立即搜索`)
      }
      if (okCount > 0) {
        await queryClient.invalidateQueries({ queryKey: ['subscribe'] })
      }
    } finally {
      setBatchAction(null)
    }
  }

  const runBatchStateChange = async (targetState: 'R' | 'S') => {
    if (selectedIds.length === 0 || batchBusy) return
    setBatchAction(targetState === 'R' ? 'enable' : 'pause')
    try {
      const settled = await Promise.allSettled(
        selectedIds.map(id =>
          api.put<ApiWriteResult>(`subscribe/status/${id}`, null, { params: { state: targetState } }),
        ),
      )
      let okCount = 0
      let failCount = 0
      let firstError = ''
      for (const r of settled) {
        if (r.status === 'fulfilled') {
          const errMsg = getApiFailureMessage(r.value, '操作失败')
          if (errMsg) {
            failCount += 1
            firstError ||= errMsg
          } else {
            okCount += 1
          }
        } else {
          failCount += 1
          firstError ||= r.reason instanceof Error ? r.reason.message : '操作失败'
        }
      }
      const actionLabel = targetState === 'R' ? '启用' : '暂停'
      if (failCount > 0) {
        toast.error(
          okCount > 0
            ? `批量${actionLabel}部分失败：成功 ${okCount} 项，失败 ${failCount} 项（${firstError}）`
            : firstError || `批量${actionLabel}失败`,
        )
      } else {
        toast.success(`已批量${actionLabel} ${okCount} 项订阅`)
      }
      if (okCount > 0) {
        await queryClient.invalidateQueries({ queryKey: ['subscribe'] })
        if (failCount === 0) setSelectedIds([])
      }
    } finally {
      setBatchAction(null)
    }
  }

  const executeBatchDelete = async () => {
    if (selectedIds.length === 0 || batchBusy) return
    setBatchAction('delete')
    try {
      const settled = await Promise.allSettled(selectedIds.map(id => api.delete<ApiWriteResult>(`subscribe/${id}`)))
      let okCount = 0
      let failCount = 0
      let firstError = ''
      for (const r of settled) {
        if (r.status === 'fulfilled') {
          const errMsg = getApiFailureMessage(r.value, '删除失败')
          if (errMsg) {
            failCount += 1
            firstError ||= errMsg
          } else {
            okCount += 1
          }
        } else {
          failCount += 1
          firstError ||= r.reason instanceof Error ? r.reason.message : '删除失败'
        }
      }
      if (failCount > 0) {
        toast.error(
          okCount > 0
            ? `批量删除部分失败：成功 ${okCount} 项，失败 ${failCount} 项（${firstError}）`
            : firstError || '批量删除失败',
        )
      } else {
        toast.success(`已批量删除 ${okCount} 项订阅`)
      }
      if (okCount > 0) {
        await queryClient.invalidateQueries({ queryKey: ['subscribe'] })
        if (failCount === 0) exitBatchMode()
      }
    } finally {
      setBatchAction(null)
    }
  }

  const runBatchDelete = () => {
    if (selectedIds.length === 0 || batchBusy) return
    const count = selectedIds.length
    setConfirmDialog({
      title: `批量取消已选的 ${count} 项订阅？`,
      description: '取消后将停止所选影视的自动搜种与追更监控，且无法批量撤销。',
      impacts: [`将从订阅列表中移除已选的 ${count} 条订阅记录`, '不会删除媒体库已有文件与下载器历史任务'],
      confirmLabel: `取消订阅 (${count})`,
      onConfirm: executeBatchDelete,
    })
  }

  const handleRecomputeProgress = (sub: SubscribeItem) => {
    recomputeProgressMut.mutate(sub.id)
  }

  const handleClearProgress = (sub: SubscribeItem) => {
    setConfirmDialog({
      title: `清空「${sub.name}」的订阅进度？`,
      description: '将重置已完成集记录与缺集计数，系统将在下轮巡检时重新评估缺集。',
      impacts: ['清空该订阅的已完成集记录与进度计数', '不会删除媒体库已有文件与下载器历史任务'],
      confirmLabel: '清空订阅进度',
      onConfirm: async () => {
        await clearProgressMut.mutateAsync(sub.id)
      },
    })
  }

  const handleDeleteSub = (sub: SubscribeItem) => {
    setConfirmDialog({
      title: `取消订阅「${sub.name}」？`,
      description: '取消后将停止该影视的自动搜种与追更监控。',
      impacts: ['从订阅列表中永久移除该订阅记录', '不会删除媒体库已有文件'],
      confirmLabel: '取消订阅',
      onConfirm: async () => {
        await deleteMut.mutateAsync(sub.id)
      },
    })
  }

  const handleExecuteConfirm = async () => {
    if (!confirmDialog || confirmBusy) return
    setConfirmBusy(true)
    try {
      await confirmDialog.onConfirm()
      setConfirmDialog(null)
    } catch {
      // mutation onError 已处理 toast，保持弹窗或安全收尾
    } finally {
      setConfirmBusy(false)
    }
  }

  // 全局 `/` 快捷键聚焦桌面外置搜索框
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey) return
      if (createOpen || editingSub || defaultRuleOpen || historyOpen || activeDecisionSub || confirmDialog) return
      const target = e.target as HTMLElement | null
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable)
      ) {
        return
      }
      const inputEl = desktopSearchRef.current
      if (!inputEl || inputEl.offsetParent === null) return
      e.preventDefault()
      inputEl.focus()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [createOpen, editingSub, defaultRuleOpen, historyOpen, activeDecisionSub, confirmDialog])

  const mediaTypeCounts = useMemo(() => {
    let movie = 0
    let tv = 0
    for (const s of allSubs) {
      const t = String(s.type || '').trim().toLowerCase()
      if (t === '电影' || t === 'movie') movie += 1
      else tv += 1
    }
    return { all: allSubs.length, movie, tv }
  }, [allSubs])

  const isMovieView = mediaTypeFilter === '电影'
  const currentTypeTitle = isMovieView ? '电影订阅' : '剧集订阅'
  const currentTypeCount = isMovieView ? mediaTypeCounts.movie : mediaTypeCounts.tv

  const handleSwitchMediaType = (next: '电影' | '电视剧') => {
    setMediaTypeFilter(next)
    navigate(next === '电影' ? '/subscribe/movie' : '/subscribe/tv', { replace: true })
  }

  const activeDecisionInFlight = activeDecisionSub ? getInFlightEpisodes(activeDecisionSub) : []
  const activeDecisionInFlightLabel = formatEpisodeNumbersRange(activeDecisionInFlight).short

  const activeStateLabel = useMemo(
    () => STATE_FILTER_OPTIONS.find(opt => opt.value === stateFilter)?.label || '',
    [stateFilter],
  )
  const hasActiveChips = Boolean(searchKeyword.trim() || stateFilter !== 'all')

  const resetAllFilters = () => {
    setSearchKeyword('')
    setStateFilter('all')
    setSortBy('last_update')
  }

  const allSelected = filteredSubs.length > 0 && selectedIds.length === filteredSubs.length

  const tableColumns = useMemo<ColumnDef<SubscribeItem, unknown>[]>(() => {
    const cols: ColumnDef<SubscribeItem, unknown>[] = []

    if (batchMode) {
      cols.push({
        id: 'select',
        enableSorting: false,
        header: () => (
          <div onClick={e => e.stopPropagation()} className="flex items-center">
            <Checkbox
              checked={allSelected}
              onCheckedChange={() => handleSelectAll()}
              aria-label={allSelected ? '取消全选当前列表' : '全选当前列表'}
            />
          </div>
        ),
        cell: ({ row }) => {
          const sub = row.original
          const checked = selectedIds.includes(sub.id)
          return (
            <div onClick={e => e.stopPropagation()} className="flex items-center">
              <Checkbox
                checked={checked}
                onCheckedChange={() => toggleSelectSub(sub.id)}
                aria-label={`选择 ${sub.name}`}
              />
            </div>
          )
        },
      })
    }

    cols.push(
      {
        accessorKey: 'name',
        header: '片名 / 季',
        cell: ({ row }) => {
          const sub = row.original
          const seasonBadge = formatSeasonBadge(sub.season, sub.type)
          const userNote = extractUserNote(sub)
          const thumbSrc = sub.poster || sub.backdrop || ''
          return (
            <div className="flex items-center gap-2.5 min-w-[200px] max-w-[340px]">
              {thumbSrc ? (
                <img
                  src={thumbSrc}
                  alt={sub.name}
                  loading="lazy"
                  className="w-8 h-12 rounded-[5px] object-cover shrink-0 border border-[var(--border-hairline)] bg-[var(--tile-bg)] mp-privacy-media"
                />
              ) : (
                <div className="w-8 h-12 rounded-[5px] shrink-0 bg-[var(--tile-bg)] border border-[var(--border-subtle)] flex items-center justify-center text-[var(--fg-muted)]">
                  {sub.type === '电影' ? <Film className="h-3.5 w-3.5" /> : <Tv className="h-3.5 w-3.5" />}
                </div>
              )}
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="flex items-center gap-1.5 min-w-0">
                  <span className="font-semibold text-[13px] text-[var(--fg-primary)] truncate" title={sub.name}>
                    {sub.name}
                  </span>
                  {seasonBadge && (
                    <Badge tone="accent" className="shrink-0">
                      {seasonBadge}
                    </Badge>
                  )}
                  {sub.year && (
                    <span className="text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">{sub.year}</span>
                  )}
                </div>
                {(userNote || sub.username) && (
                  <div className="flex items-center gap-2 text-[11px] text-[var(--fg-muted)] min-w-0">
                    {sub.username && (
                      <span className="shrink-0 truncate max-w-[96px] mp-privacy" title={`订阅用户：${sub.username}`}>
                        {sub.username}
                      </span>
                    )}
                    {userNote && (
                      <span className="truncate mp-privacy" title={userNote}>
                        备注：{userNote}
                      </span>
                    )}
                  </div>
                )}
              </div>
            </div>
          )
        },
      },
      {
        accessorKey: 'state',
        header: '状态',
        cell: ({ row }) => {
          const stateMeta = getSubscribeStateMeta(row.original.state)
          return (
            <div className="inline-flex items-center gap-1.5 whitespace-nowrap">
              <StatusDot status={stateMeta.dot} pulse={stateMeta.pulse} />
              <span className="text-xs font-medium text-[var(--fg-primary)]">{stateMeta.label}</span>
            </div>
          )
        },
      },
      {
        id: 'progress',
        header: '进度 / 在途',
        accessorFn: row => getSubscribeProgress(row).percent,
        cell: ({ row }) => {
          const sub = row.original
          const progress = getSubscribeProgress(sub)
          const safeTotal = Math.max(progress.total, progress.completed)
          const inFlightRange = formatEpisodeNumbersRange(getInFlightEpisodes(sub))
          const enabledVersions = (sub.version_rules || []).filter(v => v && v.enabled !== false)
          const showMultiVersion = enabledVersions.length > 1
          const completedVersionCount = showMultiVersion
            ? enabledVersions.filter((vr, idx) => {
                const vid = vr.version_id || vr.id || `v-${idx}`
                const vp = sub.version_progress?.[vid]
                return Boolean(vp?.completed || (vp?.lack_episode !== undefined && vp.lack_episode === 0))
              }).length
            : 0

          return (
            <div className="space-y-1 min-w-[116px]">
              <div className="flex items-center gap-1.5 flex-wrap">
                {sub.type !== '电影' && (safeTotal > 0 || progress.completed > 0) ? (
                  <span className="text-xs font-semibold tabular-nums whitespace-nowrap text-[var(--fg-primary)]">
                    {progress.completed} / {safeTotal || '?'}
                  </span>
                ) : (
                  <span className="text-xs text-[var(--fg-muted)] whitespace-nowrap">
                    {sub.type === '电影' ? '单部电影' : '待统计'}
                  </span>
                )}
                {inFlightRange.short && (
                  <Badge tone="info" title={`在途 ${inFlightRange.full}`}>
                    在途 {inFlightRange.short}
                  </Badge>
                )}
                {showMultiVersion && (
                  <button
                    type="button"
                    onClick={e => {
                      e.stopPropagation()
                      setVersionsSubRef(sub)
                    }}
                    title={`已启用 ${enabledVersions.length} 个版本，已完成 ${completedVersionCount} 个（点击管理多版本）`}
                    className="inline-flex items-center gap-0.5 h-[18px] px-1.5 rounded-[4px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[11px] font-semibold text-[var(--fg-primary)] tabular-nums whitespace-nowrap cursor-pointer transition-colors"
                  >
                    <Layers className="h-2.5 w-2.5 text-[var(--fg-muted)]" />
                    {completedVersionCount} / {enabledVersions.length}
                  </button>
                )}
              </div>
              {sub.type !== '电影' && safeTotal > 0 && (
                <div
                  role="progressbar"
                  aria-valuenow={Math.round(progress.percent)}
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-label={`${sub.name} 进度 ${Math.round(progress.percent)}%`}
                  className="h-1 w-24 rounded-full bg-[var(--tile-hover-bg)] overflow-hidden"
                >
                  <div
                    className="h-full rounded-full bg-[var(--status-ok)] transition-[width] duration-300"
                    style={{ width: `${Math.min(100, Math.max(0, Math.round(progress.percent)))}%` }}
                  />
                </div>
              )}
            </div>
          )
        },
      },
      {
        id: 'filter_groups',
        header: '过滤规则组',
        accessorFn: row => (row.filter_groups || []).join(','),
        cell: ({ row }) => {
          const groups = Array.isArray(row.original.filter_groups)
            ? row.original.filter_groups.map(g => (typeof g === 'string' ? g.trim() : '')).filter(Boolean)
            : []
          if (groups.length === 0) {
            return <span className="text-xs text-[var(--fg-muted)] whitespace-nowrap">默认规则</span>
          }
          return (
            <Badge
              tone="neutral"
              title={`过滤规则组：${groups.join('、')}`}
              className="max-w-[160px] truncate mp-privacy"
            >
              {groups[0]}
              {groups.length > 1 ? ` +${groups.length - 1}` : ''}
            </Badge>
          )
        },
      },
      {
        id: 'best_version',
        header: '洗版',
        accessorFn: row => (row.best_version ? (row.best_version_full ? 2 : 1) : 0),
        cell: ({ row }) => {
          const sub = row.original
          if (!sub.best_version) {
            return <span className="text-xs text-[var(--fg-muted)]">—</span>
          }
          const label = sub.type === '电影' ? '洗版' : sub.best_version_full ? '整季洗版' : '分集洗版'
          return (
            <Badge tone={sub.best_version_full ? 'warn' : 'accent'} className="whitespace-nowrap">
              <Sparkles className="h-3 w-3" />
              {label}
            </Badge>
          )
        },
      },
      {
        accessorKey: 'last_update',
        header: '最近更新',
        cell: ({ row }) => (
          <span className="text-xs text-[var(--fg-secondary)] tabular-nums whitespace-nowrap">
            {row.original.last_update ? formatRelativeTime(row.original.last_update) : '—'}
          </span>
        ),
      },
      {
        id: 'actions',
        header: '快捷操作',
        enableSorting: false,
        cell: ({ row }) => {
          const sub = row.original
          const stateMeta = getSubscribeStateMeta(sub.state)
          const history = normalizeDecisionHistory(sub.decision_summary)
          const roundsCount = history.rounds.length
          const traceId = sub.last_error_trace_id || history.latest?.trace_id
          const enabledVersions = (sub.version_rules || []).filter(v => v && v.enabled !== false)
          const mediaDetailRoute = resolveSubscribeMediaRoute(sub)

          return (
            <div className="flex items-center gap-1 shrink-0" onClick={e => e.stopPropagation()}>
              <Button
                variant="ghost"
                size="icon-sm"
                title="编辑订阅"
                aria-label={`编辑 ${sub.name}`}
                onClick={() => openEditWithVersion(sub)}
              >
                <Edit3 className="h-3.5 w-3.5" />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                title="立即搜索（仅搜缺集）"
                aria-label={`立即搜索 ${sub.name}`}
                onClick={() => searchNowMut.mutate(sub.id)}
              >
                <Search className="h-3.5 w-3.5" />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                title={roundsCount > 0 ? `查看决策追踪卡 (${roundsCount})` : '查看决策追踪卡'}
                aria-label={`查看 ${sub.name} 决策追踪卡`}
                onClick={() => openDecisionDrawer(sub)}
                className={roundsCount > 0 ? 'text-[var(--tone-violet)]' : undefined}
              >
                <Activity className="h-3.5 w-3.5" />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                title={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
                aria-label={`${stateMeta.isPaused ? '恢复' : '暂停'} ${sub.name}`}
                onClick={() => toggleStateMut.mutate(sub)}
              >
                {stateMeta.isPaused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
              </Button>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    title="更多操作"
                    aria-label={`${sub.name} 更多操作`}
                  >
                    <MoreHorizontal className="h-3.5 w-3.5" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" className="min-w-48">
                  <DropdownMenuPrimitive.Label className="px-2.5 pt-1.5 pb-1 text-[11px] font-medium text-[var(--fg-muted)] select-none">
                    搜索
                  </DropdownMenuPrimitive.Label>
                  <DropdownMenuItem onSelect={() => searchNowMut.mutate(sub.id)}>
                    <Search className="h-3.5 w-3.5" />
                    仅搜索缺集
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => forceReSearchMut.mutate(sub.id)}>
                    <Zap className="h-3.5 w-3.5" />
                    强制重新搜索
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuPrimitive.Label className="px-2.5 pt-1.5 pb-1 text-[11px] font-medium text-[var(--fg-muted)] select-none">
                    追踪与详情
                  </DropdownMenuPrimitive.Label>
                  <DropdownMenuItem onSelect={() => openDecisionDrawer(sub)}>
                    <Activity className="h-3.5 w-3.5" />
                    决策追踪卡{roundsCount > 0 ? ` (${roundsCount})` : ''}
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => setFilesSubRef(sub)}>
                    <FolderOpen className="h-3.5 w-3.5" />
                    订阅文件
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => setVersionsSubRef(sub)}>
                    <Layers className="h-3.5 w-3.5" />
                    多版本管理{enabledVersions.length > 0 ? ` (${enabledVersions.length})` : ''}
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => openEditWithVersion(sub, undefined, true)}>
                    <Plus className="h-3.5 w-3.5" />
                    新增版本
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => navigate(mediaDetailRoute)}>
                    <ExternalLink className="h-3.5 w-3.5" />
                    查看媒体详情
                  </DropdownMenuItem>
                  {traceId && (
                    <DropdownMenuItem onSelect={() => openLogModal({ scope: 'subscribe', traceId })}>
                      <ScrollText className="h-3.5 w-3.5" />
                      查看追踪日志
                    </DropdownMenuItem>
                  )}
                  <DropdownMenuSeparator />
                  <DropdownMenuPrimitive.Label className="px-2.5 pt-1.5 pb-1 text-[11px] font-medium text-[var(--fg-muted)] select-none">
                    维护
                  </DropdownMenuPrimitive.Label>
                  <DropdownMenuItem onSelect={() => handleRecomputeProgress(sub)}>
                    <RefreshCw className="h-3.5 w-3.5" />
                    重算进度
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => handleClearProgress(sub)}>
                    <RotateCcw className="h-3.5 w-3.5" />
                    清空进度
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem danger onSelect={() => handleDeleteSub(sub)}>
                    <Trash2 className="h-3.5 w-3.5" />
                    取消订阅
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          )
        },
      },
    )

    return cols
  }, [batchMode, allSelected, selectedIds, filteredSubs, navigate, openLogModal])

  return (
    <div className="space-y-4">
      {/* 精简独立页头：全断点共用单一语义 <h1>（桌面端 >=xl 静态展示，移动/平板端 <xl 叠加轻量下拉切换电影 / 剧集） */}
      <div className="flex items-center justify-between gap-2.5 min-w-0">
        <div className="flex items-center min-w-0">
          <DropdownMenu>
            <div className="relative inline-flex items-center gap-2 min-w-0 h-9 pl-1.5 pr-2.5 xl:h-auto xl:px-0 rounded-[10px] xl:rounded-none hover:bg-[var(--tile-bg)] xl:hover:bg-transparent transition-colors">
              <span className="h-7 w-7 xl:h-8 xl:w-8 rounded-[8px] xl:rounded-[9px] bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                {isMovieView ? (
                  <Film className="h-3.5 w-3.5 xl:h-4 xl:w-4" />
                ) : (
                  <Tv className="h-3.5 w-3.5 xl:h-4 xl:w-4" />
                )}
              </span>
              <h1 className="text-[17px] xl:text-[19px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] leading-6 truncate">
                {currentTypeTitle}
              </h1>
              <span className="px-1.5 xl:px-2 h-[19px] xl:h-[20px] rounded-md bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums inline-flex items-center justify-center shrink-0">
                {currentTypeCount}
              </span>
              <ChevronDown
                aria-hidden="true"
                className="xl:hidden h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0"
              />
              <DropdownMenuTrigger asChild>
                <button
                  type="button"
                  aria-label="切换订阅类型"
                  className="xl:hidden absolute inset-0 rounded-[10px] cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))]"
                />
              </DropdownMenuTrigger>
            </div>
            <DropdownMenuContent align="start" className="min-w-[172px]">
              <DropdownMenuItem
                onSelect={() => handleSwitchMediaType('电影')}
                className="justify-between"
              >
                <span className="inline-flex items-center gap-2">
                  <Film className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <span>电影订阅</span>
                </span>
                <span className="inline-flex items-center gap-1.5 text-[11px] tabular-nums text-[var(--fg-muted)]">
                  <span>{mediaTypeCounts.movie}</span>
                  {isMovieView && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                </span>
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => handleSwitchMediaType('电视剧')}
                className="justify-between"
              >
                <span className="inline-flex items-center gap-2">
                  <Tv className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <span>剧集订阅</span>
                </span>
                <span className="inline-flex items-center gap-1.5 text-[11px] tabular-nums text-[var(--fg-muted)]">
                  <span>{mediaTypeCounts.tv}</span>
                  {!isMovieView && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                </span>
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>

        <div className="inline-flex items-center gap-1.5 shrink-0">
          {/* 筛选与排序 Popover（供窄屏与综合排序/筛选使用） */}
          <Popover open={filterOpen} onOpenChange={setFilterOpen}>
            <PopoverTrigger asChild>
              <Button
                variant={activeFilterCount > 0 ? 'tonal' : 'secondary'}
                size="sm"
                title="筛选与排序"
              >
                <SlidersHorizontal className="h-3.5 w-3.5" />
                <span className="hidden md:inline">筛选</span>
                {activeFilterCount > 0 && (
                  <span className="h-4 min-w-4 px-1 rounded bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[11px] font-semibold inline-flex items-center justify-center tabular-nums">
                    {activeFilterCount}
                  </span>
                )}
              </Button>
            </PopoverTrigger>
            <PopoverContent align="end" className="w-[272px] p-3 space-y-3">
              {/* 搜索框 */}
              <SearchInput
                size="sm"
                value={searchKeyword}
                onValueChange={setSearchKeyword}
                aria-label="筛选订阅片名、备注或规则组"
                placeholder="搜索片名 / 备注 / 规则组..."
              />

              {/* 订阅状态单选 */}
              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-[var(--fg-muted)]">订阅状态</div>
                <div className="grid grid-cols-2 gap-1">
                  {STATE_FILTER_OPTIONS.map(opt => (
                    <button
                      key={opt.value}
                      type="button"
                      onClick={() => setStateFilter(opt.value)}
                      className={cn(
                        'mp-tile h-7 px-2 rounded-[7px] text-xs flex items-center justify-between cursor-pointer',
                        stateFilter === opt.value && 'is-selected text-[var(--accent-text)] font-medium',
                      )}
                    >
                      <span className="truncate">{opt.label}</span>
                      {stateFilter === opt.value && <Check className="h-3 w-3 shrink-0" />}
                    </button>
                  ))}
                </div>
              </div>

              {/* 排序方式 */}
              <div className="space-y-1.5 pt-2 border-t border-[var(--border-subtle)]">
                <div className="text-[11px] font-medium text-[var(--fg-muted)]">排序方式</div>
                <div className="space-y-1">
                  {SORT_OPTIONS.map(opt => (
                    <button
                      key={opt.value}
                      type="button"
                      onClick={() => setSortBy(opt.value)}
                      className={cn(
                        'mp-tile w-full h-7 px-2.5 rounded-[7px] text-xs flex items-center justify-between cursor-pointer',
                        sortBy === opt.value && 'is-selected text-[var(--accent-text)] font-medium',
                      )}
                    >
                      <span>{opt.label}</span>
                      {sortBy === opt.value && <Check className="h-3 w-3 shrink-0" />}
                    </button>
                  ))}
                </div>
              </div>

              {activeFilterCount > 0 && (
                <div className="pt-2 border-t border-[var(--border-subtle)] flex justify-end">
                  <Button variant="ghost" size="xs" onClick={resetAllFilters}>
                    重置筛选
                  </Button>
                </div>
              )}
            </PopoverContent>
          </Popover>

          {/* 更多操作菜单（收敛：默认规则 / 订阅历史 / 刷新 / 排序 / 批量管理） */}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant={sortMode || batchMode ? 'tonal' : 'secondary'}
                size="sm"
                aria-label="订阅工具菜单"
                title="更多操作"
              >
                <MoreHorizontal className="h-3.5 w-3.5" />
                <span className="hidden sm:inline">更多</span>
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => refreshMut.mutate()} disabled={refreshMut.isPending}>
                <RefreshCw className={cn('h-3.5 w-3.5', refreshMut.isPending && 'animate-spin')} />
                刷新订阅
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setDefaultRuleOpen(true)}>
                <ClipboardList className="h-3.5 w-3.5" />
                默认订阅规则
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setHistoryOpen(true)}>
                <History className="h-3.5 w-3.5" />
                订阅历史
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                onSelect={() => {
                  const next = !sortMode
                  if (next) {
                    if (batchMode) exitBatchMode()
                    if (viewMode === 'table') setViewMode('card')
                    setSortBy('custom')
                  }
                  setSortMode(next)
                }}
              >
                <ArrowUpDown className="h-3.5 w-3.5" />
                {sortMode ? '完成排序' : '排序'}
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => {
                  if (batchMode) {
                    exitBatchMode()
                  } else {
                    setSortMode(false)
                    setBatchMode(true)
                  }
                }}
              >
                <CheckSquare className="h-3.5 w-3.5" />
                {batchMode ? '退出批量管理' : '批量管理'}
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>

          {/* 页内主操作：新建订阅 */}
          <Button variant="primary" size="sm" onClick={() => setCreateOpen(true)}>
            <Plus className="h-3.5 w-3.5" />
            <span>新建订阅</span>
          </Button>
        </div>
      </div>

      {/* 桌面端外置搜索、紧凑状态分段与卡片/表格双视图切换 */}
      <div className="hidden md:flex items-center justify-between gap-2.5 flex-wrap">
        <div className="flex items-center gap-2 flex-wrap min-w-0">
          <SearchInput
            ref={desktopSearchRef}
            size="sm"
            value={searchKeyword}
            onValueChange={setSearchKeyword}
            aria-label="搜索订阅片名、备注或规则组"
            placeholder="搜索片名 / 备注 / 规则组 (按 / 聚焦)"
            className="w-[232px] lg:w-[272px]"
          />
          <SegmentedControl<SubscribeStateFilter>
            size="sm"
            value={stateFilter}
            onValueChange={setStateFilter}
            ariaLabel="按订阅状态快速筛选"
            options={DESKTOP_STATE_SEGMENTS}
          />
        </div>

        <SegmentedControl<SubscribeViewMode>
          size="sm"
          value={viewMode}
          onValueChange={handleViewModeChange}
          ariaLabel="切换订阅视图模式"
          options={[
            { value: 'card', label: '卡片', icon: <LayoutGrid /> },
            { value: 'table', label: '表格', icon: <Table2 /> },
          ]}
        />
      </div>

      {/* 拖拽排序提示条 */}
      {sortMode && (
        <div className="mp-well px-3.5 py-2 flex items-center justify-between gap-2 text-xs">
          <div className="flex items-center gap-2 text-[var(--fg-secondary)]">
            <ArrowUpDown className="h-3.5 w-3.5 text-[var(--accent-text)]" />
            <span>拖动订阅卡片或点击前移/后移按钮调整展示顺序，自动同步至服务器</span>
          </div>
          <Button size="xs" variant="primary" onClick={() => setSortMode(false)}>
            完成排序
          </Button>
        </div>
      )}

      {/* 批量管理动作条 (.mp-batch-bar) */}
      {batchMode && (
        <div className="mp-batch-bar flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex items-center gap-2 text-xs text-[var(--fg-secondary)] tabular-nums">
            <Badge tone="accent">已选 {selectedIds.length} / {filteredSubs.length} 项</Badge>
            <Button variant="ghost" size="xs" onClick={handleSelectAll}>
              {allSelected ? '取消全选' : '全选当前'}
            </Button>
          </div>
          <div className="flex items-center gap-1.5 flex-wrap">
            <Button
              variant="secondary"
              size="xs"
              loading={batchAction === 'search'}
              disabled={selectedIds.length === 0 || (batchBusy && batchAction !== 'search')}
              onClick={() => void runBatchSearch()}
            >
              <Search className="h-3 w-3" />
              批量立即搜索
            </Button>
            <Button
              variant="secondary"
              size="xs"
              loading={batchAction === 'enable'}
              disabled={selectedIds.length === 0 || (batchBusy && batchAction !== 'enable')}
              onClick={() => void runBatchStateChange('R')}
            >
              <Play className="h-3 w-3" />
              批量启用
            </Button>
            <Button
              variant="secondary"
              size="xs"
              loading={batchAction === 'pause'}
              disabled={selectedIds.length === 0 || (batchBusy && batchAction !== 'pause')}
              onClick={() => void runBatchStateChange('S')}
            >
              <Pause className="h-3 w-3" />
              批量暂停
            </Button>
            <Button
              variant="danger"
              size="xs"
              loading={batchAction === 'delete'}
              disabled={selectedIds.length === 0 || (batchBusy && batchAction !== 'delete')}
              onClick={() => runBatchDelete()}
            >
              <Trash2 className="h-3 w-3" />
              批量删除
            </Button>
            <Button variant="ghost" size="xs" disabled={batchBusy} onClick={exitBatchMode}>
              退出
            </Button>
          </div>
        </div>
      )}

      {/* Active Filter Chips（当关键词或状态筛选生效时一键清除） */}
      {hasActiveChips && (
        <div className="flex items-center gap-1.5 flex-wrap" aria-label="当前生效筛选条件">
          {searchKeyword.trim() && (
            <span className="inline-flex items-center gap-1 h-7 pl-2.5 pr-1 rounded-lg bg-[var(--tile-bg)] border border-[var(--border-subtle)] text-xs text-[var(--fg-primary)]">
              <span className="text-[var(--fg-muted)]">关键词：</span>
              <span className="max-w-[180px] truncate">{searchKeyword.trim()}</span>
              <button
                type="button"
                onClick={() => setSearchKeyword('')}
                aria-label="清除关键词筛选"
                className="h-6 w-6 mp-touch-target inline-flex items-center justify-center rounded text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            </span>
          )}
          {stateFilter !== 'all' && (
            <span className="inline-flex items-center gap-1 h-7 pl-2.5 pr-1 rounded-lg bg-[var(--tile-bg)] border border-[var(--border-subtle)] text-xs text-[var(--fg-primary)]">
              <span className="text-[var(--fg-muted)]">状态：</span>
              <span>{activeStateLabel}</span>
              <button
                type="button"
                onClick={() => setStateFilter('all')}
                aria-label="清除状态筛选"
                className="h-6 w-6 mp-touch-target inline-flex items-center justify-center rounded text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            </span>
          )}
          <Button variant="ghost" size="xs" onClick={resetAllFilters}>
            重置筛选
          </Button>
        </div>
      )}

      {/* ==================== 我的订阅列表 ==================== */}
      {listQuery.isLoading ? (
        isMobile ? (
          <div className="grid grid-cols-2 gap-2.5 auto-rows-fr items-stretch">
            {Array.from({ length: 6 }).map((_, i) => (
              <div
                key={i}
                className="overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] flex flex-col"
              >
                <Skeleton className="w-full aspect-[16/9] rounded-none" />
                <div className="p-2 h-[58px] flex flex-col justify-between">
                  <Skeleton className="h-3.5 w-3/4 rounded" />
                  <Skeleton className="h-3 w-1/2 rounded" />
                </div>
              </div>
            ))}
          </div>
        ) : viewMode === 'table' ? (
          <DataTable data={[]} columns={tableColumns} loading compact />
        ) : (
          <ProgressiveGrid
            minItemWidth={280}
            gap={16}
            className="auto-rows-fr items-stretch"
          >
            {Array.from({ length: 8 }).map((_, i) => (
              <Skeleton key={i} className="h-[142px] w-full rounded-xl" />
            ))}
          </ProgressiveGrid>
        )
      ) : listQuery.isError ? (
        <QueryErrorState
          title="加载订阅列表失败"
          error={listQuery.error}
          onRetry={() => void listQuery.refetch()}
          retrying={listQuery.isFetching}
        />
      ) : filteredSubs.length === 0 ? (
        <Surface>
          <EmptyState
            icon={<Film className="h-8 w-8" />}
            title={
              allSubs.length > 0 && (searchKeyword.trim() || stateFilter !== 'all')
                ? '没有符合筛选条件的订阅'
                : mediaTypeFilter === '电影'
                  ? '暂无电影订阅'
                  : mediaTypeFilter === '电视剧'
                    ? '暂无剧集订阅'
                    : '暂无订阅'
            }
            description={
              allSubs.length > 0 && (searchKeyword.trim() || stateFilter !== 'all')
                ? '可尝试清空关键词或切换订阅状态筛选'
                : '直接新建订阅，或前往「探索」找片后一键添加'
            }
            action={
              allSubs.length > 0 && (searchKeyword.trim() || stateFilter !== 'all') ? (
                <Button variant="secondary" size="sm" onClick={resetAllFilters}>
                  清除筛选
                </Button>
              ) : (
                <div className="flex items-center justify-center gap-2 flex-wrap">
                  <Button variant="primary" size="sm" onClick={() => setCreateOpen(true)}>
                    <Plus className="h-3.5 w-3.5" />
                    新建订阅
                  </Button>
                  <Button asChild variant="secondary" size="sm">
                    <Link to="/discover">前往探索</Link>
                  </Button>
                </div>
              )
            }
          />
        </Surface>
      ) : isMobile ? (
        <div className="grid grid-cols-2 gap-2.5 auto-rows-fr items-stretch">
          {filteredSubs.map((sub, idx) => (
            <SubscribeCard
              key={sub.id}
              subscribe={sub}
              calendarItem={calendarBySubId.get(sub.id)}
              batchMode={batchMode}
              selected={selectedIds.includes(sub.id)}
              sortMode={sortMode}
              canMoveUp={idx > 0}
              canMoveDown={idx < filteredSubs.length - 1}
              onMoveUp={id => handleMoveSubOrder(id, 'up')}
              onMoveDown={id => handleMoveSubOrder(id, 'down')}
              isDragOver={dragOverSubId === sub.id}
              isMobile
              onSelectToggle={toggleSelectSub}
              onOpenDecision={openDecisionDrawer}
              onEdit={s => openEditWithVersion(s)}
              onForceSearch={s => searchNowMut.mutate(s.id)}
              onForceReSearch={s => forceReSearchMut.mutate(s.id)}
              onViewFiles={setFilesSubRef}
              onManageVersions={setVersionsSubRef}
              onAddVersion={s => openEditWithVersion(s, undefined, true)}
              onToggleState={s => toggleStateMut.mutate(s)}
              onDelete={handleDeleteSub}
              onRecomputeProgress={handleRecomputeProgress}
              onClearProgress={handleClearProgress}
              onOpenMediaDetail={route => navigate(route)}
              onOpenLogs={traceId => openLogModal({ scope: 'subscribe', traceId })}
              onDragStart={handleCardDragStart}
              onDragOver={handleCardDragOver}
              onDrop={handleCardDrop}
              onDragEnd={handleCardDragEnd}
            />
          ))}
        </div>
      ) : viewMode === 'table' ? (
        <DataTable
          data={filteredSubs}
          columns={tableColumns}
          compact
          onRowClick={sub => (batchMode ? toggleSelectSub(sub.id) : openEditWithVersion(sub))}
        />
      ) : (
        <ProgressiveGrid minItemWidth={280} gap={16} className="auto-rows-fr items-stretch">
          {filteredSubs.map((sub, idx) => (
            <SubscribeCard
              key={sub.id}
              subscribe={sub}
              calendarItem={calendarBySubId.get(sub.id)}
              batchMode={batchMode}
              selected={selectedIds.includes(sub.id)}
              sortMode={sortMode}
              canMoveUp={idx > 0}
              canMoveDown={idx < filteredSubs.length - 1}
              onMoveUp={id => handleMoveSubOrder(id, 'up')}
              onMoveDown={id => handleMoveSubOrder(id, 'down')}
              isDragOver={dragOverSubId === sub.id}
              isMobile={false}
              onSelectToggle={toggleSelectSub}
              onOpenDecision={openDecisionDrawer}
              onEdit={s => openEditWithVersion(s)}
              onForceSearch={s => searchNowMut.mutate(s.id)}
              onForceReSearch={s => forceReSearchMut.mutate(s.id)}
              onViewFiles={setFilesSubRef}
              onManageVersions={setVersionsSubRef}
              onAddVersion={s => openEditWithVersion(s, undefined, true)}
              onToggleState={s => toggleStateMut.mutate(s)}
              onDelete={handleDeleteSub}
              onRecomputeProgress={handleRecomputeProgress}
              onClearProgress={handleClearProgress}
              onOpenMediaDetail={route => navigate(route)}
              onOpenLogs={traceId => openLogModal({ scope: 'subscribe', traceId })}
              onDragStart={handleCardDragStart}
              onDragOver={handleCardDragOver}
              onDrop={handleCardDrop}
              onDragEnd={handleCardDragEnd}
            />
          ))}
        </ProgressiveGrid>
      )}

      {/* ==================== 居中决策追踪弹窗 ==================== */}
      <SubscribeDecisionDialog
        open={Boolean(activeDecisionSub)}
        onOpenChange={open => {
          if (!open) setDecisionSubRef(null)
        }}
        subscribe={activeDecisionSub}
        history={activeDecisionHistory}
        inFlightLabel={activeDecisionInFlightLabel}
        loading={decisionDetailQuery.isLoading}
        error={decisionDetailQuery.isError}
        onRetry={() => void decisionDetailQuery.refetch()}
        searchPending={searchNowMut.isPending}
        togglePending={toggleStateMut.isPending}
        forceReleasePending={forceReleaseMut.isPending}
        releasingCandId={releasingCandId}
        onSearchNow={subId => searchNowMut.mutate(subId)}
        onEdit={sub => setEditingSub(sub)}
        onToggleState={sub => toggleStateMut.mutate(sub)}
        onForceRelease={(subId, candidate) => forceReleaseMut.mutate({ subId, candidate })}
        onOpenLogs={traceId => openLogModal({ scope: 'subscribe', traceId })}
      />

      {/* 订阅历史弹窗 */}
      <Dialog open={historyOpen} onOpenChange={setHistoryOpen}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>订阅历史</DialogTitle>
            <DialogDescription>查看已完成或归档的历史订阅记录，支持按类型筛选与清理</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <SegmentedControl<'all' | '电影' | '电视剧'>
                size="sm"
                value={historyType}
                onValueChange={setHistoryType}
                ariaLabel="按类型筛选订阅历史"
                options={[
                  { value: 'all', label: '全部' },
                  { value: '电影', label: '电影' },
                  { value: '电视剧', label: '剧集' },
                ]}
              />
              <span className="text-xs text-[var(--fg-muted)] tabular-nums">
                共 {(historyQuery.data || []).length} 条记录
              </span>
            </div>

            {historyQuery.isLoading ? (
              <div className="space-y-2">
                {Array.from({ length: 4 }).map((_, i) => (
                  <Skeleton key={i} className="h-16 w-full rounded-lg" />
                ))}
              </div>
            ) : historyQuery.isError ? (
              <QueryErrorState
                framed={false}
                title="加载订阅历史失败"
                error={historyQuery.error}
                onRetry={() => void historyQuery.refetch()}
                retrying={historyQuery.isFetching}
                className="py-10"
              />
            ) : (historyQuery.data || []).length === 0 ? (
              <EmptyState
                icon={<History className="h-7 w-7" />}
                title="暂无订阅历史"
                description="完成后的订阅记录会自动归档在此处"
                className="py-10"
              />
            ) : (
              <div className="max-h-[55vh] overflow-y-auto space-y-2 pr-0.5">
                {(historyQuery.data || []).map(item => (
                  <div
                    key={item.id}
                    className="mp-well px-3 py-2.5 flex items-center justify-between gap-3"
                  >
                    <div className="flex items-center gap-3 min-w-0">
                      {item.poster ? (
                        <img
                          src={item.poster}
                          alt={item.name}
                          loading="lazy"
                          className="w-9 aspect-[2/3] rounded object-cover shrink-0 border border-[var(--mp-hairline)] mp-privacy-media"
                        />
                      ) : (
                        <div className="w-9 aspect-[2/3] rounded bg-[var(--tile-bg)] flex items-center justify-center shrink-0 text-[var(--fg-muted)]">
                          <Film className="h-4 w-4" />
                        </div>
                      )}
                      <div className="min-w-0 space-y-1">
                        <div className="flex items-center gap-1.5 flex-wrap">
                          {item.tmdbid && item.tmdbid > 0 ? (
                            <button
                              type="button"
                              onClick={() => {
                                setHistoryOpen(false)
                                navigate(
                                  `/media/tmdb:${item.tmdbid}?type=${encodeURIComponent(item.type || '电视剧')}`,
                                )
                              }}
                              className="text-xs font-semibold text-[var(--fg-primary)] hover:text-[var(--accent-text)] truncate cursor-pointer text-left"
                            >
                              {item.name}
                            </button>
                          ) : (
                            <span className="text-xs font-semibold text-[var(--fg-primary)] truncate">
                              {item.name}
                            </span>
                          )}
                          {item.year && (
                            <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                              ({item.year})
                            </span>
                          )}
                          {item.type && <Badge tone="neutral">{item.type}</Badge>}
                          {item.season && item.season > 0 ? (
                            <Badge tone="accent">S{String(item.season).padStart(2, '0')}</Badge>
                          ) : null}
                          {item.total_episode && item.total_episode > 0 ? (
                            <Badge tone="neutral">共 {item.total_episode} 集</Badge>
                          ) : null}
                        </div>
                        <div className="flex items-center gap-2 text-[11px] text-[var(--fg-muted)] tabular-nums">
                          {item.username && <span className="mp-privacy">用户：{item.username}</span>}
                          {item.date && <span>归档于 {item.date}</span>}
                        </div>
                      </div>
                    </div>
                    <Button
                      size="xs"
                      variant="ghost"
                      className="text-[var(--status-err)] hover:bg-[var(--status-err-soft)] shrink-0"
                      loading={deleteHistoryMut.isPending && deleteHistoryMut.variables === item.id}
                      onClick={() => setPendingDeleteHistory(item)}
                      aria-label={`删除订阅历史 ${item.name}`}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                      删除
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setHistoryOpen(false)}>
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 新建 / 编辑订阅双分段弹窗 */}
      <SubscribeFormDialog
        open={createOpen}
        onOpenChange={open => {
          setCreateOpen(open)
          if (!open) setCreateMedia(undefined)
        }}
        media={createMedia}
        defaultMediaType={defaultMediaType}
      />
      <SubscribeFormDialog
        open={Boolean(editingSub)}
        onOpenChange={open => (!open ? closeEditDialog() : undefined)}
        subscribe={editingSub}
        addVersionOnOpen={editAddVersion}
        highlightVersionId={editHighlightVersionId}
      />

      {/* 默认订阅规则模板配置弹窗 */}
      <SubscribeFormDialog
        open={defaultRuleOpen}
        onOpenChange={setDefaultRuleOpen}
        defaultConfigMode
        defaultMediaType={defaultMediaType}
      />

      {/* 可视化多版本管理弹窗 */}
      <SubscribeVersionsDialog
        open={Boolean(activeVersionsSub)}
        onOpenChange={open => (!open ? setVersionsSubRef(null) : undefined)}
        subscribe={activeVersionsSub}
        onEditVersion={(sub, versionId) => openEditWithVersion(sub, versionId, false)}
        onAddVersion={sub => openEditWithVersion(sub, undefined, true)}
        onOpenDecision={openDecisionDrawer}
      />

      {/* 订阅文件统计弹窗 */}
      <SubscribeFilesDialog
        open={Boolean(filesSubRef)}
        onOpenChange={open => (!open ? setFilesSubRef(null) : undefined)}
        subscribe={filesSubRef}
      />

      {/* 删除订阅历史危险确认弹窗 */}
      <DangerConfirmDialog
        open={Boolean(pendingDeleteHistory)}
        onOpenChange={open => {
          if (!open && !deleteHistoryMut.isPending) setPendingDeleteHistory(null)
        }}
        title={pendingDeleteHistory ? `删除订阅历史「${pendingDeleteHistory.name}」？` : '删除订阅历史？'}
        impacts={['将从订阅历史中永久移除该条归档记录，删除后无法恢复']}
        confirmText="删除归档记录"
        loading={deleteHistoryMut.isPending}
        onConfirm={() => {
          if (!pendingDeleteHistory) return
          deleteHistoryMut.mutate(pendingDeleteHistory.id)
        }}
      />

      {/* 统一高危操作确认弹窗（取消订阅 / 批量取消订阅 / 清空进度） */}
      <DangerConfirmDialog
        open={Boolean(confirmDialog)}
        onOpenChange={open => {
          if (!open && !confirmBusy) setConfirmDialog(null)
        }}
        title={confirmDialog?.title || '请确认操作'}
        description={confirmDialog?.description}
        impacts={confirmDialog?.impacts}
        confirmText={confirmDialog?.confirmLabel || '确认'}
        loading={confirmBusy}
        onConfirm={handleExecuteConfirm}
      />
    </div>
  )
}
