import type {
  CandidateDecisionOutcome,
  SubscribeCalendarItem,
  SubscribeItem,
} from '@/lib/api/types'

export type SubscribeStateCode = 'N' | 'R' | 'H' | 'S' | 'P'
export type SubscribeStatusDot = 'ok' | 'warn' | 'err' | 'accent' | 'idle'
export type SubscribeBadgeTone = 'neutral' | 'accent' | 'ok' | 'warn' | 'err'

export interface SubscribeStateMeta {
  code: SubscribeStateCode
  label: string
  dot: SubscribeStatusDot
  pulse: boolean
  badgeTone: SubscribeBadgeTone
  badgeText?: string
  isNew: boolean
  isRunning: boolean
  isHold: boolean
  isPaused: boolean
  isPending: boolean
}

export interface OutcomeMeta {
  text: string
  tone: SubscribeBadgeTone
  canForceRelease: boolean
}

export interface NormalizedDecisionTrace {
  stage: string
  rule: string
  rule_id?: string
  delta?: number
  passed?: boolean
  reason?: string
}

export interface NormalizedDecisionCandidate {
  candidate_id: string
  title: string
  description?: string
  site_name: string
  site_domain?: string
  enclosure?: string
  page_url?: string
  info_hash?: string
  size: number
  seeders: number
  episodes: number[]
  is_season_pack: boolean
  outcome: CandidateDecisionOutcome
  reason: string
  tier_name?: string
  l3_score?: number
  encoded_priority?: number
  existing_score?: number
  traces: NormalizedDecisionTrace[]
}

export interface NormalizedDecisionRound {
  round_id: string
  trigger: string
  timestamp: string
  total_found: number
  selected_count: number
  rejected_l1_count: number
  rejected_blacklist_count: number
  covered_inflight_count: number
  covered_existing_count: number
  delta_insufficient_count: number
  folded_by_season_pack_count: number
  season_pack_used: boolean
  skip_reason?: string
  summary_reason?: string
  trace_id?: string
  candidates: NormalizedDecisionCandidate[]
}

export interface NormalizedDecisionHistory {
  rounds: NormalizedDecisionRound[]
  latest: NormalizedDecisionRound | null
  holdMode: boolean
}

export interface RoundStatBuckets {
  totalFound: number
  selectedCount: number
  rejectedCount: number
  skippedCount: number
}

export interface SubscribeProgress {
  total: number
  completed: number
  lack: number
  percent: number
}

export interface NextAirInfo {
  nextAirDate?: string
  countdownDays?: number
  nextAirEpisode?: number
}

function toFiniteInt(val: unknown, fallback = 0): number {
  if (typeof val === 'number' && Number.isFinite(val)) return Math.trunc(val)
  if (typeof val === 'string' && val.trim() !== '') {
    const parsed = Number(val)
    if (Number.isFinite(parsed)) return Math.trunc(parsed)
  }
  return fallback
}

function toOptionalFiniteNumber(val: unknown): number | undefined {
  if (typeof val === 'number' && Number.isFinite(val)) return val
  if (typeof val === 'string' && val.trim() !== '') {
    const parsed = Number(val)
    if (Number.isFinite(parsed)) return parsed
  }
  return undefined
}

function toNonEmptyString(val: unknown): string | undefined {
  if (typeof val !== 'string') return undefined
  const trimmed = val.trim()
  return trimmed.length > 0 ? trimmed : undefined
}

function toNumberArray(val: unknown): number[] {
  if (!Array.isArray(val)) return []
  const seen = new Set<number>()
  for (const item of val) {
    const n = toOptionalFiniteNumber(item)
    if (n !== undefined) {
      seen.add(Math.trunc(n))
    }
  }
  return Array.from(seen).sort((a, b) => a - b)
}

/**
 * 统一订阅状态机：严格对齐 Go 后端 SubscribeChain 状态码（N / R / H / S / P）。
 */
