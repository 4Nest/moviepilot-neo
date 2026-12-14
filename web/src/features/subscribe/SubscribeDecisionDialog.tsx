import { useEffect, useMemo, useState } from 'react'
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Download,
  Edit3,
  ExternalLink,
  Filter,
  Info,
  Pause,
  Play,
  ScrollText,
  Search,
  SkipForward,
  Sparkles,
  XCircle,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  EmptyState,
  InlineNote,
  QueryErrorState,
  Skeleton,
  cn,
  formatBytes,
  formatRelativeTime,
} from '@/design-system'
import type { SubscribeItem } from '@/lib/api/types'
import {
  type NormalizedDecisionCandidate,
  type NormalizedDecisionHistory,
  type NormalizedDecisionRound,
  formatEpisodesLabel,
  getRoundStatBuckets,
  getSubscribeProgress,
  getSubscribeStateMeta,
} from './normalizeSubscribe'

type CandidateFilterTab = 'all' | 'selected' | 'rejected' | 'skipped'

function getTriggerLabel(trigger?: string): string {
  switch ((trigger || '').toLowerCase()) {
    case 'manual':
      return '手动搜索'
    case 'schedule':
    case 'scheduled':
    case 'calendar':
    case 'cron':
      return '定时补搜'
    case 'new_sub':
    case 'immediate':
      return '新建首搜'
    case 'rss':
      return 'RSS 命中'
    case 'hold_upgrade':
      return '洗版检查'
    default:
      return trigger ? trigger : '自动巡检'
  }
}

function classifyOutcomeBucket(outcome: string): Exclude<CandidateFilterTab, 'all'> {
  const key = (outcome || '').trim().toLowerCase()
  switch (key) {
    case 'selected':
    case 'forced':
      return 'selected'
    case 'rejected_l1':
    case 'l1_rejected':
    case 'rejected_variant':
    case 'rejected_blacklist':
    case 'rejected_blacklisted':
      return 'rejected'
    default:
      return 'skipped'
  }
}

function getFriendlyOutcomeMeta(outcome: string): {
  label: string
  tone: 'ok' | 'err' | 'warn' | 'info' | 'neutral'
  defaultExplanation: string
  canForceRelease: boolean
} {
  const key = (outcome || '').trim().toLowerCase()
  switch (key) {
    case 'selected':
      return {
        label: '已推送下载',
        tone: 'ok',
        defaultExplanation: '综合评分最高且满足过滤条件，已推送至下载器',
        canForceRelease: false,
      }
    case 'forced':
      return {
        label: '已手动强放',
        tone: 'ok',
        defaultExplanation: '已由用户手动强制推送下载',
        canForceRelease: false,
      }
    case 'rejected_l1':
    case 'l1_rejected':
      return {
        label: '规则未通过',
        tone: 'err',
        defaultExplanation: '未满足你的分辨率、画质、关键词或体积等过滤要求',
        canForceRelease: true,
      }
    case 'rejected_variant':
      return {
        label: '版本未通过',
        tone: 'err',
        defaultExplanation: '该资源为抢先/枪版或未启用的特殊剪辑版本，已被过滤规则拦截',
        canForceRelease: true,
      }
    case 'rejected_blacklist':
    case 'rejected_blacklisted':
      return {
        label: '黑名单拦截',
        tone: 'err',
        defaultExplanation: '该种子曾下载失败或被拉黑，已自动拦截避免反复报错',
        canForceRelease: true,
      }
    case 'covered_inflight':
    case 'rejected_inflight':
    case 'inflight_covered':
      return {
        label: '下载中跳过',
        tone: 'info',
        defaultExplanation: '对应集数已在下载队列中，完成前不会重复下载',
        canForceRelease: true,
      }
    case 'covered_existing':
    case 'rejected_existing':
    case 'existing_better':
      return {
        label: '已入库跳过',
        tone: 'neutral',
        defaultExplanation: '媒体库已存在对应集数，无需重复下载',
        canForceRelease: true,
      }
    case 'delta_insufficient':
    case 'rejected_delta':
      return {
        label: '未达洗版标准',
        tone: 'warn',
        defaultExplanation: '质量分未比已下载版本高出足够幅度，未触发洗版替换',
        canForceRelease: true,
      }
    case 'folded_by_season_pack':
    case 'folded_by_pack':
      return {
        label: '已有全季包',
        tone: 'neutral',
        defaultExplanation: '本轮已选中更优的全季打包资源覆盖这些集数',
        canForceRelease: true,
      }
    default:
      return {
        label: '已跳过',
        tone: 'neutral',
        defaultExplanation: '本轮未选中该资源',
        canForceRelease: true,
      }
  }
}

