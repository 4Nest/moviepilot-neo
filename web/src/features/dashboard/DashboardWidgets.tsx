import React, { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import {
  Activity,
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  BookText,
  CalendarDays,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  Clock,
  Cloud,
  Cpu,
  Database,
  Download,
  Film,
  FlaskConical,
  FolderOpen,
  ListVideo,
  HardDrive,
  ImageOff,
  Loader2,
  MemoryStick,
  Network,
  Play,
  RefreshCw,
  ScanText,
  ScrollText,
  Server,
  ShieldCheck,
  Sparkles,
  Tv,
  Upload,
  Users,
  Wifi,
  XCircle,
  Zap,
} from 'lucide-react'
import type { ActiveShortcutModal } from '@/app/ShortcutModals'
import {
  Badge,
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  ProgressiveGrid,
  Skeleton,
  StatusDot,
  Well,
  cn,
  formatBytes,
  formatDuration,
  formatRelativeTime,
  formatSpeed,
  formatTimeMs,
  toast,
} from '@/design-system'
import { formatCloudChannelLabel, formatGenreName, formatMediaTypeLabel } from '@/lib/displayLabels'
import { formatPercentSafe, type NormalizedNeoWarpMetrics } from '@/lib/formatMetrics'
import { resolveCloud115AvatarUrl, resolveMediaImageUrl } from '@/lib/mediaImage'
import type {
  Cloud115AccountInfo,
  CloudGuardStatus,
  DownloaderInfo,
  MediaItem,
  MediaStatistic,
  StorageStat,
  SubscribeCalendarEpisode,
  SubscribeCalendarItem,
  SubscribeItem,
  TransferHistoryItem,
} from '@/lib/api/types'
import { buildMediaDetailHref } from '@/features/discover/MediaCard'

export interface MediaServerLatestItem {
  id?: string | number
  server?: string
  type?: string
  title?: string
  name?: string
  subtitle?: string
  year?: string | number
  tmdbid?: number
  tmdb_id?: number
  image?: string
  poster_path?: string
  poster?: string
  vote_average?: number
  season?: number | string
  episode?: number | string
  link?: string
}

export interface MediaServerPlayingItem extends MediaServerLatestItem {
  backdrop_image?: string
  backdrop_path?: string
  user_name?: string
  user?: string
  percent?: number
  progress?: number
}

export interface MediaServerLibraryItem {
  id?: string | number
  server?: string
  name?: string
  title?: string
  type?: string
  image?: string
  image_list?: string[]
  item_count?: number
  path?: string | string[]
  link?: string
}

export interface DashboardScheduleItem {
  id: string
  name: string
  provider?: string
  status?: string
  next_run?: string
}

export interface DashboardSystemPayload {
  version?: string
  go_version?: string
  os?: string
  arch?: string
  hostname?: string
  cpu_count?: number
  goroutines?: number
  uptime_seconds?: number
  memory_alloc?: number
}

export interface DashboardMemoryPayload {
  process_memory?: number
  process_sys?: number
  memory_usage?: number
  memory_available?: number
  memory_total?: number
}

function normalizeServerMediaType(raw?: unknown): '电影' | '剧集' | '其他' {
  const s = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (s === 'movie' || s === 'movies' || raw === '电影') return '电影'
  if (s === 'tv' || s === 'series' || s === 'tvshows' || s === 'episode' || raw === '电视剧') return '剧集'
  return '其他'
}

function getSafeExternalLink(raw?: unknown): string {
  if (typeof raw !== 'string') return ''
  const trimmed = raw.trim()
  if (/^https?:\/\//i.test(trimmed)) return trimmed
  return ''
}

function resolveServerItemDetailRoute(item: MediaServerLatestItem): string {
  const tmdb = item.tmdbid || item.tmdb_id
  const mediaType = normalizeServerMediaType(item.type) === '剧集' ? '电视剧' : '电影'
  if (tmdb && Number(tmdb) > 0) {
    return `/media/${encodeURIComponent(`tmdb:${tmdb}`)}?type=${encodeURIComponent(mediaType)}`
  }
  const title = typeof item.title === 'string' && item.title.trim() ? item.title.trim() : typeof item.name === 'string' ? item.name.trim() : ''
  return `/resource?keyword=${encodeURIComponent(title)}&area=title`
}

function extractWidgetErrorMessage(error: unknown): string {
  if (error instanceof Error && error.message.trim()) return error.message.trim()
  if (typeof error === 'string' && error.trim()) return error.trim()
  return '无法获取数据，请检查服务连接后重试'
}

export interface WidgetQueryStateProps {
  error?: unknown
  onRetry?: () => void
  retrying?: boolean
}

/** 统一 Dashboard 卡片外壳（对齐旧版 head 14px 16px 8px / body 4px 16px 14px，内置统一错误与重试态） */
export function DashboardCard({
  title,
  append,
  className,
  bodyClassName,
  error,
  errorTitle,
  onRetry,
  retrying = false,
  children,
}: {
  title: string
  append?: React.ReactNode
  className?: string
  bodyClassName?: string
  error?: unknown
  errorTitle?: string
  onRetry?: () => void
  retrying?: boolean
  children: React.ReactNode
}) {
  const hasError = Boolean(error)
  return (
    <section className={cn('mp-card flex flex-col overflow-hidden h-full min-h-0', className)}>
      <header className="px-4 pt-[14px] pb-[8px] flex items-center justify-between gap-2 shrink-0">
        <h2 className="text-[13.5px] font-semibold leading-[1.35] text-[var(--fg-primary)] truncate">{title}</h2>
        {append && <div className="flex items-center gap-1.5 shrink-0">{append}</div>}
      </header>
      <div className={cn('px-4 pt-[4px] pb-[14px] flex-1 min-h-0 flex flex-col overflow-y-auto', bodyClassName)}>
        {hasError ? (
          <div
            role="alert"
            className="flex-1 flex flex-col items-center justify-center gap-2 py-4 text-center"
          >
            <span className="h-8 w-8 rounded-[9px] bg-[var(--status-err-soft)] text-[var(--status-err)] inline-flex items-center justify-center">
              <AlertTriangle className="h-4 w-4" />
            </span>
            <div className="space-y-0.5 max-w-[260px]">
              <div className="text-xs font-semibold text-[var(--fg-primary)]">
                {errorTitle || `${title}加载失败`}
              </div>
              <p className="text-xs text-[var(--fg-muted)] break-words line-clamp-2">
                {extractWidgetErrorMessage(error)}
              </p>
            </div>
            {onRetry && (
              <Button size="xs" variant="secondary" loading={retrying} onClick={onRetry}>
                {!retrying && <RefreshCw className="h-3 w-3" />}
                重试
              </Button>
            )}
          </div>
        ) : (
          children
        )}
      </div>
    </section>
  )
}

/* ==================== 0. 顶部运行态势带 (OpsStatusStrip) ==================== */
export interface OpsStatusStripProps {
  dl?: DownloaderInfo
  activeSubCount: number
  totalSubCount: number
  activeDownloadCount: number
  failedSiteCount: number
  cloud115IssueLabel?: string | null
  storage?: StorageStat
  cloud115?: { total?: number; available?: number; used?: number } | null
  loading?: boolean
}

/** 仪表板首屏顶部的单行紧凑运行态势带：速率 · 活跃任务 · 异常告警 · 存储水位 */
export function OpsStatusStrip({
  dl,
  activeSubCount,
  totalSubCount,
  activeDownloadCount,
  failedSiteCount,
  cloud115IssueLabel,
  storage,
  cloud115,
  loading = false,
}: OpsStatusStripProps) {
  const upSpeed = dl?.upload_speed ?? 0
  const downSpeed = dl?.download_speed ?? 0
  const cloudAlertCount = cloud115IssueLabel ? 1 : 0
  const alertCount = failedSiteCount + cloudAlertCount
  const alertTarget = failedSiteCount > 0 ? '/sites' : cloudAlertCount > 0 ? '/cloud' : '/sites'

  const localTotal = storage?.total_storage || 0
  const localUsed = storage?.used_storage || 0
  const localPct = localTotal > 0 ? Math.min(100, Math.max(0, (localUsed / localTotal) * 100)) : null

  const cTotal = storage?.cloud115_total || cloud115?.total || 0
  const cUsed =
    storage?.cloud115_used !== undefined
      ? storage.cloud115_used
      : cTotal > 0 && typeof cloud115?.used === 'number'
        ? cloud115.used
        : cTotal > 0 && typeof cloud115?.available === 'number'
          ? Math.max(0, cTotal - cloud115.available)
          : 0
  const cPct = cTotal > 0 ? Math.min(100, Math.max(0, (cUsed / cTotal) * 100)) : null

  const alertSummary = useMemo(() => {
    if (alertCount === 0) return '站点与 115 通道正常'
    const parts: string[] = []
    if (failedSiteCount > 0) parts.push(`${failedSiteCount} 站点异常`)
    if (cloud115IssueLabel) parts.push(cloud115IssueLabel)
    return parts.join(' · ')
  }, [alertCount, failedSiteCount, cloud115IssueLabel])

  return (
    <section
      aria-label="运行态势"
      className="mp-card px-3 py-2 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-1.5 sm:gap-2 lg:gap-0 lg:divide-x lg:divide-[var(--mp-hairline)]"
    >
      {/* 1. 实时上下行速率 */}
      <Link
        to="/downloads"
        className="group flex items-center gap-2.5 px-1.5 lg:pr-3 py-1 rounded-[8px] lg:rounded-none hover:bg-[var(--tile-hover-bg)] lg:hover:bg-transparent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)] transition-colors min-w-0"
      >
        <span className="h-8 w-8 rounded-[8px] bg-[var(--accent-soft)] text-[var(--accent-text)] flex items-center justify-center shrink-0">
          <Activity className="h-4 w-4" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="text-[11px] font-medium text-[var(--fg-muted)] leading-tight">实时速率</div>
          <div className="mt-0.5 flex items-center flex-wrap gap-x-1.5 gap-y-0.5 text-[13px] font-semibold tabular-nums text-[var(--fg-primary)]">
            <span className="inline-flex items-center gap-0.5 text-[var(--status-info)] whitespace-nowrap">
              <ArrowUp className="h-3 w-3 shrink-0" />
              {formatSpeed(upSpeed)}
            </span>
            <span className="text-[var(--fg-muted)]">/</span>
            <span className="inline-flex items-center gap-0.5 whitespace-nowrap">
              <ArrowDown className="h-3 w-3 shrink-0 text-[var(--accent-text)]" />
              {formatSpeed(downSpeed)}
            </span>
          </div>
        </div>
      </Link>

      {/* 2. 活跃订阅 / 在途下载 */}
      <div className="flex items-center gap-2.5 px-1.5 lg:px-3 py-1 rounded-[8px] lg:rounded-none min-w-0">
        <span className="h-8 w-8 rounded-[8px] bg-[var(--status-info-soft)] text-[var(--status-info)] flex items-center justify-center shrink-0">
          <Download className="h-4 w-4" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="text-[11px] font-medium text-[var(--fg-muted)] leading-tight">活跃任务</div>
          <div className="mt-0.5 flex items-center flex-wrap gap-x-1.5 gap-y-0.5 text-[13px] font-semibold tabular-nums text-[var(--fg-primary)]">
            <Link
              to="/subscribe"
              className="mp-touch-target inline-flex items-center hover:text-[var(--accent-text)] transition-colors whitespace-nowrap"
              title={`共 ${totalSubCount} 条订阅`}
            >
              {loading ? '—' : `${activeSubCount} 活跃订阅`}
            </Link>
            <span className="text-[var(--fg-muted)]">·</span>
            <Link
              to="/downloads"
              className="mp-touch-target inline-flex items-center hover:text-[var(--accent-text)] transition-colors whitespace-nowrap"
            >
              {loading ? '—' : `${activeDownloadCount} 在途下载`}
            </Link>
          </div>
        </div>
      </div>

      {/* 3. 异常告警计数 */}
      <Link
        to={alertTarget}
        className="group flex items-center gap-2.5 px-1.5 lg:px-3 py-1 rounded-[8px] lg:rounded-none hover:bg-[var(--tile-hover-bg)] lg:hover:bg-transparent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)] transition-colors min-w-0"
      >
        <span
          className={cn(
            'h-8 w-8 rounded-[8px] flex items-center justify-center shrink-0',
            alertCount > 0
              ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
              : 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
          )}
        >
          {alertCount > 0 ? <AlertTriangle className="h-4 w-4" /> : <ShieldCheck className="h-4 w-4" />}
        </span>
        <div className="min-w-0 flex-1">
          <div className="text-[11px] font-medium text-[var(--fg-muted)] leading-tight">异常告警</div>
          <div className="mt-0.5 flex items-center gap-1.5 text-[13px] font-semibold tabular-nums truncate">
            <span className={alertCount > 0 ? 'text-[var(--status-err)] shrink-0' : 'text-[var(--status-ok)] shrink-0'}>
              {alertCount} 项
            </span>
            <span className="text-[12px] font-normal text-[var(--fg-secondary)] truncate">{alertSummary}</span>
          </div>
        </div>
      </Link>

      {/* 4. 存储水位 */}
      <Link
        to="/files"
        className="group flex items-center gap-2.5 px-1.5 lg:pl-3 py-1 rounded-[8px] lg:rounded-none hover:bg-[var(--tile-hover-bg)] lg:hover:bg-transparent focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)] transition-colors min-w-0"
      >
        <span
          className={cn(
            'h-8 w-8 rounded-[8px] flex items-center justify-center shrink-0',
            localPct !== null && localPct > 90
              ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
              : localPct !== null && localPct > 80
                ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                : 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
          )}
        >
          <HardDrive className="h-4 w-4" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="text-[11px] font-medium text-[var(--fg-muted)] leading-tight">存储水位</div>
          <div className="mt-0.5 flex items-center flex-wrap gap-x-1.5 gap-y-0.5 text-[13px] font-semibold tabular-nums text-[var(--fg-primary)]">
            <span className="whitespace-nowrap">本地 {localPct !== null ? `${localPct.toFixed(1)}%` : '—'}</span>
            {cPct !== null && (
              <>
                <span className="text-[var(--fg-muted)] font-sans">·</span>
                <span className="text-[var(--fg-secondary)] whitespace-nowrap">115 {cPct.toFixed(1)}%</span>
              </>
            )}
          </div>
        </div>
      </Link>
    </section>
  )
}

/* ==================== 1. 存储空间 (storage) ==================== */
export function StorageWidget({
  storage,
  cloud115,
  hideCloud115Summary = false,
  loading,
  error,
  onRetry,
  retrying,
}: {
  storage?: StorageStat
  cloud115?: { total?: number; available?: number } | null
  hideCloud115Summary?: boolean
  loading: boolean
} & WidgetQueryStateProps) {
  const localTotal = storage?.total_storage || 0
  const localUsed = storage?.used_storage || 0
  const localPct = localTotal > 0 ? Math.min(100, Math.max(0, (localUsed / localTotal) * 100)) : 0

  const cTotal = storage?.cloud115_total || cloud115?.total || 0
  const cUsed =
    storage?.cloud115_used !== undefined
      ? storage.cloud115_used
      : cTotal > 0 && typeof cloud115?.available === 'number'
        ? Math.max(0, cTotal - cloud115.available)
        : 0
  const cPct = cTotal > 0 ? Math.min(100, Math.max(0, (cUsed / cTotal) * 100)) : 0

  return (
    <DashboardCard
      title="存储空间"
      className="h-full min-h-[148px]"
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <Link
          to="/files"
          className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-0.5 transition-colors"
        >
          文件 <ArrowUpRight className="h-3 w-3" />
        </Link>
      }
    >
      {loading ? (
        <div className="space-y-3 my-auto">
          <Skeleton className="h-7 w-32" />
          <Skeleton className="h-4 w-48" />
          <Skeleton className="h-2 w-full" />
        </div>
      ) : (
        <div className="flex-1 flex flex-col justify-between gap-3">
          <div>
            <div className="flex items-baseline justify-between gap-2">
              <div className="text-[22px] font-semibold tracking-[-0.02em] tabular-nums text-[var(--fg-primary)] leading-tight">
                {formatBytes(localTotal)}
              </div>
              <span className="text-[12px] font-medium tabular-nums text-[var(--fg-muted)]">
                剩余 {formatBytes(Math.max(0, localTotal - localUsed))}
              </span>
            </div>
            <div className="mt-1 flex items-center justify-between text-xs text-[var(--fg-secondary)] tabular-nums">
              <span>已使用 {formatBytes(localUsed)}</span>
              <span className="font-medium">{localPct.toFixed(1)}%</span>
            </div>
            <div className="mt-2 h-[6px] w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
              <div
                className={cn(
                  'h-full rounded-full transition-all duration-300',
                  localPct > 90
                    ? 'bg-[var(--status-err)]'
                    : localPct > 80
                      ? 'bg-[var(--status-warn)]'
                      : 'bg-[var(--accent-primary)]',
                )}
                style={{ width: `${localPct}%` }}
              />
            </div>
          </div>

          {!hideCloud115Summary && cTotal > 0 && (
            <div className="pt-2.5 border-t border-[var(--mp-hairline)] space-y-1.5">
              <div className="flex items-center justify-between text-[12px] tabular-nums">
                <span className="inline-flex items-center gap-1.5 text-[var(--fg-secondary)] font-medium">
                  <Cloud className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                  115 云盘
                </span>
                <span className="text-[var(--fg-muted)] tabular-nums">
                  {formatBytes(cUsed)} / {formatBytes(cTotal)}
                </span>
              </div>
              <div className="h-[5px] w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
                <div
                  className="h-full rounded-full bg-[var(--status-ok)] transition-all duration-300"
                  style={{ width: `${cPct}%` }}
                />
              </div>
            </div>
          )}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 1.5 115 网盘专属概览卡 (cloud115) ==================== */
function parseCooldownEndMs(raw?: string | null): number | null {
  if (!raw || typeof raw !== 'string') return null
  const trimmed = raw.trim()
  if (!trimmed) return null
  if (/^\d+$/.test(trimmed)) {
    const num = Number(trimmed)
    if (!Number.isFinite(num) || num <= 0) return null
    return num < 1e12 ? num * 1000 : num
  }
  const ms = Date.parse(trimmed)
  return Number.isNaN(ms) ? null : ms
}

function formatCooldownRemaining(endMs: number | null, nowMs: number): string {
  if (endMs === null) return ''
  const diffSec = Math.ceil((endMs - nowMs) / 1000)
  if (diffSec <= 0) return '即将恢复'
  const hours = Math.floor(diffSec / 3600)
  const mins = Math.floor((diffSec % 3600) / 60)
  const secs = diffSec % 60
  if (hours > 0) return `剩余 ${hours}h ${String(mins).padStart(2, '0')}m`
  return `剩余 ${String(mins).padStart(2, '0')}:${String(secs).padStart(2, '0')}`
}

function getCloudChannelHint(label: string): string {
  if (label === '双通道') {
    return '双通道：同时启用 OpenAPI（目录同步与直链）和 Cookie（离线与补全），自动分流降低 429 风控风险'
  }
  if (label === 'OpenAPI') {
    return 'OpenAPI：115 官方开放接口通道，稳定性高、触发风控概率低'
  }
  if (label === 'Cookie') {
    return 'Cookie：网页端会话通道，用于补充开放接口之外的能力'
  }
  return `当前活跃通道：${label}`
}

export function Cloud115Widget({
  account,
  guard,
  loading,
  error,
  guardError,
  onRetry,
  retrying,
}: {
  account?: Cloud115AccountInfo | null
  guard?: (Partial<CloudGuardStatus> & { tripped?: boolean; reason?: string; cooldown_end?: string }) | null
  loading: boolean
  guardError?: unknown
} & WidgetQueryStateProps) {
  const [avatarErr, setAvatarErr] = useState(false)
  const effectiveAccount = account?.configured ? account : guard?.account || account
  const configured = Boolean(
    effectiveAccount?.configured ||
      effectiveAccount?.user_name ||
      effectiveAccount?.user_id ||
      (effectiveAccount?.total || 0) > 0,
  )

  const total = effectiveAccount?.total || 0
  const used =
    effectiveAccount?.used !== undefined
      ? effectiveAccount.used
      : total > 0 && typeof effectiveAccount?.available === 'number'
        ? Math.max(0, total - effectiveAccount.available)
        : 0
  const available =
    typeof effectiveAccount?.available === 'number'
      ? effectiveAccount.available
      : Math.max(0, total - used)
  const pct = total > 0 ? Math.min(100, Math.max(0, (used / total) * 100)) : 0

  const isCooldown = Boolean(
    configured &&
      (guard?.tripped || guard?.state === 'cooldown' || guard?.state === 'openapi_cooldown'),
  )
  const guardState = !configured
    ? 'idle'
    : isCooldown
      ? 'cooldown'
      : guard?.state === 'degraded'
        ? 'degraded'
        : guardError
          ? 'degraded'
          : 'healthy'
  const guardDotStatus =
    guardState === 'healthy' ? 'ok' : guardState === 'cooldown' ? 'err' : guardState === 'degraded' ? 'warn' : 'idle'
  const guardLabel =
    guardState === 'healthy'
      ? '正常'
      : guardState === 'cooldown'
        ? '429 冷却'
        : guardError && !guard
          ? '风控未知'
          : guardState === 'degraded'
            ? '降级'
            : '未连接'

  const cooldownEndMs = useMemo(
    () => parseCooldownEndMs(guard?.cooldown_end || guard?.cooldown_until || null),
    [guard?.cooldown_end, guard?.cooldown_until],
  )
  const [nowMs, setNowMs] = useState(() => Date.now())

  useEffect(() => {
    if (!isCooldown || cooldownEndMs === null) return
    setNowMs(Date.now())
    if (cooldownEndMs <= Date.now()) return
    const timer = window.setInterval(() => {
      const current = Date.now()
      setNowMs(current)
      if (current >= cooldownEndMs) {
        window.clearInterval(timer)
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [isCooldown, cooldownEndMs])

  const cooldownRemainingText = isCooldown ? formatCooldownRemaining(cooldownEndMs, nowMs) : ''

  const expireText = (() => {
    const raw = effectiveAccount?.vip_expire
    if (typeof raw !== 'number' || !Number.isFinite(raw) || raw <= 0) return ''
    const date = new Date(raw * 1000)
    return Number.isNaN(date.getTime()) ? '' : date.toLocaleDateString('zh-CN')
  })()

  const channelLabel =
    effectiveAccount?.has_openapi && effectiveAccount?.has_cookie
      ? '双通道'
      : effectiveAccount?.has_openapi
        ? 'OpenAPI'
        : effectiveAccount?.has_cookie
          ? 'Cookie'
          : guard?.active_channel
            ? formatCloudChannelLabel(guard.active_channel)
            : ''

  // 主账号与风控接口报错且本地无可用账号数据时，展示错误重试态而非误报「尚未连接」
  const cardError = !configured && (error || guardError) ? error || guardError : null

  return (
    <DashboardCard
      title="115 网盘"
      className="h-full min-h-[168px]"
      error={cardError}
      errorTitle="115 网盘状态加载失败"
      onRetry={onRetry}
      retrying={retrying}
      append={
        <div className="flex items-center gap-2.5">
          {!cardError && <StatusDot status={guardDotStatus} pulse={guardState === 'cooldown'} label={guardLabel} />}
          <Link
            to="/cloud"
            className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-0.5 transition-colors"
          >
            工作台 <ArrowUpRight className="h-3 w-3" />
          </Link>
        </div>
      }
    >
      {loading ? (
        <div className="space-y-3 my-auto">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-5 w-40" />
          <Skeleton className="h-2 w-full" />
        </div>
      ) : !configured ? (
        <div className="flex-1 flex flex-col items-center justify-center gap-2 py-4 text-center">
          <span className="h-9 w-9 rounded-xl bg-[var(--status-info-soft)] text-[var(--status-info)] flex items-center justify-center">
            <Cloud className="h-4 w-4" />
          </span>
          <div className="text-xs font-medium text-[var(--fg-secondary)]">尚未连接 115 网盘</div>
          <Link
            to="/cloud"
            className="mp-touch-target inline-flex items-center text-[12px] font-medium text-[var(--accent-text)] hover:underline"
          >
            前往云盘工作台扫码授权
          </Link>
        </div>
      ) : (
        <div className="flex-1 flex flex-col justify-between gap-3">
          {/* 账号摘要（敏感信息包裹 mp-privacy / mp-privacy-media） */}
          <div className="flex items-center justify-between gap-2.5 min-w-0">
            <div className="flex items-center gap-2.5 min-w-0">
              <div className="h-9 w-9 rounded-full overflow-hidden border border-[var(--border-subtle)] bg-[var(--status-info-soft)] text-[var(--status-info)] flex items-center justify-center shrink-0">
                {effectiveAccount?.avatar && !avatarErr ? (
                  <img
                    src={resolveCloud115AvatarUrl(effectiveAccount.avatar) || effectiveAccount.avatar}
                    alt={effectiveAccount.user_name || '115'}
                    loading="lazy"
                    decoding="async"
                    onError={() => setAvatarErr(true)}
                    className="h-full w-full object-cover mp-privacy-media"
                  />
                ) : (
                  <Cloud className="h-4 w-4" />
                )}
              </div>
              <div className="min-w-0">
                <div className="flex items-center gap-1.5 flex-wrap">
                  <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate mp-privacy">
                    {effectiveAccount?.user_name || '115 账号'}
                  </span>
                  {effectiveAccount?.vip_level && <Badge tone="info">{effectiveAccount.vip_level}</Badge>}
                </div>
                <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate tabular-nums">
                  {effectiveAccount?.user_id && <span className="mp-privacy">UID {effectiveAccount.user_id}</span>}
                  {effectiveAccount?.user_id && expireText ? ' · ' : ''}
                  {expireText && <span className="mp-privacy">至 {expireText}</span>}
                  {!effectiveAccount?.user_id && !expireText && '已授权连接'}
                </div>
              </div>
            </div>
            {channelLabel && (
              <Badge
                tone="neutral"
                title={getCloudChannelHint(channelLabel)}
                className="shrink-0 cursor-help"
              >
                {channelLabel}
              </Badge>
            )}
          </div>

          {/* 空间容量进度 */}
          {total > 0 && (
            <div className="space-y-1.5">
              <div className="flex items-baseline justify-between gap-2 tabular-nums">
                <div className="text-[18px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)] leading-tight">
                  {effectiveAccount?.total_format || formatBytes(total)}
                </div>
                <span className="text-[12px] text-[var(--fg-muted)]">
                  剩余 {effectiveAccount?.remain_format || formatBytes(available)}
                </span>
              </div>
              <div className="h-[6px] w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
                <div
                  className={cn(
                    'h-full rounded-full transition-all duration-300',
                    pct > 90
                      ? 'bg-[var(--status-err)]'
                      : pct > 75
                        ? 'bg-[var(--status-warn)]'
                        : 'bg-[var(--status-ok)]',
                  )}
                  style={{ width: `${pct}%` }}
                />
              </div>
              <div className="flex items-center justify-between text-[12px] text-[var(--fg-secondary)] tabular-nums">
                <span>已用 {effectiveAccount?.used_format || formatBytes(used)}</span>
                <span className="font-medium">{pct.toFixed(1)}%</span>
              </div>
            </div>
          )}

          {/* 429 风控冷却横幅：展示原因、实时倒计时与前往云盘处理入口 */}
          {guardState === 'cooldown' ? (
            <div
              role="alert"
              className="rounded-[9px] bg-[var(--status-err-soft)] px-2.5 py-2 flex items-center justify-between gap-2 text-[11px] text-[var(--status-err)]"
            >
              <div className="flex items-center gap-1.5 min-w-0">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span className="truncate font-medium">
                  {guard?.reason || '429 风控冷却保护中'}
                </span>
                {cooldownRemainingText && (
                  <span
                    data-testid="cloud115-cooldown-countdown"
                    className="shrink-0 font-semibold tabular-nums px-1.5 py-0.5 rounded-[5px] bg-[var(--bg-surface)]/45"
                  >
                    {cooldownRemainingText}
                  </span>
                )}
              </div>
              <Link
                to="/cloud"
                className="mp-touch-target shrink-0 inline-flex items-center gap-0.5 font-semibold hover:underline whitespace-nowrap focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] rounded-[4px]"
              >
                前往云盘处理
                <ArrowUpRight className="h-3 w-3" />
              </Link>
            </div>
          ) : guardError ? (
            <div className="rounded-[9px] bg-[var(--status-warn-soft)] px-2.5 py-1.5 flex items-center justify-between gap-2 text-[11px] text-[var(--status-warn)]">
              <span className="inline-flex items-center gap-1.5 truncate">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                <span className="truncate">风控状态获取失败</span>
              </span>
              {onRetry && (
                <button
                  type="button"
                  onClick={onRetry}
                  className="mp-touch-target shrink-0 font-medium hover:underline cursor-pointer"
                >
                  重试
                </button>
              )}
            </div>
          ) : null}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 2. 媒体统计 (mediaStatistic) ==================== */
export function MediaStatisticWidget({
  stat,
  loading,
  error,
  onRetry,
  retrying,
}: { stat?: MediaStatistic; loading: boolean } & WidgetQueryStateProps) {
  const cells = [
    {
      label: '电影',
      value: stat?.movie_count ?? 0,
      monthDelta: stat?.movie_count_month,
      icon: Film,
      iconBox: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
    },
    {
      label: '剧集',
      value: stat?.tv_count ?? 0,
      monthDelta: stat?.tv_count_month,
      icon: Tv,
      iconBox: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
    },
    {
      label: '集数',
      value: stat?.episode_count ?? null,
      monthDelta: stat?.episode_count_month,
      icon: ListVideo,
      iconBox: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
    },
    {
      label: '用户',
      value: stat?.user_count ?? 0,
      monthDelta: undefined,
      icon: Users,
      iconBox: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
    },
  ]

  return (
    <DashboardCard
      title="媒体统计"
      className="h-full min-h-[148px]"
      error={error}
      onRetry={onRetry}
      retrying={retrying}
    >
      {loading ? (
        <div className="grid grid-cols-2 md:grid-cols-4 gap-3 my-auto">
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-16 w-full" />
          ))}
        </div>
      ) : (
        <div className="my-auto grid grid-cols-2 md:grid-cols-4 gap-2.5 md:gap-0 md:divide-x md:divide-[var(--mp-hairline)]">
          {cells.map((cell, idx) => {
            const Icon = cell.icon
            return (
              <div
                key={cell.label}
                className={cn(
                  'flex items-center gap-3 rounded-[10px] md:rounded-none bg-[var(--surface-recessed)] md:bg-transparent p-3 md:py-2',
                  idx === 0 ? 'md:pr-4 md:pl-0' : idx === cells.length - 1 ? 'md:pl-4 md:pr-0' : 'md:px-4',
                )}
              >
                <span className={cn('h-9 w-9 rounded-[9px] flex items-center justify-center shrink-0', cell.iconBox)}>
                  <Icon className="h-[18px] w-[18px]" />
                </span>
                <div className="min-w-0">
                  <div className="text-[12px] text-[var(--fg-muted)] leading-4">{cell.label}</div>
                  <div className="mt-0.5 text-[22px] font-semibold tracking-[-0.02em] tabular-nums text-[var(--fg-primary)] leading-7">
                    {cell.value === null ? '—' : cell.value.toLocaleString()}
                  </div>
                  <div className="text-[12px] tabular-nums leading-4 min-h-[16px]">
                    {cell.value === null ? (
                      <span className="text-[var(--fg-muted)]">暂未统计</span>
                    ) : typeof cell.monthDelta === 'number' && cell.monthDelta > 0 ? (
                      <span className="text-[var(--status-ok)]">+{cell.monthDelta} 本月</span>
                    ) : (
                      <span className="text-[var(--fg-muted)]">&nbsp;</span>
                    )}
                  </div>
                </div>
              </div>
            )
          })}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 3. 2:1 宽银幕轮播 Hero (mediaRecommend) ==================== */
export const DASHBOARD_RECOMMEND_SOURCES = [
  { id: 'recommend/tmdb_trending', label: '热门趋势', fallbackSource: 'tmdb' as const },
  { id: 'recommend/tmdb_movies', label: 'TMDB 电影', fallbackSource: 'tmdb' as const },
  { id: 'recommend/tmdb_tvs', label: 'TMDB 剧集', fallbackSource: 'tmdb' as const },
  { id: 'recommend/douban_movie_hot', label: '豆瓣热门电影', fallbackSource: 'douban' as const },
  { id: 'recommend/douban_tv_hot', label: '豆瓣热门剧集', fallbackSource: 'douban' as const },
] as const

export function MediaRecommendHeroWidget({
  items,
  loading,
  fetching = false,
  error = false,
  hasCustomHeight = false,
  sourcePath,
  onChangeSource,
  onRetry,
}: {
  items: MediaItem[]
  loading: boolean
  fetching?: boolean
  error?: boolean
  hasCustomHeight?: boolean
  sourcePath: string
  onChangeSource: (path: string) => void
  onRetry?: () => void
}) {
  const slides = useMemo(() => {
    const valid = items.filter(it => Boolean(it.title && (it.backdrop_path || it.poster_path)))
    const withBackdrop = valid.filter(it => Boolean(it.backdrop_path))
    const posterOnly = valid.filter(it => !it.backdrop_path)
    return [...withBackdrop, ...posterOnly].slice(0, 5)
  }, [items])

  const [activeIndex, setActiveIndex] = useState(0)
  const [paused, setPaused] = useState(false)
  const [menuOpen, setMenuOpen] = useState(false)
  const [prefersReducedMotion, setPrefersReducedMotion] = useState(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches
  })
  const [imgStage, setImgStage] = useState<Record<string, 'backdrop' | 'poster' | 'failed'>>({})
  const touchStartX = useRef<number | null>(null)

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(prefers-reduced-motion: reduce)')
    setPrefersReducedMotion(mq.matches)
    const onChange = (ev: MediaQueryListEvent) => setPrefersReducedMotion(ev.matches)
    mq.addEventListener?.('change', onChange)
    return () => mq.removeEventListener?.('change', onChange)
  }, [])

  const slideSignature = useMemo(
    () => slides.map(s => `${s.tmdb_id || s.douban_id || s.title || ''}`).join('|'),
    [slides],
  )

  useEffect(() => {
    setActiveIndex(0)
  }, [sourcePath, slideSignature])

  const safeIndex = slides.length > 0 ? activeIndex % slides.length : 0

  useEffect(() => {
    if (paused || menuOpen || prefersReducedMotion || slides.length < 2) return
    const timer = window.setInterval(() => {
      setActiveIndex(prev => (prev + 1) % slides.length)
    }, 8000)
    return () => window.clearInterval(timer)
  }, [paused, menuOpen, prefersReducedMotion, slides.length])

  const active = slides[safeIndex]
  const currentSource =
    DASHBOARD_RECOMMEND_SOURCES.find(s => s.id === sourcePath) || DASHBOARD_RECOMMEND_SOURCES[0]

  const detailHref = active ? buildMediaDetailHref(active, currentSource.fallbackSource) : '/discover'

  const getSlideKey = (item: MediaItem, idx: number) =>
    `${sourcePath}-${item.tmdb_id || item.douban_id || item.bangumi_id || item.title || idx}-${idx}`

  const resolveSlideImg = (item: MediaItem, key: string): string => {
    const stage = imgStage[key] || (item.backdrop_path ? 'backdrop' : 'poster')
    if (stage === 'failed') return ''
    if (stage === 'backdrop' && item.backdrop_path) {
      return resolveMediaImageUrl(item.backdrop_path, 'original') || ''
    }
    if (item.poster_path) {
      return resolveMediaImageUrl(item.poster_path, 'w780') || ''
    }
    return ''
  }

  const handleSlideImgError = (item: MediaItem, key: string) => {
    setImgStage(prev => {
      const cur = prev[key] || (item.backdrop_path ? 'backdrop' : 'poster')
      if (cur === 'backdrop' && item.poster_path) {
        return { ...prev, [key]: 'poster' }
      }
      return { ...prev, [key]: 'failed' }
    })
  }

  return (
    <section
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      onFocus={() => setPaused(true)}
      onBlur={e => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
          setPaused(false)
        }
      }}
      onTouchStart={e => {
        touchStartX.current = e.changedTouches[0]?.clientX ?? null
      }}
      onTouchEnd={e => {
        if (touchStartX.current === null || slides.length < 2) return
        const dx = (e.changedTouches[0]?.clientX ?? touchStartX.current) - touchStartX.current
        touchStartX.current = null
        if (Math.abs(dx) < 44) return
        setActiveIndex(prev => (dx > 0 ? (prev - 1 + slides.length) % slides.length : (prev + 1) % slides.length))
      }}
      className={cn(
        'group/hero mp-card w-full min-w-0 relative overflow-hidden bg-[var(--media-stage-bg)] isolate',
        hasCustomHeight
          ? 'h-full min-h-0 flex-1'
          : 'h-full min-h-[260px] flex-1',
      )}
    >
      {/* 顶部悬浮栏：常驻柔和可见，避免打开 Radix 下拉菜单时失去 hover 导致消失 */}
      <div className="absolute top-2.5 inset-x-3.5 z-[4] flex items-center justify-between gap-3 pointer-events-none">
        <span className="inline-flex items-center gap-1.5 h-[28px] px-2.5 rounded-full bg-[var(--media-pill-bg)] border border-white/12 text-[var(--media-stage-fg)] text-[12px] font-semibold">
          <Sparkles className="h-3.5 w-3.5 text-[var(--accent-text)]" />
          <span>推荐媒体</span>
        </span>

        <DropdownMenu open={menuOpen} onOpenChange={setMenuOpen}>
          <DropdownMenuTrigger asChild>
            <button
              type="button"
              onClick={e => e.stopPropagation()}
              className="pointer-events-auto mp-touch-target ml-auto h-[28px] px-2.5 rounded-full bg-[var(--media-pill-bg)] hover:bg-[var(--media-pill-hover-bg)] border border-white/12 text-[var(--media-stage-fg)] text-[12px] font-medium inline-flex items-center gap-1.5 cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2"
            >
              {fetching && <Loader2 className="h-3 w-3 animate-spin text-[var(--accent-text)]" />}
              <span>{currentSource.label}</span>
              <ChevronDown className="h-3.5 w-3.5 opacity-80" />
            </button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {DASHBOARD_RECOMMEND_SOURCES.map(src => (
              <DropdownMenuItem key={src.id} onSelect={() => onChangeSource(src.id)}>
                {src.label}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>

      {loading && slides.length === 0 ? (
        <Skeleton className="w-full h-full min-h-[160px] rounded-none" />
      ) : slides.length === 0 ? (
        <div className="w-full h-full min-h-[160px] flex flex-col items-center justify-center gap-2.5 text-xs text-[var(--fg-muted)] px-4">
          <ImageOff className="h-8 w-8 opacity-60" />
          <span>{error ? '推荐媒体加载失败' : '暂无推荐媒体'}</span>
          {onRetry && (
            <button
              type="button"
              onClick={onRetry}
              className="mt-0.5 h-7 px-3 rounded-full mp-touch-target bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-primary)] inline-flex items-center gap-1.5 text-xs cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2"
            >
              <RefreshCw className="h-3 w-3" /> 重新加载
            </button>
          )}
        </div>
      ) : (
        <>
          {/* 叠层预挂载全部幻灯片背景，丝滑交叉淡入淡出，彻底消除切图闪黑 */}
          {slides.map((item, idx) => {
            const slideKey = getSlideKey(item, idx)
            const isCurrent = idx === safeIndex
            const imgUrl = resolveSlideImg(item, slideKey)
            const isPosterFallback = (imgStage[slideKey] || (item.backdrop_path ? 'backdrop' : 'poster')) === 'poster'
            return (
              <div
                key={slideKey}
                aria-hidden={!isCurrent}
                className={cn(
                  'pointer-events-none absolute inset-0 transition-opacity duration-500 ease-out motion-reduce:transition-none',
                  isCurrent ? 'opacity-100 z-[0]' : 'opacity-0 z-[0]',
                )}
              >
                {imgUrl ? (
                  <img
                    src={imgUrl}
                    alt={item.title || ''}
                    loading={idx === 0 ? 'eager' : 'lazy'}
                    onError={() => handleSlideImgError(item, slideKey)}
                    className={cn(
                      'w-full h-full object-cover',
                      isPosterFallback ? 'object-center' : 'object-top',
                    )}
                  />
                ) : (
                  <div className="w-full h-full [background:var(--media-stage-fallback)]" />
                )}
              </div>
            )
          })}

          {/* 双层暗角遮罩 */}
          <div
            aria-hidden="true"
            className="pointer-events-none absolute inset-0 z-[1]"
            style={{
              background:
                'linear-gradient(180deg, rgba(6,10,18,0.28) 0%, rgba(6,10,18,0.06) 36%, rgba(6,10,18,0.86) 100%), linear-gradient(90deg, rgba(6,10,18,0.62) 0%, rgba(6,10,18,0.22) 48%, transparent 72%)',
            }}
          />

          {/* 单一语义主链接：承载左下标题简介与右下查看详情胶囊，键盘焦点唯一且清晰可见 */}
          <Link
            to={detailHref}
            aria-label={active?.title ? `查看 ${active.title} 详情` : '查看推荐媒体详情'}
            className="group/link absolute inset-0 z-[2] block focus-visible:outline-2 focus-visible:outline-offset-[-3px] focus-visible:outline-[var(--accent-primary)] rounded-[inherit]"
          >
            <div className="absolute left-4 sm:left-[20px] bottom-8 sm:bottom-9 max-w-[calc(100%-32px)] sm:max-w-[min(640px,68%)]">
              <h3 className="text-[18px] sm:text-[21px] font-semibold tracking-[-0.02em] leading-[1.2] text-white [text-shadow:0_2px_16px_rgba(0,0,0,0.82)] line-clamp-1">
                {active?.title}
              </h3>
              <div className="mt-1 text-[12px] font-medium text-white/82 tabular-nums line-clamp-1">
                {[
                  active?.year,
                  active?.type ? formatMediaTypeLabel(active.type) : '',
                  ...(active?.genres?.slice(0, 3).map(formatGenreName) || []),
                ]
                  .filter(Boolean)
                  .join(' · ')}
              </div>
              {active?.overview && (
                <p className="mt-1 text-[12px] leading-[1.45] text-white/78 line-clamp-1 sm:line-clamp-2">
                  {active.overview}
                </p>
              )}
            </div>

            <span
              aria-hidden="true"
              className="hidden sm:inline-flex items-center justify-center gap-1 absolute right-[20px] bottom-9 h-8 px-3.5 rounded-full bg-[var(--media-pill-bg)] group-hover/link:bg-[var(--media-pill-hover-bg)] border border-white/16 text-[var(--media-stage-fg)] text-xs font-medium transition-colors"
            >
              <span>查看详情</span>
              <ChevronRight className="h-3.5 w-3.5" />
            </span>
          </Link>

          {/* 底部 5 条宽热区指示条 + 左右翻页箭（焦点可达） */}
          {slides.length > 1 && (
            <>
              <button
                type="button"
                aria-label="上一条推荐"
                onClick={e => {
                  e.stopPropagation()
                  setActiveIndex(prev => (prev - 1 + slides.length) % slides.length)
                }}
                className="mp-touch-target hidden sm:inline-flex items-center justify-center absolute left-[16px] bottom-[8px] z-[3] h-7 w-7 rounded-full bg-[var(--media-pill-bg)] hover:bg-[var(--media-pill-hover-bg)] border border-white/12 text-[var(--media-stage-fg)] md:opacity-0 md:group-hover/hero:opacity-100 focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2 transition-opacity cursor-pointer"
              >
                <ChevronLeft className="h-4 w-4" />
              </button>

              <div className="absolute bottom-[4px] sm:bottom-[6px] inset-x-[14%] sm:inset-x-[24%] z-[3] flex items-center justify-center gap-1 sm:gap-1.5">
                {slides.map((_, idx) => {
                  const isActive = idx === safeIndex
                  return (
                    <button
                      key={idx}
                      type="button"
                      aria-label={`切换到第 ${idx + 1} 条推荐`}
                      aria-current={isActive ? 'true' : undefined}
                      onClick={e => {
                        e.stopPropagation()
                        setActiveIndex(idx)
                      }}
                      className="group/dot mp-touch-target min-w-6 min-h-6 px-1 inline-flex items-center justify-center cursor-pointer rounded-full focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                    >
                      <span
                        className={cn(
                          'block h-[3px] rounded-full transition-[width,background-color] duration-200 motion-reduce:transition-none',
                          isActive
                            ? 'w-[24px] sm:w-[44px] bg-[var(--accent-primary)]'
                            : 'w-[16px] sm:w-[26px] bg-white/32 group-hover/dot:bg-white/65',
                        )}
                      />
                    </button>
                  )
                })}
              </div>

              <button
                type="button"
                aria-label="下一条推荐"
                onClick={e => {
                  e.stopPropagation()
                  setActiveIndex(prev => (prev + 1) % slides.length)
                }}
                className="mp-touch-target hidden sm:inline-flex items-center justify-center absolute right-[16px] bottom-[8px] z-[3] h-7 w-7 rounded-full bg-[var(--media-pill-bg)] hover:bg-[var(--media-pill-hover-bg)] border border-white/12 text-[var(--media-stage-fg)] md:opacity-0 md:group-hover/hero:opacity-100 focus-visible:opacity-100 focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2 transition-opacity cursor-pointer"
              >
                <ChevronRight className="h-4 w-4" />
              </button>
            </>
          )}
        </>
      )}
    </section>
  )
}

/* ==================== 4. 近期入库 (recentImports) ==================== */
function parseImportQualityTags(item: TransferHistoryItem): { resolution: string; range: string } {
  const hay = [item.dest, item.src, item.dest_fileitem?.name, item.src_fileitem?.name]
    .filter((v): v is string => typeof v === 'string' && v.trim().length > 0)
    .join(' ')
  if (!hay) return { resolution: '', range: '' }
  let resolution = ''
  if (/(?:^|[^a-z0-9])(?:2160p|4k|uhd)(?:[^a-z0-9]|$)/i.test(hay)) resolution = '2160p'
  else if (/1080[pi]/i.test(hay)) resolution = '1080p'
  else if (/720p/i.test(hay)) resolution = '720p'
  else if (/(?:480|576)p/i.test(hay)) resolution = 'SD'

  let range = ''
  if (/(?:^|[^a-z0-9])(?:dv|dovi|dolby[ ._-]?vision)(?:[^a-z0-9]|$)/i.test(hay)) range = 'DV'
  else if (/hdr10\+|hdr10plus/i.test(hay)) range = 'HDR10+'
  else if (/(?:^|[^a-z0-9])hdr(?:10)?(?:[^a-z0-9]|$)/i.test(hay)) range = 'HDR'
  else if (/(?:^|[^a-z0-9])hlg(?:[^a-z0-9]|$)/i.test(hay)) range = 'HLG'

  return { resolution, range }
}

function RecentImportRow({ item }: { item: TransferHistoryItem }) {
  const [imgFailed, setImgFailed] = useState(false)
  const [expanded, setExpanded] = useState(false)
  const posterUrl = !imgFailed ? resolveMediaImageUrl(item.image, 'w185') || item.image || '' : ''
  const epText = item.type === '电影' || (item.episodes || '').toUpperCase() === 'E00' ? '' : item.episodes
  const metaText = [
    item.type ? formatMediaTypeLabel(item.type) : '',
    item.seasons,
    epText,
    item.cloud_uploaded ? '115' : undefined,
  ]
    .filter(Boolean)
    .join(' · ')
  const { resolution, range } = parseImportQualityTags(item)
  const isTv = item.type === '电视剧' || item.type?.toLowerCase() === 'tv'
  const isFailed = item.status === false
  const errDetail = item.errmsg?.trim() || '整理入库失败，请前往历史记录排查详细原因'

  return (
    <div className="py-[7px]">
      <div className="grid grid-cols-[42px_minmax(0,1fr)_auto] items-center gap-3 min-h-[60px]">
        <div className="w-[42px] aspect-[2/3] rounded-[7px] border border-[var(--mp-hairline)] overflow-hidden bg-[var(--surface-recessed)] flex items-center justify-center shrink-0">
          {posterUrl ? (
            <img
              src={posterUrl}
              alt={item.title || ''}
              loading="lazy"
              onError={() => setImgFailed(true)}
              className="w-full h-full object-cover mp-privacy-media"
            />
          ) : isTv ? (
            <Tv className="h-4 w-4 text-[var(--fg-muted)]" />
          ) : (
            <Film className="h-4 w-4 text-[var(--fg-muted)]" />
          )}
        </div>

        <div className="min-w-0">
          <div className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate leading-[1.35] mp-privacy">
            {item.title || '未命名条目'}
            {item.year ? <span className="font-normal text-[var(--fg-muted)] tabular-nums"> ({item.year})</span> : null}
          </div>
          <div className="mt-1 flex items-center gap-1.5 min-w-0 flex-wrap">
            <span className="text-[12px] text-[var(--fg-muted)] truncate tabular-nums">
              {metaText || (item.dest ? <span className="mp-privacy">{item.dest}</span> : '—')}
            </span>
            {resolution && (
              <span className="inline-flex items-center h-[18px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] border border-[var(--mp-hairline)] text-[11px] font-semibold text-[var(--fg-secondary)] tabular-nums shrink-0">
                {resolution}
              </span>
            )}
            {range && (
              <span className="inline-flex items-center h-[18px] px-1.5 rounded-[5px] bg-[var(--accent-soft)] text-[11px] font-semibold text-[var(--accent-text)] tabular-nums shrink-0">
                {range}
              </span>
            )}
          </div>
        </div>

        <div className="flex items-center gap-1.5 text-[12px] text-[var(--fg-muted)] tabular-nums shrink-0">
          <span className="hidden sm:inline">{formatRelativeTime(item.date)}</span>
          {isFailed ? (
            <button
              type="button"
              onClick={() => setExpanded(v => !v)}
              aria-expanded={expanded}
              aria-label={`入库失败，${expanded ? '收起' : '查看'} ${item.title || '此条目'} 错因`}
              title={errDetail}
              className="mp-touch-target inline-flex items-center gap-1 h-6 px-1.5 rounded-[6px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-medium hover:brightness-110 transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
            >
              <XCircle role="img" aria-label="入库失败" className="h-3.5 w-3.5 shrink-0" />
              <span>失败</span>
              {expanded ? <ChevronUp className="h-3 w-3 shrink-0" /> : <ChevronDown className="h-3 w-3 shrink-0" />}
            </button>
          ) : (
            <span
              role="img"
              aria-label="入库成功"
              title="入库成功"
              className="inline-flex items-center justify-center text-[var(--status-ok)]"
            >
              <CheckCircle2 className="h-4 w-4" />
            </span>
          )}
        </div>
      </div>

      {isFailed && expanded && (
        <div
          role="region"
          aria-label="入库失败原因"
          className="mt-2 rounded-[9px] bg-[var(--status-err-soft)] px-2.5 py-2 flex items-start justify-between gap-2 text-[12px] text-[var(--status-err)]"
        >
          <p className="min-w-0 flex-1 break-words leading-snug mp-privacy">{errDetail}</p>
          <Link
            to="/history"
            className="mp-touch-target shrink-0 inline-flex items-center gap-0.5 text-[11px] font-semibold hover:underline whitespace-nowrap focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] rounded-[4px]"
          >
            前往历史排查
            <ArrowUpRight className="h-3 w-3" />
          </Link>
        </div>
      )}
    </div>
  )
}

export function RecentImportsWidget({
  items,
  loading,
  error,
  onRetry,
  retrying,
}: { items: TransferHistoryItem[]; loading: boolean } & WidgetQueryStateProps) {
  return (
    <DashboardCard
      title="整理入库记录"
      className="h-full min-h-0"
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <Link
          to="/history"
          className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-0.5 transition-colors"
        >
          查看全部 <ArrowUpRight className="h-3 w-3" />
        </Link>
      }
    >
      {loading ? (
        <div className="space-y-2.5">
          {Array.from({ length: 5 }).map((_, i) => (
            <Skeleton key={i} className="h-14 w-full" />
          ))}
        </div>
      ) : items.length === 0 ? (
        <div className="flex-1 flex flex-col items-center justify-center gap-2 text-xs text-[var(--fg-muted)] py-10">
          <Film className="h-7 w-7 opacity-55" />
          <span>暂无整理入库记录</span>
        </div>
      ) : (
        <div className="divide-y divide-[var(--mp-hairline)]">
          {items.slice(0, 5).map(item => (
            <RecentImportRow key={item.id} item={item} />
          ))}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 4.5 今日播出 / 订阅追更 (airingToday) ==================== */
const AIRING_WEEKDAYS = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'] as const
const PLACEHOLDER_EP_TITLE_RE = /^(?:第\s*\d+\s*[集话話回]|Episode\s*\d+|EP\.?\s*\d+)$/i

function formatLocalDayKey(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

function formatAiringEpisodesBadge(fallbackSeason: number | undefined, eps: SubscribeCalendarEpisode[]): string {
  if (eps.length === 0) return ''
  const sorted = [...eps].sort((a, b) => a.episode - b.episode)
  const season = sorted[0]?.season ?? fallbackSeason ?? 1
  const prefix = season >= 0 ? `S${String(season).padStart(2, '0')}` : ''
  const nums = Array.from(new Set(sorted.map(e => e.episode).filter(n => n > 0)))
  if (nums.length === 0) return prefix
  if (nums.length === 1) return `${prefix}E${String(nums[0]).padStart(2, '0')}`
  const contiguous = nums.every((n, i) => i === 0 || n === nums[i - 1] + 1)
  if (contiguous) return `${prefix}E${String(nums[0]).padStart(2, '0')}-E${String(nums[nums.length - 1]).padStart(2, '0')}`
  return `${prefix}E${String(nums[0]).padStart(2, '0')}, ${nums.slice(1).map(n => `E${String(n).padStart(2, '0')}`).join(', ')}`
}

function resolveAiringEpisodeTitle(eps: SubscribeCalendarEpisode[]): string | undefined {
  for (const ep of [...eps].sort((a, b) => a.episode - b.episode)) {
    const cleaned = (ep.name || '').trim()
    if (cleaned && !PLACEHOLDER_EP_TITLE_RE.test(cleaned)) return cleaned
  }
  return undefined
}

interface AiringRowItem {
  key: string
  name: string
  poster?: string
  badge: string
  subline?: string
  dayTag: string
  isToday: boolean
  href: string
}

function AiringPosterThumb({ src, alt }: { src?: string; alt: string }) {
  const [failed, setFailed] = useState(false)
  const url = !failed ? resolveMediaImageUrl(src, 'w185') || src || '' : ''
  return (
    <div className="w-[42px] aspect-[2/3] rounded-[7px] border border-[var(--mp-hairline)] overflow-hidden bg-[var(--surface-recessed)] flex items-center justify-center shrink-0">
      {url ? (
        <img
          src={url}
          alt={alt}
          loading="lazy"
          onError={() => setFailed(true)}
          className="w-full h-full object-cover mp-privacy-media"
        />
      ) : (
        <Tv className="h-4 w-4 text-[var(--fg-muted)]" />
      )}
    </div>
  )
}

export function AiringTodayWidget({
  calendarItems,
  subscribes = [],
  loading,
  error,
  onRetry,
  retrying,
}: {
  calendarItems: SubscribeCalendarItem[]
  subscribes?: SubscribeItem[]
  loading: boolean
} & WidgetQueryStateProps) {
  const { rows, todayCount } = useMemo(() => {
    const now = new Date()
    const todayDate = new Date(now.getFullYear(), now.getMonth(), now.getDate())
    const daySlots = Array.from({ length: 7 }, (_, offset) => {
      const d = new Date(todayDate.getFullYear(), todayDate.getMonth(), todayDate.getDate() + offset)
      return {
        key: formatLocalDayKey(d),
        offset,
        label: offset === 0 ? '今日' : offset === 1 ? '明天' : AIRING_WEEKDAYS[d.getDay()],
      }
    })
    const slotMap = new Map(daySlots.map(s => [s.key, s]))
    const subById = new Map(subscribes.map(s => [s.id, s]))

    const grouped: Array<AiringRowItem & { offset: number }> = []
    for (const item of calendarItems) {
      const eps = Array.isArray(item.episodes) ? item.episodes : []
      const byDay = new Map<string, SubscribeCalendarEpisode[]>()
      for (const ep of eps) {
        const dayKey = (ep.date || '').trim().slice(0, 10)
        if (!slotMap.has(dayKey)) continue
        const bucket = byDay.get(dayKey) || []
        bucket.push(ep)
        byDay.set(dayKey, bucket)
      }
      const sub = subById.get(item.subscribe_id)
      for (const [dayKey, dayEps] of byDay.entries()) {
        const slot = slotMap.get(dayKey)!
        const badge = formatAiringEpisodesBadge(item.season ?? sub?.season, dayEps)
        const epTitle = resolveAiringEpisodeTitle(dayEps)
        const totalEp = sub?.total_episode
        const lackEp = sub?.lack_episode
        const progressText =
          typeof totalEp === 'number' && totalEp > 0 && typeof lackEp === 'number'
            ? `已追 ${Math.max(0, totalEp - lackEp)}/${totalEp} 集`
            : undefined
        grouped.push({
          key: `${item.subscribe_id}-${dayKey}`,
          name: item.name || sub?.name || '未命名剧集',
          poster: item.poster || sub?.poster,
          badge: badge || '更新',
          subline: epTitle || progressText,
          dayTag: slot.label,
          isToday: slot.offset === 0,
          offset: slot.offset,
          href: '/calendar',
        })
      }
    }

    grouped.sort((a, b) => a.offset - b.offset || a.name.localeCompare(b.name, 'zh-CN'))
    const todayTotal = grouped.filter(r => r.isToday).length

    if (grouped.length > 0) {
      return { rows: grouped.slice(0, 5), todayCount: todayTotal }
    }

    // 未来 7 天无明确排期时，优雅展示活跃追更订阅进度摘要
    const activeSubs = subscribes
      .filter(s => s.state === 'R' || s.state === 'N')
      .slice(0, 5)
      .map<AiringRowItem>(s => {
        const totalEp = s.total_episode
        const lackEp = s.lack_episode
        const completed =
          typeof s.completed_episode === 'number'
            ? s.completed_episode
            : typeof totalEp === 'number' && typeof lackEp === 'number'
              ? Math.max(0, totalEp - lackEp)
              : null
        const badge =
          s.season && s.season > 0
            ? `S${String(s.season).padStart(2, '0')}`
            : s.type
              ? formatMediaTypeLabel(s.type)
              : '追更'
        const subline =
          completed !== null && typeof totalEp === 'number' && totalEp > 0
            ? `进度 ${completed}/${totalEp} 集`
            : s.next_air_date
              ? `下次播出 ${s.next_air_date}`
              : '自动追更中'
        return {
          key: `sub-${s.id}`,
          name: s.name,
          poster: s.poster,
          badge,
          subline,
          dayTag: s.state === 'N' ? '新建' : '追更中',
          isToday: false,
          href: '/subscribe',
        }
      })

    return { rows: activeSubs, todayCount: 0 }
  }, [calendarItems, subscribes])

  return (
    <DashboardCard
      title="今日播出 / 追更"
      className="h-full min-h-0"
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <div className="flex items-center gap-2">
          {todayCount > 0 && <Badge tone="accent">今日 {todayCount}</Badge>}
          <Link
            to="/calendar"
            className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-0.5 transition-colors"
          >
            播出日历 <ArrowUpRight className="h-3 w-3" />
          </Link>
        </div>
      }
    >
      {loading ? (
        <div className="space-y-2.5">
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-14 w-full" />
          ))}
        </div>
      ) : rows.length === 0 ? (
        <div className="flex-1 flex flex-col items-center justify-center gap-2 text-center py-8">
          <CalendarDays className="h-7 w-7 text-[var(--fg-muted)] opacity-55" />
          <div className="text-xs text-[var(--fg-muted)]">近 7 天暂无播出排期或活跃订阅</div>
          <Link
            to="/discover"
            className="mp-touch-target inline-flex items-center text-[12px] font-medium text-[var(--accent-text)] hover:underline"
          >
            前往发现探索新片
          </Link>
        </div>
      ) : (
        <div className="divide-y divide-[var(--mp-hairline)]">
          {rows.map(row => (
            <Link
              key={row.key}
              to={row.href}
              className="group grid grid-cols-[42px_minmax(0,1fr)_auto] items-center gap-3 min-h-[60px] py-[7px] rounded-[8px] hover:bg-[var(--tile-hover-bg)]/55 transition-colors focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent-primary)]"
            >
              <AiringPosterThumb src={row.poster} alt={row.name} />
              <div className="min-w-0">
                <div className="text-[13.5px] font-semibold text-[var(--fg-primary)] group-hover:text-[var(--accent-text)] truncate leading-[1.35] transition-colors mp-privacy">
                  {row.name}
                </div>
                <div className="mt-1 flex items-center gap-1.5 min-w-0">
                  <span className="inline-flex items-center h-[18px] px-1.5 rounded-[5px] bg-[var(--accent-soft)] text-[11px] font-semibold text-[var(--accent-text)] tabular-nums shrink-0">
                    {row.badge}
                  </span>
                  {row.subline && (
                    <span className="text-[12px] text-[var(--fg-muted)] truncate tabular-nums mp-privacy">
                      {row.subline}
                    </span>
                  )}
                </div>
              </div>
              <Badge tone={row.isToday ? 'ok' : 'neutral'} className="shrink-0">
                {row.dayTag}
              </Badge>
            </Link>
          ))}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 5. 实时速率 (speed) ==================== */
export function SpeedWidget({
  dl,
  loading,
  error,
  onRetry,
  retrying,
}: { dl?: DownloaderInfo; loading: boolean } & WidgetQueryStateProps) {
  return (
    <DashboardCard
      title="实时速率"
      className="h-full min-h-0"
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <Link
          to="/downloads"
          className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-0.5 transition-colors"
        >
          下载 <ArrowUpRight className="h-3 w-3" />
        </Link>
      }
    >
      {loading ? (
        <div className="space-y-3">
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-20 w-full" />
        </div>
      ) : (
        <div className="flex-1 flex flex-col justify-between gap-4">
          {/* 上半部：上/下载实时速率 21px 大数 */}
          <div className="space-y-3 pt-1">
            <div className="grid grid-cols-[34px_1fr_auto] items-center gap-3">
              <span className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-info-soft)] text-[var(--status-info)] flex items-center justify-center">
                <Upload className="h-4 w-4" />
              </span>
              <span className="text-[21px] font-semibold tracking-[-0.02em] tabular-nums text-[var(--fg-primary)] truncate">
                {formatSpeed(dl?.upload_speed)}
              </span>
              <span className="text-xs text-[var(--fg-muted)]">上传</span>
            </div>

            <div className="grid grid-cols-[34px_1fr_auto] items-center gap-3">
              <span className="h-[34px] w-[34px] rounded-[9px] bg-[var(--accent-soft)] text-[var(--accent-text)] flex items-center justify-center">
                <Download className="h-4 w-4" />
              </span>
              <span className="text-[21px] font-semibold tracking-[-0.02em] tabular-nums text-[var(--fg-primary)] truncate">
                {formatSpeed(dl?.download_speed)}
              </span>
              <span className="text-xs text-[var(--fg-muted)]">下载</span>
            </div>
          </div>

          {/* 发丝线分隔 + 下半部 3 行累计统计 */}
          <div className="pt-3.5 border-t border-[var(--mp-hairline)] space-y-2.5">
            {[
              { label: '总上传', value: formatBytes(dl?.upload_size), icon: ArrowUp, color: 'text-[var(--status-info)]' },
              { label: '总下载', value: formatBytes(dl?.download_size), icon: ArrowDown, color: 'text-[var(--accent-text)]' },
              { label: '剩余空间', value: formatBytes(dl?.free_space), icon: HardDrive, color: 'text-[var(--status-ok)]' },
            ].map(row => {
              const Icon = row.icon
              return (
                <div key={row.label} className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2.5 min-w-0">
                    <span className="h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] flex items-center justify-center shrink-0">
                      <Icon className={cn('h-3.5 w-3.5', row.color)} />
                    </span>
                    <span className="text-[13px] text-[var(--fg-secondary)]">{row.label}</span>
                  </div>
                  <span className="text-[13.5px] font-semibold tabular-nums text-[var(--fg-primary)]">
                    {row.value}
                  </span>
                </div>
              )
            })}
          </div>
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 6. 后台任务 (scheduler) ==================== */
export function SchedulerWidget({
  jobs,
  loading,
  runningJobId,
  runningJobIds,
  hasCustomHeight = false,
  onTrigger,
  error,
  onRetry,
  retrying,
}: {
  jobs: DashboardScheduleItem[]
  loading: boolean
  runningJobId?: string | null
  runningJobIds?: ReadonlySet<string>
  hasCustomHeight?: boolean
  onTrigger: (jobId: string) => void
} & WidgetQueryStateProps) {
  const sorted = useMemo(() => {
    return [...jobs].sort((a, b) => {
      const aRun = String(a.status || '').toLowerCase() === 'running' ? 0 : 1
      const bRun = String(b.status || '').toLowerCase() === 'running' ? 0 : 1
      return aRun - bRun
    })
  }, [jobs])

  return (
    <DashboardCard
      title="后台任务"
      className={cn('h-full', hasCustomHeight ? 'min-h-0' : 'min-h-[300px] max-h-[380px]')}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={<Badge tone="neutral">{jobs.length} 项</Badge>}
      bodyClassName="overflow-y-auto"
    >
      {loading ? (
        <div className="space-y-2">
          {Array.from({ length: 5 }).map((_, i) => (
            <Skeleton key={i} className="h-12 w-full" />
          ))}
        </div>
      ) : sorted.length === 0 ? (
        <div className="flex-1 flex flex-col items-center justify-center gap-2 text-xs text-[var(--fg-muted)]">
          <Clock className="h-7 w-7 opacity-55" />
          <span>暂无后台调度任务</span>
        </div>
      ) : (
        <div className="divide-y divide-[var(--mp-hairline)]">
          {sorted.map(job => {
            const isRunning =
              String(job.status || '').toLowerCase() === 'running' ||
              job.status === '正在运行' ||
              runningJobId === job.id ||
              Boolean(runningJobIds?.has(job.id))
            return (
              <div key={job.id} className="py-2.5 first:pt-1 last:pb-1 flex items-center justify-between gap-3">
                <div className="flex items-center gap-3 min-w-0">
                  <span
                    className={cn(
                      'h-[34px] w-[34px] rounded-[8px] flex items-center justify-center shrink-0',
                      isRunning
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                    )}
                  >
                    {isRunning ? <Loader2 className="h-4 w-4 animate-spin" /> : <Clock className="h-4 w-4" />}
                  </span>
                  <div className="min-w-0">
                    <div className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">{job.name}</div>
                    <div className="mt-0.5 text-[12px] text-[var(--fg-muted)] truncate tabular-nums">
                      {[job.provider, job.next_run].filter(Boolean).join(' · ') || job.id}
                    </div>
                  </div>
                </div>

                <div className="flex items-center gap-2 shrink-0">
                  {isRunning ? (
                    <span className="inline-flex items-center gap-1.5 h-6 px-2 rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] text-[12px] font-medium">
                      <Loader2 className="h-3 w-3 animate-spin" />
                      <span>运行中</span>
                    </span>
                  ) : (
                    <span className="inline-flex items-center gap-1.5 h-6 px-2 rounded-full bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[12px]">
                      <span className="h-1.5 w-1.5 rounded-full bg-[var(--fg-muted)]" />
                      <span>等待</span>
                    </span>
                  )}
                  <button
                    type="button"
                    disabled={isRunning}
                    aria-disabled={isRunning}
                    onClick={() => {
                      if (!isRunning) onTrigger(job.id)
                    }}
                    title={isRunning ? `${job.name} 正在运行中` : `立即执行 ${job.name}`}
                    aria-label={`立即执行 ${job.name}`}
                    className="mp-touch-target h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center transition-colors cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed disabled:hover:bg-[var(--tile-bg)] focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
                  >
                    {isRunning ? <Loader2 className="h-3 w-3 animate-spin" /> : <Play className="h-3 w-3" />}
                  </button>
                </div>
              </div>
            )
          })}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 7. 302 直链反代 (neowarp) ==================== */
export function NeoWarpWidget({
  warp,
  loading,
  error,
  onRetry,
  retrying,
}: {
  warp?: NormalizedNeoWarpMetrics | null
  loading: boolean
} & WidgetQueryStateProps) {
  const isInactive =
    !warp?.enabled &&
    (warp?.requests_today ?? 0) === 0 &&
    (warp?.mediainfo_cached ?? 0) === 0 &&
    (warp?.redirect_hit_rate ?? 0) === 0 &&
    (warp?.avg_latency_ms ?? 0) === 0

  return (
    <DashboardCard
      title="302 直链反代"
      className="h-full min-h-[168px]"
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <div className="flex items-center gap-3">
          {!error && (
            <StatusDot
              status={warp?.enabled ? 'ok' : 'idle'}
              pulse={Boolean(warp?.enabled)}
              label={warp?.enabled ? `:${warp.listen_port || 8097}` : '未启用'}
              className="mp-privacy"
            />
          )}
          <Link
            to="/cloud"
            className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-0.5 transition-colors"
          >
            云盘 <ArrowUpRight className="h-3 w-3" />
          </Link>
        </div>
      }
    >
      {loading ? (
        <div className="grid grid-cols-2 md:grid-cols-4 gap-3">
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-16 w-full" />
          ))}
        </div>
      ) : isInactive ? (
        <Well
          padding="sm"
          className="my-auto flex flex-col sm:flex-row sm:items-center justify-between gap-3 px-3.5 py-3"
        >
          <div className="flex items-center gap-3 min-w-0">
            <span className="h-9 w-9 rounded-[9px] bg-[var(--tile-bg)] text-[var(--fg-muted)] flex items-center justify-center shrink-0">
              <Zap className="h-[18px] w-[18px]" />
            </span>
            <div className="min-w-0">
              <div className="text-[13px] font-medium text-[var(--fg-primary)]">302 直链反代尚未启用</div>
              <p className="mt-0.5 text-[12px] text-[var(--fg-muted)] truncate">
                开启后可将网盘播放流量直连云端，降低服务器带宽占用并加速起播
              </p>
            </div>
          </div>
          <Link
            to="/cloud"
            className="mp-touch-target inline-flex items-center justify-center gap-1 h-8 px-3 rounded-[8px] bg-[var(--accent-soft)] text-[var(--accent-text)] hover:brightness-110 text-[12px] font-medium shrink-0 transition-[background-color,filter]"
          >
            <span>前往配置</span>
            <ArrowUpRight className="h-3.5 w-3.5" />
          </Link>
        </Well>
      ) : (
        <div className="grid grid-cols-2 md:grid-cols-4 gap-2.5 md:gap-0 md:divide-x md:divide-[var(--mp-hairline)]">
          {[
            {
              label: '302 命中率',
              value: formatPercentSafe(warp?.redirect_hit_rate),
              sub: `${warp?.requests_today ?? 0} 次起播`,
              hint: '播放器直连 115 云端 302 重定向的命中比例，命中越高服务器带宽占用越低',
              subHint: '今日已处理的播放起播请求总数',
              tone: 'text-[var(--fg-primary)]',
              icon: Zap,
              iconBg: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
            },
            {
              label: '预热命中',
              value: formatPercentSafe(warp?.preheat_hit_rate),
              sub: '详情 / 播放预热',
              hint: '浏览详情页或开播前提前缓存直链与媒体信息的命中率，可明显缩短起播等待时间',
              subHint: '包含详情页浏览预热与连续剧下一集播放预热',
              tone: 'text-[var(--status-ok)]',
              icon: Activity,
              iconBg: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
            },
            {
              label: '平均响应',
              value: warp && warp.avg_latency_ms !== null ? formatTimeMs(warp.avg_latency_ms) : '—',
              sub: `拦截探针 ${warp?.ffprobe_blocked_today ?? 0}`,
              hint: '302 直链签名与重定向响应的平均耗时',
              subHint: '拦截探针：今日已拦截的 Emby / 播放器 ffprobe 探测请求，避免高频探测触发 115 风控',
              tone: 'text-[var(--accent-text)]',
              icon: Clock,
              iconBg: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
            },
            {
              label: 'MediaInfo 缓存',
              value: (warp?.mediainfo_cached ?? 0).toLocaleString(),
              sub: `待补全 ${warp?.mediainfo_pending ?? 0}`,
              hint: '已缓存完整音视频编码/字幕流信息的 STRM 条目数，播放时无需重复探测',
              subHint: '待补全：尚未获取完整 MediaInfo 的 STRM 条目数，将由后台队列低频自动补全',
              tone: 'text-[var(--fg-primary)]',
              icon: Cloud,
              iconBg: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
            },
          ].map((cell, idx) => {
            const Icon = cell.icon
            return (
              <div
                key={cell.label}
                title={cell.hint}
                className={cn(
                  'flex items-center gap-3 rounded-[10px] md:rounded-none bg-[var(--surface-recessed)] md:bg-transparent p-3 md:py-1.5',
                  idx === 0 ? 'md:pr-4 md:pl-0' : idx === 3 ? 'md:pl-4 md:pr-0' : 'md:px-4',
                )}
              >
                <span className={cn('h-9 w-9 rounded-[9px] flex items-center justify-center shrink-0', cell.iconBg)}>
                  <Icon className="h-[18px] w-[18px]" />
                </span>
                <div className="min-w-0">
                  <div className="text-[12px] text-[var(--fg-muted)] cursor-help">{cell.label}</div>
                  <div className={cn('mt-0.5 text-[20px] font-semibold tabular-nums leading-6', cell.tone)}>
                    {cell.value}
                  </div>
                  <div
                    title={cell.subHint}
                    className="mt-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums truncate cursor-help"
                  >
                    {cell.sub}
                  </div>
                </div>
              </div>
            )
          })}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 8. Emby 媒体库 (library) ==================== */
function formatLibraryCount(count: number): string {
  if (count >= 10000) return `${(count / 10000).toFixed(1).replace(/\.0$/, '')}万`
  return String(count)
}

function LibraryCoverTile({ item }: { item: MediaServerLibraryItem }) {
  const [failedUrls, setFailedUrls] = useState<Record<string, boolean>>({})
  const label = item.name || item.title || '媒体库'
  const isTV = normalizeServerMediaType(item.type) === '剧集'

  const validCollage = useMemo(() => {
    const raw = Array.isArray(item.image_list) && item.image_list.length > 0 ? item.image_list : item.image ? [item.image] : []
    return raw.filter((u): u is string => Boolean(u && !failedUrls[u])).slice(0, 4)
  }, [item.image_list, item.image, failedUrls])

  const markFailed = (url: string) => {
    setFailedUrls(prev => (prev[url] ? prev : { ...prev, [url]: true }))
  }

  const showCountCorner = typeof item.item_count === 'number' && item.item_count >= 0

  const cardBody = (
    <div className="group mp-tile relative aspect-[3/2] w-full overflow-hidden hover:-translate-y-0.5 transition-all duration-200">
      {/* 4 图拼贴布局（不足 4 张自适应 1/2/3 列），无图展示优雅图标底 */}
      {validCollage.length > 1 ? (
        <div
          className={cn(
            'w-full h-full grid gap-[2px] bg-[var(--media-stage-bg)]',
            validCollage.length === 2
              ? 'grid-cols-2'
              : validCollage.length === 3
                ? 'grid-cols-3'
                : 'grid-cols-4',
          )}
        >
          {validCollage.map((url, idx) => (
            <div key={`${url}-${idx}`} className="relative w-full h-full overflow-hidden bg-[var(--surface-recessed)]">
              <img
                src={url}
                alt={`${label} ${idx + 1}`}
                loading="lazy"
                onError={() => markFailed(url)}
                className="w-full h-full object-cover transition-transform duration-300 group-hover:scale-[1.04]"
              />
            </div>
          ))}
        </div>
      ) : validCollage.length === 1 ? (
        <img
          src={validCollage[0]}
          alt={label}
          loading="lazy"
          onError={() => markFailed(validCollage[0])}
          className="w-full h-full object-cover transition-transform duration-300 group-hover:scale-[1.035]"
        />
      ) : (
        <div className="w-full h-full flex items-center justify-center [background:var(--media-stage-fallback)]">
          <span className="h-11 w-11 rounded-xl bg-[var(--accent-soft)] text-[var(--accent-text)] flex items-center justify-center">
            {isTV ? <Tv className="h-5 w-5" /> : <FolderOpen className="h-5 w-5" />}
          </span>
        </div>
      )}

      {/* 柔和暗角层 */}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0"
        style={{
          background:
            'linear-gradient(180deg, rgba(2,6,23,0) 0%, rgba(2,6,23,0.06) 54%, rgba(2,6,23,0.45) 100%)',
        }}
      />

      {/* 右上角水平中性数字徽标（遵守 The Earned Accent Rule，克制不滥用强调色） */}
      {showCountCorner && (
        <span
          aria-label={`数量 ${item.item_count}`}
          className="pointer-events-none absolute top-2 right-2 z-[1] inline-flex items-center h-[20px] px-2 rounded-[6px] bg-[var(--media-pill-bg)] border border-white/14 text-[11px] font-semibold leading-none text-[var(--media-stage-fg)] tabular-nums"
        >
          {formatLibraryCount(item.item_count!)}
        </span>
      )}

      {/* 底部半透明渐变栏 */}
      <div className="absolute inset-x-0 bottom-0 h-[30px] px-3 flex items-center justify-between gap-2 bg-[var(--media-pill-bg)] border-t border-white/12">
        <span className="text-[12px] font-bold text-white truncate [text-shadow:0_1px_4px_rgba(0,0,0,0.5)]">
          {label}
        </span>
        {item.server && (
          <span className="text-[11px] font-medium text-white/80 truncate shrink-0 mp-privacy">{item.server}</span>
        )}
      </div>
    </div>
  )

  const externalLink = getSafeExternalLink(item.link)
  if (externalLink) {
    return (
      <a href={externalLink} target="_blank" rel="noopener noreferrer" className="block" title={`打开媒体库：${label}`}>
        {cardBody}
      </a>
    )
  }
  return (
    <button
      type="button"
      onClick={() => toast.info(`「${label}」暂无媒体服务器外链，请在设定中配置访问地址`)}
      className="block w-full text-left cursor-pointer"
      title={`${label}（未配置媒体服务器外链地址）`}
    >
      {cardBody}
    </button>
  )
}

export function MediaServerLibraryWidget({
  items,
  loading,
  className,
  error,
  onRetry,
  retrying,
}: {
  items: MediaServerLibraryItem[]
  loading: boolean
  className?: string
} & WidgetQueryStateProps) {
  return (
    <DashboardCard
      title="媒体库"
      className={className}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        items.length > 0 ? (
          <Badge tone="neutral">{items.length} 个库</Badge>
        ) : (
          <Link to="/settings?tab=system" className="mp-touch-target inline-flex items-center text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)]">
            配置媒体服务器
          </Link>
        )
      }
    >
      {loading ? (
        <ProgressiveGrid minItemWidth={210} gap={14}>
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="aspect-[3/2] w-full rounded-[10px]" />
          ))}
        </ProgressiveGrid>
      ) : items.length === 0 ? (
        <div className="py-8 flex flex-col items-center justify-center gap-2 text-center">
          <span className="h-10 w-10 rounded-xl bg-[var(--tile-bg)] text-[var(--fg-muted)] flex items-center justify-center">
            <FolderOpen className="h-5 w-5" />
          </span>
          <div className="text-xs font-medium text-[var(--fg-secondary)]">暂无已连接的媒体库</div>
          <Link to="/settings?tab=system" className="mp-touch-target inline-flex items-center text-[12px] text-[var(--accent-text)] hover:underline">
            前往设定添加 Emby / Jellyfin / Plex
          </Link>
        </div>
      ) : (
        <ProgressiveGrid minItemWidth={210} gap={14}>
          {items.map((lib, idx) => (
            <LibraryCoverTile key={`${lib.server || 'srv'}-${lib.id || lib.name || idx}`} item={lib} />
          ))}
        </ProgressiveGrid>
      )}
    </DashboardCard>
  )
}

/* ==================== 9. Emby 最近入库海报墙 (latest) ==================== */
function ServerPosterCard({ item }: { item: MediaServerLatestItem }) {
  const [imgFailed, setImgFailed] = useState(false)
  const posterUrl = !imgFailed ? item.poster_path || item.poster || item.image || '' : ''
  const title = item.title || item.name || '未命名'
  const mtype = normalizeServerMediaType(item.type)
  const dotColor = mtype === '电影' ? 'bg-[var(--status-info)]' : mtype === '剧集' ? 'bg-[var(--accent-primary)]' : 'bg-[var(--tone-violet)]'
  const subText = item.subtitle || [item.year, item.server].filter(Boolean).join(' · ')
  const externalLink = getSafeExternalLink(item.link)
  const tileClass =
    'group mp-tile relative w-[140px] sm:w-[152px] shrink-0 snap-start block aspect-[2/3] overflow-hidden hover:-translate-y-0.5 transition-all duration-200'

  const content = (
    <>
      {posterUrl ? (
        <img
          src={posterUrl}
          alt={title}
          loading="lazy"
          onError={() => setImgFailed(true)}
          className="w-full h-full object-cover transition-transform duration-300 group-hover:scale-[1.035]"
        />
      ) : (
        <div className="w-full h-full flex flex-col items-center justify-center p-3 text-center [background:var(--media-stage-fallback)]">
          {mtype === '剧集' ? (
            <Tv className="h-6 w-6 text-[var(--accent-text)]/75 mb-1.5" />
          ) : (
            <Film className="h-6 w-6 text-[var(--status-info)]/75 mb-1.5" />
          )}
          <span className="text-xs font-medium text-white/80 line-clamp-2">{title}</span>
        </div>
      )}

      {/* 左上类型微圆点胶囊 */}
      <span className="pointer-events-none absolute top-[7px] left-[7px] h-[20px] px-[6px] rounded-[6px] bg-[var(--media-pill-bg)] border border-white/12 inline-flex items-center gap-1 text-[11px] font-semibold text-white/95">
        <span className={cn('h-[5px] w-[5px] rounded-full', dotColor)} />
        <span>{mtype === '其他' ? '影视' : mtype}</span>
      </span>

      {/* 底部渐暗与 2 行标题 */}
      <div
        className="absolute inset-x-0 bottom-0 pt-12 pb-2.5 px-2.5"
        style={{
          background: 'linear-gradient(180deg, rgba(10,13,21,0) 0%, rgba(10,13,21,0.72) 55%, rgba(10,13,21,0.95) 100%)',
        }}
      >
        {subText && <div className="text-[11px] text-white/65 truncate tabular-nums mp-privacy">{subText}</div>}
        <div className="mt-0.5 text-[13.5px] font-bold text-white leading-[1.3] line-clamp-2 group-hover:text-[var(--accent-hover)] transition-colors">
          {title}
        </div>
      </div>
    </>
  )

  if (externalLink) {
    return (
      <a href={externalLink} target="_blank" rel="noopener noreferrer" className={tileClass} title={`前往媒体服务器观看：${title}`}>
        {content}
      </a>
    )
  }

  return (
    <Link to={resolveServerItemDetailRoute(item)} className={tileClass}>
      {content}
    </Link>
  )
}

export function MediaServerLatestWidget({
  items,
  loading,
  className,
  error,
  onRetry,
  retrying,
}: {
  items: MediaServerLatestItem[]
  loading: boolean
  className?: string
} & WidgetQueryStateProps) {
  const scrollerRef = useRef<HTMLDivElement | null>(null)
  const [selectedServer, setSelectedServer] = useState<string>('__all__')

  const serverGroups = useMemo(() => {
    const map = new Map<string, MediaServerLatestItem[]>()
    for (const item of items) {
      const srv = (typeof item.server === 'string' && item.server.trim() ? item.server.trim() : '默认服务器')
      const arr = map.get(srv) || []
      arr.push(item)
      map.set(srv, arr)
    }
    return Array.from(map.entries()).map(([server, list]) => ({ server, items: list }))
  }, [items])

  const multiServer = serverGroups.length > 1
  const activeGroups =
    selectedServer === '__all__' ? serverGroups : serverGroups.filter(g => g.server === selectedServer)

  const scroll = (dir: 'left' | 'right') => {
    scrollerRef.current?.scrollBy({ left: dir === 'left' ? -520 : 520, behavior: 'smooth' })
  }

  return (
    <DashboardCard
      title="媒体库最近新增"
      className={className}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <div className="flex items-center gap-2">
          {multiServer && (
            <div className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px]">
              <button
                type="button"
                onClick={() => setSelectedServer('__all__')}
                className={cn(
                  'mp-touch-target h-[22px] px-2 rounded-[5px] text-[11px] cursor-pointer transition-all',
                  selectedServer === '__all__'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold'
                    : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                全部
              </button>
              {serverGroups.map(g => (
                <button
                  key={g.server}
                  type="button"
                  onClick={() => setSelectedServer(g.server)}
                  className={cn(
                    'mp-touch-target h-[22px] px-2 rounded-[5px] text-[11px] cursor-pointer transition-all',
                    selectedServer === g.server
                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold'
                      : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  <span className="mp-privacy">{g.server}</span>
                </button>
              ))}
            </div>
          )}
          {!multiServer && items.length > 0 && (
            <div className="flex items-center gap-1">
              <button
                type="button"
                onClick={() => scroll('left')}
                aria-label="向左滚动媒体库最近新增"
                className="mp-touch-target hidden sm:inline-flex h-7 w-7 rounded-[7px] items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer"
              >
                <ChevronLeft className="h-4 w-4" />
              </button>
              <button
                type="button"
                onClick={() => scroll('right')}
                aria-label="向右滚动媒体库最近新增"
                className="mp-touch-target hidden sm:inline-flex h-7 w-7 rounded-[7px] items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer"
              >
                <ChevronRight className="h-4 w-4" />
              </button>
            </div>
          )}
        </div>
      }
    >
      {loading ? (
        <div className="flex gap-3.5 overflow-hidden">
          {Array.from({ length: 8 }).map((_, i) => (
            <Skeleton key={i} className="w-[144px] aspect-[2/3] shrink-0 rounded-[10px]" />
          ))}
        </div>
      ) : items.length === 0 ? (
        <div className="py-8 text-center text-xs text-[var(--fg-muted)]">暂无媒体库最近新增内容</div>
      ) : multiServer && selectedServer === '__all__' ? (
        <div className="space-y-4">
          {activeGroups.map(group => (
            <div key={group.server} className="space-y-2">
              <div className="flex items-center gap-2 text-xs font-semibold text-[var(--fg-secondary)]">
                <Server className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                <span className="mp-privacy">{group.server}</span>
                <Badge tone="neutral">{group.items.length}</Badge>
              </div>
              <div className="flex gap-3.5 overflow-x-auto mp-no-scrollbar snap-x pt-1 -mt-1 pb-1.5">
                {group.items.map((item, idx) => (
                  <ServerPosterCard key={`${group.server}-${item.id || item.tmdbid || idx}`} item={item} />
                ))}
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div ref={scrollerRef} className="flex gap-3.5 overflow-x-auto mp-no-scrollbar snap-x pt-1 -mt-1 pb-1.5">
          {(activeGroups[0]?.items || items).map((item, idx) => (
            <ServerPosterCard key={`${item.server || 'srv'}-${item.id || item.tmdbid || idx}`} item={item} />
          ))}
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 10. 继续观看 (playing) ==================== */
export function PlayingWidget({
  items,
  loading = false,
  className,
  error,
  onRetry,
  retrying,
}: {
  items: MediaServerPlayingItem[]
  loading?: boolean
  className?: string
} & WidgetQueryStateProps) {
  return (
    <DashboardCard
      title="继续观看"
      className={className}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={items.length > 0 ? <Badge tone="ok">{items.length} 项</Badge> : undefined}
    >
      {loading ? (
        <ProgressiveGrid minItemWidth={240} gap={14}>
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-[174px] w-full rounded-[11px]" />
          ))}
        </ProgressiveGrid>
      ) : items.length === 0 ? (
        <div className="py-8 text-center text-xs text-[var(--fg-muted)]">当前无正在播放或继续观看的媒体</div>
      ) : (
        <ProgressiveGrid minItemWidth={240} gap={14}>
          {items.slice(0, 8).map((item, idx) => {
            const bg = item.backdrop_image || item.backdrop_path || item.image || item.poster_path || ''
            const rawPct = typeof item.percent === 'number' ? item.percent : typeof item.progress === 'number' ? item.progress : 0
            const pct = Math.max(0, Math.min(100, Number.isFinite(rawPct) ? rawPct : 0))
            const title = item.title || item.name || '继续观看'
            const externalLink = getSafeExternalLink(item.link)
            const cardClass =
              'group mp-tile relative h-[174px] rounded-[11px] overflow-hidden bg-[var(--media-stage-bg)] hover:-translate-y-0.5 transition-all duration-200 block'
            const inner = (
              <>
                {bg && (
                  <img
                    src={bg}
                    alt={title}
                    loading="lazy"
                    className="w-full h-full object-cover brightness-90 transition-transform duration-300 group-hover:scale-105"
                  />
                )}
                <div
                  className="absolute inset-0"
                  style={{
                    background:
                      'linear-gradient(180deg, rgba(8,10,16,0.16) 0%, rgba(8,10,16,0.48) 52%, rgba(8,10,16,0.92) 100%)',
                  }}
                />
                {/* 右上进度药丸 */}
                <span className="absolute top-2.5 right-2.5 h-[26px] min-w-[52px] px-2 rounded-full bg-[var(--media-pill-bg)] border border-white/16 text-[var(--media-stage-fg)] text-[12px] font-semibold tabular-nums inline-flex items-center justify-center">
                  {pct > 0 ? `${Math.round(pct)}%` : '未看'}
                </span>
                {/* 右下 40px 白色圆形播放键 */}
                <span className="absolute right-3.5 bottom-6 h-10 w-10 rounded-full bg-white/90 group-hover:bg-white group-hover:scale-105 text-[var(--media-stage-bg)] inline-flex items-center justify-center [box-shadow:var(--menu-shadow)] transition-all">
                  <Play className="h-4 w-4 fill-current ml-0.5" />
                </span>
                {/* 左下标题 + 底部 5px 绿白渐变进度条 */}
                <div className="absolute inset-x-4 bottom-4 pr-12">
                  <div className="text-[16px] font-bold text-white truncate">{title}</div>
                  {item.subtitle && <div className="mt-0.5 text-xs text-white/75 truncate">{item.subtitle}</div>}
                </div>
                <div className="absolute inset-x-4 bottom-2 h-[5px] rounded-full bg-white/20 overflow-hidden">
                  <div
                    className="h-full rounded-full"
                    style={{
                      width: `${pct}%`,
                      background: 'linear-gradient(90deg, var(--status-ok) 0%, color-mix(in srgb, var(--status-ok) 35%, white) 100%)',
                    }}
                  />
                </div>
              </>
            )
            if (externalLink) {
              return (
                <a
                  key={`${item.server || 'srv'}-${item.id || idx}`}
                  href={externalLink}
                  target="_blank"
                  rel="noopener noreferrer"
                  title={`在媒体服务器继续播放：${title}`}
                  className={cardClass}
                >
                  {inner}
                </a>
              )
            }
            return (
              <Link
                key={`${item.server || 'srv'}-${item.id || idx}`}
                to={resolveServerItemDetailRoute(item)}
                className={cardClass}
              >
                {inner}
              </Link>
            )
          })}
        </ProgressiveGrid>
      )}
    </DashboardCard>
  )
}

/* ==================== 11. 近 7 天入库柱状图 (weeklyOverview) ==================== */
export function WeeklyOverviewWidget({
  counts,
  loading,
  className,
  error,
  onRetry,
  retrying,
}: {
  counts: number[]
  loading: boolean
  className?: string
} & WidgetQueryStateProps) {
  const safe = counts.length === 7 ? counts : Array.from({ length: 7 }, (_, i) => counts[i] ?? 0)
  const total = safe.reduce((a, b) => a + b, 0)
  const rawMax = Math.max(...safe, 0)
  const chartMax = Math.max(rawMax, 1)
  const niceMax = chartMax <= 4 ? 4 : Math.ceil(chartMax / 2) * 2
  const midTick = Math.round(niceMax / 2)

  const dayLabels = useMemo(() => {
    const today = new Date()
    return Array.from({ length: 7 }, (_, idx) => {
      const d = new Date(today)
      d.setDate(today.getDate() - (6 - idx))
      return `${d.getMonth() + 1}/${d.getDate()}`
    })
  }, [])

  return (
    <DashboardCard
      title="近 7 天入库"
      className={cn('min-h-[256px]', className)}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <div className="flex items-center gap-2">
          <span className="text-[18px] font-semibold tabular-nums text-[var(--fg-primary)]">{total}</span>
          <Link to="/history" className="mp-touch-target inline-flex items-center text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)]">
            详情
          </Link>
        </div>
      }
    >
      {loading ? (
        <Skeleton className="h-44 w-full my-auto" />
      ) : (
        <div
          role="img"
          aria-label={`近 7 天入库趋势图，合计 ${total} 项，单日最高 ${rawMax} 项`}
          className="flex-1 flex flex-col justify-end pt-3"
        >
          <div className="flex items-stretch gap-2">
            {/* 左 Y 轴刻度 */}
            <div className="w-7 pb-2 flex flex-col justify-between text-right text-[11px] tabular-nums text-[var(--fg-muted)] select-none shrink-0">
              <span>{niceMax}</span>
              <span>{midTick}</span>
              <span>0</span>
            </div>

            {/* 柱体区 + 水平虚线网格 */}
            <div className="relative flex-1 h-[156px]">
              <div className="pointer-events-none absolute inset-x-0 top-0 bottom-2 flex flex-col justify-between">
                <div className="border-t border-dashed border-[var(--mp-hairline)]" />
                <div className="border-t border-dashed border-[var(--mp-hairline)]" />
                <div className="border-t border-[var(--mp-hairline)]" />
              </div>
              <div className="relative z-[1] h-full grid grid-cols-7 items-end gap-2 pb-2">
                {safe.map((val, idx) => {
                  const heightPct = val > 0 ? Math.max(8, Math.round((val / niceMax) * 100)) : 3
                  return (
                    <div
                      key={idx}
                      title={`${dayLabels[idx]}：入库 ${val} 项`}
                      className="group h-full flex flex-col items-center justify-end gap-1"
                    >
                      <span className="text-[11px] tabular-nums text-[var(--fg-muted)] group-hover:text-[var(--fg-primary)] transition-colors">
                        {val > 0 ? val : ''}
                      </span>
                      <div
                        className={cn(
                          'w-[62%] max-w-[26px] rounded-t-[8px] transition-all duration-300',
                          val > 0
                            ? 'bg-[var(--accent-primary)] group-hover:brightness-110'
                            : 'bg-[var(--tile-hover-bg)]',
                        )}
                        style={{ height: `${heightPct}%` }}
                      />
                    </div>
                  )
                })}
              </div>
            </div>
          </div>

          <div className="pt-2 pl-9 grid grid-cols-7 text-center text-[11px] tabular-nums text-[var(--fg-muted)]">
            {dayLabels.map(d => (
              <span key={d}>{d}</span>
            ))}
          </div>
        </div>
      )}
    </DashboardCard>
  )
}

/* ==================== 12~14. 交互式 SVG 平滑面积折线图 (cpu / memory / network) ==================== */
interface AreaSeriesDef {
  label: string
  points: number[]
  stroke: string
  fillOpacity: number
}

function InteractiveSvgAreaChart({
  series,
  maxY,
  formatY,
  ariaLabel,
}: {
  series: AreaSeriesDef[]
  maxY: number
  formatY: (val: number) => string
  ariaLabel: string
}) {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null)
  const containerRef = useRef<HTMLDivElement | null>(null)

  const width = 320
  const height = 132
  const padTop = 10
  const padBottom = 8
  const padRight = 6
  const plotW = width - padRight
  const plotH = height - padTop - padBottom
  const effectiveMax = Math.max(maxY, 1)

  const normalizedSeries = useMemo(
    () =>
      series.map(s => {
        const arr = s.points.length >= 2 ? s.points : [s.points[0] ?? 0, s.points[0] ?? 0]
        const stepX = plotW / Math.max(arr.length - 1, 1)
        const coords = arr.map((raw, i) => {
          const val = Number.isFinite(raw) ? Math.max(0, raw) : 0
          const clamped = Math.min(effectiveMax, val)
          const x = i * stepX
          const y = padTop + plotH - (clamped / effectiveMax) * plotH
          return { x, y, val }
        })
        let line = `M ${coords[0].x.toFixed(1)} ${coords[0].y.toFixed(1)}`
        for (let i = 1; i < coords.length; i++) {
          const p0 = coords[i - 1]
          const p1 = coords[i]
          const cx = ((p0.x + p1.x) / 2).toFixed(1)
          line += ` C ${cx} ${p0.y.toFixed(1)}, ${cx} ${p1.y.toFixed(1)}, ${p1.x.toFixed(1)} ${p1.y.toFixed(1)}`
        }
        const area = `${line} L ${coords[coords.length - 1].x.toFixed(1)} ${height - padBottom} L 0 ${height - padBottom} Z`
        return { ...s, coords, line, area }
      }),
    [series, plotW, plotH, effectiveMax],
  )

  const pointCount = normalizedSeries[0]?.coords.length ?? 0

  const handleMouseMove = (e: React.MouseEvent<HTMLDivElement>) => {
    const el = containerRef.current
    if (!el || pointCount < 2) return
    const rect = el.getBoundingClientRect()
    const relX = Math.max(0, Math.min(1, (e.clientX - rect.left) / Math.max(rect.width, 1)))
    const idx = Math.round(relX * (pointCount - 1))
    setHoverIdx(Math.max(0, Math.min(pointCount - 1, idx)))
  }

  const activePointX = hoverIdx !== null && normalizedSeries[0]?.coords[hoverIdx] ? normalizedSeries[0].coords[hoverIdx].x : null
  const tooltipLeftPct = activePointX !== null ? (activePointX / width) * 100 : 50

  return (
    <div className="flex items-stretch gap-2 select-none">
      {/* 左侧 Y 轴 3 档刻度 */}
      <div className="w-11 py-1 flex flex-col justify-between text-right text-[11px] tabular-nums text-[var(--fg-muted)] shrink-0 leading-none">
        <span className="truncate">{formatY(effectiveMax)}</span>
        <span className="truncate">{formatY(effectiveMax / 2)}</span>
        <span className="truncate">{formatY(0)}</span>
      </div>

      {/* 图表交互区 */}
      <div
        ref={containerRef}
        onMouseMove={handleMouseMove}
        onMouseLeave={() => setHoverIdx(null)}
        className="relative flex-1 min-w-0 h-[132px] cursor-crosshair"
      >
        <svg
          role="img"
          aria-label={ariaLabel}
          viewBox={`0 0 ${width} ${height}`}
          preserveAspectRatio="none"
          className="w-full h-full overflow-visible"
        >
          {/* 虚线水平参考网格 */}
          {[0, 0.5, 1].map(ratio => {
            const y = padTop + plotH * ratio
            return (
              <line
                key={ratio}
                x1={0}
                x2={plotW}
                y1={y}
                y2={y}
                stroke="var(--mp-hairline)"
                strokeDasharray={ratio === 1 ? undefined : '4 4'}
                strokeWidth={1}
              />
            )
          })}

          {normalizedSeries.map((s, idx) => (
            <g key={idx}>
              <path d={s.area} fill={s.stroke} fillOpacity={s.fillOpacity} />
              <path d={s.line} fill="none" stroke={s.stroke} strokeWidth={2.4} strokeLinecap="round" />
            </g>
          ))}

          {/* Hover 竖向虚线指示线 */}
          {activePointX !== null && (
            <line
              x1={activePointX}
              x2={activePointX}
              y1={padTop}
              y2={height - padBottom}
              stroke="var(--fg-muted)"
              strokeDasharray="3 3"
              strokeWidth={1}
            />
          )}
        </svg>

        {/* 末端高亮圆点 & Hover 高亮节点（用 HTML 圆点避免 SVG preserveAspectRatio="none" 压扁圆） */}
        {normalizedSeries.map((s, idx) => {
          const targetIdx = hoverIdx !== null ? hoverIdx : s.coords.length - 1
          const pt = s.coords[targetIdx]
          if (!pt) return null
          const leftPct = (pt.x / width) * 100
          const topPct = (pt.y / height) * 100
          return (
            <span
              key={idx}
              style={{
                left: `${leftPct}%`,
                top: `${topPct}%`,
                borderColor: s.stroke,
              }}
              className="pointer-events-none absolute -translate-x-1/2 -translate-y-1/2 h-2.5 w-2.5 rounded-full bg-[var(--bg-surface)] border-[2.5px] shadow-sm"
            />
          )
        })}

        {/* Hover Tooltip */}
        {hoverIdx !== null && (
          <div
            style={{
              left: `${Math.min(Math.max(tooltipLeftPct, 16), 84)}%`,
            }}
            className="pointer-events-none absolute top-1 -translate-x-1/2 z-10 rounded-[7px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] px-2 py-1 text-[11px] tabular-nums whitespace-nowrap space-y-0.5"
          >
            {normalizedSeries.map((s, idx) => {
              const pt = s.coords[hoverIdx]
              if (!pt) return null
              return (
                <div key={idx} className="flex items-center gap-1.5 text-[var(--fg-primary)]">
                  <span className="h-1.5 w-1.5 rounded-full shrink-0" style={{ backgroundColor: s.stroke }} />
                  <span className="text-[var(--fg-muted)]">{s.label}</span>
                  <span className="font-semibold">{formatY(pt.val)}</span>
                </div>
              )
            })}
          </div>
        )}
      </div>
    </div>
  )
}

function getWindowAverage(samples: number[], count: number): string {
  const slice = samples.slice(-count)
  if (slice.length === 0) return '0.0'
  return (slice.reduce((a, b) => a + b, 0) / slice.length).toFixed(1)
}

export function CpuWidget({
  history,
  className,
  error,
  onRetry,
  retrying,
}: { history: number[]; className?: string } & WidgetQueryStateProps) {
  const latest = history[history.length - 1] ?? 0
  const peak = Math.max(latest, ...history, 0)
  // 动态 Y 轴量程（低负载时不贴底，对齐老版 AnalyticsCpu.vue）
  const dynamicMax = Math.min(100, Math.max(10, Math.ceil(peak / 10) * 10))
  // 轮询周期 4s，3/10/30 个采样点分别对应近 12s / 40s / 2m 滑动窗口均值
  const averages = [
    { label: '近 12s', value: getWindowAverage(history, 3) },
    { label: '近 40s', value: getWindowAverage(history, 10) },
    { label: '近 2m', value: getWindowAverage(history, 30) },
  ]

  return (
    <DashboardCard
      title="CPU 占用"
      className={cn('min-h-[256px]', className)}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <span className="text-[20px] font-semibold tabular-nums text-[var(--fg-primary)]">
          {latest.toFixed(1)}%
        </span>
      }
    >
      <div className="flex-1 flex flex-col justify-between gap-3">
        <InteractiveSvgAreaChart
          maxY={dynamicMax}
          formatY={v => `${Math.round(v)}%`}
          ariaLabel={`CPU 占用趋势图，当前 ${latest.toFixed(1)}%，峰值 ${peak.toFixed(1)}%`}
          series={[{ label: 'CPU', points: history, stroke: 'var(--status-ok)', fillOpacity: 0.24 }]}
        />
        <div
          title="基于前端每 4 秒采样计算的滑动窗口均值（非系统 Load Average）"
          className="pt-2.5 border-t border-[var(--mp-hairline)] flex items-center justify-between gap-2 text-[12px] text-[var(--fg-secondary)] tabular-nums flex-wrap"
        >
          <span className="inline-flex items-center gap-1 text-[var(--fg-muted)] cursor-help">
            <Cpu className="h-3.5 w-3.5 text-[var(--status-ok)]" />
            <span>采样均值</span>
          </span>
          <div className="flex items-center gap-3 tabular-nums">
            {averages.map(avg => (
              <span key={avg.label} className="inline-flex items-baseline gap-1">
                <strong className="font-semibold text-[var(--fg-primary)]">{avg.value}%</strong>
                <span className="text-[11px] text-[var(--fg-muted)]">{avg.label}</span>
              </span>
            ))}
          </div>
        </div>
      </div>
    </DashboardCard>
  )
}

export function MemoryWidget({
  history,
  latest,
  className,
  error,
  onRetry,
  retrying,
}: {
  history: number[]
  latest?: DashboardMemoryPayload
  className?: string
} & WidgetQueryStateProps) {
  const rawPct = latest?.memory_usage ?? history[history.length - 1]
  const pct = typeof rawPct === 'number' && Number.isFinite(rawPct) ? rawPct : 0
  const finiteHistory = history.filter((v): v is number => typeof v === 'number' && Number.isFinite(v))
  const peak = Math.max(pct, ...finiteHistory, 0)
  const dynamicMax = Math.min(100, Math.max(20, Math.ceil(peak / 10) * 10))
  const currentText =
    typeof pct === 'number' && Number.isFinite(pct) && pct > 0
      ? `${pct.toFixed(1)}%`
      : formatBytes(latest?.process_memory)

  return (
    <DashboardCard
      title="内存占用"
      className={cn('min-h-[256px]', className)}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <span className="text-[20px] font-semibold tabular-nums text-[var(--fg-primary)]">
          {currentText}
        </span>
      }
    >
      <div className="flex-1 flex flex-col justify-between gap-3">
        <InteractiveSvgAreaChart
          maxY={dynamicMax}
          formatY={v => `${Math.round(v)}%`}
          ariaLabel={`内存占用趋势图，当前 ${currentText}，进程占用 ${formatBytes(latest?.process_memory)}`}
          series={[{ label: '内存', points: history, stroke: 'var(--accent-primary)', fillOpacity: 0.24 }]}
        />
        <div className="pt-2.5 border-t border-[var(--mp-hairline)] flex items-center justify-between gap-2 text-[12px] text-[var(--fg-secondary)] tabular-nums">
          <span className="inline-flex items-center gap-1">
            <span className="h-2 w-2 rounded-full bg-[var(--accent-primary)]" />
            进程 {formatBytes(latest?.process_memory)}
          </span>
          <span className="inline-flex items-center gap-1">
            <MemoryStick className="h-3 w-3 text-[var(--status-info)]" />
            保留 {formatBytes(latest?.process_sys)}
          </span>
        </div>
      </div>
    </DashboardCard>
  )
}

function niceNetworkMax(peak: number): number {
  const safe = Math.max(peak, 1024)
  const unit = Math.pow(1024, Math.floor(Math.log(safe) / Math.log(1024)))
  const scaled = safe / unit
  const niceScaled = scaled <= 1 ? 1 : scaled <= 2 ? 2 : scaled <= 5 ? 5 : Math.ceil(scaled / 5) * 5
  return niceScaled * unit
}

export function NetworkWidget({
  upHistory,
  downHistory,
  className,
  error,
  onRetry,
  retrying,
}: {
  upHistory: number[]
  downHistory: number[]
  className?: string
} & WidgetQueryStateProps) {
  const upNow = upHistory[upHistory.length - 1] ?? 0
  const downNow = downHistory[downHistory.length - 1] ?? 0
  const peak = Math.max(1024, ...upHistory, ...downHistory)
  const dynamicMax = niceNetworkMax(peak)

  return (
    <DashboardCard
      title="网络流量"
      className={cn('min-h-[256px]', className)}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
      append={
        <span className="text-[16px] font-semibold tabular-nums text-[var(--fg-primary)]">
          {formatSpeed(downNow)}
        </span>
      }
    >
      <div className="flex-1 flex flex-col justify-between gap-3">
        <InteractiveSvgAreaChart
          maxY={dynamicMax}
          formatY={v => (v <= 0 ? '0' : formatSpeed(v).replace('/s', ''))}
          ariaLabel={`网络流量趋势图，当前上行 ${formatSpeed(upNow)}，下行 ${formatSpeed(downNow)}`}
          series={[
            { label: '上行', points: upHistory, stroke: 'var(--status-warn)', fillOpacity: 0.2 },
            { label: '下行', points: downHistory, stroke: 'var(--status-info)', fillOpacity: 0.16 },
          ]}
        />
        <div className="pt-2.5 border-t border-[var(--mp-hairline)] flex items-center justify-between gap-2 text-[12px] text-[var(--fg-secondary)] tabular-nums">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-full bg-[var(--status-warn)]" />
            上行 {formatSpeed(upNow)}
          </span>
          <span className="inline-flex items-center gap-1.5">
            <Network className="h-3 w-3 text-[var(--status-info)]" />
            下行 {formatSpeed(downNow)}
          </span>
        </div>
      </div>
    </DashboardCard>
  )
}

/* ==================== 15. 快捷工具 (quickActions) ==================== */
export function QuickActionsWidget({
  onOpenLogs,
  onOpenShortcut,
  className,
}: {
  onOpenLogs: () => void
  onOpenShortcut?: (modal: ActiveShortcutModal) => void
  className?: string
}) {
  const dispatchShortcut = (modal: ActiveShortcutModal) => {
    if (onOpenShortcut) {
      onOpenShortcut(modal)
      return
    }
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('mp:open-shortcut', { detail: modal }))
    }
  }

  const tiles = [
    { label: '名称识别', icon: ScanText, action: () => dispatchShortcut('recognize') },
    { label: '自定义词表', icon: BookText, action: () => dispatchShortcut('words') },
    { label: '规则测试', icon: FlaskConical, action: () => dispatchShortcut('ruletest') },
    { label: '网络测试', icon: Wifi, action: () => dispatchShortcut('nettest') },
    { label: '缓存管理', icon: Database, action: () => dispatchShortcut('cache') },
    { label: '实时日志', icon: ScrollText, action: onOpenLogs },
    { label: '模块自检', icon: ShieldCheck, action: () => dispatchShortcut('health:modules') },
    { label: '定时服务', icon: Clock, action: () => dispatchShortcut('scheduler') },
  ]

  return (
    <DashboardCard title="快捷工具" className={className}>
      <div className="grid grid-cols-2 gap-2">
        {tiles.map(t => {
          const Icon = t.icon
          return (
            <button
              key={t.label}
              type="button"
              onClick={t.action}
              className="mp-tile h-[38px] px-3 rounded-[8px] flex items-center gap-2 text-[13px] font-medium text-[var(--fg-primary)] cursor-pointer focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
            >
              <Icon className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
              <span className="truncate">{t.label}</span>
            </button>
          )
        })}
      </div>
    </DashboardCard>
  )
}

/* ==================== 16. 系统信息 (systemInfo) ==================== */
export function SystemInfoWidget({
  sys,
  loading,
  className,
  error,
  onRetry,
  retrying,
}: {
  sys?: DashboardSystemPayload
  loading: boolean
  className?: string
} & WidgetQueryStateProps) {
  return (
    <DashboardCard
      title="系统信息"
      className={className}
      error={error}
      onRetry={onRetry}
      retrying={retrying}
    >
      {loading ? (
        <Skeleton className="h-28 w-full" />
      ) : (
        <div className="flex-1 flex flex-col justify-between gap-3">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5 sm:gap-0 sm:divide-x sm:divide-[var(--mp-hairline)]">
            <div className="sm:pr-3 min-w-0">
              <div className="text-[12px] text-[var(--fg-muted)]">主机名</div>
              <div className="mt-1 text-[13px] font-semibold text-[var(--fg-primary)] truncate mp-privacy">
                {sys?.hostname || '—'}
              </div>
            </div>
            <div className="sm:px-3 min-w-0">
              <div className="text-[12px] text-[var(--fg-muted)]">操作系统</div>
              <div className="mt-1 text-[13px] font-semibold text-[var(--fg-primary)] truncate">
                {[sys?.os, sys?.arch].filter(Boolean).join('/') || '—'}
              </div>
            </div>
            <div className="sm:pl-3 min-w-0">
              <div className="text-[12px] text-[var(--fg-muted)]">运行时间</div>
              <div className="mt-1 text-[13px] font-semibold tabular-nums text-[var(--fg-primary)] truncate">
                {formatDuration(sys?.uptime_seconds)}
              </div>
            </div>
          </div>

          <div className="pt-2.5 border-t border-[var(--mp-hairline)] flex items-center justify-between gap-2 text-xs">
            <span className="inline-flex items-center gap-1.5 text-[var(--fg-muted)]">
              <Server className="h-3.5 w-3.5 text-[var(--accent-text)]" />
              <span>版本</span>
              <span className="font-semibold tabular-nums text-[var(--fg-primary)]">{sys?.version || 'Neo-Go'}</span>
            </span>
            <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">{sys?.go_version || ''}</span>
          </div>
        </div>
      )}
    </DashboardCard>
  )
}
