import { describe, expect, it } from 'vitest'
import { SETTINGS_DOMAINS, SETTINGS_MODULES, searchSettingsModules } from '@/features/settings/settingsCatalog'
import { LEGACY_REDIRECTS } from '@/app/router'
import { PWA_NAVIGATE_FALLBACK_DENYLIST, isNetworkOnlyRequest } from '@/app/pwaDenylist'

describe('五域十五模块设置中心、旧路由重定向与 PWA 安全隔离', () => {
  it('严格包含 5 大业务域 × 15 个高内聚设置模块', () => {
    expect(SETTINGS_DOMAINS).toHaveLength(5)
    expect(SETTINGS_MODULES).toHaveLength(15)
  })

  it('设置即时搜索支持中文、拼音与 Env 键名定位', () => {
    expect(searchSettingsModules('预热').some(m => m.id === 'neowarp-preheat')).toBe(true)
    expect(searchSettingsModules('tslm').some(m => m.id === 'tslm-gateway')).toBe(true)
    expect(searchSettingsModules('COOKIECLOUD_HOST').some(m => m.id === 'site-auth')).toBe(true)
    expect(searchSettingsModules('category.yaml').some(m => m.id === 'metadata-category')).toBe(true)
  })

  it('包含全部必需旧路由兼容重定向', () => {
    const map = new Map(LEGACY_REDIRECTS.map(r => [r.from, r.to]))
    expect(map.get('/setting')).toBe('/settings')
    expect(map.get('/downloading')).toBe('/downloads')
    expect(map.get('/filemanager')).toBe('/files')
    expect(map.get('/site')).toBe('/sites')
    expect(map.get('/workflow')).toBe('/workflows')
    expect(map.get('/plugin')).toBe('/plugins')
  })

  it('PWA navigateFallbackDenylist 与 NetworkOnly 匹配函数完整隔离 /api /redirect /emby /Videos /Items', () => {
    const mustBlock = [
      '/api/v1/system/logging/stream',
      '/redirect?pick_code=abc',
      '/emby/Items/1/PlaybackInfo',
      '/Videos/123/stream',
      '/Items/456/PlaybackInfo',
    ]
    for (const p of mustBlock) {
      expect(PWA_NAVIGATE_FALLBACK_DENYLIST.some(re => re.test(p))).toBe(true)
      expect(isNetworkOnlyRequest({ url: new URL(`http://127.0.0.1:3801${p}`) })).toBe(true)
    }
    expect(PWA_NAVIGATE_FALLBACK_DENYLIST.some(re => re.test('/settings'))).toBe(false)
    expect(isNetworkOnlyRequest({ url: new URL('http://127.0.0.1:3801/settings') })).toBe(false)
  })
})
