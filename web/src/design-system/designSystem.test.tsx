import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import React from 'react'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { Link, RouterProvider, createMemoryRouter } from 'react-router-dom'
import { DangerConfirmDialog, HeaderTab, PageTitle, UnsavedChangesBar, useUnsavedGuard } from '@/design-system'

afterEach(() => cleanup())

// jsdom 的 AbortSignal 与 Node undici 的 Request 不兼容：数据路由导航时会报 RequestInit signal 类型错误，测试内剥离 signal
const NativeRequest = globalThis.Request
class JsdomSafeRequest extends NativeRequest {
  constructor(input: RequestInfo | URL, init?: RequestInit) {
    const { signal: _signal, ...rest } = init ?? {}
    void _signal
    super(input, rest)
  }
}
beforeAll(() => vi.stubGlobal('Request', JsdomSafeRequest))
afterAll(() => vi.unstubAllGlobals())

describe('DangerConfirmDialog', () => {
  it('渲染影响范围列表与具体动作文案，确认后回调', () => {
    const onConfirm = vi.fn()
    render(
      <DangerConfirmDialog
        open
        onOpenChange={() => {}}
        title="停止 302 反代？"
        description="正在播放的 Emby 会立刻断流。"
        impacts={['在播会话中断', '直链播放不可用']}
        confirmText="停止反代"
        onConfirm={onConfirm}
      />,
    )
    expect(screen.getByRole('alertdialog')).toBeInTheDocument()
    const list = screen.getByRole('list', { name: '影响范围' })
    expect(list.querySelectorAll('li')).toHaveLength(2)
    expect(screen.getByText('在播会话中断')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '停止反代' }))
    expect(onConfirm).toHaveBeenCalledTimes(1)
  })

  it('需要输入名称时未匹配禁用确认，匹配后可回车确认', () => {
    const onConfirm = vi.fn()
    render(
      <DangerConfirmDialog
        open
        onOpenChange={() => {}}
        title="删除映射？"
        confirmText="删除映射"
        confirmPhrase="Movies"
        onConfirm={onConfirm}
      />,
    )
    const btn = screen.getByRole('button', { name: '删除映射' })
    expect(btn).toBeDisabled()
    const input = screen.getByLabelText(/以确认/)
    fireEvent.change(input, { target: { value: 'Movie' } })
    expect(btn).toBeDisabled()
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onConfirm).not.toHaveBeenCalled()
    fireEvent.change(input, { target: { value: 'Movies' } })
    expect(btn).toBeEnabled()
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onConfirm).toHaveBeenCalledTimes(1)
  })

  it('加载中不可取消关闭', () => {
    const onOpenChange = vi.fn()
    render(
      <DangerConfirmDialog open onOpenChange={onOpenChange} title="清空日志？" confirmText="清空日志" loading onConfirm={() => {}} />,
    )
    expect(screen.getByRole('button', { name: '取消' })).toBeDisabled()
    expect(screen.queryByRole('button', { name: '关闭' })).not.toBeInTheDocument()
    fireEvent.keyDown(screen.getByRole('alertdialog'), { key: 'Escape' })
    expect(onOpenChange).not.toHaveBeenCalled()
  })
})

describe('UnsavedChangesBar', () => {
  it('不可见时不渲染，可见时展示数量并触发保存 / 放弃', () => {
    const onSave = vi.fn()
    const onDiscard = vi.fn()
    const { rerender } = render(<UnsavedChangesBar visible={false} count={3} onSave={onSave} onDiscard={onDiscard} />)
    expect(screen.queryByRole('region', { name: '未保存更改' })).not.toBeInTheDocument()
    rerender(<UnsavedChangesBar visible count={3} onSave={onSave} onDiscard={onDiscard} />)
    expect(screen.getByRole('status')).toHaveTextContent('有 3 项未保存更改')
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    fireEvent.click(screen.getByRole('button', { name: '放弃' }))
    expect(onSave).toHaveBeenCalledTimes(1)
    expect(onDiscard).toHaveBeenCalledTimes(1)
  })
})

function GuardHarness({ initialDirty = true, withLink = false }: { initialDirty?: boolean; withLink?: boolean }) {
  const [dirty, setDirty] = React.useState(initialDirty)
  const [tab, setTab] = React.useState('a')
  const { confirmLeave, guardDialog } = useUnsavedGuard(dirty, { count: 2 })
  return (
    <div>
      <span data-testid="tab">{tab}</span>
      <button type="button" onClick={() => confirmLeave(() => setTab('b'))}>
        切换页签
      </button>
      <button type="button" onClick={() => setDirty(false)}>
        标记已保存
      </button>
      {withLink && <Link to="/other">去别处</Link>}
      {guardDialog}
    </div>
  )
}

