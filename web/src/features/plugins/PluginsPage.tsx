import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  History,
  MoreHorizontal,
  PackagePlus,
  Puzzle,
  RefreshCw,
  RotateCcw,
  ScrollText,
  ShieldAlert,
  Terminal,
  Trash2,
  User,
} from 'lucide-react'
import {
  Badge,
  Button,
  ConfirmDialog,
  DangerConfirmDialog,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
  Skeleton,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import {
  isPluginPendingGrant,
  listInstalledPlugins,
  rollbackPlugin,
  type InstalledPlugin,
} from '@/api/plugins'
import { resolvePluginAssetUrl } from '@/plugin-runtime/resolvePluginUrl'
import { useUIStore } from '@/stores/uiStore'
import { PluginPermissionDialog } from './PluginPermissionDialog'
import { PluginRegistryDrawer } from './PluginRegistryDrawer'
import { PluginTrustBadge } from './PluginTrustBadge'
import { PluginUninstallDialog } from './PluginUninstallDialog'

const ICON_TONE_PALETTE = [
  'bg-sky-500/12 text-sky-400',
  'bg-emerald-500/12 text-emerald-400',
  'bg-violet-500/12 text-violet-400',
  'bg-amber-500/12 text-amber-400',
  'bg-rose-500/12 text-rose-400',
  'bg-cyan-500/12 text-cyan-400',
]

function hashString(input: string): number {
  let h = 2166136261
  for (let i = 0; i < input.length; i += 1) {
    h ^= input.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return Math.abs(h)
}

function isPendingGrant(plugin: InstalledPlugin): boolean {
  return isPluginPendingGrant(plugin)
}

function getPluginHealthMeta(plugin: InstalledPlugin): {
  dotClass: string
  statusText: string
  textClass: string
} {
  if (plugin.missing_binaries.length > 0) {
    return {
      dotClass: 'bg-[var(--status-err)]',
      statusText: '依赖缺失',
      textClass: 'text-[var(--status-err)]',
    }
  }
  if (isPendingGrant(plugin)) {
    return {
      dotClass: 'bg-[var(--status-warn)]',
      statusText: '待授权',
      textClass: 'text-[var(--status-warn)]',
    }
  }
  if (plugin.health === 'circuit_open') {
    return {
      dotClass: 'bg-[var(--status-err)] mp-dot-pulse',
      statusText: '已熔断',
      textClass: 'text-[var(--status-err)]',
    }
  }
  if (plugin.health === 'degraded') {
    return {
      dotClass: 'bg-[var(--status-warn)]',
      statusText: '降级',
      textClass: 'text-[var(--status-warn)]',
    }
  }
  if (plugin.enabled || plugin.running) {
    return {
      dotClass: 'bg-[var(--status-ok)]',
      statusText: '运行中',
      textClass: 'text-[var(--status-ok)]',
    }
  }
  return {
    dotClass: 'bg-[var(--fg-muted)]',
    statusText: '已停用',
    textClass: 'text-[var(--fg-muted)]',
  }
}

function resolvePluginIconUrl(id: string, rawIcon?: string, assetsVersion?: string): string {
  const trimmed = (rawIcon || '').trim()
  if (trimmed.startsWith('data:image/')) {
    return trimmed
  }
  // 后端只返回插件目录内真实存在的图标；为空或不安全时直接走首字母占位，不再盲拼 icon.png 造成 404
  if (!trimmed) {
    return ''
  }
  return resolvePluginAssetUrl(id, trimmed, assetsVersion) || ''
}

function PluginIcon({
  id,
  name,
  icon,
  assetsVersion,
}: {
  id: string
  name?: string
  icon?: string
  assetsVersion?: string
}) {
  const [imgFailed, setImgFailed] = useState(false)
  const src = useMemo(() => resolvePluginIconUrl(id, icon, assetsVersion), [id, icon, assetsVersion])

  useEffect(() => {
    setImgFailed(false)
  }, [src])

  const displayName = (name || id).trim()
  const initial = displayName.slice(0, 2).toUpperCase()
  const toneClass = ICON_TONE_PALETTE[hashString(id) % ICON_TONE_PALETTE.length]

  if (!imgFailed && src) {
    return (
      <div className="h-10 w-10 rounded-[10px] bg-[var(--surface-recessed)] p-1.5 flex items-center justify-center shrink-0 overflow-hidden">
        <img
          src={src}
          alt={displayName}
          loading="lazy"
          onError={() => setImgFailed(true)}
          className="h-full w-full object-contain rounded-[5px]"
        />
      </div>
    )
  }

  return (
    <div
      className={cn(
        'h-10 w-10 rounded-[10px] flex items-center justify-center shrink-0 select-none font-semibold text-xs tracking-tight',
        toneClass,
      )}
    >
      {initial}
    </div>
  )
}

export default function PluginsPage() {
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)

  const [search, setSearch] = useState('')
  const [stateFilter, setStateFilter] = useState<'all' | 'enabled' | 'disabled' | 'attention'>('all')
  const [togglingId, setTogglingId] = useState<string | null>(null)
  const [reloadingId, setReloadingId] = useState<string | null>(null)

  // 插件源与安装抽屉
  const [registryDrawerOpen, setRegistryDrawerOpen] = useState(false)
  // 待授权弹窗
  const [grantTarget, setGrantTarget] = useState<InstalledPlugin | null>(null)
  // 回滚二次确认
  const [rollbackTarget, setRollbackTarget] = useState<InstalledPlugin | null>(null)
  // 卸载弹窗
  const [uninstallTarget, setUninstallTarget] = useState<InstalledPlugin | null>(null)
  // 重置状态二次确认（会清空插件配置与存储数据）
  const [resetTarget, setResetTarget] = useState<InstalledPlugin | null>(null)

  const listQ = useQuery({
    queryKey: ['plugin', 'installed'],
    queryFn: listInstalledPlugins,
  })

  const reloadMut = useMutation({
    mutationFn: async (id: string) => {
      setReloadingId(id)
      const res = await api.get(`plugin/reload/${encodeURIComponent(id)}`)
      return assertApiSuccess(res, '热重载插件失败，请查看插件日志后重试')
    },
    onSuccess: (_, id) => {
      toast.success(`已重载 ${id}`)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '热重载插件失败，请查看插件日志后重试'),
    onSettled: () => setReloadingId(null),
  })

  const toggleMut = useMutation({
    mutationFn: async (plugin: InstalledPlugin) => {
      setTogglingId(plugin.id)
      const isRunning = plugin.enabled || plugin.running
      const res = await api
        .post(`plugin/${encodeURIComponent(plugin.id)}/${isRunning ? 'stop' : 'start'}`)
        .catch(() => api.put(`plugin/${encodeURIComponent(plugin.id)}`, { state: !isRunning }))
      return assertApiSuccess(res, isRunning ? '停用插件失败，请稍后重试' : '启用插件失败，请查看插件日志后重试')
    },
    onSuccess: (_, plugin) => {
      const wasRunning = plugin.enabled || plugin.running
      toast.success(wasRunning ? `已停用 ${plugin.name || plugin.id}` : `已启用 ${plugin.name || plugin.id}`)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: (err, plugin) => {
      const wasRunning = plugin.enabled || plugin.running
      toast.error(
        err instanceof Error
          ? err.message
          : wasRunning
            ? '停用插件失败，请稍后重试'
            : '启用插件失败，请查看插件日志后重试',
      )
    },
    onSettled: () => setTogglingId(null),
  })

  const resetMut = useMutation({
    mutationFn: async (id: string) => {
      const res = await api.post(`plugin/${encodeURIComponent(id)}/reset`)
      return assertApiSuccess(res, '重置插件状态失败，请稍后重试')
    },
    onSuccess: (_, id) => {
      toast.success(`已重置 ${id}`)
      setResetTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重置插件状态失败，请稍后重试'),
  })

  const rollbackMut = useMutation({
    mutationFn: (plugin: InstalledPlugin) => rollbackPlugin(plugin.id, plugin.backup_versions[0]),
    onSuccess: (_, plugin) => {
      toast.success(`已将 ${plugin.name} 回滚至上一版本`)
      setRollbackTarget(null)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '回滚失败'),
  })

  const plugins = useMemo(() => listQ.data || [], [listQ.data])
  const enabledCount = useMemo(() => plugins.filter(p => p.enabled || p.running).length, [plugins])
  const attentionCount = useMemo(
    () => plugins.filter(p => isPendingGrant(p) || p.missing_binaries.length > 0 || p.health === 'circuit_open').length,
    [plugins],
  )

  const filteredPlugins = useMemo(() => {
    const q = search.trim().toLowerCase()
    return plugins.filter(p => {
      const active = p.enabled || p.running
      if (stateFilter === 'enabled' && !active) return false
      if (stateFilter === 'disabled' && active) return false
      if (stateFilter === 'attention' && !isPendingGrant(p) && p.missing_binaries.length === 0 && p.health !== 'circuit_open') {
        return false
      }
      if (!q) return true
      return `${p.name} ${p.id} ${p.description} ${p.author}`.toLowerCase().includes(q)
    })
  }, [plugins, search, stateFilter])

  return (
    <div className="space-y-4">
      {/* 单行极简顶栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5 min-w-0">
          <h1 className="text-[19px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)]">插件</h1>
          {plugins.length > 0 && (
            <span className="h-5 px-2 rounded-full bg-[var(--tile-bg)] text-[11px] font-mono tabular-nums text-[var(--fg-secondary)] inline-flex items-center">
              {enabledCount}/{plugins.length} 运行中
            </span>
          )}
        </div>

        <div className="flex items-center gap-2 flex-wrap">
          {plugins.length > 0 && (
            <div className="mp-tab-groove inline-flex items-center gap-0.5">
              {(
                [
                  { id: 'all', label: '全部' },
                  { id: 'enabled', label: '运行中' },
                  { id: 'disabled', label: '已停用' },
                  ...(attentionCount > 0 ? [{ id: 'attention', label: `待处理 (${attentionCount})` }] : []),
                ] as Array<{ id: 'all' | 'enabled' | 'disabled' | 'attention'; label: string }>
              ).map(item => (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setStateFilter(item.id)}
                  className={cn(
                    'h-[26px] px-2.5 rounded-[6px] text-xs font-medium transition-all cursor-pointer border',
                    stateFilter === item.id
                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                      : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  {item.label}
                </button>
              ))}
            </div>
          )}

          {plugins.length > 2 && (
            <SearchInput
              size="sm"
              value={search}
              onValueChange={setSearch}
              placeholder="搜索插件..."
              aria-label="搜索插件"
              className="w-44 sm:w-52"
            />
          )}

          <Button
            size="sm"
            variant="primary"
            onClick={() => setRegistryDrawerOpen(true)}
          >
            <PackagePlus className="h-3.5 w-3.5" />
            插件源与安装
          </Button>

          <Button
            size="icon"
            variant="secondary"
            onClick={() => void listQ.refetch()}
            title="刷新插件列表"
            aria-label="刷新插件列表"
          >
            <RefreshCw className={cn('h-3.5 w-3.5', listQ.isFetching && 'animate-spin')} />
          </Button>
        </div>
      </div>

      {/* 插件网格 */}
      {listQ.isLoading ? (
        <ProgressiveGrid minItemWidth={300} gap={14}>
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-[144px] w-full rounded-xl" />
          ))}
        </ProgressiveGrid>
      ) : listQ.isError ? (
        <QueryErrorState
          title="加载插件列表失败"
          error={listQ.error}
          onRetry={() => void listQ.refetch()}
          retrying={listQ.isFetching}
        />
      ) : filteredPlugins.length === 0 ? (
        <div className="mp-card">
          <EmptyState
            icon={<Puzzle className="h-8 w-8" />}
            title={plugins.length === 0 ? '暂无已安装插件' : '没有匹配的插件'}
            description={
              plugins.length === 0
                ? '可点击右上角「插件源与安装」从官方源、认证源、GitHub 源或本地归档安装插件'
                : '可尝试清空关键词或切换筛选状态'
            }
          />
        </div>
      ) : (
        <ProgressiveGrid minItemWidth={310} gap={14}>
          {filteredPlugins.map(plugin => {
            const health = getPluginHealthMeta(plugin)
            const detailPath = `/plugins/${encodeURIComponent(plugin.id)}`
            const displayName = plugin.name || plugin.id
            const pendingGrant = isPendingGrant(plugin)
            const hasMissingBins = plugin.missing_binaries.length > 0
            const isActive = plugin.enabled || plugin.running

            return (
              <div
                key={plugin.id}
                className={cn(
                  'group relative mp-card mp-hover-lift p-4 flex flex-col justify-between gap-3 transition-all focus-within:ring-2 focus-within:ring-[var(--accent-primary)]/40',
                  !isActive && !pendingGrant && !hasMissingBins && 'opacity-75 hover:opacity-100',
                )}
              >
                {/* 头部：图标 + 名称/版本/信任徽章 + 启停开关 & 更多 */}
                <div className="flex items-start justify-between gap-3">
                  <div className="flex items-center gap-3 min-w-0">
                    <PluginIcon
                      id={plugin.id}
                      name={displayName}
                      icon={plugin.icon}
                      assetsVersion={plugin.assets_version || plugin.version}
                    />
                    <div className="min-w-0">
                      <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                        <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)] truncate leading-snug">
                          {/* 原生链接覆盖整卡（after 伪元素铺满），支持右键 / 中键新标签页打开详情 */}
                          <Link
                            to={detailPath}
                            className="outline-none after:absolute after:inset-0 after:rounded-[inherit] after:content-['']"
                          >
                            {displayName}
                          </Link>
                        </h2>
                        {plugin.version && (
                          <span className="text-[11px] font-mono tabular-nums text-[var(--fg-muted)] shrink-0">
                            v{plugin.version}
                          </span>
                        )}
                        <PluginTrustBadge level={plugin.trust_level} author={plugin.publisher || plugin.author} />
                      </div>
                      <div className="mt-0.5 flex items-center gap-1.5 text-[11.5px]">
                        <span className={cn('h-1.5 w-1.5 rounded-full shrink-0', health.dotClass)} />
                        <span className={cn('font-medium', health.textClass)}>{health.statusText}</span>
                        {plugin.author && (
                          <>
                            <span className="text-[var(--border-strong)]">·</span>
                            <span className="inline-flex items-center gap-1 text-[var(--fg-muted)] truncate">
                              <User className="h-3 w-3 shrink-0" />
                              <span className="truncate">{plugin.author}</span>
                            </span>
                          </>
                        )}
                      </div>
                    </div>
                  </div>

                  <div className="relative z-10 flex items-center gap-1.5 shrink-0 pt-0.5">
                    <Switch
                      aria-label={`切换 ${displayName} 启用状态`}
                      checked={isActive}
                      disabled={togglingId === plugin.id}
                      onCheckedChange={() => toggleMut.mutate(plugin)}
                    />
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <button
                          type="button"
                          aria-label={`${displayName} 更多操作`}
                          className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
                        >
                          <MoreHorizontal className="h-4 w-4" />
                        </button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        {pendingGrant && (
                          <>
                            <DropdownMenuItem onSelect={() => setGrantTarget(plugin)}>
                              <ShieldAlert className="h-3.5 w-3.5 text-[var(--status-warn)]" />
                              去授权 ({plugin.pending_permissions.length || plugin.permissions.length})
                            </DropdownMenuItem>
                            <DropdownMenuSeparator />
                          </>
                        )}
                        <DropdownMenuItem
                          disabled={reloadingId === plugin.id}
                          onSelect={() => {
                            if (reloadingId === plugin.id) return
                            reloadMut.mutate(plugin.id)
                          }}
                        >
                          <RefreshCw className={cn('h-3.5 w-3.5', reloadingId === plugin.id && 'animate-spin')} />
                          {reloadingId === plugin.id ? '重载中...' : '热重载'}
                        </DropdownMenuItem>
                        <DropdownMenuItem onSelect={() => openLogModal({ scope: `plugin:${plugin.id}` })}>
                          <ScrollText className="h-3.5 w-3.5" />
                          查看日志
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          disabled={!plugin.can_rollback && plugin.backup_versions.length === 0}
                          onSelect={() => setRollbackTarget(plugin)}
                        >
                          <History className="h-3.5 w-3.5" />
                          回滚上一版本
                          {plugin.backup_versions[0] ? ` (v${plugin.backup_versions[0]})` : ''}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem onSelect={() => setResetTarget(plugin)}>
                          <RotateCcw className="h-3.5 w-3.5" />
                          重置状态
                        </DropdownMenuItem>
                        <DropdownMenuItem danger onSelect={() => setUninstallTarget(plugin)}>
                          <Trash2 className="h-3.5 w-3.5" />
                          卸载插件
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>
                </div>

                {/* 待授权 / 依赖缺失内联提示条（无硬边框反套娃风格） */}
                {(pendingGrant || hasMissingBins) && (
                  <div className="relative z-10 space-y-1.5">
                    {pendingGrant && (
                      <div className="flex items-center justify-between gap-2 rounded-lg bg-[var(--status-warn-soft)] px-2.5 py-1.5 text-[11.5px] text-[var(--status-warn)]">
                        <span className="inline-flex items-center gap-1.5 min-w-0 truncate">
                          <ShieldAlert className="h-3.5 w-3.5 shrink-0" />
                          <span className="truncate">
                            待授权：{plugin.pending_permissions.length || plugin.permissions.length} 项权限未确认
                          </span>
                        </span>
                        <Button
                          size="xs"
                          variant="tonal"
                          onClick={() => setGrantTarget(plugin)}
                          className="shrink-0 h-6 px-2 text-[11px]"
                        >
                          去授权
                        </Button>
                      </div>
                    )}
                    {hasMissingBins && (
                      <div className="flex items-center gap-1.5 rounded-lg bg-[var(--status-err-soft)] px-2.5 py-1.5 text-[11.5px] text-[var(--status-err)]">
                        <Terminal className="h-3.5 w-3.5 shrink-0" />
                        <span className="truncate">
                          依赖缺失：<span className="font-mono">{plugin.missing_binaries.join(', ')}</span>
                        </span>
                      </div>
                    )}
                  </div>
                )}

                {/* 简介与进入引导 */}
                <div className="flex items-end justify-between gap-3">
                  <p className="text-xs text-[var(--fg-secondary)] leading-[1.55] line-clamp-2 flex-1 min-w-0">
                    {plugin.description || '点击进入插件面板与设置'}
                  </p>
                  <div className="flex items-center gap-2 shrink-0">
                    {plugin.can_rollback && (
                      <Badge tone="neutral" className="text-[11px]">
                        可回滚
                      </Badge>
                    )}
                    <span className="inline-flex items-center gap-0.5 text-[11.5px] font-medium text-[var(--fg-muted)] group-hover:text-[var(--accent-text)] transition-colors">
                      进入
                      <ArrowRight className="h-3.5 w-3.5 transition-transform duration-150 group-hover:translate-x-0.5" />
                    </span>
                  </div>
                </div>
              </div>
            )
          })}
        </ProgressiveGrid>
      )}

      {/* 插件源与安装抽屉 */}
      <PluginRegistryDrawer
        open={registryDrawerOpen}
        onOpenChange={setRegistryDrawerOpen}
        installedPlugins={plugins}
        onInstalledChange={() => void queryClient.invalidateQueries({ queryKey: ['plugin'] })}
      />

      {/* 已装插件待授权弹窗 */}
      <PluginPermissionDialog
        open={Boolean(grantTarget)}
        onOpenChange={open => {
          if (!open) setGrantTarget(null)
        }}
        grantPlugin={grantTarget}
        onCompleted={() => void queryClient.invalidateQueries({ queryKey: ['plugin'] })}
      />

      {/* 回滚上一版本二次确认 */}
      <ConfirmDialog
        open={Boolean(rollbackTarget)}
        onOpenChange={open => {
          if (!open) setRollbackTarget(null)
        }}
        title="回滚至上一版本"
        description={
          rollbackTarget
            ? `确认将插件「${rollbackTarget.name}」回滚至备份版本${rollbackTarget.backup_versions[0] ? ` v${rollbackTarget.backup_versions[0]}` : ''}？回滚后宿主将重启该插件进程。`
            : undefined
        }
        confirmText="确认回滚"
        tone="primary"
        loading={rollbackMut.isPending}
        onConfirm={() => {
          if (rollbackTarget) {
            rollbackMut.mutate(rollbackTarget)
          }
        }}
      />

      {/* 重置状态二次确认：后端会停止进程、清空配置与存储数据后重启 */}
      <DangerConfirmDialog
        open={Boolean(resetTarget)}
        onOpenChange={open => {
          if (!open) setResetTarget(null)
        }}
        title="重置插件状态？"
        description={
          resetTarget ? `确认重置「${resetTarget.name || resetTarget.id}」？此操作不可撤销。` : undefined
        }
        impacts={['停止当前运行中的插件子进程', '清空该插件的全部配置与 KV 存储数据', '使用默认初始状态重新启动插件']}
        confirmText="重置插件状态"
        loading={resetMut.isPending}
        onConfirm={() => {
          if (resetTarget) {
            resetMut.mutate(resetTarget.id)
          }
        }}
      />

      {/* 卸载确认弹窗（含工作流引用检查与可选清除数据） */}
      <PluginUninstallDialog
        plugin={uninstallTarget}
        open={Boolean(uninstallTarget)}
        onOpenChange={open => {
          if (!open) setUninstallTarget(null)
        }}
        onUninstalled={() => void queryClient.invalidateQueries({ queryKey: ['plugin'] })}
      />
    </div>
  )
}
