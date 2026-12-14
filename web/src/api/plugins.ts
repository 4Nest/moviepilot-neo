import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import type { WorkflowItem } from '@/lib/api/types'
import type { PluginTrustLevel } from '@/plugin-runtime/hostBridge'

export type PluginGrantStatus = 'granted' | 'pending_grant' | 'pending' | 'partial' | 'none'
export type PluginPermissionRiskLevel = 'low' | 'medium' | 'high' | 'critical'

export interface PluginWorkflowReference {
  workflow_id: string | number
  workflow_name: string
  node_id?: string
  node_name?: string
  action_type: string
}

export interface PluginPermissionDescriptor {
  permission: string
  name: string
  description: string
  risk: PluginPermissionRiskLevel
  high_risk: boolean
  is_new?: boolean
  granted?: boolean
}

/**
 * 归一化后的已安装插件模型，100% 对齐 internal/pluginhost.PluginDetail 与历史字段。
 */
export interface InstalledPlugin {
  id: string
  name: string
  description: string
  version: string
  author: string
  author_url?: string
  publisher?: string
  registry_id?: string
  icon?: string
  enabled: boolean
  running: boolean
  health: 'healthy' | 'degraded' | 'circuit_open' | 'stopped'
  state_raw: string
  render_mode: string
  esm_entry?: string
  esm_css?: string | string[]
  iframe_entry?: string
  mount_protocol?: string
  assets_version?: string
  trust_level: PluginTrustLevel
  grant_status: PluginGrantStatus
  permissions: string[]
  granted_permissions: string[]
  pending_permissions: string[]
  missing_binaries: string[]
  can_rollback: boolean
  backup_versions: string[]
  hooks: string[]
  last_error?: string
  consecutive_crashes?: number
  workflow_refs?: PluginWorkflowReference[]
}

export interface PluginRegistrySource {
  id: string
  name: string
  url: string
  enabled: boolean
  builtin?: boolean
  trust_level?: PluginTrustLevel
  public_key?: string
  last_fetched_at?: string
  last_error?: string
}

export interface PluginRegistryFetchStatus {
  registry_id: string
  registry_name: string
  url: string
  trust_level: PluginTrustLevel
  fetched_via_proxy: boolean
  verified: boolean
  plugin_count: number
  error?: string
}

export interface PluginRegistriesPayload {
  registries: PluginRegistrySource[]
  download_proxy: string
}

export interface PluginCatalogEntry {
  id: string
  name: string
  description: string
  author: string
  publisher?: string
  version: string
  icon?: string
  homepage?: string
  author_url?: string
  registry_id: string
  registry_name: string
  trust_level: PluginTrustLevel
  fetched_via_proxy: boolean
  compatible: boolean
  compat_reason?: string
  platform_supported: boolean
  min_core_version?: string
  max_core_version?: string
  installed: boolean
  installed_version?: string
  upgradable: boolean
  permissions: string[]
  requires_binaries?: string[]
  package_url?: string
  sha256?: string
  updated_at?: string
}

export interface PluginCatalogResponse {
  platform?: string
  core_version?: string
  download_proxy?: string
  registries: PluginRegistryFetchStatus[]
  items: PluginCatalogEntry[]
  fetched_via_proxy: boolean
  warnings?: string[]
}

export interface PluginInstallInspectRequest {
  plugin_id?: string
  registry_id?: string
  version?: string
  package_url?: string
}

export interface PluginInstallInspectResult {
  plugin_id: string
  name: string
  description?: string
  author?: string
  publisher?: string
  version: string
  current_version?: string
  is_upgrade: boolean
  trust_level: PluginTrustLevel
  registry_id?: string
  registry_name?: string
  fetched_via_proxy?: boolean
  compatible: boolean
  compat_reason?: string
  platform?: string
  platform_supported: boolean
  min_core_version?: string
  max_core_version?: string
  api_version?: number
  permissions: PluginPermissionDescriptor[]
  declared_permissions: string[]
  existing_permissions: string[]
  added_permissions: string[]
  missing_binaries: string[]
  upload_token?: string
  warnings?: string[]
}

export interface PluginInstallRequest {
  plugin_id: string
  registry_id?: string
  version?: string
  confirmed_permissions: string[]
  granted_permissions?: string[]
  upload_token?: string
}

const OFFICIAL_BUILTIN_IDS = new Set(['SeedCleaner', 'EmbyUserManager'])

// 100% 对齐 pkg/pluginsdk/manifest.go knownStaticPermRisks
const BUILTIN_PERMISSION_CATALOG: Record<
  string,
  { name: string; description: string; risk: PluginPermissionRiskLevel; high_risk?: boolean }
