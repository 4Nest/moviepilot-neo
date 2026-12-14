import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  ReactFlow,
  ReactFlowProvider,
  addEdge,
  useEdgesState,
  useNodesState,
  useReactFlow,
  type Connection,
  type Edge,
  type Node,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import {
  Activity,
  AlertCircle,
  AlertTriangle,
  ArrowRight,
  ChevronDown,
  ChevronUp,
  Clock,
  Copy,
  Download,
  Edit3,
  Eraser,
  FlaskConical,
  GitBranch,
  Hand,
  History,
  Info,
  LayoutGrid,
  Link2,
  Maximize2,
  MoreVertical,
  PanelLeftClose,
  PanelLeftOpen,
  Pause,
  Play,
  Plus,
  Redo2,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  ShieldAlert,
  Sliders,
  Sparkles,
  Trash2,
  Undo2,
  Upload,
  Workflow as WorkflowIcon,
  X,
  Zap,
} from 'lucide-react'
import {
  Badge,
  Button,
  DangerConfirmDialog,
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
  InlineNote,
  Input,
  Label,
  NumberInput,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
  SegmentedControl,
  Select,
  Skeleton,
  Textarea,
  cn,
  formatRelativeTime,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import { copyTextToClipboard } from '@/lib/clipboard'
import { formatWorkflowScenarioLabel } from '@/lib/displayLabels'
import type { WorkflowItem, WorkflowSimulationResult } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'
import {
  WORKFLOW_ACTION_CATALOG,
  WORKFLOW_CATEGORY_META,
  WORKFLOW_CATEGORY_ORDER,
  WORKFLOW_HANDLE_IN,
  WORKFLOW_HANDLE_OUT,
  applyNodeRuntimePolicy,
  autoLayoutWorkflowNodes,
  backendToReactFlow,
  buildStyledWorkflowEdge,
  findWorkflowActionCatalog,
  getWorkflowActionCategory,
  normalizeWorkflowActionType,
  orderWorkflowActionsForPreview,
  reactFlowToBackend,
  readNodeRuntimePolicy,
  type BackendAction,
  type BackendFlow,
  type WorkflowEdgeData,
  type WorkflowNodeData,
} from './workflowAdapter'
import { WORKFLOW_DRAG_MIME, WorkflowActionIcon, WorkflowActionNode, WorkflowNodePalette } from './WorkflowNodeCard'
import { WorkflowActionForm, type WorkflowActionJsonDraft } from './WorkflowActionForm'
import { WorkflowTemplateDialog } from './WorkflowTemplateDialog'
import { describeCron } from './cronDescribe'

const nodeTypes = { workflowAction: WorkflowActionNode }

const EDGE_CONDITION_PRESETS = [
  { label: '有候选资源', expr: 'torrents.count > 0' },
  { label: '有候选媒体', expr: 'medias.count > 0' },
  { label: '有扫描文件', expr: 'fileitems.count > 0' },
  { label: '上步产出非空', expr: 'last.torrents.count > 0' },
]

type SimScenario = 'live_dry_run' | 'normal' | 'empty_source' | 'empty_filter'

interface SimScenarioMeta {
  value: SimScenario
  label: string
  safetyTag: string
  tone: 'info' | 'warn' | 'neutral'
  description: string
}

const SIM_SCENARIO_OPTIONS: SimScenarioMeta[] = [
  {
    value: 'normal',
    label: '标准推演',
    safetyTag: '纯内存模拟',
    tone: 'info',
    description: '使用内置样本数据在内存中推演链路与条件分支，不发起外部网络请求，无任何写入副作用。',
  },
  {
    value: 'live_dry_run',
    label: '实库演练',
    safetyTag: '只读拉取 · 拦截写入',
    tone: 'warn',
    description: '实时拉取真实 RSS/站点/媒体库数据以验证过滤命中，但自动拦截下载、订阅、整理、刮削与通知等写入动作。',
  },
  {
    value: 'empty_source',
    label: '空源测试',
    safetyTag: '纯内存模拟',
    tone: 'neutral',
    description: '模拟数据源节点返回空列表，用于验证空数据时的条件短路与异常处理分支，无外部副作用。',
  },
  {
    value: 'empty_filter',
    label: '过滤全空',
    safetyTag: '纯内存模拟',
    tone: 'neutral',
    description: '模拟资源全部被过滤规则淘汰，用于确认下游下载或通知节点不会在空列表下误触发，无外部副作用。',
  },
]

const SIM_SCENARIO_MAP = new Map<SimScenario, SimScenarioMeta>(SIM_SCENARIO_OPTIONS.map(o => [o.value, o]))

function formatWorkflowSimNodeStateLabel(state?: string): string {
  switch ((state || '').toLowerCase()) {
    case 'success':
      return '通过'
    case 'failed':
      return '失败'
    case 'skipped':
      return '已跳过'
    case 'unreached':
      return '未到达'
    default:
      return state || '未知'
  }
}

function getWorkflowSimNodeStateTone(state?: string): 'ok' | 'err' | 'warn' | 'neutral' {
  switch ((state || '').toLowerCase()) {
    case 'success':
      return 'ok'
    case 'failed':
      return 'err'
    case 'skipped':
      return 'warn'
    default:
      return 'neutral'
  }
}

function formatSimDiagnosticLevelLabel(level?: string): string {
  switch ((level || '').toLowerCase()) {
    case 'error':
      return '错误'
    case 'warning':
      return '警告'
    default:
      return '提示'
  }
}

function getSimDiagnosticLevelTone(level?: string): 'err' | 'warn' | 'info' {
  switch ((level || '').toLowerCase()) {
    case 'error':
      return 'err'
    case 'warning':
      return 'warn'
    default:
      return 'info'
  }
}

interface CanvasHistorySnapshot {
  nodes: Node<WorkflowNodeData>[]
  edges: Edge<WorkflowEdgeData>[]
}

const MAX_CANVAS_HISTORY = 50

function cloneCanvasSnapshot(
  nodes: Node<WorkflowNodeData>[],
  edges: Edge<WorkflowEdgeData>[],
): CanvasHistorySnapshot {
  return {
    nodes: nodes.map(n => ({
      ...structuredClone(n),
      selected: false,
    })),
    edges: edges.map(e => ({
      ...structuredClone(e),
      selected: false,
    })),
  }
}

function isEditableKeyboardTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  const tag = target.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
  if (target.isContentEditable) return true
  return Boolean(target.closest('[contenteditable="true"]'))
}

/** 与后端 internal/domain/events.go、internal/workflow/actions.go 及 cmd/mp-neo/app.go 常量严格对齐的触发事件清单 */
export const WORKFLOW_TRIGGER_EVENTS: Array<{ value: string; label: string }> = [
  { value: 'transfer.complete', label: '整理完成' },
  { value: 'transfer.failed', label: '整理失败' },
  { value: 'cloud.uploaded', label: '云盘上传完成' },
  { value: 'cloud.life_event', label: '115 增量事件' },
  { value: 'cloud.guard_tripped', label: '云盘风控熔断' },
  { value: 'strm.updated', label: 'STRM 文件更新' },
  { value: 'strm.deleted', label: 'STRM 文件删除' },
  { value: 'subscribe.added', label: '新增订阅' },
  { value: 'subscribe.modified', label: '订阅变更' },
  { value: 'subscribe.complete', label: '订阅完成' },
  { value: 'subscribe.deleted', label: '订阅删除' },
  { value: 'download.added', label: '添加下载任务' },
  { value: 'download.failed', label: '下载失败' },
  { value: 'mediaserver.refresh', label: '媒体库刷新' },
  { value: 'mediaserver.emby_delete_pending', label: 'Emby 待删确认' },
  { value: 'webhook.received', label: '收到 Webhook' },
  { value: 'site.auth_changed', label: '站点认证变更' },
  { value: 'site.health_tripped', label: '站点健康熔断' },
  { value: 'auth.intercept', label: '认证拦截' },
  { value: 'subscribe.intercept', label: '订阅拦截' },
  { value: 'message.action', label: '消息交互动作' },
  { value: 'notice.message', label: '通知消息派发' },
  { value: 'plugin.reloaded', label: '插件已重载' },
  { value: 'config.updated', label: '系统配置更新' },
  { value: 'system.error', label: '系统异常' },
  { value: 'workflow.execution', label: '工作流派发事件' },
  { value: 'words.sync', label: '远程词表同步完成' },
]

const WORKFLOW_TRIGGER_EVENT_MAP = new Map(WORKFLOW_TRIGGER_EVENTS.map(ev => [ev.value, ev.label]))
const CUSTOM_EVENT_SENTINEL = '__custom__'

function serializeCanvasSnapshot(nodes: Node<WorkflowNodeData>[], edges: Edge<WorkflowEdgeData>[]): string {
  const normalizedEdges = edges.map(edge =>
    edge.data?.simState !== undefined ? { ...edge, animated: Boolean(edge.data?.__meta?.animated) } : edge,
  )
  return JSON.stringify(reactFlowToBackend(nodes, normalizedEdges))
}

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
} {
  const code = normalizeWfState(state)
  switch (code) {
    case 'R':
      return {
        code,
        label: '运行中',
        pillClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
        dotClass: 'bg-[var(--accent-primary)] mp-dot-pulse',
        iconBoxClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
      }
    case 'S':
      return {
        code,
        label: '正常',
        pillClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
        dotClass: 'bg-[var(--status-ok)]',
        iconBoxClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
      }
    case 'F':
      return {
        code,
        label: '失败',
        pillClass: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
        dotClass: 'bg-[var(--status-err)]',
        iconBoxClass: 'bg-[var(--status-err-soft)] text-[var(--status-err)]',
      }
    case 'P':
      return {
        code,
        label: '已暂停',
        pillClass: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
        dotClass: 'bg-[var(--fg-muted)]',
        iconBoxClass: 'bg-[var(--tile-bg)] text-[var(--fg-muted)]',
      }
    default:
      return {
        code: 'W',
        label: '就绪',
        pillClass: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
        dotClass: 'bg-[var(--status-info)]',
        iconBoxClass: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
      }
  }
}

function getTriggerLabel(wf: WorkflowItem): { label: string; detail: string; icon: 'timer' | 'event' | 'manual'; title?: string } {
  const t = (wf.trigger_type || 'manual').toLowerCase()
  if (t === 'timer') {
    const cronInfo = wf.timer ? describeCron(wf.timer) : null
    return {
      label: '定时',
      detail: wf.timer || '定时触发',
      icon: 'timer',
      title: cronInfo?.valid ? `${cronInfo.description}${cronInfo.nextRunText ? ` · 下次 ${cronInfo.nextRunText}` : ''}` : wf.timer,
    }
  }
  if (t === 'event') {
    const condCount = wf.event_conditions ? Object.keys(wf.event_conditions).length : 0
    const evZh = wf.event_type ? WORKFLOW_TRIGGER_EVENT_MAP.get(wf.event_type) : undefined
    const evText = evZh ? `${evZh}（${wf.event_type}）` : wf.event_type || '系统事件'
    return {
      label: '事件',
      detail: `${evText}${condCount > 0 ? ` · ${condCount} 条件` : ''}`,
      icon: 'event',
    }
  }
  return { label: '手动', detail: '手动触发', icon: 'manual' }
}

type StepStatus = 'done' | 'running' | 'failed' | 'pending'

interface PreviewStep {
  id: string
  name: string
  actionType: string
  status: StepStatus
}

function computeActionStepPreview(wf: WorkflowItem): { steps: PreviewStep[]; total: number; flowCount: number } {
  const ordered = orderWorkflowActionsForPreview(wf.actions, wf.flows).filter(
    act => normalizeWorkflowActionType(act.type) !== 'NoteAction',
  )
  const flowCount = Array.isArray(wf.flows) ? wf.flows.length : 0
  const total = ordered.length
  if (total === 0) {
    return { steps: [], total: 0, flowCount }
  }
  const code = normalizeWfState(wf.state)
  const currentId = wf.current_action ? String(wf.current_action) : ''
  const currentIdx = currentId
    ? ordered.findIndex(a => String(a.id) === currentId || String(a.name) === currentId)
    : -1

  const completedCount =
    typeof wf.execution_state?.completed_count === 'number'
      ? Math.min(total, wf.execution_state.completed_count)
      : 0

  const steps: PreviewStep[] = ordered.map((act, idx) => {
    let status: StepStatus = 'pending'
    if (code === 'S') {
      status = 'done'
    } else if (code === 'R') {
      const activeIdx = currentIdx >= 0 ? currentIdx : 0
      status = idx < activeIdx ? 'done' : idx === activeIdx ? 'running' : 'pending'
    } else if (code === 'F') {
      const failIdx = currentIdx >= 0 ? currentIdx : total - 1
      status = idx < failIdx ? 'done' : idx === failIdx ? 'failed' : 'pending'
    } else {
      status = idx < completedCount ? 'done' : 'pending'
    }
    const catalog = findWorkflowActionCatalog(act.type)
    return {
      id: String(act.id || idx),
      name: String(act.name || catalog?.name || act.type || `步骤 ${idx + 1}`),
      actionType: String(act.type || ''),
      status,
    }
  })
  return { steps, total, flowCount }
}

function createWorkflowNode(actionType: string, position: { x: number; y: number }): Node<WorkflowNodeData> {
  const spec = findWorkflowActionCatalog(actionType) || WORKFLOW_ACTION_CATALOG[0]
  const id = `action_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 5)}`
  return {
    id,
    type: 'workflowAction',
    position: { x: Math.round(position.x), y: Math.round(position.y) },
    data: {
      label: spec.name,
      actionType: spec.type,
      description: spec.description,
      params: structuredClone(spec.defaultData),
      __meta: { id, type: spec.type, name: spec.name, fail_policy: 'abort' },
    },
  }
}

