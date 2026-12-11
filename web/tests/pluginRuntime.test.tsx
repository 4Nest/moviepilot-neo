import React from 'react'
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { initHostPluginSDK } from '@/plugin-runtime/hostBridge'
import { DeclarativeRenderer, type DeclarativeSchema } from '@/plugin-runtime/DeclarativeRenderer'
import { resolvePluginEsmUrl } from '@/plugin-runtime/resolvePluginUrl'

describe('Host Singleton Bridge & Declarative JSON UI', () => {
  it('暴露全局单例 window.__MP_PLUGIN_SDK__ 且共享同一 React 实例', () => {
    const sdk = initHostPluginSDK()
    expect(window.__MP_PLUGIN_SDK__).toBe(sdk)
    expect(sdk.React).toBe(React)
    expect(sdk.ui.Button).toBeDefined()
    expect(sdk.ui.Surface).toBeDefined()
    expect(sdk.api.get).toBeTypeOf('function')
  })

  it('按 pkg/pluginsdk.UISchema 规范正确渲染 KPI、Tab 与 Dry-Run 表格', () => {
    const schema: DeclarativeSchema = {
      schema_version: '1.0',
      plugin_id: 'SeedCleaner',
      title: '保种删种管家',
      kpis: [
        { id: 'k1', label: '在保种子数', value: '128', tone: 'success' },
        { id: 'k2', label: '磁盘剩余', value: '842', unit: 'GB', tone: 'info' },
      ],
      tabs: [
        {
          id: 't1',
          label: '模拟预演',
          sections: [
            {
              id: 's1',
              kind: 'dry_run_table',
              title: '候选清理清单',
              columns: [
                { key: 'name', label: '种子名称' },
                { key: 'size', label: '体积', type: 'bytes', mono: true },
              ],
              rows: [{ name: 'Demo.2160p.REMUX', size: 1073741824 }],
            },
          ],
        },
      ],
    }

    render(<DeclarativeRenderer pluginId="SeedCleaner" schema={schema} />)
    expect(screen.getByText('在保种子数')).toBeInTheDocument()
    expect(screen.getByText('128')).toBeInTheDocument()
    expect(screen.getByText('候选清理清单')).toBeInTheDocument()
    expect(screen.getByText('Demo.2160p.REMUX')).toBeInTheDocument()
    expect(screen.getByText('1.0 GB')).toBeInTheDocument()
  })

  it('resolvePluginEsmUrl 自动归一化 manifest/UISchema 相对路径 ui/dist/index.mjs', () => {
    expect(resolvePluginEsmUrl('SeedCleaner', 'ui/dist/index.mjs')).toBe(
      '/api/v1/plugin/assets/SeedCleaner/ui/dist/index.mjs',
    )
    expect(resolvePluginEsmUrl('EmbyUserManager', './ui/dist/index.mjs')).toBe(
      '/api/v1/plugin/assets/EmbyUserManager/ui/dist/index.mjs',
    )
    expect(resolvePluginEsmUrl('SeedCleaner', '/api/v1/plugin/assets/SeedCleaner/ui/dist/index.mjs')).toBe(
      '/api/v1/plugin/assets/SeedCleaner/ui/dist/index.mjs',
    )
  })
})
