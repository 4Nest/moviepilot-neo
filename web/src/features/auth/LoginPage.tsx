import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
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
import { Button, Checkbox, InlineNote, NeoLogoMark, PageTitle, cn, toast } from '@/design-system'
import { ApiError, api } from '@/lib/api/client'
import {
  checkWebAuthnSupport,
  formatWebAuthnError,
  prepareAuthenticationOptions,
  serializeAuthenticationCredential,
} from '@/lib/webauthn'
import { LOGIN_REMEMBER_KEY, useAuthStore, type CurrentUser } from '@/stores/authStore'
import { useUIStore } from '@/stores/uiStore'

const LOGIN_USERNAME_KEY = 'mp-neo-login-username'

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

type ErrorField = 'username' | 'password' | 'otp' | null

const FIELD_SHELL_CLASS =
  'group relative flex items-center h-[44px] rounded-[10px] border border-[var(--border-hairline)] bg-[var(--field-bg)] [box-shadow:var(--field-inset-shadow)] hover:border-[var(--border-strong)] hover:bg-[var(--field-hover-bg)] focus-within:border-[var(--accent-primary)] focus-within:bg-[var(--bg-surface)] focus-within:ring-2 focus-within:ring-[var(--accent-primary)]/30 transition-[background-color,border-color,box-shadow]'

const FIELD_SHELL_ERROR_CLASS =
  'border-[var(--status-err)] focus-within:border-[var(--status-err)] focus-within:ring-[var(--status-err)]/25'

/**
 * The Quiet Workbench 聚焦登录工作台：
 * 哑光炭黑/素纸单层居中卡片、统一焦点环、自动两步验证切入与安全上下文门控的 WebAuthn Passkey 登录。
 */
