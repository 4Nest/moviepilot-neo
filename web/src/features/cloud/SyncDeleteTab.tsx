import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  RefreshCw,
  Save,
  Server,
  ShieldAlert,
  Sparkles,
  Trash2,
  Wand2,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
  ConfirmDialog,
  DangerConfirmDialog,
  Input,
  Label,
  QueryErrorState,
  Skeleton,
  Switch,
  UnsavedChangesBar,
  cn,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { EmbyDeleteConfirmItem } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: unknown
}

type SyncDeleteMode = 'confirm' | 'auto_strm' | 'auto_both'

interface SyncDeleteConfigData {
  enabled: boolean
  mode: SyncDeleteMode
  notify_telegram: boolean
  skip_virtual: boolean
  emby_path_prefix: string
  webhook_base_url: string
  effective_webhook_base_url: string
  local_strm_root: string
}

interface ScripterXServerStatus {
  server_name: string
  host: string
  reachable: boolean
  installed: boolean
  plugin_id?: string
  plugin_version?: string
  plugin_enabled: boolean
  remove_event_enabled: boolean
  configured: boolean
  managed_action_count: number
  other_action_count: number
  callback_base_url?: string
  error?: string
}

interface ScripterXStatusData {
  servers: ScripterXServerStatus[]
  default_callback_base_url: string
  manual_movie_series_url: string
  manual_season_episode_url: string
  has_api_token: boolean
}

