import React, { useEffect, useId, useRef, useState } from 'react'
import {
  Activity,
  ArrowDown,
  ArrowRight,
  ArrowUp,
  Bell,
  ChevronDown,
  ChevronRight,
  Cloud,
  Download,
  Filter,
  FolderCog,
  FolderOpen,
  GripVertical,
  HardDrive,
  HelpCircle,
  Loader2,
  Lock,
  Plus,
  RefreshCw,
  Save,
  Send,
  SlidersHorizontal,
  Trash2,
  Tv,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  InlineNote,
  Input,
  Label,
  Popover,
  PopoverContent,
  PopoverTrigger,
  Select,
  Switch,
  cn,
} from '@/design-system'
import {
  DOWNLOADER_TYPE_META,
  MEDIASERVER_TYPE_META,
  MONITOR_TYPE_LABELS,
  NOTIFICATION_TYPE_META,
  STORAGE_TYPE_META,
  TRANSFER_TYPE_LABELS,
  formatBytes,
  formatSpeed,
  isMaskedSecret,
  type CustomFilterRule,
  type DownloaderConf,
  type MediaServerConf,
  type NotificationConf,
  type StorageConf,
  type StructuredFilterProfile,
  type TransferDirectoryConf,
} from './settingsTypes'

type AccentTone = 'accent' | 'info' | 'ok' | 'warn' | 'neutral'

const TONE_BADGE_MAP: Record<AccentTone, string> = {
  accent: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
  info: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
  ok: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
  warn: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
  neutral: 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
}

export interface FieldHelpConfig {
  label?: string
  summary: string
  recommended?: string
}

/**
 * 轻量字段说明气泡（?）：点击或键盘激活后展示作用与推荐默认值。
 */
export function FieldHelpTip({
  label,
  summary,
  recommended,
}: {
  label: string
  summary: string
  recommended?: string
}) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={`${label}说明`}
          title={`${label}说明`}
          className="mp-touch-target inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-full text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] transition-colors cursor-pointer"
        >
          <HelpCircle className="h-3.5 w-3.5" />
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-64 space-y-1 text-xs leading-5">
        <div className="font-medium text-[var(--fg-primary)]">{label}</div>
        <p className="text-[var(--fg-secondary)]">{summary}</p>
        {recommended && <p className="text-[11px] font-medium text-[var(--accent-text)]">推荐：{recommended}</p>}
      </PopoverContent>
    </Popover>
  )
}

/**
 * 1:1 复刻旧版 `.mp-setting-card` 分块卡片容器：
 * 标题栏左侧 34×34 语义图标徽章 + 标题/数量胶囊/副标题，右侧直放操作按钮，支持 2 秒脉冲高亮。
 */
export function SettingSectionCard({
  id,
  icon,
  tone = 'accent',
  title,
  subtitle,
  count,
  dirty = false,
  instant = false,
  instantSaved = false,
  help,
  actions,
  highlighted = false,
  className,
  children,
}: {
  id?: string
  icon: React.ReactNode
  tone?: AccentTone
  title: string
  subtitle?: string
  count?: number | string
  dirty?: boolean
  instant?: boolean
  instantSaved?: boolean
  help?: FieldHelpConfig
  actions?: React.ReactNode
  highlighted?: boolean
  className?: string
  children: React.ReactNode
}) {
  return (
    <section
      id={id}
      className={cn(
        'mp-setting-card overflow-hidden transition-shadow flex flex-col',
        highlighted && 'mp-pulse-highlight border-[var(--accent-primary)]',
        className,
      )}
    >
      <header className="flex flex-wrap items-center justify-between gap-3 px-4 sm:px-[18px] py-3.5 border-b border-[var(--mp-hairline)]">
        <div className="flex items-center gap-3 min-w-0">
          <div
            className={cn(
              'h-[34px] w-[34px] rounded-[9px] shrink-0 flex items-center justify-center [&>svg]:h-[17px] [&>svg]:w-[17px]',
              TONE_BADGE_MAP[tone],
            )}
          >
            {icon}
          </div>
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5 truncate">
                {title}
              </h2>
              {help && <FieldHelpTip label={help.label || title} summary={help.summary} recommended={help.recommended} />}
              {count !== undefined && count !== '' && (
                <span className="px-1.5 h-[19px] rounded-full text-[11px] font-medium tabular-nums inline-flex items-center justify-center bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                  {count}
                </span>
              )}
              {instant && (
                <span className="px-1.5 py-0.5 rounded text-[11px] font-medium leading-none bg-[var(--status-ok-soft)] text-[var(--status-ok)] shrink-0 transition-opacity">
                  {instantSaved ? '✓ 已保存' : '即时生效'}
                </span>
              )}
              {dirty && (
                <Badge tone="warn" className="shrink-0">
                  未保存
                </Badge>
              )}
            </div>
            {subtitle && <p className="mt-0.5 text-xs text-[var(--fg-muted)] leading-4 truncate">{subtitle}</p>}
          </div>
        </div>
        {actions && <div className="flex items-center gap-1.5 flex-wrap shrink-0 ml-auto">{actions}</div>}
      </header>
      <div className="p-4 sm:p-[18px] flex-1">{children}</div>
    </section>
  )
}

/**
 * 1:1 复刻旧版无框 `.mp-switch-card` 开关单元，与输入框视觉齐平，零边框套娃。
 */
