import { useEffect, useId, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowDown,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Cloud,
  Copy,
  Eye,
  FileVideo,
  Film,
  Folder,
  FolderOpen,
  HardDrive,
  ListOrdered,
  Loader2,
  Search,
  Sparkles,
  Tag,
  Tv,
  Wand2,
  X,
  XCircle,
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
  InlineNote,
  Input,
  Label,
  NumberInput,
  SegmentedControl,
  Select,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { EpisodeGroup, MediaItem, ParsedMetaInfo } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import {
  MEDIA_SOURCE_OPTIONS,
  MediaIdField,
  getMediaIdLabel,
  type MediaDataSource,
} from '@/features/search/MediaIdSelector'
import { StoragePathPickerDialog } from './StoragePathPickerDialog'

export interface ReorganizeSourceItem {
  storage?: string
  path: string
  fileid?: string
  name?: string
  type?: 'dir' | 'file'
}

export interface ReorganizeHistorySeed {
  logid: number
  src?: string
  src_storage?: string
  dest_storage?: string
  dest?: string
  mode?: string
  type?: string
  tmdbid?: number
  seasons?: string
  episodes?: string
  title?: string
}

export interface ReorganizeDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  items?: ReorganizeSourceItem[]
  historyItems?: ReorganizeHistorySeed[]
  defaultStorage?: string
  defaultTargetPath?: string
  defaultTmdbId?: string
  defaultMediaType?: string
  onSuccess?: () => void
}

interface StorageOption {
  type: string
  name: string
}

interface DirectoryCandidate {
  value: string
  label: string
  storage?: string
  transferType?: string
  scraping?: boolean
  libraryTypeFolder?: boolean
  libraryCategoryFolder?: boolean
}

interface PreviewItem {
  source?: string
  src?: string
  target?: string
  target_path?: string
  success?: boolean
  message?: string
}

interface TransferNamePreviewResp {
  success?: boolean
  message?: string
  data?: {
    filename?: string
    name?: string
    category?: string
    dest_root?: string
    dest_storage?: string
    library_type_folder?: boolean
    library_category_folder?: boolean
    parsed?: ParsedMetaInfo
    media?: MediaItem
  }
}

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: {
    items?: PreviewItem[]
    [key: string]: unknown
  }
}

const TRANSFER_TYPE_OPTIONS = [
  { value: '', label: '自动（按目录规则）' },
  { value: 'move', label: '移动' },
  { value: 'copy', label: '复制' },
  { value: 'softlink', label: '软链接' },
  { value: 'link', label: '硬链接' },
  { value: 'rclone_copy', label: 'Rclone 复制' },
  { value: 'rclone_move', label: 'Rclone 移动' },
  { value: 'strm', label: '生成 STRM' },
]

function normalizeTransferType(raw?: string): string {
  const s = (raw || '').trim().toLowerCase()
  switch (s) {
    case '':
    case 'auto':
      return ''
    case 'move':
    case '移动':
      return 'move'
    case 'copy':
    case '复制':
      return 'copy'
    case 'link':
    case 'hardlink':
    case '硬链接':
      return 'link'
    case 'softlink':
    case 'symlink':
    case '软链接':
      return 'softlink'
    case 'rclone_copy':
      return 'rclone_copy'
    case 'rclone_move':
      return 'rclone_move'
    case 'strm':
      return 'strm'
    default:
      return ''
  }
}

function getTransferTypeLabel(val: string): string {
  return TRANSFER_TYPE_OPTIONS.find(o => o.value === val)?.label || '自动'
}

function unwrapSettingValue(res: unknown): unknown {
  let payload: unknown = res
  if (payload && typeof payload === 'object' && 'data' in payload) {
    const d = (payload as Record<string, unknown>).data
    payload = d && typeof d === 'object' && 'value' in d ? (d as Record<string, unknown>).value : d
  } else if (payload && typeof payload === 'object' && 'value' in payload) {
    payload = (payload as Record<string, unknown>).value
  }
  if (typeof payload === 'string') {
    try {
      payload = JSON.parse(payload)
    } catch {
      return null
    }
  }
  return payload
}

function extractTargetDirectoryCandidates(res: unknown): DirectoryCandidate[] {
  const payload = unwrapSettingValue(res)
  if (!Array.isArray(payload)) return []
  const byPath = new Map<string, DirectoryCandidate>()
  for (const raw of payload) {
    if (!raw || typeof raw !== 'object') continue
    const rec = raw as Record<string, unknown>
    const libPath = typeof rec.library_path === 'string' ? rec.library_path.trim() : ''
    const dlPath = typeof rec.download_path === 'string' ? rec.download_path.trim() : ''
    const name = typeof rec.name === 'string' ? rec.name.trim() : ''
    const storage =
      typeof rec.library_storage === 'string' && rec.library_storage.trim()
        ? rec.library_storage.trim()
        : typeof rec.storage === 'string'
          ? rec.storage.trim()
          : undefined
    const transferType = typeof rec.transfer_type === 'string' ? rec.transfer_type.trim() : undefined
    const scraping = typeof rec.scraping === 'boolean' ? rec.scraping : undefined
    const libraryTypeFolder =
      typeof rec.library_type_folder === 'boolean' ? rec.library_type_folder : undefined
    const libraryCategoryFolder =
      typeof rec.library_category_folder === 'boolean' ? rec.library_category_folder : undefined

    if (libPath && !byPath.has(libPath)) {
      byPath.set(libPath, {
        value: libPath,
        label: name ? `${name} · 媒体库 (${libPath})` : libPath,
        storage,
        transferType,
        scraping,
        libraryTypeFolder,
        libraryCategoryFolder,
      })
    }
    if (dlPath && !byPath.has(dlPath)) {
      byPath.set(dlPath, {
        value: dlPath,
        label: name ? `${name} · 下载 (${dlPath})` : dlPath,
        storage: typeof rec.storage === 'string' ? rec.storage.trim() : storage,
        transferType,
        scraping,
        libraryTypeFolder,
        libraryCategoryFolder,
      })
    }
  }
  return Array.from(byPath.values())
}

function normalizeMediaTypeValue(raw?: string): '' | '电影' | '电视剧' {
  const s = (raw || '').trim().toLowerCase()
  if (s === '电影' || s === 'movie' || s === 'film') return '电影'
  if (s === '电视剧' || s === 'tv' || s === 'series') return '电视剧'
  return ''
}

function parseFirstSeasonNumber(raw?: string): string {
  if (!raw) return ''
  const m = raw.match(/\d+/)
  return m ? String(Number(m[0])) : ''
}

function parseEpisodesInput(raw: string): number[] {
  const s = raw.trim()
  if (!s) return []
  const set = new Set<number>()
  for (const seg of s.split(/[,，\s]+/)) {
    const p = seg.trim()
    if (!p) continue
    const range = p.match(/^E?(\d+)\s*[-~]\s*E?(\d+)$/i)
    if (range) {
      const start = Math.min(Number(range[1]), Number(range[2]))
      const end = Math.max(Number(range[1]), Number(range[2]))
      if (end - start <= 500) {
        for (let i = start; i <= end; i++) {
          if (i > 0) set.add(i)
        }
      }
      continue
    }
    const single = p.match(/\d+/)
    if (single) {
      const n = Number(single[0])
      if (n > 0) set.add(n)
    }
  }
  return Array.from(set).sort((a, b) => a - b)
}

function extractBaseName(path?: string): string {
  if (!path) return ''
  const norm = path.replace(/\\/g, '/').replace(/\/+$/, '')
  const idx = norm.lastIndexOf('/')
  return idx >= 0 ? norm.slice(idx + 1) : norm
}

function splitPathDisplay(raw?: string): { dir: string; segments: string[]; name: string } {
  const norm = (raw || '').trim().replace(/\\/g, '/').replace(/\/+$/, '')
  if (!norm) return { dir: '', segments: [], name: '' }
  const idx = norm.lastIndexOf('/')
  if (idx < 0) return { dir: '', segments: [], name: norm }
  const dir = norm.slice(0, idx)
  const name = norm.slice(idx + 1)
  const segments = dir.split('/').filter(Boolean)
  return { dir, segments, name }
}

function resolvePosterThumb(raw?: string): string {
  const p = (raw || '').trim()
  if (!p) return ''
  if (p.startsWith('http://') || p.startsWith('https://') || p.startsWith('/api/')) return p
  if (p.startsWith('/')) return `https://image.tmdb.org/t/p/w185${p}`
  return ''
}

function formatStorageDisplayName(slug?: string): string {
  const k = (slug || '').trim().toLowerCase()
  if (!k) return '自动存储'
  if (k === 'local') return '本地存储'
  if (k === 'u115' || k === '115') return '115 网盘'
  if (k === 'alipan') return '阿里云盘'
  if (k === 'openlist') return 'OpenList'
  if (k === 'alist') return 'Alist'
  if (k === 'rclone') return 'Rclone'
  if (k === 'smb') return 'SMB'
  return slug || '自动存储'
}

const EMPTY_SOURCE_ITEMS: ReorganizeSourceItem[] = []
const EMPTY_HISTORY_ITEMS: ReorganizeHistorySeed[] = []

