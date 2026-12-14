import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { QueryClientContext } from '@tanstack/react-query'
import QRCode from 'qrcode'
import {
  Check,
  CheckCircle2,
  Clock,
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
  SegmentedControl,
  Select,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'

export type Cloud115QrMode = 'oauth' | 'cookie' | 'pkce'
export type Cloud115CookieApp = 'web' | 'android' | 'tv' | 'alipaymini'

export const COOKIE_APP_OPTIONS: Array<{ value: Cloud115CookieApp; label: string; shortLabel: string }> = [
  { value: 'web', label: '网页端 (Web)', shortLabel: '网页端' },
  { value: 'android', label: '安卓端 (Android)', shortLabel: '安卓端' },
  { value: 'tv', label: '电视端 (TV)', shortLabel: '电视端' },
  { value: 'alipaymini', label: '支付宝小程序', shortLabel: '支付宝小程序' },
]

export const COOKIE_APP_SHORT_LABELS: Record<Cloud115CookieApp, string> = {
  web: '网页端',
  android: '安卓端',
  tv: '电视端',
  alipaymini: '支付宝小程序',
}

export interface Cloud115ChannelStatusSnapshot {
  hasOpenAPI: boolean
  hasCookie: boolean
  userName?: string
  vipLevel?: string
  appId?: string
  cookieApps: Cloud115CookieApp[]
}

const COOKIE_APP_ORDER: Cloud115CookieApp[] = ['web', 'android', 'tv', 'alipaymini']

export function normalizeCloud115CookieApp(raw?: string | null): Cloud115CookieApp | null {
  const s = String(raw || '')
    .trim()
    .toLowerCase()
  if (s === 'web' || s === 'android' || s === 'tv' || s === 'alipaymini') return s
  return null
}

function unwrapSettingPayload(res: unknown): any {
  if (!res || typeof res !== 'object') return null
  const obj = res as Record<string, any>
  if (obj.data && typeof obj.data === 'object' && 'value' in obj.data) return obj.data.value
  if ('value' in obj) return obj.value
  return obj.data ?? null
}

export function extractCloud115CredentialMeta(credsRaw: unknown, storagesRaw?: unknown): {
  appId: string
  cookieApps: Cloud115CookieApp[]
} {
  const apps = new Set<Cloud115CookieApp>()
  let appId = ''

  const creds = credsRaw && typeof credsRaw === 'object' ? (credsRaw as Record<string, any>) : null
  if (creds) {
    const rawAppId = String(creds.openapi?.app_id || '').trim()
    if (rawAppId && !rawAppId.includes('******')) {
      appId = rawAppId
    }
    if (creds.cookies && typeof creds.cookies === 'object') {
      for (const [k, v] of Object.entries(creds.cookies as Record<string, unknown>)) {
        if (typeof v === 'string' && v.trim()) {
          const norm = normalizeCloud115CookieApp(k)
          if (norm) apps.add(norm)
        }
      }
    }
  }

  if (Array.isArray(storagesRaw)) {
    for (const item of storagesRaw) {
      if (!item || typeof item !== 'object') continue
      if (String((item as Record<string, any>).type || '').toLowerCase() !== 'u115') continue
      const cfg = (item as Record<string, any>).config
      if (!cfg || typeof cfg !== 'object') continue
      const stAppId = String((cfg as Record<string, any>).app_id || '').trim()
      if (!appId && stAppId && !stAppId.includes('******')) {
        appId = stAppId
      }
      const ck = String((cfg as Record<string, any>).cookie || (cfg as Record<string, any>).cookies || '').trim()
      if (ck) {
        const norm = normalizeCloud115CookieApp(String((cfg as Record<string, any>).cookie_app || 'web')) || 'web'
        apps.add(norm)
      }
    }
  }

  const orderedApps = COOKIE_APP_ORDER.filter(a => apps.has(a))
  return { appId, cookieApps: orderedApps }
}

function formatCountdown(totalSec: number): string {
  const clamped = Math.max(0, Math.floor(totalSec))
  const m = Math.floor(clamped / 60)
  const s = clamped % 60
  return `${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`
}

interface AuthSessionState {
  mode: Cloud115QrMode
  app?: Cloud115CookieApp
  refId: string // oauth=state, cookie/pkce=uid
  qrText: string
  authUrl?: string
  dataUrl: string
  status: 'waiting' | 'scanned' | 'success' | 'expired' | 'error'
  tip: string
  expiresAt: number
}

export function Cloud115QrPanel({
  defaultMode = 'oauth',
  autoStart = false,
  compact = false,
  channelStatus,
  onAuthorized,
}: {
  defaultMode?: Cloud115QrMode
  autoStart?: boolean
  compact?: boolean
  channelStatus?: Cloud115ChannelStatusSnapshot
  onAuthorized?: (info: { mode: Cloud115QrMode; app?: Cloud115CookieApp }) => void
}) {
  const queryClient = useContext(QueryClientContext)
  const [mode, setMode] = useState<Cloud115QrMode>(defaultMode)
  const [cookieApp, setCookieApp] = useState<Cloud115CookieApp>('web')
  const [customAppId, setCustomAppId] = useState('')
  const [loading, setLoading] = useState(false)
  const [session, setSession] = useState<AuthSessionState | null>(null)
  const [errorMsg, setErrorMsg] = useState<string | null>(null)
  const [nowMs, setNowMs] = useState(() => Date.now())

  const [fetchedStatus, setFetchedStatus] = useState<Cloud115ChannelStatusSnapshot | null>(null)
  const [optimisticPatch, setOptimisticPatch] = useState<{
    openAPI?: boolean
    cookie?: boolean
    addedApps: Cloud115CookieApp[]
  }>({ addedApps: [] })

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

  const refreshChannelStatus = useCallback(async () => {
    try {
      const [guardRes, credsRes] = await Promise.all([
        api.get<any>('cloud/guard').catch(() => null),
        api.get<any>('system/setting/Cloud115Credentials').catch(() => null),
      ])
      if (!mountedRef.current) return
      const guardPayload =
        guardRes && typeof guardRes === 'object' && 'data' in guardRes && guardRes.data && typeof guardRes.data === 'object'
          ? guardRes.data
          : guardRes
      const isValidGuard =
        guardPayload &&
        typeof guardPayload === 'object' &&
        (typeof guardPayload.has_openapi === 'boolean' ||
          typeof guardPayload.has_cookie === 'boolean' ||
          Boolean(guardPayload.account && typeof guardPayload.account === 'object'))
      const credsVal = unwrapSettingPayload(credsRes)
      const meta = extractCloud115CredentialMeta(credsVal)
      if (!isValidGuard && meta.cookieApps.length === 0 && !meta.appId) return

      setFetchedStatus({
        hasOpenAPI: Boolean(guardPayload?.has_openapi || guardPayload?.account?.has_openapi),
        hasCookie: Boolean(guardPayload?.has_cookie || guardPayload?.account?.has_cookie || meta.cookieApps.length > 0),
        userName: typeof guardPayload?.account?.user_name === 'string' ? guardPayload.account.user_name : undefined,
        vipLevel: typeof guardPayload?.account?.vip_level === 'string' ? guardPayload.account.vip_level : undefined,
        appId: meta.appId || undefined,
        cookieApps: meta.cookieApps,
      })
    } catch {
      // 状态总览拉取失败不影响扫码主流程
    }
  }, [])

  useEffect(() => {
    mountedRef.current = true
    void refreshChannelStatus()
    return () => {
      mountedRef.current = false
      activeRunIdRef.current += 1
      stopPolling()
    }
  }, [refreshChannelStatus, stopPolling])

  // 合并外部传入状态、内部拉取状态与扫码成功后的乐观状态
  const effectiveStatus = useMemo<Cloud115ChannelStatusSnapshot>(() => {
    const base = fetchedStatus || channelStatus || { hasOpenAPI: false, hasCookie: false, cookieApps: [] }
    const mergedApps = new Set<Cloud115CookieApp>([
      ...(channelStatus?.cookieApps || []),
      ...(fetchedStatus?.cookieApps || []),
      ...optimisticPatch.addedApps,
    ])
    return {
      hasOpenAPI: Boolean(optimisticPatch.openAPI || fetchedStatus?.hasOpenAPI || channelStatus?.hasOpenAPI),
      hasCookie: Boolean(optimisticPatch.cookie || fetchedStatus?.hasCookie || channelStatus?.hasCookie),
      userName: fetchedStatus?.userName || channelStatus?.userName || base.userName,
      vipLevel: fetchedStatus?.vipLevel || channelStatus?.vipLevel || base.vipLevel,
      appId: fetchedStatus?.appId || channelStatus?.appId || base.appId,
      cookieApps: COOKIE_APP_ORDER.filter(a => mergedApps.has(a)),
    }
  }, [channelStatus, fetchedStatus, optimisticPatch])

  // 二维码实时倒计时（仅在等待扫码 / 已扫码待确认阶段运转）
  useEffect(() => {
    if (!session || (session.status !== 'waiting' && session.status !== 'scanned')) return
    setNowMs(Date.now())
    const timer = window.setInterval(() => {
      const now = Date.now()
      setNowMs(now)
      if (now >= session.expiresAt) {
        stopPolling()
        activeRunIdRef.current += 1
        setSession(prev =>
          prev && (prev.status === 'waiting' || prev.status === 'scanned')
            ? {
                ...prev,
                status: 'expired',
                tip: prev.mode === 'oauth' ? '授权会话已超时，请重新发起' : '二维码已过期，请刷新重新生成',
              }
            : prev,
        )
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [session, stopPolling])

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

  const invalidateAllCloudQueries = useCallback(() => {
    if (!queryClient) return
    void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
    void queryClient.invalidateQueries({ queryKey: ['cloud', 'credentials'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
    void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
    void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
  }, [queryClient])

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
          // 即时乐观更新顶部双通道状态徽章与 Tab 绿点
          setOptimisticPatch(prev => ({
            openAPI: prev.openAPI || currentMode === 'oauth' || currentMode === 'pkce',
            cookie: prev.cookie || currentMode === 'cookie',
            addedApps:
              currentMode === 'cookie' && app && !prev.addedApps.includes(app)
                ? [...prev.addedApps, app]
                : prev.addedApps,
          }))
          toast.success(
            currentMode === 'oauth'
              ? '115 Open 授权成功，令牌已自动保存并热生效'
              : currentMode === 'pkce'
                ? '115 自建应用（PKCE）授权成功，令牌已生效'
                : '115 Cookie 扫码成功，凭证已生效',
          )
          void refreshChannelStatus()
          invalidateAllCloudQueries()
          onAuthorized?.({ mode: currentMode, app })
          return
        }
        if (code === -1 || code === -2) {
          setSession(prev =>
            prev
              ? {
                  ...prev,
                  status: 'expired',
                  tip: tip || (currentMode === 'oauth' ? '授权会话已过期，请重新发起' : '二维码已过期或已取消，请刷新重试'),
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
                      ? '请在 115 授权页完成登录并允许授权'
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
    [closePopup, invalidateAllCloudQueries, onAuthorized, refreshChannelStatus],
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
            width: compact ? 152 : 176,
            margin: 1,
            color: { dark: '#0f172a', light: '#ffffff' },
          })
          if (!mountedRef.current || activeRunIdRef.current !== runId) return

          let opened = false
          if (opts?.openPopupNow) {
            opened = openAuthPopup(authUrl)
          }

          const ttlSec = Number(data.expires_in) > 30 && Number(data.expires_in) <= 1800 ? Number(data.expires_in) : 300
          setSession({
            mode: 'oauth',
            refId: state,
            qrText: authUrl,
            authUrl,
            dataUrl,
            status: 'waiting',
            tip: opened ? '已弹出 115 官方授权页，允许授权后自动生效' : '点击下方打开授权页，或用手机扫码授权',
            expiresAt: Date.now() + ttlSec * 1000,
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
          width: compact ? 152 : 176,
          margin: 1,
          color: { dark: '#0f172a', light: '#ffffff' },
        })
        if (!mountedRef.current || activeRunIdRef.current !== runId) return

        const ttlSec = Number(data.expires_in) > 30 && Number(data.expires_in) <= 1800 ? Number(data.expires_in) : 180
        setSession({
          mode: targetMode,
          app: targetMode === 'cookie' ? targetApp : undefined,
          refId: uid,
          qrText,
          dataUrl,
          status: 'waiting',
          tip: '打开手机 115 App 扫码并点击「确认登录」',
          expiresAt: Date.now() + ttlSec * 1000,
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
    setLoading(false)
    setSession(null)
    setErrorMsg(null)
  }

  const copyAuthUrl = async (url: string) => {
    const ok = await copyTextToClipboard(url)
    if (ok) {
      toast.success('已复制 115 授权链接')
    } else {
      toast.info('当前浏览器不支持自动复制，请直接点击「打开授权页」')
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

  const remainingSec =
    session && (session.status === 'waiting' || session.status === 'scanned')
      ? Math.max(0, Math.ceil((session.expiresAt - nowMs) / 1000))
      : null

  const cookieAppsSummary =
    effectiveStatus.cookieApps.length > 0
      ? effectiveStatus.cookieApps.map(a => COOKIE_APP_SHORT_LABELS[a]).join(' / ')
      : ''

  const triggerStart = () =>
    void startAuth(mode, {
      app: cookieApp,
      openPopupNow: mode === 'oauth',
      appId: customAppId,
    })

  const qrBoxSize = compact ? 'w-[148px] h-[148px]' : 'w-[168px] h-[168px]'

  return (
    <div className="space-y-3">
      {/* 顶部双通道登录状态总览条：一眼看清 OpenAPI 与 Cookie 各自登录态 */}
      <div className="mp-well px-3 py-2 flex flex-wrap items-center justify-between gap-2 text-xs">
        <div className="flex items-center gap-2 flex-wrap">
          <span
            className={cn(
              'inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-[11px] font-medium leading-5',
              effectiveStatus.hasOpenAPI
                ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
            )}
          >
            <span
              className={cn(
                'h-1.5 w-1.5 rounded-full shrink-0',
                effectiveStatus.hasOpenAPI ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
              )}
            />
            <span>
              OpenAPI：
              {effectiveStatus.hasOpenAPI ? (
                <>
                  已登录
                  {effectiveStatus.userName ? (
                    <span className="mp-privacy"> · {effectiveStatus.userName}</span>
                  ) : null}
                </>
              ) : (
                '未授权'
              )}
            </span>
          </span>

          <span
            className={cn(
              'inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-[11px] font-medium leading-5',
              effectiveStatus.hasCookie
                ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                : 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
            )}
          >
            <span
              className={cn(
                'h-1.5 w-1.5 rounded-full shrink-0',
                effectiveStatus.hasCookie ? 'bg-[var(--status-ok)]' : 'bg-[var(--status-warn)]',
              )}
            />
            <span>
              Cookie：
              {effectiveStatus.hasCookie
                ? `已登录${cookieAppsSummary ? ` (${cookieAppsSummary})` : ''}`
                : '未登录'}
            </span>
          </span>
        </div>

        {effectiveStatus.vipLevel && (
          <Badge tone="info" className="text-[11px]">
            {effectiveStatus.vipLevel}
          </Badge>
        )}
      </div>

      {/* 通道切换控制行：三通道 Tab 自带翠绿已登录状态点 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 flex-wrap">
          <SegmentedControl
            size="sm"
            roleMode="tab"
            ariaLabel="115 授权方式"
            value={mode}
            onValueChange={switchMode}
            options={[
              {
                value: 'oauth' as const,
                label: '115 Open 授权',
                extra: effectiveStatus.hasOpenAPI ? (
                  <span
                    className="inline-flex h-3.5 w-3.5 items-center justify-center rounded-full bg-[var(--status-ok-soft)] text-[var(--status-ok)]"
                    title="该通道已登录"
                  >
                    <Check className="h-2.5 w-2.5 stroke-[3]" />
                  </span>
                ) : undefined,
              },
              {
                value: 'cookie' as const,
                label: 'Cookie 扫码',
                extra: effectiveStatus.hasCookie ? (
                  <span
                    className="inline-flex h-3.5 w-3.5 items-center justify-center rounded-full bg-[var(--status-ok-soft)] text-[var(--status-ok)]"
                    title="该通道已登录"
                  >
                    <Check className="h-2.5 w-2.5 stroke-[3]" />
                  </span>
                ) : undefined,
              },
              {
                value: 'pkce' as const,
                label: '自建应用扫码（PKCE）',
                extra: effectiveStatus.hasOpenAPI ? (
                  <span
                    className="inline-flex h-3.5 w-3.5 items-center justify-center rounded-full bg-[var(--status-ok-soft)] text-[var(--status-ok)]"
                    title="该通道已登录"
                  >
                    <Check className="h-2.5 w-2.5 stroke-[3]" />
                  </span>
                ) : undefined,
              },
            ]}
          />

          {mode === 'cookie' && (
            <div className="w-[144px]">
              <Select
                aria-label="115 Cookie 终端类型"
                value={cookieApp}
                onValueChange={v => {
                  const nextApp = v as Cloud115CookieApp
                  setCookieApp(nextApp)
                  if (session && session.mode === 'cookie') {
                    void startAuth('cookie', { app: nextApp })
                  }
                }}
                options={COOKIE_APP_OPTIONS.map(o => ({ value: o.value, label: o.label }))}
              />
            </div>
          )}

          {mode === 'pkce' && (
            <div className="w-[156px]">
              <Input
                value={customAppId}
                onChange={e => setCustomAppId(e.target.value)}
                placeholder="AppID（默认公用）"
                aria-label="115 自建应用 AppID"
                className="h-[28px] text-xs font-mono"
              />
            </div>
          )}
        </div>

        {/* 仅在已生成会话时显示刷新按钮，未生成时主按钮聚焦在扫码框内避免视觉重复 */}
        {session && (
          <Button type="button" size="xs" variant="secondary" loading={loading} onClick={triggerStart}>
            <RefreshCw className="h-3 w-3" />
            {mode === 'oauth' ? '重新发起' : '刷新二维码'}
          </Button>
        )}
      </div>

      {/* 授权舞台：无框凹槽容器，固定最小高度避免模式切换抖动 */}
      <div className="mp-well rounded-xl p-3.5 flex flex-col sm:flex-row items-center gap-4 min-h-[192px]">
        {loading ? (
          <div
            className={cn(
              qrBoxSize,
              'rounded-xl border border-dashed border-[var(--border-hairline)] bg-[var(--bg-surface)] flex flex-col items-center justify-center gap-2 shrink-0 text-[var(--fg-muted)]',
            )}
          >
            <Loader2 className="h-6 w-6 animate-spin text-[var(--accent-text)]" />
            <span className="text-xs">{mode === 'oauth' ? '正在准备授权...' : '正在生成二维码...'}</span>
          </div>
        ) : session?.dataUrl ? (
          <div
            className={cn(
              qrBoxSize,
              'rounded-xl bg-white p-2 flex items-center justify-center shrink-0 overflow-hidden relative mp-anim-fade-in',
            )}
          >
            <img
              src={session.dataUrl}
              alt={mode === 'oauth' ? '115 Open 授权二维码' : '115 授权二维码'}
              className={cn(
                'w-full h-full object-contain transition-opacity duration-200',
                (session.status === 'expired' || session.status === 'success' || session.status === 'error') &&
                  'opacity-20',
              )}
            />
            {session.status === 'success' && (
              <div className="absolute inset-0 flex flex-col items-center justify-center bg-white/90 text-emerald-600 gap-1">
                <CheckCircle2 className="h-8 w-8" />
                <span className="text-xs font-semibold">授权成功</span>
              </div>
            )}
            {(session.status === 'expired' || session.status === 'error') && (
              <button
                type="button"
                onClick={triggerStart}
                className="absolute inset-0 flex flex-col items-center justify-center bg-white/90 text-slate-700 hover:text-slate-950 gap-1.5 cursor-pointer"
              >
                <RefreshCw className="h-6 w-6" />
                <span className="text-xs font-medium">
                  {session.status === 'error' ? '点此重试' : '已过期，点此刷新'}
                </span>
              </button>
            )}
          </div>
        ) : (
          <div
            className={cn(
              qrBoxSize,
              'rounded-xl border border-dashed border-[var(--border-strong)] bg-[var(--surface-recessed)] flex flex-col items-center justify-center gap-2.5 px-3 text-center shrink-0 transition-colors hover:border-[var(--accent-primary)]/50',
            )}
          >
            <div className="h-10 w-10 rounded-full bg-[var(--tile-bg)] text-[var(--accent-text)] flex items-center justify-center">
              {mode === 'oauth' ? <KeyRound className="h-5 w-5" /> : <QrCode className="h-5 w-5" />}
            </div>
            <Button type="button" size="xs" variant="primary" loading={loading} onClick={triggerStart}>
              {mode === 'oauth' ? '前往 115 授权' : '生成二维码'}
            </Button>
          </div>
        )}

        <div className="flex-1 min-w-0 space-y-2.5 text-xs">
          <div className="flex items-center gap-2 flex-wrap">
            <span className="text-[13.5px] font-semibold text-[var(--fg-primary)]">
              {mode === 'oauth'
                ? '115 Open 官方授权'
                : mode === 'cookie'
                  ? `多端 Cookie 扫码（${COOKIE_APP_SHORT_LABELS[cookieApp]}）`
                  : '自建应用扫码（PKCE）'}
            </span>
            {session && <Badge tone={statusTone}>{statusLabel}</Badge>}
            {remainingSec !== null && (
              <span className="inline-flex items-center gap-1 rounded-md bg-[var(--tile-bg)] px-1.5 py-0.5 text-[11px] tabular-nums text-[var(--fg-secondary)]">
                <Clock className="h-3 w-3 text-[var(--fg-muted)]" />
                {formatCountdown(remainingSec)}
              </span>
            )}
          </div>

          {errorMsg ? (
            <div className="flex items-start gap-1.5 text-[var(--status-err)] text-xs leading-5">
              <XCircle className="h-3.5 w-3.5 mt-0.5 shrink-0" />
              <span>{errorMsg}</span>
            </div>
          ) : session ? (
            <p className="text-[12px] text-[var(--fg-secondary)] leading-5">{session.tip}</p>
          ) : (
            <p className="text-[12px] text-[var(--fg-secondary)] leading-5">
              {mode === 'oauth'
                ? '官方 OAuth2 通道，负责稳定上传与目录同步，令牌支持自动续期。'
                : mode === 'cookie'
                  ? '302 极速直链主通道，支持按终端独立扫码登录，互不挤占。'
                  : '适用于自建 115 开放平台 AppID 的设备码授权，留空则使用默认应用。'}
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
                <Copy className="h-3 w-3" /> 复制链接
              </Button>
            </div>
          ) : (
            <div className="flex items-center gap-1.5 text-[11px] text-[var(--fg-muted)]">
              <Smartphone className="h-3.5 w-3.5 shrink-0" />
              <span>
                {mode === 'oauth'
                  ? '完成官方页授权或手机扫码后，凭证将自动落库并热生效，无需额外点击保存'
                  : '115 手机客户端扫一扫确认登录，凭证将自动落库并热生效，无需额外点击保存'}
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
  autoStart = false,
  channelStatus,
  onOpenChange,
  onAuthorized,
}: {
  open: boolean
  initialMode?: Cloud115QrMode
  autoStart?: boolean
  channelStatus?: Cloud115ChannelStatusSnapshot
  onOpenChange: (open: boolean) => void
  onAuthorized?: () => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>115 双通道授权管理</DialogTitle>
          <DialogDescription>分别管理 OpenAPI（上传/同步）与 Cookie（302 直链）通道凭证，授权后立即热生效。</DialogDescription>
        </DialogHeader>
        <DialogBody>
          {open && (
            <Cloud115QrPanel
              key={initialMode}
              defaultMode={initialMode}
              autoStart={autoStart}
              channelStatus={channelStatus}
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
