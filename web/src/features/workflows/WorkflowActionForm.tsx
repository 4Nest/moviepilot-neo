import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Check, ChevronDown, Code2, Search, X } from 'lucide-react'
import { Input, Label, NumberInput, Popover, PopoverContent, PopoverTrigger, Select, StatusDot, Switch, Textarea, cn } from '@/design-system'
import { api } from '@/lib/api/client'
import type { PluginInfo, SiteItem } from '@/lib/api/types'

interface NamedOption {
  value: string
  label: string
}

interface MultiSelectOption {
  value: string
  label: string
  meta?: string
  group?: string
  badge?: string
  status?: 'ok' | 'idle'
  muted?: boolean
}

interface QuickGroupPreset {
  label: string
  values: string[]
}

const RANKING_PRESETS: NamedOption[] = [
  { value: 'recommend/tmdb_trending', label: 'TMDB 流行趋势' },
  { value: 'recommend/tmdb_movies', label: 'TMDB 热门电影' },
  { value: 'recommend/tmdb_tvs', label: 'TMDB 热门剧集' },
  { value: 'recommend/douban_movie_hot', label: '豆瓣热门电影' },
  { value: 'recommend/douban_tv_hot', label: '豆瓣热门剧集' },
  { value: 'recommend/douban_tv_animation', label: '豆瓣热门动画' },
  { value: 'recommend/bangumi_calendar', label: 'Bangumi 每日放送' },
]

function unwrapSettingList(res: unknown): any[] {
  if (Array.isArray(res)) return res
  if (res && typeof res === 'object') {
    const obj = res as Record<string, any>
    if (Array.isArray(obj.data?.value)) return obj.data.value
    if (Array.isArray(obj.data)) return obj.data
    if (Array.isArray(obj.value)) return obj.value
  }
  return []
}

const KNOWN_ACTION_TYPES = new Set<string>([
  'FetchRssAction',
  'FetchTorrentsAction',
  'FilterTorrentsAction',
  'AddDownloadAction',
  'AddSubscribeAction',
  'FetchMediasAction',
  'FilterMediasAction',
  'FetchDownloadsAction',
  'ScanFileAction',
  'ScrapeFileAction',
  'TransferFileAction',
  'SendMessageAction',
  'SendEventAction',
  'InvokePluginAction',
  'NoteAction',
])

function validateJsonObjectText(raw: string, objectOnlyMsg: string): {
  valid: boolean
  parsed?: Record<string, any>
  error: string | null
} {
  const trimmed = raw.trim()
  if (!trimmed) {
    return { valid: true, parsed: {}, error: null }
  }
  try {
    const parsed = JSON.parse(trimmed)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { valid: false, error: objectOnlyMsg }
    }
    return { valid: true, parsed: parsed as Record<string, any>, error: null }
  } catch (err) {
    const detail = err instanceof Error ? err.message : ''
    return {
      valid: false,
      error: detail ? `JSON 语法有误：${detail}` : 'JSON 语法有误，请检查引号、逗号或括号匹配',
    }
  }
}

function stringifyJsonObject(val: unknown): string {
  const obj = val && typeof val === 'object' && !Array.isArray(val) ? val : {}
  return JSON.stringify(obj, null, 2)
}

function normalizeActionType(raw: string): string {
  const s = (raw || '').trim()
  const lower = s.toLowerCase()
  const aliases: Record<string, string> = {
    fetch_rss: 'FetchRssAction',
    fetchrssaction: 'FetchRssAction',
    fetch_torrents: 'FetchTorrentsAction',
    fetchtorrentsaction: 'FetchTorrentsAction',
    filter_torrents: 'FilterTorrentsAction',
    filtertorrentsaction: 'FilterTorrentsAction',
    add_download: 'AddDownloadAction',
    adddownloadaction: 'AddDownloadAction',
    add_subscribe: 'AddSubscribeAction',
    addsubscribeaction: 'AddSubscribeAction',
    fetch_medias: 'FetchMediasAction',
    fetchmediasaction: 'FetchMediasAction',
    filter_medias: 'FilterMediasAction',
    filtermediasaction: 'FilterMediasAction',
    fetch_downloads: 'FetchDownloadsAction',
    fetchdownloadsaction: 'FetchDownloadsAction',
    scan_file: 'ScanFileAction',
    scanfileaction: 'ScanFileAction',
    scrape_file: 'ScrapeFileAction',
    scrapefileaction: 'ScrapeFileAction',
    transfer_file: 'TransferFileAction',
    transferfileaction: 'TransferFileAction',
    send_message: 'SendMessageAction',
    sendmessageaction: 'SendMessageAction',
    send_event: 'SendEventAction',
    sendeventaction: 'SendEventAction',
    invoke_plugin: 'InvokePluginAction',
    invokepluginaction: 'InvokePluginAction',
    note: 'NoteAction',
    noteaction: 'NoteAction',
  }
  return aliases[lower] || s
}

/**
 * 紧凑可搜索多选 Combobox（复用订阅弹窗同款交互词汇）：
 * - 收敛大量选项（如 20+ 站点、多规则组）为单行字段框，杜绝窄侧栏中的锯齿胶囊墙；
 * - 支持实时搜索、分组呈现、一键分组快选（如仅 PT / 仅公开站）与单个/批量清空。
 */
