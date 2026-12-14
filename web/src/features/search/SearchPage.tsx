import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  Check,
  CheckSquare,
  ChevronDown,
  ChevronRight,
  Compass,
  Download,
  Filter,
  LayoutGrid,
  List,
  Loader2,
  RefreshCw,
  Search,
  ShieldAlert,
  SlidersHorizontal,
  Square,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  ProgressBar,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
  Skeleton,
  StatusDot,
  Surface,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { createFetchSSE, type FetchSSEHandle } from '@/lib/api/sse'
import type { SearchResultContext } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import {
  normalizeSearchContext,
  normalizeSearchProgress,
  type SearchProgressState,
} from './normalizeSearch'
import {
  EMPTY_TORRENT_FILTER,
  computeCascadingFilterOptions,
  filterAndSortTorrents,
  getTorrentMediaTitle,
  getTorrentUniqueKey,
  groupTorrentsForCards,
  type GroupedTorrentCard,
  type TorrentFilterDimension,
  type TorrentFilterForm,
  type TorrentSortField,
  type TorrentSortOrder,
} from './torrentFilter'
import { TorrentFilterBar } from './TorrentFilterBar'
import { MoreSourcesDialog, TorrentCard, TorrentRowItem } from './TorrentCard'
import { AddDownloadDialog } from './AddDownloadDialog'
import {
  SEARCH_RULE_NONE_TOKEN,
  SearchSiteDialog,
  extractRuleProfiles,
  isNoFilterRule,
  normalizeRuleGroupsParam,
  parseSiteIdsParam,
} from './SearchSiteDialog'

type TorrentViewType = 'card' | 'row'

const VIEW_TYPE_STORAGE_KEY = 'MPTorrentsViewType'
const SORT_FIELD_STORAGE_KEY = 'MPTorrentsSortField'
const SORT_ORDER_STORAGE_KEY = 'MPTorrentsSortOrder'
const LAST_RESOURCE_PARAMS_KEY = 'MP_ResourceSearchParams'
const REJECTED_BATCH_SIZE = 24
const MEDIA_ID_PATTERN = /^(?:tmdb|douban|bangumi|anilist):|^tt\d+/i
const VALID_SORT_FIELDS: TorrentSortField[] = ['default', 'site', 'size', 'seeder', 'publishTime']

function loadInitialSortField(): TorrentSortField {
  if (typeof window === 'undefined') return 'default'
  try {
    const saved = window.localStorage.getItem(SORT_FIELD_STORAGE_KEY) as TorrentSortField | null
    return saved && VALID_SORT_FIELDS.includes(saved) ? saved : 'default'
  } catch {
    return 'default'
  }
}

function loadInitialSortOrder(): TorrentSortOrder {
  if (typeof window === 'undefined') return 'desc'
  try {
    return window.localStorage.getItem(SORT_ORDER_STORAGE_KEY) === 'asc' ? 'asc' : 'desc'
  } catch {
    return 'desc'
  }
}

interface ResourceSearchParams {
  mediaId: string
  keyword: string
  title: string
  year: string
  mtype: string
  season: string
  area: string
  sites: string
  ruleGroups: string
}

function loadInitialViewType(): TorrentViewType {
  if (typeof window === 'undefined') return 'card'
  try {
    return window.localStorage.getItem(VIEW_TYPE_STORAGE_KEY) === 'row' ? 'row' : 'card'
  } catch {
    return 'card'
  }
}

function loadStoredResourceParams(): ResourceSearchParams | null {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return null
    const raw = window.localStorage.getItem(LAST_RESOURCE_PARAMS_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<ResourceSearchParams>
    if (!parsed || typeof parsed !== 'object') return null
    const normalized: ResourceSearchParams = {
      mediaId: (parsed.mediaId || '').trim(),
      keyword: (parsed.keyword || '').trim(),
      title: (parsed.title || '').trim(),
      year: (parsed.year || '').trim(),
      mtype: (parsed.mtype || '').trim(),
      season: (parsed.season || '').trim(),
      area: (parsed.area || '').trim(),
      sites: (parsed.sites || '').trim(),
      ruleGroups: normalizeRuleGroupsParam(parsed.ruleGroups),
    }
    return normalized.mediaId || normalized.keyword || normalized.title ? normalized : null
  } catch {
    return null
  }
}

function saveStoredResourceParams(params: ResourceSearchParams): void {
  if (!params.mediaId && !params.keyword && !params.title) return
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.setItem !== 'function') return
    window.localStorage.setItem(LAST_RESOURCE_PARAMS_KEY, JSON.stringify(params))
  } catch {
    // 忽略私密模式存储错误
  }
}

function parseResourceSearchParams(sp: URLSearchParams): ResourceSearchParams {
  const rawMediaId = (sp.get('mediaid') || '').trim()
  const rawKeyword = (sp.get('keyword') || sp.get('q') || '').trim()
  const rawTitle = (sp.get('title') || '').trim()
  const rawYear = (sp.get('year') || '').trim()
  const rawMtype = (sp.get('mtype') || sp.get('type') || '').trim()
  const rawSeason = (sp.get('season') || '').trim()
  const rawArea = (sp.get('area') || '').trim()
  const rawSites = (sp.get('sites') || '').trim()
  const rawRuleGroups = normalizeRuleGroupsParam(sp.get('rule_groups') || sp.get('rule_group'))

  const mediaId = rawMediaId || (MEDIA_ID_PATTERN.test(rawKeyword) ? rawKeyword : '')
  const keyword = mediaId && rawKeyword === mediaId ? '' : rawKeyword

  return {
    mediaId,
    keyword,
    title: rawTitle,
    year: rawYear,
    mtype: rawMtype,
    season: rawSeason,
    area: rawArea,
    sites: rawSites,
    ruleGroups: rawRuleGroups,
  }
}

