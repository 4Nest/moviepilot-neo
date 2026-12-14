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
import { useUIStore } from '@/stores/uiStore'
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
  const privacyMode = useUIStore(s => s.privacyMode)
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
        alt={privacyMode ? '站点图标' : siteName || '站点图标'}
        loading="lazy"
        onError={() => setImgError(true)}
        className={cn(
          dimClass,
          'mp-privacy-media object-cover shrink-0 bg-[var(--tile-bg)] border border-[var(--border-hairline)]',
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
        'mp-privacy font-semibold inline-flex items-center justify-center shrink-0 select-none',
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
      return 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
  }
}

type TechChipCategory = 'resolution' | 'hdr' | 'subtitle' | 'team' | 'neutral'

interface TechChip {
  label: string
  category: TechChipCategory
}

/** 卡片视图：关键画质胶囊（分辨率 / HDR·版本 / 字幕）最多 3 枚，次要文字标签最多 2 个，其余折叠为 +N */
const MAX_KEY_TECH_CHIPS = 3
const MAX_CARD_SECONDARY_CHIPS = 2
const RESOLUTION_CHIP_RE = /^(?:8k|4k|2160p|1080p|1080i|720p|576p|480p|uhd)$/i
const HDR_CHIP_RE = /(?:dovi|dolby\s*vision|\bdv\b|hdr10\+?|hdr|hlg|remux|blu-?ray|bdmv|imax)/i
const SUBTITLE_CHIP_RE = /(?:中字|简体|繁体|简繁|双语|特效|国语|粤语|中英|官方中字|\bchs\b|\bcht\b)/i

function classifyTechChip(label: string, fallback: TechChipCategory = 'neutral'): TechChipCategory {
  if (SUBTITLE_CHIP_RE.test(label)) return 'subtitle'
  if (HDR_CHIP_RE.test(label)) return 'hdr'
  if (RESOLUTION_CHIP_RE.test(label)) return 'resolution'
  return fallback
}

function getKeyChipClass(category: TechChipCategory): string {
  switch (category) {
    case 'resolution':
      return 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
    case 'hdr':
      return 'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]'
    case 'subtitle':
      return 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
    default:
      return 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]'
  }
}

/**
 * 两级标签层级：分辨率 / HDR·版本 / 字幕等决定「要不要下」的关键画质保留语义微色胶囊；
 * 制作组、编码、流媒体来源与其余站点标签降为无底弱色文字。
 */
function splitTechChips(chips: TechChip[]): { keyChips: TechChip[]; secondaryChips: TechChip[] } {
  const keyChips: TechChip[] = []
  const secondaryChips: TechChip[] = []
  for (const chip of chips) {
    const isKey = chip.category === 'resolution' || chip.category === 'hdr' || chip.category === 'subtitle'
    if (isKey && keyChips.length < MAX_KEY_TECH_CHIPS) keyChips.push(chip)
    else secondaryChips.push(chip)
  }
  return { keyChips, secondaryChips }
}

