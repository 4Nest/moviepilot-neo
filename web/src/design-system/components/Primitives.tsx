import React from 'react'
import { Slot } from '@radix-ui/react-slot'
import { AlertCircle, AlertTriangle, CheckCircle2, Info, Loader2, Search, X } from 'lucide-react'
import { cn } from '../cn'

export interface ButtonProps extends React.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: 'primary' | 'tonal' | 'secondary' | 'outline' | 'ghost' | 'danger'
  size?: 'xs' | 'sm' | 'md' | 'lg' | 'icon' | 'icon-sm' | 'icon-xs'
  loading?: boolean
  asChild?: boolean
}

const NON_ICON_COMPONENT_NAMES = new Set(['Badge', 'StatusDot', 'Switch', 'Checkbox', 'Input', 'Skeleton'])

function getComponentDisplayName(type: unknown): string {
  if (typeof type === 'function') {
    return (type as { displayName?: string; name?: string }).displayName || type.name || ''
  }
  if (typeof type === 'object' && type !== null) {
    const obj = type as { displayName?: string; render?: { displayName?: string; name?: string } }
    return obj.displayName || obj.render?.displayName || obj.render?.name || ''
  }
  return ''
}

/**
 * 判断 React 元素是否为图标节点（原生 svg 或 lucide-react 等无子节点的图标组件），
 * 排除设计系统非图标原语以免误删状态指示器。
 */
function isIconElement(node: React.ReactNode): node is React.ReactElement<{ className?: string; children?: React.ReactNode }> {
  if (!React.isValidElement(node)) return false
  const elemType = node.type
  if (elemType === React.Fragment) return false
  if (elemType === 'svg') return true
  if (typeof elemType === 'string') return false
  const props = node.props as { children?: React.ReactNode } | null
  const hasChildren = props?.children !== undefined && props?.children !== null
  if (hasChildren) return false
  const displayName = getComponentDisplayName(elemType)
  if (displayName && NON_ICON_COMPONENT_NAMES.has(displayName)) return false
  return typeof elemType === 'object' || typeof elemType === 'function'
}

/**
 * 递归检查按钮子节点中是否包含非空白文案（展开 Fragment 与行内容器），
 * 用于兜底识别未显式传入 size="icon*" 的纯图标按钮。
 */
function hasMeaningfulText(node: React.ReactNode): boolean {
  for (const child of React.Children.toArray(node)) {
    if (typeof child === 'string') {
      if (child.trim().length > 0) return true
    } else if (typeof child === 'number') {
      return true
    } else if (React.isValidElement(child)) {
      if (isIconElement(child)) continue
      const props = child.props as { children?: React.ReactNode } | null
      if (props?.children !== undefined && props?.children !== null && hasMeaningfulText(props.children)) {
        return true
      }
    }
  }
  return false
}

/**
 * 在 loading 状态下递归查找首个图标节点（支持直接子节点、Fragment、以及单层行内 span 包裹）
 * 并原地替换为同尺寸旋转 Loader2；若子节点已含旋转图标则复用避免重复渲染。
 */
function replaceFirstIconWithSpinner(
  node: React.ReactNode,
  state: { replaced: boolean },
  depth = 0,
): React.ReactNode {
  return React.Children.map(node, child => {
    if (state.replaced) return child
    if (!React.isValidElement(child)) return child

    if (isIconElement(child)) {
      state.replaced = true
      const origClass = typeof child.props.className === 'string' ? child.props.className : undefined
      // 若调用方已渲染带 animate-spin 的旋转图标则直接保留，不叠加第二个转圈
      if (origClass && /\banimate-spin\b/.test(origClass)) {
        return child
      }
      return <Loader2 className={cn('h-3.5 w-3.5', origClass, 'animate-spin shrink-0')} />
    }

    const elemType = child.type
    const props = child.props as { children?: React.ReactNode } | null
    if (props?.children !== undefined && props?.children !== null) {
      if (elemType === React.Fragment) {
        const nextChildren = replaceFirstIconWithSpinner(props.children, state, depth)
        return state.replaced ? <React.Fragment>{nextChildren}</React.Fragment> : child
      }
      if (elemType === 'span' && depth < 2) {
        const nextChildren = replaceFirstIconWithSpinner(props.children, state, depth + 1)
        return state.replaced ? React.cloneElement(child, undefined, nextChildren) : child
      }
    }

    return child
  })
}

