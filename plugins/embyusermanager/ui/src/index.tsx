import { useEffect, useMemo, useState } from 'react'

interface PluginPanelProps {
  pluginId: string
  sdk: any
}

const APPROVAL_STATUS_META: Record<string, { label: string; tone: 'warn' | 'ok' | 'info' | 'err' | 'neutral' }> = {
  pending: { label: '待审批', tone: 'warn' },
  approved: { label: '已通过', tone: 'ok' },
  manual: { label: '已手动入库', tone: 'info' },
  rejected: { label: '已拒绝', tone: 'err' },
}

interface EmbyPolicyForm {
  is_admin: boolean
  is_disabled: boolean
  is_hidden: boolean
  enable_all_folders: boolean
  enabled_folders: string[]
  enable_remote_access: boolean
  enable_downloading: boolean
  enable_video_transcoding: boolean
  enable_audio_transcoding: boolean
  simultaneous_stream_limit: number
}

const DEFAULT_POLICY: EmbyPolicyForm = {
  is_admin: false,
  is_disabled: false,
  is_hidden: false,
  enable_all_folders: true,
  enabled_folders: [],
  enable_remote_access: true,
  enable_downloading: false,
  enable_video_transcoding: true,
  enable_audio_transcoding: true,
  simultaneous_stream_limit: 0,
}

function formatShortTime(raw?: string | null): string {
  if (!raw) return ''
  const d = new Date(raw)
  if (Number.isNaN(d.getTime())) return String(raw).slice(0, 16)
  const mm = String(d.getMonth() + 1).padStart(2, '0')
  const dd = String(d.getDate()).padStart(2, '0')
  const hh = String(d.getHours()).padStart(2, '0')
  const mi = String(d.getMinutes()).padStart(2, '0')
  return `${mm}-${dd} ${hh}:${mi}`
}

/**
 * EmbyUserManager 完整精简面板（零独立 React 打包，原生复用主站 Quiet Workbench 原语）。
 */
