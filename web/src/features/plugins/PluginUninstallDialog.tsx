import { useEffect, useState } from 'react'
import { Link, useInRouterContext } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { AlertTriangle, Copy, ExternalLink, RefreshCw, Trash2, Workflow } from 'lucide-react'
import {
  Button,
  Checkbox,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  InlineNote,
  Skeleton,
  toast,
} from '@/design-system'
import { copyTextToClipboard } from '@/lib/clipboard'
import {
  findPluginWorkflowReferences,
  uninstallPlugin,
  type InstalledPlugin,
} from '@/api/plugins'

export interface PluginUninstallDialogProps {
  plugin: InstalledPlugin | null
  open: boolean
  onOpenChange: (open: boolean) => void
  onUninstalled?: (pluginId: string) => void
}

export function PluginUninstallDialog({
  plugin,
  open,
  onOpenChange,
  onUninstalled,
}: PluginUninstallDialogProps) {
  const inRouter = useInRouterContext()
  const [purgeData, setPurgeData] = useState(false)

  useEffect(() => {
    if (!open) {
      setPurgeData(false)
    }
  }, [open])

  const refsQ = useQuery({
    queryKey: ['plugin', 'workflow-refs', plugin?.id],
    queryFn: () => findPluginWorkflowReferences(plugin!),
    enabled: open && Boolean(plugin),
    retry: false,
  })

  const handleCopyWorkflowId = async (workflowId: string | number) => {
    const ok = await copyTextToClipboard(String(workflowId))
    if (ok) toast.info(`已复制工作流 ID：${workflowId}`)
    else toast.error('复制失败，请手动复制')
  }

  const uninstallMut = useMutation({
    mutationFn: () => uninstallPlugin(plugin!.id, purgeData),
    onSuccess: () => {
      const id = plugin!.id
      toast.success(purgeData ? `已卸载插件 ${plugin!.name} 并清除数据` : `已卸载插件 ${plugin!.name}（已保留插件数据）`)
      onOpenChange(false)
      onUninstalled?.(id)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '卸载插件失败'),
  })

  const refs = refsQ.data || []

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-[var(--status-err)]">
            <Trash2 className="h-4 w-4 shrink-0" />
            <span>卸载插件</span>
          </DialogTitle>
          {plugin && (
            <DialogDescription>
              确认卸载 <span className="font-medium text-[var(--fg-secondary)]">{plugin.name}</span>（
              <span className="font-mono">{plugin.id}</span>
              {plugin.version ? ` v${plugin.version}` : ''}）？
            </DialogDescription>
          )}
        </DialogHeader>

        <DialogBody className="space-y-3.5">
          {refsQ.isLoading ? (
            <div className="space-y-1.5">
              <Skeleton className="h-14 w-full" />
              <p className="text-[11px] text-[var(--fg-muted)]">正在检查工作流引用，校验完成前暂不可卸载…</p>
            </div>
          ) : refsQ.isError ? (
            <InlineNote tone="warn" icon={<AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />}>
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="min-w-0 flex-1">
                  <p className="font-semibold">无法校验工作流引用，请谨慎操作</p>
                  <p className="mt-0.5 opacity-90">
                    {refsQ.error instanceof Error ? refsQ.error.message : '拉取工作流列表失败'}
                    。若仍有工作流节点调用该插件，卸载后执行可能会报错。
                  </p>
                </div>
                <Button
                  size="xs"
                  variant="secondary"
                  loading={refsQ.isFetching}
                  onClick={() => void refsQ.refetch()}
                  className="shrink-0"
                >
                  <RefreshCw className="h-3 w-3" />
                  重试校验
                </Button>
              </div>
            </InlineNote>
          ) : refs.length > 0 ? (
            <InlineNote tone="warn" icon={<Workflow className="h-4 w-4 shrink-0 mt-0.5" />}>
              <p className="font-semibold">检测到 {refs.length} 个工作流节点正在引用此插件</p>
              <p className="mt-0.5 opacity-90">卸载后这些工作流在执行或推演时会因插件缺失而报错：</p>
              <ul className="mt-1.5 space-y-1.5">
                {refs.map((ref, idx) => (
                  <li
                    key={`${ref.workflow_id}-${ref.node_id || idx}`}
                    className="flex flex-wrap items-center gap-1.5 text-xs leading-5"
                  >
                    {inRouter ? (
                      <Link
                        to="/workflows"
                        onClick={() => onOpenChange(false)}
                        className="font-medium underline underline-offset-2 hover:text-[var(--fg-primary)] inline-flex items-center gap-1"
                        title="前往工作流页面查看"
                      >
                        <span>{ref.workflow_name}</span>
                        <ExternalLink className="h-3 w-3 shrink-0 opacity-75" />
                      </Link>
                    ) : (
                      <span className="font-medium">{ref.workflow_name}</span>
                    )}
                    {ref.node_name ? <span className="opacity-85">· {ref.node_name}</span> : null}
                    <code className="px-1.5 py-0.5 rounded bg-[var(--tile-bg)] font-mono text-[11px] text-[var(--fg-secondary)]">
                      {ref.action_type}
                    </code>
                    <button
                      type="button"
                      title={`复制工作流 ID (${ref.workflow_id})`}
                      aria-label={`复制工作流 ${ref.workflow_name} 的 ID`}
                      onClick={() => void handleCopyWorkflowId(ref.workflow_id)}
                      className="mp-touch-target inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded bg-[var(--tile-bg)] text-[11px] font-mono text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors"
                    >
                      <Copy className="h-2.5 w-2.5" />
                      <span>#{ref.workflow_id}</span>
                    </button>
                  </li>
                ))}
              </ul>
            </InlineNote>
          ) : null}

          <label className="flex items-start gap-2.5 rounded-[10px] bg-[var(--surface-recessed)] p-3 cursor-pointer">
            <Checkbox
              aria-label="同时清除插件数据"
              checked={purgeData}
              onCheckedChange={val => setPurgeData(val === true)}
              className="mt-0.5"
            />
            <div className="min-w-0 space-y-0.5">
              <span className="block text-xs font-medium text-[var(--fg-primary)]">
                同时清除插件私有数据与配置
              </span>
              <span className="block text-[11px] text-[var(--fg-muted)] leading-relaxed">
                默认关闭（保留数据目录与配置，便于后续重装恢复）；勾选后将永久删除该插件的数据目录与授权快照。
              </span>
            </div>
          </label>

          {purgeData && (
            <InlineNote tone="err" icon={<AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />}>
              已勾选清除数据，卸载后插件配置与私有数据将无法恢复。
            </InlineNote>
          )}
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" size="sm" disabled={uninstallMut.isPending} onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            variant="danger"
            size="sm"
            disabled={refsQ.isLoading || !plugin}
            loading={uninstallMut.isPending}
            onClick={() => uninstallMut.mutate()}
          >
            {purgeData ? '卸载并清除数据' : '确认卸载'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
