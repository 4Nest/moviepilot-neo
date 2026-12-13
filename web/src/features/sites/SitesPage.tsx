import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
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

  const setActiveTab = (tab: string) => {
    const next = new URLSearchParams(searchParams)
    if (tab === 'setting') next.set('tab', 'setting')
    else next.delete('tab')
    setSearchParams(next, { replace: true })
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
  const [deleteTarget, setDeleteTarget] = useState<SiteItem | null>(null)
  const [statsDialogOpen, setStatsDialogOpen] = useState(false)
  const [exportDialogOpen, setExportDialogOpen] = useState(false)
  const [importDialogOpen, setImportDialogOpen] = useState(false)
  const [downloadItems, setDownloadItems] = useState<SearchResultContext[]>([])
  const [downloadedEnclosures, setDownloadedEnclosures] = useState<Set<string>>(new Set())

  // 单站与批量操作态
  const [testingId, setTestingId] = useState<number | null>(null)
  const [syncingId, setSyncingId] = useState<number | null>(null)
  const [batchTesting, setBatchTesting] = useState(false)

  // 拖拽状态
  const [draggedId, setDraggedId] = useState<number | null>(null)
  const [dragOverId, setDragOverId] = useState<number | null>(null)
  const [optimisticOrder, setOptimisticOrder] = useState<SiteItem[] | null>(null)

  const handleViewModeChange = (mode: SiteViewMode) => {
    setViewMode(mode)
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

  const saveSiteMut = useMutation({
    mutationFn: async ({ draft, rateLimitEnabled }: { draft: SiteFormDraft; rateLimitEnabled: boolean }) => {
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
        ? await api.put<unknown>('site/', payload)
        : await api.post<unknown>('site/', payload)
      const fail = getApiFailureMessage(res, '保存站点失败')
      if (fail) throw new Error(fail)
      return res
    },
    onSuccess: () => {
      toast.success('站点配置已保存')
      setEditing(null)
      void qc.invalidateQueries({ queryKey: ['sites'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存站点配置失败，请检查参数后重试'),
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

  const testSite = async (site: SiteItem) => {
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
    let ok = 0
    let fail = 0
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
            }
          }
        }),
      )
      toast.success(`批量测活完成：正常 ${ok}${fail > 0 ? `，异常 ${fail}` : ''}`)
      void qc.invalidateQueries({ queryKey: ['sites', 'statistic'] })
    } finally {
      setBatchTesting(false)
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

  const activeStatusLabel =
    SITE_STATUS_FILTER_OPTIONS.find(o => o.value === statusFilter)?.label || '全部状态'

  const canDragSort = sortMode && viewMode === 'card' && statusFilter === 'all' && typeFilter === 'all' && !searchQuery.trim()
  const mobileActiveFilterCount = (statusFilter !== 'all' ? 1 : 0) + (typeFilter !== 'all' ? 1 : 0) + (sortMode ? 1 : 0)
  const selectedSites = useMemo(() => filteredSites.filter(s => selectedIds.has(s.id)), [filteredSites, selectedIds])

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
                          <span className="font-mono text-[11px] tabular-nums">({filterCounts[statusFilter]})</span>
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
                          <span className="font-mono text-[11px] text-[var(--fg-muted)] tabular-nums">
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
                      { value: 'public', label: 'BT' },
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

          {/* 轻量全站资产汇总微条（点击直达统计弹窗，支持全局隐私打码） */}
          {sites.length > 0 && (
            <button
              type="button"
              onClick={() => setStatsDialogOpen(true)}
              className="w-full mp-well px-3.5 py-2 flex flex-wrap items-center justify-between gap-x-5 gap-y-1.5 text-xs hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer text-left"
            >
              <div className="flex items-center gap-3 flex-wrap">
                <span className="inline-flex items-center gap-1.5 text-[var(--fg-secondary)]">
                  <span className="h-1.5 w-1.5 rounded-full bg-[var(--status-ok)]" />
                  正常 <strong className="font-mono text-[var(--fg-primary)] tabular-nums">{filterCounts.connected}</strong>
                </span>
                {filterCounts.slow > 0 && (
                  <span className="inline-flex items-center gap-1.5 text-[var(--status-warn)]">
                    较慢 <strong className="font-mono tabular-nums">{filterCounts.slow}</strong>
                  </span>
                )}
                {filterCounts.failed > 0 && (
                  <span className="inline-flex items-center gap-1.5 text-[var(--status-err)]">
                    异常 <strong className="font-mono tabular-nums">{filterCounts.failed}</strong>
                  </span>
                )}
              </div>

              <div className="flex items-center gap-4 flex-wrap font-mono text-[11.5px] tabular-nums mp-privacy">
                <span className="inline-flex items-center gap-1 text-[var(--fg-secondary)]">
                  <ArrowUp className="h-3 w-3 text-[var(--status-ok)]" />
                  <strong className="text-[var(--fg-primary)]">{formatBytes(totals.upload)}</strong>
                </span>
                <span className="inline-flex items-center gap-1 text-[var(--fg-secondary)]">
                  <ArrowDown className="h-3 w-3 text-[var(--status-info)]" />
                  <span>{formatBytes(totals.download)}</span>
                </span>
                <span className="inline-flex items-center gap-1 text-[var(--fg-secondary)]">
                  <Sprout className="h-3 w-3 text-[var(--fg-muted)]" />
                  <span>
                    {totals.seeding} 种 · {formatBytes(totals.seedingSize)}
                  </span>
                </span>
              </div>
            </button>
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
                <Skeleton key={i} className="h-[168px] rounded-[13px]" />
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
                  onOpenResource={() => setResourceSite(site)}
                  onTest={() => void testSite(site)}
                  onSync={() => void syncSingleSite(site)}
                  onEdit={() => setEditing(site)}
                  onDelete={() => setDeleteTarget(site)}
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
        />
      )}

      {/* 宽屏单站「站点资源」工作台大弹窗 */}
      <SiteResourceDialog
        site={resourceSite}
        userData={resourceSite ? userDataMap.get(resourceSite.domain) : undefined}
        downloadedEnclosures={downloadedEnclosures}
        onOpenChange={open => (!open ? setResourceSite(null) : undefined)}
        onEditSite={setEditing}
        onDownloadItems={items => setDownloadItems(items)}
      />

      {/* 新增 / 编辑站点弹窗 */}
      <SiteEditDialog
        editing={editing}
        downloaders={downloadersQ.data || []}
        saving={saveSiteMut.isPending}
        onChange={setEditing}
        onClose={() => setEditing(null)}
        onSave={(draft, rateLimitEnabled) => saveSiteMut.mutate({ draft, rateLimitEnabled })}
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
