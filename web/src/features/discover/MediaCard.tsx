import React, { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { Check, ChevronLeft, ChevronRight, Film, Heart, Search, Star, Tv } from 'lucide-react'
import { Skeleton, cn } from '@/design-system'
import { api } from '@/lib/api/client'
import { isInternalCategorySlug, resolveMediaImageUrl } from '@/lib/mediaImage'
import type { MediaItem, SubscribeItem } from '@/lib/api/types'
import { SearchSiteDialog, loadStoredSearchSelection } from '@/features/search/SearchSiteDialog'
import { useUIStore } from '@/stores/uiStore'
import { MediaSourceBadge, normalizeMediaSource } from './MediaSourceBadge'
import { SubscribeSeasonDialog } from './SubscribeSeasonDialog'

export const TMDB_GENRE_ID_MAP: Record<number, string> = {
  12: '冒险',
  14: '奇幻',
  16: '动画',
  18: '剧情',
  27: '恐怖',
  28: '动作',
  35: '喜剧',
  36: '历史',
  37: '西部',
  53: '惊悚',
  80: '犯罪',
  99: '纪录片',
  878: '科幻',
  9648: '悬疑',
  10402: '音乐',
  10749: '爱情',
  10751: '家庭',
  10752: '战争',
  10759: '动作冒险',
  10762: '儿童',
  10763: '新闻',
  10764: '真人秀',
  10765: '科幻奇幻',
  10766: '肥皂剧',
  10767: '脱口秀',
  10768: '战争政治',
  10770: '电视电影',
}

export interface ExtendedMediaItem extends MediaItem {
  genre_ids?: number[]
  en_title?: string
  extra?: Record<string, unknown>
}

function safeTrim(raw: unknown): string {
  if (typeof raw === 'string') return raw.trim()
  if (typeof raw === 'number' && Number.isFinite(raw)) return String(raw)
  return ''
}

export function normalizeMediaTypeText(raw?: unknown): '电影' | '电视剧' | '其他' {
  const s = safeTrim(raw).toLowerCase()
  if (s === '电影' || s === 'movie' || s === 'movies' || s === 'film' || s === 'films') return '电影'
  if (s === '电视剧' || s === '剧集' || s === 'tv' || s === 'series' || s === 'tvshows' || s === 'anime' || s === '动漫') {
    return '电视剧'
  }
  return '其他'
}

export function resolveMediaRouteId(item: MediaItem, fallbackSource = 'tmdb'): string {
  if (item.tmdb_id) return `tmdb:${item.tmdb_id}`
  if (item.douban_id) return `douban:${item.douban_id}`
  if (item.bangumi_id) return `bangumi:${item.bangumi_id}`
  if (item.anilist_id) return `anilist:${item.anilist_id}`
  if (item.mediaid_prefix && item.media_id) return `${item.mediaid_prefix}:${item.media_id}`
  const normSource = item.source === 'themoviedb' ? 'tmdb' : item.source || fallbackSource
  return `${normSource}:${item.media_id || encodeURIComponent(item.title || 'unknown')}`
}

export function buildMediaDetailHref(item: MediaItem, fallbackSource = 'tmdb', fallbackType?: string): string {
  const routeId = resolveMediaRouteId(item, fallbackSource)
  const typeText = normalizeMediaTypeText(item.type || fallbackType)
  const typeParam = typeText === '其他' ? fallbackType || '电影' : typeText
  return `/media/${encodeURIComponent(routeId)}?type=${encodeURIComponent(typeParam)}`
}

export function buildSubscribedMediaKeySet(subscribes?: SubscribeItem[] | null): Set<string> {
  const set = new Set<string>()
  if (!Array.isArray(subscribes)) return set
  for (const sub of subscribes) {
    if (sub.tmdbid) set.add(`tmdb:${sub.tmdbid}`)
    if (sub.doubanid) set.add(`douban:${sub.doubanid}`)
    if (sub.bangumiid) set.add(`bangumi:${sub.bangumiid}`)
    if (sub.imdbid) set.add(`imdb:${sub.imdbid}`)
    if (sub.name) {
      const k = safeTrim(sub.name).toLowerCase()
      if (k) set.add(`title:${k}`)
    }
  }
  return set
}

export function isMediaInSubscribedSet(item: MediaItem, subSet?: Set<string>): boolean {
  if (!subSet || subSet.size === 0) return false
  if (item.tmdb_id && subSet.has(`tmdb:${item.tmdb_id}`)) return true
  if (item.douban_id && subSet.has(`douban:${item.douban_id}`)) return true
  if (item.bangumi_id && subSet.has(`bangumi:${item.bangumi_id}`)) return true
  if (item.imdb_id && subSet.has(`imdb:${item.imdb_id}`)) return true
  const t = safeTrim(item.title).toLowerCase()
  if (t && subSet.has(`title:${t}`)) return true
  return false
}

export function findMatchingSubscribe(
  item: MediaItem,
  subscribes?: SubscribeItem[] | null,
  season?: number,
): SubscribeItem | undefined {
  if (!Array.isArray(subscribes) || subscribes.length === 0) return undefined
  const titleKey = safeTrim(item.title).toLowerCase()
  const matched = subscribes.filter(sub => {
    if (item.tmdb_id && sub.tmdbid && sub.tmdbid === item.tmdb_id) return true
    if (item.douban_id && sub.doubanid && String(sub.doubanid) === String(item.douban_id)) return true
    if (item.bangumi_id && sub.bangumiid && String(sub.bangumiid) === String(item.bangumi_id)) return true
    if (item.imdb_id && sub.imdbid && sub.imdbid === item.imdb_id) return true
    if (titleKey && safeTrim(sub.name).toLowerCase() === titleKey) return true
    return false
  })
  if (matched.length === 0) return undefined
  if (season !== undefined) {
    return matched.find(sub => sub.season === season)
  }
  return matched[0]
}

/* ==================== 全局视口入库状态并发节流查询队列 ==================== */
const EXISTS_CACHE_TTL_MS = 5 * 60_000
const EXISTS_MAX_CONCURRENCY = 4
const existsMemoryCache = new Map<string, { exists: boolean; ts: number }>()
const existsInFlight = new Map<string, Promise<boolean>>()
const existsWaitQueue: Array<() => void> = []
let existsActiveCount = 0

function runWithExistsConcurrency<T>(task: () => Promise<T>): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const start = () => {
      existsActiveCount += 1
      task()
        .then(resolve, reject)
        .finally(() => {
          existsActiveCount -= 1
          const next = existsWaitQueue.shift()
          if (next) next()
        })
    }
    if (existsActiveCount < EXISTS_MAX_CONCURRENCY) {
      start()
    } else {
      existsWaitQueue.push(start)
    }
  })
}

