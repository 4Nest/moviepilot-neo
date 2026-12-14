import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Check,
  ChevronDown,
  ChevronRight,
  Cloud,
  Cookie,
  Copy,
  FileCode2,
  FolderOpen,
  FolderTree,
  HardDrive,
  KeyRound,
  Link2,
  Power,
  QrCode,
  RefreshCw,
  Save,
  ScrollText,
  Settings,
  ShieldAlert,
  ShieldCheck,
  Square,
  Trash2,
  Upload,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
  Collapsible,
  DangerConfirmDialog,
  EmptyState,
  HeaderTab,
  Input,
  Label,
  NumberInput,
  ProgressBar,
  QueryErrorState,
  Select,
  Skeleton,
  StatusDot,
  Switch,
  Textarea,
  UnsavedChangesBar,
  cn,
  formatBytes,
  formatTimeMs,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import { formatCloudChannelLabel, formatTransferStateLabel } from '@/lib/displayLabels'
import { formatPercentSafe, normalizeNeoWarpMetrics, type RawNeoWarpMetrics } from '@/lib/formatMetrics'
import { resolveCloud115AvatarUrl } from '@/lib/mediaImage'
import type {
  CloudGuardStatus,
  EmbyDeleteConfirmItem,
  OfflineTaskTrack,
  ShareTreeNode,
} from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import {
  COOKIE_APP_OPTIONS,
  COOKIE_APP_SHORT_LABELS,
  Cloud115QrModal,
  extractCloud115CredentialMeta,
  type Cloud115ChannelStatusSnapshot,
  type Cloud115QrMode,
} from '@/features/settings/Cloud115QrPanel'
import { StrmManagementTab } from './StrmManagementTab'
import { SyncDeleteTab } from './SyncDeleteTab'
import { StoragePathPickerDialog } from '@/features/files/StoragePathPickerDialog'

type CloudTabId = 'cloud115' | 'strm' | 'neowarp' | 'sync-delete' | 'settings'

interface ApiWriteResult {
  success?: boolean
  message?: string
}

interface RawCloudGuardStatus extends CloudGuardStatus {
  tripped?: boolean
  reason?: string
  cooldown_end?: string
  frozen_p1_p2?: boolean
  openapi_cooling?: boolean
  openapi_tier?: number
  openapi_cooldown_end?: string
  openapi_reason?: string
  cookie_healthy?: boolean
}

interface Cloud115RateForm {
  channel_priority: 'cookie_first' | 'openapi_first' | 'openapi_only' | 'cookie_only'
  api_qps: number
  downurl_qps: number
  cloudguard_cooldown_min: number
}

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

interface NeoWarpConfigForm {
  port: number
  server_type: 'emby' | 'jellyfin'
  upstream_server: string
  upstream_url: string
  ip_bucket_mode: 'server_egress' | 'client_ip'
  lead_seconds: number
  ua_mode: 'off' | 'whitelist' | 'blacklist'
  ua_list: string
  disable_strm_transcode: boolean
  block_ffprobe: boolean
  web_cors_patch: boolean
  detail_preheat: boolean
  subtitle_srt_to_ass: boolean
}

interface StrmPolicyForm {
  strm_output_dir: string
  strm_url_template: string
  lifeevent_interval_sec: number
  audit_12libs_cron: string
  strm_follow_subtitles: boolean
}

interface MediaServerBrief {
  name?: string
  type?: string
  config?: { host?: string }
}

const DEFAULT_NEOWARP_FORM: NeoWarpConfigForm = {
  port: 8097,
  server_type: 'emby',
  upstream_server: 'Emby',
  upstream_url: '',
  ip_bucket_mode: 'server_egress',
  lead_seconds: 180,
  ua_mode: 'off',
  ua_list: 'Infuse,VidHub,SenPlayer,Emby',
  disable_strm_transcode: true,
  block_ffprobe: true,
  web_cors_patch: true,
  detail_preheat: true,
  subtitle_srt_to_ass: true,
}

// STRM 预设与可用变量标签（参照 Muvyo STRM 格式规范）
const STRM_TEMPLATE_PRESETS = [
  {
    id: 'minimal',
    label: '极简直读（推荐）',
    desc: '省略冗余 path 与 storage，直接保留完整可读文件名',
    template: '',
  },
  {
    id: 'explicit_minimal',
    label: '显式极简模板',
    desc: '显式固定 URL 结构，便于直观查阅或按需微调参数',
    template: '{{redirect_base}}/{{filename}}?pick_code={{pick_code}}&sig={{sig}}',
  },
  {
    id: 'full_compat',
    label: '全参数兼容',
    desc: '额外附带 storage 与相对 path 兜底参数',
    template: '{{redirect_base}}/{{filename}}?storage={{storage}}&pick_code={{pick_code}}&path={{path}}&sig={{sig}}',
  },
] as const

const STRM_TEMPLATE_TOKENS = [
  { token: '{{redirect_base}}', label: '反代基址' },
  { token: '{{filename}}', label: '可读文件名' },
  { token: '{{raw_filename}}', label: '原始文件名' },
  { token: '{{pick_code}}', label: '提取码' },
  { token: '{{sig}}', label: 'HMAC签名' },
  { token: '{{storage}}', label: '存储标识' },
  { token: '{{path}}', label: '相对路径' },
  { token: '{{share_code}}', label: '分享码' },
] as const

const DEFAULT_STRM_POLICY: StrmPolicyForm = {
  strm_output_dir: '/media/strm',
  strm_url_template: '',
  lifeevent_interval_sec: 120,
  audit_12libs_cron: '0 4 * * *',
  strm_follow_subtitles: true,
}

const DEFAULT_RATE_FORM: Cloud115RateForm = {
  channel_priority: 'cookie_first',
  api_qps: 2.5,
  downurl_qps: 1,
  cloudguard_cooldown_min: 30,
}

const DEFAULT_UPLOAD_POLICY: Cloud115UploadPolicyForm = {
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
}

function unwrapSettingValue(res: unknown): any {
  if (!res || typeof res !== 'object') return null
  const obj = res as Record<string, any>
  if (obj.data && typeof obj.data === 'object' && 'value' in obj.data) return obj.data.value
  if ('value' in obj) return obj.value
  return obj.data ?? null
}

function normalizePriority(raw?: unknown): Cloud115RateForm['channel_priority'] {
  const s = String(raw || '')
    .trim()
    .toLowerCase()
  if (s === 'openapi_first' || s === 'openapi_only' || s === 'cookie_only') return s
  return 'cookie_first'
}

function parseTabParam(raw?: string | null): CloudTabId | null {
  const s = String(raw || '')
    .trim()
    .toLowerCase()
  if (!s) return null
  if (s === 'strm') return 'strm'
  if (s === 'neowarp' || s === '302') return 'neowarp'
  if (s === 'sync-delete' || s === 'delete-confirm') return 'sync-delete'
  if (s === 'settings' || s === '115-settings' || s === 'config' || s === 'auth') return 'settings'
  if (s === 'cloud115' || s === '115') return 'cloud115'
  return null
}

