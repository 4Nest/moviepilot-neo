import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useInRouterContext, useNavigate } from 'react-router-dom'
import { AlertTriangle, RefreshCw, ScrollText, ShieldAlert, ShieldCheck } from 'lucide-react'
import { Button, InlineNote, Skeleton, Surface } from '@/design-system'
import { useUIStore } from '@/stores/uiStore'
import {
  attachCommunityIframeBridge,
  createPluginMountContext,
  initHostPluginSDK,
  type MPPluginSDK,
  type PluginMountContext,
  type PluginTrustLevel,
} from './hostBridge'
import {
  isAllowedPluginAssetUrl,
  resolvePluginCssUrl,
  resolvePluginEsmUrl,
  resolvePluginIframeUrl,
  type PluginAssetVersionInput,
} from './resolvePluginUrl'

export interface EsmPluginPanelProps {
  pluginId: string
  sdk: MPPluginSDK
}

export type PluginMountCleanup = void | (() => void) | { unmount?: () => void }

export type PluginMountFn = (
  container: HTMLElement,
  ctx: PluginMountContext,
) => PluginMountCleanup | Promise<PluginMountCleanup>

export interface EsmModuleExports {
  mount?: PluginMountFn
  unmount?: (container: HTMLElement) => void
  default?: React.ComponentType<EsmPluginPanelProps> | { mount?: PluginMountFn; unmount?: (container: HTMLElement) => void }
  PluginPanel?: React.ComponentType<EsmPluginPanelProps>
}

export interface EsmPluginMountProps {
  pluginId: string
  esmUrl?: string
  esmCss?: string | string[]
  iframeUrl?: string
  trustLevel?: PluginTrustLevel
  mountProtocol?: 'mount' | 'legacy_react' | 'react' | 'iframe' | 'auto' | string
  assetsVersion?: PluginAssetVersionInput
  fallback?: React.ReactNode
  /** 仅测试或自定义加载器注入使用，生产默认使用原生动态 import() */
  moduleLoader?: (url: string) => Promise<EsmModuleExports>
}

const OFFICIAL_BUILTIN_PLUGINS = new Set(['SeedCleaner', 'EmbyUserManager'])

function RouterNavigateBridge({ children }: { children: (nav: (to: string) => void) => React.ReactNode }) {
  const navigate = useNavigate()
  return <>{children(to => navigate(to))}</>
}

const IFRAME_LOAD_TIMEOUT_MS = 12_000

function openPluginLogs(pluginId: string) {
  useUIStore.getState().openLogModal({ scope: `plugin:${pluginId}` })
}

class PluginErrorBoundary extends React.Component<
  { pluginId: string; onRemount?: () => void; children: React.ReactNode },
  { error: Error | null; remountCount: number }
> {
  state: { error: Error | null; remountCount: number } = { error: null, remountCount: 0 }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  handleRemount = () => {
    this.setState(prev => ({ error: null, remountCount: prev.remountCount + 1 }))
    this.props.onRemount?.()
  }

  render() {
    if (this.state.error) {
      return (
        <Surface padding="md" className="border-[var(--status-err)]/40">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="flex items-start gap-2.5 text-[var(--status-err)] min-w-0 flex-1">
              <AlertTriangle className="h-4 w-4 mt-0.5 shrink-0" />
              <div className="min-w-0">
                <p className="text-sm font-medium">插件面板运行异常 ({this.props.pluginId})</p>
                <p className="mt-1 text-xs text-[var(--fg-secondary)] font-mono break-all">{this.state.error.message}</p>
              </div>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="xs" variant="primary" onClick={this.handleRemount}>
                <RefreshCw className="h-3 w-3" />
                重新挂载
              </Button>
              <Button size="xs" variant="secondary" onClick={() => openPluginLogs(this.props.pluginId)}>
                <ScrollText className="h-3 w-3" />
                查看插件日志
              </Button>
            </div>
          </div>
        </Surface>
      )
    }
    return <React.Fragment key={this.state.remountCount}>{this.props.children}</React.Fragment>
  }
}

