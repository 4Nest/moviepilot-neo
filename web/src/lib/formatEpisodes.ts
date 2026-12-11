export interface EpisodeRangeResult {
  short: string
  full: string
}

export interface FormatEpisodeNumbersOptions {
  /** 最多保留多少个连续区间段，超出后截断为「前 N 段 等 M 集」，默认 2 */
  maxSegments?: number
  /** 集数前缀，默认 'E' */
  prefix?: string
}

export interface FormatEpisodeStringOptions {
  /** 最多保留多少个连续区间段，默认 2 */
  maxSegments?: number
}

const EN_DASH = '–'
const MAX_EXPAND_RANGE = 2000

function padTwo(n: number): string {
  return String(n).padStart(2, '0')
}

function buildContiguousSegments(sortedPositive: number[], prefix: string): string[] {
  if (sortedPositive.length === 0) return []
  const fmt = (n: number) => `${prefix}${padTwo(n)}`
  const segments: string[] = []

  let start = sortedPositive[0]
  let end = sortedPositive[0]
  for (let i = 1; i < sortedPositive.length; i += 1) {
    const cur = sortedPositive[i]
    if (cur === end + 1) {
      end = cur
    } else {
      segments.push(end > start ? `${fmt(start)}${EN_DASH}${fmt(end)}` : fmt(start))
      start = cur
      end = cur
    }
  }
  segments.push(end > start ? `${fmt(start)}${EN_DASH}${fmt(end)}` : fmt(start))
  return segments
}

/**
 * 将有序或无序的集数数组智能合并为连续区间字符串。
 * 示例：
 * - [1..52] → { short: 'E01–E52', full: 'E01–E52' }
 * - [1,2,3,5,7,8,9] (maxSegments=2) → { short: 'E01–E03, E05 等 7 集', full: 'E01–E03, E05, E07–E09' }
 */
export function formatEpisodeNumbersRange(
  episodes: number[],
  opts?: FormatEpisodeNumbersOptions,
): EpisodeRangeResult {
  if (!Array.isArray(episodes) || episodes.length === 0) {
    return { short: '', full: '' }
  }

  const maxSegments =
    typeof opts?.maxSegments === 'number' && Number.isFinite(opts.maxSegments) && opts.maxSegments > 0
      ? Math.trunc(opts.maxSegments)
      : 2
  const prefix = opts?.prefix !== undefined ? opts.prefix : 'E'

  const unique = new Set<number>()
  for (const val of episodes) {
    if (typeof val === 'number' && Number.isFinite(val)) {
      unique.add(Math.trunc(val))
    }
  }
  if (unique.size === 0) {
    return { short: '', full: '' }
  }

  const sorted = Array.from(unique).sort((a, b) => a - b)
  const positive = sorted.filter(n => n > 0)
  if (positive.length === 0) {
    if (sorted.includes(0)) {
      return { short: '正片', full: '正片' }
    }
    return { short: '', full: '' }
  }

  const segments = buildContiguousSegments(positive, prefix)
  const full = segments.join(', ')
  const short =
    segments.length <= maxSegments
      ? full
      : `${segments.slice(0, maxSegments).join(', ')} 等 ${positive.length} 集`

  return { short, full }
}

interface ParsedEpisodeToken {
  season?: number
  episodes: number[]
}

