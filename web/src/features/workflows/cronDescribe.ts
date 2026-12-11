/**
 * 前端 Cron 表达式解析、中文人类可读描述与下次触发时间计算器。
 * 语法与后端 `internal/scheduler/cron.go`（`ParseTrigger` / `ParseCron`）严格保持一致：
 * - 支持 `@every <Go duration>`（ns/us/µs/ms/s/m/h，正数）
 * - 支持 `@yearly` / `@annually` / `@monthly` / `@weekly` / `@daily` / `@midnight` / `@hourly`
 * - 支持标准 5 段 Cron（min hour dom mon dow），支持 `*`、`?`、`* /N`、`A-B`、`A-B/N`、逗号列表与月份/星期英文缩写
 * - 遵循 Vixie Cron 语义：dom 与 dow 均非通配时任一匹配即可，同时校验历法可达性（如拒绝 2 月 30 日）
 */

export interface CronDescribeResult {
  valid: boolean
  /** 人类可读中文描述（valid=true 时提供） */
  description?: string
  /** 下次触发时间（valid=true 时提供） */
  nextRunAt?: Date
  /** 格式化的下次触发时间文本 */
  nextRunText?: string
  /** 校验失败原因（valid=false 时提供） */
  error?: string
}

const MONTH_ALIASES: Record<string, number> = {
  jan: 1,
  feb: 2,
  mar: 3,
  apr: 4,
  may: 5,
  jun: 6,
  jul: 7,
  aug: 8,
  sep: 9,
  oct: 10,
  nov: 11,
  dec: 12,
}

const DOW_ALIASES: Record<string, number> = {
  sun: 0,
  mon: 1,
  tue: 2,
  wed: 3,
  thu: 4,
  fri: 5,
  sat: 6,
}

const MACRO_EXPANSIONS: Record<string, string> = {
  '@yearly': '0 0 1 1 *',
  '@annually': '0 0 1 1 *',
  '@monthly': '0 0 1 * *',
  '@weekly': '0 0 * * 0',
  '@daily': '0 0 * * *',
  '@midnight': '0 0 * * *',
  '@hourly': '0 * * * *',
}

const DOW_ZH = ['周日', '周一', '周二', '周三', '周四', '周五', '周六']

const MAX_DAY_OF_MONTH = [0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]

