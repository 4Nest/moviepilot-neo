import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { CalendarDays, Compass, RefreshCw, Tv } from 'lucide-react'
import {
  Badge,
  Button,
  EmptyState,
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
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'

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
 * 构建自今天起连续 7 天的周历槽位（今天、明天、周几...）。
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
 * 2:3 圆角海报：统一处理防盗链与 TMDB 相对路径，带柔和渐变兜底占位与淡入过渡。
 */
function CalendarPoster({ src, alt }: { src?: string; alt: string }) {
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
            <span className="text-[11px] font-semibold tracking-wider opacity-70">{initialChar}</span>
          )}
        </div>
      )}

      {showImg && (
        <img
          src={resolvedSrc}
          alt={alt}
          loading="lazy"
          onLoad={() => setLoaded(true)}
          onError={() => {
            setFailed(true)
            setLoaded(true)
          }}
          className={cn(
            'relative z-10 w-full h-full object-cover transition-[opacity,transform] duration-300 group-hover:scale-[1.03]',
            loaded ? 'opacity-100' : 'opacity-0',
          )}
        />
      )}
    </div>
  )
}

/**
 * 极简播出排期卡片：仅展示 2:3 海报 + 片名 + 当天播出集号徽标 + 可选单集标题。
 * 点击整卡打开编辑订阅弹窗。
 */
function SchedulePosterCard({
  item,
  onEdit,
}: {
  item: DayShowCardItem
  onEdit: (sub: SubscribeItem) => void
}) {
  const clickable = Boolean(item.subscribe)

  return (
    <div
      role={clickable ? 'button' : undefined}
      tabIndex={clickable ? 0 : undefined}
      onClick={() => item.subscribe && onEdit(item.subscribe)}
      onKeyDown={e => {
        if (!item.subscribe || e.target !== e.currentTarget) return
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          onEdit(item.subscribe)
        }
      }}
      className={cn(
        'group relative rounded-2xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] p-2.5 flex items-center gap-3.5 overflow-hidden min-w-0 transition-all duration-150 ease-linear',
        clickable &&
          'cursor-pointer hover:border-[var(--border-strong)] hover:[box-shadow:var(--card-hover-shadow)] hover:-translate-y-0.5',
      )}
    >
      <CalendarPoster src={item.poster} alt={item.name} />

      <div className="flex-1 min-w-0 flex flex-col justify-center gap-1.5">
        <h3
          title={item.name}
          className="text-[14.5px] font-semibold leading-snug tracking-[-0.01em] text-[var(--fg-primary)] truncate group-hover:text-[var(--accent-text)] transition-colors"
        >
          {item.name}
        </h3>

        {item.episodeBadge && (
          <span className="inline-flex items-center w-fit h-[22px] px-2 rounded-[6px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono text-[11.5px] font-semibold tracking-tight tabular-nums">
            {item.episodeBadge}
          </span>
        )}

        {item.episodeTitle && (
          <p
            title={item.episodeTitle}
            className="text-[12px] leading-snug text-[var(--fg-secondary)] truncate"
          >
            {item.episodeTitle}
          </p>
        )}
      </div>
    </div>
  )
}

