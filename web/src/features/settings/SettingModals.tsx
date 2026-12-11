import React, { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  ArrowRight,
  CheckCircle2,
  Cloud,
  Copy,
  Cpu,
  Database,
  Download,
  FileText,
  FlaskConical,
  Globe,
  Save,
  Send,
  Share2,
  Sliders,
  Tv,
  Upload,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  NumberInput,
  Select,
  Textarea,
  cn,
  formatBytes,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { Cloud115AccountInfo } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import { parsePathMappingLines, unwrapSettingValue } from './settingsHydrate'
import type { AdvancedSettingTabId } from './settingsCatalog'
import {
  SCRAPING_SECTIONS,
  type CustomFilterRule,
  type DownloaderConf,
  type L2QualityTier,
  type L3WeightRule,
  type MediaServerConf,
  type NotificationConf,
  type ScrapingPolicyValue,
  type StorageConf,
  type StructuredFilterProfile,
  type SubscribeCategoryRule,
} from './settingsTypes'
export { FilterRuleGroupModal, CustomRuleModal } from './FilterRuleModals'
import { SettingSwitchTile } from './SettingCards'
import { CategoryYamlEditor } from './CategoryYamlEditor'
import { FilterPkSimulator } from './FilterPkSimulator'
import { NeoLexSandbox } from './NeoLexSandbox'
import { Cloud115QrPanel } from './Cloud115QrPanel'

/**
 * 统一凭据输入框：
 * 明文展示真实凭据，统一接入全局隐私高斯模糊（`mp-privacy`）并提供一键复制，
 * 不再使用 `***` 星号掩码或黑点密码框。
 */
export function SecretInput({
  id,
  'aria-label': ariaLabel,
  value,
  onChange,
  placeholder = '留空或输入凭据',
  className,
}: {
  id?: string
  'aria-label'?: string
  value?: string
  onChange: (val: string) => void
  placeholder?: string
  className?: string
}) {
  const val = value || ''
  return (
    <div className="relative">
      <Input
        id={id}
        aria-label={ariaLabel}
        type="text"
        value={val}
        onChange={e => onChange(e.target.value)}
        placeholder={placeholder}
        className={cn('font-mono text-xs mp-privacy', val && 'pr-8', className)}
      />
      {val && (
        <button
          type="button"
          title="复制内容"
          aria-label="复制内容"
          onClick={() => {
            void navigator.clipboard?.writeText(val)
            toast.info('已复制到剪贴板')
          }}
          className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
        >
          <Copy className="h-3.5 w-3.5" />
        </button>
      )}
    </div>
  )
}

function formatPathMappingToText(mapping: unknown): string {
  if (typeof mapping === 'string') return mapping
  if (!Array.isArray(mapping)) return ''
  return mapping
    .map(item => (Array.isArray(item) && item.length >= 2 ? `${item[0]}:${item[1]}` : typeof item === 'string' ? item : ''))
    .filter(Boolean)
    .join('\n')
}

// ==================== 1. 下载器配置弹窗 ====================

export function DownloaderModal({
  open,
  initial,
  isNew,
  saving,
  onOpenChange,
  onSave,
}: {
  open: boolean
  initial: DownloaderConf | null
  isNew: boolean
  saving?: boolean
  onOpenChange: (open: boolean) => void
  onSave: (next: DownloaderConf) => void
}) {
  const [draft, setDraft] = useState<DownloaderConf | null>(null)
  const [mappingText, setMappingText] = useState('')
  const [baselineJson, setBaselineJson] = useState('')

  useEffect(() => {
    if (open && initial) {
      const cloned = structuredClone(initial)
      cloned.config = cloned.config || {}
      const initMapping = formatPathMappingToText(cloned.path_mapping ?? cloned.config?.path_mapping)
      setDraft(cloned)
      setMappingText(initMapping)
      setBaselineJson(JSON.stringify({ draft: cloned, mappingText: initMapping }))
    }
  }, [open, initial])

  const isDirty = Boolean(open && draft && baselineJson && JSON.stringify({ draft, mappingText }) !== baselineJson)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  if (!draft) return guardDialog

  const updateCfg = (key: string, val: any) =>
    setDraft(prev => (prev ? { ...prev, config: { ...(prev.config || {}), [key]: val } } : prev))

  const handleSubmit = () => {
    if (!draft.name.trim()) {
      toast.error('请填写下载器名称')
      return
    }
    const parsedMapping = parsePathMappingLines(mappingText)
    onSave({
      ...draft,
      name: draft.name.trim(),
      bt_save_path: (draft.bt_save_path || '').trim(),
      path_mapping: parsedMapping,
      config: {
        ...draft.config,
        host: (draft.config?.host || '').trim(),
        apikey: (draft.config?.apikey || '').trim(),
      },
    })
  }

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>{isNew ? '添加下载器' : `编辑下载器 · ${initial?.name}`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <Label>下载器类型</Label>
              <Select
                value={String(draft.type || 'qbittorrent')}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, type: v } : prev))}
                options={[
                  { value: 'qbittorrent', label: 'qBittorrent' },
                  { value: 'transmission', label: 'Transmission' },
                  { value: 'rtorrent', label: 'rTorrent' },
                ]}
              />
            </div>
            <div>
              <Label htmlFor="dl-modal-name">实例名称</Label>
              <Input
                id="dl-modal-name"
                value={draft.name}
                onChange={e => setDraft(prev => (prev ? { ...prev, name: e.target.value } : prev))}
                placeholder="如：qB-Main"
              />
            </div>
            <div className="sm:col-span-2">
              <Label htmlFor="dl-modal-host">访问地址</Label>
              <Input
                id="dl-modal-host"
                value={draft.config?.host || ''}
                onChange={e => updateCfg('host', e.target.value)}
                placeholder="http://192.168.1.10:8080"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label htmlFor="dl-modal-user">用户名</Label>
              <Input id="dl-modal-user" value={draft.config?.username || ''} onChange={e => updateCfg('username', e.target.value)} placeholder="admin" />
            </div>
            <div>
              <Label htmlFor="dl-modal-pass">密码</Label>
              <SecretInput id="dl-modal-pass" value={draft.config?.password || ''} onChange={v => updateCfg('password', v)} />
            </div>
            {String(draft.type || 'qbittorrent') === 'qbittorrent' && (
              <div className="sm:col-span-2">
                <Label htmlFor="dl-modal-apikey">API Key（qBittorrent 5.x 原生令牌，填写后优先于账密）</Label>
                <SecretInput
                  id="dl-modal-apikey"
                  value={draft.config?.apikey || ''}
                  onChange={v => updateCfg('apikey', v)}
                  placeholder="留空则使用上方用户名与密码"
                />
              </div>
            )}
            <div className="sm:col-span-2">
              <Label htmlFor="dl-modal-mapping">路径映射（容器路径:本地路径，每行一条）</Label>
              <Textarea
                id="dl-modal-mapping"
                rows={3}
                value={mappingText}
                onChange={e => setMappingText(e.target.value)}
                placeholder="/downloads:/media/downloads"
                className="font-mono text-xs"
              />
            </div>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <SettingSwitchTile
              label="启用下载器"
              checked={draft.enabled !== false}
              onCheckedChange={v => setDraft(prev => (prev ? { ...prev, enabled: v } : prev))}
            />
            <SettingSwitchTile
              label="设为默认下载器"
              checked={Boolean(draft.default)}
              onCheckedChange={v => setDraft(prev => (prev ? { ...prev, default: v } : prev))}
            />
            <SettingSwitchTile
              label="设为公开 BT 默认下载器"
              checked={Boolean(draft.bt_default)}
              onCheckedChange={v => setDraft(prev => (prev ? { ...prev, bt_default: v } : prev))}
            />
            <SettingSwitchTile
              label="自动分类管理"
              checked={draft.config?.category !== false}
              onCheckedChange={v => updateCfg('category', v)}
            />
            <SettingSwitchTile
              label="顺序下载 / 首尾优先"
              checked={Boolean(draft.config?.sequential)}
              onCheckedChange={v => updateCfg('sequential', v)}
            />
          </div>

          {Boolean(draft.bt_default) && (
            <div>
              <Label htmlFor="dl-modal-bt-path">BT 默认保存路径（可选）</Label>
              <Input
                id="dl-modal-bt-path"
                value={draft.bt_save_path || ''}
                onChange={e => setDraft(prev => (prev ? { ...prev, bt_save_path: e.target.value } : prev))}
                placeholder="/media/Raw/AnimeBT"
                className="font-mono text-xs"
              />
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
            取消
          </Button>
          <Button variant="primary" size="sm" loading={saving} onClick={handleSubmit}>
            <Save className="h-3.5 w-3.5" /> 保存下载器
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

// ==================== 2. 媒体服务器配置弹窗 ====================

export type MediaServerSyncDeleteMode = 'confirm' | 'auto_strm' | 'auto_both'

export interface MediaServerSaveExtra {
  syncDelete?: {
    enabled: boolean
    mode: MediaServerSyncDeleteMode
  }
  plexLocalRefresh?: boolean
}

interface SyncDeleteConfigSnapshot {
  enabled?: boolean
  mode?: string
}

const SYNC_DELETE_MODE_OPTIONS: Array<{
  value: MediaServerSyncDeleteMode
  title: string
  desc: string
  danger?: boolean
}> = [
  { value: 'confirm', title: 'Telegram 二次确认', desc: '进入待确认列表并推送 TG 审批' },
  { value: 'auto_strm', title: '仅删本地 STRM', desc: '自动删本地 .strm，保留云端源文件' },
  { value: 'auto_both', title: '自动同步删 STRM 与云端', desc: '同时删除本地 .strm 与 115 云端源文件', danger: true },
]

function normalizeSyncDeleteMode(raw?: string): MediaServerSyncDeleteMode {
  if (raw === 'auto_both' || raw === 'auto_strm' || raw === 'confirm') return raw
  return 'confirm'
}

export function MediaServerModal({
  open,
  initial,
  isNew,
  saving,
  plexLocalRefresh = true,
  onOpenChange,
  onSave,
  onNavigateSyncDelete,
}: {
  open: boolean
  initial: MediaServerConf | null
  isNew: boolean
  saving?: boolean
  plexLocalRefresh?: boolean
  onOpenChange: (open: boolean) => void
  onSave: (next: MediaServerConf, extra?: MediaServerSaveExtra) => void
  onNavigateSyncDelete?: () => void
}) {
  const [draft, setDraft] = useState<MediaServerConf | null>(null)
  const [baselineJson, setBaselineJson] = useState('')
  const [syncDeleteEnabled, setSyncDeleteEnabled] = useState(true)
  const [syncDeleteMode, setSyncDeleteMode] = useState<MediaServerSyncDeleteMode>('confirm')
  const [syncDeleteHydrated, setSyncDeleteHydrated] = useState(false)
  const [syncDeleteDirty, setSyncDeleteDirty] = useState(false)
  const [plexPartialRefresh, setPlexPartialRefresh] = useState(true)
  const [plexRefreshDirty, setPlexRefreshDirty] = useState(false)

  const typeKey = String(draft?.type || initial?.type || 'emby').toLowerCase()

  const syncDeleteQ = useQuery({
    queryKey: ['cloud', 'sync-delete', 'config'],
    queryFn: async () => {
      const res = await api.get<{ data?: SyncDeleteConfigSnapshot }>('cloud/sync-delete/config').catch(() => null)
      return res?.data || null
    },
    enabled: open && typeKey === 'emby',
    staleTime: 10_000,
  })

  useEffect(() => {
    if (open && initial) {
      const cloned = structuredClone(initial)
      cloned.config = cloned.config || {}
      setDraft(cloned)
      setBaselineJson(JSON.stringify(cloned))
      setSyncDeleteHydrated(false)
      setSyncDeleteDirty(false)
      setPlexRefreshDirty(false)
      setPlexPartialRefresh(
        typeof cloned.config.partial_refresh === 'boolean' ? cloned.config.partial_refresh : plexLocalRefresh !== false,
      )
    }
  }, [open, initial, plexLocalRefresh])

  useEffect(() => {
    if (!open || typeKey !== 'emby' || syncDeleteHydrated || syncDeleteDirty || !syncDeleteQ.data) return
    if (typeof syncDeleteQ.data.enabled === 'boolean') {
      setSyncDeleteEnabled(syncDeleteQ.data.enabled)
    }
    setSyncDeleteMode(normalizeSyncDeleteMode(syncDeleteQ.data.mode))
    setSyncDeleteHydrated(true)
  }, [open, typeKey, syncDeleteHydrated, syncDeleteDirty, syncDeleteQ.data])

  const isDirty = Boolean(
    open && draft && ((baselineJson && JSON.stringify(draft) !== baselineJson) || syncDeleteDirty || plexRefreshDirty),
  )
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  if (!draft) return guardDialog

  const updateCfg = (key: string, val: any) =>
    setDraft(prev => (prev ? { ...prev, config: { ...(prev.config || {}), [key]: val } } : prev))

  const handleSubmit = () => {
    if (!draft.name.trim()) {
      toast.error('请填写媒体服务器名称')
      return
    }
    const nextConfig: Record<string, any> = {
      ...draft.config,
      host: (draft.config?.host || '').trim(),
      play_host: (draft.config?.play_host || '').trim(),
    }
    const extra: MediaServerSaveExtra = {}
    if (typeKey === 'emby' && syncDeleteDirty) {
      extra.syncDelete = {
        enabled: syncDeleteEnabled,
        mode: syncDeleteMode,
      }
    }
    if (typeKey === 'plex') {
      nextConfig.partial_refresh = plexPartialRefresh
      if (plexRefreshDirty || isNew) {
        extra.plexLocalRefresh = plexPartialRefresh
      }
    }
    onSave(
      {
        ...draft,
        name: draft.name.trim(),
        config: nextConfig,
      },
      extra,
    )
  }

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>{isNew ? '添加媒体服务器' : `编辑媒体服务器 · ${initial?.name}`}</DialogTitle>
          <DialogDescription>Plex 仅支持入库目录局部刷新，不支持 302 播放加速。</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <Label>服务器类型</Label>
              <Select
                value={typeKey}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, type: v } : prev))}
                options={[
                  { value: 'emby', label: 'Emby' },
                  { value: 'jellyfin', label: 'Jellyfin' },
                  { value: 'plex', label: 'Plex（仅局部刷新）' },
                ]}
              />
            </div>
            <div>
              <Label htmlFor="ms-modal-name">实例名称</Label>
              <Input
                id="ms-modal-name"
                value={draft.name}
                onChange={e => setDraft(prev => (prev ? { ...prev, name: e.target.value } : prev))}
                placeholder="如：Emby 主库"
              />
            </div>
            <div className="sm:col-span-2">
              <Label htmlFor="ms-modal-host">服务器内网地址</Label>
              <Input
                id="ms-modal-host"
                value={draft.config?.host || ''}
                onChange={e => updateCfg('host', e.target.value)}
                placeholder="http://192.168.1.10:8096"
                className="font-mono text-xs"
              />
            </div>
            <div className="sm:col-span-2">
              <Label htmlFor="ms-modal-play-host">外网播放跳转地址（可选）</Label>
              <Input
                id="ms-modal-play-host"
                value={draft.config?.play_host || ''}
                onChange={e => updateCfg('play_host', e.target.value)}
                placeholder="https://emby.example.com"
                className="font-mono text-xs"
              />
            </div>
            <div>
              <Label htmlFor="ms-modal-key">{typeKey === 'plex' ? 'Plex Token' : 'API Key'}</Label>
              <SecretInput
                id="ms-modal-key"
                value={typeKey === 'plex' ? draft.config?.token || draft.config?.apikey || '' : draft.config?.apikey || ''}
                onChange={v => updateCfg(typeKey === 'plex' ? 'token' : 'apikey', v)}
              />
            </div>
            <div>
              <Label htmlFor="ms-modal-user">管理员用户名（可选）</Label>
              <Input id="ms-modal-user" value={draft.config?.username || ''} onChange={e => updateCfg('username', e.target.value)} placeholder="admin" />
            </div>
          </div>

          <SettingSwitchTile
            label="启用该媒体服务器"
            checked={draft.enabled !== false}
            onCheckedChange={v => setDraft(prev => (prev ? { ...prev, enabled: v } : prev))}
          />

          {typeKey === 'emby' && (
            <div className="mp-well p-3.5 space-y-3">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <span className="text-[12.5px] font-semibold text-[var(--fg-primary)]">Emby 同步删除联动</span>
                {onNavigateSyncDelete ? (
                  <button
                    type="button"
                    onClick={onNavigateSyncDelete}
                    className="inline-flex items-center gap-1 text-[11px] font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
                  >
                    <span>前往 STRM → 同步删除</span>
                    <ArrowRight className="h-3 w-3" />
                  </button>
                ) : (
                  <span className="text-[11px] text-[var(--fg-muted)]">与「STRM → 同步删除」共用配置</span>
                )}
              </div>

              <SettingSwitchTile
                label="启用 Emby 同步删除"
                description="Emby 删除影片时联动清理 STRM 与云端文件"
                checked={syncDeleteEnabled}
                onCheckedChange={v => {
                  setSyncDeleteEnabled(v)
                  setSyncDeleteDirty(true)
                }}
              />

              <div className={cn('space-y-1.5 transition-opacity', !syncDeleteEnabled && 'opacity-50 pointer-events-none')}>
                <Label className="mb-0">删片处理策略</Label>
                <div className="grid grid-cols-1 gap-1.5">
                  {SYNC_DELETE_MODE_OPTIONS.map(opt => {
                    const active = syncDeleteMode === opt.value
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        disabled={!syncDeleteEnabled}
                        onClick={() => {
                          setSyncDeleteMode(opt.value)
                          setSyncDeleteDirty(true)
                        }}
                        className={cn(
                          'rounded-lg px-3 py-2 text-left transition-colors cursor-pointer border',
                          active
                            ? opt.danger
                              ? 'bg-[var(--status-err-soft)] border-[color-mix(in_srgb,var(--status-err)_40%,transparent)]'
                              : 'bg-[var(--accent-soft)] border-[color-mix(in_srgb,var(--accent-primary)_40%,transparent)]'
                            : 'bg-[var(--bg-surface)]/70 border-transparent hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span
                            className={cn(
                              'text-xs font-semibold',
                              active
                                ? opt.danger
                                  ? 'text-[var(--status-err)]'
                                  : 'text-[var(--accent-text)]'
                                : 'text-[var(--fg-primary)]',
                            )}
                          >
                            {opt.title}
                          </span>
                          {opt.danger && <Badge tone={active ? 'err' : 'neutral'}>高危</Badge>}
                        </div>
                        <div className="mt-0.5 text-[11px] text-[var(--fg-muted)]">{opt.desc}</div>
                      </button>
                    )
                  })}
                </div>
              </div>

              <p className="text-[11px] text-[var(--fg-muted)] leading-4">
                实时同步单一配置源（SyncDeleteConfig）；Scripter-X 一键安装与待确认队列可在「STRM → 同步删除」管理。
              </p>
            </div>
          )}

          {typeKey === 'plex' && (
            <div className="mp-well p-3 space-y-1.5">
              <SettingSwitchTile
                label="Plex 精准局部刷新"
                description="入库后按最长前缀匹配精准刷新目录，避免全库扫描"
                checked={plexPartialRefresh}
                onCheckedChange={v => {
                  setPlexPartialRefresh(v)
                  setPlexRefreshDirty(true)
                  updateCfg('partial_refresh', v)
                }}
              />
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
            取消
          </Button>
          <Button variant="primary" size="sm" loading={saving} onClick={handleSubmit}>
            <Save className="h-3.5 w-3.5" /> 保存媒体服务器
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

// ==================== 3. 存储实例配置弹窗（含 115 PKCE/Cookie 双扫码） ====================

export function StorageModal({
  open,
  initial,
  isNew,
  saving,
  onOpenChange,
  onSave,
  onCloudAuthorized,
}: {
  open: boolean
  initial: StorageConf | null
  isNew: boolean
  saving?: boolean
  onOpenChange: (open: boolean) => void
  onSave: (next: StorageConf) => void
  onCloudAuthorized?: () => void
}) {
  const [draft, setDraft] = useState<StorageConf | null>(null)
  const [baselineJson, setBaselineJson] = useState('')
  const [cloudAuthedHint, setCloudAuthedHint] = useState<string | null>(null)

  const typeKey = String(draft?.type || initial?.type || 'local').toLowerCase()

  const u115InfoQ = useQuery({
    queryKey: ['storage', 'usage', 'u115'],
    queryFn: () => api.get<Cloud115AccountInfo>('storage/usage/u115').catch(() => null),
    enabled: open && typeKey === 'u115',
    staleTime: 15_000,
  })

  useEffect(() => {
    if (open && initial) {
      const cloned = structuredClone(initial)
      cloned.config = cloned.config || {}
      // 兼容旧前端误写的复数 cookies 键，统一归入 cookie
      if (!cloned.config.cookie && cloned.config.cookies) {
        cloned.config.cookie = cloned.config.cookies
      }
      setDraft(cloned)
      setBaselineJson(JSON.stringify(cloned))
      setCloudAuthedHint(null)
    }
  }, [open, initial])

  const isDirty = Boolean(open && draft && baselineJson && JSON.stringify(draft) !== baselineJson)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  if (!draft) return guardDialog

  const updateCfg = (key: string, val: any) =>
    setDraft(prev => (prev ? { ...prev, config: { ...(prev.config || {}), [key]: val } } : prev))

  const handleSubmit = () => {
    if (!draft.name.trim()) {
      toast.error('请填写存储名称')
      return
    }
    const nextConfig = { ...(draft.config || {}) }
    if (String(draft.type || '').toLowerCase() === 'u115') {
      delete nextConfig.cookies
    }
    onSave({
      ...draft,
      name: draft.name.trim(),
      config: nextConfig,
    })
  }

  const u115Info = u115InfoQ.data
  const u115Total = u115Info?.total || 0
  const u115Used =
    u115Info?.used !== undefined
      ? u115Info.used
      : u115Total > 0 && u115Info?.available !== undefined
        ? Math.max(0, u115Total - u115Info.available)
        : 0
  const u115Pct = u115Total > 0 ? Math.min(100, Math.round((u115Used / u115Total) * 1000) / 10) : 0
  const u115ExpireDate =
    u115Info?.vip_expire && u115Info.vip_expire > 0
      ? new Date(u115Info.vip_expire * 1000).toLocaleDateString('zh-CN')
      : ''

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>{isNew ? '添加存储实例' : `编辑存储 · ${initial?.name}`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <Label>存储类型</Label>
              <Select
                value={typeKey}
                disabled={!isNew && typeKey === 'local'}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, type: v } : prev))}
                options={[
                  { value: 'local', label: '本地存储' },
                  { value: 'u115', label: '115 网盘' },
                  { value: 'alipan', label: '阿里云盘' },
                  { value: 'openlist', label: 'OpenList' },
                  { value: 'alist', label: 'Alist / WebDAV' },
                  { value: 'rclone', label: 'Rclone' },
                  { value: 'smb', label: 'SMB / NAS' },
                ]}
              />
            </div>
            <div>
              <Label htmlFor="storage-modal-name">显示名称</Label>
              <Input
                id="storage-modal-name"
                value={draft.name}
                onChange={e => setDraft(prev => (prev ? { ...prev, name: e.target.value } : prev))}
                placeholder="如：115 影音主盘"
              />
            </div>

            {typeKey === 'local' && (
              <div className="sm:col-span-2">
                <Label htmlFor="storage-modal-local-path">默认根路径</Label>
                <Input
                  id="storage-modal-local-path"
                  value={draft.config?.path || ''}
                  onChange={e => updateCfg('path', e.target.value)}
                  placeholder="/media"
                  className="font-mono text-xs"
                />
              </div>
            )}

            {typeKey === 'u115' && (
              <div className="sm:col-span-2 space-y-3">
                {u115Info?.configured && (
                  <div className="mp-well p-3 space-y-2">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-2.5 min-w-0">
                        {u115Info.avatar ? (
                          <img
                            src={u115Info.avatar}
                            alt={u115Info.user_name || '115 账号'}
                            referrerPolicy="no-referrer"
                            className="h-9 w-9 rounded-full object-cover border border-[var(--border-subtle)] shrink-0"
                          />
                        ) : (
                          <div className="h-9 w-9 rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] flex items-center justify-center shrink-0">
                            <Cloud className="h-4 w-4" />
                          </div>
                        )}
                        <div className="min-w-0">
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">
                              {u115Info.user_name || '115 账号已连接'}
                            </span>
                            {u115Info.vip_level && <Badge tone="info">{u115Info.vip_level}</Badge>}
                            <Badge tone="ok">
                              {u115Info.has_openapi && u115Info.has_cookie
                                ? 'OpenAPI + Cookie'
                                : u115Info.has_openapi
                                  ? 'OpenAPI 已连接'
                                  : 'Cookie 已连接'}
                            </Badge>
                          </div>
                          <div className="text-[11px] text-[var(--fg-muted)] font-mono mt-0.5 flex items-center gap-2 flex-wrap">
                            {u115Info.user_id && <span>UID: {u115Info.user_id}</span>}
                            {u115ExpireDate && <span>VIP 到期：{u115ExpireDate}</span>}
                          </div>
                        </div>
                      </div>
                      {u115Total > 0 && (
                        <div className="text-right text-[11px] font-mono tabular-nums text-[var(--fg-secondary)]">
                          <div>
                            已用 {u115Info.used_format || formatBytes(u115Used)} /{' '}
                            {u115Info.total_format || formatBytes(u115Total)}
                          </div>
                          <div className="text-[var(--fg-muted)]">
                            剩余 {u115Info.remain_format || formatBytes(u115Info.available || 0)}（{u115Pct}%）
                          </div>
                        </div>
                      )}
                    </div>
                    {u115Total > 0 && (
                      <div className="h-1.5 rounded-full bg-[var(--tile-hover-bg)] overflow-hidden">
                        <div
                          className="h-full bg-[var(--accent-primary)] rounded-full transition-all duration-300"
                          style={{ width: `${u115Pct}%` }}
                        />
                      </div>
                    )}
                  </div>
                )}

                <Cloud115QrPanel
                  defaultMode="oauth"
                  compact
                  onAuthorized={({ mode: authedMode, app }) => {
                    if (authedMode === 'cookie') {
                      if (app) updateCfg('cookie_app', app)
                      setCloudAuthedHint(`115 多端 Cookie (${app || 'web'}) 已授权并自动落库，点击下方「保存存储」即可完成。`)
                    } else {
                      setCloudAuthedHint(
                        authedMode === 'oauth'
                          ? '115 Open 官方令牌已授权并自动落库，点击下方「保存存储」即可完成。'
                          : '115 自建应用（PKCE）令牌已授权并自动落库，点击下方「保存存储」即可完成。',
                      )
                    }
                    void api
                      .get('system/setting/Storages', { reveal: '1' })
                      .then(res => {
                        const list = unwrapSettingValue(res)
                        if (!Array.isArray(list)) return
                        const matched =
                          list.find(
                            (it: any) =>
                              String(it?.type || '').toLowerCase() === 'u115' &&
                              (!draft.name || it?.name === draft.name),
                          ) || list.find((it: any) => String(it?.type || '').toLowerCase() === 'u115')
                        const latestCfg = matched?.config
                        if (latestCfg && typeof latestCfg === 'object') {
                          if (latestCfg.cookie) updateCfg('cookie', String(latestCfg.cookie))
                          if (latestCfg.access_token) updateCfg('access_token', String(latestCfg.access_token))
                        }
                      })
                      .catch(() => undefined)
                    void u115InfoQ.refetch()
                    onCloudAuthorized?.()
                  }}
                />
                {cloudAuthedHint && (
                  <div className="flex items-center gap-2 rounded-lg border border-[color-mix(in_srgb,var(--status-ok)_35%,transparent)] bg-[color-mix(in_srgb,var(--status-ok)_10%,transparent)] px-3 py-2 text-xs text-[var(--status-ok)]">
                    <CheckCircle2 className="h-4 w-4 shrink-0" />
                    <span>{cloudAuthedHint}</span>
                  </div>
                )}
                <div>
                  <Label htmlFor="storage-modal-u115-cookie">
                    {isNew ? '手动填写 Cookie（可选，扫码后无需填写）' : 'Cookie（可选，未改动自动保留原值）'}
                  </Label>
                  <SecretInput
                    id="storage-modal-u115-cookie"
                    value={draft.config?.cookie || ''}
                    onChange={v => updateCfg('cookie', v)}
                    placeholder="UID=...; CID=...; SEID=..."
                  />
                </div>
                <div>
                  <Label htmlFor="storage-modal-u115-token">
                    {isNew
                      ? '开放平台访问令牌（OpenAPI Access Token，扫码授权后自动获取）'
                      : '开放平台访问令牌（OpenAPI Access Token，留空保留原值）'}
                  </Label>
                  <SecretInput
                    id="storage-modal-u115-token"
                    value={draft.config?.access_token || ''}
                    onChange={v => updateCfg('access_token', v)}
                    placeholder="留空或通过上方 115 扫码授权自动获取"
                  />
                </div>
              </div>
            )}

            {['openlist', 'alist', 'smb'].includes(typeKey) && (
              <>
                <div className="sm:col-span-2">
                  <Label htmlFor="storage-modal-host">服务地址 / 主机</Label>
                  <Input
                    id="storage-modal-host"
                    value={draft.config?.host || ''}
                    onChange={e => updateCfg('host', e.target.value)}
                    placeholder={typeKey === 'smb' ? '192.168.1.10' : 'http://192.168.1.10:5244'}
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label htmlFor="storage-modal-user">用户名</Label>
                  <Input id="storage-modal-user" value={draft.config?.username || ''} onChange={e => updateCfg('username', e.target.value)} />
                </div>
                <div>
                  <Label htmlFor="storage-modal-pass">密码 / Token</Label>
                  <SecretInput id="storage-modal-pass" value={draft.config?.password || ''} onChange={v => updateCfg('password', v)} />
                </div>
              </>
            )}

            {typeKey === 'rclone' && (
              <div className="sm:col-span-2">
                <Label htmlFor="storage-modal-remote">Remote 名称与根路径</Label>
                <Input
                  id="storage-modal-remote"
                  value={draft.config?.remote || ''}
                  onChange={e => updateCfg('remote', e.target.value)}
                  placeholder="gdrive:/media"
                  className="font-mono text-xs"
                />
              </div>
            )}

            {typeKey === 'alipan' && (
              <div className="sm:col-span-2">
                <Label htmlFor="storage-modal-alipan-token">Refresh Token</Label>
                <SecretInput id="storage-modal-alipan-token" value={draft.config?.refresh_token || ''} onChange={v => updateCfg('refresh_token', v)} />
              </div>
            )}
          </div>
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
            取消
          </Button>
          <Button variant="primary" size="sm" loading={saving} onClick={handleSubmit}>
            <Save className="h-3.5 w-3.5" /> 保存存储
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

// ==================== 4. 通知渠道配置弹窗 ====================

export function NotificationChannelModal({
  open,
  initial,
  isNew,
  saving,
  onOpenChange,
  onSave,
  onTest,
}: {
  open: boolean
  initial: NotificationConf | null
  isNew: boolean
  saving?: boolean
  onOpenChange: (open: boolean) => void
  onSave: (next: NotificationConf) => void
  onTest: (channel: NotificationConf) => Promise<void>
}) {
  const [draft, setDraft] = useState<NotificationConf | null>(null)
  const [baselineJson, setBaselineJson] = useState('')
  const [testing, setTesting] = useState(false)

  useEffect(() => {
    if (open && initial) {
      const cloned = structuredClone(initial)
      cloned.config = cloned.config || {}
      if (String(cloned.type || 'telegram').toLowerCase() === 'telegram') {
        const resolvedApiUrl =
          cloned.config.TELEGRAM_API_URL ?? cloned.config.API_URL ?? cloned.config.api_url ?? ''
        cloned.config.TELEGRAM_API_URL = typeof resolvedApiUrl === 'string' ? resolvedApiUrl : String(resolvedApiUrl || '')
        cloned.config.TELEGRAM_RICH_MESSAGE = cloned.config.TELEGRAM_RICH_MESSAGE !== false
        delete cloned.config.api_url
        delete cloned.config.api_base_url
        delete cloned.config.API_URL
      }
      setDraft(cloned)
      setBaselineJson(JSON.stringify(cloned))
    }
  }, [open, initial])

  const isDirty = Boolean(open && draft && baselineJson && JSON.stringify(draft) !== baselineJson)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  if (!draft) return guardDialog

  const updateCfg = (key: string, val: any) =>
    setDraft(prev => (prev ? { ...prev, config: { ...(prev.config || {}), [key]: val } } : prev))

  const typeKey = String(draft.type || 'telegram').toLowerCase()

  const buildSanitizedChannel = (src: NotificationConf): NotificationConf => {
    const nextConfig = { ...(src.config || {}) }
    if (String(src.type || 'telegram').toLowerCase() === 'telegram') {
      const apiUrl = String(nextConfig.TELEGRAM_API_URL ?? nextConfig.API_URL ?? nextConfig.api_url ?? '').trim()
      nextConfig.TELEGRAM_API_URL = apiUrl
      nextConfig.TELEGRAM_RICH_MESSAGE = nextConfig.TELEGRAM_RICH_MESSAGE !== false
      delete nextConfig.api_url
      delete nextConfig.api_base_url
      delete nextConfig.API_URL
    }
    return {
      ...src,
      name: src.name.trim(),
      config: nextConfig,
    }
  }

  const handleSubmit = () => {
    if (!draft.name.trim()) {
      toast.error('请填写渠道名称')
      return
    }
    onSave(buildSanitizedChannel(draft))
  }

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>{isNew ? '添加通知渠道' : `编辑通知渠道 · ${initial?.name}`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <Label>渠道类型</Label>
              <Select
                value={typeKey}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, type: v } : prev))}
                options={[
                  { value: 'telegram', label: 'Telegram' },
                  { value: 'wechat', label: '企业微信' },
                  { value: 'webhook', label: 'Webhook' },
                  { value: 'apppush', label: 'App 推送' },
                ]}
              />
            </div>
            <div>
              <Label htmlFor="notif-modal-name">渠道名称</Label>
              <Input
                id="notif-modal-name"
                value={draft.name}
                onChange={e => setDraft(prev => (prev ? { ...prev, name: e.target.value } : prev))}
                placeholder="如：主 Telegram 机器人"
              />
            </div>

            {typeKey === 'telegram' && (
              <>
                <div className="sm:col-span-2">
                  <Label htmlFor="notif-modal-tg-token">Bot Token</Label>
                  <SecretInput
                    id="notif-modal-tg-token"
                    value={draft.config?.TELEGRAM_TOKEN || ''}
                    onChange={v => updateCfg('TELEGRAM_TOKEN', v)}
                    placeholder="123456:ABC-DEF..."
                  />
                </div>
                <div>
                  <Label htmlFor="notif-modal-tg-chatid">Chat ID</Label>
                  <Input
                    id="notif-modal-tg-chatid"
                    value={draft.config?.TELEGRAM_CHAT_ID || ''}
                    onChange={e => updateCfg('TELEGRAM_CHAT_ID', e.target.value)}
                    placeholder="10086"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label htmlFor="notif-modal-tg-admins">管理员用户 ID（逗号分隔）</Label>
                  <Input
                    id="notif-modal-tg-admins"
                    value={draft.config?.TELEGRAM_ADMINS || ''}
                    onChange={e => updateCfg('TELEGRAM_ADMINS', e.target.value)}
                    placeholder="可选"
                    className="font-mono text-xs"
                  />
                </div>
                <div className="sm:col-span-2">
                  <Label htmlFor="notif-modal-tg-apiurl">API 地址（可选）</Label>
                  <Input
                    id="notif-modal-tg-apiurl"
                    value={draft.config?.TELEGRAM_API_URL ?? draft.config?.API_URL ?? draft.config?.api_url ?? ''}
                    onChange={e => updateCfg('TELEGRAM_API_URL', e.target.value)}
                    placeholder="https://api.telegram.org（留空使用官方地址）"
                    className="font-mono text-xs"
                  />
                </div>
                <div className="sm:col-span-2">
                  <SettingSwitchTile
                    label="启用 Rich HTML 富文本卡片"
                    checked={draft.config?.TELEGRAM_RICH_MESSAGE !== false}
                    onCheckedChange={v => updateCfg('TELEGRAM_RICH_MESSAGE', v)}
                  />
                </div>
              </>
            )}

            {typeKey === 'wechat' && (
              <>
                <div>
                  <Label>企业 ID (CorpID)</Label>
                  <Input value={draft.config?.WECHAT_CORPID || ''} onChange={e => updateCfg('WECHAT_CORPID', e.target.value)} className="font-mono text-xs" />
                </div>
                <div>
                  <Label>应用 AgentID</Label>
                  <Input value={draft.config?.WECHAT_APP_ID || ''} onChange={e => updateCfg('WECHAT_APP_ID', e.target.value)} className="font-mono text-xs" />
                </div>
                <div className="sm:col-span-2">
                  <Label>应用 Secret</Label>
                  <SecretInput value={draft.config?.WECHAT_APP_SECRET || ''} onChange={v => updateCfg('WECHAT_APP_SECRET', v)} />
                </div>
                <div className="sm:col-span-2">
                  <Label>反代地址（可选）</Label>
                  <Input value={draft.config?.WECHAT_PROXY || ''} onChange={e => updateCfg('WECHAT_PROXY', e.target.value)} placeholder="https://qyapi.weixin.qq.com" className="font-mono text-xs" />
                </div>
              </>
            )}

            {typeKey === 'webhook' && (
              <>
                <div className="sm:col-span-2">
                  <Label>Webhook URL</Label>
                  <Input
                    value={draft.config?.WEBHOOK_URL || ''}
                    onChange={e => updateCfg('WEBHOOK_URL', e.target.value)}
                    placeholder="https://hooks.example.com/notify"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>请求方法</Label>
                  <Select
                    value={draft.config?.WEBHOOK_METHOD || 'POST'}
                    onValueChange={v => updateCfg('WEBHOOK_METHOD', v)}
                    options={[
                      { value: 'POST', label: 'POST (JSON)' },
                      { value: 'GET', label: 'GET' },
                    ]}
                  />
                </div>
                <div>
                  <Label>自定义 Header（可选）</Label>
                  <Input
                    value={draft.config?.WEBHOOK_HEADERS || ''}
                    onChange={e => updateCfg('WEBHOOK_HEADERS', e.target.value)}
                    placeholder="Authorization: Bearer ..."
                    className="font-mono text-xs"
                  />
                </div>
              </>
            )}

            {typeKey === 'apppush' && (
              <>
                <div className="sm:col-span-2">
                  <Label>中继推送地址</Label>
                  <Input value={draft.config?.PUSH_RELAY_URL || ''} onChange={e => updateCfg('PUSH_RELAY_URL', e.target.value)} className="font-mono text-xs" />
                </div>
                <div className="sm:col-span-2">
                  <Label>推送密钥</Label>
                  <SecretInput value={draft.config?.PUSH_RELAY_KEY || ''} onChange={v => updateCfg('PUSH_RELAY_KEY', v)} />
                </div>
              </>
            )}
          </div>

          <SettingSwitchTile
            label="启用该通知渠道"
            checked={draft.enabled !== false}
            onCheckedChange={v => setDraft(prev => (prev ? { ...prev, enabled: v } : prev))}
          />
        </DialogBody>
        <DialogFooter className="justify-between">
          <Button
            variant="secondary"
            size="sm"
            loading={testing}
            onClick={async () => {
              setTesting(true)
              try {
                await onTest(buildSanitizedChannel(draft))
              } finally {
                setTesting(false)
              }
            }}
          >
            <Send className="h-3.5 w-3.5" /> 发送测试
          </Button>
          <div className="flex items-center gap-2">
            <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
              取消
            </Button>
            <Button variant="primary" size="sm" loading={saving} onClick={handleSubmit}>
              <Save className="h-3.5 w-3.5" /> 保存渠道
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

