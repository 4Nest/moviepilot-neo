export type ThemeMode = 'dark' | 'light'

export interface HostMountContext {
  pluginId: string
  trustLevel?: 'official' | 'verified' | 'community'
  proxyBaseUrl: string
  portalRoot?: HTMLElement | null
  theme?: ThemeMode
  getTheme?: () => ThemeMode
  onThemeChange?: (cb: (theme: ThemeMode) => void) => () => void
  fetch: (subPath: string, init?: RequestInit) => Promise<Response>
  signUrl: (subPath: string) => Promise<string>
  toast?: {
    success: (title: string, description?: string) => void
    error: (title: string, description?: string) => void
    info: (title: string, description?: string) => void
    warning?: (title: string, description?: string) => void
  }
  navigate?: (to: string) => void
}

export interface HyruleBridge {
  mode: 'shadow' | 'iframe'
  pluginId: string
  proxyBaseUrl: string
  portalRoot: HTMLElement | string
  getTheme: () => ThemeMode
  onThemeChange: (cb: (theme: ThemeMode) => void) => () => void
  fetchJSON: <T = any>(subPath: string, init?: { method?: string; body?: unknown }) => Promise<T>
  uploadFile: (subPath: string, file: File, fields?: Record<string, string>) => Promise<any>
  signUrl: (subPath: string) => Promise<string>
  toast: (kind: 'success' | 'error' | 'info', msg: string) => void
  navigate: (to: string) => void
}

const BRIDGE_CHANNEL = 'mp-plugin-bridge'
const BRIDGE_VERSION = 1

function encodeBytesToBase64(bytes: Uint8Array): string {
  let bin = ''
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(bin)
}

async function buildMultipartPayload(
  file: File,
  fields?: Record<string, string>,
): Promise<{ contentType: string; bodyBase64: string }> {
  const boundary = `----HyruleFormBoundary${Date.now().toString(16)}`
  const enc = new TextEncoder()
  const parts: Uint8Array[] = []
  if (fields) {
    for (const [k, v] of Object.entries(fields)) {
      parts.push(
        enc.encode(
          `--${boundary}\r\nContent-Disposition: form-data; name="${k.replace(/"/g, '_')}"\r\n\r\n${v}\r\n`,
        ),
      )
    }
  }
  const safeName = file.name.replace(/["\r\n]/g, '_')
  const mime = file.type || 'application/octet-stream'
  parts.push(
    enc.encode(
      `--${boundary}\r\nContent-Disposition: form-data; name="file"; filename="${safeName}"\r\nContent-Type: ${mime}\r\n\r\n`,
    ),
  )
  parts.push(new Uint8Array(await file.arrayBuffer()))
  parts.push(enc.encode(`\r\n--${boundary}--\r\n`))

  const totalLen = parts.reduce((acc, p) => acc + p.byteLength, 0)
  const merged = new Uint8Array(totalLen)
  let offset = 0
  for (const p of parts) {
    merged.set(p, offset)
    offset += p.byteLength
  }
  return {
    contentType: `multipart/form-data; boundary=${boundary}`,
    bodyBase64: encodeBytesToBase64(merged),
  }
}

export function createShadowBridge(ctx: HostMountContext): HyruleBridge {
  let currentTheme: ThemeMode = (ctx.getTheme?.() ?? ctx.theme) === 'light' ? 'light' : 'dark'
  const cleanSub = (p: string) => (p.startsWith('/') ? p : `/${p}`)

  return {
    mode: 'shadow',
    pluginId: ctx.pluginId || 'HyruleSubtitleStarter',
    proxyBaseUrl: ctx.proxyBaseUrl || '/api/v1/plugin/proxy/HyruleSubtitleStarter',
    portalRoot: ctx.portalRoot || 'body',
    getTheme: () => currentTheme,
    onThemeChange: cb => {
      if (!ctx.onThemeChange) return () => {}
      return ctx.onThemeChange(t => {
        currentTheme = t
        cb(t)
      })
    },
    async fetchJSON<T = any>(subPath: string, init?: { method?: string; body?: unknown }): Promise<T> {
      const headers: Record<string, string> = {}
      let body: BodyInit | undefined
      if (init?.body !== undefined) {
        headers['Content-Type'] = 'application/json'
        body = JSON.stringify(init.body)
      }
      const res = await ctx.fetch(cleanSub(subPath), {
        method: init?.method || 'GET',
        headers,
        body,
      })
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(payload?.message || payload?.detail || `HTTP ${res.status}`)
      }
      return payload as T
    },
    async uploadFile(subPath: string, file: File, fields?: Record<string, string>) {
      const fd = new FormData()
      fd.append('file', file, file.name)
      if (fields) {
        for (const [k, v] of Object.entries(fields)) {
          fd.append(k, v)
        }
      }
      const res = await ctx.fetch(cleanSub(subPath), {
        method: 'POST',
        body: fd,
      })
      const payload = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(payload?.message || payload?.detail || `HTTP ${res.status}`)
      }
      return payload
    },
    signUrl: subPath => ctx.signUrl(cleanSub(subPath)),
    toast: (kind, msg) => {
      ctx.toast?.[kind]?.(msg)
    },
    navigate: to => {
      ctx.navigate?.(to)
    },
  }
}

