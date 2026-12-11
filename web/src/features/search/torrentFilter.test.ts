import { describe, expect, it } from 'vitest'
import type { SearchResultContext } from '@/lib/api/types'
import {
  EMPTY_TORRENT_FILTER,
  computeCascadingFilterOptions,
  filterAndSortTorrents,
  getEditionLabel,
  getPromotionInfo,
  groupTorrentsForCards,
} from './torrentFilter'

function makeItem(overrides: {
  site?: string
  title?: string
  mediaTitle?: string
  seasonEp?: string
  pix?: string
  encode?: string
  edition?: string
  resourceType?: string
  effect?: string
  team?: string
  labels?: string[]
  dl?: number | null
  ul?: number | null
  vf?: string
  size?: number
  seeders?: number
  pubdate?: string
  pri?: number
  encodedPriority?: number
  passed?: boolean
}): SearchResultContext {
  return {
    media_info: {
      title: overrides.mediaTitle ?? '葬送的芙莉莲',
    },
    meta_info: {
      title: overrides.mediaTitle ?? '葬送的芙莉莲',
      season_episode: overrides.seasonEp,
      resource_pix: overrides.pix,
      video_encode: overrides.encode,
      resource_type: overrides.resourceType,
      resource_effect: overrides.effect,
      resource_team: overrides.team,
      ...(overrides.edition ? ({ edition: overrides.edition } as Record<string, string>) : {}),
    },
    torrent_info: {
      site_name: overrides.site ?? 'Audiences',
      title: overrides.title ?? 'Sample.Torrent',
      size: overrides.size ?? 2_000_000_000,
      seeders: overrides.seeders ?? 10,
      peers: 2,
      pubdate: overrides.pubdate,
      downloadvolumefactor: overrides.dl ?? 1,
      uploadvolumefactor: overrides.ul ?? 1,
      volume_factor: overrides.vf,
      labels: overrides.labels,
      pri_order: overrides.pri ?? 0,
    },
    filter_trace:
      overrides.encodedPriority !== undefined || overrides.passed !== undefined
        ? {
            passed: overrides.passed ?? true,
            l1_passed: overrides.passed ?? true,
            l3_score: 0,
            encoded_priority: overrides.encodedPriority ?? 0,
            score_breakdown: [],
          }
        : undefined,
  }
}

