import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowDown,
  ArrowDownAZ,
  ArrowUp,
  Asterisk,
  CaseSensitive,
  Check,
  CheckSquare,
  ChevronDown,
  ChevronRight,
  Clock,
  Cloud,
  Download,
  Eye,
  File as FileIcon,
  FileAudio,
  FileImage,
  FileText,
  FileVideo,
  Folder,
  FolderOpen,
  FolderPlus,
  HardDrive,
  Home,
  Info,
  Loader2,
  MoreVertical,
  PanelLeft,
  Pencil,
  RefreshCw,
  ScanSearch,
  Search,
  Sparkles,
  Trash2,
  Wand2,
  X,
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
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  Input,
  Label,
  PageTitle,
  Popover,
  PopoverContent,
  PopoverTrigger,
  Skeleton,
  cn,
  formatBytes,
  toast,
} from '@/design-system'
import { api, apiRequest } from '@/lib/api/client'
import type { Cloud115AccountInfo, FileItem, MediaItem, ParsedMetaInfo } from '@/lib/api/types'
import { FileInfoDrawer } from './FileInfoDrawer'
import { ReorganizeDialog } from './ReorganizeDialog'
import { ScrapeDialog } from './ScrapeDialog'

interface StorageOption {
  type: string
  name: string
}

interface QuickDirectoryEntry {
  label: string
  path: string
}

interface RecognizeResult {
  meta_info?: ParsedMetaInfo
  media_info?: MediaItem
}

const TREE_OPEN_KEY = 'mp-files-tree-open'
const TREE_WIDTH_KEY = 'mp-files-tree-width'
const DEFAULT_PATH_KEY_PREFIX = 'mp-files-default-path:'
const DEFAULT_PATHS_CONFIG_KEY = 'FileManagerDefaultPaths'

const VIDEO_EXTS = new Set(['mp4', 'mkv', 'avi', 'mov', 'wmv', 'flv', 'webm', 'ts', 'm2ts', 'iso', 'rmvb', 'strm'])
const SUB_EXTS = new Set(['srt', 'ass', 'ssa', 'sub', 'idx', 'vtt', 'sup', 'pgs'])
const AUDIO_EXTS = new Set(['mp3', 'flac', 'aac', 'wav', 'ogg', 'm4a', 'dts', 'ac3', 'opus'])
const IMAGE_EXTS = new Set(['jpg', 'jpeg', 'png', 'webp', 'gif', 'bmp', 'avif', 'ico', 'svg'])

function isImageFileItem(item: FileItem): boolean {
  if (item.type === 'dir') return false
  const ext = (item.extension || item.name.split('.').pop() || '').toLowerCase()
  return IMAGE_EXTS.has(ext)
}