> = {
  'kv:read': {
    name: '读取插件私有键值',
    description: '读取插件自身隔离命名空间内的键值数据。',
    risk: 'low',
  },
  'kv:write': {
    name: '写入插件私有键值',
    description: '写入或删除插件自身隔离命名空间内的键值数据。',
    risk: 'low',
  },
  'config:read': {
    name: '读取插件配置',
    description: '读取当前插件自身的持久化配置项。',
    risk: 'low',
  },
  'config:write': {
    name: '修改插件配置',
    description: '保存或更新当前插件自身的持久化配置项。',
    risk: 'low',
  },
  'downloader:read': {
    name: '读取下载器状态',
    description: '读取 qBittorrent / Transmission 的任务列表、做种与磁盘空间快照。',
    risk: 'low',
  },
  'downloader:write': {
    name: '操作下载器（含删种）',
    description: '高危：可向下载器发起删除种子甚至删除源文件的不可逆操作。',
    risk: 'high',
    high_risk: true,
  },
  'mediaserver:read': {
    name: '读取媒体服信息',
    description: '读取 Emby / Jellyfin / Plex 媒体库及用户只读摘要（不暴露 API Key）。',
    risk: 'low',
  },
  'mediaserver:write': {
    name: '修改媒体服与触发刷新',
    description: '可触发媒体库局部/全局刷新或管理媒体服用户策略（API Key 留在宿主）。',
    risk: 'medium',
  },
  'transfer:read': {
    name: '读取整理历史与安全索引',
    description: '按游标读取媒体整理历史记录及 115 上云安全锁状态。',
    risk: 'low',
  },
  'notify:send': {
    name: '发送与编辑系统通知',
    description: '通过宿主已配置的通知渠道发送或原地编辑消息卡片。',
    risk: 'medium',
  },
  'subscribe:read': {
    name: '读取订阅列表',
    description: '查询系统或用户的影视订阅列表。',
    risk: 'low',
  },
  'subscribe:write': {
    name: '创建与删除订阅',
    description: '代表系统提交正式订阅、归档订阅历史或删除用户订阅。',
    risk: 'medium',
  },
  'user:read': {
    name: '读取本地用户列表',
    description: '读取 MoviePilot 本地用户摘要（不含密码哈希）。',
    risk: 'low',
  },
  'user:write': {
    name: '修改本地用户',
    description: '高危：可启停、改名迁移或删除非超管本地用户。',
    risk: 'high',
    high_risk: true,
  },
  'event:emit': {
    name: '发布系统事件',
    description: '向宿主内部事件总线广播标准业务事件。',
    risk: 'medium',
  },
  'storage:read': {
    name: '读取媒体库与存储文件',
    description: '列出已配置媒体库根目录下的文件，并支持流式 Range 读取或 115 短时流（不暴露凭据）。',
    risk: 'low',
  },
  'storage:write': {
    name: '写入媒体库附属文件',
    description: '高危：可在已配置媒体库根目录内写入字幕、封面与 NFO（白名单扩展名且 ≤ 20MB）。',
    risk: 'high',
    high_risk: true,
  },
  'media:recognize': {
    name: '调用媒体名称识别',
    description: '调用宿主 NeoLex v2 媒体解析引擎识别文件名与路径。',
    risk: 'low',
  },
  'metadata:read': {
    name: '查询元数据缓存',
    description: '复用宿主 TMDB 缓存与代理查询影视元数据（不暴露 API Key）。',
    risk: 'low',
  },
  'site:read': {
    name: '读取站点脱敏列表',
    description: '读取站点 ID、名称、域名与启用态（严禁包含 Cookie、UA、Token 或代理凭据）。',
    risk: 'low',
  },
  'ui:esm': {
    name: '加载自定义前端界面',
    description: '高危：在插件页加载自定义前端代码（official/verified 走 Shadow DOM，community 走无同源权限 sandbox iframe）。',
    risk: 'high',
    high_risk: true,
  },
}

/**
 * 按计划 C4 与 pkg/pluginsdk 判定是否为高危权限：
 * storage:write、downloader:write、plugin:call:*、ui:esm、user:write 或后端 high_risk/risk_level=high。
 */
export function isHighRiskPermission(
  permission: string,
  explicitRisk?: string,
  explicitHighRisk?: boolean,
): boolean {
  if (explicitHighRisk === true || explicitRisk === 'high' || explicitRisk === 'critical') {
    return true
  }
  const p = (permission || '').trim()
  if (p === 'storage:write' || p === 'downloader:write' || p === 'ui:esm' || p === 'user:write') {
    return true
  }
  if (p === 'plugin:call:*' || p.startsWith('plugin:call:')) {
    return true
  }
  return false
}

export function isPluginPendingGrant(plugin: Pick<InstalledPlugin, 'grant_status' | 'pending_permissions'>): boolean {
  return (
    plugin.grant_status === 'pending_grant' ||
    plugin.grant_status === 'pending' ||
    plugin.grant_status === 'partial' ||
    plugin.pending_permissions.length > 0
  )
}

