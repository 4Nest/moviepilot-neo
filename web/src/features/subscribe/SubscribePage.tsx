import React, { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowUpDown,
  Calendar,
  Check,
  CheckSquare,
  ClipboardList,
  Clock,
  Film,
  History,
  Moon,
  Pause,
  Play,
  Plus,
  RefreshCw,
  Search,
  SlidersHorizontal,
  Sparkles,
  Trash2,
  Tv,
  X,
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
  EmptyState,
  HeaderTab,
  Input,
  Popover,
  PopoverContent,
  PopoverTrigger,
  ProgressiveGrid,
  Skeleton,
  StatusDot,
  Surface,
  cn,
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
  formatCountdownLabel,
  getInFlightEpisodes,
  getNextAirInfo,
  getNextToggleState,
  getSubscribeStateMeta,
  normalizeDecisionHistory,
  type NormalizedDecisionCandidate,
} from './normalizeSubscribe'
import {
  filterAndSortSubscribes,
  type SubscribeMediaTypeFilter,
  type SubscribeSortKey,
  type SubscribeStateFilter,
} from './subscribeHelpers'

export interface SubscribePageProps {
  defaultMediaType?: 'movie' | 'tv'
}

interface CalendarEntry {
  subscribeId: number
  name: string
  season?: number
  state: string
  subscribe?: SubscribeItem
  calendar?: SubscribeCalendarItem
  nextAirDate?: string
  countdownDays?: number
  unairedEpisodes: number[]
  targetEpisodes: number[]
  inFlightEpisodes: number[]
  dormant: boolean
  shouldSearch: boolean
  reason?: string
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

const UNKNOWN_AIR_DATE_KEY = '待定 / 已完结洗版待机'

const STATE_FILTER_OPTIONS: Array<{ value: SubscribeStateFilter; label: string }> = [
  { value: 'all', label: '全部状态' },
  { value: 'R', label: '运行中' },
  { value: 'H', label: '待机洗版' },
  { value: 'S', label: '已暂停' },
  { value: 'P', label: '待定' },
  { value: 'completed', label: '已完成' },
]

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
  confirmLabel: string
  danger?: boolean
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
  if (defaultMediaType === 'tv') return '电视剧'
  return 'all'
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

  // 顶栏 Tab：我的订阅 / 播出日历
  const [activeTab, setActiveTab] = useState<'mysub' | 'calendar'>('mysub')
  const [mediaTypeFilter, setMediaTypeFilter] = useState<SubscribeMediaTypeFilter>(() =>
    mapDefaultMediaType(defaultMediaType),
  )

  // 路由切换时同步聚焦类型
  useEffect(() => {
    setMediaTypeFilter(mapDefaultMediaType(defaultMediaType))
  }, [defaultMediaType])

  // 筛选与排序（含原生 HTML5 Drag-and-Drop 自定义排序）
  const [searchKeyword, setSearchKeyword] = useState('')
  const [stateFilter, setStateFilter] = useState<SubscribeStateFilter>('all')
  const [sortBy, setSortBy] = useState<ExtendedSubscribeSortKey>('last_update')
  const [filterOpen, setFilterOpen] = useState(false)
  const [sortMode, setSortMode] = useState(false)
  const [customOrderIds, setCustomOrderIds] = useState<number[]>([])
  const [draggingSubId, setDraggingSubId] = useState<number | null>(null)
  const [dragOverSubId, setDragOverSubId] = useState<number | null>(null)

  // 批量管理
  const [batchMode, setBatchMode] = useState(false)
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [batchBusy, setBatchBusy] = useState(false)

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
      setActiveTab('mysub')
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

  const activeDecisionHistory = useMemo(
    () => normalizeDecisionHistory(activeDecisionSub?.decision_summary),
    [activeDecisionSub],
  )

  const openDecisionDrawer = (sub: SubscribeItem) => {
    setDecisionSubRef(sub)
  }