describe('useUnsavedGuard', () => {
  it('无 Router 环境下可用：脏状态切页签先确认，继续编辑则保持原页签', () => {
    render(<GuardHarness />)
    fireEvent.click(screen.getByRole('button', { name: '切换页签' }))
    expect(screen.getByText('放弃未保存的更改？')).toBeInTheDocument()
    expect(screen.getByText('有 2 项更改尚未保存，离开后将丢失。')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(screen.getByTestId('tab')).toHaveTextContent('a')
  })

  it('确认放弃后执行动作；非脏状态直接执行', () => {
    render(<GuardHarness />)
    fireEvent.click(screen.getByRole('button', { name: '切换页签' }))
    fireEvent.click(screen.getByRole('button', { name: '放弃更改' }))
    expect(screen.getByTestId('tab')).toHaveTextContent('b')
    cleanup()
    render(<GuardHarness initialDirty={false} />)
    fireEvent.click(screen.getByRole('button', { name: '切换页签' }))
    expect(screen.queryByText('放弃未保存的更改？')).not.toBeInTheDocument()
    expect(screen.getByTestId('tab')).toHaveTextContent('b')
  })

  it('数据路由下拦截跨页面跳转，确认放弃后放行', async () => {
    const router = createMemoryRouter(
      [
        { path: '/', element: <GuardHarness withLink /> },
        { path: '/other', element: <p>别处页面</p> },
      ],
      { initialEntries: ['/'] },
    )
    render(<RouterProvider router={router} />)
    await act(async () => {
      fireEvent.click(screen.getByRole('link', { name: '去别处' }))
    })
    expect(screen.getByText('放弃未保存的更改？')).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/')
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '继续编辑' }))
    })
    expect(router.state.location.pathname).toBe('/')
    await act(async () => {
      fireEvent.click(screen.getByRole('link', { name: '去别处' }))
    })
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '放弃更改' }))
    })
    expect(await screen.findByText('别处页面')).toBeInTheDocument()
  })

  it('已保存（非脏）时路由跳转不拦截，并注册 / 注销 beforeunload', async () => {
    const addSpy = vi.spyOn(window, 'addEventListener')
    const removeSpy = vi.spyOn(window, 'removeEventListener')
    const router = createMemoryRouter(
      [
        { path: '/', element: <GuardHarness withLink /> },
        { path: '/other', element: <p>别处页面</p> },
      ],
      { initialEntries: ['/'] },
    )
    render(<RouterProvider router={router} />)
    expect(addSpy.mock.calls.some(([type]) => type === 'beforeunload')).toBe(true)
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '标记已保存' }))
    })
    expect(removeSpy.mock.calls.some(([type]) => type === 'beforeunload')).toBe(true)
    await act(async () => {
      fireEvent.click(screen.getByRole('link', { name: '去别处' }))
    })
    expect(await screen.findByText('别处页面')).toBeInTheDocument()
    addSpy.mockRestore()
    removeSpy.mockRestore()
  })
})

describe('页面语义标题', () => {
  it('HeaderTab 输出「页面名 · 当前页签」h1，heading=false 时不输出', () => {
    const items = [
      { value: 'system', label: '系统' },
      { value: 'rules', label: '规则' },
    ]
    const { rerender } = render(<HeaderTab inline title="系统设定" items={items} value="rules" onChange={() => {}} />)
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('系统设定 · 规则')
    rerender(<HeaderTab inline items={items} value="system" onChange={() => {}} />)
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('系统')
    rerender(<HeaderTab inline heading={false} items={items} value="system" onChange={() => {}} />)
    expect(screen.queryByRole('heading', { level: 1 })).not.toBeInTheDocument()
  })

  it('PageTitle 默认 sr-only', () => {
    render(<PageTitle>文件管理</PageTitle>)
    expect(screen.getByRole('heading', { level: 1, name: '文件管理' })).toHaveClass('sr-only')
  })
})

describe('tokens.css 对比度与热区底线', () => {
  it('双主题主色、次要文字、状态色、禁用色与触控热区规则齐全', async () => {
    const fs = await import('node:fs')
    const path = await import('node:path')
    const css = fs.readFileSync(path.resolve(__dirname, 'tokens.css'), 'utf8')
    expect(css).toContain('--accent-primary: #6C5AE0')
    expect(css).toContain('--accent-primary: #6450C8')
    expect(css).toContain('--fg-muted: #969CAA')
    expect(css).toContain('--fg-muted: #52596B')
    expect(css).toContain('--media-stage-bg:')
    expect(css).toContain('.mp-number-input-stack')
    expect(css).toContain('--status-err-solid: #DC2626')
    expect(css).toContain('--status-ok: #147437')
    expect(css).toContain('--status-warn: #A14A08')
    expect(css).toContain('.mp-text-ui')
    expect(css).toContain('.mp-text-body')
    expect(css).toContain('@media (pointer: coarse)')
    expect(css).toContain('min-width: 40px')
    // --font-mono 必须在通用 monospace 之前配置中文黑体回退，防止 Windows 落回宋体 SimSun
    const monoLine = css.split('\n').find(l => l.includes('--font-mono:')) || ''
    expect(monoLine).toContain('Microsoft YaHei')
    expect(monoLine).toContain('PingFang SC')
    expect(monoLine.indexOf('Microsoft YaHei')).toBeLessThan(monoLine.indexOf('ui-monospace'))
    expect(css).toContain('textarea::placeholder')
  })
})

