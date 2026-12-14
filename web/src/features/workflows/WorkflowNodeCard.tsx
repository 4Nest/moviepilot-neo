import { useMemo, useState } from 'react'
import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import {
  Bell,
  BookmarkPlus,
  CheckCircle2,
  Download,
  DownloadCloud,
  Filter,
  FolderSearch,
  FolderSync,
  GripVertical,
  Plus,
  Puzzle,
  Radar,
  Radio,
  RotateCw,
  Rss,
  Search,
  ShieldCheck,
  SkipForward,
  SlidersHorizontal,
  StickyNote,
  Timer,
  Tv,
  Wand2,
  X,
  XCircle,
} from 'lucide-react'
import { Input, cn } from '@/design-system'
import {
  WORKFLOW_ACTION_CATALOG,
  WORKFLOW_CATEGORY_META,
  WORKFLOW_CATEGORY_ORDER,
  WORKFLOW_HANDLE_IN,
  WORKFLOW_HANDLE_OUT,
  findWorkflowActionCatalog,
  getWorkflowActionCategory,
  normalizeWorkflowActionType,
  readNodeRuntimePolicy,
  summarizeNodeParams,
  type WorkflowActionCatalogItem,
  type WorkflowNodeData,
} from './workflowAdapter'

export const WORKFLOW_DRAG_MIME = 'application/mp-workflow-action'

export function WorkflowActionIcon({
  actionType,
  className = 'h-3.5 w-3.5',
}: {
  actionType?: string
  className?: string
}) {
  const norm = normalizeWorkflowActionType(actionType)
  switch (norm) {
    case 'FetchMediasAction':
      return <Tv className={className} />
    case 'FetchRssAction':
      return <Rss className={className} />
    case 'FetchTorrentsAction':
      return <Radar className={className} />
    case 'FetchDownloadsAction':
      return <DownloadCloud className={className} />
    case 'ScanFileAction':
      return <FolderSearch className={className} />
    case 'FilterMediasAction':
      return <SlidersHorizontal className={className} />
    case 'FilterTorrentsAction':
      return <Filter className={className} />
    case 'AddDownloadAction':
      return <Download className={className} />
    case 'AddSubscribeAction':
      return <BookmarkPlus className={className} />
    case 'TransferFileAction':
      return <FolderSync className={className} />
    case 'ScrapeFileAction':
      return <Wand2 className={className} />
    case 'SendMessageAction':
      return <Bell className={className} />
    case 'SendEventAction':
      return <Radio className={className} />
    case 'InvokePluginAction':
      return <Puzzle className={className} />
    case 'NoteAction':
      return <StickyNote className={className} />
    default:
      if (norm.toLowerCase().startsWith('plugin.')) {
        return <Puzzle className={className} />
      }
      return <SlidersHorizontal className={className} />
  }
}

/**
 * n8n / Dify 风格高信息密度工作流画布节点组件：
 * - 固定标准左右 Handle ID（in / out），彻底解决存量异构 handle 导致的隐身连线；
 * - 左侧语义分类色条 + 分类图标徽章 + 标题 + 分类胶囊 + 实时核心参数摘要 + 策略与模拟推演状态。
 */