// FilterRuleGroupModal 与 CustomRuleModal 已独立迁至 FilterRuleModals.tsx 并由上方统一重导出

// ==================== 7. 订阅分类自动填充规则弹窗 ====================

export function SubscribeCategoryRuleModal({
  open,
  initial,
  ruleGroupNames,
  onOpenChange,
  onSave,
}: {
  open: boolean
  initial: SubscribeCategoryRule | null
  ruleGroupNames: string[]
  onOpenChange: (open: boolean) => void
  onSave: (next: SubscribeCategoryRule) => void
}) {
  const [draft, setDraft] = useState<SubscribeCategoryRule | null>(null)
  const [baselineJson, setBaselineJson] = useState('')

  useEffect(() => {
    if (open && initial) {
      const cloned = structuredClone(initial)
      setDraft(cloned)
      setBaselineJson(JSON.stringify(cloned))
    }
  }, [open, initial])

  const isDirty = Boolean(open && draft && baselineJson && JSON.stringify(draft) !== baselineJson)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  if (!draft) return guardDialog

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>分类自动填充规则</DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-3.5">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <Label>规则标题</Label>
              <Input value={draft.name} onChange={e => setDraft(prev => (prev ? { ...prev, name: e.target.value } : prev))} placeholder="如：日番自动追更" />
            </div>
            <div>
              <Label>媒体类型</Label>
              <Select
                value={draft.media_type}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, media_type: v as '' | '电影' | '电视剧' } : prev))}
                options={[
                  { value: '', label: '全部' },
                  { value: '电影', label: '电影' },
                  { value: '电视剧', label: '电视剧' },
                ]}
              />
            </div>
            <div>
              <Label>匹配二级分类</Label>
              <Input value={draft.category} onChange={e => setDraft(prev => (prev ? { ...prev, category: e.target.value } : prev))} placeholder="如：日番 / 华语电影" />
            </div>
            <div>
              <Label>绑定过滤规则组</Label>
              <Select
                value={draft.filter_groups?.[0] || ''}
                onValueChange={v => setDraft(prev => (prev ? { ...prev, filter_groups: v ? [v] : [] } : prev))}
                options={[
                  { value: '', label: '跟随全局默认' },
                  ...ruleGroupNames.map(n => ({ value: n, label: n })),
                ]}
              />
            </div>
            <div className="sm:col-span-2">
              <Label>覆盖保存路径（可选）</Label>
              <Input value={draft.save_path || ''} onChange={e => setDraft(prev => (prev ? { ...prev, save_path: e.target.value } : prev))} placeholder="/downloads/anime" className="font-mono text-xs" />
            </div>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <SettingSwitchTile label="启用规则" checked={draft.enabled} onCheckedChange={v => setDraft(prev => (prev ? { ...prev, enabled: v } : prev))} />
            <SettingSwitchTile label="默认开启洗版" checked={Boolean(draft.best_version)} onCheckedChange={v => setDraft(prev => (prev ? { ...prev, best_version: v } : prev))} />
          </div>
        </DialogBody>
        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>取消</Button>
          <Button
            variant="primary"
            size="sm"
            onClick={() => {
              if (!draft.name.trim()) {
                toast.error('请填写规则标题')
                return
              }
              onSave(draft)
            }}
          >
            <Save className="h-3.5 w-3.5" /> 保存规则
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