function buildExistsCacheKey(item: MediaItem, typeLabel: string): string | null {
  if (item.tmdb_id) return `tmdb:${item.tmdb_id}:${typeLabel}`
  const title = safeTrim(item.title).toLowerCase()
  if (!title) return null
  return `title:${title}:${item.year || ''}:${typeLabel}`
}

async function queryMediaExistsThrottled(item: MediaItem, typeLabel: string): Promise<boolean> {
  const key = buildExistsCacheKey(item, typeLabel)
  if (!key) return false
  const cached = existsMemoryCache.get(key)
  if (cached && Date.now() - cached.ts < EXISTS_CACHE_TTL_MS) {
    return cached.exists
  }
  const pending = existsInFlight.get(key)
  if (pending) return pending

  const promise = runWithExistsConcurrency(async () => {
    try {
      const res = await api.get<{ item?: { id?: string | number } | null; exists?: boolean }>('mediaserver/exists', {
        tmdbid: item.tmdb_id || undefined,
        title: item.title || undefined,
        year: item.year || undefined,
        mtype: typeLabel === '其他' ? undefined : typeLabel,
      })
      const found = Boolean(res?.item?.id || res?.exists)
      existsMemoryCache.set(key, { exists: found, ts: Date.now() })
      return found
    } catch {
      return false
    } finally {
      existsInFlight.delete(key)
    }
  })
  existsInFlight.set(key, promise)
  return promise
}

export function clearMediaExistsCache() {
  existsMemoryCache.clear()
}

function extractTagsText(item: ExtendedMediaItem): string {
  const tags: string[] = []
  const push = (v?: unknown) => {
    const clean = safeTrim(v)
    if (!clean || isInternalCategorySlug(clean)) return
    if (!tags.includes(clean)) tags.push(clean)
  }
  if (Array.isArray(item.genres)) {
    for (const g of item.genres as Array<string | { name?: string }>) {
      push(typeof g === 'string' ? g : g?.name)
    }
  } else if (Array.isArray(item.genre_ids)) {
    for (const id of item.genre_ids) push(TMDB_GENRE_ID_MAP[id])
  }
  if (item.category) push(item.category)
  // Bangumi 每日放送补充星期放送标签，避免卡片元信息空洞
  const weekday = item.extra && typeof item.extra === 'object' ? safeTrim(item.extra.weekday_cn) : ''
  if (weekday) {
    if (tags.length === 0) push('动画')
    push(`${weekday}放送`)
  }
  return tags.slice(0, 4).join(' · ')
}