export function SettingSwitchTile({
  label,
  description,
  instant = false,
  help,
  checked,
  onCheckedChange,
  disabled,
  className,
}: {
  label: string
  description?: string
  instant?: boolean
  help?: FieldHelpConfig
  checked: boolean
  onCheckedChange: (checked: boolean) => void
  disabled?: boolean
  className?: string
}) {
  return (
    <div
      className={cn(
        'mp-switch-card flex items-center justify-between gap-3 px-3 transition-colors hover:bg-[var(--tile-hover-bg)]',
        description ? 'min-h-[44px] py-2' : 'h-[34px] py-0',
        className,
      )}
    >
      <div className="min-w-0">
        <div className="flex items-center gap-1.5 min-w-0">
          <span className="text-[13px] font-medium text-[var(--fg-primary)] leading-4 truncate">{label}</span>
          {help && <FieldHelpTip label={help.label || label} summary={help.summary} recommended={help.recommended} />}
          {instant && (
            <span className="px-1.5 py-0.5 rounded bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium leading-none shrink-0">
              即时生效
            </span>
          )}
        </div>
        {description && <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-4 truncate">{description}</div>}
      </div>
      <Switch aria-label={label} checked={checked} onCheckedChange={onCheckedChange} disabled={disabled} />
    </div>
  )
}

/**
 * 实例网格末尾虚线 `+ 添加 XX` 卡片。
 */
export function AddInstanceCard({
  label,
  hint,
  onClick,
  className,
}: {
  label: string
  hint?: string
  onClick: () => void
  className?: string
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        'group min-h-[66px] w-full rounded-[10px] border border-dashed border-[var(--border-strong)] bg-transparent px-3.5 py-3 flex items-center justify-center gap-2.5 text-[var(--fg-secondary)] hover:text-[var(--accent-text)] hover:border-[var(--accent-primary)] hover:bg-[var(--accent-soft)] transition-all duration-150 cursor-pointer',
        className,
      )}
    >
      <span className="h-7 w-7 rounded-lg bg-[var(--tile-bg)] group-hover:bg-[var(--accent-soft)] flex items-center justify-center transition-colors">
        <Plus className="h-4 w-4" />
      </span>
      <div className="text-left min-w-0">
        <div className="text-[13px] font-medium leading-4">{label}</div>
        {hint && <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate">{hint}</div>}
      </div>
    </button>
  )
}

export interface CardDragProps {
  draggable?: boolean
  isDragging?: boolean
  isDragOver?: boolean
  canMoveUp?: boolean
  canMoveDown?: boolean
  onMoveUp?: () => void
  onMoveDown?: () => void
  onDragStart?: (e: React.DragEvent<HTMLDivElement>) => void
  onDragOver?: (e: React.DragEvent<HTMLDivElement>) => void
  onDragLeave?: (e: React.DragEvent<HTMLDivElement>) => void
  onDrop?: (e: React.DragEvent<HTMLDivElement>) => void
  onDragEnd?: (e: React.DragEvent<HTMLDivElement>) => void
}

/** 内部共用实例卡片底座（min-height 66px，10px 圆角，悬停提亮，点击整卡弹弹窗，支持原生 HTML5 拖拽排序）。 */
function InstanceCardShell({
  onClick,
  disabledVisual,
  dragProps,
  footerBar,
  children,
}: {
  onClick: () => void
  disabledVisual?: boolean
  dragProps?: CardDragProps
  footerBar?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <div
      role="button"
      tabIndex={0}
      draggable={dragProps?.draggable}
      onDragStart={dragProps?.onDragStart}
      onDragOver={dragProps?.onDragOver}
      onDragLeave={dragProps?.onDragLeave}
      onDrop={dragProps?.onDrop}
      onDragEnd={dragProps?.onDragEnd}
      onClick={onClick}
      onKeyDown={e => {
        if (e.target !== e.currentTarget) return
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          onClick()
        }
      }}
      className={cn(
        'mp-tile group relative min-h-[66px] px-3.5 py-3 cursor-pointer overflow-hidden flex flex-col justify-center focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
        disabledVisual && 'opacity-70',
        dragProps?.isDragging && 'opacity-45 scale-[0.99]',
        dragProps?.isDragOver && 'is-selected ring-2 ring-[var(--accent-primary)]/40',
      )}
    >
      {children}
      {footerBar}
    </div>
  )
}

function DragHandleIcon({ visible }: { visible?: boolean }) {
  if (!visible) return null
  return (
    <span
      title="按住拖拽调整顺序"
      aria-label="拖拽排序手柄"
      className="text-[var(--fg-muted)]/60 group-hover:text-[var(--fg-secondary)] cursor-grab active:cursor-grabbing -ml-1.5 shrink-0"
    >
      <GripVertical className="h-4 w-4" />
    </span>
  )
}

function CardIconAction({
  title,
  ariaLabel,
  onClick,
  danger,
  loading,
  disabled,
  alwaysVisible,
  children,
}: {
  title: string
  ariaLabel?: string
  onClick: () => void
  danger?: boolean
  loading?: boolean
  disabled?: boolean
  alwaysVisible?: boolean
  children: React.ReactNode
}) {
  return (
    <button
      type="button"
      title={title}
      aria-label={ariaLabel || title}
      disabled={loading || disabled}
      onClick={e => {
        e.stopPropagation()
        onClick()
      }}
      className={cn(
        'mp-touch-target h-[26px] w-[26px] rounded-md flex items-center justify-center transition-all cursor-pointer disabled:opacity-35 disabled:pointer-events-none focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
        alwaysVisible
          ? 'opacity-100'
          : 'opacity-100 [@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover:opacity-100 [@media(hover:hover)]:group-focus-within:opacity-100 [@media(hover:hover)]:focus-visible:opacity-100',
        danger
          ? 'text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)]'
          : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--bg-surface)]',
      )}
    >
      {loading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : children}
    </button>
  )
}

function CardMoveActions({ label, dragProps }: { label: string; dragProps?: CardDragProps }) {
  if (!dragProps || (!dragProps.onMoveUp && !dragProps.onMoveDown)) return null
  if (!dragProps.canMoveUp && !dragProps.canMoveDown) return null
  return (
    <>
      {dragProps.onMoveUp && (
        <CardIconAction
          title={`上移 ${label}`}
          ariaLabel={`上移 ${label}`}
          disabled={!dragProps.canMoveUp}
          onClick={dragProps.onMoveUp}
        >
          <ArrowUp className="h-3.5 w-3.5" />
        </CardIconAction>
      )}
      {dragProps.onMoveDown && (
        <CardIconAction
          title={`下移 ${label}`}
          ariaLabel={`下移 ${label}`}
          disabled={!dragProps.canMoveDown}
          onClick={dragProps.onMoveDown}
        >
          <ArrowDown className="h-3.5 w-3.5" />
        </CardIconAction>
      )}
    </>
  )
}

/**
 * 1. 下载器摘要卡片（DownloaderCard）
 */
