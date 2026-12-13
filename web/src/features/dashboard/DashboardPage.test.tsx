import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  if (typeof globalThis.localStorage?.setItem !== 'function') {
    const memoryStorage = new Map<string, string>()
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (k: string) => memoryStorage.get(k) ?? null,
        setItem: (k: string, v: string) => {
          memoryStorage.set(k, String(v))
        },
        removeItem: (k: string) => {
          memoryStorage.delete(k)
        },
        clear: () => memoryStorage.clear(),
      },
    })
  }
})

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'
import DashboardPage from './DashboardPage'
import {
  Cloud115Widget,
  MediaRecommendHeroWidget,
  MediaStatisticWidget,
  MemoryWidget,
  NeoWarpWidget,
  OpsStatusStrip,
  RecentImportsWidget,
} from './DashboardWidgets'

function wrapQuery(ui: React.ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return (
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>
  )
}

describe('Dashboard 仪表板首屏与数据一致性', () => {
  beforeEach(() => {
    localStorage.clear()
    useUIStore.getState().resetBentoWidgets()
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('MediaStatisticWidget 在集数无数据时整体显示一致空态，不一边破折号一边显示本月增量', () => {
    render(
      wrapQuery(
        <MediaStatisticWidget
          loading={false}
          stat={{
            movie_count: 874,
            tv_count: 1046,
            episode_count: null,
            user_count: 6,
            movie_count_month: 2,
            tv_count_month: 39,
            episode_count_month: 498,
          }}
        />,
      ),
    )

    expect(screen.getByText('+2 本月')).toBeInTheDocument()
    expect(screen.getByText('+39 本月')).toBeInTheDocument()
    expect(screen.queryByText('+498 本月')).toBeNull()
    expect(screen.getByText('暂未统计')).toBeInTheDocument()
  })

  it('RecentImportsWidget 渲染 2:3 懒加载海报缩略图、失败占位以及清晰度/HDR 徽标', () => {
    render(
      wrapQuery(
        <RecentImportsWidget
          loading={false}
          items={[
            {
              id: 1,
              title: '灵境行者',
              year: '2026',
              type: '电视剧',
              seasons: 'S01',
              episodes: 'E05',
              dest: '/media/Anime/灵境行者 - S01E05 - 2160p DV.mkv',
              image: 'https://image.tmdb.org/t/p/w500/poster.jpg',
              status: true,
            },
            {
              id: 2,
              title: '无图影片',
              year: '2025',
              type: '电影',
              dest: '/media/Movies/NoPoster.1080p.HDR.mkv',
              status: true,
            },
          ]}
        />,
      ),
    )

    const img = screen.getByAltText('灵境行者') as HTMLImageElement
    expect(img.getAttribute('loading')).toBe('lazy')
    expect(screen.getByText('2160p')).toBeInTheDocument()
    expect(screen.getByText('DV')).toBeInTheDocument()
    expect(screen.getByText('1080p')).toBeInTheDocument()
    expect(screen.getByText('HDR')).toBeInTheDocument()

    // 图片加载失败时切到占位图（img 移除，无裂图）
    fireEvent.error(img)
    expect(screen.queryByAltText('灵境行者')).toBeNull()
  })

  it('MediaRecommendHeroWidget 默认紧凑高度且 OpsStatusStrip 展示运行态势带', () => {
    const { container } = render(
      wrapQuery(
        <>
          <OpsStatusStrip
            dl={{ download_speed: 2048, upload_speed: 1024, download_size: 0, upload_size: 0, free_space: 0 }}
            activeSubCount={12}
            totalSubCount={15}
            activeDownloadCount={3}
            failedSiteCount={2}
            cloud115IssueLabel="115 冷却中"
            storage={{ total_storage: 1000, used_storage: 500, cloud115_total: 2000, cloud115_used: 500 }}
          />
          <MediaRecommendHeroWidget
            items={[{ title: '测试电影', year: '2026', type: '电影', tmdb_id: 123, backdrop_path: '/bg.jpg' }]}
            loading={false}
            hasCustomHeight={false}
            sourcePath="recommend/tmdb_trending"
            onChangeSource={() => undefined}
          />
        </>,
      ),
    )

    expect(screen.getByLabelText('运行态势')).toBeInTheDocument()
    expect(screen.getByText('12 活跃订阅')).toBeInTheDocument()
    expect(screen.getByText('3 在途下载')).toBeInTheDocument()
    expect(screen.getByText('3 项')).toBeInTheDocument()
    expect(screen.getByText('2 站点异常 · 115 冷却中')).toBeInTheDocument()
    expect(screen.getByText('本地 50.0%')).toBeInTheDocument()
    expect(screen.getByText('115 25.0%')).toBeInTheDocument()

    const hero = container.querySelector('section.group\\/hero')
    expect(hero?.className).toContain('h-full')
    expect(hero?.className).toContain('min-h-[260px]')
  })

  it('DashboardPage 不再固定展示顶部态势带，且绝不覆盖用户已保存布局', async () => {
    // 1. 预设用户已保存的自定义顺序（storage 排第一）
    localStorage.setItem(
      'mp-neo-dashboard-grid-layout',
      JSON.stringify({
        order: ['storage', 'mediaRecommend'],
        spans: { storage: 6, mediaRecommend: 6 },
      }),
    )

    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'dashboard/downloader') return { download_speed: 1024, upload_speed: 512, download_size: 0, upload_size: 0, free_space: 0 }
      if (url === 'dashboard/storage') return { total_storage: 1000, used_storage: 400 }
      if (url === 'cloud/guard') return { state: 'healthy' }
      return []
    }) as any)

    const { container } = render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()
    expect(screen.queryByLabelText('运行态势')).toBeNull()

    await waitFor(() => {
      const headings = Array.from(container.querySelectorAll('h2')).map(el => el.textContent)
      expect(headings[0]).toBe('存储空间')
    })
  })

  it('编辑态调节「推荐媒体」卡片高度时，容器改用 flex-none 落实显式像素高度且高度把手禁用原生拖拽', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'dashboard/downloader') return { download_speed: 1024, upload_speed: 512, download_size: 0, upload_size: 0, free_space: 0 }
      if (url === 'dashboard/storage') return { total_storage: 1000, used_storage: 400 }
      if (url === 'cloud/guard') return { state: 'healthy' }
      return []
    }) as any)
    vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)

    const { container } = render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()

    // 进入编辑态
    fireEvent.click(screen.getByRole('button', { name: /自定义/ }))
    const incBtn = await screen.findByRole('button', { name: '增加 推荐媒体 高度' })
    const resizeBar = incBtn.closest('[title*="拖拽调节高度"]') as HTMLElement
    expect(resizeBar).toBeTruthy()
    expect(resizeBar.getAttribute('draggable')).toBe('false')

    // 点 + 增加高度后，推荐媒体外层 body 脱离 flex-1 改用 flex-none 并写入显式 height
    fireEvent.click(incBtn)
    const hero = container.querySelector('section.group\\/hero') as HTMLElement
    const bodyBox = hero.parentElement as HTMLElement
    expect(bodyBox.style.height).toBe('352px')
    expect(bodyBox.className).toContain('flex-none')
    expect(bodyBox.className).not.toContain('flex-1')

    // 点 - 降低高度同步更新
    fireEvent.click(screen.getByRole('button', { name: '降低 推荐媒体 高度' }))
    expect(bodyBox.style.height).toBe('320px')

    // 拖拽调节高度时，实时像素浮标挂载在 bodyBox 外部，不受 [&>*]:!h-full 拉伸影响
    fireEvent.pointerDown(resizeBar, { pointerId: 1, clientY: 200 })
    const badge = screen.getByTestId('dashboard-resize-height-badge')
    expect(badge).toBeInTheDocument()
    expect(badge.parentElement).not.toBe(bodyBox)
    expect(badge.className).toContain('pointer-events-none')
    fireEvent.pointerUp(window, { pointerId: 1 })
    expect(screen.queryByTestId('dashboard-resize-height-badge')).toBeNull()
  })

  it('高度拖拽期间卸载组件会清理 window 监听且不再触发 persistLayout，非法日期与 NaN 指标安全降级', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'dashboard/downloader') return { download_speed: 1024, upload_speed: 512, download_size: 0, upload_size: 0, free_space: 0 }
      if (url === 'dashboard/storage') return { total_storage: 1000, used_storage: 400 }
      if (url === 'cloud/guard') return { state: 'healthy' }
      return []
    }) as any)
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)

    const { unmount } = render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /自定义/ }))
    const incBtn = await screen.findByRole('button', { name: '增加 推荐媒体 高度' })
    const resizeBar = incBtn.closest('[title*="拖拽调节高度"]') as HTMLElement
    fireEvent.pointerDown(resizeBar, { pointerId: 9, clientY: 200 })

    // 拖拽途中卸载后，后续 pointerup 不应触发远端持久化
    unmount()
    fireEvent.pointerMove(window, { pointerId: 9, clientY: 260 })
    fireEvent.pointerUp(window, { pointerId: 9 })
    expect(postSpy).not.toHaveBeenCalled()

    // 验证 vip_expire 超出有效日期与 MemoryWidget NaN 守卫
    render(
      wrapQuery(
        <>
          <Cloud115Widget
            account={{ configured: true, user_name: '测试用户', total: 1000, used: 200, vip_expire: 9e15 }}
            loading={false}
          />
          <MemoryWidget
            history={[Number.NaN]}
            latest={{ memory_usage: Number.NaN, process_memory: 1024 * 1024 * 64, process_sys: 1024 * 1024 * 128 }}
          />
        </>,
      ),
    )
    expect(screen.queryByText(/Invalid Date/)).toBeNull()
    expect(screen.queryByText(/NaN/)).toBeNull()
  })

  it('冷启动与 WCAG 2.5.8：115 空态统一跳 /cloud、302 未启用收拢为单行引导卡、轮播指示点与编辑态控件热区 ≥24px', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'dashboard/downloader') return { download_speed: 0, upload_speed: 0, download_size: 0, upload_size: 0, free_space: 0 }
      if (url === 'dashboard/storage') return { total_storage: 1000, used_storage: 400 }
      if (url === 'cloud/guard') return { state: 'idle' }
      return []
    }) as any)

    const widgetsRender = render(
      wrapQuery(
        <>
          <Cloud115Widget account={{ configured: false }} loading={false} />
          <NeoWarpWidget
            loading={false}
            warp={{
              enabled: false,
              listen_port: 0,
              requests_today: 0,
              redirect_hit_rate: 0,
              preheat_hit_rate: 0,
              avg_latency_ms: 0,
              mediainfo_cached: 0,
              mediainfo_pending: 0,
              ffprobe_blocked_today: 0,
            }}
          />
          <MediaRecommendHeroWidget
            items={[
              { title: '电影 A', year: '2026', type: '电影', tmdb_id: 1, backdrop_path: '/a.jpg' },
              { title: '电影 B', year: '2026', type: '电影', tmdb_id: 2, backdrop_path: '/b.jpg' },
            ]}
            loading={false}
            sourcePath="recommend/tmdb_trending"
            onChangeSource={() => undefined}
          />
        </>,
      ),
    )

    // 1. 115 未授权空态统一跳 /cloud
    const authLink = screen.getByRole('link', { name: /扫码授权/ })
    expect(authLink).toHaveAttribute('href', '/cloud')

    // 2. 302 直链反代未启用态收拢为简洁引导卡，不铺满 0.0% 零值块
    expect(screen.getByText('302 直链反代尚未启用')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /前往配置/ })).toHaveAttribute('href', '/cloud')
    expect(screen.queryByText('0.0%')).toBeNull()

    // 3. 轮播指示点热区 >= 24x24px
    const dot1 = screen.getByRole('button', { name: '切换到第 1 条推荐' })
    expect(dot1.className).toContain('min-w-6')
    expect(dot1.className).toContain('min-h-6')

    widgetsRender.unmount()

    // 4. DashboardPage 编辑态宽度档位与高度步进按钮热区 >= 24x24px
    render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /自定义/ }))

    const incBtn = await screen.findByRole('button', { name: '增加 推荐媒体 高度' })
    const decBtn = screen.getByRole('button', { name: '降低 推荐媒体 高度' })
    expect(incBtn.className).toContain('h-6')
    expect(incBtn.className).toContain('w-6')
    expect(decBtn.className).toContain('h-6')
    expect(decBtn.className).toContain('w-6')

    const spanBtns = screen.getAllByRole('button', { name: '1/3' })
    expect(spanBtns[0].className).toContain('h-6')
    expect(spanBtns[0].className).toContain('min-w-6')
  })
})
