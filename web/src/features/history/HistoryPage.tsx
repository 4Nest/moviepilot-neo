import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDown,
  CheckSquare,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronsLeft,
  ChevronsRight,
  Clock,
  Cloud,
  CloudUpload,
  Copy,
  CornerDownRight,
  Database,
  FolderOpen,
  FolderTree,
  HardDrive,
  Hourglass,
  LayoutGrid,
  Layers,
  List,
  ListOrdered,
  Loader2,
  MoreHorizontal,
  MoreVertical,
  Play,
  RefreshCw,
  RotateCcw,
  ScrollText,
  Search,
  Square,
  Trash2,
  X,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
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
  PageTitle,
  Select,
  Skeleton,
  Switch,
  cn,
  formatBytes,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { TransferHistoryItem } from '@/lib/api/types'
import { formatEpisodeStringRange } from '@/lib/formatEpisodes'
import { useUIStore } from '@/stores/uiStore'
import { ReorganizeDialog, type ReorganizeHistorySeed } from '@/features/files/ReorganizeDialog'
import {
  TransferQueueList,
  formatDurationShort,
  formatSpeed,
  getStageBadgeMeta,
  useTransferQueue,
  useTransferQueueActions,
  type ActiveTransferQueueItem,
} from './TransferQueuePanel'

const MODE_LABELS: Record<string, string> = {
  move: '移动',
  copy: '复制',
  link: '硬链接',
  softlink: '软链接',
  rclone_copy: 'Rclone 复制',
  rclone_move: 'Rclone 移动',
  rapid_115: '115 秒传',
  upload_115: '115 上传',
  cloud_rename_move: '云端整理',
}

const STORAGE_LABELS: Record<string, string> = {
  local: '本地',
  u115: '115',
  alipan: '阿里云盘',
  rclone: 'Rclone',
  alist: 'Alist',
  smb: 'SMB',
}

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: {
    warnings?: string[]
    deleted?: number
    [key: string]: unknown
  }
}

function toHistorySeed(item: TransferHistoryItem): ReorganizeHistorySeed {
  return {
    logid: item.id,
    src: item.src,
    src_storage: item.src_storage,
    dest_storage: item.dest_storage,
    dest: item.dest,
    mode: item.mode,
    type: item.type,
    tmdbid: item.tmdbid,
    seasons: item.seasons,
    episodes: sanitizeEpisodes(item),
    title: item.title,
  }
}

function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

function isTvItem(item: TransferHistoryItem): boolean {
  const t = (item.type || '').trim()
  if (t === '电影' || t.toLowerCase() === 'movie') return false
  return t.includes('电视') || t.includes('剧') || Boolean(item.seasons)
}

/** 过滤早期存量电影记录误写的 E00 / E0 占位集号 */
function sanitizeEpisodes(item: TransferHistoryItem): string {
  const ep = (item.episodes || '').trim()
  if (!ep) return ''
  const upper = ep.toUpperCase()
  if (!isTvItem(item) && (upper === 'E00' || upper === 'E0' || upper === '0')) {
    return ''
  }
  if (upper === 'E00' || upper === 'E0') {
    return ''
  }
  return ep
}

/** 拼接并压缩剧集季集标签（如 S01E09 或 S01 E01–E52），电影返回空串 */
function getSeasonEpisodeTagMeta(item: TransferHistoryItem): { short: string; full: string } {
  if (!isTvItem(item)) return { short: '', full: '' }
  const seasons = (item.seasons || '').trim()
  const episodes = sanitizeEpisodes(item)
  const combined = `${seasons}${episodes}`
  if (!combined) return { short: '', full: '' }
  return formatEpisodeStringRange(combined)
}

function getSeasonEpisodeTag(item: TransferHistoryItem): string {
  return getSeasonEpisodeTagMeta(item).short
}

/** 从目标/源文件名解析画质标签（分辨率 + 动态范围），如「2160p · DV」，无法识别返回空串 */
function getQualityTag(item: TransferHistoryItem): string {
  const hay = [item.dest, item.src, item.dest_fileitem?.name, item.src_fileitem?.name]
    .map(v => splitPathDirAndName(typeof v === 'string' ? v : '').name)
    .filter(Boolean)
    .join(' ')
  if (!hay) return ''
  let resolution = ''
  if (/(?:^|[^a-z0-9])(?:2160p|4k|uhd)(?:[^a-z0-9]|$)/i.test(hay)) resolution = '2160p'
  else if (/1080[pi]/i.test(hay)) resolution = '1080p'
  else if (/720p/i.test(hay)) resolution = '720p'
  else if (/(?:480|576)p/i.test(hay)) resolution = 'SD'
  let range = ''
  if (/(?:^|[^a-z0-9])(?:dv|dovi|dolby[ ._-]?vision)(?:[^a-z0-9]|$)/i.test(hay)) range = 'DV'
  else if (/hdr10\+|hdr10plus/i.test(hay)) range = 'HDR10+'
  else if (/(?:^|[^a-z0-9])hdr(?:10)?(?:[^a-z0-9]|$)/i.test(hay)) range = 'HDR'
  return [resolution, range].filter(Boolean).join(' · ')
}

/** 获取记录的文件大小（兼容 src_fileitem.size / dest_fileitem.size / filesize / size） */
function getHistoryFileSize(item: TransferHistoryItem): number {
  const candidates = [
    item.src_fileitem?.size,
    item.dest_fileitem?.size,
    item.filesize,
    item.size,
  ]
  for (const v of candidates) {
    if (typeof v === 'number' && Number.isFinite(v) && v > 0) {
      return v
    }
  }
  return 0
}

function splitPathDirAndName(fullPath?: string | null): { dir: string; name: string } {
  if (!fullPath) return { dir: '', name: '' }
  const normalized = fullPath.replace(/\\/g, '/')
  const idx = normalized.lastIndexOf('/')
  if (idx < 0) return { dir: '', name: normalized }
  return {
    dir: normalized.slice(0, idx + 1),
    name: normalized.slice(idx + 1),
  }
}

