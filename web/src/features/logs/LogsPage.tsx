import { useSearchParams } from 'react-router-dom'
import { PageTitle } from '@/design-system'
import { LogConsolePanel } from './LogConsolePanel'

export default function LogsPage() {
  const [params] = useSearchParams()
  const scope = params.get('scope') || 'all'
  const traceId = params.get('trace_id') || ''
  const q = params.get('q') || ''

  return (
    <>
      <PageTitle>实时日志</PageTitle>
      <LogConsolePanel initialScope={scope} initialTraceId={traceId} initialSearch={q} />
    </>
  )
}
