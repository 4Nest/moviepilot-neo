/**
 * PWA Service Worker 安全隔离规则：
 * API、SSE、302 重定向与 Emby/Jellyfin 媒体流路径严禁被 SW navigateFallback 拦截或离线缓存。
 */
export const PWA_NAVIGATE_FALLBACK_DENYLIST: RegExp[] = [
  /^\/api\//,
  /^\/redirect/,
  /^\/emby/,
  /^\/Videos\//,
  /^\/Items\//,
]

export const PWA_NETWORK_ONLY_PATH_RE = /^\/(api\/|redirect|emby|Videos\/|Items\/)/

/**
 * Workbox runtimeCaching 匹配函数：显式对 url.pathname 判定，
 * 避免 RegExpRoute 对完整 url.href ("http://host/api/...") 匹配时被 `^\/` 锚点误漏。
 */
export function isNetworkOnlyRequest({ url }: { url: URL }): boolean {
  return PWA_NETWORK_ONLY_PATH_RE.test(url.pathname)
}