export function describePermission(
  permission: string,
  extra?: Partial<PluginPermissionDescriptor>,
): PluginPermissionDescriptor {
  const clean = (permission || '').trim()
  const base = BUILTIN_PERMISSION_CATALOG[clean]
  const isCrossCall = clean.startsWith('plugin:call:')
  const targetPlugin = isCrossCall ? clean.slice('plugin:call:'.length) : ''

  const defaultName = isCrossCall
    ? `跨插件 RPC 调用 (${targetPlugin || '*'})`
    : base?.name || clean
  const defaultDesc = isCrossCall
    ? `高危：允许向目标插件 ${targetPlugin || '*'} 的已导出动作发起受控 RPC 调用`
    : base?.description || `授予插件访问宿主能力 ${clean}`
  const highRisk = isHighRiskPermission(clean, extra?.risk, extra?.high_risk ?? base?.high_risk)
  const defaultRisk: PluginPermissionRiskLevel = highRisk
    ? 'high'
    : (extra?.risk || base?.risk || 'medium')

  return {
    permission: clean,
    name: extra?.name?.trim() || defaultName,
    description: extra?.description?.trim() || defaultDesc,
    risk: defaultRisk,
    high_risk: highRisk,
    is_new: extra?.is_new,
    granted: extra?.granted,
  }
}

function unwrapData<T>(payload: unknown): T {
  if (payload && typeof payload === 'object' && 'data' in payload && (payload as Record<string, unknown>).data !== undefined) {
    return (payload as { data: T }).data
  }
  return payload as T
}

function asStringArray(val: unknown): string[] {
  if (!Array.isArray(val)) return []
  return val.map(v => String(v || '').trim()).filter(Boolean)
}

function normalizeTrustLevel(raw: unknown, pluginId?: string): PluginTrustLevel {
  const s = String(raw || '').toLowerCase().trim()
  if (s === 'official' || s === 'verified' || s === 'community') {
    return s
  }
  if (pluginId && OFFICIAL_BUILTIN_IDS.has(pluginId)) {
    return 'official'
  }
  return 'community'
}

