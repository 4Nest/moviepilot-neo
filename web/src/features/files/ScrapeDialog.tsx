import { useEffect, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Sparkles } from 'lucide-react'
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
  Select,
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

function normalizeScrapeMediaType(raw?: string): '' | '电影' | '电视剧' {
  const s = (raw || '').trim().toLowerCase()
  if (s === '电影' || s === 'movie') return '电影'
  if (s === '电视剧' || s === 'tv' || s === 'series') return '电视剧'
  return ''
}

/**
 * 1:1 复刻老 Neo `ScrapeDialog.vue` 独立原地刮削弹窗：
 * 调用 `POST /api/v1/media/scrape/{storage}` 原地生成 `.nfo` 和 `poster.jpg` 元数据文件，绝不移动或重命名视频文件。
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
  const [mediaType, setMediaType] = useState<'' | '电影' | '电视剧'>('')
  const [mediaSource, setMediaSource] = useState<MediaDataSource>('themoviedb')
  const [mediaId, setMediaId] = useState('')
  const [title, setTitle] = useState('')
  const [year, setYear] = useState('')
  const [season, setSeason] = useState('')
  const [episode, setEpisode] = useState('')

  useEffect(() => {
    if (!open) return
    setMediaType(normalizeScrapeMediaType(defaultMediaType))
    setMediaSource('themoviedb')
    setMediaId(defaultTmdbId || '')
    setTitle('')
    setYear('')
    setSeason('')
    setEpisode('')
  }, [open, defaultTmdbId, defaultMediaType])

  const handleSelectMedia = (picked: MediaSelectorResult) => {
    const resolvedType = normalizeScrapeMediaType(picked.type)
    if (resolvedType) setMediaType(resolvedType)
    if (picked.rawTitle) setTitle(picked.rawTitle)
    if (picked.year) setYear(picked.year)
  }

  const scrapeMut = useMutation({
    mutationFn: async () => {
      if (items.length === 0) throw new Error('未选择待刮削文件或目录')
      let okCount = 0
      let failCount = 0
      let firstError = ''
      let totalNfo = 0

      const trimmedId = mediaId.trim()
      const tmdbNum = mediaSource === 'themoviedb' && /^\d+$/.test(trimmedId) ? Number(trimmedId) : undefined
      const bangumiNum = mediaSource === 'bangumi' && /^\d+$/.test(trimmedId) ? Number(trimmedId) : undefined
      const doubanStr = mediaSource === 'douban' && trimmedId ? trimmedId : undefined
      const seasonNum = season.trim() !== '' && /^\d+$/.test(season.trim()) ? Number(season.trim()) : undefined
      const episodeNum = episode.trim() !== '' && /^\d+$/.test(episode.trim()) ? Number(episode.trim()) : undefined

      for (const item of items) {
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
          )
          if (res && res.success === false) {
            failCount += 1
            firstError ||= res.message || '原地刮削失败'
          } else {
            okCount += 1
            totalNfo += Array.isArray(res?.data?.nfo_files) ? res.data.nfo_files.length : 0
          }
        } catch (err) {
          failCount += 1
          firstError ||= err instanceof Error ? err.message : '原地刮削失败'
        }
      }
      return { okCount, failCount, firstError, totalNfo, total: items.length }
    },
    onSuccess: result => {
      if (result.failCount > 0) {
        toast.error(
          result.okCount > 0
            ? `原地刮削部分失败：成功 ${result.okCount}/${result.total}（${result.firstError}）`
            : result.firstError || '原地刮削失败',
        )
        if (result.okCount > 0) {
          onSuccess?.()
        }
        return
      }
      toast.success(
        result.totalNfo > 0
          ? `原地刮削完成（已处理 ${result.okCount} 项，写入 ${result.totalNfo} 份 NFO，源文件未移动）`
          : `原地刮削完成（已处理 ${result.okCount} 项，源文件未移动）`,
      )
      onSuccess?.()
      onOpenChange(false)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '原地刮削失败'),
  })

  const subtitle =
    items.length > 1
      ? `将原地为选中的 ${items.length} 个项目写入 NFO 与海报（不移动原文件）`
      : items[0]?.path || ''

  return (
    <Dialog open={open} onOpenChange={next => (!scrapeMut.isPending ? onOpenChange(next) : undefined)}>
      <DialogContent size="md">
        <DialogHeader>
          <div className="flex items-center gap-2.5 min-w-0">
            <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
              <Sparkles className="h-4 w-4" />
            </span>
            <div className="min-w-0">
              <DialogTitle>原地刮削元数据</DialogTitle>
              <DialogDescription className="font-mono truncate">{subtitle}</DialogDescription>
            </div>
          </div>
        </DialogHeader>

        <DialogBody className="space-y-4">
          <div className="mp-well px-3.5 py-2.5 flex items-center justify-between gap-2 text-xs">
            <span className="text-[var(--fg-secondary)]">
              原地生成 <code className="font-mono text-[var(--fg-primary)]">.nfo</code> 与{' '}
              <code className="font-mono text-[var(--fg-primary)]">poster.jpg</code>，不会移动或重命名媒体文件
            </span>
            <Badge tone="accent">{items.length} 项</Badge>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <Label>媒体类型</Label>
              <Select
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
              <Label>识别数据源</Label>
              <Select
                value={mediaSource}
                onValueChange={v => {
                  setMediaSource(v as MediaDataSource)
                  setMediaId('')
                }}
                options={MEDIA_SOURCE_OPTIONS}
              />
            </div>

            <div className="sm:col-span-2">
              <Label>{getMediaIdLabel(mediaSource)}（可选）</Label>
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
              <Label>片名（可选覆盖）</Label>
              <Input
                value={title}
                onChange={e => setTitle(e.target.value)}
                placeholder="留空自动识别"
              />
            </div>
            <div>
              <Label>年份</Label>
              <Input
                value={year}
                onChange={e => setYear(e.target.value)}
                placeholder="如 2024"
                className="tabular-nums text-xs"
              />
            </div>
            {mediaType !== '电影' && (
              <div>
                <Label>季号</Label>
                <Input
                  type="number"
                  min={0}
                  value={season}
                  onChange={e => setSeason(e.target.value)}
                  placeholder="自动"
                  className="tabular-nums text-xs"
                />
              </div>
            )}
            {mediaType !== '电影' && items.length === 1 && items[0]?.type === 'file' && (
              <div className="col-span-2 sm:col-span-2">
                <Label>集号（可选）</Label>
                <Input
                  type="number"
                  min={1}
                  value={episode}
                  onChange={e => setEpisode(e.target.value)}
                  placeholder="单文件可指定集号"
                  className="tabular-nums text-xs"
                />
              </div>
            )}
          </div>
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" size="sm" disabled={scrapeMut.isPending} onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={scrapeMut.isPending}
            disabled={items.length === 0}
            onClick={() => scrapeMut.mutate()}
          >
            <Sparkles className="h-3.5 w-3.5" />
            开始原地刮削
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
