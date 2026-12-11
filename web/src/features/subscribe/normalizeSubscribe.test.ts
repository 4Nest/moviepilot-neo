import { describe, expect, it } from 'vitest'
import {
  buildFilterGroupOptions,
  extractFilterProfileNames,
  extractUserNote,
  formatEpisodesLabel,
  getNextAirInfo,
  getNextToggleState,
  getOutcomeMeta,
  getRoundStatBuckets,
  getSubscribeProgress,
  getSubscribeStateMeta,
  normalizeDecisionHistory,
} from './normalizeSubscribe'

describe('订阅状态机归一化（对齐 Go SubscribeChain）', () => {
  it('准确映射 N / R / H / S / P 五态状态灯、脉动与徽标', () => {
    expect(getSubscribeStateMeta('N')).toMatchObject({
      code: 'N',
      label: '新建',
      dot: 'accent',
      pulse: false,
      badgeText: '新建',
      isNew: true,
    })
    expect(getSubscribeStateMeta('R')).toMatchObject({
      code: 'R',
      label: '订阅中',
      dot: 'ok',
      pulse: true,
      isRunning: true,
    })
    expect(getSubscribeStateMeta('H')).toMatchObject({
      code: 'H',
      label: '完结洗版待机',
      dot: 'warn',
      pulse: false,
      badgeTone: 'warn',
      badgeText: '完结洗版待机',
      isHold: true,
    })
    expect(getSubscribeStateMeta('S')).toMatchObject({
      code: 'S',
      label: '已暂停',
      dot: 'idle',
      pulse: false,
      badgeText: '已暂停',
      isPaused: true,
    })
    expect(getSubscribeStateMeta('P')).toMatchObject({
      code: 'P',
      label: '待定',
      dot: 'idle',
      pulse: false,
      badgeText: '待定',
      isPending: true,
    })
  })

  it('暂停/恢复严格在 S ↔ R 间切换', () => {
    expect(getNextToggleState('R')).toBe('S')
    expect(getNextToggleState('N')).toBe('S')
    expect(getNextToggleState('H')).toBe('S')
    expect(getNextToggleState('P')).toBe('S')
    expect(getNextToggleState('S')).toBe('R')
    expect(getNextToggleState('s')).toBe('R')
  })
})

describe('extractUserNote 安全提取备注文本', () => {
  it('优先读取 user_note，其次读取字符串 note，再次读取 note.user_note', () => {
    expect(extractUserNote({ user_note: '主备注', note: { user_note: '次备注' } })).toBe('主备注')
    expect(extractUserNote({ note: '纯文本备注' })).toBe('纯文本备注')
    expect(extractUserNote({ note: { user_note: '对象内备注', hold_for_best_version: true } })).toBe('对象内备注')
  })

  it('面对不含 user_note 的对象、数组或空值绝不返回 [object Object]', () => {
    expect(extractUserNote({ note: { hold_for_best_version: true, upgrade_min_delta: 25 } })).toBe('')
    expect(extractUserNote({ note: { user_note: { nested: 1 } } as any })).toBe('')
    expect(extractUserNote({ note: ['a', 'b'] as any })).toBe('')
    expect(extractUserNote({ note: null })).toBe('')
    expect(extractUserNote(undefined)).toBe('')
  })
})

