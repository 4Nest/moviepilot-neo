import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Calendar, Check, Film, Layers, ListVideo, Sparkles, Star } from 'lucide-react'
import {
  Badge,
  Button,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  QueryErrorState,
  Skeleton,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { EpisodeGroup, MediaItem, MediaSeason, SubscribeItem } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'

export type SeasonSubscribeMode = 'normal' | 'best_version' | 'best_version_full'

export interface NotExistMediaInfo {
  season: number
  episodes: number[]
  total_episode: number
  start_episode: number
}

interface SeasonEntry extends MediaSeason {
  season_number: number
}

const MODE_OPTIONS: Array<{ value: SeasonSubscribeMode; label: string }> = [
  { value: 'normal', label: '普通订阅' },
  { value: 'best_version', label: '按集洗版' },
  { value: 'best_version_full', label: '全季洗版' },
]

function resolvePoster(raw?: string | null, fallback?: string | null): string {
  const src = (raw || fallback || '').trim()
  if (!src) return ''
  if (src.startsWith('http://') || src.startsWith('https://') || src.startsWith('/api/')) return src
  if (src.startsWith('/')) return `https://image.tmdb.org/t/p/w342${src}`
  return src
}

function formatMissingRanges(episodes: number[]): string {
  if (!episodes || episodes.length === 0) return ''
  const sorted = [...episodes].sort((a, b) => a - b)
  const ranges: string[] = []
  let start = sorted[0]
  let end = sorted[0]
  for (let i = 1; i < sorted.length; i++) {
    if (sorted[i] === end + 1) {
      end = sorted[i]
    } else {
      ranges.push(start === end ? `E${String(start).padStart(2, '0')}` : `E${String(start).padStart(2, '0')}-E${String(end).padStart(2, '0')}`)
      start = sorted[i]
      end = sorted[i]
    }
  }
  ranges.push(start === end ? `E${String(start).padStart(2, '0')}` : `E${String(start).padStart(2, '0')}-E${String(end).padStart(2, '0')}`)
  return ranges.join(', ')
}

function normalizeSeasonList(raw: unknown): SeasonEntry[] {
  const list: SeasonEntry[] = []
  if (Array.isArray(raw)) {
    for (const s of raw) {
      if (!s || typeof s !== 'object') continue
      const obj = s as MediaSeason & { season?: number; episodes?: unknown[] }
      const sn = typeof obj.season_number === 'number' ? obj.season_number : typeof obj.season === 'number' ? obj.season : -1
      if (sn < 0) continue
      list.push({
        season_number: sn,
        name: obj.name || (sn === 0 ? '特别篇' : `第 ${sn} 季`),
        episode_count:
          typeof obj.episode_count === 'number'
            ? obj.episode_count
            : Array.isArray(obj.episodes)
              ? obj.episodes.length
              : 0,
        air_date: obj.air_date,
        overview: obj.overview,
        poster_path: obj.poster_path,
        vote_average: obj.vote_average,
      })
    }
  } else if (raw && typeof raw === 'object') {
    for (const [k, eps] of Object.entries(raw as Record<string, unknown>)) {
      const sn = Number.parseInt(k, 10)
      if (!Number.isFinite(sn) || sn < 0) continue
      list.push({
        season_number: sn,
        name: sn === 0 ? '特别篇' : `第 ${sn} 季`,
        episode_count: Array.isArray(eps) ? eps.length : 0,
      })
    }
  }
  return list.sort((a, b) => {
    if (a.season_number === 0) return 1
    if (b.season_number === 0) return -1
    return a.season_number - b.season_number
  })
}

function getSubscribeMode(sub: SubscribeItem): SeasonSubscribeMode {
  if (sub.best_version_full) return 'best_version_full'
  if (sub.best_version) return 'best_version'
  return 'normal'
}

export interface SubscribeSeasonDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  media?: MediaItem | null
  initialSeason?: number
  initialEpisodeGroup?: string
  subscribes?: SubscribeItem[]
  onCompleted?: () => void
}

