import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '@/lib/api/client'
import HistoryPage from './HistoryPage'

function renderHistory(initialEntry = '/history') {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <HistoryPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('HistoryPage', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('渲染 2:3 海报代理与占位兜底、片名季集画质主信息、路径折叠展开及无障碍标签', async () => {
    vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'history/transfer') {
        return {
          data: {
            total: 2,
            list: [
              {
                id: 101,
                title: '葬送的芙莉莲',
                year: '2023',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E09',
                image: 'https://img9.doubanio.com/view/photo/s_ratio_poster/public/p2900000001.jpg',
                src_storage: 'local',
                dest_storage: 'u115',
                src: '/downloads/anime/Frieren.S01E09.2160p.DV.WEB-DL.mkv',
                dest: '/media/Anime/Frieren/Season 01/Frieren - S01E09 - 2160p DV.mkv',
                mode: 'upload_115',
                status: true,
                size: 4_294_967_296,
                date: '2026-12-11 20:00:00',
              },
              {
                id: 102,
                title: '无海报电影',
                year: '2025',
                type: '电影',
                src_storage: 'local',
                dest_storage: 'local',
                src: '/downloads/movie/NoPoster.1080p.HDR.mkv',
                dest: '/media/Movies/NoPoster (2025)/NoPoster.1080p.HDR.mkv',
                mode: 'link',
                status: true,
                size: 1_073_741_824,
                date: '2026-12-11 19:00:00',
              },
            ],
          },
        }
      }
      if (path === 'transfer/queue') return []
      return []
    })

    const { container } = renderHistory()

    // 页面 h1 与片名、季集、画质主信息
    expect(screen.getByRole('heading', { level: 1, name: '整理历史' })).toBeInTheDocument()
    expect(await screen.findAllByText('葬送的芙莉莲')).not.toHaveLength(0)
    expect(screen.getAllByText('S01E09').length).toBeGreaterThan(0)
    expect(screen.getAllByText('2160p · DV').length).toBeGreaterThan(0)
    expect(screen.getAllByText('1080p · HDR').length).toBeGreaterThan(0)

    // 豆瓣图片走统一防盗链代理且带 loading="lazy"
    const imgs = container.querySelectorAll('img')
    expect(imgs.length).toBeGreaterThan(0)
    expect(imgs[0].getAttribute('src')).toBe(
      '/api/v1/system/img/0?imgurl=https%3A%2F%2Fimg9.doubanio.com%2Fview%2Fphoto%2Fs_ratio_poster%2Fpublic%2Fp2900000001.jpg',
    )
    expect(imgs[0].getAttribute('loading')).toBe('lazy')

    // 加载失败后自动切换占位块（移除 img）
    fireEvent.error(imgs[0])
    await waitFor(() => {
      expect(imgs[0].isConnected).toBe(false)
    })

    // 路径默认仅展示文件名并保留完整 title，点击展开后显示完整目录路径
    expect(screen.queryByText('/downloads/anime/')).not.toBeInTheDocument()
    expect(screen.getAllByTitle('/downloads/anime/Frieren.S01E09.2160p.DV.WEB-DL.mkv').length).toBeGreaterThan(0)
    const expandBtns = screen.getAllByRole('button', { name: '展开完整路径' })
    fireEvent.click(expandBtns[0])
    expect(screen.getByText('/downloads/anime/')).toBeInTheDocument()

    // 表头全选 Checkbox 与移动端三点菜单补齐 aria-label 且热区 >= 40px (h-10 w-10)
    expect(screen.getByRole('checkbox', { name: '全选本页记录' })).toBeInTheDocument()
    const mobileMenuBtns = screen.getAllByRole('button', { name: /更多操作：葬送的芙莉莲/ })
    expect(mobileMenuBtns[0].className).toContain('h-10')
    expect(mobileMenuBtns[0].className).toContain('w-10')
  })

  it('保留分级删除确认弹窗并维持默认仅删记录安全态', async () => {
    vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'history/transfer') {
        return {
          data: {
            total: 1,
            list: [
              {
                id: 201,
                title: '测试剧集',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E01',
                src_storage: 'local',
                dest_storage: 'local',
                src: '/downloads/test.mkv',
                dest: '/media/test.mkv',
                mode: 'move',
                status: true,
                size: 1024,
              },
            ],
          },
        }
      }
      return []
    })

    renderHistory()
    expect(await screen.findAllByText('测试剧集')).not.toHaveLength(0)

    fireEvent.click(screen.getByRole('checkbox', { name: /选择 测试剧集/ }))
    fireEvent.click(screen.getByRole('button', { name: '批量删除' }))

    expect(await screen.findByText('删除整理记录')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '仅删除记录' })).toBeInTheDocument()
  })
})