// ==================== 8. 高级设置双栏弹窗（Antigravity IDE 范式 1:1 复刻） ====================

const ADVANCED_NAV_ITEMS: Array<{ id: AdvancedSettingTabId; label: string; desc: string; icon: React.ReactNode }> = [
  { id: 'system', label: '系统', desc: '缓存、内存与资源包更新', icon: <Sliders className="h-4 w-4" /> },
  { id: 'media', label: '媒体', desc: 'TMDB、识别源与三态刮削', icon: <Tv className="h-4 w-4" /> },
  { id: 'network', label: '网络', desc: 'GitHub 加速、DoH 与图片白名单', icon: <Globe className="h-4 w-4" /> },
  { id: 'data', label: '数据', desc: '历史记录自动清理周期', icon: <Database className="h-4 w-4" /> },
  { id: 'log', label: '日志', desc: '日志级别与文件滚动上限', icon: <FileText className="h-4 w-4" /> },
  { id: 'lab', label: '实验室', desc: '信息密度、并发协程与热重载', icon: <FlaskConical className="h-4 w-4" /> },
]

export function AdvancedSettingsModal({
  open,
  initialTab = 'system',
  envData,
  saving,
  onOpenChange,
  onSave,
}: {
  open: boolean
  initialTab?: AdvancedSettingTabId
  envData: Record<string, any>
  saving?: boolean
  onOpenChange: (open: boolean) => void
  onSave: (envPatch: Record<string, any>, scrapingPolicies: Record<string, ScrapingPolicyValue>) => void
}) {
  const density = useUIStore(s => s.density)
  const setDensity = useUIStore(s => s.setDensity)

  const [tab, setTab] = useState<AdvancedSettingTabId>(initialTab)
  const [form, setForm] = useState<Record<string, any>>({})
  const [baselineFormJson, setBaselineFormJson] = useState('')
  const [scraping, setScraping] = useState<Record<string, ScrapingPolicyValue>>({})
  const [baselineScrapingJson, setBaselineScrapingJson] = useState('')

  // 拉取已保存的 ScrapingSwitchs 刮削三态策略，防止每次打开重置默认覆盖
  const scrapingSwitchsQ = useQuery({
    queryKey: ['system', 'setting', 'ScrapingSwitchs'],
    queryFn: async () => {
      try {
        const res = await api.get('system/setting/ScrapingSwitchs')
        const val = unwrapSettingValue(res)
        return val && typeof val === 'object' ? (val as Record<string, unknown>) : null
      } catch {
        return null
      }
    },
    enabled: open,
  })

  useEffect(() => {
    if (open) {
      setTab(initialTab)
      const e = envData || {}
      const nextForm = {
        GLOBAL_IMAGE_CACHE: Boolean(e.GLOBAL_IMAGE_CACHE),
        ADVANCED_MODE: Boolean(e.ADVANCED_MODE),
        BIG_MEMORY_MODE: Boolean(e.BIG_MEMORY_MODE),
        DB_WAL_ENABLE: e.DB_WAL_ENABLE !== false,
        AUTO_UPDATE_RESOURCE: e.AUTO_UPDATE_RESOURCE !== false,
        RECOGNIZE_SOURCE: e.RECOGNIZE_SOURCE || 'themoviedb',
        TMDB_API_DOMAIN: e.TMDB_API_DOMAIN || 'api.themoviedb.org',
        TMDB_IMAGE_DOMAIN: e.TMDB_IMAGE_DOMAIN || 'image.tmdb.org',
        TMDB_API_KEY: e.TMDB_API_KEY || '',
        TMDB_LOCALE: e.TMDB_LOCALE || 'zh-CN',
        META_CACHE_EXPIRE: Number(e.META_CACHE_EXPIRE || 7),
        FANART_ENABLE: Boolean(e.FANART_ENABLE),
        PROXY_HOST: e.PROXY_HOST || '',
        GITHUB_PROXY: e.GITHUB_PROXY || '',
        DOH_ENABLE: Boolean(e.DOH_ENABLE),
        DOH_RESOLVERS: e.DOH_RESOLVERS || '1.1.1.1,8.8.8.8',
        SECURITY_IMAGE_DOMAINS: Array.isArray(e.SECURITY_IMAGE_DOMAINS)
          ? e.SECURITY_IMAGE_DOMAINS.join(', ')
          : e.SECURITY_IMAGE_DOMAINS || '',
        DATA_CLEANUP_ENABLE: Boolean(e.DATA_CLEANUP_ENABLE),
        DATA_CLEANUP_MESSAGE_DAYS: Number(e.DATA_CLEANUP_MESSAGE_DAYS || 90),
        DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS: Number(e.DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS || 180),
        DATA_CLEANUP_TRANSFER_HISTORY_DAYS: Number(e.DATA_CLEANUP_TRANSFER_HISTORY_DAYS || 1095),
        LOG_LEVEL: e.LOG_LEVEL || (e.DEBUG ? 'DEBUG' : 'INFO'),
        LOG_MAX_FILE_SIZE: Number(e.LOG_MAX_FILE_SIZE || 20),
        TRANSFER_THREADS: Number(e.TRANSFER_THREADS || 2),
        PLUGIN_AUTO_RELOAD: Boolean(e.PLUGIN_AUTO_RELOAD),
      }
      setForm(nextForm)
      setBaselineFormJson(JSON.stringify(nextForm))
    }
  }, [open, initialTab, envData])

  useEffect(() => {
    if (!open) return
    const saved = scrapingSwitchsQ.data || {}
    const merged: Record<string, ScrapingPolicyValue> = {}
    for (const sec of SCRAPING_SECTIONS) {
      for (const it of sec.items) {
        const rawVal = saved[it.key]
        merged[it.key] =
          rawVal === 'skip' || rawVal === 'missingOnly' || rawVal === 'overwrite' ? rawVal : 'missingOnly'
      }
    }
    setScraping(merged)
    setBaselineScrapingJson(JSON.stringify(merged))
  }, [open, scrapingSwitchsQ.data])

  const isDirty = Boolean(
    open &&
      ((baselineFormJson && JSON.stringify(form) !== baselineFormJson) ||
        (baselineScrapingJson && JSON.stringify(scraping) !== baselineScrapingJson)),
  )
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  const setField = (k: string, v: any) => setForm(prev => ({ ...prev, [k]: v }))
  const activeMeta = ADVANCED_NAV_ITEMS.find(i => i.id === tab) || ADVANCED_NAV_ITEMS[0]

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="xl" className="max-w-[58rem] h-[min(82vh,660px)] p-0 overflow-hidden">
        <div className="flex flex-col md:flex-row h-full min-h-0">
          {/* 左侧 176px 导航栏（移动端切为顶部横向分段条） */}
          <aside className="md:w-[176px] shrink-0 bg-[var(--surface-recessed)] border-b md:border-b-0 md:border-r border-[var(--mp-hairline)] flex flex-col">
            <div className="px-4 py-3.5 border-b border-[var(--mp-hairline)] hidden md:flex items-center gap-2">
              <Cpu className="h-4 w-4 text-[var(--accent-text)]" />
              <span className="text-[13.5px] font-semibold text-[var(--fg-primary)]">高级设置</span>
            </div>
            <nav className="p-2 flex md:flex-col gap-1 overflow-x-auto mp-no-scrollbar">
              {ADVANCED_NAV_ITEMS.map(item => {
                const active = item.id === tab
                return (
                  <button
                    key={item.id}
                    type="button"
                    onClick={() => setTab(item.id)}
                    className={cn(
                      'flex items-center gap-2 px-3 py-2 rounded-lg text-[13px] whitespace-nowrap transition-colors cursor-pointer text-left',
                      active
                        ? 'bg-[var(--mp-nav-pill-active-bg)] text-[var(--fg-primary)] font-semibold border border-[var(--mp-nav-pill-active-border)]'
                        : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] border border-transparent',
                    )}
                  >
                    <span className={active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)]'}>{item.icon}</span>
                    <span>{item.label}</span>
                  </button>
                )
              })}
            </nav>
          </aside>

          {/* 右侧固定头 + 滚动表单 + 固定底栏 */}
          <div className="flex-1 flex flex-col min-w-0 min-h-0">
            <div className="px-5 py-3.5 pr-12 border-b border-[var(--mp-hairline)] shrink-0">
              <DialogTitle className="text-[15px]">{activeMeta.label}参数</DialogTitle>
              <DialogDescription>{activeMeta.desc}</DialogDescription>
            </div>

            <div key={`adv-setting-tab-${tab}`} className="flex-1 overflow-y-auto px-5 py-4 space-y-4 mp-anim-tab-in">
              {tab === 'system' && (
                <>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                    <SettingSwitchTile
                      label="全局图片本地缓存"
                      checked={Boolean(form.GLOBAL_IMAGE_CACHE)}
                      onCheckedChange={v => setField('GLOBAL_IMAGE_CACHE', v)}
                    />
                    <SettingSwitchTile
                      label="高阶专业模式"
                      checked={Boolean(form.ADVANCED_MODE)}
                      onCheckedChange={v => setField('ADVANCED_MODE', v)}
                    />
                    <SettingSwitchTile
                      label="大内存缓存模式"
                      checked={Boolean(form.BIG_MEMORY_MODE)}
                      onCheckedChange={v => setField('BIG_MEMORY_MODE', v)}
                    />
                    <SettingSwitchTile
                      label="自动更新站点资源包"
                      checked={Boolean(form.AUTO_UPDATE_RESOURCE)}
                      onCheckedChange={v => setField('AUTO_UPDATE_RESOURCE', v)}
                    />
                  </div>
                </>
              )}

              {tab === 'media' && (
                <>
                  <div className="mp-well p-4 grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                    <div>
                      <Label>主识别数据源</Label>
                      <Select
                        value={form.RECOGNIZE_SOURCE || 'themoviedb'}
                        onValueChange={v => setField('RECOGNIZE_SOURCE', v)}
                        options={[
                          { value: 'themoviedb', label: 'TheMovieDb' },
                          { value: 'douban', label: '豆瓣' },
                        ]}
                      />
                    </div>
                    <div>
                      <Label>刮削语言</Label>
                      <Select
                        value={form.TMDB_LOCALE || 'zh-CN'}
                        onValueChange={v => setField('TMDB_LOCALE', v)}
                        options={[
                          { value: 'zh-CN', label: '简体中文 (zh-CN)' },
                          { value: 'zh-TW', label: '繁体中文 (zh-TW)' },
                          { value: 'en-US', label: 'English (en-US)' },
                        ]}
                      />
                    </div>
                    <div>
                      <Label>TMDB API 域名</Label>
                      <Input value={form.TMDB_API_DOMAIN || ''} onChange={e => setField('TMDB_API_DOMAIN', e.target.value)} className="font-mono text-xs" />
                    </div>
                    <div>
                      <Label>TMDB 图片域名</Label>
                      <Input value={form.TMDB_IMAGE_DOMAIN || ''} onChange={e => setField('TMDB_IMAGE_DOMAIN', e.target.value)} className="font-mono text-xs" />
                    </div>
                    <div>
                      <Label>TMDB API Key（可选覆写）</Label>
                      <SecretInput value={form.TMDB_API_KEY || ''} onChange={v => setField('TMDB_API_KEY', v)} />
                    </div>
                    <div>
                      <Label>元数据缓存</Label>
                      <NumberInput
                        min={0}
                        unit="天"
                        value={form.META_CACHE_EXPIRE ?? 7}
                        onValueChange={v => setField('META_CACHE_EXPIRE', v)}
                      />
                    </div>
                  </div>

                  {/* 刮削三态策略（跳过 / 仅缺失 / 覆盖） */}
                  <div className="space-y-3">
                    {SCRAPING_SECTIONS.map(sec => (
                      <div key={sec.section} className="mp-well p-3.5 space-y-2.5">
                        <div className="text-xs font-semibold text-[var(--fg-primary)]">{sec.label}策略</div>
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                          {sec.items.map(it => (
                            <div key={it.key} className="flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg bg-[var(--bg-surface)]/70">
                              <span className="text-xs text-[var(--fg-secondary)]">{it.label}</span>
                              <div className="mp-tab-groove inline-flex items-center gap-0.5">
                                {([
                                  { v: 'skip', label: '跳过' },
                                  { v: 'missingOnly', label: '仅缺失' },
                                  { v: 'overwrite', label: '覆盖' },
                                ] as const).map(opt => (
                                  <button
                                    key={opt.v}
                                    type="button"
                                    onClick={() => setScraping(prev => ({ ...prev, [it.key]: opt.v }))}
                                    className={cn(
                                      'px-2 h-6 rounded-[5px] text-[11px] font-medium cursor-pointer transition-colors',
                                      scraping[it.key] === opt.v
                                        ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)]'
                                        : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)]',
                                    )}
                                  >
                                    {opt.label}
                                  </button>
                                ))}
                              </div>
                            </div>
                          ))}
                        </div>
                      </div>
                    ))}
                  </div>
                </>
              )}

              {tab === 'network' && (
                <div className="space-y-3.5">
                  <div className="mp-well p-4 grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                    <div className="sm:col-span-2">
                      <Label>全局网络代理</Label>
                      <Input
                        value={form.PROXY_HOST || ''}
                        onChange={e => setField('PROXY_HOST', e.target.value)}
                        placeholder="http://127.0.0.1:7890"
                        className="font-mono text-xs mp-privacy"
                      />
                    </div>
                    <div className="sm:col-span-2">
                      <Label>GitHub 加速前缀</Label>
                      <Input value={form.GITHUB_PROXY || ''} onChange={e => setField('GITHUB_PROXY', e.target.value)} placeholder="https://ghproxy.net/" className="font-mono text-xs" />
                    </div>
                    <div className="sm:col-span-2">
                      <Label>DoH DNS 解析器（逗号分隔）</Label>
                      <Input value={form.DOH_RESOLVERS || ''} onChange={e => setField('DOH_RESOLVERS', e.target.value)} placeholder="1.1.1.1,8.8.8.8" className="font-mono text-xs" />
                    </div>
                    <div className="sm:col-span-2">
                      <Label>安全图片白名单域名（逗号分隔）</Label>
                      <Input value={form.SECURITY_IMAGE_DOMAINS || ''} onChange={e => setField('SECURITY_IMAGE_DOMAINS', e.target.value)} placeholder="image.tmdb.org,img1.doubanio.com" className="font-mono text-xs" />
                    </div>
                  </div>
                  <SettingSwitchTile
                    label="启用 DoH 加密 DNS 解析"
                    checked={Boolean(form.DOH_ENABLE)}
                    onCheckedChange={v => setField('DOH_ENABLE', v)}
                  />
                </div>
              )}

              {tab === 'data' && (
                <div className="space-y-3.5">
                  <SettingSwitchTile
                    label="启用定时数据自动清理"
                    checked={Boolean(form.DATA_CLEANUP_ENABLE)}
                    onCheckedChange={v => setField('DATA_CLEANUP_ENABLE', v)}
                  />
                  <div className="mp-well p-4 grid grid-cols-1 sm:grid-cols-3 gap-3.5">
                    <div>
                      <Label>消息记录保留</Label>
                      <NumberInput
                        min={1}
                        unit="天"
                        value={form.DATA_CLEANUP_MESSAGE_DAYS ?? 90}
                        onValueChange={v => setField('DATA_CLEANUP_MESSAGE_DAYS', v)}
                      />
                    </div>
                    <div>
                      <Label>下载历史保留</Label>
                      <NumberInput
                        min={1}
                        unit="天"
                        value={form.DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS ?? 180}
                        onValueChange={v => setField('DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS', v)}
                      />
                    </div>
                    <div>
                      <Label>整理历史保留</Label>
                      <NumberInput
                        min={1}
                        unit="天"
                        value={form.DATA_CLEANUP_TRANSFER_HISTORY_DAYS ?? 1095}
                        onValueChange={v => setField('DATA_CLEANUP_TRANSFER_HISTORY_DAYS', v)}
                      />
                    </div>
                  </div>
                </div>
              )}

              {tab === 'log' && (
                <div className="space-y-3.5">
                  <div className="mp-well p-4 grid grid-cols-1 sm:grid-cols-2 gap-3.5">
                    <div>
                      <Label>全局日志级别</Label>
                      <Select
                        value={form.LOG_LEVEL || 'INFO'}
                        onValueChange={v => setField('LOG_LEVEL', v)}
                        options={[
                          { value: 'DEBUG', label: 'DEBUG' },
                          { value: 'INFO', label: 'INFO（推荐）' },
                          { value: 'WARNING', label: 'WARNING' },
                          { value: 'ERROR', label: 'ERROR' },
                        ]}
                      />
                    </div>
                    <div>
                      <Label>单文件滚动上限</Label>
                      <NumberInput
                        min={1}
                        unit="MB"
                        value={form.LOG_MAX_FILE_SIZE ?? 20}
                        onValueChange={v => setField('LOG_MAX_FILE_SIZE', v)}
                      />
                    </div>
                  </div>
                </div>
              )}

              {tab === 'lab' && (
                <div className="space-y-3.5">
                  <div className="mp-switch-card flex items-center justify-between gap-3 px-3.5 py-2.5">
                    <span className="text-[12.5px] font-medium text-[var(--fg-primary)]">信息密度</span>
                    <div className="flex items-center gap-1">
                      <Button size="xs" variant={density === 'default' ? 'primary' : 'ghost'} onClick={() => setDensity('default')}>
                        标准
                      </Button>
                      <Button size="xs" variant={density === 'compact' ? 'primary' : 'ghost'} onClick={() => setDensity('compact')}>
                        紧凑
                      </Button>
                    </div>
                  </div>

                  <div className="mp-well p-4 grid grid-cols-1 sm:grid-cols-2 gap-3.5 items-end">
                    <div>
                      <Label>并发整理协程数</Label>
                      <NumberInput
                        min={1}
                        max={16}
                        value={form.TRANSFER_THREADS ?? 2}
                        onValueChange={v => setField('TRANSFER_THREADS', v)}
                      />
                    </div>
                    <SettingSwitchTile
                      label="插件热重载监听"
                      checked={Boolean(form.PLUGIN_AUTO_RELOAD)}
                      onCheckedChange={v => setField('PLUGIN_AUTO_RELOAD', v)}
                    />
                  </div>
                </div>
              )}
            </div>

            <div className="px-5 py-3 border-t border-[var(--mp-hairline)] flex items-center justify-end gap-2 shrink-0">
              <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
                <X className="h-3.5 w-3.5" /> 取消
              </Button>
              <Button
                variant="primary"
                size="sm"
                loading={saving}
                onClick={() => {
                  const envPayload = {
                    ...form,
                    DEBUG: String(form.LOG_LEVEL || 'INFO').toUpperCase() === 'DEBUG',
                    SECURITY_IMAGE_DOMAINS: String(form.SECURITY_IMAGE_DOMAINS || '')
                      .split(',')
                      .map(s => s.trim())
                      .filter(Boolean),
                  }
                  onSave(envPayload, scraping)
                }}
              >
                <Save className="h-3.5 w-3.5" /> 保存并热生效
              </Button>
            </div>
          </div>
        </div>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

