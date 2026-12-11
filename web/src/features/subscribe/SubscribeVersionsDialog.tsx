import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  CheckCircle2,
  Edit3,
  Folder,
  Layers,
  PauseCircle,
  PlayCircle,
  Plus,
  Radio,
  Sparkles,
  Trash2,
  Users,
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
  ProgressBar,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { SubscribeItem, SubscribeVersionRule } from '@/lib/api/types'
import { formatSeasonBadge } from './subscribeHelpers'

interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: SubscribeItem
}

export interface SubscribeVersionsDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  subscribe: SubscribeItem | null
  onEditVersion: (sub: SubscribeItem, versionId: string) => void
  onAddVersion: (sub: SubscribeItem) => void
  onOpenDecision: (sub: SubscribeItem) => void
}

function getVersionId(rule: SubscribeVersionRule, idx: number): string {
  return rule.version_id || rule.id || `v-${idx + 1}`
}

function getRuleFilterGroups(rule: SubscribeVersionRule): string[] {
  if (Array.isArray(rule.filter_groups) && rule.filter_groups.length > 0) return rule.filter_groups
  if (Array.isArray(rule.settings?.filter_groups) && rule.settings.filter_groups.length > 0) {
    return rule.settings.filter_groups
  }
  return []
}

function getRuleSites(rule: SubscribeVersionRule): number[] {
  if (Array.isArray(rule.sites) && rule.sites.length > 0) return rule.sites
  if (Array.isArray(rule.settings?.sites) && rule.settings.sites.length > 0) return rule.settings.sites
  return []
}

function isRuleBestVersion(rule: SubscribeVersionRule, sub: SubscribeItem | null): boolean {
  if (rule.best_version !== undefined) return Boolean(rule.best_version)
  if (rule.settings?.best_version !== undefined) return Boolean(rule.settings.best_version)
  return Boolean(sub?.best_version)
}

function getRuleSavePath(rule: SubscribeVersionRule): string {
  return (rule.save_path || rule.settings?.save_path || '').trim()
}

/**
 * 1:1 复刻老 Neo `SubscribeVersionsDialog.vue` 可视化多版本管理弹窗：
 * 展示版本名、规则摘要、完成进度条，支持独立启停、编辑、删除、新增版本以及一键跳转决策追踪卡。
 */
