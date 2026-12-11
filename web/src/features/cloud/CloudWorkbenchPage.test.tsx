import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/design-system'
import { api } from '@/lib/api/client'
import CloudWorkbenchPage from './CloudWorkbenchPage'
import { StrmManagementTab } from './StrmManagementTab'
import { SyncDeleteTab } from './SyncDeleteTab'

function renderCloud(initialEntry = '/cloud') {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <TooltipProvider delayDuration={0}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <CloudWorkbenchPage />
        </MemoryRouter>
      </TooltipProvider>
    </QueryClientProvider>,
  )
}

function mockDefaultCloudApis() {
  vi.spyOn(api, 'get').mockImplementation((async (endpoint: string) => {
    if (endpoint === 'cloud/guard') {
      return {
        data: {
          state: 'healthy',
          active_channel: 'cookie',
          p0_queue: 3,
          p1_queue: 1,
          p2_queue: 2,
          has_openapi: true,
          has_cookie: true,
        },
      }
    }
    if (endpoint === 'mediaproxy/metrics') {
      return { enabled: true, listen_port: 8097, requests_today: 5 }
    }
    if (endpoint === 'mediaproxy/config') {
      return {
        data: {
          listen_addr: ':8097',
          server_name: 'Emby',
          server_type: 'emby',
          upstream_url: 'http://192.168.1.10:8096',
        },
      }
    }
    if (endpoint === 'system/setting/MediaServers') {
      return { data: { value: [{ name: 'Emby', type: 'emby', config: { host: 'http://192.168.1.10:8096' } }] } }
    }
    if (endpoint === 'cloud/emby-delete-confirm') {
      return { items: [] }
    }
    if (endpoint === 'cloud/offline/tasks') {
      return { items: [] }
    }
    if (endpoint === 'cloud/sync-delete/config') {
      return {
        data: {
          enabled: true,
          mode: 'confirm',
          notify_telegram: true,
          skip_virtual: true,
          emby_path_prefix: '',
          webhook_base_url: 'http://127.0.0.1:3801',
          local_strm_root: '/media/strm',
        },
      }
    }
    if (endpoint === 'cloud/sync-delete/scripterx/status') {
      return { data: { servers: [], default_callback_base_url: 'http://127.0.0.1:3801' } }
    }
    if (endpoint === 'cloud/strm/overview') {
      return {
        data: {
          config: { strm_output_dir: '/media/strm' },
          mappings: [
            {
              id: 'custom-1',
              name: '4K 电影库',
              source: 'custom',
              storage_slug: 'u115',
              cloud_dir: '/Movies/4K',
              strm_dir: '/media/strm/4K',
              enabled: true,
              auto_sync: true,
            },
          ],
          custom_mappings: [
            {
              id: 'custom-1',
              name: '4K 电影库',
              source: 'custom',
              storage_slug: 'u115',
              cloud_dir: '/Movies/4K',
              strm_dir: '/media/strm/4K',
              enabled: true,
              auto_sync: true,
            },
          ],
          total_strm: 1,
          mediainfo_ready: 1,
          mediainfo_pending: 0,
        },
      }
    }
    if (endpoint === 'cloud/strm/audit') {
      return { libraries: [] }
    }
    if (endpoint === 'cloud/strm/records') {
      return { items: [] }
    }
    return { data: {} }
  }) as any)
}

