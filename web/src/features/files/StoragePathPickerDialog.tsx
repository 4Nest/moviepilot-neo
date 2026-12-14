import { useEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query'
import {
  ArrowUp,
  Check,
  ChevronRight,
  Cloud,
  Folder,
  FolderOpen,
  FolderPlus,
  HardDrive,
  Home,
  Loader2,
  RefreshCw,
  Search,
  Sparkles,
  X,
} from 'lucide-react'
import {
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  Input,
  Select,
  Skeleton,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { FileItem } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'

export interface PathPickerStorageOption {
  value: string
  label: string
}

export interface PathPickerPreset {
  value: string
  label: string
  storage?: string
}

export interface StoragePathPickerDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  storage: string
  initialPath?: string
  storageOptions: PathPickerStorageOption[]
  presets?: PathPickerPreset[]
  title?: string
  description?: string
  allowClear?: boolean
  onSelect: (result: { storage: string; path: string }) => void
}

function normalizeBrowsePath(p?: string): string {
  const raw = (p || '').trim().replace(/\\/g, '/')
  if (!raw || raw === '/') return '/'
  const prefixed = raw.startsWith('/') ? raw : `/${raw}`
  return prefixed.replace(/\/+$/, '') || '/'
}

function parentDirOf(p: string): string {
  const norm = normalizeBrowsePath(p)
  if (norm === '/') return '/'
  const idx = norm.lastIndexOf('/')
  return idx <= 0 ? '/' : norm.slice(0, idx)
}

function formatPresetChipLabel(preset: PathPickerPreset): string {
  const shortTitle = preset.label.split(' (')[0]?.trim()
  const norm = normalizeBrowsePath(preset.value)
  const parts = norm.split('/').filter(Boolean)
  const tail = parts.length > 2 ? `…/${parts.slice(-2).join('/')}` : norm
  return shortTitle && shortTitle !== preset.value ? `${shortTitle} · ${tail}` : tail
}

/**
 * 通用存储目录选择器弹窗（对齐 FilesPage 单壳工作台美学，零套娃、切目录零闪烁）：
 * - 真实调用 `POST /api/v1/storage/list` 浏览本地存储、115 网盘与其他已配置存储；
 * - 仅展示归属当前存储的快捷目录，支持面包屑、返回上级、单击选中/双击进入与原地新建文件夹。
 */
export function StoragePathPickerDialog({
  open,
  onOpenChange,
  storage,
  initialPath = '/',
  storageOptions,
  presets = [],
  title = '选择目标目录',
  description = '浏览本地存储或 115 网盘目录，单击选中文件夹，双击进入下级目录。',
  allowClear = true,
  onSelect,
}: StoragePathPickerDialogProps) {
  const selectableStorages = useMemo(() => {
    const list = storageOptions.filter(o => o.value !== '')
    if (list.length === 0) {
      return [
        { value: 'local', label: '本地存储' },
        { value: 'u115', label: '115 网盘' },
      ]
    }
    return list
  }, [storageOptions])

  const resolveInitialStorage = () => {
    const clean = (storage || '').trim().toLowerCase()
    if (clean && selectableStorages.some(s => s.value === clean)) return clean
    return selectableStorages[0]?.value || 'local'
  }

  const privacyMode = useUIStore(s => s.privacyMode)
  const breadcrumbScrollRef = useRef<HTMLDivElement | null>(null)
  const [activeStorage, setActiveStorage] = useState<string>(resolveInitialStorage)
  const [currentPath, setCurrentPath] = useState<string>('/')
  const [currentFileId, setCurrentFileId] = useState<string>('')
  const [selectedPath, setSelectedPath] = useState<string>('/')
  const [search, setSearch] = useState('')
  const [creatingDir, setCreatingDir] = useState(false)
  const [newDirName, setNewDirName] = useState('')

  useEffect(() => {
    const el = breadcrumbScrollRef.current
    if (el) {
      el.scrollLeft = el.scrollWidth
    }
  }, [open, currentPath, activeStorage])

  useEffect(() => {
    if (!open) return
    const initStorage = resolveInitialStorage()
    const initPath = normalizeBrowsePath(initialPath)
    setActiveStorage(initStorage)
    setCurrentPath(initPath)
    setCurrentFileId('')
    setSelectedPath(initPath)
    setSearch('')
    setCreatingDir(false)
    setNewDirName('')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, storage, initialPath])

  const listQ = useQuery({
    queryKey: ['storage-picker', activeStorage, currentPath, currentFileId],
    queryFn: async () => {
      const payload: Record<string, unknown> = {
        storage: activeStorage,
        type: 'dir',
        path: currentPath,
      }
      if (currentFileId) {
        payload.fileid = currentFileId
      }
      const res = await api.post<FileItem[] | { success?: boolean; message?: string; data?: FileItem[] }>(
        'storage/list',
        payload,
      )
      if (res && !Array.isArray(res) && res.success === false) {
        throw new Error(res.message || '读取目录列表失败')
      }
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: open,
    placeholderData: keepPreviousData,
    staleTime: 15_000,
    retry: false,
  })

  const mkdirMut = useMutation({
    mutationFn: async (name: string) =>
      api.post<{ success?: boolean; message?: string }>('storage/mkdir', {
        storage: activeStorage,
        path: currentPath,
        name,
      }),
    onSuccess: (res, name) => {
      if (res && res.success === false) {
        toast.error(res.message || '创建目录失败')
        return
      }
      const created = currentPath === '/' ? `/${name}` : `${currentPath}/${name}`
      toast.success(`已创建目录：${name}`)
      setCreatingDir(false)
      setNewDirName('')
      setSelectedPath(created)
      void listQ.refetch()
    },
    onError: err => toast.error(err instanceof Error ? err.message : '创建目录失败'),
  })

  const { dirs, fileCount } = useMemo(() => {
    const raw = listQ.data || []
    const q = search.trim().toLowerCase()
    const onlyDirs: FileItem[] = []
    let files = 0
    for (const item of raw) {
      if (item.type === 'dir') {
        if (!q || item.name.toLowerCase().includes(q)) {
          onlyDirs.push(item)
        }
      } else {
        files += 1
      }
    }
    onlyDirs.sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }))
    return { dirs: onlyDirs, fileCount: files }
  }, [listQ.data, search])

  const breadcrumbs = useMemo(() => {
    const parts = currentPath.split('/').filter(Boolean)
    const out: Array<{ label: string; path: string }> = []
    let acc = ''
    for (const part of parts) {
      acc += `/${part}`
      out.push({ label: part, path: acc })
    }
    return out
  }, [currentPath])

  // 严格按当前存储过滤快捷目录，绝不把本地路径混入 115 网盘视图
  const matchedPresets = useMemo(() => {
    if (!presets.length) return []
    return presets.filter(p => {
      const pSt = (p.storage || 'local').trim().toLowerCase()
      return pSt === activeStorage
    })
  }, [presets, activeStorage])

  const navigateInto = (path: string, fileid?: string) => {
    const norm = normalizeBrowsePath(path)
    setCurrentPath(norm)
    setCurrentFileId(norm === '/' ? '' : (fileid || '').trim())
    setSelectedPath(norm)
    setSearch('')
  }

  const handleSwitchStorage = (next: string) => {
    setActiveStorage(next)
    setCurrentPath('/')
    setCurrentFileId('')
    setSelectedPath('/')
    setSearch('')
    setCreatingDir(false)
  }

  const activeStorageLabel =
    selectableStorages.find(s => s.value === activeStorage)?.label ||
    (activeStorage === 'u115' ? '115 网盘' : activeStorage)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg" className="max-w-2xl">
        <DialogHeader>
          <div className="flex items-center gap-2.5">
            <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
              {activeStorage === 'u115' ? <Cloud className="h-4 w-4" /> : <FolderOpen className="h-4 w-4" />}
            </span>
            <div className="min-w-0">
              <DialogTitle>{title}</DialogTitle>
              <DialogDescription>{description}</DialogDescription>
            </div>
          </div>
        </DialogHeader>

        <DialogBody className="space-y-3">
          {/* 单一工作台外壳（对齐 FilesPage 一体化壳体，禁止多层圆角黑盒堆叠） */}
          <div className="rounded-xl border border-[var(--border-subtle)] bg-[var(--surface-recessed)]/45 overflow-hidden relative flex flex-col">
            {/* 顶部 2px 柔和加载指示（仅加载中显示，不闪骨架屏） */}
            {listQ.isFetching && (
              <div className="absolute top-0 inset-x-0 h-[2px] bg-[var(--accent-soft)] overflow-hidden z-10">
                <div className="h-full w-1/3 bg-[var(--accent-primary)] animate-pulse" />
              </div>
            )}

            {/* 一级工具栏：存储切换（多存储时展示） + 一体化面包屑路径栏 + 返回/新建/刷新 */}
            <div className="px-3 py-2.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center gap-2 bg-[var(--bg-surface)]/45">
              {selectableStorages.length > 1 && (
                <div className="w-[144px] shrink-0">
                  <Select
                    size="sm"
                    value={activeStorage}
                    onValueChange={handleSwitchStorage}
                    options={selectableStorages}
                  />
                </div>
              )}

              {/* 面包屑路径条 */}
              <div
                ref={breadcrumbScrollRef}
                className="flex-1 min-w-[180px] h-8 px-2 rounded-lg bg-[var(--surface-recessed)] border border-[var(--border-subtle)] flex items-center gap-1 text-xs overflow-x-auto mp-no-scrollbar"
              >
                <button
                  type="button"
                  onClick={() => navigateInto('/')}
                  className={cn(
                    'mp-touch-target inline-flex items-center gap-1 px-1.5 py-0.5 rounded hover:bg-[var(--tile-hover-bg)] cursor-pointer shrink-0 transition-colors',
                    currentPath === '/' ? 'text-[var(--fg-primary)] font-medium' : 'text-[var(--fg-secondary)]',
                  )}
                >
                  <Home className="h-3 w-3 text-[var(--accent-text)]" />
                  <span>{activeStorageLabel}</span>
                </button>
                {breadcrumbs.map((crumb, idx) => {
                  const isLast = idx === breadcrumbs.length - 1
                  return (
                    <div key={crumb.path} className="inline-flex items-center gap-1 shrink-0">
                      <ChevronRight className="h-3 w-3 text-[var(--fg-muted)]" />
                      <button
                        type="button"
                        onClick={() => navigateInto(crumb.path)}
                        className={cn(
                          'mp-touch-target px-1.5 py-0.5 rounded hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors max-w-[160px] truncate mp-privacy',
                          isLast ? 'text-[var(--fg-primary)] font-medium' : 'text-[var(--fg-secondary)]',
                        )}
                        title={privacyMode ? undefined : crumb.path}
                      >
                        {crumb.label}
                      </button>
                    </div>
                  )
                })}
              </div>

              <div className="flex items-center gap-1 shrink-0">
                <Button
                  type="button"
                  size="icon"
                  variant="ghost"
                  className="h-8 w-8"
                  title="返回上一级"
                  aria-label="返回上一级"
                  disabled={currentPath === '/'}
                  onClick={() => navigateInto(parentDirOf(currentPath))}
                >
                  <ArrowUp className="h-3.5 w-3.5" />
                </Button>
                <Button
                  type="button"
                  size="icon"
                  variant={creatingDir ? 'tonal' : 'ghost'}
                  className="h-8 w-8"
                  title="新建文件夹"
                  aria-label="新建文件夹"
                  onClick={() => setCreatingDir(prev => !prev)}
                >
                  <FolderPlus className="h-3.5 w-3.5" />
                </Button>
                <Button
                  type="button"
                  size="icon"
                  variant="ghost"
                  className="h-8 w-8"
                  title="刷新目录"
                  aria-label="刷新目录"
                  onClick={() => void listQ.refetch()}
                >
                  <RefreshCw className={cn('h-3.5 w-3.5', listQ.isFetching && 'animate-spin')} />
                </Button>
              </div>
            </div>

            {/* 归属当前存储的系统快捷目录条（单行横滑防多行杂乱堆叠，无匹配自动隐藏） */}
            {matchedPresets.length > 0 && (
              <div className="px-3 py-1.5 border-b border-[var(--mp-hairline)] flex items-center gap-1.5 overflow-x-auto mp-no-scrollbar bg-[var(--bg-surface)]/25">
                <span className="text-[11px] text-[var(--fg-muted)] shrink-0">常用目录：</span>
                {matchedPresets.slice(0, 6).map(preset => (
                  <button
                    key={`${preset.storage || ''}-${preset.value}`}
                    type="button"
                    onClick={() => navigateInto(preset.value)}
                    className={cn(
                      'mp-touch-target px-2 py-0.5 rounded-md text-[11px] transition-colors cursor-pointer whitespace-nowrap shrink-0 max-w-[200px] truncate mp-privacy',
                      selectedPath === normalizeBrowsePath(preset.value)
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                        : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                    )}
                    title={privacyMode ? undefined : preset.label}
                  >
                    {formatPresetChipLabel(preset)}
                  </button>
                ))}
              </div>
            )}

            {/* 二级筛选条 + 新建目录行 */}
            <div className="px-3 py-2 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2">
              <div className="relative flex-1 max-w-[260px]">
                <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                <Input
                  value={search}
                  onChange={e => setSearch(e.target.value)}
                  placeholder="筛选当前目录子文件夹..."
                  className="pl-8 h-7.5 text-xs"
                />
              </div>
              <span className="text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">
                {dirs.length} 个文件夹{fileCount > 0 ? ` · ${fileCount} 个文件` : ''}
              </span>
            </div>

            {creatingDir && (
              <form
                className="px-3 py-2 border-b border-[var(--mp-hairline)] flex items-center gap-2 bg-[var(--bg-surface)]/55"
                onSubmit={e => {
                  e.preventDefault()
                  const trimmed = newDirName.trim()
                  if (!trimmed) {
                    toast.error('请输入文件夹名称')
                    return
                  }
                  mkdirMut.mutate(trimmed)
                }}
              >
                <FolderPlus className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />
                <Input
                  autoFocus
                  value={newDirName}
                  onChange={e => setNewDirName(e.target.value)}
                  placeholder={privacyMode ? '在当前目录下新建文件夹...' : `在 ${currentPath} 下新建文件夹...`}
                  className="h-7 text-xs flex-1 mp-privacy"
                />
                <Button type="submit" size="xs" variant="primary" loading={mkdirMut.isPending}>
                  创建
                </Button>
                <Button
                  type="button"
                  size="xs"
                  variant="ghost"
                  className="mp-touch-target"
                  title="取消"
                  aria-label="取消新建文件夹"
                  onClick={() => {
                    setCreatingDir(false)
                    setNewDirName('')
                  }}
                >
                  <X className="h-3 w-3" />
                </Button>
              </form>
            )}

            {/* 目录列表主体（keepPreviousData 保证点击进出目录 0 闪烁） */}
            <div className="min-h-[250px] max-h-[310px] overflow-y-auto p-1.5">
              {listQ.isLoading && !listQ.data ? (
                <div className="p-2 space-y-1.5">
                  {Array.from({ length: 6 }).map((_, idx) => (
                    <Skeleton key={idx} className="h-8 w-full rounded-md" />
                  ))}
                </div>
              ) : listQ.isError && !listQ.isPlaceholderData ? (
                <EmptyState
                  icon={<Cloud className="h-7 w-7 text-[var(--status-err)]" />}
                  title="读取目录失败"
                  description={listQ.error instanceof Error ? listQ.error.message : '无法加载目录列表'}
                  action={
                    <Button size="xs" variant="secondary" onClick={() => void listQ.refetch()}>
                      <RefreshCw className="h-3 w-3" /> 重试
                    </Button>
                  }
                />
              ) : dirs.length === 0 ? (
                <div className="h-[235px] flex flex-col items-center justify-center text-center px-4 gap-1.5">
                  <Folder className="h-7 w-7 text-[var(--fg-muted)] opacity-60" />
                  <div className="text-xs font-medium text-[var(--fg-secondary)]">
                    {search.trim() ? '无匹配子文件夹' : '当前目录下无子文件夹'}
                  </div>
                  <div className="text-[11px] text-[var(--fg-muted)]">
                    {fileCount > 0
                      ? `包含 ${fileCount} 个文件，可直接点击右下角「选择此目录」`
                      : '可直接选择当前目录，或点击上方新建文件夹'}
                  </div>
                </div>
              ) : (
                <div
                  role="list"
                  aria-label="子文件夹列表"
                  className={cn('space-y-0.5 transition-opacity duration-150', listQ.isPlaceholderData && 'opacity-65')}
                >
                  {dirs.map(dir => {
                    const normDir = normalizeBrowsePath(dir.path)
                    const isSelected = selectedPath === normDir
                    return (
                      <div
                        key={dir.fileid || normDir}
                        role="listitem"
                        className={cn(
                          'group h-9 px-1.5 rounded-md flex items-center justify-between gap-1 text-xs select-none transition-colors',
                          isSelected
                            ? 'bg-[var(--tile-selected-bg)] text-[var(--fg-primary)] font-medium'
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        <button
                          type="button"
                          aria-label={`选择目录 ${dir.name}`}
                          aria-pressed={isSelected}
                          onClick={() => setSelectedPath(normDir)}
                          onDoubleClick={() => navigateInto(normDir, dir.fileid)}
                          className="flex items-center gap-2 min-w-0 flex-1 h-full px-1 text-left rounded cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45"
                        >
                          <Folder className="h-4 w-4 text-[var(--status-warn)] shrink-0" />
                          <span className="truncate mp-privacy">{dir.name}</span>
                        </button>
                        <div className="flex items-center gap-1 shrink-0">
                          {isSelected && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                          <button
                            type="button"
                            title={privacyMode ? '进入下级目录' : `进入 ${dir.name}`}
                            aria-label={`进入 ${dir.name}`}
                            onClick={() => navigateInto(normDir, dir.fileid)}
                            className="mp-touch-target h-6 px-1.5 rounded text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--bg-surface)] inline-flex items-center gap-0.5 cursor-pointer transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45"
                          >
                            <span>进入</span>
                            <ChevronRight className="h-3 w-3" />
                          </button>
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>

            {/* 壳底一体化已选路径栏 */}
            <div className="px-3 py-2 border-t border-[var(--mp-hairline)] bg-[var(--bg-surface)]/45 flex items-center justify-between gap-2 text-xs">
              <div className="flex items-center gap-2 min-w-0">
                {activeStorage === 'u115' ? (
                  <Cloud className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />
                ) : (
                  <HardDrive className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />
                )}
                <span className="text-[var(--fg-muted)] shrink-0">目标路径：</span>
                <span
                  className="font-mono text-[var(--fg-primary)] truncate mp-privacy"
                  title={privacyMode ? undefined : selectedPath}
                >
                  {selectedPath}
                </span>
              </div>
              {listQ.isFetching && !listQ.isLoading && (
                <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--fg-muted)] shrink-0" />
              )}
            </div>
          </div>
        </DialogBody>

        <DialogFooter className="flex items-center justify-between sm:justify-between">
          <div>
            {allowClear && (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => {
                  onSelect({ storage: '', path: '' })
                  onOpenChange(false)
                }}
              >
                <Sparkles className="h-3.5 w-3.5" />
                留空（自动匹配）
              </Button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button type="button" variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button
              type="button"
              variant="primary"
              size="sm"
              onClick={() => {
                onSelect({ storage: activeStorage, path: selectedPath })
                onOpenChange(false)
              }}
            >
              <Check className="h-3.5 w-3.5" />
              选择此目录
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