export const Button = React.forwardRef<HTMLButtonElement, ButtonProps>(
  (
    {
      className,
      variant = 'secondary',
      size = 'md',
      loading = false,
      disabled,
      asChild = false,
      children,
      type = 'button',
      ...props
    },
    ref,
  ) => {
    const classes = cn(
      'inline-flex items-center justify-center gap-1.5 rounded-lg font-medium whitespace-nowrap transition-[background-color,border-color,color,box-shadow,transform] duration-150 active:scale-[0.98] select-none cursor-pointer disabled:pointer-events-none disabled:bg-[var(--bg-disabled)] disabled:text-[var(--fg-disabled)] disabled:border-transparent disabled:shadow-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)]',
      {
        'bg-[var(--accent-primary)] text-[var(--accent-fg)] hover:bg-[var(--accent-hover)] border border-transparent [box-shadow:var(--primary-btn-shadow)] hover:[box-shadow:var(--primary-btn-hover-shadow)]':
          variant === 'primary',
        'bg-[var(--accent-soft)] text-[var(--accent-text)] hover:bg-[var(--accent-primary)]/22 border border-transparent':
          variant === 'tonal',
        'bg-[var(--tile-bg)] text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] border border-transparent':
          variant === 'secondary',
        'bg-transparent text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] border border-[var(--border-strong)]':
          variant === 'outline',
        'bg-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] border border-transparent':
          variant === 'ghost',
        'bg-[var(--status-err-soft)] text-[var(--status-err)] hover:bg-[var(--status-err-solid)] hover:text-white border border-transparent':
          variant === 'danger',
      },
      {
        'h-6.5 px-2 text-xs rounded-md': size === 'xs',
        'h-8 px-2.5 text-xs': size === 'sm',
        'h-8.5 px-3 text-[13px]': size === 'md',
        'h-10 px-4 text-sm': size === 'lg',
        'mp-touch-target h-8 w-8 p-0': size === 'icon',
        'mp-touch-target h-7 w-7 p-0 rounded-md': size === 'icon-sm',
        'mp-touch-target h-6 w-6 p-0 rounded-md': size === 'icon-xs',
      },
      className,
    )
    if (asChild) {
      return (
        <Slot ref={ref} className={classes} {...props}>
          {children}
        </Slot>
      )
    }
    const isIconOnly =
      size === 'icon' || size === 'icon-sm' || size === 'icon-xs' || !hasMeaningfulText(children)
    let showLeadingSpinner = false
    let content: React.ReactNode = children
    if (loading) {
      if (isIconOnly) {
        // 纯图标按钮在 loading 时仅渲染单个居中 Loader2，杜绝固定小方块内双图标挤压变形
        showLeadingSpinner = true
        content = null
      } else {
        // 带文案按钮优先原地替换首个图标（含 Fragment 与行内 span 包裹），无图标时再前置 Loader2
        const replaceState = { replaced: false }
        content = replaceFirstIconWithSpinner(children, replaceState)
        showLeadingSpinner = !replaceState.replaced
      }
    }
    return (
      <button ref={ref} type={type} disabled={disabled || loading} className={classes} {...props}>
        {showLeadingSpinner && <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />}
        {content}
      </button>
    )
  },
)
Button.displayName = 'Button'

export const Input = React.forwardRef<HTMLInputElement, React.InputHTMLAttributes<HTMLInputElement>>(
  ({ className, ...props }, ref) => (
    <input
      ref={ref}
      className={cn(
        'h-8.5 w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 text-[13px] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:bg-[var(--bg-surface)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/30 transition-[background-color,border-color,box-shadow] duration-150 disabled:opacity-50',
        className,
      )}
      {...props}
    />
  ),
)
Input.displayName = 'Input'