export function getSubscribeStateMeta(state?: string | null): SubscribeStateMeta {
  const normalized = typeof state === 'string' ? state.trim().toUpperCase() : ''
  switch (normalized) {
    case 'N':
      return {
        code: 'N',
        label: '新建',
        dot: 'accent',
        pulse: false,
        badgeTone: 'accent',
        badgeText: '新建',
        isNew: true,
        isRunning: false,
        isHold: false,
        isPaused: false,
        isPending: false,
      }
    case 'H':
      return {
        code: 'H',
        label: '完结洗版待机',
        dot: 'warn',
        pulse: false,
        badgeTone: 'warn',
        badgeText: '完结洗版待机',
        isNew: false,
        isRunning: false,
        isHold: true,
        isPaused: false,
        isPending: false,
      }
    case 'S':
      return {
        code: 'S',
        label: '已暂停',
        dot: 'idle',
        pulse: false,
        badgeTone: 'neutral',
        badgeText: '已暂停',
        isNew: false,
        isRunning: false,
        isHold: false,
        isPaused: true,
        isPending: false,
      }
    case 'P':
      return {
        code: 'P',
        label: '待定',
        dot: 'idle',
        pulse: false,
        badgeTone: 'neutral',
        badgeText: '待定',
        isNew: false,
        isRunning: false,
        isHold: false,
        isPaused: false,
        isPending: true,
      }
    case 'R':
    default:
      return {
        code: 'R',
        label: '订阅中',
        dot: 'ok',
        pulse: true,
        badgeTone: 'ok',
        isNew: false,
        isRunning: true,
        isHold: false,
        isPaused: false,
        isPending: false,
      }
  }
}

/**
 * 暂停/恢复按钮目标状态：严格在 S（已暂停）↔ R（订阅中）之间切换。
 */
export function getNextToggleState(state?: string | null): 'S' | 'R' {
  return getSubscribeStateMeta(state).isPaused ? 'R' : 'S'
}

/**
 * 映射全部后端候选决策结果 outcome 文案、色调与是否允许手动强制放行。
 */
export function getOutcomeMeta(outcome?: string | null): OutcomeMeta {
  const key = typeof outcome === 'string' ? outcome.trim().toLowerCase() : ''
  switch (key) {
    case 'selected':
      return { text: '已选中下载', tone: 'ok', canForceRelease: false }
    case 'forced':
      return { text: '已手动强放', tone: 'ok', canForceRelease: false }
    case 'rejected_l1':
    case 'l1_rejected':
      return { text: 'L1 门槛淘汰', tone: 'err', canForceRelease: true }
    case 'rejected_blacklisted':
      return { text: '坏种黑名单', tone: 'err', canForceRelease: true }
    case 'rejected_variant':
      return { text: '变体拦截', tone: 'err', canForceRelease: true }
    case 'rejected_inflight':
    case 'inflight_covered':
      return { text: '在途占坑', tone: 'accent', canForceRelease: true }
    case 'rejected_existing':
    case 'existing_better':
      return { text: '已入库覆盖', tone: 'neutral', canForceRelease: true }
    case 'rejected_delta':
    case 'delta_insufficient':
      return { text: '洗版分差不足', tone: 'warn', canForceRelease: true }
    case 'folded_by_pack':
      return { text: '全季包折叠', tone: 'accent', canForceRelease: true }
    default:
      return { text: outcome?.trim() || '未知裁决', tone: 'neutral', canForceRelease: true }
  }
}

export function getTriggerLabel(trigger?: string | null): string {
  const key = typeof trigger === 'string' ? trigger.trim().toLowerCase() : ''
  switch (key) {
    case 'immediate':
    case 'new_sub':
      return '新建首搜'
    case 'rss':
      return 'RSS 直推'
    case 'schedule':
    case 'scheduled':
    case 'calendar':
    case 'cron':
      return '定时补搜'
    case 'manual':
      return '手动补搜'
    case 'force_approve':
      return '手动强放'
    default:
      return trigger?.trim() || '决策轮次'
  }
}

