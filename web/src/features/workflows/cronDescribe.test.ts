import { describe, expect, it } from 'vitest'
import { describeCron } from './cronDescribe'

describe('cronDescribe（对齐后端 5 段 Cron 与 @every/@daily 宏）', () => {
  const fixedNow = new Date(2026, 11, 11, 10, 15, 30) // 2026-12-11 10:15:30 (周五)

  it('解析常见 5 段标准 Cron 并给出中文描述与下次触发时间', () => {
    const hourly = describeCron('0 * * * *', fixedNow)
    expect(hourly.valid).toBe(true)
    expect(hourly.description).toContain('每小时整点')
    expect(hourly.nextRunAt?.getHours()).toBe(11)
    expect(hourly.nextRunAt?.getMinutes()).toBe(0)
    expect(hourly.nextRunText).toContain('2026-12-11 11:00')

    const everyTenMin = describeCron('*/10 * * * *', fixedNow)
    expect(everyTenMin.valid).toBe(true)
    expect(everyTenMin.description).toContain('每 10 分钟')
    expect(everyTenMin.nextRunAt?.getMinutes()).toBe(20)

    const weekdayMorning = describeCron('30 9 * * 1-5', fixedNow)
    expect(weekdayMorning.valid).toBe(true)
    expect(weekdayMorning.description).toContain('周一至周五')
    expect(weekdayMorning.description).toContain('09:30')
    // 周五 10:15 之后下一个工作日 09:30 为下周一 2026-12-14
    expect(weekdayMorning.nextRunAt?.getDate()).toBe(14)

    const domNamedMonth = describeCron('0 2 1,15 jan,jul *', fixedNow)
    expect(domNamedMonth.valid).toBe(true)
    expect(domNamedMonth.description).toContain('1月、7月')
    expect(domNamedMonth.nextRunAt?.getFullYear()).toBe(2027)
    expect(domNamedMonth.nextRunAt?.getMonth()).toBe(0)
    expect(domNamedMonth.nextRunAt?.getDate()).toBe(1)

    const sundaySeven = describeCron('0 0 * * sun', fixedNow)
    expect(sundaySeven.valid).toBe(true)
    expect(sundaySeven.description).toContain('周日')
    expect(sundaySeven.nextRunAt?.getDate()).toBe(13)
  })

  it('支持后端一致的 @daily/@hourly/@weekly/@monthly/@yearly 与 @every 宏', () => {
    const daily = describeCron('@daily', fixedNow)
    expect(daily.valid).toBe(true)
    expect(daily.description).toContain('00:00')
    expect(daily.nextRunAt?.getDate()).toBe(12)

    const every30m = describeCron('@every 30m', fixedNow)
    expect(every30m.valid).toBe(true)
    expect(every30m.description).toBe('每隔 30 分钟执行')
    expect(every30m.nextRunAt?.getHours()).toBe(10)
    expect(every30m.nextRunAt?.getMinutes()).toBe(45)

    const everyCombo = describeCron('@every 1h15s', fixedNow)
    expect(everyCombo.valid).toBe(true)
    expect(everyCombo.description).toBe('每隔 1 小时 15 秒执行')
    expect(everyCombo.nextRunText).toContain('11:15:45')
  })

  it('拒绝 6 段秒级 Cron、越界数值、不可达日期及非法 @every 时长', () => {
    expect(describeCron('', fixedNow).valid).toBe(false)
    expect(describeCron('0 0 * * * *', fixedNow).valid).toBe(false) // 6 段
    expect(describeCron('60 * * * *', fixedNow).valid).toBe(false)
    expect(describeCron('0 25 * * *', fixedNow).valid).toBe(false)
    expect(describeCron('0 0 30 2 *', fixedNow).valid).toBe(false) // 2 月 30 日不可达
    expect(describeCron('0 5-2 * * *', fixedNow).valid).toBe(false) // start > end
    expect(describeCron('@every 0s', fixedNow).valid).toBe(false)
    expect(describeCron('@every 1d', fixedNow).valid).toBe(false) // Go ParseDuration 不支持 d
    expect(describeCron('@unknown', fixedNow).valid).toBe(false)
  })
})
