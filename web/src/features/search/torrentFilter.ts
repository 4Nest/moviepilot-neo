import type { ParsedMetaInfo, SearchResultContext, TorrentInfo } from '@/lib/api/types'

export type TorrentFilterDimension =
  | 'site'
  | 'season'
  | 'freeState'
  | 'videoCode'
  | 'edition'
  | 'resolution'
  | 'releaseGroup'
  | 'subtitle'

export type TorrentSortField = 'default' | 'site' | 'size' | 'seeder' | 'publishTime'
export type TorrentSortOrder = 'asc' | 'desc'
export type TorrentPromotionKind = 'free' | 'discount' | 'bonus' | 'other'

export type TorrentFilterForm = Record<TorrentFilterDimension, string[]>

export interface PromotionInfo {
  kind: TorrentPromotionKind
  label: string
}

export interface GroupedTorrentCard {
  key: string
  primary: SearchResultContext
  more: SearchResultContext[]
}

export const TORRENT_FILTER_DIMENSIONS: TorrentFilterDimension[] = [
  'site',
  'resolution',
  'freeState',
  'edition',
  'season',
  'subtitle',
  'releaseGroup',
  'videoCode',
]

export const TORRENT_FILTER_TITLES: Record<TorrentFilterDimension, string> = {
  site: '站点',
  season: '季集',
  freeState: '促销',
  videoCode: '视频编码',
  edition: '质量',
  resolution: '分辨率',
  releaseGroup: '制作组',
  subtitle: '字幕',
}

export const TORRENT_SORT_TITLES: Record<TorrentSortField, string> = {
  default: '规则推荐',
  site: '站点',
  size: '体积',
  seeder: '做种数',
  publishTime: '发布时间',
}

export const EMPTY_TORRENT_FILTER: TorrentFilterForm = {
  site: [],
  season: [],
  freeState: [],
  videoCode: [],
  edition: [],
  resolution: [],
  releaseGroup: [],
  subtitle: [],
}

/**
 * 促销倍率语义分类（1:1 对齐旧版 NEO 降噪色彩契约）：
 * - Free / 2xFree -> free (ok 绿)
 * - 50% / 30% 折扣 -> discount (warn 橙)
 * - 2x 上传加成 -> bonus (info 蓝)
 */
function safeTrim(raw: unknown): string {
  if (typeof raw === 'string') return raw.trim()
  if (typeof raw === 'number' && Number.isFinite(raw)) return String(raw)
  return ''
}

export function getPromotionInfo(t?: TorrentInfo | null): PromotionInfo | null {
  if (!t) return null
  const dl = typeof t.downloadvolumefactor === 'number' && Number.isFinite(t.downloadvolumefactor) ? t.downloadvolumefactor : null
  const ul = typeof t.uploadvolumefactor === 'number' && Number.isFinite(t.uploadvolumefactor) ? t.uploadvolumefactor : null
  const vf = safeTrim(t.volume_factor)

  if (dl === 0) {
    const label = vf || (ul && ul > 1 ? `${ul}xFree` : 'Free')
    return { kind: 'free', label }
  }
  if (dl !== null && dl > 0 && dl < 1) {
    const pct = Math.round(dl * 100)
    const fallback = ul && ul > 1 ? `${ul}x${pct}%` : `${pct}%`
    return { kind: 'discount', label: vf || fallback }
  }
  if (ul !== null && ul > 1) {
    return { kind: 'bonus', label: vf || `${ul}x` }
  }

  if (!vf) return null
  if (/free/i.test(vf)) return { kind: 'free', label: vf }
  if (/%/.test(vf) && !/^100%$/i.test(vf)) return { kind: 'discount', label: vf }
  if (/^[2-9]x\b|2x\s*up/i.test(vf)) return { kind: 'bonus', label: vf }
  return null
}

/**
 * 提取质量/版本组合标签（兼容旧版 `meta.edition` 与 Go 后端 `resource_type` + `resource_effect`）。
 */
export function getEditionLabel(meta?: ParsedMetaInfo | null): string {
  if (!meta) return ''
  const rawEdition = (meta as Record<string, unknown>).edition
  if (typeof rawEdition === 'string' && rawEdition.trim()) return rawEdition.trim()
  return [meta.resource_type, meta.resource_effect].filter(v => typeof v === 'string' && v.trim()).join(' ').trim()
}

/**
 * 提取站点显式声明的字幕标签（中字 / 特效）。
 */
