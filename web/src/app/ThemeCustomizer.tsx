import React, { useEffect, useRef } from 'react'
import { Check, Monitor, Moon, Palette, RotateCcw, SlidersHorizontal, Sun, X } from 'lucide-react'
import { cn } from '@/design-system'
import {
  ACCENT_PRESETS,
  DEFAULT_DARK_ACCENT,
  type ContentWidthMode,
  type NavLayoutMode,
  type ThemePreference,
  useUIStore,
} from '@/stores/uiStore'

function getCheckContrastColor(hexColor: string): string {
  const clean = hexColor.replace('#', '')
  if (clean.length !== 6) return '#FFFFFF'
  const r = Number.parseInt(clean.slice(0, 2), 16)
  const g = Number.parseInt(clean.slice(2, 4), 16)
  const b = Number.parseInt(clean.slice(4, 6), 16)
  const luminance = (0.299 * r + 0.587 * g + 0.114 * b) / 255
  return luminance > 0.68 ? '#181A22' : '#FFFFFF'
}

const THEME_MODE_OPTIONS: Array<{
  value: ThemePreference
  label: string
  icon: React.ComponentType<{ className?: string }>
}> = [
  { value: 'light', label: '浅色', icon: Sun },
  { value: 'dark', label: '暗色', icon: Moon },
  { value: 'system', label: '跟随系统', icon: Monitor },
]

const NAV_LAYOUT_OPTIONS: Array<{ value: NavLayoutMode; label: string }> = [
  { value: 'vertical', label: '垂直侧栏' },
  { value: 'collapsed', label: '折叠侧栏' },
  { value: 'horizontal', label: '顶部水平' },
]

const CONTENT_WIDTH_OPTIONS: Array<{ value: ContentWidthMode; label: string; badge: string }> = [
  { value: 'standard', label: '标准', badge: '1440px' },
  { value: 'wide', label: '宽屏', badge: '1920px' },
  { value: 'full', label: '铺满', badge: '100%' },
]

/**
 * 1:1 复刻旧版 MoviePilot-Neo `ThemeCustomizer.vue` 右侧外观与布局抽屉：
 * 320px 宽无圆角右侧面板（<=600px 全宽）、4 组微型界面示意图（色彩模式 / 12色强调色+自定义取色 / 桌面导航布局 / 内容宽度），
 * 支持 Esc 与外部 pointerdown 关闭。
 */
