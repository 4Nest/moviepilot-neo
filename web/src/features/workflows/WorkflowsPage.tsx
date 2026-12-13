import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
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
  ArrowRight,
  Clock,
  Copy,
  Download,
  Edit3,
  Eraser,
  FlaskConical,
  GitBranch,
  Hand,
  History,
  LayoutGrid,
  Maximize2,
  MoreVertical,
  PanelLeftClose,
  PanelLeftOpen,
  Pause,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  ShieldAlert,
  Sliders,
  Sparkles,
  Trash2,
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
  Input,
  Label,
  ProgressiveGrid,
  QueryErrorState,
  SearchInput,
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
import { formatTransferStateLabel, formatWorkflowScenarioLabel } from '@/lib/displayLabels'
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
import { WorkflowActionForm } from './WorkflowActionForm'
import { WorkflowTemplateDialog } from './WorkflowTemplateDialog'
import { describeCron } from './cronDescribe'

const nodeTypes = { workflowAction: WorkflowActionNode }

const EDGE_CONDITION_PRESETS = [
  { label: '有候选资源', expr: 'torrents.count > 0' },
  { label: '有候选媒体', expr: 'medias.count > 0' },
  { label: '上步产出非空', expr: 'last.torrents.count > 0' },
]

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
  simScenario: 'live_dry_run' | 'normal' | 'empty_source' | 'empty_filter'
  setSimScenario: (s: 'live_dry_run' | 'normal' | 'empty_source' | 'empty_filter') => void
  simResult: WorkflowSimulationResult | null
  onClearSim: () => void
  simPending: boolean
  onRunSim: () => void
}