function getFriendlyStageMeta(stage: string, passed?: boolean): {
  label: string
  tone: 'err' | 'neutral' | 'accent' | 'ok'
} {
  const s = (stage || '').trim().toUpperCase()
  if (passed === false) {
    return {
      label: s === 'L1' ? '硬性条件' : s === 'L2' ? '档位门槛' : '未通过',
      tone: 'err',
    }
  }
  if (s === 'L1') return { label: '硬性条件', tone: 'neutral' }
  if (s === 'L2') return { label: '优先档位', tone: 'accent' }
  if (s === 'L3') return { label: '画质加分', tone: 'ok' }
  return { label: stage || '规则', tone: 'neutral' }
}

/**
 * 将当前轮次的搜索决策提炼成普通用户 3 秒就能看懂的一句话结论。
 */
function buildPlainRoundVerdict(
  round: NormalizedDecisionRound | null,
  _history: NormalizedDecisionHistory,
  inFlightLabel: string,
): { tone: 'ok' | 'info' | 'warn' | 'neutral'; title: string; detail: string } {
  if (!round) {
    return {
      tone: 'neutral',
      title: '还没有自动搜索记录',
      detail: '点击上方「立即搜索」或等待定时巡检后，这里会直观告诉你系统搜到了哪些种子、为什么选它、以及为什么跳过其它种子。',
    }
  }
  if (round.skip_reason) {
    return {
      tone: 'info',
      title: '本轮已跳过搜索',
      detail: `${round.skip_reason}。想立刻测试可随时点击「立即搜索」。`,
    }
  }
  const stats = getRoundStatBuckets(round)
  if (stats.selectedCount > 0) {
    const others = Math.max(0, stats.totalFound - stats.selectedCount)
    return {
      tone: 'ok',
      title: `本轮已为你选中并推送 ${stats.selectedCount} 个最佳资源`,
      detail:
        others > 0
          ? `共扫到 ${stats.totalFound} 个候选种子；其余 ${others} 个中，${stats.rejectedCount} 个不符合过滤条件，${stats.skippedCount} 个因已覆盖或已有更优版本自动跳过。`
          : `共扫到 ${stats.totalFound} 个候选种子并已全部择优推送。`,
    }
  }
  if (stats.totalFound === 0) {
    return {
      tone: 'neutral',
      title: '本轮未搜到新资源',
      detail: round.summary_reason || '订阅站点暂未发布匹配的新种子，系统会继续按计划自动巡检。',
    }
  }
  if (stats.rejectedCount > 0 && stats.skippedCount === 0) {
    return {
      tone: 'warn',
      title: `搜到 ${stats.totalFound} 个资源，但都未满足过滤条件`,
      detail: '可在下方查看每个资源被拦下的具体原因；如果觉得某个资源符合预期，直接点右侧「强制下载」即可放行。',
    }
  }
  if (stats.skippedCount > 0 && stats.rejectedCount === 0) {
    return {
      tone: 'info',
      title: `搜到 ${stats.totalFound} 个资源，均无需重复下载`,
      detail: inFlightLabel
        ? `当前 ${inFlightLabel} 已在下载队列中，或媒体库已包含对应集数，系统已自动防重复跳过。`
        : '对应集数已在下载队列、已入库，或质量分未高于现有版本，系统已自动跳过。',
    }
  }
  return {
    tone: 'warn',
    title: `本轮搜到 ${stats.totalFound} 个资源，暂未推送下载`,
    detail: `其中 ${stats.rejectedCount} 个不符合过滤条件，${stats.skippedCount} 个因下载中/已入库/分数未超旧版自动跳过。可展开下方查看详情或手动强制下载。`,
  }
}

