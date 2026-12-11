import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Camera,
  ChevronRight,
  Copy,
  Fingerprint,
  KeyRound,
  LogOut,
  MessageSquare,
  Palette,
  Plus,
  RotateCcw,
  Save,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Smartphone,
  Trash2,
  User as UserIcon,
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
  EmptyState,
  Input,
  Label,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { McpApiKeyItem, PasskeyItem } from '@/lib/api/types'
import { useAuthStore, type CurrentUser } from '@/stores/authStore'
import { useUIStore } from '@/stores/uiStore'
import { QrCodeSvg } from './QrCodeSvg'

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: any
}

function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

function isIpHostname(hostname: string): boolean {
  if (!hostname) return false
  const cleaned = hostname.replace(/^\[|\]$/g, '')
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(cleaned)) return true
  return cleaned.includes(':')
}

function base64UrlToUint8Array(base64url: string): Uint8Array {
  const padded = base64url.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (base64url.length % 4)) % 4)
  const raw = window.atob(padded)
  const out = new Uint8Array(raw.length)
  for (let i = 0; i < raw.length; i++) {
    out[i] = raw.charCodeAt(i)
  }
  return out
}

function bufferToBase64Url(buf: ArrayBuffer | Uint8Array): string {
  const bytes = buf instanceof Uint8Array ? buf : new Uint8Array(buf)
  let binary = ''
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i])
  }
  return window.btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')
}

type MfaPasswordAction =
  | { kind: 'disable-otp' }
  | { kind: 'delete-passkey'; passkey: PasskeyItem }

