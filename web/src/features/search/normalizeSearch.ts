import type { FilterTrace, FilterTraceScoreItem, SearchResultContext } from '@/lib/api/types'

export interface RawFilterTraceItem {
  // Go domain.FilterTraceItem 真实字段
  layer?: string
  rule_id?: string
  label?: string
  delta?: number
  passed?: boolean
  reason?: string
  // 兼容别名
  stage?: string
  rule_name?: string
  matched?: boolean
  feature?: string
  matched_text?: string
}

export interface RawFilterDecision {
  passed?: boolean
  l1_passed?: boolean
  reject_reason?: string
  l1_reject_reasons?: string[]
  tier_index?: number
  l2_tier_index?: number
  tier_name?: string
  l2_tier?: string
  tier_count?: number
  l3_score?: number
  total_score?: number
  encoded_priority?: number
  per_episode_gb?: number | null
  traces?: RawFilterTraceItem[]
  score_breakdown?: FilterTraceScoreItem[]
  negated_features?: string[] | Record<string, boolean>
  existing_real_score?: number | null
  upgrade_delta?: number | null
}

function normalizeNegatedFeatures(raw: unknown): string[] {
  if (Array.isArray(raw)) {
    return raw.map(v => String(v || '').trim()).filter(Boolean)
  }
  if (raw && typeof raw === 'object') {
    return Object.entries(raw as Record<string, unknown>)
      .filter(([, v]) => Boolean(v))
      .map(([k]) => k)
  }
  return []
}

/**
 * 将 Go 后端真实 `domain.FilterDecision`（或既有 `FilterTrace`）无损归一化为前端统一 `FilterTrace` 账单。
 */
export function normalizeFilterTrace(
  raw?: RawFilterDecision | null,
  rawMeta?: Record<string, any> | null,
): FilterTrace | undefined {
  if (!raw || typeof raw !== 'object') return undefined

  const traces = Array.isArray(raw.traces) ? raw.traces : []
  const l1FailedTraces = traces.filter(t => {
    const layer = (t.layer || t.stage || '').toUpperCase()
    const ok = t.passed ?? t.matched ?? true
    return layer === 'L1' && !ok
  })

  const l1RejectReasons: string[] = Array.isArray(raw.l1_reject_reasons)
    ? [...raw.l1_reject_reasons]
    : []
  for (const t of l1FailedTraces) {
    const msg = t.reason || t.label || t.rule_name || t.rule_id
    if (msg && !l1RejectReasons.includes(msg)) l1RejectReasons.push(msg)
  }
  if (raw.reject_reason && !l1RejectReasons.includes(raw.reject_reason)) {
    l1RejectReasons.push(raw.reject_reason)
  }

  const l1Passed =
    typeof raw.l1_passed === 'boolean'
      ? raw.l1_passed
      : l1FailedTraces.length === 0 && (raw.passed === true || !raw.reject_reason)

  const scoreBreakdown: FilterTraceScoreItem[] = Array.isArray(raw.score_breakdown)
    ? raw.score_breakdown
    : traces
        .filter(t => {
          const layer = (t.layer || t.stage || '').toUpperCase()
          const matched = t.passed ?? t.matched ?? true
          return layer === 'L3' && (matched || (typeof t.delta === 'number' && t.delta !== 0))
        })
        .map(t => ({
          feature: t.rule_id || t.feature || t.rule_name || t.label || 'L3',
          label: t.label || t.rule_name || t.rule_id || '特征加权',
          delta: typeof t.delta === 'number' && Number.isFinite(t.delta) ? t.delta : 0,
          matched_text: t.matched_text || t.reason,
        }))

  const l3ScoreRaw = raw.l3_score ?? raw.total_score ?? 0
  const l3Score = typeof l3ScoreRaw === 'number' && Number.isFinite(l3ScoreRaw) ? l3ScoreRaw : 0
  const encodedRaw = raw.encoded_priority ?? 0
  const encodedPriority = typeof encodedRaw === 'number' && Number.isFinite(encodedRaw) ? encodedRaw : 0

  const negated = normalizeNegatedFeatures(raw.negated_features ?? rawMeta?.negated_features)

  return {
    passed: Boolean(raw.passed),
    l1_passed: l1Passed,
    l1_reject_reasons: l1RejectReasons.length > 0 ? l1RejectReasons : undefined,
    l2_tier: raw.l2_tier || raw.tier_name || undefined,
    l2_tier_index: raw.l2_tier_index ?? raw.tier_index,
    l3_score: l3Score,
    encoded_priority: encodedPriority,
    per_episode_gb: raw.per_episode_gb ?? null,
    score_breakdown: scoreBreakdown,
    negated_features: negated.length > 0 ? negated : undefined,
    existing_real_score: raw.existing_real_score ?? null,
    upgrade_delta: raw.upgrade_delta ?? null,
  }
}