export function DownloaderCard({
  downloader,
  stats,
  testing,
  dragProps,
  onEdit,
  onTest,
  onDelete,
}: {
  downloader: DownloaderConf
  stats?: { upload_speed?: number; download_speed?: number }
  testing?: boolean
  dragProps?: CardDragProps
  onEdit: () => void
  onTest?: () => void
  onDelete: () => void
}) {
  const typeKey = String(downloader.type || 'qbittorrent').toLowerCase()
  const meta = DOWNLOADER_TYPE_META[typeKey] || DOWNLOADER_TYPE_META.custom
  const enabled = downloader.enabled !== false
  const host = typeof downloader.config?.host === 'string' ? downloader.config.host.trim() : ''
  const hasSecret =
    isMaskedSecret(downloader.config?.password) ||
    Boolean(downloader.config?.password) ||
    isMaskedSecret(downloader.config?.apikey) ||
    Boolean(downloader.config?.apikey)

  return (
    <InstanceCardShell onClick={onEdit} disabledVisual={!enabled} dragProps={dragProps}>
      <div className="flex items-center gap-3 min-w-0">
        <DragHandleIcon visible={dragProps?.draggable} />
        <div
          className={cn(
            'h-[38px] w-[38px] rounded-[9px] shrink-0 flex flex-col items-center justify-center text-[11px] font-bold tracking-tight',
            meta.toneClass,
          )}
        >
          <Download className="h-3.5 w-3.5 mb-0.5" />
          <span className="leading-none text-[11px]">{meta.short}</span>
        </div>

        <div className="flex-1 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span
                className={cn(
                  'h-[7px] w-[7px] rounded-full shrink-0',
                  enabled ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
                )}
              />
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate" title={downloader.name}>
                {downloader.name}
              </span>
              {downloader.default && enabled && (
                <span className="px-1.5 py-0.2 rounded text-[11px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] shrink-0">
                  默认
                </span>
              )}
              {downloader.bt_default && enabled && (
                <span className="px-1.5 py-0.2 rounded text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-secondary)] shrink-0">
                  BT
                </span>
              )}
            </div>

            <div className="flex items-center gap-0.5 shrink-0">
              <CardMoveActions label={`下载器 ${downloader.name}`} dragProps={dragProps} />
              {onTest && (
                <CardIconAction title="连通测活" loading={testing} onClick={onTest}>
                  <Activity className="h-3.5 w-3.5" />
                </CardIconAction>
              )}
              <CardIconAction title="删除下载器" danger onClick={onDelete}>
                <Trash2 className="h-3.5 w-3.5" />
              </CardIconAction>
            </div>
          </div>

          <div
            className={cn(
              'mt-1 flex items-center gap-x-1.5 gap-y-0.5 text-[11px] text-[var(--fg-muted)] min-w-0',
              enabled && stats && (stats.upload_speed || stats.download_speed) ? 'flex-wrap' : 'truncate',
            )}
          >
            {enabled && stats && (stats.upload_speed || stats.download_speed) ? (
              <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-0.5 tabular-nums text-[var(--fg-secondary)]">
                <span className="whitespace-nowrap" aria-label={`上传 ${formatSpeed(stats.upload_speed)}`}>
                  ↑ {formatSpeed(stats.upload_speed)}
                </span>
                <span className="whitespace-nowrap" aria-label={`下载 ${formatSpeed(stats.download_speed)}`}>
                  ↓ {formatSpeed(stats.download_speed)}
                </span>
              </span>
            ) : (
              <>
                <span className="shrink-0">{meta.label}</span>
                <span>·</span>
                <span className={cn('truncate text-[11px] mp-privacy', host && 'font-mono')}>{host || (enabled ? '待填写地址' : '未启用')}</span>
              </>
            )}
            {hasSecret && <Lock className="h-2.5 w-2.5 shrink-0 opacity-75" aria-label="已配置凭据" />}
          </div>
        </div>
      </div>
    </InstanceCardShell>
  )
}

/**
 * 2. 媒体服务器摘要卡片（MediaServerCard）
 */
export function MediaServerCard({
  server,
  refreshing,
  dragProps,
  onEdit,
  onRefresh,
  onDelete,
}: {
  server: MediaServerConf
  refreshing?: boolean
  dragProps?: CardDragProps
  onEdit: () => void
  onRefresh?: () => void
  onDelete: () => void
}) {
  const typeKey = String(server.type || 'emby').toLowerCase()
  const meta = MEDIASERVER_TYPE_META[typeKey] || MEDIASERVER_TYPE_META.custom
  const enabled = server.enabled !== false
  const host = server.config?.host?.trim()
  const hasSecret = Boolean(server.config?.apikey || server.config?.token)

  return (
    <InstanceCardShell onClick={onEdit} disabledVisual={!enabled} dragProps={dragProps}>
      <div className="flex items-center gap-3 min-w-0">
        <DragHandleIcon visible={dragProps?.draggable} />
        <div
          className={cn(
            'h-[38px] w-[38px] rounded-[9px] shrink-0 flex flex-col items-center justify-center text-[11px] font-bold tracking-tight',
            meta.toneClass,
          )}
        >
          <Tv className="h-3.5 w-3.5 mb-0.5" />
          <span className="leading-none text-[11px]">{meta.short}</span>
        </div>

        <div className="flex-1 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span
                className={cn(
                  'h-[7px] w-[7px] rounded-full shrink-0',
                  enabled ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
                )}
              />
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate" title={server.name}>
                {server.name}
              </span>
              {typeKey === 'plex' && (
                <span className="px-1.5 py-0.2 rounded text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-muted)] shrink-0">
                  仅局部刷新
                </span>
              )}
            </div>

            <div className="flex items-center gap-0.5 shrink-0">
              <CardMoveActions label={`媒体服务器 ${server.name}`} dragProps={dragProps} />
              {onRefresh && enabled && (
                <CardIconAction title="触发媒体库刷新" loading={refreshing} onClick={onRefresh}>
                  <RefreshCw className="h-3.5 w-3.5" />
                </CardIconAction>
              )}
              <CardIconAction title="删除媒体服务器" danger onClick={onDelete}>
                <Trash2 className="h-3.5 w-3.5" />
              </CardIconAction>
            </div>
          </div>

          <div className="mt-1 flex items-center gap-1.5 text-[11px] text-[var(--fg-muted)] truncate">
            <span className="shrink-0">{meta.label}</span>
            <span>·</span>
            <span className={cn('truncate text-[11px] mp-privacy', host && 'font-mono')}>{host || (enabled ? '待填写地址' : '未启用')}</span>
            {hasSecret && <Lock className="h-2.5 w-2.5 shrink-0 opacity-75" aria-label="已配置 API Key" />}
          </div>
        </div>
      </div>
    </InstanceCardShell>
  )
}

