import React, { Suspense, lazy, useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  AlertTriangle,
  ArrowDown,
  ArrowRight,
  ArrowUp,
  Bell,
  Bot,
  Check,
  CheckCircle2,
  ChevronDown,
  Clock,
  Cloud,
  Download,
  FileCode2,
  FolderCog,
  Globe,
  GripVertical,
  HardDrive,
  KeyRound,
  Loader2,
  MessageSquareText,
  MinusCircle,
  Play,
  Plus,
  RefreshCw,
  Rss,
  Save,
  Search,
  Server,
  Share2,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Swords,
  Tv,
  Upload,
  Wrench,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  ConfirmDialog,
  DangerConfirmDialog,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  HeaderTab,
  Input,
  Label,
  NumberInput,
  ProgressiveGrid,
  SegmentedControl,
  Select,
  StatusDot,
  Switch,
  Tooltip,
  TooltipContent,
  TooltipTrigger,
  UnsavedChangesBar,
  cn,
  toast,
  useUnsavedGuard,
  type HeaderTabItem,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import type { StorageStat } from '@/lib/api/types'
import {
  LEGACY_MODULE_TO_SECTION,
  SETTING_TABS,
  searchSettingJumpEntries,
  type AdvancedSettingTabId,
  type SettingJumpEntry,
  type SettingTabId,
} from './settingsCatalog'
import { hydrateSettingsForm, unwrapSettingValue } from './settingsHydrate'
import {
  DEFAULT_NOTIFICATION_SCENARIOS,
  MEDIA_CATEGORY_PRESETS,
  SEARCH_SOURCE_OPTIONS,
  SUBSCRIBE_BACKFILL_OPTIONS,
  SUBSCRIBE_SEARCH_INTERVAL_OPTIONS,
  TORRENT_PRIORITY_OPTIONS,
  createDefaultDirectory,
  createDefaultDownloader,
  createDefaultFilterProfile,
  createDefaultMediaServer,
  createDefaultNotification,
  createDefaultStorage,
  newSubscribeCategoryRuleId,
  normalizeSubscribeCategoryRule,
  serializeSubscribeCategoryRule,
  type CustomFilterRule,
  type DownloaderConf,
  type MediaServerConf,
  type NotificationConf,
  type NotificationSwitchItem,
  type NotificationSwitchScope,
  type ScrapingPolicyValue,
  type StorageConf,
  type StructuredFilterProfile,
  type SubscribeCategoryRule,
  type TransferDirectoryConf,
} from './settingsTypes'
import {
  SUBSCRIBE_EFFECT_OPTIONS,
  SUBSCRIBE_QUALITY_OPTIONS,
  SUBSCRIBE_RESOLUTION_OPTIONS,
} from '@/features/subscribe/subscribeHelpers'
import { DEFAULT_RENAME_FORMATS } from './renameFormatDefaults'
import { SecretInput } from './SecretInput'
import {
  AddInstanceCard,
  DirectoryCard,
  DownloaderCard,
  FieldHelpTip,
  FilterRuleGroupCard,
  MediaServerCard,
  NotificationChannelCard,
  SettingSectionCard,
  SettingSwitchTile,
  StorageCard,
  type CardDragProps,
} from './SettingCards'
import type { MediaServerSaveExtra } from './SettingModals'
import {
  NOTIFICATION_TEMPLATE_METAS,
  getDefaultNotificationTemplates,
  normalizeNotificationTemplates,
  type NotificationTemplateKey,
  type NotificationTemplatesMap,
} from './notificationTemplateMeta'

// 重型编辑器与二级配置弹窗全部按需懒加载，收瘦设置页首屏 Chunk
const LazyRenameFormatEditor = lazy(() =>
  import('./RenameFormatEditor').then(m => ({ default: m.RenameFormatEditor })),
)
const LazyDownloaderModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.DownloaderModal })),
)
const LazyMediaServerModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.MediaServerModal })),
)
const LazyStorageModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.StorageModal })),
)
const LazyNotificationChannelModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.NotificationChannelModal })),
)
const LazyAdvancedSettingsModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.AdvancedSettingsModal })),
)
const LazyCategoryYamlModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.CategoryYamlModal })),
)
const LazyFilterPkModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.FilterPkModal })),
)
const LazyNeoLexSandboxModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.NeoLexSandboxModal })),
)
const LazyRuleShareModal = lazy(() =>
  import('./SettingModals').then(m => ({ default: m.RuleShareModal })),
)
const LazyFilterRuleGroupModal = lazy(() =>
  import('./FilterRuleModals').then(m => ({ default: m.FilterRuleGroupModal })),
)
const LazySubscribeCategoryRuleModal = lazy(() =>
  import('./SubscribeCategoryRuleModal').then(m => ({ default: m.SubscribeCategoryRuleModal })),
)
const LazyNotificationTemplateDialog = lazy(() =>
  import('./NotificationTemplateDialog').then(m => ({ default: m.NotificationTemplateDialog })),
)

const VALID_TABS = new Set<string>(SETTING_TABS.map(t => t.id))

function asArray<T = any>(v: unknown): T[] {
  return Array.isArray(v) ? (v as T[]) : []
}

/** 为可拖拽/可排序列表生成不依赖索引位置的稳定唯一 React key */
function buildStableListKeys<T>(items: T[], getBase: (item: T) => string): string[] {
  const counts = new Map<string, number>()
  return items.map(item => {
    const raw = getBase(item).trim() || 'item'
    const seen = (counts.get(raw) || 0) + 1
    counts.set(raw, seen)
    return seen === 1 ? raw : `${raw}#${seen}`
  })
}

const TAB_ICONS: Record<SettingTabId, React.ReactNode> = {
  system: <Server className="h-4 w-4" />,
  directory: <FolderCog className="h-4 w-4" />,
  rule: <SlidersHorizontal className="h-4 w-4" />,
  search: <Search className="h-4 w-4" />,
  subscribe: <Rss className="h-4 w-4" />,
  notification: <Bell className="h-4 w-4" />,
  service: <Activity className="h-4 w-4" />,
}

interface SystemHealthModuleMeta {
  id: string
  name: string
  name_i18n?: string
  category?: string
  configured?: boolean
}

interface SystemHealthCheckState {
  status: 'idle' | 'checking' | 'ok' | 'error'
  message: string
  latencyMs?: number
}

interface SchedulerHistoryRow {
  id?: number
  job_id?: string
  job_name?: string
  status?: string
  duration_ms?: number
  error?: string
  started_at?: string
  finished_at?: string
}

interface SettingsManualSnapshot {
  app_domain: string
  api_token: string
  github_token: string
  tslm_mode: string
  tslm_endpoint: string
  tslm_token: string
  tslm_confidence: number
  tslm_timeout_ms: number
  emby_refresh_debounce: number
  scrap_source: string
  mounted_delete_empty_dirs: boolean
  transfer_mediainfo_probe: boolean
  movie_rename_format: string
  tv_rename_format: string
  customization_placeholder: string
  search_source: string
  search_timeout_sec: number
  search_resource_pages: number
  torrent_tag: string
  transfer_exclude_tags: string
  search_early_stop: boolean
  search_multiple_name: boolean
  search_filter_rule_groups: string[]
  torrent_priority: string[]
  subscribe_mode: string
  subscribe_rss_interval: number
  subscribe_search_interval: string
  subscribe_search_concurrency: number
  subscribe_search_timeout: number
  subscribe_local_check: boolean
  subscribe_filter_rule_groups: string[]
  best_version_filter_rule_groups: string[]
  notify_start_time: string
  notify_end_time: string
}

const SECTION_SNAPSHOT_KEYS = {
  basic: ['app_domain', 'api_token', 'github_token'],
  tslm: ['tslm_mode', 'tslm_endpoint', 'tslm_token', 'tslm_confidence', 'tslm_timeout_ms'],
  mediaservers: ['emby_refresh_debounce'],
  organize: [
    'scrap_source',
    'mounted_delete_empty_dirs',
    'transfer_mediainfo_probe',
    'movie_rename_format',
    'tv_rename_format',
    'customization_placeholder',
  ],
  search: [
    'search_source',
    'search_timeout_sec',
    'search_resource_pages',
    'torrent_tag',
    'transfer_exclude_tags',
    'search_early_stop',
    'search_multiple_name',
    'search_filter_rule_groups',
    'torrent_priority',
  ],
  subscribe: [
    'subscribe_mode',
    'subscribe_rss_interval',
    'subscribe_search_interval',
    'subscribe_search_concurrency',
    'subscribe_search_timeout',
    'subscribe_local_check',
    'subscribe_filter_rule_groups',
    'best_version_filter_rule_groups',
  ],
  notifSchedule: ['notify_start_time', 'notify_end_time'],
} as const satisfies Record<string, ReadonlyArray<keyof SettingsManualSnapshot>>

function buildManualSnapshot(
  cfg: Record<string, any>,
  searchFilterRuleGroups: string[],
  torrentPriority: string[],
  subscribeFilterRuleGroups: string[],
  bestVersionFilterRuleGroups: string[],
): SettingsManualSnapshot {
  return {
    app_domain: String(cfg.app_domain ?? ''),
    api_token: String(cfg.api_token ?? ''),
    github_token: String(cfg.github_token ?? ''),
    tslm_mode: String(cfg.tslm_mode ?? 'ingest_and_fallback'),
    tslm_endpoint: String(cfg.tslm_endpoint ?? 'http://127.0.0.1:8765'),
    tslm_token: String(cfg.tslm_token ?? ''),
    tslm_confidence: Number(cfg.tslm_confidence ?? 0.85) || 0.85,
    tslm_timeout_ms: Number(cfg.tslm_timeout_ms ?? 1800) || 1800,
    emby_refresh_debounce: Number(cfg.emby_refresh_debounce ?? 30),
    scrap_source: String(cfg.scrap_source ?? 'themoviedb'),
    mounted_delete_empty_dirs: Boolean(cfg.mounted_delete_empty_dirs),
    transfer_mediainfo_probe: Boolean(cfg.transfer_mediainfo_probe),
    movie_rename_format: String(cfg.movie_rename_format ?? ''),
    tv_rename_format: String(cfg.tv_rename_format ?? ''),
    customization_placeholder: String(cfg.customization_placeholder ?? ''),
    search_source: String(cfg.search_source ?? 'themoviedb'),
    search_timeout_sec: Number(cfg.search_timeout_sec ?? 25),
    search_resource_pages: Number(cfg.search_resource_pages ?? 1),
    torrent_tag: String(cfg.torrent_tag ?? ''),
    transfer_exclude_tags: String(cfg.transfer_exclude_tags ?? ''),
    search_early_stop: Boolean(cfg.search_early_stop),
    search_multiple_name: Boolean(cfg.search_multiple_name),
    search_filter_rule_groups: [...searchFilterRuleGroups],
    torrent_priority: [...torrentPriority],
    subscribe_mode: String(cfg.subscribe_mode ?? 'rss'),
    subscribe_rss_interval: Number(cfg.subscribe_rss_interval ?? 30),
    subscribe_search_interval: String(cfg.subscribe_search_interval ?? '24'),
    subscribe_search_concurrency: Number(cfg.subscribe_search_concurrency ?? 4),
    subscribe_search_timeout: Number(cfg.subscribe_search_timeout ?? 45),
    subscribe_local_check: Boolean(cfg.subscribe_local_check),
    subscribe_filter_rule_groups: [...subscribeFilterRuleGroups],
    best_version_filter_rule_groups: [...bestVersionFilterRuleGroups],
    notify_start_time: String(cfg.notify_start_time ?? '00:00'),
    notify_end_time: String(cfg.notify_end_time ?? '23:59'),
  }
}

function isSnapshotFieldEqual(a: unknown, b: unknown): boolean {
  if (Array.isArray(a) || Array.isArray(b)) {
    return JSON.stringify(a || []) === JSON.stringify(b || [])
  }
  return a === b
}

const INITIAL_SETTINGS_CFG: Record<string, any> = {
  // 系统基础
  app_domain: '',
  api_token: '',
  github_token: '',
  // 媒体服全局策略
  emby_refresh_debounce: 30,
  emby_delete_confirm: true,
  plex_local_refresh: true,
  // 站点认证与网络代理
  auth_primary_site: 'audiences',
  auth_backup_site: 'mteam',
  cookiecloud_host: '',
  cookiecloud_key: '',
  cookiecloud_password: '',
  cookiecloud_only_on_invalid: true,
  proxy_host: '',
  sentinel_fail_threshold: 3,
  // TSLM 外置模型网关
  tslm_mode: 'ingest_and_fallback',
  tslm_endpoint: 'http://127.0.0.1:8765',
  tslm_token: '',
  tslm_confidence: 0.85,
  tslm_timeout_ms: 1800,
  // 整理与重命名
  scrap_source: 'themoviedb',
  mounted_delete_empty_dirs: true,
  transfer_mediainfo_probe: false,
  transfer_exclude_words: 'sample,trailer,NCOP,NCED',
  rename_preset: 'standard',
  rename_media_tab: 'movie',
  movie_rename_format: DEFAULT_RENAME_FORMATS.movie,
  tv_rename_format: DEFAULT_RENAME_FORMATS.tv,
  customization_placeholder: '',
  // NeoLex 词表
  custom_identifiers: '',
  custom_release_groups: 'FRDS,ADWeb,HHWEB,ANi,LoliHouse',
  words_sync_sources: '',
  // 搜索 & 下载
  search_source: 'themoviedb',
  search_early_stop: true,
  search_timeout_sec: 25,
  torrent_tag: 'MoviePilot',
  search_resource_pages: 1,
  search_multiple_name: false,
  transfer_exclude_tags: 'keep,保种,seed',
  // 订阅（默认 RSS 轮询）
  subscribe_mode: 'rss',
  subscribe_rss_interval: 30,
  subscribe_search_interval: '24',
  subscribe_search_concurrency: 4,
  subscribe_search_timeout: 45,
  default_sub_rule_group: '默认 4K 洗版',
  best_version_rule_group: '默认 4K 洗版',
  subscribe_search_schedule: true,
  subscribe_local_check: true,
  first_download_backfill: true,
  // 通知时段
  notify_start_time: '00:00',
  notify_end_time: '23:59',
}

const TAB_LABELS: Record<SettingTabId, string> = Object.fromEntries(SETTING_TABS.map(t => [t.id, t.label])) as Record<
  SettingTabId,
  string
>

const VALID_BACKFILL_FIELD_SET = new Set(SUBSCRIBE_BACKFILL_OPTIONS.map(item => item.key))

interface RuleGroupOptionMeta {
  name: string
  isPreFilter?: boolean
  scopeLabel?: string
}

/**
 * 单轨有序过滤规则组选择器：
 * - 消除“上方选一遍 + 下方生效顺位再列一遍”的重复展示与嵌套卡片；
 * - 已启用规则组以垂直紧凑队列呈现，支持拖拽重排、↑/↓ 顺位微调与一键移除；
 * - 未启用规则组仅在有剩余项时收敛在底部极简添加区，全选时零冗余占位。
 */
