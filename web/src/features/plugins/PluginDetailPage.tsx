import { useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  History,
  MoreHorizontal,
  Play,
  RefreshCw,
  RotateCcw,
  RotateCw,
  ScrollText,
  ShieldAlert,
  Terminal,
  Trash2,
} from 'lucide-react'
import {
  Button,
  ConfirmDialog,
  DangerConfirmDialog,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  InlineNote,
  QueryErrorState,
  Skeleton,
  StatusDot,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import { getInstalledPlugin, isPluginPendingGrant, rollbackPlugin } from '@/api/plugins'
import { DeclarativeRenderer, type DeclarativeSchema } from '@/plugin-runtime/DeclarativeRenderer'
import { EsmPluginMount } from '@/plugin-runtime/EsmPluginMount'
import { useUIStore } from '@/stores/uiStore'
import { PluginPermissionDialog } from './PluginPermissionDialog'
import { PluginTrustBadge } from './PluginTrustBadge'
import { PluginUninstallDialog } from './PluginUninstallDialog'

export default function PluginDetailPage() {
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const pluginId = decodeURIComponent(id)

  const [grantDialogOpen, setGrantDialogOpen] = useState(false)
  const [rollbackOpen, setRollbackOpen] = useState(false)
  const [resetOpen, setResetOpen] = useState(false)
  const [uninstallOpen, setUninstallOpen] = useState(false)

  const metaQ = useQuery({
    queryKey: ['plugin', 'detail', pluginId],
    queryFn: () => getInstalledPlugin(pluginId),
    enabled: Boolean(pluginId),
  })

  const pageSchemaQ = useQuery({
    queryKey: ['plugin', 'page', pluginId],
    queryFn: () => api.get<DeclarativeSchema | { data?: DeclarativeSchema }>(`plugin/page/${encodeURIComponent(pluginId)}`),
    enabled: Boolean(pluginId),
    retry: false,
  })

  const reloadMut = useMutation({
    mutationFn: async () => {
      const res = await api.get(`plugin/reload/${encodeURIComponent(pluginId)}`)
      return assertApiSuccess(res, '热重载插件失败，请查看插件日志后重试')
    },
    onSuccess: () => {
      toast.success('插件已热重载')
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '热重载插件失败，请查看插件日志后重试'),
  })

  const toggleMut = useMutation({
    mutationFn: async (running: boolean) => {
      const res = await api
        .post(`plugin/${encodeURIComponent(pluginId)}/${running ? 'stop' : 'start'}`)
        .catch(() => api.put(`plugin/${encodeURIComponent(pluginId)}`, { state: !running }))
      return assertApiSuccess(res, running ? '停用插件失败，请稍后重试' : '启用插件失败，请查看插件日志后重试')
    },
    onSuccess: (_, running) => {
      toast.success(running ? '插件已停用' : '插件已启用')
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: (err, running) =>
      toast.error(
        err instanceof Error
          ? err.message
          : running
            ? '停用插件失败，请稍后重试'
            : '启用插件失败，请查看插件日志后重试',
      ),
  })

  const rollbackMut = useMutation({
    mutationFn: () => rollbackPlugin(pluginId, plugin?.backup_versions[0]),
    onSuccess: () => {
      toast.success('已回滚至上一版本')
      setRollbackOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '回滚失败'),
  })

  const resetMut = useMutation({
    mutationFn: async () => {
      const res = await api.post(`plugin/${encodeURIComponent(pluginId)}/reset`)
      return assertApiSuccess(res, '重置插件状态失败，请稍后重试')
    },
    onSuccess: () => {
      toast.success(`已重置 ${plugin?.name || pluginId}`)
      setResetOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重置插件状态失败，请稍后重试'),
  })

  const plugin = metaQ.data
  const rawSchema = pageSchemaQ.data
  const schema: DeclarativeSchema | null =
    rawSchema && ('tabs' in rawSchema || 'kpis' in rawSchema || 'schema_version' in rawSchema)
      ? rawSchema
      : rawSchema && 'data' in rawSchema && rawSchema.data
        ? rawSchema.data
        : null

  // 宿主已按磁盘 os.Stat 校验过资产存在性（plugin.esm_entry 为空表示无本地构建产物），避免回退读取 schema 硬编码路径造成 404
  const rawEsmEntry = plugin ? plugin.esm_entry || undefined : schema?.esm_entry
  const rawEsmCss = schema?.esm_css || plugin?.esm_css
  const rawIframeEntry = schema?.iframe_entry || plugin?.iframe_entry
  const mountProtocol = schema?.mount_protocol || plugin?.mount_protocol
  const renderMode = schema?.render_mode || plugin?.render_mode || 'hybrid'
  const hasCustomUiEntry = Boolean(rawEsmEntry || rawIframeEntry)
  const useCustomMount = hasCustomUiEntry && renderMode !== 'json_schema' && renderMode !== 'declarative'

  const title = schema?.title || plugin?.name || pluginId
  const isActive = Boolean(plugin?.enabled || plugin?.running)
  const pendingGrant = Boolean(plugin && isPluginPendingGrant(plugin))

  return (
    <div className="space-y-4">
      {/* 极简轻盈单行页头 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5 min-w-0">
          <Button
            size="icon"
            variant="secondary"
            onClick={() => navigate('/plugins')}
            title="返回插件"
            aria-label="返回插件列表"
          >
            <ArrowLeft className="h-4 w-4" />
          </Button>
          <div className="min-w-0">
            <div className="flex items-center gap-2 min-w-0 flex-wrap">
              <StatusDot
                status={
                  plugin?.missing_binaries.length || plugin?.health === 'circuit_open'
                    ? 'err'
                    : pendingGrant || plugin?.health === 'degraded'
                      ? 'warn'
                      : isActive
                        ? 'ok'
                        : 'idle'
                }
              />
              <h1 className="text-[18px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] truncate">
                {title}
              </h1>
              {plugin?.version && (
                <span className="text-xs tabular-nums text-[var(--fg-muted)] shrink-0">
                  v{plugin.version}
                </span>
              )}
              {plugin && <PluginTrustBadge level={plugin.trust_level} author={plugin.publisher || plugin.author} />}
            </div>
          </div>
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {plugin && (
            <label className="inline-flex items-center gap-2 h-8 px-2.5 rounded-lg bg-[var(--tile-bg)] text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
              <span>{isActive ? '已启用' : '已停用'}</span>
              <Switch
                aria-label={`切换 ${title} 状态`}
                checked={isActive}
                disabled={toggleMut.isPending}
                onCheckedChange={() => toggleMut.mutate(isActive)}
              />
            </label>
          )}

          <Button size="sm" variant="ghost" onClick={() => openLogModal({ scope: `plugin:${pluginId}` })}>
            <ScrollText className="h-3.5 w-3.5" />
            日志
          </Button>

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="icon" variant="secondary" title="更多操作" aria-label="更多插件操作">
                <MoreHorizontal className="h-4 w-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {plugin && (
                <DropdownMenuItem onSelect={() => setGrantDialogOpen(true)}>
                  <ShieldAlert className="h-3.5 w-3.5" />
                  {pendingGrant ? '待授权：审批权限' : '已授权限审计'}
                </DropdownMenuItem>
              )}
              <DropdownMenuItem
                disabled={reloadMut.isPending}
                onSelect={() => reloadMut.mutate()}
              >
                <RotateCw className={cn('h-3.5 w-3.5', reloadMut.isPending && 'animate-spin')} />
                热重载插件
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => {
                  void metaQ.refetch()
                  void pageSchemaQ.refetch()
                }}
              >
                <RefreshCw className={cn('h-3.5 w-3.5', (metaQ.isFetching || pageSchemaQ.isFetching) && 'animate-spin')} />
                刷新界面
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                disabled={!plugin || (!plugin.can_rollback && plugin.backup_versions.length === 0)}
                onSelect={() => setRollbackOpen(true)}
              >
                <History className="h-3.5 w-3.5" />
                回滚上一版本
              </DropdownMenuItem>
              <DropdownMenuItem disabled={!plugin} onSelect={() => setResetOpen(true)}>
                <RotateCcw className="h-3.5 w-3.5" />
                重置状态
              </DropdownMenuItem>
              <DropdownMenuItem danger disabled={!plugin} onSelect={() => setUninstallOpen(true)}>
                <Trash2 className="h-3.5 w-3.5" />
                卸载插件
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>

      {/* 熔断 / 降级 / 待授权 / 依赖缺失诊断横幅 */}
      {plugin && (plugin.health === 'circuit_open' || plugin.health === 'degraded') && (
        <InlineNote
          tone={plugin.health === 'circuit_open' ? 'err' : 'warn'}
          icon={<AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />}
        >
          <div className="flex flex-wrap items-start justify-between gap-3 w-full">
            <div className="min-w-0 flex-1 space-y-1">
              <div className="flex items-center gap-2 flex-wrap">
                <span className="font-semibold">
                  {plugin.health === 'circuit_open'
                    ? '插件已熔断，宿主已暂停自动拉起以保护系统稳定性'
                    : '插件当前处于降级状态，部分功能可能受限'}
                </span>
                {typeof plugin.consecutive_crashes === 'number' && plugin.consecutive_crashes > 0 && (
                  <span className="px-1.5 py-0.5 rounded bg-[var(--tile-bg)] font-mono text-[11px] tabular-nums">
                    连续崩溃 {plugin.consecutive_crashes} 次
                  </span>
                )}
              </div>
              {plugin.last_error && (
                <p className="text-xs font-mono opacity-90 break-all">{plugin.last_error}</p>
              )}
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button
                size="xs"
                variant="primary"
                loading={reloadMut.isPending}
                onClick={() => reloadMut.mutate()}
              >
                <RotateCw className="h-3 w-3" />
                热重载恢复
              </Button>
              <Button
                size="xs"
                variant="secondary"
                onClick={() => openLogModal({ scope: `plugin:${pluginId}` })}
              >
                <ScrollText className="h-3 w-3" />
                查看插件日志
              </Button>
            </div>
          </div>
        </InlineNote>
      )}

      {pendingGrant && plugin && (
        <InlineNote tone="warn" icon={<ShieldAlert className="h-4 w-4 shrink-0 mt-0.5" />}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>
              当前插件有 {plugin.pending_permissions.length || plugin.permissions.length} 项权限待授权，未授权能力调用将被宿主拒绝（403）。
            </span>
            <Button size="xs" variant="primary" onClick={() => setGrantDialogOpen(true)}>
              立即授权
            </Button>
          </div>
        </InlineNote>
      )}

      {plugin && plugin.missing_binaries.length > 0 && (
        <InlineNote tone="err" icon={<Terminal className="h-4 w-4 shrink-0 mt-0.5" />}>
          宿主机缺少该插件声明的外部二进制依赖：
          <span className="font-mono font-semibold ml-1">{plugin.missing_binaries.join(', ')}</span>
          ，请在运行环境安装后重载插件。
        </InlineNote>
      )}

      {/* 纯净插件内容画布 */}
      <div className="w-full min-w-0">
        {metaQ.isLoading ? (
          <Skeleton className="h-64 w-full rounded-xl" />
        ) : metaQ.isError ? (
          <QueryErrorState
            title="加载插件详情失败"
            error={metaQ.error}
            onRetry={() => {
              void metaQ.refetch()
              void pageSchemaQ.refetch()
            }}
            retrying={metaQ.isFetching}
          />
        ) : useCustomMount ? (
          <EsmPluginMount
            pluginId={pluginId}
            esmUrl={rawEsmEntry}
            esmCss={rawEsmCss}
            iframeUrl={rawIframeEntry}
            trustLevel={plugin?.trust_level}
            mountProtocol={mountProtocol}
            assetsVersion={plugin?.assets_version || plugin?.version}
            fallback={
              schema ? (
                <DeclarativeRenderer pluginId={pluginId} schema={schema} onRefresh={() => void pageSchemaQ.refetch()} />
              ) : undefined
            }
          />
        ) : schema ? (
          <DeclarativeRenderer pluginId={pluginId} schema={schema} onRefresh={() => void pageSchemaQ.refetch()} />
        ) : (
          <div className="mp-card">
            {plugin && !isActive ? (
              <EmptyState
                title="插件已停用"
                description="启用插件后即可初始化并加载其专属管理面板与功能"
                action={
                  <Button
                    size="sm"
                    variant="primary"
                    loading={toggleMut.isPending}
                    onClick={() => toggleMut.mutate(false)}
                  >
                    <Play className="h-3.5 w-3.5" />
                    启用插件
                  </Button>
                }
              />
            ) : (
              <EmptyState
                title="暂无可用界面"
                description="请确认插件已完成初始化，或尝试刷新界面"
                action={
                  <Button
                    size="sm"
                    variant="secondary"
                    loading={metaQ.isFetching || pageSchemaQ.isFetching}
                    onClick={() => {
                      void metaQ.refetch()
                      void pageSchemaQ.refetch()
                    }}
                  >
                    <RefreshCw className="h-3.5 w-3.5" />
                    刷新界面
                  </Button>
                }
              />
            )}
          </div>
        )}
      </div>

      <PluginPermissionDialog
        open={grantDialogOpen}
        onOpenChange={setGrantDialogOpen}
        grantPlugin={plugin || null}
        onCompleted={() => void queryClient.invalidateQueries({ queryKey: ['plugin'] })}
      />

      <ConfirmDialog
        open={rollbackOpen}
        onOpenChange={setRollbackOpen}
        title="回滚至上一版本"
        description={
          plugin
            ? `确认将插件「${plugin.name}」回滚至上一版本${plugin.backup_versions[0] ? ` (v${plugin.backup_versions[0]})` : ''}？`
            : undefined
        }
        confirmText="确认回滚"
        tone="primary"
        loading={rollbackMut.isPending}
        onConfirm={() => rollbackMut.mutate()}
      />

      <DangerConfirmDialog
        open={resetOpen}
        onOpenChange={setResetOpen}
        title="重置插件状态？"
        description={
          plugin ? `确认重置「${plugin.name || plugin.id}」？此操作不可撤销。` : undefined
        }
        impacts={['停止当前运行中的插件子进程', '清空该插件的全部配置与 KV 存储数据', '使用默认初始状态重新启动插件']}
        confirmText="重置插件状态"
        loading={resetMut.isPending}
        onConfirm={() => resetMut.mutate()}
      />

      <PluginUninstallDialog
        plugin={plugin || null}
        open={uninstallOpen}
        onOpenChange={setUninstallOpen}
        onUninstalled={() => {
          void queryClient.invalidateQueries({ queryKey: ['plugin'] })
          navigate('/plugins')
        }}
      />
    </div>
  )
}
