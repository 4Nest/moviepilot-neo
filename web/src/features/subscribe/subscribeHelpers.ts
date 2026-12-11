import type { SubscribeItem } from '@/lib/api/types'
import { extractUserNote, getSubscribeProgress, getSubscribeStateMeta } from './normalizeSubscribe'

export type SubscribeMediaTypeFilter = 'all' | '电影' | '电视剧'
export type SubscribeStateFilter = 'all' | 'R' | 'H' | 'S' | 'P' | 'completed'
export type SubscribeSortKey = 'last_update' | 'date' | 'lack_episode'

export interface SubscribeFilterOptions {
  mediaType: SubscribeMediaTypeFilter
  state: SubscribeStateFilter
  keyword: string
  sortBy: SubscribeSortKey
}

export interface BestVersionProgressSegments {
  isDualSegment: boolean
  downloadedPercent: number
  washedPercent: number
}

function toTimestampMs(raw?: string | null): number {
  if (!raw) return 0
  const ts = Date.parse(raw)
  if (Number.isFinite(ts)) return ts
  const normalized = Date.parse(raw.replace(' ', 'T'))
  return Number.isFinite(normalized) ? normalized : 0
}

/**
 * 格式化剧集季号（电影返回空串，S0 显示「特别篇」，S1+ 显示 `S01`）。
 */
export function formatSeasonBadge(season?: number | null, type?: string): string {
  if (type === '电影') return ''
  if (season === undefined || season === null) return ''
  if (season === 0) return '特别篇'
  if (season > 0) return `S${String(season).padStart(2, '0')}`
  return ''
}

/**
 * 计算订阅卡底边进度条单段 / 洗版双段百分比：
 * - 电视剧开启洗版时：buffer 段 = 已下载占比，model 段 = 已洗版完成占比（取 completed_episode 或待机态 100%）。
 * - 其余场景：单段绿。
 */
export function getBestVersionProgressSegments(sub: SubscribeItem): BestVersionProgressSegments {
  const progress = getSubscribeProgress(sub)
  const downloadedPercent = Math.round(progress.percent)
  const isTv = sub.type !== '电影'
  const isBestVersion = Boolean(sub.best_version) && isTv

  if (!isBestVersion || progress.total <= 0) {
    return {
      isDualSegment: false,
      downloadedPercent,
      washedPercent: downloadedPercent,
    }
  }

  const washedCount =
    typeof sub.completed_episode === 'number' && Number.isFinite(sub.completed_episode)
      ? Math.max(0, Math.min(progress.total, Math.trunc(sub.completed_episode)))
      : 0
  const washedPercent = Math.min(downloadedPercent, Math.round((washedCount / progress.total) * 100))

  return {
    isDualSegment: true,
    downloadedPercent,
    washedPercent,
  }
}

/**
 * 解析订阅对应的站内媒体详情路由。
 */
export function resolveSubscribeMediaRoute(sub: SubscribeItem): string {
  const mediaType = encodeURIComponent(sub.type || '电视剧')
  if (sub.tmdbid) return `/media/tmdb:${sub.tmdbid}?type=${mediaType}`
  if (sub.doubanid) return `/media/douban:${sub.doubanid}?type=${mediaType}`
  if (sub.bangumiid) return `/media/bangumi:${sub.bangumiid}?type=${mediaType}`
  if (sub.media_id) return `/media/${encodeURIComponent(sub.media_id)}?type=${mediaType}`
  return '/discover'
}

/**
 * 订阅列表多维筛选（媒体类型 / 5 态 + 已完成 / 关键词）与 3 维排序（更新时间 / 添加时间 / 缺集数）。
 */