/**
 * 3. 存储实例摘要卡片（StorageCard，带底部 3px 容量进度条）
 */
export function StorageCard({
  storage,
  usage,
  account,
  dragProps,
  onEdit,
  onDelete,
}: {
  storage: StorageConf
  usage?: { total?: number; available?: number; used?: number }
  account?: { user_name?: string; vip_level?: string; vip_expire?: number; avatar?: string }
  dragProps?: CardDragProps
  onEdit: () => void
  onDelete: () => void
}) {
  const typeKey = String(storage.type || 'local').toLowerCase()
  const meta = STORAGE_TYPE_META[typeKey] || STORAGE_TYPE_META.custom
  const isLocal = typeKey === 'local'
  const isConfigured =
    isLocal ||
    Boolean(account?.user_name || (usage?.total && usage.total > 0)) ||
    Object.keys(storage.config || {}).some(k => Boolean(storage.config?.[k]))
  const total = usage?.total || 0
  const used = usage?.used !== undefined ? usage.used : total > 0 && usage?.available !== undefined ? Math.max(0, total - usage.available) : 0
  const pct = total > 0 ? Math.min(100, Math.round((used / total) * 1000) / 10) : 0
  const barTone =
    pct > 90 ? 'bg-[var(--status-err)]' : pct > 70 ? 'bg-[var(--status-warn)]' : 'bg-[var(--accent-primary)]'

  const pathHint = storage.config?.path || storage.config?.root_path || storage.config?.host

  return (
    <InstanceCardShell
      onClick={onEdit}
      dragProps={dragProps}
      footerBar={
        total > 0 ? (
          <div className="absolute inset-x-0 bottom-0 h-[3px] bg-[var(--tile-hover-bg)]">
            <div className={cn('h-full transition-all duration-300', barTone)} style={{ width: `${pct}%` }} />
          </div>
        ) : null
      }
    >
      <div className="flex items-center gap-3 min-w-0">
        <DragHandleIcon visible={dragProps?.draggable} />
        <div
          className={cn(
            'h-[38px] w-[38px] rounded-[9px] shrink-0 flex flex-col items-center justify-center text-[11px] font-bold',
            meta.toneClass,
          )}
        >
          {typeKey === 'u115' || typeKey === 'alipan' ? (
            <Cloud className="h-3.5 w-3.5 mb-0.5" />
          ) : (
            <HardDrive className="h-3.5 w-3.5 mb-0.5" />
          )}
          <span className="leading-none text-[11px]">{meta.short}</span>
        </div>

        <div className="flex-1 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span
                className={cn(
                  'h-[7px] w-[7px] rounded-full shrink-0',
                  isConfigured ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
                )}
              />
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate" title={storage.name}>
                {storage.name}
              </span>
              {typeKey === 'u115' && account?.vip_level && (
                <span className="px-1.5 py-0.5 rounded text-[11px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] shrink-0">
                  {account.vip_level}
                </span>
              )}
            </div>

            <div className="flex items-center gap-0.5 shrink-0">
              <CardMoveActions label={`存储 ${storage.name}`} dragProps={dragProps} />
              {!isLocal && (
                <CardIconAction title="删除存储" danger onClick={onDelete}>
                  <Trash2 className="h-3.5 w-3.5" />
                </CardIconAction>
              )}
            </div>
          </div>

          <div className="mt-1 flex items-center gap-1.5 text-[11px] text-[var(--fg-muted)] truncate">
            {total > 0 ? (
              <span className="tabular-nums text-[var(--fg-secondary)] truncate">
                {typeKey === 'u115' && account?.user_name ? <span className="mp-privacy">{account.user_name}</span> : null}
                {typeKey === 'u115' && account?.user_name ? ' · ' : ''}
                {formatBytes(used)} / {formatBytes(total)} · {pct}%
              </span>
            ) : (
              <>
                <span className={cn('shrink-0', typeKey === 'u115' && account?.user_name && 'mp-privacy')}>
                  {typeKey === 'u115' && account?.user_name ? account.user_name : meta.label}
                </span>
                <span>·</span>
                <span className={cn('truncate text-[11px] mp-privacy', pathHint && 'font-mono')}>
                  {pathHint || (isConfigured ? '已就绪' : '点击配置授权')}
                </span>
              </>
            )}
          </div>
        </div>
      </div>
    </InstanceCardShell>
  )
}

/**
 * 4. 通知渠道摘要卡片（NotificationChannelCard，带一键发送测试按钮）
 */
export function NotificationChannelCard({
  channel,
  testing,
  dragProps,
  onEdit,
  onTest,
  onDelete,
}: {
  channel: NotificationConf
  testing?: boolean
  dragProps?: CardDragProps
  onEdit: () => void
  onTest: () => void
  onDelete: () => void
}) {
  const typeKey = String(channel.type || 'telegram').toLowerCase()
  const meta = NOTIFICATION_TYPE_META[typeKey] || {
    label: channel.type || '自定义渠道',
    short: 'MSG',
    toneClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
  }
  const enabled = channel.enabled !== false

  return (
    <InstanceCardShell onClick={onEdit} disabledVisual={!enabled} dragProps={dragProps}>
      <div className="flex items-center gap-3 min-w-0">
        <DragHandleIcon visible={dragProps?.draggable} />
        <div
          className={cn(
            'h-[38px] w-[38px] rounded-[9px] shrink-0 flex flex-col items-center justify-center text-[11px] font-bold',
            meta.toneClass,
          )}
        >
          <Bell className="h-3.5 w-3.5 mb-0.5" />
          <span className="leading-none text-[11px]">{meta.short}</span>
        </div>

        <div className="flex-1 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span
                className={cn(
                  'h-[7px] w-[7px] rounded-full shrink-0',
                  enabled ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
                )}
              />
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate" title={channel.name}>
                {channel.name}
              </span>
            </div>

            <div className="flex items-center gap-0.5 shrink-0">
              <CardMoveActions label={`通知渠道 ${channel.name}`} dragProps={dragProps} />
              <CardIconAction title="发送测试消息" loading={testing} alwaysVisible onClick={onTest}>
                <Send className="h-3.5 w-3.5" />
              </CardIconAction>
              <CardIconAction title="删除通知渠道" danger onClick={onDelete}>
                <Trash2 className="h-3.5 w-3.5" />
              </CardIconAction>
            </div>
          </div>

          <div className="mt-1 flex items-center gap-1.5 text-[11px] text-[var(--fg-muted)] truncate">
            <span>{meta.label}</span>
            <span>·</span>
            <span>{enabled ? '已启用' : '未启用'}</span>
            {typeKey === 'telegram' && channel.config?.TELEGRAM_RICH_MESSAGE !== false && (
              <>
                <span>·</span>
                <span className="text-[var(--accent-text)]">Rich HTML</span>
              </>
            )}
          </div>
        </div>
      </div>
    </InstanceCardShell>
  )
}