export function normalizeInstalledPlugin(raw: Record<string, unknown>): InstalledPlugin {
  const id = String(raw.id || '').trim()
  const name = String(raw.name || raw.plugin_name || id).trim()
  const description = String(raw.description || raw.plugin_desc || '').trim()
  const version = String(raw.version || raw.plugin_version || '').trim()
  const author = String(raw.author || raw.plugin_author || '').trim()
  const publisher = typeof raw.publisher === 'string' && raw.publisher.trim() ? raw.publisher.trim() : undefined
  const icon = typeof raw.icon === 'string' ? raw.icon : typeof raw.plugin_icon === 'string' ? raw.plugin_icon : undefined

  const stateRaw = typeof raw.state === 'string' ? raw.state : raw.state === true ? 'running' : 'stopped'
  const enabled =
    typeof raw.enabled === 'boolean'
      ? raw.enabled
      : typeof raw.state === 'boolean'
        ? raw.state
        : stateRaw === 'running' || stateRaw === 'healthy'
  const running =
    typeof raw.state === 'boolean' ? raw.state : stateRaw === 'running' || stateRaw === 'healthy'

  let health: InstalledPlugin['health'] = 'stopped'
  const rawHealth = String(raw.health || '').toLowerCase()
  if (rawHealth === 'circuit_open' || stateRaw === 'circuit_open' || stateRaw === 'crashed') {
    health = 'circuit_open'
  } else if (rawHealth === 'degraded') {
    health = 'degraded'
  } else if (rawHealth === 'healthy' || running) {
    health = 'healthy'
  } else {
    health = 'stopped'
  }

  const uiObj = raw.ui && typeof raw.ui === 'object' ? (raw.ui as Record<string, unknown>) : undefined
  const esmEntry = String(raw.esm_entry || raw.esm_url || uiObj?.esm_entry || '').trim() || undefined
  const rawCss = raw.esm_css ?? uiObj?.esm_css
  const esmCss =
    typeof rawCss === 'string'
      ? rawCss.trim() || undefined
      : Array.isArray(rawCss)
        ? asStringArray(rawCss)
        : undefined
  const iframeEntry = String(raw.iframe_entry || uiObj?.iframe_entry || '').trim() || undefined
  const mountProtocol = String(raw.mount_protocol || uiObj?.mount_protocol || '').trim() || undefined

  const permissions = asStringArray(raw.permissions)
  const grantedPermissions = asStringArray(raw.granted_permissions)
  let pendingPermissions = asStringArray(raw.pending_permissions)

  const rawGrantStatus = String(raw.grant_status || '').toLowerCase().trim()
  let grantStatus: PluginGrantStatus = 'granted'
  if (
    rawGrantStatus === 'pending_grant' ||
    rawGrantStatus === 'pending' ||
    rawGrantStatus === 'partial' ||
    rawGrantStatus === 'none' ||
    rawGrantStatus === 'granted'
  ) {
    grantStatus = rawGrantStatus
  } else if (pendingPermissions.length > 0) {
    grantStatus = 'pending_grant'
  } else if (permissions.length > 0 && raw.granted_permissions !== undefined) {
    const grantedSet = new Set(grantedPermissions)
    pendingPermissions = permissions.filter(p => !grantedSet.has(p))
    if (pendingPermissions.length > 0) {
      grantStatus = 'pending_grant'
    }
  }

  const missingBinaries = asStringArray(raw.missing_binaries)
  const backupVersionsFromField = asStringArray(raw.backup_versions)
  const backupVersionsFromObjs = Array.isArray(raw.backups)
    ? raw.backups
        .map(b => (b && typeof b === 'object' ? String((b as Record<string, unknown>).version || '').trim() : ''))
        .filter(Boolean)
    : []
  const backupVersions = backupVersionsFromField.length > 0 ? backupVersionsFromField : backupVersionsFromObjs
  const canRollback = typeof raw.can_rollback === 'boolean' ? raw.can_rollback : backupVersions.length > 0

  const assetsVersion =
    String(raw.assets_version || '').trim() ||
    (version && typeof raw.sha256 === 'string' && raw.sha256 ? `${version}-${raw.sha256.slice(0, 8)}` : undefined)

  const workflowRefs = Array.isArray(raw.workflow_refs)
    ? (raw.workflow_refs as PluginWorkflowReference[])
    : Array.isArray(raw.referenced_workflows)
      ? (raw.referenced_workflows as PluginWorkflowReference[])
      : undefined

  return {
    id,
    name,
    description,
    version,
    author,
    author_url: typeof raw.author_url === 'string' ? raw.author_url : undefined,
    publisher,
    registry_id: typeof raw.registry_id === 'string' ? raw.registry_id : undefined,
    icon,
    enabled,
    running,
    health,
    state_raw: stateRaw,
    render_mode: String(raw.render_mode || uiObj?.mode || 'hybrid'),
    esm_entry: esmEntry,
    esm_css: esmCss,
    iframe_entry: iframeEntry,
    mount_protocol: mountProtocol,
    assets_version: assetsVersion,
    trust_level: normalizeTrustLevel(raw.trust_level, id),
    grant_status: grantStatus,
    permissions,
    granted_permissions: grantedPermissions,
    pending_permissions: pendingPermissions,
    missing_binaries: missingBinaries,
    can_rollback: canRollback,
    backup_versions: backupVersions,
    hooks: asStringArray(raw.hooks),
    last_error: typeof raw.last_error === 'string' ? raw.last_error : undefined,
    consecutive_crashes: typeof raw.consecutive_crashes === 'number' ? raw.consecutive_crashes : undefined,
    workflow_refs: workflowRefs,
  }
}

export async function listInstalledPlugins(): Promise<InstalledPlugin[]> {
  const res = await api.get<unknown>('plugin/installed')
  const list = Array.isArray(res) ? res : unwrapData<unknown>(res)
  if (!Array.isArray(list)) return []
  return list
    .filter((item): item is Record<string, unknown> => Boolean(item && typeof item === 'object'))
    .map(normalizeInstalledPlugin)
}

export async function getInstalledPlugin(pluginId: string): Promise<InstalledPlugin> {
  const res = await api.get<unknown>(`plugin/${encodeURIComponent(pluginId)}`)
  const data = unwrapData<Record<string, unknown>>(res)
  return normalizeInstalledPlugin(data || { id: pluginId })
}

export async function listPluginRegistries(): Promise<PluginRegistriesPayload> {
  const res = await api.get<unknown>('plugin/registries')
  const unwrapped = unwrapData<unknown>(res)
  if (Array.isArray(unwrapped)) {
    return {
      registries: unwrapped as PluginRegistrySource[],
      download_proxy: '',
    }
  }
  const obj = (unwrapped || {}) as Record<string, unknown>
  const registries = Array.isArray(obj.registries)
    ? (obj.registries as PluginRegistrySource[])
    : Array.isArray(obj.items)
      ? (obj.items as PluginRegistrySource[])
      : []
  return {
    registries,
    download_proxy: typeof obj.download_proxy === 'string' ? obj.download_proxy : '',
  }
}

/**
 * 解析并比较语义化版本号（兼容可选 `v` 前缀、2~3 段主版本号及 `-prerelease` 段）。
 * 返回：1 表示 a > b，-1 表示 a < b，0 表示相等；任一无法解析为版本号时返回 null。
 */
