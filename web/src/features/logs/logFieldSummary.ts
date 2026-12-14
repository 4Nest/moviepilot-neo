export type LogFieldPillTone = 'neutral' | 'accent' | 'warn' | 'err'

export interface LogFieldPill {
  key: string
  label: string
  value: string
  fullValue: string
  tone: LogFieldPillTone
}

interface FieldSpec {
  key: string
  label: string
  tone?: LogFieldPillTone
  skipZero?: boolean
  skipIfInMessage?: boolean
  format?: (raw: unknown) => string
}

const IGNORED_KEYS = new Set([
  'span_ms',
  'elapsed_ms',
  'trace_id',
  'template_key',
  'job_id',
  'trigger',
])

const SENSITIVE_KEY_PARTS = [
  'cookie',
  'token',
  'secret',
  'password',
  'passwd',
  'passkey',
  'apikey',
  'api_key',
  'authorization',
  'seid',
  'credential',
  'private_key',
]

export function isSensitiveKey(key: string): boolean {
  const low = key.trim().toLowerCase()
  if (low === 'uid' || low === 'cid' || low === 'kid' || low === 'seid') return true
  return SENSITIVE_KEY_PARTS.some(part => low.includes(part))
}

const REDACTED_VALUE = '[REDACTED]'

function sanitizeLogValue(value: unknown, seen: WeakSet<object>, depth: number): unknown {
  if (value === null || value === undefined || typeof value !== 'object') {
    return value
  }
  if (depth > 12) return '[TRUNCATED]'
  if (seen.has(value)) return '[CIRCULAR]'
  seen.add(value)

  if (Array.isArray(value)) {
    return value.map(item => sanitizeLogValue(item, seen, depth + 1))
  }

  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
    if (isSensitiveKey(k)) {
      out[k] = v === null || v === undefined || v === '' ? v : REDACTED_VALUE
    } else {
      out[k] = sanitizeLogValue(v, seen, depth + 1)
    }
  }
  return out
}

/**
 * 递归脱敏结构化日志字段中的敏感凭据键（cookie/token/secret/passkey/password/authorization/uid/cid 等），
 * 在展开 JSON 预览、链路树详情及一键复制输出前统一调用。
 */
export function sanitizeLogFields<T extends Record<string, unknown>>(fields: T): Record<string, unknown>
export function sanitizeLogFields(fields: undefined | null): undefined
export function sanitizeLogFields(fields?: Record<string, unknown> | null): Record<string, unknown> | undefined
export function sanitizeLogFields(fields?: Record<string, unknown> | null): Record<string, unknown> | undefined {
  if (!fields || typeof fields !== 'object') return undefined
  return sanitizeLogValue(fields, new WeakSet<object>(), 0) as Record<string, unknown>
}

function compactPath(raw: unknown): string {
  const s = String(raw ?? '').trim()
  if (!s) return ''
  const parts = s.replace(/\\/g, '/').split('/').filter(Boolean)
  if (parts.length === 0) return s
  if (parts.length === 1) return parts[0]
  return parts[parts.length - 1]
}

function compactHash(raw: unknown): string {
  const s = String(raw ?? '').trim()
  if (s.length <= 10) return s
  return s.slice(0, 8)
}

function truncateText(s: string, maxLen: number): string {
  if (s.length <= maxLen) return s
  return `${s.slice(0, Math.max(1, maxLen - 1))}…`
}

const HIGH_VALUE_SPECS: FieldSpec[] = [
  { key: 'error', label: 'err', tone: 'err', skipIfInMessage: true },
  { key: 'reason', label: 'reason', tone: 'warn', skipIfInMessage: true },
  { key: 'site', label: 'site', tone: 'accent', skipIfInMessage: true },
  { key: 'downloader', label: 'dl', tone: 'accent', skipIfInMessage: true },
  { key: 'server', label: 'srv', tone: 'accent', skipIfInMessage: true },
  { key: 'channel', label: 'ch', tone: 'accent', skipIfInMessage: true },
  { key: 'to_channel', label: 'to', tone: 'accent' },
  { key: 'mode', label: 'mode', tone: 'neutral', skipIfInMessage: true },
  { key: 'action', label: 'act', tone: 'neutral' },
  { key: 'title', label: 'title', tone: 'neutral', skipIfInMessage: true },
  { key: 'name', label: 'name', tone: 'neutral', skipIfInMessage: true },
  { key: 'wf_name', label: 'wf', tone: 'accent', skipIfInMessage: true },
  { key: 'job_name', label: 'job', tone: 'accent', skipIfInMessage: true },
  { key: 'failed', label: 'failed', tone: 'warn', skipZero: true },
  { key: 'dead', label: 'dead', tone: 'warn', skipZero: true },
  { key: 'reaped', label: 'reaped', tone: 'warn', skipZero: true },
  { key: 'succeeded', label: 'ok', tone: 'neutral', skipZero: true },
  { key: 'selected', label: 'sel', tone: 'neutral', skipZero: true },
  { key: 'matched', label: 'hit', tone: 'neutral', skipZero: true },
  { key: 'count', label: 'cnt', tone: 'neutral' },
  { key: 'raw_count', label: 'raw', tone: 'neutral', skipZero: true },
  { key: 'l1_filtered', label: 'l1', tone: 'neutral', skipZero: true },
  { key: 'dup_skipped', label: 'dup', tone: 'neutral', skipZero: true },
  { key: 'cleaned', label: 'clean', tone: 'neutral', skipZero: true },
  { key: 'sources', label: 'src', tone: 'neutral' },
  { key: 'storage', label: 'disk', tone: 'neutral', skipIfInMessage: true },
  { key: 'category', label: 'cat', tone: 'neutral' },
  { key: 'tags', label: 'tags', tone: 'neutral' },
  { key: 'hash', label: 'hash', tone: 'neutral', format: compactHash },
  { key: 'sub_id', label: 'sub', tone: 'neutral', skipZero: true },
  { key: 'wf_id', label: 'wf#', tone: 'neutral', skipZero: true },
  { key: 'transfer_id', label: 'tf#', tone: 'neutral', skipZero: true },
  { key: 'save_path', label: 'path', tone: 'neutral', format: compactPath },
  { key: 'strm_path', label: 'strm', tone: 'neutral', format: compactPath },
]

