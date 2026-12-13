const DOUBAN_IMG_HOST_RE = /^https?:\/\/[^/]*doubanio\.com\//i
const CLOUD115_AVATAR_HOST_RE = /^https?:\/\/[^/]*(?:\.115\.com|\.115cdn\.net)\//i

/**
 * 解析 115 网盘账号头像 URL：
 * - `*.115.com` / `*.115cdn.net` 域名经由后端 `/api/v1/cloud/115/avatar` 智能代理与 6h 缓存返回，
 *   避免局域网 DNS 解析到失效 CDN 节点导致头像黑圈超时；
 * - 其余站内或测试地址原样透传。
 */
export function resolveCloud115AvatarUrl(raw?: string | null): string | undefined {
  if (typeof raw !== 'string') return undefined
  const trimmed = raw.trim()
  if (!trimmed) return undefined
  if (CLOUD115_AVATAR_HOST_RE.test(trimmed)) {
    return `/api/v1/cloud/115/avatar?src=${encodeURIComponent(trimmed)}`
  }
  return trimmed
}

/**
 * 统一解析影视海报、剧照与演职员头像 URL：
 * - 豆瓣 `*.doubanio.com` 域名统一走后端 `/api/v1/system/img/0` 防盗链代理；
 * - TMDB 相对路径 `/xxx.jpg` 自动补齐指定尺寸前缀；
 * - 其余合法 http(s) / 站内 `/api/` 路径原样透传。
 */
export function resolveMediaImageUrl(
  raw?: string | null,
  tmdbSize: 'w185' | 'w342' | 'w500' | 'w780' | 'original' = 'w500',
): string | undefined {
  if (typeof raw !== 'string') return undefined
  const trimmed = raw.trim()
  if (!trimmed) return undefined
  if (DOUBAN_IMG_HOST_RE.test(trimmed)) {
    return `/api/v1/system/img/0?imgurl=${encodeURIComponent(trimmed)}`
  }
  if (trimmed.startsWith('http://') || trimmed.startsWith('https://') || trimmed.startsWith('/api/')) {
    return trimmed
  }
  if (trimmed.startsWith('/')) {
    return `https://image.tmdb.org/t/p/${tmdbSize}${trimmed}`
  }
  return trimmed
}

/**
 * 判断字符串是否为后端榜单/搜索内部英文标识（如 `discover`、`movie_hot`、`tv_hot`、`trending`），
 * 防止内部枚举直接渲染到面向用户的中文海报卡片上。
 */
const INTERNAL_CATEGORY_SLUGS = new Set([
  'discover',
  'popular',
  'trending',
  'top_rated',
  'showing',
  'search',
  'calendar',
  'latest',
  'season',
  'anime',
  'movie',
  'tv',
  'movies',
  'tvs',
  'movie_hot',
  'tv_hot',
  'movie_showing',
  'movie_top250',
  'movie_latest',
  'tv_latest',
  'tv_domestic',
  'tv_american',
  'tv_japanese',
  'tv_korean',
  'tv_animation',
  'hot_movie',
  'hot_tv',
])

export function isInternalCategorySlug(raw?: string | null): boolean {
  if (!raw) return true
  const s = raw.trim().toLowerCase()
  if (!s) return true
  if (INTERNAL_CATEGORY_SLUGS.has(s)) return true
  // 纯 ASCII 小写字母 + 下划线/短横线且含下划线的标识符（如 movie_hot_gaia、tmdb_movies）一律视为内部 key
  if (/^[a-z0-9]+_[a-z0-9_]+$/.test(s)) return true
  return false
}