/**
 * 5. L1-L3 过滤规则组摘要卡片（FilterRuleGroupCard）
 */
export function FilterRuleGroupCard({
  profile,
  dragProps,
  onEdit,
  onDelete,
}: {
  profile: StructuredFilterProfile
  dragProps?: CardDragProps
  onEdit: () => void
  onDelete: () => void
}) {
  const enabled = profile.enabled !== false
  const isPreFilter = Boolean(profile.is_pre_filter)
  const tiers = profile.l2_tiers || []
  const tierCount = tiers.length
  const weightCount = profile.l3_weights?.length || 0
  const scopeLabel = isPreFilter
    ? profile.media_type
      ? `${profile.media_type}前置门禁`
      : '全局前置门禁'
    : profile.media_type
      ? `${profile.media_type}${profile.category ? ` · ${profile.category}` : ''}`
      : '全部媒体'
  const tierChain = isPreFilter
    ? profile.description || '自动串联叠加 L1 硬门槛（防枪版 / 黑名单 / 动态范围红线）'
    : tiers
        .slice(0, 3)
        .map(t => t.name || t.resolutions?.join('/') || '通用档')
        .join(' → ')

  const gateBadges: Array<{ label: string; tone?: 'warn' | 'accent' | 'neutral' }> = []
  if (profile.l1?.require_chinese_sub) gateBadges.push({ label: '必含中字', tone: 'accent' })
  if (profile.l1?.block_dvp5) gateBadges.push({ label: '排除 P5', tone: 'warn' })
  if ((profile.l1?.blocked_sources || []).some(s => s.toUpperCase() === 'REMUX')) {
    gateBadges.push({ label: '禁 REMUX', tone: 'warn' })
  }
  if ((profile.l1?.blocked_sources || []).some(s => s.toUpperCase() === 'BLU')) {
    gateBadges.push({ label: '禁原盘', tone: 'warn' })
  }
  if (profile.l1?.require_freeleech) gateBadges.push({ label: '仅 Free', tone: 'neutral' })
  if (profile.l1?.max_size_gb_per_episode) {
    gateBadges.push({ label: `≤${profile.l1.max_size_gb_per_episode}G`, tone: 'neutral' })
  }

  const l1Count =
    (profile.l1?.blocked_resolutions?.length || 0) +
    (profile.l1?.blocked_sources?.length || 0) +
    (profile.l1?.exclude_patterns?.length || 0) +
    (profile.l1?.include_patterns?.length || 0) +
    (profile.l1?.block_dvp5 ? 1 : 0) +
    (profile.l1?.require_chinese_sub ? 1 : 0)

  return (
    <InstanceCardShell onClick={onEdit} disabledVisual={!enabled} dragProps={dragProps}>
      <div className="flex items-start gap-3 min-w-0">
        <DragHandleIcon visible={dragProps?.draggable} />
        <div
          className={cn(
            'h-[38px] w-[38px] rounded-[9px] shrink-0 flex items-center justify-center mt-0.5',
            isPreFilter
              ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
              : 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
          )}
        >
          <SlidersHorizontal className="h-4 w-4" />
        </div>

        <div className="flex-1 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span
                className={cn(
                  'h-[7px] w-[7px] rounded-full shrink-0',
                  enabled ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
                )}
              />
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate" title={profile.name}>
                {profile.name}
              </span>
            </div>

            <div className="flex items-center gap-0.5 shrink-0">
              <CardMoveActions label={`规则组 ${profile.name}`} dragProps={dragProps} />
              <CardIconAction title="删除规则组" danger onClick={onDelete}>
                <Trash2 className="h-3.5 w-3.5" />
              </CardIconAction>
            </div>
          </div>

          {tierChain && (
            <div className="mt-1 text-[11px] text-[var(--fg-secondary)] truncate" title={tierChain}>
              {tierChain}
              {!isPreFilter && tierCount > 3 ? ` 等 ${tierCount} 档` : ''}
            </div>
          )}

          <div className="mt-1.5 flex items-center gap-1.5 text-[11px] text-[var(--fg-muted)] flex-wrap">
            <span
              className={cn(
                'px-1.5 py-0.5 rounded text-[11px] max-w-full truncate',
                isPreFilter
                  ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)] font-medium'
                  : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
              )}
              title={scopeLabel}
            >
              {scopeLabel}
            </span>
            <span className="tabular-nums">
              {isPreFilter ? `${l1Count} 项 L1 红线` : `${tierCount} 档 · ${weightCount} 加权`}
            </span>
            {gateBadges.slice(0, 2).map(b => (
              <span
                key={b.label}
                className={cn(
                  'px-1.5 py-0.5 rounded text-[11px]',
                  b.tone === 'warn'
                    ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                    : b.tone === 'accent'
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                      : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                )}
              >
                {b.label}
              </span>
            ))}
          </div>
        </div>
      </div>
    </InstanceCardShell>
  )
}

/**
 * 6. 自定义规则摘要卡片（CustomRuleCard）
 */
