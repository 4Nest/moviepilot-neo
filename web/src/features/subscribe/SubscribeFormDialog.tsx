import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  ClipboardList,
  Copy,
  Film,
  Folder,
  Layers,
  Loader2,
  Plus,
  Search,
  Star,
  Trash2,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  ConfirmDialog,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  NumberInput,
  Popover,
  PopoverContent,
  PopoverTrigger,
  SegmentedControl,
  Select,
  StatusDot,
  Switch,
  Textarea,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { EpisodeGroup, MediaItem, SiteItem, SubscribeItem, SubscribeVersionRule } from '@/lib/api/types'
import { StoragePathPickerDialog } from '@/features/files/StoragePathPickerDialog'
import { buildFilterGroupOptions, extractFilterProfileNames, extractUserNote } from './normalizeSubscribe'
import {
  SUBSCRIBE_EFFECT_OPTIONS,
  SUBSCRIBE_QUALITY_OPTIONS,
  SUBSCRIBE_RESOLUTION_OPTIONS,
  SUBSCRIBE_VARIANT_TYPE_OPTIONS,
  formatSeasonBadge,
} from './subscribeHelpers'

type ExtendedSubscribeItem = SubscribeItem & {
  quality?: string
  resolution?: string
  effect?: string
  search_imdbid?: boolean | number
  skip_library_check?: boolean | number
}

export interface SubscribeFormDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  subscribe?: SubscribeItem | null
  media?: MediaItem
  defaultMediaType?: 'movie' | 'tv'
  /** 默认订阅规则模板配置模式（持久化 DefaultMovieSubscribeConfig / DefaultTvSubscribeConfig） */
  defaultConfigMode?: boolean
  /** 打开时自动切到高级 Tab 并追加一条新版本规则 */
  addVersionOnOpen?: boolean
  /** 从多版本弹窗跳转时高亮定位到指定版本 ID */
  highlightVersionId?: string | null
}

function toSafeString(raw: unknown): string {
  if (typeof raw === 'string') return raw
  if (typeof raw === 'number' && Number.isFinite(raw)) return String(raw)
  return ''
}

function toSafeTrim(raw: unknown): string {
  return toSafeString(raw).trim()
}

function toSafeStringArray(raw: unknown): string[] {
  if (!Array.isArray(raw)) return []
  const out: string[] = []
  const seen = new Set<string>()
  for (const item of raw) {
    const val =
      typeof item === 'string'
        ? item.trim()
        : item && typeof item === 'object' && 'name' in item
          ? toSafeTrim((item as Record<string, unknown>).name)
          : toSafeTrim(item)
    if (val && !seen.has(val)) {
      seen.add(val)
      out.push(val)
    }
  }
  return out
}

function isVarietyText(raw?: string | null): boolean {
  const s = (raw || '').trim().toLowerCase()
  if (!s) return false
  return /(综艺|綜藝|真人秀|脱口秀|脫口秀|晚会|晚會|variety|reality|talk\s*show|\btalk\b)/i.test(s)
}

function isVarietyMediaHint(
  category?: string | null,
  genres?: Array<string | { id?: number; name?: string }> | null,
  genreIds?: number[] | null,
): boolean {
  if (isVarietyText(category)) return true
  if (Array.isArray(genreIds) && genreIds.some(id => id === 10764 || id === 10767)) return true
  if (Array.isArray(genres)) {
    for (const g of genres) {
      if (typeof g === 'string' && isVarietyText(g)) return true
      if (g && typeof g === 'object') {
        if (g.id === 10764 || g.id === 10767) return true
        if (isVarietyText(g.name)) return true
      }
    }
  }
  return false
}

function normalizeVersionRulesList(raw: SubscribeVersionRule[] | undefined): SubscribeVersionRule[] {
  if (!Array.isArray(raw)) return []
  return raw
    .filter(r => r && typeof r === 'object')
    .map((r, idx) => {
      const vid = toSafeTrim(r.version_id) || toSafeTrim(r.id) || `v-${idx + 1}`
      const filterGroups = Array.isArray(r.filter_groups)
        ? toSafeStringArray(r.filter_groups)
        : Array.isArray(r.settings?.filter_groups)
          ? toSafeStringArray(r.settings?.filter_groups)
          : []
      const sites = Array.isArray(r.sites)
        ? r.sites.map(Number).filter(n => Number.isInteger(n) && n > 0)
        : Array.isArray(r.settings?.sites)
          ? r.settings.sites.map(Number).filter(n => Number.isInteger(n) && n > 0)
          : []
      const bestVersion =
        r.best_version !== undefined ? Boolean(r.best_version) : Boolean(r.settings?.best_version)
      const savePath = toSafeString(r.save_path ?? r.settings?.save_path)
      return {
        ...r,
        id: vid,
        version_id: vid,
        name: toSafeTrim(r.name) || `版本 ${idx + 1}`,
        enabled: r.enabled !== false,
        release_group: toSafeString(r.release_group),
        filter_groups: filterGroups,
        sites,
        best_version: bestVersion,
        save_path: savePath || null,
      }
    })
}

function createEmptyVersionRule(existingCount: number): SubscribeVersionRule {
  const num = existingCount + 1
  const vid = `v-${Date.now().toString(36)}-${num}`
  return {
    id: vid,
    version_id: vid,
    name: `版本 ${num}`,
    enabled: true,
    release_group: '',
    filter_groups: [],
    sites: [],
    best_version: false,
    save_path: null,
  }
}

function normalizeMediaTypeValue(raw?: unknown): '电视剧' | '电影' {
  const s = toSafeTrim(raw).toLowerCase()
  if (s === '电影' || s === 'movie' || s === 'film' || s === 'films') return '电影'
  return '电视剧'
}

function resolveInitialTotalEpisode(media?: MediaItem, seasonNum?: number): string {
  if (!media || normalizeMediaTypeValue(media.type) === '电影') return ''
  if (seasonNum && Array.isArray(media.season_info)) {
    const matched = media.season_info.find(s => s.season_number === seasonNum)
    if (matched?.episode_count && matched.episode_count > 0) {
      return String(matched.episode_count)
    }
  }
  if (media.number_of_episodes && media.number_of_episodes > 0) {
    return String(media.number_of_episodes)
  }
  return ''
}

interface ApiWriteResult {
  success?: boolean
  message?: string
}

interface DownloaderClientItem {
  name: string
  type?: string
  default?: boolean
}

interface DirectoryOptionItem {
  value: string
  label: string
  storage?: string
}

const RECENT_SAVE_PATHS_KEY = 'mp-neo-subscribe-recent-save-paths'
const MAX_RECENT_SAVE_PATHS = 8

function loadRecentSavePaths(): string[] {
  try {
    const raw = window.localStorage.getItem(RECENT_SAVE_PATHS_KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const out: string[] = []
    const seen = new Set<string>()
    for (const item of parsed) {
      if (typeof item !== 'string') continue
      const trimmed = item.trim()
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed)
        out.push(trimmed)
      }
      if (out.length >= MAX_RECENT_SAVE_PATHS) break
    }
    return out
  } catch {
    return []
  }
}

function recordRecentSavePath(rawPath: string): string[] {
  const trimmed = rawPath.trim()
  const prev = loadRecentSavePaths()
  if (!trimmed) return prev
  const next = [trimmed, ...prev.filter(p => p !== trimmed)].slice(0, MAX_RECENT_SAVE_PATHS)
  try {
    window.localStorage.setItem(RECENT_SAVE_PATHS_KEY, JSON.stringify(next))
  } catch {
    // 忽略无痕模式或存储配额异常
  }
  return next
}

function removeRecentSavePath(targetPath: string): string[] {
  const next = loadRecentSavePaths().filter(p => p !== targetPath)
  try {
    window.localStorage.setItem(RECENT_SAVE_PATHS_KEY, JSON.stringify(next))
  } catch {
    // 忽略存储异常
  }
  return next
}

function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

function unwrapSettingValue(res: unknown): unknown {
  let payload: unknown = res
  if (payload && typeof payload === 'object' && 'data' in payload) {
    const d = (payload as Record<string, unknown>).data
    payload = d && typeof d === 'object' && 'value' in d ? (d as Record<string, unknown>).value : d
  } else if (payload && typeof payload === 'object' && 'value' in payload) {
    payload = (payload as Record<string, unknown>).value
  }
  if (typeof payload === 'string') {
    try {
      payload = JSON.parse(payload)
    } catch {
      return null
    }
  }
  return payload
}

function extractRssSiteIds(res: unknown): number[] {
  const payload = unwrapSettingValue(res)
  if (!Array.isArray(payload)) return []
  const out: number[] = []
  const seen = new Set<number>()
  for (const item of payload) {
    const num = typeof item === 'number' ? item : Number.parseInt(String(item ?? '').trim(), 10)
    if (Number.isInteger(num) && num > 0 && !seen.has(num)) {
      seen.add(num)
      out.push(num)
    }
  }
  return out
}

function extractDirectoryOptions(res: unknown): DirectoryOptionItem[] {
  const payload = unwrapSettingValue(res)
  if (!Array.isArray(payload)) return []
  const metaByPath = new Map<string, { aliases: string[]; storage: string }>()
  for (const raw of payload) {
    if (!raw || typeof raw !== 'object') continue
    const rec = raw as Record<string, unknown>
    const rawPath = typeof rec.download_path === 'string' ? rec.download_path.trim() : ''
    if (!rawPath) continue
    const rawStorage =
      typeof rec.storage === 'string' && rec.storage.trim() ? rec.storage.trim().toLowerCase() : 'local'
    const entry = metaByPath.get(rawPath) ?? { aliases: [], storage: rawStorage }
    const alias = typeof rec.name === 'string' ? rec.name.trim() : ''
    if (alias && alias !== rawPath && !entry.aliases.includes(alias)) entry.aliases.push(alias)
    metaByPath.set(rawPath, entry)
  }
  return Array.from(metaByPath.entries()).map(([value, { aliases, storage }]) => ({
    value,
    label: aliases.length > 0 ? `${aliases.join(' / ')} (${value})` : value,
    storage,
  }))
}

function appendCustomOption(
  options: Array<{ value: string; label: string }>,
  current: unknown,
): Array<{ value: string; label: string }> {
  const trimmed = toSafeTrim(current)
  if (!trimmed || options.some(o => o.value === trimmed)) return options
  return [...options, { value: trimmed, label: `${trimmed}（自定义）` }]
}

/**
 * 实时校验正则表达式语法（空串视为合法）。
 */
function validateRegexPattern(pattern: string): string | null {
  if (!pattern.trim()) return null
  try {
    new RegExp(pattern)
    return null
  } catch (err) {
    return err instanceof Error ? `正则语法错误：${err.message}` : '正则表达式语法无效'
  }
}

/**
 * 与后端 `evalEpisodeOffsetFormula` 对齐的基础算术表达式格式校验：
 * 支持纯整数偏移（如 -12 / +1 / 12）或线性表达式（如 EP-12 / EP+1 / 2*EP-1 / EP*2+1）。
 */
function validateEpisodeOffset(expr: string): string | null {
  const raw = expr.replace(/\s+/g, '').toUpperCase()
  if (!raw) return null
  if (/^[+-]?\d+$/.test(raw)) return null
  if (/^(?:(\d+)\*)?EP(?:\*(\d+))?(?:([+-])(\d+))?$/.test(raw)) return null
  return '表达式格式无效，支持如 EP-12、EP+1、2*EP-1 或纯数字偏移（如 -12）'
}

function serializeVersionRulesSnapshot(rules: SubscribeVersionRule[]): unknown[] {
  return rules.map(r => ({
    id: r.version_id || r.id || '',
    name: r.name || '',
    enabled: r.enabled !== false,
    release_group: r.release_group || '',
    filter_groups: Array.isArray(r.filter_groups) ? r.filter_groups : [],
    sites: Array.isArray(r.sites) ? r.sites : [],
    best_version: Boolean(r.best_version),
    save_path: r.save_path || '',
  }))
}

interface FilterGroupComboboxProps {
  value: string[]
  onChange: (next: string[]) => void
  allProfileNames: string[]
  ariaLabel: string
  emptyPlaceholder: string
  clearTitle: string
  clearAriaLabel: string
  footerEmptyText: string
  fallbackSelectOptions?: Array<{ value: string; label: string }>
  fallbackPlaceholder?: string
  emptyStateText?: string
  compact?: boolean
}

/**
 * 紧凑可搜索多选过滤规则组 Combobox（支持顺位调序、键盘导航与移动端触控热区），
 * 供主订阅「基本 Tab」与「多版本 Tab」卡片共用。
 */