// ==================== 9. 工具弹窗（二级分类 / Filter PK / NeoLex 沙盒） ====================

export function CategoryYamlModal({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const [yamlDirty, setYamlDirty] = useState(false)
  const { confirmLeave, guardDialog } = useUnsavedGuard(open && yamlDirty)

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>二级分类策略 (category.yaml)</DialogTitle>
        </DialogHeader>
        <DialogBody>
          <CategoryYamlEditor onDirtyChange={setYamlDirty} />
        </DialogBody>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}

export function FilterPkModal({
  open,
  ruleGroups,
  onOpenChange,
}: {
  open: boolean
  ruleGroups?: string[]
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>规则对比模拟器（Filter PK）</DialogTitle>
        </DialogHeader>
        <DialogBody>
          <FilterPkSimulator ruleGroups={ruleGroups} />
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

export function NeoLexSandboxModal({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>词法识别对比沙盒（NeoLex v2）</DialogTitle>
        </DialogHeader>
        <DialogBody>
          <NeoLexSandbox />
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

// ==================== 10. 过滤规则组分享码（Base64 / JSON）导入与导出弹窗 ====================

export function encodeRuleShareBase64(payload: unknown): string {
  const json = JSON.stringify(payload)
  const bytes = new TextEncoder().encode(json)
  let binary = ''
  for (let i = 0; i < bytes.length; i += 1) {
    binary += String.fromCharCode(bytes[i])
  }
  return btoa(binary)
}

export function decodeRuleSharePayload(raw: string): {
  profiles: StructuredFilterProfile[]
  customRules: CustomFilterRule[]
  error?: string
} {
  const trimmed = raw.trim()
  if (!trimmed) return { profiles: [], customRules: [], error: '请输入分享码或 JSON 内容' }

  const tryParseJson = (text: string): unknown => {
    return JSON.parse(text)
  }

  let parsed: unknown = null
  try {
    parsed = tryParseJson(trimmed)
  } catch {
    // 按 Base64（兼容带 MP-RULE: 前缀或 URL-safe 字符）解码
    try {
      const cleaned = trimmed
        .replace(/^mp[-_]?rule:/i, '')
        .replace(/\s+/g, '')
        .replace(/-/g, '+')
        .replace(/_/g, '/')
      const padded = cleaned + '='.repeat((4 - (cleaned.length % 4)) % 4)
      const binary = atob(padded)
      const bytes = new Uint8Array(binary.length)
      for (let i = 0; i < binary.length; i += 1) {
        bytes[i] = binary.charCodeAt(i)
      }
      const decoded = new TextDecoder('utf-8').decode(bytes)
      parsed = tryParseJson(decoded)
    } catch {
      return { profiles: [], customRules: [], error: '无法解析分享码，请确认内容为有效的 Base64 分享码或 JSON' }
    }
  }

  const profiles: StructuredFilterProfile[] = []
  const customRules: CustomFilterRule[] = []

  const absorbItem = (entry: unknown) => {
    if (!entry || typeof entry !== 'object') return
    const rec = entry as Record<string, unknown>
    if (
      typeof rec.name === 'string' &&
      rec.name.trim() &&
      (rec.l1 !== undefined || Array.isArray(rec.l2_tiers) || Array.isArray(rec.l3_weights))
    ) {
      profiles.push({
        name: rec.name.trim(),
        description: typeof rec.description === 'string' ? rec.description : '',
        enabled: rec.enabled !== false,
        media_type: typeof rec.media_type === 'string' ? rec.media_type : '',
        category: typeof rec.category === 'string' ? rec.category : '',
        l1: rec.l1 && typeof rec.l1 === 'object' ? (rec.l1 as StructuredFilterProfile['l1']) : {},
        l2_tiers: Array.isArray(rec.l2_tiers) ? (rec.l2_tiers as L2QualityTier[]) : [],
        l3_weights: Array.isArray(rec.l3_weights) ? (rec.l3_weights as L3WeightRule[]) : [],
        upgrade_min_delta: Number.isFinite(Number(rec.upgrade_min_delta)) ? Number(rec.upgrade_min_delta) : 25,
      })
      return
    }
    if (typeof rec.id === 'string' && rec.id.trim() && typeof rec.name === 'string' && rec.name.trim()) {
      customRules.push({
        id: rec.id.trim(),
        name: rec.name.trim(),
        include: typeof rec.include === 'string' ? rec.include : '',
        exclude: typeof rec.exclude === 'string' ? rec.exclude : '',
        size_range: typeof rec.size_range === 'string' ? rec.size_range : '',
        seeders: typeof rec.seeders === 'string' ? rec.seeders : '',
        publish_time: typeof rec.publish_time === 'string' ? rec.publish_time : '',
        description: typeof rec.description === 'string' ? rec.description : '',
      })
    }
  }

  if (Array.isArray(parsed)) {
    parsed.forEach(absorbItem)
  } else if (parsed && typeof parsed === 'object') {
    const obj = parsed as Record<string, unknown>
    if (Array.isArray(obj.profiles)) obj.profiles.forEach(absorbItem)
    if (Array.isArray(obj.rule_groups)) obj.rule_groups.forEach(absorbItem)
    if (Array.isArray(obj.custom_rules)) obj.custom_rules.forEach(absorbItem)
    if (Array.isArray(obj.rules)) obj.rules.forEach(absorbItem)
    if (profiles.length === 0 && customRules.length === 0) {
      absorbItem(obj)
    }
  }

  if (profiles.length === 0 && customRules.length === 0) {
    return { profiles: [], customRules: [], error: '未在内容中识别到有效的过滤规则组或自定义规则' }
  }
  return { profiles, customRules }
}

export function RuleShareModal({
  open,
  mode,
  profiles,
  customRules,
  saving = false,
  onOpenChange,
  onImport,
}: {
  open: boolean
  mode: 'export' | 'import'
  profiles: StructuredFilterProfile[]
  customRules: CustomFilterRule[]
  saving?: boolean
  onOpenChange: (open: boolean) => void
  onImport: (imported: { profiles: StructuredFilterProfile[]; customRules: CustomFilterRule[] }) => void
}) {
  const [activeMode, setActiveMode] = useState<'export' | 'import'>(mode)
  const [exportFormat, setExportFormat] = useState<'base64' | 'json'>('base64')
  const [includeCustomRules, setIncludeCustomRules] = useState(true)
  const [inputText, setInputText] = useState('')

  useEffect(() => {
    if (open) {
      setActiveMode(mode)
      setInputText('')
    }
  }, [open, mode])

  const exportPayload = includeCustomRules
    ? {
        version: 'mp-neo-rules-v1',
        profiles,
        custom_rules: customRules,
      }
    : {
        version: 'mp-neo-rules-v1',
        profiles,
      }

  const exportText =
    exportFormat === 'base64'
      ? `MP-RULE:${encodeRuleShareBase64(exportPayload)}`
      : JSON.stringify(exportPayload, null, 2)

  const parsedImport = inputText.trim() ? decodeRuleSharePayload(inputText) : null
  const isDirty = open && activeMode === 'import' && inputText.trim().length > 0
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Share2 className="h-4 w-4 text-[var(--accent-text)]" />
            过滤规则分享码（导入 / 导出）
          </DialogTitle>
          <DialogDescription>
            支持 Base64 分享码与 JSON 双向导入导出，便于备份或跨实例复用过滤规则组。
          </DialogDescription>
        </DialogHeader>

        <DialogBody className="space-y-3.5">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="mp-tab-groove inline-flex items-center gap-0.5">
              <button
                type="button"
                onClick={() => setActiveMode('export')}
                className={cn(
                  'h-[26px] px-3 rounded-[6px] text-xs font-medium transition-all cursor-pointer border',
                  activeMode === 'export'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                导出分享码
              </button>
              <button
                type="button"
                onClick={() => setActiveMode('import')}
                className={cn(
                  'h-[26px] px-3 rounded-[6px] text-xs font-medium transition-all cursor-pointer border',
                  activeMode === 'import'
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                导入分享码
              </button>
            </div>

            {activeMode === 'export' && (
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => setExportFormat(f => (f === 'base64' ? 'json' : 'base64'))}
                  className="text-xs px-2.5 h-7 rounded-md border border-[var(--border-hairline)] bg-[var(--surface-recessed)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] cursor-pointer"
                >
                  当前格式：{exportFormat === 'base64' ? 'Base64 分享码' : 'JSON 原文'}（点此切换）
                </button>
                {customRules.length > 0 && (
                  <label className="inline-flex items-center gap-1.5 text-xs text-[var(--fg-secondary)] cursor-pointer select-none">
                    <Checkbox
                      checked={includeCustomRules}
                      onCheckedChange={checked => setIncludeCustomRules(Boolean(checked))}
                    />
                    <span>附带旧自定义规则 ({customRules.length})</span>
                  </label>
                )}
              </div>
            )}
          </div>

          {activeMode === 'export' ? (
            <div className="space-y-2.5">
              <div className="text-xs text-[var(--fg-muted)]">
                将导出 <span className="font-semibold text-[var(--fg-primary)]">{profiles.length}</span> 个三层过滤规则组（L1-L3）
                {includeCustomRules && customRules.length > 0 ? ` 与 ${customRules.length} 条自定义规则` : ''}。
              </div>
              <Textarea
                aria-label="导出的过滤规则分享码或 JSON"
                rows={10}
                readOnly
                value={exportText}
                className="font-mono text-[11.5px] break-all"
              />
            </div>
          ) : (
            <div className="space-y-2.5">
              <Label htmlFor="rule-share-import-text">粘贴 Base64 分享码（支持 MP-RULE:... 前缀）或原始 JSON</Label>
              <Textarea
                id="rule-share-import-text"
                rows={10}
                value={inputText}
                onChange={e => setInputText(e.target.value)}
                placeholder="粘贴 MP-RULE:eyJ... 分享码或 JSON 文本..."
                className="font-mono text-[11.5px]"
              />
              {parsedImport?.error ? (
                <div className="text-xs text-[var(--status-err)]">{parsedImport.error}</div>
              ) : parsedImport ? (
                <div className="mp-well px-3 py-2 text-xs text-[var(--fg-secondary)] flex items-center gap-2 flex-wrap">
                  <span>解析成功：</span>
                  {parsedImport.profiles.length > 0 && (
                    <Badge tone="accent">{parsedImport.profiles.length} 个三层过滤规则组（L1-L3）</Badge>
                  )}
                  {parsedImport.customRules.length > 0 && (
                    <Badge tone="ok">{parsedImport.customRules.length} 条自定义规则</Badge>
                  )}
                  <span className="text-[11px] text-[var(--fg-muted)]">（同名规则组/同 ID 规则将覆盖更新，其余追加）</span>
                </div>
              ) : null}
            </div>
          )}
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => confirmLeave(() => onOpenChange(false))}>
            关闭
          </Button>
          {activeMode === 'export' ? (
            <>
              <Button
                variant="secondary"
                size="sm"
                onClick={() => {
                  const blob = new Blob([exportText], { type: 'text/plain;charset=utf-8' })
                  const url = URL.createObjectURL(blob)
                  const a = document.createElement('a')
                  a.href = url
                  a.download = exportFormat === 'base64' ? 'moviepilot-rules-share.txt' : 'moviepilot-rules.json'
                  a.click()
                  URL.revokeObjectURL(url)
                  toast.success('已导出规则文件')
                }}
              >
                <Download className="h-3.5 w-3.5" />
                下载文件
              </Button>
              <Button
                variant="primary"
                size="sm"
                onClick={() => {
                  void navigator.clipboard?.writeText(exportText)
                  toast.success(exportFormat === 'base64' ? 'Base64 分享码已复制' : '规则 JSON 已复制')
                }}
              >
                <Copy className="h-3.5 w-3.5" />
                复制{exportFormat === 'base64' ? '分享码' : ' JSON'}
              </Button>
            </>
          ) : (
            <Button
              variant="primary"
              size="sm"
              loading={saving}
              disabled={!parsedImport || Boolean(parsedImport.error)}
              onClick={() => {
                if (!parsedImport || parsedImport.error) return
                onImport({
                  profiles: parsedImport.profiles,
                  customRules: parsedImport.customRules,
                })
              }}
            >
              <Upload className="h-3.5 w-3.5" />
              确认导入
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}
