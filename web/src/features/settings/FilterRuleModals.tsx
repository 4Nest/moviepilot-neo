import { useEffect, useId, useMemo, useState } from 'react'
import {
  ArrowDown,
  ArrowUp,
  Bookmark,
  ChevronDown,
  ChevronRight,
  Plus,
  Save,
  Trash2,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Input,
  Label,
  NumberInput,
  SegmentedControl,
  Select,
  Switch,
  cn,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import {
  CODEC_OPTIONS,
  DYNAMIC_OPTION_ITEMS,
  FILTER_PROFILE_TEMPLATES,
  L2_TIER_QUICK_PRESETS,
  L3_FEATURE_CATALOG,
  MEDIA_CATEGORY_PRESETS,
  RESOLUTION_OPTIONS,
  SOURCE_OPTION_ITEMS,
  formatDynamicRangeLabel,
  normalizeDynamicRangeValue,
  type CustomFilterRule,
  type L2QualityTier,
  type L3WeightRule,
  type StructuredFilterProfile,
} from './settingsTypes'
import { FieldHelpTip, SettingSwitchTile } from './SettingCards'

type ChipItem = string | { value: string; label: string }

function normalizeChipItems(options: ChipItem[]): Array<{ value: string; label: string }> {
  return options.map(opt => (typeof opt === 'string' ? { value: opt, label: opt } : opt))
}

function MultiChipToggle({
  options,
  selected,
  onChange,
  tone = 'accent',
}: {
  options: ChipItem[]
  selected: string[]
  onChange: (next: string[]) => void
  tone?: 'accent' | 'danger'
}) {
  const items = normalizeChipItems(options)
  const toggle = (val: string) => {
    if (selected.includes(val)) onChange(selected.filter(x => x !== val))
    else onChange([...selected, val])
  }
  return (
    <div className="flex flex-wrap gap-1.5">
      {items.map(opt => {
        const active = selected.includes(opt.value)
        return (
          <button
            key={opt.value}
            type="button"
            onClick={() => toggle(opt.value)}
            className={cn(
              'h-7 px-2.5 rounded-md text-xs font-medium transition-colors cursor-pointer inline-flex items-center gap-1 border',
              active
                ? tone === 'danger'
                  ? 'bg-[var(--status-err-soft)] text-[var(--status-err)] border-[var(--status-err)]/35'
                  : 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--tile-selected-border)]'
                : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
            )}
          >
            <span>{opt.label}</span>
          </button>
        )
      })}
    </div>
  )
}

type L3RuleKind = 'feature' | 'team' | 'regex' | 'rule'

function detectL3RuleKind(w: L3WeightRule): { kind: L3RuleKind; value: string } {
  if (w.rule_id && w.rule_id.trim()) {
    return { kind: 'rule', value: w.rule_id.trim() }
  }
  const feat = String(w.feature || '').trim()
  if (feat.toLowerCase().startsWith('rule:')) {
    return { kind: 'rule', value: feat.slice(5).trim() }
  }
  if (feat.toLowerCase().startsWith('team:')) {
    return { kind: 'team', value: feat.slice(5).trim() }
  }
  if (feat) {
    return { kind: 'feature', value: feat }
  }
  return { kind: 'regex', value: String(w.regex || '').trim() }
}

function summarizeTier(tier: L2QualityTier, ruleNameMap: Map<string, string>): string {
  const parts: string[] = []
  if (tier.resolutions?.length) parts.push(tier.resolutions.join('/'))
  if (tier.sources?.length) parts.push(tier.sources.join('/'))
  if (tier.video_codecs?.length) parts.push(tier.video_codecs.join('/'))
  if (tier.dynamic_ranges?.length) parts.push(tier.dynamic_ranges.map(formatDynamicRangeLabel).join('/'))
  if (tier.match_regex?.trim()) parts.push(`限定: ${tier.match_regex.trim()}`)
  if (tier.custom_rule_ids?.length) {
    const names = tier.custom_rule_ids.map(id => ruleNameMap.get(id) || id)
    parts.push(`关联: ${names.join('+')}`)
  }
  return parts.length > 0 ? parts.join(' · ') : '不限条件（兜底档）'
}

// ==================== 1. L1-L3 过滤规则组编辑弹窗（一体化简洁布局） ====================

