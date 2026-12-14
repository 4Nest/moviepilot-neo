import { useEffect, useRef, useState } from 'react'
import { Film, Loader2, Search, X } from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  EmptyState,
  Input,
  QueryErrorState,
  cn,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { MediaItem } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'

export type MediaDataSource = 'themoviedb' | 'douban' | 'bangumi' | 'anilist'

export const MEDIA_SOURCE_OPTIONS: Array<{ value: MediaDataSource; label: string }> = [
  { value: 'themoviedb', label: 'TheMovieDb' },
  { value: 'douban', label: '豆瓣' },
  { value: 'bangumi', label: 'Bangumi' },
  { value: 'anilist', label: 'AniList' },
]

export function getMediaIdLabel(source: MediaDataSource): string {
  switch (source) {
    case 'douban':
      return '豆瓣 ID'
    case 'bangumi':
      return 'Bangumi ID'
    case 'anilist':
      return 'AniList ID'
    case 'themoviedb':
    default:
      return 'TMDB ID'
  }
}

export interface MediaSelectorResult {
  id: string
  title: string
  rawTitle: string
  year?: string
  type?: string
  overview?: string
  poster?: string
  raw: MediaItem
}

function resolveNativeMediaId(item: MediaItem, source: MediaDataSource): string {
  if (source === 'douban' && item.douban_id) return String(item.douban_id)
  if (source === 'bangumi' && item.bangumi_id) return String(item.bangumi_id)
  if (source === 'anilist' && item.anilist_id) return String(item.anilist_id)
  if (source === 'themoviedb' && item.tmdb_id) return String(item.tmdb_id)
  const raw =
    item.media_id ||
    (item.tmdb_id ? String(item.tmdb_id) : '') ||
    item.douban_id ||
    (item.bangumi_id ? String(item.bangumi_id) : '') ||
    (item.anilist_id ? String(item.anilist_id) : '')
  if (!raw) return ''
  // 去掉可能自带的 "tmdb:" / "douban:" 前缀，仅保留原生数字或标识 ID
  const colonIdx = raw.indexOf(':')
  return colonIdx > 0 ? raw.slice(colonIdx + 1) : raw
}

function getW500Poster(url?: string): string {
  if (!url) return ''
  return url.replace('/original/', '/w500/')
}

export interface MediaIdSelectorDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  source: MediaDataSource
  initialKeyword?: string
  onSelect: (item: MediaSelectorResult) => void
}

/**
 * 1:1 复刻老 Neo `MediaIdSelector.vue`：
 * 支持按指定数据源（TMDB / 豆瓣 / Bangumi / AniList）实时检索影视并回填原生媒体 ID 与元数据。
 */