function mapLegacyStageToOutcome(rawStage: unknown): CandidateDecisionOutcome {
  const key = typeof rawStage === 'string' ? rawStage.trim().toLowerCase() : ''
  switch (key) {
    case 'selected':
      return 'selected'
    case 'forced':
      return 'forced'
    case 'l1_rejected':
      return 'rejected_l1'
    case 'inflight_covered':
      return 'rejected_inflight'
    case 'existing_better':
      return 'rejected_existing'
    case 'delta_insufficient':
      return 'rejected_delta'
    default:
      return (key || 'rejected_existing') as CandidateDecisionOutcome
  }
}

function normalizeCandidateTraces(rawTraces: unknown): NormalizedDecisionTrace[] {
  if (!Array.isArray(rawTraces)) return []
  return rawTraces
    .filter(item => item && typeof item === 'object')
    .map(item => {
      const rec = item as Record<string, unknown>
      const stage = toNonEmptyString(rec.stage) || toNonEmptyString(rec.layer) || 'L3'
      const ruleId = toNonEmptyString(rec.rule_id)
      const rule =
        toNonEmptyString(rec.rule) ||
        toNonEmptyString(rec.label) ||
        toNonEmptyString(rec.rule_name) ||
        ruleId ||
        '规则校验'
      const delta = toOptionalFiniteNumber(rec.delta)
      const passed =
        typeof rec.passed === 'boolean'
          ? rec.passed
          : typeof rec.matched === 'boolean'
            ? rec.matched
            : undefined
      const reason = toNonEmptyString(rec.reason)
      return {
        stage,
        rule,
        rule_id: ruleId,
        delta,
        passed,
        reason,
      }
    })
}

function normalizeCandidate(raw: unknown, idx: number, roundId: string): NormalizedDecisionCandidate | null {
  if (!raw || typeof raw !== 'object') return null
  const rec = raw as Record<string, unknown>
  const torrentInfo =
    rec.torrent_info && typeof rec.torrent_info === 'object'
      ? (rec.torrent_info as Record<string, unknown>)
      : undefined
  const outcome = toNonEmptyString(rec.outcome)
    ? (toNonEmptyString(rec.outcome) as CandidateDecisionOutcome)
    : mapLegacyStageToOutcome(rec.stage)

  const title = toNonEmptyString(rec.title) || toNonEmptyString(torrentInfo?.title) || `候选 #${idx + 1}`
  const candidateId = toNonEmptyString(rec.candidate_id) || `${roundId}-c${idx}`
  const siteName = toNonEmptyString(rec.site_name) || toNonEmptyString(torrentInfo?.site_name) || '未知站点'

  return {
    candidate_id: candidateId,
    title,
    description: toNonEmptyString(rec.description) || toNonEmptyString(torrentInfo?.description),
    site_name: siteName,
    site_domain: toNonEmptyString(rec.site_domain),
    enclosure: toNonEmptyString(rec.enclosure) || toNonEmptyString(torrentInfo?.enclosure),
    page_url: toNonEmptyString(rec.page_url) || toNonEmptyString(torrentInfo?.page_url),
    info_hash: toNonEmptyString(rec.info_hash),
    size: toFiniteInt(rec.size ?? torrentInfo?.size, 0),
    seeders: toFiniteInt(rec.seeders ?? torrentInfo?.seeders, 0),
    episodes: toNumberArray(rec.episodes),
    is_season_pack: Boolean(rec.is_season_pack),
    outcome,
    reason: toNonEmptyString(rec.reason) || '',
    tier_name: toNonEmptyString(rec.tier_name) || toNonEmptyString(rec.l2_tier),
    l3_score: toOptionalFiniteNumber(rec.l3_score),
    encoded_priority: toOptionalFiniteNumber(rec.encoded_priority),
    existing_score: toOptionalFiniteNumber(rec.existing_score),
    traces: normalizeCandidateTraces(rec.traces),
  }
}

