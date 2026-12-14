import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  Activity,
  AlertCircle,
  ArrowLeft,
  ArrowRight,
  Check,
  CheckCircle2,
  Copy,
  Download,
  FolderTree,
  Globe,
  HardDrive,
  Moon,
  RefreshCw,
  Server,
  ShieldCheck,
  SkipForward,
  Sparkles,
  Sun,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  Collapsible,
  ConfirmDialog,
  InlineNote,
  Input,
  Label,
  NeoLogoMark,
  PageTitle,
  Select,
  Skeleton,
  Surface,
  Switch,
  Well,
  cn,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import { useUIStore } from '@/stores/uiStore'

const SETUP_DRAFT_KEY = 'mp-neo-setup-wizard-draft'
const FORM_PROBE_KEY = '__form__'

interface WizardDownloaderSummary {
  name: string
  type: string
  host: string
  username?: string
  default?: boolean
  enabled?: boolean
  has_password?: boolean
  has_apikey?: boolean
}

interface WizardMediaServerSummary {
  name: string
  type: string
  host: string
  play_host?: string
  username?: string
  enabled?: boolean
  has_apikey?: boolean
}

interface WizardDirectorySummary {
  name: string
  storage: string
  download_path: string
  library_storage: string
  library_path: string
  transfer_type: string
}

interface WizardFilterProfileSummary {
  name: string
  description?: string
  enabled: boolean
  media_type?: string
}

interface SetupWizardSummary {
  proxy_host?: string
  tmdb_api_key_configured?: boolean
  tmdb_api_key_masked?: string
  site_count?: number
  active_site_count?: number
  downloaders?: WizardDownloaderSummary[]
  media_servers?: WizardMediaServerSummary[]
  directories?: WizardDirectorySummary[]
  directory_count?: number
  neowarp?: {
    enabled?: boolean
    listen_port?: number
    server_type?: string
    server_name?: string
    upstream_url?: string
  }
  filter_profiles?: WizardFilterProfileSummary[]
  active_filter_profile?: string
}

interface SetupWizardPayloadResponse {
  completed?: boolean
  needs_setup?: boolean
  auto_detected?: boolean
  skipped?: boolean
  summary?: SetupWizardSummary
}

interface ProbeState {
  busy: boolean
  ok?: boolean
  message?: string
}

interface SetupWizardDraft {
  step?: number
  proxyHost?: string
  dlMode?: 'keep' | 'edit' | 'skip'
  dlType?: string
  dlName?: string
  dlHost?: string
  dlUsername?: string
  dirMode?: 'keep' | 'edit' | 'skip'
  dirStorage?: string
  dirDownloadPath?: string
  dirLibraryStorage?: string
  dirLibraryPath?: string
  dirTransferType?: string
  msMode?: 'keep' | 'edit' | 'skip'
  msType?: string
  msName?: string
  msHost?: string
  neoWarpEnabled?: boolean
  neoWarpPort?: string
  filterPreset?: string
}

interface BaselineSnapshot {
  proxyHost: string
  dlMode: 'keep' | 'edit' | 'skip'
  dirMode: 'keep' | 'edit' | 'skip'
  msMode: 'keep' | 'edit' | 'skip'
  neoWarpEnabled: boolean
  neoWarpPort: string
  filterPreset: string
}

interface StepValidationResult {
  errors: Record<string, string>
  firstFieldId?: string
  summaryMessage?: string
}

const STEPS = [
  { id: 1, title: '基础与网络', icon: ShieldCheck },
  { id: 2, title: '下载器与目录', icon: Download },
  { id: 3, title: '媒体服与反代', icon: Zap },
  { id: 4, title: '规则与完成', icon: Sparkles },
] as const

const STORAGE_LABELS: Record<string, string> = {
  local: '本地存储',
  u115: '115 网盘',
}

function formatStorageLabel(storage: string): string {
  return STORAGE_LABELS[storage] || storage
}

const FILTER_PRESET_OPTIONS = [
  { value: '4k_collect', label: '4K 影音收藏（REMUX / WEB-DL，有更好版本自动升级）' },
  { value: 'jp_kr_drama', label: '日韩剧追更（4K/1080p WEB-DL · 中字优先）' },
  { value: 'anime', label: '动漫番剧（BD 原盘自动升级 + 1080p 新番字幕组）' },
  { value: 'slim_1080p', label: '省流 1080P（屏蔽 4K · 限制单集体积）' },
  { value: 'skip', label: '暂不创建默认规则组' },
]