export function WorkflowActionNode({ data, selected }: NodeProps<Node<WorkflowNodeData>>) {
  const category = getWorkflowActionCategory(data.actionType)
  const catMeta = WORKFLOW_CATEGORY_META[category]
  const catalog = findWorkflowActionCatalog(data.actionType)
  const isNote = normalizeWorkflowActionType(data.actionType) === 'NoteAction'
  const summary = useMemo(() => summarizeNodeParams(data.actionType, data.params), [data.actionType, data.params])
  const policy = useMemo(() => readNodeRuntimePolicy(data.__meta), [data.__meta])

  const hasNonDefaultPolicy = policy.fail_policy === 'continue' || policy.max_attempts > 0 || policy.timeout > 0

  const accentBarColor =
    data.simState === 'success'
      ? 'var(--status-ok)'
      : data.simState === 'failed'
        ? 'var(--status-err)'
        : data.simState === 'skipped'
          ? 'var(--status-warn)'
          : catMeta.barStyle

  const borderClass =
    data.simState === 'success'
      ? 'border-[var(--status-ok)]/75'
      : data.simState === 'failed'
        ? 'border-[var(--status-err)]/85'
        : data.simState === 'skipped'
          ? 'border-[var(--status-warn)]/70'
          : selected
            ? 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/30'
            : 'border-[var(--border-strong)] hover:border-[var(--fg-muted)]'

  const chipToneClass = (tone?: 'default' | 'info' | 'violet' | 'ok' | 'warn') => {
    switch (tone) {
      case 'info':
        return 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
      case 'violet':
        return 'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]'
      case 'ok':
        return 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
      case 'warn':
        return 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
      default:
        return 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]'
    }
  }

  return (
    <div
      className={cn(
        'group relative w-[256px] rounded-xl bg-[var(--bg-surface)] border text-left transition-all duration-150 select-none',
        isNote && 'bg-[var(--bg-elevated)]',
        borderClass,
      )}
      style={{ boxShadow: selected ? 'var(--card-hover-shadow)' : 'var(--card-shadow)' }}
    >
      {/* 左侧语义分类/状态色条 */}
      <div
        className="absolute left-0 top-2.5 bottom-2.5 w-[3.5px] rounded-r-full transition-colors"
        style={{ backgroundColor: accentBarColor }}
      />

      {/* 左侧输入连接端口（固定规范 id="in"；通过伪元素扩大触控热区提升移动端/指针拖拽命中率） */}
      <Handle
        id={WORKFLOW_HANDLE_IN}
        type="target"
        position={Position.Left}
        className="!-left-[6px] !h-3 !w-3 !rounded-full !border-2 !border-[var(--bg-surface)] !bg-[var(--fg-muted)] group-hover:!bg-[var(--accent-primary)] hover:!ring-4 hover:!ring-[var(--accent-primary)]/25 !transition-all before:content-[''] before:absolute before:-inset-3 before:rounded-full"
      />

      <div className="pl-3.5 pr-3 py-2.5 space-y-2">
        {/* 头部：图标徽章 + 标题 + 动作分类胶囊 + 模拟状态图标 */}
        <div className="flex items-start gap-2.5 min-w-0">
          <div
            className={cn(
              'h-7 w-7 rounded-lg inline-flex items-center justify-center shrink-0 mt-0.5',
              catMeta.badgeClass,
            )}
          >
            <WorkflowActionIcon actionType={data.actionType} className="h-3.5 w-3.5" />
          </div>

          <div className="min-w-0 flex-1">
            <div className="flex items-center justify-between gap-1.5">
              <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate leading-tight">
                {data.label || catalog?.name || data.actionType}
              </span>

              {data.simState === 'success' ? (
                <CheckCircle2 className="h-3.5 w-3.5 text-[var(--status-ok)] shrink-0" />
              ) : data.simState === 'failed' ? (
                <XCircle className="h-3.5 w-3.5 text-[var(--status-err)] shrink-0" />
              ) : data.simState === 'skipped' ? (
                <SkipForward className="h-3.5 w-3.5 text-[var(--status-warn)] shrink-0" />
              ) : null}
            </div>

            <div className="mt-1 flex items-center gap-1.5 min-w-0">
              <span
                className={cn(
                  'px-1.5 py-[1px] rounded text-[11px] font-medium leading-tight shrink-0',
                  catMeta.badgeClass,
                )}
              >
                {catMeta.shortLabel}
              </span>
              <span className={cn('text-[11px] text-[var(--fg-muted)] truncate', !catalog && 'font-mono')}>
                {catalog ? catalog.name : data.actionType}
              </span>
            </div>
          </div>
        </div>

        {/* 中部：实时核心参数摘要预览 */}
        {isNote ? (
          <div className="rounded-lg bg-[var(--surface-recessed)] px-2.5 py-1.5 text-[11px] text-[var(--fg-secondary)] leading-4 line-clamp-2">
            {summary.noteText || <span className="text-[var(--fg-muted)] italic">点击填写流程备注说明…</span>}
          </div>
        ) : summary.chips.length > 0 ? (
          <div className="flex flex-wrap gap-1 pt-0.5">
            {summary.chips.map((chip, idx) => (
              <span
                key={`${chip.label}-${idx}`}
                className={cn(
                  'max-w-full px-1.5 py-[2px] rounded-md text-[11px] leading-4 truncate font-medium',
                  chipToneClass(chip.tone),
                )}
                title={chip.label}
              >
                {chip.label}
              </span>
            ))}
          </div>
        ) : (
          <div className="rounded-md bg-[var(--surface-recessed)] px-2 py-1 text-[11px] text-[var(--fg-muted)]">
            使用默认配置 · 点击编辑参数
          </div>
        )}

        {/* 底部运行策略微标（仅在启用非默认策略时展示，保持极简低噪） */}
        {hasNonDefaultPolicy && (
          <div className="flex flex-wrap items-center gap-1.5 pt-1 border-t border-[var(--mp-hairline)] text-[11px] text-[var(--fg-muted)]">
            {policy.fail_policy === 'continue' && (
              <span className="inline-flex items-center gap-0.5 text-[var(--status-warn)]">
                <ShieldCheck className="h-3 w-3" />
                忽略失败继续
              </span>
            )}
            {policy.max_attempts > 0 && (
              <span className="inline-flex items-center gap-0.5 tabular-nums">
                <RotateCw className="h-2.5 w-2.5" />
                重试 {policy.max_attempts}×
              </span>
            )}
            {policy.timeout > 0 && (
              <span className="inline-flex items-center gap-0.5 tabular-nums">
                <Timer className="h-2.5 w-2.5" />
                {policy.timeout}s
              </span>
            )}
          </div>
        )}

        {/* 模拟推演结果提示条 */}
        {data.simMessage && (
          <div
            className={cn(
              'rounded-lg px-2 py-1.5 text-[11px] leading-4 line-clamp-2',
              data.simState === 'success'
                ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                : data.simState === 'failed'
                  ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                  : data.simState === 'skipped'
                    ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                    : 'bg-[var(--surface-recessed)] text-[var(--fg-secondary)]',
            )}
            title={data.simMessage}
          >
            {data.simMessage}
          </div>
        )}
      </div>

      {/* 右侧输出连接端口（固定规范 id="out"；通过伪元素扩大触控热区提升移动端/指针拖拽命中率） */}
      <Handle
        id={WORKFLOW_HANDLE_OUT}
        type="source"
        position={Position.Right}
        className="!-right-[6px] !h-3 !w-3 !rounded-full !border-2 !border-[var(--bg-surface)] !bg-[var(--fg-muted)] group-hover:!bg-[var(--accent-primary)] hover:!ring-4 hover:!ring-[var(--accent-primary)]/25 !transition-all before:content-[''] before:absolute before:-inset-3 before:rounded-full"
      />
    </div>
  )
}