function CompactMultiCombobox({
  label,
  options,
  selected,
  onChange,
  placeholder = '留空不限',
  searchPlaceholder = '搜索选项...',
  emptyHint = '暂无可选项',
  unit = '项',
  ordered = false,
  quickPresets,
  maxVisibleTags = 3,
}: {
  label: string
  options: MultiSelectOption[]
  selected: string[]
  onChange: (next: string[]) => void
  placeholder?: string
  searchPlaceholder?: string
  emptyHint?: string
  unit?: string
  ordered?: boolean
  quickPresets?: QuickGroupPreset[]
  maxVisibleTags?: number
}) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')

  const optionMap = useMemo(() => {
    const map = new Map<string, MultiSelectOption>()
    for (const opt of options) map.set(opt.value, opt)
    return map
  }, [options])

  const selectedSet = useMemo(() => new Set(selected), [selected])

  const filteredOptions = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return options
    return options.filter(
      opt =>
        opt.label.toLowerCase().includes(q) ||
        (opt.meta && opt.meta.toLowerCase().includes(q)) ||
        (opt.group && opt.group.toLowerCase().includes(q)),
    )
  }, [options, query])

  const groupedOptions = useMemo(() => {
    const groups: Array<{ name: string; items: MultiSelectOption[] }> = []
    const indexByName = new Map<string, number>()
    for (const opt of filteredOptions) {
      const g = opt.group || ''
      let idx = indexByName.get(g)
      if (idx === undefined) {
        idx = groups.length
        indexByName.set(g, idx)
        groups.push({ name: g, items: [] })
      }
      groups[idx].items.push(opt)
    }
    return groups
  }, [filteredOptions])

  const toggleValue = (val: string) => {
    if (selectedSet.has(val)) {
      onChange(selected.filter(v => v !== val))
    } else {
      onChange([...selected, val])
    }
  }

  const visibleSelected = selected.slice(0, maxVisibleTags)
  const overflowCount = Math.max(0, selected.length - visibleSelected.length)

  if (options.length === 0) {
    return (
      <div className="space-y-1.5">
        <div className="block text-xs font-medium text-[var(--fg-secondary)]">{label}</div>
        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--surface-recessed)]/55 px-3 py-2 text-xs text-[var(--fg-muted)]">
          {emptyHint}
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <div className="block text-xs font-medium text-[var(--fg-secondary)]">{label}</div>
        <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
          {selected.length > 0 ? `已选 ${selected.length}/${options.length}` : `共 ${options.length} ${unit}`}
        </span>
      </div>

      <Popover
        open={open}
        onOpenChange={nextOpen => {
          setOpen(nextOpen)
          if (!nextOpen) setQuery('')
        }}
      >
        <div className="min-h-[36px] w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus-within:border-[var(--accent-primary)] focus-within:ring-2 focus-within:ring-[var(--accent-primary)]/30 flex items-center gap-1 pr-1.5 transition-colors">
          <PopoverTrigger asChild>
            <button
              type="button"
              role="combobox"
              aria-expanded={open}
              aria-label={label}
              className="min-h-[34px] flex-1 min-w-0 px-2.5 py-1.5 flex items-center justify-between gap-2 text-left bg-transparent border-0 outline-none cursor-pointer"
            >
              <span className="flex flex-wrap items-center gap-1 flex-1 min-w-0">
                {selected.length === 0 ? (
                  <span className="text-xs text-[var(--fg-muted)] truncate">{placeholder}</span>
                ) : (
                  <>
                    {visibleSelected.map((val, idx) => {
                      const opt = optionMap.get(val)
                      const text = opt?.label || val
                      return (
                        <span
                          key={val}
                          className="inline-flex items-center gap-1 h-[22px] px-2 rounded-md text-[11px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] max-w-full"
                        >
                          {ordered && <span className="text-[11px] tabular-nums opacity-80">{idx + 1}.</span>}
                          <span className="truncate">{text}</span>
                        </span>
                      )
                    })}
                    {overflowCount > 0 && (
                      <span className="inline-flex items-center h-[22px] px-1.5 rounded-md text-[11px] tabular-nums bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                        +{overflowCount}
                      </span>
                    )}
                  </>
                )}
              </span>

              <ChevronDown
                className={cn(
                  'h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0 transition-transform duration-150',
                  open && 'rotate-180',
                )}
              />
            </button>
          </PopoverTrigger>

          {selected.length > 0 && (
            <button
              type="button"
              title={`清空${label}`}
              aria-label={`清空${label}`}
              onClick={() => onChange([])}
              className="h-6 w-6 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center cursor-pointer shrink-0 transition-colors"
            >
              <X className="h-3 w-3" />
            </button>
          )}
        </div>

        <PopoverContent
          align="start"
          className="w-[var(--radix-popover-trigger-width)] min-w-[272px] p-2 space-y-2"
        >
          {options.length > 5 && (
            <div className="relative">
              <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
              <Input
                value={query}
                onChange={e => setQuery(e.target.value)}
                placeholder={searchPlaceholder}
                className="pl-8 h-8 text-xs"
              />
            </div>
          )}

          {/* 快捷分组与批量切换 */}
          {options.length > 3 && (
            <div className="flex flex-wrap items-center gap-1 px-0.5">
              <button
                type="button"
                onClick={() => onChange(options.map(o => o.value))}
                className="px-2 py-0.5 rounded-md text-[11px] font-medium bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
              >
                全选
              </button>
              {quickPresets?.map(preset => (
                <button
                  key={preset.label}
                  type="button"
                  onClick={() => onChange(preset.values)}
                  className="px-2 py-0.5 rounded-md text-[11px] font-medium bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                >
                  {preset.label}
                </button>
              ))}
              {selected.length > 0 && (
                <button
                  type="button"
                  onClick={() => onChange([])}
                  className="ml-auto px-1.5 py-0.5 rounded-md text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                >
                  清空
                </button>
              )}
            </div>
          )}

          {/* 选项滚动列表 */}
          <div className="max-h-56 overflow-y-auto space-y-0.5 pr-0.5">
            {filteredOptions.length === 0 ? (
              <div className="py-4 text-center text-xs text-[var(--fg-muted)]">无匹配选项</div>
            ) : (
              groupedOptions.map(group => (
                <div key={group.name || '__default__'} className="space-y-0.5">
                  {group.name && (
                    <div className="px-2 pt-1.5 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)] flex items-center justify-between">
                      <span>{group.name}</span>
                      <span className="tabular-nums">{group.items.length}</span>
                    </div>
                  )}
                  {group.items.map(opt => {
                    const orderIdx = selected.indexOf(opt.value)
                    const active = orderIdx >= 0
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => toggleValue(opt.value)}
                        className={cn(
                          'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                          active
                            ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                            : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          opt.muted && !active && 'opacity-65',
                        )}
                      >
                        <span className="inline-flex items-center gap-2 min-w-0">
                          <span
                            className={cn(
                              'h-4 w-4 rounded-[4px] border inline-flex items-center justify-center shrink-0 transition-colors',
                              active
                                ? 'bg-[var(--accent-primary)] border-transparent text-white'
                                : 'border-[var(--border-strong)] bg-[var(--field-bg)]',
                            )}
                          >
                            {active && <Check className="h-3 w-3 stroke-[2.5]" />}
                          </span>
                          {opt.status && <StatusDot status={opt.status} />}
                          <span className="truncate">{opt.label}</span>
                          {opt.badge && (
                            <span className="px-1.5 py-0.5 rounded text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-muted)] shrink-0">
                              {opt.badge}
                            </span>
                          )}
                        </span>
                        <span className="inline-flex items-center gap-1.5 shrink-0">
                          {opt.meta && (
                            <span className="text-[11px] text-[var(--fg-muted)] max-w-[110px] truncate">
                              {opt.meta}
                            </span>
                          )}
                          {ordered && active && (
                            <span className="text-[11px] px-1.5 py-0.5 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-text)] font-semibold tabular-nums">
                              #{orderIdx + 1}
                            </span>
                          )}
                        </span>
                      </button>
                    )
                  })}
                </div>
              ))
            )}
          </div>

          <div className="pt-1.5 border-t border-[var(--border-subtle)] flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
            <span>{selected.length > 0 ? `已选 ${selected.length} ${unit}` : placeholder}</span>
            <button
              type="button"
              onClick={() => setOpen(false)}
              className="px-2 py-0.5 rounded-md bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium cursor-pointer"
            >
              完成
            </button>
          </div>
        </PopoverContent>
      </Popover>
    </div>
  )
}

