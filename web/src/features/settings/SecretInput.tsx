import React from 'react'
import { Copy } from 'lucide-react'
import { Input, Textarea, cn, toast } from '@/design-system'
import { copyTextToClipboard } from '@/lib/clipboard'

/**
 * 统一凭据输入框：
 * 明文展示真实凭据，统一接入全局隐私高斯模糊（`mp-privacy`）并提供一键复制，
 * 支持单行 / 多行、前置图标与扩展操作按钮，不再使用 `***` 星号掩码或黑点密码框。
 */
export function SecretInput({
  id,
  'aria-label': ariaLabel,
  value,
  onChange,
  placeholder = '留空或输入凭据',
  leadingIcon,
  extraActions,
  multiline = false,
  rows = 3,
  copyLabel = '复制内容',
  className,
}: {
  id?: string
  'aria-label'?: string
  value?: string
  onChange: (val: string) => void
  placeholder?: string
  leadingIcon?: React.ReactNode
  extraActions?: React.ReactNode
  multiline?: boolean
  rows?: number
  copyLabel?: string
  className?: string
}) {
  const val = value || ''
  const hasCopy = Boolean(val)
  const hasExtra = Boolean(extraActions)
  const rightPaddingClass = hasExtra && hasCopy ? 'pr-16' : hasExtra || hasCopy ? 'pr-9' : ''
  const leftPaddingClass = leadingIcon ? 'pl-8' : ''

  const handleCopy = async () => {
    if (!val) return
    const ok = await copyTextToClipboard(val)
    if (ok) toast.info('已复制到剪贴板')
    else toast.error('复制失败，请手动选中复制')
  }

  return (
    <div className="relative">
      {leadingIcon && (
        <span
          aria-hidden="true"
          className={cn(
            'pointer-events-none absolute left-2.5 text-[var(--fg-muted)] flex items-center justify-center [&>svg]:h-3.5 [&>svg]:w-3.5',
            multiline ? 'top-2.5' : 'top-1/2 -translate-y-1/2',
          )}
        >
          {leadingIcon}
        </span>
      )}

      {multiline ? (
        <Textarea
          id={id}
          aria-label={ariaLabel}
          rows={rows}
          value={val}
          onChange={e => onChange(e.target.value)}
          placeholder={placeholder}
          className={cn('font-mono text-xs mp-privacy', leftPaddingClass, rightPaddingClass, className)}
        />
      ) : (
        <Input
          id={id}
          aria-label={ariaLabel}
          type="text"
          value={val}
          onChange={e => onChange(e.target.value)}
          placeholder={placeholder}
          className={cn('font-mono text-xs mp-privacy', leftPaddingClass, rightPaddingClass, className)}
        />
      )}

      {(hasExtra || hasCopy) && (
        <div
          className={cn(
            'absolute right-1.5 flex items-center gap-0.5',
            multiline ? 'top-1.5' : 'top-1/2 -translate-y-1/2',
          )}
        >
          {extraActions}
          {hasCopy && (
            <button
              type="button"
              title={copyLabel}
              aria-label={copyLabel}
              onClick={handleCopy}
              className="mp-touch-target h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40 cursor-pointer transition-colors"
            >
              <Copy className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
      )}
    </div>
  )
}
