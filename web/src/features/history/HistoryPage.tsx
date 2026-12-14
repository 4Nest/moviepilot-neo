import React, { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDown,
  CheckSquare,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronsDownUp,
  ChevronsLeft,
  ChevronsRight,
  ChevronsUpDown,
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
  ConfirmDialog,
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
  PageTitle,
  QueryErrorState,
  SegmentedControl,
  Select,
  Skeleton,
  Switch,
  cn,
  formatBytes,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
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
  void copyTextToClipboard(text).then(ok => {
    if (ok) {
      toast.success(`已复制${label}`)
    } else {
      toast.error(`复制${label}失败，请手动复制`)
    }
  })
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

type HistoryStatusFilter = 'all' | 'success' | 'failed'

interface BatchDeleteProgress {
  current: number
  total: number
  okCount: number
  failCount: number
}

const STATUS_FILTER_OPTIONS: Array<{ value: HistoryStatusFilter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'success', label: '成功' },
  { value: 'failed', label: '失败' },
]

export default function HistoryPage() {
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const privacyMode = useUIStore(s => s.privacyMode)
  const safeTitle = (val?: string | null) => (privacyMode || !val ? undefined : val)

  const [searchParams] = useSearchParams()
  const urlSearch = (searchParams.get('search') || '').trim()
  const urlStatusParam = (searchParams.get('status') || '').trim().toLowerCase()
  const initialStatusFilter: HistoryStatusFilter =
    urlStatusParam === 'true' || urlStatusParam === 'success'
      ? 'success'
      : urlStatusParam === 'false' || urlStatusParam === 'failed'
        ? 'failed'
        : 'all'

  const [searchInput, setSearchInput] = useState(urlSearch)
  const [debouncedSearch, setDebouncedSearch] = useState(urlSearch)
  const [statusFilter, setStatusFilter] = useState<HistoryStatusFilter>(initialStatusFilter)
  const [searchSuggestOpen, setSearchSuggestOpen] = useState(false)
  const [activeSuggestIdx, setActiveSuggestIdx] = useState(-1)
  const searchBoxRef = useRef<HTMLDivElement>(null)
  const desktopSearchInputRef = useRef<HTMLInputElement>(null)
  const mobileSearchInputRef = useRef<HTMLInputElement>(null)
  const suggestListboxId = useId()
  const deleteAckCheckboxId = useId()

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
        setActiveSuggestIdx(-1)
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
  const lastSelectedIdRef = useRef<number | null>(null)
  const pendingShiftClickRef = useRef(false)

  // 弹窗状态
  const [deleteTargets, setDeleteTargets] = useState<TransferHistoryItem[]>([])
  const [deleteSrcChecked, setDeleteSrcChecked] = useState(false)
  const [deleteDestChecked, setDeleteDestChecked] = useState(false)
  const [deleteConfirmAck, setDeleteConfirmAck] = useState(false)
  const [deleteProgress, setDeleteProgress] = useState<BatchDeleteProgress | null>(null)
  const [deleteAborting, setDeleteAborting] = useState(false)
  const deleteAbortRef = useRef(false)
  const [reorganizeTargets, setReorganizeTargets] = useState<TransferHistoryItem[]>([])
  const [clearAllOpen, setClearAllOpen] = useState(false)
  const [queueOpen, setQueueOpen] = useState(false)
  const [cancelQueueTarget, setCancelQueueTarget] = useState<ActiveTransferQueueItem | null>(null)

  // 每次打开删除整理记录弹窗时重置为最安全的默认态（仅删记录）
  useEffect(() => {
    if (deleteTargets.length > 0) {
      setDeleteSrcChecked(false)
      setDeleteDestChecked(false)
      setDeleteConfirmAck(false)
      setDeleteAborting(false)
      deleteAbortRef.current = false
    }
  }, [deleteTargets])

  // 删除选项降级时自动重置高危二次确认
  useEffect(() => {
    setDeleteConfirmAck(false)
  }, [deleteSrcChecked, deleteDestChecked])

  const deleteSummary = useMemo(() => {
    let totalBytes = 0
    let srcCount = 0
    let destCount = 0
    let cloudDestCount = 0
    let localDestCount = 0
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
        const isCloudDest = ds === 'u115' || ds === '115' || Boolean(item.cloud_path?.trim())
        if (isCloudDest) {
          cloudDestCount += 1
        } else if (item.dest?.trim()) {
          localDestCount += 1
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
      localDestCount,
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

  // 状态分段与关键词搜索正交叠加；同时兼容用户在「全部」下手动输入「成功」/「失败」
  const effectiveQuery = useMemo(() => {
    if (statusFilter === 'success') {
      return { title: debouncedSearch || undefined, status: 'true' as string | undefined }
    }
    if (statusFilter === 'failed') {
      return { title: debouncedSearch || undefined, status: 'false' as string | undefined }
    }
    if (debouncedSearch === '成功') {
      return { title: undefined as string | undefined, status: 'true' as string | undefined }
    }
    if (debouncedSearch === '失败') {
      return { title: undefined as string | undefined, status: 'false' as string | undefined }
    }
    return { title: debouncedSearch || undefined, status: undefined as string | undefined }
  }, [debouncedSearch, statusFilter])

  const hasActiveFilters = Boolean(searchInput.trim() || statusFilter !== 'all')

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

  // 与当前分页/搜索/状态筛选协同：仅在第 1 页且未限定特定完成状态时将进行中任务作为置顶记录行融入列表
  const visibleActiveQueueItems = useMemo(() => {
    if (page !== 1 || effectiveQuery.status) return []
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
      deleteAbortRef.current = false
      setDeleteAborting(false)
      let okCount = 0
      let failCount = 0
      let firstError = ''
      let aborted = false
      const warnings: string[] = []
      const deletedIds: number[] = []
      const totalItems = items.length

      if (totalItems > 1) {
        setDeleteProgress({ current: 0, total: totalItems, okCount: 0, failCount: 0 })
      }

      for (let i = 0; i < totalItems; i++) {
        if (deleteAbortRef.current) {
          aborted = true
          break
        }
        const item = items[i]
        if (totalItems > 1) {
          setDeleteProgress({ current: i + 1, total: totalItems, okCount, failCount })
        }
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
          deletedIds.push(item.id)
          if (Array.isArray(res?.data?.warnings) && res.data.warnings.length > 0) {
            warnings.push(...res.data.warnings)
          }
        }
        if (totalItems > 1) {
          setDeleteProgress({ current: i + 1, total: totalItems, okCount, failCount })
        }
        if (deleteAbortRef.current && i + 1 < totalItems) {
          aborted = true
          break
        }
      }
      const remaining = Math.max(0, totalItems - okCount - failCount)
      return { okCount, failCount, firstError, warnings, deleteSrc, deleteDest, aborted, remaining, deletedIds }
    },
    onSuccess: result => {
      const removeDeletedFromSelection = () => {
        if (result.deletedIds.length === 0) return
        setSelectedIds(prev => {
          const next = { ...prev }
          for (const id of result.deletedIds) delete next[id]
          return next
        })
      }

      if (result.aborted) {
        toast.warning(
          `已停止剩余删除：已删除 ${result.okCount} 条${result.failCount > 0 ? `，失败 ${result.failCount} 条` : ''}，剩余 ${result.remaining} 条未处理`,
        )
        removeDeletedFromSelection()
        setDeleteTargets([])
        void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
        return
      }

      if (result.failCount > 0) {
        toast.error(
          result.okCount > 0
            ? `删除部分失败：成功 ${result.okCount} 条，失败 ${result.failCount} 条（${result.firstError || '删除失败'}）`
            : result.firstError || '删除失败',
        )
        if (result.okCount > 0) {
          removeDeletedFromSelection()
          setDeleteTargets([])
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
      removeDeletedFromSelection()
      setDeleteTargets([])
      void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除失败'),
    onSettled: () => {
      setDeleteProgress(null)
      setDeleteAborting(false)
      deleteAbortRef.current = false
    },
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

  // 搜索建议词（当前页作品名去重；状态筛选已独立至 SegmentedControl）
  const searchSuggestions = useMemo(() => {
    const titles = Array.from(new Set(rows.map(r => (r.title || '').trim()).filter(Boolean))).slice(0, 12)
    const kw = searchInput.trim().toLowerCase()
    if (!kw) return titles
    const filtered = titles.filter(item => item.toLowerCase().includes(kw))
    return filtered.length > 0 ? filtered : titles
  }, [rows, searchInput])

  const applySearchValue = (value: string) => {
    setSearchInput(value)
    setDebouncedSearch(value.trim())
    setPage(1)
    setSearchSuggestOpen(false)
    setActiveSuggestIdx(-1)
  }

  const resetAllFilters = () => {
    setSearchInput('')
    setDebouncedSearch('')
    setStatusFilter('all')
    setPage(1)
    setSearchSuggestOpen(false)
    setActiveSuggestIdx(-1)
  }

  const selectedArray = useMemo(() => Object.values(selectedIds), [selectedIds])
  const currentPageIdSet = useMemo(() => new Set(rows.map(r => r.id)), [rows])
  const otherPageSelectedCount = useMemo(
    () => selectedArray.filter(item => !currentPageIdSet.has(item.id)).length,
    [selectedArray, currentPageIdSet],
  )
  const allRowsSelected = rows.length > 0 && rows.every(r => Boolean(selectedIds[r.id]))

  // 按 title 分组，并统计每组失败条目数
  const groupedRows = useMemo(() => {
    const map = new Map<string, TransferHistoryItem[]>()
    for (const r of rows) {
      const key = r.title?.trim() || '未识别条目'
      const arr = map.get(key)
      if (arr) arr.push(r)
      else map.set(key, [r])
    }
    return Array.from(map.entries()).map(([title, items]) => ({
      title,
      items,
      failedCount: items.filter(i => !i.status).length,
    }))
  }, [rows])

  const allGroupsCollapsed = useMemo(
    () => groupedRows.length > 0 && groupedRows.every(g => Boolean(collapsedGroups[g.title])),
    [groupedRows, collapsedGroups],
  )

  const toggleAllGroups = () => {
    if (allGroupsCollapsed) {
      setCollapsedGroups({})
    } else {
      const next: Record<string, boolean> = {}
      for (const g of groupedRows) next[g.title] = true
      setCollapsedGroups(next)
    }
  }

  // 严格按当前页面渲染顺序构建可见行序列（分组模式下仅拼接已展开组的条目，折叠组不参与 Shift 连选）
  const visibleOrderedRows = useMemo(() => {
    if (!groupMode) return rows
    const ordered: TransferHistoryItem[] = []
    for (const group of groupedRows) {
      if (!collapsedGroups[group.title]) {
        ordered.push(...group.items)
      }
    }
    return ordered
  }, [groupMode, rows, groupedRows, collapsedGroups])

  // 全局快捷键：`/` 聚焦搜索框，`Esc` 清空选区
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const hasOpenModal =
        queueOpen ||
        clearAllOpen ||
        deleteTargets.length > 0 ||
        reorganizeTargets.length > 0 ||
        Boolean(cancelQueueTarget)
      if (hasOpenModal) return

      const target = e.target as HTMLElement | null
      const tagName = target?.tagName || ''
      const isEditable =
        tagName === 'INPUT' ||
        tagName === 'TEXTAREA' ||
        tagName === 'SELECT' ||
        Boolean(target?.isContentEditable)

      if (e.key === '/' && !e.metaKey && !e.ctrlKey && !e.altKey && !isEditable) {
        e.preventDefault()
        const desktopEl = desktopSearchInputRef.current
        const mobileEl = mobileSearchInputRef.current
        if (desktopEl && desktopEl.offsetParent !== null) {
          desktopEl.focus()
        } else if (mobileEl && mobileEl.offsetParent !== null) {
          mobileEl.focus()
        } else {
          desktopEl?.focus()
        }
        return
      }

      if (e.key === 'Escape' && !searchSuggestOpen && !isEditable && selectedArray.length > 0) {
        e.preventDefault()
        setSelectedIds({})
        lastSelectedIdRef.current = null
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [
    queueOpen,
    clearAllOpen,
    deleteTargets.length,
    reorganizeTargets.length,
    cancelQueueTarget,
    searchSuggestOpen,
    selectedArray.length,
  ])

  const toggleRowSelect = (item: TransferHistoryItem, shiftKey: boolean) => {
    const curIdx = visibleOrderedRows.findIndex(r => r.id === item.id)
    const anchorIdx =
      lastSelectedIdRef.current !== null
        ? visibleOrderedRows.findIndex(r => r.id === lastSelectedIdRef.current)
        : -1

    setSelectedIds(prev => {
      const next = { ...prev }
      if (shiftKey && anchorIdx !== -1 && curIdx !== -1) {
        const start = Math.min(anchorIdx, curIdx)
        const end = Math.max(anchorIdx, curIdx)
        for (let i = start; i <= end; i++) {
          const target = visibleOrderedRows[i]
          if (target) next[target.id] = target
        }
      } else if (next[item.id]) {
        delete next[item.id]
      } else {
        next[item.id] = item
      }
      return next
    })
    lastSelectedIdRef.current = item.id
  }

  // 增量合并本页 ID / 仅移除本页 ID，绝不覆写清除跨页选区
  const toggleAllSelect = () => {
    setSelectedIds(prev => {
      const next = { ...prev }
      if (allRowsSelected) {
        for (const r of rows) {
          delete next[r.id]
        }
      } else {
        for (const r of rows) {
          next[r.id] = r
        }
      }
      return next
    })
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

  const renderDesktopRow = (item: TransferHistoryItem) => {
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
    // 路径为次要信息：默认仅单行展示文件名（非隐私模式下 title 悬停可看全路径），展开后显示完整目录 + 文件名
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
    const copyBtnClass =
      'h-5 w-5 mp-touch-target mt-[1px] rounded-[5px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] transition-colors cursor-pointer shrink-0'

    return (
      <tr
        key={item.id}
        className={cn(
          'border-b border-[var(--border-hairline)] transition-colors align-middle',
          checked ? 'bg-[var(--tile-selected-bg)]' : 'hover:bg-[var(--tile-bg)]/70',
        )}
      >
        {/* 1. 复选框列 */}
        <td className="w-[44px] pl-4 pr-2 py-2.5 align-middle">
          <div className="flex items-center">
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
                toggleRowSelect(item, shiftKey)
              }}
            />
          </div>
        </td>

        {/* 2. 主信息列：无海报纯文本高密度排版，完整展示片名与季度集数 */}
        <td
          className={cn(
            'px-3 py-2.5 min-w-0 align-middle',
            groupMode ? 'w-[200px] max-w-[200px]' : 'w-[260px] xl:w-[290px] max-w-[290px]',
          )}
        >
          <div className="min-w-0 space-y-1">
            {groupMode ? (
              <div
                className="text-[13px] font-semibold text-[var(--fg-primary)] leading-[1.4] break-words tabular-nums"
                title={safeTitle(episodeMeta.full || item.title || '未识别')}
              >
                {episodeMeta.full ? (
                  <span
                    title={episodeMeta.full}
                    className="inline-block max-w-[140px] truncate align-middle px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold leading-[1.4] tabular-nums"
                  >
                    {episodeMeta.short || episodeMeta.full}
                  </span>
                ) : (
                  <span className={item.year ? undefined : 'mp-privacy'}>{item.year || item.title || '单集'}</span>
                )}
              </div>
            ) : (
              <div
                className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.42] break-words"
                title={safeTitle([item.title, episodeMeta.full].filter(Boolean).join(' ') || '未识别')}
              >
                <span className="mp-privacy">{item.title || '未识别'}</span>
                {episodeMeta.full && (
                  <span
                    title={episodeMeta.full}
                    className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold leading-[1.4] tabular-nums"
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
                  <span className="text-[11px] text-[var(--fg-muted)] truncate min-w-0">{secondaryLine}</span>
                )}
              </div>
            )}
          </div>
        </td>

        {/* 3. 多行结构化路径列（次要信息：默认单行文件名，可展开完整路径，支持全路径一键复制） */}
        <td className="relative px-3 py-2.5 min-w-[260px] align-middle">
          <div className={cn('flex flex-col gap-1 min-w-0 py-0.5', hasAnyPath && 'pr-8')}>
            {/* 源路径行 */}
            {item.src && (
              <div className="flex items-start gap-1.5 min-w-0">
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {getStorageLabel(item.src_storage)}
                </span>
                <span className={cn(pathTextClass, 'mp-privacy')} title={safeTitle(item.src)}>
                  {renderPathText(srcSplit, 'text-[var(--fg-secondary)]')}
                </span>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation()
                    copyText(item.src || '', '源路径')
                  }}
                  title="复制源路径"
                  aria-label="复制源路径"
                  className={copyBtnClass}
                >
                  <Copy className="h-3 w-3" />
                </button>
              </div>
            )}

            {/* 目标路径行 */}
            {item.dest && (
              <div className="flex items-start gap-1.5 min-w-0">
                <CornerDownRight className="h-3.5 w-3.5 text-[var(--fg-muted)]/60 shrink-0 mt-[2px]" />
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {getStorageLabel(item.dest_storage)}
                </span>
                <span className={cn(pathTextClass, 'mp-privacy')} title={safeTitle(item.dest)}>
                  {renderPathText(destSplit, 'text-[var(--fg-primary)]/90')}
                </span>
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation()
                    copyText(item.dest || '', '目标路径')
                  }}
                  title="复制目标路径"
                  aria-label="复制目标路径"
                  className={copyBtnClass}
                >
                  <Copy className="h-3 w-3" />
                </button>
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
                <span className={cn(pathTextClass, 'mp-privacy')} title={safeTitle(item.cloud_path)}>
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
                  className="h-5 w-5 mp-touch-target mt-[1px] rounded-[5px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--status-info)] hover:bg-[var(--status-info-soft)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] transition-colors cursor-pointer shrink-0"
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
                <span className={cn(pathTextClass, 'mp-privacy')} title={safeTitle(item.strm_path)}>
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
                  className={copyBtnClass}
                >
                  <Copy className="h-3 w-3" />
                </button>
              </div>
            )}

            {/* 失败原因告警条（内联排障操作闭环） */}
            {!item.status && item.errmsg && (
              <div className="flex flex-wrap items-start justify-between gap-2 text-xs text-[var(--status-err)] bg-[var(--status-err-soft)] rounded-md px-2.5 py-1.5 mt-0.5">
                <span className="min-w-0 flex-1 break-words [overflow-wrap:anywhere] mp-privacy" title={safeTitle(item.errmsg)}>
                  {item.errmsg}
                </span>
                <div className="flex items-center gap-1 shrink-0">
                  <button
                    type="button"
                    onClick={e => {
                      e.stopPropagation()
                      openLogModal({
                        scope: 'transfer',
                        traceId: item.trace_id || undefined,
                        search: item.trace_id ? undefined : item.title || item.src,
                      })
                    }}
                    className="h-6 px-1.5 rounded text-[11px] font-medium text-[var(--status-err)] hover:bg-[var(--status-err)]/15 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-[var(--status-err)] transition-colors cursor-pointer"
                  >
                    查看失败日志
                  </button>
                  <button
                    type="button"
                    onClick={e => {
                      e.stopPropagation()
                      setReorganizeTargets([item])
                    }}
                    className="h-6 px-1.5 rounded text-[11px] font-medium text-[var(--status-err)] hover:bg-[var(--status-err)]/15 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-[var(--status-err)] transition-colors cursor-pointer"
                  >
                    重新整理
                  </button>
                  <button
                    type="button"
                    onClick={e => {
                      e.stopPropagation()
                      copyText(item.errmsg || '', '错误信息')
                    }}
                    className="h-6 px-1.5 rounded text-[11px] font-medium text-[var(--status-err)] hover:bg-[var(--status-err)]/15 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-[var(--status-err)] transition-colors cursor-pointer"
                  >
                    复制错误
                  </button>
                </div>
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
              className="absolute right-2 top-1/2 -translate-y-1/2 h-6 w-6 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] transition-colors cursor-pointer"
            >
              <ChevronDown className={cn('h-3.5 w-3.5 transition-transform duration-150', pathExpanded && 'rotate-180')} />
            </button>
          )}
        </td>

        {/* 4. 状态 / 大小与时间列（1:1 对齐老版紧凑双行） */}
        <td className="w-[172px] px-3 py-2.5 whitespace-nowrap align-middle">
          <div className="flex flex-col gap-[5px]">
            <div className="flex items-center gap-1.5">
              {item.status ? (
                <span className="h-[22px] px-2 rounded-[6px] text-[11px] font-medium inline-flex items-center bg-[var(--status-ok-soft)] text-[var(--status-ok)]">
                  成功
                </span>
              ) : (
                <span
                  title={safeTitle(item.errmsg) ?? '整理失败'}
                  className="h-[22px] px-2 rounded-[6px] text-[11px] font-medium inline-flex items-center bg-[var(--status-err-soft)] text-[var(--status-err)] cursor-help"
                >
                  失败
                </span>
              )}
              <span
                className={cn(
                  'h-[22px] px-2 rounded-[6px] text-[11px] font-medium inline-flex items-center gap-1',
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
        <td className="w-[44px] pl-1 pr-3 py-2.5 text-right align-middle">
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button
                type="button"
                className="h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] transition-colors cursor-pointer"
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
        className="border-b border-[var(--border-hairline)] bg-[color-mix(in_srgb,var(--accent-primary)_4%,transparent)] hover:bg-[color-mix(in_srgb,var(--accent-primary)_7%,transparent)] transition-colors align-middle"
      >
        {/* 1. 状态脉冲指示点（对齐复选框列 44px，不参与历史批量删除） */}
        <td className="w-[44px] pl-4 pr-2 py-2.5 align-middle">
          <div className="flex items-center justify-center w-4" title={badge.label}>
            <span
              className={cn(
                'h-2 w-2 rounded-full mp-dot-pulse motion-reduce:animate-none',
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
            groupMode ? 'w-[200px] max-w-[200px]' : 'w-[260px] xl:w-[290px] max-w-[290px]',
          )}
        >
          <div className="min-w-0 space-y-1">
            <div
              className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.42] break-words [overflow-wrap:anywhere]"
              title={safeTitle([qItem.title, episodeMeta.full].filter(Boolean).join(' ') || qItem.dest || '整理中')}
            >
              <span className="mp-privacy">{qItem.title || destSplit.name || srcSplit.name || '整理中'}</span>
              {episodeMeta.full && (
                <span
                  title={episodeMeta.full}
                  className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold leading-[1.4] tabular-nums"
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
                  <span className="text-[11px] text-[var(--fg-muted)] truncate min-w-0">{qItem.category}</span>
                )}
              </div>
            )}
          </div>
        </td>

        {/* 3. 路径 + 紧凑内联进度条 + 速率/分片实时指标 + 外露「立即上传」快捷按钮 */}
        <td className="px-3 py-2.5 min-w-[260px] align-middle">
          <div className="flex flex-col gap-1 min-w-0 py-0.5">
            {qItem.src && (
              <div className="flex items-start gap-1.5 min-w-0">
                <span className="inline-flex shrink-0 items-center px-1.5 py-[1px] mt-[1px] rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-[1.4] whitespace-nowrap">
                  {srcStorageLabel}
                </span>
                <span
                  className="flex-1 min-w-0 text-[12px] leading-[1.42] truncate text-[var(--fg-secondary)] mp-privacy"
                  title={safeTitle(qItem.src)}
                >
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
                <span
                  className="flex-1 min-w-0 text-[12px] leading-[1.42] truncate text-[var(--fg-primary)]/90 mp-privacy"
                  title={safeTitle(qItem.dest)}
                >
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
                  <div className="h-full w-1/3 rounded-full bg-[var(--status-info)]/80 animate-pulse motion-reduce:animate-none" />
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
              {(metaSegments.length > 0 || qItem.can_force_upload) && (
                <div className="flex items-center justify-between gap-2 min-w-0">
                  <div className="text-[11px] text-[var(--fg-muted)] tabular-nums truncate min-w-0">
                    {metaSegments.join(' · ')}
                  </div>
                  {qItem.can_force_upload && (
                    <Button
                      size="xs"
                      variant="secondary"
                      disabled={isBusy}
                      onClick={() => forceUploadMut.mutate(qItem.key)}
                      title="跳过剩余延迟等待，立即上传至 115"
                      className="shrink-0"
                    >
                      <Play className="h-3 w-3" />
                      立即上传
                    </Button>
                  )}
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
                  'h-[22px] px-2 rounded-[6px] text-[11px] font-medium inline-flex items-center gap-1',
                  badge.className,
                )}
              >
                {isUploading ? (
                  <CloudUpload className="h-3 w-3 shrink-0" />
                ) : isWaiting ? (
                  <Clock className="h-3 w-3 shrink-0" />
                ) : isChecking ? (
                  <Loader2 className="h-3 w-3 shrink-0 animate-spin motion-reduce:animate-none" />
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
                  className="h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] transition-colors cursor-pointer disabled:opacity-40"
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
                  <DropdownMenuItem danger disabled={isBusy} onSelect={() => setCancelQueueTarget(qItem)}>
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
      <div className="hidden md:flex flex-col mp-card">
        {/* 顶部 54px 标准工具栏 */}
        <div className="min-h-[54px] px-4 py-2.5 border-b border-[var(--border-hairline)] flex flex-wrap items-center justify-between gap-2.5">
          {/* 左：搜索框（combobox + 键盘建议选择） + 独立状态分段筛选 */}
          <div className="flex flex-wrap items-center gap-2">
            <div ref={searchBoxRef} className="relative w-[240px] xl:w-[280px]">
              <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
              <Input
                ref={desktopSearchInputRef}
                role="combobox"
                aria-expanded={searchSuggestOpen && searchSuggestions.length > 0}
                aria-controls={suggestListboxId}
                aria-autocomplete="list"
                aria-activedescendant={
                  searchSuggestOpen && activeSuggestIdx >= 0 ? `${suggestListboxId}-opt-${activeSuggestIdx}` : undefined
                }
                value={searchInput}
                onFocus={() => setSearchSuggestOpen(true)}
                onChange={e => {
                  setSearchInput(e.target.value)
                  setSearchSuggestOpen(true)
                  setActiveSuggestIdx(-1)
                }}
                onKeyDown={e => {
                  if (e.key === 'ArrowDown') {
                    if (searchSuggestions.length === 0) return
                    e.preventDefault()
                    setSearchSuggestOpen(true)
                    setActiveSuggestIdx(prev => (prev + 1) % searchSuggestions.length)
                    return
                  }
                  if (e.key === 'ArrowUp') {
                    if (searchSuggestions.length === 0) return
                    e.preventDefault()
                    setSearchSuggestOpen(true)
                    setActiveSuggestIdx(prev => (prev <= 0 ? searchSuggestions.length - 1 : prev - 1))
                    return
                  }
                  if (e.key === 'Escape') {
                    setSearchSuggestOpen(false)
                    setActiveSuggestIdx(-1)
                    return
                  }
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    if (searchSuggestOpen && activeSuggestIdx >= 0 && searchSuggestions[activeSuggestIdx]) {
                      applySearchValue(searchSuggestions[activeSuggestIdx])
                    } else {
                      setDebouncedSearch(searchInput.trim())
                      setPage(1)
                      setSearchSuggestOpen(false)
                      setActiveSuggestIdx(-1)
                    }
                  }
                }}
                placeholder="搜索 (支持 * ?，按 / 聚焦)"
                aria-label="搜索 (支持 * ? 通配符)"
                className="pl-8 pr-14 h-8 text-xs"
              />
              <div className="absolute right-1 top-1/2 -translate-y-1/2 flex items-center gap-0.5">
                {searchInput && (
                  <button
                    type="button"
                    onClick={() => applySearchValue('')}
                    title="清空搜索"
                    aria-label="清空搜索"
                    className="mp-touch-target h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] cursor-pointer"
                  >
                    <X className="h-3 w-3" />
                  </button>
                )}
                {searchSuggestions.length > 0 && (
                  <button
                    type="button"
                    onClick={() => {
                      setSearchSuggestOpen(prev => !prev)
                      setActiveSuggestIdx(-1)
                    }}
                    title="作品快捷建议"
                    aria-label="作品快捷建议"
                    aria-expanded={searchSuggestOpen}
                    className="mp-touch-target h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] cursor-pointer"
                  >
                    <ChevronDown className={cn('h-3.5 w-3.5 transition-transform', searchSuggestOpen && 'rotate-180')} />
                  </button>
                )}
              </div>

              {searchSuggestOpen && searchSuggestions.length > 0 && (
                <div
                  id={suggestListboxId}
                  role="listbox"
                  aria-label="搜索建议"
                  className="absolute left-0 right-0 top-[calc(100%+4px)] z-[var(--z-dropdown)] rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-elevated)] [box-shadow:var(--menu-shadow)] py-1 max-h-[260px] overflow-y-auto"
                >
                  {searchSuggestions.map((hint, i) => {
                    const isCurrent = searchInput.trim() === hint
                    const isFocused = i === activeSuggestIdx
                    return (
                      <button
                        key={hint}
                        id={`${suggestListboxId}-opt-${i}`}
                        role="option"
                        aria-selected={isFocused || isCurrent}
                        type="button"
                        onMouseEnter={() => setActiveSuggestIdx(i)}
                        onClick={() => applySearchValue(hint)}
                        className={cn(
                          'w-full px-3 py-1.5 text-left text-xs flex items-center gap-2 transition-colors cursor-pointer',
                          isFocused || isCurrent
                            ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        <span className="truncate mp-privacy" title={safeTitle(hint)}>
                          {hint}
                        </span>
                      </button>
                    )
                  })}
                </div>
              )}
            </div>

            <SegmentedControl
              size="sm"
              ariaLabel="按状态筛选"
              value={statusFilter}
              onValueChange={val => {
                setStatusFilter(val)
                setPage(1)
              }}
              options={STATUS_FILTER_OPTIONS}
            />
          </div>

          {/* 右：批量条（选中才显） + 整理队列 + 分组/展开折叠 + 更多 */}
          <div className="flex items-center gap-1.5 flex-wrap">
            {selectedArray.length > 0 && (
              <>
                <span className="px-2 h-6 rounded-md text-xs font-medium tabular-nums bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center gap-1.5">
                  <span>已选 {selectedArray.length} 项</span>
                  {otherPageSelectedCount > 0 && (
                    <span className="text-[11px] opacity-85">含其他页 {otherPageSelectedCount} 项</span>
                  )}
                </span>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setSelectedIds({})
                    lastSelectedIdRef.current = null
                  }}
                >
                  清空全部选中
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
                <span className="h-4 w-px bg-[var(--border-hairline)] mx-1" />
              </>
            )}

            <Button size="sm" variant="secondary" onClick={() => setQueueOpen(true)}>
              <Hourglass className="h-3.5 w-3.5" />
              整理队列
              {activeQueueItems.length > 0 && (
                <span className="ml-0.5 px-1.5 h-[18px] rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold tabular-nums inline-flex items-center">
                  {activeQueueItems.length}
                </span>
              )}
            </Button>

            {groupMode && groupedRows.length > 0 && (
              <Button
                size="sm"
                variant="ghost"
                onClick={toggleAllGroups}
                aria-label={allGroupsCollapsed ? '全部展开分组' : '全部折叠分组'}
              >
                {allGroupsCollapsed ? (
                  <ChevronsUpDown className="h-3.5 w-3.5" />
                ) : (
                  <ChevronsDownUp className="h-3.5 w-3.5" />
                )}
                {allGroupsCollapsed ? '全部展开' : '全部折叠'}
              </Button>
            )}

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
                  <RefreshCw className={cn('h-3.5 w-3.5', historyQ.isFetching && 'animate-spin motion-reduce:animate-none')} />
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
        ) : historyQ.isError && visibleActiveQueueItems.length === 0 ? (
          <QueryErrorState
            framed={false}
            title="加载整理历史失败"
            error={historyQ.error}
            onRetry={() => void historyQ.refetch()}
            retrying={historyQ.isFetching}
          />
        ) : rows.length === 0 && visibleActiveQueueItems.length === 0 ? (
          <EmptyState
            icon={<FolderTree className="h-8 w-8" />}
            title="暂无整理记录"
            action={
              hasActiveFilters ? (
                <Button size="sm" variant="tonal" onClick={resetAllFilters}>
                  清空搜索条件
                </Button>
              ) : undefined
            }
          />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[820px] table-fixed border-collapse text-left">
              <thead>
                <tr className="h-[38px] bg-[var(--surface-recessed)] border-b border-[var(--border-hairline)] text-[12px] font-medium text-[var(--fg-muted)]">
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
                          <tr className="bg-[var(--surface-recessed)] border-b border-[var(--border-hairline)]">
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
                                  className="h-6 w-6 mp-touch-target rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] cursor-pointer"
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
                                <span
                                  className="text-[13px] font-semibold text-[var(--fg-primary)] mp-privacy"
                                  title={safeTitle(group.title)}
                                >
                                  {group.title}
                                </span>
                                <span className="px-1.5 h-[18px] rounded-full text-[11px] font-medium tabular-nums bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] inline-flex items-center">
                                  {group.items.length}
                                </span>
                                {group.failedCount > 0 && (
                                  <span className="px-1.5 h-[18px] rounded-full text-[11px] font-medium tabular-nums bg-[var(--status-err-soft)] text-[var(--status-err)] inline-flex items-center">
                                    {group.failedCount} 失败
                                  </span>
                                )}
                              </div>
                            </td>
                          </tr>
                          {!collapsed && group.items.map(item => renderDesktopRow(item))}
                        </React.Fragment>
                      )
                    })
                  : rows.map(item => renderDesktopRow(item))}
              </tbody>
            </table>
          </div>
        )}

        {/* 底部分页栏（空数据时隐藏；1:1 复刻老版完整数字分页条） */}
        {total > 0 && (
          <div className="px-4 py-2 border-t border-[var(--border-hairline)] flex flex-wrap items-center justify-between gap-3 text-xs text-[var(--fg-secondary)]">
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
                  aria-label="每页显示条数"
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
                className="h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronsLeft className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                disabled={page <= 1}
                onClick={() => setPage(p => Math.max(1, p - 1))}
                title="上一页"
                aria-label="上一页"
                className="h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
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
                      'min-w-7 h-7 mp-touch-target px-1.5 rounded-[6px] text-xs tabular-nums inline-flex items-center justify-center focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] transition-colors cursor-pointer',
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
                className="h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronRight className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                disabled={page >= totalPages}
                onClick={() => setPage(totalPages)}
                title="尾页"
                aria-label="尾页"
                className="h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] disabled:opacity-35 disabled:pointer-events-none transition-colors cursor-pointer"
              >
                <ChevronsRight className="h-3.5 w-3.5" />
              </button>
            </nav>
          </div>
        )}
      </div>

      {/* ==================== 移动端（<md）：紧凑卡片流 ==================== */}
      <div className="md:hidden space-y-3">
        <div className="flex items-center justify-between gap-2">
          <div className="relative flex-1">
            <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
            <Input
              ref={mobileSearchInputRef}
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
                className="h-10 w-10 rounded absolute right-0 top-1/2 -translate-y-1/2 inline-flex items-center justify-center text-[var(--fg-muted)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] cursor-pointer"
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
              onClick={() => void historyQ.refetch()}
              title="刷新列表"
              aria-label="刷新列表"
            >
              <RefreshCw className={cn('h-4 w-4', historyQ.isFetching && 'animate-spin motion-reduce:animate-none')} />
            </Button>
            <Button
              size="icon"
              variant="secondary"
              className="h-10 w-10 relative"
              onClick={() => setQueueOpen(true)}
              title="整理队列"
              aria-label={
                activeQueueItems.length > 0 ? `打开整理队列（${activeQueueItems.length} 项进行中）` : '打开整理队列'
              }
            >
              <Hourglass className="h-4 w-4" />
              {activeQueueItems.length > 0 && (
                <span className="absolute -top-1 -right-1 min-w-[18px] h-[18px] px-1 rounded-full bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[11px] font-semibold tabular-nums inline-flex items-center justify-center leading-none">
                  {activeQueueItems.length}
                </span>
              )}
            </Button>
            <Button
              size="icon"
              variant={mobileBatchMode ? 'primary' : 'secondary'}
              className="h-10 w-10"
              onClick={() => {
                setMobileBatchMode(prev => !prev)
                setSelectedIds({})
                lastSelectedIdRef.current = null
              }}
              title="批量选择"
              aria-label={mobileBatchMode ? '退出批量选择' : '进入批量选择'}
              aria-pressed={mobileBatchMode}
            >
              <CheckSquare className="h-4 w-4" />
            </Button>
          </div>
        </div>

        {/* 移动端独立状态分段筛选 */}
        <SegmentedControl
          size="sm"
          fullWidth
          ariaLabel="移动端按状态筛选"
          value={statusFilter}
          onValueChange={val => {
            setStatusFilter(val)
            setPage(1)
          }}
          options={STATUS_FILTER_OPTIONS}
        />

        {mobileBatchMode && (
          <div className="mp-batch-bar flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span className="text-xs font-medium text-[var(--fg-primary)] tabular-nums">
                已选 {selectedArray.length} 项
              </span>
              {otherPageSelectedCount > 0 && (
                <span className="text-[11px] text-[var(--accent-text)] tabular-nums">
                  含其他页 {otherPageSelectedCount} 项
                </span>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <Button size="xs" variant="ghost" disabled={rows.length === 0} onClick={toggleAllSelect}>
                {allRowsSelected ? '取消本页' : '全选本页'}
              </Button>
              {selectedArray.length > 0 && (
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setSelectedIds({})
                    lastSelectedIdRef.current = null
                  }}
                >
                  清空全部选中
                </Button>
              )}
              <Button
                size="xs"
                variant="secondary"
                disabled={selectedArray.length === 0}
                onClick={() => setReorganizeTargets(selectedArray)}
              >
                重新整理
              </Button>
              <Button
                size="xs"
                variant="danger"
                disabled={selectedArray.length === 0}
                onClick={() => setDeleteTargets(selectedArray)}
              >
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
        ) : historyQ.isError && visibleActiveQueueItems.length === 0 ? (
          <QueryErrorState
            title="加载整理历史失败"
            error={historyQ.error}
            onRetry={() => void historyQ.refetch()}
            retrying={historyQ.isFetching}
          />
        ) : rows.length === 0 && visibleActiveQueueItems.length === 0 ? (
          <div className="mp-card">
            <EmptyState
              icon={<FolderTree className="h-7 w-7" />}
              title="暂无整理记录"
              action={
                hasActiveFilters ? (
                  <Button size="sm" variant="tonal" onClick={resetAllFilters}>
                    清空搜索条件
                  </Button>
                ) : undefined
              }
            />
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
              const metricPrefix = [
                speedText,
                etaText ? `剩余 ${etaText}` : '',
                qItem.total_parts ? `分片 ${qItem.part_num || 0}/${qItem.total_parts}` : '',
              ]
                .filter(Boolean)
                .join(' · ')
              return (
                <div
                  key={`m-active-${qItem.key}`}
                  className="mp-card p-3 space-y-2 bg-[color-mix(in_srgb,var(--accent-primary)_4%,var(--bg-surface))]"
                >
                  <div className="grid grid-cols-[1fr_auto] gap-2.5 items-start">
                    <div className="min-w-0">
                      <div className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.4] break-words [overflow-wrap:anywhere]">
                        <span className="mp-privacy" title={safeTitle(qItem.title || destName)}>
                          {qItem.title || destName || '整理中'}
                        </span>
                        {episodeMeta.full && (
                          <span
                            title={episodeMeta.full}
                            className="ml-1.5 inline-block max-w-[140px] truncate align-[-3px] px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold leading-[1.4] tabular-nums"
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
                          <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                            {isUploading
                              ? `${formatBytes(uploadedBytes, 1)} / ${formatBytes(totalBytes, 1)}`
                              : formatBytes(totalBytes, 2)}
                          </span>
                        )}
                      </div>
                    </div>
                    {(qItem.can_force_upload || qItem.can_cancel) && (
                      <div className="flex items-center gap-2">
                        {qItem.can_force_upload && (
                          <Button
                            size="xs"
                            variant="secondary"
                            className="mp-touch-target"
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
                            onClick={() => setCancelQueueTarget(qItem)}
                            className="mp-touch-target text-[var(--fg-muted)] hover:text-[var(--status-err)]"
                          >
                            取消
                          </Button>
                        )}
                      </div>
                    )}
                  </div>
                  <div
                    role="progressbar"
                    aria-valuenow={Math.round(pct)}
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-label={`${qItem.title || '整理任务'} 进度`}
                    className="h-[3px] w-full rounded-full bg-[var(--surface-recessed)] overflow-hidden"
                  >
                    {isChecking ? (
                      <div className="h-full w-1/3 rounded-full bg-[var(--status-info)]/80 animate-pulse motion-reduce:animate-none" />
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
                  <div className="text-[11px] text-[var(--fg-muted)] tabular-nums truncate">
                    {metricPrefix && <span>{metricPrefix}</span>}
                    {metricPrefix && destName && <span> · </span>}
                    {destName && (
                      <span className="mp-privacy" title={safeTitle(qItem.dest || qItem.src)}>
                        {destName}
                      </span>
                    )}
                  </div>
                </div>
              )
            })}
            {rows.map(item => {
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
              const mobileCheckboxId = `history-mobile-select-${item.id}`
              return (
                <div key={item.id} className="mp-card p-3 space-y-2.5">
                  <div className="grid grid-cols-[1fr_40px] gap-2.5 items-start">
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-[13.5px] font-semibold text-[var(--fg-primary)] leading-[1.4] break-words">
                        <span className="min-w-0 mp-privacy" title={safeTitle(item.title)}>
                          {item.title || '未识别'}
                        </span>
                        {episodeMeta.full && (
                          <span
                            title={episodeMeta.full}
                            className="inline-flex items-center max-w-[140px] truncate px-1.5 py-[1px] rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold leading-[1.4] tabular-nums shrink-0"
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
                        <span className="text-[11px] text-[var(--fg-muted)] truncate tabular-nums">
                          {[item.category, item.year].filter(Boolean).join(' · ') || '—'}
                        </span>
                      </div>
                    </div>

                    <div className="flex justify-end">
                      {mobileBatchMode ? (
                        <label
                          htmlFor={mobileCheckboxId}
                          className="h-10 w-10 -mt-2 -mr-2 inline-flex items-center justify-center cursor-pointer"
                        >
                          <Checkbox
                            id={mobileCheckboxId}
                            checked={checked}
                            aria-label={`选择 ${itemLabel}`}
                            onCheckedChange={() => toggleRowSelect(item, false)}
                          />
                        </label>
                      ) : (
                        <DropdownMenu>
                          <DropdownMenuTrigger asChild>
                            <button
                              type="button"
                              title="更多操作"
                              aria-label={`更多操作：${itemLabel}`}
                              className="h-10 w-10 -mt-2 -mr-2 rounded-lg inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] cursor-pointer"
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
                      )}
                    </div>
                  </div>

                  {/* 中段路径凹槽（次要信息：默认仅文件名，点击展开完整路径与云盘/STRM 路径，支持一键复制） */}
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
                    className="mp-well p-2.5 space-y-1.5 text-xs cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)]"
                  >
                    <div className="flex items-start gap-1.5 min-w-0">
                      <span className="px-1.5 py-[1px] rounded text-[11px] bg-[var(--bg-surface)] text-[var(--fg-secondary)] shrink-0">
                        {getStorageLabel(item.src_storage)}
                      </span>
                      <span
                        title={safeTitle(item.src)}
                        className={cn(
                          'flex-1 min-w-0 text-[var(--fg-secondary)] mp-privacy',
                          expanded ? 'break-words [overflow-wrap:anywhere]' : 'truncate',
                        )}
                      >
                        {(expanded ? item.src : srcName) || '—'}
                      </span>
                      {item.src && (
                        <button
                          type="button"
                          onClick={e => {
                            e.stopPropagation()
                            copyText(item.src || '', '源路径')
                          }}
                          title="复制源路径"
                          aria-label="复制源路径"
                          className="h-5 w-5 mp-touch-target rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] shrink-0 cursor-pointer"
                        >
                          <Copy className="h-3 w-3" />
                        </button>
                      )}
                    </div>
                    <div className="pl-2 text-[var(--fg-muted)]">
                      <ArrowDown className="h-3 w-3" />
                    </div>
                    <div className="flex items-start gap-1.5 min-w-0">
                      <span className="px-1.5 py-[1px] rounded text-[11px] bg-[var(--tile-hover-bg)] text-[var(--fg-primary)] shrink-0">
                        {getStorageLabel(item.dest_storage)}
                      </span>
                      <span
                        title={safeTitle(item.dest)}
                        className={cn(
                          'flex-1 min-w-0 text-[var(--fg-primary)] font-medium mp-privacy',
                          expanded ? 'break-words [overflow-wrap:anywhere]' : 'truncate',
                        )}
                      >
                        {(expanded ? item.dest : destName) || '—'}
                      </span>
                      {item.dest && (
                        <button
                          type="button"
                          onClick={e => {
                            e.stopPropagation()
                            copyText(item.dest || '', '目标路径')
                          }}
                          title="复制目标路径"
                          aria-label="复制目标路径"
                          className="h-5 w-5 mp-touch-target rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] shrink-0 cursor-pointer"
                        >
                          <Copy className="h-3 w-3" />
                        </button>
                      )}
                    </div>
                    {expanded && item.cloud_path && item.cloud_path !== item.dest && (
                      <div className="pt-1 border-t border-[var(--border-hairline)] flex items-start justify-between gap-1.5 text-[var(--status-info)]">
                        <span className="min-w-0 flex-1 break-words [overflow-wrap:anywhere] mp-privacy" title={safeTitle(item.cloud_path)}>
                          云盘：{item.cloud_path}
                        </span>
                        <button
                          type="button"
                          onClick={e => {
                            e.stopPropagation()
                            copyText(item.cloud_path || '', '云盘路径')
                          }}
                          title="复制云盘路径"
                          aria-label="复制云盘路径"
                          className="h-5 w-5 mp-touch-target rounded inline-flex items-center justify-center text-[var(--status-info)] hover:bg-[var(--status-info-soft)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] shrink-0 cursor-pointer"
                        >
                          <Copy className="h-3 w-3" />
                        </button>
                      </div>
                    )}
                    {expanded && item.strm_path && (
                      <div className="pt-1 border-t border-[var(--border-hairline)] flex items-start justify-between gap-1.5 text-[var(--fg-secondary)]">
                        <span className="min-w-0 flex-1 break-words [overflow-wrap:anywhere] mp-privacy" title={safeTitle(item.strm_path)}>
                          STRM：{item.strm_path}
                        </span>
                        <button
                          type="button"
                          onClick={e => {
                            e.stopPropagation()
                            copyText(item.strm_path || '', 'STRM 路径')
                          }}
                          title="复制 STRM 路径"
                          aria-label="复制 STRM 路径"
                          className="h-5 w-5 mp-touch-target rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] shrink-0 cursor-pointer"
                        >
                          <Copy className="h-3 w-3" />
                        </button>
                      </div>
                    )}
                  </div>

                  {!item.status && item.errmsg && (
                    <div className="rounded-lg bg-[var(--status-err-soft)] px-2.5 py-2 space-y-1.5 text-xs text-[var(--status-err)]">
                      <div className="break-words [overflow-wrap:anywhere] mp-privacy" title={safeTitle(item.errmsg)}>
                        {item.errmsg}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <button
                          type="button"
                          onClick={() =>
                            openLogModal({
                              scope: 'transfer',
                              traceId: item.trace_id || undefined,
                              search: item.trace_id ? undefined : item.title || item.src,
                            })
                          }
                          className="h-7 px-2 rounded text-[11px] font-medium bg-[var(--status-err)]/12 text-[var(--status-err)] focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-[var(--status-err)] cursor-pointer"
                        >
                          查看失败日志
                        </button>
                        <button
                          type="button"
                          onClick={() => setReorganizeTargets([item])}
                          className="h-7 px-2 rounded text-[11px] font-medium bg-[var(--status-err)]/12 text-[var(--status-err)] focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-[var(--status-err)] cursor-pointer"
                        >
                          重新整理
                        </button>
                        <button
                          type="button"
                          onClick={() => copyText(item.errmsg || '', '错误信息')}
                          className="h-7 px-2 rounded text-[11px] font-medium bg-[var(--status-err)]/12 text-[var(--status-err)] focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-[var(--status-err)] cursor-pointer"
                        >
                          复制错误
                        </button>
                      </div>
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
                    <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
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
                <span className="text-xs tabular-nums text-[var(--fg-secondary)]">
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

      {/* 重新设计的「删除整理记录」确认面板：摘要预览 + 无框凹槽范围开关 + 高危防错确认 + 可控批量进度 */}
      <Dialog
        open={deleteTargets.length > 0}
        onOpenChange={open => (!open && !deleteMut.isPending ? setDeleteTargets([]) : undefined)}
      >
        <DialogContent size="md">
          {(() => {
            const willDeleteSrc = deleteSrcChecked && deleteSummary.srcCount > 0
            const willDeleteDest = deleteDestChecked && deleteSummary.destCount > 0
            const isDestructiveFileOp = willDeleteSrc || willDeleteDest
            const needsExtraConfirm =
              isDestructiveFileOp && (deleteTargets.length >= 5 || (willDeleteSrc && willDeleteDest))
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
            const destDetailParts: string[] = []
            if (deleteSummary.cloudDestCount > 0) {
              destDetailParts.push(`含 ${deleteSummary.cloudDestCount} 个 115 云盘远端文件`)
            }
            if (deleteSummary.localDestCount > 0) {
              destDetailParts.push(`${deleteSummary.localDestCount} 个本地媒体库目标文件`)
            }
            if (deleteSummary.strmCount > 0) {
              destDetailParts.push(`${deleteSummary.strmCount} 个本地 .strm 文件`)
            }
            const destDetailText =
              deleteSummary.destCount === 0
                ? '所选记录无已入库的目标文件'
                : destDetailParts.length > 0
                  ? `同步删除：${destDetailParts.join('、')}`
                  : '移除整理后的媒体库目标文件'
            const deleteProgressPct =
              deleteProgress && deleteProgress.total > 0
                ? Math.min(100, Math.round((deleteProgress.current / deleteProgress.total) * 100))
                : 0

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
                        {singleItem ? (
                          <>
                            <span className="mp-privacy">
                              {singleItem.title || splitPathDirAndName(singleItem.src).name || '未识别条目'}
                            </span>
                            {singleEpTag ? ` ${singleEpTag}` : ''}
                            {deleteSummary.totalBytes > 0 ? ` · ${formatBytes(deleteSummary.totalBytes, 2)}` : ''}
                          </>
                        ) : (
                          `已选 ${deleteTargets.length} 条记录${deleteSummary.totalBytes > 0 ? ` · 合计 ${formatBytes(deleteSummary.totalBytes, 2)}` : ''}`
                        )}
                      </DialogDescription>
                    </div>
                  </div>
                </DialogHeader>

                <DialogBody className="space-y-3.5">
                  {/* 区块 1：受影响对象紧凑摘要 */}
                  <div className="mp-well px-3.5 py-2.5 text-xs space-y-1.5">
                    {singleItem ? (
                      <>
                        {singleItem.src && (
                          <div className="flex items-start gap-2 min-w-0">
                            <span className="px-1.5 py-[1px] rounded bg-[var(--bg-surface)] text-[11px] font-medium text-[var(--fg-muted)] shrink-0">
                              源 · {getStorageLabel(singleItem.src_storage)}
                            </span>
                            <span
                              className="font-mono text-xs text-[var(--fg-secondary)] break-words [overflow-wrap:anywhere] mp-privacy"
                              title={safeTitle(singleItem.src)}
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
                              className="font-mono text-xs text-[var(--fg-primary)] break-words [overflow-wrap:anywhere] mp-privacy"
                              title={safeTitle(singleItem.dest || singleItem.cloud_path)}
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
                              className="font-mono text-[11px] text-[var(--fg-muted)] truncate mp-privacy"
                              title={safeTitle(singleItem.strm_path)}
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
                                <span
                                  className="text-[var(--fg-primary)] font-medium truncate mp-privacy"
                                  title={safeTitle(it.title || it.src)}
                                >
                                  {it.title || splitPathDirAndName(it.src).name || '未识别条目'}
                                  {ep ? ` ${ep}` : ''}
                                </span>
                              </div>
                              <span className="text-[11px] text-[var(--fg-muted)] shrink-0">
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

                  {/* 区块 2：删除范围（无框凹槽 + 发丝分割，杜绝子卡片套娃；默认仅删历史记录） */}
                  <div className="mp-well overflow-hidden divide-y divide-[var(--border-hairline)]">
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

                    {/* 可选项 1：同时删除源文件（纯布局容器，由 Switch 唯一承担键盘焦点） */}
                    <div
                      onClick={() => {
                        if (deleteSummary.srcCount > 0 && !deleteMut.isPending) {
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
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <span className="text-[13px] font-medium text-[var(--fg-primary)]">同时删除源文件</span>
                            {deleteSummary.srcCount > 0 && (
                              <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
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

                    {/* 可选项 2：同时删除媒体库文件（显式区分 115 云盘远端文件与本地 .strm / 媒体库目标文件） */}
                    <div
                      onClick={() => {
                        if (deleteSummary.destCount > 0 && !deleteMut.isPending) {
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
                          {deleteSummary.cloudDestCount > 0 ? (
                            <Cloud className="h-3.5 w-3.5" />
                          ) : (
                            <FolderOpen className="h-3.5 w-3.5" />
                          )}
                        </span>
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <span className="text-[13px] font-medium text-[var(--fg-primary)]">同时删除媒体库文件</span>
                            {deleteSummary.destCount > 0 && (
                              <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                                {deleteSummary.destStorageText} · {deleteSummary.destCount} 项
                              </span>
                            )}
                            {deleteSummary.cloudDestCount > 0 && (
                              <span className="px-1.5 py-[1px] rounded text-[11px] font-medium tabular-nums bg-[var(--status-info-soft)] text-[var(--status-info)]">
                                含 {deleteSummary.cloudDestCount} 个 115 云盘远端文件
                              </span>
                            )}
                          </div>
                          <div className="text-[11px] text-[var(--fg-muted)] tabular-nums">{destDetailText}</div>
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
                    <div className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2 flex items-start gap-2 text-xs text-[var(--status-err)]">
                      <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />
                      <span className="tabular-nums">
                        {willDeleteDest && deleteSummary.cloudDestCount > 0
                          ? `将同步删除 ${deleteSummary.cloudDestCount} 个 115 云盘远端文件，物理或云端文件删除后无法恢复，请确认无保种或播放依赖后再执行。`
                          : '物理或云端文件删除后无法恢复，请确认无保种或播放依赖后再执行。'}
                      </span>
                    </div>
                  )}

                  {/* 批量高危（≥5 条）或源+目标双删强制二次确认勾选 */}
                  {needsExtraConfirm && (
                    <div className="flex items-center gap-2 px-1">
                      <Checkbox
                        id={deleteAckCheckboxId}
                        checked={deleteConfirmAck}
                        disabled={deleteMut.isPending}
                        onCheckedChange={v => setDeleteConfirmAck(v === true)}
                      />
                      <label
                        htmlFor={deleteAckCheckboxId}
                        className="text-xs text-[var(--fg-primary)] cursor-pointer select-none"
                      >
                        我已知晓上述文件将被删除且无法恢复
                      </label>
                    </div>
                  )}

                  {/* 批量串行删除实时进度条 */}
                  {deleteMut.isPending && deleteProgress && (
                    <div className="mp-well px-3.5 py-2.5 space-y-2">
                      <div className="flex items-center justify-between gap-2 text-xs tabular-nums">
                        <span className="font-medium text-[var(--fg-primary)]">
                          正在删除 {deleteProgress.current} / {deleteProgress.total}
                        </span>
                        <span className="text-[11px] text-[var(--fg-muted)]">
                          成功 {deleteProgress.okCount}
                          {deleteProgress.failCount > 0 ? ` · 失败 ${deleteProgress.failCount}` : ''}
                        </span>
                      </div>
                      <div
                        role="progressbar"
                        aria-valuenow={deleteProgressPct}
                        aria-valuemin={0}
                        aria-valuemax={100}
                        aria-label="批量删除进度"
                        className="h-1.5 w-full rounded-full bg-[var(--surface-recessed)] overflow-hidden"
                      >
                        <div
                          className="h-full rounded-full bg-[var(--status-err)] transition-[width] duration-200 ease-out"
                          style={{ width: `${Math.max(deleteProgressPct, 4)}%` }}
                        />
                      </div>
                    </div>
                  )}
                </DialogBody>

                <DialogFooter className="justify-between">
                  <div>
                    {isDestructiveFileOp && !deleteMut.isPending && (
                      <button
                        type="button"
                        onClick={() => {
                          setDeleteSrcChecked(false)
                          setDeleteDestChecked(false)
                        }}
                        className="text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)] rounded transition-colors cursor-pointer"
                      >
                        重置为仅删记录
                      </button>
                    )}
                  </div>
                  <div className="flex items-center gap-2">
                    {deleteMut.isPending && deleteProgress ? (
                      <Button
                        variant="secondary"
                        size="sm"
                        disabled={deleteAborting}
                        onClick={() => {
                          deleteAbortRef.current = true
                          setDeleteAborting(true)
                        }}
                      >
                        <Square className="h-3 w-3" />
                        {deleteAborting ? '正在停止…' : '停止剩余'}
                      </Button>
                    ) : (
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={deleteMut.isPending}
                        onClick={() => setDeleteTargets([])}
                      >
                        取消
                      </Button>
                    )}
                    <Button
                      variant={isDestructiveFileOp ? 'danger' : 'primary'}
                      size="sm"
                      loading={deleteMut.isPending}
                      disabled={needsExtraConfirm && !deleteConfirmAck}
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

      {/* 清空全部记录高危确认弹窗（仅删库记录，不影响物理文件） */}
      <DangerConfirmDialog
        open={clearAllOpen}
        onOpenChange={setClearAllOpen}
        title="清空全部整理记录？"
        description={`将清空共 ${total || rows.length} 条入库整理历史记录，操作不可恢复。`}
        impacts={[
          `永久清除数据库内全部 ${total || rows.length} 条整理历史记录`,
          '可能影响后续自动整理、洗版与订阅任务的已入库查重判断',
          '仅删除整理记录，本地源文件与媒体库 / 115 物理文件均保留不受影响',
        ]}
        confirmPhrase="清空"
        confirmText="清空全部记录"
        loading={clearAllMut.isPending}
        onConfirm={() => clearAllMut.mutate()}
      />

      {/* 通用全功能重新整理弹窗（自动预填源路径/媒体 ID/季集，带右侧实时预览） */}
      <ReorganizeDialog
        open={reorganizeTargets.length > 0}
        onOpenChange={open => (!open ? setReorganizeTargets([]) : undefined)}
        historyItems={reorganizeTargets.map(toHistorySeed)}
        onSuccess={() => {
          setReorganizeTargets([])
          setSelectedIds({})
          lastSelectedIdRef.current = null
          void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
        }}
      />

      {/* 整理队列弹窗（实时字节进度条 / 速度 / 分片 / 延迟秒传倒计时与立即上传；接口出错展示 QueryErrorState） */}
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
            ) : queueQ.isError && activeQueueItems.length === 0 ? (
              <QueryErrorState
                framed={false}
                title="加载整理队列失败"
                error={queueQ.error}
                onRetry={() => void queueQ.refetch()}
                retrying={queueQ.isFetching}
              />
            ) : activeQueueItems.length === 0 ? (
              <div className="p-6">
                <EmptyState icon={<ListOrdered className="h-7 w-7" />} title="当前整理队列为空" />
              </div>
            ) : (
              <div className="max-h-[420px] overflow-y-auto">
                <TransferQueueList items={activeQueueItems} onRequestCancel={setCancelQueueTarget} />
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

      {/* 取消 115 上传任务二次确认弹窗（桌面/移动活跃行与队列弹窗共用） */}
      <ConfirmDialog
        open={Boolean(cancelQueueTarget)}
        onOpenChange={open => {
          if (!open && !cancelMut.isPending) setCancelQueueTarget(null)
        }}
        title="取消 115 上传任务？"
        description={
          cancelQueueTarget ? (
            <span>
              将中止「
              <span className="mp-privacy font-medium text-[var(--fg-primary)]">
                {cancelQueueTarget.title || cancelQueueTarget.dest || cancelQueueTarget.key}
              </span>
              」的上传任务，已上传分片会保留以便后续续传。
            </span>
          ) : undefined
        }
        confirmText="确认取消"
        tone="danger"
        loading={cancelMut.isPending}
        onConfirm={() => {
          if (!cancelQueueTarget) return
          cancelMut.mutate(cancelQueueTarget.key, {
            onSettled: () => setCancelQueueTarget(null),
          })
        }}
      />
    </div>
  )
}
