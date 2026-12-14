import React, { useMemo, useRef, useState } from 'react'
import {
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Check,
  Film,
  Filter,
  Gift,
  Monitor,
  Server,
  SlidersHorizontal,
  Sparkles,
  Subtitles,
  Tv,
  Users,
  X,
} from 'lucide-react'
import {
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Popover,
  PopoverContent,
  PopoverTrigger,
  cn,
} from '@/design-system'
import {
  TORRENT_FILTER_DIMENSIONS,
  TORRENT_FILTER_TITLES,
  TORRENT_SORT_TITLES,
  type TorrentFilterDimension,
  type TorrentFilterForm,
  type TorrentSortField,
  type TorrentSortOrder,
} from './torrentFilter'

export interface TorrentFilterBarProps {
  totalCount: number
  filterForm: TorrentFilterForm
  filterOptions: TorrentFilterForm
  sortField: TorrentSortField
  sortOrder: TorrentSortOrder
  onSortFieldChange: (field: TorrentSortField) => void
  onSortOrderChange: (order: TorrentSortOrder) => void
  onToggleFilterValue: (dim: TorrentFilterDimension, value: string) => void
  onSelectAllDimension: (dim: TorrentFilterDimension) => void
  onClearDimension: (dim: TorrentFilterDimension) => void
  onClearAllFilters: () => void
}

const DIMENSION_ICONS: Record<TorrentFilterDimension, React.ComponentType<{ className?: string }>> = {
  site: Server,
  season: Tv,
  freeState: Gift,
  videoCode: Film,
  edition: Sparkles,
  resolution: Monitor,
  releaseGroup: Users,
  subtitle: Subtitles,
}

const SORT_FIELDS: TorrentSortField[] = ['default', 'site', 'size', 'seeder', 'publishTime']

/**
 * 1:1 复刻旧版 MoviePilot-Neo `TorrentFilterBar.vue`：
 * - `.mp-well` 无实线框单行工具条：左侧主色资源计数胶囊 + 5 维排序下拉 + 竖发丝线；
 * - 右侧横向滚轮可滚 8 维级联筛选胶囊按钮（有选项才展示，点击弹多选 Popover + 全选/清空），末置「全部筛选」弹窗；
 * - 有激活筛选时底部展开已选条件汇总条 + 红字「清除筛选」。
 */
