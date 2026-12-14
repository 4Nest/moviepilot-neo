import React, { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ChevronRight,
  Download,
  FileUp,
  Folder,
  HardDrive,
  Link2,
  Trash2,
  Upload,
} from 'lucide-react'
import {
  Badge,
  Button,
  Collapsible,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  Popover,
  PopoverContent,
  PopoverTrigger,
  SegmentedControl,
  Select,
  Textarea,
  cn,
  formatBytes,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { SearchResultContext } from '@/lib/api/types'
import { StoragePathPickerDialog } from '@/features/files/StoragePathPickerDialog'
import { useUIStore } from '@/stores/uiStore'
import {
  MEDIA_SOURCE_OPTIONS,
  MediaIdField,
  getMediaIdLabel,
  type MediaDataSource,
  type MediaSelectorResult,
} from './MediaIdSelector'
import { getPromotionInfo, getTorrentMediaTitle, type PromotionInfo } from './torrentFilter'

interface DownloaderClientOption {
  name: string
  type?: string
  default?: boolean
}

interface DirectoryCandidate {
  value: string
  label: string
}

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: {
    requires_confirmation?: boolean
    [key: string]: unknown
  }
}

interface ManualTorrentFile {
  name: string
  size: number
  content: string
}

interface PendingUnrecognizedConfirm {
  label: string
  resolve: (confirmed: boolean) => void
}

export interface AddDownloadDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  items?: SearchResultContext[]
  manualMode?: boolean
  defaultDownloader?: string
  onSuccess?: (downloadedItems: SearchResultContext[]) => void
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

function extractDirectoryCandidates(res: unknown): DirectoryCandidate[] {
  const payload = unwrapSettingValue(res)
  if (!Array.isArray(payload)) return []
  const aliasesByPath = new Map<string, string[]>()
  for (const raw of payload) {
    if (!raw || typeof raw !== 'object') continue
    const rec = raw as Record<string, unknown>
    const path = typeof rec.download_path === 'string' ? rec.download_path.trim() : ''
    if (!path) continue
    const aliases = aliasesByPath.get(path) ?? []
    const alias = typeof rec.name === 'string' ? rec.name.trim() : ''
    if (alias && alias !== path && !aliases.includes(alias)) aliases.push(alias)
    aliasesByPath.set(path, aliases)
  }
  return Array.from(aliasesByPath.entries()).map(([value, aliases]) => ({
    value,
    label: aliases.length > 0 ? `${aliases.join(' / ')} (${value})` : value,
  }))
}

function cleanDescription(raw?: string): string {
  if (!raw) return ''
  return raw
    .replace(/<(style|script)\b[^>]*>[\s\S]*?<\/\1>/gi, ' ')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&nbsp;/gi, ' ')
    .replace(/&amp;/gi, '&')
    .replace(/&lt;/gi, '<')
    .replace(/&gt;/gi, '>')
    .replace(/&quot;/gi, '"')
    .replace(/&#39;/gi, "'")
    .replace(/\s+/g, ' ')
    .trim()
}

function getPromotionPillClass(promo: PromotionInfo): string {
  switch (promo.kind) {
    case 'free':
      return 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
    case 'discount':
      return 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
    case 'bonus':
      return 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
    default:
      return 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
  }
}

function formatSize(size?: number): string {
  if (!size || size <= 1) return '—'
  return formatBytes(size)
}

function readTorrentFileAsBase64(file: File): Promise<ManualTorrentFile> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result !== 'string') {
        reject(new Error(`无法读取种子文件：${file.name}`))
        return
      }
      const commaIdx = reader.result.indexOf(',')
      const base64 = commaIdx >= 0 ? reader.result.slice(commaIdx + 1) : reader.result
      resolve({ name: file.name, size: file.size, content: base64 })
    }
    reader.onerror = () => reject(reader.error || new Error(`无法读取种子文件：${file.name}`))
    reader.readAsDataURL(file)
  })
}

function requiresUnrecognizedConfirmation(res: ApiWriteResult | null | undefined): boolean {
  return Boolean(res && res.success === false && res.data?.requires_confirmation === true)
}

/**
 * 1:1 复刻老 Neo `AddDownloadDialog.vue` 添加下载弹窗（同时支持搜索结果直推 & 下载管理页手动添加）：
 * - 手动模式支持「磁力/种子链接（每行一条）」与「.torrent 文件点击/拖拽多选上传（Base64 torrent_content）」双模切换；
 * - 保存目录升级为带后端 `Directories` 快捷下拉联想的输入组合框；
 * - 折叠「高级媒体绑定」区：4 大数据源 + 复用 `MediaIdSelector` 实时检索绑定；
 * - 遇到后端 `requires_confirmation` 时弹出应用内二次确认并携带 `allow_unrecognized: true` 自动重试。
 */
const EMPTY_PRESET_ITEMS: SearchResultContext[] = []