function resolveEffectiveTrustLevel(pluginId: string, trustLevel?: PluginTrustLevel): PluginTrustLevel {
  if (trustLevel === 'official' || trustLevel === 'verified' || trustLevel === 'community') {
    return trustLevel
  }
  if (OFFICIAL_BUILTIN_PLUGINS.has(pluginId)) {
    return 'official'
  }
  return 'community'
}

function extractMountFn(mod: EsmModuleExports): {
  mountFn?: PluginMountFn
  unmountFn?: (container: HTMLElement) => void
} {
  if (typeof mod.mount === 'function') {
    return { mountFn: mod.mount, unmountFn: mod.unmount }
  }
  if (mod.default && typeof mod.default === 'object' && typeof mod.default.mount === 'function') {
    return { mountFn: mod.default.mount, unmountFn: mod.default.unmount ?? mod.unmount }
  }
  return {}
}

function extractLegacyReactComponent(mod: EsmModuleExports): React.ComponentType<EsmPluginPanelProps> | undefined {
  if (typeof mod.default === 'function') {
    return mod.default
  }
  if (typeof mod.PluginPanel === 'function') {
    return mod.PluginPanel
  }
  return undefined
}

function normalizeCssUrls(pluginId: string, esmCss?: string | string[], assetsVersion?: PluginAssetVersionInput): string[] {
  if (!esmCss) return []
  const rawList = Array.isArray(esmCss) ? esmCss : [esmCss]
  const resolved: string[] = []
  for (const item of rawList) {
    const safeUrl = resolvePluginCssUrl(pluginId, item, assetsVersion)
    if (safeUrl) resolved.push(safeUrl)
  }
  return resolved
}

