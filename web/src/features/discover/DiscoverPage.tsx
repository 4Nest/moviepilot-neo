import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Calendar,
  CalendarCheck2,
  CalendarClock,
  ChevronDown,
  Film,
  Filter,
  RefreshCw,
  RotateCcw,
  X,
} from 'lucide-react'
import {
  Button,
  EmptyState,
  HeaderTab,
  InfiniteScrollSentinel,
  NumberInput,
  ProgressiveGrid,
  QueryErrorState,
  Skeleton,
  Slider,
  cn,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { SubscribeItem } from '@/lib/api/types'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import {
  type ExtendedMediaItem,
  MediaCard,
  buildSubscribedMediaKeySet,
  findMatchingSubscribe,
  isMediaInSubscribedSet,
  normalizeMediaTypeText,
  resolveMediaRouteId,
} from './MediaCard'
import { SubscribeSeasonDialog } from './SubscribeSeasonDialog'

type DiscoverSourceKey = 'tmdb' | 'douban' | 'bangumi' | 'anilist'
type BangumiMode = 'index' | 'calendar'

const CURRENT_YEAR = new Date().getFullYear()
const TODAY_WEEKDAY = new Date().getDay() || 7

function formatTodayDateStr(): string {
  const d = new Date()
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

const DISCOVER_SOURCE_TABS: Array<{ value: DiscoverSourceKey; label: string }> = [
  { value: 'tmdb', label: 'TheMovieDb' },
  { value: 'douban', label: '豆瓣' },
  { value: 'bangumi', label: 'Bangumi' },
  { value: 'anilist', label: 'AniList' },
]

/* ==================== TMDB 筛选项 ==================== */
const TMDB_MOVIE_SORT_FIELDS = [
  { value: 'popularity', label: '热度' },
  { value: 'primary_release_date', label: '首映时间' },
  { value: 'vote_average', label: '评分' },
]

const TMDB_TV_SORT_FIELDS = [
  { value: 'popularity', label: '热度' },
  { value: 'first_air_date', label: '首播时间' },
  { value: 'vote_average', label: '评分' },
]

const TMDB_MOVIE_GENRE_OPTIONS = [
  { value: '', label: '全部' },
  { value: '28', label: '动作' },
  { value: '12', label: '冒险' },
  { value: '16', label: '动画' },
  { value: '35', label: '喜剧' },
  { value: '80', label: '犯罪' },
  { value: '99', label: '纪录片' },
  { value: '18', label: '剧情' },
  { value: '10751', label: '家庭' },
  { value: '14', label: '奇幻' },
  { value: '36', label: '历史' },
  { value: '27', label: '恐怖' },
  { value: '10402', label: '音乐' },
  { value: '9648', label: '悬疑' },
  { value: '10749', label: '爱情' },
  { value: '878', label: '科幻' },
  { value: '10770', label: '电视电影' },
  { value: '53', label: '惊悚' },
  { value: '10752', label: '战争' },
  { value: '37', label: '西部' },
]

const TMDB_TV_GENRE_OPTIONS = [
  { value: '', label: '全部' },
  { value: '10759', label: '动作冒险' },
  { value: '16', label: '动画' },
  { value: '35', label: '喜剧' },
  { value: '80', label: '犯罪' },
  { value: '99', label: '纪录' },
  { value: '18', label: '剧情' },
  { value: '10751', label: '家庭' },
  { value: '10762', label: '儿童' },
  { value: '9648', label: '悬疑' },
  { value: '10763', label: '新闻' },
  { value: '10764', label: '真人秀' },
  { value: '10765', label: '科幻奇幻' },
  { value: '10766', label: '肥皂剧' },
  { value: '10767', label: '脱口秀' },
  { value: '10768', label: '战争政治' },
  { value: '37', label: '西部' },
]

const TMDB_TV_NETWORK_OPTIONS = [
  { value: '', label: '全部' },
  { value: '213', label: 'Netflix' },
  { value: '2739', label: 'Disney+' },
  { value: '2552', label: 'Apple TV+' },
  { value: '49|3186', label: 'HBO / Max' },
  { value: '1024', label: 'Prime Video' },
  { value: '453', label: 'Hulu' },
  { value: '2007', label: '腾讯视频' },
  { value: '1330', label: '爱奇艺' },
  { value: '1419', label: '优酷' },
  { value: '1631', label: '芒果TV' },
  { value: '1605', label: 'Bilibili' },
  { value: '1366', label: 'CCTV' },
]

const YEAR_DECADE_RANGES: Record<string, { gte: string; lte: string }> = {
  '2020s': { gte: '2020-01-01', lte: '2029-12-31' },
  '2010s': { gte: '2010-01-01', lte: '2019-12-31' },
  '2000s': { gte: '2000-01-01', lte: '2009-12-31' },
  '1990s': { gte: '1990-01-01', lte: '1999-12-31' },
}

const TMDB_YEAR_OPTIONS = [
  { value: '', label: '全部' },
  ...Array.from({ length: 10 }, (_, i) => {
    const y = String(CURRENT_YEAR - i)
    return { value: y, label: y }
  }),
  { value: '2020s', label: '2020s' },
  { value: '2010s', label: '2010s' },
  { value: '2000s', label: '2000s' },
  { value: '1990s', label: '1990s' },
]

const TMDB_LANGUAGE_OPTIONS = [
  { value: '', label: '全部' },
  { value: 'zh', label: '华语' },
  { value: 'en', label: '英语' },
  { value: 'ja', label: '日语' },
  { value: 'ko', label: '韩语' },
  { value: 'fr', label: '法语' },
  { value: 'de', label: '德语' },
  { value: 'es', label: '西语' },
  { value: 'it', label: '意语' },
  { value: 'ru', label: '俄语' },
  { value: 'th', label: '泰语' },
]

/* ==================== 豆瓣 6 维筛选项 ==================== */
const DOUBAN_SORT_OPTIONS = [
  { value: 'U', label: '综合排序' },
  { value: 'T', label: '近期热度' },
  { value: 'S', label: '高分优先' },
  { value: 'R', label: '近期上映' },
]

const DOUBAN_GENRE_OPTIONS = [
  { value: '', label: '全部' },
  ...['喜剧', '爱情', '动作', '科幻', '动画', '悬疑', '犯罪', '惊悚', '冒险', '音乐', '历史', '奇幻', '恐怖', '战争', '传记', '歌舞', '武侠', '灾难', '西部', '纪录片', '短片'].map(
    v => ({ value: v, label: v }),
  ),
]

const DOUBAN_ZONE_OPTIONS = [
  { value: '', label: '全部' },
  ...['华语', '欧美', '韩国', '日本', '中国大陆', '美国', '中国香港', '中国台湾', '英国', '法国', '德国', '意大利', '西班牙', '印度', '泰国', '俄罗斯'].map(
    v => ({ value: v, label: v }),
  ),
]

const DOUBAN_YEAR_OPTIONS = [
  { value: '', label: '全部' },
  ...Array.from({ length: 6 }, (_, i) => {
    const y = String(CURRENT_YEAR - i)
    return { value: y, label: y }
  }),
  { value: '2020年代', label: '2020年代' },
  { value: '2010年代', label: '2010年代' },
  { value: '2000年代', label: '2000年代' },
  { value: '90年代', label: '90年代' },
  { value: '80年代', label: '80年代' },
  { value: '70年代', label: '70年代' },
  { value: '60年代', label: '60年代' },
]

/* ==================== Bangumi 双模筛选项 ==================== */
const BANGUMI_CAT_OPTIONS = [
  { value: '', label: '全部' },
  { value: '1', label: 'TV' },
  { value: '2', label: 'OVA' },
  { value: '3', label: '剧场版' },
  { value: '5', label: 'WEB' },
  { value: '0', label: '其他' },
]

const BANGUMI_SORT_OPTIONS = [
  { value: 'rank', label: '排名' },
  { value: 'date', label: '日期' },
]

const BANGUMI_YEAR_OPTIONS = [
  { value: '', label: '全部' },
  ...Array.from({ length: 10 }, (_, i) => {
    const y = String(CURRENT_YEAR - i)
    return { value: y, label: y }
  }),
]

const BANGUMI_WEEKDAY_OPTIONS = [
  { value: 0, label: '全部' },
  { value: 1, label: '周一' },
  { value: 2, label: '周二' },
  { value: 3, label: '周三' },
  { value: 4, label: '周四' },
  { value: 5, label: '周五' },
  { value: 6, label: '周六' },
  { value: 7, label: '周日' },
]

/* ==================== AniList 7 维筛选项 ==================== */
const ANILIST_SORT_OPTIONS = [
  { value: 'POPULARITY_DESC', label: '人气优先' },
  { value: 'TRENDING_DESC', label: '趋势优先' },
  { value: 'SCORE_DESC', label: '评分优先' },
  { value: 'START_DATE_DESC', label: '最新开播' },
]

const ANILIST_FORMAT_OPTIONS = [
  { value: '', label: '全部' },
  { value: 'TV', label: 'TV' },
  { value: 'TV_SHORT', label: '短番' },
  { value: 'MOVIE', label: '剧场版' },
  { value: 'OVA', label: 'OVA' },
  { value: 'ONA', label: 'ONA' },
  { value: 'SPECIAL', label: '特别篇' },
  { value: 'MUSIC', label: '音乐' },
]

const ANILIST_GENRE_OPTIONS = [
  { value: '', label: '全部' },
  { value: 'Action', label: '动作' },
  { value: 'Adventure', label: '冒险' },
  { value: 'Comedy', label: '喜剧' },
  { value: 'Drama', label: '剧情' },
  { value: 'Fantasy', label: '奇幻' },
  { value: 'Horror', label: '恐怖' },
  { value: 'Mahou Shoujo', label: '魔法少女' },
  { value: 'Mecha', label: '机战' },
  { value: 'Music', label: '音乐' },
  { value: 'Mystery', label: '悬疑' },
  { value: 'Psychological', label: '心理' },
  { value: 'Romance', label: '恋爱' },
  { value: 'Sci-Fi', label: '科幻' },
  { value: 'Slice of Life', label: '日常' },
  { value: 'Sports', label: '运动' },
  { value: 'Supernatural', label: '超自然' },
  { value: 'Thriller', label: '惊悚' },
]

const ANILIST_SEASON_OPTIONS = [
  { value: '', label: '全部' },
  { value: 'WINTER', label: '冬季' },
  { value: 'SPRING', label: '春季' },
  { value: 'SUMMER', label: '夏季' },
  { value: 'FALL', label: '秋季' },
]

const ANILIST_YEAR_OPTIONS = [
  { value: '', label: '全部' },
  ...Array.from({ length: 15 }, (_, i) => {
    const y = String(CURRENT_YEAR - i)
    return { value: y, label: y }
  }),
]

const ANILIST_STATUS_OPTIONS = [
  { value: '', label: '全部' },
  { value: 'RELEASING', label: '连载中' },
  { value: 'FINISHED', label: '已完结' },
  { value: 'NOT_YET_RELEASED', label: '未播出' },
]

const ANILIST_COUNTRY_OPTIONS = [
  { value: '', label: '全部' },
  { value: 'JP', label: '日本' },
  { value: 'CN', label: '中国' },
  { value: 'KR', label: '韩国' },
  { value: 'TW', label: '中国台湾' },
]

function FilterChip({
  active,
  label,
  badge,
  onClick,
}: {
  active: boolean
  label: string
  badge?: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={cn(
        'mp-touch-target h-[26px] px-2.5 rounded-[6px] border text-xs whitespace-nowrap shrink-0 inline-flex items-center gap-1 transition-colors duration-150 cursor-pointer',
        active
          ? 'border-[var(--tile-selected-border)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
          : 'border-[var(--border-hairline)] bg-transparent text-[var(--fg-secondary)] hover:border-[var(--border-strong)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] font-normal',
      )}
    >
      <span>{label}</span>
      {badge && (
        <span className="h-[16px] px-1 rounded-[4px] bg-[var(--accent-primary)]/18 text-[var(--accent-text)] text-[11px] font-semibold leading-none inline-flex items-center">
          {badge}
        </span>
      )}
    </button>
  )
}

function FilterRow({
  label,
  children,
  trailing,
  wrap = true,
  scrollOnMobile = true,
}: {
  label: string
  children: React.ReactNode
  trailing?: React.ReactNode
  wrap?: boolean
  scrollOnMobile?: boolean
}) {
  return (
    <div className="flex items-start gap-2.5 min-h-[28px] flex-wrap sm:flex-nowrap">
      <span className="w-[44px] shrink-0 text-[12px] font-medium text-[var(--fg-muted)] h-[30px] inline-flex items-center">
        {label}
      </span>
      <div className="relative flex-1 min-w-0">
        <div
          className={cn(
            'flex items-center gap-1 py-0.5',
            !wrap
              ? 'flex-nowrap overflow-x-auto mp-no-scrollbar pr-6'
              : scrollOnMobile
                ? 'flex-nowrap overflow-x-auto sm:flex-wrap sm:overflow-visible mp-no-scrollbar pr-6 sm:pr-0'
                : 'flex-wrap',
          )}
        >
          {children}
        </div>
        {(!wrap || scrollOnMobile) && (
          <div
            aria-hidden="true"
            className={cn(
              'pointer-events-none absolute right-0 top-0 bottom-0 w-7 bg-gradient-to-l from-[var(--bg-canvas)] to-transparent',
              wrap && 'sm:hidden',
            )}
          />
        )}
      </div>
      {trailing && <div className="flex items-center gap-1.5 shrink-0 min-h-[30px]">{trailing}</div>}
    </div>
  )
}

/** 筛选面板：行间距 5px；折叠容器自带顶部间距，收起时不留空白 */
const FILTER_PANEL_CLASS = 'mp-anim-tab-in [&>*+*:not([data-filter-collapse])]:mt-[5px]'

/** 高度过渡折叠容器：grid-rows 0fr↔1fr，内容始终挂载，避免展开/收起时页面跳动 */
function FilterCollapse({ open, id, children }: { open: boolean; id?: string; children: React.ReactNode }) {
  return (
    <div
      id={id}
      data-filter-collapse=""
      aria-hidden={!open}
      inert={!open}
      className={cn(
        'grid transition-[grid-template-rows,opacity] duration-200 ease-linear motion-reduce:transition-none',
        open ? 'grid-rows-[1fr] opacity-100' : 'grid-rows-[0fr] opacity-0',
      )}
    >
      <div className="min-h-0 overflow-hidden">
        <div className="space-y-[5px] pt-[5px]">{children}</div>
      </div>
    </div>
  )
}

type ActiveFilterPill = { key: string; label: string; onRemove: () => void }

function optionLabel(options: Array<{ value: string | number; label: string }>, value: string | number): string {
  return options.find(o => o.value === value)?.label ?? String(value)
}

/** 收起态的已激活筛选摘要：逐个 × 移除 */
function ActiveFilterSummary({ pills }: { pills: ActiveFilterPill[] }) {
  return (
    <div className="flex items-start gap-2.5 min-h-[28px] flex-wrap sm:flex-nowrap">
      <span className="w-[44px] shrink-0 text-[12px] font-medium text-[var(--fg-muted)] h-[30px] inline-flex items-center">
        已选
      </span>
      <div className="flex-1 min-w-0 flex items-center gap-1 py-0.5 flex-wrap">
        {pills.map(p => (
          <span
            key={p.key}
            className="h-[26px] pl-2.5 pr-1 rounded-[6px] border border-[var(--tile-selected-border)] bg-[var(--accent-soft)] text-[var(--accent-text)] text-xs font-medium whitespace-nowrap inline-flex items-center gap-1"
          >
            <span>{p.label}</span>
            <button
              type="button"
              onClick={p.onRemove}
              aria-label={`移除筛选：${p.label}`}
              className="h-6 w-6 mp-touch-target rounded-[4px] inline-flex items-center justify-center hover:bg-[var(--accent-primary)]/18 transition-colors duration-150 cursor-pointer"
            >
              <X className="h-3 w-3" />
            </button>
          </span>
        ))}
      </div>
    </div>
  )
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `discover.vue` + 4 大源筛选视图：
 * TMDB（含流媒体平台/包含未上映/剔除短剧/最低评分数）、豆瓣 6 维、Bangumi 双模（索引+每日放送）、AniList 7 维 + 触底无限加载。
 */
export default function DiscoverPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const initSource = (searchParams.get('source') || 'tmdb') as DiscoverSourceKey
  const initType = searchParams.get('type') === 'tv' ? 'tv' : 'movie'
  const initScore = Number(searchParams.get('score') || 0)
  const initVotes = Number(searchParams.get('votes') || 0)
  const initBgmDayRaw = searchParams.get('bgm_day')
  const initBgmDay = initBgmDayRaw !== null && Number.isFinite(Number(initBgmDayRaw)) ? Number(initBgmDayRaw) : TODAY_WEEKDAY

  const [source, setSource] = useState<DiscoverSourceKey>(
    DISCOVER_SOURCE_TABS.some(t => t.value === initSource) ? initSource : 'tmdb',
  )
  const [filtersExpanded, setFiltersExpanded] = useState<boolean>(false)
  const [excludeShortDrama, setExcludeShortDrama] = useState<boolean>(searchParams.get('short') !== '0')

  // TMDB 筛选状态（与 URL searchParams 同步，进详情返回后不重置）
  const [tmdbType, setTmdbType] = useState<'movie' | 'tv'>(initType)
  const [sortBy, setSortBy] = useState<string>(searchParams.get('sort') || 'popularity.desc')
  const [genre, setGenre] = useState<string>(searchParams.get('genre') || '')
  const [withNetwork, setWithNetwork] = useState<string>(searchParams.get('network') || '')
  const [year, setYear] = useState<string>(searchParams.get('year') || '')
  const [language, setLanguage] = useState<string>(searchParams.get('lang') || '')
  const [minScore, setMinScore] = useState<number>(Number.isFinite(initScore) && initScore > 0 ? initScore : 0)
  const [minVoteCount, setMinVoteCount] = useState<number>(Number.isFinite(initVotes) && initVotes > 0 ? Math.trunc(initVotes) : 0)
  const [includeUpcoming, setIncludeUpcoming] = useState<boolean>(searchParams.get('upcoming') === '1')

  // 豆瓣 6 维状态
  const [doubanType, setDoubanType] = useState<'movies' | 'tvs'>(searchParams.get('db_type') === 'tvs' ? 'tvs' : 'movies')
  const [doubanSort, setDoubanSort] = useState<string>(searchParams.get('db_sort') || 'U')
  const [doubanGenre, setDoubanGenre] = useState<string>(searchParams.get('db_genre') || '')
  const [doubanZone, setDoubanZone] = useState<string>(searchParams.get('db_zone') || '')
  const [doubanYear, setDoubanYear] = useState<string>(searchParams.get('db_year') || '')

  // Bangumi 双模状态
  const [bangumiMode, setBangumiMode] = useState<BangumiMode>(searchParams.get('bgm_mode') === 'calendar' ? 'calendar' : 'index')
  const [bangumiCat, setBangumiCat] = useState<string>(searchParams.get('bgm_cat') || '')
  const [bangumiSort, setBangumiSort] = useState<string>(searchParams.get('bgm_sort') || 'rank')
  const [bangumiYear, setBangumiYear] = useState<string>(searchParams.get('bgm_year') || '')
  const [bangumiWeekday, setBangumiWeekday] = useState<number>(initBgmDay)

  // AniList 7 维状态
  const [anilistSort, setAnilistSort] = useState<string>(searchParams.get('ali_sort') || 'POPULARITY_DESC')
  const [anilistFormat, setAnilistFormat] = useState<string>(searchParams.get('ali_fmt') || '')
  const [anilistGenre, setAnilistGenre] = useState<string>(searchParams.get('ali_genre') || '')
  const [anilistSeason, setAnilistSeason] = useState<string>(searchParams.get('ali_season') || '')
  const [anilistYear, setAnilistYear] = useState<string>(searchParams.get('ali_year') || '')
  const [anilistStatus, setAnilistStatus] = useState<string>(searchParams.get('ali_status') || '')
  const [anilistCountry, setAnilistCountry] = useState<string>(searchParams.get('ali_country') || '')

  // 将当前非默认筛选条件持久化至 URL searchParams，确保进入详情页后退回不丢失筛选
  useEffect(() => {
    const next = new URLSearchParams()
    if (source !== 'tmdb') next.set('source', source)
    if (!excludeShortDrama) next.set('short', '0')
    if (source === 'tmdb') {
      if (tmdbType !== 'movie') next.set('type', tmdbType)
      if (sortBy !== 'popularity.desc') next.set('sort', sortBy)
      if (genre) next.set('genre', genre)
      if (tmdbType === 'tv' && withNetwork) next.set('network', withNetwork)
      if (year) next.set('year', year)
      if (language) next.set('lang', language)
      if (minScore > 0) next.set('score', String(minScore))
      if (minVoteCount > 0) next.set('votes', String(minVoteCount))
      if (includeUpcoming) next.set('upcoming', '1')
    } else if (source === 'douban') {
      if (doubanType !== 'movies') next.set('db_type', doubanType)
      if (doubanSort !== 'U') next.set('db_sort', doubanSort)
      if (doubanGenre) next.set('db_genre', doubanGenre)
      if (doubanZone) next.set('db_zone', doubanZone)
      if (doubanYear) next.set('db_year', doubanYear)
    } else if (source === 'bangumi') {
      if (bangumiMode !== 'index') next.set('bgm_mode', bangumiMode)
      if (bangumiMode === 'calendar') {
        if (bangumiWeekday !== TODAY_WEEKDAY) next.set('bgm_day', String(bangumiWeekday))
      } else {
        if (bangumiCat) next.set('bgm_cat', bangumiCat)
        if (bangumiSort !== 'rank') next.set('bgm_sort', bangumiSort)
        if (bangumiYear) next.set('bgm_year', bangumiYear)
      }
    } else if (source === 'anilist') {
      if (anilistSort !== 'POPULARITY_DESC') next.set('ali_sort', anilistSort)
      if (anilistFormat) next.set('ali_fmt', anilistFormat)
      if (anilistGenre) next.set('ali_genre', anilistGenre)
      if (anilistSeason) next.set('ali_season', anilistSeason)
      if (anilistYear) next.set('ali_year', anilistYear)
      if (anilistStatus) next.set('ali_status', anilistStatus)
      if (anilistCountry) next.set('ali_country', anilistCountry)
    }
    const nextStr = next.toString()
    if (nextStr !== searchParams.toString()) {
      setSearchParams(next, { replace: true })
    }
  }, [
    source,
    excludeShortDrama,
    tmdbType,
    sortBy,
    genre,
    withNetwork,
    year,
    language,
    minScore,
    minVoteCount,
    includeUpcoming,
    doubanType,
    doubanSort,
    doubanGenre,
    doubanZone,
    doubanYear,
    bangumiMode,
    bangumiCat,
    bangumiSort,
    bangumiYear,
    bangumiWeekday,
    anilistSort,
    anilistFormat,
    anilistGenre,
    anilistSeason,
    anilistYear,
    anilistStatus,
    anilistCountry,
    searchParams,
    setSearchParams,
  ])

  const [subTarget, setSubTarget] = useState<ExtendedMediaItem | null>(null)
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)
  const [seasonSubTarget, setSeasonSubTarget] = useState<ExtendedMediaItem | null>(null)

  const sortFields = tmdbType === 'tv' ? TMDB_TV_SORT_FIELDS : TMDB_MOVIE_SORT_FIELDS
  const [sortField, sortDirRaw] = sortBy.split('.')
  const sortDir: 'desc' | 'asc' = sortDirRaw === 'asc' ? 'asc' : 'desc'
  const genreOptions = tmdbType === 'tv' ? TMDB_TV_GENRE_OPTIONS : TMDB_MOVIE_GENRE_OPTIONS
  const isTmdbDateDesc = sortBy === 'primary_release_date.desc' || sortBy === 'first_air_date.desc'

  const handleTmdbSortFieldChange = (field: string) => {
    if (field === sortField) return
    setSortBy(`${field}.desc`)
  }

  const handleToggleTmdbSortDir = () => {
    setSortBy(`${sortField}.${sortDir === 'desc' ? 'asc' : 'desc'}`)
  }

  const handleTmdbTypeChange = (nextType: 'movie' | 'tv') => {
    if (nextType === tmdbType) return
    setTmdbType(nextType)
    setSortBy(prev => {
      if (nextType === 'tv' && prev === 'primary_release_date.desc') return 'first_air_date.desc'
      if (nextType === 'tv' && prev === 'primary_release_date.asc') return 'first_air_date.asc'
      if (nextType === 'movie' && prev === 'first_air_date.desc') return 'primary_release_date.desc'
      if (nextType === 'movie' && prev === 'first_air_date.asc') return 'primary_release_date.asc'
      return prev
    })
    const nextGenres = nextType === 'tv' ? TMDB_TV_GENRE_OPTIONS : TMDB_MOVIE_GENRE_OPTIONS
    if (genre && !nextGenres.some(g => g.value === genre)) {
      setGenre('')
    }
    if (nextType === 'movie' && withNetwork) {
      setWithNetwork('')
    }
  }

  const handleCardSubscribe = (media: ExtendedMediaItem) => {
    const matched = findMatchingSubscribe(media, subscribesQ.data)
    if (matched) {
      setSubTarget(null)
      setEditingSub(matched)
    } else if (normalizeMediaTypeText(media.type) === '电视剧') {
      setSeasonSubTarget({ ...media, type: '电视剧' })
    } else {
      setEditingSub(null)
      setSubTarget(media)
    }
  }

  const subscribesQ = useQuery({
    queryKey: ['subscribe', 'list', 'for-cards'],
    queryFn: async () => {
      const res = await api.get<SubscribeItem[]>('subscribe/')
      return Array.isArray(res) ? res : []
    },
    staleTime: 60_000,
    retry: false,
  })

  const subscribedKeys = useMemo(() => buildSubscribedMediaKeySet(subscribesQ.data), [subscribesQ.data])

  const endpointInfo = useMemo(() => {
    if (source === 'tmdb') {
      return {
        endpoint: tmdbType === 'tv' ? 'discover/tmdb_tvs' : 'discover/tmdb_movies',
        fallbackType: tmdbType === 'tv' ? '电视剧' : '电影',
      }
    }
    if (source === 'douban') {
      return {
        endpoint: doubanType === 'tvs' ? 'discover/douban_tvs' : 'discover/douban_movies',
        fallbackType: doubanType === 'tvs' ? '电视剧' : '电影',
      }
    }
    if (source === 'bangumi') {
      return {
        endpoint: bangumiMode === 'calendar' ? 'discover/bangumi_calendar' : 'discover/bangumi',
        fallbackType: '电视剧',
      }
    }
    return { endpoint: 'discover/anilist', fallbackType: '电视剧' }
  }, [source, tmdbType, doubanType, bangumiMode])

  const filterKey = [
    source,
    source === 'tmdb'
      ? `${tmdbType}:${sortBy}:${genre}:${withNetwork}:${year}:${language}:${minScore}:${minVoteCount}:${includeUpcoming}:${excludeShortDrama}`
      : source === 'douban'
        ? `${doubanType}:${doubanSort}:${doubanGenre}:${doubanZone}:${doubanYear}:${excludeShortDrama}`
        : source === 'bangumi'
          ? `${bangumiMode}:${bangumiCat}:${bangumiSort}:${bangumiYear}:${bangumiWeekday}`
          : `${anilistSort}:${anilistFormat}:${anilistGenre}:${anilistSeason}:${anilistYear}:${anilistStatus}:${anilistCountry}`,
  ].join('|')

  const isCalendarMode = source === 'bangumi' && bangumiMode === 'calendar'

  const listQuery = useInfiniteQuery({
    queryKey: ['discover', 'list', filterKey],
    initialPageParam: 1,
    queryFn: async ({ pageParam }) => {
      const pageNum = typeof pageParam === 'number' ? pageParam : 1
      const params: Record<string, string | number | boolean | undefined> = { page: pageNum }
      if (source === 'tmdb') {
        const mappedSort =
          tmdbType === 'tv' && sortBy.startsWith('primary_release_date.')
            ? sortBy.replace('primary_release_date.', 'first_air_date.')
            : tmdbType === 'movie' && sortBy.startsWith('first_air_date.')
              ? sortBy.replace('first_air_date.', 'primary_release_date.')
              : sortBy
        params.sort_by = mappedSort
        if (genre) params.with_genres = genre
        if (tmdbType === 'tv' && withNetwork) params.with_networks = withNetwork
        if (year) {
          const decade = YEAR_DECADE_RANGES[year]
          if (decade) {
            params.date_gte = decade.gte
            params.date_lte =
              isTmdbDateDesc && !includeUpcoming && decade.lte > formatTodayDateStr()
                ? formatTodayDateStr()
                : decade.lte
          } else {
            params.year = year
          }
        } else if (isTmdbDateDesc && !includeUpcoming) {
          params.date_lte = formatTodayDateStr()
        }
        if (language) params.with_original_language = language
        if (minScore > 0) params['vote_average.gte'] = minScore
        if (minVoteCount > 0) {
          params['vote_count.gte'] = minVoteCount
          params.vote_count = minVoteCount
        }
        if (tmdbType === 'tv' && excludeShortDrama) {
          params.exclude_short_drama = true
        }
      } else if (source === 'douban') {
        params.sort = doubanSort
        const tags = [doubanGenre, doubanZone, doubanYear].filter(Boolean).join(',')
        if (tags) params.tags = tags
        if (excludeShortDrama) params.exclude_short_drama = true
      } else if (source === 'bangumi') {
        if (bangumiMode === 'calendar') {
          params.weekday = bangumiWeekday
        } else {
          params.type = 2
          params.sort = bangumiSort
          if (bangumiCat) params.cat = bangumiCat
          if (bangumiYear) params.year = bangumiYear
        }
      } else if (source === 'anilist') {
        params.sort_by = anilistSort
        if (anilistFormat) params.format = anilistFormat
        if (anilistGenre) params.with_genres = anilistGenre
        if (anilistSeason) params.season = anilistSeason
        if (anilistYear) params.year = anilistYear
        if (anilistStatus) params.status = anilistStatus
        if (anilistCountry) params.country = anilistCountry
      }

      const res = await api.get<ExtendedMediaItem[] | { data?: ExtendedMediaItem[] }>(endpointInfo.endpoint, params)
      return Array.isArray(res) ? res : res?.data || []
    },
    getNextPageParam: (lastPage, allPages) => {
      if (isCalendarMode) return undefined
      if (!Array.isArray(lastPage) || lastPage.length < 10) return undefined
      // 若本页所有条目均与已展示条目重复，自动停止避免无意义空翻页
      if (allPages.length >= 2) {
        const prevIds = new Set<string>()
        for (let i = 0; i < allPages.length - 1; i++) {
          for (const it of allPages[i]) prevIds.add(resolveMediaRouteId(it, source))
        }
        const hasFresh = lastPage.some(it => !prevIds.has(resolveMediaRouteId(it, source)))
        if (!hasFresh) return undefined
      }
      return allPages.length + 1
    },
    staleTime: 60_000,
  })

  const accumulated = useMemo(() => {
    const pages = listQuery.data?.pages || []
    const seen = new Set<string>()
    const merged: ExtendedMediaItem[] = []
    for (const p of pages) {
      if (!Array.isArray(p)) continue
      for (const it of p) {
        const k = resolveMediaRouteId(it, source)
        if (!seen.has(k)) {
          seen.add(k)
          merged.push(it)
        }
      }
    }
    return merged
  }, [listQuery.data, source])

  const visibleItems = useMemo(() => {
    let list = accumulated
    if (source === 'tmdb' && minScore > 0) {
      list = list.filter(it => (it.vote_average || 0) >= minScore)
    }
    if (source === 'bangumi' && bangumiMode === 'calendar' && bangumiWeekday > 0) {
      const hasWeekdayField = list.some(
        it => typeof (it as Record<string, unknown>).weekday === 'number' || typeof (it as Record<string, unknown>).air_weekday === 'number',
      )
      if (hasWeekdayField) {
        list = list.filter(it => {
          const rec = it as Record<string, unknown>
          const w = Number(rec.weekday ?? rec.air_weekday ?? 0)
          return w === bangumiWeekday
        })
      }
    }
    return list
  }, [accumulated, source, minScore, bangumiMode, bangumiWeekday])

  const activeFilterCount = useMemo(() => {
    let count = 0
    if (source === 'tmdb') {
      if (sortBy !== 'popularity.desc') count += 1
      if (genre) count += 1
      if (tmdbType === 'tv' && withNetwork) count += 1
      if (year) count += 1
      if (language) count += 1
      if (minScore > 0) count += 1
      if (minVoteCount > 0) count += 1
      if (isTmdbDateDesc && includeUpcoming) count += 1
    } else if (source === 'douban') {
      if (doubanSort !== 'U') count += 1
      if (doubanGenre) count += 1
      if (doubanZone) count += 1
      if (doubanYear) count += 1
    } else if (source === 'bangumi') {
      if (bangumiMode === 'calendar') {
        if (bangumiWeekday !== TODAY_WEEKDAY) count += 1
      } else {
        if (bangumiCat) count += 1
        if (bangumiSort !== 'rank') count += 1
        if (bangumiYear) count += 1
      }
    } else if (source === 'anilist') {
      if (anilistSort !== 'POPULARITY_DESC') count += 1
      if (anilistFormat) count += 1
      if (anilistGenre) count += 1
      if (anilistSeason) count += 1
      if (anilistYear) count += 1
      if (anilistStatus) count += 1
      if (anilistCountry) count += 1
    }
    return count
  }, [
    source,
    sortBy,
    genre,
    tmdbType,
    withNetwork,
    year,
    language,
    minScore,
    minVoteCount,
    isTmdbDateDesc,
    includeUpcoming,
    doubanSort,
    doubanGenre,
    doubanZone,
    doubanYear,
    bangumiMode,
    bangumiCat,
    bangumiSort,
    bangumiYear,
    bangumiWeekday,
    anilistSort,
    anilistFormat,
    anilistGenre,
    anilistSeason,
    anilistYear,
    anilistStatus,
    anilistCountry,
  ])

  const resetFilters = () => {
    if (source === 'tmdb') {
      setSortBy('popularity.desc')
      setGenre('')
      setWithNetwork('')
      setYear('')
      setLanguage('')
      setMinScore(0)
      setMinVoteCount(0)
      setIncludeUpcoming(false)
    } else if (source === 'douban') {
      setDoubanSort('U')
      setDoubanGenre('')
      setDoubanZone('')
      setDoubanYear('')
    } else if (source === 'bangumi') {
      if (bangumiMode === 'calendar') {
        setBangumiWeekday(TODAY_WEEKDAY)
      } else {
        setBangumiCat('')
        setBangumiSort('rank')
        setBangumiYear('')
      }
    } else {
      setAnilistSort('POPULARITY_DESC')
      setAnilistFormat('')
      setAnilistGenre('')
      setAnilistSeason('')
      setAnilistYear('')
      setAnilistStatus('')
      setAnilistCountry('')
    }
  }

  const handleSourceChange = (next: string) => {
    const val = next as DiscoverSourceKey
    setSource(val)
  }

  // 折叠区内已激活的筛选（收起时以摘要胶囊展示，可逐个移除）
  const collapsedPills: ActiveFilterPill[] = []
  if (source === 'tmdb') {
    if (genre) collapsedPills.push({ key: 'genre', label: `风格：${optionLabel(genreOptions, genre)}`, onRemove: () => setGenre('') })
    if (tmdbType === 'tv' && withNetwork) {
      collapsedPills.push({
        key: 'network',
        label: `平台：${optionLabel(TMDB_TV_NETWORK_OPTIONS, withNetwork)}`,
        onRemove: () => setWithNetwork(''),
      })
    }
    if (year) collapsedPills.push({ key: 'year', label: `年份：${optionLabel(TMDB_YEAR_OPTIONS, year)}`, onRemove: () => setYear('') })
    if (language) {
      collapsedPills.push({
        key: 'language',
        label: `语言：${optionLabel(TMDB_LANGUAGE_OPTIONS, language)}`,
        onRemove: () => setLanguage(''),
      })
    }
    if (minScore > 0) {
      collapsedPills.push({ key: 'minScore', label: `评分 ≥ ${minScore.toFixed(1)}`, onRemove: () => setMinScore(0) })
    }
    if (minVoteCount > 0) {
      collapsedPills.push({ key: 'minVoteCount', label: `${minVoteCount} 人起评`, onRemove: () => setMinVoteCount(0) })
    }
  } else if (source === 'douban') {
    if (doubanGenre) collapsedPills.push({ key: 'genre', label: `风格：${doubanGenre}`, onRemove: () => setDoubanGenre('') })
    if (doubanZone) collapsedPills.push({ key: 'zone', label: `地区：${doubanZone}`, onRemove: () => setDoubanZone('') })
    if (doubanYear) collapsedPills.push({ key: 'year', label: `年代：${doubanYear}`, onRemove: () => setDoubanYear('') })
  } else if (source === 'bangumi') {
    if (bangumiMode === 'index' && bangumiYear) {
      collapsedPills.push({ key: 'year', label: `年份：${bangumiYear}`, onRemove: () => setBangumiYear('') })
    }
  } else if (source === 'anilist') {
    if (anilistGenre) {
      collapsedPills.push({
        key: 'genre',
        label: `风格：${optionLabel(ANILIST_GENRE_OPTIONS, anilistGenre)}`,
        onRemove: () => setAnilistGenre(''),
      })
    }
    if (anilistSeason) {
      collapsedPills.push({
        key: 'season',
        label: `季度：${optionLabel(ANILIST_SEASON_OPTIONS, anilistSeason)}`,
        onRemove: () => setAnilistSeason(''),
      })
    }
    if (anilistYear) collapsedPills.push({ key: 'year', label: `年份：${anilistYear}`, onRemove: () => setAnilistYear('') })
    if (anilistStatus) {
      collapsedPills.push({
        key: 'status',
        label: `状态：${optionLabel(ANILIST_STATUS_OPTIONS, anilistStatus)}`,
        onRemove: () => setAnilistStatus(''),
      })
    }
    if (anilistCountry) {
      collapsedPills.push({
        key: 'country',
        label: `国家：${optionLabel(ANILIST_COUNTRY_OPTIONS, anilistCountry)}`,
        onRemove: () => setAnilistCountry(''),
      })
    }
  }
  const collapsedCount = collapsedPills.length
  const filterPanelId = `discover-filters-${source}`

  /** 折叠区尾部：展开时为完整筛选行；收起时为已激活摘要，两者同步高度过渡 */
  const renderCollapsible = (rows: React.ReactNode) => (
    <>
      <FilterCollapse open={filtersExpanded} id={filterPanelId}>
        {rows}
      </FilterCollapse>
      <FilterCollapse open={!filtersExpanded && collapsedCount > 0}>
        <ActiveFilterSummary pills={collapsedPills} />
      </FilterCollapse>
    </>
  )

  const loadedPageCount = listQuery.data?.pages.length || 1
  const hasMore = Boolean(listQuery.hasNextPage)

  const renderToolbarTrailing = (showShortDramaToggle: boolean, canCollapse = true) => (
    <>
      {showShortDramaToggle && (
        <button
          type="button"
          aria-pressed={excludeShortDrama}
          onClick={() => setExcludeShortDrama(v => !v)}
          className={cn(
            'mp-touch-target h-[26px] px-2 rounded-[6px] border inline-flex items-center gap-1 text-[12px] transition-colors duration-150 cursor-pointer',
            excludeShortDrama
              ? 'border-[var(--tile-selected-border)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
              : 'border-[var(--border-hairline)] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
          )}
        >
          <Filter className="h-3 w-3" />
          <span>剔除短剧</span>
        </button>
      )}
      {activeFilterCount > 0 && (
        <button
          type="button"
          onClick={resetFilters}
          className="mp-touch-target h-[26px] px-2 rounded-[6px] border border-[var(--border-hairline)] inline-flex items-center gap-1 text-[12px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors duration-150 cursor-pointer"
        >
          <RotateCcw className="h-3 w-3" />
          <span>重置</span>
          <span className="h-[16px] min-w-[16px] px-1 rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-semibold tabular-nums inline-flex items-center justify-center">
            {activeFilterCount}
          </span>
        </button>
      )}
      {canCollapse && (
        <button
          type="button"
          aria-expanded={filtersExpanded}
          aria-controls={filterPanelId}
          onClick={() => setFiltersExpanded(v => !v)}
          className={cn(
            'mp-touch-target h-[26px] px-2 rounded-[6px] border inline-flex items-center gap-1 text-[12px] transition-colors duration-150 cursor-pointer',
            filtersExpanded || collapsedCount > 0
              ? 'border-[var(--tile-selected-border)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
              : 'border-[var(--border-hairline)] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
          )}
        >
          <Filter className="h-3 w-3" />
          <span className="tabular-nums">{collapsedCount > 0 ? `筛选 (${collapsedCount})` : '筛选'}</span>
          <ChevronDown
            className={cn(
              'h-3.5 w-3.5 transition-transform duration-200 ease-linear motion-reduce:transition-none',
              filtersExpanded && 'rotate-180',
            )}
          />
        </button>
      )}
    </>
  )

  return (
    <div className="space-y-4">
      <h1 className="sr-only">探索发现</h1>
      {/* 顶栏动态 Source HeaderTab */}
      <HeaderTab items={DISCOVER_SOURCE_TABS} value={source} onChange={handleSourceChange} />

      {/* 1. TMDB 多维筛选面板 */}
      {source === 'tmdb' && (
        <div key="discover-tmdb" className={FILTER_PANEL_CLASS}>
          <FilterRow label="类型" trailing={renderToolbarTrailing(tmdbType === 'tv', true)}>
            <FilterChip active={tmdbType === 'movie'} label="电影" onClick={() => handleTmdbTypeChange('movie')} />
            <FilterChip active={tmdbType === 'tv'} label="电视剧" onClick={() => handleTmdbTypeChange('tv')} />
          </FilterRow>

          <FilterRow
            label="排序"
            trailing={
              isTmdbDateDesc ? (
                <button
                  type="button"
                  aria-pressed={includeUpcoming}
                  onClick={() => setIncludeUpcoming(v => !v)}
                  className={cn(
                    'mp-touch-target h-[26px] px-2 rounded-[6px] border inline-flex items-center gap-1 text-[12px] transition-colors duration-150 cursor-pointer',
                    includeUpcoming
                      ? 'border-[var(--tile-selected-border)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
                      : 'border-[var(--border-hairline)] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  {includeUpcoming ? <CalendarCheck2 className="h-3 w-3" /> : <CalendarClock className="h-3 w-3" />}
                  <span>包含未上映</span>
                </button>
              ) : undefined
            }
          >
            {sortFields.map(opt => (
              <FilterChip
                key={opt.value}
                active={sortField === opt.value}
                label={opt.label}
                onClick={() => handleTmdbSortFieldChange(opt.value)}
              />
            ))}
            <span aria-hidden="true" className="h-3.5 w-px bg-[var(--border-subtle)] mx-0.5 shrink-0" />
            <button
              type="button"
              onClick={handleToggleTmdbSortDir}
              aria-pressed={sortDir === 'asc'}
              aria-label={sortDir === 'desc' ? '当前降序，点击切换为升序' : '当前升序，点击切换为降序'}
              title={sortDir === 'desc' ? '切换为升序' : '切换为降序'}
              className={cn(
                'mp-touch-target h-[26px] px-2 rounded-[6px] border text-[12px] whitespace-nowrap shrink-0 inline-flex items-center gap-1 transition-colors duration-150 cursor-pointer',
                sortDir === 'asc'
                  ? 'border-[var(--tile-selected-border)] bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
                  : 'border-[var(--border-hairline)] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:border-[var(--border-strong)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
              )}
            >
              {sortDir === 'desc' ? <ArrowDown className="h-3 w-3" /> : <ArrowUp className="h-3 w-3" />}
              <span>{sortDir === 'desc' ? '降序' : '升序'}</span>
            </button>
          </FilterRow>

          {renderCollapsible(
            <>
              <FilterRow label="风格">
                {genreOptions.map(opt => (
                  <FilterChip key={opt.value} active={genre === opt.value} label={opt.label} onClick={() => setGenre(opt.value)} />
                ))}
              </FilterRow>

              {tmdbType === 'tv' && (
                <FilterRow label="平台">
                  {TMDB_TV_NETWORK_OPTIONS.map(opt => (
                    <FilterChip
                      key={opt.value}
                      active={withNetwork === opt.value}
                      label={opt.label}
                      onClick={() => setWithNetwork(opt.value)}
                    />
                  ))}
                </FilterRow>
              )}

              <FilterRow label="年份">
                {TMDB_YEAR_OPTIONS.map(opt => (
                  <FilterChip key={opt.value} active={year === opt.value} label={opt.label} onClick={() => setYear(opt.value)} />
                ))}
              </FilterRow>

              <FilterRow label="语言">
                {TMDB_LANGUAGE_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={language === opt.value}
                    label={opt.label}
                    onClick={() => setLanguage(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="评分" scrollOnMobile={false}>
                <div className="flex items-center gap-x-6 gap-y-2.5 flex-wrap w-full">
                  <div className="flex items-center gap-3 w-full min-w-0 sm:w-auto sm:min-w-[220px] flex-1 sm:max-w-[300px]">
                    <span className="text-[12px] text-[var(--fg-muted)] shrink-0">最低评分</span>
                    <Slider
                      min={0}
                      max={9}
                      step={0.5}
                      value={minScore}
                      onValueChange={setMinScore}
                      aria-label="最低评分"
                      formatTooltip={v => (v > 0 ? `≥ ${v.toFixed(1)}` : '不限')}
                      className="flex-1"
                    />
                    <span className="text-[12px] tabular-nums text-[var(--fg-secondary)] w-11 text-right shrink-0">
                      {minScore > 0 ? `≥ ${minScore.toFixed(1)}` : '不限'}
                    </span>
                  </div>
                  <div className="flex items-center gap-3 w-full min-w-0 sm:w-auto sm:min-w-[260px] flex-1 sm:max-w-[380px]">
                    <span className="text-[12px] text-[var(--fg-muted)] shrink-0">最低评分数</span>
                    <Slider
                      min={0}
                      max={1000}
                      step={10}
                      value={Math.min(1000, Math.max(0, minVoteCount))}
                      onValueChange={v => setMinVoteCount(Math.max(0, Math.trunc(v)))}
                      aria-label="最低评分数滑块"
                      formatTooltip={v => (v > 0 ? `${v} 人起` : '不限')}
                      className="flex-1"
                    />
                    <NumberInput
                      size="sm"
                      min={0}
                      step={10}
                      value={minVoteCount}
                      onValueChange={v => setMinVoteCount(Math.max(0, Math.trunc(v)))}
                      aria-label="最低评分数"
                      className="w-[82px] shrink-0"
                    />
                    <span className="text-[12px] text-[var(--fg-muted)] w-8 shrink-0">
                      {minVoteCount === 0 ? '不限' : '人起'}
                    </span>
                  </div>
                </div>
              </FilterRow>
            </>
          )}
        </div>
      )}

      {/* 2. 豆瓣 6 维筛选面板 */}
      {source === 'douban' && (
        <div key="discover-douban" className={FILTER_PANEL_CLASS}>
          <FilterRow label="类型" trailing={renderToolbarTrailing(true, true)}>
            <FilterChip active={doubanType === 'movies'} label="电影" onClick={() => setDoubanType('movies')} />
            <FilterChip active={doubanType === 'tvs'} label="剧集" onClick={() => setDoubanType('tvs')} />
          </FilterRow>

          <FilterRow label="排序">
            {DOUBAN_SORT_OPTIONS.map(opt => (
              <FilterChip
                key={opt.value}
                active={doubanSort === opt.value}
                label={opt.label}
                onClick={() => setDoubanSort(opt.value)}
              />
            ))}
          </FilterRow>

          {renderCollapsible(
            <>
              <FilterRow label="风格">
                {DOUBAN_GENRE_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={doubanGenre === opt.value}
                    label={opt.label}
                    onClick={() => setDoubanGenre(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="地区">
                {DOUBAN_ZONE_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={doubanZone === opt.value}
                    label={opt.label}
                    onClick={() => setDoubanZone(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="年代">
                {DOUBAN_YEAR_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={doubanYear === opt.value}
                    label={opt.label}
                    onClick={() => setDoubanYear(opt.value)}
                  />
                ))}
              </FilterRow>
            </>
          )}
        </div>
      )}

      {/* 3. Bangumi 双模筛选面板（索引筛选 + 每日放送） */}
      {source === 'bangumi' && (
        <div key="discover-bangumi" className={FILTER_PANEL_CLASS}>
          <FilterRow label="模式" trailing={renderToolbarTrailing(false, bangumiMode === 'index')}>
            <div className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px]">
              <button
                type="button"
                aria-pressed={bangumiMode === 'index'}
                onClick={() => setBangumiMode('index')}
                className={cn(
                  'mp-touch-target h-[24px] px-2.5 rounded-[5px] text-[12px] cursor-pointer transition-all',
                  bangumiMode === 'index'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                索引筛选
              </button>
              <button
                type="button"
                aria-pressed={bangumiMode === 'calendar'}
                onClick={() => setBangumiMode('calendar')}
                className={cn(
                  'mp-touch-target h-[24px] px-2.5 rounded-[5px] text-[12px] inline-flex items-center gap-1 cursor-pointer transition-all',
                  bangumiMode === 'calendar'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                <Calendar className="h-3 w-3" />
                <span>每日放送</span>
              </button>
            </div>
          </FilterRow>

          {bangumiMode === 'calendar' ? (
            <FilterRow label="星期">
              {BANGUMI_WEEKDAY_OPTIONS.map(opt => (
                <FilterChip
                  key={opt.value}
                  active={bangumiWeekday === opt.value}
                  label={opt.label}
                  badge={opt.value === TODAY_WEEKDAY ? '今日' : undefined}
                  onClick={() => setBangumiWeekday(opt.value)}
                />
              ))}
            </FilterRow>
          ) : (
            <>
              <FilterRow label="分类">
                {BANGUMI_CAT_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={bangumiCat === opt.value}
                    label={opt.label}
                    onClick={() => setBangumiCat(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="排序">
                {BANGUMI_SORT_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={bangumiSort === opt.value}
                    label={opt.label}
                    onClick={() => setBangumiSort(opt.value)}
                  />
                ))}
              </FilterRow>

              {renderCollapsible(
                <FilterRow label="年份">
                  {BANGUMI_YEAR_OPTIONS.map(opt => (
                    <FilterChip
                      key={opt.value}
                      active={bangumiYear === opt.value}
                      label={opt.label}
                      onClick={() => setBangumiYear(opt.value)}
                    />
                  ))}
                </FilterRow>
              )}
            </>
          )}
        </div>
      )}

      {/* 4. AniList 7 维筛选面板 */}
      {source === 'anilist' && (
        <div key="discover-anilist" className={FILTER_PANEL_CLASS}>
          <FilterRow label="排序" trailing={renderToolbarTrailing(false, true)}>
            {ANILIST_SORT_OPTIONS.map(opt => (
              <FilterChip
                key={opt.value}
                active={anilistSort === opt.value}
                label={opt.label}
                onClick={() => setAnilistSort(opt.value)}
              />
            ))}
          </FilterRow>

          <FilterRow label="格式">
            {ANILIST_FORMAT_OPTIONS.map(opt => (
              <FilterChip
                key={opt.value}
                active={anilistFormat === opt.value}
                label={opt.label}
                onClick={() => setAnilistFormat(opt.value)}
              />
            ))}
          </FilterRow>

          {renderCollapsible(
            <>
              <FilterRow label="风格">
                {ANILIST_GENRE_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={anilistGenre === opt.value}
                    label={opt.label}
                    onClick={() => setAnilistGenre(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="季度">
                {ANILIST_SEASON_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={anilistSeason === opt.value}
                    label={opt.label}
                    onClick={() => setAnilistSeason(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="年份">
                {ANILIST_YEAR_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={anilistYear === opt.value}
                    label={opt.label}
                    onClick={() => setAnilistYear(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="状态">
                {ANILIST_STATUS_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={anilistStatus === opt.value}
                    label={opt.label}
                    onClick={() => setAnilistStatus(opt.value)}
                  />
                ))}
              </FilterRow>

              <FilterRow label="国家">
                {ANILIST_COUNTRY_OPTIONS.map(opt => (
                  <FilterChip
                    key={opt.value}
                    active={anilistCountry === opt.value}
                    label={opt.label}
                    onClick={() => setAnilistCountry(opt.value)}
                  />
                ))}
              </FilterRow>
            </>
          )}
        </div>
      )}

      {/* 2:3 电影院级自适应海报网格 (minItemWidth=144, gap=16) */}
      {listQuery.isLoading ? (
        <ProgressiveGrid minItemWidth={144} gap={16}>
          {Array.from({ length: 18 }).map((_, idx) => (
            <Skeleton key={idx} className="aspect-[2/3] w-full rounded-[12px]" />
          ))}
        </ProgressiveGrid>
      ) : listQuery.isError && visibleItems.length === 0 ? (
        <QueryErrorState
          title="数据源连接异常"
          error={listQuery.error}
          onRetry={() => void listQuery.refetch()}
          retrying={listQuery.isFetching}
        />
      ) : visibleItems.length === 0 ? (
        <EmptyState
          icon={<Film className="h-8 w-8" />}
          title="暂无匹配的影视内容"
          description="可尝试放宽筛选维度或切换其他数据源。"
          action={
            activeFilterCount > 0 ? (
              <Button variant="secondary" size="sm" onClick={resetFilters}>
                重置筛选
              </Button>
            ) : undefined
          }
        />
      ) : (
        <>
          <ProgressiveGrid minItemWidth={144} gap={16}>
            {visibleItems.map((item, idx) => (
              <MediaCard
                key={`${resolveMediaRouteId(item, source)}-${idx}`}
                item={item}
                fallbackSource={source}
                fallbackType={endpointInfo.fallbackType}
                headingLevel="h2"
                subscribed={isMediaInSubscribedSet(item, subscribedKeys)}
                onSubscribe={handleCardSubscribe}
              />
            ))}
          </ProgressiveGrid>

          {listQuery.isFetchNextPageError ? (
            <div className="mp-well px-3.5 py-2.5 flex items-center justify-between gap-3 text-xs">
              <span className="inline-flex items-center gap-1.5 text-[var(--status-err)] min-w-0">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span className="truncate">
                  加载第 {loadedPageCount + 1} 页失败：
                  {listQuery.error instanceof Error && listQuery.error.message
                    ? listQuery.error.message
                    : '上游影视数据源响应超时或异常'}
                </span>
              </span>
              <Button
                size="xs"
                variant="secondary"
                loading={listQuery.isFetchingNextPage}
                onClick={() => void listQuery.fetchNextPage()}
                className="mp-touch-target shrink-0"
              >
                {!listQuery.isFetchingNextPage && <RefreshCw className="h-3 w-3" />}
                重试翻页
              </Button>
            </div>
          ) : (
            <InfiniteScrollSentinel
              hasMore={hasMore}
              isLoadingMore={listQuery.isFetchingNextPage}
              onLoadMore={() => {
                void listQuery.fetchNextPage()
              }}
              loadedCount={visibleItems.length}
              nextPageNumber={loadedPageCount + 1}
            />
          )}
        </>
      )}

      {/* 电视剧多季订阅弹窗 */}
      {seasonSubTarget && (
        <SubscribeSeasonDialog
          open={Boolean(seasonSubTarget)}
          onOpenChange={open => {
            if (!open) setSeasonSubTarget(null)
          }}
          media={seasonSubTarget}
          subscribes={subscribesQ.data}
        />
      )}

      {/* 电影一键订阅 / 编辑已有订阅弹窗 */}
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
