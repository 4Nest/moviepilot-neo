/**
 * 插件静态资产 URL 安全归一化器（阶段 D1）。
 * 严禁加载任何远程 https:// / http:// / // / javascript: / data: 入口，
 * 只允许加载宿主已安装并验签的 /api/v1/plugin/assets/<id>/... 本地静态资产，
 * 并自动附加 ?v=<version>-<sha8> 防止浏览器 HTTP 缓存命中旧版 ESM/CSS/HTML。
 */

const OFFICIAL_BUILTIN_PLUGINS = new Set(['SeedCleaner', 'EmbyUserManager'])

export type PluginAssetVersionInput =
  | string
  | {
      assetsVersion?: string | null
      version?: string | null
      sha?: string | null
    }
  | null
  | undefined

function hasUnsafeCharacters(raw: string): boolean {
  if (!raw) return false
  // 禁止反斜杠与 ASCII 控制字符
  if (raw.includes('\\') || /[\u0000-\u001f\u007f]/.test(raw)) {
    return true
  }
  return false
}

function isRemoteOrSchemeUrl(raw: string): boolean {
  return /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(raw) || raw.startsWith('//')
}

function hasPathTraversal(pathPart: string): boolean {
  const candidates = [pathPart]
  try {
    candidates.push(decodeURIComponent(pathPart))
  } catch {
    return true
  }
  for (const candidate of candidates) {
    if (candidate.includes('\\')) return true
    const segments = candidate.split('/')
    for (const seg of segments) {
      if (seg === '..') return true
    }
  }
  return false
}

function isValidPluginId(pluginId: string): boolean {
  const trimmed = (pluginId || '').trim()
  if (!trimmed) return false
  if (trimmed.includes('/') || trimmed.includes('\\') || trimmed === '.' || trimmed === '..') {
    return false
  }
  return !hasUnsafeCharacters(trimmed)
}

/**
 * 归一化版本缓存参数，输出形如 "1.2.3-a1b2c3d4" 或 "1.2.3"。
 */
export function formatPluginAssetsVersion(input?: PluginAssetVersionInput): string | undefined {
  if (!input) return undefined
  if (typeof input === 'string') {
    const trimmed = input.trim()
    return trimmed || undefined
  }
  const explicit = (input.assetsVersion || '').trim()
  if (explicit) return explicit

  const ver = (input.version || '').trim().replace(/^v/i, '')
  const sha8 = (input.sha || '').trim().slice(0, 8)
  if (ver && sha8) return `${ver}-${sha8}`
  if (ver) return ver
  if (sha8) return sha8
  return undefined
}

/**
 * 给已通过校验的本地资产 URL 追加 ?v=<assetsVersion>（若原 URL 已有 v 参数则更新）。
 */
export function appendPluginAssetVersion(url: string, versionInput?: PluginAssetVersionInput): string {
  const versionTag = formatPluginAssetsVersion(versionInput)
  if (!versionTag) return url

  const hashIdx = url.indexOf('#')
  const withoutHash = hashIdx >= 0 ? url.slice(0, hashIdx) : url
  const hashPart = hashIdx >= 0 ? url.slice(hashIdx) : ''

  const qIdx = withoutHash.indexOf('?')
  const pathname = qIdx >= 0 ? withoutHash.slice(0, qIdx) : withoutHash
  const search = qIdx >= 0 ? withoutHash.slice(qIdx + 1) : ''

  const params = new URLSearchParams(search)
  params.set('v', versionTag)
  return `${pathname}?${params.toString()}${hashPart}`
}

/**
 * 校验任意 URL 是否严格属于指定插件的本地静态资产路径 /api/v1/plugin/assets/<id>/...
 */
export function isAllowedPluginAssetUrl(pluginId: string, url?: string | null): boolean {
  if (!isValidPluginId(pluginId)) return false
  const trimmed = (url || '').trim()
  if (!trimmed || hasUnsafeCharacters(trimmed) || isRemoteOrSchemeUrl(trimmed)) {
    return false
  }
  const pathOnly = trimmed.split('#')[0].split('?')[0]
  if (!pathOnly.startsWith('/') || hasPathTraversal(pathOnly)) {
    return false
  }

  const encodedId = encodeURIComponent(pluginId)
  const expectedEncodedPrefix = `/api/v1/plugin/assets/${encodedId}/`
  const expectedRawPrefix = `/api/v1/plugin/assets/${pluginId}/`

  if (pathOnly.startsWith(expectedEncodedPrefix)) {
    return pathOnly.length > expectedEncodedPrefix.length
  }
  if (pathOnly.startsWith(expectedRawPrefix)) {
    return pathOnly.length > expectedRawPrefix.length
  }
  return false
}

