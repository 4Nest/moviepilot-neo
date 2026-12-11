import React from 'react'
import ReactDOM from 'react-dom'
import * as ReactQuery from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  ArrowUpRight,
  Calendar,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Cloud,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  Eye,
  File,
  Film,
  Filter,
  FlaskConical,
  Folder,
  Globe,
  HardDrive,
  Info,
  KeyRound,
  Lock,
  Pause,
  Play,
  Plus,
  Power,
  Puzzle,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  Search,
  Settings,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  Upload,
  User,
  UserPlus,
  Users,
  Workflow,
  X,
  XCircle,
  Zap,
} from 'lucide-react'
import * as DesignSystem from '@/design-system'
import { api } from '@/lib/api/client'
import { createFetchSSE } from '@/lib/api/sse'
import { useAuthStore } from '@/stores/authStore'
import { useUIStore, type ThemeMode } from '@/stores/uiStore'

export const pluginIconRegistry = {
  Activity,
  AlertTriangle,
  ArrowLeft,
  ArrowUpRight,
  Calendar,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Cloud,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  Eye,
  File,
  Film,
  Filter,
  FlaskConical,
  Folder,
  Globe,
  HardDrive,
  Info,
  KeyRound,
  Lock,
  Pause,
  Play,
  Plus,
  Power,
  Puzzle,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  Search,
  Settings,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  Upload,
  User,
  UserPlus,
  Users,
  Workflow,
  X,
  XCircle,
  Zap,
}

export interface MPPluginSDK {
  version: string
  React: typeof React
  ReactDOM: typeof ReactDOM
  ReactQuery: typeof ReactQuery
  lucide: typeof pluginIconRegistry
  ui: typeof DesignSystem
  api: typeof api
  createFetchSSE: typeof createFetchSSE
  toast: typeof DesignSystem.toast
  openLogModal: (opts?: { scope?: string; traceId?: string; search?: string }) => void
}

export type PluginTrustLevel = 'official' | 'verified' | 'community'
export type PluginTheme = ThemeMode

export interface PluginToastApi {
  success: (title: string, description?: string) => void
  info: (title: string, description?: string) => void
  warning: (title: string, description?: string) => void
  error: (title: string, description?: string) => void
}

/**
 * 阶段 D1 标准插件挂载上下文（Shadow DOM 的 mount(container, ctx) 与 community iframe postMessage 桥共用同一契约）。
 */
export interface PluginMountContext {
  pluginId: string
  trustLevel: PluginTrustLevel
  portalRoot: HTMLElement | null
  proxyBaseUrl: string
  fetch: (input: string, init?: RequestInit) => Promise<Response>
  signUrl: (path: string) => Promise<string>
  toast: PluginToastApi
  navigate: (to: string) => void
  readonly theme: PluginTheme
  getTheme: () => PluginTheme
  onThemeChange: (listener: (theme: PluginTheme) => void) => () => void
  openLogModal: (opts?: { traceId?: string; search?: string }) => void
}

export const MP_PLUGIN_BRIDGE_CHANNEL = 'mp-plugin-bridge'
export const MP_PLUGIN_BRIDGE_VERSION = 1

export type PluginBridgeMethod = 'fetch' | 'signUrl' | 'toast' | 'navigate' | 'getTheme' | 'openLogModal'

export interface PluginBridgeRequestMessage {
  channel: typeof MP_PLUGIN_BRIDGE_CHANNEL
  version?: number
  type: 'request'
  id: string
  method: PluginBridgeMethod
  payload?: Record<string, unknown>
}

export interface PluginBridgeResponseMessage {
  channel: typeof MP_PLUGIN_BRIDGE_CHANNEL
  version: number
  type: 'response'
  id: string
  ok: boolean
  data?: unknown
  error?: string
}

export interface PluginBridgeResizeMessage {
  channel: typeof MP_PLUGIN_BRIDGE_CHANNEL
  version?: number
  type: 'resize'
  height: number
}

