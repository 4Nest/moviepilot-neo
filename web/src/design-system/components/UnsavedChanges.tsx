import React from 'react'
import { UNSAFE_DataRouterContext, useBlocker } from 'react-router-dom'
import { Button } from './Primitives'
import { ConfirmDialog } from './Overlay'
import { cn } from '../cn'

export interface UnsavedChangesBarProps {
  /** 是否显示（通常直接传 isDirty） */
  visible: boolean
  /** 未保存项数量；不传时只显示「有未保存的更改」 */
  count?: number
  saving?: boolean
  /** 校验未通过等场景禁用保存 */
  saveDisabled?: boolean
  onSave: () => void | Promise<void>
  onDiscard: () => void
  saveText?: string
  discardText?: string
  className?: string
}

/**
 * 未保存更改吸底条：「有 N 项未保存更改 · 放弃 / 保存」。
 * 放在页面（或弹窗正文）内容末尾，随滚动吸附在可视区底部；移动端自动避让底部导航栏。
 */
export function UnsavedChangesBar({
  visible,
  count,
  saving = false,
  saveDisabled = false,
  onSave,
  onDiscard,
  saveText = '保存',
  discardText = '放弃',
  className,
}: UnsavedChangesBarProps) {
  if (!visible) return null
  const message = count && count > 0 ? `有 ${count} 项未保存更改` : '有未保存的更改'
  return (
    <div
      role="region"
      aria-label="未保存更改"
      className={cn(
        'sticky bottom-[calc(72px+env(safe-area-inset-bottom))] lg:bottom-4 z-[var(--z-dropdown)] mt-4',
        'flex items-center justify-between gap-3 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] [box-shadow:var(--menu-shadow)] px-3.5 py-2.5 mp-anim-fade-in',
        className,
      )}
    >
      <p role="status" aria-live="polite" className="flex items-center gap-2 min-w-0 text-[13px] font-medium text-[var(--fg-primary)]">
        <span aria-hidden="true" className="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--status-warn)]" />
        <span className="truncate">{message}</span>
      </p>
      <div className="flex items-center gap-2 shrink-0">
        <Button variant="ghost" size="sm" disabled={saving} onClick={onDiscard}>
          {discardText}
        </Button>
        <Button variant="primary" size="sm" loading={saving} disabled={saveDisabled} onClick={() => void onSave()}>
          {saveText}
        </Button>
      </div>
    </div>
  )
}

export interface UnsavedGuardOptions {
  /** 未保存项数量，用于确认弹窗文案 */
  count?: number
}

export interface UnsavedGuard {
  /**
   * 切 Tab / 关弹窗等页面内离开动作的包装：
   * 无未保存更改时立即执行 proceed；有则先弹「放弃未保存的更改？」，用户确认放弃后再执行。
   */
  confirmLeave: (proceed: () => void) => void
  /** 确认弹窗与路由离开拦截宿主，必须渲染到组件树中（位置任意） */
  guardDialog: React.ReactElement
}

function leaveDescription(count?: number) {
  return count && count > 0 ? `有 ${count} 项更改尚未保存，离开后将丢失。` : '当前更改尚未保存，离开后将丢失。'
}

function LeaveConfirm({
  open,
  count,
  onStay,
  onLeave,
}: {
  open: boolean
  count?: number
  onStay: () => void
  onLeave: () => void
}) {
  return (
    <ConfirmDialog
      open={open}
      onOpenChange={next => {
        if (!next) onStay()
      }}
      title="放弃未保存的更改？"
      description={leaveDescription(count)}
      confirmText="放弃更改"
      cancelText="继续编辑"
      tone="danger"
      onConfirm={onLeave}
    />
  )
}

/** 仅在数据路由（createBrowserRouter / createMemoryRouter）下挂载：拦截跨页面路由跳转 */
function RouteLeaveBlocker({
  when,
  count,
  bypassRef,
}: {
  when: boolean
  count?: number
  bypassRef: React.RefObject<boolean>
}) {
  const shouldBlock = React.useCallback(
    ({ currentLocation, nextLocation }: { currentLocation: { pathname: string }; nextLocation: { pathname: string } }) =>
      when && !bypassRef.current && currentLocation.pathname !== nextLocation.pathname,
    [when, bypassRef],
  )
  const blocker = useBlocker(shouldBlock)
  return (
    <LeaveConfirm
      open={blocker.state === 'blocked'}
      count={count}
      onStay={() => blocker.reset?.()}
      onLeave={() => blocker.proceed?.()}
    />
  )
}

/**
 * 未保存护栏：
 * - 路由离开（切换到其他页面）自动拦截确认（需数据路由；普通 Router / 无 Router 环境下自动跳过）；
 * - 刷新 / 关闭浏览器标签页触发浏览器原生离开提示；
 * - 切 Tab / 关弹窗等页面内动作用 confirmLeave 包一层。
 */
export function useUnsavedGuard(isDirty: boolean, options: UnsavedGuardOptions = {}): UnsavedGuard {
  const { count } = options
  const inDataRouter = React.useContext(UNSAFE_DataRouterContext) !== null
  const [pending, setPending] = React.useState<(() => void) | null>(null)
  const bypassRef = React.useRef(false)
  const dirtyRef = React.useRef(isDirty)
  dirtyRef.current = isDirty

  React.useEffect(() => {
    if (!isDirty) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [isDirty])

  const confirmLeave = React.useCallback((proceed: () => void) => {
    if (!dirtyRef.current) {
      proceed()
      return
    }
    setPending(() => proceed)
  }, [])

  const leave = () => {
    const proceed = pending
    setPending(null)
    if (!proceed) return
    // 用户已确认放弃：本次动作若同步触发路由跳转，不再被路由拦截重复询问
    bypassRef.current = true
    try {
      proceed()
    } finally {
      setTimeout(() => {
        bypassRef.current = false
      }, 0)
    }
  }

  const guardDialog = (
    <>
      {inDataRouter && <RouteLeaveBlocker when={isDirty} count={count} bypassRef={bypassRef} />}
      <LeaveConfirm open={pending !== null} count={count} onStay={() => setPending(null)} onLeave={leave} />
    </>
  )

  return { confirmLeave, guardDialog }
}
