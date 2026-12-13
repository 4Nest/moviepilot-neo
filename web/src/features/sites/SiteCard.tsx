import React from 'react'
import {
  Activity,
  ArrowDown,
  ArrowUp,
  ChevronDown,
  ChevronUp,
  Edit3,
  ExternalLink,
  Filter,
  Gauge,
  Globe,
  GripVertical,
  RefreshCw,
  Rss,
  ShieldAlert,
  Sprout,
  Trash2,
} from 'lucide-react'
import { Badge, Button, cn, formatBytes } from '@/design-system'
import type { SiteItem, SiteStatisticItem, SiteUserDataItem } from '@/lib/api/types'
import {
  SiteFavicon,
  formatRatio,
  formatSiteLatency,
  getConnectionStatus,
} from './siteHelpers'

export interface SiteCardProps {
  site: SiteItem
  stat?: SiteStatisticItem
  userData?: SiteUserDataItem
  sortMode: boolean
  canMoveUp?: boolean
  canMoveDown?: boolean
  onMoveUp?: () => void
  onMoveDown?: () => void
  isDragging?: boolean
  isDragOver?: boolean
  testing?: boolean
  syncing?: boolean
  onOpenResource: () => void
  onTest: () => void
  onSync: () => void
  onEdit: () => void
  onDelete: () => void
  onDragStart?: (e: React.DragEvent<HTMLDivElement>) => void
  onDragOver?: (e: React.DragEvent<HTMLDivElement>) => void
  onDragLeave?: () => void
  onDrop?: (e: React.DragEvent<HTMLDivElement>) => void
  onDragEnd?: () => void
}

/**
 * 精密哑光工作台站点卡片（/impeccable 重设计）：
 * - 三层呼吸节奏：顶部身份与延迟胶囊 → 中部主次遥测带（上传主视觉 + 分享率/保种）→ 底部柔和一体操作行；
 * - 彻底摒弃悬停浮层遮挡数字的做法，桌面/移动统一底部低噪操作行，保证数据可读性与触控体验兼得。
 */
