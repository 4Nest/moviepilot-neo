import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  Clock,
  Copy,
  Download,
  Film,
  Folder,
  Globe,
  HardDrive,
  History,
  Loader2,
  Pause,
  Play,
  Plus,
  RefreshCw,
  Trash2,
  Tv,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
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
  DropdownMenuTrigger,
  EmptyState,
  HeaderTab,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
  Skeleton,
  cn,
  formatBytes,
  formatRelativeTime,
  formatSpeed,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { DownloadingTask } from '@/lib/api/types'
import { AddDownloadDialog } from '@/features/search/AddDownloadDialog'

interface ExtendedDownloadingTask extends DownloadingTask {
  media?: {
    title?: string
    year?: string
    type?: string
    episode?: string
    season?: string
    image?: string
    poster?: string
  }
  poster?: string
  image?: string
  site_name?: string
  trackers?: string[]
  category?: string
  content_path?: string
  ratio?: number
}

interface DownloadHistoryItem {
  id: number
  title?: string
  year?: string
  type?: string
  seasons?: string
  episodes?: string
  poster?: string
  image?: string
  torrent_name?: string
  torrent_site?: string
  downloader?: string
  download_hash?: string
  date?: string
  path?: string
}

const HISTORY_PAGE_SIZE = 30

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

function isTaskPaused(state?: string): boolean {
  const s = (state || '').toLowerCase()
  return s.includes('pause') || s.includes('stop') || s.includes('queue') || (s.includes('stalled') && s.includes('stop'))
}

function getTaskBucket(task: ExtendedDownloadingTask): 'paused' | 'pending' | 'downloading' {
  if (isTaskPaused(task.state)) return 'paused'
  if (normalizeProgress(task.progress) >= 100) return 'pending'
  return 'downloading'
}

function copyText(text: string, label = '路径') {
  void copyTextToClipboard(text).then(ok => {
    if (ok) {
      toast.success(`已复制${label}`)
    } else {
      toast.error(`复制${label}失败，请手动复制`)
    }
  })
}

function normalizeProgress(progress: unknown): number {
  const raw = Number(progress ?? 0)
  if (!Number.isFinite(raw)) return 0
  // 兼容 0~1 小数与 0~100 百分数
  const pct = raw > 0 && raw <= 1 ? raw * 100 : raw
  return Math.max(0, Math.min(100, pct))
}

function formatTaskSpeed(speed: string | number | undefined | null): string {
  if (typeof speed === 'number') return formatSpeed(speed)
  if (typeof speed === 'string' && speed.trim()) {
    const asNum = Number(speed)
    if (Number.isFinite(asNum)) return formatSpeed(asNum)
    return speed
  }
  return '0 B/s'
}

function extractTrackerHost(task: ExtendedDownloadingTask): string | null {
  if (task.site_name) return task.site_name
  if (Array.isArray(task.trackers) && task.trackers.length > 0) {
    try {
      const u = new URL(task.trackers[0])
      return u.hostname.replace(/^www\./i, '')
    } catch {
      return null
    }
  }
  if (task.tags && task.tags.length > 0) return task.tags[0]
  if (task.downloader) return task.downloader
  return null
}

function inferMediaTypeLabel(task: ExtendedDownloadingTask): { label: string; isTv: boolean } {
  const t = (task.media?.type || task.category || '').toLowerCase()
  if (t.includes('电影') || t.includes('movie')) return { label: '电影', isTv: false }
  if (t.includes('电视') || t.includes('剧') || t.includes('tv') || task.season_episode) {
    return { label: '电视剧', isTv: true }
  }
  return { label: task.category || '媒体', isTv: Boolean(task.season_episode) }
}

interface DownloadingCardProps {
  task: ExtendedDownloadingTask
  busy: boolean
  deleting: boolean
  onToggle: (task: ExtendedDownloadingTask, paused: boolean) => void
  onRequestDelete: (task: ExtendedDownloadingTask) => void
}

