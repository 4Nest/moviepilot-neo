import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'
import DownloadsPage from './DownloadsPage'

function renderDownloads() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/downloads']}>
        <DownloadsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('DownloadsPage', () => {
  afterEach(() => {
    cleanup()
    useUIStore.setState({ privacyMode: false })
    vi.restoreAllMocks()
  })

  it('拆分待整理计数、仅请求活跃未整理任务、去重相同文件名、支持保存路径复制与下载历史删除二次确认', async () => {
    const writeTextMock = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: writeTextMock },
      configurable: true,
    })

    const getSpy = vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'download/clients') {
        return [{ name: 'qBittorrent', type: 'qbittorrent' }]
      }
      if (path === 'download/') {
        return [
          {
            hash: 'h-dl',
            title: '沙丘2',
            name: 'Dune.Part.Two.2024.2160p.WEB-DL.mkv',
            progress: 45,
            state: 'downloading',
            size: 10_000,
            save_path: '/downloads/movies/Dune2',
            site_name: 'Audiences',
            downloader: 'qBittorrent',
            dlspeed: 1024,
            upspeed: 128,
          },
          {
            hash: 'h-seed',
            // 未识别出片名：title 与 name 一致，应去重只展示一行（已完成但尚未整理）
            title: 'Seeding.Only.2026.1080p.mkv',
            name: 'Seeding.Only.2026.1080p.mkv',
            progress: 100,
            state: 'uploading',
            size: 20_000,
            save_path: '/downloads/seeding/SeedingOnly',
            dlspeed: 0,
            upspeed: 2048,
          },
          {
            hash: 'h-pause',
            title: '暂停任务',
            name: 'Paused.mkv',
            progress: 20,
            state: 'pausedDL',
            size: 5_000,
          },
        ]
      }
      if (path === 'history/download') {
        return [
          {
            id: 77,
            title: '历史电影',
            torrent_name: 'History.Movie.2025.mkv',
            downloader: 'qBittorrent',
            torrent_site: 'Audiences',
          },
        ]
      }
      return []
    })

    const deleteSpy = vi.spyOn(api, 'delete').mockResolvedValue({ success: true })

    renderDownloads()

    // 1. 顶栏状态 Tab 拆分独立计数：全部 3、下载中 1、待整理 1、已暂停 1
    expect(await screen.findByText('沙丘2')).toBeInTheDocument()
    expect(getSpy).toHaveBeenCalledWith('download/', { name: undefined, status: 'active' })
    const allTab = screen.getByRole('tab', { name: /全部\s*3/ })
    const dlTab = screen.getByRole('tab', { name: /下载中\s*1/ })
    const pendingTab = screen.getByRole('tab', { name: /待整理\s*1/ })
    const pausedTab = screen.getByRole('tab', { name: /已暂停\s*1/ })
    expect(allTab).toBeInTheDocument()
    expect(dlTab).toBeInTheDocument()
    expect(pendingTab).toBeInTheDocument()
    expect(pausedTab).toBeInTheDocument()

    // 进度条 ARIA 与汇总速率条
    const progressBars = screen.getAllByRole('progressbar', { name: '下载进度' })
    expect(progressBars[0]).toHaveAttribute('aria-valuenow', '45')
    expect(screen.getByTestId('downloads-summary-bar')).toBeInTheDocument()

    // 2. 相同任务名去重（Seeding.Only.2026.1080p.mkv 仅渲染一次）
    expect(screen.getAllByText('Seeding.Only.2026.1080p.mkv')).toHaveLength(1)

    // 3. 保存路径 title 可看全 + 复制按钮可用且具备触控热区
    expect(screen.getByTitle(/\/downloads\/movies\/Dune2/)).toBeInTheDocument()
    const copyBtns = screen.getAllByRole('button', { name: '复制保存路径' })
    expect(copyBtns[0].className).toContain('mp-touch-target')
    fireEvent.click(copyBtns[0])
    expect(writeTextMock).toHaveBeenCalledWith('/downloads/movies/Dune2')

    // 4. 切到「待整理」只显示 100% 未整理任务
    fireEvent.click(pendingTab)
    expect(screen.queryByText('沙丘2')).not.toBeInTheDocument()
    expect(screen.getByText('Seeding.Only.2026.1080p.mkv')).toBeInTheDocument()

    // 5. 下载历史删除走 DangerConfirmDialog 二次确认
    fireEvent.click(screen.getByRole('button', { name: /下载历史/ }))
    expect(await screen.findByText('历史电影')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '删除下载历史 历史电影' }))

    expect(await screen.findByText('删除下载历史？')).toBeInTheDocument()
    expect(deleteSpy).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: '删除记录' }))
    await waitFor(() => {
      expect(deleteSpy).toHaveBeenCalledWith('history/download', { params: { id: 77 } })
    })
  })

  it('隐私模式脱敏卡片与抑制 title、单任务独立忙碌态不锁其他任务、删除弹窗回显上下文', async () => {
    useUIStore.setState({ privacyMode: true })

    let resolveStop!: (val: unknown) => void
    const stopPromise = new Promise(resolve => {
      resolveStop = resolve
    })

    vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'download/clients') {
        return [{ name: 'qB-Main', type: 'qbittorrent' }]
      }
      if (path === 'download/') {
        return [
          {
            hash: 'h-1',
            title: '秘密影片A',
            name: 'Secret.Movie.A.2025.mkv',
            progress: 50,
            state: 'downloading',
            size: 1024 * 1024 * 500,
            save_path: '/secret/path/A',
            site_name: 'PrivateSite',
            downloader: 'qB-Main',
            poster: 'https://example.com/poster-a.jpg',
            dlspeed: 2048,
            upspeed: 512,
          },
          {
            hash: 'h-2',
            title: '影片B',
            name: 'Movie.B.2025.mkv',
            progress: 80,
            state: 'downloading',
            size: 1024 * 1024 * 200,
            downloader: 'qB-Main',
            dlspeed: 1024,
            upspeed: 0,
          },
        ]
      }
      if (path === 'download/stop/h-1') {
        return stopPromise
      }
      return []
    })

    renderDownloads()

    const titleA = await screen.findByText('秘密影片A')
    expect(titleA.className).toContain('mp-privacy')
    expect(titleA.getAttribute('title')).toBeNull()

    const posterImg = document.querySelector('img.mp-privacy-media')
    expect(posterImg).toBeTruthy()

    // 暂停任务 A：仅任务 A 按钮忙碌，任务 B 按钮依然可点
    const pauseBtnA = screen.getByRole('button', { name: '暂停 秘密影片A' })
    const pauseBtnB = screen.getByRole('button', { name: '暂停 影片B' })
    fireEvent.click(pauseBtnA)

    await waitFor(() => {
      expect(pauseBtnA).toBeDisabled()
      expect(pauseBtnB).not.toBeDisabled()
    })

    resolveStop({ success: true })
    await waitFor(() => {
      expect(pauseBtnA).not.toBeDisabled()
    })

    // 打开删除弹窗，应回显下载器、体积与保存路径（带 mp-privacy）
    fireEvent.click(screen.getByRole('button', { name: '删除任务 秘密影片A' }))
    expect(await screen.findByText('删除下载任务')).toBeInTheDocument()
    expect(screen.getByText('所属下载器')).toBeInTheDocument()
    expect(screen.getByText('文件体积')).toBeInTheDocument()
    expect(screen.getByText('保存路径')).toBeInTheDocument()
  })

  it('clientsQ 报错显示弱警示条，轮询 tasksQ 报错保留已有任务列表', async () => {
    let taskCall = 0
    vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'download/clients') {
        throw new Error('下载器配置读取失败')
      }
      if (path === 'download/') {
        taskCall += 1
        if (taskCall === 1) {
          return [
            {
              hash: 'h-keep',
              title: '保留显示的任务',
              progress: 30,
              state: 'downloading',
              size: 1000,
              dlspeed: 500,
              upspeed: 100,
            },
          ]
        }
        throw new Error('轮询超时')
      }
      return []
    })

    renderDownloads()

    expect(await screen.findByText('保留显示的任务')).toBeInTheDocument()
    expect(await screen.findByTestId('downloads-clients-error')).toBeInTheDocument()

    // 手动触发第二次拉取报错：已有列表保留，顶部出现降级提示条
    fireEvent.click(screen.getByRole('button', { name: '刷新下载列表' }))
    expect(await screen.findByTestId('downloads-polling-error')).toBeInTheDocument()
    expect(screen.getByText('保留显示的任务')).toBeInTheDocument()
  })
})