describe('normalizeDecisionHistory 决策追踪卡归一化', () => {
  it('解析 Go 后端 SubscribeDecisionHistory 多轮结构并按最新轮次排最前', () => {
    const raw = {
      next_air_date: '2026-05-01',
      countdown_days: 3,
      hold_mode: true,
      rounds: [
        {
          round_id: 'calendar-100',
          trigger: 'calendar',
          timestamp: '2026-04-27T08:00:00Z',
          total_found: 0,
          selected_count: 0,
          rejected_l1_count: 0,
          rejected_blacklist_count: 0,
          covered_inflight_count: 0,
          covered_existing_count: 0,
          delta_insufficient_count: 0,
          folded_by_season_pack_count: 0,
          dormant_reason: '全部缺集尚未开播，休眠等待下集 2026-05-01（3 天后）',
          candidates: [],
        },
        {
          round_id: 'manual-200',
          trigger: 'manual',
          timestamp: '2026-04-28T10:30:00Z',
          total_found: 9,
          selected_count: 1,
          rejected_l1_count: 2,
          rejected_blacklist_count: 1,
          covered_inflight_count: 1,
          covered_existing_count: 1,
          delta_insufficient_count: 2,
          folded_by_season_pack_count: 1,
          season_pack_used: true,
          candidates: [
            {
              candidate_id: 'c0-aaaa',
              title: 'Show.S01.2160p.WEB-DL-Pack',
              site_name: 'Audiences',
              enclosure: 'https://example.com/dl/1',
              size: 40_000_000_000,
              seeders: 50,
              episodes: [1, 2, 3, 4],
              is_season_pack: true,
              outcome: 'selected',
              reason: '命中推送下载',
              tier_name: 'Tier 1 · 2160p WEB-DL',
              l3_score: 120,
              encoded_priority: 8620,
              existing_score: 6500,
              traces: [
                { layer: 'L1', rule_id: 'ban_dvp5', label: '禁 DVP5', passed: true },
                { layer: 'L3', rule_id: 'chinese_sub', label: '中文字幕', delta: 45, passed: true, reason: '命中内封简繁' },
              ],
            },
            {
              candidate_id: 'c1-bbbb',
              title: 'Show.S01E01.2160p.DVP5',
              site_name: 'MTeam',
              enclosure: 'https://example.com/dl/2',
              size: 4_000_000_000,
              seeders: 12,
              episodes: [1],
              outcome: 'rejected_l1',
              reason: '命中 L1 红线：禁 DVP5',
              traces: [{ stage: 'L1', rule: '禁 DVP5', delta: 0, reason: '仅含 Profile 5' }],
            },
          ],
        },
      ],
    }

    const history = normalizeDecisionHistory(raw)
    expect(history.nextAirDate).toBe('2026-05-01')
    expect(history.countdownDays).toBe(3)
    expect(history.holdMode).toBe(true)
    expect(history.rounds).toHaveLength(2)
    // 最新轮次排最前
    expect(history.rounds[0].round_id).toBe('manual-200')
    expect(history.rounds[1].round_id).toBe('calendar-100')
    expect(history.rounds[1].dormant_reason).toContain('休眠等待下集')
    expect(history.latest?.round_id).toBe('manual-200')

    // 4 格统计口径
    expect(getRoundStatBuckets(history.rounds[0])).toEqual({
      totalFound: 9,
      selectedCount: 1,
      rejectedCount: 3, // l1(2) + blacklist(1)
      skippedCount: 5, // inflight(1) + existing(1) + delta(2) + folded(1)
    })

    // 候选 traces 同时兼容 Go layer/label 与 stage/rule
    expect(history.rounds[0].candidates[0].traces).toEqual([
      { stage: 'L1', rule: '禁 DVP5', rule_id: 'ban_dvp5', delta: undefined, passed: true, reason: undefined },
      { stage: 'L3', rule: '中文字幕', rule_id: 'chinese_sub', delta: 45, passed: true, reason: '命中内封简繁' },
    ])
    expect(history.rounds[0].candidates[1].traces).toEqual([
      { stage: 'L1', rule: '禁 DVP5', rule_id: undefined, delta: 0, passed: undefined, reason: '仅含 Profile 5' },
    ])
  })

  it('向下兼容旧扁平 SubscribeDecisionSummary 结构', () => {
    const legacy = {
      searched: 5,
      matched: 2,
      downloaded: 1,
      l1_rejected: 2,
      inflight_covered: 1,
      delta_insufficient: 1,
      result: 'completed',
      reason: '本轮命中 1 个候选',
      updated_at: '2026-04-20T01:00:00Z',
      trace_id: 'tr-legacy-1',
      candidates: [
        {
          title: 'Legacy.S01E02.1080p',
          site_name: 'HDFans',
          size: 2_000_000_000,
          seeders: 8,
          stage: 'l1_rejected' as const,
          reason: '体积超上限',
          l2_tier: '1080p',
          l3_score: 30,
          enclosure: 'https://hdfans.example/1',
        },
        {
          title: 'Legacy.S01E03.2160p',
          site_name: 'Audiences',
          size: 6_000_000_000,
          seeders: 40,
          stage: 'selected' as const,
          reason: '选中下载',
        },
      ],
    }

    const history = normalizeDecisionHistory(legacy)
    expect(history.rounds).toHaveLength(1)
    const round = history.latest!
    expect(round.total_found).toBe(5)
    expect(round.selected_count).toBe(1)
    expect(round.rejected_l1_count).toBe(2)
    expect(round.covered_inflight_count).toBe(1)
    expect(round.delta_insufficient_count).toBe(1)
    expect(round.trace_id).toBe('tr-legacy-1')
    expect(round.candidates[0]).toMatchObject({
      outcome: 'rejected_l1',
      tier_name: '1080p',
      l3_score: 30,
      enclosure: 'https://hdfans.example/1',
    })
    expect(round.candidates[0].candidate_id).toBeTruthy()
    expect(round.candidates[1].outcome).toBe('selected')
  })

  it('准确映射全部 9 种 outcome 文案、颜色与是否允许强制放行', () => {
    const cases: Array<[string, string, string, boolean]> = [
      ['selected', '已选中下载', 'ok', false],
      ['forced', '已手动强放', 'ok', false],
      ['rejected_l1', 'L1 门槛淘汰', 'err', true],
      ['rejected_blacklisted', '坏种黑名单', 'err', true],
      ['rejected_variant', '变体拦截', 'err', true],
      ['rejected_inflight', '在途占坑', 'accent', true],
      ['rejected_existing', '已入库覆盖', 'neutral', true],
      ['rejected_delta', '洗版分差不足', 'warn', true],
      ['folded_by_pack', '全季包折叠', 'accent', true],
    ]
    for (const [outcome, text, tone, canForceRelease] of cases) {
      expect(getOutcomeMeta(outcome)).toEqual({ text, tone, canForceRelease })
    }
  })
})