/**
 * n8n / Dify 三栏专业画布工作台（内嵌于 ReactFlowProvider，支持拖放坐标换算与自动排版 fitView）。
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
}: WorkflowCanvasWorkspaceProps) {
  const { screenToFlowPosition, fitView } = useReactFlow()
  const [paletteOpen, setPaletteOpen] = useState(() =>
    typeof window === 'undefined' ? true : window.innerWidth >= 1024,
  )

  // 切换工作流时自动适配视图
  useEffect(() => {
    const t = window.setTimeout(() => {
      void fitView({ padding: 0.22, duration: 220 })
    }, 60)
    return () => window.clearTimeout(t)
  }, [editorWf.id, fitView])

  const onConnect = useCallback(
    (conn: Connection) => {
      if (!conn.source || !conn.target || conn.source === conn.target) return
      setEdges(eds => {
        const dup = eds.some(e => e.source === conn.source && e.target === conn.target)
        if (dup) return eds
        const edgeId = `e-${conn.source}-${conn.target}-${Date.now().toString(36)}`
        const styled = buildStyledWorkflowEdge({
          id: edgeId,
          source: conn.source,
          target: conn.target,
          sourceHandle: WORKFLOW_HANDLE_OUT,
          targetHandle: WORKFLOW_HANDLE_IN,
          animated: false,
          data: { condition: '', __meta: { id: edgeId } },
        })
        return addEdge(styled, eds)
      })
    },
    [setEdges],
  )

  const handleAddNodeByClick = useCallback(
    (actionType: string) => {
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
    [nodes, setNodes, setSelectedEdgeId, setSelectedNodeId],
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
      const flowPos = screenToFlowPosition({ x: e.clientX, y: e.clientY })
      const newNode = createWorkflowNode(actionType, { x: flowPos.x - 128, y: flowPos.y - 42 })
      setNodes(nds => [...nds, newNode])
      setSelectedNodeId(newNode.id)
      setSelectedEdgeId(null)
    },
    [screenToFlowPosition, setNodes, setSelectedEdgeId, setSelectedNodeId],
  )

  const handleAutoLayout = useCallback(() => {
    if (nodes.length === 0) return
    const arranged = autoLayoutWorkflowNodes(nodes, edges)
    setNodes(arranged)
    window.setTimeout(() => {
      void fitView({ padding: 0.2, duration: 280 })
    }, 40)
    toast.success('已按拓扑层级自动排版')
  }, [edges, fitView, nodes, setNodes])

  const handleDuplicateSelectedNode = useCallback(
    (node: Node<WorkflowNodeData>) => {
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
    [setNodes, setSelectedEdgeId, setSelectedNodeId],
  )

  // 动态按选中态与推演态着色所有连线，保障清晰可见
  const renderedEdges = useMemo(
    () => edges.map(edge => buildStyledWorkflowEdge(edge, { selected: edge.id === selectedEdgeId })),
    [edges, selectedEdgeId],
  )

  const selectedNode = useMemo(() => nodes.find(n => n.id === selectedNodeId) || null, [nodes, selectedNodeId])
  const selectedEdge = useMemo(() => edges.find(e => e.id === selectedEdgeId) || null, [edges, selectedEdgeId])

  const selectedEdgeEndpoints = useMemo(() => {
    if (!selectedEdge) return null
    const srcNode = nodes.find(n => n.id === selectedEdge.source)
    const tgtNode = nodes.find(n => n.id === selectedEdge.target)
    return {
      sourceLabel: srcNode?.data?.label || selectedEdge.source,
      targetLabel: tgtNode?.data?.label || selectedEdge.target,
    }
  }, [nodes, selectedEdge])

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

  const inspectorActive = Boolean(selectedNode || selectedEdge)

  return (
    <div className="relative flex-1 min-h-0 flex overflow-hidden">
      {/* 左栏：可折叠分类节点库（<lg 抽屉覆盖，避免挤压画布） */}
      {paletteOpen && (
        <WorkflowNodePalette onAddNode={handleAddNodeByClick} onClose={() => setPaletteOpen(false)} />
      )}

      {/* 中栏：精简工具条 + 高颜值 React Flow 画布 + 推演摘要条 */}
      <div className="flex-1 min-w-0 flex flex-col min-h-0 overflow-hidden">
        {/* 顶部精简吸顶工具条 */}
        <div className="px-3 py-2 bg-[var(--bg-surface)] border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-2 shrink-0">
          <div className="flex items-center gap-1.5">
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
                value={simScenario}
                onValueChange={v => setSimScenario(v as typeof simScenario)}
                options={[
                  { value: 'normal', label: '标准推演' },
                  { value: 'live_dry_run', label: '实库演练' },
                  { value: 'empty_source', label: '空源测试' },
                  { value: 'empty_filter', label: '过滤全空' },
                ]}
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
              bgColor="var(--bg-surface)"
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

          {/* 空画布友好引导 */}
          {nodes.length === 0 && (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-6">
              <div className="max-w-xs text-center space-y-2 rounded-2xl border border-dashed border-[var(--border-strong)] bg-[var(--bg-surface)] px-6 py-5">
                <div className="mx-auto h-9 w-9 rounded-xl bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center">
                  <WorkflowIcon className="h-4.5 w-4.5" />
                </div>
                <div className="text-xs font-semibold text-[var(--fg-primary)]">开始编排工作流</div>
                <p className="text-[11.5px] text-[var(--fg-muted)] leading-5">
                  从左侧节点库单击添加或直接拖拽节点到画布中，拖拉节点左右圆点建立执行连线。
                </p>
              </div>
            </div>
          )}
        </div>

        {/* Simulate 推演摘要条 */}
        {simResult && (
          <div className="px-3.5 py-2 border-t border-[var(--mp-hairline)] bg-[var(--bg-sidebar)] flex items-center justify-between gap-3 text-xs shrink-0">
            <div className="flex items-center gap-2 min-w-0">
              <Badge tone={simResult.success ? 'ok' : 'err'}>{formatSimScenarioLabel(simResult.scenario)}</Badge>
              <span className="text-[var(--fg-primary)] truncate">{simResult.summary}</span>
            </div>
            <span className="text-[11px] text-[var(--fg-muted)] shrink-0 tabular-nums">
              {simResult.execution_order.length} 步
            </span>
          </div>
        )}
      </div>

      {/* 右栏（340px）：属性检查器（<xl 仅选中节点/连线时以抽屉滑出，避免挤占窄屏画布） */}
      <aside
        className={cn(
          'w-[340px] shrink-0 overflow-y-auto bg-[var(--bg-surface)] flex-col border-l border-[var(--mp-hairline)]',
          inspectorActive
            ? 'flex max-xl:absolute max-xl:inset-y-0 max-xl:right-0 max-xl:z-20 max-xl:w-[min(340px,92vw)] max-xl:shadow-xl'
            : 'hidden xl:flex',
        )}
      >
        {selectedNode ? (
          (() => {
            const cat = getWorkflowActionCategory(selectedNode.data.actionType)
            const catMeta = WORKFLOW_CATEGORY_META[cat]
            const policy = readNodeRuntimePolicy(selectedNode.data.__meta)
            const simNode = simResult?.nodes?.[selectedNode.id]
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
                      onClick={() => {
                        setNodes(nds => nds.filter(n => n.id !== selectedNode.id))
                        setEdges(eds => eds.filter(e => e.source !== selectedNode.id && e.target !== selectedNode.id))
                        setSelectedNodeId(null)
                      }}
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
                    <Label>节点名称</Label>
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

                  {/* 结构化参数表单编辑器（含高级 JSON） */}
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

                  {/* 节点运行策略 */}
                  <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2.5">
                    <div className="flex items-center gap-1.5 text-xs font-semibold text-[var(--fg-primary)]">
                      <ShieldAlert className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                      节点运行策略
                    </div>
                    <div>
                      <Label>失败策略</Label>
                      <Select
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
                        <Label>重试次数</Label>
                        <Input
                          type="number"
                          min={0}
                          max={10}
                          value={policy.max_attempts}
                          onChange={e => updatePolicy({ max_attempts: Math.max(0, Number(e.target.value) || 0) })}
                          className="tabular-nums text-xs"
                        />
                      </div>
                      <div>
                        <Label>间隔(s)</Label>
                        <Input
                          type="number"
                          min={0}
                          value={policy.retry_interval}
                          onChange={e => updatePolicy({ retry_interval: Math.max(0, Number(e.target.value) || 0) })}
                          className="tabular-nums text-xs"
                        />
                      </div>
                      <div>
                        <Label>超时(s)</Label>
                        <Input
                          type="number"
                          min={0}
                          value={policy.timeout}
                          onChange={e => updatePolicy({ timeout: Math.max(0, Number(e.target.value) || 0) })}
                          placeholder="默认"
                          className="tabular-nums text-xs"
                        />
                      </div>
                    </div>
                  </div>

                  {/* 模拟推演单节点产出预览 */}
                  {simNode && (
                    <div className="pt-3 border-t border-[var(--mp-hairline)] space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="text-xs font-semibold text-[var(--fg-primary)]">模拟推演输出</span>
                        <Badge
                          tone={
                            simNode.state === 'success' ? 'ok' : simNode.state === 'failed' ? 'err' : 'warn'
                          }
                        >
                          {formatTransferStateLabel(simNode.state)}
                        </Badge>
                      </div>
                      <div className="mp-well p-2.5 text-[11.5px] text-[var(--fg-secondary)] leading-4.5">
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
                  onClick={() => {
                    setEdges(eds => eds.filter(e => e.id !== selectedEdge.id))
                    setSelectedEdgeId(null)
                  }}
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
                <Label>条件表达式（留空表示无条件流转）</Label>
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

              <div className="space-y-1.5">
                <div className="text-[11px] font-medium text-[var(--fg-muted)]">常用条件模板</div>
                <div className="flex flex-wrap gap-1.5">
                  {EDGE_CONDITION_PRESETS.map(preset => (
                    <button
                      key={preset.expr}
                      type="button"
                      onClick={() =>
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
                      }
                      className="px-2 py-1 rounded-md text-[11px] bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                    >
                      {preset.label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="mp-well p-3 text-[11px] text-[var(--fg-muted)] leading-5 space-y-1">
                <div>支持安全表达式运算，如 <code className="font-mono text-[var(--fg-secondary)]">==</code>、<code className="font-mono text-[var(--fg-secondary)]">&gt;</code>、<code className="font-mono text-[var(--fg-secondary)]">and</code>、<code className="font-mono text-[var(--fg-secondary)]">in</code>。</div>
                <div>可用上下文变量：<code className="font-mono text-[var(--fg-secondary)]">torrents</code>、<code className="font-mono text-[var(--fg-secondary)]">medias</code>、<code className="font-mono text-[var(--fg-secondary)]">downloads</code>、<code className="font-mono text-[var(--fg-secondary)]">last</code>。</div>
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
              <div className="pt-1 flex items-center justify-between text-[11.5px] border-t border-[var(--mp-hairline)]">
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
              <div className="flex items-center justify-between text-[11.5px] tabular-nums">
                <span className="text-[var(--fg-muted)]">画布规模</span>
                <span className="text-[var(--fg-primary)]">
                  {nodes.length} 节点 · {edges.length} 连线
                </span>
              </div>
              <div className="flex items-center justify-between text-[11.5px] tabular-nums">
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
              <ul className="space-y-1.5 text-[11.5px] text-[var(--fg-muted)] leading-4.5">
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>从左侧节点库单击添加，或直接拖拽到画布指定位置</span>
                </li>
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>拖动节点左右圆点建立连线，点击连线可配置分支条件</span>
                </li>
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>选中节点或连线后按 <kbd className="px-1 py-0.5 rounded bg-[var(--tile-bg)] font-mono text-[11px] text-[var(--fg-secondary)]">Delete</kbd> 快速删除</span>
                </li>
                <li className="flex items-start gap-2">
                  <span className="mt-1 h-1 w-1 rounded-full bg-[var(--fg-muted)] shrink-0" />
                  <span>点击「自动排版」一键整理拓扑流，完成后点击右上角「保存画布」</span>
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

  // React Flow 画布内部状态
  const [nodes, setNodes, onNodesChange] = useNodesState<Node<WorkflowNodeData>>([])
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge<WorkflowEdgeData>>([])
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(null)
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null)
  const [simScenario, setSimScenario] = useState<'live_dry_run' | 'normal' | 'empty_source' | 'empty_filter'>('normal')
  const [simResult, setSimResult] = useState<WorkflowSimulationResult | null>(null)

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
    setSelectedNodeId(null)
    setSelectedEdgeId(null)
    setSimResult(null)
  }, [editorWf, setNodes, setEdges])

  const currentCanvasSnapshot = useMemo(
    () => (editorWf ? serializeCanvasSnapshot(nodes, edges) : ''),
    [editorWf, nodes, edges],
  )
  const isCanvasDirty = Boolean(editorWf && canvasBaseline && currentCanvasSnapshot !== canvasBaseline)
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

  // API Mutations
  const saveCanvasMut = useMutation({
    mutationFn: async () => {
      if (!editorWf) return ''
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

  const saveMetaMut = useMutation({
    mutationFn: async (draft: Partial<WorkflowItem>) => {
      const res = draft.id
        ? await api.put(`workflow/${draft.id}`, draft)
        : await api.post('workflow/', {
            name: draft.name?.trim() || `新工作流 ${workflows.length + 1}`,
            description: draft.description || '',
            trigger_type: draft.trigger_type || 'manual',
            timer: draft.trigger_type === 'timer' ? draft.timer || '0 * * * *' : undefined,
            event_type: draft.trigger_type === 'event' ? draft.event_type || '' : undefined,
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
        toast.info(`${data.summary || 'Dry-Run 模拟推演完成'}（注意 ${warnDiags.length} 项结构提示：${warnDiags[0].message}）`)
      } else {
        toast.success(data.summary || 'Dry-Run 模拟推演完成')
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '模拟推演失败'),
  })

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
                <div
                  role="button"
                  tabIndex={0}
                  aria-label={`编排工作流：${wf.name}`}
                  onClick={() => openCanvasEditor(wf)}
                  onKeyDown={e => {
                    if (e.key !== 'Enter' && e.key !== ' ') return
                    if (
                      e.target !== e.currentTarget &&
                      e.target instanceof HTMLElement &&
                      e.target.closest('button, a, input, select, textarea, [role="button"], [role="checkbox"], [role="switch"]')
                    ) {
                      return
                    }
                    e.preventDefault()
                    openCanvasEditor(wf)
                  }}
                  className={cn(
                    'mp-card mp-hover-lift min-h-[188px] flex flex-col cursor-pointer overflow-hidden focus-visible:outline-2 focus-visible:outline-[var(--focus-ring,var(--accent-primary))] focus-visible:outline-offset-2',
                    isPaused && 'opacity-85',
                  )}
                >
                  {/* 顶部：图标盒 + 名称 + 触发方式胶囊 + 状态灯胶囊 + 更多菜单 */}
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
                      <div className="text-[14.5px] font-semibold text-[var(--fg-primary)] truncate leading-snug">
                        {wf.name}
                      </div>
                      <div className="mt-1 flex items-center gap-1.5 min-w-0">
                        <span className="px-1.5 py-[1px] rounded text-[11px] font-medium bg-[var(--tile-bg)] text-[var(--fg-secondary)] shrink-0">
                          {trig.label}
                        </span>
                        <span
                          className={cn(
                            'text-[11.5px] text-[var(--fg-muted)] truncate',
                            trig.icon === 'timer' && wf.timer && 'font-mono',
                          )}
                          title={trig.title || trig.detail}
                        >
                          {trig.detail}
                        </span>
                      </div>
                    </div>

                    <div className="flex items-center gap-1 shrink-0" onClick={e => e.stopPropagation()}>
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
                          <span className="px-1.5 py-0.5 rounded bg-[var(--status-warn-soft)] text-[var(--status-warn)] text-[10px] font-medium leading-none">
                            未连线
                          </span>
                        )}
                      </span>
                      <span className="tabular-nums">
                        {preview.total} 节点 · {preview.flowCount} 连线
                      </span>
                    </div>

                    {visibleSteps.length === 0 ? (
                      <div className="text-[11.5px] text-[var(--fg-muted)] py-0.5">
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
                    <div className="min-w-0 flex-1 text-[11.5px] truncate">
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

                    <div className="flex items-center gap-1 shrink-0" onClick={e => e.stopPropagation()}>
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
                </div>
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
              <DialogHeader className="px-4 py-2.5 flex flex-row items-center justify-between gap-3 shrink-0">
                <div className="flex items-center gap-3 min-w-0">
                  <DialogTitle className="truncate">{editorWf.name}</DialogTitle>
                  {isCanvasDirty && (
                    <Badge tone="warn" className="shrink-0">
                      未保存
                    </Badge>
                  )}
                  <div className="mp-tab-groove inline-flex items-center gap-0.5 shrink-0">
                    <button
                      type="button"
                      onClick={() => setEditorTab('canvas')}
                      className={cn(
                        'h-10 sm:h-6 px-2.5 rounded-[5px] text-xs font-medium cursor-pointer border',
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
                        'h-10 sm:h-6 px-2.5 rounded-[5px] text-xs font-medium cursor-pointer border',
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
                    disabled={busyWorkflowId === String(editorWf.id)}
                    onClick={() => {
                      if (busyWorkflowId === String(editorWf.id)) return
                      runActionMut.mutate({ id: editorWf.id, op: 'run' })
                    }}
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
                                <span className="text-[11px] text-[var(--fg-muted)] tabular-nums">#{idx + 1}</span>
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
                      <div className="rounded-lg bg-[var(--surface-recessed)] px-2.5 py-1.5 text-[11.5px] space-y-0.5">
                        <div className="text-[var(--fg-primary)] font-medium">{cronPreview.description}</div>
                        {cronPreview.nextRunText && (
                          <div className="text-[var(--fg-muted)] text-[11px] tabular-nums">
                            下次触发：{cronPreview.nextRunText}
                          </div>
                        )}
                      </div>
                    ) : (
                      <p role="alert" className="text-[11.5px] text-[var(--status-err)]">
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
                      <Label>监听事件名</Label>
                      <Select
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
                          onChange={e => setMetaDialogWf({ ...metaDialogWf, event_type: e.target.value })}
                          placeholder="输入自定义事件标识，如 plugin.custom_event"
                          className="font-mono text-xs"
                        />
                      </div>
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
              disabled={!metaDialogWf?.name?.trim() || (metaDialogWf?.trigger_type === 'timer' && Boolean(cronPreview && !cronPreview.valid))}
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
              <Textarea
                rows={12}
                readOnly
                value={exportJsonText}
                aria-label="导出的工作流 JSON"
                className="font-mono text-xs"
              />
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

      {/* 删除工作流确认弹窗 */}
      <Dialog open={Boolean(deleteTarget)} onOpenChange={open => (!open ? setDeleteTarget(null) : undefined)}>
        <DialogContent size="sm">
          <DialogHeader>
            <DialogTitle>确认删除工作流</DialogTitle>
            <DialogDescription>
              删除「{deleteTarget?.name}」后将同时移除画布与运行状态，且无法恢复。
            </DialogDescription>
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
              删除工作流
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {canvasGuardDialog}
    </div>
  )
}
