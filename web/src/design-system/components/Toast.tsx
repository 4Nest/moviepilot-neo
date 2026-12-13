import { useCallback, useEffect, useRef, useState } from 'react'
import { create } from 'zustand'
import { AlertTriangle, CheckCircle2, Info, X, XCircle } from 'lucide-react'
import { cn } from '../cn'

export type ToastTone = 'ok' | 'warn' | 'err' | 'accent'

export interface ToastItem {
  id: string
  title: string
  description?: string
  tone: ToastTone
  duration?: number
}

interface ToastState {
  items: ToastItem[]
  push: (item: Omit<ToastItem, 'id'>) => void
  dismiss: (id: string) => void
}

const DEFAULT_TOAST_DURATION = 2600
const EXIT_ANIMATION_MS = 180

export const useToastStore = create<ToastState>(set => ({
  items: [],
  push: item => {
    const id = `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`
    set(state => {
      // 同类文案连续触发时原地刷新计时，杜绝连续点击在屏幕上堆叠遮挡
      const deduped = state.items.filter(
        t => !(t.tone === item.tone && t.title === item.title && (t.description || '') === (item.description || '')),
      )
      return { items: [...deduped.slice(-2), { ...item, id }] }
    })
  },
  dismiss: id => set(state => ({ items: state.items.filter(t => t.id !== id) })),
}))

export const toast = {
  success: (title: string, description?: string) =>
    useToastStore.getState().push({ title, description, tone: 'ok', duration: 2400 }),
  info: (title: string, description?: string) =>
    useToastStore.getState().push({ title, description, tone: 'accent', duration: 2600 }),
  warning: (title: string, description?: string) =>
    useToastStore.getState().push({ title, description, tone: 'warn', duration: 3600 }),
  error: (title: string, description?: string) =>
    useToastStore.getState().push({ title, description, tone: 'err', duration: 5000 }),
}

const TONE_META: Record<
  ToastTone,
  {
    Icon: typeof CheckCircle2
    iconClass: string
    barClass: string
  }
> = {
  ok: {
    Icon: CheckCircle2,
    iconClass: 'text-[var(--status-ok)]',
    barClass: 'bg-[var(--status-ok)]/70',
  },
  warn: {
    Icon: AlertTriangle,
    iconClass: 'text-[var(--status-warn)]',
    barClass: 'bg-[var(--status-warn)]/75',
  },
  err: {
    Icon: XCircle,
    iconClass: 'text-[var(--status-err)]',
    barClass: 'bg-[var(--status-err)]/80',
  },
  accent: {
    Icon: Info,
    iconClass: 'text-[var(--accent-primary)]',
    barClass: 'bg-[var(--accent-primary)]/75',
  },
}

function ToastCard({ item, onDismiss }: { item: ToastItem; onDismiss: (id: string) => void }) {
  const duration = item.duration ?? DEFAULT_TOAST_DURATION
  const [leaving, setLeaving] = useState(false)
  const leavingRef = useRef(false)
  const pausedRef = useRef(false)
  const remainingRef = useRef(duration)
  const startedAtRef = useRef(Date.now())
  const timerRef = useRef<number | null>(null)
  const exitTimerRef = useRef<number | null>(null)

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current)
      timerRef.current = null
    }
  }, [])

  const triggerExit = useCallback(() => {
    if (leavingRef.current) return
    leavingRef.current = true
    clearTimer()
    setLeaving(true)
    exitTimerRef.current = window.setTimeout(() => {
      onDismiss(item.id)
    }, EXIT_ANIMATION_MS)
  }, [clearTimer, item.id, onDismiss])

  const startTimer = useCallback(() => {
    if (leavingRef.current) return
    clearTimer()
    startedAtRef.current = Date.now()
    timerRef.current = window.setTimeout(() => {
      if (!pausedRef.current) triggerExit()
    }, Math.max(400, remainingRef.current))
  }, [clearTimer, triggerExit])

  useEffect(() => {
    startTimer()
    return () => {
      clearTimer()
      if (exitTimerRef.current !== null) {
        window.clearTimeout(exitTimerRef.current)
      }
    }
  }, [clearTimer, startTimer])

  const { Icon, iconClass, barClass } = TONE_META[item.tone] || TONE_META.accent
  const hasDesc = Boolean(item.description)

  return (
    <div
      role="status"
      data-toast-state={leaving ? 'leaving' : 'open'}
      style={{ '--mp-toast-duration': `${duration}ms` } as React.CSSProperties}
      onMouseEnter={() => {
        if (leavingRef.current) return
        pausedRef.current = true
        remainingRef.current = Math.max(600, remainingRef.current - (Date.now() - startedAtRef.current))
        clearTimer()
      }}
      onMouseLeave={() => {
        if (leavingRef.current) return
        pausedRef.current = false
        startTimer()
      }}
      className={cn(
        'mp-toast-card pointer-events-auto relative overflow-hidden flex gap-2 border border-[var(--border-strong)] bg-[var(--bg-elevated)] [box-shadow:var(--menu-shadow)] transition-colors',
        hasDesc
          ? 'items-start rounded-xl px-3.5 py-2.5 text-[13px] w-[min(368px,calc(100vw-24px))]'
          : 'items-center rounded-full pl-3 pr-2 py-1.5 text-[12.5px] max-w-[min(420px,calc(100vw-24px))]',
        leaving ? 'mp-anim-toast-out pointer-events-none' : 'mp-anim-toast-in',
      )}
    >
      <Icon className={cn('h-4 w-4 shrink-0', hasDesc && 'mt-0.5', iconClass)} />
      <div className="min-w-0 flex-1">
        <p className="font-medium text-[var(--fg-primary)] leading-snug break-words">{item.title}</p>
        {hasDesc && (
          <p className="mt-0.5 text-xs text-[var(--fg-secondary)] leading-relaxed break-words">{item.description}</p>
        )}
      </div>
      <button
        type="button"
        aria-label="关闭通知"
        onClick={triggerExit}
        className="text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] p-1 rounded-full transition-colors cursor-pointer shrink-0"
      >
        <X className="h-3.5 w-3.5" />
      </button>
      {!leaving && hasDesc && (
        <span
          aria-hidden="true"
          className={cn('mp-toast-progress absolute bottom-0 left-0 right-0 h-[2px]', barClass)}
        />
      )}
    </div>
  )
}

export function ToastViewport() {
  const items = useToastStore(s => s.items)
  const dismiss = useToastStore(s => s.dismiss)
  if (items.length === 0) return null
  return (
    <div
      data-testid="toast-viewport"
      aria-live="polite"
      aria-atomic="false"
      className="fixed top-[calc(var(--safe-top)+var(--pwa-top-buffer,0px)+10px)] left-1/2 xl:left-[calc(50%+var(--mp-sidebar-offset,0px)/2)] -translate-x-1/2 z-[var(--z-toast)] flex flex-col items-center gap-2 max-w-[calc(100vw-24px)] pointer-events-none"
    >
      {items.map(item => (
        <ToastCard key={item.id} item={item} onDismiss={dismiss} />
      ))}
    </div>
  )
}
