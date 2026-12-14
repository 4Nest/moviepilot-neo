import { useId, useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  FileCode2,
  FolderOpen,
  FolderPlus,
  FolderSync,
  MoreHorizontal,
  Play,
  RefreshCw,
  Settings,
  Sparkles,
  Square,
  Trash2,
  Wrench,
} from 'lucide-react'
import {
  Badge,
  Button,
  DangerConfirmDialog,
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
  Input,
  Label,
  ProgressBar,
  QueryErrorState,
  SearchInput,
  SegmentedControl,
  Select,
  Skeleton,
  StatusDot,
  formatBytes,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { formatStrmSourceLabel } from '@/lib/displayLabels'
import type { StrmRecordItem, StrmSubLibraryAudit } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import { StoragePathPickerDialog } from '@/features/files/StoragePathPickerDialog'

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: unknown
}

export interface StrmSyncMappingItem {
  id: string
  name: string
  source: 'directory' | 'custom'
  storage_slug: string
  cloud_dir: string
  strm_dir: string
  enabled: boolean
  auto_sync: boolean
  directory_name?: string
}

interface StrmGenerateStatus {
  running: boolean
  mode: string
  current_dir?: string
  mappings_total: number
  mappings_done: number
  scanned_dirs: number
  scanned_files: number
  created: number
  updated: number
  unchanged: number
  skipped_bdmv: number
  skipped_staging: number
  cleaned_orphans: number
  errors: number
  last_error?: string
}

interface StrmOverviewData {
  config?: {
    strm_output_dir?: string
  }
  mappings?: StrmSyncMappingItem[]
  custom_mappings?: StrmSyncMappingItem[]
  total_strm?: number
  mediainfo_ready?: number
  mediainfo_pending?: number
  mediainfo_failed?: number
  generate_status?: StrmGenerateStatus
}

interface StrmRecordViewItem extends StrmRecordItem {
  mediainfo_status?: 'ready' | 'pending' | 'failed' | string
}

interface RawStrmSubLibraryAudit extends Partial<StrmSubLibraryAudit> {
  name?: string
  total?: number
  dead?: number
  orphaned?: number
}