interface ParsedField {
  values: Set<number>
  sorted: number[]
  isWildcard: boolean
  raw: string
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

export function formatCronNextTime(date: Date, includeSeconds = false): string {
  const y = date.getFullYear()
  const m = pad2(date.getMonth() + 1)
  const d = pad2(date.getDate())
  const hh = pad2(date.getHours())
  const mm = pad2(date.getMinutes())
  const ss = pad2(date.getSeconds())
  const base = includeSeconds || date.getSeconds() !== 0 ? `${y}-${m}-${d} ${hh}:${mm}:${ss}` : `${y}-${m}-${d} ${hh}:${mm}`
  return `${base}（${DOW_ZH[date.getDay()]}）`
}

/**
 * 解析 Go `time.ParseDuration` 子集（正时长），返回毫秒数；失败返回 null。
 */
function parseGoDurationMs(raw: string): { ms: number; label: string } | null {
  const s = raw.trim()
  if (!s) return null
  if (s.startsWith('-')) return null
  const body = s.startsWith('+') ? s.slice(1) : s
  if (!body) return null

  const tokenRe = /(\d+(?:\.\d+)?)(ns|us|µs|μs|ms|s|m|h)/g
  let matchedLen = 0
  let totalMs = 0
  let match: RegExpExecArray | null

  while ((match = tokenRe.exec(body)) !== null) {
    if (match.index !== matchedLen) return null
    matchedLen = tokenRe.lastIndex
    const num = Number(match[1])
    const unit = match[2]
    if (!Number.isFinite(num) || num < 0) return null
    switch (unit) {
      case 'h':
        totalMs += num * 3600_000
        break
      case 'm':
        totalMs += num * 60_000
        break
      case 's':
        totalMs += num * 1000
        break
      case 'ms':
        totalMs += num
        break
      case 'us':
      case 'µs':
      case 'μs':
        totalMs += num / 1000
        break
      case 'ns':
        totalMs += num / 1_000_000
        break
      default:
        return null
    }
  }

  if (matchedLen !== body.length || totalMs <= 0) return null
  return { ms: totalMs, label: formatDurationZh(totalMs) }
}

function formatDurationZh(totalMs: number): string {
  if (totalMs < 1000) {
    const rounded = Math.round(totalMs * 100) / 100
    return `每隔 ${rounded} 毫秒`
  }
  const totalSec = Math.round(totalMs / 1000)
  if (Math.abs(totalMs - totalSec * 1000) > 1) {
    return `每隔 ${(totalMs / 1000).toFixed(2).replace(/\.?0+$/, '')} 秒`
  }
  const h = Math.floor(totalSec / 3600)
  const m = Math.floor((totalSec % 3600) / 60)
  const s = totalSec % 60
  const parts: string[] = []
  if (h > 0) parts.push(`${h} 小时`)
  if (m > 0) parts.push(`${m} 分钟`)
  if (s > 0) parts.push(`${s} 秒`)
  return `每隔 ${parts.join(' ')}`
}

function parseCronAtom(raw: string, minVal: number, maxVal: number, aliases?: Record<string, number>): number {
  const s = raw.trim().toLowerCase()
  if (!s) throw new Error(`字段值不能为空`)
  if (aliases && Object.prototype.hasOwnProperty.call(aliases, s)) {
    return aliases[s]
  }
  if (!/^\d+$/.test(s)) {
    throw new Error(`无效数值 "${raw}"`)
  }
  const v = Number(s)
  if (!Number.isInteger(v) || v < minVal || v > maxVal) {
    throw new Error(`数值 ${v} 超出范围 [${minVal}, ${maxVal}]`)
  }
  return v
}

function parseCronField(
  field: string,
  minVal: number,
  maxVal: number,
  aliases?: Record<string, number>,
  foldSevenToZero = false,
): ParsedField {
  const trimmed = field.trim()
  if (!trimmed) throw new Error('字段为空')
  const isWildcard = trimmed === '*' || trimmed === '?'
  const values = new Set<number>()

  for (const rawPart of trimmed.split(',')) {
    const part = rawPart.trim()
    if (!part) throw new Error('逗号分隔中存在空项')

    let step = 1
    let rangePart = part
    if (part.includes('/')) {
      const pieces = part.split('/')
      if (pieces.length !== 2) throw new Error(`步长语法错误 "${part}"`)
      rangePart = pieces[0]
      if (!/^\d+$/.test(pieces[1]) || Number(pieces[1]) <= 0) {
        throw new Error(`步长必须为正整数 "${pieces[1]}"`)
      }
      step = Number(pieces[1])
    }

    let start: number
    let end: number
    if (rangePart === '*' || rangePart === '?') {
      start = minVal
      end = foldSevenToZero && maxVal === 7 ? 6 : maxVal
    } else if (rangePart.includes('-')) {
      const bounds = rangePart.split('-')
      if (bounds.length !== 2) throw new Error(`区间语法错误 "${rangePart}"`)
      start = parseCronAtom(bounds[0], minVal, maxVal, aliases)
      end = parseCronAtom(bounds[1], minVal, maxVal, aliases)
      if (start > end) {
        throw new Error(`区间起点 ${start} 大于终点 ${end}`)
      }
    } else {
      const v = parseCronAtom(rangePart, minVal, maxVal, aliases)
      start = v
      if (part.includes('/')) {
        end = foldSevenToZero && maxVal === 7 ? 6 : maxVal
      } else {
        end = v
      }
    }

    for (let v = start; v <= end; v += step) {
      const normalized = foldSevenToZero && v === 7 ? 0 : v
      values.add(normalized)
    }
  }

  if (values.size === 0) {
    throw new Error('未匹配任何有效值')
  }
  const sorted = Array.from(values).sort((a, b) => a - b)
  return { values, sorted, isWildcard, raw: trimmed }
}

function hasReachableMonthDay(months: Set<number>, dom: Set<number>): boolean {
  for (let m = 1; m <= 12; m++) {
    if (!months.has(m)) continue
    for (let d = 1; d <= MAX_DAY_OF_MONTH[m]; d++) {
      if (dom.has(d)) return true
    }
  }
  return false
}

function dayMatches(date: Date, dom: ParsedField, dow: ParsedField): boolean {
  const domMatch = dom.values.has(date.getDate())
  const dowMatch = dow.values.has(date.getDay())
  if (dom.isWildcard && dow.isWildcard) return true
  if (dom.isWildcard) return dowMatch
  if (dow.isWildcard) return domMatch
  return domMatch || dowMatch
}

function computeNextCronRun(
  after: Date,
  minutes: ParsedField,
  hours: ParsedField,
  dom: ParsedField,
  months: ParsedField,
  dow: ParsedField,
): Date | undefined {
  const t = new Date(after.getTime())
  t.setSeconds(0, 0)
  t.setMinutes(t.getMinutes() + 1)
  const maxYear = t.getFullYear() + 8

  while (t.getFullYear() <= maxYear) {
    if (!months.values.has(t.getMonth() + 1)) {
      t.setFullYear(t.getFullYear(), t.getMonth() + 1, 1)
      t.setHours(0, 0, 0, 0)
      continue
    }
    if (!dayMatches(t, dom, dow)) {
      t.setFullYear(t.getFullYear(), t.getMonth(), t.getDate() + 1)
      t.setHours(0, 0, 0, 0)
      continue
    }
    if (!hours.values.has(t.getHours())) {
      t.setHours(t.getHours() + 1, 0, 0, 0)
      continue
    }
    if (!minutes.values.has(t.getMinutes())) {
      t.setMinutes(t.getMinutes() + 1, 0, 0)
      continue
    }
    return t
  }
  return undefined
}

function isStepWildcard(raw: string): number | null {
  const m = /^[*?]\/(\d+)$/.exec(raw.trim())
  return m ? Number(m[1]) : null
}

function formatDowList(sorted: number[]): string {
  if (sorted.length === 7) return '每天'
  if (sorted.length === 5 && sorted.every((d, i) => d === i + 1)) return '周一至周五'
  if (sorted.length === 2 && sorted[0] === 0 && sorted[1] === 6) return '周末'
  // 连续区间（且不含周日 0 的简单连续段）
  const isContiguous = sorted.length >= 3 && sorted.every((d, i) => i === 0 || d === sorted[i - 1] + 1)
  if (isContiguous) {
    return `${DOW_ZH[sorted[0]]}至${DOW_ZH[sorted[sorted.length - 1]]}`
  }
  return sorted.map(d => DOW_ZH[d]).join('、')
}

function formatNumberList(sorted: number[], unit: string, suffix = ''): string {
  return sorted.map(v => `${v}${unit}`).join('、') + suffix
}

function describeTimePart(minutes: ParsedField, hours: ParsedField): string {
  const minStep = isStepWildcard(minutes.raw)
  const hourStep = isStepWildcard(hours.raw)

  if (minutes.isWildcard && hours.isWildcard) {
    return '每分钟'
  }
  if (minStep !== null && hours.isWildcard) {
    return minStep === 1 ? '每分钟' : `每 ${minStep} 分钟`
  }
  if (hours.isWildcard) {
    if (minutes.sorted.length === 1 && minutes.sorted[0] === 0) {
      return '每小时整点'
    }
    return `每小时第 ${formatNumberList(minutes.sorted, '')} 分`
  }
  if (hourStep !== null) {
    if (minutes.isWildcard) {
      return `每 ${hourStep} 小时的每分钟`
    }
    if (minStep !== null) {
      return `每 ${hourStep} 小时的每 ${minStep} 分钟`
    }
    if (minutes.sorted.length === 1 && minutes.sorted[0] === 0) {
      return `每 ${hourStep} 小时整点`
    }
    return `每 ${hourStep} 小时第 ${formatNumberList(minutes.sorted, '')} 分`
  }
  if (minutes.isWildcard) {
    return `${formatNumberList(hours.sorted, ' 点')}每分钟`
  }
  if (minStep !== null) {
    return `${formatNumberList(hours.sorted, ' 点')}每 ${minStep} 分钟`
  }
  // 离散时刻组合（如 02:30、02:00 / 14:00）
  if (hours.sorted.length <= 4 && minutes.sorted.length <= 3 && hours.sorted.length * minutes.sorted.length <= 6) {
    const times: string[] = []
    for (const h of hours.sorted) {
      for (const m of minutes.sorted) {
        times.push(`${pad2(h)}:${pad2(m)}`)
      }
    }
    return times.join('、')
  }
  return `${formatNumberList(hours.sorted, ' 时')} ${formatNumberList(minutes.sorted, ' 分')}`
}

function describeStandardCron(
  minutes: ParsedField,
  hours: ParsedField,
  dom: ParsedField,
  months: ParsedField,
  dow: ParsedField,
): string {
  const timeText = describeTimePart(minutes, hours)
  const monthText = months.isWildcard
    ? ''
    : isStepWildcard(months.raw)
      ? `每 ${isStepWildcard(months.raw)} 个月的`
      : `${formatNumberList(months.sorted, '月')}`

  if (dom.isWildcard && dow.isWildcard) {
    if (months.isWildcard) {
      if (hours.isWildcard) return timeText
      if (isStepWildcard(hours.raw) !== null) return timeText
      return `每天 ${timeText}`
    }
    return `每年 ${monthText}每天 ${timeText}`
  }

  const domText = dom.isWildcard
    ? ''
    : isStepWildcard(dom.raw)
      ? `每 ${isStepWildcard(dom.raw)} 天`
      : `每月 ${formatNumberList(dom.sorted, ' 日')}`

  const dowText = dow.isWildcard
    ? ''
    : isStepWildcard(dow.raw)
      ? `每隔 ${isStepWildcard(dow.raw)} 天（按星期）`
      : `每${formatDowList(dow.sorted)}`.replace(/^每每天$/, '每天').replace(/^每周末$/, '每周末')

  const dateParts: string[] = []
  if (monthText) dateParts.push(`每年 ${monthText}`)
  if (domText && dowText) {
    dateParts.push(`${domText}或${dowText}`)
  } else if (domText) {
    dateParts.push(monthText ? domText.replace(/^每月 /, '') : domText)
  } else if (dowText) {
    dateParts.push(dowText)
  }

  return `${dateParts.join(' ')} ${timeText}`.trim()
}

/**
 * 解析 Cron 表达式并返回人类可读中文描述与下次触发时间；无效时返回错误信息。
 */
export function describeCron(expr: string, now: Date = new Date()): CronDescribeResult {
  const trimmed = expr.trim()
  if (!trimmed) {
    return { valid: false, error: 'Cron 表达式不能为空' }
  }

  const lower = trimmed.toLowerCase()
  if (lower.startsWith('@every ') || lower === '@every') {
    const durPart = trimmed.slice('@every'.length).trim()
    const parsedDur = parseGoDurationMs(durPart)
    if (!parsedDur) {
      return {
        valid: false,
        error: '无效的 @every 时长，示例：@every 10m、@every 1h30m（支持 h/m/s/ms）',
      }
    }
    const nextRunAt = new Date(now.getTime() + parsedDur.ms)
    const includeSec = parsedDur.ms < 60_000 || parsedDur.ms % 60_000 !== 0
    return {
      valid: true,
      description: `${parsedDur.label}执行`,
      nextRunAt,
      nextRunText: formatCronNextTime(nextRunAt, includeSec),
    }
  }

  const expanded = MACRO_EXPANSIONS[lower] ?? trimmed
  const fields = expanded.split(/\s+/).filter(Boolean)
  if (fields.length !== 5) {
    return {
      valid: false,
      error: `须为 5 段标准 Cron（分 时 日 月 周）或 @daily/@every 宏，当前为 ${fields.length} 段`,
    }
  }

  try {
    const minutes = parseCronField(fields[0], 0, 59)
    const hours = parseCronField(fields[1], 0, 23)
    const dom = parseCronField(fields[2], 1, 31)
    const months = parseCronField(fields[3], 1, 12, MONTH_ALIASES)
    const dow = parseCronField(fields[4], 0, 7, DOW_ALIASES, true)

    if (!hasReachableMonthDay(months.values, dom.values)) {
      return { valid: false, error: '指定的月日组合在历法上不可达（例如 2 月 30 日）' }
    }

    const nextRunAt = computeNextCronRun(now, minutes, hours, dom, months, dow)
    const description = describeStandardCron(minutes, hours, dom, months, dow)
    return {
      valid: true,
      description,
      nextRunAt,
      nextRunText: nextRunAt ? formatCronNextTime(nextRunAt) : undefined,
    }
  } catch (err) {
    return {
      valid: false,
      error: err instanceof Error ? err.message : 'Cron 表达式语法无效',
    }
  }
}
