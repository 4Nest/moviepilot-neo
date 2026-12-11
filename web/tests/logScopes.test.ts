import { describe, expect, it } from 'vitest'
import { formatDebugRemaining, normalizeLogScopesResponse } from '@/features/logs/logScopes'

describe('NeoLog v2 真实 Go 后端 scopes 契约归一化', () => {
  it('正确解析 Go domain.LogScopeStatus 字段（scope/label/warning_count_1h/override_until 及内联 plugin:*）', () => {
    const futureIso = new Date(Date.now() + 25 * 60_000).toISOString()
    // 100% 对齐 internal/api/routes_system.go handleLoggingScopes 真实响应体
    const goResp = {
      success: true,
      scopes: [
        {
          scope: 'all',
          label: '全局日志',
          level: 'INFO',
          default_level: 'INFO',
          error_count_1h: 2,
          warning_count_1h: 5,
          total_buffered: 120,
        },
        {
          scope: 'mediaproxy',
          label: 'Neo-Warp 302',
          level: 'DEBUG',
          default_level: 'INFO',
          override_until: futureIso,
          error_count_1h: 0,
          warning_count_1h: 3,
          total_buffered: 48,
        },
        {
          scope: 'plugin:SeedCleaner',
          label: 'SeedCleaner',
          level: 'INFO',
          default_level: 'INFO',
          error_count_1h: 1,
          warning_count_1h: 4,
          total_buffered: 18,
        },
      ],
    }

    const res = normalizeLogScopesResponse(goResp)
    expect(res.errorCount1h).toBe(2)

    const allScope = res.scopes.find(s => s.id === 'all')
    expect(allScope?.error_count_1h).toBe(2)
    expect(allScope?.warn_count_1h).toBe(5)

    const warpScope = res.scopes.find(s => s.id === 'mediaproxy')
    expect(warpScope?.level).toBe('DEBUG')
    expect(warpScope?.warn_count_1h).toBe(3)
    expect(warpScope?.debug_ttl_until).toBe(futureIso)
    expect(formatDebugRemaining(warpScope?.debug_ttl_until)).toMatch(/^\d+m$/)

    const pluginScope = res.scopes.find(s => s.id === 'plugin:SeedCleaner')
    expect(pluginScope).toBeDefined()
    expect(pluginScope?.category).toBe('plugin')
    expect(pluginScope?.error_count_1h).toBe(1)
    expect(pluginScope?.warn_count_1h).toBe(4)
  })
})
