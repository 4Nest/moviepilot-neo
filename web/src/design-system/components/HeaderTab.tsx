import React, { useEffect, useRef, useState } from 'react'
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
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `HeaderTab.vue`：
 * 桌面端自动通过 Portal 挂载到吸顶导航栏第二行（`#mp-header-tab-slot`），
 * 左侧为凹槽分段条（高 30px 按钮、9px 凹槽、超长滚轮与左右箭头滚动），右侧为 `.tab-header-append` 页面操作槽。
 */
export function HeaderTab({ items, value, onChange, append, inline = false, className }: HeaderTabProps) {
  const [slotEl, setSlotEl] = useState<HTMLElement | null>(null)
  const scrollRef = useRef<HTMLDivElement | null>(null)
  const [canScrollLeft, setCanScrollLeft] = useState(false)
  const [canScrollRight, setCanScrollRight] = useState(false)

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

  const updateScrollArrows = () => {
    const el = scrollRef.current
    if (!el) return
    setCanScrollLeft(el.scrollLeft > 4)
    setCanScrollRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 4)
  }

  useEffect(() => {
    updateScrollArrows()
    window.addEventListener('resize', updateScrollArrows)
    return () => window.removeEventListener('resize', updateScrollArrows)
  }, [items.length, slotEl])

  const scrollByDelta = (delta: number) => {
    scrollRef.current?.scrollBy({ left: delta, behavior: 'smooth' })
  }

  const content = (
    <div className={cn('flex items-center justify-between gap-2.5 min-w-0 w-full', className)}>
      <div className="relative flex items-center min-w-0 flex-1 max-w-full">
        {canScrollLeft && (
          <button
            type="button"
            onClick={() => scrollByDelta(-180)}
            aria-label="向左滚动标签"
            className="mr-1 h-7 w-7 shrink-0 rounded-md flex items-center justify-center bg-[var(--bg-surface)] border border-[var(--border-hairline)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer"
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
          className="mp-tab-groove mp-no-scrollbar inline-flex items-center gap-0.5 overflow-x-auto max-w-full"
        >
          {items.map(item => {
            const active = item.value === value
            return (
              <button
                key={item.value}
                type="button"
                role="tab"
                aria-selected={active}
                disabled={item.disabled}
                onClick={() => onChange(item.value)}
                className={cn(
                  'h-[30px] px-[11px] rounded-[6px] inline-flex items-center gap-1.5 text-[13px] whitespace-nowrap shrink-0 transition-all duration-150 cursor-pointer border',
                  active
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'bg-transparent text-[var(--fg-secondary)] font-medium border-transparent hover:text-[var(--fg-primary)]',
                  item.disabled && 'opacity-45 pointer-events-none',
                )}
              >
                {item.icon && (
                  <span className={cn('shrink-0 flex items-center [&>svg]:h-4 [&>svg]:w-4', active ? 'text-[var(--accent-primary)]' : 'text-[var(--fg-muted)]')}>
                    {item.icon}
                  </span>
                )}
                <span>{item.label}</span>
                {item.badge !== undefined && item.badge !== '' && (
                  <span
                    className={cn(
                      'ml-0.5 px-1.5 h-[18px] rounded-[5px] text-[11px] font-medium tabular-nums inline-flex items-center justify-center',
                      active
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)]'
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
            className="ml-1 h-7 w-7 shrink-0 rounded-md flex items-center justify-center bg-[var(--bg-surface)] border border-[var(--border-hairline)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer"
          >
            <ChevronRight className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      {append && <div className="flex items-center gap-1.5 shrink-0">{append}</div>}
    </div>
  )

  if (slotEl) {
    return createPortal(content, slotEl)
  }

  return <div className="mb-4">{content}</div>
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
