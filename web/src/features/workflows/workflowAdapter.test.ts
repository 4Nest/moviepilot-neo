import { describe, expect, it } from 'vitest'
import { MarkerType } from '@xyflow/react'
import {
  WORKFLOW_HANDLE_IN,
  WORKFLOW_HANDLE_OUT,
  autoLayoutWorkflowNodes,
  backendToReactFlow,
  orderWorkflowActionsForPreview,
  reactFlowToBackend,
  summarizeNodeParams,
  type BackendAction,
  type BackendFlow,
} from './workflowAdapter'

describe('workflowAdapter 存量连线修复、无损往返与自动排版', () => {
  it('归一化存量 @vue-flow 异构 sourceHandle/targetHandle 并在保存时 100% 无损还原', () => {
    const actions: BackendAction[] = [
      { id: 'n1', type: 'FetchRssAction', name: '抓RSS', position: { x: 0, y: 0 }, data: { url: 'https://pt.example.com/rss.xml?passkey=secret123', only_new: true }, concurrency_key: 'rss' },
      { id: 'n2', type: 'FilterTorrentsAction', name: '过滤', position: { x: 10, y: 10 }, data: { rule_groups: ['4K洗版'] } },
      { id: 'n3', type: 'AddDownloadAction', name: '下载', position: { x: 20, y: 20 }, data: { downloader: 'qB5', only_lack: true } },
    ]
    const flows: BackendFlow[] = [
      { id: 'f1', source: 'n1', target: 'n2', sourceHandle: 'output', targetHandle: 'input', custom_edge_key: 'keep-me' },
      { id: 'f2', source: 'n2', target: 'n3', sourceHandle: 'right', targetHandle: 'left', condition: 'torrents.count > 0' },
    ]

    const { nodes, edges } = backendToReactFlow(actions, flows)
    expect(nodes).toHaveLength(3)
    expect(edges).toHaveLength(2)

    // 画布渲染全部映射至标准 Handle ID，带 smoothstep 曲线和闭合箭头
    for (const edge of edges) {
      expect(edge.sourceHandle).toBe(WORKFLOW_HANDLE_OUT)
      expect(edge.targetHandle).toBe(WORKFLOW_HANDLE_IN)
      expect(edge.type).toBe('smoothstep')
      expect((edge.markerEnd as { type?: MarkerType })?.type).toBe(MarkerType.ArrowClosed)
      expect(edge.style?.stroke).toBeTruthy()
    }

    // 写回后端时 100% 还原存量 sourceHandle/targetHandle 及未知扩展键，且绝不泄漏内部 __orig* 字段
    const back = reactFlowToBackend(nodes, edges)
    expect(back.actions[0].concurrency_key).toBe('rss')
    expect(back.flows[0].sourceHandle).toBe('output')
    expect(back.flows[0].targetHandle).toBe('input')
    expect(back.flows[0].custom_edge_key).toBe('keep-me')
    expect(back.flows[1].sourceHandle).toBe('right')
    expect(back.flows[1].targetHandle).toBe('left')
    expect(back.flows[1].condition).toBe('torrents.count > 0')
    expect('__origSourceHandle' in back.flows[0]).toBe(false)
    expect('__origTargetHandle' in back.flows[0]).toBe(false)
  })

  it('autoLayoutWorkflowNodes 按 Kahn 拓扑分层排布分支合流图并将备注节点独立排在下方', () => {
    const actions: BackendAction[] = [
      { id: 'a', type: 'FetchRssAction', name: '源', position: { x: 900, y: 900 } },
      { id: 'b1', type: 'FilterTorrentsAction', name: '分支1', position: { x: 0, y: 0 } },
      { id: 'b2', type: 'FilterMediasAction', name: '分支2', position: { x: 0, y: 0 } },
      { id: 'c', type: 'AddDownloadAction', name: '合流', position: { x: 0, y: 0 } },
      { id: 'note1', type: 'NoteAction', name: '流程说明', position: { x: 50, y: 50 }, data: { text: '说明文本' } },
    ]
    const flows: BackendFlow[] = [
      { id: 'e1', source: 'a', target: 'b1' },
      { id: 'e2', source: 'a', target: 'b2' },
      { id: 'e3', source: 'b1', target: 'c' },
      { id: 'e4', source: 'b2', target: 'c' },
    ]

    const { nodes, edges } = backendToReactFlow(actions, flows)
    const laidOut = autoLayoutWorkflowNodes(nodes, edges)
    const byId = new Map(laidOut.map(n => [n.id, n.position]))

    // 严格从左到右分层：a < b1 == b2 < c
    expect(byId.get('a')!.x).toBeLessThan(byId.get('b1')!.x)
    expect(byId.get('b1')!.x).toBe(byId.get('b2')!.x)
    expect(byId.get('b1')!.y).not.toBe(byId.get('b2')!.y)
    expect(byId.get('b1')!.x).toBeLessThan(byId.get('c')!.x)
    // 独立备注节点排在主流程下方
    expect(byId.get('note1')!.y).toBeGreaterThan(Math.max(byId.get('b1')!.y, byId.get('b2')!.y))
  })

  it('summarizeNodeParams 提取脱敏摘要且 orderWorkflowActionsForPreview 按拓扑序排列', () => {
    const rssSum = summarizeNodeParams('FetchRssAction', {
      url: 'https://feeds.example.org/torrent.xml?passkey=TOPSECRET',
      only_new: true,
    })
    expect(rssSum.chips.some(c => c.label.includes('feeds.example.org'))).toBe(true)
    expect(rssSum.chips.every(c => !c.label.includes('TOPSECRET'))).toBe(true)

    const ordered = orderWorkflowActionsForPreview(
      [
        { id: 'step3', type: 'SendMessageAction', name: '通知' },
        { id: 'step1', type: 'FetchRssAction', name: '抓源' },
        { id: 'step2', type: 'FilterTorrentsAction', name: '过滤' },
      ],
      [
        { source: 'step1', target: 'step2' },
        { source: 'step2', target: 'step3' },
      ],
    )
    expect(ordered.map(a => a.id)).toEqual(['step1', 'step2', 'step3'])
  })
})
