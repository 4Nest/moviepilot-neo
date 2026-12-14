import React, { useId, useState } from 'react'
import {
  ArrowRight,
  Clock,
  FolderCog,
  Plus,
  Radar,
  Rss,
  Sparkles,
  TrendingUp,
  Zap,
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
  Input,
  Label,
  cn,
} from '@/design-system'
import type { BackendAction, BackendFlow } from './workflowAdapter'

export interface WorkflowPresetTemplate {
  id: string
  name: string
  badge: string
  description: string
  trigger_type: 'timer' | 'event' | 'manual'
  timer?: string
  event_type?: string
  icon: React.ReactNode
  actions: BackendAction[]
  flows: BackendFlow[]
}

function makeEdge(source: string, target: string, condition?: string): BackendFlow {
  return {
    id: `edge_${source}_${target}`,
    source,
    target,
    animated: true,
    ...(condition ? { condition, label: condition } : {}),
  }
}

export const BUILTIN_WORKFLOW_TEMPLATES: WorkflowPresetTemplate[] = [
  {
    id: 'rss-auto-chase',
    name: 'RSS 自动追剧洗版',
    badge: '高频推荐',
    description: '每 30 分钟增量拉取 RSS 源，经 L1-L3 过滤规则筛选缺失集数后自动添加下载并推送通知。',
    trigger_type: 'timer',
    timer: '*/30 * * * *',
    icon: <Rss className="h-4 w-4" />,
    actions: [
      {
        id: 'act_fetch_rss',
        type: 'FetchRssAction',
        name: '获取 RSS 资源',
        position: { x: 60, y: 120 },
        fail_policy: 'abort',
        data: { url: '', proxy: false, timeout: 15, match_media: true, only_new: true },
      },
      {
        id: 'act_filter_torrents',
        type: 'FilterTorrentsAction',
        name: 'L1-L3 过滤资源',
        position: { x: 360, y: 120 },
        fail_policy: 'abort',
        data: { rule_groups: [], include: '', exclude: '', max_age_hours: null },
      },
      {
        id: 'act_add_download',
        type: 'AddDownloadAction',
        name: '添加下载',
        position: { x: 660, y: 120 },
        fail_policy: 'continue',
        data: { downloader: '', save_path: '', labels: 'rss-workflow', only_lack: true, max_downloads: 5 },
      },
      {
        id: 'act_send_message',
        type: 'SendMessageAction',
        name: '发送消息',
        position: { x: 960, y: 120 },
        fail_policy: 'continue',
        data: { client: [], userid: '' },
      },
    ],
    flows: [
      makeEdge('act_fetch_rss', 'act_filter_torrents'),
      makeEdge('act_filter_torrents', 'act_add_download', 'torrents.count > 0'),
      makeEdge('act_add_download', 'act_send_message'),
    ],
  },
  {
    id: 'site-group-chase',
    name: '站点官组定时追新',
    badge: '定向追组',
    description: '每 2 小时按官组/压制组关键字定向巡检站点新种，跳过历史存量并限制单次下载上限防爆仓。',
    trigger_type: 'timer',
    timer: '0 */2 * * *',
    icon: <Radar className="h-4 w-4" />,
    actions: [
      {
        id: 'act_fetch_site',
        type: 'FetchTorrentsAction',
        name: '搜索站点资源',
        position: { x: 60, y: 120 },
        fail_policy: 'abort',
        data: { search_type: 'keyword', name: '', type: '电视剧', sites: [], match_media: true, only_new: true },
      },
      {
        id: 'act_filter_group',
        type: 'FilterTorrentsAction',
        name: 'L1-L3 过滤资源',
        position: { x: 380, y: 120 },
        fail_policy: 'abort',
        data: { rule_groups: [], max_age_hours: 72 },
      },
      {
        id: 'act_add_dl',
        type: 'AddDownloadAction',
        name: '添加下载',
        position: { x: 700, y: 120 },
        fail_policy: 'continue',
        data: { downloader: '', save_path: '', only_lack: true, max_downloads: 5 },
      },
    ],
    flows: [
      makeEdge('act_fetch_site', 'act_filter_group'),
      makeEdge('act_filter_group', 'act_add_dl', 'torrents.count > 0'),
    ],
  },
  {
    id: 'daily-ranking-subscribe',
    name: '每日热门榜单自动入库',
    badge: '榜单追新',
    description: '每日中午拉取 TMDB 流行趋势与豆瓣热门榜，筛选高分作品自动加入订阅并发送汇总通知。',
    trigger_type: 'timer',
    timer: '0 12 * * *',
    icon: <TrendingUp className="h-4 w-4" />,
    actions: [
      {
        id: 'act_fetch_medias',
        type: 'FetchMediasAction',
        name: '获取媒体数据',
        position: { x: 60, y: 120 },
        fail_policy: 'abort',
        data: { source_type: 'ranking', sources: ['recommend/tmdb_trending', 'recommend/douban_movie_hot'] },
      },
      {
        id: 'act_filter_medias',
        type: 'FilterMediasAction',
        name: '过滤媒体数据',
        position: { x: 360, y: 120 },
        fail_policy: 'abort',
        data: { type: '', vote: 7.5, year: '' },
      },
      {
        id: 'act_add_subscribe',
        type: 'AddSubscribeAction',
        name: '添加订阅',
        position: { x: 660, y: 120 },
        fail_policy: 'continue',
        data: { filter_groups: [] },
      },
      {
        id: 'act_notify_sub',
        type: 'SendMessageAction',
        name: '发送消息',
        position: { x: 960, y: 120 },
        fail_policy: 'continue',
        data: { client: [], userid: '' },
      },
    ],
    flows: [
      makeEdge('act_fetch_medias', 'act_filter_medias'),
      makeEdge('act_filter_medias', 'act_add_subscribe', 'medias.count > 0'),
      makeEdge('act_add_subscribe', 'act_notify_sub'),
    ],
  },
  {
    id: 'scheduled-dir-organize',
    name: '定时目录整理并通知',
    badge: '目录巡检',
    description: '每日凌晨扫描待整理目录，自动重命名入库、补齐 NFO/海报刮削并推送整理结果。',
    trigger_type: 'timer',
    timer: '0 3 * * *',
    icon: <FolderCog className="h-4 w-4" />,
    actions: [
      {
        id: 'act_scan',
        type: 'ScanFileAction',
        name: '扫描目录',
        position: { x: 60, y: 120 },
        fail_policy: 'abort',
        data: { storage: 'local', directory: '/downloads' },
      },
      {
        id: 'act_transfer',
        type: 'TransferFileAction',
        name: '整理文件',
        position: { x: 360, y: 120 },
        fail_policy: 'continue',
        data: { source: 'fileitems' },
      },
      {
        id: 'act_scrape',
        type: 'ScrapeFileAction',
        name: '刮削文件',
        position: { x: 660, y: 120 },
        fail_policy: 'continue',
        data: { storage: 'local' },
      },
      {
        id: 'act_msg',
        type: 'SendMessageAction',
        name: '发送消息',
        position: { x: 960, y: 120 },
        fail_policy: 'continue',
        data: { client: [], userid: '' },
      },
    ],
    flows: [
      makeEdge('act_scan', 'act_transfer', 'fileitems.count > 0'),
      makeEdge('act_transfer', 'act_scrape'),
      makeEdge('act_scrape', 'act_msg'),
    ],
  },
  {
    id: 'downloads-patrol-transfer',
    name: '下载完成定时巡检入库',
    badge: '下载联动',
    description: '每 20 分钟检查下载器已完成任务并自动整理至媒体库，仅在产生新文件时通知。',
    trigger_type: 'timer',
    timer: '*/20 * * * *',
    icon: <Clock className="h-4 w-4" />,
    actions: [
      {
        id: 'act_fetch_dl',
        type: 'FetchDownloadsAction',
        name: '获取下载任务',
        position: { x: 60, y: 120 },
        fail_policy: 'abort',
        data: { downloader: '', loop: false, loop_interval: 0 },
      },
      {
        id: 'act_transfer_dl',
        type: 'TransferFileAction',
        name: '整理文件',
        position: { x: 380, y: 120 },
        fail_policy: 'continue',
        data: { source: 'downloads' },
      },
      {
        id: 'act_notify_dl',
        type: 'SendMessageAction',
        name: '发送消息',
        position: { x: 700, y: 120 },
        fail_policy: 'continue',
        data: { client: [], userid: '' },
      },
    ],
    flows: [
      makeEdge('act_fetch_dl', 'act_transfer_dl'),
      makeEdge('act_transfer_dl', 'act_notify_dl', 'fileitems.count > 0'),
    ],
  },
  {
    id: 'event-plugin-hook',
    name: '入库完成联动插件通知',
    badge: '事件触发',
    description: '监听 transfer.complete 事件，即时触发指定外挂插件后处理动作并发送结果通知。',
    trigger_type: 'event',
    event_type: 'transfer.complete',
    icon: <Zap className="h-4 w-4" />,
    actions: [
      {
        id: 'act_plugin',
        type: 'InvokePluginAction',
        name: '调用插件',
        position: { x: 80, y: 120 },
        fail_policy: 'abort',
        data: { plugin_id: '', action_id: '', action_params: {} },
      },
      {
        id: 'act_msg',
        type: 'SendMessageAction',
        name: '发送消息',
        position: { x: 420, y: 120 },
        fail_policy: 'continue',
        data: { client: [], userid: '' },
      },
    ],
    flows: [makeEdge('act_plugin', 'act_msg')],
  },
]