function stripHtmlTags(text: string): string {
  return text
    .replace(/<(script|style)\b[^>]*>[\s\S]*?<\/\1>/gi, ' ')
    .replace(/<!--[\s\S]*?-->/g, ' ')
    .replace(/<\/?[a-z][a-z0-9]*(?:\s[^<>]*)?\/?>/gi, ' ')
}

function decodeHtmlEntities(text: string): string {
  return text
    .replace(/&nbsp;/gi, ' ')
    .replace(/&amp;/gi, '&')
    .replace(/&lt;/gi, '<')
    .replace(/&gt;/gi, '>')
    .replace(/&quot;/gi, '"')
    .replace(/&#39;|&apos;/gi, "'")
    .replace(/&#x([0-9a-f]+);/gi, (_, hex) => {
      const cp = Number.parseInt(hex, 16)
      return Number.isFinite(cp) && cp > 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : ''
    })
    .replace(/&#(\d+);/g, (_, dec) => {
      const cp = Number.parseInt(dec, 10)
      return Number.isFinite(cp) && cp > 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : ''
    })
}

/**
 * 轻量纯文本清洗：剥离 RSS/站点副标题中的原始及二次实体编码 HTML 标签（如动漫花园 <p><img> 与 &lt;p&gt;&lt;a&gt;），
 * 保留中文尖括号等正常文本且零 XSS 风险。
 */
export function stripHtmlSummary(raw?: string | null): string {
  if (!raw || typeof raw !== 'string') return ''
  if (!raw.includes('<') && !raw.includes('&')) return raw.trim()
  let cur = stripHtmlTags(raw)
  // 最多两轮「实体解码 -> 剥离 HTML 标签」以彻底收敛 &lt;p&gt; / &amp;lt;a&amp;gt; 等二次编码
  for (let i = 0; i < 2; i += 1) {
    const next = stripHtmlTags(decodeHtmlEntities(cur))
    if (next === cur) break
    cur = next
  }
  return cur.replace(/\s+/g, ' ').trim()
}

/**
 * 归一化后端 SSE / 缓存返回的搜索结果项（兼容 `filter_decision` 与 `filter_trace`，并容错缺失的 `meta_info`/`media_info`）。
 */
export function normalizeSearchContext(raw: any): SearchResultContext {
  const meta = raw?.meta_info && typeof raw.meta_info === 'object' ? raw.meta_info : {}
  const media = raw?.media_info && typeof raw.media_info === 'object' ? raw.media_info : {}
  const rawTorrent = raw?.torrent_info && typeof raw.torrent_info === 'object' ? raw.torrent_info : { size: 0, seeders: 0, peers: 0 }
  const torrent =
    typeof rawTorrent.description === 'string'
      ? { ...rawTorrent, description: stripHtmlSummary(rawTorrent.description) }
      : rawTorrent
  const trace = normalizeFilterTrace(raw?.filter_trace || raw?.filter_decision, meta)

  return {
    meta_info: meta,
    media_info: media,
    torrent_info: torrent,
    filter_trace: trace,
  }
}

export interface SearchProgressState {
  percent: number
  text: string
  sites: Array<{ site_name: string; status: 'pending' | 'done' | 'error'; count: number }>
}

/**
 * 归一化后端 SSE `progress` 帧（兼容 `payload.progress` 与 `payload.percent` 及单站 `payload.site` 增量更新）。
 */
export function normalizeSearchProgress(payload: any, prev: SearchProgressState): SearchProgressState {
  const rawPct = payload?.progress ?? payload?.percent
  const percent =
    typeof rawPct === 'number' && Number.isFinite(rawPct) ? Math.max(0, Math.min(100, rawPct)) : prev.percent || 45

  let sites = prev.sites
  if (Array.isArray(payload?.sites) && payload.sites.length > 0) {
    sites = payload.sites.map((s: any) => ({
      site_name: String(s?.site_name || s?.domain || '').trim() || '未知站点',
      status: s?.status === 'error' ? 'error' : s?.status === 'done' ? 'done' : 'pending',
      count: typeof s?.count === 'number' && Number.isFinite(s.count) ? s.count : 0,
    }))
  } else if (typeof payload?.site === 'string' && payload.site.trim()) {
    const name = payload.site.trim()
    const count = typeof payload.total === 'number' && Number.isFinite(payload.total) ? payload.total : 0
    const next = [...prev.sites]
    const idx = next.findIndex(s => s.site_name === name)
    const entry = { site_name: name, status: 'done' as const, count }
    if (idx >= 0) next[idx] = entry
    else next.push(entry)
    sites = next
  }

  return {
    percent,
    text: payload?.text || payload?.message || prev.text || '正在聚搜与 L1-L3 评分...',
    sites,
  }
}