function formatScalarValue(raw: unknown): string | null {
  if (raw === null || raw === undefined) return null
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    return trimmed ? trimmed : null
  }
  if (typeof raw === 'number') {
    if (!Number.isFinite(raw)) return null
    return String(raw)
  }
  if (typeof raw === 'boolean') {
    return raw ? 'true' : null
  }
  if (Array.isArray(raw)) {
    if (raw.length === 0) return null
    const scalars = raw.filter(v => typeof v === 'string' || typeof v === 'number').map(v => String(v).trim()).filter(Boolean)
    if (scalars.length === 0) return `${raw.length}项`
    return scalars.slice(0, 2).join(',') + (scalars.length > 2 ? `+${scalars.length - 2}` : '')
  }
  return null
}

/**
 * 从结构化日志 rec.fields 中按高信噪比优先级提炼最多 maxCount 个内联微标签胶囊。
 * - 自动过滤敏感凭据键与已在行首尾展示的 trace_id / span_ms / elapsed_ms
 * - 若字段值已完整出现在主消息中且存在其他更有信息增量的字段，优先保留新增量字段
 */
export function extractHighValueFieldPills(
  fields?: Record<string, unknown>,
  message = '',
  maxCount = 4,
): LogFieldPill[] {
  if (!fields || maxCount <= 0) return []
  const msgLower = message.toLowerCase()
  const primary: LogFieldPill[] = []
  const secondary: LogFieldPill[] = []
  const usedKeys = new Set<string>()

  const pushSpec = (spec: FieldSpec) => {
    if (!(spec.key in fields) || isSensitiveKey(spec.key) || IGNORED_KEYS.has(spec.key)) return
    const raw = fields[spec.key]
    if (spec.skipZero && (raw === 0 || raw === '0' || raw === false)) return
    const formatted = spec.format ? spec.format(raw) : formatScalarValue(raw)
    if (!formatted) return

    usedKeys.add(spec.key)
    const fullValue = typeof raw === 'string' ? raw.trim() : formatted
    const maxLen = spec.key === 'error' ? 28 : spec.key === 'title' ? 24 : 20
    const pill: LogFieldPill = {
      key: spec.key,
      label: spec.label,
      value: truncateText(formatted, maxLen),
      fullValue,
      tone: spec.tone || 'neutral',
    }
    const alreadyInMsg =
      Boolean(spec.skipIfInMessage) &&
      fullValue.length >= 2 &&
      msgLower.includes(fullValue.toLowerCase())

    if (alreadyInMsg) {
      secondary.push(pill)
    } else {
      primary.push(pill)
    }
  }

  for (const spec of HIGH_VALUE_SPECS) {
    pushSpec(spec)
    if (primary.length >= maxCount) break
  }

  const out = primary.slice(0, maxCount)
  if (out.length < maxCount) {
    for (const pill of secondary) {
      if (out.length >= maxCount) break
      out.push(pill)
    }
  }

  // 若精选字典仍不足 maxCount，兜底补充剩余非敏感标量字段
  if (out.length < maxCount) {
    for (const [k, raw] of Object.entries(fields)) {
      if (out.length >= maxCount) break
      if (usedKeys.has(k) || IGNORED_KEYS.has(k) || isSensitiveKey(k)) continue
      const formatted = formatScalarValue(raw)
      if (!formatted || formatted === '0') continue
      out.push({
        key: k,
        label: k,
        value: truncateText(formatted, 20),
        fullValue: typeof raw === 'string' ? raw.trim() : formatted,
        tone: 'neutral',
      })
    }
  }

  return out
}