function ShadowDomPluginContainer({
  pluginId,
  trustLevel,
  mountFn,
  unmountFn,
  cssUrls,
  navigate,
}: {
  pluginId: string
  trustLevel: 'official' | 'verified'
  mountFn: PluginMountFn
  unmountFn?: (container: HTMLElement) => void
  cssUrls: string[]
  navigate?: (to: string) => void
}) {
  const hostRef = useRef<HTMLDivElement | null>(null)
  const [mountError, setMountError] = useState<string | null>(null)
  const [mountNonce, setMountNonce] = useState(0)

  useEffect(() => {
    const hostEl = hostRef.current
    if (!hostEl) return

    let disposed = false
    let returnedCleanup: PluginMountCleanup = undefined

    const shadowRoot = hostEl.shadowRoot ?? hostEl.attachShadow({ mode: 'open' })
    shadowRoot.replaceChildren()

    const initialTheme = useUIStore.getState().theme
    hostEl.dataset.theme = initialTheme

    const baseStyle = document.createElement('style')
    baseStyle.textContent = `:host { display: block; color: var(--fg-primary); color-scheme: ${initialTheme}; }`
    shadowRoot.appendChild(baseStyle)

    for (const href of cssUrls) {
      const link = document.createElement('link')
      link.rel = 'stylesheet'
      link.href = href
      shadowRoot.appendChild(link)
    }

    const rootEl = document.createElement('div')
    rootEl.className = 'mp-plugin-root'
    rootEl.dataset.theme = initialTheme
    rootEl.dataset.mpPluginRoot = 'true'

    const portalRoot = document.createElement('div')
    portalRoot.className = 'mp-plugin-portal-root'
    portalRoot.dataset.theme = initialTheme
    portalRoot.dataset.mpPortalRoot = 'true'

    shadowRoot.appendChild(rootEl)
    shadowRoot.appendChild(portalRoot)

    const managed = createPluginMountContext({
      pluginId,
      trustLevel,
      portalRoot,
      navigate,
    })

    const unsubHostTheme = managed.ctx.onThemeChange(nextTheme => {
      hostEl.dataset.theme = nextTheme
      rootEl.dataset.theme = nextTheme
      portalRoot.dataset.theme = nextTheme
      baseStyle.textContent = `:host { display: block; color: var(--fg-primary); color-scheme: ${nextTheme}; }`
    })

    setMountError(null)
    Promise.resolve()
      .then(() => mountFn(rootEl, managed.ctx))
      .then(cleanup => {
        if (disposed) {
          if (typeof cleanup === 'function') cleanup()
          else if (cleanup && typeof cleanup.unmount === 'function') cleanup.unmount()
          return
        }
        returnedCleanup = cleanup
      })
      .catch(err => {
        if (!disposed) {
          setMountError(err instanceof Error ? err.message : String(err))
        }
      })

    return () => {
      disposed = true
      try {
        if (typeof returnedCleanup === 'function') {
          returnedCleanup()
        } else if (returnedCleanup && typeof returnedCleanup.unmount === 'function') {
          returnedCleanup.unmount()
        } else if (typeof unmountFn === 'function') {
          unmountFn(rootEl)
        }
      } catch {
        // 卸载清理报错不影响宿主页面继续使用
      }
      unsubHostTheme()
      managed.dispose()
      shadowRoot.replaceChildren()
    }
  }, [pluginId, trustLevel, mountFn, unmountFn, cssUrls, navigate, mountNonce])

  const handleRemount = () => {
    setMountError(null)
    setMountNonce(n => n + 1)
  }

  return (
    <div className="w-full min-w-0 space-y-3">
      {mountError && (
        <Surface padding="md" className="border-[var(--status-err)]/40">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="flex items-start gap-2.5 text-[var(--status-err)] min-w-0 flex-1">
              <AlertTriangle className="h-4 w-4 mt-0.5 shrink-0" />
              <div className="min-w-0">
                <p className="text-sm font-medium">插件 Shadow DOM 挂载失败 ({pluginId})</p>
                <p className="mt-1 text-xs text-[var(--fg-secondary)] font-mono break-all">{mountError}</p>
              </div>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="xs" variant="primary" onClick={handleRemount}>
                <RefreshCw className="h-3 w-3" />
                重新挂载
              </Button>
              <Button size="xs" variant="secondary" onClick={() => openPluginLogs(pluginId)}>
                <ScrollText className="h-3 w-3" />
                查看插件日志
              </Button>
            </div>
          </div>
        </Surface>
      )}
      <div
        ref={hostRef}
        data-plugin-shadow-host={pluginId}
        className={mountError ? 'hidden' : 'w-full min-w-0'}
      />
    </div>
  )
}

