import { AlertTriangle, RefreshCw } from 'lucide-react'
import { Button, EmptyState } from './Primitives'

export interface QueryErrorStateProps {
  /** 报错标题，建议指明具体模块（如「加载订阅列表失败」） */
  title?: string
  /** 底层异常对象或字符串 */
  error?: unknown
  /** 重试回调（通常传入 `() => void query.refetch()`） */
  onRetry?: () => void
  /** 是否正在重试中 */
  retrying?: boolean
  /** 是否自带卡片外壳，默认 true */
  framed?: boolean
  className?: string
}

function extractErrorSummary(error: unknown): string {
  if (error instanceof Error && error.message.trim()) {
    return error.message.trim()
  }
  if (typeof error === 'string' && error.trim()) {
    return error.trim()
  }
  return '无法连接到后端服务或请求超时，请检查服务状态后重试。'
}

/**
 * 通用页面级查询失败态：区分网络/接口报错与真实「暂无数据」，
 * 避免后端异常时误导用户以为数据已清空，并提供一键重新加载入口。
 */
export function QueryErrorState({
  title = '数据加载失败',
  error,
  onRetry,
  retrying = false,
  framed = true,
  className,
}: QueryErrorStateProps) {
  const content = (
    <EmptyState
      icon={<AlertTriangle className="h-8 w-8 text-[var(--status-err)]" />}
      title={title}
      description={extractErrorSummary(error)}
      action={
        onRetry ? (
          <Button size="sm" variant="secondary" loading={retrying} onClick={onRetry}>
            {!retrying && <RefreshCw className="h-3.5 w-3.5" />}
            重新加载
          </Button>
        ) : undefined
      }
      className={className}
    />
  )

  if (!framed) return content
  return <div className="mp-card">{content}</div>
}