function getFailureMsg(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

function getBasename(p?: string): string {
  if (!p) return ''
  const norm = p.replace(/\\/g, '/')
  const idx = norm.lastIndexOf('/')
  return idx >= 0 ? norm.slice(idx + 1) : norm
}

type StrmGenMode = 'incremental' | 'overwrite' | 'sync_clean'

const GEN_MODE_META: Record<
  StrmGenMode,
  {
    label: string
    primaryAction: string
    rowAction: string
    destructive: boolean
  }
> = {
  incremental: {
    label: '增量补齐',
    primaryAction: '扫描生成',
    rowAction: '生成',
    destructive: false,
  },
  overwrite: {
    label: '覆写重建',
    primaryAction: '覆写重建',
    rowAction: '覆写重建',
    destructive: true,
  },
  sync_clean: {
    label: '同步清孤儿',
    primaryAction: '同步清孤儿',
    rowAction: '同步清孤儿',
    destructive: true,
  },
}

interface PendingGenerateRequest {
  mappingId?: string
  mappingName?: string
  cloudDir?: string
  strmDir?: string
  mode: 'overwrite' | 'sync_clean'
}

interface StrmManagementTabProps {
  lastSyncAt?: string | null
  onOpenCleanOrphan: () => void
  onTriggerLifeEvent: () => void
  lifeEventPending: boolean
  onTriggerAudit: () => void
  auditPending: boolean
}

export function StrmManagementTab({
  lastSyncAt,
  onOpenCleanOrphan,
  onTriggerLifeEvent,
  lifeEventPending,
  onTriggerAudit,
  auditPending,
}: StrmManagementTabProps) {
  const idPrefix = useId()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const privacyMode = useUIStore(s => s.privacyMode)
  const STRM_PAGE_SIZE = 20
  const [strmSearch, setStrmSearch] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'ready' | 'pending' | 'failed'>('all')
  const [strmPage, setStrmPage] = useState(0)
  const [genMode, setGenMode] = useState<StrmGenMode>('incremental')

  // 添加自定义监控目录弹窗
  const [addMappingOpen, setAddMappingOpen] = useState(false)
  const [newMapName, setNewMapName] = useState('')
  const [newMapCloudDir, setNewMapCloudDir] = useState('')
  const [newMapStrmDir, setNewMapStrmDir] = useState('')
  const [pathPickerTarget, setPathPickerTarget] = useState<'cloud' | 'local' | null>(null)

  // 单条安全删除、映射移除与破坏性生成二次确认、行级忙碌状态
  const [deleteTarget, setDeleteTarget] = useState<StrmRecordViewItem | null>(null)
  const [removeMappingTarget, setRemoveMappingTarget] = useState<StrmSyncMappingItem | null>(null)
  const [pendingGenerate, setPendingGenerate] = useState<PendingGenerateRequest | null>(null)
  const [rowBusyKey, setRowBusyKey] = useState<string | null>(null)
  const [generatingMappingId, setGeneratingMappingId] = useState<string | null>(null)

  const overviewQ = useQuery({
    queryKey: ['cloud', 'strm', 'overview'],
    queryFn: async () => {
      const res = await api.get<{ data?: StrmOverviewData }>('cloud/strm/overview')
      return res?.data || {}
    },
    refetchInterval: query => (query.state.data?.generate_status?.running ? 2000 : 12000),
  })

  const auditQ = useQuery({
    queryKey: ['cloud', 'strm', 'audit'],
    queryFn: async () => {
      const res = await api.get<{ libraries?: RawStrmSubLibraryAudit[]; data?: RawStrmSubLibraryAudit[] }>('cloud/strm/audit')
      return res?.libraries || res?.data || (Array.isArray(res) ? (res as RawStrmSubLibraryAudit[]) : [])
    },
  })

  const strmRecordsQ = useQuery({
    queryKey: ['cloud', 'strm', 'records', strmSearch, statusFilter, strmPage],
    queryFn: async () => {
      const res = await api.get<{ items?: StrmRecordViewItem[]; data?: StrmRecordViewItem[] }>('cloud/strm/records', {
        q: strmSearch.trim() || undefined,
        status: statusFilter === 'all' ? undefined : statusFilter,
        limit: STRM_PAGE_SIZE + 1,
        offset: strmPage * STRM_PAGE_SIZE,
      })
      const raw = res?.items || res?.data || (Array.isArray(res) ? res : [])
      const hasMore = raw.length > STRM_PAGE_SIZE
      return {
        items: hasMore ? raw.slice(0, STRM_PAGE_SIZE) : raw,
        hasMore,
      }
    },
  })
  const strmItems = strmRecordsQ.data?.items || []
  const strmHasMore = Boolean(strmRecordsQ.data?.hasMore)

  const generateMut = useMutation({
    mutationFn: (vars: { mappingId?: string; cloudDir?: string; strmDir?: string; mode: string }) =>
      api.post<ApiWriteResult>('cloud/strm/generate', {
        cloud_dir: vars.cloudDir || undefined,
        strm_dir: vars.strmDir || undefined,
        mode: vars.mode,
      }),
    onMutate: vars => setGeneratingMappingId(vars.mappingId || '__all__'),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, '启动 STRM 生成失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已启动 STRM 扫描生成')
      setPendingGenerate(null)
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '启动 STRM 生成失败'),
    onSettled: () => setGeneratingMappingId(null),
  })

  const cancelGenMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('cloud/strm/generate/cancel'),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, '停止 STRM 扫描任务失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已停止 STRM 扫描')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm', 'overview'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '停止 STRM 扫描任务失败'),
  })

  const backfillMIMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('cloud/strm/mediainfo/backfill', { limit: 20 }),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, 'MediaInfo 补全失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已完成本批 MediaInfo 补全')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
      void queryClient.invalidateQueries({ queryKey: ['mediaproxy', 'metrics'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : 'MediaInfo 补全失败'),
  })

  const saveCustomMappingsMut = useMutation({
    mutationFn: (customMappings: StrmSyncMappingItem[]) =>
      api.post<ApiWriteResult>('cloud/strm/mappings', { custom_mappings: customMappings }),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, '保存映射目录失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已保存 STRM 监控目录')
      setAddMappingOpen(false)
      setRemoveMappingTarget(null)
      setNewMapName('')
      setNewMapCloudDir('')
      setNewMapStrmDir('')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存映射失败'),
  })

  const recordActionMut = useMutation({
    mutationFn: (vars: { id: number; action: 'heal' | 'probe' | 'delete' }) =>
      api.post<ApiWriteResult>('cloud/strm/records/action', vars),
    onMutate: vars => setRowBusyKey(`${vars.id}:${vars.action}`),
    onSuccess: (res, vars) => {
      const actionLabel =
        vars.action === 'heal' ? '修复 STRM 记录' : vars.action === 'probe' ? '探测 MediaInfo' : '删除 STRM 记录'
      const errMsg = getFailureMsg(res, `${actionLabel}失败`)
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '操作已完成')
      if (vars.action === 'delete') {
        setDeleteTarget(null)
      }
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: (err, vars) => {
      const actionLabel =
        vars.action === 'heal' ? '修复 STRM 记录' : vars.action === 'probe' ? '探测 MediaInfo' : '删除 STRM 记录'
      toast.error(err instanceof Error ? err.message : `${actionLabel}失败`)
    },
    onSettled: () => setRowBusyKey(null),
  })

  const overview = overviewQ.data
  const gen = overview?.generate_status
  const mappings = overview?.mappings || []
  const customMappings = overview?.custom_mappings || []
  const totalStrm = overview?.total_strm ?? 0
  const miReady = overview?.mediainfo_ready ?? 0
  const miPending = overview?.mediainfo_pending ?? 0
  const miRate = totalStrm > 0 ? Math.min(100, Math.round((miReady / totalStrm) * 100)) : 0

  const auditSummary = useMemo(() => {
    let dead = 0
    let orphaned = 0
    for (const lib of auditQ.data || []) {
      dead += lib.dead ?? lib.dead_links ?? 0
      orphaned += lib.orphaned ?? lib.orphan_strm ?? 0
    }
    return { dead, orphaned, hasIssue: dead > 0 || orphaned > 0 }
  }, [auditQ.data])

  const handleAddCustomMapping = () => {
    const cloudDir = newMapCloudDir.trim()
    if (!cloudDir || !cloudDir.startsWith('/')) {
      toast.error('请填写以 / 开头的 115 云盘路径')
      return
    }
    saveCustomMappingsMut.mutate([
      ...customMappings,
      {
        id: `custom-${Date.now()}`,
        name: newMapName.trim() || cloudDir,
        source: 'custom',
        storage_slug: 'u115',
        cloud_dir: cloudDir,
        strm_dir: newMapStrmDir.trim(),
        enabled: true,
        auto_sync: true,
      },
    ])
  }

  const handleRemoveCustomMapping = (targetId: string) => {
    saveCustomMappingsMut.mutate(customMappings.filter(m => m.id !== targetId))
  }

  const genModeMeta = GEN_MODE_META[genMode]
  const enabledMappingsCount = mappings.filter(m => m.enabled).length

  const requestGenerate = (target?: StrmSyncMappingItem) => {
    if (genMode === 'incremental') {
      generateMut.mutate({
        mappingId: target?.id,
        cloudDir: target?.cloud_dir,
        strmDir: target?.strm_dir,
        mode: genMode,
      })
      return
    }
    setPendingGenerate({
      mappingId: target?.id,
      mappingName: target?.name,
      cloudDir: target?.cloud_dir,
      strmDir: target?.strm_dir,
      mode: genMode,
    })
  }

  return (
    <div className="space-y-4">
      {/* 1. 顶部概览与核心操作栏 */}
      <div className="mp-card p-4 space-y-3.5">
        <div className="flex flex-col md:flex-row md:items-center justify-between gap-3">
          <div className="flex items-center gap-2.5 min-w-0 flex-wrap">
            <FolderSync className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
            <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">STRM 生成与同步</h2>
            <span className="text-xs text-[var(--fg-muted)] tabular-nums">
              上次增量同步 {formatRelativeTime(lastSyncAt)}
            </span>
          </div>
          <div className="flex items-center gap-2 flex-wrap shrink-0">
            <div className="w-32">
              <Select
                size="sm"
                aria-label="STRM 生成模式"
                value={genMode}
                onValueChange={val => setGenMode(val as StrmGenMode)}
                options={[
                  { value: 'incremental', label: '增量补齐' },
                  { value: 'overwrite', label: '覆写重建' },
                  { value: 'sync_clean', label: '同步清孤儿' },
                ]}
              />
            </div>
            {gen?.running ? (
              <Button
                size="sm"
                variant="danger"
                className="mp-touch-target"
                loading={cancelGenMut.isPending}
                onClick={() => cancelGenMut.mutate()}
              >
                <Square className="h-3.5 w-3.5" />
                停止扫描
              </Button>
            ) : (
              <Button
                size="sm"
                variant={genModeMeta.destructive ? 'danger' : 'primary'}
                className="mp-touch-target"
                loading={generatingMappingId === '__all__'}
                onClick={() => requestGenerate()}
              >
                <Play className="h-3.5 w-3.5" />
                {genModeMeta.primaryAction}
              </Button>
            )}
            <Button
              size="sm"
              variant="secondary"
              className="mp-touch-target"
              loading={lifeEventPending}
              onClick={onTriggerLifeEvent}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              增量同步
            </Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="sm" variant="secondary" className="mp-touch-target">
                  维护
                  <ChevronDown className="h-3.5 w-3.5 opacity-70" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem
                  disabled={backfillMIMut.isPending}
                  onSelect={() => backfillMIMut.mutate()}
                >
                  <Sparkles />
                  <span>补全 MediaInfo{miPending > 0 ? ` (${miPending})` : ''}</span>
                </DropdownMenuItem>
                <DropdownMenuItem disabled={auditPending} onSelect={onTriggerAudit}>
                  <Activity />
                  <span>巡检死链与孤立文件</span>
                </DropdownMenuItem>
                <DropdownMenuItem danger disabled={auditPending} onSelect={onOpenCleanOrphan}>
                  <Trash2 />
                  <span>清理失效 STRM</span>
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem onSelect={() => navigate('/cloud?tab=settings')}>
                  <Settings />
                  <span>STRM 参数设置</span>
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        {/* 3 项核心状态指标（无缝分割指标带，告别盒套盒） */}
        <div className="grid grid-cols-1 sm:grid-cols-3 divide-y sm:divide-y-0 sm:divide-x divide-[var(--mp-hairline)] pt-2 border-t border-[var(--mp-hairline)]">
          <div className="py-2 sm:py-0.5 sm:pr-4">
            <div className="text-[11px] text-[var(--fg-muted)]">STRM 文件总数</div>
            {overviewQ.isLoading ? (
              <div className="mt-1.5 flex items-center justify-between gap-2">
                <Skeleton className="h-6 w-16" />
                <Skeleton className="h-4 w-28" />
              </div>
            ) : (
              <div className="mt-1 flex items-baseline justify-between gap-2">
                <span className="text-lg font-semibold tabular-nums text-[var(--fg-primary)]">
                  {totalStrm}
                </span>
                <span
                  className="text-[11px] font-mono text-[var(--fg-muted)] truncate max-w-[65%] mp-privacy"
                  title={privacyMode ? undefined : overview?.config?.strm_output_dir || '/media/strm'}
                >
                  {overview?.config?.strm_output_dir || '/media/strm'}
                </span>
              </div>
            )}
          </div>
          <div className="py-2 sm:py-0.5 sm:px-4">
            <div className="text-[11px] text-[var(--fg-muted)]">MediaInfo 秒开就绪</div>
            {overviewQ.isLoading ? (
              <div className="mt-1.5 flex items-center justify-between gap-2">
                <Skeleton className="h-6 w-20" />
                <Skeleton className="h-4 w-20" />
              </div>
            ) : (
              <div className="mt-1 flex items-center justify-between gap-2">
                <div className="flex items-baseline gap-2">
                  <span className="text-lg font-semibold tabular-nums text-[var(--status-ok)]">
                    {miReady}
                  </span>
                  <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">{miRate}%</span>
                </div>
                {miPending > 0 ? (
                  <button
                    type="button"
                    disabled={backfillMIMut.isPending}
                    onClick={() => backfillMIMut.mutate()}
                    className="mp-touch-target text-[11px] font-medium text-[var(--status-warn)] hover:underline cursor-pointer disabled:opacity-50"
                  >
                    待补全 {miPending} · 立即补全
                  </button>
                ) : (
                  <span className="text-[11px] text-[var(--fg-muted)]">全部就绪</span>
                )}
              </div>
            )}
          </div>
          <div className="py-2 sm:py-0.5 sm:pl-4">
            <div className="text-[11px] text-[var(--fg-muted)]">健康巡检（死链 / 孤立）</div>
            {auditQ.isLoading ? (
              <div className="mt-1.5 flex items-center justify-between gap-2">
                <Skeleton className="h-6 w-20" />
                <Skeleton className="h-4 w-16" />
              </div>
            ) : auditQ.isError ? (
              <div className="mt-1 flex items-center justify-between gap-2">
                <span className="text-xs text-[var(--status-err)]">巡检数据加载失败</span>
                <button
                  type="button"
                  onClick={() => void auditQ.refetch()}
                  className="mp-touch-target text-[11px] font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
                >
                  重试
                </button>
              </div>
            ) : (
              <div className="mt-1 flex items-center justify-between gap-2">
                <div className="flex items-center gap-2 tabular-nums">
                  <StatusDot status={auditSummary.dead > 0 ? 'err' : auditSummary.orphaned > 0 ? 'warn' : 'ok'} />
                  <span className="text-lg font-semibold text-[var(--fg-primary)]">
                    {auditSummary.dead} / {auditSummary.orphaned}
                  </span>
                </div>
                {auditSummary.hasIssue ? (
                  <button
                    type="button"
                    onClick={onOpenCleanOrphan}
                    className="mp-touch-target text-[11px] font-medium text-[var(--status-err)] hover:underline cursor-pointer"
                  >
                    清理失效
                  </button>
                ) : (
                  <span className="text-[11px] text-[var(--fg-muted)]">无异常</span>
                )}
              </div>
            )}
          </div>
        </div>

        {/* 仅扫描中或存在最近一次扫描结果时展示 */}
        {gen && (gen.running || gen.scanned_dirs > 0 || gen.last_error) && (
          <div className="mp-well px-3.5 py-2.5 space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <div className="flex items-center gap-2 min-w-0">
                <StatusDot status={gen.running ? 'ok' : gen.errors > 0 ? 'warn' : 'ok'} pulse={gen.running} />
                <span className="font-medium text-[var(--fg-primary)]">
                  {gen.running ? '正在扫描生成' : '上次扫描完成'}
                </span>
                {gen.current_dir && (
                  <span
                    className="font-mono text-[11px] text-[var(--fg-muted)] truncate max-w-[320px] mp-privacy"
                    title={privacyMode ? undefined : gen.current_dir}
                  >
                    {gen.current_dir}
                  </span>
                )}
              </div>
              <div className="text-[11px] tabular-nums text-[var(--fg-secondary)] flex items-center gap-2.5 flex-wrap">
                {gen.running && gen.mappings_total === 0 && (
                  <span className="text-[var(--fg-muted)]">
                    已扫描 {gen.scanned_dirs} 目录 · {gen.scanned_files} 文件
                  </span>
                )}
                {gen.running && gen.mappings_total > 0 && (
                  <span className="text-[var(--fg-muted)]">
                    目录 {gen.mappings_done}/{gen.mappings_total}
                  </span>
                )}
                <span className="text-[var(--status-ok)]">新建 {gen.created}</span>
                <span>更新 {gen.updated}</span>
                <span>未变 {gen.unchanged}</span>
                {gen.skipped_bdmv > 0 && <span>跳过 BDMV {gen.skipped_bdmv}</span>}
                {gen.cleaned_orphans > 0 && <span className="text-[var(--status-warn)]">清孤儿 {gen.cleaned_orphans}</span>}
                {gen.errors > 0 && <span className="text-[var(--status-err)]">错误 {gen.errors}</span>}
              </div>
            </div>
            {gen.running &&
              (gen.mappings_total > 0 ? (
                <ProgressBar
                  value={Math.max(8, Math.round((gen.mappings_done / gen.mappings_total) * 100))}
                />
              ) : (
                <div
                  role="progressbar"
                  aria-label="STRM 扫描进行中"
                  aria-valuetext={`已扫描 ${gen.scanned_dirs} 个目录，${gen.scanned_files} 个文件`}
                  className="h-1.5 w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden"
                >
                  <div className="h-full w-full rounded-full bg-[var(--accent-primary)]/75 animate-pulse" />
                </div>
              ))}
            {gen.last_error && <div className="text-[11px] text-[var(--status-err)] font-mono mp-privacy">{gen.last_error}</div>}
          </div>
        )}
      </div>

      {/* 2 & 3. 宽屏两列分栏：左 5 列同步目录 | 右 7 列 STRM 文件索引 */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-start">
        <div className="mp-card overflow-hidden xl:col-span-5">
          <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-2">
              <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">同步目录</h3>
              <Badge tone="neutral">{mappings.length}</Badge>
              {genModeMeta.destructive && (
                <Badge tone="err">{genModeMeta.label}模式</Badge>
              )}
            </div>
            <div className="flex items-center gap-2">
              <Button size="xs" variant="ghost" className="mp-touch-target" asChild>
                <Link to="/settings?tab=directory">整理目录</Link>
              </Button>
              <Button
                size="xs"
                variant="secondary"
                className="mp-touch-target"
                onClick={() => setAddMappingOpen(true)}
              >
                <FolderPlus className="h-3 w-3" />
                添加目录
              </Button>
            </div>
          </div>
          {overviewQ.isLoading ? (
            <div className="p-4 space-y-3" aria-label="正在加载同步目录">
              {[0, 1, 2].map(idx => (
                <div key={idx} className="flex items-center justify-between gap-3">
                  <div className="flex-1 space-y-1.5">
                    <Skeleton className="h-4 w-32" />
                    <Skeleton className="h-3.5 w-3/4" />
                  </div>
                  <Skeleton className="h-6.5 w-16 shrink-0" />
                </div>
              ))}
            </div>
          ) : overviewQ.isError ? (
            <QueryErrorState
              framed={false}
              title="加载同步目录失败"
              error={overviewQ.error}
              retrying={overviewQ.isFetching}
              onRetry={() => void overviewQ.refetch()}
              className="py-6"
            />
          ) : mappings.length === 0 ? (
            <EmptyState title="暂无 115 同步目录" className="py-6" />
          ) : (
            <div className="divide-y divide-[var(--mp-hairline)] max-h-[540px] overflow-y-auto">
              {mappings.map(m => (
                <div
                  key={m.id}
                  className="px-4 py-2.5 flex flex-col sm:flex-row sm:items-center justify-between gap-2.5 hover:bg-[var(--tile-bg)]/35 transition-colors"
                >
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="text-xs font-medium text-[var(--fg-primary)]">{m.name}</span>
                      <Badge tone={m.source === 'directory' ? 'accent' : 'neutral'}>
                        {m.source === 'directory' ? '整理目录' : '自定义'}
                      </Badge>
                      {!m.enabled && <Badge tone="warn">已停用</Badge>}
                    </div>
                    <div
                      className="font-mono text-[11px] text-[var(--fg-muted)] truncate mp-privacy"
                      title={privacyMode ? undefined : `${m.cloud_dir} → ${m.strm_dir}`}
                    >
                      <span className="text-[var(--fg-secondary)]">{m.cloud_dir}</span>
                      <span className="mx-1.5 opacity-45">→</span>
                      <span>{m.strm_dir}</span>
                    </div>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    <Button
                      size="xs"
                      variant={genModeMeta.destructive ? 'danger' : 'secondary'}
                      className="mp-touch-target"
                      disabled={Boolean(gen?.running) || !m.enabled}
                      loading={generatingMappingId === m.id}
                      onClick={() => requestGenerate(m)}
                    >
                      <Play className="h-3 w-3" />
                      {genModeMeta.rowAction}
                    </Button>
                    {m.source === 'custom' && (
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        title="移除此自定义目录"
                        aria-label={`移除同步目录 ${m.name}`}
                        loading={saveCustomMappingsMut.isPending}
                        onClick={() => setRemoveMappingTarget(m)}
                      >
                        <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                      </Button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        <div className="mp-card overflow-hidden xl:col-span-7">
          <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
            <div className="flex items-center gap-2.5 flex-wrap">
              <FileCode2 className="h-4 w-4 text-[var(--accent-text)]" />
              <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">STRM 索引</h3>
              <SegmentedControl
                size="sm"
                ariaLabel="按 MediaInfo 状态筛选 STRM 索引"
                value={statusFilter}
                onValueChange={val => {
                  setStatusFilter(val)
                  setStrmPage(0)
                }}
                options={[
                  { value: 'all', label: '全部' },
                  { value: 'ready', label: '就绪' },
                  { value: 'pending', label: '待探测' },
                  { value: 'failed', label: '异常' },
                ]}
              />
            </div>
            <SearchInput
              size="sm"
              aria-label="搜索 STRM 记录"
              value={strmSearch}
              onValueChange={val => {
                setStrmSearch(val)
                setStrmPage(0)
              }}
              placeholder="搜索片名、路径或 pick_code..."
              className="sm:w-60"
            />
          </div>
          {strmRecordsQ.isLoading ? (
            <div className="p-4 space-y-3" aria-label="正在加载 STRM 索引">
              {[0, 1, 2, 3, 4].map(idx => (
                <div key={idx} className="flex items-center justify-between gap-3">
                  <div className="flex-1 space-y-1.5">
                    <Skeleton className="h-4 w-56" />
                    <Skeleton className="h-3.5 w-3/4" />
                  </div>
                  <Skeleton className="h-6 w-20 shrink-0" />
                </div>
              ))}
            </div>
          ) : strmRecordsQ.isError ? (
            <QueryErrorState
              framed={false}
              title="加载 STRM 索引失败"
              error={strmRecordsQ.error}
              retrying={strmRecordsQ.isFetching}
              onRetry={() => void strmRecordsQ.refetch()}
              className="py-10"
            />
          ) : strmItems.length === 0 ? (
            <EmptyState title="暂无 STRM 记录" className="py-10" />
          ) : (
            <>
              <div className="divide-y divide-[var(--mp-hairline)] max-h-[540px] overflow-y-auto">
                {strmItems.map(rec => {
                  const miStatus = rec.mediainfo_status || 'pending'
                  const miTone: 'ok' | 'err' | 'warn' =
                    miStatus === 'ready' ? 'ok' : miStatus === 'failed' ? 'err' : 'warn'
                  const miLabel = miStatus === 'ready' ? '秒开就绪' : miStatus === 'failed' ? '探测失败' : '待探测'
                  const busy = rowBusyKey !== null && rowBusyKey.startsWith(`${rec.id}:`)
                  return (
                    <div
                      key={rec.id}
                      className="px-4 py-2.5 flex items-center justify-between gap-2 hover:bg-[var(--tile-bg)]/35 transition-colors"
                    >
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex items-center gap-2 min-w-0">
                          <span
                            className="text-xs font-medium text-[var(--fg-primary)] truncate min-w-0 mp-privacy"
                            title={privacyMode ? undefined : rec.media_rel_path}
                          >
                            {getBasename(rec.media_rel_path) || rec.media_rel_path}
                          </span>
                          <Badge tone={miTone} className="shrink-0">
                            {miLabel}
                          </Badge>
                        </div>
                        <div
                          className="flex items-center gap-2 text-[11px] text-[var(--fg-muted)] min-w-0"
                          title={privacyMode ? undefined : rec.cloud_path}
                        >
                          <span className="shrink-0 text-[var(--fg-secondary)]">{formatStrmSourceLabel(rec.source)}</span>
                          <span className="opacity-40 shrink-0">·</span>
                          <span className="font-mono truncate mp-privacy">{rec.cloud_path}</span>
                        </div>
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <span className="text-[11px] tabular-nums text-[var(--fg-secondary)] mr-1">
                          {formatBytes(rec.file_size)}
                        </span>
                        {/* 桌面端直接展示行级图标按钮 */}
                        <div className="hidden sm:flex items-center gap-1">
                          {miStatus !== 'ready' && (
                            <Button
                              size="icon-sm"
                              variant="ghost"
                              title="探测 MediaInfo"
                              aria-label="探测 MediaInfo"
                              disabled={busy}
                              loading={rowBusyKey === `${rec.id}:probe`}
                              onClick={() => recordActionMut.mutate({ id: rec.id, action: 'probe' })}
                            >
                              <Sparkles className="h-3.5 w-3.5" />
                            </Button>
                          )}
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            title="核验云端并重建本地 STRM"
                            aria-label="重建本地 STRM"
                            disabled={busy}
                            loading={rowBusyKey === `${rec.id}:heal`}
                            onClick={() => recordActionMut.mutate({ id: rec.id, action: 'heal' })}
                          >
                            <Wrench className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            title="仅删除本地 STRM（保留字幕与云端文件）"
                            aria-label="删除本地 STRM"
                            disabled={busy}
                            loading={rowBusyKey === `${rec.id}:delete`}
                            onClick={() => setDeleteTarget(rec)}
                          >
                            <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                          </Button>
                        </div>
                        {/* 移动端收敛为带中文标签的下拉菜单，避免三个纯图标误触 */}
                        <div className="sm:hidden">
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <Button
                                size="icon-sm"
                                variant="ghost"
                                aria-label="更多 STRM 操作"
                                disabled={busy}
                                loading={busy}
                              >
                                <MoreHorizontal className="h-4 w-4" />
                              </Button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end">
                              {miStatus !== 'ready' && (
                                <DropdownMenuItem
                                  disabled={busy}
                                  onSelect={() => recordActionMut.mutate({ id: rec.id, action: 'probe' })}
                                >
                                  <Sparkles />
                                  <span>探测 MediaInfo</span>
                                </DropdownMenuItem>
                              )}
                              <DropdownMenuItem
                                disabled={busy}
                                onSelect={() => recordActionMut.mutate({ id: rec.id, action: 'heal' })}
                              >
                                <Wrench />
                                <span>重建本地 STRM</span>
                              </DropdownMenuItem>
                              <DropdownMenuSeparator />
                              <DropdownMenuItem
                                danger
                                disabled={busy}
                                onSelect={() => setDeleteTarget(rec)}
                              >
                                <Trash2 />
                                <span>删除本地 STRM</span>
                              </DropdownMenuItem>
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </div>
                      </div>
                    </div>
                  )
                })}
              </div>
              <div className="px-4 py-2.5 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/45 flex items-center justify-between gap-2 text-xs">
                <span className="text-xs text-[var(--fg-muted)] tabular-nums">
                  第 {strmPage + 1} 页 · 本页 {strmItems.length} 条{totalStrm > 0 && !strmSearch.trim() && statusFilter === 'all' ? ` / 共 ${totalStrm} 条` : ''}
                </span>
                <div className="flex items-center gap-1.5">
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target"
                    disabled={strmPage === 0 || strmRecordsQ.isFetching}
                    onClick={() => setStrmPage(p => Math.max(0, p - 1))}
                  >
                    <ChevronLeft className="h-3.5 w-3.5" />
                    上一页
                  </Button>
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target"
                    disabled={!strmHasMore || strmRecordsQ.isFetching}
                    onClick={() => setStrmPage(p => p + 1)}
                  >
                    下一页
                    <ChevronRight className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>
            </>
          )}
        </div>
      </div>

      {/* 添加自定义云盘监控目录弹窗 */}
      <Dialog open={addMappingOpen} onOpenChange={setAddMappingOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>添加 115 同步目录</DialogTitle>
            <DialogDescription>整理目录中的 115 路径已自动同步，此处仅用于补充纯云盘存量目录。</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3.5">
            <div>
              <Label htmlFor={`${idPrefix}-map-name`}>名称（可选）</Label>
              <Input id={`${idPrefix}-map-name`} value={newMapName} onChange={e => setNewMapName(e.target.value)} placeholder="例如 4K 电影库" />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-map-cloud-dir`}>115 云盘目录</Label>
              <div className="flex items-center gap-1.5">
                <Input
                  id={`${idPrefix}-map-cloud-dir`}
                  value={newMapCloudDir}
                  onChange={e => setNewMapCloudDir(e.target.value)}
                  placeholder="/media/Movie"
                  className="font-mono text-xs flex-1 min-w-0 mp-privacy"
                />
                <Button
                  type="button"
                  size="icon"
                  variant="secondary"
                  title="浏览并选择 115 云盘目录"
                  aria-label="浏览并选择 115 云盘目录"
                  className="h-8.5 w-8.5 shrink-0"
                  onClick={() => setPathPickerTarget('cloud')}
                >
                  <FolderOpen className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-map-strm-dir`}>本地 STRM 输出目录（留空自动镜像）</Label>
              <div className="flex items-center gap-1.5">
                <Input
                  id={`${idPrefix}-map-strm-dir`}
                  value={newMapStrmDir}
                  onChange={e => setNewMapStrmDir(e.target.value)}
                  placeholder={overview?.config?.strm_output_dir || '/media/strm'}
                  className="font-mono text-xs flex-1 min-w-0 mp-privacy"
                />
                <Button
                  type="button"
                  size="icon"
                  variant="secondary"
                  title="浏览并选择本地 STRM 输出目录"
                  aria-label="浏览并选择本地 STRM 输出目录"
                  className="h-8.5 w-8.5 shrink-0"
                  onClick={() => setPathPickerTarget('local')}
                >
                  <FolderOpen className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setAddMappingOpen(false)}>
              取消
            </Button>
            <Button variant="primary" size="sm" loading={saveCustomMappingsMut.isPending} onClick={handleAddCustomMapping}>
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 115 云盘目录 / 本地 STRM 输出目录可视化选择器 */}
      <StoragePathPickerDialog
        open={pathPickerTarget !== null}
        onOpenChange={open => (!open ? setPathPickerTarget(null) : undefined)}
        storage={pathPickerTarget === 'cloud' ? 'u115' : 'local'}
        initialPath={
          pathPickerTarget === 'cloud'
            ? newMapCloudDir.trim() || '/'
            : newMapStrmDir.trim() || overview?.config?.strm_output_dir || '/'
        }
        storageOptions={
          pathPickerTarget === 'cloud'
            ? [{ value: 'u115', label: '115 网盘' }]
            : [{ value: 'local', label: '本地存储' }]
        }
        title={pathPickerTarget === 'cloud' ? '选择 115 云盘目录' : '选择本地 STRM 输出目录'}
        description={
          pathPickerTarget === 'cloud'
            ? '浏览 115 网盘文件夹，单击选中，双击进入下级目录。'
            : '选择存放 .strm 文件的本地目录，或点击“留空”按默认根目录自动镜像。'
        }
        allowClear={pathPickerTarget === 'local'}
        onSelect={({ path }) => {
          if (pathPickerTarget === 'cloud') {
            setNewMapCloudDir(path)
          } else if (pathPickerTarget === 'local') {
            setNewMapStrmDir(path)
          }
          setPathPickerTarget(null)
        }}
      />

      {/* 覆写重建 / 同步清孤儿 高危生成模式二次确认 */}
      <DangerConfirmDialog
        open={Boolean(pendingGenerate)}
        onOpenChange={open => (!open ? setPendingGenerate(null) : undefined)}
        title={
          pendingGenerate?.mode === 'sync_clean'
            ? '确认执行「同步清孤儿」？'
            : '确认执行「覆写重建」？'
        }
        description={
          pendingGenerate
            ? pendingGenerate.mappingName
              ? `即将以「${GEN_MODE_META[pendingGenerate.mode].label}」模式扫描目录「${pendingGenerate.mappingName}」。`
              : `即将以「${GEN_MODE_META[pendingGenerate.mode].label}」模式扫描全部已启用同步目录（共 ${enabledMappingsCount} 个）。`
            : undefined
        }
        impacts={
          pendingGenerate
            ? [
                pendingGenerate.cloudDir ? (
                  <span className="mp-privacy">
                    {`目标目录：${pendingGenerate.cloudDir} → ${pendingGenerate.strmDir || overview?.config?.strm_output_dir || '/media/strm'}`}
                  </span>
                ) : (
                  <span className="mp-privacy">
                    {`目标范围：全部已启用目录（${enabledMappingsCount} 个）· 本地根目录 ${overview?.config?.strm_output_dir || '/media/strm'}`}
                  </span>
                ),
                pendingGenerate.mode === 'sync_clean'
                  ? '对比云盘目录后，将直接删除本地多余或云端已不存在的孤立 .strm 文件（外挂字幕与云端源文件保留）'
                  : '将强制重新生成并覆写目标目录内所有已存在的 .strm 文件',
                '扫描运行期间可随时点击「停止扫描」中止后续目录处理',
              ]
            : undefined
        }
        confirmText={pendingGenerate?.mode === 'sync_clean' ? '确认同步清孤儿' : '确认覆写重建'}
        loading={generateMut.isPending}
        onConfirm={() => {
          if (!pendingGenerate) return
          generateMut.mutate({
            mappingId: pendingGenerate.mappingId,
            cloudDir: pendingGenerate.cloudDir,
            strmDir: pendingGenerate.strmDir,
            mode: pendingGenerate.mode,
          })
        }}
      />

      {/* 移除自定义 STRM 同步映射二次确认 */}
      <DangerConfirmDialog
        open={Boolean(removeMappingTarget)}
        onOpenChange={open => (!open ? setRemoveMappingTarget(null) : undefined)}
        title="移除自定义同步目录？"
        description={
          removeMappingTarget ? `确认移除同步目录映射「${removeMappingTarget.name}」？` : undefined
        }
        impacts={
          removeMappingTarget
            ? [
                <span className="mp-privacy">{`云盘路径：${removeMappingTarget.cloud_dir}`}</span>,
                <span className="mp-privacy">
                  {`本地镜像路径：${removeMappingTarget.strm_dir || overview?.config?.strm_output_dir || '默认镜像根目录'}`}
                </span>,
                '将停止自动同步该目录，已生成的本地 .strm 文件不会被自动删除',
              ]
            : undefined
        }
        confirmText="移除映射"
        loading={saveCustomMappingsMut.isPending}
        onConfirm={() => {
          if (removeMappingTarget) {
            handleRemoveCustomMapping(removeMappingTarget.id)
          }
        }}
      />

      {/* 安全删除本地 STRM 二次确认 */}
      <DangerConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={open => (!open ? setDeleteTarget(null) : undefined)}
        title="删除本地 STRM？"
        description={
          deleteTarget ? (
            <span className="mp-privacy">
              {`确定移除「${getBasename(deleteTarget.media_rel_path)}」的本地 .strm 索引？`}
            </span>
          ) : undefined
        }
        impacts={
          deleteTarget
            ? [
                <span className="mp-privacy">{`本地路径：${deleteTarget.media_rel_path}`}</span>,
                '仅删除本地 .strm 文件，同目录外挂字幕与 115 云端源文件均保留',
              ]
            : ['仅删除本地 .strm 文件，同目录外挂字幕与 115 云端源文件均保留']
        }
        confirmText="确认删除"
        loading={Boolean(deleteTarget && rowBusyKey === `${deleteTarget.id}:delete`)}
        onConfirm={() => {
          if (deleteTarget) {
            recordActionMut.mutate({ id: deleteTarget.id, action: 'delete' })
          }
        }}
      />
    </div>
  )
}
