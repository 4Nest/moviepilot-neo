import React from 'react'
import * as DialogPrimitive from '@radix-ui/react-dialog'
import * as DropdownMenuPrimitive from '@radix-ui/react-dropdown-menu'
import * as PopoverPrimitive from '@radix-ui/react-popover'
import * as TooltipPrimitive from '@radix-ui/react-tooltip'
import { AlertTriangle, X } from 'lucide-react'
import { Button, Input } from './Primitives'
import { cn } from '../cn'

export const Dialog = DialogPrimitive.Root
export const DialogTrigger = DialogPrimitive.Trigger
export const DialogClose = DialogPrimitive.Close

export function DialogContent({
  className,
  children,
  size = 'md',
  hideClose = false,
  ...props
}: React.ComponentPropsWithoutRef<typeof DialogPrimitive.Content> & {
  size?: 'sm' | 'md' | 'lg' | 'xl' | 'full'
  hideClose?: boolean
}) {
  return (
    <DialogPrimitive.Portal>
      {/* 严格零 backdrop-filter / blur，纯冷静墨黑半透明遮罩 */}
      <DialogPrimitive.Overlay className="fixed inset-0 z-[var(--z-modal)] bg-[var(--overlay-scrim)] mp-anim-fade-in" />
      <DialogPrimitive.Content
        className={cn(
          'fixed left-1/2 top-1/2 z-[var(--z-modal)] -translate-x-1/2 -translate-y-1/2 w-[calc(100vw-24px-var(--safe-left)-var(--safe-right))] max-h-[calc(100dvh-var(--safe-top)-var(--safe-bottom)-24px)] flex flex-col rounded-[14px] bg-[var(--bg-surface)] border border-[var(--border-strong)] [box-shadow:var(--overlay-shadow)] text-[var(--fg-primary)] focus:outline-none mp-anim-dialog-in',
          {
            'max-w-md': size === 'sm',
            'max-w-xl': size === 'md',
            'max-w-3xl': size === 'lg',
            'max-w-5xl': size === 'xl',
            'max-w-[92vw] h-[calc(100dvh-var(--safe-top)-var(--safe-bottom)-24px)]': size === 'full',
          },
          className,
        )}
        {...props}
      >
        {children}
        {!hideClose && (
          <DialogPrimitive.Close
            aria-label="关闭"
            className="mp-touch-target shrink-0 absolute right-3.5 top-3.5 rounded-lg p-1.5 text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] active:scale-95 transition-[background-color,color,transform] duration-150 cursor-pointer"
          >
            <X className="h-4 w-4" />
          </DialogPrimitive.Close>
        )}
      </DialogPrimitive.Content>
    </DialogPrimitive.Portal>
  )
}

export function DialogHeader({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('px-5 py-4 border-b border-[var(--border-subtle)] pr-11 shrink-0', className)} {...props} />
}

export function DialogTitle({ className, ...props }: React.ComponentPropsWithoutRef<typeof DialogPrimitive.Title>) {
  return <DialogPrimitive.Title className={cn('text-[16px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)]', className)} {...props} />
}

export function DialogDescription({ className, ...props }: React.ComponentPropsWithoutRef<typeof DialogPrimitive.Description>) {
  return <DialogPrimitive.Description className={cn('mt-0.5 text-xs text-[var(--fg-muted)]', className)} {...props} />
}

export function DialogBody({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('px-5 py-4 overflow-y-auto flex-1', className)} {...props} />
}

export function DialogFooter({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      className={cn('px-5 py-3.5 border-t border-[var(--border-subtle)] flex items-center justify-end gap-2 shrink-0', className)}
      {...props}
    />
  )
}

