import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { WorkflowItem } from '@/lib/api/types'

const SAMPLE_WORKFLOWS: WorkflowItem[] = [
  {
    id: 11,
    name: '新番追更',
    description: '每小时检查 RSS',
    trigger_type: 'timer',
    timer: '0 * * * *',
    state: 'W',
    run_count: 3,
    actions: [
      { id: 'n1', type: 'FetchRssAction', name: '抓RSS', position: { x: 80, y: 120 }, data: {} },
      { id: 'n_note', type: 'NoteAction', name: '画布备注块', position: { x: 80, y: 260 }, data: { content: 'note' } },
    ],
    flows: [],
  },
  {
    id: 12,
    name: '自定义事件联动',
    trigger_type: 'event',
    event_type: 'custom.plugin_hook',
    state: 'P',
    run_count: 0,
    actions: [],
    flows: [],
  },
]

const postSpy = vi.fn(async (): Promise<{ success: boolean; message?: string }> => ({ success: true }))
const putSpy = vi.fn(async (): Promise<{ success: boolean; message?: string }> => ({ success: true }))

vi.mock('@/lib/api/client', () => ({
  api: {
    get: vi.fn(async (path: string) => {
      if (path === 'workflow/') return SAMPLE_WORKFLOWS
      return []
    }),
    post: (...args: unknown[]) => postSpy(...(args as [])),
    put: (...args: unknown[]) => putSpy(...(args as [])),
    delete: vi.fn(async () => ({ success: true })),
  },
}))

import WorkflowsPage from './WorkflowsPage'

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <WorkflowsPage />
    </QueryClientProvider>,
  )
}

