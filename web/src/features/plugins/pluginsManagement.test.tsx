import React from 'react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { api } from '@/lib/api/client'
import {
  compareSemver,
  deletePluginRegistry,
  findPluginWorkflowReferences,
  installPlugin,
  type InstalledPlugin,
} from '@/api/plugins'
import { PluginPermissionDialog } from '@/features/plugins/PluginPermissionDialog'
import PluginDetailPage from '@/features/plugins/PluginDetailPage'
import { PluginUninstallDialog } from '@/features/plugins/PluginUninstallDialog'
import PluginsPage from '@/features/plugins/PluginsPage'
import { DeclarativeRenderer, type DeclarativeSchema } from '@/plugin-runtime/DeclarativeRenderer'
import { EsmPluginMount } from '@/plugin-runtime/EsmPluginMount'
import { useUIStore } from '@/stores/uiStore'

function renderWithProviders(ui: React.ReactElement) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('阶段 C4: 权限审批弹窗、插件源抽屉与插件运维菜单', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  afterEach(() => {
    cleanup()
  })

  describe('PluginPermissionDialog 高危标注、升级 diff 与 community 逐项勾选门禁', () => {
    it('community 插件强制红色警告、标注高危权限与升级新增 diff，全部逐项勾选确认前禁止提交安装', async () => {
      const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string) => {
        if (path === 'plugin/install/inspect') {
          return {
            plugin_id: 'SubtitleManualUpload',
            name: '海拉鲁字幕大师',
            author: 'HyruleAuthor',
            version: '1.2.24',
            installed_version: '1.2.20',
            is_upgrade: true,
            trust_level: 'community',
            compatible: true,
            platform: 'darwin/arm64',
            platform_supported: true,
            fetched_via_proxy: true,
            permissions: ['storage:write', 'ui:esm', 'plugin:call:SeedCleaner', 'media:recognize'],
            permission_risks: [
              {
                permission: 'storage:write',
                label: '写入媒体库附属文件',
                description: '高危：向媒体库写入字幕文件',
                risk_level: 'high',
                high_risk: true,
              },
              {
                permission: 'ui:esm',
                label: '加载自定义前端界面',
                description: '高危：加载插件自定义 UI',
                risk_level: 'high',
                high_risk: true,
              },
              {
                permission: 'plugin:call:SeedCleaner',
                label: '跨插件 RPC 调用',
                description: '高危：调用 SeedCleaner 导出动作',
                risk_level: 'high',
                high_risk: true,
              },
              {
                permission: 'media:recognize',
                label: '调用媒体名称识别',
                description: '调用宿主识别引擎',
                risk_level: 'low',
                high_risk: false,
              },
            ],
            added_permissions: ['storage:write', 'plugin:call:SeedCleaner'],
            missing_binaries: ['7z'],
          }
        }
        if (path === 'plugin/install') {
          return { success: true }
        }
        return {}
      })

      const onCompleted = vi.fn()
      renderWithProviders(
        <PluginPermissionDialog
          open
          onOpenChange={() => {}}
          inspectRequest={{ plugin_id: 'SubtitleManualUpload', registry_id: 'community-src', version: '1.2.24' }}
          onCompleted={onCompleted}
        />,
      )

      // 展示红色社区警告、代理获取提示、缺失命令提醒与高危标注
      expect(await screen.findByText(/高风险提示：社区来源 \/ 本地导入插件未经官方签名验证/)).toBeInTheDocument()
      expect(screen.getByText(/本次升级新增 2 项权限/)).toBeInTheDocument()
      expect(screen.getByText(/经加速代理回退获取/)).toBeInTheDocument()
      expect(screen.getByText('7z')).toBeInTheDocument()

      const storageWriteRow = document.querySelector('[data-permission-item="storage:write"]')
      expect(storageWriteRow?.getAttribute('data-high-risk')).toBe('true')
      expect(storageWriteRow?.getAttribute('data-added')).toBe('true')

      const submitBtn = screen.getByRole('button', { name: '同意并升级' })
      expect(submitBtn).toBeDisabled()

      // 逐项勾选 4 项权限（缺风险总确认时仍禁用）
      fireEvent.click(screen.getByRole('checkbox', { name: '确认权限 storage:write' }))
      fireEvent.click(screen.getByRole('checkbox', { name: '确认权限 ui:esm' }))
      fireEvent.click(screen.getByRole('checkbox', { name: '确认权限 plugin:call:SeedCleaner' }))
      fireEvent.click(screen.getByRole('checkbox', { name: '确认权限 media:recognize' }))
      expect(submitBtn).toBeDisabled()

      // 勾选社区风险总确认后允许提交
      fireEvent.click(screen.getByRole('checkbox', { name: /我已知晓社区插件风险/ }))
      expect(submitBtn).not.toBeDisabled()

      fireEvent.click(submitBtn)

      await waitFor(() => {
        expect(postSpy).toHaveBeenCalledWith(
          'plugin/install',
          expect.objectContaining({
            plugin_id: 'SubtitleManualUpload',
            version: '1.2.24',
            confirmed_permissions: expect.arrayContaining([
              'storage:write',
              'ui:esm',
              'plugin:call:SeedCleaner',
              'media:recognize',
            ]),
          }),
        )
      })
      expect(onCompleted).toHaveBeenCalledTimes(1)
    })

    it('official/verified 插件含高危权限 downloader:write 时须勾选高危项后方可提交', async () => {
      vi.spyOn(api, 'post').mockImplementation(async (path: string) => {
        if (path === 'plugin/install/inspect') {
          return {
            plugin_id: 'SeedCleaner',
            name: '保种删种管家',
            version: '2.1.0',
            is_upgrade: false,
            trust_level: 'official',
            compatible: true,
            permissions: [
              { permission: 'downloader:write', name: '操作下载器任务', description: '删种', risk: 'high' },
              { permission: 'downloader:read', name: '读取下载器任务', description: '查种', risk: 'low' },
            ],
          }
        }
        return { success: true }
      })

      renderWithProviders(
        <PluginPermissionDialog
          open
          onOpenChange={() => {}}
          inspectRequest={{ plugin_id: 'SeedCleaner', registry_id: 'official', version: '2.1.0' }}
        />,
      )

      const highRiskCheckbox = await screen.findByRole('checkbox', { name: '确认权限 downloader:write' })
      const submitBtn = screen.getByRole('button', { name: '同意并安装' })
      expect(submitBtn).toBeDisabled()

      fireEvent.click(highRiskCheckbox)
      expect(submitBtn).not.toBeDisabled()
    })
  })

  describe('PluginsPage 顶栏抽屉、待授权、依赖缺失、回滚与卸载提醒', () => {
    it('展示待授权与依赖缺失提示，打开插件源抽屉并支持卸载前工作流引用提醒与可选清数据', async () => {
      vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
        if (path === 'plugin/installed') {
          return [
            {
              id: 'SubtitleManualUpload',
              name: '海拉鲁字幕大师',
              version: '1.2.24',
              author: 'HyruleAuthor',
              description: '字幕上传与双语调轴工具',
              enabled: true,
              state: 'running',
              trust_level: 'community',
              grant_status: 'pending_grant',
              permissions: ['storage:write', 'media:recognize'],
              granted_permissions: ['media:recognize'],
              pending_permissions: ['storage:write'],
              missing_binaries: ['7z'],
              can_rollback: true,
              backup_versions: ['1.2.20'],
            },
          ]
        }
        if (path === 'plugin/registries') {
          return {
            registries: [
              {
                id: 'official',
                name: 'MoviePilot 官方源',
                url: 'https://raw.githubusercontent.com/4Nest/mp-plugins/main/registry.json',
                enabled: true,
                builtin: true,
                trust_level: 'official',
              },
            ],
            download_proxy: 'https://gh-proxy.com/',
          }
        }
        if (path === 'plugin/registries/catalog') {
          return {
            platform: 'darwin/arm64',
            core_version: 'v2.0.0-go',
            registries: [
              {
                registry_id: 'community-1',
                registry_name: '社区源',
                url: 'https://example.com/registry.json',
                trust_level: 'community',
                fetched_via_proxy: true,
                verified: false,
                plugin_count: 1,
              },
            ],
            plugins: [
              {
                id: 'SubtitleManualUpload',
                name: '海拉鲁字幕大师',
                version: '1.3.0',
                author: 'HyruleAuthor',
                registry_id: 'community-1',
                registry_name: '社区源',
                trust_level: 'community',
                fetched_via_proxy: true,
                compatible: true,
                platform_supported: true,
                installed: true,
                installed_version: '1.2.24',
                upgradable: true,
                permissions: ['storage:write'],
              },
            ],
          }
        }
        if (path === 'workflow/') {
          return [
            {
              id: 101,
              name: '自动字幕后处理工作流',
              actions: [
                {
                  id: 'node-1',
                  name: '匹配并上传字幕',
                  type: 'plugin.SubtitleManualUpload.upload_sub',
                },
              ],
            },
          ]
        }
        return []
      })

      const deleteSpy = vi.spyOn(api, 'delete').mockResolvedValue({ success: true })

      renderWithProviders(<PluginsPage />)

      // 卡片展示插件名、社区徽章、待授权与依赖缺失
      expect(await screen.findByText('海拉鲁字幕大师')).toBeInTheDocument()
      expect(screen.getByText('社区来源')).toBeInTheDocument()
      expect(screen.getByText(/待授权：1 项权限未确认/)).toBeInTheDocument()
      expect(screen.getByText(/依赖缺失：/)).toBeInTheDocument()
      expect(screen.getByText('7z')).toBeInTheDocument()

      // 点击顶栏「插件源与安装」打开抽屉并渲染目录和可升级标记
      fireEvent.click(screen.getByRole('button', { name: /插件源与安装/ }))
      expect(await screen.findByText(/可升级 v1\.2\.24 → v1\.3\.0/)).toBeInTheDocument()
      expect(screen.getByText('经代理获取')).toBeInTheDocument()

      // 关闭抽屉
      fireEvent.click(screen.getByRole('button', { name: '关闭' }))

      // 验证卸载确认弹窗展示工作流引用提醒并携带 purge_data=true
      // 通过直接测试 PluginUninstallDialog 交互避免 Radix DropdownMenu jsdom pointer-events 限制
      const { PluginUninstallDialog } = await import('@/features/plugins/PluginUninstallDialog')
      renderWithProviders(
        <PluginUninstallDialog
          open
          onOpenChange={() => {}}
          plugin={{
            id: 'SubtitleManualUpload',
            name: '海拉鲁字幕大师',
            description: '',
            version: '1.2.24',
            author: 'HyruleAuthor',
            enabled: true,
            running: true,
            health: 'healthy',
            state_raw: 'running',
            render_mode: 'esm',
            trust_level: 'community',
            grant_status: 'granted',
            permissions: [],
            granted_permissions: [],
            pending_permissions: [],
            missing_binaries: [],
            can_rollback: false,
            backup_versions: [],
            hooks: [],
          }}
        />,
      )

      expect(await screen.findByText(/检测到 1 个工作流节点正在引用此插件/)).toBeInTheDocument()
      expect(screen.getByText('自动字幕后处理工作流')).toBeInTheDocument()
      expect(screen.getByText('plugin.SubtitleManualUpload.upload_sub')).toBeInTheDocument()

      fireEvent.click(screen.getByRole('checkbox', { name: '同时清除插件数据' }))
      fireEvent.click(screen.getByRole('button', { name: '卸载并清除数据' }))

      await waitFor(() => {
        expect(deleteSpy).toHaveBeenCalledWith('plugin/SubtitleManualUpload', {
          params: { purge_data: 'true' },
        })
      })
    })

    it('PluginRegistryDrawer 支持自定义源增删、GitHub 加速前缀保存与本地归档包上传预检', async () => {
      vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
        if (path === 'plugin/registries') {
          return {
            registries: [
              {
                id: 'official',
                name: '官方源',
                url: 'https://raw.githubusercontent.com/4Nest/mp-plugins/main/registry.json',
                enabled: true,
                builtin: true,
                trust_level: 'official',
              },
              {
                id: 'custom-gh',
                name: '社区插件库',
                url: 'https://raw.githubusercontent.com/alice/mp-sub-plugins/main/registry.json',
                enabled: true,
                builtin: false,
                trust_level: 'community',
              },
            ],
            download_proxy: 'https://gh-proxy.com/',
          }
        }
        if (path === 'plugin/registries/catalog') {
          return { items: [], fetched_via_proxy: false }
        }
        return []
      })

      const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string) => {
        if (path === 'plugin/install/upload') {
          return {
            plugin_id: 'LocalSubMaster',
            name: '本地字幕包',
            version: '0.9.0',
            trust_level: 'official', // 即使后端未强制，前端本地导入也应固定为 community
            compatible: true,
            permissions: [{ permission: 'storage:write', name: '写入媒体库文件', description: '写字幕', risk: 'high' }],
          }
        }
        return { success: true }
      })
      const deleteSpy = vi.spyOn(api, 'delete').mockResolvedValue({ success: true })

      const { PluginRegistryDrawer } = await import('@/features/plugins/PluginRegistryDrawer')
      renderWithProviders(
        <PluginRegistryDrawer open onOpenChange={() => {}} installedPlugins={[]} />,
      )

      // 切到「插件源与代理」Tab
      fireEvent.click(await screen.findByRole('radio', { name: /插件源与代理/ }))
      const proxyInput = await screen.findByLabelText(/GitHub 加速前缀/)
      fireEvent.change(proxyInput, { target: { value: 'https://mirror.ghproxy.com/' } })
      fireEvent.click(screen.getByRole('button', { name: '保存' }))

      await waitFor(() => {
        expect(postSpy).toHaveBeenCalledWith('plugin/registries', {
          download_proxy: 'https://mirror.ghproxy.com/',
        })
      })

      // 添加自定义源
      fireEvent.change(screen.getByLabelText(/源索引地址/), {
        target: { value: 'https://raw.githubusercontent.com/bob/plugins/main/registry.json' },
      })
      fireEvent.click(screen.getByRole('button', { name: /添加插件源/ }))

      await waitFor(() => {
        expect(postSpy).toHaveBeenCalledWith(
          'plugin/registries',
          expect.objectContaining({
            url: 'https://raw.githubusercontent.com/bob/plugins/main/registry.json',
            enabled: true,
          }),
        )
      })

      // 移除自定义源需经 ConfirmDialog 二次确认（内置官方源没有删除按钮）
      fireEvent.click(screen.getByTitle('移除该插件源'))
      expect(deleteSpy).not.toHaveBeenCalled()
      expect(await screen.findByText('移除自定义插件源？')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: '确认移除' }))
      await waitFor(() => {
        expect(deleteSpy).toHaveBeenCalledWith('plugin/registries', {
          params: { id: 'custom-gh', url: 'custom-gh' },
        })
      })

      // 切到「本地导入」Tab 并上传 .tar.gz 触发 community 权限审批弹窗
      fireEvent.click(screen.getByRole('radio', { name: /本地导入/ }))
      expect(screen.getByText(/「社区来源」（未经过官方签名认证）/)).toBeInTheDocument()
      const fileInput = screen.getByLabelText('选择本地插件归档包') as HTMLInputElement
      const archiveFile = new File(['fake-tgz-bytes'], 'hyrule-starter.tar.gz', { type: 'application/gzip' })
      fireEvent.change(fileInput, { target: { files: [archiveFile] } })
      fireEvent.click(screen.getByRole('button', { name: '预检并审批权限' }))

      expect(await screen.findByText(/高风险提示：社区来源 \/ 本地导入插件未经官方签名验证/)).toBeInTheDocument()
      expect(screen.getByRole('button', { name: '同意并安装' })).toBeDisabled()
    })

    it('PluginsPage 查询失败时渲染 QueryErrorState 而非误导性空态', async () => {
      vi.spyOn(api, 'get').mockRejectedValueOnce(new Error('插件宿主暂不可用'))

      renderWithProviders(<PluginsPage />)

      expect(await screen.findByText('加载插件列表失败')).toBeInTheDocument()
      expect(screen.getByText('插件宿主暂不可用')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /重新加载/ })).toBeInTheDocument()
    })

    it('PluginsPage 使用 HeaderTab 规范且仅 1 个插件时也稳定显示搜索框', async () => {
      vi.spyOn(api, 'get').mockResolvedValueOnce([
        {
          id: 'SeedCleaner',
          name: '保种删种管家',
          version: '2.0.0',
          author: 'Official',
          enabled: true,
          state: 'running',
          trust_level: 'official',
          grant_status: 'granted',
          permissions: [],
          granted_permissions: [],
          pending_permissions: [],
          missing_binaries: [],
        },
      ])

      renderWithProviders(<PluginsPage />)

      expect(await screen.findByText('保种删种管家')).toBeInTheDocument()
      expect(screen.getByRole('tablist')).toBeInTheDocument()
      expect(screen.getByRole('tab', { name: /全部/ })).toBeInTheDocument()
      expect(screen.getByLabelText('搜索插件')).toBeInTheDocument()
    })
  })

  describe('P0/P1/P2 全量加固回归验证', () => {
    const basePlugin: InstalledPlugin = {
      id: 'DemoPlugin',
      name: '示例插件',
      description: '测试插件',
      version: '1.5.0',
      author: 'Tester',
      enabled: true,
      running: true,
      health: 'healthy',
      state_raw: 'running',
      render_mode: 'json_schema',
      trust_level: 'official',
      grant_status: 'granted',
      permissions: ['config:read', 'downloader:write'],
      granted_permissions: ['config:read', 'downloader:write'],
      pending_permissions: [],
      missing_binaries: [],
      can_rollback: false,
      backup_versions: [],
      hooks: [],
    }

    it('DeclarativeRenderer 禁用 type="password"、支持明文+mp-privacy+复制、htmlFor 绑定、required 校验与脏态护栏', async () => {
      const schema: DeclarativeSchema = {
        plugin_id: 'SecretPlugin',
        tabs: [
          {
            id: 'cfg',
            label: '配置',
            sections: [
              {
                id: 'form-1',
                title: '基础凭据',
                kind: 'form',
                data_action: 'config/get',
                submit_action: 'config/save',
                fields: [
                  { key: 'api_token', label: '接口密钥', type: 'password', required: true },
                  { key: 'endpoint', label: '服务地址', type: 'text', required: true },
                ],
              },
            ],
          },
        ],
      }

      vi.spyOn(api, 'get').mockResolvedValueOnce({
        data: { api_token: 'sk-live-secret-999', endpoint: 'https://example.com' },
      })
      const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true, message: '已保存' })

      const { container } = renderWithProviders(
        <DeclarativeRenderer pluginId="SecretPlugin" schema={schema} />,
      )

      const tokenInput = (await screen.findByLabelText(/^接口密钥/, { selector: 'input' })) as HTMLInputElement
      expect(tokenInput.type).toBe('text')
      expect(tokenInput.getAttribute('autocomplete')).toBe('off')
      expect(tokenInput.className).toContain('mp-privacy')
      expect(container.querySelector('input[type="password"]')).toBeNull()
      expect(screen.getByRole('button', { name: '复制 接口密钥' })).toBeInTheDocument()

      // 清空必填项后提交应被前端校验阻断并显示内联错误
      fireEvent.change(tokenInput, { target: { value: '' } })
      expect(screen.getAllByText(/有 1 项未保存更改/).length).toBeGreaterThan(0)
      fireEvent.click(screen.getAllByRole('button', { name: '保存配置' })[0])

      expect(await screen.findByRole('alert')).toHaveTextContent('请填写「接口密钥」')
      expect(postSpy).not.toHaveBeenCalled()

      // 补齐新值后提交成功并清脏
      fireEvent.change(tokenInput, { target: { value: 'sk-new-token' } })
      fireEvent.click(screen.getAllByRole('button', { name: '保存配置' })[0])
      await waitFor(() => {
        expect(postSpy).toHaveBeenCalledWith(
          'plugin/SecretPlugin/action/config/save',
          expect.objectContaining({ api_token: 'sk-new-token', endpoint: 'https://example.com' }),
        )
      })
      await waitFor(() => {
        expect(screen.getByText('当前配置已同步')).toBeInTheDocument()
      })
    })

    it('DeclarativeRenderer 在 data_action 拉取失败时渲染 QueryErrorState 阻断空表单提交并支持重试', async () => {
      const schema: DeclarativeSchema = {
        plugin_id: 'BrokenPlugin',
        tabs: [
          {
            id: 'cfg',
            label: '配置',
            sections: [
              {
                id: 'form-1',
                title: '生产配置',
                kind: 'form',
                data_action: 'config/get',
                submit_action: 'config/save',
                fields: [{ key: 'host', label: '主机地址', type: 'text' }],
              },
            ],
          },
        ],
      }

      const getSpy = vi
        .spyOn(api, 'get')
        .mockRejectedValueOnce(new Error('插件进程未响应'))
        .mockResolvedValueOnce({ data: { host: '10.0.0.1' } })

      renderWithProviders(<DeclarativeRenderer pluginId="BrokenPlugin" schema={schema} />)

      expect(await screen.findByText('加载「生产配置」配置失败')).toBeInTheDocument()
      expect(screen.getByText('插件进程未响应')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: '保存配置' })).toBeNull()

      fireEvent.click(screen.getByRole('button', { name: /重新加载/ }))
      const hostInput = (await screen.findByLabelText(/主机地址/)) as HTMLInputElement
      expect(hostInput.value).toBe('10.0.0.1')
      expect(getSpy).toHaveBeenCalledTimes(2)
    })

    it('findPluginWorkflowReferences 识别 InvokePluginAction 且 API 写操作对 success=false 抛错', async () => {
      vi.spyOn(api, 'get').mockResolvedValueOnce([
        {
          id: 42,
          name: '标准工作流引用',
          actions: [
            {
              id: 'n-1',
              name: '调用示例插件',
              type: 'InvokePluginAction',
              data: { plugin_id: 'DemoPlugin', action_id: 'sync_now' },
            },
          ],
        },
      ])

      const refs = await findPluginWorkflowReferences(basePlugin)
      expect(refs).toHaveLength(1)
      expect(refs[0]).toMatchObject({
        workflow_id: 42,
        workflow_name: '标准工作流引用',
        action_type: 'InvokePluginAction (sync_now)',
      })

      vi.spyOn(api, 'post').mockResolvedValueOnce({ success: false, message: '签名校验未通过' })
      await expect(
        installPlugin({ plugin_id: 'DemoPlugin', confirmed_permissions: [] }),
      ).rejects.toThrow('签名校验未通过')

      vi.spyOn(api, 'delete').mockResolvedValueOnce({ success: false, message: '内置源禁止删除' })
      await expect(deletePluginRegistry('official')).rejects.toThrow('内置源禁止删除')
    })

    it('PluginUninstallDialog 加载期禁用卸载按钮，查询报错时展示告警提示', async () => {
      let rejectRefs!: (err: Error) => void
      vi.spyOn(api, 'get').mockImplementationOnce(
        () =>
          new Promise((_, reject) => {
            rejectRefs = reject
          }),
      )

      renderWithProviders(
        <PluginUninstallDialog open onOpenChange={() => {}} plugin={basePlugin} />,
      )

      const confirmBtn = screen.getByRole('button', { name: '确认卸载' })
      expect(confirmBtn).toBeDisabled()

      rejectRefs(new Error('工作流服务暂时不可用'))

      expect(await screen.findByText('无法校验工作流引用，请谨慎操作')).toBeInTheDocument()
      expect(screen.getByText(/工作流服务暂时不可用/)).toBeInTheDocument()
      expect(confirmBtn).not.toBeDisabled()
    })

    it('PluginPermissionDialog 区分「已授权限审计」只读模式与待授权回显模式', async () => {
      // 1) 已全部授权 → 只读「已授权限审计」视图
      const { unmount } = renderWithProviders(
        <PluginPermissionDialog open onOpenChange={() => {}} grantPlugin={basePlugin} />,
      )

      expect(await screen.findByText('已授权限审计')).toBeInTheDocument()
      expect(screen.queryByRole('checkbox')).toBeNull()
      expect(screen.queryByRole('button', { name: '确认授权' })).toBeNull()
      expect(screen.getAllByRole('button', { name: '关闭' }).length).toBeGreaterThanOrEqual(1)
      // 非控件权限行不应使用 <label> 包裹
      const auditRow = document.querySelector('[data-permission-item="config:read"]')
      expect(auditRow?.tagName.toLowerCase()).toBe('div')
      unmount()

      // 2) 部分待授权 → 回显已授权项为勾选，待授权高危项为未勾选
      const partialPlugin: InstalledPlugin = {
        ...basePlugin,
        trust_level: 'community',
        grant_status: 'pending_grant',
        permissions: ['config:read', 'downloader:write'],
        granted_permissions: ['config:read'],
        pending_permissions: ['downloader:write'],
      }
      renderWithProviders(
        <PluginPermissionDialog open onOpenChange={() => {}} grantPlugin={partialPlugin} />,
      )

      expect(await screen.findByText('插件权限审批与授权')).toBeInTheDocument()
      const grantedBox = screen.getByRole('checkbox', { name: '确认权限 config:read' })
      const pendingBox = screen.getByRole('checkbox', { name: '确认权限 downloader:write' })
      expect(grantedBox).toHaveAttribute('data-state', 'checked')
      expect(pendingBox).toHaveAttribute('data-state', 'unchecked')
    })

    it('PluginDetailPage 展示熔断诊断横幅、停用空态「启用插件」按钮并支持原地热重载恢复', async () => {
      const openLogSpy = vi.fn()
      useUIStore.setState({ openLogModal: openLogSpy })

      const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
        if (path === 'plugin/DemoPlugin') {
          return {
            id: 'DemoPlugin',
            name: '示例插件',
            version: '1.5.0',
            author: 'Tester',
            enabled: false,
            state: 'circuit_open',
            health: 'circuit_open',
            consecutive_crashes: 3,
            last_error: 'exit status 2: panic nil pointer',
            trust_level: 'official',
            grant_status: 'granted',
            permissions: [],
            granted_permissions: [],
            pending_permissions: [],
            missing_binaries: [],
          }
        }
        if (path === 'plugin/page/DemoPlugin') {
          return {}
        }
        if (path === 'plugin/reload/DemoPlugin') {
          return { success: true }
        }
        return {}
      })

      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      render(
        <QueryClientProvider client={qc}>
          <MemoryRouter initialEntries={['/plugins/DemoPlugin']}>
            <Routes>
              <Route path="/plugins/:id" element={<PluginDetailPage />} />
            </Routes>
          </MemoryRouter>
        </QueryClientProvider>,
      )

      expect(await screen.findByText(/插件已熔断/)).toBeInTheDocument()
      expect(screen.getByText('连续崩溃 3 次')).toBeInTheDocument()
      expect(screen.getByText('exit status 2: panic nil pointer')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /启用插件/ })).toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: /热重载恢复/ }))
      await waitFor(() => {
        expect(getSpy).toHaveBeenCalledWith('plugin/reload/DemoPlugin')
      })

      fireEvent.click(screen.getByRole('button', { name: /查看插件日志/ }))
      expect(openLogSpy).toHaveBeenCalledWith({ scope: 'plugin:DemoPlugin' })
    })

    it('EsmPluginMount Shadow DOM 挂载失败支持原地重新挂载与查看插件日志，Community iframe 展示沙箱微标与骨架屏', async () => {
      let attempt = 0
      const loader = vi.fn(async () => ({
        mount: (el: HTMLElement) => {
          attempt += 1
          if (attempt === 1) {
            throw new Error('初始化挂载异常')
          }
          el.textContent = 'Recovered OK'
        },
      }))

      const { container, unmount } = render(
        <EsmPluginMount
          pluginId="RecoverablePlugin"
          trustLevel="verified"
          esmUrl="ui/dist/index.mjs"
          moduleLoader={loader}
        />,
      )

      expect(await screen.findByText(/插件 Shadow DOM 挂载失败/)).toBeInTheDocument()
      expect(screen.getByText('初始化挂载异常')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /查看插件日志/ })).toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: /重新挂载/ }))
      await waitFor(() => {
        const host = container.querySelector('[data-plugin-shadow-host="RecoverablePlugin"]') as HTMLElement | null
        expect(host?.shadowRoot?.textContent).toContain('Recovered OK')
      })
      unmount()

      const { container: c2 } = render(
        <EsmPluginMount pluginId="CommunityDemo" trustLevel="community" assetsVersion="1.0.0" />,
      )
      expect(screen.getByText('沙箱隔离运行中')).toBeInTheDocument()
      expect(screen.getByTestId('community-iframe-skeleton')).toBeInTheDocument()
      const iframe = c2.querySelector('iframe[data-plugin-iframe="CommunityDemo"]') as HTMLIFrameElement
      fireEvent.load(iframe)
      await waitFor(() => {
        expect(screen.queryByTestId('community-iframe-skeleton')).toBeNull()
      })
    })

    it('PluginRegistryDrawer 严格按 semver 区分「升级」与「切换版本」，支持拖拽导入与核验来源外链', async () => {
      expect(compareSemver('1.3.0', '1.2.9')).toBe(1)
      expect(compareSemver('1.2.0', '1.2.9')).toBe(-1)
      expect(compareSemver('1.2.0-beta.1', '1.2.0')).toBe(-1)

      vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
        if (path === 'plugin/registries') {
          return { registries: [], download_proxy: '' }
        }
        if (path === 'plugin/registries/catalog') {
          return {
            items: [
              {
                id: 'OlderPlugin',
                name: '历史版本插件',
                version: '1.0.0',
                author: 'Alice',
                homepage: 'https://github.com/alice/older-plugin',
                registry_id: 'custom',
                registry_name: '社区源',
                trust_level: 'community',
                compatible: true,
                platform_supported: true,
                installed: true,
                installed_version: '2.0.0',
                upgradable: true, // 即使后端误报 upgradable=true，semver 比较仍应纠正为「切换版本」
                permissions: [],
              },
            ],
            fetched_via_proxy: false,
          }
        }
        return []
      })

      const { PluginRegistryDrawer } = await import('@/features/plugins/PluginRegistryDrawer')
      renderWithProviders(
        <PluginRegistryDrawer open onOpenChange={() => {}} installedPlugins={[]} />,
      )

      expect(await screen.findByText('历史版本插件')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /切换版本/ })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: '升级' })).toBeNull()
      const sourceLink = screen.getByRole('link', { name: /核验来源/ })
      expect(sourceLink).toHaveAttribute('href', 'https://github.com/alice/older-plugin')

      // 切换至本地导入并测试拖拽 .tar.gz
      fireEvent.click(screen.getByRole('radio', { name: /本地导入/ }))
      const dropzone = screen.getByTestId('plugin-archive-dropzone')
      const dropped = new File(['abc'], 'dropped-plugin.tar.gz', { type: 'application/gzip' })
      fireEvent.drop(dropzone, { dataTransfer: { files: [dropped] } })
      expect(await screen.findByText('dropped-plugin.tar.gz')).toBeInTheDocument()
    })
  })
})
