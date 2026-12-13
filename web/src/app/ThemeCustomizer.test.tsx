import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const memoryStorage = new Map<string, string>()
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: (key: string) => memoryStorage.get(key) ?? null,
      setItem: (key: string, value: string) => memoryStorage.set(key, String(value)),
      removeItem: (key: string) => memoryStorage.delete(key),
      clear: () => memoryStorage.clear(),
    },
  })
})

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { ACCENT_PRESETS, DEFAULT_DARK_ACCENT, useUIStore } from '@/stores/uiStore'
import { ThemeCustomizer } from './ThemeCustomizer'

function resetAppearanceState(customizerOpen = true) {
  useUIStore.setState({
    theme: 'dark',
    themePreference: 'dark',
    accentColor: DEFAULT_DARK_ACCENT,
    navLayout: 'vertical',
    sidebarCollapsed: false,
    contentWidth: 'standard',
    customizerOpen,
  })
}

describe('ThemeCustomizer 外观与布局抽屉', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.restoreAllMocks()
    resetAppearanceState()
  })

  afterEach(() => {
    cleanup()
    resetAppearanceState(false)
  })

  it('使用高于 Popover 的遮罩阻断背后交互，打开时清除触发器焦点，并支持遮罩与 Escape 关闭', () => {
    resetAppearanceState(false)
    const { rerender } = render(
      <>
        <button type="button">用户菜单</button>
        <ThemeCustomizer />
      </>,
    )
    const trigger = screen.getByRole('button', { name: '用户菜单' })
    trigger.focus()
    expect(trigger).toHaveFocus()

    act(() => useUIStore.getState().setCustomizerOpen(true))
    rerender(
      <>
        <button type="button">用户菜单</button>
        <ThemeCustomizer />
      </>,
    )

    const dialog = screen.getByRole('dialog', { name: '外观与布局' })
    expect(trigger).not.toHaveFocus()
    expect(dialog).toHaveAttribute('aria-modal', 'true')
    expect(dialog.parentElement).toHaveClass('z-[75]')
    expect(screen.getByRole('button', { name: '关闭外观与布局遮罩' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '关闭外观与布局遮罩' }))
    expect(useUIStore.getState().customizerOpen).toBe(false)
    expect(screen.queryByRole('dialog', { name: '外观与布局' })).toBeNull()

    act(() => useUIStore.getState().setCustomizerOpen(true))
    expect(screen.getByRole('dialog', { name: '外观与布局' })).toBeInTheDocument()
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(useUIStore.getState().customizerOpen).toBe(false)
  })

  it('以 6 列展示 12 色预设，并支持取色器与 HEX 输入即时生效及无效格式反馈', () => {
    render(<ThemeCustomizer />)
    const presetGroup = screen.getByRole('group', { name: '强调色预设' })
    expect(within(presetGroup).getAllByRole('button')).toHaveLength(ACCENT_PRESETS.length)
    expect(presetGroup).toHaveClass('grid-cols-6')

    const hexInput = screen.getByRole('textbox', { name: '自定义强调色 HEX' })
    fireEvent.change(hexInput, { target: { value: '#6C5AE0' } })
    expect(useUIStore.getState().accentColor).toBe('#6C5AE0')
    expect(hexInput).toHaveValue('#6C5AE0')
    expect(hexInput).toHaveAttribute('aria-invalid', 'false')

    fireEvent.change(hexInput, { target: { value: '#12XY' } })
    expect(useUIStore.getState().accentColor).toBe('#6C5AE0')
    expect(hexInput).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByText('格式无效，请输入 # 加 6 位十六进制字符')).toBeInTheDocument()

    fireEvent.change(hexInput, { target: { value: '1976d2' } })
    expect(useUIStore.getState().accentColor).toBe('#1976D2')
    expect(hexInput).toHaveValue('#1976D2')

    fireEvent.change(screen.getByLabelText('打开自定义颜色选择器'), { target: { value: '#009688' } })
    expect(useUIStore.getState().accentColor).toBe('#009688')

    fireEvent.click(screen.getByRole('button', { name: '选择强调色 钴蓝' }))
    expect(useUIStore.getState().accentColor).toBe('#1976D2')
    expect(hexInput).toHaveValue('#1976D2')
    expect(screen.getByText('钴蓝')).toBeInTheDocument()
  })

  it('实时预览同步色彩、导航与内容宽度，恢复默认仅在存在自定义项时出现一次', () => {
    render(<ThemeCustomizer />)
    expect(screen.queryByRole('button', { name: '恢复默认' })).toBeNull()
    expect(screen.getByText('自动保存至当前浏览器')).toBeInTheDocument()
    expect(screen.getByRole('img', { name: /实时预览/ })).toHaveAccessibleName(
      '实时预览：暗色模式，垂直侧栏，内容宽度标准 1440px',
    )

    fireEvent.click(screen.getByRole('radio', { name: '浅色' }))
    fireEvent.click(screen.getByRole('radio', { name: '折叠侧栏' }))
    fireEvent.click(screen.getByRole('radio', { name: /宽屏/ }))
    expect(useUIStore.getState().themePreference).toBe('light')
    expect(useUIStore.getState().navLayout).toBe('collapsed')
    expect(useUIStore.getState().contentWidth).toBe('wide')
    expect(screen.getByRole('img', { name: /实时预览/ })).toHaveAccessibleName(
      '实时预览：浅色模式，折叠侧栏，内容宽度宽屏 1920px',
    )

    const resetButtons = screen.getAllByRole('button', { name: '恢复默认' })
    expect(resetButtons).toHaveLength(1)
    fireEvent.click(resetButtons[0])
    expect(useUIStore.getState().themePreference).toBe('dark')
    expect(useUIStore.getState().accentColor).toBe(DEFAULT_DARK_ACCENT)
    expect(useUIStore.getState().navLayout).toBe('vertical')
    expect(useUIStore.getState().contentWidth).toBe('standard')
    expect(screen.queryByRole('button', { name: '恢复默认' })).toBeNull()
  })

  it('色彩模式支持方向键、Home 与 End 切换并移动焦点', () => {
    render(<ThemeCustomizer />)
    const dark = screen.getByRole('radio', { name: '暗色' })
    dark.focus()

    fireEvent.keyDown(dark, { key: 'ArrowRight' })
    const system = screen.getByRole('radio', { name: '跟随系统' })
    expect(system).toHaveAttribute('aria-checked', 'true')
    expect(system).toHaveFocus()

    fireEvent.keyDown(system, { key: 'ArrowRight' })
    const light = screen.getByRole('radio', { name: '浅色' })
    expect(light).toHaveAttribute('aria-checked', 'true')
    expect(light).toHaveFocus()

    fireEvent.keyDown(light, { key: 'End' })
    expect(system).toHaveAttribute('aria-checked', 'true')
    fireEvent.keyDown(system, { key: 'Home' })
    expect(light).toHaveAttribute('aria-checked', 'true')
    expect(light).toHaveFocus()
  })
})
