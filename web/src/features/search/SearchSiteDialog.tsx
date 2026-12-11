import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  CheckCircle2,
  Circle,
  Filter,
  FilterX,
  Globe,
  RefreshCw,
  Search,
  ShieldCheck,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  SegmentedControl,
  Skeleton,
  cn,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { SiteItem } from '@/lib/api/types'

export const SEARCH_RULE_NONE_TOKEN = 'none'
export const LEGACY_RULE_NONE_TOKEN = '__NONE__'
const SEARCH_SELECTION_STORAGE_KEY = 'mp-neo-search-selection'

export type SearchRuleMode = 'default' | 'custom' | 'none'

export interface RuleProfileOption {
  name: string
  media_type?: string
}

export interface StoredSearchSelection {
  sites?: number[]
  ruleGroups?: string
}

export function isNoFilterRule(value?: string | null): boolean {
  const v = (value || '').trim().toLowerCase()
  return v === SEARCH_RULE_NONE_TOKEN || v === LEGACY_RULE_NONE_TOKEN.toLowerCase()
}

export function normalizeRuleGroupsParam(value?: string | null): string {
  const raw = (value || '').trim()
  if (!raw) return ''
  if (isNoFilterRule(raw)) return SEARCH_RULE_NONE_TOKEN
  return raw
}

export function parseSiteIdsParam(raw?: string | null): number[] {
  if (!raw) return []
  const out: number[] = []
  for (const part of raw.split(',')) {
    const id = Number.parseInt(part.trim(), 10)
    if (Number.isInteger(id) && id > 0 && !out.includes(id)) {
      out.push(id)
    }
  }
  return out
}

export function extractRuleProfiles(res: unknown): RuleProfileOption[] {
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
      return []
    }
  }
  if (!Array.isArray(payload)) return []
  const list: RuleProfileOption[] = []
  const seen = new Set<string>()
  for (const item of payload) {
    if (typeof item === 'string') {
      const name = item.trim()
      if (name && !seen.has(name)) {
        seen.add(name)
        list.push({ name })
      }
    } else if (item && typeof item === 'object') {
      const obj = item as Record<string, unknown>
      const name = typeof obj.name === 'string' ? obj.name.trim() : ''
      if (name && !seen.has(name)) {
        seen.add(name)
        list.push({
          name,
          media_type: typeof obj.media_type === 'string' ? obj.media_type : undefined,
        })
      }
    }
  }
  return list
}

export function loadStoredSearchSelection(): StoredSearchSelection | null {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return null
    const raw = window.localStorage.getItem(SEARCH_SELECTION_STORAGE_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw) as StoredSearchSelection
    if (!parsed || typeof parsed !== 'object') return null
    return {
      sites: Array.isArray(parsed.sites)
        ? parsed.sites.filter((n): n is number => typeof n === 'number' && Number.isInteger(n) && n > 0)
        : undefined,
      ruleGroups: typeof parsed.ruleGroups === 'string' ? parsed.ruleGroups : undefined,
    }
  } catch {
    return null
  }
}

export function saveStoredSearchSelection(selection: StoredSearchSelection): void {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.setItem !== 'function') return
    window.localStorage.setItem(SEARCH_SELECTION_STORAGE_KEY, JSON.stringify(selection))
  } catch {
    // 忽略存储不可用错误
  }
}

export interface SearchSiteDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  initialSiteIds?: number[]
  initialRuleGroups?: string
  title?: string
  confirmLabel?: string
  onConfirm: (siteIds: number[], ruleGroups?: string) => void
}

/**
 * 1:1 复刻旧版 `SearchSiteDialog.vue`：
 * 顶栏两页凹槽分段切换（站点 / 过滤规则），供顶栏搜索「选站」按钮与 `/resource` 结果页「选站重搜」共享。
 */
