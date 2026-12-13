import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { ChevronLeft, ChevronRight } from 'lucide-react'
import neoLogoPng from '@/assets/logos/neo-logo.png'
import { cn } from '../cn'

export const HEADER_TAB_SLOT_ID = 'mp-header-tab-slot'

export interface HeaderTabItem {
  value: string
  label: string
  icon?: React.ReactNode
  badge?: number | string
  disabled?: boolean
}

export interface HeaderTabProps {
  items: HeaderTabItem[]
  value: string
  onChange: (value: string) => void
  append?: React.ReactNode
  /** 强制原地内联渲染（不挂载到顶栏 Portal） */
  inline?: boolean
  className?: string
  /** 页面名称（如「系统设定」），与当前页签拼成页面语义标题 `<h1>`：「系统设定 · 系统」 */
  title?: string
  /** 页面已自行渲染可见 `<h1>` 时传 false，避免重复标题 */
  heading?: boolean
}

/**
 * 页面语义标题：默认仅供读屏与标题导航（sr-only），`visible` 时按页面主标题样式可见渲染。
 * 已使用 HeaderTab 的页面无需再放，HeaderTab 会自动输出。
 */
export function PageTitle({
  children,
  visible = false,
  className,
}: {
  children: React.ReactNode
  visible?: boolean
  className?: string
}) {
  return (
    <h1
      className={cn(
        visible ? 'text-[20px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] leading-7' : 'sr-only',
        className,
      )}
    >
      {children}
    </h1>
  )
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `HeaderTab.vue`：
 * 桌面端自动通过 Portal 挂载到吸顶导航栏第二行（`#mp-header-tab-slot`），
 * 左侧为凹槽分段条（高 30px 按钮、9px 凹槽、超长滚轮与左右箭头滚动），右侧为 `.tab-header-append` 页面操作槽。
 */
export function HeaderTab({
  items,
  value,
  onChange,
  append,
  inline = false,
  className,
  title,
  heading = true,
}: HeaderTabProps) {
  const [slotEl, setSlotEl] = useState<HTMLElement | null>(null)
  const scrollRef = useRef<HTMLDivElement | null>(null)
  const itemRefs = useRef<Record<string, HTMLButtonElement | null>>({})
  const mountedRef = useRef(false)
  const [canScrollLeft, setCanScrollLeft] = useState(false)
  const [canScrollRight, setCanScrollRight] = useState(false)
  const [indicator, setIndicator] = useState<{
    left: number
    width: number
    top: number
    height: number
    animate: boolean
  } | null>(null)

  const measureIndicator = useCallback(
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

  useLayoutEffect(() => {
    measureIndicator(mountedRef.current)
    mountedRef.current = true
  }, [measureIndicator, items.length, slotEl])

  const updateScrollArrows = useCallback(() => {
    const el = scrollRef.current
    if (!el) return
    setCanScrollLeft(el.scrollLeft > 4)
    setCanScrollRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 4)
  }, [])

  useEffect(() => {
    const el = scrollRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => {
      measureIndicator(false)
      updateScrollArrows()
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [measureIndicator, updateScrollArrows, slotEl])

  useEffect(() => {
    if (inline || typeof document === 'undefined') {
      setSlotEl(null)
      return
    }
    const el = document.getElementById(HEADER_TAB_SLOT_ID)
    setSlotEl(el)
    if (el) {
      el.dataset.hasTabs = 'true'
    }
    return () => {
      if (el) {
        delete el.dataset.hasTabs
      }
    }
  }, [inline])

  useEffect(() => {
    updateScrollArrows()
    window.addEventListener('resize', updateScrollArrows)
    return () => window.removeEventListener('resize', updateScrollArrows)
  }, [items.length, slotEl, updateScrollArrows])

  const scrollMaskImage =
    canScrollLeft && canScrollRight
      ? 'linear-gradient(to right, transparent 0%, black 24px, black calc(100% - 24px), transparent 100%)'
      : canScrollRight
        ? 'linear-gradient(to right, black 0%, black calc(100% - 28px), transparent 100%)'
        : canScrollLeft
          ? 'linear-gradient(to right, transparent 0%, black 28px, black 100%)'
          : undefined

  const scrollByDelta = (delta: number) => {
    scrollRef.current?.scrollBy({ left: delta, behavior: 'smooth' })
  }

  const content = (
    <div className={cn('flex flex-wrap sm:flex-nowrap items-center justify-between gap-x-2 gap-y-2 min-w-0 w-full', className)}>
      <div className="relative flex items-center min-w-0 max-sm:flex-initial sm:flex-1 max-w-full overflow-hidden">
        {canScrollLeft && (
          <button
            type="button"
            onClick={() => scrollByDelta(-180)}
            aria-label="向左滚动标签"
            className="mp-touch-target mr-1.5 h-7 w-7 shrink-0 rounded-md flex items-center justify-center bg-[var(--bg-surface)] border border-[var(--border-hairline)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer relative z-10"
          >
            <ChevronLeft className="h-3.5 w-3.5" />
          </button>
        )}
        <div
          ref={scrollRef}
          onScroll={updateScrollArrows}
          onWheel={e => {
            const el = scrollRef.current
            if (!el || el.scrollWidth <= el.clientWidth + 2) return
            if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
              e.preventDefault()
              el.scrollLeft += e.deltaY
            }
          }}
          onKeyDown={e => {
            const enabled = items.filter(it => !it.disabled)
            if (enabled.length <= 1) return
            const idx = enabled.findIndex(it => it.value === value)
            if (e.key === 'ArrowRight') {
              e.preventDefault()
              onChange(enabled[(idx + 1) % enabled.length].value)
            } else if (e.key === 'ArrowLeft') {
              e.preventDefault()
              onChange(enabled[(idx - 1 + enabled.length) % enabled.length].value)
            } else if (e.key === 'Home') {
              e.preventDefault()
              onChange(enabled[0].value)
            } else if (e.key === 'End') {
              e.preventDefault()
              onChange(enabled[enabled.length - 1].value)
            }
          }}
          role="tablist"
          style={
            scrollMaskImage
              ? {
                  maskImage: scrollMaskImage,
                  WebkitMaskImage: scrollMaskImage,
                }
              : undefined
          }
          className="mp-tab-groove mp-no-scrollbar relative inline-flex items-center gap-0.5 overflow-x-auto min-w-0 max-w-full"
        >
          {indicator && (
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
          {items.map(item => {
            const active = item.value === value
            return (
              <button
                key={item.value}
                ref={el => {
                  itemRefs.current[item.value] = el
                }}
                type="button"
                role="tab"
                aria-selected={active}
                disabled={item.disabled}
                onClick={() => onChange(item.value)}
                className={cn(
                  'mp-touch-target relative z-[1] h-[30px] px-2 sm:px-[11px] rounded-[6px] inline-flex items-center gap-1 sm:gap-1.5 text-[12.5px] sm:text-[13px] whitespace-nowrap shrink-0 transition-colors duration-150 cursor-pointer border',
                  active
                    ? indicator
                      ? 'bg-transparent text-[var(--fg-primary)] font-semibold border-transparent'
                      : 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'bg-transparent text-[var(--fg-secondary)] font-medium border-transparent hover:text-[var(--fg-primary)]',
                  item.disabled && 'opacity-45 pointer-events-none',
                )}
              >
                {item.icon && (
                  <span
                    className={cn(
                      'shrink-0 flex items-center [&>svg]:h-4 [&>svg]:w-4 transition-colors duration-150',
                      active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)]',
                    )}
                  >
                    {item.icon}
                  </span>
                )}
                <span>{item.label}</span>
                {item.badge !== undefined && item.badge !== '' && (
                  <span
                    className={cn(
                      'ml-0.5 px-1.5 h-[18px] rounded-[5px] mp-text-ui font-medium tabular-nums inline-flex items-center justify-center transition-colors duration-150',
                      active
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                    )}
                  >
                    {item.badge}
                  </span>
                )}
              </button>
            )
          })}
        </div>
        {canScrollRight && (
          <button
            type="button"
            onClick={() => scrollByDelta(180)}
            aria-label="向右滚动标签"
            className="mp-touch-target ml-1.5 h-7 w-7 shrink-0 rounded-md flex items-center justify-center bg-[var(--bg-surface)] border border-[var(--border-hairline)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer relative z-10"
          >
            <ChevronRight className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      {append && (
        <div className="flex items-center gap-1.5 min-w-0 max-w-full sm:shrink-0 ml-auto max-sm:w-full max-sm:flex-wrap max-sm:justify-end">
          {append}
        </div>
      )}
    </div>
  )

  const activeLabel = items.find(it => it.value === value)?.label
  const headingText = [title, activeLabel].filter(Boolean).join(' · ')
  // 标题留在页面内容流中（不随页签条进入顶栏 Portal），保证 <main> 内首个地标即为页面 h1
  const headingEl = heading && headingText ? <PageTitle>{headingText}</PageTitle> : null

  if (slotEl) {
    return (
      <>
        {headingEl}
        {createPortal(content, slotEl)}
      </>
    )
  }

  return (
    <>
      {headingEl}
      <div className="mb-4">{content}</div>
    </>
  )
}

/**
 * 1:1 复刻旧版 `ProgressiveCardGrid` 自适应列宽网格原语。
 */
export function ProgressiveGrid({
  minItemWidth = 240,
  gap = 16,
  className,
  style,
  children,
}: {
  minItemWidth?: number
  gap?: number
  className?: string
  style?: React.CSSProperties
  children: React.ReactNode
}) {
  return (
    <div
      className={cn('grid', className)}
      style={{
        gridTemplateColumns: `repeat(auto-fill, minmax(min(100%, ${minItemWidth}px), 1fr))`,
        gap: `${gap}px`,
        ...style,
      }}
    >
      {children}
    </div>
  )
}

/**
 * MoviePilot Neo 品牌标志（基于用户原创 M + neo 几何构型，经 Banana 精修玻璃流光紫靛透明版）。
 */
export function NeoLogoMark({ className = 'h-7 w-7' }: { className?: string }) {
  return (
    <img
      src={neoLogoPng}
      alt="MoviePilot Neo"
      draggable={false}
      className={cn('inline-block shrink-0 object-contain select-none', className)}
    />
  )
}