const SINGLE_OR_RANGE_TOKEN_RE =
  /^(?:S(\d+)\s*)?(?:EP?|#)?(\d+)(?:\s*[-–~]\s*(?:S\d+\s*)?(?:EP?|#)?(\d+))?$/i

function parseEpisodeToken(token: string): ParsedEpisodeToken | null {
  const m = SINGLE_OR_RANGE_TOKEN_RE.exec(token.trim())
  if (!m) return null
  const season = m[1] !== undefined ? Number.parseInt(m[1], 10) : undefined
  const start = Number.parseInt(m[2], 10)
  const end = m[3] !== undefined ? Number.parseInt(m[3], 10) : start
  if (!Number.isFinite(start) || !Number.isFinite(end) || start <= 0 || end <= 0) {
    return null
  }
  const low = Math.min(start, end)
  const high = Math.max(start, end)
  if (high - low > MAX_EXPAND_RANGE) return null

  const episodes: number[] = []
  for (let ep = low; ep <= high; ep += 1) {
    episodes.push(ep)
  }
  return { season, episodes }
}

/**
 * 解析逗号分隔的超长集数串并压缩为连续区间。
 * 示例：
 * - "E01,E02,...,E52" → { short: 'E01–E52', full: 'E01–E52' }
 * - "S01E01,E02,...,E52" → { short: 'S01 E01–E52', full: 'S01 E01–E52' }
 * - 非逗号列表（如 "E01" / "E01-E10" / "S01E09"）原样轻量返回。
 */
export function formatEpisodeStringRange(
  raw: string,
  opts?: FormatEpisodeStringOptions,
): EpisodeRangeResult {
  const trimmed = typeof raw === 'string' ? raw.trim() : ''
  if (!trimmed) return { short: '', full: '' }

  // 非逗号分隔串直接原样轻量返回
  if (!trimmed.includes(',') && !trimmed.includes('，')) {
    return { short: trimmed, full: trimmed }
  }

  const maxSegments =
    typeof opts?.maxSegments === 'number' && Number.isFinite(opts.maxSegments) && opts.maxSegments > 0
      ? Math.trunc(opts.maxSegments)
      : 2

  const tokens = trimmed
    .split(/[,，]+/)
    .map(t => t.trim())
    .filter(Boolean)

  if (tokens.length === 0) return { short: '', full: '' }

  // 逐项尝试解析为「可选季号 + 集号列表」；若遇到无法识别的特殊标记则回退为安全的文本截断
  const seasonBuckets = new Map<string, number[]>()
  const seasonOrder: string[] = []
  let inheritedSeason: number | undefined
  let allParsed = true

  for (const token of tokens) {
    const parsed = parseEpisodeToken(token)
    if (!parsed) {
      allParsed = false
      break
    }
    if (parsed.season !== undefined) {
      inheritedSeason = parsed.season
    }
    const seasonKey = inheritedSeason !== undefined ? `S${padTwo(inheritedSeason)}` : ''
    let list = seasonBuckets.get(seasonKey)
    if (!list) {
      list = []
      seasonBuckets.set(seasonKey, list)
      seasonOrder.push(seasonKey)
    }
    list.push(...parsed.episodes)
  }

  if (!allParsed) {
    const dedup = Array.from(new Set(tokens))
    const full = dedup.join(', ')
    const short =
      dedup.length <= maxSegments
        ? full
        : `${dedup.slice(0, maxSegments).join(', ')} 等 ${dedup.length} 项`
    return { short, full }
  }

  // 单一季（或无季号）：复用 formatEpisodeNumbersRange 并附带季号前缀
  if (seasonOrder.length === 1) {
    const seasonKey = seasonOrder[0]
    const nums = seasonBuckets.get(seasonKey) || []
    const range = formatEpisodeNumbersRange(nums, { maxSegments, prefix: 'E' })
    if (!range.short) return { short: trimmed, full: trimmed }
    if (!seasonKey) return range
    return {
      short: `${seasonKey} ${range.short}`,
      full: `${seasonKey} ${range.full}`,
    }
  }

  // 跨季逗号列表：按季分别生成区间段再统一限段截断
  const labeledSegments: string[] = []
  let totalUniqueCount = 0

  for (const seasonKey of seasonOrder) {
    const nums = seasonBuckets.get(seasonKey) || []
    const uniqueSorted = Array.from(new Set(nums)).sort((a, b) => a - b)
    totalUniqueCount += uniqueSorted.length
    const segs = buildContiguousSegments(uniqueSorted, 'E')
    for (const seg of segs) {
      labeledSegments.push(seasonKey ? `${seasonKey} ${seg}` : seg)
    }
  }

  const full = labeledSegments.join(', ')
  const short =
    labeledSegments.length <= maxSegments
      ? full
      : `${labeledSegments.slice(0, maxSegments).join(', ')} 等 ${totalUniqueCount} 集`

  return { short, full }
}