function readDraft(): SetupWizardDraft | null {
  try {
    const raw = sessionStorage.getItem(SETUP_DRAFT_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? (parsed as SetupWizardDraft) : null
  } catch {
    return null
  }
}

function writeDraft(draft: SetupWizardDraft): void {
  try {
    sessionStorage.setItem(SETUP_DRAFT_KEY, JSON.stringify(draft))
  } catch {
    // 忽略浏览器隐私模式或配额异常
  }
}

function clearDraft(): void {
  try {
    sessionStorage.removeItem(SETUP_DRAFT_KEY)
  } catch {
    // ignore
  }
}

function isValidHttpUrl(raw: string): boolean {
  const value = raw.trim()
  if (!value || /\s/.test(value)) return false
  try {
    const parsed = new URL(value)
    return parsed.protocol === 'http:' || parsed.protocol === 'https:'
  } catch {
    return false
  }
}

function isValidProxyUrl(raw: string): boolean {
  const value = raw.trim()
  if (!value) return true
  if (/\s/.test(value)) return false
  if (/^(https?|socks5h?|socks4):\/\//i.test(value)) {
    try {
      const parsed = new URL(value)
      return Boolean(parsed.hostname)
    } catch {
      return false
    }
  }
  return /^[^/\s:]+:\d{1,5}$/.test(value)
}

/**
 * 仅用于 API Key / 凭据 / 外部服务密码的隐私输入框（明文 + .mp-privacy + 一键复制）。
 */
function PrivacyInput({
  value,
  onChange,
  placeholder,
  className,
  id,
  autoComplete = 'off',
  invalid,
}: {
  value: string
  onChange: (val: string) => void
  placeholder?: string
  className?: string
  id?: string
  autoComplete?: string
  invalid?: boolean
}) {
  return (
    <div className="relative">
      <Input
        id={id}
        type="text"
        autoComplete={autoComplete}
        spellCheck={false}
        aria-invalid={invalid || undefined}
        value={value}
        onChange={e => onChange(e.target.value)}
        placeholder={placeholder}
        className={cn(
          'font-mono text-xs mp-privacy',
          value && 'pr-9',
          invalid && 'border-[var(--status-err)] focus:border-[var(--status-err)] focus-visible:ring-[var(--status-err)]/25',
          className,
        )}
      />
      {value && (
        <button
          type="button"
          title="复制内容"
          aria-label="复制内容"
          onClick={async () => {
            const ok = await copyTextToClipboard(value)
            if (ok) toast.info('已复制到剪贴板')
            else toast.error('复制失败，请手动选中复制')
          }}
          className="mp-touch-target absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
        >
          <Copy className="h-3.5 w-3.5" />
        </button>
      )}
    </div>
  )
}

function FieldError({ message }: { message?: string }) {
  if (!message) return null
  return (
    <p role="alert" className="mt-1 text-xs text-[var(--status-err)]">
      {message}
    </p>
  )
}

export default function SetupWizardPage() {
  const uid = useId()
  const navigate = useNavigate()
  const theme = useUIStore(s => s.theme)
  const toggleTheme = useUIStore(s => s.toggleTheme)

  const [step, setStep] = useState(1)
  const [visitedStep4, setVisitedStep4] = useState(false)
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState('')
  const [saving, setSaving] = useState(false)
  const [skipping, setSkipping] = useState(false)
  const [skipConfirmOpen, setSkipConfirmOpen] = useState(false)
  const [submitError, setSubmitError] = useState('')
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [completedExit, setCompletedExit] = useState(false)

  const hydratedRef = useRef(false)
  const pendingFocusRef = useRef<string | null>(null)

  const [meta, setMeta] = useState<{
    completed: boolean
    autoDetected: boolean
    siteCount: number
    activeSiteCount: number
    tmdbConfigured: boolean
    tmdbMasked: string
    existingDownloaders: WizardDownloaderSummary[]
    existingMediaServers: WizardMediaServerSummary[]
    existingDirectories: WizardDirectorySummary[]
    existingProfiles: WizardFilterProfileSummary[]
  }>({
    completed: false,
    autoDetected: false,
    siteCount: 0,
    activeSiteCount: 0,
    tmdbConfigured: false,
    tmdbMasked: '',
    existingDownloaders: [],
    existingMediaServers: [],
    existingDirectories: [],
    existingProfiles: [],
  })

  const [baseline, setBaseline] = useState<BaselineSnapshot>({
    proxyHost: '',
    dlMode: 'edit',
    dirMode: 'edit',
    msMode: 'edit',
    neoWarpEnabled: false,
    neoWarpPort: '8097',
    filterPreset: '4k_collect',
  })

  // Step 1
  const [proxyHost, setProxyHost] = useState('')
  const [initialProxyHost, setInitialProxyHost] = useState('')
  const [tmdbApiKey, setTmdbApiKey] = useState('')

  // Step 2 - Downloader & Directory
  const [dlMode, setDlMode] = useState<'keep' | 'edit' | 'skip'>('edit')
  const [dlType, setDlType] = useState('qbittorrent')
  const [dlName, setDlName] = useState('')
  const [dlHost, setDlHost] = useState('')
  const [dlUsername, setDlUsername] = useState('')
  const [dlPassword, setDlPassword] = useState('')
  const [dlApiKey, setDlApiKey] = useState('')
  const [dlProbes, setDlProbes] = useState<Record<string, ProbeState>>({})

  const [dirMode, setDirMode] = useState<'keep' | 'edit' | 'skip'>('edit')
  const [dirStorage, setDirStorage] = useState('local')
  const [dirDownloadPath, setDirDownloadPath] = useState('')
  const [dirLibraryStorage, setDirLibraryStorage] = useState('local')
  const [dirLibraryPath, setDirLibraryPath] = useState('')
  const [dirTransferType, setDirTransferType] = useState('link')

  // Step 3 - MediaServer & Neo-Warp
  const [msMode, setMsMode] = useState<'keep' | 'edit' | 'skip'>('edit')
  const [msType, setMsType] = useState('emby')
  const [msName, setMsName] = useState('')
  const [msHost, setMsHost] = useState('')
  const [msApiKey, setMsApiKey] = useState('')
  const [msProbes, setMsProbes] = useState<Record<string, ProbeState>>({})

  const [neoWarpEnabled, setNeoWarpEnabled] = useState(false)
  const [neoWarpPort, setNeoWarpPort] = useState('8097')

  // Step 4 - Filter Preset
  const [filterPreset, setFilterPreset] = useState('4k_collect')

  const loadWizardState = useCallback(async () => {
    setLoading(true)
    setLoadError('')
    try {
      const raw = await api.get<{ success?: boolean; data?: SetupWizardPayloadResponse } | SetupWizardPayloadResponse>(
        'system/setup-wizard',
      )
      if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
        hydratedRef.current = true
        return
      }
      const payload = (
        'data' in raw && raw.data && typeof raw.data === 'object' ? raw.data : raw
      ) as SetupWizardPayloadResponse

      // 已完成初始化或非首次未配置态时直接跳转回仪表板，确保装机向导仅在初次部署时出现
      const alreadySetup =
        payload.needs_setup === false ||
        (payload.completed === true && payload.needs_setup !== true)
      if (alreadySetup) {
        clearDraft()
        setCompletedExit(true)
        navigate('/', { replace: true })
        return
      }

      const summary = payload.summary
      const dls = Array.isArray(summary?.downloaders) ? summary!.downloaders : []
      const mss = Array.isArray(summary?.media_servers) ? summary!.media_servers : []
      const dirs = Array.isArray(summary?.directories) ? summary!.directories : []
      const profiles = Array.isArray(summary?.filter_profiles) ? summary!.filter_profiles : []

      if (summary && typeof summary === 'object') {
        setMeta({
          completed: Boolean(payload.completed),
          autoDetected: Boolean(payload.auto_detected),
          siteCount: Number(summary.site_count || 0),
          activeSiteCount: Number(summary.active_site_count || 0),
          tmdbConfigured: Boolean(summary.tmdb_api_key_configured),
          tmdbMasked: String(summary.tmdb_api_key_masked || ''),
          existingDownloaders: dls,
          existingMediaServers: mss,
          existingDirectories: dirs,
          existingProfiles: profiles,
        })
      }

      const serverProxy = String(summary?.proxy_host || '')
      const serverDlMode: 'keep' | 'edit' | 'skip' = dls.length > 0 ? 'keep' : 'edit'
      const serverDirMode: 'keep' | 'edit' | 'skip' = dirs.length > 0 ? 'keep' : 'edit'
      const serverMsMode: 'keep' | 'edit' | 'skip' = mss.length > 0 ? 'keep' : 'edit'
      const serverWarpEnabled = Boolean(summary?.neowarp?.enabled)
      const serverWarpPort =
        summary?.neowarp?.listen_port && Number(summary.neowarp.listen_port) > 0
          ? String(summary.neowarp.listen_port)
          : '8097'
      const serverPreset = profiles.length > 0 ? 'keep_existing' : '4k_collect'

      setInitialProxyHost(serverProxy)
      setBaseline({
        proxyHost: serverProxy,
        dlMode: serverDlMode,
        dirMode: serverDirMode,
        msMode: serverMsMode,
        neoWarpEnabled: serverWarpEnabled,
        neoWarpPort: serverWarpPort,
        filterPreset: serverPreset,
      })

      const draft = readDraft()
      setProxyHost(draft?.proxyHost !== undefined ? draft.proxyHost : serverProxy)
      setDlMode(
        draft?.dlMode && (draft.dlMode !== 'keep' || dls.length > 0) ? draft.dlMode : serverDlMode,
      )
      if (draft?.dlType) setDlType(draft.dlType)
      if (draft?.dlName !== undefined) setDlName(draft.dlName)
      if (draft?.dlHost !== undefined) setDlHost(draft.dlHost)
      if (draft?.dlUsername !== undefined) setDlUsername(draft.dlUsername)

      setDirMode(
        draft?.dirMode && (draft.dirMode !== 'keep' || dirs.length > 0) ? draft.dirMode : serverDirMode,
      )
      if (draft?.dirStorage) setDirStorage(draft.dirStorage)
      if (draft?.dirDownloadPath !== undefined) setDirDownloadPath(draft.dirDownloadPath)
      if (draft?.dirLibraryStorage) setDirLibraryStorage(draft.dirLibraryStorage)
      if (draft?.dirLibraryPath !== undefined) setDirLibraryPath(draft.dirLibraryPath)
      if (draft?.dirTransferType) setDirTransferType(draft.dirTransferType)

      setMsMode(
        draft?.msMode && (draft.msMode !== 'keep' || mss.length > 0) ? draft.msMode : serverMsMode,
      )
      if (draft?.msType) setMsType(draft.msType)
      if (draft?.msName !== undefined) setMsName(draft.msName)
      if (draft?.msHost !== undefined) setMsHost(draft.msHost)

      setNeoWarpEnabled(draft?.neoWarpEnabled !== undefined ? draft.neoWarpEnabled : serverWarpEnabled)
      setNeoWarpPort(draft?.neoWarpPort !== undefined ? draft.neoWarpPort : serverWarpPort)
      setFilterPreset(
        draft?.filterPreset && (draft.filterPreset !== 'keep_existing' || profiles.length > 0)
          ? draft.filterPreset
          : serverPreset,
      )
      if (draft?.step && draft.step >= 1 && draft.step <= 4) {
        setStep(draft.step)
      }
      hydratedRef.current = true
    } catch (err) {
      const msg = err instanceof Error && err.message ? err.message : '无法读取当前系统配置，已切换为空白配置态'
      setLoadError(msg)
      // 探测失败时仍允许恢复本地草稿并继续填写
      const draft = readDraft()
      if (draft) {
        if (draft.proxyHost !== undefined) setProxyHost(draft.proxyHost)
        if (draft.dlMode && draft.dlMode !== 'keep') setDlMode(draft.dlMode)
        if (draft.dlType) setDlType(draft.dlType)
        if (draft.dlName !== undefined) setDlName(draft.dlName)
        if (draft.dlHost !== undefined) setDlHost(draft.dlHost)
        if (draft.dlUsername !== undefined) setDlUsername(draft.dlUsername)
        if (draft.dirMode && draft.dirMode !== 'keep') setDirMode(draft.dirMode)
        if (draft.dirStorage) setDirStorage(draft.dirStorage)
        if (draft.dirDownloadPath !== undefined) setDirDownloadPath(draft.dirDownloadPath)
        if (draft.dirLibraryStorage) setDirLibraryStorage(draft.dirLibraryStorage)
        if (draft.dirLibraryPath !== undefined) setDirLibraryPath(draft.dirLibraryPath)
        if (draft.dirTransferType) setDirTransferType(draft.dirTransferType)
        if (draft.msMode && draft.msMode !== 'keep') setMsMode(draft.msMode)
        if (draft.msType) setMsType(draft.msType)
        if (draft.msName !== undefined) setMsName(draft.msName)
        if (draft.msHost !== undefined) setMsHost(draft.msHost)
        if (draft.neoWarpEnabled !== undefined) setNeoWarpEnabled(draft.neoWarpEnabled)
        if (draft.neoWarpPort !== undefined) setNeoWarpPort(draft.neoWarpPort)
        if (draft.filterPreset && draft.filterPreset !== 'keep_existing') setFilterPreset(draft.filterPreset)
      }
      hydratedRef.current = true
    } finally {
      setLoading(false)
    }
  }, [navigate])

  useEffect(() => {
    void loadWizardState()
  }, [loadWizardState])

  // 记录是否访问过 Step 4，避免新装初始态在第 1 步就给第 4 步画假绿勾
  useEffect(() => {
    if (step === 4) setVisitedStep4(true)
  }, [step])

  // 当切步后有待聚焦的错误字段时自动归位焦点
  useEffect(() => {
    const targetId = pendingFocusRef.current
    if (!targetId) return
    pendingFocusRef.current = null
    const timer = window.setTimeout(() => {
      const el = document.getElementById(targetId)
      if (el && typeof el.focus === 'function') {
        el.focus()
      }
    }, 0)
    return () => window.clearTimeout(timer)
  }, [step])

  // 计算表单是否存在未保存的编辑
  const isDirty = useMemo(() => {
    if (loading || completedExit) return false
    return (
      proxyHost !== baseline.proxyHost ||
      tmdbApiKey.trim() !== '' ||
      dlMode !== baseline.dlMode ||
      dlName.trim() !== '' ||
      dlHost.trim() !== '' ||
      dlUsername.trim() !== '' ||
      dlPassword !== '' ||
      dlApiKey.trim() !== '' ||
      dirMode !== baseline.dirMode ||
      dirDownloadPath.trim() !== '' ||
      dirLibraryPath.trim() !== '' ||
      dirStorage !== 'local' ||
      dirLibraryStorage !== 'local' ||
      dirTransferType !== 'link' ||
      msMode !== baseline.msMode ||
      msName.trim() !== '' ||
      msHost.trim() !== '' ||
      msApiKey.trim() !== '' ||
      neoWarpEnabled !== baseline.neoWarpEnabled ||
      neoWarpPort !== baseline.neoWarpPort ||
      filterPreset !== baseline.filterPreset
    )
  }, [
    loading,
    completedExit,
    proxyHost,
    baseline,
    tmdbApiKey,
    dlMode,
    dlName,
    dlHost,
    dlUsername,
    dlPassword,
    dlApiKey,
    dirMode,
    dirDownloadPath,
    dirLibraryPath,
    dirStorage,
    dirLibraryStorage,
    dirTransferType,
    msMode,
    msName,
    msHost,
    msApiKey,
    neoWarpEnabled,
    neoWarpPort,
    filterPreset,
  ])

  // 非敏感草稿自动暂存至 sessionStorage（不包含 API Key 与密码）
  useEffect(() => {
    if (!hydratedRef.current || loading || completedExit) return
    if (!isDirty && step === 1) {
      clearDraft()
      return
    }
    writeDraft({
      step,
      proxyHost,
      dlMode,
      dlType,
      dlName,
      dlHost,
      dlUsername,
      dirMode,
      dirStorage,
      dirDownloadPath,
      dirLibraryStorage,
      dirLibraryPath,
      dirTransferType,
      msMode,
      msType,
      msName,
      msHost,
      neoWarpEnabled,
      neoWarpPort,
      filterPreset,
    })
  }, [
    loading,
    completedExit,
    isDirty,
    step,
    proxyHost,
    dlMode,
    dlType,
    dlName,
    dlHost,
    dlUsername,
    dirMode,
    dirStorage,
    dirDownloadPath,
    dirLibraryStorage,
    dirLibraryPath,
    dirTransferType,
    msMode,
    msType,
    msName,
    msHost,
    neoWarpEnabled,
    neoWarpPort,
    filterPreset,
  ])

  const { guardDialog } = useUnsavedGuard(isDirty)

  const clearFieldError = (key: string) => {
    setFieldErrors(prev => {
      if (!(key in prev)) return prev
      const next = { ...prev }
      delete next[key]
      return next
    })
  }

  // 步骤级内联校验
  const validateStep = useCallback(
    (targetStep: number): StepValidationResult => {
      const errors: Record<string, string> = {}
      let firstFieldId: string | undefined

      const addErr = (key: string, fieldId: string, msg: string) => {
        if (!errors[key]) {
          errors[key] = msg
          if (!firstFieldId) firstFieldId = fieldId
        }
      }

      if (targetStep === 1) {
        if (proxyHost.trim() && !isValidProxyUrl(proxyHost)) {
          addErr('proxyHost', 'wizard-proxy', '代理地址格式无效，请输入如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080')
        }
      }

      if (targetStep === 2) {
        if (dlMode === 'edit') {
          const hasAuxDl = Boolean(dlName.trim() || dlUsername.trim() || dlPassword || dlApiKey.trim())
          if (hasAuxDl && !dlHost.trim()) {
            addErr('dlHost', 'wizard-dl-host', '已填写下载器配置项，请补充访问地址（或切换为「跳过」）')
          } else if (dlHost.trim() && !isValidHttpUrl(dlHost)) {
            addErr('dlHost', 'wizard-dl-host', '访问地址需为有效的 http:// 或 https:// 地址')
          }
        }
        if (dirMode === 'edit') {
          const hasSrc = Boolean(dirDownloadPath.trim())
          const hasDest = Boolean(dirLibraryPath.trim())
          if (hasSrc && !hasDest) {
            addErr('dirLibraryPath', 'wizard-dir-dest', '请同时填写目标媒体库目录（或切换为「跳过」）')
          } else if (!hasSrc && hasDest) {
            addErr('dirDownloadPath', 'wizard-dir-src', '请同时填写下载源目录（或切换为「跳过」）')
          }
        }
      }

      if (targetStep === 3) {
        if (msMode === 'edit') {
          const hasAuxMs = Boolean(msName.trim() || msApiKey.trim())
          if (hasAuxMs && !msHost.trim()) {
            addErr('msHost', 'wizard-ms-host', '已填写媒体服务器配置项，请补充服务器地址（或切换为「跳过」）')
          } else if (msHost.trim() && !isValidHttpUrl(msHost)) {
            addErr('msHost', 'wizard-ms-host', '服务器地址需为有效的 http:// 或 https:// 地址')
          }
        }
        if (neoWarpEnabled) {
          const portNum = Number.parseInt(neoWarpPort.trim(), 10)
          if (!Number.isFinite(portNum) || String(portNum) !== neoWarpPort.trim() || portNum < 1 || portNum > 65535) {
            addErr('neoWarpPort', 'wizard-neowarp-port', 'Neo-Warp 反代端口必须在 1–65535 之间')
          }
        }
      }

      const firstMsg = firstFieldId ? Object.values(errors)[0] : undefined
      return { errors, firstFieldId, summaryMessage: firstMsg }
    },
    [
      proxyHost,
      dlMode,
      dlName,
      dlHost,
      dlUsername,
      dlPassword,
      dlApiKey,
      dirMode,
      dirDownloadPath,
      dirLibraryPath,
      msMode,
      msName,
      msHost,
      msApiKey,
      neoWarpEnabled,
      neoWarpPort,
    ],
  )

  const focusFieldById = (fieldId: string | undefined, targetStep?: number) => {
    if (!fieldId) return
    if (targetStep !== undefined && targetStep !== step) {
      pendingFocusRef.current = fieldId
      setStep(targetStep)
      return
    }
    const el = document.getElementById(fieldId)
    if (el && typeof el.focus === 'function') {
      el.focus()
    }
  }

  // 步骤真实状态计算（消灭假绿勾）
  const stepStatuses = useMemo(() => {
    const v1 = validateStep(1)
    const v2 = validateStep(2)
    const v3 = validateStep(3)

    const s1HasError = Object.keys(v1.errors).length > 0
    const s2HasError = Object.keys(v2.errors).length > 0
    const s3HasError = Object.keys(v3.errors).length > 0

    const dlProbeOk = Object.values(dlProbes).some(p => p.ok)
    const msProbeOk = Object.values(msProbes).some(p => p.ok)

    const s1Status: 'ok' | 'skipped' | 'error' | 'idle' = s1HasError
      ? 'error'
      : proxyHost.trim() || tmdbApiKey.trim() || meta.tmdbConfigured || meta.siteCount > 0
        ? 'ok'
        : 'idle'

    const dlConfigured =
      (dlMode === 'keep' && meta.existingDownloaders.length > 0) ||
      (dlMode === 'edit' && Boolean(dlHost.trim())) ||
      dlProbeOk
    const dirConfigured =
      (dirMode === 'keep' && meta.existingDirectories.length > 0) ||
      (dirMode === 'edit' && Boolean(dirDownloadPath.trim() && dirLibraryPath.trim()))
    const s2Status: 'ok' | 'skipped' | 'error' | 'idle' = s2HasError
      ? 'error'
      : dlMode === 'skip' && dirMode === 'skip'
        ? 'skipped'
        : dlConfigured || dirConfigured
          ? 'ok'
          : 'idle'

    const msConfigured =
      (msMode === 'keep' && meta.existingMediaServers.length > 0) ||
      (msMode === 'edit' && Boolean(msHost.trim())) ||
      msProbeOk
    const s3Status: 'ok' | 'skipped' | 'error' | 'idle' = s3HasError
      ? 'error'
      : msMode === 'skip' && !neoWarpEnabled
        ? 'skipped'
        : msConfigured || neoWarpEnabled
          ? 'ok'
          : 'idle'

    const s4Status: 'ok' | 'skipped' | 'error' | 'idle' =
      s1HasError || s2HasError || s3HasError
        ? 'error'
        : filterPreset === 'skip'
          ? 'skipped'
          : meta.existingProfiles.length > 0 || visitedStep4 || filterPreset !== baseline.filterPreset
            ? 'ok'
            : 'idle'

    return { 1: s1Status, 2: s2Status, 3: s3Status, 4: s4Status } as Record<number, 'ok' | 'skipped' | 'error' | 'idle'>
  }, [
    validateStep,
    dlProbes,
    msProbes,
    proxyHost,
    tmdbApiKey,
    meta,
    dlMode,
    dlHost,
    dirMode,
    dirDownloadPath,
    dirLibraryPath,
    msMode,
    msHost,
    neoWarpEnabled,
    filterPreset,
    visitedStep4,
    baseline.filterPreset,
  ])

  const handleGoStep = (targetStep: number) => {
    if (targetStep === step) return
    // 向前推进时校验当前步；向回跳允许直接回看修改
    if (targetStep > step) {
      const res = validateStep(step)
      if (Object.keys(res.errors).length > 0) {
        setFieldErrors(prev => ({ ...prev, ...res.errors }))
        focusFieldById(res.firstFieldId)
        return
      }
    }
    setSubmitError('')
    setStep(targetStep)
  }

  const applyDownloaderToForm = (item: WizardDownloaderSummary) => {
    setDlMode('edit')
    setDlName(item.name || '')
    setDlType(item.type || 'qbittorrent')
    setDlHost(item.host || '')
    setDlUsername(item.username || '')
    setDlPassword('')
    setDlApiKey('')
    clearFieldError('dlHost')
    setDlProbes(prev => {
      const next = { ...prev }
      delete next[FORM_PROBE_KEY]
      return next
    })
  }

  const applyMediaServerToForm = (item: WizardMediaServerSummary) => {
    setMsMode('edit')
    setMsName(item.name || '')
    setMsType(item.type || 'emby')
    setMsHost(item.host || '')
    setMsApiKey('')
    clearFieldError('msHost')
    setMsProbes(prev => {
      const next = { ...prev }
      delete next[FORM_PROBE_KEY]
      return next
    })
  }

  const testDownloader = async (override?: WizardDownloaderSummary) => {
    const probeKey = override ? override.name : FORM_PROBE_KEY
    if (!override && !dlHost.trim()) {
      setFieldErrors(prev => ({ ...prev, dlHost: '请先填写下载器访问地址再测试连通性' }))
      focusFieldById('wizard-dl-host')
      return
    }
    const target = override
      ? {
          kind: 'downloader',
          name: override.name,
          type: override.type,
          host: override.host,
          username: override.username || '',
        }
      : {
          kind: 'downloader',
          name: dlName.trim(),
          type: dlType,
          host: dlHost.trim(),
          username: dlUsername.trim(),
          password: dlPassword,
          apikey: dlApiKey.trim(),
        }
    setDlProbes(prev => ({ ...prev, [probeKey]: { busy: true } }))
    try {
      const res = await api.post<{ success?: boolean; message?: string; data?: { latency_ms?: number } }>(
        'system/setup-wizard/test',
        target,
      )
      if (res?.success) {
        const ms = res.data?.latency_ms
        const msg = ms !== undefined ? `${res.message || '连接正常'} (${ms}ms)` : res.message || '连接正常'
        setDlProbes(prev => ({ ...prev, [probeKey]: { busy: false, ok: true, message: msg } }))
      } else {
        setDlProbes(prev => ({ ...prev, [probeKey]: { busy: false, ok: false, message: res?.message || '连接失败' } }))
      }
    } catch (err) {
      setDlProbes(prev => ({
        ...prev,
        [probeKey]: {
          busy: false,
          ok: false,
          message: err instanceof Error ? err.message : '连接测试异常',
        },
      }))
    }
  }

  const testMediaServer = async (override?: WizardMediaServerSummary) => {
    const probeKey = override ? override.name : FORM_PROBE_KEY
    if (!override && !msHost.trim()) {
      setFieldErrors(prev => ({ ...prev, msHost: '请先填写媒体服务器地址再测试连通性' }))
      focusFieldById('wizard-ms-host')
      return
    }
    const target = override
      ? {
          kind: 'mediaserver',
          name: override.name,
          type: override.type,
          host: override.host,
          username: override.username || '',
        }
      : {
          kind: 'mediaserver',
          name: msName.trim(),
          type: msType,
          host: msHost.trim(),
          apikey: msApiKey.trim(),
        }
    setMsProbes(prev => ({ ...prev, [probeKey]: { busy: true } }))
    try {
      const res = await api.post<{ success?: boolean; message?: string; data?: { latency_ms?: number } }>(
        'system/setup-wizard/test',
        target,
      )
      if (res?.success) {
        const ms = res.data?.latency_ms
        const msg = ms !== undefined ? `${res.message || '连接正常'} (${ms}ms)` : res.message || '连接正常'
        setMsProbes(prev => ({ ...prev, [probeKey]: { busy: false, ok: true, message: msg } }))
      } else {
        setMsProbes(prev => ({ ...prev, [probeKey]: { busy: false, ok: false, message: res?.message || '连接失败' } }))
      }
    } catch (err) {
      setMsProbes(prev => ({
        ...prev,
        [probeKey]: {
          busy: false,
          ok: false,
          message: err instanceof Error ? err.message : '连接测试异常',
        },
      }))
    }
  }

  const skipSetup = async () => {
    setSkipping(true)
    setSubmitError('')
    try {
      const res = await api.post<{ success?: boolean; message?: string }>('system/setup-wizard', { skip: true })
      if (res && typeof res === 'object' && res.success === false) {
        const msg = res.message?.trim() || '跳过初始化失败，请稍后重试'
        setSubmitError(msg)
        toast.error(msg)
        return
      }
      clearDraft()
      setSkipConfirmOpen(false)
      setCompletedExit(true)
      toast.success('已跳过初始化，欢迎进入 MoviePilot Neo')
      navigate('/', { replace: true })
    } catch (err) {
      const msg = err instanceof Error && err.message ? err.message : '跳过初始化失败，请检查网络或后端服务'
      setSubmitError(msg)
      toast.error(msg)
    } finally {
      setSkipping(false)
    }
  }

  const finishSetup = async () => {
    setSubmitError('')
    // 依次校验前序全部步骤；若发现前序步骤有错，自动跳转至出错步骤并聚焦字段
    for (const s of [1, 2, 3]) {
      const check = validateStep(s)
      if (Object.keys(check.errors).length > 0) {
        setFieldErrors(check.errors)
        if (check.summaryMessage) {
          setSubmitError(check.summaryMessage)
          toast.error(check.summaryMessage)
        }
        focusFieldById(check.firstFieldId, s)
        return
      }
    }

    setSaving(true)
    try {
      const portNum = Number.parseInt(neoWarpPort.trim(), 10)
      const payload: Record<string, unknown> = {
        skip: false,
        filter_preset: filterPreset,
        neowarp: {
          enabled: neoWarpEnabled,
          port: Number.isFinite(portNum) && portNum > 0 ? portNum : 8097,
        },
      }

      if (proxyHost.trim() !== initialProxyHost.trim()) {
        payload.proxy_host = proxyHost.trim()
      }
      if (tmdbApiKey.trim()) {
        payload.tmdb_api_key = tmdbApiKey.trim()
      }

      if (dlMode === 'edit' && dlHost.trim()) {
        payload.downloader = {
          name: dlName.trim(),
          type: dlType,
          host: dlHost.trim(),
          username: dlUsername.trim(),
          password: dlPassword,
          apikey: dlApiKey.trim(),
        }
      } else {
        payload.downloader = { skip: true }
      }

      if (dirMode === 'edit' && dirDownloadPath.trim() && dirLibraryPath.trim()) {
        payload.directory = {
          storage: dirStorage,
          download_path: dirDownloadPath.trim(),
          library_storage: dirLibraryStorage,
          library_path: dirLibraryPath.trim(),
          transfer_type: dirTransferType,
        }
      } else {
        payload.directory = { skip: true }
      }

      if (msMode === 'edit' && msHost.trim()) {
        payload.media_server = {
          name: msName.trim(),
          type: msType,
          host: msHost.trim(),
          apikey: msApiKey.trim(),
        }
      } else {
        payload.media_server = { skip: true }
      }

      const res = await api.post<{ success?: boolean; message?: string }>('system/setup-wizard', payload)
      if (res && typeof res === 'object' && res.success === false) {
        const msg = res.message?.trim() || '保存初始化配置失败，请检查后端服务状态后重试'
        setSubmitError(msg)
        toast.error(msg)
        return
      }
      clearDraft()
      setCompletedExit(true)
      toast.success('初始化配置已保存并生效')
      navigate('/', { replace: true })
    } catch (err) {
      const msg = err instanceof Error && err.message ? err.message : '保存初始化配置失败，请检查网络或后端服务后重试'
      setSubmitError(msg)
      toast.error(msg)
    } finally {
      setSaving(false)
    }
  }

  const handleStepFormSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    if (step < 4) {
      handleGoStep(step + 1)
    } else {
      void finishSetup()
    }
  }

  const presetOptions =
    meta.existingProfiles.length > 0
      ? [{ value: 'keep_existing', label: `保留现有规则组（已配置 ${meta.existingProfiles.length} 组，推荐）` }, ...FILTER_PRESET_OPTIONS]
      : FILTER_PRESET_OPTIONS

  const formDlProbe = dlProbes[FORM_PROBE_KEY]
  const formMsProbe = msProbes[FORM_PROBE_KEY]
  const isDark = theme === 'dark'

  const summaryItems = [
    {
      label: '网络代理',
      value:
        proxyHost.trim() !== initialProxyHost.trim()
          ? proxyHost.trim()
            ? '将更新代理'
            : '将清空代理'
          : '保持现状',
      targetStep: 1,
    },
    {
      label: 'TMDB Key',
      value: tmdbApiKey.trim() ? '将写入新密钥' : meta.tmdbConfigured ? '保留现有密钥' : '使用内置默认',
      targetStep: 1,
    },
    {
      label: '下载器',
      value:
        dlMode === 'edit' && dlHost.trim()
          ? `合并 ${dlName.trim() || dlType}`
          : dlMode === 'skip'
            ? '已跳过'
            : '保留现状',
      targetStep: 2,
    },
    {
      label: '整理目录',
      value:
        dirMode === 'edit' && dirDownloadPath.trim() && dirLibraryPath.trim()
          ? `${formatStorageLabel(dirStorage)} → ${formatStorageLabel(dirLibraryStorage)}`
          : dirMode === 'skip'
            ? '已跳过'
            : '保留现状',
      targetStep: 2,
    },
    {
      label: '媒体服务器',
      value:
        msMode === 'edit' && msHost.trim()
          ? `合并 ${msName.trim() || msType}`
          : msMode === 'skip'
            ? '已跳过'
            : '保留现状',
      targetStep: 3,
    },
    {
      label: '播放加速',
      value: neoWarpEnabled ? `开启 (:${neoWarpPort.trim() || '8097'})` : '关闭',
      targetStep: 3,
    },
  ]

  return (
    <div className="min-h-dvh bg-[var(--bg-canvas)] text-[var(--fg-primary)] pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px)+2rem)] pb-[calc(var(--safe-bottom)+2rem)] pl-[calc(var(--safe-left)+1rem)] pr-[calc(var(--safe-right)+1rem)] sm:py-10">
      <main className="max-w-2xl mx-auto space-y-5">
        {/* 顶栏 */}
        <div className="flex items-center justify-between gap-3 flex-wrap">
          <div className="flex items-center gap-2.5">
            <span className="h-9 w-9 rounded-[10px] bg-[var(--accent-soft)] border border-[var(--accent-primary)]/25 inline-flex items-center justify-center shrink-0">
              <NeoLogoMark className="h-6 w-6" />
            </span>
            <div>
              <div className="flex items-center gap-2 flex-wrap">
                <PageTitle visible>初始化设置</PageTitle>
                {(meta.completed || meta.autoDetected) && (
                  <Badge tone="ok">
                    {meta.autoDetected ? '已识别存量配置' : '已完成初始化'}
                  </Badge>
                )}
              </div>
              <p className="text-xs text-[var(--fg-muted)]">仅填写需要变更的项目，已配置项将无损保留</p>
            </div>
          </div>

          <div className="flex items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              loading={skipping}
              disabled={saving}
              onClick={() => setSkipConfirmOpen(true)}
            >
              <SkipForward className="h-3.5 w-3.5" />
              跳过引导，直接进入
            </Button>
            <Badge tone="accent" className="tabular-nums">
              {step} / 4
            </Badge>
            <button
              type="button"
              onClick={toggleTheme}
              aria-label={isDark ? '切换亮色模式' : '切换暗色模式'}
              title={isDark ? '切换亮色模式' : '切换暗色模式'}
              className="mp-touch-target h-8 w-8 rounded-lg flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
            >
              {isDark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
          </div>
        </div>

        {/* 步骤指示条（真实状态 + 显式步号 + aria-current） */}
        <nav aria-label="初始化步骤" className="grid grid-cols-2 sm:grid-cols-4 gap-2">
          {STEPS.map(s => {
            const Icon = s.icon
            const active = step === s.id
            const status = loading ? 'idle' : stepStatuses[s.id]
            return (
              <button
                key={s.id}
                type="button"
                aria-current={active ? 'step' : undefined}
                disabled={loading}
                onClick={() => handleGoStep(s.id)}
                className={cn(
                  'rounded-[10px] border px-3 py-2.5 text-left transition-colors cursor-pointer disabled:opacity-60 disabled:cursor-not-allowed',
                  active
                    ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]/50 text-[var(--fg-primary)]'
                    : status === 'error'
                      ? 'bg-[var(--status-err-soft)] border-[var(--status-err)]/40 text-[var(--fg-primary)]'
                      : 'bg-[var(--surface-recessed)] border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                <div className="flex items-center justify-between gap-1">
                  <span className="inline-flex items-center gap-1.5">
                    <span className="inline-flex h-4 min-w-4 px-1 items-center justify-center rounded text-[11px] font-mono font-semibold bg-[var(--tile-bg)] text-[var(--fg-secondary)] tabular-nums">
                      {s.id}
                    </span>
                    <Icon className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  </span>
                  {status === 'ok' && <Check aria-label="已就绪" className="h-3.5 w-3.5 text-[var(--status-ok)]" />}
                  {status === 'error' && (
                    <AlertCircle aria-label="有待修正项" className="h-3.5 w-3.5 text-[var(--status-err)]" />
                  )}
                  {status === 'skipped' && (
                    <span className="text-[11px] text-[var(--fg-muted)]">已跳过</span>
                  )}
                </div>
                <div className="mt-1.5 text-xs font-medium truncate">{s.title}</div>
              </button>
            )
          })}
        </nav>

        <Surface padding="lg" className="space-y-5">
          {loadError && !loading && (
            <InlineNote tone="warn" className="items-center">
              <div className="flex items-center justify-between gap-3 flex-wrap">
                <span>读取系统存量配置失败：{loadError}</span>
                <Button size="xs" variant="secondary" onClick={() => void loadWizardState()}>
                  <RefreshCw className="h-3 w-3" />
                  重试
                </Button>
              </div>
            </InlineNote>
          )}

          {loading ? (
            <div className="space-y-4" aria-busy="true" aria-label="正在加载初始化配置">
              <div className="flex items-center justify-between">
                <Skeleton className="h-5 w-32" />
                <Skeleton className="h-4 w-24" />
              </div>
              <div className="space-y-2">
                <Skeleton className="h-4 w-36" />
                <Skeleton className="h-9 w-full" />
              </div>
              <div className="space-y-2">
                <Skeleton className="h-4 w-40" />
                <Skeleton className="h-9 w-full" />
              </div>
              <Skeleton className="h-14 w-full" />
            </div>
          ) : (
            <form onSubmit={handleStepFormSubmit} noValidate className="space-y-5">
              {/* Step 1: 基础与网络 */}
              {step === 1 && (
                <div className="space-y-4">
                  <div className="flex items-center justify-between gap-2">
                    <h2 className="text-[14px] font-semibold">基础与网络</h2>
                  </div>

                  <div className="space-y-1.5">
                    <Label htmlFor="wizard-proxy">HTTP / SOCKS 代理地址</Label>
                    <Input
                      id="wizard-proxy"
                      type="text"
                      autoComplete="off"
                      spellCheck={false}
                      aria-invalid={Boolean(fieldErrors.proxyHost) || undefined}
                      value={proxyHost}
                      onChange={e => {
                        setSubmitError('')
                        clearFieldError('proxyHost')
                        setProxyHost(e.target.value)
                      }}
                      placeholder="http://127.0.0.1:7890（可选，用于 TMDB / 站点加速）"
                      className={cn(
                        'font-mono text-xs',
                        fieldErrors.proxyHost && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                      )}
                    />
                    <FieldError message={fieldErrors.proxyHost} />
                  </div>

                  <div className="space-y-1.5">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <Label htmlFor="wizard-tmdb-key" className="mb-0">
                        TMDB API Key（可选）
                      </Label>
                      {meta.tmdbConfigured && (
                        <Badge tone="ok">
                          已配置 <span className="ml-1 font-mono mp-privacy">{meta.tmdbMasked}</span>
                        </Badge>
                      )}
                    </div>
                    <PrivacyInput
                      id="wizard-tmdb-key"
                      autoComplete="off"
                      value={tmdbApiKey}
                      onChange={v => {
                        setSubmitError('')
                        setTmdbApiKey(v)
                      }}
                      placeholder={
                        meta.tmdbConfigured
                          ? '已配置密钥，留空保持不变；输入新密钥可覆盖'
                          : '留空将使用内置默认 Key，支持 v3 API Key'
                      }
                    />
                  </div>

                  <Well padding="sm" className="flex items-center justify-between gap-3">
                    <div className="flex items-center gap-2.5 min-w-0">
                      <Globe className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
                      <div className="min-w-0">
                        <div className="text-xs font-medium text-[var(--fg-primary)]">索引站点状态</div>
                        <div className="text-xs text-[var(--fg-muted)] truncate">
                          {meta.siteCount > 0
                            ? `已接入 ${meta.siteCount} 个站点（${meta.activeSiteCount} 个启用中）`
                            : '暂未接入站点，完成向导后可在「站点」页添加或 CookieCloud 同步'}
                        </div>
                      </div>
                    </div>
                    <Badge tone={meta.siteCount > 0 ? 'ok' : 'neutral'} className="shrink-0">
                      {meta.siteCount > 0 ? `${meta.activeSiteCount}/${meta.siteCount} 就绪` : '待添加'}
                    </Badge>
                  </Well>
                </div>
              )}

              {/* Step 2: 下载器与目录 */}
              {step === 2 && (
                <div className="space-y-5">
                  {/* 下载器区块 */}
                  <div className="space-y-3">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-2 flex-wrap">
                        <h2 className="text-[14px] font-semibold">下载器</h2>
                        {meta.existingDownloaders.length > 0 && (
                          <Badge tone="ok">
                            已配置 {meta.existingDownloaders.length} 个，可保留跳过
                          </Badge>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5">
                        {meta.existingDownloaders.length > 0 && (
                          <Button
                            variant={dlMode === 'keep' ? 'tonal' : 'ghost'}
                            size="xs"
                            onClick={() => {
                              setDlMode('keep')
                              clearFieldError('dlHost')
                            }}
                          >
                            保留现有
                          </Button>
                        )}
                        <Button
                          variant={dlMode === 'edit' ? 'tonal' : 'ghost'}
                          size="xs"
                          onClick={() => {
                            setDlMode('edit')
                          }}
                        >
                          {meta.existingDownloaders.length > 0 ? '新增实例' : '配置下载器'}
                        </Button>
                        <Button
                          variant={dlMode === 'skip' ? 'tonal' : 'ghost'}
                          size="xs"
                          onClick={() => {
                            setDlMode('skip')
                            clearFieldError('dlHost')
                          }}
                        >
                          跳过
                        </Button>
                      </div>
                    </div>

                    {dlMode === 'keep' && meta.existingDownloaders.length > 0 && (
                      <div className="space-y-2">
                        {meta.existingDownloaders.map(item => {
                          const probe = dlProbes[item.name]
                          return (
                            <Well key={item.name} padding="sm" className="space-y-2">
                              <div className="flex items-center justify-between gap-3 flex-wrap">
                                <div className="min-w-0">
                                  <div className="flex items-center gap-2 flex-wrap">
                                    <span className="text-xs font-medium text-[var(--fg-primary)] truncate">
                                      {item.name}
                                    </span>
                                    <Badge tone="neutral" className="uppercase">
                                      {item.type || 'qbittorrent'}
                                    </Badge>
                                    {item.default && <Badge tone="accent">默认</Badge>}
                                  </div>
                                  <div className="text-xs font-mono text-[var(--fg-muted)] truncate">
                                    {item.host || '未填地址'}
                                  </div>
                                </div>
                                <div className="flex items-center gap-1.5 shrink-0">
                                  <Button
                                    variant="outline"
                                    size="xs"
                                    loading={Boolean(probe?.busy)}
                                    onClick={() => void testDownloader(item)}
                                  >
                                    <Activity className="h-3 w-3" /> 测试连通性
                                  </Button>
                                  <Button variant="ghost" size="xs" onClick={() => applyDownloaderToForm(item)}>
                                    编辑
                                  </Button>
                                </div>
                              </div>
                              {probe?.message && (
                                <InlineNote tone={probe.ok ? 'ok' : 'err'}>{probe.message}</InlineNote>
                              )}
                            </Well>
                          )
                        })}
                      </div>
                    )}

                    {dlMode === 'skip' && (
                      <Well padding="sm" className="text-xs text-[var(--fg-muted)]">
                        已跳过下载器配置，后续可在「设定 → 系统 → 下载器」随时添加。
                      </Well>
                    )}

                    {dlMode === 'edit' && (
                      <div className="space-y-3">
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <div>
                            <Label htmlFor={`${uid}-dl-type`}>下载器类型</Label>
                            <Select
                              id={`${uid}-dl-type`}
                              value={dlType}
                              onValueChange={v => {
                                setDlType(v)
                                setDlProbes(prev => {
                                  const next = { ...prev }
                                  delete next[FORM_PROBE_KEY]
                                  return next
                                })
                              }}
                              options={[
                                { value: 'qbittorrent', label: 'qBittorrent' },
                                { value: 'transmission', label: 'Transmission' },
                                { value: 'rtorrent', label: 'rTorrent' },
                              ]}
                            />
                          </div>
                          <div>
                            <Label htmlFor="wizard-dl-name">实例名称（可选）</Label>
                            <Input
                              id="wizard-dl-name"
                              autoComplete="off"
                              value={dlName}
                              onChange={e => setDlName(e.target.value)}
                              placeholder={
                                dlType === 'transmission'
                                  ? 'Transmission'
                                  : dlType === 'rtorrent'
                                    ? 'rTorrent'
                                    : 'qBittorrent'
                              }
                            />
                          </div>
                        </div>

                        <div>
                          <Label htmlFor="wizard-dl-host">访问地址</Label>
                          <Input
                            id="wizard-dl-host"
                            type="text"
                            autoComplete="off"
                            spellCheck={false}
                            aria-invalid={Boolean(fieldErrors.dlHost) || undefined}
                            value={dlHost}
                            onChange={e => {
                              setDlHost(e.target.value)
                              clearFieldError('dlHost')
                              setDlProbes(prev => {
                                const next = { ...prev }
                                delete next[FORM_PROBE_KEY]
                                return next
                              })
                            }}
                            placeholder="http://192.168.1.10:8080"
                            className={cn(
                              'font-mono text-xs',
                              fieldErrors.dlHost && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                            )}
                          />
                          <FieldError message={fieldErrors.dlHost} />
                        </div>

                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <div>
                            <Label htmlFor="wizard-dl-user">用户名</Label>
                            <Input
                              id="wizard-dl-user"
                              type="text"
                              autoComplete="off"
                              spellCheck={false}
                              value={dlUsername}
                              onChange={e => setDlUsername(e.target.value)}
                              placeholder="admin（可选）"
                              className="font-mono text-xs"
                            />
                          </div>
                          <div>
                            <Label htmlFor="wizard-dl-pass">密码</Label>
                            <PrivacyInput
                              id="wizard-dl-pass"
                              autoComplete="new-password"
                              value={dlPassword}
                              onChange={setDlPassword}
                              placeholder={
                                dlName && meta.existingDownloaders.some(d => d.name === dlName)
                                  ? '留空保持原密码不变'
                                  : '登录密码'
                              }
                            />
                          </div>
                        </div>

                        {dlType === 'qbittorrent' && (
                          <div>
                            <Label htmlFor="wizard-dl-apikey">qBittorrent 5.x API Key（可选，填写后优先于账密）</Label>
                            <PrivacyInput
                              id="wizard-dl-apikey"
                              autoComplete="off"
                              value={dlApiKey}
                              onChange={setDlApiKey}
                              placeholder="留空则使用上方用户名与密码"
                            />
                          </div>
                        )}

                        <div className="flex items-center justify-between gap-2 flex-wrap">
                          <Button
                            variant="outline"
                            size="sm"
                            loading={Boolean(formDlProbe?.busy)}
                            onClick={() => void testDownloader()}
                          >
                            <Activity className="h-3.5 w-3.5" /> 测试连通性
                          </Button>
                        </div>

                        {formDlProbe?.message && (
                          <InlineNote tone={formDlProbe.ok ? 'ok' : 'err'}>{formDlProbe.message}</InlineNote>
                        )}
                      </div>
                    )}
                  </div>

                  {/* 整理目录区块 */}
                  <div className="pt-4 border-t border-[var(--border-hairline)] space-y-3">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-2 flex-wrap">
                        <FolderTree className="h-4 w-4 text-[var(--fg-muted)]" />
                        <h2 className="text-[14px] font-semibold">整理目录</h2>
                        {meta.existingDirectories.length > 0 && (
                          <Badge tone="ok">已配置 {meta.existingDirectories.length} 个目录</Badge>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5">
                        {meta.existingDirectories.length > 0 && (
                          <Button
                            variant={dirMode === 'keep' ? 'tonal' : 'ghost'}
                            size="xs"
                            onClick={() => {
                              setDirMode('keep')
                              clearFieldError('dirDownloadPath')
                              clearFieldError('dirLibraryPath')
                            }}
                          >
                            保留现有
                          </Button>
                        )}
                        <Button variant={dirMode === 'edit' ? 'tonal' : 'ghost'} size="xs" onClick={() => setDirMode('edit')}>
                          {meta.existingDirectories.length > 0 ? '新增目录' : '快速配置'}
                        </Button>
                        <Button
                          variant={dirMode === 'skip' ? 'tonal' : 'ghost'}
                          size="xs"
                          onClick={() => {
                            setDirMode('skip')
                            clearFieldError('dirDownloadPath')
                            clearFieldError('dirLibraryPath')
                          }}
                        >
                          跳过
                        </Button>
                      </div>
                    </div>

                    {dirMode === 'keep' && meta.existingDirectories.length > 0 && (
                      <div className="space-y-1.5">
                        {meta.existingDirectories.slice(0, 3).map((d, idx) => (
                          <Well key={`${d.name}-${idx}`} padding="xs" className="flex items-center justify-between gap-2 text-xs">
                            <span className="font-medium text-[var(--fg-primary)] truncate">
                              {d.name || `目录 ${idx + 1}`}
                            </span>
                            <span className="font-mono text-xs text-[var(--fg-muted)] truncate">
                              {d.download_path || '-'} → {d.library_path || '-'}
                            </span>
                          </Well>
                        ))}
                        {meta.existingDirectories.length > 3 && (
                          <p className="text-xs text-[var(--fg-muted)] pl-1">
                            等共 {meta.existingDirectories.length} 个目录
                          </p>
                        )}
                      </div>
                    )}

                    {dirMode === 'skip' && (
                      <Well padding="sm" className="text-xs text-[var(--fg-muted)]">
                        已跳过整理目录配置，后续可在「设定 → 目录」中随时添加。
                      </Well>
                    )}

                    {dirMode === 'edit' && (
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <div>
                          <Label htmlFor={`${uid}-dir-storage`}>源存储类型</Label>
                          <Select
                            id={`${uid}-dir-storage`}
                            value={dirStorage}
                            onValueChange={setDirStorage}
                            options={[
                              { value: 'local', label: '本地存储' },
                              { value: 'u115', label: '115 网盘' },
                            ]}
                          />
                        </div>
                        <div>
                          <Label htmlFor="wizard-dir-src">下载源目录（可选）</Label>
                          <Input
                            id="wizard-dir-src"
                            type="text"
                            autoComplete="off"
                            spellCheck={false}
                            aria-invalid={Boolean(fieldErrors.dirDownloadPath) || undefined}
                            value={dirDownloadPath}
                            onChange={e => {
                              setDirDownloadPath(e.target.value)
                              clearFieldError('dirDownloadPath')
                              clearFieldError('dirLibraryPath')
                            }}
                            placeholder="/downloads"
                            className={cn(
                              'font-mono text-xs',
                              fieldErrors.dirDownloadPath && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                            )}
                          />
                          <FieldError message={fieldErrors.dirDownloadPath} />
                        </div>
                        <div>
                          <Label htmlFor={`${uid}-dir-library-storage`}>目标媒体库存储</Label>
                          <Select
                            id={`${uid}-dir-library-storage`}
                            value={dirLibraryStorage}
                            onValueChange={setDirLibraryStorage}
                            options={[
                              { value: 'local', label: '本地存储' },
                              { value: 'u115', label: '115 网盘' },
                            ]}
                          />
                        </div>
                        <div>
                          <Label htmlFor="wizard-dir-dest">目标媒体库目录（可选）</Label>
                          <Input
                            id="wizard-dir-dest"
                            type="text"
                            autoComplete="off"
                            spellCheck={false}
                            aria-invalid={Boolean(fieldErrors.dirLibraryPath) || undefined}
                            value={dirLibraryPath}
                            onChange={e => {
                              setDirLibraryPath(e.target.value)
                              clearFieldError('dirDownloadPath')
                              clearFieldError('dirLibraryPath')
                            }}
                            placeholder="/media"
                            className={cn(
                              'font-mono text-xs',
                              fieldErrors.dirLibraryPath && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                            )}
                          />
                          <FieldError message={fieldErrors.dirLibraryPath} />
                        </div>
                        <div className="sm:col-span-2">
                          <Label htmlFor={`${uid}-dir-transfer-type`}>整理方式</Label>
                          <Select
                            id={`${uid}-dir-transfer-type`}
                            value={dirTransferType}
                            onValueChange={setDirTransferType}
                            options={[
                              { value: 'link', label: '硬链接（本地保种推荐）' },
                              { value: 'move', label: '移动' },
                              { value: 'copy', label: '复制' },
                            ]}
                          />
                        </div>
                      </div>
                    )}
                  </div>
                </div>
              )}

              {/* Step 3: 媒体服与 302 反代 */}
              {step === 3 && (
                <div className="space-y-5">
                  <div className="space-y-3">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-2 flex-wrap">
                        <Server className="h-4 w-4 text-[var(--fg-muted)]" />
                        <h2 className="text-[14px] font-semibold">媒体服务器</h2>
                        {meta.existingMediaServers.length > 0 && (
                          <Badge tone="ok">
                            已配置 {meta.existingMediaServers.length} 个，可保留跳过
                          </Badge>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5">
                        {meta.existingMediaServers.length > 0 && (
                          <Button
                            variant={msMode === 'keep' ? 'tonal' : 'ghost'}
                            size="xs"
                            onClick={() => {
                              setMsMode('keep')
                              clearFieldError('msHost')
                            }}
                          >
                            保留现有
                          </Button>
                        )}
                        <Button
                          variant={msMode === 'edit' ? 'tonal' : 'ghost'}
                          size="xs"
                          onClick={() => {
                            setMsMode('edit')
                          }}
                        >
                          {meta.existingMediaServers.length > 0 ? '新增实例' : '配置媒体服'}
                        </Button>
                        <Button
                          variant={msMode === 'skip' ? 'tonal' : 'ghost'}
                          size="xs"
                          onClick={() => {
                            setMsMode('skip')
                            clearFieldError('msHost')
                          }}
                        >
                          跳过
                        </Button>
                      </div>
                    </div>

                    {msMode === 'keep' && meta.existingMediaServers.length > 0 && (
                      <div className="space-y-2">
                        {meta.existingMediaServers.map(item => {
                          const probe = msProbes[item.name]
                          return (
                            <Well key={item.name} padding="sm" className="space-y-2">
                              <div className="flex items-center justify-between gap-3 flex-wrap">
                                <div className="min-w-0">
                                  <div className="flex items-center gap-2 flex-wrap">
                                    <span className="text-xs font-medium text-[var(--fg-primary)] truncate">
                                      {item.name}
                                    </span>
                                    <Badge tone="neutral" className="uppercase">
                                      {item.type || 'emby'}
                                    </Badge>
                                  </div>
                                  <div className="text-xs font-mono text-[var(--fg-muted)] truncate">
                                    {item.host || '未填地址'}
                                  </div>
                                </div>
                                <div className="flex items-center gap-1.5 shrink-0">
                                  <Button
                                    variant="outline"
                                    size="xs"
                                    loading={Boolean(probe?.busy)}
                                    onClick={() => void testMediaServer(item)}
                                  >
                                    <Activity className="h-3 w-3" /> 测试连通性
                                  </Button>
                                  <Button variant="ghost" size="xs" onClick={() => applyMediaServerToForm(item)}>
                                    编辑
                                  </Button>
                                </div>
                              </div>
                              {probe?.message && (
                                <InlineNote tone={probe.ok ? 'ok' : 'err'}>{probe.message}</InlineNote>
                              )}
                            </Well>
                          )
                        })}
                      </div>
                    )}

                    {msMode === 'skip' && (
                      <Well padding="sm" className="text-xs text-[var(--fg-muted)]">
                        已跳过媒体服务器配置，后续可在「设定 → 系统 → 媒体服务器」添加。
                      </Well>
                    )}

                    {msMode === 'edit' && (
                      <div className="space-y-3">
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <div>
                            <Label htmlFor={`${uid}-ms-type`}>服务器类型</Label>
                            <Select
                              id={`${uid}-ms-type`}
                              value={msType}
                              onValueChange={v => {
                                setMsType(v)
                                setMsProbes(prev => {
                                  const next = { ...prev }
                                  delete next[FORM_PROBE_KEY]
                                  return next
                                })
                              }}
                              options={[
                                { value: 'emby', label: 'Emby' },
                                { value: 'jellyfin', label: 'Jellyfin' },
                                { value: 'plex', label: 'Plex（只刷新新入库目录，不支持播放加速）' },
                              ]}
                            />
                          </div>
                          <div>
                            <Label htmlFor="wizard-ms-name">实例名称（可选）</Label>
                            <Input
                              id="wizard-ms-name"
                              autoComplete="off"
                              value={msName}
                              onChange={e => setMsName(e.target.value)}
                              placeholder={msType === 'jellyfin' ? 'Jellyfin' : msType === 'plex' ? 'Plex' : 'Emby'}
                            />
                          </div>
                        </div>

                        <div>
                          <Label htmlFor="wizard-ms-host">服务器地址</Label>
                          <Input
                            id="wizard-ms-host"
                            type="text"
                            autoComplete="off"
                            spellCheck={false}
                            aria-invalid={Boolean(fieldErrors.msHost) || undefined}
                            value={msHost}
                            onChange={e => {
                              setMsHost(e.target.value)
                              clearFieldError('msHost')
                              setMsProbes(prev => {
                                const next = { ...prev }
                                delete next[FORM_PROBE_KEY]
                                return next
                              })
                            }}
                            placeholder="http://192.168.1.10:8096"
                            className={cn(
                              'font-mono text-xs',
                              fieldErrors.msHost && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                            )}
                          />
                          <FieldError message={fieldErrors.msHost} />
                        </div>

                        <div>
                          <Label htmlFor="wizard-ms-key">{msType === 'plex' ? 'Plex Token' : 'API Key'}</Label>
                          <PrivacyInput
                            id="wizard-ms-key"
                            autoComplete="off"
                            value={msApiKey}
                            onChange={setMsApiKey}
                            placeholder={
                              msName && meta.existingMediaServers.some(m => m.name === msName)
                                ? '留空保持原密钥不变'
                                : '媒体服务器 API Key / Token'
                            }
                          />
                        </div>

                        <div>
                          <Button
                            variant="outline"
                            size="sm"
                            loading={Boolean(formMsProbe?.busy)}
                            onClick={() => void testMediaServer()}
                          >
                            <Activity className="h-3.5 w-3.5" /> 测试连通性
                          </Button>
                        </div>

                        {formMsProbe?.message && (
                          <InlineNote tone={formMsProbe.ok ? 'ok' : 'err'}>{formMsProbe.message}</InlineNote>
                        )}
                      </div>
                    )}
                  </div>

                  {/* 播放加速（Neo-Warp 302 直链反代）区块 */}
                  <div className="pt-4 border-t border-[var(--border-hairline)] space-y-3">
                    <h2 className="text-[14px] font-semibold">
                      播放加速 <span className="font-normal text-[var(--fg-muted)]">（Neo-Warp 302 直链反代）</span>
                    </h2>
                    <Well padding="sm" className="flex items-center justify-between gap-3">
                      <div>
                        <label htmlFor="wizard-neowarp-switch" className="text-xs font-medium text-[var(--fg-primary)]">
                          启用播放加速
                        </label>
                        <div className="text-xs text-[var(--fg-muted)] mt-0.5">
                          Emby / Jellyfin 播放网盘文件时直接走云端直链，起播更快。推荐：用 115 网盘时开启，纯本地媒体库可关闭。
                        </div>
                      </div>
                      <Switch
                        id="wizard-neowarp-switch"
                        checked={neoWarpEnabled}
                        onCheckedChange={checked => {
                          setNeoWarpEnabled(checked)
                          if (!checked) clearFieldError('neoWarpPort')
                        }}
                      />
                    </Well>

                    <Collapsible open={neoWarpEnabled}>
                      <div className="pt-1">
                        <Label htmlFor="wizard-neowarp-port">反代监听端口</Label>
                        <p className="mb-1.5 text-xs text-[var(--fg-muted)]">
                          播放器改连此端口即可加速，默认 8097，不与 Emby 自身端口相同即可。
                        </p>
                        <Input
                          id="wizard-neowarp-port"
                          inputMode="numeric"
                          disabled={!neoWarpEnabled}
                          aria-invalid={Boolean(fieldErrors.neoWarpPort) || undefined}
                          value={neoWarpPort}
                          onChange={e => {
                            setNeoWarpPort(e.target.value)
                            clearFieldError('neoWarpPort')
                          }}
                          placeholder="8097"
                          className={cn(
                            'font-mono w-40',
                            fieldErrors.neoWarpPort && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                          )}
                        />
                        <FieldError message={fieldErrors.neoWarpPort} />
                      </div>
                    </Collapsible>
                  </div>
                </div>
              )}

              {/* Step 4: 过滤预设与确认完成 */}
              {step === 4 && (
                <div className="space-y-4">
                  <h2 className="text-[14px] font-semibold">过滤预设与确认完成</h2>

                  <div className="space-y-1.5">
                    <Label htmlFor={`${uid}-filter-preset`}>默认资源筛选方案（过滤规则组）</Label>
                    <Select
                      id={`${uid}-filter-preset`}
                      value={filterPreset}
                      onValueChange={setFilterPreset}
                      options={presetOptions}
                    />
                    <p className="text-xs text-[var(--fg-muted)]">
                      决定自动下载时挑哪个版本（画质、字幕、体积）。推荐：已有规则组选「保留现有」，新装按主要片源选一个预设；只会新增，不覆盖已有规则。
                    </p>
                  </div>

                  <Well padding="sm" className="space-y-2">
                    <div className="flex items-center justify-between gap-2 text-xs">
                      <span className="inline-flex items-center gap-2 font-medium text-[var(--fg-primary)]">
                        <HardDrive className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                        <span>即将应用的变更摘要</span>
                      </span>
                      <span className="text-xs text-[var(--fg-muted)]">点击条目可跳回修改</span>
                    </div>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5">
                      {summaryItems.map(item => (
                        <button
                          key={item.label}
                          type="button"
                          onClick={() => setStep(item.targetStep)}
                          className="flex items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                        >
                          <span className="truncate">
                            • {item.label}：<span className="text-[var(--fg-primary)]">{item.value}</span>
                          </span>
                          <span className="shrink-0 text-[11px] text-[var(--accent-text)]">修改</span>
                        </button>
                      ))}
                    </div>
                  </Well>

                  <InlineNote tone="ok" icon={<CheckCircle2 className="h-4 w-4 shrink-0 mt-0.5" />}>
                    提交后配置将立即热生效，并在所有新设备同步完成初始化状态。
                  </InlineNote>
                </div>
              )}

              {submitError && (
                <InlineNote tone="err" role="alert">
                  {submitError}
                </InlineNote>
              )}

              {/* 底栏操作 */}
              <div className="pt-4 border-t border-[var(--border-hairline)] flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-2">
                  {step > 1 ? (
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={saving || skipping}
                      onClick={() => handleGoStep(Math.max(1, step - 1))}
                    >
                      <ArrowLeft className="h-3.5 w-3.5" /> 上一步
                    </Button>
                  ) : (
                    <span aria-hidden="true" />
                  )}
                </div>

                <div className="flex items-center gap-2">
                  {step < 4 ? (
                    <Button type="submit" variant="primary" size="sm">
                      下一步 <ArrowRight className="h-3.5 w-3.5" />
                    </Button>
                  ) : (
                    <Button type="submit" variant="primary" size="sm" loading={saving} disabled={skipping}>
                      完成并进入系统
                    </Button>
                  )}
                </div>
              </div>
            </form>
          )}
        </Surface>
      </main>

      {/* 跳过引导二次确认弹窗 */}
      <ConfirmDialog
        open={skipConfirmOpen}
        onOpenChange={setSkipConfirmOpen}
        title="跳过初始化引导？"
        description="当前已填写的配置内容不会被保存，之后可随时前往「设定 → 系统」补充或修改各项配置。"
        confirmText="确认跳过"
        cancelText="继续配置"
        tone="primary"
        loading={skipping}
        onConfirm={() => void skipSetup()}
      />

      {guardDialog}
    </div>
  )
}
