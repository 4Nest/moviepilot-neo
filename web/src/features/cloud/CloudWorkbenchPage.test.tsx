import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/design-system'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'
import CloudWorkbenchPage from './CloudWorkbenchPage'
import { StrmManagementTab } from './StrmManagementTab'
import { SyncDeleteTab } from './SyncDeleteTab'

// jsdom 不实现 scrollIntoView，Radix Select 展开时需要该原型方法
if (typeof Element !== 'undefined' && !Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = vi.fn()
}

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
          sample_strm_url: 'http://192.168.1.10:8097/Dune.Part.Two.mkv?pick_code=abc123&sig=deadbeef',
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
          total_strm: 42,
          mediainfo_ready: 40,
          mediainfo_pending: 2,
        },
      }
    }
    if (endpoint === 'system/setting/U115StrmConfig') {
      return {
        data: {
          value: {
            channel_priority: 'cookie_first',
            api_qps: 2.5,
            downurl_qps: 1,
            cloudguard_cooldown_min: 30,
            strm_output_dir: '/media/strm',
            strm_url_template: '',
            lifeevent_interval_sec: 120,
            audit_12libs_cron: '0 4 * * *',
            strm_follow_subtitles: true,
          },
        },
      }
    }
    if (endpoint === 'cloud115/upload-policy') {
      return {
        data: {
          non_rapid_strategy: 'direct',
          check_instant_upload: true,
          delay_upload_seconds: 3600,
          instant_check_interval: 300,
          instant_check_count: 3,
          small_file_threshold_mb: 100,
          pre_upload_local_strm: false,
          max_upload_tasks: 2,
          upload_retry_count: 3,
          upload_retry_interval: 60,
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
    useUIStore.setState({ privacyMode: false })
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
    // 未修改时保存策略按钮禁用
    const saveBtn = screen.getByRole('button', { name: /保存策略/ }) as HTMLButtonElement
    expect(saveBtn.disabled).toBe(true)

    const modeGroup = screen.getByRole('radiogroup', { name: '同步删除执行模式' })
    const autoBothBtn = await within(modeGroup).findByRole('radio', { name: /自动同时删云端源文件/ })
    expect(autoBothBtn.getAttribute('aria-checked')).toBe('false')
    fireEvent.click(autoBothBtn)
    expect(autoBothBtn.getAttribute('aria-checked')).toBe('true')
    expect(saveBtn.disabled).toBe(false)

    fireEvent.click(screen.getAllByRole('button', { name: /保存策略/ })[0])

    expect(await screen.findByText('启用「自动同时删云端源文件」？')).toBeTruthy()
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

  it('Tab 5 移除冗余访问基址框、补齐 radiogroup、光标处插入变量、默认折叠高级参数与转换存量 STRM 防呆取消', async () => {
    mockDefaultCloudApis()
    let capturedSignal: AbortSignal | undefined
    const postSpy = vi.spyOn(api, 'post').mockImplementation(((endpoint: string, _body?: unknown, opts?: any) => {
      if (endpoint === 'cloud/strm/rewrite') {
        capturedSignal = opts?.signal
        return new Promise((_resolve, reject) => {
          opts?.signal?.addEventListener('abort', () => {
            const abortErr = new Error('aborted')
            abortErr.name = 'AbortError'
            reject(abortErr)
          })
        })
      }
      return Promise.resolve({ success: true })
    }) as any)

    renderCloud('/cloud?tab=settings')

    // 1. 删除语义矛盾的「STRM 访问基址」冗余输入框
    await screen.findByLabelText(/URL 模板表达式/)
    expect(screen.queryByLabelText(/STRM 访问基址/)).toBeNull()

    // 2. 模板预设与秒传方案均补齐 radiogroup / radio / aria-checked
    const presetGroup = screen.getByRole('radiogroup', { name: 'STRM URL 模板预设' })
    const minimalPreset = within(presetGroup).getByRole('radio', { name: /极简直读/ })
    expect(minimalPreset.getAttribute('aria-checked')).toBe('true')
    const strategyGroup = screen.getByRole('radiogroup', { name: '未命中秒传处理方案' })
    expect(within(strategyGroup).getByRole('radio', { name: /立即上传/ }).getAttribute('aria-checked')).toBe('true')

    // 3. 高级参数默认折叠，点击展开
    const advTrigger = screen.getByRole('button', { name: /高级参数（延迟等待秒传与失败重试）/ })
    expect(advTrigger.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(advTrigger)
    expect(advTrigger.getAttribute('aria-expanded')).toBe('true')

    // 4. 光标处精准插入变量芯片
    const tplInput = screen.getByLabelText(/URL 模板表达式/) as HTMLInputElement
    fireEvent.change(tplInput, { target: { value: 'https://host/abc' } })
    tplInput.setSelectionRange(13, 13)
    fireEvent.click(screen.getByRole('button', { name: /\{\{filename\}\}/ }))
    expect(tplInput.value).toBe('https://host/{{filename}}abc')

    // 5. 转换存量 STRM 先弹出 DangerConfirmDialog，确认后接入 AbortController 且支持取消
    fireEvent.click(screen.getByRole('button', { name: /转换存量 STRM/ }))
    expect(await screen.findByText('转换全部存量 STRM 文件？')).toBeTruthy()
    expect(screen.getByText(/预计扫描并重写 42 个存量 \.strm 文件/)).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalledWith('cloud/strm/rewrite', expect.anything(), expect.anything())

    fireEvent.click(screen.getByRole('button', { name: '确认保存并转换' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'cloud/strm/rewrite',
        expect.objectContaining({ save_template: true }),
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      )
    })

    const cancelBtn = await screen.findByRole('button', { name: /取消转换/ })
    expect(capturedSignal?.aborted).toBe(false)
    fireEvent.click(cancelBtn)
    expect(capturedSignal?.aborted).toBe(true)
  })

  it('Tab 5 配置表单存在未保存草稿时后台 refetch 绝不覆写本地编辑', async () => {
    let strmDirFromServer = '/srv/strm'
    let fetchCount = 0
    vi.spyOn(api, 'get').mockImplementation((async (endpoint: string) => {
      if (endpoint === 'system/setting/U115StrmConfig') {
        fetchCount += 1
        return {
          data: {
            value: {
              channel_priority: 'cookie_first',
              api_qps: 2.5,
              downurl_qps: 1,
              cloudguard_cooldown_min: 30,
              strm_output_dir: strmDirFromServer,
              strm_url_template: '',
              lifeevent_interval_sec: 120,
              audit_12libs_cron: '0 4 * * *',
              strm_follow_subtitles: true,
            },
          },
        }
      }
      if (endpoint === 'cloud/strm/overview') {
        return { data: { config: { strm_output_dir: strmDirFromServer }, total_strm: 10 } }
      }
      if (endpoint === 'cloud/guard') {
        return { data: { state: 'healthy', has_openapi: true, has_cookie: true } }
      }
      if (endpoint === 'cloud115/upload-policy') {
        return { data: { non_rapid_strategy: 'direct', max_upload_tasks: 2 } }
      }
      return { data: {} }
    }) as any)

    renderCloud('/cloud?tab=settings')
    const strmDirInput = (await screen.findByDisplayValue('/srv/strm')) as HTMLInputElement

    // 用户修改本地草稿
    fireEvent.change(strmDirInput, { target: { value: '/custom/draft/strm' } })
    expect(await screen.findByText(/有 1 项未保存更改/)).toBeTruthy()

    // 模拟后台刷新返回不同的服务端值，草稿绝不被覆写
    strmDirFromServer = '/srv/strm-updated'
    const prevCount = fetchCount
    fireEvent.click(screen.getByRole('button', { name: '刷新当前标签页' }))
    await waitFor(() => {
      expect(fetchCount).toBeGreaterThan(prevCount)
    })
    expect(strmDirInput.value).toBe('/custom/draft/strm')
  })

  it('SyncDeleteTab 支持待确认多选批量审批（仅删 STRM 与 删 STRM + 云端防呆确认）且加载报错不误报未配置 Emby', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (endpoint: string) => {
      if (endpoint === 'cloud/sync-delete/config') {
        return { data: { enabled: true, mode: 'confirm', webhook_base_url: 'http://127.0.0.1:3801' } }
      }
      if (endpoint === 'cloud/sync-delete/scripterx/status') {
        throw new Error('Emby 网关超时')
      }
      return { data: {} }
    }) as any)
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })
    const onRefresh = vi.fn()
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const records = [
      {
        id: 101,
        item_name: '沙丘2 S01E01',
        item_path: '/media/strm/Dune/S01E01.strm',
        strm_path: '/media/strm/Dune/S01E01.strm',
        cloud_path: '/115/Dune/S01E01.mkv',
        status: 'pending',
        server_name: 'Emby',
        created_at: '2026-01-01T00:00:00Z',
      },
      {
        id: 102,
        item_name: '沙丘2 S01E02',
        item_path: '/media/strm/Dune/S01E02.strm',
        strm_path: '/media/strm/Dune/S01E02.strm',
        cloud_path: '/115/Dune/S01E02.mkv',
        status: 'pending',
        server_name: 'Emby',
        created_at: '2026-01-01T00:00:00Z',
      },
    ] as any

    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <SyncDeleteTab records={records} onRefreshRecords={onRefresh} />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // Scripter-X 报错时展示真实错误态，不再闪现「尚未配置 Emby 服务器」
    expect(await screen.findByText('检测 Emby Scripter-X 状态失败')).toBeTruthy()
    expect(screen.queryByText(/尚未配置 Emby 服务器/)).toBeNull()

    // 全选待确认记录并测试「批量删 STRM + 云端」二次确认
    fireEvent.click(screen.getByRole('checkbox', { name: '全选待确认记录' }))
    fireEvent.click(screen.getByRole('button', { name: /批量删 STRM \+ 云端 \(2\)/ }))
    expect(await screen.findByText('批量删除 2 项 STRM 与 115 云端文件？')).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: '确认一并删除 (2)' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('cloud/emby-delete-confirm/101/both')
      expect(postSpy).toHaveBeenCalledWith('cloud/emby-delete-confirm/102/both')
      expect(onRefresh).toHaveBeenCalled()
    })
  })

  it('StrmManagementTab 隐私模式下抑制敏感 title 泄漏且扫描 mappings_total=0 展示动态计数不确定进度条', async () => {
    useUIStore.setState({ privacyMode: true })
    vi.spyOn(api, 'get').mockImplementation((async (endpoint: string) => {
      if (endpoint === 'cloud/strm/overview') {
        return {
          data: {
            config: { strm_output_dir: '/secret/media/strm' },
            mappings: [],
            custom_mappings: [],
            total_strm: 1,
            mediainfo_ready: 1,
            mediainfo_pending: 0,
            generate_status: {
              running: true,
              mode: 'incremental',
              current_dir: '/secret/cloud/dir',
              mappings_total: 0,
              mappings_done: 0,
              scanned_dirs: 5,
              scanned_files: 120,
              created: 10,
              updated: 0,
              unchanged: 0,
              skipped_bdmv: 0,
              skipped_staging: 0,
              cleaned_orphans: 0,
              errors: 0,
            },
          },
        }
      }
      if (endpoint === 'cloud/strm/audit') return { libraries: [] }
      if (endpoint === 'cloud/strm/records') {
        return {
          items: [
            {
              id: 1,
              media_rel_path: 'Movies/SecretMovie.strm',
              cloud_path: '/115/SecretMovie.mkv',
              file_size: 1024,
              source: 'u115',
              mediainfo_status: 'ready',
            },
          ],
        }
      }
      return { data: {} }
    }) as any)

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

    // 扫描进度 current_dir 带 mp-privacy 且隐私态不暴露原生 title
    const curDirEl = await screen.findByText('/secret/cloud/dir')
    expect(curDirEl.className).toContain('mp-privacy')
    expect(curDirEl.getAttribute('title')).toBeNull()

    // mappings_total === 0 时显示动态计数 + 不确定进度条
    expect(screen.getByText('已扫描 5 目录 · 120 文件')).toBeTruthy()
    expect(screen.getByRole('progressbar', { name: 'STRM 扫描进行中' })).toBeTruthy()

    // STRM 索引主文件名带 mp-privacy 且抑制原生 title
    const fileNameEl = await screen.findByText('SecretMovie.strm')
    expect(fileNameEl.className).toContain('mp-privacy')
    expect(fileNameEl.getAttribute('title')).toBeNull()

    // SegmentedControl 状态筛选存在 radiogroup
    expect(screen.getByRole('radiogroup', { name: '按 MediaInfo 状态筛选 STRM 索引' })).toBeTruthy()
  })

  it('StrmManagementTab 切换至 sync_clean 模式后主按钮与单行按钮标示破坏性动作且执行前弹出 DangerConfirmDialog', async () => {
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

    // 打开模式下拉框并选择「同步清孤儿」
    const modeTrigger = await screen.findByRole('combobox', { name: 'STRM 生成模式' })
    fireEvent.click(modeTrigger)
    fireEvent.click(await screen.findByRole('option', { name: '同步清孤儿' }))

    // 主按钮与单行按钮均明确标示「同步清孤儿」，消除隐式跨区
    const syncCleanBtns = await screen.findAllByRole('button', { name: /同步清孤儿/ })
    expect(syncCleanBtns.length).toBeGreaterThanOrEqual(2)

    // 点击单行「同步清孤儿」按钮应先弹出二次确认，不直接发请求
    fireEvent.click(syncCleanBtns[1])
    expect(await screen.findByText('确认执行「同步清孤儿」？')).toBeTruthy()
    expect(screen.getByText(/目标目录：\/Movies\/4K → \/media\/strm\/4K/)).toBeTruthy()
    expect(postSpy).not.toHaveBeenCalled()

    // 确认后发送带 mode: 'sync_clean' 的生成请求
    fireEvent.click(screen.getByRole('button', { name: '确认同步清孤儿' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('cloud/strm/generate', {
        cloud_dir: '/Movies/4K',
        strm_dir: '/media/strm/4K',
        mode: 'sync_clean',
      })
    })
  })
})