function OrderedRuleGroupPicker({
  label,
  hint,
  help,
  options,
  optionMetas,
  value,
  emptyText = '未指定规则组，将跟随系统默认',
  onChange,
}: {
  label: string
  hint?: string
  help?: { summary: string; recommended?: string }
  options: string[]
  optionMetas?: Record<string, RuleGroupOptionMeta>
  value: string[]
  emptyText?: string
  onChange: (next: string[]) => void
}) {
  const [draggingName, setDraggingName] = useState<string | null>(null)
  const [dragOverName, setDragOverName] = useState<string | null>(null)

  const allOptions = useMemo(() => {
    const merged = [...options]
    for (const v of value) {
      if (v && !merged.includes(v)) merged.push(v)
    }
    if (merged.length === 0) merged.push('默认 4K 洗版')
    return merged
  }, [options, value])

  const unselectedOptions = useMemo(() => {
    const active = new Set(value)
    return allOptions.filter(name => !active.has(name))
  }, [allOptions, value])

  const addItem = (name: string) => {
    if (value.includes(name)) return
    onChange([...value, name])
  }

  const removeItem = (name: string) => {
    onChange(value.filter(v => v !== name))
  }

  const moveItem = (idx: number, delta: -1 | 1) => {
    const nextIdx = idx + delta
    if (nextIdx < 0 || nextIdx >= value.length) return
    const next = [...value]
    const [item] = next.splice(idx, 1)
    next.splice(nextIdx, 0, item)
    onChange(next)
  }

  const reorderByDrop = (sourceName: string, targetName: string) => {
    if (!sourceName || !targetName || sourceName === targetName) return
    const fromIdx = value.indexOf(sourceName)
    const toIdx = value.indexOf(targetName)
    if (fromIdx < 0 || toIdx < 0) return
    const next = [...value]
    const [moved] = next.splice(fromIdx, 1)
    next.splice(toIdx, 0, moved)
    onChange(next)
  }

  const allSelected = allOptions.length > 0 && unselectedOptions.length === 0

  return (
    <div className="mp-well rounded-xl overflow-hidden">
      {/* 顶栏：标题 + 计数 + 极简批量操作 */}
      <div className="px-3.5 py-2.5 flex items-center justify-between gap-2 border-b border-[var(--mp-hairline)]">
        <div className="flex items-center gap-1.5 min-w-0">
          <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0 truncate">{label}</div>
          {help && <FieldHelpTip label={label} summary={help.summary} recommended={help.recommended} />}
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
            {value.length > 0 ? `${value.length}/${allOptions.length}` : hint || '不限'}
          </span>
          {!allSelected && allOptions.length > 1 && (
            <button
              type="button"
              onClick={() => onChange([...value, ...unselectedOptions])}
              className="text-[11px] font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
            >
              全选
            </button>
          )}
          {value.length > 0 && (
            <button
              type="button"
              onClick={() => onChange([])}
              className="text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
            >
              清空
            </button>
          )}
        </div>
      </div>

      {/* 已生效顺位队列（支持拖拽与 ↑/↓ 调整，每条规则组仅出现一次） */}
      {value.length > 0 ? (
        <ul
          aria-label={`${label}生效顺位`}
          className="divide-y divide-[var(--border-subtle)]/70"
        >
          {value.map((name, idx) => {
            const meta = optionMetas?.[name]
            const isDragging = draggingName === name
            const isDragOver = dragOverName === name && draggingName !== name
            return (
              <li
                key={name}
                draggable={value.length > 1}
                onDragStart={e => {
                  setDraggingName(name)
                  e.dataTransfer.effectAllowed = 'move'
                  e.dataTransfer.setData('text/plain', name)
                }}
                onDragOver={e => {
                  if (!draggingName || draggingName === name) return
                  e.preventDefault()
                  e.dataTransfer.dropEffect = 'move'
                  setDragOverName(name)
                }}
                onDragLeave={() => {
                  if (dragOverName === name) setDragOverName(null)
                }}
                onDrop={e => {
                  e.preventDefault()
                  const src = draggingName || e.dataTransfer.getData('text/plain')
                  reorderByDrop(src, name)
                  setDraggingName(null)
                  setDragOverName(null)
                }}
                onDragEnd={() => {
                  setDraggingName(null)
                  setDragOverName(null)
                }}
                className={cn(
                  'group flex items-center gap-2 px-3 py-1.5 text-xs transition-colors select-none',
                  value.length > 1 && 'cursor-grab active:cursor-grabbing',
                  'hover:bg-[var(--tile-hover-bg)]/60',
                  isDragging && 'opacity-45 bg-[var(--accent-soft)]/50',
                  isDragOver && 'shadow-[inset_0_2px_0_0_var(--accent-primary)] bg-[var(--accent-soft)]/35',
                )}
              >
                {value.length > 1 && (
                  <GripVertical
                    aria-hidden="true"
                    className="h-3.5 w-3.5 text-[var(--fg-muted)]/60 group-hover:text-[var(--fg-secondary)] shrink-0 transition-colors"
                  />
                )}
                <span className="w-5 text-right text-[11px] font-semibold tabular-nums text-[var(--accent-text)] shrink-0">
                  {String(idx + 1).padStart(2, '0')}
                </span>
                <span className="font-medium text-[var(--fg-primary)] truncate shrink-0 max-w-[68%]" title={name}>
                  {name}
                </span>
                {meta?.isPreFilter ? (
                  <span className="px-1.5 py-0.5 rounded text-[11px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] shrink-0">
                    前置
                  </span>
                ) : meta?.scopeLabel && meta.scopeLabel !== name ? (
                  <span
                    className="text-[11px] text-[var(--fg-muted)] truncate flex-1 min-w-0 hidden sm:inline"
                    title={meta.scopeLabel}
                  >
                    {meta.scopeLabel}
                  </span>
                ) : null}

                <div className="ml-auto flex items-center gap-0.5 shrink-0 opacity-75 sm:opacity-45 group-hover:opacity-100 group-focus-within:opacity-100 transition-opacity">
                  {value.length > 1 && (
                    <>
                      <button
                        type="button"
                        disabled={idx === 0}
                        onClick={() => moveItem(idx, -1)}
                        title={`上移「${name}」优先级`}
                        aria-label={`上移 ${name}`}
                        className="mp-touch-target h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--bg-surface)] disabled:opacity-25 disabled:pointer-events-none cursor-pointer transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
                      >
                        <ArrowUp className="h-3 w-3" />
                      </button>
                      <button
                        type="button"
                        disabled={idx === value.length - 1}
                        onClick={() => moveItem(idx, 1)}
                        title={`下移「${name}」优先级`}
                        aria-label={`下移 ${name}`}
                        className="mp-touch-target h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--bg-surface)] disabled:opacity-25 disabled:pointer-events-none cursor-pointer transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
                      >
                        <ArrowDown className="h-3 w-3" />
                      </button>
                    </>
                  )}
                  <button
                    type="button"
                    onClick={() => removeItem(name)}
                    title={`移出「${name}」`}
                    aria-label={`移出 ${name}`}
                    className="mp-touch-target h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--bg-surface)] cursor-pointer transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40"
                  >
                    <X className="h-3 w-3" />
                  </button>
                </div>
              </li>
            )
          })}
        </ul>
      ) : (
        <div className="px-3.5 py-3 text-xs text-[var(--fg-muted)]">{emptyText}</div>
      )}

      {/* 待添加区：仅当存在未选规则组时出现，全选时完全收起 */}
      {unselectedOptions.length > 0 && (
        <div className="px-3 py-2 border-t border-[var(--mp-hairline)] bg-[var(--bg-surface)]/45">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[11px] text-[var(--fg-muted)] mr-0.5 shrink-0">添加：</span>
            {unselectedOptions.map(name => (
              <button
                key={name}
                type="button"
                onClick={() => addItem(name)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-xs font-medium bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
              >
                <Plus className="h-3 w-3 text-[var(--fg-muted)]" />
                <span>{name}</span>
              </button>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

export default function SettingsPage() {
  const idPrefix = useId()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  // 当前吸顶主分类 Tab
  const initialTab = (() => {
    const rawTab = searchParams.get('tab')
    if (rawTab && VALID_TABS.has(rawTab)) return rawTab as SettingTabId
    const legacyMod = searchParams.get('module')
    if (legacyMod && LEGACY_MODULE_TO_SECTION[legacyMod]) return LEGACY_MODULE_TO_SECTION[legacyMod].tab
    return 'system'
  })()
  const [activeTab, setActiveTab] = useState<SettingTabId>(initialTab)

  // 全局配置搜索跳板状态
  const [jumpQuery, setJumpQuery] = useState('')
  const [jumpOpen, setJumpOpen] = useState(false)
  const [jumpHighlightIdx, setJumpHighlightIdx] = useState(0)
  const [pulseSectionId, setPulseSectionId] = useState<string | null>(null)
  const pulseTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const searchBoxRef = useRef<HTMLDivElement | null>(null)
  const searchInputRef = useRef<HTMLInputElement | null>(null)
  const jumpOptionRefs = useRef<Array<HTMLButtonElement | null>>([])
  const [confirmRegenTokenOpen, setConfirmRegenTokenOpen] = useState(false)

  // 弹窗状态
  const [advancedModal, setAdvancedModal] = useState<{ open: boolean; tab: AdvancedSettingTabId }>({
    open: false,
    tab: 'system',
  })
  const [dlModal, setDlModal] = useState<{ open: boolean; index: number; item: DownloaderConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [msModal, setMsModal] = useState<{ open: boolean; index: number; item: MediaServerConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [storageModal, setStorageModal] = useState<{ open: boolean; index: number; item: StorageConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [notifModal, setNotifModal] = useState<{ open: boolean; index: number; item: NotificationConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [filterModal, setFilterModal] = useState<{ open: boolean; index: number; item: StructuredFilterProfile | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [subCatModal, setSubCatModal] = useState<{ open: boolean; index: number; item: SubscribeCategoryRule | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [categoryModalOpen, setCategoryModalOpen] = useState(false)
  const [filterPkModalOpen, setFilterPkModalOpen] = useState(false)
  const [neolexModalOpen, setNeolexModalOpen] = useState(false)
  const [ruleShareModal, setRuleShareModal] = useState<{ open: boolean; mode: 'export' | 'import' }>({
    open: false,
    mode: 'export',
  })
  const [notifTemplateModal, setNotifTemplateModal] = useState<{ open: boolean; type: NotificationTemplateKey }>({
    open: false,
    type: 'organizeSuccess',
  })
  const [newlyAddedDirIdx, setNewlyAddedDirIdx] = useState<number | null>(null)

  // 卡片原生拖拽排序状态
  const [cardDrag, setCardDrag] = useState<{ group: string; fromIndex: number; overIndex: number } | null>(null)
  const draggedRecentlyRef = useRef(false)

  // 单项动作加载锁与高危删除二次确认状态
  const [testingDlName, setTestingDlName] = useState<string | null>(null)
  const [refreshingMsName, setRefreshingMsName] = useState<string | null>(null)
  const [testingNotifName, setTestingNotifName] = useState<string | null>(null)
  const [runningJobId, setRunningJobId] = useState<string | null>(null)
  const [moduleCheckMap, setModuleCheckMap] = useState<Record<string, SystemHealthCheckState>>({})
  const [checkingAllModules, setCheckingAllModules] = useState(false)
  const healthRunGenRef = useRef(0)
  const [savingSection, setSavingSection] = useState<string | null>(null)
  const [pendingDelete, setPendingDelete] = useState<{
    kind: 'downloader' | 'mediaServer' | 'storage' | 'directory' | 'filterProfile' | 'notification'
    index: number
    title: string
    description: string
  } | null>(null)
  const [deletingConfirm, setDeletingConfirm] = useState(false)
  const [tslmProbeResult, setTslmProbeResult] = useState<{
    ok: boolean
    model_hash?: string
    version?: string
    latency_ms?: number
  } | null>(null)

  // 点击外部关闭搜索跳板下拉
  useEffect(() => {
    const onDocClick = (e: MouseEvent) => {
      if (searchBoxRef.current && !searchBoxRef.current.contains(e.target as Node)) {
        setJumpOpen(false)
      }
    }
    document.addEventListener('mousedown', onDocClick)
    return () => document.removeEventListener('mousedown', onDocClick)
  }, [])

  // 触发 2 秒卡片脉冲高亮（清理定时避免卸载后触发）
  const scrollTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  useEffect(() => {
    return () => {
      if (scrollTimerRef.current) clearTimeout(scrollTimerRef.current)
      if (pulseTimerRef.current) clearTimeout(pulseTimerRef.current)
    }
  }, [])

  const triggerScrollPulse = (sectionId: string) => {
    if (scrollTimerRef.current) clearTimeout(scrollTimerRef.current)
    if (pulseTimerRef.current) clearTimeout(pulseTimerRef.current)
    setPulseSectionId(null)
    scrollTimerRef.current = setTimeout(() => {
      const el = document.getElementById(sectionId)
      el?.scrollIntoView?.({ behavior: 'smooth', block: 'center' })
      setPulseSectionId(sectionId)
      pulseTimerRef.current = setTimeout(() => setPulseSectionId(null), 2050)
    }, 90)
  }

  // URL 查询参数定位（兼容 ?tab=...&section=...、已迁移的 ?tab=cloud 和旧 ?module=...）
  useEffect(() => {
    const qTab = searchParams.get('tab')
    const qSec = searchParams.get('section')
    const qMod = searchParams.get('module')
    if (qTab === 'cloud') {
      navigate(qSec === 'sec-cloud-neowarp' ? '/cloud?tab=neowarp' : '/cloud?tab=settings', { replace: true })
      return
    }
    if (qTab && VALID_TABS.has(qTab)) {
      setActiveTab(qTab as SettingTabId)
      if (qSec) triggerScrollPulse(qSec)
      return
    }
    if (qMod && LEGACY_MODULE_TO_SECTION[qMod]) {
      const target = LEGACY_MODULE_TO_SECTION[qMod]
      if (target.externalPath) {
        navigate(target.externalPath, { replace: true })
        return
      }
      setActiveTab(target.tab)
      triggerScrollPulse(target.sectionId)
    }
  }, [searchParams, navigate])

  const handleTabChange = (nextTab: string) => {
    if (nextTab === activeTab) return
    const tab = nextTab as SettingTabId
    setActiveTab(tab)
    setSearchParams({ tab }, { replace: true })
  }

  const handleJumpSelect = (entry: SettingJumpEntry) => {
    setJumpOpen(false)
    setJumpQuery('')
    setJumpHighlightIdx(0)
    const executeJump = (resetDirty = false) => {
      if (resetDirty) resetDirtyToBaseline()
      if (entry.externalPath) {
        navigate(entry.externalPath)
        return
      }
      if (entry.id === 'sec-cloud-u115' || entry.id === 'sec-cloud-upload-policy') {
        navigate('/cloud?tab=settings')
        return
      }
      setActiveTab(entry.tab)
      setSearchParams({ tab: entry.tab, section: entry.sectionId }, { replace: true })
      if (entry.advancedTab) {
        setAdvancedModal({ open: true, tab: entry.advancedTab })
        return
      }
      if (entry.openModal === 'category') {
        setCategoryModalOpen(true)
        return
      }
      if (entry.openModal === 'filterPk') {
        setFilterPkModalOpen(true)
        return
      }
      if (entry.openModal === 'neolex') {
        setNeolexModalOpen(true)
        return
      }
      triggerScrollPulse(entry.sectionId)
    }

    if (entry.externalPath || entry.id === 'sec-cloud-u115' || entry.id === 'sec-cloud-upload-policy') {
      confirmLeave(() => executeJump(true))
      return
    }
    executeJump(false)
  }

  // ==================== 后端真实数据加载（100% 承接既有端点与水合契约） ====================

  const envQ = useQuery({
    queryKey: ['system', 'env'],
    queryFn: async () => {
      const res = await api.get<{ data?: Record<string, any> } | Record<string, any>>('system/env', {
        reveal: 'all',
      })
      return (res && 'data' in res && res.data ? res.data : res) as Record<string, any>
    },
  })

  const settingsBundleQ = useQuery({
    queryKey: ['system', 'settings-hydration'],
    queryFn: async () => {
      const isNotFoundError = (err: unknown): boolean =>
        Boolean(err && typeof err === 'object' && 'status' in err && (err as { status?: unknown }).status === 404)
      const failedKeys: string[] = []
      const fetchKey = async (key: string) => {
        try {
          const res = await api.get(`system/setting/${encodeURIComponent(key)}`, { reveal: '1' })
          return unwrapSettingValue(res)
        } catch (err) {
          if (isNotFoundError(err)) return null
          failedKeys.push(key)
          return null
        }
      }
      const fetchMediaProxyConfig = async () => {
        try {
          const res = await api.get<{ data?: Record<string, any> } | Record<string, any>>('mediaproxy/config', {
            reveal: '1',
          })
          return res && typeof res === 'object' && 'data' in res && res.data ? res.data : res
        } catch (err) {
          if (isNotFoundError(err)) return null
          failedKeys.push('MediaProxyConfig')
          return null
        }
      }
      const [
        downloaders,
        mediaServers,
        storages,
        u115StrmConfig,
        cloud115Config,
        extModelConfig,
        notifications,
        directories,
        customIdentifiers,
        customReleaseGroups,
        wordsSyncSources,
        transferExcludeTags,
        transferExcludeWords,
        structuredFilterProfiles,
        customFilterRules,
        torrentsPriority,
        indexerSites,
        rssSites,
        notificationSwitchs,
        subscribeCategoryRules,
        subscribeBackfillFields,
        siteNetwork,
        mountedLocalDiskDeleteEmptyDirs,
        transferMediaInfoProbe,
        searchStrategy,
        filterSubscribeStrategy,
        searchSourceSetting,
        searchFilterRuleGroups,
        subscribeFilterRuleGroups,
        bestVersionFilterRuleGroups,
        notificationTemplates,
        plexPartialRefresh,
        mediaProxyConfig,
      ] = await Promise.all([
        fetchKey('Downloaders'),
        fetchKey('MediaServers'),
        fetchKey('Storages'),
        fetchKey('U115StrmConfig'),
        fetchKey('Cloud115Config'),
        fetchKey('ExtModelConfig'),
        fetchKey('Notifications'),
        fetchKey('Directories'),
        fetchKey('CustomIdentifiers'),
        fetchKey('CustomReleaseGroups'),
        fetchKey('WordsSyncSources'),
        fetchKey('TransferExcludeTags'),
        fetchKey('TransferExcludeWords'),
        fetchKey('StructuredFilterProfiles'),
        fetchKey('CustomFilterRules'),
        fetchKey('TorrentsPriority'),
        fetchKey('IndexerSites'),
        fetchKey('RssSites'),
        fetchKey('NotificationSwitchs'),
        fetchKey('SubscribeCategoryRules'),
        fetchKey('SubscribeDownloadBackfill'),
        fetchKey('SiteNetwork'),
        fetchKey('MountedLocalDiskDeleteEmptyDirs'),
        fetchKey('TransferMediaInfoProbe'),
        fetchKey('SearchStrategy'),
        fetchKey('FilterSubscribeStrategy'),
        fetchKey('SEARCH_SOURCE'),
        fetchKey('SearchFilterRuleGroups'),
        fetchKey('SubscribeFilterRuleGroups'),
        fetchKey('BestVersionFilterRuleGroups'),
        fetchKey('NotificationTemplates'),
        fetchKey('PlexPartialRefresh'),
        fetchMediaProxyConfig(),
      ])
      return {
        values: {
          downloaders,
          mediaServers,
          storages,
          u115StrmConfig,
          cloud115Config,
          extModelConfig,
          notifications,
          directories,
          customIdentifiers,
          customReleaseGroups,
          wordsSyncSources,
          transferExcludeTags,
          transferExcludeWords,
          structuredFilterProfiles,
          customFilterRules,
          torrentsPriority,
          indexerSites,
          rssSites,
          notificationSwitchs,
          subscribeCategoryRules,
          subscribeBackfillFields,
          siteNetwork,
          mountedLocalDiskDeleteEmptyDirs,
          transferMediaInfoProbe,
          searchStrategy,
          filterSubscribeStrategy,
          searchSourceSetting,
          searchFilterRuleGroups,
          subscribeFilterRuleGroups,
          bestVersionFilterRuleGroups,
          notificationTemplates,
          plexPartialRefresh,
          mediaProxyConfig,
        },
        failedKeys,
      }
    },
  })

  const sitesQ = useQuery({
    queryKey: ['site', 'list-for-settings'],
    queryFn: async () => {
      const res = await api.get<any>('site').catch(() => [])
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list as Array<{ id: number; name: string; domain?: string; is_active?: boolean; public?: number }>
    },
    enabled: activeTab === 'search' || activeTab === 'subscribe',
  })

  const categoryConfigQ = useQuery({
    queryKey: ['media', 'category', 'config'],
    queryFn: async () => {
      const res = await api.get<any>('media/category/config').catch(() => null)
      const data = res && typeof res === 'object' && 'data' in res ? res.data : res
      const movieOrder: string[] = Array.isArray(data?.movie_order)
        ? data.movie_order.map(String).filter(Boolean)
        : data?.movie && typeof data.movie === 'object'
          ? Object.keys(data.movie)
          : []
      const tvOrder: string[] = Array.isArray(data?.tv_order)
        ? data.tv_order.map(String).filter(Boolean)
        : data?.tv && typeof data.tv === 'object'
          ? Object.keys(data.tv)
          : []
      return {
        loaded: movieOrder.length > 0 || tvOrder.length > 0,
        movie: movieOrder,
        tv: tvOrder,
      }
    },
    enabled: activeTab === 'subscribe',
    staleTime: 60_000,
  })

  const schedulesQ = useQuery({
    queryKey: ['dashboard', 'schedule'],
    queryFn: async () => {
      const res = await api
        .get<Array<{ id: string; name: string; status: string; next_run: string }>>('dashboard/schedule')
        .catch(() => [])
      return Array.isArray(res) ? res : []
    },
    enabled: activeTab === 'service',
    placeholderData: keepPreviousData,
  })

  const scheduleHistoryQ = useQuery({
    queryKey: ['dashboard', 'schedule', 'history'],
    queryFn: async () => {
      const res = await api.get<any>('dashboard/schedule/history', { limit: 8 }).catch(() => [])
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list as SchedulerHistoryRow[]
    },
    enabled: activeTab === 'service',
    placeholderData: keepPreviousData,
  })

  const healthModulesQ = useQuery({
    queryKey: ['system', 'modulelist'],
    queryFn: async () => {
      const res = await api
        .get<{ data?: { modules?: SystemHealthModuleMeta[] } | SystemHealthModuleMeta[] } | SystemHealthModuleMeta[]>(
          'system/modulelist',
        )
        .catch(() => null)
      if (!res) return []
      const raw = typeof res === 'object' && 'data' in res ? res.data : res
      if (Array.isArray(raw)) return raw
      if (raw && typeof raw === 'object' && 'modules' in raw && Array.isArray(raw.modules)) return raw.modules
      return []
    },
    enabled: activeTab === 'service',
    staleTime: 60_000,
    placeholderData: keepPreviousData,
  })

  const downloaderStatQ = useQuery({
    queryKey: ['dashboard', 'downloader'],
    queryFn: () =>
      api.get<{ download_speed?: number; upload_speed?: number }>('dashboard/downloader').catch(() => null),
    enabled: activeTab === 'system',
    refetchInterval: activeTab === 'system' ? 5000 : false,
  })

  const storageStatQ = useQuery({
    queryKey: ['dashboard', 'storage'],
    queryFn: () => api.get<StorageStat>('dashboard/storage').catch(() => null),
    enabled: activeTab === 'directory',
  })

  // ==================== 6 类实例数组 + 目录数组状态（从水合包同步） ====================

  const [downloaders, setDownloaders] = useState<DownloaderConf[]>([])
  const [mediaServers, setMediaServers] = useState<MediaServerConf[]>([])
  const [storages, setStorages] = useState<StorageConf[]>([])
  const [directories, setDirectories] = useState<TransferDirectoryConf[]>([])
  const [notifications, setNotifications] = useState<NotificationConf[]>([])
  const [filterProfiles, setFilterProfiles] = useState<StructuredFilterProfile[]>([])
  const [customRules, setCustomRules] = useState<CustomFilterRule[]>([])
  const [torrentPriority, setTorrentPriority] = useState<string[]>(['torrent', 'site', 'seeder'])
  const [selectedSearchSites, setSelectedSearchSites] = useState<number[]>([])
  const [selectedRssSites, setSelectedRssSites] = useState<number[]>([])
  const [notifSwitches, setNotifSwitches] = useState<NotificationSwitchItem[]>(DEFAULT_NOTIFICATION_SCENARIOS)
  const [subCategoryRules, setSubCategoryRules] = useState<SubscribeCategoryRule[]>([])
  const [backfillFields, setBackfillFields] = useState<string[]>([])
  const [savingSubAutoFill, setSavingSubAutoFill] = useState(false)
  const [savingBackfill, setSavingBackfill] = useState(false)
  // 高频即时生效项的原地微反馈（1.6s 显示「✓ 已保存」，不再用全局 Toast 遮挡连续点击）
  const [instantSavedMap, setInstantSavedMap] = useState<Record<string, boolean>>({})
  const instantTimersRef = useRef<Record<string, number>>({})

  const flashInstantSaved = (key: string) => {
    const prevTimer = instantTimersRef.current[key]
    if (prevTimer) window.clearTimeout(prevTimer)
    setInstantSavedMap(prev => ({ ...prev, [key]: true }))
    instantTimersRef.current[key] = window.setTimeout(() => {
      setInstantSavedMap(prev => {
        if (!prev[key]) return prev
        const next = { ...prev }
        delete next[key]
        return next
      })
      delete instantTimersRef.current[key]
    }, 1600)
  }

  useEffect(() => {
    const timers = instantTimersRef.current
    return () => {
      for (const id of Object.values(timers)) window.clearTimeout(id)
    }
  }, [])
  const [searchFilterRuleGroups, setSearchFilterRuleGroups] = useState<string[]>([])
  const [subscribeFilterRuleGroups, setSubscribeFilterRuleGroups] = useState<string[]>([])
  const [bestVersionFilterRuleGroups, setBestVersionFilterRuleGroups] = useState<string[]>([])
  const [notificationTemplates, setNotificationTemplates] = useState<NotificationTemplatesMap>(() =>
    getDefaultNotificationTemplates(),
  )

  // 常规表单状态（由 hydrateSettingsForm 水合）
  const [cfg, setCfg] = useState<Record<string, any>>(() => ({ ...INITIAL_SETTINGS_CFG }))
  const [baseline, setBaseline] = useState<SettingsManualSnapshot>(() =>
    buildManualSnapshot(INITIAL_SETTINGS_CFG, [], ['torrent', 'site', 'seeder'], [], []),
  )
  const baselineRef = useRef(baseline)
  baselineRef.current = baseline

  const setField = (k: string, v: any) => setCfg(prev => ({ ...prev, [k]: v }))

  // 重命名模板实时预览（防抖 300ms 调后端 GET transfer/name 渲染）
  const activeRenameTab: 'movie' | 'tv' = cfg.rename_media_tab === 'tv' ? 'tv' : 'movie'
  const activeRenameFormat =
    activeRenameTab === 'movie' ? String(cfg.movie_rename_format || '') : String(cfg.tv_rename_format || '')
  const [debouncedRenameReq, setDebouncedRenameReq] = useState<{ tab: 'movie' | 'tv'; format: string }>({
    tab: activeRenameTab,
    format: activeRenameFormat,
  })
  useEffect(() => {
    const t = window.setTimeout(() => {
      setDebouncedRenameReq({ tab: activeRenameTab, format: activeRenameFormat })
    }, 300)
    return () => window.clearTimeout(t)
  }, [activeRenameTab, activeRenameFormat])

  const renamePreviewQ = useQuery({
    queryKey: ['transfer', 'name-preview', debouncedRenameReq.tab, debouncedRenameReq.format],
    queryFn: async () => {
      const isMovie = debouncedRenameReq.tab === 'movie'
      const res = await api.get<{
        success?: boolean
        message?: string
        data?: { name?: string }
        name?: string
      }>('transfer/name', {
        filename: isMovie
          ? 'Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.H.265-FRDS.mkv'
          : 'Sousou.no.Frieren.S01E28.2023.1080p.WEB-DL.AAC2.0.H.264-ANi.mkv',
        filetype: isMovie ? '电影' : '电视剧',
        format: debouncedRenameReq.format.trim() || undefined,
      })
      return {
        success: res?.success !== false,
        message: res?.message || '',
        name: res?.data?.name || res?.name || '',
      }
    },
    enabled: activeTab === 'directory',
    retry: false,
  })

  const bundleValues = settingsBundleQ.data?.values
  const failedSettingKeys = settingsBundleQ.data?.failedKeys || []
  const failedKeySet = useMemo(() => new Set(failedSettingKeys), [failedSettingKeys])
  const hasLoadFailure = envQ.isError || settingsBundleQ.isError || failedSettingKeys.length > 0

  const guardSettingWrite = (keys: string[] = [], requireEnv = false): boolean => {
    const blocked =
      (requireEnv && envQ.isError) ||
      (keys.length > 0 && (settingsBundleQ.isError || keys.some(k => failedKeySet.has(k))))
    if (!blocked) return true
    toast.error('部分配置加载失败，为防误覆盖生产配置已暂停保存，请先重新加载')
    return false
  }

  // 水合表单与全量列表
  const hydrated = useMemo(
    () =>
      hydrateSettingsForm({
        env: envQ.data,
        ...(bundleValues || {}),
      }),
    [envQ.data, bundleValues],
  )

  useEffect(() => {
    const env = envQ.data || {}
    const extraPatch: Record<string, any> = {}
    if (env.APP_DOMAIN !== undefined && env.APP_DOMAIN !== null) extraPatch.app_domain = String(env.APP_DOMAIN)
    if (env.API_TOKEN !== undefined && env.API_TOKEN !== null) extraPatch.api_token = String(env.API_TOKEN)
    if (env.GITHUB_TOKEN !== undefined && env.GITHUB_TOKEN !== null) extraPatch.github_token = String(env.GITHUB_TOKEN)
    if (env.SEARCH_SOURCE !== undefined && env.SEARCH_SOURCE !== null) extraPatch.search_source = String(env.SEARCH_SOURCE)
    if (env.SCRAP_SOURCE !== undefined && env.SCRAP_SOURCE !== null) extraPatch.scrap_source = String(env.SCRAP_SOURCE)
    if (env.SUBSCRIBE_MODE !== undefined && env.SUBSCRIBE_MODE !== null) extraPatch.subscribe_mode = String(env.SUBSCRIBE_MODE)
    if (env.SUBSCRIBE_RSS_INTERVAL !== undefined && env.SUBSCRIBE_RSS_INTERVAL !== null && env.SUBSCRIBE_RSS_INTERVAL !== '') {
      extraPatch.subscribe_rss_interval = Number(env.SUBSCRIBE_RSS_INTERVAL)
    }
    if (typeof env.MESSAGER_TIME_RANGE === 'string' && env.MESSAGER_TIME_RANGE.includes('-')) {
      const [s, e] = env.MESSAGER_TIME_RANGE.split('-')
      if (s?.trim()) extraPatch.notify_start_time = s.trim()
      if (e?.trim()) extraPatch.notify_end_time = e.trim()
    }

    if (
      !failedKeySet.has('PlexPartialRefresh') &&
      typeof bundleValues?.plexPartialRefresh === 'boolean' &&
      env.PLEX_LOCAL_REFRESH === undefined
    ) {
      extraPatch.plex_local_refresh = bundleValues.plexPartialRefresh
    }

    if (Object.keys(hydrated.patch).length > 0 || Object.keys(extraPatch).length > 0) {
      const mergedPatch = { ...hydrated.patch, ...extraPatch }
      const snapPatch: Partial<SettingsManualSnapshot> = {}
      for (const key of Object.keys(mergedPatch)) {
        if (key in baselineRef.current) {
          ;(snapPatch as Record<string, unknown>)[key] = mergedPatch[key]
        }
      }
      const nextBase = buildManualSnapshot(
        { ...baselineRef.current, ...snapPatch },
        baselineRef.current.search_filter_rule_groups,
        baselineRef.current.torrent_priority,
        baselineRef.current.subscribe_filter_rule_groups,
        baselineRef.current.best_version_filter_rule_groups,
      )

      setCfg(prev => {
        const next = { ...prev }
        const prevSnap = buildManualSnapshot(prev, [], [], [], [])
        for (const [k, v] of Object.entries(mergedPatch)) {
          if (k in prevSnap) {
            const sk = k as keyof SettingsManualSnapshot
            if (isSnapshotFieldEqual(prevSnap[sk], baselineRef.current[sk])) {
              next[k] = v
            }
          } else {
            next[k] = v
          }
        }
        return next
      })
      setBaseline(prev => ({
        ...prev,
        ...Object.fromEntries(Object.keys(snapPatch).map(k => [k, nextBase[k as keyof SettingsManualSnapshot]])),
      }))
    }
  }, [hydrated.patch, envQ.data, bundleValues?.plexPartialRefresh, failedKeySet])

  useEffect(() => {
    const b = bundleValues
    if (!b) return
    if (!failedKeySet.has('Downloaders')) setDownloaders(asArray<DownloaderConf>(b.downloaders))
    if (!failedKeySet.has('MediaServers')) setMediaServers(asArray<MediaServerConf>(b.mediaServers))
    if (!failedKeySet.has('Storages')) {
      const rawStorages = asArray<StorageConf>(b.storages)
      setStorages(rawStorages.length > 0 ? rawStorages : [{ name: '本地存储', type: 'local', config: { path: '/media' } }])
    }
    if (!failedKeySet.has('Directories')) setDirectories(asArray<TransferDirectoryConf>(b.directories))
    if (!failedKeySet.has('Notifications')) setNotifications(asArray<NotificationConf>(b.notifications))
    if (!failedKeySet.has('StructuredFilterProfiles')) setFilterProfiles(asArray<StructuredFilterProfile>(b.structuredFilterProfiles))
    if (!failedKeySet.has('CustomFilterRules')) setCustomRules(asArray<CustomFilterRule>(b.customFilterRules))
    const arrayBasePatch: Partial<SettingsManualSnapshot> = {}
    if (!failedKeySet.has('TorrentsPriority') && Array.isArray(b.torrentsPriority) && b.torrentsPriority.length > 0) {
      const nextPrio = b.torrentsPriority.map(String)
      arrayBasePatch.torrent_priority = nextPrio
      setTorrentPriority(prev =>
        isSnapshotFieldEqual(prev, baselineRef.current.torrent_priority) ? nextPrio : prev,
      )
    }
    if (!failedKeySet.has('IndexerSites') && Array.isArray(b.indexerSites)) {
      setSelectedSearchSites(b.indexerSites.map(Number).filter(Number.isFinite))
    }
    if (!failedKeySet.has('RssSites') && Array.isArray(b.rssSites)) {
      setSelectedRssSites(b.rssSites.map(Number).filter(Number.isFinite))
    }
    if (!failedKeySet.has('NotificationSwitchs') && Array.isArray(b.notificationSwitchs) && b.notificationSwitchs.length > 0) {
      const switchMap = new Map<string, NotificationSwitchScope>()
      for (const item of b.notificationSwitchs) {
        const mtype = String(item?.mtype || item?.type || '')
        const action = (item?.action || 'all') as NotificationSwitchScope
        if (mtype) switchMap.set(mtype, action)
      }
      setNotifSwitches(
        DEFAULT_NOTIFICATION_SCENARIOS.map(sc => ({
          ...sc,
          action: switchMap.get(sc.mtype) || sc.action,
        })),
      )
    }
    if (!failedKeySet.has('SubscribeCategoryRules') && Array.isArray(b.subscribeCategoryRules)) {
      setSubCategoryRules(b.subscribeCategoryRules.map((item, idx) => normalizeSubscribeCategoryRule(item, idx)))
    }
    if (!failedKeySet.has('SubscribeDownloadBackfill') && Array.isArray(b.subscribeBackfillFields)) {
      setBackfillFields(
        b.subscribeBackfillFields
          .map(v => String(v ?? '').trim())
          .filter(v => VALID_BACKFILL_FIELD_SET.has(v)),
      )
    }
    if (!failedKeySet.has('SearchFilterRuleGroups') && Array.isArray(hydrated.patch.search_filter_rule_groups)) {
      const nextGrp = hydrated.patch.search_filter_rule_groups
      arrayBasePatch.search_filter_rule_groups = nextGrp
      setSearchFilterRuleGroups(prev =>
        isSnapshotFieldEqual(prev, baselineRef.current.search_filter_rule_groups) ? nextGrp : prev,
      )
    }
    if (!failedKeySet.has('SubscribeFilterRuleGroups') && Array.isArray(hydrated.patch.subscribe_filter_rule_groups)) {
      const nextGrp = hydrated.patch.subscribe_filter_rule_groups
      arrayBasePatch.subscribe_filter_rule_groups = nextGrp
      setSubscribeFilterRuleGroups(prev =>
        isSnapshotFieldEqual(prev, baselineRef.current.subscribe_filter_rule_groups) ? nextGrp : prev,
      )
    }
    if (!failedKeySet.has('BestVersionFilterRuleGroups') && Array.isArray(hydrated.patch.best_version_filter_rule_groups)) {
      const nextGrp = hydrated.patch.best_version_filter_rule_groups
      arrayBasePatch.best_version_filter_rule_groups = nextGrp
      setBestVersionFilterRuleGroups(prev =>
        isSnapshotFieldEqual(prev, baselineRef.current.best_version_filter_rule_groups) ? nextGrp : prev,
      )
    }
    if (Object.keys(arrayBasePatch).length > 0) {
      setBaseline(prev => ({ ...prev, ...arrayBasePatch }))
    }
    if (!failedKeySet.has('NotificationTemplates') && b.notificationTemplates && typeof b.notificationTemplates === 'object') {
      setNotificationTemplates(normalizeNotificationTemplates(b.notificationTemplates))
    }
  }, [bundleValues, failedKeySet, hydrated.patch])

  // ==================== 统一手动保存脏状态追踪 + DirectoryCard 脏态汇总 + 未保存护栏 ====================

  const [dirtyDirDrafts, setDirtyDirDrafts] = useState<Record<string, TransferDirectoryConf>>({})
  const [dirResetVersion, setDirResetVersion] = useState(0)

  const directoryStableKeys = useMemo(
    () =>
      buildStableListKeys(
        directories,
        d => `${d.name || 'dir'}:${d.storage || 'local'}:${d.download_path || ''}:${d.library_storage || 'local'}:${d.library_path || ''}`,
      ),
    [directories],
  )
  const downloaderStableKeys = useMemo(
    () => buildStableListKeys(downloaders, d => `${d.type || 'dl'}:${d.name || ''}:${d.config?.host || ''}`),
    [downloaders],
  )
  const mediaServerStableKeys = useMemo(
    () => buildStableListKeys(mediaServers, m => `${m.type || 'ms'}:${m.name || ''}:${m.config?.host || ''}`),
    [mediaServers],
  )
  const storageStableKeys = useMemo(
    () =>
      buildStableListKeys(
        storages,
        s => `${s.type || 'st'}:${s.name || ''}:${s.config?.path || s.config?.host || ''}`,
      ),
    [storages],
  )
  const filterProfileStableKeys = useMemo(
    () => buildStableListKeys(filterProfiles, p => `${p.name || ''}:${p.media_type || ''}:${p.is_pre_filter ? 'pre' : 'main'}`),
    [filterProfiles],
  )
  const notificationStableKeys = useMemo(
    () => buildStableListKeys(notifications, c => `${c.type || 'notif'}:${c.name || ''}`),
    [notifications],
  )

  useEffect(() => {
    const validKeys = new Set(directoryStableKeys)
    setDirtyDirDrafts(prev => {
      const entries = Object.entries(prev).filter(([k]) => validKeys.has(k))
      if (entries.length === Object.keys(prev).length) return prev
      return Object.fromEntries(entries)
    })
  }, [directoryStableKeys])

  const handleDirectoryDirtyChange = useCallback((dirKey: string, dirty: boolean, draft: TransferDirectoryConf) => {
    setDirtyDirDrafts(prev => {
      if (!dirty) {
        if (!(dirKey in prev)) return prev
        const next = { ...prev }
        delete next[dirKey]
        return next
      }
      if (prev[dirKey] && JSON.stringify(prev[dirKey]) === JSON.stringify(draft)) return prev
      return { ...prev, [dirKey]: draft }
    })
  }, [])

  const dirtyDirectoryCount = Object.keys(dirtyDirDrafts).length

  const currentSnapshot = useMemo(
    () =>
      buildManualSnapshot(
        cfg,
        searchFilterRuleGroups,
        torrentPriority,
        subscribeFilterRuleGroups,
        bestVersionFilterRuleGroups,
      ),
    [cfg, searchFilterRuleGroups, torrentPriority, subscribeFilterRuleGroups, bestVersionFilterRuleGroups],
  )

  const { dirtyFlags, sectionDirtyCounts, snapshotDirtyCount } = useMemo(() => {
    const flags: Record<keyof typeof SECTION_SNAPSHOT_KEYS, boolean> = {
      basic: false,
      tslm: false,
      mediaservers: false,
      organize: false,
      search: false,
      subscribe: false,
      notifSchedule: false,
    }
    const counts: Record<keyof typeof SECTION_SNAPSHOT_KEYS, number> = {
      basic: 0,
      tslm: 0,
      mediaservers: 0,
      organize: 0,
      search: 0,
      subscribe: 0,
      notifSchedule: 0,
    }
    let total = 0
    ;(Object.keys(SECTION_SNAPSHOT_KEYS) as Array<keyof typeof SECTION_SNAPSHOT_KEYS>).forEach(sec => {
      for (const field of SECTION_SNAPSHOT_KEYS[sec]) {
        if (!isSnapshotFieldEqual(currentSnapshot[field], baseline[field])) {
          flags[sec] = true
          counts[sec] += 1
          total += 1
        }
      }
    })
    return { dirtyFlags: flags, sectionDirtyCounts: counts, snapshotDirtyCount: total }
  }, [currentSnapshot, baseline])

  const dirtyCountByTab = useMemo<Record<SettingTabId, number>>(
    () => ({
      system: sectionDirtyCounts.basic + sectionDirtyCounts.tslm + sectionDirtyCounts.mediaservers,
      directory: sectionDirtyCounts.organize + dirtyDirectoryCount,
      rule: 0,
      search: sectionDirtyCounts.search,
      subscribe: sectionDirtyCounts.subscribe,
      notification: sectionDirtyCounts.notifSchedule,
      service: 0,
    }),
    [sectionDirtyCounts, dirtyDirectoryCount],
  )

  const dirtyCount = snapshotDirtyCount + dirtyDirectoryCount
  const isDirty = dirtyCount > 0
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty, { count: dirtyCount })

  const commitBaselineSection = (sec: keyof typeof SECTION_SNAPSHOT_KEYS, snap: SettingsManualSnapshot) => {
    setBaseline(prev => {
      const next = { ...prev }
      for (const field of SECTION_SNAPSHOT_KEYS[sec]) {
        ;(next as Record<string, unknown>)[field] = snap[field]
      }
      return next
    })
  }

  // ==================== 统一持久化辅助（调用真实 Go API 热更新） ====================

  const persistSettingKey = async (key: string, payload: unknown, successMsg: string, sectionTag?: string) => {
    if (!guardSettingWrite([key])) return false
    if (sectionTag) setSavingSection(sectionTag)
    try {
      const res: any = await api.post(`system/setting/${encodeURIComponent(key)}`, payload)
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || `保存 ${key} 失败`)
        return false
      }
      if (successMsg) toast.success(successMsg)
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `保存 ${key} 失败`)
      return false
    } finally {
      if (sectionTag) setSavingSection(null)
    }
  }

  const persistEnvPatch = async (patch: Record<string, any>, successMsg: string, sectionTag?: string) => {
    if (!guardSettingWrite([], true)) return false
    if (sectionTag) setSavingSection(sectionTag)
    try {
      const res: any = await api.post('system/env', patch)
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || '保存系统参数失败')
        return false
      }
      if (successMsg) toast.success(successMsg)
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存系统参数失败')
      return false
    } finally {
      if (sectionTag) setSavingSection(null)
    }
  }

  const saveBasicSection = async (silentToast = false) => {
    const snap = currentSnapshot
    const ok = await persistEnvPatch(
      {
        APP_DOMAIN: cfg.app_domain,
        API_TOKEN: cfg.api_token,
        GITHUB_TOKEN: cfg.github_token,
      },
      silentToast ? '' : '基础设置已保存并热生效',
      silentToast ? undefined : 'sec-system-basic',
    )
    if (ok) commitBaselineSection('basic', snap)
    return ok
  }

  const saveTslmSection = async (silentToast = false) => {
    const snap = currentSnapshot
    const ok = await persistSettingKey(
      'ExtModelConfig',
      {
        mode: cfg.tslm_mode,
        endpoint: cfg.tslm_endpoint,
        token: cfg.tslm_token,
        confidence_threshold: Number(cfg.tslm_confidence) || 0.85,
        timeout_ms: Number(cfg.tslm_timeout_ms) || 1800,
      },
      silentToast ? '' : '外置识别模型（TSLM）配置已保存',
      silentToast ? undefined : 'sec-system-tslm',
    )
    if (ok) commitBaselineSection('tslm', snap)
    return ok
  }

  const saveMediaServerDebounceSection = async (silentToast = false) => {
    const snap = currentSnapshot
    const ok = await persistEnvPatch(
      { EMBY_REFRESH_DEBOUNCE_SEC: Number(cfg.emby_refresh_debounce) || 30 },
      silentToast ? '' : '媒体服务器刷新防抖窗口已保存',
      silentToast ? undefined : 'sec-system-mediaservers',
    )
    if (ok) commitBaselineSection('mediaservers', snap)
    return ok
  }

  const saveOrganizeSection = async (silentToast = false) => {
    if (!guardSettingWrite(['MountedLocalDiskDeleteEmptyDirs', 'TransferMediaInfoProbe'], true)) return false
    const snap = currentSnapshot
    if (!silentToast) setSavingSection('sec-dir-organize')
    try {
      await Promise.all([
        api.post('system/env', {
          SCRAP_SOURCE: cfg.scrap_source,
          MOVIE_RENAME_FORMAT: cfg.movie_rename_format,
          TV_RENAME_FORMAT: cfg.tv_rename_format,
          CUSTOMIZATION_PLACEHOLDER: cfg.customization_placeholder,
        }),
        api.post('system/setting/MountedLocalDiskDeleteEmptyDirs', Boolean(cfg.mounted_delete_empty_dirs)),
        api.post('system/setting/TransferMediaInfoProbe', Boolean(cfg.transfer_mediainfo_probe)),
      ])
      commitBaselineSection('organize', snap)
      if (!silentToast) toast.success('刮削与重命名模板已保存并热生效')
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存刮削与重命名模板失败')
      return false
    } finally {
      if (!silentToast) setSavingSection(null)
    }
  }

  const saveSearchSection = async (silentToast = false) => {
    if (
      !guardSettingWrite(
        ['SEARCH_SOURCE', 'SearchFilterRuleGroups', 'TransferExcludeTags', 'TorrentsPriority', 'SearchStrategy'],
        true,
      )
    ) {
      return false
    }
    const snap = currentSnapshot
    if (!silentToast) setSavingSection('sec-search-basic')
    try {
      const sourceCsv = selectedSearchSources.join(',')
      await Promise.all([
        api.post('system/env', {
          SEARCH_SOURCE: sourceCsv,
          TORRENT_TAG: String(cfg.torrent_tag || '').trim(),
          SEARCH_RESOURCE_PAGES: Math.max(1, Number(cfg.search_resource_pages) || 1),
          SEARCH_MULTIPLE_NAME: Boolean(cfg.search_multiple_name),
        }),
        api.post('system/setting/SEARCH_SOURCE', sourceCsv),
        api.post('system/setting/SearchFilterRuleGroups', searchFilterRuleGroups),
        api.post(
          'system/setting/TransferExcludeTags',
          String(cfg.transfer_exclude_tags || '')
            .split(',')
            .map(s => s.trim())
            .filter(Boolean),
        ),
        api.post('system/setting/TorrentsPriority', torrentPriority),
        api.post('system/setting/SearchStrategy', {
          search_early_stop: Boolean(cfg.search_early_stop),
          search_timeout_sec: Number(cfg.search_timeout_sec) || 25,
        }),
      ])
      commitBaselineSection('search', snap)
      if (!silentToast) toast.success('搜索与下载策略已保存')
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存搜索与下载策略失败')
      return false
    } finally {
      if (!silentToast) setSavingSection(null)
    }
  }

  const saveSubscribeSection = async (silentToast = false) => {
    if (
      !guardSettingWrite(
        ['SubscribeFilterRuleGroups', 'BestVersionFilterRuleGroups', 'FilterSubscribeStrategy'],
        true,
      )
    ) {
      return false
    }
    const snap = currentSnapshot
    if (!silentToast) setSavingSection('sec-subscribe-basic')
    try {
      const primarySubGroup = subscribeFilterRuleGroups[0] || cfg.default_sub_rule_group || ''
      const primaryBestGroup = bestVersionFilterRuleGroups[0] || cfg.best_version_rule_group || ''
      const rawInterval = Number(cfg.subscribe_search_interval)
      const normalizedInterval = Number.isFinite(rawInterval) && rawInterval >= 0 ? rawInterval : 24
      const searchEnabled = normalizedInterval > 0
      await Promise.all([
        api.post('system/env', {
          SUBSCRIBE_MODE: cfg.subscribe_mode,
          SUBSCRIBE_RSS_INTERVAL: Number(cfg.subscribe_rss_interval) || 30,
          SUBSCRIBE_SEARCH_INTERVAL: normalizedInterval,
        }),
        api.post('system/setting/SubscribeFilterRuleGroups', subscribeFilterRuleGroups),
        api.post('system/setting/BestVersionFilterRuleGroups', bestVersionFilterRuleGroups),
        api.post('system/setting/FilterSubscribeStrategy', {
          subscribe_mode: cfg.subscribe_mode,
          subscribe_rss_interval: Number(cfg.subscribe_rss_interval) || 30,
          subscribe_search_interval: normalizedInterval,
          subscribe_search_concurrency: Number(cfg.subscribe_search_concurrency) || 4,
          subscribe_search_timeout: Number(cfg.subscribe_search_timeout) || 45,
          default_sub_rule_group: primarySubGroup,
          best_version_rule_group: primaryBestGroup,
          subscribe_search_schedule: searchEnabled,
          subscribe_local_check: Boolean(cfg.subscribe_local_check),
          first_download_backfill: Boolean(cfg.first_download_backfill),
        }),
      ])
      setField('subscribe_search_schedule', searchEnabled)
      setField('default_sub_rule_group', primarySubGroup)
      setField('best_version_rule_group', primaryBestGroup)
      commitBaselineSection('subscribe', snap)
      if (!silentToast) toast.success('订阅与洗版策略已保存')
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存订阅与洗版策略失败')
      return false
    } finally {
      if (!silentToast) setSavingSection(null)
    }
  }

  const saveNotifScheduleSection = async (silentToast = false) => {
    const snap = currentSnapshot
    const ok = await persistEnvPatch(
      { MESSAGER_TIME_RANGE: `${cfg.notify_start_time}-${cfg.notify_end_time}` },
      silentToast ? '' : '通知发送时段已保存',
      silentToast ? undefined : 'sec-notif-schedule',
    )
    if (ok) commitBaselineSection('notifSchedule', snap)
    return ok
  }

  const resetDirtyToBaseline = () => {
    const b = baselineRef.current
    setCfg(prev => ({
      ...prev,
      app_domain: b.app_domain,
      api_token: b.api_token,
      github_token: b.github_token,
      tslm_mode: b.tslm_mode,
      tslm_endpoint: b.tslm_endpoint,
      tslm_token: b.tslm_token,
      tslm_confidence: b.tslm_confidence,
      tslm_timeout_ms: b.tslm_timeout_ms,
      emby_refresh_debounce: b.emby_refresh_debounce,
      scrap_source: b.scrap_source,
      mounted_delete_empty_dirs: b.mounted_delete_empty_dirs,
      transfer_mediainfo_probe: b.transfer_mediainfo_probe,
      movie_rename_format: b.movie_rename_format,
      tv_rename_format: b.tv_rename_format,
      customization_placeholder: b.customization_placeholder,
      search_source: b.search_source,
      search_timeout_sec: b.search_timeout_sec,
      search_resource_pages: b.search_resource_pages,
      torrent_tag: b.torrent_tag,
      transfer_exclude_tags: b.transfer_exclude_tags,
      search_early_stop: b.search_early_stop,
      search_multiple_name: b.search_multiple_name,
      subscribe_mode: b.subscribe_mode,
      subscribe_rss_interval: b.subscribe_rss_interval,
      subscribe_search_interval: b.subscribe_search_interval,
      subscribe_search_concurrency: b.subscribe_search_concurrency,
      subscribe_search_timeout: b.subscribe_search_timeout,
      subscribe_local_check: b.subscribe_local_check,
      notify_start_time: b.notify_start_time,
      notify_end_time: b.notify_end_time,
    }))
    setSearchFilterRuleGroups([...b.search_filter_rule_groups])
    setTorrentPriority([...b.torrent_priority])
    setSubscribeFilterRuleGroups([...b.subscribe_filter_rule_groups])
    setBestVersionFilterRuleGroups([...b.best_version_filter_rule_groups])
  }

  const handleDiscardAll = () => {
    resetDirtyToBaseline()
    if (dirtyDirectoryCount > 0) {
      setDirtyDirDrafts({})
      setDirResetVersion(v => v + 1)
    }
    toast.info('已放弃未保存更改')
  }

  const handleSaveAllDirty = async () => {
    const tasks: Array<Promise<boolean>> = []
    if (dirtyFlags.basic) tasks.push(saveBasicSection(true))
    if (dirtyFlags.tslm) tasks.push(saveTslmSection(true))
    if (dirtyFlags.mediaservers) tasks.push(saveMediaServerDebounceSection(true))
    if (dirtyFlags.organize) tasks.push(saveOrganizeSection(true))
    if (dirtyFlags.search) tasks.push(saveSearchSection(true))
    if (dirtyFlags.subscribe) tasks.push(saveSubscribeSection(true))
    if (dirtyFlags.notifSchedule) tasks.push(saveNotifScheduleSection(true))
    if (dirtyDirectoryCount > 0) {
      const mergedDirs = directories.map((d, i) => {
        const key = directoryStableKeys[i]
        const dirtyDraft = key ? dirtyDirDrafts[key] : undefined
        return dirtyDraft ? { ...dirtyDraft, priority: i } : { ...d, priority: i }
      })
      tasks.push(
        persistSettingKey('Directories', mergedDirs, '').then(ok => {
          if (ok) {
            setDirectories(mergedDirs)
            setNewlyAddedDirIdx(null)
            setDirtyDirDrafts({})
          }
          return ok
        }),
      )
    }
    if (tasks.length === 0) return
    setSavingSection('all')
    try {
      const results = await Promise.all(tasks)
      if (results.every(Boolean)) {
        toast.success('已保存全部更改')
      }
    } finally {
      setSavingSection(null)
    }
  }

  const handleSaveAllDirtyRef = useRef(handleSaveAllDirty)
  handleSaveAllDirtyRef.current = handleSaveAllDirty

  // 全局 Cmd/Ctrl+S 跨 Tab 一键保存 + `/` 呼出全局配置搜索跳板
  useEffect(() => {
    const onGlobalKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && !e.altKey && e.key.toLowerCase() === 's') {
        if (!isDirty || savingSection === 'all') return
        if (document.querySelector('[role="dialog"]')) return
        e.preventDefault()
        void handleSaveAllDirtyRef.current()
        return
      }
      if (e.key === '/' && !e.metaKey && !e.ctrlKey && !e.altKey) {
        const target = e.target as HTMLElement | null
        const tag = target?.tagName?.toLowerCase()
        if (tag === 'input' || tag === 'textarea' || tag === 'select' || target?.isContentEditable) return
        if (document.querySelector('[role="dialog"]')) return
        e.preventDefault()
        searchInputRef.current?.focus()
        setJumpOpen(true)
      }
    }
    window.addEventListener('keydown', onGlobalKeyDown)
    return () => window.removeEventListener('keydown', onGlobalKeyDown)
  }, [isDirty, savingSection])

  // 通用原生 HTML5 拖拽与键盘/触控上移下移排序构建器（乐观重排 + 即时落库 + 失败自动回滚）
  const buildDragProps = <T,>(
    group: string,
    index: number,
    list: T[],
    setter: React.Dispatch<React.SetStateAction<T[]>>,
    settingKey: string,
    label: string,
    transform?: (next: T[]) => T[],
  ): CardDragProps => {
    const canDrag = list.length > 1
    const moveToIndex = (fromIdx: number, toIdx: number) => {
      if (!canDrag || fromIdx < 0 || toIdx < 0 || toIdx >= list.length || fromIdx === toIdx) return
      const snapshot = [...list]
      const reordered = [...snapshot]
      const [moved] = reordered.splice(fromIdx, 1)
      reordered.splice(toIdx, 0, moved)
      const finalList = transform ? transform(reordered) : reordered
      setter(finalList)
      void persistSettingKey(settingKey, finalList, `${label}排序已保存`).then(ok => {
        if (!ok) {
          setter(snapshot)
        }
      })
    }
    return {
      draggable: canDrag,
      canMoveUp: canDrag && index > 0,
      canMoveDown: canDrag && index < list.length - 1,
      onMoveUp: () => moveToIndex(index, index - 1),
      onMoveDown: () => moveToIndex(index, index + 1),
      isDragging: cardDrag?.group === group && cardDrag.fromIndex === index,
      isDragOver: cardDrag?.group === group && cardDrag.overIndex === index && cardDrag.fromIndex !== index,
      onDragStart: e => {
        if (!canDrag) return
        setCardDrag({ group, fromIndex: index, overIndex: index })
        draggedRecentlyRef.current = true
        e.dataTransfer.effectAllowed = 'move'
        e.dataTransfer.setData('text/plain', `${group}:${index}`)
      },
      onDragOver: e => {
        if (!canDrag || !cardDrag || cardDrag.group !== group) return
        e.preventDefault()
        e.dataTransfer.dropEffect = 'move'
        if (cardDrag.overIndex !== index) {
          setCardDrag(prev => (prev ? { ...prev, overIndex: index } : null))
        }
      },
      onDragLeave: () => {
        if (cardDrag?.group === group && cardDrag.overIndex === index) {
          setCardDrag(prev => (prev ? { ...prev, overIndex: -1 } : null))
        }
      },
      onDrop: e => {
        e.preventDefault()
        const fromIdx = cardDrag?.group === group ? cardDrag.fromIndex : -1
        setCardDrag(null)
        moveToIndex(fromIdx, index)
      },
      onDragEnd: () => {
        setCardDrag(null)
        setTimeout(() => {
          draggedRecentlyRef.current = false
        }, 120)
      },
    }
  }

  // 多选媒体搜索源解析（兼容旧版逗号串）
  const selectedSearchSources = useMemo(() => {
    const list = String(cfg.search_source || 'themoviedb')
      .split(/[,，]/)
      .map(s => s.trim().toLowerCase())
      .filter(Boolean)
    return list.length > 0 ? Array.from(new Set(list)) : ['themoviedb']
  }, [cfg.search_source])

  const toggleSearchSource = (sourceValue: string) => {
    const exists = selectedSearchSources.includes(sourceValue)
    if (exists) {
      if (selectedSearchSources.length <= 1) {
        toast.info('至少需要保留一个媒体检索数据源')
        return
      }
      setField(
        'search_source',
        selectedSearchSources.filter(v => v !== sourceValue).join(','),
      )
    } else {
      setField('search_source', [...selectedSearchSources, sourceValue].join(','))
    }
  }

  // 下载器 CRUD + 测活
  const handleSaveDownloader = async (next: DownloaderConf) => {
    let nextList = [...downloaders]
    if (next.default) {
      nextList = nextList.map(d => ({ ...d, default: false }))
    }
    if (next.bt_default) {
      nextList = nextList.map(d => ({ ...d, bt_default: false }))
    }
    if (dlModal.index >= 0) {
      nextList[dlModal.index] = next
    } else {
      nextList.push(next)
    }
    const ok = await persistSettingKey('Downloaders', nextList, `已保存下载器 ${next.name}`, 'dl-modal')
    if (ok) {
      setDownloaders(nextList)
      setDlModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteDownloader = async (idx: number) => {
    const target = downloaders[idx]
    const nextList = downloaders.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('Downloaders', nextList, `已删除下载器 ${target?.name || ''}`)
    if (ok) setDownloaders(nextList)
    return ok
  }

  const requestDeleteDownloader = (idx: number) => {
    if (!guardSettingWrite(['Downloaders'])) return
    const target = downloaders[idx]
    setPendingDelete({
      kind: 'downloader',
      index: idx,
      title: '删除下载器',
      description: `确认删除下载器「${target?.name || `#${idx + 1}`}」？删除后将立即生效且无法恢复。`,
    })
  }

  const handleTestDownloader = async (dl: DownloaderConf) => {
    setTestingDlName(dl.name)
    try {
      const res: any = await api.get('download/test', { name: dl.name })
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || `下载器 ${dl.name} 连接异常`)
        return
      }
      toast.success(res?.message || `下载器 ${dl.name} 连通正常`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `下载器 ${dl.name} 连接异常`)
    } finally {
      setTestingDlName(null)
    }
  }

  // 媒体服务器 CRUD + 刷新（同步写入 Emby 同步删除联动或 Plex 精准局部刷新）
  const handleSaveMediaServer = async (next: MediaServerConf, extra?: MediaServerSaveExtra) => {
    if (
      !guardSettingWrite(
        extra?.plexLocalRefresh !== undefined ? ['MediaServers', 'PlexPartialRefresh'] : ['MediaServers'],
        extra?.plexLocalRefresh !== undefined,
      )
    ) {
      return
    }
    const nextList = [...mediaServers]
    if (msModal.index >= 0) nextList[msModal.index] = next
    else nextList.push(next)
    setSavingSection('ms-modal')
    try {
      const res: any = await api.post('system/setting/MediaServers', nextList)
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || `保存媒体服务器 ${next.name} 失败`)
        return
      }
      if (extra?.syncDelete) {
        const sdRes: any = await api.post('cloud/sync-delete/config', {
          enabled: extra.syncDelete.enabled,
          mode: extra.syncDelete.mode,
        })
        if (sdRes && typeof sdRes === 'object' && sdRes.success === false) {
          toast.error(sdRes.message || '保存 Emby 同步删除策略失败')
          return
        }
        void queryClient.invalidateQueries({ queryKey: ['cloud', 'sync-delete'] })
      }
      if (extra?.plexLocalRefresh !== undefined) {
        await Promise.all([
          api.post('system/env', {
            PLEX_LOCAL_REFRESH: extra.plexLocalRefresh,
            plex_local_refresh: extra.plexLocalRefresh,
          }),
          api.post('system/setting/PlexPartialRefresh', extra.plexLocalRefresh),
        ])
        setField('plex_local_refresh', extra.plexLocalRefresh)
        void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      }
      setMediaServers(nextList)
      setMsModal({ open: false, index: -1, item: null })
      toast.success(`已保存媒体服务器 ${next.name}`)
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `保存媒体服务器 ${next.name} 失败`)
    } finally {
      setSavingSection(null)
    }
  }

  const handleDeleteMediaServer = async (idx: number) => {
    const target = mediaServers[idx]
    const nextList = mediaServers.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('MediaServers', nextList, `已删除媒体服务器 ${target?.name || ''}`)
    if (ok) setMediaServers(nextList)
    return ok
  }

  const requestDeleteMediaServer = (idx: number) => {
    if (!guardSettingWrite(['MediaServers'])) return
    const target = mediaServers[idx]
    setPendingDelete({
      kind: 'mediaServer',
      index: idx,
      title: '删除媒体服务器',
      description: `确认删除媒体服务器「${target?.name || `#${idx + 1}`}」？删除后将停止该实例的局部刷新与入库联动。`,
    })
  }

  const handleRefreshMediaServer = async (ms: MediaServerConf) => {
    setRefreshingMsName(ms.name)
    try {
      const res = await api.post('mediaserver/refresh', { name: ms.name })
      assertApiSuccess(res, `触发 ${ms.name} 媒体库刷新失败`)
      toast.success(`已触发 ${ms.name} 媒体库刷新`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `触发 ${ms.name} 媒体库刷新失败`)
    } finally {
      setRefreshingMsName(null)
    }
  }

  // 存储 CRUD
  const handleSaveStorage = async (next: StorageConf) => {
    const nextList = [...storages]
    if (storageModal.index >= 0) nextList[storageModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey('Storages', nextList, `已保存存储 ${next.name}`, 'storage-modal')
    if (ok) {
      setStorages(nextList)
      setStorageModal({ open: false, index: -1, item: null })
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
      void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
    }
  }

  const handleDeleteStorage = async (idx: number) => {
    const target = storages[idx]
    if (target?.type === 'local') {
      toast.info('本地存储为核心默认存储，不可删除')
      return false
    }
    const nextList = storages.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('Storages', nextList, `已删除存储 ${target?.name || ''}`)
    if (ok) setStorages(nextList)
    return ok
  }

  const requestDeleteStorage = (idx: number) => {
    if (!guardSettingWrite(['Storages'])) return
    const target = storages[idx]
    if (target?.type === 'local') {
      toast.info('本地存储为核心默认存储，不可删除')
      return
    }
    setPendingDelete({
      kind: 'storage',
      index: idx,
      title: '删除存储实例',
      description: `确认删除存储「${target?.name || `#${idx + 1}`}」？已关联该存储的整理目录将无法正常读写。`,
    })
  }

  // 目录 CRUD（返回真实保存结果，失败保持 DirectoryCard 展开与草稿完好）
  const handleSaveDirectoryAt = async (
    idx: number,
    nextDir: TransferDirectoryConf,
    dirKey?: string,
  ): Promise<boolean> => {
    const nextList = [...directories]
    nextList[idx] = { ...nextDir, priority: idx }
    const ok = await persistSettingKey('Directories', nextList, `已保存目录 ${nextDir.name}`, `dir-${idx}`)
    if (ok) {
      setDirectories(nextList)
      setNewlyAddedDirIdx(null)
      if (dirKey) {
        setDirtyDirDrafts(prev => {
          if (!(dirKey in prev)) return prev
          const next = { ...prev }
          delete next[dirKey]
          return next
        })
      }
    }
    return ok
  }

  const handleAddDirectory = () => {
    if (!guardSettingWrite(['Directories'])) return
    const draft = createDefaultDirectory(directories.length)
    const nextIdx = directories.length
    setDirectories(prev => [...prev, draft])
    setNewlyAddedDirIdx(nextIdx)
  }

  const handleDeleteDirectory = async (idx: number) => {
    const target = directories[idx]
    const nextList = directories.filter((_, i) => i !== idx).map((d, i) => ({ ...d, priority: i }))
    const ok = await persistSettingKey('Directories', nextList, `已删除目录 ${target?.name || ''}`)
    if (ok) setDirectories(nextList)
    return ok
  }

  const requestDeleteDirectory = (idx: number) => {
    if (!guardSettingWrite(['Directories'])) return
    const target = directories[idx]
    setPendingDelete({
      kind: 'directory',
      index: idx,
      title: '删除整理目录',
      description: `确认删除目录配置「${target?.name || `目录 #${idx + 1}`}」？此操作仅移除整理规则，不会删除磁盘文件。`,
    })
  }

  // L1-L3 过滤规则组 CRUD
  const handleSaveFilterProfile = async (next: StructuredFilterProfile) => {
    const nextList = [...filterProfiles]
    if (filterModal.index >= 0) nextList[filterModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey(
      'StructuredFilterProfiles',
      nextList,
      `已保存规则组 ${next.name} 并热更新引擎`,
      'filter-modal',
    )
    if (ok) {
      setFilterProfiles(nextList)
      setFilterModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteFilterProfile = async (idx: number) => {
    const target = filterProfiles[idx]
    const nextList = filterProfiles.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('StructuredFilterProfiles', nextList, `已删除规则组 ${target?.name || ''}`)
    if (ok) setFilterProfiles(nextList)
    return ok
  }

  const requestDeleteFilterProfile = (idx: number) => {
    if (!guardSettingWrite(['StructuredFilterProfiles'])) return
    const target = filterProfiles[idx]
    setPendingDelete({
      kind: 'filterProfile',
      index: idx,
      title: '删除过滤规则组',
      description: `确认删除三层过滤规则组（L1-L3）「${target?.name || `#${idx + 1}`}」？删除后将立即热更新规则引擎且不可恢复。`,
    })
  }

  // 通知渠道 CRUD + 一键测试
  const handleSaveNotification = async (next: NotificationConf) => {
    const nextList = [...notifications]
    if (notifModal.index >= 0) nextList[notifModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey('Notifications', nextList, `已保存通知渠道 ${next.name}`, 'notif-modal')
    if (ok) {
      setNotifications(nextList)
      setNotifModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteNotification = async (idx: number) => {
    const target = notifications[idx]
    const nextList = notifications.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('Notifications', nextList, `已删除通知渠道 ${target?.name || ''}`)
    if (ok) setNotifications(nextList)
    return ok
  }

  const requestDeleteNotification = (idx: number) => {
    if (!guardSettingWrite(['Notifications'])) return
    const target = notifications[idx]
    setPendingDelete({
      kind: 'notification',
      index: idx,
      title: '删除通知渠道',
      description: `确认删除通知渠道「${target?.name || `#${idx + 1}`}」？删除后将不再向该渠道推送消息。`,
    })
  }

  const executeConfirmedDelete = async () => {
    if (!pendingDelete) return
    setDeletingConfirm(true)
    try {
      let ok = false
      switch (pendingDelete.kind) {
        case 'downloader':
          ok = await handleDeleteDownloader(pendingDelete.index)
          break
        case 'mediaServer':
          ok = await handleDeleteMediaServer(pendingDelete.index)
          break
        case 'storage':
          ok = await handleDeleteStorage(pendingDelete.index)
          break
        case 'directory':
          ok = await handleDeleteDirectory(pendingDelete.index)
          break
        case 'filterProfile':
          ok = await handleDeleteFilterProfile(pendingDelete.index)
          break
        case 'notification':
          ok = await handleDeleteNotification(pendingDelete.index)
          break
      }
      if (ok) setPendingDelete(null)
    } finally {
      setDeletingConfirm(false)
    }
  }

  const handleTestNotification = async (channel: NotificationConf) => {
    setTestingNotifName(channel.name)
    try {
      const isTelegram = String(channel.type || '').toLowerCase() === 'telegram'
      const res: any = await api.post('system/notification/test', {
        channel: channel.name,
        title: `MoviePilot 渠道测试 · ${channel.name}`,
        text: '通知渠道连通性校验正常。',
        ...(isTelegram ? { rich_message: channel.config?.TELEGRAM_RICH_MESSAGE !== false } : {}),
      })
      if (res?.success === false) {
        toast.error(res?.message || '发送测试失败')
      } else {
        toast.success(`已向 ${channel.name} 发送测试通知`)
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '发送测试失败')
    } finally {
      setTestingNotifName(null)
    }
  }

  // 高级设置双栏保存
  const handleSaveAdvanced = async (envPatch: Record<string, any>, scrapingPolicies: Record<string, ScrapingPolicyValue>) => {
    if (!guardSettingWrite([], true)) return
    setSavingSection('advanced')
    try {
      const [envRes, scrapRes]: any[] = await Promise.all([
        api.post('system/env', envPatch),
        api.post('system/setting/ScrapingSwitchs', scrapingPolicies),
      ])
      if (envRes?.success === false || scrapRes?.success === false) {
        toast.error(envRes?.message || scrapRes?.message || '保存高级设置失败')
        return
      }
      toast.success('高级设置已保存并热生效')
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'setting', 'ScrapingSwitchs'] })
      setAdvancedModal(prev => ({ ...prev, open: false }))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存高级设置失败')
    } finally {
      setSavingSection(null)
    }
  }

  // 其它专项 Mutation（TSLM 探活 / 定时任务运行）
  const probeTslmMut = useMutation({
    mutationFn: async () => {
      const t0 = performance.now()
      const res: any = await api.post('system/tslm/probe', {
        endpoint: cfg.tslm_endpoint,
        token: cfg.tslm_token,
      })
      const d = res?.data || res || {}
      return {
        ok: res?.ok !== false && d?.ok !== false,
        model_hash: res?.model_hash || d?.model_hash || 'tslm-v2',
        version: res?.version || d?.version || 'v2',
        latency_ms: performance.now() - t0,
      }
    },
    onSuccess: res => {
      setTslmProbeResult(res)
      if (res.ok) toast.success(`外置识别模型（TSLM）连通正常（${res.version} · ${Math.round(res.latency_ms || 0)}ms）`)
      else toast.error('外置识别模型（TSLM）探测未通过')
    },
    onError: err => {
      setTslmProbeResult({ ok: false })
      toast.error(err instanceof Error ? err.message : '探活失败，已回退内置词法识别（NeoLex v2）')
    },
  })

  const runSchedulerMut = useMutation({
    mutationFn: async (job: { id: string; name?: string }) => {
      const res = await api.get('system/runscheduler', { jobid: job.id })
      return assertApiSuccess(res, `触发定时任务「${job.name || job.id}」失败`)
    },
    onMutate: job => setRunningJobId(job.id),
    onSuccess: (_, job) => {
      toast.success(`已触发定时任务：${job.name || job.id}`)
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'schedule'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'schedule', 'history'] })
    },
    onError: (err, job) =>
      toast.error(err instanceof Error ? err.message : `触发定时任务「${job.name || job.id}」失败`),
    onSettled: () => setRunningJobId(null),
  })

  const runSingleModuleCheck = async (mod: SystemHealthModuleMeta) => {
    setModuleCheckMap(prev => ({
      ...prev,
      [mod.id]: { status: 'checking', message: '检测中...' },
    }))
    try {
      const res = await api.get<{
        success?: boolean
        message?: string
        data?: { ok?: boolean; latency_ms?: number; message?: string }
      }>(`system/moduletest/${encodeURIComponent(mod.id)}`)
      const ok = typeof res?.data?.ok === 'boolean' ? res.data.ok : Boolean(res?.success)
      const latencyMs = typeof res?.data?.latency_ms === 'number' ? res.data.latency_ms : undefined
      const message = res?.data?.message || res?.message || (ok ? '连接正常' : '自检未通过')
      setModuleCheckMap(prev => ({
        ...prev,
        [mod.id]: { status: ok ? 'ok' : 'error', message, latencyMs },
      }))
      return ok
    } catch (err) {
      setModuleCheckMap(prev => ({
        ...prev,
        [mod.id]: { status: 'error', message: err instanceof Error ? err.message : '探测失败' },
      }))
      return false
    }
  }

  const runAllModuleChecks = async () => {
    const gen = ++healthRunGenRef.current
    setCheckingAllModules(true)
    try {
      let mods = healthModulesQ.data || []
      if (mods.length === 0) {
        const refreshed = await healthModulesQ.refetch()
        mods = refreshed.data || []
      }
      if (mods.length === 0) {
        await api.get('system/ping')
        toast.success('系统基础连通正常')
        return
      }
      let okCount = 0
      for (const mod of mods) {
        if (gen !== healthRunGenRef.current) return
        const ok = await runSingleModuleCheck(mod)
        if (ok) okCount += 1
      }
      if (gen === healthRunGenRef.current) {
        if (okCount === mods.length) toast.success(`全部 ${mods.length} 项模块自检通过`)
        else toast.info(`自检完成：正常 ${okCount}/${mods.length}`)
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '系统自检异常')
    } finally {
      if (gen === healthRunGenRef.current) setCheckingAllModules(false)
    }
  }

  const categoryOptionsByType = useMemo<Record<'电影' | '电视剧', string[]>>(
    () => ({
      电影: categoryConfigQ.data?.movie?.length ? categoryConfigQ.data.movie : MEDIA_CATEGORY_PRESETS.电影,
      电视剧: categoryConfigQ.data?.tv?.length ? categoryConfigQ.data.tv : MEDIA_CATEGORY_PRESETS.电视剧,
    }),
    [categoryConfigQ.data],
  )

  // 同一媒体类型下被前置启用规则覆盖的二级分类（按顺序仅最前一条生效）
  const shadowedCategoryMap = useMemo(() => {
    const seen = new Set<string>()
    const map = new Map<string, string[]>()
    for (const rule of subCategoryRules) {
      if (!rule.enabled) continue
      for (const cat of rule.categories) {
        const key = `${rule.type}:${cat}`
        if (seen.has(key)) {
          map.set(rule.id, [...(map.get(rule.id) || []), cat])
        } else {
          seen.add(key)
        }
      }
    }
    return map
  }, [subCategoryRules])

  const formatCategoryRuleTitle = (rule: SubscribeCategoryRule): string => {
    const valid = new Set(categoryOptionsByType[rule.type])
    const loaded = Boolean(categoryConfigQ.data?.loaded)
    if (rule.categories.length === 0) return '未指定分类'
    return rule.categories.map(c => (loaded && !valid.has(c) ? `${c}（已失效）` : c)).join('、')
  }

  const getCategoryRuleTags = (rule: SubscribeCategoryRule): string[] => {
    const labelOf = (opts: ReadonlyArray<{ value: string; label: string }>, val?: string) => {
      const s = (val || '').trim()
      if (!s) return ''
      return opts.find(o => o.value === s)?.label ?? `${s}（自定义）`
    }
    const tags: string[] = []
    const resTag = labelOf(SUBSCRIBE_RESOLUTION_OPTIONS, rule.resolution)
    if (resTag) tags.push(resTag)
    const qualTag = labelOf(SUBSCRIBE_QUALITY_OPTIONS, rule.quality)
    if (qualTag) tags.push(qualTag)
    const effTag = labelOf(SUBSCRIBE_EFFECT_OPTIONS, rule.effect)
    if (effTag) tags.push(effTag)
    if (rule.include?.trim()) tags.push(`包含 ${rule.include.trim()}`)
    if (rule.exclude?.trim()) tags.push(`排除 ${rule.exclude.trim()}`)
    const siteList = sitesQ.data || []
    for (const sid of rule.sites || []) {
      const found = siteList.find(s => s.id === sid)
      tags.push(found ? found.name : `站点 #${sid}`)
    }
    const knownGroups = new Set(ruleGroupNames)
    for (const g of rule.filter_groups || []) {
      tags.push(ruleGroupNames.length > 0 && !knownGroups.has(g) ? `${g}（已失效）` : g)
    }
    if (rule.downloader?.trim()) tags.push(rule.downloader.trim())
    if (rule.save_path?.trim()) tags.push(rule.save_path.trim())
    return tags
  }

  const persistSubCategoryRules = async (nextList: SubscribeCategoryRule[], successMsg: string): Promise<boolean> => {
    setSavingSubAutoFill(true)
    try {
      const payload = nextList.map(serializeSubscribeCategoryRule)
      const ok = await persistSettingKey('SubscribeCategoryRules', payload, successMsg)
      if (ok) {
        setSubCategoryRules(nextList)
      }
      return ok
    } finally {
      setSavingSubAutoFill(false)
    }
  }

  const toggleSubCategoryRuleEnabled = async (idx: number, enabled: boolean) => {
    if (savingSubAutoFill) return
    const prev = subCategoryRules
    const nextList = prev.map((r, i) => (i === idx ? { ...r, enabled } : r))
    setSubCategoryRules(nextList)
    const ok = await persistSubCategoryRules(nextList, '')
    if (ok) flashInstantSaved('autofill-rules')
    else setSubCategoryRules(prev)
  }

  const toggleDownloadBackfillField = async (field: string) => {
    if (savingBackfill) return
    const prev = backfillFields
    const next = prev.includes(field) ? prev.filter(k => k !== field) : [...prev, field]
    setBackfillFields(next)
    setSavingBackfill(true)
    try {
      const ok = await persistSettingKey('SubscribeDownloadBackfill', next, '')
      if (ok) flashInstantSaved('backfill')
      else setBackfillFields(prev)
    } finally {
      setSavingBackfill(false)
    }
  }

  const downloadDirectoryPresets = useMemo(
    () =>
      directories
        .map(d => ({
          label: d.name || d.download_path || '',
          path: (d.download_path || '').trim(),
        }))
        .filter(d => d.path),
    [directories],
  )

  const generateRandomApiToken = () => {
    const chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789'
    const bytes = new Uint8Array(24)
    if (typeof crypto !== 'undefined' && crypto.getRandomValues) {
      crypto.getRandomValues(bytes)
    } else {
      for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256)
    }
    const token = Array.from(bytes, b => chars[b % chars.length]).join('')
    setField('api_token', token)
    toast.info('已生成新 API Token，请点击保存生效')
  }

  // 搜索跳板命中结果 + 高亮索引越界归零
  const jumpHits = useMemo(() => searchSettingJumpEntries(jumpQuery), [jumpQuery])
  const showJumpList = jumpOpen && jumpQuery.trim().length > 0
  const jumpListboxId = `${idPrefix}-jump-listbox`

  useEffect(() => {
    setJumpHighlightIdx(0)
  }, [jumpQuery])

  useEffect(() => {
    if (!showJumpList || jumpHits.length === 0) return
    const el = jumpOptionRefs.current[jumpHighlightIdx]
    el?.scrollIntoView?.({ block: 'nearest' })
  }, [showJumpList, jumpHighlightIdx, jumpHits.length])

  // HeaderTab 7 分组配置（带跨 Tab 未保存计数角标）
  const headerTabItems: HeaderTabItem[] = useMemo(
    () =>
      SETTING_TABS.map(t => ({
        value: t.id,
        label: t.label,
        icon: TAB_ICONS[t.id],
        badge: dirtyCountByTab[t.id] > 0 ? dirtyCountByTab[t.id] : undefined,
      })),
    [dirtyCountByTab],
  )

  const ruleGroupNames = useMemo(() => filterProfiles.map(p => p.name).filter(Boolean), [filterProfiles])

  const ruleGroupOptionMetas = useMemo(() => {
    const map: Record<string, RuleGroupOptionMeta> = {}
    for (const p of filterProfiles) {
      if (!p.name) continue
      const cats = String(p.category || '')
        .split(/[,，/]/)
        .map(s => s.trim())
        .filter(Boolean)
      const scopeParts: string[] = []
      if (cats.length > 0) {
        scopeParts.push(cats.length > 2 ? `${cats.slice(0, 2).join('·')} +${cats.length - 2}` : cats.join('·'))
      } else if (p.media_type) {
        scopeParts.push(p.media_type)
      }
      map[p.name] = {
        name: p.name,
        isPreFilter: Boolean(p.is_pre_filter),
        scopeLabel: scopeParts.join(' '),
      }
    }
    return map
  }, [filterProfiles])

  // 全局配置搜索跳板框（挂载于 HeaderTab 右侧 append，高 32px；支持 / 呼出、方向键高亮、Enter 跳转与 Esc 关闭）
  const activeJumpOptionId =
    showJumpList && jumpHits[jumpHighlightIdx] ? `${jumpListboxId}-opt-${jumpHits[jumpHighlightIdx].id}` : undefined

  const searchJumpAppend = (
    <div ref={searchBoxRef} className="relative w-full sm:w-60">
      <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
      <input
        ref={searchInputRef}
        type="text"
        role="combobox"
        aria-expanded={showJumpList}
        aria-controls={jumpListboxId}
        aria-autocomplete="list"
        aria-activedescendant={activeJumpOptionId}
        value={jumpQuery}
        onFocus={() => setJumpOpen(true)}
        onChange={e => {
          setJumpQuery(e.target.value)
          setJumpOpen(true)
          setJumpHighlightIdx(0)
        }}
        onKeyDown={e => {
          if (e.key === 'ArrowDown') {
            if (jumpHits.length === 0) return
            e.preventDefault()
            setJumpOpen(true)
            setJumpHighlightIdx(prev => (prev + 1) % jumpHits.length)
          } else if (e.key === 'ArrowUp') {
            if (jumpHits.length === 0) return
            e.preventDefault()
            setJumpOpen(true)
            setJumpHighlightIdx(prev => (prev - 1 + jumpHits.length) % jumpHits.length)
          } else if (e.key === 'Enter') {
            if (showJumpList && jumpHits[jumpHighlightIdx]) {
              e.preventDefault()
              handleJumpSelect(jumpHits[jumpHighlightIdx])
            }
          } else if (e.key === 'Escape') {
            e.preventDefault()
            if (jumpOpen) {
              setJumpOpen(false)
            } else if (jumpQuery) {
              setJumpQuery('')
            }
            searchInputRef.current?.blur()
          }
        }}
        placeholder="搜索配置项或环境变量名..."
        aria-label="全局配置搜索跳板"
        className="h-8 w-full rounded-lg bg-[var(--surface-recessed)] hover:bg-[var(--tile-hover-bg)] focus:bg-[var(--bg-surface)] border border-transparent focus:border-[var(--accent-primary)] pl-8 pr-8 text-xs text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] outline-none transition-colors"
      />
      {jumpQuery ? (
        <button
          type="button"
          onClick={() => {
            setJumpQuery('')
            setJumpOpen(false)
            setJumpHighlightIdx(0)
          }}
          aria-label="清空配置搜索"
          className="mp-touch-target absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      ) : (
        <kbd
          aria-hidden="true"
          className="pointer-events-none hidden sm:inline-flex items-center justify-center absolute right-2 top-1/2 -translate-y-1/2 h-5 min-w-5 px-1 rounded bg-[var(--tile-bg)] text-[11px] font-mono text-[var(--fg-muted)]"
        >
          /
        </kbd>
      )}

      {showJumpList && (
        <div
          id={jumpListboxId}
          role="listbox"
          aria-label="配置搜索候选列表"
          className="absolute right-0 top-9.5 z-[var(--z-popover)] w-[min(92vw,380px)] rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] overflow-hidden"
        >
          {jumpHits.length === 0 ? (
            <div className="px-4 py-6 text-center text-xs text-[var(--fg-muted)]">未匹配到配置项或环境变量</div>
          ) : (
            <div className="max-h-80 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
              {jumpHits.map((entry, idx) => {
                const isActive = idx === jumpHighlightIdx
                return (
                  <button
                    key={entry.id}
                    id={`${jumpListboxId}-opt-${entry.id}`}
                    ref={el => {
                      jumpOptionRefs.current[idx] = el
                    }}
                    type="button"
                    role="option"
                    aria-selected={isActive}
                    onMouseEnter={() => setJumpHighlightIdx(idx)}
                    onClick={() => handleJumpSelect(entry)}
                    className={cn(
                      'w-full px-3.5 py-2.5 text-left transition-colors flex items-start justify-between gap-3 cursor-pointer',
                      isActive ? 'bg-[var(--tile-hover-bg)]' : 'hover:bg-[var(--tile-hover-bg)]',
                    )}
                  >
                    <div className="min-w-0">
                      <div className="text-[13px] font-medium text-[var(--fg-primary)] truncate">{entry.title}</div>
                      <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate">{entry.subtitle}</div>
                      {entry.envKeys.length > 0 && (
                        <div className="mt-1 flex flex-wrap gap-1">
                          {entry.envKeys.slice(0, 3).map(k => (
                            <span
                              key={k}
                              className="px-1.5 py-0.2 rounded bg-[var(--tile-bg)] font-mono text-[11px] text-[var(--fg-secondary)]"
                            >
                              {k}
                            </span>
                          ))}
                        </div>
                      )}
                    </div>
                    <Badge tone={entry.advancedTab ? 'accent' : 'neutral'} className="shrink-0 mt-0.5">
                      {entry.advancedTab ? '高级设置' : TAB_LABELS[entry.tab]}
                    </Badge>
                  </button>
                )
              })}
            </div>
          )}
        </div>
      )}
    </div>
  )

  return (
    <div className="space-y-4 pb-6">
      {/* 1:1 吸顶顶栏 HeaderTab + 右侧全局配置搜索跳板 */}
      <HeaderTab items={headerTabItems} value={activeTab} onChange={handleTabChange} append={searchJumpAppend} />

      {hasLoadFailure && (
        <div
          role="alert"
          className="rounded-[12px] border border-[var(--status-err)]/30 bg-[var(--status-err-soft)] px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3"
        >
          <div className="flex items-start gap-2.5 min-w-0">
            <AlertTriangle className="h-4 w-4 text-[var(--status-err)] shrink-0 mt-0.5" />
            <div className="min-w-0 space-y-0.5">
              <div className="text-[13px] font-semibold text-[var(--fg-primary)]">
                部分系统配置加载失败，已暂停受影响配置的保存
              </div>
              <p className="text-xs text-[var(--fg-secondary)] leading-relaxed">
                {envQ.isError && failedSettingKeys.length > 0
                  ? `系统环境参数及 ${failedSettingKeys.length} 项配置（${failedSettingKeys.slice(0, 4).join('、')}${failedSettingKeys.length > 4 ? ' 等' : ''}）未能加载。`
                  : envQ.isError
                    ? '系统环境参数加载失败。'
                    : failedSettingKeys.length > 0
                      ? `${failedSettingKeys.length} 项配置（${failedSettingKeys.slice(0, 4).join('、')}${failedSettingKeys.length > 4 ? ' 等' : ''}）未能加载。`
                      : '系统配置聚合加载失败。'}
                为防误覆盖生产配置，请先重新加载后再保存。
              </p>
            </div>
          </div>
          <Button
            size="sm"
            variant="secondary"
            loading={envQ.isFetching || settingsBundleQ.isFetching}
            onClick={() => {
              void envQ.refetch()
              void settingsBundleQ.refetch()
            }}
            className="shrink-0 self-start sm:self-center"
          >
            {!(envQ.isFetching || settingsBundleQ.isFetching) && <RefreshCw className="h-3.5 w-3.5" />}
            重新加载
          </Button>
        </div>
      )}

      {/* ==================== Tab 1: 系统（宽屏 2×2 双列 Bento：基础+TSLM / 下载器+媒体服） ==================== */}
      {activeTab === 'system' && (
        <div key="settings-tab-system" className="space-y-4 mp-anim-tab-in">
          {/* 行 1：基础设置 | 外置识别模型网关 (TSLM) */}
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-stretch">
            <SettingSectionCard
              id="sec-system-basic"
              icon={<Server />}
              tone="accent"
              title="基础设置"
              dirty={dirtyFlags.basic}
              highlighted={pulseSectionId === 'sec-system-basic'}
              actions={
                <>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => setAdvancedModal({ open: true, tab: 'system' })}
                  >
                    <SlidersHorizontal className="h-3.5 w-3.5" /> 高级设置
                  </Button>
                  <Button
                    size="sm"
                    variant={dirtyFlags.basic ? 'primary' : 'secondary'}
                    disabled={!dirtyFlags.basic && savingSection !== 'sec-system-basic'}
                    loading={savingSection === 'sec-system-basic'}
                    onClick={() => void saveBasicSection()}
                  >
                    <Save className="h-3.5 w-3.5" /> 保存
                  </Button>
                </>
              }
            >
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div className="sm:col-span-2">
                  <Label htmlFor="setting-app-domain">站点访问域名</Label>
                  <div className="relative">
                    <Globe className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-[var(--fg-muted)]" />
                    <Input
                      id="setting-app-domain"
                      value={cfg.app_domain}
                      onChange={e => setField('app_domain', e.target.value)}
                      placeholder="https://mp.example.com"
                      className="pl-8 font-mono text-xs mp-privacy"
                    />
                  </div>
                </div>
                <div>
                  <div className="flex items-center gap-1 mb-1.5">
                    <Label htmlFor="setting-api-token" className="mb-0">
                      API Token
                    </Label>
                    <FieldHelpTip
                      label="API Token"
                      summary="供外部工具、快捷指令或浏览器扩展访问本系统 API 的认证密钥。"
                      recommended="不少于 16 位字符，可点击右侧按钮随机生成"
                    />
                  </div>
                  <SecretInput
                    id="setting-api-token"
                    value={cfg.api_token || ''}
                    onChange={v => setField('api_token', v)}
                    placeholder="不少于 16 位字符"
                    leadingIcon={<KeyRound />}
                    copyLabel="复制 API Token"
                    extraActions={
                      <button
                        type="button"
                        title="重新生成随机 Token"
                        aria-label="重新生成随机 Token"
                        onClick={() => {
                          if (String(cfg.api_token || '').trim()) {
                            setConfirmRegenTokenOpen(true)
                          } else {
                            generateRandomApiToken()
                          }
                        }}
                        className="h-6 w-6 mp-touch-target rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40 cursor-pointer transition-colors"
                      >
                        <RefreshCw className="h-3.5 w-3.5" />
                      </button>
                    }
                  />
                </div>
                <div>
                  <div className="flex items-center gap-1 mb-1.5">
                    <Label htmlFor="setting-github-token" className="mb-0">
                      GitHub Token
                    </Label>
                    <FieldHelpTip
                      label="GitHub Token"
                      summary="用于拉取 GitHub 插件与词表更新，避免匿名接口触发限流。"
                      recommended="不装第三方插件可留空"
                    />
                  </div>
                  <SecretInput
                    id="setting-github-token"
                    value={cfg.github_token || ''}
                    onChange={v => setField('github_token', v)}
                    placeholder="ghp_...（可选）"
                    leadingIcon={<KeyRound />}
                    copyLabel="复制 GitHub Token"
                  />
                </div>
              </div>
            </SettingSectionCard>

            <SettingSectionCard
              id="sec-system-tslm"
              icon={<Bot />}
              tone="accent"
              title="外置识别模型（TSLM）"
              subtitle="当内置文件名解析置信度不足时，调用外置轻量识别服务辅助纠偏"
              dirty={dirtyFlags.tslm}
              help={{
                label: '外置识别模型（TSLM）',
                summary: '当内置词法引擎（NeoLex v2）对复杂种子名置信度不足时，调用外置小模型网关辅助纠偏。',
                recommended: '日常选「低置信兜底」，阈值 0.85',
              }}
              highlighted={pulseSectionId === 'sec-system-tslm'}
              actions={
                <>
                  <Button size="sm" variant="secondary" loading={probeTslmMut.isPending} onClick={() => probeTslmMut.mutate()}>
                    <Activity className="h-3.5 w-3.5" /> 连通探活
                  </Button>
                  <Button
                    size="sm"
                    variant={dirtyFlags.tslm ? 'primary' : 'secondary'}
                    disabled={!dirtyFlags.tslm && savingSection !== 'sec-system-tslm'}
                    loading={savingSection === 'sec-system-tslm'}
                    onClick={() => void saveTslmSection()}
                  >
                    <Save className="h-3.5 w-3.5" /> 保存
                  </Button>
                </>
              }
            >
              <div className="space-y-3.5">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div>
                    <Label htmlFor="setting-tslm-endpoint">网关地址</Label>
                    <Input
                      id="setting-tslm-endpoint"
                      value={cfg.tslm_endpoint}
                      onChange={e => setField('tslm_endpoint', e.target.value)}
                      placeholder="http://127.0.0.1:8765"
                      className="font-mono text-xs mp-privacy"
                    />
                  </div>
                  <div>
                    <Label htmlFor="setting-tslm-token">访问令牌</Label>
                    <SecretInput id="setting-tslm-token" value={cfg.tslm_token} onChange={v => setField('tslm_token', v)} />
                  </div>
                  <div>
                    <Label htmlFor={`${idPrefix}-tslm-mode`}>协同模式</Label>
                    <Select
                      id={`${idPrefix}-tslm-mode`}
                      value={cfg.tslm_mode}
                      onValueChange={v => setField('tslm_mode', v)}
                      options={[
                        { value: 'off', label: '关闭（仅用内置文件名识别 · NeoLex v2）' },
                        { value: 'ingest_and_fallback', label: '低置信兜底（推荐默认）' },
                        { value: 'batch_all', label: '搜索批量识别' },
                        { value: 'prefer_model', label: '外置模型优先' },
                        { value: 'shadow_compare', label: '影子对比（并行评测不改结果）' },
                      ]}
                    />
                  </div>
                  <div>
                    <div className="flex items-center gap-1 mb-1.5">
                      <Label htmlFor="setting-tslm-confidence" className="mb-0">
                        低置信兜底阈值
                      </Label>
                      <FieldHelpTip
                        label="低置信兜底阈值"
                        summary="内置词法识别置信度低于该值时，才请求外置模型介入。"
                        recommended="0.85（0.70–0.90 之间）"
                      />
                    </div>
                    <NumberInput
                      id="setting-tslm-confidence"
                      aria-label="低置信兜底阈值"
                      step={0.05}
                      min={0}
                      max={1}
                      value={cfg.tslm_confidence}
                      onValueChange={v => setField('tslm_confidence', v)}
                    />
                  </div>
                </div>
                {tslmProbeResult && (
                  <div className="mp-well px-3.5 py-2 flex items-center gap-2 text-xs">
                    <StatusDot status={tslmProbeResult.ok ? 'ok' : 'err'} />
                    <span className={tslmProbeResult.ok ? 'text-[var(--fg-primary)]' : 'text-[var(--status-err)]'}>
                      {tslmProbeResult.ok
                        ? `已连通 ${tslmProbeResult.version} · ${tslmProbeResult.model_hash} (${Math.round(tslmProbeResult.latency_ms || 0)}ms)`
                        : '探活失败，已回退内置词法识别（NeoLex v2）'}
                    </span>
                  </div>
                )}
              </div>
            </SettingSectionCard>
          </div>

          {/* 行 2：下载器 | 媒体服务器 */}
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-stretch">
            <SettingSectionCard
              id="sec-system-downloaders"
              icon={<Download />}
              tone="info"
              title="下载器"
              count={downloaders.length}
              highlighted={pulseSectionId === 'sec-system-downloaders'}
              actions={
                downloaders.length > 0 ? (
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() =>
                      setDlModal({ open: true, index: -1, item: createDefaultDownloader('qbittorrent', downloaders.length) })
                    }
                  >
                    <Plus className="h-3.5 w-3.5" /> 添加下载器
                  </Button>
                ) : undefined
              }
            >
              <ProgressiveGrid minItemWidth={280} gap={12}>
                {downloaders.map((dl, idx) => (
                  <DownloaderCard
                    key={downloaderStableKeys[idx]}
                    downloader={dl}
                    stats={dl.default ? downloaderStatQ.data || undefined : undefined}
                    testing={testingDlName === dl.name}
                    dragProps={buildDragProps('downloaders', idx, downloaders, setDownloaders, 'Downloaders', '下载器')}
                    onEdit={() => {
                      if (draggedRecentlyRef.current) return
                      setDlModal({ open: true, index: idx, item: dl })
                    }}
                    onTest={() => handleTestDownloader(dl)}
                    onDelete={() => requestDeleteDownloader(idx)}
                  />
                ))}
                {downloaders.length === 0 && (
                  <AddInstanceCard
                    label="添加下载器"
                    hint="qB / TR / rTorrent"
                    onClick={() =>
                      setDlModal({ open: true, index: -1, item: createDefaultDownloader('qbittorrent', downloaders.length) })
                    }
                  />
                )}
              </ProgressiveGrid>
            </SettingSectionCard>

            <SettingSectionCard
              id="sec-system-mediaservers"
              icon={<Tv />}
              tone="ok"
              title="媒体服务器"
              count={mediaServers.length}
              dirty={dirtyFlags.mediaservers}
              highlighted={pulseSectionId === 'sec-system-mediaservers'}
              actions={
                <>
                  {mediaServers.length > 0 && (
                    <Button
                      size="sm"
                      variant="secondary"
                      onClick={() =>
                        setMsModal({ open: true, index: -1, item: createDefaultMediaServer('emby', mediaServers.length) })
                      }
                    >
                      <Plus className="h-3.5 w-3.5" /> 添加媒体服务器
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant={dirtyFlags.mediaservers ? 'primary' : 'secondary'}
                    disabled={!dirtyFlags.mediaservers && savingSection !== 'sec-system-mediaservers'}
                    loading={savingSection === 'sec-system-mediaservers'}
                    onClick={() => void saveMediaServerDebounceSection()}
                  >
                    <Save className="h-3.5 w-3.5" /> 保存
                  </Button>
                </>
              }
            >
              <div className="space-y-4">
                <ProgressiveGrid minItemWidth={232} gap={12}>
                  {mediaServers.map((ms, idx) => (
                    <MediaServerCard
                      key={mediaServerStableKeys[idx]}
                      server={ms}
                      refreshing={refreshingMsName === ms.name}
                      dragProps={buildDragProps('mediaServers', idx, mediaServers, setMediaServers, 'MediaServers', '媒体服务器')}
                      onEdit={() => {
                        if (draggedRecentlyRef.current) return
                        setMsModal({ open: true, index: idx, item: ms })
                      }}
                      onRefresh={() => handleRefreshMediaServer(ms)}
                      onDelete={() => requestDeleteMediaServer(idx)}
                    />
                  ))}
                  {mediaServers.length === 0 && (
                    <AddInstanceCard
                      label="添加媒体服务器"
                      hint="Emby / Jellyfin / Plex"
                      onClick={() =>
                        setMsModal({ open: true, index: -1, item: createDefaultMediaServer('emby', mediaServers.length) })
                      }
                    />
                  )}
                </ProgressiveGrid>

                <div className="flex flex-col sm:flex-row sm:items-end justify-between gap-3 pt-2 border-t border-[var(--mp-hairline)]">
                  <div className="w-full sm:max-w-[200px] shrink-0">
                    <div className="flex items-center gap-1 mb-1.5">
                      <Label htmlFor="setting-emby-debounce" className="mb-0">
                        局部刷新防抖窗口
                      </Label>
                      <FieldHelpTip
                        label="局部刷新防抖窗口"
                        summary="短时间内连续入库多集时合并等待，窗口结束后再统一刷新媒体库。"
                        recommended="30 秒"
                      />
                    </div>
                    <NumberInput
                      id="setting-emby-debounce"
                      aria-label="局部刷新防抖窗口"
                      min={0}
                      unit="秒"
                      value={cfg.emby_refresh_debounce}
                      onValueChange={v => setField('emby_refresh_debounce', v)}
                    />
                  </div>
                  <p className="text-xs text-[var(--fg-muted)] sm:pb-1.5">
                    Emby 同步删除与 Plex 局部刷新在对应服务器卡片内配置。
                  </p>
                </div>
              </div>
            </SettingSectionCard>
          </div>
        </div>
      )}

      {/* ==================== Tab 2: 存储 & 目录 ==================== */}
      {activeTab === 'directory' && (
        <div key="settings-tab-directory" className="space-y-4 mp-anim-tab-in">
          {/* 存储实例卡片网格 */}
          <SettingSectionCard
            id="sec-dir-storage"
            icon={<HardDrive />}
            tone="info"
            title="存储实例"
            count={storages.length}
            highlighted={pulseSectionId === 'sec-dir-storage'}
            actions={
              storages.length > 0 ? (
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() =>
                    setStorageModal({ open: true, index: -1, item: createDefaultStorage('u115', storages.length) })
                  }
                >
                  <Plus className="h-3.5 w-3.5" /> 添加存储
                </Button>
              ) : undefined
            }
          >
            <ProgressiveGrid minItemWidth={256} gap={12}>
              {storages.map((st, idx) => {
                const stType = String(st.type || 'local').toLowerCase()
                const usage =
                  stType === 'local' && storageStatQ.data?.total_storage
                    ? { total: storageStatQ.data.total_storage, used: storageStatQ.data.used_storage }
                    : stType === 'u115' && storageStatQ.data?.cloud115_total
                      ? { total: storageStatQ.data.cloud115_total, used: storageStatQ.data.cloud115_used }
                      : undefined
                return (
                  <StorageCard
                    key={storageStableKeys[idx]}
                    storage={st}
                    usage={usage}
                    account={stType === 'u115' ? storageStatQ.data?.cloud115_account : undefined}
                    dragProps={buildDragProps('storages', idx, storages, setStorages, 'Storages', '存储')}
                    onEdit={() => {
                      if (draggedRecentlyRef.current) return
                      setStorageModal({ open: true, index: idx, item: st })
                    }}
                    onDelete={() => requestDeleteStorage(idx)}
                  />
                )
              })}
              {storages.length === 0 && (
                <AddInstanceCard
                  label="添加存储"
                  hint="115 / 阿里云盘 / OpenList / Rclone / SMB"
                  onClick={() =>
                    setStorageModal({ open: true, index: -1, item: createDefaultStorage('u115', storages.length) })
                  }
                />
              )}
            </ProgressiveGrid>

            <div className="mt-3 mp-well px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs">
              <span className="inline-flex items-center gap-2 text-[var(--fg-secondary)]">
                <Cloud className="h-3.5 w-3.5 text-[var(--status-info)] shrink-0" />
                <span>115 授权、速率防风控、STRM 与 302 反代已统一整合至「STRM」页面。</span>
              </span>
              <button
                type="button"
                onClick={() => navigate('/cloud?tab=settings')}
                className="inline-flex items-center gap-1 font-medium text-[var(--accent-text)] hover:underline cursor-pointer shrink-0"
              >
                <span>前往 STRM 管理 115、STRM 与 302 反代</span>
                <ArrowRight className="h-3.5 w-3.5" />
              </button>
            </div>
          </SettingSectionCard>

          {/* 折叠展开式目录配置列表 + 二级分类按钮（已移除重复的整理排除关键词） */}
          <SettingSectionCard
            id="sec-dir-list"
            icon={<FolderCog />}
            tone="accent"
            title="目录整理流水线"
            count={directories.length}
            dirty={dirtyDirectoryCount > 0}
            highlighted={pulseSectionId === 'sec-dir-list'}
            actions={
              <>
                <Button size="sm" variant="secondary" onClick={() => setCategoryModalOpen(true)}>
                  <FileCode2 className="h-3.5 w-3.5" /> 二级分类
                </Button>
                <Button size="sm" variant="secondary" onClick={handleAddDirectory}>
                  <Plus className="h-3.5 w-3.5" /> 添加目录
                </Button>
              </>
            }
          >
            {directories.length === 0 ? (
              <div className="mp-well px-4 py-8 text-center space-y-2">
                <div className="text-xs font-medium text-[var(--fg-primary)]">尚未配置整理目录</div>
                <Button size="xs" variant="secondary" onClick={handleAddDirectory}>
                  <Plus className="h-3 w-3" /> 新建目录
                </Button>
              </div>
            ) : (
              <div className="space-y-2.5">
                {directories.map((dir, idx) => {
                  const dirKey = directoryStableKeys[idx]
                  return (
                    <DirectoryCard
                      key={dirKey}
                      directory={dir}
                      index={idx}
                      storages={storages}
                      defaultExpanded={newlyAddedDirIdx === idx}
                      saving={savingSection === `dir-${idx}`}
                      resetVersion={dirResetVersion}
                      dragProps={buildDragProps(
                        'directories',
                        idx,
                        directories,
                        setDirectories,
                        'Directories',
                        '整理目录',
                        next => next.map((d, i) => ({ ...d, priority: i })),
                      )}
                      onDirtyChange={(dirty, draft) => handleDirectoryDirtyChange(dirKey, dirty, draft)}
                      onSave={next => handleSaveDirectoryAt(idx, next, dirKey)}
                      onDelete={() => requestDeleteDirectory(idx)}
                    />
                  )
                })}
              </div>
            )}
          </SettingSectionCard>

          {/* 刮削与重命名模板（可视化积木 + 源码双模 + 实时面包屑预览） */}
          <SettingSectionCard
            id="sec-dir-organize"
            icon={<FileCode2 />}
            tone="ok"
            title="刮削与重命名模板"
            dirty={dirtyFlags.organize}
            highlighted={pulseSectionId === 'sec-dir-organize'}
            actions={
              <>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => setAdvancedModal({ open: true, tab: 'media' })}
                >
                  <SlidersHorizontal className="h-3.5 w-3.5" /> 刮削策略
                </Button>
                <Button
                  size="sm"
                  variant={dirtyFlags.organize ? 'primary' : 'secondary'}
                  disabled={!dirtyFlags.organize && savingSection !== 'sec-dir-organize'}
                  loading={savingSection === 'sec-dir-organize'}
                  onClick={() => void saveOrganizeSection()}
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-4">
              <div className="grid grid-cols-1 md:grid-cols-3 gap-3 items-end">
                <div>
                  <Label htmlFor={`${idPrefix}-scrap-source`}>刮削数据源</Label>
                  <Select
                    id={`${idPrefix}-scrap-source`}
                    value={cfg.scrap_source}
                    onValueChange={v => setField('scrap_source', v)}
                    options={[
                      { value: 'themoviedb', label: 'TheMovieDb' },
                      { value: 'douban', label: '豆瓣' },
                      { value: 'bangumi', label: 'Bangumi' },
                      { value: 'anilist', label: 'AniList' },
                    ]}
                  />
                </div>
                <SettingSwitchTile
                  label="挂载盘自动清理空目录"
                  checked={Boolean(cfg.mounted_delete_empty_dirs)}
                  onCheckedChange={v => setField('mounted_delete_empty_dirs', v)}
                />
                <SettingSwitchTile
                  label="缺参按需 MediaInfo 探测"
                  help={{
                    summary: '当文件名缺少分辨率或编码信息时，按需读取视频文件头补全属性。',
                    recommended: '本地硬盘可开启；网盘挂载建议关闭以防触发风控',
                  }}
                  checked={Boolean(cfg.transfer_mediainfo_probe)}
                  onCheckedChange={v => setField('transfer_mediainfo_probe', v)}
                />
              </div>

              <div className="pt-2 border-t border-[var(--mp-hairline)]">
                <Suspense fallback={<div className="h-44 rounded-lg bg-[var(--tile-bg)] animate-pulse" />}>
                  <LazyRenameFormatEditor
                    mediaType={activeRenameTab}
                    onMediaTypeChange={tab => setField('rename_media_tab', tab)}
                    value={activeRenameFormat}
                    onChange={next =>
                      setField(activeRenameTab === 'tv' ? 'tv_rename_format' : 'movie_rename_format', next)
                    }
                    serverPreview={{
                      loading: renamePreviewQ.isFetching,
                      error:
                        renamePreviewQ.data?.success === false
                          ? renamePreviewQ.data.message || '重命名模板语法（Jinja2）有误'
                          : undefined,
                      name: renamePreviewQ.data?.name,
                    }}
                  />
                </Suspense>
              </div>
            </div>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 3: 规则 ==================== */}
      {activeTab === 'rule' && (
        <div key="settings-tab-rule" className="space-y-4 mp-anim-tab-in">
          {/* 统一的 L1-L3 过滤规则组主工作台（含内置正则/制作组/体积门槛，无重复自定义规则区） */}
          <SettingSectionCard
            id="sec-rule-groups"
            icon={<SlidersHorizontal />}
            tone="accent"
            title="过滤规则组"
            subtitle="三层过滤（L1-L3）：硬门槛淘汰 · 品质分档洗版 · 特征加权择优"
            count={filterProfiles.length}
            highlighted={pulseSectionId === 'sec-rule-groups'}
            actions={
              <>
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button size="sm" variant="ghost">
                      <Wrench className="h-3.5 w-3.5" />
                      <span>工具</span>
                      <ChevronDown className="h-3.5 w-3.5 opacity-70" />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end" className="w-48">
                    <DropdownMenuItem onSelect={() => setNeolexModalOpen(true)}>
                      <Sparkles className="h-3.5 w-3.5" /> 识别沙盒
                    </DropdownMenuItem>
                    <DropdownMenuItem onSelect={() => setFilterPkModalOpen(true)}>
                      <Swords className="h-3.5 w-3.5" /> PK 模拟
                    </DropdownMenuItem>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem onSelect={() => setRuleShareModal({ open: true, mode: 'import' })}>
                      <Upload className="h-3.5 w-3.5" /> 导入规则
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={filterProfiles.length === 0 && customRules.length === 0}
                      onSelect={() => setRuleShareModal({ open: true, mode: 'export' })}
                    >
                      <Share2 className="h-3.5 w-3.5" /> 导出规则
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
                {filterProfiles.length > 0 && (
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() =>
                      setFilterModal({
                        open: true,
                        index: -1,
                        item: createDefaultFilterProfile(filterProfiles.length),
                      })
                    }
                  >
                    <Plus className="h-3.5 w-3.5" /> 新建规则组
                  </Button>
                )}
              </>
            }
          >
            <ProgressiveGrid minItemWidth={272} gap={12}>
              {filterProfiles.map((prof, idx) => (
                <FilterRuleGroupCard
                  key={filterProfileStableKeys[idx]}
                  profile={prof}
                  dragProps={buildDragProps(
                    'filterProfiles',
                    idx,
                    filterProfiles,
                    setFilterProfiles,
                    'StructuredFilterProfiles',
                    '过滤规则组',
                  )}
                  onEdit={() => {
                    if (draggedRecentlyRef.current) return
                    setFilterModal({ open: true, index: idx, item: prof })
                  }}
                  onDelete={() => requestDeleteFilterProfile(idx)}
                />
              ))}
              {filterProfiles.length === 0 && (
                <AddInstanceCard
                  label="新建规则组"
                  hint="硬门槛 · 品质分档 · 特征加权"
                  onClick={() =>
                    setFilterModal({
                      open: true,
                      index: -1,
                      item: createDefaultFilterProfile(filterProfiles.length),
                    })
                  }
                />
              )}
            </ProgressiveGrid>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 4: 搜索 & 下载（宽屏两列：左 7 策略 | 右 5 默认搜索站点） ==================== */}
      {activeTab === 'search' && (
        <div key="settings-tab-search" className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-start mp-anim-tab-in">
          <SettingSectionCard
            id="sec-search-basic"
            icon={<Search />}
            tone="accent"
            title="搜索与下载策略"
            dirty={dirtyFlags.search}
            highlighted={pulseSectionId === 'sec-search-basic'}
            className="xl:col-span-7"
            actions={
              <Button
                size="sm"
                variant={dirtyFlags.search ? 'primary' : 'secondary'}
                disabled={!dirtyFlags.search && savingSection !== 'sec-search-basic'}
                loading={savingSection === 'sec-search-basic'}
                onClick={() => void saveSearchSection()}
              >
                <Save className="h-3.5 w-3.5" /> 保存
              </Button>
            }
          >
            <div className="space-y-4">
              {/* 多选媒体数据源芯片（含 AniList） */}
              <div className="space-y-2">
                <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">媒体检索数据源</div>
                <div className="flex flex-wrap gap-2">
                  {SEARCH_SOURCE_OPTIONS.map(opt => {
                    const idx = selectedSearchSources.indexOf(opt.value)
                    const active = idx >= 0
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => toggleSearchSource(opt.value)}
                        title={opt.desc}
                        className={cn(
                          'mp-tile px-3 py-2 text-xs font-medium inline-flex items-center gap-2 cursor-pointer',
                          active && 'is-selected text-[var(--accent-text)]',
                        )}
                      >
                        <span
                          aria-hidden={!active || undefined}
                          className={cn(
                            'h-4 w-4 rounded text-[11px] tabular-nums inline-flex items-center justify-center shrink-0 transition-colors',
                            active
                              ? 'bg-[var(--accent-primary)] text-white'
                              : 'border border-[var(--border-strong)] text-transparent',
                          )}
                        >
                          {active ? idx + 1 : '0'}
                        </span>
                        <span>{opt.label}</span>
                      </button>
                    )
                  })}
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div>
                  <Label htmlFor="setting-search-timeout">单站搜索超时</Label>
                  <NumberInput
                    id="setting-search-timeout"
                    aria-label="单站搜索超时"
                    min={5}
                    unit="秒"
                    value={cfg.search_timeout_sec}
                    onValueChange={v => setField('search_timeout_sec', v)}
                  />
                </div>
                <div>
                  <Label htmlFor="setting-search-pages">单站检索页数</Label>
                  <NumberInput
                    id="setting-search-pages"
                    aria-label="单站检索页数"
                    min={1}
                    max={20}
                    unit="页"
                    value={cfg.search_resource_pages}
                    onValueChange={v => setField('search_resource_pages', v)}
                  />
                </div>
                <div>
                  <Label htmlFor="setting-torrent-tag">种子自动标签</Label>
                  <Input
                    id="setting-torrent-tag"
                    value={cfg.torrent_tag}
                    onChange={e => setField('torrent_tag', e.target.value)}
                    placeholder="MoviePilot"
                  />
                </div>
                <div>
                  <Label htmlFor="setting-exclude-tags">排除整理标签（逗号分隔）</Label>
                  <Input
                    id="setting-exclude-tags"
                    value={cfg.transfer_exclude_tags}
                    onChange={e => setField('transfer_exclude_tags', e.target.value)}
                    placeholder="keep,保种,seed"
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                <SettingSwitchTile
                  label="命中高档即早停"
                  help={{
                    summary: '搜到符合所选规则组最高画质档位的种子后立即结束后续搜索，缩短等待时间。',
                    recommended: '开启（追求最高可洗版画质时可关闭）',
                  }}
                  checked={Boolean(cfg.search_early_stop)}
                  onCheckedChange={v => setField('search_early_stop', v)}
                />
                <SettingSwitchTile
                  label="多片名扩展搜索"
                  checked={Boolean(cfg.search_multiple_name)}
                  onCheckedChange={v => setField('search_multiple_name', v)}
                />
              </div>

              {/* 搜索过滤规则组多选有序绑定 */}
              <OrderedRuleGroupPicker
                label="默认搜索规则组"
                hint="留空不限"
                emptyText="未指定规则组，手动搜索时不自动过滤"
                help={{
                  summary: '手动搜索时按顺位套用的三层筛选规则组，前置规则组始终优先串联，其余按分类与顺位生效。',
                  recommended: '启用前置组与常用分类组，拖动可调整优先级',
                }}
                options={ruleGroupNames}
                optionMetas={ruleGroupOptionMetas}
                value={searchFilterRuleGroups}
                onChange={setSearchFilterRuleGroups}
              />

              <div className="space-y-2">
                <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">种子下载优选排序</div>
                <div className="flex flex-wrap gap-2">
                  {TORRENT_PRIORITY_OPTIONS.map(opt => {
                    const idx = torrentPriority.indexOf(opt.value)
                    const active = idx >= 0
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => {
                          const next = active
                            ? torrentPriority.filter(v => v !== opt.value)
                            : [...torrentPriority, opt.value]
                          setTorrentPriority(next)
                        }}
                        className={cn(
                          'mp-tile px-3 py-2 text-xs font-medium flex items-center gap-2 cursor-pointer',
                          active && 'is-selected text-[var(--accent-text)]',
                        )}
                      >
                        <span
                          aria-hidden={!active || undefined}
                          className={cn(
                            'h-4 w-4 rounded text-[11px] tabular-nums inline-flex items-center justify-center shrink-0 transition-colors',
                            active
                              ? 'bg-[var(--accent-primary)] text-white'
                              : 'border border-[var(--border-strong)] text-transparent',
                          )}
                        >
                          {active ? idx + 1 : '0'}
                        </span>
                        <span>{opt.label}</span>
                      </button>
                    )
                  })}
                </div>
              </div>
            </div>
          </SettingSectionCard>

          {/* 默认搜索站点可选磁贴网格 */}
          <SettingSectionCard
            id="sec-search-sites"
            icon={<Activity />}
            tone="info"
            title="默认搜索站点"
            instant
            instantSaved={Boolean(instantSavedMap['search-sites'])}
            subtitle="点击磁贴即时生效，未选时检索全部已启用站点"
            count={`${selectedSearchSites.length} / ${(sitesQ.data || []).length}`}
            highlighted={pulseSectionId === 'sec-search-sites'}
            className="xl:col-span-5"
            actions={
              <>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    const allIds = (sitesQ.data || []).map(s => s.id)
                    setSelectedSearchSites(allIds)
                    void persistSettingKey('IndexerSites', allIds, '已全选默认搜索站点')
                  }}
                >
                  全选
                </Button>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setSelectedSearchSites([])
                    void persistSettingKey('IndexerSites', [], '已清空默认搜索站点')
                  }}
                >
                  清空
                </Button>
              </>
            }
          >
            {(sitesQ.data || []).length === 0 ? (
              <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无已配置的站点</div>
            ) : (
              <div className="flex flex-wrap gap-2">
                {(sitesQ.data || []).map(site => {
                  const selected = selectedSearchSites.includes(site.id)
                  return (
                    <button
                      key={site.id}
                      type="button"
                      onClick={() => {
                        const next = selected
                          ? selectedSearchSites.filter(id => id !== site.id)
                          : [...selectedSearchSites, site.id]
                        setSelectedSearchSites(next)
                        void persistSettingKey('IndexerSites', next, '').then(ok => {
                          if (ok) flashInstantSaved('search-sites')
                        })
                      }}
                      className={cn(
                        'mp-tile px-3 py-2 text-xs font-medium inline-flex items-center gap-2 cursor-pointer',
                        selected && 'is-selected text-[var(--accent-text)]',
                      )}
                    >
                      <StatusDot status={site.is_active === false ? 'idle' : 'ok'} />
                      <span>{site.name}</span>
                    </button>
                  )
                })}
              </div>
            )}
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 5: 订阅（宽屏两列：左 7 订阅与洗版策略 | 右 5 RSS站点与分类回填） ==================== */}
      {activeTab === 'subscribe' && (
        <div key="settings-tab-subscribe" className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-start mp-anim-tab-in">
          <SettingSectionCard
            id="sec-subscribe-basic"
            icon={<Rss />}
            tone="accent"
            title="订阅与洗版策略"
            dirty={dirtyFlags.subscribe}
            highlighted={pulseSectionId === 'sec-subscribe-basic'}
            className="xl:col-span-7"
            actions={
              <Button
                size="sm"
                variant={dirtyFlags.subscribe ? 'primary' : 'secondary'}
                disabled={!dirtyFlags.subscribe && savingSection !== 'sec-subscribe-basic'}
                loading={savingSection === 'sec-subscribe-basic'}
                onClick={() => void saveSubscribeSection()}
              >
                <Save className="h-3.5 w-3.5" /> 保存
              </Button>
            }
          >
            <div className="space-y-4">
              {/* 2 列紧凑网格，在 7/12 宽屏列与中小屏下自然整齐对齐 */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 items-end">
                <div>
                  <Label htmlFor={`${idPrefix}-subscribe-mode`}>订阅刷新模式</Label>
                  <Select
                    id={`${idPrefix}-subscribe-mode`}
                    value={cfg.subscribe_mode || 'rss'}
                    onValueChange={v => setField('subscribe_mode', v)}
                    options={[
                      { value: 'rss', label: 'RSS 订阅源轮询' },
                      { value: 'spider', label: '站点页增量抓取 (Spider)' },
                    ]}
                  />
                </div>
                <div>
                  <Label htmlFor="setting-subscribe-rss-interval">RSS 刷新周期</Label>
                  <NumberInput
                    id="setting-subscribe-rss-interval"
                    aria-label="RSS 刷新周期"
                    min={5}
                    unit="分钟"
                    value={cfg.subscribe_rss_interval}
                    onValueChange={v => setField('subscribe_rss_interval', v)}
                  />
                </div>
                <div>
                  <Label htmlFor={`${idPrefix}-subscribe-search-interval`}>定时补搜间隔</Label>
                  <Select
                    id={`${idPrefix}-subscribe-search-interval`}
                    value={String(cfg.subscribe_search_interval ?? '24')}
                    onValueChange={v => {
                      setField('subscribe_search_interval', v)
                      setField('subscribe_search_schedule', v !== '0')
                    }}
                    options={SUBSCRIBE_SEARCH_INTERVAL_OPTIONS.map(o => ({ value: o.value, label: o.label }))}
                  />
                </div>
                <div>
                  <Label htmlFor="setting-subscribe-concurrency">补搜并发数</Label>
                  <NumberInput
                    id="setting-subscribe-concurrency"
                    aria-label="补搜并发数"
                    min={1}
                    max={16}
                    disabled={String(cfg.subscribe_search_interval) === '0'}
                    value={cfg.subscribe_search_concurrency}
                    onValueChange={v => setField('subscribe_search_concurrency', v)}
                  />
                </div>
                <div>
                  <Label htmlFor="setting-subscribe-timeout">单次补搜超时</Label>
                  <NumberInput
                    id="setting-subscribe-timeout"
                    aria-label="单次补搜超时"
                    min={10}
                    unit="秒"
                    disabled={String(cfg.subscribe_search_interval) === '0'}
                    value={cfg.subscribe_search_timeout}
                    onValueChange={v => setField('subscribe_search_timeout', v)}
                  />
                </div>
                <SettingSwitchTile
                  label="入库前校验本地媒体库"
                  checked={Boolean(cfg.subscribe_local_check)}
                  onCheckedChange={v => setField('subscribe_local_check', v)}
                />
              </div>

              <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 pt-1 items-start">
                <OrderedRuleGroupPicker
                  label="默认订阅规则组"
                  help={{
                    summary: '新订阅默认套用的三层过滤规则组（L1-L3），前置门禁自动串联，分类组按影片二级分类路由。',
                    recommended: '启用前置门禁及对应分类规则组，拖动可调顺位',
                  }}
                  options={ruleGroupNames}
                  optionMetas={ruleGroupOptionMetas}
                  value={subscribeFilterRuleGroups}
                  onChange={next => {
                    setSubscribeFilterRuleGroups(next)
                    if (next[0]) setField('default_sub_rule_group', next[0])
                  }}
                />
                <OrderedRuleGroupPicker
                  label="默认洗版规则组"
                  help={{
                    summary: '订阅开启自动升级画质（洗版）时参考的三层过滤规则组，靠前规则组优先匹配。',
                    recommended: '选择含 4K / REMUX 分档的规则组，拖动可调顺位',
                  }}
                  options={ruleGroupNames}
                  optionMetas={ruleGroupOptionMetas}
                  value={bestVersionFilterRuleGroups}
                  onChange={next => {
                    setBestVersionFilterRuleGroups(next)
                    if (next[0]) setField('best_version_rule_group', next[0])
                  }}
                />
              </div>
            </div>
          </SettingSectionCard>

          {/* 右列（5/12）：RSS 订阅站点 + 分类自动填充与下载后回填 */}
          <div className="xl:col-span-5 space-y-4">
          <SettingSectionCard
            id="sec-subscribe-sites"
            icon={<Rss />}
            tone="info"
            title="RSS 订阅站点"
            instant
            instantSaved={Boolean(instantSavedMap['rss-sites'])}
            subtitle="点击磁贴即时生效"
            count={`${selectedRssSites.length} / ${(sitesQ.data || []).length}`}
            highlighted={pulseSectionId === 'sec-subscribe-sites'}
            actions={
              <>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    const allIds = (sitesQ.data || []).map(s => s.id)
                    setSelectedRssSites(allIds)
                    void persistSettingKey('RssSites', allIds, '已全选 RSS 订阅站点')
                  }}
                >
                  全选
                </Button>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setSelectedRssSites([])
                    void persistSettingKey('RssSites', [], '已清空 RSS 订阅站点')
                  }}
                >
                  清空
                </Button>
              </>
            }
          >
            {(sitesQ.data || []).length === 0 ? (
              <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无已配置的站点</div>
            ) : (
              <div className="flex flex-wrap gap-2">
                {(sitesQ.data || []).map(site => {
                  const selected = selectedRssSites.includes(site.id)
                  return (
                    <button
                      key={site.id}
                      type="button"
                      onClick={() => {
                        const next = selected
                          ? selectedRssSites.filter(id => id !== site.id)
                          : [...selectedRssSites, site.id]
                        setSelectedRssSites(next)
                        void persistSettingKey('RssSites', next, '').then(ok => {
                          if (ok) flashInstantSaved('rss-sites')
                        })
                      }}
                      className={cn(
                        'mp-tile px-3 py-2 text-xs font-medium inline-flex items-center gap-2 cursor-pointer',
                        selected && 'is-selected text-[var(--accent-text)]',
                      )}
                    >
                      <StatusDot status={site.is_active === false ? 'idle' : 'ok'} />
                      <span>{site.name}</span>
                    </button>
                  )
                })}
              </div>
            )}
          </SettingSectionCard>

          {/* 订阅规则自动填充与下载后回填（100% 对齐原版 SubscribeAutoFillSetting） */}
          <SettingSectionCard
            id="sec-subscribe-autofill"
            icon={<Sparkles />}
            tone="ok"
            title="订阅规则自动填充"
            subtitle="按二级分类自动填充新订阅配置，并支持下载后回填"
            count={subCategoryRules.length}
            highlighted={pulseSectionId === 'sec-subscribe-autofill'}
          >
            <div className="space-y-4">
              {/* 1. 分类自动填充规则列表 */}
              <div className="space-y-2.5">
                <div className="flex items-center gap-1.5">
                  <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0">分类自动填充规则</div>
                  <FieldHelpTip
                    label="分类自动填充规则"
                    summary="新增订阅命中对应二级分类时，自动套用该规则设置的分辨率、质量、特效、包含/排除、站点、过滤规则组与下载目录；仅填充空字段，同分类按顺序以靠前规则为准。"
                  />
                </div>

                <ProgressiveGrid minItemWidth={236} gap={12}>
                  {subCategoryRules.map((rule, idx) => {
                    const shadowed = shadowedCategoryMap.get(rule.id)
                    const tags = getCategoryRuleTags(rule)
                    return (
                      <div
                        key={rule.id || idx}
                        role="button"
                        tabIndex={0}
                        onClick={() => setSubCatModal({ open: true, index: idx, item: rule })}
                        onKeyDown={e => {
                          if (e.target !== e.currentTarget) return
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            setSubCatModal({ open: true, index: idx, item: rule })
                          }
                        }}
                        className={cn(
                          'mp-tile px-3.5 py-3 cursor-pointer flex flex-col gap-2 text-left transition-opacity focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
                          !rule.enabled && 'opacity-55',
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex items-center gap-1.5 min-w-0">
                            <Badge tone={rule.type === '电影' ? 'info' : 'accent'}>{rule.type}</Badge>
                            {shadowed && shadowed.length > 0 && (
                              <Tooltip>
                                <TooltipTrigger asChild>
                                  <span
                                    className="inline-flex items-center text-[var(--status-warn)]"
                                    onClick={e => e.stopPropagation()}
                                  >
                                    <AlertTriangle className="h-3.5 w-3.5" />
                                  </span>
                                </TooltipTrigger>
                                <TooltipContent>
                                  分类「{shadowed.join('、')}」已被更靠前的启用规则覆盖，当前不会生效
                                </TooltipContent>
                              </Tooltip>
                            )}
                          </div>
                          <div onClick={e => e.stopPropagation()}>
                            <Switch
                              checked={rule.enabled}
                              disabled={savingSubAutoFill}
                              aria-label={`启停规则 ${formatCategoryRuleTitle(rule)}`}
                              onCheckedChange={v => void toggleSubCategoryRuleEnabled(idx, v)}
                            />
                          </div>
                        </div>

                        <div className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">
                          {formatCategoryRuleTitle(rule)}
                        </div>

                        <div className="flex flex-wrap gap-1">
                          {tags.length > 0 ? (
                            tags.map(tag => (
                              <span
                                key={tag}
                                className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)]/80 border border-[var(--border-subtle)] text-[11px] text-[var(--fg-secondary)] max-w-full truncate"
                              >
                                {tag}
                              </span>
                            ))
                          ) : (
                            <span className="text-[11px] text-[var(--fg-muted)]">无覆盖项</span>
                          )}
                        </div>
                      </div>
                    )
                  })}
                  <AddInstanceCard
                    label="添加分类规则"
                    hint="按二级分类自动套用规格、站点与规则组"
                    onClick={() =>
                      setSubCatModal({
                        open: true,
                        index: -1,
                        item: {
                          id: newSubscribeCategoryRuleId(),
                          enabled: true,
                          type: '电视剧',
                          categories: [],
                        },
                      })
                    }
                  />
                </ProgressiveGrid>
              </div>

              {/* 2. 下载后自动回填（对齐原版 SubscribeDownloadBackfill：选中即生效，全取消即关闭） */}
              <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2.5">
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-1.5">
                    <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0">下载后自动回填</div>
                    <FieldHelpTip
                      label="下载后自动回填"
                      summary="电视剧订阅首次下载后，将资源的规格、流媒体平台、制作组或站点自动回填至订阅的空字段，使后续剧集沿用同一版本源。仅填充空字段，洗版订阅跳过回填。"
                      recommended="建议勾选分辨率、质量、特效、制作组与站点"
                    />
                    <span className="px-1.5 py-0.5 rounded bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium leading-none">
                      {instantSavedMap.backfill ? '✓ 已保存' : '即时生效'}
                    </span>
                  </div>
                  <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                    {backfillFields.length > 0 ? `已选 ${backfillFields.length}/${SUBSCRIBE_BACKFILL_OPTIONS.length}` : '未开启'}
                  </span>
                </div>

                <div className="flex flex-wrap gap-2" role="group" aria-label="下载后自动回填">
                  {SUBSCRIBE_BACKFILL_OPTIONS.map(item => {
                    const selected = backfillFields.includes(item.key)
                    return (
                      <button
                        key={item.key}
                        type="button"
                        aria-pressed={selected}
                        disabled={savingBackfill}
                        onClick={() => void toggleDownloadBackfillField(item.key)}
                        className={cn(
                          'mp-tile px-3 py-1.5 text-xs font-medium inline-flex items-center gap-1.5 cursor-pointer',
                          selected && 'is-selected text-[var(--accent-text)]',
                        )}
                      >
                        {selected && <Check className="h-3.5 w-3.5 stroke-[2.5] shrink-0" />}
                        <span>{item.label}</span>
                      </button>
                    )
                  })}
                </div>
                <p className="text-[11px] text-[var(--fg-muted)] leading-5">
                  同时开启流媒体平台和制作组时，将按标题先后顺序一并写入订阅的「包含」条件；仅对非洗版剧集生效且不覆盖已有设置。
                </p>
              </div>
            </div>
          </SettingSectionCard>
          </div>
        </div>
      )}

      {/* ==================== Tab 6: 通知（宽屏两列：左 7 渠道+模板 | 右 5 场景开关+时段） ==================== */}
      {activeTab === 'notification' && (
        <div key="settings-tab-notification" className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-start mp-anim-tab-in">
          {/* 左列：通知渠道 + 通知消息模板 */}
          <div className="xl:col-span-7 space-y-4">
            <SettingSectionCard
              id="sec-notif-channels"
              icon={<Bell />}
              tone="accent"
              title="通知渠道"
              count={notifications.length}
              highlighted={pulseSectionId === 'sec-notif-channels'}
              actions={
                notifications.length > 0 ? (
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() =>
                      setNotifModal({
                        open: true,
                        index: -1,
                        item: createDefaultNotification('telegram', notifications.length),
                      })
                    }
                  >
                    <Plus className="h-3.5 w-3.5" /> 添加通知渠道
                  </Button>
                ) : undefined
              }
            >
              <ProgressiveGrid minItemWidth={240} gap={12}>
                {notifications.map((ch, idx) => (
                  <NotificationChannelCard
                    key={notificationStableKeys[idx]}
                    channel={ch}
                    testing={testingNotifName === ch.name}
                    dragProps={buildDragProps(
                      'notifications',
                      idx,
                      notifications,
                      setNotifications,
                      'Notifications',
                      '通知渠道',
                    )}
                    onEdit={() => {
                      if (draggedRecentlyRef.current) return
                      setNotifModal({ open: true, index: idx, item: ch })
                    }}
                    onTest={() => handleTestNotification(ch)}
                    onDelete={() => requestDeleteNotification(idx)}
                  />
                ))}
                {notifications.length === 0 && (
                  <AddInstanceCard
                    label="添加通知渠道"
                    hint="Telegram / 企业微信 / Webhook"
                    onClick={() =>
                      setNotifModal({
                        open: true,
                        index: -1,
                        item: createDefaultNotification('telegram', notifications.length),
                      })
                    }
                  />
                )}
              </ProgressiveGrid>
            </SettingSectionCard>

            <SettingSectionCard
              id="sec-notif-templates"
              icon={<MessageSquareText />}
              tone="ok"
              title="通知消息模板"
              count={NOTIFICATION_TEMPLATE_METAS.length}
              highlighted={pulseSectionId === 'sec-notif-templates'}
              actions={
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => setNotifTemplateModal({ open: true, type: 'organizeSuccess' })}
                >
                  <FileCode2 className="h-3.5 w-3.5" /> 模板编辑器
                </Button>
              }
            >
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                {NOTIFICATION_TEMPLATE_METAS.map(meta => {
                  const entry = notificationTemplates[meta.key]
                  return (
                    <button
                      key={meta.key}
                      type="button"
                      onClick={() => setNotifTemplateModal({ open: true, type: meta.key })}
                      className="group mp-tile text-left min-h-[70px] px-3.5 py-3 cursor-pointer flex flex-col justify-between gap-1.5"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-[13.5px] font-semibold text-[var(--fg-primary)]">{meta.label}</span>
                        <Badge tone="neutral">{meta.variables.length} 变量</Badge>
                      </div>
                      <div className="font-mono text-[11px] text-[var(--fg-secondary)] truncate bg-[var(--bg-surface)]/70 px-2 py-1 rounded">
                        {entry?.title_template || meta.defaultTitle}
                      </div>
                    </button>
                  )
                })}
              </div>
            </SettingSectionCard>
          </div>

          {/* 右列：场景通知开关 + 通知发送时段 */}
          <div className="xl:col-span-5 space-y-4">
            <SettingSectionCard
              id="sec-notif-matrix"
              icon={<SlidersHorizontal />}
              tone="info"
              title="场景通知开关"
              instant
              instantSaved={Boolean(instantSavedMap['notif-matrix'])}
              highlighted={pulseSectionId === 'sec-notif-matrix'}
            >
              <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)]">
                {notifSwitches.map((item, idx) => (
                  <div
                    key={item.mtype}
                    className="px-3.5 py-2.5 flex flex-col sm:flex-row sm:items-center justify-between gap-2"
                  >
                    <div className="min-w-0">
                      <div className="text-[13px] font-medium text-[var(--fg-primary)]">{item.label}</div>
                      <div className="text-[11px] text-[var(--fg-muted)]">{item.desc}</div>
                    </div>
                    <SegmentedControl
                      size="sm"
                      ariaLabel={`${item.label}通知范围`}
                      className="self-start sm:self-center shrink-0"
                      value={item.action}
                      onValueChange={nextAction => {
                        const next = notifSwitches.map((row, i) => (i === idx ? { ...row, action: nextAction } : row))
                        setNotifSwitches(next)
                        void persistSettingKey(
                          'NotificationSwitchs',
                          next.map(r => ({ mtype: r.mtype, action: r.action })),
                          '',
                        ).then(ok => {
                          if (ok) flashInstantSaved('notif-matrix')
                        })
                      }}
                      options={[
                        { value: 'all' as const, label: '全部用户' },
                        { value: 'admin' as const, label: '仅管理员' },
                        { value: 'off' as const, label: '关闭' },
                      ]}
                    />
                  </div>
                ))}
              </div>
            </SettingSectionCard>

            <SettingSectionCard
              id="sec-notif-schedule"
              icon={<Clock />}
              tone="neutral"
              title="通知发送时段"
              subtitle="时段外静默免打扰"
              dirty={dirtyFlags.notifSchedule}
              highlighted={pulseSectionId === 'sec-notif-schedule'}
              actions={
                <Button
                  size="sm"
                  variant={dirtyFlags.notifSchedule ? 'primary' : 'secondary'}
                  disabled={!dirtyFlags.notifSchedule && savingSection !== 'sec-notif-schedule'}
                  loading={savingSection === 'sec-notif-schedule'}
                  onClick={() => void saveNotifScheduleSection()}
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              }
            >
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div>
                  <Label htmlFor="setting-notify-start">允许推送开始时间</Label>
                  <Input
                    id="setting-notify-start"
                    type="time"
                    value={cfg.notify_start_time}
                    onChange={e => setField('notify_start_time', e.target.value)}
                    className="tabular-nums"
                  />
                </div>
                <div>
                  <Label htmlFor="setting-notify-end">允许推送结束时间</Label>
                  <Input
                    id="setting-notify-end"
                    type="time"
                    value={cfg.notify_end_time}
                    onChange={e => setField('notify_end_time', e.target.value)}
                    className="tabular-nums"
                  />
                </div>
              </div>
            </SettingSectionCard>
          </div>
        </div>
      )}

      {/* ==================== Tab 7: 服务 & 自检（通栏上下双卡，内部三列高密度卡片网格） ==================== */}
      {activeTab === 'service' && (
        <div key="settings-tab-service" className="space-y-4 mp-anim-tab-in">
          {/* 定时服务 */}
          <SettingSectionCard
            id="sec-system-scheduler"
            icon={<Clock />}
            tone="accent"
            title="定时服务"
            count={(schedulesQ.data || []).length}
            highlighted={pulseSectionId === 'sec-system-scheduler'}
            actions={
              <Button
                size="sm"
                variant="secondary"
                loading={schedulesQ.isFetching}
                onClick={() => {
                  void schedulesQ.refetch()
                  void scheduleHistoryQ.refetch()
                }}
              >
                <RefreshCw className="h-3.5 w-3.5" /> 刷新
              </Button>
            }
          >
            <div className="space-y-3.5">
              {(schedulesQ.data || []).length === 0 ? (
                <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无运行中的定时作业</div>
              ) : (
                <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-2.5">
                  {(schedulesQ.data || []).map(job => (
                    <div
                      key={job.id}
                      className="mp-well px-3 py-2.5 flex items-center justify-between gap-2.5 min-w-0 hover:bg-[var(--tile-hover-bg)] transition-colors"
                    >
                      <div className="flex items-center gap-2.5 min-w-0 flex-1">
                        <StatusDot
                          status={job.status === 'running' ? 'accent' : 'ok'}
                          pulse={job.status === 'running'}
                        />
                        <div className="min-w-0 flex-1">
                          <div className="text-[13px] font-medium text-[var(--fg-primary)] truncate" title={job.name}>
                            {job.name}
                          </div>
                          <div
                            className="mt-0.5 text-[11px] text-[var(--fg-muted)] tabular-nums truncate"
                            title={job.next_run}
                          >
                            {job.next_run || '—'}
                          </div>
                        </div>
                      </div>
                      <Button
                        size="xs"
                        variant="secondary"
                        className="shrink-0"
                        loading={runningJobId === job.id}
                        onClick={() => runSchedulerMut.mutate({ id: job.id, name: job.name })}
                        title="立即运行"
                      >
                        <Play className="h-3 w-3" /> 运行
                      </Button>
                    </div>
                  ))}
                </div>
              )}

              {(scheduleHistoryQ.data || []).length > 0 && (
                <div className="space-y-2 pt-2 border-t border-[var(--mp-hairline)]">
                  <div className="flex items-center justify-between px-0.5">
                    <span className="text-xs font-medium text-[var(--fg-muted)]">最近执行记录</span>
                    <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                      最近 {(scheduleHistoryQ.data || []).length} 条
                    </span>
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                    {(() => {
                      const jobNameById = new Map<string, string>()
                      for (const job of schedulesQ.data || []) {
                        if (job.id && job.name) jobNameById.set(job.id, job.name)
                      }
                      return (scheduleHistoryQ.data || []).map((row, idx) => {
                      const failed = row.status === 'failed' || row.status === 'error'
                      const mappedName = (row.job_id && jobNameById.get(row.job_id)) || ''
                      const displayJobName =
                        mappedName || (row.job_name && row.job_name !== row.job_id ? row.job_name : '') || row.job_id || '未知任务'
                      return (
                        <div
                          key={`${row.id ?? row.job_id ?? idx}-${idx}`}
                          className={cn(
                            'mp-well px-3 py-2 flex items-center justify-between gap-2.5 text-xs min-w-0',
                            failed && 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]',
                          )}
                        >
                          <div className="flex items-center gap-2 min-w-0 flex-1">
                            <StatusDot status={failed ? 'err' : 'ok'} />
                            <div className="min-w-0 flex-1">
                              <div
                                className="truncate font-medium text-[var(--fg-primary)]"
                                title={row.job_id && displayJobName !== row.job_id ? `${displayJobName} (${row.job_id})` : displayJobName}
                              >
                                {displayJobName}
                              </div>
                              {failed && row.error && (
                                <div className="truncate text-[11px] text-[var(--status-err)]" title={row.error}>
                                  {row.error}
                                </div>
                              )}
                            </div>
                          </div>
                          <div className="flex items-center gap-2 shrink-0 text-[11px] text-[var(--fg-muted)] tabular-nums">
                            {typeof row.duration_ms === 'number' && <span>{row.duration_ms}ms</span>}
                            <span>{row.finished_at || row.started_at || '—'}</span>
                          </div>
                        </div>
                      )
                    })
                    })()}
                  </div>
                </div>
              )}
            </div>
          </SettingSectionCard>

          {/* 系统自检 */}
          <SettingSectionCard
            id="sec-service-health"
            icon={<ShieldCheck />}
            tone="ok"
            title="系统自检"
            subtitle="逐项核验核心模块连通状态"
            count={
              (() => {
                const mods = healthModulesQ.data || []
                const tested = mods.filter(m => {
                  const st = moduleCheckMap[m.id]?.status
                  return st === 'ok' || st === 'error'
                })
                if (tested.length === 0) return mods.length || undefined
                const okNum = tested.filter(m => moduleCheckMap[m.id]?.status === 'ok').length
                return `${okNum} / ${mods.length}`
              })()
            }
            highlighted={pulseSectionId === 'sec-service-health'}
            actions={
              <Button
                size="sm"
                variant="primary"
                loading={checkingAllModules}
                onClick={() => void runAllModuleChecks()}
              >
                <CheckCircle2 className="h-3.5 w-3.5" /> 运行自检
              </Button>
            }
          >
            {(healthModulesQ.data || []).length === 0 ? (
              <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">
                点击右上角「运行自检」开始检测系统连通性
              </div>
            ) : (
              <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-2.5">
                {(healthModulesQ.data || []).map(mod => {
                  const st = moduleCheckMap[mod.id]
                  const status = st?.status || 'idle'
                  return (
                    <div
                      key={mod.id}
                      className={cn(
                        'mp-well px-3 py-2.5 flex items-center justify-between gap-2.5 min-w-0 transition-colors',
                        status === 'error'
                          ? 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]'
                          : 'hover:bg-[var(--tile-hover-bg)]',
                      )}
                    >
                      <div className="flex items-center gap-2.5 min-w-0 flex-1">
                        <span className="shrink-0">
                          {status === 'checking' ? (
                            <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-text)]" />
                          ) : status === 'ok' ? (
                            <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)]" />
                          ) : status === 'error' ? (
                            <AlertCircle className="h-4 w-4 text-[var(--status-err)]" />
                          ) : (
                            <MinusCircle className="h-4 w-4 text-[var(--fg-muted)]" />
                          )}
                        </span>
                        <div className="min-w-0 flex-1">
                          <div className="text-[13px] font-medium text-[var(--fg-primary)] truncate">
                            {mod.name_i18n || mod.name}
                          </div>
                          <div
                            className={cn(
                              'mt-0.5 text-[11px] truncate',
                              status === 'error' ? 'text-[var(--status-err)]' : 'text-[var(--fg-muted)]',
                            )}
                            title={st?.message || (mod.configured ? '待检测' : '未配置')}
                          >
                            {st?.message || (mod.configured ? '待检测' : '未配置')}
                          </div>
                        </div>
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        {typeof st?.latencyMs === 'number' && (
                          <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                            {st.latencyMs}ms
                          </span>
                        )}
                        <Button
                          size="xs"
                          variant="ghost"
                          disabled={status === 'checking' || checkingAllModules}
                          onClick={() => void runSingleModuleCheck(mod)}
                        >
                          检测
                        </Button>
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== 独立实例配置弹窗与工具弹窗（全部按需懒加载） ==================== */}

      {dlModal.open && (
        <Suspense fallback={null}>
          <LazyDownloaderModal
            open={dlModal.open}
            initial={dlModal.item}
            isNew={dlModal.index < 0}
            saving={savingSection === 'dl-modal'}
            onOpenChange={open => setDlModal(prev => ({ ...prev, open }))}
            onSave={handleSaveDownloader}
          />
        </Suspense>
      )}

      {msModal.open && (
        <Suspense fallback={null}>
          <LazyMediaServerModal
            open={msModal.open}
            initial={msModal.item}
            isNew={msModal.index < 0}
            saving={savingSection === 'ms-modal'}
            plexLocalRefresh={Boolean(cfg.plex_local_refresh)}
            onOpenChange={open => setMsModal(prev => ({ ...prev, open }))}
            onSave={handleSaveMediaServer}
            onNavigateSyncDelete={() => {
              setMsModal({ open: false, index: -1, item: null })
              navigate('/cloud?tab=sync-delete')
            }}
          />
        </Suspense>
      )}

      {storageModal.open && (
        <Suspense fallback={null}>
          <LazyStorageModal
            open={storageModal.open}
            initial={storageModal.item}
            isNew={storageModal.index < 0}
            saving={savingSection === 'storage-modal'}
            onOpenChange={open => setStorageModal(prev => ({ ...prev, open }))}
            onSave={handleSaveStorage}
            onCloudAuthorized={() => {
              void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
              void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
              void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
              void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
            }}
          />
        </Suspense>
      )}

      {notifModal.open && (
        <Suspense fallback={null}>
          <LazyNotificationChannelModal
            open={notifModal.open}
            initial={notifModal.item}
            isNew={notifModal.index < 0}
            saving={savingSection === 'notif-modal'}
            onOpenChange={open => setNotifModal(prev => ({ ...prev, open }))}
            onSave={handleSaveNotification}
            onTest={handleTestNotification}
          />
        </Suspense>
      )}

      {filterModal.open && (
        <Suspense fallback={null}>
          <LazyFilterRuleGroupModal
            open={filterModal.open}
            initial={filterModal.item}
            isNew={filterModal.index < 0}
            saving={savingSection === 'filter-modal'}
            customRules={customRules}
            onOpenChange={open => setFilterModal(prev => ({ ...prev, open }))}
            onSave={handleSaveFilterProfile}
          />
        </Suspense>
      )}

      {subCatModal.open && (
        <Suspense fallback={null}>
          <LazySubscribeCategoryRuleModal
            open={subCatModal.open}
            initial={subCatModal.item}
            isNew={subCatModal.index < 0}
            saving={savingSubAutoFill}
            canMoveUp={subCatModal.index > 0}
            canMoveDown={subCatModal.index >= 0 && subCatModal.index < subCategoryRules.length - 1}
            categoryOptionsByType={categoryOptionsByType}
            categoryConfigLoaded={Boolean(categoryConfigQ.data?.loaded)}
            ruleGroupNames={ruleGroupNames}
            sites={sitesQ.data || []}
            downloaders={downloaders.map(d => d.name).filter(Boolean)}
            directoryPresets={downloadDirectoryPresets}
            onOpenChange={open => setSubCatModal(prev => ({ ...prev, open }))}
            onSave={async next => {
              const nextList = [...subCategoryRules]
              if (subCatModal.index >= 0) nextList[subCatModal.index] = next
              else nextList.push(next)
              const ok = await persistSubCategoryRules(
                nextList,
                `已保存分类自动填充规则（${next.categories.join('、') || next.type}）`,
              )
              if (ok) {
                setSubCatModal({ open: false, index: -1, item: null })
              }
            }}
            onDelete={async () => {
              if (subCatModal.index < 0) return
              const nextList = subCategoryRules.filter((_, i) => i !== subCatModal.index)
              const ok = await persistSubCategoryRules(nextList, '已删除分类自动填充规则')
              if (ok) {
                setSubCatModal({ open: false, index: -1, item: null })
              }
            }}
            onMove={async delta => {
              const from = subCatModal.index
              const target = from + delta
              if (from < 0 || target < 0 || target >= subCategoryRules.length) return
              const nextList = [...subCategoryRules]
              const [moved] = nextList.splice(from, 1)
              nextList.splice(target, 0, moved)
              const ok = await persistSubCategoryRules(nextList, '已更新分类规则优先级')
              if (ok) {
                setSubCatModal(prev => ({ ...prev, index: target, item: moved }))
              }
            }}
          />
        </Suspense>
      )}

      {advancedModal.open && (
        <Suspense fallback={null}>
          <LazyAdvancedSettingsModal
            open={advancedModal.open}
            initialTab={advancedModal.tab}
            envData={envQ.data || {}}
            saving={savingSection === 'advanced'}
            onOpenChange={open => setAdvancedModal(prev => ({ ...prev, open }))}
            onSave={handleSaveAdvanced}
          />
        </Suspense>
      )}

      {categoryModalOpen && (
        <Suspense fallback={null}>
          <LazyCategoryYamlModal open={categoryModalOpen} onOpenChange={setCategoryModalOpen} />
        </Suspense>
      )}
      {filterPkModalOpen && (
        <Suspense fallback={null}>
          <LazyFilterPkModal open={filterPkModalOpen} ruleGroups={ruleGroupNames} onOpenChange={setFilterPkModalOpen} />
        </Suspense>
      )}
      {neolexModalOpen && (
        <Suspense fallback={null}>
          <LazyNeoLexSandboxModal open={neolexModalOpen} onOpenChange={setNeolexModalOpen} />
        </Suspense>
      )}

      {ruleShareModal.open && (
        <Suspense fallback={null}>
          <LazyRuleShareModal
            open={ruleShareModal.open}
            mode={ruleShareModal.mode}
            profiles={filterProfiles}
            customRules={customRules}
            saving={savingSection === 'rule-share'}
            onOpenChange={open => setRuleShareModal(prev => ({ ...prev, open }))}
            onImport={async ({ profiles: importedProfiles, customRules: importedCustom }) => {
              const neededKeys: string[] = []
              if (importedProfiles.length > 0) neededKeys.push('StructuredFilterProfiles')
              if (importedCustom.length > 0) neededKeys.push('CustomFilterRules')
              if (!guardSettingWrite(neededKeys)) return
              setSavingSection('rule-share')
              try {
                const tasks: Promise<unknown>[] = []
                let nextProfiles = filterProfiles
                let nextCustom = customRules
                if (importedProfiles.length > 0) {
                  const map = new Map(filterProfiles.map(p => [p.name, p]))
                  for (const p of importedProfiles) map.set(p.name, p)
                  nextProfiles = Array.from(map.values())
                  tasks.push(api.post('system/setting/StructuredFilterProfiles', nextProfiles))
                }
                if (importedCustom.length > 0) {
                  const map = new Map(customRules.map(r => [r.id, r]))
                  for (const r of importedCustom) map.set(r.id, r)
                  nextCustom = Array.from(map.values())
                  tasks.push(api.post('system/setting/CustomFilterRules', nextCustom))
                }
                await Promise.all(tasks)
                setFilterProfiles(nextProfiles)
                setCustomRules(nextCustom)
                setRuleShareModal(prev => ({ ...prev, open: false }))
                toast.success(
                  `已导入 ${importedProfiles.length} 个规则组${importedCustom.length > 0 ? `、${importedCustom.length} 条自定义规则` : ''}`,
                )
                void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
              } catch (err) {
                toast.error(err instanceof Error ? err.message : '导入过滤规则失败')
              } finally {
                setSavingSection(null)
              }
            }}
          />
        </Suspense>
      )}

      {notifTemplateModal.open && (
        <Suspense fallback={null}>
          <LazyNotificationTemplateDialog
            open={notifTemplateModal.open}
            templateType={notifTemplateModal.type}
            fallbackTemplates={notificationTemplates}
            onOpenChange={open => setNotifTemplateModal(prev => ({ ...prev, open }))}
            onSaved={payload => {
              setNotificationTemplates(prev =>
                normalizeNotificationTemplates({
                  ...prev,
                  [payload.templateType]: payload.rawTemplate || payload.plainTemplate,
                }),
              )
              void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
            }}
          />
        </Suspense>
      )}

      <ConfirmDialog
        open={confirmRegenTokenOpen}
        onOpenChange={setConfirmRegenTokenOpen}
        title="重置 API Token？"
        description="重新生成随机令牌后（点击保存生效），使用旧 API Token 的外部脚本、快捷指令或浏览器扩展将立即失效。"
        confirmText="确认重置"
        cancelText="取消"
        tone="danger"
        onConfirm={() => {
          setConfirmRegenTokenOpen(false)
          generateRandomApiToken()
        }}
      />

      <DangerConfirmDialog
        open={Boolean(pendingDelete)}
        onOpenChange={open => {
          if (!open && !deletingConfirm) setPendingDelete(null)
        }}
        title={pendingDelete?.title || '删除该配置'}
        description={pendingDelete?.description}
        impacts={['该配置项将立即从系统生效列表移除且无法撤销']}
        confirmText="删除该配置"
        loading={deletingConfirm}
        onConfirm={executeConfirmedDelete}
      />

      <UnsavedChangesBar
        visible={isDirty}
        count={dirtyCount}
        saving={savingSection === 'all'}
        saveText="全部保存"
        discardText="放弃"
        onSave={handleSaveAllDirty}
        onDiscard={handleDiscardAll}
      />
      {guardDialog}
    </div>
  )
}