function TechChipCluster({
  chips,
  maxSecondary,
  chipHeightClass,
  trailing,
}: {
  chips: TechChip[]
  /** 次要标签可见上限；不传则全部展示 */
  maxSecondary?: number
  chipHeightClass: string
  trailing?: React.ReactNode
}) {
  const privacyMode = useUIStore(s => s.privacyMode)
  const [expanded, setExpanded] = useState(false)
  const { keyChips, secondaryChips } = splitTechChips(chips)
  const limit = maxSecondary === undefined || expanded ? secondaryChips.length : maxSecondary
  const visibleSecondary = secondaryChips.slice(0, limit)
  const hiddenSecondary = secondaryChips.slice(limit)
  const canCollapse = expanded && maxSecondary !== undefined && secondaryChips.length > maxSecondary

  if (keyChips.length === 0 && secondaryChips.length === 0 && !trailing) return null

  return (
    <div className="flex flex-wrap items-center gap-x-1 gap-y-1">
      {keyChips.map((chip, idx) => (
        <span
          key={`key-${chip.label}-${idx}`}
          title={privacyMode ? undefined : chip.label}
          className={cn(
            'inline-block px-1.5 rounded-[5px] text-[11px] font-medium tabular-nums leading-[19px] max-w-[128px] truncate align-middle',
            chipHeightClass,
            getKeyChipClass(chip.category),
          )}
        >
          {chip.label}
        </span>
      ))}
      {trailing}
      {visibleSecondary.map((chip, idx) => (
        <span
          key={`sec-${chip.label}-${idx}`}
          title={privacyMode ? undefined : chip.label}
          className="inline-block px-1 text-[11px] leading-[19px] text-[var(--fg-muted)] tabular-nums max-w-[110px] truncate align-middle"
        >
          {chip.label}
        </span>
      ))}
      {hiddenSecondary.length > 0 && (
        <button
          type="button"
          aria-expanded={false}
          aria-label={`展开其余 ${hiddenSecondary.length} 个标签`}
          title={privacyMode ? undefined : hiddenSecondary.map(c => c.label).join(' · ')}
          onClick={e => {
            e.stopPropagation()
            setExpanded(true)
          }}
          className={cn(
            'mp-touch-target inline-flex items-center px-1.5 rounded-[5px] text-[11px] font-medium tabular-nums leading-none cursor-pointer transition-colors duration-150 ease-linear text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)]',
            chipHeightClass,
          )}
        >
          +{hiddenSecondary.length}
        </button>
      )}
      {canCollapse && (
        <button
          type="button"
          aria-expanded
          onClick={e => {
            e.stopPropagation()
            setExpanded(false)
          }}
          className={cn(
            'mp-touch-target inline-flex items-center px-1.5 rounded-[5px] text-[11px] tabular-nums leading-none cursor-pointer transition-colors duration-150 ease-linear text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)]',
            chipHeightClass,
          )}
        >
          收起
        </button>
      )}
    </div>
  )
}