export function SubscribeVersionsDialog({
  open,
  onOpenChange,
  subscribe,
  onEditVersion,
  onAddVersion,
  onOpenDecision,
}: SubscribeVersionsDialogProps) {
  const queryClient = useQueryClient()
  const [localSub, setLocalSub] = useState<SubscribeItem | null>(subscribe)
  const [versions, setVersions] = useState<SubscribeVersionRule[]>([])
  const [deleteTarget, setDeleteTarget] = useState<{ rule: SubscribeVersionRule; vid: string } | null>(null)

  useEffect(() => {
    if (!open) return
    setLocalSub(subscribe)
    setVersions(Array.isArray(subscribe?.version_rules) ? subscribe.version_rules.map(r => ({ ...r })) : [])
    setDeleteTarget(null)
  }, [open, subscribe])

  const persistMut = useMutation({
    mutationFn: async (nextRules: SubscribeVersionRule[]) => {
      if (!localSub?.id) throw new Error('订阅信息无效')
      const versionMode = nextRules.length > 0 ? 'all' : 'any'
      const res = await api.put<ApiWriteResult>('subscribe/', {
        id: localSub.id,
        version_rules: nextRules,
        version_mode: versionMode,
      })
      if (res && res.success === false) {
        throw new Error(res.message || '保存版本规则失败')
      }
      return { res, nextRules }
    },
    onSuccess: ({ res, nextRules }) => {
      setVersions(nextRules)
      if (res?.data && typeof res.data === 'object') {
        setLocalSub(res.data)
      } else if (localSub) {
        setLocalSub({ ...localSub, version_rules: nextRules })
      }
      setDeleteTarget(null)
      toast.success('版本配置已更新')
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
    },
    onError: err => {
      toast.error(err instanceof Error ? err.message : '更新版本配置失败')
    },
  })

  const handleToggleEnabled = (vid: string) => {
    if (persistMut.isPending) return
    const next = versions.map((r, idx) =>
      getVersionId(r, idx) === vid ? { ...r, enabled: r.enabled === false } : r,
    )
    persistMut.mutate(next)
  }

  const handleConfirmDelete = () => {
    if (!deleteTarget || persistMut.isPending) return
    const next = versions.filter((r, idx) => getVersionId(r, idx) !== deleteTarget.vid)
    persistMut.mutate(next)
  }

  const seasonBadge = formatSeasonBadge(localSub?.season, localSub?.type)
  const displayName = [localSub?.name || '订阅', seasonBadge].filter(Boolean).join(' ')

  const completedVersionCount = versions.filter((rule, idx) => {
    const vid = getVersionId(rule, idx)
    const vp = localSub?.version_progress?.[vid]
    return Boolean(vp?.completed || (vp?.lack_episode !== undefined && vp.lack_episode === 0))
  }).length

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent size="md">
          <DialogHeader>
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-primary)] inline-flex items-center justify-center shrink-0">
                <Layers className="h-4 w-4" />
              </span>
              <div className="min-w-0">
                <DialogTitle>订阅多版本管理</DialogTitle>
                <DialogDescription className="truncate">{displayName}</DialogDescription>
              </div>
            </div>
          </DialogHeader>

          <DialogBody className="space-y-2.5">
            {versions.length === 0 ? (
              <EmptyState
                icon={<Layers className="h-8 w-8" />}
                title="当前为单版本订阅"
                description="添加多个独立版本（如 4K 收藏 + 1080P 追更、或不同字幕组）可并行监控与独立追踪进度"
                action={
                  localSub ? (
                    <Button
                      size="sm"
                      variant="primary"
                      onClick={() => {
                        onOpenChange(false)
                        onAddVersion(localSub)
                      }}
                    >
                      <Plus className="h-3.5 w-3.5" />
                      新增版本
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              versions.map((rule, idx) => {
                const vid = getVersionId(rule, idx)
                const enabled = rule.enabled !== false
                const vp = localSub?.version_progress?.[vid]
                const completed = Boolean(vp?.completed || (vp?.lack_episode !== undefined && vp.lack_episode === 0))
                const totalEp = vp?.total_episode ?? localSub?.total_episode ?? 0
                const completedEps = Array.isArray(vp?.completed_episodes)
                  ? vp.completed_episodes.length
                  : totalEp > 0 && vp?.lack_episode !== undefined
                    ? Math.max(0, totalEp - vp.lack_episode)
                    : 0
                const pct =
                  completed
                    ? 100
                    : totalEp > 0
                      ? Math.min(100, Math.round((completedEps / totalEp) * 100))
                      : 0
                const filterGroups = getRuleFilterGroups(rule)
                const sites = getRuleSites(rule)
                const savePath = getRuleSavePath(rule)
                const bestVer = isRuleBestVersion(rule, localSub)

                return (
                  <div
                    key={vid}
                    role="button"
                    tabIndex={0}
                    onClick={() => {
                      if (!localSub || persistMut.isPending) return
                      onOpenChange(false)
                      onEditVersion(localSub, vid)
                    }}
                    onKeyDown={e => {
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        if (!localSub || persistMut.isPending) return
                        onOpenChange(false)
                        onEditVersion(localSub, vid)
                      }
                    }}
                    className={cn(
                      'mp-well p-3.5 space-y-2.5 cursor-pointer transition-colors hover:bg-[var(--tile-hover-bg)]',
                      !enabled && 'opacity-70',
                    )}
                  >
                    <div className="flex items-start justify-between gap-2.5">
                      <div className="flex items-start gap-2.5 min-w-0 flex-1">
                        <span
                          className={cn(
                            'mt-0.5 shrink-0',
                            completed
                              ? 'text-[var(--status-ok)]'
                              : enabled
                                ? 'text-[var(--accent-primary)]'
                                : 'text-[var(--fg-muted)]',
                          )}
                        >
                          {completed ? (
                            <CheckCircle2 className="h-4 w-4" />
                          ) : enabled ? (
                            <Radio className="h-4 w-4" />
                          ) : (
                            <PauseCircle className="h-4 w-4" />
                          )}
                        </span>

                        <div className="min-w-0 flex-1 space-y-1">
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate">
                              {rule.name || `版本 ${idx + 1}`}
                            </span>
                            {bestVer && (
                              <Badge tone="accent" className="gap-0.5">
                                <Sparkles className="h-2.5 w-2.5" />
                                洗版
                              </Badge>
                            )}
                            {completed ? (
                              <Badge tone="ok">已完成</Badge>
                            ) : !enabled ? (
                              <Badge tone="neutral">已停用</Badge>
                            ) : (
                              <Badge tone="ok">监控中</Badge>
                            )}
                          </div>

                          {/* 规则摘要行 */}
                          <div className="flex items-center gap-2 flex-wrap text-[11.5px] text-[var(--fg-muted)]">
                            <span className="inline-flex items-center gap-1">
                              <Users className="h-3 w-3 shrink-0" />
                              {rule.release_group?.trim() || '不限制作组'}
                            </span>
                            {filterGroups.length > 0 && (
                              <span className="text-[var(--fg-secondary)]">
                                规则组：{filterGroups.join(' / ')}
                              </span>
                            )}
                            {sites.length > 0 && <span>{sites.length} 个站点</span>}
                            {savePath && (
                              <span className="inline-flex items-center gap-1 font-mono truncate max-w-[200px]" title={savePath}>
                                <Folder className="h-3 w-3 shrink-0" />
                                {savePath}
                              </span>
                            )}
                          </div>
                        </div>
                      </div>

                      {/* 卡片操作按钮组 */}
                      <div className="flex items-center gap-1 shrink-0" onClick={e => e.stopPropagation()}>
                        {localSub && (
                          <button
                            type="button"
                            title="查看决策追踪卡"
                            aria-label="查看决策追踪卡"
                            onClick={() => {
                              onOpenChange(false)
                              onOpenDecision(localSub)
                            }}
                            className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--bg-surface)] hover:text-[var(--accent-primary)] cursor-pointer transition-colors"
                          >
                            <Activity className="h-3.5 w-3.5" />
                          </button>
                        )}
                        <button
                          type="button"
                          title={enabled ? '停用版本' : '启用版本'}
                          aria-label={enabled ? `停用 ${rule.name}` : `启用 ${rule.name}`}
                          disabled={persistMut.isPending}
                          onClick={() => handleToggleEnabled(vid)}
                          className={cn(
                            'h-7 w-7 rounded-md inline-flex items-center justify-center cursor-pointer transition-colors disabled:opacity-40',
                            enabled
                              ? 'text-[var(--status-ok)] hover:bg-[var(--bg-surface)]'
                              : 'text-[var(--fg-muted)] hover:bg-[var(--bg-surface)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          {enabled ? <PauseCircle className="h-4 w-4" /> : <PlayCircle className="h-4 w-4" />}
                        </button>
                        {localSub && (
                          <button
                            type="button"
                            title="编辑版本"
                            aria-label={`编辑 ${rule.name}`}
                            disabled={persistMut.isPending}
                            onClick={() => {
                              onOpenChange(false)
                              onEditVersion(localSub, vid)
                            }}
                            className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--bg-surface)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors disabled:opacity-40"
                          >
                            <Edit3 className="h-3.5 w-3.5" />
                          </button>
                        )}
                        <button
                          type="button"
                          title="删除版本"
                          aria-label={`删除 ${rule.name}`}
                          disabled={persistMut.isPending}
                          onClick={() => setDeleteTarget({ rule, vid })}
                          className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--status-err-soft)] hover:text-[var(--status-err)] cursor-pointer transition-colors disabled:opacity-40"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    </div>

                    {/* 进度条 */}
                    {(totalEp > 0 || completed) && (
                      <div className="space-y-1">
                        <div className="flex items-center justify-between text-[11px] tabular-nums text-[var(--fg-muted)]">
                          <span>
                            {localSub?.type === '电影'
                              ? completed
                                ? '电影已完成'
                                : '等待匹配下载'
                              : `已完成 ${completedEps} / ${totalEp} 集`}
                          </span>
                          <span className="font-mono">{pct}%</span>
                        </div>
                        <ProgressBar value={pct} tone={enabled ? 'ok' : 'warn'} />
                      </div>
                    )}
                  </div>
                )
              })
            )}
          </DialogBody>

          <DialogFooter className="justify-between">
            <span className="text-xs text-[var(--fg-muted)] tabular-nums">
              {versions.length > 0 ? `已完成 ${completedVersionCount} / ${versions.length} 个版本` : '单版本模式'}
            </span>
            <div className="flex items-center gap-2">
              {localSub && (
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    onOpenChange(false)
                    onOpenDecision(localSub)
                  }}
                >
                  <Activity className="h-3.5 w-3.5" />
                  决策追踪卡
                </Button>
              )}
              {localSub && (
                <Button
                  size="sm"
                  variant="primary"
                  disabled={persistMut.isPending}
                  onClick={() => {
                    onOpenChange(false)
                    onAddVersion(localSub)
                  }}
                >
                  <Plus className="h-3.5 w-3.5" />
                  新增版本
                </Button>
              )}
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 删除版本应用内二次确认弹窗 */}
      <Dialog open={Boolean(deleteTarget)} onOpenChange={v => (!v ? setDeleteTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>确认删除版本</DialogTitle>
            <DialogDescription>
              确认从「{localSub?.name}」移除版本「{deleteTarget?.rule.name}」？此操作不会删除已下载的媒体文件。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button size="sm" variant="ghost" onClick={() => setDeleteTarget(null)}>
              取消
            </Button>
            <Button
              size="sm"
              variant="danger"
              loading={persistMut.isPending}
              onClick={handleConfirmDelete}
            >
              确认删除
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