function SwitchGroup({ children }: { children: ReactNode }) {
  return (
    <div className="rounded-xl border border-[var(--border-subtle)] bg-[var(--surface-recessed)]/55 divide-y divide-[var(--border-subtle)]/70 overflow-hidden">
      {children}
    </div>
  )
}

function SwitchRow({
  label,
  hint,
  checked,
  onChange,
  standalone = false,
}: {
  label: string
  hint?: string
  checked: boolean
  onChange: (checked: boolean) => void
  standalone?: boolean
}) {
  return (
    <div
      className={cn(
        'px-3 py-2.5 flex items-center justify-between gap-3',
        standalone && 'rounded-xl border border-[var(--border-subtle)] bg-[var(--surface-recessed)]/55',
      )}
    >
      <div className="min-w-0">
        <div className="text-xs font-medium text-[var(--fg-primary)]">{label}</div>
        {hint && <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-4">{hint}</div>}
      </div>
      <Switch checked={checked} onCheckedChange={onChange} className="shrink-0" />
    </div>
  )
}

export interface WorkflowActionJsonDraft {
  plugin?: string
  advanced?: string
}

export interface WorkflowActionFormProps {
  nodeId: string
  actionType: string
  params: Record<string, any>
  onChange: (nextParams: Record<string, any>) => void
  onJsonErrorChange?: (nodeId: string, error: string | null) => void
  invalidDraft?: WorkflowActionJsonDraft
  onInvalidDraftChange?: (nodeId: string, draft: WorkflowActionJsonDraft | null) => void
}

/**
 * 工作流节点可视化参数编辑器：
 * 为 15 种内置工作流动作提供动态拉取业务实体的结构化表单，并为全部动作提供真实可用的高级参数 JSON 编辑器。
 */
export function WorkflowActionForm({
  nodeId,
  actionType,
  params,
  onChange,
  onJsonErrorChange,
  invalidDraft,
  onInvalidDraftChange,
}: WorkflowActionFormProps) {
  const idPrefix = useId()
  const canonicalType = normalizeActionType(actionType)
  const isKnownAction = KNOWN_ACTION_TYPES.has(canonicalType)

  const serializedPluginParams = useMemo(() => stringifyJsonObject(params?.action_params), [params?.action_params])
  const serializedAllParams = useMemo(() => stringifyJsonObject(params), [params])

  const [pluginParamsDraft, setPluginParamsDraft] = useState<string>(() =>
    invalidDraft?.plugin !== undefined ? invalidDraft.plugin : serializedPluginParams,
  )
  const [pluginParamsError, setPluginParamsError] = useState<string | null>(() => {
    if (invalidDraft?.plugin !== undefined) {
      return validateJsonObjectText(invalidDraft.plugin, '动作入参必须是 JSON 对象（以 { } 包裹）').error
    }
    return null
  })

  const [advancedOpen, setAdvancedOpen] = useState<boolean>(() => !isKnownAction || invalidDraft?.advanced !== undefined)
  const [advancedJsonDraft, setAdvancedJsonDraft] = useState<string>(() =>
    invalidDraft?.advanced !== undefined ? invalidDraft.advanced : serializedAllParams,
  )
  const [advancedJsonError, setAdvancedJsonError] = useState<string | null>(() => {
    if (invalidDraft?.advanced !== undefined) {
      return validateJsonObjectText(invalidDraft.advanced, '节点参数必须是 JSON 对象（以 { } 包裹）').error
    }
    return null
  })

  const lastNodeIdRef = useRef(nodeId)
  const lastCommittedPluginJsonRef = useRef(serializedPluginParams)
  const lastCommittedAllJsonRef = useRef(serializedAllParams)

  // 切换节点时重新初始化两个 JSON 草稿（若父级保留了该节点的非法草稿则恢复回显，避免切节点丢草稿）
  useEffect(() => {
    if (lastNodeIdRef.current === nodeId) return
    lastNodeIdRef.current = nodeId
    lastCommittedPluginJsonRef.current = serializedPluginParams
    lastCommittedAllJsonRef.current = serializedAllParams

    const nextPluginDraft = invalidDraft?.plugin !== undefined ? invalidDraft.plugin : serializedPluginParams
    setPluginParamsDraft(nextPluginDraft)
    setPluginParamsError(
      invalidDraft?.plugin !== undefined
        ? validateJsonObjectText(invalidDraft.plugin, '动作入参必须是 JSON 对象（以 { } 包裹）').error
        : null,
    )

    const nextAdvDraft = invalidDraft?.advanced !== undefined ? invalidDraft.advanced : serializedAllParams
    setAdvancedJsonDraft(nextAdvDraft)
    setAdvancedJsonError(
      invalidDraft?.advanced !== undefined
        ? validateJsonObjectText(invalidDraft.advanced, '节点参数必须是 JSON 对象（以 { } 包裹）').error
        : null,
    )
    setAdvancedOpen(!isKnownAction || invalidDraft?.advanced !== undefined)
  }, [invalidDraft?.advanced, invalidDraft?.plugin, isKnownAction, nodeId, serializedAllParams, serializedPluginParams])

  // 仅当 action_params 从外部真正变化（如 Undo/Redo 或高级 JSON 联动）时同步插件入参草稿；
  // 绝不因同节点其他字段（如 plugin_id / action_id）变更而重置用户正在编写的草稿。
  useEffect(() => {
    if (serializedPluginParams === lastCommittedPluginJsonRef.current) return
    lastCommittedPluginJsonRef.current = serializedPluginParams
    setPluginParamsDraft(serializedPluginParams)
    setPluginParamsError(null)
  }, [serializedPluginParams])

  // 仅当整体 params 从外部（上方表单字段 / Undo / Redo）真正变化且当前高级 JSON 无语法错误时同步草稿
  useEffect(() => {
    if (serializedAllParams === lastCommittedAllJsonRef.current) return
    lastCommittedAllJsonRef.current = serializedAllParams
    if (!advancedJsonError) {
      setAdvancedJsonDraft(serializedAllParams)
    }
  }, [serializedAllParams, advancedJsonError])

  // 将当前节点的 JSON 校验错误透传给画布编辑器
  useEffect(() => {
    const activePluginErr = canonicalType === 'InvokePluginAction' ? pluginParamsError : null
    const combined = activePluginErr || advancedJsonError || null
    onJsonErrorChange?.(nodeId, combined)
  }, [advancedJsonError, canonicalType, nodeId, onJsonErrorChange, pluginParamsError])

  const emitInvalidDraft = (nextPluginErr: string | null, nextPluginText: string, nextAdvErr: string | null, nextAdvText: string) => {
    const draft: WorkflowActionJsonDraft = {}
    if (canonicalType === 'InvokePluginAction' && nextPluginErr) {
      draft.plugin = nextPluginText
    }
    if (nextAdvErr) {
      draft.advanced = nextAdvText
    }
    onInvalidDraftChange?.(nodeId, Object.keys(draft).length > 0 ? draft : null)
  }

  const handlePluginParamsChange = (nextText: string) => {
    setPluginParamsDraft(nextText)
    const result = validateJsonObjectText(nextText, '动作入参必须是 JSON 对象（以 { } 包裹）')
    setPluginParamsError(result.error)
    emitInvalidDraft(result.error, nextText, advancedJsonError, advancedJsonDraft)
    if (result.valid && result.parsed) {
      const nextParams = { ...(params || {}), action_params: result.parsed }
      lastCommittedPluginJsonRef.current = stringifyJsonObject(result.parsed)
      lastCommittedAllJsonRef.current = stringifyJsonObject(nextParams)
      if (!advancedJsonError) {
        setAdvancedJsonDraft(lastCommittedAllJsonRef.current)
      }
      onChange(nextParams)
    }
  }

  const handleAdvancedJsonChange = (nextText: string) => {
    setAdvancedJsonDraft(nextText)
    const result = validateJsonObjectText(nextText, '节点参数必须是 JSON 对象（以 { } 包裹）')
    setAdvancedJsonError(result.error)
    emitInvalidDraft(pluginParamsError, pluginParamsDraft, result.error, nextText)
    if (result.valid && result.parsed) {
      lastCommittedAllJsonRef.current = stringifyJsonObject(result.parsed)
      if (canonicalType === 'InvokePluginAction') {
        const syncedPlugin = stringifyJsonObject(result.parsed.action_params)
        lastCommittedPluginJsonRef.current = syncedPlugin
        if (!pluginParamsError) {
          setPluginParamsDraft(syncedPlugin)
        }
      }
      onChange(result.parsed)
    }
  }

  // 按需动态拉取站点、过滤规则组、下载器、存储、通知渠道、插件列表
  const needSites = canonicalType === 'FetchTorrentsAction'
  const needRules = canonicalType === 'FilterTorrentsAction' || canonicalType === 'AddSubscribeAction'
  const needDownloaders = canonicalType === 'AddDownloadAction' || canonicalType === 'FetchDownloadsAction'
  const needStorages = canonicalType === 'ScanFileAction' || canonicalType === 'ScrapeFileAction'
  const needChannels = canonicalType === 'SendMessageAction'
  const needPlugins = canonicalType === 'InvokePluginAction'

  const sitesQ = useQuery({
    queryKey: ['workflow', 'form', 'sites'],
    queryFn: async () => {
      const res = await api.get<SiteItem[]>('site/').catch(() => [])
      return Array.isArray(res) ? res : []
    },
    enabled: needSites,
    staleTime: 60_000,
  })

  const rulesQ = useQuery({
    queryKey: ['workflow', 'form', 'rules'],
    queryFn: async () => {
      const res = await api.get('system/setting/StructuredFilterProfiles').catch(() => null)
      return unwrapSettingList(res)
        .map((item): MultiSelectOption | null => {
          const name = String(item?.name || '').trim()
          if (!name) return null
          const isPreFilter = Boolean(item?.is_pre_filter)
          const category = String(item?.category || '').trim()
          const mediaType = String(item?.media_type || '').trim()
          return {
            value: name,
            label: name,
            group: isPreFilter ? '全局前置门禁' : '分类过滤规则组',
            badge: isPreFilter ? '前置' : undefined,
            meta: !isPreFilter ? category || mediaType || undefined : undefined,
          }
        })
        .filter((item): item is MultiSelectOption => item !== null)
    },
    enabled: needRules,
    staleTime: 60_000,
  })

  const downloadersQ = useQuery({
    queryKey: ['workflow', 'form', 'downloaders'],
    queryFn: async () => {
      const res = await api.get<any>('download/clients').catch(() => [])
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list
        .map((d: any) => String(d?.name || '').trim())
        .filter(Boolean) as string[]
    },
    enabled: needDownloaders,
    staleTime: 60_000,
  })

  const storagesQ = useQuery({
    queryKey: ['workflow', 'form', 'storages'],
    queryFn: async () => {
      const res = await api.get('system/setting/Storages').catch(() => null)
      const list = unwrapSettingList(res)
      const out: NamedOption[] = []
      const seen = new Set<string>()
      for (const st of list) {
        const val = String(st?.type || '').trim()
        if (!val || seen.has(val)) continue
        seen.add(val)
        out.push({ value: val, label: String(st?.name || val).trim() })
      }
      if (!seen.has('local')) out.unshift({ value: 'local', label: '本地存储' })
      if (!seen.has('u115')) out.push({ value: 'u115', label: '115 网盘' })
      return out
    },
    enabled: needStorages,
    staleTime: 60_000,
  })

  const channelsQ = useQuery({
    queryKey: ['workflow', 'form', 'notifications'],
    queryFn: async () => {
      const res = await api.get('system/setting/Notifications').catch(() => null)
      return unwrapSettingList(res)
        .map(item => ({
          value: String(item?.name || item?.type || '').trim(),
          label: `${item?.name || item?.type || '通知渠道'}`,
        }))
        .filter(o => o.value)
    },
    enabled: needChannels,
    staleTime: 60_000,
  })

  const pluginsQ = useQuery({
    queryKey: ['workflow', 'form', 'plugins'],
    queryFn: async () => {
      const res = await api.get<PluginInfo[]>('plugin/installed').catch(() => [])
      return Array.isArray(res) ? res : []
    },
    enabled: needPlugins,
    staleTime: 60_000,
  })

  const patch = (key: string, value: unknown) => {
    onChange({ ...(params || {}), [key]: value })
  }

  const downloaderOptions: NamedOption[] = [
    { value: '', label: '默认下载器' },
    ...(downloadersQ.data || []).map(name => ({ value: name, label: name })),
  ]
  if (params?.downloader && !downloaderOptions.some(o => o.value === String(params.downloader))) {
    downloaderOptions.push({ value: String(params.downloader), label: `${params.downloader}（自定义）` })
  }

  const renderFields = () => {
    switch (canonicalType) {
      case 'FetchRssAction':
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-rss-url`}>RSS 订阅地址</Label>
              <Input
                id={`${idPrefix}-rss-url`}
                value={String(params?.url ?? '')}
                onChange={e => patch('url', e.target.value)}
                placeholder="https://example.com/rss.xml"
                className="font-mono text-xs mp-privacy"
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label htmlFor={`${idPrefix}-rss-timeout`}>请求超时（秒）</Label>
                <NumberInput
                  id={`${idPrefix}-rss-timeout`}
                  min={1}
                  value={params?.timeout ?? 15}
                  onValueChange={n => patch('timeout', n)}
                />
              </div>
              <div>
                <Label htmlFor={`${idPrefix}-rss-content-type`}>Content-Type（可选）</Label>
                <Input
                  id={`${idPrefix}-rss-content-type`}
                  value={String(params?.content_type ?? '')}
                  onChange={e => patch('content_type', e.target.value || null)}
                  placeholder="application/xml"
                  className="font-mono text-xs"
                />
              </div>
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-rss-ua`}>自定义 User-Agent（可选）</Label>
              <Input
                id={`${idPrefix}-rss-ua`}
                value={String(params?.ua ?? '')}
                onChange={e => patch('ua', e.target.value || null)}
                placeholder="默认使用系统 UA"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-rss-referer`}>Referer（可选）</Label>
              <Input
                id={`${idPrefix}-rss-referer`}
                value={String(params?.referer ?? '')}
                onChange={e => patch('referer', e.target.value || null)}
                placeholder="https://..."
                className="font-mono text-xs"
              />
            </div>
            <SwitchGroup>
              <SwitchRow
                label="仅处理新增资源"
                hint="首次运行建立基线，后续跳过已抓取的历史条目"
                checked={Boolean(params?.only_new)}
                onChange={v => patch('only_new', v)}
              />
              <SwitchRow
                label="自动识别关联媒体"
                hint="按种子标题匹配 TMDB / 豆瓣影视元数据"
                checked={Boolean(params?.match_media)}
                onChange={v => patch('match_media', v)}
              />
              <SwitchRow
                label="使用网络代理"
                hint="通过系统代理访问该 RSS 地址"
                checked={Boolean(params?.proxy)}
                onChange={v => patch('proxy', v)}
              />
            </SwitchGroup>
          </div>
        )

      case 'FetchTorrentsAction': {
        const searchType = String(params?.search_type || 'keyword')
        const selectedSiteIds = Array.isArray(params?.sites) ? params.sites.map(String) : []
        const allSites = sitesQ.data || []
        const ptSites = allSites.filter(s => !s.public)
        const publicSites = allSites.filter(s => Boolean(s.public))
        const hasMixedSiteKinds = ptSites.length > 0 && publicSites.length > 0
        const siteOptions: MultiSelectOption[] = allSites.map(s => ({
          value: String(s.id),
          label: s.name,
          group: hasMixedSiteKinds ? (s.public ? '公开 BT 站' : 'PT 站点') : undefined,
          meta: s.domain || undefined,
          badge: s.is_active === false ? '已停用' : undefined,
          status: s.is_active === false ? 'idle' : 'ok',
          muted: s.is_active === false,
        }))
        const siteQuickPresets: QuickGroupPreset[] = hasMixedSiteKinds
          ? [
              { label: `仅 PT (${ptSites.length})`, values: ptSites.map(s => String(s.id)) },
              { label: `仅公开站 (${publicSites.length})`, values: publicSites.map(s => String(s.id)) },
            ]
          : []
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-torrents-search-type`}>搜索模式</Label>
              <Select
                id={`${idPrefix}-torrents-search-type`}
                value={searchType}
                onValueChange={v => patch('search_type', v)}
                options={[
                  { value: 'keyword', label: '按关键词搜索' },
                  { value: 'media', label: '按上游媒体列表搜索' },
                ]}
              />
            </div>
            {searchType === 'keyword' && (
              <>
                <div>
                  <Label htmlFor={`${idPrefix}-torrents-name`}>搜索关键词 / 官组名</Label>
                  <Input
                    id={`${idPrefix}-torrents-name`}
                    value={String(params?.name ?? '')}
                    onChange={e => patch('name', e.target.value)}
                    placeholder="如：葬送的芙莉莲 或 FRDS"
                  />
                </div>
                <div className="grid grid-cols-3 gap-2">
                  <div>
                    <Label htmlFor={`${idPrefix}-torrents-type`}>媒体类型</Label>
                    <Select
                      id={`${idPrefix}-torrents-type`}
                      value={String(params?.type ?? '')}
                      onValueChange={v => patch('type', v || null)}
                      options={[
                        { value: '', label: '全部' },
                        { value: '电影', label: '电影' },
                        { value: '电视剧', label: '电视剧' },
                      ]}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${idPrefix}-torrents-year`}>年份</Label>
                    <Input
                      id={`${idPrefix}-torrents-year`}
                      value={String(params?.year ?? '')}
                      onChange={e => patch('year', e.target.value || null)}
                      placeholder="2024"
                      className="tabular-nums text-xs"
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${idPrefix}-torrents-season`}>季号</Label>
                    <NumberInput
                      id={`${idPrefix}-torrents-season`}
                      min={0}
                      allowEmpty
                      value={params?.season ?? ''}
                      onValueChange={n => patch('season', n)}
                      onEmpty={() => patch('season', null)}
                      placeholder="不限"
                    />
                  </div>
                </div>
              </>
            )}
            <CompactMultiCombobox
              label="限定搜索站点"
              options={siteOptions}
              selected={selectedSiteIds}
              onChange={next => patch('sites', next.map(Number).filter(Number.isFinite))}
              placeholder="留空则搜索全部已启用站点"
              searchPlaceholder="搜索站点名称或域名..."
              emptyHint="暂无可用站点"
              unit="站"
              quickPresets={siteQuickPresets}
            />
            <SwitchGroup>
              <SwitchRow
                label="仅保留新增资源"
                hint="跳过已抓取历史，仅传递本次新发现"
                checked={Boolean(params?.only_new)}
                onChange={v => patch('only_new', v)}
              />
              <SwitchRow
                label="识别媒体信息"
                hint="按种子标题匹配 TMDB / 豆瓣影视元数据"
                checked={Boolean(params?.match_media)}
                onChange={v => patch('match_media', v)}
              />
            </SwitchGroup>
          </div>
        )
      }

      case 'FilterTorrentsAction': {
        const selectedGroups = Array.isArray(params?.rule_groups) ? params.rule_groups.map(String) : []
        return (
          <div className="space-y-3">
            <CompactMultiCombobox
              label="L1-L3 过滤规则组"
              options={rulesQ.data || []}
              selected={selectedGroups}
              onChange={next => patch('rule_groups', next)}
              placeholder="留空则仅按下方正则条件过滤"
              searchPlaceholder="搜索规则组名称..."
              emptyHint="尚未配置 L1-L3 规则组，可前往设置中心创建"
              unit="组"
              ordered
            />
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label htmlFor={`${idPrefix}-filter-quality`}>质量正则（可选）</Label>
                <Input
                  id={`${idPrefix}-filter-quality`}
                  value={String(params?.quality ?? '')}
                  onChange={e => patch('quality', e.target.value || null)}
                  placeholder="Remux|BluRay|WEB-DL"
                  className="font-mono text-xs"
                />
              </div>
              <div>
                <Label htmlFor={`${idPrefix}-filter-resolution`}>分辨率正则（可选）</Label>
                <Input
                  id={`${idPrefix}-filter-resolution`}
                  value={String(params?.resolution ?? '')}
                  onChange={e => patch('resolution', e.target.value || null)}
                  placeholder="2160p|1080p"
                  className="font-mono text-xs"
                />
              </div>
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-filter-effect`}>特效 / 动态范围正则（可选）</Label>
              <Input
                id={`${idPrefix}-filter-effect`}
                value={String(params?.effect ?? '')}
                onChange={e => patch('effect', e.target.value || null)}
                placeholder="DV|HDR10"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-filter-include`}>包含关键词正则</Label>
              <Input
                id={`${idPrefix}-filter-include`}
                value={String(params?.include ?? '')}
                onChange={e => patch('include', e.target.value || null)}
                placeholder="FRDS|ANi|中字"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-filter-exclude`}>排除关键词正则</Label>
              <Input
                id={`${idPrefix}-filter-exclude`}
                value={String(params?.exclude ?? '')}
                onChange={e => patch('exclude', e.target.value || null)}
                placeholder="CAM|TS|预告"
                className="font-mono text-xs"
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label htmlFor={`${idPrefix}-filter-size`}>体积区间 (MB)</Label>
                <Input
                  id={`${idPrefix}-filter-size`}
                  value={String(params?.size ?? '')}
                  onChange={e => patch('size', e.target.value || null)}
                  placeholder="500-20000"
                  className="tabular-nums text-xs"
                />
              </div>
              <div>
                <Label htmlFor={`${idPrefix}-filter-max-age`}>最大发布时效（小时）</Label>
                <NumberInput
                  id={`${idPrefix}-filter-max-age`}
                  min={0}
                  allowEmpty
                  value={params?.max_age_hours ?? ''}
                  onValueChange={n => patch('max_age_hours', n)}
                  onEmpty={() => patch('max_age_hours', null)}
                  placeholder="不限"
                />
              </div>
            </div>
          </div>
        )
      }

      case 'AddDownloadAction':
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-dl-downloader`}>目标下载器</Label>
              <Select
                id={`${idPrefix}-dl-downloader`}
                value={String(params?.downloader ?? '')}
                onValueChange={v => patch('downloader', v || null)}
                options={downloaderOptions}
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-dl-save-path`}>保存路径（留空跟随下载器默认）</Label>
              <Input
                id={`${idPrefix}-dl-save-path`}
                value={String(params?.save_path ?? '')}
                onChange={e => patch('save_path', e.target.value || null)}
                placeholder="/downloads/tv"
                className="font-mono text-xs"
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label htmlFor={`${idPrefix}-dl-labels`}>种子标签（逗号分隔）</Label>
                <Input
                  id={`${idPrefix}-dl-labels`}
                  value={String(params?.labels ?? '')}
                  onChange={e => patch('labels', e.target.value || null)}
                  placeholder="workflow,auto"
                  className="text-xs"
                />
              </div>
              <div>
                <Label htmlFor={`${idPrefix}-dl-max-downloads`}>单次最大添加数</Label>
                <NumberInput
                  id={`${idPrefix}-dl-max-downloads`}
                  min={0}
                  allowEmpty
                  value={params?.max_downloads ?? ''}
                  onValueChange={n => patch('max_downloads', n)}
                  onEmpty={() => patch('max_downloads', null)}
                  placeholder="不限"
                />
              </div>
            </div>
            <SwitchRow
              standalone
              label="仅下载媒体库缺失剧集"
              hint="命中已有影片或全集已入库时自动跳过"
              checked={Boolean(params?.only_lack)}
              onChange={v => patch('only_lack', v)}
            />
          </div>
        )

      case 'AddSubscribeAction': {
        const selectedGroups = Array.isArray(params?.filter_groups) ? params.filter_groups.map(String) : []
        return (
          <div className="space-y-3">
            <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)] leading-5">
              将上游获取并过滤后的媒体列表自动创建为订阅任务，已存在订阅自动跳过防重。
            </div>
            <CompactMultiCombobox
              label="附加过滤规则组"
              options={rulesQ.data || []}
              selected={selectedGroups}
              onChange={next => patch('filter_groups', next)}
              placeholder="留空则跟随系统默认订阅规则组"
              searchPlaceholder="搜索规则组名称..."
              emptyHint="未选择时将跟随系统默认订阅规则组"
              unit="组"
              ordered
            />
          </div>
        )
      }

      case 'FetchMediasAction': {
        const sourceType = String(params?.source_type || 'ranking')
        const selectedSources = Array.isArray(params?.sources) ? params.sources.map(String) : []
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-medias-source-type`}>获取方式</Label>
              <Select
                id={`${idPrefix}-medias-source-type`}
                value={sourceType}
                onValueChange={v => patch('source_type', v)}
                options={[
                  { value: 'ranking', label: '内置热门榜单' },
                  { value: 'api', label: '自定义内部 API 路径' },
                ]}
              />
            </div>
            {sourceType === 'ranking' ? (
              <CompactMultiCombobox
                label="选择榜单源"
                options={RANKING_PRESETS}
                selected={selectedSources}
                onChange={next => patch('sources', next)}
                placeholder="请选择一个或多个热门榜单"
                searchPlaceholder="搜索榜单名称..."
                unit="个"
              />
            ) : (
              <div>
                <Label htmlFor={`${idPrefix}-medias-api-path`}>内部 API 路径（仅限 /api/v1/recommend/ 或 /api/v1/discover/）</Label>
                <Input
                  id={`${idPrefix}-medias-api-path`}
                  value={String(params?.api_path ?? '')}
                  onChange={e => patch('api_path', e.target.value)}
                  placeholder="/api/v1/discover/tmdb_movies?sort_by=popularity.desc"
                  className="font-mono text-xs"
                />
              </div>
            )}
          </div>
        )
      }

      case 'FilterMediasAction':
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-filter-media-type`}>限定媒体类型</Label>
              <Select
                id={`${idPrefix}-filter-media-type`}
                value={String(params?.type ?? '')}
                onValueChange={v => patch('type', v || null)}
                options={[
                  { value: '', label: '全部类型' },
                  { value: '电影', label: '电影' },
                  { value: '电视剧', label: '电视剧' },
                ]}
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label htmlFor={`${idPrefix}-filter-media-vote`}>最低评分（0-10）</Label>
                <NumberInput
                  id={`${idPrefix}-filter-media-vote`}
                  step={0.1}
                  min={0}
                  max={10}
                  allowEmpty
                  value={params?.vote ?? params?.min_vote ?? ''}
                  onValueChange={n => patch('vote', n)}
                  onEmpty={() => patch('vote', null)}
                  placeholder="7.0"
                />
              </div>
              <div>
                <Label htmlFor={`${idPrefix}-filter-media-year`}>限定年份（可选）</Label>
                <Input
                  id={`${idPrefix}-filter-media-year`}
                  value={String(params?.year ?? '')}
                  onChange={e => patch('year', e.target.value || null)}
                  placeholder="2025"
                  className="tabular-nums text-xs"
                />
              </div>
            </div>
          </div>
        )

      case 'FetchDownloadsAction':
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-fetch-dl-downloader`}>目标下载器</Label>
              <Select
                id={`${idPrefix}-fetch-dl-downloader`}
                value={String(params?.downloader ?? '')}
                onValueChange={v => patch('downloader', v || '')}
                options={downloaderOptions}
              />
            </div>
            <SwitchRow
              standalone
              label="循环轮询直至全部完成"
              hint="配合下载后自动整理链路使用"
              checked={Boolean(params?.loop)}
              onChange={v => patch('loop', v)}
            />
            {Boolean(params?.loop) && (
              <div>
                <Label htmlFor={`${idPrefix}-fetch-dl-interval`}>轮询间隔（秒）</Label>
                <NumberInput
                  id={`${idPrefix}-fetch-dl-interval`}
                  min={5}
                  value={params?.loop_interval ?? 60}
                  onValueChange={n => patch('loop_interval', n)}
                />
              </div>
            )}
          </div>
        )

      case 'ScanFileAction': {
        const storageOptions = storagesQ.data || [
          { value: 'local', label: '本地存储' },
          { value: 'u115', label: '115 网盘' },
        ]
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-scan-storage`}>目标存储</Label>
              <Select
                id={`${idPrefix}-scan-storage`}
                value={String(params?.storage || 'local')}
                onValueChange={v => patch('storage', v)}
                options={storageOptions}
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-scan-directory`}>待扫描目录路径</Label>
              <Input
                id={`${idPrefix}-scan-directory`}
                value={String(params?.directory ?? '')}
                onChange={e => patch('directory', e.target.value)}
                placeholder="/downloads/incoming"
                className="font-mono text-xs"
              />
            </div>
          </div>
        )
      }

      case 'ScrapeFileAction': {
        const storageOptions = storagesQ.data || [
          { value: 'local', label: '本地存储' },
          { value: 'u115', label: '115 网盘' },
        ]
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-scrape-storage`}>默认存储域</Label>
              <Select
                id={`${idPrefix}-scrape-storage`}
                value={String(params?.storage || 'local')}
                onValueChange={v => patch('storage', v)}
                options={storageOptions}
              />
            </div>
            <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)] leading-5">
              对上游扫描或整理产出的文件队列补齐 NFO、海报与背景图元数据。
            </div>
          </div>
        )
      }

      case 'TransferFileAction':
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-transfer-source`}>整理文件来源</Label>
              <Select
                id={`${idPrefix}-transfer-source`}
                value={String(params?.source || 'downloads')}
                onValueChange={v => patch('source', v)}
                options={[
                  { value: 'downloads', label: '上游已完成的下载任务' },
                  { value: 'fileitems', label: '上游扫描目录文件队列' },
                ]}
              />
            </div>
            <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)] leading-5">
              按「设置中心 → 存储 &amp; 目录」中的整理流水线规则执行重命名、整理（硬链/移动/复制）及 STRM 生成。
            </div>
          </div>
        )

      case 'SendMessageAction': {
        const selectedClients = Array.isArray(params?.client)
          ? params.client.map(String)
          : params?.client
            ? [String(params.client)]
            : []
        return (
          <div className="space-y-3">
            <CompactMultiCombobox
              label="推送通知渠道"
              options={channelsQ.data || []}
              selected={selectedClients}
              onChange={next => patch('client', next)}
              placeholder="留空则使用全部启用渠道"
              searchPlaceholder="搜索渠道名称..."
              emptyHint="暂未配置自定义通知渠道，默认推送所有启用渠道"
              unit="个"
            />
            <div>
              <Label htmlFor={`${idPrefix}-msg-userid`}>指定接收用户 ID（可选）</Label>
              <Input
                id={`${idPrefix}-msg-userid`}
                value={String(params?.userid ?? '')}
                onChange={e => patch('userid', e.target.value || null)}
                placeholder="留空按通知开关默认范围发送"
                className="font-mono text-xs"
              />
            </div>
          </div>
        )
      }

      case 'SendEventAction':
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-event-type`}>附加事件标识（可选）</Label>
              <Input
                id={`${idPrefix}-event-type`}
                value={String(params?.event_type ?? '')}
                onChange={e => patch('event_type', e.target.value)}
                placeholder="默认广播 workflow.execution 事件"
                className="font-mono text-xs"
              />
            </div>
            <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)] leading-5">
              向内核 EventBus 派发工作流执行事件，可供已启用插件拦截或联动处理当前上下文。
            </div>
          </div>
        )

      case 'InvokePluginAction': {
        const pluginOptions: NamedOption[] = [
          { value: '', label: '请选择已安装插件' },
          ...(pluginsQ.data || []).map(p => ({
            value: p.id,
            label: `${p.plugin_name || p.id} (${p.id})`,
          })),
        ]
        if (params?.plugin_id && !pluginOptions.some(o => o.value === String(params.plugin_id))) {
          pluginOptions.push({ value: String(params.plugin_id), label: `${params.plugin_id}（未加载）` })
        }
        return (
          <div className="space-y-3">
            <div>
              <Label htmlFor={`${idPrefix}-plugin-id`}>目标插件</Label>
              <Select
                id={`${idPrefix}-plugin-id`}
                value={String(params?.plugin_id ?? '')}
                onValueChange={v => patch('plugin_id', v || null)}
                options={pluginOptions}
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-plugin-action-id`}>插件动作 ID</Label>
              <Input
                id={`${idPrefix}-plugin-action-id`}
                value={String(params?.action_id ?? params?.action ?? '')}
                onChange={e => patch('action_id', e.target.value || null)}
                placeholder="例如 /sync 或 refresh_library"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label htmlFor={`${idPrefix}-plugin-params`}>动作入参（JSON）</Label>
              <Textarea
                id={`${idPrefix}-plugin-params`}
                rows={4}
                value={pluginParamsDraft}
                aria-invalid={Boolean(pluginParamsError)}
                aria-describedby={pluginParamsError ? `${idPrefix}-plugin-params-err` : undefined}
                onChange={e => handlePluginParamsChange(e.target.value)}
                className={cn(
                  'font-mono text-xs',
                  pluginParamsError && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                )}
              />
              {pluginParamsError && (
                <p id={`${idPrefix}-plugin-params-err`} role="alert" className="mt-1 text-xs text-[var(--status-err)] leading-4">
                  {pluginParamsError}
                </p>
              )}
            </div>
          </div>
        )
      }

      case 'NoteAction':
        return (
          <div>
            <Label htmlFor={`${idPrefix}-note-text`}>流程备注内容</Label>
            <Textarea
              id={`${idPrefix}-note-text`}
              rows={5}
              value={String(params?.text ?? params?.comment ?? '')}
              onChange={e => patch('text', e.target.value)}
              placeholder="在此记录该分支的业务意图、运维注意事项或说明..."
              className="text-xs"
            />
          </div>
        )

      default:
        return (
          <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)] leading-5">
            自定义动作类型（<code className="font-mono text-[var(--fg-primary)]">{actionType}</code>），可在下方高级参数 JSON 编辑器中直接维护完整入参。
          </div>
        )
    }
  }

  return (
    <div className="space-y-3">
      {renderFields()}

      {/* 通用可折叠高级参数 JSON 编辑器（未知自定义动作默认展开，所有动作均可直接编辑原始 params） */}
      <div className="pt-2.5 border-t border-[var(--mp-hairline)] space-y-2">
        <button
          type="button"
          aria-expanded={advancedOpen}
          onClick={() => setAdvancedOpen(v => !v)}
          className="w-full flex items-center justify-between gap-2 text-left text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer py-0.5"
        >
          <span className="inline-flex items-center gap-1.5">
            <Code2 className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
            <span>高级参数 JSON</span>
            {advancedJsonError && (
              <span className="px-1.5 py-[1px] rounded text-[11px] font-medium bg-[var(--status-err-soft)] text-[var(--status-err)]">
                语法有误
              </span>
            )}
          </span>
          <ChevronDown
            className={cn(
              'h-3.5 w-3.5 text-[var(--fg-muted)] transition-transform duration-150',
              advancedOpen && 'rotate-180',
            )}
          />
        </button>

        {advancedOpen && (
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <Label htmlFor={`${idPrefix}-advanced-json`} className="mb-0 text-[11px] text-[var(--fg-muted)]">
                原始节点参数对象（自动双向同步）
              </Label>
              <button
                type="button"
                disabled={Boolean(advancedJsonError)}
                onClick={() => {
                  const res = validateJsonObjectText(advancedJsonDraft, '节点参数必须是 JSON 对象（以 { } 包裹）')
                  if (res.valid && res.parsed) {
                    setAdvancedJsonDraft(stringifyJsonObject(res.parsed))
                  }
                }}
                className="text-[11px] text-[var(--accent-text)] hover:underline disabled:opacity-40 disabled:no-underline cursor-pointer disabled:cursor-not-allowed"
              >
                格式化
              </button>
            </div>
            <Textarea
              id={`${idPrefix}-advanced-json`}
              rows={isKnownAction ? 5 : 7}
              value={advancedJsonDraft}
              aria-invalid={Boolean(advancedJsonError)}
              aria-describedby={advancedJsonError ? `${idPrefix}-advanced-json-err` : undefined}
              onChange={e => handleAdvancedJsonChange(e.target.value)}
              placeholder="{}"
              className={cn(
                'font-mono text-xs',
                advancedJsonError && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
              )}
            />
            {advancedJsonError && (
              <p
                id={`${idPrefix}-advanced-json-err`}
                role="alert"
                className="text-xs text-[var(--status-err)] leading-4"
              >
                {advancedJsonError}
              </p>
            )}
          </div>
        )}
      </div>
    </div>
  )
}