export function getSubtitleTags(ctx: SearchResultContext): string[] {
  const labels = ctx.torrent_info?.labels
  if (!Array.isArray(labels)) return []
  const out: string[] = []
  for (const raw of labels) {
    const label = String(raw || '').trim()
    if (!label) continue
    if (label === '中字' || label === '特效' || /中字|简体|繁体|双语|特效/.test(label)) {
      const normalized = /特效/.test(label) ? '特效' : /中字|简体|繁体|双语/.test(label) ? '中字' : label
      if (!out.includes(normalized)) out.push(normalized)
    }
  }
  return out
}

export function getTorrentMediaTitle(ctx: SearchResultContext): string {
  const rawMetaName = (ctx.meta_info as Record<string, unknown>)?.name
  return (
    safeTrim(ctx.media_info?.title) ||
    safeTrim(ctx.meta_info?.cn_name) ||
    safeTrim(ctx.meta_info?.title) ||
    safeTrim(rawMetaName) ||
    safeTrim(ctx.torrent_info?.title) ||
    '未命名资源'
  )
}

export function getTorrentTeam(meta?: ParsedMetaInfo | null): string {
  return safeTrim(meta?.resource_team) || safeTrim(meta?.release_group)
}

export function getDimensionValues(key: TorrentFilterDimension, ctx: SearchResultContext): string[] {
  switch (key) {
    case 'site': {
      const v = safeTrim(ctx.torrent_info?.site_name)
      return v ? [v] : []
    }
    case 'season': {
      const v = safeTrim(ctx.meta_info?.season_episode)
      return v ? [v] : []
    }
    case 'freeState': {
      const promo = getPromotionInfo(ctx.torrent_info)
      return promo ? [promo.label] : []
    }
    case 'videoCode': {
      const v = safeTrim(ctx.meta_info?.video_encode)
      return v ? [v] : []
    }
    case 'edition': {
      const ed = getEditionLabel(ctx.meta_info)
      return ed ? [ed] : []
    }
    case 'resolution': {
      const v = safeTrim(ctx.meta_info?.resource_pix)
      return v ? [v] : []
    }
    case 'releaseGroup': {
      const team = getTorrentTeam(ctx.meta_info)
      return team ? [team] : []
    }
    case 'subtitle':
      return getSubtitleTags(ctx)
  }
}

function matchesDimension(selected: string[], values: string[]): boolean {
  if (selected.length === 0) return true
  return values.some(v => selected.includes(v))
}

export function matchesTorrentFilters(
  ctx: SearchResultContext,
  filterForm: TorrentFilterForm,
  excludeKey?: TorrentFilterDimension,
): boolean {
  for (const dim of TORRENT_FILTER_DIMENSIONS) {
    if (dim === excludeKey) continue
    if (!matchesDimension(filterForm[dim] || [], getDimensionValues(dim, ctx))) {
      return false
    }
  }
  return true
}

/**
 * 季集选项排序：整季置顶倒序 -> 单集按季倒序、集号倒序。
 */
export function sortSeasonFilterOptions(options: string[]): string[] {
  if (options.length <= 1) return options
  const parsed = options.map((original, index) => {
    const match = original.match(/^S(\d+)(?:-S(\d+))?\s*(?:E(\d+)(?:-E(\d+))?)?$/i)
    if (!match) {
      return { original, seasonNum: 0, episodeNum: 0, maxEpisodeNum: 0, isWholeSeason: false, index }
    }
    const seasonNum = Number.parseInt(match[1], 10)
    const episodeNum = match[3] ? Number.parseInt(match[3], 10) : 0
    const maxEpisodeNum = match[4] ? Number.parseInt(match[4], 10) : episodeNum
    return {
      original,
      seasonNum,
      episodeNum,
      maxEpisodeNum,
      isWholeSeason: !match[3],
      index,
    }
  })

  const wholeSeasons = parsed.filter(i => i.isWholeSeason).sort((a, b) => {
    if (a.seasonNum !== b.seasonNum) return b.seasonNum - a.seasonNum
    return a.index - b.index
  })

  const episodes = parsed.filter(i => !i.isWholeSeason).sort((a, b) => {
    if (a.seasonNum !== b.seasonNum) return b.seasonNum - a.seasonNum
    const aMax = a.maxEpisodeNum || a.episodeNum
    const bMax = b.maxEpisodeNum || b.episodeNum
    if (aMax !== bMax) return bMax - aMax
    if (a.episodeNum !== b.episodeNum) return b.episodeNum - a.episodeNum
    return a.index - b.index
  })

  return [...wholeSeasons, ...episodes].map(i => i.original)
}

/**
 * 8 维级联收敛：每个维度的可选项收敛于其余 7 维已选条件，自身维度不限制自身，且已选值始终保留。
 */
