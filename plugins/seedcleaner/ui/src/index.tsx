import { useEffect, useMemo, useState } from 'react'

interface PluginPanelProps {
  pluginId: string
  sdk: any
}

interface DownloaderOverview {
  name: string
  type: string
  torrent_count: number
  seeding_count: number
  total_size: number
  free_space_gb?: number | null
  low_space?: boolean
}

interface CleanupRule {
  id: string
  name: string
  enabled: boolean
  downloaders?: string[]
  delete_files?: boolean
  require_transferred?: boolean
  allow_incomplete?: boolean
  max_delete_per_run?: number
  metric_logic?: 'all' | 'any'
  name_regex?: string
  exclude_name_regex?: string
  save_path_regex?: string
  tracker_regex?: string
  tracker_msg_regex?: string
  tag_regex?: string
  min_ratio?: number | null
  max_ratio?: number | null
  min_seeding_hours?: number | null
  min_added_hours?: number | null
  min_size_gb?: number | null
  max_size_gb?: number | null
  max_upspeed_kbps?: number | null
}

interface DryRunCandidate {
  downloader: string
  hash: string
  name: string
  size: number
  ratio: number
  seeding_hours: number
  rule_name?: string
  matched_rule?: string
  cloud_uploaded?: boolean
  cloud_safe?: boolean
  reason: string
}

const CRON_PRESETS = [
  { label: '每 30 分钟', value: '*/30 * * * *' },
  { label: '每小时', value: '0 * * * *' },
  { label: '每 6 小时', value: '0 */6 * * *' },
  { label: '每天 04:00', value: '0 4 * * *' },
]

function createEmptyRule(): CleanupRule {
  return {
    id: `rule_${Date.now().toString(36)}`,
    name: '',
    enabled: true,
    downloaders: [],
    delete_files: true,
    require_transferred: true,
    allow_incomplete: false,
    max_delete_per_run: 0,
    metric_logic: 'all',
    name_regex: '',
    exclude_name_regex: '',
    save_path_regex: '',
    tracker_regex: '',
    tracker_msg_regex: '',
    tag_regex: '',
    min_ratio: null,
    max_ratio: null,
    min_seeding_hours: 72,
    min_added_hours: null,
    min_size_gb: null,
    max_size_gb: null,
    max_upspeed_kbps: null,
  }
}

function parseOptionalNumber(raw: string): number | null {
  const s = raw.trim()
  if (!s) return null
  const n = Number(s)
  return Number.isFinite(n) ? n : null
}

function summarizeRule(r: CleanupRule): string {
  const parts: string[] = []
  if (Array.isArray(r.downloaders) && r.downloaders.length > 0) parts.push(`下载器: ${r.downloaders.join('/')}`)
  if (r.min_seeding_hours != null) parts.push(`做种 ≥ ${r.min_seeding_hours}h`)
  if (r.min_added_hours != null) parts.push(`添加 ≥ ${r.min_added_hours}h`)
  if (r.min_ratio != null) parts.push(`分享率 ≥ ${r.min_ratio}`)
  if (r.max_ratio != null) parts.push(`分享率 ≤ ${r.max_ratio}`)
  if (r.min_size_gb != null) parts.push(`≥ ${r.min_size_gb}GB`)
  if (r.max_size_gb != null) parts.push(`≤ ${r.max_size_gb}GB`)
  if (r.max_upspeed_kbps != null) parts.push(`上传 ≤ ${r.max_upspeed_kbps}KB/s`)
  if (r.require_transferred) parts.push('仅已入库上云')
  if (r.tracker_regex) parts.push(`Tracker: ${r.tracker_regex}`)
  if (r.tag_regex) parts.push(`标签: ${r.tag_regex}`)
  if (r.name_regex) parts.push(`名称: ${r.name_regex}`)
  if (r.tracker_msg_regex) parts.push(`报错: ${r.tracker_msg_regex}`)
  return parts.length > 0 ? parts.join(' · ') : '按规则条件匹配'
}

/**
 * SeedCleaner 保种删种管家精简完整面板（零独立 React 打包，原生复用主站 Quiet Workbench 原语）。
 */
