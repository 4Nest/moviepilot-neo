import { afterEach, describe, expect, it, vi } from 'vitest'
import { createFetchSSE, parseSSEBuffer } from '@/lib/api/sse'

describe('Fetch-SSE 客户端', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('正确解析多行 data、event、id、retry 并保留未完成尾部', () => {
    const raw =
      ': keepalive\r\n' +
      'id: 101\r\n' +
      'event: batch\r\n' +
      'retry: 3000\r\n' +
      'data: {"seq":101}\r\n' +
      'data: {"seq":102}\r\n\r\n' +
      'event: progress\ndata: {"percent":50'

    const { events, remainder } = parseSSEBuffer(raw)
    expect(events).toHaveLength(1)
    expect(events[0]).toEqual({
      event: 'batch',
      id: '101',
      retry: 3000,
      data: '{"seq":101}\n{"seq":102}',
    })
    expect(remainder).toBe('event: progress\ndata: {"percent":50')
  })

  it('通过 fetch() 携带 Authorization Bearer 与 Last-Event-ID，不走 URL token', async () => {
    const encoder = new TextEncoder()
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(encoder.encode('id: 42\nevent: batch\ndata: [{"seq":42,"msg":"ok"}]\n\n'))
        controller.close()
      },
    })

    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(stream, {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      }),
    )

    const received: Array<{ event: string; id?: string; data: string }> = []
    await new Promise<void>(resolve => {
      createFetchSSE('system/logging/stream', {
        params: { scope: 'cloud115' },
        token: 'jwt-test-secret',
        lastEventId: '41',
        reconnect: false,
        onEvent: evt => received.push(evt),
        onClose: () => resolve(),
      })
    })

    expect(fetchSpy).toHaveBeenCalledTimes(1)
    const [calledUrl, init] = fetchSpy.mock.calls[0]
    expect(String(calledUrl)).toBe('/api/v1/system/logging/stream?scope=cloud115')
    expect(String(calledUrl)).not.toContain('token=')
    const headers = init?.headers as Record<string, string>
    expect(headers.Authorization).toBe('Bearer jwt-test-secret')
    expect(headers['Last-Event-ID']).toBe('41')
    expect(received).toHaveLength(1)
    expect(received[0].id).toBe('42')
  })
})
