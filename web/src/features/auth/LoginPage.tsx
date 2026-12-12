import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  AlertCircle,
  ArrowLeft,
  Eye,
  EyeOff,
  KeyRound,
  Lock,
  Moon,
  ShieldCheck,
  Sun,
  User,
} from 'lucide-react'
import { Button, Checkbox, NeoLogoMark, PageTitle, toast } from '@/design-system'
import { ApiError, api } from '@/lib/api/client'
import { useAuthStore, type CurrentUser } from '@/stores/authStore'
import { useUIStore } from '@/stores/uiStore'

const LOGIN_REMEMBER_KEY = 'mp-neo-login-remember'
const LOGIN_USERNAME_KEY = 'mp-neo-login-username'
const AUTH_PERSIST_KEY = 'mp-neo-auth'

function readInitialRemember(): boolean {
  try {
    const raw = localStorage.getItem(LOGIN_REMEMBER_KEY)
    return raw !== '0' && raw !== 'false'
  } catch {
    return true
  }
}

function readSavedUsername(shouldRemember: boolean): string {
  if (!shouldRemember) return ''
  try {
    return localStorage.getItem(LOGIN_USERNAME_KEY) || ''
  } catch {
    return ''
  }
}

interface AuthProviderItem {
  id: string
  type: 'system' | 'plugin'
  method?: string
  name: string
  enabled?: boolean
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo 建筑感聚焦登录工作台 (`src/pages/login.vue`)：
 * L0 底景 + 环境天光径向渐变 + 36px 坐标网格椭圆渐隐 + 居中 400px 立体卡片
 * + 54×54 主色轻底 NeoLogoMark 徽章 + MOVIEPILOT NEO 标识 + 44px 原生凹槽输入框
 * + 保持登录复选框 + 全宽 44px 主色按钮 + 原地 MFA / PassKey 支持。
 */
export default function LoginPage() {
  const navigate = useNavigate()
  const setSession = useAuthStore(s => s.setSession)
  const theme = useUIStore(s => s.theme)
  const toggleTheme = useUIStore(s => s.toggleTheme)

  const [remember, setRemember] = useState<boolean>(readInitialRemember)
  const [username, setUsername] = useState<string>(() => readSavedUsername(readInitialRemember()))
  const [password, setPassword] = useState('')
  const [passwordVisible, setPasswordVisible] = useState(false)
  const [otpCode, setOtpCode] = useState('')
  const [mfaStep, setMfaStep] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)
  const [errorMessage, setErrorMessage] = useState('')
  const [hasPasskeyProvider, setHasPasskeyProvider] = useState(false)

  useEffect(() => {
    let active = true
    api
      .get<AuthProviderItem[]>('auth/providers', undefined, { skipAuthRedirect: true })
      .then(list => {
        if (!active || !Array.isArray(list)) return
        setHasPasskeyProvider(
          list.some(p => p.type === 'system' && p.method === 'passkey' && p.enabled !== false),
        )
      })
      .catch(() => {
        // 忽略探测异常
      })
    return () => {
      active = false
    }
  }, [])

  const completeLogin = (res: {
    access_token?: string
    super_user?: boolean
    user_id?: number
    user_name?: string
    avatar?: string
    wizard?: boolean
  }) => {
    if (!res.access_token) return
    const user: CurrentUser = {
      id: res.user_id || 1,
      name: res.user_name || username.trim() || 'admin',
      is_superuser: Boolean(res.super_user),
      avatar: res.avatar,
    }
    setSession(res.access_token, user)
    try {
      localStorage.setItem(LOGIN_REMEMBER_KEY, remember ? '1' : '0')
      if (remember) {
        localStorage.setItem(LOGIN_USERNAME_KEY, user.name)
      } else {
        localStorage.removeItem(LOGIN_USERNAME_KEY)
        // 未勾选「保持登录」时不将令牌持久化到 localStorage，仅保留当前标签页内存会话
        localStorage.removeItem(AUTH_PERSIST_KEY)
      }
    } catch {
      // 忽略浏览器存储访问受限场景
    }
    toast.success(`欢迎回来，${user.name}`)
    if (res.wizard && user.is_superuser) {
      navigate('/setup', { replace: true })
    } else {
      navigate('/', { replace: true })
    }
  }