/**
 * 通用本地插件资产 URL 解析：
 * - 严格拒绝 https://、http://、//、javascript:、data:、.. 路径穿越及跨插件路径；
 * - 支持相对路径（如 "ui/dist/index.mjs" / "./ui/style.css"）与同插件完整资产路径；
 * - 可选自动附加 ?v=<version>-<sha8>。
 */
export function resolvePluginAssetUrl(
  pluginId: string,
  rawPath?: string | null,
  versionInput?: PluginAssetVersionInput,
): string | undefined {
  if (!isValidPluginId(pluginId)) return undefined
  const trimmed = (rawPath || '').trim()
  if (!trimmed) return undefined
  if (hasUnsafeCharacters(trimmed) || isRemoteOrSchemeUrl(trimmed)) {
    return undefined
  }

  const encodedId = encodeURIComponent(pluginId)
  const canonicalPrefix = `/api/v1/plugin/assets/${encodedId}/`

  if (trimmed.startsWith('/')) {
    if (!isAllowedPluginAssetUrl(pluginId, trimmed)) {
      return undefined
    }
    const qIdx = trimmed.indexOf('?')
    const rawPathOnly = qIdx >= 0 ? trimmed.slice(0, qIdx) : trimmed
    const rawQuery = qIdx >= 0 ? trimmed.slice(qIdx) : ''
    const rawPrefix = `/api/v1/plugin/assets/${pluginId}/`
    const normalizedPath = rawPathOnly.startsWith(canonicalPrefix)
      ? rawPathOnly
      : `${canonicalPrefix}${rawPathOnly.slice(rawPrefix.length)}`
    return appendPluginAssetVersion(`${normalizedPath}${rawQuery}`, versionInput)
  }

  const qIdx = trimmed.indexOf('?')
  const relPathPart = (qIdx >= 0 ? trimmed.slice(0, qIdx) : trimmed).replace(/^(\.\/)+/, '').replace(/^\/+/, '')
  const rawQuery = qIdx >= 0 ? trimmed.slice(qIdx) : ''
  if (!relPathPart || hasPathTraversal(relPathPart)) {
    return undefined
  }

  return appendPluginAssetVersion(`${canonicalPrefix}${relPathPart}${rawQuery}`, versionInput)
}

/**
 * 解析插件 ESM 入口地址。
 * 彻底移除远程 https:// 加载分支；仅允许 /api/v1/plugin/assets/<id>/...。
 */
export function resolvePluginEsmUrl(
  pluginId: string,
  rawEntry?: string | null,
  versionInput?: PluginAssetVersionInput,
): string | undefined {
  const trimmed = (rawEntry || '').trim()
  if (!trimmed) {
    if (OFFICIAL_BUILTIN_PLUGINS.has(pluginId)) {
      return resolvePluginAssetUrl(pluginId, 'ui/dist/index.mjs', versionInput)
    }
    return undefined
  }
  return resolvePluginAssetUrl(pluginId, trimmed, versionInput)
}

/**
 * 解析插件 Shadow DOM 伴生样式表 URL（只允许本插件本地资产）。
 */
export function resolvePluginCssUrl(
  pluginId: string,
  rawCss?: string | null,
  versionInput?: PluginAssetVersionInput,
): string | undefined {
  return resolvePluginAssetUrl(pluginId, rawCss, versionInput)
}

/**
 * 解析 community 级插件的 sandbox iframe 入口 URL。
 * - 默认为 /api/v1/plugin/assets/<id>/ui/index.html?v=...
 * - 若显式传入非法远程 URL（如 https://...），直接返回 undefined 以触发安全拦截。
 * - 若传入合法的同插件 .mjs/.js 入口路径，自动映射到该插件的 ui/index.html。
 */
export function resolvePluginIframeUrl(
  pluginId: string,
  rawEntry?: string | null,
  versionInput?: PluginAssetVersionInput,
): string | undefined {
  if (!isValidPluginId(pluginId)) return undefined
  const trimmed = (rawEntry || '').trim()
  if (!trimmed) {
    return resolvePluginAssetUrl(pluginId, 'ui/index.html', versionInput)
  }

  const resolved = resolvePluginAssetUrl(pluginId, trimmed, versionInput)
  if (!resolved) {
    return undefined
  }

  const pathOnly = resolved.split('?')[0].toLowerCase()
  if (pathOnly.endsWith('.html') || pathOnly.endsWith('.htm')) {
    return resolved
  }

  return resolvePluginAssetUrl(pluginId, 'ui/index.html', versionInput)
}
