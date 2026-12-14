import React from 'react'
import * as SwitchPrimitive from '@radix-ui/react-switch'
import * as CheckboxPrimitive from '@radix-ui/react-checkbox'
import * as SelectPrimitive from '@radix-ui/react-select'
import * as TabsPrimitive from '@radix-ui/react-tabs'
import { Check, ChevronDown, Minus, Plus } from 'lucide-react'
import { cn } from '../cn'

export function Switch({
  className,
  ...props
}: React.ComponentPropsWithoutRef<typeof SwitchPrimitive.Root>) {
  return (
    <SwitchPrimitive.Root
      className={cn(
        'peer inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border border-transparent transition-[background-color,box-shadow,transform] duration-200 ease-[cubic-bezier(0.2,0,0,1)] active:scale-95 bg-[var(--mp-switch-off-bg)] data-[state=checked]:bg-[var(--accent-primary)] disabled:cursor-not-allowed disabled:opacity-50',
        className,
      )}
      {...props}
    >
      <SwitchPrimitive.Thumb
        className={cn(
          'pointer-events-none block h-3.5 w-3.5 rounded-full bg-white shadow-sm transition-transform duration-200 ease-[cubic-bezier(0.2,0,0,1)] translate-x-[3px] data-[state=checked]:translate-x-[19px]',
        )}
      />
    </SwitchPrimitive.Root>
  )
}

export function Checkbox({
  className,
  ...props
}: React.ComponentPropsWithoutRef<typeof CheckboxPrimitive.Root>) {
  return (
    <CheckboxPrimitive.Root
      className={cn(
        'peer h-4 w-4 shrink-0 rounded-[5px] border border-[var(--border-strong)] bg-[var(--field-bg)] cursor-pointer transition-[background-color,border-color,transform] duration-150 active:scale-90 data-[state=checked]:bg-[var(--accent-primary)] data-[state=checked]:border-[var(--accent-primary)] data-[state=checked]:text-white flex items-center justify-center disabled:opacity-50',
        className,
      )}
      {...props}
    >
      <CheckboxPrimitive.Indicator className="flex items-center justify-center text-current mp-anim-check-in">
        <Check className="h-3 w-3 stroke-[2.5]" />
      </CheckboxPrimitive.Indicator>
    </CheckboxPrimitive.Root>
  )
}

export interface SelectOption {
  value: string
  label: string
  disabled?: boolean
}

export function Select({
  value,
  onValueChange,
  options,
  placeholder = '请选择',
  size = 'md',
  className,
  disabled,
  id,
  'aria-label': ariaLabel,
}: {
  value?: string
  onValueChange: (val: string) => void
  options: SelectOption[]
  placeholder?: string
  size?: 'sm' | 'md'
  className?: string
  disabled?: boolean
  id?: string
  'aria-label'?: string
}) {
  // Radix Select 不允许空字符串作为 SelectItem.value：仅当 options 显式包含空值项时启用哨兵值，
  // 否则将 "" 归一化为 undefined，避免屏蔽 placeholder 或造成触发器渲染空白。
  const EMPTY_SENTINEL = '__MP_EMPTY__'
  const hasEmptyOption = options.some(opt => opt.value === '')
  const safeValue = value === '' ? (hasEmptyOption ? EMPTY_SENTINEL : undefined) : value
  return (
    <SelectPrimitive.Root
      value={safeValue}
      onValueChange={v => onValueChange(v === EMPTY_SENTINEL ? '' : v)}
      disabled={disabled}
    >
      <SelectPrimitive.Trigger
        id={id}
        aria-label={ariaLabel}
        className={cn(
          'group flex w-full items-center justify-between gap-2 rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 text-[var(--fg-primary)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/30 transition-[background-color,border-color,box-shadow] duration-150 disabled:opacity-50 cursor-pointer',
          size === 'sm' ? 'h-8 text-xs' : 'h-8.5 text-[13px]',
          className,
        )}
      >
        <span className="truncate text-left">
          <SelectPrimitive.Value placeholder={placeholder} />
        </span>
        <SelectPrimitive.Icon asChild>
          <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0 transition-transform duration-150 ease-[cubic-bezier(0.2,0,0,1)] group-data-[state=open]:rotate-180" />
        </SelectPrimitive.Icon>
      </SelectPrimitive.Trigger>
      <SelectPrimitive.Portal>
        <SelectPrimitive.Content
          position="popper"
          sideOffset={6}
          collisionPadding={8}
          className="z-[var(--z-popover)] max-h-72 min-w-[var(--radix-select-trigger-width)] overflow-hidden rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] text-[var(--fg-primary)] mp-anim-popover-in"
        >
          <SelectPrimitive.Viewport className="p-1">
            {options.map(opt => {
              const itemVal = opt.value === '' ? EMPTY_SENTINEL : opt.value
              return (
                <SelectPrimitive.Item
                  key={itemVal}
                  value={itemVal}
                  disabled={opt.disabled}
                  className="relative flex w-full cursor-pointer select-none items-center rounded-md py-1.5 pl-7 pr-2.5 text-[13px] outline-none transition-colors hover:bg-[var(--tile-hover-bg)] focus:bg-[var(--tile-hover-bg)] data-[disabled]:opacity-40"
                >
                  <span className="absolute left-2 flex h-3.5 w-3.5 items-center justify-center">
                    <SelectPrimitive.ItemIndicator>
                      <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                    </SelectPrimitive.ItemIndicator>
                  </span>
                  <SelectPrimitive.ItemText>{opt.label}</SelectPrimitive.ItemText>
                </SelectPrimitive.Item>
              )
            })}
          </SelectPrimitive.Viewport>
        </SelectPrimitive.Content>
      </SelectPrimitive.Portal>
    </SelectPrimitive.Root>
  )
}

