import type { NeoWarpMetrics } from '@/lib/api/types'

export interface RawNeoWarpMetrics extends Partial<NeoWarpMetrics> {
  // 兼容后端历史/底层字段名
  cache_hit_rate?: number
  prewarm_hit_rate?: number
  redirect_302_total?: number
  ffprobe_blocked?: number
  listen_addr?: string
  data?: RawNeoWarpMetrics
}

export interface NormalizedNeoWarpMetrics {
  enabled: boolean
  listen_port: number
  requests_today: number
  redirect_hit_rate: number | null
  preheat_hit_rate: number | null
  avg_latency_ms: number | null
  mediainfo_cached: number
  mediainfo_pending: number
  ffprobe_blocked_today: number
}

function finiteOrNull(v: unknown): number | null {
  return typeof v === 'number' && Number.isFinite(v) ? v : null
}

function finiteOrZero(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : 0
}

function parsePortFromAddr(addr?: string): number {
  if (!addr) return 0
  const m = addr.match(/:(\d+)$/)
  if (!m) return 0
  const n = Number.parseInt(m[1], 10)
  return Number.isFinite(n) && n > 0 ? n : 0
}

/**
 * 归一化 /api/v1/mediaproxy/metrics 响应，兼容新旧字段并对全部数值施加 Number.isFinite 守卫，
 * 杜绝后端部分指标缺省时前端渲染 NaN% 或错误状态。
 */
export function normalizeNeoWarpMetrics(input?: RawNeoWarpMetrics | null): NormalizedNeoWarpMetrics | null {
  if (!input || typeof input !== 'object') return null
  const src = input.data && typeof input.data === 'object' ? { ...input, ...input.data } : input
  const listenPort = finiteOrZero(src.listen_port) || parsePortFromAddr(src.listen_addr)
  const enabled = typeof src.enabled === 'boolean' ? src.enabled : listenPort > 0
  return {
    enabled,
    listen_port: listenPort,
    requests_today: finiteOrZero(src.requests_today ?? src.redirect_302_total),
    redirect_hit_rate: finiteOrNull(src.redirect_hit_rate ?? src.cache_hit_rate),
    preheat_hit_rate: finiteOrNull(src.preheat_hit_rate ?? src.prewarm_hit_rate),
    avg_latency_ms: finiteOrNull(src.avg_latency_ms),
    mediainfo_cached: finiteOrZero(src.mediainfo_cached),
    mediainfo_pending: finiteOrZero(src.mediainfo_pending),
    ffprobe_blocked_today: finiteOrZero(src.ffprobe_blocked_today ?? src.ffprobe_blocked),
  }
}

export function formatPercentSafe(ratio: unknown, digits = 1): string {
  if (typeof ratio !== 'number' || !Number.isFinite(ratio)) return '—'
  return `${(ratio * 100).toFixed(digits)}%`
}