export function compareSemver(a?: string, b?: string): number | null {
  const parse = (raw?: string) => {
    const cleaned = (raw || '').trim().replace(/^v/i, '').split('+')[0]
    if (!cleaned) return null
    const dashIdx = cleaned.indexOf('-')
    const corePart = dashIdx >= 0 ? cleaned.slice(0, dashIdx) : cleaned
    const prePart = dashIdx >= 0 ? cleaned.slice(dashIdx + 1) : ''
    const coreSegs = corePart.split('.')
    if (coreSegs.length < 1 || coreSegs.length > 4) return null
    const nums: number[] = []
    for (const seg of coreSegs) {
      if (!/^\d+$/.test(seg)) return null
      nums.push(Number(seg))
    }
    while (nums.length < 3) nums.push(0)
    return { nums, pre: prePart ? prePart.split('.') : [] }
  }

  const pa = parse(a)
  const pb = parse(b)
  if (!pa || !pb) return null

  const maxLen = Math.max(pa.nums.length, pb.nums.length)
  for (let i = 0; i < maxLen; i += 1) {
    const na = pa.nums[i] ?? 0
    const nb = pb.nums[i] ?? 0
    if (na !== nb) return na > nb ? 1 : -1
  }

  // SemVer 规范：无预发布标识 > 有预发布标识
  if (pa.pre.length === 0 && pb.pre.length === 0) return 0
  if (pa.pre.length === 0) return 1
  if (pb.pre.length === 0) return -1

  const preLen = Math.max(pa.pre.length, pb.pre.length)
  for (let i = 0; i < preLen; i += 1) {
    const sa = pa.pre[i]
    const sb = pb.pre[i]
    if (sa === undefined) return -1
    if (sb === undefined) return 1
    if (sa === sb) continue
    const aNum = /^\d+$/.test(sa)
    const bNum = /^\d+$/.test(sb)
    if (aNum && bNum) {
      return Number(sa) > Number(sb) ? 1 : -1
    }
    if (aNum !== bNum) return aNum ? -1 : 1
    return sa > sb ? 1 : -1
  }
  return 0
}

/**
 * 判断目标版本是否严格大于已安装版本。
 * 仅严格大于时返回 true，防止将低版本或不同分支误导标注为「升级」。
 */
export function isVersionUpgrade(targetVersion?: string, installedVersion?: string): boolean {
  if (!targetVersion || !installedVersion) return false
  const cmp = compareSemver(targetVersion, installedVersion)
  return cmp !== null && cmp > 0
}

export async function addPluginRegistry(payload: {
  id?: string
  name?: string
  url: string
  enabled?: boolean
}): Promise<unknown> {
  const res = await api.post('plugin/registries', payload)
  return assertApiSuccess(res, '添加插件源失败')
}

export async function savePluginDownloadProxy(downloadProxy: string): Promise<unknown> {
  const res = await api.post('plugin/registries', { download_proxy: downloadProxy.trim() })
  return assertApiSuccess(res, '保存加速前缀失败')
}

export async function deletePluginRegistry(idOrUrl: string): Promise<unknown> {
  const res = await api.delete('plugin/registries', {
    params: { id: idOrUrl, url: idOrUrl },
  })
  return assertApiSuccess(res, '移除插件源失败')
}

export async function fetchPluginCatalog(opts?: { refresh?: boolean; registryId?: string }): Promise<PluginCatalogResponse> {
  const res = await api.get<unknown>('plugin/registries/catalog', {
    refresh: opts?.refresh ? 'true' : undefined,
    registry_id: opts?.registryId || undefined,
  })
  const unwrapped = unwrapData<unknown>(res)
  if (Array.isArray(unwrapped)) {
    const items = unwrapped.map(normalizeCatalogEntry)
    return {
      registries: [],
      items,
      fetched_via_proxy: items.some(item => item.fetched_via_proxy),
    }
  }
  const obj = (unwrapped || {}) as Record<string, unknown>
  const rawItems = Array.isArray(obj.plugins)
    ? obj.plugins
    : Array.isArray(obj.items)
      ? obj.items
      : Array.isArray(obj.catalog)
        ? obj.catalog
        : []
  const items = rawItems.map(normalizeCatalogEntry)
  const registries: PluginRegistryFetchStatus[] = Array.isArray(obj.registries)
    ? obj.registries
        .filter((r): r is Record<string, unknown> => Boolean(r && typeof r === 'object'))
        .map(r => ({
          registry_id: String(r.registry_id || r.id || '').trim(),
          registry_name: String(r.registry_name || r.name || r.registry_id || '').trim(),
          url: String(r.url || '').trim(),
          trust_level: normalizeTrustLevel(r.trust_level),
          fetched_via_proxy: Boolean(r.fetched_via_proxy),
          verified: Boolean(r.verified),
          plugin_count: typeof r.plugin_count === 'number' ? r.plugin_count : 0,
          error: typeof r.error === 'string' && r.error ? r.error : undefined,
        }))
    : []

  const fetchedViaProxy =
    Boolean(obj.fetched_via_proxy) ||
    registries.some(r => r.fetched_via_proxy) ||
    items.some(i => i.fetched_via_proxy)

  return {
    platform: typeof obj.platform === 'string' ? obj.platform : undefined,
    core_version: typeof obj.core_version === 'string' ? obj.core_version : undefined,
    download_proxy: typeof obj.download_proxy === 'string' ? obj.download_proxy : undefined,
    registries,
    items,
    fetched_via_proxy: fetchedViaProxy,
    warnings: asStringArray(obj.warnings),
  }
}

