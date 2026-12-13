import { useMemo, useState } from 'react'
import { ChevronDown, Pin, RotateCcw, Wrench } from 'lucide-react'
import { Popover, PopoverContent, PopoverTrigger, Tooltip, TooltipContent, TooltipTrigger, cn } from '@/design-system'
import { DEFAULT_PINNED_SHORTCUT_TOOLS, useUIStore } from '@/stores/uiStore'
import { SHORTCUT_TOOLS, type ShortcutTool } from './shortcutTools'

/**
 * 顶栏可自定义快捷工具栏：
 * - 已固定（Pin）的工具直接外显在顶栏右侧，一键直达（默认固定「名称识别」「自定义词表」「规则测试」）；
 * - 紧邻的「工具」下拉收纳全部 8 项工具，每行右侧提供图钉按钮可随时自定义外显项。
 */
export function ShortcutToolsMenu({
  onRunTool,
  className,
}: {
  onRunTool: (tool: ShortcutTool) => void
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const pinnedIds = useUIStore(s => s.pinnedShortcutTools)
  const togglePin = useUIStore(s => s.togglePinnedShortcutTool)
  const resetPins = useUIStore(s => s.resetPinnedShortcutTools)

  const pinnedSet = useMemo(() => new Set(pinnedIds), [pinnedIds])
  const pinnedTools = useMemo(
    () => SHORTCUT_TOOLS.filter(t => pinnedSet.has(t.id)),
    [pinnedSet],
  )
  const isDefaultPins = useMemo(() => {
    if (pinnedIds.length !== DEFAULT_PINNED_SHORTCUT_TOOLS.length) return false
    return DEFAULT_PINNED_SHORTCUT_TOOLS.every(id => pinnedSet.has(id))
  }, [pinnedIds, pinnedSet])

  return (
    <div className={cn('items-center gap-0.5', className ?? 'inline-flex')}>
      {/* 已固定的外显快捷工具图标按钮（桌面端全部展示；移动端展示前 2 项如「名称识别」直达，避免顶栏拥挤） */}
      {pinnedTools.length > 0 && (
        <div className="inline-flex items-center gap-0.5 mr-0.5">
          {pinnedTools.map((tool, idx) => {
            const Icon = tool.icon
            const hideOnMobile = idx >= 2
            return (
              <Tooltip key={tool.id}>
                <TooltipTrigger asChild>
                  <button
                    type="button"
                    onClick={() => onRunTool(tool)}
                    title={tool.label}
                    aria-label={`打开${tool.label}`}
                    className={cn(
                      'h-9 w-9 sm:h-[34px] sm:w-[34px] rounded-[8px] items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer',
                      hideOnMobile ? 'hidden md:inline-flex' : 'inline-flex',
                    )}
                  >
                    <Icon className="h-[17px] w-[17px]" />
                  </button>
                </TooltipTrigger>
                <TooltipContent side="bottom">{tool.label}</TooltipContent>
              </Tooltip>
            )
          })}
        </div>
      )}

      {/* 「工具」全量下拉与自定义固定面板 */}
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <button
            type="button"
            aria-label="工具菜单"
            title="全部快捷工具与自定义顶栏"
            className={cn(
              'h-9 w-9 sm:h-[34px] sm:w-auto rounded-[8px] inline-flex items-center justify-center gap-1 text-[13px] font-medium text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] data-[state=open]:bg-[var(--tile-hover-bg)] data-[state=open]:text-[var(--fg-primary)] transition-colors cursor-pointer',
              pinnedTools.length > 0 ? 'sm:px-2' : 'sm:pl-2.5 sm:pr-2',
            )}
          >
            <Wrench className="h-[16px] w-[16px]" />
            <span className={pinnedTools.length > 0 ? 'hidden xl:inline' : 'hidden sm:inline'}>工具</span>
            <ChevronDown className="hidden sm:inline h-3.5 w-3.5 text-[var(--fg-muted)]" />
          </button>
        </PopoverTrigger>
        <PopoverContent align="end" className="w-[min(336px,calc(100vw-24px))] p-1.5">
          <div className="flex items-center justify-between gap-2 px-2.5 pt-1.5 pb-2 border-b border-[var(--border-subtle)]">
            <span className="text-[11.5px] font-medium text-[var(--fg-muted)]">
              快捷工具 · 点击图钉固定到顶栏
            </span>
            {!isDefaultPins && (
              <button
                type="button"
                onClick={resetPins}
                className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
              >
                <RotateCcw className="h-3 w-3" />
                <span>默认</span>
              </button>
            )}
          </div>

          <div className="py-1 space-y-0.5">
            {SHORTCUT_TOOLS.map(tool => {
              const Icon = tool.icon
              const pinned = pinnedSet.has(tool.id)
              return (
                <div
                  key={tool.id}
                  className="flex items-center gap-1 rounded-[8px] hover:bg-[var(--tile-hover-bg)] transition-colors pr-1"
                >
                  <button
                    type="button"
                    onClick={() => {
                      setOpen(false)
                      onRunTool(tool)
                    }}
                    className="flex-1 min-w-0 flex items-start gap-2.5 px-2 py-2 text-left cursor-pointer"
                  >
                    <span className="mt-px h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] text-[var(--accent-text)] flex items-center justify-center shrink-0">
                      <Icon className="h-3.5 w-3.5" />
                    </span>
                    <span className="min-w-0">
                      <span className="block text-[13px] font-medium text-[var(--fg-primary)] leading-snug">
                        {tool.label}
                      </span>
                      <span className="block mt-0.5 text-[11.5px] leading-4 text-[var(--fg-muted)] truncate">
                        {tool.desc}
                      </span>
                    </span>
                  </button>
                  <button
                    type="button"
                    onClick={e => {
                      e.stopPropagation()
                      togglePin(tool.id)
                    }}
                    aria-label={pinned ? `取消固定${tool.label}` : `固定${tool.label}到顶栏`}
                    aria-pressed={pinned}
                    title={pinned ? '已固定到顶栏（点击取消）' : '固定到顶栏'}
                    className={cn(
                      'h-7 w-7 rounded-[6px] inline-flex items-center justify-center shrink-0 transition-colors cursor-pointer',
                      pinned
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                        : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--bg-elevated)]',
                    )}
                  >
                    <Pin className={cn('h-3.5 w-3.5', pinned && 'fill-current')} />
                  </button>
                </div>
              )
            })}
          </div>

          <div className="mt-0.5 px-2.5 pt-2 pb-1 border-t border-[var(--border-subtle)] text-[11.5px] text-[var(--fg-muted)]">
            按 ⌘K 输入工具名也可直达
          </div>
        </PopoverContent>
      </Popover>
    </div>
  )
}
