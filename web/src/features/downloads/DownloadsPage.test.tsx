import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '@/lib/api/client'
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
          },
        ]
      }
      return []
    })

    const deleteSpy = vi.spyOn(api, 'delete').mockResolvedValue({ success: true })

    renderDownloads()

    // 1. 顶栏状态 Tab 拆分独立计数：全部 3、下载中 1、待整理 1、已暂停 1（不再请求 status=all 混入已整理做种）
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

    // 2. 相同任务名去重（Seeding.Only.2026.1080p.mkv 仅渲染一次）
    expect(screen.getAllByText('Seeding.Only.2026.1080p.mkv')).toHaveLength(1)

    // 3. 保存路径 title 可看全 + 复制按钮可用
    expect(screen.getByTitle(/\/downloads\/movies\/Dune2/)).toBeInTheDocument()
    const copyBtns = screen.getAllByRole('button', { name: '复制保存路径' })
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
})