function normalizeCatalogEntry(rawVal: unknown): PluginCatalogEntry {
  const raw = (rawVal || {}) as Record<string, unknown>
  const id = String(raw.id || raw.plugin_id || '').trim()
  const version = String(raw.version || '').trim()
  const installedVersion = String(raw.installed_version || raw.current_version || '').trim() || undefined
  const installed = typeof raw.installed === 'boolean' ? raw.installed : Boolean(installedVersion)
  const semverCmp = installedVersion && version ? compareSemver(version, installedVersion) : null
  const upgradable =
    semverCmp !== null
      ? semverCmp > 0
      : typeof raw.upgradable === 'boolean'
        ? raw.upgradable
        : typeof raw.upgradeable === 'boolean'
          ? raw.upgradeable
          : typeof raw.has_update === 'boolean'
            ? raw.has_update
            : false

  const requiresObj = raw.requires && typeof raw.requires === 'object' ? (raw.requires as Record<string, unknown>) : undefined
  const requiresBinaries = asStringArray(raw.requires_binaries || requiresObj?.binaries)

  return {
    id,
    name: String(raw.name || id).trim(),
    description: String(raw.description || '').trim(),
    author: String(raw.author || '').trim(),
    publisher: typeof raw.publisher === 'string' && raw.publisher.trim() ? raw.publisher.trim() : undefined,
    version,
    icon: typeof raw.icon === 'string' ? raw.icon : undefined,
    homepage: typeof raw.homepage === 'string' && raw.homepage.trim() ? raw.homepage.trim() : undefined,
    author_url: typeof raw.author_url === 'string' && raw.author_url.trim() ? raw.author_url.trim() : undefined,
    registry_id: String(raw.registry_id || raw.source_id || '').trim(),
    registry_name: String(raw.registry_name || raw.source_name || raw.registry_id || '插件源').trim(),
    trust_level: normalizeTrustLevel(raw.trust_level, id),
    fetched_via_proxy: Boolean(raw.fetched_via_proxy),
    compatible: raw.compatible !== false,
    compat_reason:
      typeof raw.compat_reason === 'string'
        ? raw.compat_reason
        : typeof raw.incompatibility_reason === 'string'
          ? raw.incompatibility_reason
          : undefined,
    platform_supported: raw.platform_supported !== false,
    min_core_version: typeof raw.min_core_version === 'string' ? raw.min_core_version : undefined,
    max_core_version: typeof raw.max_core_version === 'string' ? raw.max_core_version : undefined,
    installed,
    installed_version: installedVersion,
    upgradable,
    permissions: asStringArray(raw.permissions),
    requires_binaries: requiresBinaries,
    package_url: typeof raw.package_url === 'string' ? raw.package_url : typeof raw.download_url === 'string' ? raw.download_url : undefined,
    sha256: typeof raw.sha256 === 'string' ? raw.sha256 : undefined,
    updated_at: typeof raw.updated_at === 'string' ? raw.updated_at : undefined,
  }
}