function FilterGroupCombobox({
  value,
  onChange,
  allProfileNames,
  ariaLabel,
  emptyPlaceholder,
  clearTitle,
  clearAriaLabel,
  footerEmptyText,
  fallbackSelectOptions,
  fallbackPlaceholder = '使用默认内置规则',
  emptyStateText = '暂无可选规则组',
  compact = false,
}: FilterGroupComboboxProps) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [highlightIdx, setHighlightIdx] = useState(0)

  const grouped = useMemo(() => {
    const q = search.trim().toLowerCase()
    const matched = q ? allProfileNames.filter(name => name.toLowerCase().includes(q)) : allProfileNames
    const normal: string[] = []
    const wash: string[] = []
    for (const name of matched) {
      if (name.includes('洗版')) {
        wash.push(name)
      } else {
        normal.push(name)
      }
    }
    return { normal, wash, flat: [...normal, ...wash] }
  }, [allProfileNames, search])

  useEffect(() => {
    setHighlightIdx(0)
  }, [search, open])

  const toggleGroup = (name: string) => {
    onChange(value.includes(name) ? value.filter(n => n !== name) : [...value, name])
  }

  const moveGroup = (idx: number, delta: -1 | 1) => {
    const nextIdx = idx + delta
    if (nextIdx < 0 || nextIdx >= value.length) return
    const next = [...value]
    const [item] = next.splice(idx, 1)
    next.splice(nextIdx, 0, item)
    onChange(next)
  }

  if (allProfileNames.length === 0) {
    if (fallbackSelectOptions) {
      return (
        <Select
          aria-label={ariaLabel}
          value={value[0] || ''}
          onValueChange={v => onChange(v ? [v] : [])}
          placeholder={fallbackPlaceholder}
          options={fallbackSelectOptions}
        />
      )
    }
    return <div className="text-xs text-[var(--fg-muted)] py-1">{emptyStateText}</div>
  }

  return (
    <Popover
      open={open}
      onOpenChange={nextOpen => {
        setOpen(nextOpen)
        if (!nextOpen) setSearch('')
      }}
    >
      <PopoverTrigger asChild>
        <div
          role="combobox"
          aria-expanded={open}
          aria-label={ariaLabel}
          tabIndex={0}
          onKeyDown={e => {
            if (e.key === 'Enter' || e.key === ' ') {
              e.preventDefault()
              setOpen(v => !v)
            } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
              e.preventDefault()
              setOpen(true)
            } else if (e.key === 'Escape' && open) {
              e.preventDefault()
              setOpen(false)
            }
          }}
          className={cn(
            'w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 py-1 border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40 flex items-center justify-between gap-2 cursor-pointer transition-colors',
            compact ? 'min-h-[32px]' : 'min-h-[34px]',
          )}
        >
          <div className="flex flex-wrap items-center gap-1 flex-1 min-w-0">
            {value.length === 0 ? (
              <span className={cn('text-[var(--fg-muted)] truncate', compact ? 'text-xs' : 'text-[13px]')}>
                {emptyPlaceholder}
              </span>
            ) : (
              value.map((name, idx) => (
                <span
                  key={name}
                  className="inline-flex items-center gap-0.5 min-h-[24px] py-0.5 pl-1.5 pr-0.5 rounded-md text-[11px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] max-w-full"
                >
                  <span className="text-[11px] tabular-nums opacity-85 shrink-0">{idx + 1}.</span>
                  <span className="truncate px-0.5">{name}</span>
                  {value.length > 1 && (
                    <>
                      <button
                        type="button"
                        disabled={idx === 0}
                        title="前移优先级"
                        aria-label={`前移 ${name}`}
                        onClick={e => {
                          e.stopPropagation()
                          moveGroup(idx, -1)
                        }}
                        className="mp-touch-target h-5 w-5 rounded hover:bg-black/15 disabled:opacity-30 disabled:cursor-not-allowed inline-flex items-center justify-center cursor-pointer shrink-0"
                      >
                        <ChevronLeft className="h-3 w-3" />
                      </button>
                      <button
                        type="button"
                        disabled={idx === value.length - 1}
                        title="后移优先级"
                        aria-label={`后移 ${name}`}
                        onClick={e => {
                          e.stopPropagation()
                          moveGroup(idx, 1)
                        }}
                        className="mp-touch-target h-5 w-5 rounded hover:bg-black/15 disabled:opacity-30 disabled:cursor-not-allowed inline-flex items-center justify-center cursor-pointer shrink-0"
                      >
                        <ChevronRight className="h-3 w-3" />
                      </button>
                    </>
                  )}
                  <button
                    type="button"
                    aria-label={`移除 ${name}`}
                    onClick={e => {
                      e.stopPropagation()
                      toggleGroup(name)
                    }}
                    className="mp-touch-target h-5 w-5 rounded hover:bg-black/15 inline-flex items-center justify-center cursor-pointer shrink-0"
                  >
                    <X className="h-3 w-3" />
                  </button>
                </span>
              ))
            )}
          </div>
          <div className="flex items-center gap-1 shrink-0">
            {value.length > 0 && (
              <button
                type="button"
                title={clearTitle}
                aria-label={clearAriaLabel}
                onClick={e => {
                  e.stopPropagation()
                  onChange([])
                }}
                className="mp-touch-target h-5 w-5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            )}
            <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
          </div>
        </div>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        className="w-[var(--radix-popover-trigger-width)] min-w-[280px] p-2 space-y-2"
      >
        <div className="relative">
          <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
          <Input
            value={search}
            onChange={e => setSearch(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'ArrowDown') {
                e.preventDefault()
                if (grouped.flat.length > 0) {
                  setHighlightIdx(prev => (prev + 1) % grouped.flat.length)
                }
              } else if (e.key === 'ArrowUp') {
                e.preventDefault()
                if (grouped.flat.length > 0) {
                  setHighlightIdx(prev => (prev - 1 + grouped.flat.length) % grouped.flat.length)
                }
              } else if (e.key === 'Enter') {
                e.preventDefault()
                const target = grouped.flat[highlightIdx]
                if (target) toggleGroup(target)
              } else if (e.key === 'Escape') {
                e.preventDefault()
                setOpen(false)
              }
            }}
            placeholder="搜索规则组名称..."
            className="pl-8 h-8 text-xs"
          />
        </div>
        <div className="max-h-56 overflow-y-auto space-y-0.5 pr-0.5">
          {grouped.flat.length === 0 ? (
            <div className="py-4 text-center text-xs text-[var(--fg-muted)]">
              {search.trim() ? '无匹配规则组' : '暂无可选规则组'}
            </div>
          ) : (
            <>
              {grouped.normal.length > 0 && (
                <>
                  <div className="px-2 py-1 text-[11px] font-medium text-[var(--fg-muted)]">
                    常规规则组（{grouped.normal.length}）
                  </div>
                  {grouped.normal.map((name, idx) => {
                    const orderIdx = value.indexOf(name)
                    const active = orderIdx >= 0
                    const highlighted = idx === highlightIdx
                    return (
                      <button
                        key={name}
                        type="button"
                        aria-pressed={active}
                        onMouseEnter={() => setHighlightIdx(idx)}
                        onClick={() => toggleGroup(name)}
                        className={cn(
                          'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                          active
                            ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          highlighted && 'ring-1 ring-[var(--accent-primary)]/45',
                        )}
                      >
                        <span className="inline-flex items-center gap-2 min-w-0">
                          <span
                            className={cn(
                              'h-4 w-4 rounded-[4px] border inline-flex items-center justify-center shrink-0',
                              active
                                ? 'bg-[var(--accent-primary)] border-transparent text-white'
                                : 'border-[var(--border-strong)] bg-[var(--field-bg)]',
                            )}
                          >
                            {active && <Check className="h-3 w-3 stroke-[2.5]" />}
                          </span>
                          <span className="truncate">{name}</span>
                        </span>
                        {active && (
                          <span className="text-[11px] px-1.5 py-0.5 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-text)] font-semibold tabular-nums shrink-0">
                            #{orderIdx + 1}
                          </span>
                        )}
                      </button>
                    )
                  })}
                </>
              )}

              {grouped.wash.length > 0 && (
                <>
                  <div className="px-2 pt-1.5 pb-1 text-[11px] font-medium text-[var(--fg-muted)]">
                    洗版规则组（{grouped.wash.length}）
                  </div>
                  {grouped.wash.map((name, idx) => {
                    const flatIdx = grouped.normal.length + idx
                    const orderIdx = value.indexOf(name)
                    const active = orderIdx >= 0
                    const highlighted = flatIdx === highlightIdx
                    return (
                      <button
                        key={name}
                        type="button"
                        aria-pressed={active}
                        onMouseEnter={() => setHighlightIdx(flatIdx)}
                        onClick={() => toggleGroup(name)}
                        className={cn(
                          'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                          active
                            ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          highlighted && 'ring-1 ring-[var(--accent-primary)]/45',
                        )}
                      >
                        <span className="inline-flex items-center gap-2 min-w-0">
                          <span
                            className={cn(
                              'h-4 w-4 rounded-[4px] border inline-flex items-center justify-center shrink-0',
                              active
                                ? 'bg-[var(--accent-primary)] border-transparent text-white'
                                : 'border-[var(--border-strong)] bg-[var(--field-bg)]',
                            )}
                          >
                            {active && <Check className="h-3 w-3 stroke-[2.5]" />}
                          </span>
                          <span className="truncate">{name}</span>
                        </span>
                        {active && (
                          <span className="text-[11px] px-1.5 py-0.5 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-text)] font-semibold tabular-nums shrink-0">
                            #{orderIdx + 1}
                          </span>
                        )}
                      </button>
                    )
                  })}
                </>
              )}
            </>
          )}
        </div>
        <div className="pt-1.5 border-t border-[var(--border-subtle)] flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
          <span>{value.length > 0 ? `已选 ${value.length} 个规则组` : footerEmptyText}</span>
          <div className="flex items-center gap-1.5">
            {value.length > 0 && (
              <button
                type="button"
                onClick={() => onChange([])}
                className="px-2 py-0.5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] cursor-pointer"
              >
                清空
              </button>
            )}
            <button
              type="button"
              onClick={() => setOpen(false)}
              className="px-2 py-0.5 rounded bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium cursor-pointer"
            >
              完成
            </button>
          </div>
        </div>
      </PopoverContent>
    </Popover>
  )
}

/**
 * 订阅新建 / 编辑 / 默认规则模板三分组弹窗：
 * - 宽 736px，顶部 `SegmentedControl` 切换「基本 / 高级 / 多版本（默认规则模板模式下为双分组）」；
 * - 基本 Tab 一步配齐片名/季集、L1-L3 过滤规则组、画质/分辨率/特效、订阅站点、目标存储+下载器+保存路径、渐进式洗版策略与备注；
 * - 高级 Tab 承接正则/集数偏移实时校验、剧集组、自定义识别词、综艺变体与低频运维开关；
 * - 多版本 Tab 采用单一无边框 `mp-well` 分区、紧凑可搜索规则组 Combobox 与确认防误删；
 * - 支持脏态离开防丢确认、移动端安全区、完整无障碍键盘交互与 `.mp-privacy` 脱敏。
 */