export default function ProfilePage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore(s => s.user)
  const setUser = useAuthStore(s => s.setUser)
  const resetSession = useAuthStore(s => s.resetSession)
  const setCustomizerOpen = useUIStore(s => s.setCustomizerOpen)
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  const [nickname, setNickname] = useState(user?.nickname || user?.settings?.nickname || user?.name || '')
  const [email, setEmail] = useState(user?.email || '')
  const [wechatUserId, setWechatUserId] = useState(String(user?.settings?.wechat_userid || ''))
  const [telegramUserId, setTelegramUserId] = useState(String(user?.settings?.telegram_userid || ''))
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')

  // MCP 个人令牌弹窗
  const [createKeyOpen, setCreateKeyOpen] = useState(false)
  const [keyName, setKeyName] = useState('')
  const [expiresDays, setExpiresDays] = useState('90')
  const [createdPlainKey, setCreatedPlainKey] = useState<string | null>(null)
  const [revokeTarget, setRevokeTarget] = useState<McpApiKeyItem | null>(null)

  // OTP 弹窗
  const [otpOpen, setOtpOpen] = useState(false)
  const [otpSecret, setOtpSecret] = useState('')
  const [otpUri, setOtpUri] = useState('')
  const [otpCode, setOtpCode] = useState('')

  // WebAuthn Passkey 注册弹窗
  const [passkeyDialogOpen, setPasskeyDialogOpen] = useState(false)
  const [passkeyName, setPasskeyName] = useState('')
  const [passkeyRegistering, setPasskeyRegistering] = useState(false)

  // 关闭 OTP / 删除 Passkey 密码确认弹窗
  const [mfaConfirmAction, setMfaConfirmAction] = useState<MfaPasswordAction | null>(null)
  const [mfaConfirmPassword, setMfaConfirmPassword] = useState('')

  // 退出确认弹窗
  const [logoutOpen, setLogoutOpen] = useState(false)

  // 拉取最新用户信息
  const currentUserQ = useQuery({
    queryKey: ['user', 'current'],
    queryFn: () => api.get<CurrentUser>('user/current'),
  })

  useEffect(() => {
    const u = currentUserQ.data
    if (!u) return
    setUser(u)
    setNickname(u.nickname || (typeof u.settings?.nickname === 'string' ? u.settings.nickname : '') || u.name || '')
    setEmail(u.email || '')
    setWechatUserId(typeof u.settings?.wechat_userid === 'string' ? u.settings.wechat_userid : '')
    setTelegramUserId(typeof u.settings?.telegram_userid === 'string' ? u.settings.telegram_userid : '')
  }, [currentUserQ.data, setUser])

  const mcpKeysQ = useQuery({
    queryKey: ['mcp', 'keys'],
    queryFn: async () => {
      const res = await api.get<McpApiKeyItem[]>('mcp/keys')
      return Array.isArray(res) ? res : []
    },
  })

  const passkeysQ = useQuery({
    queryKey: ['mfa', 'passkey', 'list'],
    queryFn: async () => {
      const res = await api.get<PasskeyItem[] | { data?: PasskeyItem[] }>('mfa/passkey/list')
      if (Array.isArray(res)) return res
      return Array.isArray(res?.data) ? res.data : []
    },
  })

  const envQ = useQuery({
    queryKey: ['system', 'env', 'api-token'],
    queryFn: async () => {
      try {
        const res = await api.get<{ data?: Record<string, any> }>('system/env', { reveal: 'tokens' })
        return res?.data || {}
      } catch {
        return {}
      }
    },
    enabled: Boolean(user?.is_superuser),
  })

  const saveProfileMut = useMutation({
    mutationFn: async () => {
      if (newPassword) {
        if (newPassword.length < 8) {
          throw new Error('新密码长度至少为 8 位')
        }
        if (newPassword !== confirmPassword) {
          throw new Error('两次输入的新密码不一致')
        }
        if (!currentPassword) {
          throw new Error('修改密码时请先输入当前登录密码')
        }
      }
      const existingSettings =
        activeUser?.settings && typeof activeUser.settings === 'object' ? { ...activeUser.settings } : {}
      const payload: Record<string, unknown> = {
        nickname: nickname.trim() || undefined,
        email: email.trim(),
        settings: {
          ...existingSettings,
          nickname: nickname.trim(),
          wechat_userid: wechatUserId.trim(),
          telegram_userid: telegramUserId.trim(),
        },
      }
      if (newPassword) {
        payload.password = newPassword
        payload.current_password = currentPassword
      }
      return api.put<{ success?: boolean; message?: string }>('user/current', payload)
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '更新失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(newPassword ? '密码与个人资料已更新，请重新登录' : '个人资料已更新')
      const hadPwd = Boolean(newPassword)
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      void queryClient.invalidateQueries({ queryKey: ['user', 'current'] })
      if (hadPwd) {
        resetSession()
        navigate('/login', { replace: true })
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '更新失败'),
  })

  const uploadAvatarMut = useMutation({
    mutationFn: (file: File) => {
      const form = new FormData()
      form.append('file', file)
      return api.post<ApiWriteResult>('user/current/avatar', form)
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '上传头像失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('头像已更新')
      void queryClient.invalidateQueries({ queryKey: ['user', 'current'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '上传头像失败'),
  })

  const resetAvatarMut = useMutation({
    mutationFn: () => api.put<ApiWriteResult>('user/current', { avatar: '' }),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '重置头像失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已恢复默认头像')
      void queryClient.invalidateQueries({ queryKey: ['user', 'current'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重置头像失败'),
  })

  const createMcpKeyMut = useMutation({
    mutationFn: () =>
      api.post<(McpApiKeyItem & { api_key?: string }) & ApiWriteResult>('mcp/keys', {
        name: keyName.trim(),
        expires_days: expiresDays ? Number(expiresDays) : null,
      }),
    onSuccess: data => {
      const errMsg = getApiFailureMessage(data, '签发令牌失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      if (data.api_key) setCreatedPlainKey(data.api_key)
      setKeyName('')
      void queryClient.invalidateQueries({ queryKey: ['mcp', 'keys'] })
      toast.success('已签发 mpm_ 个人 MCP 令牌，请立即复制保存')
    },
    onError: err => toast.error(err instanceof Error ? err.message : '签发令牌失败'),
  })

  const revokeMcpKeyMut = useMutation({
    mutationFn: (keyId: string) => api.delete<ApiWriteResult>(`mcp/keys/${encodeURIComponent(keyId)}`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '吊销令牌失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已吊销该令牌')
      setRevokeTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['mcp', 'keys'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '吊销失败'),
  })

  const generateOtpMut = useMutation({
    mutationFn: () =>
      api.post<
        ApiWriteResult & { secret?: string; uri?: string; data?: { secret?: string; uri?: string } }
      >('mfa/otp/generate'),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '生成 OTP 密钥失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      const d = res?.data || res
      setOtpSecret(d?.secret || '')
      setOtpUri(d?.uri || '')
      setOtpCode('')
      setOtpOpen(true)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '生成 OTP 密钥失败'),
  })

  const verifyOtpMut = useMutation({
    mutationFn: () => {
      const cleanCode = otpCode.trim()
      return api.post<ApiWriteResult>('mfa/otp/verify', {
        uri: otpUri,
        otpPassword: cleanCode,
        code: cleanCode,
      })
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '验证码无效')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已开启 OTP 双重验证')
      setOtpOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['user', 'current'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '验证失败'),
  })

  const disableOtpMut = useMutation({
    mutationFn: (password: string) => api.post<ApiWriteResult>('mfa/otp/disable', { password }),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '关闭 OTP 失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已停用 OTP 双重验证')
      setMfaConfirmAction(null)
      setMfaConfirmPassword('')
      void queryClient.invalidateQueries({ queryKey: ['user', 'current'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '关闭 OTP 失败'),
  })

  const deletePasskeyMut = useMutation({
    mutationFn: ({ id, password }: { id: number; password: string }) =>
      api.post<ApiWriteResult>('mfa/passkey/delete', { passkey_id: id, id, password }),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '移除 Passkey 失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('已移除 Passkey 设备')
      setMfaConfirmAction(null)
      setMfaConfirmPassword('')
      void queryClient.invalidateQueries({ queryKey: ['mfa', 'passkey'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '移除失败'),
  })

  // WebAuthn 浏览器环境检测（禁止裸 IP、需安全上下文且支持 PublicKeyCredential）
  const passkeyEnvError = useMemo(() => {
    if (typeof window === 'undefined') return ''
    if (isIpHostname(window.location.hostname)) {
      return '当前通过裸 IP 地址访问，WebAuthn 规范要求使用域名或 localhost 才能注册通行密钥'
    }
    if (!window.isSecureContext) {
      return '当前页面非安全上下文（需 HTTPS 或 localhost），浏览器禁止调用 WebAuthn 接口'
    }
    if (typeof window.PublicKeyCredential === 'undefined' || !navigator.credentials?.create) {
      return '当前浏览器不支持 WebAuthn / Passkey 通行密钥'
    }
    return ''
  }, [])

  const registerPasskey = async () => {
    if (passkeyRegistering) return
    const trimmedName = passkeyName.trim()
    if (!trimmedName) {
      toast.error('请输入通行密钥设备名称')
      return
    }
    if (passkeyEnvError) {
      toast.error(passkeyEnvError)
      return
    }
    setPasskeyRegistering(true)
    try {
      const startRes = await api.post<ApiWriteResult>('mfa/passkey/register/start', { name: trimmedName })
      const startErr = getApiFailureMessage(startRes, '获取 Passkey 注册挑战失败')
      if (startErr || !startRes?.data) {
        toast.error(startErr || '获取 Passkey 注册挑战失败')
        return
      }
      const transactionToken = String(startRes.data.transaction_token || '')
      const rawOptions = startRes.data.options
      const pubOpts = typeof rawOptions === 'string' ? JSON.parse(rawOptions) : rawOptions
      if (!pubOpts || !pubOpts.challenge || !pubOpts.user?.id) {
        toast.error('服务端返回的 WebAuthn 注册参数无效')
        return
      }

      const creationOptions: PublicKeyCredentialCreationOptions = {
        ...pubOpts,
        challenge: base64UrlToUint8Array(String(pubOpts.challenge)),
        user: {
          ...pubOpts.user,
          id: base64UrlToUint8Array(String(pubOpts.user.id)),
        },
        excludeCredentials: Array.isArray(pubOpts.excludeCredentials)
          ? pubOpts.excludeCredentials.map((cred: { id: string; type?: string; transports?: AuthenticatorTransport[] }) => ({
              ...cred,
              type: 'public-key' as const,
              id: base64UrlToUint8Array(String(cred.id)),
            }))
          : undefined,
      }

      const credential = (await navigator.credentials.create({
        publicKey: creationOptions,
      })) as PublicKeyCredential | null

      if (!credential) {
        toast.error('已取消 Passkey 注册')
        return
      }

      const attResp = credential.response as AuthenticatorAttestationResponse
      // 优先提取 SPKI 公钥（与 Go 后端 x509.ParsePKIXPublicKey 验签完全契合）
      const spkiBuf = typeof attResp.getPublicKey === 'function' ? attResp.getPublicKey() : null
      const credentialPayload = {
        id: credential.id,
        rawId: bufferToBase64Url(credential.rawId),
        type: credential.type,
        response: {
          clientDataJSON: bufferToBase64Url(attResp.clientDataJSON),
          attestationObject: bufferToBase64Url(attResp.attestationObject),
          ...(spkiBuf ? { publicKey: bufferToBase64Url(spkiBuf) } : {}),
          transports: typeof attResp.getTransports === 'function' ? attResp.getTransports() : [],
        },
      }

      const finishRes = await api.post<ApiWriteResult>('mfa/passkey/register/finish', {
        transaction_token: transactionToken,
        name: trimmedName,
        credential: credentialPayload,
      })
      const finishErr = getApiFailureMessage(finishRes, '保存 Passkey 失败')
      if (finishErr) {
        toast.error(finishErr)
        return
      }
      toast.success(`已成功注册通行密钥「${trimmedName}」`)
      setPasskeyName('')
      setPasskeyDialogOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['mfa', 'passkey'] })
    } catch (err: unknown) {
      const e = err as { name?: string; message?: string }
      if (e?.name === 'NotAllowedError') {
        toast.error('Passkey 注册已取消或操作超时')
      } else if (e?.name === 'InvalidStateError') {
        toast.error('当前设备已注册过该账号的通行密钥')
      } else if (e?.name === 'SecurityError') {
        toast.error('当前域名与 WebAuthn RP ID 安全校验不匹配')
      } else if (e?.name === 'NotSupportedError') {
        toast.error('当前设备不支持所需的 ES256 公钥算法')
      } else {
        toast.error(e?.message || 'Passkey 注册失败')
      }
    } finally {
      setPasskeyRegistering(false)
    }
  }

  const openDisableOtpConfirm = () => {
    setMfaConfirmPassword('')
    setMfaConfirmAction({ kind: 'disable-otp' })
  }

  const openDeletePasskeyConfirm = (pk: PasskeyItem) => {
    setMfaConfirmPassword('')
    setMfaConfirmAction({ kind: 'delete-passkey', passkey: pk })
  }

  const submitMfaPasswordConfirm = () => {
    if (!mfaConfirmAction) return
    if (!mfaConfirmPassword) {
      toast.error('请输入当前登录密码')
      return
    }
    if (mfaConfirmAction.kind === 'disable-otp') {
      disableOtpMut.mutate(mfaConfirmPassword)
    } else {
      deletePasskeyMut.mutate({ id: mfaConfirmAction.passkey.id, password: mfaConfirmPassword })
    }
  }

  const activeUser = currentUserQ.data || user
  const displayName =
    activeUser?.nickname ||
    (typeof activeUser?.settings?.nickname === 'string' ? activeUser.settings.nickname : '') ||
    activeUser?.name ||
    'admin'
  const avatarInitial = displayName.trim().slice(0, 1).toUpperCase() || 'A'
  const [avatarFailed, setAvatarFailed] = useState(false)
  useEffect(() => {
    setAvatarFailed(false)
  }, [activeUser?.avatar])
  const mcpKeys = mcpKeysQ.data || []
  const passkeys = passkeysQ.data || []
  const apiTokenValue = typeof envQ.data?.API_TOKEN === 'string' ? envQ.data.API_TOKEN : ''
  const mcpEndpoint = typeof window !== 'undefined' ? `${window.location.origin}/api/v1/mcp` : '/api/v1/mcp'

  const handleAvatarFileChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (file.size > 2 * 1024 * 1024) {
      toast.warning('头像图片不能超过 2MB')
      return
    }
    uploadAvatarMut.mutate(file)
  }

  return (
    <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
      {/* ==================== 左 4 列：用户资料卡 ==================== */}
      <div className="lg:col-span-4 mp-card overflow-hidden">
        <div className="p-5 flex flex-col items-center text-center">
          {/* 96px 圆形头像 */}
          <div className="relative group">
            <div className="h-[96px] w-[96px] rounded-full overflow-hidden border-2 border-[var(--border-strong)] bg-[var(--accent-soft)] flex items-center justify-center">
              {activeUser?.avatar && !avatarFailed ? (
                <img
                  src={activeUser.avatar}
                  alt={displayName}
                  onError={() => setAvatarFailed(true)}
                  className="h-full w-full object-cover"
                />
              ) : (
                <span className="text-[32px] font-semibold text-[var(--accent-primary)] select-none">
                  {avatarInitial}
                </span>
              )}
            </div>
            <button
              type="button"
              onClick={() => fileInputRef.current?.click()}
              title="上传新头像"
              className="absolute right-0 bottom-0 h-7 w-7 rounded-full bg-[var(--accent-primary)] text-white border-2 border-[var(--bg-surface)] inline-flex items-center justify-center hover:brightness-110 transition-all cursor-pointer"
            >
              <Camera className="h-3.5 w-3.5" />
            </button>
            <input
              ref={fileInputRef}
              type="file"
              accept="image/png,image/jpeg,image/webp,image/gif"
              onChange={handleAvatarFileChange}
              className="hidden"
            />
          </div>

          <h2 className="mt-3.5 text-[17px] font-semibold text-[var(--fg-primary)]">{displayName}</h2>
          <div className="mt-1 flex items-center justify-center gap-1.5 flex-wrap">
            <span className="text-xs font-mono text-[var(--fg-muted)]">@{activeUser?.name || 'admin'}</span>
            {activeUser?.is_superuser ? (
              <Badge tone="accent">
                <ShieldCheck className="h-3 w-3" />
                超级管理员
              </Badge>
            ) : (
              <Badge tone="neutral">普通成员</Badge>
            )}
          </div>

          {/* 头像操作按钮组 */}
          <div className="mt-4 flex items-center gap-2">
            <Button
              size="xs"
              variant="secondary"
              loading={uploadAvatarMut.isPending}
              onClick={() => fileInputRef.current?.click()}
            >
              上传头像
            </Button>
            {activeUser?.avatar && (
              <Button
                size="xs"
                variant="ghost"
                loading={resetAvatarMut.isPending}
                onClick={() => resetAvatarMut.mutate()}
              >
                <RotateCcw className="h-3 w-3" />
                恢复默认
              </Button>
            )}
          </div>
          <p className="mt-2 text-[11px] text-[var(--fg-muted)]">支持 PNG / JPG / WebP，最大 2MB</p>
        </div>

        {/* 账号安全概览 */}
        <div className="px-4 py-3.5 border-t border-[var(--mp-hairline)] space-y-1.5">
          <div className="text-[11.5px] font-medium text-[var(--fg-muted)] px-1 pb-1">账号安全与令牌</div>

          <button
            type="button"
            onClick={() => (activeUser?.is_otp ? openDisableOtpConfirm() : generateOtpMut.mutate())}
            className="mp-tile w-full px-3 py-2.5 flex items-center justify-between gap-2.5 text-left cursor-pointer"
          >
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-[30px] w-[30px] rounded-lg bg-[var(--status-ok-soft)] text-[var(--status-ok)] inline-flex items-center justify-center shrink-0">
                <Smartphone className="h-4 w-4" />
              </span>
              <div className="min-w-0">
                <div className="text-[13px] font-medium text-[var(--fg-primary)]">身份验证器 (OTP)</div>
                <div className="text-[11px] text-[var(--fg-muted)]">动态 6 位口令保护</div>
              </div>
            </div>
            <div className="flex items-center gap-1 shrink-0">
              <Badge tone={activeUser?.is_otp ? 'ok' : 'neutral'}>{activeUser?.is_otp ? '已开启' : '未开启'}</Badge>
              <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
            </div>
          </button>

          <button
            type="button"
            onClick={() => {
              setPasskeyName('')
              setPasskeyDialogOpen(true)
            }}
            className="mp-tile w-full px-3 py-2.5 flex items-center justify-between gap-2.5 text-left cursor-pointer"
          >
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-[30px] w-[30px] rounded-lg bg-[var(--status-info-soft)] text-[var(--status-info)] inline-flex items-center justify-center shrink-0">
                <Fingerprint className="h-4 w-4" />
              </span>
              <div className="min-w-0">
                <div className="text-[13px] font-medium text-[var(--fg-primary)]">Passkey 无密码</div>
                <div className="text-[11px] text-[var(--fg-muted)]">WebAuthn 硬件/生物识别</div>
              </div>
            </div>
            <div className="flex items-center gap-1 shrink-0">
              <Badge tone={passkeys.length > 0 ? 'ok' : 'neutral'}>{passkeys.length} 台</Badge>
              <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
            </div>
          </button>

          <button
            type="button"
            onClick={() => {
              setCreatedPlainKey(null)
              setCreateKeyOpen(true)
            }}
            className="mp-tile w-full px-3 py-2.5 flex items-center justify-between gap-2.5 text-left cursor-pointer"
          >
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-[30px] w-[30px] rounded-lg bg-[var(--accent-soft)] text-[var(--accent-primary)] inline-flex items-center justify-center shrink-0">
                <KeyRound className="h-4 w-4" />
              </span>
              <div className="min-w-0">
                <div className="text-[13px] font-medium text-[var(--fg-primary)]">个人 MCP 令牌</div>
                <div className="text-[11px] text-[var(--fg-muted)]">mpm_ 独立权限访问密钥</div>
              </div>
            </div>
            <div className="flex items-center gap-1 shrink-0">
              <Badge tone={mcpKeys.length > 0 ? 'accent' : 'neutral'}>{mcpKeys.length}</Badge>
              <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
            </div>
          </button>
        </div>

        {/* 快捷外观与退出入口 */}
        <div className="px-4 py-3 border-t border-[var(--mp-hairline)] grid grid-cols-2 gap-2">
          <Button size="sm" variant="secondary" onClick={() => setCustomizerOpen(true)}>
            <Palette className="h-3.5 w-3.5" />
            外观设置
          </Button>
          <Button size="sm" variant="danger" onClick={() => setLogoutOpen(true)}>
            <LogOut className="h-3.5 w-3.5" />
            退出登录
          </Button>
        </div>
      </div>

      {/* ==================== 右 8 列：账号安全与 API/MCP Token 管理 ==================== */}
      <div className="lg:col-span-8 space-y-4">
        {/* Card 1: 个人信息与密码修改 */}
        <div className="mp-setting-card overflow-hidden">
          <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--accent-soft)] text-[var(--accent-primary)] inline-flex items-center justify-center shrink-0">
                <UserIcon className="h-4 w-4" />
              </div>
              <div className="min-w-0">
                <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)]">个人信息与密码</h2>
                <p className="text-xs text-[var(--fg-muted)] mt-0.5">更新昵称、联系邮箱或修改登录密码</p>
              </div>
            </div>
            <Button size="sm" variant="primary" loading={saveProfileMut.isPending} onClick={() => saveProfileMut.mutate()}>
              <Save className="h-3.5 w-3.5" />
              保存
            </Button>
          </div>

          <div className="p-[18px] space-y-4">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
              <div>
                <Label>用户名</Label>
                <Input value={activeUser?.name || 'admin'} disabled className="font-mono" />
              </div>
              <div>
                <Label>显示昵称</Label>
                <Input value={nickname} onChange={e => setNickname(e.target.value)} placeholder="展示昵称" />
              </div>
              <div className="sm:col-span-2">
                <Label>联系邮箱</Label>
                <Input value={email} onChange={e => setEmail(e.target.value)} placeholder="name@example.com" />
              </div>
            </div>

            {/* 通知账号绑定区 */}
            <div className="pt-3.5 border-t border-[var(--mp-hairline)] space-y-3">
              <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--fg-secondary)]">
                <MessageSquare className="h-3.5 w-3.5 text-[var(--accent-primary)]" />
                通知渠道账号绑定（用于精准定向推送）
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                <div>
                  <Label>企业微信用户 ID (wechat_userid)</Label>
                  <Input
                    value={wechatUserId}
                    onChange={e => setWechatUserId(e.target.value)}
                    placeholder="企业微信成员账号 ID"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>Telegram 用户 ID (telegram_userid)</Label>
                  <Input
                    value={telegramUserId}
                    onChange={e => setTelegramUserId(e.target.value)}
                    placeholder="Telegram 数字 UserID"
                    className="font-mono text-xs"
                  />
                </div>
              </div>
            </div>

            <div className="pt-3.5 border-t border-[var(--mp-hairline)] space-y-3">
              <div className="text-xs font-medium text-[var(--fg-secondary)]">修改登录密码（留空则保持不变）</div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div>
                  <Label>当前密码</Label>
                  <Input
                    type="password"
                    value={currentPassword}
                    onChange={e => setCurrentPassword(e.target.value)}
                    placeholder="改密时必填"
                  />
                </div>
                <div>
                  <Label>新密码</Label>
                  <Input
                    type="password"
                    value={newPassword}
                    onChange={e => setNewPassword(e.target.value)}
                    placeholder="至少 8 位"
                  />
                </div>
                <div>
                  <Label>确认新密码</Label>
                  <Input
                    type="password"
                    value={confirmPassword}
                    onChange={e => setConfirmPassword(e.target.value)}
                    placeholder="再次输入新密码"
                  />
                </div>
              </div>
            </div>
          </div>
        </div>

        {/* Card 2: API Key 与 mpm_ MCP 个人令牌 */}
        <div className="mp-setting-card overflow-hidden">
          <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-info-soft)] text-[var(--status-info)] inline-flex items-center justify-center shrink-0">
                <KeyRound className="h-4 w-4" />
              </div>
              <div className="min-w-0">
                <div className="flex items-center gap-2">
                  <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)]">API Key 与 MCP 令牌</h2>
                  <Badge tone="neutral">{mcpKeys.length}</Badge>
                </div>
                <p className="text-xs text-[var(--fg-muted)] mt-0.5">管理外部集成 API Key 与 mpm_ 个人 MCP 访问密钥</p>
              </div>
            </div>
            <Button
              size="sm"
              variant="primary"
              onClick={() => {
                setCreatedPlainKey(null)
                setCreateKeyOpen(true)
              }}
            >
              <Plus className="h-3.5 w-3.5" />
              签发 mpm_ 令牌
            </Button>
          </div>

          <div className="p-[18px] space-y-4">
            {/* MCP 端点与系统 API Key 快速查看 */}
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div className="mp-well p-3 space-y-1.5">
                <div className="text-[11px] font-medium text-[var(--fg-muted)]">MCP Streamable HTTP 端点</div>
                <div className="flex items-center gap-1.5">
                  <code className="flex-1 min-w-0 text-xs font-mono text-[var(--fg-primary)] truncate">
                    {mcpEndpoint}
                  </code>
                  <Button
                    size="icon"
                    variant="ghost"
                    className="h-7 w-7 shrink-0"
                    onClick={() => {
                      void navigator.clipboard.writeText(mcpEndpoint)
                      toast.success('已复制 MCP 端点地址')
                    }}
                    title="复制端点"
                  >
                    <Copy className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>

              {activeUser?.is_superuser && (
                <div className="mp-well p-3 space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="text-[11px] font-medium text-[var(--fg-muted)]">系统 API Token</span>
                    <button
                      type="button"
                      onClick={() => navigate('/settings')}
                      className="text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                    >
                      去系统设置管理
                    </button>
                  </div>
                  <div className="flex items-center gap-1.5">
                    <code className="flex-1 min-w-0 text-xs font-mono text-[var(--fg-secondary)] truncate">
                      {apiTokenValue || '未配置'}
                    </code>
                    {apiTokenValue && (
                      <Button
                        size="icon"
                        variant="ghost"
                        className="h-7 w-7 shrink-0"
                        onClick={() => {
                          void navigator.clipboard.writeText(apiTokenValue)
                          toast.success('已复制 API Token')
                        }}
                        title="复制 API Token"
                      >
                        <Copy className="h-3.5 w-3.5" />
                      </Button>
                    )}
                  </div>
                </div>
              )}
            </div>

            {/* 个人 mpm_ 令牌列表 */}
            {mcpKeys.length === 0 ? (
              <EmptyState icon={<KeyRound className="h-7 w-7" />} title="暂无个人 MCP 令牌" className="py-6" />
            ) : (
              <div className="mp-well divide-y divide-[var(--mp-hairline)] overflow-hidden">
                {mcpKeys.map(item => (
                  <div key={item.key_id} className="px-3.5 py-2.5 flex items-center justify-between gap-3">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2 flex-wrap">
                        <span className="text-[13px] font-medium text-[var(--fg-primary)]">{item.name}</span>
                        <span className="rounded px-1.5 py-0.5 text-[11px] font-mono bg-[var(--bg-surface)] text-[var(--fg-secondary)]">
                          {item.key_prefix}••••
                        </span>
                        {item.is_expired ? <Badge tone="err">已过期</Badge> : <Badge tone="ok">有效</Badge>}
                      </div>
                      <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums">
                        创建 {formatRelativeTime(item.created_at)} · 最近使用 {formatRelativeTime(item.last_used_at)}
                        {item.expires_at ? ` · 过期 ${item.expires_at.slice(0, 10)}` : ' · 永不过期'}
                      </div>
                    </div>
                    <Button size="xs" variant="danger" onClick={() => setRevokeTarget(item)}>
                      <Trash2 className="h-3 w-3" />
                      吊销
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>

        {/* Card 3: 双重认证（OTP 与 Passkey 设备） */}
        <div className="mp-setting-card overflow-hidden">
          <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] inline-flex items-center justify-center shrink-0">
                <Shield className="h-4 w-4" />
              </div>
              <div className="min-w-0">
                <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)]">双重认证与 Passkey 设备</h2>
                <p className="text-xs text-[var(--fg-muted)] mt-0.5">管理已绑定的 TOTP 验证器与 Passkey 凭证</p>
              </div>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button
                size="sm"
                variant="secondary"
                onClick={() => {
                  setPasskeyName('')
                  setPasskeyDialogOpen(true)
                }}
              >
                <Fingerprint className="h-3.5 w-3.5" />
                注册 Passkey
              </Button>
              <Button
                size="sm"
                variant={activeUser?.is_otp ? 'danger' : 'secondary'}
                loading={generateOtpMut.isPending || disableOtpMut.isPending}
                onClick={() => (activeUser?.is_otp ? openDisableOtpConfirm() : generateOtpMut.mutate())}
              >
                <Smartphone className="h-3.5 w-3.5" />
                {activeUser?.is_otp ? '停用 OTP' : '配置 OTP'}
              </Button>
            </div>
          </div>

          <div className="p-[18px]">
            {passkeys.length === 0 ? (
              <div className="mp-well px-4 py-3 text-xs text-[var(--fg-muted)]">暂未绑定 Passkey 设备</div>
            ) : (
              <div className="mp-well divide-y divide-[var(--mp-hairline)] overflow-hidden">
                {passkeys.map(pk => (
                  <div key={pk.id} className="px-3.5 py-2.5 flex items-center justify-between gap-2 text-xs">
                    <div>
                      <span className="font-medium text-[var(--fg-primary)]">{pk.name}</span>
                      <span className="ml-2 text-[var(--fg-muted)] tabular-nums">
                        添加于 {formatRelativeTime(pk.created_at)}
                      </span>
                    </div>
                    <Button
                      size="icon"
                      variant="ghost"
                      className="h-7 w-7"
                      onClick={() => openDeletePasskeyConfirm(pk)}
                      title="移除 Passkey"
                    >
                      <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      </div>

      {/* 签发 MCP 令牌弹窗 */}
      <Dialog open={createKeyOpen} onOpenChange={setCreateKeyOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>签发个人 MCP 令牌</DialogTitle>
            <DialogDescription>mpm_ 令牌仅允许访问 MCP 端点，明文仅展示一次</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3.5">
            {createdPlainKey ? (
              <div className="space-y-2.5">
                <div className="rounded-[10px] bg-[var(--status-warn-soft)] p-3 text-xs text-[var(--status-warn)]">
                  请立即复制下方令牌，关闭窗口后将无法再次查看明文。
                </div>
                <div className="flex items-center gap-2">
                  <Input readOnly value={createdPlainKey} className="font-mono text-xs" />
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() => {
                      void navigator.clipboard.writeText(createdPlainKey)
                      toast.success('已复制至剪贴板')
                    }}
                  >
                    <Copy className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>
            ) : (
              <>
                <div>
                  <Label>令牌名称</Label>
                  <Input
                    value={keyName}
                    onChange={e => setKeyName(e.target.value)}
                    placeholder="例如 Claude Desktop / Cursor"
                  />
                </div>
                <div>
                  <Label>有效期（天）</Label>
                  <Input
                    type="number"
                    value={expiresDays}
                    onChange={e => setExpiresDays(e.target.value)}
                    placeholder="留空永不过期"
                    className="font-mono"
                  />
                </div>
              </>
            )}
          </DialogBody>
          <DialogFooter>
            {createdPlainKey ? (
              <Button variant="primary" size="sm" onClick={() => setCreateKeyOpen(false)}>
                我已保存
              </Button>
            ) : (
              <>
                <Button variant="ghost" size="sm" onClick={() => setCreateKeyOpen(false)}>
                  取消
                </Button>
                <Button
                  variant="primary"
                  size="sm"
                  disabled={!keyName.trim()}
                  loading={createMcpKeyMut.isPending}
                  onClick={() => createMcpKeyMut.mutate()}
                >
                  签发令牌
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 吊销令牌确认弹窗 */}
      <Dialog open={Boolean(revokeTarget)} onOpenChange={open => (!open ? setRevokeTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>吊销 MCP 令牌</DialogTitle>
            <DialogDescription>确认吊销令牌「{revokeTarget?.name}」？使用该密钥的客户端将立即失效。</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setRevokeTarget(null)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              loading={revokeMcpKeyMut.isPending}
              onClick={() => revokeTarget && revokeMcpKeyMut.mutate(revokeTarget.key_id)}
            >
              确认吊销
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 配置 OTP 弹窗（内置标准 ISO/IEC 18004 真可扫描 SVG QRCode） */}
      <Dialog open={otpOpen} onOpenChange={setOtpOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>绑定身份验证器 (OTP)</DialogTitle>
            <DialogDescription>使用手机验证器扫描下方二维码或手动录入密钥，并输入 6 位动态验证码</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3.5">
            {otpUri && (
              <div className="flex flex-col items-center gap-2">
                <div className="rounded-xl bg-white p-2.5 border border-[var(--border-subtle)] shadow-sm">
                  <QrCodeSvg value={otpUri} size={184} aria-label="OTP 绑定二维码" />
                </div>
                <span className="text-[11px] text-[var(--fg-muted)]">支持 Google Authenticator / 1Password / Apple 密码</span>
              </div>
            )}
            {otpSecret && (
              <div className="mp-well p-3 space-y-1.5">
                <div className="text-[11px] text-[var(--fg-muted)]">手动录入密钥 (Base32)</div>
                <div className="flex items-center gap-2">
                  <code className="flex-1 font-mono text-xs text-[var(--fg-primary)] break-all">{otpSecret}</code>
                  <Button
                    size="icon"
                    variant="ghost"
                    className="h-7 w-7 shrink-0"
                    onClick={() => {
                      void navigator.clipboard.writeText(otpSecret)
                      toast.success('已复制密钥')
                    }}
                  >
                    <Copy className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>
            )}
            <div>
              <Label>6 位验证码</Label>
              <Input
                value={otpCode}
                onChange={e => setOtpCode(e.target.value)}
                placeholder="输入验证器显示的 6 位数字"
                className="font-mono"
              />
            </div>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setOtpOpen(false)}>
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={otpCode.trim().length < 6}
              loading={verifyOtpMut.isPending}
              onClick={() => verifyOtpMut.mutate()}
            >
              验证并启用
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 注册 WebAuthn Passkey 弹窗 */}
      <Dialog open={passkeyDialogOpen} onOpenChange={setPasskeyDialogOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <Fingerprint className="h-4 w-4 text-[var(--accent-primary)]" />
              注册 Passkey 通行密钥
            </DialogTitle>
            <DialogDescription>绑定本机 Touch ID / Face ID / Windows Hello 或硬件安全密钥实现无密码登录</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3.5">
            <div className="rounded-lg bg-[var(--status-warn-soft)] px-3 py-2.5 flex items-start gap-2 text-xs text-[var(--status-warn)]">
              <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />
              <span>通行密钥严格绑定当前访问域名（RP ID），更换访问域名或改用裸 IP 将无法使用该凭证登录。</span>
            </div>

            {passkeyEnvError && (
              <div
                role="alert"
                className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2.5 flex items-start gap-2 text-xs text-[var(--status-err)]"
              >
                <ShieldAlert className="h-4 w-4 shrink-0 mt-0.5" />
                <span>{passkeyEnvError}</span>
              </div>
            )}

            <div>
              <Label>凭证设备名称</Label>
              <Input
                value={passkeyName}
                onChange={e => setPasskeyName(e.target.value)}
                placeholder="例如 MacBook Touch ID / iPhone / YubiKey"
                disabled={passkeyRegistering || Boolean(passkeyEnvError)}
                onKeyDown={e => {
                  if (e.key === 'Enter' && passkeyName.trim() && !passkeyEnvError) {
                    void registerPasskey()
                  }
                }}
              />
            </div>

            {passkeys.length > 0 && (
              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-[var(--fg-muted)]">已绑定设备 ({passkeys.length})</div>
                <div className="mp-well divide-y divide-[var(--mp-hairline)] overflow-hidden max-h-40 overflow-y-auto">
                  {passkeys.map(pk => (
                    <div key={pk.id} className="px-3 py-2 flex items-center justify-between gap-2 text-xs">
                      <span className="font-medium text-[var(--fg-primary)] truncate">{pk.name}</span>
                      <span className="text-[11px] text-[var(--fg-muted)] shrink-0 tabular-nums">
                        {formatRelativeTime(pk.created_at)}
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setPasskeyDialogOpen(false)}>
              关闭
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={!passkeyName.trim() || Boolean(passkeyEnvError)}
              loading={passkeyRegistering}
              onClick={() => void registerPasskey()}
            >
              <Plus className="h-3.5 w-3.5" />
              开始注册
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 关闭 OTP / 删除 Passkey 密码验证弹窗 */}
      <Dialog
        open={Boolean(mfaConfirmAction)}
        onOpenChange={open => {
          if (!open) {
            setMfaConfirmAction(null)
            setMfaConfirmPassword('')
          }
        }}
      >
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>
              {mfaConfirmAction?.kind === 'delete-passkey' ? '移除 Passkey 设备' : '停用 OTP 双重验证'}
            </DialogTitle>
            <DialogDescription>
              {mfaConfirmAction?.kind === 'delete-passkey'
                ? `移除 Passkey「${mfaConfirmAction.passkey.name}」前，请输入当前登录密码以确认身份`
                : '停用身份验证器 (OTP) 前，请输入当前登录密码以确认身份'}
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div>
              <Label>当前登录密码</Label>
              <Input
                type="password"
                autoFocus
                value={mfaConfirmPassword}
                onChange={e => setMfaConfirmPassword(e.target.value)}
                placeholder="请输入当前登录密码"
                onKeyDown={e => {
                  if (e.key === 'Enter' && mfaConfirmPassword) submitMfaPasswordConfirm()
                }}
              />
            </div>
          </DialogBody>
          <DialogFooter>
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                setMfaConfirmAction(null)
                setMfaConfirmPassword('')
              }}
            >
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              disabled={!mfaConfirmPassword}
              loading={disableOtpMut.isPending || deletePasskeyMut.isPending}
              onClick={submitMfaPasswordConfirm}
            >
              {mfaConfirmAction?.kind === 'delete-passkey' ? '确认移除' : '确认停用'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 退出登录确认弹窗 */}
      <Dialog open={logoutOpen} onOpenChange={setLogoutOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>退出登录</DialogTitle>
            <DialogDescription>确定退出当前账号会话并返回登录页？</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setLogoutOpen(false)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              onClick={() => {
                resetSession()
                navigate('/login', { replace: true })
              }}
            >
              确认退出
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
