import { useEffect, useState } from 'react'
import {
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  Clock,
  Download,
  ExternalLink,
  HardDrive,
  Scale,
  ShieldAlert,
  Timer,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogHeader,
  DialogTitle,
  cn,
  formatBytes,
  formatRelativeTime,
} from '@/design-system'
import type { FilterTrace, SearchResultContext } from '@/lib/api/types'
import {
  getEditionLabel,
  getPromotionInfo,
  getTorrentMediaTitle,
  getTorrentTeam,
  type PromotionInfo,
} from './torrentFilter'
import { useSiteIcon } from './useSiteIcon'

/**
 * 站点真实图标徽章：通过 `useSiteIcon` 拉取并缓存 `/api/v1/site/icon/{id}`，加载或失败时回退首字母徽标。
 */
export function SiteIconBadge({
  siteId,
  siteName,
  size = 'sm',
  className,
}: {
  siteId?: number | null
  siteName?: string | null
  size?: 'sm' | 'md'
  className?: string
}) {
  const { iconUrl } = useSiteIcon(siteId)
  const [imgError, setImgError] = useState(false)

  useEffect(() => {
    setImgError(false)
  }, [iconUrl, siteId])

  const initial = (siteName?.trim() || '?').slice(0, 1).toUpperCase()
  const dimClass = size === 'md' ? 'h-7 w-7 rounded-md text-xs' : 'h-5 w-5 rounded-[5px] text-[11px]'

  if (iconUrl && !imgError) {
    return (
      <img
        src={iconUrl}
        alt={siteName || '站点图标'}
        loading="lazy"
        onError={() => setImgError(true)}
        className={cn(
          dimClass,
          'object-cover shrink-0 bg-[var(--tile-bg)] border border-[var(--border-hairline)]',
          className,
        )}
      />
    )
  }

  return (
    <span
      className={cn(
        dimClass,
        size === 'md'
          ? 'bg-[var(--tile-hover-bg)] text-[var(--fg-primary)]'
          : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
        'font-semibold inline-flex items-center justify-center shrink-0 select-none',
        className,
      )}
    >
      {initial}
    </span>
  )
}

function getPromotionPillClass(promo: PromotionInfo): string {
  switch (promo.kind) {
    case 'free':
      return 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
    case 'discount':
      return 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
    case 'bonus':
      return 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
    default:
      return 'bg-[var(--accent-soft)] text-[var(--accent-primary)]'
  }
}

function collectNeutralTechChips(ctx: SearchResultContext): string[] {
  const m = ctx.meta_info
  const t = ctx.torrent_info
  const chips: string[] = []
  const pushUnique = (val?: string | null) => {
    const trimmed = typeof val === 'string' ? val.trim() : ''
    if (trimmed && !chips.includes(trimmed)) chips.push(trimmed)
  }

  pushUnique(m?.web_source)
  pushUnique(getEditionLabel(m))
  pushUnique(m?.resource_pix)
  pushUnique(m?.video_encode)
  pushUnique(getTorrentTeam(m))
  if (Array.isArray(t?.labels)) {
    for (const label of t.labels) pushUnique(label)
  }
  return chips
}

function formatTorrentSize(size?: number): string {
  if (!size || size <= 1) return '—'
  return formatBytes(size)
}

function formatPubDate(ctx: SearchResultContext): string {
  const t = ctx.torrent_info
  if (t.date_elapsed?.trim()) return t.date_elapsed.trim()
  if (t.pubdate?.trim()) return formatRelativeTime(t.pubdate)
  return ''
}

/**
 * 新版 Go L1-L3 FilterTrace 透明评分账单面板（原地展开，无嵌套外框）。
 */