export interface WorkflowTemplateDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  creating?: boolean
  onCreateFromTemplate: (payload: {
    name: string
    description: string
    trigger_type: string
    timer?: string
    event_type?: string
    actions: BackendAction[]
    flows: BackendFlow[]
  }) => void
}

export function WorkflowTemplateDialog({
  open,
  onOpenChange,
  creating,
  onCreateFromTemplate,
}: WorkflowTemplateDialogProps) {
  const idPrefix = useId()
  const [selectedId, setSelectedId] = useState<string>(BUILTIN_WORKFLOW_TEMPLATES[0].id)
  const [customName, setCustomName] = useState('')

  const selected = BUILTIN_WORKFLOW_TEMPLATES.find(t => t.id === selectedId) || BUILTIN_WORKFLOW_TEMPLATES[0]

  const handleCreate = () => {
    onCreateFromTemplate({
      name: customName.trim() || selected.name,
      description: selected.description,
      trigger_type: selected.trigger_type,
      timer: selected.timer,
      event_type: selected.event_type,
      actions: structuredClone(selected.actions),
      flows: structuredClone(selected.flows),
    })
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Sparkles className="h-4 w-4 text-[var(--accent-text)]" />
            从内置模板创建工作流
          </DialogTitle>
          <DialogDescription>选择一个高频自动化场景模板一键生成编排画布，创建后可继续微调节点参数。</DialogDescription>
        </DialogHeader>

        <DialogBody className="space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            {BUILTIN_WORKFLOW_TEMPLATES.map(tpl => {
              const active = tpl.id === selected.id
              return (
                <button
                  key={tpl.id}
                  type="button"
                  onClick={() => {
                    setSelectedId(tpl.id)
                    setCustomName('')
                  }}
                  className={cn(
                    'text-left rounded-xl p-3.5 border transition-all cursor-pointer space-y-2',
                    active
                      ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]'
                      : 'bg-[var(--surface-recessed)] border-[var(--border-hairline)] hover:bg-[var(--tile-hover-bg)] hover:border-[var(--border-strong)]',
                  )}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <span
                        className={cn(
                          'h-7 w-7 rounded-lg inline-flex items-center justify-center shrink-0',
                          active
                            ? 'bg-[var(--accent-primary)] text-white'
                            : 'bg-[var(--tile-bg)] text-[var(--accent-text)]',
                        )}
                      >
                        {tpl.icon}
                      </span>
                      <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate">
                        {tpl.name}
                      </span>
                    </div>
                    <Badge tone={active ? 'accent' : 'neutral'} className="shrink-0">
                      {tpl.badge}
                    </Badge>
                  </div>

                  <p className="text-xs text-[var(--fg-secondary)] leading-5 line-clamp-2">{tpl.description}</p>

                  <div className="flex items-center gap-1 flex-wrap pt-0.5">
                    {tpl.actions.map((act, idx) => (
                      <span key={act.id} className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-muted)]">
                        <span className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)] text-[var(--fg-secondary)]">
                          {act.name}
                        </span>
                        {idx < tpl.actions.length - 1 && <ArrowRight className="h-2.5 w-2.5 shrink-0" />}
                      </span>
                    ))}
                  </div>
                </button>
              )
            })}
          </div>

          <div className="mp-well p-3.5 grid grid-cols-1 sm:grid-cols-2 gap-3 items-end">
            <div>
              <Label htmlFor={`${idPrefix}-custom-name`}>自定义工作流名称（留空默认模板名）</Label>
              <Input
                id={`${idPrefix}-custom-name`}
                value={customName}
                onChange={e => setCustomName(e.target.value)}
                placeholder={selected.name}
              />
            </div>
            <div className="text-xs text-[var(--fg-muted)] space-y-1 pb-1">
              <div>
                触发方式：
                <span className="text-[var(--fg-primary)]">
                  {selected.trigger_type === 'timer' ? (
                    <>
                      定时 (<span className="font-mono">{selected.timer}</span>)
                    </>
                  ) : selected.trigger_type === 'event' ? (
                    <>
                      事件 (<span className="font-mono">{selected.event_type}</span>)
                    </>
                  ) : (
                    '手动'
                  )}
                </span>
              </div>
              <div>
                预置步骤：<span className="text-[var(--fg-primary)] tabular-nums">{selected.actions.length} 个动作节点</span>
              </div>
            </div>
          </div>
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button variant="primary" size="sm" loading={creating} onClick={handleCreate}>
            <Plus className="h-3.5 w-3.5" />
            立即创建并编辑
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