function normalizeRound(raw: unknown, idx: number): NormalizedDecisionRound | null {
  if (!raw || typeof raw !== 'object') return null
  const rec = raw as Record<string, unknown>
  const roundId = toNonEmptyString(rec.round_id) || `round-${idx}`
  const rawCands = Array.isArray(rec.candidates) ? rec.candidates : []
  const candidates = rawCands
    .map((c, cIdx) => normalizeCandidate(c, cIdx, roundId))
    .filter((c): c is NormalizedDecisionCandidate => c !== null)

  return {
    round_id: roundId,
    trigger: toNonEmptyString(rec.trigger) || 'manual',
    timestamp: toNonEmptyString(rec.timestamp) || toNonEmptyString(rec.updated_at) || '',
    total_found: toFiniteInt(rec.total_found, candidates.length),
    selected_count: toFiniteInt(rec.selected_count, 0),
    rejected_l1_count: toFiniteInt(rec.rejected_l1_count, 0),
    rejected_blacklist_count: toFiniteInt(rec.rejected_blacklist_count, 0),
    covered_inflight_count: toFiniteInt(rec.covered_inflight_count, 0),
    covered_existing_count: toFiniteInt(rec.covered_existing_count, 0),
    delta_insufficient_count: toFiniteInt(rec.delta_insufficient_count, 0),
    folded_by_season_pack_count: toFiniteInt(rec.folded_by_season_pack_count, 0),
    season_pack_used: Boolean(rec.season_pack_used),
    skip_reason: toNonEmptyString(rec.skip_reason),
    summary_reason: toNonEmptyString(rec.reason),
    trace_id: toNonEmptyString(rec.trace_id),
    candidates,
  }
}

function parseTimestampMs(ts: string): number {
  if (!ts) return Number.NaN
  return Date.parse(ts)
}

/**
 * 完整归一化决策追踪卡：同时兼容 Go 后端 `rounds[]` 历史结构与旧扁平 `SubscribeDecisionSummary` 结构，
 * 返回按最新轮次排最前的完整历史轮次列表。
 */