interface WorkflowCanvasWorkspaceProps {
  editorWf: WorkflowItem
  nodes: Node<WorkflowNodeData>[]
  edges: Edge<WorkflowEdgeData>[]
  setNodes: React.Dispatch<React.SetStateAction<Node<WorkflowNodeData>[]>>
  setEdges: React.Dispatch<React.SetStateAction<Edge<WorkflowEdgeData>[]>>
  onNodesChange: ReturnType<typeof useNodesState<Node<WorkflowNodeData>>>[2]
  onEdgesChange: ReturnType<typeof useEdgesState<Edge<WorkflowEdgeData>>>[2]
  selectedNodeId: string | null
  selectedEdgeId: string | null
  setSelectedNodeId: (id: string | null) => void
  setSelectedEdgeId: (id: string | null) => void
  simScenario: SimScenario
  setSimScenario: (s: SimScenario) => void
  simResult: WorkflowSimulationResult | null
  onClearSim: () => void
  simPending: boolean
  onRunSim: () => void
  canUndo: boolean
  canRedo: boolean
  onUndo: () => void
  onRedo: () => void
  onRecordHistory: (snapshot?: CanvasHistorySnapshot) => void
  onDeleteElements: (nodeIds: string[], edgeIds: string[]) => void
  undoBanner: { message: string } | null
  onUndoBannerUndo: () => void
  onDismissUndoBanner: () => void
  nodeJsonErrors: Record<string, string>
  nodeInvalidDrafts: Record<string, WorkflowActionJsonDraft>
  onNodeJsonErrorChange: (nodeId: string, error: string | null) => void
  onNodeInvalidDraftChange: (nodeId: string, draft: WorkflowActionJsonDraft | null) => void
  pendingFocusNodeId: string | null
  onPendingFocusHandled: () => void
}

/**
 * n8n / Dify 三栏专业画布工作台（内嵌于 ReactFlowProvider，支持拖放坐标换算、Undo/Redo 与诊断节点聚焦）。
 */