export interface PluginBridgeReadyMessage {
  channel: typeof MP_PLUGIN_BRIDGE_CHANNEL
  version?: number
  type: 'ready'
}

export interface PluginBridgeThemeMessage {
  channel: typeof MP_PLUGIN_BRIDGE_CHANNEL
  version: number
  type: 'theme'
  theme: PluginTheme
}

export interface SerializedBridgeFetchResponse {
  status: number
  statusText: string
  ok: boolean
  headers: Record<string, string>
  body: string
  bodyEncoding: 'text' | 'base64'
}

declare global {
  interface Window {
    __MP_PLUGIN_SDK__?: MPPluginSDK
    MoviePilotAPI?: typeof api
  }
}

/**
 * Host Singleton Bridge：保留给 official 官方插件旧 React 直挂协议使用，保持 100% 向下兼容。
 */
export function initHostPluginSDK(): MPPluginSDK {
  if (typeof window === 'undefined') {
    return buildSDK()
  }
  if (!window.__MP_PLUGIN_SDK__) {
    window.__MP_PLUGIN_SDK__ = buildSDK()
  }
  if (!window.MoviePilotAPI) {
    window.MoviePilotAPI = api
  }
  return window.__MP_PLUGIN_SDK__
}

function buildSDK(): MPPluginSDK {
  return {
    version: '2.0.0',
    React,
    ReactDOM,
    ReactQuery,
    lucide: pluginIconRegistry,
    ui: DesignSystem,
    api,
    createFetchSSE,
    toast: DesignSystem.toast,
    openLogModal: opts => useUIStore.getState().openLogModal(opts),
  }
}

export function getPluginProxyBaseUrl(pluginId: string): string {
  return `/api/v1/plugin/proxy/${encodeURIComponent(pluginId)}`
}

/**
 * 将插件发起的相对路径或完整 proxy 路径严格约束在本插件 /api/v1/plugin/proxy/<id> 范围内。
 * 拒绝任何外站 URL、跨插件路径或 .. 路径穿越。
 */
export function resolveScopedProxyUrl(pluginId: string, input: string): string {
  const trimmed = (input || '').trim()
  if (!trimmed) {
    throw new Error('插件请求路径不能为空')
  }
  if (/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmed) || trimmed.startsWith('//') || trimmed.includes('\\')) {
    throw new Error(`插件请求越界：禁止访问外部或非代理地址 (${trimmed})`)
  }

  const proxyBase = getPluginProxyBaseUrl(pluginId)
  const rawProxyBase = `/api/v1/plugin/proxy/${pluginId}`

  let candidate: string
  if (trimmed === proxyBase || trimmed.startsWith(`${proxyBase}/`) || trimmed.startsWith(`${proxyBase}?`)) {
    candidate = trimmed
  } else if (
    trimmed === rawProxyBase ||
    trimmed.startsWith(`${rawProxyBase}/`) ||
    trimmed.startsWith(`${rawProxyBase}?`)
  ) {
    candidate = `${proxyBase}${trimmed.slice(rawProxyBase.length)}`
  } else if (trimmed.startsWith('/api/')) {
    throw new Error(`插件请求越界：仅允许访问本插件代理前缀 ${proxyBase}`)
  } else {
    const rel = trimmed.replace(/^\/+/, '')
    candidate = `${proxyBase}/${rel}`
  }

  const parsed = new URL(candidate, 'http://mp-plugin-scope.invalid')
  if (parsed.origin !== 'http://mp-plugin-scope.invalid') {
    throw new Error('插件请求越界：非法目标源')
  }
  if (parsed.pathname !== proxyBase && !parsed.pathname.startsWith(`${proxyBase}/`)) {
    throw new Error(`插件请求越界：路径规范化后逃逸出代理前缀 ${proxyBase}`)
  }

  return `${parsed.pathname}${parsed.search}`
}