export interface SegmentedOption<T extends string = string> {
  value: T
  label: string
  icon?: React.ReactNode
  badge?: number | string
  extra?: React.ReactNode
  disabled?: boolean
}

/**
 * 统一凹槽分段切换控件（收编全站手写 `.mp-tab-groove`，内置真实测量平滑滑块指示器与键盘左右方向键导航）。
 */
export function SegmentedControl<T extends string = string>({
  options,
  value,
  onValueChange,
  size = 'sm',
  fullWidth = false,
  roleMode = 'radio',
  className,
  ariaLabel,
}: {
  options: Array<SegmentedOption<T>>
  value: T
  onValueChange: (val: T) => void
  size?: 'sm' | 'md'
  fullWidth?: boolean
  roleMode?: 'radio' | 'tab'
  className?: string
  ariaLabel?: string
}) {
  const containerRef = React.useRef<HTMLDivElement | null>(null)
  const itemRefs = React.useRef<Record<string, HTMLButtonElement | null>>({})
  const mountedRef = React.useRef(false)
  const [indicator, setIndicator] = React.useState<{
    left: number
    width: number
    top: number
    height: number
    animate: boolean
  } | null>(null)

  const measureIndicator = React.useCallback(
    (allowAnimate: boolean) => {
      const btn = itemRefs.current[value]
      if (!btn || btn.offsetWidth <= 0 || btn.offsetHeight <= 0) {
        setIndicator(null)
        return
      }
      setIndicator(prev => {
        const next = {
          left: btn.offsetLeft,
          width: btn.offsetWidth,
          top: btn.offsetTop,
          height: btn.offsetHeight,
          animate: allowAnimate && prev !== null,
        }
        if (
          prev &&
          prev.left === next.left &&
          prev.width === next.width &&
          prev.top === next.top &&
          prev.height === next.height
        ) {
          return prev
        }
        return next
      })
    },
    [value],
  )

  React.useLayoutEffect(() => {
    measureIndicator(mountedRef.current)
    mountedRef.current = true
  }, [measureIndicator, options.length, fullWidth, size])

  React.useEffect(() => {
    const el = containerRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => measureIndicator(false))
    ro.observe(el)
    return () => ro.disconnect()
  }, [measureIndicator])

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const enabled = options.filter(o => !o.disabled)
    if (enabled.length <= 1) return
    const curIdx = enabled.findIndex(o => o.value === value)
    if (e.key === 'ArrowRight') {
      e.preventDefault()
      onValueChange(enabled[(curIdx + 1) % enabled.length].value)
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault()
      onValueChange(enabled[(curIdx - 1 + enabled.length) % enabled.length].value)
    }
  }

  const hasFloatingIndicator = indicator !== null

  return (
    <div
      ref={containerRef}
      role={roleMode === 'tab' ? 'tablist' : 'radiogroup'}
      aria-label={ariaLabel}
      onKeyDown={handleKeyDown}
      className={cn(
        'mp-tab-groove relative items-center gap-0.5 max-w-full overflow-x-auto mp-no-scrollbar',
        fullWidth ? 'grid' : 'inline-flex',
        size === 'sm' ? 'p-[2px]' : 'p-[3px]',
        className,
      )}
      style={fullWidth ? { gridTemplateColumns: `repeat(${Math.max(1, options.length)}, minmax(0, 1fr))` } : undefined}
    >
      {hasFloatingIndicator && (
        <span
          aria-hidden="true"
          className={cn(
            'mp-tab-indicator pointer-events-none absolute left-0 top-0 rounded-[6px] bg-[var(--mp-tab-active-bg)] border border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]',
            indicator.animate && 'transition-[transform,width] duration-200 ease-[cubic-bezier(0.2,0,0,1)]',
          )}
          style={{
            width: `${indicator.width}px`,
            height: `${indicator.height}px`,
            transform: `translate3d(${indicator.left}px, ${indicator.top}px, 0)`,
          }}
        />
      )}
      {options.map(opt => {
        const active = opt.value === value
        return (
          <button
            key={opt.value}
            ref={el => {
              itemRefs.current[opt.value] = el
            }}
            type="button"
            role={roleMode === 'tab' ? 'tab' : 'radio'}
            aria-checked={roleMode === 'radio' ? active : undefined}
            aria-selected={roleMode === 'tab' ? active : undefined}
            disabled={opt.disabled}
            onClick={() => onValueChange(opt.value)}
            className={cn(
              'relative z-[1] inline-flex items-center justify-center gap-1.5 whitespace-nowrap shrink-0 rounded-[6px] border transition-colors duration-150 cursor-pointer select-none focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
              size === 'sm' ? 'h-[26px] px-2.5 text-[12px]' : 'h-[30px] px-3 text-[13px]',
              active
                ? hasFloatingIndicator
                  ? 'bg-transparent text-[var(--fg-primary)] font-semibold border-transparent'
                  : 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                : 'bg-transparent text-[var(--fg-secondary)] font-medium border-transparent hover:text-[var(--fg-primary)]',
              opt.disabled && 'opacity-45 pointer-events-none',
            )}
          >
            {opt.icon && (
              <span
                className={cn(
                  'shrink-0 flex items-center [&>svg]:h-3.5 [&>svg]:w-3.5 transition-colors duration-150',
                  active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)]',
                )}
              >
                {opt.icon}
              </span>
            )}
            <span>{opt.label}</span>
            {opt.badge !== undefined && opt.badge !== '' && (
              <span
                className={cn(
                  'px-1.5 h-[18px] rounded-[4px] mp-text-ui font-medium tabular-nums inline-flex items-center justify-center transition-colors duration-150',
                  active ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]' : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                )}
              >
                {opt.badge}
              </span>
            )}
            {opt.extra}
          </button>
        )
      })}
    </div>
  )
}

