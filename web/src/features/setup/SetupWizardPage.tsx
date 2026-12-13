import { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  Activity,
  ArrowLeft,
  ArrowRight,
  Check,
  CheckCircle2,
  Copy,
  Download,
  FolderTree,
  Globe,
  HardDrive,
  Server,
  ShieldCheck,
  SkipForward,
  Sparkles,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  InlineNote,
  Input,
  Label,
  NeoLogoMark,
  Select,
  Surface,
  Switch,
  Well,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'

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

const STEPS = [
  { id: 1, title: '基础与网络', icon: ShieldCheck },
  { id: 2, title: '下载器与目录', icon: Download },
  { id: 3, title: '媒体服与反代', icon: Zap },
  { id: 4, title: '规则与完成', icon: Sparkles },
] as const

const FILTER_PRESET_OPTIONS = [
  { value: '4k_collect', label: '4K 影音收藏（REMUX / WEB-DL，有更好版本自动升级）' },
  { value: 'jp_kr_drama', label: '日韩剧追更（4K/1080p WEB-DL · 中字优先）' },
  { value: 'anime', label: '动漫番剧（BD 原盘自动升级 + 1080p 新番字幕组）' },
  { value: 'slim_1080p', label: '省流 1080P（屏蔽 4K · 限制单集体积）' },
  { value: 'skip', label: '暂不创建默认规则组' },
]

function PrivacyInput({
  value,
  onChange,
  placeholder,
  className,
  id,
}: {
  value: string
  onChange: (val: string) => void
  placeholder?: string
  className?: string
  id?: string
}) {
  return (
    <div className="relative">
      <Input
        id={id}
        type="text"
        value={value}
        onChange={e => onChange(e.target.value)}
        placeholder={placeholder}
        className={cn('font-mono text-xs mp-privacy', value && 'pr-8', className)}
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
          className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
        >
          <Copy className="h-3.5 w-3.5" />
        </button>
      )}
    </div>
  )
}