export interface WorkflowNodePaletteProps {
  onAddNode: (actionType: string) => void
  onClose?: () => void
}

/**
 * n8n / Dify 风格左栏分类节点库面板：
 * 支持实时搜索、4 大语义分组浏览、单击快速添加、HTML5 拖拽精准投放至画布鼠标位置。
 */
export function WorkflowNodePalette({ onAddNode, onClose }: WorkflowNodePaletteProps) {
  const [query, setQuery] = useState('')

  const grouped = useMemo(() => {
    const q = query.trim().toLowerCase()
    const filtered = q
      ? WORKFLOW_ACTION_CATALOG.filter(item =>
          `${item.name} ${item.type} ${item.description}`.toLowerCase().includes(q),
        )
      : WORKFLOW_ACTION_CATALOG

    return WORKFLOW_CATEGORY_ORDER.map(cat => ({
      category: cat,
      meta: WORKFLOW_CATEGORY_META[cat],
      items: filtered.filter(item => item.category === cat),
    })).filter(g => g.items.length > 0)
  }, [query])

  const handleDragStart = (e: React.DragEvent, item: WorkflowActionCatalogItem) => {
    e.dataTransfer.setData(WORKFLOW_DRAG_MIME, item.type)
    e.dataTransfer.setData('text/plain', item.type)
    e.dataTransfer.effectAllowed = 'copy'
  }

  return (
    <aside className="w-[228px] shrink-0 bg-[var(--bg-sidebar)] border-r border-[var(--mp-hairline)] flex flex-col min-h-0 overflow-hidden max-lg:absolute max-lg:inset-y-0 max-lg:left-0 max-lg:z-[var(--z-drawer)] max-lg:[box-shadow:var(--overlay-shadow)]">
      {/* 面板顶栏 + 搜索框 */}
      <div className="p-2.5 border-b border-[var(--mp-hairline)] space-y-2 shrink-0">
        <div className="flex items-center justify-between px-0.5">
          <span className="text-xs font-semibold text-[var(--fg-primary)] tracking-tight">节点库</span>
          <div className="flex items-center gap-1.5">
            <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">{WORKFLOW_ACTION_CATALOG.length}</span>
            {onClose && (
              <button
                type="button"
                onClick={onClose}
                title="收起节点库"
                aria-label="收起节点库"
                className="mp-touch-target h-10 w-10 sm:h-5 sm:w-5 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            )}
          </div>
        </div>
        <div className="relative">
          <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
          <Input
            value={query}
            onChange={e => setQuery(e.target.value)}
            placeholder="搜索节点..."
            aria-label="搜索节点"
            className="pl-7.5 pr-6 h-10 sm:h-7.5 text-xs"
          />
          {query && (
            <button
              type="button"
              onClick={() => setQuery('')}
              title="清空节点搜索"
              aria-label="清空节点搜索"
              className="absolute right-1.5 top-1/2 -translate-y-1/2 h-10 w-10 sm:h-4 sm:w-4 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
            >
              <X className="h-3 w-3" />
            </button>
          )}
        </div>
      </div>

      {/* 分类节点列表 */}
      <div className="flex-1 overflow-y-auto p-2 space-y-3.5">
        {grouped.length === 0 ? (
          <div className="py-8 text-center text-xs text-[var(--fg-muted)]">未找到匹配节点</div>
        ) : (
          grouped.map(group => (
            <div key={group.category} className="space-y-1">
              <div className="px-1.5 flex items-center justify-between">
                <span className="inline-flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-[var(--fg-muted)]">
                  <span className={cn('h-1.5 w-1.5 rounded-full', group.meta.dotClass)} />
                  {group.meta.label}
                </span>
                <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">{group.items.length}</span>
              </div>

              <div className="space-y-1">
                {group.items.map(item => (
                  <button
                    key={item.type}
                    type="button"
                    draggable
                    onDragStart={e => handleDragStart(e, item)}
                    onClick={() => onAddNode(item.type)}
                    title={`${item.name}：${item.description}（单击添加或拖入画布）`}
                    className="group w-full flex items-start gap-2 px-2 py-1.5 rounded-lg text-left bg-transparent hover:bg-[var(--tile-hover-bg)] border border-transparent hover:border-[var(--border-hairline)] transition-all cursor-pointer active:cursor-grabbing focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:outline-offset-1"
                  >
                    <div
                      className={cn(
                        'h-6 w-6 rounded-md inline-flex items-center justify-center shrink-0 mt-0.5',
                        group.meta.badgeClass,
                      )}
                    >
                      <WorkflowActionIcon actionType={item.type} className="h-3.5 w-3.5" />
                    </div>
                    <div className="min-w-0 flex-1">
                      <div className="text-[12px] font-medium text-[var(--fg-primary)] truncate leading-tight">
                        {item.name}
                      </div>
                      <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate leading-tight">
                        {item.description}
                      </div>
                    </div>
                    <span className="inline-flex items-center gap-0.5 shrink-0 mt-1 text-[var(--fg-muted)] opacity-65 group-hover:opacity-100 group-focus-visible:opacity-100 transition-opacity">
                      <Plus className="h-3.5 w-3.5" />
                      <GripVertical className="hidden sm:block h-3.5 w-3.5 opacity-60" />
                    </span>
                  </button>
                ))}
              </div>
            </div>
          ))
        )}
      </div>

      {/* 底部极简提示 */}
      <div className="px-3 py-2 border-t border-[var(--mp-hairline)] text-[11px] text-[var(--fg-muted)] shrink-0">
        单击添加或拖拽至画布
      </div>
    </aside>
  )
}
