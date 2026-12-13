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

import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { api } from '@/lib/api/client'
import { useAuthStore } from '@/stores/authStore'
import { DEFAULT_PINNED_SHORTCUT_TOOLS, useUIStore } from '@/stores/uiStore'
import { AppShell } from './AppShell'

function createClient() {
  return new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
}

function renderAppShell(initialEntry = '/') {
  const qc = createClient()
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route path="/" element={<AppShell />}>
            <Route index element={<div>首页内容</div>} />
            <Route path="subscribe/tv" element={<div>剧集订阅</div>} />
            <Route path="downloads" element={<div>下载管理</div>} />
            <Route path="history" element={<div>媒体整理</div>} />
            <Route path="profile" element={<div>个人资料</div>} />
            <Route path="settings" element={<div>系统设定</div>} />
            <Route path="setup" element={<div>初始化向导</div>} />
          </Route>
          <Route path="/login" element={<div>登录页</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('AppShell 全局外框整改验证', () => {
  beforeEach(() => {
    localStorage.clear()
    useUIStore.setState({
      navLayout: 'vertical',
      sidebarCollapsed: false,
      privacyMode: false,
      mobileMoreOpen: false,
      pinnedShortcutTools: DEFAULT_PINNED_SHORTCUT_TOOLS,
      customizerOpen: false,
    })
    useAuthStore.setState({
      token: 'test-token',
      user: { id: 1, name: 'admin', nickname: '管理员', is_superuser: true },
    })
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    useAuthStore.setState({ token: null, user: null })
  })

  it('顶栏默认外显高频快捷工具并支持在工具下拉中自定义固定，且 ⌘K 搜索可直接匹配工具', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'system/logging/scopes') {
        return { scopes: [{ id: 'all', label: '全部', error_count_1h: 3 }] }
      }
      return []
    })

    renderAppShell()

    // 顶栏默认外显高频快捷工具（名称识别 / 自定义词表 / 规则测试）与工具菜单/实时日志/隐私/通知/头像
    expect(screen.getByRole('button', { name: '打开名称识别' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '打开自定义词表' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '打开规则测试' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '工具菜单' })).toHaveTextContent('工具')
    expect(screen.getByRole('button', { name: '打开实时日志弹窗' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /隐私模式/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '打开通知中心' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '用户菜单' })).toBeInTheDocument()

    // 日志告警红点使用高对比度实底 token
    const logBtn = screen.getByRole('button', { name: '打开实时日志弹窗' })
    const errBadge = await waitFor(() => {
      const badge = logBtn.querySelector('span')
      expect(badge).not.toBeNull()
      expect(badge?.textContent).toBe('3')
      return badge!
    })
    expect(errBadge.className).toContain('bg-[var(--status-err-solid)]')

    // 展开「工具」下拉：包含全部工具与自定义固定按钮，取消固定「规则测试」后顶栏实时移除
    fireEvent.click(screen.getByRole('button', { name: '工具菜单' }))
    expect(await screen.findByText('名称识别')).toBeInTheDocument()
    expect(screen.getByText('自定义词表')).toBeInTheDocument()
    expect(screen.getByText('粘贴文件名，查看识别结果与重命名预览')).toBeInTheDocument()
    expect(screen.getByText('管理识别词、制作组与整理屏蔽词')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '取消固定规则测试' }))
    expect(screen.queryByRole('button', { name: '打开规则测试' })).toBeNull()
    fireEvent.keyDown(document.activeElement || window, { key: 'Escape' })

    // ⌘K 搜索框输入「识别」可直接匹配并触发快捷工具
    fireEvent.keyDown(window, { key: 'k', metaKey: true })
    const searchInput = screen.getByLabelText('搜索媒体或资源')
    fireEvent.change(searchInput, { target: { value: '识别' } })
    const listbox = await screen.findByRole('listbox')
    expect(listbox).toHaveTextContent('快捷工具')
    expect(listbox).toHaveTextContent('名称识别')
  })

  it('用户菜单按「账号 / 界面外观 / 系统维护」三组分隔、移除重复隐私开关，且初始化向导仅在未完成时显示', async () => {
    let needsSetup = false
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'system/setup-wizard') {
        return { completed: !needsSetup, needs_setup: needsSetup }
      }
      if (path === 'system/logging/scopes') return { scopes: [] }
      return []
    })

    const first = renderAppShell()
    fireEvent.keyDown(screen.getByRole('button', { name: '用户菜单' }), { key: 'Enter' })

    expect(await screen.findByText('账号')).toBeInTheDocument()
    expect(screen.getByText('界面外观')).toBeInTheDocument()
    expect(screen.getByText('系统维护')).toBeInTheDocument()
    expect(screen.queryByText('隐私保护模式')).toBeNull()
    await waitFor(() => {
      expect(screen.queryByText('初始化向导')).toBeNull()
    })
    first.unmount()

    // 未完成初始化时显示「初始化向导」入口
    needsSetup = true
    renderAppShell()
    fireEvent.keyDown(screen.getByRole('button', { name: '用户菜单' }), { key: 'Enter' })
    expect(await screen.findByText('初始化向导')).toBeInTheDocument()
  })

  it('折叠侧栏展示分组分隔与中文 aria-label，移动端底部 5 格显示「仪表板 / 订阅 / 下载 / 整理 / 更多」且热区 ≥40px', async () => {
    const { container } = renderAppShell()
    fireEvent.click(screen.getByRole('button', { name: '折叠侧边栏' }))

    // 折叠侧栏：隐藏文字标签，保留分组分隔符（发现/订阅/整理/系统）与链接 aria-label
    const sidebar = container.querySelector('aside')
    expect(sidebar).not.toBeNull()
    expect(sidebar?.querySelector('nav a[href="/"]')?.getAttribute('aria-label')).toBe('仪表板')
    expect(sidebar?.textContent).toContain('发现')
    expect(sidebar?.textContent).toContain('系统')
    expect(sidebar?.querySelector('nav a[href="/logs"]')?.getAttribute('aria-label')).toBe('日志')

    // 移动端主导航 5 格
    const mobileNav = screen.getByLabelText('移动端主导航')
    expect(mobileNav).toHaveTextContent('仪表板')
    expect(mobileNav).toHaveTextContent('订阅')
    expect(mobileNav).toHaveTextContent('下载')
    expect(mobileNav).toHaveTextContent('整理')
    expect(mobileNav).toHaveTextContent('更多')
    expect(mobileNav).not.toHaveTextContent('推荐')
    expect(mobileNav).not.toHaveTextContent('探索')

    // 移动顶栏图标热区 >= 40px (h-10 w-10)
    expect(screen.getByRole('button', { name: '打开导航菜单' }).className).toContain('h-10 w-10')
    expect(screen.getByRole('button', { name: '展开搜索' }).className).toContain('h-10 w-10')
    expect(screen.getByRole('button', { name: '打开实时日志弹窗' }).className).toContain('h-10 w-10')
    expect(screen.getByRole('button', { name: '打开通知中心' }).className).toContain('h-10 w-10')
    expect(screen.getByRole('button', { name: '用户菜单' }).className).toContain('h-10 w-10')

    // 打开「更多」抽屉：包含完整分组导航与快捷工具
    fireEvent.click(screen.getByRole('button', { name: '更多' }))
    const drawer = screen.getByRole('dialog', { name: '全部功能' })
    expect(drawer).toHaveTextContent('推荐')
    expect(drawer).toHaveTextContent('探索')
    expect(drawer).toHaveTextContent('播出日历')
    expect(drawer).toHaveTextContent('文件管理')
    expect(drawer).toHaveTextContent('STRM')
    expect(drawer).toHaveTextContent('快捷工具')
    expect(drawer).toHaveTextContent('名称识别')
  })

  it('移动端展开搜索使用首行覆盖与收起按钮，层级/安全区/HeaderTab 高度与 --mp-sidebar-offset 均符合规范', () => {
    const { container } = renderAppShell()

    // 1. 顶栏与移动底栏层级、HeaderTab min-h 与 main 安全区 padding
    const header = container.querySelector('header')
    const mobileNav = screen.getByLabelText('移动端主导航')
    const tabSlot = container.querySelector('#mp-header-tab-slot')
    const main = container.querySelector('main')

    expect(header?.className).toContain('z-[var(--z-dropdown)]')
    expect(mobileNav.className).toContain('z-30')
    expect(mobileNav.className).not.toContain('z-40')
    expect(tabSlot?.className).toContain('sm:min-h-[44px]')
    expect(tabSlot?.className).not.toContain('sm:h-[44px]')
    expect(main?.className).toContain('pl-[calc(1.25rem+var(--safe-left))]')
    expect(main?.className).toContain('pr-[calc(1.25rem+var(--safe-right))]')

    // 2. --mp-sidebar-offset 随布局联动（展开 260px -> 折叠 68px -> 水平 0px）
    expect(document.documentElement.style.getPropertyValue('--mp-sidebar-offset')).toBe('260px')
    fireEvent.click(screen.getByRole('button', { name: '折叠侧边栏' }))
    expect(document.documentElement.style.getPropertyValue('--mp-sidebar-offset')).toBe('68px')
    act(() => {
      useUIStore.getState().setNavLayout('horizontal')
    })
    expect(document.documentElement.style.getPropertyValue('--mp-sidebar-offset')).toBe('0px')

    // 3. 移动端展开搜索首行覆盖铺满并提供收起按钮
    fireEvent.click(screen.getByRole('button', { name: '展开搜索' }))
    const closeSearchBtn = screen.getByRole('button', { name: '收起搜索' })
    expect(closeSearchBtn).toBeInTheDocument()
    const searchWrapper = closeSearchBtn.parentElement
    expect(searchWrapper?.className).toContain('max-sm:absolute')
    expect(searchWrapper?.className).toContain('max-sm:inset-x-3')
    expect(searchWrapper?.className).toContain('max-sm:z-20')

    fireEvent.click(closeSearchBtn)
    expect(screen.queryByRole('button', { name: '收起搜索' })).toBeNull()
  })
})
