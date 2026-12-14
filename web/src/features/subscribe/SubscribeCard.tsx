import React, { useEffect, useState } from 'react'
import * as DropdownMenuPrimitive from '@radix-ui/react-dropdown-menu'
import {
  Activity,
  Check,
  ChevronDown,
  ChevronUp,
  Clock,
  Download,
  Edit3,
  ExternalLink,
  FolderOpen,
  GripVertical,
  Layers,
  MoreHorizontal,
  MoreVertical,
  Pause,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  ScrollText,
  Search,
  Sparkles,
  Trash2,
  Zap,
} from 'lucide-react'
import {
  Drawer,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  StatusDot,
  cn,
  formatRelativeTime,
} from '@/design-system'
import type { SubscribeCalendarItem, SubscribeItem } from '@/lib/api/types'
import { formatEpisodeNumbersRange } from '@/lib/formatEpisodes'
import {
  extractUserNote,
  formatCountdownLabel,
  getInFlightEpisodes,
  getNextAirInfo,
  getSubscribeProgress,
  getSubscribeStateMeta,
  normalizeDecisionHistory,
} from './normalizeSubscribe'
import {
  formatSeasonBadge,
  getBestVersionProgressSegments,
  resolveSubscribeMediaRoute,
} from './subscribeHelpers'

export interface SubscribeCardProps {
  subscribe: SubscribeItem
  calendarItem?: SubscribeCalendarItem
  batchMode?: boolean
  selected?: boolean
  sortMode?: boolean
  canMoveUp?: boolean
  canMoveDown?: boolean
  onMoveUp?: (id: number) => void
  onMoveDown?: (id: number) => void
  isDragOver?: boolean
  isMobile?: boolean
  onSelectToggle?: (id: number) => void
  onOpenDecision: (sub: SubscribeItem) => void
  onEdit: (sub: SubscribeItem) => void
  onForceSearch: (sub: SubscribeItem) => void
  onForceReSearch?: (sub: SubscribeItem) => void
  onViewFiles?: (sub: SubscribeItem) => void
  onManageVersions?: (sub: SubscribeItem) => void
  onAddVersion?: (sub: SubscribeItem) => void
  onToggleState: (sub: SubscribeItem) => void
  onDelete: (sub: SubscribeItem) => void
  onRecomputeProgress?: (sub: SubscribeItem) => void
  onClearProgress?: (sub: SubscribeItem) => void
  onResetProgress?: (sub: SubscribeItem) => void
  onOpenMediaDetail: (route: string) => void
  onOpenLogs?: (traceId: string) => void
  onDragStart?: (e: React.DragEvent, id: number) => void
  onDragOver?: (e: React.DragEvent, id: number) => void
  onDrop?: (e: React.DragEvent, id: number) => void
  onDragEnd?: () => void
}

/**
 * 1:1 高保真复刻旧版 MoviePilot-Neo `SubscribeCard.vue`：
 * - 桌面端（>=600px）：横版剧照宽卡（min-h-[150px]、纵向暗角遮罩、左上洗版微标、42px 2:3 缩略海报、底部元数据行、贴边单段/双段洗版进度条）
 * - 移动端（<600px）：16:9 剧照紧凑竖卡 + surface 底栏 + 3px 语义色进度条
 * - 完整承接 Go 后端 5 态决策追踪、在途集数锁、播出倒计时；点击主体 1:1 复刻老 Neo 直达编辑订阅弹窗，底部按钮/菜单进入决策追踪抽屉。
 */
