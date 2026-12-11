import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import LoginPage from './LoginPage'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'

vi.mock('@/lib/api/client', () => ({
  ApiError: class ApiError extends Error {
    status = 401
    payload = {}
  },
  api: {
    get: vi.fn().mockResolvedValue([]),
    post: vi.fn(),
    postForm: vi.fn(),
  },
}))

beforeEach(() => {
  useUIStore.setState({ theme: 'dark', accentColor: '#8B7CF6' })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('LoginPage', () => {
  it('包含语义 h1 且各表单字段拥有关联 label', () => {
    render(
      <MemoryRouter>
        <LoginPage />
      </MemoryRouter>,
    )
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('登录')
    expect(screen.getByLabelText('账号')).toBeInTheDocument()
    expect(screen.getByLabelText('密码')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '登录' })).toBeInTheDocument()
  })

  it('Passkey 按钮使用全站次级按钮风格而非绿色强行混入', () => {
    Object.defineProperty(window, 'PublicKeyCredential', {
      configurable: true,
      writable: true,
      value: function MockPublicKeyCredential() {},
    })
    render(
      <MemoryRouter>
        <LoginPage />
      </MemoryRouter>,
    )
    const btn = screen.getByRole('button', { name: /使用通行密钥登录/ })
    expect(btn.className).not.toContain('status-ok')
    expect(btn.className).toContain('bg-[var(--tile-bg)]')
  })

  it('可切换亮暗主题', () => {
    vi.mocked(api.get).mockResolvedValue([])
    render(
      <MemoryRouter>
        <LoginPage />
      </MemoryRouter>,
    )
    const toggle = screen.getByRole('button', { name: /切换.*模式/ })
    expect(toggle).toHaveAttribute('aria-label', '切换亮色模式')
    fireEvent.click(toggle)
    expect(useUIStore.getState().theme).toBe('light')
  })
})
