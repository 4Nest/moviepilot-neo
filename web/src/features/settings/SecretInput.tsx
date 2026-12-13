import { Copy } from 'lucide-react'
import { Input, cn, toast } from '@/design-system'
import { copyTextToClipboard } from '@/lib/clipboard'

/**
 * 统一凭据输入框：
 * 明文展示真实凭据，统一接入全局隐私高斯模糊（`mp-privacy`）并提供一键复制，
 * 不再使用 `***` 星号掩码或黑点密码框。
 */
export function SecretInput({
  id,
  'aria-label': ariaLabel,
  value,
  onChange,
  placeholder = '留空或输入凭据',
  className,
}: {
  id?: string
  'aria-label'?: string
  value?: string
  onChange: (val: string) => void
  placeholder?: string
  className?: string
}) {
  const val = value || ''
  return (
    <div className="relative">
      <Input
        id={id}
        aria-label={ariaLabel}
        type="text"
        value={val}
        onChange={e => onChange(e.target.value)}
        placeholder={placeholder}
        className={cn('font-mono text-xs mp-privacy', val && 'pr-8', className)}
      />
      {val && (
        <button
          type="button"
          title="复制内容"
          aria-label="复制内容"
          onClick={async () => {
            const ok = await copyTextToClipboard(val)
            if (ok) toast.info('已复制到剪贴板')
            else toast.error('复制失败，请手动选中复制')
          }}
          className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
        >
          <Copy className="h-3.5 w-3.5" />
        </button>
      )}
    </div>
  )
}
