import { useEffect, useId, useRef, useState } from 'react'
import { CheckCircle2, MinusCircle, Sparkles, Square, XCircle } from 'lucide-react'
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
  Input,
  Label,
  NumberInput,
  ProgressBar,
  Select,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { FileItem } from '@/lib/api/types'
import {
  MEDIA_SOURCE_OPTIONS,
  MediaIdField,
  getMediaIdLabel,
  type MediaDataSource,
  type MediaSelectorResult,
} from '@/features/search/MediaIdSelector'
import { useUIStore } from '@/stores/uiStore'

export interface ScrapeDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  items: FileItem[]
  storage?: string
  defaultTmdbId?: string
  defaultMediaType?: string
  onSuccess?: () => void
}

interface ScrapeApiResponse {
  success?: boolean
  message?: string
  data?: {
    nfo_files?: string[]
    images?: string[]
  }
}

interface ScrapeItemOutcome {
  item: FileItem
  status: 'ok' | 'fail' | 'cancelled'
  message?: string
  nfoCount?: number
}

interface ScrapeProgressState {
  done: number
  total: number
  currentName: string
  stopping: boolean
}

function normalizeScrapeMediaType(raw?: string): '' | '电影' | '电视剧' {
  const s = (raw || '').trim().toLowerCase()
  if (s === '电影' || s === 'movie') return '电影'
  if (s === '电视剧' || s === 'tv' || s === 'series') return '电视剧'
  return ''
}

function isAbortError(err: unknown): boolean {
  return (
    (err instanceof DOMException && err.name === 'AbortError') ||
    (err instanceof Error && err.name === 'AbortError')
  )
}

/**
 * 1:1 复刻老 Neo `ScrapeDialog.vue` 独立原地刮削弹窗：
 * 调用 `POST /api/v1/media/scrape/{storage}` 原地生成 `.nfo` 和 `poster.jpg` 元数据文件，绝不移动或重命名视频文件。
 * 批量模式支持实时进度条、随时中止剩余任务与逐项成功/失败汇总。
 */
