import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'
import BroadcastCalendarPage from './BroadcastCalendarPage'

function formatLocalDateKey(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

function renderCalendar() {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={['/calendar']}>
        <Routes>
          <Route path="/calendar" element={<BroadcastCalendarPage />} />
          <Route path="/media/:id" element={<div data-testid="media-detail-page">详情页</div>} />
          <Route path="/search" element={<div data-testid="search-page">搜索页</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('BroadcastCalendarPage', () => {
  afterEach(() => {
    cleanup()
    useUIStore.setState({ privacyMode: false })
    vi.restoreAllMocks()
  })

  it('点击卡片直达 /media/:id、展示追更状态角标、支持角落更多菜单与 7 天周历键盘导航', async () => {
    const todayKey = formatLocalDateKey(new Date())

    vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'subscribe/') {
        return [
          {
            id: 11,
            name: '葬送的芙莉莲',
            year: '2023',
            type: '电视剧',
            tmdbid: 209867,
            season: 1,
            state: 'R',
            total_episode: 28,
            lack_episode: 0,
            completed_episode: 28,
            poster: '/frieren.jpg',
          },
          {
            id: 12,
            name: '迷宫饭',
            year: '2024',
            type: '电视剧',
            tmdbid: 220111,
            season: 1,
            state: 'R',
            total_episode: 24,
            lack_episode: 2,
            completed_episode: 22,
          },
        ]
      }
      if (path === 'subscribe/calendar') {
        return [
          {
            subscribe_id: 11,
            name: '葬送的芙莉莲',
            season: 1,
            poster: '/frieren.jpg',
            state: 'R',
            episodes: [{ date: todayKey, season: 1, episode: 28, name: '再见也是为了重逢' }],
          },
          {
            subscribe_id: 12,
            name: '迷宫饭',
            season: 1,
            state: 'R',
            episodes: [{ date: todayKey, season: 1, episode: 12, name: '红龙' }],
          },
        ]
      }
      return []
    })

    renderCalendar()

    // 顶栏汇总与卡片展示
    const link = await screen.findByRole('link', { name: '葬送的芙莉莲' })
    expect(link.getAttribute('href')).toBe('/media/tmdb:209867?type=%E7%94%B5%E8%A7%86%E5%89%A7')
    expect(screen.getByTestId('calendar-summary').textContent).toContain('今日 2 部')
    expect(screen.getByTestId('calendar-summary').textContent).toContain('7 天共 2 部')

    // 追更/缺集角标
    expect(screen.getByText('已追平')).toBeInTheDocument()
    expect(screen.getByText('缺 2 集')).toBeInTheDocument()

    // 7 天 tablist 键盘导航（ArrowRight / End / Home）
    const tabs = screen.getAllByRole('tab')
    expect(tabs).toHaveLength(7)
    tabs[0].focus()
    const tablist = screen.getByRole('tablist')
    fireEvent.keyDown(tablist, { key: 'ArrowRight' })
    expect(document.activeElement).toBe(tabs[1])
    fireEvent.keyDown(tablist, { key: 'End' })
    expect(document.activeElement).toBe(tabs[6])
    fireEvent.keyDown(tablist, { key: 'Home' })
    expect(document.activeElement).toBe(tabs[0])

    // 角落更多操作菜单包含查看详情 / 搜索资源 / 编辑订阅
    const moreBtn = screen.getByRole('button', { name: '更多操作：葬送的芙莉莲' })
    fireEvent.keyDown(moreBtn, { key: 'Enter' })
    expect(await screen.findByRole('menuitem', { name: '查看详情' })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: '搜索资源' })).toBeInTheDocument()
    expect(screen.getByRole('menuitem', { name: '编辑订阅' })).toBeInTheDocument()

    // 点击卡片主链接跳转至 /media/:id
    fireEvent.click(link)
    expect(await screen.findByTestId('media-detail-page')).toBeInTheDocument()
  })

  it('隐私模式补齐脱敏类与抑制 title，且 subscribeQuery 报错时显示顶部提示条而非静默降级', async () => {
    useUIStore.setState({ privacyMode: true })
    const todayKey = formatLocalDateKey(new Date())

    vi.spyOn(api, 'get').mockImplementation(async path => {
      if (path === 'subscribe/') {
        throw new Error('订阅接口暂时不可用')
      }
      if (path === 'subscribe/calendar') {
        return [
          {
            subscribe_id: 99,
            name: '隐私剧集',
            season: 1,
            poster: 'https://example.com/secret.jpg',
            state: 'R',
            episodes: [{ date: todayKey, season: 1, episode: 3, name: '机密单集标题' }],
          },
        ]
      }
      return []
    })

    renderCalendar()

    expect(await screen.findByTestId('calendar-subscribe-error')).toBeInTheDocument()
    const titleLink = screen.getByRole('link', { name: '隐私剧集' })
    expect(titleLink.className).toContain('mp-privacy')
    expect(titleLink.getAttribute('title')).toBeNull()

    const epTitle = screen.getByText('机密单集标题')
    expect(epTitle.className).toContain('mp-privacy')
    expect(epTitle.getAttribute('title')).toBeNull()

    await waitFor(() => {
      expect(document.querySelector('img.mp-privacy-media')).toBeTruthy()
    })
  })
})