export default function SeedCleanerPanel({ pluginId = 'SeedCleaner', sdk }: PluginPanelProps) {
  const { ui, api, toast, lucide } = sdk
  const {
    Surface,
    Button,
    Badge,
    StatusDot,
    Input,
    SearchInput,
    Label,
    NumberInput,
    Select,
    Switch,
    ConfirmDialog,
    Tabs,
    TabsList,
    TabsTrigger,
    TabsContent,
    Dialog,
    DialogContent,
    DialogHeader,
    DialogTitle,
    DialogDescription,
    DialogBody,
    DialogFooter,
  } = ui
  const { formatBytes } = ui
  const { ShieldCheck, Play, FlaskConical, RefreshCw, Save, Trash2, Plus, HardDrive, Edit3 } = lucide

  const base = `plugin/${encodeURIComponent(pluginId)}/action`
  const [overview, setOverview] = useState<DownloaderOverview[]>([])
  const [config, setConfig] = useState<any>({
    enabled: true,
    cron: '0 */6 * * *',
    only_completed: true,
    notify: true,
    protect_tags: ['keep', '保种', 'H&R'],
    global_exclude_regex: '',
    disk_guard: {
      enabled: true,
      free_space_threshold_gb: 200,
      target_free_space_gb: 500,
      min_protect_hours: 24,
      sort_by: 'oldest_seeding',
      delete_files: true,
    },
    rules: [] as CleanupRule[],
  })
  const [dryRunResult, setDryRunResult] = useState<{
    summary?: string
    scanned_count?: number
    freed_bytes?: number
    items: DryRunCandidate[]
  } | null>(null)
  const [drySearch, setDrySearch] = useState('')
  const [protectTagsText, setProtectTagsText] = useState('keep, 保种, H&R')
  const [history, setHistory] = useState<any[]>([])
  const [historyFilter, setHistoryFilter] = useState<'all' | 'success' | 'failed'>('all')
  const [templates, setTemplates] = useState<any[]>([])
  const [busy, setBusy] = useState<string | null>(null)
  const [confirmRunOpen, setConfirmRunOpen] = useState(false)

  // 规则新建/编辑弹窗
  const [ruleModal, setRuleModal] = useState<{ open: boolean; index: number; draft: CleanupRule }>({
    open: false,
    index: -1,
    draft: createEmptyRule(),
  })

  const loadAll = async () => {
    setBusy('load')
    try {
      const [ov, cfg, hist, tpl] = await Promise.all([
        api.get(`${base}/overview`).catch(() => ({ data: { downloaders: [] } })),
        api.get(`${base}/config`).catch(() => ({ data: null })),
        api.get(`${base}/history`).catch(() => ({ data: [] })),
        api.get(`${base}/templates`).catch(() => ({ data: [] })),
      ])
      const ovList = ov?.data?.downloaders || ov?.data?.items || (Array.isArray(ov?.data) ? ov.data : [])
      setOverview(ovList)
      if (cfg?.data && typeof cfg.data === 'object') {
        setConfig((prev: any) => ({
          ...prev,
          ...cfg.data,
          disk_guard: { ...(prev.disk_guard || {}), ...(cfg.data.disk_guard || {}) },
          rules: Array.isArray(cfg.data.rules) ? cfg.data.rules : prev.rules || [],
        }))
        if (Array.isArray(cfg.data.protect_tags)) {
          setProtectTagsText(cfg.data.protect_tags.join(', '))
        }
      }
      setHistory(Array.isArray(hist?.data) ? hist.data : hist?.data?.items || [])
      setTemplates(Array.isArray(tpl?.data) ? tpl.data : [])
    } finally {
      setBusy(null)
    }
  }

  useEffect(() => {
    void loadAll()
  }, [])

  const persistConfig = async (nextCfg: any, successMsg = '策略已保存') => {
    setBusy('save')
    try {
      const parsedTags = protectTagsText
        .split(/[,，]/)
        .map(s => s.trim())
        .filter(Boolean)
      const payload = { ...nextCfg, protect_tags: parsedTags }
      const res = await api.post(`${base}/config`, payload)
      if (res?.success === false) {
        toast.error(res?.message || '保存失败')
        return false
      }
      setConfig(res?.data || payload)
      toast.success(res?.message || successMsg)
      return true
    } catch (err: any) {
      toast.error(err?.message || '保存失败')
      return false
    } finally {
      setBusy(null)
    }
  }

  const runDryOrReal = async (dryRun: boolean) => {
    setBusy(dryRun ? 'dry' : 'run')
    try {
      const res = await api.post(`${base}/${dryRun ? 'dry-run' : 'run'}`, {})
      const data = res?.data || {}
      const items: DryRunCandidate[] = data.candidates || data.deleted || data.items || []
      setDryRunResult({
        summary: res?.message || data.message || `命中 ${items.length} 个候选种子`,
        scanned_count: data.scanned_count,
        freed_bytes: data.freed_bytes ?? data.total_size ?? items.reduce((a: number, b: any) => a + (b.size || 0), 0),
        items,
      })
      toast.success(res?.message || (dryRun ? '模拟预演完成' : '清理执行完成'))
      if (!dryRun) void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '执行失败')
    } finally {
      setBusy(null)
      setConfirmRunOpen(false)
    }
  }

  const importTemplate = async (id: string) => {
    setBusy('tpl')
    try {
      const res = await api.post(`${base}/templates/import`, { ids: [id] })
      if (res?.success === false) {
        toast.error(res?.message || '导入失败')
        return
      }
      toast.success(res?.message || '已添加预设规则')
      void loadAll()
    } catch (err: any) {
      toast.error(err?.message || '导入失败')
    } finally {
      setBusy(null)
    }
  }

  const toggleRule = (idx: number, enabled: boolean) => {
    const nextRules = (config.rules || []).map((r: CleanupRule, i: number) => (i === idx ? { ...r, enabled } : r))
    const nextCfg = { ...config, rules: nextRules }
    setConfig(nextCfg)
    void persistConfig(nextCfg, enabled ? '规则已启用' : '规则已停用')
  }

  const removeRule = (idx: number) => {
    const nextRules = (config.rules || []).filter((_: CleanupRule, i: number) => i !== idx)
    const nextCfg = { ...config, rules: nextRules }
    setConfig(nextCfg)
    void persistConfig(nextCfg, '已删除规则')
  }

  const openNewRuleModal = () => {
    setRuleModal({ open: true, index: -1, draft: createEmptyRule() })
  }

  const openEditRuleModal = (idx: number, rule: CleanupRule) => {
    setRuleModal({
      open: true,
      index: idx,
      draft: {
        ...createEmptyRule(),
        ...rule,
        downloaders: Array.isArray(rule.downloaders) ? [...rule.downloaders] : [],
      },
    })
  }

  const saveRuleFromModal = async () => {
    const draft = ruleModal.draft
    if (!draft.name.trim()) {
      toast.error('请填写规则名称')
      return
    }
    const cleanDraft: CleanupRule = {
      ...draft,
      id: draft.id || `rule_${Date.now().toString(36)}`,
      name: draft.name.trim(),
    }
    const curRules: CleanupRule[] = Array.isArray(config.rules) ? config.rules : []
    const nextRules =
      ruleModal.index >= 0
        ? curRules.map((r, i) => (i === ruleModal.index ? cleanDraft : r))
        : [...curRules, cleanDraft]
    const nextCfg = { ...config, rules: nextRules }
    const ok = await persistConfig(nextCfg, ruleModal.index >= 0 ? '规则已更新' : '已新增清理规则')
    if (ok) {
      setRuleModal(p => ({ ...p, open: false }))
    }
  }

  const toggleDraftDownloader = (name: string) => {
    setRuleModal(p => {
      const cur = p.draft.downloaders || []
      const next = cur.includes(name) ? cur.filter(x => x !== name) : [...cur, name]
      return { ...p, draft: { ...p.draft, downloaders: next } }
    })
  }

  const rules: CleanupRule[] = Array.isArray(config.rules) ? config.rules : []

  const filteredDryItems = useMemo(() => {
    const items = dryRunResult?.items || []
    const q = drySearch.trim().toLowerCase()
    if (!q) return items
    return items.filter(it =>
      `${it.name} ${it.downloader} ${it.rule_name || ''} ${it.reason || ''}`.toLowerCase().includes(q),
    )
  }, [dryRunResult, drySearch])

  const filteredHistory = useMemo(() => {
    if (historyFilter === 'success') return history.filter((h: any) => h.status !== 'failed')
    if (historyFilter === 'failed') return history.filter((h: any) => h.status === 'failed')
    return history
  }, [history, historyFilter])

  return (
    <div className="space-y-4">
      {/* 单行状态与主操作栏 */}
      <Surface padding="sm" className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <span className="inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-xs font-medium shrink-0">
            <ShieldCheck className="h-3.5 w-3.5" />
            115 上云安全锁保护中
          </span>

          {overview.length === 0 ? (
            <span className="text-xs text-[var(--fg-muted)]">未检测到活跃下载器</span>
          ) : (
            overview.map(dl => (
              <div
                key={dl.name}
                className="inline-flex items-center gap-2 h-7 px-2.5 rounded-md bg-[var(--tile-bg)] text-xs"
              >
                <StatusDot status={dl.low_space ? 'err' : 'ok'} pulse={dl.low_space} />
                <span className="font-medium text-[var(--fg-primary)]">{dl.name}</span>
                <span className="font-mono tabular-nums text-[var(--fg-secondary)]">
                  做种 {dl.seeding_count}/{dl.torrent_count}
                </span>
                <span className="font-mono tabular-nums text-[var(--fg-muted)]">{formatBytes(dl.total_size)}</span>
                {dl.free_space_gb !== null && dl.free_space_gb !== undefined && (
                  <span
                    className={`inline-flex items-center gap-1 font-mono tabular-nums ${
                      dl.low_space ? 'text-[var(--status-err)]' : 'text-[var(--fg-secondary)]'
                    }`}
                  >
                    <HardDrive className="h-3 w-3 opacity-70" />
                    剩 {dl.free_space_gb}G
                  </span>
                )}
              </div>
            ))
          )}
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          <Button size="xs" variant="tonal" loading={busy === 'dry'} onClick={() => void runDryOrReal(true)}>
            <FlaskConical className="h-3.5 w-3.5" /> 模拟预演
          </Button>
          <Button size="xs" variant="danger" loading={busy === 'run'} onClick={() => setConfirmRunOpen(true)}>
            <Play className="h-3.5 w-3.5" /> 执行清理
          </Button>
          <Button
            size="icon"
            variant="ghost"
            className="h-7 w-7"
            loading={busy === 'load'}
            onClick={() => void loadAll()}
            title="刷新"
          >
            <RefreshCw className="h-3.5 w-3.5" />
          </Button>
        </div>
      </Surface>

      {/* 3 个核心分段 Tab */}
      <Tabs defaultValue="dryrun" className="space-y-3.5">
        <TabsList variant="segmented">
          <TabsTrigger value="dryrun" variant="segmented">
            清理预览
            {dryRunResult && dryRunResult.items.length > 0 && (
              <span className="text-[11px] font-mono text-[var(--accent-primary)]">{dryRunResult.items.length}</span>
            )}
          </TabsTrigger>
          <TabsTrigger value="rules" variant="segmented">
            策略与规则 ({rules.length})
          </TabsTrigger>
          <TabsTrigger value="history" variant="segmented">
            历史记录 ({history.length})
          </TabsTrigger>
        </TabsList>

        {/* 1. 清理预览 */}
        <TabsContent value="dryrun">
          <Surface padding="none" className="overflow-x-auto">
            <div className="px-4 py-2.5 border-b border-[var(--border-hairline)] flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 flex-wrap text-xs">
                <span className="text-[var(--fg-secondary)]">
                  {dryRunResult?.summary || '点击「模拟预演」预览待清理种子，不会执行真实删种'}
                </span>
                {dryRunResult?.scanned_count != null && (
                  <Badge tone="neutral">已扫描 {dryRunResult.scanned_count}</Badge>
                )}
                {dryRunResult && (
                  <Badge tone="accent">预计释放 {formatBytes(dryRunResult.freed_bytes || 0)}</Badge>
                )}
              </div>
              {(dryRunResult?.items || []).length > 3 && (
                <SearchInput
                  size="sm"
                  value={drySearch}
                  onValueChange={setDrySearch}
                  placeholder="筛选候选种子..."
                  className="w-44"
                />
              )}
            </div>
            <div className="overflow-x-auto">
              <table className="w-full min-w-[540px] text-left border-collapse text-xs">
                <thead>
                  <tr className="bg-[var(--surface-recessed)] border-b border-[var(--border-hairline)] text-[var(--fg-muted)]">
                    <th className="px-4 py-2 font-medium whitespace-nowrap">种子</th>
                    <th className="px-3 py-2 font-medium whitespace-nowrap">体积</th>
                    <th className="px-3 py-2 font-medium whitespace-nowrap">分享率 · 做种</th>
                    <th className="px-3 py-2 font-medium whitespace-nowrap">上云状态</th>
                    <th className="px-4 py-2 font-medium whitespace-nowrap">命中规则</th>
                  </tr>
                </thead>
              <tbody className="divide-y divide-[var(--border-hairline)]">
                {filteredDryItems.map((item, i) => {
                  const cloudOk = Boolean(item.cloud_uploaded ?? item.cloud_safe)
                  return (
                    <tr key={item.hash || i} className="hover:bg-[var(--tile-bg)]">
                      <td className="px-4 py-2.5 max-w-md">
                        <div className="font-medium text-[var(--fg-primary)] truncate" title={item.name}>
                          {item.name}
                        </div>
                        <div className="text-[11px] text-[var(--fg-muted)]">{item.downloader}</div>
                      </td>
                      <td className="px-3 py-2.5 font-mono tabular-nums whitespace-nowrap">
                        {formatBytes(item.size)}
                      </td>
                      <td className="px-3 py-2.5 font-mono tabular-nums whitespace-nowrap text-[var(--fg-secondary)]">
                        {item.ratio?.toFixed?.(2) ?? '0.00'} · {Math.round(item.seeding_hours || 0)}h
                      </td>
                      <td className="px-3 py-2.5 whitespace-nowrap">
                        <Badge tone={cloudOk ? 'ok' : 'err'}>{cloudOk ? '已上云' : '未上云保护'}</Badge>
                      </td>
                      <td className="px-4 py-2.5 text-[var(--fg-secondary)]">
                        {item.rule_name || item.matched_rule}
                        {item.reason ? ` · ${item.reason}` : ''}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
            </div>
            {filteredDryItems.length === 0 && (
              <div className="px-4 py-10 text-center text-xs text-[var(--fg-muted)]">暂无待清理种子</div>
            )}
          </Surface>
        </TabsContent>

        {/* 2. 策略与规则 */}
        <TabsContent value="rules" className="space-y-3.5">
          {/* 规则列表卡片（置顶最常用） */}
          <Surface padding="md" className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <span className="text-[13px] font-semibold text-[var(--fg-primary)]">清理规则 ({rules.length})</span>
              </div>
              <div className="flex flex-wrap items-center gap-1.5">
                {templates.map((tpl: any) => (
                  <button
                    key={tpl.id}
                    type="button"
                    disabled={busy === 'tpl'}
                    onClick={() => void importTemplate(tpl.id)}
                    className="h-7 px-2.5 rounded-md bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[11.5px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] inline-flex items-center gap-1 cursor-pointer transition-colors"
                    title={tpl.description || '一键添加预设'}
                  >
                    <Plus className="h-3 w-3" />
                    {tpl.name}
                  </button>
                ))}
                <Button size="xs" variant="primary" onClick={openNewRuleModal}>
                  <Plus className="h-3.5 w-3.5" /> 新建规则
                </Button>
              </div>
            </div>

            {rules.length === 0 ? (
              <div className="mp-well py-7 text-center text-xs text-[var(--fg-muted)]">
                暂无清理规则，点击「新建规则」或上方预设模板添加
              </div>
            ) : (
              <div className="mp-well divide-y divide-[var(--mp-hairline)] overflow-hidden">
                {rules.map((r, idx) => (
                  <div key={r.id || idx} className="px-3.5 py-2.5 flex items-center justify-between gap-3">
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 flex-wrap">
                        <span className="text-xs font-medium text-[var(--fg-primary)] truncate">{r.name}</span>
                        {r.delete_files && <Badge tone="warn">删文件</Badge>}
                        {r.require_transferred && <Badge tone="ok">上云锁</Badge>}
                      </div>
                      <div className="text-[11px] text-[var(--fg-muted)] truncate mt-0.5">{summarizeRule(r)}</div>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0">
                      <Button size="xs" variant="secondary" onClick={() => openEditRuleModal(idx, r)}>
                        <Edit3 className="h-3 w-3" /> 编辑
                      </Button>
                      <Switch checked={r.enabled !== false} onCheckedChange={(v: boolean) => toggleRule(idx, v)} />
                      <Button
                        size="icon"
                        variant="ghost"
                        className="h-7 w-7"
                        onClick={() => removeRule(idx)}
                        title="删除规则"
                      >
                        <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </Surface>

          {/* 全局保护与低水位应急保盘 */}
          <Surface padding="md" className="space-y-4">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[13px] font-semibold text-[var(--fg-primary)]">全局保护与定时巡检</span>
              <Button size="xs" variant="primary" loading={busy === 'save'} onClick={() => void persistConfig(config)}>
                <Save className="h-3.5 w-3.5" /> 保存策略
              </Button>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div>
                <Label>保护标签（永不删种，逗号分隔）</Label>
                <Input
                  value={protectTagsText}
                  onChange={(e: any) => setProtectTagsText(e.target.value)}
                  placeholder="keep, 保种, H&R"
                />
              </div>
              <div>
                <Label>全局排除关键词（可选正则）</Label>
                <Input
                  value={config.global_exclude_regex || ''}
                  onChange={(e: any) => setConfig((p: any) => ({ ...p, global_exclude_regex: e.target.value }))}
                  placeholder="命中即跳过，留空不限"
                  className="font-mono text-xs"
                />
              </div>
              <div>
                <Label>定时巡检 Cron</Label>
                <Input
                  value={config.cron || ''}
                  onChange={(e: any) => setConfig((p: any) => ({ ...p, cron: e.target.value }))}
                  placeholder="0 */6 * * *"
                  className="font-mono text-xs"
                />
                <div className="flex flex-wrap gap-1 mt-1.5">
                  {CRON_PRESETS.map(cp => (
                    <button
                      key={cp.value}
                      type="button"
                      onClick={() => setConfig((p: any) => ({ ...p, cron: cp.value }))}
                      className={`h-5 px-1.5 rounded text-[10.5px] cursor-pointer transition-colors ${
                        config.cron === cp.value
                          ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)]'
                          : 'bg-[var(--tile-bg)] text-[var(--fg-muted)] hover:text-[var(--fg-primary)]'
                      }`}
                    >
                      {cp.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                <span className="text-xs text-[var(--fg-primary)]">启用定时自动巡检</span>
                <Switch
                  checked={config.enabled !== false}
                  onCheckedChange={(v: boolean) => setConfig((p: any) => ({ ...p, enabled: v }))}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                <span className="text-xs text-[var(--fg-primary)]">仅清理已完成种子</span>
                <Switch
                  checked={config.only_completed !== false}
                  onCheckedChange={(v: boolean) => setConfig((p: any) => ({ ...p, only_completed: v }))}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                <span className="text-xs text-[var(--fg-primary)]">清理完成推送通知</span>
                <Switch
                  checked={Boolean(config.notify)}
                  onCheckedChange={(v: boolean) => setConfig((p: any) => ({ ...p, notify: v }))}
                />
              </div>
            </div>

            {/* 低水位应急保盘 */}
            <div className="pt-3 border-t border-[var(--border-hairline)] space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-xs font-semibold text-[var(--fg-primary)]">磁盘低水位应急保盘</span>
                <div className="flex items-center gap-4">
                  <label className="inline-flex items-center gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
                    <span>应急删除本地文件</span>
                    <Switch
                      checked={config.disk_guard?.delete_files !== false}
                      onCheckedChange={(v: boolean) =>
                        setConfig((p: any) => ({ ...p, disk_guard: { ...(p.disk_guard || {}), delete_files: v } }))
                      }
                    />
                  </label>
                  <label className="inline-flex items-center gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
                    <span>启用保盘</span>
                    <Switch
                      checked={Boolean(config.disk_guard?.enabled)}
                      onCheckedChange={(v: boolean) =>
                        setConfig((p: any) => ({ ...p, disk_guard: { ...(p.disk_guard || {}), enabled: v } }))
                      }
                    />
                  </label>
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
                <div>
                  <Label>触发告警水位</Label>
                  <NumberInput
                    min={10}
                    step={10}
                    unit="GB"
                    value={config.disk_guard?.free_space_threshold_gb ?? 200}
                    onValueChange={(v: number) =>
                      setConfig((p: any) => ({
                        ...p,
                        disk_guard: { ...(p.disk_guard || {}), free_space_threshold_gb: v },
                      }))
                    }
                  />
                </div>
                <div>
                  <Label>释放目标水位</Label>
                  <NumberInput
                    min={20}
                    step={10}
                    unit="GB"
                    value={config.disk_guard?.target_free_space_gb ?? 500}
                    onValueChange={(v: number) =>
                      setConfig((p: any) => ({
                        ...p,
                        disk_guard: { ...(p.disk_guard || {}), target_free_space_gb: v },
                      }))
                    }
                  />
                </div>
                <div>
                  <Label>新种保护时长</Label>
                  <NumberInput
                    min={0}
                    step={6}
                    unit="小时"
                    value={config.disk_guard?.min_protect_hours ?? 24}
                    onValueChange={(v: number) =>
                      setConfig((p: any) => ({
                        ...p,
                        disk_guard: { ...(p.disk_guard || {}), min_protect_hours: v },
                      }))
                    }
                  />
                </div>
                <div>
                  <Label>应急清理优先级</Label>
                  <Select
                    value={config.disk_guard?.sort_by || 'oldest_seeding'}
                    onValueChange={(v: string) =>
                      setConfig((p: any) => ({
                        ...p,
                        disk_guard: { ...(p.disk_guard || {}), sort_by: v },
                      }))
                    }
                    options={[
                      { value: 'oldest_seeding', label: '做种时间最久优先' },
                      { value: 'largest_size', label: '占用体积最大优先' },
                      { value: 'lowest_upspeed', label: '上传速度最慢优先' },
                      { value: 'highest_ratio', label: '分享率最高优先' },
                    ]}
                  />
                </div>
              </div>
            </div>
          </Surface>
        </TabsContent>

        {/* 3. 历史记录 */}
        <TabsContent value="history">
          <Surface padding="none" className="overflow-hidden">
            <div className="px-4 py-2.5 border-b border-[var(--border-hairline)] flex flex-wrap items-center justify-between gap-2">
              <div className="mp-tab-groove inline-flex items-center gap-0.5">
                {(
                  [
                    { id: 'all', label: `全部 (${history.length})` },
                    { id: 'success', label: '已清理' },
                    { id: 'failed', label: '失败' },
                  ] as const
                ).map(it => (
                  <button
                    key={it.id}
                    type="button"
                    onClick={() => setHistoryFilter(it.id)}
                    className={`h-[24px] px-2 rounded-[5px] text-[11.5px] font-medium cursor-pointer border transition-all ${
                      historyFilter === it.id
                        ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                        : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]'
                    }`}
                  >
                    {it.label}
                  </button>
                ))}
              </div>
              {history.length > 0 && (
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={async () => {
                    await api.delete(`${base}/history`)
                    setHistory([])
                    toast.success('已清空历史')
                  }}
                >
                  <Trash2 className="h-3 w-3" /> 清空
                </Button>
              )}
            </div>
            <div className="divide-y divide-[var(--border-hairline)] text-xs">
              {filteredHistory.length === 0 ? (
                <div className="py-10 text-center text-[var(--fg-muted)]">暂无清理记录</div>
              ) : (
                filteredHistory.slice(0, 50).map((h: any, idx: number) => (
                  <div
                    key={idx}
                    className="px-4 py-2.5 flex items-center justify-between gap-3 hover:bg-[var(--tile-bg)]"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2 min-w-0">
                        <Badge tone={h.status === 'failed' ? 'err' : 'ok'}>
                          {h.status === 'failed' ? '失败' : '已清理'}
                        </Badge>
                        <span className="font-medium text-[var(--fg-primary)] truncate">
                          {h.name || h.message || '清理任务'}
                        </span>
                      </div>
                      <div className="text-[11px] text-[var(--fg-muted)] mt-0.5 truncate">
                        {[h.downloader, h.rule_name || h.rule, h.reason, h.time].filter(Boolean).join(' · ') || '—'}
                      </div>
                    </div>
                    <span className="font-mono tabular-nums text-[var(--fg-secondary)] shrink-0">
                      {formatBytes(h.size || 0)}
                    </span>
                  </div>
                ))
              )}
            </div>
          </Surface>
        </TabsContent>
      </Tabs>

      {/* ==================== 新建 / 编辑清理规则弹窗 ==================== */}
      <Dialog
        open={ruleModal.open}
        onOpenChange={(open: boolean) => setRuleModal(p => ({ ...p, open }))}
      >
        <DialogContent size="lg">
          <DialogHeader>
            <DialogTitle>{ruleModal.index >= 0 ? '编辑清理规则' : '新建清理规则'}</DialogTitle>
            <DialogDescription>留空的数值或正则项表示不限制条件</DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-4">
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div className="sm:col-span-2">
                <Label>规则名称</Label>
                <Input
                  value={ruleModal.draft.name}
                  onChange={(e: any) => setRuleModal(p => ({ ...p, draft: { ...p.draft, name: e.target.value } }))}
                  placeholder="例如：已上云做种满 72 小时清理"
                />
              </div>
              <div>
                <Label>指标匹配逻辑</Label>
                <Select
                  value={ruleModal.draft.metric_logic || 'all'}
                  onValueChange={(v: string) =>
                    setRuleModal(p => ({ ...p, draft: { ...p.draft, metric_logic: v as 'all' | 'any' } }))
                  }
                  options={[
                    { value: 'all', label: '满足全部指标' },
                    { value: 'any', label: '满足任一指标' },
                  ]}
                />
              </div>
            </div>

            {overview.length > 0 && (
              <div>
                <Label>适用下载器（不选表示全部下载器）</Label>
                <div className="flex flex-wrap gap-1.5 mt-1">
                  {overview.map(dl => {
                    const active = (ruleModal.draft.downloaders || []).includes(dl.name)
                    return (
                      <button
                        key={dl.name}
                        type="button"
                        onClick={() => toggleDraftDownloader(dl.name)}
                        className={`h-7 px-2.5 rounded-md text-xs font-medium border cursor-pointer transition-colors ${
                          active
                            ? 'bg-[var(--accent-soft)] text-[var(--accent-primary)] border-[color-mix(in_srgb,var(--accent-primary)_40%,transparent)]'
                            : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)]'
                        }`}
                      >
                        {dl.name}
                      </button>
                    )
                  })}
                </div>
              </div>
            )}

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                <span className="text-xs text-[var(--fg-primary)]">同时删除本地文件</span>
                <Switch
                  checked={Boolean(ruleModal.draft.delete_files)}
                  onCheckedChange={(v: boolean) =>
                    setRuleModal(p => ({ ...p, draft: { ...p.draft, delete_files: v } }))
                  }
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                <span className="text-xs text-[var(--fg-primary)]">仅清理已入库上云</span>
                <Switch
                  checked={Boolean(ruleModal.draft.require_transferred)}
                  onCheckedChange={(v: boolean) =>
                    setRuleModal(p => ({ ...p, draft: { ...p.draft, require_transferred: v } }))
                  }
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between gap-2 min-h-[38px]">
                <span className="text-xs text-[var(--fg-primary)]">允许未完成种子</span>
                <Switch
                  checked={Boolean(ruleModal.draft.allow_incomplete)}
                  onCheckedChange={(v: boolean) =>
                    setRuleModal(p => ({ ...p, draft: { ...p.draft, allow_incomplete: v } }))
                  }
                />
              </div>
            </div>

            {/* 数值门槛 */}
            <div className="pt-2 border-t border-[var(--border-hairline)] space-y-2.5">
              <div className="text-xs font-medium text-[var(--fg-secondary)]">指标门槛（留空不限）</div>
              <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
                <div>
                  <Label>最小做种时长 (h)</Label>
                  <Input
                    type="number"
                    value={ruleModal.draft.min_seeding_hours ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, min_seeding_hours: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="如 72"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>最小添加时长 (h)</Label>
                  <Input
                    type="number"
                    value={ruleModal.draft.min_added_hours ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, min_added_hours: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="不限"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>最小分享率</Label>
                  <Input
                    type="number"
                    step="0.1"
                    value={ruleModal.draft.min_ratio ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, min_ratio: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="如 2.0"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>最大分享率</Label>
                  <Input
                    type="number"
                    step="0.1"
                    value={ruleModal.draft.max_ratio ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, max_ratio: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="不限"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>最小体积 (GB)</Label>
                  <Input
                    type="number"
                    value={ruleModal.draft.min_size_gb ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, min_size_gb: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="不限"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>最大体积 (GB)</Label>
                  <Input
                    type="number"
                    value={ruleModal.draft.max_size_gb ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, max_size_gb: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="不限"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>最大上传 (KB/s)</Label>
                  <Input
                    type="number"
                    value={ruleModal.draft.max_upspeed_kbps ?? ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({
                        ...p,
                        draft: { ...p.draft, max_upspeed_kbps: parseOptionalNumber(e.target.value) },
                      }))
                    }
                    placeholder="不限"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>单次上限（0 不限）</Label>
                  <NumberInput
                    min={0}
                    value={ruleModal.draft.max_delete_per_run ?? 0}
                    onValueChange={(v: number) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, max_delete_per_run: Math.max(0, v) } }))
                    }
                  />
                </div>
              </div>
            </div>

            {/* 正则匹配 */}
            <div className="pt-2 border-t border-[var(--border-hairline)] space-y-2.5">
              <div className="text-xs font-medium text-[var(--fg-secondary)]">正则精准过滤（可选）</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <Label>Tracker 正则</Label>
                  <Input
                    value={ruleModal.draft.tracker_regex || ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, tracker_regex: e.target.value } }))
                    }
                    placeholder="如 m-team|audiences"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>标签正则</Label>
                  <Input
                    value={ruleModal.draft.tag_regex || ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, tag_regex: e.target.value } }))
                    }
                    placeholder="如 已整理"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>种子名称正则</Label>
                  <Input
                    value={ruleModal.draft.name_regex || ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, name_regex: e.target.value } }))
                    }
                    placeholder="匹配名称"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>排除名称正则</Label>
                  <Input
                    value={ruleModal.draft.exclude_name_regex || ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, exclude_name_regex: e.target.value } }))
                    }
                    placeholder="命中即跳过"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>Tracker 报错消息正则</Label>
                  <Input
                    value={ruleModal.draft.tracker_msg_regex || ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, tracker_msg_regex: e.target.value } }))
                    }
                    placeholder="如 unregistered|not registered"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>保存路径正则</Label>
                  <Input
                    value={ruleModal.draft.save_path_regex || ''}
                    onChange={(e: any) =>
                      setRuleModal(p => ({ ...p, draft: { ...p.draft, save_path_regex: e.target.value } }))
                    }
                    placeholder="如 /downloads/movies"
                    className="font-mono text-xs"
                  />
                </div>
              </div>
            </div>
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setRuleModal(p => ({ ...p, open: false }))}>
              取消
            </Button>
            <Button variant="primary" size="sm" loading={busy === 'save'} onClick={() => void saveRuleFromModal()}>
              <Save className="h-3.5 w-3.5" /> 保存规则
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={confirmRunOpen}
        onOpenChange={setConfirmRunOpen}
        title="确认执行保种清理"
        description="将按已启用规则清理命中种子（未上 115 云端的种子仍受安全锁强制保护）。"
        confirmText="立即执行"
        danger
        loading={busy === 'run'}
        onConfirm={() => void runDryOrReal(false)}
      />
    </div>
  )
}