  const submitCredentials = async (withOtp: boolean) => {
    setErrorMessage('')
    if (!username.trim() || !password) {
      setErrorMessage('请输入账号与密码')
      return
    }
    if (withOtp && !otpCode.trim()) {
      setErrorMessage('请输入 6 位动态验证码')
      return
    }

    setSubmitting(true)
    try {
      const formPayload: Record<string, string> = {
        username: username.trim(),
        password,
      }
      if (withOtp && otpCode.trim()) {
        formPayload.otp_password = otpCode.trim()
      }

      const res = await api.postForm<{
        access_token?: string
        super_user?: boolean
        user_id?: number
        user_name?: string
        avatar?: string
        wizard?: boolean
        need_otp?: boolean
        message?: string
      }>('login/access-token', formPayload, { skipAuthRedirect: true })

      if (res.need_otp) {
        setMfaStep(true)
        setOtpCode('')
        return
      }
      if (!res.access_token) {
        setErrorMessage(res.message || '账号或密码不正确')
        return
      }
      completeLogin(res)
    } catch (err) {
      if (err instanceof ApiError && err.status === 401 && err.payload && typeof err.payload === 'object') {
        const payload = err.payload as { mfa_methods?: unknown; data?: { mfa_methods?: unknown } }
        const methods = payload.mfa_methods || payload.data?.mfa_methods
        if (Array.isArray(methods) && methods.length > 0 && !mfaStep) {
          setMfaStep(true)
          setOtpCode('')
          setErrorMessage('')
          return
        }
      }
      const msg = err instanceof Error ? err.message : '登录失败，请检查网络或凭据'
      setErrorMessage(msg)
      if (withOtp) setOtpCode('')
    } finally {
      setSubmitting(false)
    }
  }

  const handlePasskeyLogin = async () => {
    setErrorMessage('')
    if (!window.PublicKeyCredential) {
      setErrorMessage('当前浏览器不支持通行密钥')
      return
    }
    setPasskeyBusy(true)
    try {
      const startRes = await api.post<{ challenge_id?: string; options?: any; data?: { options?: any; transaction_token?: string } }>(
        'mfa/passkey/authenticate/start',
        { username: username.trim() || undefined },
        { skipAuthRedirect: true },
      )
      const rawOptions = startRes?.options || startRes?.data?.options
      if (!rawOptions) {
        setErrorMessage('请先在个人中心绑定通行密钥')
        return
      }
      const publicKey = typeof rawOptions === 'string' ? JSON.parse(rawOptions) : rawOptions
      const credential = await navigator.credentials.get({ publicKey })
      const finishRes = await api.post<{
        access_token?: string
        user_id?: number
        user_name?: string
        super_user?: boolean
        avatar?: string
        wizard?: boolean
      }>(
        'mfa/passkey/authenticate/finish',
        {
          challenge_id: startRes.challenge_id,
          transaction_token: startRes.data?.transaction_token,
          credential,
        },
        { skipAuthRedirect: true },
      )
      if (finishRes?.access_token) {
        completeLogin(finishRes)
      } else {
        setErrorMessage('通行密钥认证未返回有效令牌')
      }
    } catch (err) {
      setErrorMessage(err instanceof Error ? err.message : '通行密钥验证失败')
    } finally {
      setPasskeyBusy(false)
    }
  }

  const isDark = theme === 'dark'