export interface SearchInputProps extends Omit<React.InputHTMLAttributes<HTMLInputElement>, 'value' | 'onChange' | 'size'> {
  value: string
  onValueChange: (val: string) => void
  onClear?: () => void
  size?: 'sm' | 'md'
}

/**
 * 对应 DESIGN.md `.mp-search-field`：常态无生硬描边凹槽搜索框，内置放大镜、一键清空与 Esc 清空。
 */
export const SearchInput = React.forwardRef<HTMLInputElement, SearchInputProps>(
  ({ value, onValueChange, onClear, size = 'md', className, onKeyDown, ...props }, ref) => {
    const handleClear = () => {
      onValueChange('')
      onClear?.()
    }
    return (
      <div className={cn('relative flex items-center', className)}>
        <Search className="pointer-events-none absolute left-2.5 h-3.5 w-3.5 text-[var(--fg-muted)]" />
        <input
          ref={ref}
          type="text"
          value={value}
          onChange={e => onValueChange(e.target.value)}
          onKeyDown={e => {
            if (e.key === 'Escape' && value) {
              e.stopPropagation()
              handleClear()
            }
            onKeyDown?.(e)
          }}
          className={cn(
            'w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] pl-8 text-[13px] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:bg-[var(--bg-surface)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/30 transition-[background-color,border-color,box-shadow] duration-150',
            value ? 'pr-8' : 'pr-2.5',
            size === 'sm' ? 'h-8 text-xs' : 'h-8.5',
          )}
          {...props}
        />
        {value && (
          <button
            type="button"
            aria-label="清空搜索"
            onClick={handleClear}
            className="mp-touch-target absolute right-1 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
          >
            <X className="h-3 w-3" />
          </button>
        )}
      </div>
    )
  },
)
SearchInput.displayName = 'SearchInput'

export const Textarea = React.forwardRef<HTMLTextAreaElement, React.TextareaHTMLAttributes<HTMLTextAreaElement>>(
  ({ className, ...props }, ref) => (
    <textarea
      ref={ref}
      className={cn(
        'w-full resize-y rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 py-2 text-[13px] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:bg-[var(--bg-surface)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/30 transition-[background-color,border-color,box-shadow] duration-150 disabled:opacity-50',
        className,
      )}
      {...props}
    />
  ),
)
Textarea.displayName = 'Textarea'

export function Label({ className, ...props }: React.LabelHTMLAttributes<HTMLLabelElement>) {
  return <label className={cn('block text-xs font-medium text-[var(--fg-secondary)] mb-1.5', className)} {...props} />
}

export interface BadgeProps extends React.HTMLAttributes<HTMLSpanElement> {
  tone?: 'neutral' | 'accent' | 'info' | 'violet' | 'ok' | 'warn' | 'err'
}

export function Badge({ className, tone = 'neutral', ...props }: BadgeProps) {
  return (
    <span
      className={cn(
        'inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 mp-text-ui font-medium tabular-nums',
        {
          'bg-[var(--tile-bg)] text-[var(--fg-secondary)]': tone === 'neutral',
          'bg-[var(--accent-soft)] text-[var(--accent-text)]': tone === 'accent',
          'bg-[var(--status-info-soft)] text-[var(--status-info)]': tone === 'info',
          'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]': tone === 'violet',
          'bg-[var(--status-ok-soft)] text-[var(--status-ok)]': tone === 'ok',
          'bg-[var(--status-warn-soft)] text-[var(--status-warn)]': tone === 'warn',
          'bg-[var(--status-err-soft)] text-[var(--status-err)]': tone === 'err',
        },
        className,
      )}
      {...props}
    />
  )
}

export interface InlineNoteProps extends React.HTMLAttributes<HTMLDivElement> {
  tone?: 'info' | 'ok' | 'warn' | 'err' | 'neutral'
  icon?: React.ReactNode
}

