import { useEffect, useState } from 'react'
import { api } from '@/lib/api/client'
import type { SearchResultContext, SiteItem, SiteStatisticItem } from '@/lib/api/types'
import { normalizeSearchContext } from '@/features/search/normalizeSearch'
import { cn } from '@/design-system'

export interface ApiWriteResult {
  success?: boolean
  message?: string
  data?: Record<string, unknown>
}

export interface NormalizedAuthParamSpec {
  key: string
  label: string
  placeholder?: string
  secret?: boolean
}

export interface NormalizedAuthSiteSpec {
  site: string
  name: string
  params: NormalizedAuthParamSpec[]
}

export interface NormalizedSiteAuthStatus {
  authenticated: boolean
  auth_level: number
  primary_site?: string
  backup_site?: string
  in_grace_period?: boolean
  grace_until?: string
  last_verified_at?: string
  available_sites: NormalizedAuthSiteSpec[]
}

export interface DownloaderClientOption {
  name: string
  type?: string
  default?: boolean
}

export type SiteStatusFilter = 'all' | 'active' | 'inactive' | 'connected' | 'slow' | 'failed' | 'unknown'
export type SiteTypeFilter = 'all' | 'private' | 'public'
export type SiteViewMode = 'card' | 'table'

export type SiteFormDraft = Partial<SiteItem> & {
  token?: string
  render?: boolean | number
  timeout?: number
  note?: Record<string, unknown> | string | null
}

export const SITE_STATUS_FILTER_OPTIONS: Array<{ value: SiteStatusFilter; label: string }> = [
  { value: 'all', label: '全部状态' },
  { value: 'active', label: '已启用' },
  { value: 'inactive', label: '已停用' },
  { value: 'connected', label: '连接正常' },
  { value: 'slow', label: '响应较慢' },
  { value: 'failed', label: '连接失败' },
  { value: 'unknown', label: '状态未知' },
]

export function getConnectionStatusLabel(status: 'connected' | 'slow' | 'failed' | 'unknown'): string {
  switch (status) {
    case 'connected':
      return '正常'
    case 'slow':
      return '较慢'
    case 'failed':
      return '失败'
    default:
      return '未测'
  }
}

/**
 * 脱敏导出时清洗 RSS 地址：剥离查询参数（含 passkey/key/token）、用户信息与 hash；
 * 若路径段中内嵌疑似 passkey/token 凭据或无法解析为合法 URL，则直接置空防泄。
 */
export function sanitizeRssUrlForExport(raw?: string): string {
  const trimmed = (raw || '').trim()
  if (!trimmed) return ''
  try {
    const u = new URL(trimmed)
    const segments = u.pathname.split('/').filter(Boolean)
    const hasSecretSegment = segments.some(
      seg =>
        /^(?:passkey|secret|token|apikey|api_key)$/i.test(seg) ||
        /^[0-9a-f]{24,}$/i.test(seg) ||
        /^[A-Za-z0-9_-]{32,}$/.test(seg),
    )
    if (hasSecretSegment) return ''
    u.username = ''
    u.password = ''
    u.search = ''
    u.hash = ''
    return u.toString()
  } catch {
    return ''
  }
}

/**
 * 单站资源列表稳定内容指纹：替代易随筛选/排序漂移的数组下标。
 */
export function getSiteResourceItemKey(ctx: SearchResultContext): string {
  const t = ctx.torrent_info
  return t.enclosure || t.page_url || `${t.title || ''}::${t.size ?? 0}::${t.pubdate || ''}`
}

export function extractAuthParams(rawParams: unknown): NormalizedAuthParamSpec[] {
  if (Array.isArray(rawParams)) {
    return rawParams
      .filter((p): p is Record<string, unknown> => Boolean(p && typeof p === 'object'))
      .map(p => ({
        key: String(p.key || p.name || '').trim(),
        label: String(p.label || p.name || p.key || '').trim(),
        placeholder: typeof p.placeholder === 'string' ? p.placeholder : undefined,
        secret: Boolean(p.secret || p.type === 'password'),
      }))
      .filter(p => p.key)
  }
  if (rawParams && typeof rawParams === 'object') {
    return Object.entries(rawParams as Record<string, unknown>)
      .map(([k, v]) => {
        const obj = v && typeof v === 'object' ? (v as Record<string, unknown>) : {}
        return {
          key: k,
          label: String(obj.name || obj.label || k),
          placeholder: typeof obj.placeholder === 'string' ? obj.placeholder : undefined,
          secret: Boolean(obj.secret || obj.type === 'password' || /pass|token|key|cookie/i.test(k)),
        }
      })
      .filter(p => p.key)
  }
  return []
}