describe('CloudWorkbenchPage 与子页签防呆及可访问性校验', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('首屏补齐 h1 与 h2 层级、输入框 aria-label 及通俗术语转译', async () => {
    mockDefaultCloudApis()
    renderCloud('/cloud')

    expect(await screen.findByRole('heading', { level: 1, name: /115 云盘与 STRM/ })).toBeTruthy()
    expect(screen.getByRole('heading', { level: 2, name: '离线下载' })).toBeTruthy()
    expect(screen.getByRole('heading', { level: 2, name: '分享转存 / 直挂' })).toBeTruthy()
    expect(screen.getByRole('heading', { level: 2, name: '离线任务队列' })).toBeTruthy()

    expect(screen.getByLabelText('离线下载链接（每行一条）')).toBeTruthy()
    expect(screen.getByLabelText('115 分享链接')).toBeTruthy()
    expect(screen.getByLabelText('分享访问码')).toBeTruthy()
    expect(await screen.findByText('直链 3 · 上传 1 · 巡检 2')).toBeTruthy()
  })

  it('停止 302 反代前弹出 DangerConfirmDialog，取消不中断、确认后调用 mediaproxy/stop', async () => {
    mockDefaultCloudApis()
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })
    renderCloud('/cloud?tab=neowarp')

    const stopBtn = await screen.findByRole('button', { name: /停止反代/ })
    fireEvent.click(stopBtn)

    expect(await screen.findByText('停止 302 反代服务？')).toBeTruthy()
    expect(screen.getByText(/正在播放中的 Emby \/ Jellyfin 302 直链流会立即中断/)).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalledWith('mediaproxy/stop')

    fireEvent.click(screen.getByRole('button', { name: '取消' }))
    expect(postSpy).not.toHaveBeenCalledWith('mediaproxy/stop')

    fireEvent.click(screen.getByRole('button', { name: /停止反代/ }))
    const confirmBtns = await screen.findAllByRole('button', { name: '停止反代' })
    fireEvent.click(confirmBtns[confirmBtns.length - 1])

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('mediaproxy/stop')
    })
  })

  it('修改 302 反代设置出现 UnsavedChangesBar，切 Tab 弹出未保存拦截并支持放弃', async () => {
    mockDefaultCloudApis()
    renderCloud('/cloud?tab=neowarp')

    const urlInput = await screen.findByDisplayValue('http://192.168.1.10:8096')
    fireEvent.change(urlInput, { target: { value: 'http://192.168.1.20:8096' } })

    expect(await screen.findByText(/有 1 项未保存更改/)).toBeTruthy()

    // 切到「115 网盘」Tab 应触发未保存拦截
    fireEvent.click(screen.getByRole('tab', { name: /115 网盘/ }))
    expect(await screen.findByText('放弃未保存的更改？')).toBeTruthy()

    // 点继续编辑停留在 302 反代 Tab
    fireEvent.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(screen.getByText('Neo-Warp 302 反代')).toBeTruthy()

    // 再次切 Tab 并放弃更改后成功切走
    fireEvent.click(screen.getByRole('tab', { name: /115 网盘/ }))
    fireEvent.click(await screen.findByRole('button', { name: '放弃更改' }))
    expect(await screen.findByRole('heading', { level: 2, name: '离线下载' })).toBeTruthy()
  })

  it('SyncDeleteTab 切到 auto_both 保存前二次确认且禁用区 inert + disabled 阻断键盘穿透', async () => {
    mockDefaultCloudApis()
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <SyncDeleteTab records={[]} onRefreshRecords={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    await screen.findByDisplayValue('http://127.0.0.1:3801')
    const autoBothBtn = await screen.findByRole('button', { name: /同时删云端源文件（auto_both）/ })
    fireEvent.click(autoBothBtn)
    fireEvent.click(screen.getAllByRole('button', { name: /保存策略/ })[0])

    expect(await screen.findByText('启用「同时删云端源文件（auto_both）」？')).toBeTruthy()
    expect(screen.getByText(/115 网盘中的原始视频文件/)).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: '确认启用自动删云端' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'cloud/sync-delete/config',
        expect.objectContaining({ enabled: true, mode: 'auto_both' }),
      )
    })

    // 关闭「启用同步删除」总开关：区域加 inert 且内部控件全部 disabled
    const masterSwitch = screen.getByRole('switch', { name: '启用同步删除' })
    fireEvent.click(masterSwitch)
    await waitFor(() => {
      expect((autoBothBtn as HTMLButtonElement).disabled).toBe(true)
      expect((screen.getByLabelText('Emby 路径前缀') as HTMLInputElement).disabled).toBe(true)
      expect((screen.getByRole('switch', { name: '发送 Telegram 通知' }) as HTMLButtonElement).disabled).toBe(true)
      expect(autoBothBtn.closest('[inert]')).toBeTruthy()
    })
  })

  it('StrmManagementTab 删除自定义同步映射前必须二次确认', async () => {
    mockDefaultCloudApis()
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <StrmManagementTab
            onOpenCleanOrphan={() => {}}
            onTriggerLifeEvent={() => {}}
            lifeEventPending={false}
            onTriggerAudit={() => {}}
            auditPending={false}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const removeBtn = await screen.findByRole('button', { name: '移除同步目录 4K 电影库' })
    fireEvent.click(removeBtn)

    expect(await screen.findByText('移除自定义同步目录？')).toBeTruthy()
    expect(screen.getByText(/云盘路径：\/Movies\/4K/)).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: '移除映射' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('cloud/strm/mappings', { custom_mappings: [] })
    })
  })
})