export function Drawer({
  open,
  onOpenChange,
  title,
  description,
  side = 'right',
  children,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description?: string
  side?: 'right' | 'bottom'
  children: React.ReactNode
}) {
  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-[var(--z-drawer)] bg-[var(--overlay-scrim)] mp-anim-fade-in" />
        <DialogPrimitive.Content
          className={cn(
            'fixed z-[var(--z-drawer)] bg-[var(--bg-surface)] border-[var(--border-strong)] [box-shadow:var(--overlay-shadow)] flex flex-col focus:outline-none',
            side === 'right'
              ? 'right-0 top-0 bottom-0 w-[min(460px,92vw)] border-l pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px))] pb-[var(--safe-bottom)] pr-[var(--safe-right)] mp-anim-drawer-right'
              : 'left-0 right-0 bottom-0 max-h-[calc(100dvh-var(--safe-top)-32px)] rounded-t-2xl border-t pb-[var(--safe-bottom)] pl-[var(--safe-left)] pr-[var(--safe-right)] mp-anim-drawer-bottom',
          )}
        >
          <div className="px-5 py-4 border-b border-[var(--border-subtle)] flex items-start justify-between gap-3 shrink-0">
            <div className="min-w-0 flex-1">
              <DialogPrimitive.Title className="text-[16px] font-semibold text-[var(--fg-primary)] break-words">{title}</DialogPrimitive.Title>
              {description && (
                <DialogPrimitive.Description className="mt-0.5 text-xs text-[var(--fg-muted)] break-words">{description}</DialogPrimitive.Description>
              )}
            </div>
            <DialogPrimitive.Close
              aria-label="关闭"
              className="mp-touch-target shrink-0 rounded-lg p-1.5 text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] active:scale-95 transition-[background-color,color,transform] duration-150 cursor-pointer"
            >
              <X className="h-4 w-4" />
            </DialogPrimitive.Close>
          </div>
          <div className="p-5 overflow-y-auto flex-1">{children}</div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  )
}

export const DropdownMenu = DropdownMenuPrimitive.Root
export const DropdownMenuTrigger = DropdownMenuPrimitive.Trigger

export function DropdownMenuContent({
  className,
  sideOffset = 6,
  ...props
}: React.ComponentPropsWithoutRef<typeof DropdownMenuPrimitive.Content>) {
  return (
    <DropdownMenuPrimitive.Portal>
      <DropdownMenuPrimitive.Content
        sideOffset={sideOffset}
        className={cn(
          'z-[var(--z-popover)] min-w-44 overflow-hidden rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] p-1 text-[var(--fg-primary)] mp-anim-popover-in',
          className,
        )}
        {...props}
      />
    </DropdownMenuPrimitive.Portal>
  )
}

export function DropdownMenuItem({
  className,
  danger,
  ...props
}: React.ComponentPropsWithoutRef<typeof DropdownMenuPrimitive.Item> & { danger?: boolean }) {
  return (
    <DropdownMenuPrimitive.Item
      className={cn(
        'flex items-center gap-2 rounded-[7px] px-2.5 py-[6px] text-[12.5px] leading-4 outline-none transition-colors cursor-pointer select-none [&>svg]:h-3.5 [&>svg]:w-3.5 [&>svg]:shrink-0',
        danger
          ? 'text-[var(--status-err)] hover:bg-[var(--status-err-soft)] focus:bg-[var(--status-err-soft)]'
          : 'text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus:bg-[var(--tile-hover-bg)] [&>svg]:text-[var(--fg-muted)] hover:[&>svg]:text-[var(--fg-primary)]',
        className,
      )}
      {...props}
    />
  )
}

export function DropdownMenuSeparator({ className }: { className?: string }) {
  return <DropdownMenuPrimitive.Separator className={cn('my-1 h-px bg-[var(--border-subtle)]', className)} />
}

export const Popover = PopoverPrimitive.Root
export const PopoverTrigger = PopoverPrimitive.Trigger

export function PopoverContent({
  className,
  sideOffset = 6,
  ...props
}: React.ComponentPropsWithoutRef<typeof PopoverPrimitive.Content>) {
  return (
    <PopoverPrimitive.Portal>
      <PopoverPrimitive.Content
        sideOffset={sideOffset}
        className={cn(
          'z-[var(--z-popover)] rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] p-3 text-[var(--fg-primary)] outline-none mp-anim-popover-in',
          className,
        )}
        {...props}
      />
    </PopoverPrimitive.Portal>
  )
}

export const TooltipProvider = TooltipPrimitive.Provider
export const Tooltip = TooltipPrimitive.Root
export const TooltipTrigger = TooltipPrimitive.Trigger

export function TooltipContent({
  className,
  sideOffset = 6,
  ...props
}: React.ComponentPropsWithoutRef<typeof TooltipPrimitive.Content>) {
  return (
    <TooltipPrimitive.Portal>
      <TooltipPrimitive.Content
        sideOffset={sideOffset}
        className={cn(
          'z-[var(--z-popover)] rounded-lg bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] px-2.5 py-1 text-xs text-[var(--fg-primary)] mp-anim-tooltip-in',
          className,
        )}
        {...props}
      />
    </TooltipPrimitive.Portal>
  )
}

export interface ConfirmDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description?: React.ReactNode
  confirmText?: string
  cancelText?: string
  tone?: 'danger' | 'primary'
  loading?: boolean
  onConfirm: () => void | Promise<void>
}

