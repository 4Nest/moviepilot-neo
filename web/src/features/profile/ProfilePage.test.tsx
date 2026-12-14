import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const createMemStorage = () => {
    const map = new Map<string, string>()
    return {
      getItem: (k: string) => map.get(k) ?? null,
      setItem: (k: string, v: string) => {
        map.set(k, String(v))
      },
      removeItem: (k: string) => {
        map.delete(k)
      },
      clear: () => map.clear(),
    }
  }
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: createMemStorage() })
  Object.defineProperty(globalThis, 'sessionStorage', { configurable: true, value: createMemStorage() })
})

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import ProfilePage from './ProfilePage'
import { QrCodeSvg } from './QrCodeSvg'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import { useAuthStore } from '@/stores/authStore'

vi.mock('@/lib/api/client', () => ({
  ApiError: class ApiError extends Error {},
  api: {
    get: vi.fn(),
    post: vi.fn(),
    put: vi.fn(),
    delete: vi.fn(),
  },
}))

vi.mock('@/lib/clipboard', () => ({
  copyTextToClipboard: vi.fn().mockResolvedValue(true),
}))

function createQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
}

const BASE_USER = {
  id: 1,
  name: 'admin',
  nickname: '管理员',
  email: 'admin@example.com',
  is_superuser: true,
  is_otp: false,
  settings: {
    nickname: '管理员',
    wechat_userid: 'wx_001',
    telegram_userid: '10001',
  },
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  useAuthStore.getState().setSession('tok-profile', BASE_USER, false)
  vi.mocked(copyTextToClipboard).mockResolvedValue(true)
  vi.mocked(api.get).mockImplementation(async (path: string) => {
    if (path === 'user/current') return BASE_USER
    if (path === 'mcp/keys') {
      return [
        {
          key_id: 'k-active',
          name: 'Cursor',
          key_prefix: 'mpm_abc',
          is_expired: false,
          created_at: '2026-01-01T00:00:00Z',
          last_used_at: '2026-01-02T00:00:00Z',
          expires_at: null,
        },
        {
          key_id: 'k-expired',
          name: '旧客户端',
          key_prefix: 'mpm_old',
          is_expired: true,
          created_at: '2025-01-01T00:00:00Z',
          last_used_at: null,
          expires_at: '2025-06-01T00:00:00Z',
        },
      ]
    }
    if (path === 'mfa/passkey/list') return []
    if (path === 'system/env') return { data: { API_TOKEN: 'sys-secret-token' } }
    return []
  })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('QrCodeSvg', () => {
  it('编码失败时渲染带边框与中文提示的占位块而非空白 div', () => {
    render(<QrCodeSvg value="" size={184} />)
    const fallback = screen.getByRole('img', { name: /二维码生成失败/ })
    expect(fallback).toHaveTextContent('二维码生成失败，请使用下方手动密钥录入')
    expect(fallback.style.border).toContain('dashed')
  })
})

describe('ProfilePage', () => {
  it('拆分个人资料与修改登录密码表单，隐藏数据库字段名，支持未保存吸底条与当前会话状态摘要', async () => {
    render(
      <QueryClientProvider client={createQueryClient()}>
        <MemoryRouter initialEntries={['/profile']}>
          <ProfilePage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByText('个人资料')).toBeInTheDocument()
    expect(screen.getByText('修改登录密码')).toBeInTheDocument()
    expect(screen.getByText(/修改密码后当前会话将立即退出，需使用新密码重新登录/)).toBeInTheDocument()

    // 标签不再暴露数据库字段名
    expect(screen.getByLabelText('企业微信用户 ID')).toBeInTheDocument()
    expect(screen.getByLabelText('Telegram 用户 ID')).toBeInTheDocument()
    expect(screen.queryByText(/wechat_userid/)).not.toBeInTheDocument()
    expect(screen.queryByText(/telegram_userid/)).not.toBeInTheDocument()

    // 安全区展示当前登录会话状态（remember=false -> 本次浏览器会话）
    expect(screen.getByText('当前登录会话')).toBeInTheDocument()
    expect(screen.getByText('本次浏览器会话')).toBeInTheDocument()

    // 修改昵称触发 UnsavedChangesBar
    const nickInput = screen.getByLabelText('显示昵称')
    fireEvent.change(nickInput, { target: { value: '超级管理员' } })
    expect(await screen.findByText(/有 1 项未保存更改/)).toBeInTheDocument()

    // 密码表单内联校验长度与一致性
    fireEvent.change(screen.getByLabelText('新密码'), { target: { value: '12345' } })
    expect(screen.getByText('新密码长度至少为 8 位')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('确认新密码'), { target: { value: '12345678' } })
    expect(screen.getByText('两次输入的新密码不一致')).toBeInTheDocument()

    // 已过期令牌显示「删除」，有效令牌显示「吊销」
    expect(await screen.findByRole('button', { name: '吊销' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '删除' })).toBeInTheDocument()
  })

  it('一次性 mpm_ 明文弹窗防 Esc/外点误关、带 mp-privacy、未复制点击我已保存需二次确认，且附可折叠配置片段', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({
      key_id: 'k-new',
      name: 'Claude Desktop',
      key_prefix: 'mpm_xyz',
      api_key: 'mpm_xyz_plain_secret_token_999',
    })

    render(
      <QueryClientProvider client={createQueryClient()}>
        <MemoryRouter initialEntries={['/profile']}>
          <ProfilePage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: /签发 mpm_ 令牌/ }))
    const nameInput = await screen.findByLabelText('令牌名称')
    fireEvent.change(nameInput, { target: { value: 'Claude Desktop' } })
    fireEvent.click(screen.getByRole('button', { name: '签发令牌' }))

    const keyInput = (await screen.findByLabelText('新签发的个人 MCP 令牌')) as HTMLInputElement
    expect(keyInput.value).toBe('mpm_xyz_plain_secret_token_999')
    expect(keyInput.className).toContain('mp-privacy')
    // 右上角关闭按钮已隐藏
    expect(screen.queryByRole('button', { name: '关闭' })).not.toBeInTheDocument()

    // 按 Escape 不关闭明文弹窗
    fireEvent.keyDown(document.activeElement || document.body, { key: 'Escape' })
    expect(screen.getByLabelText('新签发的个人 MCP 令牌')).toBeInTheDocument()

    // 未复制直接点「我已保存」应触发二次提醒而非直接关闭
    fireEvent.click(screen.getByRole('button', { name: '我已保存' }))
    expect(await screen.findByText(/您尚未复制该令牌/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '仍要关闭' })).toBeInTheDocument()

    // 展开 MCP 客户端配置片段并复制
    fireEvent.click(screen.getByRole('button', { name: /MCP 客户端配置片段/ }))
    expect(await screen.findByText(/mcpServers/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /复制新签发的个人 MCP 令牌/ }))
    expect(await screen.findByText('已复制')).toBeInTheDocument()

    // 已复制后点击「我已保存」正常关闭弹窗
    fireEvent.click(screen.getByRole('button', { name: '我已保存' }))
    await waitFor(() => {
      expect(screen.queryByLabelText('新签发的个人 MCP 令牌')).not.toBeInTheDocument()
    })
  })

  it('MCP 令牌列表与 Passkey 列表报错时渲染 QueryErrorState（带重试），不伪装成空态', async () => {
    vi.mocked(api.get).mockImplementation(async (path: string) => {
      if (path === 'user/current') return BASE_USER
      if (path === 'mcp/keys') throw new Error('数据库超时')
      if (path === 'mfa/passkey/list') throw new Error('Passkey 服务异常')
      if (path === 'system/env') return { data: {} }
      return []
    })

    render(
      <QueryClientProvider client={createQueryClient()}>
        <MemoryRouter initialEntries={['/profile']}>
          <Routes>
            <Route path="/profile" element={<ProfilePage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByText('加载 MCP 令牌列表失败')).toBeInTheDocument()
    expect(screen.getByText('数据库超时')).toBeInTheDocument()
    expect(screen.queryByText('暂无个人 MCP 令牌')).not.toBeInTheDocument()

    expect(await screen.findByText('加载 Passkey 设备列表失败')).toBeInTheDocument()
    expect(screen.getByText('Passkey 服务异常')).toBeInTheDocument()
    expect(screen.queryByText('暂未绑定 Passkey 设备')).not.toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: '重新加载' })).toHaveLength(2)
  })
})
