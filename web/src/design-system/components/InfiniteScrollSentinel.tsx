import { useCallback, useEffect, useRef, useState } from 'react'
import { Loader2 } from 'lucide-react'
import { Button } from './Primitives'
import { cn } from '../cn'

export interface InfiniteScrollSentinelProps {
  hasMore: boolean
  isLoadingMore: boolean
  onLoadMore: () => void
  loadedCount: number
  nextPageNumber?: number
  /** 提前预加载距离，默认 420px，确保滚到底前无感续载 */
  rootMargin?: string
  className?: string
}

/**
 * 工业级自动无限滚动哨兵：
 * - 使用 callback ref 规避条件渲染首帧 ref 为 null 导致的观察者失效；
 * - 加载完一页后若哨兵仍在可视区域（如 2K/4K 大屏首屏未撑满），自动续载下一页；
 * - 内置短时防抖与异常兜底手动按钮，避免重复并发或卡死。
 */
export function InfiniteScrollSentinel({
  hasMore,
  isLoadingMore,
  onLoadMore,
  loadedCount,
  nextPageNumber,
  rootMargin = '420px 0px',
  className,
}: InfiniteScrollSentinelProps) {
  const [sentinelEl, setSentinelEl] = useState<HTMLDivElement | null>(null)
  const onLoadMoreRef = useRef(onLoadMore)
  onLoadMoreRef.current = onLoadMore

  const triggerRef = useRef(false)

  const setRef = useCallback((node: HTMLDivElement | null) => {
    setSentinelEl(node)
  }, [])

  // 当本轮拉取结束时重置锁，允许下一次进入视口触发
  useEffect(() => {
    if (!isLoadingMore) {
      triggerRef.current = false
    }
  }, [isLoadingMore, loadedCount])

  useEffect(() => {
    if (!sentinelEl || !hasMore || isLoadingMore) return
    if (typeof window === 'undefined' || typeof window.IntersectionObserver !== 'function') return

    const fireOnce = () => {
      if (triggerRef.current) return
      triggerRef.current = true
      onLoadMoreRef.current()
    }

    const observer = new window.IntersectionObserver(
      entries => {
        if (entries.some(e => e.isIntersecting)) {
          fireOnce()
        }
      },
      { root: null, rootMargin, threshold: 0 },
    )
    observer.observe(sentinelEl)

    // 兜底检查：若哨兵当前已经在视口预加载区内（例如刚加载完第 1 页但大屏未撑满），主动续载一帧
    const rafId = window.requestAnimationFrame(() => {
      if (!sentinelEl) return
      const rect = sentinelEl.getBoundingClientRect()
      if (rect.height > 0 && rect.top <= window.innerHeight + 360) {
        fireOnce()
      }
    })

    return () => {
      window.cancelAnimationFrame(rafId)
      observer.disconnect()
    }
  }, [sentinelEl, hasMore, isLoadingMore, loadedCount, rootMargin])

  return (
    <div
      ref={setRef}
      className={cn('flex items-center justify-center gap-3 pt-4 pb-2 min-h-[44px]', className)}
    >
      {isLoadingMore ? (
        <div className="inline-flex items-center gap-2 text-xs text-[var(--fg-muted)]">
          <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--accent-primary)]" />
          <span>正在加载更多内容…</span>
        </div>
      ) : hasMore ? (
        <Button variant="ghost" size="sm" onClick={onLoadMore}>
          {nextPageNumber ? `加载更多（第 ${nextPageNumber} 页）` : '加载更多'}
        </Button>
      ) : loadedCount > 0 ? (
        <div className="flex items-center gap-3 w-full max-w-xs">
          <span className="h-px flex-1 bg-[var(--mp-hairline)]" />
          <span className="text-[11.5px] text-[var(--fg-muted)] tabular-nums shrink-0">
            已展示全部 {loadedCount} 项
          </span>
          <span className="h-px flex-1 bg-[var(--mp-hairline)]" />
        </div>
      ) : null}
    </div>
  )
}