describe('Button loading 图标替换防挤压', () => {
  it('纯图标按钮在 loading 时仅渲染单个居中转圈图标，不与原图标并排挤压', async () => {
    const { Button } = await import('./components/Primitives')
    const { RefreshCw } = await import('lucide-react')
    const { container } = render(
      <Button size="icon-sm" loading aria-label="刷新">
        <RefreshCw className="h-3.5 w-3.5" />
      </Button>,
    )
    expect(container.querySelectorAll('svg')).toHaveLength(1)
  })

  it('未传 icon 尺寸但仅含图标子节点的按钮，loading 时同样替换为单个居中转圈', async () => {
    const { Button } = await import('./components/Primitives')
    const { MoreHorizontal } = await import('lucide-react')
    const { container } = render(
      <Button size="xs" loading aria-label="更多">
        <MoreHorizontal className="h-3.5 w-3.5" />
      </Button>,
    )
    expect(container.querySelectorAll('svg')).toHaveLength(1)
  })

  it('带前置图标文字按钮在 loading 时原地替换图标并保留尺寸与文案', async () => {
    const { Button } = await import('./components/Primitives')
    const { RefreshCw } = await import('lucide-react')
    const { container } = render(
      <Button size="xs" loading>
        <RefreshCw className="h-3 w-3" />
        刷新数据
      </Button>,
    )
    const svgs = container.querySelectorAll('svg')
    expect(svgs).toHaveLength(1)
    expect(svgs[0].getAttribute('class') || '').toContain('h-3')
    expect(svgs[0].getAttribute('class') || '').toContain('animate-spin')
    expect(screen.getByRole('button', { name: '刷新数据' })).toBeDisabled()
  })

  it('Fragment 包裹图标与文案时（如恢复/暂停订阅按钮）仍原地替换避免双图标', async () => {
    const { Button } = await import('./components/Primitives')
    const { Play } = await import('lucide-react')
    const { container } = render(
      <Button size="sm" loading>
        <>
          <Play className="h-3.5 w-3.5" />
          恢复订阅
        </>
      </Button>,
    )
    expect(container.querySelectorAll('svg')).toHaveLength(1)
    expect(screen.getByRole('button', { name: '恢复订阅' })).toBeDisabled()
  })

  it('行内 span 包裹图标与文案时（justify-between 弹层按钮）原地替换且不破坏双段结构', async () => {
    const { Button } = await import('./components/Primitives')
    const { Bug } = await import('lucide-react')
    const { container } = render(
      <Button size="xs" loading className="w-full justify-between">
        <span className="inline-flex items-center gap-1.5">
          <Bug className="h-3 w-3" />
          调试采集（30分钟）
        </span>
        <span>关闭</span>
      </Button>,
    )
    const svgs = container.querySelectorAll('svg')
    expect(svgs).toHaveLength(1)
    expect(svgs[0].getAttribute('class') || '').toContain('animate-spin')
    // 仍保持 button 下只有 2 个直接 span 子节点，justify-between 布局不被第三个外层图标拆散
    const button = container.querySelector('button')!
    expect(button.children).toHaveLength(2)
  })

  it('响应式隐藏文案按钮（hidden md:inline）在 loading 时仍严格渲染单个旋转图标', async () => {
    const { Button } = await import('./components/Primitives')
    const { RefreshCw } = await import('lucide-react')
    const { container } = render(
      <Button size="sm" variant="ghost" loading>
        <RefreshCw className="h-3.5 w-3.5" />
        <span className="hidden md:inline">刷新数据</span>
      </Button>,
    )
    expect(container.querySelectorAll('svg')).toHaveLength(1)
  })

  it('纯文字按钮或调用方已手动隐藏图标时，loading 自动前置单个旋转图标', async () => {
    const { Button } = await import('./components/Primitives')
    const { RefreshCw } = await import('lucide-react')
    const loading = true
    const { container } = render(
      <Button size="sm" loading={loading}>
        {!loading && <RefreshCw className="h-3.5 w-3.5" />}
        重新加载
      </Button>,
    )
    expect(container.querySelectorAll('svg')).toHaveLength(1)
    expect(screen.getByRole('button', { name: '重新加载' })).toBeDisabled()
  })
})