export function SubscribeFormDialog({
  open,
  onOpenChange,
  subscribe,
  media,
  defaultMediaType,
  defaultConfigMode = false,
  addVersionOnOpen = false,
  highlightVersionId = null,
}: SubscribeFormDialogProps) {
  const queryClient = useQueryClient()
  const formId = useId()
  const extSub = subscribe as ExtendedSubscribeItem | null | undefined
  const isEdit = !defaultConfigMode && Boolean(subscribe?.id)
  const isStandaloneCreate = !defaultConfigMode && !subscribe && !media

  const [activeTab, setActiveTab] = useState<'basic' | 'advanced' | 'versions'>('basic')
  const [defaultConfigType, setDefaultConfigType] = useState<'电影' | '电视剧'>(
    defaultMediaType === 'movie' ? '电影' : '电视剧',
  )
  const [deleteConfirmOpen, setDeleteConfirmOpen] = useState(false)
  const [discardConfirmOpen, setDiscardConfirmOpen] = useState(false)
  const [pendingRemoveVersionIndex, setPendingRemoveVersionIndex] = useState<number | null>(null)
  const [initialSnapshot, setInitialSnapshot] = useState<string | null>(null)
  const [nameTouched, setNameTouched] = useState(false)
  const [submitAttempted, setSubmitAttempted] = useState(false)

  // 独立新建模式：搜索影视与基础元数据
  const [searchInput, setSearchInput] = useState('')
  const [debouncedSearch, setDebouncedSearch] = useState('')
  const [searchResultsOpen, setSearchResultsOpen] = useState(false)
  const [pickedMedia, setPickedMedia] = useState<MediaItem | null>(null)
  const [manualName, setManualName] = useState('')
  const [manualType, setManualType] = useState<'电视剧' | '电影'>(defaultMediaType === 'movie' ? '电影' : '电视剧')
  const [manualYear, setManualYear] = useState('')
  const manualNameInputRef = useRef<HTMLInputElement | null>(null)

  // 基本 Tab 字段
  const [keyword, setKeyword] = useState('')
  const [season, setSeason] = useState('1')
  const [totalEpisode, setTotalEpisode] = useState('')
  const [startEpisode, setStartEpisode] = useState('')
  const [quality, setQuality] = useState('')
  const [resolution, setResolution] = useState('')
  const [effect, setEffect] = useState('')
  const [selectedSites, setSelectedSites] = useState<number[]>([])
  const [sitesPopoverOpen, setSitesPopoverOpen] = useState(false)
  const [siteSearch, setSiteSearch] = useState('')
  const [siteHighlightIdx, setSiteHighlightIdx] = useState(0)
  const [showOtherSites, setShowOtherSites] = useState(false)
  const [episodeGroupTipExpanded, setEpisodeGroupTipExpanded] = useState(true)
  const [dirPopoverOpen, setDirPopoverOpen] = useState(false)
  const [pathPickerOpen, setPathPickerOpen] = useState(false)
  const [versionPathPickerIndex, setVersionPathPickerIndex] = useState<number | null>(null)
  const [recentSavePaths, setRecentSavePaths] = useState<string[]>(() => loadRecentSavePaths())
  const savePathInputRef = useRef<HTMLInputElement | null>(null)
  const [downloader, setDownloader] = useState('')
  const [targetStorage, setTargetStorage] = useState('')
  const [savePath, setSavePath] = useState('')
  const [note, setNote] = useState('')
  const [bestVersion, setBestVersion] = useState(false)
  const [bestVersionFull, setBestVersionFull] = useState(false)
  const [holdForBestVersion, setHoldForBestVersion] = useState(false)
  const [searchImdbId, setSearchImdbId] = useState(false)
  const [skipLibraryCheck, setSkipLibraryCheck] = useState(false)

  // 规则组 / 高级 / 多版本字段
  const [filterGroups, setFilterGroups] = useState<string[]>([])
  const [releaseGroup, setReleaseGroup] = useState('')
  const [includeRegex, setIncludeRegex] = useState('')
  const [excludeRegex, setExcludeRegex] = useState('')
  const [episodeGroup, setEpisodeGroup] = useState('')
  const [episodeOffset, setEpisodeOffset] = useState('')
  const [includeVariants, setIncludeVariants] = useState(false)
  const [variantTypes, setVariantTypes] = useState<string[]>(['Plus', 'Pure', 'Special'])
  const [customWords, setCustomWords] = useState('')
  const [versionRules, setVersionRules] = useState<SubscribeVersionRule[]>([])
  const [hadInitialVersions, setHadInitialVersions] = useState(false)

  const buildSnapshot = (vals: {
    defaultConfigMode: boolean
    defaultConfigType: '电影' | '电视剧'
    manualName: string
    manualType: '电视剧' | '电影'
    manualYear: string
    pickedTmdbId: number | string | null
    keyword: string
    season: string
    totalEpisode: string
    startEpisode: string
    quality: string
    resolution: string
    effect: string
    selectedSites: number[]
    downloader: string
    targetStorage: string
    savePath: string
    note: string
    bestVersion: boolean
    bestVersionFull: boolean
    holdForBestVersion: boolean
    searchImdbId: boolean
    skipLibraryCheck: boolean
    filterGroups: string[]
    releaseGroup: string
    includeRegex: string
    excludeRegex: string
    episodeGroup: string
    episodeOffset: string
    includeVariants: boolean
    variantTypes: string[]
    customWords: string
    versionRules: SubscribeVersionRule[]
  }) => {
    if (vals.defaultConfigMode) {
      return JSON.stringify({
        defaultConfigType: vals.defaultConfigType,
        quality: vals.quality,
        resolution: vals.resolution,
        effect: vals.effect,
        selectedSites: vals.selectedSites,
        downloader: vals.downloader,
        targetStorage: vals.targetStorage,
        savePath: vals.savePath,
        bestVersion: vals.bestVersion,
        bestVersionFull: vals.bestVersionFull,
        holdForBestVersion: vals.holdForBestVersion,
        searchImdbId: vals.searchImdbId,
        skipLibraryCheck: vals.skipLibraryCheck,
        filterGroups: vals.filterGroups,
        releaseGroup: vals.releaseGroup,
        includeRegex: vals.includeRegex,
        excludeRegex: vals.excludeRegex,
        includeVariants: vals.includeVariants,
        variantTypes: vals.variantTypes,
        customWords: vals.customWords,
      })
    }
    return JSON.stringify({
      manualName: vals.manualName,
      manualType: vals.manualType,
      manualYear: vals.manualYear,
      pickedTmdbId: vals.pickedTmdbId,
      keyword: vals.keyword,
      season: vals.season,
      totalEpisode: vals.totalEpisode,
      startEpisode: vals.startEpisode,
      quality: vals.quality,
      resolution: vals.resolution,
      effect: vals.effect,
      selectedSites: vals.selectedSites,
      downloader: vals.downloader,
      targetStorage: vals.targetStorage,
      savePath: vals.savePath,
      note: vals.note,
      bestVersion: vals.bestVersion,
      bestVersionFull: vals.bestVersionFull,
      holdForBestVersion: vals.holdForBestVersion,
      searchImdbId: vals.searchImdbId,
      skipLibraryCheck: vals.skipLibraryCheck,
      filterGroups: vals.filterGroups,
      releaseGroup: vals.releaseGroup,
      includeRegex: vals.includeRegex,
      excludeRegex: vals.excludeRegex,
      episodeGroup: vals.episodeGroup,
      episodeOffset: vals.episodeOffset,
      includeVariants: vals.includeVariants,
      variantTypes: vals.variantTypes,
      customWords: vals.customWords,
      versionRules: serializeVersionRulesSnapshot(vals.versionRules),
    })
  }

  const defaultConfigKey =
    defaultConfigType === '电影' ? 'DefaultMovieSubscribeConfig' : 'DefaultTvSubscribeConfig'

  const defaultConfigQuery = useQuery({
    queryKey: ['system', 'setting', defaultConfigKey],
    queryFn: async () => {
      try {
        const res = await api.get(`system/setting/${defaultConfigKey}`)
        const val = unwrapSettingValue(res)
        return val && typeof val === 'object' && !Array.isArray(val)
          ? (val as Record<string, unknown>)
          : {}
      } catch {
        return {}
      }
    },
    enabled: open && defaultConfigMode,
    staleTime: 0,
  })

  useEffect(() => {
    if (!open || !defaultConfigMode) return
    setDefaultConfigType(defaultMediaType === 'movie' ? '电影' : '电视剧')
  }, [open, defaultConfigMode, defaultMediaType])

  // 默认规则模板数据水合
  useEffect(() => {
    if (!open || !defaultConfigMode || !defaultConfigQuery.data) return
    const cfg = defaultConfigQuery.data
    const initQuality = typeof cfg.quality === 'string' ? cfg.quality : ''
    const initResolution = typeof cfg.resolution === 'string' ? cfg.resolution : ''
    const initEffect = typeof cfg.effect === 'string' ? cfg.effect : ''
    const initSites = Array.isArray(cfg.sites)
      ? cfg.sites.map(n => Number(n)).filter(n => Number.isInteger(n) && n > 0)
      : []
    const initDownloader = typeof cfg.downloader === 'string' ? cfg.downloader : ''
    const initTargetStorage = typeof cfg.target_storage === 'string' ? cfg.target_storage : ''
    const initSavePath = typeof cfg.save_path === 'string' ? cfg.save_path : ''
    const initBestVersion = Boolean(cfg.best_version)
    const initBestVersionFull = Boolean(cfg.best_version_full)
    const initHoldForBestVersion = Boolean(cfg.hold_for_best_version)
    const initSearchImdbId = Boolean(cfg.search_imdbid)
    const initSkipLibraryCheck = Boolean(cfg.skip_library_check)
    const initFilterGroups = Array.isArray(cfg.filter_groups) ? cfg.filter_groups.map(String).filter(Boolean) : []
    const initReleaseGroup = typeof cfg.release_group === 'string' ? cfg.release_group : ''
    const initIncludeRegex = typeof cfg.include === 'string' ? cfg.include : ''
    const initExcludeRegex = typeof cfg.exclude === 'string' ? cfg.exclude : ''
    const initIncludeVariants = Boolean(cfg.include_variants)
    const initVariantTypes =
      Array.isArray(cfg.include_variant_types) && cfg.include_variant_types.length > 0
        ? cfg.include_variant_types.map(String)
        : ['Plus', 'Pure', 'Special']
    const initCustomWords = typeof cfg.custom_words === 'string' ? cfg.custom_words : ''

    setQuality(initQuality)
    setResolution(initResolution)
    setEffect(initEffect)
    setSelectedSites(initSites)
    setDownloader(initDownloader)
    setTargetStorage(initTargetStorage)
    setSavePath(initSavePath)
    setBestVersion(initBestVersion)
    setBestVersionFull(initBestVersionFull)
    setHoldForBestVersion(initHoldForBestVersion)
    setSearchImdbId(initSearchImdbId)
    setSkipLibraryCheck(initSkipLibraryCheck)
    setFilterGroups(initFilterGroups)
    setReleaseGroup(initReleaseGroup)
    setIncludeRegex(initIncludeRegex)
    setExcludeRegex(initExcludeRegex)
    setIncludeVariants(initIncludeVariants)
    setVariantTypes(initVariantTypes)
    setCustomWords(initCustomWords)
    setInitialSnapshot(
      buildSnapshot({
        defaultConfigMode: true,
        defaultConfigType,
        manualName: '',
        manualType: defaultConfigType,
        manualYear: '',
        pickedTmdbId: null,
        keyword: '',
        season: '1',
        totalEpisode: '',
        startEpisode: '',
        quality: initQuality,
        resolution: initResolution,
        effect: initEffect,
        selectedSites: initSites,
        downloader: initDownloader,
        targetStorage: initTargetStorage,
        savePath: initSavePath,
        note: '',
        bestVersion: initBestVersion,
        bestVersionFull: initBestVersionFull,
        holdForBestVersion: initHoldForBestVersion,
        searchImdbId: initSearchImdbId,
        skipLibraryCheck: initSkipLibraryCheck,
        filterGroups: initFilterGroups,
        releaseGroup: initReleaseGroup,
        includeRegex: initIncludeRegex,
        excludeRegex: initExcludeRegex,
        episodeGroup: '',
        episodeOffset: '',
        includeVariants: initIncludeVariants,
        variantTypes: initVariantTypes,
        customWords: initCustomWords,
        versionRules: [],
      }),
    )
  }, [open, defaultConfigMode, defaultConfigType, defaultConfigQuery.data])

  useEffect(() => {
    if (!open) {
      setDiscardConfirmOpen(false)
      setPendingRemoveVersionIndex(null)
      return
    }
    setActiveTab(!defaultConfigMode && (addVersionOnOpen || highlightVersionId) ? 'versions' : 'basic')
    setSearchInput('')
    setDebouncedSearch('')
    setSearchResultsOpen(false)
    setPickedMedia(null)
    setSitesPopoverOpen(false)
    setSiteSearch('')
    setSiteHighlightIdx(0)
    setShowOtherSites(false)
    setEpisodeGroupTipExpanded(true)
    setDirPopoverOpen(false)
    setPathPickerOpen(false)
    setVersionPathPickerIndex(null)
    setRecentSavePaths(loadRecentSavePaths())
    setDeleteConfirmOpen(false)
    setDiscardConfirmOpen(false)
    setPendingRemoveVersionIndex(null)
    setNameTouched(false)
    setSubmitAttempted(false)

    if (defaultConfigMode) {
      setInitialSnapshot(null)
      return
    }

    if (extSub) {
      const mType = normalizeMediaTypeValue(extSub.type)
      const initName = toSafeString(extSub.name)
      const initYear = toSafeString(extSub.year)
      const initKeyword = toSafeString(extSub.keyword)
      const initSeason = extSub.season !== undefined && extSub.season !== null ? String(extSub.season) : '1'
      const initTotalEp = extSub.total_episode && extSub.total_episode > 0 ? String(extSub.total_episode) : ''
      const initStartEp = extSub.start_episode && extSub.start_episode > 0 ? String(extSub.start_episode) : ''
      const initQuality = toSafeString(extSub.quality)
      const initResolution = toSafeString(extSub.resolution)
      const initEffect = toSafeString(extSub.effect)
      const initSites = Array.isArray(extSub.sites)
        ? extSub.sites.map(Number).filter(n => Number.isInteger(n) && n > 0)
        : []
      const initDownloader = toSafeString(extSub.downloader)
      const initTargetStorage = toSafeString(extSub.target_storage)
      const initSavePath = toSafeString(extSub.save_path)
      const initNote = extractUserNote(extSub)
      const initBestVersion = Boolean(extSub.best_version)
      const initBestVersionFull = Boolean(extSub.best_version_full)
      const initHoldForBestVersion = Boolean(extSub.hold_for_best_version)
      const initSearchImdbId = Boolean(extSub.search_imdbid)
      const initSkipLibraryCheck = Boolean(extSub.skip_library_check)
      const initFilterGroups = toSafeStringArray(extSub.filter_groups)
      const initReleaseGroup = toSafeString(extSub.release_group)
      const initIncludeRegex = toSafeString(extSub.include)
      const initExcludeRegex = toSafeString(extSub.exclude)
      const initEpisodeGroup = toSafeString(extSub.episode_group)
      const initEpisodeOffset = toSafeString(extSub.episode_offset)
      const initIncludeVariants = Boolean(extSub.include_variants)
      const initVariantTypes =
        Array.isArray(extSub.include_variant_types) && extSub.include_variant_types.length > 0
          ? toSafeStringArray(extSub.include_variant_types)
          : ['Plus', 'Pure', 'Special']
      const initCustomWords = Array.isArray(extSub.custom_words)
        ? toSafeStringArray(extSub.custom_words).join('\n')
        : toSafeString(extSub.custom_words)
      const normalizedVersions = normalizeVersionRulesList(extSub.version_rules)
      const nextVersions = addVersionOnOpen
        ? [...normalizedVersions, createEmptyVersionRule(normalizedVersions.length)]
        : normalizedVersions

      setManualName(initName)
      setManualType(mType)
      setManualYear(initYear)
      setKeyword(initKeyword)
      setSeason(initSeason)
      setTotalEpisode(initTotalEp)
      setStartEpisode(initStartEp)
      setQuality(initQuality)
      setResolution(initResolution)
      setEffect(initEffect)
      setSelectedSites(initSites)
      setDownloader(initDownloader)
      setTargetStorage(initTargetStorage)
      setSavePath(initSavePath)
      setNote(initNote)
      setBestVersion(initBestVersion)
      setBestVersionFull(initBestVersionFull)
      setHoldForBestVersion(initHoldForBestVersion)
      setSearchImdbId(initSearchImdbId)
      setSkipLibraryCheck(initSkipLibraryCheck)
      setFilterGroups(initFilterGroups)
      setReleaseGroup(initReleaseGroup)
      setIncludeRegex(initIncludeRegex)
      setExcludeRegex(initExcludeRegex)
      setEpisodeGroup(initEpisodeGroup)
      setEpisodeOffset(initEpisodeOffset)
      setIncludeVariants(initIncludeVariants)
      setVariantTypes(initVariantTypes)
      setCustomWords(initCustomWords)
      setHadInitialVersions(normalizedVersions.length > 0)
      setVersionRules(nextVersions)
      setInitialSnapshot(
        buildSnapshot({
          defaultConfigMode: false,
          defaultConfigType,
          manualName: initName,
          manualType: mType,
          manualYear: initYear,
          pickedTmdbId: null,
          keyword: initKeyword,
          season: initSeason,
          totalEpisode: initTotalEp,
          startEpisode: initStartEp,
          quality: initQuality,
          resolution: initResolution,
          effect: initEffect,
          selectedSites: initSites,
          downloader: initDownloader,
          targetStorage: initTargetStorage,
          savePath: initSavePath,
          note: initNote,
          bestVersion: initBestVersion,
          bestVersionFull: initBestVersionFull,
          holdForBestVersion: initHoldForBestVersion,
          searchImdbId: initSearchImdbId,
          skipLibraryCheck: initSkipLibraryCheck,
          filterGroups: initFilterGroups,
          releaseGroup: initReleaseGroup,
          includeRegex: initIncludeRegex,
          excludeRegex: initExcludeRegex,
          episodeGroup: initEpisodeGroup,
          episodeOffset: initEpisodeOffset,
          includeVariants: initIncludeVariants,
          variantTypes: initVariantTypes,
          customWords: initCustomWords,
          versionRules: nextVersions,
        }),
      )
    } else if (media) {
      const mType = normalizeMediaTypeValue(media.type)
      const initSeasonNum = media.season !== undefined && media.season > 0 ? media.season : 1
      const initName = media.title || ''
      const initYear = media.year || ''
      const initSeason = String(initSeasonNum)
      const initTotalEp = resolveInitialTotalEpisode(media, initSeasonNum)
      const initBestVersion = mType === '电影'
      const initEpisodeGroup = media.episode_group || ''
      const initVariantTypes = ['Plus', 'Pure', 'Special']

      setManualName(initName)
      setManualType(mType)
      setManualYear(initYear)
      setKeyword('')
      setSeason(initSeason)
      setTotalEpisode(initTotalEp)
      setStartEpisode('')
      setQuality('')
      setResolution('')
      setEffect('')
      setSelectedSites([])
      setDownloader('')
      setTargetStorage('')
      setSavePath('')
      setNote('')
      setBestVersion(initBestVersion)
      setBestVersionFull(false)
      setHoldForBestVersion(false)
      setSearchImdbId(false)
      setSkipLibraryCheck(false)
      setFilterGroups([])
      setReleaseGroup('')
      setIncludeRegex('')
      setExcludeRegex('')
      setEpisodeGroup(initEpisodeGroup)
      setEpisodeOffset('')
      setIncludeVariants(false)
      setVariantTypes(initVariantTypes)
      setCustomWords('')
      setHadInitialVersions(false)
      setVersionRules([])
      setInitialSnapshot(
        buildSnapshot({
          defaultConfigMode: false,
          defaultConfigType,
          manualName: initName,
          manualType: mType,
          manualYear: initYear,
          pickedTmdbId: null,
          keyword: '',
          season: initSeason,
          totalEpisode: initTotalEp,
          startEpisode: '',
          quality: '',
          resolution: '',
          effect: '',
          selectedSites: [],
          downloader: '',
          targetStorage: '',
          savePath: '',
          note: '',
          bestVersion: initBestVersion,
          bestVersionFull: false,
          holdForBestVersion: false,
          searchImdbId: false,
          skipLibraryCheck: false,
          filterGroups: [],
          releaseGroup: '',
          includeRegex: '',
          excludeRegex: '',
          episodeGroup: initEpisodeGroup,
          episodeOffset: '',
          includeVariants: false,
          variantTypes: initVariantTypes,
          customWords: '',
          versionRules: [],
        }),
      )
    } else {
      const initType: '电视剧' | '电影' = defaultMediaType === 'movie' ? '电影' : '电视剧'
      const initBestVersion = initType === '电影'
      const initVariantTypes = ['Plus', 'Pure', 'Special']

      setManualName('')
      setManualType(initType)
      setManualYear('')
      setKeyword('')
      setSeason('1')
      setTotalEpisode('')
      setStartEpisode('')
      setQuality('')
      setResolution('')
      setEffect('')
      setSelectedSites([])
      setDownloader('')
      setTargetStorage('')
      setSavePath('')
      setNote('')
      setBestVersion(initBestVersion)
      setBestVersionFull(false)
      setHoldForBestVersion(false)
      setSearchImdbId(false)
      setSkipLibraryCheck(false)
      setFilterGroups([])
      setReleaseGroup('')
      setIncludeRegex('')
      setExcludeRegex('')
      setEpisodeGroup('')
      setEpisodeOffset('')
      setIncludeVariants(false)
      setVariantTypes(initVariantTypes)
      setCustomWords('')
      setHadInitialVersions(false)
      setVersionRules([])
      setInitialSnapshot(
        buildSnapshot({
          defaultConfigMode: false,
          defaultConfigType,
          manualName: '',
          manualType: initType,
          manualYear: '',
          pickedTmdbId: null,
          keyword: '',
          season: '1',
          totalEpisode: '',
          startEpisode: '',
          quality: '',
          resolution: '',
          effect: '',
          selectedSites: [],
          downloader: '',
          targetStorage: '',
          savePath: '',
          note: '',
          bestVersion: initBestVersion,
          bestVersionFull: false,
          holdForBestVersion: false,
          searchImdbId: false,
          skipLibraryCheck: false,
          filterGroups: [],
          releaseGroup: '',
          includeRegex: '',
          excludeRegex: '',
          episodeGroup: '',
          episodeOffset: '',
          includeVariants: false,
          variantTypes: initVariantTypes,
          customWords: '',
          versionRules: [],
        }),
      )
    }
  }, [open, extSub, media, defaultMediaType, defaultConfigMode, addVersionOnOpen, highlightVersionId])

  // 搜索输入防抖
  useEffect(() => {
    if (!isStandaloneCreate) return
    const trimmed = searchInput.trim()
    if (!trimmed) {
      setDebouncedSearch('')
      return
    }
    const timer = window.setTimeout(() => {
      setDebouncedSearch(trimmed)
    }, 300)
    return () => window.clearTimeout(timer)
  }, [searchInput, isStandaloneCreate])

  // 动态加载已配置 L1-L3 过滤规则组（使用 names 后缀隔离缓存，避免与搜索页对象数组结构冲突）
  const profilesQuery = useQuery({
    queryKey: ['system', 'setting', 'StructuredFilterProfiles', 'names'],
    queryFn: async () => {
      const res = await api.get('system/setting/StructuredFilterProfiles')
      return extractFilterProfileNames(res)
    },
    enabled: open,
    staleTime: 60_000,
  })

  // 动态加载站点列表供订阅站点紧凑多选下拉使用
  const sitesQuery = useQuery({
    queryKey: ['site', 'list', 'subscribe-form'],
    queryFn: async () => {
      try {
        const res = await api.get<SiteItem[] | { data?: SiteItem[] }>('site/')
        const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
        return list.filter(s => s && typeof s.id === 'number' && s.id > 0)
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  // 动态加载全局订阅站点配置（RssSites）
  const rssSitesQuery = useQuery({
    queryKey: ['system', 'setting', 'RssSites'],
    queryFn: async () => {
      try {
        const res = await api.get('system/setting/RssSites')
        return extractRssSiteIds(res)
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  // 动态加载可用下载器列表
  const downloadersQuery = useQuery({
    queryKey: ['download', 'clients', 'subscribe-form'],
    queryFn: async () => {
      try {
        const res = await api.get<DownloaderClientItem[] | { data?: DownloaderClientItem[] }>('download/clients')
        const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
        return list.filter(c => c && typeof c.name === 'string' && c.name.trim())
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  // 动态加载系统目录配置作为保存路径快捷候选（使用 options 后缀隔离缓存，避免与原始响应冲突）
  const directoriesQuery = useQuery({
    queryKey: ['system', 'setting', 'Directories', 'options'],
    queryFn: async () => {
      try {
        const res = await api.get('system/setting/Directories')
        return extractDirectoryOptions(res)
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  // 独立新建模式：TMDB / 多源影视搜索
  const mediaSearchQuery = useQuery({
    queryKey: ['media', 'search', debouncedSearch],
    queryFn: async () => {
      const res = await api.get<MediaItem[] | { data?: MediaItem[] }>('media/search', {
        title: debouncedSearch,
      })
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: open && isStandaloneCreate && debouncedSearch.length > 0,
    staleTime: 30_000,
  })

  const activeMedia = media || pickedMedia || undefined
  const mediaType: '电视剧' | '电影' = defaultConfigMode
    ? defaultConfigType
    : subscribe
      ? normalizeMediaTypeValue(subscribe.type)
      : media
        ? normalizeMediaTypeValue(media.type)
        : manualType
  const effectiveTitle = toSafeString(subscribe ? subscribe.name : media ? media.title : manualName)
  const effectiveYear = toSafeString(subscribe ? subscribe.year : media ? media.year : manualYear)

  const syncVersionRules = (next: SubscribeVersionRule[]) => {
    setVersionRules(next)
  }

  const updateVersionRule = (index: number, patch: Partial<SubscribeVersionRule>) => {
    syncVersionRules(versionRules.map((item, idx) => (idx === index ? { ...item, ...patch } : item)))
  }

  const addVersionRuleCard = () => {
    syncVersionRules([...versionRules, createEmptyVersionRule(versionRules.length)])
  }

  const duplicateVersionRuleCard = (index: number) => {
    const src = versionRules[index]
    if (!src) return
    const base = createEmptyVersionRule(versionRules.length)
    const cloned: SubscribeVersionRule = {
      ...src,
      id: base.id,
      version_id: base.version_id,
      name: `${(src.name || `版本 ${index + 1}`).trim()} 副本`,
      filter_groups: Array.isArray(src.filter_groups) ? [...src.filter_groups] : [],
      sites: Array.isArray(src.sites) ? [...src.sites] : [],
    }
    const next = [...versionRules]
    next.splice(index + 1, 0, cloned)
    syncVersionRules(next)
  }

  const removeVersionRuleCard = (index: number) => {
    syncVersionRules(versionRules.filter((_, idx) => idx !== index))
  }

  // 自动探测番剧多剧集组
  const probeTmdbId = activeMedia?.tmdb_id || subscribe?.tmdbid
  const presetEpisodeGroups = useMemo(() => {
    if (subscribe?.episode_groups_hint && subscribe.episode_groups_hint.length > 0) {
      return subscribe.episode_groups_hint
    }
    if (activeMedia?.episode_groups && activeMedia.episode_groups.length > 0) {
      return activeMedia.episode_groups
    }
    return null
  }, [subscribe, activeMedia])

  const episodeGroupsQuery = useQuery({
    queryKey: ['media', 'groups', probeTmdbId],
    queryFn: async () => {
      const res = await api.get<EpisodeGroup[] | { data?: EpisodeGroup[] }>(`media/groups/${probeTmdbId}`)
      return Array.isArray(res) ? res : res?.data || []
    },
    enabled: open && Boolean(probeTmdbId) && mediaType !== '电影' && !presetEpisodeGroups,
    staleTime: 60_000,
  })

  const episodeGroups: EpisodeGroup[] = useMemo(
    () => presetEpisodeGroups || episodeGroupsQuery.data || [],
    [presetEpisodeGroups, episodeGroupsQuery.data],
  )

  // 当已有订阅未落库 media_category 且无现成 MediaItem 分类/流派信息时，按 TMDB ID 轻量探测是否为综艺
  const hasKnownCategoryOrGenres = Boolean(
    toSafeString(subscribe?.media_category) ||
      toSafeString(activeMedia?.category) ||
      (Array.isArray(activeMedia?.genres) && activeMedia.genres.length > 0),
  )

  const mediaDetailProbeQuery = useQuery({
    queryKey: ['media', 'variety-probe', probeTmdbId],
    queryFn: async () => {
      try {
        const res = await api.get<MediaItem | { data?: MediaItem }>(`media/tmdb:${probeTmdbId}`, {
          type_name: '电视剧',
        })
        if (res && typeof res === 'object' && 'data' in res && res.data && typeof res.data === 'object') {
          return res.data
        }
        return (res || null) as MediaItem | null
      } catch {
        return null
      }
    },
    enabled:
      open &&
      !defaultConfigMode &&
      mediaType !== '电影' &&
      Boolean(probeTmdbId) &&
      !hasKnownCategoryOrGenres,
    staleTime: 5 * 60_000,
    retry: false,
  })

  const isVarietyProgram = useMemo(() => {
    if (defaultConfigMode || mediaType === '电影') return false
    const probed = mediaDetailProbeQuery.data as (MediaItem & { genre_ids?: number[] }) | null | undefined
    const activeExt = activeMedia as (MediaItem & { genre_ids?: number[] }) | undefined
    return (
      isVarietyMediaHint(subscribe?.media_category) ||
      isVarietyMediaHint(activeExt?.category, activeExt?.genres as any, activeExt?.genre_ids) ||
      isVarietyMediaHint(probed?.category, probed?.genres as any, probed?.genre_ids)
    )
  }, [defaultConfigMode, mediaType, subscribe?.media_category, activeMedia, mediaDetailProbeQuery.data])

  // 「包含衍生内容变体」仅针对综艺节目显示（若历史已开启过则保留可见以便用户关闭）
  const showVariantSection =
    !defaultConfigMode && mediaType !== '电影' && (isVarietyProgram || Boolean(extSub?.include_variants))

  const filterGroupOptions = useMemo(
    () => buildFilterGroupOptions(profilesQuery.data || [], filterGroups[0] || ''),
    [profilesQuery.data, filterGroups],
  )

  const allProfileNames = useMemo(() => {
    const set = new Set<string>(toSafeStringArray(profilesQuery.data))
    for (const fg of toSafeStringArray(filterGroups)) {
      if (fg) set.add(fg)
    }
    for (const vr of versionRules) {
      for (const fg of toSafeStringArray(vr.filter_groups)) {
        if (fg) set.add(fg)
      }
    }
    return Array.from(set)
  }, [profilesQuery.data, filterGroups, versionRules])

  const siteOptions = useMemo(() => sitesQuery.data || [], [sitesQuery.data])
  const rssSiteIds = useMemo(() => rssSitesQuery.data || [], [rssSitesQuery.data])
  const siteById = useMemo(() => {
    const map = new Map<number, SiteItem>()
    for (const s of siteOptions) map.set(s.id, s)
    return map
  }, [siteOptions])

  // 若全局 RssSites 非空，默认优先列出已配置的订阅站点，其余站点折叠进「显示其他站点」
  const { primarySites, otherSites } = useMemo(() => {
    if (rssSiteIds.length > 0) {
      const rssSet = new Set(rssSiteIds)
      const primary: SiteItem[] = []
      const other: SiteItem[] = []
      for (const id of rssSiteIds) {
        const s = siteById.get(id)
        if (s) primary.push(s)
      }
      for (const s of siteOptions) {
        if (!rssSet.has(s.id)) other.push(s)
      }
      other.sort((a, b) => Number(Boolean(b.is_active)) - Number(Boolean(a.is_active)))
      return { primarySites: primary, otherSites: other }
    }
    const active = siteOptions.filter(s => s.is_active !== false)
    const inactive = siteOptions.filter(s => s.is_active === false)
    return { primarySites: active, otherSites: inactive }
  }, [siteOptions, rssSiteIds, siteById])

  const configuredRssCount = useMemo(() => {
    if (rssSiteIds.length === 0) return 0
    return primarySites.length > 0 ? primarySites.length : rssSiteIds.length
  }, [rssSiteIds.length, primarySites.length])

  const filteredSiteLists = useMemo(() => {
    const q = siteSearch.trim().toLowerCase()
    if (!q) {
      const other = showOtherSites ? otherSites : []
      return {
        primary: primarySites,
        other,
        flat: [...primarySites, ...other],
        searching: false,
      }
    }
    const matches = (s: SiteItem) => `${s.name} ${s.domain || ''}`.toLowerCase().includes(q)
    const primary = primarySites.filter(matches)
    const other = otherSites.filter(matches)
    return {
      primary,
      other,
      flat: [...primary, ...other],
      searching: true,
    }
  }, [siteSearch, primarySites, otherSites, showOtherSites])

  useEffect(() => {
    setSiteHighlightIdx(0)
  }, [siteSearch, sitesPopoverOpen, showOtherSites])

  const downloaderSelectOptions = useMemo(() => {
    const base: Array<{ value: string; label: string }> = [{ value: '', label: '默认下载器' }]
    const seen = new Set<string>([''])
    for (const c of downloadersQuery.data || []) {
      const name = c.name.trim()
      if (name && !seen.has(name)) {
        seen.add(name)
        base.push({ value: name, label: name })
      }
    }
    return appendCustomOption(base, downloader)
  }, [downloadersQuery.data, downloader])

  const directoryOptions = useMemo(
    () => (Array.isArray(directoriesQuery.data) ? directoriesQuery.data : []),
    [directoriesQuery.data],
  )

  const filteredSavePathCandidates = useMemo(() => {
    const q = savePath.trim().toLowerCase()
    const dirSet = new Set(directoryOptions.map(d => d.value))
    const matchedDirs = q
      ? directoryOptions.filter(
          d => d.value.toLowerCase().includes(q) || d.label.toLowerCase().includes(q),
        )
      : directoryOptions
    const dedupRecent = recentSavePaths.filter(p => !dirSet.has(p))
    const matchedRecent = q ? dedupRecent.filter(p => p.toLowerCase().includes(q)) : dedupRecent
    return {
      dirs: matchedDirs,
      recent: matchedRecent,
    }
  }, [directoryOptions, recentSavePaths, savePath])

  const episodeGroupSelectOptions = useMemo(() => {
    const base: Array<{ value: string; label: string }> = [
      { value: '', label: '默认播出季' },
      ...episodeGroups.map(g => ({
        value: g.id,
        label: `${g.name}（${g.group_count}季 / ${g.episode_count}集）`,
      })),
    ]
    return appendCustomOption(base, episodeGroup)
  }, [episodeGroups, episodeGroup])

  const targetStorageOptions = useMemo(
    () =>
      appendCustomOption(
        [
          { value: '', label: '留空自动匹配目录规则' },
          { value: 'local', label: '本地存储' },
          { value: 'u115', label: '115 云盘' },
        ],
        targetStorage,
      ),
    [targetStorage],
  )

  const toggleSite = (siteId: number) => {
    setSelectedSites(prev => (prev.includes(siteId) ? prev.filter(id => id !== siteId) : [...prev, siteId]))
  }

  const selectSavePath = (nextPath: string) => {
    setSavePath(nextPath)
    if (nextPath.trim()) {
      setRecentSavePaths(recordRecentSavePath(nextPath))
    }
    setDirPopoverOpen(false)
  }

  const toggleVariantType = (val: string) => {
    setVariantTypes(prev => (prev.includes(val) ? prev.filter(v => v !== val) : [...prev, val]))
  }

  const handleSelectSearchMedia = (item: MediaItem) => {
    const mType = normalizeMediaTypeValue(item.type)
    const initSeason = item.season && item.season > 0 ? item.season : 1
    setPickedMedia(item)
    setManualName(item.title || '')
    setManualYear(item.year || '')
    setManualType(mType)
    setSeason(String(initSeason))
    setTotalEpisode(resolveInitialTotalEpisode(item, initSeason))
    setBestVersion(mType === '电影')
    setEpisodeGroup(item.episode_group || '')
    setSearchResultsOpen(false)
  }

  const triggerImmediateSearch = () => {
    const trimmed = searchInput.trim()
    if (!trimmed) return
    setDebouncedSearch(trimmed)
    setSearchResultsOpen(true)
  }

  const saveMut = useMutation({
    mutationFn: async () => {
      // 默认订阅规则模板配置保存
      if (defaultConfigMode) {
        const templatePayload: Record<string, unknown> = {
          quality: quality.trim(),
          resolution: resolution.trim(),
          effect: effect.trim(),
          sites: selectedSites,
          downloader: downloader.trim(),
          target_storage: targetStorage.trim(),
          save_path: savePath.trim(),
          best_version: bestVersion,
          best_version_full: bestVersion && mediaType !== '电影' ? bestVersionFull : false,
          hold_for_best_version: holdForBestVersion,
          search_imdbid: searchImdbId,
          skip_library_check: skipLibraryCheck,
          filter_groups: filterGroups.filter(Boolean),
          release_group: releaseGroup.trim(),
          include: includeRegex.trim(),
          exclude: excludeRegex.trim(),
          include_variants: includeVariants,
          include_variant_types: includeVariants ? variantTypes : [],
          custom_words: customWords.trim(),
        }
        return api.post<ApiWriteResult>(`system/setting/${defaultConfigKey}`, templatePayload)
      }

      const trimmedTitle = effectiveTitle.trim()
      if (!trimmedTitle) {
        throw new Error('请先搜索选择影视或手动填写片名')
      }

      let parsedVersionRules: SubscribeVersionRule[] | undefined = undefined
      if (versionRules.length > 0) {
        parsedVersionRules = versionRules.map((r, idx) => ({
          ...r,
          id: r.version_id || r.id || `v-${idx + 1}`,
          version_id: r.version_id || r.id || `v-${idx + 1}`,
          name: (r.name || '').trim() || `版本 ${idx + 1}`,
          enabled: r.enabled !== false,
          save_path: r.save_path?.trim() || null,
          settings: {
            filter_groups: Array.isArray(r.filter_groups) ? r.filter_groups.filter(Boolean) : [],
            sites: Array.isArray(r.sites) ? r.sites : [],
            best_version: Boolean(r.best_version),
            save_path: r.save_path?.trim() || null,
          },
        }))
      } else if (isEdit && hadInitialVersions) {
        parsedVersionRules = []
      }

      const parsedTotalEp = Number(totalEpisode)
      const validTotalEp =
        mediaType !== '电影' && totalEpisode.trim() !== '' && Number.isFinite(parsedTotalEp) && parsedTotalEp > 0
          ? Math.trunc(parsedTotalEp)
          : undefined

      const parsedStartEp = Number(startEpisode)
      const validStartEp =
        mediaType !== '电影' && startEpisode.trim() !== '' && Number.isFinite(parsedStartEp) && parsedStartEp > 0
          ? Math.trunc(parsedStartEp)
          : undefined

      // 编辑态提交时，已清空的字符串字段必须显式传 ""（而非 undefined 被 JSON 丢弃），
      // 确保 Go 后端 `if present[...]` 增量更新掩码能真正把数据库旧值清空。
      const optionalString = (raw: string) => (isEdit ? raw.trim() : raw.trim() || undefined)

      const payload: Record<string, unknown> = {
        id: subscribe?.id,
        name: trimmedTitle,
        year: effectiveYear.trim(),
        type: mediaType,
        keyword: optionalString(keyword),
        tmdbid: subscribe?.tmdbid || activeMedia?.tmdb_id,
        imdbid: subscribe?.imdbid || activeMedia?.imdb_id,
        doubanid: subscribe?.doubanid || activeMedia?.douban_id,
        bangumiid: subscribe?.bangumiid || activeMedia?.bangumi_id,
        poster: subscribe?.poster || activeMedia?.poster_path || undefined,
        backdrop: subscribe?.backdrop || activeMedia?.backdrop_path || undefined,
        season: mediaType === '电影' ? undefined : Number(season) || 1,
        total_episode: validTotalEp,
        start_episode: validStartEp,
        quality: optionalString(quality),
        resolution: optionalString(resolution),
        effect: optionalString(effect),
        sites: isEdit ? selectedSites : selectedSites.length > 0 ? selectedSites : undefined,
        downloader: optionalString(downloader),
        filter_groups: filterGroups.filter(Boolean),
        best_version: bestVersion,
        best_version_full: bestVersion && mediaType !== '电影' ? bestVersionFull : false,
        hold_for_best_version: holdForBestVersion,
        search_imdbid: searchImdbId,
        skip_library_check: skipLibraryCheck,
        target_storage: optionalString(targetStorage),
        save_path: optionalString(savePath),
        user_note: note.trim(),
        episode_group: episodeGroup || null,
        release_group: optionalString(releaseGroup),
        include: optionalString(includeRegex),
        exclude: optionalString(excludeRegex),
        include_variants: includeVariants,
        include_variant_types: includeVariants ? variantTypes : [],
        custom_words: optionalString(customWords),
        episode_offset: optionalString(episodeOffset),
        version_rules: parsedVersionRules,
        ...(parsedVersionRules !== undefined
          ? { version_mode: parsedVersionRules.length > 0 ? 'all' : 'any' }
          : {}),
      }

      if (isEdit && subscribe?.state) {
        payload.state = subscribe.state
      }

      return isEdit
        ? api.put<ApiWriteResult>('subscribe/', payload)
        : api.post<ApiWriteResult>('subscribe/', payload)
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(
        res,
        defaultConfigMode ? '保存默认订阅规则失败' : isEdit ? '保存订阅失败' : '添加订阅失败',
      )
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      if (savePath.trim()) {
        setRecentSavePaths(recordRecentSavePath(savePath))
      }
      if (defaultConfigMode) {
        toast.success(`已保存默认${defaultConfigType}订阅规则`)
        void queryClient.invalidateQueries({ queryKey: ['system', 'setting', defaultConfigKey] })
        onOpenChange(false)
        return
      }
      const displayTitle = effectiveTitle.trim()
      toast.success(isEdit ? `已更新订阅：${displayTitle}` : `已添加订阅：${displayTitle}`)
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
      onOpenChange(false)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存订阅失败'),
  })

  const deleteMut = useMutation({
    mutationFn: () => api.delete<ApiWriteResult>(`subscribe/${subscribe?.id}`),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '取消订阅失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(`已取消订阅：${effectiveTitle}`)
      setDeleteConfirmOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['subscribe'] })
      onOpenChange(false)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '取消订阅失败'),
  })

  // 实时校验（片名 / 正则 / 集数偏移 / 多版本制作组正则）
  const releaseGroupError = useMemo(() => validateRegexPattern(releaseGroup), [releaseGroup])
  const includeRegexError = useMemo(() => validateRegexPattern(includeRegex), [includeRegex])
  const excludeRegexError = useMemo(() => validateRegexPattern(excludeRegex), [excludeRegex])
  const episodeOffsetError = useMemo(() => validateEpisodeOffset(episodeOffset), [episodeOffset])
  const versionReleaseGroupErrors = useMemo(
    () => versionRules.map(rule => validateRegexPattern(rule.release_group || '')),
    [versionRules],
  )
  const nameEmptyError =
    !defaultConfigMode && isStandaloneCreate && (nameTouched || submitAttempted) && !manualName.trim()
      ? '请输入影视片名，或在上方搜索绑定影视'
      : null

  // 高级 Tab 真实生效项计数（不含已提至基本 Tab 的过滤规则组）
  const advancedActiveCount = useMemo(() => {
    let count = 0
    if (releaseGroup.trim()) count += 1
    if (includeRegex.trim()) count += 1
    if (excludeRegex.trim()) count += 1
    if (episodeOffset.trim()) count += 1
    if (mediaType !== '电影' && episodeGroup.trim()) count += 1
    if (customWords.trim()) count += 1
    if (showVariantSection && includeVariants) count += 1
    if (searchImdbId) count += 1
    if (skipLibraryCheck) count += 1
    return count
  }, [
    releaseGroup,
    includeRegex,
    excludeRegex,
    episodeOffset,
    mediaType,
    episodeGroup,
    customWords,
    showVariantSection,
    includeVariants,
    searchImdbId,
    skipLibraryCheck,
  ])

  // 脏态检测快照
  const currentSnapshot = useMemo(
    () =>
      buildSnapshot({
        defaultConfigMode,
        defaultConfigType,
        manualName,
        manualType,
        manualYear,
        pickedTmdbId: pickedMedia?.tmdb_id ?? null,
        keyword,
        season,
        totalEpisode,
        startEpisode,
        quality,
        resolution,
        effect,
        selectedSites,
        downloader,
        targetStorage,
        savePath,
        note,
        bestVersion,
        bestVersionFull,
        holdForBestVersion,
        searchImdbId,
        skipLibraryCheck,
        filterGroups,
        releaseGroup,
        includeRegex,
        excludeRegex,
        episodeGroup,
        episodeOffset,
        includeVariants,
        variantTypes,
        customWords,
        versionRules,
      }),
    [
      defaultConfigMode,
      defaultConfigType,
      manualName,
      manualType,
      manualYear,
      pickedMedia,
      keyword,
      season,
      totalEpisode,
      startEpisode,
      quality,
      resolution,
      effect,
      selectedSites,
      downloader,
      targetStorage,
      savePath,
      note,
      bestVersion,
      bestVersionFull,
      holdForBestVersion,
      searchImdbId,
      skipLibraryCheck,
      filterGroups,
      releaseGroup,
      includeRegex,
      excludeRegex,
      episodeGroup,
      episodeOffset,
      includeVariants,
      variantTypes,
      customWords,
      versionRules,
    ],
  )
  const isDirty = open && initialSnapshot !== null && currentSnapshot !== initialSnapshot

  const handleDialogOpenChange = (nextOpen: boolean) => {
    if (nextOpen) {
      onOpenChange(true)
      return
    }
    if (saveMut.isPending || deleteMut.isPending) return
    if (isDirty) {
      setDiscardConfirmOpen(true)
      return
    }
    onOpenChange(false)
  }

  const handleSubmit = () => {
    setSubmitAttempted(true)
    if (!defaultConfigMode && !effectiveTitle.trim()) {
      setNameTouched(true)
      setActiveTab('basic')
      toast.error('请先搜索选择影视或手动填写片名')
      window.requestAnimationFrame(() => manualNameInputRef.current?.focus())
      return
    }
    if (releaseGroupError || includeRegexError || excludeRegexError || episodeOffsetError) {
      setActiveTab('advanced')
      toast.error(
        releaseGroupError
          ? '制作组正则语法错误，请修正后再保存'
          : includeRegexError
            ? '包含正则语法错误，请修正后再保存'
            : excludeRegexError
              ? '排除正则语法错误，请修正后再保存'
              : '集数偏移表达式格式无效，请修正后再保存',
      )
      return
    }
    if (!defaultConfigMode) {
      const badVersionIdx = versionReleaseGroupErrors.findIndex(Boolean)
      if (badVersionIdx >= 0) {
        setActiveTab('versions')
        const verName = versionRules[badVersionIdx]?.name || `版本 ${badVersionIdx + 1}`
        toast.error(`版本「${verName}」的制作组正则语法错误，请修正后再保存`)
        return
      }
    }
    saveMut.mutate()
  }

  const tabOptions = useMemo(() => {
    const opts: Array<{
      value: 'basic' | 'advanced' | 'versions'
      label: string
      badge?: number
      extra?: React.ReactNode
    }> = [
      { value: 'basic', label: '基本' },
      {
        value: 'advanced',
        label: '高级',
        badge: advancedActiveCount > 0 ? advancedActiveCount : undefined,
        extra:
          mediaType !== '电影' && episodeGroups.length > 0 ? (
            <span
              title={`检测到 ${episodeGroups.length} 个可选剧集组，可在高级中切换`}
              className="px-1.5 py-0 rounded bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium leading-4"
            >
              剧集组
            </span>
          ) : undefined,
      },
    ]
    if (!defaultConfigMode) {
      opts.push({
        value: 'versions',
        label: '多版本',
        badge: versionRules.length > 0 ? versionRules.length : undefined,
      })
    }
    return opts
  }, [advancedActiveCount, mediaType, episodeGroups.length, defaultConfigMode, versionRules.length])

  const showBestVersionSub = bestVersion || holdForBestVersion
  const pendingRemoveVersion =
    pendingRemoveVersionIndex !== null ? versionRules[pendingRemoveVersionIndex] ?? null : null

  const subtitleParts = [
    effectiveTitle.trim(),
    effectiveTitle.trim() && mediaType !== '电影' ? formatSeasonBadge(Number(season), mediaType) : '',
    effectiveYear.trim() ? `(${effectiveYear.trim()})` : '',
  ].filter(Boolean)

  const searchResults = mediaSearchQuery.data || []

  return (
    <>
    <Dialog open={open} onOpenChange={handleDialogOpenChange}>
      <DialogContent className="max-w-[736px] max-sm:w-screen max-sm:h-[100dvh] max-sm:max-h-[100dvh] max-sm:rounded-none">
        {/* 头栏：主色图标 + 标题 + 副标题（移动端叠加安全区顶部留白） */}
        <DialogHeader className="py-3.5 px-5.5 pr-12 border-b-0 pb-2.5 max-sm:pt-[calc(14px+var(--safe-top)+var(--pwa-top-buffer,0px))]">
          <div className="flex items-center justify-between gap-2.5 min-w-0">
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                <ClipboardList className="h-4.5 w-4.5" />
              </span>
              <div className="min-w-0">
                <DialogTitle className="leading-5">
                  {defaultConfigMode
                    ? `默认${defaultConfigType}订阅规则`
                    : isEdit
                      ? '编辑订阅'
                      : '新建订阅'}
                </DialogTitle>
                {defaultConfigMode ? (
                  <div className="mt-0.5 text-xs text-[var(--fg-muted)] truncate">
                    新建{defaultConfigType}订阅时自动应用此模板配置
                  </div>
                ) : subtitleParts.length > 0 ? (
                  <div className="mt-0.5 text-xs text-[var(--fg-muted)] truncate">
                    {subtitleParts.join(' ')}
                  </div>
                ) : null}
              </div>
            </div>

            {defaultConfigMode && !defaultMediaType && (
              <SegmentedControl<'电影' | '电视剧'>
                size="sm"
                roleMode="tab"
                ariaLabel="默认规则模板类型"
                value={defaultConfigType}
                onValueChange={setDefaultConfigType}
                className="shrink-0"
                options={[
                  { value: '电影', label: '电影模板' },
                  { value: '电视剧', label: '剧集模板' },
                ]}
              />
            )}
          </div>
        </DialogHeader>

        {/* 全宽凹槽分段切换：「基本」 / 「高级」 / 「多版本」（默认规则模式下双分组） */}
        <div className="px-5.5 pb-3 border-b border-[var(--border-subtle)] shrink-0">
          <SegmentedControl<'basic' | 'advanced' | 'versions'>
            fullWidth
            size="md"
            roleMode="tab"
            ariaLabel="订阅设置切换"
            value={activeTab}
            onValueChange={setActiveTab}
            className="rounded-[11px]"
            options={tabOptions}
          />
        </div>

        {/* 滚动表单体（稳定最小高度防切换分组时弹窗突跳） */}
        <DialogBody className="px-5.5 py-4 min-h-[430px] space-y-4">
          {activeTab === 'basic' ? (
            <div key="sub-tab-basic" className="space-y-4 mp-anim-tab-in">
              {/* 独立新建态：搜索影视直填区 */}
              {isStandaloneCreate && (
                <div className="mp-well p-3.5 space-y-3">
                  <div className="space-y-1.5">
                    <Label htmlFor={`${formId}-search`}>搜索影视直填</Label>
                    <div className="flex items-center gap-2">
                      <div className="relative flex-1">
                        <Input
                          id={`${formId}-search`}
                          value={searchInput}
                          onChange={e => {
                            setSearchInput(e.target.value)
                            setSearchResultsOpen(true)
                          }}
                          onFocus={() => {
                            if (searchInput.trim()) setSearchResultsOpen(true)
                          }}
                          onKeyDown={e => {
                            if (e.key === 'Enter') {
                              e.preventDefault()
                              triggerImmediateSearch()
                            }
                          }}
                          placeholder="输入影视名搜索，例如 葬送的芙莉莲、Dune..."
                        />
                      </div>
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        loading={mediaSearchQuery.isFetching}
                        onClick={triggerImmediateSearch}
                      >
                        <Search className="h-3.5 w-3.5" />
                        搜索
                      </Button>
                    </div>

                    {searchResultsOpen && debouncedSearch.length > 0 && (
                      <div className="rounded-[10px] border border-[var(--border-hairline)] bg-[var(--bg-elevated)] max-h-56 overflow-y-auto divide-y divide-[var(--border-hairline)] [box-shadow:var(--menu-shadow)]">
                        {mediaSearchQuery.isFetching && searchResults.length === 0 ? (
                          <div className="px-3 py-4 flex items-center justify-center gap-2 text-xs text-[var(--fg-muted)]">
                            <Loader2 className="h-3.5 w-3.5 animate-spin" />
                            正在检索 TMDB / 多源影视...
                          </div>
                        ) : searchResults.length === 0 ? (
                          <div className="px-3 py-3 text-xs text-[var(--fg-muted)] text-center">
                            未找到「{debouncedSearch}」相关影视，可在下方手动填写片名创建订阅
                          </div>
                        ) : (
                          searchResults.slice(0, 10).map((item, idx) => {
                            const mType = normalizeMediaTypeValue(item.type)
                            const isPicked =
                              pickedMedia &&
                              ((pickedMedia.tmdb_id && pickedMedia.tmdb_id === item.tmdb_id) ||
                                (pickedMedia.title === item.title && pickedMedia.year === item.year))
                            return (
                              <button
                                key={`${item.tmdb_id || item.douban_id || item.title}-${idx}`}
                                type="button"
                                onClick={() => handleSelectSearchMedia(item)}
                                className={cn(
                                  'w-full text-left px-3 py-2 flex items-center gap-2.5 cursor-pointer transition-colors hover:bg-[var(--tile-hover-bg)]',
                                  isPicked && 'bg-[var(--accent-soft)]',
                                )}
                              >
                                <div className="w-8 h-12 rounded overflow-hidden bg-[var(--bg-sidebar)] border border-[var(--border-hairline)] shrink-0">
                                  {item.poster_path ? (
                                    <img
                                      src={item.poster_path}
                                      alt={item.title || ''}
                                      loading="lazy"
                                      className="w-full h-full object-cover mp-privacy-media"
                                    />
                                  ) : (
                                    <div className="w-full h-full flex items-center justify-center text-[var(--fg-muted)]">
                                      <Film className="h-3.5 w-3.5" />
                                    </div>
                                  )}
                                </div>
                                <div className="min-w-0 flex-1">
                                  <div className="flex items-center gap-1.5 min-w-0">
                                    <span className="text-xs font-medium text-[var(--fg-primary)] truncate">
                                      {item.title || item.original_title || '未命名'}
                                    </span>
                                    {item.year && (
                                      <span className="text-[11px] tabular-nums text-[var(--fg-muted)] shrink-0">
                                        {item.year}
                                      </span>
                                    )}
                                  </div>
                                  <div className="mt-0.5 flex items-center gap-1.5 flex-wrap">
                                    <Badge tone={mType === '电影' ? 'neutral' : 'accent'}>
                                      {mType}
                                    </Badge>
                                    {item.tmdb_id ? (
                                      <span className="text-[11px] font-mono text-[var(--fg-muted)]">
                                        TMDB #{item.tmdb_id}
                                      </span>
                                    ) : null}
                                    {item.vote_average && item.vote_average > 0 ? (
                                      <span className="inline-flex items-center gap-0.5 text-[11px] tabular-nums text-[var(--fg-secondary)]">
                                        <Star className="h-2.5 w-2.5 text-[var(--status-warn)]" />
                                        {item.vote_average.toFixed(1)}
                                      </span>
                                    ) : null}
                                  </div>
                                </div>
                              </button>
                            )
                          })
                        )}
                      </div>
                    )}
                  </div>

                  {pickedMedia && (
                    <div className="rounded-lg border border-[var(--accent-primary)]/35 bg-[var(--accent-soft)] px-2.5 py-2 flex items-center justify-between gap-2.5">
                      <div className="flex items-center gap-2.5 min-w-0">
                        {pickedMedia.poster_path && (
                          <img
                            src={pickedMedia.poster_path}
                            alt={pickedMedia.title || ''}
                            loading="lazy"
                            decoding="async"
                            className="w-7 h-10 rounded object-cover border border-[var(--border-hairline)] shrink-0 mp-privacy-media"
                          />
                        )}
                        <div className="min-w-0">
                          <div className="text-xs font-medium text-[var(--fg-primary)] truncate">
                            已绑定：{pickedMedia.title} {pickedMedia.year ? `(${pickedMedia.year})` : ''}
                          </div>
                          <div className="text-[11px] text-[var(--fg-secondary)] flex items-center gap-2 flex-wrap">
                            <span>{normalizeMediaTypeValue(pickedMedia.type)}</span>
                            {pickedMedia.tmdb_id ? <span className="font-mono">TMDB #{pickedMedia.tmdb_id}</span> : null}
                            {episodeGroupsQuery.isFetching && <span>正在探测剧集组...</span>}
                          </div>
                        </div>
                      </div>
                      <Button
                        type="button"
                        size="icon"
                        variant="ghost"
                        title="解除绑定"
                        aria-label="解除绑定"
                        onClick={() => {
                          setPickedMedia(null)
                          setEpisodeGroup('')
                        }}
                      >
                        <X className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  )}

                  {/* 手动片名 / 类型 / 年份 */}
                  <div className="grid grid-cols-1 sm:grid-cols-12 gap-3 pt-0.5">
                    <div className="sm:col-span-6">
                      <Label htmlFor={`${formId}-name`}>片名 *</Label>
                      <Input
                        ref={manualNameInputRef}
                        id={`${formId}-name`}
                        value={manualName}
                        aria-invalid={Boolean(nameEmptyError)}
                        aria-describedby={nameEmptyError ? `${formId}-name-error` : undefined}
                        onBlur={() => setNameTouched(true)}
                        onChange={e => setManualName(e.target.value)}
                        placeholder="请输入影视片名，例如 葬送的芙莉莲"
                        className={cn(
                          nameEmptyError &&
                            'border-[var(--status-err)] hover:border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/30',
                        )}
                      />
                      {nameEmptyError && (
                        <p id={`${formId}-name-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                          {nameEmptyError}
                        </p>
                      )}
                    </div>
                    <div className="sm:col-span-3">
                      <Label htmlFor={`${formId}-media-type`}>媒体类型</Label>
                      <Select
                        id={`${formId}-media-type`}
                        value={manualType}
                        onValueChange={v => {
                          const next = v === '电影' ? '电影' : '电视剧'
                          setManualType(next)
                          if (next === '电影') {
                            setTotalEpisode('')
                            setStartEpisode('')
                          }
                        }}
                        options={[
                          { value: '电视剧', label: '电视剧 / 番剧' },
                          { value: '电影', label: '电影' },
                        ]}
                      />
                    </div>
                    <div className="sm:col-span-3">
                      <Label htmlFor={`${formId}-year`}>年份</Label>
                      <Input id={`${formId}-year`} value={manualYear} onChange={e => setManualYear(e.target.value)} placeholder="如 2024" />
                    </div>
                  </div>
                </div>
              )}

              {/* 新建模式选中番剧且检测到多剧集组时展示紧凑单行可折叠提示条；编辑模式严禁在此堆横幅 */}
              {!isEdit && mediaType !== '电影' && episodeGroups.length > 0 && (
                <div className="mp-well px-3 py-2 space-y-2">
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <div className="flex items-center gap-2 min-w-0">
                      <StatusDot status="accent" />
                      <span className="font-medium text-[var(--fg-primary)] truncate">
                        检测到多剧集组，可核对总集数
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => setEpisodeGroupTipExpanded(v => !v)}
                      className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] shrink-0 cursor-pointer"
                    >
                      <span>{episodeGroupTipExpanded ? '收起' : '展开选择'}</span>
                      {episodeGroupTipExpanded ? (
                        <ChevronUp className="h-3 w-3" />
                      ) : (
                        <ChevronDown className="h-3 w-3" />
                      )}
                    </button>
                  </div>
                  {episodeGroupTipExpanded && (
                    <div className="flex flex-wrap gap-1.5">
                      <button
                        type="button"
                        onClick={() => setEpisodeGroup('')}
                        className={cn(
                          'px-2 py-0.5 rounded-md text-xs border cursor-pointer transition-colors',
                          episodeGroup === ''
                            ? 'bg-[var(--accent-primary)] text-[var(--accent-fg)] border-transparent'
                            : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-hairline)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        默认播出季
                      </button>
                      {episodeGroups.map(g => (
                        <button
                          key={g.id}
                          type="button"
                          onClick={() => setEpisodeGroup(g.id)}
                          className={cn(
                            'px-2 py-0.5 rounded-md text-xs border cursor-pointer tabular-nums transition-colors',
                            episodeGroup === g.id
                              ? 'bg-[var(--accent-primary)] text-[var(--accent-fg)] border-transparent'
                              : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-hairline)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          {g.name}（{g.group_count}季 / {g.episode_count}集）
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              )}

              {/* 匹配区：搜索关键词 + 总集 / 起始集 / 季数（默认规则模板模式不展示单剧集关键词和季集） */}
              {!defaultConfigMode && (
                <div className="grid grid-cols-1 sm:grid-cols-12 gap-3">
                  <div className="sm:col-span-12">
                    <Label htmlFor={`${formId}-keyword`}>搜索关键词</Label>
                    <Input
                      id={`${formId}-keyword`}
                      value={keyword}
                      onChange={e => setKeyword(e.target.value)}
                      placeholder="留空默认使用影片标题，多关键词可自定义覆盖"
                    />
                  </div>
                  {mediaType !== '电影' && (
                    <>
                      <div className="sm:col-span-4">
                        <Label htmlFor={`${formId}-season`}>订阅季数</Label>
                        <NumberInput
                          id={`${formId}-season`}
                          min={0}
                          allowEmpty
                          value={season}
                          onValueChange={v => setSeason(String(v))}
                          onEmpty={() => setSeason('')}
                          placeholder="1"
                        />
                      </div>
                      <div className="sm:col-span-4">
                        <Label htmlFor={`${formId}-total-episode`}>总集数</Label>
                        <NumberInput
                          id={`${formId}-total-episode`}
                          min={1}
                          allowEmpty
                          value={totalEpisode}
                          onValueChange={v => setTotalEpisode(String(v))}
                          onEmpty={() => setTotalEpisode('')}
                          placeholder="自动识别"
                        />
                      </div>
                      <div className="sm:col-span-4">
                        <Label htmlFor={`${formId}-start-episode`}>开始集数</Label>
                        <NumberInput
                          id={`${formId}-start-episode`}
                          min={1}
                          allowEmpty
                          value={startEpisode}
                          onValueChange={v => setStartEpisode(String(v))}
                          onEmpty={() => setStartEpisode('')}
                          placeholder="默认第 1 集"
                        />
                      </div>
                    </>
                  )}
                </div>
              )}

              {/* 优先级过滤规则组（L1-L3）：提至基本 Tab，80% 场景一步配齐 */}
              <div>
                <div className="flex items-center justify-between mb-1.5">
                  <div className="block text-xs font-medium text-[var(--fg-secondary)]">优先级过滤规则组（L1-L3）</div>
                  <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                    {profilesQuery.isLoading
                      ? '加载中...'
                      : filterGroups.length > 0
                        ? `已选 ${filterGroups.length} 组（按顺位匹配）`
                        : '留空使用系统默认'}
                  </span>
                </div>
                <FilterGroupCombobox
                  value={filterGroups}
                  onChange={setFilterGroups}
                  allProfileNames={allProfileNames}
                  ariaLabel="选择优先级过滤规则组"
                  emptyPlaceholder="留空使用系统默认"
                  clearTitle="清空过滤规则组（恢复使用系统默认）"
                  clearAriaLabel="清空过滤规则组"
                  footerEmptyText="留空使用系统默认"
                  fallbackSelectOptions={filterGroupOptions}
                  fallbackPlaceholder="使用默认内置规则"
                />
              </div>

              {/* 质量过滤：质量 / 分辨率 / 特效 3 列 */}
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div>
                  <Label htmlFor={`${formId}-quality`}>质量</Label>
                  <Select
                    id={`${formId}-quality`}
                    value={quality}
                    onValueChange={setQuality}
                    options={appendCustomOption(SUBSCRIBE_QUALITY_OPTIONS, quality)}
                  />
                </div>
                <div>
                  <Label htmlFor={`${formId}-resolution`}>分辨率</Label>
                  <Select
                    id={`${formId}-resolution`}
                    value={resolution}
                    onValueChange={setResolution}
                    options={appendCustomOption(SUBSCRIBE_RESOLUTION_OPTIONS, resolution)}
                  />
                </div>
                <div>
                  <Label htmlFor={`${formId}-effect`}>特效</Label>
                  <Select
                    id={`${formId}-effect`}
                    value={effect}
                    onValueChange={setEffect}
                    options={appendCustomOption(SUBSCRIBE_EFFECT_OPTIONS, effect)}
                  />
                </div>
              </div>

              {/* 订阅站点：紧凑多选下拉选择器（优先 RssSites，支持键盘上下键与隐私脱敏） */}
              <div>
                <div className="flex items-center justify-between mb-1.5">
                  <div className="block text-xs font-medium text-[var(--fg-secondary)]">订阅站点</div>
                  <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                    {selectedSites.length > 0
                      ? `已指定 ${selectedSites.length} 站`
                      : configuredRssCount > 0
                        ? `遵循系统订阅站点（${configuredRssCount} 站）`
                        : '遵循系统全部启用站'}
                  </span>
                </div>
                <Popover
                  open={sitesPopoverOpen}
                  onOpenChange={nextOpen => {
                    setSitesPopoverOpen(nextOpen)
                    if (!nextOpen) setSiteSearch('')
                  }}
                >
                  <PopoverTrigger asChild>
                    <div
                      role="combobox"
                      aria-expanded={sitesPopoverOpen}
                      aria-label="选择订阅站点"
                      tabIndex={0}
                      onKeyDown={e => {
                        if (e.key === 'Enter' || e.key === ' ') {
                          e.preventDefault()
                          setSitesPopoverOpen(v => !v)
                        } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                          e.preventDefault()
                          setSitesPopoverOpen(true)
                        } else if (e.key === 'Escape' && sitesPopoverOpen) {
                          e.preventDefault()
                          setSitesPopoverOpen(false)
                        }
                      }}
                      className="min-h-[34px] w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 py-1 border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40 flex items-center justify-between gap-2 cursor-pointer transition-colors"
                    >
                      <div className="flex flex-wrap items-center gap-1 flex-1 min-w-0">
                        {selectedSites.length === 0 ? (
                          <span className="text-[13px] text-[var(--fg-muted)] truncate">
                            {configuredRssCount > 0
                              ? `留空遵循系统订阅站点配置（已配 ${configuredRssCount} 站）`
                              : '留空遵循系统订阅站点配置（全部启用站）'}
                          </span>
                        ) : (
                          selectedSites.map(id => {
                            const site = siteById.get(id)
                            const inactive = site ? !site.is_active : true
                            const label = site
                              ? site.is_active
                                ? site.name
                                : `${site.name}（已停用）`
                              : `站点 #${id}`
                            return (
                              <span
                                key={id}
                                className={cn(
                                  'inline-flex items-center gap-1 min-h-[24px] py-0.5 pl-2 pr-0.5 rounded-md text-[11px] font-medium max-w-full',
                                  inactive
                                    ? 'bg-[var(--tile-bg)] text-[var(--fg-muted)] border border-[var(--border-hairline)]'
                                    : 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
                                )}
                              >
                                <span className="truncate mp-privacy">{label}</span>
                                <button
                                  type="button"
                                  aria-label={`移除 ${label}`}
                                  onClick={e => {
                                    e.stopPropagation()
                                    toggleSite(id)
                                  }}
                                  className="mp-touch-target h-5 w-5 rounded hover:bg-black/15 inline-flex items-center justify-center cursor-pointer shrink-0"
                                >
                                  <X className="h-3 w-3" />
                                </button>
                              </span>
                            )
                          })
                        )}
                      </div>
                      <div className="flex items-center gap-1 shrink-0">
                        {selectedSites.length > 0 && (
                          <button
                            type="button"
                            title="清空所选站点（恢复遵循系统配置）"
                            aria-label="清空订阅站点"
                            onClick={e => {
                              e.stopPropagation()
                              setSelectedSites([])
                            }}
                            className="mp-touch-target h-5 w-5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center cursor-pointer"
                          >
                            <X className="h-3 w-3" />
                          </button>
                        )}
                        <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                      </div>
                    </div>
                  </PopoverTrigger>
                  <PopoverContent
                    align="start"
                    className="w-[var(--radix-popover-trigger-width)] min-w-[280px] p-2 space-y-2"
                  >
                    <div className="relative">
                      <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                      <Input
                        value={siteSearch}
                        onChange={e => setSiteSearch(e.target.value)}
                        onKeyDown={e => {
                          if (e.key === 'ArrowDown') {
                            e.preventDefault()
                            if (filteredSiteLists.flat.length > 0) {
                              setSiteHighlightIdx(prev => (prev + 1) % filteredSiteLists.flat.length)
                            }
                          } else if (e.key === 'ArrowUp') {
                            e.preventDefault()
                            if (filteredSiteLists.flat.length > 0) {
                              setSiteHighlightIdx(
                                prev => (prev - 1 + filteredSiteLists.flat.length) % filteredSiteLists.flat.length,
                              )
                            }
                          } else if (e.key === 'Enter') {
                            e.preventDefault()
                            const target = filteredSiteLists.flat[siteHighlightIdx]
                            if (target) toggleSite(target.id)
                          } else if (e.key === 'Escape') {
                            e.preventDefault()
                            setSitesPopoverOpen(false)
                          }
                        }}
                        placeholder="搜索站点名称或域名..."
                        className="pl-8 h-8 text-xs"
                      />
                    </div>
                    <div className="max-h-56 overflow-y-auto space-y-0.5 pr-0.5">
                      {sitesQuery.isLoading ? (
                        <div className="py-4 text-center text-xs text-[var(--fg-muted)]">正在加载站点列表...</div>
                      ) : filteredSiteLists.primary.length === 0 && filteredSiteLists.other.length === 0 ? (
                        <div className="py-4 text-center text-xs text-[var(--fg-muted)]">
                          {siteSearch.trim() ? '无匹配站点' : '暂无可选站点'}
                        </div>
                      ) : (
                        <>
                          {rssSiteIds.length > 0 && filteredSiteLists.primary.length > 0 && (
                            <div className="px-2 py-1 text-[11px] font-medium text-[var(--fg-muted)]">
                              系统已配置订阅站点（{filteredSiteLists.primary.length}）
                            </div>
                          )}
                          {filteredSiteLists.primary.map((site, idx) => {
                            const active = selectedSites.includes(site.id)
                            const highlighted = idx === siteHighlightIdx
                            return (
                              <button
                                key={site.id}
                                type="button"
                                aria-pressed={active}
                                onMouseEnter={() => setSiteHighlightIdx(idx)}
                                onClick={() => toggleSite(site.id)}
                                className={cn(
                                  'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                                  active
                                    ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                                    : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                                  highlighted && 'ring-1 ring-[var(--accent-primary)]/45',
                                )}
                              >
                                <span className="inline-flex items-center gap-2 min-w-0">
                                  <span
                                    className={cn(
                                      'h-4 w-4 rounded-[4px] border inline-flex items-center justify-center shrink-0',
                                      active
                                        ? 'bg-[var(--accent-primary)] border-transparent text-white'
                                        : 'border-[var(--border-strong)] bg-[var(--field-bg)]',
                                    )}
                                  >
                                    {active && <Check className="h-3 w-3 stroke-[2.5]" />}
                                  </span>
                                  <span className="truncate mp-privacy">{site.name}</span>
                                </span>
                                {!site.is_active && (
                                  <span className="text-[11px] text-[var(--fg-muted)] shrink-0">已停用</span>
                                )}
                              </button>
                            )
                          })}

                          {!filteredSiteLists.searching && otherSites.length > 0 && (
                            <button
                              type="button"
                              onClick={() => setShowOtherSites(v => !v)}
                              className="w-full mt-1 px-2 py-1.5 rounded-md text-xs text-[var(--accent-text)] hover:bg-[var(--tile-hover-bg)] flex items-center justify-between cursor-pointer"
                            >
                              <span>
                                {showOtherSites ? '收起其他站点' : `显示其他站点（+${otherSites.length}）`}
                              </span>
                              {showOtherSites ? (
                                <ChevronUp className="h-3.5 w-3.5" />
                              ) : (
                                <ChevronDown className="h-3.5 w-3.5" />
                              )}
                            </button>
                          )}

                          {filteredSiteLists.other.length > 0 && (
                            <>
                              {filteredSiteLists.searching && (
                                <div className="px-2 pt-1.5 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">
                                  其他站点（{filteredSiteLists.other.length}）
                                </div>
                              )}
                              {filteredSiteLists.other.map((site, idx) => {
                                const flatIdx = filteredSiteLists.primary.length + idx
                                const active = selectedSites.includes(site.id)
                                const highlighted = flatIdx === siteHighlightIdx
                                return (
                                  <button
                                    key={site.id}
                                    type="button"
                                    aria-pressed={active}
                                    onMouseEnter={() => setSiteHighlightIdx(flatIdx)}
                                    onClick={() => toggleSite(site.id)}
                                    className={cn(
                                      'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                                      active
                                        ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                                        : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                                      !site.is_active && !active && 'opacity-65',
                                      highlighted && 'ring-1 ring-[var(--accent-primary)]/45',
                                    )}
                                  >
                                    <span className="inline-flex items-center gap-2 min-w-0">
                                      <span
                                        className={cn(
                                          'h-4 w-4 rounded-[4px] border inline-flex items-center justify-center shrink-0',
                                          active
                                            ? 'bg-[var(--accent-primary)] border-transparent text-white'
                                            : 'border-[var(--border-strong)] bg-[var(--field-bg)]',
                                        )}
                                      >
                                        {active && <Check className="h-3 w-3 stroke-[2.5]" />}
                                      </span>
                                      <span className="truncate mp-privacy">{site.name}</span>
                                    </span>
                                    <span className="text-[11px] text-[var(--fg-muted)] shrink-0">
                                      {!site.is_active ? '已停用' : '非订阅站'}
                                    </span>
                                  </button>
                                )
                              })}
                            </>
                          )}
                        </>
                      )}
                    </div>
                    <div className="pt-1.5 border-t border-[var(--border-subtle)] flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
                      <span>
                        {selectedSites.length > 0 ? `已选 ${selectedSites.length} 个站点` : '留空遵循系统配置'}
                      </span>
                      <div className="flex items-center gap-1.5">
                        {selectedSites.length > 0 && (
                          <button
                            type="button"
                            onClick={() => setSelectedSites([])}
                            className="px-2 py-0.5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] cursor-pointer"
                          >
                            清空
                          </button>
                        )}
                        <button
                          type="button"
                          onClick={() => setSitesPopoverOpen(false)}
                          className="px-2 py-0.5 rounded bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium cursor-pointer"
                        >
                          完成
                        </button>
                      </div>
                    </div>
                  </PopoverContent>
                </Popover>
              </div>

              {/* 下载器 + 目标存储 + 保存路径 同组并排（目标存储默认留空自动匹配目录规则，紧邻保存路径） */}
              <div className="grid grid-cols-1 sm:grid-cols-12 gap-3">
                <div className="sm:col-span-3">
                  <Label htmlFor={`${formId}-downloader`}>下载器</Label>
                  <Select id={`${formId}-downloader`} value={downloader} onValueChange={setDownloader} options={downloaderSelectOptions} />
                </div>
                <div className="sm:col-span-4">
                  <Label htmlFor={`${formId}-target-storage`}>目标存储</Label>
                  <Select
                    id={`${formId}-target-storage`}
                    value={targetStorage}
                    onValueChange={setTargetStorage}
                    options={targetStorageOptions}
                  />
                </div>
                <div className="sm:col-span-5">
                  <Label htmlFor={`${formId}-save-path`}>保存路径</Label>
                  <div className="flex items-center gap-1.5">
                    <Popover open={dirPopoverOpen} onOpenChange={setDirPopoverOpen}>
                      <PopoverTrigger asChild>
                        <div className="relative flex-1 min-w-0">
                          <Input
                            id={`${formId}-save-path`}
                            ref={savePathInputRef}
                            value={savePath}
                            onFocus={() => setDirPopoverOpen(true)}
                            onClick={e => {
                              e.stopPropagation()
                              setDirPopoverOpen(true)
                            }}
                            onChange={e => {
                              setSavePath(e.target.value)
                              setDirPopoverOpen(true)
                            }}
                            onKeyDown={e => {
                              if (e.key === 'Escape') setDirPopoverOpen(false)
                            }}
                            placeholder="留空自动匹配目录规则"
                            className="w-full mp-privacy"
                          />
                        </div>
                      </PopoverTrigger>
                      <PopoverContent
                        align="start"
                        onOpenAutoFocus={e => e.preventDefault()}
                        onInteractOutside={e => {
                          if (savePathInputRef.current?.contains(e.target as Node)) {
                            e.preventDefault()
                          }
                        }}
                        className="w-[var(--radix-popover-trigger-width)] min-w-[260px] p-1.5 space-y-1"
                      >
                        <div className="max-h-56 overflow-y-auto space-y-0.5 pr-0.5">
                          <button
                            type="button"
                            onClick={() => selectSavePath('')}
                            className={cn(
                              'w-full px-2 py-1.5 rounded-md text-xs text-left cursor-pointer transition-colors',
                              savePath.trim() === ''
                                ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                                : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                            )}
                          >
                            留空（自动匹配目录规则）
                          </button>

                          {filteredSavePathCandidates.dirs.length > 0 && (
                            <>
                              <div className="px-2 pt-1.5 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">
                                常用下载目录
                              </div>
                              {filteredSavePathCandidates.dirs.map(dir => {
                                const hasAlias = dir.label !== dir.value && dir.label.endsWith(`(${dir.value})`)
                                const aliasTitle = hasAlias ? dir.label.slice(0, -(` (${dir.value})`).length).trim() : ''
                                return (
                                  <button
                                    key={dir.value}
                                    type="button"
                                    aria-label={dir.label}
                                    onClick={() => selectSavePath(dir.value)}
                                    className={cn(
                                      'w-full px-2 py-1.5 rounded-md text-left cursor-pointer transition-colors flex flex-col gap-0.5',
                                      savePath === dir.value
                                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                                        : 'text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                                    )}
                                    title={dir.label}
                                  >
                                    {aliasTitle ? (
                                      <>
                                        <span className="text-xs leading-4 truncate">{aliasTitle}</span>
                                        <span className="text-[11px] font-mono leading-3.5 text-[var(--fg-muted)] truncate mp-privacy">
                                          {dir.value}
                                        </span>
                                      </>
                                    ) : (
                                      <span className="text-xs font-mono leading-4 truncate mp-privacy">{dir.value}</span>
                                    )}
                                  </button>
                                )
                              })}
                            </>
                          )}

                          {filteredSavePathCandidates.recent.length > 0 && (
                            <>
                              <div className="px-2 pt-1.5 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">
                                最近路径
                              </div>
                              {filteredSavePathCandidates.recent.map(recentPath => (
                                <div
                                  key={recentPath}
                                  className={cn(
                                    'group w-full rounded-md flex items-center justify-between gap-1 pr-1 transition-colors',
                                    savePath === recentPath
                                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                                      : 'text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                                  )}
                                >
                                  <button
                                    type="button"
                                    onClick={() => selectSavePath(recentPath)}
                                    className="flex-1 min-w-0 px-2 py-1.5 text-xs font-mono text-left truncate cursor-pointer mp-privacy"
                                    title={recentPath}
                                  >
                                    {recentPath}
                                  </button>
                                  <button
                                    type="button"
                                    aria-label={`移除最近路径 ${recentPath}`}
                                    title="移除此记录"
                                    onClick={e => {
                                      e.stopPropagation()
                                      setRecentSavePaths(removeRecentSavePath(recentPath))
                                    }}
                                    className="mp-touch-target h-5 w-5 rounded opacity-60 group-hover:opacity-100 hover:bg-black/15 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center shrink-0 cursor-pointer"
                                  >
                                    <X className="h-3 w-3" />
                                  </button>
                                </div>
                              ))}
                            </>
                          )}

                          {savePath.trim() !== '' &&
                            filteredSavePathCandidates.dirs.length === 0 &&
                            filteredSavePathCandidates.recent.length === 0 && (
                              <div className="px-2 py-2 text-[11px] text-[var(--fg-muted)]">
                                无匹配候选，将直接使用当前输入路径
                              </div>
                            )}
                        </div>
                      </PopoverContent>
                    </Popover>

                    <Button
                      type="button"
                      size="icon"
                      variant="secondary"
                      title="浏览存储目录"
                      aria-label="浏览存储目录"
                      onClick={() => {
                        setDirPopoverOpen(false)
                        setPathPickerOpen(true)
                      }}
                      className="h-8.5 w-8.5 shrink-0"
                    >
                      <Folder className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </div>
              </div>

              {/* 洗版策略（渐进披露：仅常显主开关，开启后平滑展开整季洗版与完结转洗版待机） */}
              <div className="space-y-2.5">
                <label
                  htmlFor={`${formId}-best-version`}
                  className="mp-switch-card px-3 py-2.5 flex items-center justify-between gap-2.5 cursor-pointer select-none"
                >
                  <div className="min-w-0">
                    <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-snug">洗版</div>
                    <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-snug">
                      自动监控并升级更高质量资源
                    </div>
                  </div>
                  <Switch
                    id={`${formId}-best-version`}
                    checked={bestVersion}
                    onCheckedChange={checked => {
                      setBestVersion(checked)
                      if (!checked) {
                        setBestVersionFull(false)
                        setHoldForBestVersion(false)
                      }
                    }}
                  />
                </label>

                {showBestVersionSub && (
                  <div
                    className={cn(
                      'grid grid-cols-1 gap-2.5 pl-3 border-l-2 border-[var(--accent-primary)]/35 mp-anim-tab-in',
                      mediaType !== '电影' && 'sm:grid-cols-2',
                    )}
                  >
                    {mediaType !== '电影' && (
                      <label
                        htmlFor={`${formId}-best-version-full`}
                        className={cn(
                          'mp-switch-card px-3 py-2.5 flex items-center justify-between gap-2.5 select-none transition-opacity',
                          bestVersion ? 'cursor-pointer' : 'opacity-55 cursor-not-allowed',
                        )}
                      >
                        <div className="min-w-0">
                          <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-snug">整季洗版</div>
                          <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-snug">
                            {bestVersion ? '仅接受全季合集包统一洗版' : '开启上方「洗版」后可启用'}
                          </div>
                        </div>
                        <Switch
                          id={`${formId}-best-version-full`}
                          checked={bestVersion && bestVersionFull}
                          disabled={!bestVersion}
                          onCheckedChange={setBestVersionFull}
                        />
                      </label>
                    )}

                    <label
                      htmlFor={`${formId}-hold-best-version`}
                      className="mp-switch-card px-3 py-2.5 flex items-center justify-between gap-2.5 cursor-pointer select-none"
                    >
                      <div className="min-w-0">
                        <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-snug">完结转洗版待机</div>
                        <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-snug">
                          集齐后转待机低频守候高画质
                        </div>
                      </div>
                      <Switch
                        id={`${formId}-hold-best-version`}
                        checked={holdForBestVersion}
                        onCheckedChange={setHoldForBestVersion}
                      />
                    </label>
                  </div>
                )}
              </div>

              {/* 安全备注（走 user_note，绝不覆写后端 note 对象） */}
              {!defaultConfigMode && (
                <div>
                  <Label htmlFor={`${formId}-note`}>备注</Label>
                  <Input
                    id={`${formId}-note`}
                    value={note}
                    onChange={e => setNote(e.target.value)}
                    placeholder="可选，记录追更偏好"
                    className="mp-privacy"
                  />
                </div>
              )}
            </div>
          ) : activeTab === 'advanced' ? (
            /* ==================== 高级 Tab（精准过滤与低频运维） ==================== */
            <div key="sub-tab-advanced" className="space-y-4 mp-anim-tab-in">
              {/* 制作组与集数偏移（实时校验正则与算术表达式） */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label htmlFor={`${formId}-release-group`}>制作组 / 字幕组正则</Label>
                  <Input
                    id={`${formId}-release-group`}
                    value={releaseGroup}
                    aria-invalid={Boolean(releaseGroupError)}
                    aria-describedby={releaseGroupError ? `${formId}-release-group-error` : undefined}
                    onChange={e => setReleaseGroup(e.target.value)}
                    placeholder="例如 ANi|LoliHouse|FRDS"
                    className={cn(
                      'mp-privacy',
                      releaseGroupError &&
                        'border-[var(--status-err)] hover:border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/30',
                    )}
                  />
                  {releaseGroupError && (
                    <p id={`${formId}-release-group-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                      {releaseGroupError}
                    </p>
                  )}
                </div>
                <div>
                  <Label htmlFor={`${formId}-episode-offset`}>集数偏移（算术表达式）</Label>
                  <Input
                    id={`${formId}-episode-offset`}
                    value={episodeOffset}
                    aria-invalid={Boolean(episodeOffsetError)}
                    aria-describedby={episodeOffsetError ? `${formId}-episode-offset-error` : undefined}
                    onChange={e => setEpisodeOffset(e.target.value)}
                    placeholder="例如 EP-12 或 EP+1"
                    className={cn(
                      episodeOffsetError &&
                        'border-[var(--status-err)] hover:border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/30',
                    )}
                  />
                  {episodeOffsetError && (
                    <p id={`${formId}-episode-offset-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                      {episodeOffsetError}
                    </p>
                  )}
                </div>
              </div>

              {/* 包含 / 排除正则（实时 new RegExp 校验 + 隐私脱敏） */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label htmlFor={`${formId}-include-regex`}>包含（支持正则）</Label>
                  <Input
                    id={`${formId}-include-regex`}
                    value={includeRegex}
                    aria-invalid={Boolean(includeRegexError)}
                    aria-describedby={includeRegexError ? `${formId}-include-regex-error` : undefined}
                    onChange={e => setIncludeRegex(e.target.value)}
                    placeholder="命中即保留，如 简繁|CHS|CHT"
                    className={cn(
                      'mp-privacy',
                      includeRegexError &&
                        'border-[var(--status-err)] hover:border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/30',
                    )}
                  />
                  {includeRegexError && (
                    <p id={`${formId}-include-regex-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                      {includeRegexError}
                    </p>
                  )}
                </div>
                <div>
                  <Label htmlFor={`${formId}-exclude-regex`}>排除（支持正则）</Label>
                  <Input
                    id={`${formId}-exclude-regex`}
                    value={excludeRegex}
                    aria-invalid={Boolean(excludeRegexError)}
                    aria-describedby={excludeRegexError ? `${formId}-exclude-regex-error` : undefined}
                    onChange={e => setExcludeRegex(e.target.value)}
                    placeholder="命中即过滤，如 CAM|TS|韩版"
                    className={cn(
                      'mp-privacy',
                      excludeRegexError &&
                        'border-[var(--status-err)] hover:border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/30',
                    )}
                  />
                  {excludeRegexError && (
                    <p id={`${formId}-exclude-regex-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                      {excludeRegexError}
                    </p>
                  )}
                </div>
              </div>

              {/* 剧集组 */}
              {mediaType !== '电影' && (
                <div>
                  <Label htmlFor={`${formId}-episode-group`}>剧集组</Label>
                  {episodeGroups.length > 0 ? (
                    <Select
                      id={`${formId}-episode-group`}
                      value={episodeGroup}
                      onValueChange={setEpisodeGroup}
                      options={episodeGroupSelectOptions}
                    />
                  ) : (
                    <Input
                      id={`${formId}-episode-group`}
                      value={episodeGroup}
                      onChange={e => setEpisodeGroup(e.target.value)}
                      placeholder="留空使用默认播出季"
                    />
                  )}
                </div>
              )}

              {/* 自定义识别词 */}
              <div>
                <Label htmlFor={`${formId}-custom-words`}>自定义识别词</Label>
                <Textarea
                  id={`${formId}-custom-words`}
                  rows={2}
                  value={customWords}
                  onChange={e => setCustomWords(e.target.value)}
                  placeholder="每行一条，例如：被替换词 => 替换词"
                  className="mp-privacy"
                />
              </div>

              {/* 综艺专属：衍生内容变体白名单（仅综艺节目展示） */}
              {showVariantSection && (
                <div className="mp-well p-3.5 space-y-3">
                  <label
                    htmlFor={`${formId}-include-variants`}
                    className="flex items-center justify-between gap-3 cursor-pointer select-none"
                  >
                    <div>
                      <div className="text-[13px] font-medium text-[var(--fg-primary)]">包含衍生内容变体</div>
                      <div className="text-xs text-[var(--fg-muted)]">
                        关闭时 L1 严格拦截加更/纯享/花絮，仅追正片
                      </div>
                    </div>
                    <Switch
                      id={`${formId}-include-variants`}
                      checked={includeVariants}
                      onCheckedChange={setIncludeVariants}
                    />
                  </label>

                  <div
                    className={cn(
                      'pt-2 border-t border-[var(--mp-hairline)] space-y-2 transition-opacity',
                      !includeVariants && 'opacity-45 pointer-events-none select-none',
                    )}
                  >
                    <div className="block text-xs font-medium text-[var(--fg-secondary)]">允许的变体类型白名单</div>
                    <div className="flex flex-wrap gap-1.5">
                      {SUBSCRIBE_VARIANT_TYPE_OPTIONS.map(opt => {
                        const active = variantTypes.includes(opt.value)
                        return (
                          <button
                            key={opt.value}
                            type="button"
                            disabled={!includeVariants}
                            onClick={() => toggleVariantType(opt.value)}
                            className={cn(
                              'mp-tile h-7 px-2 rounded-[7px] text-xs inline-flex items-center gap-1 cursor-pointer',
                              active && 'is-selected text-[var(--accent-text)] font-medium',
                            )}
                          >
                            <Check
                              className={cn(
                                'h-3 w-3 shrink-0 transition-opacity',
                                active ? 'opacity-100' : 'opacity-25',
                              )}
                            />
                            <span>{opt.label}</span>
                          </button>
                        )
                      })}
                    </div>
                  </div>
                </div>
              )}

              {/* 低频运维开关：按 IMDb 搜索 / 跳过媒体库检查 */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 items-start">
                <label
                  htmlFor={`${formId}-search-imdb`}
                  className="mp-switch-card px-3 py-2.5 flex items-center justify-between gap-2.5 cursor-pointer select-none"
                >
                  <div className="min-w-0">
                    <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-snug">按 IMDb 编号搜索</div>
                    <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-snug">
                      优先使用 IMDb ID 精准检索
                    </div>
                  </div>
                  <Switch
                    id={`${formId}-search-imdb`}
                    checked={searchImdbId}
                    onCheckedChange={setSearchImdbId}
                  />
                </label>

                <label
                  htmlFor={`${formId}-skip-library`}
                  className="mp-switch-card px-3 py-2.5 flex items-center justify-between gap-2.5 cursor-pointer select-none"
                >
                  <div className="min-w-0">
                    <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-snug">跳过媒体库检查</div>
                    <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-snug">
                      仅依据订阅记录判定缺集状态
                    </div>
                  </div>
                  <Switch
                    id={`${formId}-skip-library`}
                    checked={skipLibraryCheck}
                    onCheckedChange={setSkipLibraryCheck}
                  />
                </label>
              </div>
            </div>
          ) : (
            /* ==================== 多版本 Tab（单一无边框 mp-well 分区 + 紧凑规则组 Combobox + 确认防误删） ==================== */
            <div key="sub-tab-versions" className="space-y-3.5 mp-anim-tab-in">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-1.5">
                  <Layers className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                  <span className="text-xs font-semibold text-[var(--fg-primary)]">多版本独立规则</span>
                  {versionRules.length > 0 && <Badge tone="accent">{versionRules.length} 个版本</Badge>}
                </div>
                <Button type="button" size="xs" variant="secondary" onClick={addVersionRuleCard}>
                  <Plus className="h-3 w-3" />
                  新增版本
                </Button>
              </div>

              {versionRules.length === 0 ? (
                <div className="mp-well p-4 text-xs text-[var(--fg-muted)] leading-5">
                  当前为单版本监控；点击右上角「新增版本」可为同一作品并行追更多个版本（如 4K HDR 收藏 + 1080p 追更）。
                </div>
              ) : (
                <div className="space-y-3">
                  {versionRules.map((rule, idx) => {
                    const vid = rule.version_id || rule.id || `v-${idx + 1}`
                    const isHighlighted = Boolean(highlightVersionId && highlightVersionId === vid)
                    const ruleGroups = Array.isArray(rule.filter_groups) ? rule.filter_groups : []
                    const isEnabled = rule.enabled !== false
                    const verReleaseGroupError = versionReleaseGroupErrors[idx] ?? null
                    return (
                      <div
                        key={vid}
                        className={cn(
                          'mp-well p-3.5 space-y-3 transition-opacity',
                          !isEnabled && 'opacity-70',
                          isHighlighted && 'ring-2 ring-[var(--accent-primary)]/45',
                        )}
                      >
                        {/* 顶栏：序号 + 版本名 + 独立洗版/启用/复制/删除 */}
                        <div className="flex items-center justify-between gap-2 flex-wrap">
                          <div className="flex items-center gap-2 flex-1 min-w-[160px]">
                            <span className="h-6 px-1.5 rounded bg-[var(--tile-bg)] text-[11px] font-medium text-[var(--fg-muted)] inline-flex items-center tabular-nums shrink-0">
                              #{idx + 1}
                            </span>
                            <Input
                              aria-label={`版本 ${idx + 1} 名称`}
                              value={rule.name}
                              onChange={e => updateVersionRule(idx, { name: e.target.value })}
                              placeholder={`版本 ${idx + 1}（如 4K 收藏）`}
                              className="h-8 text-xs font-medium"
                            />
                          </div>
                          <div className="flex items-center gap-2.5 shrink-0">
                            <label
                              htmlFor={`${formId}-ver-${vid}-best-version`}
                              className="inline-flex items-center gap-1.5 text-[11px] text-[var(--fg-secondary)] cursor-pointer select-none"
                            >
                              <span>独立洗版</span>
                              <Switch
                                id={`${formId}-ver-${vid}-best-version`}
                                checked={Boolean(rule.best_version)}
                                onCheckedChange={checked => updateVersionRule(idx, { best_version: checked })}
                              />
                            </label>
                            <label
                              htmlFor={`${formId}-ver-${vid}-enabled`}
                              className="inline-flex items-center gap-1.5 text-[11px] text-[var(--fg-secondary)] cursor-pointer select-none"
                            >
                              <span>启用</span>
                              <Switch
                                id={`${formId}-ver-${vid}-enabled`}
                                checked={isEnabled}
                                onCheckedChange={checked => updateVersionRule(idx, { enabled: checked })}
                              />
                            </label>
                            <div className="flex items-center gap-0.5 pl-1 border-l border-[var(--border-subtle)]">
                              <button
                                type="button"
                                title="复制此版本"
                                aria-label={`复制版本 ${rule.name || idx + 1}`}
                                onClick={() => duplicateVersionRuleCard(idx)}
                                className="mp-touch-target h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors"
                              >
                                <Copy className="h-3.5 w-3.5" />
                              </button>
                              <button
                                type="button"
                                title="移除此版本"
                                aria-label={`移除版本 ${rule.name || idx + 1}`}
                                onClick={() => setPendingRemoveVersionIndex(idx)}
                                className="mp-touch-target h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--status-err-soft)] hover:text-[var(--status-err)] cursor-pointer transition-colors"
                              >
                                <Trash2 className="h-3.5 w-3.5" />
                              </button>
                            </div>
                          </div>
                        </div>

                        {/* 中部两列：制作组正则 + 独立保存路径（带目录浏览按钮） */}
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                          <div>
                            <Label htmlFor={`${formId}-ver-${vid}-release-group`} className="text-[11px]">
                              制作组 / 字幕组正则
                            </Label>
                            <Input
                              id={`${formId}-ver-${vid}-release-group`}
                              value={rule.release_group || ''}
                              aria-invalid={Boolean(verReleaseGroupError)}
                              aria-describedby={verReleaseGroupError ? `${formId}-ver-${vid}-release-group-error` : undefined}
                              onChange={e => updateVersionRule(idx, { release_group: e.target.value })}
                              placeholder="留空不限，如 ANi|FRDS|绿茶字幕组"
                              className={cn(
                                'h-8 text-xs mp-privacy',
                                verReleaseGroupError &&
                                  'border-[var(--status-err)] hover:border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/30',
                              )}
                            />
                            {verReleaseGroupError && (
                              <p
                                id={`${formId}-ver-${vid}-release-group-error`}
                                role="alert"
                                className="mt-1 text-[11px] text-[var(--status-err)]"
                              >
                                {verReleaseGroupError}
                              </p>
                            )}
                          </div>
                          <div>
                            <Label htmlFor={`${formId}-ver-${vid}-save-path`} className="text-[11px]">
                              独立保存路径
                            </Label>
                            <div className="flex items-center gap-1.5">
                              <Input
                                id={`${formId}-ver-${vid}-save-path`}
                                value={rule.save_path || ''}
                                onChange={e => updateVersionRule(idx, { save_path: e.target.value || null })}
                                placeholder="留空继承主订阅路径"
                                className="h-8 text-xs font-mono flex-1 min-w-0 mp-privacy"
                              />
                              <Button
                                type="button"
                                size="icon"
                                variant="secondary"
                                title="浏览选择目录"
                                aria-label={`为版本 ${rule.name || idx + 1} 选择保存路径`}
                                onClick={() => {
                                  setVersionPathPickerIndex(idx)
                                  setPathPickerOpen(true)
                                }}
                                className="h-8 w-8 shrink-0"
                              >
                                <Folder className="h-3.5 w-3.5" />
                              </Button>
                            </div>
                          </div>
                        </div>

                        {/* 紧凑可搜索过滤规则组 Combobox（与主表单规则组交互完全一致） */}
                        <div className="space-y-1.5 pt-0.5">
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-[11px] font-medium text-[var(--fg-secondary)]">过滤规则组</span>
                            <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                              {ruleGroups.length > 0
                                ? `已选 ${ruleGroups.length} 组（按顺位匹配）`
                                : '未选则继承主订阅规则'}
                            </span>
                          </div>
                          <FilterGroupCombobox
                            compact
                            value={ruleGroups}
                            onChange={nextGroups => updateVersionRule(idx, { filter_groups: nextGroups })}
                            allProfileNames={allProfileNames}
                            ariaLabel={`为版本 ${rule.name || idx + 1} 选择过滤规则组`}
                            emptyPlaceholder="留空继承主订阅规则"
                            clearTitle="清空此版本规则组（恢复继承主订阅规则）"
                            clearAriaLabel={`清空版本 ${rule.name || idx + 1} 规则组`}
                            footerEmptyText="留空继承主订阅规则"
                            emptyStateText="暂无可选规则组，将继承主订阅规则"
                          />
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}
        </DialogBody>

        {/* 底栏：左红「取消订阅」（编辑态）+ 右「取消」「确认订阅/保存修改」（移动端叠加底部安全区） */}
        <DialogFooter className="justify-between px-5 py-3 max-sm:pb-[calc(12px+var(--safe-bottom))]">
          <div>
            {isEdit && (
              <Button
                variant="danger"
                size="sm"
                loading={deleteMut.isPending}
                disabled={saveMut.isPending}
                onClick={() => setDeleteConfirmOpen(true)}
              >
                <Trash2 className="h-3.5 w-3.5" />
                取消订阅
              </Button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button variant="ghost" size="sm" onClick={() => handleDialogOpenChange(false)}>
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={saveMut.isPending}
              disabled={deleteMut.isPending}
              onClick={handleSubmit}
            >
              {defaultConfigMode ? '保存默认规则' : isEdit ? '保存修改' : '确认订阅'}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>

      {/* 保存路径实时目录浏览器（本地存储 / 115 网盘，主订阅与多版本独立路径共用） */}
      <StoragePathPickerDialog
        open={pathPickerOpen}
        onOpenChange={next => {
          setPathPickerOpen(next)
          if (!next) setVersionPathPickerIndex(null)
        }}
        storage={targetStorage || 'local'}
        initialPath={
          versionPathPickerIndex !== null
            ? versionRules[versionPathPickerIndex]?.save_path || savePath || '/'
            : savePath || '/'
        }
        storageOptions={[
          { value: 'local', label: '本地存储' },
          { value: 'u115', label: '115 网盘' },
        ]}
        presets={directoryOptions.map(d => ({
          value: d.value,
          label: d.label,
          storage: d.storage || 'local',
        }))}
        title={versionPathPickerIndex !== null ? '选择版本独立保存路径' : '选择保存路径'}
        description="浏览本地存储或 115 网盘目录，单击选中文件夹，双击进入下级目录。"
        allowClear
        onSelect={({ path: pickedPath }) => {
          if (versionPathPickerIndex !== null) {
            updateVersionRule(versionPathPickerIndex, { save_path: pickedPath.trim() || null })
            setVersionPathPickerIndex(null)
            return
          }
          setSavePath(pickedPath)
          if (pickedPath.trim()) {
            setRecentSavePaths(recordRecentSavePath(pickedPath))
          }
        }}
      />

      {/* 脏态离开防丢确认 */}
      <ConfirmDialog
        open={discardConfirmOpen}
        onOpenChange={setDiscardConfirmOpen}
        title="放弃未保存的修改？"
        description="当前表单包含尚未保存的改动，关闭后这些修改将会丢失。"
        confirmText="放弃修改"
        cancelText="继续编辑"
        tone="danger"
        onConfirm={() => {
          setDiscardConfirmOpen(false)
          onOpenChange(false)
        }}
      />

      {/* 多版本规则防误删确认 */}
      <ConfirmDialog
        open={pendingRemoveVersionIndex !== null}
        onOpenChange={nextOpen => {
          if (!nextOpen) setPendingRemoveVersionIndex(null)
        }}
        title="移除版本规则？"
        description={
          pendingRemoveVersion
            ? `确认移除版本「${pendingRemoveVersion.name || `版本 ${(pendingRemoveVersionIndex ?? 0) + 1}`}」？保存修改后将正式生效。`
            : '确认移除该版本规则？'
        }
        confirmText="移除版本"
        cancelText="取消"
        tone="danger"
        onConfirm={() => {
          if (pendingRemoveVersionIndex !== null) {
            removeVersionRuleCard(pendingRemoveVersionIndex)
            setPendingRemoveVersionIndex(null)
          }
        }}
      />

      {/* 取消订阅高危二次确认弹窗（迁移至设计系统 DangerConfirmDialog） */}
      <DangerConfirmDialog
        open={deleteConfirmOpen}
        onOpenChange={setDeleteConfirmOpen}
        title="确认取消订阅"
        description={`确认取消订阅「${effectiveTitle}」？`}
        impacts={[
          '停止该影片的自动追踪与下载',
          '不会删除媒体库和下载器中已有文件',
        ]}
        confirmText="确认取消订阅"
        cancelText="取消"
        loading={deleteMut.isPending}
        onConfirm={() => deleteMut.mutate()}
      />
    </>
  )
}