export function normalizeSiteAuthStatus(raw: unknown): NormalizedSiteAuthStatus {
  const obj = raw && typeof raw === 'object' ? (raw as Record<string, any>) : {}
  const st = obj.status && typeof obj.status === 'object' ? (obj.status as Record<string, any>) : {}

  const sitesMap: Record<string, any> =
    obj.sites && typeof obj.sites === 'object' && !Array.isArray(obj.sites) ? obj.sites : {}
  const specByKey = new Map<string, NormalizedAuthSiteSpec>()

  for (const [k, v] of Object.entries(sitesMap)) {
    const rec = v && typeof v === 'object' ? (v as Record<string, any>) : {}
    specByKey.set(k, {
      site: k,
      name: String(rec.name || rec.label || k),
      params: extractAuthParams(rec.params),
    })
  }

  const rawAvail = Array.isArray(obj.available_sites)
    ? obj.available_sites
    : Array.isArray(obj.sites)
      ? obj.sites
      : []

  for (const entry of rawAvail) {
    if (!entry || typeof entry !== 'object') continue
    const rec = entry as Record<string, any>
    const key = String(rec.site || rec.key || '').trim()
    if (!key) continue
    const existing = specByKey.get(key)
    const params = extractAuthParams(rec.params)
    specByKey.set(key, {
      site: key,
      name: String(rec.name || rec.label || existing?.name || key),
      params: params.length > 0 ? params : existing?.params || [],
    })
  }

  return {
    authenticated: Boolean(obj.authenticated ?? st.authenticated),
    auth_level: Number(obj.auth_level ?? st.auth_level ?? 1) || 1,
    primary_site: String(obj.primary_site ?? st.primary_site ?? '') || undefined,
    backup_site: String(obj.backup_site ?? st.backup_site ?? '') || undefined,
    in_grace_period: Boolean(obj.in_grace_period ?? obj.in_grace_mode ?? st.in_grace_mode),
    grace_until: (obj.grace_until ?? st.grace_until) || undefined,
    last_verified_at: (obj.last_verified_at ?? st.last_verified_at) || undefined,
    available_sites: Array.from(specByKey.values()),
  }
}

export function parseSiteNote(site?: Partial<SiteItem> | SiteFormDraft | null): Record<string, unknown> {
  const note = (site as { note?: unknown } | null)?.note
  if (!note) return {}
  if (typeof note === 'string') {
    try {
      const parsed = JSON.parse(note) as unknown
      return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : {}
    } catch {
      return {}
    }
  }
  if (typeof note === 'object' && !Array.isArray(note)) {
    return { ...(note as Record<string, unknown>) }
  }
  return {}
}

export function readCookieCloudBlacklist(site?: Partial<SiteItem> | SiteFormDraft | null): boolean {
  return Boolean(parseSiteNote(site).cookiecloud_blacklist)
}

export function readSentinelAlert(site?: Partial<SiteItem> | SiteFormDraft | null): boolean {
  const note = parseSiteNote(site)
  return note.sentinel_alert === undefined ? true : Boolean(note.sentinel_alert)
}

export function getApiFailureMessage(res: unknown, fallback: string): string | null {
  if (res && typeof res === 'object' && (res as ApiWriteResult).success === false) {
    const msg = (res as ApiWriteResult).message
    return typeof msg === 'string' && msg.trim() ? msg.trim() : fallback
  }
  return null
}