function WorkflowCanvasWorkspace({
  editorWf,
  nodes,
  edges,
  setNodes,
  setEdges,
  onNodesChange,
  onEdgesChange,
  selectedNodeId,
  selectedEdgeId,
  setSelectedNodeId,
  setSelectedEdgeId,
  simScenario,
  setSimScenario,
  simResult,
  onClearSim,
  simPending,
  onRunSim,
  canUndo,
  canRedo,
  onUndo,
  onRedo,
  onRecordHistory,
  onDeleteElements,
  undoBanner,
  onUndoBannerUndo,
  onDismissUndoBanner,
  nodeJsonErrors,
  nodeInvalidDrafts,
  onNodeJsonErrorChange,
  onNodeInvalidDraftChange,
  pendingFocusNodeId,
  onPendingFocusHandled,
}: WorkflowCanvasWorkspaceProps) {
  const inspectorId = useId()
  const { screenToFlowPosition, fitView } = useReactFlow()
  const [paletteOpen, setPaletteOpen] = useState(() =>
    typeof window === 'undefined' ? true : window.innerWidth >= 1024,
  )
  const [diagnosticsExpanded, setDiagnosticsExpanded] = useState(false)
  const [upstreamCandidateId, setUpstreamCandidateId] = useState('')
  const [downstreamCandidateId, setDownstreamCandidateId] = useState('')
  const dragStartRef = useRef<{
    snapshot: CanvasHistorySnapshot
    positions: Map<string, { x: number; y: number }>
  } | null>(null)

  const focusNodeById = useCallback(
    (nodeId: string) => {
      if (!nodes.some(n => n.id === nodeId)) return
      setSelectedNodeId(nodeId)
      setSelectedEdgeId(null)
      window.setTimeout(() => {
        void fitView({ nodes: [{ id: nodeId }], padding: 0.45, duration: 260, maxZoom: 1.25 })
      }, 40)
    },
    [fitView, nodes, setSelectedEdgeId, setSelectedNodeId],
  )

  // 切换工作流时自动适配视图
  useEffect(() => {
    const t = window.setTimeout(() => {
      void fitView({ padding: 0.22, duration: 220 })
    }, 60)
    return () => window.clearTimeout(t)
  }, [editorWf.id, fitView])

  // 处理来自「运行概要与推演」Tab 跨页聚焦请求
  useEffect(() => {
    if (!pendingFocusNodeId) return
    focusNodeById(pendingFocusNodeId)
    onPendingFocusHandled()
  }, [focusNodeById, onPendingFocusHandled, pendingFocusNodeId])

  // 每次推演结果更新时，若有错误/警告诊断默认展开方便查看
  useEffect(() => {
    const hasWarnOrErr = Boolean(
      simResult?.diagnostics?.some(d => d.level === 'error' || d.level === 'warning'),
    )
    setDiagnosticsExpanded(hasWarnOrErr)
  }, [simResult])

  // 切换选中节点时清空上下游候选选择器
  useEffect(() => {
    setUpstreamCandidateId('')
    setDownstreamCandidateId('')
  }, [selectedNodeId])

  const connectNodes = useCallback(
    (sourceId: string, targetId: string) => {
      if (!sourceId || !targetId || sourceId === targetId) return false
      if (edges.some(e => e.source === sourceId && e.target === targetId)) return false
      onRecordHistory()
      const edgeId = `e-${sourceId}-${targetId}-${Date.now().toString(36)}`
      const styled = buildStyledWorkflowEdge({
        id: edgeId,
        source: sourceId,
        target: targetId,
        sourceHandle: WORKFLOW_HANDLE_OUT,
        targetHandle: WORKFLOW_HANDLE_IN,
        animated: false,
        data: { condition: '', __meta: { id: edgeId } },
      })
      setEdges(eds => addEdge(styled, eds))
      return true
    },
    [edges, onRecordHistory, setEdges],
  )

  const onConnect = useCallback(
    (conn: Connection) => {
      if (!conn.source || !conn.target) return
      connectNodes(conn.source, conn.target)
    },
    [connectNodes],
  )

  const handleAddNodeByClick = useCallback(
    (actionType: string) => {
      onRecordHistory()
      // 智能计算无重叠新位置：优先放在最右侧节点右边，或默认起始点
      let pos = { x: 80, y: 120 }
      if (nodes.length > 0) {
        const rightmost = nodes.reduce((best, cur) => (cur.position.x > best.position.x ? cur : best), nodes[0])
        pos = { x: rightmost.position.x + 310, y: rightmost.position.y }
      }
      const newNode = createWorkflowNode(actionType, pos)
      setNodes(nds => [...nds, newNode])
      setSelectedNodeId(newNode.id)
      setSelectedEdgeId(null)
      if (typeof window !== 'undefined' && window.innerWidth < 1024) {
        setPaletteOpen(false)
      }
    },
    [nodes, onRecordHistory, setNodes, setSelectedEdgeId, setSelectedNodeId],
  )

  const handleDragOver = useCallback((e: React.DragEvent) => {
    e.preventDefault()
    e.dataTransfer.dropEffect = 'copy'
  }, [])

  const handleDrop = useCallback(
    (e: React.DragEvent) => {
      e.preventDefault()
      const actionType = e.dataTransfer.getData(WORKFLOW_DRAG_MIME) || e.dataTransfer.getData('text/plain')
      if (!actionType) return
      onRecordHistory()
      const flowPos = screenToFlowPosition({ x: e.clientX, y: e.clientY })
      const newNode = createWorkflowNode(actionType, { x: flowPos.x - 128, y: flowPos.y - 42 })
      setNodes(nds => [...nds, newNode])
      setSelectedNodeId(newNode.id)
      setSelectedEdgeId(null)
    },
    [onRecordHistory, screenToFlowPosition, setNodes, setSelectedEdgeId, setSelectedNodeId],
  )

  const handleAutoLayout = useCallback(() => {
    if (nodes.length === 0) return
    onRecordHistory()
    const arranged = autoLayoutWorkflowNodes(nodes, edges)
    setNodes(arranged)
    window.setTimeout(() => {
      void fitView({ padding: 0.2, duration: 280 })
    }, 40)
    toast.success('已按拓扑层级自动排版')
  }, [edges, fitView, nodes, onRecordHistory, setNodes])

  const handleDuplicateSelectedNode = useCallback(
    (node: Node<WorkflowNodeData>) => {
      onRecordHistory()
      const id = `action_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 5)}`
      const cloned: Node<WorkflowNodeData> = {
        ...structuredClone(node),
        id,
        selected: false,
        position: { x: node.position.x + 48, y: node.position.y + 48 },
        data: {
          ...structuredClone(node.data),
          label: `${node.data.label} (副本)`,
          simState: undefined,
          simMessage: undefined,
          __meta: { ...structuredClone(node.data.__meta || {}), id },
        },
      }
      setNodes(nds => [...nds, cloned])
      setSelectedNodeId(id)
      setSelectedEdgeId(null)
      toast.success('已复制节点')
    },
    [onRecordHistory, setNodes, setSelectedEdgeId, setSelectedNodeId],
  )

  const handleNodeDragStart = useCallback(() => {
    const positions = new Map<string, { x: number; y: number }>()
    for (const n of nodes) {
      positions.set(n.id, { x: n.position.x, y: n.position.y })
    }
    dragStartRef.current = {
      snapshot: cloneCanvasSnapshot(nodes, edges),
      positions,
    }
  }, [edges, nodes])

  const handleNodeDragStop = useCallback(
    (_event: unknown, _node: Node<WorkflowNodeData>, draggedNodes: Node<WorkflowNodeData>[]) => {
      const start = dragStartRef.current
      dragStartRef.current = null
      if (!start) return
      const moved = draggedNodes.some(dn => {
        const orig = start.positions.get(dn.id)
        if (!orig) return false
        return Math.abs(dn.position.x - orig.x) > 0.5 || Math.abs(dn.position.y - orig.y) > 0.5
      })
      if (moved) {
        onRecordHistory(start.snapshot)
      }
    },
    [onRecordHistory],
  )

  // 动态按选中态与推演态着色所有连线，保障清晰可见
  const renderedEdges = useMemo(
    () => edges.map(edge => buildStyledWorkflowEdge(edge, { selected: edge.id === selectedEdgeId })),
    [edges, selectedEdgeId],
  )

  const nodeLabelMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const n of nodes) {
      map.set(n.id, n.data?.label || n.id)
    }
    return map
  }, [nodes])

  const selectedNode = useMemo(() => nodes.find(n => n.id === selectedNodeId) || null, [nodes, selectedNodeId])
  const selectedEdge = useMemo(() => edges.find(e => e.id === selectedEdgeId) || null, [edges, selectedEdgeId])

  const selectedEdgeEndpoints = useMemo(() => {
    if (!selectedEdge) return null
    return {
      sourceLabel: nodeLabelMap.get(selectedEdge.source) || selectedEdge.source,
      targetLabel: nodeLabelMap.get(selectedEdge.target) || selectedEdge.target,
    }
  }, [nodeLabelMap, selectedEdge])

  const jsonErrorEntries = useMemo(
    () =>
      Object.entries(nodeJsonErrors)
        .filter(([id, err]) => Boolean(err) && nodeLabelMap.has(id))
        .map(([id, message]) => ({
          id,
          label: nodeLabelMap.get(id) || id,
          message,
        })),
    [nodeJsonErrors, nodeLabelMap],
  )

  const categoryBreakdown = useMemo(() => {
    const counts: Record<string, number> = { source: 0, filter: 0, action: 0, utility: 0 }
    for (const n of nodes) {
      counts[getWorkflowActionCategory(n.data?.actionType)] += 1
    }
    return WORKFLOW_CATEGORY_ORDER.map(cat => ({
      meta: WORKFLOW_CATEGORY_META[cat],
      count: counts[cat],
    }))
  }, [nodes])

  const minimapNodeColor = useCallback(
    (node: Node<WorkflowNodeData>) => {
      if (node.id === selectedNodeId) return 'var(--accent-primary)'
      if (node.data?.simState === 'success') return 'var(--status-ok)'
      if (node.data?.simState === 'failed') return 'var(--status-err)'
      if (node.data?.simState === 'skipped') return 'var(--status-warn)'
      return WORKFLOW_CATEGORY_META[getWorkflowActionCategory(node.data?.actionType)].accentVar
    },
    [selectedNodeId],
  )

  const currentScenarioMeta = SIM_SCENARIO_MAP.get(simScenario) || SIM_SCENARIO_OPTIONS[0]
  const simDiagnostics = simResult?.diagnostics || []
  const diagHasError = simDiagnostics.some(d => d.level === 'error')
  const diagHasWarn = simDiagnostics.some(d => d.level === 'warning')
  const inspectorActive = Boolean(selectedNode || selectedEdge)

  return (
    <div className="relative flex-1 min-h-0 flex overflow-hidden">
      {/* 左栏：可折叠分类节点库（<lg 抽屉覆盖，避免挤压画布） */}
      {paletteOpen && (
        <WorkflowNodePalette onAddNode={handleAddNodeByClick} onClose={() => setPaletteOpen(false)} />
      )}

      {/* 中栏：精简工具条 + 推演安全说明 + 高颜值 React Flow 画布 + 推演摘要与完整诊断面板 */}
      <div className="flex-1 min-w-0 flex flex-col min-h-0 overflow-hidden">
        {/* 顶部精简吸顶工具条 */}
        <div className="px-3 py-2 bg-[var(--bg-surface)] border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2 shrink-0">
          <div className="flex items-center gap-1.5 flex-wrap">
            <Button
              size="xs"
              variant={paletteOpen ? 'secondary' : 'ghost'}
              onClick={() => setPaletteOpen(o => !o)}
              title={paletteOpen ? '收起节点库' : '展开节点库'}
            >
              {paletteOpen ? <PanelLeftClose className="h-3.5 w-3.5" /> : <PanelLeftOpen className="h-3.5 w-3.5" />}
              <span className="hidden sm:inline">节点库</span>
            </Button>

            <div className="h-4 w-px bg-[var(--mp-hairline)] mx-0.5" />

            <Button
              size="icon"
              variant="ghost"
              className="h-10 w-10 sm:h-7 sm:w-7"
              disabled={!canUndo}
              onClick={onUndo}
              title="撤销 (⌘Z / Ctrl+Z)"
              aria-label="撤销"
            >
              <Undo2 className="h-3.5 w-3.5" />
            </Button>
            <Button
              size="icon"
              variant="ghost"
              className="h-10 w-10 sm:h-7 sm:w-7"
              disabled={!canRedo}
              onClick={onRedo}
              title="重做 (⌘⇧Z / Ctrl+Y)"
              aria-label="重做"
            >
              <Redo2 className="h-3.5 w-3.5" />
            </Button>

            <div className="h-4 w-px bg-[var(--mp-hairline)] mx-0.5" />

            <Button
              size="xs"
              variant="secondary"
              disabled={nodes.length === 0}
              onClick={handleAutoLayout}
              title="按拓扑依赖从左到右自动整理节点位置"
            >
              <LayoutGrid className="h-3.5 w-3.5" />
              自动排版
            </Button>

            <Button
              size="icon"
              variant="ghost"
              className="h-10 w-10 sm:h-7 sm:w-7"
              disabled={nodes.length === 0}
              onClick={() => void fitView({ padding: 0.2, duration: 240 })}
              title="适应画布居中"
              aria-label="适应画布居中"
            >
              <Maximize2 className="h-3.5 w-3.5" />
            </Button>

            <span className="hidden md:inline-flex items-center gap-1.5 ml-1 px-2 py-0.5 rounded-md bg-[var(--surface-recessed)] text-[11px] text-[var(--fg-muted)] tabular-nums">
              {nodes.length} 节点 · {edges.length} 连线
            </span>
          </div>

          <div className="flex items-center gap-1.5">
            <div className="w-28">
              <Select
                aria-label="模拟推演模式"
                value={simScenario}
                onValueChange={v => setSimScenario(v as SimScenario)}
                options={SIM_SCENARIO_OPTIONS.map(o => ({ value: o.value, label: o.label }))}
                className="h-7 text-xs"
              />
            </div>
            <Button size="xs" variant="secondary" loading={simPending} onClick={onRunSim}>
              <FlaskConical className="h-3.5 w-3.5" />
              模拟推演
            </Button>
            {simResult && (
              <Button
                size="icon"
                variant="ghost"
                className="h-10 w-10 sm:h-7 sm:w-7"
                onClick={onClearSim}
                title="清除推演状态标记"
                aria-label="清除推演状态标记"
              >
                <Eraser className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
              </Button>
            )}
          </div>
        </div>

        {/* 当前推演模式安全/副作用说明条 */}
        <div className="px-3 py-1.5 bg-[var(--surface-recessed)]/75 border-b border-[var(--mp-hairline)] flex items-center gap-2 text-[11px] text-[var(--fg-secondary)] shrink-0">
          <Badge tone={currentScenarioMeta.tone} className="shrink-0 text-[11px]">
            {currentScenarioMeta.safetyTag}
          </Badge>
          <span className="truncate" title={currentScenarioMeta.description}>
            {currentScenarioMeta.description}
          </span>
        </div>

        {/* JSON 语法校验阻断提示条（存在错误时指明报错节点并支持一键定位） */}
        {jsonErrorEntries.length > 0 && (
          <div
            role="alert"
            className="px-3 py-1.5 bg-[var(--status-err-soft)] border-b border-[var(--status-err)]/25 flex flex-wrap items-center gap-2 text-xs text-[var(--status-err)] shrink-0"
          >
            <AlertCircle className="h-3.5 w-3.5 shrink-0" />
            <span className="font-medium">存在 JSON 参数语法错误，已禁用保存：</span>
            {jsonErrorEntries.map(entry => (
              <button
                key={entry.id}
                type="button"
                onClick={() => focusNodeById(entry.id)}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-surface)]/80 hover:bg-[var(--bg-surface)] text-[11px] font-medium text-[var(--status-err)] underline-offset-2 hover:underline cursor-pointer"
                title={entry.message}
              >
                <span>{entry.label}</span>
              </button>
            ))}
          </div>
        )}

        {/* React Flow 主画布（支持 HTML5 拖放精准落地） */}
        <div
          className="flex-1 bg-[var(--bg-canvas)] relative min-h-[340px]"
          onDragOver={handleDragOver}
          onDrop={handleDrop}
        >
          <ReactFlow
            nodes={nodes}
            edges={renderedEdges}
            nodeTypes={nodeTypes}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            onConnect={onConnect}
            onNodeDragStart={handleNodeDragStart}
            onNodeDragStop={handleNodeDragStop}
            onBeforeDelete={async ({ nodes: delNodes, edges: delEdges }) => {
              if (delNodes.length === 0 && delEdges.length === 0) return false
              onDeleteElements(
                delNodes.map(n => n.id),
                delEdges.map(e => e.id),
              )
              return false
            }}
            onNodeClick={(_, node) => {
              setSelectedNodeId(node.id)
              setSelectedEdgeId(null)
            }}
            onEdgeClick={(_, edge) => {
              setSelectedEdgeId(edge.id)
              setSelectedNodeId(null)
            }}
            onPaneClick={() => {
              setSelectedNodeId(null)
              setSelectedEdgeId(null)
            }}
            deleteKeyCode={['Delete', 'Backspace']}
            fitView
            fitViewOptions={{ padding: 0.22 }}
            minZoom={0.25}
            maxZoom={1.8}
          >
            <Background variant={BackgroundVariant.Dots} gap={20} size={1.2} color="var(--border-strong)" />
            <Controls showInteractive={false} position="bottom-left" />
            <MiniMap
              position="bottom-right"
              pannable
              zoomable
              bgColor="var(--bg-sidebar)"
              nodeColor={minimapNodeColor}
              nodeStrokeColor="var(--bg-surface)"
              nodeStrokeWidth={1.5}
              nodeBorderRadius={6}
              maskColor="color-mix(in srgb, var(--bg-canvas) 68%, transparent)"
              style={{
                border: '1px solid var(--border-hairline)',
                borderRadius: 10,
                boxShadow: 'var(--card-shadow)',
              }}
            />
          </ReactFlow>

          {/* 空画布友好引导（节点库收起时允许直接点击「打开节点库」） */}
          {nodes.length === 0 && (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-6">
              <div className="max-w-xs text-center space-y-2.5 rounded-2xl border border-dashed border-[var(--border-strong)] bg-[var(--bg-surface)] px-6 py-5">
                <div className="mx-auto h-9 w-9 rounded-xl bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center">
                  <WorkflowIcon className="h-4.5 w-4.5" />
                </div>
                <div className="text-xs font-semibold text-[var(--fg-primary)]">开始编排工作流</div>
                <p className="text-xs text-[var(--fg-muted)] leading-5">
                  从左侧节点库单击添加或直接拖拽节点到画布中，拖拉节点左右圆点或在右侧检查器建立执行连线。
                </p>
                {!paletteOpen && (
                  <div className="pt-1 pointer-events-auto">
                    <Button size="xs" variant="primary" onClick={() => setPaletteOpen(true)}>
                      <PanelLeftOpen className="h-3.5 w-3.5" />
                      打开节点库
                    </Button>
                  </div>
                )}
              </div>
            </div>
          )}

          {/* 删除节点防误删撤销 Toast（支持一键回滚节点与关联连线） */}
          {undoBanner && (
            <div
              role="status"
              aria-live="polite"
              className="absolute bottom-4 left-1/2 -translate-x-1/2 z-[var(--z-popover)] max-w-[min(420px,calc(100%-24px))] flex items-center gap-2.5 px-3.5 py-2 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] [box-shadow:var(--menu-shadow)] text-xs text-[var(--fg-primary)]"
            >
              <span className="truncate">{undoBanner.message}</span>
              <Button size="xs" variant="tonal" onClick={onUndoBannerUndo} className="shrink-0">
                <Undo2 className="h-3 w-3" />
                撤销
              </Button>
              <button
                type="button"
                aria-label="关闭撤销提示"
                onClick={onDismissUndoBanner}
                className="h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer shrink-0"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </div>
          )}
        </div>

        {/* Simulate 推演摘要条 + 可展开完整诊断清单 */}
        {simResult && (
          <div className="border-t border-[var(--mp-hairline)] bg-[var(--bg-sidebar)] shrink-0">
            <div className="px-3.5 py-2 flex flex-wrap items-center justify-between gap-2 text-xs">
              <div className="flex items-center gap-2 min-w-0 flex-1">
                <Badge tone={simResult.success ? 'ok' : 'err'}>{formatSimScenarioLabel(simResult.scenario)}</Badge>
                <span className="text-[var(--fg-primary)] truncate" title={simResult.summary}>
                  {simResult.summary}
                </span>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                {simDiagnostics.length > 0 && (
                  <button
                    type="button"
                    aria-expanded={diagnosticsExpanded}
                    onClick={() => setDiagnosticsExpanded(v => !v)}
                    className={cn(
                      'inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-[11px] font-medium cursor-pointer transition-colors',
                      diagHasError
                        ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                        : diagHasWarn
                          ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
                          : 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
                    )}
                  >
                    {diagHasError ? (
                      <AlertCircle className="h-3 w-3" />
                    ) : diagHasWarn ? (
                      <AlertTriangle className="h-3 w-3" />
                    ) : (
                      <Info className="h-3 w-3" />
                    )}
                    <span className="tabular-nums">{simDiagnostics.length} 项诊断</span>
                    {diagnosticsExpanded ? <ChevronDown className="h-3 w-3" /> : <ChevronUp className="h-3 w-3" />}
                  </button>
                )}
                <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">
                  {simResult.execution_order.length} 步
                </span>
              </div>
            </div>

            {diagnosticsExpanded && simDiagnostics.length > 0 && (
              <div className="max-h-40 overflow-y-auto border-t border-[var(--mp-hairline)] divide-y divide-[var(--mp-hairline)]/70 bg-[var(--bg-surface)]/80">
                {simDiagnostics.map((diag, idx) => {
                  const targetNodeLabel = diag.node_id ? nodeLabelMap.get(diag.node_id) || diag.node_id : null
                  const clickable = Boolean(diag.node_id && nodeLabelMap.has(diag.node_id))
                  return (
                    <div
                      key={`${diag.level}-${diag.node_id || 'global'}-${idx}`}
                      className="px-3.5 py-1.5 flex items-start justify-between gap-2 text-xs"
                    >
                      <div className="flex items-start gap-2 min-w-0 flex-1">
                        <Badge tone={getSimDiagnosticLevelTone(diag.level)} className="shrink-0 mt-0.5 text-[11px]">
                          {formatSimDiagnosticLevelLabel(diag.level)}
                        </Badge>
                        {clickable ? (
                          <button
                            type="button"
                            onClick={() => diag.node_id && focusNodeById(diag.node_id)}
                            className="text-left min-w-0 flex-1 hover:text-[var(--accent-text)] transition-colors cursor-pointer"
                          >
                            <span className="font-medium text-[var(--fg-primary)] mr-1.5">[{targetNodeLabel}]</span>
                            <span className="text-[var(--fg-secondary)] break-words">{diag.message}</span>
                          </button>
                        ) : (
                          <div className="min-w-0 flex-1">
                            {targetNodeLabel && (
                              <span className="font-medium text-[var(--fg-primary)] mr-1.5">[{targetNodeLabel}]</span>
                            )}
                            <span className="text-[var(--fg-secondary)] break-words">{diag.message}</span>
                          </div>
                        )}
                      </div>
                      {clickable && (
                        <button
                          type="button"
                          onClick={() => diag.node_id && focusNodeById(diag.node_id)}
                          className="shrink-0 text-[11px] font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
                        >
                          定位节点
                        </button>
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        )}
      </div>

      {/* 右栏（340px）：属性检查器（<xl 仅选中节点/连线时以抽屉滑出，避免挤占窄屏画布） */}
      <aside
        className={cn(
          'w-[340px] shrink-0 overflow-y-auto bg-[var(--bg-surface)] flex-col border-l border-[var(--mp-hairline)]',
          inspectorActive
            ? 'flex max-xl:absolute max-xl:inset-y-0 max-xl:right-0 max-xl:z-[var(--z-drawer)] max-xl:w-[min(340px,92vw)] max-xl:[box-shadow:var(--overlay-shadow)]'
            : 'hidden xl:flex',
        )}
      >
        {selectedNode ? (
          (() => {
            const cat = getWorkflowActionCategory(selectedNode.data.actionType)
            const catMeta = WORKFLOW_CATEGORY_META[cat]
            const policy = readNodeRuntimePolicy(selectedNode.data.__meta)
            const simNode = simResult?.nodes?.[selectedNode.id]
            const upstreamEdges = edges.filter(e => e.target === selectedNode.id)
            const downstreamEdges = edges.filter(e => e.source === selectedNode.id)
            const upstreamSourceIds = new Set(upstreamEdges.map(e => e.source))
            const downstreamTargetIds = new Set(downstreamEdges.map(e => e.target))
            const availableUpstreamOptions = nodes
              .filter(n => n.id !== selectedNode.id && !upstreamSourceIds.has(n.id))
              .map(n => ({ value: n.id, label: n.data.label || n.id }))
            const availableDownstreamOptions = nodes
              .filter(n => n.id !== selectedNode.id && !downstreamTargetIds.has(n.id))
              .map(n => ({ value: n.id, label: n.data.label || n.id }))
            const upstreamSelectOptions = [
              {
                value: '',
                label: availableUpstreamOptions.length === 0 ? '无可添加上游节点' : '选择上游节点…',
                disabled: true,
              },
              ...availableUpstreamOptions,
            ]
            const downstreamSelectOptions = [
              {
                value: '',
                label: availableDownstreamOptions.length === 0 ? '无可添加下游节点' : '选择下游节点…',
                disabled: true,
              },
              ...availableDownstreamOptions,
            ]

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
              <div className="p-4 space-y-4">
                {/* 节点检查器带图标头部 */}
                <div className="pb-3 border-b border-[var(--mp-hairline)] flex items-start justify-between gap-2">
                  <div className="flex items-center gap-2.5 min-w-0">
                    <div
                      className={cn(
                        'h-8 w-8 rounded-lg inline-flex items-center justify-center shrink-0',
                        catMeta.badgeClass,
                      )}
                    >
                      <WorkflowActionIcon actionType={selectedNode.data.actionType} className="h-4 w-4" />
                    </div>
                    <div className="min-w-0">
                      <h3 className="text-[13px] font-semibold text-[var(--fg-primary)] truncate leading-tight">
                        {selectedNode.data.label}
                      </h3>
                      <div className="mt-0.5 flex items-center gap-1.5">
                        <span className={cn('px-1.5 py-[1px] rounded text-[11px] font-medium', catMeta.badgeClass)}>
                          {catMeta.label}
                        </span>
                        <span className="font-mono text-[11px] text-[var(--fg-muted)] truncate">
                          {selectedNode.data.actionType}
                        </span>
                      </div>
                    </div>
                  </div>

                  <div className="flex items-center gap-0.5 shrink-0">
                    <Button
                      size="icon"
                      variant="ghost"
                      className="h-10 w-10 sm:h-7 sm:w-7"
                      onClick={() => handleDuplicateSelectedNode(selectedNode)}
                      title="复制节点"
                      aria-label="复制节点"
                    >
                      <Copy className="h-3.5 w-3.5 text-[var(--fg-secondary)]" />
                    </Button>
                    <Button
                      size="icon"
                      variant="ghost"
                      className="h-10 w-10 sm:h-7 sm:w-7"
                      onClick={() => onDeleteElements([selectedNode.id], [])}
                      title="删除节点"
                      aria-label="删除节点"
                    >
                      <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                    </Button>
                    <Button
                      size="icon"
                      variant="ghost"
                      className="h-10 w-10 sm:h-7 sm:w-7 xl:hidden"
                      onClick={() => {
                        setSelectedNodeId(null)
                        setSelectedEdgeId(null)
                      }}
                      title="关闭属性检查器"
                      aria-label="关闭属性检查器"
                    >
                      <X className="h-3.5 w-3.5 text-[var(--fg-secondary)]" />
                    </Button>
                  </div>
                </div>

                {/* 基础信息 */}
                <div className="space-y-3">
                  <div>
                    <Label htmlFor={`${inspectorId}-node-name`}>节点名称</Label>
                    <Input
                      id={`${inspectorId}-node-name`}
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

                  {/* 结构化参数表单编辑器（含通用高级 JSON 与实时校验） */}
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
                    onJsonErrorChange={onNodeJsonErrorChange}
                    invalidDraft={nodeInvalidDrafts[selectedNode.id]}
                    onInvalidDraftChange={onNodeInvalidDraftChange}
                  />

                  {/* 节点运行策略 */}
                  <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2.5">
                    <div className="flex items-center gap-1.5 text-xs font-semibold text-[var(--fg-primary)]">
                      <ShieldAlert className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                      节点运行策略
                    </div>
                    <div>
                      <Label htmlFor={`${inspectorId}-fail-policy`}>失败策略</Label>
                      <Select
                        id={`${inspectorId}-fail-policy`}
                        value={policy.fail_policy}
                        onValueChange={v => updatePolicy({ fail_policy: v === 'continue' ? 'continue' : 'abort' })}
                        options={[
                          { value: 'abort', label: '失败时中止流程' },
                          { value: 'continue', label: '忽略失败并继续' },
                        ]}
                      />
                    </div>
                    <div className="grid grid-cols-3 gap-2">
                      <div>
                        <Label htmlFor={`${inspectorId}-max-attempts`}>重试次数</Label>
                        <NumberInput
                          id={`${inspectorId}-max-attempts`}
                          size="sm"
                          min={0}
                          max={10}
                          value={policy.max_attempts}
                          onValueChange={v => updatePolicy({ max_attempts: Math.max(0, Math.floor(v)) })}
                        />
                      </div>
                      <div>
                        <Label htmlFor={`${inspectorId}-retry-interval`}>间隔(s)</Label>
                        <NumberInput
                          id={`${inspectorId}-retry-interval`}
                          size="sm"
                          min={0}
                          value={policy.retry_interval}
                          onValueChange={v => updatePolicy({ retry_interval: Math.max(0, v) })}
                        />
                      </div>
                      <div>
                        <Label htmlFor={`${inspectorId}-timeout`}>超时(s)</Label>
                        <NumberInput
                          id={`${inspectorId}-timeout`}
                          size="sm"
                          min={0}
                          allowEmpty
                          value={policy.timeout || ''}
                          onValueChange={v => updatePolicy({ timeout: Math.max(0, Math.floor(v)) })}
                          onEmpty={() => updatePolicy({ timeout: 0 })}
                          placeholder="默认"
                        />
                      </div>
                    </div>
                  </div>

                  {/* 流程连线管理区（键盘与移动端完整可达） */}
                  <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-3">
                    <div className="flex items-center gap-1.5 text-xs font-semibold text-[var(--fg-primary)]">
                      <Link2 className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                      流程连线（上游 / 下游）
                    </div>

                    {/* 上游输入节点 */}
                    <div className="space-y-1.5">
                      <div className="text-[11px] font-medium text-[var(--fg-muted)]">
                        上游节点（{upstreamEdges.length}）
                      </div>
                      {upstreamEdges.length > 0 && (
                        <div className="space-y-1">
                          {upstreamEdges.map(edge => {
                            const srcLabel = nodeLabelMap.get(edge.source) || edge.source
                            return (
                              <div
                                key={edge.id}
                                className="flex items-center justify-between gap-1.5 px-2 py-1.5 rounded-lg bg-[var(--tile-bg)] text-xs"
                              >
                                <button
                                  type="button"
                                  onClick={() => focusNodeById(edge.source)}
                                  className="min-w-0 flex-1 text-left truncate text-[var(--fg-primary)] hover:text-[var(--accent-text)] cursor-pointer"
                                  title={`跳转到上游节点：${srcLabel}`}
                                >
                                  {srcLabel}
                                </button>
                                <div className="flex items-center gap-1 shrink-0">
                                  <button
                                    type="button"
                                    onClick={() => {
                                      setSelectedEdgeId(edge.id)
                                      setSelectedNodeId(null)
                                    }}
                                    className="px-1.5 py-0.5 rounded text-[11px] bg-[var(--bg-surface)] text-[var(--fg-secondary)] hover:text-[var(--accent-text)] cursor-pointer"
                                    title="配置此连线分支条件"
                                  >
                                    {edge.data?.condition ? '条件' : '编辑边'}
                                  </button>
                                  <button
                                    type="button"
                                    aria-label={`移除上游连线：${srcLabel}`}
                                    onClick={() => onDeleteElements([], [edge.id])}
                                    className="h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)] cursor-pointer"
                                  >
                                    <X className="h-3 w-3" />
                                  </button>
                                </div>
                              </div>
                            )
                          })}
                        </div>
                      )}
                      <div className="flex items-center gap-1.5">
                        <div className="flex-1 min-w-0">
                          <Select
                            size="sm"
                            aria-label="选择上游节点"
                            value={upstreamCandidateId}
                            onValueChange={setUpstreamCandidateId}
                            disabled={availableUpstreamOptions.length === 0}
                            placeholder={availableUpstreamOptions.length === 0 ? '无可添加上游节点' : '选择上游节点…'}
                            options={upstreamSelectOptions}
                          />
                        </div>
                        <Button
                          size="xs"
                          variant="secondary"
                          className="h-8 shrink-0"
                          disabled={!upstreamCandidateId}
                          onClick={() => {
                            if (connectNodes(upstreamCandidateId, selectedNode.id)) {
                              setUpstreamCandidateId('')
                            }
                          }}
                        >
                          <Plus className="h-3 w-3" />
                          添加上游
                        </Button>
                      </div>
                    </div>

                    {/* 下游输出节点 */}
                    <div className="space-y-1.5">
                      <div className="text-[11px] font-medium text-[var(--fg-muted)]">
                        下游节点（{downstreamEdges.length}）
                      </div>
                      {downstreamEdges.length > 0 && (
                        <div className="space-y-1">
                          {downstreamEdges.map(edge => {
                            const tgtLabel = nodeLabelMap.get(edge.target) || edge.target
                            return (
                              <div
                                key={edge.id}
                                className="flex items-center justify-between gap-1.5 px-2 py-1.5 rounded-lg bg-[var(--tile-bg)] text-xs"
                              >
                                <button
                                  type="button"
                                  onClick={() => focusNodeById(edge.target)}
                                  className="min-w-0 flex-1 text-left truncate text-[var(--fg-primary)] hover:text-[var(--accent-text)] cursor-pointer"
                                  title={`跳转到下游节点：${tgtLabel}`}
                                >
                                  {tgtLabel}
                                </button>
                                <div className="flex items-center gap-1 shrink-0">
                                  <button
                                    type="button"
                                    onClick={() => {
                                      setSelectedEdgeId(edge.id)
                                      setSelectedNodeId(null)
                                    }}
                                    className="px-1.5 py-0.5 rounded text-[11px] bg-[var(--bg-surface)] text-[var(--fg-secondary)] hover:text-[var(--accent-text)] cursor-pointer"
                                    title="配置此连线分支条件"
                                  >
                                    {edge.data?.condition ? '条件' : '编辑边'}
                                  </button>
                                  <button
                                    type="button"
                                    aria-label={`移除下游连线：${tgtLabel}`}
                                    onClick={() => onDeleteElements([], [edge.id])}
                                    className="h-6 w-6 rounded inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)] cursor-pointer"
                                  >
                                    <X className="h-3 w-3" />
                                  </button>
                                </div>
                              </div>
                            )
                          })}
                        </div>
                      )}
                      <div className="flex items-center gap-1.5">
                        <div className="flex-1 min-w-0">
                          <Select
                            size="sm"
                            aria-label="选择下游节点"
                            value={downstreamCandidateId}
                            onValueChange={setDownstreamCandidateId}
                            disabled={availableDownstreamOptions.length === 0}
                            placeholder={availableDownstreamOptions.length === 0 ? '无可添加下游节点' : '选择下游节点…'}
                            options={downstreamSelectOptions}
                          />
                        </div>
                        <Button
                          size="xs"
                          variant="secondary"
                          className="h-8 shrink-0"
                          disabled={!downstreamCandidateId}
                          onClick={() => {
                            if (connectNodes(selectedNode.id, downstreamCandidateId)) {
                              setDownstreamCandidateId('')
                            }
                          }}
                        >
                          <Plus className="h-3 w-3" />
                          添加下游
                        </Button>
                      </div>
                    </div>
                  </div>

                  {/* 模拟推演单节点产出预览 */}
                  {simNode && (
                    <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="text-xs font-semibold text-[var(--fg-primary)]">模拟推演输出</span>
                        <Badge tone={getWorkflowSimNodeStateTone(simNode.state)}>
                          {formatWorkflowSimNodeStateLabel(simNode.state)}
                        </Badge>
                      </div>
                      <div className="mp-well p-2.5 text-xs text-[var(--fg-secondary)] leading-4.5">
                        {simNode.message || '无附加消息'}
                      </div>
                      {simNode.preview_items && simNode.preview_items.length > 0 && (
                        <div className="space-y-1">
                          {simNode.preview_items.slice(0, 5).map((item, idx) => (
                            <div
                              key={idx}
                              className="px-2.5 py-1.5 rounded-lg bg-[var(--tile-bg)] text-[11px] text-[var(--fg-primary)] truncate"
                              title={item.title}
                            >
                              {item.title}
                              {item.subtitle && (
                                <div className="text-[11px] text-[var(--fg-muted)] truncate">{item.subtitle}</div>
                              )}
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              </div>
            )
          })()
        ) : selectedEdge ? (
          <div className="p-4 space-y-4">
            <div className="pb-3 border-b border-[var(--mp-hairline)] flex items-start justify-between gap-2">
              <div className="flex items-center gap-2.5 min-w-0">
                <div className="h-8 w-8 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                  <GitBranch className="h-4 w-4" />
                </div>
                <div className="min-w-0">
                  <h3 className="text-[13px] font-semibold text-[var(--fg-primary)]">连线分支条件</h3>
                  {selectedEdgeEndpoints && (
                    <div className="mt-0.5 flex items-center gap-1 text-[11px] text-[var(--fg-muted)] truncate">
                      <span className="truncate max-w-[96px]">{selectedEdgeEndpoints.sourceLabel}</span>
                      <ArrowRight className="h-3 w-3 shrink-0" />
                      <span className="truncate max-w-[96px]">{selectedEdgeEndpoints.targetLabel}</span>
                    </div>
                  )}
                </div>
              </div>

              <div className="flex items-center gap-0.5 shrink-0">
                <Button
                  size="icon"
                  variant="ghost"
                  className="h-10 w-10 sm:h-7 sm:w-7 shrink-0"
                  onClick={() => onDeleteElements([], [selectedEdge.id])}
                  title="删除连线"
                  aria-label="删除连线"
                >
                  <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  className="h-10 w-10 sm:h-7 sm:w-7 xl:hidden shrink-0"
                  onClick={() => {
                    setSelectedNodeId(null)
                    setSelectedEdgeId(null)
                  }}
                  title="关闭属性检查器"
                  aria-label="关闭属性检查器"
                >
                  <X className="h-3.5 w-3.5 text-[var(--fg-secondary)]" />
                </Button>
              </div>
            </div>

            <div className="space-y-3">
              <div>
                <Label htmlFor={`${inspectorId}-edge-condition`}>条件表达式（留空表示无条件流转）</Label>
                <Input
                  id={`${inspectorId}-edge-condition`}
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

              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-[var(--fg-muted)]">常用条件模板</div>
                <div className="flex flex-wrap gap-1.5">
                  {EDGE_CONDITION_PRESETS.map(preset => (
                    <button
                      key={preset.expr}
                      type="button"
                      onClick={() => {
                        onRecordHistory()
                        setEdges(eds =>
                          eds.map(ed =>
                            ed.id === selectedEdge.id
                              ? {
                                  ...ed,
                                  label: preset.expr,
                                  data: { ...ed.data, condition: preset.expr, __meta: ed.data?.__meta || {} },
                                }
                              : ed,
                          ),
                        )
                      }}
                      className="px-2 py-1 rounded-md text-[11px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                    >
                      {preset.label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="mp-well p-3 text-[11px] text-[var(--fg-muted)] leading-5 space-y-1">
                <div>支持安全表达式运算，如 <code className="font-mono text-[var(--fg-secondary)]">==</code>、<code className="font-mono text-[var(--fg-secondary)]">&gt;</code>、<code className="font-mono text-[var(--fg-secondary)]">and</code>、<code className="font-mono text-[var(--fg-secondary)]">in</code>。</div>
                <div>
                  可用上下文变量：<code className="font-mono text-[var(--fg-secondary)]">torrents</code>、<code className="font-mono text-[var(--fg-secondary)]">medias</code>、<code className="font-mono text-[var(--fg-secondary)]">downloads</code>、<code className="font-mono text-[var(--fg-secondary)]">fileitems</code>、<code className="font-mono text-[var(--fg-secondary)]">last</code>。
                </div>
              </div>
            </div>
          </div>
        ) : (
          <div className="p-4 space-y-4">
            <div className="pb-3 border-b border-[var(--mp-hairline)] flex items-center justify-between gap-2">
              <h3 className="text-[13px] font-semibold text-[var(--fg-primary)]">工作流概要</h3>
              <span
                className={cn(
                  'h-5 px-2 rounded-full text-[11px] font-medium inline-flex items-center gap-1.5',
                  getWfStateMeta(editorWf.state).pillClass,
                )}
              >
                <span className={cn('h-1.5 w-1.5 rounded-full', getWfStateMeta(editorWf.state).dotClass)} />
                {getWfStateMeta(editorWf.state).label}
              </span>
            </div>

            <div className="mp-well p-3 space-y-2 text-xs text-[var(--fg-secondary)]">
              <div className="font-semibold text-[var(--fg-primary)]">{editorWf.name}</div>
              {editorWf.description && <div className="leading-5">{editorWf.description}</div>}
              <div className="pt-1 flex items-center justify-between text-xs border-t border-[var(--mp-hairline)]">
                <span className="text-[var(--fg-muted)]">触发方式</span>
                <span
                  className={cn(
                    'text-[var(--fg-primary)] truncate max-w-[190px]',
                    editorWf.trigger_type === 'timer' && editorWf.timer && 'font-mono',
                  )}
                >
                  {getTriggerLabel(editorWf).detail}
                </span>
              </div>
              <div className="flex items-center justify-between text-xs tabular-nums">
                <span className="text-[var(--fg-muted)]">画布规模</span>
                <span className="text-[var(--fg-primary)]">
                  {nodes.length} 节点 · {edges.length} 连线
                </span>
              </div>
              <div className="flex items-center justify-between text-xs tabular-nums">
                <span className="text-[var(--fg-muted)]">累计运行</span>
                <span className="text-[var(--fg-primary)]">{editorWf.run_count ?? 0} 次</span>
              </div>
            </div>

            {/* 分类节点统计 */}
            <div className="space-y-2">
              <div className="text-[11px] font-medium text-[var(--fg-muted)]">节点构成</div>
              <div className="grid grid-cols-2 gap-1.5">
                {categoryBreakdown.map(({ meta, count }) => (
                  <div
                    key={meta.id}
                    className="px-2.5 py-2 rounded-lg bg-[var(--tile-bg)] flex items-center justify-between text-xs"
                  >
                    <span className="inline-flex items-center gap-1.5 text-[var(--fg-secondary)]">
                      <span className={cn('h-2 w-2 rounded-full', meta.dotClass)} />
                      {meta.label}
                    </span>
                    <span className="font-semibold text-[var(--fg-primary)] tabular-nums">{count}</span>
                  </div>
                ))}
              </div>
            </div>

            {/* 快捷键与操作引导 */}
            <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2">
              <div className="text-[11px] font-medium text-[var(--fg-muted)]">快捷操作引导</div>
              <ul className="space-y-1.5 text-xs text-[var(--fg-muted)] leading-4.5">
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>从左侧节点库单击添加，或直接拖拽到画布指定位置</span>
                </li>
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>拖动节点左右圆点或在检查器「流程连线」区建立上下游连接</span>
                </li>
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>
                    <kbd className="px-1 py-0.5 rounded bg-[var(--tile-bg)] font-mono text-[11px] text-[var(--fg-secondary)]">⌘/Ctrl+Z</kbd> 撤销、
                    <kbd className="px-1 py-0.5 rounded bg-[var(--tile-bg)] font-mono text-[11px] text-[var(--fg-secondary)]">⌘/Ctrl+S</kbd> 保存、
                    <kbd className="px-1 py-0.5 rounded bg-[var(--tile-bg)] font-mono text-[11px] text-[var(--fg-secondary)]">Delete</kbd> 删除
                  </span>
                </li>
              </ul>
            </div>
          </div>
        )}
      </aside>
    </div>
  )
}

export default function WorkflowsPage() {
  const formId = useId()
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)

  // 筛选状态
  const [stateFilter, setStateFilter] = useState<'all' | WfStateCode>('all')
  const [triggerFilter, setTriggerFilter] = useState<'all' | 'timer' | 'event' | 'manual'>('all')
  const [search, setSearch] = useState('')

  // 创建 / 编辑基本信息弹窗、模板创建弹窗、JSON 导入导出弹窗
  const [metaDialogWf, setMetaDialogWf] = useState<Partial<WorkflowItem> | null>(null)
  const [customEventMode, setCustomEventMode] = useState(false)
  const [resetTarget, setResetTarget] = useState<WorkflowItem | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<WorkflowItem | null>(null)
  const [templateDialogOpen, setTemplateDialogOpen] = useState(false)
  const [transferDialogMode, setTransferDialogMode] = useState<'import' | 'export' | null>(null)
  const [importJsonText, setImportJsonText] = useState('')
  const [exportJsonText, setExportJsonText] = useState('')
  const [importingJson, setImportingJson] = useState(false)
  const [busyWorkflowId, setBusyWorkflowId] = useState<string | null>(null)
  const importFileRef = useRef<HTMLInputElement | null>(null)

  const openMetaDialog = useCallback((wf: Partial<WorkflowItem>) => {
    setCustomEventMode(Boolean(wf.event_type && !WORKFLOW_TRIGGER_EVENT_MAP.has(wf.event_type)))
    setMetaDialogWf(wf)
  }, [])

  // 大尺寸画布编辑器弹窗
  const [editorWfId, setEditorWfId] = useState<string | null>(null)
  const [editorTab, setEditorTab] = useState<'canvas' | 'history'>('canvas')
  const [autoSimulateOnOpen, setAutoSimulateOnOpen] = useState(false)
  const [canvasBaseline, setCanvasBaseline] = useState('')
  const [unsavedRunDialogOpen, setUnsavedRunDialogOpen] = useState(false)
  const [savingAndRunning, setSavingAndRunning] = useState(false)
  const [pendingFocusNodeId, setPendingFocusNodeId] = useState<string | null>(null)
  const [overviewDiagExpanded, setOverviewDiagExpanded] = useState(true)

  // React Flow 画布内部状态
  const [nodes, setNodes, onNodesChange] = useNodesState<Node<WorkflowNodeData>>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge<WorkflowEdgeData>>([])
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [simScenario, setSimScenario] = useState<SimScenario>('normal')
  const [simResult, setSimResult] = useState<WorkflowSimulationResult | null>(null)

  // 节点 JSON 参数校验错误与未修复草稿映射
  const [nodeJsonErrors, setNodeJsonErrors] = useState<Record<string, string>>({})
  const [nodeInvalidDrafts, setNodeInvalidDrafts] = useState<Record<string, WorkflowActionJsonDraft>>({})

  // Undo / Redo 历史栈（最多 50 步）与误删撤销悬浮提示
  const [historyStack, setHistoryStack] = useState<{
    past: CanvasHistorySnapshot[]
    future: CanvasHistorySnapshot[]
  }>({ past: [], future: [] })
  const historyRef = useRef(historyStack)
  historyRef.current = historyStack
  const [undoBanner, setUndoBanner] = useState<{ message: string } | null>(null)
  const undoBannerTimerRef = useRef<number | null>(null)
  const nodesRef = useRef(nodes)
  const edgesRef = useRef(edges)
  nodesRef.current = nodes
  edgesRef.current = edges

  const clearUndoBanner = useCallback(() => {
    if (undoBannerTimerRef.current !== null) {
      window.clearTimeout(undoBannerTimerRef.current)
      undoBannerTimerRef.current = null
    }
    setUndoBanner(null)
  }, [])

  const showUndoBanner = useCallback(
    (message: string) => {
      if (undoBannerTimerRef.current !== null) {
        window.clearTimeout(undoBannerTimerRef.current)
      }
      setUndoBanner({ message })
      undoBannerTimerRef.current = window.setTimeout(() => {
        undoBannerTimerRef.current = null
        setUndoBanner(null)
      }, 6000)
    },
    [],
  )

  useEffect(() => {
    return () => {
      if (undoBannerTimerRef.current !== null) {
        window.clearTimeout(undoBannerTimerRef.current)
      }
    }
  }, [])

  const handleRecordHistory = useCallback((snapshot?: CanvasHistorySnapshot) => {
    const snap = snapshot || cloneCanvasSnapshot(nodesRef.current, edgesRef.current)
    const next = {
      past: [...historyRef.current.past.slice(-(MAX_CANVAS_HISTORY - 1)), snap],
      future: [],
    }
    historyRef.current = next
    setHistoryStack(next)
  }, [])

  const syncSelectionAfterRestore = useCallback(
    (restoredNodes: Node<WorkflowNodeData>[], restoredEdges: Edge<WorkflowEdgeData>[]) => {
      const validNodeIds = new Set(restoredNodes.map(n => n.id))
      const validEdgeIds = new Set(restoredEdges.map(e => e.id))
      setSelectedNodeId(prev => (prev && validNodeIds.has(prev) ? prev : null))
      setSelectedEdgeId(prev => (prev && validEdgeIds.has(prev) ? prev : null))
      setNodeJsonErrors(prev => {
        const next: Record<string, string> = {}
        for (const [k, v] of Object.entries(prev)) {
          if (validNodeIds.has(k)) next[k] = v
        }
        return next
      })
      setNodeInvalidDrafts(prev => {
        const next: Record<string, WorkflowActionJsonDraft> = {}
        for (const [k, v] of Object.entries(prev)) {
          if (validNodeIds.has(k)) next[k] = v
        }
        return next
      })
    },
    [],
  )

  const handleUndo = useCallback(() => {
    const prev = historyRef.current
    if (prev.past.length === 0) return
    const previous = prev.past[prev.past.length - 1]
    const current = cloneCanvasSnapshot(nodesRef.current, edgesRef.current)
    const nextStack = {
      past: prev.past.slice(0, -1),
      future: [current, ...prev.future.slice(0, MAX_CANVAS_HISTORY - 1)],
    }
    historyRef.current = nextStack
    setHistoryStack(nextStack)
    setNodes(previous.nodes)
    setEdges(previous.edges)
    syncSelectionAfterRestore(previous.nodes, previous.edges)
    clearUndoBanner()
  }, [clearUndoBanner, setEdges, setNodes, syncSelectionAfterRestore])

  const handleRedo = useCallback(() => {
    const prev = historyRef.current
    if (prev.future.length === 0) return
    const nextSnap = prev.future[0]
    const current = cloneCanvasSnapshot(nodesRef.current, edgesRef.current)
    const nextStack = {
      past: [...prev.past.slice(-(MAX_CANVAS_HISTORY - 1)), current],
      future: prev.future.slice(1),
    }
    historyRef.current = nextStack
    setHistoryStack(nextStack)
    setNodes(nextSnap.nodes)
    setEdges(nextSnap.edges)
    syncSelectionAfterRestore(nextSnap.nodes, nextSnap.edges)
    clearUndoBanner()
  }, [clearUndoBanner, setEdges, setNodes, syncSelectionAfterRestore])

  const handleDeleteElements = useCallback(
    (nodeIds: string[], edgeIds: string[]) => {
      const nodeIdSet = new Set(nodeIds)
      const explicitEdgeIdSet = new Set(edgeIds)
      const curNodes = nodesRef.current
      const curEdges = edgesRef.current
      const removedNodes = curNodes.filter(n => nodeIdSet.has(n.id))
      const removedEdges = curEdges.filter(
        e => explicitEdgeIdSet.has(e.id) || nodeIdSet.has(e.source) || nodeIdSet.has(e.target),
      )
      if (removedNodes.length === 0 && removedEdges.length === 0) return

      handleRecordHistory(cloneCanvasSnapshot(curNodes, curEdges))
      const removedEdgeIds = new Set(removedEdges.map(e => e.id))
      setNodes(nds => nds.filter(n => !nodeIdSet.has(n.id)))
      setEdges(eds => eds.filter(e => !removedEdgeIds.has(e.id)))
      setSelectedNodeId(prev => (prev && nodeIdSet.has(prev) ? null : prev))
      setSelectedEdgeId(prev => (prev && removedEdgeIds.has(prev) ? null : prev))

      if (removedNodes.length > 0) {
        setNodeJsonErrors(prev => {
          const next = { ...prev }
          for (const id of nodeIdSet) delete next[id]
          return next
        })
        setNodeInvalidDrafts(prev => {
          const next = { ...prev }
          for (const id of nodeIdSet) delete next[id]
          return next
        })
        const title =
          removedNodes.length === 1
            ? `已删除节点「${removedNodes[0].data.label || removedNodes[0].id}」`
            : `已删除 ${removedNodes.length} 个节点`
        const edgeSuffix = removedEdges.length > 0 ? `及 ${removedEdges.length} 条关联连线` : ''
        showUndoBanner(`${title}${edgeSuffix}`)
      }
    },
    [handleRecordHistory, setEdges, setNodes, showUndoBanner],
  )

  const handleNodeJsonErrorChange = useCallback((nodeId: string, error: string | null) => {
    setNodeJsonErrors(prev => {
      if (!error) {
        if (!(nodeId in prev)) return prev
        const next = { ...prev }
        delete next[nodeId]
        return next
      }
      if (prev[nodeId] === error) return prev
      return { ...prev, [nodeId]: error }
    })
  }, [])

  const handleNodeInvalidDraftChange = useCallback((nodeId: string, draft: WorkflowActionJsonDraft | null) => {
    setNodeInvalidDrafts(prev => {
      if (!draft) {
        if (!(nodeId in prev)) return prev
        const next = { ...prev }
        delete next[nodeId]
        return next
      }
      return { ...prev, [nodeId]: draft }
    })
  }, [])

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
  const lastHydratedWfIdRef = useRef('')
  useEffect(() => {
    if (!editorWf) {
      lastHydratedWfIdRef.current = ''
      setCanvasBaseline('')
      setHistoryStack({ past: [], future: [] })
      setNodeJsonErrors({})
      setNodeInvalidDrafts({})
      setUnsavedRunDialogOpen(false)
      clearUndoBanner()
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
    setCanvasBaseline(serializeCanvasSnapshot(n, e))
    setHistoryStack({ past: [], future: [] })
    setNodeJsonErrors({})
    setNodeInvalidDrafts({})
    setSelectedNodeId(null)
    setSelectedEdgeId(null)
    setSimResult(null)
    setUnsavedRunDialogOpen(false)
    clearUndoBanner()
  }, [clearUndoBanner, editorWf, setNodes, setEdges])

  const jsonErrorEntries = useMemo(() => {
    const labelMap = new Map(nodes.map(n => [n.id, n.data?.label || n.id]))
    return Object.entries(nodeJsonErrors)
      .filter(([id, err]) => Boolean(err) && labelMap.has(id))
      .map(([id, message]) => ({
        id,
        label: labelMap.get(id) || id,
        message,
      }))
  }, [nodeJsonErrors, nodes])
  const hasJsonErrors = jsonErrorEntries.length > 0

  const currentCanvasSnapshot = useMemo(
    () => (editorWf ? serializeCanvasSnapshot(nodes, edges) : ''),
    [editorWf, nodes, edges],
  )
  const isCanvasDirty = Boolean(editorWf && canvasBaseline && (currentCanvasSnapshot !== canvasBaseline || hasJsonErrors))
  const { confirmLeave: confirmCanvasLeave, guardDialog: canvasGuardDialog } = useUnsavedGuard(isCanvasDirty)

  const cronPreview = useMemo(
    () => (metaDialogWf?.trigger_type === 'timer' ? describeCron(metaDialogWf.timer || '') : null),
    [metaDialogWf?.trigger_type, metaDialogWf?.timer],
  )

  const handleClearSim = useCallback(() => {
    setSimResult(null)
    setNodes(nds => nds.map(n => ({ ...n, data: { ...n.data, simState: undefined, simMessage: undefined } })))
    setEdges(eds =>
      eds.map(e =>
        buildStyledWorkflowEdge({
          ...e,
          animated: Boolean(e.data?.__meta?.animated),
          data: { ...e.data, simState: undefined, __meta: e.data?.__meta || {} },
        }),
      ),
    )
  }, [setEdges, setNodes])

  const reportJsonErrorsAndFocus = useCallback(() => {
    if (jsonErrorEntries.length === 0) return false
    const first = jsonErrorEntries[0]
    const names = jsonErrorEntries.map(e => `「${e.label}」`).join('、')
    toast.error(`节点 ${names} 存在 JSON 参数语法错误，请先修正后再保存`)
    setEditorTab('canvas')
    setPendingFocusNodeId(first.id)
    return true
  }, [jsonErrorEntries])

  // API Mutations
  const saveCanvasMut = useMutation({
    mutationFn: async () => {
      if (!editorWf) return ''
      if (hasJsonErrors) {
        const names = jsonErrorEntries.map(e => `「${e.label}」`).join('、')
        throw new Error(`节点 ${names} 存在 JSON 语法错误，无法保存`)
      }
      const { actions, flows } = reactFlowToBackend(nodes, edges)
      const res = await api.put(`workflow/${editorWf.id}`, {
        ...editorWf,
        actions,
        flows,
      })
      assertApiSuccess(res, '保存工作流画布失败，请检查节点配置后重试')
      return serializeCanvasSnapshot(nodes, edges)
    },
    onSuccess: savedSnap => {
      if (savedSnap) setCanvasBaseline(savedSnap)
      toast.success('工作流画布已保存')
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存工作流画布失败，请稍后重试'),
  })

  const handleSaveCanvas = useCallback(() => {
    if (reportJsonErrorsAndFocus()) return
    saveCanvasMut.mutate()
  }, [reportJsonErrorsAndFocus, saveCanvasMut])

  // 画布全局快捷键：Cmd/Ctrl+Z（撤销）、Cmd/Ctrl+Shift+Z / Ctrl+Y（重做）、Cmd/Ctrl+S（保存）
  useEffect(() => {
    if (!editorWf) return
    const onKeyDown = (e: KeyboardEvent) => {
      const mod = e.metaKey || e.ctrlKey
      if (!mod || e.altKey) return
      const key = e.key.toLowerCase()
      if (key === 's') {
        e.preventDefault()
        if (!saveCanvasMut.isPending) {
          handleSaveCanvas()
        }
        return
      }
      if (editorTab !== 'canvas' || isEditableKeyboardTarget(e.target)) return
      if (key === 'z' && !e.shiftKey) {
        e.preventDefault()
        handleUndo()
      } else if ((key === 'z' && e.shiftKey) || (key === 'y' && e.ctrlKey)) {
        e.preventDefault()
        handleRedo()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [editorTab, editorWf, handleRedo, handleSaveCanvas, handleUndo, saveCanvasMut.isPending])

  const saveMetaMut = useMutation({
    mutationFn: async (draft: Partial<WorkflowItem>) => {
      if (draft.trigger_type === 'event' && !draft.event_type?.trim()) {
        throw new Error('事件触发工作流必须指定监听事件名')
      }
      const res = draft.id
        ? await api.put(`workflow/${draft.id}`, {
            ...draft,
            event_type: draft.trigger_type === 'event' ? draft.event_type?.trim() : draft.event_type,
          })
        : await api.post('workflow/', {
            name: draft.name?.trim() || `新工作流 ${workflows.length + 1}`,
            description: draft.description || '',
            trigger_type: draft.trigger_type || 'manual',
            timer: draft.trigger_type === 'timer' ? draft.timer || '0 * * * *' : undefined,
            event_type: draft.trigger_type === 'event' ? draft.event_type?.trim() || '' : undefined,
            actions: [],
            flows: [],
          })
      return assertApiSuccess(res, draft.id ? '更新工作流信息失败，请稍后重试' : '新建工作流失败，请稍后重试')
    },
    onSuccess: (_, draft) => {
      toast.success(draft.id ? '工作流信息已更新' : '已新建工作流')
      setMetaDialogWf(null)
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: (err, draft) =>
      toast.error(
        err instanceof Error ? err.message : draft.id ? '更新工作流信息失败，请稍后重试' : '新建工作流失败，请稍后重试',
      ),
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
      (it): it is Record<string, any> =>
        Boolean(it && typeof it === 'object' && !Array.isArray(it) && String(it.name || '').trim()),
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
    mutationFn: async (id: string | number) => {
      const res = await api.delete(`workflow/${id}`)
      return assertApiSuccess(res, '删除工作流失败，请稍后重试')
    },
    onSuccess: () => {
      toast.success('已删除工作流')
      setDeleteTarget(null)
      if (editorWfId && deleteTarget && String(deleteTarget.id) === editorWfId) {
        setEditorWfId(null)
      }
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '删除工作流失败，请稍后重试'),
  })

  const runActionMut = useMutation({
    mutationFn: async ({ id, op }: { id: string | number; op: 'run' | 'start' | 'pause' | 'reset' }) => {
      setBusyWorkflowId(String(id))
      const res = await api.post(`workflow/${id}/${op}${op === 'run' ? '?async=true' : ''}`)
      const failMap = {
        run: '触发工作流执行失败，请检查节点配置后重试',
        start: '启用工作流失败，请稍后重试',
        pause: '暂停工作流失败，请稍后重试',
        reset: '重置工作流状态失败，请稍后重试',
      }
      return assertApiSuccess(res, failMap[op])
    },
    onSuccess: (_, vars) => {
      const msgMap = { run: '已触发立即执行', start: '已启用工作流', pause: '已暂停工作流', reset: '已重置状态' }
      toast.success(msgMap[vars.op])
      void queryClient.invalidateQueries({ queryKey: ['workflow'] })
    },
    onError: (err, vars) => {
      const failMap = {
        run: '触发工作流执行失败，请检查节点配置后重试',
        start: '启用工作流失败，请稍后重试',
        pause: '暂停工作流失败，请稍后重试',
        reset: '重置工作流状态失败，请稍后重试',
      }
      toast.error(err instanceof Error ? err.message : failMap[vars.op])
    },
    onSettled: () => setBusyWorkflowId(null),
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
            ? buildStyledWorkflowEdge({
                ...e,
                data: { ...e.data, simState: er.state, __meta: e.data?.__meta || {} },
              })
            : e
        }),
      )
      const warnDiags = (data.diagnostics || []).filter(d => d.level === 'warning' || d.level === 'error')
      if (warnDiags.length > 0) {
        toast.info(`${data.summary || 'Dry-Run 模拟推演完成'}（共 ${warnDiags.length} 项结构告警，可在下方诊断面板逐项查看定位）`)
      } else {
        toast.success(data.summary || 'Dry-Run 模拟推演完成')
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '模拟推演失败'),
  })

  const handleRunFromEditor = useCallback(() => {
    if (!editorWf || busyWorkflowId === String(editorWf.id)) return
    if (isCanvasDirty) {
      setUnsavedRunDialogOpen(true)
      return
    }
    runActionMut.mutate({ id: editorWf.id, op: 'run' })
  }, [busyWorkflowId, editorWf, isCanvasDirty, runActionMut])

  const handleSaveAndRunFromEditor = useCallback(async () => {
    if (!editorWf || savingAndRunning) return
    if (reportJsonErrorsAndFocus()) {
      setUnsavedRunDialogOpen(false)
      return
    }
    setSavingAndRunning(true)
    try {
      await saveCanvasMut.mutateAsync()
      setUnsavedRunDialogOpen(false)
      runActionMut.mutate({ id: editorWf.id, op: 'run' })
    } catch {
      // 错误已在 saveCanvasMut.onError 提示
    } finally {
      setSavingAndRunning(false)
    }
  }, [editorWf, reportJsonErrorsAndFocus, runActionMut, saveCanvasMut, savingAndRunning])

  const focusNodeInCanvas = useCallback((nodeId: string) => {
    setEditorTab('canvas')
    setPendingFocusNodeId(nodeId)
  }, [])

  // 从卡片点「Dry-Run」直接打开画布并自动执行一次推演
  const triggerSimulate = simulateMut.mutate
  useEffect(() => {
    if (autoSimulateOnOpen && editorWf && nodes.length >= 0) {
      setAutoSimulateOnOpen(false)
      const t = window.setTimeout(() => triggerSimulate(), 180)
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
      const code = normalizeWfState(wf.state)
      if (stateFilter === 'W') {
        if (code !== 'W' && code !== 'S') return false
      } else if (stateFilter !== 'all' && code !== stateFilter) {
        return false
      }
      if (triggerFilter !== 'all' && (wf.trigger_type || 'manual').toLowerCase() !== triggerFilter) return false
      if (!q) return true
      return `${wf.name} ${wf.description || ''} ${wf.timer || ''} ${wf.event_type || ''}`.toLowerCase().includes(q)
    })
  }, [workflows, stateFilter, triggerFilter, search])

  return (
    <div className="space-y-4">
      <HeaderTab
        title="工作流"
        items={[
          { value: 'all', label: '全部', badge: stateCounts.all },
          { value: 'R', label: '运行中', badge: stateCounts.R },
          { value: 'W', label: '就绪', badge: stateCounts.W + stateCounts.S },
          { value: 'F', label: '失败', badge: stateCounts.F },
          { value: 'P', label: '已暂停', badge: stateCounts.P },
        ]}
        value={stateFilter}
        onChange={v => setStateFilter(v as typeof stateFilter)}
        append={
          <>
            {workflows.length > 0 && (
              <>
                <div className="w-[104px] shrink-0">
                  <Select
                    size="sm"
                    value={triggerFilter}
                    onValueChange={v => setTriggerFilter(v as typeof triggerFilter)}
                    options={[
                      { value: 'all', label: '全部触发' },
                      { value: 'timer', label: '定时触发' },
                      { value: 'event', label: '事件触发' },
                      { value: 'manual', label: '手动触发' },
                    ]}
                    className="h-9 sm:h-8 text-xs"
                  />
                </div>
                <SearchInput
                  size="sm"
                  value={search}
                  onValueChange={setSearch}
                  placeholder="搜索工作流..."
                  aria-label="搜索工作流"
                  className="w-full sm:w-40 lg:w-48"
                />
              </>
            )}
            <Button size="sm" variant="secondary" className="h-9 sm:h-8" onClick={() => setTemplateDialogOpen(true)}>
              <Sparkles className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">模板</span>
            </Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  size="icon"
                  variant="secondary"
                  className="h-9 w-9 sm:h-8 sm:w-8"
                  title="更多工作流操作"
                  aria-label="更多工作流操作"
                >
                  <MoreVertical className="h-3.5 w-3.5" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => void listQ.refetch()}>
                  <RefreshCw className={cn('h-3.5 w-3.5', listQ.isFetching && 'animate-spin')} />
                  刷新工作流
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  onSelect={() => {
                    setImportJsonText('')
                    setTransferDialogMode('import')
                  }}
                >
                  <Upload className="h-3.5 w-3.5" />
                  导入工作流
                </DropdownMenuItem>
                {workflows.length > 0 && (
                  <DropdownMenuItem onSelect={() => openExportWorkflows(workflows)}>
                    <Download className="h-3.5 w-3.5" />
                    导出全部工作流
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
            <Button
              size="sm"
              variant="primary"
              className="h-9 sm:h-8"
              onClick={() =>
                openMetaDialog({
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

      {/* 工作流列表卡片网格（顶部状态灯+触发胶囊 / 中部可视化节点链条 / 底部统计+高频操作） */}
      {listQ.isLoading ? (
        <ProgressiveGrid minItemWidth={310} gap={14}>
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-[192px] w-full rounded-xl" />
          ))}
        </ProgressiveGrid>
      ) : listQ.isError ? (
        <QueryErrorState
          title="加载工作流失败"
          error={listQ.error}
          onRetry={() => void listQ.refetch()}
          retrying={listQ.isFetching}
        />
      ) : filteredWorkflows.length === 0 ? (
        <div className="mp-card">
          <EmptyState
            icon={<WorkflowIcon className="h-8 w-8" />}
            title={workflows.length === 0 ? '暂无工作流' : '无匹配工作流'}
            description={
              workflows.length === 0
                ? '可在右上角点击「新建工作流」或使用「模板」快速编排自动化流程'
                : '可尝试清空关键词或切换触发状态筛选'
            }
          />
        </div>
      ) : (
        <ProgressiveGrid minItemWidth={310} gap={14}>
          {filteredWorkflows.map(wf => {
            const st = getWfStateMeta(wf.state)
            const trig = getTriggerLabel(wf)
            const preview = computeActionStepPreview(wf)
            const isPaused = st.code === 'P'
            const isRunning = st.code === 'R'
            const isWfBusy = busyWorkflowId === String(wf.id)
            const visibleSteps = preview.steps.slice(0, 4)
            const overflowSteps = Math.max(0, preview.total - visibleSteps.length)

            return (
              <div key={wf.id} className="mp-hover-area">
                <article
                  className={cn(
                    'mp-card mp-hover-lift relative min-h-[188px] flex flex-col overflow-hidden focus-within:ring-2 focus-within:ring-[var(--focus-ring,var(--accent-primary))]/40',
                    isPaused && 'opacity-85',
                  )}
                >
                  {/* 顶部：图标盒 + 主标题按钮（after:inset-0 覆盖整卡） + 触发方式胶囊 + 状态灯胶囊 + 更多菜单 */}
                  <div className="px-4 pt-3.5 pb-2.5 flex items-start gap-2.5 min-w-0">
                    <div
                      className={cn(
                        'h-9 w-9 rounded-[10px] inline-flex items-center justify-center shrink-0 mt-0.5',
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
                      <h3 className="text-sm font-semibold text-[var(--fg-primary)] truncate leading-snug">
                        <button
                          type="button"
                          onClick={() => openCanvasEditor(wf)}
                          aria-label={`编排工作流：${wf.name}`}
                          className="block max-w-full text-left truncate outline-none cursor-pointer after:absolute after:inset-0 after:rounded-[inherit] after:content-[''] focus-visible:underline"
                        >
                          {wf.name}
                        </button>
                      </h3>
                      <div className="mt-1 flex items-center gap-1.5 min-w-0">
                        <span className="px-1.5 py-[1px] rounded text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-secondary)] shrink-0">
                          {trig.label}
                        </span>
                        <span
                          className={cn(
                            'text-xs text-[var(--fg-muted)] truncate',
                            trig.icon === 'timer' && wf.timer && 'font-mono',
                          )}
                          title={trig.title || trig.detail}
                        >
                          {trig.detail}
                        </span>
                      </div>
                    </div>

                    <div className="relative z-10 flex items-center gap-1 shrink-0">
                      <span
                        className={cn(
                          'h-[22px] px-2 rounded-full text-[11px] font-medium inline-flex items-center gap-1.5 leading-none',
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
                            className="h-10 w-10 sm:h-[26px] sm:w-[26px] rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer"
                            title="更多操作"
                            aria-label={`更多操作：${wf.name}`}
                          >
                            <MoreVertical className="h-3.5 w-3.5" />
                          </button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem onSelect={() => openMetaDialog(wf)}>
                            <Edit3 className="h-3.5 w-3.5" />
                            编辑基本信息
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => openCanvasEditor(wf)}>
                            <Sliders className="h-3.5 w-3.5" />
                            编排画布
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => openCanvasEditor(wf, true)}>
                            <FlaskConical className="h-3.5 w-3.5" />
                            Dry-Run 模拟推演
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => setResetTarget(wf)}>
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

                  {/* 中部：可视化极简节点步骤链条预览 */}
                  <div className="mx-4 my-1.5 px-3 py-2.5 rounded-xl bg-[var(--surface-recessed)] space-y-2">
                    <div className="flex items-center justify-between text-[11px] text-[var(--fg-muted)] tabular-nums">
                      <span className="inline-flex items-center gap-1.5">
                        <span>流程链条</span>
                        {preview.total > 1 && preview.flowCount === 0 && (
                          <span className="px-1.5 py-0.5 rounded bg-[var(--status-warn-soft)] text-[var(--status-warn)] text-[11px] font-medium leading-none">
                            未连线
                          </span>
                        )}
                      </span>
                      <span className="tabular-nums">
                        {preview.total} 节点 · {preview.flowCount} 连线
                      </span>
                    </div>

                    {visibleSteps.length === 0 ? (
                      <div className="text-xs text-[var(--fg-muted)] py-0.5">
                        暂无节点，点击卡片进入画布编排
                      </div>
                    ) : (
                      <div className="flex flex-wrap items-center gap-1">
                        {visibleSteps.map((step, idx) => {
                          const stepTone =
                            step.status === 'done'
                              ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
                              : step.status === 'running'
                                ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] ring-1 ring-[var(--accent-primary)]/40 animate-pulse'
                                : step.status === 'failed'
                                  ? 'bg-[var(--status-err-soft)] text-[var(--status-err)]'
                                  : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]'

                          return (
                            <div key={step.id} className="inline-flex items-center gap-1 max-w-full">
                              <span
                                className={cn(
                                  'inline-flex items-center gap-1 px-2 py-[3px] rounded-md text-[11px] font-medium max-w-[116px] leading-none',
                                  stepTone,
                                )}
                                title={step.name}
                              >
                                <WorkflowActionIcon actionType={step.actionType} className="h-3 w-3 shrink-0" />
                                <span className="truncate">{step.name}</span>
                              </span>
                              {(idx < visibleSteps.length - 1 || overflowSteps > 0) &&
                                (preview.flowCount > 0 ? (
                                  <ArrowRight className="h-3 w-3 text-[var(--fg-muted)] shrink-0 opacity-60" />
                                ) : (
                                  <span className="text-[11px] text-[var(--fg-muted)] opacity-55 px-0.5">·</span>
                                ))}
                            </div>
                          )
                        })}
                        {overflowSteps > 0 && (
                          <span className="px-1.5 py-[3px] rounded-md text-[11px] font-medium tabular-nums bg-[var(--tile-bg)] text-[var(--fg-muted)] leading-none">
                            +{overflowSteps}
                          </span>
                        )}
                      </div>
                    )}
                  </div>

                  {/* 底部：简洁运行统计 + 高频快捷操作（启停 / 立即执行 / 编排画布） */}
                  <div className="mt-auto px-4 pb-3.5 pt-2 flex items-center justify-between gap-2">
                    <div className="min-w-0 flex-1 text-xs truncate">
                      {isRunning ? (
                        <span className="inline-flex items-center gap-1 text-[var(--accent-text)] font-medium">
                          <Activity className="h-3 w-3 animate-pulse shrink-0" />
                          <span className="truncate">{wf.current_action || '正在执行节点...'}</span>
                        </span>
                      ) : st.code === 'F' && wf.result ? (
                        <span className="text-[var(--status-err)] truncate block" title={wf.result}>
                          {wf.result}
                        </span>
                      ) : (
                        <span className="inline-flex items-center gap-2 text-[var(--fg-muted)] tabular-nums">
                          <span className="inline-flex items-center gap-1 truncate">
                            <History className="h-3 w-3 shrink-0" />
                            {wf.last_time ? formatRelativeTime(wf.last_time) : '从未执行'}
                          </span>
                          <span className="opacity-40">·</span>
                          <span className="tabular-nums shrink-0">{wf.run_count ?? 0} 次</span>
                        </span>
                      )}
                    </div>

                    <div className="relative z-10 flex items-center gap-1 shrink-0">
                      <button
                        type="button"
                        disabled={isWfBusy}
                        onClick={() => {
                          if (isWfBusy) return
                          runActionMut.mutate({ id: wf.id, op: isPaused ? 'start' : 'pause' })
                        }}
                        title={isPaused ? '启用工作流' : '暂停工作流'}
                        className={cn(
                          'h-10 px-3 sm:h-[26px] sm:px-2 rounded-[7px] text-[11px] font-medium inline-flex items-center gap-1 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed',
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
                        disabled={isWfBusy}
                        onClick={() => {
                          if (isWfBusy) return
                          runActionMut.mutate({ id: wf.id, op: 'run' })
                        }}
                        title="立即执行"
                        aria-label={`立即执行：${wf.name}`}
                        className="h-10 w-10 sm:h-[26px] sm:w-[26px] rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--status-ok)] hover:bg-[var(--status-ok-soft)] inline-flex items-center justify-center transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                      >
                        <Play className="h-3 w-3" />
                      </button>

                      <button
                        type="button"
                        onClick={() => openCanvasEditor(wf)}
                        title="编排画布"
                        className="h-10 px-3 sm:h-[26px] sm:px-2 rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] text-[11px] font-medium inline-flex items-center gap-1 transition-colors cursor-pointer"
                      >
                        <Sliders className="h-3 w-3" />
                        编排
                      </button>
                    </div>
                  </div>
                </article>
              </div>
            )
          })}
        </ProgressiveGrid>
      )}

      {/* ==================== 大尺寸三栏画布编辑器 + 执行历史弹窗 ==================== */}
      <Dialog
        open={Boolean(editorWf)}
        onOpenChange={open => {
          if (!open) {
            confirmCanvasLeave(() => setEditorWfId(null))
          }
        }}
      >
        <DialogContent size="full" className="p-0 overflow-hidden max-w-[96vw] h-[91vh]">
          {editorWf && (
            <>
              <DialogHeader className="px-3 sm:px-4 py-2.5 pr-11 sm:pr-12 flex flex-col sm:flex-row sm:items-center sm:justify-between gap-2 shrink-0">
                <div className="flex flex-wrap items-center gap-2 sm:gap-3 min-w-0">
                  <DialogTitle className="truncate max-w-[200px] sm:max-w-[260px]">{editorWf.name}</DialogTitle>
                  {isCanvasDirty && (
                    <Badge tone="warn" className="shrink-0">
                      未保存
                    </Badge>
                  )}
                  <SegmentedControl
                    roleMode="tab"
                    size="sm"
                    ariaLabel="画布视图切换"
                    value={editorTab}
                    onValueChange={v => setEditorTab(v as 'canvas' | 'history')}
                    options={[
                      { value: 'canvas', label: '画布编排' },
                      { value: 'history', label: '运行概要与推演' },
                    ]}
                  />
                </div>

                <div className="flex items-center justify-end gap-1.5 shrink-0">
                  {/* >= sm 宽屏直接展示 日志 + 执行按钮 */}
                  <Button
                    size="xs"
                    variant="ghost"
                    className="hidden sm:inline-flex"
                    onClick={() => openLogModal({ scope: 'workflow', search: editorWf.name })}
                  >
                    <ScrollText className="h-3.5 w-3.5" />
                    日志
                  </Button>
                  <Button
                    size="xs"
                    variant="secondary"
                    className="hidden sm:inline-flex"
                    disabled={busyWorkflowId === String(editorWf.id)}
                    title={
                      isCanvasDirty
                        ? '画布有未保存更改，点击选择保存并运行或仅运行已保存版本'
                        : '立即触发工作流执行'
                    }
                    onClick={handleRunFromEditor}
                  >
                    <Play className="h-3.5 w-3.5" />
                    {isCanvasDirty ? '保存并执行' : '立即执行'}
                  </Button>

                  {/* < 640px 窄屏将 日志 / 执行 收进 DropdownMenu 避免横向溢出与关闭按钮重叠 */}
                  <div className="sm:hidden">
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button
                          size="icon"
                          variant="secondary"
                          className="h-8 w-8"
                          aria-label="更多画布操作"
                          title="更多画布操作"
                        >
                          <MoreVertical className="h-3.5 w-3.5" />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem
                          disabled={busyWorkflowId === String(editorWf.id)}
                          onSelect={handleRunFromEditor}
                        >
                          <Play className="h-3.5 w-3.5" />
                          {isCanvasDirty ? '保存并执行' : '立即执行'}
                        </DropdownMenuItem>
                        <DropdownMenuItem onSelect={() => openLogModal({ scope: 'workflow', search: editorWf.name })}>
                          <ScrollText className="h-3.5 w-3.5" />
                          查看运行日志
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>

                  <span
                    className="inline-flex"
                    title={
                      hasJsonErrors
                        ? `节点 ${jsonErrorEntries.map(e => `「${e.label}」`).join('、')} 存在 JSON 语法错误，修正后方可保存`
                        : '保存画布 (⌘S / Ctrl+S)'
                    }
                  >
                    <Button
                      size="xs"
                      variant="primary"
                      disabled={hasJsonErrors}
                      loading={saveCanvasMut.isPending}
                      onClick={handleSaveCanvas}
                    >
                      <Save className="h-3.5 w-3.5" />
                      保存画布
                    </Button>
                  </span>
                </div>
              </DialogHeader>

              {editorTab === 'canvas' ? (
                <ReactFlowProvider>
                  <WorkflowCanvasWorkspace
                    editorWf={editorWf}
                    nodes={nodes}
                    edges={edges}
                    setNodes={setNodes}
                    setEdges={setEdges}
                    onNodesChange={onNodesChange}
                    onEdgesChange={onEdgesChange}
                    selectedNodeId={selectedNodeId}
                    selectedEdgeId={selectedEdgeId}
                    setSelectedNodeId={setSelectedNodeId}
                    setSelectedEdgeId={setSelectedEdgeId}
                    simScenario={simScenario}
                    setSimScenario={setSimScenario}
                    simResult={simResult}
                    onClearSim={handleClearSim}
                    simPending={simulateMut.isPending}
                    onRunSim={() => simulateMut.mutate()}
                    canUndo={historyStack.past.length > 0}
                    canRedo={historyStack.future.length > 0}
                    onUndo={handleUndo}
                    onRedo={handleRedo}
                    onRecordHistory={handleRecordHistory}
                    onDeleteElements={handleDeleteElements}
                    undoBanner={undoBanner}
                    onUndoBannerUndo={handleUndo}
                    onDismissUndoBanner={clearUndoBanner}
                    nodeJsonErrors={nodeJsonErrors}
                    nodeInvalidDrafts={nodeInvalidDrafts}
                    onNodeJsonErrorChange={handleNodeJsonErrorChange}
                    onNodeInvalidDraftChange={handleNodeInvalidDraftChange}
                    pendingFocusNodeId={pendingFocusNodeId}
                    onPendingFocusHandled={() => setPendingFocusNodeId(null)}
                  />
                </ReactFlowProvider>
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
                      <div className="mt-1 text-sm font-semibold tabular-nums text-[var(--fg-primary)]">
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

                  {/* 模拟推演模式与安全说明 */}
                  <div className="mp-well p-3.5 space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="text-xs font-semibold text-[var(--fg-primary)]">Dry-Run 模拟推演模式</div>
                      <div className="flex items-center gap-2">
                        <div className="w-32">
                          <Select
                            size="sm"
                            aria-label="概要页模拟推演模式"
                            value={simScenario}
                            onValueChange={v => setSimScenario(v as SimScenario)}
                            options={SIM_SCENARIO_OPTIONS.map(o => ({ value: o.value, label: o.label }))}
                          />
                        </div>
                        <Button size="xs" variant="secondary" loading={simulateMut.isPending} onClick={() => simulateMut.mutate()}>
                          <FlaskConical className="h-3.5 w-3.5" />
                          执行推演
                        </Button>
                      </div>
                    </div>
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                      {SIM_SCENARIO_OPTIONS.map(item => {
                        const active = item.value === simScenario
                        return (
                          <button
                            key={item.value}
                            type="button"
                            onClick={() => setSimScenario(item.value)}
                            className={cn(
                              'text-left rounded-lg p-2.5 border transition-colors cursor-pointer space-y-1',
                              active
                                ? 'bg-[var(--accent-soft)]/50 border-[var(--accent-primary)]/60'
                                : 'bg-[var(--bg-surface)] border-[var(--border-hairline)] hover:border-[var(--border-strong)]',
                            )}
                          >
                            <div className="flex items-center justify-between gap-2">
                              <span className="text-xs font-semibold text-[var(--fg-primary)]">{item.label}</span>
                              <Badge tone={item.tone} className="text-[11px]">
                                {item.safetyTag}
                              </Badge>
                            </div>
                            <p className="text-[11px] text-[var(--fg-secondary)] leading-4.5">{item.description}</p>
                          </button>
                        )
                      })}
                    </div>
                  </div>

                  {/* 完整 Dry-Run 诊断清单 */}
                  {simResult && simResult.diagnostics && simResult.diagnostics.length > 0 && (
                    <div className="mp-well p-3.5 space-y-2">
                      <button
                        type="button"
                        aria-expanded={overviewDiagExpanded}
                        onClick={() => setOverviewDiagExpanded(v => !v)}
                        className="w-full flex items-center justify-between gap-2 text-left cursor-pointer"
                      >
                        <div className="flex items-center gap-2">
                          <span className="text-xs font-semibold text-[var(--fg-primary)]">
                            Dry-Run 诊断清单（{simResult.diagnostics.length}）
                          </span>
                          <Badge
                            tone={
                              simResult.diagnostics.some(d => d.level === 'error')
                                ? 'err'
                                : simResult.diagnostics.some(d => d.level === 'warning')
                                  ? 'warn'
                                  : 'info'
                            }
                          >
                            {simResult.diagnostics.filter(d => d.level === 'error').length > 0
                              ? '含错误'
                              : simResult.diagnostics.filter(d => d.level === 'warning').length > 0
                                ? '含警告'
                                : '结构提示'}
                          </Badge>
                        </div>
                        {overviewDiagExpanded ? (
                          <ChevronUp className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                        ) : (
                          <ChevronDown className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                        )}
                      </button>

                      {overviewDiagExpanded && (
                        <div className="divide-y divide-[var(--mp-hairline)]">
                          {simResult.diagnostics.map((diag, idx) => {
                            const matchedNode = diag.node_id ? nodes.find(n => n.id === diag.node_id) : null
                            const nodeLabel = matchedNode?.data?.label || diag.node_id
                            return (
                              <div
                                key={`${diag.level}-${diag.node_id || 'global'}-${idx}`}
                                className="py-2 flex items-start justify-between gap-2 text-xs"
                              >
                                <div className="flex items-start gap-2 min-w-0 flex-1">
                                  <Badge tone={getSimDiagnosticLevelTone(diag.level)} className="shrink-0 mt-0.5 text-[11px]">
                                    {formatSimDiagnosticLevelLabel(diag.level)}
                                  </Badge>
                                  <div className="min-w-0 flex-1">
                                    {nodeLabel && (
                                      <span className="font-medium text-[var(--fg-primary)] mr-1.5">[{nodeLabel}]</span>
                                    )}
                                    <span className="text-[var(--fg-secondary)] break-words">{diag.message}</span>
                                  </div>
                                </div>
                                {matchedNode && (
                                  <button
                                    type="button"
                                    onClick={() => focusNodeInCanvas(matchedNode.id)}
                                    className="shrink-0 text-[11px] font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
                                  >
                                    定位节点
                                  </button>
                                )}
                              </div>
                            )
                          })}
                        </div>
                      )}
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
                          const existsInCanvas = nodes.some(n => n.id === nodeId)
                          return (
                            <div key={nodeId} className="py-2 flex items-center justify-between gap-2 text-xs">
                              <div className="flex items-center gap-2 min-w-0 flex-1">
                                <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">#{idx + 1}</span>
                                {existsInCanvas ? (
                                  <button
                                    type="button"
                                    onClick={() => focusNodeInCanvas(nodeId)}
                                    className="font-medium text-[var(--fg-primary)] hover:text-[var(--accent-text)] hover:underline truncate cursor-pointer"
                                  >
                                    {nodeRes.name}
                                  </button>
                                ) : (
                                  <span className="font-medium text-[var(--fg-primary)] truncate">{nodeRes.name}</span>
                                )}
                                <span className="text-[var(--fg-muted)] truncate">{nodeRes.message}</span>
                              </div>
                              <Badge tone={getWorkflowSimNodeStateTone(nodeRes.state)}>
                                {formatWorkflowSimNodeStateLabel(nodeRes.state)}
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
                <Label htmlFor={`${formId}-meta-name`}>名称</Label>
                <Input
                  id={`${formId}-meta-name`}
                  value={metaDialogWf.name || ''}
                  onChange={e => setMetaDialogWf({ ...metaDialogWf, name: e.target.value })}
                  placeholder="例如 每日番剧 RSS 追更"
                />
              </div>
              <div>
                <Label htmlFor={`${formId}-meta-desc`}>描述</Label>
                <Input
                  id={`${formId}-meta-desc`}
                  value={metaDialogWf.description || ''}
                  onChange={e => setMetaDialogWf({ ...metaDialogWf, description: e.target.value })}
                  placeholder="可选备注"
                />
              </div>
              <div>
                <Label htmlFor={`${formId}-meta-trigger`}>触发方式</Label>
                <Select
                  id={`${formId}-meta-trigger`}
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
                <div className="space-y-1.5">
                  <Label htmlFor="workflow-cron-input">Cron 表达式</Label>
                  <Input
                    id="workflow-cron-input"
                    value={metaDialogWf.timer || ''}
                    onChange={e => setMetaDialogWf({ ...metaDialogWf, timer: e.target.value })}
                    placeholder="0 * * * *"
                    aria-invalid={cronPreview ? !cronPreview.valid : undefined}
                    className={cn(
                      'font-mono text-xs',
                      cronPreview && !cronPreview.valid && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                    )}
                  />
                  {cronPreview &&
                    (cronPreview.valid ? (
                      <div className="rounded-lg bg-[var(--surface-recessed)] px-2.5 py-1.5 text-xs space-y-0.5">
                        <div className="text-[var(--fg-primary)] font-medium">{cronPreview.description}</div>
                        {cronPreview.nextRunText && (
                          <div className="text-[var(--fg-muted)] text-[11px] tabular-nums">
                            下次触发：{cronPreview.nextRunText}
                          </div>
                        )}
                      </div>
                    ) : (
                      <p role="alert" className="text-xs text-[var(--status-err)]">
                        {cronPreview.error}
                      </p>
                    ))}
                </div>
              )}
              {metaDialogWf.trigger_type === 'event' && (() => {
                const currentEv = metaDialogWf.event_type || ''
                const isKnown = currentEv !== '' && WORKFLOW_TRIGGER_EVENT_MAP.has(currentEv)
                const selectValue =
                  customEventMode || (currentEv !== '' && !isKnown) ? CUSTOM_EVENT_SENTINEL : currentEv
                return (
                  <div className="space-y-2">
                    <div>
                      <Label htmlFor={`${formId}-meta-event`}>监听事件名</Label>
                      <Select
                        id={`${formId}-meta-event`}
                        value={selectValue}
                        placeholder="选择系统事件或自定义"
                        onValueChange={val => {
                          if (val === CUSTOM_EVENT_SENTINEL) {
                            setCustomEventMode(true)
                            if (isKnown) {
                              setMetaDialogWf({ ...metaDialogWf, event_type: '' })
                            }
                          } else {
                            setCustomEventMode(false)
                            setMetaDialogWf({ ...metaDialogWf, event_type: val })
                          }
                        }}
                        options={[
                          { value: '', label: '请选择系统事件', disabled: true },
                          ...WORKFLOW_TRIGGER_EVENTS.map(ev => ({
                            value: ev.value,
                            label: `${ev.label}（${ev.value}）`,
                          })),
                          { value: CUSTOM_EVENT_SENTINEL, label: '自定义事件名…' },
                        ]}
                      />
                    </div>
                    {selectValue === CUSTOM_EVENT_SENTINEL && (
                      <div>
                        <Label htmlFor="workflow-custom-event-input">自定义事件名</Label>
                        <Input
                          id="workflow-custom-event-input"
                          value={currentEv}
                          aria-invalid={!currentEv.trim()}
                          onChange={e => setMetaDialogWf({ ...metaDialogWf, event_type: e.target.value })}
                          placeholder="输入自定义事件标识，如 plugin.custom_event"
                          className={cn(
                            'font-mono text-xs',
                            !currentEv.trim() && 'border-[var(--status-err)] focus:border-[var(--status-err)]',
                          )}
                        />
                      </div>
                    )}
                    {!currentEv.trim() && (
                      <p role="alert" className="text-xs text-[var(--status-err)]">
                        请选择系统事件或填写自定义事件名
                      </p>
                    )}
                  </div>
                )
              })()}
            </DialogBody>
          )}
          <DialogFooter>
            <Button variant="ghost" size="sm" onClick={() => setMetaDialogWf(null)}>
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={
                !metaDialogWf?.name?.trim() ||
                (metaDialogWf?.trigger_type === 'timer' && Boolean(cronPreview && !cronPreview.valid)) ||
                (metaDialogWf?.trigger_type === 'event' && !metaDialogWf.event_type?.trim())
              }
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
                  <Label htmlFor={`${formId}-import-json`} className="mb-0">
                    工作流定义 JSON
                  </Label>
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
                  id={`${formId}-import-json`}
                  rows={10}
                  value={importJsonText}
                  onChange={e => setImportJsonText(e.target.value)}
                  placeholder='{"name": "我的工作流", "trigger_type": "timer", "timer": "0 * * * *", "actions": [], "flows": []}'
                  className="font-mono text-xs"
                />
              </>
            ) : (
              <>
                <InlineNote tone="warn">
                  导出的 JSON 包含节点原始配置（如 RSS 订阅地址中的 passkey / authkey 等敏感凭据），对外分享前请先手动脱敏。
                </InlineNote>
                <Textarea
                  rows={12}
                  readOnly
                  value={exportJsonText}
                  aria-label="导出的工作流 JSON"
                  className="font-mono text-xs"
                />
              </>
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
                  onClick={async () => {
                    const ok = await copyTextToClipboard(exportJsonText)
                    if (ok) toast.success('已复制工作流 JSON')
                    else toast.error('复制工作流 JSON 失败，请手动全选复制或下载文件')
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

      {/* 重置工作流状态高危确认弹窗 */}
      <DangerConfirmDialog
        open={Boolean(resetTarget)}
        onOpenChange={open => {
          if (!open && !runActionMut.isPending) setResetTarget(null)
        }}
        title={`重置工作流「${resetTarget?.name ?? ''}」状态？`}
        description="将清除运行计数与上下文，并恢复为就绪状态。"
        impacts={[
          '状态恢复为「就绪」，累计运行次数清零',
          '清空当前执行节点、最近结果与上下文记忆',
          '重新同步定时或事件触发器（原暂停状态将恢复监听）',
        ]}
        confirmText="重置状态"
        loading={runActionMut.isPending}
        onConfirm={async () => {
          if (!resetTarget) return
          try {
            await runActionMut.mutateAsync({ id: resetTarget.id, op: 'reset' })
            setResetTarget(null)
          } catch {
            // 错误已在 mutation onError 中提示，保持弹窗供用户确认或重试
          }
        }}
      />

      {/* 未保存画布点击执行轻确认弹窗 */}
      <Dialog
        open={unsavedRunDialogOpen}
        onOpenChange={open => {
          if (!open && !savingAndRunning) setUnsavedRunDialogOpen(false)
        }}
      >
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>画布存在未保存更改</DialogTitle>
            <DialogDescription>
              当前工作流「{editorWf?.name ?? ''}」的画布编辑尚未保存。直接执行将运行旧版本编排，建议先保存后再运行。
            </DialogDescription>
          </DialogHeader>
          {hasJsonErrors && (
            <DialogBody className="pt-0">
              <InlineNote tone="err">
                节点 {jsonErrorEntries.map(e => `「${e.label}」`).join('、')} 存在 JSON 语法错误，修正前无法保存新版本。
              </InlineNote>
            </DialogBody>
          )}
          <DialogFooter className="flex-wrap">
            <Button
              variant="ghost"
              size="sm"
              disabled={savingAndRunning}
              onClick={() => setUnsavedRunDialogOpen(false)}
            >
              取消
            </Button>
            <Button
              variant="secondary"
              size="sm"
              disabled={savingAndRunning || !editorWf}
              onClick={() => {
                if (!editorWf) return
                setUnsavedRunDialogOpen(false)
                runActionMut.mutate({ id: editorWf.id, op: 'run' })
              }}
            >
              仅运行已保存版本
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={hasJsonErrors || !editorWf}
              loading={savingAndRunning || saveCanvasMut.isPending}
              onClick={() => void handleSaveAndRunFromEditor()}
            >
              <Save className="h-3.5 w-3.5" />
              保存并运行
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 删除工作流高危确认弹窗 */}
      <DangerConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={open => {
          if (!open && !deleteWfMut.isPending) setDeleteTarget(null)
        }}
        title={`删除工作流「${deleteTarget?.name ?? ''}」？`}
        description="删除后将永久移除该工作流及其全部配置，无法恢复。"
        impacts={[
          '立即停用该工作流的定时或事件触发器',
          '永久清除全部画布编排、连线条件与节点参数',
          '清除累计运行统计与最近执行记录，且不可恢复',
        ]}
        confirmText="删除工作流"
        loading={deleteWfMut.isPending}
        onConfirm={async () => {
          if (!deleteTarget) return
          try {
            await deleteWfMut.mutateAsync(deleteTarget.id)
          } catch {
            // 错误已在 mutation onError 中提示，保持弹窗供用户确认或重试
          }
        }}
      />

      {canvasGuardDialog}
    </div>
  )
}
