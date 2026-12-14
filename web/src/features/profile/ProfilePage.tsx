import React, { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Camera,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Eye,
  EyeOff,
  Fingerprint,
  KeyRound,
  Lock,
  LogOut,
  MessageSquare,
  Monitor,
  Palette,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  Shield,
  ShieldCheck,
  Smartphone,
  Trash2,
  User as UserIcon,
} from 'lucide-react'
import {
  Badge,
  Button,
  CodeBlock,
  Collapsible,
  ConfirmDialog,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  InlineNote,
  Input,
  Label,
  NumberInput,
  PageTitle,
  QueryErrorState,
  Skeleton,
  Surface,
  UnsavedChangesBar,
  Well,
  cn,
  formatRelativeTime,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { McpApiKeyItem, PasskeyItem } from '@/lib/api/types'
import {
  checkWebAuthnSupport,
  formatWebAuthnError,
  prepareRegistrationOptions,
  serializeRegistrationCredential,
} from '@/lib/webauthn'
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

function readProfileBaseline(u: CurrentUser | null | undefined) {
  return {
    nickname:
      u?.nickname ||
      (typeof u?.settings?.nickname === 'string' ? u.settings.nickname : '') ||
      u?.name ||
      '',
    email: u?.email || '',
    wechatUserId: typeof u?.settings?.wechat_userid === 'string' ? u.settings.wechat_userid : '',
    telegramUserId: typeof u?.settings?.telegram_userid === 'string' ? u.settings.telegram_userid : '',
  }
}

type MfaPasswordAction =
  | { kind: 'disable-otp' }
  | { kind: 'delete-passkey'; passkey: PasskeyItem }

function PasswordInput({
  id,
  value,
  onChange,
  placeholder,
  autoComplete,
  invalid,
  autoFocus,
  onKeyDown,
}: {
  id: string
  value: string
  onChange: (value: string) => void
  placeholder?: string
  autoComplete: 'current-password' | 'new-password'
  invalid?: boolean
  autoFocus?: boolean
  onKeyDown?: React.KeyboardEventHandler<HTMLInputElement>
}) {
  const [visible, setVisible] = useState(false)
  return (
    <div className="relative">
      <Input
        id={id}
        type={visible ? 'text' : 'password'}
        autoComplete={autoComplete}
        autoFocus={autoFocus}
        aria-invalid={invalid || undefined}
        value={value}
        onChange={e => onChange(e.target.value)}
        onKeyDown={onKeyDown}
        placeholder={placeholder}
        className={cn(
          'pr-9',
          invalid && 'border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/25',
        )}
      />
      <button
        type="button"
        onClick={() => setVisible(v => !v)}
        aria-label={visible ? '隐藏密码' : '显示密码'}
        aria-pressed={visible}
        className="mp-touch-target absolute right-1 top-1/2 -translate-y-1/2 h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
      >
        {visible ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
      </button>
    </div>
  )
}

export default function ProfilePage() {
  const uid = useId()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore(s => s.user)
  const remember = useAuthStore(s => s.remember)
  const setUser = useAuthStore(s => s.setUser)
  const resetSession = useAuthStore(s => s.resetSession)
  const setCustomizerOpen = useUIStore(s => s.setCustomizerOpen)
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  const initialBase = readProfileBaseline(user)
  const [nickname, setNickname] = useState(initialBase.nickname)
  const [email, setEmail] = useState(initialBase.email)
  const [wechatUserId, setWechatUserId] = useState(initialBase.wechatUserId)
  const [telegramUserId, setTelegramUserId] = useState(initialBase.telegramUserId)
  const lastSyncedUserRef = useRef<CurrentUser | null>(user)

  // 独立密码修改表单
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [pwdFormError, setPwdFormError] = useState('')

  // MCP 个人令牌弹窗
  const [createKeyOpen, setCreateKeyOpen] = useState(false)
  const [keyName, setKeyName] = useState('')
  const [expiresDays, setExpiresDays] = useState('90')
  const [createdPlainKey, setCreatedPlainKey] = useState<string | null>(null)
  const [keyCopied, setKeyCopied] = useState(false)
  const [snippetCopied, setSnippetCopied] = useState(false)
  const [snippetOpen, setSnippetOpen] = useState(false)
  const [confirmCloseWithoutCopy, setConfirmCloseWithoutCopy] = useState(false)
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
    const prevBase = readProfileBaseline(lastSyncedUserRef.current)
    const formIsPristine =
      nickname.trim() === prevBase.nickname.trim() &&
      email.trim() === prevBase.email.trim() &&
      wechatUserId.trim() === prevBase.wechatUserId.trim() &&
      telegramUserId.trim() === prevBase.telegramUserId.trim()
    lastSyncedUserRef.current = u
    // 仅当表单尚未产生未保存改动时同步远端数据，避免后台刷新覆盖用户正在输入的草稿
    if (formIsPristine) {
      const nextBase = readProfileBaseline(u)
      setNickname(nextBase.nickname)
      setEmail(nextBase.email)
      setWechatUserId(nextBase.wechatUserId)
      setTelegramUserId(nextBase.telegramUserId)
    }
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

  const activeUser = currentUserQ.data || user
  const profileBaseline = useMemo(() => readProfileBaseline(activeUser), [activeUser])

  const profileDirtyCount = useMemo(() => {
    let count = 0
    if (nickname.trim() !== profileBaseline.nickname.trim()) count++
    if (email.trim() !== profileBaseline.email.trim()) count++
    if (wechatUserId.trim() !== profileBaseline.wechatUserId.trim()) count++
    if (telegramUserId.trim() !== profileBaseline.telegramUserId.trim()) count++
    return count
  }, [nickname, email, wechatUserId, telegramUserId, profileBaseline])

  const isProfileDirty = profileDirtyCount > 0

  const resetProfileForm = () => {
    setNickname(profileBaseline.nickname)
    setEmail(profileBaseline.email)
    setWechatUserId(profileBaseline.wechatUserId)
    setTelegramUserId(profileBaseline.telegramUserId)
  }

  const emailInvalid = Boolean(email.trim() && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email.trim()))

  const saveProfileMut = useMutation({
    mutationFn: async () => {
      if (emailInvalid) {
        throw new Error('请输入有效的联系邮箱地址')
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
      return api.put<{ success?: boolean; message?: string }>('user/current', payload)
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '更新个人资料失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success('个人资料已更新')
      void queryClient.invalidateQueries({ queryKey: ['user', 'current'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '更新个人资料失败'),
  })

  // 独立密码修改校验与提交
  const newPwdTooShort = Boolean(newPassword && newPassword.length < 8)
  const confirmPwdMismatch = Boolean(confirmPassword && newPassword !== confirmPassword)

  const updatePasswordMut = useMutation({
    mutationFn: async () => {
      if (!currentPassword) {
        throw new Error('请输入当前登录密码')
      }
      if (!newPassword) {
        throw new Error('请输入新密码')
      }
      if (newPassword.length < 8) {
        throw new Error('新密码长度至少为 8 位')
      }
      if (newPassword !== confirmPassword) {
        throw new Error('两次输入的新密码不一致')
      }
      return api.put<{ success?: boolean; message?: string }>('user/current', {
        current_password: currentPassword,
        password: newPassword,
      })
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '修改密码失败')
      if (errMsg) {
        setPwdFormError(errMsg)
        toast.error(errMsg)
        return
      }
      setPwdFormError('')
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      toast.success('密码已更新，当前会话已退出，请重新登录')
      resetSession()
      navigate('/login', { replace: true })
    },
    onError: err => {
      const msg = err instanceof Error ? err.message : '修改密码失败'
      setPwdFormError(msg)
      toast.error(msg)
    },
  })

  const { guardDialog } = useUnsavedGuard(isProfileDirty, { count: profileDirtyCount })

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
      if (data.api_key) {
        setCreatedPlainKey(data.api_key)
        setKeyCopied(false)
        setSnippetCopied(false)
        setSnippetOpen(false)
        setConfirmCloseWithoutCopy(false)
      }
      setKeyName('')
      void queryClient.invalidateQueries({ queryKey: ['mcp', 'keys'] })
      toast.success('已签发 mpm_ 个人 MCP 令牌，请立即复制保存')
    },
    onError: err => toast.error(err instanceof Error ? err.message : '签发令牌失败'),
  })

  const revokeMcpKeyMut = useMutation({
    mutationFn: (keyId: string) => api.delete<ApiWriteResult>(`mcp/keys/${encodeURIComponent(keyId)}`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, revokeTarget?.is_expired ? '删除令牌失败' : '吊销令牌失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(revokeTarget?.is_expired ? '已删除过期令牌' : '已吊销该令牌')
      setRevokeTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['mcp', 'keys'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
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
      const cleanCode = otpCode.replace(/\D/g, '').slice(0, 6)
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
      setOtpSecret('')
      setOtpUri('')
      setOtpCode('')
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

  // WebAuthn 浏览器环境检测（复用共享工具）
  const passkeySupport = useMemo(() => checkWebAuthnSupport('register'), [])
  const passkeyEnvError = passkeySupport.supported ? '' : passkeySupport.message || '当前环境不支持注册通行密钥'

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
      const creationOptions = prepareRegistrationOptions(startRes.data.options)

      const credential = (await navigator.credentials.create({
        publicKey: creationOptions,
      })) as PublicKeyCredential | null

      if (!credential) {
        toast.error('已取消 Passkey 注册')
        return
      }

      const credentialPayload = serializeRegistrationCredential(credential)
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
      toast.error(formatWebAuthnError(err, 'register'))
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

  const mcpClientConfigSnippet = useMemo(() => {
    if (!createdPlainKey) return ''
    return JSON.stringify(
      {
        mcpServers: {
          moviepilot: {
            url: mcpEndpoint,
            headers: {
              Authorization: `Bearer ${createdPlainKey}`,
            },
          },
        },
      },
      null,
      2,
    )
  }, [createdPlainKey, mcpEndpoint])

  const closeCreatedKeyDialog = () => {
    setCreateKeyOpen(false)
    setCreatedPlainKey(null)
    setKeyCopied(false)
    setSnippetCopied(false)
    setSnippetOpen(false)
    setConfirmCloseWithoutCopy(false)
  }

  const handleRequestCloseCreatedKey = () => {
    if (!keyCopied && !confirmCloseWithoutCopy) {
      setConfirmCloseWithoutCopy(true)
      return
    }
    closeCreatedKeyDialog()
  }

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

  // 若首次加载用户信息报错且本地无缓存用户，展示整页错误与重试态
  if (currentUserQ.isError && !user) {
    return (
      <div>
        <PageTitle>个人中心</PageTitle>
        <QueryErrorState
          title="加载用户信息失败"
          error={currentUserQ.error}
          onRetry={() => void currentUserQ.refetch()}
          retrying={currentUserQ.isFetching}
        />
      </div>
    )
  }

  const userInitialLoading = currentUserQ.isLoading && !user

  return (
    <div>
      <PageTitle>个人中心</PageTitle>

      {currentUserQ.isError && user && (
        <InlineNote tone="warn" className="mb-4 items-center">
          <div className="flex items-center justify-between gap-3 flex-wrap">
            <span>同步最新账号信息失败，当前显示本地缓存数据。</span>
            <Button size="xs" variant="secondary" loading={currentUserQ.isFetching} onClick={() => void currentUserQ.refetch()}>
              <RefreshCw className="h-3 w-3" />
              重试
            </Button>
          </div>
        </InlineNote>
      )}

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
        {/* ==================== 左 4 列：用户资料卡 ==================== */}
        <Surface padding="none" className="lg:col-span-4 overflow-hidden">
          {userInitialLoading ? (
            <div className="p-5 flex flex-col items-center gap-3">
              <Skeleton className="h-[96px] w-[96px] rounded-full" />
              <Skeleton className="h-5 w-28" />
              <Skeleton className="h-4 w-36" />
              <Skeleton className="h-8 w-24 mt-1" />
            </div>
          ) : (
            <>
              <div className="p-5 flex flex-col items-center text-center">
                {/* 96px 圆形头像 */}
                <div className="relative group">
                  <div className="h-[96px] w-[96px] rounded-full overflow-hidden border-2 border-[var(--border-strong)] bg-[var(--accent-soft)] flex items-center justify-center">
                    {activeUser?.avatar && !avatarFailed ? (
                      <img
                        src={activeUser.avatar}
                        alt={displayName}
                        loading="lazy"
                        decoding="async"
                        onError={() => setAvatarFailed(true)}
                        className="h-full w-full object-cover"
                      />
                    ) : (
                      <span className="text-[32px] font-semibold text-[var(--accent-text)] select-none">
                        {avatarInitial}
                      </span>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => fileInputRef.current?.click()}
                    title="上传新头像"
                    aria-label="上传新头像"
                    className="mp-touch-target absolute right-0 bottom-0 h-7 w-7 rounded-full bg-[var(--accent-primary)] text-white border-2 border-[var(--bg-surface)] inline-flex items-center justify-center hover:brightness-110 transition-all cursor-pointer"
                  >
                    <Camera className="h-3.5 w-3.5" />
                  </button>
                  <input
                    ref={fileInputRef}
                    type="file"
                    aria-label="选择头像图片"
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
                    className="mp-touch-target"
                    loading={uploadAvatarMut.isPending}
                    onClick={() => fileInputRef.current?.click()}
                  >
                    上传头像
                  </Button>
                  {activeUser?.avatar && (
                    <Button
                      size="xs"
                      variant="ghost"
                      className="mp-touch-target"
                      loading={resetAvatarMut.isPending}
                      onClick={() => resetAvatarMut.mutate()}
                    >
                      <RotateCcw className="h-3 w-3" />
                      恢复默认
                    </Button>
                  )}
                </div>
                <p className="mt-2 text-xs text-[var(--fg-muted)]">支持 PNG / JPG / WebP，最大 2MB</p>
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
            </>
          )}
        </Surface>

        {/* ==================== 右 8 列：个人资料、密码修改、API/MCP 与账号安全 ==================== */}
        <div className="lg:col-span-8 space-y-4">
          {/* Card 1A: 个人资料（独立表单 + 未保存护栏） */}
          <Surface padding="none" className="overflow-hidden">
            <form
              noValidate
              onSubmit={e => {
                e.preventDefault()
                saveProfileMut.mutate()
              }}
            >
              <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3 flex-wrap">
                <div className="flex items-center gap-3 min-w-0">
                  <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                    <UserIcon className="h-4 w-4" />
                  </div>
                  <div className="min-w-0">
                    <h2 className="text-sm font-semibold text-[var(--fg-primary)]">个人资料</h2>
                    <p className="text-xs text-[var(--fg-muted)] mt-0.5">更新显示昵称、联系邮箱与定向通知账号</p>
                  </div>
                </div>
                <Button
                  type="submit"
                  size="sm"
                  variant="primary"
                  disabled={!isProfileDirty || emailInvalid}
                  loading={saveProfileMut.isPending}
                >
                  <Save className="h-3.5 w-3.5" />
                  保存资料
                </Button>
              </div>

              <div className="p-[18px] space-y-4">
                {userInitialLoading ? (
                  <div className="space-y-3">
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                      <Skeleton className="h-14 w-full" />
                      <Skeleton className="h-14 w-full" />
                    </div>
                    <Skeleton className="h-14 w-full" />
                  </div>
                ) : (
                  <>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                      <div>
                        <Label htmlFor={`${uid}-username`}>用户名</Label>
                        <Input id={`${uid}-username`} value={activeUser?.name || 'admin'} disabled className="font-mono" />
                      </div>
                      <div>
                        <Label htmlFor={`${uid}-nickname`}>显示昵称</Label>
                        <Input
                          id={`${uid}-nickname`}
                          autoComplete="nickname"
                          value={nickname}
                          onChange={e => setNickname(e.target.value)}
                          placeholder="展示昵称"
                        />
                      </div>
                      <div className="sm:col-span-2">
                        <Label htmlFor={`${uid}-email`}>联系邮箱</Label>
                        <Input
                          id={`${uid}-email`}
                          type="email"
                          autoComplete="email"
                          aria-invalid={emailInvalid || undefined}
                          value={email}
                          onChange={e => setEmail(e.target.value)}
                          placeholder="name@example.com"
                          className={cn(emailInvalid && 'border-[var(--status-err)] focus:border-[var(--status-err)]')}
                        />
                        {emailInvalid && (
                          <p role="alert" className="mt-1 text-xs text-[var(--status-err)]">
                            请输入有效的邮箱地址
                          </p>
                        )}
                      </div>
                    </div>

                    {/* 通知账号绑定区 */}
                    <div className="pt-3.5 border-t border-[var(--mp-hairline)] space-y-3">
                      <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--fg-secondary)]">
                        <MessageSquare className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                        通知渠道账号绑定（用于精准定向推送）
                      </div>
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                        <div>
                          <Label htmlFor={`${uid}-wechat-userid`}>企业微信用户 ID</Label>
                          <Input
                            id={`${uid}-wechat-userid`}
                            autoComplete="off"
                            value={wechatUserId}
                            onChange={e => setWechatUserId(e.target.value)}
                            placeholder="企业微信成员账号 ID"
                            className="font-mono text-xs"
                          />
                        </div>
                        <div>
                          <Label htmlFor={`${uid}-telegram-userid`}>Telegram 用户 ID</Label>
                          <Input
                            id={`${uid}-telegram-userid`}
                            autoComplete="off"
                            value={telegramUserId}
                            onChange={e => setTelegramUserId(e.target.value)}
                            placeholder="Telegram 数字 UserID"
                            className="font-mono text-xs"
                          />
                        </div>
                      </div>
                    </div>
                  </>
                )}
              </div>
            </form>
          </Surface>

          {/* Card 1B: 修改登录密码（独立表单区块） */}
          <Surface padding="none" className="overflow-hidden">
            <form
              noValidate
              onSubmit={e => {
                e.preventDefault()
                setPwdFormError('')
                updatePasswordMut.mutate()
              }}
            >
              <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3 flex-wrap">
                <div className="flex items-center gap-3 min-w-0">
                  <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] inline-flex items-center justify-center shrink-0">
                    <Lock className="h-4 w-4" />
                  </div>
                  <div className="min-w-0">
                    <h2 className="text-sm font-semibold text-[var(--fg-primary)]">修改登录密码</h2>
                    <p className="text-xs text-[var(--fg-muted)] mt-0.5">定期更换强密码可提升账号安全性</p>
                  </div>
                </div>
              </div>

              <div className="p-[18px] space-y-4">
                <InlineNote tone="info">
                  修改密码后当前会话将立即退出，需使用新密码重新登录。
                </InlineNote>

                {/* 隐式用户名字段辅助密码管理器识别 */}
                <input type="text" name="username" autoComplete="username" value={activeUser?.name || ''} readOnly className="hidden" aria-hidden="true" tabIndex={-1} />

                <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                  <div>
                    <Label htmlFor={`${uid}-current-password`}>当前密码</Label>
                    <PasswordInput
                      id={`${uid}-current-password`}
                      autoComplete="current-password"
                      value={currentPassword}
                      onChange={v => {
                        setCurrentPassword(v)
                        setPwdFormError('')
                      }}
                      placeholder="输入当前登录密码"
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${uid}-new-password`}>新密码</Label>
                    <PasswordInput
                      id={`${uid}-new-password`}
                      autoComplete="new-password"
                      invalid={newPwdTooShort}
                      value={newPassword}
                      onChange={v => {
                        setNewPassword(v)
                        setPwdFormError('')
                      }}
                      placeholder="至少 8 位字符"
                    />
                    {newPwdTooShort && (
                      <p role="alert" className="mt-1 text-xs text-[var(--status-err)]">
                        新密码长度至少为 8 位
                      </p>
                    )}
                  </div>
                  <div>
                    <Label htmlFor={`${uid}-confirm-password`}>确认新密码</Label>
                    <PasswordInput
                      id={`${uid}-confirm-password`}
                      autoComplete="new-password"
                      invalid={confirmPwdMismatch}
                      value={confirmPassword}
                      onChange={v => {
                        setConfirmPassword(v)
                        setPwdFormError('')
                      }}
                      placeholder="再次输入新密码"
                    />
                    {confirmPwdMismatch && (
                      <p role="alert" className="mt-1 text-xs text-[var(--status-err)]">
                        两次输入的新密码不一致
                      </p>
                    )}
                  </div>
                </div>

                {pwdFormError && (
                  <InlineNote tone="err" role="alert">
                    {pwdFormError}
                  </InlineNote>
                )}

                <div className="flex justify-end">
                  <Button
                    type="submit"
                    size="sm"
                    variant="primary"
                    disabled={!currentPassword || !newPassword || !confirmPassword || newPwdTooShort || confirmPwdMismatch}
                    loading={updatePasswordMut.isPending}
                  >
                    <Lock className="h-3.5 w-3.5" />
                    更新密码
                  </Button>
                </div>
              </div>
            </form>
          </Surface>

          {/* Card 2: API Key 与 mpm_ MCP 个人令牌 */}
          <Surface padding="none" className="overflow-hidden">
            <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3 flex-wrap">
              <div className="flex items-center gap-3 min-w-0">
                <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-info-soft)] text-[var(--status-info)] inline-flex items-center justify-center shrink-0">
                  <KeyRound className="h-4 w-4" />
                </div>
                <div className="min-w-0">
                  <div className="flex items-center gap-2 flex-wrap">
                    <h2 className="text-sm font-semibold text-[var(--fg-primary)]">API Key 与 MCP 令牌</h2>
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
                  setKeyCopied(false)
                  setSnippetCopied(false)
                  setSnippetOpen(false)
                  setConfirmCloseWithoutCopy(false)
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
                <Well padding="sm" className="space-y-1.5">
                  <div className="text-xs font-medium text-[var(--fg-muted)]">MCP Streamable HTTP 端点</div>
                  <div className="flex items-center gap-1.5">
                    <code className="flex-1 min-w-0 text-xs font-mono text-[var(--fg-primary)] truncate">
                      {mcpEndpoint}
                    </code>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      className="shrink-0"
                      onClick={async () => {
                        const ok = await copyTextToClipboard(mcpEndpoint)
                        if (ok) toast.success('已复制 MCP 端点地址')
                        else toast.error('复制 MCP 端点地址失败，请手动选中复制')
                      }}
                      title="复制端点"
                      aria-label="复制 MCP 端点地址"
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </Well>

                {activeUser?.is_superuser && (
                  <Well padding="sm" className="space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs font-medium text-[var(--fg-muted)]">系统 API Token</span>
                      <button
                        type="button"
                        onClick={() => navigate('/settings')}
                        className="mp-touch-target text-xs text-[var(--accent-text)] hover:underline cursor-pointer"
                      >
                        去系统设置管理
                      </button>
                    </div>
                    <div className="flex items-center gap-1.5">
                      <code className="flex-1 min-w-0 text-xs font-mono text-[var(--fg-secondary)] truncate mp-privacy">
                        {apiTokenValue || '未配置'}
                      </code>
                      {apiTokenValue && (
                        <Button
                          size="icon-sm"
                          variant="ghost"
                          className="shrink-0"
                          onClick={async () => {
                            const ok = await copyTextToClipboard(apiTokenValue)
                            if (ok) toast.success('已复制 API Token')
                            else toast.error('复制系统 API Token 失败，请手动选中复制')
                          }}
                          title="复制 API Token"
                          aria-label="复制系统 API Token"
                        >
                          <Copy className="h-3.5 w-3.5" />
                        </Button>
                      )}
                    </div>
                  </Well>
                )}
              </div>

              {/* 个人 mpm_ 令牌列表（完整加载态 / 报错态 / 空态） */}
              {mcpKeysQ.isLoading ? (
                <div className="space-y-2" aria-busy="true" aria-label="正在加载 MCP 令牌列表">
                  <Skeleton className="h-14 w-full" />
                  <Skeleton className="h-14 w-full" />
                </div>
              ) : mcpKeysQ.isError ? (
                <QueryErrorState
                  framed={false}
                  title="加载 MCP 令牌列表失败"
                  error={mcpKeysQ.error}
                  onRetry={() => void mcpKeysQ.refetch()}
                  retrying={mcpKeysQ.isFetching}
                  className="py-6"
                />
              ) : mcpKeys.length === 0 ? (
                <EmptyState icon={<KeyRound className="h-7 w-7" />} title="暂无个人 MCP 令牌" className="py-6" />
              ) : (
                <Well padding="none" className="divide-y divide-[var(--mp-hairline)] overflow-hidden">
                  {mcpKeys.map(item => (
                    <div key={item.key_id} className="px-3.5 py-2.5 flex items-center justify-between gap-3 flex-wrap">
                      <div className="min-w-0">
                        <div className="flex items-center gap-2 flex-wrap">
                          <span className="text-[13px] font-medium text-[var(--fg-primary)]">{item.name}</span>
                          <span className="rounded px-1.5 py-0.5 text-[11px] font-mono bg-[var(--bg-surface)] text-[var(--fg-secondary)] mp-privacy">
                            {item.key_prefix}••••
                          </span>
                          {item.is_expired ? <Badge tone="err">已过期</Badge> : <Badge tone="ok">有效</Badge>}
                        </div>
                        <div className="mt-0.5 text-xs text-[var(--fg-muted)] tabular-nums">
                          创建 {formatRelativeTime(item.created_at)} · 最近使用 {formatRelativeTime(item.last_used_at)}
                          {item.expires_at ? ` · 过期 ${item.expires_at.slice(0, 10)}` : ' · 永不过期'}
                        </div>
                      </div>
                      <Button
                        size="xs"
                        variant={item.is_expired ? 'ghost' : 'danger'}
                        className="mp-touch-target shrink-0"
                        onClick={() => setRevokeTarget(item)}
                      >
                        <Trash2 className="h-3 w-3" />
                        {item.is_expired ? '删除' : '吊销'}
                      </Button>
                    </div>
                  ))}
                </Well>
              )}
            </div>
          </Surface>

          {/* Card 3: 账号安全（当前登录会话摘要 + OTP 与 Passkey 设备） */}
          <Surface padding="none" className="overflow-hidden">
            <div className="px-[18px] py-[14px] border-b border-[var(--mp-hairline)] flex items-center justify-between gap-3 flex-wrap">
              <div className="flex items-center gap-3 min-w-0">
                <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] inline-flex items-center justify-center shrink-0">
                  <Shield className="h-4 w-4" />
                </div>
                <div className="min-w-0">
                  <div className="flex items-center gap-2 flex-wrap">
                    <h2 className="text-sm font-semibold text-[var(--fg-primary)]">双重认证与 Passkey 设备</h2>
                    <Badge tone={activeUser?.is_otp ? 'ok' : 'neutral'}>
                      {activeUser?.is_otp ? 'OTP 已开启' : 'OTP 未开启'}
                    </Badge>
                    <Badge tone={passkeys.length > 0 ? 'ok' : 'neutral'}>Passkey {passkeys.length} 台</Badge>
                  </div>
                  <p className="text-xs text-[var(--fg-muted)] mt-0.5">管理登录会话状态、TOTP 验证器与 Passkey 凭证</p>
                </div>
              </div>
              <div className="flex items-center gap-1.5 shrink-0 flex-wrap">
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

            <div className="p-[18px] space-y-3.5">
              {/* 当前登录会话持久化状态摘要 */}
              <Well padding="sm" className="flex items-center justify-between gap-3 flex-wrap">
                <div className="flex items-start gap-2.5 min-w-0">
                  <Monitor className="h-4 w-4 text-[var(--accent-text)] shrink-0 mt-0.5" />
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="text-xs font-medium text-[var(--fg-primary)]">当前登录会话</span>
                      <Badge tone={remember ? 'info' : 'neutral'}>
                        {remember ? '持久登录' : '本次浏览器会话'}
                      </Badge>
                    </div>
                    <p className="mt-0.5 text-xs text-[var(--fg-muted)]">
                      {remember
                        ? '令牌保存在本地存储，关闭浏览器后仍保持登录状态；公共设备使用后请退出登录。'
                        : '令牌仅保存在当前会话（未写入持久存储），关闭标签页或浏览器后自动退出。'}
                    </p>
                  </div>
                </div>
              </Well>

              {/* Passkey 列表（完整加载态 / 报错态 / 空态） */}
              {passkeysQ.isLoading ? (
                <div className="space-y-2" aria-busy="true" aria-label="正在加载 Passkey 列表">
                  <Skeleton className="h-11 w-full" />
                </div>
              ) : passkeysQ.isError ? (
                <QueryErrorState
                  framed={false}
                  title="加载 Passkey 设备列表失败"
                  error={passkeysQ.error}
                  onRetry={() => void passkeysQ.refetch()}
                  retrying={passkeysQ.isFetching}
                  className="py-5"
                />
              ) : passkeys.length === 0 ? (
                <Well padding="sm" className="text-xs text-[var(--fg-muted)]">
                  暂未绑定 Passkey 设备
                </Well>
              ) : (
                <Well padding="none" className="divide-y divide-[var(--mp-hairline)] overflow-hidden">
                  {passkeys.map(pk => (
                    <div key={pk.id} className="px-3.5 py-2.5 flex items-center justify-between gap-2 text-xs">
                      <div className="min-w-0">
                        <span className="font-medium text-[var(--fg-primary)]">{pk.name}</span>
                        <span className="ml-2 text-[var(--fg-muted)] tabular-nums">
                          添加于 {formatRelativeTime(pk.created_at)}
                        </span>
                      </div>
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        className="shrink-0"
                        onClick={() => openDeletePasskeyConfirm(pk)}
                        title="移除 Passkey"
                        aria-label={`移除 Passkey ${pk.name}`}
                      >
                        <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                      </Button>
                    </div>
                  ))}
                </Well>
              )}
            </div>
          </Surface>
        </div>
      </div>

      {/* 未保存个人资料吸底条 */}
      <UnsavedChangesBar
        visible={isProfileDirty}
        count={profileDirtyCount}
        saving={saveProfileMut.isPending}
        saveDisabled={emailInvalid}
        onSave={() => saveProfileMut.mutate()}
        onDiscard={resetProfileForm}
        saveText="保存资料"
        discardText="放弃更改"
      />

      {/* 签发 MCP 令牌弹窗（明文展示态严格防误关 + .mp-privacy + 复制确认 + 客户端配置片段） */}
      <Dialog
        open={createKeyOpen}
        onOpenChange={next => {
          if (!next && createdPlainKey) {
            return
          }
          setCreateKeyOpen(next)
        }}
      >
        <DialogContent
          size="sm"
          hideClose={Boolean(createdPlainKey)}
          onPointerDownOutside={e => {
            if (createdPlainKey) e.preventDefault()
          }}
          onEscapeKeyDown={e => {
            if (createdPlainKey) e.preventDefault()
          }}
        >
          <DialogHeader>
            <DialogTitle>签发个人 MCP 令牌</DialogTitle>
            <DialogDescription>mpm_ 令牌仅允许访问 MCP 端点，明文仅展示一次</DialogDescription>
          </DialogHeader>

          {createdPlainKey ? (
            <>
              <DialogBody className="space-y-3.5">
                <InlineNote tone="warn">
                  请立即复制并妥善保存下方令牌，关闭此窗口后将无法再次查看明文。
                </InlineNote>

                <div className="flex items-center gap-2">
                  <Input
                    readOnly
                    value={createdPlainKey}
                    aria-label="新签发的个人 MCP 令牌"
                    className="font-mono text-xs mp-privacy"
                  />
                  <Button
                    size="sm"
                    variant={keyCopied ? 'tonal' : 'secondary'}
                    aria-label="复制新签发的个人 MCP 令牌"
                    onClick={async () => {
                      const ok = await copyTextToClipboard(createdPlainKey)
                      if (ok) {
                        setKeyCopied(true)
                        setConfirmCloseWithoutCopy(false)
                        toast.success('已复制至剪贴板')
                      } else {
                        toast.error('复制个人 MCP 令牌失败，请手动选中复制')
                      }
                    }}
                  >
                    {keyCopied ? (
                      <>
                        <Check className="h-3.5 w-3.5" />
                        已复制
                      </>
                    ) : (
                      <>
                        <Copy className="h-3.5 w-3.5" />
                        复制
                      </>
                    )}
                  </Button>
                </div>

                {/* 可折叠 MCP 客户端配置片段 */}
                <div className="space-y-2">
                  <button
                    type="button"
                    aria-expanded={snippetOpen}
                    onClick={() => setSnippetOpen(v => !v)}
                    className="mp-touch-target inline-flex items-center gap-1 text-xs font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
                  >
                    {snippetOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                    <span>MCP 客户端配置片段（含端点与 Bearer 令牌）</span>
                  </button>

                  <Collapsible open={snippetOpen}>
                    <div className="space-y-2 pt-1">
                      <CodeBlock className="mp-privacy max-h-48 overflow-y-auto">{mcpClientConfigSnippet}</CodeBlock>
                      <Button
                        size="xs"
                        variant={snippetCopied ? 'tonal' : 'secondary'}
                        onClick={async () => {
                          const ok = await copyTextToClipboard(mcpClientConfigSnippet)
                          if (ok) {
                            setSnippetCopied(true)
                            setKeyCopied(true)
                            setConfirmCloseWithoutCopy(false)
                            toast.success('已复制 MCP 客户端配置片段')
                          } else {
                            toast.error('复制配置片段失败，请手动选中复制')
                          }
                        }}
                      >
                        {snippetCopied ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
                        {snippetCopied ? '已复制配置片段' : '一键复制配置片段'}
                      </Button>
                    </div>
                  </Collapsible>
                </div>

                {confirmCloseWithoutCopy && !keyCopied && (
                  <InlineNote tone="err" role="alert">
                    您尚未复制该令牌，关闭后将永久无法再次查看明文。请先点击上方「复制」，或点击「仍要关闭」确认放弃查看。
                  </InlineNote>
                )}
              </DialogBody>
              <DialogFooter>
                {confirmCloseWithoutCopy && !keyCopied ? (
                  <>
                    <Button variant="ghost" size="sm" onClick={() => setConfirmCloseWithoutCopy(false)}>
                      返回复制
                    </Button>
                    <Button variant="danger" size="sm" onClick={closeCreatedKeyDialog}>
                      仍要关闭
                    </Button>
                  </>
                ) : (
                  <Button variant="primary" size="sm" onClick={handleRequestCloseCreatedKey}>
                    我已保存
                  </Button>
                )}
              </DialogFooter>
            </>
          ) : (
            <form
              onSubmit={e => {
                e.preventDefault()
                if (keyName.trim() && !createMcpKeyMut.isPending) {
                  createMcpKeyMut.mutate()
                }
              }}
            >
              <DialogBody className="space-y-3.5">
                <div>
                  <Label htmlFor={`${uid}-key-name`}>令牌名称</Label>
                  <Input
                    id={`${uid}-key-name`}
                    autoFocus
                    autoComplete="off"
                    value={keyName}
                    onChange={e => setKeyName(e.target.value)}
                    placeholder="例如 Claude Desktop / Cursor"
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-key-expires`}>有效期（天）</Label>
                  <NumberInput
                    id={`${uid}-key-expires`}
                    min={1}
                    allowEmpty
                    value={expiresDays}
                    onValueChange={v => setExpiresDays(String(v))}
                    onEmpty={() => setExpiresDays('')}
                    placeholder="留空永不过期"
                  />
                </div>
              </DialogBody>
              <DialogFooter>
                <Button variant="ghost" size="sm" onClick={() => setCreateKeyOpen(false)}>
                  取消
                </Button>
                <Button
                  type="submit"
                  variant="primary"
                  size="sm"
                  disabled={!keyName.trim()}
                  loading={createMcpKeyMut.isPending}
                >
                  签发令牌
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>

      {/* 吊销 / 删除令牌确认弹窗 */}
      <DangerConfirmDialog
        open={Boolean(revokeTarget)}
        onOpenChange={open => {
          if (!open) setRevokeTarget(null)
        }}
        title={revokeTarget?.is_expired ? '删除已过期 MCP 令牌？' : '吊销 MCP 令牌？'}
        description={
          revokeTarget
            ? revokeTarget.is_expired
              ? `确认删除已过期令牌「${revokeTarget.name}」的记录？`
              : `确认吊销令牌「${revokeTarget.name}」？`
            : undefined
        }
        impacts={
          revokeTarget?.is_expired
            ? ['该令牌已过期，删除后仅清理列表记录，不影响其他有效令牌']
            : [
                '使用该 mpm_ 密钥的外部客户端（如 Claude Desktop / Cursor）将立即失去访问权限',
                '该令牌无法恢复，如需继续使用需重新签发',
              ]
        }
        confirmText={revokeTarget?.is_expired ? '删除记录' : '吊销令牌'}
        loading={revokeMcpKeyMut.isPending}
        onConfirm={() => {
          if (revokeTarget) revokeMcpKeyMut.mutate(revokeTarget.key_id)
        }}
      />

      {/* 配置 OTP 弹窗（二维码/密钥展示期防外点/Esc 误关 + .mp-privacy + 数字清洗与回车提交） */}
      <Dialog
        open={otpOpen}
        onOpenChange={next => {
          if (!next) {
            setOtpOpen(false)
            setOtpCode('')
          } else {
            setOtpOpen(true)
          }
        }}
      >
        <DialogContent
          size="sm"
          onPointerDownOutside={e => {
            if (otpUri || otpSecret) e.preventDefault()
          }}
          onEscapeKeyDown={e => {
            if (otpUri || otpSecret) e.preventDefault()
          }}
        >
          <DialogHeader>
            <DialogTitle>绑定身份验证器 (OTP)</DialogTitle>
            <DialogDescription>使用手机验证器扫描下方二维码或手动录入密钥，并输入 6 位动态验证码</DialogDescription>
          </DialogHeader>
          <form
            onSubmit={e => {
              e.preventDefault()
              if (otpCode.length === 6 && !verifyOtpMut.isPending) {
                verifyOtpMut.mutate()
              }
            }}
          >
            <DialogBody className="space-y-3.5">
              {otpUri && (
                <div className="flex flex-col items-center gap-2">
                  <div className="rounded-xl bg-white p-2.5 border border-[var(--border-subtle)]">
                    <QrCodeSvg value={otpUri} size={184} aria-label="OTP 绑定二维码" />
                  </div>
                  <span className="text-xs text-[var(--fg-muted)]">支持 Google Authenticator / 1Password / Apple 密码</span>
                </div>
              )}
              {otpSecret && (
                <Well padding="sm" className="space-y-1.5">
                  <div className="text-xs text-[var(--fg-muted)]">手动录入密钥 (Base32)</div>
                  <div className="flex items-center gap-2">
                    <code className="flex-1 font-mono text-xs text-[var(--fg-primary)] break-all mp-privacy">
                      {otpSecret}
                    </code>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      aria-label="复制 OTP 手动密钥"
                      className="shrink-0"
                      onClick={async () => {
                        const ok = await copyTextToClipboard(otpSecret)
                        if (ok) toast.success('已复制密钥')
                        else toast.error('复制 OTP 密钥失败，请手动选中复制')
                      }}
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </Well>
              )}
              <div>
                <Label htmlFor={`${uid}-otp-code`}>6 位验证码</Label>
                <Input
                  id={`${uid}-otp-code`}
                  type="text"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  value={otpCode}
                  onChange={e => setOtpCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
                  placeholder="输入验证器显示的 6 位数字"
                  className="font-mono tracking-[0.2em]"
                />
              </div>
            </DialogBody>
            <DialogFooter>
              <Button variant="ghost" size="sm" onClick={() => setOtpOpen(false)}>
                取消
              </Button>
              <Button
                type="submit"
                variant="primary"
                size="sm"
                disabled={otpCode.length < 6}
                loading={verifyOtpMut.isPending}
              >
                验证并启用
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      {/* 注册 WebAuthn Passkey 弹窗（精简聚焦，不重复渲染外层已绑定列表） */}
      <Dialog open={passkeyDialogOpen} onOpenChange={setPasskeyDialogOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <Fingerprint className="h-4 w-4 text-[var(--accent-text)]" />
              注册 Passkey 通行密钥
            </DialogTitle>
            <DialogDescription>绑定本机 Touch ID / Face ID / Windows Hello 或硬件安全密钥实现无密码登录</DialogDescription>
          </DialogHeader>
          <form
            onSubmit={e => {
              e.preventDefault()
              if (passkeyName.trim() && !passkeyEnvError) {
                void registerPasskey()
              }
            }}
          >
            <DialogBody className="space-y-3.5">
              <InlineNote tone="warn">
                通行密钥严格绑定当前访问域名（RP ID），更换访问域名或改用裸 IP 将无法使用该凭证登录。
              </InlineNote>

              {passkeyEnvError && (
                <InlineNote tone="err" role="alert">
                  {passkeyEnvError}
                </InlineNote>
              )}

              <div>
                <Label htmlFor={`${uid}-passkey-name`}>凭证设备名称</Label>
                <Input
                  id={`${uid}-passkey-name`}
                  autoFocus
                  autoComplete="off"
                  value={passkeyName}
                  onChange={e => setPasskeyName(e.target.value)}
                  placeholder="例如 MacBook Touch ID / iPhone / YubiKey"
                  disabled={passkeyRegistering || Boolean(passkeyEnvError)}
                />
              </div>
            </DialogBody>
            <DialogFooter>
              <Button variant="ghost" size="sm" onClick={() => setPasskeyDialogOpen(false)}>
                关闭
              </Button>
              <Button
                type="submit"
                variant="primary"
                size="sm"
                disabled={!passkeyName.trim() || Boolean(passkeyEnvError)}
                loading={passkeyRegistering}
              >
                <Plus className="h-3.5 w-3.5" />
                开始注册
              </Button>
            </DialogFooter>
          </form>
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
          <form
            onSubmit={e => {
              e.preventDefault()
              if (mfaConfirmPassword) submitMfaPasswordConfirm()
            }}
          >
            <DialogBody className="space-y-3">
              <div>
                <Label htmlFor={`${uid}-mfa-confirm-password`}>当前登录密码</Label>
                <PasswordInput
                  id={`${uid}-mfa-confirm-password`}
                  autoComplete="current-password"
                  autoFocus
                  value={mfaConfirmPassword}
                  onChange={setMfaConfirmPassword}
                  placeholder="请输入当前登录密码"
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
                type="submit"
                variant="danger"
                size="sm"
                disabled={!mfaConfirmPassword}
                loading={disableOtpMut.isPending || deletePasskeyMut.isPending}
              >
                {mfaConfirmAction?.kind === 'delete-passkey' ? '确认移除' : '确认停用'}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      {/* 退出登录确认弹窗（统一使用设计系统 ConfirmDialog） */}
      <ConfirmDialog
        open={logoutOpen}
        onOpenChange={setLogoutOpen}
        title="退出登录"
        description="确定退出当前账号会话并返回登录页？"
        confirmText="确认退出"
        cancelText="取消"
        tone="danger"
        onConfirm={() => {
          resetSession()
          navigate('/login', { replace: true })
        }}
      />

      {guardDialog}
    </div>
  )
}