export default function SetupWizardPage() {
  const navigate = useNavigate()
  const [step, setStep] = useState(1)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [skipping, setSkipping] = useState(false)
  const [submitError, setSubmitError] = useState('')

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
  const [dlProbe, setDlProbe] = useState<ProbeState>({ busy: false })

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
  const [msProbe, setMsProbe] = useState<ProbeState>({ busy: false })

  const [neoWarpEnabled, setNeoWarpEnabled] = useState(false)
  const [neoWarpPort, setNeoWarpPort] = useState('8097')

  // Step 4 - Filter Preset
  const [filterPreset, setFilterPreset] = useState('4k_collect')

  useEffect(() => {
    let active = true
    api
      .get<{ success?: boolean; data?: SetupWizardPayloadResponse } | SetupWizardPayloadResponse>('system/setup-wizard')
      .then(raw => {
        if (!active || !raw || typeof raw !== 'object' || Array.isArray(raw)) return
        const payload = ('data' in raw && raw.data && typeof raw.data === 'object' ? raw.data : raw) as SetupWizardPayloadResponse
        // 已完成初始化或非首次未配置态时直接跳转回仪表板，确保装机向导仅在初次部署时出现
        const alreadySetup =
          payload.needs_setup === false ||
          (payload.completed === true && payload.needs_setup !== true)
        if (alreadySetup) {
          navigate('/', { replace: true })
          return
        }
        const summary = payload.summary
        if (!summary || typeof summary !== 'object') return

        const dls = Array.isArray(summary.downloaders) ? summary.downloaders : []
        const mss = Array.isArray(summary.media_servers) ? summary.media_servers : []
        const dirs = Array.isArray(summary.directories) ? summary.directories : []
        const profiles = Array.isArray(summary.filter_profiles) ? summary.filter_profiles : []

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

        const proxy = String(summary.proxy_host || '')
        setProxyHost(proxy)
        setInitialProxyHost(proxy)

        if (dls.length > 0) {
          setDlMode('keep')
        }
        if (dirs.length > 0) {
          setDirMode('keep')
        }
        if (mss.length > 0) {
          setMsMode('keep')
        }
        if (summary.neowarp) {
          setNeoWarpEnabled(Boolean(summary.neowarp.enabled))
          if (summary.neowarp.listen_port && Number(summary.neowarp.listen_port) > 0) {
            setNeoWarpPort(String(summary.neowarp.listen_port))
          }
        }
        if (profiles.length > 0) {
          setFilterPreset('keep_existing')
        }
      })
      .catch(() => {
        // 允许向导在探测失败时安静降级为空白交互态
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => {
      active = false
    }
  }, [navigate])

  const applyDownloaderToForm = (item: WizardDownloaderSummary) => {
    setDlMode('edit')
    setDlName(item.name || '')
    setDlType(item.type || 'qbittorrent')
    setDlHost(item.host || '')
    setDlUsername(item.username || '')
    setDlPassword('')
    setDlApiKey('')
    setDlProbe({ busy: false })
  }

  const applyMediaServerToForm = (item: WizardMediaServerSummary) => {
    setMsMode('edit')
    setMsName(item.name || '')
    setMsType(item.type || 'emby')
    setMsHost(item.host || '')
    setMsApiKey('')
    setMsProbe({ busy: false })
  }

  const testDownloader = async (override?: WizardDownloaderSummary) => {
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
    setDlProbe({ busy: true })
    try {
      const res = await api.post<{ success?: boolean; message?: string; data?: { latency_ms?: number } }>(
        'system/setup-wizard/test',
        target,
      )
      if (res?.success) {
        const ms = res.data?.latency_ms
        const msg = ms !== undefined ? `${res.message || '连接正常'} (${ms}ms)` : res.message || '连接正常'
        setDlProbe({ busy: false, ok: true, message: msg })
      } else {
        setDlProbe({ busy: false, ok: false, message: res?.message || '连接失败' })
      }
    } catch (err) {
      setDlProbe({
        busy: false,
        ok: false,
        message: err instanceof Error ? err.message : '连接测试异常',
      })
    }
  }

  const testMediaServer = async (override?: WizardMediaServerSummary) => {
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
    setMsProbe({ busy: true })
    try {
      const res = await api.post<{ success?: boolean; message?: string; data?: { latency_ms?: number } }>(
        'system/setup-wizard/test',
        target,
      )
      if (res?.success) {
        const ms = res.data?.latency_ms
        const msg = ms !== undefined ? `${res.message || '连接正常'} (${ms}ms)` : res.message || '连接正常'
        setMsProbe({ busy: false, ok: true, message: msg })
      } else {
        setMsProbe({ busy: false, ok: false, message: res?.message || '连接失败' })
      }
    } catch (err) {
      setMsProbe({
        busy: false,
        ok: false,
        message: err instanceof Error ? err.message : '连接测试异常',
      })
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
    setSaving(true)
    setSubmitError('')
    try {
      const portNum = Number.parseInt(neoWarpPort.trim(), 10)
      if (neoWarpEnabled && (!Number.isFinite(portNum) || portNum < 1 || portNum > 65535)) {
        const msg = 'Neo-Warp 反代端口必须在 1-65535 之间'
        setSubmitError(msg)
        toast.error(msg)
        setSaving(false)
        return
      }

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

      if (dirMode === 'edit' && (dirDownloadPath.trim() || dirLibraryPath.trim())) {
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

  const presetOptions =
    meta.existingProfiles.length > 0
      ? [{ value: 'keep_existing', label: `保留现有规则组（已配置 ${meta.existingProfiles.length} 组，推荐）` }, ...FILTER_PRESET_OPTIONS]
      : FILTER_PRESET_OPTIONS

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
              <div className="flex items-center gap-2">
                <h1 className="text-[18px] font-semibold tracking-[-0.015em]">初始化设置</h1>
                {(meta.completed || meta.autoDetected) && (
                  <Badge tone="ok" className="text-[11px]">
                    {meta.autoDetected ? '已识别存量配置' : '已完成初始化'}
                  </Badge>
                )}
              </div>
              <p className="text-[11.5px] text-[var(--fg-muted)]">仅填写需要变更的项目，已配置项将无损保留</p>
            </div>
          </div>

          <div className="flex items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              loading={skipping}
              disabled={saving}
              onClick={() => void skipSetup()}
            >
              <SkipForward className="h-3.5 w-3.5" />
              跳过引导，直接进入
            </Button>
            <Badge tone="accent" className="font-mono">
              {step} / 4
            </Badge>
          </div>
        </div>

        {/* 步骤指示条 */}
        <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
          {STEPS.map(s => {
            const Icon = s.icon
            const active = step === s.id
            const done = step > s.id
            return (
              <button
                key={s.id}
                type="button"
                onClick={() => setStep(s.id)}
                className={cn(
                  'rounded-[10px] border px-3 py-2.5 text-left transition-colors cursor-pointer',
                  active
                    ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]/50 text-[var(--fg-primary)]'
                    : done
                      ? 'bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_4%,transparent))] border-transparent text-[var(--fg-primary)]'
                      : 'bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_3%,transparent))] border-transparent text-[var(--fg-muted)] hover:text-[var(--fg-secondary)]',
                )}
              >
                <div className="flex items-center justify-between">
                  <Icon className="h-3.5 w-3.5" />
                  {done && <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" />}
                </div>
                <div className="mt-1.5 text-xs font-medium truncate">{s.title}</div>
              </button>
            )
          })}
        </div>

        <Surface padding="lg" className="space-y-5">
          {/* Step 1: 基础与网络 */}
          {step === 1 && (
            <div className="space-y-4">
              <div className="flex items-center justify-between gap-2">
                <h2 className="text-[14px] font-semibold">基础与网络</h2>
                {loading && <span className="text-[11px] text-[var(--fg-muted)]">同步系统配置中…</span>}
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="wizard-proxy">HTTP / SOCKS 代理地址</Label>
                <PrivacyInput
                  id="wizard-proxy"
                  value={proxyHost}
                  onChange={v => {
                    setSubmitError('')
                    setProxyHost(v)
                  }}
                  placeholder="http://127.0.0.1:7890（可选，用于 TMDB / 站点加速）"
                />
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <Label htmlFor="wizard-tmdb-key">TMDB API Key（可选）</Label>
                  {meta.tmdbConfigured && (
                    <Badge tone="ok" className="text-[11px]">
                      已配置 <span className="ml-1 font-mono mp-privacy">{meta.tmdbMasked}</span>
                    </Badge>
                  )}
                </div>
                <PrivacyInput
                  id="wizard-tmdb-key"
                  value={tmdbApiKey}
                  onChange={v => {
                    setSubmitError('')
                    setTmdbApiKey(v)
                  }}
                  placeholder={meta.tmdbConfigured ? '已配置密钥，留空保持不变；输入新密钥可覆盖' : '留空将使用内置默认 Key，支持 v3 API Key'}
                />
              </div>

              <Well padding="sm" className="flex items-center justify-between gap-3">
                <div className="flex items-center gap-2.5 min-w-0">
                  <Globe className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
                  <div className="min-w-0">
                    <div className="text-xs font-medium text-[var(--fg-primary)]">索引站点状态</div>
                    <div className="text-[11px] text-[var(--fg-muted)] truncate">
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
                  <div className="flex items-center gap-2">
                    <h2 className="text-[14px] font-semibold">下载器</h2>
                    {meta.existingDownloaders.length > 0 && (
                      <Badge tone="ok" className="text-[11px]">
                        已配置 {meta.existingDownloaders.length} 个，可保留跳过
                      </Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    {meta.existingDownloaders.length > 0 && (
                      <Button
                        variant={dlMode === 'keep' ? 'tonal' : 'ghost'}
                        size="xs"
                        onClick={() => setDlMode('keep')}
                      >
                        保留现有
                      </Button>
                    )}
                    <Button
                      variant={dlMode === 'edit' ? 'tonal' : 'ghost'}
                      size="xs"
                      onClick={() => {
                        setDlMode('edit')
                        setDlName('')
                        setDlHost('')
                        setDlUsername('')
                        setDlPassword('')
                        setDlApiKey('')
                        setDlProbe({ busy: false })
                      }}
                    >
                      {meta.existingDownloaders.length > 0 ? '新增实例' : '配置下载器'}
                    </Button>
                    <Button
                      variant={dlMode === 'skip' ? 'tonal' : 'ghost'}
                      size="xs"
                      onClick={() => setDlMode('skip')}
                    >
                      跳过
                    </Button>
                  </div>
                </div>

                {dlMode === 'keep' && meta.existingDownloaders.length > 0 && (
                  <div className="space-y-2">
                    {meta.existingDownloaders.map(item => (
                      <Well key={item.name} padding="sm" className="flex items-center justify-between gap-3">
                        <div className="min-w-0">
                          <div className="flex items-center gap-2">
                            <span className="text-xs font-medium text-[var(--fg-primary)] truncate mp-privacy">{item.name}</span>
                            <Badge tone="neutral" className="text-[11px] uppercase">{item.type || 'qbittorrent'}</Badge>
                            {item.default && <Badge tone="accent" className="text-[11px]">默认</Badge>}
                          </div>
                          <div className="text-[11px] font-mono text-[var(--fg-muted)] truncate mp-privacy">
                            {item.host || '未填地址'}
                          </div>
                        </div>
                        <div className="flex items-center gap-1.5 shrink-0">
                          <Button
                            variant="outline"
                            size="xs"
                            loading={dlProbe.busy}
                            onClick={() => void testDownloader(item)}
                          >
                            <Activity className="h-3 w-3" /> 测试连通性
                          </Button>
                          <Button variant="ghost" size="xs" onClick={() => applyDownloaderToForm(item)}>
                            编辑
                          </Button>
                        </div>
                      </Well>
                    ))}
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
                        <Label>下载器类型</Label>
                        <Select
                          value={dlType}
                          onValueChange={v => {
                            setDlType(v)
                            setDlProbe({ busy: false })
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
                          value={dlName}
                          onChange={e => setDlName(e.target.value)}
                          placeholder={dlType === 'transmission' ? 'Transmission' : dlType === 'rtorrent' ? 'rTorrent' : 'qBittorrent'}
                        />
                      </div>
                    </div>

                    <div>
                      <Label htmlFor="wizard-dl-host">访问地址</Label>
                      <PrivacyInput
                        id="wizard-dl-host"
                        value={dlHost}
                        onChange={v => {
                          setDlHost(v)
                          setDlProbe({ busy: false })
                        }}
                        placeholder="http://192.168.1.10:8080"
                      />
                    </div>

                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                      <div>
                        <Label htmlFor="wizard-dl-user">用户名</Label>
                        <PrivacyInput
                          id="wizard-dl-user"
                          value={dlUsername}
                          onChange={setDlUsername}
                          placeholder="admin（可选）"
                        />
                      </div>
                      <div>
                        <Label htmlFor="wizard-dl-pass">密码</Label>
                        <PrivacyInput
                          id="wizard-dl-pass"
                          value={dlPassword}
                          onChange={setDlPassword}
                          placeholder={dlName && meta.existingDownloaders.some(d => d.name === dlName) ? '留空保持原密码不变' : '登录密码'}
                        />
                      </div>
                    </div>

                    {dlType === 'qbittorrent' && (
                      <div>
                        <Label htmlFor="wizard-dl-apikey">qBittorrent 5.x API Key（可选，填写后优先于账密）</Label>
                        <PrivacyInput
                          id="wizard-dl-apikey"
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
                        loading={dlProbe.busy}
                        onClick={() => void testDownloader()}
                      >
                        <Activity className="h-3.5 w-3.5" /> 测试连通性
                      </Button>
                    </div>
                  </div>
                )}

                {dlProbe.message && (
                  <InlineNote tone={dlProbe.ok ? 'ok' : 'err'}>
                    {dlProbe.message}
                  </InlineNote>
                )}
              </div>

              {/* 整理目录区块 */}
              <div className="pt-4 border-t border-[var(--border-hairline)] space-y-3">
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2">
                    <FolderTree className="h-4 w-4 text-[var(--fg-muted)]" />
                    <h2 className="text-[14px] font-semibold">整理目录</h2>
                    {meta.existingDirectories.length > 0 && (
                      <Badge tone="ok" className="text-[11px]">
                        已配置 {meta.existingDirectories.length} 个目录
                      </Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    {meta.existingDirectories.length > 0 && (
                      <Button variant={dirMode === 'keep' ? 'tonal' : 'ghost'} size="xs" onClick={() => setDirMode('keep')}>
                        保留现有
                      </Button>
                    )}
                    <Button variant={dirMode === 'edit' ? 'tonal' : 'ghost'} size="xs" onClick={() => setDirMode('edit')}>
                      {meta.existingDirectories.length > 0 ? '新增目录' : '快速配置'}
                    </Button>
                    <Button variant={dirMode === 'skip' ? 'tonal' : 'ghost'} size="xs" onClick={() => setDirMode('skip')}>
                      跳过
                    </Button>
                  </div>
                </div>

                {dirMode === 'keep' && meta.existingDirectories.length > 0 && (
                  <div className="space-y-1.5">
                    {meta.existingDirectories.slice(0, 3).map((d, idx) => (
                      <Well key={`${d.name}-${idx}`} padding="xs" className="flex items-center justify-between gap-2 text-xs">
                        <span className="font-medium text-[var(--fg-primary)] truncate">{d.name || `目录 ${idx + 1}`}</span>
                        <span className="font-mono text-[11px] text-[var(--fg-muted)] truncate mp-privacy">
                          {d.download_path || '-'} → {d.library_path || '-'}
                        </span>
                      </Well>
                    ))}
                  </div>
                )}

                {dirMode === 'edit' && (
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <Label>源存储类型</Label>
                      <Select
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
                      <PrivacyInput
                        id="wizard-dir-src"
                        value={dirDownloadPath}
                        onChange={setDirDownloadPath}
                        placeholder="/downloads"
                      />
                    </div>
                    <div>
                      <Label>目标媒体库存储</Label>
                      <Select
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
                      <PrivacyInput
                        id="wizard-dir-dest"
                        value={dirLibraryPath}
                        onChange={setDirLibraryPath}
                        placeholder="/media"
                      />
                    </div>
                    <div className="sm:col-span-2">
                      <Label>整理方式</Label>
                      <Select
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
                  <div className="flex items-center gap-2">
                    <Server className="h-4 w-4 text-[var(--fg-muted)]" />
                    <h2 className="text-[14px] font-semibold">媒体服务器</h2>
                    {meta.existingMediaServers.length > 0 && (
                      <Badge tone="ok" className="text-[11px]">
                        已配置 {meta.existingMediaServers.length} 个，可保留跳过
                      </Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    {meta.existingMediaServers.length > 0 && (
                      <Button variant={msMode === 'keep' ? 'tonal' : 'ghost'} size="xs" onClick={() => setMsMode('keep')}>
                        保留现有
                      </Button>
                    )}
                    <Button
                      variant={msMode === 'edit' ? 'tonal' : 'ghost'}
                      size="xs"
                      onClick={() => {
                        setMsMode('edit')
                        setMsName('')
                        setMsHost('')
                        setMsApiKey('')
                        setMsProbe({ busy: false })
                      }}
                    >
                      {meta.existingMediaServers.length > 0 ? '新增实例' : '配置媒体服'}
                    </Button>
                    <Button variant={msMode === 'skip' ? 'tonal' : 'ghost'} size="xs" onClick={() => setMsMode('skip')}>
                      跳过
                    </Button>
                  </div>
                </div>

                {msMode === 'keep' && meta.existingMediaServers.length > 0 && (
                  <div className="space-y-2">
                    {meta.existingMediaServers.map(item => (
                      <Well key={item.name} padding="sm" className="flex items-center justify-between gap-3">
                        <div className="min-w-0">
                          <div className="flex items-center gap-2">
                            <span className="text-xs font-medium text-[var(--fg-primary)] truncate mp-privacy">{item.name}</span>
                            <Badge tone="neutral" className="text-[11px] uppercase">{item.type || 'emby'}</Badge>
                          </div>
                          <div className="text-[11px] font-mono text-[var(--fg-muted)] truncate mp-privacy">
                            {item.host || '未填地址'}
                          </div>
                        </div>
                        <div className="flex items-center gap-1.5 shrink-0">
                          <Button variant="outline" size="xs" loading={msProbe.busy} onClick={() => void testMediaServer(item)}>
                            <Activity className="h-3 w-3" /> 测试连通性
                          </Button>
                          <Button variant="ghost" size="xs" onClick={() => applyMediaServerToForm(item)}>
                            编辑
                          </Button>
                        </div>
                      </Well>
                    ))}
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
                        <Label>服务器类型</Label>
                        <Select
                          value={msType}
                          onValueChange={v => {
                            setMsType(v)
                            setMsProbe({ busy: false })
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
                          value={msName}
                          onChange={e => setMsName(e.target.value)}
                          placeholder={msType === 'jellyfin' ? 'Jellyfin' : msType === 'plex' ? 'Plex' : 'Emby'}
                        />
                      </div>
                    </div>

                    <div>
                      <Label htmlFor="wizard-ms-host">服务器地址</Label>
                      <PrivacyInput
                        id="wizard-ms-host"
                        value={msHost}
                        onChange={v => {
                          setMsHost(v)
                          setMsProbe({ busy: false })
                        }}
                        placeholder="http://192.168.1.10:8096"
                      />
                    </div>

                    <div>
                      <Label htmlFor="wizard-ms-key">{msType === 'plex' ? 'Plex Token' : 'API Key'}</Label>
                      <PrivacyInput
                        id="wizard-ms-key"
                        value={msApiKey}
                        onChange={setMsApiKey}
                        placeholder={msName && meta.existingMediaServers.some(m => m.name === msName) ? '留空保持原密钥不变' : '媒体服务器 API Key / Token'}
                      />
                    </div>

                    <div>
                      <Button variant="outline" size="sm" loading={msProbe.busy} onClick={() => void testMediaServer()}>
                        <Activity className="h-3.5 w-3.5" /> 测试连通性
                      </Button>
                    </div>
                  </div>
                )}

                {msProbe.message && (
                  <InlineNote tone={msProbe.ok ? 'ok' : 'err'}>
                    {msProbe.message}
                  </InlineNote>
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
                    <div className="text-[11px] text-[var(--fg-muted)]">
                      Emby / Jellyfin 播放网盘文件时直接走云端直链，起播更快。推荐：用 115 网盘时开启，纯本地媒体库可关闭。
                    </div>
                  </div>
                  <Switch id="wizard-neowarp-switch" checked={neoWarpEnabled} onCheckedChange={setNeoWarpEnabled} />
                </Well>
                <div>
                  <Label htmlFor="wizard-neowarp-port">反代监听端口</Label>
                  <p className="mb-1.5 text-[11px] text-[var(--fg-muted)]">
                    播放器改连此端口即可加速，默认 8097，不与 Emby 自身端口相同即可。
                  </p>
                  <Input
                    id="wizard-neowarp-port"
                    value={neoWarpPort}
                    onChange={e => setNeoWarpPort(e.target.value)}
                    placeholder="8097"
                    className="font-mono w-40"
                  />
                </div>
              </div>
            </div>
          )}

          {/* Step 4: 过滤预设与确认完成 */}
          {step === 4 && (
            <div className="space-y-4">
              <h2 className="text-[14px] font-semibold">过滤预设与确认完成</h2>

              <div className="space-y-1.5">
                <Label>默认资源筛选方案（过滤规则组）</Label>
                <Select
                  value={filterPreset}
                  onValueChange={setFilterPreset}
                  options={presetOptions}
                />
                <p className="text-[11px] text-[var(--fg-muted)]">
                  决定自动下载时挑哪个版本（画质、字幕、体积）。推荐：已有规则组选「保留现有」，新装按主要片源选一个预设；只会新增，不覆盖已有规则。
                </p>
              </div>

              <Well padding="sm" className="space-y-2">
                <div className="flex items-center gap-2 text-xs font-medium text-[var(--fg-primary)]">
                  <HardDrive className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                  <span>即将应用的变更摘要</span>
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5 text-[11.5px] text-[var(--fg-secondary)]">
                  <div>• 网络代理：{proxyHost.trim() !== initialProxyHost.trim() ? (proxyHost.trim() ? '将更新代理' : '将清空代理') : '保持现状'}</div>
                  <div>• TMDB Key：{tmdbApiKey.trim() ? '将写入新密钥' : meta.tmdbConfigured ? '保留现有密钥' : '使用内置默认'}</div>
                  <div>• 下载器：{dlMode === 'edit' && dlHost.trim() ? `合并 ${dlName.trim() || dlType}` : '保留现状'}</div>
                  <div>• 整理目录：{dirMode === 'edit' && (dirDownloadPath.trim() || dirLibraryPath.trim()) ? `${dirStorage} → ${dirLibraryStorage}` : '保留现状'}</div>
                  <div>• 媒体服务器：{msMode === 'edit' && msHost.trim() ? `合并 ${msName.trim() || msType}` : '保留现状'}</div>
                  <div>• 播放加速：{neoWarpEnabled ? `开启 (:${neoWarpPort || '8097'})` : `关闭 (:${neoWarpPort || '8097'})`}</div>
                </div>
              </Well>

              <div className="rounded-[10px] bg-[var(--status-ok-soft)] p-3.5 flex items-center gap-2.5 text-xs text-[var(--fg-primary)]">
                <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)] shrink-0" />
                <span>提交后配置将立即热生效，并在所有新设备同步完成初始化状态。</span>
              </div>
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
              <Button variant="ghost" size="sm" disabled={step === 1 || saving || skipping} onClick={() => setStep(s => Math.max(1, s - 1))}>
                <ArrowLeft className="h-3.5 w-3.5" /> 上一步
              </Button>
            </div>

            <div className="flex items-center gap-2">
              <Button
                variant="ghost"
                size="sm"
                loading={skipping}
                disabled={saving}
                onClick={() => void skipSetup()}
              >
                跳过引导，直接进入
              </Button>
              {step < 4 ? (
                <Button variant="primary" size="sm" onClick={() => setStep(s => Math.min(4, s + 1))}>
                  下一步 <ArrowRight className="h-3.5 w-3.5" />
                </Button>
              ) : (
                <Button variant="primary" size="sm" loading={saving} disabled={skipping} onClick={() => void finishSetup()}>
                  完成并进入系统
                </Button>
              )}
            </div>
          </div>
        </Surface>
      </main>
    </div>
  )
}
