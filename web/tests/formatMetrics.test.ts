import { describe, expect, it } from 'vitest'
import { formatPercentSafe, normalizeNeoWarpMetrics } from '@/lib/formatMetrics'

describe('Neo-Warp 指标兼容归一化与 NaN 防护', () => {
  it('部分字段缺失或 NaN 时永不输出 NaN%', () => {
    const m = normalizeNeoWarpMetrics({
      redirect_hit_rate: Number.NaN,
      preheat_hit_rate: undefined,
    })
    expect(m?.enabled).toBe(false)
    expect(formatPercentSafe(m?.redirect_hit_rate)).toBe('—')
    expect(formatPercentSafe(m?.preheat_hit_rate)).toBe('—')
    expect(formatPercentSafe(undefined)).toBe('—')
    expect(formatPercentSafe(Number.NaN)).toBe('—')
  })

  it('兼容底层字段 cache_hit_rate / redirect_302_total / ffprobe_blocked / listen_addr', () => {
    const m = normalizeNeoWarpMetrics({
      listen_addr: ':3897',
      cache_hit_rate: 0.945,
      prewarm_hit_rate: 0.82,
      redirect_302_total: 128,
      ffprobe_blocked: 36,
    })
    expect(m).toMatchObject({
      enabled: true,
      listen_port: 3897,
      requests_today: 128,
      ffprobe_blocked_today: 36,
    })
    expect(formatPercentSafe(m?.redirect_hit_rate)).toBe('94.5%')
    expect(formatPercentSafe(m?.preheat_hit_rate)).toBe('82.0%')
  })
})
