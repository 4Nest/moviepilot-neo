import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { api } from '@/lib/api/client'
import { WorkflowActionForm } from './WorkflowActionForm'

function renderForm(actionType: string, params: Record<string, any>, onChange = vi.fn()) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return {
    onChange,
    ...render(
      <QueryClientProvider client={qc}>
        <WorkflowActionForm nodeId="n-test" actionType={actionType} params={params} onChange={onChange} />
      </QueryClientProvider>,
    ),
  }
}

describe('WorkflowActionForm 紧凑站点选择器与清晰选项文案', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('限定搜索站点收敛为可搜索分组 Combobox，支持仅 PT / 仅公开站快选，且不暴露 only_new 字段名', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'site/') {
        return [
          { id: 1, name: '观众', domain: 'audiences.me', url: 'https://audiences.me', public: 0, is_active: true },
          { id: 2, name: '春天', domain: 'springsunday.net', url: 'https://springsunday.net', public: 0, is_active: true },
          { id: 3, name: '我堡', domain: 'ourbits.club', url: 'https://ourbits.club', public: 0, is_active: true },
          { id: 4, name: 'MiKan', domain: 'mikanani.me', url: 'https://mikanani.me', public: 1, is_active: true },
          { id: 5, name: 'Anibt', domain: 'anibt.net', url: 'https://anibt.net', public: 1, is_active: true },
          { id: 6, name: '动漫花园', domain: 'dmhy.org', url: 'https://dmhy.org', public: 1, is_active: true },
        ]
      }
      return []
    }) as any)

    const onChange = vi.fn()
    renderForm('FetchTorrentsAction', { search_type: 'keyword', sites: [1], only_new: true, match_media: true }, onChange)

    // 1. 开关标签不再泄露源码字段名，并具备清晰说明
    expect(screen.getByText('仅保留新增资源')).toBeTruthy()
    expect(screen.queryByText(/only_new/)).toBeNull()
    expect(screen.getByText('识别媒体信息')).toBeTruthy()

    // 2. 触发器为单行紧凑 Combobox，而非铺开全部站点的按钮墙
    const trigger = await screen.findByRole('combobox', { name: '限定搜索站点' })
    expect(within(trigger).getByText('观众')).toBeTruthy()
    expect(screen.queryByText('动漫花园')).toBeNull()

    // 3. 打开下拉：展示搜索框、PT/公开站分组与快选按钮
    fireEvent.click(trigger)
    const searchInput = await screen.findByPlaceholderText('搜索站点名称或域名...')
    expect(screen.getByText('PT 站点')).toBeTruthy()
    expect(screen.getByText('公开 BT 站')).toBeTruthy()

    // 搜索过滤只剩匹配站点
    fireEvent.change(searchInput, { target: { value: 'dmhy' } })
    expect(screen.getByText('动漫花园')).toBeTruthy()
    expect(screen.queryByText('春天')).toBeNull()

    // 清空搜索并点「仅公开站 (3)」快选
    fireEvent.change(searchInput, { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: '仅公开站 (3)' }))
    await waitFor(() => {
      expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ sites: [4, 5, 6] }))
    })

    // 4. Combobox 触发器内部严禁嵌套 button（外置清空按钮为兄弟节点）
    expect(trigger.querySelectorAll('button').length).toBe(0)
  })

  it('FetchRssAction RSS URL 具备 .mp-privacy，InvokePluginAction JSON 受控校验不因其他字段变化重置草稿', async () => {
    const onJsonError = vi.fn()
    const { rerender } = render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <WorkflowActionForm nodeId="n-rss" actionType="FetchRssAction" params={{ url: 'https://a.test/rss?passkey=secret' }} onChange={vi.fn()} />
      </QueryClientProvider>,
    )
    const rssInput = screen.getByLabelText('RSS 订阅地址')
    expect(rssInput.className).toContain('mp-privacy')

    const onChange = vi.fn()
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    rerender(
      <QueryClientProvider client={qc}>
        <WorkflowActionForm
          nodeId="n-plugin"
          actionType="InvokePluginAction"
          params={{ plugin_id: 'demo', action_id: 'run', action_params: { k: 1 } }}
          onChange={onChange}
          onJsonErrorChange={onJsonError}
        />
      </QueryClientProvider>,
    )

    const jsonArea = screen.getByLabelText('动作入参（JSON）') as HTMLTextAreaElement
    fireEvent.change(jsonArea, { target: { value: '{"broken": ' } })

    expect(jsonArea.getAttribute('aria-invalid')).toBe('true')
    expect(screen.getByRole('alert').textContent).toContain('JSON 语法有误')
    expect(onJsonError).toHaveBeenCalledWith('n-plugin', expect.stringContaining('JSON'))

    // 外部 params 中 action_id 变化但 action_params 未变时，绝不静默重置非法草稿
    rerender(
      <QueryClientProvider client={qc}>
        <WorkflowActionForm
          nodeId="n-plugin"
          actionType="InvokePluginAction"
          params={{ plugin_id: 'demo', action_id: 'run_v2', action_params: { k: 1 } }}
          onChange={onChange}
          onJsonErrorChange={onJsonError}
        />
      </QueryClientProvider>,
    )
    expect((screen.getByLabelText('动作入参（JSON）') as HTMLTextAreaElement).value).toBe('{"broken": ')

    // 修复为合法 JSON 对象后立即回写并清空错误
    fireEvent.change(jsonArea, { target: { value: '{"ok": true}' } })
    expect(jsonArea.getAttribute('aria-invalid')).toBe('false')
    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ action_params: { ok: true } }))
    expect(onJsonError).toHaveBeenLastCalledWith('n-plugin', null)
  })

  it('未知自定义动作默认展开真实可用的高级参数 JSON 编辑器且双向校验', () => {
    const onChange = vi.fn()
    const onJsonError = vi.fn()
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <WorkflowActionForm
          nodeId="n-custom"
          actionType="plugin.acme.sync_now"
          params={{ target: 'all' }}
          onChange={onChange}
          onJsonErrorChange={onJsonError}
        />
      </QueryClientProvider>,
    )

    // 默认展开高级 JSON，可直接编辑，无“请展开下方”死胡同
    const advInput = screen.getByLabelText('原始节点参数对象（自动双向同步）') as HTMLTextAreaElement
    expect(advInput.value).toContain('"target": "all"')

    fireEvent.change(advInput, { target: { value: '[1, 2]' } })
    expect(advInput.getAttribute('aria-invalid')).toBe('true')
    expect(onJsonError).toHaveBeenCalledWith('n-custom', expect.stringContaining('JSON 对象'))

    fireEvent.change(advInput, { target: { value: '{"target": "movies", "force": true}' } })
    expect(advInput.getAttribute('aria-invalid')).toBe('false')
    expect(onChange).toHaveBeenCalledWith({ target: 'movies', force: true })
    expect(onJsonError).toHaveBeenLastCalledWith('n-custom', null)
  })
})