function collectTechChips(ctx: SearchResultContext): TechChip[] {
  const m = ctx.meta_info
  const t = ctx.torrent_info
  const chips: TechChip[] = []
  const seen = new Set<string>()
  const pushUnique = (val?: string | null, fallback: TechChipCategory = 'neutral', forceCategory?: TechChipCategory) => {
    const trimmed = typeof val === 'string' ? val.trim() : ''
    // 过滤异常超长整句标签（部分站点会把副标题整段写入 labels，导致标签行被撑爆折行）
    if (!trimmed || trimmed.length > 16) return
    const norm = trimmed.toLowerCase()
    if (seen.has(norm)) return
    seen.add(norm)
    chips.push({
      label: trimmed,
      category: forceCategory ?? classifyTechChip(trimmed, fallback),
    })
  }

  // 1. 核心画质与版本（优先进入关键胶囊）
  pushUnique(m?.resource_pix, 'resolution')
  const edition = getEditionLabel(m)
  if (edition) {
    pushUnique(edition, HDR_CHIP_RE.test(edition) ? 'hdr' : 'neutral')
  }

  // 2. 字幕 / 语言特征优先置前
  const rawLabels = Array.isArray(t?.labels) ? t.labels : []
  for (const label of rawLabels) {
    if (typeof label === 'string' && SUBTITLE_CHIP_RE.test(label)) {
      pushUnique(label, 'subtitle', 'subtitle')
    }
  }

  // 3. 制作组微高亮
  pushUnique(getTorrentTeam(m), 'team', 'team')

  // 4. 编码与流媒体来源
  pushUnique(m?.video_encode, 'neutral')
  pushUnique(m?.web_source, 'neutral')

  // 5. 其余站点标签
  for (const label of rawLabels) {
    pushUnique(label, 'neutral')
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
    return <p className="text-xs text-[var(--fg-muted)]">暂无规则评分明细。</p>
  }

  return (
    <div className="space-y-2.5">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <Badge tone={trace.l1_passed ? 'ok' : 'err'}>
          {trace.l1_passed ? '硬门槛通过（L1）' : '硬门槛拦截（L1）'}
        </Badge>
        {trace.l2_tier && <Badge tone="accent">品质分档（L2）· {trace.l2_tier}</Badge>}
        <span className="text-xs font-semibold tabular-nums text-[var(--fg-primary)]">
          特征加权（L3）
          <span className="ml-1">{trace.l3_score >= 0 ? `+${trace.l3_score}` : trace.l3_score}</span>
        </span>
        <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
          综合优先级 {trace.encoded_priority}
        </span>
        {typeof trace.per_episode_gb === 'number' && Number.isFinite(trace.per_episode_gb) && (
          <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
            单集 {trace.per_episode_gb.toFixed(2)} GB
          </span>
        )}
        {trace.upgrade_delta !== undefined && trace.upgrade_delta !== null && (
          <span className="text-[11px] tabular-nums text-[var(--status-info)]">
            洗版分差 {trace.upgrade_delta >= 0 ? `+${trace.upgrade_delta}` : trace.upgrade_delta}
          </span>
        )}
      </div>

      {trace.l1_reject_reasons && trace.l1_reject_reasons.length > 0 && (
        <div className="rounded-lg bg-[var(--status-err-soft)] px-3 py-2 text-xs text-[var(--status-err)]">
          硬门槛拦截原因（L1）：{trace.l1_reject_reasons.join('；')}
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
                  <span className="font-mono text-[11px] text-[var(--fg-muted)] truncate mp-privacy">
                    {item.matched_text}
                  </span>
                )}
              </div>
              <span
                className={cn(
                  'font-semibold tabular-nums shrink-0',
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
  const privacyMode = useUIStore(s => s.privacyMode)
  const [sourcesExpanded, setSourcesExpanded] = useState(false)
  const t = ctx.torrent_info
  const m = ctx.meta_info
  const ft = ctx.filter_trace
  const mediaTitle = getTorrentMediaTitle(ctx)
  const promo = getPromotionInfo(t)
  const techChips = collectTechChips(ctx)
  const pubDateText = formatPubDate(ctx)
  const description = cleanTorrentDescription(m?.subtitle) || cleanTorrentDescription(t?.description)

  const handlePrimaryAction = () => {
    if (batchMode) {
      onSelectToggle?.()
      return
    }
    onDownload(ctx)
  }

  return (
    <div className="mp-hover-area h-full">
      <article
        aria-label={privacyMode ? '种子资源卡片' : mediaTitle}
        className={cn(
          'mp-hover-lift relative h-full flex flex-col justify-between overflow-hidden rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] transition-colors',
          rejectedStyle && 'opacity-82',
          isDownloaded && !selected && 'border-[var(--status-ok)]/40',
          batchMode && selected && 'ring-2 ring-[var(--accent-primary)] bg-[var(--accent-soft)]/35',
        )}
      >
        {/* 批量选择独立 checkbox 控件（彻底消除外层 role="button" 嵌套子按钮） */}
        {batchMode && (
          <button
            type="button"
            role="checkbox"
            aria-checked={selected}
            aria-label={selected ? `取消选择资源：${mediaTitle}` : `选择资源：${mediaTitle}`}
            onClick={() => onSelectToggle?.()}
            className={cn(
              'mp-touch-target absolute top-3 left-3 z-10 h-5 w-5 rounded-full flex items-center justify-center border transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:outline-offset-2',
              selected
                ? 'bg-[var(--accent-primary)] border-transparent text-white'
                : 'bg-[var(--field-bg)] border-[var(--border-strong)] text-transparent',
            )}
          >
            <Check className="h-3 w-3 stroke-[2.5]" />
          </button>
        )}

        {/* 上半内容区：严格定型节奏，不无限撑高 */}
        <div className="flex-1 flex flex-col min-h-0">
          {/* 顶行：片名 + 集数胶囊 + 已下载 / 右上促销标 + H&R */}
          <div className={cn('px-[15px] pt-[13px] flex items-start justify-between gap-2', batchMode && 'pl-10')}>
            <div className="min-w-0 flex-1 flex items-center gap-1.5">
              <span
                title={privacyMode ? undefined : mediaTitle}
                className="text-sm font-semibold leading-[1.35] text-[var(--fg-primary)] truncate mp-privacy"
              >
                {mediaTitle}
              </span>
              {m?.season_episode && (
                <span className="shrink-0 inline-flex items-center h-[19px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-semibold tabular-nums">
                  {m.season_episode}
                </span>
              )}
              {isDownloaded && (
                <span className="shrink-0 inline-flex items-center h-[19px] px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium">
                  已下载
                </span>
              )}
            </div>

            {(promo || t.freedate_diff || t.hit_and_run) && (
              <div className="inline-flex items-center gap-1.5 shrink-0">
                {promo && (
                  <span
                    className={cn(
                      'inline-flex items-center h-[19px] px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums whitespace-nowrap',
                      getPromotionPillClass(promo),
                    )}
                  >
                    {promo.label}
                  </span>
                )}
                {t.freedate_diff && (
                  <span
                    title={`促销剩余 ${t.freedate_diff}`}
                    className="inline-flex items-center gap-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums whitespace-nowrap"
                  >
                    <Timer className="h-3 w-3 shrink-0" />
                    {t.freedate_diff}
                  </span>
                )}
                {t.hit_and_run && (
                  <span className="inline-flex items-center gap-0.5 h-[19px] px-1.5 rounded-[5px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-semibold whitespace-nowrap">
                    <ShieldAlert className="h-3 w-3" />
                    H&amp;R
                  </span>
                )}
              </div>
            )}
          </div>

          {/* 主体：2 行定型种子标题（语义按钮直达下载/批量切换）+ 弱化副标题 + 语义微色特征标签 */}
          <div className="px-[15px] pt-2 pb-3 flex-1 flex flex-col gap-1.5">
            <button
              type="button"
              onClick={handlePrimaryAction}
              title={privacyMode ? undefined : t.title || mediaTitle}
              className="w-full text-left text-xs font-medium leading-[1.4] text-[var(--fg-primary)]/86 hover:text-[var(--accent-text)] transition-colors line-clamp-2 min-h-[2.2rem] break-words [overflow-wrap:anywhere] cursor-pointer mp-privacy focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:rounded-sm"
            >
              {t.title || mediaTitle}
            </button>

            {description && (
              <div
                title={privacyMode ? undefined : description}
                className="text-xs leading-[1.4] text-[var(--fg-muted)] line-clamp-2 break-words [overflow-wrap:anywhere] mp-privacy"
              >
                {description}
              </div>
            )}

            <div className="mt-auto pt-1">
              <TechChipCluster
                chips={techChips}
                maxSecondary={MAX_CARD_SECONDARY_CHIPS}
                chipHeightClass="h-[19px]"
              />
            </div>

            {/* L1 被拦截原因摘要（已过滤区域视图显示） */}
            {rejectedStyle && ft?.l1_reject_reasons && ft.l1_reject_reasons.length > 0 && (
              <div className="mt-1 pt-1.5 border-t border-dashed border-[var(--border-hairline)] text-[11px] text-[var(--status-warn)] line-clamp-2">
                过滤原因：{ft.l1_reject_reasons.join('；')}
              </div>
            )}
          </div>
        </div>

        {/* 底部固定两段式 Footer：无论有无聚合多源严格同高齐平 */}
        <div className="mt-auto px-[14px] pt-2.5 pb-2.5 border-t border-[var(--border-hairline)] space-y-2">
          {/* 第 1 行（信息行）：左站点/时间/+N 源 · 右做种/下载/文件大小 */}
          <div className="h-[22px] flex items-center justify-between gap-2 min-w-0">
            <div className="flex items-center gap-1.5 min-w-0">
              <SiteIconBadge siteId={t.site} siteName={t.site_name} size="sm" />
              <span
                title={privacyMode ? undefined : t.site_name || '未知站点'}
                className="text-[12px] font-semibold text-[var(--fg-primary)]/90 truncate mp-privacy"
              >
                {t.site_name || '未知站点'}
              </span>
              {pubDateText && (
                <span className="text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0 truncate max-w-[68px]">
                  {pubDateText}
                </span>
              )}
              {more.length > 0 && (
                <button
                  type="button"
                  aria-expanded={sourcesExpanded}
                  onClick={() => setSourcesExpanded(v => !v)}
                  title={sourcesExpanded ? '收起同源站点列表' : `展开其余 ${more.length} 个同源站点`}
                  className={cn(
                    'mp-touch-target inline-flex items-center gap-0.5 h-[19px] px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums whitespace-nowrap shrink-0 cursor-pointer transition-colors duration-150 ease-linear border',
                    sourcesExpanded
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
                      : 'bg-[var(--accent-soft)]/75 text-[var(--accent-text)] border-transparent hover:bg-[var(--accent-soft)]',
                  )}
                >
                  <span>+{more.length} 源</span>
                  <ChevronDown className={cn('h-2.5 w-2.5 transition-transform', sourcesExpanded && 'rotate-180')} />
                </button>
              )}
            </div>

            <div className="flex items-center gap-2 shrink-0 whitespace-nowrap tabular-nums text-[12px]">
              <span
                title="做种数"
                className="inline-flex items-center gap-0.5 font-semibold text-[var(--status-ok)]"
              >
                <ArrowUp className="h-3.5 w-3.5" />
                {t.seeders ?? 0}
              </span>
              <span
                title="下载数"
                className="inline-flex items-center gap-0.5 text-[11px] font-medium text-[var(--fg-muted)]"
              >
                <ArrowDown className="h-3 w-3" />
                {t.peers ?? 0}
              </span>
              <span aria-hidden="true" className="text-[var(--fg-muted)]/55">
                ·
              </span>
              <span title="体积" className="font-semibold text-[var(--fg-primary)]">
                {formatTorrentSize(t.size)}
              </span>
            </div>
          </div>

          {/* 第 2 行（操作行）：左评分账单或同源提示 · 右外链图标 + 下载主按钮 */}
          <div className="h-[26px] flex items-center justify-between gap-2 min-w-0">
            <div className="flex items-center gap-1.5 min-w-0">
              {ft ? (
                <button
                  type="button"
                  onClick={onToggleTrace}
                  title="展开规则评分明细（L1-L3）"
                  aria-expanded={traceExpanded}
                  className={cn(
                    'mp-touch-target inline-flex items-center gap-1 h-[22px] px-1.5 rounded-[6px] text-[11px] font-semibold tabular-nums cursor-pointer transition-colors border shrink-0',
                    traceExpanded
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
                      : !ft.l1_passed
                        ? 'bg-[var(--status-err-soft)] text-[var(--status-err)] border-transparent'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                  )}
                >
                  <Scale className="h-2.5 w-2.5" />
                  {!ft.l1_passed ? '拦截' : ft.l3_score >= 0 ? `+${ft.l3_score}` : ft.l3_score}
                </button>
              ) : more.length > 0 ? (
                <button
                  type="button"
                  onClick={() => setSourcesExpanded(v => !v)}
                  className="mp-touch-target text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] truncate cursor-pointer transition-colors"
                >
                  {sourcesExpanded ? '收起同源列表' : `含 ${more.length + 1} 站同源`}
                </button>
              ) : null}
            </div>

            <div className="flex items-center gap-1 shrink-0 ml-auto">
              {t.page_url && (
                <a
                  href={t.page_url}
                  target="_blank"
                  rel="noreferrer"
                  title="打开站点详情"
                  aria-label="打开站点详情"
                  className="mp-touch-target h-[26px] w-[26px] rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors"
                >
                  <ExternalLink className="h-3.5 w-3.5" />
                </a>
              )}

              <Button
                size="xs"
                variant="tonal"
                loading={downloading}
                disabled={batchMode}
                onClick={() => onDownload(ctx)}
                aria-label="下载"
                title={batchMode ? '批量选择模式下已禁用单卡下载' : '下载'}
                className="mp-touch-target h-[26px] px-2.5"
              >
                <Download className="h-3 w-3" />
                下载
              </Button>
            </div>
          </div>
        </div>

        {/* 原地展开同源多站点列表 */}
        {sourcesExpanded && more.length > 0 && (
          <div className="px-[14px] py-2.5 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/65 space-y-1.5">
            <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--fg-muted)]">
              <span>其他同源站点 ({more.length})</span>
              {onOpenMoreSources && (
                <button
                  type="button"
                  onClick={onOpenMoreSources}
                  className="mp-touch-target text-[var(--accent-text)] hover:underline cursor-pointer"
                >
                  弹窗查看全部
                </button>
              )}
            </div>
            <div className="space-y-1">
              {more.map((alt, idx) => {
                const altInfo = alt.torrent_info
                const altPromo = getPromotionInfo(altInfo)
                const altKey = altInfo.enclosure || altInfo.page_url || `${altInfo.site_name}-${idx}`
                return (
                  <div
                    key={altKey}
                    className="flex items-center justify-between gap-2 rounded-[7px] px-2 py-1.5 bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] transition-colors"
                  >
                    <div className="flex items-center gap-1.5 min-w-0">
                      <SiteIconBadge siteId={altInfo.site} siteName={altInfo.site_name} size="sm" />
                      <span
                        title={privacyMode ? undefined : altInfo.site_name || '未知站点'}
                        className="text-xs font-medium text-[var(--fg-primary)] truncate mp-privacy"
                      >
                        {altInfo.site_name || '未知站点'}
                      </span>
                      {altPromo && (
                        <span
                          className={cn(
                            'inline-flex items-center h-[18px] px-1.5 rounded-[4px] text-[11px] font-semibold tabular-nums shrink-0',
                            getPromotionPillClass(altPromo),
                          )}
                        >
                          {altPromo.label}
                        </span>
                      )}
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0 tabular-nums text-[11px]">
                      <span className="inline-flex items-center gap-0.5 text-[var(--status-ok)] font-semibold">
                        <ArrowUp className="h-2.5 w-2.5" />
                        {altInfo.seeders ?? 0}
                      </span>
                      <span className="text-[var(--fg-muted)]">{formatTorrentSize(altInfo.size)}</span>
                      {altInfo.page_url && (
                        <a
                          href={altInfo.page_url}
                          target="_blank"
                          rel="noreferrer"
                          title="打开站点详情"
                          aria-label="打开站点详情"
                          className="mp-touch-target h-5 w-5 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)]"
                        >
                          <ExternalLink className="h-3 w-3" />
                        </a>
                      )}
                      <Button
                        size="xs"
                        variant="tonal"
                        disabled={batchMode}
                        onClick={() => onDownload(alt)}
                        title={batchMode ? '批量选择模式下已禁用单卡下载' : '从此站点下载'}
                        className="mp-touch-target h-[22px] px-2 text-[11px]"
                      >
                        <Download className="h-2.5 w-2.5" />
                        下载
                      </Button>
                    </div>
                  </div>
                )
              })}
            </div>
          </div>
        )}

        {/* 原地展开 L1-L3 FilterTrace 评分账单（无额外 .mp-well 框套娃） */}
        {traceExpanded && (
          <div className="px-[15px] py-3 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/50">
            <FilterTracePanel trace={ft} />
          </div>
        )}
      </article>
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
  const privacyMode = useUIStore(s => s.privacyMode)
  const t = ctx.torrent_info
  const m = ctx.meta_info
  const ft = ctx.filter_trace
  const mediaTitle = getTorrentMediaTitle(ctx)
  const promo = getPromotionInfo(t)
  const techChips = collectTechChips(ctx)
  const pubDateText = formatPubDate(ctx)
  const description = cleanTorrentDescription(m?.subtitle) || cleanTorrentDescription(t?.description)

  const handlePrimaryAction = () => {
    if (batchMode) {
      onSelectToggle?.()
      return
    }
    onDownload(ctx)
  }

  return (
    <div className="mp-hover-area w-full">
      <article
        aria-label={privacyMode ? '种子资源行' : mediaTitle}
        className={cn(
          'mp-hover-lift rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] overflow-hidden transition-colors',
          rejectedStyle && 'opacity-82',
          isDownloaded && !selected && 'border-[var(--status-ok)]/40',
          batchMode && selected && 'ring-2 ring-[var(--accent-primary)] bg-[var(--accent-soft)]/35',
        )}
      >
        <div className="px-[15px] py-3 flex flex-col md:flex-row md:items-center gap-3">
          {/* 左段：批量勾选 + 56px 宽 .mp-well 站点徽章盒 */}
          <div className="flex items-center gap-2.5 shrink-0">
            {batchMode && (
              <button
                type="button"
                role="checkbox"
                aria-checked={selected}
                aria-label={selected ? `取消选择资源：${mediaTitle}` : `选择资源：${mediaTitle}`}
                onClick={() => onSelectToggle?.()}
                className={cn(
                  'mp-touch-target h-5 w-5 rounded-full flex items-center justify-center border shrink-0 transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:outline-offset-2',
                  selected
                    ? 'bg-[var(--accent-primary)] border-transparent text-white'
                    : 'bg-[var(--field-bg)] border-[var(--border-strong)] text-transparent',
                )}
              >
                <Check className="h-3 w-3 stroke-[2.5]" />
              </button>
            )}
            <div
              title={privacyMode ? undefined : t.site_name || '未知站点'}
              className="mp-well w-[46px] py-1.5 px-1 flex flex-col items-center justify-center gap-1 shrink-0"
            >
              <SiteIconBadge siteId={t.site} siteName={t.site_name} size="md" />
              <span className="text-[11px] font-medium text-[var(--fg-secondary)] truncate max-w-[42px] leading-tight mp-privacy">
                {t.site_name || '未知'}
              </span>
            </div>
          </div>

          {/* 中段：四行核心信息与降噪胶囊簇 */}
          <div className="min-w-0 flex-1 space-y-1">
            {/* 行 1：媒体名 + 季集 + 已下载 + 促销 + 倒计时 + 发布时间 */}
            <div className="flex items-center flex-wrap gap-1.5">
              <span className="text-sm font-semibold leading-[1.35] text-[var(--fg-primary)] mp-privacy">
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
                <span className="inline-flex items-center gap-0.5 text-[11px] text-[var(--fg-muted)] font-medium tabular-nums">
                  <Timer className="h-3 w-3" />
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

            {/* 行 2：种子原始标题（语义按钮直达下载/批量切换） */}
            <button
              type="button"
              onClick={handlePrimaryAction}
              title={privacyMode ? undefined : t.title || mediaTitle}
              className="w-full text-left text-xs font-medium leading-[1.45] text-[var(--fg-primary)]/84 hover:text-[var(--accent-text)] transition-colors break-words [overflow-wrap:anywhere] cursor-pointer mp-privacy focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:rounded-sm"
            >
              {t.title || mediaTitle}
            </button>

            {/* 行 3：副标题/描述 */}
            {description && (
              <div
                title={privacyMode ? undefined : description}
                className="text-[12px] text-[var(--fg-muted)] line-clamp-1 break-words [overflow-wrap:anywhere] mp-privacy"
              >
                {description}
              </div>
            )}

            {/* 行 4：关键画质胶囊 + 次要文字标签 + H&R */}
            <div className="pt-0.5">
              <TechChipCluster
                chips={techChips}
                chipHeightClass="h-5"
                trailing={
                  t.hit_and_run ? (
                    <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-semibold">
                      <ShieldAlert className="h-3 w-3" />
                      H&amp;R
                    </span>
                  ) : undefined
                }
              />
            </div>

            {rejectedStyle && ft?.l1_reject_reasons && ft.l1_reject_reasons.length > 0 && (
              <div className="pt-1 text-xs text-[var(--status-warn)]">
                过滤原因：{ft.l1_reject_reasons.join('；')}
              </div>
            )}
          </div>

          {/* 右段：竖发丝线分隔的两行统计与评分/下载动作 */}
          <div className="md:border-l md:border-[var(--mp-hairline)] md:pl-3.5 flex items-center justify-between md:justify-end gap-2.5 shrink-0">
            <div className="flex md:flex-col items-center md:items-end gap-1">
              <div className="flex items-center gap-1">
                <span className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-semibold tabular-nums">
                  <ArrowUp className="h-3 w-3" />
                  {t.seeders ?? 0}
                </span>
                <span className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-muted)] text-[11px] font-medium tabular-nums">
                  <ArrowDown className="h-3 w-3" />
                  {t.peers ?? 0}
                </span>
              </div>
              <span className="inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-primary)] text-[11px] font-semibold tabular-nums">
                <HardDrive className="h-2.5 w-2.5 opacity-75" />
                {formatTorrentSize(t.size)}
              </span>
            </div>

            <div className="flex items-center gap-1">
              {ft && (
                <button
                  type="button"
                  onClick={onToggleTrace}
                  title="展开规则评分明细（L1-L3）"
                  aria-expanded={traceExpanded}
                  className={cn(
                    'mp-touch-target inline-flex items-center gap-1 h-[26px] px-2 rounded-[6px] text-[11px] font-semibold tabular-nums cursor-pointer transition-colors border',
                    traceExpanded
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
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
                  className="mp-touch-target h-[26px] w-[26px] rounded-[6px] inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors"
                >
                  <ExternalLink className="h-3.5 w-3.5" />
                </a>
              )}

              <Button
                size="xs"
                variant="tonal"
                loading={downloading}
                disabled={batchMode}
                onClick={() => onDownload(ctx)}
                aria-label="下载"
                title={batchMode ? '批量选择模式下已禁用单卡下载' : '下载'}
                className="mp-touch-target h-[26px] px-2.5"
              >
                <Download className="h-3 w-3" />
                下载
              </Button>
            </div>
          </div>
        </div>

        {/* 原地展开 L1-L3 FilterTrace 评分账单 */}
        {traceExpanded && (
          <div className="px-[15px] py-3 border-t border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/50">
            <FilterTracePanel trace={ft} />
          </div>
        )}
      </article>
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
          <DialogTitle>
            同源站点列表 · <span className="mp-privacy">{title}</span>
          </DialogTitle>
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
                    <Badge tone="neutral" className="mp-privacy">
                      {t.site_name || '未知站点'}
                    </Badge>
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
                    {ctx.filter_trace?.l2_tier && <Badge tone="accent">品质分档（L2）· {ctx.filter_trace.l2_tier}</Badge>}
                    {ctx.filter_trace && (
                      <span className="text-[11px] text-[var(--fg-secondary)] tabular-nums">
                        加权（L3）{ctx.filter_trace.l3_score >= 0 ? `+${ctx.filter_trace.l3_score}` : ctx.filter_trace.l3_score}
                      </span>
                    )}
                  </div>
                  <div className="text-xs font-medium text-[var(--fg-primary)] break-words [overflow-wrap:anywhere] mp-privacy">
                    {t.title}
                  </div>
                </div>
                <div className="flex items-center gap-1.5 shrink-0">
                  <span className="inline-flex items-center gap-0.5 h-[21px] px-1.5 rounded-[6px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-semibold tabular-nums">
                    <ArrowUp className="h-3 w-3" />
                    {t.seeders ?? 0}
                  </span>
                  <span className="inline-flex items-center gap-1 h-[21px] px-1.5 rounded-[6px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-semibold tabular-nums">
                    {formatTorrentSize(t.size)}
                  </span>
                  {t.page_url && (
                    <a
                      href={t.page_url}
                      target="_blank"
                      rel="noreferrer"
                      title="打开站点详情"
                      aria-label="打开站点详情"
                      className="mp-touch-target h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]"
                    >
                      <ExternalLink className="h-3.5 w-3.5" />
                    </a>
                  )}
                  <Button
                    size="xs"
                    variant="tonal"
                    loading={downloadingKey === key}
                    onClick={() => onDownload(ctx, key)}
                    className="mp-touch-target h-[26px] px-2.5"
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