export function CustomRuleCard({
  rule,
  referencedByCount = 0,
  onEdit,
  onDelete,
}: {
  rule: CustomFilterRule
  referencedByCount?: number
  onEdit: () => void
  onDelete: () => void
}) {
  const safeText = (v: unknown) => (typeof v === 'string' ? v.trim() : '')
  const incText = safeText(rule.include)
  const excText = safeText(rule.exclude)
  const sizeText = safeText(rule.size_range)
  const descText = safeText(rule.description)
  const exprSummary =
    incText ||
    (excText ? `排除: ${excText}` : '') ||
    (sizeText ? `体积: ${sizeText} GB` : '') ||
    descText ||
    '点击配置匹配条件'

  return (
    <InstanceCardShell onClick={onEdit}>
      <div className="flex items-center gap-3 min-w-0">
        <div className="h-[38px] w-[38px] rounded-[9px] shrink-0 flex items-center justify-center bg-[var(--status-info-soft)] text-[var(--status-info)]">
          <Filter className="h-4 w-4" />
        </div>

        <div className="flex-1 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate" title={rule.name}>
                {rule.name}
              </span>
              <span className="px-1.5 py-0.2 rounded font-mono text-[11px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] shrink-0">
                {rule.id}
              </span>
              {referencedByCount > 0 && (
                <span className="px-1.5 py-0.2 rounded text-[11px] bg-[var(--accent-soft)] text-[var(--accent-text)] shrink-0">
                  已联动 {referencedByCount} 组
                </span>
              )}
            </div>

            <div className="flex items-center gap-0.5 shrink-0">
              <CardIconAction title="删除规则" danger onClick={onDelete}>
                <Trash2 className="h-3.5 w-3.5" />
              </CardIconAction>
            </div>
          </div>

          <div className="mt-1 text-[11px] font-mono text-[var(--fg-muted)] truncate" title={exprSummary}>
            {exprSummary}
          </div>
        </div>
      </div>
    </InstanceCardShell>
  )
}

/**
 * 7. 折叠展开式目录整理卡片（DirectoryCard）
 * 默认折叠为高密度单行流水线卡片，点击展开编辑完整目录/监控/刮削/重命名与 115 STRM 联动配置。
 */
