import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CalendarDays,
  Compass,
  ExternalLink,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  Search,
  Tv,
} from 'lucide-react'
import {
  Badge,
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  EmptyState,
  InlineNote,
  PageTitle,
  QueryErrorState,
  Skeleton,
  StatusDot,
  Surface,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type {
  SubscribeCalendarEpisode,
  SubscribeCalendarItem,
  SubscribeItem,
} from '@/lib/api/types'
import { resolveMediaImageUrl } from '@/lib/mediaImage'
import { useUIStore } from '@/stores/uiStore'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import { getSubscribeProgress } from '@/features/subscribe/normalizeSubscribe'

interface RollingDaySlot {
  dateKey: string
  offset: number
  primaryLabel: string
  weekdayLabel: string
  monthNum: number
  dayNum: number
  isToday: boolean
  isTomorrow: boolean
}

interface DayShowCardItem {
  subscribeId: number
  name: string
  season?: number
  poster?: string
  episodeBadge: string
  episodeTitle?: string
  subscribe?: SubscribeItem
}

const WEEKDAY_NAMES = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'] as const
const PLACEHOLDER_EPISODE_TITLE_RE = /^(?:第\s*\d+\s*[集话話回]|Episode\s*\d+|EP\.?\s*\d+)$/i

function formatLocalDateKey(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

function parseLocalDateKey(dateStr?: string): Date | null {
  if (!dateStr) return null
  const m = /^(\d{4})-(\d{2})-(\d{2})/.exec(dateStr.trim())
  if (!m) return null
  const year = Number(m[1])
  const month = Number(m[2])
  const day = Number(m[3])
  if (!Number.isFinite(year) || !Number.isFinite(month) || !Number.isFinite(day)) return null
  return new Date(year, month - 1, day)
}

function formatDateHeading(dateKey: string): string {
  const parsed = parseLocalDateKey(dateKey)
  if (!parsed) return dateKey
  const wd = WEEKDAY_NAMES[parsed.getDay()]
  return `${parsed.getMonth() + 1}月${parsed.getDate()}日 · ${wd}`
}

/**
 * 构建自基准日起连续 7 天的周历槽位（今天、明天、周几...）。
 */
function buildRolling7DaySlots(now = new Date()): RollingDaySlot[] {
  const todayDate = new Date(now.getFullYear(), now.getMonth(), now.getDate())
  return Array.from({ length: 7 }, (_, offset) => {
    const cur = new Date(todayDate.getFullYear(), todayDate.getMonth(), todayDate.getDate() + offset)
    const weekdayLabel = WEEKDAY_NAMES[cur.getDay()]
    return {
      dateKey: formatLocalDateKey(cur),
      offset,
      primaryLabel: offset === 0 ? '今天' : offset === 1 ? '明天' : weekdayLabel,
      weekdayLabel,
      monthNum: cur.getMonth() + 1,
      dayNum: cur.getDate(),
      isToday: offset === 0,
      isTomorrow: offset === 1,
    }
  })
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

/**
 * 将同一部剧在同一天播出的 1 集或多集合并为简洁集号徽标：
 * - 单集：S01E184
 * - 连续多集：S01E05-E06
 * - 非连续多集：S01E05, E07
 */
function formatDayEpisodesBadge(fallbackSeason: number | undefined, eps: SubscribeCalendarEpisode[]): string {
  if (eps.length === 0) return ''
  const sorted = [...eps].sort((a, b) => a.episode - b.episode)
  const season = sorted[0]?.season ?? fallbackSeason ?? 1
  const sPrefix = season >= 0 ? `S${pad2(season)}` : ''
  const uniqueNums = Array.from(new Set(sorted.map(e => e.episode).filter(n => n > 0)))
  if (uniqueNums.length === 0) return sPrefix
  if (uniqueNums.length === 1) {
    return `${sPrefix}E${pad2(uniqueNums[0])}`
  }
  const contiguous = uniqueNums.every((ep, idx) => idx === 0 || ep === uniqueNums[idx - 1] + 1)
  if (contiguous) {
    return `${sPrefix}E${pad2(uniqueNums[0])}-E${pad2(uniqueNums[uniqueNums.length - 1])}`
  }
  return `${sPrefix}E${pad2(uniqueNums[0])}, ${uniqueNums.slice(1).map(n => `E${pad2(n)}`).join(', ')}`
}

/**
 * 提取有意义的单集标题；过滤空串与「第 X 集 / Episode X」等无信息占位名，无则不占空间。
 */
function resolveDayEpisodeTitle(eps: SubscribeCalendarEpisode[]): string | undefined {
  const seen = new Set<string>()
  const names: string[] = []
  const sorted = [...eps].sort((a, b) => a.episode - b.episode)
  for (const ep of sorted) {
    const cleaned = (ep.name || '').trim()
    if (!cleaned || PLACEHOLDER_EPISODE_TITLE_RE.test(cleaned) || seen.has(cleaned)) continue
    seen.add(cleaned)
    names.push(cleaned)
  }
  return names.length > 0 ? names.join(' / ') : undefined
}

/**
 * 解析日历条目对应的站内影视详情路径（仅当关联有效 TMDB / Douban / Bangumi / media_id 时返回）。
 */
function resolveCalendarDetailPath(sub?: SubscribeItem): string | null {
  if (!sub) return null
  const mediaType = encodeURIComponent(sub.type || '电视剧')
  if (sub.tmdbid) return `/media/tmdb:${sub.tmdbid}?type=${mediaType}`
  if (sub.doubanid) return `/media/douban:${sub.doubanid}?type=${mediaType}`
  if (sub.bangumiid) return `/media/bangumi:${sub.bangumiid}?type=${mediaType}`
  if (sub.media_id) return `/media/${encodeURIComponent(sub.media_id)}?type=${mediaType}`
  return null
}

/**
 * 构造「搜索资源」跳转链接：优先使用绑定媒体 ID + 季号精准聚合搜索，否则按片名搜。
 */
function buildCalendarSearchPath(item: DayShowCardItem): string {
  const sub = item.subscribe
  const qs = new URLSearchParams()
  const mediaId = sub?.tmdbid
    ? `tmdb:${sub.tmdbid}`
    : sub?.doubanid
      ? `douban:${sub.doubanid}`
      : sub?.bangumiid
        ? `bangumi:${sub.bangumiid}`
        : sub?.media_id || ''

  if (mediaId) {
    qs.set('mediaid', mediaId)
    qs.set('title', item.name)
    if (sub?.year) qs.set('year', sub.year)
    qs.set('type', sub?.type || '电视剧')
    const season = item.season ?? sub?.season
    if (season !== undefined && season !== null) qs.set('season', String(season))
  } else {
    qs.set('keyword', item.name)
    qs.set('area', 'title')
  }
  return `/search?${qs.toString()}`
}

/**
 * 计算日历卡片追更状态微标（基于 subscribeQuery 已拉取数据）。
 */
function resolveTrackingStatus(sub?: SubscribeItem): { label: string; tone: 'ok' | 'warn' | 'neutral' } | null {
  if (!sub) return null
  const state = (sub.state || '').toUpperCase()
  if (state === 'S') {
    return { label: '已暂停', tone: 'neutral' }
  }
  const progress = getSubscribeProgress(sub)
  if (progress.lack > 0) {
    return { label: `缺 ${progress.lack} 集`, tone: 'warn' }
  }
  if (
    state === 'H' ||
    progress.total > 0 ||
    progress.completed > 0 ||
    (typeof sub.lack_episode === 'number' && sub.lack_episode === 0)
  ) {
    return { label: '已追平', tone: 'ok' }
  }
  return null
}

/**
 * 2:3 圆角海报：统一处理防盗链与 TMDB 相对路径，带柔和渐变兜底占位与隐私模式保护。
 */
function CalendarPoster({
  src,
  alt,
  privacyMode,
}: {
  src?: string
  alt: string
  privacyMode: boolean
}) {
  const resolvedSrc = useMemo(() => resolveMediaImageUrl(src, 'w342'), [src])
  const [loaded, setLoaded] = useState(false)
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    setLoaded(false)
    setFailed(false)
  }, [resolvedSrc])

  const showImg = Boolean(resolvedSrc && !failed)
  const initialChar = alt.trim().slice(0, 1).toUpperCase()

  return (
    <div className="relative shrink-0 w-[58px] h-[86px] rounded-[9px] overflow-hidden border border-[var(--border-hairline)] bg-gradient-to-br from-[var(--tile-bg)] via-[var(--bg-elevated)] to-[var(--surface-recessed)] select-none">
      {(!showImg || !loaded) && (
        <div
          aria-hidden="true"
          className={cn(
            'absolute inset-0 flex flex-col items-center justify-center gap-0.5 text-[var(--fg-muted)]/75',
            showImg && !loaded && 'animate-pulse',
          )}
        >
          <Tv className="h-4 w-4 opacity-60" />
          {!showImg && initialChar && (
            <span className="text-[11px] font-semibold tracking-wider opacity-70 mp-privacy">{initialChar}</span>
          )}
        </div>
      )}

      {showImg && (
        <img
          src={resolvedSrc}
          alt={privacyMode ? '海报' : alt}
          loading="lazy"
          onLoad={() => setLoaded(true)}
          onError={() => {
            setFailed(true)
            setLoaded(true)
          }}
          className={cn(
            'relative z-10 w-full h-full object-cover transition-[opacity,transform] duration-300 group-hover:scale-[1.03] mp-privacy-media',
            loaded ? 'opacity-100' : 'opacity-0',
          )}
        />
      )}
    </div>
  )
}

/**
 * 极简播出排期卡片：
 * - 点击整卡直达影视详情页 `/media/:id`（使用原生 `<Link className="after:absolute after:inset-0">` 杜绝嵌套交互；缺少有效媒体 ID 时优雅降级为编辑订阅或搜索资源）；
 * - 右上角轻量「更多操作」菜单提供「查看详情」「搜索资源」「编辑订阅」；
 * - 展示基于订阅数据的追更/缺集状态角标。
 */
function SchedulePosterCard({
  item,
  privacyMode,
  onEdit,
}: {
  item: DayShowCardItem
  privacyMode: boolean
  onEdit: (sub: SubscribeItem) => void
}) {
  const navigate = useNavigate()
  const safeTitle = (val?: string | null) => (privacyMode || !val ? undefined : val)
  const detailPath = resolveCalendarDetailPath(item.subscribe)
  const searchPath = buildCalendarSearchPath(item)
  const trackingStatus = resolveTrackingStatus(item.subscribe)

  return (
    <article
      className={cn(
        'group relative rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] p-2.5 flex items-center gap-3.5 overflow-hidden min-w-0 transition-all duration-150 ease-linear',
        'hover:border-[var(--border-strong)] hover:[box-shadow:var(--card-hover-shadow)] hover:-translate-y-0.5 focus-within:ring-2 focus-within:ring-[var(--accent-primary)]/40',
      )}
    >
      <CalendarPoster src={item.poster} alt={item.name} privacyMode={privacyMode} />

      <div className="flex-1 min-w-0 flex flex-col justify-center gap-1.5">
        <div className="flex items-start justify-between gap-1.5 min-w-0">
          <h3 className="flex-1 min-w-0 text-sm font-semibold leading-snug tracking-[-0.01em] text-[var(--fg-primary)] truncate">
            {detailPath ? (
              <Link
                to={detailPath}
                title={safeTitle(item.name)}
                className="block truncate group-hover:text-[var(--accent-text)] transition-colors after:absolute after:inset-0 focus-visible:outline-none mp-privacy"
              >
                {item.name}
              </Link>
            ) : item.subscribe ? (
              <button
                type="button"
                onClick={() => onEdit(item.subscribe!)}
                title={safeTitle(item.name)}
                className="block w-full text-left truncate cursor-pointer group-hover:text-[var(--accent-text)] transition-colors after:absolute after:inset-0 focus-visible:outline-none mp-privacy"
              >
                {item.name}
              </button>
            ) : (
              <Link
                to={searchPath}
                title={safeTitle(item.name)}
                className="block truncate group-hover:text-[var(--accent-text)] transition-colors after:absolute after:inset-0 focus-visible:outline-none mp-privacy"
              >
                {item.name}
              </Link>
            )}
          </h3>

          {/* 角落轻量更多操作菜单（z-10 位于覆盖链接之上，不构成嵌套交互） */}
          <div className="relative z-10 shrink-0 -mr-1 -mt-0.5">
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  size="icon-xs"
                  variant="ghost"
                  aria-label={`更多操作：${item.name}`}
                  title="更多操作"
                  className="mp-touch-target text-[var(--fg-muted)] hover:text-[var(--fg-primary)] sm:opacity-75 sm:group-hover:opacity-100 focus-visible:opacity-100"
                >
                  <MoreHorizontal className="h-3.5 w-3.5" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-[144px]">
                <DropdownMenuItem
                  disabled={!detailPath}
                  onSelect={() => {
                    if (detailPath) navigate(detailPath)
                  }}
                >
                  <ExternalLink className="h-3.5 w-3.5" />
                  查看详情
                </DropdownMenuItem>
                <DropdownMenuItem onSelect={() => navigate(searchPath)}>
                  <Search className="h-3.5 w-3.5" />
                  搜索资源
                </DropdownMenuItem>
                <DropdownMenuItem
                  disabled={!item.subscribe}
                  onSelect={() => {
                    if (item.subscribe) onEdit(item.subscribe)
                  }}
                >
                  <Pencil className="h-3.5 w-3.5" />
                  编辑订阅
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        <div className="flex items-center gap-1.5 flex-wrap">
          {item.episodeBadge && (
            <span className="inline-flex items-center w-fit h-[22px] px-2 rounded-[6px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold tracking-tight tabular-nums">
              {item.episodeBadge}
            </span>
          )}
          {trackingStatus && (
            <Badge tone={trackingStatus.tone} className="h-[22px] text-[11px]">
              {trackingStatus.label}
            </Badge>
          )}
        </div>

        {item.episodeTitle && (
          <p
            title={safeTitle(item.episodeTitle)}
            className="text-[12px] leading-snug text-[var(--fg-secondary)] truncate mp-privacy"
          >
            {item.episodeTitle}
          </p>
        )}
      </div>
    </article>
  )
}

export function BroadcastCalendarPage() {
  const queryClient = useQueryClient()
  const privacyMode = useUIStore(s => s.privacyMode)

  const [todayKey, setTodayKey] = useState<string>(() => formatLocalDateKey(new Date()))
  const [selectedDayKey, setSelectedDayKey] = useState<string | null>(null)
  const [focusedTabIdx, setFocusedTabIdx] = useState<number>(0)
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)
  const [refreshing, setRefreshing] = useState(false)

  const tablistRef = useRef<HTMLDivElement | null>(null)
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([])
  const [canScrollLeft, setCanScrollLeft] = useState(false)
  const [canScrollRight, setCanScrollRight] = useState(false)

  // 跨零点自动刷新 & PWA 后台切回前台检查日期变更
  useEffect(() => {
    const syncToday = () => {
      const nextKey = formatLocalDateKey(new Date())
      setTodayKey(prev => {
        if (prev !== nextKey) {
          void queryClient.invalidateQueries({ queryKey: ['subscribe', 'calendar'] })
          void queryClient.invalidateQueries({ queryKey: ['subscribes'] })
          return nextKey
        }
        return prev
      })
    }

    const now = new Date()
    const nextMidnight = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 0, 0, 1)
    const msUntilMidnight = Math.max(1000, nextMidnight.getTime() - now.getTime())
    const timer = window.setTimeout(syncToday, msUntilMidnight)

    const onVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        syncToday()
      }
    }
    document.addEventListener('visibilitychange', onVisibilityChange)

    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
  }, [todayKey, queryClient])

  const subscribeQuery = useQuery({
    queryKey: ['subscribes'],
    queryFn: async () => {
      const res = await api.get<SubscribeItem[] | { data?: SubscribeItem[] }>('subscribe/')
      return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
    },
    staleTime: 15_000,
  })

  const calendarQuery = useQuery({
    queryKey: ['subscribe', 'calendar'],
    queryFn: async () => {
      const res = await api.get<SubscribeCalendarItem[] | { data?: SubscribeCalendarItem[] }>('subscribe/calendar')
      return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
    },
    staleTime: 60_000,
  })

  const handleRefresh = async () => {
    setRefreshing(true)
    try {
      const [calRes] = await Promise.all([
        api.get<SubscribeCalendarItem[] | { data?: SubscribeCalendarItem[] }>('subscribe/calendar', { refresh: 1 }),
        queryClient.invalidateQueries({ queryKey: ['subscribes'] }),
      ])
      const list = Array.isArray(calRes) ? calRes : Array.isArray(calRes?.data) ? calRes.data : []
      queryClient.setQueryData(['subscribe', 'calendar'], list)
      toast.success('播出日历已刷新')
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '刷新播出日历失败')
    } finally {
      setRefreshing(false)
    }
  }

  const weekDays = useMemo(() => {
    const baseDate = parseLocalDateKey(todayKey) ?? new Date()
    const slots = buildRolling7DaySlots(baseDate)
    const subById = new Map<number, SubscribeItem>()
    for (const sub of subscribeQuery.data ?? []) {
      subById.set(sub.id, sub)
    }

    const byDate = new Map<string, DayShowCardItem[]>()
    for (const slot of slots) {
      byDate.set(slot.dateKey, [])
    }

    for (const cal of calendarQuery.data ?? []) {
      const episodes = Array.isArray(cal.episodes) ? cal.episodes : []
      if (episodes.length === 0) continue

      const sub = subById.get(cal.subscribe_id)
      const groupedByDate = new Map<string, SubscribeCalendarEpisode[]>()
      for (const ep of episodes) {
        const key = (ep.date || '').slice(0, 10)
        if (!byDate.has(key)) continue
        const bucket = groupedByDate.get(key)
        if (bucket) {
          bucket.push(ep)
        } else {
          groupedByDate.set(key, [ep])
        }
      }

      for (const [dateKey, dayEps] of groupedByDate.entries()) {
        const list = byDate.get(dateKey)
        if (!list) continue
        list.push({
          subscribeId: cal.subscribe_id,
          name: sub?.name || cal.name,
          season: cal.season ?? sub?.season,
          poster: sub?.poster || cal.poster,
          episodeBadge: formatDayEpisodesBadge(cal.season ?? sub?.season, dayEps),
          episodeTitle: resolveDayEpisodeTitle(dayEps),
          subscribe: sub,
        })
      }
    }

    return slots.map(slot => ({
      ...slot,
      items: (byDate.get(slot.dateKey) ?? []).sort((a, b) => a.name.localeCompare(b.name, 'zh-CN')),
    }))
  }, [calendarQuery.data, subscribeQuery.data, todayKey])

  // 跨天时若已选日期已滑出 7 天窗口则自动清空选中态
  useEffect(() => {
    if (selectedDayKey && !weekDays.some(d => d.dateKey === selectedDayKey)) {
      setSelectedDayKey(null)
    }
  }, [selectedDayKey, weekDays])

  const todayCount = weekDays[0]?.items.length ?? 0
  const totalScheduledSlots = useMemo(
    () => weekDays.reduce((acc, day) => acc + day.items.length, 0),
    [weekDays],
  )

  const visibleDays = useMemo(() => {
    if (selectedDayKey) {
      return weekDays.filter(day => day.dateKey === selectedDayKey)
    }
    return weekDays.filter(day => day.items.length > 0)
  }, [selectedDayKey, weekDays])

  const isLoadingInitial = calendarQuery.isLoading && !calendarQuery.data

  const updateScrollEdges = useCallback(() => {
    const el = tablistRef.current
    if (!el) return
    setCanScrollLeft(el.scrollLeft > 4)
    setCanScrollRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 4)
  }, [])

  useEffect(() => {
    updateScrollEdges()
    const el = tablistRef.current
    if (!el || typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', updateScrollEdges)
      return () => window.removeEventListener('resize', updateScrollEdges)
    }
    const ro = new ResizeObserver(updateScrollEdges)
    ro.observe(el)
    window.addEventListener('resize', updateScrollEdges)
    return () => {
      ro.disconnect()
      window.removeEventListener('resize', updateScrollEdges)
    }
  }, [updateScrollEdges, weekDays.length, isLoadingInitial])

  const scrollTabIntoView = useCallback((idx: number) => {
    const btn = tabRefs.current[idx]
    if (btn && typeof btn.scrollIntoView === 'function') {
      btn.scrollIntoView({ behavior: 'smooth', inline: 'nearest', block: 'nearest' })
    }
  }, [])

  useEffect(() => {
    if (!selectedDayKey) return
    const idx = weekDays.findIndex(d => d.dateKey === selectedDayKey)
    if (idx >= 0) {
      setFocusedTabIdx(idx)
      scrollTabIntoView(idx)
    }
  }, [selectedDayKey, weekDays, scrollTabIntoView])

  const handleSelectDay = (dateKey: string, idx: number) => {
    setFocusedTabIdx(idx)
    setSelectedDayKey(prev => (prev === dateKey ? null : dateKey))
  }

  const handleTabKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const total = weekDays.length
    if (total === 0) return
    let nextIdx: number | null = null
    if (e.key === 'ArrowRight') {
      nextIdx = (focusedTabIdx + 1) % total
    } else if (e.key === 'ArrowLeft') {
      nextIdx = (focusedTabIdx - 1 + total) % total
    } else if (e.key === 'Home') {
      nextIdx = 0
    } else if (e.key === 'End') {
      nextIdx = total - 1
    }
    if (nextIdx === null) return
    e.preventDefault()
    setFocusedTabIdx(nextIdx)
    const target = tabRefs.current[nextIdx]
    target?.focus()
    scrollTabIntoView(nextIdx)
  }

  const scrollMaskImage =
    canScrollLeft && canScrollRight
      ? 'linear-gradient(to right, transparent 0%, black 24px, black calc(100% - 24px), transparent 100%)'
      : canScrollRight
        ? 'linear-gradient(to right, black 0%, black calc(100% - 28px), transparent 100%)'
        : canScrollLeft
          ? 'linear-gradient(to right, transparent 0%, black 28px, black 100%)'
          : undefined

  return (
    <div className="space-y-5">
      {/* 极简顶栏：20px PageTitle + 7 天汇总 + 刷新按钮 */}
      <div className="flex items-center justify-between gap-3">
        <div className="flex items-center gap-2.5 min-w-0 flex-wrap">
          <span className="h-9 w-9 rounded-xl bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
            <CalendarDays className="h-[18px] w-[18px]" />
          </span>
          <div className="flex items-baseline gap-2.5 min-w-0 flex-wrap">
            <PageTitle visible className="truncate">
              播出日历
            </PageTitle>
            {!isLoadingInitial && !calendarQuery.isError && (
              <span
                data-testid="calendar-summary"
                className="text-xs text-[var(--fg-muted)] tabular-nums"
              >
                今日 {todayCount} 部 · 7 天共 {totalScheduledSlots} 部
              </span>
            )}
          </div>
        </div>

        <Button
          size="sm"
          variant="secondary"
          loading={refreshing}
          onClick={() => void handleRefresh()}
          className="shrink-0"
        >
          {!refreshing && <RefreshCw className="h-3.5 w-3.5" />}
          <span>刷新</span>
        </Button>
      </div>

      {/* 订阅列表同步报错提示条（替代静默降级） */}
      {subscribeQuery.isError && (
        <InlineNote tone="warn" data-testid="calendar-subscribe-error">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>订阅信息同步失败，追更状态角标与编辑订阅入口暂不可用。</span>
            <Button
              size="xs"
              variant="secondary"
              className="mp-touch-target shrink-0"
              loading={subscribeQuery.isFetching}
              onClick={() => void subscribeQuery.refetch()}
            >
              重试
            </Button>
          </div>
        </InlineNote>
      )}

      {/* 7 天周历胶囊导航条（保留顶部留白防止悬停上移裁边） */}
      {isLoadingInitial ? (
        <div className="space-y-5">
          <div className="flex sm:grid sm:grid-cols-7 gap-2 sm:gap-2.5 overflow-x-auto sm:overflow-visible mp-no-scrollbar">
            {Array.from({ length: 7 }).map((_, i) => (
              <Skeleton key={i} className="h-[92px] min-w-[92px] flex-1 sm:min-w-0 w-full rounded-xl shrink-0" />
            ))}
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-3">
            {Array.from({ length: 8 }).map((_, i) => (
              <Skeleton key={i} className="h-[108px] w-full rounded-xl" />
            ))}
          </div>
        </div>
      ) : calendarQuery.isError ? (
        <QueryErrorState
          title="加载播出日历失败"
          error={calendarQuery.error}
          onRetry={() => void calendarQuery.refetch()}
          retrying={calendarQuery.isFetching}
        />
      ) : (
        <>
          <div
            ref={tablistRef}
            role="tablist"
            aria-label="未来 7 天周历导航"
            onScroll={updateScrollEdges}
            onKeyDown={handleTabKeyDown}
            style={
              scrollMaskImage
                ? {
                    maskImage: scrollMaskImage,
                    WebkitMaskImage: scrollMaskImage,
                  }
                : undefined
            }
            className="flex sm:grid sm:grid-cols-7 gap-2 sm:gap-2.5 overflow-x-auto sm:overflow-visible pt-1 -mt-1 pb-2 -mb-1 px-0.5 -mx-0.5 sm:px-0 sm:mx-0 mp-no-scrollbar"
          >
            {weekDays.map((day, idx) => {
              const isSelected = selectedDayKey === day.dateKey
              const count = day.items.length
              const isEmptyDay = count === 0 && !isSelected && !day.isToday
              return (
                <button
                  key={day.dateKey}
                  ref={el => {
                    tabRefs.current[idx] = el
                  }}
                  type="button"
                  role="tab"
                  aria-selected={isSelected}
                  tabIndex={idx === focusedTabIdx ? 0 : -1}
                  onFocus={() => setFocusedTabIdx(idx)}
                  onClick={() => handleSelectDay(day.dateKey, idx)}
                  className={cn(
                    'relative min-w-[92px] flex-1 sm:min-w-0 rounded-xl px-3 py-3 flex flex-col items-center justify-between gap-2 border transition-all duration-150 ease-linear cursor-pointer select-none overflow-hidden focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)]',
                    isSelected
                      ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]'
                      : day.isToday
                        ? 'bg-[var(--bg-surface)] border-[color-mix(in_srgb,var(--accent-primary)_48%,transparent)] [box-shadow:var(--card-shadow)] hover:border-[var(--accent-primary)] hover:-translate-y-0.5'
                        : isEmptyDay
                          ? 'bg-[var(--surface-recessed)] border-[var(--border-subtle)] opacity-75 hover:opacity-100 hover:border-[var(--border-hairline)]'
                          : 'bg-[var(--bg-surface)] border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] hover:border-[var(--border-strong)] hover:-translate-y-0.5',
                  )}
                >
                  {(day.isToday || isSelected) && (
                    <span
                      aria-hidden="true"
                      className="absolute top-0 left-1/2 -translate-x-1/2 h-[3px] w-7 rounded-b-full bg-[var(--accent-primary)]"
                    />
                  )}

                  <div className="flex items-center gap-1 text-[12px] font-semibold leading-none">
                    <span
                      className={cn(
                        isSelected || day.isToday
                          ? 'text-[var(--accent-text)]'
                          : isEmptyDay
                            ? 'text-[var(--fg-muted)]'
                            : 'text-[var(--fg-secondary)]',
                      )}
                    >
                      {day.primaryLabel}
                    </span>
                    {(day.isToday || day.isTomorrow) && (
                      <span className="hidden md:inline text-[11px] font-medium text-[var(--fg-secondary)]">
                        {day.weekdayLabel}
                      </span>
                    )}
                  </div>

                  <div className="flex items-baseline gap-0.5 tabular-nums">
                    <span className="text-[11px] font-medium text-[var(--fg-muted)]">{day.monthNum}月</span>
                    <span
                      className={cn(
                        'text-[21px] font-bold tracking-[-0.03em] leading-none',
                        isSelected || day.isToday
                          ? 'text-[var(--fg-primary)]'
                          : isEmptyDay
                            ? 'text-[var(--fg-secondary)]'
                            : 'text-[var(--fg-primary)]/90',
                      )}
                    >
                      {day.dayNum}
                    </span>
                  </div>

                  {count > 0 ? (
                    <span
                      className={cn(
                        'inline-flex items-center justify-center h-[20px] min-w-[40px] px-2 rounded-full text-[11px] font-semibold tabular-nums',
                        isSelected
                          ? 'bg-[var(--accent-primary)] text-[var(--accent-fg)]'
                          : day.isToday
                            ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                            : 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
                      )}
                    >
                      {count} 部
                    </span>
                  ) : (
                    <span className="inline-flex items-center justify-center h-[20px] px-2 text-[11px] text-[var(--fg-muted)]">
                      无更新
                    </span>
                  )}
                </button>
              )
            })}
          </div>

          {/* 单日聚焦提示条 */}
          {selectedDayKey && (
            <div className="flex items-center justify-between gap-2 px-1">
              <div className="flex items-center gap-2 text-xs text-[var(--fg-secondary)]">
                <StatusDot status="accent" />
                <span>
                  已聚焦{' '}
                  <span className="font-semibold text-[var(--fg-primary)]">
                    {formatDateHeading(selectedDayKey)}
                  </span>
                </span>
              </div>
              <Button
                size="xs"
                variant="tonal"
                className="mp-touch-target"
                onClick={() => setSelectedDayKey(null)}
              >
                全部 7 天
              </Button>
            </div>
          )}

          {/* 未来 7 天按日分组海报卡片墙 */}
          {totalScheduledSlots === 0 && !selectedDayKey ? (
            <Surface>
              <EmptyState
                icon={<CalendarDays className="h-9 w-9" />}
                title="未来 7 天暂无更新排期"
                description="仅汇总已订阅剧集的播出计划，添加订阅后将自动同步排期。"
                action={
                  <Button asChild variant="secondary" size="sm">
                    <Link to="/discover">
                      <Compass className="h-3.5 w-3.5" />
                      前往探索
                    </Link>
                  </Button>
                }
              />
            </Surface>
          ) : (
            <div key={`cal-days-${selectedDayKey || 'all'}`} className="space-y-6 mp-anim-tab-in">
              {visibleDays.map(day => (
                <section key={day.dateKey} className="space-y-3">
                  <div className="flex items-center justify-between gap-2 px-0.5">
                    <div className="flex items-center gap-2 min-w-0">
                      <span
                        className={cn(
                          'h-2 w-2 rounded-full shrink-0',
                          day.isToday ? 'bg-[var(--status-ok)] mp-dot-pulse' : 'bg-[var(--accent-primary)]/75',
                        )}
                      />
                      <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)]">
                        {day.isToday || day.isTomorrow
                          ? `${day.primaryLabel} · ${day.monthNum}月${day.dayNum}日 ${day.weekdayLabel}`
                          : `${day.monthNum}月${day.dayNum}日 · ${day.weekdayLabel}`}
                      </h2>
                      <span className="hidden sm:inline text-xs text-[var(--fg-muted)] tabular-nums">
                        {day.dateKey}
                      </span>
                      {day.isToday && <Badge tone="ok">今日</Badge>}
                    </div>

                    <Badge tone={day.items.length > 0 ? 'accent' : 'neutral'}>{day.items.length} 部</Badge>
                  </div>

                  {day.items.length === 0 ? (
                    <Surface padding="sm">
                      <div className="py-6 flex flex-col items-center justify-center gap-2 text-center">
                        <p className="text-xs text-[var(--fg-muted)]">
                          {day.isToday ? '今日暂无更新排期' : '当天暂无更新排期'}
                        </p>
                        <Button
                          size="xs"
                          variant="secondary"
                          className="mp-touch-target"
                          onClick={() => setSelectedDayKey(null)}
                        >
                          查看全部 7 天
                        </Button>
                      </div>
                    </Surface>
                  ) : (
                    <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-3">
                      {day.items.map(item => (
                        <SchedulePosterCard
                          key={`${day.dateKey}-${item.subscribeId}`}
                          item={item}
                          privacyMode={privacyMode}
                          onEdit={setEditingSub}
                        />
                      ))}
                    </div>
                  )}
                </section>
              ))}
            </div>
          )}
        </>
      )}

      {/* 通过卡片「编辑订阅」菜单项打开编辑订阅弹窗 */}
      <SubscribeFormDialog
        open={Boolean(editingSub)}
        onOpenChange={open => {
          if (!open) setEditingSub(null)
        }}
        subscribe={editingSub}
      />
    </div>
  )
}

export default BroadcastCalendarPage