export function ScrapeDialog({
  open,
  onOpenChange,
  items,
  storage = 'local',
  defaultTmdbId = '',
  defaultMediaType = '',
  onSuccess,
}: ScrapeDialogProps) {
  const idPrefix = useId()
  const privacyMode = useUIStore(s => s.privacyMode)
  const [mediaType, setMediaType] = useState<'' | '电影' | '电视剧'>('')
  const [mediaSource, setMediaSource] = useState<MediaDataSource>('themoviedb')
  const [mediaId, setMediaId] = useState('')
  const [title, setTitle] = useState('')
  const [year, setYear] = useState('')
  const [season, setSeason] = useState('')
  const [episode, setEpisode] = useState('')

  const [isRunning, setIsRunning] = useState(false)
  const [progress, setProgress] = useState<ScrapeProgressState | null>(null)
  const [outcomes, setOutcomes] = useState<ScrapeItemOutcome[] | null>(null)
  const cancelRef = useRef(false)
  const abortRef = useRef<AbortController | null>(null)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      cancelRef.current = true
      abortRef.current?.abort()
    }
  }, [])

  useEffect(() => {
    if (!open) return
    setMediaType(normalizeScrapeMediaType(defaultMediaType))
    setMediaSource('themoviedb')
    setMediaId(defaultTmdbId || '')
    setTitle('')
    setYear('')
    setSeason('')
    setEpisode('')
    setIsRunning(false)
    setProgress(null)
    setOutcomes(null)
    cancelRef.current = false
    abortRef.current = null
  }, [open, defaultTmdbId, defaultMediaType])

  const handleSelectMedia = (picked: MediaSelectorResult) => {
    const resolvedType = normalizeScrapeMediaType(picked.type)
    if (resolvedType) setMediaType(resolvedType)
    if (picked.rawTitle) setTitle(picked.rawTitle)
    if (picked.year) setYear(picked.year)
  }

  const handleStopRemaining = () => {
    if (!isRunning) return
    cancelRef.current = true
    abortRef.current?.abort()
    setProgress(prev => (prev ? { ...prev, stopping: true } : prev))
  }

  const handleStartScrape = async () => {
    if (isRunning) return
    if (items.length === 0) {
      toast.error('未选择待刮削文件或目录')
      return
    }

    cancelRef.current = false
    setIsRunning(true)
    setOutcomes(null)
    setProgress({
      done: 0,
      total: items.length,
      currentName: items[0]?.name || '',
      stopping: false,
    })

    const trimmedId = mediaId.trim()
    const tmdbNum = mediaSource === 'themoviedb' && /^\d+$/.test(trimmedId) ? Number(trimmedId) : undefined
    const bangumiNum = mediaSource === 'bangumi' && /^\d+$/.test(trimmedId) ? Number(trimmedId) : undefined
    const doubanStr = mediaSource === 'douban' && trimmedId ? trimmedId : undefined
    const seasonNum = season.trim() !== '' && /^\d+$/.test(season.trim()) ? Number(season.trim()) : undefined
    const episodeNum = episode.trim() !== '' && /^\d+$/.test(episode.trim()) ? Number(episode.trim()) : undefined

    const collected: ScrapeItemOutcome[] = []
    let okCount = 0
    let failCount = 0
    let cancelledCount = 0
    let totalNfo = 0
    let firstError = ''

    for (let idx = 0; idx < items.length; idx += 1) {
      const item = items[idx]
      if (cancelRef.current) {
        for (let rest = idx; rest < items.length; rest += 1) {
          collected.push({ item: items[rest], status: 'cancelled', message: '已手动停止' })
          cancelledCount += 1
        }
        break
      }

      if (mountedRef.current) {
        setProgress({
          done: idx,
          total: items.length,
          currentName: item.name || item.path,
          stopping: cancelRef.current,
        })
      }

      const controller = new AbortController()
      abortRef.current = controller
      const itemStorage = (item.storage || storage || 'local').toLowerCase()

      try {
        const res = await api.post<ScrapeApiResponse>(
          `media/scrape/${encodeURIComponent(itemStorage)}`,
          {
            storage: itemStorage,
            path: item.path,
            name: item.name,
            type: item.type,
            type_name: mediaType || undefined,
            media_type: mediaType || undefined,
            media_source: trimmedId ? mediaSource : undefined,
            media_id: trimmedId || undefined,
            tmdbid: tmdbNum,
            doubanid: doubanStr,
            bangumiid: bangumiNum,
            title: title.trim() || undefined,
            year: year.trim() || undefined,
            season: mediaType !== '电影' ? seasonNum : undefined,
            episode: mediaType !== '电影' ? episodeNum : undefined,
          },
          { signal: controller.signal },
        )
        if (res && res.success === false) {
          const msg = res.message || '原地刮削失败'
          failCount += 1
          firstError ||= msg
          collected.push({ item, status: 'fail', message: msg })
        } else {
          const nfoCount = Array.isArray(res?.data?.nfo_files) ? res.data.nfo_files.length : 0
          okCount += 1
          totalNfo += nfoCount
          collected.push({ item, status: 'ok', nfoCount })
        }
      } catch (err) {
        if (cancelRef.current || isAbortError(err)) {
          for (let rest = idx; rest < items.length; rest += 1) {
            collected.push({ item: items[rest], status: 'cancelled', message: '已手动停止' })
            cancelledCount += 1
          }
          break
        }
        const msg = err instanceof Error ? err.message : '原地刮削失败'
        failCount += 1
        firstError ||= msg
        collected.push({ item, status: 'fail', message: msg })
      } finally {
        if (abortRef.current === controller) {
          abortRef.current = null
        }
      }

      if (mountedRef.current) {
        setProgress({
          done: idx + 1,
          total: items.length,
          currentName: item.name || item.path,
          stopping: cancelRef.current,
        })
      }
    }

    if (!mountedRef.current) return
    setIsRunning(false)

    if (okCount > 0) {
      onSuccess?.()
    }

    const showSummary = items.length > 1 || failCount > 0 || cancelledCount > 0
    if (showSummary) {
      setOutcomes(collected)
      if (cancelledCount > 0) {
        toast.info(`已停止刮削：成功 ${okCount} 项，失败 ${failCount} 项，已跳过 ${cancelledCount} 项`)
      } else if (failCount > 0) {
        toast.error(
          okCount > 0
            ? `原地刮削部分失败：成功 ${okCount}/${items.length}（${firstError}）`
            : firstError || '原地刮削失败',
        )
      } else {
        toast.success(
          totalNfo > 0
            ? `原地刮削完成（已处理 ${okCount} 项，写入 ${totalNfo} 份 NFO，源文件未移动）`
            : `原地刮削完成（已处理 ${okCount} 项，源文件未移动）`,
        )
      }
      return
    }

    toast.success(
      totalNfo > 0
        ? `原地刮削完成（已处理 ${okCount} 项，写入 ${totalNfo} 份 NFO，源文件未移动）`
        : `原地刮削完成（已处理 ${okCount} 项，源文件未移动）`,
    )
    onOpenChange(false)
  }

  const subtitle =
    items.length > 1
      ? `将原地为选中的 ${items.length} 个项目写入 NFO 与海报（不移动原文件）`
      : items[0]?.path || ''

  const okTotal = outcomes ? outcomes.filter(o => o.status === 'ok').length : 0
  const failTotal = outcomes ? outcomes.filter(o => o.status === 'fail').length : 0
  const cancelTotal = outcomes ? outcomes.filter(o => o.status === 'cancelled').length : 0
  const progressPercent = progress && progress.total > 0 ? Math.round((progress.done / progress.total) * 100) : 0

  return (
    <Dialog open={open} onOpenChange={next => (!isRunning ? onOpenChange(next) : undefined)}>
      <DialogContent size="md" hideClose={isRunning}>
        <DialogHeader>
          <div className="flex items-center gap-2.5 min-w-0">
            <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
              <Sparkles className="h-4 w-4" />
            </span>
            <div className="min-w-0">
              <DialogTitle>原地刮削元数据</DialogTitle>
              <DialogDescription
                className={cn('font-mono truncate', items.length === 1 && 'mp-privacy')}
                title={privacyMode || items.length > 1 ? undefined : subtitle}
              >
                {subtitle}
              </DialogDescription>
            </div>
          </div>
        </DialogHeader>

        <DialogBody className="space-y-4">
          {isRunning && progress ? (
            <div className="mp-well p-3.5 space-y-2.5" role="status" aria-live="polite">
              <div className="flex items-center justify-between gap-2 text-xs">
                <span className="font-medium text-[var(--fg-primary)] tabular-nums">
                  {progress.stopping ? '正在停止剩余任务…' : `已完成 ${progress.done} / ${progress.total}`}
                </span>
                <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">{progressPercent}%</span>
              </div>
              <ProgressBar value={progressPercent} tone={progress.stopping ? 'warn' : 'accent'} />
              <div className="flex items-center gap-1.5 text-xs text-[var(--fg-secondary)] min-w-0">
                <span className="shrink-0 text-[var(--fg-muted)]">当前项：</span>
                <span
                  className="font-mono truncate mp-privacy"
                  title={privacyMode ? undefined : progress.currentName}
                >
                  {progress.currentName || '—'}
                </span>
              </div>
            </div>
          ) : outcomes ? (
            <div className="space-y-3">
              <div className="mp-well px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="text-[var(--fg-secondary)] tabular-nums">
                  处理完成：成功 <strong className="text-[var(--status-ok)]">{okTotal}</strong> 项
                  {failTotal > 0 ? (
                    <>
                      {' '}· 失败 <strong className="text-[var(--status-err)]">{failTotal}</strong> 项
                    </>
                  ) : null}
                  {cancelTotal > 0 ? (
                    <>
                      {' '}· 已停止 <strong className="text-[var(--status-warn)]">{cancelTotal}</strong> 项
                    </>
                  ) : null}
                </span>
                <Badge tone={failTotal > 0 ? 'err' : cancelTotal > 0 ? 'warn' : 'ok'}>
                  {outcomes.length} 项
                </Badge>
              </div>
              <div className="mp-well p-1.5 max-h-64 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
                {outcomes.map((entry, idx) => (
                  <div key={`${entry.item.path}-${idx}`} className="px-2 py-2 flex items-start gap-2 text-xs">
                    {entry.status === 'ok' ? (
                      <CheckCircle2 className="h-3.5 w-3.5 text-[var(--status-ok)] shrink-0 mt-0.5" />
                    ) : entry.status === 'fail' ? (
                      <XCircle className="h-3.5 w-3.5 text-[var(--status-err)] shrink-0 mt-0.5" />
                    ) : (
                      <MinusCircle className="h-3.5 w-3.5 text-[var(--status-warn)] shrink-0 mt-0.5" />
                    )}
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div
                        className="font-mono text-[var(--fg-primary)] truncate mp-privacy"
                        title={privacyMode ? undefined : entry.item.path}
                      >
                        {entry.item.name || entry.item.path}
                      </div>
                      {entry.status === 'ok' ? (
                        <div className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                          {entry.nfoCount && entry.nfoCount > 0
                            ? `成功（写入 ${entry.nfoCount} 份 NFO）`
                            : '成功（源文件未移动）'}
                        </div>
                      ) : (
                        <div
                          className={cn(
                            'text-[11px] break-words',
                            entry.status === 'fail' ? 'text-[var(--status-err)]' : 'text-[var(--status-warn)]',
                          )}
                        >
                          {entry.message || (entry.status === 'fail' ? '原地刮削失败' : '已手动停止')}
                        </div>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          ) : (
            <>
              <div className="mp-well px-3.5 py-2.5 flex items-center justify-between gap-2 text-xs">
                <span className="text-[var(--fg-secondary)]">
                  原地生成 <code className="font-mono text-[var(--fg-primary)]">.nfo</code> 与{' '}
                  <code className="font-mono text-[var(--fg-primary)]">poster.jpg</code>，不会移动或重命名媒体文件
                </span>
                <Badge tone="accent">{items.length} 项</Badge>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label htmlFor={`${idPrefix}-media-type`}>媒体类型</Label>
                  <Select
                    id={`${idPrefix}-media-type`}
                    value={mediaType}
                    onValueChange={v => {
                      const next = v as '' | '电影' | '电视剧'
                      setMediaType(next)
                      if (!next) setMediaId('')
                    }}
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
                    }}
                    options={MEDIA_SOURCE_OPTIONS}
                  />
                </div>

                <div className="sm:col-span-2">
                  <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">
                    {getMediaIdLabel(mediaSource)}（可选）
                  </div>
                  <MediaIdField
                    source={mediaSource}
                    value={mediaId}
                    onChange={setMediaId}
                    initialSearchKeyword={items[0]?.name || ''}
                    onSelectMedia={handleSelectMedia}
                  />
                </div>
              </div>

              {/* 可选元数据微调 */}
              <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5">
                <div className="col-span-2">
                  <Label htmlFor={`${idPrefix}-title`}>片名（可选覆盖）</Label>
                  <Input
                    id={`${idPrefix}-title`}
                    value={title}
                    onChange={e => setTitle(e.target.value)}
                    placeholder="留空自动识别"
                    className="mp-privacy"
                  />
                </div>
                <div>
                  <Label htmlFor={`${idPrefix}-year`}>年份</Label>
                  <Input
                    id={`${idPrefix}-year`}
                    value={year}
                    onChange={e => setYear(e.target.value)}
                    placeholder="如 2024"
                    className="tabular-nums text-xs"
                  />
                </div>
                {mediaType !== '电影' && (
                  <div>
                    <Label htmlFor={`${idPrefix}-season`}>季号</Label>
                    <NumberInput
                      id={`${idPrefix}-season`}
                      min={0}
                      allowEmpty
                      value={season}
                      onValueChange={n => setSeason(String(n))}
                      onEmpty={() => setSeason('')}
                      placeholder="自动"
                    />
                  </div>
                )}
                {mediaType !== '电影' && items.length === 1 && items[0]?.type === 'file' && (
                  <div className="col-span-2 sm:col-span-2">
                    <Label htmlFor={`${idPrefix}-episode`}>集号（可选）</Label>
                    <NumberInput
                      id={`${idPrefix}-episode`}
                      min={1}
                      allowEmpty
                      value={episode}
                      onValueChange={n => setEpisode(String(n))}
                      onEmpty={() => setEpisode('')}
                      placeholder="单文件可指定集号"
                    />
                  </div>
                )}
              </div>
            </>
          )}
        </DialogBody>

        <DialogFooter>
          {isRunning ? (
            <Button
              variant="danger"
              size="sm"
              disabled={progress?.stopping}
              onClick={handleStopRemaining}
            >
              <Square className="h-3.5 w-3.5" />
              {progress?.stopping ? '正在停止…' : '停止剩余任务'}
            </Button>
          ) : outcomes ? (
            <Button variant="primary" size="sm" onClick={() => onOpenChange(false)}>
              关闭
            </Button>
          ) : (
            <>
              <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
                取消
              </Button>
              <Button
                variant="primary"
                size="sm"
                disabled={items.length === 0}
                onClick={() => void handleStartScrape()}
              >
                <Sparkles className="h-3.5 w-3.5" />
                开始原地刮削
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