export function FilterTracePanel({ trace }: { trace?: FilterTrace }) {
  if (!trace) {
    return <p className="text-xs text-[var(--fg-muted)]">无 L1-L3 规则评分账单明细。</p>
  }

  return (
    <div className="space-y-2.5">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <Badge tone={trace.l1_passed ? 'ok' : 'err'}>
          {trace.l1_passed ? 'L1 门槛通过' : 'L1 门槛拦截'}
        </Badge>
        {trace.l2_tier && <Badge tone="accent">L2 · {trace.l2_tier}</Badge>}
        <span className="font-mono text-[11.5px] font-semibold tabular-nums text-[var(--fg-primary)]">
          L3 评分 {trace.l3_score >= 0 ? `+${trace.l3_score}` : trace.l3_score}
        </span>
        <span className="font-mono text-[11px] tabular-nums text-[var(--fg-muted)]">
          综合优先级 {trace.encoded_priority}
        </span>
        {trace.per_episode_gb !== undefined && trace.per_episode_gb !== null && (
          <span className="font-mono text-[11px] tabular-nums text-[var(--fg-muted)]">
            单集 {trace.per_episode_gb.toFixed(2)} GB
          </span>
        )}
        {trace.upgrade_delta !== undefined && trace.upgrade_delta !== null && (
          <span className="font-mono text-[11px] tabular-nums text-[var(--status-info)]">
            洗版分差 {trace.upgrade_delta >= 0 ? `+${trace.upgrade_delta}` : trace.upgrade_delta}
          </span>
        )}
      </div>

      {trace.l1_reject_reasons && trace.l1_reject_reasons.length > 0 && (
        <div className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2 text-xs text-[var(--status-err)]">
          L1 拦截原因：{trace.l1_reject_reasons.join('；')}
        </div>
      )}

      {trace.negated_features && trace.negated_features.length > 0 && (
        <div className="flex items-center gap-1.5 flex-wrap text-xs">
          <span className="text-[var(--fg-muted)]">否定特征：</span>
          {trace.negated_features.map(nf => (
            <Badge key={nf} tone="warn">
              !{nf}
            </Badge>
          ))}
        </div>
      )}

      {trace.score_breakdown && trace.score_breakdown.length > 0 && (
        <div className="divide-y divide-[var(--mp-hairline)] pt-0.5">
          {trace.score_breakdown.map((item, idx) => (
            <div key={`${item.feature}-${idx}`} className="py-1.5 flex items-center justify-between gap-3 text-xs">
              <div className="flex items-center gap-2 min-w-0">
                <span className="text-[var(--fg-primary)]">{item.label || item.feature}</span>
                {item.matched_text && (
                  <span className="font-mono text-[11px] text-[var(--fg-muted)] truncate">{item.matched_text}</span>
                )}
              </div>
              <span
                className={cn(
                  'font-mono font-semibold tabular-nums shrink-0',
                  item.delta > 0
                    ? 'text-[var(--status-ok)]'
                    : item.delta < 0
                      ? 'text-[var(--status-err)]'
                      : 'text-[var(--fg-muted)]',
                )}
              >
                {item.delta > 0 ? `+${item.delta}` : item.delta}
              </span>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

export interface TorrentCardProps {
  ctx: SearchResultContext
  more?: SearchResultContext[]
  batchMode?: boolean
  selected?: boolean
  isDownloaded?: boolean
  downloading?: boolean
  traceExpanded?: boolean
  rejectedStyle?: boolean
  onSelectToggle?: () => void
  onDownload: (ctx: SearchResultContext) => void
  onToggleTrace: () => void
  onOpenMoreSources?: () => void
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `TorrentCard.vue`（卡片视图）：
 * 遵循 NEO 降噪徽章契约——仅促销/H&R/已下载着语义色，所有技术参数统一中性浅底胶囊 `.mp-tile`；
 * 支持点击「评分账单」微标原地展开新版 L1-L3 FilterTrace 账单。
 */
function cleanTorrentDescription(raw?: string): string {
  if (!raw) return ''
  // 清洗动漫花园等站点 RSS 附带的 HTML 样式片段，只保留可读纯文本
  return raw
    .replace(/<(style|script)\b[^>]*>[\s\S]*?<\/\1>/gi, ' ')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&nbsp;/gi, ' ')
    .replace(/&amp;/gi, '&')
    .replace(/&lt;/gi, '<')
    .replace(/&gt;/gi, '>')
    .replace(/&quot;/gi, '"')
    .replace(/&#39;/gi, "'")
    .replace(/\s+/g, ' ')
    .trim()
}

export function TorrentCard({
  ctx,
  more = [],
  batchMode = false,
  selected = false,
  isDownloaded = false,
  downloading = false,
  traceExpanded = false,
  rejectedStyle = false,
  onSelectToggle,
  onDownload,
  onToggleTrace,
  onOpenMoreSources,
}: TorrentCardProps) {
  const t = ctx.torrent_info
  const m = ctx.meta_info
  const ft = ctx.filter_trace
  const mediaTitle = getTorrentMediaTitle(ctx)
  const promo = getPromotionInfo(t)
  const techChips = collectNeutralTechChips(ctx)
  const pubDateText = formatPubDate(ctx)
  const description = cleanTorrentDescription(m?.subtitle) || cleanTorrentDescription(t?.description)

  const handleCardClick = () => {
    if (batchMode) {
      onSelectToggle?.()
      return
    }
    onDownload(ctx)
  }

  return (
    <div className="mp-hover-area h-full">
      <div
        onClick={handleCardClick}
        className={cn(
          'mp-hover-lift relative h-full flex flex-col overflow-hidden rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] transition-colors cursor-pointer',
          rejectedStyle && 'opacity-82',
          isDownloaded && !selected && 'border-[var(--status-ok)]/40',
          batchMode && selected && 'ring-2 ring-[var(--accent-primary)] bg-[var(--accent-soft)]/35',
        )}
      >
        {/* 批量选择角标 */}
        {batchMode && (
          <span
            className={cn(
              'absolute top-3 left-3 z-10 h-5 w-5 rounded-full flex items-center justify-center border transition-colors',
              selected
                ? 'bg-[var(--accent-primary)] border-transparent text-white'
                : 'bg-[var(--field-bg)] border-[var(--border-strong)] text-transparent',
            )}
          >
            <Check className="h-3 w-3 stroke-[2.5]" />
          </span>
        )}

        {/* 头部：片名 + 季集 + 已下载 / 右促销 + 倒计时 */}
        <div className={cn('px-[15px] pt-[13px] flex items-start justify-between gap-2', batchMode && 'pl-10')}>
          <div className="min-w-0 text-[15px] font-semibold leading-[1.35] text-[var(--fg-primary)]">
            <span className="break-words">{mediaTitle}</span>
            {m?.season_episode && (
              <span className="ml-1.5 inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-semibold tabular-nums align-middle">
                {m.season_episode}
              </span>
            )}
            {isDownloaded && (
              <span className="ml-1.5 inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium align-middle">
                已下载
              </span>
            )}
          </div>

          {(promo || t.freedate_diff) && (
            <div className="inline-flex items-center gap-1 shrink-0">
              {promo && (
                <span
                  className={cn(
                    'inline-flex items-center h-5 px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums whitespace-nowrap',
                    getPromotionPillClass(promo),
                  )}
                >
                  {promo.label}
                </span>
              )}
              {t.freedate_diff && (
                <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums whitespace-nowrap">
                  <Timer className="h-2.5 w-2.5" />
                  {t.freedate_diff}
                </span>
              )}
            </div>
          )}
        </div>

        {/* 主体：种子原始标题 + 副标题 + 统一降噪技术参数胶囊簇 + H&R */}
        <div className="px-[15px] pt-[7px] pb-[11px] flex-1 flex flex-col">
          <div className="text-[12.5px] font-medium leading-[1.45] text-[var(--fg-primary)]/84 break-words [overflow-wrap:anywhere] mb-1">
            {t.title || mediaTitle}
          </div>

          {description && (
            <div className="text-[12px] leading-[1.4] text-[var(--fg-muted)] line-clamp-2 break-words mb-2">
              {description}
            </div>
          )}

          <div className="mt-auto pt-1 flex flex-wrap items-center gap-1">
            {techChips.map((chip, idx) => (
              <span
                key={`${chip}-${idx}`}
                className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums"
              >
                {chip}
              </span>
            ))}
            {t.hit_and_run && (
              <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-semibold">
                <ShieldAlert className="h-2.5 w-2.5" />
                H&amp;R
              </span>
            )}
          </div>

          {/* L1 被拦截原因摘要（已过滤区域视图显示） */}
          {rejectedStyle && ft?.l1_reject_reasons && ft.l1_reject_reasons.length > 0 && (
            <div className="mt-2 pt-2 border-t border-dashed border-[var(--border-hairline)] text-[11.5px] text-[var(--status-warn)]">
              过滤原因：{ft.l1_reject_reasons.join('；')}
            </div>
          )}
        </div>

        {/* 底栏：站点/时间 + 更多来源 + 做种/下载/体积 + 评分账单 + 外链 + 一键下载 */}
        <div
          className="border-t border-[var(--mp-hairline)] min-h-[42px] px-[14px] py-2 flex items-center justify-between gap-2 flex-wrap"
          onClick={e => e.stopPropagation()}
        >
          <div className="flex items-center gap-2 min-w-0">
            <SiteIconBadge siteId={t.site} siteName={t.site_name} size="sm" />
            <div className="min-w-0 flex flex-col leading-tight">
              <span className="text-[12px] font-semibold text-[var(--fg-primary)]/90 truncate max-w-[110px]">
                {t.site_name || '未知站点'}
              </span>
              {pubDateText && (
                <span className="text-[10.5px] text-[var(--fg-muted)] tabular-nums truncate">
                  {pubDateText}
                </span>
              )}
            </div>
          </div>

          <div className="flex items-center gap-1 flex-wrap justify-end ml-auto">
            {more.length > 0 && onOpenMoreSources && (
              <button
                type="button"
                onClick={onOpenMoreSources}
                className="h-[22px] px-1.5 rounded-[6px] text-[11.5px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-soft)] inline-flex items-center gap-0.5 tabular-nums cursor-pointer transition-colors"
              >
                <ChevronDown className="h-3 w-3" />
                更多来源 ({more.length})
              </button>
            )}

            <span
              title="做种数"
              className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11.5px] font-semibold tabular-nums"
            >
              <ArrowUp className="h-3 w-3" />
              {t.seeders ?? 0}
            </span>
            <span
              title="下载数"
              className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] text-[11.5px] font-semibold tabular-nums"
            >
              <ArrowDown className="h-3 w-3" />
              {t.peers ?? 0}
            </span>
            <span
              title="体积"
              className="inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11.5px] font-semibold tabular-nums"
            >
              <HardDrive className="h-2.5 w-2.5 opacity-75" />
              {formatTorrentSize(t.size)}
            </span>

            {ft && (
              <button
                type="button"
                onClick={e => {
                  e.stopPropagation()
                  onToggleTrace()
                }}
                title="展开 L1-L3 评分账单"
                aria-expanded={traceExpanded}
                className={cn(
                  'inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[6px] text-[11px] font-mono font-semibold tabular-nums cursor-pointer transition-colors border',
                  traceExpanded
                    ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)] border-[var(--tile-selected-border)]'
                    : !ft.l1_passed
                      ? 'bg-[var(--status-err-soft)] text-[var(--status-err)] border-transparent'
                      : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                )}
              >
                <Scale className="h-2.5 w-2.5" />
                {!ft.l1_passed ? '拦截' : ft.l3_score >= 0 ? `+${ft.l3_score}` : ft.l3_score}
              </button>
            )}

            {t.page_url && (
              <a
                href={t.page_url}
                target="_blank"
                rel="noreferrer"
                title="打开站点详情"
                aria-label="打开站点详情"
                className="h-[26px] w-[26px] rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors"
              >
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
            )}

            <Button
              size="xs"
              variant="ghost"
              loading={downloading}
              onClick={() => onDownload(ctx)}
              aria-label="下载"
              title="下载"
              className="h-[24px] px-1.5 text-[var(--fg-secondary)] hover:bg-[var(--accent-soft)] hover:text-[var(--accent-primary)]"
            >
              <Download className="h-3 w-3" />
              下载
            </Button>
          </div>
        </div>

        {/* 原地展开 L1-L3 FilterTrace 评分账单（无额外 .mp-well 框套娃） */}
        {traceExpanded && (
          <div
            className="px-[15px] py-3 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/50"
            onClick={e => e.stopPropagation()}
          >
            <FilterTracePanel trace={ft} />
          </div>
        )}
      </div>
    </div>
  )
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `TorrentItem.vue`（列表视图横排三段式卡片）：
 * 左 56px `.mp-well` 站点徽章盒 + 中四行内容与降噪胶囊簇 + 右竖发丝线分隔两行统计与操作。
 */
export function TorrentRowItem({
  ctx,
  batchMode = false,
  selected = false,
  isDownloaded = false,
  downloading = false,
  traceExpanded = false,
  rejectedStyle = false,
  onSelectToggle,
  onDownload,
  onToggleTrace,
}: Omit<TorrentCardProps, 'more' | 'onOpenMoreSources'>) {
  const t = ctx.torrent_info
  const m = ctx.meta_info
  const ft = ctx.filter_trace
  const mediaTitle = getTorrentMediaTitle(ctx)
  const promo = getPromotionInfo(t)
  const techChips = collectNeutralTechChips(ctx)
  const pubDateText = formatPubDate(ctx)
  const description = cleanTorrentDescription(m?.subtitle) || cleanTorrentDescription(t?.description)

  const handleRowClick = () => {
    if (batchMode) {
      onSelectToggle?.()
      return
    }
    onDownload(ctx)
  }

  return (
    <div className="mp-hover-area w-full">
      <div
        onClick={handleRowClick}
        className={cn(
          'mp-hover-lift rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] overflow-hidden cursor-pointer',
          rejectedStyle && 'opacity-82',
          isDownloaded && !selected && 'border-[var(--status-ok)]/40',
          batchMode && selected && 'ring-2 ring-[var(--accent-primary)] bg-[var(--accent-soft)]/35',
        )}
      >
        <div className="px-[15px] py-3 flex flex-col md:flex-row md:items-center gap-3">
          {/* 左段：批量勾选 + 56px 宽 .mp-well 站点徽章盒 */}
          <div className="flex items-center gap-2.5 shrink-0">
            {batchMode && (
              <span
                className={cn(
                  'h-5 w-5 rounded-full flex items-center justify-center border shrink-0 transition-colors',
                  selected
                    ? 'bg-[var(--accent-primary)] border-transparent text-white'
                    : 'bg-[var(--field-bg)] border-[var(--border-strong)] text-transparent',
                )}
              >
                <Check className="h-3 w-3 stroke-[2.5]" />
              </span>
            )}
            <div
              title={t.site_name || '未知站点'}
              className="mp-well w-[46px] py-1.5 px-1 flex flex-col items-center justify-center gap-1 shrink-0"
            >
              <SiteIconBadge siteId={t.site} siteName={t.site_name} size="md" />
              <span className="text-[10px] font-medium text-[var(--fg-secondary)] truncate max-w-[40px] leading-tight">
                {t.site_name || '未知'}
              </span>
            </div>
          </div>

          {/* 中段：四行核心信息与降噪胶囊簇 */}
          <div className="min-w-0 flex-1 space-y-1">
            {/* 行 1：媒体名 + 季集 + 已下载 + 促销 + 倒计时 + 发布时间 */}
            <div className="flex items-center flex-wrap gap-1.5">
              <span className="text-[14.5px] font-semibold leading-[1.35] text-[var(--fg-primary)]">
                {mediaTitle}
              </span>
              {m?.season_episode && (
                <span className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-semibold tabular-nums">
                  {m.season_episode}
                </span>
              )}
              {isDownloaded && (
                <span className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium">
                  已下载
                </span>
              )}
              {promo && (
                <span
                  className={cn(
                    'inline-flex items-center h-5 px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums',
                    getPromotionPillClass(promo),
                  )}
                >
                  {promo.label}
                </span>
              )}
              {t.freedate_diff && (
                <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums">
                  <Timer className="h-2.5 w-2.5" />
                  {t.freedate_diff}
                </span>
              )}
              {pubDateText && (
                <span className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-muted)] tabular-nums">
                  <Clock className="h-3 w-3" />
                  {pubDateText}
                </span>
              )}
            </div>

            {/* 行 2：种子原始标题 */}
            <div className="text-[12.5px] font-medium leading-[1.45] text-[var(--fg-primary)]/84 break-words [overflow-wrap:anywhere]">
              {t.title || mediaTitle}
            </div>

            {/* 行 3：副标题/描述 */}
            {description && (
              <div className="text-[12px] text-[var(--fg-muted)] line-clamp-1">{description}</div>
            )}

            {/* 行 4：统一降噪技术参数胶囊簇 + H&R */}
            <div className="flex flex-wrap items-center gap-1 pt-0.5">
              {techChips.map((chip, idx) => (
                <span
                  key={`${chip}-${idx}`}
                  className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums"
                >
                  {chip}
                </span>
              ))}
              {t.hit_and_run && (
                <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-semibold">
                  <ShieldAlert className="h-2.5 w-2.5" />
                  H&amp;R
                </span>
              )}
            </div>

            {rejectedStyle && ft?.l1_reject_reasons && ft.l1_reject_reasons.length > 0 && (
              <div className="pt-1 text-[11.5px] text-[var(--status-warn)]">
                过滤原因：{ft.l1_reject_reasons.join('；')}
              </div>
            )}
          </div>

          {/* 右段：竖发丝线分隔的两行统计与评分/下载动作 */}
          <div
            className="md:border-l md:border-[var(--mp-hairline)] md:pl-3.5 flex items-center justify-between md:justify-end gap-2.5 shrink-0"
            onClick={e => e.stopPropagation()}
          >
            <div className="flex md:flex-col items-center md:items-end gap-1">
              <div className="flex items-center gap-1">
                <span className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11.5px] font-semibold tabular-nums">
                  <ArrowUp className="h-3 w-3" />
                  {t.seeders ?? 0}
                </span>
                <span className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] text-[11.5px] font-semibold tabular-nums">
                  <ArrowDown className="h-3 w-3" />
                  {t.peers ?? 0}
                </span>
              </div>
              <span className="inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11.5px] font-semibold tabular-nums">
                <HardDrive className="h-2.5 w-2.5 opacity-75" />
                {formatTorrentSize(t.size)}
              </span>
            </div>

            <div className="flex items-center gap-1">
              {ft && (
                <button
                  type="button"
                  onClick={e => {
                    e.stopPropagation()
                    onToggleTrace()
                  }}
                  title="展开 L1-L3 评分账单"
                  aria-expanded={traceExpanded}
                  className={cn(
                    'inline-flex items-center gap-1 h-[26px] px-2 rounded-[6px] text-[11px] font-mono font-semibold tabular-nums cursor-pointer transition-colors border',
                    traceExpanded
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)] border-[var(--tile-selected-border)]'
                      : !ft.l1_passed
                        ? 'bg-[var(--status-err-soft)] text-[var(--status-err)] border-transparent'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                  )}
                >
                  <Scale className="h-3 w-3" />
                  {!ft.l1_passed ? '拦截' : ft.l3_score >= 0 ? `+${ft.l3_score}` : ft.l3_score}
                </button>
              )}

              {t.page_url && (
                <a
                  href={t.page_url}
                  target="_blank"
                  rel="noreferrer"
                  title="打开站点详情"
                  aria-label="打开站点详情"
                  className="h-[26px] w-[26px] rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors"
                >
                  <ExternalLink className="h-3.5 w-3.5" />
                </a>
              )}

              <Button
                size="xs"
                variant="ghost"
                loading={downloading}
                onClick={() => onDownload(ctx)}
                aria-label="下载"
                title="下载"
                className="h-[26px] px-2 text-[var(--fg-secondary)] hover:bg-[var(--accent-soft)] hover:text-[var(--accent-primary)]"
              >
                <Download className="h-3 w-3" />
                下载
              </Button>
            </div>
          </div>
        </div>

        {/* 原地展开 L1-L3 FilterTrace 评分账单 */}
        {traceExpanded && (
          <div
            className="px-[15px] py-3 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/50"
            onClick={e => e.stopPropagation()}
          >
            <FilterTracePanel trace={ft} />
          </div>
        )}
      </div>
    </div>
  )
}