export function filterAndSortSubscribes(
  items: SubscribeItem[],
  opts: SubscribeFilterOptions,
): SubscribeItem[] {
  const kw = opts.keyword.trim().toLowerCase()

  const filtered = items.filter(sub => {
    if (opts.mediaType !== 'all' && sub.type !== opts.mediaType) {
      return false
    }

    if (opts.state !== 'all') {
      const stateMeta = getSubscribeStateMeta(sub.state)
      if (opts.state === 'completed') {
        const progress = getSubscribeProgress(sub)
        const isCompleted =
          stateMeta.isHold ||
          (progress.total > 0 && progress.lack === 0 && progress.completed >= progress.total)
        if (!isCompleted) return false
      } else if (stateMeta.code !== opts.state) {
        return false
      }
    }

    if (kw) {
      const userNote = extractUserNote(sub).toLowerCase()
      const haystack = [
        sub.name,
        sub.keyword,
        sub.year,
        sub.username,
        sub.release_group,
        ...(sub.filter_groups || []),
        userNote,
      ]
        .filter(Boolean)
        .join(' ')
        .toLowerCase()
      if (!haystack.includes(kw)) return false
    }

    return true
  })

  return [...filtered].sort((a, b) => {
    if (opts.sortBy === 'date') {
      return toTimestampMs(b.date) - toTimestampMs(a.date)
    }
    if (opts.sortBy === 'lack_episode') {
      const lackA = getSubscribeProgress(a).lack
      const lackB = getSubscribeProgress(b).lack
      if (lackA !== lackB) return lackB - lackA
      return toTimestampMs(b.last_update || b.date) - toTimestampMs(a.last_update || a.date)
    }
    return toTimestampMs(b.last_update || b.date) - toTimestampMs(a.last_update || a.date)
  })
}

/**
 * 订阅选项常量（对齐旧版 MoviePilot-Neo `constants.ts`）。
 */
export const SUBSCRIBE_QUALITY_OPTIONS = [
  { value: '', label: '全部质量' },
  { value: 'Blu-?Ray.+VC-?1|Blu-?Ray.+AVC|UHD.+blu-?ray.+HEVC|MiniBD', label: '蓝光原盘' },
  { value: 'Remux', label: 'REMUX' },
  { value: 'Blu-?Ray', label: 'BluRay' },
  { value: 'UHD|UltraHD', label: 'UHD' },
  { value: 'WEB-?DL|WEB-?RIP', label: 'WEB-DL' },
  { value: 'HDTV', label: 'HDTV' },
  { value: '[Hx].?265|HEVC', label: 'H.265 / HEVC' },
  { value: '[Hx].?264|AVC', label: 'H.264 / AVC' },
]

export const SUBSCRIBE_RESOLUTION_OPTIONS = [
  { value: '', label: '全部分辨率' },
  { value: '4K|2160p|x2160', label: '4K / 2160p' },
  { value: '1080[pi]|x1080', label: '1080p' },
  { value: '720[pi]|x720', label: '720p' },
]

export const SUBSCRIBE_EFFECT_OPTIONS = [
  { value: '', label: '全部特效' },
  { value: 'Dolby[\\s.]+Vision|DOVI|[\\s.]+DV[\\s.]+', label: '杜比视界 (DoVi)' },
  { value: 'Dolby[\\s.]*\\+?Atmos|Atmos', label: '杜比全景声 (Atmos)' },
  { value: '[\\s.]+HDR[\\s.]+|HDR10|HDR10\\+', label: 'HDR / HDR10+' },
  { value: '[\\s.]+SDR[\\s.]+', label: 'SDR' },
]

export const SUBSCRIBE_VARIANT_TYPE_OPTIONS = [
  { value: 'Plus', label: '加更 (Plus)' },
  { value: 'Pure', label: '纯享 (Pure)' },
  { value: 'Special', label: '特辑 (Special)' },
  { value: 'Pilot', label: '先导 (Pilot)' },
  { value: 'Extra', label: '花絮 (Extra)' },
  { value: 'Egg', label: '彩蛋 (Egg)' },
  { value: 'SideStory', label: '番外 (SideStory)' },
  { value: 'Live', label: '直播 (Live)' },
  { value: 'Preview', label: '预告 (Preview)' },
  { value: 'Backstage', label: '幕后 (Backstage)' },
  { value: 'VIP', label: '会员版 (VIP)' },
]