export function BroadcastCalendarPage() {
  const queryClient = useQueryClient()
  const [selectedDayKey, setSelectedDayKey] = useState<string | null>(null)
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)
  const [refreshing, setRefreshing] = useState(false)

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
    const slots = buildRolling7DaySlots()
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
  }, [calendarQuery.data, subscribeQuery.data])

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

  const handleSelectDay = (dateKey: string) => {
    setSelectedDayKey(prev => (prev === dateKey ? null : dateKey))
  }

  return (
    <div className="space-y-5">
      {/* 极简顶栏：标题 + 刷新按钮 */}
      <div className="flex items-center justify-between gap-3">
        <div className="flex items-center gap-2.5 min-w-0">
          <span className="h-9 w-9 rounded-xl bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
            <CalendarDays className="h-[18px] w-[18px]" />
          </span>
          <h1 className="text-[19px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] truncate">
            播出日历
          </h1>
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

      {/* 7 天周历胶囊导航条（保留顶部留白防止悬停上移裁边） */}
      {isLoadingInitial ? (
        <div className="space-y-5">
          <div className="flex sm:grid sm:grid-cols-7 gap-2 sm:gap-2.5 overflow-x-auto sm:overflow-visible mp-no-scrollbar">
            {Array.from({ length: 7 }).map((_, i) => (
              <Skeleton key={i} className="h-[92px] min-w-[92px] flex-1 sm:min-w-0 w-full rounded-2xl shrink-0" />
            ))}
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-3">
            {Array.from({ length: 8 }).map((_, i) => (
              <Skeleton key={i} className="h-[108px] w-full rounded-2xl" />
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
            role="tablist"
            aria-label="未来 7 天周历导航"
            className="flex sm:grid sm:grid-cols-7 gap-2 sm:gap-2.5 overflow-x-auto sm:overflow-visible pt-1 -mt-1 pb-2 -mb-1 px-0.5 -mx-0.5 sm:px-0 sm:mx-0 mp-no-scrollbar"
          >
            {weekDays.map(day => {
              const isSelected = selectedDayKey === day.dateKey
              const count = day.items.length
              return (
                <button
                  key={day.dateKey}
                  type="button"
                  role="tab"
                  aria-selected={isSelected}
                  onClick={() => handleSelectDay(day.dateKey)}
                  className={cn(
                    'relative min-w-[92px] flex-1 sm:min-w-0 rounded-2xl px-3 py-3 flex flex-col items-center justify-between gap-2 border transition-all duration-150 ease-linear cursor-pointer select-none overflow-hidden',
                    isSelected
                      ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)] [box-shadow:var(--card-hover-shadow)]'
                      : day.isToday
                        ? 'bg-[var(--bg-surface)] border-[color-mix(in_srgb,var(--accent-primary)_48%,transparent)] [box-shadow:var(--card-shadow)] hover:border-[var(--accent-primary)] hover:-translate-y-0.5'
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
                        isSelected || day.isToday ? 'text-[var(--accent-text)]' : 'text-[var(--fg-secondary)]',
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
                        isSelected || day.isToday ? 'text-[var(--fg-primary)]' : 'text-[var(--fg-primary)]/90',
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
                            ? 'bg-[var(--status-ok-soft)] text-[color-mix(in_srgb,var(--status-ok)_74%,var(--fg-primary))]'
                            : 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
                      )}
                    >
                      {count} 部
                    </span>
                  ) : (
                    <span className="inline-flex items-center justify-center h-[20px] px-2 text-[11px] text-[var(--fg-secondary)]">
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
              <Button size="xs" variant="tonal" onClick={() => setSelectedDayKey(null)}>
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
                      <h2 className="text-[14.5px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)]">
                        {day.isToday || day.isTomorrow
                          ? `${day.primaryLabel} · ${day.monthNum}月${day.dayNum}日 ${day.weekdayLabel}`
                          : `${day.monthNum}月${day.dayNum}日 · ${day.weekdayLabel}`}
                      </h2>
                      <span className="hidden sm:inline text-xs font-mono text-[var(--fg-muted)] tabular-nums">
                        {day.dateKey}
                      </span>
                      {day.isToday && (
                        <Badge
                          tone="ok"
                          className="text-[color-mix(in_srgb,var(--status-ok)_74%,var(--fg-primary))]"
                        >
                          今日
                        </Badge>
                      )}
                    </div>

                    <Badge tone={day.items.length > 0 ? 'accent' : 'neutral'}>{day.items.length} 部</Badge>
                  </div>

                  {day.items.length === 0 ? (
                    <Surface padding="sm">
                      <div className="py-6 flex flex-col items-center justify-center gap-2 text-center">
                        <p className="text-xs text-[var(--fg-muted)]">
                          {day.isToday ? '今日暂无更新排期' : '当天暂无更新排期'}
                        </p>
                        <Button size="xs" variant="secondary" onClick={() => setSelectedDayKey(null)}>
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

      {/* 点击卡片打开编辑订阅弹窗 */}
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
