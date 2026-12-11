import { describe, expect, it } from 'vitest'
import {
  WORKFLOW_ACTION_CATALOG,
  backendToReactFlow,
  reactFlowToBackend,
  type BackendAction,
  type BackendFlow,
} from '@/features/workflows/workflowAdapter'

describe('workflowAdapter 无损双向映射', () => {
  it('覆盖全部 15 个内置工作流 Action 节点', () => {
    expect(WORKFLOW_ACTION_CATALOG).toHaveLength(15)
    const types = new Set(WORKFLOW_ACTION_CATALOG.map(i => i.type))
    expect(types.has('FilterTorrentsAction')).toBe(true)
    expect(types.has('InvokePluginAction')).toBe(true)
    expect(types.has('NoteAction')).toBe(true)
  })

  it('往返转换 100% 保留顶层字段、策略键与未知透传字段', () => {
    const originalActions: BackendAction[] = [
      {
        id: 'n1',
        type: 'FetchRssAction',
        name: '抓番剧 RSS',
        description: '每 15 分钟拉取 Mikan',
        position: { x: 120, y: 240 },
        join_policy: 'all',
        fail_policy: 'continue',
        branch_policy: 'first_match',
        concurrency_key: 'rss-mikan',
        timeout: 45,
        retry: { max_attempts: 3, backoff: 2 },
        data: { url: 'https://mikanani.me/RSS/Bangumi', only_new: true },
        legacy_vue_flow_meta: { selected: false, dimensions: { width: 220, height: 96 } },
        x_future_engine_flag: 'preserve-me',
      },
      {
        id: 'n2',
        type: 'FilterTorrentsAction',
        name: 'L1-L3 过滤',
        position: { x: 460, y: 240 },
        join_policy: 'any',
        fail_policy: 'stop',
        data: { rule_groups: ['动漫高优字幕组'] },
      },
    ]

    const originalFlows: BackendFlow[] = [
      {
        id: 'e-n1-n2',
        source: 'n1',
        target: 'n2',
        sourceHandle: 'out-ok',
        targetHandle: 'in-torrents',
        condition: 'torrents.count > 0',
        animated: true,
        custom_edge_ext: { priority: 9 },
      },
    ]

    const { nodes, edges } = backendToReactFlow(originalActions, originalFlows)
    expect(nodes).toHaveLength(2)
    expect(edges).toHaveLength(1)
    expect(nodes[0].data.__meta.join_policy).toBe('all')
    expect(nodes[0].data.__meta.x_future_engine_flag).toBe('preserve-me')
    expect(edges[0].data?.condition).toBe('torrents.count > 0')

    // 模拟用户在 React Flow 中拖拽节点并修改节点名称
    nodes[0].position = { x: 200, y: 310 }
    nodes[0].data.label = '抓番剧 RSS（更新）'

    const { actions, flows } = reactFlowToBackend(nodes, edges)
    expect(actions[0]).toMatchObject({
      id: 'n1',
      type: 'FetchRssAction',
      name: '抓番剧 RSS（更新）',
      position: { x: 200, y: 310 },
      join_policy: 'all',
      fail_policy: 'continue',
      branch_policy: 'first_match',
      concurrency_key: 'rss-mikan',
      timeout: 45,
      retry: { max_attempts: 3, backoff: 2 },
      legacy_vue_flow_meta: { selected: false, dimensions: { width: 220, height: 96 } },
      x_future_engine_flag: 'preserve-me',
      data: { url: 'https://mikanani.me/RSS/Bangumi', only_new: true },
    })

    expect(flows[0]).toMatchObject({
      id: 'e-n1-n2',
      source: 'n1',
      target: 'n2',
      sourceHandle: 'out-ok',
      targetHandle: 'in-torrents',
      condition: 'torrents.count > 0',
      animated: true,
      custom_edge_ext: { priority: 9 },
    })
  })
})