export const Tabs = TabsPrimitive.Root

export function TabsList({
  className,
  variant = 'underline',
  ...props
}: React.ComponentPropsWithoutRef<typeof TabsPrimitive.List> & { variant?: 'underline' | 'segmented' }) {
  return (
    <TabsPrimitive.List
      className={cn(
        variant === 'underline'
          ? 'inline-flex items-center gap-1 border-b border-[var(--border-hairline)] overflow-x-auto max-w-full mp-no-scrollbar'
          : 'mp-tab-groove inline-flex items-center gap-0.5 overflow-x-auto max-w-full mp-no-scrollbar',
        className,
      )}
      {...props}
    />
  )
}

export function TabsTrigger({
  className,
  variant = 'underline',
  ...props
}: React.ComponentPropsWithoutRef<typeof TabsPrimitive.Trigger> & { variant?: 'underline' | 'segmented' }) {
  return (
    <TabsPrimitive.Trigger
      className={cn(
        'inline-flex items-center justify-center gap-1.5 whitespace-nowrap text-[13px] font-medium transition-[background-color,border-color,color,box-shadow] duration-150 cursor-pointer select-none',
        variant === 'underline'
          ? 'px-3 py-2 text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] border-b-2 border-transparent -mb-px data-[state=active]:text-[var(--fg-primary)] data-[state=active]:border-[var(--accent-primary)]'
          : 'px-2.5 py-1.5 rounded-[7px] text-xs border border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] data-[state=active]:bg-[var(--mp-tab-active-bg)] data-[state=active]:text-[var(--fg-primary)] data-[state=active]:border-[var(--mp-tab-active-border)] data-[state=active]:[box-shadow:var(--mp-tab-active-shadow)]',
        className,
      )}
      {...props}
    />
  )
}