function resolveTabFromUrl(searchParams: URLSearchParams, hash: string): CloudTabId {
  const fromQuery = parseTabParam(searchParams.get('tab'))
  if (fromQuery) return fromQuery
  const cleanedHash = hash.replace(/^#/, '').trim()
  if (cleanedHash) {
    if (cleanedHash.startsWith('tab=')) {
      const fromHashQuery = parseTabParam(cleanedHash.slice(4))
      if (fromHashQuery) return fromHashQuery
    }
    const fromHash = parseTabParam(cleanedHash)
    if (fromHash) return fromHash
  }
  return 'cloud115'
}

function formatCooldownEnd(raw?: string | null): string {
  if (!raw) return ''
  const ts = Date.parse(raw)
  if (Number.isNaN(ts) || ts <= 0) return ''
  const d = new Date(ts)
  if (d.getFullYear() <= 1970) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

function formatActiveChannelBadge(raw?: string | null): string {
  const s = String(raw || '')
    .trim()
    .toLowerCase()
  if (!s || s === 'none') return '未连接通道'
  return formatCloudChannelLabel(s)
}

function countDiffKeys<T extends Record<string, any>>(a: T, b: T): number {
  let count = 0
  for (const k of Object.keys(a) as Array<keyof T>) {
    if (a[k] !== b[k]) count += 1
  }
  return count
}

export default function CloudWorkbenchPage() {
  const formId = useId()
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)
  const location = useLocation()
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()

  const activeTab = resolveTabFromUrl(searchParams, location.hash)

  const setActiveTab = (next: string) => {
    const p = new URLSearchParams(searchParams)
    if (next === 'cloud115') p.delete('tab')
    else p.set('tab', next)
    const qs = p.toString()
    navigate({ pathname: location.pathname, search: qs ? `?${qs}` : '', hash: '' }, { replace: true })
  }

  // 115 授权弹窗状态与头像加载失败回退
  const [avatarErr, setAvatarErr] = useState(false)
  const [qrModal, setQrModal] = useState<{ open: boolean; mode: Cloud115QrMode }>({
    open: false,
    mode: 'oauth',
  })
  const openQrModal = (mode: Cloud115QrMode) => setQrModal({ open: true, mode })

  // 离线与分享表单状态
  const [offlineLinks, setOfflineLinks] = useState('')
  const [shareUrl, setShareUrl] = useState('')
  const [shareCode, setShareCode] = useState('')
  const [shareNodes, setShareNodes] = useState<ShareTreeNode[]>([])
  const [selectedShareIds, setSelectedShareIds] = useState<Record<string, boolean>>({})
  const [cleanOrphanOpen, setCleanOrphanOpen] = useState(false)
  const [stopWarpConfirmOpen, setStopWarpConfirmOpen] = useState(false)
  const [resetGuardConfirmOpen, setResetGuardConfirmOpen] = useState(false)
  const [syncDeleteDirtyCount, setSyncDeleteDirtyCount] = useState(0)

  // 115 速率防风控、秒传上传策略、Neo-Warp 反代参数与 STRM 同步策略表单状态及已保存基线
  const [rateForm, setRateForm] = useState<Cloud115RateForm>(DEFAULT_RATE_FORM)
  const [rateBaseline, setRateBaseline] = useState<Cloud115RateForm>(DEFAULT_RATE_FORM)
  const [uploadPolicy, setUploadPolicy] = useState<Cloud115UploadPolicyForm>(DEFAULT_UPLOAD_POLICY)
  const [uploadPolicyBaseline, setUploadPolicyBaseline] = useState<Cloud115UploadPolicyForm>(DEFAULT_UPLOAD_POLICY)
  const [neoWarpForm, setNeoWarpForm] = useState<NeoWarpConfigForm>(DEFAULT_NEOWARP_FORM)
  const [neoWarpBaseline, setNeoWarpBaseline] = useState<NeoWarpConfigForm>(DEFAULT_NEOWARP_FORM)
  const [strmPolicy, setStrmPolicy] = useState<StrmPolicyForm>(DEFAULT_STRM_POLICY)
  const [strmBaseline, setStrmBaseline] = useState<StrmPolicyForm>(DEFAULT_STRM_POLICY)
  const [strmOutputPickerOpen, setStrmOutputPickerOpen] = useState(false)
  const [rewriteConfirmOpen, setRewriteConfirmOpen] = useState(false)
  const [uploadAdvancedOpen, setUploadAdvancedOpen] = useState(false)

  // 表单水合守卫与最新服务端基线快照（防止后台 refetch 覆写未保存草稿）
  const rateHydratedRef = useRef(false)
  const strmHydratedRef = useRef(false)
  const neoWarpHydratedRef = useRef(false)
  const uploadHydratedRef = useRef(false)
  const latestRateServerRef = useRef<Cloud115RateForm | null>(null)
  const latestStrmServerRef = useRef<StrmPolicyForm | null>(null)
  const latestNeoWarpServerRef = useRef<NeoWarpConfigForm | null>(null)
  const latestUploadServerRef = useRef<Cloud115UploadPolicyForm | null>(null)
  const rateDirtyRef = useRef(0)
  const strmDirtyRef = useRef(0)
  const neoWarpDirtyRef = useRef(0)
  const uploadDirtyRef = useRef(0)

  // STRM 模板输入框 Ref（用于变量芯片在光标处精准插入）与存量转换中止控制器
  const strmTemplateInputRef = useRef<HTMLInputElement | null>(null)
  const rewriteAbortRef = useRef<AbortController | null>(null)

  useEffect(() => {
    return () => {
      rewriteAbortRef.current?.abort()
    }
  }, [])

  const guardQ = useQuery({
    queryKey: ['cloud', 'guard'],
    queryFn: async () => {
      const res = await api.get<RawCloudGuardStatus | { data?: RawCloudGuardStatus }>('cloud/guard')
      if (res && typeof res === 'object' && 'data' in res && res.data && typeof res.data === 'object') {
        return res.data
      }
      return res as RawCloudGuardStatus
    },
    refetchInterval: 10000,
  })

  // 读取脱敏后的凭据元数据（仅提取 AppID 与已绑定 Cookie 客户端列表，不接触明文密钥）
  const credsQ = useQuery({
    queryKey: ['cloud', 'credentials'],
    queryFn: async () => {
      const [credsRes, storagesRes] = await Promise.all([
        api.get('system/setting/Cloud115Credentials').catch(() => null),
        api.get('system/setting/Storages').catch(() => null),
      ])
      return extractCloud115CredentialMeta(unwrapSettingValue(credsRes), unwrapSettingValue(storagesRes))
    },
    enabled: activeTab === 'cloud115' || activeTab === 'settings',
  })

  // 读取 115 速率与防风控配置（直连 system/setting/U115StrmConfig + Cloud115Config + system/env）
  const rateConfigQ = useQuery({
    queryKey: ['cloud', 'u115-rate-config'],
    queryFn: async () => {
      const [envRes, strmCfgRes, cloudCfgRes, strmOverviewRes] = await Promise.all([
        api.get<Record<string, any>>('system/env').catch(() => null),
        api.get('system/setting/U115StrmConfig').catch(() => null),
        api.get('system/setting/Cloud115Config').catch(() => null),
        api
          .get<{ data?: { config?: { strm_output_dir?: string } }; config?: { strm_output_dir?: string } }>(
            'cloud/strm/overview',
          )
          .catch(() => null),
      ])
      const effectiveStrmRoot = String(
        strmOverviewRes?.data?.config?.strm_output_dir || strmOverviewRes?.config?.strm_output_dir || '',
      ).trim()
      const env =
        envRes && typeof envRes === 'object' && 'data' in envRes && envRes.data && typeof envRes.data === 'object'
          ? (envRes.data as Record<string, any>)
          : envRes && typeof envRes === 'object'
            ? (envRes as Record<string, any>)
            : {}
      const rawStrm = unwrapSettingValue(strmCfgRes)
      const rawCloud = unwrapSettingValue(cloudCfgRes)
      const u115StrmObj = rawStrm && typeof rawStrm === 'object' && !Array.isArray(rawStrm) ? rawStrm : {}
      const mergedObj = {
        ...(rawCloud && typeof rawCloud === 'object' && !Array.isArray(rawCloud) ? rawCloud : {}),
        ...u115StrmObj,
      }
      const envLookup = (k: string) => env[k] ?? env[k.toUpperCase()] ?? env[k.toLowerCase()]
      const rawPriority =
        mergedObj.channel_priority ||
        mergedObj.u115_channel_priority ||
        envLookup('U115_AUTH_MODE') ||
        DEFAULT_RATE_FORM.channel_priority
      const rawApiQps = Number(mergedObj.api_qps ?? mergedObj.u115_api_qps ?? envLookup('U115_QPS_LIMIT'))
      const rawDownQps = Number(mergedObj.downurl_qps ?? mergedObj.u115_downurl_qps ?? envLookup('U115_DOWNURL_QPS'))
      const rawCooldown = Number(mergedObj.cloudguard_cooldown_min)

      return {
        rawU115StrmConfig: u115StrmObj as Record<string, any>,
        form: {
          channel_priority: normalizePriority(rawPriority),
          api_qps: Number.isFinite(rawApiQps) && rawApiQps > 0 ? rawApiQps : DEFAULT_RATE_FORM.api_qps,
          downurl_qps: Number.isFinite(rawDownQps) && rawDownQps > 0 ? rawDownQps : DEFAULT_RATE_FORM.downurl_qps,
          cloudguard_cooldown_min:
            Number.isFinite(rawCooldown) && rawCooldown > 0 ? rawCooldown : DEFAULT_RATE_FORM.cloudguard_cooldown_min,
        } satisfies Cloud115RateForm,
        strmPolicy: {
          strm_output_dir: String(
            u115StrmObj.strm_output_dir ||
              u115StrmObj.dir_strm_output ||
              effectiveStrmRoot ||
              DEFAULT_STRM_POLICY.strm_output_dir,
          ),
          strm_url_template: String(u115StrmObj.strm_url_template || u115StrmObj.dir_strm_template || ''),
          lifeevent_interval_sec:
            Number.isFinite(Number(u115StrmObj.lifeevent_interval_sec)) && Number(u115StrmObj.lifeevent_interval_sec) >= 30
              ? Number(u115StrmObj.lifeevent_interval_sec)
              : DEFAULT_STRM_POLICY.lifeevent_interval_sec,
          audit_12libs_cron: String(u115StrmObj.audit_12libs_cron || DEFAULT_STRM_POLICY.audit_12libs_cron),
          strm_follow_subtitles:
            typeof u115StrmObj.strm_follow_subtitles === 'boolean'
              ? u115StrmObj.strm_follow_subtitles
              : DEFAULT_STRM_POLICY.strm_follow_subtitles,
        } satisfies StrmPolicyForm,
      }
    },
    enabled: activeTab === 'settings',
  })

  useEffect(() => {
    if (rateConfigQ.data?.form) {
      latestRateServerRef.current = rateConfigQ.data.form
      if (rateDirtyRef.current === 0) {
        setRateForm(rateConfigQ.data.form)
        setRateBaseline(rateConfigQ.data.form)
        rateHydratedRef.current = true
      }
    }
    if (rateConfigQ.data?.strmPolicy) {
      latestStrmServerRef.current = rateConfigQ.data.strmPolicy
      if (strmDirtyRef.current === 0) {
        setStrmPolicy(rateConfigQ.data.strmPolicy)
        setStrmBaseline(rateConfigQ.data.strmPolicy)
        strmHydratedRef.current = true
      }
    }
  }, [rateConfigQ.data])

  // 读取 Neo-Warp 302 反代参数与上游 Emby/Jellyfin 列表
  const neoWarpConfigQ = useQuery({
    queryKey: ['mediaproxy', 'config-workbench'],
    queryFn: async () => {
      const [mpRes, msRes, envRes] = await Promise.all([
        api.get('mediaproxy/config', { reveal: '1' }).catch(() => null),
        api.get('system/setting/MediaServers').catch(() => null),
        api.get<Record<string, any>>('system/env').catch(() => null),
      ])
      const mp = unwrapSettingValue(mpRes) as Record<string, any> | null
      const rawMs = unwrapSettingValue(msRes)
      const servers: MediaServerBrief[] = Array.isArray(rawMs)
        ? rawMs.filter(
            (s: any) => s && ['emby', 'jellyfin'].includes(String(s.type || '').trim().toLowerCase()),
          )
        : []
      const env =
        envRes && typeof envRes === 'object' && 'data' in envRes && envRes.data && typeof envRes.data === 'object'
          ? (envRes.data as Record<string, any>)
          : envRes && typeof envRes === 'object'
            ? (envRes as Record<string, any>)
            : {}

      let port = DEFAULT_NEOWARP_FORM.port
      if (mp && typeof mp.listen_addr === 'string' && mp.listen_addr.includes(':')) {
        const parsed = Number(mp.listen_addr.split(':').pop())
        if (Number.isFinite(parsed) && parsed > 0) port = parsed
      } else if (mp && Number.isFinite(Number(mp.listen_port)) && Number(mp.listen_port) > 0) {
        port = Number(mp.listen_port)
      } else if (Number.isFinite(Number(env.NEOWARP_PORT)) && Number(env.NEOWARP_PORT) > 0) {
        port = Number(env.NEOWARP_PORT)
      }

      const rawType = String(mp?.server_type || servers[0]?.type || 'emby').toLowerCase()
      const serverType: 'emby' | 'jellyfin' = rawType === 'jellyfin' ? 'jellyfin' : 'emby'
      const rawBucket = String(mp?.ip_bucket_mode || '').trim().toLowerCase()
      const ipBucket: 'server_egress' | 'client_ip' = rawBucket === 'client_ip' ? 'client_ip' : 'server_egress'
      const rawUaMode = String(mp?.client_filter_mode || '').trim().toLowerCase()
      const uaMode: 'off' | 'whitelist' | 'blacklist' =
        rawUaMode === 'whitelist' || rawUaMode === 'blacklist' ? rawUaMode : 'off'
      const leadRaw = Number(mp?.prewarm_lead_seconds ?? mp?.preheat_lead_seconds)

      return {
        servers,
        form: {
          port,
          server_type: serverType,
          upstream_server: String(mp?.server_name || servers[0]?.name || 'Emby'),
          upstream_url: String(mp?.upstream_url || servers[0]?.config?.host || ''),
          ip_bucket_mode: ipBucket,
          lead_seconds: Number.isFinite(leadRaw) && leadRaw >= 30 ? leadRaw : DEFAULT_NEOWARP_FORM.lead_seconds,
          ua_mode: uaMode,
          ua_list: Array.isArray(mp?.client_filter_patterns) && mp.client_filter_patterns.length > 0
            ? mp.client_filter_patterns.join(',')
            : DEFAULT_NEOWARP_FORM.ua_list,
          disable_strm_transcode:
            typeof mp?.disable_transcode_for_strm === 'boolean'
              ? mp.disable_transcode_for_strm
              : DEFAULT_NEOWARP_FORM.disable_strm_transcode,
          block_ffprobe:
            typeof mp?.block_ffprobe_on_hit === 'boolean'
              ? mp.block_ffprobe_on_hit
              : DEFAULT_NEOWARP_FORM.block_ffprobe,
          web_cors_patch:
            typeof mp?.modify_base_html_player === 'boolean'
              ? mp.modify_base_html_player
              : DEFAULT_NEOWARP_FORM.web_cors_patch,
          detail_preheat:
            typeof mp?.prewarm_on_detail === 'boolean'
              ? mp.prewarm_on_detail
              : DEFAULT_NEOWARP_FORM.detail_preheat,
          subtitle_srt_to_ass:
            typeof mp?.enable_emby_srt_to_ass === 'boolean'
              ? mp.enable_emby_srt_to_ass
              : DEFAULT_NEOWARP_FORM.subtitle_srt_to_ass,
        } satisfies NeoWarpConfigForm,
      }
    },
    enabled: activeTab === 'neowarp',
  })

  useEffect(() => {
    if (neoWarpConfigQ.data?.form) {
      latestNeoWarpServerRef.current = neoWarpConfigQ.data.form
      if (neoWarpDirtyRef.current === 0) {
        setNeoWarpForm(neoWarpConfigQ.data.form)
        setNeoWarpBaseline(neoWarpConfigQ.data.form)
        neoWarpHydratedRef.current = true
      }
    }
  }, [neoWarpConfigQ.data])

  // 读取 115 秒传与上传策略（直连 GET cloud115/upload-policy）
  const uploadPolicyQ = useQuery({
    queryKey: ['cloud115', 'upload-policy'],
    queryFn: async () => {
      const res: any = await api.get('cloud115/upload-policy').catch(() => null)
      return (res?.data || res || null) as Partial<Cloud115UploadPolicyForm> | null
    },
    enabled: activeTab === 'settings',
  })

  useEffect(() => {
    const d = uploadPolicyQ.data
    if (!d || typeof d !== 'object') return
    const merged: Cloud115UploadPolicyForm = {
      ...DEFAULT_UPLOAD_POLICY,
      non_rapid_strategy:
        d.non_rapid_strategy === 'delay_then_upload' || d.non_rapid_strategy === 'rapid_only'
          ? d.non_rapid_strategy
          : 'direct',
      check_instant_upload:
        typeof d.check_instant_upload === 'boolean' ? d.check_instant_upload : DEFAULT_UPLOAD_POLICY.check_instant_upload,
      delay_upload_seconds:
        typeof d.delay_upload_seconds === 'number' ? d.delay_upload_seconds : DEFAULT_UPLOAD_POLICY.delay_upload_seconds,
      instant_check_interval:
        typeof d.instant_check_interval === 'number' ? d.instant_check_interval : DEFAULT_UPLOAD_POLICY.instant_check_interval,
      instant_check_count:
        typeof d.instant_check_count === 'number' ? d.instant_check_count : DEFAULT_UPLOAD_POLICY.instant_check_count,
      small_file_threshold_mb:
        typeof d.small_file_threshold_mb === 'number' ? d.small_file_threshold_mb : DEFAULT_UPLOAD_POLICY.small_file_threshold_mb,
      pre_upload_local_strm:
        typeof d.pre_upload_local_strm === 'boolean' ? d.pre_upload_local_strm : DEFAULT_UPLOAD_POLICY.pre_upload_local_strm,
      max_upload_tasks: typeof d.max_upload_tasks === 'number' ? d.max_upload_tasks : DEFAULT_UPLOAD_POLICY.max_upload_tasks,
      upload_retry_count: typeof d.upload_retry_count === 'number' ? d.upload_retry_count : DEFAULT_UPLOAD_POLICY.upload_retry_count,
      upload_retry_interval:
        typeof d.upload_retry_interval === 'number' ? d.upload_retry_interval : DEFAULT_UPLOAD_POLICY.upload_retry_interval,
    }
    latestUploadServerRef.current = merged
    if (uploadDirtyRef.current === 0) {
      setUploadPolicy(merged)
      setUploadPolicyBaseline(merged)
      uploadHydratedRef.current = true
    }
  }, [uploadPolicyQ.data])

  const warpQ = useQuery({
    queryKey: ['mediaproxy', 'metrics'],
    queryFn: async () => normalizeNeoWarpMetrics(await api.get<RawNeoWarpMetrics>('mediaproxy/metrics')),
    refetchInterval: 10000,
  })

  const offlineQ = useQuery({
    queryKey: ['cloud', 'offline'],
    queryFn: async () => {
      const res: any = await api.get('cloud/offline/tasks')
      const list = Array.isArray(res)
        ? res
        : Array.isArray(res?.items)
          ? res.items
          : Array.isArray(res?.data)
            ? res.data
            : Array.isArray(res?.data?.items)
              ? res.data.items
              : []
      return list as OfflineTaskTrack[]
    },
    enabled: activeTab === 'cloud115',
  })

  const deleteConfirmQ = useQuery({
    queryKey: ['cloud', 'emby-delete-confirm'],
    queryFn: async () => {
      const res: any = await api.get('cloud/emby-delete-confirm')
      const list = Array.isArray(res)
        ? res
        : Array.isArray(res?.items)
          ? res.items
          : Array.isArray(res?.data)
            ? res.data
            : Array.isArray(res?.data?.items)
              ? res.data.items
              : []
      return list as EmbyDeleteConfirmItem[]
    },
  })

  // Mutations
  const resetGuardMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('cloud/guard/reset', {}),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '解除 115 冷却失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      setResetGuardConfirmOpen(false)
      toast.success(res?.message || '已解除 115 风控冷却')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '解除 115 冷却失败'),
  })

  const saveRateMut = useMutation({
    mutationFn: async () => {
      const apiQps = Math.max(0.5, Number(rateForm.api_qps) || DEFAULT_RATE_FORM.api_qps)
      const downurlQps = Math.max(0.5, Number(rateForm.downurl_qps) || DEFAULT_RATE_FORM.downurl_qps)
      const cooldownMin = Math.max(
        1,
        Number(rateForm.cloudguard_cooldown_min) || DEFAULT_RATE_FORM.cloudguard_cooldown_min,
      )
      const [cfgRes, envRes] = await Promise.all([
        api.post<ApiWriteResult>('system/setting/U115StrmConfig', {
          ...(rateConfigQ.data?.rawU115StrmConfig || {}),
          channel_priority: rateForm.channel_priority,
          api_qps: apiQps,
          downurl_qps: downurlQps,
          cloudguard_cooldown_min: cooldownMin,
        }),
        api.post<ApiWriteResult>('system/env', {
          U115_AUTH_MODE: rateForm.channel_priority,
          U115_QPS_LIMIT: apiQps,
          U115_DOWNURL_QPS: downurlQps,
        }),
      ])
      const err1 = getApiFailureMessage(cfgRes, '保存 115 速率配置失败')
      if (err1) throw new Error(err1)
      const err2 = getApiFailureMessage(envRes, '同步 115 速率环境变量失败')
      if (err2) throw new Error(err2)
    },
    onSuccess: () => {
      setRateBaseline(rateForm)
      latestRateServerRef.current = rateForm
      toast.success('115 速率与风控参数已保存')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'u115-rate-config'] })
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
      void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存 115 速率与风控配置失败'),
  })

  const saveUploadPolicyMut = useMutation({
    mutationFn: async () => {
      const res = await api.put<ApiWriteResult>('cloud115/upload-policy', uploadPolicy)
      const errMsg = getApiFailureMessage(res, '保存 115 秒传与上传策略失败')
      if (errMsg) throw new Error(errMsg)
      return res
    },
    onSuccess: res => {
      setUploadPolicyBaseline(uploadPolicy)
      latestUploadServerRef.current = uploadPolicy
      toast.success(res?.message || '115 秒传与上传策略已保存并生效')
      void queryClient.invalidateQueries({ queryKey: ['cloud115', 'upload-policy'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存 115 秒传与上传策略失败'),
  })

  const buildNeoWarpPayload = () => ({
    listen_addr: `:${Number(neoWarpForm.port) || DEFAULT_NEOWARP_FORM.port}`,
    server_name: neoWarpForm.upstream_server || 'Emby',
    server_type: neoWarpForm.server_type === 'jellyfin' ? 'jellyfin' : 'emby',
    upstream_url: neoWarpForm.upstream_url.trim(),
    default_storage: 'u115',
    block_ffprobe_on_hit: Boolean(neoWarpForm.block_ffprobe),
    disable_transcode_for_strm: Boolean(neoWarpForm.disable_strm_transcode),
    ip_bucket_mode: neoWarpForm.ip_bucket_mode || 'server_egress',
    prewarm_on_detail: Boolean(neoWarpForm.detail_preheat),
    prewarm_on_progress: true,
    prewarm_lead_seconds: Math.max(30, Number(neoWarpForm.lead_seconds) || DEFAULT_NEOWARP_FORM.lead_seconds),
    modify_base_html_player: Boolean(neoWarpForm.web_cors_patch),
    enable_emby_srt_to_ass: Boolean(neoWarpForm.subtitle_srt_to_ass),
    client_filter_mode: neoWarpForm.ua_mode || 'off',
    client_filter_patterns: String(neoWarpForm.ua_list || '')
      .split(',')
      .map(s => s.trim())
      .filter(Boolean),
  })

  const saveNeoWarpMut = useMutation({
    mutationFn: async () => {
      const port = Number(neoWarpForm.port) || DEFAULT_NEOWARP_FORM.port
      const [cfgRes, envRes] = await Promise.all([
        api.post<ApiWriteResult>('mediaproxy/config', buildNeoWarpPayload()),
        api.post<ApiWriteResult>('system/env', { NEOWARP_PORT: port }),
      ])
      const err1 = getApiFailureMessage(cfgRes, '保存 Neo-Warp 302 反代配置失败')
      if (err1) throw new Error(err1)
      const err2 = getApiFailureMessage(envRes, '同步反代端口环境变量失败')
      if (err2) throw new Error(err2)
    },
    onSuccess: () => {
      setNeoWarpBaseline(neoWarpForm)
      latestNeoWarpServerRef.current = neoWarpForm
      toast.success('Neo-Warp 302 反代配置已保存')
      void queryClient.invalidateQueries({ queryKey: ['mediaproxy'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存 Neo-Warp 302 反代配置失败'),
  })

  const [strmDraftPreview, setStrmDraftPreview] = useState('')
  const [strmRewriteResult, setStrmRewriteResult] = useState<{
    total: number
    updated: number
    unchanged: number
    skipped_missing: number
    failed: number
    duration_ms: number
  } | null>(null)
  const strmPreviewQ = useQuery({
    queryKey: ['cloud', 'strm', 'preview', strmPolicy.strm_url_template],
    queryFn: async () => {
      const res: any = await api.get('cloud/strm/overview', { template: strmPolicy.strm_url_template })
      return {
        sampleUrl: String(res?.data?.sample_strm_url || res?.sample_strm_url || ''),
        totalStrm: Number(res?.data?.total_strm ?? res?.total_strm ?? 0) || 0,
      }
    },
    enabled: activeTab === 'settings' || activeTab === 'strm',
  })

  useEffect(() => {
    if (typeof strmPreviewQ.data?.sampleUrl === 'string' && strmPreviewQ.data.sampleUrl) {
      setStrmDraftPreview(strmPreviewQ.data.sampleUrl)
    }
  }, [strmPreviewQ.data])

  const strmOverviewTotal = strmPreviewQ.data?.totalStrm ?? 0

  const rewriteStrmMut = useMutation({
    mutationFn: () => {
      rewriteAbortRef.current?.abort()
      const controller = new AbortController()
      rewriteAbortRef.current = controller
      return api.post<{
        success?: boolean
        message?: string
        data?: {
          stats?: {
            total: number
            updated: number
            unchanged: number
            skipped_missing: number
            failed: number
            duration_ms: number
          }
          sample_strm_url?: string
        }
      }>(
        'cloud/strm/rewrite',
        {
          save_template: true,
          strm_url_template: strmPolicy.strm_url_template,
        },
        { signal: controller.signal },
      )
    },
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '批量转换存量 STRM 失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      if (res?.data?.stats) setStrmRewriteResult(res.data.stats)
      if (res?.data?.sample_strm_url) setStrmDraftPreview(res.data.sample_strm_url)
      setStrmBaseline(strmPolicy)
      latestStrmServerRef.current = strmPolicy
      toast.success(res?.message || '存量 STRM 格式转换已完成（已保持修改时间不变）')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'u115-rate-config'] })
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: err => {
      if (err instanceof Error && err.name === 'AbortError') {
        toast.info('已中止存量 STRM 格式转换（已写入文件保持原子完整）')
        void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
        return
      }
      toast.error(err instanceof Error ? err.message : '转换失败')
    },
    onSettled: () => {
      rewriteAbortRef.current = null
    },
  })

  const handleCancelRewriteStrm = () => {
    if (!rewriteAbortRef.current) return
    rewriteAbortRef.current.abort()
  }

  const insertStrmTemplateToken = (token: string) => {
    const input = strmTemplateInputRef.current
    const rawCur = strmPolicy.strm_url_template
    if (!rawCur.trim()) {
      const baseInit = '{{redirect_base}}/{{filename}}?pick_code={{pick_code}}&sig={{sig}}'
      const nextVal = baseInit.includes(token) ? baseInit : `${baseInit}${token}`
      setStrmPolicy(prev => ({ ...prev, strm_url_template: nextVal }))
      requestAnimationFrame(() => {
        if (!input) return
        input.focus()
        input.setSelectionRange(nextVal.length, nextVal.length)
      })
      return
    }
    const start = input?.selectionStart ?? rawCur.length
    const end = input?.selectionEnd ?? rawCur.length
    const nextVal = `${rawCur.slice(0, start)}${token}${rawCur.slice(end)}`
    const nextCursor = start + token.length
    setStrmPolicy(prev => ({ ...prev, strm_url_template: nextVal }))
    requestAnimationFrame(() => {
      if (!input) return
      input.focus()
      input.setSelectionRange(nextCursor, nextCursor)
    })
  }

  const saveStrmPolicyMut = useMutation({
    mutationFn: async () => {
      const interval = Math.max(30, Number(strmPolicy.lifeevent_interval_sec) || DEFAULT_STRM_POLICY.lifeevent_interval_sec)
      const res = await api.post<ApiWriteResult>('system/setting/U115StrmConfig', {
        ...(rateConfigQ.data?.rawU115StrmConfig || {}),
        strm_output_dir: strmPolicy.strm_output_dir.trim() || DEFAULT_STRM_POLICY.strm_output_dir,
        strm_url_template: strmPolicy.strm_url_template.trim(),
        strm_follow_subtitles: Boolean(strmPolicy.strm_follow_subtitles),
        lifeevent_interval_sec: interval,
        audit_12libs_cron: strmPolicy.audit_12libs_cron.trim() || DEFAULT_STRM_POLICY.audit_12libs_cron,
      })
      const errMsg = getApiFailureMessage(res, '保存 STRM 与云端变更同步策略失败')
      if (errMsg) throw new Error(errMsg)
    },
    onSuccess: () => {
      setStrmBaseline(strmPolicy)
      latestStrmServerRef.current = strmPolicy
      toast.success('STRM 与云端变更同步策略已保存')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'u115-rate-config'] })
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存 STRM 与云端变更同步策略失败'),
  })

  const toggleWarpMut = useMutation({
    mutationFn: (nextEnabled: boolean) =>
      nextEnabled
        ? api.post<ApiWriteResult>('mediaproxy/start', buildNeoWarpPayload())
        : api.post<ApiWriteResult>('mediaproxy/stop'),
    onSuccess: (res, nextEnabled) => {
      const errMsg = getApiFailureMessage(res, nextEnabled ? '启动 302 反代失败' : '停止 302 反代失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      if (!nextEnabled) setStopWarpConfirmOpen(false)
      toast.success(res?.message || (nextEnabled ? '已启动 302 反代服务' : '已停止 302 反代服务'))
      void queryClient.invalidateQueries({ queryKey: ['mediaproxy'] })
    },
    onError: (err, nextEnabled) =>
      toast.error(err instanceof Error ? err.message : nextEnabled ? '启动 302 反代失败' : '停止 302 反代失败'),
  })

  const submitOfflineMut = useMutation({
    mutationFn: () =>
      api.post<ApiWriteResult>('cloud/offline/submit', {
        urls: offlineLinks
          .split('\n')
          .map(s => s.trim())
          .filter(Boolean),
      }),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '提交离线任务失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已提交离线任务')
      setOfflineLinks('')
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'offline'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '提交离线失败'),
  })

  const parseShareMut = useMutation({
    mutationFn: () =>
      api.post<{ success?: boolean; message?: string; nodes?: ShareTreeNode[]; data?: ShareTreeNode[] }>(
        'cloud/share/tree',
        {
          share_url: shareUrl.trim(),
          receive_code: shareCode.trim() || undefined,
        },
      ),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '解析分享链接失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      const nodes = res?.nodes || res?.data || []
      setShareNodes(nodes)
      const allSel: Record<string, boolean> = {}
      nodes.forEach(n => {
        allSel[n.file_id] = true
      })
      setSelectedShareIds(allSel)
      toast.success(`已解析目录树（${nodes.length} 项）`)
    },
    onError: err => toast.error(err instanceof Error ? err.message : '解析分享链接失败'),
  })

  const transferShareMut = useMutation({
    mutationFn: (mode: 'transfer' | 'share_mount') =>
      api.post<ApiWriteResult>(mode === 'share_mount' ? 'cloud/share/mount' : 'cloud/share/transfer', {
        share_url: shareUrl.trim(),
        receive_code: shareCode.trim() || undefined,
        file_ids: Object.entries(selectedShareIds)
          .filter(([, checked]) => checked)
          .map(([id]) => id),
      }),
    onSuccess: (res, mode) => {
      const errMsg = getApiFailureMessage(res, mode === 'share_mount' ? '直挂 STRM 失败' : '转存整理失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || (mode === 'share_mount' ? '已直挂 STRM' : '已提交转存并整理'))
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    },
    onError: (err, mode) =>
      toast.error(err instanceof Error ? err.message : mode === 'share_mount' ? '直挂 STRM 失败' : '转存整理失败'),
  })

  const lifeEventMut = useMutation({
    mutationFn: () => api.post<ApiWriteResult>('cloud/lifeevent/sync'),
    onSuccess: res => {
      const errMsg = getApiFailureMessage(res, '触发目录增量同步失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || '已触发目录增量同步')
      void queryClient.invalidateQueries({ queryKey: ['cloud'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发同步失败'),
  })

  const runAuditMut = useMutation({
    mutationFn: (cleanOrphans: boolean) =>
      api.post<ApiWriteResult>('cloud/strm/audit/run', { clean_orphans: cleanOrphans }),
    onSuccess: (res, clean) => {
      const errMsg = getApiFailureMessage(res, clean ? '清理失效死链失败' : '巡检失败')
      if (errMsg) {
        toast.error(errMsg)
        return
      }
      toast.success(res?.message || (clean ? '已清理失效 STRM' : '巡检已完成'))
      setCleanOrphanOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm', 'audit'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '巡检失败'),
  })

  const guard = guardQ.data
  const account = guard?.account
  const hasOpenAPI = Boolean(guard?.has_openapi || account?.has_openapi || account?.user_name)
  const cookieApps = useMemo(() => credsQ.data?.cookieApps || [], [credsQ.data?.cookieApps])
  const hasCookie = Boolean(guard?.has_cookie || account?.has_cookie || cookieApps.length > 0)
  const isCloudAuthorized = hasOpenAPI || hasCookie
  const guardTripped = Boolean(guard?.tripped || guard?.state === 'cooldown')
  const openApiCooling = Boolean(!guardTripped && (guard?.openapi_cooling || guard?.state === 'openapi_cooldown'))
  const guardStatusTone: 'ok' | 'warn' | 'err' | 'idle' = guardTripped
    ? 'err'
    : !isCloudAuthorized
      ? 'idle'
      : openApiCooling || guard?.state === 'degraded'
        ? 'warn'
        : 'ok'
  const guardStatusLabel = guardTripped
    ? '冷却保护中'
    : openApiCooling
      ? `OpenAPI 冷却 L${guard?.openapi_tier || 1}`
      : !isCloudAuthorized
        ? '未授权'
        : guard?.state === 'degraded'
          ? '单通道运行'
          : '通道正常'
  const guardCooldownText = formatCooldownEnd(
    guardTripped ? guard?.cooldown_end || guard?.cooldown_until : guard?.openapi_cooldown_end,
  )
  // 115 三档优先级通道累计执行数：直链播放(P0) > 上传离线(P1) > 目录巡检(P2)
  const channelQueueSummary = `直链 ${guard?.p0_queue ?? 0} · 上传 ${guard?.p1_queue ?? 0} · 巡检 ${guard?.p2_queue ?? 0}`
  const channelQueueTitle = `直链播放通道（P0）${guard?.p0_queue ?? 0} · 上传离线通道（P1）${guard?.p1_queue ?? 0} · 目录巡检通道（P2）${guard?.p2_queue ?? 0}`
  const warp = warpQ.data
  const deleteRecords = deleteConfirmQ.data || []
  const pendingDeletesCount = deleteRecords.filter(i => i.status === 'pending').length

  const openApiAppId = credsQ.data?.appId || ''
  const cookieAppsSummary = cookieApps.map(a => COOKIE_APP_SHORT_LABELS[a]).join(' / ')

  const channelSnapshot = useMemo<Cloud115ChannelStatusSnapshot>(
    () => ({
      hasOpenAPI,
      hasCookie,
      userName: account?.user_name,
      vipLevel: account?.vip_level,
      appId: openApiAppId || undefined,
      cookieApps,
    }),
    [account?.user_name, account?.vip_level, cookieApps, hasCookie, hasOpenAPI, openApiAppId],
  )

  const spaceUsedPct =
    account && (account.total || 0) > 0
      ? Math.min(100, Math.max(0, Math.round(((account.used || 0) / (account.total || 1)) * 100)))
      : 0

  const defaultAuthModalMode: Cloud115QrMode = hasOpenAPI && !hasCookie ? 'cookie' : 'oauth'

  const neoWarpServers = useMemo(() => neoWarpConfigQ.data?.servers || [], [neoWarpConfigQ.data?.servers])
  const selectedNeoWarpServer = useMemo(() => {
    const normalizeUrl = (u: string) => u.trim().replace(/\/+$/, '').toLowerCase()
    const currentUrl = normalizeUrl(neoWarpForm.upstream_url || '')
    if (currentUrl) {
      const byUrl = neoWarpServers.find(s => s.name && normalizeUrl(String(s.config?.host || '')) === currentUrl)
      return byUrl?.name ? String(byUrl.name) : undefined
    }
    const byName = neoWarpServers.find(s => s.name && String(s.name) === neoWarpForm.upstream_server)
    return byName?.name ? String(byName.name) : undefined
  }, [neoWarpForm.upstream_server, neoWarpForm.upstream_url, neoWarpServers])

  const refreshActiveTab = () => {
    void guardQ.refetch()
    void warpQ.refetch()
    if (activeTab === 'cloud115') {
      void offlineQ.refetch()
      void credsQ.refetch()
    }
    if (activeTab === 'strm') {
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'strm'] })
    }
    if (activeTab === 'sync-delete') {
      void deleteConfirmQ.refetch()
      void queryClient.invalidateQueries({ queryKey: ['cloud', 'sync-delete'] })
    }
    if (activeTab === 'neowarp') {
      void neoWarpConfigQ.refetch()
    }
    if (activeTab === 'settings') {
      void credsQ.refetch()
      void rateConfigQ.refetch()
      void uploadPolicyQ.refetch()
    }
  }

  const neoWarpDirtyRaw = useMemo(
    () => countDiffKeys(neoWarpForm, neoWarpBaseline),
    [neoWarpBaseline, neoWarpForm],
  )
  const neoWarpDirtyCount = activeTab === 'neowarp' ? neoWarpDirtyRaw : 0
  const rateDirtyCount = useMemo(() => countDiffKeys(rateForm, rateBaseline), [rateBaseline, rateForm])
  const strmDirtyCount = useMemo(() => countDiffKeys(strmPolicy, strmBaseline), [strmBaseline, strmPolicy])
  const uploadDirtyCount = useMemo(
    () => countDiffKeys(uploadPolicy, uploadPolicyBaseline),
    [uploadPolicy, uploadPolicyBaseline],
  )
  rateDirtyRef.current = rateDirtyCount
  strmDirtyRef.current = strmDirtyCount
  neoWarpDirtyRef.current = neoWarpDirtyRaw
  uploadDirtyRef.current = uploadDirtyCount

  const settingsDirtyCount = useMemo(
    () => (activeTab === 'settings' ? rateDirtyCount + strmDirtyCount + uploadDirtyCount : 0),
    [activeTab, rateDirtyCount, strmDirtyCount, uploadDirtyCount],
  )
  const activeDirtyCount =
    activeTab === 'neowarp'
      ? neoWarpDirtyCount
      : activeTab === 'settings'
        ? settingsDirtyCount
        : activeTab === 'sync-delete'
          ? syncDeleteDirtyCount
          : 0

  const discardActiveTabChanges = () => {
    if (activeTab === 'neowarp') {
      const target = latestNeoWarpServerRef.current ?? neoWarpBaseline
      setNeoWarpForm(target)
      setNeoWarpBaseline(target)
    } else if (activeTab === 'settings') {
      const rateTarget = latestRateServerRef.current ?? rateBaseline
      const strmTarget = latestStrmServerRef.current ?? strmBaseline
      const uploadTarget = latestUploadServerRef.current ?? uploadPolicyBaseline
      setRateForm(rateTarget)
      setRateBaseline(rateTarget)
      setStrmPolicy(strmTarget)
      setStrmBaseline(strmTarget)
      setUploadPolicy(uploadTarget)
      setUploadPolicyBaseline(uploadTarget)
    } else if (activeTab === 'sync-delete') {
      setSyncDeleteDirtyCount(0)
    }
  }

  const saveAllDirtySettings = async () => {
    const tasks: Array<Promise<unknown>> = []
    if (rateDirtyCount > 0) tasks.push(saveRateMut.mutateAsync())
    if (strmDirtyCount > 0) tasks.push(saveStrmPolicyMut.mutateAsync())
    if (uploadDirtyCount > 0) tasks.push(saveUploadPolicyMut.mutateAsync())
    if (tasks.length > 0) {
      await Promise.all(tasks)
    }
  }

  const { confirmLeave, guardDialog } = useUnsavedGuard(activeDirtyCount > 0, { count: activeDirtyCount })

  const handleTabChange = (next: string) => {
    if (next === activeTab) return
    confirmLeave(() => {
      discardActiveTabChanges()
      setActiveTab(next)
    })
  }

  return (
    <div className="space-y-4">
      <HeaderTab
        title="115 云盘与 STRM"
        items={[
          { value: 'cloud115', label: '115 网盘', icon: <Cloud /> },
          { value: 'strm', label: 'STRM 维护', icon: <FileCode2 /> },
          { value: 'neowarp', label: '302 反代', icon: <Zap /> },
          {
            value: 'sync-delete',
            label: '同步删除',
            icon: <Trash2 />,
            badge: pendingDeletesCount > 0 ? pendingDeletesCount : undefined,
          },
          { value: 'settings', label: '参数设置', icon: <Settings /> },
        ]}
        value={activeTab}
        onChange={handleTabChange}
        append={
          <>
            <Button
              size="sm"
              variant="ghost"
              className="mp-touch-target"
              aria-label={activeTab === 'neowarp' ? '查看反代日志' : '查看 115 日志'}
              onClick={() => openLogModal({ scope: activeTab === 'neowarp' ? 'mediaproxy' : 'cloud115' })}
            >
              <ScrollText className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">{activeTab === 'neowarp' ? '反代日志' : '115 日志'}</span>
            </Button>
            <Button size="icon" variant="secondary" onClick={refreshActiveTab} title="刷新" aria-label="刷新当前标签页">
              <RefreshCw className="h-3.5 w-3.5" />
            </Button>
          </>
        }
      />

      {/* ==================== Tab 1：115 网盘（去盒套盒三段式 Hero + 5:7 离线/分享与任务队列双栏） ==================== */}
      {activeTab === 'cloud115' && (
        <div key="cloud-tab-cloud115" className="space-y-4 mp-anim-tab-in">
          {/* 1. 账号、双通道与容量一体化概览卡（三段式均衡排布，零盒套盒、零中部留白黑洞） */}
          <section className="mp-card overflow-hidden">
            {guardQ.isLoading ? (
              <div className="p-4 sm:px-5 sm:py-4 flex flex-col lg:flex-row lg:items-center justify-between gap-4" aria-label="正在加载 115 账号状态">
                <div className="flex items-center gap-3.5">
                  <Skeleton className="h-11 w-11 rounded-full shrink-0" />
                  <div className="space-y-1.5">
                    <Skeleton className="h-4 w-32" />
                    <Skeleton className="h-3.5 w-44" />
                  </div>
                </div>
                <div className="flex items-center gap-2">
                  <Skeleton className="h-6 w-28 rounded-full" />
                  <Skeleton className="h-6 w-28 rounded-full" />
                  <Skeleton className="h-6 w-36 rounded-full" />
                </div>
                <div className="flex items-center gap-2">
                  <Skeleton className="h-8 w-24" />
                  <Skeleton className="h-8 w-24" />
                </div>
              </div>
            ) : guardQ.isError ? (
              <div className="p-4 sm:px-5 flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-2.5 text-xs text-[var(--status-err)]">
                  <ShieldAlert className="h-4 w-4 shrink-0" />
                  <span>
                    加载 115 账号与风控状态失败：
                    {guardQ.error instanceof Error ? guardQ.error.message : '请检查服务连接后重试'}
                  </span>
                </div>
                <Button
                  size="xs"
                  variant="secondary"
                  className="mp-touch-target"
                  loading={guardQ.isFetching}
                  onClick={() => void guardQ.refetch()}
                >
                  <RefreshCw className="h-3 w-3" />
                  重试
                </Button>
              </div>
            ) : (
            <div className="p-4 sm:px-5 sm:py-4 grid grid-cols-1 lg:grid-cols-[minmax(220px,auto)_1fr_minmax(260px,auto)] items-center gap-4 lg:gap-6">
              {/* 左段：115 账号身份 */}
              {account ? (
                <div className="flex items-center gap-3.5 min-w-0">
                  {account.avatar && !avatarErr ? (
                    <div className="h-11 w-11 rounded-full overflow-hidden ring-2 ring-[var(--border-subtle)] bg-[var(--accent-soft)] shrink-0">
                      <img
                        src={resolveCloud115AvatarUrl(account.avatar) || account.avatar}
                        alt={account.user_name || '115 账号'}
                        loading="lazy"
                        decoding="async"
                        onError={() => setAvatarErr(true)}
                        className="h-full w-full object-cover mp-privacy-media"
                      />
                    </div>
                  ) : (
                    <div className="h-11 w-11 rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] flex items-center justify-center shrink-0">
                      <Cloud className="h-5 w-5" />
                    </div>
                  )}
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="text-[15px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)] truncate mp-privacy">
                        {account.user_name || '115 账号'}
                      </span>
                      {account.vip_level && <Badge tone="info">{account.vip_level}</Badge>}
                    </div>
                    <div className="text-xs tabular-nums text-[var(--fg-muted)] mp-privacy">
                      {account.user_id ? `UID ${account.user_id}` : '115 OpenAPI'}
                      {(() => {
                        const ts = account.vip_expire
                        if (typeof ts !== 'number' || !Number.isFinite(ts) || ts <= 0) return ''
                        const d = new Date(ts * 1000)
                        return Number.isNaN(d.getTime()) ? '' : ` · 到期 ${d.toLocaleDateString('zh-CN')}`
                      })()}
                    </div>
                  </div>
                </div>
              ) : (
                <div className="flex items-center gap-3 min-w-0">
                  <div className="h-11 w-11 rounded-full bg-[var(--tile-bg)] text-[var(--fg-muted)] flex items-center justify-center shrink-0">
                    <HardDrive className="h-5 w-5" />
                  </div>
                  <div className="min-w-0 space-y-0.5">
                    <div className="text-[14px] font-semibold text-[var(--fg-primary)]">
                      {hasCookie ? '115 Cookie 通道已就绪' : '未连接 115 网盘'}
                    </div>
                    <div className="text-xs text-[var(--fg-muted)]">
                      {hasCookie ? '补充 OpenAPI 授权以查看容量与稳定上传' : '扫码完成 OpenAPI 或 Cookie 授权'}
                    </div>
                  </div>
                </div>
              )}

              {/* 中段：双通道独立授权状态 + 风控保护队列遥测 */}
              <div className="flex flex-wrap items-center lg:justify-center gap-2 lg:px-4 lg:border-x lg:border-[var(--mp-hairline)]">
                <button
                  type="button"
                  onClick={() => openQrModal('oauth')}
                  title="点击管理 115 OpenAPI 授权"
                  className={cn(
                    'mp-touch-target inline-flex items-center gap-1.5 rounded-full px-2.5 h-6 text-[11px] font-medium cursor-pointer transition-opacity hover:opacity-85',
                    hasOpenAPI
                      ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                      : 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
                  )}
                >
                  <span
                    className={cn(
                      'h-1.5 w-1.5 rounded-full shrink-0',
                      hasOpenAPI ? 'bg-[var(--status-ok)]' : 'bg-[var(--status-warn)]',
                    )}
                  />
                  <span>OpenAPI {hasOpenAPI ? '已登录' : '未授权'}</span>
                </button>

                <button
                  type="button"
                  onClick={() => openQrModal('cookie')}
                  title="点击扫码管理 115 Cookie 通道"
                  className={cn(
                    'mp-touch-target inline-flex items-center gap-1.5 rounded-full px-2.5 h-6 text-[11px] font-medium cursor-pointer transition-opacity hover:opacity-85',
                    hasCookie
                      ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                      : 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
                  )}
                >
                  <span
                    className={cn(
                      'h-1.5 w-1.5 rounded-full shrink-0',
                      hasCookie ? 'bg-[var(--status-ok)]' : 'bg-[var(--status-warn)]',
                    )}
                  />
                  <span>
                    Cookie {hasCookie ? `已登录${cookieAppsSummary ? ` · ${cookieAppsSummary}` : ''}` : '未登录'}
                  </span>
                </button>

                <span className="inline-flex items-center gap-2 px-2 h-6 rounded-full bg-[var(--surface-recessed)] text-[11px] tabular-nums text-[var(--fg-muted)]">
                  <StatusDot status={guardStatusTone} pulse={guardTripped} label={guardStatusLabel} />
                  <span className="hidden sm:inline" title={channelQueueTitle}>
                    {channelQueueSummary}
                  </span>
                </span>
              </div>

              {/* 右段：空间容量进度 + 快捷操作 */}
              <div className="flex flex-col sm:flex-row sm:items-center justify-end gap-3.5 shrink-0">
                {account && (account.total || 0) > 0 && (
                  <div className="min-w-[200px] sm:w-[228px] space-y-1.5">
                    <div className="flex items-baseline justify-between gap-2 text-xs tabular-nums">
                      <span className="text-[var(--fg-primary)] font-semibold">
                        {account.used_format || formatBytes(account.used || 0)}
                        <span className="text-[var(--fg-muted)] font-normal">
                          {' '}
                          / {account.total_format || formatBytes(account.total || 0)}
                        </span>
                      </span>
                      <span className="text-[11px] text-[var(--fg-muted)]">
                        剩 {account.remain_format || formatBytes(account.available || 0)}
                      </span>
                    </div>
                    <ProgressBar value={spaceUsedPct} tone={spaceUsedPct > 90 ? 'warn' : 'accent'} />
                  </div>
                )}

                <div className="flex items-center gap-1.5 shrink-0">
                  {(account || hasCookie) && (
                    <Button
                      size="sm"
                      variant="secondary"
                      className="mp-touch-target"
                      loading={lifeEventMut.isPending}
                      onClick={() => lifeEventMut.mutate()}
                    >
                      <RefreshCw className="h-3.5 w-3.5" />
                      增量同步
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant={account ? 'ghost' : 'primary'}
                    className="mp-touch-target"
                    onClick={() => openQrModal(account ? defaultAuthModalMode : 'oauth')}
                  >
                    <QrCode className="h-3.5 w-3.5" />
                    {account ? '授权登录' : hasCookie ? '授权 OpenAPI' : '立即扫码登录'}
                  </Button>
                  <Button
                    size="icon"
                    variant="ghost"
                    title="115 参数设置"
                    aria-label="115 参数设置"
                    onClick={() => setActiveTab('settings')}
                  >
                    <Settings className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>
            </div>
            )}

            {(guardTripped || openApiCooling) && (
              <div
                className={cn(
                  'px-4 sm:px-5 py-2 border-t flex flex-wrap items-center justify-between gap-2 text-xs',
                  guardTripped
                    ? 'border-[color-mix(in_srgb,var(--status-err)_22%,transparent)] bg-[var(--status-err-soft)] text-[var(--status-err)]'
                    : 'border-[color-mix(in_srgb,var(--status-warn)_24%,transparent)] bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
                )}
              >
                <div className="flex items-center gap-2 min-w-0">
                  <ShieldAlert className="h-4 w-4 shrink-0" />
                  <span className="font-medium">
                    {guardTripped
                      ? `115 通道熔断保护中${guard?.reason ? `：${guard.reason}` : ''}`
                      : `115 OpenAPI 阶梯冷却 L${guard?.openapi_tier || 1}（Cookie 直链播放不受影响）${guard?.openapi_reason ? `：${guard.openapi_reason}` : ''}`}
                  </span>
                </div>
                <div className="flex items-center gap-2.5 shrink-0">
                  {guardCooldownText && (
                    <span className="tabular-nums text-[11px]">冷却至 {guardCooldownText}</span>
                  )}
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target"
                    loading={resetGuardMut.isPending}
                    onClick={() => setResetGuardConfirmOpen(true)}
                  >
                    解除冷却
                  </Button>
                </div>
              </div>
            )}
          </section>

          {/* 2. 主体 5:7 双栏工作台：左 5 列（离线下载 + 分享转存）｜右 7 列（离线任务队列） */}
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-stretch">
            {/* 左 5 列：操作提交区 */}
            <div className="xl:col-span-5 flex flex-col gap-4">
              <section className="mp-card overflow-hidden flex flex-col">
                <header className="px-4 py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="h-7 w-7 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                      <Link2 className="h-3.5 w-3.5" />
                    </span>
                    <div className="min-w-0">
                      <h2 className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-4">离线下载</h2>
                      <p className="text-[11px] text-[var(--fg-muted)] mt-0.5 truncate">支持批量 magnet / ed2k 链接</p>
                    </div>
                  </div>
                  <Button
                    size="sm"
                    variant={isCloudAuthorized && offlineLinks.trim() ? 'primary' : 'secondary'}
                    disabled={!isCloudAuthorized || !offlineLinks.trim()}
                    title={
                      !isCloudAuthorized
                        ? '请先完成 115 授权登录'
                        : !offlineLinks.trim()
                          ? '请先输入 magnet 或 ed2k 链接'
                          : undefined
                    }
                    loading={submitOfflineMut.isPending}
                    onClick={() => submitOfflineMut.mutate()}
                  >
                    <Cloud className="h-3.5 w-3.5" />
                    提交离线
                  </Button>
                </header>
                <div className="p-4 space-y-2">
                  {!isCloudAuthorized && (
                    <p className="text-xs text-[var(--fg-muted)]">
                      请先完成上方 115 授权登录，再提交离线下载任务。
                    </p>
                  )}
                  <Textarea
                    rows={4}
                    value={offlineLinks}
                    onChange={e => setOfflineLinks(e.target.value)}
                    aria-label="离线下载链接（每行一条）"
                    placeholder="每行一条 magnet:?xt=... 或 ed2k://... 链接"
                    className="font-mono text-xs min-h-[104px] resize-y mp-privacy"
                  />
                </div>
              </section>

              <section className="mp-card overflow-hidden flex flex-col flex-1">
                <header className="px-4 py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="h-7 w-7 rounded-lg bg-[var(--status-info-soft)] text-[var(--status-info)] inline-flex items-center justify-center shrink-0">
                      <FolderTree className="h-3.5 w-3.5" />
                    </span>
                    <div className="min-w-0">
                      <h2 className="text-[13.5px] font-semibold text-[var(--fg-primary)] leading-4">分享转存 / 直挂</h2>
                      <p className="text-[11px] text-[var(--fg-muted)] mt-0.5 truncate">解析分享目录后可直挂 STRM 或转存整理</p>
                    </div>
                  </div>
                  <Button
                    size="sm"
                    variant={isCloudAuthorized && shareUrl.trim() ? 'primary' : 'secondary'}
                    disabled={!isCloudAuthorized || !shareUrl.trim()}
                    title={
                      !isCloudAuthorized
                        ? '请先完成 115 授权登录'
                        : !shareUrl.trim()
                          ? '请先粘贴 115 分享链接'
                          : undefined
                    }
                    loading={parseShareMut.isPending}
                    onClick={() => parseShareMut.mutate()}
                  >
                    解析目录
                  </Button>
                </header>

                <div className="p-4 space-y-3 flex-1 flex flex-col">
                  {!isCloudAuthorized && (
                    <p className="text-xs text-[var(--fg-muted)]">
                      请先完成上方 115 授权登录，再解析或转存 115 分享链接。
                    </p>
                  )}
                  <div className="flex items-center gap-2">
                    <Input
                      value={shareUrl}
                      onChange={e => setShareUrl(e.target.value)}
                      aria-label="115 分享链接"
                      placeholder="粘贴 115 分享链接（https://115cdn.com/s/...）"
                      className="font-mono text-xs flex-1 min-w-0 mp-privacy"
                    />
                    <Input
                      value={shareCode}
                      onChange={e => setShareCode(e.target.value)}
                      aria-label="分享访问码"
                      placeholder="访问码"
                      className="font-mono text-xs w-24 shrink-0 mp-privacy"
                    />
                  </div>

                  {shareNodes.length > 0 && (
                    <div className="space-y-2.5 pt-2 border-t border-[var(--mp-hairline)]">
                      <div className="mp-well max-h-48 overflow-y-auto divide-y divide-[var(--mp-hairline)]">
                        {shareNodes.map(node => (
                          <label
                            key={node.file_id}
                            className="px-3 py-2 flex items-center justify-between gap-2 text-xs cursor-pointer hover:bg-[var(--tile-bg)]/40"
                          >
                            <div className="flex items-center gap-2 min-w-0">
                              <Checkbox
                                checked={Boolean(selectedShareIds[node.file_id])}
                                onCheckedChange={v =>
                                  setSelectedShareIds(prev => ({ ...prev, [node.file_id]: Boolean(v) }))
                                }
                              />
                              <span className="truncate text-[var(--fg-primary)] mp-privacy">{node.name}</span>
                            </div>
                            <span className="tabular-nums text-[var(--fg-muted)] shrink-0">
                              {node.is_dir ? '目录' : formatBytes(node.size)}
                            </span>
                          </label>
                        ))}
                      </div>
                      <div className="flex items-center justify-end gap-2">
                        <Button
                          size="xs"
                          variant="secondary"
                          className="mp-touch-target"
                          loading={transferShareMut.isPending && transferShareMut.variables === 'share_mount'}
                          disabled={transferShareMut.isPending}
                          onClick={() => transferShareMut.mutate('share_mount')}
                        >
                          直挂 STRM
                        </Button>
                        <Button
                          size="xs"
                          variant="primary"
                          className="mp-touch-target"
                          loading={transferShareMut.isPending && transferShareMut.variables === 'transfer'}
                          disabled={transferShareMut.isPending}
                          onClick={() => transferShareMut.mutate('transfer')}
                        >
                          转存并整理
                        </Button>
                      </div>
                    </div>
                  )}
                </div>
              </section>
            </div>

            {/* 右 7 列：离线任务队列独立大卡（与左栏视觉等高） */}
            <section className="mp-card overflow-hidden xl:col-span-7 flex flex-col">
              <header className="px-4 py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2 shrink-0">
                <div className="flex items-center gap-2">
                  <h2 className="text-[14px] font-semibold text-[var(--fg-primary)]">离线任务队列</h2>
                  <Badge tone={(offlineQ.data || []).length > 0 ? 'accent' : 'neutral'}>
                    {(offlineQ.data || []).length}
                  </Badge>
                </div>
                <Button
                  size="xs"
                  variant="ghost"
                  className="mp-touch-target"
                  loading={offlineQ.isFetching}
                  onClick={() => void offlineQ.refetch()}
                >
                  <RefreshCw className="h-3 w-3" />
                  刷新
                </Button>
              </header>

              {offlineQ.isLoading ? (
                <div className="p-4 space-y-3.5 flex-1" aria-label="正在加载离线任务列表">
                  {[0, 1, 2, 3].map(idx => (
                    <div key={idx} className="space-y-2">
                      <div className="flex items-center justify-between gap-3">
                        <Skeleton className="h-4 w-56" />
                        <Skeleton className="h-4 w-10" />
                      </div>
                      <Skeleton className="h-1.5 w-full rounded-full" />
                    </div>
                  ))}
                </div>
              ) : offlineQ.isError ? (
                <div className="flex-1 min-h-[260px] flex items-center justify-center p-4">
                  <QueryErrorState
                    framed={false}
                    title="加载离线任务失败"
                    error={offlineQ.error}
                    retrying={offlineQ.isFetching}
                    onRetry={() => void offlineQ.refetch()}
                    className="py-6"
                  />
                </div>
              ) : (offlineQ.data || []).length === 0 ? (
                <div className="flex-1 min-h-[260px] flex items-center justify-center p-6">
                  <EmptyState
                    icon={<Cloud className="h-8 w-8" />}
                    title="暂无离线任务"
                    description="提交磁力（magnet）或电驴（ed2k）链接后，此处将实时追踪云端离线与整理进度。"
                  />
                </div>
              ) : (
                <div className="divide-y divide-[var(--mp-hairline)] max-h-[480px] overflow-y-auto flex-1">
                  {(offlineQ.data || []).map(task => (
                    <div key={task.id} className="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3 hover:bg-[var(--tile-bg)]/35 transition-colors">
                      <div className="min-w-0 flex-1 space-y-1.5">
                        <div className="flex items-center gap-2 flex-wrap">
                          <Badge
                            tone={
                              task.transfer_state === 'transferred'
                                ? 'ok'
                                : task.transfer_state === 'failed'
                                  ? 'err'
                                  : 'accent'
                            }
                          >
                            {formatTransferStateLabel(task.transfer_state)}
                          </Badge>
                          <span className="text-[13px] font-medium text-[var(--fg-primary)] truncate mp-privacy">
                            {task.name}
                          </span>
                        </div>
                        <ProgressBar value={task.percent} tone={task.transfer_state === 'failed' ? 'err' : 'accent'} />
                        {task.last_error && <p className="text-xs text-[var(--status-err)] mp-privacy">{task.last_error}</p>}
                      </div>
                      <div className="flex items-center gap-2 shrink-0 text-xs tabular-nums text-[var(--fg-muted)]">
                        <span>{Number.isFinite(task.percent) ? `${task.percent.toFixed(0)}%` : '—'}</span>
                        {task.transfer_state === 'failed' && (
                          <Button
                            size="xs"
                            variant="secondary"
                            className="mp-touch-target"
                            onClick={() => openLogModal({ scope: 'cloud115', traceId: task.trace_id, search: task.info_hash })}
                          >
                            查日志
                          </Button>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </section>
          </div>
        </div>
      )}

      {/* ==================== Tab 2：STRM 维护 ==================== */}
      {activeTab === 'strm' && (
        <div key="cloud-tab-strm" className="mp-anim-tab-in">
          <StrmManagementTab
            lastSyncAt={guard?.last_sync_at}
            onOpenCleanOrphan={() => setCleanOrphanOpen(true)}
            onTriggerLifeEvent={() => lifeEventMut.mutate()}
            lifeEventPending={lifeEventMut.isPending}
            onTriggerAudit={() => runAuditMut.mutate(false)}
            auditPending={runAuditMut.isPending}
          />
        </div>
      )}

      {/* ==================== Tab 3：302 反代（顶部实时指标 + 宽屏两列参数/增强工作台） ==================== */}
      {activeTab === 'neowarp' && (
        <div key="cloud-tab-neowarp" className="space-y-4 mp-anim-tab-in">
          {/* 1. 顶部主控与实时指标总览 */}
          <section className="mp-setting-card overflow-hidden">
            <header className="flex flex-wrap items-center justify-between gap-3 px-4 sm:px-[18px] py-3.5 border-b border-[var(--mp-hairline)]">
              <div className="flex items-center gap-3 min-w-0">
                <div className="h-[34px] w-[34px] rounded-[9px] shrink-0 flex items-center justify-center bg-[var(--accent-soft)] text-[var(--accent-text)]">
                  <Zap className="h-[17px] w-[17px]" />
                </div>
                <div className="min-w-0">
                  <div className="flex items-center gap-2 flex-wrap">
                    <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5">
                      Neo-Warp 302 反代
                    </h2>
                    <Badge tone={warp?.enabled ? 'ok' : 'neutral'} className="tabular-nums">
                      {warp?.enabled ? (warp.listen_port ? `:${warp.listen_port}` : '运行中') : '已停止'}
                    </Badge>
                  </div>
                  <p className="mt-0.5 text-xs text-[var(--fg-muted)]">
                    Emby / Jellyfin 直链播放与预热，启停同步开机自启
                  </p>
                </div>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                <Button
                  size="sm"
                  variant={warp?.enabled ? 'danger' : 'primary'}
                  loading={toggleWarpMut.isPending}
                  onClick={() => {
                    if (warp?.enabled) {
                      setStopWarpConfirmOpen(true)
                    } else {
                      toggleWarpMut.mutate(true)
                    }
                  }}
                >
                  <Power className="h-3.5 w-3.5" />
                  {warp?.enabled ? '停止反代' : '启动反代'}
                </Button>
                <Button
                  size="sm"
                  variant={neoWarpDirtyCount > 0 ? 'primary' : 'secondary'}
                  disabled={neoWarpDirtyCount === 0}
                  title={neoWarpDirtyCount === 0 ? '当前配置未修改' : undefined}
                  loading={saveNeoWarpMut.isPending}
                  onClick={() => saveNeoWarpMut.mutate()}
                >
                  <Save className="h-3.5 w-3.5" />
                  保存
                </Button>
              </div>
            </header>

            <div className="p-4 sm:p-[18px]">
              <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2.5">
                <div className="mp-well px-3 py-2.5">
                  <div className="text-[11px] text-[var(--fg-muted)]">今日 302</div>
                  <div className="mt-1 text-base font-semibold tabular-nums text-[var(--fg-primary)]">
                    {warp?.requests_today ?? 0}
                  </div>
                </div>
                <div className="mp-well px-3 py-2.5">
                  <div className="text-[11px] text-[var(--fg-muted)]">缓存命中率</div>
                  <div className="mt-1 text-base font-semibold tabular-nums text-[var(--fg-primary)]">
                    {formatPercentSafe(warp?.redirect_hit_rate)}
                  </div>
                </div>
                <div className="mp-well px-3 py-2.5">
                  <div className="text-[11px] text-[var(--fg-muted)]">预热命中率</div>
                  <div className="mt-1 text-base font-semibold tabular-nums text-[var(--status-ok)]">
                    {formatPercentSafe(warp?.preheat_hit_rate)}
                  </div>
                </div>
                <div className="mp-well px-3 py-2.5">
                  <div className="text-[11px] text-[var(--fg-muted)]">平均起播</div>
                  <div className="mt-1 text-base font-semibold tabular-nums text-[var(--accent-text)]">
                    {warp && warp.avg_latency_ms !== null ? formatTimeMs(warp.avg_latency_ms) : '—'}
                  </div>
                </div>
                <div className="mp-well px-3 py-2.5">
                  <div className="text-[11px] text-[var(--fg-muted)]">MediaInfo 缓存</div>
                  <div className="mt-1 text-base font-semibold tabular-nums text-[var(--fg-primary)]">
                    {warp?.mediainfo_cached ?? 0}
                    {warp && warp.mediainfo_pending > 0 ? (
                      <span className="text-xs text-[var(--fg-muted)] ml-1">/{warp.mediainfo_pending}</span>
                    ) : null}
                  </div>
                </div>
                <div className="mp-well px-3 py-2.5">
                  <div className="text-[11px] text-[var(--fg-muted)]">阻断探测</div>
                  <div className="mt-1 text-base font-semibold tabular-nums text-[var(--fg-primary)]">
                    {warp?.ffprobe_blocked_today ?? 0}
                  </div>
                </div>
              </div>
            </div>
          </section>

          {/* 2. 宽屏两列 Bento：左 7 列接入与路由策略 | 右 5 列直连与播放增强 */}
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-stretch">
            <section className="mp-setting-card overflow-hidden xl:col-span-7 flex flex-col">
              <header className="px-4 sm:px-[18px] py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2">
                <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">接入与路由策略</h3>
                <span className="text-[11px] text-[var(--fg-muted)]">上游绑定、缓存分桶与 UA 过滤</span>
              </header>
              <div className="p-4 sm:p-[18px] space-y-4 flex-1">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div>
                    <Label htmlFor={`${formId}-neowarp-port`}>监听端口</Label>
                    <NumberInput
                      id={`${formId}-neowarp-port`}
                      min={1}
                      max={65535}
                      value={neoWarpForm.port}
                      onValueChange={v => setNeoWarpForm(prev => ({ ...prev, port: v }))}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-neowarp-server-type`}>上游服务器类型</Label>
                    <Select
                      id={`${formId}-neowarp-server-type`}
                      value={neoWarpForm.server_type}
                      onValueChange={v =>
                        setNeoWarpForm(prev => ({ ...prev, server_type: v === 'jellyfin' ? 'jellyfin' : 'emby' }))
                      }
                      options={[
                        { value: 'emby', label: 'Emby' },
                        { value: 'jellyfin', label: 'Jellyfin' },
                      ]}
                    />
                  </div>
                </div>

                <div>
                  <Label htmlFor={`${formId}-neowarp-upstream-url`}>上游 Emby / Jellyfin 地址</Label>
                  <div className="flex flex-col sm:flex-row gap-2">
                    <Input
                      id={`${formId}-neowarp-upstream-url`}
                      value={neoWarpForm.upstream_url}
                      onChange={e => setNeoWarpForm(prev => ({ ...prev, upstream_url: e.target.value }))}
                      placeholder="http://192.168.1.10:8096"
                      className="font-mono text-xs flex-1 min-w-0 mp-privacy"
                    />
                    {neoWarpServers.length > 0 && (
                      <Select
                        aria-label="从已配置媒体服务器填入"
                        value={selectedNeoWarpServer}
                        placeholder="从媒体服填入"
                        onValueChange={name => {
                          const found = neoWarpServers.find(s => String(s.name || '') === name)
                          if (found) {
                            setNeoWarpForm(prev => ({
                              ...prev,
                              upstream_server: String(found.name || prev.upstream_server),
                              server_type:
                                String(found.type || 'emby').toLowerCase() === 'jellyfin' ? 'jellyfin' : 'emby',
                              upstream_url: String(found.config?.host || prev.upstream_url),
                            }))
                          }
                        }}
                        options={neoWarpServers
                          .filter(s => Boolean(s.name))
                          .map(s => ({
                            value: String(s.name),
                            label: String(s.name),
                          }))}
                        className="w-full sm:w-36 shrink-0"
                      />
                    )}
                  </div>
                </div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 pt-3 border-t border-[var(--mp-hairline)]">
                  <div>
                    <Label htmlFor={`${formId}-neowarp-ip-bucket`}>直链分桶模式</Label>
                    <Select
                      id={`${formId}-neowarp-ip-bucket`}
                      value={neoWarpForm.ip_bucket_mode}
                      onValueChange={v =>
                        setNeoWarpForm(prev => ({
                          ...prev,
                          ip_bucket_mode: v === 'client_ip' ? 'client_ip' : 'server_egress',
                        }))
                      }
                      options={[
                        { value: 'server_egress', label: '单出口共享缓存' },
                        { value: 'client_ip', label: '按客户端 IP 隔离' },
                      ]}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-neowarp-lead-seconds`}>下一集预热提前</Label>
                    <NumberInput
                      id={`${formId}-neowarp-lead-seconds`}
                      min={30}
                      unit="秒"
                      value={neoWarpForm.lead_seconds}
                      onValueChange={v => setNeoWarpForm(prev => ({ ...prev, lead_seconds: v }))}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-neowarp-ua-mode`}>客户端 UA 策略</Label>
                    <Select
                      id={`${formId}-neowarp-ua-mode`}
                      value={neoWarpForm.ua_mode}
                      onValueChange={v =>
                        setNeoWarpForm(prev => ({
                          ...prev,
                          ua_mode: v === 'whitelist' || v === 'blacklist' ? v : 'off',
                        }))
                      }
                      options={[
                        { value: 'off', label: '全部放行' },
                        { value: 'whitelist', label: '仅放行白名单' },
                        { value: 'blacklist', label: '拦截黑名单' },
                      ]}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-neowarp-ua-list`}>UA 匹配关键词（逗号分隔）</Label>
                    <Input
                      id={`${formId}-neowarp-ua-list`}
                      value={neoWarpForm.ua_list}
                      onChange={e => setNeoWarpForm(prev => ({ ...prev, ua_list: e.target.value }))}
                      placeholder="Infuse,VidHub,SenPlayer"
                    />
                  </div>
                </div>
              </div>
            </section>

            <section className="mp-setting-card overflow-hidden xl:col-span-5 flex flex-col">
              <header className="px-4 sm:px-[18px] py-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2">
                <h3 className="text-[14px] font-semibold text-[var(--fg-primary)]">直连与播放增强</h3>
                <span className="text-[11px] text-[var(--fg-muted)]">实时拦截与播放器优化</span>
              </header>
              <div className="p-4 sm:p-[18px] space-y-2.5 flex-1">
                {(
                  [
                    {
                      key: 'disable_strm_transcode' as const,
                      title: 'STRM 强制直连禁转码',
                      desc: '拦截服务端转码决策，强制客户端走 302 直连原画播放',
                    },
                    {
                      key: 'block_ffprobe' as const,
                      title: '命中缓存时阻断 ffprobe',
                      desc: '已具备 MediaInfo 缓存时跳过二次探测，消除起播卡顿',
                    },
                    {
                      key: 'detail_preheat' as const,
                      title: '详情页预解析直链',
                      desc: '打开影视详情页时提前预热 115 直链与分片信息',
                    },
                    {
                      key: 'web_cors_patch' as const,
                      title: 'Web 跨域与外置播放器',
                      desc: '注入网页端直链放行与 Infuse / IINA / PotPlayer 唤起支持',
                    },
                    {
                      key: 'subtitle_srt_to_ass' as const,
                      title: 'Emby SRT 自动增强 ASS',
                      desc: '动态将纯文本 SRT 外挂字幕增强渲染为统一居中样式 ASS',
                    },
                  ] as const
                ).map(item => (
                  <label
                    key={item.key}
                    className="mp-switch-card px-3.5 py-2.5 flex items-center justify-between gap-3 cursor-pointer select-none hover:bg-[var(--tile-hover-bg)] transition-colors"
                  >
                    <div className="min-w-0">
                      <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-4">{item.title}</div>
                      <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] leading-4">{item.desc}</div>
                    </div>
                    <Switch
                      aria-label={item.title}
                      checked={neoWarpForm[item.key]}
                      onCheckedChange={checked => setNeoWarpForm(prev => ({ ...prev, [item.key]: checked }))}
                    />
                  </label>
                ))}
              </div>
            </section>
          </div>

          <UnsavedChangesBar
            visible={neoWarpDirtyCount > 0}
            count={neoWarpDirtyCount}
            saving={saveNeoWarpMut.isPending}
            onSave={() => saveNeoWarpMut.mutateAsync()}
            onDiscard={() => setNeoWarpForm(neoWarpBaseline)}
          />
        </div>
      )}

      {/* ==================== Tab 4：同步删除（含 Scripter-X 一键配置） ==================== */}
      {activeTab === 'sync-delete' && (
        <div key="cloud-tab-sync-delete" className="mp-anim-tab-in">
          <SyncDeleteTab
            records={deleteRecords}
            recordsLoading={deleteConfirmQ.isLoading}
            recordsError={deleteConfirmQ.isError ? deleteConfirmQ.error : null}
            recordsFetching={deleteConfirmQ.isFetching}
            onRefreshRecords={() => void deleteConfirmQ.refetch()}
            onDirtyChange={setSyncDeleteDirtyCount}
          />
        </div>
      )}

      {/* ==================== Tab 5：115 设置（双通道授权 + 速率防风控 + 秒传上传策略） ==================== */}
      {activeTab === 'settings' && (
        <div key="cloud-tab-settings" className="space-y-4 mp-anim-tab-in">
          {/* 1. 双通道授权状态卡片区（最顶部，左右等高双卡，一眼看清登录态） */}
          <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-stretch">
            {/* 左卡：115 OpenAPI 通道 */}
            <section className="mp-setting-card p-4 sm:p-[18px] flex flex-col justify-between gap-3.5">
              <div className="space-y-3">
                <div className="flex items-start justify-between gap-3">
                  <div className="flex items-center gap-3 min-w-0">
                    <div
                      className={cn(
                        'h-9 w-9 rounded-[9px] shrink-0 flex items-center justify-center',
                        hasOpenAPI
                          ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                          : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                      )}
                    >
                      <KeyRound className="h-[17px] w-[17px]" />
                    </div>
                    <div className="min-w-0">
                      <h2 className="text-sm font-semibold text-[var(--fg-primary)] leading-5">
                        115 OpenAPI 通道
                      </h2>
                      <p className="mt-0.5 text-xs text-[var(--fg-muted)]">稳定上传与目录同步</p>
                    </div>
                  </div>
                  <span
                    className={cn(
                      'inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-[11px] font-medium shrink-0',
                      hasOpenAPI
                        ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                        : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                    )}
                  >
                    <span
                      className={cn(
                        'h-1.5 w-1.5 rounded-full shrink-0',
                        hasOpenAPI ? 'bg-[var(--status-ok)]' : 'bg-[var(--fg-muted)]',
                      )}
                    />
                    {hasOpenAPI ? '已登录' : '未授权'}
                  </span>
                </div>

                <div className="mp-well p-3 space-y-2.5 text-xs">
                  <div className="grid grid-cols-2 gap-x-4 gap-y-2">
                    <div className="min-w-0">
                      <div className="text-[11px] text-[var(--fg-muted)]">当前账号</div>
                      <div className="mt-0.5 flex items-center gap-1.5 min-w-0">
                        <span className="font-medium text-[var(--fg-primary)] truncate mp-privacy">
                          {account?.user_name || (hasOpenAPI ? '已授权账号' : '未绑定')}
                        </span>
                        {account?.vip_level && (
                          <Badge tone="info" className="shrink-0">
                            {account.vip_level}
                          </Badge>
                        )}
                      </div>
                    </div>

                    <div className="min-w-0">
                      <div className="text-[11px] text-[var(--fg-muted)]">AppID</div>
                      <div
                        className={cn(
                          'mt-0.5 text-[var(--fg-primary)] truncate',
                          openApiAppId && 'font-mono mp-privacy',
                        )}
                      >
                        {openApiAppId || (hasOpenAPI ? '默认公用应用' : '—')}
                      </div>
                    </div>
                  </div>

                  {(account?.total || 0) > 0 ? (
                    <div className="space-y-1.5 pt-1 border-t border-[var(--mp-hairline)]">
                      <div className="flex items-center justify-between gap-2 text-[11px] tabular-nums">
                        <span className="text-[var(--fg-secondary)]">
                          剩余 <strong className="text-[var(--fg-primary)]">{account?.remain_format || formatBytes(account?.available || 0)}</strong>
                        </span>
                        <span className="text-[var(--fg-muted)]">
                          {account?.used_format || formatBytes(account?.used || 0)} /{' '}
                          {account?.total_format || formatBytes(account?.total || 0)}
                        </span>
                      </div>
                      <ProgressBar value={spaceUsedPct} tone={spaceUsedPct > 90 ? 'warn' : 'accent'} />
                    </div>
                  ) : (
                    <div className="pt-1 border-t border-[var(--mp-hairline)] text-xs text-[var(--fg-muted)]">
                      {hasOpenAPI
                        ? '令牌运行正常，支持自动续期与秒传上传。'
                        : '授权后解锁网盘空间统计、目录树同步与高可靠分片上传。'}
                    </div>
                  )}
                </div>
              </div>

              <div className="flex items-center justify-between gap-2 flex-wrap pt-0.5">
                <Button size="xs" variant="ghost" className="mp-touch-target" onClick={() => openQrModal('pkce')}>
                  PKCE 自建应用
                </Button>
                <Button
                  size="sm"
                  variant={hasOpenAPI ? 'secondary' : 'primary'}
                  className="mp-touch-target"
                  onClick={() => openQrModal('oauth')}
                >
                  <QrCode className="h-3.5 w-3.5" />
                  {hasOpenAPI ? '重新授权' : '扫码登录'}
                </Button>
              </div>
            </section>

            {/* 右卡：115 Cookie 通道 */}
            <section className="mp-setting-card p-4 sm:p-[18px] flex flex-col justify-between gap-3.5">
              <div className="space-y-3">
                <div className="flex items-start justify-between gap-3">
                  <div className="flex items-center gap-3 min-w-0">
                    <div
                      className={cn(
                        'h-9 w-9 rounded-[9px] shrink-0 flex items-center justify-center',
                        hasCookie
                          ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                          : 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
                      )}
                    >
                      <Cookie className="h-[17px] w-[17px]" />
                    </div>
                    <div className="min-w-0">
                      <h2 className="text-sm font-semibold text-[var(--fg-primary)] leading-5">
                        115 Cookie 通道
                      </h2>
                      <p className="mt-0.5 text-xs text-[var(--fg-muted)]">302 极速直链主通道</p>
                    </div>
                  </div>
                  <span
                    className={cn(
                      'inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-[11px] font-medium shrink-0',
                      hasCookie
                        ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                        : 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
                    )}
                  >
                    <span
                      className={cn(
                        'h-1.5 w-1.5 rounded-full shrink-0',
                        hasCookie ? 'bg-[var(--status-ok)]' : 'bg-[var(--status-warn)]',
                      )}
                    />
                    {hasCookie
                      ? `已登录${cookieAppsSummary ? ` · ${cookieAppsSummary}` : ''}`
                      : '未登录（扫码提速 302）'}
                  </span>
                </div>

                <div className="mp-well p-3 space-y-2.5 text-xs">
                  <div>
                    <div className="text-[11px] text-[var(--fg-muted)]">已绑定客户端</div>
                    <div className="mt-1.5 flex items-center gap-1.5 flex-wrap">
                      {COOKIE_APP_OPTIONS.map(opt => {
                        const bound = cookieApps.includes(opt.value)
                        return (
                          <span
                            key={opt.value}
                            className={cn(
                              'inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-medium',
                              bound
                                ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                                : 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
                            )}
                          >
                            {bound ? (
                              <Check className="h-3 w-3 stroke-[2.5]" />
                            ) : (
                              <span className="h-1.5 w-1.5 rounded-full bg-[var(--fg-muted)]/50" />
                            )}
                            {opt.shortLabel}
                          </span>
                        )
                      })}
                    </div>
                  </div>

                  <div className="pt-1 border-t border-[var(--mp-hairline)] text-xs text-[var(--fg-muted)]">
                    {hasCookie
                      ? `已激活 ${Math.max(cookieApps.length, 1)} 个终端凭证，302 直链优先走 Cookie 通道并支持多端轮转。`
                      : '扫码登录网页/安卓/电视端 Cookie 后，302 起播响应更快且降低接口限频压力。'}
                  </div>
                </div>
              </div>

              <div className="flex items-center justify-between gap-2 flex-wrap pt-0.5">
                <span className="text-[11px] text-[var(--fg-muted)]">支持多端并存，互不挤占</span>
                <Button
                  size="sm"
                  variant={hasCookie ? 'secondary' : 'primary'}
                  className="mp-touch-target"
                  onClick={() => openQrModal('cookie')}
                >
                  <QrCode className="h-3.5 w-3.5" />
                  {hasCookie ? '管理 Cookie' : '扫码登录'}
                </Button>
              </div>
            </section>
          </div>

          {/* 2 & 3. 宽屏一行两列：115 速率与防风控 | STRM 与云端变更同步 */}
          <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-stretch">
            {/* 左卡：115 速率与防风控 */}
            <section className="mp-setting-card overflow-hidden flex flex-col">
              <header className="flex flex-wrap items-center justify-between gap-3 px-4 sm:px-[18px] py-3.5 border-b border-[var(--mp-hairline)]">
                <div className="flex items-center gap-3 min-w-0">
                  <div className="h-[34px] w-[34px] rounded-[9px] shrink-0 flex items-center justify-center bg-[var(--status-info-soft)] text-[var(--status-info)]">
                    <ShieldCheck className="h-[17px] w-[17px]" />
                  </div>
                  <div className="min-w-0">
                    <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5">
                      115 速率与防风控
                    </h2>
                    <p className="mt-0.5 text-xs text-[var(--fg-muted)]">
                      直链通道优先级、限流与 429 冷却
                    </p>
                  </div>
                </div>
                {rateDirtyCount > 0 && (
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target"
                    loading={saveRateMut.isPending}
                    onClick={() => saveRateMut.mutate()}
                  >
                    <Save className="h-3 w-3" />
                    保存本区
                  </Button>
                )}
              </header>

              <div className="p-4 sm:p-[18px] space-y-4 flex-1">
                {/* 风控保护实时状态指示 */}
                <div className="mp-well px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-xs">
                  <div className="flex items-center gap-2 flex-wrap min-w-0">
                    <StatusDot status={guardStatusTone} pulse={guardTripped} />
                    <span className="font-medium text-[var(--fg-primary)]">
                      风控保护（CloudGuard）：{guardTripped ? '429 冷却保护中' : guard?.state === 'degraded' ? '降级运行' : '正常'}
                    </span>
                    <Badge tone={hasOpenAPI || hasCookie ? 'info' : 'neutral'}>
                      {formatActiveChannelBadge(guard?.active_channel)}
                    </Badge>
                    {guardTripped && guard?.reason && (
                      <span className="text-[var(--status-err)] truncate">{guard.reason}</span>
                    )}
                  </div>
                  <div className="flex items-center gap-2.5 text-[11px] text-[var(--fg-muted)] tabular-nums shrink-0">
                    {guardTripped && guardCooldownText && (
                      <span className="text-[var(--status-err)]">冷却至 {guardCooldownText}</span>
                    )}
                    <span title={channelQueueTitle}>{channelQueueSummary}</span>
                  </div>
                </div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div>
                    <Label htmlFor={`${formId}-rate-channel-priority`}>直链通道优先级</Label>
                    <Select
                      id={`${formId}-rate-channel-priority`}
                      value={rateForm.channel_priority}
                      onValueChange={v =>
                        setRateForm(prev => ({ ...prev, channel_priority: normalizePriority(v) }))
                      }
                      options={[
                        { value: 'cookie_first', label: 'Cookie 优先，OpenAPI 兜底' },
                        { value: 'openapi_first', label: 'OpenAPI 优先，Cookie 兜底' },
                        { value: 'openapi_only', label: '仅 OpenAPI' },
                        { value: 'cookie_only', label: '仅 Cookie' },
                      ]}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-rate-cooldown`}>风控最大冷却（阶梯封顶）</Label>
                    <NumberInput
                      id={`${formId}-rate-cooldown`}
                      min={1}
                      max={240}
                      unit="分钟"
                      value={rateForm.cloudguard_cooldown_min}
                      onValueChange={v => setRateForm(prev => ({ ...prev, cloudguard_cooldown_min: v }))}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-rate-api-qps`}>目录 QPS 限流（平滑单发）</Label>
                    <NumberInput
                      id={`${formId}-rate-api-qps`}
                      min={0.5}
                      max={10}
                      step={0.5}
                      unit="/s"
                      value={rateForm.api_qps}
                      onValueChange={v => setRateForm(prev => ({ ...prev, api_qps: v }))}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-rate-downurl-qps`}>直链 QPS 限流</Label>
                    <NumberInput
                      id={`${formId}-rate-downurl-qps`}
                      min={0.5}
                      max={10}
                      step={0.5}
                      unit="/s"
                      value={rateForm.downurl_qps}
                      onValueChange={v => setRateForm(prev => ({ ...prev, downurl_qps: v }))}
                    />
                  </div>
                </div>
              </div>
            </section>

            {/* 右卡：STRM 与云端变更同步策略 */}
            <section className="mp-setting-card overflow-hidden flex flex-col">
              <header className="flex flex-wrap items-center justify-between gap-3 px-4 sm:px-[18px] py-3.5 border-b border-[var(--mp-hairline)]">
                <div className="flex items-center gap-3 min-w-0">
                  <div className="h-[34px] w-[34px] rounded-[9px] shrink-0 flex items-center justify-center bg-[var(--tile-bg)] text-[var(--fg-secondary)]">
                    <RefreshCw className="h-[17px] w-[17px]" />
                  </div>
                  <div className="min-w-0">
                    <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5">
                      STRM 与云端变更同步（LifeEvent）
                    </h2>
                    <p className="mt-0.5 text-xs text-[var(--fg-muted)]">
                      输出根目录、伴生字幕、定时巡检与增量轮询
                    </p>
                  </div>
                </div>
                <div className="flex items-center gap-2 shrink-0">
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target"
                    loading={lifeEventMut.isPending}
                    onClick={() => lifeEventMut.mutate()}
                  >
                    <RefreshCw className="h-3 w-3" />
                    立即同步
                  </Button>
                  {strmDirtyCount > 0 && (
                    <Button
                      size="xs"
                      variant="secondary"
                      className="mp-touch-target"
                      loading={saveStrmPolicyMut.isPending}
                      onClick={() => saveStrmPolicyMut.mutate()}
                    >
                      <Save className="h-3 w-3" />
                      保存本区
                    </Button>
                  )}
                </div>
              </header>

              <div className="p-4 sm:p-[18px] space-y-4 flex-1">
                <div>
                  <Label htmlFor={`${formId}-strm-output-dir`}>STRM 本地输出根目录</Label>
                  <div className="flex items-center gap-1.5">
                    <Input
                      id={`${formId}-strm-output-dir`}
                      value={strmPolicy.strm_output_dir}
                      onChange={e => setStrmPolicy(prev => ({ ...prev, strm_output_dir: e.target.value }))}
                      placeholder="/media/strm"
                      className="font-mono text-xs flex-1 min-w-0 mp-privacy"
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

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                  <div>
                    <Label htmlFor={`${formId}-strm-lifeevent-interval`}>云端变更轮询间隔（LifeEvent）</Label>
                    <NumberInput
                      id={`${formId}-strm-lifeevent-interval`}
                      min={30}
                      unit="秒"
                      value={strmPolicy.lifeevent_interval_sec}
                      onValueChange={v => setStrmPolicy(prev => ({ ...prev, lifeevent_interval_sec: v }))}
                    />
                  </div>
                  <div>
                    <Label htmlFor={`${formId}-strm-audit-cron`}>分类子库定时巡检（Cron）</Label>
                    <Input
                      id={`${formId}-strm-audit-cron`}
                      value={strmPolicy.audit_12libs_cron}
                      onChange={e => setStrmPolicy(prev => ({ ...prev, audit_12libs_cron: e.target.value }))}
                      placeholder="0 4 * * *"
                      className="font-mono text-xs"
                    />
                  </div>
                </div>

                <label className="mp-switch-card h-[36px] flex items-center justify-between gap-3 px-3 cursor-pointer select-none">
                  <span className="text-[13px] font-medium text-[var(--fg-primary)]">
                    上传 115 时伴生外挂字幕同步至 STRM 同目录
                  </span>
                  <Switch
                    checked={strmPolicy.strm_follow_subtitles}
                    onCheckedChange={checked => setStrmPolicy(prev => ({ ...prev, strm_follow_subtitles: checked }))}
                  />
                </label>
              </div>
            </section>
          </div>

          {/* 3.5 STRM 命名与直链格式（自定义模板 + 光标变量插入 + 实时预览 + 防呆原子转换） */}
          <section className="mp-setting-card overflow-hidden">
            <header className="flex flex-wrap items-center justify-between gap-3 px-4 sm:px-[18px] py-3.5 border-b border-[var(--mp-hairline)]">
              <div className="flex items-center gap-3 min-w-0">
                <div className="h-[34px] w-[34px] rounded-[9px] shrink-0 flex items-center justify-center bg-[var(--accent-soft)] text-[var(--accent-text)]">
                  <FileCode2 className="h-[17px] w-[17px]" />
                </div>
                <div className="min-w-0">
                  <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5">
                    STRM 命名与直链格式
                  </h2>
                  <p className="mt-0.5 text-xs text-[var(--fg-muted)]">
                    自定义 .strm 写入 URL 模板或一键将存量文件原子转为新格式（严格保留原文件修改时间）
                  </p>
                </div>
              </div>
              <div className="flex items-center gap-2 shrink-0 flex-wrap">
                {rewriteStrmMut.isPending ? (
                  <Button
                    size="sm"
                    variant="danger"
                    className="mp-touch-target"
                    onClick={handleCancelRewriteStrm}
                  >
                    <Square className="h-3.5 w-3.5" />
                    取消转换
                  </Button>
                ) : (
                  <Button
                    size="sm"
                    variant="secondary"
                    className="mp-touch-target"
                    onClick={() => setRewriteConfirmOpen(true)}
                    title="保存当前格式并原地原子重写存量 .strm（保留原有 mtime 不触发 Emby 全库重扫）"
                  >
                    <RefreshCw className="h-3.5 w-3.5" />
                    转换存量 STRM
                  </Button>
                )}
                {strmDirtyCount > 0 && !rewriteStrmMut.isPending && (
                  <Button
                    size="xs"
                    variant="secondary"
                    className="mp-touch-target"
                    loading={saveStrmPolicyMut.isPending}
                    onClick={() => saveStrmPolicyMut.mutate()}
                  >
                    <Save className="h-3 w-3" />
                    保存格式
                  </Button>
                )}
              </div>
            </header>

            <div className="p-4 sm:p-[18px] grid grid-cols-1 xl:grid-cols-12 gap-4 items-start">
              <div className="xl:col-span-7 space-y-3">
                <div
                  role="radiogroup"
                  aria-label="STRM URL 模板预设"
                  onKeyDown={e => {
                    const idx = STRM_TEMPLATE_PRESETS.findIndex(
                      p => strmPolicy.strm_url_template.trim() === p.template,
                    )
                    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
                      e.preventDefault()
                      const next = STRM_TEMPLATE_PRESETS[(idx + 1) % STRM_TEMPLATE_PRESETS.length]
                      setStrmPolicy(prev => ({ ...prev, strm_url_template: next.template }))
                    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
                      e.preventDefault()
                      const next =
                        STRM_TEMPLATE_PRESETS[(idx <= 0 ? STRM_TEMPLATE_PRESETS.length - 1 : idx - 1)]
                      setStrmPolicy(prev => ({ ...prev, strm_url_template: next.template }))
                    }
                  }}
                  className="grid grid-cols-1 sm:grid-cols-3 gap-2"
                >
                  {STRM_TEMPLATE_PRESETS.map(preset => {
                    const active = strmPolicy.strm_url_template.trim() === preset.template
                    return (
                      <button
                        key={preset.id}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        onClick={() => setStrmPolicy(prev => ({ ...prev, strm_url_template: preset.template }))}
                        title={preset.desc}
                        className={cn(
                          'rounded-[10px] px-3 py-2 text-left transition-colors cursor-pointer border focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
                          active
                            ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]/45 text-[var(--accent-text)]'
                            : 'bg-[var(--surface-recessed)] border-transparent text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <div className="flex items-center justify-between gap-1.5">
                          <span className="text-[12px] font-semibold truncate">{preset.label}</span>
                          {active && <Check className="h-3 w-3 shrink-0 text-[var(--accent-text)]" />}
                        </div>
                        <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate">{preset.desc}</div>
                      </button>
                    )
                  })}
                </div>

                <div className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <Label htmlFor={`${formId}-strm-url-template`} className="mb-0">
                      URL 模板表达式（留空默认输出精简直读直链）
                    </Label>
                    {strmPolicy.strm_url_template.includes('{{') &&
                      !strmPolicy.strm_url_template.includes('{{sig}}') && (
                        <span className="text-[11px] text-[var(--status-warn)]">
                          建议包含 {'{{sig}}'} 以通过重定向签名校验
                        </span>
                      )}
                  </div>
                  <Input
                    ref={strmTemplateInputRef}
                    id={`${formId}-strm-url-template`}
                    value={strmPolicy.strm_url_template}
                    onChange={e => setStrmPolicy(prev => ({ ...prev, strm_url_template: e.target.value }))}
                    placeholder="留空默认极简直链；点击下方变量或选择上方预设快速填充"
                    className="font-mono text-xs mp-privacy"
                  />
                </div>

                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-[11px] text-[var(--fg-muted)] mr-0.5">可用变量：</span>
                  {STRM_TEMPLATE_TOKENS.map(item => (
                    <button
                      key={item.token}
                      type="button"
                      onClick={() => insertStrmTemplateToken(item.token)}
                      title={`在光标处插入 ${item.token}（${item.label}）`}
                      className="mp-touch-target h-6 px-2 rounded-md bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[11px] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] inline-flex items-center gap-1 cursor-pointer transition-colors"
                    >
                      <code className="font-mono text-[var(--accent-text)]">{item.token}</code>
                      <span className="text-[11px] text-[var(--fg-muted)]">{item.label}</span>
                    </button>
                  ))}
                </div>
              </div>

              <div className="xl:col-span-5 mp-well p-3.5 space-y-2.5 flex flex-col justify-between">
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <span className="font-medium text-[var(--fg-secondary)]">写入内容实时预览（沙丘2 样例）</span>
                    {strmDraftPreview && (
                      <button
                        type="button"
                        onClick={async () => {
                          const ok = await copyTextToClipboard(strmDraftPreview)
                          if (ok) toast.success('已复制预览 STRM URL')
                          else toast.error('复制预览 STRM URL 失败，请手动选中复制')
                        }}
                        className="mp-touch-target inline-flex items-center gap-1 text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                      >
                        <Copy className="h-3 w-3" />
                        复制
                      </button>
                    )}
                  </div>
                  <div className="rounded-lg bg-[var(--field-bg)] px-2.5 py-2 font-mono text-xs leading-relaxed text-[var(--fg-primary)] break-all select-all min-h-[58px] mp-privacy">
                    {strmDraftPreview || '正在生成实时预览...'}
                  </div>
                </div>

                {rewriteStrmMut.isPending ? (
                  <div className="pt-2 border-t border-[var(--mp-hairline)] space-y-2">
                    <div className="flex items-center justify-between gap-2 text-[11px] text-[var(--accent-text)]">
                      <span className="inline-flex items-center gap-1.5 font-medium">
                        <StatusDot status="accent" pulse />
                        正在原子重写存量 .strm（保留原 mtime）…
                      </span>
                      <span className="tabular-nums text-[var(--fg-muted)]">
                        {strmOverviewTotal > 0 ? `共约 ${strmOverviewTotal} 项` : '处理中'}
                      </span>
                    </div>
                    <div
                      role="progressbar"
                      aria-label="正在转换存量 STRM"
                      className="h-1.5 w-full rounded-full bg-[var(--tile-hover-bg)] overflow-hidden"
                    >
                      <div className="h-full w-full rounded-full bg-[var(--accent-primary)]/75 animate-pulse" />
                    </div>
                  </div>
                ) : strmRewriteResult ? (
                  <div className="pt-2 border-t border-[var(--mp-hairline)] text-[11px] tabular-nums text-[var(--fg-secondary)] flex flex-wrap items-center gap-x-3 gap-y-1">
                    <span>
                      转换完成（{formatTimeMs(strmRewriteResult.duration_ms)}，保 mtime）：
                    </span>
                    <span className="text-[var(--status-ok)]">更新 {strmRewriteResult.updated}</span>
                    <span>未变 {strmRewriteResult.unchanged}</span>
                    {strmRewriteResult.skipped_missing > 0 && (
                      <span className="text-[var(--fg-muted)]">缺失 {strmRewriteResult.skipped_missing}</span>
                    )}
                    {strmRewriteResult.failed > 0 && (
                      <span className="text-[var(--status-err)]">失败 {strmRewriteResult.failed}</span>
                    )}
                  </div>
                ) : (
                  <div className="pt-2 border-t border-[var(--mp-hairline)] text-[11px] text-[var(--fg-muted)]">
                    转换存量 .strm 时将原地原子写入并严格恢复原文件修改时间，不会触发 Emby / Jellyfin 重新刮削或全库重扫。
                  </div>
                )}
              </div>
            </div>
          </section>

          {/* 4. 115 秒传与上传策略（核心常显 + 高级延迟/重试参数渐进披露） */}
          <section className="mp-setting-card overflow-hidden">
            <header className="flex flex-wrap items-center justify-between gap-3 px-4 sm:px-[18px] py-3.5 border-b border-[var(--mp-hairline)]">
              <div className="flex items-center gap-3 min-w-0">
                <div className="h-[34px] w-[34px] rounded-[9px] shrink-0 flex items-center justify-center bg-[var(--accent-soft)] text-[var(--accent-text)]">
                  <Upload className="h-[17px] w-[17px]" />
                </div>
                <div className="min-w-0">
                  <h2 className="text-sm font-semibold tracking-[-0.01em] text-[var(--fg-primary)] leading-5">
                    115 秒传与上传策略
                  </h2>
                  <p className="mt-0.5 text-xs text-[var(--fg-muted)]">
                    未命中秒传的处理方案、延迟复检阈值与上传并发控制
                  </p>
                </div>
              </div>
              {uploadDirtyCount > 0 && (
                <Button
                  size="xs"
                  variant="secondary"
                  className="mp-touch-target"
                  loading={saveUploadPolicyMut.isPending}
                  onClick={() => saveUploadPolicyMut.mutate()}
                >
                  <Save className="h-3 w-3" />
                  保存本区
                </Button>
              )}
            </header>

            <div className="p-4 sm:p-[18px] space-y-4">
              {/* 未命中秒传处理方案三选卡片 */}
              <div className="space-y-2">
                <div className="block text-xs font-medium text-[var(--fg-secondary)] mb-1.5">未命中秒传处理方案</div>
                <div
                  role="radiogroup"
                  aria-label="未命中秒传处理方案"
                  onKeyDown={e => {
                    const order = ['direct', 'delay_then_upload', 'rapid_only'] as const
                    const curIdx = order.indexOf(uploadPolicy.non_rapid_strategy)
                    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
                      e.preventDefault()
                      setUploadPolicy(prev => ({
                        ...prev,
                        non_rapid_strategy: order[(curIdx + 1) % order.length],
                      }))
                    } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
                      e.preventDefault()
                      setUploadPolicy(prev => ({
                        ...prev,
                        non_rapid_strategy: order[(curIdx - 1 + order.length) % order.length],
                      }))
                    }
                  }}
                  className="grid grid-cols-1 md:grid-cols-3 gap-2.5"
                >
                  {(
                    [
                      { value: 'direct', title: '立即上传', desc: '未命中秒传即刻走分片上传' },
                      { value: 'delay_then_upload', title: '延迟等待秒传', desc: '先挂起复检秒传，超时后再上传' },
                      { value: 'rapid_only', title: '仅允许秒传', desc: '未命中跳过，不消耗上行带宽' },
                    ] as const
                  ).map(opt => {
                    const active = uploadPolicy.non_rapid_strategy === opt.value
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        onClick={() => setUploadPolicy(prev => ({ ...prev, non_rapid_strategy: opt.value }))}
                        className={cn(
                          'rounded-[10px] px-3.5 py-2.5 text-left transition-colors cursor-pointer border focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40',
                          active
                            ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]/45'
                            : 'bg-[var(--surface-recessed)] border-transparent hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span
                            className={cn(
                              'text-[13px] font-semibold',
                              active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-primary)]',
                            )}
                          >
                            {opt.title}
                          </span>
                          {opt.value === 'delay_then_upload' && (
                            <Badge tone={active ? 'accent' : 'neutral'} className="text-[11px]">
                              推荐
                            </Badge>
                          )}
                        </div>
                        <p className="mt-1 text-xs text-[var(--fg-muted)]">{opt.desc}</p>
                      </button>
                    )
                  })}
                </div>
              </div>

              {/* 常显核心控制：并发数 + 预校验秒传 */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 items-end">
                <div>
                  <Label htmlFor={`${formId}-upload-max-tasks`}>分片上传并发数</Label>
                  <NumberInput
                    id={`${formId}-upload-max-tasks`}
                    min={1}
                    max={6}
                    value={uploadPolicy.max_upload_tasks}
                    onValueChange={v => setUploadPolicy(prev => ({ ...prev, max_upload_tasks: v }))}
                  />
                </div>
                <label className="mp-switch-card h-8.5 flex items-center justify-between gap-3 px-3 cursor-pointer select-none">
                  <span className="text-[13px] font-medium text-[var(--fg-primary)] truncate">
                    上传前预校验秒传
                  </span>
                  <Switch
                    checked={uploadPolicy.check_instant_upload}
                    onCheckedChange={checked =>
                      setUploadPolicy(prev => ({ ...prev, check_instant_upload: checked }))
                    }
                  />
                </label>
              </div>

              {/* 渐进披露：低频高级参数（延迟等待秒传、复检间隔与失败重试）默认折叠 */}
              <div className="border-t border-[var(--mp-hairline)] pt-3">
                <button
                  type="button"
                  aria-expanded={uploadAdvancedOpen}
                  onClick={() => setUploadAdvancedOpen(v => !v)}
                  className="mp-touch-target w-full flex items-center justify-between gap-2 text-left text-xs font-medium text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                >
                  <span className="inline-flex items-center gap-1.5">
                    {uploadAdvancedOpen ? (
                      <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                    ) : (
                      <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                    )}
                    高级参数（延迟等待秒传与失败重试）
                  </span>
                  <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">
                    重试 {uploadPolicy.upload_retry_count} 次 · 延迟 {uploadPolicy.delay_upload_seconds}s
                  </span>
                </button>

                <Collapsible open={uploadAdvancedOpen}>
                  <div className="mt-3 mp-well p-3.5 space-y-4">
                    <div
                      inert={uploadPolicy.non_rapid_strategy !== 'delay_then_upload' || undefined}
                      aria-disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload' || undefined}
                      className={cn(
                        'space-y-3 transition-opacity',
                        uploadPolicy.non_rapid_strategy !== 'delay_then_upload' && 'opacity-50 pointer-events-none',
                      )}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-xs font-semibold text-[var(--fg-secondary)]">延迟等待与秒传复检</span>
                        {uploadPolicy.non_rapid_strategy !== 'delay_then_upload' && (
                          <span className="text-[11px] text-[var(--fg-muted)]">仅「延迟等待秒传」方案生效</span>
                        )}
                      </div>
                      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
                        <div>
                          <Label htmlFor={`${formId}-upload-delay-sec`}>延迟等待时长</Label>
                          <NumberInput
                            id={`${formId}-upload-delay-sec`}
                            min={0}
                            unit="秒"
                            disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                            value={uploadPolicy.delay_upload_seconds}
                            onValueChange={v => setUploadPolicy(prev => ({ ...prev, delay_upload_seconds: v }))}
                          />
                        </div>
                        <div>
                          <Label htmlFor={`${formId}-upload-instant-interval`}>秒传重试间隔</Label>
                          <NumberInput
                            id={`${formId}-upload-instant-interval`}
                            min={10}
                            unit="秒"
                            disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                            value={uploadPolicy.instant_check_interval}
                            onValueChange={v => setUploadPolicy(prev => ({ ...prev, instant_check_interval: v }))}
                          />
                        </div>
                        <div>
                          <Label htmlFor={`${formId}-upload-instant-count`}>最大秒传重试</Label>
                          <NumberInput
                            id={`${formId}-upload-instant-count`}
                            min={0}
                            max={50}
                            unit="次"
                            disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                            value={uploadPolicy.instant_check_count}
                            onValueChange={v => setUploadPolicy(prev => ({ ...prev, instant_check_count: v }))}
                          />
                        </div>
                        <div>
                          <Label htmlFor={`${formId}-upload-small-threshold`}>小文件直传阈值</Label>
                          <NumberInput
                            id={`${formId}-upload-small-threshold`}
                            min={0}
                            unit="MB"
                            disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                            value={uploadPolicy.small_file_threshold_mb}
                            onValueChange={v => setUploadPolicy(prev => ({ ...prev, small_file_threshold_mb: v }))}
                          />
                        </div>
                      </div>
                      <label className="flex items-center justify-between gap-3 pt-1 cursor-pointer select-none">
                        <span className="text-[12.5px] text-[var(--fg-secondary)]">
                          等待上传期间先生成本地 STRM
                        </span>
                        <Switch
                          disabled={uploadPolicy.non_rapid_strategy !== 'delay_then_upload'}
                          checked={uploadPolicy.pre_upload_local_strm}
                          onCheckedChange={checked =>
                            setUploadPolicy(prev => ({ ...prev, pre_upload_local_strm: checked }))
                          }
                        />
                      </label>
                    </div>

                    <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-3">
                      <div className="text-xs font-semibold text-[var(--fg-secondary)]">分片上传失败重试</div>
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <div>
                          <Label htmlFor={`${formId}-upload-retry-count`}>失败自动重试</Label>
                          <NumberInput
                            id={`${formId}-upload-retry-count`}
                            min={0}
                            max={10}
                            unit="次"
                            value={uploadPolicy.upload_retry_count}
                            onValueChange={v => setUploadPolicy(prev => ({ ...prev, upload_retry_count: v }))}
                          />
                        </div>
                        <div>
                          <Label htmlFor={`${formId}-upload-retry-interval`}>失败重试间隔</Label>
                          <NumberInput
                            id={`${formId}-upload-retry-interval`}
                            min={5}
                            unit="秒"
                            value={uploadPolicy.upload_retry_interval}
                            onValueChange={v => setUploadPolicy(prev => ({ ...prev, upload_retry_interval: v }))}
                          />
                        </div>
                      </div>
                    </div>
                  </div>
                </Collapsible>
              </div>
            </div>
          </section>

          <UnsavedChangesBar
            visible={settingsDirtyCount > 0}
            count={settingsDirtyCount}
            saving={saveRateMut.isPending || saveStrmPolicyMut.isPending || saveUploadPolicyMut.isPending}
            onSave={saveAllDirtySettings}
            onDiscard={discardActiveTabChanges}
          />
        </div>
      )}

      <StoragePathPickerDialog
        open={strmOutputPickerOpen}
        onOpenChange={setStrmOutputPickerOpen}
        storage="local"
        initialPath={strmPolicy.strm_output_dir.trim() || '/'}
        storageOptions={[{ value: 'local', label: '本地存储' }]}
        title="选择 STRM 本地输出根目录"
        description="选择本地存放 .strm 镜像目录树的根文件夹。"
        allowClear={false}
        onSelect={({ path }) => {
          setStrmPolicy(prev => ({ ...prev, strm_output_dir: path }))
          setStrmOutputPickerOpen(false)
        }}
      />

      {/* 115 双通道扫码授权弹窗 */}
      <Cloud115QrModal
        open={qrModal.open}
        initialMode={qrModal.mode}
        channelStatus={channelSnapshot}
        onOpenChange={open => setQrModal(prev => ({ ...prev, open }))}
        onAuthorized={() => {
          void queryClient.invalidateQueries({ queryKey: ['cloud', 'guard'] })
          void queryClient.invalidateQueries({ queryKey: ['cloud', 'credentials'] })
          void queryClient.invalidateQueries({ queryKey: ['dashboard', 'storage'] })
          void queryClient.invalidateQueries({ queryKey: ['storage', 'usage', 'u115'] })
          void queryClient.invalidateQueries({ queryKey: ['system', 'settings-hydration'] })
        }}
      />

      {/* 强行解除 115 风控冷却二次确认 */}
      <DangerConfirmDialog
        open={resetGuardConfirmOpen}
        onOpenChange={setResetGuardConfirmOpen}
        title="强行解除 115 风控冷却？"
        description="冷却保护用于避免账号被 115 持续限流，建议等待倒计时自然结束。"
        impacts={[
          '强行解除并恢复高频请求可能立即触发 115 二次限流，并升级为更长冷却时长',
          'OpenAPI 冷却期间 Cookie 302 播放直链通道不受影响',
        ]}
        confirmText="确认解除冷却"
        loading={resetGuardMut.isPending}
        onConfirm={() => resetGuardMut.mutate()}
      />

      {/* 停止 302 反代二次确认 */}
      <DangerConfirmDialog
        open={stopWarpConfirmOpen}
        onOpenChange={setStopWarpConfirmOpen}
        title="停止 302 反代服务？"
        description="停止后，正在进行的直链播放与预热任务将立即中断。"
        impacts={[
          '正在播放中的 Emby / Jellyfin 302 直链流会立即中断',
          '播放器预热与媒体信息回填将暂停，直到重新启动反代',
        ]}
        confirmText="停止反代"
        loading={toggleWarpMut.isPending}
        onConfirm={() => toggleWarpMut.mutate(false)}
      />

      {/* 批量转换存量 STRM 二次确认 */}
      <DangerConfirmDialog
        open={rewriteConfirmOpen}
        onOpenChange={setRewriteConfirmOpen}
        title="转换全部存量 STRM 文件？"
        description="执行前将同步保存当前 URL 模板配置，并原地原子重写存量 .strm 文件（保留原文件修改时间）。"
        impacts={[
          <span className="mp-privacy">
            {`目标模板：${strmPolicy.strm_url_template.trim() || '极简直读（默认模板）'}`}
          </span>,
          <span className="font-mono text-xs break-all mp-privacy">
            {`样例预览 URL：${strmDraftPreview || '待生成'}`}
          </span>,
          `预计扫描并重写 ${strmOverviewTotal > 0 ? `${strmOverviewTotal} 个` : '全部'}存量 .strm 文件`,
          '将同步保存当前 URL 模板为全局默认格式，执行期间可随时点击「取消转换」中止',
        ]}
        confirmText="确认保存并转换"
        onConfirm={() => {
          setRewriteConfirmOpen(false)
          rewriteStrmMut.mutate()
        }}
      />

      {/* 清理失效 STRM 二次确认 */}
      <DangerConfirmDialog
        open={cleanOrphanOpen}
        onOpenChange={setCleanOrphanOpen}
        title="清理失效 STRM？"
        description="将批量扫描本地目录并移除失效或孤立的 STRM 文件。"
        impacts={[
          '仅删除本地失效或孤立的 .strm 文件',
          '同目录外挂字幕与 115 网盘源文件均保留不受影响',
        ]}
        confirmText="清理失效 STRM"
        loading={runAuditMut.isPending}
        onConfirm={() => runAuditMut.mutate(true)}
      />

      {guardDialog}
    </div>
  )
}
