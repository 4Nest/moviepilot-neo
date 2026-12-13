import { useAuthStore } from '@/stores/authStore'
import { buildApiUrl, type RequestOptions } from './client'

export interface SSEMessage {
  event: string
  data: string
  id?: string
  retry?: number
}

export interface FetchSSEOptions {
  params?: RequestOptions['params']
  token?: string | null
  lastEventId?: string
  reconnect?: boolean
  maxRetries?: number
  initialRetryMs?: number
  maxRetryMs?: number
  onOpen?: () => void
  onEvent: (msg: SSEMessage) => void
  onError?: (err: Error, retryInMs?: number) => void
  onClose?: () => void
}

export interface FetchSSEHandle {
  close: () => void
  getLastEventId: () => string | undefined
}

/**
 * 纯函数解析 SSE 文本流缓冲，返回已完成的事件数组与未完成的尾部残留。
 * 严格遵循 WHATWG EventStream 规范（支持 \r\n、多行 data、event/id/retry 与注释行）。
 */
export function parseSSEBuffer(buffer: string): { events: SSEMessage[]; remainder: string } {
  const normalized = buffer.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
  const blocks = normalized.split('\n\n')
  const remainder = blocks.pop() ?? ''
  const events: SSEMessage[] = []

  for (const block of blocks) {
    if (!block.trim()) continue
    let event = 'message'
    let id: string | undefined
    let retry: number | undefined
    const dataLines: string[] = []

    for (const line of block.split('\n')) {
      if (!line || line.startsWith(':')) continue
      const colonIdx = line.indexOf(':')
      const field = colonIdx === -1 ? line : line.slice(0, colonIdx)
      let value = colonIdx === -1 ? '' : line.slice(colonIdx + 1)
      if (value.startsWith(' ')) value = value.slice(1)

      if (field === 'event') event = value || 'message'
      else if (field === 'data') dataLines.push(value)
      else if (field === 'id' && !value.includes('\0')) id = value
      else if (field === 'retry') {
        const parsed = Number.parseInt(value, 10)
        if (!Number.isNaN(parsed) && parsed >= 0) retry = parsed
      }
    }

    if (dataLines.length > 0 || id !== undefined) {
      events.push({
        event,
        data: dataLines.join('\n'),
        id,
        retry,
      })
    }
  }

  return { events, remainder }
}

/**
 * 基于 fetch() + ReadableStream 的认证 SSE 客户端：
 * - 自动携带 Authorization: Bearer <token>，禁止通过 URL 拼接敏感凭据；
 * - 携带 Last-Event-ID 实现日志流与聚搜流断线无损续传；
 * - 内置指数退避重连与 AbortController 干净释放。
 */
export function createFetchSSE(path: string, options: FetchSSEOptions): FetchSSEHandle {
  const {
    params,
    reconnect = true,
    maxRetries = 12,
    initialRetryMs = 1000,
    maxRetryMs = 15000,
    onOpen,
    onEvent,
    onError,
    onClose,
  } = options

  let closed = false
  let controller: AbortController | null = null
  let timer: ReturnType<typeof setTimeout> | null = null
  let retryCount = 0
  let serverRetryMs: number | null = null
  let lastEventId: string | undefined = options.lastEventId

  const connect = async () => {
    if (closed) return
    controller = new AbortController()
    const url = buildApiUrl(path, params)
    const token = options.token !== undefined ? options.token : useAuthStore.getState().token
    const headers: Record<string, string> = {
      Accept: 'text/event-stream',
      'Cache-Control': 'no-cache',
    }
    if (token) headers.Authorization = `Bearer ${token}`
    if (lastEventId) headers['Last-Event-ID'] = lastEventId

    try {
      const response = await fetch(url, {
        method: 'GET',
        headers,
        signal: controller.signal,
        credentials: 'same-origin',
      })

      if (!response.ok) {
        const status = response.status
        const err = new Error(`SSE 连接失败 (${status})`)
        if (status === 401) {
          useAuthStore.getState().resetSession()
          closed = true
          onError?.(err)
          onClose?.()
          return
        }
        // 非重试 4xx（403/404 等，排除 408 超时与 429 限流）直接报错并终止重连，避免盲目空重试 12 次
        if (status >= 400 && status < 500 && status !== 408 && status !== 429) {
          closed = true
          onError?.(err)
          onClose?.()
          return
        }
        throw err
      }
      if (!response.body) {
        throw new Error('响应流不支持 ReadableStream')
      }

      retryCount = 0
      onOpen?.()

      const reader = response.body.getReader()
      const decoder = new TextDecoder('utf-8')
      let buffer = ''

      while (!closed) {
        const { done, value } = await reader.read()
        if (done) break
        buffer += decoder.decode(value, { stream: true })
        const { events, remainder } = parseSSEBuffer(buffer)
        buffer = remainder

        for (const evt of events) {
          if (evt.id !== undefined) lastEventId = evt.id
          if (evt.retry !== undefined) serverRetryMs = evt.retry
          onEvent(evt)
        }
      }

      // 流正常结束（例如搜种 done 事件后后端关闭流）
      if (!closed) {
        if (!reconnect) {
          onClose?.()
          return
        }
        scheduleReconnect(new Error('SSE 流已断开'))
      }
    } catch (err) {
      if (closed || (err instanceof Error && err.name === 'AbortError')) return
      const error = err instanceof Error ? err : new Error(String(err))
      if (!reconnect || retryCount >= maxRetries) {
        onError?.(error)
        onClose?.()
        return
      }
      scheduleReconnect(error)
    }
  }

  const scheduleReconnect = (err: Error) => {
    retryCount += 1
    const backoff = serverRetryMs ?? Math.min(initialRetryMs * 2 ** (retryCount - 1), maxRetryMs)
    onError?.(err, backoff)
    timer = setTimeout(() => {
      if (!closed) void connect()
    }, backoff)
  }

  void connect()

  return {
    close: () => {
      closed = true
      if (timer) clearTimeout(timer)
      controller?.abort()
    },
    getLastEventId: () => lastEventId,
  }
}