export function computeCascadingFilterOptions(
  items: SearchResultContext[],
  filterForm: TorrentFilterForm,
): TorrentFilterForm {
  const result: TorrentFilterForm = {
    site: [],
    season: [],
    freeState: [],
    videoCode: [],
    edition: [],
    resolution: [],
    releaseGroup: [],
    subtitle: [],
  }

  for (const dim of TORRENT_FILTER_DIMENSIONS) {
    const set = new Set<string>()
    for (const item of items) {
      if (!matchesTorrentFilters(item, filterForm, dim)) continue
      for (const val of getDimensionValues(dim, item)) set.add(val)
    }
    for (const sel of filterForm[dim] || []) {
      set.add(sel)
    }
    const list = Array.from(set)
    result[dim] = dim === 'season' ? sortSeasonFilterOptions(list) : list
  }

  return result
}

function toSafeTimestamp(value?: string): number {
  if (!value) return 0
  const trimmed = value.trim()
  if (!trimmed) return 0
  const parsed = Date.parse(trimmed)
  if (Number.isFinite(parsed)) return parsed
  const normalized = Date.parse(trimmed.replace(' ', 'T'))
  return Number.isFinite(normalized) ? normalized : 0
}

export function compareTorrentContexts(
  a: SearchResultContext,
  b: SearchResultContext,
  sortField: TorrentSortField,
  sortOrder: TorrentSortOrder,
): number {
  const factor = sortOrder === 'asc' ? 1 : -1
  const infoA = a.torrent_info
  const infoB = b.torrent_info
  let cmp = 0
  switch (sortField) {
    case 'site':
      cmp = (infoA?.site_name || '').localeCompare(infoB?.site_name || '')
      break
    case 'size':
      cmp = (infoA?.size || 0) - (infoB?.size || 0)
      break
    case 'seeder':
      cmp = (infoA?.seeders || 0) - (infoB?.seeders || 0)
      break
    case 'publishTime':
      cmp = toSafeTimestamp(infoA?.pubdate) - toSafeTimestamp(infoB?.pubdate)
      break
    case 'default':
    default: {
      const scoreA = a.filter_trace?.encoded_priority ?? infoA?.pri_order ?? 0
      const scoreB = b.filter_trace?.encoded_priority ?? infoB?.pri_order ?? 0
      cmp = scoreA - scoreB
      if (cmp === 0) cmp = (infoA?.seeders || 0) - (infoB?.seeders || 0)
      break
    }
  }
  return cmp * factor
}

export function filterAndSortTorrents(
  items: SearchResultContext[],
  filterForm: TorrentFilterForm,
  sortField: TorrentSortField,
  sortOrder: TorrentSortOrder,
): SearchResultContext[] {
  const matched = items.filter(item => matchesTorrentFilters(item, filterForm))
  return [...matched].sort((a, b) => compareTorrentContexts(a, b, sortField, sortOrder))
}

export function getTorrentUniqueKey(ctx: SearchResultContext, fallbackIdx: number): string {
  const t = ctx.torrent_info
  return t.enclosure || t.page_url || `${t.site_name || 'site'}::${t.title || 'item'}::${t.size || 0}::${fallbackIdx}`
}

/**
 * 卡片视图分组聚合：同媒体名/分辨率/质量/制作组/季集/体积自动折叠到主卡 `more[]` 中。
 */
export function groupTorrentsForCards(sortedItems: SearchResultContext[]): GroupedTorrentCard[] {
  const groupMap = new Map<string, SearchResultContext[]>()
  for (const item of sortedItems) {
    const title = getTorrentMediaTitle(item)
    const pix = item.meta_info?.resource_pix || ''
    const edition = getEditionLabel(item.meta_info)
    const team = getTorrentTeam(item.meta_info)
    const se = item.meta_info?.season_episode || ''
    const size = item.torrent_info?.size || 0
    // 只有至少具备体积和片名时按同源聚合；避免把未知元数据的不同种子误并
    const key = size > 1 && (pix || edition || team || se)
      ? `${title}_${pix}_${edition}_${team}_${se}_${size}`
      : `${title}_${item.torrent_info?.site_name || ''}_${item.torrent_info?.title || ''}_${size}_${groupMap.size}`

    const existing = groupMap.get(key)
    if (existing) {
      existing.push(item)
    } else {
      groupMap.set(key, [item])
    }
  }

  return Array.from(groupMap.entries()).map(([key, list]) => ({
    key,
    primary: list[0],
    more: list.slice(1),
  }))
}
