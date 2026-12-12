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
  })
})