function CommunityIframeMount({
  pluginId,
  iframeSrc,
  navigate,
}: {
  pluginId: string
  iframeSrc: string
  navigate?: (to: string) => void
}) {
  const iframeRef = useRef<HTMLIFrameElement | null>(null)
  const [height, setHeight] = useState(420)
  const [reloadNonce, setReloadNonce] = useState(0)
  const [iframeLoaded, setIframeLoaded] = useState(false)
  const [loadTimedOut, setLoadTimedOut] = useState(false)

  const effectiveSrc = useMemo(() => {
    if (reloadNonce === 0) return iframeSrc
    return `${iframeSrc}${iframeSrc.includes('?') ? '&' : '?'}reload=${reloadNonce}`
  }, [iframeSrc, reloadNonce])

  useEffect(() => {
    setIframeLoaded(false)
    setLoadTimedOut(false)
    const timer = window.setTimeout(() => {
      setLoadTimedOut(true)
    }, IFRAME_LOAD_TIMEOUT_MS)
    return () => window.clearTimeout(timer)
  }, [effectiveSrc])

  useEffect(() => {
    const iframe = iframeRef.current
    if (!iframe) return

    const managed = createPluginMountContext({
      pluginId,
      trustLevel: 'community',
      portalRoot: null,
      navigate,
    })

    const detach = attachCommunityIframeBridge(iframe, managed.ctx, {
      onResize: nextHeight => {
        setHeight(nextHeight)
        setIframeLoaded(true)
        setLoadTimedOut(false)
      },
    })

    return () => {
      detach()
      managed.dispose()
    }
  }, [pluginId, effectiveSrc, navigate])

  const handleReload = () => {
    setIframeLoaded(false)
    setLoadTimedOut(false)
    setReloadNonce(n => n + 1)
  }

  return (
    <div className="w-full min-w-0 space-y-2.5">
      {/* 极简沙箱隔离状态条 */}
      <div className="flex items-center justify-between gap-2 px-1">
        <span
          title="社区插件运行于无同源权限（无 allow-same-origin）的沙箱 iframe 中，无法读取主站登录态与本地存储"
          className="inline-flex items-center gap-1.5 text-[11px] font-medium text-[var(--fg-muted)]"
        >
          <ShieldCheck className="h-3.5 w-3.5 text-[var(--status-ok)] shrink-0" />
          <span>沙箱隔离运行中</span>
        </span>
        <Button
          size="xs"
          variant="ghost"
          onClick={handleReload}
          title="重新挂载沙箱界面"
          className="h-6 px-2 text-[11px]"
        >
          <RefreshCw className="h-3 w-3" />
          重新挂载
        </Button>
      </div>

      {loadTimedOut && !iframeLoaded && (
        <InlineNote tone="warn" icon={<AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />}>
          <div className="flex flex-wrap items-center justify-between gap-2 w-full">
            <span>沙箱插件面板加载超时，可能前端资源缺失或插件初始化阻塞。</span>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="xs" variant="primary" onClick={handleReload}>
                <RefreshCw className="h-3 w-3" />
                重新挂载
              </Button>
              <Button size="xs" variant="secondary" onClick={() => openPluginLogs(pluginId)}>
                <ScrollText className="h-3 w-3" />
                查看插件日志
              </Button>
            </div>
          </div>
        </InlineNote>
      )}

      <div className="relative w-full min-w-0 overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)]">
        {!iframeLoaded && (
          <div
            data-testid="community-iframe-skeleton"
            className="absolute inset-0 z-10 p-4 space-y-3 bg-[var(--bg-surface)] pointer-events-none"
          >
            <Skeleton className="h-6 w-44" />
            <Skeleton className="h-28 w-full" />
            <Skeleton className="h-20 w-full" />
          </div>
        )}
        <iframe
          key={reloadNonce}
          ref={iframeRef}
          title={`${pluginId} 社区插件沙箱面板`}
          src={effectiveSrc}
          // 安全硬约束：严禁添加 allow-same-origin，确保社区插件无法读取主站 localStorage 中的 JWT
          sandbox="allow-scripts allow-forms"
          referrerPolicy="no-referrer"
          data-plugin-iframe={pluginId}
          onLoad={() => {
            setIframeLoaded(true)
            setLoadTimedOut(false)
          }}
          style={{ width: '100%', height: `${height}px`, border: 0, display: 'block' }}
        />
      </div>
    </div>
  )
}

function SecurityBlockedCard({ pluginId, rawUrl }: { pluginId: string; rawUrl: string }) {
  return (
    <Surface padding="md" className="border-[var(--status-err)]/40">
      <div className="flex items-start gap-2.5 text-[var(--status-err)]">
        <ShieldAlert className="h-4 w-4 mt-0.5 shrink-0" />
        <div className="min-w-0">
          <p className="text-sm font-medium">已拦截非本地插件资产地址 ({pluginId})</p>
          <p className="mt-1 text-xs text-[var(--fg-secondary)]">
            仅允许加载宿主已安装并校验的 <code className="font-mono">/api/v1/plugin/assets/{pluginId}/...</code> 静态资源，已拒绝远程或越界入口：
          </p>
          <p className="mt-1 text-xs text-[var(--fg-muted)] font-mono break-all">{rawUrl}</p>
        </div>
      </div>
    </Surface>
  )
}

