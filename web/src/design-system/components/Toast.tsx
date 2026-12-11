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

const DEFAULT_TOAST_DURATION = 4200
const EXIT_ANIMATION_MS = 200

export const useToastStore = create<ToastState>(set => ({
  items: [],
  push: item => {
    const id = `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`
    set(state => ({ items: [...state.items.slice(-4), { ...item, id }] }))
  },
  dismiss: id => set(state => ({ items: state.items.filter(t => t.id !== id) })),
}))

export const toast = {
  success: (title: string, description?: string) => useToastStore.getState().push({ title, description, tone: 'ok' }),
  info: (title: string, description?: string) => useToastStore.getState().push({ title, description, tone: 'accent' }),
  warning: (title: string, description?: string) => useToastStore.getState().push({ title, description, tone: 'warn' }),
  error: (title: string, description?: string) =>
    useToastStore.getState().push({ title, description, tone: 'err', duration: 5400 }),
}

const TONE_META: Record<
  ToastTone,
  {
    Icon: typeof CheckCircle2
    iconWrap: string
    barClass: string
  }
> = {
  ok: {
    Icon: CheckCircle2,
    iconWrap: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
    barClass: 'bg-[var(--status-ok)]/75',
  },
  warn: {
    Icon: AlertTriangle,
    iconWrap: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
    barClass: 'bg-[var(--status-warn)]/75',
  },
  err: {
    Icon: XCircle,
    iconWrap: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
    barClass: 'bg-[var(--status-err)]/80',
  },
  accent: {
    Icon: Info,
    iconWrap: 'bg-[var(--accent-soft)] text-[var(--accent-primary)]',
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

  const { Icon, iconWrap, barClass } = TONE_META[item.tone] || TONE_META.accent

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
        'mp-toast-card pointer-events-auto relative overflow-hidden flex items-start gap-2.5 rounded-xl',
        'bg-[var(--bg-elevated)]/95 backdrop-blur-md border border-[var(--border-subtle)] [box-shadow:var(--menu-shadow)]',
        'px-3.5 py-3 text-[13px] transition-shadow hover:border-[var(--border-strong)]',
        leaving ? 'mp-anim-toast-out pointer-events-none' : 'mp-anim-toast-in',
      )}
    >
      <span className={cn('h-6 w-6 rounded-lg inline-flex items-center justify-center shrink-0 mt-0.5', iconWrap)}>
        <Icon className="h-3.5 w-3.5" />
      </span>
      <div className="min-w-0 flex-1 py-0.5">
        <p className="font-medium text-[var(--fg-primary)] leading-snug break-words">{item.title}</p>
        {item.description && (
          <p className="mt-1 text-xs text-[var(--fg-secondary)] leading-relaxed break-words">{item.description}</p>
        )}
      </div>
      <button
        type="button"
        aria-label="关闭通知"
        onClick={triggerExit}
        className="text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] p-1 rounded-md transition-colors cursor-pointer shrink-0 -mr-1 -mt-0.5"
      >
        <X className="h-3.5 w-3.5" />
      </button>
      {!leaving && (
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
      className="fixed right-4 bottom-4 sm:right-5 sm:bottom-5 z-[var(--z-toast)] flex flex-col gap-2.5 w-[min(372px,calc(100vw-32px))] pointer-events-none"
    >
      {items.map(item => (
        <ToastCard key={item.id} item={item} onDismiss={dismiss} />
      ))}
    </div>
  )
}
