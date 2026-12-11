import { useCallback, useEffect, useRef, useState } from 'react'
import QRCode from 'qrcode'
import {
  CheckCircle2,
  Copy,
  ExternalLink,
  KeyRound,
  Loader2,
  QrCode,
  RefreshCw,
  Smartphone,
  XCircle,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Select,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'

export type Cloud115QrMode = 'oauth' | 'cookie' | 'pkce'
export type Cloud115CookieApp = 'web' | 'android' | 'tv' | 'alipaymini'

const COOKIE_APP_OPTIONS: Array<{ value: Cloud115CookieApp; label: string }> = [
  { value: 'web', label: '网页端 (Web)' },
  { value: 'android', label: '安卓端 (Android)' },
  { value: 'tv', label: '电视端 (TV)' },
  { value: 'alipaymini', label: '支付宝小程序' },
]

interface AuthSessionState {
  mode: Cloud115QrMode
  app?: Cloud115CookieApp
  refId: string // oauth=state, cookie/pkce=uid
  qrText: string
  authUrl?: string
  dataUrl: string
  status: 'waiting' | 'scanned' | 'success' | 'expired' | 'error'
  tip: string
}

export function Cloud115QrPanel({
  defaultMode = 'oauth',
  autoStart = false,
  compact = false,
  onAuthorized,
}: {
  defaultMode?: Cloud115QrMode
  autoStart?: boolean
  compact?: boolean
  onAuthorized?: (info: { mode: Cloud115QrMode; app?: Cloud115CookieApp }) => void
}) {
  const [mode, setMode] = useState<Cloud115QrMode>(defaultMode)
  const [cookieApp, setCookieApp] = useState<Cloud115CookieApp>('web')
  const [customAppId, setCustomAppId] = useState('')
  const [loading, setLoading] = useState(false)
  const [session, setSession] = useState<AuthSessionState | null>(null)
  const [errorMsg, setErrorMsg] = useState<string | null>(null)

  const pollTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const popupRef = useRef<Window | null>(null)
  const mountedRef = useRef(true)
  const activeRunIdRef = useRef(0)

  const stopPolling = useCallback(() => {
    if (pollTimerRef.current) {
      clearTimeout(pollTimerRef.current)
      pollTimerRef.current = null
    }
  }, [])

  const closePopup = useCallback(() => {
    try {
      if (popupRef.current && !popupRef.current.closed) {
        popupRef.current.close()
      }
    } catch {
      // 跨域弹窗可能无法读取 closed 属性，忽略即可
    }
    popupRef.current = null
  }, [])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      activeRunIdRef.current += 1
      stopPolling()
    }
  }, [stopPolling])

  const openAuthPopup = useCallback((url: string) => {
    try {
      const win = window.open(url, 'mp_115_oauth_auth', 'width=640,height=740,scrollbars=yes,resizable=yes')
      if (win) {
        popupRef.current = win
        win.focus?.()
        return true
      }
    } catch {
      // 忽略测试环境或受限浏览器异常
    }
    return false
  }, [])

  const pollOnce = useCallback(
    async (runId: number, currentMode: Cloud115QrMode, refId: string, app?: Cloud115CookieApp) => {
      if (!mountedRef.current || activeRunIdRef.current !== runId) return
      try {
        const endpoint =
          currentMode === 'oauth'
            ? `cloud/auth/oauth/poll?state=${encodeURIComponent(refId)}`
            : currentMode === 'pkce'
              ? `cloud/auth/pkce/poll?uid=${encodeURIComponent(refId)}`
              : `cloud/auth/cookie/poll?uid=${encodeURIComponent(refId)}`
        const res: any = await api.get(endpoint)
        if (!mountedRef.current || activeRunIdRef.current !== runId) return

        if (res && typeof res === 'object' && res.success === false) {
          const msg = String(res.message || '授权状态轮询失败')
          setErrorMsg(msg)
          setSession(prev => (prev ? { ...prev, status: 'error', tip: msg } : prev))
          toast.error(msg)
          return
        }
        const data = res?.data ?? res ?? {}
        const code = Number(data.status ?? 0)
        const tip = String(data.tip || '')

        if (code === 2 || data.authenticated === true) {
          closePopup()
          setErrorMsg(null)
          setSession(prev =>
            prev
              ? {
                  ...prev,
                  status: 'success',
                  tip: tip || '授权成功，凭证已自动持久化并热生效',
                }
              : prev,
          )
          toast.success(
            currentMode === 'oauth'
              ? '115 Open 授权成功，令牌已自动保存并热生效'
              : currentMode === 'pkce'
                ? '115 PKCE 授权成功，令牌已生效'
                : '115 Cookie 扫码成功，凭证已生效',
          )
          onAuthorized?.({ mode: currentMode, app })
          return
        }
        if (code === -1 || code === -2) {
          setSession(prev =>
            prev
              ? {
                  ...prev,
                  status: 'expired',
                  tip: tip || (currentMode === 'oauth' ? '授权会话已过期，请重新发起' : '二维码已过期或已取消，请刷新重新生成'),
                }
              : prev,
          )
          return
        }
        if (code === 1) {
          setErrorMsg(null)
          setSession(prev =>
            prev
              ? {
                  ...prev,
                  status: 'scanned',
                  tip: tip || '已扫码，请在手机 115 App 点击「确认登录」',
                }
              : prev,
          )
        } else {
          setErrorMsg(null)
          setSession(prev =>
            prev
              ? {
                  ...prev,
                  status: 'waiting',
                  tip:
                    tip ||
                    (currentMode === 'oauth'
                      ? '请在弹出的 115 官网授权页扫码或确认允许，完成后将自动生效'
                      : '请打开手机 115 App 扫描二维码'),
                }
              : prev,
          )
        }
      } catch (err) {
        if (!mountedRef.current || activeRunIdRef.current !== runId) return
        // 单次网络抖动继续重试，仅记录提示不立即中断
        setSession(prev =>
          prev
            ? {
                ...prev,
                tip: err instanceof Error ? `正在重试查询状态（${err.message}）` : '正在等待授权状态...',
              }
            : prev,
        )
      }

      if (mountedRef.current && activeRunIdRef.current === runId) {
        // cookie/pkce 后端本身为 15s 长轮询，收到响应后 350ms 无缝续接，彻底消除 2s 盲窗
        const nextDelayMs = currentMode === 'oauth' ? 2000 : 350
        pollTimerRef.current = setTimeout(() => {
          void pollOnce(runId, currentMode, refId, app)
        }, nextDelayMs)
      }
    },
    [closePopup, onAuthorized],
  )

  const startAuth = useCallback(
    async (
      targetMode: Cloud115QrMode,
      opts?: { app?: Cloud115CookieApp; openPopupNow?: boolean; appId?: string },
    ) => {
      stopPolling()
      const runId = activeRunIdRef.current + 1
      activeRunIdRef.current = runId
      const targetApp = opts?.app ?? cookieApp
      const targetAppId = (opts?.appId ?? customAppId).trim()
      setMode(targetMode)
      setLoading(true)
      setErrorMsg(null)

      try {
        if (targetMode === 'oauth') {
          const res: any = await api.post('cloud/auth/oauth/url', {})
          if (!mountedRef.current || activeRunIdRef.current !== runId) return

          if (res && typeof res === 'object' && res.success === false) {
            const msg = String(res.message || '获取 115 Open 授权链接失败')
            setErrorMsg(msg)
            setSession(null)
            toast.error(msg)
            return
          }
          const data = res?.data ?? res ?? {}
          const authUrl = String(data.auth_url || '').trim()
          const state = String(data.state || '').trim()
          if (!authUrl || !state) {
            const msg = '115 Open 授权服务未返回有效链接，请检查网络或代理设置后重试'
            setErrorMsg(msg)
            setSession(null)
            toast.error(msg)
            return
          }

          const dataUrl = await QRCode.toDataURL(authUrl, {
            width: compact ? 156 : 184,
            margin: 2,
            color: { dark: '#0f172a', light: '#ffffff' },
          })
          if (!mountedRef.current || activeRunIdRef.current !== runId) return

          let opened = false
          if (opts?.openPopupNow) {
            opened = openAuthPopup(authUrl)
          }

          setSession({
            mode: 'oauth',
            refId: state,
            qrText: authUrl,
            authUrl,
            dataUrl,
            status: 'waiting',
            tip: opened
              ? '已打开 115 官方授权窗口，请在该页面完成登录并点击「允许授权」'
              : '授权链接已就绪：点击下方「打开 115 授权页」或用手机扫码完成授权',
          })

          pollTimerRef.current = setTimeout(() => {
            void pollOnce(runId, 'oauth', state)
          }, 1500)
          return
        }

        const endpoint = targetMode === 'pkce' ? 'cloud/auth/pkce/qrcode' : 'cloud/auth/cookie/qrcode'
        const payload =
          targetMode === 'cookie'
            ? { app: targetApp }
            : targetAppId
              ? { app_id: targetAppId }
              : {}
        const res: any = await api.post(endpoint, payload)
        if (!mountedRef.current || activeRunIdRef.current !== runId) return

        if (res && typeof res === 'object' && res.success === false) {
          const msg = String(res.message || '获取 115 扫码二维码失败')
          setErrorMsg(msg)
          setSession(null)
          toast.error(msg)
          return
        }
        const data = res?.data ?? res ?? {}
        const uid = String(data.uid || '').trim()
        const qrText = String(data.qrcode || '').trim() || (uid ? `https://115.com/scan/dg-${uid}` : '')
        if (!uid || !qrText) {
          const msg = '115 接口未返回有效二维码会话，请检查网络后重试'
          setErrorMsg(msg)
          setSession(null)
          toast.error(msg)
          return
        }

        const dataUrl = await QRCode.toDataURL(qrText, {
          width: compact ? 156 : 184,
          margin: 2,
          color: { dark: '#0f172a', light: '#ffffff' },
        })
        if (!mountedRef.current || activeRunIdRef.current !== runId) return

        setSession({
          mode: targetMode,
          app: targetMode === 'cookie' ? targetApp : undefined,
          refId: uid,
          qrText,
          dataUrl,
          status: 'waiting',
          tip: '请打开手机 115 App 扫描二维码并点击「确认登录」',
        })

        // 立刻挂载长轮询（300ms），手机一扫秒级感知
        pollTimerRef.current = setTimeout(() => {
          void pollOnce(runId, targetMode, uid, targetMode === 'cookie' ? targetApp : undefined)
        }, 300)
      } catch (err) {
        if (!mountedRef.current || activeRunIdRef.current !== runId) return
        const msg = err instanceof Error ? err.message : '发起 115 授权请求失败'
        setErrorMsg(msg)
        setSession(null)
        toast.error(msg)
      } finally {
        if (mountedRef.current && activeRunIdRef.current === runId) {
          setLoading(false)
        }
      }
    },
    [compact, cookieApp, customAppId, openAuthPopup, pollOnce, stopPolling],
  )

  useEffect(() => {
    if (autoStart) {
      void startAuth(defaultMode, { app: cookieApp, openPopupNow: false })
    }
    // 仅在首次挂载或 defaultMode 变化且 autoStart 为 true 时自动准备会话
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoStart, defaultMode])

  const switchMode = (nextMode: Cloud115QrMode) => {
    setMode(nextMode)
    stopPolling()
    activeRunIdRef.current += 1
    setSession(null)
    setErrorMsg(null)
  }

  const copyAuthUrl = async (url: string) => {
    try {
      await navigator.clipboard.writeText(url)
      toast.success('已复制 115 授权链接')
    } catch {
      toast.info('当前浏览器不支持自动复制，请直接点击「打开 115 授权页」')
    }
  }

  const statusTone =
    session?.status === 'success'
      ? 'ok'
      : session?.status === 'scanned'
        ? 'warn'
        : session?.status === 'expired' || session?.status === 'error'
          ? 'err'
          : 'info'

  const statusLabel =
    session?.status === 'success'
      ? '已授权'
      : session?.status === 'scanned'
        ? '待手机确认'
        : session?.status === 'expired'
          ? '已过期'
          : session?.status === 'error'
            ? '授权异常'
            : mode === 'oauth'
              ? '等待确认'
              : '等待扫码'

  const primaryActionLabel =
    mode === 'oauth'
      ? session
        ? '重新发起'
        : '前往 115 授权'
      : session
        ? '刷新二维码'
        : '生成二维码'

  return (
    <div className="mp-well p-3.5 space-y-3">
      {/* 顶部控制行：三通道切换 + 通道参数 + 发起/刷新按钮 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 flex-wrap">
          <div className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px]">
            <button
              type="button"
              onClick={() => switchMode('oauth')}
              className={cn(
                'h-[24px] px-2.5 rounded-[5px] text-[11.5px] font-medium cursor-pointer transition-colors',
                mode === 'oauth'
                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)]'
                  : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
              )}
            >
              115 Open 授权
            </button>
            <button
              type="button"
              onClick={() => switchMode('cookie')}
              className={cn(
                'h-[24px] px-2.5 rounded-[5px] text-[11.5px] font-medium cursor-pointer transition-colors',
                mode === 'cookie'
                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)]'
                  : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
              )}
            >
              Cookie 扫码
            </button>
            <button
              type="button"
              onClick={() => switchMode('pkce')}
              className={cn(
                'h-[24px] px-2.5 rounded-[5px] text-[11.5px] font-medium cursor-pointer transition-colors',
                mode === 'pkce'
                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)]'
                  : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
              )}
            >
              PKCE 自建应用
            </button>
          </div>

          {mode === 'cookie' && (
            <div className="w-[140px]">
              <Select
                value={cookieApp}
                onValueChange={v => {
                  const nextApp = v as Cloud115CookieApp
                  setCookieApp(nextApp)
                  if (session && session.mode === 'cookie') {
                    void startAuth('cookie', { app: nextApp })
                  }
                }}
                options={COOKIE_APP_OPTIONS}
              />
            </div>
          )}

          {mode === 'pkce' && (
            <div className="w-[152px]">
              <Input
                value={customAppId}
                onChange={e => setCustomAppId(e.target.value)}
                placeholder="AppID (默认 100197847)"
                className="h-[28px] text-[11.5px] font-mono"
              />
            </div>
          )}
        </div>

        <Button
          type="button"
          size="xs"
          variant={session ? 'secondary' : 'primary'}
          loading={loading}
          onClick={() =>
            void startAuth(mode, {
              app: cookieApp,
              openPopupNow: mode === 'oauth',
              appId: customAppId,
            })
          }
        >
          {session ? (
            <RefreshCw className="h-3 w-3" />
          ) : mode === 'oauth' ? (
            <KeyRound className="h-3 w-3" />
          ) : (
            <QrCode className="h-3 w-3" />
          )}
          {primaryActionLabel}
        </Button>
      </div>

      {/* 授权舞台：固定最小高度容器，防止不同模式切换时弹窗高度跳动 */}
      <div className="rounded-lg bg-[var(--bg-surface)] border border-[var(--mp-hairline)] p-3 flex flex-col sm:flex-row items-center gap-3.5 min-h-[178px]">
        <div
          className={cn(
            'rounded-lg bg-white border border-[var(--border-subtle)] flex items-center justify-center shrink-0 overflow-hidden relative',
            compact ? 'w-[148px] h-[148px]' : 'w-[168px] h-[168px]',
          )}
        >
          {loading ? (
            <div className="flex flex-col items-center gap-1.5 text-slate-500">
              <Loader2 className="h-6 w-6 animate-spin text-[var(--accent-primary)]" />
              <span className="text-[11px]">{mode === 'oauth' ? '准备授权...' : '正在生成...'}</span>
            </div>
          ) : session?.dataUrl ? (
            <>
              <img
                src={session.dataUrl}
                alt={mode === 'oauth' ? '115 Open 授权二维码' : '115 授权二维码'}
                className={cn(
                  'w-full h-full object-contain transition-opacity',
                  (session.status === 'expired' || session.status === 'success' || session.status === 'error') &&
                    'opacity-25',
                )}
              />
              {session.status === 'success' && (
                <div className="absolute inset-0 flex flex-col items-center justify-center bg-white/85 text-emerald-600 gap-1">
                  <CheckCircle2 className="h-8 w-8" />
                  <span className="text-xs font-semibold">授权成功</span>
                </div>
              )}
              {(session.status === 'expired' || session.status === 'error') && (
                <button
                  type="button"
                  onClick={() =>
                    void startAuth(mode, {
                      app: cookieApp,
                      openPopupNow: mode === 'oauth',
                      appId: customAppId,
                    })
                  }
                  className="absolute inset-0 flex flex-col items-center justify-center bg-white/85 text-slate-700 hover:text-slate-950 gap-1 cursor-pointer"
                >
                  <RefreshCw className="h-6 w-6" />
                  <span className="text-[11.5px] font-medium">
                    {session.status === 'error' ? '点此重试' : '已过期，点此刷新'}
                  </span>
                </button>
              )}
            </>
          ) : (
            <div className="flex flex-col items-center justify-center text-slate-400 gap-1.5 px-3 text-center">
              {mode === 'oauth' ? (
                <>
                  <KeyRound className="h-8 w-8 opacity-60" />
                  <span className="text-[11px] leading-tight">点击「前往 115 授权」打开官方授权页</span>
                </>
              ) : (
                <>
                  <QrCode className="h-8 w-8 opacity-60" />
                  <span className="text-[11px] leading-tight">点击「生成二维码」开始扫码</span>
                </>
              )}
            </div>
          )}
        </div>

        <div className="flex-1 min-w-0 space-y-2 text-xs">
          <div className="flex items-center gap-2 flex-wrap">
            <span className="font-semibold text-[var(--fg-primary)]">
              {mode === 'oauth'
                ? '115 Open 官方 OAuth2 授权'
                : mode === 'cookie'
                  ? '115 多端 Cookie 扫码授权'
                  : '115 OpenAPI PKCE 设备码授权'}
            </span>
            {session && <Badge tone={statusTone}>{statusLabel}</Badge>}
          </div>

          {errorMsg ? (
            <div className="flex items-start gap-1.5 text-[var(--status-err)] text-[11.5px] leading-5">
              <XCircle className="h-3.5 w-3.5 mt-0.5 shrink-0" />
              <span>{errorMsg}</span>
            </div>
          ) : session ? (
            <p className="text-[12px] text-[var(--fg-secondary)] leading-5">{session.tip}</p>
          ) : (
            <p className="text-[11.5px] text-[var(--fg-muted)] leading-5">
              {mode === 'oauth'
                ? '推荐方式：通过官方 OAuth2 回调完成 115 Open 授权，自动获取可续期 Access / Refresh Token 并热生效。'
                : mode === 'cookie'
                  ? '通过 115 多端协议扫码获取独立 Cookie（支持网页/安卓/电视/支付宝端，降低互踢风险），确认后自动落库。'
                  : '适用于自申请的 115 开放平台 AppID 设备码扫码；若使用默认公用应用，请直接切换至「115 Open 授权」。'}
            </p>
          )}

          {mode === 'oauth' && session?.authUrl && session.status !== 'success' ? (
            <div className="flex items-center gap-2 flex-wrap pt-0.5">
              <Button
                type="button"
                size="xs"
                variant="primary"
                onClick={() => {
                  const ok = openAuthPopup(session.authUrl!)
                  if (!ok) {
                    window.open(session.authUrl!, '_blank', 'noopener,noreferrer')
                  }
                }}
              >
                <ExternalLink className="h-3 w-3" /> 打开 115 授权页
              </Button>
              <Button
                type="button"
                size="xs"
                variant="ghost"
                onClick={() => void copyAuthUrl(session.authUrl!)}
              >
                <Copy className="h-3 w-3" /> 复制授权链接
              </Button>
            </div>
          ) : (
            <div className="flex items-center gap-1.5 text-[11px] text-[var(--fg-muted)]">
              <Smartphone className="h-3.5 w-3.5 shrink-0" />
              <span>
                {mode === 'oauth'
                  ? '在 115 官方页面扫码/登录并点「允许授权」，本页自动回填保存'
                  : '打开 115 手机客户端 → 右上角扫一扫 → 手机确认后页面自动生效'}
              </span>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}

export function Cloud115QrModal({
  open,
  initialMode = 'oauth',
  onOpenChange,
  onAuthorized,
}: {
  open: boolean
  initialMode?: Cloud115QrMode
  onOpenChange: (open: boolean) => void
  onAuthorized?: () => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>115 网盘授权认证</DialogTitle>
          <DialogDescription>支持 115 Open 官方 OAuth2、多端 Cookie 与自建应用 PKCE 授权，完成后自动落库并热生效。</DialogDescription>
        </DialogHeader>
        <DialogBody>
          {open && (
            <Cloud115QrPanel
              key={initialMode}
              defaultMode={initialMode}
              autoStart
              onAuthorized={() => {
                onAuthorized?.()
              }}
            />
          )}
        </DialogBody>
        <DialogFooter>
          <Button size="sm" variant="primary" onClick={() => onOpenChange(false)}>
            完成
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
