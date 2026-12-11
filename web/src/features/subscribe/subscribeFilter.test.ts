import { describe, expect, it } from 'vitest'
import type { SubscribeItem } from '@/lib/api/types'
import {
  filterAndSortSubscribes,
  formatSeasonBadge,
  getBestVersionProgressSegments,
} from './subscribeHelpers'

const subs: SubscribeItem[] = [
  {
    id: 1,
    name: '葬送的芙莉莲',
    year: '2023',
    type: '电视剧',
    season: 1,
    total_episode: 28,
    completed_episodes: [1, 2, 3, 4],
    lack_episode: 24,
    state: 'R',
    last_update: '2026-04-30T10:00:00Z',
    date: '2026-04-01T08:00:00Z',
    note: { user_note: 'ANi 优先' },
  },
  {
    id: 2,
    name: '沙丘 2',
    year: '2024',
    type: '电影',
    state: 'S',
    last_update: '2026-04-28T10:00:00Z',
    date: '2026-04-10T08:00:00Z',
  },
  {
    id: 3,
    name: '迷宫饭',
    year: '2024',
    type: '电视剧',
    season: 1,
    total_episode: 24,
    completed_episodes: Array.from({ length: 24 }, (_, i) => i + 1),
    lack_episode: 0,
    state: 'H',
    best_version: true,
    completed_episode: 12,
    last_update: '2026-04-29T10:00:00Z',
    date: '2026-03-15T08:00:00Z',
  },
  {
    id: 4,
    name: '进击的巨人',
    year: '2023',
    type: '电视剧',
    season: 4,
    total_episode: 10,
    completed_episodes: [1, 2],
    lack_episode: 8,
    state: 'P',
    last_update: '2026-04-25T10:00:00Z',
    date: '2026-04-20T08:00:00Z',
  },
]

describe('subscribeHelpers 筛选、排序、季号与双段洗版进度', () => {
  it('按媒体类型、关键词与 5 态/已完成准确筛选并支持 3 维排序', () => {
    expect(
      filterAndSortSubscribes(subs, { mediaType: '电影', state: 'all', keyword: '', sortBy: 'last_update' }).map(s => s.id),
    ).toEqual([2])

    expect(
      filterAndSortSubscribes(subs, { mediaType: 'all', state: 'H', keyword: '', sortBy: 'last_update' }).map(s => s.id),
    ).toEqual([3])

    expect(
      filterAndSortSubscribes(subs, { mediaType: 'all', state: 'completed', keyword: '', sortBy: 'last_update' }).map(s => s.id),
    ).toEqual([3])

    expect(
      filterAndSortSubscribes(subs, { mediaType: 'all', state: 'all', keyword: 'ANi', sortBy: 'last_update' }).map(s => s.id),
    ).toEqual([1])

    expect(
      filterAndSortSubscribes(subs, { mediaType: 'all', state: 'all', keyword: '', sortBy: 'lack_episode' }).map(s => s.id),
    ).toEqual([1, 4, 3, 2])

    expect(
      filterAndSortSubscribes(subs, { mediaType: 'all', state: 'all', keyword: '', sortBy: 'date' }).map(s => s.id),
    ).toEqual([4, 2, 1, 3])
  })

  it('格式化季号与双段洗版进度', () => {
    expect(formatSeasonBadge(1, '电视剧')).toBe('S01')
    expect(formatSeasonBadge(0, '电视剧')).toBe('特别篇')
    expect(formatSeasonBadge(1, '电影')).toBe('')

    expect(getBestVersionProgressSegments(subs[2])).toEqual({
      isDualSegment: true,
      downloadedPercent: 100,
      washedPercent: 50,
    })
    expect(getBestVersionProgressSegments(subs[0])).toEqual({
      isDualSegment: false,
      downloadedPercent: 14,
      washedPercent: 14,
    })
  })
})