export function SiteCard({
  site,
  stat,
  userData,
  sortMode,
  canMoveUp = false,
  canMoveDown = false,
  onMoveUp,
  onMoveDown,
  isDragging = false,
  isDragOver = false,
  testing = false,
  syncing = false,
  onOpenResource,
  onTest,
  onSync,
  onEdit,
  onDelete,
  onDragStart,
  onDragOver,
  onDragLeave,
  onDrop,
  onDragEnd,
}: SiteCardProps) {
  const connStatus = getConnectionStatus(stat)
  const dotCls =
    connStatus === 'connected'
      ? 'bg-[var(--status-ok)]'
      : connStatus === 'slow'
        ? 'bg-[var(--status-warn)]'
        : connStatus === 'failed'
          ? 'bg-[var(--status-err)]'
          : 'bg-[var(--fg-muted)]/45'

  const latencyText = formatSiteLatency(stat?.seconds)
  const latencyBadgeCls =
    connStatus === 'failed'
      ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
      : connStatus === 'slow'
        ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
        : connStatus === 'connected'
          ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
          : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]'

  const isPublic = Boolean(site.public)
  const displayHost = (site.domain || site.url || '').replace(/^https?:\/\//i, '').replace(/\/$/, '')

  const ratioVal = typeof userData?.ratio === 'number' && Number.isFinite(userData.ratio) ? userData.ratio : null
  const ratioToneCls =
    ratioVal === null
      ? 'text-[var(--fg-muted)]'
      : ratioVal < 1
        ? 'text-[var(--status-warn)]'
        : ratioVal >= 2
          ? 'text-[var(--status-ok)]'
          : 'text-[var(--fg-primary)]'

  const featureTags: Array<{ key: string; label: string; icon: React.ReactNode }> = []
  if (site.rss) featureTags.push({ key: 'rss', label: 'RSS', icon: <Rss className="h-2.5 w-2.5" /> })
  if (site.proxy) featureTags.push({ key: 'proxy', label: '代理', icon: <Globe className="h-2.5 w-2.5" /> })
  if (Number(site.limit_interval) > 0) featureTags.push({ key: 'limit', label: '限流', icon: <Gauge className="h-2.5 w-2.5" /> })
  if (site.filter) featureTags.push({ key: 'filter', label: '过滤', icon: <Filter className="h-2.5 w-2.5" /> })

  return (
    <div
      draggable={sortMode}
      onDragStart={onDragStart}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
      onDragEnd={onDragEnd}
      className="mp-hover-area h-full"
    >
      <div
        role={!sortMode ? 'button' : undefined}
        tabIndex={!sortMode ? 0 : undefined}
        aria-label={!sortMode ? `浏览 ${site.name} 资源` : undefined}
        onClick={() => {
          if (!sortMode) onOpenResource()
        }}
        onKeyDown={e => {
          if (sortMode || (e.key !== 'Enter' && e.key !== ' ')) return
          if (
            e.target !== e.currentTarget &&
            e.target instanceof HTMLElement &&
            e.target.closest('button, a, input, select, textarea, [role="button"], [role="checkbox"], [role="switch"]')
          ) {
            return
          }
          e.preventDefault()
          onOpenResource()
        }}
        className={cn(
          'mp-hover-lift group relative h-full min-h-[168px] rounded-[13px] bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] flex flex-col justify-between overflow-hidden transition-all focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:outline-offset-2',
          'hover:border-[var(--border-strong)]',
          sortMode ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
          site.is_active === false && 'opacity-55',
          isDragging && 'opacity-40 scale-[0.98]',
          isDragOver && 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/35',
        )}
      >
        {/* 1. 顶部身份区：站点图标 + 站名/状态点/域名 + 右上延迟胶囊 */}
        <div className="px-4 pt-3.5 pb-3 space-y-2.5">
          <div className="flex items-start justify-between gap-2.5 min-w-0">
            <div className="flex items-center gap-3 min-w-0 flex-1">
              {sortMode && (
                <span title="拖拽调整优先级" className="-ml-1.5 text-[var(--fg-muted)] shrink-0">
                  <GripVertical className="h-4 w-4" />
                </span>
              )}
              <div className="shrink-0">
                <SiteFavicon site={site} />
              </div>
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-1.5 min-w-0">
                  <button
                    type="button"
                    disabled={sortMode}
                    onClick={e => {
                      e.stopPropagation()
                      onOpenResource()
                    }}
                    aria-label={`浏览 ${site.name} 资源`}
                    className="min-w-0 text-left text-[15px] font-semibold tracking-[-0.015em] text-[var(--fg-primary)] leading-5 truncate rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/50 disabled:cursor-grab cursor-pointer"
                  >
                    {site.name}
                  </button>
                  {site.is_active === false && (
                    <Badge tone="neutral" className="text-[10.5px] px-1.5 py-0 shrink-0">
                      停用
                    </Badge>
                  )}
                  {isPublic && (
                    <span className="inline-flex items-center h-[18px] px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[10.5px] font-medium shrink-0">
                      公开
                    </span>
                  )}
                </div>
                <div className="mt-0.5 flex items-center gap-1.5 min-w-0">
                  <a
                    href={site.url}
                    target="_blank"
                    rel="noreferrer"
                    onClick={e => e.stopPropagation()}
                    className="text-[11.5px] font-mono text-[var(--fg-muted)] hover:text-[var(--fg-primary)] truncate transition-colors mp-privacy"
                    title={site.url}
                  >
                    {displayHost}
                  </a>
                  {typeof site.pri === 'number' && site.pri > 0 && sortMode && (
                    <span
                      title={`优先级 ${site.pri}：数字越小，搜索与下载时越优先使用该站点`}
                      className="font-mono text-[10.5px] px-1 rounded bg-[var(--tile-bg)] text-[var(--fg-muted)] tabular-nums shrink-0"
                    >
                      #{site.pri}
                    </span>
                  )}
                </div>
              </div>
            </div>

            {/* 右上角：状态微点 + 延迟胶囊 */}
            <div
              className={cn(
                'inline-flex items-center gap-1.5 h-[22px] px-2 rounded-full text-[11px] font-mono font-medium tabular-nums shrink-0',
                latencyBadgeCls,
              )}
              title={
                connStatus === 'connected'
                  ? '连接正常'
                  : connStatus === 'slow'
                    ? '响应较慢'
                    : connStatus === 'failed'
                      ? '连接失败'
                      : '未检测'
              }
            >
              <span className={cn('h-[6px] w-[6px] rounded-full shrink-0', dotCls)} />
              <span>{latencyText || (connStatus === 'failed' ? '异常' : '待测')}</span>
            </div>
          </div>

          {/* 熔断 / 异常单行告警条 */}
          {stat?.circuit_open && (
            <div className="rounded-lg bg-[var(--status-err-soft)] px-2.5 py-1.5 text-[11px] text-[var(--status-err)] flex items-center gap-1.5">
              <ShieldAlert className="h-3.5 w-3.5 shrink-0" />
              <span className="truncate">{stat.last_error || '连续失败已熔断'}</span>
            </div>
          )}
        </div>

        {/* 2. 中部核心遥测带：主次分明的上传/下载 + 分享率/保种 */}
        <div className="px-4 pb-3 flex-1 flex items-center">
          {isPublic ? (
            <div className="w-full rounded-[9px] bg-[var(--surface-recessed)] border border-[var(--border-subtle)] px-3 py-2.5 flex items-center justify-between gap-2 text-xs">
              <span className="text-[var(--fg-secondary)] truncate">公开索引源 · 免 Cookie 鉴权</span>
              <span className="text-[11px] font-medium text-[var(--accent-text)] shrink-0">浏览资源 →</span>
            </div>
          ) : (
            <div className="w-full rounded-[9px] bg-[var(--surface-recessed)] border border-[var(--border-subtle)] px-3 py-2.5 grid grid-cols-[1fr_auto] items-center gap-3 mp-privacy">
              {/* 左侧主指标：上传 / 下载流量对比 */}
              <div className="grid grid-cols-2 gap-2.5 min-w-0">
                <div className="min-w-0" title="上传量">
                  <div className="flex items-center gap-1 text-[10.5px] text-[var(--fg-muted)] leading-none mb-1.5">
                    <ArrowUp className="h-2.5 w-2.5 text-[var(--status-ok)] shrink-0" />
                    <span>上传</span>
                  </div>
                  <div className="text-[13.5px] font-mono font-semibold tracking-[-0.02em] text-[var(--fg-primary)] truncate tabular-nums leading-none">
                    {userData ? formatBytes(userData.upload || 0) : '—'}
                  </div>
                </div>
                <div className="min-w-0" title="下载量">
                  <div className="flex items-center gap-1 text-[10.5px] text-[var(--fg-muted)] leading-none mb-1.5">
                    <ArrowDown className="h-2.5 w-2.5 text-[var(--status-info)] shrink-0" />
                    <span>下载</span>
                  </div>
                  <div className="text-[13.5px] font-mono font-medium tracking-[-0.02em] text-[var(--fg-secondary)] truncate tabular-nums leading-none">
                    {userData ? formatBytes(userData.download || 0) : '—'}
                  </div>
                </div>
              </div>

              {/* 右侧竖隔双指标：分享率 + 做种数 */}
              <div className="pl-3 border-l border-[var(--border-subtle)] flex items-center gap-3 shrink-0 font-mono tabular-nums">
                <div className="text-right" title="分享率">
                  <div className="text-[10.5px] font-sans text-[var(--fg-muted)] leading-none mb-1.5">分享率</div>
                  <div className={cn('text-[13px] font-semibold leading-none', ratioToneCls)}>
                    {formatRatio(userData?.ratio)}
                  </div>
                </div>
                <div
                  className="text-right"
                  title={userData?.seeding_size ? `做种 ${userData.seeding} · 保种体积 ${formatBytes(userData.seeding_size)}` : '做种数'}
                >
                  <div className="inline-flex items-center gap-0.5 text-[10.5px] font-sans text-[var(--fg-muted)] leading-none mb-1.5">
                    <Sprout className="h-2.5 w-2.5 shrink-0" />
                    <span>做种</span>
                  </div>
                  <div className="text-[13px] font-semibold text-[var(--fg-primary)] leading-none">
                    {userData ? userData.seeding : '—'}
                  </div>
                </div>
              </div>
            </div>
          )}
        </div>

        {/* 3. 底部统一微凹操作行：左侧特性标签 + 右侧动作按钮（永不悬浮遮挡指标） */}
        <div
          onClick={e => e.stopPropagation()}
          className="px-3.5 py-2 border-t border-[var(--border-subtle)] flex items-center justify-between gap-2 min-h-[38px]"
        >
          <div className="flex items-center gap-1.5 min-w-0 overflow-hidden">
            {featureTags.length > 0 ? (
              featureTags.slice(0, 3).map(tag => (
                <span
                  key={tag.key}
                  className="inline-flex items-center gap-1 h-[20px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[10.5px] text-[var(--fg-muted)] shrink-0"
                >
                  {tag.icon}
                  <span>{tag.label}</span>
                </span>
              ))
            ) : (
              <span className="text-[11px] text-[var(--fg-muted)]/70 truncate">
                {userData?.seeding_size ? `保种 ${formatBytes(userData.seeding_size)}` : isPublic ? '实时检索' : '就绪'}
              </span>
            )}
          </div>

          {sortMode ? (
            <div className="flex items-center gap-1 shrink-0">
              <Button
                size="icon-sm"
                variant="secondary"
                disabled={!canMoveUp}
                onClick={() => onMoveUp?.()}
                title="前移一位"
                aria-label={`将 ${site.name} 优先级前移`}
                className="h-8 w-8 sm:h-7 sm:w-7"
              >
                <ChevronUp className="h-3.5 w-3.5" />
              </Button>
              <Button
                size="icon-sm"
                variant="secondary"
                disabled={!canMoveDown}
                onClick={() => onMoveDown?.()}
                title="后移一位"
                aria-label={`将 ${site.name} 优先级后移`}
                className="h-8 w-8 sm:h-7 sm:w-7"
              >
                <ChevronDown className="h-3.5 w-3.5" />
              </Button>
            </div>
          ) : (
            <div className="flex items-center gap-0.5 shrink-0 sm:opacity-65 sm:group-hover:opacity-100 sm:group-focus-within:opacity-100 transition-opacity">
              <Button
                size="icon-sm"
                variant="ghost"
                loading={testing}
                onClick={onTest}
                title="测活"
                aria-label={`测活 ${site.name}`}
                className="h-8 w-8 sm:h-7 sm:w-7 text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]"
              >
                <Activity className="h-3.5 w-3.5" />
              </Button>
              {!isPublic && (
                <Button
                  size="icon-sm"
                  variant="ghost"
                  loading={syncing}
                  onClick={onSync}
                  title="刷新站点数据"
                  aria-label={`刷新 ${site.name} 站点数据`}
                  className="h-8 w-8 sm:h-7 sm:w-7 text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]"
                >
                  <RefreshCw className="h-3.5 w-3.5" />
                </Button>
              )}
              <Button
                size="icon-sm"
                variant="ghost"
                onClick={onEdit}
                title="编辑站点"
                aria-label={`编辑 ${site.name}`}
                className="h-8 w-8 sm:h-7 sm:w-7 text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]"
              >
                <Edit3 className="h-3.5 w-3.5" />
              </Button>
              <a
                href={site.url}
                target="_blank"
                rel="noreferrer"
                title="打开站点"
                aria-label={`在新标签页打开 ${site.name}`}
                className="h-8 w-8 sm:h-7 sm:w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/50"
              >
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
              <Button
                size="icon-sm"
                variant="ghost"
                onClick={onDelete}
                title="删除"
                aria-label={`删除 ${site.name}`}
                className="h-8 w-8 sm:h-7 sm:w-7 text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)]"
              >
                <Trash2 className="h-3.5 w-3.5" />
              </Button>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
