import React, { useEffect, useState } from 'react'
import {
  Activity,
  Check,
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
  User,
  Zap,
} from 'lucide-react'
import {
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

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.target !== e.currentTarget) return
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      handleCardClick()
    }
  }

  const progressTooltip =
    sub.type !== '电影' && safeTotal > 0
      ? segments.isDualSegment
        ? `已下载 ${progress.completed} 集 · 已洗版 ${sub.completed_episode ?? 0} 集 · 共 ${safeTotal} 集（缺 ${progress.lack} 集）`
        : `已完成 ${progress.completed} / ${safeTotal} 集（缺 ${progress.lack} 集）`
      : undefined

  const renderActionMenu = (mobileTrigger = false) => (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label="更多操作"
          title="更多操作"
          onClick={e => e.stopPropagation()}
          className={cn(
            'inline-flex items-center justify-center rounded-[6px] transition-colors cursor-pointer shrink-0 focus:outline-none',
            mobileTrigger
              ? 'h-6 w-6 text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] focus-visible:ring-1 focus-visible:ring-[var(--border-strong)]'
              : 'h-[26px] w-[26px] text-white/85 hover:bg-white/15 hover:text-white focus-visible:ring-1 focus-visible:ring-white/45',
          )}
        >
          {mobileTrigger ? <MoreHorizontal className="h-4 w-4" /> : <MoreVertical className="h-4 w-4" />}
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onClick={e => e.stopPropagation()}>
        <DropdownMenuItem onSelect={() => onEdit(sub)}>
          <Edit3 className="h-3.5 w-3.5" />
          编辑订阅
        </DropdownMenuItem>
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
        {onViewFiles && (
          <DropdownMenuItem onSelect={() => onViewFiles(sub)}>
            <FolderOpen className="h-3.5 w-3.5" />
            查看订阅文件
          </DropdownMenuItem>
        )}
        <DropdownMenuItem onSelect={() => onOpenDecision(sub)}>
          <Activity className="h-3.5 w-3.5" />
          决策追踪卡{roundsCount > 0 ? ` (${roundsCount})` : ''}
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => onForceSearch(sub)}>
          <Search className="h-3.5 w-3.5" />
          立即搜索
        </DropdownMenuItem>
        {onForceReSearch && (
          <DropdownMenuItem onSelect={() => onForceReSearch(sub)}>
            <Zap className="h-3.5 w-3.5" />
            强制重新搜索
          </DropdownMenuItem>
        )}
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
        <DropdownMenuItem onSelect={() => onOpenMediaDetail(mediaDetailRoute)}>
          <ExternalLink className="h-3.5 w-3.5" />
          查看媒体详情
        </DropdownMenuItem>
        {traceId && onOpenLogs && (
          <DropdownMenuItem onSelect={() => onOpenLogs(traceId)}>
            <ScrollText className="h-3.5 w-3.5" />
            查看链路日志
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

  const renderBottomProgressBar = (compact = false) => {
    const showBar = sub.type !== '电影' && (progress.total > 0 || stateMeta.isHold || segments.downloadedPercent > 0)
    if (!showBar) return null

    const barColorClass = stateMeta.isHold
      ? 'bg-[var(--status-warn)]'
      : stateMeta.isPaused
        ? 'bg-[var(--fg-muted)]'
        : stateMeta.isPending
          ? 'bg-[var(--status-info)]'
          : 'bg-[#34D399]'

    const trackBgClass = stateMeta.isHold
      ? 'bg-[var(--status-warn)]/20'
      : stateMeta.isPaused
        ? 'bg-white/15'
        : stateMeta.isPending
          ? 'bg-[var(--status-info)]/20'
          : 'bg-[#34D399]/22'

    return (
      <div
        className={cn(
          'w-full h-[3px] overflow-hidden',
          compact ? 'relative shrink-0' : 'absolute bottom-0 inset-x-0 z-20',
          trackBgClass,
        )}
        title={progressTooltip}
      >
        {segments.isDualSegment ? (
          <>
            <div
              className="absolute inset-y-0 left-0 bg-[#34D399]/55 transition-[width] duration-300"
              style={{ width: `${segments.downloadedPercent}%` }}
            />
            <div
              className="absolute inset-y-0 left-0 bg-[#34D399] transition-[width] duration-300"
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
    return (
      <div
        className="mp-hover-area h-full"
        draggable={sortMode}
        onDragStart={e => sortMode && onDragStart?.(e, sub.id)}
        onDragOver={e => sortMode && onDragOver?.(e, sub.id)}
        onDrop={e => sortMode && onDrop?.(e, sub.id)}
        onDragEnd={() => sortMode && onDragEnd?.()}
      >
        <div
          role="button"
          tabIndex={0}
          onClick={handleCardClick}
          onKeyDown={handleKeyDown}
          className={cn(
            'mp-hover-lift relative h-full flex flex-col overflow-hidden rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] select-none transition-opacity',
            sortMode ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
            stateMeta.isPaused && 'opacity-65',
            stateMeta.isPending && 'shadow-[inset_0_0_28px_rgba(77,163,255,0.22)]',
            batchMode && selected && 'ring-2 ring-[var(--accent-primary)]',
            sortMode && isDragOver && 'ring-2 ring-[var(--accent-primary)]',
          )}
        >
          {/* 上部 16:9 剧照 + 上下 scrim */}
          <div className="relative w-full aspect-[16/9] shrink-0 overflow-hidden bg-[#17181c]">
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
                  'w-full h-full object-cover object-top transition-opacity duration-300',
                  bgLoaded ? 'opacity-100' : 'opacity-0',
                )}
              />
            ) : (
              <div className="w-full h-full bg-gradient-to-br from-[#1f222d] via-[#17181c] to-[#111216]" />
            )}
            <div
              className="absolute inset-0 pointer-events-none"
              style={{ background: 'linear-gradient(180deg, rgba(13,14,17,0.44) 0%, rgba(13,14,17,0.92) 100%)' }}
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
                        : 'bg-[#0d0e11]/75 border-white/30 text-transparent',
                    )}
                  >
                    <Check className="h-3 w-3 stroke-[2.5]" />
                  </span>
                ) : hasBestVersion ? (
                  <span
                    className={cn(
                      'h-5 w-5 rounded-[5px] flex items-center justify-center border text-white',
                      isBestVersionFull
                        ? 'bg-[#242731]/92 border-white/24'
                        : 'bg-[#16171d]/86 border-white/14',
                    )}
                    title={bestVersionTooltip}
                  >
                    <Sparkles className="h-3 w-3" />
                  </span>
                ) : null}
              </div>

              {lastUpdateText && (
                <span className="inline-flex items-center gap-1 rounded-[5px] bg-[#0d0e11]/74 border border-white/14 px-1.5 py-0.5 text-[10px] font-medium text-white/90 tabular-nums">
                  <Download className="h-2.5 w-2.5" />
                  {lastUpdateText}
                </span>
              )}
            </div>

            {/* 底部白字标题与季号 */}
            <div className="absolute bottom-0 inset-x-0 z-10 px-2 pb-1.5 pt-4">
              <div className="text-[13px] font-semibold leading-[1.3] text-white line-clamp-2 [text-shadow:0_1px_3px_rgba(0,0,0,0.88)]">
                <span>{sub.name}</span>
                {seasonBadge && (
                  <span className="ml-1 text-[11px] font-mono font-medium text-white/75">{seasonBadge}</span>
                )}
                {showMultiVersion && (
                  <span className="ml-1 inline-flex items-center gap-0.5 rounded-[5px] bg-[#0d0e11]/82 border border-white/16 px-1 text-[10px] font-semibold text-white align-middle">
                    <Layers className="h-2.5 w-2.5" />
                    {enabledVersions.length}
                  </span>
                )}
              </div>
            </div>
          </div>

          {/* 中部 surface 底栏 */}
          <div className="flex-1 flex flex-col justify-between bg-[var(--bg-surface)] px-2 py-1.5 gap-1">
            <div className="flex items-center justify-between gap-1 min-w-0">
              <div className="flex items-center gap-1.5 min-w-0 text-[11.5px] font-semibold tabular-nums">
                <StatusDot status={stateMeta.dot} pulse={stateMeta.pulse} />
                {sub.type !== '电影' && safeTotal > 0 ? (
                  <span className="text-[var(--fg-primary)] truncate">
                    {progress.completed} / {safeTotal}
                  </span>
                ) : (
                  <span className="text-[var(--fg-secondary)] truncate">{stateMeta.label}</span>
                )}
              </div>
              <div className="flex items-center gap-0.5 shrink-0" onClick={e => e.stopPropagation()}>
                <button
                  type="button"
                  title={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
                  aria-label={stateMeta.isPaused ? '恢复订阅' : '暂停订阅'}
                  onClick={() => onToggleState(sub)}
                  className="h-6 w-6 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer"
                >
                  {stateMeta.isPaused ? <Play className="h-3 w-3" /> : <Pause className="h-3 w-3" />}
                </button>
                {renderActionMenu(true)}
              </div>
            </div>
          </div>

          {renderBottomProgressBar(true)}
        </div>
      </div>
    )
  }

  // ==================== 桌面端横版宽卡（>=600px） ====================
  return (
    <div
      className="mp-hover-area h-full"
      draggable={sortMode}
      onDragStart={e => sortMode && onDragStart?.(e, sub.id)}
      onDragOver={e => sortMode && onDragOver?.(e, sub.id)}
      onDrop={e => sortMode && onDrop?.(e, sub.id)}
      onDragEnd={() => sortMode && onDragEnd?.()}
    >
      <div
        role="button"
        tabIndex={0}
        onClick={handleCardClick}
        onKeyDown={handleKeyDown}
        className={cn(
          'mp-hover-lift group relative min-h-[150px] h-full flex flex-col overflow-hidden rounded-xl bg-[#17181c] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] select-none transition-opacity',
          sortMode ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
          stateMeta.isPaused && 'opacity-65',
          stateMeta.isPending &&
            'after:pointer-events-none after:absolute after:inset-0 after:z-[3] after:rounded-xl after:shadow-[inset_0_0_48px_rgba(77,163,255,0.28)]',
          batchMode && selected && 'ring-2 ring-[var(--accent-primary)]',
          sortMode && isDragOver && 'ring-2 ring-[var(--accent-primary)]',
        )}
      >
        {/* 全幅背景剧照 + 纵向暗角压暗层 */}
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
              'absolute inset-0 w-full h-full object-cover object-top transition-opacity duration-300 pointer-events-none',
              bgLoaded ? 'opacity-100' : 'opacity-0',
            )}
          />
        ) : (
          <div
            aria-hidden="true"
            className="absolute inset-0 pointer-events-none bg-gradient-to-br from-[#20232e] via-[#17181c] to-[#111217]"
          />
        )}
        <div
          aria-hidden="true"
          className="absolute inset-0 pointer-events-none"
          style={{ background: 'linear-gradient(180deg, rgba(13,14,17,0.48) 0%, rgba(13,14,17,0.94) 100%)' }}
        />

        {/* 左上角：批量选择圈 或 拖拽排序把手 */}
        {batchMode ? (
          <div className="absolute top-2 left-2 z-20 pointer-events-none">
            <span
              className={cn(
                'h-[22px] w-[22px] rounded-full flex items-center justify-center border transition-colors',
                selected
                  ? 'bg-[var(--accent-primary)] border-transparent text-white shadow-sm'
                  : 'bg-[#0d0e11]/75 border-white/35 text-transparent',
              )}
            >
              <Check className="h-3.5 w-3.5 stroke-[2.5]" />
            </span>
          </div>
        ) : sortMode ? (
          <div className="absolute top-2 left-2 z-20 pointer-events-none">
            <span
              title="拖拽排序"
              className="h-[22px] px-1.5 rounded-[5px] bg-[#0d0e11]/80 border border-white/25 text-white/90 inline-flex items-center gap-0.5 text-[10px]"
            >
              <GripVertical className="h-3 w-3" />
              拖动
            </span>
          </div>
        ) : null}

        {/* 右上角：洗版徽标 + 快捷暂停/恢复 + 三点菜单（不遮挡左侧缩略海报） */}
        <div
          className="absolute top-2 right-2 z-20 flex items-center gap-0.5"
          onClick={e => e.stopPropagation()}
        >
          {hasBestVersion && (
            <span
              title={bestVersionTooltip}
              className={cn(
                'h-[24px] w-[24px] rounded-[6px] inline-flex items-center justify-center border text-white/95',
                isBestVersionFull
                  ? 'bg-black/45 border-white/22'
                  : 'bg-black/35 border-white/14',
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
            className="h-[26px] w-[26px] rounded-[6px] inline-flex items-center justify-center text-white/75 hover:bg-white/15 hover:text-white transition-colors cursor-pointer focus:outline-none focus-visible:ring-1 focus-visible:ring-white/45"
          >
            {stateMeta.isPaused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
          </button>
          {renderActionMenu(false)}
        </div>

        {/* 主内容区：42px 2:3 缩略海报 + 右侧年份/状态/2行标题/备注 */}
        <div className="relative z-10 pt-3.5 pr-20 pb-2 pl-4 flex items-center gap-3">
          {posterSrc && (
            <div className="w-[42px] aspect-[2/3] rounded-[7px] overflow-hidden shrink-0 border border-white/12 bg-black/30 shadow-sm">
              <img
                src={posterSrc}
                alt={sub.name}
                loading="lazy"
                onError={() => setPosterError(true)}
                className="w-full h-full object-cover"
              />
            </div>
          )}

          <div className="min-w-0 flex-1 flex flex-col justify-center">
            {/* 顶行：年份 + 5 态微点/状态微胶囊 + 下集倒计时 */}
            <div className="flex items-center gap-1.5 flex-wrap">
              <StatusDot status={stateMeta.dot} pulse={stateMeta.pulse} />
              {sub.year && (
                <span className="text-[12px] font-medium text-white/85 tabular-nums leading-[1.3]">
                  {sub.year}
                </span>
              )}
              {stateMeta.badgeText && (
                <span
                  className={cn(
                    'inline-flex items-center gap-1 h-[18px] px-1.5 rounded-[5px] text-[10.5px] font-medium leading-none border',
                    stateMeta.isHold
                      ? 'bg-[#f5b74f]/20 border-[#f5b74f]/35 text-[#fcd48b]'
                      : stateMeta.isPaused
                        ? 'bg-white/10 border-white/15 text-white/80'
                        : stateMeta.isPending
                          ? 'bg-[#4da3ff]/20 border-[#4da3ff]/35 text-[#93c8ff]'
                          : 'bg-[#8b7cf6]/24 border-[#8b7cf6]/40 text-[#d0c9ff]',
                  )}
                >
                  {stateMeta.isHold && <Sparkles className="h-2.5 w-2.5" />}
                  {stateMeta.badgeText}
                </span>
              )}
              {countdownText && (
                <span className="inline-flex items-center gap-1 h-[18px] px-1.5 rounded-[5px] bg-[#0d0e11]/70 border border-white/14 text-[10.5px] text-white/80 tabular-nums">
                  <Clock className="h-2.5 w-2.5" />
                  {countdownText}
                </span>
              )}
            </div>

            {/* 标题与季号 */}
            <div className="mt-0.5 text-[15px] font-semibold leading-[1.35] text-white line-clamp-2 break-words">
              <span>{sub.name}</span>
              {seasonBadge && (
                <span className="ml-1.5 text-[12px] font-mono font-medium text-white/75">{seasonBadge}</span>
              )}
            </div>

            {/* 过滤规则组副信息（轻量展示首个规则组名，便于区分同名订阅） */}
            {primaryFilterGroup && (
              <div
                className="mt-0.5 flex items-center gap-1 min-w-0"
                title={`过滤规则组：${filterGroups.join('、')}`}
              >
                <span className="inline-flex items-center h-[17px] px-1.5 rounded-[4px] bg-white/10 border border-white/14 text-[10.5px] text-white/85 max-w-full truncate">
                  {primaryFilterGroup}
                  {filterGroups.length > 1 ? ` +${filterGroups.length - 1}` : ''}
                </span>
              </div>
            )}

            {/* 用户安全备注（仅当存在时紧凑展示一行，绝无 [object Object]） */}
            {userNote && (
              <div className="mt-0.5 text-[11px] text-white/65 truncate" title={userNote}>
                备注：{userNote}
              </div>
            )}
          </div>
        </div>

        {/* 底部元数据行 */}
        <div className="relative z-10 mt-auto px-3 pt-1.5 pb-2.5 flex items-center justify-between gap-2 min-w-0">
          {/* 左侧指标组 */}
          <div className="flex-1 flex items-center gap-1.5 min-w-0 overflow-hidden flex-wrap">
            {sub.type !== '电影' && (safeTotal > 0 || progress.completed > 0) && (
              <span
                title={progressTooltip}
                className="inline-flex items-center gap-1 text-[12px] font-semibold text-white tabular-nums shrink-0"
              >
                <Download className="h-3.5 w-3.5 text-white/85 shrink-0" />
                <span>
                  已完成 {progress.completed} / {safeTotal || '?'} 集
                </span>
              </span>
            )}

            {inFlightRange.short && (
              <span
                title={`在途 ${inFlightRange.full}`}
                className="inline-flex items-center h-[19px] px-1.5 rounded-[5px] bg-[#4da3ff]/20 border border-[#4da3ff]/35 text-[11px] font-medium text-[#93c8ff] tabular-nums min-w-0 max-w-full"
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
                className="inline-flex items-center gap-1 h-[19px] px-1.5 rounded-[5px] bg-white/10 hover:bg-white/20 border border-white/14 text-[11px] font-semibold text-white/95 tabular-nums shrink-0 cursor-pointer transition-colors"
              >
                <Layers className="h-3 w-3 text-white/85 shrink-0" />
                {completedVersionCount} / {enabledVersions.length}
              </button>
            )}

            {sub.username && (
              <span
                title={sub.username}
                className="inline-flex items-center gap-1 h-[19px] px-1.5 rounded-[5px] bg-[#0d0e11]/75 border border-white/14 text-[11px] text-white/88 max-w-[88px] min-w-0"
              >
                <User className="h-2.5 w-2.5 shrink-0 text-white/70" />
                <span className="truncate">{sub.username}</span>
              </span>
            )}
          </div>

          {/* 右侧：决策追踪按钮 & 更新时间 */}
          <div className="flex items-center gap-1.5 shrink-0" onClick={e => e.stopPropagation()}>
            {roundsCount > 0 ? (
              <button
                type="button"
                onClick={e => {
                  e.stopPropagation()
                  onOpenDecision(sub)
                }}
                className="inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[5px] bg-white/10 hover:bg-white/18 border border-white/14 text-[11px] font-medium text-white/90 tabular-nums transition-colors cursor-pointer"
              >
                <Activity className="h-3 w-3 text-[#8B7CF6]" />
                决策追踪卡 ({roundsCount})
              </button>
            ) : lastUpdateText ? (
              <span className="inline-flex items-center gap-1 text-[11.5px] text-white/72 tabular-nums">
                <Download className="h-3 w-3 text-white/60" />
                {lastUpdateText}
              </span>
            ) : null}
          </div>
        </div>

        {/* 最底贴边进度条（单段绿 / 洗版双段绿） */}
        {renderBottomProgressBar(false)}
      </div>
    </div>
  )
}
