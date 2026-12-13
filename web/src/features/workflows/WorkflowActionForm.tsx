import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Check, ChevronDown, ChevronRight, Code2, Search, X } from 'lucide-react'
import { Input, Label, Popover, PopoverContent, PopoverTrigger, Select, StatusDot, Switch, Textarea, cn, toast } from '@/design-system'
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
        <Label className="mb-0">{label}</Label>
        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--surface-recessed)]/55 px-3 py-2 text-xs text-[var(--fg-muted)]">
          {emptyHint}
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <Label className="mb-0">{label}</Label>
        <span className="text-[11px] font-mono tabular-nums text-[var(--fg-muted)]">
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
        <PopoverTrigger asChild>
          <div
            role="combobox"
            aria-expanded={open}
            aria-label={label}
            tabIndex={0}
            onKeyDown={e => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault()
                setOpen(v => !v)
              }
            }}
            className="min-h-[36px] w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 py-1.5 border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:outline-none flex items-center justify-between gap-2 cursor-pointer transition-colors"
          >
            <div className="flex flex-wrap items-center gap-1 flex-1 min-w-0">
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
                        className="inline-flex items-center gap-1 h-[22px] pl-2 pr-1 rounded-md text-[11.5px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] max-w-full"
                      >
                        {ordered && <span className="font-mono text-[10px] opacity-80">{idx + 1}.</span>}
                        <span className="truncate">{text}</span>
                        <button
                          type="button"
                          aria-label={`移除 ${text}`}
                          onClick={e => {
                            e.stopPropagation()
                            toggleValue(val)
                          }}
                          className="h-3.5 w-3.5 rounded hover:bg-black/15 inline-flex items-center justify-center cursor-pointer shrink-0"
                        >
                          <X className="h-2.5 w-2.5" />
                        </button>
                      </span>
                    )
                  })}
                  {overflowCount > 0 && (
                    <span className="inline-flex items-center h-[22px] px-1.5 rounded-md text-[11px] font-mono tabular-nums bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                      +{overflowCount}
                    </span>
                  )}
                </>
              )}
            </div>

            <div className="flex items-center gap-1 shrink-0">
              {selected.length > 0 && (
                <button
                  type="button"
                  title={`清空${label}`}
                  aria-label={`清空${label}`}
                  onClick={e => {
                    e.stopPropagation()
                    onChange([])
                  }}
                  className="h-5 w-5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center cursor-pointer transition-colors"
                >
                  <X className="h-3 w-3" />
                </button>
              )}
              <ChevronDown
                className={cn(
                  'h-3.5 w-3.5 text-[var(--fg-muted)] transition-transform duration-150',
                  open && 'rotate-180',
                )}
              />
            </div>
          </div>
        </PopoverTrigger>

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
                    <div className="px-2 pt-1.5 pb-0.5 text-[10.5px] font-medium text-[var(--fg-muted)] flex items-center justify-between">
                      <span>{group.name}</span>
                      <span className="font-mono tabular-nums">{group.items.length}</span>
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
                            <span className="px-1.5 py-0.5 rounded text-[10px] font-medium bg-[var(--tile-bg)] text-[var(--fg-muted)] shrink-0">
                              {opt.badge}
                            </span>
                          )}
                        </span>
                        <span className="inline-flex items-center gap-1.5 shrink-0">
                          {opt.meta && (
                            <span className="text-[10.5px] text-[var(--fg-muted)] max-w-[110px] truncate">
                              {opt.meta}
                            </span>
                          )}
                          {ordered && active && (
                            <span className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-text)] font-semibold tabular-nums">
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

export interface WorkflowActionFormProps {
  nodeId: string
  actionType: string
  params: Record<string, any>
  onChange: (nextParams: Record<string, any>) => void
}

/**
 * 工作流节点可视化参数编辑器：
 * 为 15 种内置工作流动作提供动态拉取业务实体的结构化表单，同时提供可折叠的高级 JSON 源码双向编辑。
 */