export function ThemeCustomizer() {
  const open = useUIStore(s => s.customizerOpen)
  const setOpen = useUIStore(s => s.setCustomizerOpen)
  const themePreference = useUIStore(s => s.themePreference)
  const setThemePreference = useUIStore(s => s.setThemePreference)
  const accentColor = useUIStore(s => s.accentColor)
  const setAccentColor = useUIStore(s => s.setAccentColor)
  const navLayout = useUIStore(s => s.navLayout)
  const setNavLayout = useUIStore(s => s.setNavLayout)
  const contentWidth = useUIStore(s => s.contentWidth)
  const setContentWidth = useUIStore(s => s.setContentWidth)
  const resetAppearance = useUIStore(s => s.resetAppearance)

  const panelRef = useRef<HTMLElement | null>(null)
  const colorInputRef = useRef<HTMLInputElement | null>(null)

  useEffect(() => {
    if (!open) return

    document.documentElement.setAttribute('data-theme-customizer-open', 'true')

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setOpen(false)
    }
    const onPointerDown = (event: PointerEvent) => {
      if (event.pointerType === 'mouse' && event.button !== 0) return
      const target = event.target
      if (!(target instanceof Node)) return
      if (panelRef.current?.contains(target)) return
      setOpen(false)
    }

    window.addEventListener('keydown', onKeyDown)
    document.addEventListener('pointerdown', onPointerDown, true)
    return () => {
      document.documentElement.removeAttribute('data-theme-customizer-open')
      window.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('pointerdown', onPointerDown, true)
    }
  }, [open, setOpen])

  if (!open) return null

  const normalizedAccent = accentColor.toUpperCase()
  const isCustomColor = !ACCENT_PRESETS.some(p => p.hex.toUpperCase() === normalizedAccent)
  const isCustomized =
    themePreference !== 'dark' ||
    normalizedAccent !== DEFAULT_DARK_ACCENT.toUpperCase() ||
    navLayout !== 'vertical' ||
    contentWidth !== 'standard'
  const activeWidthBadge = CONTENT_WIDTH_OPTIONS.find(o => o.value === contentWidth)?.badge ?? '1440px'

  return (
    <aside
      ref={panelRef}
      role="dialog"
      aria-label="外观与布局"
      className="fixed top-0 right-0 z-[var(--z-drawer)] flex flex-col w-screen sm:w-[320px] h-dvh pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px))] pb-[var(--safe-bottom)] pr-[var(--safe-right)] bg-[var(--bg-surface)] border-l border-[var(--border-hairline)] [box-shadow:var(--overlay-shadow)] text-[var(--fg-primary)]"
    >
      {/* 52px 顶栏 */}
      <header className="h-[52px] shrink-0 px-4 border-b border-[var(--border-subtle)] flex items-center justify-between gap-3">
        <div className="flex items-center gap-2 min-w-0">
          <SlidersHorizontal className="h-[17px] w-[17px] text-[var(--fg-secondary)] shrink-0" />
          <h2 className="text-[14.5px] font-semibold tracking-[-0.005em] text-[var(--fg-primary)] truncate">
            外观与布局
          </h2>
        </div>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={resetAppearance}
            title="恢复默认外观"
            aria-label="恢复默认外观"
            className="relative h-[30px] w-[30px] rounded-[8px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
          >
            {isCustomized && (
              <span
                aria-hidden="true"
                className="absolute top-[5px] right-[5px] h-[6px] w-[6px] rounded-full bg-[var(--accent-primary)]"
              />
            )}
            <RotateCcw className="h-[15px] w-[15px]" />
          </button>
          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label="关闭外观抽屉"
            className="h-[30px] w-[30px] rounded-[8px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
          >
            <X className="h-[16px] w-[16px]" />
          </button>
        </div>
      </header>

      {/* 4 组可视化外观面板 */}
      <div className="flex-1 min-h-0 overflow-y-auto px-4 py-[18px] space-y-5 overscroll-contain">
        {/* 分组 1：色彩模式 */}
        <section className="space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-[12.5px] font-semibold tracking-[0.01em] text-[var(--fg-secondary)]">色彩模式</h3>
          </div>
          <div className="grid grid-cols-3 gap-2">
            {THEME_MODE_OPTIONS.map(opt => {
              const Icon = opt.icon
              const active = themePreference === opt.value
              return (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => setThemePreference(opt.value)}
                  aria-pressed={active}
                  className={cn(
                    'mp-tile flex flex-col items-stretch gap-1.5 p-[6px] cursor-pointer',
                    active
                      ? 'is-selected text-[var(--fg-primary)] font-semibold'
                      : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  {/* 40px 高双栏微型界面预览 */}
                  <span
                    aria-hidden="true"
                    className={cn(
                      'grid grid-cols-[26%_1fr] h-[40px] w-full rounded-[5px] overflow-hidden',
                      opt.value === 'light' && 'bg-[#fafafc]',
                      opt.value === 'dark' && 'bg-[#1d1f27]',
                      opt.value === 'system' &&
                        'bg-[linear-gradient(110deg,#fafafc_0_50%,#1d1f27_50%_100%)]',
                    )}
                  >
                    <span
                      className={cn(
                        'flex flex-col gap-[3px] px-1 py-1.5',
                        opt.value === 'dark' ? 'bg-[#15161c]' : 'bg-[#eef0f5]',
                      )}
                    >
                      <i
                        className={cn(
                          'block h-[3px] rounded-[2px]',
                          opt.value === 'dark' ? 'bg-white/22' : 'bg-[#0f172a]/20',
                        )}
                      />
                      <i
                        className={cn(
                          'block h-[3px] w-3/4 rounded-[2px]',
                          opt.value === 'dark' ? 'bg-white/22' : 'bg-[#0f172a]/20',
                        )}
                      />
                    </span>
                    <span className="flex flex-col">
                      <span className="h-[8px] border-b border-[rgba(128,134,150,0.14)]" />
                      <span className="flex-1 flex flex-col gap-[3px] p-[5px]">
                        <i
                          className={cn(
                            'block h-[6px] rounded-[2px]',
                            opt.value === 'light' && 'bg-white',
                            opt.value === 'dark' && 'bg-[#252834]',
                            opt.value === 'system' && 'bg-[#808696]/20',
                          )}
                        />
                        <i
                          className={cn(
                            'block h-[6px] rounded-[2px]',
                            opt.value === 'light' && 'bg-white',
                            opt.value === 'dark' && 'bg-[#252834]',
                            opt.value === 'system' && 'bg-[#808696]/20',
                          )}
                        />
                      </span>
                    </span>
                  </span>
                  <span className="inline-flex items-center justify-center gap-1 text-[12px] leading-tight whitespace-nowrap">
                    <Icon className="h-3.5 w-3.5 shrink-0" />
                    <span>{opt.label}</span>
                  </span>
                </button>
              )
            })}
          </div>
        </section>

        {/* 分组 2：强调色（12 色预设 + 自定义取色） */}
        <section className="space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-[12.5px] font-semibold tracking-[0.01em] text-[var(--fg-secondary)]">强调色</h3>
            <span className="inline-flex items-center gap-1.5 rounded-[6px] bg-[var(--tile-bg)] px-1.5 py-[3px] font-mono text-[11px] font-medium text-[var(--fg-secondary)] leading-none">
              <span
                className="h-2 w-2 rounded-full shrink-0"
                style={{ backgroundColor: accentColor }}
                aria-hidden="true"
              />
              <span>{normalizedAccent}</span>
            </span>
          </div>
          <div className="grid grid-cols-7 gap-2 justify-between">
            {ACCENT_PRESETS.map(preset => {
              const active = preset.hex.toUpperCase() === normalizedAccent
              return (
                <button
                  key={preset.hex}
                  type="button"
                  title={preset.name}
                  aria-label={`选择强调色 ${preset.name}`}
                  aria-pressed={active}
                  onClick={() => setAccentColor(preset.hex)}
                  style={{
                    backgroundColor: preset.hex,
                    boxShadow: active
                      ? '0 0 0 2px var(--bg-surface), 0 0 0 3.5px var(--fg-primary)'
                      : undefined,
                  }}
                  className="relative h-[34px] w-[34px] rounded-[8px] border border-black/12 inline-flex items-center justify-center transition-transform duration-150 hover:-translate-y-px cursor-pointer"
                >
                  {active && (
                    <Check
                      className="h-4 w-4 stroke-[2.6]"
                      style={{ color: getCheckContrastColor(preset.hex) }}
                    />
                  )}
                </button>
              )
            })}

            {/* 自定义取色器 */}
            <button
              type="button"
              title="自定义强调色"
              aria-label="选择自定义强调色"
              onClick={() => colorInputRef.current?.click()}
              style={
                isCustomColor
                  ? {
                      backgroundColor: accentColor,
                      boxShadow: '0 0 0 2px var(--bg-surface), 0 0 0 3.5px var(--fg-primary)',
                    }
                  : undefined
              }
              className={cn(
                'relative h-[34px] w-[34px] rounded-[8px] inline-flex items-center justify-center transition-transform duration-150 hover:-translate-y-px cursor-pointer',
                isCustomColor
                  ? 'border border-solid border-black/15'
                  : 'border border-dashed border-[var(--border-strong)] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
              )}
            >
              <Palette
                className="h-4 w-4"
                style={isCustomColor ? { color: getCheckContrastColor(accentColor) } : undefined}
              />
              <input
                ref={colorInputRef}
                type="color"
                value={accentColor}
                onChange={e => setAccentColor(e.target.value)}
                className="sr-only"
                aria-hidden="true"
                tabIndex={-1}
              />
            </button>
          </div>
        </section>

        {/* 分组 3：桌面导航布局 */}
        <section className="space-y-2.5 hidden lg:block">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-[12.5px] font-semibold tracking-[0.01em] text-[var(--fg-secondary)]">桌面导航布局</h3>
          </div>
          <div className="grid grid-cols-3 gap-2">
            {NAV_LAYOUT_OPTIONS.map(opt => {
              const active = navLayout === opt.value
              return (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => setNavLayout(opt.value)}
                  aria-pressed={active}
                  className={cn(
                    'mp-tile flex flex-col items-stretch gap-1.5 p-[6px] cursor-pointer',
                    active
                      ? 'is-selected text-[var(--fg-primary)] font-semibold'
                      : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  {/* 微型 IDE 布局示意图 */}
                  {opt.value === 'horizontal' ? (
                    <span
                      aria-hidden="true"
                      className="flex flex-col h-[40px] w-full rounded-[5px] overflow-hidden bg-[var(--bg-canvas)]"
                    >
                      <span className="h-[11px] px-1.5 flex items-center gap-1 bg-[var(--bg-sidebar)]">
                        <i className="block h-[3.5px] w-3 rounded-[2px] bg-[var(--accent-primary)]" />
                        <i className="block h-[3px] w-2.5 rounded-[2px] bg-[var(--fg-muted)]/35" />
                        <i className="block h-[3px] w-2.5 rounded-[2px] bg-[var(--fg-muted)]/35" />
                      </span>
                      <span className="flex-1 p-1.5 grid grid-cols-2 gap-1">
                        <i className="block rounded-[2px] bg-[var(--bg-surface)]" />
                        <i className="block rounded-[2px] bg-[var(--bg-surface)]" />
                      </span>
                    </span>
                  ) : (
                    <span
                      aria-hidden="true"
                      className={cn(
                        'grid h-[40px] w-full rounded-[5px] overflow-hidden bg-[var(--bg-canvas)]',
                        opt.value === 'collapsed' ? 'grid-cols-[14px_1fr]' : 'grid-cols-[28%_1fr]',
                      )}
                    >
                      <span className="flex flex-col gap-[3px] p-1 bg-[var(--bg-sidebar)]">
                        <i className="block h-[3.5px] rounded-[2px] bg-[var(--accent-primary)]" />
                        <i className="block h-[3px] rounded-[2px] bg-[var(--fg-muted)]/35" />
                        <i className="block h-[3px] rounded-[2px] bg-[var(--fg-muted)]/25" />
                      </span>
                      <span className="flex flex-col">
                        <span className="h-[8px] border-b border-[var(--border-subtle)]" />
                        <span className="flex-1 p-1 grid grid-cols-2 gap-1">
                          <i className="block rounded-[2px] bg-[var(--bg-surface)]" />
                          <i className="block rounded-[2px] bg-[var(--bg-surface)]" />
                        </span>
                      </span>
                    </span>
                  )}
                  <span className="text-[12px] leading-tight text-center whitespace-nowrap">{opt.label}</span>
                </button>
              )
            })}
          </div>
        </section>

        {/* 分组 4：页面内容宽度 */}
        <section className="space-y-2.5 hidden lg:block">
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-[12.5px] font-semibold tracking-[0.01em] text-[var(--fg-secondary)]">页面内容宽度</h3>
            <span className="inline-flex items-center rounded-[6px] bg-[var(--tile-bg)] px-1.5 py-[3px] font-mono text-[11px] font-medium text-[var(--fg-secondary)] leading-none tabular-nums">
              {activeWidthBadge}
            </span>
          </div>
          <div className="grid grid-cols-3 gap-2">
            {CONTENT_WIDTH_OPTIONS.map(opt => {
              const active = contentWidth === opt.value
              const stageWidthClass =
                opt.value === 'standard' ? 'w-[62%]' : opt.value === 'wide' ? 'w-[82%]' : 'w-full'
              return (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => setContentWidth(opt.value)}
                  aria-pressed={active}
                  className={cn(
                    'mp-tile flex flex-col items-stretch gap-1.5 p-[6px] cursor-pointer',
                    active
                      ? 'is-selected text-[var(--fg-primary)] font-semibold'
                      : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  <span
                    aria-hidden="true"
                    className="flex flex-col h-[40px] w-full rounded-[5px] overflow-hidden bg-[var(--bg-canvas)]"
                  >
                    <span className="h-[8px] border-b border-[var(--border-subtle)] flex items-center justify-center px-1">
                      <i className={cn('block h-[2.5px] rounded-[2px] bg-[var(--fg-muted)]/35', stageWidthClass)} />
                    </span>
                    <span className="flex-1 p-1 flex items-stretch justify-center">
                      <span className={cn('grid grid-cols-2 gap-1', stageWidthClass)}>
                        <i className="block rounded-[2px] bg-[var(--accent-soft)]" />
                        <i className="block rounded-[2px] bg-[var(--bg-surface)]" />
                      </span>
                    </span>
                  </span>
                  <span className="text-[12px] leading-tight text-center whitespace-nowrap">{opt.label}</span>
                </button>
              )
            })}
          </div>
        </section>
      </div>

      {/* 底栏 */}
      <footer className="shrink-0 px-4 py-2.5 border-t border-[var(--border-subtle)] text-[11.5px] text-[var(--fg-muted)]">
        外观与布局偏好会自动保存在当前浏览器
      </footer>
    </aside>
  )
}