export function SubscribeCard({
  subscribe: sub,
  calendarItem,
  batchMode = false,
  selected = false,
  sortMode = false,
  canMoveUp = false,
  canMoveDown = false,
  onMoveUp,
  onMoveDown,
  isDragOver = false,
  isMobile = false,
  onSelectToggle,
  onOpenDecision,
  onEdit,
  onForceSearch,
  onForceReSearch,
  onViewFiles,
  onManageVersions,
  onAddVersion,
  onToggleState,
  onDelete,
  onRecomputeProgress,
  onClearProgress,
  onResetProgress,
  onOpenMediaDetail,
  onOpenLogs,
  onDragStart,
  onDragOver,
  onDrop,
  onDragEnd,
}: SubscribeCardProps) {
  const [bgLoaded, setBgLoaded] = useState(false)
  const [bgError, setBgError] = useState(false)
  const [posterError, setPosterError] = useState(false)
  const [mobileSheetOpen, setMobileSheetOpen] = useState(false)

  const bgSrc = !bgError ? sub.backdrop || sub.poster || '' : ''
  const posterSrc = !posterError ? sub.poster || '' : ''

  useEffect(() => {
    setBgLoaded(false)
    setBgError(false)
  }, [sub.backdrop, sub.poster])

  useEffect(() => {
    setPosterError(false)
  }, [sub.poster])

  const stateMeta = getSubscribeStateMeta(sub.state)
  const progress = getSubscribeProgress(sub)
  const safeTotal = Math.max(progress.total, progress.completed)
  const segments = getBestVersionProgressSegments(sub)
  const inFlight = getInFlightEpisodes(sub)
  const inFlightRange = formatEpisodeNumbersRange(inFlight)
  const airInfo = getNextAirInfo(sub, calendarItem)
  const countdownText = formatCountdownLabel(airInfo.countdownDays)
  const userNote = extractUserNote(sub)
  const seasonBadge = formatSeasonBadge(sub.season, sub.type)
  const history = normalizeDecisionHistory(sub.decision_summary)
  const roundsCount = history.rounds.length
  const latestRound = history.latest
  const traceId = sub.last_error_trace_id || latestRound?.trace_id
  const hasBestVersion = Boolean(sub.best_version)
  const isBestVersionFull = Boolean(sub.best_version_full)
  const bestVersionTooltip =
    sub.type === '电影'
      ? '洗版已开启'
      : isBestVersionFull
        ? '整季洗版已开启'
        : '分集洗版已开启'
  const filterGroups = Array.isArray(sub.filter_groups)
    ? sub.filter_groups.map(g => (typeof g === 'string' ? g.trim() : '')).filter(Boolean)
    : []
  const primaryFilterGroup = filterGroups[0] || ''
  const lastUpdateText = sub.last_update ? formatRelativeTime(sub.last_update) : ''

  // 多版本统计
  const enabledVersions = (sub.version_rules || []).filter(v => v && v.enabled !== false)
  const showMultiVersion = enabledVersions.length > 1
  const completedVersionCount = showMultiVersion
    ? enabledVersions.filter((vr, idx) => {
        const vid = vr.version_id || vr.id || `v-${idx}`
        const vp = sub.version_progress?.[vid]
        return Boolean(vp?.completed || (vp?.lack_episode !== undefined && vp.lack_episode === 0))
      }).length
    : 0

  const mediaDetailRoute = resolveSubscribeMediaRoute(sub)

  const handleCardClick = () => {
    if (sortMode) return
    if (batchMode) {
      onSelectToggle?.(sub.id)
      return
    }
    onEdit(sub)
  }

  // 兜底点击（确保测试环境直接触发标题文本 click 也能响应，且忽略所有可交互子元素及底层主按钮）
  const handleArticleClick = (e: React.MouseEvent<HTMLElement>) => {
    if (
      e.target instanceof HTMLElement &&
      e.target.closest('button, a, input, select, textarea, [role="menuitem"], [role="button"], [role="checkbox"], [role="switch"]')
    ) {
      return
    }
    handleCardClick()
  }

  const progressTooltip =
    sub.type !== '电影' && safeTotal > 0
      ? segments.isDualSegment
        ? `已下载 ${progress.completed} 集 · 已洗版 ${sub.completed_episode ?? 0} 集 · 共 ${safeTotal} 集（缺 ${progress.lack} 集）`
        : `已完成 ${progress.completed} / ${safeTotal} 集（缺 ${progress.lack} 集）`
      : undefined

  const progressAriaLabel =
    segments.isDualSegment
      ? `${sub.name} 下载进度 ${segments.downloadedPercent}%（已下载 ${progress.completed}/${safeTotal} 集），洗版进度 ${segments.washedPercent}%（已洗版 ${sub.completed_episode ?? 0}/${safeTotal} 集）`
      : safeTotal > 0
        ? `${sub.name} 订阅进度 ${segments.downloadedPercent}%（已完成 ${progress.completed}/${safeTotal} 集）`
        : `${sub.name} 订阅进度 ${segments.downloadedPercent}%`

  const focusRingClass =
    'focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent-primary)]'

  const menuGroupLabelClass =
    'px-2.5 pt-1.5 pb-1 text-[11px] font-medium text-[var(--fg-muted)] select-none'

  const renderDesktopActionMenu = () => (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label="更多操作"
          title="更多操作"
          onClick={e => e.stopPropagation()}
          className={cn(
            'pointer-events-auto inline-flex items-center justify-center rounded-[6px] h-[28px] w-[28px] text-[var(--sub-card-fg-secondary)] hover:bg-[var(--sub-card-btn-hover)] hover:text-[var(--sub-card-fg)] transition-colors cursor-pointer shrink-0',
            focusRingClass,
          )}
        >
          <MoreVertical className="h-4 w-4" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-48" onClick={e => e.stopPropagation()}>
        {/* 分组 1：搜索 */}
        <DropdownMenuPrimitive.Label className={menuGroupLabelClass}>搜索</DropdownMenuPrimitive.Label>
        <DropdownMenuItem onSelect={() => onForceSearch(sub)}>
          <Search className="h-3.5 w-3.5" />
          仅搜索缺集
        </DropdownMenuItem>
        {onForceReSearch && (
          <DropdownMenuItem onSelect={() => onForceReSearch(sub)}>
            <Zap className="h-3.5 w-3.5" />
            强制重新搜索
          </DropdownMenuItem>
        )}

        <DropdownMenuSeparator />

        {/* 分组 2：追踪与详情 */}
        <DropdownMenuPrimitive.Label className={menuGroupLabelClass}>追踪与详情</DropdownMenuPrimitive.Label>
        <DropdownMenuItem onSelect={() => onOpenDecision(sub)}>
          <Activity className="h-3.5 w-3.5" />
          决策追踪卡{roundsCount > 0 ? ` (${roundsCount})` : ''}
        </DropdownMenuItem>
        {onViewFiles && (
          <DropdownMenuItem onSelect={() => onViewFiles(sub)}>
            <FolderOpen className="h-3.5 w-3.5" />
            订阅文件
          </DropdownMenuItem>
        )}
        {onManageVersions && (
          <DropdownMenuItem onSelect={() => onManageVersions(sub)}>
            <Layers className="h-3.5 w-3.5" />
            多版本管理{enabledVersions.length > 0 ? ` (${enabledVersions.length})` : ''}
          </DropdownMenuItem>
        )}
        {onAddVersion && (
          <DropdownMenuItem onSelect={() => onAddVersion(sub)}>
            <Plus className="h-3.5 w-3.5" />
            新增版本
          </DropdownMenuItem>
        )}
        <DropdownMenuItem onSelect={() => onOpenMediaDetail(mediaDetailRoute)}>
          <ExternalLink className="h-3.5 w-3.5" />
          查看媒体详情
        </DropdownMenuItem>
        {traceId && onOpenLogs && (
          <DropdownMenuItem onSelect={() => onOpenLogs(traceId)}>
            <ScrollText className="h-3.5 w-3.5" />
            查看追踪日志
          </DropdownMenuItem>
        )}

        <DropdownMenuSeparator />

        {/* 分组 3：维护 */}
        <DropdownMenuPrimitive.Label className={menuGroupLabelClass}>维护</DropdownMenuPrimitive.Label>
        <DropdownMenuItem onSelect={() => onEdit(sub)}>
          <Edit3 className="h-3.5 w-3.5" />
          编辑订阅
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onToggleState(sub)}>
          {stateMeta.isPaused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
          {stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
        </DropdownMenuItem>
        {onRecomputeProgress && (
          <DropdownMenuItem onSelect={() => onRecomputeProgress(sub)}>
            <RefreshCw className="h-3.5 w-3.5" />
            重算进度
          </DropdownMenuItem>
        )}
        {(onClearProgress || onResetProgress) && (
          <DropdownMenuItem onSelect={() => (onClearProgress || onResetProgress)?.(sub)}>
            <RotateCcw className="h-3.5 w-3.5" />
            清空进度
          </DropdownMenuItem>
        )}

        <DropdownMenuSeparator />

        <DropdownMenuItem danger onSelect={() => onDelete(sub)}>
          <Trash2 className="h-3.5 w-3.5" />
          取消订阅
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )

  const runMobileSheetAction = (action: () => void) => {
    setMobileSheetOpen(false)
    action()
  }

  const mobileSheetBtnClass = cn(
    'w-full min-h-[44px] px-3 py-2.5 rounded-lg flex items-center gap-3 text-[14px] font-medium text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] active:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer text-left',
    focusRingClass,
  )

  const renderMobileActionSheet = () => (
    <Drawer
      open={mobileSheetOpen}
      onOpenChange={setMobileSheetOpen}
      side="bottom"
      title={seasonBadge ? `${sub.name} ${seasonBadge}` : sub.name}
      description={[
        stateMeta.label,
        sub.type !== '电影' && safeTotal > 0 ? `已完成 ${progress.completed}/${safeTotal} 集` : sub.year,
        inFlightRange.short ? `在途 ${inFlightRange.short}` : null,
      ]
        .filter(Boolean)
        .join(' · ')}
    >
      <div className="space-y-4">
        {/* 置顶高频操作 */}
        <div className="space-y-1">
          <div className="px-3 text-[11px] font-medium text-[var(--fg-muted)]">快捷操作</div>
          <button
            type="button"
            onClick={() => runMobileSheetAction(() => onOpenDecision(sub))}
            className={mobileSheetBtnClass}
          >
            <Activity className="h-4 w-4 text-[var(--tone-violet)] shrink-0" />
            <span className="flex-1">决策追踪卡{roundsCount > 0 ? ` (${roundsCount})` : ''}</span>
          </button>
          <button
            type="button"
            onClick={() => runMobileSheetAction(() => onForceSearch(sub))}
            className={mobileSheetBtnClass}
          >
            <Search className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
            <span className="flex-1">立即搜索（仅搜缺集）</span>
          </button>
          <button
            type="button"
            onClick={() => runMobileSheetAction(() => onEdit(sub))}
            className={mobileSheetBtnClass}
          >
            <Edit3 className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
            <span className="flex-1">编辑订阅</span>
          </button>
        </div>

        {/* 追踪与详情 */}
        <div className="space-y-1 pt-2 border-t border-[var(--border-subtle)]">
          <div className="px-3 text-[11px] font-medium text-[var(--fg-muted)]">追踪与详情</div>
          {onForceReSearch && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => onForceReSearch(sub))}
              className={mobileSheetBtnClass}
            >
              <Zap className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">强制重新搜索</span>
            </button>
          )}
          {onViewFiles && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => onViewFiles(sub))}
              className={mobileSheetBtnClass}
            >
              <FolderOpen className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">订阅文件</span>
            </button>
          )}
          {onManageVersions && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => onManageVersions(sub))}
              className={mobileSheetBtnClass}
            >
              <Layers className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">
                多版本管理{enabledVersions.length > 0 ? ` (${enabledVersions.length})` : ''}
              </span>
            </button>
          )}
          {onAddVersion && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => onAddVersion(sub))}
              className={mobileSheetBtnClass}
            >
              <Plus className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">新增版本</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => runMobileSheetAction(() => onOpenMediaDetail(mediaDetailRoute))}
            className={mobileSheetBtnClass}
          >
            <ExternalLink className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
            <span className="flex-1">查看媒体详情</span>
          </button>
          {traceId && onOpenLogs && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => onOpenLogs(traceId))}
              className={mobileSheetBtnClass}
            >
              <ScrollText className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">查看追踪日志</span>
            </button>
          )}
        </div>

        {/* 维护与危险操作 */}
        <div className="space-y-1 pt-2 border-t border-[var(--border-subtle)]">
          <div className="px-3 text-[11px] font-medium text-[var(--fg-muted)]">维护</div>
          <button
            type="button"
            onClick={() => runMobileSheetAction(() => onToggleState(sub))}
            className={mobileSheetBtnClass}
          >
            {stateMeta.isPaused ? (
              <Play className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
            ) : (
              <Pause className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
            )}
            <span className="flex-1">{stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}</span>
          </button>
          {onRecomputeProgress && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => onRecomputeProgress(sub))}
              className={mobileSheetBtnClass}
            >
              <RefreshCw className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">重算进度</span>
            </button>
          )}
          {(onClearProgress || onResetProgress) && (
            <button
              type="button"
              onClick={() => runMobileSheetAction(() => (onClearProgress || onResetProgress)?.(sub))}
              className={mobileSheetBtnClass}
            >
              <RotateCcw className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span className="flex-1">清空进度</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => runMobileSheetAction(() => onDelete(sub))}
            className={cn(
              'w-full min-h-[44px] px-3 py-2.5 rounded-lg flex items-center gap-3 text-[14px] font-medium text-[var(--status-err)] hover:bg-[var(--status-err-soft)] active:bg-[var(--status-err-soft)] transition-colors cursor-pointer text-left',
              focusRingClass,
            )}
          >
            <Trash2 className="h-4 w-4 shrink-0" />
            <span className="flex-1">取消订阅</span>
          </button>
        </div>
      </div>
    </Drawer>
  )

  const renderBottomProgressBar = (compact = false) => {
    const showBar = sub.type !== '电影' && (progress.total > 0 || stateMeta.isHold || segments.downloadedPercent > 0)
    if (!showBar) return null

    const barColorClass = stateMeta.isHold
      ? 'bg-[var(--status-warn)]'
      : stateMeta.isPaused
        ? 'bg-[var(--fg-muted)]'
        : stateMeta.isPending
          ? 'bg-[var(--status-info)]'
          : 'bg-[var(--sub-card-progress-fill)]'

    const trackBgClass = stateMeta.isHold
      ? 'bg-[var(--status-warn)]/20'
      : stateMeta.isPaused
        ? 'bg-[var(--sub-card-progress-track-paused)]'
        : stateMeta.isPending
          ? 'bg-[var(--status-info)]/20'
          : 'bg-[var(--sub-card-progress-track)]'

    return (
      <div
        role="progressbar"
        aria-valuenow={segments.downloadedPercent}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-label={progressAriaLabel}
        className={cn(
          'w-full h-[3px] overflow-hidden pointer-events-none',
          compact ? 'relative z-[2] shrink-0' : 'absolute bottom-0 inset-x-0 z-[4]',
          trackBgClass,
        )}
        title={progressTooltip}
      >
        {segments.isDualSegment ? (
          <>
            <div
              className="absolute inset-y-0 left-0 bg-[var(--sub-card-progress-buffer)] transition-[width] duration-300"
              style={{ width: `${segments.downloadedPercent}%` }}
            />
            <div
              className="absolute inset-y-0 left-0 bg-[var(--sub-card-progress-fill)] transition-[width] duration-300"
              style={{ width: `${segments.washedPercent}%` }}
            />
          </>
        ) : (
          <div
            className={cn('h-full transition-[width] duration-300', barColorClass)}
            style={{ width: `${segments.downloadedPercent}%` }}
          />
        )}
      </div>
    )
  }

  // ==================== 移动端紧凑竖卡（<600px） ====================
  if (isMobile) {
    const showMobileMetaRow = Boolean(inFlightRange.short || countdownText || roundsCount > 0)
    return (
      <>
        <div
          className="mp-hover-area h-full"
          draggable={sortMode}
          onDragStart={e => sortMode && onDragStart?.(e, sub.id)}
          onDragOver={e => sortMode && onDragOver?.(e, sub.id)}
          onDrop={e => sortMode && onDrop?.(e, sub.id)}
          onDragEnd={() => sortMode && onDragEnd?.()}
        >
          <article
            data-sub-card="true"
            onClick={handleArticleClick}
            className={cn(
              'mp-hover-lift relative isolate h-full flex flex-col overflow-hidden rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] select-none transition-opacity',
              stateMeta.isPaused && 'opacity-65',
              stateMeta.isPending && 'border-[var(--status-info)]/45',
              batchMode && selected && 'ring-2 ring-[var(--accent-primary)]',
              sortMode && isDragOver && 'ring-2 ring-[var(--accent-primary)]',
            )}
          >
            {/* 底层全卡主交互按钮（零嵌套按钮） */}
            <button
              type="button"
              onClick={e => {
                e.stopPropagation()
                handleCardClick()
              }}
              aria-label={batchMode ? `选择 ${sub.name}` : `编辑 ${sub.name}`}
              aria-pressed={batchMode ? selected : undefined}
              className={cn(
                'absolute inset-0 z-[1] rounded-[inherit] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)]',
                sortMode ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
              )}
            />

            {/* 上部 16:9 剧照 + 上下 scrim */}
            <div className="pointer-events-none relative z-[2] w-full aspect-[16/9] shrink-0 overflow-hidden bg-[var(--media-stage-bg)]">
              {bgSrc ? (
                <img
                  src={bgSrc}
                  alt={sub.name}
                  loading="lazy"
                  onLoad={() => setBgLoaded(true)}
                  onError={() => {
                    setBgError(true)
                    setBgLoaded(true)
                  }}
                  className={cn(
                    'w-full h-full object-cover object-[50%_20%] transition-opacity duration-300 mp-privacy-media',
                    bgLoaded ? 'opacity-100' : 'opacity-0',
                  )}
                />
              ) : (
                <div className="w-full h-full" style={{ backgroundImage: 'var(--media-stage-fallback)' }} />
              )}
              {/* 上下端局部渐变，人物居中偏上区域保持通透不压字 */}
              <div
                className="absolute inset-x-0 top-0 h-9 pointer-events-none"
                style={{ background: 'linear-gradient(180deg, rgba(13,14,17,0.68) 0%, rgba(13,14,17,0) 100%)' }}
              />
              <div
                className="absolute inset-x-0 bottom-0 h-14 pointer-events-none"
                style={{ background: 'linear-gradient(180deg, rgba(13,14,17,0) 0%, rgba(13,14,17,0.72) 48%, rgba(13,14,17,0.95) 100%)' }}
              />

              {/* 顶部角标行 */}
              <div className="absolute top-1.5 inset-x-1.5 z-10 flex items-center justify-between gap-1 pointer-events-none">
                <div className="flex items-center gap-1">
                  {batchMode ? (
                    <span
                      className={cn(
                        'h-5 w-5 rounded-full flex items-center justify-center border',
                        selected
                          ? 'bg-[var(--accent-primary)] border-transparent text-white'
                          : 'bg-[var(--media-pill-bg)] border-white/30 text-transparent',
                      )}
                    >
                      <Check className="h-3 w-3 stroke-[2.5]" />
                    </span>
                  ) : sortMode ? (
                    <div className="pointer-events-auto inline-flex items-center gap-1" onClick={e => e.stopPropagation()}>
                      <button
                        type="button"
                        disabled={!canMoveUp}
                        onClick={() => onMoveUp?.(sub.id)}
                        title="前移一位"
                        aria-label={`前移 ${sub.name}`}
                        className={cn(
                          'h-8 w-8 mp-touch-target rounded-[6px] bg-[var(--media-pill-hover-bg)] border border-white/20 text-white inline-flex items-center justify-center cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed',
                          focusRingClass,
                        )}
                      >
                        <ChevronUp className="h-4 w-4" />
                      </button>
                      <button
                        type="button"
                        disabled={!canMoveDown}
                        onClick={() => onMoveDown?.(sub.id)}
                        title="后移一位"
                        aria-label={`后移 ${sub.name}`}
                        className={cn(
                          'h-8 w-8 mp-touch-target rounded-[6px] bg-[var(--media-pill-hover-bg)] border border-white/20 text-white inline-flex items-center justify-center cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed',
                          focusRingClass,
                        )}
                      >
                        <ChevronDown className="h-4 w-4" />
                      </button>
                    </div>
                  ) : hasBestVersion ? (
                    <span
                      className={cn(
                        'h-5 w-5 rounded-[5px] flex items-center justify-center border text-white',
                        isBestVersionFull
                          ? 'bg-[var(--media-pill-hover-bg)] border-white/24'
                          : 'bg-[var(--media-pill-bg)] border-white/14',
                      )}
                      title={bestVersionTooltip}
                    >
                      <Sparkles className="h-3 w-3" />
                    </span>
                  ) : null}
                </div>

                {lastUpdateText && (
                  <span className="inline-flex items-center gap-1 rounded-[5px] bg-[var(--media-pill-bg)] border border-white/14 px-1.5 py-0.5 text-[11px] font-medium text-white/90 tabular-nums">
                    <Download className="h-2.5 w-2.5" />
                    {lastUpdateText}
                  </span>
                )}
              </div>

              {/* 底部渐变区承载白字标题与季号 */}
              <div className="absolute bottom-0 inset-x-0 z-10 px-2 pb-1.5 pt-4">
                <div className="text-[13px] font-semibold leading-[1.3] text-white line-clamp-2 [text-shadow:0_1px_3px_rgba(0,0,0,0.88)]">
                  <span>{sub.name}</span>
                  {seasonBadge && (
                    <span className="ml-1 text-[11px] font-medium tabular-nums text-white/80">{seasonBadge}</span>
                  )}
                  {showMultiVersion && (
                    <span className="ml-1 inline-flex items-center gap-0.5 rounded-[5px] bg-[var(--media-pill-hover-bg)] border border-white/16 px-1 text-[11px] font-semibold text-white align-middle">
                      <Layers className="h-2.5 w-2.5" />
                      {enabledVersions.length}
                    </span>
                  )}
                </div>
              </div>
            </div>

            {/* 中部 surface 底栏 */}
            <div className="pointer-events-none relative z-[2] flex-1 flex flex-col justify-between bg-[var(--bg-surface)] px-2 py-1.5 gap-1">
              <div className="flex items-center justify-between gap-1 min-w-0">
                <div className="flex items-center gap-1.5 min-w-0 text-xs font-semibold tabular-nums">
                  <StatusDot status={stateMeta.dot} pulse={stateMeta.pulse} />
                  {sub.type !== '电影' && safeTotal > 0 ? (
                    <span className="text-[var(--fg-primary)] whitespace-nowrap" title={`${progress.completed} / ${safeTotal}`}>
                      {progress.completed}/{safeTotal}
                    </span>
                  ) : !stateMeta.isRunning ? (
                    <span className="text-[var(--fg-secondary)] truncate">{stateMeta.label}</span>
                  ) : sub.year ? (
                    <span className="text-[var(--fg-secondary)] font-normal truncate">{sub.year}</span>
                  ) : null}
                </div>
                <div className="pointer-events-auto flex items-center gap-2 shrink-0" onClick={e => e.stopPropagation()}>
                  <button
                    type="button"
                    title={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
                    aria-label={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
                    onClick={() => onToggleState(sub)}
                    className={cn(
                      'h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer',
                      focusRingClass,
                    )}
                  >
                    {stateMeta.isPaused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
                  </button>
                  <button
                    type="button"
                    aria-label="更多操作"
                    title="更多操作"
                    onClick={() => setMobileSheetOpen(true)}
                    className={cn(
                      'h-7 w-7 mp-touch-target rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer',
                      focusRingClass,
                    )}
                  >
                    <MoreHorizontal className="h-4 w-4" />
                  </button>
                </div>
              </div>

              {/* 移动端 1 行紧凑动态：优先在途、播出倒计时 + 快捷决策直达 */}
              {showMobileMetaRow && (
                <div className="flex items-center justify-between gap-1 min-w-0">
                  <div className="flex items-center gap-1 min-w-0 overflow-hidden">
                    {inFlightRange.short ? (
                      <span
                        title={`在途 ${inFlightRange.full}`}
                        className="inline-flex items-center h-[18px] px-1.5 rounded-[4px] bg-[var(--status-info-soft)] text-[11px] font-medium text-[var(--status-info)] tabular-nums truncate"
                      >
                        在途 {inFlightRange.short}
                      </span>
                    ) : countdownText ? (
                      <span className="inline-flex items-center gap-0.5 h-[18px] px-1.5 rounded-[4px] bg-[var(--tile-bg)] text-[11px] text-[var(--fg-secondary)] tabular-nums truncate">
                        <Clock className="h-2.5 w-2.5 shrink-0" />
                        {countdownText}
                      </span>
                    ) : null}
                    {inFlightRange.short && countdownText && (
                      <span className="inline-flex items-center gap-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums truncate shrink">
                        <Clock className="h-2.5 w-2.5 shrink-0" />
                        {countdownText}
                      </span>
                    )}
                  </div>
                  {roundsCount > 0 && (
                    <button
                      type="button"
                      onClick={e => {
                        e.stopPropagation()
                        onOpenDecision(sub)
                      }}
                      title={`查看决策追踪卡 (${roundsCount})`}
                      aria-label={`查看决策追踪卡 (${roundsCount})`}
                      className={cn(
                        'pointer-events-auto mp-touch-target inline-flex items-center gap-0.5 h-[20px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[11px] font-medium text-[var(--fg-primary)] tabular-nums whitespace-nowrap shrink-0 cursor-pointer transition-colors',
                        focusRingClass,
                      )}
                    >
                      <Activity className="h-2.5 w-2.5 text-[var(--tone-violet)] shrink-0" />
                      <span>决策 ({roundsCount})</span>
                    </button>
                  )}
                </div>
              )}
            </div>

            {renderBottomProgressBar(true)}
          </article>
        </div>

        {renderMobileActionSheet()}
      </>
    )
  }

  // ==================== 桌面端严格等高横版宽卡（>=600px） ====================
  return (
    <div
      className="mp-hover-area h-full"
      draggable={sortMode}
      onDragStart={e => sortMode && onDragStart?.(e, sub.id)}
      onDragOver={e => sortMode && onDragOver?.(e, sub.id)}
      onDrop={e => sortMode && onDrop?.(e, sub.id)}
      onDragEnd={() => sortMode && onDragEnd?.()}
    >
      <article
        data-sub-card="true"
        onClick={handleArticleClick}
        className={cn(
          'mp-hover-lift group relative isolate h-[142px] min-h-[142px] flex flex-col justify-between overflow-hidden rounded-xl bg-[var(--sub-card-bg)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] select-none transition-opacity',
          stateMeta.isPaused && 'opacity-65',
          stateMeta.isPending && 'border-[var(--status-info)]/45',
          batchMode && selected && 'ring-2 ring-[var(--accent-primary)]',
          sortMode && isDragOver && 'ring-2 ring-[var(--accent-primary)]',
        )}
      >
        {/* 底层全卡主交互按钮（零嵌套按钮，点击空白/标题直达编辑或批量选中） */}
        <button
          type="button"
          onClick={e => {
            e.stopPropagation()
            handleCardClick()
          }}
          aria-label={batchMode ? `选择 ${sub.name}` : `编辑 ${sub.name}`}
          aria-pressed={batchMode ? selected : undefined}
          className={cn(
            'absolute inset-0 z-[1] rounded-[inherit] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)]',
            sortMode ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
          )}
        />

        {/* 全幅背景剧照 + 自适应明暗遮罩层（暗色深炭暗角 / 亮色柔雾磨砂通透） */}
        {bgSrc ? (
          <img
            src={bgSrc}
            alt=""
            aria-hidden="true"
            loading="lazy"
            onLoad={() => setBgLoaded(true)}
            onError={() => {
              setBgError(true)
              setBgLoaded(true)
            }}
            className={cn(
              'absolute inset-0 w-full h-full object-cover object-top transition-opacity duration-300 pointer-events-none mp-privacy-media',
              bgLoaded ? 'opacity-100' : 'opacity-0',
            )}
          />
        ) : (
          <div
            aria-hidden="true"
            className="absolute inset-0 pointer-events-none"
            style={{ backgroundImage: 'var(--sub-card-fallback-bg)' }}
          />
        )}
        <div
          aria-hidden="true"
          className="absolute inset-0 pointer-events-none"
          style={{ backgroundImage: 'var(--sub-card-scrim)' }}
        />

        {/* 左上角：批量选择圈 或 拖拽排序把手 */}
        {batchMode ? (
          <div className="absolute top-2 left-2 z-[4] pointer-events-none">
            <span
              className={cn(
                'h-[22px] w-[22px] rounded-full flex items-center justify-center border transition-colors',
                selected
                  ? 'bg-[var(--accent-primary)] border-transparent text-white shadow-sm'
                  : 'bg-[var(--sub-card-pill-bg)] border-[var(--sub-card-pill-border)] text-transparent',
              )}
            >
              <Check className="h-3.5 w-3.5 stroke-[2.5]" />
            </span>
          </div>
        ) : sortMode ? (
          <div
            className="pointer-events-none absolute top-2 left-2 z-[4] inline-flex items-center gap-1"
            onClick={e => e.stopPropagation()}
          >
            <span
              title="拖拽排序"
              className="h-[22px] px-1.5 rounded-[5px] bg-[var(--sub-card-pill-bg)] border border-[var(--sub-card-pill-border)] text-[var(--sub-card-fg)] inline-flex items-center gap-0.5 text-[11px] pointer-events-none"
            >
              <GripVertical className="h-3 w-3" />
              拖动
            </span>
            <button
              type="button"
              disabled={!canMoveUp}
              onClick={() => onMoveUp?.(sub.id)}
              title="前移一位"
              aria-label={`前移 ${sub.name}`}
              className={cn(
                'pointer-events-auto h-[22px] w-[22px] rounded-[5px] bg-[var(--sub-card-pill-bg)] border border-[var(--sub-card-pill-border)] text-[var(--sub-card-fg)] hover:bg-[var(--sub-card-btn-hover)] inline-flex items-center justify-center cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed',
                focusRingClass,
              )}
            >
              <ChevronUp className="h-3 w-3" />
            </button>
            <button
              type="button"
              disabled={!canMoveDown}
              onClick={() => onMoveDown?.(sub.id)}
              title="后移一位"
              aria-label={`后移 ${sub.name}`}
              className={cn(
                'pointer-events-auto h-[22px] w-[22px] rounded-[5px] bg-[var(--sub-card-pill-bg)] border border-[var(--sub-card-pill-border)] text-[var(--sub-card-fg)] hover:bg-[var(--sub-card-btn-hover)] inline-flex items-center justify-center cursor-pointer disabled:opacity-35 disabled:cursor-not-allowed',
                focusRingClass,
              )}
            >
              <ChevronDown className="h-3 w-3" />
            </button>
          </div>
        ) : null}

        {/* 右上角：洗版微标 + 紧凑暂停/恢复 + 三点更多菜单 */}
        <div
          className="pointer-events-none absolute top-2 right-2 z-[4] flex items-center gap-0.5"
          onClick={e => e.stopPropagation()}
        >
          {hasBestVersion && (
            <span
              title={bestVersionTooltip}
              className={cn(
                'h-[24px] w-[24px] rounded-[6px] inline-flex items-center justify-center border',
                isBestVersionFull
                  ? 'bg-[var(--sub-card-warn-bg)] border-[var(--sub-card-warn-border)] text-[var(--sub-card-warn-fg)]'
                  : 'bg-[var(--sub-card-chip-bg)] border-[var(--sub-card-chip-border)] text-[var(--sub-card-fg-secondary)]',
              )}
            >
              <Sparkles className="h-3.5 w-3.5" />
            </span>
          )}
          <button
            type="button"
            title={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
            aria-label={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
            onClick={() => onToggleState(sub)}
            className={cn(
              'pointer-events-auto h-[28px] w-[28px] rounded-[6px] inline-flex items-center justify-center text-[var(--sub-card-fg-secondary)] hover:bg-[var(--sub-card-btn-hover)] hover:text-[var(--sub-card-fg)] transition-colors cursor-pointer',
              focusRingClass,
            )}
          >
            {stateMeta.isPaused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
          </button>
          {renderDesktopActionMenu()}
        </div>

        {/* 紧凑两段式等高布局（内容层 pointer-events-none，仅内部子按钮 pointer-events-auto） */}
        <div className="pointer-events-none relative z-[2] flex-1 flex flex-col justify-between px-3.5 pt-2.5 pb-2.5 min-h-0">
          {/* 第 1 段：海报 + 年份/状态/倒计时 + 2行片名 + 规则组与备注 */}
          <div
            className={cn(
              'flex items-center gap-2.5 min-h-[72px] shrink-0',
              hasBestVersion ? 'pr-[84px]' : 'pr-[60px]',
              (batchMode || sortMode) && 'pl-6',
            )}
          >
            {posterSrc && (
              <div className="w-[48px] h-[72px] rounded-[7px] overflow-hidden shrink-0 border border-[var(--sub-card-poster-border)] bg-[var(--bg-elevated)] shadow-sm">
                <img
                  src={posterSrc}
                  alt={sub.name}
                  loading="lazy"
                  onError={() => setPosterError(true)}
                  className="w-full h-full object-cover mp-privacy-media"
                />
              </div>
            )}

            <div className="min-w-0 flex-1 flex flex-col justify-center gap-0.5 overflow-hidden">
              {/* 顶行：状态点 + 年份 + 紧凑状态标 + 单行播出倒计时 */}
              <div className="flex items-center gap-1.5 min-w-0 h-[18px] shrink-0 overflow-hidden">
                <StatusDot status={stateMeta.dot} pulse={stateMeta.pulse} />
                {sub.year && (
                  <span className="text-[11px] font-medium text-[var(--sub-card-fg-secondary)] tabular-nums leading-none shrink-0">
                    {sub.year}
                  </span>
                )}
                {stateMeta.badgeText && (
                  <span
                    className={cn(
                      'inline-flex items-center gap-0.5 h-[18px] px-1.5 rounded-[4px] text-[11px] font-medium leading-none border shrink-0 whitespace-nowrap',
                      stateMeta.isHold
                        ? 'bg-[var(--sub-card-warn-bg)] border-[var(--sub-card-warn-border)] text-[var(--sub-card-warn-fg)]'
                        : stateMeta.isPaused
                          ? 'bg-[var(--sub-card-chip-bg)] border-[var(--sub-card-chip-border)] text-[var(--sub-card-fg-secondary)]'
                          : stateMeta.isPending
                            ? 'bg-[var(--sub-card-info-bg)] border-[var(--sub-card-info-border)] text-[var(--sub-card-info-fg)]'
                            : 'bg-[var(--sub-card-accent-bg)] border-[var(--sub-card-accent-border)] text-[var(--sub-card-accent-fg)]',
                    )}
                  >
                    {stateMeta.isHold && <Sparkles className="h-2.5 w-2.5 shrink-0" />}
                    {stateMeta.badgeText}
                  </span>
                )}
                {countdownText && (
                  <span className="inline-flex items-center gap-0.5 h-[18px] px-1.5 rounded-[4px] bg-[var(--sub-card-pill-bg)] border border-[var(--sub-card-pill-border)] text-[11px] text-[var(--sub-card-fg-secondary)] tabular-nums shrink-0 whitespace-nowrap">
                    <Clock className="h-2.5 w-2.5 shrink-0" />
                    {countdownText}
                  </span>
                )}
              </div>

              {/* 标题与季号：严格 2 行可读 */}
              <div
                title={seasonBadge ? `${sub.name} ${seasonBadge}` : sub.name}
                className="text-[14px] font-semibold leading-[1.28] text-[var(--sub-card-fg)] line-clamp-2 break-words"
              >
                <span>{sub.name}</span>
                {seasonBadge && (
                  <span className="ml-1.5 text-[11px] font-medium tabular-nums text-[var(--sub-card-fg-secondary)]">{seasonBadge}</span>
                )}
              </div>

              {/* 副信息行：规则组与用户备注可并存，各自优雅截断 */}
              {(primaryFilterGroup || userNote) && (
                <div className="flex items-center gap-1.5 min-w-0 h-[18px] shrink-0 overflow-hidden">
                  {primaryFilterGroup && (
                    <span
                      title={`过滤规则组：${filterGroups.join('、')}`}
                      className={cn(
                        'inline-flex items-center h-[18px] px-1.5 rounded-[4px] bg-[var(--sub-card-chip-bg)] border border-[var(--sub-card-chip-border)] text-[11px] text-[var(--sub-card-fg-secondary)] truncate mp-privacy',
                        userNote ? 'max-w-[55%] shrink-0' : 'max-w-full',
                      )}
                    >
                      {primaryFilterGroup}
                      {filterGroups.length > 1 ? ` +${filterGroups.length - 1}` : ''}
                    </span>
                  )}
                  {userNote && (
                    <span
                      title={userNote}
                      className="min-w-0 flex-1 text-[11px] leading-[18px] text-[var(--sub-card-fg-muted)] truncate mp-privacy"
                    >
                      备注：{userNote}
                    </span>
                  )}
                </div>
              )}
            </div>
          </div>

          {/* 第 2 段：底部紧凑进度与元信息区（行1：剧集数字进度 + 决策；行2：在途/多版本 + 更新时间） */}
          <div className="shrink-0 space-y-1 min-w-0">
            {((sub.type !== '电影' && (safeTotal > 0 || progress.completed > 0)) || roundsCount > 0) && (
              <div className="h-[20px] flex items-center justify-between gap-2 min-w-0">
                <div className="min-w-0 flex items-center gap-1.5">
                  {sub.type !== '电影' && (safeTotal > 0 || progress.completed > 0) && (
                    <span
                      title={progressTooltip}
                      className="inline-flex items-center gap-1 text-[12px] font-semibold text-[var(--sub-card-fg)] whitespace-nowrap shrink-0 tabular-nums"
                    >
                      <Download className="h-3 w-3 text-[var(--sub-card-fg-secondary)] shrink-0" />
                      {progress.completed} / {safeTotal || '?'}
                    </span>
                  )}
                </div>

                <div className="flex items-center shrink-0" onClick={e => e.stopPropagation()}>
                  {roundsCount > 0 && (
                    <button
                      type="button"
                      onClick={e => {
                        e.stopPropagation()
                        onOpenDecision(sub)
                      }}
                      title={`查看决策追踪卡 (${roundsCount})`}
                      aria-label={`查看决策追踪卡 (${roundsCount})`}
                      className={cn(
                        'pointer-events-auto inline-flex items-center gap-1 h-[20px] px-1.5 rounded-[5px] bg-[var(--sub-card-chip-bg)] hover:bg-[var(--sub-card-chip-hover-bg)] border border-[var(--sub-card-chip-border)] text-[11px] font-medium text-[var(--sub-card-fg)] tabular-nums whitespace-nowrap shrink-0 transition-colors cursor-pointer',
                        focusRingClass,
                      )}
                    >
                      <Activity className="h-3 w-3 text-[var(--tone-violet)] shrink-0" />
                      <span>决策 ({roundsCount})</span>
                    </button>
                  )}
                </div>
              </div>
            )}

            <div className="h-[18px] flex items-center justify-between gap-1.5 text-[11px] text-[var(--sub-card-fg-muted)] min-w-0">
              <div className="min-w-0 flex-1 flex items-center gap-1.5 overflow-hidden">
                {inFlightRange.short && (
                  <span
                    title={`在途 ${inFlightRange.full}`}
                    className="inline-flex items-center h-[18px] px-1.5 rounded-[4px] bg-[var(--sub-card-info-bg)] border border-[var(--sub-card-info-border)] text-[11px] font-medium text-[var(--sub-card-info-fg)] tabular-nums min-w-0 max-w-[136px]"
                  >
                    <span className="truncate">在途 {inFlightRange.short}</span>
                  </span>
                )}

                {showMultiVersion && (
                  <button
                    type="button"
                    onClick={e => {
                      e.stopPropagation()
                      onManageVersions?.(sub)
                    }}
                    title={`已启用 ${enabledVersions.length} 个版本，已完成 ${completedVersionCount} 个（点击管理多版本）`}
                    className={cn(
                      'pointer-events-auto inline-flex items-center gap-0.5 h-[18px] px-1.5 rounded-[4px] bg-[var(--sub-card-chip-bg)] hover:bg-[var(--sub-card-chip-hover-bg)] border border-[var(--sub-card-chip-border)] text-[11px] font-semibold text-[var(--sub-card-fg)] tabular-nums whitespace-nowrap shrink-0 cursor-pointer transition-colors',
                      focusRingClass,
                    )}
                  >
                    <Layers className="h-2.5 w-2.5 text-[var(--sub-card-fg-secondary)] shrink-0" />
                    {completedVersionCount} / {enabledVersions.length}
                  </button>
                )}
              </div>

              {lastUpdateText && (
                <span className="tabular-nums whitespace-nowrap shrink-0 text-[var(--sub-card-fg-muted)]">
                  {lastUpdateText}
                </span>
              )}
            </div>
          </div>
        </div>

        {/* 最底贴边进度条（单段绿 / 洗版双段绿） */}
        {renderBottomProgressBar(false)}
      </article>
    </div>
  )
}