export function FilterRuleGroupModal({
  open,
  initial,
  isNew,
  saving,
  customRules = [],
  onOpenChange,
  onSave,
}: {
  open: boolean
  initial: StructuredFilterProfile | null
  isNew: boolean
  saving?: boolean
  /** 仅用于兼容回显存量已绑定的旧自定义规则 ID，不干扰常规新建/编辑界面 */
  customRules?: CustomFilterRule[]
  onOpenChange: (open: boolean) => void
  onSave: (next: StructuredFilterProfile) => void
}) {
  const uid = useId()
  const [draft, setDraft] = useState<StructuredFilterProfile | null>(null)
  const [baselineJson, setBaselineJson] = useState<string>('')
  const [layerTab, setLayerTab] = useState<'l1' | 'l2' | 'l3'>('l1')
  const [expandedTierIdx, setExpandedTierIdx] = useState<number>(0)

  const ruleNameMap = useMemo(() => new Map(customRules.map(r => [r.id, r.name])), [customRules])

  useEffect(() => {
    if (open && initial) {
      const cloned = structuredClone(initial)
      cloned.l1 = cloned.l1 || {}
      cloned.l2_tiers = (Array.isArray(cloned.l2_tiers) ? cloned.l2_tiers : []).map(t => ({
        ...t,
        dynamic_ranges: Array.isArray(t.dynamic_ranges)
          ? Array.from(new Set(t.dynamic_ranges.map(normalizeDynamicRangeValue).filter(Boolean)))
          : [],
        custom_rule_ids: Array.isArray(t.custom_rule_ids) ? t.custom_rule_ids : [],
      }))
      cloned.l3_weights = Array.isArray(cloned.l3_weights) ? cloned.l3_weights : []
      setDraft(cloned)
      setBaselineJson(JSON.stringify(cloned))
      setLayerTab('l1')
      setExpandedTierIdx(0)
    }
  }, [open, initial])

  const isDirty = Boolean(open && draft && baselineJson && JSON.stringify(draft) !== baselineJson)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  if (!draft) return guardDialog

  const updateL1 = <K extends keyof StructuredFilterProfile['l1']>(k: K, v: StructuredFilterProfile['l1'][K]) =>
    setDraft(prev => (prev ? { ...prev, l1: { ...prev.l1, [k]: v } } : prev))

  const removeLegacyL1Rule = (field: 'include_rule_ids' | 'exclude_rule_ids', ruleId: string) =>
    setDraft(prev =>
      prev
        ? {
            ...prev,
            l1: {
              ...prev.l1,
              [field]: (prev.l1[field] || []).filter(x => x !== ruleId),
            },
          }
        : prev,
    )

  const applyTemplate = (tplId: string) => {
    const tpl = FILTER_PROFILE_TEMPLATES.find(t => t.id === tplId)
    if (!tpl) return
    const keepName =
      draft.name.trim() && !/^规则组\s*\d+$/.test(draft.name.trim()) && draft.name.trim() !== '默认 4K 洗版'
        ? draft.name.trim()
        : tpl.label
    const built = tpl.build(keepName)
    setDraft(built)
    setExpandedTierIdx(0)
    toast.success(`已套用「${tpl.label}」预设`)
  }

  const updateTier = (idx: number, patch: Partial<L2QualityTier>) =>
    setDraft(prev => {
      if (!prev) return prev
      const next = [...prev.l2_tiers]
      next[idx] = { ...next[idx], ...patch }
      return { ...prev, l2_tiers: next }
    })

  const moveTier = (idx: number, dir: -1 | 1) =>
    setDraft(prev => {
      if (!prev) return prev
      const target = idx + dir
      if (target < 0 || target >= prev.l2_tiers.length) return prev
      const next = [...prev.l2_tiers]
      ;[next[idx], next[target]] = [next[target], next[idx]]
      return { ...prev, l2_tiers: next }
    })

  const addTier = (preset?: L2QualityTier) => {
    setDraft(prev => {
      if (!prev) return prev
      const nextTier: L2QualityTier = preset
        ? structuredClone(preset)
        : {
            name: `档位 ${prev.l2_tiers.length + 1}`,
            resolutions: ['1080p'],
            sources: ['WEB-DL'],
            video_codecs: [],
            dynamic_ranges: [],
            custom_rule_ids: [],
          }
      const nextIdx = prev.l2_tiers.length
      setExpandedTierIdx(nextIdx)
      return {
        ...prev,
        l2_tiers: [...prev.l2_tiers, nextTier],
      }
    })
  }

  const removeTier = (idx: number) => {
    setDraft(prev => {
      if (!prev) return prev
      const next = prev.l2_tiers.filter((_, i) => i !== idx)
      setExpandedTierIdx(curr => (curr >= next.length ? Math.max(0, next.length - 1) : curr))
      return { ...prev, l2_tiers: next }
    })
  }

  const updateWeight = (idx: number, patch: Partial<L3WeightRule>) =>
    setDraft(prev => {
      if (!prev) return prev
      const next = [...prev.l3_weights]
      next[idx] = { ...next[idx], ...patch }
      return { ...prev, l3_weights: next }
    })

  const setWeightByKind = (idx: number, kind: L3RuleKind, rawVal: string, autoLabel?: string) => {
    setDraft(prev => {
      if (!prev) return prev
      const next = [...prev.l3_weights]
      const old = next[idx]
      const updated: L3WeightRule = {
        id: old.id || `w-${Date.now()}-${idx}`,
        label: autoLabel ?? old.label,
        weight: old.weight,
      }
      if (kind === 'feature') {
        updated.feature = rawVal
      } else if (kind === 'rule') {
        updated.rule_id = rawVal
        updated.feature = rawVal ? `rule:${rawVal}` : ''
      } else if (kind === 'team') {
        updated.feature = rawVal.trim() ? `team:${rawVal.trim()}` : 'team:'
      } else {
        updated.regex = rawVal
      }
      next[idx] = updated
      return { ...prev, l3_weights: next }
    })
  }

  const addWeightFeature = (featValue: string) => {
    const meta = L3_FEATURE_CATALOG.find(f => f.value === featValue)
    if (!meta) return
    setDraft(prev =>
      prev
        ? {
            ...prev,
            l3_weights: [
              ...prev.l3_weights,
              {
                id: `w-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`,
                label: meta.shortLabel,
                feature: meta.value,
                weight: meta.defaultWeight,
              },
            ],
          }
        : prev,
    )
  }

  const addWeightKind = (kind: Exclude<L3RuleKind, 'rule'>) => {
    setDraft(prev => {
      if (!prev) return prev
      const uid = `w-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`
      if (kind === 'team') {
        return {
          ...prev,
          l3_weights: [
            ...prev.l3_weights,
            { id: uid, label: '制作组偏好', feature: 'team:', weight: 20 },
          ],
        }
      }
      if (kind === 'regex') {
        return {
          ...prev,
          l3_weights: [
            ...prev.l3_weights,
            { id: uid, label: '关键词加分', regex: '', weight: 15 },
          ],
        }
      }
      const fallback = L3_FEATURE_CATALOG[0]
      return {
        ...prev,
        l3_weights: [
          ...prev.l3_weights,
          { id: uid, label: fallback.shortLabel, feature: fallback.value, weight: fallback.defaultWeight },
        ],
      }
    })
  }

  const removeWeight = (idx: number) =>
    setDraft(prev => (prev ? { ...prev, l3_weights: prev.l3_weights.filter((_, i) => i !== idx) } : prev))

  const handleSubmit = () => {
    if (!draft.name.trim()) {
      toast.error('请填写规则组名称')
      return
    }
    const cleanPatterns = (arr?: string[]) =>
      (arr || []).map(s => s.trim()).filter(Boolean)

    const validWeights = draft.l3_weights.filter(w => {
      const feat = String(w.feature || '').trim()
      if (feat && feat !== 'team:' && feat !== 'rule:') return true
      if (String(w.rule_id || '').trim()) return true
      if (String(w.regex || '').trim()) return true
      return false
    })

    onSave({
      ...draft,
      name: draft.name.trim(),
      l1: {
        ...draft.l1,
        include_patterns: cleanPatterns(draft.l1.include_patterns),
        exclude_patterns: cleanPatterns(draft.l1.exclude_patterns),
      },
      l3_weights: validWeights,
    })
  }

  const l1IncludeText = (draft.l1.include_patterns || []).join('\n')
  const l1ExcludeText = (draft.l1.exclude_patterns || []).join('\n')
  const legacyIncludeIds = draft.l1.include_rule_ids || []
  const legacyExcludeIds = draft.l1.exclude_rule_ids || []
  const hasLegacyL1Rules = legacyIncludeIds.length > 0 || legacyExcludeIds.length > 0

  const featureSelectOptions = L3_FEATURE_CATALOG.map(f => ({
    value: f.value,
    label: f.label,
  }))

  const customRuleSelectOptions = customRules.map(r => ({
    value: r.id,
    label: r.name,
  }))

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="lg">
        <DialogHeader className="pr-10">
          <div className="flex items-start justify-between gap-3">
            <div className="min-w-0">
              <DialogTitle>{isNew ? '新建过滤规则组' : `编辑规则组 · ${initial?.name}`}</DialogTitle>
              <DialogDescription>三层过滤机制（L1-L3）：硬门槛淘汰 → 品质分档洗版 → 特征加权择优</DialogDescription>
            </div>

            {/* 场景预设收敛为单按钮下拉，减少主画布视觉噪音 */}
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="xs" variant="secondary" className="shrink-0 mt-0.5">
                  <Bookmark className="h-3 w-3" />
                  <span>套用预设</span>
                  <ChevronDown className="h-3 w-3 opacity-70" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-60">
                {FILTER_PROFILE_TEMPLATES.map(tpl => (
                  <DropdownMenuItem
                    key={tpl.id}
                    onClick={() => applyTemplate(tpl.id)}
                    className="flex-col items-start gap-0.5 py-2"
                  >
                    <span className="font-medium text-[var(--fg-primary)]">{tpl.label}</span>
                    <span className="text-[11px] text-[var(--fg-muted)]">{tpl.hint}</span>
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </DialogHeader>

        <DialogBody className="space-y-4">
          {/* 基本信息行：名称 + 适用媒体 + 洗版分差 */}
          <div className="grid grid-cols-1 sm:grid-cols-[minmax(0,1fr)_144px_144px] gap-3">
            <div>
              <Label htmlFor="filter-profile-name">规则组名称</Label>
              <Input
                id="filter-profile-name"
                value={draft.name}
                onChange={e => setDraft(prev => (prev ? { ...prev, name: e.target.value } : prev))}
                placeholder="如：华语电影 / 日番 / 全局前置"
              />
            </div>
            <div>
              <Label htmlFor={`${uid}-media-type`}>适用媒体</Label>
              <Select
                id={`${uid}-media-type`}
                value={draft.media_type || ''}
                onValueChange={v =>
                  setDraft(prev =>
                    prev
                      ? {
                          ...prev,
                          media_type: v,
                          category: v ? prev.category : '',
                        }
                      : prev,
                  )
                }
                options={[
                  { value: '', label: '全部媒体' },
                  { value: '电影', label: '电影' },
                  { value: '电视剧', label: '电视剧' },
                ]}
              />
            </div>
            <div>
              <div className="flex items-center gap-1 mb-1.5">
                <Label htmlFor="filter-upgrade-delta" className="mb-0">
                  同档洗版分差
                </Label>
                <FieldHelpTip
                  label="同档洗版分差"
                  summary="同一画质档位内，新种子加权分至少超过已入库旧版多少分才触发自动升级替换。"
                  recommended="20 分（避免微小差异频繁洗版）"
                />
              </div>
              <NumberInput
                id="filter-upgrade-delta"
                aria-label="同档洗版分差"
                min={1}
                unit="分"
                disabled={Boolean(draft.is_pre_filter)}
                value={draft.upgrade_min_delta ?? 20}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, upgrade_min_delta: v } : prev))}
              />
            </div>
          </div>

          {/* 角色开关（全局前置门禁） + 二级分类多选路由 */}
          <div className="mp-well p-3 space-y-2.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="min-w-0">
                <div className="text-xs font-medium text-[var(--fg-primary)]">作为前置门禁规则组（自动叠加 L1 红线）</div>
                <div className="text-[11px] text-[var(--fg-muted)]">
                  开启后仅执行 L1 硬门槛，并在所有大类规则组评分前自动串联生效（改一次全局同步）。
                </div>
              </div>
              <Switch
                aria-label="作为前置门禁规则组"
                checked={Boolean(draft.is_pre_filter)}
                onCheckedChange={v => {
                  setDraft(prev => (prev ? { ...prev, is_pre_filter: v, category: v ? '' : prev.category } : prev))
                  if (v) setLayerTab('l1')
                }}
              />
            </div>

            {!draft.is_pre_filter && (draft.media_type === '电影' || draft.media_type === '电视剧') && (
              <div className="pt-2 border-t border-[var(--mp-hairline)] space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0">
                    适用二级分类（多选自动路由，留空匹配该媒体全部）
                  </div>
                  {draft.category && (
                    <button
                      type="button"
                      onClick={() => setDraft(prev => (prev ? { ...prev, category: '' } : prev))}
                      className="text-[11px] text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                    >
                      清空
                    </button>
                  )}
                </div>
                <MultiChipToggle
                  options={MEDIA_CATEGORY_PRESETS[draft.media_type]}
                  selected={String(draft.category || '')
                    .split(/[,，|｜;；/]/)
                    .map(s => s.trim())
                    .filter(Boolean)}
                  onChange={cats => setDraft(prev => (prev ? { ...prev, category: cats.join(',') } : prev))}
                />
              </div>
            )}
          </div>

          {/* 三层导航栏 + 紧凑启用开关 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <SegmentedControl
              size="sm"
              roleMode="tab"
              ariaLabel="过滤规则层级"
              value={layerTab}
              onValueChange={setLayerTab}
              options={
                draft.is_pre_filter
                  ? [{ value: 'l1' as const, label: '前置硬门槛 (L1)' }]
                  : [
                      { value: 'l1' as const, label: '硬门槛 (L1)' },
                      { value: 'l2' as const, label: `品质分档 (L2 · ${draft.l2_tiers.length})` },
                      { value: 'l3' as const, label: `特征加权 (L3 · ${draft.l3_weights.length})` },
                    ]
              }
            />

            <div className="inline-flex items-center gap-2 text-xs text-[var(--fg-secondary)] select-none px-1">
              <Label htmlFor={`${uid}-enable-profile`} className="mb-0 cursor-pointer">
                启用规则组
              </Label>
              <Switch
                id={`${uid}-enable-profile`}
                checked={draft.enabled !== false}
                onCheckedChange={v => setDraft(prev => (prev ? { ...prev, enabled: v } : prev))}
              />
            </div>
          </div>

          {/* 固定最小高度内容区，切换 Tab 零跳动 */}
          <div className="min-h-[372px]">
            {/* ==================== L1 硬门槛 ==================== */}
            {layerTab === 'l1' && (
              <div className="space-y-3.5">
                <div className="mp-well p-3.5 space-y-3">
                  <div>
                    <div className="flex items-center justify-between mb-1.5">
                      <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-0">排除分辨率</div>
                      <span className="text-[11px] text-[var(--fg-muted)]">点选命中即淘汰，不选不限</span>
                    </div>
                    <MultiChipToggle
                      options={RESOLUTION_OPTIONS}
                      selected={draft.l1.blocked_resolutions || []}
                      onChange={v => updateL1('blocked_resolutions', v)}
                      tone="danger"
                    />
                  </div>
                  <div>
                    <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">排除来源</div>
                    <MultiChipToggle
                      options={SOURCE_OPTION_ITEMS}
                      selected={draft.l1.blocked_sources || []}
                      onChange={v => updateL1('blocked_sources', v)}
                      tone="danger"
                    />
                  </div>
                </div>

                {/* 6 个等高硬门槛开关 */}
                <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2">
                  <SettingSwitchTile
                    label="排除杜比视界 P5"
                    checked={Boolean(draft.l1.block_dvp5)}
                    onCheckedChange={v => updateL1('block_dvp5', v)}
                    className="min-h-[42px]"
                  />
                  <SettingSwitchTile
                    label="必须含中文字幕"
                    checked={Boolean(draft.l1.require_chinese_sub)}
                    onCheckedChange={v => updateL1('require_chinese_sub', v)}
                    className="min-h-[42px]"
                  />
                  <SettingSwitchTile
                    label="必须含国语配音"
                    checked={Boolean(draft.l1.require_mandarin)}
                    onCheckedChange={v => updateL1('require_mandarin', v)}
                    className="min-h-[42px]"
                  />
                  <SettingSwitchTile
                    label="屏蔽 H&R 考核种"
                    checked={Boolean(draft.l1.block_hit_and_run)}
                    onCheckedChange={v => updateL1('block_hit_and_run', v)}
                    className="min-h-[42px]"
                  />
                  <SettingSwitchTile
                    label="屏蔽禁转资源"
                    checked={Boolean(draft.l1.block_no_repost)}
                    onCheckedChange={v => updateL1('block_no_repost', v)}
                    className="min-h-[42px]"
                  />
                  <SettingSwitchTile
                    label="仅限免费种 (Free)"
                    checked={Boolean(draft.l1.require_freeleech)}
                    onCheckedChange={v => updateL1('require_freeleech', v)}
                    className="min-h-[42px]"
                  />
                </div>

                {/* 数值与体积红线 */}
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                  <div>
                    <Label htmlFor="filter-l1-min-seeders">最小做种人数（0 不限）</Label>
                    <NumberInput
                      id="filter-l1-min-seeders"
                      aria-label="最小做种人数"
                      min={0}
                      unit="人"
                      value={draft.l1.min_seeders ?? 0}
                      onValueChange={v => updateL1('min_seeders', v)}
                    />
                  </div>
                  <div>
                    <Label htmlFor="filter-l1-min-size">单集最小体积</Label>
                    <NumberInput
                      id="filter-l1-min-size"
                      aria-label="单集最小体积"
                      step={0.5}
                      min={0}
                      unit="GB"
                      value={draft.l1.min_size_gb_per_episode ?? 0}
                      onValueChange={v => updateL1('min_size_gb_per_episode', v)}
                    />
                  </div>
                  <div>
                    <Label htmlFor="filter-l1-max-size">单集最大体积（0 不限）</Label>
                    <NumberInput
                      id="filter-l1-max-size"
                      aria-label="单集最大体积"
                      step={0.5}
                      min={0}
                      unit="GB"
                      value={draft.l1.max_size_gb_per_episode ?? 0}
                      onValueChange={v => updateL1('max_size_gb_per_episode', v)}
                    />
                  </div>
                </div>

                {/* 关键词与正则门槛（原生承接自定义规则能力） */}
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <Label htmlFor="filter-l1-include">必须包含（制作组 / 关键词 / 正则）</Label>
                    <Input
                      id="filter-l1-include"
                      value={l1IncludeText}
                      onChange={e =>
                        updateL1('include_patterns', e.target.value ? e.target.value.split('\n') : [])
                      }
                      placeholder="多个用 | 分隔，留空不限"
                      className="font-mono text-xs"
                    />
                  </div>
                  <div>
                    <Label htmlFor="filter-l1-exclude">命中即排除（关键词 / 正则）</Label>
                    <Input
                      id="filter-l1-exclude"
                      value={l1ExcludeText}
                      onChange={e =>
                        updateL1('exclude_patterns', e.target.value ? e.target.value.split('\n') : [])
                      }
                      placeholder="如 抢先版|删减|硬字，留空不限"
                      className="font-mono text-xs"
                    />
                  </div>
                </div>

                {/* 仅针对存量历史规则组保留旧关联展示与一键解除，新建组零出现 */}
                {hasLegacyL1Rules && (
                  <div className="mp-well px-3 py-2 flex flex-wrap items-center gap-1.5 text-[11px] text-[var(--fg-muted)]">
                    <span>历史规则引用：</span>
                    {legacyIncludeIds.map(id => (
                      <span
                        key={`inc-${id}`}
                        className="inline-flex items-center gap-1 h-5.5 px-2 rounded bg-[var(--accent-soft)] text-[var(--accent-text)]"
                      >
                        必含 {ruleNameMap.get(id) || id}
                        <button
                          type="button"
                          aria-label={`移除必含规则 ${id}`}
                          onClick={() => removeLegacyL1Rule('include_rule_ids', id)}
                          className="mp-touch-target hover:opacity-75 cursor-pointer"
                        >
                          <X className="h-2.5 w-2.5" />
                        </button>
                      </span>
                    ))}
                    {legacyExcludeIds.map(id => (
                      <span
                        key={`exc-${id}`}
                        className="inline-flex items-center gap-1 h-5.5 px-2 rounded bg-[var(--status-err-soft)] text-[var(--status-err)]"
                      >
                        排除 {ruleNameMap.get(id) || id}
                        <button
                          type="button"
                          aria-label={`移除排除规则 ${id}`}
                          onClick={() => removeLegacyL1Rule('exclude_rule_ids', id)}
                          className="mp-touch-target hover:opacity-75 cursor-pointer"
                        >
                          <X className="h-2.5 w-2.5" />
                        </button>
                      </span>
                    ))}
                  </div>
                )}
              </div>
            )}

            {/* ==================== L2 品质分档 ==================== */}
            {layerTab === 'l2' && (
              <div className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs text-[var(--fg-muted)]">
                    顺位由高到低优先，高档可无条件洗版低档；未勾选维度表示不限。
                  </span>
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button size="xs" variant="tonal">
                        <Plus className="h-3 w-3" />
                        <span>添加档位</span>
                        <ChevronDown className="h-3 w-3 opacity-70" />
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end" className="w-48">
                      {L2_TIER_QUICK_PRESETS.map(p => (
                        <DropdownMenuItem key={p.label} onClick={() => addTier(p.tier)}>
                          {p.label}
                        </DropdownMenuItem>
                      ))}
                      <DropdownMenuSeparator />
                      <DropdownMenuItem onClick={() => addTier()}>自定义空档位</DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>

                {draft.l2_tiers.length === 0 ? (
                  <div className="mp-well p-8 text-center text-xs text-[var(--fg-muted)] space-y-2.5">
                    <div>当前未设置品质分档，通过硬门槛（L1）的种子将统一按特征加权（L3）分数排序。</div>
                    <Button size="xs" variant="secondary" onClick={() => addTier(L2_TIER_QUICK_PRESETS[0].tier)}>
                      <Plus className="h-3 w-3" /> 添加第一个档位
                    </Button>
                  </div>
                ) : (
                  <div className="space-y-2">
                    {draft.l2_tiers.map((tier, idx) => {
                      const isExpanded = expandedTierIdx === idx
                      const summary = summarizeTier(tier, ruleNameMap)
                      return (
                        <div key={idx} className="mp-well overflow-hidden">
                          <div
                            role="button"
                            tabIndex={0}
                            aria-expanded={isExpanded}
                            onClick={() => setExpandedTierIdx(isExpanded ? -1 : idx)}
                            onKeyDown={e => {
                              if (e.target !== e.currentTarget) return
                              if (e.key === 'Enter' || e.key === ' ') {
                                e.preventDefault()
                                setExpandedTierIdx(isExpanded ? -1 : idx)
                              }
                            }}
                            className="px-3.5 py-2.5 flex items-center justify-between gap-2 cursor-pointer hover:bg-[var(--tile-hover-bg)]/50 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--accent-primary)]/45"
                          >
                            <div className="flex items-center gap-2 min-w-0 flex-1">
                              {isExpanded ? (
                                <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                              ) : (
                                <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                              )}
                              <Badge tone="accent" className="shrink-0 tabular-nums">
                                T{idx + 1}
                              </Badge>
                              <span className="text-xs font-semibold text-[var(--fg-primary)] truncate">
                                {tier.name || `档位 ${idx + 1}`}
                              </span>
                              <span className="text-[11px] text-[var(--fg-muted)] truncate hidden sm:inline">
                                · {summary}
                              </span>
                            </div>
                            <div className="flex items-center gap-0.5 shrink-0" onClick={e => e.stopPropagation()}>
                              <Button
                                size="icon"
                                variant="ghost"
                                className="mp-touch-target h-7 w-7"
                                title="上移提升优先级"
                                aria-label="上移提升优先级"
                                disabled={idx === 0}
                                onClick={() => {
                                  moveTier(idx, -1)
                                  if (expandedTierIdx === idx) setExpandedTierIdx(idx - 1)
                                }}
                              >
                                <ArrowUp className="h-3.5 w-3.5" />
                              </Button>
                              <Button
                                size="icon"
                                variant="ghost"
                                className="mp-touch-target h-7 w-7"
                                title="下移降低优先级"
                                aria-label="下移降低优先级"
                                disabled={idx === draft.l2_tiers.length - 1}
                                onClick={() => {
                                  moveTier(idx, 1)
                                  if (expandedTierIdx === idx) setExpandedTierIdx(idx + 1)
                                }}
                              >
                                <ArrowDown className="h-3.5 w-3.5" />
                              </Button>
                              <Button
                                size="icon"
                                variant="ghost"
                                className="mp-touch-target h-7 w-7"
                                title="删除该档位"
                                aria-label="删除该档位"
                                onClick={() => removeTier(idx)}
                              >
                                <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                              </Button>
                            </div>
                          </div>

                          {isExpanded && (
                            <div className="px-3.5 pb-3.5 pt-2.5 border-t border-[var(--mp-hairline)] space-y-3">
                              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                                <div>
                                  <Label htmlFor={`filter-tier-${idx}-name`} className="text-[11px]">档位名称</Label>
                                  <Input
                                    id={`filter-tier-${idx}-name`}
                                    value={tier.name}
                                    onChange={e => updateTier(idx, { name: e.target.value })}
                                    placeholder="如：4K 蓝光收藏"
                                    className="h-8 text-xs"
                                  />
                                </div>
                                <div>
                                  <Label htmlFor={`filter-tier-${idx}-regex`} className="text-[11px]">限定制作组 / 关键词（可选）</Label>
                                  <Input
                                    id={`filter-tier-${idx}-regex`}
                                    value={tier.match_regex || ''}
                                    onChange={e => updateTier(idx, { match_regex: e.target.value })}
                                    placeholder="多个用 | 分隔，留空不限"
                                    className="h-8 text-xs font-mono"
                                  />
                                </div>
                              </div>

                              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                                <div>
                                  <div className="block text-[11px] font-medium text-[var(--fg-secondary)] mb-1.5">分辨率</div>
                                  <MultiChipToggle
                                    options={RESOLUTION_OPTIONS}
                                    selected={tier.resolutions || []}
                                    onChange={v => updateTier(idx, { resolutions: v })}
                                  />
                                </div>
                                <div>
                                  <div className="block text-[11px] font-medium text-[var(--fg-secondary)] mb-1.5">来源</div>
                                  <MultiChipToggle
                                    options={SOURCE_OPTION_ITEMS}
                                    selected={tier.sources || []}
                                    onChange={v => updateTier(idx, { sources: v })}
                                  />
                                </div>
                                <div>
                                  <div className="block text-[11px] font-medium text-[var(--fg-secondary)] mb-1.5">视频编码</div>
                                  <MultiChipToggle
                                    options={CODEC_OPTIONS}
                                    selected={tier.video_codecs || []}
                                    onChange={v => updateTier(idx, { video_codecs: v })}
                                  />
                                </div>
                                <div>
                                  <div className="block text-[11px] font-medium text-[var(--fg-secondary)] mb-1.5">动态范围</div>
                                  <MultiChipToggle
                                    options={DYNAMIC_OPTION_ITEMS}
                                    selected={(tier.dynamic_ranges || []).map(normalizeDynamicRangeValue)}
                                    onChange={v => updateTier(idx, { dynamic_ranges: v })}
                                  />
                                </div>
                              </div>
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )}

            {/* ==================== L3 特征加权 ==================== */}
            {layerTab === 'l3' && (
              <div className="space-y-3">
                {/* 精简单行操作栏：高频一键添加 + 统一添加菜单 */}
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    {(['dvp8', 'chinese_sub', 'effect_sub', 'atmos'] as const).map(featKey => {
                      const meta = L3_FEATURE_CATALOG.find(f => f.value === featKey)
                      if (!meta) return null
                      return (
                        <button
                          key={meta.value}
                          type="button"
                          onClick={() => addWeightFeature(meta.value)}
                          className="h-7 px-2.5 rounded-md text-xs bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors"
                        >
                          + {meta.shortLabel}
                        </button>
                      )
                    })}
                  </div>

                  <div className="flex items-center gap-1.5 shrink-0">
                    <Button size="xs" variant="secondary" onClick={() => addWeightKind('team')}>
                      <Plus className="h-3 w-3" /> 制作组
                    </Button>
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button size="xs" variant="tonal">
                          <Plus className="h-3 w-3" />
                          <span>添加加权</span>
                          <ChevronDown className="h-3 w-3 opacity-70" />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end" className="w-44">
                        <DropdownMenuItem onClick={() => addWeightKind('feature')}>内置特征加分</DropdownMenuItem>
                        <DropdownMenuItem onClick={() => addWeightKind('team')}>制作组 / 字幕组</DropdownMenuItem>
                        <DropdownMenuItem onClick={() => addWeightKind('regex')}>关键词 / 正则</DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>
                </div>

                {draft.l3_weights.length === 0 ? (
                  <div className="mp-well p-8 text-center text-xs text-[var(--fg-muted)]">
                    暂无加权项，点击上方快捷标签或「添加加权」即可配置同档择优打分（支持正数加分、负数扣分）。
                  </div>
                ) : (
                  <div className="space-y-1.5">
                    <div className="hidden sm:grid sm:grid-cols-[118px_minmax(0,1.45fr)_minmax(0,0.8fr)_96px_28px] gap-2 px-2.5 text-[11px] font-medium text-[var(--fg-muted)]">
                      <span>类型</span>
                      <span>匹配条件</span>
                      <span>规则名称</span>
                      <span>分值</span>
                      <span />
                    </div>
                    {draft.l3_weights.map((w, idx) => {
                      const detected = detectL3RuleKind(w)
                      const isPositive = Number(w.weight) >= 0
                      const kindOptions = [
                        { value: 'feature', label: '内置特征' },
                        { value: 'team', label: '制作组/字幕组' },
                        { value: 'regex', label: '关键词/正则' },
                        ...(detected.kind === 'rule' ? [{ value: 'rule', label: '旧规则引用' }] : []),
                      ]

                      return (
                        <div
                          key={w.id || idx}
                          className="mp-well p-2 grid grid-cols-1 sm:grid-cols-[118px_minmax(0,1.45fr)_minmax(0,0.8fr)_96px_28px] gap-2 items-center"
                        >
                          {/* 1. 类型 */}
                          <Select
                            aria-label={`加权项 ${idx + 1} 类型`}
                            size="sm"
                            value={detected.kind}
                            onValueChange={nextKindRaw => {
                              const nextKind = nextKindRaw as L3RuleKind
                              if (nextKind === 'feature') {
                                const def = L3_FEATURE_CATALOG[0]
                                setWeightByKind(idx, 'feature', def.value, def.shortLabel)
                              } else if (nextKind === 'team') {
                                setWeightByKind(idx, 'team', '', '制作组偏好')
                              } else if (nextKind === 'regex') {
                                setWeightByKind(idx, 'regex', '', '关键词加分')
                              }
                            }}
                            options={kindOptions}
                          />

                          {/* 2. 匹配条件 */}
                          {detected.kind === 'feature' ? (
                            <Select
                              aria-label={`加权项 ${idx + 1} 特征`}
                              size="sm"
                              value={
                                L3_FEATURE_CATALOG.some(f => f.value === detected.value)
                                  ? detected.value
                                  : L3_FEATURE_CATALOG[0].value
                              }
                              onValueChange={val => {
                                const meta = L3_FEATURE_CATALOG.find(f => f.value === val)
                                setWeightByKind(idx, 'feature', val, meta?.shortLabel || val)
                              }}
                              options={featureSelectOptions}
                            />
                          ) : detected.kind === 'rule' ? (
                            customRuleSelectOptions.length > 0 ? (
                              <Select
                                aria-label={`加权项 ${idx + 1} 引用规则`}
                                size="sm"
                                value={detected.value || customRuleSelectOptions[0].value}
                                onValueChange={rid => {
                                  const rName = ruleNameMap.get(rid) || rid
                                  setWeightByKind(idx, 'rule', rid, rName)
                                }}
                                options={customRuleSelectOptions}
                              />
                            ) : (
                              <div className="h-8 px-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--field-bg)] text-xs font-mono text-[var(--fg-muted)] flex items-center truncate">
                                {detected.value}
                              </div>
                            )
                          ) : detected.kind === 'team' ? (
                            <Input
                              aria-label={`加权项 ${idx + 1} 制作组`}
                              value={detected.value}
                              onChange={e => setWeightByKind(idx, 'team', e.target.value)}
                              placeholder="输入制作组，多组用 | 分隔"
                              className="h-8 text-xs font-mono"
                            />
                          ) : (
                            <Input
                              aria-label={`加权项 ${idx + 1} 关键词或正则`}
                              value={detected.value}
                              onChange={e => setWeightByKind(idx, 'regex', e.target.value)}
                              placeholder="关键词或正则，如 简繁|ASS"
                              className="h-8 text-xs font-mono"
                            />
                          )}

                          {/* 3. 规则名称 */}
                          <Input
                            aria-label={`加权项 ${idx + 1} 名称`}
                            value={w.label}
                            onChange={e => updateWeight(idx, { label: e.target.value })}
                            placeholder="名称"
                            className="h-8 text-xs"
                          />

                          {/* 4. 分值（支持正数加分 / 负数扣分，绝不截断） */}
                          <NumberInput
                            size="sm"
                            step={5}
                            showSign
                            aria-label={`规则 ${w.label || idx + 1} 分值`}
                            value={w.weight}
                            onValueChange={v => updateWeight(idx, { weight: v })}
                            inputClassName={cn(
                              'text-right pr-1.5 font-semibold',
                              isPositive ? 'text-[var(--status-ok)]' : 'text-[var(--status-err)]',
                            )}
                          />

                          {/* 5. 删除 */}
                          <Button
                            size="icon"
                            variant="ghost"
                            aria-label="删除加权项"
                            className="mp-touch-target h-7 w-7 justify-self-end"
                            onClick={() => removeWeight(idx)}
                          >
                            <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                          </Button>
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )}
          </div>
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
            取消
          </Button>
          <Button variant="primary" size="sm" loading={saving} onClick={handleSubmit}>
            <Save className="h-3.5 w-3.5" /> 保存规则组
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

/**
 * 保留空壳导出以防外部历史引用（独立自定义规则能力已整合进 L1-L3 过滤规则组）。
 */
export function CustomRuleModal({
  open,
  onOpenChange,
}: {
  open: boolean
  initial: CustomFilterRule | null
  isNew: boolean
  saving?: boolean
  onOpenChange: (open: boolean) => void
  onSave: (next: CustomFilterRule) => void
}) {
  if (!open) return null
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>自定义规则已整合</DialogTitle>
          <DialogDescription>包含/排除正则、制作组与体积门槛现已直接内置于三层过滤规则组（L1-L3）中。</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="primary" size="sm" onClick={() => onOpenChange(false)}>
            知道了
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
