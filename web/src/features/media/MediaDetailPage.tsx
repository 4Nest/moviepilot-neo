import { useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Clock,
  Disc,
  ExternalLink,
  Film,
  Heart,
  Layers,
  Loader2,
  Play,
  RefreshCw,
  Search,
  Star,
  Tv,
  User,
} from 'lucide-react'
import {
  Badge,
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  EmptyState,
  QueryErrorState,
  Skeleton,
  Well,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { formatCountryLabel, formatDepartmentLabel, formatGenreName } from '@/lib/displayLabels'
import { resolveMediaImageUrl } from '@/lib/mediaImage'
import type { EpisodeGroup, MediaItem, MediaSeason, PersonItem, SubscribeItem } from '@/lib/api/types'
import { SearchSiteDialog, loadStoredSearchSelection } from '@/features/search/SearchSiteDialog'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import {
  type ExtendedMediaItem,
  MediaRail,
  buildSubscribedMediaKeySet,
  findMatchingSubscribe,
  normalizeMediaTypeText,
} from '@/features/discover/MediaCard'
import { type NotExistMediaInfo, SubscribeSeasonDialog } from '@/features/discover/SubscribeSeasonDialog'
import { useUIStore } from '@/stores/uiStore'

interface RawPersonLike {
  id?: string | number
  source?: string
  name?: string
  original_name?: string
  character?: string
  job?: string
  role?: string
  known_for_department?: string
  profile_path?: string
  avatar?: string
}

interface RawMediaLike extends Partial<ExtendedMediaItem> {
  id?: number | string
  name?: string
  original_name?: string
  media_type?: string
}

interface MediaServerExistsItem {
  id?: string
  server?: string
  path?: string
  play_url?: string
  url?: string
}

interface MediaReleaseEntry {
  type?: number
  date?: string
  release_date?: string
  iso_code?: string
  iso_3166_1?: string
}

interface DetailMediaPayload extends ExtendedMediaItem {
  tagline?: string
  episode_run_time?: number[]
  seasons?: Record<string, number[]>
  production_companies?: Array<string | { name?: string }>
  recommendations?: RawMediaLike[]
  similar?: RawMediaLike[]
  release_dates?: MediaReleaseEntry[]
  digital_release_date?: string
  physical_release_date?: string
  extra?: {
    certification?: string
    directors?: Array<string | RawPersonLike>
    writers?: Array<string | RawPersonLike>
    actors?: Array<string | RawPersonLike>
    cast?: Array<string | RawPersonLike>
    recommendations?: RawMediaLike[]
    similar?: RawMediaLike[]
    episode_groups?: EpisodeGroup[]
    release_dates?: MediaReleaseEntry[]
    digital_release_date?: string
    physical_release_date?: string
    tagline?: string
    [key: string]: unknown
  }
}

interface TmdbEpisodeDetail {
  season_number?: number
  episode_number: number
  name?: string
  air_date?: string
  overview?: string
  still_path?: string
  runtime?: number
  vote_average?: number
}

function extractEarliestMovieRelease(
  media: DetailMediaPayload,
  targetType: 4 | 5,
): { date: string; region?: string } | null {
  const directField = targetType === 4 ? media.digital_release_date || media.extra?.digital_release_date : media.physical_release_date || media.extra?.physical_release_date
  if (typeof directField === 'string' && directField.trim()) {
    return { date: directField.trim().slice(0, 10) }
  }
  const rawList = Array.isArray(media.release_dates)
    ? media.release_dates
    : Array.isArray(media.extra?.release_dates)
      ? media.extra.release_dates
      : []
  const matched = rawList
    .filter(item => item && item.type === targetType && (item.date || item.release_date))
    .map(item => ({
      date: String(item.date || item.release_date || '').slice(0, 10),
      region: (item.iso_code || item.iso_3166_1 || '').trim().toUpperCase() || undefined,
    }))
    .filter(item => /^\d{4}-\d{2}-\d{2}/.test(item.date))
    .sort((a, b) => a.date.localeCompare(b.date))
  return matched[0] || null
}

function unwrapExistsRemoteMap(raw: unknown): Record<number, number[]> {
  const obj =
    raw && typeof raw === 'object' && 'data' in raw && (raw as Record<string, unknown>).data && typeof (raw as Record<string, unknown>).data === 'object'
      ? ((raw as Record<string, unknown>).data as Record<string, unknown>)
      : raw && typeof raw === 'object'
        ? (raw as Record<string, unknown>)
        : {}
  const out: Record<number, number[]> = {}
  for (const [k, v] of Object.entries(obj)) {
    const sn = Number.parseInt(k, 10)
    if (!Number.isFinite(sn) || sn < 0 || !Array.isArray(v)) continue
    out[sn] = v.map(n => Number(n)).filter(n => Number.isFinite(n) && n > 0)
  }
  return out
}

function formatMissingEpisodeBrief(eps: number[]): string {
  if (!eps || eps.length === 0) return ''
  const sorted = [...eps].sort((a, b) => a - b)
  if (sorted.length <= 6) return sorted.map(n => `E${String(n).padStart(2, '0')}`).join(', ')
  return `${sorted.slice(0, 4).map(n => `E${String(n).padStart(2, '0')}`).join(', ')} 等 ${sorted.length} 集`
}

function resolveTmdbImageUrl(raw?: string | null, size: 'w342' | 'w500' | 'original' = 'w500'): string | undefined {
  return resolveMediaImageUrl(raw, size)
}

function normalizePersonEntry(raw: unknown, fallbackSource: string, defaultCharacter?: string): PersonItem | null {
  if (!raw) return null
  if (typeof raw === 'string') {
    const clean = raw.trim()
    if (!clean) return null
    return {
      id: clean,
      name: clean,
      character: defaultCharacter,
      source: fallbackSource,
    }
  }
  if (typeof raw !== 'object') return null
  const p = raw as RawPersonLike
  const name = (p.name || p.original_name || '').trim()
  if (!name) return null
  return {
    id: p.id ?? name,
    name,
    original_name: p.original_name,
    character: p.character || p.role || p.job || defaultCharacter,
    known_for_department: p.known_for_department,
    profile_path: resolveTmdbImageUrl(p.profile_path || p.avatar, 'w342'),
    source: p.source || fallbackSource,
  }
}

function normalizeRelatedMediaList(
  rawList: unknown,
  fallbackType: '电影' | '电视剧',
  fallbackSource: string,
  excludeTmdbId?: number,
  excludeTitle?: string,
): ExtendedMediaItem[] {
  if (!Array.isArray(rawList)) return []
  const out: ExtendedMediaItem[] = []
  const seen = new Set<string>()
  for (const entry of rawList) {
    if (!entry || typeof entry !== 'object') continue
    const raw = entry as RawMediaLike
    const title = (raw.title || raw.name || raw.original_title || raw.original_name || '').trim()
    if (!title) continue
    const numericId =
      typeof raw.tmdb_id === 'number' && raw.tmdb_id > 0
        ? raw.tmdb_id
        : typeof raw.id === 'number' && raw.id > 0
          ? raw.id
          : undefined
    if (excludeTmdbId && numericId && numericId === excludeTmdbId) continue
    if (!excludeTmdbId && excludeTitle && title.toLowerCase() === excludeTitle.toLowerCase()) continue

    const dedupeKey = numericId ? `tmdb:${numericId}` : `${title.toLowerCase()}::${raw.year || ''}`
    if (seen.has(dedupeKey)) continue
    seen.add(dedupeKey)

    const rawDate = raw.release_date || raw.first_air_date || ''
    const year = raw.year || (typeof rawDate === 'string' && rawDate.length >= 4 ? rawDate.slice(0, 4) : undefined)
    const resolvedType = raw.type
      ? raw.type
      : raw.media_type === 'tv'
        ? '电视剧'
        : raw.media_type === 'movie'
          ? '电影'
          : fallbackType

    out.push({
      ...raw,
      source: raw.source || fallbackSource,
      type: resolvedType,
      title,
      year,
      tmdb_id: numericId,
      poster_path: resolveTmdbImageUrl(raw.poster_path, 'w500'),
      backdrop_path: resolveTmdbImageUrl(raw.backdrop_path, 'w500'),
    })
  }
  return out
}

interface NormalizedSeason {
  season_number: number
  name: string
  episode_count: number
  air_date?: string
  overview?: string
  poster_path?: string
  episodes: TmdbEpisodeDetail[]
}

interface CrewGroup {
  role: string
  members: Array<{ id?: string | number; name: string }>
}

const MEDIA_STATUS_LABELS: Record<string, string> = {
  Released: '已上映',
  'Returning Series': '连载中',
  Ended: '已完结',
  Canceled: '已取消',
  Cancelled: '已取消',
  'In Production': '制作中',
  'Post Production': '后期制作',
  Planned: '筹备中',
  Pilot: '试播集',
}

const CREW_ROLE_LABELS: Record<string, string> = {
  Director: '导演',
  Creator: '主创',
  Writer: '编剧',
  Screenplay: '编剧',
  Story: '故事',
  Producer: '制片人',
  'Executive Producer': '执行制片',
}

const CREW_ROLE_ORDER: Record<string, number> = {
  导演: 1,
  主创: 2,
  编剧: 3,
  故事: 4,
  制片人: 5,
  执行制片: 6,
}

const LANG_LABELS: Record<string, string> = {
  zh: '中文',
  cn: '中文',
  en: '英语',
  ja: '日语',
  ko: '韩语',
  fr: '法语',
  de: '德语',
  es: '西班牙语',
  ru: '俄语',
  it: '意大利语',
}

function buildCrewGroups(media: DetailMediaPayload): CrewGroup[] {
  const bucketMap = new Map<string, Array<{ id?: string | number; name: string }>>()
  const push = (role: string, name: string, id?: string | number) => {
    const clean = name.trim()
    if (!clean) return
    const list = bucketMap.get(role) || []
    const existing = list.find(m => m.name === clean)
    if (!existing) {
      list.push({ id, name: clean })
    } else if (!existing.id && id) {
      existing.id = id
    }
    bucketMap.set(role, list)
  }

  const pushEntry = (entry: unknown, defaultRole: string) => {
    if (!entry) return
    if (typeof entry === 'string') {
      push(defaultRole, entry)
    } else if (typeof entry === 'object') {
      const p = entry as RawPersonLike
      const name = (p.name || p.original_name || '').trim()
      if (!name) return
      const rawRole = p.job || p.role
      const role = (rawRole && CREW_ROLE_LABELS[rawRole]) || rawRole || defaultRole
      push(role, name, p.id)
    }
  }

  if (Array.isArray(media.directors)) {
    for (const d of media.directors) pushEntry(d, '导演')
  }
  if (Array.isArray(media.extra?.directors)) {
    for (const d of media.extra.directors) pushEntry(d, '导演')
  }
  if (Array.isArray(media.extra?.writers)) {
    for (const w of media.extra.writers) pushEntry(w, '编剧')
  }

  return Array.from(bucketMap.entries())
    .map(([role, members]) => ({ role, members }))
    .sort((a, b) => (CREW_ROLE_ORDER[a.role] ?? 99) - (CREW_ROLE_ORDER[b.role] ?? 99))
}

function buildCastList(media: DetailMediaPayload): PersonItem[] {
  const fallbackSource = media.source || 'tmdb'
  const out: PersonItem[] = []
  const seen = new Set<string>()
  const append = (raw: unknown, defaultChar?: string) => {
    const item = normalizePersonEntry(raw, fallbackSource, defaultChar)
    if (!item || !item.name) return
    const key = item.id !== undefined && item.id !== item.name ? `id:${item.id}` : `name:${item.name.toLowerCase()}`
    if (seen.has(key)) return
    seen.add(key)
    out.push(item)
  }

  if (Array.isArray(media.actors)) {
    for (const a of media.actors) append(a)
  }
  if (Array.isArray(media.extra?.actors)) {
    for (const a of media.extra.actors) append(a)
  }
  if (out.length === 0 && Array.isArray(media.extra?.cast)) {
    media.extra.cast.forEach((c, idx) => append(c, idx < 5 ? '主演' : '演员'))
  }
  return out
}

function isNavigablePersonId(id: string | number | undefined | null, name?: string): boolean {
  if (id === undefined || id === null) return false
  const raw = String(id).trim()
  if (!raw || raw === '0') return false
  if (typeof id === 'number') return Number.isFinite(id) && id > 0
  if (/^\d+$/.test(raw)) return Number(raw) > 0
  // 允许非纯数字合法 ID（如豆瓣/Bangumi/AniList/带前缀 ID），仅排除与人物纯姓名完全相同的回退占位串
  const cleanName = (name || '').trim()
  if (cleanName && raw === cleanName) return false
  return /^[a-zA-Z0-9._:-]+$/.test(raw)
}

function buildNormalizedSeasons(media: DetailMediaPayload): NormalizedSeason[] {
  const list: NormalizedSeason[] = []

  if (Array.isArray(media.season_info) && media.season_info.length > 0) {
    for (const s of media.season_info as Array<MediaSeason & { episodes?: any[] }>) {
      const sn = s.season_number ?? 0
      const epCount = s.episode_count ?? (Array.isArray(s.episodes) ? s.episodes.length : 0)
      const episodes = Array.isArray(s.episodes)
        ? s.episodes.map((ep, i) => ({
            episode_number: ep.episode_number ?? ep.episode ?? i + 1,
            name: ep.name,
            air_date: ep.air_date,
            overview: ep.overview,
            still_path: resolveTmdbImageUrl(ep.still_path, 'w500'),
            runtime: ep.runtime,
            vote_average: ep.vote_average,
          }))
        : []
      list.push({
        season_number: sn,
        name: s.name || (sn === 0 ? '特别篇' : `第 ${sn} 季`),
        episode_count: epCount,
        air_date: s.air_date,
        overview: s.overview,
        poster_path: s.poster_path,
        episodes,
      })
    }
  } else if (media.seasons && typeof media.seasons === 'object') {
    for (const [k, eps] of Object.entries(media.seasons)) {
      const sn = Number.parseInt(k, 10)
      if (!Number.isFinite(sn) || sn < 0) continue
      const arr = Array.isArray(eps) ? eps : []
      list.push({
        season_number: sn,
        name: sn === 0 ? '特别篇' : `第 ${sn} 季`,
        episode_count: arr.length,
        episodes: [],
      })
    }
  }

  // 第 0 季（特别篇）排在最后，对齐旧版习惯
  return list.sort((a, b) => {
    if (a.season_number === 0) return 1
    if (b.season_number === 0) return -1
    return a.season_number - b.season_number
  })
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `MediaDetailView.vue`：
 * 闭合式宽银幕 Hero 舞台 + 两栏主体（左 .mp-well 剧情/主创/外链 + 剧集季手风琴；右 19rem .mp-well 事实信息表）
 * + 底部演职员与推荐影视横滑栈。
 */
export default function MediaDetailPage() {
  const { id = '' } = useParams()
  const [searchParams] = useSearchParams()
  const navigate = useNavigate()
  const privacyMode = useUIStore(s => s.privacyMode)
  const typeParam = searchParams.get('type') || '电影'

  const [subTarget, setSubTarget] = useState<MediaItem | null>(null)
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)
  const [seasonDialogTarget, setSeasonDialogTarget] = useState<{ media: MediaItem; season?: number } | null>(null)
  const [searchSiteDialogOpen, setSearchSiteDialogOpen] = useState(false)
  const [pendingSearchArea, setPendingSearchArea] = useState<'title' | 'imdbid'>('title')
  const [pendingSearchSeason, setPendingSearchSeason] = useState<number | undefined>(undefined)
  const [selectedEpisodeGroup, setSelectedEpisodeGroup] = useState<string>('')
  const [groupSeasons, setGroupSeasons] = useState<NormalizedSeason[] | null>(null)
  const [groupSeasonsLoading, setGroupSeasonsLoading] = useState(false)
  const [openSeason, setOpenSeason] = useState<number | null>(null)
  const [seasonEpisodesMap, setSeasonEpisodesMap] = useState<Record<number, TmdbEpisodeDetail[]>>({})
  const [seasonEpisodesLoading, setSeasonEpisodesLoading] = useState<Record<number, boolean>>({})
  const [seasonEpisodesError, setSeasonEpisodesError] = useState<Record<number, string | null>>({})
  const [existsRemoteMap, setExistsRemoteMap] = useState<Record<number, number[]>>({})
  const [existsRemoteLoaded, setExistsRemoteLoaded] = useState(false)
  const [notExistsMap, setNotExistsMap] = useState<Record<number, NotExistMediaInfo>>({})
  const [notExistsReady, setNotExistsReady] = useState(false)
  const [backdropFailed, setBackdropFailed] = useState(false)
  const [posterFailed, setPosterFailed] = useState(false)
  const [heroSubHover, setHeroSubHover] = useState(false)
  const [overviewExpanded, setOverviewExpanded] = useState(false)
  const [failedCastAvatars, setFailedCastAvatars] = useState<Record<string, boolean>>({})
  const [castCanLeft, setCastCanLeft] = useState(false)
  const [castCanRight, setCastCanRight] = useState(false)

  const groupReqSeq = useRef(0)
  const episodeReqGen = useRef(0)
  const notExistsReqSeq = useRef(0)
  const existsRemoteReqSeq = useRef(0)
  const castScrollerRef = useRef<HTMLDivElement | null>(null)

  const decodedId = decodeURIComponent(id)

  useEffect(() => {
    setBackdropFailed(false)
    setPosterFailed(false)
    setOverviewExpanded(false)
    setFailedCastAvatars({})
    setPendingSearchSeason(undefined)
    setSelectedEpisodeGroup('')
    setGroupSeasons(null)
    setGroupSeasonsLoading(false)
    setOpenSeason(null)
    setSeasonEpisodesMap({})
    setSeasonEpisodesLoading({})
    setSeasonEpisodesError({})
    setExistsRemoteMap({})
    setExistsRemoteLoaded(false)
    setNotExistsMap({})
    setNotExistsReady(false)
    groupReqSeq.current += 1
    episodeReqGen.current += 1
    notExistsReqSeq.current += 1
    existsRemoteReqSeq.current += 1
  }, [decodedId])

  const mediaQuery = useQuery({
    queryKey: ['media', 'detail', decodedId, typeParam],
    queryFn: () => api.get<DetailMediaPayload>(`media/${encodeURIComponent(decodedId)}`, { type_name: typeParam }),
    enabled: Boolean(decodedId),
  })

  const media = mediaQuery.data
  const isTV = normalizeMediaTypeText(media?.type || typeParam) === '电视剧'

  const embeddedRecommendations = useMemo(
    () =>
      media
        ? normalizeRelatedMediaList(
            media.recommendations ?? media.extra?.recommendations,
            isTV ? '电视剧' : '电影',
            media.source || 'tmdb',
            media.tmdb_id,
            media.title,
          )
        : [],
    [media, isTV],
  )

  const embeddedSimilar = useMemo(
    () =>
      media
        ? normalizeRelatedMediaList(
            media.similar ?? media.extra?.similar,
            isTV ? '电视剧' : '电影',
            media.source || 'tmdb',
            media.tmdb_id,
            media.title,
          )
        : [],
    [media, isTV],
  )

  const existsQuery = useQuery({
    queryKey: ['mediaserver', 'exists', decodedId, media?.tmdb_id, media?.title],
    queryFn: () =>
      api.get<{ item?: MediaServerExistsItem | null }>('mediaserver/exists', {
        tmdbid: media?.tmdb_id,
        title: media?.title,
        year: media?.year,
        mtype: media?.type || typeParam,
      }),
    enabled: Boolean(media?.title),
    retry: false,
  })

  const groupsQuery = useQuery({
    queryKey: ['media', 'groups', media?.tmdb_id],
    queryFn: async () => {
      const res = await api.get<EpisodeGroup[] | { data?: EpisodeGroup[] }>(`media/groups/${media?.tmdb_id}`)
      return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
    },
    enabled: Boolean(media?.tmdb_id && isTV),
    retry: false,
  })

  const subscribesQ = useQuery({
    queryKey: ['subscribe', 'list', 'for-cards'],
    queryFn: async () => {
      const res = await api.get<SubscribeItem[]>('subscribe/')
      return Array.isArray(res) ? res : []
    },
    staleTime: 30_000,
    retry: false,
  })

  const tmdbTypeSeg = isTV ? 'tv' : 'movie'

  // 当详情对象未内嵌 recommendations / similar 时，优先调真实 TMDB 推荐与相似接口（绝不用全局热门榜冒充）
  const tmdbRecommendQ = useQuery({
    queryKey: ['tmdb', 'recommend', media?.tmdb_id, tmdbTypeSeg],
    queryFn: async () => {
      const res = await api.get<RawMediaLike[] | { data?: RawMediaLike[] }>(
        `tmdb/recommend/${media?.tmdb_id}/${tmdbTypeSeg}`,
      )
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: Boolean(media?.tmdb_id) && embeddedRecommendations.length === 0,
    staleTime: 5 * 60_000,
    retry: false,
  })

  const tmdbSimilarQ = useQuery({
    queryKey: ['tmdb', 'similar', media?.tmdb_id, tmdbTypeSeg],
    queryFn: async () => {
      const res = await api.get<RawMediaLike[] | { data?: RawMediaLike[] }>(
        `tmdb/similar/${media?.tmdb_id}/${tmdbTypeSeg}`,
      )
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: Boolean(media?.tmdb_id) && embeddedSimilar.length === 0,
    staleTime: 5 * 60_000,
    retry: false,
  })

  const recommendationItems = useMemo(() => {
    if (embeddedRecommendations.length > 0) return embeddedRecommendations
    if (!media) return []
    return normalizeRelatedMediaList(
      tmdbRecommendQ.data,
      isTV ? '电视剧' : '电影',
      media.source || 'tmdb',
      media.tmdb_id,
      media.title,
    )
  }, [embeddedRecommendations, tmdbRecommendQ.data, media, isTV])

  const similarItems = useMemo(() => {
    if (embeddedSimilar.length > 0) return embeddedSimilar
    if (!media) return []
    return normalizeRelatedMediaList(
      tmdbSimilarQ.data,
      isTV ? '电视剧' : '电影',
      media.source || 'tmdb',
      media.tmdb_id,
      media.title,
    )
  }, [embeddedSimilar, tmdbSimilarQ.data, media, isTV])

  const subscribedKeys = useMemo(() => buildSubscribedMediaKeySet(subscribesQ.data), [subscribesQ.data])

  // 剧集组精确联动过滤：切换剧集组时仅匹配当前剧集组下的订阅，避免误改默认季订阅
  const matchedSubscribes = useMemo(() => {
    if (!media || !Array.isArray(subscribesQ.data)) return []
    const normGroup = selectedEpisodeGroup.trim()
    return subscribesQ.data.filter(sub => {
      const idMatched =
        (media.tmdb_id && sub.tmdbid === media.tmdb_id) ||
        (media.douban_id && String(sub.doubanid) === String(media.douban_id)) ||
        (media.bangumi_id && String(sub.bangumiid) === String(media.bangumi_id)) ||
        (media.title && sub.name?.toLowerCase() === media.title.toLowerCase())
      if (!idMatched) return false
      if (isTV) {
        const subGroup = typeof sub.episode_group === 'string' ? sub.episode_group.trim() : ''
        if (subGroup !== normGroup) return false
      }
      return true
    })
  }, [media, subscribesQ.data, isTV, selectedEpisodeGroup])

  const subscribedSeasonSet = useMemo(() => {
    const s = new Set<number>()
    for (const sub of matchedSubscribes) {
      if (typeof sub.season === 'number') s.add(sub.season)
    }
    return s
  }, [matchedSubscribes])

  const isSubscribed = matchedSubscribes.length > 0

  const defaultSeasons = useMemo(() => (media ? buildNormalizedSeasons(media) : []), [media])
  const activeSeasons = selectedEpisodeGroup && groupSeasons !== null ? groupSeasons : defaultSeasons

  // 切换剧集组：立即调用 GET media/group/seasons/{groupId}?tmdbid=... 并清空单集缓存与逐集入库状态
  const handleSelectEpisodeGroup = (groupId: string) => {
    if (groupId === selectedEpisodeGroup) return
    const reqId = ++groupReqSeq.current
    episodeReqGen.current += 1
    existsRemoteReqSeq.current += 1
    setSelectedEpisodeGroup(groupId)
    setOpenSeason(null)
    setSeasonEpisodesMap({})
    setSeasonEpisodesLoading({})
    setSeasonEpisodesError({})
    setExistsRemoteMap({})
    setExistsRemoteLoaded(false)
    setNotExistsMap({})
    setNotExistsReady(false)

    if (!groupId) {
      setGroupSeasons(null)
      setGroupSeasonsLoading(false)
      return
    }

    setGroupSeasons([])
    setGroupSeasonsLoading(true)
    void api
      .get<Array<MediaSeason & { episodes?: TmdbEpisodeDetail[] }>>(
        `media/group/seasons/${encodeURIComponent(groupId)}`,
        { tmdbid: media?.tmdb_id },
      )
      .then(res => {
        if (reqId !== groupReqSeq.current) return
        const arr = Array.isArray(res) ? res : []
        const normalized: NormalizedSeason[] = arr
          .map(s => {
            const sn = s.season_number ?? 0
            const eps = Array.isArray(s.episodes)
              ? s.episodes.map((ep, i) => ({
                  season_number: ep.season_number ?? sn,
                  episode_number: ep.episode_number ?? i + 1,
                  name: ep.name,
                  air_date: ep.air_date,
                  overview: ep.overview,
                  still_path: resolveTmdbImageUrl(ep.still_path, 'w500'),
                  runtime: ep.runtime,
                  vote_average: ep.vote_average,
                }))
              : []
            return {
              season_number: sn,
              name: s.name || (sn === 0 ? '特别篇' : `第 ${sn} 季`),
              episode_count: s.episode_count ?? eps.length,
              air_date: s.air_date,
              overview: s.overview,
              poster_path: s.poster_path,
              episodes: eps,
            }
          })
          .sort((a, b) => {
            if (a.season_number === 0) return 1
            if (b.season_number === 0) return -1
            return a.season_number - b.season_number
          })
        setGroupSeasons(normalized)
        const prefilled: Record<number, TmdbEpisodeDetail[]> = {}
        for (const s of normalized) {
          if (s.episodes.length > 0) prefilled[s.season_number] = s.episodes
        }
        setSeasonEpisodesMap(prefilled)
      })
      .catch(() => {
        if (reqId !== groupReqSeq.current) return
        setGroupSeasons([])
        toast.error('加载剧集组分季失败')
      })
      .finally(() => {
        if (reqId === groupReqSeq.current) setGroupSeasonsLoading(false)
      })
  }

  // 电视剧分季缺集状态查询：POST mediaserver/notexists
  useEffect(() => {
    if (!media || !isTV || activeSeasons.length === 0) return
    const reqId = ++notExistsReqSeq.current
    setNotExistsReady(false)
    void api
      .post<NotExistMediaInfo[]>('mediaserver/notexists', {
        tmdbid: media.tmdb_id,
        imdbid: media.imdb_id,
        title: media.title,
        year: media.year,
        type: '电视剧',
        episode_group: selectedEpisodeGroup || '',
        seasons: activeSeasons.map(s => ({
          season_number: s.season_number,
          episode_count: s.episode_count,
        })),
      })
      .then(res => {
        if (reqId !== notExistsReqSeq.current) return
        const map: Record<number, NotExistMediaInfo> = {}
        if (Array.isArray(res)) {
          for (const item of res) {
            if (item && typeof item.season === 'number') map[item.season] = item
          }
        }
        setNotExistsMap(map)
        setNotExistsReady(true)
      })
      .catch(() => {
        if (reqId !== notExistsReqSeq.current) return
        setNotExistsReady(false)
      })
  }, [media?.tmdb_id, media?.title, isTV, selectedEpisodeGroup, activeSeasons.length])

  const fetchSeasonEpisodes = (sn: number, force = false) => {
    if (!media?.tmdb_id) return
    const existingEps = seasonEpisodesMap[sn]
    if (!force && ((existingEps && existingEps.length > 0) || seasonEpisodesLoading[sn])) return

    const gen = episodeReqGen.current
    setSeasonEpisodesLoading(prev => ({ ...prev, [sn]: true }))
    setSeasonEpisodesError(prev => ({ ...prev, [sn]: null }))
    const req = selectedEpisodeGroup
      ? api.get<TmdbEpisodeDetail[]>(`tmdb/${media.tmdb_id}/${sn}`, { episode_group: selectedEpisodeGroup })
      : api.get<TmdbEpisodeDetail[]>(`tmdb/${media.tmdb_id}/${sn}`)
    void req
      .then(res => {
        if (gen !== episodeReqGen.current) return
        const eps = (Array.isArray(res) ? res : []).map((ep, i) => ({
          ...ep,
          episode_number: ep.episode_number ?? i + 1,
          still_path: resolveTmdbImageUrl(ep.still_path, 'w500'),
        }))
        setSeasonEpisodesMap(prev => ({ ...prev, [sn]: eps }))
      })
      .catch(err => {
        if (gen !== episodeReqGen.current) return
        setSeasonEpisodesMap(prev => ({ ...prev, [sn]: [] }))
        setSeasonEpisodesError(prev => ({
          ...prev,
          [sn]: err instanceof Error && err.message.trim() ? err.message.trim() : '加载单集详情失败，请重试',
        }))
      })
      .finally(() => {
        if (gen === episodeReqGen.current) {
          setSeasonEpisodesLoading(prev => ({ ...prev, [sn]: false }))
        }
      })
  }

  // 按需展开分季：调 GET tmdb/{tmdbid}/{season} 拉取单集详情 + POST mediaserver/exists_remote 拉取逐集入库绿勾
  const handleToggleSeason = (season: NormalizedSeason) => {
    const sn = season.season_number
    if (openSeason === sn) {
      setOpenSeason(null)
      return
    }
    setOpenSeason(sn)

    // 1. 拉取单集入库状态映射（带递增序号守卫，防快切剧集/剧集组串数据）
    if (!existsRemoteLoaded && media) {
      setExistsRemoteLoaded(true)
      const remoteReqId = ++existsRemoteReqSeq.current
      void api
        .post<unknown>('mediaserver/exists_remote', {
          tmdbid: media.tmdb_id,
          imdbid: media.imdb_id,
          title: media.title,
          year: media.year,
          mtype: '电视剧',
          episode_group: selectedEpisodeGroup || '',
        })
        .then(res => {
          if (remoteReqId !== existsRemoteReqSeq.current) return
          setExistsRemoteMap(unwrapExistsRemoteMap(res))
        })
        .catch(() => {
          if (remoteReqId !== existsRemoteReqSeq.current) return
          // 忽略失败，不阻断单集列表展示
        })
    }

    // 2. 按需拉取 TMDB 单集剧照/评分/简介
    fetchSeasonEpisodes(sn, false)
  }

  const syncCastArrows = () => {
    const el = castScrollerRef.current
    if (!el) return
    setCastCanLeft(el.scrollLeft > 8)
    setCastCanRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 8)
  }

  const castList = useMemo(() => (media ? buildCastList(media) : []), [media])

  useEffect(() => {
    syncCastArrows()
    window.addEventListener('resize', syncCastArrows)
    return () => window.removeEventListener('resize', syncCastArrows)
  }, [castList.length, decodedId])

  const scrollCastByPage = (dir: 'left' | 'right') => {
    const el = castScrollerRef.current
    if (!el) return
    const delta = Math.max(el.clientWidth * 0.82, 280)
    el.scrollBy({ left: dir === 'left' ? -delta : delta, behavior: 'smooth' })
  }

  if (mediaQuery.isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-[290px] w-full rounded-[14px]" />
        <div className="flex flex-col lg:flex-row gap-4">
          <Skeleton className="h-56 flex-1 rounded-[10px]" />
          <Skeleton className="h-56 w-full lg:w-[19rem] rounded-[10px]" />
        </div>
      </div>
    )
  }

  if (mediaQuery.isError) {
    return (
      <QueryErrorState
        title="加载影视详情失败"
        error={mediaQuery.error}
        onRetry={() => void mediaQuery.refetch()}
        retrying={mediaQuery.isFetching}
      />
    )
  }

  if (!media) {
    return (
      <EmptyState
        icon={<Film className="h-8 w-8" />}
        title="未找到影视详情"
        description={`未能查询到该影视条目${decodedId ? `（标识：${decodedId}）` : ''}，可能链接已失效或数据源暂未收录，请返回探索页重新搜索。`}
        action={
          <Button variant="secondary" size="sm" onClick={() => navigate('/discover')}>
            返回探索
          </Button>
        }
      />
    )
  }

  const existsItem = existsQuery.data?.item
  const existsInLibrary = Boolean(existsItem?.id)
  const rawHeroBackdrop = !backdropFailed ? resolveTmdbImageUrl(media.backdrop_path, 'original') || '' : ''
  const posterUrl = !posterFailed ? resolveTmdbImageUrl(media.poster_path, 'w500') || '' : ''
  const heroBackdrop = rawHeroBackdrop || posterUrl
  const isPosterBackdropFallback = !rawHeroBackdrop && Boolean(posterUrl)
  const hasBackdrop = Boolean(heroBackdrop)
  const score = typeof media.vote_average === 'number' && media.vote_average > 0 ? media.vote_average : null
  const runtime = media.runtime || media.episode_run_time?.[0]
  const certification = typeof media.extra?.certification === 'string' ? media.extra.certification : ''
  const tagline = media.tagline || (typeof media.extra?.tagline === 'string' ? media.extra.tagline : '')
  const genres = Array.isArray(media.genres)
    ? media.genres.map(formatGenreName).filter(Boolean)
    : []

  const crewGroups = buildCrewGroups(media)
  const seasons = activeSeasons
  const digitalRelease = !isTV ? extractEarliestMovieRelease(media, 4) : null
  const physicalRelease = !isTV ? extractEarliestMovieRelease(media, 5) : null
  const episodeGroups: EpisodeGroup[] =
    Array.isArray(groupsQuery.data) && groupsQuery.data.length > 0
      ? groupsQuery.data
      : Array.isArray(media.episode_groups) && media.episode_groups.length > 0
        ? media.episode_groups
        : Array.isArray(media.extra?.episode_groups)
          ? media.extra.episode_groups
          : []
  const activeEpisodeGroup = selectedEpisodeGroup
    ? episodeGroups.find(g => g.id === selectedEpisodeGroup)
    : undefined
  const activeSeasonCount = selectedEpisodeGroup
    ? activeSeasons.length > 0
      ? activeSeasons.length
      : activeEpisodeGroup?.group_count || 0
    : seasons.length > 0
      ? seasons.length
      : media.number_of_seasons || 0
  const activeEpisodeCount = selectedEpisodeGroup
    ? activeSeasons.length > 0
      ? activeSeasons.reduce((sum, s) => sum + s.episode_count, 0)
      : activeEpisodeGroup?.episode_count || 0
    : seasons.length > 0
      ? seasons.reduce((sum, s) => sum + s.episode_count, 0) || media.number_of_episodes || 0
      : media.number_of_episodes || 0

  const externalLinks = [
    media.tmdb_id
      ? {
          label: 'TMDB',
          href: `https://www.themoviedb.org/${isTV ? 'tv' : 'movie'}/${media.tmdb_id}`,
        }
      : null,
    media.imdb_id
      ? {
          label: 'IMDb',
          href: `https://www.imdb.com/title/${media.imdb_id}`,
        }
      : null,
    media.douban_id
      ? {
          label: '豆瓣',
          href: `https://movie.douban.com/subject/${media.douban_id}/`,
        }
      : null,
    media.tvdb_id
      ? {
          label: 'TVDB',
          href: `https://www.thetvdb.com/dereferrer/series/${media.tvdb_id}`,
        }
      : null,
    media.bangumi_id
      ? {
          label: 'Bangumi',
          href: `https://bgm.tv/subject/${media.bangumi_id}`,
        }
      : null,
    media.anilist_id
      ? {
          label: 'AniList',
          href: `https://anilist.co/anime/${media.anilist_id}`,
        }
      : null,
  ].filter(Boolean) as Array<{ label: string; href: string }>

  const facts: Array<{ label: string; value: string; badge?: string }> = [
    media.tmdb_id ? { label: 'TMDB ID', value: String(media.tmdb_id) } : null,
    media.imdb_id ? { label: 'IMDb ID', value: media.imdb_id } : null,
    media.douban_id ? { label: '豆瓣 ID', value: String(media.douban_id) } : null,
    media.tvdb_id ? { label: 'TVDB ID', value: String(media.tvdb_id) } : null,
    media.original_title && media.original_title !== media.title ? { label: '原名', value: media.original_title } : null,
    media.status ? { label: '状态', value: MEDIA_STATUS_LABELS[media.status] || media.status } : null,
    media.release_date || media.first_air_date
      ? { label: isTV ? '首播日期' : '上映日期', value: String(media.release_date || media.first_air_date) }
      : null,
    digitalRelease
      ? { label: '数字发行', value: digitalRelease.date, badge: digitalRelease.region }
      : null,
    physicalRelease
      ? { label: '实体蓝光', value: physicalRelease.date, badge: physicalRelease.region }
      : null,
    runtime ? { label: isTV ? '单集片长' : '片长', value: `${runtime} 分钟` } : null,
    certification ? { label: '内容分级', value: certification } : null,
    isTV && (activeSeasonCount > 0 || activeEpisodeCount > 0)
      ? {
          label: activeEpisodeGroup ? '组 / 集数' : '季 / 集数',
          value: `${activeSeasonCount} ${activeEpisodeGroup ? '组' : '季'}${activeEpisodeCount > 0 ? ` · ${activeEpisodeCount} 集` : ''}`,
        }
      : null,
    media.original_language
      ? { label: '原始语言', value: LANG_LABELS[media.original_language.toLowerCase()] || media.original_language.toUpperCase() }
      : null,
    media.origin_country && media.origin_country.length > 0
      ? {
          label: '国家 / 地区',
          value: media.origin_country.map(formatCountryLabel).filter(Boolean).join(' / '),
        }
      : null,
    media.category ? { label: '媒体分类', value: media.category } : null,
  ].filter(Boolean) as Array<{ label: string; value: string; badge?: string }>

  const openSubscribe = (seasonNum?: number) => {
    // 多季电视剧在 Hero 点击「管理订阅」时直接打开分季管理弹窗，方便统一勾选/退订/改洗版模式
    if (seasonNum === undefined && isTV && seasons.length > 1) {
      setSeasonDialogTarget({
        media: {
          ...media,
          type: '电视剧',
          season_info: seasons.map(s => ({
            season_number: s.season_number,
            name: s.name,
            episode_count: s.episode_count,
            air_date: s.air_date,
            overview: s.overview,
            poster_path: s.poster_path,
          })),
          episode_groups: episodeGroups,
        },
        season: undefined,
      })
      return
    }
    const matched =
      seasonNum !== undefined
        ? matchedSubscribes.find(sub => sub.season === seasonNum)
        : matchedSubscribes[0]
    if (matched) {
      setSubTarget(null)
      setEditingSub(matched)
      return
    }
    if (isTV) {
      setSeasonDialogTarget({
        media: {
          ...media,
          type: '电视剧',
          season_info: seasons.map(s => ({
            season_number: s.season_number,
            name: s.name,
            episode_count: s.episode_count,
            air_date: s.air_date,
            overview: s.overview,
            poster_path: s.poster_path,
          })),
          episode_groups: episodeGroups,
        },
        season: seasonNum,
      })
      return
    }
    setEditingSub(null)
    setSubTarget({
      ...media,
      type: '电影',
    })
  }

  const openCardSubscribe = (item: ExtendedMediaItem) => {
    const matched = findMatchingSubscribe(item, subscribesQ.data)
    if (matched) {
      setSubTarget(null)
      setEditingSub(matched)
    } else if (normalizeMediaTypeText(item.type) === '电视剧') {
      setSeasonDialogTarget({ media: { ...item, type: '电视剧' } })
    } else {
      setEditingSub(null)
      setSubTarget(item)
    }
  }

  const buildResourceSearchHref = (
    area: 'title' | 'imdbid',
    siteIds?: number[],
    ruleGroups?: string,
    seasonNum?: number,
  ) => {
    const params = new URLSearchParams()
    const targetMediaId = media.tmdb_id ? `tmdb:${media.tmdb_id}` : decodedId || media.imdb_id || ''
    if (targetMediaId) params.set('mediaid', targetMediaId)
    params.set('type', isTV ? '电视剧' : '电影')
    if (media.title) params.set('title', media.title)
    if (media.year) params.set('year', String(media.year))
    if (seasonNum !== undefined) params.set('season', String(seasonNum))
    params.set('area', area)
    if (siteIds && siteIds.length > 0) params.set('sites', siteIds.join(','))
    if (ruleGroups) params.set('rule_groups', ruleGroups)
    return `/resource?${params.toString()}`
  }

  const searchByTitle = (seasonNum?: number) => {
    setPendingSearchArea('title')
    setPendingSearchSeason(seasonNum)
    setSearchSiteDialogOpen(true)
  }

  const searchByImdb = () => {
    setPendingSearchArea('imdbid')
    setPendingSearchSeason(undefined)
    setSearchSiteDialogOpen(true)
  }

  const overviewText = media.overview?.trim() || ''
  const isLongOverview = overviewText.length > 180

  return (
    <div className="space-y-5">
      {/* 轻量返回行 */}
      <div>
        <button
          type="button"
          onClick={() => (window.history.length > 1 ? navigate(-1) : navigate('/discover'))}
          className="mp-touch-target inline-flex items-center gap-1.5 h-8 px-2 -ml-2 rounded-[8px] text-xs font-medium text-[var(--fg-secondary)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>返回</span>
        </button>
      </div>

      {/* 1. 闭合式宽银幕 Hero 舞台 */}
      <section
        className={cn(
          'relative overflow-hidden rounded-[14px] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] min-h-[17.5rem] xl:min-h-[20rem] flex items-end',
          hasBackdrop ? 'bg-[var(--media-stage-bg)] text-white' : 'bg-[var(--surface-recessed)] text-[var(--fg-primary)]',
        )}
      >
        {hasBackdrop && (
          <div className="pointer-events-none absolute inset-0 select-none overflow-hidden">
            <img
              src={heroBackdrop}
              alt=""
              loading="lazy"
              decoding="async"
              referrerPolicy="no-referrer"
              onError={() => {
                if (rawHeroBackdrop) setBackdropFailed(true)
              }}
              className={cn(
                'mp-privacy-media w-full h-full object-cover object-center',
                isPosterBackdropFallback && 'scale-110 blur-2xl opacity-40',
              )}
            />
            {/* 双方向深色压暗遮罩：底 92% + 左 88% */}
            <div
              className="absolute inset-0"
              style={{
                background:
                  'linear-gradient(180deg, rgba(10,12,18,0.18) 0%, rgba(10,12,18,0.45) 42%, rgba(10,12,18,0.92) 100%), linear-gradient(90deg, rgba(10,12,18,0.88) 0%, rgba(10,12,18,0.42) 52%, rgba(10,12,18,0.14) 100%)',
              }}
            />
          </div>
        )}

        {/* 三段式底部对齐：左 2:3 海报 + 中标题/评分/流派 + 右胶囊操作组 */}
        <div className="relative z-10 w-full p-5 xl:px-6 xl:py-[22px] flex flex-col xl:flex-row items-center xl:items-end gap-5 xl:gap-[22px]">
          {/* 左海报 */}
          <div
            className={cn(
              'w-[7.75rem] md:w-[9.5rem] xl:w-[10.5rem] aspect-[2/3] rounded-[10px] overflow-hidden shrink-0',
              hasBackdrop
                ? 'border border-white/16 [box-shadow:var(--card-hover-shadow)] bg-[var(--media-stage-bg)]'
                : 'border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] bg-[var(--bg-elevated)]',
            )}
          >
            {posterUrl ? (
              <img
                src={posterUrl}
                alt={privacyMode ? '媒体海报' : media.title || ''}
                decoding="async"
                referrerPolicy="no-referrer"
                onError={() => setPosterFailed(true)}
                className="mp-privacy-media w-full h-full object-cover"
              />
            ) : (
              <div className="w-full h-full flex items-center justify-center opacity-40">
                {isTV ? <Tv className="h-9 w-9" /> : <Film className="h-9 w-9" />}
              </div>
            )}
          </div>

          {/* 中信息区 */}
          <div className="min-w-0 flex-1 flex flex-col items-center xl:items-start text-center xl:text-left gap-2.5">
            {/* 已入库绿标与类型微标 */}
            <div className="flex flex-wrap items-center justify-center xl:justify-start gap-2">
              {existsInLibrary && (
                <span
                  className={cn(
                    'inline-flex items-center gap-1 h-[22px] px-2 rounded-full border text-[11px] font-semibold',
                    hasBackdrop
                      ? 'bg-[color-mix(in_srgb,var(--tone-emerald)_24%,var(--media-stage-bg))] border-[color-mix(in_srgb,var(--tone-emerald)_40%,transparent)] text-[color-mix(in_srgb,var(--tone-emerald)_52%,white)]'
                      : 'bg-[var(--status-ok-soft)] border-[color-mix(in_srgb,var(--status-ok)_28%,transparent)] text-[var(--status-ok)]',
                  )}
                >
                  <CheckCircle2 className="h-3.5 w-3.5" />
                  <span>
                    已入库
                    {existsItem?.server ? (
                      <>
                        {' · '}
                        <span className="mp-privacy">{existsItem.server}</span>
                      </>
                    ) : null}
                  </span>
                </span>
              )}
              <span
                className={cn(
                  'inline-flex items-center gap-1.5 h-[22px] px-2 rounded-full text-[11px] font-medium',
                  hasBackdrop ? 'bg-white/12 text-white/90' : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                )}
              >
                <span className={cn('h-1.5 w-1.5 rounded-full', isTV ? 'bg-[var(--accent-primary)]' : 'bg-[var(--status-info)]')} />
                <span>{isTV ? '电视剧' : '电影'}</span>
              </span>
              {certification && (
                <span
                  className={cn(
                    'inline-flex items-center h-[22px] px-2 rounded-full text-[11px] font-semibold tabular-nums',
                    hasBackdrop ? 'bg-white/12 text-white/85' : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                  )}
                >
                  {certification}
                </span>
              )}
            </div>

            {/* 片名 + 年份 */}
            <div className="flex flex-wrap items-baseline justify-center xl:justify-start gap-x-2.5 gap-y-1">
              <h1 className="mp-privacy text-[23px] sm:text-[27px] font-bold tracking-[-0.02em] leading-tight">
                {media.title}
              </h1>
              {media.year && (
                <span className={cn('text-[17px] font-medium tabular-nums', hasBackdrop ? 'text-white/65' : 'text-[var(--fg-muted)]')}>
                  ({media.year})
                </span>
              )}
            </div>

            {/* 星级评分 + 时长 + 流派胶囊 */}
            <div className="flex flex-wrap items-center justify-center xl:justify-start gap-2">
              {score && (
                <span
                  className={cn(
                    'inline-flex items-center gap-1 h-6 px-2.5 rounded-full border text-xs font-bold tabular-nums',
                    hasBackdrop
                      ? 'bg-[var(--media-pill-bg)] border-white/12 text-[var(--media-stage-fg)]'
                      : 'bg-[var(--tone-amber-soft)] border-[color-mix(in_srgb,var(--tone-amber)_26%,transparent)] text-[var(--tone-amber)]',
                  )}
                >
                  <Star
                    className={cn(
                      'h-3.5 w-3.5 fill-current',
                      hasBackdrop && 'text-[color-mix(in_srgb,var(--tone-amber)_68%,white)]',
                    )}
                  />
                  <span>{score.toFixed(1)}</span>
                </span>
              )}
              {runtime ? (
                <span
                  className={cn(
                    'inline-flex items-center gap-1 h-6 px-2.5 rounded-full text-[12px] tabular-nums',
                    hasBackdrop ? 'bg-black/45 border border-white/12 text-white/88' : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                  )}
                >
                  <Clock className="h-3 w-3 opacity-75" />
                  <span>{runtime} 分钟</span>
                </span>
              ) : null}
              {genres.slice(0, 5).map(g => (
                <span
                  key={g}
                  className={cn(
                    'inline-flex items-center h-6 px-2.5 rounded-full text-[12px]',
                    hasBackdrop ? 'bg-white/12 text-white/88' : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                  )}
                >
                  {g}
                </span>
              ))}
            </div>

            {/* 标语或原名 */}
            {(tagline || (media.original_title && media.original_title !== media.title)) && (
              <p
                className={cn(
                  'mp-privacy text-[13px] italic',
                  hasBackdrop ? 'text-white/70' : 'text-[var(--fg-muted)]',
                )}
              >
                {tagline || media.original_title}
              </p>
            )}
          </div>

          {/* 右操作组：搜索资源（含下拉）、订阅/已订阅、在线播放 */}
          <div className="w-full sm:w-auto grid grid-cols-2 sm:flex sm:flex-wrap items-center justify-center xl:justify-end gap-2 shrink-0">
            {/* 搜索资源（支持标题/IMDb下拉） */}
            {media.imdb_id ? (
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <button
                    type="button"
                    className={cn(
                      'mp-touch-target h-9 px-4 rounded-full text-[13px] font-medium inline-flex items-center justify-center gap-1.5 border transition-colors cursor-pointer',
                      hasBackdrop
                        ? 'bg-white/14 hover:bg-white/24 border-white/20 text-white'
                        : 'bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] border-[var(--border-hairline)] text-[var(--fg-primary)]',
                    )}
                  >
                    <Search className="h-3.5 w-3.5" />
                    <span>搜索资源</span>
                    <ChevronDown className="h-3.5 w-3.5 opacity-75" />
                  </button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem onSelect={() => searchByTitle()}>按片名搜索</DropdownMenuItem>
                  <DropdownMenuItem onSelect={searchByImdb}>按 IMDb ({media.imdb_id}) 搜索</DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            ) : (
              <button
                type="button"
                onClick={() => searchByTitle()}
                className={cn(
                  'mp-touch-target h-9 px-4 rounded-full text-[13px] font-medium inline-flex items-center justify-center gap-1.5 border transition-colors cursor-pointer',
                  hasBackdrop
                    ? 'bg-white/14 hover:bg-white/24 border-white/20 text-white'
                    : 'bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] border-[var(--border-hairline)] text-[var(--fg-primary)]',
                )}
              >
                <Search className="h-3.5 w-3.5" />
                <span>搜索资源</span>
              </button>
            )}

            {/* 订阅 / 已订阅（悬停切换为中性「管理订阅」，避免误导成直接取消订阅） */}
            <button
              type="button"
              onClick={() => openSubscribe()}
              onMouseEnter={() => setHeroSubHover(true)}
              onMouseLeave={() => setHeroSubHover(false)}
              onFocus={() => setHeroSubHover(true)}
              onBlur={() => setHeroSubHover(false)}
              title={isSubscribed ? '管理订阅设置' : '创建订阅'}
              aria-label={isSubscribed ? '已订阅，点击管理订阅' : '订阅'}
              className={cn(
                'mp-touch-target h-9 px-4 rounded-full text-[13px] font-semibold inline-flex items-center justify-center gap-1.5 border transition-colors duration-150 cursor-pointer',
                isSubscribed
                  ? heroSubHover
                    ? 'bg-[var(--accent-soft)] border-[var(--tile-selected-border)] text-[var(--accent-text)]'
                    : 'bg-[var(--status-ok-soft)] border-[color-mix(in_srgb,var(--status-ok)_42%,transparent)] text-[var(--status-ok)]'
                  : 'bg-[var(--accent-primary)] border-transparent text-[var(--accent-fg)] [box-shadow:var(--primary-btn-shadow)] hover:brightness-105',
              )}
            >
              {isSubscribed ? <Check className="h-3.5 w-3.5 stroke-[2.5]" /> : <Heart className="h-3.5 w-3.5" />}
              <span>{isSubscribed ? (heroSubHover ? '管理订阅' : '已订阅') : '订阅'}</span>
            </button>

            {/* 在线播放（已入库时展示；无图亮色背景切为高对比色调样式，隐私态隐藏本地磁盘路径） */}
            {existsInLibrary && (
              <button
                type="button"
                onClick={() => {
                  const playUrl = (existsItem?.play_url || existsItem?.url || '').trim()
                  if (playUrl) {
                    window.open(playUrl, '_blank', 'noopener')
                  } else if (privacyMode) {
                    toast.info('未配置外链播放地址，请前往系统设置检查媒体服务器访问地址')
                  } else {
                    toast.info(
                      existsItem?.path
                        ? `当前媒体服务器未配置外链播放地址，媒体库路径：${existsItem.path}`
                        : '未配置外链播放地址，请前往系统设置检查媒体服务器访问地址',
                    )
                  }
                }}
                className={cn(
                  'mp-touch-target col-span-2 sm:col-span-1 h-9 px-4 rounded-full text-[13px] font-medium inline-flex items-center justify-center gap-1.5 border transition-colors cursor-pointer',
                  hasBackdrop
                    ? 'bg-[color-mix(in_srgb,var(--accent-primary)_26%,transparent)] hover:bg-[color-mix(in_srgb,var(--accent-primary)_38%,transparent)] border-[color-mix(in_srgb,var(--accent-primary)_42%,transparent)] text-white'
                    : 'bg-[var(--accent-soft)] hover:bg-[color-mix(in_srgb,var(--accent-primary)_18%,transparent)] border-[var(--tile-selected-border)] text-[var(--accent-text)]',
                )}
              >
                <Play className="h-3.5 w-3.5 fill-current" />
                <span>在线播放</span>
              </button>
            )}
          </div>
        </div>
      </section>

      {/* 2. 主体两栏：左剧情/主创/外链 + 剧集季手风琴；右 19rem 事实信息表 */}
      <div className="flex flex-col lg:flex-row items-start gap-[18px]">
        {/* 左栏 */}
        <div className="flex-1 min-w-0 w-full space-y-4">
          {/* 剧情简介 + 主创网格 + 外链胶囊 */}
          <Well padding="none" className="p-[18px_20px] space-y-4">
            <div>
              <h2 className="text-[13.5px] font-semibold text-[var(--fg-primary)] mb-2">剧情简介</h2>
              <p
                className={cn(
                  'mp-privacy text-[13.5px] leading-[1.72] text-[var(--fg-secondary)]',
                  isLongOverview && !overviewExpanded && 'line-clamp-4 sm:line-clamp-none',
                )}
              >
                {overviewText || '暂无剧情简介。'}
              </p>
              {isLongOverview && (
                <button
                  type="button"
                  aria-expanded={overviewExpanded}
                  onClick={() => setOverviewExpanded(v => !v)}
                  className="mp-touch-target sm:hidden mt-1.5 text-xs font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
                >
                  {overviewExpanded ? '收起简介' : '展开全部'}
                </button>
              )}
            </div>

            {crewGroups.length > 0 && (
              <div className="pt-4 border-t border-[var(--mp-hairline)]">
                <div
                  className="grid gap-3.5"
                  style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(150px, 1fr))' }}
                >
                  {crewGroups.map(group => (
                    <div key={group.role} className="min-w-0">
                      <div className="text-[11px] font-medium text-[var(--fg-muted)]">{group.role}</div>
                      <div className="mt-1 flex flex-wrap gap-x-2 gap-y-0.5 text-[13px] font-medium text-[var(--fg-primary)]">
                        {group.members.map((m, idx) => {
                          const hasValidPersonId = isNavigablePersonId(m.id, m.name)
                          if (!hasValidPersonId) {
                            return (
                              <span key={`${m.name}-${idx}`} className="text-[var(--fg-primary)] mp-privacy">
                                {m.name}
                              </span>
                            )
                          }
                          return (
                            <Link
                              key={`${m.name}-${idx}`}
                              to={`/person/${encodeURIComponent(String(m.id))}?source=${encodeURIComponent(
                                media.source || 'tmdb',
                              )}`}
                              className="hover:text-[var(--accent-text)] transition-colors mp-privacy"
                            >
                              {m.name}
                            </Link>
                          )
                        })}
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {externalLinks.length > 0 && (
              <div className="pt-4 border-t border-[var(--mp-hairline)] flex flex-wrap items-center gap-2">
                {externalLinks.map(link => (
                  <a
                    key={link.label}
                    href={link.href}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="mp-tile mp-touch-target h-7 px-2.5 inline-flex items-center gap-1 text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]"
                  >
                    <span>{link.label}</span>
                    <ExternalLink className="h-3 w-3 opacity-65" />
                  </a>
                ))}
              </div>
            )}
          </Well>

          {/* 电视剧多剧集组与季手风琴 */}
          {isTV && (episodeGroups.length > 0 || seasons.length > 0) && (
            <div className="space-y-3">
              {/* 剧集组横向轨道 */}
              {episodeGroups.length > 0 && (
                <div className="space-y-2">
                  <div className="flex items-center gap-1.5 text-[13px] font-semibold text-[var(--fg-primary)]">
                    <Layers className="h-4 w-4 text-[var(--accent-text)]" />
                    <span>剧集组</span>
                  </div>
                  <div className="flex gap-2.5 overflow-x-auto mp-no-scrollbar pb-1">
                    <button
                      type="button"
                      onClick={() => handleSelectEpisodeGroup('')}
                      className={cn(
                        'mp-tile w-[12rem] shrink-0 p-3 text-left cursor-pointer',
                        selectedEpisodeGroup === '' && 'is-selected',
                      )}
                    >
                      <div className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">默认播出季</div>
                      <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums">
                        {defaultSeasons.length} 季 · {defaultSeasons.reduce((a, s) => a + s.episode_count, 0)} 集
                      </div>
                    </button>
                    {episodeGroups.map(grp => (
                      <button
                        key={grp.id}
                        type="button"
                        onClick={() => handleSelectEpisodeGroup(grp.id)}
                        className={cn(
                          'mp-tile w-[12rem] shrink-0 p-3 text-left cursor-pointer',
                          selectedEpisodeGroup === grp.id && 'is-selected',
                        )}
                      >
                        <div className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">{grp.name}</div>
                        <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums">
                          {grp.group_count} 组 · {grp.episode_count} 集
                        </div>
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {/* 季手风琴列表 */}
              {groupSeasonsLoading ? (
                <div className="space-y-2">
                  {Array.from({ length: 3 }).map((_, idx) => (
                    <Skeleton key={idx} className="h-14 w-full rounded-[10px]" />
                  ))}
                </div>
              ) : seasons.length > 0 ? (
                <div className="space-y-2">
                  <div className="flex items-center justify-between">
                    <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">分季列表</h2>
                    <span className="text-xs text-[var(--fg-muted)] tabular-nums">共 {seasons.length} 季</span>
                  </div>
                  <div className="space-y-2">
                    {seasons.map(season => {
                      const isOpen = openSeason === season.season_number
                      const seasonSub = subscribedSeasonSet.has(season.season_number)
                      const epLoading = Boolean(seasonEpisodesLoading[season.season_number])
                      const loadedEpisodes = seasonEpisodesMap[season.season_number]
                      const displayEpisodes: TmdbEpisodeDetail[] =
                        loadedEpisodes && loadedEpisodes.length > 0
                          ? loadedEpisodes
                          : season.episodes.length > 0
                            ? season.episodes
                            : Array.from({ length: season.episode_count }, (_, i) => ({ episode_number: i + 1 }))
                      const existsEpSet = new Set(existsRemoteMap[season.season_number] || [])

                      // 分季入库状态徽章（已入库 / 缺 N 集 / 未入库）
                      const seasonStatusBadge = (() => {
                        if (!notExistsReady) return null
                        const miss = notExistsMap[season.season_number]
                        if (!miss) return { label: '已入库', tone: 'ok' as const, title: '本季已完整入库' }
                        const missCount = Array.isArray(miss.episodes) ? miss.episodes.length : 0
                        const total = miss.total_episode || season.episode_count || 0
                        if (missCount === 0 || (total > 0 && missCount >= total)) {
                          return { label: '未入库', tone: 'err' as const, title: '本季尚未入库' }
                        }
                        return {
                          label: `缺 ${missCount} 集`,
                          tone: 'warn' as const,
                          title: `缺失：${formatMissingEpisodeBrief(miss.episodes)}`,
                        }
                      })()

                      return (
                        <div
                          key={season.season_number}
                          className="rounded-[10px] bg-[var(--surface-recessed)] border border-[var(--border-subtle)] overflow-hidden"
                        >
                          <div className="px-4 py-3 flex items-center justify-between gap-3">
                            <button
                              type="button"
                              aria-expanded={isOpen}
                              onClick={() => handleToggleSeason(season)}
                              className="flex-1 min-w-0 flex items-center gap-2.5 text-left cursor-pointer flex-wrap sm:flex-nowrap"
                            >
                              {isOpen ? (
                                <ChevronDown className="h-4 w-4 text-[var(--fg-muted)] shrink-0" />
                              ) : (
                                <ChevronRight className="h-4 w-4 text-[var(--fg-muted)] shrink-0" />
                              )}
                              <span className="text-xs font-semibold tabular-nums text-[var(--accent-text)] shrink-0">
                                S{String(season.season_number).padStart(2, '0')}
                              </span>
                              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate mp-privacy">
                                {season.name}
                              </span>
                              <Badge tone="neutral">{season.episode_count} 集</Badge>
                              {seasonStatusBadge && (
                                <span title={seasonStatusBadge.title}>
                                  <Badge tone={seasonStatusBadge.tone}>{seasonStatusBadge.label}</Badge>
                                </span>
                              )}
                              {season.air_date && (
                                <span className="hidden sm:inline text-xs text-[var(--fg-muted)] tabular-nums">
                                  {season.air_date}
                                </span>
                              )}
                            </button>

                            <div className="flex items-center gap-1.5 shrink-0">
                              <button
                                type="button"
                                onClick={() => searchByTitle(season.season_number)}
                                title={`搜索 ${season.name} 资源`}
                                aria-label={`搜索 ${season.name} 资源`}
                                className="mp-touch-target h-7 px-2 rounded-[7px] inline-flex items-center gap-1 text-xs font-medium bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                              >
                                <Search className="h-3.5 w-3.5" />
                                <span className="hidden sm:inline">搜种</span>
                              </button>
                              <button
                                type="button"
                                onClick={() => openSubscribe(season.season_number)}
                                title={seasonSub ? '编辑本季订阅' : '订阅本季'}
                                className={cn(
                                  'mp-touch-target h-7 px-2.5 rounded-[7px] inline-flex items-center gap-1 text-xs font-medium border border-transparent transition-colors cursor-pointer',
                                  seasonSub
                                    ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] hover:bg-[color-mix(in_srgb,var(--status-ok)_22%,transparent)]'
                                    : 'bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-primary)]',
                                )}
                              >
                                {seasonSub ? (
                                  <Check className="h-3.5 w-3.5 stroke-[2.5]" />
                                ) : (
                                  <Heart className="h-3.5 w-3.5" />
                                )}
                                <span>{seasonSub ? '已订阅' : '订阅'}</span>
                              </button>
                            </div>
                          </div>

                          {/* 展开单季逐集视图 */}
                          {isOpen && (
                            <div className="border-t border-[var(--mp-hairline)] px-4 py-3 space-y-2.5">
                              {season.overview && (
                                <p className="text-xs leading-5 text-[var(--fg-secondary)] mp-privacy">{season.overview}</p>
                              )}
                              {epLoading ? (
                                <div className="flex items-center gap-2 py-4 text-xs text-[var(--fg-muted)]">
                                  <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-text)]" />
                                  <span>正在加载单集详情...</span>
                                </div>
                              ) : seasonEpisodesError[season.season_number] ? (
                                <div className="rounded-lg bg-[var(--bg-surface)] border border-[var(--border-hairline)] px-3 py-2.5 flex items-center justify-between gap-3 text-xs">
                                  <span className="inline-flex items-center gap-1.5 text-[var(--status-err)] min-w-0">
                                    <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                                    <span className="truncate">{seasonEpisodesError[season.season_number]}</span>
                                  </span>
                                  <Button
                                    size="xs"
                                    variant="secondary"
                                    onClick={() => fetchSeasonEpisodes(season.season_number, true)}
                                    className="mp-touch-target shrink-0"
                                  >
                                    <RefreshCw className="h-3 w-3" />
                                    重试
                                  </Button>
                                </div>
                              ) : displayEpisodes.some(ep => ep.still_path || ep.name || ep.overview || ep.air_date) ? (
                                <div className="divide-y divide-[var(--mp-hairline)]">
                                  {displayEpisodes.map(ep => {
                                    const epExists = existsEpSet.has(ep.episode_number)
                                    return (
                                      <div
                                        key={ep.episode_number}
                                        className="py-3 first:pt-0 last:pb-0 flex flex-col sm:flex-row items-start justify-between gap-3"
                                      >
                                        <div className="min-w-0 flex-1 space-y-1">
                                          <div className="flex items-center gap-2 flex-wrap">
                                            <span className="text-xs font-semibold tabular-nums text-[var(--accent-text)]">
                                              E{String(ep.episode_number).padStart(2, '0')}
                                            </span>
                                            <span className="text-[13px] font-semibold text-[var(--fg-primary)] mp-privacy">
                                              {ep.name || `第 ${ep.episode_number} 集`}
                                            </span>
                                            {epExists && (
                                              <Badge tone="ok" className="inline-flex items-center gap-1">
                                                <CheckCircle2 className="h-3 w-3" />
                                                已入库
                                              </Badge>
                                            )}
                                            {ep.air_date && <Badge tone="neutral">{ep.air_date}</Badge>}
                                            {typeof ep.vote_average === 'number' && ep.vote_average > 0 && (
                                              <span className="inline-flex items-center gap-0.5 text-[11px] text-[var(--tone-amber)] tabular-nums">
                                                <Star className="h-3 w-3 fill-current" />
                                                {ep.vote_average.toFixed(1)}
                                              </span>
                                            )}
                                            {typeof ep.runtime === 'number' && ep.runtime > 0 && (
                                              <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                                                {ep.runtime} 分钟
                                              </span>
                                            )}
                                          </div>
                                          {ep.overview && (
                                            <p className="text-xs leading-5 text-[var(--fg-secondary)] line-clamp-2 mp-privacy">
                                              {ep.overview}
                                            </p>
                                          )}
                                        </div>
                                        {ep.still_path && (
                                          <img
                                            src={ep.still_path}
                                            alt={privacyMode ? `第 ${ep.episode_number} 集剧照` : ep.name || `E${ep.episode_number}`}
                                            loading="lazy"
                                            referrerPolicy="no-referrer"
                                            className="mp-privacy-media w-full sm:w-[176px] aspect-video rounded-[8px] object-cover bg-[var(--bg-elevated)] shrink-0 border border-[var(--border-hairline)]"
                                          />
                                        )}
                                      </div>
                                    )
                                  })}
                                </div>
                              ) : (
                                <div className="flex flex-wrap gap-1.5">
                                  {displayEpisodes.map(ep => {
                                    const epExists = existsEpSet.has(ep.episode_number)
                                    return (
                                      <span
                                        key={ep.episode_number}
                                        className={cn(
                                          'h-7 min-w-[48px] px-2 rounded-[6px] text-xs tabular-nums inline-flex items-center justify-center gap-1',
                                          epExists
                                            ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] font-semibold'
                                            : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                                        )}
                                      >
                                        {epExists && <CheckCircle2 className="h-3 w-3" />}
                                        E{String(ep.episode_number).padStart(2, '0')}
                                      </span>
                                    )
                                  })}
                                </div>
                              )}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                </div>
              ) : null}
            </div>
          )}
        </div>

        {/* 右栏：19rem 事实信息表 (.mp-well) */}
        <aside className="w-full lg:w-[19rem] shrink-0">
          <Well padding="none" className="overflow-hidden">
            <div className="px-3.5 py-2.5 border-b border-[var(--mp-hairline)] text-[13px] font-semibold text-[var(--fg-primary)]">
              详细信息
            </div>
            <dl className="divide-y divide-[var(--mp-hairline)]">
              {facts.map(row => (
                <div key={row.label} className="px-3.5 py-2 flex items-start justify-between gap-3">
                  <dt className="text-[12px] text-[var(--fg-muted)] shrink-0 inline-flex items-center gap-1">
                    {row.label === '实体蓝光' && <Disc className="h-3 w-3 text-[var(--accent-text)]" />}
                    <span>{row.label}</span>
                  </dt>
                  <dd className="text-[13px] font-medium text-[var(--fg-primary)] text-right break-all tabular-nums inline-flex items-center justify-end gap-1.5">
                    {row.badge && (
                      <span className="px-1.5 h-[18px] rounded-[4px] bg-[var(--tile-bg)] text-[11px] font-semibold tabular-nums text-[var(--fg-secondary)] inline-flex items-center">
                        {row.badge}
                      </span>
                    )}
                    <span className={cn(row.label === '原名' && 'mp-privacy')}>{row.value}</span>
                  </dd>
                </div>
              ))}
            </dl>
          </Well>
        </aside>
      </div>

      {/* 3. 演职员横滑轨道（2:3 肖像卡 + 姓名/角色 + 桌面端悬停翻页箭 + 头像破图兜底） */}
      {castList.length > 0 && (
        <section className="space-y-2.5">
          <div className="flex items-center justify-between">
            <h2 className="text-[16px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)]">演职员</h2>
            <span className="text-xs text-[var(--fg-muted)] tabular-nums">{castList.length} 人</span>
          </div>
          <div className="group/cast relative -mx-3">
            {castCanLeft && (
              <button
                type="button"
                onClick={() => scrollCastByPage('left')}
                aria-label="向左滚动演职员"
                className="hidden md:inline-flex items-center justify-center absolute left-2 top-1/2 -translate-y-1/2 z-10 h-10 w-10 rounded-full bg-[var(--media-pill-bg)] border border-white/16 text-[var(--media-stage-fg)] opacity-0 group-hover/cast:opacity-100 focus-visible:opacity-100 hover:bg-[var(--media-pill-hover-bg)] transition-opacity cursor-pointer"
              >
                <ChevronLeft className="h-5 w-5" />
              </button>
            )}
            <div
              ref={castScrollerRef}
              onScroll={syncCastArrows}
              className="flex gap-3 sm:gap-4 overflow-x-auto mp-no-scrollbar px-3 pb-2 snap-x"
            >
              {castList.slice(0, 20).map((person, idx) => {
                const avatarKey = `${person.id ?? person.name}-${idx}`
                const hasValidPersonId = isNavigablePersonId(person.id, person.name)
                const showAvatar = Boolean(person.profile_path && !failedCastAvatars[avatarKey])
                const subText = person.character || formatDepartmentLabel(person.known_for_department)
                const cardContent = (
                  <>
                    <div className="aspect-[2/3] w-full rounded-[10px] overflow-hidden bg-[var(--surface-recessed)] border border-[var(--border-hairline)] group-hover:border-[var(--border-strong)] transition-all flex items-center justify-center">
                      {showAvatar ? (
                        <img
                          src={person.profile_path}
                          alt={privacyMode ? '演职员头像' : person.name || ''}
                          loading="lazy"
                          referrerPolicy="no-referrer"
                          onError={() => setFailedCastAvatars(prev => ({ ...prev, [avatarKey]: true }))}
                          className="mp-privacy-media w-full h-full object-cover transition-transform duration-300 group-hover:scale-[1.03]"
                        />
                      ) : (
                        <div className="flex flex-col items-center gap-1 text-[var(--fg-muted)]">
                          <User className="h-7 w-7 opacity-50" />
                          <span className="text-xs font-semibold mp-privacy">{(person.name || '?').slice(0, 2)}</span>
                        </div>
                      )}
                    </div>
                    <div className="mt-2 text-center px-1">
                      <div
                        title={privacyMode ? undefined : person.name}
                        className="mp-privacy text-[13.5px] font-semibold text-[var(--fg-primary)] truncate group-hover:text-[var(--accent-text)] transition-colors"
                      >
                        {person.name}
                      </div>
                      {subText && (
                        <div
                          title={privacyMode ? undefined : subText}
                          className="mp-privacy mt-0.5 text-[11px] text-[var(--fg-muted)] truncate"
                        >
                          {subText}
                        </div>
                      )}
                    </div>
                  </>
                )
                if (!hasValidPersonId) {
                  return (
                    <div
                      key={avatarKey}
                      className="w-[124px] sm:w-[136px] shrink-0 snap-start flex flex-col"
                    >
                      {cardContent}
                    </div>
                  )
                }
                return (
                  <Link
                    key={avatarKey}
                    to={`/person/${encodeURIComponent(String(person.id))}?source=${encodeURIComponent(
                      person.source || media.source || 'tmdb',
                    )}`}
                    className="group w-[124px] sm:w-[136px] shrink-0 snap-start flex flex-col"
                  >
                    {cardContent}
                  </Link>
                )
              })}
            </div>
            {castCanRight && (
              <button
                type="button"
                onClick={() => scrollCastByPage('right')}
                aria-label="向右滚动演职员"
                className="hidden md:inline-flex items-center justify-center absolute right-2 top-1/2 -translate-y-1/2 z-10 h-10 w-10 rounded-full bg-[var(--media-pill-bg)] border border-white/16 text-[var(--media-stage-fg)] opacity-0 group-hover/cast:opacity-100 focus-visible:opacity-100 hover:bg-[var(--media-pill-hover-bg)] transition-opacity cursor-pointer"
              >
                <ChevronRight className="h-5 w-5" />
              </button>
            )}
          </div>
        </section>
      )}

      {/* 4. 相关推荐 & 相似影视横滑轨道（详情内嵌优先，其次调用真实 TMDB recommend / similar 接口） */}
      {recommendationItems.length > 0 && (
        <MediaRail
          title="相关推荐"
          items={recommendationItems.slice(0, 20)}
          fallbackSource={media.source || 'tmdb'}
          fallbackType={isTV ? '电视剧' : '电影'}
          subscribedKeys={subscribedKeys}
          onSubscribe={openCardSubscribe}
        />
      )}

      {similarItems.length > 0 && (
        <MediaRail
          title="相似影视"
          items={similarItems.slice(0, 20)}
          fallbackSource={media.source || 'tmdb'}
          fallbackType={isTV ? '电视剧' : '电影'}
          subscribedKeys={subscribedKeys}
          onSubscribe={openCardSubscribe}
        />
      )}

      {/* 选站搜索弹窗 */}
      {searchSiteDialogOpen && (
        <SearchSiteDialog
          open={searchSiteDialogOpen}
          onOpenChange={open => {
            setSearchSiteDialogOpen(open)
            if (!open) setPendingSearchSeason(undefined)
          }}
          initialSiteIds={loadStoredSearchSelection()?.sites}
          initialRuleGroups={loadStoredSearchSelection()?.ruleGroups}
          title={
            pendingSearchSeason !== undefined
              ? `搜索「${media.title}」S${String(pendingSearchSeason).padStart(2, '0')}`
              : `搜索「${media.title}」`
          }
          onConfirm={(siteIds, ruleGroups) => {
            navigate(buildResourceSearchHref(pendingSearchArea, siteIds, ruleGroups, pendingSearchSeason))
          }}
        />
      )}

      {/* 电视剧分季多选订阅弹窗 */}
      {seasonDialogTarget && (
        <SubscribeSeasonDialog
          open={Boolean(seasonDialogTarget)}
          onOpenChange={open => {
            if (!open) setSeasonDialogTarget(null)
          }}
          media={seasonDialogTarget.media}
          initialSeason={seasonDialogTarget.season}
          initialEpisodeGroup={selectedEpisodeGroup}
          subscribes={subscribesQ.data}
        />
      )}

      {/* 订阅 / 编辑已有订阅弹窗 */}
      <SubscribeFormDialog
        open={Boolean(subTarget || editingSub)}
        onOpenChange={open => {
          if (!open) {
            setSubTarget(null)
            setEditingSub(null)
          }
        }}
        subscribe={editingSub}
        media={editingSub ? undefined : subTarget || undefined}
      />
    </div>
  )
}