describe('torrentFilter 促销分类、8 维级联筛选、排序与卡片聚合', () => {
  it('准确识别 Free / 2xFree / 50% / 2x 上传加成与无促销', () => {
    expect(getPromotionInfo({ size: 1, seeders: 1, peers: 0, downloadvolumefactor: 0, uploadvolumefactor: 1 })).toEqual({
      kind: 'free',
      label: 'Free',
    })
    expect(getPromotionInfo({ size: 1, seeders: 1, peers: 0, downloadvolumefactor: 0, uploadvolumefactor: 2 })).toEqual({
      kind: 'free',
      label: '2xFree',
    })
    expect(getPromotionInfo({ size: 1, seeders: 1, peers: 0, downloadvolumefactor: 0.5, uploadvolumefactor: 1 })).toEqual({
      kind: 'discount',
      label: '50%',
    })
    expect(getPromotionInfo({ size: 1, seeders: 1, peers: 0, downloadvolumefactor: 1, uploadvolumefactor: 2 })).toEqual({
      kind: 'bonus',
      label: '2x',
    })
    expect(getPromotionInfo({ size: 1, seeders: 1, peers: 0, downloadvolumefactor: 1, uploadvolumefactor: 1 })).toBeNull()
  })

  it('从 resource_type + resource_effect 或 edition 兼容提取质量版本', () => {
    expect(getEditionLabel({ resource_type: 'WEB-DL', resource_effect: 'HDR' })).toBe('WEB-DL HDR')
    expect(getEditionLabel({ resource_type: 'REMUX' })).toBe('REMUX')
  })

  it('级联收敛 8 维选项并对季集按「整季置顶倒序 -> 单集倒序」排序', () => {
    const items = [
      makeItem({ site: 'Mikan', seasonEp: 'S01 E02', pix: '1080p', encode: 'HEVC', team: 'ANi', dl: 0, labels: ['中字'] }),
      makeItem({ site: 'Audiences', seasonEp: 'S01', pix: '2160p', encode: 'H265', team: 'FRDS', dl: 0.5, labels: ['特效'] }),
      makeItem({ site: 'Audiences', seasonEp: 'S02', pix: '2160p', encode: 'H265', team: 'FRDS', dl: 0, labels: ['中字', '特效'] }),
      makeItem({ site: 'Mikan', seasonEp: 'S01 E10', pix: '1080p', encode: 'HEVC', team: 'ANi', dl: 1 }),
    ]

    const allOpts = computeCascadingFilterOptions(items, EMPTY_TORRENT_FILTER)
    expect(allOpts.season).toEqual(['S02', 'S01', 'S01 E10', 'S01 E02'])
    expect(allOpts.subtitle).toEqual(['中字', '特效'])
    expect(allOpts.freeState).toEqual(['Free', '50%'])

    // 选中站点 Mikan 后，分辨率收敛为仅 1080p，但站点自身仍保留所有站点供多选
    const narrowed = computeCascadingFilterOptions(items, { ...EMPTY_TORRENT_FILTER, site: ['Mikan'] })
    expect(narrowed.resolution).toEqual(['1080p'])
    expect(narrowed.site).toEqual(['Mikan', 'Audiences'])
  })

  it('支持 5 维排序与升降序切换', () => {
    const a = makeItem({ site: 'B-Site', size: 100, seeders: 5, pubdate: '2026-04-01T10:00:00Z', encodedPriority: 200 })
    const b = makeItem({ site: 'A-Site', size: 500, seeders: 80, pubdate: '2026-04-03T10:00:00Z', encodedPriority: 500 })
    const c = makeItem({ site: 'C-Site', size: 300, seeders: 20, pubdate: '2026-04-02T10:00:00Z', encodedPriority: 100 })

    expect(filterAndSortTorrents([a, b, c], EMPTY_TORRENT_FILTER, 'default', 'desc').map(i => i.torrent_info.site_name)).toEqual([
      'A-Site',
      'B-Site',
      'C-Site',
    ])
    expect(filterAndSortTorrents([a, b, c], EMPTY_TORRENT_FILTER, 'size', 'asc').map(i => i.torrent_info.size)).toEqual([
      100,
      300,
      500,
    ])
    expect(filterAndSortTorrents([a, b, c], EMPTY_TORRENT_FILTER, 'seeder', 'desc').map(i => i.torrent_info.seeders)).toEqual([
      80,
      20,
      5,
    ])
    expect(filterAndSortTorrents([a, b, c], EMPTY_TORRENT_FILTER, 'publishTime', 'desc').map(i => i.torrent_info.site_name)).toEqual([
      'A-Site',
      'C-Site',
      'B-Site',
    ])
  })

  it('卡片视图将同媒体/分辨率/质量/制作组/季集/大小资源自动聚合为更多来源', () => {
    const main = makeItem({ site: 'Audiences', pix: '2160p', resourceType: 'WEB-DL', team: 'ADWeb', seasonEp: 'S01', size: 40_000, seeders: 100 })
    const dup = makeItem({ site: 'MTeam', pix: '2160p', resourceType: 'WEB-DL', team: 'ADWeb', seasonEp: 'S01', size: 40_000, seeders: 30 })
    const other = makeItem({ site: 'Mikan', pix: '1080p', resourceType: 'WEB-DL', team: 'ANi', seasonEp: 'S01 E01', size: 700, seeders: 60 })

    const grouped = groupTorrentsForCards([main, dup, other])
    expect(grouped).toHaveLength(2)
    expect(grouped[0].primary.torrent_info.site_name).toBe('Audiences')
    expect(grouped[0].more).toHaveLength(1)
    expect(grouped[0].more[0].torrent_info.site_name).toBe('MTeam')
    expect(grouped[1].more).toHaveLength(0)
  })
})