export function MediaIdSelectorDialog({
  open,
  onOpenChange,
  source,
  initialKeyword = '',
  onSelect,
}: MediaIdSelectorDialogProps) {
  const privacyMode = useUIStore(s => s.privacyMode)
  const [keyword, setKeyword] = useState(initialKeyword)
  const [loading, setLoading] = useState(false)
  const [searched, setSearched] = useState(false)
  const [searchError, setSearchError] = useState<string | null>(null)
  const [items, setItems] = useState<MediaSelectorResult[]>([])
  const [failedPosters, setFailedPosters] = useState<Record<string, boolean>>({})
  const reqSeqRef = useRef(0)

  useEffect(() => {
    reqSeqRef.current += 1
    if (!open) {
      setLoading(false)
      return
    }
    setKeyword(initialKeyword)
    setItems([])
    setSearched(false)
    setSearchError(null)
    setLoading(false)
    setFailedPosters({})
  }, [open, source, initialKeyword])

  const handleSearch = async () => {
    const q = keyword.trim()
    if (!q) return
    const seq = ++reqSeqRef.current
    setLoading(true)
    setSearched(true)
    setSearchError(null)
    try {
      const res = await api.get<MediaItem[] | { data?: MediaItem[] }>('media/search', {
        title: q,
        page: 1,
        count: 20,
        source,
      })
      if (seq !== reqSeqRef.current) return
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      const mapped: MediaSelectorResult[] = []
      const seen = new Set<string>()
      for (const item of list) {
        const id = resolveNativeMediaId(item, source)
        if (!id) continue
        const dedupeKey = `${item.type || ''}:${id}`
        if (seen.has(dedupeKey)) continue
        seen.add(dedupeKey)
        const rawTitle = item.title || item.original_title || '未命名'
        mapped.push({
          id,
          rawTitle,
          title: item.year ? `${rawTitle}（${item.year}）` : rawTitle,
          year: item.year,
          type: item.type,
          overview: item.overview || '',
          poster: getW500Poster(item.poster_path),
          raw: item,
        })
      }
      setItems(mapped)
      setFailedPosters({})
    } catch (err) {
      if (seq !== reqSeqRef.current) return
      setItems([])
      setSearchError(err instanceof Error && err.message.trim() ? err.message.trim() : `从 ${sourceLabel} 检索媒体失败，请稍后重试`)
    } finally {
      if (seq === reqSeqRef.current) {
        setLoading(false)
      }
    }
  }

  const sourceLabel = MEDIA_SOURCE_OPTIONS.find(o => o.value === source)?.label || source

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>搜索并选择媒体 ID</DialogTitle>
          <DialogDescription>当前数据源：{sourceLabel}，输入片名回车检索并点击结果绑定</DialogDescription>
        </DialogHeader>

        <div className="px-5 py-3 border-b border-[var(--border-subtle)] shrink-0">
          <form
            className="flex items-center gap-2"
            onSubmit={e => {
              e.preventDefault()
              void handleSearch()
            }}
          >
            <div className="relative flex-1">
              <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
              <Input
                autoFocus
                value={keyword}
                onChange={e => setKeyword(e.target.value)}
                aria-label="搜索媒体关键词"
                placeholder="输入片名、番名或关键词搜索..."
                className="pl-8"
              />
            </div>
            <Button type="submit" size="sm" variant="primary" loading={loading} disabled={!keyword.trim()}>
              搜索
            </Button>
          </form>
        </div>

        <DialogBody className="p-0 min-h-[240px]">
          {loading ? (
            <div className="py-12 flex items-center justify-center gap-2 text-xs text-[var(--fg-muted)]">
              <Loader2 className="h-4 w-4 animate-spin" />
              正在从 {sourceLabel} 检索媒体...
            </div>
          ) : searchError ? (
            <QueryErrorState
              framed={false}
              title={`检索 ${sourceLabel} 失败`}
              error={searchError}
              onRetry={() => void handleSearch()}
              className="py-10"
            />
          ) : items.length === 0 ? (
            <EmptyState
              icon={<Film className="h-7 w-7" />}
              title={searched ? '未找到匹配媒体' : '输入关键词搜索媒体'}
              description={searched ? '请尝试更换关键词或切换数据源后重试' : `将从 ${sourceLabel} 检索并自动提取 ${getMediaIdLabel(source)}`}
              className="py-10"
            />
          ) : (
            <div className="divide-y divide-[var(--mp-hairline)]">
              {items.map(item => {
                const key = `${item.type || 'media'}-${item.id}`
                const showPoster = Boolean(item.poster && !failedPosters[key])
                return (
                  <button
                    key={key}
                    type="button"
                    onClick={() => {
                      onSelect(item)
                      onOpenChange(false)
                    }}
                    className="w-full px-5 py-3 flex items-start gap-3 text-left hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
                  >
                    <div className="w-[50px] h-[75px] rounded-md overflow-hidden shrink-0 border border-[var(--mp-hairline)] bg-[var(--surface-recessed)] flex items-center justify-center">
                      {showPoster ? (
                        <img
                          src={item.poster}
                          alt={privacyMode ? '媒体海报' : item.title}
                          loading="lazy"
                          onError={() => setFailedPosters(prev => ({ ...prev, [key]: true }))}
                          className="h-full w-full object-cover mp-privacy-media"
                        />
                      ) : (
                        <Film className="h-4 w-4 text-[var(--fg-muted)]" />
                      )}
                    </div>
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] mp-privacy">
                          {item.title}
                        </span>
                        {item.type && <Badge tone="accent">{item.type}</Badge>}
                        <Badge tone="neutral" className="font-mono">
                          #{item.id}
                        </Badge>
                      </div>
                      {item.overview ? (
                        <p className="text-xs text-[var(--fg-muted)] line-clamp-2 leading-5 mp-privacy">
                          {item.overview}
                        </p>
                      ) : (
                        <p className="text-xs text-[var(--fg-muted)]">点击绑定该媒体编号</p>
                      )}
                    </div>
                  </button>
                )
              })}
            </div>
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

export interface MediaIdFieldProps {
  id?: string
  source: MediaDataSource
  value: string
  onChange: (value: string) => void
  onSelectMedia?: (item: MediaSelectorResult) => void
  disabled?: boolean
  placeholder?: string
  initialSearchKeyword?: string
  className?: string
}

/**
 * 复用型媒体 ID 输入 + 实时搜索绑定组合控件。
 */
export function MediaIdField({
  id,
  source,
  value,
  onChange,
  onSelectMedia,
  disabled = false,
  placeholder,
  initialSearchKeyword = '',
  className,
}: MediaIdFieldProps) {
  const [selectorOpen, setSelectorOpen] = useState(false)

  return (
    <>
      <div className={cn('flex items-center gap-1.5', className)}>
        <div className="relative flex-1 min-w-0">
          <Input
            id={id}
            value={value}
            onChange={e => onChange(e.target.value)}
            disabled={disabled}
            aria-label={getMediaIdLabel(source)}
            placeholder={placeholder || `留空自动识别，或点击右侧搜索 ${getMediaIdLabel(source)}`}
            className="font-mono text-xs pr-7"
          />
          {value && !disabled && (
            <button
              type="button"
              aria-label="清空媒体 ID"
              title="清空媒体 ID"
              onClick={() => onChange('')}
              className="mp-touch-target absolute right-2 top-1/2 -translate-y-1/2 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
        <Button
          type="button"
          size="icon"
          variant="secondary"
          disabled={disabled}
          title={`搜索 ${getMediaIdLabel(source)}`}
          aria-label={`搜索 ${getMediaIdLabel(source)}`}
          onClick={() => setSelectorOpen(true)}
          className="h-8.5 w-8.5 shrink-0"
        >
          <Search className="h-3.5 w-3.5" />
        </Button>
      </div>

      <MediaIdSelectorDialog
        open={selectorOpen}
        onOpenChange={setSelectorOpen}
        source={source}
        initialKeyword={initialSearchKeyword}
        onSelect={item => {
          onChange(item.id)
          onSelectMedia?.(item)
        }}
      />
    </>
  )
}