export function SearchSiteDialog({
  open,
  onOpenChange,
  initialSiteIds,
  initialRuleGroups,
  title = '选择站点与过滤规则',
  confirmLabel = '开始搜索',
  onConfirm,
}: SearchSiteDialogProps) {
  const [activeTab, setActiveTab] = useState<'sites' | 'rules'>('sites')
  const [selectedSiteIds, setSelectedSiteIds] = useState<number[]>([])
  const [sitesInitialized, setSitesInitialized] = useState(false)
  const [ruleMode, setRuleMode] = useState<SearchRuleMode>('default')
  const [selectedRuleGroups, setSelectedRuleGroups] = useState<string[]>([])

  const sitesQuery = useQuery({
    queryKey: ['search', 'dialog', 'sites'],
    queryFn: async () => {
      const res = await api.get<SiteItem[] | { data?: SiteItem[] }>('site/')
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list.filter(s => s && s.is_active !== false)
    },
    enabled: open,
    staleTime: 60_000,
  })

  const rulesQuery = useQuery({
    queryKey: ['system', 'setting', 'StructuredFilterProfiles', 'profiles'],
    queryFn: async () => {
      try {
        const res = await api.get('system/setting/StructuredFilterProfiles')
        return extractRuleProfiles(res)
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  const activeSites = useMemo(() => sitesQuery.data || [], [sitesQuery.data])
  const ruleProfiles = useMemo(() => rulesQuery.data || [], [rulesQuery.data])

  // 打开弹窗时初始化规则与站点选择状态
  useEffect(() => {
    if (!open) {
      setSitesInitialized(false)
      return
    }
    setActiveTab('sites')
    const normRule = normalizeRuleGroupsParam(initialRuleGroups)
    if (isNoFilterRule(normRule)) {
      setRuleMode('none')
      setSelectedRuleGroups([])
    } else if (normRule) {
      setRuleMode('custom')
      setSelectedRuleGroups(
        normRule
          .split(',')
          .map(s => s.trim())
          .filter(Boolean),
      )
    } else {
      setRuleMode('default')
      setSelectedRuleGroups([])
    }
  }, [open, initialRuleGroups])

  // 站点列表就绪后，按入参 -> 本地记忆 -> 全选活跃站点依次初始化
  useEffect(() => {
    if (!open || sitesInitialized || sitesQuery.isLoading) return
    const validIds = new Set(activeSites.map(s => s.id))
    const fromProp = (initialSiteIds || []).filter(id => validIds.has(id))
    if (fromProp.length > 0) {
      setSelectedSiteIds(fromProp)
      setSitesInitialized(true)
      return
    }
    const stored = loadStoredSearchSelection()
    const fromStored = (stored?.sites || []).filter(id => validIds.has(id))
    if (fromStored.length > 0) {
      setSelectedSiteIds(fromStored)
    } else {
      setSelectedSiteIds(activeSites.map(s => s.id))
    }
    setSitesInitialized(true)
  }, [open, sitesInitialized, sitesQuery.isLoading, activeSites, initialSiteIds])

  const toggleSite = (id: number) => {
    setSelectedSiteIds(prev => (prev.includes(id) ? prev.filter(x => x !== id) : [...prev, id]))
  }

  const toggleAllSites = () => {
    if (selectedSiteIds.length < activeSites.length) {
      setSelectedSiteIds(activeSites.map(s => s.id))
    } else {
      setSelectedSiteIds([])
    }
  }

  const toggleRuleGroup = (name: string) => {
    setSelectedRuleGroups(prev => (prev.includes(name) ? prev.filter(x => x !== name) : [...prev, name]))
  }

  const ruleBadge =
    ruleMode === 'none'
      ? '不过滤'
      : ruleMode === 'custom' && selectedRuleGroups.length > 0
        ? `${selectedRuleGroups.length}`
        : '默认'

  const ruleSummary =
    ruleMode === 'none'
      ? '不过滤（全部展示）'
      : ruleMode === 'custom' && selectedRuleGroups.length > 0
        ? `自定义 ${selectedRuleGroups.length} 组`
        : '默认规则'

  const handleConfirm = () => {
    let encodedRule: string | undefined
    if (ruleMode === 'none') {
      encodedRule = SEARCH_RULE_NONE_TOKEN
    } else if (ruleMode === 'custom' && selectedRuleGroups.length > 0) {
      encodedRule = selectedRuleGroups.join(',')
    }
    saveStoredSearchSelection({
      sites: selectedSiteIds,
      ruleGroups: encodedRule,
    })
    onConfirm(selectedSiteIds, encodedRule)
    onOpenChange(false)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>

        {/* 顶部两页凹槽分段切换：站点 / 过滤规则（带平滑滑块指示器） */}
        <div className="px-5 pt-3 pb-2.5 border-b border-[var(--border-subtle)] shrink-0">
          <SegmentedControl<'sites' | 'rules'>
            fullWidth
            size="md"
            roleMode="tab"
            ariaLabel="站点与规则切换"
            value={activeTab}
            onValueChange={setActiveTab}
            options={[
              {
                value: 'sites',
                label: '搜索站点',
                icon: <Globe />,
                badge: `${selectedSiteIds.length}/${activeSites.length}`,
              },
              {
                value: 'rules',
                label: '过滤规则',
                icon: <Filter />,
                extra: (
                  <span
                    className={cn(
                      'px-1.5 h-[16px] rounded-[4px] text-[11px] tabular-nums inline-flex items-center',
                      ruleMode === 'none'
                        ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                    )}
                  >
                    {ruleBadge}
                  </span>
                ),
              },
            ]}
          />
        </div>

        <DialogBody className="h-[min(440px,56vh)] min-h-[280px]">
          <div key={`search-site-tab-${activeTab}`} className="mp-anim-tab-in">
          {activeTab === 'sites' ? (
            sitesQuery.isLoading ? (
              <div className="grid grid-cols-2 sm:grid-cols-3 gap-2.5">
                {Array.from({ length: 6 }).map((_, idx) => (
                  <Skeleton key={idx} className="h-10 w-full rounded-[9px]" />
                ))}
              </div>
            ) : activeSites.length === 0 ? (
              <div className="py-10 text-center space-y-3">
                <p className="text-xs text-[var(--fg-muted)]">暂无已启用的搜索站点，请先在站点管理中启用索引站点。</p>
                <Button size="sm" variant="secondary" onClick={() => void sitesQuery.refetch()}>
                  <RefreshCw className="h-3.5 w-3.5" />
                  重新加载
                </Button>
              </div>
            ) : (
              <div className="space-y-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs text-[var(--fg-muted)] tabular-nums">
                    已启用 {activeSites.length} 个站点，当前选中 {selectedSiteIds.length} 个
                  </span>
                  <Button size="xs" variant="secondary" onClick={toggleAllSites}>
                    {selectedSiteIds.length < activeSites.length ? '全选站点' : '取消全选'}
                  </Button>
                </div>
                <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
                  {activeSites.map(site => {
                    const checked = selectedSiteIds.includes(site.id)
                    return (
                      <button
                        key={site.id}
                        type="button"
                        aria-pressed={checked}
                        onClick={() => toggleSite(site.id)}
                        className={cn(
                          'mp-tile min-h-[40px] px-3 py-2 flex items-center gap-2 text-left cursor-pointer',
                          checked && 'is-selected',
                        )}
                      >
                        {checked ? (
                          <CheckCircle2 className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
                        ) : (
                          <Circle className="h-4 w-4 text-[var(--fg-muted)] shrink-0" />
                        )}
                        <span
                          className={cn(
                            'text-[13px] truncate',
                            checked ? 'font-medium text-[var(--fg-primary)]' : 'text-[var(--fg-secondary)]',
                          )}
                        >
                          {site.name}
                        </span>
                      </button>
                    )
                  })}
                </div>
              </div>
            )
          ) : (
            <div className="space-y-4 min-h-[164px]">
              {/* 三态过滤模式切换 */}
              <div className="mp-tab-groove inline-grid grid-cols-3 gap-0.5" role="radiogroup" aria-label="过滤规则模式">
                {(
                  [
                    { key: 'default', label: '默认规则' },
                    { key: 'custom', label: '自定义规则组' },
                    { key: 'none', label: '不过滤' },
                  ] as const
                ).map(item => {
                  const active = ruleMode === item.key
                  return (
                    <button
                      key={item.key}
                      type="button"
                      aria-pressed={active}
                      onClick={() => setRuleMode(item.key)}
                      className={cn(
                        'h-[28px] px-3 rounded-[6px] text-[12px] whitespace-nowrap transition-all cursor-pointer border',
                        active
                          ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                          : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                      )}
                    >
                      {item.label}
                    </button>
                  )
                })}
              </div>

              {ruleMode === 'default' && (
                <div className="mp-well p-4 space-y-1.5">
                  <div className="flex items-center gap-2 text-[13px] font-medium text-[var(--fg-primary)]">
                    <ShieldCheck className="h-4 w-4 text-[var(--accent-text)]" />
                    <span>沿用系统默认过滤规则</span>
                  </div>
                  <p className="text-xs text-[var(--fg-muted)] leading-5">
                    按已启用的过滤规则组依次执行：硬门槛拦截（L1）→ 品质分档（L2）→ 特征加权评分（L3）。
                  </p>
                </div>
              )}

              {ruleMode === 'none' && (
                <div className="mp-well p-4 space-y-1.5">
                  <div className="flex items-center gap-2 text-[13px] font-medium text-[var(--status-warn)]">
                    <FilterX className="h-4 w-4" />
                    <span>本次搜索不启用任何过滤规则</span>
                  </div>
                  <p className="text-xs text-[var(--fg-muted)] leading-5">
                    将携带 <code className="font-mono text-[11px]">rule_groups=none</code> 检索站点并原样展示全部命中结果，便于排查冷门资源。
                  </p>
                </div>
              )}

              {ruleMode === 'custom' && (
                <div className="space-y-2.5">
                  {rulesQuery.isLoading ? (
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
                      {Array.from({ length: 3 }).map((_, i) => (
                        <Skeleton key={i} className="h-10 w-full rounded-[9px]" />
                      ))}
                    </div>
                  ) : ruleProfiles.length === 0 ? (
                    <div className="mp-well p-4 text-xs text-[var(--fg-muted)]">
                      暂未配置过滤规则组（L1-L3），可前往「设定 → 规则过滤」新增。
                    </div>
                  ) : (
                    <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
                      {ruleProfiles.map(group => {
                        const seq = selectedRuleGroups.indexOf(group.name)
                        const checked = seq >= 0
                        return (
                          <button
                            key={group.name}
                            type="button"
                            aria-pressed={checked}
                            onClick={() => toggleRuleGroup(group.name)}
                            className={cn(
                              'mp-tile min-h-[40px] px-3 py-2 flex items-center justify-between gap-2 text-left cursor-pointer',
                              checked && 'is-selected',
                            )}
                          >
                            <span className="inline-flex items-center gap-2 min-w-0">
                              {checked ? (
                                <span className="h-[18px] w-[18px] rounded-full bg-[var(--accent-primary)] text-[var(--accent-fg)] text-[11px] font-semibold tabular-nums inline-flex items-center justify-center shrink-0">
                                  {seq + 1}
                                </span>
                              ) : (
                                <Circle className="h-4 w-4 text-[var(--fg-muted)] shrink-0" />
                              )}
                              <span
                                className={cn(
                                  'text-[13px] truncate',
                                  checked ? 'font-medium text-[var(--fg-primary)]' : 'text-[var(--fg-secondary)]',
                                )}
                              >
                                {group.name}
                              </span>
                            </span>
                            {group.media_type && <Badge tone="neutral">{group.media_type}</Badge>}
                          </button>
                        )
                      })}
                    </div>
                  )}
                </div>
              )}
            </div>
          )}
          </div>
        </DialogBody>

        <DialogFooter className="justify-between">
          <span className="text-xs text-[var(--fg-muted)] tabular-nums truncate">
            {activeSites.length > 0 ? `已选 ${selectedSiteIds.length} 站` : '默认站点'} · {ruleSummary}
          </span>
          <div className="flex items-center gap-2 shrink-0">
            <Button size="sm" variant="ghost" onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button
              size="sm"
              variant="primary"
              disabled={activeSites.length > 0 && selectedSiteIds.length === 0}
              onClick={handleConfirm}
            >
              <Search className="h-3.5 w-3.5" />
              {confirmLabel}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