function unwrapSettingPayload(res: unknown): unknown {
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

function parseDefaultPathsMap(raw: unknown): Record<string, string> {
  const payload = unwrapSettingPayload(raw)
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return {}
  const out: Record<string, string> = {}
  for (const [k, v] of Object.entries(payload as Record<string, unknown>)) {
    const key = k.trim()
    if (key && typeof v === 'string' && v.trim()) {
      out[key] = v.trim()
    }
  }
  return out
}

function extractQuickDirectories(raw: unknown, currentStorage: string): QuickDirectoryEntry[] {
  const payload = unwrapSettingPayload(raw)
  if (!Array.isArray(payload)) return []
  const seen = new Set<string>()
  const out: QuickDirectoryEntry[] = []
  const push = (label: string, path?: unknown) => {
    const p = typeof path === 'string' ? path.trim() : ''
    if (!p || seen.has(p)) return
    seen.add(p)
    out.push({ label, path: p })
  }
  for (const item of payload) {
    if (!item || typeof item !== 'object') continue
    const rec = item as Record<string, unknown>
    const name = typeof rec.name === 'string' ? rec.name.trim() : ''
    const dlStorage = typeof rec.storage === 'string' ? rec.storage.trim().toLowerCase() : 'local'
    const libStorage =
      typeof rec.library_storage === 'string' && rec.library_storage.trim()
        ? rec.library_storage.trim().toLowerCase()
        : dlStorage
    if (dlStorage === currentStorage || !currentStorage) {
      push(name ? `${name} · 下载` : '下载目录', rec.download_path)
    }
    if (libStorage === currentStorage || !currentStorage) {
      push(name ? `${name} · 媒体库` : '媒体库目录', rec.library_path)
    }
  }
  return out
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

function formatCompactDate(tsSec?: number): string {
  if (!tsSec) return '—'
  const d = new Date(tsSec * 1000)
  if (Number.isNaN(d.getTime())) return '—'
  const now = new Date()
  const pad = (n: number) => String(n).padStart(2, '0')
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`
  if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) {
    return `今天 ${hm}`
  }
  if (d.getFullYear() === now.getFullYear()) {
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`
  }
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hm}`
}

function getFileVisual(item: FileItem): { icon: React.ReactNode; boxClass: string } {
  if (item.type === 'dir') {
    return {
      icon: <Folder className="h-3.5 w-3.5" />,
      boxClass: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
    }
  }
  const ext = (item.extension || item.name.split('.').pop() || '').toLowerCase()
  if (VIDEO_EXTS.has(ext)) {
    return {
      icon: <FileVideo className="h-3.5 w-3.5" />,
      boxClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
    }
  }
  if (SUB_EXTS.has(ext)) {
    return {
      icon: <FileText className="h-3.5 w-3.5" />,
      boxClass: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
    }
  }
  if (AUDIO_EXTS.has(ext)) {
    return {
      icon: <FileAudio className="h-3.5 w-3.5" />,
      boxClass: 'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]',
    }
  }
  if (IMAGE_EXTS.has(ext)) {
    return {
      icon: <FileImage className="h-3.5 w-3.5" />,
      boxClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
    }
  }
  return {
    icon: <FileIcon className="h-3.5 w-3.5" />,
    boxClass: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
  }
}

function matchesFilter(name: string, pattern: string, caseSensitive: boolean): boolean {
  if (!pattern) return true
  const hay = caseSensitive ? name : name.toLowerCase()
  const pat = caseSensitive ? pattern : pattern.toLowerCase()
  if (pat.includes('*') || pat.includes('?')) {
    const escaped = pat.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.')
    try {
      return new RegExp(`^${escaped}$`).test(hay)
    } catch {
      return hay.includes(pat)
    }
  }
  return hay.includes(pat)
}

function parentPathOf(path: string): string {
  const clean = path.replace(/\/+$/, '')
  if (!clean || clean === '/') return '/'
  const idx = clean.lastIndexOf('/')
  return idx <= 0 ? '/' : clean.slice(0, idx)
}

function loadDefaultPath(storage: string): string {
  try {
    return localStorage.getItem(`${DEFAULT_PATH_KEY_PREFIX}${storage}`) || ''
  } catch {
    return ''
  }
}

function saveDefaultPath(storage: string, path: string) {
  try {
    if (path.trim()) localStorage.setItem(`${DEFAULT_PATH_KEY_PREFIX}${storage}`, path.trim())
    else localStorage.removeItem(`${DEFAULT_PATH_KEY_PREFIX}${storage}`)
  } catch {
    // ignore
  }
}

interface TreeNodeState {
  dirs: FileItem[]
  loaded: boolean
  loading: boolean
}

interface RowAction {
  key: string
  label: string
  icon: React.ReactNode
  disabled?: boolean
  onSelect: () => void
}

export default function FilesPage() {
  const queryClient = useQueryClient()

  // 存储与路径（含 115 目录钻取 fileid 缓存映射）
  const [storage, setStorage] = useState<string>('local')
  const [currentPath, setCurrentPath] = useState<string>(() => loadDefaultPath('local') || '/')
  const [currentFileId, setCurrentFileId] = useState<string>('')
  const pathFileIdMapRef = useRef<Record<string, string>>({})
  const [editingPath, setEditingPath] = useState(false)
  const [pathDraft, setPathDraft] = useState('/')
  const [defaultPathDraft, setDefaultPathDraft] = useState(() => loadDefaultPath('local'))
  const [shortcutOpen, setShortcutOpen] = useState(false)

  // 排序、筛选与多选
  const [sortBy, setSortBy] = useState<'name' | 'time'>('name')
  const [sortAsc, setSortAsc] = useState(true)
  const [search, setSearch] = useState('')
  const [caseSensitive, setCaseSensitive] = useState(false)
  const [multiSelectMode, setMultiSelectMode] = useState(false)
  const [selectedPaths, setSelectedPaths] = useState<Record<string, FileItem>>({})
  const lastClickedIdxRef = useRef<number | null>(null)

  // 左侧目录树（默认 260px，200~480px 可拖拽，桌面可折叠）
  const [treeOpen, setTreeOpen] = useState<boolean>(() => {
    try {
      const saved = localStorage.getItem(TREE_OPEN_KEY)
      return saved === null ? true : saved === 'true'
    } catch {
      return true
    }
  })
  const [treeWidth, setTreeWidth] = useState<number>(() => {
    try {
      const saved = Number(localStorage.getItem(TREE_WIDTH_KEY))
      return Number.isFinite(saved) && saved >= 200 && saved <= 480 ? saved : 260
    } catch {
      return 260
    }
  })
  const [expandedDirs, setExpandedDirs] = useState<Record<string, boolean>>({ '/': true })
  const [treeCache, setTreeCache] = useState<Record<string, TreeNodeState>>({})
  const draggingTreeRef = useRef<{ startX: number; startW: number; pointerId: number } | null>(null)
  const breadcrumbScrollRef = useRef<HTMLDivElement | null>(null)

  // 延迟加载条状态（避免快速切换闪烁）
  const [showTopBarLoader, setShowTopBarLoader] = useState(false)

  // 默认打开路径（远端 /user/config/FileManagerDefaultPaths + 本地缓存双同步）
  const [remoteDefaultPaths, setRemoteDefaultPaths] = useState<Record<string, string>>({})
  const remoteDefaultAppliedRef = useRef(false)

  // 新建目录弹窗
  const [mkdirOpen, setMkdirOpen] = useState(false)
  const [newDirName, setNewDirName] = useState('')

  // 重命名弹窗（含自动识别推荐名）
  const [renameTarget, setRenameTarget] = useState<FileItem | null>(null)
  const [renameDraft, setRenameDraft] = useState('')
  const [autoNaming, setAutoNaming] = useState(false)

  // 删除确认弹窗
  const [deleteTargets, setDeleteTargets] = useState<FileItem[]>([])

  // 识别结果弹窗
  const [recognizeTarget, setRecognizeTarget] = useState<FileItem | null>(null)
  const [recognizeData, setRecognizeData] = useState<RecognizeResult | null>(null)
  const [recognizing, setRecognizing] = useState(false)

  // 文件信息侧栏（单击非图片文件行时选中并打开）
  const [infoTarget, setInfoTarget] = useState<FileItem | null>(null)

  // 独立图片预览弹窗（带认证 fetch 转 Blob URL）
  const [imagePreviewTarget, setImagePreviewTarget] = useState<FileItem | null>(null)
  const [imagePreviewUrl, setImagePreviewUrl] = useState<string | null>(null)
  const [imagePreviewLoading, setImagePreviewLoading] = useState(false)
  const [imagePreviewError, setImagePreviewError] = useState('')
  const [downloadingPath, setDownloadingPath] = useState<string | null>(null)

  // 通用全功能手动整理弹窗
  const [transferOpen, setTransferOpen] = useState(false)
  const [transferItems, setTransferItems] = useState<FileItem[]>([])
  const [transferDefaultTmdbId, setTransferDefaultTmdbId] = useState('')
  const [transferDefaultMediaType, setTransferDefaultMediaType] = useState('')

  // 独立原地刮削弹窗（不移动文件）
  const [scrapeOpen, setScrapeOpen] = useState(false)
  const [scrapeItems, setScrapeItems] = useState<FileItem[]>([])
  const [scrapeDefaultTmdbId, setScrapeDefaultTmdbId] = useState('')
  const [scrapeDefaultMediaType, setScrapeDefaultMediaType] = useState('')

  // 读取已配置存储（内置 local + u115 兜底）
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
  })

  // 动态读取后端 Directories 配置作为快捷目录
  const directoriesQ = useQuery({
    queryKey: ['system', 'setting', 'Directories'],
    queryFn: async () => {
      try {
        return await api.get('system/setting/Directories')
      } catch {
        return null
      }
    },
    staleTime: 60_000,
  })

  // 读取服务端默认打开路径配置 /user/config/FileManagerDefaultPaths
  const defaultPathsQ = useQuery({
    queryKey: ['user', 'config', DEFAULT_PATHS_CONFIG_KEY],
    queryFn: async () => {
      try {
        const res = await api.get(`user/config/${DEFAULT_PATHS_CONFIG_KEY}`)
        return parseDefaultPathsMap(res)
      } catch {
        return {}
      }
    },
    staleTime: 60_000,
  })

  useEffect(() => {
    if (!defaultPathsQ.data) return
    setRemoteDefaultPaths(defaultPathsQ.data)
    const remoteForCurrent = defaultPathsQ.data[storage]
    if (remoteForCurrent) {
      saveDefaultPath(storage, remoteForCurrent)
      setDefaultPathDraft(remoteForCurrent)
      if (!remoteDefaultAppliedRef.current && currentPath === '/' && !loadDefaultPath(storage)) {
        setCurrentPath(remoteForCurrent)
      }
    }
    remoteDefaultAppliedRef.current = true
  }, [defaultPathsQ.data, storage, currentPath])

  const persistDefaultPathRemote = async (targetStorageKey: string, nextPath: string) => {
    const trimmed = nextPath.trim()
    saveDefaultPath(targetStorageKey, trimmed)
    const nextMap = { ...remoteDefaultPaths }
    if (trimmed) nextMap[targetStorageKey] = trimmed
    else delete nextMap[targetStorageKey]
    setRemoteDefaultPaths(nextMap)
    try {
      await api.post(`user/config/${DEFAULT_PATHS_CONFIG_KEY}`, nextMap)
    } catch {
      // 远端失败时保留本地降级缓存
    }
  }

  const storageOptions = useMemo<StorageOption[]>(() => {
    const byType = new Map<string, StorageOption>([
      ['local', { type: 'local', name: '本地存储' }],
      ['u115', { type: 'u115', name: '115 网盘' }],
    ])
    for (const s of storagesQ.data || []) {
      const key = (s.type || '').toLowerCase()
      if (!key) continue
      const customName = (s.name || '').trim()
      if (byType.has(key)) {
        if (customName && key !== 'local') {
          byType.set(key, { type: key, name: customName })
        }
      } else {
        byType.set(key, { type: key, name: customName || s.type })
      }
    }
    return Array.from(byType.values())
  }, [storagesQ.data])

  const u115UsageQ = useQuery({
    queryKey: ['storage', 'usage', 'u115'],
    queryFn: () => api.get<Cloud115AccountInfo>('storage/usage/u115').catch(() => null),
    enabled: storage === 'u115',
    staleTime: 60_000,
  })

  const currentStorageMeta = storageOptions.find(s => s.type === storage) || storageOptions[0]

  const fetchDirList = useCallback(async (st: string, path: string, fileid?: string): Promise<FileItem[]> => {
    const resolvedFileId = (fileid ?? pathFileIdMapRef.current[`${st}:${path}`] ?? '').trim()
    const payload: Record<string, unknown> = {
      storage: st,
      type: 'dir',
      name: path.split('/').filter(Boolean).pop() || '/',
      path,
    }
    if (resolvedFileId) {
      payload.fileid = resolvedFileId
    }
    const res = await api.post<FileItem[] | { success?: boolean; message?: string; data?: FileItem[] }>(
      'storage/list',
      payload,
    )
    if (res && !Array.isArray(res) && res.success === false) {
      throw new Error(res.message || '读取目录列表失败')
    }
    const items = Array.isArray(res) ? res : res?.data || []
    for (const item of items) {
      if (item.type === 'dir' && item.path && item.fileid) {
        pathFileIdMapRef.current[`${st}:${item.path}`] = String(item.fileid)
      }
    }
    return items
  }, [])

  const listQ = useQuery({
    queryKey: ['storage', 'list', storage, currentPath, currentFileId],
    queryFn: () => fetchDirList(storage, currentPath, currentFileId || undefined),
    placeholderData: keepPreviousData,
    staleTime: 15_000,
  })

  // 140ms 延迟顶部 2px 加载条
  useEffect(() => {
    if (!listQ.isFetching) {
      setShowTopBarLoader(false)
      return
    }
    const t = window.setTimeout(() => setShowTopBarLoader(true), 140)
    return () => window.clearTimeout(t)
  }, [listQ.isFetching])

  // 同步当前目录子文件夹到左侧目录树缓存（跳过过渡期旧目录占位数据，防树缓存串目录）
  useEffect(() => {
    if (!listQ.data || listQ.isPlaceholderData) return
    const dirs = listQ.data.filter(i => i.type === 'dir').sort((a, b) => a.name.localeCompare(b.name))
    setTreeCache(prev => ({
      ...prev,
      [`${storage}:${currentPath}`]: { dirs, loaded: true, loading: false },
    }))
  }, [listQ.data, listQ.isPlaceholderData, storage, currentPath])

  // 首次打开目录树时加载根目录子节点
  const loadTreeNode = useCallback(
    async (path: string, fileid?: string) => {
      const key = `${storage}:${path}`
      setTreeCache(prev => {
        if (prev[key]?.loading) return prev
        return { ...prev, [key]: { dirs: prev[key]?.dirs || [], loaded: Boolean(prev[key]?.loaded), loading: true } }
      })
      try {
        const items = await fetchDirList(storage, path, fileid)
        const dirs = items.filter(i => i.type === 'dir').sort((a, b) => a.name.localeCompare(b.name))
        setTreeCache(prev => ({ ...prev, [key]: { dirs, loaded: true, loading: false } }))
      } catch {
        setTreeCache(prev => ({ ...prev, [key]: { dirs: [], loaded: true, loading: false } }))
      }
    },
    [storage, fetchDirList],
  )

  useEffect(() => {
    if (treeOpen && !treeCache[`${storage}:/`]?.loaded && !treeCache[`${storage}:/`]?.loading) {
      void loadTreeNode('/')
    }
  }, [treeOpen, storage, treeCache, loadTreeNode])

  // 当右侧导航进入深层子目录时，自动展开并按需加载左侧目录树的全部祖先路径，确保左右高亮同步
  useEffect(() => {
    if (!treeOpen) return
    const parts = currentPath.split('/').filter(Boolean)
    if (parts.length === 0) return
    const ancestors: string[] = ['/']
    let acc = ''
    for (let i = 0; i < parts.length; i += 1) {
      acc += `/${parts[i]}`
      ancestors.push(acc)
    }
    setExpandedDirs(prev => {
      let changed = false
      const next = { ...prev }
      for (const p of ancestors) {
        if (!next[p]) {
          next[p] = true
          changed = true
        }
      }
      return changed ? next : prev
    })
    for (const p of ancestors.slice(0, -1)) {
      const state = treeCache[`${storage}:${p}`]
      if (!state?.loaded && !state?.loading) {
        void loadTreeNode(p)
      }
    }
  }, [treeOpen, storage, currentPath, treeCache, loadTreeNode])

  // 持久化目录树开关与宽度
  useEffect(() => {
    try {
      localStorage.setItem(TREE_OPEN_KEY, String(treeOpen))
    } catch {
      // ignore
    }
  }, [treeOpen])

  useEffect(() => {
    try {
      localStorage.setItem(TREE_WIDTH_KEY, String(treeWidth))
    } catch {
      // ignore
    }
  }, [treeWidth])

  // 清理目录树分隔条拖拽光标与选择态（blur / visibilitychange / 卸载兜底，避免永久锁死 col-resize）
  const stopTreeDrag = useCallback(() => {
    if (!draggingTreeRef.current && !document.body.style.cursor && !document.body.style.userSelect) return
    draggingTreeRef.current = null
    document.body.style.cursor = ''
    document.body.style.userSelect = ''
  }, [])

  useEffect(() => {
    const onVisibilityChange = () => {
      if (document.hidden) stopTreeDrag()
    }
    window.addEventListener('blur', stopTreeDrag)
    document.addEventListener('visibilitychange', onVisibilityChange)
    return () => {
      window.removeEventListener('blur', stopTreeDrag)
      document.removeEventListener('visibilitychange', onVisibilityChange)
      stopTreeDrag()
    }
  }, [stopTreeDrag])

  // Esc 退出多选或路径编辑
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (editingPath) setEditingPath(false)
        else if (multiSelectMode) {
          setMultiSelectMode(false)
          setSelectedPaths({})
        }
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [editingPath, multiSelectMode])

  // 面包屑滚到最右露出当前目录
  useEffect(() => {
    const el = breadcrumbScrollRef.current
    if (el) el.scrollLeft = el.scrollWidth
  }, [currentPath, editingPath])

  const navigateTo = (path: string, fileid?: string) => {
    const normalized = path.trim() || '/'
    const resolvedId =
      normalized === '/'
        ? ''
        : (fileid ?? pathFileIdMapRef.current[`${storage}:${normalized}`] ?? '').trim()
    if (resolvedId) {
      pathFileIdMapRef.current[`${storage}:${normalized}`] = resolvedId
    }
    setCurrentPath(normalized)
    setCurrentFileId(resolvedId)
    setSelectedPaths({})
    lastClickedIdxRef.current = null
    setEditingPath(false)
  }

  const switchStorage = (nextStorage: string) => {
    setStorage(nextStorage)
    const defPath = remoteDefaultPaths[nextStorage] || loadDefaultPath(nextStorage) || '/'
    setDefaultPathDraft(remoteDefaultPaths[nextStorage] || loadDefaultPath(nextStorage))
    setCurrentPath(defPath)
    setCurrentFileId('')
    setSelectedPaths({})
    setExpandedDirs({ '/': true })
    setEditingPath(false)
  }

  // API Mutations
  const mkdirMut = useMutation({
    mutationFn: () =>
      api.post<ApiWriteResult>('storage/mkdir', {
        storage,
        path: currentPath,
        name: newDirName.trim(),
      }),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '创建目录失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(`已创建文件夹：${newDirName.trim()}`)
      setNewDirName('')
      setMkdirOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['storage', 'list', storage, currentPath] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '创建目录失败'),
  })

  const renameMut = useMutation({
    mutationFn: async (): Promise<ApiWriteResult> => {
      if (!renameTarget) return { success: false, message: '未选择重命名目标' }
      return api.post<ApiWriteResult>('storage/rename', {
        storage: renameTarget.storage || storage,
        path: renameTarget.path,
        fileid: renameTarget.fileid,
        new_name: renameDraft.trim(),
      })
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '重命名失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('重命名成功')
      setRenameTarget(null)
      setRenameDraft('')
      void queryClient.invalidateQueries({ queryKey: ['storage', 'list', storage, currentPath] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重命名失败'),
  })

  const deleteMut = useMutation({
    mutationFn: async (items: FileItem[]) => {
      let okCount = 0
      let failCount = 0
      let firstError = ''
      for (const item of items) {
        const res = await api.post<ApiWriteResult>('storage/delete', item)
        const errMsg = getApiFailureMessage(res, '删除失败')
        if (errMsg) {
          failCount += 1
          firstError ||= errMsg
        } else {
          okCount += 1
        }
      }
      return { okCount, failCount, firstError }
    },
    onSuccess: result => {
      if (result.failCount > 0) {
        toast.error(
          result.okCount > 0
            ? `删除部分失败：成功 ${result.okCount} 项，失败 ${result.failCount} 项（${result.firstError || '删除失败'}）`
            : result.firstError || '删除失败',
        )
        if (result.okCount > 0) {
          setDeleteTargets([])
          setSelectedPaths({})
          void queryClient.invalidateQueries({ queryKey: ['storage', 'list', storage, currentPath] })
        }
        return
      }
      toast.success(`已删除 ${result.okCount} 项`)
      setDeleteTargets([])
      setSelectedPaths({})
      void queryClient.invalidateQueries({ queryKey: ['storage', 'list', storage, currentPath] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除失败'),
  })

  // 带认证下载本地文件（fetch 携带 Bearer token 转 Blob 触发浏览器下载，杜绝 401）
  const handleDownloadFile = async (item: FileItem) => {
    const st = (item.storage || storage || 'local').toLowerCase()
    if (st !== 'local') {
      toast.info('当前仅支持直接下载本地存储文件')
      return
    }
    setDownloadingPath(item.path)
    try {
      const resp = await apiRequest<Response>('storage/download', {
        method: 'GET',
        params: { storage: st, path: item.path },
        rawResponse: true,
      })
      const blob = await resp.blob()
      const objectUrl = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = objectUrl
      a.download = item.name || 'download'
      document.body.appendChild(a)
      a.click()
      document.body.removeChild(a)
      window.setTimeout(() => URL.revokeObjectURL(objectUrl), 1000)
      toast.success(`已开始下载：${item.name}`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '下载文件失败')
    } finally {
      setDownloadingPath(null)
    }
  }

  // 带认证内联预览图片（fetch 携带 Bearer token 转 Blob URL，关闭时自动 revoke）
  useEffect(() => {
    if (!imagePreviewTarget) {
      setImagePreviewUrl(prev => {
        if (prev) URL.revokeObjectURL(prev)
        return null
      })
      setImagePreviewError('')
      setImagePreviewLoading(false)
      return
    }
    let cancelled = false
    let createdUrl: string | null = null
    setImagePreviewLoading(true)
    setImagePreviewError('')
    const st = (imagePreviewTarget.storage || storage || 'local').toLowerCase()
    apiRequest<Response>('storage/image', {
      method: 'GET',
      params: { storage: st, path: imagePreviewTarget.path },
      rawResponse: true,
    })
      .then(resp => resp.blob())
      .then(blob => {
        if (cancelled) return
        createdUrl = URL.createObjectURL(blob)
        setImagePreviewUrl(prev => {
          if (prev) URL.revokeObjectURL(prev)
          return createdUrl
        })
      })
      .catch(err => {
        if (!cancelled) {
          setImagePreviewError(err instanceof Error ? err.message : '加载图片预览失败')
        }
      })
      .finally(() => {
        if (!cancelled) setImagePreviewLoading(false)
      })
    return () => {
      cancelled = true
      if (createdUrl && typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(createdUrl)
    }
  }, [imagePreviewTarget, storage])

  // 重命名弹窗：调 GET transfer/name 自动识别推荐名称
  const handleAutoRenameSuggest = async () => {
    if (!renameTarget || autoNaming) return
    setAutoNaming(true)
    try {
      const res = await api.get<{ success?: boolean; message?: string; data?: { name?: string } }>(
        'transfer/name',
        { filename: renameTarget.name },
      )
      if (res && res.success === false) {
        toast.error(res.message || '自动识别推荐名失败')
        return
      }
      const rendered = res?.data?.name?.trim() || ''
      if (!rendered) {
        toast.info('未能生成推荐文件名，请手动输入')
        return
      }
      const base = rendered.replace(/\\/g, '/').split('/').pop() || rendered
      setRenameDraft(base)
      toast.success('已填入自动识别推荐名称')
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '自动识别推荐名失败')
    } finally {
      setAutoNaming(false)
    }
  }

  // 文件识别改调 GET /api/v1/media/recognize_file?path=...
  const handleRecognize = async (item: FileItem) => {
    setRecognizeTarget(item)
    setRecognizeData(null)
    setRecognizing(true)
    try {
      const res = await api.get<RecognizeResult | { data?: RecognizeResult }>('media/recognize_file', {
        path: item.path,
      })
      const payload = (res && 'data' in res && res.data ? res.data : res) as RecognizeResult
      setRecognizeData(payload)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '媒体识别失败')
    } finally {
      setRecognizing(false)
    }
  }

  const openTransferDialog = (items: FileItem[], tmdbHint = '', typeHint = '') => {
    setTransferItems(items)
    setTransferDefaultTmdbId(tmdbHint)
    setTransferDefaultMediaType(typeHint)
    setTransferOpen(true)
  }

  const openScrapeDialog = (items: FileItem[], tmdbHint = '', typeHint = '') => {
    setScrapeItems(items)
    setScrapeDefaultTmdbId(tmdbHint)
    setScrapeDefaultMediaType(typeHint)
    setScrapeOpen(true)
  }

  // 排序与过滤
  const rawItems = useMemo(() => listQ.data || [], [listQ.data])
  const filteredItems = useMemo(() => {
    const q = search.trim()
    const list = q ? rawItems.filter(i => matchesFilter(i.name, q, caseSensitive)) : rawItems
    return [...list].sort((a, b) => {
      if (a.type !== b.type) return a.type === 'dir' ? -1 : 1
      const factor = sortAsc ? 1 : -1
      if (sortBy === 'time') {
        return ((a.modify_time || 0) - (b.modify_time || 0)) * factor
      }
      return a.name.localeCompare(b.name) * factor
    })
  }, [rawItems, search, caseSensitive, sortBy, sortAsc])

  // 大目录分批渐进渲染，避免一次性挂载上千 DOM 节点导致主线程卡顿
  const [visibleCount, setVisibleCount] = useState(100)
  useEffect(() => {
    setVisibleCount(100)
  }, [storage, currentPath, search, caseSensitive, sortBy, sortAsc])
  const visibleItems = useMemo(() => filteredItems.slice(0, visibleCount), [filteredItems, visibleCount])
  const remainingItems = Math.max(0, filteredItems.length - visibleItems.length)

  const statsText = useMemo(() => {
    if (search.trim()) {
      return `匹配 ${filteredItems.length} / ${rawItems.length} 项`
    }
    let dirCnt = 0
    let fileCnt = 0
    for (const i of rawItems) {
      if (i.type === 'dir') dirCnt += 1
      else fileCnt += 1
    }
    return `${dirCnt} 个文件夹 · ${fileCnt} 个文件`
  }, [rawItems, filteredItems.length, search])

  const breadcrumbs = useMemo(() => {
    const parts = currentPath.split('/').filter(Boolean)
    const acc: Array<{ label: string; path: string }> = []
    let cur = ''
    for (const p of parts) {
      cur += `/${p}`
      acc.push({ label: p, path: cur })
    }
    return acc
  }, [currentPath])

  const selectedArray = Object.values(selectedPaths)
  const allFilteredSelected =
    filteredItems.length > 0 && filteredItems.every(item => Boolean(selectedPaths[item.path]))

  const handleRowSelect = (item: FileItem, idx: number, shiftKey: boolean) => {
    setSelectedPaths(prev => {
      const next = { ...prev }
      if (shiftKey && lastClickedIdxRef.current !== null) {
        const start = Math.min(lastClickedIdxRef.current, idx)
        const end = Math.max(lastClickedIdxRef.current, idx)
        for (let i = start; i <= end; i++) {
          const target = filteredItems[i]
          if (target) next[target.path] = target
        }
      } else if (next[item.path]) {
        delete next[item.path]
      } else {
        next[item.path] = item
      }
      return next
    })
    lastClickedIdxRef.current = idx
  }

  const toggleSort = (field: 'name' | 'time') => {
    if (sortBy === field) {
      setSortAsc(prev => !prev)
    } else {
      setSortBy(field)
      setSortAsc(field === 'name')
    }
  }

  const isWildcard = search.includes('*') || search.includes('?')
  const savedDefaultPath = remoteDefaultPaths[storage] || loadDefaultPath(storage)
  const isCurrentDefault = savedDefaultPath !== '' && savedDefaultPath === currentPath
  const dynamicQuickDirs = useMemo(() => {
    const list = extractQuickDirectories(directoriesQ.data, storage)
    const entries: QuickDirectoryEntry[] = []
    const seen = new Set<string>()
    const add = (label: string, path: string) => {
      if (!path || seen.has(path)) return
      seen.add(path)
      entries.push({ label, path })
    }
    if (savedDefaultPath) add('默认路径', savedDefaultPath)
    add('根目录', '/')
    for (const d of list) add(d.label, d.path)
    if (list.length === 0) {
      add('媒体库 (/media)', '/media')
      add('下载目录 (/downloads)', '/downloads')
    }
    return entries
  }, [directoriesQ.data, storage, savedDefaultPath])

  // 递归渲染左侧目录树节点
  const renderTreeNodes = (parentPath: string, level: number): React.ReactNode => {
    const state = treeCache[`${storage}:${parentPath}`]
    if (!state || state.dirs.length === 0) return null
    return state.dirs.map(dir => {
      const expanded = Boolean(expandedDirs[dir.path])
      const active = currentPath === dir.path
      const nodeState = treeCache[`${storage}:${dir.path}`]
      return (
        <div key={dir.path}>
          <div
            role="button"
            tabIndex={0}
            aria-label={`目录 ${dir.name}`}
            aria-current={active ? 'location' : undefined}
            style={{ paddingLeft: `${8 + level * 14}px` }}
            className={cn(
              'h-[30px] pr-2 rounded-[6px] flex items-center gap-1 text-xs cursor-pointer select-none transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45',
              active
                ? 'bg-[var(--tile-selected-bg)] text-[var(--fg-primary)] font-medium'
                : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
            )}
            onClick={() => navigateTo(dir.path, dir.fileid)}
            onKeyDown={e => {
              if (e.target !== e.currentTarget) return
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault()
                navigateTo(dir.path, dir.fileid)
              }
            }}
          >
            <button
              type="button"
              aria-label={`${expanded ? '收起' : '展开'} ${dir.name}`}
              aria-expanded={expanded}
              title={`${expanded ? '收起' : '展开'} ${dir.name}`}
              onClick={e => {
                e.stopPropagation()
                const next = !expanded
                setExpandedDirs(prev => ({ ...prev, [dir.path]: next }))
                if (next && !nodeState?.loaded) {
                  void loadTreeNode(dir.path, dir.fileid)
                }
              }}
              className="h-5 w-5 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] shrink-0 cursor-pointer"
            >
              {expanded ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
            </button>
            {expanded ? (
              <FolderOpen className="h-3.5 w-3.5 text-[var(--status-warn)] shrink-0" />
            ) : (
              <Folder className="h-3.5 w-3.5 text-[var(--status-warn)] shrink-0" />
            )}
            <span className="truncate flex-1">{dir.name}</span>
          </div>
          {expanded && renderTreeNodes(dir.path, level + 1)}
        </div>
      )
    })
  }

  return (
    <div className="space-y-4">
      <PageTitle>文件管理</PageTitle>
      {/* 单张 12px 圆角 .mp-card 工作台壳 */}
      <div className="mp-card relative overflow-hidden flex flex-col">
        {/* 顶缘悬浮 2px 加载条（防止切路径下推抖动） */}
        {showTopBarLoader && (
          <div className="absolute top-0 left-0 right-0 h-[2px] bg-[var(--accent-soft)] overflow-hidden z-20">
            <div className="h-full w-1/3 bg-[var(--accent-primary)] animate-pulse" />
          </div>
        )}

        {/* 一级 52px 主工具栏 */}
        <div className="min-h-[52px] px-4 py-1.5 sm:py-0 border-b border-[var(--mp-hairline)] flex flex-wrap sm:flex-nowrap items-center gap-2.5 shrink-0">
          {/* 左：存储切换胶囊 */}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button
                type="button"
                className="h-8 max-sm:h-10 px-2.5 rounded-lg bg-[var(--surface-recessed)] border border-[var(--border-subtle)] hover:border-[var(--border-strong)] inline-flex items-center gap-1.5 text-[12.5px] font-medium text-[var(--fg-primary)] shrink-0 transition-colors cursor-pointer"
              >
                {storage === 'u115' ? (
                  <Cloud className="h-[15px] w-[15px] text-[var(--accent-text)] shrink-0" />
                ) : (
                  <HardDrive className="h-[15px] w-[15px] text-[var(--accent-text)] shrink-0" />
                )}
                <span>{currentStorageMeta.name}</span>
                <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              {storageOptions.map(opt => (
                <DropdownMenuItem key={opt.type} onSelect={() => switchStorage(opt.type)}>
                  {opt.type === 'u115' ? (
                    <Cloud className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                  ) : (
                    <HardDrive className="h-3.5 w-3.5 text-[var(--fg-secondary)]" />
                  )}
                  <span className="flex-1">{opt.name}</span>
                  {opt.type === storage && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>

          {/* 中：可编辑面包屑 / 路径直输栏（移动端独占一行避免被左右操作按钮挤压裁切） */}
          <div className="flex-1 min-w-0 max-sm:order-last max-sm:basis-full max-sm:w-full h-8 max-sm:h-10 rounded-lg bg-[var(--surface-recessed)] border border-[var(--border-subtle)] px-1.5 flex items-center gap-1 overflow-hidden">
            {editingPath ? (
              <form
                className="flex items-center gap-1 w-full"
                onSubmit={e => {
                  e.preventDefault()
                  navigateTo(pathDraft)
                }}
              >
                <input
                  autoFocus
                  value={pathDraft}
                  onChange={e => setPathDraft(e.target.value)}
                  onKeyDown={e => {
                    if (e.key === 'Escape') setEditingPath(false)
                  }}
                  placeholder="/media"
                  aria-label="输入要跳转的路径"
                  className="flex-1 min-w-0 bg-transparent px-1.5 text-xs font-mono text-[var(--fg-primary)] focus:outline-none"
                />
                <button
                  type="submit"
                  title="前往该路径"
                  aria-label="前往该路径"
                  className="h-6 w-6 max-sm:h-8 max-sm:w-8 mp-touch-target rounded-md inline-flex items-center justify-center bg-[var(--accent-soft)] text-[var(--accent-text)] hover:brightness-110 cursor-pointer shrink-0"
                >
                  <Check className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  onClick={() => setEditingPath(false)}
                  title="取消路径输入"
                  aria-label="取消路径输入"
                  className="h-6 w-6 max-sm:h-8 max-sm:w-8 mp-touch-target rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer shrink-0"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              </form>
            ) : (
              <>
                <button
                  type="button"
                  onClick={() => navigateTo('/')}
                  title="根目录"
                  aria-label="根目录"
                  className={cn(
                    'h-6 w-6 rounded-md inline-flex items-center justify-center shrink-0 transition-colors cursor-pointer',
                    currentPath === '/'
                      ? 'bg-[var(--bg-surface)] text-[var(--fg-primary)]'
                      : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  <Home className="h-3.5 w-3.5" />
                </button>

                <div
                  ref={breadcrumbScrollRef}
                  className="flex-1 min-w-0 flex items-center gap-0.5 overflow-x-auto mp-no-scrollbar text-xs"
                >
                  {breadcrumbs.map((bc, idx) => {
                    const isLast = idx === breadcrumbs.length - 1
                    return (
                      <React.Fragment key={bc.path}>
                        <span className="text-[var(--fg-muted)] px-0.5 select-none">/</span>
                        <button
                          type="button"
                          onClick={() => navigateTo(bc.path)}
                          className={cn(
                            'px-1.5 py-0.5 rounded-md whitespace-nowrap transition-colors cursor-pointer',
                            isLast
                              ? 'bg-[var(--bg-surface)] text-[var(--fg-primary)] font-medium'
                              : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          {bc.label}
                        </button>
                      </React.Fragment>
                    )
                  })}
                </div>

                <button
                  type="button"
                  onClick={() => {
                    setPathDraft(currentPath)
                    setEditingPath(true)
                  }}
                  title="输入路径跳转"
                  aria-label="输入路径跳转"
                  className="h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] shrink-0 cursor-pointer"
                >
                  <Pencil className="h-3 w-3" />
                </button>
              </>
            )}
          </div>

          {/* 右操作按钮组：排序 / 返回上级 / 新建文件夹 / 默认路径与快捷目录 */}
          <div className="flex items-center gap-1 shrink-0 max-sm:ml-auto">
            <Button
              size="icon"
              variant="ghost"
              className="max-sm:h-10 max-sm:w-10"
              onClick={() => toggleSort(sortBy === 'name' ? 'time' : 'name')}
              title={sortBy === 'name' ? '当前按名称排序，点击切按时间排序' : '当前按时间排序，点击切按名称排序'}
              aria-label={sortBy === 'name' ? '当前按名称排序，切换为按时间排序' : '当前按时间排序，切换为按名称排序'}
            >
              {sortBy === 'name' ? <ArrowDownAZ className="h-4 w-4" /> : <Clock className="h-4 w-4" />}
            </Button>

            {currentPath !== '/' && (
              <Button
                size="icon"
                variant="ghost"
                className="max-sm:h-10 max-sm:w-10"
                onClick={() => navigateTo(parentPathOf(currentPath))}
                title="返回上级目录"
                aria-label="返回上级目录"
              >
                <ArrowUp className="h-4 w-4" />
              </Button>
            )}

            <Button
              size="icon"
              variant="ghost"
              className="max-sm:h-10 max-sm:w-10"
              onClick={() => setMkdirOpen(true)}
              title="新建文件夹"
              aria-label="新建文件夹"
            >
              <FolderPlus className="h-4 w-4" />
            </Button>

            <Popover open={shortcutOpen} onOpenChange={setShortcutOpen}>
              <PopoverTrigger asChild>
                <Button
                  size="icon"
                  variant="ghost"
                  className={cn(
                    'max-sm:h-10 max-sm:w-10',
                    isCurrentDefault && 'text-[var(--accent-text)] bg-[var(--accent-soft)]',
                  )}
                  title="默认路径与快捷目录"
                  aria-label="默认路径与快捷目录"
                >
                  <Home className="h-4 w-4" />
                </Button>
              </PopoverTrigger>
              <PopoverContent align="end" className="w-72 space-y-3">
                <div className="space-y-2">
                  <div className="text-xs font-semibold text-[var(--fg-primary)]">
                    {currentStorageMeta.name} · 默认打开路径
                  </div>
                  <div className="flex items-center gap-1.5">
                    <Input
                      value={defaultPathDraft}
                      onChange={e => setDefaultPathDraft(e.target.value)}
                      placeholder="/downloads"
                      aria-label={`${currentStorageMeta.name}默认打开路径`}
                      className="h-7.5 text-xs font-mono"
                    />
                    <Button
                      size="xs"
                      variant="primary"
                      onClick={() => {
                        void persistDefaultPathRemote(storage, defaultPathDraft)
                        toast.success('已保存默认路径')
                      }}
                    >
                      保存
                    </Button>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <Button
                      size="xs"
                      variant="secondary"
                      className="flex-1"
                      onClick={() => {
                        setDefaultPathDraft(currentPath)
                        void persistDefaultPathRemote(storage, currentPath)
                        toast.success(`已设当前目录为默认：${currentPath}`)
                      }}
                    >
                      设为当前目录
                    </Button>
                    {savedDefaultPath && (
                      <Button
                        size="xs"
                        variant="ghost"
                        onClick={() => {
                          setDefaultPathDraft('')
                          void persistDefaultPathRemote(storage, '')
                          toast.info('已清除默认路径')
                        }}
                      >
                        清除
                      </Button>
                    )}
                  </div>
                </div>

                <div className="pt-2 border-t border-[var(--mp-hairline)] space-y-1 max-h-56 overflow-y-auto">
                  <div className="text-[11px] font-medium text-[var(--fg-muted)] px-1">快捷目录</div>
                  {dynamicQuickDirs.map(sc => (
                    <button
                      key={`${sc.label}-${sc.path}`}
                      type="button"
                      onClick={() => {
                        navigateTo(sc.path)
                        setShortcutOpen(false)
                      }}
                      className={cn(
                        'mp-tile w-full px-2.5 py-1.5 text-left flex items-center justify-between gap-2 text-xs cursor-pointer',
                        currentPath === sc.path && 'is-selected',
                      )}
                    >
                      <span className="font-medium text-[var(--fg-primary)] truncate">{sc.label}</span>
                      <span className="font-mono text-[11px] text-[var(--fg-muted)] truncate max-w-[140px]">
                        {sc.path}
                      </span>
                    </button>
                  ))}
                </div>
              </PopoverContent>
            </Popover>
          </div>
        </div>

        {/* 主体左右分栏 */}
        <div className="flex min-h-[540px] h-[calc(100dvh-180px-var(--safe-top)-var(--safe-bottom))] min-w-0">
          {/* 桌面左侧可折叠可拖拽目录树 */}
          {treeOpen && (
            <>
              <aside
                style={{ width: `${treeWidth}px` }}
                className="hidden md:flex flex-col shrink-0 bg-[var(--surface-recessed)] border-r border-[var(--mp-hairline)] overflow-hidden"
              >
                <div className="px-3 h-9 border-b border-[var(--mp-hairline)] flex items-center justify-between text-[11.5px] font-medium text-[var(--fg-muted)] shrink-0">
                  <span>目录结构</span>
                  <button
                    type="button"
                    onClick={() => void loadTreeNode('/')}
                    title="刷新目录树"
                    aria-label="刷新目录树"
                    className="h-6 w-6 rounded inline-flex items-center justify-center hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer"
                  >
                    <RefreshCw className="h-3 w-3" />
                  </button>
                </div>
                <div className="flex-1 overflow-y-auto p-1.5 space-y-0.5">
                  <div
                    role="button"
                    tabIndex={0}
                    aria-current={currentPath === '/' ? 'location' : undefined}
                    onClick={() => navigateTo('/')}
                    onKeyDown={e => {
                      if (e.target !== e.currentTarget) return
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        navigateTo('/')
                      }
                    }}
                    className={cn(
                      'h-[30px] px-2 rounded-[6px] flex items-center gap-1.5 text-xs cursor-pointer select-none transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45',
                      currentPath === '/'
                        ? 'bg-[var(--tile-selected-bg)] text-[var(--fg-primary)] font-medium'
                        : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)]',
                    )}
                  >
                    <Home className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />
                    <span className="truncate">{currentStorageMeta.name} (/)</span>
                  </div>
                  {renderTreeNodes('/', 1)}
                </div>
              </aside>

              {/* 5px 拖拽调宽分隔条（Pointer Events + 键盘左右键调宽，200~480px） */}
              <div
                role="separator"
                aria-orientation="vertical"
                aria-label="调节目录树宽度"
                aria-valuemin={200}
                aria-valuemax={480}
                aria-valuenow={treeWidth}
                tabIndex={0}
                onPointerDown={e => {
                  e.preventDefault()
                  draggingTreeRef.current = { startX: e.clientX, startW: treeWidth, pointerId: e.pointerId }
                  e.currentTarget.setPointerCapture?.(e.pointerId)
                  document.body.style.cursor = 'col-resize'
                  document.body.style.userSelect = 'none'
                }}
                onPointerMove={e => {
                  if (!draggingTreeRef.current || draggingTreeRef.current.pointerId !== e.pointerId) return
                  const delta = e.clientX - draggingTreeRef.current.startX
                  const next = Math.max(200, Math.min(480, draggingTreeRef.current.startW + delta))
                  setTreeWidth(next)
                }}
                onPointerUp={e => {
                  if (draggingTreeRef.current?.pointerId === e.pointerId) {
                    if (e.currentTarget.hasPointerCapture?.(e.pointerId)) {
                      e.currentTarget.releasePointerCapture?.(e.pointerId)
                    }
                    stopTreeDrag()
                  }
                }}
                onPointerCancel={stopTreeDrag}
                onLostPointerCapture={stopTreeDrag}
                onKeyDown={e => {
                  if (e.key === 'ArrowLeft') {
                    e.preventDefault()
                    setTreeWidth(w => Math.max(200, w - 16))
                  } else if (e.key === 'ArrowRight') {
                    e.preventDefault()
                    setTreeWidth(w => Math.min(480, w + 16))
                  } else if (e.key === 'Home') {
                    e.preventDefault()
                    setTreeWidth(200)
                  } else if (e.key === 'End') {
                    e.preventDefault()
                    setTreeWidth(480)
                  }
                }}
                title="拖动或使用左右方向键调节目录树宽度"
                className="hidden md:flex w-[5px] -ml-[2px] cursor-col-resize touch-none items-center justify-center group z-10 shrink-0 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45"
              >
                <div className="h-full w-[2px] bg-transparent group-hover:bg-[var(--accent-primary)] group-focus-visible:bg-[var(--accent-primary)] transition-colors" />
              </div>
            </>
          )}

          {/* 右侧文件舞台 */}
          <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
            {/* 二级 48px 子工具栏 */}
            <div className="min-h-[48px] px-4 py-2 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2 shrink-0">
              <div className="flex items-center gap-1.5 flex-wrap flex-1 min-w-0">
                {/* 目录树显隐键 */}
                <button
                  type="button"
                  onClick={() => setTreeOpen(prev => !prev)}
                  title={treeOpen ? '收起目录树' : '展开目录树'}
                  aria-label={treeOpen ? '收起目录树' : '展开目录树'}
                  aria-pressed={treeOpen}
                  className={cn(
                    'hidden md:inline-flex h-8 w-8 rounded-lg items-center justify-center border transition-colors cursor-pointer shrink-0',
                    treeOpen
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
                      : 'bg-[var(--surface-recessed)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                  )}
                >
                  <PanelLeft className="h-4 w-4" />
                </button>

                {/* 名称过滤框（支持 * / ? 通配符） */}
                <div className="relative flex-1 max-w-[260px] min-w-[140px]">
                  {isWildcard ? (
                    <Asterisk className="h-3.5 w-3.5 text-[var(--accent-text)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                  ) : (
                    <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                  )}
                  <Input
                    value={search}
                    onChange={e => setSearch(e.target.value)}
                    placeholder="过滤名称（支持 * 通配符）..."
                    aria-label="按名称过滤当前目录（支持 * 与 ? 通配符）"
                    className="pl-8 h-8 max-sm:h-10 text-xs"
                  />
                </div>

                {/* 大小写敏感开关 */}
                <button
                  type="button"
                  onClick={() => setCaseSensitive(prev => !prev)}
                  title={caseSensitive ? '区分大小写（已开启）' : '忽略大小写'}
                  aria-label="区分大小写"
                  aria-pressed={caseSensitive}
                  className={cn(
                    'h-8 w-8 max-sm:h-10 max-sm:w-10 rounded-lg inline-flex items-center justify-center border transition-colors cursor-pointer shrink-0',
                    caseSensitive
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
                      : 'bg-transparent text-[var(--fg-muted)] border-transparent hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  <CaseSensitive className="h-4 w-4" />
                </button>

                {/* 目录统计文案 */}
                <span className="text-xs text-[var(--fg-muted)] tabular-nums ml-1 hidden sm:inline">
                  {statsText}
                </span>

                {/* 115 网盘账号与余量胶囊 */}
                {storage === 'u115' && u115UsageQ.data?.configured && (
                  <div className="hidden lg:inline-flex items-center gap-1.5 ml-2 px-2 py-0.5 rounded-md bg-[var(--surface-recessed)] border border-[var(--mp-hairline)] text-[11px] text-[var(--fg-secondary)]">
                    <Cloud className="h-3 w-3 text-[var(--accent-text)] shrink-0" />
                    {u115UsageQ.data.user_name && (
                      <span className="font-medium text-[var(--fg-primary)] max-w-[110px] truncate mp-privacy">
                        {u115UsageQ.data.user_name}
                      </span>
                    )}
                    {u115UsageQ.data.vip_level && (
                      <span className="px-1 rounded bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px]">
                        {u115UsageQ.data.vip_level}
                      </span>
                    )}
                    {(u115UsageQ.data.total || 0) > 0 && (
                      <span className="tabular-nums text-[var(--fg-muted)]">
                        剩余 {u115UsageQ.data.remain_format || formatBytes(u115UsageQ.data.available || 0)} /{' '}
                        {u115UsageQ.data.total_format || formatBytes(u115UsageQ.data.total || 0)}
                      </span>
                    )}
                  </div>
                )}
              </div>

              {/* 右侧多选批量操作 / 常规操作 */}
              <div className="flex items-center gap-1.5 shrink-0 flex-wrap">
                {multiSelectMode ? (
                  <>
                    <Button
                      size="xs"
                      variant="ghost"
                      onClick={() => {
                        if (allFilteredSelected) {
                          setSelectedPaths({})
                        } else {
                          const next: Record<string, FileItem> = {}
                          for (const i of filteredItems) next[i.path] = i
                          setSelectedPaths(next)
                        }
                      }}
                    >
                      {allFilteredSelected ? '取消全选' : '全选'}
                    </Button>
                    {selectedArray.length > 0 && (
                      <>
                        <Badge tone="neutral">已选 {selectedArray.length} 项</Badge>
                        <Button size="xs" variant="secondary" onClick={() => openScrapeDialog(selectedArray)}>
                          <Sparkles className="h-3 w-3" />
                          批量刮削
                        </Button>
                        <Button size="xs" variant="primary" onClick={() => openTransferDialog(selectedArray)}>
                          <Wand2 className="h-3 w-3" />
                          批量整理
                        </Button>
                        <Button size="xs" variant="danger" onClick={() => setDeleteTargets(selectedArray)}>
                          <Trash2 className="h-3 w-3" />
                          删除
                        </Button>
                      </>
                    )}
                    <Button
                      size="xs"
                      variant="ghost"
                      onClick={() => {
                        setMultiSelectMode(false)
                        setSelectedPaths({})
                      }}
                    >
                      完成
                    </Button>
                  </>
                ) : (
                  <>
                    <Button
                      size="icon"
                      variant="ghost"
                      className="max-sm:h-10 max-sm:w-10"
                      onClick={() => {
                        void listQ.refetch()
                        if (storage === 'u115') void u115UsageQ.refetch()
                      }}
                      title="刷新目录"
                      aria-label="刷新目录"
                    >
                      <RefreshCw className={cn('h-3.5 w-3.5', listQ.isFetching && 'animate-spin')} />
                    </Button>
                    <Button
                      size="sm"
                      variant="secondary"
                      className="max-sm:h-10"
                      onClick={() => setMultiSelectMode(true)}
                    >
                      <CheckSquare className="h-3.5 w-3.5" />
                      多选
                    </Button>
                  </>
                )}
              </div>
            </div>

            {/* 桌面 36px 常驻列头（切路径保持挂载不闪烁） */}
            <div className="hidden sm:flex h-9 px-4 border-b border-[var(--mp-hairline)] items-center gap-3 text-[11.5px] font-medium text-[var(--fg-muted)] shrink-0 select-none">
              <button
                type="button"
                onClick={() => toggleSort('name')}
                className="flex-1 min-w-0 text-left hover:text-[var(--fg-primary)] transition-colors cursor-pointer inline-flex items-center gap-1"
              >
                名称
                {sortBy === 'name' &&
                  (sortAsc ? <ArrowUp className="h-3 w-3 shrink-0" /> : <ArrowDown className="h-3 w-3 shrink-0" />)}
              </button>
              <div className="w-[100px] text-right shrink-0">大小</div>
              <button
                type="button"
                onClick={() => toggleSort('time')}
                className="w-[144px] text-right shrink-0 hover:text-[var(--fg-primary)] transition-colors cursor-pointer inline-flex items-center justify-end gap-1"
              >
                修改时间
                {sortBy === 'time' &&
                  (sortAsc ? <ArrowUp className="h-3 w-3 shrink-0" /> : <ArrowDown className="h-3 w-3 shrink-0" />)}
              </button>
              <div className="w-[100px] text-right shrink-0">操作</div>
            </div>

            {/* 文件列表内容舞台 */}
            <div className="flex-1 overflow-y-auto relative">
              {listQ.isLoading && !listQ.data ? (
                <div className="p-4 space-y-2">
                  {Array.from({ length: 8 }).map((_, i) => (
                    <Skeleton key={i} className="h-9 w-full rounded-lg" />
                  ))}
                </div>
              ) : listQ.isError && !listQ.isPlaceholderData ? (
                <EmptyState
                  icon={<Cloud className="h-8 w-8 text-[var(--status-err)]" />}
                  title="读取目录失败"
                  description={listQ.error instanceof Error ? listQ.error.message : '无法获取目录列表，请稍后重试'}
                  action={
                    <Button size="sm" variant="secondary" onClick={() => void listQ.refetch()}>
                      <RefreshCw className="h-3.5 w-3.5" /> 重新加载
                    </Button>
                  }
                />
              ) : filteredItems.length === 0 ? (
                <EmptyState
                  icon={storage === 'u115' ? <Cloud className="h-8 w-8" /> : <Folder className="h-8 w-8" />}
                  title={
                    storage === 'u115' && u115UsageQ.data && !u115UsageQ.data.configured
                      ? '尚未完成 115 网盘授权'
                      : rawItems.length === 0
                        ? '当前目录为空'
                        : '无匹配文件'
                  }
                  description={
                    storage === 'u115' && u115UsageQ.data && !u115UsageQ.data.configured
                      ? '请前往「设定 → 存储与目录」完成 115 Open 授权后再浏览云盘目录'
                      : currentPath
                  }
                />
              ) : (
                <div className={cn('transition-opacity duration-150', listQ.isPlaceholderData && 'opacity-65')}>
                  {visibleItems.map((item, idx) => {
                    const checked = Boolean(selectedPaths[item.path])
                    const vis = getFileVisual(item)
                    const isImg = isImageFileItem(item)
                    const isLocalFile = item.type === 'file' && (item.storage || storage || 'local').toLowerCase() === 'local'
                    const infoActive = infoTarget?.path === item.path
                    const downloading = downloadingPath === item.path
                    const openRowItem = () => {
                      if (item.type === 'dir') {
                        navigateTo(item.path, item.fileid)
                      } else if (isImg && isLocalFile) {
                        setImagePreviewTarget(item)
                      } else {
                        setInfoTarget(item)
                      }
                    }
                    // 行内次要动作：桌面收进「更多」菜单，移动端与整理/刮削一并列出
                    const secondaryActions: RowAction[] = [
                      ...(item.type === 'file'
                        ? [{ key: 'info', label: '文件信息', icon: <Info />, onSelect: () => setInfoTarget(item) }]
                        : []),
                      ...(isImg && isLocalFile
                        ? [{ key: 'preview', label: '预览图片', icon: <Eye />, onSelect: () => setImagePreviewTarget(item) }]
                        : []),
                      ...(isLocalFile
                        ? [
                            {
                              key: 'download',
                              label: downloading ? '正在下载…' : '下载文件',
                              icon: downloading ? <Loader2 className="animate-spin" /> : <Download />,
                              disabled: downloading,
                              onSelect: () => void handleDownloadFile(item),
                            },
                          ]
                        : []),
                      { key: 'recognize', label: '识别媒体', icon: <ScanSearch />, onSelect: () => void handleRecognize(item) },
                      {
                        key: 'rename',
                        label: '重命名',
                        icon: <Pencil />,
                        onSelect: () => {
                          setRenameTarget(item)
                          setRenameDraft(item.name)
                        },
                      },
                    ]
                    const renderActionItems = (actions: RowAction[]) =>
                      actions.map(a => (
                        <DropdownMenuItem key={a.key} disabled={a.disabled} onSelect={a.onSelect}>
                          {a.icon}
                          {a.label}
                        </DropdownMenuItem>
                      ))
                    const deleteMenuItem = (
                      <DropdownMenuItem danger onSelect={() => setDeleteTargets([item])}>
                        <Trash2 />
                        删除
                      </DropdownMenuItem>
                    )
                    return (
                      <div
                        key={item.path}
                        role="button"
                        tabIndex={0}
                        aria-label={item.type === 'dir' ? `打开目录 ${item.name}` : `查看文件 ${item.name}`}
                        onClick={e => {
                          if (multiSelectMode) {
                            handleRowSelect(item, idx, e.shiftKey)
                            return
                          }
                          openRowItem()
                        }}
                        onKeyDown={e => {
                          if (e.target !== e.currentTarget) return
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            if (multiSelectMode) {
                              handleRowSelect(item, idx, e.shiftKey)
                            } else {
                              openRowItem()
                            }
                          }
                        }}
                        className={cn(
                          'h-[44px] px-4 border-b border-[var(--mp-hairline)] flex items-center gap-3 transition-colors group cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--accent-primary)]/45',
                          checked || infoActive ? 'bg-[var(--tile-selected-bg)]' : 'hover:bg-[var(--tile-bg)]',
                          multiSelectMode && 'select-none',
                        )}
                      >
                        {/* 左侧图标 / 多选框 + 文件名 */}
                        <div className="flex items-center gap-2.5 min-w-0 flex-1">
                          {multiSelectMode ? (
                            <Checkbox
                              checked={checked}
                              onClick={e => e.stopPropagation()}
                              onCheckedChange={() => handleRowSelect(item, idx, false)}
                            />
                          ) : (
                            <span
                              className={cn(
                                'h-[26px] w-[26px] rounded-[7px] inline-flex items-center justify-center shrink-0',
                                vis.boxClass,
                              )}
                            >
                              {vis.icon}
                            </span>
                          )}

                          <button
                            type="button"
                            onClick={e => {
                              if (multiSelectMode) return
                              e.stopPropagation()
                              openRowItem()
                            }}
                            title={item.name}
                            className="min-w-6 min-h-6 max-w-full inline-flex items-center text-left text-[13.5px] text-[var(--fg-primary)] group-hover:text-[var(--accent-text)] cursor-pointer transition-colors"
                          >
                            <span className="truncate">{item.name}</span>
                          </button>

                          {item.type !== 'dir' && item.pickcode && (
                            <span className="hidden xl:inline-flex rounded px-1.5 py-0.5 text-[11px] font-mono text-[var(--fg-muted)] bg-[var(--surface-recessed)] shrink-0">
                              {item.pickcode}
                            </span>
                          )}
                        </div>

                        {/* 大小 */}
                        <div className="hidden sm:block w-[100px] text-right text-xs tabular-nums text-[var(--fg-muted)] shrink-0">
                          {item.type === 'dir' ? '—' : formatBytes(item.size)}
                        </div>

                        {/* 修改时间 */}
                        <div className="hidden sm:block w-[144px] text-right text-xs tabular-nums text-[var(--fg-muted)] shrink-0">
                          {formatCompactDate(item.modify_time)}
                        </div>

                        {/* 桌面行右操作：手动整理 / 原地刮削 + 「更多」菜单（hover 或键盘聚焦时显示） */}
                        <div
                          onClick={e => e.stopPropagation()}
                          className={cn(
                            'hidden sm:flex w-[100px] items-center justify-end gap-0.5 shrink-0 opacity-100 [@media(hover:hover)]:opacity-65 [@media(hover:hover)]:group-hover:opacity-100 [@media(hover:hover)]:group-focus-within:opacity-100 [@media(hover:hover)]:has-[[data-state=open]]:opacity-100 transition-opacity duration-150',
                            infoActive && '[@media(hover:hover)]:opacity-100',
                          )}
                        >
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            onClick={e => {
                              e.stopPropagation()
                              openTransferDialog([item])
                            }}
                            title={`手动整理 ${item.name}`}
                            aria-label={`手动整理 ${item.name}`}
                            className="text-[var(--accent-text)] hover:text-[var(--accent-text)] hover:bg-[var(--accent-soft)]"
                          >
                            <Wand2 className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            onClick={e => {
                              e.stopPropagation()
                              openScrapeDialog([item])
                            }}
                            title={`原地刮削 ${item.name}`}
                            aria-label={`原地刮削 ${item.name}`}
                          >
                            <Sparkles className="h-3.5 w-3.5" />
                          </Button>
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <Button
                                size="icon-sm"
                                variant="ghost"
                                title={`更多操作：${item.name}`}
                                aria-label={`更多操作：${item.name}`}
                                className="data-[state=open]:bg-[var(--tile-hover-bg)] data-[state=open]:text-[var(--fg-primary)]"
                              >
                                <MoreVertical className="h-3.5 w-3.5" />
                              </Button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end">
                              {renderActionItems(secondaryActions)}
                              <DropdownMenuSeparator />
                              {deleteMenuItem}
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </div>

                        {/* 移动端三点操作菜单 */}
                        <div className="sm:hidden shrink-0" onClick={e => e.stopPropagation()}>
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <button
                                type="button"
                                title={`更多操作：${item.name}`}
                                aria-label={`更多操作：${item.name}`}
                                className="h-10 w-10 -mr-2 rounded-lg inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45 cursor-pointer"
                              >
                                <MoreVertical className="h-4 w-4" />
                              </button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end">
                              <DropdownMenuItem onSelect={() => openTransferDialog([item])}>
                                <Wand2 />
                                手动整理
                              </DropdownMenuItem>
                              <DropdownMenuItem onSelect={() => openScrapeDialog([item])}>
                                <Sparkles />
                                原地刮削
                              </DropdownMenuItem>
                              <DropdownMenuSeparator />
                              {renderActionItems(secondaryActions)}
                              <DropdownMenuSeparator />
                              {deleteMenuItem}
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </div>
                      </div>
                    )
                  })}
                  {remainingItems > 0 && (
                    <div className="py-3 flex justify-center border-b border-[var(--mp-hairline)]">
                      <Button
                        size="sm"
                        variant="secondary"
                        onClick={() => setVisibleCount(c => c + 100)}
                      >
                        加载更多（剩余 {remainingItems} 项）
                      </Button>
                    </div>
                  )}
                </div>
              )}
            </div>
          </div>
        </div>
      </div>

      {/* 新建目录弹窗 */}
      <Dialog open={mkdirOpen} onOpenChange={setMkdirOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>新建文件夹</DialogTitle>
            <DialogDescription className="font-mono">{currentPath}</DialogDescription>
          </DialogHeader>
          <DialogBody>
            <Label>文件夹名称</Label>
            <Input
              autoFocus
              value={newDirName}
              onChange={e => setNewDirName(e.target.value)}
              placeholder="Season 01"
              onKeyDown={e => {
                if (e.key === 'Enter' && newDirName.trim()) mkdirMut.mutate()
              }}
            />
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setMkdirOpen(false)}>
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={!newDirName.trim()}
              loading={mkdirMut.isPending}
              onClick={() => mkdirMut.mutate()}
            >
              创建
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 重命名弹窗（补齐自动识别推荐名 GET transfer/name） */}
      <Dialog open={Boolean(renameTarget)} onOpenChange={open => (!open ? setRenameTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>重命名</DialogTitle>
            <DialogDescription className="font-mono truncate">{renameTarget?.path}</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-2.5">
            <div>
              <Label>新名称</Label>
              <Input
                autoFocus
                value={renameDraft}
                onChange={e => setRenameDraft(e.target.value)}
                onKeyDown={e => {
                  if (e.key === 'Enter' && renameDraft.trim()) renameMut.mutate()
                }}
              />
            </div>
          </DialogBody>
          <DialogFooter className="justify-between">
            <Button
              variant="secondary"
              size="sm"
              loading={autoNaming}
              disabled={renameMut.isPending}
              onClick={() => void handleAutoRenameSuggest()}
            >
              <Sparkles className="h-3.5 w-3.5" />
              自动识别推荐名
            </Button>
            <div className="flex items-center gap-2">
              <Button variant="ghost" size="sm" onClick={() => setRenameTarget(null)}>
                取消
              </Button>
              <Button
                variant="primary"
                size="sm"
                disabled={!renameDraft.trim() || renameDraft.trim() === renameTarget?.name}
                loading={renameMut.isPending}
                onClick={() => renameMut.mutate()}
              >
                确认重命名
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 永久删除高危确认弹窗（删除目录或批量 ≥2 项要求输入「删除」防误触） */}
      {(() => {
        const dirCount = deleteTargets.filter(t => t.type === 'dir').length
        const targetStorageKey = (deleteTargets[0]?.storage || storage || 'local').toLowerCase()
        const storageLabel = targetStorageKey === 'u115' ? '115 网盘' : currentStorageMeta.name
        const previewPaths = deleteTargets
          .slice(0, 3)
          .map(t => t.path)
          .join('、')
        const impacts: React.ReactNode[] = [
          `目标存储：${storageLabel}（共 ${deleteTargets.length} 项），删除后不可恢复`,
        ]
        if (dirCount > 0) {
          impacts.push(`包含 ${dirCount} 个文件夹，其下全部子目录与文件将被一并永久清除`)
        }
        if (previewPaths) {
          impacts.push(
            <span className="text-xs break-all">
              <span className="font-mono">{previewPaths}</span>
              {deleteTargets.length > 3 ? <span className="tabular-nums">{` 等 ${deleteTargets.length} 项`}</span> : ''}
            </span>,
          )
        }
        const needPhrase = dirCount > 0 || deleteTargets.length >= 2
        return (
          <DangerConfirmDialog
            open={deleteTargets.length > 0}
            onOpenChange={open => (!open ? setDeleteTargets([]) : undefined)}
            title={
              deleteTargets.length === 1
                ? `永久删除「${deleteTargets[0].name}」？`
                : `永久删除所选 ${deleteTargets.length} 项？`
            }
            description={`即将从「${storageLabel}」直接永久删除所选内容，无法从回收站还原。`}
            impacts={impacts}
            confirmPhrase={needPhrase ? '删除' : undefined}
            confirmText={
              deleteTargets.length === 1
                ? dirCount > 0
                  ? '永久删除目录'
                  : '永久删除文件'
                : `永久删除 ${deleteTargets.length} 项`
            }
            loading={deleteMut.isPending}
            onConfirm={() => deleteMut.mutate(deleteTargets)}
          />
        )
      })()}

      {/* 识别结果弹窗 */}
      <Dialog open={Boolean(recognizeTarget)} onOpenChange={open => (!open ? setRecognizeTarget(null) : undefined)}>
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>媒体识别结果</DialogTitle>
            <DialogDescription className="font-mono truncate">{recognizeTarget?.name}</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            {recognizing ? (
              <div className="space-y-2">
                <Skeleton className="h-16 w-full rounded-lg" />
                <Skeleton className="h-24 w-full rounded-lg" />
              </div>
            ) : !recognizeData ? (
              <EmptyState title="未返回识别信息" />
            ) : (
              <>
                {recognizeData.media_info && (
                  <div className="mp-well p-3.5 flex items-start gap-3">
                    {recognizeData.media_info.poster_path && (
                      <img
                        src={recognizeData.media_info.poster_path}
                        alt={recognizeData.media_info.title || ''}
                        loading="lazy"
                        decoding="async"
                        className="w-16 aspect-[2/3] rounded-lg object-cover shrink-0 border border-[var(--mp-hairline)]"
                      />
                    )}
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex items-center gap-2 flex-wrap">
                        <span className="text-[15px] font-semibold text-[var(--fg-primary)]">
                          {recognizeData.media_info.title || '未匹配 TMDB'}
                        </span>
                        {recognizeData.media_info.year && (
                          <Badge tone="neutral">{recognizeData.media_info.year}</Badge>
                        )}
                        {recognizeData.media_info.type && (
                          <Badge tone="accent">{recognizeData.media_info.type}</Badge>
                        )}
                        {recognizeData.media_info.tmdb_id && (
                          <Badge tone="ok" className="font-mono">
                            TMDB #{recognizeData.media_info.tmdb_id}
                          </Badge>
                        )}
                      </div>
                      {recognizeData.media_info.overview && (
                        <p className="text-xs text-[var(--fg-secondary)] line-clamp-3 leading-5">
                          {recognizeData.media_info.overview}
                        </p>
                      )}
                    </div>
                  </div>
                )}

                {recognizeData.meta_info && (
                  <div className="mp-well p-3.5 grid grid-cols-2 gap-2.5 text-xs">
                    <div>
                      <span className="text-[var(--fg-muted)]">解析标题：</span>
                      <span className="text-[var(--fg-primary)] font-medium">
                        {recognizeData.meta_info.title || '—'}
                      </span>
                    </div>
                    <div>
                      <span className="text-[var(--fg-muted)]">季集：</span>
                      <span className="tabular-nums text-[var(--accent-text)]">
                        {recognizeData.meta_info.season_episode || '—'}
                      </span>
                    </div>
                    <div>
                      <span className="text-[var(--fg-muted)]">分辨率 / 媒介：</span>
                      <span className="text-[var(--fg-secondary)]">
                        {[recognizeData.meta_info.resource_pix, recognizeData.meta_info.resource_type]
                          .filter(Boolean)
                          .join(' · ') || '—'}
                      </span>
                    </div>
                    <div>
                      <span className="text-[var(--fg-muted)]">制作组：</span>
                      <span className="text-[var(--fg-secondary)]">
                        {recognizeData.meta_info.resource_team || recognizeData.meta_info.release_group || '—'}
                      </span>
                    </div>
                  </div>
                )}
              </>
            )}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setRecognizeTarget(null)}>
              关闭
            </Button>
            {recognizeTarget && (
              <>
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() => {
                    const target = recognizeTarget
                    const tmdbHint = recognizeData?.media_info?.tmdb_id
                      ? String(recognizeData.media_info.tmdb_id)
                      : ''
                    const typeHint = recognizeData?.media_info?.type || ''
                    setRecognizeTarget(null)
                    openScrapeDialog([target], tmdbHint, typeHint)
                  }}
                >
                  <Sparkles className="h-3.5 w-3.5" />
                  原地刮削
                </Button>
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => {
                    const target = recognizeTarget
                    const tmdbHint = recognizeData?.media_info?.tmdb_id
                      ? String(recognizeData.media_info.tmdb_id)
                      : ''
                    const typeHint = recognizeData?.media_info?.type || ''
                    setRecognizeTarget(null)
                    openTransferDialog([target], tmdbHint, typeHint)
                  }}
                >
                  <Wand2 className="h-3.5 w-3.5" />
                  去手动整理
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 图片内联预览弹窗（带认证 fetch 转 Blob URL，杜绝 <img> 401） */}
      <Dialog
        open={Boolean(imagePreviewTarget)}
        onOpenChange={open => (!open ? setImagePreviewTarget(null) : undefined)}
      >
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle className="truncate">{imagePreviewTarget?.name || '图片预览'}</DialogTitle>
            <DialogDescription className="font-mono truncate">
              {imagePreviewTarget?.path}
              {imagePreviewTarget?.size ? ` · ${formatBytes(imagePreviewTarget.size)}` : ''}
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="flex items-center justify-center min-h-[260px] bg-[var(--surface-recessed)]/50">
            {imagePreviewLoading ? (
              <div className="flex items-center gap-2 text-xs text-[var(--fg-muted)]">
                <Loader2 className="h-4 w-4 animate-spin" />
                正在加载图片预览...
              </div>
            ) : imagePreviewError ? (
              <EmptyState icon={<FileImage className="h-8 w-8" />} title="无法预览图片" description={imagePreviewError} />
            ) : imagePreviewUrl ? (
              <img
                src={imagePreviewUrl}
                alt={imagePreviewTarget?.name || '图片预览'}
                className="max-h-[62vh] max-w-full rounded-lg object-contain border border-[var(--mp-hairline)]"
              />
            ) : null}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setImagePreviewTarget(null)}>
              关闭
            </Button>
            {imagePreviewTarget && (
              <Button
                variant="primary"
                size="sm"
                loading={downloadingPath === imagePreviewTarget.path}
                onClick={() => void handleDownloadFile(imagePreviewTarget)}
              >
                <Download className="h-3.5 w-3.5" />
                下载原图
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 文件信息侧栏（名称/大小/完整路径/修改时间 + 常用操作） */}
      <FileInfoDrawer
        item={infoTarget}
        storageName={
          storageOptions.find(s => s.type === (infoTarget?.storage || storage).toLowerCase())?.name ||
          currentStorageMeta.name
        }
        isLocalFile={
          infoTarget?.type === 'file' && (infoTarget.storage || storage || 'local').toLowerCase() === 'local'
        }
        downloading={Boolean(infoTarget) && downloadingPath === infoTarget?.path}
        onOpenChange={open => {
          if (!open) setInfoTarget(null)
        }}
        onTransfer={it => {
          setInfoTarget(null)
          openTransferDialog([it])
        }}
        onScrape={it => {
          setInfoTarget(null)
          openScrapeDialog([it])
        }}
        onRecognize={it => {
          setInfoTarget(null)
          void handleRecognize(it)
        }}
        onRename={it => {
          setInfoTarget(null)
          setRenameTarget(it)
          setRenameDraft(it.name)
        }}
        onDownload={it => void handleDownloadFile(it)}
        onDelete={it => {
          setInfoTarget(null)
          setDeleteTargets([it])
        }}
      />

      {/* 通用全功能手动整理弹窗（含右侧实时重命名预览） */}
      <ReorganizeDialog
        open={transferOpen}
        onOpenChange={setTransferOpen}
        items={transferItems.map(it => ({
          storage: it.storage || storage,
          path: it.path,
          fileid: it.fileid || '',
          name: it.name,
          type: it.type,
        }))}
        defaultStorage="u115"
        defaultTargetPath="/media"
        defaultTmdbId={transferDefaultTmdbId}
        defaultMediaType={transferDefaultMediaType}
        onSuccess={() => {
          setSelectedPaths({})
          void queryClient.invalidateQueries({ queryKey: ['storage', 'list', storage, currentPath] })
        }}
      />

      {/* 独立原地刮削弹窗（调用 POST media/scrape/{storage} 原地生成 NFO/海报，不移动文件） */}
      <ScrapeDialog
        open={scrapeOpen}
        onOpenChange={setScrapeOpen}
        items={scrapeItems}
        storage={storage}
        defaultTmdbId={scrapeDefaultTmdbId}
        defaultMediaType={scrapeDefaultMediaType}
        onSuccess={() => {
          setSelectedPaths({})
          void queryClient.invalidateQueries({ queryKey: ['storage', 'list', storage, currentPath] })
        }}
      />
    </div>
  )
}