/**
 * 构造限定在 /api/v1/plugin/proxy/<id> 前缀内的受限 fetch。
 * 自动附带当前宿主会话令牌，并清除插件试图伪造的 X-MP-* 头。
 */
export function createScopedPluginFetch(pluginId: string): (input: string, init?: RequestInit) => Promise<Response> {
  return async (input: string, init?: RequestInit) => {
    const scopedUrl = resolveScopedProxyUrl(pluginId, input)
    const headers = new Headers(init?.headers)
    // 防御性清洗插件侧伪造的宿主身份头
    for (const key of Array.from(headers.keys())) {
      if (key.toLowerCase().startsWith('x-mp-')) {
        headers.delete(key)
      }
    }
    const token = useAuthStore.getState().token
    if (token) {
      headers.set('Authorization', `Bearer ${token}`)
    }
    return fetch(scopedUrl, {
      ...init,
      headers,
      credentials: 'same-origin',
    })
  }
}

/**
 * 调用宿主 POST /api/v1/plugin/proxy-sign 签发 60s 短时代理访问 URL（用于 <img>、文件下载等无法附带 Bearer 头的场景）。
 */
export async function requestPluginProxySign(pluginId: string, rawPath: string): Promise<string> {
  const scopedUrl = resolveScopedProxyUrl(pluginId, rawPath)
  const proxyBase = getPluginProxyBaseUrl(pluginId)
  const relWithQuery = scopedUrl.slice(proxyBase.length).replace(/^\/+/, '')

  const res = await api.post<Record<string, unknown>>('plugin/proxy-sign', {
    plugin_id: pluginId,
    path: relWithQuery,
  })
  const payload = (res && typeof res === 'object' && 'data' in res && res.data && typeof res.data === 'object'
    ? (res.data as Record<string, unknown>)
    : res) as Record<string, unknown> | null

  if (payload && typeof payload.url === 'string' && payload.url.trim()) {
    return payload.url.trim()
  }
  if (payload && typeof payload.signed_url === 'string' && payload.signed_url.trim()) {
    return payload.signed_url.trim()
  }
  if (payload && typeof payload.sig === 'string' && payload.sig.trim()) {
    const sep = scopedUrl.includes('?') ? '&' : '?'
    return `${scopedUrl}${sep}sig=${encodeURIComponent(payload.sig.trim())}`
  }
  throw new Error('宿主未返回有效的代理签名 URL')
}

function safeNavigate(to: string, routerNavigate?: (path: string) => void) {
  const target = (to || '').trim()
  if (!target.startsWith('/') || target.startsWith('//')) {
    throw new Error('插件仅允许跳转到站内相对路径')
  }
  if (routerNavigate) {
    routerNavigate(target)
    return
  }
  if (typeof window !== 'undefined') {
    window.history.pushState({}, '', target)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }
}

export interface ManagedPluginMountContext {
  ctx: PluginMountContext
  dispose: () => void
}

/**
 * 构建阶段 D1 的标准插件上下文对象（支持 Shadow DOM 与 iframe postMessage 桥）。
 */