export default function LoginPage() {
  const navigate = useNavigate()
  const setSession = useAuthStore(s => s.setSession)
  const theme = useUIStore(s => s.theme)
  const toggleTheme = useUIStore(s => s.toggleTheme)

  const [initialRemember] = useState<boolean>(readInitialRemember)
  const [initialUsername] = useState<string>(() => readSavedUsername(initialRemember))

  const [remember, setRemember] = useState<boolean>(initialRemember)
  const [username, setUsername] = useState<string>(initialUsername)
  const [password, setPassword] = useState('')
  const [passwordVisible, setPasswordVisible] = useState(false)
  const [otpCode, setOtpCode] = useState('')
  const [mfaStep, setMfaStep] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [passkeyBusy, setPasskeyBusy] = useState(false)
  const [errorMessage, setErrorMessage] = useState('')
  const [errorField, setErrorField] = useState<ErrorField>(null)
  const [hasPasskeyProvider, setHasPasskeyProvider] = useState(false)

  const usernameRef = useRef<HTMLInputElement | null>(null)
  const passwordRef = useRef<HTMLInputElement | null>(null)
  const otpRef = useRef<HTMLInputElement | null>(null)

  const webAuthnSupport = useMemo(() => checkWebAuthnSupport('authenticate'), [])

  // 智能初始焦点：已记住用户名时直接聚焦密码框，否则聚焦账号框
  useEffect(() => {
    if (mfaStep) {
      otpRef.current?.focus()
      return
    }
    if (initialUsername) {
      passwordRef.current?.focus()
    } else {
      usernameRef.current?.focus()
    }
  }, [mfaStep, initialUsername])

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
        // 忽略登录方式探测异常，保留账密登录可用
      })
    return () => {
      active = false
    }
  }, [])

  const focusField = (field: ErrorField) => {
    setErrorField(field)
    if (field === 'username') {
      usernameRef.current?.focus()
    } else if (field === 'password') {
      passwordRef.current?.focus()
    } else if (field === 'otp') {
      otpRef.current?.focus()
    }
  }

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
    setSession(res.access_token, user, remember)
    try {
      localStorage.setItem(LOGIN_REMEMBER_KEY, remember ? '1' : '0')
      if (remember) {
        localStorage.setItem(LOGIN_USERNAME_KEY, user.name)
      } else {
        localStorage.removeItem(LOGIN_USERNAME_KEY)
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

  const submitCredentials = async (withOtp: boolean, otpOverride?: string) => {
    if (submitting) return
    setErrorMessage('')
    setErrorField(null)

    const trimmedUser = username.trim()
    if (!trimmedUser) {
      setErrorMessage('请输入账号')
      focusField('username')
      return
    }
    if (!password) {
      setErrorMessage('请输入密码')
      focusField('password')
      return
    }

    const cleanOtp = (otpOverride ?? otpCode).replace(/\D/g, '').slice(0, 6)
    if (withOtp && cleanOtp.length < 6) {
      setErrorMessage('请输入完整的 6 位动态验证码')
      focusField('otp')
      return
    }

    setSubmitting(true)
    try {
      const formPayload: Record<string, string> = {
        username: trimmedUser,
        password,
      }
      if (withOtp && cleanOtp) {
        formPayload.otp_password = cleanOtp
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
        setErrorMessage('')
        setErrorField(null)
        return
      }
      if (!res.access_token) {
        setErrorMessage(res.message || '账号或密码不正确')
        focusField(withOtp ? 'otp' : 'password')
        if (withOtp) setOtpCode('')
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
          setErrorField(null)
          return
        }
      }
      const msg = err instanceof Error && err.message ? err.message : '登录失败，请检查网络或凭据'
      setErrorMessage(msg)
      if (withOtp) {
        setOtpCode('')
        focusField('otp')
      } else {
        focusField('password')
      }
    } finally {
      setSubmitting(false)
    }
  }

  const handlePasskeyLogin = async () => {
    setErrorMessage('')
    setErrorField(null)
    if (!webAuthnSupport.supported) {
      setErrorMessage(webAuthnSupport.message || '通行密钥需通过 HTTPS 域名访问')
      return
    }
    setPasskeyBusy(true)
    try {
      const startRes = await api.post<{
        success?: boolean
        message?: string
        challenge_id?: string
        transaction_token?: string
        options?: unknown
        data?: { options?: unknown; transaction_token?: string }
      }>(
        'mfa/passkey/authenticate/start',
        { username: username.trim() || undefined },
        { skipAuthRedirect: true },
      )
      if (startRes?.success === false) {
        setErrorMessage(startRes.message || '尚未绑定通行密钥，请先用账号密码登录后在「个人中心」完成绑定。')
        return
      }
      const rawOptions = startRes?.options || startRes?.data?.options
      if (!rawOptions) {
        setErrorMessage('尚未绑定通行密钥，请先用账号密码登录后在「个人中心」完成绑定。')
        return
      }
      const publicKey = prepareAuthenticationOptions(rawOptions)
      const credential = (await navigator.credentials.get({ publicKey })) as PublicKeyCredential | null
      if (!credential) {
        setErrorMessage('已取消通行密钥验证')
        return
      }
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
          transaction_token: startRes.data?.transaction_token || startRes.transaction_token,
          credential: serializeAuthenticationCredential(credential),
        },
        { skipAuthRedirect: true },
      )
      if (finishRes?.access_token) {
        completeLogin(finishRes)
      } else {
        setErrorMessage('通行密钥认证未返回有效令牌')
      }
    } catch (err) {
      setErrorMessage(formatWebAuthnError(err, 'authenticate'))
    } finally {
      setPasskeyBusy(false)
    }
  }

  const isDark = theme === 'dark'

  return (
    <div
      data-login-visual-profile={theme}
      className="relative min-h-dvh flex flex-col items-center justify-center bg-[var(--bg-canvas)] text-[var(--fg-primary)] pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px)+28px)] pb-[calc(var(--safe-bottom)+28px)] pl-[calc(var(--safe-left)+16px)] pr-[calc(var(--safe-right)+16px)]"
    >
      {/* 右上低调主题切换钮 */}
      <button
        type="button"
        onClick={toggleTheme}
        aria-label={isDark ? '切换亮色模式' : '切换暗色模式'}
        title={isDark ? '切换亮色模式' : '切换暗色模式'}
        className="mp-touch-target fixed top-[calc(var(--safe-top)+var(--pwa-top-buffer,0px)+12px)] right-[calc(var(--safe-right)+16px)] z-10 h-10 w-10 sm:h-9 sm:w-9 rounded-[10px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
      >
        {isDark ? <Sun className="h-[18px] w-[18px]" /> : <Moon className="h-[18px] w-[18px]" />}
      </button>

      {/* 居中 400px 哑光聚焦登录卡片 */}
      <main className="w-full max-w-[400px]">
        <PageTitle>登录 · MoviePilot Neo</PageTitle>
        <div className="rounded-[14px] sm:rounded-[16px] p-[24px_20px_22px] sm:p-[34px_30px_28px] overflow-hidden border border-[var(--border-hairline)] bg-[var(--login-card-bg)] [box-shadow:var(--card-shadow)]">
          {/* NEO 品牌徽章与字标（哑光中性表面） */}
          <div className="flex flex-col items-center gap-[13px] mb-7 text-center" aria-label="MoviePilot NEO">
            <span
              aria-hidden="true"
              className="h-[54px] w-[54px] rounded-[14px] inline-flex items-center justify-center border border-[var(--border-hairline)]"
              style={{
                background: isDark ? 'var(--bg-elevated)' : 'var(--field-bg)',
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
            /* 原地切换二次验证步骤（仅在账密校验后由后端要求触发） */
            <form
              onSubmit={e => {
                e.preventDefault()
                void submitCredentials(true)
              }}
              className="flex flex-col gap-4"
            >
              <div className="text-center space-y-1">
                <div className="inline-flex items-center gap-1.5 text-[13.5px] font-semibold text-[var(--fg-primary)]">
                  <ShieldCheck className="h-4 w-4 text-[var(--accent-text)]" />
                  <span>两步验证</span>
                </div>
                <p className="text-xs text-[var(--fg-muted)]">
                  正在验证账号 <span className="font-mono font-medium text-[var(--fg-secondary)]">{username.trim()}</span>，请输入身份验证器中的 6 位动态验证码
                </p>
              </div>

              <div className="flex flex-col gap-1.5">
                <label htmlFor="login-otp" className="text-[13px] font-semibold text-[var(--fg-secondary)] pl-0.5">
                  动态验证码
                </label>
                <div className={cn(FIELD_SHELL_CLASS, errorField === 'otp' && FIELD_SHELL_ERROR_CLASS)}>
                  <span className="pointer-events-none absolute left-3 inset-y-0 w-6 inline-flex items-center justify-center text-[var(--fg-muted)] group-focus-within:text-[var(--accent-text)] transition-colors">
                    <ShieldCheck className="h-[18px] w-[18px]" />
                  </span>
                  <input
                    ref={otpRef}
                    id="login-otp"
                    type="text"
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    value={otpCode}
                    aria-invalid={errorField === 'otp' || undefined}
                    onChange={e => {
                      const clean = e.target.value.replace(/\D/g, '').slice(0, 6)
                      setOtpCode(clean)
                      if (errorField === 'otp') {
                        setErrorField(null)
                        setErrorMessage('')
                      }
                      if (clean.length === 6 && !submitting) {
                        void submitCredentials(true, clean)
                      }
                    }}
                    placeholder="000000"
                    required
                    className="h-[42px] w-full bg-transparent border-0 outline-none pl-[42px] pr-3.5 font-mono text-[15px] tracking-[0.26em] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)]"
                  />
                </div>
              </div>

              {errorMessage && (
                <InlineNote tone="err" role="alert">
                  {errorMessage}
                </InlineNote>
              )}

              <Button
                type="submit"
                variant="primary"
                loading={submitting}
                className="h-[44px] w-full rounded-[10px] text-sm font-semibold tracking-[0.03em]"
              >
                验证并登录
              </Button>

              <button
                type="button"
                onClick={() => {
                  setMfaStep(false)
                  setOtpCode('')
                  setErrorMessage('')
                  setErrorField(null)
                }}
                className="h-9 w-full rounded-[8px] text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] inline-flex items-center justify-center gap-1.5 transition-colors cursor-pointer"
              >
                <ArrowLeft className="h-3.5 w-3.5" />
                <span>返回账号密码登录</span>
              </button>
            </form>
          ) : (
            /* 账号密码主表单 */
            <form
              method="post"
              action="/login/access-token"
              autoComplete="on"
              noValidate
              onSubmit={e => {
                e.preventDefault()
                void submitCredentials(false)
              }}
              className="flex flex-col"
            >
              <div className="flex flex-col gap-[14px]">
                {/* 账号 */}
                <div className="flex flex-col gap-[6px]">
                  <label htmlFor="username" className="text-[13px] font-semibold text-[var(--fg-secondary)] pl-0.5">
                    账号
                  </label>
                  <div className={cn(FIELD_SHELL_CLASS, errorField === 'username' && FIELD_SHELL_ERROR_CLASS)}>
                    <span className="pointer-events-none absolute left-3 inset-y-0 w-6 inline-flex items-center justify-center text-[var(--fg-muted)] group-focus-within:text-[var(--accent-text)] transition-colors">
                      <User className="h-[18px] w-[18px]" />
                    </span>
                    <input
                      ref={usernameRef}
                      id="username"
                      name="username"
                      type="text"
                      autoComplete="username webauthn"
                      autoCapitalize="none"
                      spellCheck={false}
                      value={username}
                      aria-invalid={errorField === 'username' || undefined}
                      onChange={e => {
                        setUsername(e.target.value)
                        if (errorField === 'username') {
                          setErrorField(null)
                          setErrorMessage('')
                        }
                      }}
                      placeholder="用户名或媒体服务器账号"
                      required
                      className="h-[42px] w-full bg-transparent border-0 outline-none pl-[42px] pr-[14px] text-sm text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)]"
                    />
                  </div>
                </div>

                {/* 密码 */}
                <div className="flex flex-col gap-[6px]">
                  <label htmlFor="password" className="text-[13px] font-semibold text-[var(--fg-secondary)] pl-0.5">
                    密码
                  </label>
                  <div className={cn(FIELD_SHELL_CLASS, errorField === 'password' && FIELD_SHELL_ERROR_CLASS)}>
                    <span className="pointer-events-none absolute left-3 inset-y-0 w-6 inline-flex items-center justify-center text-[var(--fg-muted)] group-focus-within:text-[var(--accent-text)] transition-colors">
                      <Lock className="h-[18px] w-[18px]" />
                    </span>
                    <input
                      ref={passwordRef}
                      id="password"
                      name="password"
                      type={passwordVisible ? 'text' : 'password'}
                      autoComplete="current-password"
                      value={password}
                      aria-invalid={errorField === 'password' || undefined}
                      onChange={e => {
                        setPassword(e.target.value)
                        if (errorField === 'password') {
                          setErrorField(null)
                          setErrorMessage('')
                        }
                      }}
                      placeholder="输入登录密码"
                      required
                      className="h-[42px] w-full bg-transparent border-0 outline-none pl-[42px] pr-[44px] text-sm text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)]"
                    />
                    <button
                      type="button"
                      onClick={() => setPasswordVisible(v => !v)}
                      aria-label={passwordVisible ? '隐藏密码' : '显示密码'}
                      aria-pressed={passwordVisible}
                      className="mp-touch-target absolute right-[5px] top-[5px] h-[32px] w-[32px] rounded-[7px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                    >
                      {passwordVisible ? <EyeOff className="h-[17px] w-[17px]" /> : <Eye className="h-[17px] w-[17px]" />}
                    </button>
                  </div>
                </div>
              </div>

              {/* 选项行：保持登录复选框 */}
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
              </div>

              {/* 报错提示置于提交按钮紧上方，避免移动端软键盘遮挡 */}
              {errorMessage && (
                <InlineNote tone="err" role="alert" className="mb-3">
                  {errorMessage}
                </InlineNote>
              )}

              {/* 全宽 44px 主色实心登录按钮 */}
              <Button
                type="submit"
                variant="primary"
                loading={submitting}
                className="h-[44px] w-full rounded-[10px] text-sm font-semibold tracking-[0.03em]"
              >
                登录
              </Button>

              {/* Passkey 通行密钥登录：仅当服务端支持且当前为 HTTPS 非裸 IP 环境时渲染可点击按钮 */}
              {hasPasskeyProvider && webAuthnSupport.supported && (
                <>
                  <div className="my-[18px] mb-[16px] flex items-center text-center">
                    <span className="flex-1 h-px bg-[var(--mp-hairline)]" />
                    <span className="px-3.5 text-[12px] font-medium text-[var(--fg-muted)]">或</span>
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

              {hasPasskeyProvider && !webAuthnSupport.supported && (
                <InlineNote tone="neutral" className="mt-4">
                  {webAuthnSupport.message || '通行密钥需通过 HTTPS 域名访问'}
                </InlineNote>
              )}
            </form>
          )}
        </div>

        <p className="mt-4 text-center text-xs text-[var(--fg-muted)]">
          首次部署初始密码可在容器日志中查看
        </p>
      </main>
    </div>
  )
}
