import { describe, expect, it } from 'vitest'
import { extractHighValueFieldPills, sanitizeLogFields } from './logFieldSummary'

describe('extractHighValueFieldPills', () => {
  it('按高信噪比优先级提炼最多 4 个字段并跳过敏感键与时间/追踪元字段', () => {
    const pills = extractHighValueFieldPills(
      {
        site: 'audiences',
        downloader: 'qBittorrent',
        count: 18,
        failed: 2,
        succeeded: 16,
        span_ms: 420,
        elapsed_ms: 420,
        trace_id: 'abc12345',
        cookie: 'UID=123; SEID=secret',
        token: 'tok_secret',
        password: 'pwd',
      },
      '多站聚合搜索完成',
      4,
    )

    expect(pills).toHaveLength(4)
    expect(pills.map(p => p.key)).toEqual(['site', 'downloader', 'failed', 'succeeded'])
    expect(pills[0]).toMatchObject({ label: 'site', value: 'audiences', tone: 'accent' })
    expect(pills[2]).toMatchObject({ label: 'failed', value: '2', tone: 'warn' })
    expect(pills.some(p => ['cookie', 'token', 'password', 'span_ms', 'trace_id'].includes(p.key))).toBe(false)
  })

  it('已出现在主消息中的字段退后排序，优先展示增量指标并截断超长文本与哈希', () => {
    const pills = extractHighValueFieldPills(
      {
        downloader: 'qBittorrent',
        site: 'HDHome',
        title: 'Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR10',
        hash: 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678',
        failed: 0,
      },
      '已推送下载任务至 qBittorrent',
      4,
    )

    expect(pills.map(p => p.key)).toEqual(['site', 'title', 'hash', 'downloader'])
    expect(pills.find(p => p.key === 'hash')?.value).toBe('a1b2c3d4')
    expect(pills.find(p => p.key === 'title')?.value.endsWith('…')).toBe(true)
    expect(pills.some(p => p.key === 'failed')).toBe(false)
  })

  it('错误与原因字段呈现 err/warn 语义色调并支持 compact 数量上限', () => {
    const pills = extractHighValueFieldPills(
      {
        error: 'connection refused: 127.0.0.1:8080',
        reason: 'auth_failed',
        downloader: 'TR-Main',
        count: 1,
      },
      '连接下载器异常',
      3,
    )

    expect(pills).toHaveLength(3)
    expect(pills[0]).toMatchObject({ key: 'error', tone: 'err' })
    expect(pills[1]).toMatchObject({ key: 'reason', tone: 'warn' })
    expect(pills[2]).toMatchObject({ key: 'downloader', tone: 'accent' })
  })
})

describe('sanitizeLogFields', () => {
  it('递归脱敏顶层与嵌套对象/数组中的敏感凭据字段为 [REDACTED]', () => {
    const sanitized = sanitizeLogFields({
      site: 'audiences',
      cookie: 'UID=123; SEID=abc',
      token: 'tok_secret_value',
      uid: 'u-999',
      cid: 'c-888',
      nested: {
        authorization: 'Bearer xyz',
        api_key: 'sk-12345',
        passkey: 'pk-secret',
        safe: 'keep-me',
      },
      items: [{ password: 'pwd', label: 'ok' }],
    })

    expect(sanitized).toEqual({
      site: 'audiences',
      cookie: '[REDACTED]',
      token: '[REDACTED]',
      uid: '[REDACTED]',
      cid: '[REDACTED]',
      nested: {
        authorization: '[REDACTED]',
        api_key: '[REDACTED]',
        passkey: '[REDACTED]',
        safe: 'keep-me',
      },
      items: [{ password: '[REDACTED]', label: 'ok' }],
    })
  })
})
