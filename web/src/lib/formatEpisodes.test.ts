import { describe, expect, it } from 'vitest'
import { formatEpisodeNumbersRange, formatEpisodeStringRange } from './formatEpisodes'

describe('formatEpisodeNumbersRange 集数数组区间压缩', () => {
  it('空数组或无效集数返回空串，仅含 0 返回正片', () => {
    expect(formatEpisodeNumbersRange([])).toEqual({ short: '', full: '' })
    expect(formatEpisodeNumbersRange([Number.NaN, -1])).toEqual({ short: '', full: '' })
    expect(formatEpisodeNumbersRange([0])).toEqual({ short: '正片', full: '正片' })
  })

  it('连续 52 集压缩为单个区间 E01–E52，两集连续压缩为 E05–E06', () => {
    const fiftyTwo = Array.from({ length: 52 }, (_, i) => i + 1)
    expect(formatEpisodeNumbersRange(fiftyTwo)).toEqual({
      short: 'E01–E52',
      full: 'E01–E52',
    })
    expect(formatEpisodeNumbersRange([5, 6])).toEqual({
      short: 'E05–E06',
      full: 'E05–E06',
    })
    expect(formatEpisodeNumbersRange([9])).toEqual({
      short: 'E09',
      full: 'E09',
    })
  })

  it('自动排序去重并将多段不连续集数压缩，超过 maxSegments 时截断并保留完整 full', () => {
    const mixed = [9, 7, 8, 1, 3, 2, 5, 2]
    expect(formatEpisodeNumbersRange(mixed, { maxSegments: 3 })).toEqual({
      short: 'E01–E03, E05, E07–E09',
      full: 'E01–E03, E05, E07–E09',
    })
    expect(formatEpisodeNumbersRange(mixed)).toEqual({
      short: 'E01–E03, E05 等 7 集',
      full: 'E01–E03, E05, E07–E09',
    })
  })

  it('处理 159 集超长数组（如凡人修仙传在途/待补）与自定义前缀', () => {
    const seg1 = Array.from({ length: 20 }, (_, i) => i + 1) // 1..20 (20)
    const seg2 = Array.from({ length: 40 }, (_, i) => i + 25) // 25..64 (40)
    const seg3 = Array.from({ length: 99 }, (_, i) => i + 113) // 113..211 (99) -> total 159
    const all159 = [...seg3, ...seg1, ...seg2]
    expect(formatEpisodeNumbersRange(all159)).toEqual({
      short: 'E01–E20, E25–E64 等 159 集',
      full: 'E01–E20, E25–E64, E113–E211',
    })
    expect(formatEpisodeNumbersRange([1, 2, 3], { prefix: 'EP' })).toEqual({
      short: 'EP01–EP03',
      full: 'EP01–EP03',
    })
  })
})

describe('formatEpisodeStringRange 逗号集数串区间压缩', () => {
  it('空串与非逗号集数串原样轻量返回', () => {
    expect(formatEpisodeStringRange('')).toEqual({ short: '', full: '' })
    expect(formatEpisodeStringRange('   ')).toEqual({ short: '', full: '' })
    expect(formatEpisodeStringRange('E01')).toEqual({ short: 'E01', full: 'E01' })
    expect(formatEpisodeStringRange('E01-E10')).toEqual({ short: 'E01-E10', full: 'E01-E10' })
    expect(formatEpisodeStringRange('S01E09')).toEqual({ short: 'S01E09', full: 'S01E09' })
  })

  it('压缩 E01,E02,...,E52 与 S01E01,E02,...,E52 超长逗号串', () => {
    const raw52 = Array.from({ length: 52 }, (_, i) => `E${String(i + 1).padStart(2, '0')}`).join(',')
    expect(formatEpisodeStringRange(raw52)).toEqual({
      short: 'E01–E52',
      full: 'E01–E52',
    })

    const rawSeason52 = `S01${raw52}`
    expect(formatEpisodeStringRange(rawSeason52)).toEqual({
      short: 'S01 E01–E52',
      full: 'S01 E01–E52',
    })

    expect(formatEpisodeStringRange('S01E01,S01E02,S01E03')).toEqual({
      short: 'S01 E01–E03',
      full: 'S01 E01–E03',
    })
  })

  it('多段逗号串按 maxSegments 截断，并支持跨季与混合区间', () => {
    expect(formatEpisodeStringRange('S01E01,E02,E03,E05,E07,E08,E09')).toEqual({
      short: 'S01 E01–E03, E05 等 7 集',
      full: 'S01 E01–E03, E05, E07–E09',
    })
    expect(formatEpisodeStringRange('E01-E03,E04,E05')).toEqual({
      short: 'E01–E05',
      full: 'E01–E05',
    })
    expect(formatEpisodeStringRange('S01E01,S01E02,S02E01,S02E02')).toEqual({
      short: 'S01 E01–E02, S02 E01–E02',
      full: 'S01 E01–E02, S02 E01–E02',
    })
    expect(formatEpisodeStringRange('SP1,OVA,OAD')).toEqual({
      short: 'SP1, OVA 等 3 项',
      full: 'SP1, OVA, OAD',
    })
  })
})
