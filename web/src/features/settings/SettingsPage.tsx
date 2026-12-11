import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  ArrowDown,
  ArrowUp,
  Bell,
  Bot,
  CheckCircle2,
  Clock,
  Cloud,
  Copy,
  Download,
  FileCode2,
  FolderCog,
  FolderOpen,
  Globe,
  HardDrive,
  KeyRound,
  Loader2,
  MessageSquareText,
  MinusCircle,
  Play,
  Plus,
  QrCode,
  RefreshCw,
  Rss,
  Save,
  Search,
  Server,
  Share2,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Square,
  Swords,
  Tv,
  Upload,
  Zap,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  ConfirmDialog,
  HeaderTab,
  Input,
  Label,
  NumberInput,
  ProgressiveGrid,
  Select,
  StatusDot,
  cn,
  formatBytes,
  toast,
  type HeaderTabItem,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { StoragePathPickerDialog } from '@/features/files/StoragePathPickerDialog'
import { formatCloudChannelLabel } from '@/lib/displayLabels'
import type { CloudGuardStatus, StorageStat } from '@/lib/api/types'
import {
  LEGACY_MODULE_TO_SECTION,
  SETTING_TABS,
  searchSettingJumpEntries,
  type AdvancedSettingTabId,
  type SettingJumpEntry,
  type SettingTabId,
} from './settingsCatalog'
import { hydrateSettingsForm, unwrapSettingValue } from './settingsHydrate'
import {
  DEFAULT_NOTIFICATION_SCENARIOS,
  SEARCH_SOURCE_OPTIONS,
  SUBSCRIBE_SEARCH_INTERVAL_OPTIONS,
  TORRENT_PRIORITY_OPTIONS,
  createDefaultDirectory,
  createDefaultDownloader,
  createDefaultFilterProfile,
  createDefaultMediaServer,
  createDefaultNotification,
  createDefaultStorage,
  type CustomFilterRule,
  type DownloaderConf,
  type MediaServerConf,
  type NotificationConf,
  type NotificationSwitchItem,
  type NotificationSwitchScope,
  type ScrapingPolicyValue,
  type StorageConf,
  type StructuredFilterProfile,
  type SubscribeCategoryRule,
  type TransferDirectoryConf,
} from './settingsTypes'
import { DEFAULT_RENAME_FORMATS, RenameFormatEditor } from './RenameFormatEditor'
import {
  AddInstanceCard,
  DirectoryCard,
  DownloaderCard,
  FilterRuleGroupCard,
  MediaServerCard,
  NotificationChannelCard,
  SettingSectionCard,
  SettingSwitchTile,
  StorageCard,
  type CardDragProps,
} from './SettingCards'
import {
  AdvancedSettingsModal,
  CategoryYamlModal,
  DownloaderModal,
  FilterPkModal,
  FilterRuleGroupModal,
  MediaServerModal,
  NeoLexSandboxModal,
  NotificationChannelModal,
  RuleShareModal,
  SecretInput,
  StorageModal,
  SubscribeCategoryRuleModal,
} from './SettingModals'
import {
  NOTIFICATION_TEMPLATE_METAS,
  NotificationTemplateDialog,
  getDefaultNotificationTemplates,
  normalizeNotificationTemplates,
  type NotificationTemplateKey,
  type NotificationTemplatesMap,
} from './NotificationTemplateDialog'
import { Cloud115QrModal, type Cloud115QrMode } from './Cloud115QrPanel'

const VALID_TABS = new Set<string>(SETTING_TABS.map(t => t.id))

function asArray<T = any>(v: unknown): T[] {
  return Array.isArray(v) ? (v as T[]) : []
}

const TAB_ICONS: Record<SettingTabId, React.ReactNode> = {
  system: <Server className="h-4 w-4" />,
  directory: <FolderCog className="h-4 w-4" />,
  rule: <SlidersHorizontal className="h-4 w-4" />,
  search: <Search className="h-4 w-4" />,
  subscribe: <Rss className="h-4 w-4" />,
  notification: <Bell className="h-4 w-4" />,
  cloud: <Cloud className="h-4 w-4" />,
  service: <Activity className="h-4 w-4" />,
}

interface SystemHealthModuleMeta {
  id: string
  name: string
  name_i18n?: string
  category?: string
  configured?: boolean
}

interface SystemHealthCheckState {
  status: 'idle' | 'checking' | 'ok' | 'error'
  message: string
  latencyMs?: number
}

interface SchedulerHistoryRow {
  id?: number
  job_id?: string
  job_name?: string
  status?: string
  duration_ms?: number
  error?: string
  started_at?: string
  finished_at?: string
}

const TAB_LABELS: Record<SettingTabId, string> = Object.fromEntries(SETTING_TABS.map(t => [t.id, t.label])) as Record<
  SettingTabId,
  string
>

const BACKFILL_FIELDS = [
  { key: 'release_group', label: '压制组 / 制作组' },
  { key: 'resolution', label: '分辨率' },
  { key: 'video_codec', label: '视频编码' },
  { key: 'source', label: '介质来源' },
  { key: 'subtitle', label: '字幕语言特征' },
]

/** 多选有序过滤规则组选择器：点击切换选中，已选项带顺位徽章与上/下移调序。 */
function OrderedRuleGroupPicker({
  label,
  hint,
  options,
  value,
  onChange,
}: {
  label: string
  hint?: string
  options: string[]
  value: string[]
  onChange: (next: string[]) => void
}) {
  const allOptions = useMemo(() => {
    const merged = [...options]
    for (const v of value) {
      if (v && !merged.includes(v)) merged.push(v)
    }
    if (merged.length === 0) merged.push('默认 4K 洗版')
    return merged
  }, [options, value])

  const toggleItem = (name: string) => {
    if (value.includes(name)) {
      onChange(value.filter(v => v !== name))
    } else {
      onChange([...value, name])
    }
  }

  const moveItem = (idx: number, delta: -1 | 1) => {
    const nextIdx = idx + delta
    if (nextIdx < 0 || nextIdx >= value.length) return
    const next = [...value]
    const [item] = next.splice(idx, 1)
    next.splice(nextIdx, 0, item)
    onChange(next)
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <Label className="mb-0">{label}</Label>
        {hint && <span className="text-[11px] text-[var(--fg-muted)]">{hint}</span>}
      </div>

      {/* 可选规则组芯片 */}
      <div className="flex flex-wrap gap-1.5">
        {allOptions.map(name => {
          const idx = value.indexOf(name)
          const selected = idx >= 0
          return (
            <button
              key={name}
              type="button"
              onClick={() => toggleItem(name)}
              className={cn(
                'mp-tile px-2.5 py-1.5 text-xs font-medium inline-flex items-center gap-1.5 cursor-pointer',
                selected && 'is-selected text-[var(--accent-primary)]',
              )}
            >
              <span
                className={cn(
                  'h-4 w-4 rounded text-[10px] font-mono inline-flex items-center justify-center shrink-0 transition-colors',
                  selected
                    ? 'bg-[var(--accent-primary)] text-white'
                    : 'border border-[var(--border-strong)] text-transparent',
                )}
              >
                {selected ? idx + 1 : '0'}
              </span>
              <span>{name}</span>
            </button>
          )
        })}
      </div>

      {/* 已选规则组顺位条（固定占槽，选 2 个及以上即时可调顺位，避免选中时高度跳动） */}
      <div className="mp-well px-2.5 py-2 min-h-[38px] flex flex-wrap items-center gap-1.5 text-[11px]">
        <span className="text-[var(--fg-muted)] mr-1 shrink-0">生效顺位：</span>
        {value.length > 1 ? (
          value.map((name, idx) => (
            <span
              key={name}
              className="inline-flex items-center gap-1 rounded-md bg-[var(--bg-surface)] border border-[var(--border-hairline)] px-2 py-0.5 text-[var(--fg-primary)]"
            >
              <span className="font-mono text-[10px] text-[var(--accent-primary)]">{idx + 1}.</span>
              <span>{name}</span>
              <button
                type="button"
                disabled={idx === 0}
                onClick={() => moveItem(idx, -1)}
                title="前移优先级"
                className="text-[var(--fg-muted)] hover:text-[var(--fg-primary)] disabled:opacity-30 cursor-pointer"
              >
                <ArrowUp className="h-3 w-3" />
              </button>
              <button
                type="button"
                disabled={idx === value.length - 1}
                onClick={() => moveItem(idx, 1)}
                title="后移优先级"
                className="text-[var(--fg-muted)] hover:text-[var(--fg-primary)] disabled:opacity-30 cursor-pointer"
              >
                <ArrowDown className="h-3 w-3" />
              </button>
            </span>
          ))
        ) : (
          <span className="text-[var(--fg-muted)]">
            {value.length === 1 ? `当前：${value[0]}` : '跟随系统默认'}
          </span>
        )}
      </div>
    </div>
  )
}

