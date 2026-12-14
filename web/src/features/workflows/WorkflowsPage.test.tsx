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

  it('未保存画布点保存并执行弹出轻确认；支持保存并运行与仅运行已保存版本', async () => {
    renderPage()
    await screen.findByText('新番追更')

    fireEvent.click(screen.getAllByRole('button', { name: /编排/ })[0])
    await screen.findByRole('button', { name: /保存画布/ })

    // 添加节点进入未保存态 -> 顶栏按钮标示为「保存并执行」
    fireEvent.click(await screen.findByTitle(/获取 RSS 资源/))
    const runBtn = await screen.findByRole('button', { name: /保存并执行/ })
    fireEvent.click(runBtn)

    // 弹出轻确认，不直接触发后端运行旧版
    expect(await screen.findByText('画布存在未保存更改')).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalled()

    // 选择「保存并运行」-> 先 PUT 保存画布，再 POST run
    fireEvent.click(screen.getByRole('button', { name: /保存并运行/ }))
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledTimes(1)
      expect(postSpy).toHaveBeenCalledWith('workflow/11/run?async=true')
    })
  })

  it('Undo/Redo 历史栈、删除节点防误删撤销 Toast 与检查器流程连线管理区完整可用', async () => {
    renderPage()
    await screen.findByText('新番追更')

    fireEvent.click(screen.getAllByRole('button', { name: /编排/ })[0])
    await screen.findByRole('button', { name: /保存画布/ })

    const undoBtn = screen.getByRole('button', { name: '撤销' }) as HTMLButtonElement
    const redoBtn = screen.getByRole('button', { name: '重做' }) as HTMLButtonElement
    expect(undoBtn.disabled).toBe(true)
    expect(redoBtn.disabled).toBe(true)

    // 添加一个新节点并选中
    fireEvent.click(await screen.findByTitle(/搜索站点资源/))
    expect(undoBtn.disabled).toBe(false)

    // 检查器底部提供「流程连线（上游 / 下游）」管理区，可通过 Select + 按钮添加连线
    expect(screen.getByText('流程连线（上游 / 下游）')).toBeTruthy()
    const upstreamSelect = screen.getByRole('combobox', { name: '选择上游节点' })
    fireEvent.click(upstreamSelect)
    fireEvent.click(await screen.findByRole('option', { name: '抓RSS' }))
    fireEvent.click(screen.getByRole('button', { name: /添加上游/ }))
    expect(await screen.findByRole('button', { name: '移除上游连线：抓RSS' })).toBeTruthy()

    // 删除该节点 -> 弹出带「撤销」按钮的防误删提示条
    fireEvent.click(screen.getByRole('button', { name: '删除节点' }))
    const statusToast = await screen.findByRole('status')
    expect(statusToast.textContent).toContain('已删除节点')
    expect(statusToast.textContent).toContain('1 条关联连线')

    // 点击撤销按钮一键恢复节点与连线
    const bannerUndoBtn = statusToast.querySelector('button')
    expect(bannerUndoBtn).toBeTruthy()
    fireEvent.click(bannerUndoBtn!)
    expect(screen.queryByText(/已删除节点/)).toBeNull()

    // 工具条支持重做与快捷键撤销
    expect(redoBtn.disabled).toBe(false)
    fireEvent.click(redoBtn)
    expect(undoBtn.disabled).toBe(false)
  })

  it('非法 JSON 禁用保存并指明报错节点；第二 Tab 为运行概要与推演并完整展示 Dry-Run 诊断', async () => {
    postSpy.mockImplementationOnce(async () => ({
      success: false,
      scenario: 'live_dry_run',
      summary: '演练发现 2 项问题',
      execution_order: ['n1'],
      nodes: {
        n1: { id: 'n1', name: '抓RSS', type: 'FetchRssAction', state: 'unreached', message: '未配置地址', outputs_summary: {} },
      },
      edges: {},
      diagnostics: [
        { level: 'error', node_id: 'n1', message: 'RSS 地址不能为空' },
        { level: 'warning', node_id: 'n1', message: '建议开启仅追新避免重复抓取' },
      ],
    }) as any)

    renderPage()
    await screen.findByText('新番追更')

    fireEvent.click(screen.getAllByRole('button', { name: /编排/ })[0])
    await screen.findByRole('button', { name: /保存画布/ })

    // 添加调用插件节点并输入非法 JSON -> 禁用「保存画布」并在错误条指明报错节点
    fireEvent.click(await screen.findByTitle(/调用插件/))
    const pluginJson = await screen.findByLabelText('动作入参（JSON）')
    fireEvent.change(pluginJson, { target: { value: '{invalid' } })

    const saveBtn = screen.getByRole('button', { name: /保存画布/ }) as HTMLButtonElement
    expect(saveBtn.disabled).toBe(true)
    expect(screen.getByText(/存在 JSON 参数语法错误，已禁用保存/)).toBeTruthy()

    // 修复 JSON 后解除保存禁用
    fireEvent.change(pluginJson, { target: { value: '{}' } })
    expect(saveBtn.disabled).toBe(false)

    // 执行模拟推演 -> 展示全部 2 项诊断与工作流专属状态文案
    fireEvent.click(screen.getByRole('button', { name: /模拟推演/ }))
    expect(await screen.findByText('2 项诊断')).toBeTruthy()
    expect(await screen.findByText('RSS 地址不能为空')).toBeTruthy()
    expect(screen.getByText('建议开启仅追新避免重复抓取')).toBeTruthy()

    // 切换到「运行概要与推演」Tab，验证模式安全说明与诊断清单
    const overviewTab = screen.getByRole('tab', { name: '运行概要与推演' })
    fireEvent.click(overviewTab)
    expect(await screen.findByText('Dry-Run 模拟推演模式')).toBeTruthy()
    expect(screen.getByText(/自动拦截下载、订阅、整理、刮削与通知等写入动作/)).toBeTruthy()
    expect(screen.getByText('Dry-Run 诊断清单（2）')).toBeTruthy()
    expect(screen.getByText('未到达')).toBeTruthy()
  })

  it('删除工作流升级为 DangerConfirmDialog、导出弹窗含 passkey 脱敏提示、事件触发校验 event_type 非空且卡片无嵌套按钮', async () => {
    renderPage()
    await screen.findByText('新番追更')

    // 1. 列表卡片主标题按钮采用非嵌套兄弟结构，不存在嵌套 button
    const cardTitleBtn = screen.getByRole('button', { name: '编排工作流：新番追更' })
    expect(cardTitleBtn.querySelectorAll('button').length).toBe(0)

    // 2. 删除工作流弹出 DangerConfirmDialog 并列明停用触发器与不可恢复影响
    const moreBtn = screen.getByRole('button', { name: '更多操作：新番追更' })
    fireEvent.pointerDown(moreBtn)
    fireEvent.keyDown(moreBtn, { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /删除工作流/ }))
    expect(await screen.findByText('删除工作流「新番追更」？')).toBeTruthy()
    expect(screen.getByText(/立即停用该工作流的定时或事件触发器/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '取消' }))

    // 3. 导出 JSON 弹窗包含 passkey 脱敏提醒
    fireEvent.pointerDown(moreBtn)
    fireEvent.keyDown(moreBtn, { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /导出 JSON/ }))
    expect(await screen.findByText(/passkey/)).toBeTruthy()
    fireEvent.click(screen.getAllByRole('button', { name: '关闭' })[0])

    // 4. 事件触发未选事件名时禁用保存并展示红字提醒
    fireEvent.click(screen.getByRole('button', { name: /新建工作流/ }))
    fireEvent.change(screen.getByLabelText('名称'), { target: { value: '事件流测试' } })
    fireEvent.click(screen.getAllByRole('combobox')[0])
    fireEvent.click(await screen.findByRole('option', { name: /事件触发/ }))
    const submitBtn = screen.getByRole('button', { name: '保存' }) as HTMLButtonElement
    expect(submitBtn.disabled).toBe(true)
    expect(screen.getByText('请选择系统事件或填写自定义事件名')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '取消' }))

    // 5. 空画布节点库收起后可点击中央「打开节点库」按钮重新打开
    fireEvent.click(screen.getByRole('button', { name: '编排工作流：自定义事件联动' }))
    await screen.findByText('开始编排工作流')
    const closePaletteBtn = screen.queryByRole('button', { name: '收起节点库' })
    if (closePaletteBtn) fireEvent.click(closePaletteBtn)
    const openPaletteBtn = await screen.findByRole('button', { name: /打开节点库/ })
    fireEvent.click(openPaletteBtn)
    expect(await screen.findByRole('textbox', { name: '搜索节点' })).toBeTruthy()
  })
})
