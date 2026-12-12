import { ChevronDown, Wrench } from 'lucide-react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  cn,
} from '@/design-system'
import { SHORTCUT_TOOLS, type ShortcutTool } from './shortcutTools'

/**
 * 顶栏「工具」下拉：轻量化触发按钮，与重型 ShortcutModalsHost 拆包隔离，避免未打开弹窗时进入首屏主包。
 */
export function ShortcutToolsMenu({
  onRunTool,
  className,
}: {
  onRunTool: (tool: ShortcutTool) => void
  className?: string
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label="工具菜单"
          className={cn(
            'h-[34px] pl-2.5 pr-2 rounded-[8px] items-center gap-1.5 text-[13px] font-medium text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] data-[state=open]:bg-[var(--tile-hover-bg)] data-[state=open]:text-[var(--fg-primary)] transition-colors cursor-pointer',
            className ?? 'inline-flex',
          )}
        >
          <Wrench className="h-4 w-4" />
          <span>工具</span>
          <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-[min(320px,calc(100vw-24px))] p-1.5">
        {SHORTCUT_TOOLS.map(tool => {
          const Icon = tool.icon
          return (
            <DropdownMenuItem key={tool.id} onSelect={() => onRunTool(tool)} className="items-start gap-2.5 py-2">
              <span className="mt-px h-7 w-7 rounded-[7px] bg-[var(--accent-soft)] text-[var(--accent-primary)] flex items-center justify-center shrink-0">
                <Icon className="h-3.5 w-3.5" />
              </span>
              <span className="min-w-0">
                <span className="block text-[13px] font-medium text-[var(--fg-primary)]">{tool.label}</span>
                <span className="block mt-0.5 text-[11.5px] leading-4 text-[var(--fg-muted)]">{tool.desc}</span>
              </span>
            </DropdownMenuItem>
          )
        })}
        <div className="mt-1 px-2.5 pt-2 pb-1 border-t border-[var(--border-subtle)] text-[11.5px] text-[var(--fg-muted)]">
          按 ⌘K 输入工具名也可直达
        </div>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
