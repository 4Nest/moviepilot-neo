import { describe, expect, it } from 'vitest'
import {
  normalizeFilterTrace,
  normalizeSearchContext,
  normalizeSearchProgress,
  stripHtmlSummary,
} from '@/features/search/normalizeSearch'

describe('搜索页 SSE progress 与 Go FilterDecision 透明账单归一化', () => {
  it('将 Go domain.FilterDecision (filter_decision + traces.layer) 精确映射为前端 FilterTrace', () => {
    const ctx = normalizeSearchContext({
      torrent_info: {
        site_name: 'Mikan',
        title: '[ANi] Sousou no Frieren - 28 [1080P][Baha][WEB-DL][CHT]',
        size: 720 * 1024 * 1024,
        seeders: 188,
        peers: 12,
      },
      meta_info: {
        title: '葬送的芙莉莲',
        resource_pix: '1080p',
        negated_features: { no_mandarin: true, no_dv: false },
      },
      filter_decision: {
        passed: true,
        tier_index: 1,
        tier_name: 'Tier 2 · 1080p WEB-DL',
        tier_count: 4,
        l3_score: 95,
        total_score: 95,
        encoded_priority: 6595,
        traces: [
          { layer: 'L1', rule_id: 'l1_cam', label: '禁 CAM/TS', passed: true },
          { layer: 'L2', rule_id: 'tier_1', label: 'Tier 2 · 1080p WEB-DL', passed: true },
          { layer: 'L3', rule_id: 'chinese_sub', label: '中文字幕加权', delta: 45, passed: true, reason: '命中 CHT' },
          { layer: 'L3', rule_id: 'team_ani', label: '主力字幕组 ANi', delta: 50, passed: true, reason: '命中 ANi' },
        ],
      },
    })

    expect(ctx.filter_trace).toBeDefined()
    expect(ctx.filter_trace?.passed).toBe(true)
    expect(ctx.filter_trace?.l1_passed).toBe(true)
    expect(ctx.filter_trace?.l2_tier).toBe('Tier 2 · 1080p WEB-DL')
    expect(ctx.filter_trace?.l3_score).toBe(95)
    expect(ctx.filter_trace?.encoded_priority).toBe(6595)
    expect(ctx.filter_trace?.score_breakdown).toHaveLength(2)
    expect(ctx.filter_trace?.score_breakdown[0]).toMatchObject({ label: '中文字幕加权', delta: 45 })
    expect(ctx.filter_trace?.negated_features).toEqual(['no_mandarin'])
  })

  it('兼容 L1 淘汰与 stage/rule_name/matched 变体字段', () => {
    const ft = normalizeFilterTrace({
      passed: false,
      reject_reason: '命中 L1 红线：禁 DVP5',
      total_score: -20,
      traces: [
        { stage: 'L1', rule_name: 'ban_dvp5', matched: false, reason: '检测到 DV Profile 5' },
        { stage: 'L3', rule_name: 'low_seeders', delta: -20, matched: true },
      ],
    })
    expect(ft?.l1_passed).toBe(false)
    expect(ft?.l1_reject_reasons).toContain('检测到 DV Profile 5')
    expect(ft?.l1_reject_reasons).toContain('命中 L1 红线：禁 DVP5')
    expect(ft?.l3_score).toBe(-20)
    expect(ft?.score_breakdown[0]).toMatchObject({ label: 'low_seeders', delta: -20 })
  })

  it('SSE progress 帧同时兼容 progress 与 percent 及单站增量统计', () => {
    const s1 = normalizeSearchProgress(
      { event: 'progress', progress: 62, text: '已检索 Mikan', site: 'Mikan', total: 48 },
      { percent: 15, text: '', sites: [] },
    )
    expect(s1.percent).toBe(62)
    expect(s1.text).toBe('已检索 Mikan')
    expect(s1.sites).toEqual([{ site_name: 'Mikan', status: 'done', count: 48 }])
  })

  it('清洗动漫花园等 RSS 副标题中的原始与二次实体编码 HTML 标签', () => {
    const dirty = '<p style="margin:0px"><img src="https://x/a.jpg"/>【ANi】葬送的芙莉莲 &amp; 第28话&nbsp;&lt;完结&gt;</p>'
    expect(stripHtmlSummary(dirty)).toBe('【ANi】葬送的芙莉莲 & 第28话 <完结>')
    const encoded = '&lt;p&gt;&lt;a href="https://example.com"&gt;简体中字&lt;/a&gt;&lt;br/&gt;&amp;lt;img src="x"/&amp;gt;1080p&lt;/p&gt;'
    expect(stripHtmlSummary(encoded)).toBe('简体中字 1080p')
    const ctx = normalizeSearchContext({
      torrent_info: { title: 'Frieren', description: encoded, size: 1, seeders: 1, peers: 0 },
    })
    expect(ctx.torrent_info.description).toBe('简体中字 1080p')
  })
})