export interface SubscribeDecisionDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  subscribe: SubscribeItem | null
  history: NormalizedDecisionHistory
  inFlightLabel: string
  loading?: boolean
  error?: boolean
  onRetry?: () => void
  searchPending?: boolean
  togglePending?: boolean
  forceReleasePending?: boolean
  releasingCandId?: string | null
  onSearchNow: (subId: number) => void
  onEdit: (sub: SubscribeItem) => void
  onToggleState: (sub: SubscribeItem) => void
  onForceRelease: (subId: number, candidate: NormalizedDecisionCandidate) => void
  onOpenLogs: (traceId: string) => void
}

/**
 * 居中宽版订阅决策追踪弹窗：
 * 替代原先不协调的右侧窄抽屉，用「一句话结论 + 可点击结果分组 + 通俗评分明细 + 一键强制下载」让普通用户 3 秒看懂每次搜种决策。
 */
export function SubscribeDecisionDialog({
  open,
  onOpenChange,
  subscribe,
  history,
  inFlightLabel,
  loading = false,
  error = false,
  onRetry,
  searchPending = false,
  togglePending = false,
  forceReleasePending = false,
  releasingCandId = null,
  onSearchNow,
  onEdit,
  onToggleState,
  onForceRelease,
  onOpenLogs,
}: SubscribeDecisionDialogProps) {
  const [selectedRoundIdx, setSelectedRoundIdx] = useState(0)
  const [filterTab, setFilterTab] = useState<CandidateFilterTab>('all')
  const [expandedTraceKeys, setExpandedTraceKeys] = useState<Record<string, boolean>>({})

  useEffect(() => {
    if (open) {
      setSelectedRoundIdx(0)
      setFilterTab('all')
      setExpandedTraceKeys({})
    }
  }, [open, subscribe?.id])

  const stateMeta = subscribe ? getSubscribeStateMeta(subscribe.state) : null
  const progress = subscribe ? getSubscribeProgress(subscribe) : null
  const currentRoundIndex = Math.min(selectedRoundIdx, Math.max(0, history.rounds.length - 1))
  const currentRound = history.rounds[currentRoundIndex] ?? null
  const stats = getRoundStatBuckets(currentRound)

  // 按「已推送 → 未通过规则 → 已跳过」排序，确保最关键的资源永远排在第一眼位置
  const sortedCandidates = useMemo(() => {
    if (!currentRound) return []
    const orderRank: Record<Exclude<CandidateFilterTab, 'all'>, number> = {
      selected: 0,
      rejected: 1,
      skipped: 2,
    }
    return [...currentRound.candidates].sort((a, b) => {
      const ra = orderRank[classifyOutcomeBucket(a.outcome)]
      const rb = orderRank[classifyOutcomeBucket(b.outcome)]
      if (ra !== rb) return ra - rb
      return (b.l3_score ?? 0) - (a.l3_score ?? 0)
    })
  }, [currentRound])

  const visibleCandidates = useMemo(() => {
    if (filterTab === 'all') return sortedCandidates
    return sortedCandidates.filter(c => classifyOutcomeBucket(c.outcome) === filterTab)
  }, [sortedCandidates, filterTab])

  const verdict = useMemo(
    () => buildPlainRoundVerdict(currentRound, history, inFlightLabel),
    [currentRound, history, inFlightLabel],
  )

  const traceId = currentRound?.trace_id || subscribe?.last_error_trace_id || ''

  const toggleTrace = (key: string) => {
    setExpandedTraceKeys(prev => ({ ...prev, [key]: !prev[key] }))
  }

  const seasonLabel =
    subscribe && subscribe.type !== '电影' && subscribe.season && subscribe.season > 0
      ? `S${String(subscribe.season).padStart(2, '0')}`
      : ''

  const progressDesc =
    subscribe && subscribe.type !== '电影' && progress && progress.total > 0
      ? `已入库 ${progress.completed} / ${progress.total} 集${progress.lack > 0 ? `（还缺 ${progress.lack} 集）` : '（已全齐）'}`
      : ''

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg" className="max-h-[86vh]">
        <DialogHeader>
          <div className="flex items-center gap-2 flex-wrap">
            <DialogTitle>决策记录 · {subscribe?.name || ''}</DialogTitle>
            {seasonLabel && <Badge tone="accent">{seasonLabel}</Badge>}
            {stateMeta && (
              <Badge
                tone={
                  stateMeta.isPaused
                    ? 'neutral'
                    : stateMeta.isHold
                      ? 'warn'
                      : stateMeta.isPending
                        ? 'info'
                        : 'ok'
                }
              >
                {stateMeta.label}
              </Badge>
            )}
          </div>
          {subscribe && (
            <DialogDescription>
              {[
                subscribe.type,
                subscribe.year,
                progressDesc,
                history.rounds.length > 0 ? `近 ${history.rounds.length} 轮记录` : null,
              ]
                .filter(Boolean)
                .join(' · ')}
            </DialogDescription>
          )}
        </DialogHeader>

        {subscribe && (
          <DialogBody className="space-y-4">
            {/* 1. 顶部操作行：高频动作左对齐，日志入口右对齐 */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5">
                <Button
                  size="sm"
                  variant="primary"
                  loading={searchPending}
                  onClick={() => onSearchNow(subscribe.id)}
                >
                  <Search className="h-3.5 w-3.5" />
                  立即搜索
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    onOpenChange(false)
                    onEdit(subscribe)
                  }}
                >
                  <Edit3 className="h-3.5 w-3.5" />
                  编辑订阅
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  loading={togglePending}
                  onClick={() => onToggleState(subscribe)}
                >
                  {stateMeta?.isPaused ? (
                    <>
                      <Play className="h-3.5 w-3.5" />
                      恢复订阅
                    </>
                  ) : (
                    <>
                      <Pause className="h-3.5 w-3.5" />
                      暂停订阅
                    </>
                  )}
                </Button>
              </div>

              {traceId && (
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => onOpenLogs(traceId)}
                >
                  <ScrollText className="h-3.5 w-3.5" />
                  查看详细日志
                </Button>
              )}
            </div>

            {error && history.rounds.length === 0 ? (
              <QueryErrorState
                framed={false}
                title="加载决策记录失败"
                onRetry={onRetry}
                retrying={loading}
                className="py-8"
              />
            ) : loading && history.rounds.length === 0 ? (
              <div className="space-y-3" aria-busy="true" aria-label="正在加载决策记录">
                <Skeleton className="h-16 rounded-xl" />
                <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
                  <Skeleton className="h-16 rounded-xl" />
                  <Skeleton className="h-16 rounded-xl" />
                  <Skeleton className="h-16 rounded-xl" />
                  <Skeleton className="h-16 rounded-xl" />
                </div>
                <div className="space-y-2">
                  <Skeleton className="h-20 rounded-xl" />
                  <Skeleton className="h-20 rounded-xl" />
                </div>
              </div>
            ) : (
              <>
                {error && (
                  <QueryErrorState
                    framed={false}
                    title="刷新决策记录失败"
                    onRetry={onRetry}
                    retrying={loading}
                    className="py-4"
                  />
                )}

                {/* 2. 轮次时间线（多轮时清晰切换，带命中绿点与屏幕阅读器状态文案） */}
                {history.rounds.length > 1 && (
                  <div className="flex items-center gap-1.5 overflow-x-auto pb-0.5 mp-no-scrollbar">
                    {history.rounds.map((r, idx) => {
                      const active = idx === currentRoundIndex
                      const hasHit = r.selected_count > 0
                      const roundNo = history.rounds.length - idx
                      const roundStatusText = hasHit ? '有命中推送' : r.skip_reason ? '已跳过搜索' : '未命中'
                      return (
                        <button
                          key={r.round_id}
                          type="button"
                          aria-pressed={active}
                          onClick={() => {
                            setSelectedRoundIdx(idx)
                            setFilterTab('all')
                            setExpandedTraceKeys({})
                          }}
                          className={cn(
                            'shrink-0 h-7 px-2.5 rounded-lg text-xs inline-flex items-center gap-1.5 cursor-pointer tabular-nums transition-colors',
                            active
                              ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-semibold'
                              : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          <span
                            aria-hidden="true"
                            className={cn(
                              'h-1.5 w-1.5 rounded-full shrink-0',
                              hasHit
                                ? 'bg-[var(--status-ok)]'
                                : r.skip_reason
                                  ? 'bg-[var(--accent-primary)]'
                                  : 'bg-[var(--fg-muted)]/60',
                            )}
                          />
                          <span className="sr-only">{roundStatusText}</span>
                          <span>
                            {idx === 0 ? '最新' : `#${roundNo}`} · {getTriggerLabel(r.trigger)}
                          </span>
                          {r.timestamp && (
                            <span className="text-[11px] opacity-70">{formatRelativeTime(r.timestamp)}</span>
                          )}
                        </button>
                      )
                    })}
                  </div>
                )}

                {/* 3. 一句话大白话结论横幅 */}
                <InlineNote
                  tone={verdict.tone}
                  icon={
                    verdict.tone === 'ok' ? (
                      <CheckCircle2 className="h-4 w-4 shrink-0 mt-0.5" />
                    ) : verdict.tone === 'warn' ? (
                      <Filter className="h-4 w-4 shrink-0 mt-0.5" />
                    ) : (
                      <Info className="h-4 w-4 shrink-0 mt-0.5" />
                    )
                  }
                  className="px-3.5 py-2.5"
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <span className="font-semibold text-[13px]">{verdict.title}</span>
                    {currentRound && (
                      <div className="flex items-center gap-1.5 flex-wrap">
                        {currentRound.season_pack_used && <Badge tone="accent">已优先采用全季包</Badge>}
                        {history.holdMode && <Badge tone="warn">完结洗版待机</Badge>}
                        {currentRound.timestamp && (
                          <span className="text-[11px] opacity-75 tabular-nums">
                            {formatRelativeTime(currentRound.timestamp)}
                          </span>
                        )}
                      </div>
                    )}
                  </div>
                  <p className="mt-0.5 text-xs opacity-90 leading-5">{verdict.detail}</p>
                </InlineNote>

                {/* 正在下载防重复提示 */}
                {inFlightLabel && (
                  <div className="mp-well px-3 py-2 flex items-center justify-between gap-2 text-xs">
                    <span className="inline-flex items-center gap-1.5 text-[var(--fg-secondary)]">
                      <Download className="h-3.5 w-3.5 text-[var(--status-info)] shrink-0" />
                      <span>以下集数正在下载中，完成入库前不会重复推送</span>
                    </span>
                    <Badge tone="info" className="tabular-nums shrink-0">
                      {inFlightLabel}
                    </Badge>
                  </div>
                )}

                {/* 4. 4 格可点击统计概览（唯一分组筛选器） */}
                <div className="grid grid-cols-2 sm:grid-cols-4 gap-2" role="group" aria-label="按决策结果筛选候选资源">
                  {(
                    [
                      {
                        key: 'all' as const,
                        label: '全部',
                        value: stats.totalFound,
                        colorClass: 'text-[var(--fg-primary)]',
                      },
                      {
                        key: 'selected' as const,
                        label: '已推送',
                        value: stats.selectedCount,
                        colorClass: 'text-[var(--status-ok)]',
                      },
                      {
                        key: 'rejected' as const,
                        label: '规则未通过',
                        value: stats.rejectedCount,
                        colorClass: 'text-[var(--status-err)]',
                      },
                      {
                        key: 'skipped' as const,
                        label: '已跳过',
                        value: stats.skippedCount,
                        colorClass: 'text-[var(--status-warn)]',
                      },
                    ] as const
                  ).map(box => {
                    const active = filterTab === box.key
                    return (
                      <button
                        key={box.key}
                        type="button"
                        aria-pressed={active}
                        onClick={() => setFilterTab(box.key)}
                        className={cn(
                          'mp-tile p-2.5 text-left transition-all cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]',
                          active && 'is-selected ring-1 ring-[var(--accent-primary)]/45',
                        )}
                      >
                        <div className={cn('text-[11px]', active ? 'text-[var(--fg-primary)] font-medium' : 'text-[var(--fg-muted)]')}>
                          {box.label}
                        </div>
                        <div className={cn('mt-0.5 text-lg font-semibold tabular-nums leading-6', box.colorClass)}>
                          {box.value}
                        </div>
                      </button>
                    )
                  })}
                </div>

                {/* 5. 候选种子明细（清晰分组 + 人话原因 + 可展开评分依据） */}
                <div className="space-y-2.5">
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <span className="text-xs font-semibold text-[var(--fg-primary)]">资源评估明细</span>
                    {sortedCandidates.length > 0 && (
                      <span className="text-xs tabular-nums text-[var(--fg-muted)]">
                        显示 {visibleCandidates.length} / {sortedCandidates.length} 项
                      </span>
                    )}
                  </div>

                  {loading && (!currentRound || sortedCandidates.length === 0) ? (
                    <div className="space-y-2" aria-busy="true" aria-label="正在加载本轮资源明细">
                      <Skeleton className="h-20 rounded-xl" />
                      <Skeleton className="h-20 rounded-xl" />
                    </div>
                  ) : !currentRound || sortedCandidates.length === 0 ? (
                    error ? null : (
                      <EmptyState
                        title={currentRound?.skip_reason ? '本轮已跳过站点搜索' : '暂无本轮资源明细'}
                        description={
                          currentRound?.skip_reason
                            ? `${currentRound.skip_reason}；需要现在测试可点上方「立即搜索」。`
                            : '点击上方「立即搜索」或等待定时巡检，系统将保留最近 20 轮的选种与过滤明细。'
                        }
                        className="py-8"
                      />
                    )
                  ) : visibleCandidates.length === 0 ? (
                    <div className="mp-well py-6 text-center text-xs text-[var(--fg-muted)]">
                      当前分类下没有资源，可切换到「全部」查看本轮完整列表。
                    </div>
                  ) : (
                    <div key={`cand-list-${currentRound.round_id}-${filterTab}`} className="space-y-2 mp-anim-tab-in">
                      {visibleCandidates.map((cand, idx) => {
                        const meta = getFriendlyOutcomeMeta(cand.outcome)
                        const epLabel = formatEpisodesLabel(cand.episodes)
                        const traceKey = `${currentRound.round_id}-${cand.candidate_id}-${idx}`
                        const tracesExpanded = Boolean(expandedTraceKeys[traceKey])
                        const isSelected = cand.outcome === 'selected'

                        return (
                          <div
                            key={traceKey}
                            className={cn(
                              'mp-well p-3 space-y-2 transition-colors',
                              isSelected && 'bg-[var(--status-ok-soft)]/55',
                            )}
                          >
                            {/* 顶行：状态结果 + 核心标签 + 体积/做种 */}
                            <div className="flex items-center justify-between gap-2 flex-wrap">
                              <div className="flex items-center gap-1.5 flex-wrap">
                                <Badge tone={meta.tone}>
                                  {meta.tone === 'ok' ? (
                                    <CheckCircle2 className="h-3 w-3" />
                                  ) : meta.tone === 'err' ? (
                                    <XCircle className="h-3 w-3" />
                                  ) : (
                                    <SkipForward className="h-3 w-3" />
                                  )}
                                  {meta.label}
                                </Badge>
                                {cand.site_name && (
                                  <Badge tone="neutral" className="mp-privacy">
                                    {cand.site_name}
                                  </Badge>
                                )}
                                {epLabel && <Badge tone="neutral">{epLabel}</Badge>}
                                {cand.is_season_pack && (
                                  <Badge tone="accent">
                                    <Sparkles className="h-2.5 w-2.5" />
                                    全季包
                                  </Badge>
                                )}
                                {cand.tier_name && <Badge tone="accent">{cand.tier_name}</Badge>}
                                {cand.l3_score !== undefined && (
                                  <Badge tone="neutral">综合 {cand.l3_score} 分</Badge>
                                )}
                              </div>
                              <span className="text-xs tabular-nums text-[var(--fg-muted)] shrink-0">
                                {cand.size && cand.size > 1 ? formatBytes(cand.size) : '未知体积'} · {cand.seeders} 做种
                              </span>
                            </div>

                            {/* 种子标题与副标题 */}
                            <div className="space-y-0.5">
                              <div className="mp-privacy text-[13px] font-medium text-[var(--fg-primary)] leading-snug break-all">
                                {cand.title}
                              </div>
                              {cand.description && (
                                <div className="mp-privacy text-xs text-[var(--fg-muted)] leading-snug break-words">
                                  {cand.description}
                                </div>
                              )}
                            </div>

                            {/* 人话结论 + 原站外链 + 强制下载 */}
                            <div className="flex items-center justify-between gap-3 flex-wrap">
                              <span className="text-xs text-[var(--fg-secondary)] leading-5">
                                {cand.reason || meta.defaultExplanation}
                              </span>
                              <div className="flex items-center gap-1.5 shrink-0">
                                {cand.page_url && (
                                  <a
                                    href={cand.page_url}
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    title="打开原站种子页"
                                    aria-label={`打开原站种子页：${cand.title}`}
                                    className="mp-touch-target inline-flex h-6 items-center gap-1 rounded-md px-2 text-xs font-medium text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]"
                                  >
                                    <ExternalLink className="h-3 w-3 shrink-0" />
                                    <span>原站</span>
                                  </a>
                                )}
                                {meta.canForceRelease && (
                                  <Button
                                    size="xs"
                                    variant="tonal"
                                    loading={forceReleasePending && releasingCandId === cand.candidate_id}
                                    disabled={forceReleasePending && releasingCandId !== cand.candidate_id}
                                    onClick={() => onForceRelease(subscribe.id, cand)}
                                  >
                                    <Download className="h-3 w-3" />
                                    强制下载
                                  </Button>
                                )}
                              </div>
                            </div>

                            {/* 按需展开的通俗评分与过滤依据 */}
                            {cand.traces.length > 0 && (
                              <div className="border-t border-[var(--mp-hairline)] pt-2">
                                <button
                                  type="button"
                                  onClick={() => toggleTrace(traceKey)}
                                  className="inline-flex items-center gap-1 text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer"
                                >
                                  {tracesExpanded ? (
                                    <ChevronDown className="h-3.5 w-3.5" />
                                  ) : (
                                    <ChevronRight className="h-3.5 w-3.5" />
                                  )}
                                  查看评分与过滤依据（{cand.traces.length} 项）
                                </button>
                                {tracesExpanded && (
                                  <div className="mt-2 grid grid-cols-1 sm:grid-cols-2 gap-1.5">
                                    {cand.traces.map((tr, tIdx) => {
                                      const st = getFriendlyStageMeta(tr.stage, tr.passed)
                                      return (
                                        <div
                                          key={tIdx}
                                          className="rounded-lg bg-[var(--tile-bg)] px-2.5 py-1.5 flex items-start justify-between gap-2 text-xs"
                                        >
                                          <div className="min-w-0 space-y-0.5">
                                            <div className="flex items-center gap-1.5 flex-wrap">
                                              <Badge tone={st.tone} className="px-1 py-0">
                                                {st.label}
                                              </Badge>
                                              <span className="font-medium text-[var(--fg-primary)]">{tr.rule}</span>
                                            </div>
                                            {tr.reason && (
                                              <div className="text-[11px] text-[var(--fg-muted)] leading-4">
                                                {tr.reason}
                                              </div>
                                            )}
                                          </div>
                                          {tr.delta !== undefined && tr.delta !== 0 ? (
                                            <span
                                              className={cn(
                                                'tabular-nums font-semibold shrink-0',
                                                tr.delta > 0 ? 'text-[var(--status-ok)]' : 'text-[var(--status-err)]',
                                              )}
                                            >
                                              {tr.delta > 0 ? `+${tr.delta}` : tr.delta}
                                            </span>
                                          ) : tr.passed === false ? (
                                            <span className="text-[11px] font-medium text-[var(--status-err)] shrink-0">
                                              未通过
                                            </span>
                                          ) : null}
                                        </div>
                                      )
                                    })}
                                  </div>
                                )}
                              </div>
                            )}
                          </div>
                        )
                      })}
                    </div>
                  )}
                </div>
              </>
            )}
          </DialogBody>
        )}
      </DialogContent>
    </Dialog>
  )
}