export function createPluginMountContext(opts: {
  pluginId: string
  trustLevel: PluginTrustLevel
  portalRoot: HTMLElement | null
  navigate?: (to: string) => void
}): ManagedPluginMountContext {
  const { pluginId, trustLevel, portalRoot, navigate: routerNavigate } = opts
  const proxyBaseUrl = getPluginProxyBaseUrl(pluginId)
  const scopedFetch = createScopedPluginFetch(pluginId)
  const unsubscribers = new Set<() => void>()

  const ctx: PluginMountContext = {
    pluginId,
    trustLevel,
    portalRoot,
    proxyBaseUrl,
    fetch: scopedFetch,
    signUrl: (path: string) => requestPluginProxySign(pluginId, path),
    toast: {
      success: (title, description) => DesignSystem.toast.success(title, description),
      info: (title, description) => DesignSystem.toast.info(title, description),
      warning: (title, description) => DesignSystem.toast.warning(title, description),
      error: (title, description) => DesignSystem.toast.error(title, description),
    },
    navigate: (to: string) => safeNavigate(to, routerNavigate),
    get theme(): PluginTheme {
      return useUIStore.getState().theme
    },
    getTheme: () => useUIStore.getState().theme,
    onThemeChange: listener => {
      let lastTheme = useUIStore.getState().theme
      const unsub = useUIStore.subscribe(state => {
        if (state.theme !== lastTheme) {
          lastTheme = state.theme
          listener(state.theme)
        }
      })
      const wrapped = () => {
        unsub()
        unsubscribers.delete(wrapped)
      }
      unsubscribers.add(wrapped)
      return wrapped
    },
    openLogModal: logOpts => {
      useUIStore.getState().openLogModal({
        scope: `plugin:${pluginId}`,
        traceId: logOpts?.traceId,
        search: logOpts?.search,
      })
    },
  }

  return {
    ctx,
    dispose: () => {
      for (const unsub of Array.from(unsubscribers)) {
        unsub()
      }
      unsubscribers.clear()
    },
  }
}

function decodeBase64ToBytes(b64: string): Uint8Array {
  const bin = atob(b64)
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i += 1) {
    out[i] = bin.charCodeAt(i)
  }
  return out
}

function encodeBytesToBase64(bytes: Uint8Array): string {
  let bin = ''
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(bin)
}

function isTextualContentType(contentType: string): boolean {
  const lower = contentType.toLowerCase()
  return (
    !lower ||
    lower.startsWith('text/') ||
    lower.includes('application/json') ||
    lower.includes('application/xml') ||
    lower.includes('application/javascript') ||
    lower.includes('+json') ||
    lower.includes('+xml')
  )
}

function clampIframeHeight(height: number): number {
  return Math.max(200, Math.min(4096, Math.ceil(height)))
}

/**
 * 为 community 级沙箱 iframe 挂载 postMessage 受限能力桥。
 * 严格校验 event.source === iframe.contentWindow，确保令牌绝不暴露给沙箱。
 */