describe('WorkflowsPage 交互、防呆与无障碍整改', () => {
  beforeAll(() => {
    if (!Element.prototype.scrollIntoView) {
      Element.prototype.scrollIntoView = vi.fn()
    }
  })

  afterEach(() => {
    cleanup()
    postSpy.mockClear()
    putSpy.mockClear()
  })

  it('搜索框与纯图标按钮具备 aria-label，重置状态需经 DangerConfirmDialog 确认', async () => {
    renderPage()

    await screen.findByText('新番追更')
    expect(screen.getByRole('textbox', { name: '搜索工作流' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '更多工作流操作' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '立即执行：新番追更' })).toBeTruthy()

    const moreBtn = screen.getByRole('button', { name: '更多操作：新番追更' })
    fireEvent.pointerDown(moreBtn)
    fireEvent.keyDown(moreBtn, { key: 'Enter' })

    const resetMenuItem = await screen.findByRole('menuitem', { name: /重置状态/ })
    fireEvent.click(resetMenuItem)

    expect(postSpy).not.toHaveBeenCalled()
    expect(await screen.findByText('重置工作流「新番追更」状态？')).toBeTruthy()
    expect(screen.getByText(/状态恢复为「就绪」/)).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '重置状态' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('workflow/11/reset')
    })
  })

  it('新建弹窗支持 Cron 中文实时解析/红字校验与事件中文枚举+自定义输入', async () => {
    renderPage()
    await screen.findByText('新番追更')

    fireEvent.click(screen.getByRole('button', { name: /新建工作流/ }))

    // 选择定时触发，默认 0 * * * *
    const triggerSelect = screen.getAllByRole('combobox')[0]
    fireEvent.click(triggerSelect)
    fireEvent.click(await screen.findByRole('option', { name: /定时触发/ }))

    const cronInput = await screen.findByLabelText('Cron 表达式')
    expect(screen.getByText(/每小时整点/)).toBeTruthy()
    expect(screen.getByText(/下次触发：/)).toBeTruthy()

    // 输入 6 段错误表达式 -> 红字提示且保存禁用
    fireEvent.change(cronInput, { target: { value: '0 0 * * * *' } })
    expect(screen.getByRole('alert').textContent).toContain('5 段')

    // 切换事件触发 -> 下拉含中文释义 + 允许自定义输入
    fireEvent.click(screen.getAllByRole('combobox')[0])
    fireEvent.click(await screen.findByRole('option', { name: /事件触发/ }))

    const eventSelect = screen.getAllByRole('combobox')[1]
    fireEvent.click(eventSelect)
    expect(await screen.findByRole('option', { name: '整理完成（transfer.complete）' })).toBeTruthy()
    fireEvent.click(screen.getByRole('option', { name: '自定义事件名…' }))

    const customInput = await screen.findByLabelText('自定义事件名')
    fireEvent.change(customInput, { target: { value: 'my.custom.event' } })
    expect((customInput as HTMLInputElement).value).toBe('my.custom.event')
  })

  it('画布编辑器关闭时对未保存更改弹出 useUnsavedGuard 拦截', async () => {
    renderPage()
    await screen.findByText('新番追更')

    // 打开画布编辑器
    fireEvent.click(screen.getAllByRole('button', { name: /编排/ })[0])
    await screen.findByRole('button', { name: /保存画布/ })

    // 未修改时可直接关闭，不弹确认
    fireEvent.keyDown(document.activeElement || document.body, { key: 'Escape' })
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: /保存画布/ })).toBeNull()
    })

    // 再次打开并点击节点库添加新节点产生未保存草稿
    fireEvent.click(screen.getAllByRole('button', { name: /编排/ })[0])
    await screen.findByRole('button', { name: /保存画布/ })
    const paletteNode = await screen.findByTitle(/获取 RSS 资源/)
    fireEvent.click(paletteNode)

    expect(await screen.findByText('未保存')).toBeTruthy()

    // 按 Escape 关闭 -> 被 useUnsavedGuard 拦截
    fireEvent.keyDown(document.activeElement || document.body, { key: 'Escape' })
    expect(await screen.findByText('放弃未保存的更改？')).toBeTruthy()

    // 点「继续编辑」留下来
    fireEvent.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(screen.getByRole('button', { name: /保存画布/ })).toBeTruthy()

    // 再次触发关闭并点「放弃更改」才关闭
    fireEvent.keyDown(document.activeElement || document.body, { key: 'Escape' })
    fireEvent.click(await screen.findByRole('button', { name: '放弃更改' }))
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: /保存画布/ })).toBeNull()
    })
  })

  it('列表步骤链条过滤 NoteAction 且立即执行携带 async=true 防同步超时', async () => {
    renderPage()
    await screen.findByText('新番追更')

    // 画布纯备注节点不应出现在列表卡片执行链条胶囊内
    expect(screen.queryByText('画布备注块')).toBeNull()
    expect(screen.getByText('抓RSS')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '立即执行：新番追更' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('workflow/11/run?async=true')
    })
  })

  it('保存画布返回 { success: false } 时中止清脏状态，且右侧属性检查器具备窄屏抽屉关闭按钮', async () => {
    putSpy.mockResolvedValueOnce({ success: false, message: '节点参数校验失败' })

    renderPage()
    await screen.findByText('新番追更')

    fireEvent.click(screen.getAllByRole('button', { name: /编排/ })[0])
    const saveBtn = await screen.findByRole('button', { name: /保存画布/ })

    // 添加节点触发未保存态并滑出属性检查器
    const paletteNode = await screen.findByTitle(/获取 RSS 资源/)
    fireEvent.click(paletteNode)
    expect(await screen.findByText('未保存')).toBeTruthy()
    expect(screen.getByRole('button', { name: '关闭属性检查器' })).toBeTruthy()

    // 后端返回 { success: false } 时绝不清掉「未保存」徽标
    fireEvent.click(saveBtn)
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledTimes(1)
    })
    expect(screen.getByText('未保存')).toBeTruthy()

    // 点关闭属性检查器可清空选中节点
    fireEvent.click(screen.getByRole('button', { name: '关闭属性检查器' }))
    expect(screen.queryByRole('button', { name: '关闭属性检查器' })).toBeNull()
  })
})