export function DirectoryCard({
  directory,
  index,
  storages,
  defaultExpanded = false,
  saving = false,
  resetVersion = 0,
  dragProps,
  onDirtyChange,
  onSave,
  onDelete,
}: {
  directory: TransferDirectoryConf
  index: number
  storages: StorageConf[]
  defaultExpanded?: boolean
  saving?: boolean
  resetVersion?: number
  dragProps?: CardDragProps
  onDirtyChange?: (dirty: boolean, draft: TransferDirectoryConf) => void
  onSave: (next: TransferDirectoryConf) => Promise<boolean> | boolean
  onDelete: () => void
}) {
  const uid = useId()
  const [expanded, setExpanded] = useState(defaultExpanded)
  const [draft, setDraft] = useState<TransferDirectoryConf>(() => structuredClone(directory))
  const [submitting, setSubmitting] = useState(false)
  const onDirtyChangeRef = useRef(onDirtyChange)
  onDirtyChangeRef.current = onDirtyChange

  useEffect(() => {
    if (!expanded) {
      setDraft(structuredClone(directory))
    }
  }, [directory, expanded])

  useEffect(() => {
    if (resetVersion > 0) {
      setDraft(structuredClone(directory))
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [resetVersion])

  const isDirty = JSON.stringify(draft) !== JSON.stringify(directory)

  useEffect(() => {
    onDirtyChangeRef.current?.(isDirty, draft)
  }, [isDirty, draft])

  useEffect(() => {
    return () => {
      onDirtyChangeRef.current?.(false, directory)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const storageOptions = (storages.length > 0
    ? storages
    : [
        { name: '本地存储', type: 'local' },
        { name: '115 网盘', type: 'u115' },
      ]
  ).map(st => ({
    value: st.type,
    label: `${st.name} (${st.type})`,
  }))

  const resolveStorageName = (type?: string) => {
    if (!type) return '本地'
    const found = storages.find(s => s.type === type)
    return found?.name || STORAGE_TYPE_META[type]?.label || type
  }

  const scopeLabel = [draft.media_type, draft.media_category].filter(Boolean).join(' · ') || '全部'
  const monitorLabel = MONITOR_TYPE_LABELS[draft.monitor_type ?? ''] || draft.monitor_type || '不整理'
  const transferLabel = TRANSFER_TYPE_LABELS[draft.transfer_type || ''] || draft.transfer_type || '移动'

  const updateDraft = <K extends keyof TransferDirectoryConf>(key: K, value: TransferDirectoryConf[K]) => {
    setDraft(prev => ({ ...prev, [key]: value }))
  }

  // 实时路径与跨存储策略预警
  const normalizePath = (p?: string) => (p || '').trim().replace(/\/+$/, '') || ''
  const srcStorage = (draft.storage || 'local').toLowerCase()
  const dstStorage = (draft.library_storage || 'local').toLowerCase()
  const srcPath = normalizePath(draft.download_path)
  const dstPath = normalizePath(draft.library_path)
  const needsOrganize = Boolean(draft.monitor_type)
  const warnings: string[] = []
  if (!srcPath) {
    warnings.push('源目录路径为空，自动整理与监控将无法定位源文件。')
  }
  if (needsOrganize && !dstPath) {
    warnings.push('已开启整理触发，但目标媒体库路径为空，入库将无法完成。')
  }
  if (needsOrganize && srcPath && dstPath && srcStorage === dstStorage && srcPath === dstPath) {
    warnings.push('源目录路径与目标媒体库路径相同，可能引发重复扫描或覆盖风险。')
  }
  if (needsOrganize && srcStorage !== dstStorage && (draft.transfer_type === 'link' || draft.transfer_type === 'move')) {
    warnings.push(
      draft.transfer_type === 'link'
        ? '跨存储（源存储与目标存储不同）不支持硬链接，请改选「复制」或「移动」。'
        : '跨存储选择「移动」会在传输完成后删除源文件，若需继续保种请改选「复制」。',
    )
  }

  const handleSaveClick = async () => {
    if (saving || submitting) return
    setSubmitting(true)
    try {
      const ok = await onSave(draft)
      if (ok) {
        setExpanded(false)
      }
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div
      draggable={!expanded && Boolean(dragProps?.draggable)}
      onDragStart={!expanded ? dragProps?.onDragStart : undefined}
      onDragOver={dragProps?.onDragOver}
      onDragLeave={dragProps?.onDragLeave}
      onDrop={dragProps?.onDrop}
      onDragEnd={dragProps?.onDragEnd}
      className={cn(
        'group transition-all duration-150 overflow-hidden',
        expanded
          ? 'rounded-[10px] border border-[var(--tile-selected-border)] bg-[var(--bg-surface)]'
          : 'mp-tile',
        dragProps?.isDragging && 'opacity-45',
        dragProps?.isDragOver && 'is-selected ring-2 ring-[var(--accent-primary)]/40',
      )}
    >
      {/* 折叠概览单行（4 栏 Grid：名称与范围 | 源→目标流水线 | 模式胶囊 | 展开/删除） */}
      <div
        role="button"
        tabIndex={0}
        aria-expanded={expanded}
        onClick={() => setExpanded(v => !v)}
        onKeyDown={e => {
          if (e.target !== e.currentTarget) return
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            setExpanded(v => !v)
          }
        }}
        className="px-3.5 py-2.5 grid grid-cols-1 lg:grid-cols-[minmax(200px,240px)_1fr_auto_auto] items-center gap-2.5 sm:gap-3 cursor-pointer select-none focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--accent-primary)]/40"
      >
        <div className="flex items-center gap-2.5 min-w-0">
          {!expanded && dragProps?.draggable && (
            <span
              title="按住拖拽调整整理目录优先级"
              aria-label="拖拽排序手柄"
              className="text-[var(--fg-muted)]/60 group-hover:text-[var(--fg-secondary)] cursor-grab active:cursor-grabbing -ml-1 shrink-0"
            >
              <GripVertical className="h-4 w-4" />
            </span>
          )}
          <span className="h-5 min-w-5 px-1 rounded-md bg-[var(--tile-bg)] text-[11px] font-semibold text-[var(--fg-muted)] tabular-nums inline-flex items-center justify-center shrink-0">
            #{index + 1}
          </span>
          <div className="h-8 w-8 rounded-lg bg-[var(--status-info-soft)] text-[var(--status-info)] flex items-center justify-center shrink-0">
            {expanded ? <FolderOpen className="h-4 w-4" /> : <FolderCog className="h-4 w-4" />}
          </div>
          <div className="min-w-0">
            <div className="flex items-center gap-1.5">
              <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">
                {draft.name || `目录 #${index + 1}`}
              </span>
              {isDirty && (
                <span className="h-1.5 w-1.5 rounded-full bg-[var(--status-warn)] shrink-0" title="有未保存改动" />
              )}
            </div>
            <div className="text-[11px] text-[var(--fg-muted)] truncate">{scopeLabel}</div>
          </div>
        </div>

        {/* 流水线路径带 */}
        <div className="flex items-center gap-1.5 flex-wrap lg:flex-nowrap min-w-0 text-xs">
          <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] shrink-0">
            {resolveStorageName(draft.storage)}
          </span>
          <span className="font-mono text-xs text-[var(--fg-primary)] truncate" title={draft.download_path}>
            {draft.download_path || '/downloads'}
          </span>
          {draft.monitor_type && (
            <>
              <ArrowRight className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
              <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-[var(--accent-soft)] text-[var(--accent-text)] text-[11px] shrink-0">
                {resolveStorageName(draft.library_storage)}
              </span>
              <span className="font-mono text-xs text-[var(--fg-primary)] truncate" title={draft.library_path}>
                {draft.library_path || '/media'}
              </span>
            </>
          )}
        </div>

        {/* 模式与整理方式胶囊 */}
        <div className="flex items-center gap-1.5 shrink-0">
          <Badge tone="neutral">{monitorLabel}</Badge>
          {draft.monitor_type && <Badge tone="accent">{transferLabel}</Badge>}
        </div>

        {/* 尾操作 */}
        <div className="flex items-center justify-end gap-1 shrink-0" onClick={e => e.stopPropagation()}>
          {(dragProps?.onMoveUp || dragProps?.onMoveDown) && (dragProps.canMoveUp || dragProps.canMoveDown) && (
            <>
              {dragProps.onMoveUp && (
                <button
                  type="button"
                  disabled={!dragProps.canMoveUp}
                  onClick={dragProps.onMoveUp}
                  title={`上移目录 ${draft.name || `#${index + 1}`}`}
                  aria-label={`上移目录 ${draft.name || `#${index + 1}`}`}
                  className="h-7 w-7 mp-touch-target rounded-md flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] disabled:opacity-35 disabled:pointer-events-none cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
                >
                  <ArrowUp className="h-3.5 w-3.5" />
                </button>
              )}
              {dragProps.onMoveDown && (
                <button
                  type="button"
                  disabled={!dragProps.canMoveDown}
                  onClick={dragProps.onMoveDown}
                  title={`下移目录 ${draft.name || `#${index + 1}`}`}
                  aria-label={`下移目录 ${draft.name || `#${index + 1}`}`}
                  className="h-7 w-7 mp-touch-target rounded-md flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] disabled:opacity-35 disabled:pointer-events-none cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
                >
                  <ArrowDown className="h-3.5 w-3.5" />
                </button>
              )}
            </>
          )}
          <button
            type="button"
            onClick={() => setExpanded(v => !v)}
            aria-label={expanded ? '收起目录配置' : '展开目录配置'}
            className="h-7 w-7 mp-touch-target rounded-md flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
          >
            {expanded ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
          </button>
          <button
            type="button"
            onClick={onDelete}
            title="删除目录配置"
            aria-label="删除目录配置"
            className="h-7 w-7 mp-touch-target rounded-md flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)] cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {/* 展开编辑区（对称 2 列无框 .mp-well） */}
      {expanded && (
        <div className="border-t border-[var(--mp-hairline)] p-4 space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div>
              <Label htmlFor={`dir-${index}-name`}>目录别名</Label>
              <Input
                id={`dir-${index}-name`}
                value={draft.name || ''}
                onChange={e => updateDraft('name', e.target.value)}
                placeholder="如：4K 电影自动硬链"
              />
            </div>
            <div>
              <Label htmlFor={`${uid}-media-type`}>适用媒体类型</Label>
              <Select
                id={`${uid}-media-type`}
                value={draft.media_type || ''}
                onValueChange={v => updateDraft('media_type', v)}
                options={[
                  { value: '', label: '全部' },
                  { value: '电影', label: '电影' },
                  { value: '电视剧', label: '电视剧' },
                ]}
              />
            </div>
            <div>
              <Label htmlFor={`dir-${index}-category`}>限定二级分类</Label>
              <Input
                id={`dir-${index}-category`}
                value={draft.media_category || ''}
                onChange={e => updateDraft('media_category', e.target.value)}
                placeholder="留空不限，如 日番 / 华语电影"
              />
            </div>
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-2 gap-3.5">
            {/* 左列：源目录与监控 */}
            <div className="mp-well p-3.5 space-y-3">
              <div className="text-xs font-semibold text-[var(--fg-primary)]">源目录与触发方式</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label htmlFor={`${uid}-storage`}>源存储</Label>
                  <Select
                    id={`${uid}-storage`}
                    value={draft.storage || 'local'}
                    onValueChange={v => updateDraft('storage', v)}
                    options={storageOptions}
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-monitor-type`}>自动整理触发</Label>
                  <Select
                    id={`${uid}-monitor-type`}
                    value={draft.monitor_type ?? 'downloader'}
                    onValueChange={v => updateDraft('monitor_type', v)}
                    options={[
                      { value: 'downloader', label: '下载器监控' },
                      { value: 'monitor', label: '目录实时监控' },
                      { value: 'manual', label: '仅手动整理' },
                      { value: '', label: '不整理' },
                    ]}
                  />
                </div>
                <div className="sm:col-span-2">
                  <Label htmlFor={`dir-${index}-src-path`}>源目录路径</Label>
                  <Input
                    id={`dir-${index}-src-path`}
                    value={draft.download_path || ''}
                    onChange={e => updateDraft('download_path', e.target.value)}
                    placeholder="/downloads"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-transfer-type`}>整理方式</Label>
                  <Select
                    id={`${uid}-transfer-type`}
                    value={draft.transfer_type || 'link'}
                    onValueChange={v => updateDraft('transfer_type', v)}
                    options={[
                      { value: 'link', label: '硬链接' },
                      { value: 'move', label: '移动' },
                      { value: 'copy', label: '复制' },
                      { value: 'softlink', label: '软链接' },
                    ]}
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-overwrite-mode`}>覆盖模式</Label>
                  <Select
                    id={`${uid}-overwrite-mode`}
                    value={draft.overwrite_mode || 'size'}
                    onValueChange={v => updateDraft('overwrite_mode', v)}
                    options={[
                      { value: 'size', label: '按文件大小覆盖' },
                      { value: 'latest', label: '仅保留最新' },
                      { value: 'never', label: '从不覆盖' },
                      { value: 'always', label: '总是覆盖' },
                    ]}
                  />
                </div>
              </div>
            </div>

            {/* 右列：媒体库入库 */}
            <div className="mp-well p-3.5 space-y-3">
              <div className="text-xs font-semibold text-[var(--fg-primary)]">目标媒体库与入库行为</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label htmlFor={`${uid}-library-storage`}>目标存储</Label>
                  <Select
                    id={`${uid}-library-storage`}
                    value={draft.library_storage || 'local'}
                    onValueChange={v => updateDraft('library_storage', v)}
                    options={storageOptions}
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-monitor-mode`}>监控模式</Label>
                  <Select
                    id={`${uid}-monitor-mode`}
                    value={draft.monitor_mode || 'fast'}
                    onValueChange={v => updateDraft('monitor_mode', v)}
                    options={[
                      { value: 'fast', label: '性能模式 (inotify)' },
                      { value: 'compatibility', label: '兼容模式 (轮询)' },
                    ]}
                  />
                </div>
                <div className="sm:col-span-2">
                  <Label htmlFor={`dir-${index}-dest-path`}>目标媒体库路径</Label>
                  <Input
                    id={`dir-${index}-dest-path`}
                    value={draft.library_path || ''}
                    onChange={e => updateDraft('library_path', e.target.value)}
                    placeholder="/media"
                    className="font-mono text-xs"
                  />
                </div>
                {draft.library_storage === 'u115' && (
                  <div className="sm:col-span-2">
                    <Label htmlFor={`dir-${index}-strm-dir`}>联动 STRM 输出目录</Label>
                    <Input
                      id={`dir-${index}-strm-dir`}
                      value={draft.strm_output_dir || ''}
                      onChange={e => updateDraft('strm_output_dir', e.target.value)}
                      placeholder="/media/strm"
                      className="font-mono text-xs"
                    />
                  </div>
                )}
              </div>

              <div className="grid grid-cols-2 gap-2 pt-1">
                <SettingSwitchTile
                  label="重命名入库"
                  checked={draft.renaming !== false}
                  onCheckedChange={v => updateDraft('renaming', v)}
                />
                <SettingSwitchTile
                  label="刮削元数据"
                  checked={draft.scraping !== false}
                  onCheckedChange={v => updateDraft('scraping', v)}
                />
                <SettingSwitchTile
                  label="按二级分类建目录"
                  checked={draft.library_category_folder !== false}
                  onCheckedChange={v => updateDraft('library_category_folder', v)}
                />
                <SettingSwitchTile
                  label="发送入库通知"
                  checked={draft.notify !== false}
                  onCheckedChange={v => updateDraft('notify', v)}
                />
              </div>
            </div>
          </div>

          {warnings.length > 0 && (
            <InlineNote tone="warn" role="alert">
              <div className="space-y-0.5">
                {warnings.map((msg, i) => (
                  <div key={i}>{msg}</div>
                ))}
              </div>
            </InlineNote>
          )}

          <div className="flex items-center justify-end gap-2 pt-1">
            <Button
              size="sm"
              variant="ghost"
              disabled={saving || submitting}
              onClick={() => {
                setDraft(structuredClone(directory))
                setExpanded(false)
              }}
            >
              <X className="h-3.5 w-3.5" /> 取消
            </Button>
            <Button
              size="sm"
              variant={isDirty ? 'primary' : 'secondary'}
              loading={saving || submitting}
              onClick={() => void handleSaveClick()}
            >
              <Save className="h-3.5 w-3.5" /> 保存目录
            </Button>
          </div>
        </div>
      )}
    </div>
  )
}