export default function SettingsPage() {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  // 当前吸顶主分类 Tab
  const initialTab = (() => {
    const rawTab = searchParams.get('tab')
    if (rawTab && VALID_TABS.has(rawTab)) return rawTab as SettingTabId
    const legacyMod = searchParams.get('module')
    if (legacyMod && LEGACY_MODULE_TO_SECTION[legacyMod]) return LEGACY_MODULE_TO_SECTION[legacyMod].tab
    return 'system'
  })()
  const [activeTab, setActiveTab] = useState<SettingTabId>(initialTab)

  // 全局配置搜索跳板状态
  const [jumpQuery, setJumpQuery] = useState('')
  const [jumpOpen, setJumpOpen] = useState(false)
  const [pulseSectionId, setPulseSectionId] = useState<string | null>(null)
  const pulseTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const searchBoxRef = useRef<HTMLDivElement | null>(null)

  // 弹窗状态
  const [advancedModal, setAdvancedModal] = useState<{ open: boolean; tab: AdvancedSettingTabId }>({
    open: false,
    tab: 'system',
  })
  const [dlModal, setDlModal] = useState<{ open: boolean; index: number; item: DownloaderConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [msModal, setMsModal] = useState<{ open: boolean; index: number; item: MediaServerConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [storageModal, setStorageModal] = useState<{ open: boolean; index: number; item: StorageConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [notifModal, setNotifModal] = useState<{ open: boolean; index: number; item: NotificationConf | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [filterModal, setFilterModal] = useState<{ open: boolean; index: number; item: StructuredFilterProfile | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [subCatModal, setSubCatModal] = useState<{ open: boolean; index: number; item: SubscribeCategoryRule | null }>({
    open: false,
    index: -1,
    item: null,
  })
  const [categoryModalOpen, setCategoryModalOpen] = useState(false)
  const [filterPkModalOpen, setFilterPkModalOpen] = useState(false)
  const [neolexModalOpen, setNeolexModalOpen] = useState(false)
  const [ruleShareModal, setRuleShareModal] = useState<{ open: boolean; mode: 'export' | 'import' }>({
    open: false,
    mode: 'export',
  })
  const [notifTemplateModal, setNotifTemplateModal] = useState<{ open: boolean; type: NotificationTemplateKey }>({
    open: false,
    type: 'organizeSuccess',
  })
  const [cloud115QrModal, setCloud115QrModal] = useState<{ open: boolean; mode: Cloud115QrMode }>({
    open: false,
    mode: 'oauth',
  })
  const [newlyAddedDirIdx, setNewlyAddedDirIdx] = useState<number | null>(null)

  // 卡片原生拖拽排序状态
  const [cardDrag, setCardDrag] = useState<{ group: string; fromIndex: number; overIndex: number } | null>(null)
  const draggedRecentlyRef = useRef(false)

  // 单项动作加载锁与高危删除二次确认状态
  const [testingDlName, setTestingDlName] = useState<string | null>(null)
  const [refreshingMsName, setRefreshingMsName] = useState<string | null>(null)
  const [testingNotifName, setTestingNotifName] = useState<string | null>(null)
  const [runningJobId, setRunningJobId] = useState<string | null>(null)
  const [moduleCheckMap, setModuleCheckMap] = useState<Record<string, SystemHealthCheckState>>({})
  const [checkingAllModules, setCheckingAllModules] = useState(false)
  const healthRunGenRef = useRef(0)
  const [savingSection, setSavingSection] = useState<string | null>(null)
  const [pendingDelete, setPendingDelete] = useState<{
    kind: 'downloader' | 'mediaServer' | 'storage' | 'directory' | 'filterProfile' | 'notification'
    index: number
    title: string
    description: string
  } | null>(null)
  const [deletingConfirm, setDeletingConfirm] = useState(false)
  const [tslmProbeResult, setTslmProbeResult] = useState<{
    ok: boolean
    model_hash?: string
    version?: string
    latency_ms?: number
  } | null>(null)

  // 点击外部关闭搜索跳板下拉
  useEffect(() => {
    const onDocClick = (e: MouseEvent) => {
      if (searchBoxRef.current && !searchBoxRef.current.contains(e.target as Node)) {
        setJumpOpen(false)
      }
    }
    document.addEventListener('mousedown', onDocClick)
    return () => document.removeEventListener('mousedown', onDocClick)
  }, [])

  // 触发 2 秒卡片脉冲高亮（清理定时避免卸载后触发）
  const scrollTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  useEffect(() => {
    return () => {
      if (scrollTimerRef.current) clearTimeout(scrollTimerRef.current)
      if (pulseTimerRef.current) clearTimeout(pulseTimerRef.current)
    }
  }, [])

  const triggerScrollPulse = (sectionId: string) => {
    if (scrollTimerRef.current) clearTimeout(scrollTimerRef.current)
    if (pulseTimerRef.current) clearTimeout(pulseTimerRef.current)
    setPulseSectionId(null)
    scrollTimerRef.current = setTimeout(() => {
      const el = document.getElementById(sectionId)
      el?.scrollIntoView?.({ behavior: 'smooth', block: 'center' })
      setPulseSectionId(sectionId)
      pulseTimerRef.current = setTimeout(() => setPulseSectionId(null), 2050)
    }, 90)
  }

  // URL 查询参数定位（兼容 ?tab=...&section=... 和旧 ?module=...）
  useEffect(() => {
    const qTab = searchParams.get('tab')
    const qSec = searchParams.get('section')
    const qMod = searchParams.get('module')
    if (qTab && VALID_TABS.has(qTab)) {
      setActiveTab(qTab as SettingTabId)
      if (qSec) triggerScrollPulse(qSec)
      return
    }
    if (qMod && LEGACY_MODULE_TO_SECTION[qMod]) {
      const target = LEGACY_MODULE_TO_SECTION[qMod]
      setActiveTab(target.tab)
      triggerScrollPulse(target.sectionId)
    }
  }, [searchParams])

  const handleTabChange = (nextTab: string) => {
    const tab = nextTab as SettingTabId
    setActiveTab(tab)
    setSearchParams({ tab }, { replace: true })
  }

  const handleJumpSelect = (entry: SettingJumpEntry) => {
    setJumpOpen(false)
    setJumpQuery('')
    if (entry.externalPath) {
      navigate(entry.externalPath)
      return
    }
    setActiveTab(entry.tab)
    setSearchParams({ tab: entry.tab, section: entry.sectionId }, { replace: true })
    if (entry.advancedTab) {
      setAdvancedModal({ open: true, tab: entry.advancedTab })
      return
    }
    if (entry.openModal === 'category') {
      setCategoryModalOpen(true)
      return
    }
    if (entry.openModal === 'filterPk') {
      setFilterPkModalOpen(true)
      return
    }
    if (entry.openModal === 'neolex') {
      setNeolexModalOpen(true)
      return
    }
    triggerScrollPulse(entry.sectionId)
  }

  // ==================== 后端真实数据加载（100% 承接既有端点与水合契约） ====================

  const envQ = useQuery({
    queryKey: ['system', 'env'],
    queryFn: async () => {
      const res = await api.get<{ data?: Record<string, any> } | Record<string, any>>('system/env', {
        reveal: 'all',
      })
      return (res && 'data' in res && res.data ? res.data : res) as Record<string, any>
    },
  })

  const settingsBundleQ = useQuery({
    queryKey: ['system', 'settings-hydration'],
    queryFn: async () => {
      const fetchKey = (key: string) =>
        api
          .get(`system/setting/${encodeURIComponent(key)}`, { reveal: '1' })
          .then(unwrapSettingValue)
          .catch(() => null)
      const [
        downloaders,
        mediaServers,
        storages,
        u115StrmConfig,
        cloud115Config,
        extModelConfig,
        notifications,
        directories,
        customIdentifiers,
        customReleaseGroups,
        wordsSyncSources,
        transferExcludeTags,
        transferExcludeWords,
        structuredFilterProfiles,
        customFilterRules,
        torrentsPriority,
        indexerSites,
        rssSites,
        notificationSwitchs,
        subscribeCategoryRules,
        subscribeBackfillFields,
        siteNetwork,
        mountedLocalDiskDeleteEmptyDirs,
        transferMediaInfoProbe,
        searchStrategy,
        filterSubscribeStrategy,
        searchSourceSetting,
        searchFilterRuleGroups,
        subscribeFilterRuleGroups,
        bestVersionFilterRuleGroups,
        notificationTemplates,
        mediaProxyConfig,
      ] = await Promise.all([
        fetchKey('Downloaders'),
        fetchKey('MediaServers'),
        fetchKey('Storages'),
        fetchKey('U115StrmConfig'),
        fetchKey('Cloud115Config'),
        fetchKey('ExtModelConfig'),
        fetchKey('Notifications'),
        fetchKey('Directories'),
        fetchKey('CustomIdentifiers'),
        fetchKey('CustomReleaseGroups'),
        fetchKey('WordsSyncSources'),
        fetchKey('TransferExcludeTags'),
        fetchKey('TransferExcludeWords'),
        fetchKey('StructuredFilterProfiles'),
        fetchKey('CustomFilterRules'),
        fetchKey('TorrentsPriority'),
        fetchKey('IndexerSites'),
        fetchKey('RssSites'),
        fetchKey('NotificationSwitchs'),
        fetchKey('SubscribeCategoryRules'),
        fetchKey('SubscribeBackfillFields'),
        fetchKey('SiteNetwork'),
        fetchKey('MountedLocalDiskDeleteEmptyDirs'),
        fetchKey('TransferMediaInfoProbe'),
        fetchKey('SearchStrategy'),
        fetchKey('FilterSubscribeStrategy'),
        fetchKey('SEARCH_SOURCE'),
        fetchKey('SearchFilterRuleGroups'),
        fetchKey('SubscribeFilterRuleGroups'),
        fetchKey('BestVersionFilterRuleGroups'),
        fetchKey('NotificationTemplates'),
        api
          .get<{ data?: Record<string, any> } | Record<string, any>>('mediaproxy/config', { reveal: '1' })
          .then(res => (res && typeof res === 'object' && 'data' in res && res.data ? res.data : res))
          .catch(() => null),
      ])
      return {
        downloaders,
        mediaServers,
        storages,
        u115StrmConfig,
        cloud115Config,
        extModelConfig,
        notifications,
        directories,
        customIdentifiers,
        customReleaseGroups,
        wordsSyncSources,
        transferExcludeTags,
        transferExcludeWords,
        structuredFilterProfiles,
        customFilterRules,
        torrentsPriority,
        indexerSites,
        rssSites,
        notificationSwitchs,
        subscribeCategoryRules,
        subscribeBackfillFields,
        siteNetwork,
        mountedLocalDiskDeleteEmptyDirs,
        transferMediaInfoProbe,
        searchStrategy,
        filterSubscribeStrategy,
        searchSourceSetting,
        searchFilterRuleGroups,
        subscribeFilterRuleGroups,
        bestVersionFilterRuleGroups,
        notificationTemplates,
        mediaProxyConfig,
      }
    },
  })

  const sitesQ = useQuery({
    queryKey: ['site', 'list-for-settings'],
    queryFn: async () => {
      const res = await api.get<any>('site').catch(() => [])
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list as Array<{ id: number; name: string; domain?: string; is_active?: boolean; public?: number }>
    },
    enabled: activeTab === 'search' || activeTab === 'subscribe',
  })

  const schedulesQ = useQuery({
    queryKey: ['dashboard', 'schedule'],
    queryFn: async () => {
      const res = await api
        .get<Array<{ id: string; name: string; status: string; next_run: string }>>('dashboard/schedule')
        .catch(() => [])
      return Array.isArray(res) ? res : []
    },
    enabled: activeTab === 'service',
    placeholderData: keepPreviousData,
  })

  const scheduleHistoryQ = useQuery({
    queryKey: ['dashboard', 'schedule', 'history'],
    queryFn: async () => {
      const res = await api.get<any>('dashboard/schedule/history', { limit: 8 }).catch(() => [])
      const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      return list as SchedulerHistoryRow[]
    },
    enabled: activeTab === 'service',
    placeholderData: keepPreviousData,
  })

  const healthModulesQ = useQuery({
    queryKey: ['system', 'modulelist'],
    queryFn: async () => {
      const res = await api
        .get<{ data?: { modules?: SystemHealthModuleMeta[] } | SystemHealthModuleMeta[] } | SystemHealthModuleMeta[]>(
          'system/modulelist',
        )
        .catch(() => null)
      if (!res) return []
      const raw = typeof res === 'object' && 'data' in res ? res.data : res
      if (Array.isArray(raw)) return raw
      if (raw && typeof raw === 'object' && 'modules' in raw && Array.isArray(raw.modules)) return raw.modules
      return []
    },
    enabled: activeTab === 'service',
    staleTime: 60_000,
    placeholderData: keepPreviousData,
  })

  const downloaderStatQ = useQuery({
    queryKey: ['dashboard', 'downloader'],
    queryFn: () =>
      api.get<{ download_speed?: number; upload_speed?: number }>('dashboard/downloader').catch(() => null),
    enabled: activeTab === 'system',
    refetchInterval: activeTab === 'system' ? 5000 : false,
  })

  const storageStatQ = useQuery({
    queryKey: ['dashboard', 'storage'],
    queryFn: () => api.get<StorageStat>('dashboard/storage').catch(() => null),
    enabled: activeTab === 'directory',
  })

  const cloudGuardQ = useQuery({
    queryKey: ['cloud', 'guard'],
    queryFn: async () => {
      const res: any = await api.get('cloud/guard').catch(() => null)
      return (res?.data || res || null) as CloudGuardStatus | null
    },
    enabled: activeTab === 'cloud',
  })

  interface Cloud115UploadPolicyForm {
    non_rapid_strategy: 'direct' | 'delay_then_upload' | 'rapid_only'
    check_instant_upload: boolean
    delay_upload_seconds: number
    instant_check_interval: number
    instant_check_count: number
    small_file_threshold_mb: number
    pre_upload_local_strm: boolean
    max_upload_tasks: number
    upload_retry_count: number
    upload_retry_interval: number
  }

  const [uploadPolicy, setUploadPolicy] = useState<Cloud115UploadPolicyForm>({
    non_rapid_strategy: 'direct',
    check_instant_upload: true,
    delay_upload_seconds: 3600,
    instant_check_interval: 300,
    instant_check_count: 3,
    small_file_threshold_mb: 100,
    pre_upload_local_strm: false,
    max_upload_tasks: 2,
    upload_retry_count: 3,
    upload_retry_interval: 60,
  })

  const uploadPolicyQ = useQuery({
    queryKey: ['cloud115', 'upload-policy'],
    queryFn: async () => {
      const res: any = await api.get('cloud115/upload-policy').catch(() => null)
      return (res?.data || res || null) as Partial<Cloud115UploadPolicyForm> | null
    },
    enabled: activeTab === 'cloud',
  })

  useEffect(() => {
    const d = uploadPolicyQ.data
    if (!d || typeof d !== 'object') return
    setUploadPolicy(prev => ({
      ...prev,
      non_rapid_strategy:
        d.non_rapid_strategy === 'delay_then_upload' || d.non_rapid_strategy === 'rapid_only'
          ? d.non_rapid_strategy
          : 'direct',
      check_instant_upload: typeof d.check_instant_upload === 'boolean' ? d.check_instant_upload : prev.check_instant_upload,
      delay_upload_seconds: typeof d.delay_upload_seconds === 'number' ? d.delay_upload_seconds : prev.delay_upload_seconds,
      instant_check_interval:
        typeof d.instant_check_interval === 'number' ? d.instant_check_interval : prev.instant_check_interval,
      instant_check_count: typeof d.instant_check_count === 'number' ? d.instant_check_count : prev.instant_check_count,
      small_file_threshold_mb:
        typeof d.small_file_threshold_mb === 'number' ? d.small_file_threshold_mb : prev.small_file_threshold_mb,
      pre_upload_local_strm:
        typeof d.pre_upload_local_strm === 'boolean' ? d.pre_upload_local_strm : prev.pre_upload_local_strm,
      max_upload_tasks: typeof d.max_upload_tasks === 'number' ? d.max_upload_tasks : prev.max_upload_tasks,
      upload_retry_count: typeof d.upload_retry_count === 'number' ? d.upload_retry_count : prev.upload_retry_count,
      upload_retry_interval:
        typeof d.upload_retry_interval === 'number' ? d.upload_retry_interval : prev.upload_retry_interval,
    }))
  }, [uploadPolicyQ.data])

  const mediaProxyStatusQ = useQuery({
    queryKey: ['mediaproxy', 'status'],
    queryFn: async () => {
      const [statusRes, metricsRes]: any[] = await Promise.all([
        api.get('mediaproxy/status').catch(() => null),
        api.get('mediaproxy/metrics').catch(() => null),
      ])
      return {
        running: Boolean(statusRes?.data?.running ?? metricsRes?.enabled),
        metrics: metricsRes || null,
      }
    },
    enabled: activeTab === 'cloud',
  })

  // ==================== 6 类实例数组 + 目录数组状态（从水合包同步） ====================

  const [downloaders, setDownloaders] = useState<DownloaderConf[]>([])
  const [mediaServers, setMediaServers] = useState<MediaServerConf[]>([])
  const [storages, setStorages] = useState<StorageConf[]>([])
  const [directories, setDirectories] = useState<TransferDirectoryConf[]>([])
  const [notifications, setNotifications] = useState<NotificationConf[]>([])
  const [filterProfiles, setFilterProfiles] = useState<StructuredFilterProfile[]>([])
  const [customRules, setCustomRules] = useState<CustomFilterRule[]>([])
  const [torrentPriority, setTorrentPriority] = useState<string[]>(['torrent', 'site', 'seeder'])
  const [selectedSearchSites, setSelectedSearchSites] = useState<number[]>([])
  const [selectedRssSites, setSelectedRssSites] = useState<number[]>([])
  const [notifSwitches, setNotifSwitches] = useState<NotificationSwitchItem[]>(DEFAULT_NOTIFICATION_SCENARIOS)
  const [subCategoryRules, setSubCategoryRules] = useState<SubscribeCategoryRule[]>([])
  const [backfillFields, setBackfillFields] = useState<string[]>(['release_group', 'resolution'])
  const [searchFilterRuleGroups, setSearchFilterRuleGroups] = useState<string[]>([])
  const [subscribeFilterRuleGroups, setSubscribeFilterRuleGroups] = useState<string[]>([])
  const [bestVersionFilterRuleGroups, setBestVersionFilterRuleGroups] = useState<string[]>([])
  const [notificationTemplates, setNotificationTemplates] = useState<NotificationTemplatesMap>(() =>
    getDefaultNotificationTemplates(),
  )

  // 常规表单状态（由 hydrateSettingsForm 水合）
  const [cfg, setCfg] = useState<Record<string, any>>({
    // 系统基础
    app_domain: '',
    api_token: '',
    github_token: '',
    // 媒体服全局策略
    emby_refresh_debounce: 30,
    emby_delete_confirm: true,
    plex_local_refresh: true,
    // 站点认证与网络代理
    auth_primary_site: 'audiences',
    auth_backup_site: 'mteam',
    cookiecloud_host: '',
    cookiecloud_key: '',
    cookiecloud_password: '',
    cookiecloud_only_on_invalid: true,
    proxy_host: '',
    sentinel_fail_threshold: 3,
    // TSLM 外置模型网关
    tslm_mode: 'ingest_and_fallback',
    tslm_endpoint: 'http://127.0.0.1:8765',
    tslm_token: '',
    tslm_confidence: 0.85,
    tslm_timeout_ms: 1800,
    // 整理与重命名
    scrap_source: 'themoviedb',
    mounted_delete_empty_dirs: true,
    transfer_mediainfo_probe: false,
    transfer_exclude_words: 'sample,trailer,NCOP,NCED',
    rename_preset: 'standard',
    rename_media_tab: 'movie',
    movie_rename_format: DEFAULT_RENAME_FORMATS.movie,
    tv_rename_format: DEFAULT_RENAME_FORMATS.tv,
    customization_placeholder: '',
    // NeoLex 词表
    custom_identifiers: '',
    custom_release_groups: 'FRDS,ADWeb,HHWEB,ANi,LoliHouse',
    words_sync_sources: '',
    // 搜索 & 下载
    search_source: 'themoviedb',
    search_early_stop: true,
    search_timeout_sec: 25,
    torrent_tag: 'MoviePilot',
    search_resource_pages: 1,
    search_multiple_name: false,
    transfer_exclude_tags: 'keep,保种,seed',
    // 订阅（默认 RSS 轮询）
    subscribe_mode: 'rss',
    subscribe_rss_interval: 30,
    subscribe_search_interval: '24',
    subscribe_search_concurrency: 4,
    subscribe_search_timeout: 45,
    default_sub_rule_group: '默认 4K 洗版',
    best_version_rule_group: '默认 4K 洗版',
    subscribe_search_schedule: true,
    subscribe_local_check: true,
    first_download_backfill: true,
    // 通知时段
    notify_start_time: '00:00',
    notify_end_time: '23:59',
    // 115 与 CloudGuard
    u115_channel_priority: 'cookie_first',
    u115_api_qps: 3,
    u115_downurl_qps: 1,
    cloudguard_cooldown_min: 15,
    // Neo-Warp 302 反代
    neowarp_enabled: true,
    neowarp_port: 8097,
    neowarp_server_type: 'emby',
    neowarp_upstream_server: '',
    neowarp_upstream_url: '',
    redirect_base_url: '',
    neowarp_disable_strm_transcode: true,
    neowarp_block_ffprobe: true,
    neowarp_web_cors_patch: true,
    neowarp_external_player: true,
    neowarp_ip_bucket_mode: 'server_egress',
    neowarp_detail_preheat: true,
    neowarp_lead_seconds: 180,
    neowarp_mediainfo_persist: true,
    neowarp_p2_probe_interval: 30,
    neowarp_image_cache_ttl: 86400,
    neowarp_subtitle_srt_to_ass: true,
    neowarp_ua_mode: 'off',
    neowarp_ua_list: 'Infuse,VidHub,SenPlayer,Emby',
    // STRM 与 LifeEvent
    dir_strm_output: '/media/strm',
    dir_strm_template: '',
    strm_follow_subtitles: true,
    bdmv_main_stream_strm: false,
    lifeevent_interval_sec: 120,
    audit_12libs_cron: '0 4 * * *',
  })

  const [strmOutputPickerOpen, setStrmOutputPickerOpen] = useState(false)
  const setField = (k: string, v: any) => setCfg(prev => ({ ...prev, [k]: v }))

  // 重命名模板实时预览（防抖 300ms 调后端 GET transfer/name 渲染）
  const activeRenameTab: 'movie' | 'tv' = cfg.rename_media_tab === 'tv' ? 'tv' : 'movie'
  const activeRenameFormat =
    activeRenameTab === 'movie' ? String(cfg.movie_rename_format || '') : String(cfg.tv_rename_format || '')
  const [debouncedRenameReq, setDebouncedRenameReq] = useState<{ tab: 'movie' | 'tv'; format: string }>({
    tab: activeRenameTab,
    format: activeRenameFormat,
  })
  useEffect(() => {
    const t = window.setTimeout(() => {
      setDebouncedRenameReq({ tab: activeRenameTab, format: activeRenameFormat })
    }, 300)
    return () => window.clearTimeout(t)
  }, [activeRenameTab, activeRenameFormat])

  const renamePreviewQ = useQuery({
    queryKey: ['transfer', 'name-preview', debouncedRenameReq.tab, debouncedRenameReq.format],
    queryFn: async () => {
      const isMovie = debouncedRenameReq.tab === 'movie'
      const res = await api.get<{
        success?: boolean
        message?: string
        data?: { name?: string }
        name?: string
      }>('transfer/name', {
        filename: isMovie
          ? 'Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.H.265-FRDS.mkv'
          : 'Sousou.no.Frieren.S01E28.2023.1080p.WEB-DL.AAC2.0.H.264-ANi.mkv',
        filetype: isMovie ? '电影' : '电视剧',
        format: debouncedRenameReq.format.trim() || undefined,
      })
      return {
        success: res?.success !== false,
        message: res?.message || '',
        name: res?.data?.name || res?.name || '',
      }
    },
    enabled: activeTab === 'directory',
    retry: false,
  })

  // 水合表单与全量列表
  const hydrated = useMemo(
    () =>
      hydrateSettingsForm({
        env: envQ.data,
        ...(settingsBundleQ.data || {}),
      }),
    [envQ.data, settingsBundleQ.data],
  )

  useEffect(() => {
    const env = envQ.data || {}
    const extraPatch: Record<string, any> = {}
    if (env.APP_DOMAIN) extraPatch.app_domain = String(env.APP_DOMAIN)
    if (env.API_TOKEN) extraPatch.api_token = String(env.API_TOKEN)
    if (env.GITHUB_TOKEN) extraPatch.github_token = String(env.GITHUB_TOKEN)
    if (env.SEARCH_SOURCE) extraPatch.search_source = String(env.SEARCH_SOURCE)
    if (env.SCRAP_SOURCE) extraPatch.scrap_source = String(env.SCRAP_SOURCE)
    if (env.SUBSCRIBE_MODE) extraPatch.subscribe_mode = String(env.SUBSCRIBE_MODE)
    if (env.SUBSCRIBE_RSS_INTERVAL) extraPatch.subscribe_rss_interval = Number(env.SUBSCRIBE_RSS_INTERVAL)
    if (typeof env.MESSAGER_TIME_RANGE === 'string' && env.MESSAGER_TIME_RANGE.includes('-')) {
      const [s, e] = env.MESSAGER_TIME_RANGE.split('-')
      if (s?.trim()) extraPatch.notify_start_time = s.trim()
      if (e?.trim()) extraPatch.notify_end_time = e.trim()
    }
    const mp = settingsBundleQ.data?.mediaProxyConfig
    if (mp && typeof mp === 'object') {
      if (mp.server_type && mp.server_type !== 'plex') extraPatch.neowarp_server_type = mp.server_type
      if (mp.upstream_url) extraPatch.neowarp_upstream_url = mp.upstream_url
      if (mp.server_name) extraPatch.neowarp_upstream_server = mp.server_name
      if (typeof mp.block_ffprobe_on_hit === 'boolean') extraPatch.neowarp_block_ffprobe = mp.block_ffprobe_on_hit
      if (typeof mp.prewarm_on_detail === 'boolean') extraPatch.neowarp_detail_preheat = mp.prewarm_on_detail
      if (typeof mp.modify_base_html_player === 'boolean') extraPatch.neowarp_web_cors_patch = mp.modify_base_html_player
      if (typeof mp.enable_emby_srt_to_ass === 'boolean') extraPatch.neowarp_subtitle_srt_to_ass = mp.enable_emby_srt_to_ass
      if (mp.client_filter_mode) extraPatch.neowarp_ua_mode = mp.client_filter_mode
      if (Array.isArray(mp.client_filter_patterns) && mp.client_filter_patterns.length > 0) {
        extraPatch.neowarp_ua_list = mp.client_filter_patterns.join(',')
      }
      if (typeof mp.listen_addr === 'string' && mp.listen_addr.includes(':')) {
        const port = Number(mp.listen_addr.split(':').pop())
        if (Number.isFinite(port) && port > 0) extraPatch.neowarp_port = port
      }
    }

    if (Object.keys(hydrated.patch).length > 0 || Object.keys(extraPatch).length > 0) {
      setCfg(prev => ({ ...prev, ...hydrated.patch, ...extraPatch }))
    }
  }, [hydrated.patch, envQ.data, settingsBundleQ.data?.mediaProxyConfig])

  useEffect(() => {
    const b = settingsBundleQ.data
    if (!b) return
    setDownloaders(asArray<DownloaderConf>(b.downloaders))
    setMediaServers(asArray<MediaServerConf>(b.mediaServers))
    const rawStorages = asArray<StorageConf>(b.storages)
    setStorages(rawStorages.length > 0 ? rawStorages : [{ name: '本地存储', type: 'local', config: { path: '/media' } }])
    setDirectories(asArray<TransferDirectoryConf>(b.directories))
    setNotifications(asArray<NotificationConf>(b.notifications))
    setFilterProfiles(asArray<StructuredFilterProfile>(b.structuredFilterProfiles))
    setCustomRules(asArray<CustomFilterRule>(b.customFilterRules))
    if (Array.isArray(b.torrentsPriority) && b.torrentsPriority.length > 0) {
      setTorrentPriority(b.torrentsPriority.map(String))
    }
    if (Array.isArray(b.indexerSites)) {
      setSelectedSearchSites(b.indexerSites.map(Number).filter(Number.isFinite))
    }
    if (Array.isArray(b.rssSites)) {
      setSelectedRssSites(b.rssSites.map(Number).filter(Number.isFinite))
    }
    if (Array.isArray(b.notificationSwitchs) && b.notificationSwitchs.length > 0) {
      const switchMap = new Map<string, NotificationSwitchScope>()
      for (const item of b.notificationSwitchs) {
        const mtype = String(item?.mtype || item?.type || '')
        const action = (item?.action || 'all') as NotificationSwitchScope
        if (mtype) switchMap.set(mtype, action)
      }
      setNotifSwitches(
        DEFAULT_NOTIFICATION_SCENARIOS.map(sc => ({
          ...sc,
          action: switchMap.get(sc.mtype) || sc.action,
        })),
      )
    }
    if (Array.isArray(b.subscribeCategoryRules)) {
      setSubCategoryRules(b.subscribeCategoryRules)
    }
    if (Array.isArray(b.subscribeBackfillFields) && b.subscribeBackfillFields.length > 0) {
      setBackfillFields(b.subscribeBackfillFields.map(String))
    }
    if (Array.isArray(hydrated.patch.search_filter_rule_groups)) {
      setSearchFilterRuleGroups(hydrated.patch.search_filter_rule_groups)
    }
    if (Array.isArray(hydrated.patch.subscribe_filter_rule_groups)) {
      setSubscribeFilterRuleGroups(hydrated.patch.subscribe_filter_rule_groups)
    }
    if (Array.isArray(hydrated.patch.best_version_filter_rule_groups)) {
      setBestVersionFilterRuleGroups(hydrated.patch.best_version_filter_rule_groups)
    }
    if (b.notificationTemplates && typeof b.notificationTemplates === 'object') {
      setNotificationTemplates(normalizeNotificationTemplates(b.notificationTemplates))
    }
  }, [settingsBundleQ.data, hydrated.patch])

  // ==================== 统一持久化辅助（调用真实 Go API 热更新） ====================

  const persistSettingKey = async (key: string, payload: unknown, successMsg: string, sectionTag?: string) => {
    if (sectionTag) setSavingSection(sectionTag)
    try {
      const res: any = await api.post(`system/setting/${encodeURIComponent(key)}`, payload)
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || `保存 ${key} 失败`)
        return false
      }
      toast.success(successMsg)
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `保存 ${key} 失败`)
      return false
    } finally {
      if (sectionTag) setSavingSection(null)
    }
  }

  const persistEnvPatch = async (patch: Record<string, any>, successMsg: string, sectionTag?: string) => {
    if (sectionTag) setSavingSection(sectionTag)
    try {
      const res: any = await api.post('system/env', patch)
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || '保存系统参数失败')
        return false
      }
      toast.success(successMsg)
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      return true
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存系统参数失败')
      return false
    } finally {
      if (sectionTag) setSavingSection(null)
    }
  }

  // 通用原生 HTML5 拖拽排序构建器（乐观重排 + 即时落库 + 失败自动回滚）
  const buildDragProps = <T,>(
    group: string,
    index: number,
    list: T[],
    setter: React.Dispatch<React.SetStateAction<T[]>>,
    settingKey: string,
    label: string,
    transform?: (next: T[]) => T[],
  ): CardDragProps => {
    const canDrag = list.length > 1
    return {
      draggable: canDrag,
      isDragging: cardDrag?.group === group && cardDrag.fromIndex === index,
      isDragOver: cardDrag?.group === group && cardDrag.overIndex === index && cardDrag.fromIndex !== index,
      onDragStart: e => {
        if (!canDrag) return
        setCardDrag({ group, fromIndex: index, overIndex: index })
        draggedRecentlyRef.current = true
        e.dataTransfer.effectAllowed = 'move'
        e.dataTransfer.setData('text/plain', `${group}:${index}`)
      },
      onDragOver: e => {
        if (!canDrag || !cardDrag || cardDrag.group !== group) return
        e.preventDefault()
        e.dataTransfer.dropEffect = 'move'
        if (cardDrag.overIndex !== index) {
          setCardDrag(prev => (prev ? { ...prev, overIndex: index } : null))
        }
      },
      onDragLeave: () => {
        if (cardDrag?.group === group && cardDrag.overIndex === index) {
          setCardDrag(prev => (prev ? { ...prev, overIndex: -1 } : null))
        }
      },
      onDrop: e => {
        e.preventDefault()
        const fromIdx = cardDrag?.group === group ? cardDrag.fromIndex : -1
        setCardDrag(null)
        if (!canDrag || fromIdx < 0 || fromIdx === index) return
        const snapshot = [...list]
        const reordered = [...snapshot]
        const [moved] = reordered.splice(fromIdx, 1)
        reordered.splice(index, 0, moved)
        const finalList = transform ? transform(reordered) : reordered
        setter(finalList)
        void persistSettingKey(settingKey, finalList, `${label}排序已保存`).then(ok => {
          if (!ok) {
            setter(snapshot)
          }
        })
      },
      onDragEnd: () => {
        setCardDrag(null)
        setTimeout(() => {
          draggedRecentlyRef.current = false
        }, 120)
      },
    }
  }

  // 多选媒体搜索源解析（兼容旧版逗号串）
  const selectedSearchSources = useMemo(() => {
    const list = String(cfg.search_source || 'themoviedb')
      .split(/[,，]/)
      .map(s => s.trim().toLowerCase())
      .filter(Boolean)
    return list.length > 0 ? Array.from(new Set(list)) : ['themoviedb']
  }, [cfg.search_source])

  const toggleSearchSource = (sourceValue: string) => {
    const exists = selectedSearchSources.includes(sourceValue)
    if (exists) {
      if (selectedSearchSources.length <= 1) {
        toast.info('至少需要保留一个媒体检索数据源')
        return
      }
      setField(
        'search_source',
        selectedSearchSources.filter(v => v !== sourceValue).join(','),
      )
    } else {
      setField('search_source', [...selectedSearchSources, sourceValue].join(','))
    }
  }

  // 下载器 CRUD + 测活
  const handleSaveDownloader = async (next: DownloaderConf) => {
    let nextList = [...downloaders]
    if (next.default) {
      nextList = nextList.map(d => ({ ...d, default: false }))
    }
    if (next.bt_default) {
      nextList = nextList.map(d => ({ ...d, bt_default: false }))
    }
    if (dlModal.index >= 0) {
      nextList[dlModal.index] = next
    } else {
      nextList.push(next)
    }
    const ok = await persistSettingKey('Downloaders', nextList, `已保存下载器 ${next.name}`, 'dl-modal')
    if (ok) {
      setDownloaders(nextList)
      setDlModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteDownloader = async (idx: number) => {
    const target = downloaders[idx]
    const nextList = downloaders.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('Downloaders', nextList, `已删除下载器 ${target?.name || ''}`)
    if (ok) setDownloaders(nextList)
    return ok
  }

  const requestDeleteDownloader = (idx: number) => {
    const target = downloaders[idx]
    setPendingDelete({
      kind: 'downloader',
      index: idx,
      title: '删除下载器',
      description: `确认删除下载器「${target?.name || `#${idx + 1}`}」？删除后将立即生效且无法恢复。`,
    })
  }

  const handleTestDownloader = async (dl: DownloaderConf) => {
    setTestingDlName(dl.name)
    try {
      const res: any = await api.get('download/test', { name: dl.name })
      if (res && typeof res === 'object' && res.success === false) {
        toast.error(res.message || `下载器 ${dl.name} 连接异常`)
        return
      }
      toast.success(res?.message || `下载器 ${dl.name} 连通正常`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : `下载器 ${dl.name} 连接异常`)
    } finally {
      setTestingDlName(null)
    }
  }

  // 媒体服务器 CRUD + 刷新
  const handleSaveMediaServer = async (next: MediaServerConf) => {
    const nextList = [...mediaServers]
    if (msModal.index >= 0) nextList[msModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey('MediaServers', nextList, `已保存媒体服务器 ${next.name}`, 'ms-modal')
    if (ok) {
      setMediaServers(nextList)
      setMsModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteMediaServer = async (idx: number) => {
    const target = mediaServers[idx]
    const nextList = mediaServers.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('MediaServers', nextList, `已删除媒体服务器 ${target?.name || ''}`)
    if (ok) setMediaServers(nextList)
    return ok
  }

  const requestDeleteMediaServer = (idx: number) => {
    const target = mediaServers[idx]
    setPendingDelete({
      kind: 'mediaServer',
      index: idx,
      title: '删除媒体服务器',
      description: `确认删除媒体服务器「${target?.name || `#${idx + 1}`}」？删除后将停止该实例的局部刷新与入库联动。`,
    })
  }

  const handleRefreshMediaServer = async (ms: MediaServerConf) => {
    setRefreshingMsName(ms.name)
    try {
      await api.post('mediaserver/refresh', { name: ms.name })
      toast.success(`已触发 ${ms.name} 媒体库刷新`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '触发刷新失败')
    } finally {
      setRefreshingMsName(null)
    }
  }

  // 存储 CRUD
  const handleSaveStorage = async (next: StorageConf) => {
    const nextList = [...storages]
    if (storageModal.index >= 0) nextList[storageModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey('Storages', nextList, `已保存存储 ${next.name}`, 'storage-modal')
    if (ok) {
      setStorages(nextList)
      setStorageModal({ open: false, index: -1, item: null })
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
      void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
    }
  }

  const handleDeleteStorage = async (idx: number) => {
    const target = storages[idx]
    if (target?.type === 'local') {
      toast.info('本地存储为核心默认存储，不可删除')
      return false
    }
    const nextList = storages.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('Storages', nextList, `已删除存储 ${target?.name || ''}`)
    if (ok) setStorages(nextList)
    return ok
  }

  const requestDeleteStorage = (idx: number) => {
    const target = storages[idx]
    if (target?.type === 'local') {
      toast.info('本地存储为核心默认存储，不可删除')
      return
    }
    setPendingDelete({
      kind: 'storage',
      index: idx,
      title: '删除存储实例',
      description: `确认删除存储「${target?.name || `#${idx + 1}`}」？已关联该存储的整理目录将无法正常读写。`,
    })
  }

  // 目录 CRUD
  const handleSaveDirectoryAt = async (idx: number, nextDir: TransferDirectoryConf) => {
    const nextList = [...directories]
    nextList[idx] = { ...nextDir, priority: idx }
    const ok = await persistSettingKey('Directories', nextList, `已保存目录 ${nextDir.name}`, `dir-${idx}`)
    if (ok) {
      setDirectories(nextList)
      setNewlyAddedDirIdx(null)
    }
  }

  const handleAddDirectory = () => {
    const draft = createDefaultDirectory(directories.length)
    const nextIdx = directories.length
    setDirectories(prev => [...prev, draft])
    setNewlyAddedDirIdx(nextIdx)
  }

  const handleDeleteDirectory = async (idx: number) => {
    const target = directories[idx]
    const nextList = directories.filter((_, i) => i !== idx).map((d, i) => ({ ...d, priority: i }))
    const ok = await persistSettingKey('Directories', nextList, `已删除目录 ${target?.name || ''}`)
    if (ok) setDirectories(nextList)
    return ok
  }

  const requestDeleteDirectory = (idx: number) => {
    const target = directories[idx]
    setPendingDelete({
      kind: 'directory',
      index: idx,
      title: '删除整理目录',
      description: `确认删除目录配置「${target?.name || `目录 #${idx + 1}`}」？此操作仅移除整理规则，不会删除磁盘文件。`,
    })
  }

  // L1-L3 过滤规则组 CRUD
  const handleSaveFilterProfile = async (next: StructuredFilterProfile) => {
    const nextList = [...filterProfiles]
    if (filterModal.index >= 0) nextList[filterModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey(
      'StructuredFilterProfiles',
      nextList,
      `已保存规则组 ${next.name} 并热更新引擎`,
      'filter-modal',
    )
    if (ok) {
      setFilterProfiles(nextList)
      setFilterModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteFilterProfile = async (idx: number) => {
    const target = filterProfiles[idx]
    const nextList = filterProfiles.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('StructuredFilterProfiles', nextList, `已删除规则组 ${target?.name || ''}`)
    if (ok) setFilterProfiles(nextList)
    return ok
  }

  const requestDeleteFilterProfile = (idx: number) => {
    const target = filterProfiles[idx]
    setPendingDelete({
      kind: 'filterProfile',
      index: idx,
      title: '删除过滤规则组',
      description: `确认删除 L1-L3 过滤规则组「${target?.name || `#${idx + 1}`}」？删除后将立即热更新规则引擎且不可恢复。`,
    })
  }

  // 通知渠道 CRUD + 一键测试
  const handleSaveNotification = async (next: NotificationConf) => {
    const nextList = [...notifications]
    if (notifModal.index >= 0) nextList[notifModal.index] = next
    else nextList.push(next)
    const ok = await persistSettingKey('Notifications', nextList, `已保存通知渠道 ${next.name}`, 'notif-modal')
    if (ok) {
      setNotifications(nextList)
      setNotifModal({ open: false, index: -1, item: null })
    }
  }

  const handleDeleteNotification = async (idx: number) => {
    const target = notifications[idx]
    const nextList = notifications.filter((_, i) => i !== idx)
    const ok = await persistSettingKey('Notifications', nextList, `已删除通知渠道 ${target?.name || ''}`)
    if (ok) setNotifications(nextList)
    return ok
  }

  const requestDeleteNotification = (idx: number) => {
    const target = notifications[idx]
    setPendingDelete({
      kind: 'notification',
      index: idx,
      title: '删除通知渠道',
      description: `确认删除通知渠道「${target?.name || `#${idx + 1}`}」？删除后将不再向该渠道推送消息。`,
    })
  }

  const executeConfirmedDelete = async () => {
    if (!pendingDelete) return
    setDeletingConfirm(true)
    try {
      let ok = false
      switch (pendingDelete.kind) {
        case 'downloader':
          ok = await handleDeleteDownloader(pendingDelete.index)
          break
        case 'mediaServer':
          ok = await handleDeleteMediaServer(pendingDelete.index)
          break
        case 'storage':
          ok = await handleDeleteStorage(pendingDelete.index)
          break
        case 'directory':
          ok = await handleDeleteDirectory(pendingDelete.index)
          break
        case 'filterProfile':
          ok = await handleDeleteFilterProfile(pendingDelete.index)
          break
        case 'notification':
          ok = await handleDeleteNotification(pendingDelete.index)
          break
      }
      if (ok) setPendingDelete(null)
    } finally {
      setDeletingConfirm(false)
    }
  }

  const handleTestNotification = async (channel: NotificationConf) => {
    setTestingNotifName(channel.name)
    try {
      const res: any = await api.post('system/notification/test', {
        channel: channel.name,
        title: `MoviePilot 渠道测试 · ${channel.name}`,
        text: '通知渠道连通性校验正常。',
      })
      if (res?.success === false) {
        toast.error(res?.message || '发送测试失败')
      } else {
        toast.success(`已向 ${channel.name} 发送测试通知`)
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '发送测试失败')
    } finally {
      setTestingNotifName(null)
    }
  }

  // 高级设置双栏保存
  const handleSaveAdvanced = async (envPatch: Record<string, any>, scrapingPolicies: Record<string, ScrapingPolicyValue>) => {
    setSavingSection('advanced')
    try {
      const [envRes, scrapRes]: any[] = await Promise.all([
        api.post('system/env', envPatch),
        api.post('system/setting/ScrapingSwitchs', scrapingPolicies),
      ])
      if (envRes?.success === false || scrapRes?.success === false) {
        toast.error(envRes?.message || scrapRes?.message || '保存高级设置失败')
        return
      }
      toast.success('高级设置已保存并热生效')
      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'setting', 'ScrapingSwitchs'] })
      setAdvancedModal(prev => ({ ...prev, open: false }))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存高级设置失败')
    } finally {
      setSavingSection(null)
    }
  }

  // Neo-Warp 配置与启停
  const buildNeoWarpPayload = () => {
    const safeType = cfg.neowarp_server_type === 'jellyfin' ? 'jellyfin' : 'emby'
    return {
      enabled: Boolean(cfg.neowarp_enabled),
      listen_addr: `:${Number(cfg.neowarp_port) || 8097}`,
      server_name: cfg.neowarp_upstream_server || 'Emby',
      server_type: safeType,
      upstream_url: (cfg.neowarp_upstream_url || '').trim(),
      default_storage: 'u115',
      block_ffprobe_on_hit: Boolean(cfg.neowarp_block_ffprobe),
      disable_transcode_for_strm: Boolean(cfg.neowarp_disable_strm_transcode),
      ip_bucket_mode: cfg.neowarp_ip_bucket_mode || 'server_egress',
      prewarm_on_detail: Boolean(cfg.neowarp_detail_preheat),
      prewarm_on_progress: true,
      prewarm_lead_seconds: Number(cfg.neowarp_lead_seconds) || 180,
      modify_base_html_player: Boolean(cfg.neowarp_web_cors_patch),
      enable_emby_srt_to_ass: Boolean(cfg.neowarp_subtitle_srt_to_ass),
      client_filter_mode: cfg.neowarp_ua_mode || 'off',
      client_filter_patterns: String(cfg.neowarp_ua_list || '')
        .split(',')
        .map(s => s.trim())
        .filter(Boolean),
    }
  }

  const handleSaveNeoWarp = async (sectionId: string) => {
    setSavingSection(sectionId)
    try {
      await Promise.all([
        api.post('mediaproxy/config', buildNeoWarpPayload()),
        api.post('system/env', {
          NEOWARP_PORT: Number(cfg.neowarp_port) || 8097,
          REDIRECT_BASE_URL: (cfg.redirect_base_url || '').trim(),
        }),
      ])
      toast.success('Neo-Warp 302 反代配置已保存')
      void queryClient.invalidateQueries({ queryKey: ['mediaproxy'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '保存 Neo-Warp 配置失败')
    } finally {
      setSavingSection(null)
    }
  }

  const toggleNeoWarpMut = useMutation({
    mutationFn: async (start: boolean) => {
      if (start) {
        return api.post<{ success?: boolean; message?: string }>('mediaproxy/start', buildNeoWarpPayload())
      }
      return api.post<{ success?: boolean; message?: string }>('mediaproxy/stop')
    },
    onSuccess: (res, start) => {
      if (res?.success === false) {
        toast.error(res.message || (start ? '启动失败' : '停止失败'))
      } else {
        toast.success(res?.message || (start ? 'Neo-Warp 已启动' : 'Neo-Warp 已停止'))
        void queryClient.invalidateQueries({ queryKey: ['mediaproxy', 'status'] })
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
  })

  // 其它专项 Mutation（TSLM 探活 / 定时任务运行 / 115 扫码 / LifeEvent 同步）
  const probeTslmMut = useMutation({
    mutationFn: async () => {
      const t0 = performance.now()
      const res: any = await api.post('system/tslm/probe', {
        endpoint: cfg.tslm_endpoint,
        token: cfg.tslm_token,
      })
      const d = res?.data || res || {}
      return {
        ok: res?.ok !== false && d?.ok !== false,
        model_hash: res?.model_hash || d?.model_hash || 'tslm-v2',
        version: res?.version || d?.version || 'v2',
        latency_ms: performance.now() - t0,
      }
    },
    onSuccess: res => {
      setTslmProbeResult(res)
      if (res.ok) toast.success(`TSLM 网关连通正常（${res.version} · ${Math.round(res.latency_ms || 0)}ms）`)
      else toast.error('TSLM 网关探测未通过')
    },
    onError: err => {
      setTslmProbeResult({ ok: false })
      toast.error(err instanceof Error ? err.message : '探活失败，已回退内置 NeoLex')
    },
  })

  const runSchedulerMut = useMutation({
    mutationFn: (job: { id: string; name?: string }) => api.get('system/runscheduler', { jobid: job.id }),
    onMutate: job => setRunningJobId(job.id),
    onSuccess: (_, job) => {
      toast.success(`已触发定时任务：${job.name || job.id}`)
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'schedule'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'schedule', 'history'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发失败'),
    onSettled: () => setRunningJobId(null),
  })

  const runSingleModuleCheck = async (mod: SystemHealthModuleMeta) => {
    setModuleCheckMap(prev => ({
      ...prev,
      [mod.id]: { status: 'checking', message: '检测中...' },
    }))
    try {
      const res = await api.get<{
        success?: boolean
        message?: string
        data?: { ok?: boolean; latency_ms?: number; message?: string }
      }>(`system/moduletest/${encodeURIComponent(mod.id)}`)
      const ok = typeof res?.data?.ok === 'boolean' ? res.data.ok : Boolean(res?.success)
      const latencyMs = typeof res?.data?.latency_ms === 'number' ? res.data.latency_ms : undefined
      const message = res?.data?.message || res?.message || (ok ? '连接正常' : '自检未通过')
      setModuleCheckMap(prev => ({
        ...prev,
        [mod.id]: { status: ok ? 'ok' : 'error', message, latencyMs },
      }))
      return ok
    } catch (err) {
      setModuleCheckMap(prev => ({
        ...prev,
        [mod.id]: { status: 'error', message: err instanceof Error ? err.message : '探测失败' },
      }))
      return false
    }
  }

  const runAllModuleChecks = async () => {
    const gen = ++healthRunGenRef.current
    setCheckingAllModules(true)
    try {
      let mods = healthModulesQ.data || []
      if (mods.length === 0) {
        const refreshed = await healthModulesQ.refetch()
        mods = refreshed.data || []
      }
      if (mods.length === 0) {
        await api.get('system/ping')
        toast.success('系统基础连通正常')
        return
      }
      let okCount = 0
      for (const mod of mods) {
        if (gen !== healthRunGenRef.current) return
        const ok = await runSingleModuleCheck(mod)
        if (ok) okCount += 1
      }
      if (gen === healthRunGenRef.current) {
        if (okCount === mods.length) toast.success(`全部 ${mods.length} 项模块自检通过`)
        else toast.info(`自检完成：正常 ${okCount}/${mods.length}`)
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '系统自检异常')
    } finally {
      if (gen === healthRunGenRef.current) setCheckingAllModules(false)
    }
  }

  const toggleFirstDownloadBackfill = async (enabled: boolean) => {
    setField('first_download_backfill', enabled)
    const primarySubGroup = subscribeFilterRuleGroups[0] || cfg.default_sub_rule_group || ''
    const primaryBestGroup = bestVersionFilterRuleGroups[0] || cfg.best_version_rule_group || ''
    const searchIntervalNum = Number(cfg.subscribe_search_interval)
    const normalizedSearchInterval = Number.isFinite(searchIntervalNum) && searchIntervalNum >= 0 ? searchIntervalNum : 24
    await persistSettingKey(
      'FilterSubscribeStrategy',
      {
        subscribe_mode: cfg.subscribe_mode,
        subscribe_rss_interval: Number(cfg.subscribe_rss_interval) || 30,
        subscribe_search_interval: normalizedSearchInterval,
        subscribe_search_concurrency: Number(cfg.subscribe_search_concurrency) || 4,
        subscribe_search_timeout: Number(cfg.subscribe_search_timeout) || 45,
        default_sub_rule_group: primarySubGroup,
        best_version_rule_group: primaryBestGroup,
        subscribe_search_schedule: normalizedSearchInterval > 0,
        subscribe_local_check: Boolean(cfg.subscribe_local_check),
        first_download_backfill: enabled,
      },
      enabled ? '已开启首次下载自动回填' : '已关闭首次下载自动回填',
    )
  }

  const open115QrModal = (mode: Cloud115QrMode) => {
    setCloud115QrModal({ open: true, mode })
  }

  const generateRandomApiToken = () => {
    const chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789'
    const bytes = new Uint8Array(24)
    if (typeof crypto !== 'undefined' && crypto.getRandomValues) {
      crypto.getRandomValues(bytes)
    } else {
      for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256)
    }
    const token = Array.from(bytes, b => chars[b % chars.length]).join('')
    setField('api_token', token)
    toast.info('已生成新 API Token，请点击保存生效')
  }

  // 搜索跳板命中结果
  const jumpHits = useMemo(() => searchSettingJumpEntries(jumpQuery), [jumpQuery])

  // HeaderTab 7 分组配置
  const headerTabItems: HeaderTabItem[] = useMemo(
    () =>
      SETTING_TABS.map(t => ({
        value: t.id,
        label: t.label,
        icon: TAB_ICONS[t.id],
      })),
    [],
  )

  // 可用于 Neo-Warp 上游的 Emby / Jellyfin 实例（硬红线过滤 Plex）
  const warpEligibleServers = useMemo(
    () => mediaServers.filter(ms => ['emby', 'jellyfin'].includes(String(ms.type || '').toLowerCase())),
    [mediaServers],
  )

  const ruleGroupNames = useMemo(() => filterProfiles.map(p => p.name).filter(Boolean), [filterProfiles])

  // 全局配置搜索跳板框（挂载于 HeaderTab 右侧 append，高 32px）
  const searchJumpAppend = (
    <div ref={searchBoxRef} className="relative w-44 sm:w-60">
      <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
      <input
        type="text"
        value={jumpQuery}
        onFocus={() => setJumpOpen(true)}
        onChange={e => {
          setJumpQuery(e.target.value)
          setJumpOpen(true)
        }}
        placeholder="搜索配置项或 Env 键..."
        aria-label="全局配置搜索跳板"
        className="h-8 w-full rounded-lg bg-[var(--surface-recessed)] hover:bg-[var(--tile-hover-bg)] focus:bg-[var(--bg-surface)] border border-transparent focus:border-[var(--accent-primary)] pl-8 pr-7 text-xs text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] outline-none transition-colors"
      />
      {jumpQuery && (
        <button
          type="button"
          onClick={() => {
            setJumpQuery('')
            setJumpOpen(false)
          }}
          aria-label="清空配置搜索"
          className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      )}

      {jumpOpen && jumpQuery.trim().length > 0 && (
        <div className="absolute right-0 top-9.5 z-[var(--z-popover)] w-[min(92vw,380px)] rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] overflow-hidden">
          {jumpHits.length === 0 ? (
            <div className="px-4 py-6 text-center text-xs text-[var(--fg-muted)]">未匹配到配置项或环境变量</div>
          ) : (
            <div className="max-h-80 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
              {jumpHits.map(entry => (
                <button
                  key={entry.id}
                  type="button"
                  onClick={() => handleJumpSelect(entry)}
                  className="w-full px-3.5 py-2.5 text-left hover:bg-[var(--tile-hover-bg)] transition-colors flex items-start justify-between gap-3 cursor-pointer"
                >
                  <div className="min-w-0">
                    <div className="text-[12.5px] font-medium text-[var(--fg-primary)] truncate">{entry.title}</div>
                    <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate">{entry.subtitle}</div>
                    {entry.envKeys.length > 0 && (
                      <div className="mt-1 flex flex-wrap gap-1">
                        {entry.envKeys.slice(0, 3).map(k => (
                          <span
                            key={k}
                            className="px-1.5 py-0.2 rounded bg-[var(--tile-bg)] font-mono text-[10px] text-[var(--fg-secondary)]"
                          >
                            {k}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                  <Badge tone={entry.advancedTab ? 'accent' : 'neutral'} className="shrink-0 mt-0.5">
                    {entry.advancedTab ? '高级设置' : TAB_LABELS[entry.tab]}
                  </Badge>
                </button>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )

  return (
    <div className="space-y-4 pb-6">
      {/* 1:1 吸顶顶栏 HeaderTab + 右侧全局配置搜索跳板 */}
      <HeaderTab items={headerTabItems} value={activeTab} onChange={handleTabChange} append={searchJumpAppend} />

      {/* ==================== Tab 1: 系统 ==================== */}
      {activeTab === 'system' && (
        <div className="space-y-4">
          {/* 基础设置卡（头右并排：高级设置 + 保存） */}
          <SettingSectionCard
            id="sec-system-basic"
            icon={<Server />}
            tone="accent"
            title="基础设置"
            highlighted={pulseSectionId === 'sec-system-basic'}
            actions={
              <>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => setAdvancedModal({ open: true, tab: 'system' })}
                >
                  <SlidersHorizontal className="h-3.5 w-3.5" /> 高级设置
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-system-basic'}
                  onClick={() =>
                    persistEnvPatch(
                      {
                        APP_DOMAIN: cfg.app_domain,
                        API_TOKEN: cfg.api_token,
                        GITHUB_TOKEN: cfg.github_token,
                      },
                      '基础设置已保存并热生效',
                      'sec-system-basic',
                    )
                  }
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
              <div>
                <Label>站点访问域名</Label>
                <div className="relative">
                  <Globe className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <Input
                    value={cfg.app_domain}
                    onChange={e => setField('app_domain', e.target.value)}
                    placeholder="https://mp.example.com"
                    className="pl-8 font-mono text-xs mp-privacy"
                  />
                </div>
              </div>
              <div>
                <Label>API Token</Label>
                <div className="relative">
                  <KeyRound className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <Input
                    value={cfg.api_token || ''}
                    onChange={e => setField('api_token', e.target.value)}
                    placeholder="不少于 16 位字符"
                    className="pl-8 pr-16 font-mono text-xs mp-privacy"
                  />
                  <div className="absolute right-1.5 top-1/2 -translate-y-1/2 flex items-center gap-0.5">
                    <button
                      type="button"
                      title="重新生成随机 Token"
                      aria-label="重新生成随机 Token"
                      onClick={generateRandomApiToken}
                      className="h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                    >
                      <RefreshCw className="h-3.5 w-3.5" />
                    </button>
                    <button
                      type="button"
                      title="复制 API Token"
                      aria-label="复制 API Token"
                      onClick={() => {
                        if (cfg.api_token) {
                          void navigator.clipboard?.writeText(cfg.api_token)
                          toast.info('已复制到剪贴板')
                        }
                      }}
                      className="h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>
              </div>
              <div>
                <Label>GitHub Token</Label>
                <div className="relative">
                  <KeyRound className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <Input
                    value={cfg.github_token || ''}
                    onChange={e => setField('github_token', e.target.value)}
                    placeholder="ghp_...（可选）"
                    className="pl-8 pr-8 font-mono text-xs mp-privacy"
                  />
                  {cfg.github_token && (
                    <button
                      type="button"
                      title="复制 GitHub Token"
                      aria-label="复制 GitHub Token"
                      onClick={() => {
                        void navigator.clipboard?.writeText(cfg.github_token)
                        toast.info('已复制到剪贴板')
                      }}
                      className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
            </div>
          </SettingSectionCard>

          {/* 下载器实例卡片网格 */}
          <SettingSectionCard
            id="sec-system-downloaders"
            icon={<Download />}
            tone="info"
            title="下载器"
            count={downloaders.length}
            highlighted={pulseSectionId === 'sec-system-downloaders'}
            actions={
              <Button
                size="sm"
                variant="secondary"
                onClick={() =>
                  setDlModal({ open: true, index: -1, item: createDefaultDownloader('qbittorrent', downloaders.length) })
                }
              >
                <Plus className="h-3.5 w-3.5" /> 添加下载器
              </Button>
            }
          >
            <ProgressiveGrid minItemWidth={256} gap={12}>
              {downloaders.map((dl, idx) => (
                <DownloaderCard
                  key={`${dl.name}-${idx}`}
                  downloader={dl}
                  stats={dl.default ? downloaderStatQ.data || undefined : undefined}
                  testing={testingDlName === dl.name}
                  dragProps={buildDragProps('downloaders', idx, downloaders, setDownloaders, 'Downloaders', '下载器')}
                  onEdit={() => {
                    if (draggedRecentlyRef.current) return
                    setDlModal({ open: true, index: idx, item: dl })
                  }}
                  onTest={() => handleTestDownloader(dl)}
                  onDelete={() => requestDeleteDownloader(idx)}
                />
              ))}
              <AddInstanceCard
                label="添加下载器"
                hint="qB / TR / rTorrent"
                onClick={() =>
                  setDlModal({ open: true, index: -1, item: createDefaultDownloader('qbittorrent', downloaders.length) })
                }
              />
            </ProgressiveGrid>
          </SettingSectionCard>

          {/* 媒体服务器实例卡片网格 */}
          <SettingSectionCard
            id="sec-system-mediaservers"
            icon={<Tv />}
            tone="ok"
            title="媒体服务器"
            count={mediaServers.length}
            highlighted={pulseSectionId === 'sec-system-mediaservers'}
            actions={
              <>
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() =>
                    setMsModal({ open: true, index: -1, item: createDefaultMediaServer('emby', mediaServers.length) })
                  }
                >
                  <Plus className="h-3.5 w-3.5" /> 添加媒体服务器
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-system-mediaservers'}
                  onClick={() =>
                    persistEnvPatch(
                      {
                        EMBY_REFRESH_DEBOUNCE_SEC: Number(cfg.emby_refresh_debounce) || 30,
                        EMBY_DELETE_CONFIRM_ENABLED: Boolean(cfg.emby_delete_confirm),
                        PLEX_LOCAL_REFRESH: Boolean(cfg.plex_local_refresh),
                        plex_local_refresh: Boolean(cfg.plex_local_refresh),
                      },
                      '媒体服务器刷新与确认策略已保存',
                      'sec-system-mediaservers',
                    )
                  }
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-4">
              <ProgressiveGrid minItemWidth={256} gap={12}>
                {mediaServers.map((ms, idx) => (
                  <MediaServerCard
                    key={`${ms.name}-${idx}`}
                    server={ms}
                    refreshing={refreshingMsName === ms.name}
                    dragProps={buildDragProps('mediaServers', idx, mediaServers, setMediaServers, 'MediaServers', '媒体服务器')}
                    onEdit={() => {
                      if (draggedRecentlyRef.current) return
                      setMsModal({ open: true, index: idx, item: ms })
                    }}
                    onRefresh={() => handleRefreshMediaServer(ms)}
                    onDelete={() => requestDeleteMediaServer(idx)}
                  />
                ))}
                <AddInstanceCard
                  label="添加媒体服务器"
                  hint="Emby / Jellyfin / Plex"
                  onClick={() =>
                    setMsModal({ open: true, index: -1, item: createDefaultMediaServer('emby', mediaServers.length) })
                  }
                />
              </ProgressiveGrid>

              <div className="grid grid-cols-1 md:grid-cols-3 gap-3 items-end pt-1">
                <div>
                  <Label>局部刷新防抖窗口</Label>
                  <NumberInput
                    min={0}
                    unit="秒"
                    value={cfg.emby_refresh_debounce}
                    onValueChange={v => setField('emby_refresh_debounce', v)}
                  />
                </div>
                <SettingSwitchTile
                  label="Emby 删片二次确认"
                  checked={Boolean(cfg.emby_delete_confirm)}
                  onCheckedChange={v => setField('emby_delete_confirm', v)}
                />
                <SettingSwitchTile
                  label="Plex 精准局部刷新"
                  checked={Boolean(cfg.plex_local_refresh)}
                  onCheckedChange={v => setField('plex_local_refresh', v)}
                />
              </div>
            </div>
          </SettingSectionCard>

          {/* AI / 外置 TSLM 模型网关 */}
          <SettingSectionCard
            id="sec-system-tslm"
            icon={<Bot />}
            tone="accent"
            title="外置识别模型网关 (TSLM)"
            highlighted={pulseSectionId === 'sec-system-tslm'}
            actions={
              <>
                <Button size="sm" variant="secondary" loading={probeTslmMut.isPending} onClick={() => probeTslmMut.mutate()}>
                  <Activity className="h-3.5 w-3.5" /> 连通探活
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-system-tslm'}
                  onClick={() =>
                    persistSettingKey(
                      'ExtModelConfig',
                      {
                        mode: cfg.tslm_mode,
                        endpoint: cfg.tslm_endpoint,
                        token: cfg.tslm_token,
                        confidence_threshold: Number(cfg.tslm_confidence) || 0.85,
                        timeout_ms: Number(cfg.tslm_timeout_ms) || 1800,
                      },
                      '外置 TSLM 网关配置已保存',
                      'sec-system-tslm',
                    )
                  }
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-3.5">
              <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4">
                <div>
                  <Label>网关地址</Label>
                  <Input
                    value={cfg.tslm_endpoint}
                    onChange={e => setField('tslm_endpoint', e.target.value)}
                    placeholder="http://127.0.0.1:8765"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>访问令牌</Label>
                  <SecretInput value={cfg.tslm_token} onChange={v => setField('tslm_token', v)} />
                </div>
                <div>
                  <Label>协同模式</Label>
                  <Select
                    value={cfg.tslm_mode}
                    onValueChange={v => setField('tslm_mode', v)}
                    options={[
                      { value: 'off', label: '关闭（仅内置 NeoLex）' },
                      { value: 'ingest_and_fallback', label: '低置信兜底（默认）' },
                      { value: 'batch_all', label: '搜索批量识别' },
                      { value: 'prefer_model', label: '外置模型优先' },
                      { value: 'shadow_compare', label: '影子对比' },
                    ]}
                  />
                </div>
                <div>
                  <Label>低置信兜底阈值</Label>
                  <NumberInput
                    step={0.05}
                    min={0}
                    max={1}
                    value={cfg.tslm_confidence}
                    onValueChange={v => setField('tslm_confidence', v)}
                  />
                </div>
              </div>
              {tslmProbeResult && (
                <div className="mp-well px-3.5 py-2 flex items-center gap-2 text-xs">
                  <StatusDot status={tslmProbeResult.ok ? 'ok' : 'err'} />
                  <span className={tslmProbeResult.ok ? 'text-[var(--fg-primary)]' : 'text-[var(--status-err)]'}>
                    {tslmProbeResult.ok
                      ? `已连通 ${tslmProbeResult.version} · ${tslmProbeResult.model_hash} (${Math.round(tslmProbeResult.latency_ms || 0)}ms)`
                      : '探活失败，已回退内置 NeoLex'}
                  </span>
                </div>
              )}
            </div>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 2: 存储 & 目录 ==================== */}
      {activeTab === 'directory' && (
        <div className="space-y-4">
          {/* 存储实例卡片网格 */}
          <SettingSectionCard
            id="sec-dir-storage"
            icon={<HardDrive />}
            tone="info"
            title="存储实例"
            count={storages.length}
            highlighted={pulseSectionId === 'sec-dir-storage'}
            actions={
              <Button
                size="sm"
                variant="secondary"
                onClick={() =>
                  setStorageModal({ open: true, index: -1, item: createDefaultStorage('u115', storages.length) })
                }
              >
                <Plus className="h-3.5 w-3.5" /> 添加存储
              </Button>
            }
          >
            <ProgressiveGrid minItemWidth={256} gap={12}>
              {storages.map((st, idx) => {
                const stType = String(st.type || 'local').toLowerCase()
                const usage =
                  stType === 'local' && storageStatQ.data?.total_storage
                    ? { total: storageStatQ.data.total_storage, used: storageStatQ.data.used_storage }
                    : stType === 'u115' && storageStatQ.data?.cloud115_total
                      ? { total: storageStatQ.data.cloud115_total, used: storageStatQ.data.cloud115_used }
                      : undefined
                return (
                  <StorageCard
                    key={`${st.name}-${idx}`}
                    storage={st}
                    usage={usage}
                    account={stType === 'u115' ? storageStatQ.data?.cloud115_account : undefined}
                    dragProps={buildDragProps('storages', idx, storages, setStorages, 'Storages', '存储')}
                    onEdit={() => {
                      if (draggedRecentlyRef.current) return
                      setStorageModal({ open: true, index: idx, item: st })
                    }}
                    onDelete={() => requestDeleteStorage(idx)}
                  />
                )
              })}
              <AddInstanceCard
                label="添加存储"
                hint="115 / 阿里云盘 / OpenList / Rclone / SMB"
                onClick={() =>
                  setStorageModal({ open: true, index: -1, item: createDefaultStorage('u115', storages.length) })
                }
              />
            </ProgressiveGrid>
          </SettingSectionCard>

          {/* 折叠展开式目录配置列表 + 二级分类按钮（已移除重复的整理排除关键词） */}
          <SettingSectionCard
            id="sec-dir-list"
            icon={<FolderCog />}
            tone="accent"
            title="目录整理流水线"
            count={directories.length}
            highlighted={pulseSectionId === 'sec-dir-list'}
            actions={
              <>
                <Button size="sm" variant="secondary" onClick={() => setCategoryModalOpen(true)}>
                  <FileCode2 className="h-3.5 w-3.5" /> 二级分类
                </Button>
                <Button size="sm" variant="primary" onClick={handleAddDirectory}>
                  <Plus className="h-3.5 w-3.5" /> 添加目录
                </Button>
              </>
            }
          >
            {directories.length === 0 ? (
              <div className="mp-well px-4 py-8 text-center space-y-2">
                <div className="text-xs font-medium text-[var(--fg-primary)]">尚未配置整理目录</div>
                <Button size="xs" variant="secondary" onClick={handleAddDirectory}>
                  <Plus className="h-3 w-3" /> 新建目录
                </Button>
              </div>
            ) : (
              <div className="space-y-2.5">
                {directories.map((dir, idx) => (
                  <DirectoryCard
                    key={`${dir.name || 'dir'}-${idx}`}
                    directory={dir}
                    index={idx}
                    storages={storages}
                    defaultExpanded={newlyAddedDirIdx === idx}
                    saving={savingSection === `dir-${idx}`}
                    dragProps={buildDragProps(
                      'directories',
                      idx,
                      directories,
                      setDirectories,
                      'Directories',
                      '整理目录',
                      next => next.map((d, i) => ({ ...d, priority: i })),
                    )}
                    onSave={next => handleSaveDirectoryAt(idx, next)}
                    onDelete={() => requestDeleteDirectory(idx)}
                  />
                ))}
              </div>
            )}
          </SettingSectionCard>

          {/* 刮削与重命名模板（可视化积木 + 源码双模 + 实时面包屑预览） */}
          <SettingSectionCard
            id="sec-dir-organize"
            icon={<FileCode2 />}
            tone="ok"
            title="刮削与重命名模板"
            highlighted={pulseSectionId === 'sec-dir-organize'}
            actions={
              <>
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => setAdvancedModal({ open: true, tab: 'media' })}
                >
                  <SlidersHorizontal className="h-3.5 w-3.5" /> 刮削策略
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-dir-organize'}
                  onClick={async () => {
                    setSavingSection('sec-dir-organize')
                    try {
                      await Promise.all([
                        api.post('system/env', {
                          SCRAP_SOURCE: cfg.scrap_source,
                          MOVIE_RENAME_FORMAT: cfg.movie_rename_format,
                          TV_RENAME_FORMAT: cfg.tv_rename_format,
                          CUSTOMIZATION_PLACEHOLDER: cfg.customization_placeholder,
                        }),
                        api.post('system/setting/MountedLocalDiskDeleteEmptyDirs', Boolean(cfg.mounted_delete_empty_dirs)),
                        api.post('system/setting/TransferMediaInfoProbe', Boolean(cfg.transfer_mediainfo_probe)),
                      ])
                      toast.success('刮削与重命名模板已保存并热生效')
                      void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
                    } catch (err) {
                      toast.error(err instanceof Error ? err.message : '保存失败')
                    } finally {
                      setSavingSection(null)
                    }
                  }}
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-4">
              <div className="grid grid-cols-1 md:grid-cols-3 gap-3 items-end">
                <div>
                  <Label>刮削数据源</Label>
                  <Select
                    value={cfg.scrap_source}
                    onValueChange={v => setField('scrap_source', v)}
                    options={[
                      { value: 'themoviedb', label: 'TheMovieDb' },
                      { value: 'douban', label: '豆瓣' },
                      { value: 'bangumi', label: 'Bangumi' },
                      { value: 'anilist', label: 'AniList' },
                    ]}
                  />
                </div>
                <SettingSwitchTile
                  label="挂载盘自动清理空目录"
                  checked={Boolean(cfg.mounted_delete_empty_dirs)}
                  onCheckedChange={v => setField('mounted_delete_empty_dirs', v)}
                />
                <SettingSwitchTile
                  label="缺参按需 MediaInfo 探测"
                  checked={Boolean(cfg.transfer_mediainfo_probe)}
                  onCheckedChange={v => setField('transfer_mediainfo_probe', v)}
                />
              </div>

              <div className="pt-2 border-t border-[var(--mp-hairline)]">
                <RenameFormatEditor
                  mediaType={activeRenameTab}
                  onMediaTypeChange={tab => setField('rename_media_tab', tab)}
                  value={activeRenameFormat}
                  onChange={next =>
                    setField(activeRenameTab === 'tv' ? 'tv_rename_format' : 'movie_rename_format', next)
                  }
                  serverPreview={{
                    loading: renamePreviewQ.isFetching,
                    error:
                      renamePreviewQ.data?.success === false
                        ? renamePreviewQ.data.message || 'Jinja2 模板语法有误'
                        : undefined,
                    name: renamePreviewQ.data?.name,
                  }}
                />
              </div>
            </div>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 3: 规则 ==================== */}
      {activeTab === 'rule' && (
        <div className="space-y-4">
          {/* 统一的 L1-L3 过滤规则组主工作台（含内置正则/制作组/体积门槛，无重复自定义规则区） */}
          <SettingSectionCard
            id="sec-rule-groups"
            icon={<SlidersHorizontal />}
            tone="accent"
            title="过滤规则组"
            count={filterProfiles.length}
            highlighted={pulseSectionId === 'sec-rule-groups'}
            actions={
              <>
                <Button size="sm" variant="ghost" onClick={() => setNeolexModalOpen(true)}>
                  <Sparkles className="h-3.5 w-3.5" /> 识别沙盒
                </Button>
                <Button size="sm" variant="ghost" onClick={() => setFilterPkModalOpen(true)}>
                  <Swords className="h-3.5 w-3.5" /> PK 模拟
                </Button>
                <span aria-hidden="true" className="hidden sm:inline-block h-4 w-px bg-[var(--border-subtle)] mx-0.5" />
                <Button
                  size="sm"
                  variant="ghost"
                  onClick={() => setRuleShareModal({ open: true, mode: 'import' })}
                >
                  <Upload className="h-3.5 w-3.5" /> 导入
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  disabled={filterProfiles.length === 0 && customRules.length === 0}
                  onClick={() => setRuleShareModal({ open: true, mode: 'export' })}
                >
                  <Share2 className="h-3.5 w-3.5" /> 导出
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  onClick={() =>
                    setFilterModal({
                      open: true,
                      index: -1,
                      item: createDefaultFilterProfile(filterProfiles.length),
                    })
                  }
                >
                  <Plus className="h-3.5 w-3.5" /> 新建规则组
                </Button>
              </>
            }
          >
            <ProgressiveGrid minItemWidth={272} gap={12}>
              {filterProfiles.map((prof, idx) => (
                <FilterRuleGroupCard
                  key={`${prof.name}-${idx}`}
                  profile={prof}
                  dragProps={buildDragProps(
                    'filterProfiles',
                    idx,
                    filterProfiles,
                    setFilterProfiles,
                    'StructuredFilterProfiles',
                    '过滤规则组',
                  )}
                  onEdit={() => {
                    if (draggedRecentlyRef.current) return
                    setFilterModal({ open: true, index: idx, item: prof })
                  }}
                  onDelete={() => requestDeleteFilterProfile(idx)}
                />
              ))}
              <AddInstanceCard
                label="新建规则组"
                hint="硬门槛 · 品质分档 · 特征加权"
                onClick={() =>
                  setFilterModal({
                    open: true,
                    index: -1,
                    item: createDefaultFilterProfile(filterProfiles.length),
                  })
                }
              />
            </ProgressiveGrid>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 4: 搜索 & 下载 ==================== */}
      {activeTab === 'search' && (
        <div className="space-y-4">
          <SettingSectionCard
            id="sec-search-basic"
            icon={<Search />}
            tone="accent"
            title="搜索与下载策略"
            highlighted={pulseSectionId === 'sec-search-basic'}
            actions={
              <Button
                size="sm"
                variant="primary"
                loading={savingSection === 'sec-search-basic'}
                onClick={async () => {
                  setSavingSection('sec-search-basic')
                  try {
                    const sourceCsv = selectedSearchSources.join(',')
                    await Promise.all([
                      api.post('system/env', {
                        SEARCH_SOURCE: sourceCsv,
                        TORRENT_TAG: String(cfg.torrent_tag || '').trim(),
                        SEARCH_RESOURCE_PAGES: Math.max(1, Number(cfg.search_resource_pages) || 1),
                        SEARCH_MULTIPLE_NAME: Boolean(cfg.search_multiple_name),
                      }),
                      api.post('system/setting/SEARCH_SOURCE', sourceCsv),
                      api.post('system/setting/SearchFilterRuleGroups', searchFilterRuleGroups),
                      api.post(
                        'system/setting/TransferExcludeTags',
                        String(cfg.transfer_exclude_tags || '')
                          .split(',')
                          .map(s => s.trim())
                          .filter(Boolean),
                      ),
                      api.post('system/setting/TorrentsPriority', torrentPriority),
                      api.post('system/setting/SearchStrategy', {
                        search_early_stop: Boolean(cfg.search_early_stop),
                        search_timeout_sec: Number(cfg.search_timeout_sec) || 25,
                      }),
                    ])
                    toast.success('搜索与下载策略已保存')
                    void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
                    void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
                  } catch (err) {
                    toast.error(err instanceof Error ? err.message : '保存失败')
                  } finally {
                    setSavingSection(null)
                  }
                }}
              >
                <Save className="h-3.5 w-3.5" /> 保存
              </Button>
            }
          >
            <div className="space-y-4">
              {/* 多选媒体数据源芯片（含 AniList） */}
              <div className="space-y-2">
                <Label>媒体检索数据源</Label>
                <div className="flex flex-wrap gap-2">
                  {SEARCH_SOURCE_OPTIONS.map(opt => {
                    const idx = selectedSearchSources.indexOf(opt.value)
                    const active = idx >= 0
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => toggleSearchSource(opt.value)}
                        title={opt.desc}
                        className={cn(
                          'mp-tile px-3 py-2 text-xs font-medium inline-flex items-center gap-2 cursor-pointer',
                          active && 'is-selected text-[var(--accent-primary)]',
                        )}
                      >
                        <span
                          className={cn(
                            'h-4 w-4 rounded text-[10px] font-mono inline-flex items-center justify-center shrink-0 transition-colors',
                            active
                              ? 'bg-[var(--accent-primary)] text-white'
                              : 'border border-[var(--border-strong)] text-transparent',
                          )}
                        >
                          {active ? idx + 1 : '0'}
                        </span>
                        <span>{opt.label}</span>
                      </button>
                    )
                  })}
                </div>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4">
                <div>
                  <Label>单站搜索超时</Label>
                  <NumberInput
                    min={5}
                    unit="秒"
                    value={cfg.search_timeout_sec}
                    onValueChange={v => setField('search_timeout_sec', v)}
                  />
                </div>
                <div>
                  <Label>单站检索页数</Label>
                  <NumberInput
                    min={1}
                    max={20}
                    unit="页"
                    value={cfg.search_resource_pages}
                    onValueChange={v => setField('search_resource_pages', v)}
                  />
                </div>
                <div>
                  <Label>种子自动标签</Label>
                  <Input
                    value={cfg.torrent_tag}
                    onChange={e => setField('torrent_tag', e.target.value)}
                    placeholder="MoviePilot"
                  />
                </div>
                <div>
                  <Label>排除整理标签（逗号分隔）</Label>
                  <Input
                    value={cfg.transfer_exclude_tags}
                    onChange={e => setField('transfer_exclude_tags', e.target.value)}
                    placeholder="keep,保种,seed"
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                <SettingSwitchTile
                  label="命中高档即早停"
                  checked={Boolean(cfg.search_early_stop)}
                  onCheckedChange={v => setField('search_early_stop', v)}
                />
                <SettingSwitchTile
                  label="多片名扩展搜索"
                  checked={Boolean(cfg.search_multiple_name)}
                  onCheckedChange={v => setField('search_multiple_name', v)}
                />
              </div>

              {/* 搜索过滤规则组多选有序绑定 */}
              <OrderedRuleGroupPicker
                label="默认搜索规则组"
                hint="留空不限"
                options={ruleGroupNames}
                value={searchFilterRuleGroups}
                onChange={setSearchFilterRuleGroups}
              />

              <div className="space-y-2">
                <Label>种子下载优选排序</Label>
                <div className="flex flex-wrap gap-2">
                  {TORRENT_PRIORITY_OPTIONS.map(opt => {
                    const idx = torrentPriority.indexOf(opt.value)
                    const active = idx >= 0
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => {
                          const next = active
                            ? torrentPriority.filter(v => v !== opt.value)
                            : [...torrentPriority, opt.value]
                          setTorrentPriority(next)
                          void persistSettingKey('TorrentsPriority', next, '选种优先级已即时保存')
                        }}
                        className={cn(
                          'mp-tile px-3 py-2 text-xs font-medium flex items-center gap-2 cursor-pointer',
                          active && 'is-selected text-[var(--accent-primary)]',
                        )}
                      >
                        <span
                          className={cn(
                            'h-4 w-4 rounded text-[10px] font-mono inline-flex items-center justify-center shrink-0 transition-colors',
                            active
                              ? 'bg-[var(--accent-primary)] text-white'
                              : 'border border-[var(--border-strong)] text-transparent',
                          )}
                        >
                          {active ? idx + 1 : '0'}
                        </span>
                        <span>{opt.label}</span>
                      </button>
                    )
                  })}
                </div>
              </div>
            </div>
          </SettingSectionCard>

          {/* 默认搜索站点可选磁贴网格 */}
          <SettingSectionCard
            id="sec-search-sites"
            icon={<Activity />}
            tone="info"
            title="默认搜索站点"
            subtitle="未选时检索全部已启用站点"
            count={`${selectedSearchSites.length} / ${(sitesQ.data || []).length}`}
            highlighted={pulseSectionId === 'sec-search-sites'}
            actions={
              <>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    const allIds = (sitesQ.data || []).map(s => s.id)
                    setSelectedSearchSites(allIds)
                    void persistSettingKey('IndexerSites', allIds, '已全选默认搜索站点')
                  }}
                >
                  全选
                </Button>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setSelectedSearchSites([])
                    void persistSettingKey('IndexerSites', [], '已清空默认搜索站点')
                  }}
                >
                  清空
                </Button>
              </>
            }
          >
            {(sitesQ.data || []).length === 0 ? (
              <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无已配置的站点</div>
            ) : (
              <div className="flex flex-wrap gap-2">
                {(sitesQ.data || []).map(site => {
                  const selected = selectedSearchSites.includes(site.id)
                  return (
                    <button
                      key={site.id}
                      type="button"
                      onClick={() => {
                        const next = selected
                          ? selectedSearchSites.filter(id => id !== site.id)
                          : [...selectedSearchSites, site.id]
                        setSelectedSearchSites(next)
                        void persistSettingKey('IndexerSites', next, '默认搜索站点已更新')
                      }}
                      className={cn(
                        'mp-tile px-3 py-2 text-xs font-medium inline-flex items-center gap-2 cursor-pointer',
                        selected && 'is-selected text-[var(--accent-primary)]',
                      )}
                    >
                      <StatusDot status={site.is_active === false ? 'idle' : 'ok'} />
                      <span>{site.name}</span>
                    </button>
                  )
                })}
              </div>
            )}
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 5: 订阅 ==================== */}
      {activeTab === 'subscribe' && (
        <div className="space-y-4">
          <SettingSectionCard
            id="sec-subscribe-basic"
            icon={<Rss />}
            tone="accent"
            title="订阅与洗版策略"
            highlighted={pulseSectionId === 'sec-subscribe-basic'}
            actions={
              <Button
                size="sm"
                variant="primary"
                loading={savingSection === 'sec-subscribe-basic'}
                onClick={async () => {
                  setSavingSection('sec-subscribe-basic')
                  try {
                    const primarySubGroup = subscribeFilterRuleGroups[0] || cfg.default_sub_rule_group || ''
                    const primaryBestGroup = bestVersionFilterRuleGroups[0] || cfg.best_version_rule_group || ''
                    const rawInterval = Number(cfg.subscribe_search_interval)
                    const normalizedInterval = Number.isFinite(rawInterval) && rawInterval >= 0 ? rawInterval : 24
                    const searchEnabled = normalizedInterval > 0
                    await Promise.all([
                      api.post('system/env', {
                        SUBSCRIBE_MODE: cfg.subscribe_mode,
                        SUBSCRIBE_RSS_INTERVAL: Number(cfg.subscribe_rss_interval) || 30,
                        SUBSCRIBE_SEARCH_INTERVAL: normalizedInterval,
                      }),
                      api.post('system/setting/SubscribeFilterRuleGroups', subscribeFilterRuleGroups),
                      api.post('system/setting/BestVersionFilterRuleGroups', bestVersionFilterRuleGroups),
                      api.post('system/setting/FilterSubscribeStrategy', {
                        subscribe_mode: cfg.subscribe_mode,
                        subscribe_rss_interval: Number(cfg.subscribe_rss_interval) || 30,
                        subscribe_search_interval: normalizedInterval,
                        subscribe_search_concurrency: Number(cfg.subscribe_search_concurrency) || 4,
                        subscribe_search_timeout: Number(cfg.subscribe_search_timeout) || 45,
                        default_sub_rule_group: primarySubGroup,
                        best_version_rule_group: primaryBestGroup,
                        subscribe_search_schedule: searchEnabled,
                        subscribe_local_check: Boolean(cfg.subscribe_local_check),
                        first_download_backfill: Boolean(cfg.first_download_backfill),
                      }),
                    ])
                    setField('subscribe_search_schedule', searchEnabled)
                    setField('default_sub_rule_group', primarySubGroup)
                    setField('best_version_rule_group', primaryBestGroup)
                    toast.success('订阅与洗版策略已保存')
                    void queryClient.invalidateQueries({ queryKey: ['system', 'env'] })
                    void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
                  } catch (err) {
                    toast.error(err instanceof Error ? err.message : '保存失败')
                  } finally {
                    setSavingSection(null)
                  }
                }}
              >
                <Save className="h-3.5 w-3.5" /> 保存
              </Button>
            }
          >
            <div className="space-y-4">
              {/* 2 行 × 3 列严格对齐网格，消除同列双输入挤压与重复补搜开关 */}
              <div className="grid grid-cols-1 md:grid-cols-3 gap-4 items-end">
                <div>
                  <Label>订阅刷新模式</Label>
                  <Select
                    value={cfg.subscribe_mode || 'rss'}
                    onValueChange={v => setField('subscribe_mode', v)}
                    options={[
                      { value: 'rss', label: 'RSS 订阅源轮询' },
                      { value: 'spider', label: '站点页增量抓取 (Spider)' },
                    ]}
                  />
                </div>
                <div>
                  <Label>RSS 刷新周期</Label>
                  <NumberInput
                    min={5}
                    unit="分钟"
                    value={cfg.subscribe_rss_interval}
                    onValueChange={v => setField('subscribe_rss_interval', v)}
                  />
                </div>
                <div>
                  <Label>定时补搜间隔</Label>
                  <Select
                    value={String(cfg.subscribe_search_interval ?? '24')}
                    onValueChange={v => {
                      setField('subscribe_search_interval', v)
                      setField('subscribe_search_schedule', v !== '0')
                    }}
                    options={SUBSCRIBE_SEARCH_INTERVAL_OPTIONS.map(o => ({ value: o.value, label: o.label }))}
                  />
                </div>
                <div>
                  <Label>补搜并发数</Label>
                  <NumberInput
                    min={1}
                    max={16}
                    disabled={String(cfg.subscribe_search_interval) === '0'}
                    value={cfg.subscribe_search_concurrency}
                    onValueChange={v => setField('subscribe_search_concurrency', v)}
                  />
                </div>
                <div>
                  <Label>单次补搜超时</Label>
                  <NumberInput
                    min={10}
                    unit="秒"
                    disabled={String(cfg.subscribe_search_interval) === '0'}
                    value={cfg.subscribe_search_timeout}
                    onValueChange={v => setField('subscribe_search_timeout', v)}
                  />
                </div>
                <SettingSwitchTile
                  label="入库前校验本地媒体库"
                  checked={Boolean(cfg.subscribe_local_check)}
                  onCheckedChange={v => setField('subscribe_local_check', v)}
                />
              </div>

              <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 pt-1">
                <div className="mp-well p-3.5">
                  <OrderedRuleGroupPicker
                    label="默认订阅规则组"
                    options={ruleGroupNames}
                    value={subscribeFilterRuleGroups}
                    onChange={next => {
                      setSubscribeFilterRuleGroups(next)
                      if (next[0]) setField('default_sub_rule_group', next[0])
                    }}
                  />
                </div>
                <div className="mp-well p-3.5">
                  <OrderedRuleGroupPicker
                    label="默认洗版规则组"
                    options={ruleGroupNames}
                    value={bestVersionFilterRuleGroups}
                    onChange={next => {
                      setBestVersionFilterRuleGroups(next)
                      if (next[0]) setField('best_version_rule_group', next[0])
                    }}
                  />
                </div>
              </div>
            </div>
          </SettingSectionCard>

          {/* RSS 订阅站点磁贴 */}
          <SettingSectionCard
            id="sec-subscribe-sites"
            icon={<Rss />}
            tone="info"
            title="RSS 订阅站点"
            subtitle="点击磁贴即时生效"
            count={`${selectedRssSites.length} / ${(sitesQ.data || []).length}`}
            highlighted={pulseSectionId === 'sec-subscribe-sites'}
            actions={
              <>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    const allIds = (sitesQ.data || []).map(s => s.id)
                    setSelectedRssSites(allIds)
                    void persistSettingKey('RssSites', allIds, '已全选 RSS 订阅站点')
                  }}
                >
                  全选
                </Button>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setSelectedRssSites([])
                    void persistSettingKey('RssSites', [], '已清空 RSS 订阅站点')
                  }}
                >
                  清空
                </Button>
              </>
            }
          >
            {(sitesQ.data || []).length === 0 ? (
              <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无已配置的站点</div>
            ) : (
              <div className="flex flex-wrap gap-2">
                {(sitesQ.data || []).map(site => {
                  const selected = selectedRssSites.includes(site.id)
                  return (
                    <button
                      key={site.id}
                      type="button"
                      onClick={() => {
                        const next = selected
                          ? selectedRssSites.filter(id => id !== site.id)
                          : [...selectedRssSites, site.id]
                        setSelectedRssSites(next)
                        void persistSettingKey('RssSites', next, 'RSS 订阅站点已更新')
                      }}
                      className={cn(
                        'mp-tile px-3 py-2 text-xs font-medium inline-flex items-center gap-2 cursor-pointer',
                        selected && 'is-selected text-[var(--accent-primary)]',
                      )}
                    >
                      <StatusDot status={site.is_active === false ? 'idle' : 'ok'} />
                      <span>{site.name}</span>
                    </button>
                  )
                })}
              </div>
            )}
          </SettingSectionCard>

          {/* 分类自动填充与回填 */}
          <SettingSectionCard
            id="sec-subscribe-autofill"
            icon={<Sparkles />}
            tone="ok"
            title="分类自动填充与下载后回填"
            count={subCategoryRules.length}
            highlighted={pulseSectionId === 'sec-subscribe-autofill'}
          >
            <div className="space-y-4">
              <ProgressiveGrid minItemWidth={248} gap={12}>
                {subCategoryRules.map((rule, idx) => (
                  <div
                    key={rule.id || idx}
                    role="button"
                    tabIndex={0}
                    onClick={() => setSubCatModal({ open: true, index: idx, item: rule })}
                    onKeyDown={e => {
                      if (e.key === 'Enter' || e.key === ' ') {
                        e.preventDefault()
                        setSubCatModal({ open: true, index: idx, item: rule })
                      }
                    }}
                    className="mp-tile min-h-[66px] px-3.5 py-3 cursor-pointer flex flex-col justify-center gap-1"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <StatusDot status={rule.enabled ? 'ok' : 'idle'} />
                        <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate">{rule.name}</span>
                      </div>
                      <Badge tone="neutral">{rule.media_type || '全部'}</Badge>
                    </div>
                    <div className="text-[11.5px] text-[var(--fg-muted)] truncate">
                      分类：{rule.category || '不限'}
                      {rule.filter_groups?.[0] ? ` · 规则：${rule.filter_groups[0]}` : ''}
                    </div>
                  </div>
                ))}
                <AddInstanceCard
                  label="添加分类规则"
                  hint="按日番 / 电影自动套用规则组"
                  onClick={() =>
                    setSubCatModal({
                      open: true,
                      index: -1,
                      item: {
                        id: `cat-${Date.now()}`,
                        name: `分类填充 ${subCategoryRules.length + 1}`,
                        media_type: '电视剧',
                        category: '日番',
                        enabled: true,
                        filter_groups: ruleGroupNames[0] ? [ruleGroupNames[0]] : [],
                      },
                    })
                  }
                />
              </ProgressiveGrid>

              <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-3">
                <SettingSwitchTile
                  label="首次下载自动回填订阅属性"
                  checked={Boolean(cfg.first_download_backfill)}
                  onCheckedChange={v => void toggleFirstDownloadBackfill(v)}
                />
                <div className={cn('space-y-2 transition-opacity', !cfg.first_download_backfill && 'opacity-50 pointer-events-none')}>
                  <Label>回填属性字段</Label>
                  <div className="flex flex-wrap gap-2">
                    {BACKFILL_FIELDS.map(item => {
                      const selected = backfillFields.includes(item.key)
                      return (
                        <button
                          key={item.key}
                          type="button"
                          disabled={!cfg.first_download_backfill}
                          onClick={() => {
                            const next = selected
                              ? backfillFields.filter(k => k !== item.key)
                              : [...backfillFields, item.key]
                            setBackfillFields(next)
                            void persistSettingKey('SubscribeBackfillFields', next, '下载回填字段已更新')
                          }}
                          className={cn(
                            'mp-tile px-3 py-1.5 text-xs font-medium cursor-pointer',
                            selected && 'is-selected text-[var(--accent-primary)]',
                          )}
                        >
                          {item.label}
                        </button>
                      )
                    })}
                  </div>
                </div>
              </div>
            </div>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 6: 通知 ==================== */}
      {activeTab === 'notification' && (
        <div className="space-y-4">
          {/* 通知渠道实例卡片网格 */}
          <SettingSectionCard
            id="sec-notif-channels"
            icon={<Bell />}
            tone="accent"
            title="通知渠道"
            count={notifications.length}
            highlighted={pulseSectionId === 'sec-notif-channels'}
            actions={
              <Button
                size="sm"
                variant="secondary"
                onClick={() =>
                  setNotifModal({
                    open: true,
                    index: -1,
                    item: createDefaultNotification('telegram', notifications.length),
                  })
                }
              >
                <Plus className="h-3.5 w-3.5" /> 添加通知渠道
              </Button>
            }
          >
            <ProgressiveGrid minItemWidth={256} gap={12}>
              {notifications.map((ch, idx) => (
                <NotificationChannelCard
                  key={`${ch.name}-${idx}`}
                  channel={ch}
                  testing={testingNotifName === ch.name}
                  dragProps={buildDragProps(
                    'notifications',
                    idx,
                    notifications,
                    setNotifications,
                    'Notifications',
                    '通知渠道',
                  )}
                  onEdit={() => {
                    if (draggedRecentlyRef.current) return
                    setNotifModal({ open: true, index: idx, item: ch })
                  }}
                  onTest={() => handleTestNotification(ch)}
                  onDelete={() => requestDeleteNotification(idx)}
                />
              ))}
              <AddInstanceCard
                label="添加通知渠道"
                hint="Telegram / 企业微信 / Webhook"
                onClick={() =>
                  setNotifModal({
                    open: true,
                    index: -1,
                    item: createDefaultNotification('telegram', notifications.length),
                  })
                }
              />
            </ProgressiveGrid>
          </SettingSectionCard>

          {/* 场景通知开关矩阵 */}
          <SettingSectionCard
            id="sec-notif-matrix"
            icon={<SlidersHorizontal />}
            tone="info"
            title="场景通知开关"
            highlighted={pulseSectionId === 'sec-notif-matrix'}
          >
            <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)]">
              {notifSwitches.map((item, idx) => (
                <div
                  key={item.mtype}
                  className="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-2.5"
                >
                  <div className="min-w-0">
                    <div className="text-[13px] font-medium text-[var(--fg-primary)]">{item.label}</div>
                    <div className="text-[11.5px] text-[var(--fg-muted)]">{item.desc}</div>
                  </div>
                  <div className="mp-tab-groove inline-flex items-center gap-0.5 self-start sm:self-center shrink-0">
                    {([
                      { v: 'all' as const, label: '全部用户' },
                      { v: 'admin' as const, label: '仅管理员' },
                      { v: 'off' as const, label: '关闭' },
                    ]).map(opt => (
                      <button
                        key={opt.v}
                        type="button"
                        onClick={() => {
                          const next = notifSwitches.map((row, i) => (i === idx ? { ...row, action: opt.v } : row))
                          setNotifSwitches(next)
                          void persistSettingKey(
                            'NotificationSwitchs',
                            next.map(r => ({ mtype: r.mtype, action: r.action })),
                            `${item.label}通知策略已更新`,
                          )
                        }}
                        className={cn(
                          'h-7 px-3 rounded-[6px] text-xs font-medium cursor-pointer border transition-colors',
                          item.action === opt.v
                            ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                            : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
              ))}
            </div>
          </SettingSectionCard>

          {/* 通知消息模板（4 类场景模板编辑器入口） */}
          <SettingSectionCard
            id="sec-notif-templates"
            icon={<MessageSquareText />}
            tone="ok"
            title="通知消息模板"
            count={NOTIFICATION_TEMPLATE_METAS.length}
            highlighted={pulseSectionId === 'sec-notif-templates'}
            actions={
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setNotifTemplateModal({ open: true, type: 'organizeSuccess' })}
              >
                <FileCode2 className="h-3.5 w-3.5" /> 模板编辑器
              </Button>
            }
          >
            <ProgressiveGrid minItemWidth={248} gap={12}>
              {NOTIFICATION_TEMPLATE_METAS.map(meta => {
                const entry = notificationTemplates[meta.key]
                return (
                  <button
                    key={meta.key}
                    type="button"
                    onClick={() => setNotifTemplateModal({ open: true, type: meta.key })}
                    className="group mp-tile text-left min-h-[70px] px-3.5 py-3 cursor-pointer flex flex-col justify-between gap-1.5"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[13.5px] font-semibold text-[var(--fg-primary)]">{meta.label}</span>
                      <Badge tone="neutral">{meta.variables.length} 变量</Badge>
                    </div>
                    <div className="font-mono text-[11px] text-[var(--fg-secondary)] truncate bg-[var(--bg-surface)]/70 px-2 py-1 rounded">
                      {entry?.title_template || meta.defaultTitle}
                    </div>
                  </button>
                )
              })}
            </ProgressiveGrid>
          </SettingSectionCard>

          {/* 发送时间段 */}
          <SettingSectionCard
            id="sec-notif-schedule"
            icon={<Clock />}
            tone="neutral"
            title="通知发送时段"
            subtitle="时段外静默免打扰"
            highlighted={pulseSectionId === 'sec-notif-schedule'}
            actions={
              <Button
                size="sm"
                variant="primary"
                loading={savingSection === 'sec-notif-schedule'}
                onClick={() =>
                  persistEnvPatch(
                    { MESSAGER_TIME_RANGE: `${cfg.notify_start_time}-${cfg.notify_end_time}` },
                    '通知发送时段已保存',
                    'sec-notif-schedule',
                  )
                }
              >
                <Save className="h-3.5 w-3.5" /> 保存
              </Button>
            }
          >
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <div>
                <Label>允许推送开始时间</Label>
                <Input
                  type="time"
                  value={cfg.notify_start_time}
                  onChange={e => setField('notify_start_time', e.target.value)}
                  className="font-mono"
                />
              </div>
              <div>
                <Label>允许推送结束时间</Label>
                <Input
                  type="time"
                  value={cfg.notify_end_time}
                  onChange={e => setField('notify_end_time', e.target.value)}
                  className="font-mono"
                />
              </div>
            </div>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 7: 115 & 302 反代 ==================== */}
      {activeTab === 'cloud' && (
        <div className="space-y-4">
          {/* 115 速率与防风控 (CloudGuard) */}
          <SettingSectionCard
            id="sec-cloud-u115"
            icon={<Cloud />}
            tone="info"
            title="115 速率与防风控"
            highlighted={pulseSectionId === 'sec-cloud-u115'}
            actions={
              <>
                <Button size="sm" variant="secondary" onClick={() => open115QrModal('oauth')}>
                  <QrCode className="h-3.5 w-3.5" /> 授权 / 扫码
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-cloud-u115'}
                  onClick={async () => {
                    setSavingSection('sec-cloud-u115')
                    try {
                      await Promise.all([
                        api.post('system/setting/U115StrmConfig', {
                          ...(settingsBundleQ.data?.u115StrmConfig && typeof settingsBundleQ.data.u115StrmConfig === 'object'
                            ? settingsBundleQ.data.u115StrmConfig
                            : {}),
                          channel_priority: cfg.u115_channel_priority,
                          api_qps: Number(cfg.u115_api_qps) || 3,
                          downurl_qps: Number(cfg.u115_downurl_qps) || 1,
                          cloudguard_cooldown_min: Number(cfg.cloudguard_cooldown_min) || 15,
                        }),
                        api.post('system/env', {
                          U115_AUTH_MODE: cfg.u115_channel_priority,
                          U115_QPS_LIMIT: Number(cfg.u115_api_qps) || 3,
                          U115_DOWNURL_QPS: Number(cfg.u115_downurl_qps) || 1,
                        }),
                      ])
                      toast.success('115 速率与 CloudGuard 参数已保存')
                      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
                    } catch (err) {
                      toast.error(err instanceof Error ? err.message : '保存失败')
                    } finally {
                      setSavingSection(null)
                    }
                  }}
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-4">
              {cloudGuardQ.data && (
                <div className="mp-well px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2.5 text-xs">
                  <div className="flex items-center gap-2 flex-wrap min-w-0">
                    <StatusDot
                      status={
                        cloudGuardQ.data.state === 'healthy'
                          ? 'ok'
                          : cloudGuardQ.data.state === 'cooldown'
                            ? 'err'
                            : 'warn'
                      }
                    />
                    <span className="font-medium text-[var(--fg-primary)]">
                      CloudGuard：
                      {cloudGuardQ.data.state === 'healthy'
                        ? '正常'
                        : cloudGuardQ.data.state === 'cooldown'
                          ? '429 冷却中'
                          : '降级'}
                    </span>
                    <Badge tone="neutral">{formatCloudChannelLabel(cloudGuardQ.data.active_channel)}</Badge>
                    {cloudGuardQ.data.account?.user_name && (
                      <>
                        <span className="text-[var(--fg-muted)]">·</span>
                        <span className="font-medium text-[var(--fg-primary)] truncate mp-privacy">
                          {cloudGuardQ.data.account.user_name}
                        </span>
                        {cloudGuardQ.data.account.vip_level && (
                          <Badge tone="info">{cloudGuardQ.data.account.vip_level}</Badge>
                        )}
                      </>
                    )}
                  </div>
                  <div className="flex items-center gap-3 font-mono text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">
                    {(cloudGuardQ.data.account?.total || 0) > 0 && (
                      <span>
                        剩余 {cloudGuardQ.data.account?.remain_format || formatBytes(cloudGuardQ.data.account?.available || 0)}
                      </span>
                    )}
                    <span>
                      P0:{cloudGuardQ.data.p0_queue ?? 0} · P1:{cloudGuardQ.data.p1_queue ?? 0} · P2:{cloudGuardQ.data.p2_queue ?? 0}
                    </span>
                  </div>
                </div>
              )}

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
                <div>
                  <Label>直链通道优先级</Label>
                  <Select
                    value={cfg.u115_channel_priority}
                    onValueChange={v => setField('u115_channel_priority', v)}
                    options={[
                      { value: 'cookie_first', label: 'Cookie 优先，OpenAPI 兜底' },
                      { value: 'openapi_first', label: 'OpenAPI 优先，Cookie 兜底' },
                      { value: 'openapi_only', label: '仅 OpenAPI' },
                    ]}
                  />
                </div>
                <div>
                  <Label>目录 QPS 限流</Label>
                  <NumberInput
                    min={1}
                    unit="/s"
                    value={cfg.u115_api_qps}
                    onValueChange={v => setField('u115_api_qps', v)}
                  />
                </div>
                <div>
                  <Label>直链 QPS 限流</Label>
                  <NumberInput
                    min={1}
                    unit="/s"
                    value={cfg.u115_downurl_qps}
                    onValueChange={v => setField('u115_downurl_qps', v)}
                  />
                </div>
                <div>
                  <Label>429 风控冷却</Label>
                  <NumberInput
                    min={1}
                    unit="分钟"
                    value={cfg.cloudguard_cooldown_min}
                    onValueChange={v => setField('cloudguard_cooldown_min', v)}
                  />
                </div>
              </div>
            </div>
          </SettingSectionCard>

          {/* 115 秒传与上传策略 */}
          <SettingSectionCard
            id="sec-cloud-upload-policy"
            icon={<Upload />}
            tone="accent"
            title="115 秒传与上传策略"
            highlighted={pulseSectionId === 'sec-cloud-upload-policy'}
            actions={
              <Button
                size="sm"
                variant="primary"
                loading={savingSection === 'sec-cloud-upload-policy'}
                onClick={async () => {
                  setSavingSection('sec-cloud-upload-policy')
                  try {
                    const res = await api.put<{ success?: boolean; message?: string }>(
                      'cloud115/upload-policy',
                      uploadPolicy,
                    )
                    if (res?.success === false) {
                      toast.error(res.message || '保存 115 上传策略失败')
                    } else {
                      toast.success(res?.message || '115 秒传与上传策略已保存')
                      void queryClient.invalidateQueries({ queryKey: ['cloud115', 'upload-policy'] })
                    }
                  } catch (err) {
                    toast.error(err instanceof Error ? err.message : '保存 115 上传策略失败')
                  } finally {
                    setSavingSection(null)
                  }
                }}
              >
                <Save className="h-3.5 w-3.5" /> 保存
              </Button>
            }
          >
            <div className="space-y-4">
              <div className="space-y-2">
                <Label>未命中秒传处理方案</Label>
                <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5">
                  {(
                    [
                      { value: 'direct', title: '立即上传', desc: '未命中秒传直接走 OSS 分片上传' },
                      { value: 'delay_then_upload', title: '延迟重试秒传', desc: '先挂起重试秒传，超时后再上传' },
                      { value: 'rapid_only', title: '仅允许秒传', desc: '未命中跳过，不消耗上行带宽' },
                    ] as const
                  ).map(opt => {
                    const active = uploadPolicy.non_rapid_strategy === opt.value
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        onClick={() => setUploadPolicy(prev => ({ ...prev, non_rapid_strategy: opt.value }))}
                        className={cn(
                          'rounded-xl px-3.5 py-2.5 text-left transition-colors cursor-pointer border',
                          active
                            ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]/45'
                            : 'bg-[var(--surface-recessed)]/65 border-transparent hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span
                            className={cn(
                              'text-[13px] font-semibold',
                              active ? 'text-[var(--accent-primary)]' : 'text-[var(--fg-primary)]',
                            )}
                          >
                            {opt.title}
                          </span>
                          {opt.value === 'delay_then_upload' && (
                            <Badge tone={active ? 'accent' : 'neutral'} className="text-[10px]">
                              推荐
                            </Badge>
                          )}
                        </div>
                        <p className="mt-1 text-[11.5px] text-[var(--fg-muted)]">{opt.desc}</p>
                      </button>
                    )
                  })}
                </div>
              </div>

              <div
                className={cn(
                  'mp-well p-3.5 space-y-3 transition-opacity',
                  uploadPolicy.non_rapid_strategy !== 'delay_then_upload' && 'opacity-50',
                )}
              >
                <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3.5">
                  <div>
                    <Label>延迟上传等待</Label>
                    <NumberInput
                      min={0}
                      unit="秒"
                      disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                      value={uploadPolicy.delay_upload_seconds}
                      onValueChange={v => setUploadPolicy(prev => ({ ...prev, delay_upload_seconds: v }))}
                    />
                  </div>
                  <div>
                    <Label>秒传重试间隔</Label>
                    <NumberInput
                      min={10}
                      unit="秒"
                      disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                      value={uploadPolicy.instant_check_interval}
                      onValueChange={v => setUploadPolicy(prev => ({ ...prev, instant_check_interval: v }))}
                    />
                  </div>
                  <div>
                    <Label>最大秒传重试</Label>
                    <NumberInput
                      min={0}
                      max={50}
                      unit="次"
                      disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                      value={uploadPolicy.instant_check_count}
                      onValueChange={v => setUploadPolicy(prev => ({ ...prev, instant_check_count: v }))}
                    />
                  </div>
                  <div>
                    <Label>小文件直传阈值</Label>
                    <NumberInput
                      min={0}
                      unit="MB"
                      disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                      value={uploadPolicy.small_file_threshold_mb}
                      onValueChange={v => setUploadPolicy(prev => ({ ...prev, small_file_threshold_mb: v }))}
                    />
                  </div>
                </div>

                <SettingSwitchTile
                  label="等待上传期间先生成本地 STRM"
                  disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                  checked={uploadPolicy.pre_upload_local_strm}
                  onCheckedChange={checked => setUploadPolicy(prev => ({ ...prev, pre_upload_local_strm: checked }))}
                />
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 items-end">
                <div>
                  <Label>最大并发上传</Label>
                  <NumberInput
                    min={1}
                    max={6}
                    value={uploadPolicy.max_upload_tasks}
                    onValueChange={v => setUploadPolicy(prev => ({ ...prev, max_upload_tasks: v }))}
                  />
                </div>
                <div>
                  <Label>失败自动重试</Label>
                  <NumberInput
                    min={0}
                    max={10}
                    unit="次"
                    value={uploadPolicy.upload_retry_count}
                    onValueChange={v => setUploadPolicy(prev => ({ ...prev, upload_retry_count: v }))}
                  />
                </div>
                <div>
                  <Label>失败重试间隔</Label>
                  <NumberInput
                    min={5}
                    unit="秒"
                    value={uploadPolicy.upload_retry_interval}
                    onValueChange={v => setUploadPolicy(prev => ({ ...prev, upload_retry_interval: v }))}
                  />
                </div>
                <SettingSwitchTile
                  label="上传前预校验秒传"
                  checked={uploadPolicy.check_instant_upload}
                  onCheckedChange={checked => setUploadPolicy(prev => ({ ...prev, check_instant_upload: checked }))}
                />
              </div>
            </div>
          </SettingSectionCard>

          {/* Neo-Warp 302 反代与起播预热 */}
          <SettingSectionCard
            id="sec-cloud-neowarp"
            icon={<Zap />}
            tone="accent"
            title="Neo-Warp 302 反代"
            highlighted={pulseSectionId === 'sec-cloud-neowarp'}
            actions={
              <>
                <Button
                  size="sm"
                  variant={mediaProxyStatusQ.data?.running ? 'danger' : 'secondary'}
                  loading={toggleNeoWarpMut.isPending}
                  onClick={() => toggleNeoWarpMut.mutate(!mediaProxyStatusQ.data?.running)}
                >
                  {mediaProxyStatusQ.data?.running ? (
                    <>
                      <Square className="h-3 w-3" /> 停止反代
                    </>
                  ) : (
                    <>
                      <Play className="h-3 w-3" /> 启动反代
                    </>
                  )}
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-cloud-neowarp'}
                  onClick={() => handleSaveNeoWarp('sec-cloud-neowarp')}
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-4">
              <div className="mp-well px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs">
                <div className="flex items-center gap-2">
                  <StatusDot status={mediaProxyStatusQ.data?.running ? 'ok' : 'idle'} pulse={mediaProxyStatusQ.data?.running} />
                  <span className="font-medium text-[var(--fg-primary)]">
                    Neo-Warp 引擎：{mediaProxyStatusQ.data?.running ? '运行中' : '未启动'}
                  </span>
                </div>
                {mediaProxyStatusQ.data?.metrics && (
                  <span className="font-mono text-[11px] text-[var(--fg-muted)] tabular-nums">
                    今日 302：{mediaProxyStatusQ.data.metrics.requests_today ?? 0} · 命中率：
                    {Math.round((mediaProxyStatusQ.data.metrics.redirect_hit_rate ?? 0) * 100)}% · 平均延迟：
                    {Number(mediaProxyStatusQ.data.metrics.avg_latency_ms ?? 0).toFixed(1)}ms
                  </span>
                )}
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
                <div>
                  <Label>监听端口</Label>
                  <NumberInput
                    min={1}
                    max={65535}
                    value={cfg.neowarp_port}
                    onValueChange={v => setField('neowarp_port', v)}
                  />
                </div>
                <div>
                  <Label>上游服务器类型</Label>
                  <Select
                    value={cfg.neowarp_server_type}
                    onValueChange={v => setField('neowarp_server_type', v)}
                    options={[
                      { value: 'emby', label: 'Emby' },
                      { value: 'jellyfin', label: 'Jellyfin' },
                    ]}
                  />
                </div>
                <div className="sm:col-span-2">
                  <Label>上游 Emby / Jellyfin 地址</Label>
                  <div className="flex gap-2">
                    <Input
                      value={cfg.neowarp_upstream_url}
                      onChange={e => setField('neowarp_upstream_url', e.target.value)}
                      placeholder="http://192.168.1.10:8096"
                      className="font-mono text-xs flex-1 mp-privacy"
                    />
                    {warpEligibleServers.length > 0 && (
                      <Select
                        value=""
                        placeholder="从媒体服填入"
                        onValueChange={name => {
                          const found = warpEligibleServers.find(s => s.name === name)
                          if (found) {
                            setField('neowarp_upstream_server', found.name)
                            setField('neowarp_server_type', String(found.type || 'emby').toLowerCase())
                            if (found.config?.host) setField('neowarp_upstream_url', found.config.host)
                          }
                        }}
                        options={warpEligibleServers.map(s => ({ value: s.name, label: s.name }))}
                        className="w-36 shrink-0"
                      />
                    )}
                  </div>
                </div>
                <div className="sm:col-span-2 lg:col-span-4">
                  <Label>直链前缀地址</Label>
                  <Input
                    value={cfg.redirect_base_url}
                    onChange={e => setField('redirect_base_url', e.target.value)}
                    placeholder="http://192.168.1.10:3001/redirect"
                    className="font-mono text-xs mp-privacy"
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4 pt-2 border-t border-[var(--mp-hairline)]">
                <div>
                  <Label>直链分桶模式</Label>
                  <Select
                    value={cfg.neowarp_ip_bucket_mode}
                    onValueChange={v => setField('neowarp_ip_bucket_mode', v)}
                    options={[
                      { value: 'server_egress', label: '单出口共享缓存' },
                      { value: 'client_ip', label: '按客户端 IP 隔离' },
                    ]}
                  />
                </div>
                <div>
                  <Label>下一集预热提前</Label>
                  <NumberInput
                    min={30}
                    unit="秒"
                    value={cfg.neowarp_lead_seconds}
                    onValueChange={v => setField('neowarp_lead_seconds', v)}
                  />
                </div>
                <div>
                  <Label>客户端 UA 策略</Label>
                  <Select
                    value={cfg.neowarp_ua_mode}
                    onValueChange={v => setField('neowarp_ua_mode', v)}
                    options={[
                      { value: 'off', label: '全部放行' },
                      { value: 'whitelist', label: '仅放行白名单' },
                      { value: 'blacklist', label: '拦截黑名单' },
                    ]}
                  />
                </div>
                <div>
                  <Label>UA 匹配关键词（逗号分隔）</Label>
                  <Input
                    value={cfg.neowarp_ua_list}
                    onChange={e => setField('neowarp_ua_list', e.target.value)}
                    placeholder="Infuse,VidHub,SenPlayer"
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
                <SettingSwitchTile
                  label="启用 Neo-Warp 302 反代"
                  checked={Boolean(cfg.neowarp_enabled)}
                  onCheckedChange={v => setField('neowarp_enabled', v)}
                />
                <SettingSwitchTile
                  label="STRM 强制直连禁转码"
                  checked={Boolean(cfg.neowarp_disable_strm_transcode)}
                  onCheckedChange={v => setField('neowarp_disable_strm_transcode', v)}
                />
                <SettingSwitchTile
                  label="命中缓存时阻断 ffprobe"
                  checked={Boolean(cfg.neowarp_block_ffprobe)}
                  onCheckedChange={v => setField('neowarp_block_ffprobe', v)}
                />
                <SettingSwitchTile
                  label="Web 跨域与外置播放器"
                  checked={Boolean(cfg.neowarp_web_cors_patch)}
                  onCheckedChange={v => setField('neowarp_web_cors_patch', v)}
                />
                <SettingSwitchTile
                  label="详情页预解析直链"
                  checked={Boolean(cfg.neowarp_detail_preheat)}
                  onCheckedChange={v => setField('neowarp_detail_preheat', v)}
                />
                <SettingSwitchTile
                  label="Emby SRT 自动增强 ASS"
                  checked={Boolean(cfg.neowarp_subtitle_srt_to_ass)}
                  onCheckedChange={v => setField('neowarp_subtitle_srt_to_ass', v)}
                />
              </div>
            </div>
          </SettingSectionCard>

          {/* STRM 规则与 LifeEvent 增量同步 */}
          <SettingSectionCard
            id="sec-cloud-strm"
            icon={<RefreshCw />}
            tone="neutral"
            title="STRM 与 LifeEvent 同步"
            highlighted={pulseSectionId === 'sec-cloud-strm'}
            actions={
              <>
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() =>
                    api
                      .post('cloud/lifeevent/sync')
                      .then(() => toast.success('已触发 115 LifeEvent 增量同步'))
                      .catch(err => toast.error(err instanceof Error ? err.message : '触发同步失败'))
                  }
                >
                  <RefreshCw className="h-3.5 w-3.5" /> 立即同步
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  loading={savingSection === 'sec-cloud-strm'}
                  onClick={() =>
                    persistSettingKey(
                      'U115StrmConfig',
                      {
                        ...(settingsBundleQ.data?.u115StrmConfig && typeof settingsBundleQ.data.u115StrmConfig === 'object'
                          ? settingsBundleQ.data.u115StrmConfig
                          : {}),
                        strm_output_dir: cfg.dir_strm_output,
                        strm_url_template: cfg.dir_strm_template,
                        strm_follow_subtitles: Boolean(cfg.strm_follow_subtitles),
                        bdmv_main_stream_strm: Boolean(cfg.bdmv_main_stream_strm),
                        lifeevent_interval_sec: Number(cfg.lifeevent_interval_sec) || 120,
                        audit_12libs_cron: cfg.audit_12libs_cron,
                      },
                      'STRM 与 LifeEvent 同步策略已保存',
                      'sec-cloud-strm',
                    )
                  }
                >
                  <Save className="h-3.5 w-3.5" /> 保存
                </Button>
              </>
            }
          >
            <div className="space-y-4">
              <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                <div>
                  <Label>STRM 本地输出根目录</Label>
                  <div className="flex items-center gap-1.5">
                    <Input
                      value={cfg.dir_strm_output}
                      onChange={e => setField('dir_strm_output', e.target.value)}
                      placeholder="/media/strm"
                      className="font-mono text-xs flex-1 min-w-0"
                    />
                    <Button
                      type="button"
                      size="icon"
                      variant="secondary"
                      title="浏览并选择本地 STRM 输出根目录"
                      aria-label="浏览并选择本地 STRM 输出根目录"
                      className="h-8.5 w-8.5 shrink-0"
                      onClick={() => setStrmOutputPickerOpen(true)}
                    >
                      <FolderOpen className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </div>
                <div>
                  <Label>STRM 访问基址 / URL 模板（留空自动生成含文件名完整 HTTP URL）</Label>
                  <Input
                    value={cfg.dir_strm_template}
                    onChange={e => setField('dir_strm_template', e.target.value)}
                    placeholder="http://192.168.x.x:3801/redirect"
                    className="font-mono text-xs"
                  />
                </div>
                <div>
                  <Label>LifeEvent 轮询间隔</Label>
                  <NumberInput
                    min={30}
                    unit="秒"
                    value={cfg.lifeevent_interval_sec}
                    onValueChange={v => setField('lifeevent_interval_sec', v)}
                  />
                </div>
                <div>
                  <Label>12 子库定时巡检 Cron</Label>
                  <Input
                    value={cfg.audit_12libs_cron}
                    onChange={e => setField('audit_12libs_cron', e.target.value)}
                    placeholder="0 4 * * *"
                    className="font-mono text-xs"
                  />
                </div>
              </div>
              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                <SettingSwitchTile
                  label="上传 115 时伴生外挂字幕同步至 STRM 同目录"
                  checked={Boolean(cfg.strm_follow_subtitles)}
                  onCheckedChange={v => setField('strm_follow_subtitles', v)}
                />
                <SettingSwitchTile
                  label="为单正片 BDMV 生成主 m2ts 播放 STRM"
                  checked={Boolean(cfg.bdmv_main_stream_strm)}
                  onCheckedChange={v => setField('bdmv_main_stream_strm', v)}
                />
              </div>
            </div>
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== Tab 8: 服务 & 自检 ==================== */}
      {activeTab === 'service' && (
        <div className="space-y-4">
          {/* 定时服务 */}
          <SettingSectionCard
            id="sec-system-scheduler"
            icon={<Clock />}
            tone="accent"
            title="定时服务"
            count={(schedulesQ.data || []).length}
            highlighted={pulseSectionId === 'sec-system-scheduler'}
            actions={
              <Button
                size="sm"
                variant="secondary"
                loading={schedulesQ.isFetching}
                onClick={() => {
                  void schedulesQ.refetch()
                  void scheduleHistoryQ.refetch()
                }}
              >
                <RefreshCw className="h-3.5 w-3.5" /> 刷新
              </Button>
            }
          >
            <div className="space-y-3.5">
              {(schedulesQ.data || []).length === 0 ? (
                <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">暂无运行中的定时作业</div>
              ) : (
                <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)]">
                  {(schedulesQ.data || []).map(job => (
                    <div key={job.id} className="px-3.5 py-2.5 flex items-center justify-between gap-3 text-xs">
                      <div className="flex items-center gap-2.5 min-w-0">
                        <StatusDot status={job.status === 'running' ? 'accent' : 'ok'} pulse={job.status === 'running'} />
                        <span className="truncate font-medium text-[var(--fg-primary)]">{job.name}</span>
                      </div>
                      <div className="flex items-center gap-3 shrink-0">
                        <span className="font-mono text-[11px] text-[var(--fg-muted)] tabular-nums">{job.next_run}</span>
                        <Button
                          size="xs"
                          variant="secondary"
                          loading={runningJobId === job.id}
                          onClick={() => runSchedulerMut.mutate({ id: job.id, name: job.name })}
                          title="立即运行"
                        >
                          <Play className="h-3 w-3" /> 运行
                        </Button>
                      </div>
                    </div>
                  ))}
                </div>
              )}

              {(scheduleHistoryQ.data || []).length > 0 && (
                <div className="space-y-1.5">
                  <div className="text-[11px] font-medium text-[var(--fg-muted)] px-0.5">最近执行记录</div>
                  <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)]">
                    {(scheduleHistoryQ.data || []).map((row, idx) => {
                      const failed = row.status === 'failed' || row.status === 'error'
                      return (
                        <div
                          key={`${row.id ?? row.job_id ?? idx}-${idx}`}
                          className="px-3.5 py-2 flex items-center justify-between gap-3 text-[11.5px]"
                        >
                          <div className="flex items-center gap-2 min-w-0">
                            <StatusDot status={failed ? 'err' : 'ok'} />
                            <span className="truncate text-[var(--fg-primary)]">{row.job_name || row.job_id}</span>
                            {failed && row.error && (
                              <span className="truncate text-[var(--status-err)]">{row.error}</span>
                            )}
                          </div>
                          <div className="flex items-center gap-2.5 shrink-0 font-mono text-[11px] text-[var(--fg-muted)] tabular-nums">
                            {typeof row.duration_ms === 'number' && <span>{row.duration_ms}ms</span>}
                            <span>{row.finished_at || row.started_at || '—'}</span>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                </div>
              )}
            </div>
          </SettingSectionCard>

          {/* 系统自检 */}
          <SettingSectionCard
            id="sec-service-health"
            icon={<ShieldCheck />}
            tone="ok"
            title="系统自检"
            subtitle="逐项核验核心模块连通状态"
            count={
              (() => {
                const mods = healthModulesQ.data || []
                const tested = mods.filter(m => {
                  const st = moduleCheckMap[m.id]?.status
                  return st === 'ok' || st === 'error'
                })
                if (tested.length === 0) return mods.length || undefined
                const okNum = tested.filter(m => moduleCheckMap[m.id]?.status === 'ok').length
                return `${okNum} / ${mods.length}`
              })()
            }
            highlighted={pulseSectionId === 'sec-service-health'}
            actions={
              <Button
                size="sm"
                variant="primary"
                loading={checkingAllModules}
                onClick={() => void runAllModuleChecks()}
              >
                <CheckCircle2 className="h-3.5 w-3.5" /> 运行自检
              </Button>
            }
          >
            {(healthModulesQ.data || []).length === 0 ? (
              <div className="mp-well px-4 py-6 text-center text-xs text-[var(--fg-muted)]">
                点击右上角「运行自检」开始检测系统连通性
              </div>
            ) : (
              <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                {(healthModulesQ.data || []).map(mod => {
                  const st = moduleCheckMap[mod.id]
                  const status = st?.status || 'idle'
                  return (
                    <div
                      key={mod.id}
                      className={cn(
                        'mp-well px-3.5 py-2.5 flex items-center justify-between gap-3',
                        status === 'error' && 'bg-[color-mix(in_srgb,var(--status-err)_6%,transparent)]',
                      )}
                    >
                      <div className="flex items-center gap-2.5 min-w-0 flex-1">
                        <span className="shrink-0">
                          {status === 'checking' ? (
                            <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-primary)]" />
                          ) : status === 'ok' ? (
                            <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)]" />
                          ) : status === 'error' ? (
                            <AlertCircle className="h-4 w-4 text-[var(--status-err)]" />
                          ) : (
                            <MinusCircle className="h-4 w-4 text-[var(--fg-muted)]" />
                          )}
                        </span>
                        <div className="min-w-0 flex-1">
                          <div className="text-[13px] font-medium text-[var(--fg-primary)] truncate">
                            {mod.name_i18n || mod.name}
                          </div>
                          <div
                            className={cn(
                              'text-[11px] truncate',
                              status === 'error' ? 'text-[var(--status-err)]' : 'text-[var(--fg-muted)]',
                            )}
                            title={st?.message || (mod.configured ? '待检测' : '未配置')}
                          >
                            {st?.message || (mod.configured ? '待检测' : '未配置')}
                          </div>
                        </div>
                      </div>
                      <div className="flex items-center gap-2 shrink-0">
                        {typeof st?.latencyMs === 'number' && (
                          <span className="text-[11px] font-mono tabular-nums text-[var(--fg-muted)]">
                            {st.latencyMs}ms
                          </span>
                        )}
                        <Button
                          size="xs"
                          variant="ghost"
                          disabled={status === 'checking' || checkingAllModules}
                          onClick={() => void runSingleModuleCheck(mod)}
                        >
                          检测
                        </Button>
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </SettingSectionCard>
        </div>
      )}

      {/* ==================== 独立实例配置弹窗与工具弹窗 ==================== */}

      <DownloaderModal
        open={dlModal.open}
        initial={dlModal.item}
        isNew={dlModal.index < 0}
        saving={savingSection === 'dl-modal'}
        onOpenChange={open => setDlModal(prev => ({ ...prev, open }))}
        onSave={handleSaveDownloader}
      />

      <MediaServerModal
        open={msModal.open}
        initial={msModal.item}
        isNew={msModal.index < 0}
        saving={savingSection === 'ms-modal'}
        onOpenChange={open => setMsModal(prev => ({ ...prev, open }))}
        onSave={handleSaveMediaServer}
      />

      <StorageModal
        open={storageModal.open}
        initial={storageModal.item}
        isNew={storageModal.index < 0}
        saving={savingSection === 'storage-modal'}
        onOpenChange={open => setStorageModal(prev => ({ ...prev, open }))}
        onSave={handleSaveStorage}
        onCloudAuthorized={() => {
          void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
          void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
          void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
          void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
        }}
      />

      <NotificationChannelModal
        open={notifModal.open}
        initial={notifModal.item}
        isNew={notifModal.index < 0}
        saving={savingSection === 'notif-modal'}
        onOpenChange={open => setNotifModal(prev => ({ ...prev, open }))}
        onSave={handleSaveNotification}
        onTest={handleTestNotification}
      />

      <FilterRuleGroupModal
        open={filterModal.open}
        initial={filterModal.item}
        isNew={filterModal.index < 0}
        saving={savingSection === 'filter-modal'}
        customRules={customRules}
        onOpenChange={open => setFilterModal(prev => ({ ...prev, open }))}
        onSave={handleSaveFilterProfile}
      />

      <SubscribeCategoryRuleModal
        open={subCatModal.open}
        initial={subCatModal.item}
        ruleGroupNames={ruleGroupNames}
        onOpenChange={open => setSubCatModal(prev => ({ ...prev, open }))}
        onSave={async next => {
          const nextList = [...subCategoryRules]
          if (subCatModal.index >= 0) nextList[subCatModal.index] = next
          else nextList.push(next)
          const ok = await persistSettingKey('SubscribeCategoryRules', nextList, `已保存分类填充规则 ${next.name}`)
          if (ok) {
            setSubCategoryRules(nextList)
            setSubCatModal({ open: false, index: -1, item: null })
          }
        }}
      />

      <AdvancedSettingsModal
        open={advancedModal.open}
        initialTab={advancedModal.tab}
        envData={envQ.data || {}}
        saving={savingSection === 'advanced'}
        onOpenChange={open => setAdvancedModal(prev => ({ ...prev, open }))}
        onSave={handleSaveAdvanced}
      />

      <CategoryYamlModal open={categoryModalOpen} onOpenChange={setCategoryModalOpen} />
      <FilterPkModal open={filterPkModalOpen} ruleGroups={ruleGroupNames} onOpenChange={setFilterPkModalOpen} />
      <NeoLexSandboxModal open={neolexModalOpen} onOpenChange={setNeolexModalOpen} />
      <Cloud115QrModal
        open={cloud115QrModal.open}
        initialMode={cloud115QrModal.mode}
        onOpenChange={open => setCloud115QrModal(prev => ({ ...prev, open }))}
        onAuthorized={() => {
          void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
          void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
          void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
          void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
        }}
      />

      <RuleShareModal
        open={ruleShareModal.open}
        mode={ruleShareModal.mode}
        profiles={filterProfiles}
        customRules={customRules}
        saving={savingSection === 'rule-share'}
        onOpenChange={open => setRuleShareModal(prev => ({ ...prev, open }))}
        onImport={async ({ profiles: importedProfiles, customRules: importedCustom }) => {
          setSavingSection('rule-share')
          try {
            const tasks: Promise<unknown>[] = []
            let nextProfiles = filterProfiles
            let nextCustom = customRules
            if (importedProfiles.length > 0) {
              const map = new Map(filterProfiles.map(p => [p.name, p]))
              for (const p of importedProfiles) map.set(p.name, p)
              nextProfiles = Array.from(map.values())
              tasks.push(api.post('system/setting/StructuredFilterProfiles', nextProfiles))
            }
            if (importedCustom.length > 0) {
              const map = new Map(customRules.map(r => [r.id, r]))
              for (const r of importedCustom) map.set(r.id, r)
              nextCustom = Array.from(map.values())
              tasks.push(api.post('system/setting/CustomFilterRules', nextCustom))
            }
            await Promise.all(tasks)
            setFilterProfiles(nextProfiles)
            setCustomRules(nextCustom)
            setRuleShareModal(prev => ({ ...prev, open: false }))
            toast.success(
              `已导入 ${importedProfiles.length} 个规则组${importedCustom.length > 0 ? `、${importedCustom.length} 条自定义规则` : ''}`,
            )
            void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
          } catch (err) {
            toast.error(err instanceof Error ? err.message : '导入过滤规则失败')
          } finally {
            setSavingSection(null)
          }
        }}
      />

      <NotificationTemplateDialog
        open={notifTemplateModal.open}
        templateType={notifTemplateModal.type}
        fallbackTemplates={notificationTemplates}
        onOpenChange={open => setNotifTemplateModal(prev => ({ ...prev, open }))}
        onSaved={payload => {
          setNotificationTemplates(prev =>
            normalizeNotificationTemplates({
              ...prev,
              [payload.templateType]: payload.rawTemplate || payload.plainTemplate,
            }),
          )
          void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
        }}
      />

      <StoragePathPickerDialog
        open={strmOutputPickerOpen}
        onOpenChange={setStrmOutputPickerOpen}
        storage="local"
        initialPath={String(cfg.dir_strm_output || '').trim() || '/'}
        storageOptions={[{ value: 'local', label: '本地存储' }]}
        title="选择 STRM 本地输出根目录"
        description="选择本地存放 .strm 镜像目录树的根文件夹。"
        allowClear={false}
        onSelect={({ path }) => {
          setField('dir_strm_output', path)
          setStrmOutputPickerOpen(false)
        }}
      />

      <ConfirmDialog
        open={Boolean(pendingDelete)}
        onOpenChange={open => {
          if (!open && !deletingConfirm) setPendingDelete(null)
        }}
        title={pendingDelete?.title || '确认删除'}
        description={pendingDelete?.description}
        confirmText="确认删除"
        tone="danger"
        loading={deletingConfirm}
        onConfirm={executeConfirmedDelete}
      />
    </div>
  )
}