/**
 * 1:1 复刻旧版 `SubscribeSeasonDialog.vue`：
 * 电视剧多季订阅弹窗，支持剧集组切换、分季缺集状态联查 (mediaserver/notexists)、多选季与三态订阅模式。
 */
export function SubscribeSeasonDialog({
  open,
  onOpenChange,
  media,
  initialSeason,
  initialEpisodeGroup = '',
  subscribes: propSubscribes,
  onCompleted,
}: SubscribeSeasonDialogProps) {
  const queryClient = useQueryClient()
  const privacyMode = useUIStore(s => s.privacyMode)
  const idPrefix = useId()
  const [episodeGroup, setEpisodeGroup] = useState(initialEpisodeGroup)
  const [seasons, setSeasons] = useState<SeasonEntry[]>([])
  const [seasonsLoading, setSeasonsLoading] = useState(false)
  const [seasonsError, setSeasonsError] = useState<string | null>(null)
  const [reloadNonce, setReloadNonce] = useState(0)
  const [notExistsMap, setNotExistsMap] = useState<Record<number, NotExistMediaInfo>>({})
  const [notExistsState, setNotExistsState] = useState<'loading' | 'ready' | 'error'>('loading')
  const [selectedSeasons, setSelectedSeasons] = useState<number[]>([])
  const [seasonModes, setSeasonModes] = useState<Record<number, SeasonSubscribeMode>>({})
  const [submitting, setSubmitting] = useState(false)
  const [unsubscribeConfirmOpen, setUnsubscribeConfirmOpen] = useState(false)

  const seasonReqSeq = useRef(0)
  const notExistReqSeq = useRef(0)

  // 当未传入外部订阅列表时自动拉取
  const subscribesQ = useQuery({
    queryKey: ['subscribe', 'list', 'for-cards'],
    queryFn: async () => {
      const res = await api.get<SubscribeItem[]>('subscribe/')
      return Array.isArray(res) ? res : []
    },
    enabled: open && !propSubscribes,
    staleTime: 30_000,
    retry: false,
  })

  const allSubscribes = propSubscribes ?? subscribesQ.data ?? []

  // 可用剧集组
  const groupsQ = useQuery({
    queryKey: ['media', 'groups', media?.tmdb_id],
    queryFn: async () => {
      const res = await api.get<EpisodeGroup[]>(`media/groups/${media?.tmdb_id}`)
      return Array.isArray(res) ? res : []
    },
    enabled: open && Boolean(media?.tmdb_id),
    staleTime: 5 * 60_000,
    retry: false,
  })

  const episodeGroups = useMemo<EpisodeGroup[]>(() => {
    if (Array.isArray(groupsQ.data) && groupsQ.data.length > 0) return groupsQ.data
    if (Array.isArray(media?.episode_groups) && media.episode_groups.length > 0) return media.episode_groups
    return []
  }, [groupsQ.data, media?.episode_groups])

  // 筛选当前媒体 + 当前剧集组下的已订阅季
  const matchedSubBySeason = useMemo(() => {
    const map = new Map<number, SubscribeItem>()
    if (!media) return map
    const safeStr = (v: unknown) => (typeof v === 'string' ? v.trim() : typeof v === 'number' ? String(v) : '')
    const normGroup = safeStr(episodeGroup)
    const mediaTitleKey = safeStr(media.title).toLowerCase()
    for (const sub of allSubscribes) {
      const idMatch =
        (media.tmdb_id && sub.tmdbid === media.tmdb_id) ||
        (media.douban_id && String(sub.doubanid) === String(media.douban_id)) ||
        (media.bangumi_id && String(sub.bangumiid) === String(media.bangumi_id)) ||
        (mediaTitleKey && safeStr(sub.name).toLowerCase() === mediaTitleKey)
      if (!idMatch) continue
      const subGroup = safeStr(sub.episode_group)
      if (subGroup !== normGroup) continue
      if (typeof sub.season === 'number') {
        map.set(sub.season, sub)
      }
    }
    return map
  }, [media, allSubscribes, episodeGroup])

  // 打开时同步初始剧集组
  useEffect(() => {
    if (open) {
      setEpisodeGroup(initialEpisodeGroup || media?.episode_group || '')
    }
  }, [open, initialEpisodeGroup, media?.episode_group])

  // 加载分季与缺集状态（接口报错不再静默伪造假「第 1 季」，展示报错与重试入口）
  useEffect(() => {
    if (!open || !media) return
    const sSeq = ++seasonReqSeq.current
    const nSeq = ++notExistReqSeq.current

    setSeasonsLoading(true)
    setSeasonsError(null)
    setNotExistsState('loading')
    setNotExistsMap({})

    const loadSeasons = async (): Promise<SeasonEntry[]> => {
      if (episodeGroup) {
        const res = await api.get<MediaSeason[]>(`media/group/seasons/${encodeURIComponent(episodeGroup)}`, {
          tmdbid: media.tmdb_id,
        })
        return normalizeSeasonList(res)
      }
      if (Array.isArray(media.season_info) && media.season_info.length > 0) {
        return normalizeSeasonList(media.season_info)
      }
      if (media.tmdb_id) {
        const detail = await api.get<MediaItem & { seasons?: Record<string, number[]> }>(
          `media/${encodeURIComponent(`tmdb:${media.tmdb_id}`)}`,
          { type_name: '电视剧' },
        )
        const fromInfo = normalizeSeasonList(detail?.season_info)
        if (fromInfo.length > 0) return fromInfo
        const fromMap = normalizeSeasonList(detail?.seasons)
        if (fromMap.length > 0) return fromMap
        const rawMap = await api.get<Record<string, number[]>>(`tmdb/seasons/${media.tmdb_id}`)
        const normalized = normalizeSeasonList(rawMap)
        if (normalized.length > 0) return normalized
      }
      if (media.douban_id || media.bangumi_id) {
        const routeId = media.douban_id ? `douban:${media.douban_id}` : `bangumi:${media.bangumi_id}`
        const detail = await api.get<MediaItem & { seasons?: Record<string, number[]> }>(
          `media/${encodeURIComponent(routeId)}`,
          { type_name: '电视剧' },
        )
        const fromInfo = normalizeSeasonList(detail?.season_info)
        if (fromInfo.length > 0) return fromInfo
        const fromMap = normalizeSeasonList(detail?.seasons)
        if (fromMap.length > 0) return fromMap
      }
      if (media.number_of_seasons && media.number_of_seasons > 0) {
        return Array.from({ length: media.number_of_seasons }, (_, idx) => ({
          season_number: idx + 1,
          name: `第 ${idx + 1} 季`,
          episode_count: 0,
        }))
      }
      return []
    }

    void loadSeasons()
      .then(loaded => {
        if (sSeq !== seasonReqSeq.current) return
        setSeasons(loaded)
        setSeasonsLoading(false)

        if (loaded.length === 0) {
          setNotExistsState('ready')
          return
        }

        // 联查缺集状态
        const seasonsPayload = loaded.map(s => ({
          season_number: s.season_number,
          episode_count: s.episode_count || 0,
        }))
        void api
          .post<NotExistMediaInfo[]>('mediaserver/notexists', {
            tmdbid: media.tmdb_id,
            imdbid: media.imdb_id,
            title: media.title,
            year: media.year,
            type: '电视剧',
            episode_group: episodeGroup || '',
            seasons: seasonsPayload,
          })
          .then(res => {
            if (nSeq !== notExistReqSeq.current) return
            const map: Record<number, NotExistMediaInfo> = {}
            if (Array.isArray(res)) {
              for (const item of res) {
                if (item && typeof item.season === 'number') {
                  map[item.season] = item
                }
              }
            }
            setNotExistsMap(map)
            setNotExistsState('ready')
          })
          .catch(() => {
            if (nSeq !== notExistReqSeq.current) return
            setNotExistsState('error')
          })
      })
      .catch(err => {
        if (sSeq !== seasonReqSeq.current) return
        setSeasons([])
        setSeasonsLoading(false)
        setNotExistsState('error')
        setSeasonsError(
          err instanceof Error && err.message.trim()
            ? err.message.trim()
            : '获取分季列表失败，请检查网络连接后重试',
        )
      })
  }, [open, media, episodeGroup, reloadNonce])

  // 初始化勾选季与模式
  useEffect(() => {
    if (!open || seasons.length === 0) return
    const valid = new Set(seasons.map(s => s.season_number))
    const nextSel = new Set<number>()
    const nextModes: Record<number, SeasonSubscribeMode> = {}
    for (const [sn, sub] of matchedSubBySeason.entries()) {
      if (valid.has(sn)) {
        nextSel.add(sn)
        nextModes[sn] = getSubscribeMode(sub)
      }
    }
    if (typeof initialSeason === 'number' && valid.has(initialSeason)) {
      nextSel.add(initialSeason)
      if (!nextModes[initialSeason]) nextModes[initialSeason] = 'normal'
    } else if (nextSel.size === 0 && seasons.length > 0) {
      // 未订阅任何季时，默认选中第 1 季（或首个正片季）减少一次点击
      const firstRegular = seasons.find(s => s.season_number > 0) || seasons[0]
      nextSel.add(firstRegular.season_number)
      nextModes[firstRegular.season_number] = 'normal'
    }
    setSelectedSeasons([...nextSel].sort((a, b) => a - b))
    setSeasonModes(nextModes)
  }, [open, seasons, matchedSubBySeason, initialSeason])

  const getSeasonStatus = (season: SeasonEntry) => {
    if (notExistsState === 'loading') return { label: '检测中', tone: 'neutral' as const, hint: '' }
    if (notExistsState === 'error') return { label: '状态未知', tone: 'neutral' as const, hint: '' }
    const miss = notExistsMap[season.season_number]
    if (!miss) return { label: '已入库', tone: 'ok' as const, hint: '本季全部集数已在媒体库中' }
    const missingCount = Array.isArray(miss.episodes) ? miss.episodes.length : 0
    const total = miss.total_episode || season.episode_count || 0
    if (missingCount === 0 || (total > 0 && missingCount >= total)) {
      return { label: '未入库', tone: 'err' as const, hint: total > 0 ? `共 ${total} 集尚未入库` : '尚未入库' }
    }
    return {
      label: `缺 ${missingCount} 集`,
      tone: 'warn' as const,
      hint: `缺失：${formatMissingRanges(miss.episodes)}`,
    }
  }

  const toggleSeason = (sn: number, force?: boolean) => {
    setSelectedSeasons(prev => {
      const has = prev.includes(sn)
      const nextChecked = force !== undefined ? force : !has
      if (nextChecked && !has) {
        setSeasonModes(m => {
          if (m[sn]) return m
          const isInLib = notExistsState === 'ready' && !notExistsMap[sn]
          return { ...m, [sn]: isInLib ? 'best_version_full' : 'normal' }
        })
        return [...prev, sn].sort((a, b) => a - b)
      }
      if (!nextChecked && has) {
        return prev.filter(x => x !== sn)
      }
      return prev
    })
  }

  const changeSummary = useMemo(() => {
    const selectedSet = new Set(selectedSeasons)
    let added = 0
    let updated = 0
    const removedSeasons: SeasonEntry[] = []
    for (const season of seasons) {
      const sn = season.season_number
      const existing = matchedSubBySeason.get(sn)
      const wantSelected = selectedSet.has(sn)
      const mode = seasonModes[sn] || 'normal'
      if (wantSelected && !existing) {
        added += 1
      } else if (!wantSelected && existing) {
        removedSeasons.push(season)
      } else if (wantSelected && existing && getSubscribeMode(existing) !== mode) {
        updated += 1
      }
    }
    return { added, updated, removedSeasons }
  }, [seasons, selectedSeasons, seasonModes, matchedSubBySeason])

  const executeSubmit = async () => {
    if (!media || submitting) return
    setSubmitting(true)
    try {
      const selectedSet = new Set(selectedSeasons)
      const visibleNums = seasons.map(s => s.season_number)
      let added = 0
      let updated = 0
      let removed = 0

      for (const sn of visibleNums) {
        const existing = matchedSubBySeason.get(sn)
        const wantSelected = selectedSet.has(sn)
        const mode = seasonModes[sn] || 'normal'
        const bestVersion = mode === 'best_version' || mode === 'best_version_full'
        const bestVersionFull = mode === 'best_version_full'
        const seasonMeta = seasons.find(s => s.season_number === sn)

        if (wantSelected && !existing) {
          const res = await api.post<{ success?: boolean; message?: string }>('subscribe/', {
            name: media.title || media.original_title || '未命名剧集',
            year: media.year || '',
            type: '电视剧',
            tmdbid: media.tmdb_id,
            imdbid: media.imdb_id,
            doubanid: media.douban_id,
            bangumiid: media.bangumi_id ? Number(media.bangumi_id) : undefined,
            season: sn,
            total_episode: seasonMeta?.episode_count || undefined,
            episode_group: episodeGroup || '',
            best_version: bestVersion,
            best_version_full: bestVersionFull,
            poster: resolvePoster(seasonMeta?.poster_path, media.poster_path) || undefined,
            backdrop: media.backdrop_path || undefined,
            vote: media.vote_average,
            description: seasonMeta?.overview || media.overview,
          })
          if (res?.success === false) {
            throw new Error(res.message || `第 ${sn} 季订阅失败`)
          }
          added += 1
        } else if (!wantSelected && existing) {
          await api.delete(`subscribe/${existing.id}`)
          removed += 1
        } else if (wantSelected && existing && getSubscribeMode(existing) !== mode) {
          await api.put('subscribe/', {
            id: existing.id,
            best_version: bestVersion,
            best_version_full: bestVersionFull,
          })
          updated += 1
        }
      }

      if (added + updated + removed === 0) {
        toast.info('订阅选择未发生变化')
      } else {
        const parts: string[] = []
        if (added > 0) parts.push(`新增 ${added} 季`)
        if (updated > 0) parts.push(`更新 ${updated} 季`)
        if (removed > 0) parts.push(`取消 ${removed} 季`)
        toast.success(`订阅已提交（${parts.join('，')}）`)
      }
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
      onCompleted?.()
      onOpenChange(false)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '提交分季订阅失败')
    } finally {
      setSubmitting(false)
    }
  }

  const handleSubmitClick = () => {
    if (!media || submitting || seasonsError || seasons.length === 0) return
    if (changeSummary.removedSeasons.length > 0) {
      setUnsubscribeConfirmOpen(true)
      return
    }
    void executeSubmit()
  }

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <ListVideo className="h-4 w-4 text-[var(--accent-text)]" />
              选择订阅季
            </DialogTitle>
            <DialogDescription>
              <span className="mp-privacy">
                {media?.title || '电视剧'}
                {media?.year ? ` (${media.year})` : ''}
              </span>
              {' · 支持多选季与洗版模式'}
            </DialogDescription>
          </DialogHeader>

          <DialogBody className="space-y-4 max-h-[66vh]">
            {/* 剧集组横滑切换 */}
            {episodeGroups.length > 0 && (
              <div className="space-y-1.5">
                <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--fg-muted)]">
                  <Layers className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                  <span>剧集组</span>
                </div>
                <div className="flex gap-2 overflow-x-auto mp-no-scrollbar pb-1">
                  <button
                    type="button"
                    onClick={() => setEpisodeGroup('')}
                    className={cn(
                      'mp-tile px-3 py-2 text-left shrink-0 min-w-[130px] cursor-pointer',
                      episodeGroup === '' && 'is-selected',
                    )}
                  >
                    <div className="text-xs font-semibold text-[var(--fg-primary)]">默认播出季</div>
                    <div className="text-[11px] text-[var(--fg-muted)] tabular-nums">TMDB 标准分季</div>
                  </button>
                  {episodeGroups.map(grp => (
                    <button
                      key={grp.id}
                      type="button"
                      onClick={() => setEpisodeGroup(grp.id)}
                      className={cn(
                        'mp-tile px-3 py-2 text-left shrink-0 min-w-[140px] max-w-[200px] cursor-pointer',
                        episodeGroup === grp.id && 'is-selected',
                      )}
                    >
                      <div className="text-xs font-semibold text-[var(--fg-primary)] truncate">{grp.name}</div>
                      <div className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                        {grp.group_count} 组 · {grp.episode_count} 集
                      </div>
                    </button>
                  ))}
                </div>
              </div>
            )}

            {/* 分季列表 */}
            {seasonsLoading ? (
              <div className="space-y-2.5">
                {Array.from({ length: 3 }).map((_, idx) => (
                  <Skeleton key={idx} className="h-24 w-full rounded-[10px]" />
                ))}
              </div>
            ) : seasonsError ? (
              <QueryErrorState
                framed={false}
                title="加载分季信息失败"
                error={seasonsError}
                onRetry={() => setReloadNonce(n => n + 1)}
              />
            ) : seasons.length === 0 ? (
              <div className="py-10 text-center text-xs text-[var(--fg-muted)]">暂无可订阅的分季信息</div>
            ) : (
              <div className="space-y-2">
                {seasons.map(season => {
                  const checked = selectedSeasons.includes(season.season_number)
                  const isSub = matchedSubBySeason.has(season.season_number)
                  const status = getSeasonStatus(season)
                  const poster = resolvePoster(season.poster_path, media?.poster_path)
                  const mode = seasonModes[season.season_number] || 'normal'
                  const switchId = `${idPrefix}-season-${season.season_number}`

                  return (
                    <div
                      key={season.season_number}
                      className={cn(
                        'rounded-[10px] p-3 border transition-colors flex items-start gap-3',
                        checked
                          ? 'bg-[color-mix(in_srgb,var(--accent-primary)_8%,var(--surface-recessed))] border-[color-mix(in_srgb,var(--accent-primary)_42%,transparent)]'
                          : 'bg-[var(--surface-recessed)] border-[var(--border-subtle)] hover:border-[var(--border-strong)]',
                      )}
                    >
                      {/* 季海报（点击同步切换订阅勾选） */}
                      <label
                        htmlFor={switchId}
                        className="w-[54px] h-[80px] rounded-[7px] overflow-hidden bg-[var(--bg-elevated)] border border-[var(--border-hairline)] shrink-0 flex items-center justify-center cursor-pointer"
                      >
                        {poster ? (
                          <img
                            src={poster}
                            alt={privacyMode ? '分季海报' : season.name || ''}
                            loading="lazy"
                            className="mp-privacy-media w-full h-full object-cover"
                          />
                        ) : (
                          <Film className="h-5 w-5 text-[var(--fg-muted)]" />
                        )}
                      </label>

                      {/* 季元信息与模式槽（label 绑定开关 + 兄弟模式按钮，彻底无嵌套交互） */}
                      <div className="min-w-0 flex-1 space-y-1.5">
                        <label htmlFor={switchId} className="block space-y-1.5 cursor-pointer select-none">
                          <div className="flex items-center gap-2 flex-wrap">
                            <span className="text-xs font-semibold tabular-nums text-[var(--accent-text)]">
                              S{String(season.season_number).padStart(2, '0')}
                            </span>
                            <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate mp-privacy">
                              {season.name}
                            </span>
                            <span title={status.hint}>
                              <Badge tone={status.tone}>{status.label}</Badge>
                            </span>
                            {isSub && <Badge tone="ok">已订阅</Badge>}
                          </div>

                          <div className="flex items-center gap-3 text-[11px] text-[var(--fg-muted)] tabular-nums flex-wrap">
                            {typeof season.vote_average === 'number' && season.vote_average > 0 && (
                              <span className="inline-flex items-center gap-1 text-[var(--status-warn)] font-medium">
                                <Star className="h-3 w-3 fill-current" />
                                {season.vote_average.toFixed(1)}
                              </span>
                            )}
                            {season.air_date && (
                              <span className="inline-flex items-center gap-1">
                                <Calendar className="h-3 w-3" />
                                {season.air_date}
                              </span>
                            )}
                            {typeof season.episode_count === 'number' && season.episode_count > 0 && (
                              <span>共 {season.episode_count} 集</span>
                            )}
                          </div>
                        </label>

                        {/* 固定常驻三态模式槽位（选中与未选中保持严格等高与达标对比度，点击任意模式同时选中该季） */}
                        <div
                          className={cn(
                            'pt-1 flex items-center gap-1.5 flex-wrap transition-opacity',
                            checked ? 'opacity-100' : 'opacity-80 hover:opacity-100',
                          )}
                        >
                          <Sparkles className="h-3 w-3 text-[var(--fg-muted)] shrink-0" />
                          <div className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px]">
                            {MODE_OPTIONS.map(opt => {
                              const activeMode = checked && mode === opt.value
                              return (
                                <button
                                  key={opt.value}
                                  type="button"
                                  aria-pressed={activeMode}
                                  onClick={() => {
                                    if (!checked) toggleSeason(season.season_number, true)
                                    setSeasonModes(prev => ({ ...prev, [season.season_number]: opt.value }))
                                  }}
                                  className={cn(
                                    'mp-touch-target h-[22px] px-2 rounded-[5px] text-[11px] cursor-pointer transition-all',
                                    activeMode
                                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--accent-text)] font-semibold'
                                      : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                                  )}
                                >
                                  {opt.label}
                                </button>
                              )
                            })}
                          </div>
                        </div>
                      </div>

                      {/* 右侧开关 */}
                      <div className="shrink-0 pt-1">
                        <Switch
                          id={switchId}
                          checked={checked}
                          onCheckedChange={val => toggleSeason(season.season_number, val)}
                          aria-label={`选择第 ${season.season_number} 季`}
                        />
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </DialogBody>

          <DialogFooter className="justify-between gap-2 flex-wrap">
            <span className="text-xs text-[var(--fg-muted)] tabular-nums">
              {changeSummary.added > 0 || changeSummary.updated > 0 || changeSummary.removedSeasons.length > 0 ? (
                <span className="inline-flex items-center gap-1.5 flex-wrap">
                  {changeSummary.added > 0 && (
                    <span className="text-[var(--accent-text)] font-medium">新增 {changeSummary.added} 季</span>
                  )}
                  {changeSummary.updated > 0 && (
                    <span className="text-[var(--fg-primary)] font-medium">更新 {changeSummary.updated} 季</span>
                  )}
                  {changeSummary.removedSeasons.length > 0 && (
                    <span className="text-[var(--status-err)] font-medium">
                      将取消 {changeSummary.removedSeasons.length} 季订阅
                    </span>
                  )}
                </span>
              ) : (
                <>已选 {selectedSeasons.length} / {seasons.length} 季</>
              )}
            </span>
            <div className="flex items-center gap-2">
              <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)} disabled={submitting}>
                取消
              </Button>
              <Button
                variant="primary"
                size="sm"
                loading={submitting}
                disabled={seasonsLoading || Boolean(seasonsError) || seasons.length === 0}
                onClick={handleSubmitClick}
              >
                <Check className="h-3.5 w-3.5" />
                确认订阅
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 取消勾选已订阅季时的二次危险确认 */}
      <DangerConfirmDialog
        open={unsubscribeConfirmOpen}
        onOpenChange={setUnsubscribeConfirmOpen}
        title={`确认取消 ${changeSummary.removedSeasons.length} 季订阅？`}
        description="取消勾选的已订阅分季将被永久删除，对应的自定义过滤规则、洗版设置与站点绑定也会一并清除。"
        impacts={[
          ...changeSummary.removedSeasons.map(
            s => `永久删除 S${String(s.season_number).padStart(2, '0')}（${s.name || `第 ${s.season_number} 季`}）订阅及过滤配置`,
          ),
          ...(changeSummary.added > 0 ? [`同时新增 ${changeSummary.added} 季订阅`] : []),
          ...(changeSummary.updated > 0 ? [`同时更新 ${changeSummary.updated} 季洗版模式`] : []),
        ]}
        confirmText="确认取消并提交"
        cancelText="返回检查"
        loading={submitting}
        onConfirm={async () => {
          setUnsubscribeConfirmOpen(false)
          await executeSubmit()
        }}
      />
    </>
  )
}
