import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const memoryStorage = new Map<string, string>()
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: (k: string) => memoryStorage.get(k) ?? null,
      setItem: (k: string, v: string) => {
        memoryStorage.set(k, String(v))
      },
      removeItem: (k: string) => {
        memoryStorage.delete(k)
      },
      clear: () => memoryStorage.clear(),
    },
  })
})

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { api } from '@/lib/api/client'
import * as sseModule from '@/lib/api/sse'
import { LogConsolePanel } from './LogConsolePanel'

// jsdom 无真实滚动视口高度，mock useVirtualizer 使所有测试行稳定渲染
vi.mock('@tanstack/react-virtual', () => ({
  useVirtualizer: ({ count }: { count: number }) => ({
    getTotalSize: () => count * 34,
    getVirtualItems: () =>
      Array.from({ length: count }, (_, index) => ({
        index,
        start: index * 34,
        size: 34,
        key: index,
      })),
    measureElement: () => {},
  }),
}))

describe('LogConsolePanel 高密度字段胶囊预览与 JSON 展开', () => {
  beforeEach(() => {
    vi.spyOn(sseModule, 'createFetchSSE').mockReturnValue({
      close: vi.fn(),
      getLastEventId: vi.fn(() => undefined),
    })
    vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [
            { scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: 0, warning_count_1h: 1, file_size: 4096 },
            { scope: 'search', label: '聚合搜索', level: 'INFO', error_count_1h: 0, warning_count_1h: 1, file_size: 2048 },
          ],
          total_bytes: 6144,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        return {
          items: [
            {
              seq: 101,
              ts_ms: 1760000000000,
              level: 'INFO',
              scope: 'search',
              msg: '多站聚合搜索完成：保留 12 条',
              trace_id: 'abcdef1234567890',
              span_ms: 850,
              fields: {
                site: 'audiences',
                succeeded: 5,
                failed: 1,
                count: 12,
                extra_detail: 'full-json-marker-xyz',
              },
            },
          ],
        }
      }
      return { items: [] }
    })
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('行内默认展示高价值等宽字段胶囊，点击日志行仍可展开完整 JSON', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('多站聚合搜索完成：保留 12 条')).toBeTruthy()
    })

    const pillsContainer = screen.getByTestId('log-field-pills')
    expect(pillsContainer.textContent).toContain('site:')
    expect(pillsContainer.textContent).toContain('audiences')
    expect(pillsContainer.textContent).toContain('failed:')
    expect(pillsContainer.textContent).toContain('1')
    // 折叠态尚未渲染完整 JSON 独有字段
    expect(screen.queryByText(/full-json-marker-xyz/)).toBeNull()

    // 点击日志行后展开完整 JSON
    fireEvent.click(screen.getByText('多站聚合搜索完成：保留 12 条'))
    await waitFor(() => {
      expect(screen.getByText(/full-json-marker-xyz/)).toBeTruthy()
    })
  })
})