function extractSubLineText(item: ExtendedMediaItem): string {
  if (Array.isArray(item.actors) && item.actors.length > 0) {
    return item.actors
      .slice(0, 4)
      .map(a => (typeof a === 'string' ? safeTrim(a) : safeTrim(a?.name)))
      .filter(Boolean)
      .join(' / ')
  }
  const overview = safeTrim(item.overview).replace(/\s+/g, ' ')
  if (overview) return overview
  const orig = safeTrim(item.original_title)
  if (orig && orig !== safeTrim(item.title)) return orig
  return ''
}

export interface MediaCardProps {
  item: ExtendedMediaItem
  fallbackSource?: string
  fallbackType?: string
  subscribed?: boolean
  exists?: boolean
  headingLevel?: 'h2' | 'h3'
  onSubscribe?: (item: ExtendedMediaItem) => void
  onSearch?: (item: ExtendedMediaItem) => void
  className?: string
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `MediaCard.vue` 2:3 海报卡片：
 * 常态左上类型微圆点胶囊、右上已入库实绿勾或金星评分胶囊、右下数据源标；
 * 缺图态双主题编目底签；Hover 时上浮+海报微放 1.035× + 全幅深色渐变遮罩 + 固定双行元信息槽位 + 等宽「搜索」「订阅/已订阅」按钮。
 */
export function MediaCard({
  item,
  fallbackSource = 'tmdb',
  fallbackType,
  subscribed = false,
  exists = false,
  headingLevel = 'h3',
  onSubscribe,
  onSearch,
  className,
}: MediaCardProps) {
  const HeadingTag = headingLevel
  const navigate = useNavigate()
  const theme = useUIStore(s => s.theme)
  const privacyMode = useUIStore(s => s.privacyMode)
  const [imgFailed, setImgFailed] = useState(false)
  const [imgLoaded, setImgLoaded] = useState(false)
  const [hovering, setHovering] = useState(false)
  const [touchOpen, setTouchOpen] = useState(false)
  const [focusWithin, setFocusWithin] = useState(false)
  const [detectedExists, setDetectedExists] = useState(false)
  const [siteDialogOpen, setSiteDialogOpen] = useState(false)
  const [seasonDialogOpen, setSeasonDialogOpen] = useState(false)
  const cardRef = useRef<HTMLDivElement | null>(null)
  const imgRef = useRef<HTMLImageElement | null>(null)

  const rawPoster = !imgFailed ? safeTrim(item.poster_path) : ''
  const posterUrl = useMemo(() => resolveMediaImageUrl(rawPoster, 'w500') || '', [rawPoster])
  const showPlaceholder = !posterUrl || !imgLoaded
  const isLightFallback = showPlaceholder && theme === 'light'

  const typeLabel = normalizeMediaTypeText(item.type || fallbackType)
  const typeDotClass =
    typeLabel === '电影'
      ? 'bg-[var(--status-info)]'
      : typeLabel === '电视剧'
        ? 'bg-[var(--accent-primary)]'
        : 'bg-[var(--fg-muted)]'

  const title = item.title || item.original_title || '未命名'
  const score = typeof item.vote_average === 'number' && item.vote_average > 0 ? item.vote_average : null
  const normalizedSource = normalizeMediaSource(item.source || fallbackSource)
  const effectiveExists = exists || detectedExists
  const tagsText = useMemo(() => extractTagsText(item), [item])
  const subLineText = useMemo(() => extractSubLineText(item), [item])
  const detailHref = useMemo(
    () => buildMediaDetailHref(item, fallbackSource, fallbackType),
    [item, fallbackSource, fallbackType],
  )
  const routeId = useMemo(() => resolveMediaRouteId(item, fallbackSource), [item, fallbackSource])

  useEffect(() => {
    setImgFailed(false)
    setImgLoaded(false)
  }, [item.poster_path])

  // 若封面图命中浏览器同步缓存，主动同步 loaded 状态防止停留在占位态
  useEffect(() => {
    if (!posterUrl) return
    const imgEl = imgRef.current
    if (imgEl && imgEl.complete && imgEl.naturalWidth > 0) {
      setImgLoaded(true)
    }
  }, [posterUrl])

  // IntersectionObserver 视口触发节流查询 mediaserver/exists 自动亮绿勾
  useEffect(() => {
    setDetectedExists(false)
    if (exists) return
    const el = cardRef.current
    if (!el || typeof window === 'undefined' || typeof window.IntersectionObserver !== 'function') return
    if (!item.tmdb_id && !item.title) return

    let cancelled = false
    const observer = new window.IntersectionObserver(
      entries => {
        if (!entries.some(entry => entry.isIntersecting)) return
        observer.disconnect()
        void queryMediaExistsThrottled(item, typeLabel).then(found => {
          if (!cancelled && found) setDetectedExists(true)
        })
      },
      { rootMargin: '120px' },
    )
    observer.observe(el)
    return () => {
      cancelled = true
      observer.disconnect()
    }
  }, [exists, item.tmdb_id, item.title, item.year, typeLabel])

  // 触摸端点击外部时收起遮罩
  useEffect(() => {
    if (!touchOpen) return
    const onPointerDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return
      if (cardRef.current?.contains(e.target)) return
      setTouchOpen(false)
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    return () => document.removeEventListener('pointerdown', onPointerDown, true)
  }, [touchOpen])

  const isOverlayVisible = hovering || touchOpen || focusWithin

  // 原生 <a href> 导航：中键/修饰键/右键交给浏览器；触摸端首次轻触仅展开遮罩
  const handleLinkClick = (e: React.MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    const isTouch =
      typeof window !== 'undefined' &&
      Boolean(window.matchMedia?.('(hover: none), (pointer: coarse)').matches)
    if (isTouch && !touchOpen) {
      e.preventDefault()
      setTouchOpen(true)
      return
    }
    setTouchOpen(false)
  }

  const handleSearchClick = (e: React.MouseEvent) => {
    e.preventDefault()
    e.stopPropagation()
    if (onSearch) {
      onSearch(item)
      return
    }
    setSiteDialogOpen(true)
  }

  const navigateWithSiteSelection = (siteIds: number[], ruleGroups?: string) => {
    const params = new URLSearchParams()
    params.set('mediaid', routeId)
    params.set('type', typeLabel === '其他' ? fallbackType || '电影' : typeLabel)
    if (title) params.set('title', title)
    if (item.year) params.set('year', String(item.year))
    if (siteIds.length > 0) params.set('sites', siteIds.join(','))
    if (ruleGroups) params.set('rule_groups', ruleGroups)
    navigate(`/resource?${params.toString()}`)
  }

  const handleSubscribeClick = (e: React.MouseEvent) => {
    e.preventDefault()
    e.stopPropagation()
    if (onSubscribe) {
      onSubscribe({
        ...item,
        type: typeLabel === '其他' ? fallbackType || '电影' : typeLabel,
      })
    } else if (typeLabel === '电视剧') {
      setSeasonDialogOpen(true)
    } else {
      navigate(detailHref)
    }
  }

  const fallbackSubtext = [item.year, tagsText || (typeLabel !== '其他' ? typeLabel : '')].filter(Boolean).join(' · ')

  return (
    <div
      ref={cardRef}
      data-media-card=""
      onMouseEnter={() => setHovering(true)}
      onMouseLeave={() => setHovering(false)}
      onFocus={() => setFocusWithin(true)}
      onBlur={e => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setFocusWithin(false)
      }}
      className={cn('relative w-full select-none', className)}
    >
      <div
        className={cn(
          'relative aspect-[2/3] w-full rounded-[12px] overflow-hidden border transition-all duration-200 has-[a:focus-visible]:ring-2 has-[a:focus-visible]:ring-[var(--accent-primary)]',
          isOverlayVisible
            ? '-translate-y-0.5 border-[var(--border-strong)] [box-shadow:var(--card-hover-shadow)]'
            : 'border-[var(--border-hairline)] [box-shadow:var(--card-shadow)]',
          showPlaceholder ? (isLightFallback ? 'bg-[var(--bg-sidebar)]' : 'bg-[var(--media-stage-bg)]') : 'bg-[var(--bg-surface)]',
        )}
      >
        {/* 加载中与缺图兜底：柔和渐变 + 影视图标占位背景，彻底消除纯黑死空框 */}
        {showPlaceholder && (
          <div
            aria-hidden="true"
            data-testid="media-card-placeholder"
            className={cn(
              'absolute inset-0 flex flex-col items-center justify-center pb-10',
              isLightFallback
                ? 'bg-[radial-gradient(circle_at_50%_30%,color-mix(in_srgb,var(--accent-primary)_12%,transparent),transparent_65%),linear-gradient(180deg,var(--bg-surface)_0%,var(--bg-sidebar)_100%)] text-[var(--fg-muted)]'
                : 'bg-[radial-gradient(circle_at_50%_30%,color-mix(in_srgb,var(--accent-primary)_16%,transparent),transparent_65%),var(--media-stage-fallback)] text-white/30',
            )}
          >
            {typeLabel === '电视剧' ? <Tv className="h-9 w-9" /> : <Film className="h-9 w-9" />}
          </div>
        )}

        {/* 2:3 海报封面（加载完成后平滑淡入，失败则无缝保留柔和占位） */}
        {posterUrl && (
          <img
            ref={imgRef}
            src={posterUrl}
            alt={title}
            loading="lazy"
            decoding="async"
            referrerPolicy="no-referrer"
            onLoad={() => setImgLoaded(true)}
            onError={() => {
              setImgFailed(true)
              setImgLoaded(false)
            }}
            className={cn(
              'mp-privacy-media relative z-[1] w-full h-full object-cover transition-[transform,opacity] duration-300 ease-out',
              imgLoaded ? 'opacity-100' : 'opacity-0',
              isOverlayVisible && 'scale-[1.035]',
            )}
          />
        )}

        {/* 加载中/缺图态静态编目底签 */}
        {showPlaceholder && !isOverlayVisible && (
          <div
            className={cn(
              'pointer-events-none absolute inset-x-0 bottom-0 z-[2] px-2.5 pt-7 pb-2.5 flex flex-col gap-[3px]',
            )}
            style={{
              background: isLightFallback
                ? 'linear-gradient(180deg, rgba(232,236,245,0) 0%, rgba(235,238,247,0.86) 46%, rgba(241,243,249,0.97) 100%)'
                : 'linear-gradient(180deg, rgba(19,22,32,0) 0%, rgba(16,19,28,0.84) 48%, rgba(14,17,25,0.96) 100%)',
            }}
          >
            <div
              className={cn(
                'mp-privacy text-[13px] font-semibold tracking-[-0.01em] leading-[1.32] line-clamp-2',
                isLightFallback ? 'text-[var(--fg-primary)]' : 'text-[var(--media-stage-fg)]/95',
              )}
              title={privacyMode ? undefined : title}
            >
              {title}
            </div>
            {fallbackSubtext && (
              <div
                className={cn(
                  'mp-privacy text-[11px] leading-[1.35] truncate tabular-nums',
                  isLightFallback ? 'text-[var(--fg-secondary)]' : 'text-[var(--media-stage-fg)]/70',
                )}
              >
                {fallbackSubtext}
              </div>
            )}
          </div>
        )}

        {/* 常态左上角标：类型微圆点胶囊 */}
        {!isOverlayVisible && typeLabel !== '其他' && (
          <span
            className={cn(
              'pointer-events-none absolute top-[7px] left-[7px] z-[2] h-[20px] px-[6px] rounded-[5px] inline-flex items-center gap-1 text-[11px] font-semibold leading-none whitespace-nowrap border',
              isLightFallback
                ? 'bg-[var(--bg-elevated)]/95 border-[var(--border-hairline)] text-[var(--fg-primary)]'
                : 'bg-[var(--media-pill-bg)] border-white/12 text-[var(--media-stage-fg)]',
            )}
          >
            <span className={cn('h-[5px] w-[5px] rounded-full shrink-0', typeDotClass)} />
            <span>{typeLabel === '电视剧' ? '剧集' : typeLabel}</span>
          </span>
        )}

        {/* 常态右上角标：已入库实绿勾 OR 金星评分胶囊 */}
        {!isOverlayVisible &&
          (effectiveExists ? (
            <span
              title="已入库"
              className={cn(
                'pointer-events-none absolute top-[7px] right-[7px] z-[2] h-[20px] w-[20px] rounded-[5px] text-white inline-flex items-center justify-center',
                isLightFallback
                  ? 'bg-[var(--status-ok)]'
                  : 'bg-[color-mix(in_srgb,var(--status-ok)_72%,rgb(0,0,0))]',
              )}
            >
              <Check className="h-3 w-3 stroke-[3]" />
            </span>
          ) : score ? (
            <span
              className={cn(
                'pointer-events-none absolute top-[7px] right-[7px] z-[2] h-[20px] px-[6px] rounded-[5px] inline-flex items-center gap-[3px] text-[11px] font-semibold tabular-nums leading-none whitespace-nowrap border',
                isLightFallback
                  ? 'bg-[var(--bg-elevated)]/95 border-[var(--border-hairline)] text-[var(--fg-primary)] shadow-[0_2px_6px_rgba(15,23,42,0.08)]'
                  : 'bg-[var(--media-pill-bg)] border-white/12 text-[var(--media-stage-fg)] shadow-[0_2px_6px_rgba(0,0,0,0.24)]',
              )}
            >
              <Star className={cn('h-[11px] w-[11px] fill-current', isLightFallback ? 'text-[var(--status-warn)]' : 'text-[color-mix(in_srgb,var(--tone-amber)_68%,white)]')} />
              <span>{score.toFixed(1)}</span>
            </span>
          ) : null)}

        {/* 全幅原生链接层：支持中键/右键新标签打开详情 */}
        <Link
          to={detailHref}
          onClick={handleLinkClick}
          aria-label={title}
          draggable={false}
          className="absolute inset-0 z-[3] rounded-[12px] outline-none"
        />

        {/* Hover / 触摸 / 键盘聚焦展开全幅通透渐变详情遮罩（背景穿透到链接层，仅按钮可点） */}
        {isOverlayVisible && (
          <div
            className="pointer-events-none absolute inset-0 z-[4] flex flex-col p-[7px_9px_9px]"
            style={{
              background: isLightFallback
                ? 'linear-gradient(180deg, rgba(246,247,252,0.18) 0%, rgba(246,247,252,0.02) 26%, rgba(241,244,250,0.18) 52%, rgba(244,246,252,0.86) 72%, rgba(248,249,253,0.96) 88%, rgba(251,252,255,0.99) 100%)'
                : 'linear-gradient(180deg, rgba(8,11,18,0.18) 0%, rgba(8,11,18,0) 24%, rgba(8,11,18,0.06) 46%, rgba(8,11,18,0.76) 72%, rgba(8,11,18,0.93) 88%, rgba(8,11,18,0.98) 100%)',
              color: isLightFallback ? 'var(--fg-primary)' : 'var(--media-stage-fg)',
            }}
          >
            {/* 顶部年份/类型微胶囊 + 金星评分 + 数据源标 */}
            <div className="flex items-center justify-between gap-1 min-h-[20px]">
              {item.year || typeLabel !== '其他' ? (
                <span
                  className={cn(
                    'h-[20px] px-[6px] rounded-[5px] inline-flex items-center gap-1 text-[11px] font-semibold tabular-nums leading-none shrink-0 whitespace-nowrap border',
                    isLightFallback
                      ? 'bg-[var(--bg-elevated)]/95 border-[var(--border-hairline)] text-[var(--fg-primary)]'
                      : 'bg-[var(--media-pill-bg)] border-white/12 text-[var(--media-stage-fg)]',
                  )}
                >
                  <span className={cn('h-[5px] w-[5px] rounded-full shrink-0', typeDotClass)} />
                  <span className="whitespace-nowrap">{item.year || (typeLabel === '电视剧' ? '剧集' : typeLabel)}</span>
                </span>
              ) : (
                <span />
              )}

              <span className="inline-flex items-center gap-1 shrink-0">
                {score && (
                  <span
                    className={cn(
                      'h-[20px] px-[6px] rounded-[5px] inline-flex items-center gap-[3px] text-[11px] font-semibold tabular-nums leading-none shrink-0 border',
                      isLightFallback
                        ? 'bg-[var(--bg-elevated)]/95 border-[var(--border-hairline)] text-[var(--fg-primary)]'
                        : 'bg-[var(--media-pill-bg)] border-white/12 text-[var(--media-stage-fg)]',
                    )}
                  >
                    <Star className={cn('h-[11px] w-[11px] fill-current', isLightFallback ? 'text-[var(--status-warn)]' : 'text-[color-mix(in_srgb,var(--tone-amber)_68%,white)]')} />
                    <span>{score.toFixed(1)}</span>
                  </span>
                )}
                {normalizedSource && <MediaSourceBadge source={normalizedSource} lightSurface={isLightFallback} />}
              </span>
            </div>

            <div className="flex-1 min-h-[16px]" />

            {/* 2 行精致片名（自然沉底，不遮挡海报人物主体） */}
            <HeadingTag
              title={privacyMode ? undefined : title}
              className={cn(
                'mp-privacy text-[13px] font-semibold tracking-[-0.01em] leading-[1.3] line-clamp-2 mb-1',
                isLightFallback ? 'text-[var(--fg-primary)]' : 'text-white [text-shadow:0_1px_8px_rgba(0,0,0,0.72)]',
              )}
            >
              {title}
            </HeadingTag>

            {/* 紧凑自适应元信息槽位（无空白黑洞） */}
            {(tagsText || subLineText) && (
              <div className="flex flex-col gap-[2px] mb-2 min-w-0">
                {tagsText && (
                  <p
                    title={privacyMode ? undefined : tagsText}
                    className={cn(
                      'mp-privacy text-[11px] leading-[15px] font-medium truncate',
                      isLightFallback ? 'text-[var(--fg-secondary)]' : 'text-white/88 [text-shadow:0_1px_4px_rgba(0,0,0,0.65)]',
                    )}
                  >
                    {tagsText}
                  </p>
                )}
                {subLineText && (
                  <p
                    title={privacyMode ? undefined : subLineText}
                    className={cn(
                      'mp-privacy text-[11px] leading-[15px] truncate',
                      isLightFallback ? 'text-[var(--fg-muted)]' : 'text-white/75 [text-shadow:0_1px_4px_rgba(0,0,0,0.65)]',
                    )}
                  >
                    {subLineText}
                  </p>
                )}
              </div>
            )}

            {/* 底部 2 列等宽 28px 实底哑光操作按钮 */}
            <div className="pointer-events-auto grid grid-cols-2 gap-1.5">
              <button
                type="button"
                onClick={handleSearchClick}
                aria-label={`搜索 ${title}`}
                className={cn(
                  'mp-touch-target h-[28px] px-2 rounded-[6px] inline-flex items-center justify-center gap-1 text-[11px] font-medium whitespace-nowrap border transition-colors cursor-pointer',
                  isLightFallback
                    ? 'bg-[var(--bg-elevated)]/90 hover:bg-[var(--bg-elevated)] border-[var(--border-hairline)] text-[var(--fg-primary)]'
                    : 'bg-[var(--media-pill-bg)] hover:bg-[var(--media-pill-hover-bg)] border-white/14 text-[var(--media-stage-fg)]',
                )}
              >
                <Search className="h-3 w-3 shrink-0 opacity-90" />
                <span>搜索</span>
              </button>

              <button
                type="button"
                onClick={handleSubscribeClick}
                aria-label={subscribed ? `已订阅 ${title}` : `订阅 ${title}`}
                className={cn(
                  'mp-touch-target h-[28px] px-2 rounded-[6px] inline-flex items-center justify-center gap-1 text-[11px] font-medium whitespace-nowrap border transition-colors cursor-pointer',
                  subscribed
                    ? isLightFallback
                      ? 'bg-[var(--status-ok-soft)] hover:bg-[color-mix(in_srgb,var(--status-ok)_18%,transparent)] border-[color-mix(in_srgb,var(--status-ok)_32%,transparent)] text-[var(--status-ok)]'
                      : 'bg-[color-mix(in_srgb,var(--status-ok)_26%,var(--media-stage-bg))] hover:bg-[color-mix(in_srgb,var(--status-ok)_34%,var(--media-stage-bg))] border-[color-mix(in_srgb,var(--status-ok)_40%,transparent)] text-[color-mix(in_srgb,var(--tone-emerald)_52%,white)]'
                    : isLightFallback
                      ? 'bg-[var(--bg-elevated)]/90 hover:bg-[var(--bg-elevated)] border-[var(--border-hairline)] text-[var(--fg-primary)]'
                      : 'bg-[var(--media-pill-bg)] hover:bg-[var(--media-pill-hover-bg)] border-white/14 text-[var(--media-stage-fg)]',
                )}
              >
                {subscribed ? (
                  <Check className="h-3 w-3 shrink-0 stroke-[2.5]" />
                ) : (
                  <Heart className="h-3 w-3 shrink-0 opacity-90" />
                )}
                <span>{subscribed ? '已订阅' : '订阅'}</span>
              </button>
            </div>
          </div>
        )}
      </div>

      {/* 选站搜索弹窗（仅打开时挂载渲染，避免列表页产生多余查询） */}
      {siteDialogOpen && (
        <SearchSiteDialog
          open={siteDialogOpen}
          onOpenChange={setSiteDialogOpen}
          initialSiteIds={loadStoredSearchSelection()?.sites}
          initialRuleGroups={loadStoredSearchSelection()?.ruleGroups}
          title={`搜索「${title}」`}
          onConfirm={navigateWithSiteSelection}
        />
      )}

      {/* 电视剧多季订阅弹窗（当卡片未由父级接管 onSubscribe 时使用） */}
      {seasonDialogOpen && (
        <SubscribeSeasonDialog
          open={seasonDialogOpen}
          onOpenChange={setSeasonDialogOpen}
          media={{ ...item, type: '电视剧' }}
        />
      )}
    </div>
  )
}