/**
 * 对应 DESIGN.md `.mp-inline-note`：无硬框柔和淡底内联提示条，替代卡片与弹窗内的实线框 Alert。
 */
export function InlineNote({ tone = 'info', icon, className, children, ...props }: InlineNoteProps) {
  const defaultIcon = {
    info: <Info className="h-3.5 w-3.5 shrink-0 mt-0.5" />,
    ok: <CheckCircle2 className="h-3.5 w-3.5 shrink-0 mt-0.5" />,
    warn: <AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />,
    err: <AlertCircle className="h-3.5 w-3.5 shrink-0 mt-0.5" />,
    neutral: <Info className="h-3.5 w-3.5 shrink-0 mt-0.5" />,
  }[tone]
  return (
    <div
      className={cn(
        'flex items-start gap-2 rounded-[9px] px-3 py-2 text-xs leading-5',
        {
          'bg-[var(--status-info-soft)] text-[var(--status-info)]': tone === 'info',
          'bg-[var(--status-ok-soft)] text-[var(--status-ok)]': tone === 'ok',
          'bg-[var(--status-warn-soft)] text-[var(--status-warn)]': tone === 'warn',
          'bg-[var(--status-err-soft)] text-[var(--status-err)]': tone === 'err',
          'bg-[var(--surface-recessed)] text-[var(--fg-secondary)]': tone === 'neutral',
        },
        className,
      )}
      {...props}
    >
      {icon ?? defaultIcon}
      <div className="min-w-0 flex-1">{children}</div>
    </div>
  )
}

export interface StatusDotProps {
  status: 'ok' | 'warn' | 'err' | 'accent' | 'idle'
  pulse?: boolean
  label?: string
  className?: string
}

export function StatusDot({ status, pulse = false, label, className }: StatusDotProps) {
  const colorClass = {
    ok: 'bg-[var(--status-ok)]',
    warn: 'bg-[var(--status-warn)]',
    err: 'bg-[var(--status-err)]',
    accent: 'bg-[var(--accent-primary)]',
    idle: 'bg-[var(--fg-muted)]',
  }[status]
  return (
    <span className={cn('inline-flex items-center gap-1.5', className)}>
      <span className={cn('inline-block h-1.5 w-1.5 rounded-full shrink-0', colorClass, pulse && 'mp-dot-pulse')} />
      {label && <span className="text-xs text-[var(--fg-secondary)]">{label}</span>}
    </span>
  )
}

export interface SurfaceProps extends React.HTMLAttributes<HTMLDivElement> {
  padding?: 'none' | 'sm' | 'md' | 'lg'
  interactive?: boolean
  recessed?: boolean
}

export function Surface({ className, padding = 'md', interactive = false, recessed = false, ...props }: SurfaceProps) {
  return (
    <div
      className={cn(
        recessed
          ? 'rounded-[10px] bg-[var(--surface-recessed)] border border-transparent'
          : 'rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)]',
        !recessed && interactive && 'mp-card-interactive',
        recessed && interactive && 'transition-colors duration-150 hover:bg-[var(--tile-hover-bg)]',
        {
          'p-0': padding === 'none',
          'p-3.5': padding === 'sm',
          'p-4 sm:p-5': padding === 'md',
          'p-5 sm:p-6': padding === 'lg',
        },
        className,
      )}
      {...props}
    />
  )
}

export interface WellProps extends React.HTMLAttributes<HTMLDivElement> {
  padding?: 'none' | 'xs' | 'sm' | 'md' | 'lg'
  interactive?: boolean
  selected?: boolean
}

/**
 * L2/L3 无框凹槽分区原语：用柔和浅底色阶替代内嵌实线框，彻底消除卡片套娃。
 */
export function Well({ className, padding = 'sm', interactive = false, selected = false, ...props }: WellProps) {
  return (
    <div
      className={cn(
        interactive ? 'mp-tile' : 'mp-well',
        selected && 'is-selected',
        {
          'p-0': padding === 'none',
          'p-2.5': padding === 'xs',
          'p-3': padding === 'sm',
          'p-4': padding === 'md',
          'p-5': padding === 'lg',
        },
        className,
      )}
      {...props}
    />
  )
}

