import { useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, MoreHorizontal, RefreshCw, RotateCw, ScrollText } from 'lucide-react'
import {
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  EmptyState,
  Skeleton,
  StatusDot,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { PluginInfo } from '@/lib/api/types'
import { DeclarativeRenderer, type DeclarativeSchema } from '@/plugin-runtime/DeclarativeRenderer'
import { EsmPluginMount } from '@/plugin-runtime/EsmPluginMount'
import { resolvePluginEsmUrl } from '@/plugin-runtime/resolvePluginUrl'
import { useUIStore } from '@/stores/uiStore'

export default function PluginDetailPage() {
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const pluginId = decodeURIComponent(id)

  const metaQ = useQuery({
    queryKey: ['plugin', 'detail', pluginId],
    queryFn: () => api.get<PluginInfo>(`plugin/${encodeURIComponent(pluginId)}`),
    enabled: Boolean(pluginId),
  })

  const pageSchemaQ = useQuery({
    queryKey: ['plugin', 'page', pluginId],
    queryFn: () => api.get<DeclarativeSchema | { data?: DeclarativeSchema }>(`plugin/page/${encodeURIComponent(pluginId)}`),
    enabled: Boolean(pluginId),
    retry: false,
  })

  const reloadMut = useMutation({
    mutationFn: () => api.get(`plugin/reload/${encodeURIComponent(pluginId)}`),
    onSuccess: () => {
      toast.success('插件已热重载')
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重载失败'),
  })

  const toggleMut = useMutation({
    mutationFn: (running: boolean) =>
      api.post(`plugin/${encodeURIComponent(pluginId)}/${running ? 'stop' : 'start'}`).catch(() =>
        api.put(`plugin/${encodeURIComponent(pluginId)}`, { state: !running }),
      ),
    onSuccess: (_, running) => {
      toast.success(running ? '插件已停用' : '插件已启用')
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '切换失败'),
  })

  const plugin = metaQ.data
  const rawSchema = pageSchemaQ.data
  const schema: DeclarativeSchema | null =
    rawSchema && ('tabs' in rawSchema || 'kpis' in rawSchema || 'schema_version' in rawSchema)
      ? rawSchema
      : rawSchema && 'data' in rawSchema && rawSchema.data
        ? rawSchema.data
        : null

  const esmUrl = resolvePluginEsmUrl(pluginId, schema?.esm_entry || plugin?.esm_url)
  const renderMode = schema?.render_mode || plugin?.render_mode || 'hybrid'
  const useEsm = Boolean(esmUrl) && renderMode !== 'json_schema' && renderMode !== 'declarative'
  const title = schema?.title || plugin?.plugin_name || pluginId

  return (
    <div className="space-y-4">
      {/* 极简轻盈单行页头 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5 min-w-0">
          <Button size="icon" variant="secondary" onClick={() => navigate('/plugins')} title="返回插件">
            <ArrowLeft className="h-4 w-4" />
          </Button>
          <div className="min-w-0">
            <div className="flex items-center gap-2 min-w-0">
              <StatusDot
                status={
                  plugin?.health === 'circuit_open'
                    ? 'err'
                    : plugin?.health === 'degraded'
                      ? 'warn'
                      : plugin?.state
                        ? 'ok'
                        : 'idle'
                }
              />
              <h1 className="text-[18px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] truncate">
                {title}
              </h1>
              {plugin?.plugin_version && (
                <span className="text-xs font-mono tabular-nums text-[var(--fg-muted)] shrink-0">
                  v{plugin.plugin_version}
                </span>
              )}
            </div>
          </div>
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {plugin && (
            <label className="inline-flex items-center gap-2 h-8 px-2.5 rounded-lg bg-[var(--tile-bg)] text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
              <span>{plugin.state ? '已启用' : '已停用'}</span>
              <Switch
                aria-label={`切换 ${title} 状态`}
                checked={Boolean(plugin.state)}
                disabled={toggleMut.isPending}
                onCheckedChange={() => toggleMut.mutate(Boolean(plugin.state))}
              />
            </label>
          )}

          <Button size="sm" variant="ghost" onClick={() => openLogModal({ scope: `plugin:${pluginId}` })}>
            <ScrollText className="h-3.5 w-3.5" />
            日志
          </Button>

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="icon" variant="secondary" title="更多操作">
                <MoreHorizontal className="h-4 w-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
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
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>

      {/* 纯净插件内容画布 */}
      <div className="w-full min-w-0">
        {metaQ.isLoading ? (
          <Skeleton className="h-64 w-full rounded-xl" />
        ) : useEsm && esmUrl ? (
          <EsmPluginMount
            pluginId={pluginId}
            esmUrl={esmUrl}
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
            <EmptyState title="暂无可用界面" description="请确认插件已启用并完成初始化" />
          </div>
        )}
      </div>
    </div>
  )
}