export function normalizeSiteResourceItem(raw: unknown, siteName: string): SearchResultContext {
  const rec = raw && typeof raw === 'object' ? (raw as Record<string, unknown>) : {}
  const ctx =
    'torrent_info' in rec
      ? normalizeSearchContext(rec)
      : normalizeSearchContext({
          torrent_info: rec,
          meta_info: { title: typeof rec.title === 'string' ? rec.title : '' },
          media_info: {},
        })
  if (!ctx.torrent_info.site_name) {
    ctx.torrent_info = { ...ctx.torrent_info, site_name: siteName }
  }
  return ctx
}

export function getConnectionStatus(stat?: SiteStatisticItem): 'connected' | 'slow' | 'failed' | 'unknown' {
  if (!stat) return 'unknown'
  if (stat.circuit_open || stat.lst_state === 1) return 'failed'
  if (stat.lst_state === 0 && typeof stat.seconds === 'number' && stat.seconds > 0) {
    return stat.seconds >= 5 ? 'slow' : 'connected'
  }
  if ((stat.fail || 0) > 0 && (stat.success || 0) === 0) return 'failed'
  if ((stat.success || 0) > 0) return typeof stat.seconds === 'number' && stat.seconds >= 5 ? 'slow' : 'connected'
  return 'unknown'
}

export function formatRatio(ratio?: number): string {
  if (typeof ratio !== 'number' || !Number.isFinite(ratio)) return '—'
  if (ratio >= 100) return ratio.toFixed(0)
  return ratio.toFixed(2)
}

export function formatSiteLatency(seconds?: number): string {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds <= 0) return ''
  if (seconds < 1) return `${Math.round(seconds * 1000)}ms`
  return `${seconds.toFixed(1)}s`
}

// 站点真实图标模块级缓存与并发去重
const siteIconCache = new Map<number, string>()
const siteIconInflight = new Map<number, Promise<string>>()

export async function fetchSiteIconDataUri(siteId: number): Promise<string> {
  if (siteIconCache.has(siteId)) {
    return siteIconCache.get(siteId) || ''
  }
  const existing = siteIconInflight.get(siteId)
  if (existing) return existing

  const task = (async () => {
    try {
      const res = await api.get<{ success?: boolean; data?: { icon?: string }; icon?: string }>(`site/icon/${siteId}`)
      const icon =
        typeof res?.data?.icon === 'string'
          ? res.data.icon.trim()
          : typeof res?.icon === 'string'
            ? res.icon.trim()
            : ''
      siteIconCache.set(siteId, icon)
      return icon
    } catch {
      siteIconCache.set(siteId, '')
      return ''
    } finally {
      siteIconInflight.delete(siteId)
    }
  })()

  siteIconInflight.set(siteId, task)
  return task
}

export function SiteFavicon({
  site,
  size = 'md',
  className,
}: {
  site: SiteItem
  size?: 'sm' | 'md'
  className?: string
}) {
  const [iconSrc, setIconSrc] = useState<string>(() => (site.id ? siteIconCache.get(site.id) || '' : ''))
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    setFailed(false)
    if (!site.id) {
      setIconSrc('')
      return
    }
    if (siteIconCache.has(site.id)) {
      setIconSrc(siteIconCache.get(site.id) || '')
      return
    }
    let cancelled = false
    void fetchSiteIconDataUri(site.id).then(uri => {
      if (!cancelled) setIconSrc(uri)
    })
    return () => {
      cancelled = true
    }
  }, [site.id])

  const initial = (site.name || site.domain || 'S').trim().slice(0, 1).toUpperCase()
  const boxCls = size === 'sm' ? 'h-7 w-7 rounded-lg p-1 text-xs' : 'h-9 w-9 rounded-[9px] p-1 text-sm'

  return (
    <div
      className={cn(
        boxCls,
        'bg-[var(--tile-bg)] border border-[var(--mp-hairline)] flex items-center justify-center shrink-0 overflow-hidden',
        className,
      )}
    >
      {iconSrc && !failed ? (
        <img
          src={iconSrc}
          alt={site.name}
          loading="lazy"
          onError={() => setFailed(true)}
          className="h-full w-full object-contain"
        />
      ) : (
        <span className="font-semibold text-[var(--fg-secondary)] select-none">{initial}</span>
      )}
    </div>
  )
}
