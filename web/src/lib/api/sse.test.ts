import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAuthStore } from '@/stores/authStore'
import { createFetchSSE } from './sse'

describe('createFetchSSE 鉴权与非重试 4xx 守卫', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    useAuthStore.setState({
      token: 'valid-token',
      user: { id: 1, name: 'admin', is_superuser: true },
    })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
    useAuthStore.setState({ token: null, user: null })
  })

  it('收到 401 时调用 resetSession 并立即终止重连', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 401 }))
    vi.stubGlobal('fetch', fetchMock)

    const onError = vi.fn()
    const onClose = vi.fn()

    const handle = createFetchSSE('system/logging', {
      reconnect: true,
      maxRetries: 12,
      initialRetryMs: 100,
      onEvent: vi.fn(),
      onError,
      onClose,
    })

    await vi.advanceTimersByTimeAsync(5000)

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(useAuthStore.getState().token).toBeNull()
    expect(useAuthStore.getState().user).toBeNull()
    expect(onError).toHaveBeenCalledTimes(1)
    expect(onError.mock.calls[0][1]).toBeUndefined()
    expect(onClose).toHaveBeenCalledTimes(1)
    handle.close()
  })

  it('收到 403 / 404 时直接报错回调并停止重连，不清空会话', async () => {
    for (const status of [403, 404]) {
      useAuthStore.setState({
        token: 'valid-token',
        user: { id: 1, name: 'admin', is_superuser: true },
      })
      const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status }))
      vi.stubGlobal('fetch', fetchMock)

      const onError = vi.fn()
      const onClose = vi.fn()

      const handle = createFetchSSE('system/logging', {
        reconnect: true,
        maxRetries: 12,
        initialRetryMs: 100,
        onEvent: vi.fn(),
        onError,
        onClose,
      })

      await vi.advanceTimersByTimeAsync(5000)

      expect(fetchMock).toHaveBeenCalledTimes(1)
      expect(useAuthStore.getState().token).toBe('valid-token')
      expect(onError).toHaveBeenCalledTimes(1)
      expect(onError.mock.calls[0][1]).toBeUndefined()
      expect(onClose).toHaveBeenCalledTimes(1)
      handle.close()
    }
  })
})
