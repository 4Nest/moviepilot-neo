import { afterEach, describe, expect, it, vi } from 'vitest'
import { copyTextToClipboard } from './clipboard'

describe('copyTextToClipboard', () => {
  const originalClipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
  const originalExecCommandDescriptor = Object.getOwnPropertyDescriptor(document, 'execCommand')

  afterEach(() => {
    vi.restoreAllMocks()
    if (originalClipboardDescriptor) {
      Object.defineProperty(navigator, 'clipboard', originalClipboardDescriptor)
    } else {
      delete (navigator as { clipboard?: unknown }).clipboard
    }
    if (originalExecCommandDescriptor) {
      Object.defineProperty(document, 'execCommand', originalExecCommandDescriptor)
    } else {
      delete (document as { execCommand?: unknown }).execCommand
    }
    document.body.innerHTML = ''
  })

  it('优先使用 navigator.clipboard.writeText 并返回 true', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })

    const ok = await copyTextToClipboard('hello-mp')
    expect(ok).toBe(true)
    expect(writeText).toHaveBeenCalledWith('hello-mp')
  })

  it('navigator.clipboard 不可用（如局域网 HTTP）时回退到 execCommand("copy")', async () => {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: undefined,
    })
    const execCommand = vi.fn().mockReturnValue(true)
    Object.defineProperty(document, 'execCommand', {
      configurable: true,
      value: execCommand,
    })

    const ok = await copyTextToClipboard('http-lan-text')
    expect(ok).toBe(true)
    expect(execCommand).toHaveBeenCalledWith('copy')
    expect(document.querySelector('textarea')).toBeNull()
  })

  it('Clipboard API 拒绝权限时自动回退到 execCommand("copy")', async () => {
    const writeText = vi.fn().mockRejectedValue(new DOMException('NotAllowedError'))
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })
    const execCommand = vi.fn().mockReturnValue(true)
    Object.defineProperty(document, 'execCommand', {
      configurable: true,
      value: execCommand,
    })

    const ok = await copyTextToClipboard('fallback-text')
    expect(ok).toBe(true)
    expect(writeText).toHaveBeenCalledWith('fallback-text')
    expect(execCommand).toHaveBeenCalledWith('copy')
    expect(document.querySelector('textarea')).toBeNull()
  })

  it('所有复制通道均不可用时返回 false', async () => {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: undefined,
    })
    Object.defineProperty(document, 'execCommand', {
      configurable: true,
      value: vi.fn().mockReturnValue(false),
    })

    const ok = await copyTextToClipboard('cannot-copy')
    expect(ok).toBe(false)
    expect(document.querySelector('textarea')).toBeNull()
  })
})
