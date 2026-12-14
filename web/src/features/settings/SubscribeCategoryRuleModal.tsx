import { useEffect, useId, useMemo, useState } from 'react'
import {
  AlertCircle,
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  FolderOpen,
  Save,
  Search,
  Trash2,
  X,
} from 'lucide-react'
import {
  Button,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  Popover,
  PopoverContent,
  PopoverTrigger,
  Select,
  StatusDot,
  cn,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import {
  SUBSCRIBE_EFFECT_OPTIONS,
  SUBSCRIBE_QUALITY_OPTIONS,
  SUBSCRIBE_RESOLUTION_OPTIONS,
} from '@/features/subscribe/subscribeHelpers'
import {
  MEDIA_CATEGORY_PRESETS,
  normalizeSubscribeCategoryRule,
  type SubscribeCategoryRule,
} from './settingsTypes'

export interface CategoryRuleSiteOption {
  id: number
  name: string
  domain?: string
  is_active?: boolean
  public?: number
}

export interface CategoryRuleDirPreset {
  label: string
  path: string
}

interface SubscribeCategoryRuleModalProps {
  open: boolean
  initial: SubscribeCategoryRule | null
  isNew: boolean
  saving?: boolean
  canMoveUp?: boolean
  canMoveDown?: boolean
  categoryOptionsByType: Record<'电影' | '电视剧', string[]>
  categoryConfigLoaded?: boolean
  ruleGroupNames: string[]
  sites: CategoryRuleSiteOption[]
  downloaders: string[]
  directoryPresets: CategoryRuleDirPreset[]
  onOpenChange: (open: boolean) => void
  onSave: (next: SubscribeCategoryRule) => Promise<void> | void
  onDelete?: () => Promise<void> | void
  onMove?: (delta: -1 | 1) => Promise<void> | void
}

function appendUnknownSelectOption(
  base: ReadonlyArray<{ value: string; label: string }>,
  currentValue?: string,
): Array<{ value: string; label: string }> {
  const trimmed = (currentValue || '').trim()
  if (!trimmed || base.some(o => o.value === trimmed)) return [...base]
  return [...base, { value: trimmed, label: `${trimmed}（自定义）` }]
}

function validateOptionalRegex(pattern?: string): string | null {
  const s = (pattern || '').trim()
  if (!s) return null
  try {
    new RegExp(s)
    return null
  } catch (err) {
    return err instanceof Error ? err.message : '正则表达式语法无效'
  }
}

/**
 * 订阅二级分类自动填充规则编辑弹窗：
 * 对齐原版 MoviePilot-Neo 三段结构（适用分类 / 资源规格与过滤条件 / 下载目标），
 * 完整支持多选二级分类、分辨率/质量/特效/包含/排除、订阅站点与过滤规则组多选、下载器与保存路径、删除与优先级调序。
 */
export function SubscribeCategoryRuleModal({
  open,
  initial,
  isNew,
  saving = false,
  canMoveUp = false,
  canMoveDown = false,
  categoryOptionsByType,
  categoryConfigLoaded = false,
  ruleGroupNames,
  sites,
  downloaders,
  directoryPresets,
  onOpenChange,
  onSave,
  onDelete,
  onMove,
}: SubscribeCategoryRuleModalProps) {
  const uid = useId()
  const [draft, setDraft] = useState<SubscribeCategoryRule | null>(null)
  const [baselineJson, setBaselineJson] = useState('')
  const [deleteConfirmOpen, setDeleteConfirmOpen] = useState(false)

  // 站点多选 Popover 状态
  const [sitePopoverOpen, setSitePopoverOpen] = useState(false)
  const [siteQuery, setSiteQuery] = useState('')
  // 过滤规则组多选 Popover 状态
  const [groupPopoverOpen, setGroupPopoverOpen] = useState(false)
  const [groupQuery, setGroupQuery] = useState('')
  // 保存路径快捷目录 Popover 状态
  const [pathPopoverOpen, setPathPopoverOpen] = useState(false)

  useEffect(() => {
    if (open && initial) {
      const normalized = normalizeSubscribeCategoryRule(initial)
      setDraft(normalized)
      setBaselineJson(JSON.stringify(normalized))
      setSiteQuery('')
      setGroupQuery('')
      setSitePopoverOpen(false)
      setGroupPopoverOpen(false)
      setPathPopoverOpen(false)
    }
  }, [open, initial])

  const isDirty = Boolean(open && draft && baselineJson && JSON.stringify(draft) !== baselineJson)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  const currentType: '电影' | '电视剧' = draft?.type === '电影' ? '电影' : '电视剧'
  const knownCategories = useMemo(() => {
    const dynamic = categoryOptionsByType[currentType]
    if (dynamic && dynamic.length > 0) return dynamic
    return MEDIA_CATEGORY_PRESETS[currentType]
  }, [categoryOptionsByType, currentType])

  // 合并已知二级分类 + 已选但已从 category.yaml 移除的失效分类
  const mergedCategories = useMemo(() => {
    const knownSet = new Set(knownCategories)
    const items: Array<{ name: string; invalid: boolean }> = knownCategories.map(name => ({ name, invalid: false }))
    for (const c of draft?.categories || []) {
      if (!knownSet.has(c)) {
        knownSet.add(c)
        items.push({ name: c, invalid: categoryConfigLoaded })
      }
    }
    return items
  }, [knownCategories, draft?.categories, categoryConfigLoaded])

  const resolutionOptions = useMemo(
    () => appendUnknownSelectOption(SUBSCRIBE_RESOLUTION_OPTIONS, draft?.resolution),
    [draft?.resolution],
  )
  const qualityOptions = useMemo(
    () => appendUnknownSelectOption(SUBSCRIBE_QUALITY_OPTIONS, draft?.quality),
    [draft?.quality],
  )
  const effectOptions = useMemo(
    () => appendUnknownSelectOption(SUBSCRIBE_EFFECT_OPTIONS, draft?.effect),
    [draft?.effect],
  )
  const downloaderOptions = useMemo(() => {
    const base = [
      { value: '', label: '默认下载器' },
      ...downloaders.map(name => ({ value: name, label: name })),
    ]
    return appendUnknownSelectOption(base, draft?.downloader)
  }, [downloaders, draft?.downloader])

  // 站点选项（合并已选但站点表中缺失/停用的站点，确保无损回显）
  const siteMap = useMemo(() => {
    const map = new Map<number, CategoryRuleSiteOption>()
    for (const s of sites) map.set(s.id, s)
    return map
  }, [sites])

  const allSiteOptions = useMemo(() => {
    const list: Array<CategoryRuleSiteOption & { missing?: boolean }> = [...sites]
    const knownIds = new Set(sites.map(s => s.id))
    for (const id of draft?.sites || []) {
      if (!knownIds.has(id)) {
        knownIds.add(id)
        list.push({ id, name: `已移除站点 #${id}`, is_active: false, missing: true })
      }
    }
    return list
  }, [sites, draft?.sites])

  const filteredSites = useMemo(() => {
    const q = siteQuery.trim().toLowerCase()
    if (!q) return allSiteOptions
    return allSiteOptions.filter(
      s =>
        s.name.toLowerCase().includes(q) ||
        (s.domain && s.domain.toLowerCase().includes(q)) ||
        String(s.id) === q,
    )
  }, [allSiteOptions, siteQuery])

  const ptSites = useMemo(() => filteredSites.filter(s => !s.public), [filteredSites])
  const publicSites = useMemo(() => filteredSites.filter(s => Boolean(s.public)), [filteredSites])
  const hasMixedSiteKinds = useMemo(
    () => allSiteOptions.some(s => !s.public) && allSiteOptions.some(s => Boolean(s.public)),
    [allSiteOptions],
  )

  // 过滤规则组选项（保留已保存但当前已被删除的规则组标注已失效）
  const allGroupOptions = useMemo(() => {
    const known = new Set(ruleGroupNames)
    const items: Array<{ name: string; invalid: boolean }> = ruleGroupNames.map(name => ({ name, invalid: false }))
    for (const g of draft?.filter_groups || []) {
      if (!known.has(g)) {
        known.add(g)
        items.push({ name: g, invalid: ruleGroupNames.length > 0 })
      }
    }
    return items
  }, [ruleGroupNames, draft?.filter_groups])

  const filteredGroups = useMemo(() => {
    const q = groupQuery.trim().toLowerCase()
    if (!q) return allGroupOptions
    return allGroupOptions.filter(g => g.name.toLowerCase().includes(q))
  }, [allGroupOptions, groupQuery])

  const includeError = validateOptionalRegex(draft?.include)
  const excludeError = validateOptionalRegex(draft?.exclude)

  if (!draft) return guardDialog

  const selectedSites = draft.sites || []
  const selectedGroups = draft.filter_groups || []

  const handleTypeChange = (nextType: '电影' | '电视剧') => {
    const validForNext = new Set(
      categoryOptionsByType[nextType]?.length ? categoryOptionsByType[nextType] : MEDIA_CATEGORY_PRESETS[nextType],
    )
    setDraft(prev =>
      prev
        ? {
            ...prev,
            type: nextType,
            categories: prev.categories.filter(c => validForNext.has(c)),
          }
        : prev,
    )
  }

  const toggleCategory = (cat: string) => {
    setDraft(prev => {
      if (!prev) return prev
      const exists = prev.categories.includes(cat)
      return {
        ...prev,
        categories: exists ? prev.categories.filter(c => c !== cat) : [...prev.categories, cat],
      }
    })
  }

  const toggleSite = (siteId: number) => {
    setDraft(prev => {
      if (!prev) return prev
      const cur = prev.sites || []
      const next = cur.includes(siteId) ? cur.filter(id => id !== siteId) : [...cur, siteId]
      return { ...prev, sites: next.length > 0 ? next : undefined }
    })
  }

  const toggleFilterGroup = (name: string) => {
    setDraft(prev => {
      if (!prev) return prev
      const cur = prev.filter_groups || []
      const next = cur.includes(name) ? cur.filter(g => g !== name) : [...cur, name]
      return { ...prev, filter_groups: next.length > 0 ? next : undefined }
    })
  }

  const handleSaveClick = async () => {
    if (draft.categories.length === 0) {
      toast.error('请至少选择一个适用的二级分类')
      return
    }
    if (includeError) {
      toast.error(`「包含」正则表达式无效：${includeError}`)
      return
    }
    if (excludeError) {
      toast.error(`「排除」正则表达式无效：${excludeError}`)
      return
    }
    await onSave(draft)
  }

  return (
    <>
      <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>{isNew ? '添加分类自动填充规则' : '编辑分类自动填充规则'}</DialogTitle>
            <DialogDescription>为选中的二级分类自动填充默认订阅过滤与下载配置，仅填充订阅中原本为空的字段</DialogDescription>
          </DialogHeader>

          <DialogBody className="space-y-4">
            {/* 1. 适用分类 */}
            <section className="mp-well p-3.5 space-y-3">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-semibold text-[var(--fg-primary)]">适用分类</span>
                <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                  已选 {draft.categories.length} 个二级分类
                </span>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-12 gap-3 items-start">
                <div className="sm:col-span-4">
                  <Label htmlFor={`${uid}-type`}>媒体类型</Label>
                  <Select
                    id={`${uid}-type`}
                    value={draft.type}
                    onValueChange={v => handleTypeChange(v === '电影' ? '电影' : '电视剧')}
                    options={[
                      { value: '电影', label: '电影' },
                      { value: '电视剧', label: '电视剧' },
                    ]}
                  />
                </div>
                <div className="sm:col-span-8">
                  <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">
                    适用二级分类（可多选）
                  </div>
                  <div className="flex flex-wrap gap-1.5 pt-0.5">
                    {mergedCategories.map(item => {
                      const active = draft.categories.includes(item.name)
                      return (
                        <button
                          key={item.name}
                          type="button"
                          onClick={() => toggleCategory(item.name)}
                          className={cn(
                            'px-2.5 py-1 rounded-lg text-xs font-medium inline-flex items-center gap-1.5 border transition-colors cursor-pointer',
                            active
                              ? item.invalid
                                ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)] border-[var(--status-warn)]/40'
                                : 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
                              : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-subtle)] hover:border-[var(--border-strong)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          {active && <Check className="h-3 w-3 stroke-[2.5] shrink-0" />}
                          <span>{item.invalid ? `${item.name}（已失效）` : item.name}</span>
                        </button>
                      )
                    })}
                  </div>
                </div>
              </div>
            </section>

            {/* 2. 资源规格与过滤条件 */}
            <section className="mp-well p-3.5 space-y-3">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-semibold text-[var(--fg-primary)]">资源规格与过滤条件</span>
                <span className="text-[11px] text-[var(--fg-muted)]">留空项沿用订阅默认</span>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                <div>
                  <Label htmlFor={`${uid}-resolution`}>分辨率</Label>
                  <Select
                    id={`${uid}-resolution`}
                    value={draft.resolution || ''}
                    onValueChange={v => setDraft(prev => (prev ? { ...prev, resolution: v || undefined } : prev))}
                    options={resolutionOptions}
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-quality`}>质量</Label>
                  <Select
                    id={`${uid}-quality`}
                    value={draft.quality || ''}
                    onValueChange={v => setDraft(prev => (prev ? { ...prev, quality: v || undefined } : prev))}
                    options={qualityOptions}
                  />
                </div>
                <div>
                  <Label htmlFor={`${uid}-effect`}>特效</Label>
                  <Select
                    id={`${uid}-effect`}
                    value={draft.effect || ''}
                    onValueChange={v => setDraft(prev => (prev ? { ...prev, effect: v || undefined } : prev))}
                    options={effectOptions}
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label htmlFor={`${uid}-include`}>包含（关键词或正则）</Label>
                  <Input
                    id={`${uid}-include`}
                    name="mp-autofill-include"
                    autoComplete="off"
                    data-1p-ignore
                    data-lpignore="true"
                    value={draft.include || ''}
                    onChange={e => setDraft(prev => (prev ? { ...prev, include: e.target.value || undefined } : prev))}
                    placeholder="如：ADWeb|FRDS 或 中字"
                    className={cn('font-mono text-xs', includeError && 'border-[var(--status-err)]')}
                  />
                  {includeError && (
                    <p className="mt-1 text-[11px] text-[var(--status-err)] flex items-center gap-1">
                      <AlertCircle className="h-3 w-3 shrink-0" />
                      <span className="truncate">{includeError}</span>
                    </p>
                  )}
                </div>
                <div>
                  <Label htmlFor={`${uid}-exclude`}>排除（关键词或正则）</Label>
                  <Input
                    id={`${uid}-exclude`}
                    name="mp-autofill-exclude"
                    autoComplete="off"
                    data-1p-ignore
                    data-lpignore="true"
                    value={draft.exclude || ''}
                    onChange={e => setDraft(prev => (prev ? { ...prev, exclude: e.target.value || undefined } : prev))}
                    placeholder="如：CAM|TC|国语"
                    className={cn('font-mono text-xs', excludeError && 'border-[var(--status-err)]')}
                  />
                  {excludeError && (
                    <p className="mt-1 text-[11px] text-[var(--status-err)] flex items-center gap-1">
                      <AlertCircle className="h-3 w-3 shrink-0" />
                      <span className="truncate">{excludeError}</span>
                    </p>
                  )}
                </div>
              </div>

              {/* 订阅站点多选 + 过滤规则组多选 */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                {/* 订阅站点 */}
                <div>
                  <div className="flex items-center justify-between mb-1">
                    <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0">订阅站点</div>
                    <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                      {selectedSites.length > 0 ? `已选 ${selectedSites.length} 站` : '跟随系统默认'}
                    </span>
                  </div>
                  <Popover
                    open={sitePopoverOpen}
                    onOpenChange={nextOpen => {
                      setSitePopoverOpen(nextOpen)
                      if (!nextOpen) setSiteQuery('')
                    }}
                  >
                    <PopoverTrigger asChild>
                      <div
                        role="combobox"
                        aria-expanded={sitePopoverOpen}
                        aria-label="选择分类规则订阅站点"
                        tabIndex={0}
                        onKeyDown={e => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            setSitePopoverOpen(v => !v)
                          }
                        }}
                        className="min-h-[36px] w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 py-1.5 border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:outline-none flex items-center justify-between gap-2 cursor-pointer transition-colors"
                      >
                        <div className="flex flex-wrap items-center gap-1 flex-1 min-w-0">
                          {selectedSites.length === 0 ? (
                            <span className="text-xs text-[var(--fg-muted)] truncate">留空跟随系统订阅站点</span>
                          ) : (
                            <>
                              {selectedSites.slice(0, 3).map(id => {
                                const site = siteMap.get(id)
                                const label = site ? site.name : `站点 #${id}`
                                const inactive = !site || site.is_active === false
                                return (
                                  <span
                                    key={id}
                                    className={cn(
                                      'inline-flex items-center gap-1 h-[22px] pl-2 pr-1 rounded-md text-[11px] font-medium max-w-full',
                                      inactive
                                        ? 'bg-[var(--tile-bg)] text-[var(--fg-muted)]'
                                        : 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
                                    )}
                                  >
                                    <span className="truncate">{label}</span>
                                    <button
                                      type="button"
                                      aria-label={`移除站点 ${label}`}
                                      onClick={e => {
                                        e.stopPropagation()
                                        toggleSite(id)
                                      }}
                                      className="h-3.5 w-3.5 rounded hover:bg-black/15 inline-flex items-center justify-center cursor-pointer shrink-0"
                                    >
                                      <X className="h-2.5 w-2.5" />
                                    </button>
                                  </span>
                                )
                              })}
                              {selectedSites.length > 3 && (
                                <span className="inline-flex items-center h-[22px] px-1.5 rounded-md text-[11px] tabular-nums bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                                  +{selectedSites.length - 3}
                                </span>
                              )}
                            </>
                          )}
                        </div>
                        <div className="flex items-center gap-1 shrink-0">
                          {selectedSites.length > 0 && (
                            <button
                              type="button"
                              aria-label="清空订阅站点"
                              onClick={e => {
                                e.stopPropagation()
                                setDraft(prev => (prev ? { ...prev, sites: undefined } : prev))
                              }}
                              className="h-5 w-5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center cursor-pointer"
                            >
                              <X className="h-3 w-3" />
                            </button>
                          )}
                          <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                        </div>
                      </div>
                    </PopoverTrigger>
                    <PopoverContent align="start" className="w-[var(--radix-popover-trigger-width)] min-w-[272px] p-2 space-y-2">
                      <div className="relative">
                        <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                        <Input
                          value={siteQuery}
                          onChange={e => setSiteQuery(e.target.value)}
                          placeholder="搜索站点名称或域名..."
                          className="pl-8 h-8 text-xs"
                        />
                      </div>
                      {hasMixedSiteKinds && (
                        <div className="flex flex-wrap items-center gap-1 px-0.5">
                          <button
                            type="button"
                            onClick={() =>
                              setDraft(prev => (prev ? { ...prev, sites: sites.filter(s => !s.public).map(s => s.id) } : prev))
                            }
                            className="px-2 py-0.5 rounded-md text-[11px] font-medium bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] cursor-pointer"
                          >
                            仅 PT
                          </button>
                          <button
                            type="button"
                            onClick={() =>
                              setDraft(prev => (prev ? { ...prev, sites: sites.filter(s => Boolean(s.public)).map(s => s.id) } : prev))
                            }
                            className="px-2 py-0.5 rounded-md text-[11px] font-medium bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] cursor-pointer"
                          >
                            仅公开站
                          </button>
                          {selectedSites.length > 0 && (
                            <button
                              type="button"
                              onClick={() => setDraft(prev => (prev ? { ...prev, sites: undefined } : prev))}
                              className="ml-auto px-1.5 py-0.5 rounded-md text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                            >
                              清空
                            </button>
                          )}
                        </div>
                      )}
                      <div className="max-h-52 overflow-y-auto space-y-0.5 pr-0.5">
                        {filteredSites.length === 0 ? (
                          <div className="py-4 text-center text-xs text-[var(--fg-muted)]">无匹配站点</div>
                        ) : (
                          [
                            { label: hasMixedSiteKinds ? 'PT 站点' : '', items: ptSites },
                            { label: hasMixedSiteKinds ? '公开 BT 站' : '', items: publicSites },
                          ]
                            .filter(g => g.items.length > 0)
                            .map(group => (
                              <div key={group.label || 'all'} className="space-y-0.5">
                                {group.label && (
                                  <div className="px-2 pt-1 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">
                                    {group.label}（{group.items.length}）
                                  </div>
                                )}
                                {group.items.map(site => {
                                  const active = selectedSites.includes(site.id)
                                  return (
                                    <button
                                      key={site.id}
                                      type="button"
                                      onClick={() => toggleSite(site.id)}
                                      className={cn(
                                        'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                                        active
                                          ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                                          : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                                        site.is_active === false && !active && 'opacity-65',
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
                                        <StatusDot status={site.is_active === false ? 'idle' : 'ok'} />
                                        <span className="truncate">{site.name}</span>
                                      </span>
                                      {site.domain && (
                                        <span className="text-[11px] text-[var(--fg-muted)] truncate max-w-[100px]">
                                          {site.domain}
                                        </span>
                                      )}
                                    </button>
                                  )
                                })}
                              </div>
                            ))
                        )}
                      </div>
                      <div className="pt-1.5 border-t border-[var(--border-subtle)] flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
                        <span>{selectedSites.length > 0 ? `已选 ${selectedSites.length} 站` : '留空跟随系统默认'}</span>
                        <button
                          type="button"
                          onClick={() => setSitePopoverOpen(false)}
                          className="px-2 py-0.5 rounded-md bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium cursor-pointer"
                        >
                          完成
                        </button>
                      </div>
                    </PopoverContent>
                  </Popover>
                </div>

                {/* 过滤规则组多选 */}
                <div>
                  <div className="flex items-center justify-between mb-1">
                    <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0">
                      过滤规则组（可多选）
                    </div>
                    <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                      {selectedGroups.length > 0 ? `已选 ${selectedGroups.length} 组` : '跟随全局默认'}
                    </span>
                  </div>
                  <Popover
                    open={groupPopoverOpen}
                    onOpenChange={nextOpen => {
                      setGroupPopoverOpen(nextOpen)
                      if (!nextOpen) setGroupQuery('')
                    }}
                  >
                    <PopoverTrigger asChild>
                      <div
                        role="combobox"
                        aria-expanded={groupPopoverOpen}
                        aria-label="选择分类规则过滤规则组"
                        tabIndex={0}
                        onKeyDown={e => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            setGroupPopoverOpen(v => !v)
                          }
                        }}
                        className="min-h-[36px] w-full rounded-lg bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] px-2.5 py-1.5 border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:outline-none flex items-center justify-between gap-2 cursor-pointer transition-colors"
                      >
                        <div className="flex flex-wrap items-center gap-1 flex-1 min-w-0">
                          {selectedGroups.length === 0 ? (
                            <span className="text-xs text-[var(--fg-muted)] truncate">留空跟随系统默认规则组</span>
                          ) : (
                            <>
                              {selectedGroups.slice(0, 3).map((name, idx) => (
                                <span
                                  key={name}
                                  className="inline-flex items-center gap-1 h-[22px] pl-1.5 pr-1 rounded-md text-[11px] font-medium bg-[var(--accent-soft)] text-[var(--accent-text)] max-w-full"
                                >
                                  <span className="text-[11px] tabular-nums opacity-80">{idx + 1}.</span>
                                  <span className="truncate">{name}</span>
                                  <button
                                    type="button"
                                    aria-label={`移除规则组 ${name}`}
                                    onClick={e => {
                                      e.stopPropagation()
                                      toggleFilterGroup(name)
                                    }}
                                    className="h-3.5 w-3.5 rounded hover:bg-black/15 inline-flex items-center justify-center cursor-pointer shrink-0"
                                  >
                                    <X className="h-2.5 w-2.5" />
                                  </button>
                                </span>
                              ))}
                              {selectedGroups.length > 3 && (
                                <span className="inline-flex items-center h-[22px] px-1.5 rounded-md text-[11px] tabular-nums bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                                  +{selectedGroups.length - 3}
                                </span>
                              )}
                            </>
                          )}
                        </div>
                        <div className="flex items-center gap-1 shrink-0">
                          {selectedGroups.length > 0 && (
                            <button
                              type="button"
                              aria-label="清空过滤规则组"
                              onClick={e => {
                                e.stopPropagation()
                                setDraft(prev => (prev ? { ...prev, filter_groups: undefined } : prev))
                              }}
                              className="h-5 w-5 rounded hover:bg-[var(--tile-hover-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center justify-center cursor-pointer"
                            >
                              <X className="h-3 w-3" />
                            </button>
                          )}
                          <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                        </div>
                      </div>
                    </PopoverTrigger>
                    <PopoverContent align="start" className="w-[var(--radix-popover-trigger-width)] min-w-[260px] p-2 space-y-2">
                      {allGroupOptions.length > 5 && (
                        <div className="relative">
                          <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                          <Input
                            value={groupQuery}
                            onChange={e => setGroupQuery(e.target.value)}
                            placeholder="搜索规则组名称..."
                            className="pl-8 h-8 text-xs"
                          />
                        </div>
                      )}
                      <div className="max-h-52 overflow-y-auto space-y-0.5 pr-0.5">
                        {filteredGroups.length === 0 ? (
                          <div className="py-4 text-center text-xs text-[var(--fg-muted)]">暂无可选规则组</div>
                        ) : (
                          filteredGroups.map(item => {
                            const orderIdx = selectedGroups.indexOf(item.name)
                            const active = orderIdx >= 0
                            return (
                              <button
                                key={item.name}
                                type="button"
                                onClick={() => toggleFilterGroup(item.name)}
                                className={cn(
                                  'w-full px-2 py-1.5 rounded-md text-xs flex items-center justify-between gap-2 text-left cursor-pointer transition-colors',
                                  active
                                    ? 'bg-[var(--accent-soft)] text-[var(--fg-primary)] font-medium'
                                    : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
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
                                  <span className="truncate">
                                    {item.invalid ? `${item.name}（已失效）` : item.name}
                                  </span>
                                </span>
                                {active && (
                                  <span className="text-[11px] px-1.5 py-0.5 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-text)] font-semibold tabular-nums shrink-0">
                                    #{orderIdx + 1}
                                  </span>
                                )}
                              </button>
                            )
                          })
                        )}
                      </div>
                      <div className="pt-1.5 border-t border-[var(--border-subtle)] flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
                        <span>{selectedGroups.length > 0 ? `已选 ${selectedGroups.length} 组` : '留空跟随全局默认'}</span>
                        <button
                          type="button"
                          onClick={() => setGroupPopoverOpen(false)}
                          className="px-2 py-0.5 rounded-md bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium cursor-pointer"
                        >
                          完成
                        </button>
                      </div>
                    </PopoverContent>
                  </Popover>
                </div>
              </div>
            </section>

            {/* 3. 下载目标 */}
            <section className="mp-well p-3.5 space-y-3">
              <span className="text-xs font-semibold text-[var(--fg-primary)] block">下载目标</span>
              <div className="grid grid-cols-1 sm:grid-cols-12 gap-3 items-start">
                <div className="sm:col-span-4">
                  <Label htmlFor={`${uid}-downloader`}>下载器</Label>
                  <Select
                    id={`${uid}-downloader`}
                    value={draft.downloader || ''}
                    onValueChange={v => setDraft(prev => (prev ? { ...prev, downloader: v || undefined } : prev))}
                    options={downloaderOptions}
                  />
                </div>
                <div className="sm:col-span-8">
                  <Label htmlFor={`${uid}-save-path`}>保存路径（可选）</Label>
                  <div className="flex items-center gap-1.5">
                    <Input
                      id={`${uid}-save-path`}
                      name="mp-autofill-save-path"
                      autoComplete="off"
                      data-1p-ignore
                      data-lpignore="true"
                      value={draft.save_path || ''}
                      onChange={e => setDraft(prev => (prev ? { ...prev, save_path: e.target.value || undefined } : prev))}
                      placeholder="留空自动分配，支持 {name} 占位符"
                      className="font-mono text-xs flex-1"
                    />
                    {directoryPresets.length > 0 && (
                      <Popover open={pathPopoverOpen} onOpenChange={setPathPopoverOpen}>
                        <PopoverTrigger asChild>
                          <Button
                            type="button"
                            size="icon"
                            variant="secondary"
                            title="从已配置下载目录快速填入"
                            aria-label="选择已配置下载目录"
                            className="h-9 w-9 shrink-0"
                          >
                            <FolderOpen className="h-4 w-4" />
                          </Button>
                        </PopoverTrigger>
                        <PopoverContent align="end" className="w-72 p-1.5 space-y-0.5">
                          <div className="px-2 py-1 text-[11px] font-medium text-[var(--fg-muted)]">
                            已配置下载目录
                          </div>
                          {directoryPresets.map(dir => (
                            <button
                              key={`${dir.label}-${dir.path}`}
                              type="button"
                              onClick={() => {
                                setDraft(prev => (prev ? { ...prev, save_path: dir.path } : prev))
                                setPathPopoverOpen(false)
                              }}
                              className="w-full px-2 py-1.5 rounded-md text-left hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
                            >
                              <div className="text-xs font-medium text-[var(--fg-primary)] truncate">{dir.label}</div>
                              <div className="text-[11px] font-mono text-[var(--fg-muted)] truncate">{dir.path}</div>
                            </button>
                          ))}
                        </PopoverContent>
                      </Popover>
                    )}
                  </div>
                </div>
              </div>
            </section>
          </DialogBody>

          <DialogFooter className="justify-between">
            <div className="flex items-center gap-1.5">
              {!isNew && onDelete && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  disabled={saving}
                  onClick={() => setDeleteConfirmOpen(true)}
                  aria-label="删除分类自动填充规则"
                  className="text-[var(--status-err)] hover:bg-[var(--status-err-soft)] hover:text-[var(--status-err)]"
                >
                  <Trash2 className="h-3.5 w-3.5" /> 删除
                </Button>
              )}
              {!isNew && onMove && (canMoveUp || canMoveDown) && (
                <div className="flex items-center gap-1 pl-1 border-l border-[var(--border-subtle)]">
                  <Button
                    type="button"
                    size="icon"
                    variant="ghost"
                    disabled={saving || !canMoveUp}
                    onClick={() => void onMove(-1)}
                    title="上移优先级（同分类以靠前规则为准）"
                    aria-label="上移优先级"
                    className="h-7 w-7"
                  >
                    <ArrowUp className="h-3.5 w-3.5" />
                  </Button>
                  <Button
                    type="button"
                    size="icon"
                    variant="ghost"
                    disabled={saving || !canMoveDown}
                    onClick={() => void onMove(1)}
                    title="下移优先级（同分类以靠前规则为准）"
                    aria-label="下移优先级"
                    className="h-7 w-7"
                  >
                    <ArrowDown className="h-3.5 w-3.5" />
                  </Button>
                </div>
              )}
            </div>

            <div className="flex items-center gap-2">
              <Button variant="ghost" size="sm" disabled={saving} onClick={() => confirmLeave(() => onOpenChange(false))}>
                取消
              </Button>
              <Button variant="primary" size="sm" loading={saving} onClick={() => void handleSaveClick()}>
                <Save className="h-3.5 w-3.5" /> 保存规则
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <DangerConfirmDialog
        open={deleteConfirmOpen}
        onOpenChange={setDeleteConfirmOpen}
        title="删除分类自动填充规则"
        description={`确认删除「${draft.type} · ${draft.categories.join('、') || '未命名'}」自动填充规则？删除后不再对新建订阅生效。`}
        confirmText="删除规则"
        onConfirm={async () => {
          setDeleteConfirmOpen(false)
          if (onDelete) await onDelete()
        }}
      />
      {guardDialog}
    </>
  )
}
