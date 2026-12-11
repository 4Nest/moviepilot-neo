import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Cloud,
  FileCode2,
  FolderTree,
  HardDrive,
  Link2,
  Power,
  RefreshCw,
  ScrollText,
  Settings,
  ShieldAlert,
  Trash2,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
  ConfirmDialog,
  HeaderTab,
  Input,
  ProgressBar,
  StatusDot,
  Textarea,
  formatBytes,
  formatTimeMs,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { formatTransferStateLabel } from '@/lib/displayLabels'
import { formatPercentSafe, normalizeNeoWarpMetrics, type RawNeoWarpMetrics } from '@/lib/formatMetrics'
import type {
  CloudGuardStatus,
  EmbyDeleteConfirmItem,
  OfflineTaskTrack,
  ShareTreeNode,
} from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import { StrmManagementTab } from './StrmManagementTab'
import { SyncDeleteTab } from './SyncDeleteTab'

type CloudTabId = 'cloud115' | 'strm' | 'neowarp' | 'sync-delete'

interface ApiWriteResult {
  success?: boolean
  message?: string
}

interface RawCloudGuardStatus extends CloudGuardStatus {
  tripped?: boolean
  reason?: string
  cooldown_end?: string
  frozen_p1_p2?: boolean
}

function formatCooldownEnd(raw?: string | null): string {
  if (!raw) return ''
  const ts = Date.parse(raw)
  if (Number.isNaN(ts) || ts <= 0) return ''
  const d = new Date(ts)
  if (d.getFullYear() <= 1970) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

export default function CloudWorkbenchPage() {
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const [searchParams, setSearchParams] = useSearchParams()

  const rawTab = searchParams.get('tab')
  const activeTab: CloudTabId =
    rawTab === 'strm'
      ? 'strm'
      : rawTab === 'neowarp'
        ? 'neowarp'
        : rawTab === 'sync-delete' || rawTab === 'delete-confirm'
          ? 'sync-delete'
          : 'cloud115'

  const setActiveTab = (next: string) => {
    const p = new URLSearchParams(searchParams)
    if (next === 'cloud115') p.delete('tab')
    else p.set('tab', next)
    setSearchParams(p, { replace: true })
  }

  // 离线与分享表单状态
  const [offlineLinks, setOfflineLinks] = useState('')
  const [shareUrl, setShareUrl] = useState('')
  const [shareCode, setShareCode] = useState('')
  const [shareNodes, setShareNodes] = useState<ShareTreeNode[]>([])
  const [selectedShareIds, setSelectedShareIds] = useState<Record<string, boolean>>({})
  const [cleanOrphanOpen, setCleanOrphanOpen] = useState(false)

  const guardQ = useQuery({
    queryKey: ['cloud', 'guard'],
    queryFn: async () => {
      const res = await api.get<RawCloudGuardStatus | { data?: RawCloudGuardStatus }>('cloud/guard')
      if (res && typeof res === 'object' && 'data' in res && res.data && typeof res.data === 'object') {
        return res.data
      }
      return res as RawCloudGuardStatus
    },
    refetchInterval: 10000,
  })

  const warpQ = useQuery({
    queryKey: ['mediaproxy', 'metrics'],
    queryFn: async () => normalizeNeoWarpMetrics(await api.get<RawNeoWarpMetrics>('mediaproxy/metrics')),
    refetchInterval: 10000,
  })

  const offlineQ = useQuery({
    queryKey: ['cloud', 'offline'],
    queryFn: async () => {
      const res = await api.get<{ items?: OfflineTaskTrack[]; data?: OfflineTaskTrack[] }>('cloud/offline/tasks')
      return res?.items || res?.data || (Array.isArray(res) ? res : [])
    },
    enabled: activeTab === 'cloud115',
  })

  const deleteConfirmQ = useQuery({
    queryKey: ['cloud', 'emby-delete-confirm'],
    queryFn: async () => {
      const res = await api.get<{ items?: EmbyDeleteConfirmItem[]; data?: EmbyDeleteConfirmItem[] }>(
        'cloud/emby-delete-confirm',
      )
      return res?.items || res?.data || (Array.isArray(res) ? res : [])
    },
  })

  // Mutations
  const toggleWarpMut = useMutation({
    mutationFn: (nextEnabled: boolean) =>
      api.post<ApiWriteResult>(nextEnabled ? 'mediaproxy/start' : 'mediaproxy/stop'),
    onSuccess: (res, nextEnabled) => {
      const errMsg = getApiFailureMessage(res, nextEnabled ? '启动 302 反代失败' : '停止 302 反代失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || (nextEnabled ? '已启动 302 反代服务' : '已停止 302 反代服务'))
      void queryClient.invalidateQueries({ queryKey: ['mediaproxy', 'metrics'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
  })

  const submitOfflineMut = useMutation({
    mutationFn: () =>
      api.post<ApiWriteResult>('cloud/offline/submit', {
        urls: offlineLinks
          .split('\n')
          .map(s => s.trim())
          .filter(Boolean),
      }),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '提交离线任务失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已提交离线任务')
      setOfflineLinks('')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'offline'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '提交离线失败'),
  })

  const parseShareMut = useMutation({
    mutationFn: () =>
      api.post<{ success?: boolean; message?: string; nodes?: ShareTreeNode[]; data?: ShareTreeNode[] }>(
        'cloud/share/tree',
        {
          share_url: shareUrl.trim(),
          receive_code: shareCode.trim() || undefined,
        },
      ),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '解析分享链接失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      const nodes = res?.nodes || res?.data || []
      setShareNodes(nodes)
      const allSel: Record<string, boolean> = {}
      nodes.forEach(n => {
        allSel[n.file_id] = true
      })
      setSelectedShareIds(allSel)
      toast.success(`已解析目录树（${nodes.length} 项）`)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '解析分享链接失败'),
  })

  const transferShareMut = useMutation({
    mutationFn: (mode: 'transfer' | 'share_mount') =>
      api.post<ApiWriteResult>(mode === 'share_mount' ? 'cloud/share/mount' : 'cloud/share/transfer', {
        share_url: shareUrl.trim(),
        receive_code: shareCode.trim() || undefined,
        file_ids: Object.entries(selectedShareIds)
          .filter(([, checked]) => checked)
          .map(([id]) => id),
      }),
    onSuccess: (res, mode) => {
      const errMsg = getApiFailureMessage(res, mode === 'share_mount' ? '直挂 STRM 失败' : '转存整理失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || (mode === 'share_mount' ? '已直挂 STRM' : '已提交转存并整理'))
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
  })

  const lifeEventMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('cloud/lifeevent/sync'),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '触发目录增量同步失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已触发目录增量同步')
      void queryClient.invalidateQueries({ queryKey: ['cloud'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发同步失败'),
  })

  const runAuditMut = useMutation({
    mutationFn: (cleanOrphans: boolean) =>
      api.post<ApiWriteResult>('cloud/strm/audit/run', { clean_orphans: cleanOrphans }),
    onSuccess: (res, clean) => {
      const errMsg = getApiFailureMessage(res, clean ? '清理失效死链失败' : '巡检失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || (clean ? '已清理失效 STRM' : '巡检已完成'))
      setCleanOrphanOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm', 'audit'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '巡检失败'),
  })

  const guard = guardQ.data
  const guardTripped = Boolean(guard?.tripped || guard?.state === 'cooldown')
  const guardStatusTone = guardTripped ? 'err' : guard?.state === 'degraded' ? 'warn' : 'ok'
  const guardStatusLabel = guardTripped ? '冷却保护中' : guard?.state === 'degraded' ? '降级巡检' : '通道正常'
  const guardCooldownText = formatCooldownEnd(guard?.cooldown_end || guard?.cooldown_until)
  const warp = warpQ.data
  const deleteRecords = deleteConfirmQ.data || []
  const pendingDeletesCount = deleteRecords.filter(i => i.status === 'pending').length

  const account = guard?.account
  const spaceUsedPct =
    account && (account.total || 0) > 0
      ? Math.min(100, Math.max(0, Math.round(((account.used || 0) / (account.total || 1)) * 100)))
      : 0

  const refreshActiveTab = () => {
    void guardQ.refetch()
    void warpQ.refetch()
    if (activeTab === 'cloud115') void offlineQ.refetch()
    if (activeTab === 'strm') {
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    }
    if (activeTab === 'sync-delete') {
      void deleteConfirmQ.refetch()
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'sync-delete'] })
    }
  }

  return (
    <div className="space-y-4">
      <HeaderTab
        items={[
          { value: 'cloud115', label: '115 网盘', icon: <Cloud /> },
          { value: 'strm', label: 'STRM 维护', icon: <FileCode2 /> },
          { value: 'neowarp', label: '302 反代', icon: <Zap /> },
          {
            value: 'sync-delete',
            label: '同步删除',
            icon: <Trash2 />,
            badge: pendingDeletesCount > 0 ? pendingDeletesCount : undefined,
          },
        ]}
        value={activeTab}
        onChange={setActiveTab}
        append={
          <>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => openLogModal({ scope: activeTab === 'neowarp' ? 'mediaproxy' : 'cloud115' })}
            >
              <ScrollText className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">{activeTab === 'neowarp' ? '反代日志' : '115 日志'}</span>
            </Button>
            <Button size="icon" variant="secondary" onClick={refreshActiveTab} title="刷新">
              <RefreshCw className="h-3.5 w-3.5" />
            </Button>
          </>
        }
      />

      {/* ==================== Tab 1：115 网盘（精简高密度排版） ==================== */}
      {activeTab === 'cloud115' && (
        <div className="space-y-4">
          {/* 1. 账号与云盘空间卡 */}
          <div className="mp-card p-4 space-y-3">
            {account ? (
              <div className="flex flex-col lg:flex-row lg:items-center justify-between gap-4">
                <div className="flex items-center gap-3 min-w-0">
                  {account.avatar ? (
                    <div className="h-10 w-10 rounded-full overflow-hidden border border-[var(--border-subtle)] shrink-0">
                      <img
                        src={account.avatar}
                        alt={account.user_name || '115 账号'}
                        referrerPolicy="no-referrer"
                        className="h-full w-full object-cover mp-privacy-media"
                      />
                    </div>
                  ) : (
                    <div className="h-10 w-10 rounded-full bg-[var(--accent-soft)] text-[var(--accent-primary)] flex items-center justify-center shrink-0">
                      <Cloud className="h-5 w-5" />
                    </div>
                  )}
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="text-[14px] font-semibold text-[var(--fg-primary)] truncate mp-privacy">
                        {account.user_name || '115 账号'}
                      </span>
                      {account.vip_level && <Badge tone="info">{account.vip_level}</Badge>}
                      <StatusDot status={guardStatusTone} pulse={guardTripped} label={guardStatusLabel} />
                    </div>
                    <div className="text-xs font-mono text-[var(--fg-muted)] mp-privacy">
                      {account.user_id ? `UID ${account.user_id}` : '115 OpenAPI'}
                      {account.vip_expire
                        ? ` · 到期 ${new Date(account.vip_expire * 1000).toLocaleDateString('zh-CN')}`
                        : ''}
                    </div>
                  </div>
                </div>

                <div className="flex flex-col sm:flex-row sm:items-center gap-4 lg:gap-5 shrink-0">
                  {(account.total || 0) > 0 && (
                    <div className="min-w-[210px] space-y-1.5">
                      <div className="flex items-center justify-between gap-3 text-xs font-mono tabular-nums">
                        <span className="text-[var(--fg-primary)] font-medium">
                          {account.used_format || formatBytes(account.used || 0)}
                          <span className="text-[var(--fg-muted)] font-normal">
                            {' '}
                            / {account.total_format || formatBytes(account.total || 0)}
                          </span>
                        </span>
                        <span className="text-[11px] text-[var(--fg-muted)]">
                          剩 {account.remain_format || formatBytes(account.available || 0)}
                        </span>
                      </div>
                      <ProgressBar value={spaceUsedPct} tone={spaceUsedPct > 90 ? 'warn' : 'accent'} />
                    </div>
                  )}

                  <div className="flex items-center gap-2 shrink-0">
                    <Button size="sm" variant="secondary" loading={lifeEventMut.isPending} onClick={() => lifeEventMut.mutate()}>
                      <RefreshCw className="h-3.5 w-3.5" />
                      增量同步
                    </Button>
                    <Button size="sm" variant="ghost" asChild>
                      <Link to="/settings?tab=cloud">
                        <Settings className="h-3.5 w-3.5" />
                        设置
                      </Link>
                    </Button>
                  </div>
                </div>
              </div>
            ) : (
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-2.5">
                  <HardDrive className="h-4 w-4 text-[var(--fg-muted)]" />
                  <span className="text-sm font-medium text-[var(--fg-primary)]">尚未登录 115 网盘</span>
                  <StatusDot status={guardStatusTone} label={guardStatusLabel} />
                </div>
                <Button size="sm" variant="primary" asChild>
                  <Link to="/settings?tab=cloud">前往扫码登录</Link>
                </Button>
              </div>
            )}

            {guardTripped && (
              <div className="rounded-lg bg-[var(--status-err-soft)] border border-[color-mix(in_srgb,var(--status-err)_30%,transparent)] px-3.5 py-2 flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--status-err)]">
                <div className="flex items-center gap-2 min-w-0">
                  <ShieldAlert className="h-4 w-4 shrink-0" />
                  <span className="font-medium">
                    115 通道熔断保护中{guard?.reason ? `：${guard.reason}` : ''}
                  </span>
                </div>
                {guardCooldownText && (
                  <span className="font-mono tabular-nums text-[11px] shrink-0">冷却至 {guardCooldownText}</span>
                )}
              </div>
            )}
          </div>

          {/* 2. 离线下载 + 分享转存/直挂（严格等高双栏） */}
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-stretch">
            <div className="mp-card p-4 flex flex-col gap-3">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <Link2 className="h-4 w-4 text-[var(--accent-primary)]" />
                  <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">离线下载</h3>
                </div>
                <Button
                  size="sm"
                  variant="primary"
                  disabled={!offlineLinks.trim()}
                  loading={submitOfflineMut.isPending}
                  onClick={() => submitOfflineMut.mutate()}
                >
                  <Cloud className="h-3.5 w-3.5" />
                  提交离线
                </Button>
              </div>
              <Textarea
                rows={3}
                value={offlineLinks}
                onChange={e => setOfflineLinks(e.target.value)}
                placeholder="每行一条 magnet 或 ed2k 链接..."
                className="font-mono text-xs flex-1 min-h-[78px]"
              />
            </div>

            <div className="mp-card p-4 flex flex-col gap-3">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <FolderTree className="h-4 w-4 text-[var(--accent-primary)]" />
                  <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">分享转存 / 直挂</h3>
                </div>
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={!shareUrl.trim()}
                  loading={parseShareMut.isPending}
                  onClick={() => parseShareMut.mutate()}
                >
                  解析目录
                </Button>
              </div>

              <div className="flex items-center gap-2">
                <Input
                  value={shareUrl}
                  onChange={e => setShareUrl(e.target.value)}
                  placeholder="粘贴 115 分享链接（https://115cdn.com/s/...）"
                  className="font-mono text-xs flex-1 min-w-0"
                />
                <Input
                  value={shareCode}
                  onChange={e => setShareCode(e.target.value)}
                  placeholder="访问码"
                  className="font-mono text-xs w-24 shrink-0"
                />
              </div>

              {shareNodes.length > 0 ? (
                <div className="space-y-2.5 pt-2 border-t border-[var(--mp-hairline)]">
                  <div className="mp-well max-h-44 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
                    {shareNodes.map(node => (
                      <label
                        key={node.file_id}
                        className="px-3 py-2 flex items-center justify-between gap-2 text-xs cursor-pointer hover:bg-[var(--tile-bg)]/40"
                      >
                        <div className="flex items-center gap-2 min-w-0">
                          <Checkbox
                            checked={Boolean(selectedShareIds[node.file_id])}
                            onCheckedChange={v =>
                              setSelectedShareIds(prev => ({ ...prev, [node.file_id]: Boolean(v) }))
                            }
                          />
                          <span className="truncate text-[var(--fg-primary)]">{node.name}</span>
                        </div>
                        <span className="font-mono tabular-nums text-[var(--fg-muted)] shrink-0">
                          {node.is_dir ? '目录' : formatBytes(node.size)}
                        </span>
                      </label>
                    ))}
                  </div>
                  <div className="flex items-center justify-end gap-2">
                    <Button
                      size="xs"
                      variant="secondary"
                      loading={transferShareMut.isPending && transferShareMut.variables === 'share_mount'}
                      disabled={transferShareMut.isPending}
                      onClick={() => transferShareMut.mutate('share_mount')}
                    >
                      直挂 STRM
                    </Button>
                    <Button
                      size="xs"
                      variant="primary"
                      loading={transferShareMut.isPending && transferShareMut.variables === 'transfer'}
                      disabled={transferShareMut.isPending}
                      onClick={() => transferShareMut.mutate('transfer')}
                    >
                      转存并整理
                    </Button>
                  </div>
                </div>
              ) : (
                <div className="text-[11px] text-[var(--fg-muted)] mt-auto">
                  解析分享链接后，可勾选文件直接生成直挂 STRM 或转存整理入库。
                </div>
              )}
            </div>
          </div>

          {/* 3. 离线任务队列（紧凑呈现） */}
          <div className="mp-card overflow-hidden">
            <div className="px-4 py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between">
              <div className="flex items-center gap-2">
                <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">离线任务队列</h3>
                {(offlineQ.data || []).length > 0 && <Badge tone="neutral">{(offlineQ.data || []).length}</Badge>}
              </div>
              <Button size="xs" variant="ghost" loading={offlineQ.isFetching} onClick={() => void offlineQ.refetch()}>
                <RefreshCw className="h-3 w-3" />
                刷新
              </Button>
            </div>
            {(offlineQ.data || []).length === 0 ? (
              <div className="px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无离线任务</div>
            ) : (
              <div className="divide-y divide-[var(--mp-hairline)]">
                {(offlineQ.data || []).map(task => (
                  <div key={task.id} className="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3">
                    <div className="min-w-0 flex-1 space-y-1.5">
                      <div className="flex items-center gap-2 flex-wrap">
                        <Badge
                          tone={
                            task.transfer_state === 'transferred'
                              ? 'ok'
                              : task.transfer_state === 'failed'
                                ? 'err'
                                : 'accent'
                          }
                        >
                          {formatTransferStateLabel(task.transfer_state)}
                        </Badge>
                        <span className="text-[13px] font-medium text-[var(--fg-primary)] truncate">{task.name}</span>
                      </div>
                      <ProgressBar value={task.percent} tone={task.transfer_state === 'failed' ? 'err' : 'accent'} />
                      {task.last_error && <p className="text-xs text-[var(--status-err)]">{task.last_error}</p>}
                    </div>
                    <div className="flex items-center gap-2 shrink-0 text-xs font-mono tabular-nums text-[var(--fg-muted)]">
                      <span>{Number.isFinite(task.percent) ? `${task.percent.toFixed(0)}%` : '—'}</span>
                      {task.transfer_state === 'failed' && (
                        <Button
                          size="xs"
                          variant="secondary"
                          onClick={() => openLogModal({ scope: 'cloud115', traceId: task.trace_id, search: task.info_hash })}
                        >
                          查日志
                        </Button>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {/* ==================== Tab 2：STRM 维护 ==================== */}
      {activeTab === 'strm' && (
        <StrmManagementTab
          lastSyncAt={guard?.last_sync_at}
          onOpenCleanOrphan={() => setCleanOrphanOpen(true)}
          onTriggerLifeEvent={() => lifeEventMut.mutate()}
          lifeEventPending={lifeEventMut.isPending}
          onTriggerAudit={() => runAuditMut.mutate(false)}
          auditPending={runAuditMut.isPending}
        />
      )}

      {/* ==================== Tab 3：302 反代 ==================== */}
      {activeTab === 'neowarp' && (
        <div className="mp-card p-4 space-y-3.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2.5">
              <Zap className="h-4 w-4 text-[var(--accent-primary)]" />
              <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">Neo-Warp 302 反代</h2>
              <Badge tone={warp?.enabled ? 'ok' : 'neutral'} className="font-mono">
                {warp?.enabled ? (warp.listen_port ? `:${warp.listen_port}` : '运行中') : '已停止'}
              </Badge>
            </div>
            <div className="flex items-center gap-2">
              <Button size="sm" variant="secondary" asChild>
                <Link to="/settings?tab=cloud&section=sec-cloud-neowarp">
                  <Settings className="h-3.5 w-3.5" />
                  反代参数
                </Link>
              </Button>
              <Button
                size="sm"
                variant={warp?.enabled ? 'danger' : 'primary'}
                loading={toggleWarpMut.isPending}
                onClick={() => toggleWarpMut.mutate(!warp?.enabled)}
              >
                <Power className="h-3.5 w-3.5" />
                {warp?.enabled ? '停止反代' : '启动反代'}
              </Button>
            </div>
          </div>

          <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2.5">
            <div className="mp-well px-3 py-2.5">
              <div className="text-[11px] text-[var(--fg-muted)]">今日 302</div>
              <div className="mt-1 text-base font-semibold font-mono tabular-nums text-[var(--fg-primary)]">
                {warp?.requests_today ?? 0}
              </div>
            </div>
            <div className="mp-well px-3 py-2.5">
              <div className="text-[11px] text-[var(--fg-muted)]">缓存命中率</div>
              <div className="mt-1 text-base font-semibold font-mono tabular-nums text-[var(--fg-primary)]">
                {formatPercentSafe(warp?.redirect_hit_rate)}
              </div>
            </div>
            <div className="mp-well px-3 py-2.5">
              <div className="text-[11px] text-[var(--fg-muted)]">预热命中率</div>
              <div className="mt-1 text-base font-semibold font-mono tabular-nums text-[var(--status-ok)]">
                {formatPercentSafe(warp?.preheat_hit_rate)}
              </div>
            </div>
            <div className="mp-well px-3 py-2.5">
              <div className="text-[11px] text-[var(--fg-muted)]">平均起播</div>
              <div className="mt-1 text-base font-semibold font-mono tabular-nums text-[var(--accent-primary)]">
                {warp && warp.avg_latency_ms !== null ? formatTimeMs(warp.avg_latency_ms) : '—'}
              </div>
            </div>
            <div className="mp-well px-3 py-2.5">
              <div className="text-[11px] text-[var(--fg-muted)]">MediaInfo 缓存</div>
              <div className="mt-1 text-base font-semibold font-mono tabular-nums text-[var(--fg-primary)]">
                {warp?.mediainfo_cached ?? 0}
                {warp && warp.mediainfo_pending > 0 ? (
                  <span className="text-xs text-[var(--fg-muted)] ml-1">/{warp.mediainfo_pending}</span>
                ) : null}
              </div>
            </div>
            <div className="mp-well px-3 py-2.5">
              <div className="text-[11px] text-[var(--fg-muted)]">阻断探测</div>
              <div className="mt-1 text-base font-semibold font-mono tabular-nums text-[var(--fg-primary)]">
                {warp?.ffprobe_blocked_today ?? 0}
              </div>
            </div>
          </div>
        </div>
      )}

      {/* ==================== Tab 4：同步删除（含 Scripter-X 一键配置） ==================== */}
      {activeTab === 'sync-delete' && (
        <SyncDeleteTab records={deleteRecords} onRefreshRecords={() => void deleteConfirmQ.refetch()} />
      )}

      {/* 清理失效 STRM 二次确认 */}
      <ConfirmDialog
        open={cleanOrphanOpen}
        onOpenChange={setCleanOrphanOpen}
        title="清理失效 STRM"
        description="将移除本地失效或孤立的 .strm 文件，不影响同目录外挂字幕与 115 网盘源文件。"
        confirmText="确认清理"
        tone="danger"
        loading={runAuditMut.isPending}
        onConfirm={() => runAuditMut.mutate(true)}
      />
    </div>
  )
}