/**
 * 聚合卡片「更多来源」选择弹窗。
 */
export function MoreSourcesDialog({
  open,
  onOpenChange,
  title,
  items,
  downloadedSet,
  downloadingKey,
  onDownload,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  items: SearchResultContext[]
  downloadedSet: Set<string>
  downloadingKey: string | null
  onDownload: (ctx: SearchResultContext, key: string) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>同源站点列表 · {title}</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-2">
          {items.map((ctx, idx) => {
            const t = ctx.torrent_info
            const promo = getPromotionInfo(t)
            const key = t.enclosure || t.page_url || `${t.site_name}-${idx}`
            const downloaded = Boolean(t.enclosure && downloadedSet.has(t.enclosure))
            return (
              <div
                key={key}
                className="mp-well p-3 flex flex-col sm:flex-row sm:items-center justify-between gap-2.5"
              >
                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex items-center gap-1.5 flex-wrap">
                    <SiteIconBadge siteId={t.site} siteName={t.site_name} size="sm" />
                    <Badge tone="neutral">{t.site_name || '未知站点'}</Badge>
                    {promo && (
                      <span
                        className={cn(
                          'inline-flex items-center h-5 px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums',
                          getPromotionPillClass(promo),
                        )}
                      >
                        {promo.label}
                      </span>
                    )}
                    {downloaded && <Badge tone="ok">已下载</Badge>}
                    {ctx.filter_trace?.l2_tier && <Badge tone="accent">{ctx.filter_trace.l2_tier}</Badge>}
                    {ctx.filter_trace && (
                      <span className="font-mono text-[11px] text-[var(--fg-secondary)] tabular-nums">
                        L3 {ctx.filter_trace.l3_score >= 0 ? `+${ctx.filter_trace.l3_score}` : ctx.filter_trace.l3_score}
                      </span>
                    )}
                  </div>
                  <div className="text-xs font-medium text-[var(--fg-primary)] break-words [overflow-wrap:anywhere]">{t.title}</div>
                </div>
                <div className="flex items-center gap-1.5 shrink-0">
                  <span className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11.5px] font-semibold tabular-nums">
                    <ArrowUp className="h-3 w-3" />
                    {t.seeders ?? 0}
                  </span>
                  <span className="inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11.5px] font-semibold tabular-nums">
                    {formatTorrentSize(t.size)}
                  </span>
                  {t.page_url && (
                    <a
                      href={t.page_url}
                      target="_blank"
                      rel="noreferrer"
                      title="打开站点详情"
                      className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]"
                    >
                      <ExternalLink className="h-3.5 w-3.5" />
                    </a>
                  )}
                  <Button
                    size="xs"
                    variant="primary"
                    loading={downloadingKey === key}
                    onClick={() => onDownload(ctx, key)}
                  >
                    <Download className="h-3 w-3" />
                    下载
                  </Button>
                </div>
              </div>
            )
          })}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