export function TorrentFilterBar({
  totalCount,
  filterForm,
  filterOptions,
  sortField,
  sortOrder,
  onSortFieldChange,
  onSortOrderChange,
  onToggleFilterValue,
  onSelectAllDimension,
  onClearDimension,
  onClearAllFilters,
}: TorrentFilterBarProps) {
  const railRef = useRef<HTMLDivElement | null>(null)
  const [allFiltersOpen, setAllFiltersOpen] = useState(false)

  const visibleDimensions = useMemo(
    () => TORRENT_FILTER_DIMENSIONS.filter(dim => (filterOptions[dim]?.length || 0) > 0 || (filterForm[dim]?.length || 0) > 0),
    [filterOptions, filterForm],
  )

  const selectedTags = useMemo(() => {
    const out: Array<{ dim: TorrentFilterDimension; label: string; value: string }> = []
    for (const dim of TORRENT_FILTER_DIMENSIONS) {
      for (const value of filterForm[dim] || []) {
        out.push({ dim, label: TORRENT_FILTER_TITLES[dim], value })
      }
    }
    return out
  }, [filterForm])

  const handleRailWheel = (e: React.WheelEvent<HTMLDivElement>) => {
    const el = railRef.current
    if (!el || el.scrollWidth <= el.clientWidth) return
    if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
      e.preventDefault()
      el.scrollLeft += e.deltaY
    }
  }

  const freeOptions = useMemo(
    () => (filterOptions.freeState || []).filter(v => /free/i.test(v)),
    [filterOptions.freeState],
  )
  const freeQuickActive =
    freeOptions.length > 0 && freeOptions.every(v => (filterForm.freeState || []).includes(v))

  const toggleQuickFree = () => {
    if (freeOptions.length === 0) return
    if (freeQuickActive) {
      for (const opt of freeOptions) {
        if ((filterForm.freeState || []).includes(opt)) onToggleFilterValue('freeState', opt)
      }
    } else {
      for (const opt of freeOptions) {
        if (!(filterForm.freeState || []).includes(opt)) onToggleFilterValue('freeState', opt)
      }
    }
  }

  return (
    <div className="mp-well px-3 py-2 space-y-2">
      {/* 单行主工具条：排序 + 一键 Free 快筛 + 横向级联维度（去掉与页头重复的资源计数） */}
      <div className="flex flex-wrap sm:flex-nowrap items-center gap-2 min-w-0">
        {/* 左侧固定：排序下拉 + 一键仅 Free 快筛 */}
        <div className="flex items-center gap-1.5 shrink-0">
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button
                type="button"
                className="mp-tile mp-touch-target h-[28px] px-2.5 rounded-[7px] inline-flex items-center gap-1.5 text-xs font-medium text-[var(--fg-primary)] cursor-pointer whitespace-nowrap"
              >
                <ArrowUpDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                <span>{TORRENT_SORT_TITLES[sortField]}</span>
                {sortOrder === 'asc' ? (
                  <ArrowUp className="h-3 w-3 text-[var(--accent-text)]" />
                ) : (
                  <ArrowDown className="h-3 w-3 text-[var(--accent-text)]" />
                )}
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="min-w-[172px]">
              <div className="px-2.5 py-1 text-[11px] font-medium text-[var(--fg-muted)]">排序方式</div>
              {SORT_FIELDS.map(field => {
                const active = field === sortField
                return (
                  <DropdownMenuItem
                    key={field}
                    onSelect={() => onSortFieldChange(field)}
                    className="justify-between"
                  >
                    <span>{TORRENT_SORT_TITLES[field]}</span>
                    {active && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                  </DropdownMenuItem>
                )
              })}
              <DropdownMenuSeparator />
              <div className="px-2 py-1 grid grid-cols-2 gap-1">
                <button
                  type="button"
                  onClick={() => onSortOrderChange('desc')}
                  className={cn(
                    'mp-tile mp-touch-target h-7 rounded-md text-xs inline-flex items-center justify-center gap-1 cursor-pointer',
                    sortOrder === 'desc' && 'is-selected text-[var(--accent-text)] font-medium',
                  )}
                >
                  <ArrowDown className="h-3 w-3" />
                  降序
                </button>
                <button
                  type="button"
                  onClick={() => onSortOrderChange('asc')}
                  className={cn(
                    'mp-tile mp-touch-target h-7 rounded-md text-xs inline-flex items-center justify-center gap-1 cursor-pointer',
                    sortOrder === 'asc' && 'is-selected text-[var(--accent-text)] font-medium',
                  )}
                >
                  <ArrowUp className="h-3 w-3" />
                  升序
                </button>
              </div>
            </DropdownMenuContent>
          </DropdownMenu>

          {freeOptions.length > 0 && (
            <button
              type="button"
              onClick={toggleQuickFree}
              className={cn(
                'mp-touch-target h-[28px] px-2.5 rounded-[7px] text-xs font-medium border transition-colors cursor-pointer whitespace-nowrap',
                freeQuickActive
                  ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] border-[var(--status-ok)]/35'
                  : 'mp-tile border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
              )}
            >
              仅 Free
            </button>
          )}

          {visibleDimensions.length > 0 && (
            <span aria-hidden="true" className="hidden sm:block h-[18px] w-px bg-[var(--border-subtle)] mx-0.5" />
          )}
        </div>

        {/* 右侧横向可滚 8 维级联筛选胶囊条（带右侧渐隐提示 + 固定「全部筛选」按钮不随滚动藏匿） */}
        {visibleDimensions.length > 0 && (
          <div className="flex items-center gap-1.5 min-w-0 flex-1 w-full sm:w-auto">
            <div className="relative min-w-0 flex-1">
              <div
                ref={railRef}
                onWheel={handleRailWheel}
                className="flex items-center gap-1.5 overflow-x-auto mp-no-scrollbar min-w-0 py-0.5 pr-6"
              >
                {visibleDimensions.map(dim => {
                  const Icon = DIMENSION_ICONS[dim]
                  const options = filterOptions[dim] || []
                  const selected = filterForm[dim] || []
                  const hasSelection = selected.length > 0

                  return (
                    <Popover key={dim}>
                      <PopoverTrigger asChild>
                        <button
                          type="button"
                          className={cn(
                            'mp-tile mp-touch-target h-[28px] px-2.5 rounded-[7px] inline-flex items-center gap-1.5 text-xs whitespace-nowrap shrink-0 cursor-pointer',
                            hasSelection
                              ? 'is-selected text-[var(--accent-text)] font-medium'
                              : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          <Icon className="h-3.5 w-3.5 shrink-0" />
                          <span>{TORRENT_FILTER_TITLES[dim]}</span>
                          {hasSelection && (
                            <span className="h-[17px] min-w-[17px] px-1 rounded-[5px] bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[11px] font-semibold inline-flex items-center justify-center tabular-nums">
                              {selected.length}
                            </span>
                          )}
                        </button>
                      </PopoverTrigger>
                      <PopoverContent align="start" className="w-[min(320px,88vw)] p-3 space-y-2.5">
                        <div className="flex items-center justify-between gap-2 pb-1.5 border-b border-[var(--border-subtle)]">
                          <span className="text-xs font-semibold text-[var(--fg-primary)] inline-flex items-center gap-1.5">
                            <Icon className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                            {TORRENT_FILTER_TITLES[dim]}
                            <span className="text-[11px] font-normal text-[var(--fg-muted)] tabular-nums">
                              ({options.length})
                            </span>
                          </span>
                          <div className="flex items-center gap-1">
                            <Button size="xs" variant="ghost" onClick={() => onSelectAllDimension(dim)}>
                              全选
                            </Button>
                            <Button
                              size="xs"
                              variant="ghost"
                              disabled={!hasSelection}
                              onClick={() => onClearDimension(dim)}
                            >
                              清除
                            </Button>
                          </div>
                        </div>
                        <div className="flex flex-wrap gap-1.5 max-h-56 overflow-y-auto">
                          {options.map(opt => {
                            const active = selected.includes(opt)
                            return (
                              <button
                                key={opt}
                                type="button"
                                onClick={() => onToggleFilterValue(dim, opt)}
                                className={cn(
                                  'mp-tile mp-touch-target h-7 px-2.5 rounded-[6px] text-xs inline-flex items-center gap-1 cursor-pointer tabular-nums',
                                  active && 'is-selected text-[var(--accent-text)] font-medium',
                                )}
                              >
                                <Check
                                  className={cn(
                                    'h-3 w-3 shrink-0 transition-opacity',
                                    active ? 'opacity-100' : 'opacity-25',
                                  )}
                                />
                                <span className={cn(dim === 'site' && 'mp-privacy')}>{opt}</span>
                              </button>
                            )
                          })}
                        </div>
                      </PopoverContent>
                    </Popover>
                  )
                })}
              </div>
              <div
                aria-hidden="true"
                className="pointer-events-none absolute right-0 top-0 bottom-0 w-7 bg-gradient-to-l from-[var(--well-bg,var(--surface-recessed))] to-transparent"
              />
            </div>

            {/* 固定右侧「全部筛选」按钮（移动端不随横向滚动藏匿） */}
            <button
              type="button"
              onClick={() => setAllFiltersOpen(true)}
              className="mp-tile mp-touch-target h-[28px] px-2.5 rounded-[7px] inline-flex items-center gap-1.5 text-xs text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] whitespace-nowrap shrink-0 cursor-pointer"
            >
              <SlidersHorizontal className="h-3.5 w-3.5 shrink-0" />
              <span>全部筛选</span>
            </button>
          </div>
        )}
      </div>

      {/* 已选条件汇总行 */}
      {selectedTags.length > 0 && (
        <div className="pt-2 border-t border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5 min-w-0">
            <span className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-muted)] mr-0.5">
              <Filter className="h-3 w-3" />
              已选条件
            </span>
            {selectedTags.map(tag => (
              <button
                key={`${tag.dim}:${tag.value}`}
                type="button"
                onClick={() => onToggleFilterValue(tag.dim, tag.value)}
                className="mp-touch-target inline-flex items-center gap-1 h-[22px] px-2 rounded-[6px] bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] font-medium hover:opacity-85 transition-opacity cursor-pointer"
              >
                <span className="opacity-75">{tag.label}:</span>
                <span className={cn(tag.dim === 'site' && 'mp-privacy')}>{tag.value}</span>
                <X className="h-3 w-3 ml-0.5" />
              </button>
            ))}
          </div>
          <Button
            type="button"
            variant="ghost"
            size="xs"
            onClick={onClearAllFilters}
            className="mp-touch-target text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] shrink-0"
          >
            清除筛选
          </Button>
        </div>
      )}

      {/* 统一「全部筛选」弹窗 */}
      <Dialog open={allFiltersOpen} onOpenChange={setAllFiltersOpen}>
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>全部筛选条件</DialogTitle>
          </DialogHeader>
          <DialogBody className="space-y-4">
            {visibleDimensions.map(dim => {
              const Icon = DIMENSION_ICONS[dim]
              const options = filterOptions[dim] || []
              const selected = filterForm[dim] || []
              return (
                <div key={dim} className="space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-semibold text-[var(--fg-primary)] inline-flex items-center gap-1.5">
                      <Icon className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                      {TORRENT_FILTER_TITLES[dim]}
                    </span>
                    <div className="flex items-center gap-1">
                      <Button size="xs" variant="ghost" onClick={() => onSelectAllDimension(dim)}>
                        全选
                      </Button>
                      <Button
                        size="xs"
                        variant="ghost"
                        disabled={selected.length === 0}
                        onClick={() => onClearDimension(dim)}
                      >
                        清除
                      </Button>
                    </div>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {options.map(opt => {
                      const active = selected.includes(opt)
                      return (
                        <button
                          key={opt}
                          type="button"
                          onClick={() => onToggleFilterValue(dim, opt)}
                          className={cn(
                            'mp-tile mp-touch-target h-7 px-2.5 rounded-[6px] text-xs inline-flex items-center gap-1 cursor-pointer tabular-nums',
                            active && 'is-selected text-[var(--accent-text)] font-medium',
                          )}
                        >
                          <Check
                            className={cn(
                              'h-3 w-3 shrink-0 transition-opacity',
                              active ? 'opacity-100' : 'opacity-25',
                            )}
                          />
                          <span className={cn(dim === 'site' && 'mp-privacy')}>{opt}</span>
                        </button>
                      )
                    })}
                  </div>
                </div>
              )
            })}
          </DialogBody>
          <DialogFooter className="justify-between">
            <Button
              variant="secondary"
              size="sm"
              disabled={selectedTags.length === 0}
              onClick={onClearAllFilters}
            >
              清除全部筛选
            </Button>
            <Button variant="primary" size="sm" onClick={() => setAllFiltersOpen(false)}>
              完成 ({totalCount} 资源)
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