export interface PageHeaderProps {
  title: string
  description?: string
  actions?: React.ReactNode
  meta?: React.ReactNode
  className?: string
}

export function PageHeader({ title, description, actions, meta, className }: PageHeaderProps) {
  return (
    <div className={cn('flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between', className)}>
      <div className="min-w-0">
        <div className="flex items-center gap-2.5 flex-wrap">
          <h1 className="text-[20px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] leading-7">{title}</h1>
          {meta}
        </div>
        {description && <p className="mt-0.5 text-xs text-[var(--fg-muted)] leading-5 truncate">{description}</p>}
      </div>
      {actions && <div className="flex items-center gap-2 shrink-0 flex-wrap">{actions}</div>}
    </div>
  )
}

export function SectionHeader({
  title,
  description,
  actions,
  className,
}: {
  title: string
  description?: string
  actions?: React.ReactNode
  className?: string
}) {
  return (
    <div className={cn('flex items-center justify-between gap-3', className)}>
      <div className="min-w-0">
        <h2 className="text-[13.5px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5">{title}</h2>
        {description && <p className="mt-0.5 text-xs text-[var(--fg-muted)] truncate">{description}</p>}
      </div>
      {actions && <div className="flex items-center gap-2 shrink-0">{actions}</div>}
    </div>
  )
}

export function EmptyState({
  icon,
  title,
  description,
  action,
  className,
}: {
  icon?: React.ReactNode
  title: string
  description?: string
  action?: React.ReactNode
  className?: string
}) {
  return (
    <div className={cn('flex flex-col items-center justify-center text-center py-10 px-4', className)}>
      {icon && <div className="mb-2.5 text-[var(--fg-muted)] opacity-80">{icon}</div>}
      <p className="text-[13px] font-medium text-[var(--fg-primary)]">{title}</p>
      {description && <p className="mt-1 text-xs text-[var(--fg-muted)] max-w-md leading-5">{description}</p>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  )
}

export function Skeleton({ className }: { className?: string }) {
  return <div className={cn('animate-pulse rounded-lg bg-[var(--tile-bg)]', className)} />
}

export function CodeBlock({ children, className }: { children: React.ReactNode; className?: string }) {
  return (
    <pre
      className={cn(
        'font-mono text-xs leading-5 bg-[var(--field-bg)] text-[var(--fg-secondary)] rounded-[10px] p-3 overflow-x-auto',
        className,
      )}
    >
      {children}
    </pre>
  )
}

export function ProgressBar({
  value,
  tone = 'accent',
  className,
}: {
  value: number
  tone?: 'accent' | 'ok' | 'warn' | 'err'
  className?: string
}) {
  const clamped = Math.max(0, Math.min(100, Number.isFinite(value) ? value : 0))
  const barColor = {
    accent: 'bg-[var(--accent-primary)]',
    ok: 'bg-[var(--status-ok)]',
    warn: 'bg-[var(--status-warn)]',
    err: 'bg-[var(--status-err)]',
  }[tone]
  return (
    <div className={cn('h-1.5 w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden', className)}>
      <div
        className={cn('h-full rounded-full transition-[width] duration-300 ease-[cubic-bezier(0.2,0,0,1)]', barColor)}
        style={{ width: `${clamped}%` }}
      />
    </div>
  )
}

/**
 * 零布局抖动平滑垂直折叠/展开原语（基于 CSS Grid 0fr -> 1fr）。
 */
export function Collapsible({
  open,
  className,
  innerClassName,
  children,
}: {
  open: boolean
  className?: string
  innerClassName?: string
  children: React.ReactNode
}) {
  return (
    <div className={cn('mp-collapsible', className)} data-open={open ? 'true' : 'false'} aria-hidden={!open}>
      <div className={cn('mp-collapsible-inner', innerClassName)}>{children}</div>
    </div>
  )
}
