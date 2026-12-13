export interface ApiStatusEnvelope {
  success?: boolean
  message?: string
  detail?: string
}

/**
 * 提取后端 HTTP 200 但业务字段为 `{ success: false }` 的失败文案；成功返回 `null`。
 */
export function getApiFailureReason(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiStatusEnvelope).success === false) {
    const env = res as ApiStatusEnvelope
    const raw = typeof env.message === 'string' && env.message.trim()
      ? env.message.trim()
      : typeof env.detail === 'string' && env.detail.trim()
        ? env.detail.trim()
        : ''
    return raw || fallback
  }
  return null
}

/**
 * 断言后端写操作返回成功；若响应包含 `{ success: false }` 则抛出携带明确原因的 Error，
 * 阻止调用方继续执行乐观成功 Toast 或清脏状态。
 */
export function assertApiSuccess<T>(res: T, fallback = '操作失败，请稍后重试'): T {
  const reason = getApiFailureReason(res, fallback)
  if (reason) {
    throw new Error(reason)
  }
  return res
}
