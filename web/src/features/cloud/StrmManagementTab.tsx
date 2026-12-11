import { useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  ChevronDown,
  FileCode2,
  FolderOpen,
  FolderPlus,
  FolderSync,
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
  ConfirmDialog,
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
  SearchInput,
  Select,
  StatusDot,
  formatBytes,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { formatStrmSourceLabel } from '@/lib/displayLabels'
import type { StrmRecordItem, StrmSubLibraryAudit } from '@/lib/api/types'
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
    bdmv_main_stream_strm?: boolean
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
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [strmSearch, setStrmSearch] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'ready' | 'pending' | 'failed'>('all')
  const [genMode, setGenMode] = useState<'incremental' | 'overwrite' | 'sync_clean'>('incremental')

  // 添加自定义监控目录弹窗
  const [addMappingOpen, setAddMappingOpen] = useState(false)
  const [newMapName, setNewMapName] = useState('')
  const [newMapCloudDir, setNewMapCloudDir] = useState('')
  const [newMapStrmDir, setNewMapStrmDir] = useState('')
  const [pathPickerTarget, setPathPickerTarget] = useState<'cloud' | 'local' | null>(null)

  // 单条安全删除二次确认与行级忙碌状态
  const [deleteTarget, setDeleteTarget] = useState<StrmRecordViewItem | null>(null)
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
    queryKey: ['cloud', 'strm', 'records', strmSearch, statusFilter],
    queryFn: async () => {
      const res = await api.get<{ items?: StrmRecordViewItem[]; data?: StrmRecordViewItem[] }>('cloud/strm/records', {
        q: strmSearch.trim() || undefined,
        status: statusFilter === 'all' ? undefined : statusFilter,
        limit: 80,
      })
      return res?.items || res?.data || (Array.isArray(res) ? res : [])
    },
  })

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
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '启动 STRM 生成失败'),
    onSettled: () => setGeneratingMappingId(null),
  })

  const cancelGenMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('cloud/strm/generate/cancel'),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, '取消任务失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已停止 STRM 扫描')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm', 'overview'] })
    },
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
      const errMsg = getFailureMsg(res, '操作失败')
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
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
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

  return (
    <div className="space-y-4">
      {/* 1. 顶部概览与核心操作栏 */}
      <div className="mp-card p-4 space-y-3.5">
        <div className="flex flex-col md:flex-row md:items-center justify-between gap-3">
          <div className="flex items-center gap-2.5 min-w-0 flex-wrap">
            <FolderSync className="h-4 w-4 text-[var(--accent-primary)] shrink-0" />
            <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">STRM 生成与同步</h2>
            <span className="text-xs text-[var(--fg-muted)] font-mono tabular-nums">
              上次增量同步 {formatRelativeTime(lastSyncAt)}
            </span>
          </div>
          <div className="flex items-center gap-2 flex-wrap shrink-0">
            <div className="w-32">
              <Select
                size="sm"
                value={genMode}
                onValueChange={val => setGenMode(val as 'incremental' | 'overwrite' | 'sync_clean')}
                options={[
                  { value: 'incremental', label: '增量补齐' },
                  { value: 'overwrite', label: '覆写重建' },
                  { value: 'sync_clean', label: '同步清孤儿' },
                ]}
              />
            </div>
            {gen?.running ? (
              <Button size="sm" variant="danger" loading={cancelGenMut.isPending} onClick={() => cancelGenMut.mutate()}>
                <Square className="h-3.5 w-3.5" />
                停止扫描
              </Button>
            ) : (
              <Button
                size="sm"
                variant="primary"
                loading={generatingMappingId === '__all__'}
                onClick={() => generateMut.mutate({ mode: genMode })}
              >
                <Play className="h-3.5 w-3.5" />
                扫描生成
              </Button>
            )}
            <Button size="sm" variant="secondary" loading={lifeEventPending} onClick={onTriggerLifeEvent}>
              <RefreshCw className="h-3.5 w-3.5" />
              增量同步
            </Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="sm" variant="secondary">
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
                <DropdownMenuItem onSelect={() => navigate('/settings?tab=cloud&section=sec-cloud-strm')}>
                  <Settings />
                  <span>STRM 参数设置</span>
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        {/* 3 项核心状态指标 */}
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
          <div className="mp-well px-3.5 py-2.5">
            <div className="text-[11px] text-[var(--fg-muted)]">STRM 文件总数</div>
            <div className="mt-1 flex items-baseline justify-between gap-2">
              <span className="text-base font-semibold font-mono tabular-nums text-[var(--fg-primary)]">
                {totalStrm}
              </span>
              <span
                className="text-[11px] font-mono text-[var(--fg-muted)] truncate max-w-[65%] mp-privacy"
                title={overview?.config?.strm_output_dir || '/media/strm'}
              >
                {overview?.config?.strm_output_dir || '/media/strm'}
              </span>
            </div>
          </div>
          <div className="mp-well px-3.5 py-2.5">
            <div className="text-[11px] text-[var(--fg-muted)]">MediaInfo 秒开就绪</div>
            <div className="mt-1 flex items-center justify-between gap-2">
              <div className="flex items-baseline gap-2">
                <span className="text-base font-semibold font-mono tabular-nums text-[var(--status-ok)]">
                  {miReady}
                </span>
                <span className="text-[11px] font-mono text-[var(--fg-muted)]">{miRate}%</span>
              </div>
              {miPending > 0 ? (
                <button
                  type="button"
                  disabled={backfillMIMut.isPending}
                  onClick={() => backfillMIMut.mutate()}
                  className="text-[11px] font-medium text-[var(--status-warn)] hover:underline cursor-pointer disabled:opacity-50"
                >
                  待补全 {miPending} · 立即补全
                </button>
              ) : (
                <span className="text-[11px] text-[var(--fg-muted)]">全部就绪</span>
              )}
            </div>
          </div>
          <div className="mp-well px-3.5 py-2.5">
            <div className="text-[11px] text-[var(--fg-muted)]">健康巡检（死链 / 孤立）</div>
            <div className="mt-1 flex items-center justify-between gap-2">
              <div className="flex items-center gap-2 font-mono tabular-nums">
                <StatusDot status={auditSummary.dead > 0 ? 'err' : auditSummary.orphaned > 0 ? 'warn' : 'ok'} />
                <span className="text-base font-semibold text-[var(--fg-primary)]">
                  {auditSummary.dead} / {auditSummary.orphaned}
                </span>
              </div>
              {auditSummary.hasIssue ? (
                <button
                  type="button"
                  onClick={onOpenCleanOrphan}
                  className="text-[11px] font-medium text-[var(--status-err)] hover:underline cursor-pointer"
                >
                  清理失效
                </button>
              ) : (
                <span className="text-[11px] text-[var(--fg-muted)]">无异常</span>
              )}
            </div>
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
                  <span className="font-mono text-[11px] text-[var(--fg-muted)] truncate max-w-[320px]">
                    {gen.current_dir}
                  </span>
                )}
              </div>
              <div className="font-mono text-[11px] tabular-nums text-[var(--fg-secondary)] flex items-center gap-2.5 flex-wrap">
                <span className="text-[var(--status-ok)]">新建 {gen.created}</span>
                <span>更新 {gen.updated}</span>
                <span>未变 {gen.unchanged}</span>
                {gen.skipped_bdmv > 0 && <span>跳过 BDMV {gen.skipped_bdmv}</span>}
                {gen.cleaned_orphans > 0 && <span className="text-[var(--status-warn)]">清孤儿 {gen.cleaned_orphans}</span>}
                {gen.errors > 0 && <span className="text-[var(--status-err)]">错误 {gen.errors}</span>}
              </div>
            </div>
            {gen.running && (
              <ProgressBar
                value={gen.mappings_total > 0 ? Math.max(8, Math.round((gen.mappings_done / gen.mappings_total) * 100)) : 20}
              />
            )}
            {gen.last_error && <div className="text-[11px] text-[var(--status-err)] font-mono">{gen.last_error}</div>}
          </div>
        )}
      </div>

      {/* 2. 同步目录映射（整理目录自动同步 + 自定义云盘目录） */}
      <div className="mp-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2">
            <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">同步目录</h3>
            <Badge tone="neutral">{mappings.length}</Badge>
          </div>
          <div className="flex items-center gap-2">
            <Button size="xs" variant="ghost" asChild>
              <Link to="/settings?tab=directory">整理目录</Link>
            </Button>
            <Button size="xs" variant="secondary" onClick={() => setAddMappingOpen(true)}>
              <FolderPlus className="h-3 w-3" />
              添加目录
            </Button>
          </div>
        </div>
        {mappings.length === 0 ? (
          <EmptyState title="暂无 115 同步目录" className="py-6" />
        ) : (
          <div className="divide-y divide-[var(--mp-hairline)]">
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
                    title={`${m.cloud_dir} → ${m.strm_dir}`}
                  >
                    <span className="text-[var(--fg-secondary)]">{m.cloud_dir}</span>
                    <span className="mx-1.5 opacity-45">→</span>
                    <span>{m.strm_dir}</span>
                  </div>
                </div>
                <div className="flex items-center gap-1.5 shrink-0">
                  <Button
                    size="xs"
                    variant="secondary"
                    disabled={Boolean(gen?.running) || !m.enabled}
                    loading={generatingMappingId === m.id}
                    onClick={() =>
                      generateMut.mutate({ mappingId: m.id, cloudDir: m.cloud_dir, strmDir: m.strm_dir, mode: genMode })
                    }
                  >
                    <Play className="h-3 w-3" />
                    生成
                  </Button>
                  {m.source === 'custom' && (
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      title="移除此自定义目录"
                      aria-label="移除此自定义目录"
                      loading={saveCustomMappingsMut.isPending}
                      onClick={() => handleRemoveCustomMapping(m.id)}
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

      {/* 3. STRM 文件索引（精简实用，无冗余预览弹窗） */}
      <div className="mp-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
          <div className="flex items-center gap-2.5 flex-wrap">
            <FileCode2 className="h-4 w-4 text-[var(--accent-primary)]" />
            <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">STRM 索引</h3>
            <div className="flex items-center gap-1">
              {(
                [
                  ['all', '全部'],
                  ['ready', '就绪'],
                  ['pending', '待探测'],
                  ['failed', '异常'],
                ] as const
              ).map(([k, label]) => (
                <button
                  key={k}
                  type="button"
                  onClick={() => setStatusFilter(k)}
                  className={`px-2 py-0.5 rounded text-[11px] font-medium transition-colors cursor-pointer ${
                    statusFilter === k
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)]'
                      : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)]'
                  }`}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>
          <SearchInput
            size="sm"
            value={strmSearch}
            onValueChange={setStrmSearch}
            placeholder="搜索片名、路径或 pick_code..."
            className="sm:w-64"
          />
        </div>
        {(strmRecordsQ.data || []).length === 0 ? (
          <EmptyState title="暂无 STRM 记录" className="py-8" />
        ) : (
          <div className="divide-y divide-[var(--mp-hairline)]">
            {(strmRecordsQ.data || []).map(rec => {
              const miStatus = rec.mediainfo_status || 'pending'
              const miTone: 'ok' | 'err' | 'warn' =
                miStatus === 'ready' ? 'ok' : miStatus === 'failed' ? 'err' : 'warn'
              const miLabel = miStatus === 'ready' ? '秒开就绪' : miStatus === 'failed' ? '探测失败' : '待探测'
              const busy = rowBusyKey !== null && rowBusyKey.startsWith(`${rec.id}:`)
              return (
                <div
                  key={rec.id}
                  className="px-4 py-2.5 flex flex-col sm:flex-row sm:items-center justify-between gap-2 hover:bg-[var(--tile-bg)]/35 transition-colors"
                >
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex items-center gap-2 min-w-0">
                      <span
                        className="text-xs font-medium text-[var(--fg-primary)] truncate min-w-0"
                        title={rec.media_rel_path}
                      >
                        {getBasename(rec.media_rel_path) || rec.media_rel_path}
                      </span>
                      <Badge tone={miTone} className="shrink-0">
                        {miLabel}
                      </Badge>
                    </div>
                    <div
                      className="flex items-center gap-2 font-mono text-[11px] text-[var(--fg-muted)] min-w-0"
                      title={rec.cloud_path}
                    >
                      <span className="shrink-0 text-[var(--fg-secondary)]">{formatStrmSourceLabel(rec.source)}</span>
                      <span className="opacity-40 shrink-0">·</span>
                      <span className="truncate mp-privacy">{rec.cloud_path}</span>
                    </div>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    <span className="font-mono text-[11px] tabular-nums text-[var(--fg-secondary)] mr-1">
                      {formatBytes(rec.file_size)}
                    </span>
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
                </div>
              )
            })}
          </div>
        )}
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
              <Label>名称（可选）</Label>
              <Input value={newMapName} onChange={e => setNewMapName(e.target.value)} placeholder="例如 4K 电影库" />
            </div>
            <div>
              <Label>115 云盘目录</Label>
              <div className="flex items-center gap-1.5">
                <Input
                  value={newMapCloudDir}
                  onChange={e => setNewMapCloudDir(e.target.value)}
                  placeholder="/media/Movie"
                  className="font-mono text-xs flex-1 min-w-0"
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
              <Label>本地 STRM 输出目录（留空自动镜像）</Label>
              <div className="flex items-center gap-1.5">
                <Input
                  value={newMapStrmDir}
                  onChange={e => setNewMapStrmDir(e.target.value)}
                  placeholder={overview?.config?.strm_output_dir || '/media/strm'}
                  className="font-mono text-xs flex-1 min-w-0"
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

      {/* 安全删除本地 STRM 二次确认 */}
      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={open => (!open ? setDeleteTarget(null) : undefined)}
        title="删除本地 STRM"
        description={
          deleteTarget
            ? `确定移除「${getBasename(deleteTarget.media_rel_path)}」的本地 .strm？同目录外挂字幕与 115 云端源文件均保留。`
            : undefined
        }
        confirmText="确认删除"
        tone="danger"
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