export function normalizeDecisionHistory(raw: unknown): NormalizedDecisionHistory {
  const empty: NormalizedDecisionHistory = {
    rounds: [],
    latest: null,
    holdMode: false,
  }
  if (!raw) return empty

  let obj: unknown = raw
  if (typeof obj === 'string') {
    const trimmed = obj.trim()
    if (!trimmed) return empty
    try {
      obj = JSON.parse(trimmed)
    } catch {
      return empty
    }
  }
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return empty

  const rec = obj as Record<string, unknown>

  // 新结构：{ rounds: DecisionRoundSummary[], hold_mode? }
  if (Array.isArray(rec.rounds)) {
    const indexed = rec.rounds
      .map((item, idx) => ({ round: normalizeRound(item, idx), idx }))
      .filter((entry): entry is { round: NormalizedDecisionRound; idx: number } => entry.round !== null)

    // 按时间戳降序排列；无时间戳或时间戳相同时按原始追加顺序倒序（最新追加的排最前）
    indexed.sort((a, b) => {
      const ta = parseTimestampMs(a.round.timestamp)
      const tb = parseTimestampMs(b.round.timestamp)
      const aValid = Number.isFinite(ta)
      const bValid = Number.isFinite(tb)
      if (aValid && bValid && ta !== tb) return tb - ta
      return b.idx - a.idx
    })

    const rounds = indexed.map(entry => entry.round)
    return {
      rounds,
      latest: rounds[0] ?? null,
      holdMode: Boolean(rec.hold_mode),
    }
  }

  // 旧扁平结构：{ searched, matched, downloaded, l1_rejected, inflight_covered, delta_insufficient, candidates, ... }
  const hasLegacySignal =
    rec.searched !== undefined ||
    rec.downloaded !== undefined ||
    rec.matched !== undefined ||
    rec.l1_rejected !== undefined ||
    rec.inflight_covered !== undefined ||
    rec.delta_insufficient !== undefined ||
    Array.isArray(rec.candidates) ||
    toNonEmptyString(rec.reason) !== undefined ||
    toNonEmptyString(rec.skip_reason) !== undefined

  if (!hasLegacySignal) {
    return {
      rounds: [],
      latest: null,
      holdMode: Boolean(rec.hold_mode),
    }
  }

  const roundId = toNonEmptyString(rec.trace_id) || 'legacy-round-0'
  const rawCands = Array.isArray(rec.candidates) ? rec.candidates : []
  const candidates = rawCands
    .map((c, idx) => normalizeCandidate(c, idx, roundId))
    .filter((c): c is NormalizedDecisionCandidate => c !== null)

  const legacyRound: NormalizedDecisionRound = {
    round_id: roundId,
    trigger: toNonEmptyString(rec.trigger) || 'manual',
    timestamp: toNonEmptyString(rec.updated_at) || toNonEmptyString(rec.timestamp) || '',
    total_found: toFiniteInt(rec.searched, candidates.length),
    selected_count: toFiniteInt(rec.downloaded, 0),
    rejected_l1_count: toFiniteInt(rec.l1_rejected, 0),
    rejected_blacklist_count: 0,
    covered_inflight_count: toFiniteInt(rec.inflight_covered, 0),
    covered_existing_count: 0,
    delta_insufficient_count: toFiniteInt(rec.delta_insufficient, 0),
    folded_by_season_pack_count: 0,
    season_pack_used: false,
    skip_reason: toNonEmptyString(rec.skip_reason),
    summary_reason: toNonEmptyString(rec.reason),
    trace_id: toNonEmptyString(rec.trace_id),
    candidates,
  }

  return {
    rounds: [legacyRound],
    latest: legacyRound,
    holdMode: Boolean(rec.hold_mode),
  }
}

/**
 * 决策追踪卡 4 格统计口径：
 * 搜到 / 选中下载 / L1 与黑名单淘汰 / 在途与洗版跳过（含已入库覆盖与全季包折叠）。
 */
export function getRoundStatBuckets(round?: NormalizedDecisionRound | null): RoundStatBuckets {
  if (!round) {
    return { totalFound: 0, selectedCount: 0, rejectedCount: 0, skippedCount: 0 }
  }
  return {
    totalFound: round.total_found,
    selectedCount: round.selected_count,
    rejectedCount: round.rejected_l1_count + round.rejected_blacklist_count,
    skippedCount:
      round.covered_inflight_count +
      round.covered_existing_count +
      round.delta_insufficient_count +
      round.folded_by_season_pack_count,
  }
}

/**
 * 安全提取订阅备注文本：
 * 优先读 sub.user_note；若 sub.note 是字符串直接返回；若 sub.note 是对象则读 sub.note.user_note；
 * 绝不把对象/数组渲染成 "[object Object]"。
 */
export function extractUserNote(sub?: { user_note?: unknown; note?: unknown } | null): string {
  if (!sub || typeof sub !== 'object') return ''
  if (typeof sub.user_note === 'string' && sub.user_note.length > 0) {
    return sub.user_note
  }
  if (typeof sub.note === 'string') {
    return sub.note
  }
  if (sub.note && typeof sub.note === 'object' && !Array.isArray(sub.note)) {
    const inner = (sub.note as Record<string, unknown>).user_note
    if (typeof inner === 'string') {
      return inner
    }
  }
  return ''
}

/**
 * 计算剧集订阅进度：统一兼容 Go 后端 completed_episodes[]、missing_episodes、total_episode、lack_episode 与旧 completed_episode。
 */
