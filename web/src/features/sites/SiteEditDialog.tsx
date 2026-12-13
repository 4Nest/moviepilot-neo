import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Copy,
  Download,
  Upload,
} from 'lucide-react'
import {
  Badge,
  Button,
  Collapsible,
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  Input,
  Label,
  NumberInput,
  SegmentedControl,
  Select,
  Switch,
  Textarea,
  formatBytes,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { SiteItem, SiteUserDataItem } from '@/lib/api/types'
import {
  formatRatio,
  getApiFailureMessage,
  parseSiteNote,
  readCookieCloudBlacklist,
  readSentinelAlert,
  type DownloaderClientOption,
  type SiteFormDraft,
} from './siteHelpers'

// ==================== 1. 新增 / 编辑站点弹窗 ====================

export function SiteEditDialog({
  editing,
  downloaders,
  saving,
  onChange,
  onClose,
  onSave,
}: {
  editing: SiteFormDraft | null
  downloaders: DownloaderClientOption[]
  saving: boolean
  onChange: (next: SiteFormDraft) => void
  onClose: () => void
  onSave: (draft: SiteFormDraft, rateLimitEnabled: boolean) => void
}) {
  const qc = useQueryClient()
  const [authModeTab, setAuthModeTab] = useState<'cookie' | 'api'>('cookie')
  const [rateLimitEnabled, setRateLimitEnabled] = useState(false)

  useEffect(() => {
    if (!editing) return
    const hasApi = Boolean(editing.apikey || editing.token)
    setAuthModeTab(hasApi && !editing.cookie ? 'api' : 'cookie')
    setRateLimitEnabled(Boolean(editing.limit_interval || editing.limit_count || editing.limit_seconds))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [editing?.id, Boolean(editing)])

  const toggleBlacklistMut = useMutation({
    mutationFn: async ({ id, blacklist }: { id: number; blacklist: boolean }) => {
      const res = await api.post<unknown>(`site/${id}/cookiecloud-blacklist`, { blacklist })
      const fail = getApiFailureMessage(res, '更新黑名单失败')
      if (fail) throw new Error(fail)
      return blacklist
    },
    onSuccess: (blacklist, vars) => {
      toast.success(blacklist ? '已加入 CookieCloud 黑名单' : '已移出 CookieCloud 黑名单')
      if (editing && editing.id === vars.id) {
        const prevNote = parseSiteNote(editing)
        onChange({ ...editing, note: { ...prevNote, cookiecloud_blacklist: blacklist } })
      }
      void qc.invalidateQueries({ queryKey: ['sites'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '更新 CookieCloud 黑名单失败，请稍后重试'),
  })

  const downloaderOptions = useMemo(() => {
    const base = [{ value: '', label: '默认下载器' }]
    const seen = new Set<string>([''])
    for (const c of downloaders) {
      const n = c.name.trim()
      if (n && !seen.has(n)) {
        seen.add(n)
        base.push({ value: n, label: c.default ? `${n}（默认）` : n })
      }
    }
    const cur = (editing?.downloader || '').trim()
    if (cur && !seen.has(cur)) {
      base.push({ value: cur, label: `${cur}（自定义）` })
    }
    return base
  }, [downloaders, editing?.downloader])

  return (
    <Dialog open={Boolean(editing)} onOpenChange={open => (!open ? onClose() : undefined)}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>{editing?.id ? `编辑站点 · ${editing.name}` : '新增站点'}</DialogTitle>
        </DialogHeader>
        {editing && (
          <DialogBody className="space-y-4">
            {/* 基础参数 */}
            <div className="grid grid-cols-1 sm:grid-cols-6 gap-3.5">
              <div className="sm:col-span-3">
                <Label>站点名称</Label>
                <Input
                  value={editing.name || ''}
                  onChange={e => onChange({ ...editing, name: e.target.value })}
                  placeholder="例如 M-Team"
                />
              </div>
              <div className="sm:col-span-1">
                <Label>优先级</Label>
                <NumberInput
                  min={1}
                  value={editing.pri ?? 1}
                  onValueChange={v => onChange({ ...editing, pri: v })}
                />
              </div>
              <div className="sm:col-span-2">
                <Label>超时时间</Label>
                <NumberInput
                  min={1}
                  max={300}
                  unit="秒"
                  value={editing.timeout ?? 15}
                  onValueChange={v => onChange({ ...editing, timeout: v })}
                />
              </div>

              <div className="sm:col-span-3">
                <Label>站点地址</Label>
                <Input
                  value={editing.url || ''}
                  onChange={e => onChange({ ...editing, url: e.target.value })}
                  placeholder="https://..."
                  className="font-mono text-xs mp-privacy"
                />
              </div>
              <div className="sm:col-span-3">
                <Label>RSS 地址</Label>
                <Input
                  value={editing.rss || ''}
                  onChange={e => onChange({ ...editing, rss: e.target.value })}
                  placeholder="https://.../torrentrss.php"
                  className="font-mono text-xs mp-privacy"
                />
              </div>

              <div className="sm:col-span-3">
                <Label>绑定下载器</Label>
                <Select
                  value={editing.downloader || ''}
                  onValueChange={v => onChange({ ...editing, downloader: v })}
                  options={downloaderOptions}
                />
              </div>
              <div className="sm:col-span-3">
                <Label>站点过滤正则</Label>
                <Input
                  value={editing.filter || ''}
                  onChange={e => onChange({ ...editing, filter: e.target.value })}
                  placeholder="留空不启用"
                  className="font-mono text-xs"
                />
              </div>
            </div>

            {/* 凭据认证：Cookie / API */}
            <div className="mp-well p-3.5 space-y-3">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <SegmentedControl
                  size="sm"
                  value={authModeTab}
                  onValueChange={setAuthModeTab}
                  options={[
                    { value: 'cookie', label: 'Cookie 认证' },
                    { value: 'api', label: 'API 令牌' },
                  ]}
                />
                {authModeTab === 'cookie' && editing.cookie && (
                  <button
                    type="button"
                    onClick={async () => {
                      const ok = await copyTextToClipboard(editing.cookie || '')
                      if (ok) toast.info('已复制 Cookie')
                      else toast.error('复制 Cookie 失败，请手动选中复制')
                    }}
                    className="text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-1 cursor-pointer"
                  >
                    <Copy className="h-3.5 w-3.5" />
                    复制 Cookie
                  </button>
                )}
              </div>

              <div className="min-h-[224px]">
                {authModeTab === 'cookie' ? (
                  <div key="site-auth-cookie" className="space-y-3 mp-anim-tab-in">
                    <div>
                      <Label>Cookie</Label>
                      <Textarea
                        rows={6}
                        value={editing.cookie || ''}
                        onChange={e => onChange({ ...editing, cookie: e.target.value })}
                        placeholder="留空则由 CookieCloud 同步"
                        className="font-mono text-xs min-h-[132px] leading-relaxed mp-privacy"
                      />
                    </div>
                    <div>
                      <Label>User-Agent</Label>
                      <Input
                        value={editing.ua || ''}
                        onChange={e => onChange({ ...editing, ua: e.target.value })}
                        placeholder="留空跟随全局 User-Agent"
                        className="font-mono text-xs"
                      />
                    </div>
                  </div>
                ) : (
                  <div key="site-auth-api" className="grid grid-cols-1 sm:grid-cols-2 gap-3 mp-anim-tab-in">
                    <div>
                      <Label>Authorization Token</Label>
                      <div className="relative">
                        <Input
                          type="text"
                          value={editing.token || ''}
                          onChange={e => onChange({ ...editing, token: e.target.value })}
                          placeholder="Bearer ..."
                          className={`font-mono text-xs mp-privacy ${editing.token ? 'pr-8' : ''}`}
                        />
                        {editing.token && (
                          <button
                            type="button"
                            title="复制 Token"
                            aria-label="复制 Token"
                            onClick={async () => {
                              const ok = await copyTextToClipboard(editing.token || '')
                              if (ok) toast.info('已复制 Token')
                              else toast.error('复制 Token 失败，请手动选中复制')
                            }}
                            className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                          >
                            <Copy className="h-3.5 w-3.5" />
                          </button>
                        )}
                      </div>
                    </div>
                    <div>
                      <Label>API Key</Label>
                      <div className="relative">
                        <Input
                          type="text"
                          value={editing.apikey || ''}
                          onChange={e => onChange({ ...editing, apikey: e.target.value })}
                          placeholder="x-api-key"
                          className={`font-mono text-xs mp-privacy ${editing.apikey ? 'pr-8' : ''}`}
                        />
                        {editing.apikey && (
                          <button
                            type="button"
                            title="复制 API Key"
                            aria-label="复制 API Key"
                            onClick={async () => {
                              const ok = await copyTextToClipboard(editing.apikey || '')
                              if (ok) toast.info('已复制 API Key')
                              else toast.error('复制 API Key 失败，请手动选中复制')
                            }}
                            className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                          >
                            <Copy className="h-3.5 w-3.5" />
                          </button>
                        )}
                      </div>
                    </div>
                  </div>
                )}
              </div>
            </div>

            {/* 访问频率流控 */}
            <div className="mp-well p-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-[var(--fg-primary)]">访问频率流控</span>
                <Switch checked={rateLimitEnabled} onCheckedChange={setRateLimitEnabled} />
              </div>
              <Collapsible open={rateLimitEnabled}>
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 pt-3">
                  <div>
                    <Label>单位周期</Label>
                    <NumberInput
                      min={0}
                      unit="秒"
                      value={editing.limit_interval ?? 0}
                      onValueChange={v => onChange({ ...editing, limit_interval: v })}
                    />
                  </div>
                  <div>
                    <Label>周期次数</Label>
                    <NumberInput
                      min={0}
                      unit="次"
                      value={editing.limit_count ?? 0}
                      onValueChange={v => onChange({ ...editing, limit_count: v })}
                    />
                  </div>
                  <div>
                    <Label>最小间隔</Label>
                    <NumberInput
                      min={0}
                      unit="秒"
                      value={editing.limit_seconds ?? 0}
                      onValueChange={v => onChange({ ...editing, limit_seconds: v })}
                    />
                  </div>
                </div>
              </Collapsible>
            </div>

            {/* 独立开关区（齐平双列） */}
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
              <div className="mp-switch-card flex items-center justify-between h-9">
                <span className="text-xs font-medium text-[var(--fg-primary)]">启用站点</span>
                <Switch
                  checked={editing.is_active !== false}
                  onCheckedChange={v => onChange({ ...editing, is_active: v })}
                />
              </div>
              <div
                className="mp-switch-card flex items-center justify-between h-9"
                title="开启后无需站点认证即可参与搜索与 RSS 订阅（适用于公开 BT/RSS 站点）"
              >
                <span className="text-xs font-medium text-[var(--fg-primary)]">公开站点</span>
                <Switch
                  checked={Boolean(editing.public)}
                  onCheckedChange={v => onChange({ ...editing, public: v ? 1 : 0 })}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between h-9">
                <span className="text-xs font-medium text-[var(--fg-primary)]">使用代理</span>
                <Switch
                  checked={Boolean(editing.proxy)}
                  onCheckedChange={v => onChange({ ...editing, proxy: v })}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between h-9">
                <span className="text-xs font-medium text-[var(--fg-primary)]">模拟浏览器渲染</span>
                <Switch
                  checked={Boolean(editing.render)}
                  onCheckedChange={v => onChange({ ...editing, render: v })}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between h-9">
                <span className="text-xs font-medium text-[var(--fg-primary)]">单站健康预警</span>
                <Switch
                  checked={readSentinelAlert(editing)}
                  onCheckedChange={v => {
                    const prevNote = parseSiteNote(editing)
                    onChange({ ...editing, note: { ...prevNote, sentinel_alert: v } })
                  }}
                />
              </div>
              <div className="mp-switch-card flex items-center justify-between h-9">
                <span className="text-xs font-medium text-[var(--fg-primary)]">CookieCloud 黑名单</span>
                <Switch
                  checked={readCookieCloudBlacklist(editing)}
                  disabled={toggleBlacklistMut.isPending}
                  onCheckedChange={v => {
                    if (editing.id) {
                      toggleBlacklistMut.mutate({ id: editing.id, blacklist: v })
                    } else {
                      const prevNote = parseSiteNote(editing)
                      onChange({ ...editing, note: { ...prevNote, cookiecloud_blacklist: v } })
                    }
                  }}
                />
              </div>
            </div>
          </DialogBody>
        )}
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={onClose}>
            取消
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={saving}
            onClick={() => editing && onSave(editing, rateLimitEnabled)}
          >
            保存
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// ==================== 2. 站点汇总统计弹窗 ====================

export function SiteStatsDialog({
  open,
  userDataList,
  totals,
  onOpenChange,
}: {
  open: boolean
  userDataList: SiteUserDataItem[]
  totals: { upload: number; download: number; seeding: number; seedingSize: number }
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>站点数据统计</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5 mp-privacy">
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">总上传</div>
              <div className="mt-1 text-base font-semibold font-mono text-[var(--status-ok)] tabular-nums">
                {formatBytes(totals.upload)}
              </div>
            </div>
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">总下载</div>
              <div className="mt-1 text-base font-semibold font-mono text-[var(--status-info)] tabular-nums">
                {formatBytes(totals.download)}
              </div>
            </div>
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">总做种数</div>
              <div className="mt-1 text-base font-semibold font-mono text-[var(--fg-primary)] tabular-nums">
                {totals.seeding}
              </div>
            </div>
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">保种体积</div>
              <div className="mt-1 text-base font-semibold font-mono text-[var(--fg-primary)] tabular-nums">
                {formatBytes(totals.seedingSize)}
              </div>
            </div>
          </div>

          {userDataList.length === 0 ? (
            <EmptyState title="暂无站点流量快照" />
          ) : (
            <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)] mp-privacy">
              {userDataList.map(u => (
                <div key={u.domain} className="px-3.5 py-2.5 flex items-center justify-between gap-3 text-xs">
                  <div className="min-w-0 flex items-center gap-2">
                    <span className="font-medium text-[var(--fg-primary)] truncate">
                      {(u as { name?: string }).name || u.domain}
                    </span>
                    {u.user_level && <Badge tone="neutral">{u.user_level}</Badge>}
                  </div>
                  <div className="flex items-center gap-3 font-mono text-[11.5px] tabular-nums shrink-0">
                    <span className="text-[var(--status-ok)]">↑ {formatBytes(u.upload || 0)}</span>
                    <span className="text-[var(--status-info)]">↓ {formatBytes(u.download || 0)}</span>
                    <span className="text-[var(--fg-primary)]">R {formatRatio(u.ratio)}</span>
                    <span className="text-[var(--fg-muted)]">{u.seeding} 种</span>
                  </div>
                </div>
              ))}
            </div>
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

// ==================== 3. 导出 / 导入站点 JSON 弹窗 ====================

export function SiteExportDialog({
  open,
  sites,
  onOpenChange,
}: {
  open: boolean
  sites: SiteItem[]
  onOpenChange: (open: boolean) => void
}) {
  const [maskSecrets, setMaskSecrets] = useState(true)

  const jsonText = useMemo(() => {
    const payload = sites.map(s => {
      const base: Record<string, unknown> = {
        name: s.name,
        domain: s.domain,
        url: s.url,
        pri: s.pri ?? 1,
        rss: s.rss || '',
        proxy: Boolean(s.proxy),
        render: Boolean((s as SiteFormDraft).render),
        filter: s.filter || '',
        downloader: s.downloader || '',
        timeout: s.timeout ?? 15,
        limit_interval: s.limit_interval ?? 0,
        limit_count: s.limit_count ?? 0,
        limit_seconds: s.limit_seconds ?? 0,
        is_active: s.is_active !== false,
        ua: s.ua || '',
      }
      if (!maskSecrets) {
        base.cookie = s.cookie || ''
        base.apikey = s.apikey || ''
        base.token = (s as SiteFormDraft).token || ''
      }
      return base
    })
    return JSON.stringify(payload, null, 2)
  }, [sites, maskSecrets])

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>导出站点配置 ({sites.length})</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-3">
          <div className="mp-switch-card flex items-center justify-between h-9">
            <span className="text-xs font-medium text-[var(--fg-primary)]">脱敏导出（排除 Cookie / API Key / Token）</span>
            <Switch checked={maskSecrets} onCheckedChange={setMaskSecrets} />
          </div>
          <Textarea
            rows={12}
            readOnly
            value={jsonText}
            className={`font-mono text-[11.5px] ${!maskSecrets ? 'mp-privacy' : ''}`}
          />
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
          <Button
            variant="secondary"
            size="sm"
            onClick={async () => {
              const ok = await copyTextToClipboard(jsonText)
              if (ok) toast.success('已复制站点 JSON')
              else toast.error('复制站点 JSON 失败，请手动全选复制或点击下载')
            }}
          >
            <Copy className="h-3.5 w-3.5" />
            复制
          </Button>
          <Button
            variant="primary"
            size="sm"
            onClick={() => {
              const blob = new Blob([jsonText], { type: 'application/json;charset=utf-8' })
              const url = URL.createObjectURL(blob)
              const a = document.createElement('a')
              a.href = url
              a.download = `moviepilot-sites-${new Date().toISOString().slice(0, 10)}.json`
              a.click()
              URL.revokeObjectURL(url)
              toast.success('已下载站点 JSON')
            }}
          >
            <Download className="h-3.5 w-3.5" />
            下载
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function SiteImportDialog({
  open,
  existingSites,
  onOpenChange,
  onImported,
}: {
  open: boolean
  existingSites: SiteItem[]
  onOpenChange: (open: boolean) => void
  onImported: () => void
}) {
  const [importText, setImportText] = useState('')
  const [skipExisting, setSkipExisting] = useState(true)
  const [importing, setImporting] = useState(false)
  const fileRef = useRef<HTMLInputElement | null>(null)

  const parsed = useMemo(() => {
    const raw = importText.trim()
    if (!raw) return { items: [] as SiteFormDraft[], error: '' }
    try {
      const data = JSON.parse(raw) as unknown
      const arr = Array.isArray(data)
        ? data
        : data && typeof data === 'object' && Array.isArray((data as { sites?: unknown[] }).sites)
          ? (data as { sites: unknown[] }).sites
          : null
      if (!arr) return { items: [] as SiteFormDraft[], error: '需为 JSON 数组或 { sites: [...] }' }
      const valid = arr
        .filter((x): x is Record<string, unknown> => Boolean(x && typeof x === 'object'))
        .map(x => ({
          name: String(x.name || '').trim(),
          url: String(x.url || '').trim(),
          domain: String(x.domain || '').trim(),
          pri: Number(x.pri) || 1,
          rss: String(x.rss || ''),
          cookie: String(x.cookie || ''),
          ua: String(x.ua || ''),
          apikey: String(x.apikey || ''),
          token: String(x.token || ''),
          proxy: Boolean(x.proxy),
          render: Boolean(x.render),
          filter: String(x.filter || ''),
          downloader: String(x.downloader || ''),
          timeout: Number(x.timeout) || 15,
          limit_interval: Number(x.limit_interval) || 0,
          limit_count: Number(x.limit_count) || 0,
          limit_seconds: Number(x.limit_seconds) || 0,
          is_active: x.is_active !== false,
        }))
        .filter(x => x.name && x.url)
      return { items: valid, error: valid.length === 0 ? '未识别到含 name 与 url 的有效条目' : '' }
    } catch {
      return { items: [] as SiteFormDraft[], error: 'JSON 语法错误' }
    }
  }, [importText])

  const handleImport = async () => {
    if (parsed.items.length === 0) return
    setImporting(true)
    const existingSet = new Set(existingSites.map(s => (s.domain || s.url || '').toLowerCase()))
    let created = 0
    let skipped = 0
    let failed = 0
    try {
      for (const item of parsed.items) {
        let host = (item.domain || '').toLowerCase()
        if (!host && item.url) {
          try {
            host = new URL(item.url).hostname.toLowerCase()
          } catch {
            host = item.url.toLowerCase()
          }
        }
        if (skipExisting && host && existingSet.has(host)) {
          skipped += 1
          continue
        }
        try {
          const res = await api.post<unknown>('site/', { ...item, domain: item.domain || host })
          if (getApiFailureMessage(res, '失败')) {
            failed += 1
          } else {
            created += 1
            if (host) existingSet.add(host)
          }
        } catch {
          failed += 1
        }
      }
      toast.success(`导入完成：新增 ${created}，跳过 ${skipped}${failed > 0 ? `，失败 ${failed}` : ''}`)
      onOpenChange(false)
      setImportText('')
      onImported()
    } finally {
      setImporting(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>导入站点配置</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-3">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div>
              <input
                ref={fileRef}
                type="file"
                accept="application/json,.json"
                className="hidden"
                onChange={e => {
                  const file = e.target.files?.[0]
                  if (!file) return
                  const reader = new FileReader()
                  reader.onload = () => setImportText(String(reader.result || ''))
                  reader.readAsText(file, 'utf-8')
                  e.target.value = ''
                }}
              />
              <Button size="sm" variant="secondary" onClick={() => fileRef.current?.click()}>
                <Upload className="h-3.5 w-3.5" />
                选择 JSON 文件
              </Button>
            </div>
            <div className="flex items-center gap-2">
              <span className="text-xs text-[var(--fg-secondary)]">跳过已存在站点</span>
              <Switch checked={skipExisting} onCheckedChange={setSkipExisting} />
            </div>
          </div>

          <Textarea
            rows={10}
            value={importText}
            onChange={e => setImportText(e.target.value)}
            placeholder='[{"name": "M-Team", "url": "https://kp.m-team.cc", "pri": 1}]'
            className="font-mono text-[11.5px]"
          />

          {parsed.error ? (
            <div className="text-xs text-[var(--status-err)]">{parsed.error}</div>
          ) : parsed.items.length > 0 ? (
            <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)]">
              已识别 <span className="font-semibold text-[var(--fg-primary)]">{parsed.items.length}</span> 个站点：
              {parsed.items.slice(0, 6).map(i => i.name).join('、')}
              {parsed.items.length > 6 ? ' 等' : ''}
            </div>
          ) : null}
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={importing}
            disabled={parsed.items.length === 0 || Boolean(parsed.error)}
            onClick={() => void handleImport()}
          >
            导入 ({parsed.items.length})
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
