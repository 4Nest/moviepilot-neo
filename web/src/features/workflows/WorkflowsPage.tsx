import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MiniMap,
  Position,
  ReactFlow,
  addEdge,
  useEdgesState,
  useNodesState,
  type Connection,
  type Edge,
  type Node,
  type NodeProps,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import {
  Activity,
  Clock,
  Copy,
  Download,
  Edit3,
  FlaskConical,
  Hand,
  History,
  MoreVertical,
  Pause,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  Search,
  ShieldAlert,
  Sliders,
  Sparkles,
  Trash2,
  Upload,
  Workflow as WorkflowIcon,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  HeaderTab,
  Input,
  Label,
  ProgressiveGrid,
  Select,
  Skeleton,
  StatusDot,
  Textarea,
  cn,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { formatTransferStateLabel, formatWorkflowScenarioLabel } from '@/lib/displayLabels'
import type { WorkflowItem, WorkflowSimulationResult } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import {
  WORKFLOW_ACTION_CATALOG,
  applyNodeRuntimePolicy,
  backendToReactFlow,
  reactFlowToBackend,
  readNodeRuntimePolicy,
  type BackendAction,
  type BackendFlow,
  type WorkflowEdgeData,
  type WorkflowNodeData,
} from './workflowAdapter'
import { WorkflowActionForm } from './WorkflowActionForm'
import { WorkflowTemplateDialog } from './WorkflowTemplateDialog'

function WorkflowActionNode({ data, selected }: NodeProps<Node<WorkflowNodeData>>) {
  const simColor =
    data.simState === 'success'
      ? 'border-[var(--status-ok)]'
      : data.simState === 'failed'
        ? 'border-[var(--status-err)]'
        : data.simState === 'skipped'
          ? 'border-[var(--status-warn)]'
          : selected
            ? 'border-[var(--accent-primary)]'
            : 'border-[var(--border-strong)]'

  return (
    <div className={cn('w-56 rounded-lg bg-[var(--bg-surface)] border px-3 py-2.5 text-left', simColor)}>
      <Handle
        type="target"
        position={Position.Left}
        className="!h-2.5 !w-2.5 !bg-[var(--accent-primary)] !border-[var(--bg-canvas)]"
      />
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-semibold text-[var(--fg-primary)] truncate">{data.label}</span>
        {data.simState && (
          <StatusDot
            status={
              data.simState === 'success'
                ? 'ok'
                : data.simState === 'failed'
                  ? 'err'
                  : data.simState === 'skipped'
                    ? 'warn'
                    : 'idle'
            }
          />
        )}
      </div>
      <div className="mt-0.5 font-mono text-[10px] text-[var(--fg-muted)] truncate">{data.actionType}</div>
      {data.simMessage && (
        <div className="mt-1.5 pt-1.5 border-t border-[var(--border-hairline)] text-[11px] text-[var(--fg-secondary)] line-clamp-2">
          {data.simMessage}
        </div>
      )}
      <Handle
        type="source"
        position={Position.Right}
        className="!h-2.5 !w-2.5 !bg-[var(--accent-primary)] !border-[var(--bg-canvas)]"
      />
    </div>
  )
}

const nodeTypes = { workflowAction: WorkflowActionNode }

function formatSimScenarioLabel(scenario?: string): string {
  const s = (scenario || '').trim().toLowerCase()
  if (s === 'empty_source') return '空源测试'
  if (s === 'empty_filter') return '过滤全空'
  return formatWorkflowScenarioLabel(scenario)
}

type WfStateCode = 'R' | 'S' | 'F' | 'P' | 'W'

function normalizeWfState(state?: string): WfStateCode {
  const s = (state || 'W').toUpperCase()
  if (s === 'R' || s === 'S' || s === 'F' || s === 'P' || s === 'W') return s
  return 'W'
}

function getWfStateMeta(state?: string): {
  code: WfStateCode
  label: string
  pillClass: string
  dotClass: string
  iconBoxClass: string
  barClass: string
} {
  const code = normalizeWfState(state)
  switch (code) {
    case 'R':
      return {
        code,
        label: '运行中',
        pillClass: 'bg-[var(--accent-soft)] text-[var(--accent-primary)]',
        dotClass: 'bg-[var(--accent-primary)] mp-dot-pulse',
        iconBoxClass: 'bg-[var(--accent-soft)] text-[var(--accent-primary)]',
        barClass: 'bg-[var(--accent-primary)]',
      }
    case 'S':
      return {
        code,
        label: '成功',
        pillClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
        dotClass: 'bg-[var(--status-ok)]',
        iconBoxClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
        barClass: 'bg-[var(--status-ok)]',
      }
    case 'F':
      return {
        code,
        label: '失败',
        pillClass: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
        dotClass: 'bg-[var(--status-err)]',
        iconBoxClass: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
        barClass: 'bg-[var(--status-err)]',
      }
    case 'P':
      return {
        code,
        label: '已暂停',
        pillClass: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
        dotClass: 'bg-[var(--fg-muted)]',
        iconBoxClass: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
        barClass: 'bg-[var(--fg-muted)]',
      }
    default:
      return {
        code: 'W',
        label: '就绪',
        pillClass: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
        dotClass: 'bg-[var(--status-warn)]',
        iconBoxClass: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
        barClass: 'bg-[var(--status-ok)]',
      }
  }
}

function getTriggerLabel(wf: WorkflowItem): { label: string; detail: string; icon: 'timer' | 'event' | 'manual' } {
  const t = (wf.trigger_type || 'manual').toLowerCase()
  if (t === 'timer') {
    return { label: '定时', detail: wf.timer || '定时触发', icon: 'timer' }
  }
  if (t === 'event') {
    const condCount = wf.event_conditions ? Object.keys(wf.event_conditions).length : 0
    return {
      label: '事件',
      detail: `${wf.event_type || '系统事件'}${condCount > 0 ? ` · ${condCount} 条件` : ''}`,
      icon: 'event',
    }
  }
  return { label: '手动', detail: '手动触发', icon: 'manual' }
}

type SegmentStatus = 'done' | 'running' | 'failed' | 'pending'

function computeActionSegments(wf: WorkflowItem): { segments: SegmentStatus[]; finished: number; total: number } {
  const actions = Array.isArray(wf.actions) ? wf.actions : []
  const total = actions.length
  if (total === 0) {
    return { segments: [], finished: 0, total: 0 }
  }
  const code = normalizeWfState(wf.state)
  const currentId = wf.current_action ? String(wf.current_action) : ''
  const currentIdx = currentId
    ? actions.findIndex(a => String(a.id) === currentId || String(a.name) === currentId)
    : -1

  if (code === 'S') {
    return { segments: actions.map(() => 'done'), finished: total, total }
  }
  if (code === 'R') {
    const activeIdx = currentIdx >= 0 ? currentIdx : 0
    const segments: SegmentStatus[] = actions.map((_, idx) =>
      idx < activeIdx ? 'done' : idx === activeIdx ? 'running' : 'pending',
    )
    return { segments, finished: activeIdx, total }
  }
  if (code === 'F') {
    const failIdx = currentIdx >= 0 ? currentIdx : total - 1
    const segments: SegmentStatus[] = actions.map((_, idx) =>
      idx < failIdx ? 'done' : idx === failIdx ? 'failed' : 'pending',
    )
    return { segments, finished: failIdx, total }
  }
  // W / P 态检查 execution_state 进度回退
  const completedCount =
    typeof wf.execution_state?.completed_count === 'number'
      ? Math.min(total, wf.execution_state.completed_count)
      : 0
  const segments: SegmentStatus[] = actions.map((_, idx) => (idx < completedCount ? 'done' : 'pending'))
  return { segments, finished: completedCount, total }
}

export default function WorkflowsPage() {
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)

  // 筛选状态
  const [stateFilter, setStateFilter] = useState<'all' | WfStateCode>('all')
  const [triggerFilter, setTriggerFilter] = useState<'all' | 'timer' | 'event' | 'manual'>('all')
  const [search, setSearch] = useState('')

  // 创建 / 编辑基本信息弹窗、模板创建弹窗、JSON 导入导出弹窗
  const [metaDialogWf, setMetaDialogWf] = useState<Partial<WorkflowItem> | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<WorkflowItem | null>(null)
  const [templateDialogOpen, setTemplateDialogOpen] = useState(false)
  const [transferDialogMode, setTransferDialogMode] = useState<'import' | 'export' | null>(null)
  const [importJsonText, setImportJsonText] = useState('')
  const [exportJsonText, setExportJsonText] = useState('')
  const [importingJson, setImportingJson] = useState(false)
  const importFileRef = useRef<HTMLInputElement | null>(null)

  // 大尺寸画布编辑器弹窗
  const [editorWfId, setEditorWfId] = useState<string | null>(null)
  const [editorTab, setEditorTab] = useState<'canvas' | 'history'>('canvas')
  const [autoSimulateOnOpen, setAutoSimulateOnOpen] = useState(false)

  // React Flow 画布内部状态
  const [nodes, setNodes, onNodesChange] = useNodesState<Node<WorkflowNodeData>>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge<WorkflowEdgeData>>([])
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [simScenario, setSimScenario] = useState<'live_dry_run' | 'normal' | 'empty_source' | 'empty_filter'>('normal')
  const [simResult, setSimResult] = useState<WorkflowSimulationResult | null>(null)
  const [addActionType, setAddActionType] = useState<string>('FetchRssAction')

  const listQ = useQuery({
    queryKey: ['workflow', 'list'],
    queryFn: async () => {
      const res = await api.get<WorkflowItem[]>('workflow/')
      return Array.isArray(res) ? res : []
    },
    refetchInterval: q => {
      const list = q.state.data || []
      return list.some(w => normalizeWfState(w.state) === 'R') ? 2500 : false
    },
  })

  const workflows = useMemo(() => listQ.data || [], [listQ.data])
  const editorWf = useMemo(
    () => (editorWfId ? workflows.find(w => String(w.id) === editorWfId) || null : null),
    [workflows, editorWfId],
  )

  // 打开某工作流画布时同步 actions/flows 到 React Flow（仅在切换工作流 ID 时重置，避免轮询刷新覆盖未保存编辑）
  const lastHydratedWfIdRef = useMemo(() => ({ current: '' }), [])
  useEffect(() => {
    if (!editorWf) {
      lastHydratedWfIdRef.current = ''
      return
    }
    const idStr = String(editorWf.id)
    if (lastHydratedWfIdRef.current === idStr) return
    lastHydratedWfIdRef.current = idStr
    const { nodes: n, edges: e } = backendToReactFlow(
      (editorWf.actions || []) as Parameters<typeof backendToReactFlow>[0],
      (editorWf.flows || []) as Parameters<typeof backendToReactFlow>[1],
    )
    setNodes(n)
    setEdges(e)
    setSelectedNodeId(null)
    setSelectedEdgeId(null)
    setSimResult(null)
  }, [editorWf, lastHydratedWfIdRef, setNodes, setEdges])

  const onConnect = useCallback(
    (conn: Connection) => {
      setEdges(eds =>
        addEdge(
          {
            ...conn,
            data: { condition: '', __meta: {} },
          },
          eds,
        ),
      )
    },
    [setEdges],
  )

  const addNodeToCanvas = () => {
    const spec = WORKFLOW_ACTION_CATALOG.find(c => c.type === addActionType) || WORKFLOW_ACTION_CATALOG[0]
    const id = `action_${Date.now().toString(36)}`
    const newNode: Node<WorkflowNodeData> = {
      id,
      type: 'workflowAction',
      position: { x: 100 + (nodes.length % 4) * 260, y: 100 + Math.floor(nodes.length / 4) * 140 },
      data: {
        label: spec.name,
        actionType: spec.type,
        description: spec.description,
        params: structuredClone(spec.defaultData),
        __meta: { id, type: spec.type, name: spec.name, fail_policy: 'abort' },
      },
    }
    setNodes(nds => [...nds, newNode])
    setSelectedNodeId(id)
    setSelectedEdgeId(null)
  }

  // API Mutations
  const saveCanvasMut = useMutation({
    mutationFn: async () => {
      if (!editorWf) return
      const { actions, flows } = reactFlowToBackend(nodes, edges)
      return api.put(`workflow/${editorWf.id}`, {
        ...editorWf,
        actions,
        flows,
      })
    },
    onSuccess: () => {
      toast.success('工作流画布已保存')
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存失败'),
  })

  const saveMetaMut = useMutation({
    mutationFn: (draft: Partial<WorkflowItem>) => {
      if (draft.id) {
        return api.put(`workflow/${draft.id}`, draft)
      }
      return api.post('workflow/', {
        name: draft.name?.trim() || `新工作流 ${workflows.length + 1}`,
        description: draft.description || '',
        trigger_type: draft.trigger_type || 'manual',
        timer: draft.trigger_type === 'timer' ? draft.timer || '0 * * * *' : undefined,
        event_type: draft.trigger_type === 'event' ? draft.event_type || '' : undefined,
        actions: [],
        flows: [],
      })
    },
    onSuccess: (_, draft) => {
      toast.success(draft.id ? '工作流信息已更新' : '已新建工作流')
      setMetaDialogWf(null)
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存工作流失败'),
  })

  const createFromTemplateMut = useMutation({
    mutationFn: (payload: {
      name: string
      description: string
      trigger_type: string
      timer?: string
      event_type?: string
      actions: BackendAction[]
      flows: BackendFlow[]
    }) => api.post<{ success?: boolean; message?: string; data?: WorkflowItem }>('workflow/', payload),
    onSuccess: res => {
      if (res && res.success === false) {
        toast.error(res.message || '从模板创建失败')
        return
      }
      toast.success('已从内置模板创建工作流')
      setTemplateDialogOpen(false)
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
      const createdId = res?.data?.id
      if (createdId !== undefined && createdId !== null) {
        setEditorTab('canvas')
        setEditorWfId(String(createdId))
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '从模板创建工作流失败'),
  })

  const openExportWorkflows = (targets: WorkflowItem[]) => {
    const clean = targets.map(w => ({
      name: w.name,
      description: w.description || '',
      trigger_type: w.trigger_type || 'manual',
      ...(w.timer ? { timer: w.timer } : {}),
      ...(w.event_type ? { event_type: w.event_type } : {}),
      ...(w.event_conditions ? { event_conditions: w.event_conditions } : {}),
      actions: w.actions || [],
      flows: w.flows || [],
      ...(w.execution_config ? { execution_config: w.execution_config } : {}),
    }))
    setExportJsonText(JSON.stringify(clean.length === 1 ? clean[0] : clean, null, 2))
    setTransferDialogMode('export')
  }

  const handleImportWorkflowsJson = async () => {
    const rawText = importJsonText.trim()
    if (!rawText) {
      toast.warning('请粘贴工作流 JSON 或选择 JSON 文件')
      return
    }
    let parsed: unknown
    try {
      parsed = JSON.parse(rawText)
    } catch {
      toast.error('JSON 格式无效，请检查语法')
      return
    }
    const items = Array.isArray(parsed) ? parsed : parsed && typeof parsed === 'object' ? [parsed] : []
    const valid = items.filter(
      (it): it is Record<string, any> => Boolean(it && typeof it === 'object' && !Array.isArray(it) && String(it.name || '').trim()),
    )
    if (valid.length === 0) {
      toast.error('未找到包含有效 name 字段的工作流定义')
      return
    }
    setImportingJson(true)
    let okCount = 0
    let failCount = 0
    try {
      for (const item of valid) {
        try {
          const res: any = await api.post('workflow/', {
            name: String(item.name).trim(),
            description: String(item.description || ''),
            trigger_type: String(item.trigger_type || 'manual'),
            timer: item.timer || undefined,
            event_type: item.event_type || undefined,
            event_conditions: item.event_conditions || undefined,
            execution_config: item.execution_config || undefined,
            actions: Array.isArray(item.actions) ? item.actions : [],
            flows: Array.isArray(item.flows) ? item.flows : [],
          })
          if (res && res.success === false) failCount++
          else okCount++
        } catch {
          failCount++
        }
      }
      if (okCount > 0) {
        toast.success(`成功导入 ${okCount} 个工作流${failCount > 0 ? `（失败 ${failCount} 个）` : ''}`)
        setImportJsonText('')
        setTransferDialogMode(null)
        void queryClient.invalidateQueries({ queryKey: ['workflow'] })
      } else {
        toast.error('导入工作流失败')
      }
    } finally {
      setImportingJson(false)
    }
  }

  const deleteWfMut = useMutation({
    mutationFn: (id: string | number) => api.delete(`workflow/${id}`),
    onSuccess: () => {
      toast.success('已删除工作流')
      setDeleteTarget(null)
      if (editorWfId && deleteTarget && String(deleteTarget.id) === editorWfId) {
        setEditorWfId(null)
      }
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除失败'),
  })

  const runActionMut = useMutation({
    mutationFn: ({ id, op }: { id: string | number; op: 'run' | 'start' | 'pause' | 'reset' }) =>
      api.post(`workflow/${id}/${op}`),
    onSuccess: (_, vars) => {
      const msgMap = { run: '已触发立即执行', start: '已启用工作流', pause: '已暂停工作流', reset: '已重置状态' }
      toast.success(msgMap[vars.op])
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
  })

  const simulateMut = useMutation({
    mutationFn: async () => {
      const { actions, flows } = reactFlowToBackend(nodes, edges)
      return api.post<WorkflowSimulationResult | { data?: WorkflowSimulationResult }>('workflow/simulate', {
        workflow_id: editorWf?.id,
        scenario: simScenario,
        actions,
        flows,
      })
    },
    onSuccess: res => {
      const data = (res && 'nodes' in res ? res : (res as { data?: WorkflowSimulationResult })?.data) as
        | WorkflowSimulationResult
        | undefined
      if (!data) {
        toast.info('推演完成')
        return
      }
      setSimResult(data)
      setNodes(nds =>
        nds.map(n => {
          const nr = data.nodes?.[n.id]
          return nr ? { ...n, data: { ...n.data, simState: nr.state, simMessage: nr.message } } : n
        }),
      )
      setEdges(eds =>
        eds.map(e => {
          const er = data.edges?.[e.id]
          return er
            ? {
                ...e,
                animated: er.state === 'matched',
                style: {
                  stroke:
                    er.state === 'matched'
                      ? 'var(--status-ok)'
                      : er.state === 'failed'
                        ? 'var(--status-err)'
                        : 'var(--fg-muted)',
                },
                data: { ...e.data, simState: er.state, __meta: e.data?.__meta || {} },
              }
            : e
        }),
      )
      toast.success(data.summary || 'Dry-Run 模拟推演完成')
    },
    onError: err => toast.error(err instanceof Error ? err.message : '模拟推演失败'),
  })

  // 从卡片点「Dry-Run」直接打开画布并自动执行一次推演
  const triggerSimulate = simulateMut.mutate
  useEffect(() => {
    if (autoSimulateOnOpen && editorWf && nodes.length >= 0) {
      setAutoSimulateOnOpen(false)
      const t = window.setTimeout(() => triggerSimulate(), 160)
      return () => window.clearTimeout(t)
    }
  }, [autoSimulateOnOpen, editorWf, nodes.length, triggerSimulate])

  const openCanvasEditor = (wf: WorkflowItem, runDryRun = false) => {
    setEditorTab('canvas')
    setEditorWfId(String(wf.id))
    if (runDryRun) {
      setAutoSimulateOnOpen(true)
    }
  }

  // 计数与过滤
  const stateCounts = useMemo(() => {
    const counts: Record<'all' | WfStateCode, number> = { all: workflows.length, R: 0, W: 0, S: 0, F: 0, P: 0 }
    for (const w of workflows) {
      counts[normalizeWfState(w.state)] += 1
    }
    return counts
  }, [workflows])

  const filteredWorkflows = useMemo(() => {
    const q = search.trim().toLowerCase()
    return workflows.filter(wf => {
      if (stateFilter !== 'all' && normalizeWfState(wf.state) !== stateFilter) return false
      if (triggerFilter !== 'all' && (wf.trigger_type || 'manual').toLowerCase() !== triggerFilter) return false
      if (!q) return true
      return `${wf.name} ${wf.description || ''} ${wf.timer || ''} ${wf.event_type || ''}`.toLowerCase().includes(q)
    })
  }, [workflows, stateFilter, triggerFilter, search])

  const selectedNode = useMemo(() => nodes.find(n => n.id === selectedNodeId) || null, [nodes, selectedNodeId])
  const selectedEdge = useMemo(() => edges.find(e => e.id === selectedEdgeId) || null, [edges, selectedEdgeId])

  return (
    <div className="space-y-4">
      <HeaderTab
        items={[{ value: 'list', label: '全部工作流', icon: <WorkflowIcon />, badge: workflows.length || undefined }]}
        value="list"
        onChange={() => {}}
        append={
          <>
            <Button size="icon" variant="secondary" onClick={() => void listQ.refetch()} title="刷新工作流">
              <RefreshCw className={cn('h-3.5 w-3.5', listQ.isFetching && 'animate-spin')} />
            </Button>
            <Button
              size="sm"
              variant="secondary"
              onClick={() => {
                setImportJsonText('')
                setTransferDialogMode('import')
              }}
            >
              <Upload className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">导入</span>
            </Button>
            {workflows.length > 0 && (
              <Button size="sm" variant="secondary" onClick={() => openExportWorkflows(workflows)}>
                <Download className="h-3.5 w-3.5" />
                <span className="hidden sm:inline">导出</span>
              </Button>
            )}
            <Button size="sm" variant="secondary" onClick={() => setTemplateDialogOpen(true)}>
              <Sparkles className="h-3.5 w-3.5" />
              模板创建
            </Button>
            <Button
              size="sm"
              variant="primary"
              onClick={() =>
                setMetaDialogWf({
                  name: '',
                  description: '',
                  trigger_type: 'manual',
                  timer: '0 * * * *',
                })
              }
            >
              <Plus className="h-3.5 w-3.5" />
              新建工作流
            </Button>
          </>
        }
      />

      {/* 页内筛选条 */}
      {workflows.length > 0 && (
        <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
          <div className="mp-tab-groove inline-flex items-center gap-0.5 overflow-x-auto max-w-full mp-no-scrollbar self-start">
            {(
              [
                { id: 'all', label: '全部', count: stateCounts.all },
                { id: 'R', label: '运行中', count: stateCounts.R },
                { id: 'W', label: '就绪', count: stateCounts.W + stateCounts.S },
                { id: 'F', label: '失败', count: stateCounts.F },
                { id: 'P', label: '已暂停', count: stateCounts.P },
              ] as const
            ).map(item => (
              <button
                key={item.id}
                type="button"
                onClick={() => setStateFilter(item.id)}
                className={cn(
                  'h-[26px] px-2.5 rounded-[6px] text-xs font-medium inline-flex items-center gap-1.5 whitespace-nowrap transition-all cursor-pointer border',
                  stateFilter === item.id
                    ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                    : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                )}
              >
                <span>{item.label}</span>
                <span className="text-[11px] tabular-nums text-[var(--fg-muted)]">{item.count}</span>
              </button>
            ))}
          </div>

          <div className="flex items-center gap-2">
            <div className="w-[108px]">
              <Select
                value={triggerFilter}
                onValueChange={v => setTriggerFilter(v as typeof triggerFilter)}
                options={[
                  { value: 'all', label: '全部触发' },
                  { value: 'timer', label: '定时触发' },
                  { value: 'event', label: '事件触发' },
                  { value: 'manual', label: '手动触发' },
                ]}
                className="h-8 text-xs"
              />
            </div>
            <div className="relative w-44 sm:w-56">
              <Search className="h-3.5 w-3.5 text-[var(--fg-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
              <Input
                value={search}
                onChange={e => setSearch(e.target.value)}
                placeholder="搜索工作流..."
                className="pl-8 h-8 text-xs"
              />
            </div>
          </div>
        </div>
      )}

      {/* 1:1 WorkflowTaskCard 网格 */}
      {listQ.isLoading ? (
        <ProgressiveGrid minItemWidth={280} gap={14}>
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-[188px] w-full rounded-xl" />
          ))}
        </ProgressiveGrid>
      ) : filteredWorkflows.length === 0 ? (
        <div className="mp-card">
          <EmptyState
            icon={<WorkflowIcon className="h-8 w-8" />}
            title={workflows.length === 0 ? '暂无工作流' : '无匹配工作流'}
            action={
              workflows.length === 0 ? (
                <Button
                  size="sm"
                  variant="primary"
                  onClick={() => setMetaDialogWf({ name: '', description: '', trigger_type: 'manual' })}
                >
                  <Plus className="h-3.5 w-3.5" />
                  新建工作流
                </Button>
              ) : undefined
            }
          />
        </div>
      ) : (
        <ProgressiveGrid minItemWidth={280} gap={14}>
          {filteredWorkflows.map(wf => {
            const st = getWfStateMeta(wf.state)
            const trig = getTriggerLabel(wf)
            const segs = computeActionSegments(wf)
            const isPaused = st.code === 'P'
            const isRunning = st.code === 'R'

            return (
              <div key={wf.id} className="mp-hover-area">
                <div
                  onClick={() => openCanvasEditor(wf)}
                  className={cn(
                    'mp-card mp-hover-lift min-h-[184px] flex flex-col cursor-pointer overflow-hidden',
                    isPaused && 'opacity-85',
                  )}
                >
                  {/* 顶行：34×34 tonal 图标盒 + 名称 + 触发类型胶囊 + 状态胶囊 + 三点菜单 */}
                  <div className="px-3.5 pt-3.5 pb-2.5 border-b border-[var(--mp-hairline)] flex items-center gap-2.5 min-w-0">
                    <div
                      className={cn(
                        'h-[34px] w-[34px] rounded-[9px] inline-flex items-center justify-center shrink-0',
                        st.iconBoxClass,
                      )}
                    >
                      {trig.icon === 'timer' ? (
                        <Clock className="h-4 w-4" />
                      ) : trig.icon === 'event' ? (
                        <Zap className="h-4 w-4" />
                      ) : (
                        <Hand className="h-4 w-4" />
                      )}
                    </div>

                    <div className="min-w-0 flex-1">
                      <div className="text-[14.5px] font-semibold text-[var(--fg-primary)] truncate leading-snug">
                        {wf.name}
                      </div>
                      <div className="mt-0.5 flex items-center gap-1.5 min-w-0">
                        <span className="px-1.5 py-[1px] rounded text-[10.5px] font-medium bg-[var(--tile-bg)] text-[var(--fg-secondary)] shrink-0">
                          {trig.label}
                        </span>
                        <span
                          className={cn(
                            'text-[11.5px] text-[var(--fg-muted)] truncate',
                            trig.icon === 'timer' && 'font-mono',
                          )}
                          title={trig.detail}
                        >
                          {trig.detail}
                        </span>
                      </div>
                    </div>

                    <div className="flex items-center gap-1 shrink-0" onClick={e => e.stopPropagation()}>
                      <span
                        className={cn(
                          'h-[21px] px-2 rounded-full text-[11px] font-medium inline-flex items-center gap-1.5 leading-none',
                          st.pillClass,
                        )}
                      >
                        <span className={cn('h-[6px] w-[6px] rounded-full shrink-0', st.dotClass)} />
                        {st.label}
                      </span>

                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <button
                            type="button"
                            className="h-[26px] w-[26px] rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
                            title="更多操作"
                          >
                            <MoreVertical className="h-3.5 w-3.5" />
                          </button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem onSelect={() => setMetaDialogWf(wf)}>
                            <Edit3 className="h-3.5 w-3.5" />
                            编辑基本信息
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => openCanvasEditor(wf)}>
                            <Sliders className="h-3.5 w-3.5" />
                            编辑画布流程
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => openCanvasEditor(wf, true)}>
                            <FlaskConical className="h-3.5 w-3.5" />
                            Dry-Run 模拟推演
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => runActionMut.mutate({ id: wf.id, op: 'run' })}>
                            <Play className="h-3.5 w-3.5" />
                            立即执行
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => runActionMut.mutate({ id: wf.id, op: 'reset' })}>
                            <RotateCcw className="h-3.5 w-3.5" />
                            重置状态
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => openLogModal({ scope: 'workflow', search: wf.name })}>
                            <ScrollText className="h-3.5 w-3.5" />
                            查看运行日志
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => openExportWorkflows([wf])}>
                            <Download className="h-3.5 w-3.5" />
                            导出 JSON
                          </DropdownMenuItem>
                          <DropdownMenuSeparator />
                          <DropdownMenuItem danger onSelect={() => setDeleteTarget(wf)}>
                            <Trash2 className="h-3.5 w-3.5" />
                            删除工作流
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    </div>
                  </div>

                  {/* 中段：分段动作进度轨道 */}
                  <div className="mp-well mx-3.5 my-2.5 px-2.5 py-2 space-y-2">
                    <div className="flex items-center justify-between text-[11.5px] tabular-nums">
                      <span className="text-[var(--fg-muted)]">
                        动作进度{' '}
                        <strong className="font-mono font-semibold text-[var(--fg-primary)]">
                          {segs.finished} / {segs.total}
                        </strong>
                      </span>
                      <span className="text-[var(--fg-muted)]">
                        运行{' '}
                        <strong className="font-mono font-semibold text-[var(--fg-primary)]">
                          {wf.run_count ?? 0}
                        </strong>{' '}
                        次
                      </span>
                    </div>

                    <div className="flex items-center gap-[5px]">
                      {segs.segments.length === 0 ? (
                        <div className="h-[5px] flex-1 rounded-full bg-[var(--tile-hover-bg)]" />
                      ) : (
                        segs.segments.map((seg, idx) => (
                          <div
                            key={idx}
                            className={cn(
                              'h-[5px] flex-1 rounded-full transition-all',
                              seg === 'done' && st.barClass,
                              seg === 'running' &&
                                'bg-[var(--accent-primary)]/40 ring-1 ring-[var(--accent-primary)] animate-pulse',
                              seg === 'failed' && 'bg-[var(--status-err)]',
                              seg === 'pending' && 'bg-[var(--tile-hover-bg)]',
                            )}
                          />
                        ))
                      )}
                    </div>
                  </div>

                  {/* 底栏：状态时间 + 右侧 26px 紧凑操作组（启停 / 立即执行 / Dry-Run / 编辑画布） */}
                  <div className="mt-auto px-3.5 pb-3 pt-1 flex items-center justify-between gap-2">
                    <div className="min-w-0 flex-1 text-[11.5px] truncate">
                      {isRunning ? (
                        <span className="inline-flex items-center gap-1 text-[var(--accent-primary)] font-medium">
                          <Activity className="h-3 w-3 animate-pulse shrink-0" />
                          <span className="truncate">{wf.current_action || '正在执行节点...'}</span>
                        </span>
                      ) : st.code === 'F' && wf.result ? (
                        <span className="text-[var(--status-err)] truncate block" title={wf.result}>
                          {wf.result}
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-1 text-[var(--fg-muted)] tabular-nums">
                          <History className="h-3 w-3 shrink-0" />
                          {wf.last_time ? `上次 ${formatRelativeTime(wf.last_time)}` : '从未执行'}
                        </span>
                      )}
                    </div>

                    <div className="flex items-center gap-1 shrink-0" onClick={e => e.stopPropagation()}>
                      <button
                        type="button"
                        onClick={() => runActionMut.mutate({ id: wf.id, op: isPaused ? 'start' : 'pause' })}
                        title={isPaused ? '启用工作流' : '暂停工作流'}
                        className={cn(
                          'h-[26px] px-2 rounded-[7px] text-[11px] font-medium inline-flex items-center gap-1 transition-colors cursor-pointer',
                          isPaused
                            ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] hover:brightness-110'
                            : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        {isPaused ? <Play className="h-3 w-3" /> : <Pause className="h-3 w-3" />}
                        {isPaused ? '启用' : '暂停'}
                      </button>

                      <button
                        type="button"
                        onClick={() => runActionMut.mutate({ id: wf.id, op: 'run' })}
                        title="立即执行"
                        className="h-[26px] w-[26px] rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--status-ok)] hover:bg-[var(--status-ok-soft)] inline-flex items-center justify-center transition-colors cursor-pointer"
                      >
                        <Play className="h-3 w-3" />
                      </button>

                      <button
                        type="button"
                        onClick={() => openCanvasEditor(wf, true)}
                        title="Dry-Run 模拟推演"
                        className="h-[26px] w-[26px] rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--accent-primary)] hover:bg-[var(--accent-soft)] inline-flex items-center justify-center transition-colors cursor-pointer"
                      >
                        <FlaskConical className="h-3 w-3" />
                      </button>

                      <button
                        type="button"
                        onClick={() => openCanvasEditor(wf)}
                        title="编辑画布"
                        className="h-[26px] w-[26px] rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] inline-flex items-center justify-center transition-colors cursor-pointer"
                      >
                        <Sliders className="h-3 w-3" />
                      </button>
                    </div>
                  </div>
                </div>
              </div>
            )
          })}
        </ProgressiveGrid>
      )}

      {/* ==================== 大尺寸画布编辑器 + 执行历史弹窗 ==================== */}
      <Dialog open={Boolean(editorWf)} onOpenChange={open => (!open ? setEditorWfId(null) : undefined)}>
        <DialogContent size="full" className="p-0 overflow-hidden max-w-[95vw] h-[90vh]">
          {editorWf && (
            <>
              <DialogHeader className="px-4 py-3 flex flex-row items-center justify-between gap-3">
                <div className="flex items-center gap-3 min-w-0">
                  <DialogTitle className="truncate">{editorWf.name}</DialogTitle>
                  <div className="mp-tab-groove inline-flex items-center gap-0.5 shrink-0">
                    <button
                      type="button"
                      onClick={() => setEditorTab('canvas')}
                      className={cn(
                        'h-6 px-2.5 rounded-[5px] text-xs font-medium cursor-pointer border',
                        editorTab === 'canvas'
                          ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                          : 'border-transparent text-[var(--fg-secondary)]',
                      )}
                    >
                      画布编排
                    </button>
                    <button
                      type="button"
                      onClick={() => setEditorTab('history')}
                      className={cn(
                        'h-6 px-2.5 rounded-[5px] text-xs font-medium cursor-pointer border',
                        editorTab === 'history'
                          ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                          : 'border-transparent text-[var(--fg-secondary)]',
                      )}
                    >
                      概要与历史
                    </button>
                  </div>
                </div>

                <div className="flex items-center gap-1.5 mr-7 shrink-0">
                  <Button
                    size="xs"
                    variant="ghost"
                    onClick={() => openLogModal({ scope: 'workflow', search: editorWf.name })}
                  >
                    <ScrollText className="h-3.5 w-3.5" />
                    日志
                  </Button>
                  <Button
                    size="xs"
                    variant="secondary"
                    onClick={() => runActionMut.mutate({ id: editorWf.id, op: 'run' })}
                  >
                    <Play className="h-3.5 w-3.5" />
                    立即执行
                  </Button>
                  <Button
                    size="xs"
                    variant="primary"
                    loading={saveCanvasMut.isPending}
                    onClick={() => saveCanvasMut.mutate()}
                  >
                    <Save className="h-3.5 w-3.5" />
                    保存画布
                  </Button>
                </div>
              </DialogHeader>

              {editorTab === 'canvas' ? (
                <div className="flex-1 min-h-0 grid grid-cols-1 lg:grid-cols-[1fr_344px] overflow-hidden">
                  {/* 左侧画布区 */}
                  <div className="flex flex-col min-h-0 overflow-hidden border-r border-[var(--mp-hairline)]">
                    {/* 画布工具栏 */}
                    <div className="px-3 py-2 bg-[var(--bg-sidebar)] border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2 shrink-0">
                      <div className="flex items-center gap-2">
                        <div className="w-48">
                          <Select
                            value={addActionType}
                            onValueChange={setAddActionType}
                            options={WORKFLOW_ACTION_CATALOG.map(c => ({ value: c.type, label: c.name }))}
                            className="h-7.5 text-xs"
                          />
                        </div>
                        <Button size="xs" variant="secondary" onClick={addNodeToCanvas}>
                          <Plus className="h-3 w-3" />
                          添加节点
                        </Button>
                      </div>

                      <div className="flex items-center gap-1.5">
                        <div className="w-28">
                          <Select
                            value={simScenario}
                            onValueChange={v => setSimScenario(v as typeof simScenario)}
                            options={[
                              { value: 'normal', label: '标准推演' },
                              { value: 'live_dry_run', label: '实库演练' },
                              { value: 'empty_source', label: '空源测试' },
                              { value: 'empty_filter', label: '过滤全空' },
                            ]}
                            className="h-7.5 text-xs"
                          />
                        </div>
                        <Button
                          size="xs"
                          variant="secondary"
                          loading={simulateMut.isPending}
                          onClick={() => simulateMut.mutate()}
                        >
                          <FlaskConical className="h-3 w-3" />
                          模拟推演
                        </Button>
                      </div>
                    </div>

                    {/* React Flow 主画布 */}
                    <div className="flex-1 bg-[var(--bg-canvas)] relative min-h-[340px]">
                      <ReactFlow
                        nodes={nodes}
                        edges={edges}
                        nodeTypes={nodeTypes}
                        onNodesChange={onNodesChange}
                        onEdgesChange={onEdgesChange}
                        onConnect={onConnect}
                        onNodeClick={(_, node) => {
                          setSelectedNodeId(node.id)
                          setSelectedEdgeId(null)
                        }}
                        onEdgeClick={(_, edge) => {
                          setSelectedEdgeId(edge.id)
                          setSelectedNodeId(null)
                        }}
                        fitView
                      >
                        <Background variant={BackgroundVariant.Dots} gap={18} size={1} color="var(--border-strong)" />
                        <Controls />
                        <MiniMap
                          bgColor="var(--bg-surface)"
                          nodeColor="var(--bg-elevated)"
                          nodeStrokeColor="var(--border-strong)"
                          nodeStrokeWidth={2}
                          maskColor="rgba(19, 20, 24, 0.55)"
                          style={{
                            border: '1px solid var(--border-hairline)',
                            borderRadius: 8,
                          }}
                        />
                      </ReactFlow>
                    </div>

                    {/* Simulate 推演摘要条 */}
                    {simResult && (
                      <div className="px-3.5 py-2 border-t border-[var(--mp-hairline)] bg-[var(--bg-sidebar)] flex items-center justify-between gap-3 text-xs shrink-0">
                        <div className="flex items-center gap-2 min-w-0">
                          <Badge tone={simResult.success ? 'ok' : 'err'}>{formatSimScenarioLabel(simResult.scenario)}</Badge>
                          <span className="text-[var(--fg-primary)] truncate">{simResult.summary}</span>
                        </div>
                        <span className="font-mono text-[11px] text-[var(--fg-muted)] shrink-0 tabular-nums">
                          {simResult.execution_order.length} 步
                        </span>
                      </div>
                    )}
                  </div>

                  {/* 右侧属性检查器 */}
                  <div className="p-4 overflow-y-auto bg-[var(--bg-surface)] space-y-4">
                    {selectedNode ? (
                      <>
                        <div className="flex items-center justify-between">
                          <h3 className="text-[13px] font-semibold text-[var(--fg-primary)]">节点参数</h3>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="h-7 w-7"
                            onClick={() => {
                              setNodes(nds => nds.filter(n => n.id !== selectedNode.id))
                              setEdges(eds => eds.filter(e => e.source !== selectedNode.id && e.target !== selectedNode.id))
                              setSelectedNodeId(null)
                            }}
                            title="删除节点"
                          >
                            <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                          </Button>
                        </div>
                        <div className="space-y-3">
                          <div>
                            <Label>名称</Label>
                            <Input
                              value={selectedNode.data.label}
                              onChange={e =>
                                setNodes(nds =>
                                  nds.map(n =>
                                    n.id === selectedNode.id
                                      ? { ...n, data: { ...n.data, label: e.target.value } }
                                      : n,
                                  ),
                                )
                              }
                            />
                          </div>
                          <div>
                            <Label>动作类型</Label>
                            <Input value={selectedNode.data.actionType} disabled className="font-mono text-xs" />
                          </div>

                          {/* 可视化结构化参数表单编辑器（含可折叠高级 JSON） */}
                          <WorkflowActionForm
                            nodeId={selectedNode.id}
                            actionType={selectedNode.data.actionType}
                            params={selectedNode.data.params || {}}
                            onChange={nextParams =>
                              setNodes(nds =>
                                nds.map(n =>
                                  n.id === selectedNode.id ? { ...n, data: { ...n.data, params: nextParams } } : n,
                                ),
                              )
                            }
                          />

                          {/* 节点运行策略区：失败策略 / 重试次数 / 重试间隔 / 超时秒数 */}
                          {(() => {
                            const policy = readNodeRuntimePolicy(selectedNode.data.__meta)
                            const updatePolicy = (patch: Partial<ReturnType<typeof readNodeRuntimePolicy>>) => {
                              setNodes(nds =>
                                nds.map(n =>
                                  n.id === selectedNode.id
                                    ? {
                                        ...n,
                                        data: {
                                          ...n.data,
                                          __meta: applyNodeRuntimePolicy(n.data.__meta, patch),
                                        },
                                      }
                                    : n,
                                ),
                              )
                            }
                            return (
                              <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2.5">
                                <div className="flex items-center gap-1.5 text-xs font-semibold text-[var(--fg-primary)]">
                                  <ShieldAlert className="h-3.5 w-3.5 text-[var(--accent-primary)]" />
                                  节点运行策略
                                </div>
                                <div>
                                  <Label>失败策略</Label>
                                  <Select
                                    value={policy.fail_policy}
                                    onValueChange={v =>
                                      updatePolicy({ fail_policy: v === 'continue' ? 'continue' : 'abort' })
                                    }
                                    options={[
                                      { value: 'abort', label: '失败中止 (abort)' },
                                      { value: 'continue', label: '忽略失败继续 (continue)' },
                                    ]}
                                  />
                                </div>
                                <div className="grid grid-cols-3 gap-2">
                                  <div>
                                    <Label>重试次数</Label>
                                    <Input
                                      type="number"
                                      min={0}
                                      max={10}
                                      value={policy.max_attempts}
                                      onChange={e => updatePolicy({ max_attempts: Math.max(0, Number(e.target.value) || 0) })}
                                      className="font-mono text-xs"
                                    />
                                  </div>
                                  <div>
                                    <Label>重试间隔(s)</Label>
                                    <Input
                                      type="number"
                                      min={0}
                                      value={policy.retry_interval}
                                      onChange={e => updatePolicy({ retry_interval: Math.max(0, Number(e.target.value) || 0) })}
                                      className="font-mono text-xs"
                                    />
                                  </div>
                                  <div>
                                    <Label>超时(s)</Label>
                                    <Input
                                      type="number"
                                      min={0}
                                      value={policy.timeout}
                                      onChange={e => updatePolicy({ timeout: Math.max(0, Number(e.target.value) || 0) })}
                                      placeholder="0=默认"
                                      className="font-mono text-xs"
                                    />
                                  </div>
                                </div>
                              </div>
                            )
                          })()}
                        </div>
                      </>
                    ) : selectedEdge ? (
                      <div className="space-y-3">
                        <div className="flex items-center justify-between">
                          <h3 className="text-[13px] font-semibold text-[var(--fg-primary)]">连线条件</h3>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="h-7 w-7"
                            onClick={() => {
                              setEdges(eds => eds.filter(e => e.id !== selectedEdge.id))
                              setSelectedEdgeId(null)
                            }}
                            title="删除连线"
                          >
                            <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                          </Button>
                        </div>
                        <div>
                          <Label>条件表达式</Label>
                          <Input
                            value={selectedEdge.data?.condition || ''}
                            onChange={e =>
                              setEdges(eds =>
                                eds.map(ed =>
                                  ed.id === selectedEdge.id
                                    ? {
                                        ...ed,
                                        label: e.target.value,
                                        data: { ...ed.data, condition: e.target.value, __meta: ed.data?.__meta || {} },
                                      }
                                    : ed,
                                ),
                              )
                            }
                            placeholder="torrents.count > 0"
                            className="font-mono text-xs"
                          />
                        </div>
                      </div>
                    ) : (
                      <div className="space-y-3">
                        <h3 className="text-[13px] font-semibold text-[var(--fg-primary)]">工作流概要</h3>
                        <div className="mp-well p-3 space-y-1.5 text-xs text-[var(--fg-secondary)]">
                          <div className="font-medium text-[var(--fg-primary)]">{editorWf.name}</div>
                          {editorWf.description && <div>{editorWf.description}</div>}
                          <div>触发：{getTriggerLabel(editorWf).detail}</div>
                          <div className="tabular-nums">节点数：{nodes.length} · 连线数：{edges.length}</div>
                          <div className="tabular-nums">累计运行：{editorWf.run_count ?? 0} 次</div>
                        </div>
                        <p className="text-xs text-[var(--fg-muted)] leading-5">
                          点击画布中的节点或连线编辑参数与分支条件，完成后点击右上角「保存画布」。
                        </p>
                      </div>
                    )}
                  </div>
                </div>
              ) : (
                <DialogBody className="space-y-4">
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                    <div className="mp-well p-3.5">
                      <div className="text-[11px] text-[var(--fg-muted)]">当前状态</div>
                      <div className="mt-1 text-sm font-semibold text-[var(--fg-primary)]">
                        {getWfStateMeta(editorWf.state).label}
                      </div>
                    </div>
                    <div className="mp-well p-3.5">
                      <div className="text-[11px] text-[var(--fg-muted)]">累计运行</div>
                      <div className="mt-1 text-sm font-semibold font-mono tabular-nums text-[var(--fg-primary)]">
                        {editorWf.run_count ?? 0} 次
                      </div>
                    </div>
                    <div className="mp-well p-3.5">
                      <div className="text-[11px] text-[var(--fg-muted)]">最近执行时间</div>
                      <div className="mt-1 text-sm font-semibold tabular-nums text-[var(--fg-primary)]">
                        {editorWf.last_time ? formatRelativeTime(editorWf.last_time) : '从未执行'}
                      </div>
                    </div>
                  </div>

                  {editorWf.result && (
                    <div className="mp-well p-3.5 space-y-1">
                      <div className="text-xs font-medium text-[var(--fg-secondary)]">最近执行结果</div>
                      <div className="font-mono text-xs text-[var(--fg-primary)] whitespace-pre-wrap break-all">
                        {editorWf.result}
                      </div>
                    </div>
                  )}

                  {simResult && (
                    <div className="mp-well p-3.5 space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="text-xs font-semibold text-[var(--fg-primary)]">
                          最近 Dry-Run 推演轨迹（{formatSimScenarioLabel(simResult.scenario)}）
                        </span>
                        <Badge tone={simResult.success ? 'ok' : 'err'}>
                          {simResult.success ? '推演通过' : '推演异常'}
                        </Badge>
                      </div>
                      <div className="divide-y divide-[var(--mp-hairline)]">
                        {simResult.execution_order.map((nodeId, idx) => {
                          const nodeRes = simResult.nodes[nodeId]
                          if (!nodeRes) return null
                          return (
                            <div key={nodeId} className="py-2 flex items-center justify-between gap-2 text-xs">
                              <div className="flex items-center gap-2 min-w-0">
                                <span className="font-mono text-[11px] text-[var(--fg-muted)]">#{idx + 1}</span>
                                <span className="font-medium text-[var(--fg-primary)] truncate">{nodeRes.name}</span>
                                <span className="text-[var(--fg-muted)] truncate">{nodeRes.message}</span>
                              </div>
                              <Badge
                                tone={
                                  nodeRes.state === 'success'
                                    ? 'ok'
                                    : nodeRes.state === 'failed'
                                      ? 'err'
                                      : 'warn'
                                }
                              >
                                {formatTransferStateLabel(nodeRes.state)}
                              </Badge>
                            </div>
                          )
                        })}
                      </div>
                    </div>
                  )}
                </DialogBody>
              )}
            </>
          )}
        </DialogContent>
      </Dialog>

      {/* 新建 / 编辑工作流基本信息弹窗 */}
      <Dialog open={Boolean(metaDialogWf)} onOpenChange={open => (!open ? setMetaDialogWf(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>{metaDialogWf?.id ? '编辑工作流信息' : '新建工作流'}</DialogTitle>
          </DialogHeader>
          {metaDialogWf && (
            <DialogBody className="space-y-3.5">
              <div>
                <Label>名称</Label>
                <Input
                  value={metaDialogWf.name || ''}
                  onChange={e => setMetaDialogWf({ ...metaDialogWf, name: e.target.value })}
                  placeholder="例如 每日番剧 RSS 追更"
                />
              </div>
              <div>
                <Label>描述</Label>
                <Input
                  value={metaDialogWf.description || ''}
                  onChange={e => setMetaDialogWf({ ...metaDialogWf, description: e.target.value })}
                  placeholder="可选备注"
                />
              </div>
              <div>
                <Label>触发方式</Label>
                <Select
                  value={metaDialogWf.trigger_type || 'manual'}
                  onValueChange={v => setMetaDialogWf({ ...metaDialogWf, trigger_type: v })}
                  options={[
                    { value: 'manual', label: '手动触发' },
                    { value: 'timer', label: '定时触发 (Cron)' },
                    { value: 'event', label: '事件触发' },
                  ]}
                />
              </div>
              {metaDialogWf.trigger_type === 'timer' && (
                <div>
                  <Label>Cron 表达式</Label>
                  <Input
                    value={metaDialogWf.timer || ''}
                    onChange={e => setMetaDialogWf({ ...metaDialogWf, timer: e.target.value })}
                    placeholder="0 * * * *"
                    className="font-mono text-xs"
                  />
                </div>
              )}
              {metaDialogWf.trigger_type === 'event' && (
                <div>
                  <Label>监听事件名</Label>
                  <Input
                    value={metaDialogWf.event_type || ''}
                    onChange={e => setMetaDialogWf({ ...metaDialogWf, event_type: e.target.value })}
                    placeholder="transfer.complete"
                    className="font-mono text-xs"
                  />
                </div>
              )}
            </DialogBody>
          )}
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setMetaDialogWf(null)}>
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={!metaDialogWf?.name?.trim()}
              loading={saveMetaMut.isPending}
              onClick={() => metaDialogWf && saveMetaMut.mutate(metaDialogWf)}
            >
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 内置工作流模板一键创建弹窗 */}
      <WorkflowTemplateDialog
        open={templateDialogOpen}
        onOpenChange={setTemplateDialogOpen}
        creating={createFromTemplateMut.isPending}
        onCreateFromTemplate={payload => createFromTemplateMut.mutate(payload)}
      />

      {/* 工作流 JSON 导入 / 导出弹窗 */}
      <Dialog
        open={Boolean(transferDialogMode)}
        onOpenChange={open => (!open ? setTransferDialogMode(null) : undefined)}
      >
        <DialogContent size="md">
          <DialogHeader>
            <DialogTitle>{transferDialogMode === 'import' ? '导入工作流 JSON' : '导出工作流 JSON'}</DialogTitle>
            <DialogDescription>
              {transferDialogMode === 'import'
                ? '粘贴单个工作流对象或工作流数组 JSON，或从本地 .json 文件导入。'
                : '复制下方标准 JSON 备份或下载为 .json 文件，可随时在其他实例中无损还原。'}
            </DialogDescription>
          </DialogHeader>
          <DialogBody className="space-y-3">
            {transferDialogMode === 'import' ? (
              <>
                <div className="flex items-center justify-between gap-2">
                  <Label className="mb-0">工作流定义 JSON</Label>
                  <div>
                    <input
                      ref={importFileRef}
                      type="file"
                      accept="application/json,.json"
                      className="hidden"
                      onChange={e => {
                        const file = e.target.files?.[0]
                        e.target.value = ''
                        if (!file) return
                        const reader = new FileReader()
                        reader.onload = () => {
                          if (typeof reader.result === 'string') {
                            setImportJsonText(reader.result)
                          }
                        }
                        reader.readAsText(file)
                      }}
                    />
                    <Button size="xs" variant="secondary" onClick={() => importFileRef.current?.click()}>
                      <Upload className="h-3 w-3" />
                      选择文件
                    </Button>
                  </div>
                </div>
                <Textarea
                  rows={10}
                  value={importJsonText}
                  onChange={e => setImportJsonText(e.target.value)}
                  placeholder='{"name": "我的工作流", "trigger_type": "timer", "timer": "0 * * * *", "actions": [], "flows": []}'
                  className="font-mono text-xs"
                />
              </>
            ) : (
              <Textarea rows={12} readOnly value={exportJsonText} className="font-mono text-xs" />
            )}
          </DialogBody>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setTransferDialogMode(null)}>
              关闭
            </Button>
            {transferDialogMode === 'import' ? (
              <Button variant="primary" size="sm" loading={importingJson} onClick={() => void handleImportWorkflowsJson()}>
                <Upload className="h-3.5 w-3.5" />
                确认导入
              </Button>
            ) : (
              <>
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={() => {
                    void navigator.clipboard?.writeText(exportJsonText)
                    toast.success('已复制工作流 JSON')
                  }}
                >
                  <Copy className="h-3.5 w-3.5" />
                  复制 JSON
                </Button>
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => {
                    const blob = new Blob([exportJsonText], { type: 'application/json;charset=utf-8' })
                    const url = URL.createObjectURL(blob)
                    const a = document.createElement('a')
                    a.href = url
                    a.download = `moviepilot-workflows-${new Date().toISOString().slice(0, 10)}.json`
                    a.click()
                    URL.revokeObjectURL(url)
                    toast.success('已下载 JSON 备份文件')
                  }}
                >
                  <Download className="h-3.5 w-3.5" />
                  下载文件
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 删除工作流确认弹窗 */}
      <Dialog open={Boolean(deleteTarget)} onOpenChange={open => (!open ? setDeleteTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>删除工作流</DialogTitle>
            <DialogDescription>确认删除工作流「{deleteTarget?.name}」？此操作不可恢复。</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setDeleteTarget(null)}>
              取消
            </Button>
            <Button
              variant="danger"
              size="sm"
              loading={deleteWfMut.isPending}
              onClick={() => deleteTarget && deleteWfMut.mutate(deleteTarget.id)}
            >
              确认删除
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
