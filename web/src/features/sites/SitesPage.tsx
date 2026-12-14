import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  BarChart3,
  Check,
  ChevronDown,
  CloudDownload,
  FileJson,
  Filter,
  Globe,
  LayoutGrid,
  MoreHorizontal,
  Plus,
  RefreshCw,
  Settings,
  Sprout,
  Table2,
  Upload,
  X,
} from 'lucide-react'
import {
  Button,
  ConfirmDialog,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  HeaderTab,
  ProgressBar,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
  SegmentedControl,
  Skeleton,
  cn,
  formatBytes,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type {
  SearchResultContext,
  SiteItem,
  SiteStatisticItem,
  SiteUserDataItem,
} from '@/lib/api/types'
import { AddDownloadDialog } from '@/features/search/AddDownloadDialog'
import { SiteCard } from './SiteCard'
import { SiteTableView } from './SiteTableView'
import { SiteResourceDialog } from './SiteResourceDialog'
import {
  SiteEditDialog,
  SiteExportDialog,
  SiteImportDialog,
  SiteStatsDialog,
} from './SiteEditDialog'
import { SiteSettingsTab } from './SiteSettingsTab'
import {
  SITE_STATUS_FILTER_OPTIONS,
  getApiFailureMessage,
  getConnectionStatus,
  getSiteResourceItemKey,
  parseSiteNote,
  type DownloaderClientOption,
  type SiteFormDraft,
  type SiteStatusFilter,
  type SiteTypeFilter,
  type SiteViewMode,
} from './siteHelpers'

const SITE_VIEW_STORAGE_KEY = 'mp-neo-site-view-mode'

function loadSiteViewMode(): SiteViewMode {
  try {
    return window.localStorage?.getItem(SITE_VIEW_STORAGE_KEY) === 'table' ? 'table' : 'card'
  } catch {
    return 'card'
  }
}

export default function SitesPage() {
  const qc = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  const activeTab: 'list' | 'setting' = searchParams.get('tab') === 'setting' ? 'setting' : 'list'
  const settingsConfirmLeaveRef = useRef<((proceed: () => void) => void) | null>(null)

  const handleRegisterSettingsConfirmLeave = useCallback((fn: ((proceed: () => void) => void) | null) => {
    settingsConfirmLeaveRef.current = fn
  }, [])

  const applyActiveTab = (tab: string) => {
    const next = new URLSearchParams(searchParams)
    if (tab === 'setting') next.set('tab', 'setting')
    else next.delete('tab')
    setSearchParams(next, { replace: true })
  }

  const setActiveTab = (tab: string) => {
    if (tab === activeTab) return
    if (activeTab === 'setting' && settingsConfirmLeaveRef.current) {
      settingsConfirmLeaveRef.current(() => applyActiveTab(tab))
      return
    }
    applyActiveTab(tab)
  }

  // 列表视图、筛选与按需排序模式（默认卡片视图，默认关闭拖拽排序防误触）
  const [viewMode, setViewMode] = useState<SiteViewMode>(loadSiteViewMode)
  const [statusFilter, setStatusFilter] = useState<SiteStatusFilter>('all')
  const [typeFilter, setTypeFilter] = useState<SiteTypeFilter>('all')
  const [searchQuery, setSearchQuery] = useState('')
  const [sortMode, setSortMode] = useState(false)
  const [mobileFiltersOpen, setMobileFiltersOpen] = useState(false)
  const [selectedIds, setSelectedIds] = useState<Set<number>>(new Set())

  // 弹窗状态
  const [resourceSite, setResourceSite] = useState<SiteItem | null>(null)
  const [editing, setEditing] = useState<SiteFormDraft | null>(null)
  const [savingMode, setSavingMode] = useState<'save' | 'saveAndTest' | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<SiteItem | null>(null)
  const [statsDialogOpen, setStatsDialogOpen] = useState(false)
  const [exportDialogOpen, setExportDialogOpen] = useState(false)
  const [importDialogOpen, setImportDialogOpen] = useState(false)
  const [downloadItems, setDownloadItems] = useState<SearchResultContext[]>([])
  const [downloadedEnclosures, setDownloadedEnclosures] = useState<Set<string>>(new Set())
  const [lastDownloadedBatch, setLastDownloadedBatch] = useState<{ seq: number; keys: string[] } | null>(null)

  // 单站与批量操作态
  const [testingId, setTestingId] = useState<number | null>(null)
  const [syncingId, setSyncingId] = useState<number | null>(null)
  const [resettingCircuitDomain, setResettingCircuitDomain] = useState<string | null>(null)
  const [batchTesting, setBatchTesting] = useState(false)
  const [batchTestProgress, setBatchTestProgress] = useState<{
    total: number
    done: number
    ok: number
    fail: number
  } | null>(null)
  const [batchTestAlert, setBatchTestAlert] = useState<{ ok: number; fail: number } | null>(null)

  // 拖拽状态
  const [draggedId, setDraggedId] = useState<number | null>(null)
  const [dragOverId, setDragOverId] = useState<number | null>(null)
  const [optimisticOrder, setOptimisticOrder] = useState<SiteItem[] | null>(null)

  const handleViewModeChange = (mode: SiteViewMode) => {
    setViewMode(mode)
    setSelectedIds(new Set())
    if (mode === 'table') setSortMode(false)
    try {
      window.localStorage?.setItem(SITE_VIEW_STORAGE_KEY, mode)
    } catch {
      // 忽略存储异常
    }
  }

  // ==================== 数据查询 ====================

  const sitesQ = useQuery({
    queryKey: ['sites'],
    queryFn: async () => {
      const res = await api.get<SiteItem[] | { data?: SiteItem[] }>('site/', { reveal: '1' })
      return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
    },
  })

  const statQ = useQuery({
    queryKey: ['sites', 'statistic'],
    queryFn: async () => {
      try {
        const res = await api.get<SiteStatisticItem[] | { data?: SiteStatisticItem[] }>('site/statistic')
        return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      } catch {
        return []
      }
    },
  })

  const userDataQ = useQuery({
    queryKey: ['sites', 'userdata'],
    queryFn: async () => {
      try {
        const res = await api.get<SiteUserDataItem[] | { data?: SiteUserDataItem[] }>('site/userdata/latest')
        return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      } catch {
        return []
      }
    },
  })

  const downloadersQ = useQuery({
    queryKey: ['sites', 'downloaders'],
    queryFn: async () => {
      try {
        const res = await api.get<DownloaderClientOption[] | { data?: DownloaderClientOption[] }>('download/clients')
        return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      } catch {
        return []
      }
    },
    enabled: Boolean(editing),
    staleTime: 60_000,
  })

  const sites = useMemo(() => {
    if (optimisticOrder) return optimisticOrder
    return [...(sitesQ.data || [])].sort((a, b) => (a.pri ?? 999) - (b.pri ?? 999))
  }, [sitesQ.data, optimisticOrder])

  const statMap = useMemo(() => {
    const m = new Map<string, SiteStatisticItem>()
    for (const st of statQ.data || []) {
      if (st.domain) m.set(st.domain, st)
    }
    return m
  }, [statQ.data])

  const userDataMap = useMemo(() => {
    const m = new Map<string, SiteUserDataItem>()
    for (const u of userDataQ.data || []) {
      if (u.domain) m.set(u.domain, u)
    }
    return m
  }, [userDataQ.data])

  // 7 态计数
  const filterCounts = useMemo(() => {
    const c: Record<SiteStatusFilter, number> = {
      all: sites.length,
      active: 0,
      inactive: 0,
      connected: 0,
      slow: 0,
      failed: 0,
      unknown: 0,
    }
    for (const s of sites) {
      if (s.is_active === false) c.inactive += 1
      else c.active += 1
      c[getConnectionStatus(statMap.get(s.domain))] += 1
    }
    return c
  }, [sites, statMap])

  // 汇总全站资产指标（轻量微条 + 统计弹窗共用）
  const totals = useMemo(() => {
    let upload = 0
    let download = 0
    let seeding = 0
    let seedingSize = 0
    for (const u of userDataQ.data || []) {
      upload += u.upload || 0
      download += u.download || 0
      seeding += u.seeding || 0
      seedingSize += u.seeding_size || 0
    }
    return { upload, download, seeding, seedingSize }
  }, [userDataQ.data])

  const filteredSites = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    return sites.filter(s => {
      if (typeFilter === 'private' && s.public) return false
      if (typeFilter === 'public' && !s.public) return false
      if (statusFilter === 'active' && s.is_active === false) return false
      if (statusFilter === 'inactive' && s.is_active !== false) return false
      if (
        (statusFilter === 'connected' ||
          statusFilter === 'slow' ||
          statusFilter === 'failed' ||
          statusFilter === 'unknown') &&
        getConnectionStatus(statMap.get(s.domain)) !== statusFilter
      ) {
        return false
      }
      if (q) {
        const hit =
          (s.name || '').toLowerCase().includes(q) ||
          (s.domain || '').toLowerCase().includes(q) ||
          (s.url || '').toLowerCase().includes(q)
        if (!hit) return false
      }
      return true
    })
  }, [sites, typeFilter, statusFilter, searchQuery, statMap])

  // 筛选结果变化时自动清理不可见的僵尸选区
  useEffect(() => {
    const visibleIdSet = new Set(filteredSites.map(s => s.id))
    setSelectedIds(prev => {
      if (prev.size === 0) return prev
      let changed = false
      const next = new Set<number>()
      for (const id of prev) {
        if (visibleIdSet.has(id)) next.add(id)
        else changed = true
      }
      return changed ? next : prev
    })
  }, [filteredSites])

  // ==================== 写操作 ====================

  const cookieCloudAllMut = useMutation({
    mutationFn: async () => {
      const res = await api.post<unknown>('site/cookiecloud')
      const fail = getApiFailureMessage(res, 'CookieCloud 同步失败')
      if (fail) throw new Error(fail)
      return res
    },
    onSuccess: () => {
      toast.success('CookieCloud 同步完成')
      void qc.invalidateQueries({ queryKey: ['sites'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : 'CookieCloud 同步失败'),
  })

  const refreshAllUserDataMut = useMutation({
    mutationFn: async () => {
      const res = await api.post<unknown>('site/userdata/refresh')
      const fail = getApiFailureMessage(res, '刷新站点数据失败')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('站点流量数据已刷新')
      void qc.invalidateQueries({ queryKey: ['sites', 'userdata'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '刷新站点流量数据失败，请稍后重试'),
  })

  const resetCircuitMut = useMutation({
    mutationFn: async ({ domain }: { domain: string; label?: string }) => {
      setResettingCircuitDomain(domain)
      const res = await api.post<unknown>('site/circuit/reset', { domain })
      const fail = getApiFailureMessage(res, '解除站点熔断失败，请稍后重试')
      if (fail) throw new Error(fail)
    },
    onSuccess: (_, vars) => {
      toast.success(`已解除 ${vars.label || vars.domain} 熔断`)
      void qc.invalidateQueries({ queryKey: ['sites', 'statistic'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '解除站点熔断失败，请稍后重试'),
    onSettled: () => setResettingCircuitDomain(null),
  })

  const testSite = async (site: Pick<SiteItem, 'id' | 'name'>) => {
    setTestingId(site.id)
    try {
      const res = await api.get<{ success?: boolean; message?: string }>(`site/test/${site.id}`)
      if (res?.success === false) {
        toast.error(`${site.name}：${res.message || '连通性测试失败'}`)
      } else {
        toast.success(`${site.name} 连通正常`)
      }
      void qc.invalidateQueries({ queryKey: ['sites', 'statistic'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `${site.name} 测试失败`)
    } finally {
      setTestingId(null)
    }
  }

  const saveSiteMut = useMutation({
    mutationFn: async ({
      draft,
      rateLimitEnabled,
      testAfterSave = false,
    }: {
      draft: SiteFormDraft
      rateLimitEnabled: boolean
      testAfterSave?: boolean
    }) => {
      setSavingMode(testAfterSave ? 'saveAndTest' : 'save')
      const prevNote = parseSiteNote(draft)
      const payload: Record<string, unknown> = {
        ...draft,
        name: (draft.name || '').trim(),
        url: (draft.url || '').trim(),
        pri: Number(draft.pri) || 1,
        timeout: Number(draft.timeout) || 15,
        limit_interval: rateLimitEnabled ? Number(draft.limit_interval) || 0 : 0,
        limit_count: rateLimitEnabled ? Number(draft.limit_count) || 0 : 0,
        limit_seconds: rateLimitEnabled ? Number(draft.limit_seconds) || 0 : 0,
        is_active: draft.is_active !== false,
        proxy: Boolean(draft.proxy),
        render: Boolean(draft.render),
        public: Boolean(draft.public),
        note: prevNote,
      }
      if (!payload.name || !payload.url) {
        throw new Error('请填写站点名称与地址')
      }
      if (!payload.domain && typeof payload.url === 'string') {
        try {
          payload.domain = new URL(payload.url).hostname
        } catch {
          // 交由后端解析
        }
      }
      const res = draft.id
        ? await api.put<{ success?: boolean; message?: string; data?: SiteItem }>('site/', payload)
        : await api.post<{ success?: boolean; message?: string; data?: SiteItem }>('site/', payload)
      const fail = getApiFailureMessage(res, '保存站点失败')
      if (fail) throw new Error(fail)
      const savedSite =
        res && typeof res === 'object' && res.data && typeof res.data.id === 'number'
          ? res.data
          : draft.id
            ? { id: draft.id, name: String(payload.name) }
            : null
      return { savedSite, testAfterSave }
    },
    onSuccess: ({ savedSite, testAfterSave }) => {
      toast.success(testAfterSave ? '站点配置已保存，正在测活...' : '站点配置已保存')
      setEditing(null)
      void qc.invalidateQueries({ queryKey: ['sites'] })
      if (testAfterSave && savedSite?.id) {
        void testSite(savedSite)
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存站点配置失败，请检查参数后重试'),
    onSettled: () => setSavingMode(null),
  })

  const deleteSiteMut = useMutation({
    mutationFn: async (id: number) => {
      const res = await api.delete<unknown>(`site/${id}`)
      const fail = getApiFailureMessage(res, '删除站点失败')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('已删除站点')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['sites'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除站点失败，请稍后重试'),
  })

  const savePrioritiesMut = useMutation({
    mutationFn: async (ordered: SiteItem[]) => {
      const priorities = ordered.map((s, idx) => ({ id: s.id, pri: idx + 1 }))
      const res = await api.post<unknown>('site/priorities', priorities)
      const fail = getApiFailureMessage(res, '保存优先级失败')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('站点优先级已保存')
      setOptimisticOrder(null)
      void qc.invalidateQueries({ queryKey: ['sites'] })
    },
    onError: err => {
      toast.error(err instanceof Error ? err.message : '保存优先级失败')
      setOptimisticOrder(null)
    },
  })

  const syncSingleSite = async (site: SiteItem) => {
    setSyncingId(site.id)
    try {
      const payload = site.domain ? { domain: site.domain } : { site_id: site.id }
      const res = await api.post<unknown>('site/userdata/refresh', payload)
      const fail = getApiFailureMessage(res, '刷新失败')
      if (fail) {
        toast.error(`${site.name}：${fail}`)
      } else {
        toast.success(`${site.name} 数据已刷新`)
      }
      void qc.invalidateQueries({ queryKey: ['sites', 'userdata'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `刷新 ${site.name} 流量数据失败，请稍后重试`)
    } finally {
      setSyncingId(null)
    }
  }

  const runBatchTest = async (targets: SiteItem[]) => {
    if (targets.length === 0 || batchTesting) return
    setBatchTesting(true)
    setBatchTestAlert(null)
    const total = targets.length
    let done = 0
    let ok = 0
    let fail = 0
    setBatchTestProgress({ total, done: 0, ok: 0, fail: 0 })
    try {
      const queue = [...targets]
      const concurrency = Math.min(4, queue.length)
      await Promise.all(
        Array.from({ length: concurrency }).map(async () => {
          while (queue.length > 0) {
            const site = queue.shift()
            if (!site) break
            try {
              const res = await api.get<{ success?: boolean }>(`site/test/${site.id}`)
              if (res?.success === false) fail += 1
              else ok += 1
            } catch {
              fail += 1
            } finally {
              done += 1
              setBatchTestProgress({ total, done, ok, fail })
            }
          }
        }),
      )
      if (fail > 0) {
        toast.warning(`批量测活完成：正常 ${ok}，失败 ${fail}`, '可点击页面上方「筛选异常站点」快速排查')
        setBatchTestAlert({ ok, fail })
      } else {
        toast.success(`批量测活完成：全部 ${ok} 个站点正常`)
      }
      void qc.invalidateQueries({ queryKey: ['sites', 'statistic'] })
    } finally {
      setBatchTesting(false)
      setBatchTestProgress(null)
    }
  }

  const handleDropOnCard = (targetId: number) => {
    if (draggedId === null || draggedId === targetId) {
      setDraggedId(null)
      setDragOverId(null)
      return
    }
    const list = [...sites]
    const fromIdx = list.findIndex(s => s.id === draggedId)
    const toIdx = list.findIndex(s => s.id === targetId)
    if (fromIdx < 0 || toIdx < 0) return
    const [moved] = list.splice(fromIdx, 1)
    list.splice(toIdx, 0, moved)
    const reordered = list.map((s, idx) => ({ ...s, pri: idx + 1 }))
    setOptimisticOrder(reordered)
    setDraggedId(null)
    setDragOverId(null)
    savePrioritiesMut.mutate(reordered)
  }

  const handleMoveCard = (siteId: number, direction: 'up' | 'down') => {
    const list = [...sites]
    const fromIdx = list.findIndex(s => s.id === siteId)
    if (fromIdx < 0) return
    const toIdx = direction === 'up' ? fromIdx - 1 : fromIdx + 1
    if (toIdx < 0 || toIdx >= list.length) return
    const [moved] = list.splice(fromIdx, 1)
    list.splice(toIdx, 0, moved)
    const reordered = list.map((s, idx) => ({ ...s, pri: idx + 1 }))
    setOptimisticOrder(reordered)
    savePrioritiesMut.mutate(reordered)
  }

  const openCreateDialog = () => {
    setEditing({
      name: '',
      url: '',
      pri: sites.length + 1,
      timeout: 15,
      is_active: true,
      proxy: false,
      render: false,
      note: { sentinel_alert: true, cookiecloud_blacklist: false },
    })
  }

  const toggleQuickStatusFilter = (target: SiteStatusFilter) => {
    setSortMode(false)
    setStatusFilter(prev => (prev === target ? 'all' : target))
  }

  const activeStatusLabel =
    SITE_STATUS_FILTER_OPTIONS.find(o => o.value === statusFilter)?.label || '全部状态'

  const canDragSort = sortMode && viewMode === 'card' && statusFilter === 'all' && typeFilter === 'all' && !searchQuery.trim()
  const mobileActiveFilterCount = (statusFilter !== 'all' ? 1 : 0) + (typeFilter !== 'all' ? 1 : 0) + (sortMode ? 1 : 0)
  const selectedSites = useMemo(() => filteredSites.filter(s => selectedIds.has(s.id)), [filteredSites, selectedIds])

  const quickStatusItems: Array<{
    key: SiteStatusFilter
    label: string
    count: number
    dotCls: string
    activeCls: string
    alwaysShow?: boolean
  }> = [
    {
      key: 'connected',
      label: '正常',
      count: filterCounts.connected,
      dotCls: 'bg-[var(--status-ok)]',
      activeCls: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
      alwaysShow: true,
    },
    {
      key: 'slow',
      label: '较慢',
      count: filterCounts.slow,
      dotCls: 'bg-[var(--status-warn)]',
      activeCls: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
    },
    {
      key: 'failed',
      label: '异常',
      count: filterCounts.failed,
      dotCls: 'bg-[var(--status-err)]',
      activeCls: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
    },
    {
      key: 'unknown',
      label: '未测',
      count: filterCounts.unknown,
      dotCls: 'bg-[var(--fg-muted)]',
      activeCls: 'bg-[var(--tile-hover-bg)] text-[var(--fg-primary)]',
    },
    {
      key: 'inactive',
      label: '停用',
      count: filterCounts.inactive,
      dotCls: 'bg-[var(--fg-muted)]/60',
      activeCls: 'bg-[var(--tile-hover-bg)] text-[var(--fg-primary)]',
    },
  ]

  return (
    <div className="space-y-4">
      {/* 顶栏 Tab + 高频主动作 */}
      <HeaderTab
        value={activeTab}
        onChange={setActiveTab}
        items={[
          { value: 'list', label: '站点列表', icon: <Globe className="h-4 w-4" />, badge: sites.length },
          { value: 'setting', label: '站点配置', icon: <Settings className="h-4 w-4" /> },
        ]}
        append={
          <div className="flex items-center gap-1.5">
            <Button
              size="sm"
              variant="secondary"
              loading={cookieCloudAllMut.isPending}
              onClick={() => cookieCloudAllMut.mutate()}
              aria-label="CookieCloud 同步"
            >
              <CloudDownload className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">CookieCloud 同步</span>
            </Button>
            <Button size="sm" variant="primary" onClick={openCreateDialog}>
              <Plus className="h-3.5 w-3.5" />
              新增站点
            </Button>
          </div>
        }
      />

      {activeTab === 'list' ? (
        <div className="space-y-3.5">
          {/* 单层收敛工作栏：零站点时自动隐藏；移动端首行仅保留搜索框 + 筛选折叠按钮 */}
          {sites.length > 0 && (
            <div className="flex flex-col md:flex-row md:flex-wrap md:items-center md:justify-between gap-2">
              <div className="flex items-center gap-2 md:flex-none">
                <SearchInput
                  size="sm"
                  value={searchQuery}
                  onValueChange={setSearchQuery}
                  placeholder="搜索站点或域名..."
                  aria-label="搜索站点或域名"
                  className="flex-1 min-w-0 md:w-52"
                />
                <Button
                  type="button"
                  size="sm"
                  variant={mobileFiltersOpen || mobileActiveFilterCount > 0 ? 'tonal' : 'secondary'}
                  aria-expanded={mobileFiltersOpen}
                  aria-controls="sites-toolbar-controls"
                  onClick={() => setMobileFiltersOpen(v => !v)}
                  className="md:hidden shrink-0"
                >
                  <Filter className="h-3.5 w-3.5" />
                  <span>筛选</span>
                  {mobileActiveFilterCount > 0 && (
                    <span className="h-4 min-w-4 px-1 rounded bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[11px] font-semibold inline-flex items-center justify-center tabular-nums">
                      {mobileActiveFilterCount}
                    </span>
                  )}
                  <ChevronDown
                    className={cn(
                      'h-3 w-3 opacity-70 transition-transform duration-200',
                      mobileFiltersOpen && 'rotate-180',
                    )}
                  />
                </Button>
              </div>

              <div
                id="sites-toolbar-controls"
                className={cn(
                  'flex-1 flex-wrap items-center justify-between gap-2',
                  mobileFiltersOpen
                    ? 'flex mp-well p-2.5 md:bg-transparent md:border-0 md:p-0 md:rounded-none'
                    : 'hidden md:flex',
                )}
              >
                <div className="flex flex-wrap items-center gap-2">
                  {/* 7 态筛选收敛为带计数的下拉菜单 */}
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button
                        size="sm"
                        variant={statusFilter === 'all' ? 'secondary' : 'tonal'}
                        aria-label="状态筛选"
                      >
                        <Filter className="h-3.5 w-3.5" />
                        <span>{activeStatusLabel}</span>
                        {statusFilter !== 'all' && (
                          <span className="text-[11px] tabular-nums">({filterCounts[statusFilter]})</span>
                        )}
                        <ChevronDown className="h-3 w-3 opacity-70" />
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="start" className="min-w-44">
                      {SITE_STATUS_FILTER_OPTIONS.map(opt => (
                        <DropdownMenuItem
                          key={opt.value}
                          onClick={() => {
                            setStatusFilter(opt.value)
                            if (opt.value !== 'all') setSortMode(false)
                          }}
                          className="justify-between"
                        >
                          <span className="inline-flex items-center gap-2">
                            <Check
                              className={cn(
                                'h-3.5 w-3.5 text-[var(--accent-text)]',
                                statusFilter !== opt.value && 'opacity-0',
                              )}
                            />
                            {opt.label}
                          </span>
                          <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                            {filterCounts[opt.value]}
                          </span>
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuContent>
                  </DropdownMenu>

                  <SegmentedControl
                    size="sm"
                    ariaLabel="站点类型筛选"
                    value={typeFilter}
                    onValueChange={v => {
                      setTypeFilter(v)
                      if (v !== 'all') setSortMode(false)
                    }}
                    options={[
                      { value: 'all', label: '全部' },
                      { value: 'private', label: 'PT' },
                      { value: 'public', label: '公开' },
                    ]}
                  />
                </div>

                <div className="flex items-center gap-1.5 flex-wrap">
                  {selectedSites.length > 0 && viewMode === 'table' && (
                    <Button
                      size="sm"
                      variant="tonal"
                      loading={batchTesting}
                      onClick={() => void runBatchTest(selectedSites)}
                    >
                      <Activity className="h-3.5 w-3.5" />
                      测活已选 ({selectedSites.length})
                    </Button>
                  )}

                  <SegmentedControl
                    size="sm"
                    ariaLabel="站点视图模式"
                    value={viewMode}
                    onValueChange={handleViewModeChange}
                    options={[
                      { value: 'card', label: '卡片', icon: <LayoutGrid className="h-3.5 w-3.5" /> },
                      { value: 'table', label: '表格', icon: <Table2 className="h-3.5 w-3.5" /> },
                    ]}
                  />

                  {viewMode === 'card' && (
                    <Button
                      size="sm"
                      variant={sortMode ? 'tonal' : 'ghost'}
                      onClick={() => {
                        if (!sortMode && (statusFilter !== 'all' || typeFilter !== 'all' || searchQuery.trim())) {
                          setStatusFilter('all')
                          setTypeFilter('all')
                          setSearchQuery('')
                        }
                        setSortMode(v => !v)
                      }}
                      title="拖拽或点击按钮调整站点优先级"
                    >
                      <ArrowUpDown className="h-3.5 w-3.5" />
                      {sortMode ? '完成排序' : '排序'}
                    </Button>
                  )}

                  <Button
                    size="sm"
                    variant="ghost"
                    loading={refreshAllUserDataMut.isPending}
                    onClick={() => refreshAllUserDataMut.mutate()}
                    title="刷新全站流量与保种数据"
                  >
                    <RefreshCw className="h-3.5 w-3.5" />
                    <span className="hidden md:inline">刷新数据</span>
                  </Button>

                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button size="icon" variant="ghost" aria-label="更多操作" title="更多操作">
                        <MoreHorizontal className="h-4 w-4" />
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        disabled={batchTesting || filteredSites.length === 0}
                        onClick={() => void runBatchTest(filteredSites.filter(s => s.is_active !== false))}
                      >
                        <Activity className="h-3.5 w-3.5" />
                        批量测活启用站点
                      </DropdownMenuItem>
                      <DropdownMenuItem onClick={() => setStatsDialogOpen(true)}>
                        <BarChart3 className="h-3.5 w-3.5" />
                        流量统计明细
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem onClick={() => setImportDialogOpen(true)}>
                        <Upload className="h-3.5 w-3.5" />
                        导入 JSON
                      </DropdownMenuItem>
                      <DropdownMenuItem onClick={() => setExportDialogOpen(true)}>
                        <FileJson className="h-3.5 w-3.5" />
                        导出 JSON
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>
              </div>
            </div>
          )}

          {/* 轻量全站汇总微条：左侧状态快筛按钮组 + 右侧流量统计弹窗入口 */}
          {sites.length > 0 && (
            <div className="mp-well px-2.5 py-1.5 flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 text-xs">
              <div className="flex items-center gap-1 flex-wrap" role="group" aria-label="按健康状态快速筛选">
                {quickStatusItems
                  .filter(item => item.alwaysShow || item.count > 0 || statusFilter === item.key)
                  .map(item => {
                    const active = statusFilter === item.key
                    return (
                      <button
                        key={item.key}
                        type="button"
                        aria-pressed={active}
                        onClick={() => toggleQuickStatusFilter(item.key)}
                        className={cn(
                          'mp-touch-target inline-flex items-center gap-1.5 h-6.5 px-2 rounded-md text-xs transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1',
                          active
                            ? cn(item.activeCls, 'font-medium')
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        <span className={cn('h-1.5 w-1.5 rounded-full shrink-0', item.dotCls)} aria-hidden="true" />
                        <span>{item.label}</span>
                        <strong className="tabular-nums font-semibold">{item.count}</strong>
                      </button>
                    )
                  })}
              </div>

              <button
                type="button"
                onClick={() => setStatsDialogOpen(true)}
                aria-label="查看站点流量统计明细"
                className="mp-touch-target px-2 py-1 rounded-md hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer flex items-center gap-3.5 flex-wrap text-xs tabular-nums mp-privacy focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
              >
                <span className="inline-flex items-center gap-1 text-[var(--fg-secondary)]">
                  <ArrowUp className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                  <strong className="text-[var(--fg-primary)]">{formatBytes(totals.upload)}</strong>
                </span>
                <span className="inline-flex items-center gap-1 text-[var(--fg-secondary)]">
                  <ArrowDown className="h-3 w-3 text-[var(--status-info)]" aria-hidden="true" />
                  <span>{formatBytes(totals.download)}</span>
                </span>
                <span className="inline-flex items-center gap-1 text-[var(--fg-secondary)]">
                  <Sprout className="h-3 w-3 text-[var(--fg-muted)]" aria-hidden="true" />
                  <span>
                    {totals.seeding} 种 · {formatBytes(totals.seedingSize)}
                  </span>
                </span>
              </button>
            </div>
          )}

          {/* 批量测活实时进度条 */}
          {batchTestProgress && (
            <div role="status" aria-live="polite" className="mp-well px-3.5 py-2.5 space-y-1.5 text-xs">
              <div className="flex items-center justify-between gap-2 tabular-nums">
                <span className="font-medium text-[var(--fg-primary)]">
                  正在批量测活 ({batchTestProgress.done} / {batchTestProgress.total})
                </span>
                <span className="text-[11px] text-[var(--fg-secondary)]">
                  正常 <strong className="text-[var(--status-ok)]">{batchTestProgress.ok}</strong>
                  {batchTestProgress.fail > 0 && (
                    <>
                      {' · '}失败 <strong className="text-[var(--status-err)]">{batchTestProgress.fail}</strong>
                    </>
                  )}
                </span>
              </div>
              <ProgressBar
                value={batchTestProgress.total > 0 ? (batchTestProgress.done / batchTestProgress.total) * 100 : 0}
                tone={batchTestProgress.fail > 0 ? 'warn' : 'accent'}
              />
            </div>
          )}

          {/* 批量测活含失败结果条：提供一键筛选「异常站点」入口 */}
          {batchTestAlert && batchTestAlert.fail > 0 && !batchTestProgress && (
            <div
              role="status"
              className="rounded-xl bg-[var(--status-warn-soft)] px-3.5 py-2 flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--status-warn)]"
            >
              <div className="flex items-center gap-2 min-w-0">
                <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
                <span className="tabular-nums">
                  批量测活发现 <strong>{batchTestAlert.fail}</strong> 个异常站点（正常 {batchTestAlert.ok}）
                </span>
              </div>
              <div className="flex items-center gap-1.5 shrink-0">
                <Button
                  size="xs"
                  variant="secondary"
                  onClick={() => {
                    setStatusFilter('failed')
                    setSortMode(false)
                    setBatchTestAlert(null)
                  }}
                >
                  筛选异常站点
                </Button>
                <Button
                  size="icon-xs"
                  variant="ghost"
                  aria-label="关闭测活提醒"
                  onClick={() => setBatchTestAlert(null)}
                >
                  <X className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>
          )}

          {/* 按需排序模式状态条（仅开启排序时出现） */}
          {sortMode && sites.length > 0 && (
            <div className="mp-well px-3.5 py-2 flex items-center justify-between gap-2 text-xs">
              <span className="text-[var(--fg-secondary)]">拖拽卡片或点击前移/后移按钮调整站点优先级，自动保存</span>
              <Button size="xs" variant="tonal" onClick={() => setSortMode(false)}>
                退出排序
              </Button>
            </div>
          )}

          {/* 站点主体区：默认卡片视图 / 可切紧凑表格视图 */}
          {sitesQ.isLoading ? (
            <ProgressiveGrid minItemWidth={296} gap={14}>
              {Array.from({ length: 8 }).map((_, i) => (
                <Skeleton key={i} className="h-[168px] rounded-xl" />
              ))}
            </ProgressiveGrid>
          ) : sitesQ.isError ? (
            <QueryErrorState
              title="加载站点列表失败"
              error={sitesQ.error}
              onRetry={() => void sitesQ.refetch()}
              retrying={sitesQ.isFetching}
            />
          ) : filteredSites.length === 0 ? (
            <div className="mp-card">
              <EmptyState
                icon={<Globe className="h-8 w-8" />}
                title={sites.length === 0 ? '暂无站点' : '无匹配站点'}
                description={
                  sites.length === 0
                    ? '可点击右上角「新增站点」手动配置，或通过 CookieCloud 一键同步站点'
                    : '可尝试清空关键词或切换筛选条件'
                }
                action={
                  sites.length > 0 ? (
                    <Button
                      size="sm"
                      variant="secondary"
                      onClick={() => {
                        setStatusFilter('all')
                        setTypeFilter('all')
                        setSearchQuery('')
                      }}
                    >
                      重置筛选
                    </Button>
                  ) : undefined
                }
              />
            </div>
          ) : viewMode === 'table' ? (
            <SiteTableView
              sites={filteredSites}
              statMap={statMap}
              userDataMap={userDataMap}
              selectedIds={selectedIds}
              testingId={testingId}
              syncingId={syncingId}
              resettingCircuitDomain={resettingCircuitDomain}
              onToggleSelect={id =>
                setSelectedIds(prev => {
                  const next = new Set(prev)
                  if (next.has(id)) next.delete(id)
                  else next.add(id)
                  return next
                })
              }
              onToggleSelectAll={() => {
                const all = filteredSites.every(s => selectedIds.has(s.id))
                setSelectedIds(all ? new Set() : new Set(filteredSites.map(s => s.id)))
              }}
              onOpenResource={setResourceSite}
              onTest={s => void testSite(s)}
              onSync={s => void syncSingleSite(s)}
              onEdit={setEditing}
              onDelete={setDeleteTarget}
              onResetCircuit={s => resetCircuitMut.mutate({ domain: s.domain, label: s.name })}
            />
          ) : (
            <ProgressiveGrid minItemWidth={296} gap={14}>
              {filteredSites.map((site, idx) => (
                <SiteCard
                  key={site.id}
                  site={site}
                  stat={statMap.get(site.domain)}
                  userData={userDataMap.get(site.domain)}
                  sortMode={canDragSort}
                  canMoveUp={idx > 0}
                  canMoveDown={idx < filteredSites.length - 1}
                  onMoveUp={() => handleMoveCard(site.id, 'up')}
                  onMoveDown={() => handleMoveCard(site.id, 'down')}
                  isDragging={draggedId === site.id}
                  isDragOver={dragOverId === site.id && draggedId !== site.id}
                  testing={testingId === site.id}
                  syncing={syncingId === site.id}
                  resettingCircuit={resettingCircuitDomain === site.domain}
                  onOpenResource={() => setResourceSite(site)}
                  onTest={() => void testSite(site)}
                  onSync={() => void syncSingleSite(site)}
                  onEdit={() => setEditing(site)}
                  onDelete={() => setDeleteTarget(site)}
                  onResetCircuit={() => resetCircuitMut.mutate({ domain: site.domain, label: site.name })}
                  onDragStart={e => {
                    if (!canDragSort) return
                    setDraggedId(site.id)
                    e.dataTransfer.effectAllowed = 'move'
                  }}
                  onDragOver={e => {
                    if (!canDragSort) return
                    e.preventDefault()
                    if (dragOverId !== site.id) setDragOverId(site.id)
                  }}
                  onDragLeave={() => {
                    if (dragOverId === site.id) setDragOverId(null)
                  }}
                  onDrop={e => {
                    if (!canDragSort) return
                    e.preventDefault()
                    handleDropOnCard(site.id)
                  }}
                  onDragEnd={() => {
                    setDraggedId(null)
                    setDragOverId(null)
                  }}
                />
              ))}
            </ProgressiveGrid>
          )}
        </div>
      ) : (
        <SiteSettingsTab
          stats={statQ.data || []}
          cookieCloudSyncing={cookieCloudAllMut.isPending}
          onTriggerCookieCloudSync={() => cookieCloudAllMut.mutate()}
          onRegisterConfirmLeave={handleRegisterSettingsConfirmLeave}
        />
      )}

      {/* 宽屏单站「站点资源」工作台大弹窗 */}
      <SiteResourceDialog
        site={resourceSite}
        userData={resourceSite ? userDataMap.get(resourceSite.domain) : undefined}
        downloadedEnclosures={downloadedEnclosures}
        lastDownloadedBatch={lastDownloadedBatch}
        onOpenChange={open => (!open ? setResourceSite(null) : undefined)}
        onEditSite={setEditing}
        onDownloadItems={items => setDownloadItems(items)}
      />

      {/* 新增 / 编辑站点弹窗 */}
      <SiteEditDialog
        editing={editing}
        stat={editing?.domain ? statMap.get(editing.domain) : undefined}
        downloaders={downloadersQ.data || []}
        saving={saveSiteMut.isPending}
        savingMode={savingMode}
        resettingCircuit={Boolean(editing?.domain && resettingCircuitDomain === editing.domain)}
        onChange={setEditing}
        onClose={() => setEditing(null)}
        onSave={(draft, rateLimitEnabled, options) =>
          saveSiteMut.mutate({ draft, rateLimitEnabled, testAfterSave: options?.testAfterSave })
        }
        onResetCircuit={domain => resetCircuitMut.mutate({ domain, label: editing?.name || domain })}
      />

      {/* 统计 / 导出 / 导入弹窗 */}
      <SiteStatsDialog
        open={statsDialogOpen}
        userDataList={userDataQ.data || []}
        totals={totals}
        onOpenChange={setStatsDialogOpen}
      />
      <SiteExportDialog open={exportDialogOpen} sites={sites} onOpenChange={setExportDialogOpen} />
      <SiteImportDialog
        open={importDialogOpen}
        existingSites={sites}
        onOpenChange={setImportDialogOpen}
        onImported={() => void qc.invalidateQueries({ queryKey: ['sites'] })}
      />

      {/* 推送下载确认弹窗 */}
      <AddDownloadDialog
        open={downloadItems.length > 0}
        onOpenChange={open => (!open ? setDownloadItems([]) : undefined)}
        items={downloadItems}
        defaultDownloader={resourceSite?.downloader || undefined}
        onSuccess={downloaded => {
          setDownloadedEnclosures(prev => {
            const next = new Set(prev)
            for (const item of downloaded) {
              if (item.torrent_info?.enclosure) next.add(item.torrent_info.enclosure)
            }
            return next
          })
          const doneKeys = downloaded.map(item => getSiteResourceItemKey(item))
          setLastDownloadedBatch(prev => ({
            seq: (prev?.seq || 0) + 1,
            keys: doneKeys,
          }))
        }}
      />

      {/* 删除站点确认弹窗 */}
      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={open => (!open ? setDeleteTarget(null) : undefined)}
        title="删除站点"
        description={deleteTarget ? `确认删除「${deleteTarget.name}」？此操作不可恢复。` : undefined}
        confirmText="删除站点"
        tone="danger"
        loading={deleteSiteMut.isPending}
        onConfirm={() => {
          if (deleteTarget) deleteSiteMut.mutate(deleteTarget.id)
        }}
      />
    </div>
  )
}