export function attachCommunityIframeBridge(
  iframe: HTMLIFrameElement,
  ctx: PluginMountContext,
  options: {
    onResize?: (height: number) => void
  } = {},
): () => void {
  const postToIframe = (msg: PluginBridgeResponseMessage | PluginBridgeThemeMessage) => {
    try {
      // 无 allow-same-origin 的 sandbox iframe origin 为 "null"，由发送侧绑定到特定 iframe.contentWindow
      iframe.contentWindow?.postMessage(msg, '*')
    } catch {
      // iframe 已被移除时忽略
    }
  }

  const pushTheme = (theme: PluginTheme) => {
    postToIframe({
      channel: MP_PLUGIN_BRIDGE_CHANNEL,
      version: MP_PLUGIN_BRIDGE_VERSION,
      type: 'theme',
      theme,
    })
  }

  const unsubTheme = ctx.onThemeChange(pushTheme)

  const handleMessage = async (event: MessageEvent) => {
    if (!iframe.contentWindow || event.source !== iframe.contentWindow) {
      return
    }
    const raw = event.data
    if (!raw || typeof raw !== 'object' || (raw as { channel?: unknown }).channel !== MP_PLUGIN_BRIDGE_CHANNEL) {
      return
    }

    const msg = raw as PluginBridgeRequestMessage | PluginBridgeResizeMessage | PluginBridgeReadyMessage

    if (msg.type === 'ready') {
      pushTheme(ctx.getTheme())
      return
    }

    if (msg.type === 'resize') {
      if (typeof msg.height === 'number' && Number.isFinite(msg.height) && msg.height > 0) {
        options.onResize?.(clampIframeHeight(msg.height))
      }
      return
    }

    if (msg.type !== 'request' || typeof msg.id !== 'string') {
      return
    }

    const reply = (ok: boolean, data?: unknown, error?: string) => {
      postToIframe({
        channel: MP_PLUGIN_BRIDGE_CHANNEL,
        version: MP_PLUGIN_BRIDGE_VERSION,
        type: 'response',
        id: msg.id,
        ok,
        data,
        error,
      })
    }

    try {
      const payload = (msg.payload || {}) as Record<string, unknown>
      switch (msg.method) {
        case 'fetch': {
          const target = typeof payload.path === 'string' ? payload.path : typeof payload.url === 'string' ? payload.url : ''
          const method = typeof payload.method === 'string' ? payload.method.toUpperCase() : 'GET'
          const headersObj =
            payload.headers && typeof payload.headers === 'object' ? (payload.headers as Record<string, string>) : undefined

          let reqBody: BodyInit | undefined
          if (payload.body !== undefined && payload.body !== null && method !== 'GET' && method !== 'HEAD') {
            if (payload.bodyEncoding === 'base64' && typeof payload.body === 'string') {
              const bytes = decodeBase64ToBytes(payload.body)
              reqBody = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer
            } else if (typeof payload.body === 'string') {
              reqBody = payload.body
            } else {
              reqBody = JSON.stringify(payload.body)
            }
          }

          const res = await ctx.fetch(target, {
            method,
            headers: headersObj,
            body: reqBody,
          })

          const resHeaders: Record<string, string> = {}
          res.headers.forEach((v, k) => {
            resHeaders[k] = v
          })
          const contentType = res.headers.get('content-type') || ''
          let serialized: SerializedBridgeFetchResponse
          if (isTextualContentType(contentType)) {
            serialized = {
              status: res.status,
              statusText: res.statusText,
              ok: res.ok,
              headers: resHeaders,
              body: await res.text(),
              bodyEncoding: 'text',
            }
          } else {
            const buf = new Uint8Array(await res.arrayBuffer())
            serialized = {
              status: res.status,
              statusText: res.statusText,
              ok: res.ok,
              headers: resHeaders,
              body: encodeBytesToBase64(buf),
              bodyEncoding: 'base64',
            }
          }
          reply(true, serialized)
          return
        }

        case 'signUrl': {
          const path = typeof payload.path === 'string' ? payload.path : ''
          const signedUrl = await ctx.signUrl(path)
          reply(true, { url: signedUrl })
          return
        }

        case 'toast': {
          const level = typeof payload.level === 'string' ? payload.level : 'info'
          const title = typeof payload.title === 'string' ? payload.title : ''
          const description = typeof payload.description === 'string' ? payload.description : undefined
          if (!title) {
            reply(false, undefined, 'toast title 不能为空')
            return
          }
          if (level === 'success') ctx.toast.success(title, description)
          else if (level === 'warning') ctx.toast.warning(title, description)
          else if (level === 'error') ctx.toast.error(title, description)
          else ctx.toast.info(title, description)
          reply(true, { shown: true })
          return
        }

        case 'navigate': {
          const to = typeof payload.to === 'string' ? payload.to : ''
          ctx.navigate(to)
          reply(true, { navigated: true })
          return
        }

        case 'getTheme': {
          reply(true, { theme: ctx.getTheme() })
          return
        }

        case 'openLogModal': {
          ctx.openLogModal({
            traceId: typeof payload.traceId === 'string' ? payload.traceId : undefined,
            search: typeof payload.search === 'string' ? payload.search : undefined,
          })
          reply(true, { opened: true })
          return
        }

        default: {
          reply(false, undefined, `不支持的插件桥方法: ${String(msg.method)}`)
        }
      }
    } catch (err) {
      reply(false, undefined, err instanceof Error ? err.message : String(err))
    }
  }

  const handleLoad = () => {
    pushTheme(ctx.getTheme())
  }

  window.addEventListener('message', handleMessage)
  iframe.addEventListener('load', handleLoad)

  return () => {
    window.removeEventListener('message', handleMessage)
    iframe.removeEventListener('load', handleLoad)
    unsubTheme()
  }
}
