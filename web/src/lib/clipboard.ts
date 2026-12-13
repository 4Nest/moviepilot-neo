/**
 * 跨安全上下文剪贴板写入工具：
 * - 在 HTTPS / localhost 安全上下文优先使用 `navigator.clipboard.writeText`；
 * - 在 NAS / Unraid 局域网纯 HTTP（`window.isSecureContext === false`，`navigator.clipboard` 为 undefined）
 *   或 Clipboard API 权限拒绝时，自动降级为只读隐形 `<textarea>` + `document.execCommand('copy')`，
 *   避免同步抛 TypeError 或静默假成功。
 */
export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return false
  }
  const value = String(text ?? '')

  // 1. 优先尝试现代 Clipboard API（兼容测试环境仅 mock navigator.clipboard 的情况）
  if (typeof navigator !== 'undefined' && typeof navigator.clipboard?.writeText === 'function') {
    try {
      await navigator.clipboard.writeText(value)
      return true
    } catch {
      // 权限被拒或非安全上下文，继续走 textarea 回退
    }
  }

  // 2. 局域网 HTTP 降级回退方案
  try {
    const textarea = document.createElement('textarea')
    textarea.value = value
    textarea.setAttribute('readonly', '')
    textarea.style.position = 'fixed'
    textarea.style.top = '-9999px'
    textarea.style.left = '-9999px'
    textarea.style.opacity = '0'
    document.body.appendChild(textarea)
    textarea.focus()
    textarea.select()
    textarea.setSelectionRange(0, value.length)
    const ok = typeof document.execCommand === 'function' ? document.execCommand('copy') : false
    document.body.removeChild(textarea)
    return Boolean(ok)
  } catch {
    return false
  }
}