  return (
    <div
      data-login-visual-profile={theme}
      className="relative min-h-dvh flex flex-col items-center justify-center overflow-hidden isolate bg-[var(--bg-sidebar)] text-[var(--fg-primary)] pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px)+28px)] pb-[calc(var(--safe-bottom)+28px)] pl-[calc(var(--safe-left)+16px)] pr-[calc(var(--safe-right)+16px)]"
    >
      {/* 1. 环境天光径向渐变层（低噪中性影院氛围光） */}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 z-0"
        style={{
          background: isDark
            ? 'radial-gradient(ellipse 72% 48% at 50% -6%, color-mix(in srgb, var(--accent-primary) 11%, transparent) 0%, transparent 72%), radial-gradient(ellipse 56% 42% at 50% 108%, rgba(0, 0, 0, 0.36) 0%, transparent 70%)'
            : 'radial-gradient(ellipse 76% 52% at 50% -8%, rgba(255, 255, 255, 0.92) 0%, transparent 68%), radial-gradient(ellipse 58% 42% at 50% 0%, color-mix(in srgb, var(--accent-primary) 7%, transparent) 0%, transparent 66%)',
        }}
      />

      {/* 2. 极微纹理底噪（几乎不可察觉，替代通用 SaaS 网格） */}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 z-[1]"
        style={{
          backgroundSize: '48px 48px',
          backgroundPosition: 'center',
          backgroundImage: isDark
            ? 'radial-gradient(circle, rgba(255, 255, 255, 0.03) 1px, transparent 1px)'
            : 'radial-gradient(circle, rgba(15, 23, 42, 0.025) 1px, transparent 1px)',
          maskImage: 'radial-gradient(ellipse 68% 62% at 50% 46%, #000 20%, rgba(0, 0, 0, 0.4) 56%, transparent 92%)',
          WebkitMaskImage:
            'radial-gradient(ellipse 68% 62% at 50% 46%, #000 20%, rgba(0, 0, 0, 0.4) 56%, transparent 92%)',
        }}
      />

      {/* 右上低调主题切换钮 */}
      <button
        type="button"
        onClick={toggleTheme}
        aria-label={isDark ? '切换亮色模式' : '切换暗色模式'}
        title={isDark ? '切换亮色模式' : '切换暗色模式'}
        className="fixed top-[calc(var(--safe-top)+var(--pwa-top-buffer,0px)+12px)] right-[calc(var(--safe-right)+16px)] z-10 h-10 w-10 sm:h-9 sm:w-9 rounded-[10px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
      >
        {isDark ? <Sun className="h-[18px] w-[18px]" /> : <Moon className="h-[18px] w-[18px]" />}
      </button>

      {/* 3. 居中 400px 立体聚焦登录卡片 */}
      <main className="relative z-[2] w-full max-w-[400px]">
        <PageTitle>登录 · MoviePilot Neo</PageTitle>
        <div
          className="rounded-[14px] sm:rounded-[16px] p-[24px_20px_22px] sm:p-[34px_30px_28px] overflow-hidden"
          style={
            isDark
              ? {
                  border: '1px solid rgba(255, 255, 255, 0.11)',
                  background: 'linear-gradient(180deg, #242836 0%, #1d202b 100%)',
                  boxShadow:
                    'inset 0 1px 0 rgba(255, 255, 255, 0.09), 0 1px 2px rgba(0, 0, 0, 0.48), 0 14px 32px -8px rgba(0, 0, 0, 0.54), 0 36px 72px -18px rgba(0, 0, 0, 0.44)',
                }
              : {
                  border: '1px solid rgba(15, 23, 42, 0.095)',
                  background: '#ffffff',
                  boxShadow:
                    'inset 0 1px 0 rgba(255, 255, 255, 0.9), 0 1px 2px rgba(15, 23, 42, 0.05), 0 14px 32px -8px rgba(15, 23, 42, 0.1), 0 32px 64px -16px rgba(15, 23, 42, 0.08)',
                }
          }
        >
          {/* NEO 品牌徽章与字标（中性阴影，去暗黑发光） */}
          <div className="flex flex-col items-center gap-[13px] mb-7 text-center" aria-label="MoviePilot NEO">
            <span
              aria-hidden="true"
              className="h-[54px] w-[54px] rounded-[14px] inline-flex items-center justify-center"
              style={{
                border: `1px solid ${isDark ? 'rgba(255, 255, 255, 0.1)' : 'rgba(15, 23, 42, 0.08)'}`,
                background: isDark ? 'rgba(255, 255, 255, 0.04)' : 'rgba(15, 23, 42, 0.03)',
                boxShadow: isDark
                  ? 'inset 0 1px 0 rgba(255, 255, 255, 0.1), 0 4px 12px -4px rgba(0, 0, 0, 0.45)'
                  : 'inset 0 1px 0 rgba(255, 255, 255, 0.8), 0 4px 12px -4px rgba(15, 23, 42, 0.12)',
              }}
            >
              <NeoLogoMark className="h-[36px] w-[36px]" />
            </span>

            <div className="inline-flex items-center justify-center gap-2 leading-none">
              <span className="text-[0.96rem] font-extrabold tracking-[0.14em] text-[var(--fg-primary)]">
                MOVIEPILOT
              </span>
              <strong
                className="inline-flex items-center justify-center rounded-[6px] px-[7px] py-[3px] text-[0.75rem] font-bold tracking-[0.12em]"
                style={{
                  border: '1px solid color-mix(in srgb, var(--accent-text) 32%, transparent)',
                  background: 'var(--accent-soft)',
                  color: 'var(--accent-text)',
                }}
              >
                NEO
              </strong>
            </div>
          </div>

          {mfaStep ? (
            /* 原地切换二次验证步骤 */
            <form
              onSubmit={e => {
                e.preventDefault()
                void submitCredentials(true)
              }}
              className="flex flex-col gap-4"
            >
              <div className="text-center space-y-1">
                <div className="inline-flex items-center gap-1.5 text-[13.5px] font-semibold text-[var(--fg-primary)]">
                  <ShieldCheck className="h-4 w-4 text-[var(--accent-primary)]" />
                  <span>两步验证</span>
                </div>
                <p className="text-xs text-[var(--fg-muted)]">请输入身份验证器中的 6 位动态验证码</p>
              </div>

              <div className="flex flex-col gap-1.5">
                <label htmlFor="login-otp" className="text-[12.5px] font-semibold text-[var(--fg-secondary)] pl-0.5">
                  动态验证码
                </label>
                <div className="group relative flex items-center h-[44px] rounded-[10px] border border-[var(--border-hairline)] bg-[var(--field-bg)] [box-shadow:var(--field-inset-shadow)] hover:border-[var(--border-strong)] hover:bg-[var(--field-hover-bg)] focus-within:border-[var(--accent-primary)] focus-within:bg-[var(--bg-surface)] focus-within:outline focus-within:outline-1 focus-within:outline-[var(--accent-primary)] transition-all">
                  <span className="pointer-events-none absolute left-3 inset-y-0 w-6 inline-flex items-center justify-center text-[var(--fg-muted)] group-focus-within:text-[var(--accent-primary)]">
                    <ShieldCheck className="h-[18px] w-[18px]" />
                  </span>
                  <input
                    id="login-otp"
                    type="text"
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    maxLength={6}
                    value={otpCode}
                    onChange={e => setOtpCode(e.target.value)}
                    placeholder="000000"
                    autoFocus
                    required
                    className="h-[42px] w-full bg-transparent border-0 outline-none pl-[42px] pr-3.5 font-mono text-[15px] tracking-[0.26em] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)]"
                  />
                </div>
              </div>

              <Button
                type="submit"
                variant="primary"
                loading={submitting}
                className="h-[44px] w-full rounded-[10px] text-[14.5px] font-semibold tracking-[0.03em]"
              >
                验证并登录
              </Button>

              <button
                type="button"
                onClick={() => {
                  setMfaStep(false)
                  setOtpCode('')
                  setErrorMessage('')
                }}
                className="h-9 w-full rounded-[8px] text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] inline-flex items-center justify-center gap-1.5 transition-colors cursor-pointer"
              >
                <ArrowLeft className="h-3.5 w-3.5" />
                <span>返回账号密码登录</span>
              </button>

              {errorMessage && (
                <div
                  role="alert"
                  className="rounded-[10px] bg-[var(--status-err-soft)] text-[var(--status-err)] px-3 py-2.5 text-xs flex items-center gap-2"
                >
                  <AlertCircle className="h-4 w-4 shrink-0" />
                  <span>{errorMessage}</span>
                </div>
              )}
            </form>
          ) : (
            /* 账号密码主表单 */
            <form
              method="post"
              action="/login/access-token"
              autoComplete="on"
              onSubmit={e => {
                e.preventDefault()
                void submitCredentials(false)
              }}
              className="flex flex-col"
            >
              <div className="flex flex-col gap-[14px]">
                {/* 账号 */}
                <div className="flex flex-col gap-[6px]">
                  <label htmlFor="username" className="text-[12.5px] font-semibold text-[var(--fg-secondary)] pl-0.5">
                    账号
                  </label>
                  <div className="group relative flex items-center h-[44px] rounded-[10px] border border-[var(--border-hairline)] bg-[var(--field-bg)] [box-shadow:var(--field-inset-shadow)] hover:border-[var(--border-strong)] hover:bg-[var(--field-hover-bg)] focus-within:border-[var(--accent-primary)] focus-within:bg-[var(--bg-surface)] focus-within:outline focus-within:outline-1 focus-within:outline-[var(--accent-primary)] transition-all">
                    <span className="pointer-events-none absolute left-3 inset-y-0 w-6 inline-flex items-center justify-center text-[var(--fg-muted)] group-focus-within:text-[var(--accent-primary)] transition-colors">
                      <User className="h-[18px] w-[18px]" />
                    </span>
                    <input
                      id="username"
                      name="username"
                      type="text"
                      autoComplete="username webauthn"
                      autoCapitalize="none"
                      spellCheck={false}
                      value={username}
                      onChange={e => setUsername(e.target.value)}
                      placeholder="用户名或媒体服务器账号"
                      required
                      className="h-[42px] w-full bg-transparent border-0 outline-none pl-[42px] pr-[14px] text-[14.5px] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)]"
                    />
                  </div>
                </div>

                {/* 密码 */}
                <div className="flex flex-col gap-[6px]">
                  <label htmlFor="password" className="text-[12.5px] font-semibold text-[var(--fg-secondary)] pl-0.5">
                    密码
                  </label>
                  <div className="group relative flex items-center h-[44px] rounded-[10px] border border-[var(--border-hairline)] bg-[var(--field-bg)] [box-shadow:var(--field-inset-shadow)] hover:border-[var(--border-strong)] hover:bg-[var(--field-hover-bg)] focus-within:border-[var(--accent-primary)] focus-within:bg-[var(--bg-surface)] focus-within:outline focus-within:outline-1 focus-within:outline-[var(--accent-primary)] transition-all">
                    <span className="pointer-events-none absolute left-3 inset-y-0 w-6 inline-flex items-center justify-center text-[var(--fg-muted)] group-focus-within:text-[var(--accent-primary)] transition-colors">
                      <Lock className="h-[18px] w-[18px]" />
                    </span>
                    <input
                      id="password"
                      name="password"
                      type={passwordVisible ? 'text' : 'password'}
                      autoComplete="current-password"
                      value={password}
                      onChange={e => setPassword(e.target.value)}
                      placeholder="输入登录密码"
                      required
                      className="h-[42px] w-full bg-transparent border-0 outline-none pl-[42px] pr-[44px] text-[14.5px] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)]"
                    />
                    <button
                      type="button"
                      onClick={() => setPasswordVisible(v => !v)}
                      aria-label={passwordVisible ? '隐藏密码' : '显示密码'}
                      className="mp-touch-target absolute right-[5px] top-[5px] h-[32px] w-[32px] rounded-[7px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                    >
                      {passwordVisible ? <EyeOff className="h-[17px] w-[17px]" /> : <Eye className="h-[17px] w-[17px]" />}
                    </button>
                  </div>
                </div>
              </div>

              {/* 选项行：统一设计体系 Checkbox 保持登录复选框 */}
              <div className="flex items-center justify-between my-[10px] mb-[14px]">
                <label
                  htmlFor="login-remember"
                  className="inline-flex items-center gap-2 min-h-[34px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer select-none"
                >
                  <Checkbox
                    id="login-remember"
                    name="remember"
                    aria-label="保持登录"
                    checked={remember}
                    onCheckedChange={checked => {
                      const next = checked === true
                      setRemember(next)
                      try {
                        localStorage.setItem(LOGIN_REMEMBER_KEY, next ? '1' : '0')
                        if (!next) localStorage.removeItem(LOGIN_USERNAME_KEY)
                      } catch {
                        // ignore
                      }
                    }}
                  />
                  <span className="text-[13px] font-medium">保持登录</span>
                </label>

                <button
                  type="button"
                  onClick={() => setMfaStep(true)}
                  className="text-[12px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                >
                  动态验证码
                </button>
              </div>

              {/* 全宽 44px 主色实心登录按钮 */}
              <Button
                type="submit"
                variant="primary"
                loading={submitting}
                className="h-[44px] w-full rounded-[10px] text-[14.5px] font-semibold tracking-[0.03em]"
              >
                登录
              </Button>

              {/* 「或」分隔线与通行密钥按钮（服务端启用 PassKey 或浏览器支持时显示） */}
              {(hasPasskeyProvider || (typeof window !== 'undefined' && Boolean(window.PublicKeyCredential))) && (
                <>
                  <div className="my-[18px] mb-[16px] flex items-center text-center">
                    <span className="flex-1 h-px bg-[var(--mp-hairline)]" />
                    <span className="px-3.5 text-[12px] font-medium text-[var(--fg-muted)]">
                      或
                    </span>
                    <span className="flex-1 h-px bg-[var(--mp-hairline)]" />
                  </div>

                  <Button
                    type="button"
                    variant="secondary"
                    loading={passkeyBusy}
                    disabled={submitting}
                    onClick={() => void handlePasskeyLogin()}
                    className="h-[42px] w-full rounded-[10px] border border-[var(--border-hairline)] text-[14px] font-semibold"
                  >
                    {!passkeyBusy && <KeyRound className="h-4 w-4" />}
                    <span>使用通行密钥登录</span>
                  </Button>
                </>
              )}

              {/* 错误提示 */}
              {errorMessage && (
                <div
                  role="alert"
                  className="mt-4 rounded-[10px] bg-[var(--status-err-soft)] text-[var(--status-err)] px-3 py-2.5 text-xs flex items-center gap-2"
                >
                  <AlertCircle className="h-4 w-4 shrink-0" />
                  <span>{errorMessage}</span>
                </div>
              )}
            </form>
          )}
        </div>
      </main>
    </div>
  )
}
