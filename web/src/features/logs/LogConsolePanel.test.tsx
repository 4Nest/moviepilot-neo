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

import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { api } from '@/lib/api/client'
import * as sseModule from '@/lib/api/sse'
import { LogConsolePanel } from './LogConsolePanel'
import { resolveLogTroubleshootingHint } from './logTroubleshooting'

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

describe('LogConsolePanel 防眼花日志主干、字段开关与重复折叠', () => {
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

  it('默认采用极简 4 列主干行（收起行内字段胶囊），支持工具栏「字段」开关切换与点击展开完整 JSON', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('多站聚合搜索完成：保留 12 条')).toBeTruthy()
    })

    // 默认收起行末彩色字段胶囊，保持高可读性主干
    expect(screen.queryByTestId('log-field-pills')).toBeNull()
    // 折叠态尚未渲染完整 JSON 独有字段
    expect(screen.queryByText(/full-json-marker-xyz/)).toBeNull()

    // 点击「视图选项」Popover 中的「行内字段」开关开启行内字段标签
    fireEvent.click(screen.getByRole('button', { name: '视图选项' }))
    const fieldToggleBtn = await screen.findByRole('button', { name: /行内字段/ })
    expect(fieldToggleBtn.getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(fieldToggleBtn)

    await waitFor(() => {
      const pillsContainer = screen.getByTestId('log-field-pills')
      expect(pillsContainer.textContent).toContain('site:')
      expect(pillsContainer.textContent).toContain('audiences')
      expect(pillsContainer.textContent).toContain('failed:')
      expect(pillsContainer.textContent).toContain('1')
      // 开启后非 err 字段统一采用低饱和度单色中性胶囊，告别刺眼红/黄/紫边框块
      const pillNodes = Array.from(pillsContainer.children)
      expect(pillNodes.length).toBeGreaterThan(0)
      for (const node of pillNodes) {
        expect(node.className).toContain('bg-[var(--tile-bg)]')
        expect(node.className).not.toContain('status-warn-soft')
      }
    })
    expect(fieldToggleBtn.getAttribute('aria-pressed')).toBe('true')

    // 再次点击可重新收起
    fireEvent.click(fieldToggleBtn)
    await waitFor(() => {
      expect(screen.queryByTestId('log-field-pills')).toBeNull()
    })

    // 关闭视图 Popover，再点击日志行主干平滑展开完整 JSON 与可点击 trace_id
    fireEvent.click(screen.getByRole('button', { name: '视图选项' }))
    fireEvent.click(screen.getByText('多站聚合搜索完成：保留 12 条'))
    await waitFor(() => {
      expect(screen.getByText(/full-json-marker-xyz/)).toBeTruthy()
      expect(screen.getByText(/abcdef1234567890/)).toBeTruthy()
    })
  })

  it('自动折叠相邻同类/同错日志，展示次数徽标，展开支持同组记录与 trace 快捷切换并可关闭折叠', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [
            { scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: 4, warning_count_1h: 0, file_size: 4096 },
            { scope: 'download', label: '下载器', level: 'INFO', error_count_1h: 4, warning_count_1h: 0, file_size: 2048 },
          ],
          total_bytes: 6144,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        return {
          items: [
            // 连续 3 条相邻且 scope + level + msg 完全相同的 ERROR（seq 405 最新）
            {
              seq: 405,
              ts_ms: 1760000005000,
              level: 'ERROR',
              scope: 'download',
              msg: '连接 qBittorrent 超时',
              trace_id: 'trace_latest_405',
              span_ms: 3001,
              fields: { error: 'dial tcp timeout #3', attempt: 3 },
            },
            {
              seq: 404,
              ts_ms: 1760000004000,
              level: 'ERROR',
              scope: 'download',
              msg: '连接 qBittorrent 超时',
              trace_id: 'trace_middle_404',
              span_ms: 3002,
              fields: { error: 'dial tcp timeout #2', attempt: 2 },
            },
            {
              seq: 403,
              ts_ms: 1760000003000,
              level: 'ERROR',
              scope: 'download',
              msg: '连接 qBittorrent 超时',
              trace_id: 'trace_oldest_403',
              span_ms: 3003,
              fields: { error: 'dial tcp timeout #1', attempt: 1 },
            },
            // 中间穿插一条不同消息
            {
              seq: 402,
              ts_ms: 1760000002000,
              level: 'INFO',
              scope: 'download',
              msg: '开始探测下载器心跳',
              trace_id: 'trace_ping_402',
            },
            // 非相邻的同错日志不应被跨行合并
            {
              seq: 401,
              ts_ms: 1760000001000,
              level: 'ERROR',
              scope: 'download',
              msg: '连接 qBittorrent 超时',
              trace_id: 'trace_separate_401',
            },
          ],
        }
      }
      if (endpoint.startsWith('system/logging/trace/')) {
        return {
          items: [
            {
              seq: 404,
              ts_ms: 1760000004000,
              level: 'ERROR',
              scope: 'download',
              msg: '连接 qBittorrent 超时',
              trace_id: 'trace_middle_404',
              fields: { error: 'dial tcp timeout #2', attempt: 2 },
            },
          ],
        }
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { container } = render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('开始探测下载器心跳')).toBeTruthy()
    })

    // 5 条原始日志自动折叠为 3 行（[405,404,403] ×3 + [402] + [401]）
    const rows = Array.from(container.querySelectorAll('[data-index]'))
    expect(rows.length).toBe(3)
    const repeatBadge = screen.getByTestId('log-repeat-badge')
    expect(repeatBadge.textContent).toBe('×3')

    // 验证 ERROR 行遵循 craft-floor 规范（无侧边硬竖条，使用克制微染背景与等宽圆点标）
    expect(rows[0].className).not.toContain('border-l-[2px]')
    expect(rows[0].className).toContain('bg-[color-mix(in_srgb,var(--status-err)_3.5%,transparent)]')

    // 点击折叠行主干独立 <button aria-expanded> 展开（无嵌套子 button）
    const primaryToggle = within(rows[0] as HTMLElement).getByRole('button', { expanded: false })
    expect(primaryToggle.querySelector('button')).toBeNull()
    fireEvent.click(primaryToggle)
    await waitFor(() => {
      expect(screen.getByText(/dial tcp timeout #3/)).toBeTruthy()
      expect(screen.getByTestId('log-repeat-group-list')).toBeTruthy()
      expect(screen.getByTestId('log-action-hint')).toBeTruthy()
      expect(screen.getByText('检查下载器配置')).toBeTruthy()
    })

    // 切换到同组中的第 2 条记录 (#404) 查看其详情
    const seq404Btn = screen.getByRole('button', { name: /#404/ })
    fireEvent.click(seq404Btn)
    await waitFor(() => {
      expect(screen.getByText(/dial tcp timeout #2/)).toBeTruthy()
    })

    // 打开「视图选项」Popover 关闭「折叠重复」后恢复展开全部 5 行
    fireEvent.click(screen.getByRole('button', { name: '视图选项' }))
    const collapseToggle = await screen.findByRole('button', { name: /折叠重复/ })
    expect(collapseToggle.getAttribute('aria-pressed')).toBe('true')
    fireEvent.click(collapseToggle)
    await waitFor(() => {
      expect(container.querySelectorAll('[data-index]').length).toBe(5)
      expect(screen.queryByTestId('log-repeat-badge')).toBeNull()
    })

    // 重新开启折叠并点击折叠组内 trace 快捷筛选按钮
    fireEvent.click(collapseToggle)
    await waitFor(() => {
      expect(screen.getByTestId('log-repeat-badge')).toBeTruthy()
      expect(screen.getByTestId('log-repeat-group-list')).toBeTruthy()
    })
    const groupList = screen.getByTestId('log-repeat-group-list')
    const traceFilterBtn = within(groupList).getByTitle('按 trace:trace_middle_404 筛选完整链路')
    fireEvent.click(traceFilterBtn)
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('system/logging/trace/trace_middle_404')
    })
  })

  it('链路视图可按 trace_id 聚合分组，且主干行 trace_id 默认降噪为 hover 显式展示', async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('多站聚合搜索完成：保留 12 条')).toBeTruthy()
    })

    // 行内 trace 按钮降噪：非高亮紫色块，支持 hover 显现
    const traceBtn = screen.getByTitle('按 trace:abcdef1234567890 筛选完整链路')
    expect(traceBtn.className).toContain('group-hover:opacity-100')
    expect(traceBtn.className).not.toContain('bg-[var(--accent-soft)]')

    // 切换到「链路」视图并展开分组
    fireEvent.click(screen.getByRole('button', { name: /链路/ }))
    await waitFor(() => {
      expect(screen.getByText('abcdef1234567890')).toBeTruthy()
    })
    fireEvent.click(screen.getByText('abcdef1234567890'))
    await waitFor(() => {
      expect(screen.getByText(/full-json-marker-xyz/)).toBeTruthy()
    })
  })

  it('默认最新日志在最顶行：正确处理后端倒序 query 与 SSE 实时推送，并支持正倒序切换', async () => {
    let sseOnEvent: ((evt: { event: string; data: string; id?: string }) => void) | undefined
    vi.spyOn(sseModule, 'createFetchSSE').mockImplementation((_endpoint, opts) => {
      sseOnEvent = opts?.onEvent
      return {
        close: vi.fn(),
        getLastEventId: vi.fn(() => undefined),
      }
    })
    vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [{ scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: 0, warning_count_1h: 0, file_size: 1024 }],
          total_bytes: 1024,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        // 真实后端 /system/logging/query 返回倒序（seq 从大到小）
        return {
          items: [
            { seq: 202, ts_ms: 1760000002000, level: 'INFO', scope: 'download', msg: '较新历史日志' },
            { seq: 201, ts_ms: 1760000001000, level: 'INFO', scope: 'download', msg: '较早历史日志' },
          ],
        }
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { container } = render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('较新历史日志')).toBeTruthy()
      expect(screen.getByText('较早历史日志')).toBeTruthy()
    })

    const getRowTexts = () =>
      Array.from(container.querySelectorAll('[data-index]')).map(el => el.textContent || '')

    // 默认最新在前：seq 202 在第 0 行，seq 201 在第 1 行
    let rows = getRowTexts()
    expect(rows[0]).toContain('较新历史日志')
    expect(rows[1]).toContain('较早历史日志')

    // SSE 推送最新日志 seq 203，应自动置顶到第 0 行
    expect(sseOnEvent).toBeDefined()
    act(() => {
      sseOnEvent?.({
        event: 'batch',
        id: '203',
        data: JSON.stringify([{ seq: 203, ts_ms: 1760000003000, level: 'WARN', scope: 'download', msg: 'SSE 最新实时日志' }]),
      })
    })

    await waitFor(() => {
      expect(screen.getByText('SSE 最新实时日志')).toBeTruthy()
    })
    rows = getRowTexts()
    expect(rows[0]).toContain('SSE 最新实时日志')
    expect(rows[1]).toContain('较新历史日志')
    expect(rows[2]).toContain('较早历史日志')

    // 打开「视图选项」Popover 点击排序切换按钮后变为最早在前（升序）
    fireEvent.click(screen.getByRole('button', { name: '视图选项' }))
    fireEvent.click(await screen.findByTitle(/当前最新在前/))
    await waitFor(() => {
      const ascRows = getRowTexts()
      expect(ascRows[0]).toContain('较早历史日志')
      expect(ascRows[2]).toContain('SSE 最新实时日志')
    })
  })

  it('点击清空按钮真实调用 system/logging/clear 并刷新 scopes 与 query 防止反弹', async () => {
    let cleared = false
    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/clear') {
        cleared = true
        return { success: true, message: '已清空 download 板块日志' }
      }
      return { success: true }
    })
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [
            { scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: 0, warning_count_1h: 0, file_size: cleared ? 0 : 4096 },
            { scope: 'download', label: '下载器', level: 'INFO', error_count_1h: cleared ? 0 : 2, warning_count_1h: 0, file_size: cleared ? 0 : 2048 },
          ],
          total_bytes: cleared ? 0 : 6144,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        return {
          items: cleared
            ? []
            : [{ seq: 301, ts_ms: 1760000010000, level: 'ERROR', scope: 'download', msg: '下载器待清理日志' }],
        }
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="download" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('下载器待清理日志')).toBeTruthy()
    })

    const scopesCallsBefore = getSpy.mock.calls.filter(c => c[0] === 'system/logging/scopes').length
    const queryCallsBefore = getSpy.mock.calls.filter(c => c[0] === 'system/logging/query').length

    // 通过「更多日志操作」菜单点击清空（当前板块 download），先弹出二次确认弹窗，未确认前不请求 clear
    fireEvent.keyDown(screen.getByRole('button', { name: '更多日志操作' }), { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /清空「下载器」日志/ }))
    expect(await screen.findByText('清空「下载器」日志？')).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalled()

    // 取消确认不触发清空
    fireEvent.click(screen.getByRole('button', { name: '取消' }))
    expect(postSpy).not.toHaveBeenCalled()

    // 再次打开并确认清空当前板块 download
    fireEvent.keyDown(screen.getByRole('button', { name: '更多日志操作' }), { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /清空「下载器」日志/ }))
    fireEvent.click(await screen.findByRole('button', { name: '清空当前板块' }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/logging/clear', { scope: 'download' })
    })
    await waitFor(() => {
      expect(screen.queryByText('下载器待清理日志')).toBeNull()
      expect(screen.getByText('暂无匹配日志记录')).toBeTruthy()
    })
    // 验证失效并重新拉取 scopes 与 query
    await waitFor(() => {
      expect(getSpy.mock.calls.filter(c => c[0] === 'system/logging/scopes').length).toBeGreaterThan(scopesCallsBefore)
      expect(getSpy.mock.calls.filter(c => c[0] === 'system/logging/query').length).toBeGreaterThan(queryCallsBefore)
    })

    // 切到全局摘要 all 再清空，确认弹窗写明全部板块并传 scope: 'all'
    fireEvent.click(screen.getByRole('button', { name: /全局摘要/ }))
    fireEvent.keyDown(screen.getByRole('button', { name: '更多日志操作' }), { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /清空全部板块日志/ }))
    expect(await screen.findByText('清空全部板块日志？')).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: '清空全部日志' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/logging/clear', { scope: 'all' })
    })
  })

  it('点击「标为已读」调用 system/logging/ack 消除未读异常红点并完整保留日志记录', async () => {
    let acked = false
    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/ack') {
        acked = true
        return { success: true, message: '已消除异常红点' }
      }
      return { success: true }
    })
    vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [
            { scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: acked ? 0 : 2, warning_count_1h: 0, file_size: 4096 },
            { scope: 'transfer', label: '整理入库', level: 'INFO', error_count_1h: acked ? 0 : 2, warning_count_1h: 0, file_size: 2048 },
          ],
          total_bytes: 6144,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        return {
          items: [
            {
              seq: 501,
              ts_ms: 1760000020000,
              level: 'ERROR',
              scope: 'transfer',
              msg: 'open /media/strm/demo.strm.tmp: permission denied',
            },
          ],
        }
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="transfer" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByTestId('log-alert-banner')).toBeTruthy()
      expect(screen.getByText(/open \/media\/strm\/demo\.strm\.tmp: permission denied/)).toBeTruthy()
    })

    fireEvent.click(screen.getByTestId('log-ack-btn'))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/logging/ack', { scope: 'transfer' })
    })
    await waitFor(() => {
      expect(screen.queryByTestId('log-alert-banner')).toBeNull()
    })
    // 历史报错日志记录仍然完好保留，并未因消除红点而被删除
    expect(screen.getByText(/open \/media\/strm\/demo\.strm\.tmp: permission denied/)).toBeTruthy()
  })

  it('窄屏栅格轨道为 auto + minmax(0,1fr) 防止药丸条撑高，非法 ts_ms 不渲染 NaN 且排障跳转链接有效', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [{ scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: 0, warning_count_1h: 0, file_size: 512 }],
          total_bytes: 512,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        return {
          items: [
            {
              seq: 601,
              ts_ms: Number.NaN,
              timestamp: '2026-04-20 12:34:56',
              level: 'INFO',
              scope: 'system',
              msg: '畸形时间戳回退校验',
            },
          ],
        }
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { container } = render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(screen.getByText('畸形时间戳回退校验')).toBeTruthy()
    })
    expect(screen.queryByText(/NaN/)).toBeNull()

    const rootGrid = container.firstElementChild as HTMLElement
    expect(rootGrid.className).toContain('grid-rows-[auto_minmax(0,1fr)]')
    expect(rootGrid.className).toContain('lg:grid-rows-1')

    expect(
      resolveLogTroubleshootingHint({ seq: 1, ts_ms: 1760000000000, level: 'ERROR', scope: 'download', msg: 'qBittorrent 403' })?.to,
    ).toBe('/settings?tab=system&section=sec-system-downloaders')
    expect(
      resolveLogTroubleshootingHint({ seq: 2, ts_ms: 1760000000000, level: 'ERROR', scope: 'mediaserver', msg: 'Emby timeout' })?.to,
    ).toBe('/settings?tab=system&section=sec-system-mediaservers')
    expect(
      resolveLogTroubleshootingHint({ seq: 3, ts_ms: 1760000000000, level: 'ERROR', scope: 'transfer', msg: '识别失败' })?.to,
    ).toBe('/history')
    expect(
      resolveLogTroubleshootingHint({ seq: 4, ts_ms: 1760000000000, level: 'ERROR', scope: 'workflow', msg: '节点失败' })?.to,
    ).toBe('/workflows')
  })

  it('展开 JSON 递归脱敏敏感凭据、支持一键复制脱敏日志，并响应 SSE 永久断连单次点击重连与滚动阅读防顶飞', async () => {
    const writeTextMock = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: writeTextMock },
      configurable: true,
    })

    const sseCalls: Array<Parameters<typeof sseModule.createFetchSSE>[1]> = []
    vi.spyOn(sseModule, 'createFetchSSE').mockImplementation((_endpoint, opts) => {
      sseCalls.push(opts)
      return {
        close: vi.fn(),
        getLastEventId: vi.fn(() => '701'),
      }
    })

    vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        return {
          scopes: [{ scope: 'all', label: '全局摘要', level: 'INFO', error_count_1h: 0, warning_count_1h: 0, file_size: 1024 }],
          total_bytes: 1024,
          quota_mb: 200,
        }
      }
      if (endpoint === 'system/logging/query') {
        return {
          items: [
            {
              seq: 701,
              ts_ms: 1760000001000,
              level: 'INFO',
              scope: 'cloud115',
              msg: '115 登录态校验完成',
              fields: {
                cookie: 'UID=secret_u; CID=secret_c',
                nested: { token: 'secret_tok_999', safe_field: 'visible_ok' },
              },
            },
          ],
        }
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    const msgEl = await screen.findByText('115 登录态校验完成')
    expect(msgEl.className).toContain('mp-privacy')

    // 展开日志：敏感凭据全部脱敏为 [REDACTED]，安全字段正常保留
    fireEvent.click(msgEl)
    await waitFor(() => {
      expect(screen.getByText(/visible_ok/)).toBeTruthy()
      expect(screen.getByText(/\[REDACTED\]/)).toBeTruthy()
      expect(screen.queryByText(/secret_tok_999/)).toBeNull()
      expect(screen.queryByText(/UID=secret_u/)).toBeNull()
    })

    // 一键复制日志应写入脱敏后内容
    fireEvent.click(screen.getByRole('button', { name: /复制日志/ }))
    expect(writeTextMock).toHaveBeenCalledTimes(1)
    expect(writeTextMock.mock.calls[0][0]).toContain('[REDACTED]')
    expect(writeTextMock.mock.calls[0][0]).not.toContain('secret_tok_999')

    // 模拟用户滚离顶部阅读历史日志，SSE 新到达日志应暂存至 pendingBuffer 不顶飞列表
    const viewport = screen.getByTestId('log-stream-viewport')
    Object.defineProperty(viewport, 'scrollTop', { value: 120, writable: true, configurable: true })
    fireEvent.scroll(viewport)

    act(() => {
      sseCalls[0]?.onEvent?.({
        event: 'batch',
        id: '702',
        data: JSON.stringify([{ seq: 702, ts_ms: 1760000002000, level: 'INFO', scope: 'cloud115', msg: '暂存的新实时日志' }]),
      })
    })

    expect(await screen.findByTestId('log-pending-banner')).toBeTruthy()
    expect(screen.queryByText('暂存的新实时日志')).toBeNull()

    // 点击「有 1 条新日志 · 点击回到最新」后合并展示
    fireEvent.click(screen.getByTestId('log-pending-banner'))
    expect(await screen.findByText('暂存的新实时日志')).toBeTruthy()

    // 模拟 SSE 永久断连（onClose）：单次点击状态灯即携带 lastEventId 重新建立连接
    act(() => {
      sseCalls[0]?.onClose?.()
    })
    const statusBtn = await screen.findByTestId('log-sse-status-btn')
    expect(statusBtn.textContent).toContain('已断开 · 点击重连')

    const callCountBefore = sseCalls.length
    fireEvent.click(statusBtn)
    await waitFor(() => {
      expect(sseCalls.length).toBeGreaterThan(callCountBefore)
      expect(sseCalls[sseCalls.length - 1]?.lastEventId).toBe('702')
    })
  })

  it('historyQuery 失败时渲染 QueryErrorState 而非谎报暂无日志，scopesQuery 失败展示弱提示条', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (endpoint: string) => {
      if (endpoint === 'system/logging/scopes') {
        throw new Error('scopes 不可用')
      }
      if (endpoint === 'system/logging/query') {
        throw new Error('日志服务超时')
      }
      return { items: [] }
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <LogConsolePanel initialScope="all" />
      </QueryClientProvider>,
    )

    expect(await screen.findByText('加载日志记录失败')).toBeTruthy()
    expect(screen.getByTestId('log-scopes-error')).toBeTruthy()
    expect(screen.queryByText('暂无匹配日志记录')).toBeNull()
  })
})