export default function EmbyUserManagerPanel({ pluginId = 'EmbyUserManager', sdk }: PluginPanelProps) {
  const { ui, api, toast, lucide } = sdk
  const {
    Surface,
    Button,
    Badge,
    StatusDot,
    Input,
    SearchInput,
    NumberInput,
    Label,
    Select,
    Switch,
    Checkbox,
    Skeleton,
    Tabs,
    TabsList,
    TabsTrigger,
    TabsContent,
    Dialog,
    DialogContent,
    DialogHeader,
    DialogTitle,
    DialogDescription,
    DialogBody,
    DialogFooter,
  } = ui
  const {
    UserPlus,
    RefreshCw,
    Check,
    X,
    Trash2,
    Shield,
    Save,
    Users,
    Edit3,
    Copy,
    Folder,
    Film,
    KeyRound,
    CheckCircle2,
  } = lucide

  const base = `plugin/${encodeURIComponent(pluginId)}/action`

  const [servers, setServers] = useState<any[]>([])
  const [users, setUsers] = useState<any[]>([])
  const [approvals, setApprovals] = useState<any[]>([])
  const [userSearch, setUserSearch] = useState('')
  const [userAccessFilter, setUserAccessFilter] = useState<'all' | 'allowed' | 'blocked'>('all')
  const [approvalFilter, setApprovalFilter] = useState<'all' | 'pending' | 'done'>('all')
  const [config, setConfig] = useState<any>({
    enabled: true,
    allow_mode: 'all',
    allowed_servers: [] as string[],
    allow_emby_admin: true,
    subscribe_approval_enabled: false,
    approval_notify_telegram: true,
    approval_tg_chat_id: '',
  })
  const [busy, setBusy] = useState<string | null>(null)

  // 新建用户弹窗与生成密码结果横幅
  const [createOpen, setCreateOpen] = useState(false)
  const [newUser, setNewUser] = useState({
    server: '',
    username: '',
    password: '',
    copy_from_user_id: '',
    add_to_whitelist: false,
    add_to_approval_bypass: false,
  })
  const [createdBanner, setCreatedBanner] = useState<{ server: string; username: string; password: string } | null>(null)

  // 管理用户弹窗（完整 Emby Policy / 媒体库 / 改名 / 改密 / MP 状态 / 用户订阅）
  const [manageUser, setManageUser] = useState<any | null>(null)
  const [manageTab, setManageTab] = useState<'account' | 'subscribes'>('account')
  const [manageServer, setManageServer] = useState('')
  const [manageLoading, setManageLoading] = useState(false)
  const [manageUserId, setManageUserId] = useState('')
  const [manageNewName, setManageNewName] = useState('')
  const [manageNewPassword, setManageNewPassword] = useState('')
  const [manageMpActive, setManageMpActive] = useState(true)
  const [manageFolders, setManageFolders] = useState<Array<{ id: string; name: string }>>([])
  const [managePolicy, setManagePolicy] = useState<EmbyPolicyForm>(DEFAULT_POLICY)
  const [manageSubs, setManageSubs] = useState<any[]>([])
  const [manageSubsLoading, setManageSubsLoading] = useState(false)

  // 可选范围删除弹窗
  const [deleteTarget, setDeleteTarget] = useState<any | null>(null)
  const [deleteOpts, setDeleteOpts] = useState({
    delete_from_emby: true,
    delete_mp_user: true,
    delete_subscribes: false,
  })

  const loadAll = async () => {
    setBusy('load')
    try {
      const [ov, appr] = await Promise.all([
        api.get(`${base}/overview`).catch(() => ({ data: {} })),
        api.get(`${base}/approvals`).catch(() => ({ data: [] })),
      ])
      const d = ov?.data || {}
      const srvList = Array.isArray(d.servers) ? d.servers : []
      setServers(srvList)
      setUsers(Array.isArray(d.users) ? d.users : [])
      if (d.config) {
        setConfig((p: any) => ({
          ...p,
          ...d.config,
          allowed_servers: Array.isArray(d.config.allowed_servers) ? d.config.allowed_servers : [],
        }))
      }
      if (srvList.length > 0) {
        setNewUser(p => (p.server ? p : { ...p, server: srvList[0].name }))
      }
      const apprRaw = Array.isArray(appr?.data) ? appr.data : appr?.data?.items || []
      setApprovals(apprRaw.length > 0 ? apprRaw : Array.isArray(d.approvals) ? d.approvals : [])
    } finally {
      setBusy(null)
    }
  }

  useEffect(() => {
    void loadAll()
  }, [])

  // 加载单个 Emby 用户的实时策略与媒体库列表
  const loadEmbyDetail = async (userRow: any, targetServer: string) => {
    const acc = userRow?.server_accounts?.[targetServer]
    const uid = acc?.user_id || userRow?.emby_id || ''
    setManageServer(targetServer)
    setManageUserId(uid)
    if (!uid) {
      setManageFolders([])
      setManagePolicy(DEFAULT_POLICY)
      return
    }
    setManageLoading(true)
    try {
      const res = await api.get(`${base}/emby/user`, { server: targetServer, user_id: uid })
      const d = res?.data || {}
      if (res?.success === false) {
        toast.error(res?.message || '读取 Emby 用户策略失败')
      }
      const pol = d.policy || {}
      setManagePolicy({
        is_admin: Boolean(pol.is_admin),
        is_disabled: Boolean(pol.is_disabled),
        is_hidden: Boolean(pol.is_hidden),
        enable_all_folders: pol.enable_all_folders !== false,
        enabled_folders: Array.isArray(pol.enabled_folders) ? pol.enabled_folders.map(String) : [],
        enable_remote_access: pol.enable_remote_access !== false,
        enable_downloading: Boolean(pol.enable_downloading),
        enable_video_transcoding: pol.enable_video_transcoding !== false,
        enable_audio_transcoding: pol.enable_audio_transcoding !== false,
        simultaneous_stream_limit: Number(pol.simultaneous_stream_limit) || 0,
      })
      const fList = Array.isArray(d.folders)
        ? d.folders
        : servers.find(s => s.name === targetServer)?.folders || []
      setManageFolders(
        fList
          .map((f: any) => ({ id: String(f.id ?? f.Id ?? ''), name: String(f.name ?? f.Name ?? '') }))
          .filter((f: any) => f.id && f.name),
      )
    } catch (err: any) {
      toast.error(err?.message || '加载用户策略失败')
    } finally {
      setManageLoading(false)
    }
  }

  const loadUserSubscribes = async (username: string) => {
    setManageSubsLoading(true)
    try {
      const res = await api.get(`${base}/user/subscribes`, { username })
      setManageSubs(Array.isArray(res?.data) ? res.data : [])
    } catch {
      setManageSubs([])
    } finally {
      setManageSubsLoading(false)
    }
  }

  const openManageDialog = (userRow: any, initialTab: 'account' | 'subscribes' = 'account') => {
    const firstSrv = (userRow.emby_servers && userRow.emby_servers[0]) || ''
    setManageUser(userRow)
    setManageTab(initialTab)
    setManageNewName(userRow.username || '')
    setManageNewPassword('')
    setManageMpActive(userRow.is_active !== false)
    setManageSubs([])
    if (firstSrv) {
      void loadEmbyDetail(userRow, firstSrv)
    } else {
      setManageServer('')
      setManageUserId('')
      setManageFolders([])
      setManagePolicy(DEFAULT_POLICY)
    }
    void loadUserSubscribes(userRow.username)
  }

  const saveManagedUser = async () => {
    if (!manageUser) return
    setBusy('save-user')
    try {
      if (manageUserId) {
        const nextName = manageNewName.trim()
        const payload: Record<string, any> = {
          server: manageServer,
          user_id: manageUserId,
          username: manageUser.username,
          new_username: nextName || manageUser.username,
          policy: managePolicy,
        }
        if (manageNewPassword.trim()) {
          payload.change_password = true
          payload.new_password = manageNewPassword.trim()
        }
        if (manageUser.registered_in_mp) {
          payload.mp_is_active = manageMpActive
        }
        const res = await api.post(`${base}/emby/user/update`, payload)
        if (res?.success === false) {
          toast.error(res?.message || '保存用户信息失败')
          return
        }
        toast.success(res?.message || '用户信息已更新')
      } else if (manageUser.registered_in_mp) {
        const res = await api.post(`${base}/user/status`, {
          username: manageUser.username,
          is_active: manageMpActive,
        })
        if (res?.success === false) {
          toast.error(res?.message || '更新状态失败')
          return
        }
        toast.success(res?.message || '本地账号状态已更新')
      }
      setManageUser(null)
      void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '保存失败')
    } finally {
      setBusy(null)
    }
  }

  const createUser = async () => {
    if (!newUser.username.trim()) {
      toast.error('请输入用户名')
      return
    }
    setBusy('create')
    try {
      const res = await api.post(`${base}/emby/user/create`, {
        server: newUser.server || servers[0]?.name || '',
        username: newUser.username.trim(),
        password: newUser.password.trim(),
        copy_from_user_id: newUser.copy_from_user_id,
        add_to_whitelist: newUser.add_to_whitelist,
        add_to_approval_bypass: newUser.add_to_approval_bypass,
      })
      if (res?.success === false) {
        toast.error(res.message || '新建用户失败')
      } else {
        toast.success(res?.message || `已创建用户 ${newUser.username}`)
        if (res?.data?.password) {
          setCreatedBanner({
            server: res.data.server || newUser.server || '',
            username: res.data.username || newUser.username.trim(),
            password: res.data.password,
          })
        }
        setCreateOpen(false)
        setNewUser(p => ({
          ...p,
          username: '',
          password: '',
          add_to_whitelist: false,
          add_to_approval_bypass: false,
        }))
        void loadAll()
      }
    } catch (err: any) {
      toast.error(err?.message || '新建用户失败')
    } finally {
      setBusy(null)
    }
  }

  const toggleAccessList = async (username: string, listType: 'whitelist' | 'blacklist' | 'approval_bypass', add: boolean) => {
    try {
      const res = await api.post(`${base}/user/access-list`, { username, list_type: listType, action: add ? 'add' : 'remove' })
      if (res?.success === false) {
        toast.error(res?.message || '操作失败')
        return
      }
      toast.success(res?.message || '权限已更新')
      void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '操作失败')
    }
  }

  const openDeleteDialog = (u: any) => {
    const hasEmby = Array.isArray(u.emby_servers) && u.emby_servers.length > 0
    setDeleteTarget(u)
    setDeleteOpts({
      delete_from_emby: hasEmby,
      delete_mp_user: Boolean(u.registered_in_mp ?? true),
      delete_subscribes: false,
    })
  }

  const confirmDeleteUser = async () => {
    if (!deleteTarget) return
    if (!deleteOpts.delete_from_emby && !deleteOpts.delete_mp_user && !deleteOpts.delete_subscribes) {
      toast.error('请至少选择一项要清理的内容')
      return
    }
    setBusy('delete')
    try {
      const res = await api.post(`${base}/user/delete`, {
        username: deleteTarget.username,
        emby_servers: deleteTarget.emby_servers || [],
        delete_from_emby: deleteOpts.delete_from_emby,
        delete_mp_user: deleteOpts.delete_mp_user,
        delete_subscribes: deleteOpts.delete_subscribes,
      })
      if (res?.success === false) {
        toast.error(res?.message || '删除用户失败')
        return
      }
      toast.success(res?.message || `已处理用户 ${deleteTarget.username}`)
      setDeleteTarget(null)
      void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '删除用户失败')
    } finally {
      setBusy(null)
    }
  }

  const handleApproval = async (requestId: string, decision: 'approve' | 'manual' | 'reject') => {
    setBusy(`appr-${requestId}`)
    try {
      const res = await api.post(`${base}/approval/action`, { request_id: requestId, action: decision })
      if (res?.success === false) {
        toast.error(res?.message || '审批失败')
        return
      }
      toast.success(res?.message || '审批已处理')
      void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '审批失败')
    } finally {
      setBusy(null)
    }
  }

  const saveConfig = async () => {
    setBusy('cfg')
    try {
      const res = await api.post(`${base}/config`, config)
      if (res?.success === false) {
        toast.error(res?.message || '保存失败')
        return
      }
      toast.success(res?.message || '准入设置已保存')
      void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '保存失败')
    } finally {
      setBusy(null)
    }
  }

  const toggleAllowedServer = (name: string) => {
    setConfig((p: any) => {
      const cur: string[] = Array.isArray(p.allowed_servers) ? p.allowed_servers : []
      const next = cur.includes(name) ? cur.filter(s => s !== name) : [...cur, name]
      return { ...p, allowed_servers: next }
    })
  }

  const toggleManageFolder = (id: string) => {
    setManagePolicy(p => ({
      ...p,
      enabled_folders: p.enabled_folders.includes(id)
        ? p.enabled_folders.filter(x => x !== id)
        : [...p.enabled_folders, id],
    }))
  }

  const pendingApprovals = useMemo(() => approvals.filter((a: any) => a.status === 'pending'), [approvals])
  const totalSubs = useMemo(
    () => users.reduce((acc, u) => acc + (Number(u.total_sub_count ?? u.subscribe_count) || 0), 0),
    [users],
  )

  const filteredUsers = useMemo(() => {
    const q = userSearch.trim().toLowerCase()
    return users.filter((u: any) => {
      if (userAccessFilter === 'allowed' && u.access_status === 'blocked') return false
      if (userAccessFilter === 'blocked' && u.access_status !== 'blocked') return false
      if (!q) return true
      return `${u.username || ''} ${(u.emby_servers || []).join(' ')}`.toLowerCase().includes(q)
    })
  }, [users, userSearch, userAccessFilter])

  const filteredApprovals = useMemo(() => {
    if (approvalFilter === 'pending') return approvals.filter((a: any) => a.status === 'pending')
    if (approvalFilter === 'done') return approvals.filter((a: any) => a.status !== 'pending')
    return approvals
  }, [approvals, approvalFilter])

  return (
    <div className="space-y-4">
      {/* 紧凑单行概览与主操作栏 */}
      <Surface padding="sm" className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <span className="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
            <Users className="h-3.5 w-3.5 text-[var(--accent-primary)]" />
            <span>服务器</span>
            <b className="font-mono tabular-nums text-[var(--fg-primary)]">{servers.length}</b>
          </span>
          <span className="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
            <span>成员</span>
            <b className="font-mono tabular-nums text-[var(--fg-primary)]">{users.length}</b>
          </span>
          <span className="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
            <span>订阅</span>
            <b className="font-mono tabular-nums text-[var(--fg-primary)]">{totalSubs}</b>
          </span>
          <span
            className={`inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md ${
              pendingApprovals.length > 0
                ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]'
            }`}
          >
            <span>待审批</span>
            <b className="font-mono tabular-nums">{pendingApprovals.length}</b>
          </span>
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          <Button size="xs" variant="primary" onClick={() => setCreateOpen(true)}>
            <UserPlus className="h-3.5 w-3.5" /> 新建用户
          </Button>
          <Button
            size="icon"
            variant="ghost"
            className="h-7 w-7"
            loading={busy === 'load'}
            onClick={() => void loadAll()}
            title="刷新"
          >
            <RefreshCw className="h-3.5 w-3.5" />
          </Button>
        </div>
      </Surface>

      {/* 新建用户密码凭据提示横幅（可一键复制） */}
      {createdBanner && (
        <div className="rounded-lg border border-[color-mix(in_srgb,var(--status-ok)_35%,transparent)] bg-[var(--status-ok-soft)] px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs">
          <div className="flex items-center gap-2 min-w-0 flex-wrap">
            <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)] shrink-0" />
            <span className="font-medium text-[var(--fg-primary)]">
              已创建账号（{createdBanner.server}）：
            </span>
            <span className="font-mono text-[var(--fg-primary)] mp-privacy">
              {createdBanner.username} / {createdBanner.password}
            </span>
          </div>
          <div className="flex items-center gap-1.5 shrink-0">
            <Button
              size="xs"
              variant="secondary"
              onClick={() => {
                void navigator.clipboard?.writeText(
                  `服务器：${createdBanner.server}\n账号：${createdBanner.username}\n密码：${createdBanner.password}`,
                )
                toast.info('已复制账号与密码')
              }}
            >
              <Copy className="h-3 w-3" /> 复制凭据
            </Button>
            <button
              type="button"
              onClick={() => setCreatedBanner(null)}
              aria-label="关闭提示"
              className="h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      )}

      {/* 3 个核心分段 Tab */}
      <Tabs defaultValue="users" className="space-y-3.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <TabsList variant="segmented">
            <TabsTrigger value="users" variant="segmented">
              成员 ({users.length})
            </TabsTrigger>
            <TabsTrigger value="approvals" variant="segmented">
              求片审批
              {pendingApprovals.length > 0 && (
                <span className="text-[11px] font-mono text-[var(--status-warn)]">{pendingApprovals.length}</span>
              )}
            </TabsTrigger>
            <TabsTrigger value="policy" variant="segmented">
              准入设置
            </TabsTrigger>
          </TabsList>

          <div className="flex items-center gap-2 flex-wrap">
            {users.length > 0 && (
              <div className="mp-tab-groove inline-flex items-center gap-0.5">
                {(
                  [
                    { id: 'all', label: '全部' },
                    { id: 'allowed', label: '可登录' },
                    { id: 'blocked', label: '已拦截' },
                  ] as const
                ).map(item => (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => setUserAccessFilter(item.id)}
                    className={`h-[26px] px-2.5 rounded-[6px] text-xs font-medium transition-all cursor-pointer border ${
                      userAccessFilter === item.id
                        ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                        : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]'
                    }`}
                  >
                    {item.label}
                  </button>
                ))}
              </div>
            )}
            {users.length > 3 && (
              <SearchInput
                size="sm"
                value={userSearch}
                onValueChange={setUserSearch}
                placeholder="搜索成员..."
                className="w-40 sm:w-48"
              />
            )}
          </div>
        </div>

        {/* 1. 成员管理 */}
        <TabsContent value="users">
          <Surface padding="none" className="overflow-x-auto">
            <table className="w-full text-left border-collapse text-xs">
              <thead>
                <tr className="bg-[var(--surface-recessed)] border-b border-[var(--border-hairline)] text-[var(--fg-muted)]">
                  <th className="px-4 py-2 font-medium">成员</th>
                  <th className="px-3 py-2 font-medium">服务器</th>
                  <th className="px-3 py-2 font-medium">权限与准入</th>
                  <th className="px-3 py-2 font-medium">订阅</th>
                  <th className="px-4 py-2 font-medium text-right">管理操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--border-hairline)]">
                {filteredUsers.length === 0 ? (
                  <tr>
                    <td colSpan={5} className="px-4 py-10 text-center text-[var(--fg-muted)]">
                      {users.length === 0 ? '暂无 Emby 成员' : '没有匹配的成员'}
                    </td>
                  </tr>
                ) : (
                  filteredUsers.map((u: any) => {
                    const exempt = Boolean(u.in_approval_bypass ?? u.is_approval_bypass ?? u.is_exempt)
                    const inBlacklist = Boolean(u.in_blacklist ?? u.is_blacklisted)
                    const inWhitelist = Boolean(u.in_whitelist ?? u.is_whitelisted)
                    const subCount = Number(u.total_sub_count ?? u.subscribe_count ?? 0)
                    const isBlocked = u.access_status === 'blocked' || u.emby_is_disabled || inBlacklist || u.is_active === false
                    const lastActive = formatShortTime(u.last_activity_date || u.last_login_date)

                    return (
                      <tr key={u.username} className="hover:bg-[var(--tile-bg)]">
                        <td className="px-4 py-2.5">
                          <div className="flex items-center gap-2">
                            <StatusDot status={isBlocked ? 'err' : 'ok'} />
                            <span className="font-medium text-[var(--fg-primary)] mp-privacy">{u.username}</span>
                            {u.emby_is_admin && <Badge tone="info">管理员</Badge>}
                            {u.emby_is_disabled && <Badge tone="err">Emby 禁用</Badge>}
                            {u.registered_in_mp && u.is_active === false && <Badge tone="warn">MP 停用</Badge>}
                          </div>
                          {lastActive && (
                            <div className="text-[11px] text-[var(--fg-muted)] pl-4 mt-0.5 font-mono">
                              活跃 {lastActive}
                            </div>
                          )}
                        </td>
                        <td className="px-3 py-2.5">
                          <div className="flex flex-wrap gap-1">
                            {(u.emby_servers || []).length > 0 ? (
                              (u.emby_servers || []).map((s: string) => (
                                <Badge key={s} tone="neutral">
                                  {s}
                                </Badge>
                              ))
                            ) : (
                              <span className="text-[var(--fg-muted)]">仅本地</span>
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-2.5">
                          <div className="flex flex-wrap gap-1" title={u.access_reason || ''}>
                            {inWhitelist && <Badge tone="info">白名单</Badge>}
                            {exempt && <Badge tone="ok">求片免审</Badge>}
                            {inBlacklist && <Badge tone="err">黑名单</Badge>}
                            {u.access_status === 'blocked' && !inBlacklist && (
                              <Badge tone="warn">{u.access_reason || '受限'}</Badge>
                            )}
                            {!inWhitelist && !exempt && !inBlacklist && u.access_status !== 'blocked' && (
                              <Badge tone="neutral">普通成员</Badge>
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-2.5">
                          <button
                            type="button"
                            onClick={() => openManageDialog(u, 'subscribes')}
                            className="inline-flex items-center gap-1 h-6 px-2 rounded-md bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] font-mono tabular-nums text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors"
                            title="查看该用户的订阅"
                          >
                            <Film className="h-3 w-3 opacity-70" />
                            {subCount}
                          </button>
                        </td>
                        <td className="px-4 py-2.5">
                          <div className="flex items-center justify-end gap-1 flex-wrap">
                            <Button
                              size="xs"
                              variant="tonal"
                              onClick={() => openManageDialog(u, 'account')}
                            >
                              <Edit3 className="h-3 w-3" /> 管理
                            </Button>
                            {config.allow_mode === 'whitelist' && (
                              <Button
                                size="xs"
                                variant={inWhitelist ? 'tonal' : 'secondary'}
                                onClick={() => void toggleAccessList(u.username, 'whitelist', !inWhitelist)}
                              >
                                {inWhitelist ? '移出白名单' : '白名单'}
                              </Button>
                            )}
                            <Button
                              size="xs"
                              variant={exempt ? 'tonal' : 'secondary'}
                              onClick={() => void toggleAccessList(u.username, 'approval_bypass', !exempt)}
                            >
                              {exempt ? '取消免审' : '免审'}
                            </Button>
                            <Button
                              size="xs"
                              variant="ghost"
                              onClick={() => void toggleAccessList(u.username, 'blacklist', !inBlacklist)}
                            >
                              <Shield className="h-3 w-3" /> {inBlacklist ? '解封' : '拉黑'}
                            </Button>
                            <Button
                              size="icon"
                              variant="ghost"
                              className="h-7 w-7"
                              onClick={() => openDeleteDialog(u)}
                              title="删除成员"
                            >
                              <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                            </Button>
                          </div>
                        </td>
                      </tr>
                    )
                  })
                )}
              </tbody>
            </table>
          </Surface>
        </TabsContent>

        {/* 2. 求片审批 */}
        <TabsContent value="approvals">
          <Surface padding="none" className="overflow-hidden">
            <div className="px-4 py-2.5 border-b border-[var(--border-hairline)] flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <div className="mp-tab-groove inline-flex items-center gap-0.5">
                  {(
                    [
                      { id: 'all', label: `全部 (${approvals.length})` },
                      { id: 'pending', label: `待审批 (${pendingApprovals.length})` },
                      { id: 'done', label: `已处理 (${approvals.length - pendingApprovals.length})` },
                    ] as const
                  ).map(it => (
                    <button
                      key={it.id}
                      type="button"
                      onClick={() => setApprovalFilter(it.id)}
                      className={`h-[24px] px-2 rounded-[5px] text-[11.5px] font-medium cursor-pointer border transition-all ${
                        approvalFilter === it.id
                          ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                          : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]'
                      }`}
                    >
                      {it.label}
                    </button>
                  ))}
                </div>
              </div>
              {approvals.some((a: any) => a.status !== 'pending') && (
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={async () => {
                    await api.post(`${base}/approval/clear`, {})
                    toast.success('已清理历史记录')
                    void loadAll()
                  }}
                >
                  清理已处理
                </Button>
              )}
            </div>
            <div className="divide-y divide-[var(--border-hairline)]">
              {filteredApprovals.length === 0 ? (
                <div className="py-10 text-center text-xs text-[var(--fg-muted)]">暂无求片审批</div>
              ) : (
                filteredApprovals.map((a: any) => {
                  const st = APPROVAL_STATUS_META[a.status] || { label: a.status, tone: 'neutral' as const }
                  const reqId = a.request_id || a.id
                  const title = a.title || a.name || '未命名求片'
                  const seasonText = a.season != null ? `第 ${a.season} 季` : ''
                  return (
                    <div
                      key={a.id || reqId}
                      className="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3"
                    >
                      <div className="min-w-0 space-y-1">
                        <div className="flex items-center gap-2 flex-wrap">
                          <Badge tone={st.tone}>{st.label}</Badge>
                          <span className="text-[13px] font-semibold text-[var(--fg-primary)]">{title}</span>
                          {seasonText && <Badge tone="neutral">{seasonText}</Badge>}
                          {a.year && <span className="text-xs font-mono text-[var(--fg-muted)]">({a.year})</span>}
                          <span className="text-xs text-[var(--fg-muted)] mp-privacy">· {a.username}</span>
                          {a.created_at && (
                            <span className="text-[11px] font-mono text-[var(--fg-muted)]">{a.created_at}</span>
                          )}
                        </div>
                        {(a.note || a.overview) && (
                          <div className="text-xs text-[var(--fg-secondary)] line-clamp-1">{a.note || a.overview}</div>
                        )}
                      </div>
                      {a.status === 'pending' && (
                        <div className="flex items-center gap-1.5 shrink-0">
                          <Button
                            size="xs"
                            variant="primary"
                            loading={busy === `appr-${reqId}`}
                            onClick={() => void handleApproval(reqId, 'approve')}
                          >
                            <Check className="h-3 w-3" /> 通过
                          </Button>
                          <Button
                            size="xs"
                            variant="secondary"
                            loading={busy === `appr-${reqId}`}
                            onClick={() => void handleApproval(reqId, 'manual')}
                          >
                            手动入库
                          </Button>
                          <Button
                            size="xs"
                            variant="danger"
                            loading={busy === `appr-${reqId}`}
                            onClick={() => void handleApproval(reqId, 'reject')}
                          >
                            <X className="h-3 w-3" /> 拒绝
                          </Button>
                        </div>
                      )}
                    </div>
                  )
                })
              )}
            </div>
          </Surface>
        </TabsContent>

        {/* 3. 准入设置 */}
        <TabsContent value="policy">
          <Surface padding="md" className="space-y-4">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
              <div>
                <Label>登录准入模式</Label>
                <Select
                  value={config.allow_mode || 'all'}
                  onValueChange={(v: string) => setConfig((p: any) => ({ ...p, allow_mode: v }))}
                  options={[
                    { value: 'all', label: '全部允许' },
                    { value: 'blacklist', label: '黑名单拦截' },
                    { value: 'whitelist', label: '仅白名单允许' },
                  ]}
                />
              </div>
              <div>
                <Label>审批通知 Telegram Chat ID（可选）</Label>
                <Input
                  value={config.approval_tg_chat_id || ''}
                  onChange={(e: any) => setConfig((p: any) => ({ ...p, approval_tg_chat_id: e.target.value }))}
                  placeholder="留空走系统默认通知渠道"
                  className="font-mono text-xs mp-privacy"
                />
              </div>
            </div>

            {servers.length > 0 && (
              <div>
                <Label>允许登录的 Emby 服务器（不选表示全部允许）</Label>
                <div className="flex flex-wrap gap-1.5 mt-1">
                  {servers.map(s => {
                    const active = (config.allowed_servers || []).includes(s.name)
                    return (
                      <button
                        key={s.name}
                        type="button"
                        onClick={() => toggleAllowedServer(s.name)}
                        className={`h-7 px-2.5 rounded-md text-xs font-medium border transition-colors cursor-pointer ${
                          active
                            ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)] border-[color-mix(in_srgb,var(--accent-primary)_40%,transparent)]'
                            : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)]'
                        }`}
                      >
                        {s.name}
                      </button>
                    )
                  })}
                </div>
              </div>
            )}

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[40px]">
                <span className="text-xs text-[var(--fg-primary)]">允许 Emby 管理员登录</span>
                <Switch
                  checked={config.allow_emby_admin !== false}
                  onCheckedChange={(v: boolean) => setConfig((p: any) => ({ ...p, allow_emby_admin: v }))}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[40px]">
                <span className="text-xs text-[var(--fg-primary)]">普通成员求片需审批</span>
                <Switch
                  checked={Boolean(config.subscribe_approval_enabled)}
                  onCheckedChange={(v: boolean) => setConfig((p: any) => ({ ...p, subscribe_approval_enabled: v }))}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[40px]">
                <span className="text-xs text-[var(--fg-primary)]">审批推送至 Telegram</span>
                <Switch
                  checked={Boolean(config.approval_notify_telegram)}
                  onCheckedChange={(v: boolean) => setConfig((p: any) => ({ ...p, approval_notify_telegram: v }))}
                />
              </div>
            </div>

            <div className="flex justify-end">
              <Button size="sm" variant="primary" loading={busy === 'cfg'} onClick={() => void saveConfig()}>
                <Save className="h-3.5 w-3.5" /> 保存设置
              </Button>
            </div>
          </Surface>
        </TabsContent>
      </Tabs>

      {/* ==================== 管理用户弹窗（核心 Emby 账号与权限 CRUD） ==================== */}
      <Dialog open={Boolean(manageUser)} onOpenChange={(open: boolean) => (!open ? setManageUser(null) : undefined)}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <span>管理用户</span>
              <span className="font-mono text-[var(--accent-primary)] mp-privacy">{manageUser?.username}</span>
            </DialogTitle>
            <DialogDescription>调整 Emby 账号密码、播放与媒体库权限，或查看名下订阅</DialogDescription>
          </DialogHeader>

          <DialogBody className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="mp-tab-groove inline-flex items-center gap-0.5">
                <button
                  type="button"
                  onClick={() => setManageTab('account')}
                  className={`h-7 px-3 rounded-[6px] text-xs font-medium cursor-pointer border transition-all ${
                    manageTab === 'account'
                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                      : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]'
                  }`}
                >
                  账号与权限
                </button>
                <button
                  type="button"
                  onClick={() => setManageTab('subscribes')}
                  className={`h-7 px-3 rounded-[6px] text-xs font-medium cursor-pointer border transition-all ${
                    manageTab === 'subscribes'
                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                      : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]'
                  }`}
                >
                  名下订阅 ({manageSubs.length})
                </button>
              </div>

              {manageTab === 'account' && (manageUser?.emby_servers || []).length > 1 && (
                <div className="flex items-center gap-1.5 text-xs">
                  <span className="text-[var(--fg-muted)]">服务器</span>
                  <Select
                    value={manageServer}
                    onValueChange={(v: string) => manageUser && void loadEmbyDetail(manageUser, v)}
                    options={(manageUser?.emby_servers || []).map((s: string) => ({ value: s, label: s }))}
                    className="w-36"
                  />
                </div>
              )}
            </div>

            {manageTab === 'account' ? (
              manageLoading ? (
                <div className="space-y-3 py-2">
                  <Skeleton className="h-10 w-full rounded-lg" />
                  <Skeleton className="h-24 w-full rounded-lg" />
                  <Skeleton className="h-20 w-full rounded-lg" />
                </div>
              ) : manageUserId ? (
                <div className="space-y-4">
                  {/* 基本账号信息与改密 */}
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <Label>用户名（改名将自动迁移订阅与名单）</Label>
                      <Input
                        value={manageNewName}
                        onChange={(e: any) => setManageNewName(e.target.value)}
                        className="font-mono text-xs mp-privacy"
                      />
                    </div>
                    <div>
                      <Label>重置 Emby 密码（留空不修改）</Label>
                      <div className="relative">
                        <KeyRound className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-[var(--fg-muted)]" />
                        <Input
                          type="text"
                          value={manageNewPassword}
                          onChange={(e: any) => setManageNewPassword(e.target.value)}
                          placeholder="输入新密码以重置"
                          className="pl-8 font-mono text-xs mp-privacy"
                        />
                      </div>
                    </div>
                  </div>

                  {/* 账号状态与播放策略 */}
                  <div className="space-y-2">
                    <div className="text-xs font-medium text-[var(--fg-secondary)]">账号状态与播放策略</div>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      {manageUser?.registered_in_mp && (
                        <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                          <span className="text-xs text-[var(--fg-primary)]">允许登录 MoviePilot</span>
                          <Switch checked={manageMpActive} onCheckedChange={setManageMpActive} />
                        </div>
                      )}
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">禁用 Emby 账号</span>
                        <Switch
                          checked={managePolicy.is_disabled}
                          onCheckedChange={(v: boolean) => setManagePolicy(p => ({ ...p, is_disabled: v }))}
                        />
                      </div>
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">Emby 管理员权限</span>
                        <Switch
                          checked={managePolicy.is_admin}
                          onCheckedChange={(v: boolean) => setManagePolicy(p => ({ ...p, is_admin: v }))}
                        />
                      </div>
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">在 Emby 登录页隐藏</span>
                        <Switch
                          checked={managePolicy.is_hidden}
                          onCheckedChange={(v: boolean) => setManagePolicy(p => ({ ...p, is_hidden: v }))}
                        />
                      </div>
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">允许远程访问</span>
                        <Switch
                          checked={managePolicy.enable_remote_access}
                          onCheckedChange={(v: boolean) => setManagePolicy(p => ({ ...p, enable_remote_access: v }))}
                        />
                      </div>
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">允许下载媒体</span>
                        <Switch
                          checked={managePolicy.enable_downloading}
                          onCheckedChange={(v: boolean) => setManagePolicy(p => ({ ...p, enable_downloading: v }))}
                        />
                      </div>
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">允许视频转码</span>
                        <Switch
                          checked={managePolicy.enable_video_transcoding}
                          onCheckedChange={(v: boolean) =>
                            setManagePolicy(p => ({ ...p, enable_video_transcoding: v }))
                          }
                        />
                      </div>
                      <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                        <span className="text-xs text-[var(--fg-primary)]">允许音频转码</span>
                        <Switch
                          checked={managePolicy.enable_audio_transcoding}
                          onCheckedChange={(v: boolean) =>
                            setManagePolicy(p => ({ ...p, enable_audio_transcoding: v }))
                          }
                        />
                      </div>
                    </div>

                    <div className="max-w-xs pt-1">
                      <Label>同时播放流上限（0 表示不限）</Label>
                      <NumberInput
                        min={0}
                        max={20}
                        value={managePolicy.simultaneous_stream_limit}
                        onValueChange={(v: number) =>
                          setManagePolicy(p => ({ ...p, simultaneous_stream_limit: Math.max(0, v) }))
                        }
                      />
                    </div>
                  </div>

                  {/* 媒体库访问权限 */}
                  <div className="pt-3 border-t border-[var(--border-hairline)] space-y-2.5">
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--fg-primary)]">
                        <Folder className="h-3.5 w-3.5 text-[var(--accent-primary)]" />
                        <span>可访问媒体库</span>
                      </div>
                      <label className="inline-flex items-center gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
                        <span>允许访问全部媒体库</span>
                        <Switch
                          checked={managePolicy.enable_all_folders}
                          onCheckedChange={(v: boolean) => setManagePolicy(p => ({ ...p, enable_all_folders: v }))}
                        />
                      </label>
                    </div>

                    {!managePolicy.enable_all_folders && (
                      <div className="mp-well p-3 space-y-2">
                        <div className="flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
                          <span>
                            已选 {managePolicy.enabled_folders.length} / {manageFolders.length} 个媒体库
                          </span>
                          <div className="flex items-center gap-2">
                            <button
                              type="button"
                              onClick={() =>
                                setManagePolicy(p => ({ ...p, enabled_folders: manageFolders.map(f => f.id) }))
                              }
                              className="hover:text-[var(--fg-primary)] cursor-pointer"
                            >
                              全选
                            </button>
                            <button
                              type="button"
                              onClick={() => setManagePolicy(p => ({ ...p, enabled_folders: [] }))}
                              className="hover:text-[var(--fg-primary)] cursor-pointer"
                            >
                              清空
                            </button>
                          </div>
                        </div>
                        {manageFolders.length === 0 ? (
                          <div className="text-xs text-[var(--fg-muted)] py-2 text-center">未获取到媒体库列表</div>
                        ) : (
                          <div className="flex flex-wrap gap-1.5">
                            {manageFolders.map(f => {
                              const checked = managePolicy.enabled_folders.includes(f.id)
                              return (
                                <button
                                  key={f.id}
                                  type="button"
                                  onClick={() => toggleManageFolder(f.id)}
                                  className={`h-7 px-2.5 rounded-md text-xs font-medium border transition-colors cursor-pointer ${
                                    checked
                                      ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)] border-[color-mix(in_srgb,var(--accent-primary)_40%,transparent)]'
                                      : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)]'
                                  }`}
                                >
                                  {f.name}
                                </button>
                              )
                            })}
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                </div>
              ) : (
                <div className="space-y-3">
                  <div className="text-xs text-[var(--fg-muted)]">
                    该成员未关联 Emby 账号，仅可管理其 MoviePilot 本地登录状态。
                  </div>
                  <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[40px]">
                    <span className="text-xs text-[var(--fg-primary)]">允许登录 MoviePilot</span>
                    <Switch checked={manageMpActive} onCheckedChange={setManageMpActive} />
                  </div>
                </div>
              )
            ) : (
              /* 用户订阅列表 */
              <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)] max-h-80 overflow-y-auto">
                {manageSubsLoading ? (
                  <div className="p-4">
                    <Skeleton className="h-16 w-full rounded-lg" />
                  </div>
                ) : manageSubs.length === 0 ? (
                  <div className="py-10 text-center text-xs text-[var(--fg-muted)]">该成员暂无订阅</div>
                ) : (
                  manageSubs.map((sub: any, idx: number) => (
                    <div key={sub.id || idx} className="px-3.5 py-2.5 flex items-center justify-between gap-3 text-xs">
                      <div className="min-w-0 flex items-center gap-2 flex-wrap">
                        <Badge tone="neutral">{sub.type || '影视'}</Badge>
                        <span className="font-medium text-[var(--fg-primary)] truncate">{sub.name}</span>
                        {sub.season != null && sub.season > 0 && (
                          <span className="font-mono text-[11px] text-[var(--fg-muted)]">S{String(sub.season).padStart(2, '0')}</span>
                        )}
                        {sub.year && <span className="font-mono text-[11px] text-[var(--fg-muted)]">({sub.year})</span>}
                      </div>
                      <Badge tone={sub.state === 'R' ? 'ok' : 'neutral'}>
                        {sub.state === 'R' ? '订阅中' : sub.state === 'S' ? '已暂停' : sub.state || '活跃'}
                      </Badge>
                    </div>
                  ))
                )}
              </div>
            )}
          </DialogBody>

          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setManageUser(null)}>
              关闭
            </Button>
            {manageTab === 'account' && (
              <Button variant="primary" size="sm" loading={busy === 'save-user'} onClick={() => void saveManagedUser()}>
                <Save className="h-3.5 w-3.5" /> 保存更改
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* ==================== 新建用户弹窗 ==================== */}
      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>新建 Emby 用户</DialogTitle>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div>
              <Label>目标服务器</Label>
              {servers.length > 0 ? (
                <Select
                  value={newUser.server || servers[0].name}
                  onValueChange={(v: string) => setNewUser(p => ({ ...p, server: v, copy_from_user_id: '' }))}
                  options={servers.map(s => ({ value: s.name, label: s.name }))}
                />
              ) : (
                <Input
                  value={newUser.server}
                  onChange={(e: any) => setNewUser(p => ({ ...p, server: e.target.value }))}
                  placeholder="服务器名称"
                />
              )}
            </div>
            <div>
              <Label>用户名</Label>
              <Input
                value={newUser.username}
                onChange={(e: any) => setNewUser(p => ({ ...p, username: e.target.value }))}
                placeholder="输入登录名"
              />
            </div>
            <div>
              <Label>初始密码</Label>
              <Input
                type="text"
                value={newUser.password}
                onChange={(e: any) => setNewUser(p => ({ ...p, password: e.target.value }))}
                placeholder="留空自动生成随机密码"
                className="font-mono text-xs mp-privacy"
              />
            </div>
            <div>
              <Label>复制权限模板（可选）</Label>
              {(() => {
                const currentSrv = servers.find(s => s.name === (newUser.server || servers[0]?.name))
                const tplUsers = Array.isArray(currentSrv?.users) ? currentSrv.users : []
                if (tplUsers.length > 0) {
                  return (
                    <Select
                      value={newUser.copy_from_user_id || '__default__'}
                      onValueChange={(v: string) =>
                        setNewUser(p => ({ ...p, copy_from_user_id: v === '__default__' ? '' : v }))
                      }
                      options={[
                        { value: '__default__', label: '使用默认权限' },
                        ...tplUsers.map((u: any) => ({ value: u.id, label: u.name })),
                      ]}
                    />
                  )
                }
                return (
                  <Input
                    value={newUser.copy_from_user_id}
                    onChange={(e: any) => setNewUser(p => ({ ...p, copy_from_user_id: e.target.value }))}
                    placeholder="留空使用默认权限"
                  />
                )
              })()}
            </div>
            <div className="space-y-2 pt-1">
              <div className="mp-switch-card flex items-center justify-between min-h-[36px]">
                <span className="text-xs text-[var(--fg-primary)]">同时加入登录白名单</span>
                <Switch
                  checked={newUser.add_to_whitelist}
                  onCheckedChange={(v: boolean) => setNewUser(p => ({ ...p, add_to_whitelist: v }))}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between min-h-[36px]">
                <span className="text-xs text-[var(--fg-primary)]">同时设为求片免审</span>
                <Switch
                  checked={newUser.add_to_approval_bypass}
                  onCheckedChange={(v: boolean) => setNewUser(p => ({ ...p, add_to_approval_bypass: v }))}
                />
              </div>
            </div>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setCreateOpen(false)}>
              取消
            </Button>
            <Button variant="primary" size="sm" loading={busy === 'create'} onClick={() => void createUser()}>
              确认创建
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* ==================== 可选范围删除成员弹窗 ==================== */}
      <Dialog open={Boolean(deleteTarget)} onOpenChange={(open: boolean) => (!open ? setDeleteTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>删除成员「{deleteTarget?.username}」</DialogTitle>
            <DialogDescription>勾选需要同步清理的账号与数据范围</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-2.5">
            {(deleteTarget?.emby_servers || []).length > 0 && (
              <label className="mp-switch-card flex items-center gap-2.5 min-h-[38px] cursor-pointer">
                <Checkbox
                  checked={deleteOpts.delete_from_emby}
                  onCheckedChange={(v: boolean) => setDeleteOpts(p => ({ ...p, delete_from_emby: Boolean(v) }))}
                />
                <span className="text-xs text-[var(--fg-primary)]">
                  同步删除 Emby 账号（{(deleteTarget?.emby_servers || []).join('、')}）
                </span>
              </label>
            )}
            <label className="mp-switch-card flex items-center gap-2.5 min-h-[38px] cursor-pointer">
              <Checkbox
                checked={deleteOpts.delete_mp_user}
                onCheckedChange={(v: boolean) => setDeleteOpts(p => ({ ...p, delete_mp_user: Boolean(v) }))}
              />
              <span className="text-xs text-[var(--fg-primary)]">移除本地 MoviePilot 账号与名单记录</span>
            </label>
            <label className="mp-switch-card flex items-center gap-2.5 min-h-[38px] cursor-pointer">
              <Checkbox
                checked={deleteOpts.delete_subscribes}
                onCheckedChange={(v: boolean) => setDeleteOpts(p => ({ ...p, delete_subscribes: Boolean(v) }))}
              />
              <span className="text-xs text-[var(--fg-primary)]">
                同时删除该用户的全部订阅（{Number(deleteTarget?.total_sub_count ?? 0)} 条）
              </span>
            </label>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setDeleteTarget(null)}>
              取消
            </Button>
            <Button variant="danger" size="sm" loading={busy === 'delete'} onClick={() => void confirmDeleteUser()}>
              确认删除
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