function getFailureMsg(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

const MODE_OPTIONS: Array<{ value: SyncDeleteMode; title: string; desc: string; danger?: boolean }> = [
  { value: 'confirm', title: '删前确认', desc: '进入待确认列表并推送 TG 审批，防误删' },
  { value: 'auto_strm', title: '自动仅删本地 STRM', desc: '自动移除本地 .strm，保留 115 与字幕' },
  { value: 'auto_both', title: '自动同时删云端源文件', desc: '同时删除本地 .strm 与 115 源文件', danger: true },
]

interface SyncDeleteFormSnapshot {
  enabled: boolean
  mode: SyncDeleteMode
  notifyTG: boolean
  skipVirtual: boolean
  embyPathPrefix: string
  callbackBaseURL: string
}

const DEFAULT_SYNC_DELETE_FORM: SyncDeleteFormSnapshot = {
  enabled: true,
  mode: 'confirm',
  notifyTG: true,
  skipVirtual: true,
  embyPathPrefix: '',
  callbackBaseURL: '',
}

interface SyncDeleteTabProps {
  records: EmbyDeleteConfirmItem[]
  recordsLoading?: boolean
  recordsError?: unknown
  recordsFetching?: boolean
  onRefreshRecords: () => void
  onDirtyChange?: (dirtyCount: number) => void
}

export function SyncDeleteTab({
  records,
  recordsLoading = false,
  recordsError = null,
  recordsFetching = false,
  onRefreshRecords,
  onDirtyChange,
}: SyncDeleteTabProps) {
  const idPrefix = useId()
  const queryClient = useQueryClient()
  const privacyMode = useUIStore(s => s.privacyMode)

  // 同步删除策略表单与已保存快照
  const [enabled, setEnabled] = useState(true)
  const [mode, setMode] = useState<SyncDeleteMode>('confirm')
  const [notifyTG, setNotifyTG] = useState(true)
  const [skipVirtual, setSkipVirtual] = useState(true)
  const [embyPathPrefix, setEmbyPathPrefix] = useState('')
  const [callbackBaseURL, setCallbackBaseURL] = useState('')
  const [baseline, setBaseline] = useState<SyncDeleteFormSnapshot>(DEFAULT_SYNC_DELETE_FORM)
  const [hydrated, setHydrated] = useState(false)
  const latestServerCfgRef = useRef<SyncDeleteFormSnapshot | null>(null)

  // 手动 URL 折叠、按钮行级态、批量多选与二次确认弹窗
  const [showManualURLs, setShowManualURLs] = useState(false)
  const [setupBusyServer, setSetupBusyServer] = useState<string | null>(null)
  const [removeTargetServer, setRemoveTargetServer] = useState<string | null>(null)
  const [deleteBothTarget, setDeleteBothTarget] = useState<EmbyDeleteConfirmItem | null>(null)
  const [confirmAutoBothOpen, setConfirmAutoBothOpen] = useState(false)
  const [pendingDecisionKey, setPendingDecisionKey] = useState<string | null>(null)
  const [selectedRecordIds, setSelectedRecordIds] = useState<Record<number, boolean>>({})
  const [batchBothConfirmOpen, setBatchBothConfirmOpen] = useState(false)
  const [batchBusyAction, setBatchBusyAction] = useState<'strm' | 'both' | 'reject' | null>(null)

  const cfgQ = useQuery({
    queryKey: ['cloud', 'sync-delete', 'config'],
    queryFn: async () => {
      const res = await api.get<{ data?: SyncDeleteConfigData }>('cloud/sync-delete/config')
      return res?.data
    },
  })

  const scripterXQ = useQuery({
    queryKey: ['cloud', 'sync-delete', 'scripterx', showManualURLs],
    queryFn: async () => {
      const res = await api.get<{ data?: ScripterXStatusData }>(
        'cloud/sync-delete/scripterx/status',
        showManualURLs ? { reveal: '1' } : undefined,
      )
      return res?.data
    },
  })

  const dirtyCount = useMemo(() => {
    let count = 0
    if (enabled !== baseline.enabled) count += 1
    if (mode !== baseline.mode) count += 1
    if (notifyTG !== baseline.notifyTG) count += 1
    if (skipVirtual !== baseline.skipVirtual) count += 1
    if (embyPathPrefix !== baseline.embyPathPrefix) count += 1
    if (callbackBaseURL !== baseline.callbackBaseURL) count += 1
    return count
  }, [baseline, callbackBaseURL, embyPathPrefix, enabled, mode, notifyTG, skipVirtual])

  const dirtyCountRef = useRef(dirtyCount)
  dirtyCountRef.current = dirtyCount

  useEffect(() => {
    if (!cfgQ.data) return
    const next: SyncDeleteFormSnapshot = {
      enabled: Boolean(cfgQ.data.enabled),
      mode: (cfgQ.data.mode as SyncDeleteMode) || 'confirm',
      notifyTG: cfgQ.data.notify_telegram !== false,
      skipVirtual: cfgQ.data.skip_virtual !== false,
      embyPathPrefix: cfgQ.data.emby_path_prefix || '',
      callbackBaseURL: cfgQ.data.webhook_base_url || cfgQ.data.effective_webhook_base_url || '',
    }
    latestServerCfgRef.current = next
    // 水合守卫：无未保存草稿时同步基线，有未保存草稿时绝不覆写本地编辑
    if (dirtyCountRef.current > 0) {
      setHydrated(true)
      return
    }
    setEnabled(next.enabled)
    setMode(next.mode)
    setNotifyTG(next.notifyTG)
    setSkipVirtual(next.skipVirtual)
    setEmbyPathPrefix(next.embyPathPrefix)
    setCallbackBaseURL(next.callbackBaseURL)
    setBaseline(next)
    setHydrated(true)
  }, [cfgQ.data, hydrated])

  useEffect(() => {
    onDirtyChange?.(dirtyCount)
  }, [dirtyCount, onDirtyChange])

  useEffect(() => () => onDirtyChange?.(0), [onDirtyChange])

  const discardChanges = () => {
    const target = latestServerCfgRef.current ?? baseline
    setEnabled(target.enabled)
    setMode(target.mode)
    setNotifyTG(target.notifyTG)
    setSkipVirtual(target.skipVirtual)
    setEmbyPathPrefix(target.embyPathPrefix)
    setCallbackBaseURL(target.callbackBaseURL)
    setBaseline(target)
  }

  const saveCfgMut = useMutation({
    mutationFn: async () => {
      const payload = {
        enabled,
        mode,
        notify_telegram: notifyTG,
        skip_virtual: skipVirtual,
        emby_path_prefix: embyPathPrefix.trim(),
        webhook_base_url: callbackBaseURL.trim(),
      }
      const res = await api.post<ApiWriteResult>('cloud/sync-delete/config', payload)
      return { res, payload }
    },
    onSuccess: ({ res, payload }) => {
      const errMsg = getFailureMsg(res, '保存同步删除策略失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      setConfirmAutoBothOpen(false)
      const saved: SyncDeleteFormSnapshot = {
        enabled: payload.enabled,
        mode: payload.mode,
        notifyTG: payload.notify_telegram,
        skipVirtual: payload.skip_virtual,
        embyPathPrefix: payload.emby_path_prefix,
        callbackBaseURL: payload.webhook_base_url,
      }
      setBaseline(saved)
      latestServerCfgRef.current = saved
      toast.success(res?.message || '同步删除策略已保存')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'sync-delete'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存同步删除策略失败'),
  })

  const handleSaveStrategy = () => {
    if (enabled && mode === 'auto_both' && !(baseline.enabled && baseline.mode === 'auto_both')) {
      setConfirmAutoBothOpen(true)
      return
    }
    saveCfgMut.mutate()
  }

  const setupScripterXMut = useMutation({
    mutationFn: (serverName: string) =>
      api.post<ApiWriteResult>('cloud/sync-delete/scripterx/setup', {
        server_name: serverName,
        callback_base_url: callbackBaseURL.trim() || undefined,
      }),
    onMutate: serverName => setSetupBusyServer(serverName || '__all__'),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, 'Scripter-X 一键配置失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || 'Scripter-X 一键配置已完成')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'sync-delete'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '配置失败'),
    onSettled: () => setSetupBusyServer(null),
  })

  const removeScripterXMut = useMutation({
    mutationFn: (serverName: string) =>
      api.post<ApiWriteResult>('cloud/sync-delete/scripterx/remove', { server_name: serverName }),
    onSuccess: res => {
      const errMsg = getFailureMsg(res, '移除 Scripter-X 配置失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已移除本系统写入的 Scripter-X 动作')
      setRemoveTargetServer(null)
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'sync-delete', 'scripterx'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '移除失败'),
  })

  const deleteDecisionMut = useMutation({
    mutationFn: ({ id, action }: { id: number; action: 'strm' | 'both' | 'reject' }) =>
      api.post<ApiWriteResult>(`cloud/emby-delete-confirm/${id}/${action}`),
    onMutate: vars => setPendingDecisionKey(`${vars.id}:${vars.action}`),
    onSuccess: (res, vars) => {
      const errMsg = getFailureMsg(res, '处理删片确认请求失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      const fallback =
        vars.action === 'both'
          ? '已删除本地 STRM 与 115 云端文件'
          : vars.action === 'strm'
            ? '已仅删除本地 STRM'
            : '已保留文件'
      toast.success(res?.message || fallback)
      setDeleteBothTarget(null)
      onRefreshRecords()
    },
    onError: err => toast.error(err instanceof Error ? err.message : '处理删片确认请求失败'),
    onSettled: () => setPendingDecisionKey(null),
  })

  const copyText = async (txt: string, label: string) => {
    if (!txt) return
    const ok = await copyTextToClipboard(txt)
    if (ok) toast.success(`已复制${label}`)
    else toast.error(`复制${label}失败，请手动选中复制`)
  }

  const servers = scripterXQ.data?.servers || []
  const pendingRecords = useMemo(() => records.filter(r => r.status === 'pending'), [records])
  const pendingCount = pendingRecords.length
  const selectedPendingItems = useMemo(
    () => pendingRecords.filter(r => Boolean(selectedRecordIds[r.id])),
    [pendingRecords, selectedRecordIds],
  )
  const allPendingSelected = pendingCount > 0 && selectedPendingItems.length === pendingCount

  const toggleSelectAllPending = (checked: boolean) => {
    if (!checked) {
      setSelectedRecordIds({})
      return
    }
    const next: Record<number, boolean> = {}
    for (const r of pendingRecords) {
      next[r.id] = true
    }
    setSelectedRecordIds(next)
  }

  const runBatchDecision = async (action: 'strm' | 'both' | 'reject') => {
    if (selectedPendingItems.length === 0) return
    setBatchBusyAction(action)
    let okCount = 0
    let failCount = 0
    const succeededIds = new Set<number>()
    try {
      const results = await Promise.allSettled(
        selectedPendingItems.map(async item => {
          const res = await api.post<ApiWriteResult>(`cloud/emby-delete-confirm/${item.id}/${action}`)
          const errMsg = getFailureMsg(res, '操作失败')
          if (errMsg) throw new Error(errMsg)
          return item.id
        }),
      )
      for (const r of results) {
        if (r.status === 'fulfilled') {
          okCount += 1
          succeededIds.add(r.value)
        } else {
          failCount += 1
        }
      }
      const actionText =
        action === 'both' ? '删除本地 STRM 与 115 云端文件' : action === 'strm' ? '仅删除本地 STRM' : '保留文件'
      if (okCount > 0 && failCount === 0) {
        toast.success(`已批量${actionText}（共 ${okCount} 条）`)
      } else if (okCount > 0 && failCount > 0) {
        toast.warning(`批量${actionText}部分完成：成功 ${okCount} 条，失败 ${failCount} 条`)
      } else {
        toast.error(`批量${actionText}失败（${failCount} 条）`)
      }
      if (succeededIds.size > 0) {
        setSelectedRecordIds(prev => {
          const next = { ...prev }
          for (const id of succeededIds) delete next[id]
          return next
        })
      }
      if (action === 'both') setBatchBothConfirmOpen(false)
      onRefreshRecords()
    } finally {
      setBatchBusyAction(null)
    }
  }

  const handleModeKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (!enabled) return
    const curIdx = MODE_OPTIONS.findIndex(o => o.value === mode)
    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
      e.preventDefault()
      setMode(MODE_OPTIONS[(curIdx + 1) % MODE_OPTIONS.length].value)
    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
      e.preventDefault()
      setMode(MODE_OPTIONS[(curIdx - 1 + MODE_OPTIONS.length) % MODE_OPTIONS.length].value)
    }
  }

  return (
    <div className="space-y-4">
      {/* 1 & 2. 上排宽屏一行两列：Emby Scripter-X 一键配置 | 同步删除策略 */}
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-stretch">
        {/* 左卡：Emby Scripter-X 一键配置 */}
        <div className="mp-card overflow-hidden flex flex-col">
          <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <Wand2 className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
              <h2 className="text-[14px] font-semibold text-[var(--fg-primary)] truncate">Emby 删片回调（Scripter-X）</h2>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button
                size="xs"
                variant="ghost"
                className="mp-touch-target"
                onClick={() => setShowManualURLs(v => !v)}
              >
                {showManualURLs ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
                手动 URL
              </Button>
              <Button
                size="xs"
                variant="ghost"
                className="mp-touch-target"
                loading={scripterXQ.isFetching}
                onClick={() => void scripterXQ.refetch()}
              >
                <RefreshCw className="h-3 w-3" />
                检测状态
              </Button>
            </div>
          </div>

          <div className="p-4 space-y-3.5 flex-1">
            <div>
              <Label htmlFor={`${idPrefix}-callback-url`}>回调地址（Emby 可访问的 MoviePilot 地址）</Label>
              <Input
                id={`${idPrefix}-callback-url`}
                value={callbackBaseURL}
                onChange={e => setCallbackBaseURL(e.target.value)}
                aria-label="Emby 回调地址"
                placeholder={scripterXQ.data?.default_callback_base_url || 'http://192.168.x.x:3801'}
                className="font-mono text-xs mp-privacy"
              />
            </div>

            {scripterXQ.isLoading ? (
              <div className="mp-well p-3 space-y-2.5" aria-label="正在检测 Emby Scripter-X 状态">
                {[0, 1].map(idx => (
                  <div key={idx} className="flex items-center justify-between gap-3">
                    <div className="flex-1 space-y-1.5">
                      <Skeleton className="h-4 w-36" />
                      <Skeleton className="h-3.5 w-3/4" />
                    </div>
                    <Skeleton className="h-6.5 w-20 shrink-0" />
                  </div>
                ))}
              </div>
            ) : scripterXQ.isError ? (
              <QueryErrorState
                framed={false}
                title="检测 Emby Scripter-X 状态失败"
                error={scripterXQ.error}
                retrying={scripterXQ.isFetching}
                onRetry={() => void scripterXQ.refetch()}
                className="py-5"
              />
            ) : servers.length === 0 ? (
              <div className="mp-well px-3.5 py-3 flex items-center justify-between gap-3 text-xs text-[var(--fg-muted)]">
                <span>尚未配置 Emby 服务器，请先在媒体服务器设置中添加 Emby。</span>
                <Button size="xs" variant="secondary" className="mp-touch-target shrink-0" asChild>
                  <Link to="/settings?tab=system">去配置 Emby</Link>
                </Button>
              </div>
            ) : (
              <div className="mp-well divide-y divide-[var(--mp-hairline)] overflow-hidden">
                {servers.map(srv => (
                  <div
                    key={srv.server_name}
                    className="px-3.5 py-2.5 flex flex-col sm:flex-row sm:items-center justify-between gap-2.5"
                  >
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex items-center gap-2 flex-wrap">
                        <Server className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                        <span className="text-xs font-medium text-[var(--fg-primary)]">{srv.server_name}</span>
                        {srv.configured ? (
                          <Badge tone="ok">
                            <CheckCircle2 className="h-3 w-3" />
                            已配置
                          </Badge>
                        ) : srv.installed ? (
                          <Badge tone="warn">未配置</Badge>
                        ) : srv.reachable ? (
                          <Badge tone="neutral">未安装 ScripterX</Badge>
                        ) : (
                          <Badge tone="err">连接失败</Badge>
                        )}
                        {srv.plugin_version && (
                          <span className="tabular-nums text-[11px] text-[var(--fg-muted)]">v{srv.plugin_version}</span>
                        )}
                        {srv.other_action_count > 0 && (
                          <Badge tone="neutral">共存 {srv.other_action_count} 条其他脚本</Badge>
                        )}
                      </div>
                      <div className="font-mono text-[11px] text-[var(--fg-muted)] truncate mp-privacy">
                        {srv.error
                          ? srv.error
                          : srv.configured && srv.callback_base_url
                            ? `${srv.host} · 回调 → ${srv.callback_base_url}`
                            : srv.host}
                      </div>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0">
                      <Button
                        size="xs"
                        variant={srv.configured ? 'secondary' : 'primary'}
                        className="mp-touch-target"
                        disabled={!srv.installed || setupBusyServer !== null}
                        loading={setupBusyServer === srv.server_name}
                        onClick={() => setupScripterXMut.mutate(srv.server_name)}
                      >
                        <Sparkles className="h-3 w-3" />
                        {srv.configured ? '重新下发' : '一键配置'}
                      </Button>
                      {srv.managed_action_count > 0 && (
                        <Button
                          size="icon-sm"
                          variant="ghost"
                          title="仅移除本系统写入的 Scripter-X 动作"
                          aria-label="移除本系统 Scripter-X 动作"
                          onClick={() => setRemoveTargetServer(srv.server_name)}
                        >
                          <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                        </Button>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}

            {showManualURLs && scripterXQ.data && (
              <div className="mp-well p-3 space-y-2 text-xs">
                {[
                  { label: 'Movie / Series (web:get)', url: scripterXQ.data.manual_movie_series_url },
                  { label: 'Season / Episode (web:get)', url: scripterXQ.data.manual_season_episode_url },
                ].map(row => (
                  <div key={row.label} className="flex items-center justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="text-[11px] text-[var(--fg-muted)]">{row.label}</div>
                      <div
                        className="font-mono text-[11px] text-[var(--fg-secondary)] truncate mp-privacy"
                        title={privacyMode ? undefined : row.url}
                      >
                        {row.url}
                      </div>
                    </div>
                    <Button
                      size="xs"
                      variant="ghost"
                      className="mp-touch-target shrink-0"
                      onClick={() => copyText(row.url, row.label)}
                    >
                      <Copy className="h-3 w-3" />
                      复制
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>

        {/* 右卡：同步删除策略 */}
        <div className="mp-card overflow-hidden flex flex-col">
          <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2.5">
              <ShieldAlert className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
              <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">同步删除策略</h2>
              <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="启用同步删除" />
            </div>
            <Button
              size="sm"
              variant={dirtyCount > 0 ? 'primary' : 'secondary'}
              className="mp-touch-target"
              disabled={dirtyCount === 0}
              title={dirtyCount === 0 ? '当前策略未修改' : undefined}
              loading={saveCfgMut.isPending}
              onClick={handleSaveStrategy}
            >
              <Save className="h-3.5 w-3.5" />
              保存策略
            </Button>
          </div>

          {cfgQ.isLoading && !hydrated ? (
            <div className="p-4 space-y-3.5 flex-1" aria-label="正在加载同步删除策略">
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                {[0, 1, 2].map(idx => (
                  <Skeleton key={idx} className="h-20 w-full" />
                ))}
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                <Skeleton className="h-9 w-full" />
                <Skeleton className="h-9 w-full" />
              </div>
              <Skeleton className="h-14 w-full" />
            </div>
          ) : cfgQ.isError && !hydrated ? (
            <QueryErrorState
              framed={false}
              title="加载同步删除策略失败"
              error={cfgQ.error}
              retrying={cfgQ.isFetching}
              onRetry={() => void cfgQ.refetch()}
              className="py-6 flex-1"
            />
          ) : (
            <div
              className={cn('p-4 space-y-3.5 flex-1', !enabled && 'opacity-50 pointer-events-none')}
              inert={!enabled || undefined}
              aria-disabled={!enabled || undefined}
            >
              <div
                role="radiogroup"
                aria-label="同步删除执行模式"
                onKeyDown={handleModeKeyDown}
                className="grid grid-cols-1 sm:grid-cols-3 gap-2"
              >
                {MODE_OPTIONS.map(opt => {
                  const active = mode === opt.value
                  return (
                    <button
                      key={opt.value}
                      type="button"
                      role="radio"
                      aria-checked={active}
                      disabled={!enabled}
                      onClick={() => setMode(opt.value)}
                      className={cn(
                        'text-left rounded-[10px] px-3 py-2.5 border transition-colors cursor-pointer disabled:cursor-not-allowed focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
                        active
                          ? opt.danger
                            ? 'border-[var(--status-err)]/55 bg-[var(--status-err-soft)]'
                            : 'border-[var(--accent-primary)]/45 bg-[var(--accent-soft)]'
                          : 'border-transparent bg-[var(--surface-recessed)] hover:bg-[var(--tile-hover-bg)]',
                      )}
                    >
                      <div className="flex items-center justify-between gap-1.5">
                        <span className="text-xs font-semibold text-[var(--fg-primary)]">{opt.title}</span>
                        {active && (
                          <Check
                            className={cn(
                              'h-3.5 w-3.5 shrink-0',
                              opt.danger ? 'text-[var(--status-err)]' : 'text-[var(--accent-text)]',
                            )}
                          />
                        )}
                      </div>
                      <div className="mt-1 text-[11px] leading-4 text-[var(--fg-muted)]">{opt.desc}</div>
                    </button>
                  )
                })}
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                <label className="mp-switch-card h-[36px] px-3 flex items-center justify-between gap-2.5 cursor-pointer select-none">
                  <span className="text-xs font-medium text-[var(--fg-primary)] truncate">发送 Telegram 通知</span>
                  <Switch
                    checked={notifyTG}
                    disabled={!enabled}
                    aria-label="发送 Telegram 通知"
                    onCheckedChange={setNotifyTG}
                  />
                </label>
                <label className="mp-switch-card h-[36px] px-3 flex items-center justify-between gap-2.5 cursor-pointer select-none">
                  <span className="text-xs font-medium text-[var(--fg-primary)] truncate">自动忽略 Emby 虚拟条目</span>
                  <Switch
                    checked={skipVirtual}
                    disabled={!enabled}
                    aria-label="自动忽略 Emby 虚拟条目"
                    onCheckedChange={setSkipVirtual}
                  />
                </label>
              </div>

              <div>
                <Label htmlFor={`${idPrefix}-emby-prefix`}>Emby 路径前缀（可选）</Label>
                <Input
                  id={`${idPrefix}-emby-prefix`}
                  value={embyPathPrefix}
                  disabled={!enabled}
                  aria-label="Emby 路径前缀"
                  onChange={e => setEmbyPathPrefix(e.target.value)}
                  placeholder="如 Emby 容器挂载前缀与本地不同时填写，如 /media/strm"
                  className="font-mono text-xs mp-privacy"
                />
              </div>
            </div>
          )}
        </div>
      </div>

      {/* 3. 同步删除记录 */}
      <div className="mp-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Trash2 className="h-4 w-4 text-[var(--fg-muted)]" />
            <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">同步删除记录</h2>
            <Badge tone={pendingCount > 0 ? 'warn' : 'ok'}>
              {pendingCount > 0 ? `${pendingCount} 条待确认` : '全部已处理'}
            </Badge>
          </div>
          <Button
            size="xs"
            variant="ghost"
            className="mp-touch-target"
            loading={recordsFetching}
            onClick={onRefreshRecords}
          >
            <RefreshCw className="h-3 w-3" />
            刷新
          </Button>
        </div>

        {/* 待确认多选批量审批工具条 */}
        {!recordsLoading && !recordsError && pendingCount > 0 && (
          <div className="px-4 py-2 border-b border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/55 flex flex-wrap items-center justify-between gap-2">
            <label className="inline-flex items-center gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
              <Checkbox
                aria-label="全选待确认记录"
                checked={allPendingSelected}
                onCheckedChange={v => toggleSelectAllPending(Boolean(v))}
              />
              <span className="tabular-nums">
                全选待确认（已选 {selectedPendingItems.length} / {pendingCount}）
              </span>
            </label>
            <div className="flex items-center gap-1.5 flex-wrap">
              <Button
                size="xs"
                variant="secondary"
                className="mp-touch-target"
                disabled={selectedPendingItems.length === 0 || batchBusyAction !== null}
                loading={batchBusyAction === 'strm'}
                onClick={() => void runBatchDecision('strm')}
              >
                <Check className="h-3 w-3" />
                批量仅删 STRM{selectedPendingItems.length > 0 ? ` (${selectedPendingItems.length})` : ''}
              </Button>
              <Button
                size="xs"
                variant="danger"
                className="mp-touch-target"
                disabled={selectedPendingItems.length === 0 || batchBusyAction !== null}
                loading={batchBusyAction === 'both'}
                onClick={() => setBatchBothConfirmOpen(true)}
              >
                <Trash2 className="h-3 w-3" />
                批量删 STRM + 云端{selectedPendingItems.length > 0 ? ` (${selectedPendingItems.length})` : ''}
              </Button>
              <Button
                size="xs"
                variant="ghost"
                className="mp-touch-target"
                disabled={selectedPendingItems.length === 0 || batchBusyAction !== null}
                loading={batchBusyAction === 'reject'}
                onClick={() => void runBatchDecision('reject')}
              >
                <X className="h-3 w-3" />
                批量保留
              </Button>
            </div>
          </div>
        )}

        {recordsLoading ? (
          <div className="p-4 space-y-3" aria-label="正在加载同步删除记录">
            {[0, 1, 2].map(idx => (
              <div key={idx} className="flex items-center justify-between gap-3">
                <div className="flex-1 space-y-1.5">
                  <Skeleton className="h-4 w-48" />
                  <Skeleton className="h-3.5 w-3/4" />
                </div>
                <Skeleton className="h-6.5 w-36 shrink-0" />
              </div>
            ))}
          </div>
        ) : recordsError ? (
          <QueryErrorState
            framed={false}
            title="加载同步删除记录失败"
            error={recordsError}
            retrying={recordsFetching}
            onRetry={onRefreshRecords}
            className="py-6"
          />
        ) : records.length === 0 ? (
          <div className="px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无同步删除记录</div>
        ) : (
          <div className="divide-y divide-[var(--mp-hairline)] max-h-[420px] overflow-y-auto">
            {records.map(item => {
              const isPending = item.status === 'pending'
              const rowBusy =
                batchBusyAction !== null ||
                (pendingDecisionKey !== null && pendingDecisionKey.startsWith(`${item.id}:`))
              return (
                <div
                  key={item.id}
                  className="px-4 py-2.5 flex flex-col sm:flex-row sm:items-center justify-between gap-2.5 hover:bg-[var(--tile-bg)]/35 transition-colors"
                >
                  <div className="flex items-start gap-2.5 min-w-0 flex-1">
                    {isPending && (
                      <div className="pt-0.5 shrink-0">
                        <Checkbox
                          aria-label={`选择待删条目 ${item.item_name}`}
                          checked={Boolean(selectedRecordIds[item.id])}
                          disabled={batchBusyAction !== null}
                          onCheckedChange={v =>
                            setSelectedRecordIds(prev => ({ ...prev, [item.id]: Boolean(v) }))
                          }
                        />
                      </div>
                    )}
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex items-center gap-2 flex-wrap">
                        <Badge tone={isPending ? 'warn' : item.status === 'executed' ? 'err' : 'ok'}>
                          {isPending ? '待确认' : item.status === 'executed' ? '已删除' : '已保留'}
                        </Badge>
                        <span className="text-xs font-medium text-[var(--fg-primary)] truncate mp-privacy">
                          {item.item_name}
                        </span>
                        {item.server_name && <span className="text-[11px] text-[var(--fg-muted)]">{item.server_name}</span>}
                      </div>
                      <div
                        className="font-mono text-[11px] text-[var(--fg-muted)] truncate mp-privacy"
                        title={privacyMode ? undefined : item.strm_path || item.item_path}
                      >
                        {item.strm_path || item.item_path}
                        {item.cloud_path ? ` · 115: ${item.cloud_path}` : ''}
                      </div>
                    </div>
                  </div>

                  {isPending ? (
                    <div className="flex items-center gap-1.5 shrink-0 flex-wrap">
                      <Button
                        size="xs"
                        variant="secondary"
                        className="mp-touch-target"
                        loading={pendingDecisionKey === `${item.id}:strm`}
                        disabled={rowBusy}
                        onClick={() => deleteDecisionMut.mutate({ id: item.id, action: 'strm' })}
                      >
                        <Check className="h-3 w-3" />
                        仅删 STRM
                      </Button>
                      <Button
                        size="xs"
                        variant="danger"
                        className="mp-touch-target"
                        loading={pendingDecisionKey === `${item.id}:both`}
                        disabled={rowBusy}
                        onClick={() => setDeleteBothTarget(item)}
                      >
                        <Trash2 className="h-3 w-3" />
                        删 STRM + 云端
                      </Button>
                      <Button
                        size="xs"
                        variant="ghost"
                        className="mp-touch-target"
                        loading={pendingDecisionKey === `${item.id}:reject`}
                        disabled={rowBusy}
                        onClick={() => deleteDecisionMut.mutate({ id: item.id, action: 'reject' })}
                      >
                        <X className="h-3 w-3" />
                        保留
                      </Button>
                    </div>
                  ) : (
                    <span className="text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">
                      {formatRelativeTime(item.created_at)}
                    </span>
                  )}
                </div>
              )
            })}
          </div>
        )}
      </div>

      {/* 切换为同时删除 115 云端源文件（auto_both）前的高危二次确认 */}
      <DangerConfirmDialog
        open={confirmAutoBothOpen}
        onOpenChange={setConfirmAutoBothOpen}
        title="启用「自动同时删云端源文件」？"
        description="开启后，在 Emby 删除影片将自动同步清理对应文件，不再弹出审批。"
        impacts={[
          <span className="mp-privacy">
            {`本地 .strm 索引文件（根目录：${cfgQ.data?.local_strm_root || '/media/strm'}）`}
          </span>,
          '同目录关联的外挂字幕等伴生文件',
          '115 网盘中的原始视频文件（直接永久删除，无法通过待确认队列拦截）',
        ]}
        confirmText="确认启用自动删云端"
        loading={saveCfgMut.isPending}
        onConfirm={() => saveCfgMut.mutate()}
      />

      {/* 单条同时删除云端二次确认 */}
      <DangerConfirmDialog
        open={Boolean(deleteBothTarget)}
        onOpenChange={open => (!open ? setDeleteBothTarget(null) : undefined)}
        title="删除 STRM 与 115 云端文件？"
        description={
          deleteBothTarget ? (
            <span className="mp-privacy">
              {`确定删除「${deleteBothTarget.item_name}」对应的本地 STRM 及 115 云端源文件？`}
            </span>
          ) : undefined
        }
        impacts={
          deleteBothTarget
            ? [
                <span className="mp-privacy">{`本地文件：${deleteBothTarget.strm_path || deleteBothTarget.item_path}`}</span>,
                ...(deleteBothTarget.cloud_path
                  ? [<span className="mp-privacy">{`115 云端源文件：${deleteBothTarget.cloud_path}`}</span>]
                  : ['115 云端对应原始媒体文件（删除后不可撤销）']),
              ]
            : undefined
        }
        confirmText="确认一并删除"
        loading={Boolean(deleteBothTarget && pendingDecisionKey === `${deleteBothTarget.id}:both`)}
        onConfirm={() => {
          if (deleteBothTarget) {
            deleteDecisionMut.mutate({ id: deleteBothTarget.id, action: 'both' })
          }
        }}
      />

      {/* 批量删 STRM + 云端二次确认 */}
      <DangerConfirmDialog
        open={batchBothConfirmOpen}
        onOpenChange={setBatchBothConfirmOpen}
        title={`批量删除 ${selectedPendingItems.length} 项 STRM 与 115 云端文件？`}
        description="将同时清理所选影片对应的本地 .strm 文件与 115 网盘原始视频文件，云端删除操作不可撤销。"
        impacts={[
          ...selectedPendingItems.slice(0, 5).map(item => (
            <span className="mp-privacy">
              {`${item.item_name} · ${item.cloud_path || item.strm_path || item.item_path}`}
            </span>
          )),
          ...(selectedPendingItems.length > 5
            ? [`以及其余 ${selectedPendingItems.length - 5} 条待确认影片记录`]
            : []),
          '115 云端对应原始媒体文件将被直接删除且不可恢复',
        ]}
        confirmText={`确认一并删除 (${selectedPendingItems.length})`}
        loading={batchBusyAction === 'both'}
        onConfirm={() => void runBatchDecision('both')}
      />

      {/* 移除 Scripter-X 动作二次确认 */}
      <ConfirmDialog
        open={Boolean(removeTargetServer)}
        onOpenChange={open => (!open ? setRemoveTargetServer(null) : undefined)}
        title="移除本系统 Scripter-X 回调"
        description={
          removeTargetServer
            ? `确定从 Emby「${removeTargetServer}」的 Scripter-X 移除本系统写入的删片回调？不会影响其他插件或 Muvyo 脚本。`
            : undefined
        }
        confirmText="确认移除"
        tone="danger"
        loading={removeScripterXMut.isPending}
        onConfirm={() => {
          if (removeTargetServer) {
            removeScripterXMut.mutate(removeTargetServer)
          }
        }}
      />

      <UnsavedChangesBar
        visible={dirtyCount > 0}
        count={dirtyCount}
        saving={saveCfgMut.isPending}
        onSave={handleSaveStrategy}
        onDiscard={discardChanges}
        saveText="保存策略"
      />
    </div>
  )
}