/**
 * 通用全功能手动整理与重新整理弹窗（文件管理 & 整理历史共用）：
 * - 左侧配置：目标存储、目标目录（支持真实本地/115 目录树选择与配置目录联想）、整理方式、
 *   媒体类型、4 大数据源 + MediaIdSelector 搜索 ID、剧集组自动加载与选择、季号/集数/偏移/格式、
 *   Part/最小体积、按类型/二级分类/刮削/从历史读取开关；
 * - 右侧分栏：分层式实时重命名预览（媒体身份头 + 源文件路径 → 整理策略流 → 目标目录层级链 + 独立高亮规范文件名），
 *   并支持全量干跑预览与一键复制。
 */
export function ReorganizeDialog({
  open,
  onOpenChange,
  items = EMPTY_SOURCE_ITEMS,
  historyItems = EMPTY_HISTORY_ITEMS,
  defaultStorage = '',
  defaultTargetPath = '',
  defaultTmdbId = '',
  defaultMediaType = '',
  onSuccess,
}: ReorganizeDialogProps) {
  const idPrefix = useId()
  const queryClient = useQueryClient()
  const privacyMode = useUIStore(s => s.privacyMode)
  const isFromHistory = historyItems.length > 0

  const baseEntries = useMemo<Array<{ item: ReorganizeSourceItem; logid?: number }>>(() => {
    if (items.length > 0) {
      return items.map(item => ({ item }))
    }
    return historyItems
      .filter(h => Boolean(h.src))
      .map(h => ({
        logid: h.logid,
        item: {
          storage: h.src_storage || 'local',
          path: h.src || '',
          name: extractBaseName(h.src) || h.title || `记录 #${h.logid}`,
          type: 'file' as const,
        },
      }))
  }, [items, historyItems])

  // 批量模式交互态：允许移除误勾选文件、切换预览样本、在右栏独立浏览「待整理列表」
  const [removedIndices, setRemovedIndices] = useState<number[]>([])
  const [sampleIndex, setSampleIndex] = useState(0)
  const [rightTab, setRightTab] = useState<'preview' | 'queue'>('preview')
  const [queueFilter, setQueueFilter] = useState('')
  const [advancedOpen, setAdvancedOpen] = useState(false)

  const activeEntries = useMemo(() => {
    if (removedIndices.length === 0) {
      return baseEntries.map((entry, origIdx) => ({ ...entry, origIdx }))
    }
    const removedSet = new Set(removedIndices)
    return baseEntries
      .map((entry, origIdx) => ({ ...entry, origIdx }))
      .filter(entry => !removedSet.has(entry.origIdx))
  }, [baseEntries, removedIndices])

  const effectiveItems = useMemo<ReorganizeSourceItem[]>(
    () => activeEntries.map(e => e.item),
    [activeEntries],
  )
  const safeSampleIndex = effectiveItems.length > 0 ? Math.min(sampleIndex, effectiveItems.length - 1) : 0
  const activeSampleItem = effectiveItems[safeSampleIndex] || effectiveItems[0]
  const firstItem = effectiveItems[0]
  const firstHistory = historyItems[0]
  const isBatchHistory = isFromHistory && historyItems.length > 1

  // 表单字段（默认「自动（按系统目录规则）」，避免硬编码移动或特定云盘导致保种误删）
  const [targetStorage, setTargetStorage] = useState('')
  const [targetPath, setTargetPath] = useState('')
  const [pathPickerOpen, setPathPickerOpen] = useState(false)
  const [dirSuggestOpen, setDirSuggestOpen] = useState(false)
  const [activeSuggestIdx, setActiveSuggestIdx] = useState(-1)
  const [transferType, setTransferType] = useState('')
  const [nonRapidStrategy, setNonRapidStrategy] = useState<'' | 'direct' | 'delay_then_upload' | 'rapid_only'>('')
  const [mediaType, setMediaType] = useState<'' | '电影' | '电视剧'>('')
  const [mediaSource, setMediaSource] = useState<MediaDataSource>('themoviedb')
  const [mediaId, setMediaId] = useState('')
  const [episodeGroup, setEpisodeGroup] = useState('')
  const [season, setSeason] = useState('')
  const [episodeDetail, setEpisodeDetail] = useState('')
  const [episodeOffset, setEpisodeOffset] = useState('')
  const [episodeFormat, setEpisodeFormat] = useState('')
  const [part, setPart] = useState('')
  const [minFileSize, setMinFileSize] = useState('0')
  const [libraryTypeFolder, setLibraryTypeFolder] = useState(false)
  const [libraryCategoryFolder, setLibraryCategoryFolder] = useState(true)
  const [folderFlagsTouched, setFolderFlagsTouched] = useState(false)
  const [scrapeEnabled, setScrapeEnabled] = useState(true)
  const [fromHistory, setFromHistory] = useState(false)
  const [cleanupOldDest, setCleanupOldDest] = useState(true)
  const [dryRunOnlyFailed, setDryRunOnlyFailed] = useState(false)
  const [posterBroken, setPosterBroken] = useState(false)

  // 实时重命名预览（transfer/name）与完整干跑预览（transfer/manual dry_run）
  const [livePreview, setLivePreview] = useState<{
    loading: boolean
    name: string
    category?: string
    destRoot?: string
    destStorage?: string
    parsed?: ParsedMetaInfo
    media?: MediaItem
    error?: string
  }>({ loading: false, name: '' })
  const [dryRunList, setDryRunList] = useState<PreviewItem[] | null>(null)

  // 稳定值指纹：防止父组件内联 `.map(...)` 传入新引用导致打开弹窗后反复重置表单或陷入渲染死循环
  const historySeedKey = useMemo(
    () =>
      historyItems
        .map(
          h =>
            `${h.logid}:${h.src || ''}:${h.dest_storage || ''}:${h.mode || ''}:${h.type || ''}:${h.tmdbid || ''}:${h.seasons || ''}:${h.episodes || ''}`,
        )
        .join('|'),
    [historyItems],
  )
  const itemsSeedKey = useMemo(
    () => items.map(it => `${it.storage || ''}:${it.path}:${it.fileid || ''}`).join('|'),
    [items],
  )

  // 打开时按入参自动水合（兼容历史单条/批量自动预填 & 文件管理入口）
  useEffect(() => {
    if (!open) return
    setPathPickerOpen(false)
    setDirSuggestOpen(false)
    setActiveSuggestIdx(-1)
    setDryRunList(null)
    setDryRunOnlyFailed(false)
    setPosterBroken(false)
    setNonRapidStrategy('')
    setRemovedIndices([])
    setSampleIndex(0)
    setRightTab('preview')
    setQueueFilter('')
    setAdvancedOpen(false)

    if (isFromHistory && firstHistory) {
      if (isBatchHistory) {
        // 批量重新整理禁止沿用首条记录的旧 TMDB ID / 季号 / 指定集数，避免误识别旧 ID 或单集号覆盖整批任务
        const uniqStorages = new Set(historyItems.map(h => (h.dest_storage || '').trim().toLowerCase()).filter(Boolean))
        const uniqModes = new Set(historyItems.map(h => normalizeTransferType(h.mode)).filter(Boolean))
        const uniqTypes = new Set(historyItems.map(h => normalizeMediaTypeValue(h.type)).filter(Boolean))
        setTargetStorage(uniqStorages.size === 1 ? Array.from(uniqStorages)[0] : '')
        setTargetPath(defaultTargetPath || '')
        setTransferType(uniqModes.size === 1 ? Array.from(uniqModes)[0] : '')
        setMediaType(uniqTypes.size === 1 ? Array.from(uniqTypes)[0] : normalizeMediaTypeValue(defaultMediaType))
        setMediaSource('themoviedb')
        setMediaId(defaultTmdbId || '')
        setEpisodeGroup('')
        setSeason('')
        setEpisodeDetail('')
      } else {
        setTargetStorage((firstHistory.dest_storage || '').trim().toLowerCase())
        setTargetPath(defaultTargetPath || '')
        setTransferType(normalizeTransferType(firstHistory.mode))
        setMediaType(normalizeMediaTypeValue(firstHistory.type || defaultMediaType))
        setMediaSource('themoviedb')
        setMediaId(
          firstHistory.tmdbid && firstHistory.tmdbid > 0
            ? String(firstHistory.tmdbid)
            : defaultTmdbId || '',
        )
        setEpisodeGroup('')
        setSeason(parseFirstSeasonNumber(firstHistory.seasons))
        setEpisodeDetail(firstHistory.episodes?.replace(/^E/i, '') || '')
      }
      setEpisodeOffset('')
      setEpisodeFormat('')
      setPart('')
      setMinFileSize('0')
      setLibraryTypeFolder(false)
      setLibraryCategoryFolder(true)
      setFolderFlagsTouched(false)
      setScrapeEnabled(true)
      setFromHistory(true)
      setCleanupOldDest(true)
    } else {
      setTargetStorage(defaultStorage)
      setTargetPath(defaultTargetPath)
      setTransferType('')
      setMediaType(normalizeMediaTypeValue(defaultMediaType))
      setMediaSource('themoviedb')
      setMediaId(defaultTmdbId || '')
      setEpisodeGroup('')
      setSeason('')
      setEpisodeDetail('')
      setEpisodeOffset('')
      setEpisodeFormat('')
      setPart('')
      setMinFileSize('0')
      setLibraryTypeFolder(false)
      setLibraryCategoryFolder(true)
      setFolderFlagsTouched(false)
      setScrapeEnabled(true)
      setFromHistory(false)
      setCleanupOldDest(false)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, isFromHistory, isBatchHistory, historySeedKey, itemsSeedKey, defaultStorage, defaultTargetPath, defaultTmdbId, defaultMediaType])

  // 加载存储列表
  const storagesQ = useQuery({
    queryKey: ['system', 'public', 'Storages'],
    queryFn: async () => {
      try {
        const res = await api.get<{ data?: { value?: StorageOption[] } }>('system/setting/public/Storages')
        return Array.isArray(res?.data?.value) ? res.data.value : []
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  // 加载 Directories 候选（与 FilesPage 共享原始缓存，按组件需要各自提取，避免 queryKey 形状冲突）
  const directoriesQ = useQuery({
    queryKey: ['system', 'setting', 'Directories'],
    queryFn: async () => {
      try {
        return await api.get('system/setting/Directories')
      } catch {
        return null
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  const storageSelectOptions = useMemo(() => {
    const byType = new Map<string, string>([
      ['', '自动（按目录规则）'],
      ['local', '本地存储'],
      ['u115', '115 网盘'],
    ])
    for (const s of storagesQ.data || []) {
      const k = (s.type || '').toLowerCase()
      const customName = (s.name || '').trim()
      if (!k) continue
      if (byType.has(k)) {
        if (customName && k !== 'local') byType.set(k, customName)
      } else {
        byType.set(k, customName || s.type)
      }
    }
    if (targetStorage && !byType.has(targetStorage)) {
      byType.set(targetStorage, formatStorageDisplayName(targetStorage))
    }
    return Array.from(byType.entries()).map(([value, label]) => ({ value, label }))
  }, [storagesQ.data, targetStorage])

  const directories = useMemo(() => extractTargetDirectoryCandidates(directoriesQ.data), [directoriesQ.data])
  const isBatchOrDirMode = effectiveItems.length > 1 || firstItem?.type === 'dir'

  const filteredDirs = useMemo(() => {
    const q = targetPath.trim().toLowerCase()
    const st = targetStorage.trim().toLowerCase()
    const byStorage = st ? directories.filter(d => !d.storage || d.storage.toLowerCase() === st) : directories
    if (!q) return byStorage
    return byStorage.filter(d => d.value.toLowerCase().includes(q) || d.label.toLowerCase().includes(q))
  }, [directories, targetPath, targetStorage])

  useEffect(() => {
    setActiveSuggestIdx(prev => (prev >= filteredDirs.length ? -1 : prev))
  }, [filteredDirs.length])

  // 当选择 TMDB 且非电影时自动加载剧集组
  const validTmdbIdNum = useMemo(() => {
    if (mediaSource !== 'themoviedb') return 0
    const n = Number(mediaId.trim())
    return Number.isInteger(n) && n > 0 ? n : 0
  }, [mediaSource, mediaId])

  const episodeGroupsQ = useQuery({
    queryKey: ['media', 'groups', validTmdbIdNum],
    queryFn: async () => {
      try {
        const res = await api.get<EpisodeGroup[] | { data?: EpisodeGroup[] }>(`media/groups/${validTmdbIdNum}`)
        return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      } catch {
        return []
      }
    },
    enabled: open && validTmdbIdNum > 0 && mediaType !== '电影',
    staleTime: 60_000,
  })

  const episodeGroupOptions = useMemo(() => {
    const list = episodeGroupsQ.data || []
    return [
      { value: '', label: '默认播出季' },
      ...list.map(g => ({
        value: g.id,
        label: `${g.name}（${g.group_count}季 / ${g.episode_count}集）`,
      })),
    ]
  }, [episodeGroupsQ.data])

  // 右侧实时重命名预览（防抖 320ms 调 GET transfer/name，同步透传季/集/Part 与分类开关）
  const sampleFileName = useMemo(() => {
    if (!activeSampleItem) return ''
    return activeSampleItem.path || activeSampleItem.name || ''
  }, [activeSampleItem])

  const previewFirstEpisode = useMemo(() => {
    const list = parseEpisodesInput(episodeDetail)
    return list.length > 0 ? String(list[0]) : ''
  }, [episodeDetail])

  useEffect(() => {
    if (!open || !sampleFileName) {
      setLivePreview({ loading: false, name: '' })
      return
    }
    let cancelled = false
    const timer = window.setTimeout(() => {
      setLivePreview(prev => ({ ...prev, loading: true, error: undefined }))
      api
        .get<TransferNamePreviewResp>('transfer/name', {
          filename: sampleFileName,
          dest_root: targetPath.trim() || undefined,
          filetype: mediaType || undefined,
          tmdbid: validTmdbIdNum > 0 ? validTmdbIdNum : undefined,
          season: season.trim() || undefined,
          episode: previewFirstEpisode || undefined,
          part: part.trim() || undefined,
          library_type_folder: folderFlagsTouched ? libraryTypeFolder : undefined,
          library_category_folder: folderFlagsTouched ? libraryCategoryFolder : undefined,
        })
        .then(res => {
          if (cancelled) return
          if (res && res.success === false) {
            setLivePreview({ loading: false, name: '', error: res.message || '预览失败' })
            return
          }
          setPosterBroken(false)
          if (!folderFlagsTouched) {
            if (typeof res?.data?.library_type_folder === 'boolean') {
              setLibraryTypeFolder(res.data.library_type_folder)
            }
            if (typeof res?.data?.library_category_folder === 'boolean') {
              setLibraryCategoryFolder(res.data.library_category_folder)
            }
          }
          setLivePreview({
            loading: false,
            name: res?.data?.name || '',
            category: res?.data?.category,
            destRoot: res?.data?.dest_root || undefined,
            destStorage: res?.data?.dest_storage || undefined,
            parsed: res?.data?.parsed,
            media: res?.data?.media,
          })
        })
        .catch(() => {
          if (!cancelled) setLivePreview({ loading: false, name: '' })
        })
    }, 320)

    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [
    open,
    sampleFileName,
    targetPath,
    mediaType,
    validTmdbIdNum,
    season,
    previewFirstEpisode,
    part,
    folderFlagsTouched,
    libraryTypeFolder,
    libraryCategoryFolder,
  ])

  const applyDirectoryPreset = (dir: DirectoryCandidate) => {
    setTargetPath(dir.value)
    if (dir.storage) setTargetStorage(dir.storage.toLowerCase())
    if (dir.transferType) setTransferType(normalizeTransferType(dir.transferType))
    if (typeof dir.scraping === 'boolean') setScrapeEnabled(dir.scraping)
    if (typeof dir.libraryTypeFolder === 'boolean') setLibraryTypeFolder(dir.libraryTypeFolder)
    if (typeof dir.libraryCategoryFolder === 'boolean') setLibraryCategoryFolder(dir.libraryCategoryFolder)
    setFolderFlagsTouched(false)
    setDirSuggestOpen(false)
    setActiveSuggestIdx(-1)
  }

  const transferMut = useMutation({
    mutationFn: async (opts: { preview: boolean; background?: boolean }) => {
      const { preview, background = false } = opts
      const normalizedItems = effectiveItems.map(it => ({
        storage: it.storage || 'local',
        path: it.path,
        fileid: it.fileid || '',
        name: it.name || extractBaseName(it.path),
      }))
      const first = normalizedItems[0]
      const cleanDestRoot = targetPath.trim()
      const parsedEpisodes = parseEpisodesInput(episodeDetail)
      const parsedMinSize = Number(minFileSize)
      const parsedSeason = season.trim() !== '' ? Number(season) : undefined
      const tmdbVal = mediaSource === 'themoviedb' && validTmdbIdNum > 0 ? validTmdbIdNum : undefined
      const normalizedTransferType = normalizeTransferType(transferType) || undefined

      // 严格不传 target_path（只传 dest_root），确保后端保留自动模板重命名并兼容全量契约
      const payload: Record<string, unknown> = {
        path: first?.path,
        src: first?.path,
        src_storage: first?.storage || 'local',
        fileitems: normalizedItems,
        target_storage: targetStorage || undefined,
        dest_root: cleanDestRoot || undefined,
        transfer_type: normalizedTransferType,
        type_name: mediaType || undefined,
        media_source: mediaId.trim() ? mediaSource : undefined,
        media_id: mediaId.trim() || undefined,
        tmdbid: tmdbVal,
        episode_group: episodeGroup || undefined,
        season: parsedSeason !== undefined && Number.isFinite(parsedSeason) ? parsedSeason : undefined,
        episodes: parsedEpisodes.length > 0 ? parsedEpisodes : undefined,
        episode_detail: episodeDetail.trim() || undefined,
        episode_offset: episodeOffset.trim() || undefined,
        episode_format: episodeFormat.trim() || undefined,
        episode_part: part.trim() || undefined,
        min_filesize: Number.isFinite(parsedMinSize) && parsedMinSize > 0 ? parsedMinSize : 0,
        library_type_folder: folderFlagsTouched ? libraryTypeFolder : undefined,
        library_category_folder: folderFlagsTouched ? libraryCategoryFolder : undefined,
        non_rapid_strategy: nonRapidStrategy || undefined,
        scrape: scrapeEnabled,
        from_history: fromHistory,
        reorganize: isFromHistory,
        cleanup_old_dest: isFromHistory ? cleanupOldDest : undefined,
        background: !preview && background ? true : undefined,
        preview,
        dry_run: preview,
      }
      if (isFromHistory) {
        const ids = activeEntries
          .map(e => e.logid)
          .filter((id): id is number => typeof id === 'number' && id > 0)
        if (ids.length === 1) {
          payload.logid = ids[0]
        }
        if (ids.length > 0) {
          payload.logids = ids
        }
      }
      return api.post<ApiWriteResult>('transfer/manual', payload)
    },
    onSuccess: (res, opts) => {
      const { preview, background = false } = opts
      if (res && res.success === false) {
        toast.error(res.message || (preview ? '生成重命名预览失败' : '整理执行失败'))
        return
      }
      if (preview) {
        const list = Array.isArray(res?.data?.items)
          ? res.data.items
          : res?.data
            ? [res.data as unknown as PreviewItem]
            : []
        setDryRunList(list)
        setDryRunOnlyFailed(false)
        toast.info(`已生成 ${list.length} 项重命名预览`)
      } else {
        toast.success(res?.message || (background ? '已加入整理列表，正在后台顺序整理' : '已提交整理任务'))
        setDryRunList(null)
        void queryClient.invalidateQueries({ queryKey: ['transfer', 'queue'] })
        void queryClient.invalidateQueries({ queryKey: ['history', 'transfer'] })
        onSuccess?.()
        onOpenChange(false)
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '整理执行失败'),
  })

  const effectivePreviewRoot = useMemo(() => {
    const manual = targetPath.trim().replace(/\/+$/, '')
    if (manual) return manual
    return (livePreview.destRoot || '').trim().replace(/\/+$/, '')
  }, [targetPath, livePreview.destRoot])

  const fullLiveTargetPreview = useMemo(() => {
    if (!livePreview.name) return ''
    return effectivePreviewRoot
      ? `${effectivePreviewRoot}/${livePreview.name.replace(/^\/+/, '')}`
      : livePreview.name
  }, [livePreview.name, effectivePreviewRoot])

  const sourceParts = useMemo(() => splitPathDisplay(sampleFileName), [sampleFileName])
  const targetParts = useMemo(() => splitPathDisplay(fullLiveTargetPreview), [fullLiveTargetPreview])

  const targetDirCrumbs = useMemo(() => {
    const cleanRoot = targetPath.trim().replace(/\/+$/, '')
    const autoRoot = (livePreview.destRoot || '').trim().replace(/\/+$/, '')
    const relParts = splitPathDisplay(livePreview.name).segments
    const crumbs: Array<{ label: string; isRoot?: boolean; isAuto?: boolean }> = []
    if (cleanRoot) {
      crumbs.push({ label: cleanRoot, isRoot: true })
    } else if (autoRoot) {
      crumbs.push({ label: autoRoot, isRoot: true })
    } else if (relParts.length > 0) {
      crumbs.push({ label: '自动根目录', isAuto: true })
    }
    for (const seg of relParts) {
      crumbs.push({ label: seg })
    }
    return crumbs
  }, [targetPath, livePreview.destRoot, livePreview.name])

  const displayTitle =
    livePreview.media?.title ||
    livePreview.parsed?.title ||
    (!isBatchHistory ? firstHistory?.title : '') ||
    ''
  const displayYear = livePreview.media?.year || livePreview.parsed?.year || ''
  const displayCategory = livePreview.category || livePreview.media?.category || ''
  const displayMediaType = livePreview.media?.type || mediaType || livePreview.parsed?.type || ''
  const displayTmdbId = livePreview.media?.tmdb_id || (validTmdbIdNum > 0 ? validTmdbIdNum : undefined)
  const posterUrl = !posterBroken ? resolvePosterThumb(livePreview.media?.poster_path) : ''
  const isMovieDisplay = normalizeMediaTypeValue(displayMediaType) === '电影'

  const filteredQueueEntries = useMemo(() => {
    const q = queueFilter.trim().toLowerCase()
    if (!q) return activeEntries.map((entry, idx) => ({ ...entry, listIdx: idx }))
    return activeEntries
      .map((entry, idx) => ({ ...entry, listIdx: idx }))
      .filter(entry => {
        const hay = `${entry.item.name || ''} ${entry.item.path || ''}`.toLowerCase()
        return hay.includes(q)
      })
  }, [activeEntries, queueFilter])

  const techBadges = useMemo(() => {
    const p = livePreview.parsed
    if (!p) return []
    const list: string[] = []
    const push = (v?: string) => {
      const s = (v || '').trim()
      if (s && !list.includes(s)) list.push(s)
    }
    push(p.resource_pix)
    push(p.resource_type)
    push(p.video_encode)
    push(p.audio_encode)
    push(p.resource_team)
    return list
  }, [livePreview.parsed])

  const dryRunStats = useMemo(() => {
    if (!dryRunList) return null
    let ok = 0
    let fail = 0
    for (const item of dryRunList) {
      if (item.success === false) fail += 1
      else ok += 1
    }
    return { total: dryRunList.length, ok, fail }
  }, [dryRunList])

  const visibleDryRunList = useMemo(() => {
    if (!dryRunList) return []
    return dryRunOnlyFailed ? dryRunList.filter(i => i.success === false) : dryRunList
  }, [dryRunList, dryRunOnlyFailed])

  const targetStorageDisplay = useMemo(() => {
    if (!targetStorage) return '自动存储'
    return storageSelectOptions.find(o => o.value === targetStorage)?.label || formatStorageDisplayName(targetStorage)
  }, [targetStorage, storageSelectOptions])

  const srcStorageDisplay = formatStorageDisplayName(activeSampleItem?.storage || firstItem?.storage || 'local')

  const subtitleText =
    effectiveItems.length > 1
      ? `${isFromHistory ? '重新整理 · ' : ''}已选 ${effectiveItems.length} 个项目`
      : `${isFromHistory ? '重新整理 · ' : ''}${firstItem?.path || firstHistory?.title || '—'}`

  const advancedFilledCount = useMemo(() => {
    let n = 0
    if (episodeOffset.trim()) n += 1
    if (episodeFormat.trim()) n += 1
    if (part.trim()) n += 1
    if (minFileSize.trim() && Number(minFileSize) > 0) n += 1
    return n
  }, [episodeOffset, episodeFormat, part, minFileSize])

  const handleCopyPreview = async () => {
    if (!fullLiveTargetPreview) return
    const ok = await copyTextToClipboard(fullLiveTargetPreview)
    if (ok) {
      toast.success('已复制目标路径')
    } else {
      toast.error('复制目标路径失败，请手动复制')
    }
  }

  return (
    <>
      <Dialog open={open} onOpenChange={next => (!transferMut.isPending ? onOpenChange(next) : undefined)}>
        <DialogContent size="xl" className="max-w-5xl lg:max-h-[min(820px,calc(100dvh-48px))]">
          <DialogHeader>
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                <Wand2 className="h-4 w-4" />
              </span>
              <div className="min-w-0">
                <DialogTitle>手动整理</DialogTitle>
                <DialogDescription
                  className={cn('font-mono truncate', effectiveItems.length <= 1 && 'mp-privacy')}
                  title={privacyMode || effectiveItems.length > 1 ? undefined : subtitleText}
                >
                  {subtitleText}
                </DialogDescription>
              </div>
            </div>
          </DialogHeader>

          <DialogBody className="p-0 flex-1 min-h-0 flex flex-col overflow-y-auto lg:overflow-hidden">
            <div className="grid grid-cols-1 lg:grid-cols-12 lg:flex-1 lg:min-h-0 divide-y lg:divide-y-0 lg:divide-x divide-[var(--border-subtle)]">
              {/* ==================== 左栏：严格统一 2 列轴线，高频直出一屏无滚，低频参数按需折叠 ==================== */}
              <div className="lg:col-span-7 px-5 py-4 space-y-4 min-w-0 lg:min-h-0 lg:overflow-y-auto">
                {/* 组 1：目标存储 / 整理方式 / 目标目录 / 115 策略 */}
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-x-3.5 gap-y-3">
                  <div>
                    <Label htmlFor={`${idPrefix}-target-storage`}>目标存储</Label>
                    <Select
                      id={`${idPrefix}-target-storage`}
                      value={targetStorage}
                      onValueChange={v => {
                        setTargetStorage(v)
                        // 切换到 115 等云存储时，若原方式是本地专属硬/软链接则平滑切回自动规则，避免非法组合或误删源文件
                        if (v === 'u115' && (transferType === 'link' || transferType === 'softlink')) {
                          setTransferType('')
                        }
                      }}
                      options={storageSelectOptions}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${idPrefix}-transfer-type`}>整理方式</Label>
                    <Select
                      id={`${idPrefix}-transfer-type`}
                      value={transferType}
                      onValueChange={setTransferType}
                      options={TRANSFER_TYPE_OPTIONS}
                    />
                  </div>

                  {transferType === 'move' && (
                    <div className="sm:col-span-2">
                      <InlineNote tone="warn">
                        移动模式将在整理成功后删除源文件，保种目录请谨慎选择
                      </InlineNote>
                    </div>
                  )}

                  <div className="sm:col-span-2 relative">
                    <Label htmlFor={`${idPrefix}-target-path`}>目标目录</Label>
                    <div className="flex items-center gap-1.5">
                      <div className="relative flex-1 min-w-0">
                        <Input
                          id={`${idPrefix}-target-path`}
                          role="combobox"
                          aria-autocomplete="list"
                          aria-expanded={dirSuggestOpen && filteredDirs.length > 0}
                          aria-controls={`${idPrefix}-dir-listbox`}
                          aria-activedescendant={
                            dirSuggestOpen && activeSuggestIdx >= 0
                              ? `${idPrefix}-dir-opt-${activeSuggestIdx}`
                              : undefined
                          }
                          value={targetPath}
                          onFocus={() => {
                            if (filteredDirs.length > 0) setDirSuggestOpen(true)
                          }}
                          onBlur={() =>
                            window.setTimeout(() => {
                              setDirSuggestOpen(false)
                              setActiveSuggestIdx(-1)
                            }, 150)
                          }
                          onChange={e => {
                            setTargetPath(e.target.value)
                            setActiveSuggestIdx(-1)
                            if (filteredDirs.length > 0) setDirSuggestOpen(true)
                          }}
                          onKeyDown={e => {
                            if (filteredDirs.length === 0) return
                            if (e.key === 'ArrowDown') {
                              e.preventDefault()
                              if (!dirSuggestOpen) {
                                setDirSuggestOpen(true)
                                setActiveSuggestIdx(0)
                              } else {
                                setActiveSuggestIdx(prev => (prev + 1) % filteredDirs.length)
                              }
                            } else if (e.key === 'ArrowUp') {
                              e.preventDefault()
                              if (!dirSuggestOpen) {
                                setDirSuggestOpen(true)
                                setActiveSuggestIdx(filteredDirs.length - 1)
                              } else {
                                setActiveSuggestIdx(prev => (prev <= 0 ? filteredDirs.length - 1 : prev - 1))
                              }
                            } else if (e.key === 'Enter' && dirSuggestOpen && activeSuggestIdx >= 0) {
                              e.preventDefault()
                              const picked = filteredDirs[activeSuggestIdx]
                              if (picked) applyDirectoryPreset(picked)
                            } else if (e.key === 'Escape' && dirSuggestOpen) {
                              e.preventDefault()
                              e.stopPropagation()
                              setDirSuggestOpen(false)
                              setActiveSuggestIdx(-1)
                            }
                          }}
                          placeholder="留空按系统目录规则自动匹配，如 /media"
                          className="font-mono text-xs pr-7 mp-privacy"
                        />
                        {targetPath && (
                          <button
                            type="button"
                            aria-label="清空目标目录"
                            title="清空目标目录"
                            onClick={() => setTargetPath('')}
                            className="mp-touch-target absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
                          >
                            <X className="h-3.5 w-3.5" />
                          </button>
                        )}
                        {dirSuggestOpen && filteredDirs.length > 0 && (
                          <div
                            id={`${idPrefix}-dir-listbox`}
                            role="listbox"
                            aria-label="配置目录联想"
                            className="absolute left-0 right-0 top-full mt-1 z-[var(--z-popover)] rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] p-1 max-h-44 overflow-y-auto"
                          >
                            {filteredDirs.map((dir, idx) => {
                              const isHighlighted = idx === activeSuggestIdx
                              const isCurrent = targetPath === dir.value
                              return (
                                <button
                                  key={dir.value}
                                  id={`${idPrefix}-dir-opt-${idx}`}
                                  type="button"
                                  role="option"
                                  aria-selected={isHighlighted || isCurrent}
                                  onMouseEnter={() => setActiveSuggestIdx(idx)}
                                  onMouseDown={e => {
                                    e.preventDefault()
                                    applyDirectoryPreset(dir)
                                  }}
                                  onClick={() => applyDirectoryPreset(dir)}
                                  className={cn(
                                    'w-full px-2 py-1.5 rounded-md text-xs text-left truncate cursor-pointer transition-colors mp-privacy',
                                    isHighlighted
                                      ? 'bg-[var(--tile-hover-bg)] text-[var(--fg-primary)]'
                                      : isCurrent
                                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                                        : 'text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                                  )}
                                  title={privacyMode ? undefined : dir.label}
                                >
                                  {dir.label}
                                </button>
                              )
                            })}
                          </div>
                        )}
                      </div>
                      <Button
                        type="button"
                        size="icon"
                        variant="secondary"
                        title="浏览并选择目标路径"
                        aria-label="浏览并选择目标路径"
                        className="h-8.5 w-8.5 shrink-0"
                        onClick={() => setPathPickerOpen(true)}
                      >
                        <FolderOpen className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  </div>

                  {targetStorage === 'u115' && (firstItem?.storage || 'local') !== 'u115' && (
                    <div className="sm:col-span-2">
                      <Label htmlFor={`${idPrefix}-non-rapid`}>115 秒传未命中方案</Label>
                      <Select
                        id={`${idPrefix}-non-rapid`}
                        value={nonRapidStrategy}
                        onValueChange={v =>
                          setNonRapidStrategy(v as '' | 'direct' | 'delay_then_upload' | 'rapid_only')
                        }
                        options={[
                          { value: '', label: '跟随全局策略（设置 → 115 与云盘）' },
                          { value: 'direct', label: '未命中立即上传（带实时进度条）' },
                          { value: 'delay_then_upload', label: '延迟等待并轮询秒传，超时再上传' },
                          { value: 'rapid_only', label: '仅允许秒传（未命中跳过，不占上行）' },
                        ]}
                      />
                    </div>
                  )}
                </div>

                {/* 组 2：媒体识别绑定与季集定位（全 2 列轴线齐平） */}
                <div className="pt-3.5 border-t border-[var(--mp-hairline)] grid grid-cols-1 sm:grid-cols-2 gap-x-3.5 gap-y-3">
                  <div>
                    <Label htmlFor={`${idPrefix}-media-type`}>媒体类型</Label>
                    <Select
                      id={`${idPrefix}-media-type`}
                      value={mediaType}
                      onValueChange={v => setMediaType(v as '' | '电影' | '电视剧')}
                      options={[
                        { value: '', label: '自动识别' },
                        { value: '电影', label: '电影' },
                        { value: '电视剧', label: '电视剧 / 番剧' },
                      ]}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${idPrefix}-media-source`}>识别数据源</Label>
                    <Select
                      id={`${idPrefix}-media-source`}
                      value={mediaSource}
                      onValueChange={v => {
                        setMediaSource(v as MediaDataSource)
                        setMediaId('')
                        setEpisodeGroup('')
                      }}
                      options={MEDIA_SOURCE_OPTIONS}
                    />
                  </div>

                  <div>
                    <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">
                      {getMediaIdLabel(mediaSource)}
                    </div>
                    <MediaIdField
                      source={mediaSource}
                      value={mediaId}
                      onChange={setMediaId}
                      placeholder={isBatchHistory ? '批量留空逐项自动识别' : undefined}
                      initialSearchKeyword={(!isBatchHistory ? firstHistory?.title : '') || livePreview.parsed?.title || ''}
                      onSelectMedia={item => {
                        const resolved = normalizeMediaTypeValue(item.type)
                        if (resolved) setMediaType(resolved)
                      }}
                    />
                  </div>

                  {mediaType !== '电影' && (
                    <div>
                      <div className="flex items-center justify-between mb-1.5">
                        <Label htmlFor={`${idPrefix}-episode-group`} className="mb-0">剧集组</Label>
                        {episodeGroupsQ.isFetching && (
                          <span className="text-[11px] text-[var(--fg-muted)]">加载中...</span>
                        )}
                      </div>
                      {episodeGroupOptions.length > 1 ? (
                        <Select
                          id={`${idPrefix}-episode-group`}
                          value={episodeGroup}
                          onValueChange={setEpisodeGroup}
                          options={episodeGroupOptions}
                        />
                      ) : (
                        <Input
                          id={`${idPrefix}-episode-group`}
                          value={episodeGroup}
                          onChange={e => setEpisodeGroup(e.target.value)}
                          placeholder={
                            validTmdbIdNum > 0 && !episodeGroupsQ.isFetching
                              ? '该剧暂无额外剧集组（使用默认播出季）'
                              : '输入 TMDB ID 自动加载剧集组'
                          }
                          className="text-xs"
                        />
                      )}
                    </div>
                  )}

                  {mediaType !== '电影' && (
                    <>
                      <div>
                        <Label htmlFor={`${idPrefix}-season`}>季号</Label>
                        <NumberInput
                          id={`${idPrefix}-season`}
                          min={0}
                          max={100}
                          allowEmpty
                          value={season}
                          onValueChange={n => setSeason(String(n))}
                          onEmpty={() => setSeason('')}
                          placeholder="自动"
                        />
                      </div>
                      <div>
                        <Label htmlFor={`${idPrefix}-episode-detail`}>指定集数</Label>
                        <Input
                          id={`${idPrefix}-episode-detail`}
                          value={episodeDetail}
                          onChange={e => setEpisodeDetail(e.target.value)}
                          placeholder="如 1-12 或 1,3,5"
                          className="tabular-nums text-xs"
                        />
                      </div>
                    </>
                  )}
                </div>

                {/* 组 3：入库开关（与上方 2 列轴线严格对齐） */}
                <div className="mp-well px-3.5 py-2.5 grid grid-cols-1 sm:grid-cols-2 gap-x-5 gap-y-2">
                  <label className="flex items-center justify-between gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer">
                    <span>按类型分类目录</span>
                    <Switch
                      checked={libraryTypeFolder}
                      onCheckedChange={v => {
                        setFolderFlagsTouched(true)
                        setLibraryTypeFolder(v)
                      }}
                    />
                  </label>
                  <label className="flex items-center justify-between gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer">
                    <span>按二级分类目录</span>
                    <Switch
                      checked={libraryCategoryFolder}
                      onCheckedChange={v => {
                        setFolderFlagsTouched(true)
                        setLibraryCategoryFolder(v)
                      }}
                    />
                  </label>
                  <label className="flex items-center justify-between gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer">
                    <span>整理后自动刮削</span>
                    <Switch checked={scrapeEnabled} onCheckedChange={setScrapeEnabled} />
                  </label>
                  <label className="flex items-center justify-between gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer">
                    <span>从历史记录读取</span>
                    <Switch checked={fromHistory} onCheckedChange={setFromHistory} />
                  </label>
                  {isFromHistory && (
                    <label
                      className="flex items-center justify-between gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer"
                      title="成功后删除旧目标与旧 STRM"
                    >
                      <span>清理原目标</span>
                      <Switch checked={cleanupOldDest} onCheckedChange={setCleanupOldDest} />
                    </label>
                  )}
                </div>

                {/* 组 4：低频高级参数按需折叠（偏移 / 格式 / 分卷 / 最小体积），默认不挤占首屏 */}
                <div className="pt-1">
                  <button
                    type="button"
                    aria-expanded={advancedOpen}
                    onClick={() => setAdvancedOpen(v => !v)}
                    className="w-full flex items-center justify-between gap-2 py-1.5 text-xs text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                  >
                    <span className="inline-flex items-center gap-2 font-medium">
                      <span>高级参数</span>
                      <span className="text-[11px] font-normal text-[var(--fg-muted)]">
                        {mediaType !== '电影' ? '集数偏移 · 格式 · 分卷 · 最小体积' : '分卷标识 · 最小体积'}
                      </span>
                      {advancedFilledCount > 0 && (
                        <Badge tone="accent" className="py-0 tabular-nums">
                          已填 {advancedFilledCount}
                        </Badge>
                      )}
                    </span>
                    <ChevronDown
                      className={cn(
                        'h-3.5 w-3.5 text-[var(--fg-muted)] transition-transform duration-150',
                        advancedOpen && 'rotate-180',
                      )}
                    />
                  </button>
                  {advancedOpen && (
                    <div className="pt-2.5 grid grid-cols-1 sm:grid-cols-2 gap-x-3.5 gap-y-3">
                      {mediaType !== '电影' && (
                        <>
                          <div>
                            <Label htmlFor={`${idPrefix}-episode-offset`}>集数偏移</Label>
                            <Input
                              id={`${idPrefix}-episode-offset`}
                              value={episodeOffset}
                              onChange={e => setEpisodeOffset(e.target.value)}
                              placeholder="如 EP-12 / EP+1"
                              className="font-mono text-xs"
                            />
                          </div>
                          <div>
                            <Label htmlFor={`${idPrefix}-episode-format`}>集数格式</Label>
                            <Input
                              id={`${idPrefix}-episode-format`}
                              value={episodeFormat}
                              onChange={e => setEpisodeFormat(e.target.value)}
                              placeholder="如 [{ep}]"
                              className="font-mono text-xs"
                            />
                          </div>
                        </>
                      )}
                      <div>
                        <Label htmlFor={`${idPrefix}-part`}>分卷标识（Part）</Label>
                        <Input
                          id={`${idPrefix}-part`}
                          value={part}
                          onChange={e => setPart(e.target.value)}
                          placeholder="如 CD1 / Part1"
                          className="font-mono text-xs"
                        />
                      </div>
                      <div>
                        <Label htmlFor={`${idPrefix}-min-file-size`}>最小文件体积 (MB)</Label>
                        <NumberInput
                          id={`${idPrefix}-min-file-size`}
                          min={0}
                          allowEmpty
                          value={minFileSize}
                          onValueChange={n => setMinFileSize(String(n))}
                          onEmpty={() => setMinFileSize('')}
                          placeholder="0 表示不限制"
                        />
                      </div>
                    </div>
                  )}
                </div>
              </div>

              {/* ==================== 右栏：桌面端锚定左栏高度（切 Tab 零高度跳动），内部独立滚动 ==================== */}
              <div className="lg:col-span-5 bg-[var(--surface-recessed)]/45 min-w-0 lg:relative lg:min-h-[420px]">
                <div className="flex flex-col min-w-0 lg:absolute lg:inset-0">
                {/* 统一单行顶条：融合视图切换、样本步进器与复制动作，去掉割裂横线与重复套盒 */}
                <div className="px-5 pt-4 pb-2 flex items-center justify-between gap-2 shrink-0">
                  {dryRunList ? (
                    <>
                      <div className="flex items-center gap-2 text-xs font-semibold text-[var(--fg-primary)]">
                        <Sparkles className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                        <span>全部文件预览（{dryRunStats?.total ?? 0}）</span>
                      </div>
                      <Button
                        type="button"
                        size="xs"
                        variant="ghost"
                        className="h-6 px-2 text-[11px]"
                        onClick={() => setDryRunList(null)}
                      >
                        返回预览
                      </Button>
                    </>
                  ) : effectiveItems.length > 1 ? (
                    <>
                      <SegmentedControl<'preview' | 'queue'>
                        roleMode="tab"
                        ariaLabel="右侧预览视图切换"
                        size="sm"
                        value={rightTab}
                        onValueChange={setRightTab}
                        options={[
                          { value: 'preview', label: '实时预览', icon: <Eye className="h-3 w-3" /> },
                          {
                            value: 'queue',
                            label: '待整理',
                            icon: <ListOrdered className="h-3 w-3" />,
                            badge: effectiveItems.length,
                          },
                        ]}
                      />
                      {rightTab === 'preview' && (
                        <div className="inline-flex items-center gap-1 shrink-0">
                          {livePreview.loading && (
                            <Loader2 className="h-3 w-3 animate-spin text-[var(--fg-muted)] mr-0.5" />
                          )}
                          <div className="inline-flex items-center rounded-md bg-[var(--bg-surface)] h-7 px-0.5 gap-0.5 text-[11px] text-[var(--fg-secondary)] tabular-nums">
                            <button
                              type="button"
                              aria-label="上一个预览样本"
                              title="上一个预览样本"
                              disabled={safeSampleIndex <= 0}
                              onClick={() => setSampleIndex(i => Math.max(0, i - 1))}
                              className="mp-touch-target h-6 w-6 rounded inline-flex items-center justify-center hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-30 disabled:pointer-events-none cursor-pointer"
                            >
                              <ChevronLeft className="h-3.5 w-3.5" />
                            </button>
                            <span className="px-1">
                              {safeSampleIndex + 1}/{effectiveItems.length}
                            </span>
                            <button
                              type="button"
                              aria-label="下一个预览样本"
                              title="下一个预览样本"
                              disabled={safeSampleIndex >= effectiveItems.length - 1}
                              onClick={() => setSampleIndex(i => Math.min(effectiveItems.length - 1, i + 1))}
                              className="mp-touch-target h-6 w-6 rounded inline-flex items-center justify-center hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-30 disabled:pointer-events-none cursor-pointer"
                            >
                              <ChevronRight className="h-3.5 w-3.5" />
                            </button>
                          </div>
                          {fullLiveTargetPreview && (
                            <Button
                              type="button"
                              size="icon-sm"
                              variant="ghost"
                              title="复制目标路径"
                              aria-label="复制目标路径"
                              className="mp-touch-target text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]"
                              onClick={() => void handleCopyPreview()}
                            >
                              <Copy className="h-3.5 w-3.5" />
                            </Button>
                          )}
                        </div>
                      )}
                    </>
                  ) : (
                    <>
                      <div className="flex items-center gap-2 text-xs font-semibold text-[var(--fg-primary)]">
                        <Eye className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                        <span>实时重命名预览</span>
                        {livePreview.loading ? (
                          <span className="inline-flex items-center gap-1 text-[11px] font-normal text-[var(--fg-muted)]">
                            <Loader2 className="h-3 w-3 animate-spin" />
                            解析中
                          </span>
                        ) : fullLiveTargetPreview ? (
                          <span
                            className="h-1.5 w-1.5 rounded-full bg-[var(--status-ok)]/85"
                            title="预览已就绪"
                            aria-label="预览已就绪"
                          />
                        ) : null}
                      </div>
                      {fullLiveTargetPreview && (
                        <Button
                          type="button"
                          size="xs"
                          variant="ghost"
                          className="mp-touch-target h-6 px-2 text-[11px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]"
                          onClick={() => void handleCopyPreview()}
                        >
                          <Copy className="h-3 w-3" />
                          复制路径
                        </Button>
                      )}
                    </>
                  )}
                </div>

                {/* 右栏内容滚动容器 */}
                <div className="flex-1 min-h-0 px-5 pt-2 pb-5 flex flex-col gap-3.5 lg:overflow-y-auto">
                {/* 批量/目录全量干跑结果视图（独占右栏滚动区） */}
                {dryRunList ? (
                  <div className="flex-1 flex flex-col min-h-0 space-y-2.5">
                    <div className="flex items-center justify-between gap-2 text-xs shrink-0">
                      <span className="text-xs text-[var(--fg-muted)] tabular-nums">
                        成功 {dryRunStats?.ok ?? 0} 项
                        {(dryRunStats?.fail ?? 0) > 0 ? ` · 失败 ${dryRunStats?.fail} 项` : ''}
                      </span>
                      {(dryRunStats?.fail ?? 0) > 0 && (
                        <button
                          type="button"
                          onClick={() => setDryRunOnlyFailed(prev => !prev)}
                          className={cn(
                            'px-2 py-0.5 rounded text-[11px] cursor-pointer transition-colors',
                            dryRunOnlyFailed
                              ? 'bg-[var(--status-err-soft)] text-[var(--status-err)] font-medium'
                              : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          {dryRunOnlyFailed ? '显示全部' : '仅看失败'}
                        </button>
                      )}
                    </div>
                    <div className="space-y-1.5">
                      {visibleDryRunList.map((p, i) => {
                        const dstParts = splitPathDisplay(p.target || p.target_path || '')
                        const srcName = extractBaseName(p.source || p.src || '')
                        return (
                          <div
                            key={i}
                            className="mp-well bg-[var(--bg-surface)] px-3 py-2 text-xs space-y-1"
                          >
                            <div className="flex items-center gap-1.5 text-[var(--fg-muted)]">
                              {p.success === false ? (
                                <XCircle className="h-3.5 w-3.5 text-[var(--status-err)] shrink-0" />
                              ) : (
                                <CheckCircle2 className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                              )}
                              <span
                                className="font-mono truncate mp-privacy"
                                title={privacyMode ? undefined : p.source || p.src || ''}
                              >
                                {srcName || p.source || p.src || '—'}
                              </span>
                            </div>
                            {p.success === false ? (
                              <div className="text-[11px] text-[var(--status-err)] pl-5">
                                {p.message || '识别或目标路径生成失败'}
                              </div>
                            ) : (
                              <div className="pl-5 space-y-0.5 font-mono">
                                {dstParts.dir && (
                                  <div
                                    className="text-[11px] text-[var(--fg-muted)] truncate mp-privacy"
                                    title={privacyMode ? undefined : dstParts.dir}
                                  >
                                    {dstParts.dir}
                                  </div>
                                )}
                                <div className="text-[var(--fg-primary)] font-medium break-words [overflow-wrap:anywhere] mp-privacy">
                                  {dstParts.name || p.target || p.target_path || '待确认'}
                                </div>
                              </div>
                            )}
                          </div>
                        )
                      })}
                    </div>
                  </div>
                ) : effectiveItems.length > 1 && rightTab === 'queue' ? (
                  /* 批量待整理项目清单（独占右栏，支持搜索、点选切换预览样本与移除单项） */
                  <div className="flex flex-col gap-3 min-h-0" data-testid="reorganize-queue-list">
                    {effectiveItems.length > 6 && (
                      <div className="relative shrink-0">
                        <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                        <Input
                          value={queueFilter}
                          onChange={e => setQueueFilter(e.target.value)}
                          placeholder={`在 ${effectiveItems.length} 个项目中按文件名筛选...`}
                          className="h-8 pl-8 pr-7 text-xs"
                        />
                        {queueFilter && (
                          <button
                            type="button"
                            aria-label="清空筛选"
                            onClick={() => setQueueFilter('')}
                            className="mp-touch-target absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
                          >
                            <X className="h-3.5 w-3.5" />
                          </button>
                        )}
                      </div>
                    )}
                    <div className="flex items-center justify-between text-[11px] text-[var(--fg-muted)] shrink-0">
                      <span className="tabular-nums">
                        {queueFilter.trim()
                          ? `匹配 ${filteredQueueEntries.length} / ${effectiveItems.length} 项`
                          : `共 ${effectiveItems.length} 项 · 点击可切换实时预览样本`}
                      </span>
                    </div>
                    <div className="space-y-1.5">
                      {filteredQueueEntries.map(entry => {
                        const isSample = entry.listIdx === safeSampleIndex
                        const parts = splitPathDisplay(entry.item.path)
                        const displayName = entry.item.name || parts.name || entry.item.path
                        return (
                          <div
                            key={`${entry.item.path}-${entry.origIdx}`}
                            className={cn(
                              'group mp-tile px-2.5 py-2 flex items-start gap-2 transition-colors',
                              isSample ? 'is-selected' : 'bg-[var(--bg-surface)]',
                            )}
                          >
                            <button
                              type="button"
                              onClick={() => {
                                setSampleIndex(entry.listIdx)
                                setRightTab('preview')
                              }}
                              className="flex-1 min-w-0 text-left flex items-start gap-2 cursor-pointer"
                              title={privacyMode ? undefined : `预览 ${displayName}`}
                            >
                              <span className="text-[11px] text-[var(--fg-muted)] tabular-nums w-5 shrink-0 pt-[1px]">
                                {entry.listIdx + 1}.
                              </span>
                              <div className="min-w-0 flex-1 space-y-0.5">
                                <div className="text-xs font-mono text-[var(--fg-primary)] truncate mp-privacy">
                                  {displayName}
                                </div>
                                {parts.dir && (
                                  <div className="text-[11px] font-mono text-[var(--fg-muted)] truncate mp-privacy">
                                    {parts.dir}
                                  </div>
                                )}
                              </div>
                            </button>
                            {effectiveItems.length > 1 && (
                              <button
                                type="button"
                                aria-label={`移除 ${displayName}`}
                                title="从本次整理中移除"
                                onClick={() => {
                                  setRemovedIndices(prev => [...prev, entry.origIdx])
                                  if (entry.listIdx <= safeSampleIndex && safeSampleIndex > 0) {
                                    setSampleIndex(prev => Math.max(0, prev - 1))
                                  }
                                }}
                                className="mp-touch-target p-1 rounded text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)] transition-colors shrink-0 cursor-pointer"
                              >
                                <X className="h-3.5 w-3.5" />
                              </button>
                            )}
                          </div>
                        )
                      })}
                      {filteredQueueEntries.length === 0 && (
                        <div className="py-8 text-center text-xs text-[var(--fg-muted)]">
                          没有匹配「<span className="mp-privacy">{queueFilter}</span>」的待整理项目
                        </div>
                      )}
                    </div>
                  </div>
                ) : (
                  <>
                    {/* 区块 1：紧凑媒体身份卡 */}
                    {(displayTitle || livePreview.parsed) && (
                      <div className="flex items-start gap-3">
                        {posterUrl ? (
                          <div className="w-10 h-[56px] rounded-md overflow-hidden shrink-0 bg-[var(--bg-surface)]">
                            <img
                              src={posterUrl}
                              alt={displayTitle || '媒体海报'}
                              loading="lazy"
                              decoding="async"
                              referrerPolicy="no-referrer"
                              onError={() => setPosterBroken(true)}
                              className="w-full h-full object-cover mp-privacy-media"
                            />
                          </div>
                        ) : (
                          <div className="w-10 h-10 rounded-lg bg-[var(--tile-bg)] text-[var(--fg-secondary)] flex items-center justify-center shrink-0">
                            {isMovieDisplay ? <Film className="h-4 w-4" /> : <Tv className="h-4 w-4" />}
                          </div>
                        )}
                        <div className="min-w-0 flex-1 space-y-1.5">
                          <div className="flex items-baseline gap-1.5 flex-wrap">
                            <span className="text-[14px] font-semibold text-[var(--fg-primary)] leading-snug mp-privacy">
                              {displayTitle || '待识别媒体'}
                            </span>
                            {displayYear && (
                              <span className="text-xs tabular-nums text-[var(--fg-muted)]">({displayYear})</span>
                            )}
                          </div>

                          <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-[var(--fg-secondary)]">
                            {displayMediaType && <span>{displayMediaType}</span>}
                            {displayMediaType && displayCategory && (
                              <span className="text-[var(--fg-muted)]/50">·</span>
                            )}
                            {displayCategory && (
                              <span className="text-[var(--fg-primary)] font-medium">{displayCategory}</span>
                            )}
                            {livePreview.parsed?.season_episode && (
                              <Badge tone="accent" className="tabular-nums text-[11px] py-0">
                                {livePreview.parsed.season_episode}
                              </Badge>
                            )}
                            {displayTmdbId && (
                              <span className="font-mono text-[11px] text-[var(--fg-muted)]">
                                TMDB #{displayTmdbId}
                              </span>
                            )}
                          </div>

                          {techBadges.length > 0 && (
                            <div className="flex flex-wrap items-center gap-1 pt-0.5">
                              {techBadges.map(tag => (
                                <span
                                  key={tag}
                                  className="px-1.5 py-[1px] rounded bg-[var(--tile-bg)] text-[11px] tabular-nums text-[var(--fg-muted)]"
                                >
                                  {tag}
                                </span>
                              ))}
                            </div>
                          )}
                        </div>
                      </div>
                    )}

                    {/* 区块 2：一体化「源文件 → 整理流向 → 目标路径」无框色阶分层容器 */}
                    <div
                      data-testid="reorganize-path-card"
                      className="mp-well bg-[var(--bg-surface)] overflow-hidden divide-y divide-[var(--mp-hairline)] text-xs"
                    >
                      {/* 上段：源文件 */}
                      <div className="px-3.5 py-3 space-y-1.5">
                        <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--fg-muted)]">
                          <span className="inline-flex items-center gap-1.5 font-medium">
                            <FileVideo className="h-3.5 w-3.5 shrink-0 text-[var(--fg-muted)]" />
                            源文件
                          </span>
                          <span className="inline-flex items-center gap-1 text-[11px]">
                            {(activeSampleItem?.storage || firstItem?.storage || 'local') === 'u115' ? (
                              <Cloud className="h-3 w-3 text-[var(--accent-text)]" />
                            ) : (
                              <HardDrive className="h-3 w-3" />
                            )}
                            {srcStorageDisplay}
                          </span>
                        </div>
                        <div className="space-y-0.5">
                          {sourceParts.dir && (
                            <div
                              className="text-[11px] font-mono text-[var(--fg-muted)] truncate mp-privacy"
                              title={privacyMode ? undefined : sourceParts.dir}
                            >
                              {sourceParts.dir}
                            </div>
                          )}
                          <div
                            className="text-[12px] font-mono text-[var(--fg-secondary)] leading-relaxed break-words [overflow-wrap:anywhere] mp-privacy"
                            title={privacyMode ? undefined : sampleFileName}
                          >
                            {sourceParts.name || sampleFileName || '未选中文件'}
                          </div>
                        </div>
                      </div>

                      {/* 中段：紧凑流向与策略分隔带 */}
                      <div className="px-3.5 py-2 bg-[var(--surface-recessed)]/55 flex items-center justify-between gap-2 text-[11px]">
                        <div className="flex flex-wrap items-center gap-1.5 min-w-0 text-[var(--fg-muted)]">
                          <ArrowDown className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />
                          <span className="text-[var(--fg-primary)] font-medium truncate">
                            {targetStorageDisplay}
                          </span>
                          <span className="text-[var(--fg-muted)]/50">·</span>
                          <span>{getTransferTypeLabel(transferType)}</span>
                          {scrapeEnabled && (
                            <>
                              <span className="text-[var(--fg-muted)]/50">·</span>
                              <span>刮削</span>
                            </>
                          )}
                        </div>
                        <span className="text-[11px] text-[var(--fg-muted)] shrink-0">
                          {[
                            libraryTypeFolder ? '类型目录' : null,
                            libraryCategoryFolder ? '二级分类' : null,
                          ]
                            .filter(Boolean)
                            .join(' + ') || '扁平存放'}
                        </span>
                      </div>

                      {/* 下段：目标路径（无绿竖条、无嵌套实线描边、中性层级链 + 柔和凹槽规范文件名） */}
                      <div className="px-3.5 py-3 space-y-2.5">
                        <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--fg-secondary)]">
                          <span className="inline-flex items-center gap-1.5 font-medium">
                            <Folder className="h-3.5 w-3.5 shrink-0 text-[var(--accent-text)]/85" />
                            目标路径
                          </span>
                        </div>

                        {livePreview.error ? (
                          <div className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2 text-xs text-[var(--status-err)]">
                            {livePreview.error}
                          </div>
                        ) : fullLiveTargetPreview ? (
                          <div className="space-y-2.5">
                            {/* 极简透明目录层级链 */}
                            {targetDirCrumbs.length > 0 && (
                              <div className="flex flex-wrap items-center gap-y-1 gap-x-1 text-[11px] font-mono leading-relaxed">
                                {targetDirCrumbs.map((seg, idx) => (
                                  <span
                                    key={`${seg.label}-${idx}`}
                                    className="inline-flex items-center gap-1 max-w-full"
                                  >
                                    {idx > 0 && (
                                      <ChevronRight className="h-3 w-3 text-[var(--fg-muted)]/45 shrink-0" />
                                    )}
                                    <span
                                      className={cn(
                                        'truncate max-w-[240px]',
                                        !seg.isAuto && 'mp-privacy',
                                        seg.isRoot
                                          ? 'text-[var(--accent-text)] font-medium'
                                          : seg.isAuto
                                            ? 'text-[var(--fg-muted)] italic'
                                            : 'text-[var(--fg-secondary)]',
                                      )}
                                      title={privacyMode || seg.isAuto ? undefined : seg.label}
                                    >
                                      {seg.label}
                                    </span>
                                  </span>
                                ))}
                              </div>
                            )}

                            {/* 规范文件名（无框柔和凹槽 + 高对比主文字色） */}
                            <div
                              data-testid="reorganize-target-filename"
                              className="mp-well px-3 py-2 text-[13px] font-mono font-medium text-[var(--fg-primary)] leading-[1.6] break-words [overflow-wrap:anywhere] mp-privacy"
                              title={privacyMode ? undefined : targetParts.name || fullLiveTargetPreview}
                            >
                              {targetParts.name || fullLiveTargetPreview}
                            </div>
                          </div>
                        ) : (
                          <div className="mp-well px-3 py-2.5 text-xs text-[var(--fg-muted)]">
                            {livePreview.loading
                              ? '正在通过 NeoLex 引擎解析重命名路径...'
                              : '调整左侧参数可实时预览整理后的路径与文件名'}
                          </div>
                        )}
                      </div>
                    </div>

                    {/* 命中识别词 */}
                    {Array.isArray(livePreview.parsed?.apply_words) && livePreview.parsed.apply_words.length > 0 && (
                      <div className="space-y-1.5">
                        <div className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-muted)]">
                          <Tag className="h-3 w-3" />
                          命中自定义识别词（{livePreview.parsed.apply_words.length}）
                        </div>
                        <div className="flex flex-wrap gap-1">
                          {livePreview.parsed.apply_words.map((w, idx) => (
                            <span
                              key={`${w}-${idx}`}
                              className="px-1.5 py-0.5 rounded bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11px]"
                            >
                              {w}
                            </span>
                          ))}
                        </div>
                      </div>
                    )}

                  </>
                )}
                </div>
                </div>
              </div>
            </div>
          </DialogBody>

          <DialogFooter className="flex-col-reverse sm:flex-row sm:items-center sm:justify-between gap-2">
            <div className="flex items-center justify-between sm:justify-start gap-2 w-full sm:w-auto">
              <Button variant="ghost" size="sm" disabled={transferMut.isPending} onClick={() => onOpenChange(false)}>
                取消
              </Button>
              {isBatchOrDirMode && (
                <Button
                  variant="ghost"
                  size="sm"
                  className="sm:hidden"
                  loading={transferMut.isPending && transferMut.variables?.preview === true}
                  disabled={effectiveItems.length === 0 || transferMut.isPending}
                  onClick={() => transferMut.mutate({ preview: true })}
                >
                  <Sparkles className="h-3.5 w-3.5" />
                  预览全部文件
                </Button>
              )}
            </div>
            <div className="grid grid-cols-2 sm:flex sm:flex-wrap items-center justify-end gap-2 w-full sm:w-auto">
              {isBatchOrDirMode && (
                <Button
                  variant="ghost"
                  size="sm"
                  className="hidden sm:inline-flex"
                  loading={transferMut.isPending && transferMut.variables?.preview === true}
                  disabled={effectiveItems.length === 0 || transferMut.isPending}
                  onClick={() => transferMut.mutate({ preview: true })}
                >
                  <Sparkles className="h-3.5 w-3.5" />
                  预览全部文件
                </Button>
              )}
              <Button
                variant="secondary"
                size="sm"
                loading={transferMut.isPending && transferMut.variables?.background === true}
                disabled={effectiveItems.length === 0 || transferMut.isPending}
                title="加入整理列表并在后台顺序整理，立即关闭弹窗"
                onClick={() => transferMut.mutate({ preview: false, background: true })}
              >
                <ListOrdered className="h-3.5 w-3.5" />
                加入整理队列
              </Button>
              <Button
                variant="primary"
                size="sm"
                loading={
                  transferMut.isPending &&
                  transferMut.variables?.preview === false &&
                  !transferMut.variables?.background
                }
                disabled={effectiveItems.length === 0 || transferMut.isPending}
                onClick={() => transferMut.mutate({ preview: false, background: false })}
              >
                执行整理
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 目标目录实时树形选择器（本地存储 / 115 网盘通用） */}
      <StoragePathPickerDialog
        open={pathPickerOpen}
        onOpenChange={setPathPickerOpen}
        storage={targetStorage}
        initialPath={targetPath || '/'}
        storageOptions={storageSelectOptions}
        presets={directories.map(d => ({ value: d.value, label: d.label, storage: d.storage }))}
        onSelect={({ storage: pickedStorage, path: pickedPath }) => {
          setTargetPath(pickedPath)
          if (pickedStorage) {
            setTargetStorage(pickedStorage)
            if (pickedStorage === 'u115' && (transferType === 'link' || transferType === 'softlink')) {
              setTransferType('')
            }
          }
        }}
      />
    </>
  )
}