export function TabsContent({
  className,
  ...props
}: React.ComponentPropsWithoutRef<typeof TabsPrimitive.Content>) {
  return <TabsPrimitive.Content className={cn('mp-anim-tab-in outline-none', className)} {...props} />
}

export interface SliderProps {
  value: number
  onValueChange: (val: number) => void
  min?: number
  max?: number
  step?: number
  disabled?: boolean
  className?: string
  formatTooltip?: (val: number) => string
  'aria-label'?: string
}

/**
 * 设计系统高颜值滑动条（替代粗糙浏览器原生 range）：
 * - 5px 冷静深槽轨道 + 主题色实时填充进度条 + 14px 精致高光圆点拇指；
 * - 拖拽时实时跟手无延迟 + 柔光环反馈与可选浮层数值提示，点击轨道跳转带平滑过渡；
 * - 底层透明 range 承接完整鼠标/触摸/键盘无障碍交互。
 */
export function Slider({
  value,
  onValueChange,
  min = 0,
  max = 100,
  step = 1,
  disabled = false,
  className,
  formatTooltip,
  'aria-label': ariaLabel,
}: SliderProps) {
  const [dragging, setDragging] = React.useState(false)
  const [hovered, setHovered] = React.useState(false)
  const safeSpan = max > min ? max - min : 1
  const clamped = Math.min(max, Math.max(min, Number.isFinite(value) ? value : min))
  const percent = ((clamped - min) / safeSpan) * 100
  const showTip = Boolean(formatTooltip) && (dragging || hovered)

  return (
    <div
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      className={cn(
        'group/slider relative flex h-6 w-full items-center select-none touch-none',
        disabled && 'opacity-45 pointer-events-none',
        className,
      )}
    >
      {/* 底层原生 range 覆盖：零额外依赖获得完整触摸/拖拽/键盘方向键/无障碍支持 */}
      <input
        type="range"
        min={min}
        max={max}
        step={step}
        value={clamped}
        disabled={disabled}
        aria-label={ariaLabel}
        onPointerDown={() => setDragging(true)}
        onPointerUp={() => setDragging(false)}
        onPointerCancel={() => setDragging(false)}
        onBlur={() => setDragging(false)}
        onChange={e => onValueChange(Number(e.target.value))}
        className="peer absolute inset-0 z-[2] h-full w-full cursor-pointer opacity-0 m-0"
      />

      {/* 视觉轨道与填充条 */}
      <div className="relative h-[5px] w-full rounded-full bg-[var(--tile-hover-bg)] ring-1 ring-inset ring-[var(--border-subtle)] overflow-hidden">
        <div
          className={cn(
            'absolute left-0 top-0 bottom-0 rounded-full bg-[var(--accent-primary)]',
            !dragging && 'transition-[width] duration-150 ease-[cubic-bezier(0.2,0,0,1)]',
          )}
          style={{ width: `${percent}%` }}
        />
      </div>

      {/* 视觉精致拇指圆点 */}
      <div
        aria-hidden="true"
        className={cn(
          'pointer-events-none absolute top-1/2 z-[1] -translate-x-1/2 -translate-y-1/2 h-[14px] w-[14px] rounded-full bg-white border-[2px] border-[var(--accent-primary)] shadow-[0_1px_4px_rgba(0,0,0,0.3)]',
          !dragging && 'transition-[left,transform,box-shadow] duration-150 ease-[cubic-bezier(0.2,0,0,1)]',
          dragging
            ? 'scale-[1.18] ring-[5px] ring-[var(--accent-primary)]/25'
            : 'group-hover/slider:scale-110 peer-focus-visible:ring-[4px] peer-focus-visible:ring-[var(--accent-primary)]/30',
        )}
        style={{ left: `${percent}%` }}
      >
        {showTip && formatTooltip && (
          <span className="absolute bottom-full left-1/2 -translate-x-1/2 mb-2 px-1.5 py-0.5 rounded-md bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] mp-text-ui font-semibold tabular-nums text-[var(--fg-primary)] whitespace-nowrap mp-anim-tooltip-in">
            {formatTooltip(clamped)}
          </span>
        )}
      </div>
    </div>
  )
}