/**
 * 统一二次确认弹窗原语：替代原生 window.confirm 与业务层手写重复确认弹窗。
 */
export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmText = '确认',
  cancelText = '取消',
  tone = 'danger',
  loading = false,
  onConfirm,
}: ConfirmDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description && <DialogDescription>{description}</DialogDescription>}
        </DialogHeader>
        <DialogFooter>
          <Button variant="ghost" size="sm" disabled={loading} onClick={() => onOpenChange(false)}>
            {cancelText}
          </Button>
          <Button
            variant={tone === 'danger' ? 'danger' : 'primary'}
            size="sm"
            loading={loading}
            onClick={() => void onConfirm()}
          >
            {confirmText}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export interface DangerConfirmDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 动作标题，如「停止 302 反代？」 */
  title: string
  /** 一句话补充说明（可选） */
  description?: React.ReactNode
  /** 影响范围列表：逐条说明这个操作会波及什么 */
  impacts?: React.ReactNode[]
  /** 危险按钮文案，必须写明具体动作，如「停止反代」「清空日志」 */
  confirmText: string
  cancelText?: string
  /** 提供后需原样输入该文本才可确认（用于不可逆的高危操作） */
  confirmPhrase?: string
  loading?: boolean
  onConfirm: () => void | Promise<void>
}

/**
 * 高危操作确认原语：标题 + 影响范围列表 + 具体动作文案的危险按钮，可选「输入名称确认」。
 * 加载中禁止关闭，关闭后自动清空已输入的确认文本。
 */
export function DangerConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  impacts,
  confirmText,
  cancelText = '取消',
  confirmPhrase,
  loading = false,
  onConfirm,
}: DangerConfirmDialogProps) {
  const [typed, setTyped] = React.useState('')
  const inputId = React.useId()
  const phrase = confirmPhrase?.trim() ?? ''
  const phraseOk = phrase === '' || typed.trim() === phrase
  const hasImpacts = Boolean(impacts && impacts.length > 0)

  const handleOpenChange = (next: boolean) => {
    if (!next && loading) return
    if (!next) setTyped('')
    onOpenChange(next)
  }

  const submit = () => {
    if (!phraseOk || loading) return
    void onConfirm()
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent size="sm" role="alertdialog" hideClose={loading}>
        <DialogHeader className="flex items-start gap-3">
          <span
            aria-hidden="true"
            className="mt-0.5 h-8 w-8 shrink-0 rounded-full bg-[var(--status-err-soft)] text-[var(--status-err)] flex items-center justify-center"
          >
            <AlertTriangle className="h-4 w-4" />
          </span>
          <div className="min-w-0">
            <DialogTitle>{title}</DialogTitle>
            {description ? (
              <DialogDescription className="text-[13px] text-[var(--fg-secondary)] leading-5">{description}</DialogDescription>
            ) : (
              <DialogDescription className="sr-only">此操作需要二次确认</DialogDescription>
            )}
          </div>
        </DialogHeader>
        {(hasImpacts || phrase) && (
          <DialogBody className="space-y-3.5">
            {hasImpacts && (
              <div>
                <p className="text-xs font-medium text-[var(--fg-secondary)] mb-1.5">将会影响</p>
                <ul aria-label="影响范围" className="space-y-1 text-[13px] leading-5 text-[var(--fg-primary)]">
                  {impacts!.map((item, idx) => (
                    <li key={idx} className="flex items-start gap-2">
                      <span aria-hidden="true" className="mt-[7px] h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--status-err)]" />
                      <span className="min-w-0">{item}</span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
            {phrase && (
              <div>
                <label htmlFor={inputId} className="block text-xs text-[var(--fg-secondary)] mb-1.5">
                  输入 <span className="font-mono font-semibold text-[var(--fg-primary)] select-all">{phrase}</span> 以确认
                </label>
                <Input
                  id={inputId}
                  value={typed}
                  autoComplete="off"
                  spellCheck={false}
                  disabled={loading}
                  onChange={e => setTyped(e.target.value)}
                  onKeyDown={e => {
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      submit()
                    }
                  }}
                />
              </div>
            )}
          </DialogBody>
        )}
        <DialogFooter>
          <Button variant="ghost" size="sm" disabled={loading} onClick={() => handleOpenChange(false)}>
            {cancelText}
          </Button>
          <Button variant="danger" size="sm" loading={loading} disabled={!phraseOk} onClick={submit}>
            {confirmText}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
