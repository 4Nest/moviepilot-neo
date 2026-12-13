import React from 'react'
import {
  Activity,
  ArrowDown,
  ArrowUp,
  Edit3,
  ExternalLink,
  Filter,
  Gauge,
  Globe,
  GripVertical,
  RefreshCw,
  Rss,
  ShieldAlert,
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
 * 精简重构站点卡片（Quiet Workbench 反套娃风格）：
 * 去掉无意义的假进度条与内嵌 .mp-well 凹槽，底栏以细发丝线分隔 4 列等宽指标；
 * 仅排序模式显示拖拽手柄；hover 操作槽独立置于底栏右侧，不遮挡右上角特性微标与响应延迟。
 */
export function SiteCard({
  site,
  stat,
  userData,
  sortMode,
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
  const latencyToneCls =
    connStatus === 'failed'
      ? 'text-[var(--status-err)]'
      : connStatus === 'slow'
        ? 'text-[var(--status-warn)]'
        : 'text-[var(--fg-muted)]'

  const isPublic = Boolean(site.public)
  const displayHost = (site.domain || site.url || '').replace(/^https?:\/\//i, '').replace(/\/$/, '')
  const hasFeatureFlags = Boolean(
    site.proxy || site.limit_interval || site.filter || (site as { render?: boolean | number }).render || site.rss,
  )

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
        onClick={() => {
          if (!sortMode) onOpenResource()
        }}
        className={cn(
          'mp-hover-lift group relative h-full min-h-[138px] rounded-xl bg-[var(--bg-surface)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] flex flex-col justify-between overflow-hidden transition-all',
          sortMode ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
          site.is_active === false && 'opacity-55',
          isDragging && 'opacity-40 scale-[0.98]',
          isDragOver && 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/35',
        )}
      >
        {/* 上半区：图标 + 站名/状态点/域名 + 右上角延迟与中性特性微标 */}
        <div className="px-3.5 pt-3.5 pb-2.5 space-y-2">
          <div className="flex items-start gap-2.5 min-w-0">
            {sortMode && (
              <span
                title="拖拽调整优先级"
                className="mt-2 -ml-1 text-[var(--fg-muted)] shrink-0"
              >
                <GripVertical className="h-4 w-4" />
              </span>
            )}
            <SiteFavicon site={site} />
            <div className="min-w-0 flex-1">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 min-w-0">
                  {/* 站名为原生按钮：键盘 Tab 可达，Enter/空格打开站点资源 */}
                  <button
                    type="button"
                    disabled={sortMode}
                    onClick={e => {
                      e.stopPropagation()
                      onOpenResource()
                    }}
                    aria-label={`浏览 ${site.name} 资源`}
                    className="min-w-0 text-left text-[14.5px] font-semibold text-[var(--fg-primary)] leading-5 truncate rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/50 disabled:cursor-grab cursor-pointer"
                  >
                    {site.name}
                  </button>
                  <span
                    className={cn('h-[7px] w-[7px] rounded-full shrink-0', dotCls)}
                    title={
                      connStatus === 'connected'
                        ? '连接正常'
                        : connStatus === 'slow'
                          ? '响应较慢'
                          : connStatus === 'failed'
                            ? '连接失败'
                            : '未检测'
                    }
                  />
                  {site.is_active === false && (
                    <Badge tone="neutral" className="text-[11px] px-1 py-0">
                      停用
                    </Badge>
                  )}
                </div>

                {/* 右上角：延迟 + 单色克制特性微标（永不被 hover 操作遮挡） */}
                <div className="flex items-center gap-1.5 shrink-0">
                  {latencyText && (
                    <span className={cn('font-mono text-[11px] tabular-nums', latencyToneCls)}>{latencyText}</span>
                  )}
                  {hasFeatureFlags && (
                    <div className="flex items-center gap-1 text-[var(--fg-muted)]">
                      {Boolean(site.proxy) && (
                        <span title="代理">
                          <Globe className="h-3 w-3" />
                        </span>
                      )}
                      {Number(site.limit_interval) > 0 && (
                        <span title="限流">
                          <Gauge className="h-3 w-3" />
                        </span>
                      )}
                      {Boolean(site.filter) && (
                        <span title="过滤">
                          <Filter className="h-3 w-3" />
                        </span>
                      )}
                      {Boolean(site.rss) && (
                        <span title="RSS">
                          <Rss className="h-3 w-3" />
                        </span>
                      )}
                    </div>
                  )}
                </div>
              </div>

              <div className="mt-0.5 flex items-center gap-1.5 min-w-0">
                <a
                  href={site.url}
                  target="_blank"
                  rel="noreferrer"
                  onClick={e => e.stopPropagation()}
                  className="mp-touch-target text-[11.5px] font-mono text-[var(--fg-muted)] hover:text-[var(--fg-primary)] truncate transition-colors mp-privacy"
                  title={site.url}
                >
                  {displayHost}
                </a>
                {typeof site.pri === 'number' && site.pri > 0 && sortMode && (
                  <span
                    title={`优先级 ${site.pri}：数字越小，搜索与下载时越优先使用该站点`}
                    className="font-mono text-[11px] px-1 rounded bg-[var(--tile-bg)] text-[var(--fg-muted)] tabular-nums shrink-0"
                  >
                    <span className="font-sans">优先级 </span>#{site.pri}
                  </span>
                )}
              </div>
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

        {/* 底栏：发丝线分隔的等宽数字指标（默认）与 hover 渐显快捷操作槽 */}
        <div className="relative border-t border-[var(--mp-hairline)] px-3.5 py-2.5 flex items-center justify-between gap-2 min-h-[44px]">
          {isPublic ? (
            <div className="flex items-center gap-2 text-xs text-[var(--fg-muted)] min-w-0">
              <Badge tone="ok" className="text-[11px]">
                公开 BT
              </Badge>
              <span className="truncate text-[11.5px]">点击浏览资源</span>
            </div>
          ) : (
            <div className="grid grid-cols-4 gap-2 w-full text-[11.5px] font-mono tabular-nums mp-privacy">
              <div className="min-w-0" title="上传量">
                <div className="flex items-center gap-0.5 text-[11px] text-[var(--fg-muted)] leading-none mb-1 font-sans">
                  <ArrowUp className="h-2.5 w-2.5 text-[var(--status-ok)] shrink-0" />
                  上传
                </div>
                <div className="font-semibold text-[var(--fg-primary)] truncate leading-none">
                  {userData ? formatBytes(userData.upload || 0) : '—'}
                </div>
              </div>
              <div className="min-w-0" title="下载量">
                <div className="flex items-center gap-0.5 text-[11px] text-[var(--fg-muted)] leading-none mb-1 font-sans">
                  <ArrowDown className="h-2.5 w-2.5 text-[var(--status-info)] shrink-0" />
                  下载
                </div>
                <div className="font-semibold text-[var(--fg-primary)] truncate leading-none">
                  {userData ? formatBytes(userData.download || 0) : '—'}
                </div>
              </div>
              <div className="min-w-0" title="分享率">
                <div className="text-[11px] text-[var(--fg-muted)] leading-none mb-1 font-sans">分享率</div>
                <div className="font-semibold text-[var(--fg-primary)] truncate leading-none">
                  {formatRatio(userData?.ratio)}
                </div>
              </div>
              <div
                className="min-w-0"
                title={userData?.seeding_size ? `保种体积 ${formatBytes(userData.seeding_size)}` : '做种数'}
              >
                <div className="text-[11px] text-[var(--fg-muted)] leading-none mb-1 font-sans">做种</div>
                <div className="font-semibold text-[var(--fg-primary)] truncate leading-none">
                  {userData ? userData.seeding : '—'}
                </div>
              </div>
            </div>
          )}

          {/* 悬停 / 键盘聚焦时浮出底栏操作条（不挡标题/图标/右上角延迟）；触屏设备改用下方常显操作行 */}
          {!sortMode && (
            <div
              onClick={e => e.stopPropagation()}
              className="hidden sm:flex [@media(hover:none)]:!hidden items-center gap-0.5 px-1 py-1 rounded-lg bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] absolute right-2 top-1/2 -translate-y-1/2 opacity-0 translate-y-[-44%] pointer-events-none group-hover:opacity-100 group-hover:-translate-y-1/2 group-hover:pointer-events-auto group-focus-within:opacity-100 group-focus-within:-translate-y-1/2 group-focus-within:pointer-events-auto transition-all duration-150 motion-reduce:transition-none"
            >
              <Button
                size="icon-sm"
                variant="ghost"
                loading={testing}
                onClick={onTest}
                title="测活"
                aria-label={`测活 ${site.name}`}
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
              >
                <Edit3 className="h-3.5 w-3.5" />
              </Button>
              <a
                href={site.url}
                target="_blank"
                rel="noreferrer"
                title="打开站点"
                aria-label={`在新标签页打开 ${site.name}`}
                className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/50"
              >
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
              <Button
                size="icon-sm"
                variant="ghost"
                onClick={onDelete}
                title="删除"
                aria-label={`删除 ${site.name}`}
                className="hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)]"
              >
                <Trash2 className="h-3.5 w-3.5" />
              </Button>
            </div>
          )}
        </div>

        {/* 移动端 / 触屏设备常显操作行（热区 40px） */}
        {!sortMode && (
          <div
            onClick={e => e.stopPropagation()}
            className="sm:hidden [@media(hover:none)]:!flex px-2 py-1 bg-[var(--surface-recessed)] border-t border-[var(--mp-hairline)] flex items-center justify-end gap-1"
          >
            <Button
              size="icon"
              variant="ghost"
              loading={testing}
              onClick={onTest}
              title="测活"
              aria-label={`测活 ${site.name}`}
              className="h-10 w-10"
            >
              <Activity className="h-4 w-4" />
            </Button>
            {!isPublic && (
              <Button
                size="icon"
                variant="ghost"
                loading={syncing}
                onClick={onSync}
                title="同步"
                aria-label={`刷新 ${site.name} 站点数据`}
                className="h-10 w-10"
              >
                <RefreshCw className="h-4 w-4" />
              </Button>
            )}
            <Button
              size="icon"
              variant="ghost"
              onClick={onEdit}
              title="编辑"
              aria-label={`编辑 ${site.name}`}
              className="h-10 w-10"
            >
              <Edit3 className="h-4 w-4" />
            </Button>
            <a
              href={site.url}
              target="_blank"
              rel="noreferrer"
              title="打开站点"
              aria-label={`在新标签页打开 ${site.name}`}
              className="h-10 w-10 rounded-md inline-flex items-center justify-center text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] transition-colors"
            >
              <ExternalLink className="h-4 w-4" />
            </a>
            <Button
              size="icon"
              variant="ghost"
              onClick={onDelete}
              title="删除"
              aria-label={`删除 ${site.name}`}
              className="h-10 w-10 text-[var(--status-err)]"
            >
              <Trash2 className="h-4 w-4" />
            </Button>
          </div>
        )}
      </div>
    </div>
  )
}