export function getSubscribeProgress(
  sub?: Pick<
    SubscribeItem,
    'state' | 'total_episode' | 'lack_episode' | 'completed_episode' | 'completed_episodes' | 'missing_episodes' | 'season'
  > | null,
): SubscribeProgress {
  if (!sub) return { total: 0, completed: 0, lack: 0, percent: 0 }

  const total = typeof sub.total_episode === 'number' && sub.total_episode > 0 ? Math.trunc(sub.total_episode) : 0
  const hasCompletedArr = Array.isArray(sub.completed_episodes)
  const completedArrLen = hasCompletedArr ? toNumberArray(sub.completed_episodes).length : 0
  const hasLack = typeof sub.lack_episode === 'number' && Number.isFinite(sub.lack_episode)

  let completed = 0
  if (completedArrLen > 0) {
    completed = completedArrLen
  } else if (typeof sub.completed_episode === 'number' && Number.isFinite(sub.completed_episode)) {
    completed = Math.max(0, Math.trunc(sub.completed_episode))
  } else if (hasCompletedArr && !hasLack) {
    completed = 0
  } else if (total > 0 && hasLack) {
    completed = Math.max(0, total - Math.max(0, Math.trunc(sub.lack_episode!)))
  }

  let lack = 0
  if (hasLack) {
    lack = Math.max(0, Math.trunc(sub.lack_episode!))
  } else if (sub.missing_episodes && typeof sub.missing_episodes === 'object') {
    const seasonKey = String(sub.season && sub.season > 0 ? sub.season : 1)
    if (Array.isArray(sub.missing_episodes[seasonKey])) {
      lack = toNumberArray(sub.missing_episodes[seasonKey]).length
    } else {
      lack = Object.values(sub.missing_episodes).reduce((acc, arr) => acc + toNumberArray(arr).length, 0)
    }
  } else if (total > 0) {
    lack = Math.max(0, total - completed)
  }

  const stateMeta = getSubscribeStateMeta(sub.state)
  let percent = 0
  if (total > 0) {
    percent = Math.min(100, Math.max(0, (completed / total) * 100))
  } else if (stateMeta.isHold) {
    percent = 100
  } else if (completed > 0 && lack > 0) {
    percent = Math.min(100, Math.max(0, (completed / (completed + lack)) * 100))
  }

  return { total, completed, lack, percent }
}

export function getInFlightEpisodes(sub?: Pick<SubscribeItem, 'in_flight_episodes'> | null): number[] {
  return toNumberArray(sub?.in_flight_episodes)
}

/**
 * 融合 calendar plan、订阅顶层字段与 decision_summary 提取下集播出与倒计时信息。
 */
function calcLocalCountdownDays(dateStr?: string): number | undefined {
  if (!dateStr) return undefined
  const m = /^(\d{4})-(\d{2})-(\d{2})/.exec(dateStr.trim())
  if (!m) return undefined
  const target = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]))
  const now = new Date()
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate())
  const diff = Math.round((target.getTime() - today.getTime()) / 86_400_000)
  return diff >= 0 ? diff : undefined
}

export function getNextAirInfo(
  sub?: Pick<SubscribeItem, 'next_air_date' | 'next_air_episode' | 'countdown_days' | 'decision_summary'> | null,
  calendarItem?: SubscribeCalendarItem | null,
): NextAirInfo {
  const episodes = Array.isArray(calendarItem?.episodes) ? calendarItem.episodes : []
  const firstEp = episodes.length > 0 ? episodes[0] : undefined

  const nextAirDate = toNonEmptyString(firstEp?.date) || toNonEmptyString(sub?.next_air_date)
  const countdownDays =
    calcLocalCountdownDays(firstEp?.date) ??
    toOptionalFiniteNumber(sub?.countdown_days) ??
    calcLocalCountdownDays(sub?.next_air_date ?? undefined)

  const nextAirEpisode =
    (typeof firstEp?.episode === 'number' && firstEp.episode > 0 ? firstEp.episode : undefined) ??
    toOptionalFiniteNumber(sub?.next_air_episode)

  return {
    nextAirDate,
    countdownDays,
    nextAirEpisode,
  }
}