export interface NumberInputProps {
  value: number | string | null | undefined
  onValueChange: (val: number) => void
  min?: number
  max?: number
  step?: number
  unit?: string
  placeholder?: string
  size?: 'sm' | 'md'
  /** 步进按钮形态：stacked（默认，右侧并排 -/+ 双键，满足 WCAG 2.5.8 ≥24px 目标尺寸）/ stepper（左右对称 - +）/ none */
  controls?: 'stacked' | 'stepper' | 'none'
  /** 非聚焦态为正数前置 + 号（适合加扣分场景） */
  showSign?: boolean
  /** 允许清空表示“不限 / 自动 / 默认”，清空后触发 onEmpty 而不回填 0 */
  allowEmpty?: boolean
  onEmpty?: () => void
  disabled?: boolean
  className?: string
  inputClassName?: string
  title?: string
  'aria-label'?: string
  id?: string
}

/**
 * 标准设计系统数字输入与微调控件（对标 Mantine / Linear / Apple macOS）：
 * - 基于 text + inputMode 实现，支持自然输入负号/小数中间态、Shift+方向键 10x 快调与失焦自动归一化；
 * - 默认采用右侧并排 -/+ 步进键（每键 ≥25×30px，触控端 ≥44×44px），严格满足 WCAG 2.5.8 目标尺寸要求。
 */
