import React from 'react'
import { isRouteErrorResponse, useRouteError } from 'react-router-dom'
import { AlertTriangle, Check, ChevronDown, ChevronRight, Copy, Home, RefreshCw } from 'lucide-react'
import { Button, toast } from '@/design-system'
import { copyTextToClipboard } from '@/lib/clipboard'

interface ParsedErrorInfo {
  title: string
  description: string
  detail: string
  isChunkError: boolean
}

function parseUnknownError(err: unknown): ParsedErrorInfo {
  if (isRouteErrorResponse(err)) {
    const statusText = err.statusText || ''
    const detail = typeof err.data === 'string' ? err.data : JSON.stringify(err.data ?? {}, null, 2)
    return {
      title: err.status === 404 ? '页面不存在' : `请求异常（${err.status}）`,
      description: statusText || '当前访问的页面地址无效或暂时不可用。',
      detail: `${err.status} ${statusText}\n${detail}`.trim(),
      isChunkError: false,
    }
  }

  const message =
    err instanceof Error
      ? err.message
      : typeof err === 'string'
        ? err
        : err && typeof err === 'object' && 'message' in err
          ? String((err as Record<string, unknown>).message)
          : '发生未知前端运行时异常'

  const stack = err instanceof Error && err.stack ? err.stack : String(err ?? '')
  const isChunkError =
    /Failed to fetch dynamically imported module|Importing a module script failed|ChunkLoadError|Loading chunk/i.test(
      message,
    )

  if (isChunkError) {
    return {
      title: '前端资源版本已更新',
      description: '当前浏览器标签页缓存了旧版静态资源，刷新页面即可加载最新版本。',
      detail: `${message}\n\n${stack}`.trim(),
      isChunkError: true,
    }
  }

  return {
    title: '页面渲染出现异常',
    description: message || '当前视图遇到了未预期的数据格式或运行时错误，可尝试重试或返回首页。',
    detail: stack || message,
    isChunkError: false,
  }
}

function ErrorFallbackCard({
  error,
  onReset,
  fullScreen = false,
}: {
  error: unknown
  onReset?: () => void
  fullScreen?: boolean
}) {
  const [showDetail, setShowDetail] = React.useState(false)
  const [copied, setCopied] = React.useState(false)
  const info = parseUnknownError(error)

  const handleCopy = async () => {
    const text = `[${info.title}]\nURL: ${typeof window !== 'undefined' ? window.location.href : ''}\n${info.detail}`
    const ok = await copyTextToClipboard(text)
    if (ok) {
      setCopied(true)
      toast.success('已复制报错详情')
      window.setTimeout(() => setCopied(false), 1800)
    } else {
      toast.error('复制失败，请手动展开查看')
    }
  }

  const handleReload = () => {
    if (info.isChunkError || !onReset) {
      window.location.reload()
      return
    }
    onReset()
  }

  const handleGoHome = () => {
    if (onReset) onReset()
    window.location.assign('/')
  }

  return (
    <div
      className={
        fullScreen
          ? 'min-h-screen bg-[var(--bg-canvas)] text-[var(--fg-primary)] flex items-center justify-center p-4'
          : 'py-12 px-4 flex items-center justify-center'
      }
    >
      <div className="w-full max-w-[560px] mp-card p-6 space-y-4">
        <div className="flex items-start gap-3.5">
          <span className="h-10 w-10 rounded-[10px] bg-[var(--status-err-soft)] text-[var(--status-err)] inline-flex items-center justify-center shrink-0">
            <AlertTriangle className="h-5 w-5" />
          </span>
          <div className="min-w-0 flex-1 space-y-1">
            <h1 className="text-[16px] font-semibold text-[var(--fg-primary)] leading-snug">{info.title}</h1>
            <p className="text-[13px] text-[var(--fg-secondary)] leading-relaxed break-words">{info.description}</p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2 pt-1">
          <Button variant="primary" size="sm" onClick={handleReload}>
            <RefreshCw className="h-3.5 w-3.5" />
            {info.isChunkError ? '刷新加载新版' : onReset ? '重试当前视图' : '刷新页面'}
          </Button>
          <Button variant="secondary" size="sm" onClick={handleGoHome}>
            <Home className="h-3.5 w-3.5" />
            返回仪表板
          </Button>
          <Button variant="ghost" size="sm" onClick={() => void handleCopy()}>
            {copied ? <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" /> : <Copy className="h-3.5 w-3.5" />}
            {copied ? '已复制报错信息' : '复制报错信息'}
          </Button>
        </div>

        {info.detail && (
          <div className="pt-2 border-t border-[var(--mp-hairline)]">
            <button
              type="button"
              onClick={() => setShowDetail(prev => !prev)}
              className="inline-flex items-center gap-1 text-xs text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer transition-colors"
            >
              {showDetail ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
              <span>{showDetail ? '收起技术详情' : '查看技术详情'}</span>
            </button>
            {showDetail && (
              <pre className="mt-2 p-3 rounded-[8px] bg-[var(--surface-recessed)] border border-[var(--border-subtle)] text-[11px] font-mono text-[var(--fg-secondary)] overflow-x-auto max-h-[220px] whitespace-pre-wrap break-all">
                {info.detail}
              </pre>
            )}
          </div>
        )}
      </div>
    </div>
  )
}

/** React Router 路由级 errorElement，替代框架默认英文开发错误页 */
export function RouteErrorElement({ fullScreen = true }: { fullScreen?: boolean }) {
  const error = useRouteError()
  return <ErrorFallbackCard error={error} fullScreen={fullScreen} />
}

interface AppErrorBoundaryProps {
  resetKey?: string
  fullScreen?: boolean
  children: React.ReactNode
}

interface AppErrorBoundaryState {
  error: Error | null
}

/** 壳层内主内容区 ErrorBoundary：单页报错时不拖垮侧边栏和顶栏导航，切路由自动复位 */
export class AppErrorBoundary extends React.Component<AppErrorBoundaryProps, AppErrorBoundaryState> {
  state: AppErrorBoundaryState = { error: null }

  static getDerivedStateFromError(error: Error): AppErrorBoundaryState {
    return { error }
  }

  componentDidUpdate(prevProps: AppErrorBoundaryProps) {
    if (this.state.error && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ error: null })
    }
  }

  componentDidCatch(error: Error, info: React.ErrorInfo) {
    console.error('[AppErrorBoundary]', error, info.componentStack)
  }

  render() {
    if (this.state.error) {
      return (
        <ErrorFallbackCard
          error={this.state.error}
          onReset={() => this.setState({ error: null })}
          fullScreen={this.props.fullScreen ?? false}
        />
      )
    }
    return this.props.children
  }
}