export function normalizeInspectResult(rawVal: unknown): PluginInstallInspectResult {
  const raw = unwrapData<Record<string, unknown>>(rawVal) || {}
  const pluginId = String(raw.plugin_id || raw.id || '').trim()
  const declared = asStringArray(raw.declared_permissions || raw.requested_permissions || (Array.isArray(raw.permissions) && typeof raw.permissions[0] === 'string' ? raw.permissions : []))
  const existing = asStringArray(raw.current_granted || raw.existing_permissions || raw.granted_permissions)
  const added = asStringArray(raw.added_permissions || raw.new_permissions)
  const addedSet = new Set(added)
  const existingSet = new Set(existing)

  // 合并后端 permission_risks / added_risks 与兼容 permissions 对象数组
  const riskObjList: unknown[] = []
  if (Array.isArray(raw.permission_risks)) riskObjList.push(...raw.permission_risks)
  if (Array.isArray(raw.added_risks)) {
    for (const ar of raw.added_risks) {
      if (ar && typeof ar === 'object') {
        const p = String((ar as Record<string, unknown>).permission || '').trim()
        if (p) addedSet.add(p)
        riskObjList.push(ar)
      }
    }
  }
  if (Array.isArray(raw.permissions)) {
    riskObjList.push(...raw.permissions)
  }

  const descriptors: PluginPermissionDescriptor[] = []
  const seen = new Set<string>()

  for (const item of riskObjList) {
    if (typeof item === 'string') {
      const p = item.trim()
      if (!p || seen.has(p)) continue
      seen.add(p)
      descriptors.push(
        describePermission(p, {
          is_new: addedSet.has(p),
          granted: existingSet.has(p),
        }),
      )
    } else if (item && typeof item === 'object') {
      const obj = item as Record<string, unknown>
      const p = String(obj.permission || obj.id || obj.key || '').trim()
      if (!p || seen.has(p)) continue
      seen.add(p)
      const isNew = typeof obj.is_new === 'boolean' ? obj.is_new : addedSet.has(p)
      if (isNew) addedSet.add(p)
      const riskStr =
        typeof obj.risk_level === 'string'
          ? obj.risk_level
          : typeof obj.risk === 'string'
            ? obj.risk
            : undefined
      descriptors.push(
        describePermission(p, {
          name: typeof obj.label === 'string' ? obj.label : typeof obj.name === 'string' ? obj.name : undefined,
          description: typeof obj.description === 'string' ? obj.description : undefined,
          risk: riskStr as PluginPermissionRiskLevel | undefined,
          high_risk: typeof obj.high_risk === 'boolean' ? obj.high_risk : undefined,
          is_new: isNew,
          granted: typeof obj.granted === 'boolean' ? obj.granted : existingSet.has(p),
        }),
      )
    }
  }

  for (const p of [...declared, ...added]) {
    if (!seen.has(p)) {
      seen.add(p)
      descriptors.push(
        describePermission(p, {
          is_new: addedSet.has(p),
          granted: existingSet.has(p),
        }),
      )
    }
  }

  const allDeclared = descriptors.map(d => d.permission)
  const currentVersion = String(raw.installed_version || raw.current_version || '').trim() || undefined
  const isUpgrade = typeof raw.is_upgrade === 'boolean' ? raw.is_upgrade : Boolean(currentVersion)

  return {
    plugin_id: pluginId,
    name: String(raw.name || raw.plugin_name || pluginId).trim(),
    description: typeof raw.description === 'string' ? raw.description : undefined,
    author: typeof raw.author === 'string' ? raw.author : undefined,
    publisher: typeof raw.publisher === 'string' && raw.publisher.trim() ? raw.publisher.trim() : undefined,
    version: String(raw.version || raw.target_version || '').trim(),
    current_version: currentVersion,
    is_upgrade: isUpgrade,
    trust_level: normalizeTrustLevel(raw.trust_level, pluginId),
    registry_id: typeof raw.registry_id === 'string' ? raw.registry_id : undefined,
    registry_name: typeof raw.registry_name === 'string' ? raw.registry_name : undefined,
    fetched_via_proxy: Boolean(raw.fetched_via_proxy),
    compatible: raw.compatible !== false,
    compat_reason:
      typeof raw.compat_reason === 'string'
        ? raw.compat_reason
        : typeof raw.incompatibility_reason === 'string'
          ? raw.incompatibility_reason
          : undefined,
    platform: typeof raw.platform === 'string' ? raw.platform : undefined,
    platform_supported: raw.platform_supported !== false,
    min_core_version: typeof raw.min_core_version === 'string' ? raw.min_core_version : undefined,
    max_core_version: typeof raw.max_core_version === 'string' ? raw.max_core_version : undefined,
    api_version: typeof raw.api_version === 'number' ? raw.api_version : undefined,
    permissions: descriptors,
    declared_permissions: allDeclared,
    existing_permissions: existing,
    added_permissions: Array.from(addedSet),
    missing_binaries: asStringArray(raw.missing_binaries),
    upload_token: typeof raw.upload_token === 'string' ? raw.upload_token : undefined,
    warnings: asStringArray(raw.warnings),
  }
}

export async function inspectPluginInstall(req: PluginInstallInspectRequest): Promise<PluginInstallInspectResult> {
  const res = await api.post<unknown>('plugin/install/inspect', req)
  assertApiSuccess(res, '插件预检失败')
  return normalizeInspectResult(res)
}

export async function installPlugin(req: PluginInstallRequest): Promise<unknown> {
  // 同时携带 confirmed_permissions（对齐 pluginhost.InstallRequest）与 granted_permissions 兼容字段
  const res = await api.post('plugin/install', {
    ...req,
    confirmed_permissions: req.confirmed_permissions,
    granted_permissions: req.granted_permissions || req.confirmed_permissions,
  })
  return assertApiSuccess(res, '安装插件失败')
}