export function formatEpisodesLabel(episodes?: number[] | null): string {
  const sorted = toNumberArray(episodes)
  if (sorted.length === 0) return ''
  if (sorted.length === 1 && sorted[0] === 0) return '正片'
  const positive = sorted.filter(ep => ep > 0)
  if (positive.length === 0) return '正片'

  // 若全部连续且 >= 3 集，折叠为 E01-E12 提高可读性
  const isContiguous =
    positive.length >= 3 && positive.every((ep, idx) => idx === 0 || ep === positive[idx - 1] + 1)
  const fmt = (n: number) => `E${String(n).padStart(2, '0')}`
  if (isContiguous) {
    return `${fmt(positive[0])}-${fmt(positive[positive.length - 1])}`
  }
  return positive.map(fmt).join(',')
}

export function formatCountdownLabel(days?: number | null): string | null {
  if (typeof days !== 'number' || !Number.isFinite(days) || days < 0) return null
  const d = Math.trunc(days)
  if (d === 0) return '今日播出'
  if (d === 1) return '明日播出'
  return `${d} 天后`
}

/**
 * 解包 GET system/setting/StructuredFilterProfiles 响应，提取去重后的规则组名称列表。
 */
export function extractFilterProfileNames(res: unknown): string[] {
  let payload: unknown = res
  if (payload && typeof payload === 'object' && 'data' in payload) {
    const d = (payload as Record<string, unknown>).data
    if (d && typeof d === 'object' && 'value' in d) {
      payload = (d as Record<string, unknown>).value
    } else {
      payload = d
    }
  } else if (payload && typeof payload === 'object' && 'value' in payload) {
    payload = (payload as Record<string, unknown>).value
  }

  if (typeof payload === 'string') {
    try {
      payload = JSON.parse(payload)
    } catch {
      return []
    }
  }
  if (!Array.isArray(payload)) return []

  const names: string[] = []
  const seen = new Set<string>()
  for (const item of payload) {
    let name: string | undefined
    if (typeof item === 'string') {
      name = toNonEmptyString(item)
    } else if (item && typeof item === 'object') {
      name = toNonEmptyString((item as Record<string, unknown>).name)
    }
    if (name && !seen.has(name)) {
      seen.add(name)
      names.push(name)
    }
  }
  return names
}

function extractSingleProfileName(raw: unknown): string {
  if (typeof raw === 'string') return raw.trim()
  if (typeof raw === 'number' && Number.isFinite(raw)) return String(raw)
  if (raw && typeof raw === 'object' && 'name' in raw) {
    const n = (raw as Record<string, unknown>).name
    if (typeof n === 'string') return n.trim()
  }
  return ''
}

/**
 * 构建 L1-L3 过滤规则组下拉选项：保留空选项「使用默认内置规则」，动态加载全部配置并兼容已保存旧名不丢失。
 * 同时对异构入参（对象数组 / 非字符串 / 非数组）做运行时防御，避免跨查询缓存污染或旧库脏数据触发运行时异常。
 */
export function buildFilterGroupOptions(
  profileNames: unknown,
  currentValue?: unknown,
): Array<{ value: string; label: string }> {
  const options: Array<{ value: string; label: string }> = [
    { value: '', label: '使用默认内置规则' },
  ]
  const seen = new Set<string>([''])
  const list = Array.isArray(profileNames) ? profileNames : []
  for (const rawName of list) {
    const name = extractSingleProfileName(rawName)
    if (!name || seen.has(name)) continue
    seen.add(name)
    options.push({ value: name, label: name })
  }
  const saved = extractSingleProfileName(currentValue)
  if (saved && !seen.has(saved)) {
    options.push({ value: saved, label: `${saved}（已保存）` })
  }
  return options
}