function EsmPluginMountInner({
  pluginId,
  esmUrl,
  esmCss,
  iframeUrl,
  trustLevel,
  mountProtocol,
  assetsVersion,
  fallback,
  moduleLoader,
  navigate,
}: EsmPluginMountProps & { navigate?: (to: string) => void }) {
  const effectiveTrust = resolveEffectiveTrustLevel(pluginId, trustLevel)
  const useSandboxIframe = effectiveTrust === 'community' || mountProtocol === 'iframe'

  const rawRequestedUrl = useSandboxIframe ? iframeUrl || esmUrl : esmUrl
  const resolvedIframeUrl = useMemo(
    () => (useSandboxIframe ? resolvePluginIframeUrl(pluginId, iframeUrl || esmUrl, assetsVersion) : undefined),
    [useSandboxIframe, pluginId, iframeUrl, esmUrl, assetsVersion],
  )
  const resolvedEsmUrl = useMemo(
    () => (!useSandboxIframe ? resolvePluginEsmUrl(pluginId, esmUrl, assetsVersion) : undefined),
    [useSandboxIframe, pluginId, esmUrl, assetsVersion],
  )
  const resolvedCssUrls = useMemo(
    () => normalizeCssUrls(pluginId, esmCss, assetsVersion),
    [pluginId, esmCss, assetsVersion],
  )

  // 显式传入了远程或越界地址时立即安全拦截，绝不回退加载或发起 import()
  const blockedUrl =
    rawRequestedUrl && rawRequestedUrl.trim() && (useSandboxIframe ? !resolvedIframeUrl : !resolvedEsmUrl)
      ? rawRequestedUrl.trim()
      : null

  const [loadedMod, setLoadedMod] = useState<{
    mountFn?: PluginMountFn
    unmountFn?: (container: HTMLElement) => void
    legacyComponent?: React.ComponentType<EsmPluginPanelProps>
  } | null>(null)
  const [loading, setLoading] = useState(Boolean(!useSandboxIframe && resolvedEsmUrl && !blockedUrl))
  const [failed, setFailed] = useState<string | null>(null)
  const [reloadNonce, setReloadNonce] = useState(0)

  const sdk = effectiveTrust === 'official' ? initHostPluginSDK() : undefined

  useEffect(() => {
    if (useSandboxIframe || blockedUrl || !resolvedEsmUrl) {
      setLoadedMod(null)
      setLoading(false)
      return
    }
    if (!isAllowedPluginAssetUrl(pluginId, resolvedEsmUrl)) {
      setLoadedMod(null)
      setFailed(`非法的插件资产路径: ${resolvedEsmUrl}`)
      setLoading(false)
      return
    }

    let active = true
    setLoading(true)
    setFailed(null)
    setLoadedMod(null)

    const targetUrl =
      reloadNonce > 0 ? `${resolvedEsmUrl}${resolvedEsmUrl.includes('?') ? '&' : '?'}reload=${reloadNonce}` : resolvedEsmUrl

    const loadPromise = moduleLoader
      ? moduleLoader(targetUrl)
      : (import(/* @vite-ignore */ targetUrl) as Promise<EsmModuleExports>)

    loadPromise
      .then((mod: EsmModuleExports) => {
        if (!active) return
        const { mountFn, unmountFn } = extractMountFn(mod)
        if (mountFn) {
          setLoadedMod({ mountFn, unmountFn })
          setLoading(false)
          return
        }
        const LegacyComp = extractLegacyReactComponent(mod)
        if (LegacyComp && effectiveTrust === 'official') {
          setLoadedMod({ legacyComponent: LegacyComp })
          setLoading(false)
          return
        }
        if (LegacyComp && effectiveTrust !== 'official') {
          throw new Error('verified 级插件必须导出标准 mount(container, ctx) 函数，不允许直挂宿主 React 上下文')
        }
        throw new Error('插件 ESM 模块未导出 mount(container, ctx) 或兼容组件')
      })
      .catch(err => {
        if (!active) return
        setFailed(err instanceof Error ? err.message : String(err))
        setLoading(false)
      })

    return () => {
      active = false
    }
  }, [useSandboxIframe, blockedUrl, resolvedEsmUrl, pluginId, effectiveTrust, reloadNonce, moduleLoader])

  if (blockedUrl) {
    return <SecurityBlockedCard pluginId={pluginId} rawUrl={blockedUrl} />
  }

  if (useSandboxIframe) {
    if (!resolvedIframeUrl) {
      return fallback ? <PluginErrorBoundary pluginId={pluginId}>{fallback}</PluginErrorBoundary> : null
    }
    return <CommunityIframeMount pluginId={pluginId} iframeSrc={resolvedIframeUrl} navigate={navigate} />
  }

  if (loading) {
    return (
      <Surface padding="md" className="space-y-3">
        <Skeleton className="h-6 w-48" />
        <Skeleton className="h-32 w-full" />
      </Surface>
    )
  }

  if (loadedMod?.mountFn) {
    return (
      <PluginErrorBoundary pluginId={pluginId} onRemount={() => setReloadNonce(n => n + 1)}>
        <ShadowDomPluginContainer
          pluginId={pluginId}
          trustLevel={effectiveTrust === 'official' ? 'official' : 'verified'}
          mountFn={loadedMod.mountFn}
          unmountFn={loadedMod.unmountFn}
          cssUrls={resolvedCssUrls}
          navigate={navigate}
        />
      </PluginErrorBoundary>
    )
  }

  if (loadedMod?.legacyComponent && sdk) {
    const LegacyComp = loadedMod.legacyComponent
    return (
      <PluginErrorBoundary pluginId={pluginId} onRemount={() => setReloadNonce(n => n + 1)}>
        <LegacyComp pluginId={pluginId} sdk={sdk} />
      </PluginErrorBoundary>
    )
  }

  if (fallback) {
    return <PluginErrorBoundary pluginId={pluginId}>{fallback}</PluginErrorBoundary>
  }

  return (
    <Surface padding="md" className="flex flex-wrap items-center justify-between gap-4">
      <div className="min-w-0 flex-1">
        <p className="text-sm font-medium text-[var(--fg-primary)]">未加载到插件 ESM 面板</p>
        <p className="mt-0.5 text-xs text-[var(--fg-muted)] font-mono break-all">
          {failed || resolvedEsmUrl || '未提供资产路径'}
        </p>
      </div>
      <div className="flex items-center gap-1.5 shrink-0">
        <Button size="sm" variant="outline" onClick={() => setReloadNonce(n => n + 1)}>
          <RefreshCw className="h-3.5 w-3.5" />
          重新挂载
        </Button>
        <Button size="sm" variant="secondary" onClick={() => openPluginLogs(pluginId)}>
          <ScrollText className="h-3.5 w-3.5" />
          查看插件日志
        </Button>
      </div>
    </Surface>
  )
}

/**
 * 阶段 D1：按信任等级分流的插件前端挂载器。
 * - official / verified：Shadow DOM（open）+ 自动注入 esm_css + portalRoot + 受限 fetch/signUrl + data-theme 同步（official 向下兼容旧 React 直挂）。
 * - community：无 allow-same-origin 的 sandbox iframe + postMessage 受限能力桥 + ResizeObserver 高度自适应。
 */
export function EsmPluginMount(props: EsmPluginMountProps) {
  const inRouter = useInRouterContext()
  if (inRouter) {
    return (
      <RouterNavigateBridge>
        {navigate => <EsmPluginMountInner {...props} navigate={navigate} />}
      </RouterNavigateBridge>
    )
  }
  return <EsmPluginMountInner {...props} />
}