export function NumberInput({
  value,
  onValueChange,
  min,
  max,
  step = 1,
  unit,
  placeholder,
  size = 'md',
  controls = 'stacked',
  showSign = false,
  allowEmpty = false,
  onEmpty,
  disabled = false,
  className,
  inputClassName,
  title,
  'aria-label': ariaLabel,
  id,
}: NumberInputProps) {
  const numVal = value === '' || value === null || value === undefined ? Number.NaN : Number(value)
  const validNum = Number.isFinite(numVal) ? numVal : undefined
  const [focused, setFocused] = React.useState(false)
  const [draft, setDraft] = React.useState<string>('')

  const formatDisplay = (n: number | undefined): string => {
    if (n === undefined) return ''
    if (showSign && n > 0) return `+${n}`
    return String(n)
  }

  const clampAndRound = (raw: number): number => {
    let next = raw
    if (typeof min === 'number' && next < min) next = min
    if (typeof max === 'number' && next > max) next = max
    // 消除浮点步长精度尾数（如 0.85 + 0.05 = 0.9000000000000001）
    const stepStr = String(step)
    const decimals = stepStr.includes('.') ? stepStr.split('.')[1].length : 0
    return decimals > 0 ? Number(next.toFixed(decimals)) : Math.round(next * 1e6) / 1e6
  }

  const nudge = (delta: number, multiplier = 1) => {
    if (disabled) return
    const base = validNum ?? (typeof min === 'number' ? min : 0)
    const next = clampAndRound(base + delta * step * multiplier)
    onValueChange(next)
    if (focused) setDraft(String(next))
  }

  const commitDraft = () => {
    const trimmed = draft.trim()
    if (trimmed === '' || trimmed === '-' || trimmed === '+' || trimmed === '.' || trimmed === '-.') {
      if (allowEmpty) {
        onEmpty?.()
        return
      }
      const fallback = typeof min === 'number' ? Math.max(0, min) : 0
      onValueChange(clampAndRound(fallback))
      return
    }
    const parsed = Number(trimmed)
    if (Number.isFinite(parsed)) {
      onValueChange(clampAndRound(parsed))
    }
  }

  const canDec = !disabled && (validNum === undefined || typeof min !== 'number' || validNum > min)
  const canInc = !disabled && (validNum === undefined || typeof max !== 'number' || validNum < max)
  const allowNegative = typeof min !== 'number' || min < 0
  const allowDecimal = step < 1 || !Number.isInteger(step)

  return (
    <div
      title={title}
      className={cn(
        'mp-number-input group flex w-full items-center overflow-hidden rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus-within:border-[var(--accent-primary)] focus-within:bg-[var(--bg-surface)] focus-within:ring-2 focus-within:ring-[var(--accent-primary)]/30 transition-colors duration-150',
        controls !== 'none' && 'min-w-[96px]',
        size === 'sm' ? 'h-8' : 'h-8.5',
        disabled && 'opacity-50 pointer-events-none',
        className,
      )}
    >
      {controls === 'stepper' && (
        <button
          type="button"
          tabIndex={-1}
          aria-label="减少"
          disabled={!canDec}
          onClick={() => nudge(-1)}
          className="mp-number-input-step h-full w-7 shrink-0 inline-flex items-center justify-center border-r border-[var(--mp-hairline)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] disabled:opacity-30 transition-colors cursor-pointer"
        >
          <Minus className="h-3 w-3" />
        </button>
      )}

      <input
        id={id}
        type="text"
        inputMode={allowDecimal ? 'decimal' : 'numeric'}
        autoComplete="off"
        disabled={disabled}
        aria-label={ariaLabel}
        placeholder={placeholder}
        value={focused ? draft : formatDisplay(validNum)}
        onFocus={e => {
          setFocused(true)
          setDraft(validNum !== undefined ? String(validNum) : '')
          const el = e.currentTarget
          requestAnimationFrame(() => el.select())
        }}
        onChange={e => {
          const raw = e.target.value.trim()
          const pattern = allowDecimal
            ? allowNegative
              ? /^[+-]?\d*\.?\d*$/
              : /^\+?\d*\.?\d*$/
            : allowNegative
              ? /^[+-]?\d*$/
              : /^\+?\d*$/
          if (!pattern.test(raw)) return
          setDraft(raw)
          if (raw === '') {
            if (allowEmpty) onEmpty?.()
            return
          }
          if (raw === '-' || raw === '+' || raw === '.' || raw === '-.') return
          const parsed = Number(raw)
          if (Number.isFinite(parsed)) onValueChange(parsed)
        }}
        onBlur={() => {
          setFocused(false)
          commitDraft()
        }}
        onKeyDown={e => {
          if (e.key === 'ArrowUp') {
            e.preventDefault()
            nudge(1, e.shiftKey ? 10 : 1)
          } else if (e.key === 'ArrowDown') {
            e.preventDefault()
            nudge(-1, e.shiftKey ? 10 : 1)
          } else if (e.key === 'Enter') {
            commitDraft()
          }
        }}
        className={cn(
          'min-w-0 flex-1 bg-transparent tabular-nums text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] outline-none',
          controls === 'stepper' ? 'px-2 text-center' : size === 'sm' ? 'px-1.5' : 'px-2.5',
          size === 'sm' ? 'text-xs' : 'text-[13px]',
          inputClassName,
        )}
      />

      {unit && (
        <span
          className={cn(
            'mp-text-ui text-[var(--fg-muted)] select-none shrink-0',
            controls === 'stacked' ? 'pr-1.5' : 'pr-2',
          )}
        >
          {unit}
        </span>
      )}

      {controls === 'stacked' && (
        <div className="mp-number-input-stack flex flex-row items-stretch h-full shrink-0 border-l border-[var(--mp-hairline)]">
          <button
            type="button"
            tabIndex={-1}
            aria-label="减少"
            disabled={!canDec}
            onMouseDown={e => e.preventDefault()}
            onClick={() => nudge(-1)}
            className="h-full w-[25px] min-w-[24px] shrink-0 inline-flex items-center justify-center border-r border-[var(--mp-hairline)] text-[var(--fg-muted)]/80 group-hover:text-[var(--fg-secondary)] hover:!text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] disabled:opacity-25 transition-colors cursor-pointer"
          >
            <Minus className="h-3 w-3 stroke-[2.2]" />
          </button>
          <button
            type="button"
            tabIndex={-1}
            aria-label="增加"
            disabled={!canInc}
            onMouseDown={e => e.preventDefault()}
            onClick={() => nudge(1)}
            className="h-full w-[25px] min-w-[24px] shrink-0 inline-flex items-center justify-center text-[var(--fg-muted)]/80 group-hover:text-[var(--fg-secondary)] hover:!text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] disabled:opacity-25 transition-colors cursor-pointer"
          >
            <Plus className="h-3 w-3 stroke-[2.2]" />
          </button>
        </div>
      )}

      {controls === 'stepper' && (
        <button
          type="button"
          tabIndex={-1}
          aria-label="增加"
          disabled={!canInc}
          onClick={() => nudge(1)}
          className="mp-number-input-step h-full w-7 shrink-0 inline-flex items-center justify-center border-l border-[var(--mp-hairline)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] disabled:opacity-30 transition-colors cursor-pointer"
        >
          <Plus className="h-3 w-3" />
        </button>
      )}
    </div>
  )
}