function DownloadingCard({ task, busy, deleting, onToggle, onRequestDelete }: DownloadingCardProps) {
  const [posterFailed, setPosterFailed] = useState(false)
  const [pathExpanded, setPathExpanded] = useState(false)

  const posterUrl = !posterFailed ? task.media?.image || task.media?.poster || task.poster || task.image || '' : ''
  const pct = normalizeProgress(task.progress)
  const paused = isTaskPaused(task.state)
  const displayTitle = task.media?.title || task.title || task.name || '未命名任务'
  const rawTorrentName = task.name || task.title || ''
  // 标题未识别出片名时与原始种子名重复，去重避免连续显示两行相同文件名
  const showRawTorrentName =
    Boolean(rawTorrentName.trim()) && rawTorrentName.trim().toLowerCase() !== displayTitle.trim().toLowerCase()
  const yearText = task.media?.year || task.year || ''
  const seText = task.season_episode || [task.media?.season, task.media?.episode].filter(Boolean).join(' ')
  const inlineMeta = [yearText, seText].filter(Boolean).join(' · ')
  const { label: mediaTypeLabel, isTv } = inferMediaTypeLabel(task)
  const sourceSite = extractTrackerHost(task)

  return (
    <div className="mp-hover-area">
      <div
        className={cn(
          'mp-card mp-hover-lift p-[14px] flex flex-col gap-3 h-full transition-opacity',
          deleting && 'opacity-60 pointer-events-none',
        )}
      >
        {/* 主体行：左 88px 2:3 海报（无海报自动由右区占满） + 右元信息纵列 */}
        <div className="flex items-start gap-[14px] min-w-0">
          {posterUrl && (
            <div className="w-[88px] shrink-0 aspect-[2/3] rounded-[9px] border border-[var(--mp-hairline)] bg-[var(--surface-recessed)] overflow-hidden">
              <img
                src={posterUrl}
                alt={displayTitle}
                loading="lazy"
                onError={() => setPosterFailed(true)}
                className="h-full w-full object-cover"
              />
            </div>
          )}

          <div className="flex-1 min-w-0 flex flex-col gap-2">
            {/* 标题行：左标题 + 内联年份季集，右胶囊状态标 */}
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0 flex-1">
                <div className="flex items-baseline gap-1.5 flex-wrap">
                  <h3 className="text-[15px] font-semibold text-[var(--fg-primary)] leading-snug line-clamp-1" title={displayTitle}>
                    {displayTitle}
                  </h3>
                  {inlineMeta && (
                    <span className="text-[12px] font-medium text-[var(--fg-muted)] tabular-nums shrink-0">
                      {inlineMeta}
                    </span>
                  )}
                </div>
              </div>

              <span
                className={cn(
                  'rounded-full px-2 py-[3px] text-[11px] font-medium inline-flex items-center gap-1.5 shrink-0 leading-none',
                  paused
                    ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                    : pct >= 100
                      ? 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
                      : 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
                )}
              >
                <span
                  className={cn(
                    'h-[6px] w-[6px] rounded-full shrink-0',
                    paused
                      ? 'bg-[var(--status-warn)]'
                      : pct >= 100
                        ? 'bg-[var(--status-info)]'
                        : 'bg-[var(--status-ok)] mp-dot-pulse',
                  )}
                />
                {paused ? '已暂停' : pct >= 100 ? '待整理' : '下载中'}
              </span>
            </div>

            {/* 原始种子名（与标题不同才展示，防止无媒体名时重复两行） */}
            {showRawTorrentName && (
              <p
                className="text-[11.5px] text-[var(--fg-secondary)] leading-[1.45] line-clamp-2 break-all"
                title={rawTorrentName}
              >
                {rawTorrentName}
              </p>
            )}

            {/* 3 枚 21px 高圆角 6px tonal 芯片：媒体类型 / 体积 / 站点 */}
            <div className="flex items-center flex-wrap gap-[5px]">
              <span className="h-[21px] px-1.5 rounded-[6px] inline-flex items-center gap-1 text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                {isTv ? <Tv className="h-3 w-3 shrink-0 text-[var(--fg-muted)]" /> : <Film className="h-3 w-3 shrink-0 text-[var(--fg-muted)]" />}
                {mediaTypeLabel}
              </span>
              <span className="h-[21px] px-1.5 rounded-[6px] inline-flex items-center gap-1 text-[11px] font-medium tabular-nums bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                <HardDrive className="h-3 w-3 shrink-0 text-[var(--fg-muted)]" />
                {formatBytes(task.size)}
              </span>
              {sourceSite && (
                <span
                  className="h-[21px] px-1.5 rounded-[6px] inline-flex items-center gap-1 text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-secondary)] max-w-[160px]"
                  title={sourceSite}
                >
                  <Globe className="h-3 w-3 shrink-0 text-[var(--fg-muted)]" />
                  <span className="truncate">{sourceSite}</span>
                </span>
              )}
            </div>

            {/* 保存路径行（title 悬停 + 点击切换完整展开 + 一键复制） */}
            {task.save_path && (
              <div className="flex items-start gap-1.5 text-[11.5px] text-[var(--fg-muted)] min-w-0">
                <Folder className="h-[13px] w-[13px] shrink-0 mt-[3px]" />
                <button
                  type="button"
                  onClick={() => setPathExpanded(prev => !prev)}
                  title={`${task.save_path}（点击${pathExpanded ? '收起' : '展开'}）`}
                  aria-label={pathExpanded ? '收起完整保存路径' : '展开完整保存路径'}
                  aria-expanded={pathExpanded}
                  className={cn(
                    'flex-1 min-w-0 text-left font-mono hover:text-[var(--fg-secondary)] transition-colors cursor-pointer',
                    pathExpanded ? 'break-all' : 'truncate',
                  )}
                >
                  {task.save_path}
                </button>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation()
                    copyText(task.save_path || '', '保存路径')
                  }}
                  title="复制保存路径"
                  aria-label="复制保存路径"
                  className="h-6 w-6 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer shrink-0"
                >
                  <Copy className="h-3 w-3" />
                </button>
              </div>
            )}
          </div>
        </div>

        {/* 进度区：左时钟 + 剩余时间，右加粗百分比 + 5px 进度条（0% 也正常渲染） */}
        <div>
          <div className="flex items-center justify-between text-[12px] mb-[5px]">
            <span className="inline-flex items-center gap-1 text-[var(--fg-muted)] tabular-nums">
              <Clock className="h-3 w-3 shrink-0" />
              {task.left_time || '--'}
            </span>
            <span className="font-semibold tabular-nums text-[var(--fg-primary)]">
              {Math.round(pct)}%
            </span>
          </div>
          <div className="h-[5px] w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
            <div
              className={cn(
                'h-full rounded-full transition-all duration-200',
                paused ? 'bg-[var(--status-warn)]' : 'bg-[var(--status-ok)]',
              )}
              style={{ width: `${pct}%` }}
            />
          </div>
        </div>

        {/* 底栏：发丝线分隔，左蓝下载 + 绿上传速率，右两枚 30×30px 圆角 8px tonal 图标按钮 */}
        <div className="mt-auto pt-[10px] border-t border-[var(--mp-hairline)] flex items-center justify-between gap-2">
          <div className="flex items-center gap-3 text-[12px] font-semibold tabular-nums flex-wrap">
            <span className="inline-flex items-center gap-0.5 text-[var(--status-info)]">
              <ArrowDown className="h-[14px] w-[14px] shrink-0" />
              {formatTaskSpeed(task.dlspeed)}
            </span>
            <span className="inline-flex items-center gap-0.5 text-[var(--status-ok)]">
              <ArrowUp className="h-[14px] w-[14px] shrink-0" />
              {formatTaskSpeed(task.upspeed)}
            </span>
          </div>

          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              disabled={busy}
              onClick={() => onToggle(task, paused)}
              title={paused ? '继续下载' : '暂停下载'}
              aria-label={`${paused ? '继续' : '暂停'} ${displayTitle}`}
              className="h-10 w-10 md:h-[30px] md:w-[30px] rounded-[8px] inline-flex items-center justify-center bg-[var(--accent-soft)] text-[var(--accent-text)] hover:brightness-110 transition-all cursor-pointer disabled:opacity-45"
            >
              {paused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => onRequestDelete(task)}
              title="删除任务"
              aria-label={`删除任务 ${displayTitle}`}
              className="h-10 w-10 md:h-[30px] md:w-[30px] rounded-[8px] inline-flex items-center justify-center bg-[var(--status-err-soft)] text-[var(--status-err)] hover:bg-[var(--status-err)] hover:text-white transition-all cursor-pointer disabled:opacity-45"
            >
              <Trash2 className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}