export function AddDownloadDialog({
  open,
  onOpenChange,
  items = EMPTY_PRESET_ITEMS,
  manualMode = false,
  defaultDownloader,
  onSuccess,
}: AddDownloadDialogProps) {
  const fieldIdPrefix = useId()
  const privacyMode = useUIStore(s => s.privacyMode)
  const [presetItems, setPresetItems] = useState<SearchResultContext[]>(items)
  const [presetFailedReasons, setPresetFailedReasons] = useState<Record<string, string>>({})
  const [discardConfirmOpen, setDiscardConfirmOpen] = useState(false)
  const wasOpenRef = useRef(false)

  const getPresetItemKey = (ctx: SearchResultContext, idx: number) =>
    ctx.torrent_info?.enclosure || ctx.torrent_info?.page_url || `${ctx.torrent_info?.site_name || ''}:${ctx.torrent_info?.title || ''}:${idx}`

  const hasPresetFailures = Object.keys(presetFailedReasons).length > 0
  const isManual = Boolean(manualMode || items.length === 0)
  const activePresetItems = isManual ? [] : presetItems
  const isPresetBatch = !isManual && (activePresetItems.length > 1 || hasPresetFailures)
  const singleCtx = !isManual && !isPresetBatch ? activePresetItems[0] : undefined

  // 下载器与目录组合框
  const [selectedDownloader, setSelectedDownloader] = useState('')
  const [downloaderTouched, setDownloaderTouched] = useState(false)
  const [savePath, setSavePath] = useState('')
  const [dirSuggestOpen, setDirSuggestOpen] = useState(false)
  const [pathPickerOpen, setPathPickerOpen] = useState(false)
  const savePathInputRef = useRef<HTMLInputElement | null>(null)

  // 手动模式双模输入
  const [manualInputTab, setManualInputTab] = useState<'url' | 'file'>('url')
  const [manualUrls, setManualUrls] = useState('')
  const [manualTitle, setManualTitle] = useState('')
  const [manualCategory, setManualCategory] = useState('')
  const [manualLabels, setManualLabels] = useState('')
  const [torrentFiles, setTorrentFiles] = useState<ManualTorrentFile[]>([])
  const [draggingOver, setDraggingOver] = useState(false)
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  // 高级媒体绑定
  const [advancedOpen, setAdvancedOpen] = useState(false)
  const [mediaSource, setMediaSource] = useState<MediaDataSource>('themoviedb')
  const [mediaId, setMediaId] = useState('')
  const [pickedMediaMeta, setPickedMediaMeta] = useState<MediaSelectorResult | null>(null)

  // 提交与未识别二次确认弹窗
  const [submitting, setSubmitting] = useState(false)
  const [confirmState, setConfirmState] = useState<PendingUnrecognizedConfirm | null>(null)

  const clientsQuery = useQuery({
    queryKey: ['download', 'clients'],
    queryFn: async () => {
      try {
        const res = await api.get<DownloaderClientOption[] | { data?: DownloaderClientOption[] }>('download/clients')
        const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
        return list.filter(c => c && typeof c.name === 'string' && c.name.trim())
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  const directoriesQuery = useQuery({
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

  const clients = useMemo(() => clientsQuery.data || [], [clientsQuery.data])
  const directories = useMemo(() => extractDirectoryCandidates(directoriesQuery.data), [directoriesQuery.data])

  const filteredDirectorySuggestions = useMemo(() => {
    const q = savePath.trim().toLowerCase()
    if (!q) return directories
    return directories.filter(
      d => d.value.toLowerCase().includes(q) || d.label.toLowerCase().includes(q),
    )
  }, [directories, savePath])

  // 仅在弹窗从关闭切换为打开时重置状态（避免默认空数组引用变更导致无限重渲染）
  useEffect(() => {
    if (!open) {
      wasOpenRef.current = false
      return
    }
    if (wasOpenRef.current) return
    wasOpenRef.current = true
    setPresetItems(items)
    setPresetFailedReasons({})
    setDiscardConfirmOpen(false)
    setDownloaderTouched(false)
    setSelectedDownloader(defaultDownloader || '')
    setSavePath('')
    setDirSuggestOpen(false)
    setPathPickerOpen(false)
    setManualInputTab('url')
    setManualUrls('')
    setManualTitle('')
    setManualCategory('')
    setManualLabels('')
    setTorrentFiles([])
    setDraggingOver(false)
    setAdvancedOpen(false)
    setMediaSource('themoviedb')
    setMediaId('')
    setPickedMediaMeta(null)
    setSubmitting(false)
    setConfirmState(null)
  }, [open, defaultDownloader, items])

  // 下载器列表加载后自动选中默认下载器
  useEffect(() => {
    if (!open || downloaderTouched || clients.length === 0) return
    const defaultClient = clients.find(c => c.default)
    if (defaultClient?.name) {
      setSelectedDownloader(defaultClient.name)
    } else if (defaultDownloader && clients.some(c => c.name === defaultDownloader)) {
      setSelectedDownloader(defaultDownloader)
    } else if (!selectedDownloader) {
      setSelectedDownloader(clients[0].name)
    }
  }, [open, downloaderTouched, clients, defaultDownloader, selectedDownloader])

  const downloaderOptions = useMemo(() => {
    const out: Array<{ value: string; label: string }> = [{ value: '', label: '默认下载器' }]
    const seen = new Set<string>([''])
    for (const c of clients) {
      const name = c.name.trim()
      if (!name || seen.has(name)) continue
      seen.add(name)
      out.push({ value: name, label: c.default ? `${name}（默认）` : name })
    }
    if (selectedDownloader && !seen.has(selectedDownloader)) {
      out.push({ value: selectedDownloader, label: selectedDownloader })
    }
    return out
  }, [clients, selectedDownloader])

  const manualUrlLines = useMemo(
    () =>
      manualUrls
        .split(/\r?\n/)
        .map(line => line.trim())
        .filter(Boolean),
    [manualUrls],
  )

  const manualPendingCount = manualInputTab === 'file' ? torrentFiles.length : manualUrlLines.length
  const isManualBatch = isManual && manualPendingCount > 1
  const canSubmit = isManual ? manualPendingCount > 0 : activePresetItems.length > 0
  const isManualDirty =
    isManual &&
    (manualUrls.trim().length > 0 ||
      torrentFiles.length > 0 ||
      manualTitle.trim().length > 0 ||
      manualCategory.trim().length > 0 ||
      manualLabels.trim().length > 0 ||
      savePath.trim().length > 0 ||
      mediaId.trim().length > 0)

  const handleDialogOpenChange = (next: boolean) => {
    if (submitting) return
    if (!next && isManualDirty) {
      setDiscardConfirmOpen(true)
      return
    }
    onOpenChange(next)
  }

  const requestUnrecognizedConfirm = (label: string): Promise<boolean> => {
    return new Promise(resolve => {
      setConfirmState({ label, resolve })
    })
  }

  const resolveConfirmDialog = (confirmed: boolean) => {
    setConfirmState(prev => {
      if (prev) prev.resolve(confirmed)
      return null
    })
  }

  const attachMediaBinding = (payload: Record<string, unknown>, baseMedia?: SearchResultContext['media_info']) => {
    const trimmedId = mediaId.trim()
    if (!trimmedId) {
      if (baseMedia) payload.media_in = baseMedia
      return
    }
    payload.media_source = mediaSource
    payload.media_id = trimmedId
    const nextMedia: Record<string, unknown> = { ...(baseMedia || {}) }
    if (pickedMediaMeta) {
      if (pickedMediaMeta.rawTitle) nextMedia.title = pickedMediaMeta.rawTitle
      if (pickedMediaMeta.year) nextMedia.year = pickedMediaMeta.year
      if (pickedMediaMeta.type) nextMedia.type = pickedMediaMeta.type
      if (pickedMediaMeta.poster) nextMedia.poster_path = pickedMediaMeta.poster
    }
    if (mediaSource === 'themoviedb') {
      const num = Number(trimmedId)
      if (Number.isInteger(num) && num > 0) nextMedia.tmdbid = num
    }
    if (Object.keys(nextMedia).length > 0) {
      payload.media_in = nextMedia
    }
  }

  const postWithUnrecognizedRetry = async (
    payload: Record<string, unknown>,
    displayLabel: string,
  ): Promise<ApiWriteResult> => {
    let res = await api.post<ApiWriteResult>('download/add', payload)
    if (requiresUnrecognizedConfirmation(res)) {
      const confirmed = await requestUnrecognizedConfirm(displayLabel)
      if (!confirmed) {
        return { success: false, message: '已取消未识别资源的下载推送' }
      }
      res = await api.post<ApiWriteResult>('download/add', {
        ...payload,
        allow_unrecognized: true,
      })
    }
    return res
  }

  const handleFilesSelected = async (fileList: FileList | File[]) => {
    const arr = Array.from(fileList).filter(f => f && (f.name.toLowerCase().endsWith('.torrent') || f.size > 0))
    if (arr.length === 0) return
    try {
      const loaded = await Promise.all(arr.map(readTorrentFileAsBase64))
      setTorrentFiles(prev => {
        const map = new Map<string, ManualTorrentFile>()
        for (const item of prev) map.set(`${item.name}:${item.size}`, item)
        for (const item of loaded) map.set(`${item.name}:${item.size}`, item)
        return Array.from(map.values())
      })
      if (arr.length === 1 && !manualTitle.trim()) {
        setManualTitle(arr[0].name.replace(/\.torrent$/i, ''))
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '读取种子文件失败')
    }
  }

  const handleDropFiles = (e: React.DragEvent<HTMLDivElement>) => {
    e.preventDefault()
    e.stopPropagation()
    setDraggingOver(false)
    if (e.dataTransfer?.files && e.dataTransfer.files.length > 0) {
      void handleFilesSelected(e.dataTransfer.files)
    }
  }

  const buildPresetPayload = (ctx: SearchResultContext, includeBinding: boolean): Record<string, unknown> => {
    const payload: Record<string, unknown> = {
      torrent_in: ctx.torrent_info,
      enclosure: ctx.torrent_info?.enclosure || undefined,
      url: ctx.torrent_info?.enclosure || undefined,
      downloader: selectedDownloader || undefined,
      save_path: savePath.trim() || undefined,
    }
    if (includeBinding) {
      attachMediaBinding(payload, ctx.media_info)
    } else if (ctx.media_info) {
      payload.media_in = ctx.media_info
    }
    return payload
  }

  const handleConfirm = async () => {
    if (submitting || !canSubmit) return
    setSubmitting(true)
    try {
      // ==================== 分支 A：手动模式（磁力/直链 或 .torrent 上传） ====================
      if (isManual) {
        const tagList = manualLabels
          .split(/[,，]/)
          .map(t => t.trim())
          .filter(Boolean)
        const tagsField = tagList.length > 0 ? tagList : undefined
        const labelsField = tagList.length > 0 ? tagList.join(',') : undefined

        if (manualInputTab === 'file') {
          let okCount = 0
          let failCount = 0
          let firstError = ''
          let lastSuccessMsg = ''
          const failedFiles: ManualTorrentFile[] = []
          const succeededCtxs: SearchResultContext[] = []

          for (const tf of torrentFiles) {
            const titleVal = torrentFiles.length === 1 && manualTitle.trim()
              ? manualTitle.trim()
              : tf.name.replace(/\.torrent$/i, '')
            const payload: Record<string, unknown> = {
              downloader: selectedDownloader || undefined,
              torrent_content: tf.content,
              filename: tf.name,
              tname: titleVal,
              title: titleVal,
              save_path: savePath.trim() || undefined,
              category: manualCategory.trim() || undefined,
              tags: tagsField,
              labels: labelsField,
              torrent_in: {
                title: titleVal,
                torrent_content: tf.content,
              },
            }
            if (torrentFiles.length === 1) {
              attachMediaBinding(payload)
            }
            try {
              const res = await postWithUnrecognizedRetry(payload, tf.name)
              if (res && res.success === false) {
                failCount += 1
                failedFiles.push(tf)
                firstError ||= res.message || '推送种子文件失败'
              } else {
                okCount += 1
                if (res?.message) lastSuccessMsg = res.message
                succeededCtxs.push({
                  meta_info: { title: titleVal },
                  media_info: { title: titleVal },
                  torrent_info: { title: titleVal, size: tf.size, seeders: 0, peers: 0 },
                })
              }
            } catch (err) {
              failCount += 1
              failedFiles.push(tf)
              firstError ||= err instanceof Error ? err.message : '推送种子文件失败'
            }
          }

          if (okCount > 0) onSuccess?.(succeededCtxs)
          if (failCount > 0) {
            if (okCount > 0) {
              toast.error(`批量推送部分失败：成功 ${okCount} 个，失败 ${failCount} 个（${firstError}）`)
              setTorrentFiles(failedFiles)
            } else {
              toast.error(firstError || '推送种子文件失败')
            }
            return
          }
          toast.success(
            torrentFiles.length > 1
              ? `已批量推送 ${okCount} 个种子文件`
              : lastSuccessMsg || `已推送种子文件：${torrentFiles[0]?.name || ''}`,
          )
          onOpenChange(false)
          return
        }

        // 链接模式（每行一条）
        let okCount = 0
        let failCount = 0
        let firstError = ''
        let lastSuccessMsg = ''
        const failedLines: string[] = []
        const succeededCtxs: SearchResultContext[] = []

        for (const line of manualUrlLines) {
          const titleVal = manualUrlLines.length === 1 && manualTitle.trim() ? manualTitle.trim() : undefined
          const payload: Record<string, unknown> = {
            downloader: selectedDownloader || undefined,
            enclosure: line,
            url: line,
            title: titleVal,
            tname: titleVal,
            save_path: savePath.trim() || undefined,
            category: manualCategory.trim() || undefined,
            tags: tagsField,
            labels: labelsField,
            torrent_in: {
              enclosure: line,
              title: titleVal,
            },
          }
          if (manualUrlLines.length === 1) {
            attachMediaBinding(payload)
          }
          try {
            const res = await postWithUnrecognizedRetry(payload, titleVal || line)
            if (res && res.success === false) {
              failCount += 1
              failedLines.push(line)
              firstError ||= res.message || '添加种子失败'
            } else {
              okCount += 1
              if (res?.message) lastSuccessMsg = res.message
              succeededCtxs.push({
                meta_info: { title: titleVal || line },
                media_info: { title: titleVal || line },
                torrent_info: { title: titleVal || line, enclosure: line, size: 0, seeders: 0, peers: 0 },
              })
            }
          } catch (err) {
            failCount += 1
            failedLines.push(line)
            firstError ||= err instanceof Error ? err.message : '添加种子失败'
          }
        }

        if (okCount > 0) onSuccess?.(succeededCtxs)
        if (failCount > 0) {
          if (okCount > 0) {
            toast.error(`批量添加部分失败：成功 ${okCount} 条，失败 ${failCount} 条（${firstError}）`)
            setManualUrls(failedLines.join('\n'))
          } else {
            toast.error(firstError || '添加种子失败')
          }
          return
        }
        toast.success(
          manualUrlLines.length > 1
            ? `已批量添加 ${okCount} 个下载任务`
            : lastSuccessMsg || '已添加下载任务',
        )
        onOpenChange(false)
        return
      }

      // ==================== 分支 B：搜索/站点预设种子单条模式 ====================
      if (!isPresetBatch && singleCtx) {
        const label = singleCtx.torrent_info?.title || getTorrentMediaTitle(singleCtx)
        const res = await postWithUnrecognizedRetry(buildPresetPayload(singleCtx, true), label)
        if (res && res.success === false) {
          toast.error(res.message || '推送下载失败')
          return
        }
        toast.success(res?.message || `已推送下载：${label}`)
        onSuccess?.([singleCtx])
        onOpenChange(false)
        return
      }

      // ==================== 分支 C：搜索预设种子批量模式（部分失败保留清单与失败原因支持一键重试） ====================
      const succeeded: SearchResultContext[] = []
      const failedItems: SearchResultContext[] = []
      const nextReasons: Record<string, string> = {}
      let firstError = ''
      for (let i = 0; i < activePresetItems.length; i += 1) {
        const ctx = activePresetItems[i]
        const label = ctx.torrent_info?.title || getTorrentMediaTitle(ctx)
        try {
          const res = await postWithUnrecognizedRetry(buildPresetPayload(ctx, false), label)
          if (res && res.success === false) {
            const reason = res.message || '推送下载失败'
            failedItems.push(ctx)
            nextReasons[getPresetItemKey(ctx, failedItems.length - 1)] = reason
            firstError ||= reason
          } else {
            succeeded.push(ctx)
          }
        } catch (err) {
          const reason = err instanceof Error ? err.message : '推送下载失败'
          failedItems.push(ctx)
          nextReasons[getPresetItemKey(ctx, failedItems.length - 1)] = reason
          firstError ||= reason
        }
      }

      if (succeeded.length > 0) {
        onSuccess?.(succeeded)
      }
      if (failedItems.length > 0) {
        setPresetItems(failedItems)
        setPresetFailedReasons(nextReasons)
        toast.error(
          succeeded.length > 0
            ? `批量推送部分失败：成功 ${succeeded.length} 项，失败 ${failedItems.length} 项（已保留失败清单可直接重试）`
            : firstError || '批量推送下载失败',
        )
      } else {
        setPresetFailedReasons({})
        toast.success(`批量推送完成：成功 ${succeeded.length} 个资源`)
        onOpenChange(false)
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '推送下载失败')
    } finally {
      setSubmitting(false)
    }
  }

  const singlePromo = singleCtx ? getPromotionInfo(singleCtx.torrent_info) : null
  const singleDesc = singleCtx
    ? cleanDescription(singleCtx.meta_info?.subtitle) || cleanDescription(singleCtx.torrent_info?.description)
    : ''

  const submitButtonLabel = isManual
    ? '推送下载'
    : isPresetBatch
      ? hasPresetFailures
        ? `重试失败项 (${activePresetItems.length})`
        : `批量开始下载 (${activePresetItems.length})`
      : '开始下载'

  return (
    <>
      <Dialog open={open} onOpenChange={handleDialogOpenChange}>
        <DialogContent size="md">
          <DialogHeader>
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                <Download className="h-4 w-4" />
              </span>
              <div className="min-w-0">
                <DialogTitle>
                  {isManual ? '添加下载任务' : isPresetBatch ? '批量添加下载' : '添加下载'}
                </DialogTitle>
                <DialogDescription className={cn('truncate', !isManual && !isPresetBatch && 'mp-privacy')}>
                  {isManual
                    ? manualPendingCount > 1
                      ? `已准备 ${manualPendingCount} 个待推送项目，将依次推送至下载器`
                      : '支持磁力/种子直链批量输入或拖拽上传 .torrent 文件'
                    : isPresetBatch
                      ? hasPresetFailures
                        ? `剩余 ${activePresetItems.length} 个失败种子，可检查原因或修改配置后一键重试`
                        : `已选择 ${activePresetItems.length} 个种子，统一推送至指定下载器`
                      : singleCtx?.torrent_info?.site_name ||
                        getTorrentMediaTitle(singleCtx || ({} as SearchResultContext))}
                </DialogDescription>
              </div>
            </div>
          </DialogHeader>

          <DialogBody className="space-y-4">
            {/* 区域 1：手动输入（磁力/直链 或 .torrent 上传） OR 预设种子摘要 */}
            {isManual ? (
              <div className="space-y-3">
                {/* 双模切换槽（带平滑滑动指示器） */}
                <SegmentedControl<'url' | 'file'>
                  fullWidth
                  size="md"
                  roleMode="tab"
                  ariaLabel="添加方式切换"
                  value={manualInputTab}
                  onValueChange={setManualInputTab}
                  options={[
                    { value: 'url', label: '磁力 / 种子链接', icon: <Link2 /> },
                    {
                      value: 'file',
                      label: '上传 .torrent 文件',
                      icon: <FileUp />,
                      badge: torrentFiles.length > 0 ? torrentFiles.length : undefined,
                    },
                  ]}
                />

                <div className="min-h-[156px]">
                  {manualInputTab === 'url' ? (
                    <div key="manual-url" className="space-y-2.5 mp-anim-tab-in">
                      <div>
                        <div className="flex items-center justify-between mb-1.5">
                          <Label htmlFor={`${fieldIdPrefix}-urls`} className="mb-0">
                            种子 / 磁力链接（支持每行一条批量添加）
                          </Label>
                          {manualUrlLines.length > 0 && (
                            <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                              {manualUrlLines.length} 条
                            </span>
                          )}
                        </div>
                        <Textarea
                          id={`${fieldIdPrefix}-urls`}
                          rows={5}
                          value={manualUrls}
                          aria-label="种子或磁力链接"
                          onChange={e => setManualUrls(e.target.value)}
                          placeholder={'每行一条 magnet:?xt=urn:btih:... 或 https://.../download.torrent'}
                          className="font-mono text-xs min-h-[126px] mp-privacy"
                        />
                      </div>
                    </div>
                  ) : (
                    <div key="manual-file" className="space-y-2.5 mp-anim-tab-in">
                      <input
                        ref={fileInputRef}
                        type="file"
                        accept=".torrent,application/x-bittorrent"
                        multiple
                        className="hidden"
                        aria-label="选择 .torrent 种子文件"
                        onChange={e => {
                          if (e.target.files && e.target.files.length > 0) {
                            void handleFilesSelected(e.target.files)
                          }
                          e.target.value = ''
                        }}
                      />
                      <div
                        role="button"
                        tabIndex={0}
                        onClick={() => fileInputRef.current?.click()}
                        onKeyDown={e => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            fileInputRef.current?.click()
                          }
                        }}
                        onDragOver={e => {
                          e.preventDefault()
                          setDraggingOver(true)
                        }}
                        onDragLeave={e => {
                          e.preventDefault()
                          setDraggingOver(false)
                        }}
                        onDrop={handleDropFiles}
                        className={cn(
                          'min-h-[148px] flex flex-col items-center justify-center rounded-xl border border-dashed px-4 py-5 text-center transition-all duration-150 cursor-pointer select-none focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:outline-offset-2',
                          draggingOver
                            ? 'border-[var(--accent-primary)] bg-[var(--accent-soft)] scale-[1.005]'
                            : 'border-[var(--border-strong)] bg-[var(--surface-recessed)] hover:border-[var(--accent-primary)]/60 hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <Upload className="h-6 w-6 mx-auto mb-2 text-[var(--accent-text)]" />
                        <div className="text-[13px] font-medium text-[var(--fg-primary)]">
                          点击选择或拖拽 .torrent 文件到此处
                        </div>
                        <div className="mt-1 text-xs text-[var(--fg-muted)]">
                          支持单选或多选批量上传，读取后安全推送至下载器
                        </div>
                      </div>

                      {torrentFiles.length > 0 && (
                        <div className="mp-well overflow-hidden mp-anim-fade-in">
                          <div className="px-3 py-1.5 border-b border-[var(--mp-hairline)] flex items-center justify-between text-xs">
                            <span className="font-medium text-[var(--fg-secondary)]">
                              已选择 {torrentFiles.length} 个种子文件
                            </span>
                            <button
                              type="button"
                              onClick={() => setTorrentFiles([])}
                              className="mp-touch-target text-[11px] text-[var(--fg-muted)] hover:text-[var(--status-err)] cursor-pointer transition-colors"
                            >
                              清空
                            </button>
                          </div>
                          <div className="max-h-36 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
                            {torrentFiles.map((tf, idx) => (
                              <div
                                key={`${tf.name}-${idx}`}
                                className="px-3 py-2 flex items-center justify-between gap-2 text-xs"
                              >
                                <div className="min-w-0 flex-1">
                                  <div
                                    className="font-medium text-[var(--fg-primary)] truncate mp-privacy"
                                    title={privacyMode ? undefined : tf.name}
                                  >
                                    {tf.name}
                                  </div>
                                  <div className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                                    {formatBytes(tf.size)}
                                  </div>
                                </div>
                                <button
                                  type="button"
                                  aria-label={`移除 ${tf.name}`}
                                  onClick={() => setTorrentFiles(prev => prev.filter((_, i) => i !== idx))}
                                  className="mp-touch-target h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--status-err-soft)] hover:text-[var(--status-err)] cursor-pointer transition-colors shrink-0"
                                >
                                  <Trash2 className="h-3.5 w-3.5" />
                                </button>
                              </div>
                            ))}
                          </div>
                        </div>
                      )}
                    </div>
                  )}
                </div>

                {/* 可选标题 / 分类 / 标签 */}
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                  <div>
                    <Label htmlFor={`${fieldIdPrefix}-title`}>种子标题（可选）</Label>
                    <Input
                      id={`${fieldIdPrefix}-title`}
                      value={manualTitle}
                      disabled={isManualBatch}
                      onChange={e => setManualTitle(e.target.value)}
                      placeholder={isManualBatch ? '批量模式自动识别' : '留空自动识别'}
                      aria-label="种子标题"
                      className="mp-privacy"
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${fieldIdPrefix}-category`}>分类</Label>
                    <Input
                      id={`${fieldIdPrefix}-category`}
                      value={manualCategory}
                      onChange={e => setManualCategory(e.target.value)}
                      placeholder="可选，如 Movie"
                      aria-label="分类"
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${fieldIdPrefix}-labels`}>标签（逗号分隔）</Label>
                    <Input
                      id={`${fieldIdPrefix}-labels`}
                      value={manualLabels}
                      onChange={e => setManualLabels(e.target.value)}
                      placeholder="MoviePilot, 4K"
                      aria-label="标签"
                    />
                  </div>
                </div>
              </div>
            ) : isPresetBatch ? (
              <div className="mp-well overflow-hidden">
                <div className="px-3.5 py-2 border-b border-[var(--mp-hairline)] flex items-center justify-between text-xs">
                  <span className="font-medium text-[var(--fg-primary)]">
                    {hasPresetFailures ? '以下资源推送失败，可直接重试' : '待下载种子清单'}
                  </span>
                  <Badge tone={hasPresetFailures ? 'err' : 'accent'}>{activePresetItems.length} 项</Badge>
                </div>
                <div className="max-h-44 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
                  {activePresetItems.map((ctx, idx) => {
                    const t = ctx.torrent_info
                    const m = ctx.meta_info
                    const promo = getPromotionInfo(t)
                    const itemKey = getPresetItemKey(ctx, idx)
                    const failReason = presetFailedReasons[itemKey]
                    return (
                      <div
                        key={`${itemKey}-${idx}`}
                        className={cn(
                          'px-3.5 py-2 flex items-center justify-between gap-2.5 text-xs',
                          failReason && 'bg-[var(--status-err-soft)]/45',
                        )}
                      >
                        <div className="min-w-0 flex-1 space-y-0.5">
                          <div
                            title={privacyMode ? undefined : t.title || getTorrentMediaTitle(ctx)}
                            className="font-medium text-[var(--fg-primary)] truncate mp-privacy"
                          >
                            {t.title || getTorrentMediaTitle(ctx)}
                          </div>
                          <div className="flex items-center gap-1.5 flex-wrap">
                            {t.site_name && (
                              <span className="text-[11px] text-[var(--fg-muted)] mp-privacy">{t.site_name}</span>
                            )}
                            {m?.season_episode && (
                              <span className="px-1.5 py-0 rounded bg-[var(--tile-bg)] text-[11px] tabular-nums text-[var(--fg-secondary)]">
                                {m.season_episode}
                              </span>
                            )}
                            {promo && (
                              <span
                                className={cn(
                                  'px-1.5 py-0 rounded text-[11px] font-semibold',
                                  getPromotionPillClass(promo),
                                )}
                              >
                                {promo.label}
                              </span>
                            )}
                          </div>
                          {failReason && (
                            <div className="text-[11px] text-[var(--status-err)] flex items-center gap-1 pt-0.5">
                              <AlertTriangle className="h-3 w-3 shrink-0" />
                              <span className="truncate">{failReason}</span>
                            </div>
                          )}
                        </div>
                        <span className="text-[11px] tabular-nums text-[var(--fg-secondary)] shrink-0">
                          {formatSize(t.size)}
                        </span>
                      </div>
                    )
                  })}
                </div>
              </div>
            ) : singleCtx ? (
              <div className="mp-well p-3.5 space-y-2">
                <div className="text-[13.5px] font-semibold leading-snug text-[var(--fg-primary)] break-all mp-privacy">
                  {singleCtx.torrent_info?.title || getTorrentMediaTitle(singleCtx)}
                </div>
                {singleDesc && (
                  <div className="text-xs leading-relaxed text-[var(--fg-muted)] line-clamp-2 break-words mp-privacy">
                    {singleDesc}
                  </div>
                )}
                <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                  {singleCtx.torrent_info?.site_name && (
                    <Badge tone="neutral" className="mp-privacy">
                      {singleCtx.torrent_info.site_name}
                    </Badge>
                  )}
                  {singleCtx.meta_info?.season_episode && (
                    <span className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold tabular-nums">
                      {singleCtx.meta_info.season_episode}
                    </span>
                  )}
                  {singlePromo && (
                    <span
                      className={cn(
                        'inline-flex items-center h-5 px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums',
                        getPromotionPillClass(singlePromo),
                      )}
                    >
                      {singlePromo.label}
                    </span>
                  )}
                  <span className="inline-flex items-center gap-1 h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-semibold tabular-nums">
                    <HardDrive className="h-2.5 w-2.5 opacity-75" />
                    {formatSize(singleCtx.torrent_info?.size)}
                  </span>
                  <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-semibold tabular-nums">
                    <ArrowUp className="h-2.5 w-2.5" />
                    {singleCtx.torrent_info?.seeders ?? 0}
                  </span>
                  <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] text-[11px] font-semibold tabular-nums">
                    <ArrowDown className="h-2.5 w-2.5" />
                    {singleCtx.torrent_info?.peers ?? 0}
                  </span>
                </div>
              </div>
            ) : null}

            {/* 区域 2：下载器 & 保存目录联想组合框 */}
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
              <div>
                <Label htmlFor={`${fieldIdPrefix}-downloader`}>下载器</Label>
                <Select
                  id={`${fieldIdPrefix}-downloader`}
                  value={selectedDownloader}
                  onValueChange={val => {
                    setDownloaderTouched(true)
                    setSelectedDownloader(val)
                  }}
                  options={downloaderOptions}
                  placeholder="默认下载器"
                />
              </div>

              <div className="relative">
                <Label htmlFor={`${fieldIdPrefix}-save-path`}>保存路径</Label>
                <div className="flex items-center gap-1.5">
                  <Popover open={dirSuggestOpen && directories.length > 0} onOpenChange={setDirSuggestOpen}>
                    <PopoverTrigger asChild>
                      <div className="relative flex-1 min-w-0">
                        <Input
                          id={`${fieldIdPrefix}-save-path`}
                          ref={savePathInputRef}
                          value={savePath}
                          aria-label="保存路径"
                          onFocus={() => {
                            if (directories.length > 0) setDirSuggestOpen(true)
                          }}
                          onClick={() => {
                            if (directories.length > 0) setDirSuggestOpen(true)
                          }}
                          onChange={e => {
                            setSavePath(e.target.value)
                            if (directories.length > 0) setDirSuggestOpen(true)
                          }}
                          onKeyDown={e => {
                            if (e.key === 'Escape') setDirSuggestOpen(false)
                          }}
                          placeholder="留空使用下载器默认目录"
                          className="font-mono text-xs mp-privacy"
                        />
                      </div>
                    </PopoverTrigger>
                    <PopoverContent
                      align="start"
                      onOpenAutoFocus={e => e.preventDefault()}
                      onInteractOutside={e => {
                        if (savePathInputRef.current?.contains(e.target as Node)) {
                          e.preventDefault()
                        }
                      }}
                      className="w-[var(--radix-popover-trigger-width)] min-w-[260px] p-1.5 space-y-0.5"
                    >
                      <div className="px-2 py-1 text-[11px] font-medium text-[var(--fg-muted)]">
                        常用下载目录
                      </div>
                      <div className="max-h-56 overflow-y-auto space-y-0.5 pr-0.5">
                        <button
                          type="button"
                          onClick={() => {
                            setSavePath('')
                            setDirSuggestOpen(false)
                          }}
                          className={cn(
                            'w-full px-2 py-1.5 rounded-md text-xs text-left cursor-pointer transition-colors',
                            savePath.trim() === ''
                              ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                              : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          留空（使用下载器默认目录）
                        </button>
                        {filteredDirectorySuggestions.map(dir => {
                          const hasAlias = dir.label !== dir.value && dir.label.endsWith(`(${dir.value})`)
                          const aliasTitle = hasAlias ? dir.label.slice(0, -(` (${dir.value})`).length).trim() : ''
                          return (
                            <button
                              key={dir.value}
                              type="button"
                              aria-label={dir.label}
                              onClick={() => {
                                setSavePath(dir.value)
                                setDirSuggestOpen(false)
                              }}
                              className={cn(
                                'w-full px-2 py-1.5 rounded-md text-left cursor-pointer transition-colors flex flex-col gap-0.5',
                                savePath === dir.value
                                  ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                                  : 'text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                              )}
                              title={privacyMode ? undefined : dir.label}
                            >
                              {aliasTitle ? (
                                <>
                                  <span className="text-xs leading-4 truncate mp-privacy">{aliasTitle}</span>
                                  <span className="text-[11px] font-mono leading-3.5 text-[var(--fg-muted)] truncate mp-privacy">
                                    {dir.value}
                                  </span>
                                </>
                              ) : (
                                <span className="text-xs font-mono leading-4 truncate mp-privacy">{dir.value}</span>
                              )}
                            </button>
                          )
                        })}
                        {filteredDirectorySuggestions.length === 0 && (
                          <div className="px-2 py-2 text-[11px] text-[var(--fg-muted)]">无匹配常用目录，将直接使用输入路径</div>
                        )}
                      </div>
                    </PopoverContent>
                  </Popover>
                  <Button
                    type="button"
                    size="icon"
                    variant="secondary"
                    title="浏览选择目录"
                    aria-label="浏览选择目录"
                    onClick={() => {
                      setDirSuggestOpen(false)
                      setPathPickerOpen(true)
                    }}
                    className="h-8.5 w-8.5 shrink-0"
                  >
                    <Folder className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>
            </div>

            {/* 区域 3：折叠「高级媒体绑定」区（单条推送时可用，平滑展开收起） */}
            {!isPresetBatch && !isManualBatch && (
              <div className="mp-well overflow-hidden">
                <button
                  type="button"
                  aria-expanded={advancedOpen}
                  onClick={() => setAdvancedOpen(v => !v)}
                  className="w-full px-3.5 py-2.5 flex items-center justify-between gap-2 text-left text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors"
                >
                  <span className="inline-flex items-center gap-1.5 min-w-0 leading-snug">
                    <ChevronRight
                      className={cn(
                        'h-3.5 w-3.5 shrink-0 transition-transform duration-200 ease-[cubic-bezier(0.2,0,0,1)]',
                        advancedOpen && 'rotate-90 text-[var(--accent-text)]',
                      )}
                    />
                    <span className="min-w-0">高级媒体绑定（手动指定 TMDB / 豆瓣 / Bangumi ID）</span>
                  </span>
                  {mediaId.trim() && (
                    <Badge tone="accent" className="font-mono">
                      {mediaSource}:{mediaId.trim()}
                    </Badge>
                  )}
                </button>
                <Collapsible open={advancedOpen}>
                  <div className="px-3.5 pb-3.5 pt-2 border-t border-[var(--mp-hairline)] space-y-3">
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                      <div>
                        <Label htmlFor={`${fieldIdPrefix}-media-source`}>数据源</Label>
                        <Select
                          id={`${fieldIdPrefix}-media-source`}
                          value={mediaSource}
                          onValueChange={v => {
                            setMediaSource(v as MediaDataSource)
                            setMediaId('')
                            setPickedMediaMeta(null)
                          }}
                          options={MEDIA_SOURCE_OPTIONS}
                        />
                      </div>
                      <div className="sm:col-span-2">
                        <Label htmlFor={`${fieldIdPrefix}-media-id`}>{getMediaIdLabel(mediaSource)}</Label>
                        <MediaIdField
                          id={`${fieldIdPrefix}-media-id`}
                          source={mediaSource}
                          value={mediaId}
                          onChange={val => {
                            setMediaId(val)
                            if (!val) setPickedMediaMeta(null)
                          }}
                          initialSearchKeyword={manualTitle || singleCtx?.media_info?.title || ''}
                          onSelectMedia={item => {
                            setPickedMediaMeta(item)
                          }}
                        />
                      </div>
                    </div>
                    {pickedMediaMeta && (
                      <div className="text-xs text-[var(--accent-text)] flex items-center gap-1.5">
                        <span>已绑定媒体：</span>
                        <span className="font-medium text-[var(--fg-primary)] mp-privacy">{pickedMediaMeta.title}</span>
                        {pickedMediaMeta.type && <Badge tone="neutral">{pickedMediaMeta.type}</Badge>}
                      </div>
                    )}
                  </div>
                </Collapsible>
              </div>
            )}
          </DialogBody>

          <DialogFooter>
            <Button variant="ghost" size="sm" disabled={submitting} onClick={() => handleDialogOpenChange(false)}>
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={submitting}
              disabled={!canSubmit}
              onClick={() => void handleConfirm()}
            >
              <Download className="h-3.5 w-3.5" />
              {submitButtonLabel}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 本地保存路径树形目录选择器 */}
      <StoragePathPickerDialog
        open={pathPickerOpen}
        onOpenChange={setPathPickerOpen}
        storage="local"
        initialPath={savePath}
        storageOptions={[{ value: 'local', label: '本地存储' }]}
        presets={directories.map(d => ({ storage: 'local', value: d.value, label: d.label }))}
        title="选择下载保存目录"
        allowClear
        onSelect={res => {
          setSavePath(res.path)
          setPathPickerOpen(false)
        }}
      />

      {/* 未识别资源应用内二次确认弹窗（替代 window.confirm，确认后携 allow_unrecognized 重试） */}
      <Dialog
        open={Boolean(confirmState)}
        onOpenChange={next => {
          if (!next) resolveConfirmDialog(false)
        }}
      >
        <DialogContent size="sm">
          <DialogHeader>
            <div className="flex items-center gap-2">
              <AlertTriangle className="h-4 w-4 text-[var(--status-warn)] shrink-0" />
              <DialogTitle>未识别到媒体信息</DialogTitle>
            </div>
            <DialogDescription className="break-all">
              资源「<span className="mp-privacy">{confirmState?.label}</span>」未能自动匹配影视元数据，仍要强制推送至下载器吗？
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => resolveConfirmDialog(false)}>
              取消
            </Button>
            <Button variant="primary" size="sm" onClick={() => resolveConfirmDialog(true)}>
              仍要下载
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 手动添加存在未推送输入时的关闭脏态拦截确认 */}
      <DangerConfirmDialog
        open={discardConfirmOpen}
        onOpenChange={setDiscardConfirmOpen}
        title="放弃未推送的下载配置？"
        description="当前已填写的链接、种子文件或路径设置尚未提交，关闭后将会清空。"
        confirmText="放弃并关闭"
        cancelText="继续编辑"
        onConfirm={() => {
          setDiscardConfirmOpen(false)
          onOpenChange(false)
        }}
      />
    </>
  )
}