export async function inspectUploadedPluginArchive(file: File): Promise<PluginInstallInspectResult> {
  const form = new FormData()
  form.append('file', file)
  form.append('inspect_only', 'true')
  const res = await api.post<unknown>('plugin/install/upload', form)
  assertApiSuccess(res, '插件归档包预检失败')
  const normalized = normalizeInspectResult(res)
  // 本地归档信任等级强制固定为 community
  return {
    ...normalized,
    trust_level: 'community',
  }
}

export async function installUploadedPluginArchive(file: File, confirmedPermissions: string[]): Promise<unknown> {
  const form = new FormData()
  form.append('file', file)
  form.append('confirmed_permissions', JSON.stringify(confirmedPermissions))
  form.append('granted_permissions', JSON.stringify(confirmedPermissions))
  const res = await api.post('plugin/install/upload', form)
  return assertApiSuccess(res, '安装本地插件包失败')
}

export async function updatePluginGrants(pluginId: string, grantedPermissions: string[]): Promise<unknown> {
  const res = await api.post(`plugin/${encodeURIComponent(pluginId)}/grants`, {
    granted: grantedPermissions,
    granted_permissions: grantedPermissions,
    confirmed_permissions: grantedPermissions,
  })
  return assertApiSuccess(res, '更新插件权限授权失败')
}

export async function rollbackPlugin(pluginId: string, version?: string): Promise<unknown> {
  const res = await api.post(`plugin/${encodeURIComponent(pluginId)}/rollback`, version ? { version } : {})
  return assertApiSuccess(res, '回滚插件失败')
}

export async function uninstallPlugin(pluginId: string, purgeData: boolean): Promise<unknown> {
  const res = await api.delete(`plugin/${encodeURIComponent(pluginId)}`, {
    params: { purge_data: purgeData ? 'true' : 'false' },
  })
  return assertApiSuccess(res, '卸载插件失败')
}

function isInvokePluginActionType(rawType: string): boolean {
  const normalized = rawType.trim().toLowerCase().replace(/[\s_-]+/g, '')
  return normalized === 'invokepluginaction' || normalized === 'invokeplugin'
}

/**
 * 卸载前查找引用该插件动作（`plugin.<ID>.<ActionID>` 或标准 `InvokePluginAction`）的工作流节点。
 * 优先使用插件详情中后端已返回的 workflow_refs，缺失时兜底扫描 GET /api/v1/workflow/；
 * 扫描失败时向上抛错以便卸载弹窗明确告警并避免误判无引用。
 */
export async function findPluginWorkflowReferences(plugin: InstalledPlugin): Promise<PluginWorkflowReference[]> {
  if (Array.isArray(plugin.workflow_refs)) {
    return plugin.workflow_refs
  }
  const res = await api.get<WorkflowItem[] | { data?: WorkflowItem[] }>('workflow/')
  assertApiSuccess(res, '查询工作流列表失败')
  const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
  const targetId = plugin.id.trim()
  const targetIdLower = targetId.toLowerCase()
  const prefix = `plugin.${targetId}.`
  const prefixLower = prefix.toLowerCase()
  const refs: PluginWorkflowReference[] = []
  for (const wf of list) {
    const actions = Array.isArray(wf.actions) ? wf.actions : []
    for (const act of actions) {
      const typeStr = String(act?.type || act?.action || '').trim()
      if (!typeStr) continue

      if (typeStr.startsWith(prefix) || typeStr.toLowerCase().startsWith(prefixLower)) {
        refs.push({
          workflow_id: wf.id,
          workflow_name: wf.name || `工作流 #${wf.id}`,
          node_id: act?.id ? String(act.id) : undefined,
          node_name: act?.name ? String(act.name) : undefined,
          action_type: typeStr,
        })
        continue
      }

      if (isInvokePluginActionType(typeStr)) {
        const dataObj = act?.data && typeof act.data === 'object' ? (act.data as Record<string, unknown>) : undefined
        const actPluginId = String(dataObj?.plugin_id ?? act?.plugin_id ?? '').trim()
        if (actPluginId && actPluginId.toLowerCase() === targetIdLower) {
          const actionId = String(dataObj?.action_id ?? act?.action_id ?? '').trim()
          refs.push({
            workflow_id: wf.id,
            workflow_name: wf.name || `工作流 #${wf.id}`,
            node_id: act?.id ? String(act.id) : undefined,
            node_name: act?.name ? String(act.name) : undefined,
            action_type: actionId ? `InvokePluginAction (${actionId})` : typeStr,
          })
        }
      }
    }
  }
  return refs
}
