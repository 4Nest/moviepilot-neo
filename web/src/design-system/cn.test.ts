import { describe, expect, it } from 'vitest'
import { formatBytes, formatDuration, formatSpeed, formatTimeMs } from './cn'

describe('design-system/cn 数值格式化边界守卫', () => {
  describe('formatBytes', () => {
    it('处理 (0, 1) 小数字节时输出 B 单位而不是 undefined', () => {
      expect(formatBytes(0.5)).toBe('0.5 B')
      expect(formatBytes(-0.5)).toBe('-0.5 B')
      expect(formatBytes(0.125, 2)).toBe('0.13 B')
    })

    it('处理 Infinity / -Infinity / NaN / null / undefined / 0', () => {
      expect(formatBytes(Infinity)).toBe('0 B')
      expect(formatBytes(-Infinity)).toBe('0 B')
      expect(formatBytes(Number.NaN)).toBe('0 B')
      expect(formatBytes(null)).toBe('0 B')
      expect(formatBytes(undefined)).toBe('0 B')
      expect(formatBytes(0)).toBe('0 B')
    })

    it('正常范围与超大值均夹紧在合法单位内', () => {
      expect(formatBytes(512)).toBe('512 B')
      expect(formatBytes(1024)).toBe('1.0 KB')
      expect(formatBytes(1536)).toBe('1.5 KB')
      expect(formatBytes(1024 ** 2 * 2.5)).toBe('2.5 MB')
      expect(formatBytes(1024 ** 7)).toContain('PB')
    })
  })

  describe('formatSpeed', () => {
    it('处理非有限值与非正值', () => {
      expect(formatSpeed(Infinity)).toBe('0 B/s')
      expect(formatSpeed(Number.NaN)).toBe('0 B/s')
      expect(formatSpeed(0)).toBe('0 B/s')
      expect(formatSpeed(-100)).toBe('0 B/s')
      expect(formatSpeed(0.5)).toBe('0.5 B/s')
      expect(formatSpeed(1024)).toBe('1.0 KB/s')
    })
  })

  describe('formatDuration', () => {
    it('处理 Infinity / NaN / 负数 / 0 与正常时长', () => {
      expect(formatDuration(Infinity)).toBe('0s')
      expect(formatDuration(-Infinity)).toBe('0s')
      expect(formatDuration(Number.NaN)).toBe('0s')
      expect(formatDuration(0)).toBe('0s')
      expect(formatDuration(-5)).toBe('0s')
      expect(formatDuration(45)).toBe('45s')
      expect(formatDuration(125)).toBe('2m 5s')
      expect(formatDuration(3665)).toBe('1h 1m')
      expect(formatDuration(90000)).toBe('1d 1h')
    })
  })

  describe('formatTimeMs', () => {
    it('处理 Infinity / NaN / null / undefined 与正常毫秒数', () => {
      expect(formatTimeMs(Infinity)).toBe('—')
      expect(formatTimeMs(-Infinity)).toBe('—')
      expect(formatTimeMs(Number.NaN)).toBe('—')
      expect(formatTimeMs(null)).toBe('—')
      expect(formatTimeMs(undefined)).toBe('—')
      expect(formatTimeMs(0.456)).toBe('0.46ms')
      expect(formatTimeMs(42.4)).toBe('42ms')
      expect(formatTimeMs(1500)).toBe('1.50s')
    })
  })
})