export function createIframeBridge(pluginId = 'HyruleSubtitleStarter'): HyruleBridge {
  let reqSeq = 1
  let currentTheme: ThemeMode = 'dark'
  const proxyBaseUrl = `/api/v1/plugin/proxy/${encodeURIComponent(pluginId)}`
  const listeners = new Set<(theme: ThemeMode) => void>()
  const pending = new Map<string, { resolve: (v: any) => void; reject: (e: Error) => void }>()

  const onMessage = (ev: MessageEvent) => {
    const msg = ev.data
    if (!msg || typeof msg !== 'object' || msg.channel !== BRIDGE_CHANNEL) return
    if (msg.type === 'theme' && (msg.theme === 'light' || msg.theme === 'dark')) {
      currentTheme = msg.theme
      document.documentElement.setAttribute('data-theme', currentTheme)
      listeners.forEach(fn => fn(currentTheme))
      return
    }
    if (msg.type === 'response' && typeof msg.id === 'string' && pending.has(msg.id)) {
      const slot = pending.get(msg.id)!
      pending.delete(msg.id)
      if (msg.ok) {
        slot.resolve(msg.data)
      } else {
        slot.reject(new Error(msg.error || '宿主桥调用失败'))
      }
    }
  }
  window.addEventListener('message', onMessage)

  const callHost = (method: string, payload?: Record<string, unknown>) =>
    new Promise<any>((resolve, reject) => {
      const id = `req-${Date.now()}-${reqSeq++}`
      pending.set(id, { resolve, reject })
      window.parent.postMessage(
        {
          channel: BRIDGE_CHANNEL,
          version: BRIDGE_VERSION,
          type: 'request',
          id,
          method,
          payload: payload || {},
        },
        '*',
      )
    })

  // 通知宿主 iframe 已就绪，触发宿主下发当前主题
  window.parent.postMessage({ channel: BRIDGE_CHANNEL, version: BRIDGE_VERSION, type: 'ready' }, '*')

  const cleanSub = (p: string) => (p.startsWith('/') ? p : `/${p}`)

  const parseSerializedJSON = (res: any) => {
    const text = typeof res?.body === 'string' ? res.body : ''
    let parsed: any = {}
    if (text) {
      try {
        parsed = JSON.parse(text)
      } catch {
        parsed = { raw: text }
      }
    }
    if (!res?.ok || (typeof res?.status === 'number' && res.status >= 400)) {
      throw new Error(parsed?.message || parsed?.detail || `HTTP ${res?.status ?? 500}`)
    }
    return parsed
  }

  return {
    mode: 'iframe',
    pluginId,
    proxyBaseUrl,
    portalRoot: 'body',
    getTheme: () => currentTheme,
    onThemeChange: cb => {
      listeners.add(cb)
      return () => listeners.delete(cb)
    },
    async fetchJSON<T = any>(subPath: string, init?: { method?: string; body?: unknown }): Promise<T> {
      const res = await callHost('fetch', {
        path: cleanSub(subPath),
        method: init?.method || 'GET',
        headers: init?.body !== undefined ? { 'Content-Type': 'application/json' } : {},
        body: init?.body !== undefined ? JSON.stringify(init.body) : undefined,
      })
      return parseSerializedJSON(res) as T
    },
    async uploadFile(subPath: string, file: File, fields?: Record<string, string>) {
      const mp = await buildMultipartPayload(file, fields)
      const res = await callHost('fetch', {
        path: cleanSub(subPath),
        method: 'POST',
        headers: { 'Content-Type': mp.contentType },
        body: mp.bodyBase64,
        bodyEncoding: 'base64',
      })
      return parseSerializedJSON(res)
    },
    async signUrl(subPath: string) {
      const res = await callHost('signUrl', { path: cleanSub(subPath) })
      return typeof res === 'string' ? res : String(res?.url || '')
    },
    toast: (kind, msg) => {
      void callHost('toast', { level: kind, title: msg }).catch(() => {})
    },
    navigate: to => {
      void callHost('navigate', { to }).catch(() => {})
    },
  }
}

export function observeIframeHeight(rootEl: HTMLElement): () => void {
  const report = () => {
    const height = Math.max(240, Math.ceil(rootEl.scrollHeight + 16))
    window.parent.postMessage({ channel: BRIDGE_CHANNEL, version: BRIDGE_VERSION, type: 'resize', height }, '*')
  }
  const ro = new ResizeObserver(report)
  ro.observe(rootEl)
  report()
  return () => ro.disconnect()
}