function formatCompactNaturalTime(raw?: string | null): { compact: string; full: string } {
  if (!raw) return { compact: '—', full: '' }
  const ts = Date.parse(raw.replace(' ', 'T'))
  if (Number.isNaN(ts)) return { compact: raw, full: raw }
  const d = new Date(ts)
  const now = new Date()
  const pad = (n: number) => String(n).padStart(2, '0')
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  const full = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}:${pad(d.getSeconds())}`

  const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
  const itemDayStart = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()
  const dayDiff = Math.round((todayStart - itemDayStart) / 86400000)

  if (dayDiff === 0) return { compact: `今天 ${hm}`, full }
  if (dayDiff === 1) return { compact: `昨天 ${hm}`, full }
  if (d.getFullYear() === now.getFullYear()) {
    return { compact: `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`, full }
  }
  return { compact: `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`, full }
}

function getStorageLabel(storage?: string): string {
  if (!storage) return '本地'
  return STORAGE_LABELS[storage.toLowerCase()] || storage
}

function getModeLabel(mode?: string): string {
  if (!mode) return '整理'
  return MODE_LABELS[mode.toLowerCase()] || mode
}

function copyText(text: string, label = '路径') {
  void navigator.clipboard.writeText(text)
  toast.success(`已复制${label}`)
}

/** 生成老版风格的完整数字分页序列（如 1 2 3 4 5 6 ... 183） */
function buildPaginationItems(current: number, total: number): Array<number | 'ellipsis-left' | 'ellipsis-right'> {
  if (total <= 7) {
    return Array.from({ length: total }, (_, i) => i + 1)
  }
  if (current <= 5) {
    return [1, 2, 3, 4, 5, 6, 'ellipsis-right', total]
  }
  if (current >= total - 4) {
    return [1, 'ellipsis-left', total - 5, total - 4, total - 3, total - 2, total - 1, total]
  }
  return [1, 'ellipsis-left', current - 1, current, current + 1, 'ellipsis-right', total]
}

export default function HistoryPage() {
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const [searchParams] = useSearchParams()
  const urlSearch = (searchParams.get('search') || '').trim()

  const [searchInput, setSearchInput] = useState(urlSearch)
  const [debouncedSearch, setDebouncedSearch] = useState(urlSearch)
  const [searchSuggestOpen, setSearchSuggestOpen] = useState(false)
  const searchBoxRef = useRef<HTMLDivElement>(null)

  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(50)
  const [groupMode, setGroupMode] = useState(false)
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>({})

  // URL ?search= 变化时自动同步填入筛选框
  useEffect(() => {
    if (urlSearch) {
      setSearchInput(urlSearch)
      setDebouncedSearch(urlSearch)
      setPage(1)
    }
  }, [urlSearch])

  // 点击外部关闭搜索建议浮层
  useEffect(() => {
    if (!searchSuggestOpen) return
    const handleOutside = (e: MouseEvent) => {
      if (searchBoxRef.current && !searchBoxRef.current.contains(e.target as Node)) {
        setSearchSuggestOpen(false)
      }
    }
    document.addEventListener('mousedown', handleOutside)
    return () => document.removeEventListener('mousedown', handleOutside)
  }, [searchSuggestOpen])

  // 多选与 Shift 连选
  const [selectedIds, setSelectedIds] = useState<Record<number, TransferHistoryItem>>({})
  const [mobileBatchMode, setMobileBatchMode] = useState(false)
  const [mobileExpandedPaths, setMobileExpandedPaths] = useState<Record<number, boolean>>({})
  const [desktopExpandedPaths, setDesktopExpandedPaths] = useState<Record<number, boolean>>({})
  const lastSelectIdxRef = useRef<number | null>(null)
  const pendingShiftClickRef = useRef(false)

  // 弹窗状态
  const [deleteTargets, setDeleteTargets] = useState<TransferHistoryItem[]>([])
  const [deleteSrcChecked, setDeleteSrcChecked] = useState(false)
  const [deleteDestChecked, setDeleteDestChecked] = useState(false)
  const [reorganizeTargets, setReorganizeTargets] = useState<TransferHistoryItem[]>([])
  const [clearAllOpen, setClearAllOpen] = useState(false)
  const [queueOpen, setQueueOpen] = useState(false)

  // 每次打开删除整理记录弹窗时重置为最安全的默认态（仅删记录）
  useEffect(() => {
    if (deleteTargets.length > 0) {
      setDeleteSrcChecked(false)
      setDeleteDestChecked(false)
    }
  }, [deleteTargets])

  const deleteSummary = useMemo(() => {
    let totalBytes = 0
    let srcCount = 0
    let destCount = 0
    let cloudDestCount = 0
    let strmCount = 0
    const srcStorages = new Set<string>()
    const destStorages = new Set<string>()
    for (const item of deleteTargets) {
      totalBytes += getHistoryFileSize(item)
      if (item.src?.trim()) {
        srcCount += 1
        srcStorages.add(getStorageLabel(item.src_storage))
      }
      const hasDestFile = Boolean(item.dest?.trim() || item.cloud_path?.trim() || item.strm_path?.trim())
      if (hasDestFile) {
        destCount += 1
        destStorages.add(getStorageLabel(item.dest_storage))
        const ds = (item.dest_storage || '').toLowerCase()
        if (ds === 'u115' || ds === '115' || Boolean(item.cloud_path?.trim())) {
          cloudDestCount += 1
        }
        if (item.strm_path?.trim()) {
          strmCount += 1
        }
      }
    }
    return {
      totalBytes,
      srcCount,
      destCount,
      cloudDestCount,
      strmCount,
      srcStorageText: Array.from(srcStorages).join(' / ') || '本地',
      destStorageText: Array.from(destStorages).join(' / ') || '媒体库',
    }
  }, [deleteTargets])

  // 搜索防抖 300ms
  useEffect(() => {
    const t = window.setTimeout(() => {
      setDebouncedSearch(searchInput.trim())
      setPage(1)
    }, 300)
    return () => window.clearTimeout(t)
  }, [searchInput])

  // 当搜索词为「成功」/「失败」时兼容透传 status 参数 + title 参数，其余按通配符搜索
  const effectiveQuery = useMemo(() => {
    if (debouncedSearch === '成功') {
      return { title: undefined as string | undefined, status: 'true' as string | undefined }
    }
    if (debouncedSearch === '失败') {
      return { title: undefined as string | undefined, status: 'false' as string | undefined }
    }
    return { title: debouncedSearch || undefined, status: undefined as string | undefined }
  }, [debouncedSearch])

  const historyQ = useQuery({
    queryKey: ['history', 'transfer', page, pageSize, effectiveQuery.title ?? '', effectiveQuery.status ?? ''],
    queryFn: async () => {
      const res = await api.get<{
        data?: { list?: TransferHistoryItem[]; total?: number }
        list?: TransferHistoryItem[]
        total?: number
      }>('history/transfer', {
        page,
        count: pageSize,
        title: effectiveQuery.title,
        status: effectiveQuery.status,
      })
      const list = res?.data?.list || res?.list || (Array.isArray(res) ? res : [])
      const total = res?.data?.total ?? res?.total ?? list.length
      return { list, total }
    },
    placeholderData: keepPreviousData,
  })

  const queueQ = useTransferQueue(true)
  const activeQueueItems = useMemo(() => queueQ.data || [], [queueQ.data])
  const { busyKey: queueBusyKey, forceUploadMut, cancelMut } = useTransferQueueActions()

  // 与当前分页/搜索筛选协同：仅在第 1 页且未限定「失败」时将进行中任务作为置顶记录行融入列表
  const visibleActiveQueueItems = useMemo(() => {
    if (page !== 1 || effectiveQuery.status === 'false') return []
    const kw = (effectiveQuery.title || '').trim().toLowerCase()
    if (!kw) return activeQueueItems
    const plain = kw.replace(/[*?]+/g, '')
    if (!plain) return activeQueueItems
    return activeQueueItems.filter(it =>
      [it.title, it.src, it.dest, it.category].some(s => (s || '').toLowerCase().includes(plain)),
    )
  }, [activeQueueItems, page, effectiveQuery.status, effectiveQuery.title])

  const transferNowMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('transfer/now'),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '触发整理失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已触发立即整理')
      void queryClient.invalidateQueries({ queryKey: ['transfer', 'queue'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发整理失败'),
  })

  const deleteMut = useMutation({
    mutationFn: async ({
      items,
      deleteSrc,
      deleteDest,
    }: {
      items: TransferHistoryItem[]
      deleteSrc: boolean
      deleteDest: boolean
      scope?: 'record' | 'src' | 'dest' | 'all'
    }) => {
      let okCount = 0
      let failCount = 0
      let firstError = ''
      const warnings: string[] = []
      for (const item of items) {
        const res = await api.delete<ApiWriteResult>('history/transfer', {
          params: {
            id: item.id,
            logid: item.id,
            deletesrc: deleteSrc,
            deletedest: deleteDest,
          },
        })
        const errMsg = getApiFailureMessage(res, '删除历史记录失败')
        if (errMsg) {
          failCount += 1
          firstError ||= errMsg
        } else {
          okCount += 1
          if (Array.isArray(res?.data?.warnings) && res.data.warnings.length > 0) {
            warnings.push(...res.data.warnings)
          }
        }
      }
      return { okCount, failCount, firstError, warnings, deleteSrc, deleteDest }
    },
    onSuccess: result => {
      if (result.failCount > 0) {
        toast.error(
          result.okCount > 0
            ? `删除部分失败：成功 ${result.okCount} 条，失败 ${result.failCount} 条（${result.firstError || '删除失败'}）`
            : result.firstError || '删除失败',
        )
        if (result.okCount > 0) {
          setDeleteTargets([])
          setSelectedIds({})
          void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
        }
        return
      }
      const scopeHint =
        result.deleteSrc && result.deleteDest
          ? '（含源文件与媒体库文件）'
          : result.deleteSrc
            ? '（含源文件）'
            : result.deleteDest
              ? '（含媒体库文件）'
              : ''
      if (result.warnings.length > 0) {
        toast.warning(`已删除 ${result.okCount} 条历史记录${scopeHint}，部分文件提示：${result.warnings[0]}`)
      } else {
        toast.success(`已删除 ${result.okCount} 条历史记录${scopeHint}`)
      }
      setDeleteTargets([])
      setSelectedIds({})
      void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除失败'),
  })

  const clearAllMut = useMutation({
    mutationFn: () => api.delete<ApiWriteResult>('history/empty/transfer'),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '清空整理记录失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      const count = res?.data?.deleted
      toast.success(typeof count === 'number' ? `已清空 ${count} 条整理记录` : '已清空全部整理记录')
      setClearAllOpen(false)
      setSelectedIds({})
      setPage(1)
      void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '清空整理记录失败'),
  })

  const rows = useMemo(() => historyQ.data?.list || [], [historyQ.data?.list])
  const total = historyQ.data?.total || 0
  const totalPages = Math.max(1, Math.ceil(total / pageSize))
  const beginIndex = total === 0 ? 0 : (page - 1) * pageSize + 1
  const endIndex = Math.min(total, page * pageSize)
  const paginationItems = useMemo(() => buildPaginationItems(page, totalPages), [page, totalPages])

  // 搜索建议词（与老版一致：固定 失败 / 成功 + 当前页作品名去重）
  const searchSuggestions = useMemo(() => {
    const titles = Array.from(new Set(rows.map(r => (r.title || '').trim()).filter(Boolean))).slice(0, 10)
    const all = ['失败', '成功', ...titles]
    const kw = searchInput.trim().toLowerCase()
    if (!kw || kw === '失败' || kw === '成功') return all
    const filtered = all.filter(item => item.toLowerCase().includes(kw))
    return filtered.length > 0 ? filtered : all
  }, [rows, searchInput])

  const applySearchValue = (value: string) => {
    setSearchInput(value)
    setDebouncedSearch(value.trim())
    setPage(1)
    setSearchSuggestOpen(false)
  }

  const selectedArray = Object.values(selectedIds)
  const allRowsSelected = rows.length > 0 && rows.every(r => Boolean(selectedIds[r.id]))

  // 按 title 分组
  const groupedRows = useMemo(() => {
    const map = new Map<string, TransferHistoryItem[]>()
    for (const r of rows) {
      const key = r.title?.trim() || '未识别条目'
      const arr = map.get(key)
      if (arr) arr.push(r)
      else map.set(key, [r])
    }
    return Array.from(map.entries()).map(([title, items]) => ({ title, items }))
  }, [rows])

  const toggleRowSelect = (item: TransferHistoryItem, idx: number, shiftKey: boolean) => {
    setSelectedIds(prev => {
      const next = { ...prev }
      if (shiftKey && lastSelectIdxRef.current !== null) {
        const start = Math.min(lastSelectIdxRef.current, idx)
        const end = Math.max(lastSelectIdxRef.current, idx)
        for (let i = start; i <= end; i++) {
          const target = rows[i]
          if (target) next[target.id] = target
        }
      } else if (next[item.id]) {
        delete next[item.id]
      } else {
        next[item.id] = item
      }
      return next
    })
    lastSelectIdxRef.current = idx
  }

  const toggleAllSelect = () => {
    if (allRowsSelected) {
      setSelectedIds({})
    } else {
      const next: Record<number, TransferHistoryItem> = {}
      for (const r of rows) next[r.id] = r
      setSelectedIds(next)
    }
  }

  const toggleGroupSelect = (items: TransferHistoryItem[]) => {
    const allIn = items.every(i => Boolean(selectedIds[i.id]))
    setSelectedIds(prev => {
      const next = { ...prev }
      for (const i of items) {
        if (allIn) delete next[i.id]
        else next[i.id] = i
      }
      return next
    })
  }

  const renderDesktopRow = (item: TransferHistoryItem, idx: number) => {
    const checked = Boolean(selectedIds[item.id])
    const srcSplit = splitPathDirAndName(item.src)
    const destSplit = splitPathDirAndName(item.dest)
    const cloudSplit = splitPathDirAndName(item.cloud_path)
    const strmSplit = splitPathDirAndName(item.strm_path)
    const showCloudPath = Boolean(item.cloud_path && item.cloud_path !== item.dest)
    const timeMeta = formatCompactNaturalTime(item.date)
    const fileSize = getHistoryFileSize(item)
    const episodeMeta = getSeasonEpisodeTagMeta(item)
    const qualityTag = getQualityTag(item)
    const secondaryLine = item.category || [item.year, item.type].filter(Boolean).join(' · ') || item.type || ''
    const pathExpanded = Boolean(desktopExpandedPaths[item.id])
    const hasAnyPath = Boolean(item.src || item.dest || showCloudPath || item.strm_path)
    // 路径为次要信息：默认仅单行展示文件名（title 悬停可看全路径），展开后显示完整目录 + 文件名
    const renderPathText = (split: { dir: string; name: string }, nameClass: string) =>
      pathExpanded ? (
        <>
          <span className="text-[var(--fg-muted)]/75">{split.dir}</span>
          <span className={nameClass}>{split.name}</span>
        </>
      ) : (
        <span className={nameClass}>{split.name || split.dir}</span>
      )
    const pathTextClass = cn(
      'flex-1 min-w-0 text-[12px] leading-[1.42]',
      pathExpanded ? 'break-words [overflow-wrap:anywhere]' : 'truncate',
    )
    const rowAlignClass = pathExpanded ? 'align-top' : 'align-middle'

    return (
      <tr
        key={item.id}
        className={cn(
          'border-b border-[var(--mp-hairline)] transition-colors',
          rowAlignClass,
          checked ? 'bg-[var(--tile-selected-bg)]' : 'hover:bg-[var(--tile-bg)]/70',
        )}
      >
        {/* 1. 复选框列 */}
        <td className={cn('w-[44px] pl-4 pr-2 py-2.5', rowAlignClass)}>
          <div className={cn('flex items-center', pathExpanded && 'pt-[4px]')}>
            <Checkbox
              checked={checked}
              aria-label={`选择 ${item.title || item.src || `记录 #${item.id}`}`}
              onClick={e => {
                e.stopPropagation()
                pendingShiftClickRef.current = e.shiftKey
              }}
              onCheckedChange={() => {
                const shiftKey = pendingShiftClickRef.current
                pendingShiftClickRef.current = false
                toggleRowSelect(item, idx, shiftKey)
              }}
            />
          </div>
        </td>

        {/* 2. 主信息列：无海报纯文本高密度排版，完整展示片名与季度集数 */}
        <td
          className={cn(
            'px-3 py-2.5 min-w-0',
            rowAlignClass,
            groupMode ? 'w-[176px] max-w-[196px]' : 'w-[250px] xl:w-[290px] max-w-[290px]',
          )}
        >
          <div className="min-w-0 space-y-1">
            {groupMode ? (
              <div
                className="text-[13px] font-semibold text-[var(--fg-primary)] leading-[1.4] break-words tabular-nums"
                title={episodeMeta.full || item.title || '未识别'}
              >
                {episodeMeta.full ? (
                  <span
                    title={episodeMeta.full}
                    className="inline-block max-w-[140px] truncate align-middle px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11.5px] font-semibold leading-[1.4] tabular-nums"
                  >
                    {episodeMeta.short || episodeMeta.full}
                  </span>
                ) : (
                  <span>{item.year || item.title || '单集'}</span>
                )}
              </div>
            ) : (
              <div
                className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.42] break-words"
                title={[item.title, episodeMeta.full].filter(Boolean).join(' ') || '未识别'}
              >
                <span>{item.title || '未识别'}</span>
                {episodeMeta.full && (
                  <span
                    title={episodeMeta.full}
                    className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11px] font-semibold leading-[1.4] tabular-nums"
                  >
                    {episodeMeta.short || episodeMeta.full}
                  </span>
                )}
              </div>
            )}
            {(qualityTag || secondaryLine) && (
              <div className="flex flex-wrap items-center gap-1.5 min-w-0 leading-[1.35]">
                {qualityTag && (
                  <span className="shrink-0 h-[18px] px-1.5 rounded-[5px] inline-flex items-center bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums">
                    {qualityTag}
                  </span>
                )}
                {secondaryLine && (
                  <span className="text-[11.5px] text-[var(--fg-muted)] truncate min-w-0">{secondaryLine}</span>
                )}
              </div>
            )}
          </div>
        </td>

        {/* 3. 多行结构化路径列（次要信息：默认单行文件名，可展开完整路径） */}
        <td className={cn('relative px-3 py-2.5 min-w-[260px]', rowAlignClass)}>
          <div className={cn('flex flex-col gap-1 min-w-0 py-0.5', hasAnyPath && 'pr-7')}>
            {/* 源路径行 */}
            {item.src && (
              <div className="flex items-start gap-1.5 min-w-0">
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {getStorageLabel(item.src_storage)}
                </span>
                <span className={cn(pathTextClass, 'mp-privacy')} title={item.src}>
                  {renderPathText(srcSplit, 'text-[var(--fg-secondary)]')}
                </span>
              </div>
            )}

            {/* 目标路径行 */}
            {item.dest && (
              <div className="flex items-start gap-1.5 min-w-0">
                <CornerDownRight className="h-3.5 w-3.5 text-[var(--fg-muted)]/60 shrink-0 mt-[2px]" />
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {getStorageLabel(item.dest_storage)}
                </span>
                <span className={cn(pathTextClass, 'mp-privacy')} title={item.dest}>
                  {renderPathText(destSplit, 'text-[var(--fg-primary)]/90')}
                </span>
              </div>
            )}

            {/* 云盘路径行 */}
            {showCloudPath && item.cloud_path && (
              <div className="flex items-start gap-1.5 min-w-0">
                <CornerDownRight className="h-3.5 w-3.5 text-[var(--status-info)]/75 shrink-0 mt-[2px]" />
                <span className="inline-flex shrink-0 items-center gap-1 px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--status-info-soft)] text-[var(--status-info)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  <Cloud className="h-3 w-3" />
                  云盘
                </span>
                <span className={cn(pathTextClass, 'mp-privacy')} title={item.cloud_path}>
                  {renderPathText(cloudSplit, 'text-[var(--status-info)]')}
                </span>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation()
                    copyText(item.cloud_path || '', '云盘路径')
                  }}
                  title="复制云盘路径"
                  aria-label="复制云盘路径"
                  className="h-5 w-5 mt-[1px] rounded-[5px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--status-info)] hover:bg-[var(--status-info-soft)] transition-colors cursor-pointer shrink-0"
                >
                  <Copy className="h-3 w-3" />
                </button>
              </div>
            )}

            {/* STRM 路径行 */}
            {item.strm_path && (
              <div className="flex items-start gap-1.5 min-w-0">
                <CornerDownRight className="h-3.5 w-3.5 text-[var(--fg-muted)]/75 shrink-0 mt-[2px]" />
                <span className="inline-flex shrink-0 items-center gap-1 px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  <LayoutGrid className="h-3 w-3" />
                  STRM
                </span>
                <span className={pathTextClass} title={item.strm_path}>
                  {renderPathText(strmSplit, 'text-[var(--fg-secondary)]')}
                </span>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation()
                    copyText(item.strm_path || '', 'STRM 路径')
                  }}
                  title="复制 STRM 路径"
                  aria-label="复制 STRM 路径"
                  className="h-5 w-5 mt-[1px] rounded-[5px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer shrink-0"
                >
                  <Copy className="h-3 w-3" />
                </button>
              </div>
            )}

            {/* 失败原因 */}
            {!item.status && item.errmsg && (
              <div className="text-[11.5px] text-[var(--status-err)] bg-[var(--status-err-soft)] rounded-md px-2 py-1 mt-0.5">
                {item.errmsg}
              </div>
            )}
          </div>
          {hasAnyPath && (
            <button
              type="button"
              onClick={e => {
                e.stopPropagation()
                setDesktopExpandedPaths(prev => ({ ...prev, [item.id]: !pathExpanded }))
              }}
              title={pathExpanded ? '收起完整路径' : '展开完整路径'}
              aria-label={pathExpanded ? '收起完整路径' : '展开完整路径'}
              aria-expanded={pathExpanded}
              className={cn(
                'absolute right-2 h-6 w-6 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer',
                pathExpanded ? 'top-2.5' : 'top-1/2 -translate-y-1/2',
              )}
            >
              <ChevronDown className={cn('h-3.5 w-3.5 transition-transform duration-150', pathExpanded && 'rotate-180')} />
            </button>
          )}
        </td>

        {/* 4. 状态 / 大小与时间列（1:1 对齐老版紧凑双行） */}
        <td className={cn('w-[172px] px-3 py-2.5 whitespace-nowrap', rowAlignClass)}>
          <div className="flex flex-col gap-[5px]">
            <div className="flex items-center gap-1.5">
              {item.status ? (
                <span className="h-[22px] px-2 rounded-[6px] text-[11.5px] font-medium inline-flex items-center bg-[var(--status-ok-soft)] text-[var(--status-ok)]">
                  成功
                </span>
              ) : (
                <span
                  title={item.errmsg || '整理失败'}
                  className="h-[22px] px-2 rounded-[6px] text-[11.5px] font-medium inline-flex items-center bg-[var(--status-err-soft)] text-[var(--status-err)] cursor-help"
                >
                  失败
                </span>
              )}
              <span
                className={cn(
                  'h-[22px] px-2 rounded-[6px] text-[11.5px] font-medium inline-flex items-center gap-1',
                  item.mode === 'rapid_115'
                    ? 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
                    : item.mode === 'upload_115'
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                      : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                )}
              >
                {item.mode === 'rapid_115' && <Zap className="h-3 w-3 shrink-0" />}
                {item.mode === 'upload_115' && <CloudUpload className="h-3 w-3 shrink-0" />}
                {getModeLabel(item.mode)}
              </span>
            </div>

            <div className="flex items-center gap-1 text-[12px] text-[var(--fg-muted)] tabular-nums leading-tight">
              {fileSize > 0 && (
                <>
                  <span>{formatBytes(fileSize, 2)}</span>
                  <span className="opacity-45">·</span>
                </>
              )}
              <span title={timeMeta.full}>{timeMeta.compact}</span>
            </div>
          </div>
        </td>

        {/* 5. 操作列：28×28 三点菜单 */}
        <td className={cn('w-[44px] pl-1 pr-3 py-2.5 text-right', rowAlignClass)}>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button
                type="button"
                className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
                title="更多操作"
                aria-label="更多操作"
              >
                <MoreVertical className="h-4 w-4" />
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => setReorganizeTargets([item])}>
                <RotateCcw className="h-3.5 w-3.5" />
                重新整理
              </DropdownMenuItem>
              {!item.status && (
                <DropdownMenuItem
                  onSelect={() =>
                    openLogModal({
                      scope: 'transfer',
                      traceId: item.trace_id || undefined,
                      search: item.trace_id ? undefined : item.title || item.src,
                    })
                  }
                >
                  <ScrollText className="h-3.5 w-3.5" />
                  查看失败日志
                </DropdownMenuItem>
              )}
              <DropdownMenuSeparator />
              <DropdownMenuItem danger onSelect={() => setDeleteTargets([item])}>
                <Trash2 className="h-3.5 w-3.5" />
                删除记录
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </td>
      </tr>
    )
  }

  const renderActiveQueueDesktopRow = (qItem: ActiveTransferQueueItem) => {
    const badge = getStageBadgeMeta(qItem)
    const pct = Math.max(0, Math.min(100, Number(qItem.progress) || 0))
    const isUploading = qItem.state === 'uploading' || qItem.state === 'completing'
    const isWaiting = qItem.state === 'waiting_rapid'
    const isChecking = qItem.state === 'hashing' || qItem.state === 'rapid_checking'
    const speedText = formatSpeed(qItem.speed_bps)
    const etaText = formatDurationShort(qItem.eta_seconds)
    const totalBytes = qItem.total_bytes || 0
    const uploadedBytes = qItem.uploaded_bytes || 0
    const isBusy = queueBusyKey === qItem.key

    const synthItem: TransferHistoryItem = {
      id: -1,
      title: qItem.title,
      type: qItem.type,
      image: qItem.image,
      seasons: qItem.seasons,
      episodes: qItem.episodes,
      src: qItem.src,
      dest: qItem.dest,
      category: qItem.category,
      status: true,
    }
    const episodeMeta = getSeasonEpisodeTagMeta(synthItem)
    const qualityTag = (qItem.quality || '').trim() || getQualityTag(synthItem)
    const srcSplit = splitPathDirAndName(qItem.src)
    const destSplit = splitPathDirAndName(qItem.dest)
    const srcStorageLabel = getStorageLabel(qItem.src_storage || 'local')
    const destStorageLabel = getStorageLabel(qItem.dest_storage || 'u115')

    const metaSegments: string[] = []
    if (isUploading) {
      if (speedText) metaSegments.push(speedText)
      if (etaText) metaSegments.push(`剩余 ${etaText}`)
      if (qItem.total_parts && qItem.total_parts > 0) {
        metaSegments.push(`分片 ${qItem.part_num || 0}/${qItem.total_parts}`)
      }
    } else if (isWaiting) {
      if (qItem.retry_count && qItem.max_retries) {
        metaSegments.push(`已校验 ${qItem.retry_count}/${qItem.max_retries} 次`)
      }
      if (qItem.upload_at) metaSegments.push(`预计上传 ${qItem.upload_at.slice(11, 16) || qItem.upload_at}`)
      if (qItem.local_strm_ready) metaSegments.push('本地临时 STRM 可播')
    } else if (isChecking) {
      metaSegments.push(qItem.stage_label || '正在计算特征并探测 115 秒传')
    } else {
      metaSegments.push(qItem.stage_label || '正在处理中')
    }

    const sizeProgressText =
      isUploading && totalBytes > 0
        ? `${formatBytes(uploadedBytes, 1)} / ${formatBytes(totalBytes, 1)}`
        : totalBytes > 0
          ? formatBytes(totalBytes, 2)
          : qItem.started_at
            ? formatCompactNaturalTime(qItem.started_at).compact
            : '进行中'

    return (
      <tr
        key={`active-${qItem.key}`}
        data-testid="history-active-transfer-row"
        className="border-b border-[var(--mp-hairline)] bg-[color-mix(in_srgb,var(--accent-primary)_4%,transparent)] hover:bg-[color-mix(in_srgb,var(--accent-primary)_7%,transparent)] transition-colors align-middle"
      >
        {/* 1. 状态脉冲指示点（对齐复选框列 44px，不参与历史批量删除） */}
        <td className="w-[44px] pl-4 pr-2 py-2.5 align-middle">
          <div className="flex items-center justify-center w-4" title={badge.label}>
            <span
              className={cn(
                'h-2 w-2 rounded-full mp-dot-pulse',
                isWaiting
                  ? 'bg-[var(--status-warn)]'
                  : isChecking
                    ? 'bg-[var(--status-info)]'
                    : qItem.state === 'completing'
                      ? 'bg-[var(--status-ok)]'
                      : 'bg-[var(--accent-primary)]',
              )}
            />
          </div>
        </td>

        {/* 2. 片名 + 季集 + 规格（无海报，与已完成记录像素级同构） */}
        <td
          className={cn(
            'px-3 py-2.5 min-w-0 align-middle',
            groupMode ? 'w-[176px] max-w-[196px]' : 'w-[250px] xl:w-[290px] max-w-[290px]',
          )}
        >
          <div className="min-w-0 space-y-1">
            <div
              className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.42] break-words"
              title={[qItem.title, episodeMeta.full].filter(Boolean).join(' ') || qItem.dest || '整理中'}
            >
              <span>{qItem.title || destSplit.name || srcSplit.name || '整理中'}</span>
              {episodeMeta.full && (
                <span
                  title={episodeMeta.full}
                  className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11px] font-semibold leading-[1.4] tabular-nums"
                >
                  {episodeMeta.short || episodeMeta.full}
                </span>
              )}
            </div>
            {(qualityTag || qItem.category) && (
              <div className="flex flex-wrap items-center gap-1.5 min-w-0 leading-[1.35]">
                {qualityTag && (
                  <span className="shrink-0 h-[18px] px-1.5 rounded-[5px] inline-flex items-center bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums">
                    {qualityTag}
                  </span>
                )}
                {qItem.category && (
                  <span className="text-[11.5px] text-[var(--fg-muted)] truncate min-w-0">{qItem.category}</span>
                )}
              </div>
            )}
          </div>
        </td>

        {/* 3. 路径 + 紧凑内联进度条 + 速率/分片实时指标 */}
        <td className="px-3 py-2.5 min-w-[260px] align-middle">
          <div className="flex flex-col gap-1 min-w-0 py-0.5">
            {qItem.src && (
              <div className="flex items-start gap-1.5 min-w-0">
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {srcStorageLabel}
                </span>
                <span className="flex-1 min-w-0 text-[12px] leading-[1.42] truncate text-[var(--fg-secondary)] mp-privacy" title={qItem.src}>
                  {srcSplit.name || qItem.src}
                </span>
              </div>
            )}

            {qItem.dest && (
              <div className="flex items-start gap-1.5 min-w-0">
                <CornerDownRight className="h-3.5 w-3.5 text-[var(--fg-muted)]/60 shrink-0 mt-[2px]" />
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {destStorageLabel}
                </span>
                <span className="flex-1 min-w-0 text-[12px] leading-[1.42] truncate text-[var(--fg-primary)]/90 mp-privacy" title={qItem.dest}>
                  {destSplit.name || qItem.dest}
                </span>
              </div>
            )}

            {/* 内联精致 3px 进度轨 + 速率/剩余时间/分片 */}
            <div className="mt-0.5 space-y-1">
              <div
                role="progressbar"
                aria-valuenow={Math.round(pct)}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-label={`${qItem.title || '整理任务'} 进度`}
                className="h-[3px] w-full rounded-full bg-[var(--surface-recessed)] overflow-hidden"
              >
                {isChecking ? (
                  <div className="h-full w-1/3 rounded-full bg-[var(--status-info)]/80 animate-pulse" />
                ) : isWaiting ? (
                  <div className="h-full w-full rounded-full bg-[var(--status-warn)]/35" />
                ) : (
                  <div
                    className={cn(
                      'h-full rounded-full transition-[width] duration-300 ease-out',
                      qItem.state === 'completing' ? 'bg-[var(--status-ok)]' : 'bg-[var(--accent-primary)]',
                    )}
                    style={{ width: `${Math.max(pct, isUploading ? 2 : 0)}%` }}
                  />
                )}
              </div>
              {metaSegments.length > 0 && (
                <div className="text-[11.5px] text-[var(--fg-muted)] tabular-nums truncate">
                  {metaSegments.join(' · ')}
                </div>
              )}
            </div>
          </div>
        </td>

        {/* 4. 状态徽章 + 百分比 / 已传与总大小（172px 严格对齐） */}
        <td className="w-[172px] px-3 py-2.5 whitespace-nowrap align-middle">
          <div className="flex flex-col gap-[5px]">
            <div className="flex items-center gap-1.5">
              <span
                className={cn(
                  'h-[22px] px-2 rounded-[6px] text-[11.5px] font-medium inline-flex items-center gap-1',
                  badge.className,
                )}
              >
                {isUploading ? (
                  <CloudUpload className="h-3 w-3 shrink-0" />
                ) : isWaiting ? (
                  <Clock className="h-3 w-3 shrink-0" />
                ) : isChecking ? (
                  <Loader2 className="h-3 w-3 shrink-0 animate-spin" />
                ) : null}
                {badge.label}
              </span>
              {isUploading && (
                <span className="text-[12px] font-semibold tabular-nums text-[var(--fg-primary)]">
                  {pct.toFixed(1)}%
                </span>
              )}
            </div>
            <div className="text-[12px] text-[var(--fg-muted)] tabular-nums leading-tight">{sizeProgressText}</div>
          </div>
        </td>

        {/* 5. 操作列（同款 28×28 三点菜单） */}
        <td className="w-[44px] pl-1 pr-3 py-2.5 text-right align-middle">
          {qItem.can_force_upload || qItem.can_cancel ? (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <button
                  type="button"
                  disabled={isBusy}
                  className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer disabled:opacity-40"
                  title="任务操作"
                  aria-label={`操作 ${qItem.title || qItem.key}`}
                >
                  <MoreVertical className="h-4 w-4" />
                </button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {qItem.can_force_upload && (
                  <DropdownMenuItem disabled={isBusy} onSelect={() => forceUploadMut.mutate(qItem.key)}>
                    <Play className="h-3.5 w-3.5" />
                    立即上传至 115
                  </DropdownMenuItem>
                )}
                {qItem.can_force_upload && qItem.can_cancel && <DropdownMenuSeparator />}
                {qItem.can_cancel && (
                  <DropdownMenuItem danger disabled={isBusy} onSelect={() => cancelMut.mutate(qItem.key)}>
                    <Square className="h-3.5 w-3.5" />
                    取消上传（保留分片续传）
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          ) : null}
        </td>
      </tr>
    )
  }

  return (
    <div className="space-y-4">
      <PageTitle>整理历史</PageTitle>
      {/* ==================== 桌面端：1:1 老版高密度单卡片工作台 ==================== */}
      <div className="hidden md:flex flex-col mp-card overflow-hidden">
        {/* 顶部 54px 标准工具栏 */}
        <div className="min-h-[54px] px-4 py-2.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2.5">
          {/* 左：单框组合搜索（支持 * ? 通配符 + 快捷状态/片名下拉建议） */}
          <div ref={searchBoxRef} className="relative w-[260px] xl:w-[300px]">
            <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
            <Input
              value={searchInput}
              onFocus={() => setSearchSuggestOpen(true)}
              onChange={e => {
                setSearchInput(e.target.value)
                setSearchSuggestOpen(true)
              }}
              onKeyDown={e => {
                if (e.key === 'Escape') setSearchSuggestOpen(false)
                if (e.key === 'Enter') {
                  setDebouncedSearch(searchInput.trim())
                  setPage(1)
                  setSearchSuggestOpen(false)
                }
              }}
              placeholder="搜索 (支持 * ? 通配符)"
              aria-label="搜索 (支持 * ? 通配符)"
              className="pl-8 pr-12 h-8 text-xs"
            />
            <div className="absolute right-1.5 top-1/2 -translate-y-1/2 flex items-center gap-0.5">
              {searchInput && (
                <button
                  type="button"
                  onClick={() => applySearchValue('')}
                  title="清空搜索"
                  aria-label="清空搜索"
                  className="h-5 w-5 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              )}
              <button
                type="button"
                onClick={() => setSearchSuggestOpen(prev => !prev)}
                title="快捷筛选"
                aria-label="快捷筛选"
                className="h-5 w-5 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
              >
                <ChevronDown className={cn('h-3.5 w-3.5 transition-transform', searchSuggestOpen && 'rotate-180')} />
              </button>
            </div>

            {searchSuggestOpen && (
              <div
                className="absolute left-0 right-0 top-[calc(100%+4px)] z-[var(--z-dropdown)] rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-elevated)] [box-shadow:var(--menu-shadow)] py-1 max-h-[260px] overflow-y-auto"
              >
                {searchSuggestions.map((hint, i) => {
                  const isStatusHint = hint === '失败' || hint === '成功'
                  const active = searchInput.trim() === hint
                  return (
                    <React.Fragment key={hint}>
                      {i === 2 && searchSuggestions.length > 2 && (
                        <div className="my-1 border-t border-[var(--mp-hairline)]" />
                      )}
                      <button
                        type="button"
                        onClick={() => applySearchValue(hint)}
                        className={cn(
                          'w-full px-3 py-1.5 text-left text-xs flex items-center gap-2 transition-colors cursor-pointer',
                          active
                            ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        {isStatusHint && (
                          <span
                            className={cn(
                              'h-1.5 w-1.5 rounded-full shrink-0',
                              hint === '成功' ? 'bg-[var(--status-ok)]' : 'bg-[var(--status-err)]',
                            )}
                          />
                        )}
                        <span className="truncate">{hint}</span>
                      </button>
                    </React.Fragment>
                  )
                })}
              </div>
            )}
          </div>

          {/* 右：批量条（选中才显） + 整理队列 + 分组/列表视图 + 更多 */}
          <div className="flex items-center gap-1.5 flex-wrap">
            {selectedArray.length > 0 && (
              <>
                <span className="px-2 h-6 rounded-md text-xs font-medium tabular-nums bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center">
                  已选 {selectedArray.length} 项
                </span>
                <Button size="xs" variant="ghost" onClick={() => setSelectedIds({})}>
                  取消全选
                </Button>
                <Button
                  size="xs"
                  variant="secondary"
                  onClick={() => setReorganizeTargets(selectedArray)}
                >
                  <RotateCcw className="h-3 w-3" />
                  批量重新整理
                </Button>
                <Button size="xs" variant="danger" onClick={() => setDeleteTargets(selectedArray)}>
                  <Trash2 className="h-3 w-3" />
                  批量删除
                </Button>
                <span className="h-4 w-px bg-[var(--mp-hairline)] mx-1" />
              </>
            )}

            <Button size="sm" variant="secondary" onClick={() => setQueueOpen(true)}>
              <Hourglass className="h-3.5 w-3.5" />
              整理队列
              {activeQueueItems.length > 0 && (
                <span className="ml-0.5 px-1.5 h-[18px] rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11px] font-semibold tabular-nums inline-flex items-center">
                  {activeQueueItems.length}
                </span>
              )}
            </Button>

            <Button
              size="sm"
              variant={groupMode ? 'tonal' : 'ghost'}
              onClick={() => setGroupMode(prev => !prev)}
              aria-label={groupMode ? '切回列表视图' : '切换分组视图'}
            >
              {groupMode ? <List className="h-3.5 w-3.5" /> : <Layers className="h-3.5 w-3.5" />}
              {groupMode ? '列表视图' : '分组视图'}
            </Button>

            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="icon" variant="ghost" title="更多操作" aria-label="更多操作">
                  <MoreHorizontal className="h-4 w-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => void historyQ.refetch()}>
                  <RefreshCw className={cn('h-3.5 w-3.5', historyQ.isFetching && 'animate-spin')} />
                  刷新列表
                </DropdownMenuItem>
                <DropdownMenuItem onSelect={() => transferNowMut.mutate()}>
                  <Play className="h-3.5 w-3.5" />
                  立即触发整理
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  danger
                  disabled={total === 0 && rows.length === 0}
                  onSelect={() => setClearAllOpen(true)}
                >
                  <Trash2 className="h-3.5 w-3.5" />
                  清空全部记录
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        {/* 4 列高密度表格（空态且无进行中任务时隐藏表头；进行中上传直接融入表格置顶记录行） */}
        {historyQ.isLoading && !historyQ.data && visibleActiveQueueItems.length === 0 ? (
          <div className="p-4 space-y-2.5">
            {Array.from({ length: 6 }).map((_, i) => (
              <Skeleton key={i} className="h-14 w-full rounded-lg" />
            ))}
          </div>
        ) : rows.length === 0 && visibleActiveQueueItems.length === 0 ? (
          <EmptyState
            icon={<FolderTree className="h-8 w-8" />}
            title="暂无整理记录"
            action={
              searchInput ? (
                <Button size="sm" variant="tonal" onClick={() => applySearchValue('')}>
                  清空搜索条件
                </Button>
              ) : undefined
            }
          />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[820px] table-fixed border-collapse text-left">
              <thead>
                <tr className="h-[38px] bg-[var(--surface-recessed)] border-b border-[var(--mp-hairline)] text-[12px] font-medium text-[var(--fg-muted)]">
                  <th className="w-[44px] pl-4 pr-2">
                    <Checkbox checked={allRowsSelected} onCheckedChange={toggleAllSelect} aria-label="全选本页记录" />
                  </th>
                  <th
                    className={cn(
                      'px-3 font-medium',
                      groupMode ? 'w-[200px] max-w-[200px]' : 'w-[260px] xl:w-[290px] max-w-[290px]',
                    )}
                  >
                    {groupMode ? '季集' : '标题'}
                  </th>
                  <th className="px-3 font-medium min-w-[260px]">路径</th>
                  <th className="w-[172px] px-3 font-medium">状态 / 大小</th>
                  <th className="w-[44px] pl-1 pr-3" aria-label="行操作" />
                </tr>
              </thead>
              <tbody>
                {visibleActiveQueueItems.map(qItem => renderActiveQueueDesktopRow(qItem))}
                {groupMode
                  ? groupedRows.map(group => {
                      const collapsed = Boolean(collapsedGroups[group.title])
                      const groupAllSelected = group.items.every(i => Boolean(selectedIds[i.id]))
                      return (
                        <React.Fragment key={group.title}>
                          <tr className="bg-[var(--surface-recessed)] border-b border-[var(--mp-hairline)]">
                            <td colSpan={5} className="px-4 py-2">
                              <div className="flex items-center gap-2.5">
                                <button
                                  type="button"
                                  onClick={() =>
                                    setCollapsedGroups(prev => ({ ...prev, [group.title]: !collapsed }))
                                  }
                                  title={collapsed ? `展开 ${group.title}` : `收起 ${group.title}`}
                                  aria-label={collapsed ? `展开 ${group.title}` : `收起 ${group.title}`}
                                  aria-expanded={!collapsed}
                                  className="h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                                >
                                  {collapsed ? (
                                    <ChevronRight className="h-3.5 w-3.5" />
                                  ) : (
                                    <ChevronDown className="h-3.5 w-3.5" />
                                  )}
                                </button>
                                <Checkbox
                                  checked={groupAllSelected}
                                  onCheckedChange={() => toggleGroupSelect(group.items)}
                                  aria-label={`选择分组 ${group.title} 全部记录`}
                                />
                                <span className="text-[13px] font-semibold text-[var(--fg-primary)]">
                                  {group.title}
                                </span>
                                <span className="px-1.5 h-[18px] rounded-full text-[11px] font-medium tabular-nums bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] inline-flex items-center">
                                  {group.items.length}
                                </span>
                              </div>
                            </td>
                          </tr>
                          {!collapsed && group.items.map((item, idx) => renderDesktopRow(item, idx))}
                        </React.Fragment>
                      )
                    })
                  : rows.map((item, idx) => renderDesktopRow(item, idx))}
              </tbody>
            </table>
          </div>
        )}

        {/* 底部分页栏（空数据时隐藏；1:1 复刻老版完整数字分页条） */}
        {total > 0 && (
          <div className="px-4 py-2 border-t border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3 text-xs text-[var(--fg-secondary)]">
            <div className="flex items-center gap-3">
              <div className="w-[96px]">
                <Select
                  value={String(pageSize)}
                  onValueChange={v => {
                    setPageSize(Number(v) || 50)
                    setPage(1)
                  }}
                  options={[
                    { value: '25', label: '25 条/页' },
                    { value: '50', label: '50 条/页' },
                    { value: '100', label: '100 条/页' },
                    { value: '500', label: '500 条/页' },
                    { value: '1000', label: '1000 条/页' },
                  ]}
                  className="h-[30px] text-xs"
                />
              </div>
              <span className="tabular-nums text-[var(--fg-muted)]">
                {beginIndex} - {endIndex} / {total}
              </span>
            </div>

            <nav aria-label="分页导航" className="flex items-center gap-0.5">
              <button
                type="button"
                disabled={page <= 1}
                onClick={() => setPage(1)}
                title="首页"
                aria-label="首页"
                className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronsLeft className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                disabled={page <= 1}
                onClick={() => setPage(p => Math.max(1, p - 1))}
                title="上一页"
                aria-label="上一页"
                className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronLeft className="h-3.5 w-3.5" />
              </button>

              {paginationItems.map(p =>
                typeof p === 'number' ? (
                  <button
                    key={p}
                    type="button"
                    onClick={() => setPage(p)}
                    aria-current={p === page ? 'page' : undefined}
                    className={cn(
                      'min-w-7 h-7 px-1.5 rounded-[6px] text-xs tabular-nums inline-flex items-center justify-center transition-colors cursor-pointer',
                      p === page
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
                        : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                    )}
                  >
                    {p}
                  </button>
                ) : (
                  <span
                    key={p}
                    className="w-6 h-7 inline-flex items-center justify-center text-xs text-[var(--fg-muted)] select-none"
                  >
                    …
                  </span>
                ),
              )}

              <button
                type="button"
                disabled={page >= totalPages}
                onClick={() => setPage(p => Math.min(totalPages, p + 1))}
                title="下一页"
                aria-label="下一页"
                className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronRight className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                disabled={page >= totalPages}
                onClick={() => setPage(totalPages)}
                title="尾页"
                aria-label="尾页"
                className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronsRight className="h-3.5 w-3.5" />
              </button>
            </nav>
          </div>
        )}
      </div>

      {/* ==================== 移动端（<md）：竖海报卡片流 ==================== */}
      <div className="md:hidden space-y-3">
        <div className="flex items-center justify-between gap-2">
          <div className="relative flex-1">
            <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
            <Input
              value={searchInput}
              onChange={e => setSearchInput(e.target.value)}
              placeholder="搜索 (支持 * ? 通配符)"
              aria-label="搜索整理记录（支持 * ? 通配符）"
              className="pl-8 pr-10 h-10 text-xs"
            />
            {searchInput && (
              <button
                type="button"
                onClick={() => applySearchValue('')}
                aria-label="清空搜索"
                className="h-10 w-10 rounded absolute right-0 top-1/2 -translate-y-1/2 inline-flex items-center justify-center text-[var(--fg-muted)] cursor-pointer"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            )}
          </div>

          <div className="flex items-center gap-1 shrink-0">
            <Button
              size="icon"
              variant="secondary"
              className="h-10 w-10"
              onClick={() => setQueueOpen(true)}
              title="整理队列"
              aria-label="打开整理队列"
            >
              <Hourglass className="h-4 w-4" />
            </Button>
            <Button
              size="icon"
              variant={mobileBatchMode ? 'primary' : 'secondary'}
              className="h-10 w-10"
              onClick={() => {
                setMobileBatchMode(prev => !prev)
                setSelectedIds({})
              }}
              title="批量选择"
              aria-label={mobileBatchMode ? '退出批量选择' : '进入批量选择'}
              aria-pressed={mobileBatchMode}
            >
              <CheckSquare className="h-4 w-4" />
            </Button>
          </div>
        </div>

        {mobileBatchMode && selectedArray.length > 0 && (
          <div className="mp-batch-bar flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-[var(--fg-primary)]">已选 {selectedArray.length} 项</span>
            <div className="flex items-center gap-1.5">
              <Button size="xs" variant="secondary" onClick={() => setReorganizeTargets(selectedArray)}>
                重新整理
              </Button>
              <Button size="xs" variant="danger" onClick={() => setDeleteTargets(selectedArray)}>
                删除
              </Button>
            </div>
          </div>
        )}

        {historyQ.isLoading && !historyQ.data && visibleActiveQueueItems.length === 0 ? (
          <div className="space-y-2.5">
            {Array.from({ length: 4 }).map((_, i) => (
              <Skeleton key={i} className="h-40 w-full rounded-xl" />
            ))}
          </div>
        ) : rows.length === 0 && visibleActiveQueueItems.length === 0 ? (
          <div className="mp-card">
            <EmptyState icon={<FolderTree className="h-7 w-7" />} title="暂无整理记录" />
          </div>
        ) : (
          <div className="space-y-2.5">
            {visibleActiveQueueItems.map(qItem => {
              const badge = getStageBadgeMeta(qItem)
              const pct = Math.max(0, Math.min(100, Number(qItem.progress) || 0))
              const isUploading = qItem.state === 'uploading' || qItem.state === 'completing'
              const isWaiting = qItem.state === 'waiting_rapid'
              const isChecking = qItem.state === 'hashing' || qItem.state === 'rapid_checking'
              const speedText = formatSpeed(qItem.speed_bps)
              const etaText = formatDurationShort(qItem.eta_seconds)
              const totalBytes = qItem.total_bytes || 0
              const uploadedBytes = qItem.uploaded_bytes || 0
              const synthItem: TransferHistoryItem = {
                id: -1,
                title: qItem.title,
                type: qItem.type,
                image: qItem.image,
                seasons: qItem.seasons,
                episodes: qItem.episodes,
                src: qItem.src,
                dest: qItem.dest,
                category: qItem.category,
                status: true,
              }
              const episodeMeta = getSeasonEpisodeTagMeta(synthItem)
              const destName = splitPathDirAndName(qItem.dest || qItem.src).name
              const isBusy = queueBusyKey === qItem.key
              return (
                <div
                  key={`m-active-${qItem.key}`}
                  className="mp-card p-3 space-y-2 bg-[color-mix(in_srgb,var(--accent-primary)_4%,var(--surface-card))]"
                >
                  <div className="grid grid-cols-[1fr_auto] gap-2.5 items-start">
                    <div className="min-w-0">
                      <div className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.4] break-words">
                        <span>{qItem.title || destName || '整理中'}</span>
                        {episodeMeta.full && (
                          <span
                            title={episodeMeta.full}
                            className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11px] font-semibold leading-[1.4] tabular-nums"
                          >
                            {episodeMeta.short || episodeMeta.full}
                          </span>
                        )}
                      </div>
                      <div className="mt-1 flex items-center gap-1.5 flex-wrap">
                        <span className={cn('px-1.5 py-[1px] rounded text-[11px] font-medium', badge.className)}>
                          {badge.label}
                        </span>
                        {isUploading && (
                          <span className="text-xs font-semibold tabular-nums text-[var(--fg-primary)]">
                            {pct.toFixed(1)}%
                          </span>
                        )}
                        {totalBytes > 0 && (
                          <span className="text-[11.5px] text-[var(--fg-muted)] tabular-nums">
                            {isUploading
                              ? `${formatBytes(uploadedBytes, 1)} / ${formatBytes(totalBytes, 1)}`
                              : formatBytes(totalBytes, 2)}
                          </span>
                        )}
                      </div>
                    </div>
                    {(qItem.can_force_upload || qItem.can_cancel) && (
                      <div className="flex items-center gap-1">
                        {qItem.can_force_upload && (
                          <Button
                            size="xs"
                            variant="secondary"
                            disabled={isBusy}
                            onClick={() => forceUploadMut.mutate(qItem.key)}
                          >
                            立即上传
                          </Button>
                        )}
                        {qItem.can_cancel && (
                          <Button
                            size="xs"
                            variant="ghost"
                            disabled={isBusy}
                            onClick={() => cancelMut.mutate(qItem.key)}
                            className="text-[var(--fg-muted)] hover:text-[var(--status-err)]"
                          >
                            取消
                          </Button>
                        )}
                      </div>
                    )}
                  </div>
                  <div className="h-[3px] w-full rounded-full bg-[var(--surface-recessed)] overflow-hidden">
                    {isChecking ? (
                      <div className="h-full w-1/3 rounded-full bg-[var(--status-info)]/80 animate-pulse" />
                    ) : isWaiting ? (
                      <div className="h-full w-full rounded-full bg-[var(--status-warn)]/35" />
                    ) : (
                      <div
                        className="h-full rounded-full bg-[var(--accent-primary)] transition-[width] duration-300 ease-out"
                        style={{ width: `${Math.max(pct, isUploading ? 2 : 0)}%` }}
                      />
                    )}
                  </div>
                  <div className="text-[11.5px] text-[var(--fg-muted)] tabular-nums truncate">
                    {[speedText, etaText ? `剩余 ${etaText}` : '', qItem.total_parts ? `分片 ${qItem.part_num || 0}/${qItem.total_parts}` : '', destName]
                      .filter(Boolean)
                      .join(' · ')}
                  </div>
                </div>
              )
            })}
            {rows.map((item, idx) => {
              const checked = Boolean(selectedIds[item.id])
              const expanded = Boolean(mobileExpandedPaths[item.id])
              const isTv = isTvItem(item)
              const timeMeta = formatCompactNaturalTime(item.date)
              const fileSize = getHistoryFileSize(item)
              const episodeMeta = getSeasonEpisodeTagMeta(item)
              const qualityTag = getQualityTag(item)
              const srcName = splitPathDirAndName(item.src).name
              const destName = splitPathDirAndName(item.dest).name
              const itemLabel = item.title || srcName || `记录 #${item.id}`
              return (
                <div key={item.id} className="mp-card p-3 space-y-2.5">
                  <div className="grid grid-cols-[1fr_40px] gap-2.5 items-start">
                    <div className="min-w-0">
                      <div className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.4] break-words">
                        <span>{item.title || '未识别'}</span>
                        {episodeMeta.full && (
                          <span
                            title={episodeMeta.full}
                            className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11px] font-semibold leading-[1.4] tabular-nums"
                          >
                            {episodeMeta.short || episodeMeta.full}
                          </span>
                        )}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-1.5 min-w-0">
                        <span className="shrink-0 h-[18px] px-1.5 rounded-[5px] inline-flex items-center bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium">
                          {isTv ? '剧集' : '电影'}
                        </span>
                        {qualityTag && (
                          <span className="shrink-0 h-[18px] px-1.5 rounded-[5px] inline-flex items-center bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums">
                            {qualityTag}
                          </span>
                        )}
                        <span className="text-[11.5px] text-[var(--fg-muted)] truncate tabular-nums">
                          {[item.category, item.year].filter(Boolean).join(' · ') || '—'}
                        </span>
                      </div>
                    </div>

                    <div className="flex justify-end">
                      {mobileBatchMode ? (
                        <label className="h-10 w-10 -mt-2 -mr-2 inline-flex items-center justify-center cursor-pointer">
                          <Checkbox
                            checked={checked}
                            aria-label={`选择 ${itemLabel}`}
                            onCheckedChange={() => toggleRowSelect(item, idx, false)}
                          />
                        </label>
                      ) : (
                        <DropdownMenu>
                          <DropdownMenuTrigger asChild>
                            <button
                              type="button"
                              title="更多操作"
                              aria-label={`更多操作：${itemLabel}`}
                              className="h-10 w-10 -mt-2 -mr-2 rounded-lg inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
                            >
                              <MoreVertical className="h-4 w-4" />
                            </button>
                          </DropdownMenuTrigger>
                          <DropdownMenuContent align="end">
                            <DropdownMenuItem onSelect={() => setReorganizeTargets([item])}>
                              <RotateCcw className="h-3.5 w-3.5" />
                              重新整理
                            </DropdownMenuItem>
                            {!item.status && (
                              <DropdownMenuItem
                                onSelect={() =>
                                  openLogModal({
                                    scope: 'transfer',
                                    traceId: item.trace_id || undefined,
                                    search: item.trace_id ? undefined : item.title || item.src,
                                  })
                                }
                              >
                                <ScrollText className="h-3.5 w-3.5" />
                                查看日志
                              </DropdownMenuItem>
                            )}
                            <DropdownMenuSeparator />
                            <DropdownMenuItem danger onSelect={() => setDeleteTargets([item])}>
                              <Trash2 className="h-3.5 w-3.5" />
                              删除记录
                            </DropdownMenuItem>
                          </DropdownMenuContent>
                        </DropdownMenu>
                      )}
                    </div>
                  </div>

                  {/* 中段路径凹槽（次要信息：默认仅文件名，点击展开完整路径与云盘/STRM 路径） */}
                  <div
                    role="button"
                    tabIndex={0}
                    aria-expanded={expanded}
                    aria-label={expanded ? '收起完整路径' : '展开完整路径'}
                    onClick={() =>
                      setMobileExpandedPaths(prev => ({ ...prev, [item.id]: !expanded }))
                    }
                    onKeyDown={e => {
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        setMobileExpandedPaths(prev => ({ ...prev, [item.id]: !expanded }))
                      }
                    }}
                    className="mp-well p-2.5 space-y-1.5 text-[11.5px] cursor-pointer"
                  >
                    <div className="flex items-start gap-1.5 min-w-0">
                      <span className="px-1.5 py-[1px] rounded text-[11px] bg-[var(--bg-surface)] text-[var(--fg-secondary)] shrink-0">
                        {getStorageLabel(item.src_storage)}
                      </span>
                      <span
                        title={item.src}
                        className={cn(
                          'min-w-0 text-[var(--fg-secondary)] mp-privacy',
                          expanded ? 'break-words [overflow-wrap:anywhere]' : 'truncate',
                        )}
                      >
                        {(expanded ? item.src : srcName) || '—'}
                      </span>
                    </div>
                    <div className="pl-2 text-[var(--fg-muted)]">
                      <ArrowDown className="h-3 w-3" />
                    </div>
                    <div className="flex items-start gap-1.5 min-w-0">
                      <span className="px-1.5 py-[1px] rounded text-[11px] bg-[var(--tile-hover-bg)] text-[var(--fg-primary)] shrink-0">
                        {getStorageLabel(item.dest_storage)}
                      </span>
                      <span
                        title={item.dest}
                        className={cn(
                          'min-w-0 text-[var(--fg-primary)] font-medium mp-privacy',
                          expanded ? 'break-words [overflow-wrap:anywhere]' : 'truncate',
                        )}
                      >
                        {(expanded ? item.dest : destName) || '—'}
                      </span>
                    </div>
                    {expanded && item.cloud_path && item.cloud_path !== item.dest && (
                      <div className="pt-1 border-t border-[var(--mp-hairline)] text-[var(--status-info)] break-words [overflow-wrap:anywhere] mp-privacy">
                        云盘：{item.cloud_path}
                      </div>
                    )}
                    {expanded && item.strm_path && (
                      <div className="pt-1 border-t border-[var(--mp-hairline)] text-[var(--fg-secondary)] break-words [overflow-wrap:anywhere]">
                        STRM：{item.strm_path}
                      </div>
                    )}
                  </div>

                  {!item.status && item.errmsg && (
                    <div className="rounded-lg bg-[var(--status-err-soft)] px-2.5 py-1.5 text-[11.5px] text-[var(--status-err)]">
                      {item.errmsg}
                    </div>
                  )}

                  <div className="flex items-center justify-between gap-2 pt-0.5">
                    <div className="flex items-center gap-1.5">
                      <Badge tone={item.status ? 'ok' : 'err'}>{item.status ? '成功' : '失败'}</Badge>
                      <Badge
                        tone={
                          item.mode === 'rapid_115'
                            ? 'info'
                            : item.mode === 'upload_115'
                              ? 'accent'
                              : 'neutral'
                        }
                      >
                        {getModeLabel(item.mode)}
                      </Badge>
                    </div>
                    <span className="text-[11.5px] text-[var(--fg-muted)] tabular-nums">
                      {fileSize > 0 ? `${formatBytes(fileSize, 2)} · ` : ''}
                      {timeMeta.compact}
                    </span>
                  </div>
                </div>
              )
            })}

            {totalPages > 1 && (
              <div className="flex items-center justify-center gap-2 pt-1">
                <Button
                  size="sm"
                  variant="secondary"
                  className="h-10 px-4"
                  disabled={page <= 1}
                  onClick={() => setPage(p => Math.max(1, p - 1))}
                >
                  上一页
                </Button>
                <span className="text-xs font-mono tabular-nums text-[var(--fg-secondary)]">
                  {page} / {totalPages}
                </span>
                <Button
                  size="sm"
                  variant="secondary"
                  className="h-10 px-4"
                  disabled={page >= totalPages}
                  onClick={() => setPage(p => Math.min(totalPages, p + 1))}
                >
                  下一页
                </Button>
              </div>
            )}
          </div>
        )}
      </div>

      {/* 重新设计的「删除整理记录」确认面板：摘要预览 + 正交范围开关 + 动态确认防误删 */}
      <Dialog
        open={deleteTargets.length > 0}
        onOpenChange={open => (!open && !deleteMut.isPending ? setDeleteTargets([]) : undefined)}
      >
        <DialogContent size="md">
          {(() => {
            const willDeleteSrc = deleteSrcChecked && deleteSummary.srcCount > 0
            const willDeleteDest = deleteDestChecked && deleteSummary.destCount > 0
            const isDestructiveFileOp = willDeleteSrc || willDeleteDest
            const singleItem = deleteTargets.length === 1 ? deleteTargets[0] : null
            const singleEpTag = singleItem ? getSeasonEpisodeTag(singleItem) : ''
            const confirmLabel =
              willDeleteSrc && willDeleteDest
                ? '彻底删除记录与全部文件'
                : willDeleteSrc
                  ? '删除记录与源文件'
                  : willDeleteDest
                    ? '删除记录与媒体库文件'
                    : '仅删除记录'
            const scope: 'record' | 'src' | 'dest' | 'all' =
              willDeleteSrc && willDeleteDest
                ? 'all'
                : willDeleteSrc
                  ? 'src'
                  : willDeleteDest
                    ? 'dest'
                    : 'record'

            return (
              <>
                <DialogHeader>
                  <div className="flex items-start gap-3">
                    <span
                      className={cn(
                        'h-9 w-9 rounded-xl inline-flex items-center justify-center shrink-0 transition-colors',
                        isDestructiveFileOp
                          ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                          : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                      )}
                    >
                      {isDestructiveFileOp ? <AlertTriangle className="h-4.5 w-4.5" /> : <Trash2 className="h-4.5 w-4.5" />}
                    </span>
                    <div className="min-w-0 flex-1">
                      <DialogTitle>删除整理记录</DialogTitle>
                      <DialogDescription className="mt-0.5 tabular-nums">
                        {singleItem
                          ? `${singleItem.title || splitPathDirAndName(singleItem.src).name || '未识别条目'}${singleEpTag ? ` ${singleEpTag}` : ''}${deleteSummary.totalBytes > 0 ? ` · ${formatBytes(deleteSummary.totalBytes, 2)}` : ''}`
                          : `已选 ${deleteTargets.length} 条记录${deleteSummary.totalBytes > 0 ? ` · 合计 ${formatBytes(deleteSummary.totalBytes, 2)}` : ''}`}
                      </DialogDescription>
                    </div>
                  </div>
                </DialogHeader>

                <DialogBody className="space-y-3.5">
                  {/* 区块 1：受影响对象紧凑摘要 */}
                  <div className="rounded-xl bg-[var(--surface-recessed)]/70 px-3.5 py-2.5 text-xs space-y-1.5">
                    {singleItem ? (
                      <>
                        {singleItem.src && (
                          <div className="flex items-start gap-2 min-w-0">
                            <span className="px-1.5 py-[1px] rounded bg-[var(--bg-surface)] text-[11px] font-medium text-[var(--fg-muted)] shrink-0">
                              源 · {getStorageLabel(singleItem.src_storage)}
                            </span>
                            <span
                              className="font-mono text-[11.5px] text-[var(--fg-secondary)] break-words [overflow-wrap:anywhere] mp-privacy"
                              title={singleItem.src}
                            >
                              {splitPathDirAndName(singleItem.src).name || singleItem.src}
                            </span>
                          </div>
                        )}
                        {(singleItem.dest || singleItem.cloud_path) && (
                          <div className="flex items-start gap-2 min-w-0">
                            <span className="px-1.5 py-[1px] rounded bg-[var(--bg-surface)] text-[11px] font-medium text-[var(--fg-muted)] shrink-0">
                              库 · {getStorageLabel(singleItem.dest_storage)}
                            </span>
                            <span
                              className="font-mono text-[11.5px] text-[var(--fg-primary)] break-words [overflow-wrap:anywhere] mp-privacy"
                              title={singleItem.dest || singleItem.cloud_path || ''}
                            >
                              {splitPathDirAndName(singleItem.dest || singleItem.cloud_path).name ||
                                singleItem.dest ||
                                singleItem.cloud_path}
                            </span>
                          </div>
                        )}
                        {singleItem.strm_path && (
                          <div className="flex items-start gap-2 min-w-0">
                            <span className="px-1.5 py-[1px] rounded bg-[var(--bg-surface)] text-[11px] font-medium text-[var(--fg-muted)] shrink-0">
                              STRM
                            </span>
                            <span
                              className="font-mono text-[11px] text-[var(--fg-muted)] truncate"
                              title={singleItem.strm_path}
                            >
                              {splitPathDirAndName(singleItem.strm_path).name || singleItem.strm_path}
                            </span>
                          </div>
                        )}
                      </>
                    ) : (
                      <div className="space-y-1.5">
                        {deleteTargets.slice(0, 3).map(it => {
                          const ep = getSeasonEpisodeTag(it)
                          return (
                            <div key={it.id} className="flex items-center justify-between gap-2 min-w-0">
                              <div className="flex items-center gap-2 min-w-0">
                                <span
                                  className={cn(
                                    'h-1.5 w-1.5 rounded-full shrink-0',
                                    it.status ? 'bg-[var(--status-ok)]' : 'bg-[var(--status-err)]',
                                  )}
                                />
                                <span className="text-[var(--fg-primary)] font-medium truncate">
                                  {it.title || splitPathDirAndName(it.src).name || '未识别条目'}
                                  {ep ? ` ${ep}` : ''}
                                </span>
                              </div>
                              <span className="text-[11px] font-mono text-[var(--fg-muted)] shrink-0">
                                {getModeLabel(it.mode)}
                              </span>
                            </div>
                          )
                        })}
                        {deleteTargets.length > 3 && (
                          <div className="text-[11px] text-[var(--fg-muted)] pt-0.5 tabular-nums">
                            另含 {deleteTargets.length - 3} 条整理记录
                          </div>
                        )}
                      </div>
                    )}
                  </div>

                  {/* 区块 2：删除范围（单容器细分割，默认仅删历史记录，物理文件需显式开启） */}
                  <div className="rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] overflow-hidden divide-y divide-[var(--border-hairline)]">
                    {/* 固定项：历史记录 */}
                    <div className="px-3.5 py-2.5 flex items-center justify-between gap-3">
                      <div className="flex items-center gap-2.5 min-w-0">
                        <span className="h-7 w-7 rounded-lg bg-[var(--tile-bg)] text-[var(--fg-secondary)] inline-flex items-center justify-center shrink-0">
                          <Database className="h-3.5 w-3.5" />
                        </span>
                        <div className="min-w-0">
                          <div className="text-[13px] font-medium text-[var(--fg-primary)]">删除历史记录</div>
                          <div className="text-[11px] text-[var(--fg-muted)]">仅清除整理记录，不影响磁盘与云盘文件</div>
                        </div>
                      </div>
                      <span className="px-2 py-0.5 rounded-md bg-[var(--tile-bg)] text-[11px] font-medium text-[var(--fg-muted)] shrink-0">
                        默认
                      </span>
                    </div>

                    {/* 可选项 1：同时删除源文件 */}
                    <div
                      role="button"
                      tabIndex={deleteSummary.srcCount > 0 ? 0 : -1}
                      onClick={() => {
                        if (deleteSummary.srcCount > 0 && !deleteMut.isPending) {
                          setDeleteSrcChecked(v => !v)
                        }
                      }}
                      onKeyDown={e => {
                        if ((e.key === 'Enter' || e.key === ' ') && deleteSummary.srcCount > 0 && !deleteMut.isPending) {
                          e.preventDefault()
                          setDeleteSrcChecked(v => !v)
                        }
                      }}
                      className={cn(
                        'px-3.5 py-2.5 flex items-center justify-between gap-3 transition-colors select-none',
                        deleteSummary.srcCount === 0
                          ? 'opacity-45 cursor-not-allowed'
                          : 'cursor-pointer hover:bg-[var(--tile-bg)]/60',
                        willDeleteSrc && 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]',
                      )}
                    >
                      <div className="flex items-center gap-2.5 min-w-0">
                        <span
                          className={cn(
                            'h-7 w-7 rounded-lg inline-flex items-center justify-center shrink-0 transition-colors',
                            willDeleteSrc
                              ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                              : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                          )}
                        >
                          <HardDrive className="h-3.5 w-3.5" />
                        </span>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5">
                            <span className="text-[13px] font-medium text-[var(--fg-primary)]">同时删除源文件</span>
                            {deleteSummary.srcCount > 0 && (
                              <span className="text-[11px] font-mono text-[var(--fg-muted)]">
                                {deleteSummary.srcStorageText} · {deleteSummary.srcCount} 项
                              </span>
                            )}
                          </div>
                          <div className="text-[11px] text-[var(--fg-muted)]">
                            {deleteSummary.srcCount > 0
                              ? '移除下载目录或原存储中的原始文件'
                              : '所选记录无关联源文件路径'}
                          </div>
                        </div>
                      </div>
                      <div onClick={e => e.stopPropagation()}>
                        <Switch
                          aria-label="同时删除源文件"
                          disabled={deleteSummary.srcCount === 0 || deleteMut.isPending}
                          checked={willDeleteSrc}
                          onCheckedChange={setDeleteSrcChecked}
                        />
                      </div>
                    </div>

                    {/* 可选项 2：同时删除媒体库文件 */}
                    <div
                      role="button"
                      tabIndex={deleteSummary.destCount > 0 ? 0 : -1}
                      onClick={() => {
                        if (deleteSummary.destCount > 0 && !deleteMut.isPending) {
                          setDeleteDestChecked(v => !v)
                        }
                      }}
                      onKeyDown={e => {
                        if ((e.key === 'Enter' || e.key === ' ') && deleteSummary.destCount > 0 && !deleteMut.isPending) {
                          e.preventDefault()
                          setDeleteDestChecked(v => !v)
                        }
                      }}
                      className={cn(
                        'px-3.5 py-2.5 flex items-center justify-between gap-3 transition-colors select-none',
                        deleteSummary.destCount === 0
                          ? 'opacity-45 cursor-not-allowed'
                          : 'cursor-pointer hover:bg-[var(--tile-bg)]/60',
                        willDeleteDest && 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]',
                      )}
                    >
                      <div className="flex items-center gap-2.5 min-w-0">
                        <span
                          className={cn(
                            'h-7 w-7 rounded-lg inline-flex items-center justify-center shrink-0 transition-colors',
                            willDeleteDest
                              ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                              : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                          )}
                        >
                          <FolderOpen className="h-3.5 w-3.5" />
                        </span>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5">
                            <span className="text-[13px] font-medium text-[var(--fg-primary)]">同时删除媒体库文件</span>
                            {deleteSummary.destCount > 0 && (
                              <span className="text-[11px] font-mono text-[var(--fg-muted)]">
                                {deleteSummary.destStorageText} · {deleteSummary.destCount} 项
                              </span>
                            )}
                          </div>
                          <div className="text-[11px] text-[var(--fg-muted)]">
                            {deleteSummary.destCount === 0
                              ? '所选记录无已入库的目标文件'
                              : deleteSummary.strmCount > 0
                                ? `同步删除目标文件与 ${deleteSummary.strmCount} 个 .strm 文件`
                                : '移除整理后的媒体库目标文件'}
                          </div>
                        </div>
                      </div>
                      <div onClick={e => e.stopPropagation()}>
                        <Switch
                          aria-label="同时删除媒体库文件"
                          disabled={deleteSummary.destCount === 0 || deleteMut.isPending}
                          checked={willDeleteDest}
                          onCheckedChange={setDeleteDestChecked}
                        />
                      </div>
                    </div>
                  </div>

                  {/* 开启物理/云端删除时才显现的克制高危警示条 */}
                  {isDestructiveFileOp && (
                    <div className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2 flex items-center gap-2 text-[11.5px] text-[var(--status-err)]">
                      <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                      <span>
                        物理或云端文件删除后无法恢复，请确认无保种或播放依赖后再执行。
                      </span>
                    </div>
                  )}
                </DialogBody>

                <DialogFooter className="justify-between">
                  <div>
                    {(deleteSummary.srcCount > 0 || deleteSummary.destCount > 0) && (
                      <button
                        type="button"
                        disabled={deleteMut.isPending}
                        onClick={() => {
                          const selectAll = !(
                            (deleteSummary.srcCount === 0 || deleteSrcChecked) &&
                            (deleteSummary.destCount === 0 || deleteDestChecked)
                          )
                          setDeleteSrcChecked(selectAll && deleteSummary.srcCount > 0)
                          setDeleteDestChecked(selectAll && deleteSummary.destCount > 0)
                        }}
                        className="text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer disabled:opacity-40"
                      >
                        {(deleteSummary.srcCount === 0 || deleteSrcChecked) &&
                        (deleteSummary.destCount === 0 || deleteDestChecked)
                          ? '重置为仅删记录'
                          : '同时勾选全部文件'}
                      </button>
                    )}
                  </div>
                  <div className="flex items-center gap-2">
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={deleteMut.isPending}
                      onClick={() => setDeleteTargets([])}
                    >
                      取消
                    </Button>
                    <Button
                      variant={isDestructiveFileOp ? 'danger' : 'primary'}
                      size="sm"
                      loading={deleteMut.isPending}
                      onClick={() =>
                        deleteMut.mutate({
                          items: deleteTargets,
                          deleteSrc: willDeleteSrc,
                          deleteDest: willDeleteDest,
                          scope,
                        })
                      }
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                      {confirmLabel}
                    </Button>
                  </div>
                </DialogFooter>
              </>
            )
          })()}
        </DialogContent>
      </Dialog>

      {/* 清空全部记录确认弹窗（仅删库记录，不影响物理文件） */}
      <Dialog open={clearAllOpen} onOpenChange={open => (!open && !clearAllMut.isPending ? setClearAllOpen(false) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>清空全部整理记录</DialogTitle>
            <DialogDescription>
              将清空共 {total || rows.length} 条整理历史记录（仅删除记录，保留源文件与媒体库文件），操作不可恢复。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" size="sm" disabled={clearAllMut.isPending} onClick={() => setClearAllOpen(false)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              loading={clearAllMut.isPending}
              onClick={() => clearAllMut.mutate()}
            >
              确认清空
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 通用全功能重新整理弹窗（自动预填源路径/媒体 ID/季集，带右侧实时预览） */}
      <ReorganizeDialog
        open={reorganizeTargets.length > 0}
        onOpenChange={open => (!open ? setReorganizeTargets([]) : undefined)}
        historyItems={reorganizeTargets.map(toHistorySeed)}
        onSuccess={() => {
          setReorganizeTargets([])
          setSelectedIds({})
          void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
        }}
      />

      {/* 整理队列弹窗（实时字节进度条 / 速度 / 分片 / 延迟秒传倒计时与立即上传） */}
      <Dialog open={queueOpen} onOpenChange={setQueueOpen}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>整理与 115 上传队列</DialogTitle>
            <DialogDescription>实时展示 115 秒传校验、延迟等待秒传及分片上传进度</DialogDescription>
          </DialogHeader>
          <DialogBody className="p-0">
            {queueQ.isLoading && activeQueueItems.length === 0 ? (
              <div className="p-4">
                <Skeleton className="h-24 w-full rounded-lg" />
              </div>
            ) : activeQueueItems.length === 0 ? (
              <div className="p-6">
                <EmptyState icon={<ListOrdered className="h-7 w-7" />} title="当前整理队列为空" />
              </div>
            ) : (
              <div className="max-h-[420px] overflow-y-auto">
                <TransferQueueList items={activeQueueItems} />
              </div>
            )}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => void queueQ.refetch()}>
              刷新
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={transferNowMut.isPending}
              onClick={() => transferNowMut.mutate()}
            >
              <Play className="h-3.5 w-3.5" />
              立即触发整理
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
