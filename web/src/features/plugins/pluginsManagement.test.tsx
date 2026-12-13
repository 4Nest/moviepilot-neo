import React from 'react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { api } from '@/lib/api/client'
import { PluginPermissionDialog } from '@/features/plugins/PluginPermissionDialog'
import PluginsPage from '@/features/plugins/PluginsPage'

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

      // 移除自定义源（内置官方源没有删除按钮）
      fireEvent.click(screen.getByTitle('移除该插件源'))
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
  })
})