export default function DownloadsPage() {
  const queryClient = useQueryClient()
  const [activeClient, setActiveClient] = useState<string>('')
  const [stateFilter, setStateFilter] = useState<'all' | 'downloading' | 'pending' | 'paused'>('all')
  const [filterText, setFilterText] = useState('')
  const [deletingHashes, setDeletingHashes] = useState<Record<string, boolean>>({})
  const [optimisticRemoved, setOptimisticRemoved] = useState<Record<string, number>>({})
  const [mutationVersion, setMutationVersion] = useState(0)

  // 删除确认弹窗
  const [deleteTarget, setDeleteTarget] = useState<ExtendedDownloadingTask | null>(null)
  const [deleteFiles, setDeleteFiles] = useState(false)
  const [deleteHistoryTarget, setDeleteHistoryTarget] = useState<DownloadHistoryItem | null>(null)

  // 添加种子弹窗（复用升级后的 AddDownloadDialog）
  const [addOpen, setAddOpen] = useState(false)

  // 下载历史弹窗（支持分页累加加载与 64×96 海报缩略图）
  const [historyOpen, setHistoryOpen] = useState(false)
  const [historyItems, setHistoryItems] = useState<DownloadHistoryItem[]>([])
  const [visibleCount, setVisibleCount] = useState(36)
  const [historyPage, setHistoryPage] = useState(1)
  const [historyHasMore, setHistoryHasMore] = useState(true)
  const [historyLoading, setHistoryLoading] = useState(false)
  const [failedHistoryPosters, setFailedHistoryPosters] = useState<Record<number, boolean>>({})

  const clientsQ = useQuery({
    queryKey: ['download', 'clients'],
    queryFn: async () => {
      const res = await api.get<Array<{ name: string; type?: string }> | { data?: Array<{ name: string; type?: string }> }>(
        'download/clients',
      )
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list.filter(c => c && typeof c.name === 'string' && c.name.trim())
    },
  })

  const clients = useMemo(() => clientsQ.data || [], [clientsQ.data])

  const tasksQ = useQuery({
    queryKey: ['download', 'tasks', activeClient],
    queryFn: async () => {
      const reqVer = mutationVersion
      const res = await api.get<ExtendedDownloadingTask[]>('download/', {
        name: activeClient || undefined,
        status: 'active',
      })
      const list = Array.isArray(res) ? res : []
      return { list, reqVer }
    },
    refetchInterval: query => {
      const list = query.state.data?.list || []
      const hasActiveDownloading = list.some(t => getTaskBucket(t) === 'downloading')
      return hasActiveDownloading ? 3000 : 10000
    },
  })

  const loadHistoryPage = async (targetPage: number, reset = false) => {
    setHistoryLoading(true)
    try {
      const res = await api.get<DownloadHistoryItem[] | { data?: DownloadHistoryItem[] }>('history/download', {
        page: targetPage,
        count: HISTORY_PAGE_SIZE,
      })
      const batch = Array.isArray(res) ? res : res?.data || []
      setHistoryItems(prev => {
        if (reset) return batch
        const seen = new Set(prev.map(i => i.id))
        return [...prev, ...batch.filter(i => !seen.has(i.id))]
      })
      setHistoryPage(targetPage)
      setHistoryHasMore(batch.length >= HISTORY_PAGE_SIZE)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '加载下载历史失败')
    } finally {
      setHistoryLoading(false)
    }
  }

  useEffect(() => {
    if (!historyOpen) return
    setFailedHistoryPosters({})
    void loadHistoryPage(1, true)
  }, [historyOpen])

  const actionMut = useMutation({
    mutationFn: async ({
      hash,
      action,
      downloader,
      removeFiles,
    }: {
      hash: string
      action: 'start' | 'stop' | 'delete'
      downloader?: string
      removeFiles?: boolean
    }) => {
      const params: Record<string, string | boolean | undefined> = {
        name: downloader || activeClient || undefined,
      }
      if (action === 'delete') {
        if (removeFiles) params.delete_files = true
        return api.delete<ApiWriteResult>(`download/${encodeURIComponent(hash)}`, { params })
      }
      return api.get<ApiWriteResult>(`download/${action}/${encodeURIComponent(hash)}`, params)
    },
    onMutate: vars => {
      if (vars.action === 'delete') {
        setDeletingHashes(prev => ({ ...prev, [vars.hash]: true }))
      }
    },
    onSuccess: (res, vars) => {
      const fallback =
        vars.action === 'delete'
          ? '删除下载任务失败'
          : vars.action === 'stop'
            ? '暂停下载任务失败'
            : '恢复下载任务失败'
      const errMsg = getApiFailureMessage(res, fallback)
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      if (vars.action === 'delete') {
        const nextVer = mutationVersion + 1
        setMutationVersion(nextVer)
        setOptimisticRemoved(prev => ({ ...prev, [vars.hash]: Date.now() }))
        setDeleteTarget(null)
        setDeleteFiles(false)
        toast.success('已删除下载任务')
      } else {
        toast.success(vars.action === 'stop' ? '已暂停下载任务' : '已恢复下载任务')
      }
      void queryClient.invalidateQueries({ queryKey: ['download', 'tasks'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '下载器操作失败'),
    onSettled: (_, __, vars) => {
      if (vars.action === 'delete') {
        setDeletingHashes(prev => {
          const next = { ...prev }
          delete next[vars.hash]
          return next
        })
      }
    },
  })

  const deleteHistoryMut = useMutation({
    mutationFn: (id: number) => api.delete<ApiWriteResult>('history/download', { params: { id } }),
    onSuccess: (res, id) => {
      const errMsg = getApiFailureMessage(res, '删除下载历史失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已删除下载历史')
      setHistoryItems(prev => prev.filter(item => item.id !== id))
      setDeleteHistoryTarget(null)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除下载历史失败，请稍后重试'),
  })

  const rawTasks = useMemo(() => {
    const list = tasksQ.data?.list || []
    const now = Date.now()
    return list.filter(t => {
      const removedAt = optimisticRemoved[t.hash]
      // 防 3s 轮询旧快照回弹（保留 6 秒乐观窗口）
      return !removedAt || now - removedAt > 6000
    })
  }, [tasksQ.data, optimisticRemoved])

  const counts = useMemo(() => {
    let downloading = 0
    let pending = 0
    let paused = 0
    for (const t of rawTasks) {
      const bucket = getTaskBucket(t)
      if (bucket === 'paused') paused += 1
      else if (bucket === 'pending') pending += 1
      else downloading += 1
    }
    return {
      all: rawTasks.length,
      downloading,
      pending,
      paused,
    }
  }, [rawTasks])

  // 顶栏主维度为进行中任务状态切换（已下载整理完成的种子不在下载管理中显示）
  const stateTabItems = useMemo(
    () => [
      { value: 'all', label: '全部', badge: counts.all },
      { value: 'downloading', label: '下载中', badge: counts.downloading },
      ...(counts.pending > 0 || stateFilter === 'pending'
        ? [{ value: 'pending', label: '待整理', badge: counts.pending }]
        : []),
      { value: 'paused', label: '已暂停', badge: counts.paused },
    ],
    [counts, stateFilter],
  )

  useEffect(() => {
    setVisibleCount(36)
  }, [activeClient, stateFilter, filterText])

  const tasks = useMemo(() => {
    const q = filterText.trim().toLowerCase()
    const bucketRank: Record<'downloading' | 'paused' | 'pending', number> = {
      downloading: 0,
      paused: 1,
      pending: 2,
    }
    return rawTasks
      .filter(t => {
        if (stateFilter !== 'all' && getTaskBucket(t) !== stateFilter) return false
        if (!q) return true
        return `${t.title} ${t.name || ''} ${t.save_path || ''} ${t.site_name || ''} ${(t.tags || []).join(' ')}`
          .toLowerCase()
          .includes(q)
      })
      .sort((a, b) => bucketRank[getTaskBucket(a)] - bucketRank[getTaskBucket(b)])
  }, [rawTasks, filterText, stateFilter])

  const visibleTasks = useMemo(() => tasks.slice(0, visibleCount), [tasks, visibleCount])
  const remainingTasks = Math.max(0, tasks.length - visibleTasks.length)

  return (
    <div className="space-y-4">
      <HeaderTab
        title="下载管理"
        items={stateTabItems}
        value={stateFilter}
        onChange={v => setStateFilter(v as typeof stateFilter)}
        append={
          <>
            {(rawTasks.length > 0 || filterText) && (
              <SearchInput
                size="sm"
                value={filterText}
                onValueChange={setFilterText}
                placeholder="筛选任务..."
                aria-label="筛选种子名称、站点或路径"
                className="w-full sm:w-44 lg:w-52"
              />
            )}
            {clients.length > 1 && (
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    size="sm"
                    variant={activeClient ? 'tonal' : 'secondary'}
                    aria-label="切换下载器"
                  >
                    <HardDrive className="h-3.5 w-3.5" />
                    <span className="max-w-[100px] truncate">{activeClient || '全部下载器'}</span>
                    <ChevronDown className="h-3 w-3 text-[var(--fg-muted)]" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" className="min-w-[176px]">
                  <DropdownMenuItem onSelect={() => setActiveClient('')} className="justify-between">
                    <span className="inline-flex items-center gap-2">
                      <Download className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                      全部下载器
                    </span>
                    {!activeClient && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                  </DropdownMenuItem>
                  {clients.map(c => (
                    <DropdownMenuItem
                      key={c.name}
                      onSelect={() => setActiveClient(c.name)}
                      className="justify-between"
                    >
                      <span className="inline-flex items-center gap-2 min-w-0">
                        <HardDrive className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                        <span className="truncate">{c.name}</span>
                      </span>
                      {activeClient === c.name && <Check className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />}
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuContent>
              </DropdownMenu>
            )}
            <div className="inline-flex items-center gap-1.5 ml-auto sm:ml-0">
              <Button size="sm" variant="secondary" aria-label="下载历史" onClick={() => setHistoryOpen(true)}>
                <History className="h-3.5 w-3.5" />
                <span className="hidden sm:inline">下载历史</span>
              </Button>
              <Button
                size="icon"
                variant="secondary"
                onClick={() => void tasksQ.refetch()}
                title="刷新下载列表"
                aria-label="刷新下载列表"
              >
                <RefreshCw className={cn('h-3.5 w-3.5', tasksQ.isFetching && 'animate-spin')} />
              </Button>
              <Button
                size="sm"
                variant="primary"
                onClick={() => setAddOpen(true)}
              >
                <Plus className="h-3.5 w-3.5" />
                添加种子
              </Button>
            </div>
          </>
        }
      />

      {/* 下载任务自适应卡片网格 */}
      {tasksQ.isLoading ? (
        <ProgressiveGrid minItemWidth={340} gap={14}>
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-[208px] w-full rounded-xl" />
          ))}
        </ProgressiveGrid>
      ) : tasksQ.isError ? (
        <QueryErrorState
          title="加载下载任务失败"
          error={tasksQ.error}
          onRetry={() => void tasksQ.refetch()}
          retrying={tasksQ.isFetching}
        />
      ) : tasks.length === 0 ? (
        <div className="mp-card">
          <EmptyState
            icon={<Download className="h-8 w-8" />}
            title={
              rawTasks.length === 0
                ? activeClient
                  ? `下载器「${activeClient}」暂无活跃任务`
                  : '暂无活跃下载任务'
                : '无匹配的下载任务'
            }
            description={
              rawTasks.length === 0
                ? '可点击右上角「添加种子」提交磁力链接或种子文件'
                : '可切换上方状态页签或清空关键词查看其余任务'
            }
            action={
              rawTasks.length > 0 ? (
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    setStateFilter('all')
                    setFilterText('')
                  }}
                >
                  清除筛选
                </Button>
              ) : activeClient ? (
                <Button size="sm" variant="secondary" onClick={() => setActiveClient('')}>
                  查看全部下载器
                </Button>
              ) : undefined
            }
          />
        </div>
      ) : (
        <div className="space-y-3">
          <ProgressiveGrid minItemWidth={340} gap={14}>
            {visibleTasks.map(task => (
              <DownloadingCard
                key={`${task.downloader || ''}-${task.hash}`}
                task={task}
                busy={actionMut.isPending}
                deleting={Boolean(deletingHashes[task.hash])}
                onToggle={(t, paused) =>
                  actionMut.mutate({
                    hash: t.hash,
                    action: paused ? 'start' : 'stop',
                    downloader: t.downloader,
                  })
                }
                onRequestDelete={t => {
                  setDeleteFiles(false)
                  setDeleteTarget(t)
                }}
              />
            ))}
          </ProgressiveGrid>
          {remainingTasks > 0 && (
            <div className="flex justify-center pt-1">
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setVisibleCount(c => c + 36)}
              >
                加载更多任务（剩余 {remainingTasks} 条）
              </Button>
            </div>
          )}
        </div>
      )}

      {/* 删除任务确认弹窗 */}
      <Dialog open={Boolean(deleteTarget)} onOpenChange={open => (!open ? setDeleteTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>删除下载任务</DialogTitle>
            <DialogDescription className="break-all line-clamp-3">
              {deleteTarget?.name || deleteTarget?.title}
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <label className="mp-well px-3 py-2.5 flex items-center gap-2.5 text-xs text-[var(--fg-primary)] cursor-pointer">
              <Checkbox checked={deleteFiles} onCheckedChange={v => setDeleteFiles(Boolean(v))} />
              <span>同时删除本地已下载文件</span>
            </label>
            {deleteFiles && (
              <div className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2 flex items-center gap-2 text-[11.5px] text-[var(--status-err)]">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span>本地文件删除后无法恢复，请确认无保种或播放依赖后再执行。</span>
              </div>
            )}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setDeleteTarget(null)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              loading={actionMut.isPending}
              onClick={() =>
                deleteTarget &&
                actionMut.mutate({
                  hash: deleteTarget.hash,
                  action: 'delete',
                  downloader: deleteTarget.downloader,
                  removeFiles: deleteFiles,
                })
              }
            >
              {deleteFiles ? '删除任务并删本地文件' : '仅删除下载任务'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 添加种子弹窗（直接复用升级后的 AddDownloadDialog：支持 .torrent 拖拽上传 + 目录联想 + 媒体 ID 绑定） */}
      <AddDownloadDialog
        open={addOpen}
        onOpenChange={setAddOpen}
        manualMode
        defaultDownloader={activeClient || clients[0]?.name || undefined}
        onSuccess={() => {
          void queryClient.invalidateQueries({ queryKey: ['download', 'tasks'] })
        }}
      />

      {/* 下载历史弹窗（1:1 复刻老 Neo：64×96 海报缩略图 + 分页加载） */}
      <Dialog open={historyOpen} onOpenChange={setHistoryOpen}>
        <DialogContent size="lg">
          <DialogHeader>
            <div className="flex items-center justify-between gap-2">
              <div>
                <DialogTitle>下载历史</DialogTitle>
                <DialogDescription>已加载 {historyItems.length} 条推送至下载器的历史记录</DialogDescription>
              </div>
              <Button
                size="xs"
                variant="secondary"
                disabled={historyLoading}
                onClick={() => void loadHistoryPage(1, true)}
              >
                <RefreshCw className={cn('h-3 w-3', historyLoading && 'animate-spin')} />
                刷新
              </Button>
            </div>
          </DialogHeader>
          <DialogBody className="p-0">
            {historyLoading && historyItems.length === 0 ? (
              <div className="p-4 space-y-2.5">
                {Array.from({ length: 5 }).map((_, i) => (
                  <Skeleton key={i} className="h-24 w-full rounded-lg" />
                ))}
              </div>
            ) : historyItems.length === 0 ? (
              <EmptyState icon={<History className="h-7 w-7" />} title="暂无下载历史记录" />
            ) : (
              <div>
                <div className="divide-y divide-[var(--mp-hairline)]">
                  {historyItems.map(item => {
                    const posterSrc = !failedHistoryPosters[item.id] ? item.poster || item.image || '' : ''
                    const seLabel = `${item.seasons || ''}${item.episodes || ''}`.trim()
                    const isTv = (item.type || '').includes('电视') || (item.type || '').includes('剧') || Boolean(seLabel)
                    const historyTitle = item.title || item.torrent_name || '未命名'
                    const showHistoryTorrentName =
                      Boolean(item.torrent_name?.trim()) &&
                      item.torrent_name!.trim().toLowerCase() !== historyTitle.trim().toLowerCase()
                    return (
                      <div
                        key={item.id}
                        className="px-5 py-3 flex items-start gap-3.5 hover:bg-[var(--tile-bg)] transition-colors"
                      >
                        {/* 64×96 (2:3) 海报缩略图 */}
                        <div className="w-[64px] h-[96px] rounded-md overflow-hidden shrink-0 border border-[var(--mp-hairline)] bg-[var(--surface-recessed)] flex items-center justify-center">
                          {posterSrc ? (
                            <img
                              src={posterSrc}
                              alt={item.title || item.torrent_name || '海报'}
                              loading="lazy"
                              onError={() => setFailedHistoryPosters(prev => ({ ...prev, [item.id]: true }))}
                              className="h-full w-full object-cover"
                            />
                          ) : isTv ? (
                            <Tv className="h-5 w-5 text-[var(--fg-muted)]" />
                          ) : (
                            <Film className="h-5 w-5 text-[var(--fg-muted)]" />
                          )}
                        </div>

                        <div className="min-w-0 flex-1 space-y-1.5">
                          <div className="flex items-baseline gap-1.5 flex-wrap">
                            <span className="text-[14px] font-semibold text-[var(--fg-primary)] leading-snug">
                              {historyTitle}
                            </span>
                            {item.year && (
                              <span className="text-xs text-[var(--fg-muted)] tabular-nums">({item.year})</span>
                            )}
                          </div>

                          {(seLabel || item.torrent_site || item.downloader) && (
                            <div className="flex items-center gap-1.5 flex-wrap">
                              {seLabel && <Badge tone="accent" className="font-mono">{seLabel}</Badge>}
                              {item.torrent_site && <Badge tone="neutral">{item.torrent_site}</Badge>}
                              {item.downloader && (
                                <Badge tone="neutral" className="text-[11px]">
                                  {item.downloader}
                                </Badge>
                              )}
                            </div>
                          )}

                          {showHistoryTorrentName && (
                            <div
                              className="text-[11.5px] font-mono text-[var(--fg-secondary)] line-clamp-2 break-all leading-relaxed"
                              title={item.torrent_name}
                            >
                              {item.torrent_name}
                            </div>
                          )}

                          {item.date && (
                            <div className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                              {formatRelativeTime(item.date)}
                            </div>
                          )}
                        </div>

                        <div className="shrink-0">
                          <button
                            type="button"
                            onClick={() => setDeleteHistoryTarget(item)}
                            title="删除记录"
                            aria-label={`删除下载历史 ${historyTitle}`}
                            className="h-10 w-10 md:h-7 md:w-7 rounded-lg inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--status-err-soft)] hover:text-[var(--status-err)] transition-colors cursor-pointer"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </div>
                    )
                  })}
                </div>

                {/* 分页加载更多 */}
                <div className="px-5 py-3 border-t border-[var(--mp-hairline)] flex items-center justify-center">
                  {historyHasMore ? (
                    <Button
                      size="sm"
                      variant="secondary"
                      disabled={historyLoading}
                      onClick={() => void loadHistoryPage(historyPage + 1, false)}
                    >
                      {historyLoading && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
                      加载更多（第 {historyPage + 1} 页）
                    </Button>
                  ) : (
                    <span className="text-xs text-[var(--fg-muted)]">已加载全部下载历史</span>
                  )}
                </div>
              </div>
            )}
          </DialogBody>
        </DialogContent>
      </Dialog>

      {/* 删除下载历史确认弹窗 */}
      <DangerConfirmDialog
        open={Boolean(deleteHistoryTarget)}
        onOpenChange={open => {
          if (!open && !deleteHistoryMut.isPending) setDeleteHistoryTarget(null)
        }}
        title="删除下载历史？"
        description={deleteHistoryTarget?.title || deleteHistoryTarget?.torrent_name || '该条下载历史记录'}
        impacts={['仅从下载历史列表中移除该条记录', '不会删除下载器中的任务或本地磁盘文件']}
        confirmText="删除记录"
        loading={deleteHistoryMut.isPending}
        onConfirm={() => {
          if (!deleteHistoryTarget) return
          deleteHistoryMut.mutate(deleteHistoryTarget.id)
        }}
      />
    </div>
  )
}