function buildResourceUrlParams(params: ResourceSearchParams): Record<string, string> {
  const out: Record<string, string> = {}
  if (params.mediaId) {
    out.mediaid = params.mediaId
    if (params.title) out.title = params.title
    if (params.year) out.year = params.year
    if (params.mtype) out.type = params.mtype
    if (params.season) out.season = params.season
    if (params.area) out.area = params.area
  } else if (params.keyword || params.title) {
    out.keyword = params.keyword || params.title
    if (params.area) out.area = params.area
  }
  if (params.sites) out.sites = params.sites
  if (params.ruleGroups) out.rule_groups = params.ruleGroups
  return out
}

function hasSearchTarget(params: ResourceSearchParams): boolean {
  return Boolean(params.mediaId || params.keyword || params.title)
}

function isRejectedByL1(ctx: SearchResultContext): boolean {
  const ft = ctx.filter_trace
  if (!ft) return false
  return ft.passed === false || ft.l1_passed === false
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `resource.vue` 资源搜索结果页：
 * 极简清爽页头（无重复大搜索框）+ 精准对接 `search/media/{mediaid}/stream` 与 `search/title/stream` 双通道 SSE
 * + 过滤规则快切重搜（含 `none` 不过滤）+ 选站重搜弹窗 + 8 维级联筛选 + 卡片/列表双视图 + L1-L3 FilterTrace 评分账单。
 */
export default function SearchPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const navigate = useNavigate()
  const privacyMode = useUIStore(s => s.privacyMode)

  const searchQueryKey = searchParams.toString()
  const urlParams = useMemo(() => parseResourceSearchParams(new URLSearchParams(searchQueryKey)), [searchQueryKey])
  const hasUrlTarget = hasSearchTarget(urlParams)

  const [lastParams, setLastParams] = useState<ResourceSearchParams | null>(() =>
    hasUrlTarget ? urlParams : loadStoredResourceParams(),
  )
  const [refreshNonce, setRefreshNonce] = useState(0)
  const [viewType, setViewType] = useState<TorrentViewType>(loadInitialViewType)
  const [siteDialogOpen, setSiteDialogOpen] = useState(false)

  // SSE 流式搜索状态
  const [searching, setSearching] = useState(false)
  const [cacheLoading, setCacheLoading] = useState(!hasUrlTarget)
  const [searchError, setSearchError] = useState<string | null>(null)
  const [progress, setProgress] = useState<SearchProgressState>({ percent: 0, text: '', sites: [] })
  const [results, setResults] = useState<SearchResultContext[]>([])

  // 8 维级联筛选与 5 维排序（排序字段与方向持久化）
  const [filterForm, setFilterForm] = useState<TorrentFilterForm>(EMPTY_TORRENT_FILTER)
  const [sortField, setSortField] = useState<TorrentSortField>(loadInitialSortField)
  const [sortOrder, setSortOrder] = useState<TorrentSortOrder>(loadInitialSortOrder)

  // 诊断折叠与已过滤资源开关
  const [diagExpanded, setDiagExpanded] = useState(false)
  const [progressSitesOpen, setProgressSitesOpen] = useState(false)
  const [quickQuery, setQuickQuery] = useState(() => urlParams.keyword || urlParams.title || '')
  const [showRejected, setShowRejected] = useState(false)
  const [rejectedVisibleCount, setRejectedVisibleCount] = useState(REJECTED_BATCH_SIZE)

  // 批量模式、展开评分账单、下载态、同源多站点弹窗与添加下载弹窗
  const [batchMode, setBatchMode] = useState(false)
  const [selectedKeys, setSelectedKeys] = useState<string[]>([])
  const [expandedTraces, setExpandedTraces] = useState<Record<string, boolean>>({})
  const [downloadedEnclosures, setDownloadedEnclosures] = useState<Set<string>>(() => new Set())
  const [moreSourcesModal, setMoreSourcesModal] = useState<{ title: string; items: SearchResultContext[] } | null>(null)
  const [downloadDialogItems, setDownloadDialogItems] = useState<SearchResultContext[]>([])
  const [downloadDialogFromBatch, setDownloadDialogFromBatch] = useState(false)

  const sseRef = useRef<FetchSSEHandle | null>(null)

  // URL 关键词变化时保留同步至页内输入框，避免无结果时丢失用户输入
  useEffect(() => {
    const nextKw = urlParams.keyword || urlParams.title || ''
    if (nextKw) setQuickQuery(nextKw)
  }, [urlParams.keyword, urlParams.title])

  const activeSitesQuery = useQuery({
    queryKey: ['search', 'active-sites-count'],
    queryFn: async () => {
      try {
        const res = await api.get<unknown>('site/')
        const raw: unknown[] = Array.isArray(res)
          ? res
          : res && typeof res === 'object' && 'data' in res && Array.isArray(res.data)
            ? res.data
            : []
        return raw.filter(s => {
          if (!s || typeof s !== 'object') return false
          return !('is_active' in s) || s.is_active !== false
        }).length
      } catch {
        return null
      }
    },
    staleTime: 30_000,
  })
  const hasNoActiveSites = activeSitesQuery.data === 0

  // 动态加载 L1-L3 过滤规则组
  const ruleGroupsQuery = useQuery({
    queryKey: ['system', 'setting', 'StructuredFilterProfiles', 'profiles'],
    queryFn: async () => {
      try {
        const res = await api.get('system/setting/StructuredFilterProfiles')
        return extractRuleProfiles(res)
      } catch {
        return []
      }
    },
    staleTime: 60_000,
  })
  const ruleProfiles = ruleGroupsQuery.data || []

  const stopSearch = useCallback(() => {
    sseRef.current?.close()
    sseRef.current = null
    setSearching(false)
  }, [])

  const persistViewType = (next: TorrentViewType) => {
    setViewType(next)
    try {
      window.localStorage.setItem(VIEW_TYPE_STORAGE_KEY, next)
    } catch {
      // 忽略私密模式存储错误
    }
  }

  const persistSortField = (next: TorrentSortField) => {
    setSortField(next)
    try {
      window.localStorage.setItem(SORT_FIELD_STORAGE_KEY, next)
    } catch {
      // 忽略私密模式存储错误
    }
  }

  const persistSortOrder = (next: TorrentSortOrder) => {
    setSortOrder(next)
    try {
      window.localStorage.setItem(SORT_ORDER_STORAGE_KEY, next)
    } catch {
      // 忽略私密模式存储错误
    }
  }

  const startStreamSearch = useCallback(
    (target: ResourceSearchParams) => {
      if (!hasSearchTarget(target)) return
      stopSearch()
      setLastParams(target)
      saveStoredResourceParams(target)
      setFilterForm(EMPTY_TORRENT_FILTER)
      setResults([])
      setSearchError(null)
      setExpandedTraces({})
      setSelectedKeys([])
      setShowRejected(false)
      setRejectedVisibleCount(REJECTED_BATCH_SIZE)
      setSearching(true)
      setProgress({ percent: 8, text: '正在连接站点...', sites: [] })

      const isMediaSearch = Boolean(target.mediaId)
      const path = isMediaSearch
        ? `search/media/${encodeURIComponent(target.mediaId)}/stream`
        : 'search/title/stream'

      const reqParams: Record<string, string | undefined> = {}
      if (isMediaSearch) {
        if (target.title || target.keyword) reqParams.title = target.title || target.keyword
        if (target.year) reqParams.year = target.year
        if (target.mtype) reqParams.mtype = target.mtype
        if (target.season) reqParams.season = target.season
        if (target.area) reqParams.area = target.area
      } else {
        reqParams.keyword = target.keyword || target.title
      }
      if (target.sites) reqParams.sites = target.sites
      if (target.ruleGroups) reqParams.rule_groups = target.ruleGroups

      let receivedReplace = false

      sseRef.current = createFetchSSE(path, {
        params: reqParams,
        reconnect: false,
        onOpen: () => setProgress(p => ({ ...p, percent: 15, text: '正在检索已启用站点...' })),
        onEvent: evt => {
          try {
            const payload = JSON.parse(evt.data)
            const evType = evt.event && evt.event !== 'message' ? evt.event : payload?.type || payload?.event || ''
            if (evType === 'progress') {
              setProgress(prev => normalizeSearchProgress(payload, prev))
            } else if (evType === 'append') {
              const incomingRaw = Array.isArray(payload) ? payload : payload.items || []
              if (incomingRaw.length > 0) {
                setResults(prev => [...prev, ...incomingRaw.map(normalizeSearchContext)])
              }
            } else if (evType === 'replace') {
              receivedReplace = true
              const fullRaw = Array.isArray(payload) ? payload : payload.items || []
              setResults(fullRaw.map(normalizeSearchContext))
            } else if (evType === 'done') {
              const doneItems = Array.isArray(payload?.items) ? payload.items : []
              if (!receivedReplace && doneItems.length > 0) {
                setResults(doneItems.map(normalizeSearchContext))
              }
              setProgress(p => ({ ...p, percent: 100, text: payload.text || payload.message || '搜索完成' }))
              setSearching(false)
              sseRef.current?.close()
            } else if (evType === 'error') {
              const msg = payload?.message || '搜索出现异常'
              setSearchError(msg)
              setSearching(false)
              toast.error(msg)
              sseRef.current?.close()
            }
          } catch {
            // 忽略心跳数据
          }
        },
        onError: err => {
          const msg = err.message || '搜索连接中断'
          setSearchError(msg)
          setSearching(false)
          toast.error(msg)
        },
        onClose: () => setSearching(false),
      })
    },
    [stopSearch],
  )

  // 根据 URL 参数决定发起流式搜索，或无参数时读取上次缓存结果
  useEffect(() => {
    if (hasUrlTarget) {
      setCacheLoading(false)
      startStreamSearch(urlParams)
      return () => stopSearch()
    }

    stopSearch()
    setLastParams(prev => prev ?? loadStoredResourceParams())
    let cancelled = false
    setCacheLoading(true)
    setSearchError(null)
    api
      .get<any[]>('search/last')
      .then(data => {
        if (cancelled) return
        if (Array.isArray(data) && data.length > 0) {
          setResults(data.map(normalizeSearchContext))
        } else {
          setResults([])
        }
      })
      .catch(err => {
        if (!cancelled) {
          setResults([])
          setSearchError(err instanceof Error && err.message.trim() ? err.message.trim() : '加载上次搜索缓存失败')
        }
      })
      .finally(() => {
        if (!cancelled) setCacheLoading(false)
      })
    return () => {
      cancelled = true
      stopSearch()
    }
  }, [hasUrlTarget, urlParams, refreshNonce, startStreamSearch, stopSearch])

  const activeParams = hasUrlTarget ? urlParams : lastParams
  const activeRuleGroups = activeParams?.ruleGroups || ''
  const selectedSiteIds = useMemo(() => parseSiteIdsParam(activeParams?.sites), [activeParams?.sites])

  const applyResearchParams = (patch: Partial<ResourceSearchParams>) => {
    const base = activeParams
    if (!base || !hasSearchTarget(base)) {
      toast.info('请先通过顶部搜索栏搜索影视或站点资源')
      return
    }
    const next: ResourceSearchParams = { ...base, ...patch }
    const nextUrl = buildResourceUrlParams(next)
    const currentUrl = buildResourceUrlParams(urlParams)
    const sameUrl =
      hasUrlTarget &&
      Object.keys(nextUrl).length === Object.keys(currentUrl).length &&
      Object.entries(nextUrl).every(([k, v]) => currentUrl[k] === v)

    setSearchParams(nextUrl)
    if (sameUrl) {
      setRefreshNonce(n => n + 1)
    }
  }

  const handleRuleSwitch = (nextRule: string) => {
    applyResearchParams({ ruleGroups: normalizeRuleGroupsParam(nextRule) })
  }

  const handleSiteDialogConfirm = (siteIds: number[], ruleGroups?: string) => {
    applyResearchParams({
      sites: siteIds.join(','),
      ruleGroups: normalizeRuleGroupsParam(ruleGroups),
    })
  }

  const handleRefreshSearch = () => {
    if (!activeParams || !hasSearchTarget(activeParams)) {
      toast.info('请先通过顶部搜索栏搜索影视或站点资源')
      return
    }
    if (!hasUrlTarget) {
      setSearchParams(buildResourceUrlParams(activeParams))
      return
    }
    setRefreshNonce(n => n + 1)
  }

  const handleRetrySearch = () => {
    if (hasUrlTarget) {
      setRefreshNonce(n => n + 1)
      return
    }
    if (activeParams && hasSearchTarget(activeParams)) {
      setSearchParams(buildResourceUrlParams(activeParams))
      return
    }
    setRefreshNonce(n => n + 1)
  }

  const openSingleDownloadDialog = (ctx: SearchResultContext) => {
    setDownloadDialogFromBatch(false)
    setDownloadDialogItems([ctx])
  }

  const handleDownloadSuccess = (downloadedItems: SearchResultContext[]) => {
    setDownloadedEnclosures(prev => {
      const next = new Set(prev)
      for (const item of downloadedItems) {
        if (item.torrent_info?.enclosure) {
          next.add(item.torrent_info.enclosure)
        }
      }
      return next
    })
    if (downloadDialogFromBatch) {
      setSelectedKeys([])
      setBatchMode(false)
      setDownloadDialogFromBatch(false)
    }
  }

  // 根据规则模式拆分「已通过结果」与「L1 已过滤资源」
  const { passedResults, rejectedResults } = useMemo(() => {
    if (isNoFilterRule(activeRuleGroups)) {
      return { passedResults: results, rejectedResults: [] as SearchResultContext[] }
    }
    const passed: SearchResultContext[] = []
    const rejected: SearchResultContext[] = []
    for (const item of results) {
      if (isRejectedByL1(item)) rejected.push(item)
      else passed.push(item)
    }
    return { passedResults: passed, rejectedResults: rejected }
  }, [results, activeRuleGroups])

  // 8 维级联选项收敛
  const filterOptions = useMemo(
    () => computeCascadingFilterOptions(passedResults, filterForm),
    [passedResults, filterForm],
  )

  // 过滤 + 5 维排序后的主结果
  const filteredSorted = useMemo(
    () => filterAndSortTorrents(passedResults, filterForm, sortField, sortOrder),
    [passedResults, filterForm, sortField, sortOrder],
  )

  // 卡片视图同源聚合
  const groupedCards: GroupedTorrentCard[] = useMemo(
    () => (viewType === 'card' ? groupTorrentsForCards(filteredSorted) : []),
    [viewType, filteredSorted],
  )

  // 主结果区分批渐进加载（初始 48 条，切换筛选/排序/搜索条件自动重置，防大结果集卡顿）
  const RESULT_BATCH_SIZE = 48
  const [visibleCount, setVisibleCount] = useState(RESULT_BATCH_SIZE)
  useEffect(() => {
    setVisibleCount(RESULT_BATCH_SIZE)
  }, [activeParams, filterForm, sortField, sortOrder, activeRuleGroups, viewType])

  const visibleCards = useMemo(() => groupedCards.slice(0, visibleCount), [groupedCards, visibleCount])
  const remainingCards = Math.max(0, groupedCards.length - visibleCards.length)
  const visibleRows = useMemo(() => filteredSorted.slice(0, visibleCount), [filteredSorted, visibleCount])
  const remainingRows = Math.max(0, filteredSorted.length - visibleRows.length)

  // 诊断聚合统计（站点分布 + L1 过滤原因计数）
  const diagnosticsSummary = useMemo(() => {
    const siteCounts = new Map<string, number>()
    for (const item of results) {
      const siteName = item.torrent_info?.site_name?.trim() || '未知站点'
      siteCounts.set(siteName, (siteCounts.get(siteName) || 0) + 1)
    }
    for (const st of progress.sites) {
      if (!siteCounts.has(st.site_name)) {
        siteCounts.set(st.site_name, st.count)
      }
    }

    const rejectReasonCounts = new Map<string, number>()
    for (const item of rejectedResults) {
      const reasons = item.filter_trace?.l1_reject_reasons || ['未通过规则门槛']
      for (const r of reasons) {
        rejectReasonCounts.set(r, (rejectReasonCounts.get(r) || 0) + 1)
      }
    }

    return {
      sites: Array.from(siteCounts.entries()).sort((a, b) => b[1] - a[1]),
      reasons: Array.from(rejectReasonCounts.entries()).sort((a, b) => b[1] - a[1]),
    }
  }, [results, rejectedResults, progress.sites])

  const visibleSelectableContexts = useMemo(() => {
    if (viewType === 'card') {
      return groupedCards.map((g, idx) => ({
        key: getTorrentUniqueKey(g.primary, idx),
        ctx: g.primary,
      }))
    }
    return filteredSorted.map((ctx, idx) => ({
      key: getTorrentUniqueKey(ctx, idx),
      ctx,
    }))
  }, [viewType, groupedCards, filteredSorted])

  const toggleSelectKey = (key: string) => {
    setSelectedKeys(prev => (prev.includes(key) ? prev.filter(k => k !== key) : [...prev, key]))
  }

  const toggleTraceExpand = (key: string) => {
    setExpandedTraces(prev => ({ ...prev, [key]: !prev[key] }))
  }

  const handleBatchDownload = () => {
    if (selectedKeys.length === 0) return
    const keySet = new Set(selectedKeys)
    const targets = visibleSelectableContexts.filter(entry => keySet.has(entry.key))
    if (targets.length === 0) return
    setDownloadDialogFromBatch(true)
    setDownloadDialogItems(targets.map(t => t.ctx))
  }

  const handleToggleFilterValue = (dim: TorrentFilterDimension, val: string) => {
    setFilterForm(prev => {
      const curr = prev[dim] || []
      const next = curr.includes(val) ? curr.filter(v => v !== val) : [...curr, val]
      return { ...prev, [dim]: next }
    })
  }

  const handleSelectAllDimension = (dim: TorrentFilterDimension) => {
    setFilterForm(prev => ({ ...prev, [dim]: [...(filterOptions[dim] || [])] }))
  }

  const handleClearDimension = (dim: TorrentFilterDimension) => {
    setFilterForm(prev => ({ ...prev, [dim]: [] }))
  }

  const handleClearAllFilters = () => {
    setFilterForm(EMPTY_TORRENT_FILTER)
  }

  // 紧凑上下文标签文案（例如 "你的名字 (2016)" 或普通关键词）
  const contextLabel = useMemo(() => {
    if (!activeParams) return ''
    if (activeParams.title) {
      return activeParams.year ? `${activeParams.title} (${activeParams.year})` : activeParams.title
    }
    if (activeParams.keyword) return activeParams.keyword
    if (activeParams.mediaId) return activeParams.mediaId
    return ''
  }, [activeParams])

  const currentRuleLabel = isNoFilterRule(activeRuleGroups)
    ? '不过滤'
    : activeRuleGroups
      ? activeRuleGroups
      : '默认规则'

  const canResearch = Boolean(activeParams && hasSearchTarget(activeParams))
  const visibleRejected = rejectedResults.slice(0, rejectedVisibleCount)
  const remainingRejected = Math.max(0, rejectedResults.length - visibleRejected.length)

  return (
    <div className="space-y-3.5">
      {/* ==================== 第 1 层：页头 + 轻量命中/过滤摘要合一（消除常驻诊断大条） ==================== */}
      <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex items-center gap-2 flex-wrap min-w-0">
          <h1 className="text-[20px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] leading-7 shrink-0">
            站点资源
          </h1>

          {contextLabel && (
            <Badge
              tone="accent"
              title={privacyMode ? undefined : contextLabel}
              className="max-w-[240px] truncate text-[12px] px-2 py-0.5 mp-privacy"
            >
              {contextLabel}
            </Badge>
          )}
          {activeParams?.season && (
            <Badge tone="neutral">S{String(activeParams.season).padStart(2, '0')}</Badge>
          )}
          {selectedSiteIds.length > 0 && (
            <Badge tone="neutral">{selectedSiteIds.length} 站</Badge>
          )}

          {/* 命中 / 已过滤 / 诊断入口直接并入页头，不再额外占一整条横栏 */}
          {(results.length > 0 || progress.sites.length > 0) && (
            <>
              <span aria-hidden="true" className="hidden sm:inline-block h-3.5 w-px bg-[var(--border-subtle)]" />
              <div className="flex items-center gap-1.5 flex-wrap text-xs">
                <StatusDot status={searching ? 'accent' : 'ok'} pulse={searching} />
                <span className="inline-flex items-center h-[22px] px-2 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-primary)] font-medium tabular-nums">
                  命中 {results.length}
                </span>
                {filteredSorted.length !== results.length && (
                  <span className="inline-flex items-center h-[22px] px-2 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] tabular-nums">
                    展示 {filteredSorted.length}
                  </span>
                )}
                {rejectedResults.length > 0 && (
                  <label className="inline-flex items-center gap-1.5 h-[22px] pl-2 pr-1 rounded-[6px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] cursor-pointer select-none tabular-nums">
                    <ShieldAlert className="h-3 w-3 shrink-0" />
                    <span>已过滤 {rejectedResults.length}</span>
                    <Switch
                      checked={showRejected}
                      aria-label="查看已过滤资源"
                      onCheckedChange={checked => {
                        setShowRejected(checked)
                        if (!checked) setRejectedVisibleCount(REJECTED_BATCH_SIZE)
                      }}
                    />
                  </label>
                )}
                <button
                  type="button"
                  aria-label="查看搜索诊断"
                  onClick={() => setDiagExpanded(true)}
                  className="inline-flex items-center gap-0.5 h-[22px] px-1.5 rounded-[6px] mp-touch-target text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] transition-colors cursor-pointer"
                >
                  <span>诊断</span>
                  <ChevronRight className="h-3 w-3" />
                </button>
              </div>
            </>
          )}
        </div>

        {/* 右侧动作组：停止态 / 批量态 / 常态 */}
        {batchMode ? (
          <div className="mp-batch-bar flex items-center gap-1.5 flex-wrap shrink-0 py-1.5 px-2.5">
            <Button
              size="xs"
              variant="ghost"
              onClick={() => {
                if (selectedKeys.length === visibleSelectableContexts.length && visibleSelectableContexts.length > 0) {
                  setSelectedKeys([])
                } else {
                  setSelectedKeys(visibleSelectableContexts.map(e => e.key))
                }
              }}
            >
              {selectedKeys.length === visibleSelectableContexts.length && visibleSelectableContexts.length > 0
                ? '清空'
                : '全选'}
            </Button>
            <Button
              size="xs"
              variant="primary"
              disabled={selectedKeys.length === 0}
              onClick={handleBatchDownload}
            >
              <Download className="h-3 w-3" />
              批量下载 ({selectedKeys.length})
            </Button>
            <Button
              size="xs"
              variant="ghost"
              onClick={() => {
                setBatchMode(false)
                setSelectedKeys([])
              }}
            >
              退出
            </Button>
          </div>
        ) : (
          <div className="flex items-center gap-1.5 flex-wrap shrink-0">
            {/* 过滤规则组快切重搜下拉 */}
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={searching || !canResearch}
                  className={cn(
                    isNoFilterRule(activeRuleGroups)
                      ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)] hover:bg-[var(--status-warn-soft)]'
                      : activeRuleGroups
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] hover:bg-[var(--accent-soft)]'
                        : '',
                  )}
                >
                  <Filter className="h-3.5 w-3.5" />
                  <span className="max-w-[120px] truncate">{currentRuleLabel}</span>
                  <ChevronDown className="h-3 w-3 opacity-70" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-[208px]">
                <div className="px-2.5 py-1 text-[11px] font-medium text-[var(--fg-muted)]">过滤规则快切重搜</div>
                <DropdownMenuItem onSelect={() => handleRuleSwitch('')} className="justify-between">
                  <span>按默认规则重搜</span>
                  {activeRuleGroups === '' && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                </DropdownMenuItem>
                <DropdownMenuItem
                  onSelect={() => handleRuleSwitch(SEARCH_RULE_NONE_TOKEN)}
                  className="justify-between"
                >
                  <span className="text-[var(--status-warn)]">不过滤重搜（全部显示）</span>
                  {isNoFilterRule(activeRuleGroups) && <Check className="h-3.5 w-3.5 text-[var(--status-warn)]" />}
                </DropdownMenuItem>
                {ruleProfiles.length > 0 && (
                  <>
                    <DropdownMenuSeparator />
                    <div className="px-2.5 py-1 text-[11px] font-medium text-[var(--fg-muted)]">过滤规则组（L1-L3）</div>
                    {ruleProfiles.map(group => (
                      <DropdownMenuItem
                        key={group.name}
                        onSelect={() => handleRuleSwitch(group.name)}
                        className="justify-between"
                      >
                        <span className="truncate">{group.name}</span>
                        {activeRuleGroups === group.name && (
                          <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                        )}
                      </DropdownMenuItem>
                    ))}
                  </>
                )}
                <DropdownMenuSeparator />
                <DropdownMenuItem onSelect={() => setSiteDialogOpen(true)}>
                  <SlidersHorizontal className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <span>自定义站点与规则...</span>
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>

            {/* 选站重搜按钮 */}
            <Button
              size="sm"
              variant="secondary"
              disabled={searching || !canResearch}
              title={
                searching
                  ? '正在检索中...'
                  : !canResearch
                    ? '输入关键词或从探索页选片后可指定站点重搜'
                    : '指定站点与过滤规则重新搜索'
              }
              onClick={() => setSiteDialogOpen(true)}
            >
              <SlidersHorizontal className="h-3.5 w-3.5" />
              <span>选站</span>
            </Button>

            {/* 批量选择 */}
            <Button
              size="sm"
              variant="secondary"
              aria-label="批量选择资源"
              className="mp-touch-target"
              disabled={filteredSorted.length === 0}
              onClick={() => setBatchMode(true)}
            >
              <CheckSquare className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">批量</span>
            </Button>

            {/* 卡片 / 列表双视图切换 */}
            <div className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px] rounded-lg">
              <button
                type="button"
                aria-label="卡片视图"
                title="卡片视图"
                onClick={() => persistViewType('card')}
                className={cn(
                  'h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center transition-colors cursor-pointer',
                  viewType === 'card'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--accent-text)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)]',
                )}
              >
                <LayoutGrid className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                aria-label="列表视图"
                title="列表视图"
                onClick={() => persistViewType('row')}
                className={cn(
                  'h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center transition-colors cursor-pointer',
                  viewType === 'row'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--accent-text)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)]',
                )}
              >
                <List className="h-3.5 w-3.5" />
              </button>
            </div>

            {/* 搜索中显示「停止」，常态原位显示「重新搜索」，避免移动端多出一个按钮折成孤岛 */}
            {searching ? (
              <Button variant="danger" size="sm" onClick={stopSearch}>
                <Square className="h-3.5 w-3.5" />
                停止
              </Button>
            ) : (
              <Button
                size="icon"
                variant="secondary"
                title="重新搜索"
                aria-label="重新搜索"
                disabled={!canResearch}
                onClick={handleRefreshSearch}
              >
                <RefreshCw className="h-3.5 w-3.5" />
              </Button>
            )}
          </div>
        )}
      </div>

      {/* ==================== 单行紧凑 SSE 流式搜索进度条（默认折叠逐站明细） ==================== */}
      {searching && (
        <div className="mp-well px-3.5 py-2.5 space-y-2">
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-2.5 min-w-0">
              <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-text)] shrink-0" />
              <span className="text-xs font-medium text-[var(--fg-primary)] truncate">
                {progress.text || '正在检索站点...'}
              </span>
              {progress.sites.length > 0 && (
                <button
                  type="button"
                  onClick={() => setProgressSitesOpen(v => !v)}
                  className="mp-touch-target inline-flex items-center gap-0.5 text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer shrink-0 tabular-nums"
                >
                  <span>
                    {progress.sites.filter(s => s.status === 'done' || s.status === 'error').length}/{progress.sites.length} 站
                  </span>
                  {progress.sites.some(s => s.status === 'error') && (
                    <span className="text-[var(--status-err)] ml-0.5">
                      · {progress.sites.filter(s => s.status === 'error').length} 异常
                    </span>
                  )}
                  <ChevronDown className={cn('h-3 w-3 transition-transform', progressSitesOpen && 'rotate-180')} />
                </button>
              )}
            </div>
            <div className="flex items-center gap-2 shrink-0 text-xs tabular-nums">
              <span className="text-[var(--fg-muted)]">{results.length} 条</span>
              <span className="font-semibold text-[var(--accent-text)]">{Math.round(progress.percent)}%</span>
            </div>
          </div>

          <ProgressBar value={progress.percent} tone="accent" />

          {progressSitesOpen && progress.sites.length > 0 && (
            <div className="flex flex-wrap gap-1.5 pt-1">
              {progress.sites.map(st => (
                <span
                  key={st.site_name}
                  className={cn(
                    'inline-flex items-center gap-1 rounded-[5px] px-2 py-0.5 text-[11px] tabular-nums',
                    st.status === 'error'
                      ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                      : st.status === 'done'
                        ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                  )}
                >
                  <span className="mp-privacy">{st.site_name}</span>
                  <span>· {st.count}</span>
                </span>
              ))}
            </div>
          )}
        </div>
      )}

      {/* ==================== 多维度级联筛选与排序条 ==================== */}
      {passedResults.length > 0 && (
        <TorrentFilterBar
          totalCount={filteredSorted.length}
          filterForm={filterForm}
          filterOptions={filterOptions}
          sortField={sortField}
          sortOrder={sortOrder}
          onSortFieldChange={persistSortField}
          onSortOrderChange={persistSortOrder}
          onToggleFilterValue={handleToggleFilterValue}
          onSelectAllDimension={handleSelectAllDimension}
          onClearDimension={handleClearDimension}
          onClearAllFilters={handleClearAllFilters}
        />
      )}

      {/* ==================== 主搜索结果区（双视图 + 骨架屏 + 空态） ==================== */}
      {(searching || cacheLoading) && filteredSorted.length === 0 ? (
        viewType === 'card' ? (
          <ProgressiveGrid minItemWidth={300} gap={16} className="items-stretch">
            {Array.from({ length: 6 }).map((_, i) => (
              <Skeleton key={i} className="h-[188px] w-full rounded-xl" />
            ))}
          </ProgressiveGrid>
        ) : (
          <div className="space-y-2.5">
            {Array.from({ length: 6 }).map((_, i) => (
              <Skeleton key={i} className="h-[106px] w-full rounded-xl" />
            ))}
          </div>
        )
      ) : searchError && results.length === 0 ? (
        <QueryErrorState
          title={hasUrlTarget ? '资源搜索失败' : '加载上次搜索缓存失败'}
          error={searchError}
          onRetry={handleRetrySearch}
        />
      ) : filteredSorted.length === 0 ? (
        <Surface>
          <EmptyState
            icon={<Search className="h-8 w-8" />}
            title={
              passedResults.length > 0
                ? '没有符合当前筛选条件的资源'
                : results.length > 0
                  ? '全部命中资源已被当前规则过滤'
                  : hasNoActiveSites
                    ? '尚未配置可用索引站点'
                    : '暂无搜索结果'
            }
            description={
              passedResults.length > 0
                ? '尝试清除部分维度筛选条件，或切换到其他站点/分辨率'
                : results.length > 0
                  ? '可开启上方「查看已过滤资源」核对拦截原因，或切换为「不过滤重搜」'
                  : hasNoActiveSites
                    ? '请先前往站点管理添加并启用至少一个 PT/BT 站点后再执行检索'
                    : '输入关键词直接搜种，或前往探索页选片'
            }
            action={
              passedResults.length > 0 ? (
                <Button variant="secondary" size="sm" onClick={handleClearAllFilters}>
                  清除筛选
                </Button>
              ) : results.length > 0 ? (
                <div className="flex items-center gap-2 flex-wrap justify-center">
                  {canResearch && !isNoFilterRule(activeRuleGroups) && (
                    <Button
                      variant="primary"
                      size="sm"
                      onClick={() => handleRuleSwitch(SEARCH_RULE_NONE_TOKEN)}
                    >
                      不过滤重搜
                    </Button>
                  )}
                  <Button variant="secondary" size="sm" onClick={() => setShowRejected(true)}>
                    查看已过滤资源 ({rejectedResults.length})
                  </Button>
                </div>
              ) : (
                <div className="flex flex-col items-center gap-3 w-full max-w-md">
                  <form
                    className="flex items-center gap-2 w-full"
                    onSubmit={e => {
                      e.preventDefault()
                      const q = quickQuery.trim()
                      if (!q) return
                      navigate(`/resource?keyword=${encodeURIComponent(q)}&area=title`)
                    }}
                  >
                    <SearchInput
                      size="sm"
                      value={quickQuery}
                      onValueChange={setQuickQuery}
                      placeholder="输入关键词直搜站点资源..."
                      aria-label="站点资源关键词"
                      className="flex-1"
                    />
                    {/* 空输入禁用态改为中性次级底 + 次要文字，避免主色 45% 透明在亮色下塌成 1.36:1 */}
                    <Button
                      type="submit"
                      variant="primary"
                      size="sm"
                      disabled={!quickQuery.trim()}
                      className="disabled:opacity-100 disabled:bg-[var(--tile-bg)] disabled:text-[var(--fg-secondary)] disabled:[box-shadow:none]"
                    >
                      检索
                    </Button>
                  </form>
                  <div className="flex items-center gap-2">
                    <Button variant="secondary" size="sm" onClick={() => navigate('/discover')}>
                      <Compass className="h-3.5 w-3.5" />
                      去探索影视
                    </Button>
                    <Button variant={hasNoActiveSites ? 'primary' : 'ghost'} size="sm" onClick={() => navigate('/sites')}>
                      {hasNoActiveSites ? '前往配置站点' : '按站点浏览'}
                    </Button>
                  </div>
                </div>
              )
            }
          />
        </Surface>
      ) : viewType === 'card' ? (
        <div className="space-y-3">
          <ProgressiveGrid minItemWidth={300} gap={16} className="items-stretch">
            {visibleCards.map((group, idx) => {
              const key = getTorrentUniqueKey(group.primary, idx)
              const isDownloaded = Boolean(
                group.primary.torrent_info.enclosure && downloadedEnclosures.has(group.primary.torrent_info.enclosure),
              )
              return (
                <TorrentCard
                  key={group.key}
                  ctx={group.primary}
                  more={group.more}
                  batchMode={batchMode}
                  selected={selectedKeys.includes(key)}
                  isDownloaded={isDownloaded}
                  downloading={false}
                  traceExpanded={Boolean(expandedTraces[key])}
                  onSelectToggle={() => toggleSelectKey(key)}
                  onDownload={ctx => openSingleDownloadDialog(ctx)}
                  onToggleTrace={() => toggleTraceExpand(key)}
                  onOpenMoreSources={() =>
                    setMoreSourcesModal({
                      title: getTorrentMediaTitle(group.primary),
                      items: [group.primary, ...group.more],
                    })
                  }
                />
              )
            })}
          </ProgressiveGrid>
          {remainingCards > 0 && (
            <div className="flex justify-center pt-1">
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setVisibleCount(c => c + RESULT_BATCH_SIZE)}
              >
                加载更多结果（剩余 {remainingCards} 条）
              </Button>
            </div>
          )}
        </div>
      ) : (
        <div className="space-y-2.5">
          {visibleRows.map((ctx, idx) => {
            const key = getTorrentUniqueKey(ctx, idx)
            const isDownloaded = Boolean(
              ctx.torrent_info.enclosure && downloadedEnclosures.has(ctx.torrent_info.enclosure),
            )
            return (
              <TorrentRowItem
                key={key}
                ctx={ctx}
                batchMode={batchMode}
                selected={selectedKeys.includes(key)}
                isDownloaded={isDownloaded}
                downloading={false}
                traceExpanded={Boolean(expandedTraces[key])}
                onSelectToggle={() => toggleSelectKey(key)}
                onDownload={c => openSingleDownloadDialog(c)}
                onToggleTrace={() => toggleTraceExpand(key)}
              />
            )
          })}
          {remainingRows > 0 && (
            <div className="flex justify-center pt-1">
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setVisibleCount(c => c + RESULT_BATCH_SIZE)}
              >
                加载更多结果（剩余 {remainingRows} 条）
              </Button>
            </div>
          )}
        </div>
      )}

      {/* ==================== 已过滤资源降噪区（分页每批 24 条） ==================== */}
      {showRejected && rejectedResults.length > 0 && (
        <div className="mp-well p-4 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 text-xs font-semibold text-[var(--fg-secondary)]">
              <ShieldAlert className="h-4 w-4 text-[var(--status-warn)]" />
              <span>已过滤资源 · 硬门槛拦截（L1）</span>
              <Badge tone="warn">{rejectedResults.length}</Badge>
            </div>
            <Button size="xs" variant="ghost" onClick={() => setShowRejected(false)}>
              收起
            </Button>
          </div>

          {viewType === 'card' ? (
            <ProgressiveGrid minItemWidth={300} gap={14} className="items-stretch">
              {visibleRejected.map((ctx, idx) => {
                const key = `rej-${getTorrentUniqueKey(ctx, idx)}`
                const isDownloaded = Boolean(
                  ctx.torrent_info.enclosure && downloadedEnclosures.has(ctx.torrent_info.enclosure),
                )
                return (
                  <TorrentCard
                    key={key}
                    ctx={ctx}
                    rejectedStyle
                    isDownloaded={isDownloaded}
                    downloading={false}
                    traceExpanded={Boolean(expandedTraces[key])}
                    onDownload={c => openSingleDownloadDialog(c)}
                    onToggleTrace={() => toggleTraceExpand(key)}
                  />
                )
              })}
            </ProgressiveGrid>
          ) : (
            <div className="space-y-2">
              {visibleRejected.map((ctx, idx) => {
                const key = `rej-${getTorrentUniqueKey(ctx, idx)}`
                const isDownloaded = Boolean(
                  ctx.torrent_info.enclosure && downloadedEnclosures.has(ctx.torrent_info.enclosure),
                )
                return (
                  <TorrentRowItem
                    key={key}
                    ctx={ctx}
                    rejectedStyle
                    isDownloaded={isDownloaded}
                    downloading={false}
                    traceExpanded={Boolean(expandedTraces[key])}
                    onDownload={c => openSingleDownloadDialog(c)}
                    onToggleTrace={() => toggleTraceExpand(key)}
                  />
                )
              })}
            </div>
          )}

          {remainingRejected > 0 && (
            <div className="flex justify-center pt-1">
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setRejectedVisibleCount(c => c + REJECTED_BATCH_SIZE)}
              >
                加载更多已过滤资源（剩余 {remainingRejected} 条）
              </Button>
            </div>
          )}
        </div>
      )}

      {/* 同源更多站点弹窗 */}
      <MoreSourcesDialog
        open={Boolean(moreSourcesModal)}
        onOpenChange={open => (!open ? setMoreSourcesModal(null) : undefined)}
        title={moreSourcesModal?.title || ''}
        items={moreSourcesModal?.items || []}
        downloadedSet={downloadedEnclosures}
        downloadingKey={null}
        onDownload={ctx => openSingleDownloadDialog(ctx)}
      />

      {/* 1:1 复刻老 Neo 添加下载弹窗（单条 / 批量共用） */}
      <AddDownloadDialog
        open={downloadDialogItems.length > 0}
        onOpenChange={open => {
          if (!open) {
            setDownloadDialogItems([])
            setDownloadDialogFromBatch(false)
          }
        }}
        items={downloadDialogItems}
        onSuccess={handleDownloadSuccess}
      />

      {/* 搜索诊断详情弹窗（取代常驻诊断大条） */}
      <Dialog open={diagExpanded} onOpenChange={setDiagExpanded}>
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>搜索诊断</DialogTitle>
          </DialogHeader>
          <DialogBody className="space-y-4 text-xs">
            <div className="flex flex-wrap items-center gap-2">
              <Badge tone="neutral">规则：{currentRuleLabel}</Badge>
              <Badge tone="accent">命中 {results.length}</Badge>
              <Badge tone="ok">展示 {filteredSorted.length}</Badge>
              {rejectedResults.length > 0 && <Badge tone="warn">已过滤 {rejectedResults.length}</Badge>}
            </div>

            <div className="space-y-2">
              <div className="text-[11px] font-semibold text-[var(--fg-muted)]">各站点命中分布</div>
              {diagnosticsSummary.sites.length === 0 ? (
                <div className="text-[var(--fg-muted)]">暂无站点统计</div>
              ) : (
                <div className="flex flex-wrap gap-1.5">
                  {diagnosticsSummary.sites.map(([site, count]) => (
                    <span
                      key={site}
                      className="inline-flex items-center gap-1.5 h-6 px-2 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] tabular-nums"
                    >
                      <span className="font-medium text-[var(--fg-primary)] mp-privacy">{site}</span>
                      <span className="text-[11px] text-[var(--fg-muted)]">{count}</span>
                    </span>
                  ))}
                </div>
              )}
            </div>

            <div className="space-y-2">
              <div className="text-[11px] font-semibold text-[var(--fg-muted)]">硬门槛拦截原因（L1）</div>
              {diagnosticsSummary.reasons.length === 0 ? (
                <div className="text-[var(--fg-muted)]">无拦截记录</div>
              ) : (
                <div className="flex flex-wrap gap-1.5">
                  {diagnosticsSummary.reasons.map(([reason, count]) => (
                    <span
                      key={reason}
                      className="inline-flex items-center gap-1.5 h-6 px-2 rounded-[6px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] tabular-nums"
                    >
                      <span className="truncate max-w-[260px]">{reason}</span>
                      <span className="text-[11px] font-semibold">{count}</span>
                    </span>
                  ))}
                </div>
              )}
            </div>
          </DialogBody>
        </DialogContent>
      </Dialog>

      {/* 选站与过滤规则重搜弹窗 */}
      <SearchSiteDialog
        open={siteDialogOpen}
        onOpenChange={setSiteDialogOpen}
        initialSiteIds={selectedSiteIds}
        initialRuleGroups={activeRuleGroups}
        onConfirm={handleSiteDialogConfirm}
      />
    </div>
  )
}
