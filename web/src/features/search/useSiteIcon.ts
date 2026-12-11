import { useEffect, useState } from 'react'
import { api } from '@/lib/api/client'

interface CachedSiteIconEntry {
  icon: string | null
  fallback: boolean
}

const siteIconMemoryCache = new Map<number, CachedSiteIconEntry>()
const siteIconInFlight = new Map<number, Promise<CachedSiteIconEntry>>()

/**
 * 清理站点图标内存缓存（供单测或站点图标强制刷新使用）。
 */
export function clearSiteIconCache(siteId?: number): void {
  if (typeof siteId === 'number') {
    siteIconMemoryCache.delete(siteId)
    siteIconInFlight.delete(siteId)
    return
  }
  siteIconMemoryCache.clear()
  siteIconInFlight.clear()
}

function fetchSiteIconOnce(siteId: number): Promise<CachedSiteIconEntry> {
  const cached = siteIconMemoryCache.get(siteId)
  if (cached) return Promise.resolve(cached)

  const existing = siteIconInFlight.get(siteId)
  if (existing) return existing

  const req = api
    .get<{ success?: boolean; data?: { icon?: string; fallback?: boolean } }>(
      `site/icon/${siteId}`,
      { format: 'json' },
    )
    .then(res => {
      const iconRaw =
        res && typeof res === 'object' && res.data && typeof res.data.icon === 'string'
          ? res.data.icon.trim()
          : ''
      const entry: CachedSiteIconEntry = {
        icon: iconRaw || null,
        fallback: Boolean(res && typeof res === 'object' && res.data?.fallback),
      }
      siteIconMemoryCache.set(siteId, entry)
      return entry
    })
    .catch(() => {
      const entry: CachedSiteIconEntry = { icon: null, fallback: true }
      siteIconMemoryCache.set(siteId, entry)
      return entry
    })
    .finally(() => {
      siteIconInFlight.delete(siteId)
    })

  siteIconInFlight.set(siteId, req)
  return req
}

/**
 * 带进程级内存缓存与并发去重的站点真实图标加载 Hook：
 * 命中 `/api/v1/site/icon/{id}` 返回 dataURI（自动携 Bearer token），加载中/无 ID/失败优雅回退 null。
 */
export function useSiteIcon(siteId?: number | null): {
  iconUrl: string | null
  loading: boolean
  isFallback: boolean
} {
  const validId = typeof siteId === 'number' && Number.isInteger(siteId) && siteId > 0 ? siteId : null
  const initial = validId ? siteIconMemoryCache.get(validId) ?? null : null

  const [entry, setEntry] = useState<CachedSiteIconEntry | null>(initial)
  const [loading, setLoading] = useState<boolean>(Boolean(validId && !initial))

  useEffect(() => {
    if (!validId) {
      setEntry(null)
      setLoading(false)
      return
    }
    const hit = siteIconMemoryCache.get(validId)
    if (hit) {
      setEntry(hit)
      setLoading(false)
      return
    }
    let cancelled = false
    setLoading(true)
    void fetchSiteIconOnce(validId).then(result => {
      if (cancelled) return
      setEntry(result)
      setLoading(false)
    })
    return () => {
      cancelled = true
    }
  }, [validId])

  return {
    iconUrl: entry?.icon ?? null,
    loading,
    isFallback: entry?.fallback ?? true,
  }
}