  // 融合 subscribe/list 与 subscribe/calendar，按播出日期分组（日历视图）
  const calendarGroups = useMemo(() => {
    const subById = new Map<number, SubscribeItem>()
    for (const s of allSubs) {
      subById.set(s.id, s)
    }

    const scopedSubs = mediaTypeFilter === 'all' ? allSubs : allSubs.filter(s => s.type === mediaTypeFilter)
    const entries: CalendarEntry[] = []
    const seenIds = new Set<number>()

    for (const sub of scopedSubs) {
      seenIds.add(sub.id)
      const cal = calendarBySubId.get(sub.id)
      const airInfo = getNextAirInfo(sub, cal)
      const plan = cal?.plan
      entries.push({
        subscribeId: sub.id,
        name: sub.name,
        season: sub.season ?? cal?.season,
        state: sub.state || cal?.state || 'R',
        subscribe: sub,
        calendar: cal,
        nextAirDate: airInfo.nextAirDate,
        countdownDays: airInfo.countdownDays,
        unairedEpisodes: Array.isArray(plan?.unaired_episodes)
          ? plan.unaired_episodes
          : airInfo.nextAirEpisode
            ? [airInfo.nextAirEpisode]
            : [],
        targetEpisodes: Array.isArray(plan?.target_episodes) ? plan.target_episodes : [],
        inFlightEpisodes: getInFlightEpisodes(sub),
        dormant: Boolean(plan?.dormant),
        shouldSearch: Boolean(plan?.should_search),
        reason: plan?.reason,
      })
    }

    if (mediaTypeFilter === 'all') {
      for (const cal of calendarQuery.data || []) {
        if (seenIds.has(cal.subscribe_id)) continue
        const sub = subById.get(cal.subscribe_id)
        const plan = cal.plan
        entries.push({
          subscribeId: cal.subscribe_id,
          name: cal.name,
          season: cal.season,
          state: cal.state || 'R',
          subscribe: sub,
          calendar: cal,
          nextAirDate: plan?.next_air_date || undefined,
          countdownDays: plan?.countdown_days,
          unairedEpisodes: Array.isArray(plan?.unaired_episodes) ? plan.unaired_episodes : [],
          targetEpisodes: Array.isArray(plan?.target_episodes) ? plan.target_episodes : [],
          inFlightEpisodes: getInFlightEpisodes(sub),
          dormant: Boolean(plan?.dormant),
          shouldSearch: Boolean(plan?.should_search),
          reason: plan?.reason,
        })
      }
    }

    const map = new Map<string, CalendarEntry[]>()
    for (const entry of entries) {
      const dateKey = entry.nextAirDate ? entry.nextAirDate.slice(0, 10) : UNKNOWN_AIR_DATE_KEY
      const arr = map.get(dateKey) || []
      arr.push(entry)
      map.set(dateKey, arr)
    }

    return Array.from(map.entries()).sort(([a], [b]) => {
      if (a === UNKNOWN_AIR_DATE_KEY) return 1
      if (b === UNKNOWN_AIR_DATE_KEY) return -1
      return a.localeCompare(b)
    })
  }, [allSubs, mediaTypeFilter, calendarBySubId, calendarQuery.data])

  const activeFilterCount =
    (searchKeyword.trim() ? 1 : 0) +
    (stateFilter !== 'all' ? 1 : 0) +
    (sortBy !== 'last_update' ? 1 : 0) +
    (!defaultMediaType && mediaTypeFilter !== 'all' ? 1 : 0)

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

