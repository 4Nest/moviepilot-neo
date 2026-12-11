import React, { useEffect, useState } from 'react'
import { AlertTriangle, RefreshCw } from 'lucide-react'
import { Button, Skeleton, Surface } from '@/design-system'
import { initHostPluginSDK, type MPPluginSDK } from './hostBridge'

export interface EsmPluginPanelProps {
  pluginId: string
  sdk: MPPluginSDK
}

interface EsmModuleExports {
  default?: React.ComponentType<EsmPluginPanelProps>
  PluginPanel?: React.ComponentType<EsmPluginPanelProps>
}

class PluginErrorBoundary extends React.Component<
  { pluginId: string; children: React.ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null }

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  render() {
    if (this.state.error) {
      return (
        <Surface padding="md" className="border-[var(--status-err)]/40">
          <div className="flex items-start gap-2.5 text-[var(--status-err)]">
            <AlertTriangle className="h-4 w-4 mt-0.5 shrink-0" />
            <div className="min-w-0">
              <p className="text-sm font-medium">插件面板运行异常 ({this.props.pluginId})</p>
              <p className="mt-1 text-xs text-[var(--fg-secondary)] font-mono break-all">{this.state.error.message}</p>
            </div>
          </div>
        </Surface>
      )
    }
    return this.props.children
  }
}

/**
 * 模式 B：共享 ESM 面板动态挂载器。
 * 注入全局单例 window.__MP_PLUGIN_SDK__ 后按需加载 /api/v1/plugin/assets/{id}/panel.mjs，
 * 若远端资产尚未就绪则优雅回退给调用方提供的本地内建面板或声明式面板。
 */
export function EsmPluginMount({
  pluginId,
  esmUrl,
  fallback,
}: {
  pluginId: string
  esmUrl?: string
  fallback?: React.ReactNode
}) {
  const [Component, setComponent] = useState<React.ComponentType<EsmPluginPanelProps> | null>(null)
  const [loading, setLoading] = useState(Boolean(esmUrl))
  const [failed, setFailed] = useState<string | null>(null)
  const [reloadNonce, setReloadNonce] = useState(0)

  const sdk = initHostPluginSDK()

  useEffect(() => {
    if (!esmUrl) {
      setLoading(false)
      return
    }
    let active = true
    setLoading(true)
    setFailed(null)

    const targetUrl = reloadNonce > 0 ? `${esmUrl}${esmUrl.includes('?') ? '&' : '?'}v=${reloadNonce}` : esmUrl
    import(/* @vite-ignore */ targetUrl)
      .then((mod: EsmModuleExports) => {
        if (!active) return
        const Comp = mod.default || mod.PluginPanel
        if (!Comp) {
          throw new Error('插件 ESM 模块未导出默认 React 组件')
        }
        setComponent(() => Comp)
        setLoading(false)
      })
      .catch(err => {
        if (!active) return
        setFailed(err instanceof Error ? err.message : String(err))
        setLoading(false)
      })

    return () => {
      active = false
    }
  }, [esmUrl, reloadNonce])

  if (loading) {
    return (
      <Surface padding="md" className="space-y-3">
        <Skeleton className="h-6 w-48" />
        <Skeleton className="h-32 w-full" />
      </Surface>
    )
  }

  if (Component) {
    return (
      <PluginErrorBoundary pluginId={pluginId}>
        <Component pluginId={pluginId} sdk={sdk} />
      </PluginErrorBoundary>
    )
  }

  if (fallback) {
    return <PluginErrorBoundary pluginId={pluginId}>{fallback}</PluginErrorBoundary>
  }

  return (
    <Surface padding="md" className="flex items-center justify-between gap-4">
      <div>
        <p className="text-sm font-medium text-[var(--fg-primary)]">未加载到插件 ESM 面板</p>
        <p className="mt-0.5 text-xs text-[var(--fg-muted)] font-mono">{failed || esmUrl || '未提供资产路径'}</p>
      </div>
      <Button size="sm" variant="outline" onClick={() => setReloadNonce(n => n + 1)}>
        <RefreshCw className="h-3.5 w-3.5" />
        重试加载
      </Button>
    </Surface>
  )
}