/**
 * 1:1 复刻旧版 `VirtualSlideView.vue` 横向媒体轨道：
 * 标题行（1rem/600 + 右侧主色「更多 →」）+ 自适应与网格同宽的卡片轨道 + 桌面悬停浮现左右 40×40px 圆形深色翻页箭。
 */
export function MediaRail({
  title,
  moreHref,
  items,
  loading = false,
  fallbackSource = 'tmdb',
  fallbackType,
  subscribedKeys,
  onSubscribe,
}: {
  title: string
  moreHref?: string
  items: ExtendedMediaItem[]
  loading?: boolean
  fallbackSource?: string
  fallbackType?: string
  subscribedKeys?: Set<string>
  onSubscribe?: (item: ExtendedMediaItem) => void
}) {
  const scrollerRef = useRef<HTMLDivElement | null>(null)
  const [canLeft, setCanLeft] = useState(false)
  const [canRight, setCanRight] = useState(false)

  const syncArrows = () => {
    const el = scrollerRef.current
    if (!el) return
    setCanLeft(el.scrollLeft > 8)
    setCanRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 8)
  }

  useEffect(() => {
    syncArrows()
    window.addEventListener('resize', syncArrows)
    return () => window.removeEventListener('resize', syncArrows)
  }, [items.length, loading])

  const scrollByPage = (dir: 'left' | 'right') => {
    const el = scrollerRef.current
    if (!el) return
    const delta = Math.max(el.clientWidth * 0.82, 320)
    el.scrollBy({ left: dir === 'left' ? -delta : delta, behavior: 'smooth' })
  }

  if (!loading && items.length === 0) return null

  return (
    <section className="space-y-2.5">
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-[16px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)]">{title}</h2>
        {moreHref && (
          <Link
            to={moreHref}
            className="inline-flex items-center gap-0.5 text-xs font-medium text-[var(--accent-text)] hover:underline"
          >
            <span>更多</span>
            <ChevronRight className="h-3.5 w-3.5" />
          </Link>
        )}
      </div>

      <div className="group/rail relative -mx-3">
        {canLeft && (
          <button
            type="button"
            onClick={() => scrollByPage('left')}
            aria-label={`向左滚动 ${title}`}
            className="hidden md:inline-flex items-center justify-center absolute left-2 top-1/2 -translate-y-1/2 z-10 h-10 w-10 rounded-full bg-[var(--media-pill-bg)] border border-white/16 text-[var(--media-stage-fg)] opacity-0 group-hover/rail:opacity-100 focus-visible:opacity-100 hover:bg-[var(--media-pill-hover-bg)] transition-opacity cursor-pointer"
          >
            <ChevronLeft className="h-5 w-5" />
          </button>
        )}

        <div
          ref={scrollerRef}
          onScroll={syncArrows}
          className="flex gap-3 sm:gap-4 overflow-x-auto mp-no-scrollbar snap-x px-3 pt-1.5 pb-3"
        >
          {loading
            ? Array.from({ length: 8 }).map((_, idx) => (
                <div key={idx} className="w-[144px] sm:w-[158px] lg:w-[164px] shrink-0 snap-start">
                  <Skeleton className="aspect-[2/3] w-full rounded-[12px]" />
                </div>
              ))
            : items.map((item, idx) => (
                <div
                  key={`${resolveMediaRouteId(item, fallbackSource)}-${idx}`}
                  className="w-[144px] sm:w-[158px] lg:w-[164px] shrink-0 snap-start"
                >
                  <MediaCard
                    item={item}
                    fallbackSource={fallbackSource}
                    fallbackType={fallbackType}
                    subscribed={isMediaInSubscribedSet(item, subscribedKeys)}
                    onSubscribe={onSubscribe}
                  />
                </div>
              ))}
        </div>

        {canRight && (
          <button
            type="button"
            onClick={() => scrollByPage('right')}
            aria-label={`向右滚动 ${title}`}
            className="hidden md:inline-flex items-center justify-center absolute right-2 top-1/2 -translate-y-1/2 z-10 h-10 w-10 rounded-full bg-[var(--media-pill-bg)] border border-white/16 text-[var(--media-stage-fg)] opacity-0 group-hover/rail:opacity-100 focus-visible:opacity-100 hover:bg-[var(--media-pill-hover-bg)] transition-opacity cursor-pointer"
          >
            <ChevronRight className="h-5 w-5" />
          </button>
        )}
      </div>
    </section>
  )
}