describe('进度计算、集数格式化、下集倒计时与过滤规则组选项', () => {
  it('支持 completed_episodes.length / total_episode / lack_episode 计算进度', () => {
    expect(
      getSubscribeProgress({
        state: 'R',
        total_episode: 24,
        completed_episodes: [1, 2, 3, 4, 5, 6],
        lack_episode: 18,
      }),
    ).toEqual({ total: 24, completed: 6, lack: 18, percent: 25 })

    expect(
      getSubscribeProgress({
        state: 'R',
        total_episode: 12,
        lack_episode: 3,
      }),
    ).toEqual({ total: 12, completed: 9, lack: 3, percent: 75 })

    expect(
      getSubscribeProgress({
        state: 'H',
        total_episode: 0,
        completed_episodes: [1, 2, 3],
        lack_episode: 0,
      }),
    ).toEqual({ total: 0, completed: 3, lack: 0, percent: 100 })
  })

  it('融合订阅自身字段、decision_summary 与 calendar plan 提取下集播出倒计时', () => {
    const info = getNextAirInfo(
      {
        decision_summary: {
          rounds: [],
          next_air_date: '2026-05-10',
          countdown_days: 5,
        },
      },
      {
        subscribe_id: 1,
        name: 'Test',
        state: 'R',
        plan: {
          should_search: false,
          dormant: true,
          next_air_date: '2026-05-08',
          countdown_days: 3,
          unaired_episodes: [7, 8],
          reason: '休眠中',
        },
      },
    )
    expect(info).toEqual({
      nextAirDate: '2026-05-08',
      countdownDays: 3,
      nextAirEpisode: 7,
    })

    const fromDecision = getNextAirInfo({
      decision_summary: {
        rounds: [],
        next_air_date: '2026-05-10',
        countdown_days: 5,
      },
    })
    expect(fromDecision).toEqual({
      nextAirDate: '2026-05-10',
      countdownDays: 5,
      nextAirEpisode: undefined,
    })
  })

  it('格式化连续/离散集数标签', () => {
    expect(formatEpisodesLabel([1, 2, 3, 4])).toBe('E01-E04')
    expect(formatEpisodesLabel([1, 3, 5])).toBe('E01,E03,E05')
    expect(formatEpisodesLabel([0])).toBe('正片')
  })

  it('解包 StructuredFilterProfiles 并保留默认选项及旧保存规则组名', () => {
    const names = extractFilterProfileNames({
      success: true,
      data: {
        value: [
          { name: '4K REMUX 洗版', enabled: true },
          { name: '动漫字幕组优先', enabled: true },
          { name: '4K REMUX 洗版', enabled: true },
        ],
      },
    })
    expect(names).toEqual(['4K REMUX 洗版', '动漫字幕组优先'])

    const options = buildFilterGroupOptions(names, '旧规则组X')
    expect(options).toEqual([
      { value: '', label: '使用默认内置规则' },
      { value: '4K REMUX 洗版', label: '4K REMUX 洗版' },
      { value: '动漫字幕组优先', label: '动漫字幕组优先' },
      { value: '旧规则组X', label: '旧规则组X（已保存）' },
    ])
  })

  it('buildFilterGroupOptions 遇到对象数组/数字/非数组等异构脏数据时不抛 l.trim is not a function', () => {
    const options = buildFilterGroupOptions(
      [{ name: ' 默认规则 ' }, { name: '' }, null, undefined, 42, '国漫优先'],
      { name: '旧对象规则' },
    )
    expect(options).toEqual([
      { value: '', label: '使用默认内置规则' },
      { value: '默认规则', label: '默认规则' },
      { value: '42', label: '42' },
      { value: '国漫优先', label: '国漫优先' },
      { value: '旧对象规则', label: '旧对象规则（已保存）' },
    ])
    expect(buildFilterGroupOptions(null, undefined)).toEqual([
      { value: '', label: '使用默认内置规则' },
    ])
  })
})