export function WorkflowActionForm({ nodeId, actionType, params, onChange }: WorkflowActionFormProps) {
  const canonicalType = normalizeActionType(actionType)
  const [showRawJson, setShowRawJson] = useState(false)
  const [rawJsonDraft, setRawJsonDraft] = useState(() => JSON.stringify(params || {}, null, 2))
  const [pluginParamsDraft, setPluginParamsDraft] = useState(() =>
    JSON.stringify((params?.action_params && typeof params.action_params === 'object' ? params.action_params : {}), null, 2),
  )

  useEffect(() => {
    setRawJsonDraft(JSON.stringify(params || {}, null, 2))
    setPluginParamsDraft(
      JSON.stringify((params?.action_params && typeof params.action_params === 'object' ? params.action_params : {}), null, 2),
    )
  }, [nodeId, params])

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
              <Label>RSS 订阅地址</Label>
              <Input
                value={String(params?.url ?? '')}
                onChange={e => patch('url', e.target.value)}
                placeholder="https://example.com/rss.xml"
                className="font-mono text-xs"
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label>请求超时（秒）</Label>
                <Input
                  type="number"
                  min={1}
                  value={params?.timeout ?? 15}
                  onChange={e => patch('timeout', Number(e.target.value) || 15)}
                  className="font-mono text-xs"
                />
              </div>
              <div>
                <Label>Content-Type（可选）</Label>
                <Input
                  value={String(params?.content_type ?? '')}
                  onChange={e => patch('content_type', e.target.value || null)}
                  placeholder="application/xml"
                  className="font-mono text-xs"
                />
              </div>
            </div>
            <div>
              <Label>自定义 User-Agent（可选）</Label>
              <Input
                value={String(params?.ua ?? '')}
                onChange={e => patch('ua', e.target.value || null)}
                placeholder="默认使用系统 UA"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label>Referer（可选）</Label>
              <Input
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
              <Label>搜索模式</Label>
              <Select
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
                  <Label>搜索关键词 / 官组名</Label>
                  <Input
                    value={String(params?.name ?? '')}
                    onChange={e => patch('name', e.target.value)}
                    placeholder="如：葬送的芙莉莲 或 FRDS"
                  />
                </div>
                <div className="grid grid-cols-3 gap-2">
                  <div>
                    <Label>媒体类型</Label>
                    <Select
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
                    <Label>年份</Label>
                    <Input
                      value={String(params?.year ?? '')}
                      onChange={e => patch('year', e.target.value || null)}
                      placeholder="2024"
                      className="font-mono text-xs"
                    />
                  </div>
                  <div>
                    <Label>季号</Label>
                    <Input
                      type="number"
                      min={0}
                      value={params?.season ?? ''}
                      onChange={e => patch('season', e.target.value === '' ? null : Number(e.target.value))}
                      placeholder="不限"
                      className="font-mono text-xs"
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
                <Label>质量正则（可选）</Label>
                <Input
                  value={String(params?.quality ?? '')}
                  onChange={e => patch('quality', e.target.value || null)}
                  placeholder="Remux|BluRay|WEB-DL"
                  className="font-mono text-xs"
                />
              </div>
              <div>
                <Label>分辨率正则（可选）</Label>
                <Input
                  value={String(params?.resolution ?? '')}
                  onChange={e => patch('resolution', e.target.value || null)}
                  placeholder="2160p|1080p"
                  className="font-mono text-xs"
                />
              </div>
            </div>
            <div>
              <Label>特效 / 动态范围正则（可选）</Label>
              <Input
                value={String(params?.effect ?? '')}
                onChange={e => patch('effect', e.target.value || null)}
                placeholder="DV|HDR10"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label>包含关键词正则</Label>
              <Input
                value={String(params?.include ?? '')}
                onChange={e => patch('include', e.target.value || null)}
                placeholder="FRDS|ANi|中字"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label>排除关键词正则</Label>
              <Input
                value={String(params?.exclude ?? '')}
                onChange={e => patch('exclude', e.target.value || null)}
                placeholder="CAM|TS|预告"
                className="font-mono text-xs"
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label>体积区间 (MB)</Label>
                <Input
                  value={String(params?.size ?? '')}
                  onChange={e => patch('size', e.target.value || null)}
                  placeholder="500-20000"
                  className="font-mono text-xs"
                />
              </div>
              <div>
                <Label>最大发布时效（小时）</Label>
                <Input
                  type="number"
                  min={0}
                  value={params?.max_age_hours ?? ''}
                  onChange={e => patch('max_age_hours', e.target.value === '' ? null : Number(e.target.value))}
                  placeholder="不限"
                  className="font-mono text-xs"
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
              <Label>目标下载器</Label>
              <Select
                value={String(params?.downloader ?? '')}
                onValueChange={v => patch('downloader', v || null)}
                options={downloaderOptions}
              />
            </div>
            <div>
              <Label>保存路径（留空跟随下载器默认）</Label>
              <Input
                value={String(params?.save_path ?? '')}
                onChange={e => patch('save_path', e.target.value || null)}
                placeholder="/downloads/tv"
                className="font-mono text-xs"
              />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <Label>种子标签（逗号分隔）</Label>
                <Input
                  value={String(params?.labels ?? '')}
                  onChange={e => patch('labels', e.target.value || null)}
                  placeholder="workflow,auto"
                  className="text-xs"
                />
              </div>
              <div>
                <Label>单次最大添加数</Label>
                <Input
                  type="number"
                  min={0}
                  value={params?.max_downloads ?? ''}
                  onChange={e => patch('max_downloads', e.target.value === '' ? null : Number(e.target.value))}
                  placeholder="不限"
                  className="font-mono text-xs"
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
            <div className="mp-well px-3 py-2 text-[11.5px] text-[var(--fg-secondary)] leading-5">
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
              <Label>获取方式</Label>
              <Select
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
                <Label>内部 API 路径（仅限 /api/v1/recommend/ 或 /api/v1/discover/）</Label>
                <Input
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
              <Label>限定媒体类型</Label>
              <Select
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
                <Label>最低评分（0-10）</Label>
                <Input
                  type="number"
                  step="0.1"
                  min={0}
                  max={10}
                  value={params?.vote ?? params?.min_vote ?? ''}
                  onChange={e => patch('vote', e.target.value === '' ? null : Number(e.target.value))}
                  placeholder="7.0"
                  className="font-mono text-xs"
                />
              </div>
              <div>
                <Label>限定年份（可选）</Label>
                <Input
                  value={String(params?.year ?? '')}
                  onChange={e => patch('year', e.target.value || null)}
                  placeholder="2025"
                  className="font-mono text-xs"
                />
              </div>
            </div>
          </div>
        )

      case 'FetchDownloadsAction':
        return (
          <div className="space-y-3">
            <div>
              <Label>目标下载器</Label>
              <Select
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
                <Label>轮询间隔（秒）</Label>
                <Input
                  type="number"
                  min={5}
                  value={params?.loop_interval ?? 60}
                  onChange={e => patch('loop_interval', Number(e.target.value) || 0)}
                  className="font-mono text-xs"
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
              <Label>目标存储</Label>
              <Select
                value={String(params?.storage || 'local')}
                onValueChange={v => patch('storage', v)}
                options={storageOptions}
              />
            </div>
            <div>
              <Label>待扫描目录路径</Label>
              <Input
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
              <Label>默认存储域</Label>
              <Select
                value={String(params?.storage || 'local')}
                onValueChange={v => patch('storage', v)}
                options={storageOptions}
              />
            </div>
            <div className="mp-well px-3 py-2 text-[11.5px] text-[var(--fg-secondary)] leading-5">
              对上游扫描或整理产出的文件队列补齐 NFO、海报与背景图元数据。
            </div>
          </div>
        )
      }

      case 'TransferFileAction':
        return (
          <div className="space-y-3">
            <div>
              <Label>整理文件来源</Label>
              <Select
                value={String(params?.source || 'downloads')}
                onValueChange={v => patch('source', v)}
                options={[
                  { value: 'downloads', label: '上游已完成的下载任务' },
                  { value: 'fileitems', label: '上游扫描目录文件队列' },
                ]}
              />
            </div>
            <div className="mp-well px-3 py-2 text-[11.5px] text-[var(--fg-secondary)] leading-5">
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
              <Label>指定接收用户 ID（可选）</Label>
              <Input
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
              <Label>附加事件标识（可选）</Label>
              <Input
                value={String(params?.event_type ?? '')}
                onChange={e => patch('event_type', e.target.value)}
                placeholder="默认广播 workflow.execution 事件"
                className="font-mono text-xs"
              />
            </div>
            <div className="mp-well px-3 py-2 text-[11.5px] text-[var(--fg-secondary)] leading-5">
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
              <Label>目标插件</Label>
              <Select
                value={String(params?.plugin_id ?? '')}
                onValueChange={v => patch('plugin_id', v || null)}
                options={pluginOptions}
              />
            </div>
            <div>
              <Label>插件动作 ID</Label>
              <Input
                value={String(params?.action_id ?? params?.action ?? '')}
                onChange={e => patch('action_id', e.target.value || null)}
                placeholder="例如 /sync 或 refresh_library"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label>动作入参（JSON）</Label>
              <Textarea
                rows={4}
                value={pluginParamsDraft}
                onChange={e => setPluginParamsDraft(e.target.value)}
                onBlur={() => {
                  try {
                    const parsed = JSON.parse(pluginParamsDraft || '{}')
                    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
                      toast.warning('动作入参必须是 JSON 对象')
                      return
                    }
                    patch('action_params', parsed)
                  } catch {
                    toast.warning('动作入参 JSON 语法有误')
                  }
                }}
                className="font-mono text-xs"
              />
            </div>
          </div>
        )
      }

      case 'NoteAction':
        return (
          <div>
            <Label>流程备注内容</Label>
            <Textarea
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
          <div className="mp-well px-3 py-2 text-[11.5px] text-[var(--fg-muted)]">
            未知自定义动作类型（{actionType}），请展开下方高级 JSON 编辑参数。
          </div>
        )
    }
  }

  return (
    <div className="space-y-3">
      {renderFields()}

      {/* 可折叠高级 JSON 源码编辑器 */}
      <div className="pt-2 border-t border-[var(--mp-hairline)]">
        <button
          type="button"
          onClick={() => setShowRawJson(v => !v)}
          className="w-full flex items-center justify-between text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] py-1 cursor-pointer"
        >
          <span className="inline-flex items-center gap-1.5">
            <Code2 className="h-3.5 w-3.5" />
            高级 JSON 源码
          </span>
          {showRawJson ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
        </button>

        {showRawJson && (
          <div className="mt-2 space-y-1.5">
            <Textarea
              rows={8}
              value={rawJsonDraft}
              onChange={e => setRawJsonDraft(e.target.value)}
              onBlur={() => {
                try {
                  const parsed = JSON.parse(rawJsonDraft || '{}')
                  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
                    toast.warning('节点参数必须是 JSON 对象')
                    return
                  }
                  onChange(parsed)
                } catch {
                  toast.warning('参数 JSON 语法有误')
                }
              }}
              className="font-mono text-xs"
            />
            <p className="text-[11px] text-[var(--fg-muted)]">失焦后自动同步到上方可视化表单与画布节点。</p>
          </div>
        )}
      </div>
    </div>
  )
}
