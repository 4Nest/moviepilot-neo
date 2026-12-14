import { useEffect, useId, useMemo, useRef, useState } from 'react'
import {
  Activity,
  Copy,
  Download,
  RotateCcw,
  ShieldAlert,
  Upload,
} from 'lucide-react'
import {
  Badge,
  Button,
  Collapsible,
  ConfirmDialog,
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
  cn,
  formatBytes,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { SiteItem, SiteStatisticItem, SiteUserDataItem } from '@/lib/api/types'
import {
  formatRatio,
  formatSiteLatency,
  getApiFailureMessage,
  getConnectionStatus,
  getConnectionStatusLabel,
  parseSiteNote,
  readCookieCloudBlacklist,
  readSentinelAlert,
  sanitizeRssUrlForExport,
  type DownloaderClientOption,
  type SiteFormDraft,
} from './siteHelpers'

// 归一化站点表单快照，精确判定脏态（包含流控开关、黑名单与健康预警开关）
function serializeSiteDraft(draft: SiteFormDraft | null, rateLimitEnabled: boolean): string {
  if (!draft) return ''
  return JSON.stringify({
    name: draft.name || '',
    pri: Number(draft.pri) || 1,
    timeout: Number(draft.timeout) || 15,
    url: draft.url || '',
    rss: draft.rss || '',
    downloader: draft.downloader || '',
    filter: draft.filter || '',
    cookie: draft.cookie || '',
    ua: draft.ua || '',
    token: draft.token || '',
    apikey: draft.apikey || '',
    rateLimitEnabled,
    limit_interval: rateLimitEnabled ? Number(draft.limit_interval) || 0 : 0,
    limit_count: rateLimitEnabled ? Number(draft.limit_count) || 0 : 0,
    limit_seconds: rateLimitEnabled ? Number(draft.limit_seconds) || 0 : 0,
    is_active: draft.is_active !== false,
    public: Boolean(draft.public),
    proxy: Boolean(draft.proxy),
    render: Boolean(draft.render),
    sentinel_alert: readSentinelAlert(draft),
    cookiecloud_blacklist: readCookieCloudBlacklist(draft),
  })
}

const INLINE_COPY_BTN_CLS =
  'mp-touch-target absolute right-1 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1'

// ==================== 1. 新增 / 编辑站点弹窗 ====================

export function SiteEditDialog({
  editing,
  stat,
  downloaders,
  saving,
  savingMode = null,
  resettingCircuit = false,
  onChange,
  onClose,
  onSave,
  onResetCircuit,
}: {
  editing: SiteFormDraft | null
  stat?: SiteStatisticItem
  downloaders: DownloaderClientOption[]
  saving: boolean
  savingMode?: 'save' | 'saveAndTest' | null
  resettingCircuit?: boolean
  onChange: (next: SiteFormDraft) => void
  onClose: () => void
  onSave: (draft: SiteFormDraft, rateLimitEnabled: boolean, options?: { testAfterSave?: boolean }) => void
  onResetCircuit?: (domain: string) => void
}) {
  const formId = useId()
  const nameInputRef = useRef<HTMLInputElement | null>(null)
  const urlInputRef = useRef<HTMLInputElement | null>(null)

  const [authModeTab, setAuthModeTab] = useState<'cookie' | 'api'>('cookie')
  const [rateLimitEnabled, setRateLimitEnabled] = useState(false)
  const [initialSnapshot, setInitialSnapshot] = useState('')
  const [discardConfirmOpen, setDiscardConfirmOpen] = useState(false)
  const [fieldErrors, setFieldErrors] = useState<{ name?: string; url?: string }>({})

  const isOpen = Boolean(editing)

  useEffect(() => {
    if (!editing) {
      setInitialSnapshot('')
      setFieldErrors({})
      setDiscardConfirmOpen(false)
      return
    }
    const hasApi = Boolean(editing.apikey || editing.token)
    const initialRateLimit = Boolean(editing.limit_interval || editing.limit_count || editing.limit_seconds)
    setAuthModeTab(hasApi && !editing.cookie ? 'api' : 'cookie')
    setRateLimitEnabled(initialRateLimit)
    setInitialSnapshot(serializeSiteDraft(editing, initialRateLimit))
    setFieldErrors({})
    setDiscardConfirmOpen(false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [editing?.id, isOpen])

  const currentSnapshot = useMemo(
    () => serializeSiteDraft(editing, rateLimitEnabled),
    [editing, rateLimitEnabled],
  )
  const isDirty = isOpen && Boolean(initialSnapshot) && currentSnapshot !== initialSnapshot

  const requestClose = () => {
    if (saving) return
    if (isDirty) {
      setDiscardConfirmOpen(true)
      return
    }
    onClose()
  }

  const handleSubmit = (testAfterSave: boolean) => {
    if (!editing || saving) return
    const nextErrors: { name?: string; url?: string } = {}
    if (!(editing.name || '').trim()) {
      nextErrors.name = '请填写站点名称'
    }
    if (!(editing.url || '').trim()) {
      nextErrors.url = '请填写站点地址'
    }
    if (nextErrors.name || nextErrors.url) {
      setFieldErrors(nextErrors)
      if (nextErrors.name) nameInputRef.current?.focus()
      else if (nextErrors.url) urlInputRef.current?.focus()
      return
    }
    setFieldErrors({})
    onSave(editing, rateLimitEnabled, { testAfterSave })
  }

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

  const connStatus = getConnectionStatus(stat)
  const connLabel = getConnectionStatusLabel(connStatus)
  const latencyText = formatSiteLatency(stat?.seconds)

  return (
    <>
      <Dialog
        open={isOpen}
        onOpenChange={open => {
          if (!open) requestClose()
        }}
      >
        <DialogContent
          size="lg"
          onEscapeKeyDown={e => {
            if (isDirty) {
              e.preventDefault()
              setDiscardConfirmOpen(true)
            }
          }}
          onPointerDownOutside={e => {
            if (isDirty) {
              e.preventDefault()
              setDiscardConfirmOpen(true)
            }
          }}
          onInteractOutside={e => {
            if (isDirty) {
              e.preventDefault()
            }
          }}
        >
          <DialogHeader>
            <DialogTitle>{editing?.id ? `编辑站点 · ${editing.name}` : '新增站点'}</DialogTitle>
          </DialogHeader>
          {editing && (
            <DialogBody className="space-y-4">
              {/* 编辑已有站点：顶部回显健康/熔断状态与最近报错 */}
              {Boolean(editing.id) && (
                <div
                  className={cn(
                    'rounded-[10px] px-3.5 py-2.5 text-xs space-y-1.5',
                    stat?.circuit_open || connStatus === 'failed'
                      ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                      : 'mp-well text-[var(--fg-secondary)]',
                  )}
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-2 flex-wrap min-w-0">
                      {stat?.circuit_open ? (
                        <Badge tone="err">
                          <ShieldAlert className="h-3 w-3" aria-hidden="true" />
                          已熔断
                        </Badge>
                      ) : (
                        <Badge
                          tone={
                            connStatus === 'connected'
                              ? 'ok'
                              : connStatus === 'slow'
                                ? 'warn'
                                : connStatus === 'failed'
                                  ? 'err'
                                  : 'neutral'
                          }
                        >
                          {connLabel}
                        </Badge>
                      )}
                      {latencyText && (
                        <span className="text-[11px] tabular-nums text-[var(--fg-secondary)]">
                          响应 {latencyText}
                        </span>
                      )}
                      {typeof stat?.consecutive_fails === 'number' && stat.consecutive_fails > 0 && (
                        <span className="text-[11px] tabular-nums">
                          连续失败 {stat.consecutive_fails} 次
                        </span>
                      )}
                      {!stat && (
                        <span className="text-[11px] text-[var(--fg-muted)]">尚无连通性检测记录</span>
                      )}
                    </div>
                    {stat?.circuit_open && editing.domain && onResetCircuit && (
                      <Button
                        size="xs"
                        variant="secondary"
                        loading={resettingCircuit}
                        onClick={() => onResetCircuit(editing.domain!)}
                        className="mp-touch-target shrink-0"
                      >
                        <RotateCcw className="h-3 w-3" />
                        解除熔断
                      </Button>
                    )}
                  </div>
                  {stat?.last_error && (
                    <div className="text-[11px] leading-4 break-all mp-privacy">
                      最近报错：{stat.last_error}
                    </div>
                  )}
                </div>
              )}

              {/* 基础参数 */}
              <div className="grid grid-cols-1 sm:grid-cols-6 gap-3.5">
                <div className="sm:col-span-3">
                  <Label htmlFor={`${formId}-name`}>站点名称</Label>
                  <Input
                    ref={nameInputRef}
                    id={`${formId}-name`}
                    value={editing.name || ''}
                    aria-invalid={Boolean(fieldErrors.name)}
                    aria-describedby={fieldErrors.name ? `${formId}-name-error` : undefined}
                    onChange={e => {
                      const val = e.target.value
                      onChange({ ...editing, name: val })
                      if (fieldErrors.name && val.trim()) {
                        setFieldErrors(prev => ({ ...prev, name: undefined }))
                      }
                    }}
                    placeholder="例如 M-Team"
                    className={fieldErrors.name ? 'border-[var(--status-err)] focus:border-[var(--status-err)]' : undefined}
                  />
                  {fieldErrors.name && (
                    <p id={`${formId}-name-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                      {fieldErrors.name}
                    </p>
                  )}
                </div>
                <div className="sm:col-span-1">
                  <Label htmlFor={`${formId}-pri`}>优先级</Label>
                  <NumberInput
                    id={`${formId}-pri`}
                    min={1}
                    value={editing.pri ?? 1}
                    onValueChange={v => onChange({ ...editing, pri: v })}
                  />
                </div>
                <div className="sm:col-span-2">
                  <Label htmlFor={`${formId}-timeout`}>超时时间</Label>
                  <NumberInput
                    id={`${formId}-timeout`}
                    min={1}
                    max={300}
                    unit="秒"
                    value={editing.timeout ?? 15}
                    onValueChange={v => onChange({ ...editing, timeout: v })}
                  />
                </div>

                <div className="sm:col-span-3">
                  <Label htmlFor={`${formId}-url`}>站点地址</Label>
                  <Input
                    ref={urlInputRef}
                    id={`${formId}-url`}
                    type="text"
                    value={editing.url || ''}
                    aria-invalid={Boolean(fieldErrors.url)}
                    aria-describedby={fieldErrors.url ? `${formId}-url-error` : undefined}
                    onChange={e => {
                      const val = e.target.value
                      onChange({ ...editing, url: val })
                      if (fieldErrors.url && val.trim()) {
                        setFieldErrors(prev => ({ ...prev, url: undefined }))
                      }
                    }}
                    placeholder="https://..."
                    className={cn(
                      'font-mono text-xs mp-privacy',
                      fieldErrors.url && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                    )}
                  />
                  {fieldErrors.url && (
                    <p id={`${formId}-url-error`} role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                      {fieldErrors.url}
                    </p>
                  )}
                </div>
                <div className="sm:col-span-3">
                  <Label htmlFor={`${formId}-rss`}>RSS 地址</Label>
                  <div className="relative">
                    <Input
                      id={`${formId}-rss`}
                      type="text"
                      value={editing.rss || ''}
                      onChange={e => onChange({ ...editing, rss: e.target.value })}
                      placeholder="https://.../torrentrss.php"
                      className={cn('font-mono text-xs mp-privacy', editing.rss && 'pr-8')}
                    />
                    {editing.rss && (
                      <button
                        type="button"
                        title="复制 RSS 地址"
                        aria-label="复制 RSS 地址"
                        onClick={async () => {
                          const ok = await copyTextToClipboard(editing.rss || '')
                          if (ok) toast.info('已复制 RSS 地址')
                          else toast.error('复制 RSS 地址失败，请手动选中复制')
                        }}
                        className={INLINE_COPY_BTN_CLS}
                      >
                        <Copy className="h-3.5 w-3.5" />
                      </button>
                    )}
                  </div>
                </div>

                <div className="sm:col-span-3">
                  <Label htmlFor={`${formId}-downloader`}>绑定下载器</Label>
                  <Select
                    id={`${formId}-downloader`}
                    value={editing.downloader || ''}
                    onValueChange={v => onChange({ ...editing, downloader: v })}
                    options={downloaderOptions}
                  />
                </div>
                <div className="sm:col-span-3">
                  <Label htmlFor={`${formId}-filter`}>站点过滤正则</Label>
                  <Input
                    id={`${formId}-filter`}
                    value={editing.filter || ''}
                    onChange={e => onChange({ ...editing, filter: e.target.value })}
                    placeholder="留空不启用"
                    className="font-mono text-xs"
                  />
                </div>
              </div>

              {/* 凭据认证：Cookie / API（严守明文 + font-mono + .mp-privacy + 一键复制契约） */}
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
                      className="mp-touch-target text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] inline-flex items-center gap-1 px-1.5 py-0.5 rounded cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1"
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
                        <Label htmlFor={`${formId}-cookie`}>Cookie</Label>
                        <Textarea
                          id={`${formId}-cookie`}
                          rows={6}
                          value={editing.cookie || ''}
                          onChange={e => onChange({ ...editing, cookie: e.target.value })}
                          placeholder="留空则由 CookieCloud 同步"
                          className="font-mono text-xs min-h-[132px] leading-relaxed mp-privacy"
                        />
                      </div>
                      <div>
                        <Label htmlFor={`${formId}-ua`}>User-Agent</Label>
                        <Input
                          id={`${formId}-ua`}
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
                        <Label htmlFor={`${formId}-token`}>Authorization Token</Label>
                        <div className="relative">
                          <Input
                            id={`${formId}-token`}
                            type="text"
                            value={editing.token || ''}
                            onChange={e => onChange({ ...editing, token: e.target.value })}
                            placeholder="Bearer ..."
                            className={cn('font-mono text-xs mp-privacy', editing.token && 'pr-8')}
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
                              className={INLINE_COPY_BTN_CLS}
                            >
                              <Copy className="h-3.5 w-3.5" />
                            </button>
                          )}
                        </div>
                      </div>
                      <div>
                        <Label htmlFor={`${formId}-apikey`}>API Key</Label>
                        <div className="relative">
                          <Input
                            id={`${formId}-apikey`}
                            type="text"
                            value={editing.apikey || ''}
                            onChange={e => onChange({ ...editing, apikey: e.target.value })}
                            placeholder="x-api-key"
                            className={cn('font-mono text-xs mp-privacy', editing.apikey && 'pr-8')}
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
                              className={INLINE_COPY_BTN_CLS}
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

              {/* 访问频率流控（开关 1） */}
              <div className="mp-well p-3.5">
                <div className="flex items-center justify-between gap-2">
                  <label
                    htmlFor={`${formId}-rate-limit`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none"
                  >
                    访问频率流控
                  </label>
                  <Switch
                    id={`${formId}-rate-limit`}
                    checked={rateLimitEnabled}
                    onCheckedChange={setRateLimitEnabled}
                  />
                </div>
                <Collapsible open={rateLimitEnabled}>
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 pt-3">
                    <div>
                      <Label htmlFor={`${formId}-limit-interval`}>单位周期</Label>
                      <NumberInput
                        id={`${formId}-limit-interval`}
                        min={0}
                        unit="秒"
                        value={editing.limit_interval ?? 0}
                        onValueChange={v => onChange({ ...editing, limit_interval: v })}
                      />
                    </div>
                    <div>
                      <Label htmlFor={`${formId}-limit-count`}>周期次数</Label>
                      <NumberInput
                        id={`${formId}-limit-count`}
                        min={0}
                        unit="次"
                        value={editing.limit_count ?? 0}
                        onValueChange={v => onChange({ ...editing, limit_count: v })}
                      />
                    </div>
                    <div>
                      <Label htmlFor={`${formId}-limit-seconds`}>最小间隔</Label>
                      <NumberInput
                        id={`${formId}-limit-seconds`}
                        min={0}
                        unit="秒"
                        value={editing.limit_seconds ?? 0}
                        onValueChange={v => onChange({ ...editing, limit_seconds: v })}
                      />
                    </div>
                  </div>
                </Collapsible>
              </div>

              {/* 独立开关区（齐平双列，开关 2~7 全部绑定 id/htmlFor；黑名单随表单统一落库） */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                <div className="mp-switch-card flex items-center justify-between h-9">
                  <label
                    htmlFor={`${formId}-is-active`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                  >
                    启用站点
                  </label>
                  <Switch
                    id={`${formId}-is-active`}
                    checked={editing.is_active !== false}
                    onCheckedChange={v => onChange({ ...editing, is_active: v })}
                  />
                </div>
                <div
                  className="mp-switch-card flex items-center justify-between h-9"
                  title="开启后无需站点认证即可参与搜索与 RSS 订阅（适用于公开 BT/RSS 站点）"
                >
                  <label
                    htmlFor={`${formId}-is-public`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                  >
                    公开站点
                  </label>
                  <Switch
                    id={`${formId}-is-public`}
                    checked={Boolean(editing.public)}
                    onCheckedChange={v => onChange({ ...editing, public: v ? 1 : 0 })}
                  />
                </div>
                <div className="mp-switch-card flex items-center justify-between h-9">
                  <label
                    htmlFor={`${formId}-proxy`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                  >
                    使用代理
                  </label>
                  <Switch
                    id={`${formId}-proxy`}
                    checked={Boolean(editing.proxy)}
                    onCheckedChange={v => onChange({ ...editing, proxy: v })}
                  />
                </div>
                <div className="mp-switch-card flex items-center justify-between h-9">
                  <label
                    htmlFor={`${formId}-render`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                  >
                    模拟浏览器渲染
                  </label>
                  <Switch
                    id={`${formId}-render`}
                    checked={Boolean(editing.render)}
                    onCheckedChange={v => onChange({ ...editing, render: v })}
                  />
                </div>
                <div className="mp-switch-card flex items-center justify-between h-9">
                  <label
                    htmlFor={`${formId}-sentinel-alert`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                  >
                    单站健康预警
                  </label>
                  <Switch
                    id={`${formId}-sentinel-alert`}
                    checked={readSentinelAlert(editing)}
                    onCheckedChange={v => {
                      const prevNote = parseSiteNote(editing)
                      onChange({ ...editing, note: { ...prevNote, sentinel_alert: v } })
                    }}
                  />
                </div>
                <div className="mp-switch-card flex items-center justify-between h-9">
                  <label
                    htmlFor={`${formId}-cc-blacklist`}
                    className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                  >
                    CookieCloud 黑名单
                  </label>
                  <Switch
                    id={`${formId}-cc-blacklist`}
                    checked={readCookieCloudBlacklist(editing)}
                    onCheckedChange={v => {
                      const prevNote = parseSiteNote(editing)
                      onChange({ ...editing, note: { ...prevNote, cookiecloud_blacklist: v } })
                    }}
                  />
                </div>
              </div>
            </DialogBody>
          )}
          <DialogFooter>
            <Button variant="ghost" size="sm" disabled={saving} onClick={requestClose}>
              取消
            </Button>
            <Button
              variant="secondary"
              size="sm"
              loading={saving && savingMode === 'saveAndTest'}
              disabled={saving && savingMode !== 'saveAndTest'}
              onClick={() => handleSubmit(true)}
            >
              <Activity className="h-3.5 w-3.5" />
              保存并测活
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={saving && savingMode !== 'saveAndTest'}
              disabled={saving && savingMode === 'saveAndTest'}
              onClick={() => handleSubmit(false)}
            >
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={discardConfirmOpen}
        onOpenChange={setDiscardConfirmOpen}
        title="放弃未保存的修改？"
        description="当前站点配置有尚未保存的改动，关闭后将会丢失。"
        confirmText="放弃修改"
        cancelText="继续编辑"
        tone="danger"
        onConfirm={() => {
          setDiscardConfirmOpen(false)
          onClose()
        }}
      />
    </>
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
              <div className="mt-1 text-base font-semibold text-[var(--status-ok)] tabular-nums">
                {formatBytes(totals.upload)}
              </div>
            </div>
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">总下载</div>
              <div className="mt-1 text-base font-semibold text-[var(--status-info)] tabular-nums">
                {formatBytes(totals.download)}
              </div>
            </div>
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">总做种数</div>
              <div className="mt-1 text-base font-semibold text-[var(--fg-primary)] tabular-nums">
                {totals.seeding}
              </div>
            </div>
            <div className="mp-well p-3">
              <div className="text-[11px] text-[var(--fg-muted)]">保种体积</div>
              <div className="mt-1 text-base font-semibold text-[var(--fg-primary)] tabular-nums">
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
                  <div className="flex items-center gap-3 text-xs tabular-nums shrink-0">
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
  const exportId = useId()
  const [maskSecrets, setMaskSecrets] = useState(true)

  const jsonText = useMemo(() => {
    const payload = sites.map(s => {
      const base: Record<string, unknown> = {
        name: s.name,
        domain: s.domain,
        url: s.url,
        pri: s.pri ?? 1,
        rss: maskSecrets ? sanitizeRssUrlForExport(s.rss) : s.rss || '',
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
          {/* 开关 8：脱敏导出 */}
          <div className="mp-switch-card flex items-center justify-between gap-3 min-h-9 py-1.5">
            <label
              htmlFor={`${exportId}-mask-secrets`}
              className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
            >
              脱敏导出（已隐藏 Cookie / API Key / Token / RSS Passkey）
            </label>
            <Switch
              id={`${exportId}-mask-secrets`}
              checked={maskSecrets}
              onCheckedChange={setMaskSecrets}
            />
          </div>
          <Textarea
            rows={12}
            readOnly
            aria-label="站点配置导出 JSON"
            value={jsonText}
            className="font-mono text-xs mp-privacy"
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
  const importId = useId()
  const [importText, setImportText] = useState('')
  const [skipExisting, setSkipExisting] = useState(true)
  const [importing, setImporting] = useState(false)
  const fileRef = useRef<HTMLInputElement | null>(null)

  // 弹窗关闭时清空残留敏感 JSON 文本
  useEffect(() => {
    if (!open) {
      setImportText('')
    }
  }, [open])

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) {
      setImportText('')
    }
    onOpenChange(nextOpen)
  }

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
      handleOpenChange(false)
      onImported()
    } finally {
      setImporting(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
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
            {/* 开关 9：跳过已存在站点 */}
            <div className="flex items-center gap-2">
              <label
                htmlFor={`${importId}-skip-existing`}
                className="text-xs text-[var(--fg-secondary)] cursor-pointer select-none"
              >
                跳过已存在站点
              </label>
              <Switch
                id={`${importId}-skip-existing`}
                checked={skipExisting}
                onCheckedChange={setSkipExisting}
              />
            </div>
          </div>

          <Textarea
            rows={10}
            aria-label="粘贴站点配置 JSON"
            value={importText}
            onChange={e => setImportText(e.target.value)}
            placeholder='[{"name": "M-Team", "url": "https://kp.m-team.cc", "pri": 1}]'
            className="font-mono text-xs mp-privacy"
          />

          {parsed.error ? (
            <div role="alert" className="text-xs text-[var(--status-err)]">
              {parsed.error}
            </div>
          ) : parsed.items.length > 0 ? (
            <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)]">
              已识别 <span className="font-semibold text-[var(--fg-primary)]">{parsed.items.length}</span> 个站点：
              {parsed.items.slice(0, 6).map(i => i.name).join('、')}
              {parsed.items.length > 6 ? ' 等' : ''}
            </div>
          ) : null}
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => handleOpenChange(false)}>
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