  const runBatchStateChange = async (targetState: 'R' | 'S') => {
    if (selectedIds.length === 0 || batchBusy) return
    setBatchBusy(true)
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
      setBatchBusy(false)
    }
  }

  const executeBatchDelete = async () => {
    if (selectedIds.length === 0 || batchBusy) return
    setBatchBusy(true)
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
      setBatchBusy(false)
    }
  }

  const runBatchDelete = () => {
    if (selectedIds.length === 0 || batchBusy) return
    setConfirmDialog({
      title: '批量删除订阅',
      description: `确认批量删除已选的 ${selectedIds.length} 项订阅？删除后将停止对应影视的自动追更监控。`,
      confirmLabel: `确认删除 (${selectedIds.length})`,
      danger: true,
      onConfirm: executeBatchDelete,
    })
  }

  const handleRecomputeProgress = (sub: SubscribeItem) => {
    recomputeProgressMut.mutate(sub.id)
  }

  const handleClearProgress = (sub: SubscribeItem) => {
    setConfirmDialog({
      title: '清空订阅进度',
      description: `确认清空「${sub.name}」的已完成集记录与进度计数？订阅将从头重新评估缺集。`,
      confirmLabel: '确认清空',
      danger: true,
      onConfirm: () => {
        clearProgressMut.mutate(sub.id)
      },
    })
  }

  const handleDeleteSub = (sub: SubscribeItem) => {
    setConfirmDialog({
      title: '确认取消订阅',
      description: `确认删除订阅「${sub.name}」？此操作不会删除媒体库中的已有文件。`,
      confirmLabel: '确认删除',
      danger: true,
      onConfirm: () => {
        deleteMut.mutate(sub.id)
      },
    })
  }

  const handleExecuteConfirm = async () => {
    if (!confirmDialog || confirmBusy) return
    setConfirmBusy(true)
    try {
      await confirmDialog.onConfirm()
      setConfirmDialog(null)
    } finally {
      setConfirmBusy(false)
    }
  }

  const headerTabItems = useMemo(
    () => [
      {
        value: 'mysub',
        label:
          mediaTypeFilter === '电影'
            ? '我的电影订阅'
            : mediaTypeFilter === '电视剧'
              ? '我的剧集订阅'
              : '我的订阅',
        icon: mediaTypeFilter === '电影' ? <Film /> : <Tv />,
        badge: filteredSubs.length,
      },
      {
        value: 'calendar',
        label: '播出日历',
        icon: <Calendar />,
        badge: calendarGroups.reduce((sum, [, arr]) => sum + arr.length, 0) || undefined,
      },
    ],
    [mediaTypeFilter, filteredSubs.length, calendarGroups],
  )

  const activeDecisionInFlight = activeDecisionSub ? getInFlightEpisodes(activeDecisionSub) : []
  const activeDecisionInFlightLabel = formatEpisodeNumbersRange(activeDecisionInFlight).short

  return (
    <div className="space-y-4">
      {/* 1:1 复刻旧版顶栏 HeaderTab（自动挂入吸顶第二行 Portal，测试环境自动内联） */}
      <HeaderTab
        items={headerTabItems}
        value={activeTab}
        onChange={v => setActiveTab(v as 'mysub' | 'calendar')}
        append={
          <>
            <Button
              variant="primary"
              size="sm"
              onClick={() => {
                setCreateMedia(undefined)
                setCreateOpen(true)
              }}
            >
              <Plus className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">新建订阅</span>
            </Button>

            <Button
              variant="secondary"
              size="sm"
              loading={refreshMut.isPending}
              onClick={() => refreshMut.mutate()}
              title="刷新订阅与立即巡检补搜"
            >
              <RefreshCw className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">刷新订阅</span>
            </Button>

            <Button
              variant="secondary"
              size="sm"
              onClick={() => setDefaultRuleOpen(true)}
              title="配置新建订阅时自动应用的默认规则模板"
            >
              <ClipboardList className="h-3.5 w-3.5" />
              <span className="hidden lg:inline">默认订阅规则</span>
            </Button>

            <Button
              variant="secondary"
              size="sm"
              onClick={() => setHistoryOpen(true)}
              title="查看历史订阅记录"
            >
              <History className="h-3.5 w-3.5" />
              <span className="hidden md:inline">订阅历史</span>
            </Button>

            {/* 筛选与排序 Popover */}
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
                    <span className="h-4 min-w-4 px-1 rounded bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[10px] font-semibold inline-flex items-center justify-center tabular-nums">
                      {activeFilterCount}
                    </span>
                  )}
                </Button>
              </PopoverTrigger>
              <PopoverContent align="end" className="w-[264px] p-3 space-y-3">
                {/* 搜索框 */}
                <div className="relative">
                  <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                  <Input
                    value={searchKeyword}
                    onChange={e => setSearchKeyword(e.target.value)}
                    placeholder="搜索片名 / 备注 / 规则组..."
                    className="pl-8 pr-7 h-8 text-xs"
                  />
                  {searchKeyword && (
                    <button
                      type="button"
                      onClick={() => setSearchKeyword('')}
                      aria-label="清空搜索"
                      className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                    >
                      <X className="h-3 w-3" />
                    </button>
                  )}
                </div>

                {/* 类型快捷切换 */}
                <div className="space-y-1.5">
                  <div className="text-[11px] font-medium text-[var(--fg-muted)]">媒体类型</div>
                  <div className="grid grid-cols-3 gap-1">
                    {(
                      [
                        { value: 'all', label: '全部' },
                        { value: '电影', label: '电影' },
                        { value: '电视剧', label: '剧集' },
                      ] as const
                    ).map(opt => (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => setMediaTypeFilter(opt.value)}
                        className={cn(
                          'mp-tile h-7 rounded-[7px] text-xs cursor-pointer',
                          mediaTypeFilter === opt.value && 'is-selected text-[var(--accent-primary)] font-medium',
                        )}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>

                {/* 5 态单选 */}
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
                          stateFilter === opt.value && 'is-selected text-[var(--accent-primary)] font-medium',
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
                          sortBy === opt.value && 'is-selected text-[var(--accent-primary)] font-medium',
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
                    <Button
                      variant="ghost"
                      size="xs"
                      onClick={() => {
                        setSearchKeyword('')
                        setStateFilter('all')
                        setSortBy('last_update')
                        setMediaTypeFilter(mapDefaultMediaType(defaultMediaType))
                      }}
                    >
                      重置筛选
                    </Button>
                  </div>
                )}
              </PopoverContent>
            </Popover>

            {/* 拖拽自定义排序开关（与批量模式互斥） */}
            {activeTab === 'mysub' && (
              <Button
                variant={sortMode ? 'primary' : 'secondary'}
                size="sm"
                title={sortMode ? '退出拖拽排序模式' : '开启自定义拖拽排序'}
                onClick={() => {
                  const next = !sortMode
                  if (next) {
                    if (batchMode) exitBatchMode()
                    setSortBy('custom')
                  }
                  setSortMode(next)
                }}
              >
                <ArrowUpDown className="h-3.5 w-3.5" />
                <span className="hidden lg:inline">{sortMode ? '完成排序' : '排序'}</span>
              </Button>
            )}

            {/* 批量管理开关 */}
            {activeTab === 'mysub' && (
              <Button
                variant={batchMode ? 'primary' : 'secondary'}
                size="sm"
                title="批量管理"
                onClick={() => {
                  if (batchMode) {
                    exitBatchMode()
                  } else {
                    setSortMode(false)
                    setBatchMode(true)
                  }
                }}
              >
                <CheckSquare className="h-3.5 w-3.5" />
                <span className="hidden md:inline">{batchMode ? '退出批量' : '批量'}</span>
              </Button>
            )}
          </>
        }
      />

      {/* 拖拽排序提示条 */}
      {sortMode && activeTab === 'mysub' && (
        <div className="mp-well px-3.5 py-2 flex items-center justify-between gap-2 text-xs">
          <div className="flex items-center gap-2 text-[var(--fg-secondary)]">
            <ArrowUpDown className="h-3.5 w-3.5 text-[var(--accent-primary)]" />
            <span>拖动订阅卡片调整展示顺序，放手后自动同步至服务器</span>
          </div>
          <Button size="xs" variant="primary" onClick={() => setSortMode(false)}>
            完成排序
          </Button>
        </div>
      )}

      {/* 批量管理动作条 (.mp-batch-bar) */}
      {batchMode && activeTab === 'mysub' && (
        <div className="mp-batch-bar flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex items-center gap-2 text-xs text-[var(--fg-secondary)] tabular-nums">
            <Badge tone="accent">已选 {selectedIds.length} / {filteredSubs.length} 项</Badge>
            <Button variant="ghost" size="xs" onClick={handleSelectAll}>
              {selectedIds.length === filteredSubs.length && filteredSubs.length > 0 ? '取消全选' : '全选当前'}
            </Button>
          </div>
          <div className="flex items-center gap-1.5 flex-wrap">
            <Button
              variant="secondary"
              size="xs"
              disabled={selectedIds.length === 0 || batchBusy}
              onClick={() => void runBatchStateChange('R')}
            >
              <Play className="h-3 w-3" />
              批量启用
            </Button>
            <Button
              variant="secondary"
              size="xs"
              disabled={selectedIds.length === 0 || batchBusy}
              onClick={() => void runBatchStateChange('S')}
            >
              <Pause className="h-3 w-3" />
              批量暂停
            </Button>
            <Button
              variant="danger"
              size="xs"
              disabled={selectedIds.length === 0 || batchBusy}
              onClick={() => void runBatchDelete()}
            >
              <Trash2 className="h-3 w-3" />
              批量删除
            </Button>
            <Button variant="ghost" size="xs" onClick={exitBatchMode}>
              退出
            </Button>
          </div>
        </div>
      )}

      {/* ==================== Tab 1: 我的订阅 ==================== */}
      {activeTab === 'mysub' && (
        listQuery.isLoading ? (
          <ProgressiveGrid minItemWidth={isMobile ? 148 : 240} gap={isMobile ? 10 : 16}>
            {Array.from({ length: 8 }).map((_, i) => (
              <Skeleton key={i} className="h-[150px] w-full rounded-xl" />
            ))}
          </ProgressiveGrid>
        ) : filteredSubs.length === 0 ? (
          <Surface>
            <EmptyState
              icon={<Film className="h-8 w-8" />}
              title={allSubs.length > 0 ? '没有符合筛选条件的订阅' : '暂无订阅'}
              description={
                allSubs.length > 0
                  ? '可尝试清空关键词或切换订阅状态筛选'
                  : '前往发现页找片，或点击右上角新建订阅'
              }
              action={
                allSubs.length > 0 ? (
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => {
                      setSearchKeyword('')
                      setStateFilter('all')
                      setMediaTypeFilter('all')
                    }}
                  >
                    清除全部筛选
                  </Button>
                ) : (
                  <div className="flex items-center gap-2">
                    <Button variant="primary" size="sm" onClick={() => setCreateOpen(true)}>
                      <Plus className="h-3.5 w-3.5" />
                      新建订阅
                    </Button>
                    <Button asChild variant="secondary" size="sm">
                      <Link to="/discover">前往发现页</Link>
                    </Button>
                  </div>
                )
              }
            />
          </Surface>
        ) : isMobile ? (
          <div className="grid grid-cols-2 gap-2.5">
            {filteredSubs.map(sub => (
              <SubscribeCard
                key={sub.id}
                subscribe={sub}
                calendarItem={calendarBySubId.get(sub.id)}
                batchMode={batchMode}
                selected={selectedIds.includes(sub.id)}
                sortMode={sortMode}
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
        ) : (
          <ProgressiveGrid minItemWidth={240} gap={16}>
            {filteredSubs.map(sub => (
              <SubscribeCard
                key={sub.id}
                subscribe={sub}
                calendarItem={calendarBySubId.get(sub.id)}
                batchMode={batchMode}
                selected={selectedIds.includes(sub.id)}
                sortMode={sortMode}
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
        )
      )}

      {/* ==================== Tab 2: 播出日历 ==================== */}
      {activeTab === 'calendar' && (
        calendarQuery.isLoading && calendarGroups.length === 0 ? (
          <div className="space-y-3">
            <Skeleton className="h-32 w-full rounded-xl" />
            <Skeleton className="h-32 w-full rounded-xl" />
          </div>
        ) : calendarGroups.length === 0 ? (
          <Surface>
            <EmptyState
              icon={<Calendar className="h-8 w-8" />}
              title="暂无播出排期"
              description="添加剧集订阅后将按播出日历自动排期与休眠调度"
              action={
                <Button variant="primary" size="sm" onClick={() => setCreateOpen(true)}>
                  新建订阅
                </Button>
              }
            />
          </Surface>
        ) : (
          <div className="space-y-3">
            {calendarGroups.map(([dateKey, groupEntries]) => (
              <Surface key={dateKey} padding="md" className="space-y-2.5">
                <div className="flex items-center justify-between border-b border-[var(--border-hairline)] pb-2">
                  <div className="flex items-center gap-2">
                    <span className="text-xs font-semibold font-mono text-[var(--fg-primary)]">{dateKey}</span>
                    {dateKey !== UNKNOWN_AIR_DATE_KEY && groupEntries[0]?.countdownDays !== undefined && (
                      <Badge tone="accent">{formatCountdownLabel(groupEntries[0].countdownDays)}</Badge>
                    )}
                  </div>
                  <Badge tone="neutral">{groupEntries.length} 部</Badge>
                </div>
                <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-2.5">
                  {groupEntries.map(entry => {
                    const st = getSubscribeStateMeta(entry.state)
                    const countdownText = formatCountdownLabel(entry.countdownDays)
                    const unairedRange = formatEpisodeNumbersRange(entry.unairedEpisodes)
                    const targetRange = formatEpisodeNumbersRange(entry.targetEpisodes)
                    const inFlightRange = formatEpisodeNumbersRange(entry.inFlightEpisodes)
                    return (
                      <div
                        key={entry.subscribeId}
                        className="mp-tile p-3 flex flex-col justify-between gap-2.5 overflow-hidden min-w-0"
                      >
                        <div className="flex items-start justify-between gap-2 min-w-0">
                          <div className="flex-1 min-w-0 space-y-1.5">
                            <div className="flex items-center gap-1.5 min-w-0">
                              <StatusDot status={st.dot} pulse={st.pulse} />
                              <span className="text-[13px] font-medium text-[var(--fg-primary)] truncate">
                                {entry.name}
                              </span>
                              {entry.season ? (
                                <span className="font-mono text-xs text-[var(--accent-primary)] shrink-0">
                                  S{String(entry.season).padStart(2, '0')}
                                </span>
                              ) : null}
                            </div>
                            <div className="flex items-center gap-1.5 flex-wrap min-w-0 max-w-full">
                              {st.badgeText && (
                                <Badge tone={st.badgeTone} className={st.isHold ? 'gap-1' : undefined}>
                                  {st.isHold && <Sparkles className="h-2.5 w-2.5" />}
                                  {st.badgeText}
                                </Badge>
                              )}
                              {countdownText && (
                                <Badge tone="neutral" className="gap-1">
                                  <Clock className="h-2.5 w-2.5" />
                                  {countdownText}
                                </Badge>
                              )}
                              {unairedRange.short && (
                                <Badge
                                  tone="accent"
                                  title={`待播 ${unairedRange.full}`}
                                  className="min-w-0 max-w-full"
                                >
                                  <span className="truncate">待播 {unairedRange.short}</span>
                                </Badge>
                              )}
                              {targetRange.short && (
                                <Badge
                                  tone="warn"
                                  title={`待补 ${targetRange.full}`}
                                  className="min-w-0 max-w-full"
                                >
                                  <span className="truncate">待补 {targetRange.short}</span>
                                </Badge>
                              )}
                              {inFlightRange.short && (
                                <Badge
                                  tone="ok"
                                  title={`在途 ${inFlightRange.full}`}
                                  className="min-w-0 max-w-full"
                                >
                                  <span className="truncate">在途 {inFlightRange.short}</span>
                                </Badge>
                              )}
                              {entry.dormant && (
                                <Badge tone="neutral" className="gap-1">
                                  <Moon className="h-2.5 w-2.5" />
                                  休眠中
                                </Badge>
                              )}
                              {!entry.dormant && entry.shouldSearch && <Badge tone="ok">待补搜</Badge>}
                            </div>
                          </div>
                          {entry.subscribe && (
                            <Button
                              size="xs"
                              variant="secondary"
                              className="shrink-0"
                              onClick={() => openDecisionDrawer(entry.subscribe!)}
                            >
                              决策卡
                            </Button>
                          )}
                        </div>
                        {entry.reason && (
                          <div className="text-[11px] text-[var(--fg-secondary)] border-t border-[var(--mp-hairline)] pt-2 leading-4">
                            {entry.reason}
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              </Surface>
            ))}
          </div>
        )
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
              <div className="mp-tab-groove inline-flex items-center gap-0.5">
                {(
                  [
                    { value: 'all', label: '全部' },
                    { value: '电影', label: '电影' },
                    { value: '电视剧', label: '电视剧' },
                  ] as const
                ).map(opt => (
                  <button
                    key={opt.value}
                    type="button"
                    onClick={() => setHistoryType(opt.value)}
                    className={cn(
                      'h-7 px-3 rounded-[6px] text-xs font-medium cursor-pointer border transition-colors',
                      historyType === opt.value
                        ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                        : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                    )}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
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
                          className="w-9 aspect-[2/3] rounded object-cover shrink-0 border border-[var(--mp-hairline)]"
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
                              className="text-xs font-semibold text-[var(--fg-primary)] hover:text-[var(--accent-primary)] truncate cursor-pointer text-left"
                            >
                              {item.name}
                            </button>
                          ) : (
                            <span className="text-xs font-semibold text-[var(--fg-primary)] truncate">
                              {item.name}
                            </span>
                          )}
                          {item.year && (
                            <span className="text-[11px] font-mono text-[var(--fg-muted)] tabular-nums">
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
                          {item.username && <span>用户：{item.username}</span>}
                          {item.date && <span>归档于 {item.date}</span>}
                        </div>
                      </div>
                    </div>
                    <Button
                      size="xs"
                      variant="ghost"
                      className="text-[var(--status-err)] hover:bg-[var(--status-err-soft)] shrink-0"
                      loading={deleteHistoryMut.isPending && deleteHistoryMut.variables === item.id}
                      onClick={() => deleteHistoryMut.mutate(item.id)}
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

      {/* 统一应用内确认弹窗（彻底消除全部 window.confirm） */}
      <Dialog open={Boolean(confirmDialog)} onOpenChange={open => (!open && !confirmBusy ? setConfirmDialog(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>{confirmDialog?.title || '请确认'}</DialogTitle>
            <DialogDescription>{confirmDialog?.description}</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" size="sm" disabled={confirmBusy} onClick={() => setConfirmDialog(null)}>
              取消
            </Button>
            <Button
              variant={confirmDialog?.danger ? 'danger' : 'primary'}
              size="sm"
              loading={confirmBusy}
              onClick={() => void handleExecuteConfirm()}
            >
              {confirmDialog?.confirmLabel || '确认'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
