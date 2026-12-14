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
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { toast } from '@/design-system'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'
import DashboardPage from './DashboardPage'
import {
  AiringTodayWidget,
  Cloud115Widget,
  CpuWidget,
  MediaRecommendHeroWidget,
  MediaServerLatestWidget,
  MediaServerLibraryWidget,
  MediaStatisticWidget,
  MemoryWidget,
  NeoWarpWidget,
  NetworkWidget,
  OpsStatusStrip,
  RecentImportsWidget,
  SchedulerWidget,
  WeeklyOverviewWidget,
} from './DashboardWidgets'

function wrapQuery(ui: React.ReactNode) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return (
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>
  )
}

function mockHealthyDashboardApis() {
  return vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
    if (url === 'dashboard/downloader') {
      return { download_speed: 2048, upload_speed: 1024, download_size: 0, upload_size: 0, free_space: 0 }
    }
    if (url === 'dashboard/storage') return { total_storage: 1000, used_storage: 400 }
    if (url === 'dashboard/statistic') {
      return { movie_count: 100, tv_count: 20, episode_count: 300, user_count: 2 }
    }
    if (url === 'storage/usage/u115') {
      return { configured: true, user_name: 'Nest115', total: 2000, used: 500, has_openapi: true, has_cookie: true }
    }
    if (url === 'cloud/guard') return { state: 'healthy' }
    if (url === 'subscribe/') {
      return [
        { id: 1, name: '葬送的芙莉莲', year: '2026', type: '电视剧', state: 'R', season: 1, total_episode: 28, lack_episode: 4 },
        { id: 2, name: '已暂停剧集', year: '2025', type: '电视剧', state: 'S' },
      ]
    }
    if (url === 'subscribe/calendar') return []
    if (url === 'download/') return [{ hash: 'abc', title: 'Test', size: 100, progress: 50, state: 'downloading', dlspeed: '1M', upspeed: '0' }]
    if (url === 'site/statistic') return [{ domain: 'bad.site', success: 0, fail: 3, seconds: 1, lst_state: 0, consecutive_fails: 3 }]
    if (url === 'mediaproxy/metrics') return { enabled: false }
    if (url === 'history/transfer') return { list: [] }
    return []
  }) as any)
}

describe('Dashboard 仪表板全量功能、错误处理与无障碍规范', () => {
  beforeEach(() => {
    localStorage.clear()
    useUIStore.getState().resetBentoWidgets()
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    vi.useRealTimers()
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

  it('RecentImportsWidget 标题消歧为「整理入库记录」，支持失败行原地展开错因与直达 /history，并补齐状态图标 aria-label', () => {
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
              title: '失败影片',
              year: '2025',
              type: '电影',
              dest: '/media/Movies/Fail.1080p.HDR.mkv',
              status: false,
              errmsg: '目标目录无写入权限',
            },
          ]}
        />,
      ),
    )

    expect(screen.getByRole('heading', { name: '整理入库记录' })).toBeInTheDocument()
    const img = screen.getByAltText('灵境行者') as HTMLImageElement
    expect(img.getAttribute('loading')).toBe('lazy')
    expect(screen.getByText('2160p')).toBeInTheDocument()
    expect(screen.getByText('DV')).toBeInTheDocument()
    expect(screen.getByText('1080p')).toBeInTheDocument()
    expect(screen.getByText('HDR')).toBeInTheDocument()
    expect(screen.getByRole('img', { name: '入库成功' })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: '入库失败' })).toBeInTheDocument()

    // 图片加载失败时切到占位图（无裂图）
    fireEvent.error(img)
    expect(screen.queryByAltText('灵境行者')).toBeNull()

    // 点击失败按钮原地展开错因与 /history 跳转入口
    const failBtn = screen.getByRole('button', { name: /入库失败.*失败影片/ })
    expect(failBtn).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(failBtn)
    expect(failBtn).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('目标目录无写入权限')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /前往历史排查/ })).toHaveAttribute('href', '/history')
  })

  it('OpsStatusStrip 异常告警 >0 时直达排障入口（站点异常跳 /sites，仅 115 异常跳 /cloud）', () => {
    const r1 = render(
      wrapQuery(
        <OpsStatusStrip
          dl={{ download_speed: 2048, upload_speed: 1024, download_size: 0, upload_size: 0, free_space: 0 }}
          activeSubCount={12}
          totalSubCount={15}
          activeDownloadCount={3}
          failedSiteCount={2}
          cloud115IssueLabel="115 冷却中"
          storage={{ total_storage: 1000, used_storage: 500, cloud115_total: 2000, cloud115_used: 500 }}
        />,
      ),
    )
    expect(screen.getByText('3 项')).toBeInTheDocument()
    expect(screen.getByText('2 站点异常 · 115 冷却中')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /异常告警/ })).toHaveAttribute('href', '/sites')
    r1.unmount()

    render(
      wrapQuery(
        <OpsStatusStrip
          dl={{ download_speed: 0, upload_speed: 0, download_size: 0, upload_size: 0, free_space: 0 }}
          activeSubCount={5}
          totalSubCount={5}
          activeDownloadCount={0}
          failedSiteCount={0}
          cloud115IssueLabel="115 冷却中"
        />,
      ),
    )
    expect(screen.getByRole('link', { name: /异常告警/ })).toHaveAttribute('href', '/cloud')
  })

  it('DashboardPage 固定挂载 OpsStatusStrip、默认首屏收敛为 6 张核心卡、适配 md:grid-cols-6 且绝不覆盖已保存自定义顺序', async () => {
    mockHealthyDashboardApis()

    const firstRender = render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()
    expect(screen.getByTestId('dashboard-last-refreshed')).toBeInTheDocument()

    // 1. 固定挂载运行态势带并真实聚合订阅/下载/站点异常
    expect(screen.getByLabelText('运行态势')).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getByText('1 活跃订阅')).toBeInTheDocument()
      expect(screen.getByText('1 在途下载')).toBeInTheDocument()
      expect(screen.getByText('1 站点异常')).toBeInTheDocument()
    })

    // 2. 默认首屏收敛为 6 张核心卡且主网格含 md:grid-cols-6 平板断点
    const headings = Array.from(firstRender.container.querySelectorAll('h2')).map(el => el.textContent)
    expect(headings).toEqual(['存储空间', '媒体统计', '115 网盘', '302 直链反代', '整理入库记录', '今日播出 / 追更'])
    const mainGrid = firstRender.container.querySelector('.grid.md\\:grid-cols-6.lg\\:grid-cols-12')
    expect(mainGrid).toBeTruthy()
    firstRender.unmount()

    // 3. 预设用户已保存顺序（cloud115 排第一）不被默认顺序覆盖
    localStorage.setItem(
      'mp-neo-dashboard-grid-layout',
      JSON.stringify({
        order: ['cloud115', 'storage'],
        spans: { cloud115: 6, storage: 6 },
      }),
    )
    const secondRender = render(wrapQuery(<DashboardPage />))
    await waitFor(() => {
      const h2s = Array.from(secondRender.container.querySelectorAll('h2')).map(el => el.textContent)
      expect(h2s[0]).toBe('115 网盘')
    })
  })

  it('cloudGuardQ 不再静默吞错：接口报错时展示统一卡片错误态与重试按钮，绝不误报「尚未连接 115 网盘」', async () => {
    let failCount = 0
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'storage/usage/u115' || url === 'cloud/guard') {
        failCount += 1
        if (failCount <= 2) throw new Error('502 Bad Gateway')
        if (url === 'storage/usage/u115') {
          return { configured: true, user_name: '恢复账号', total: 2000, used: 400, has_openapi: true }
        }
        return { state: 'healthy' }
      }
      if (url === 'dashboard/storage') throw new Error('磁盘查询超时')
      if (url === 'dashboard/downloader') return { download_speed: 0, upload_speed: 0, download_size: 0, upload_size: 0, free_space: 0 }
      return []
    }) as any)

    render(wrapQuery(<DashboardPage />))

    expect(await screen.findByText('115 网盘状态加载失败')).toBeInTheDocument()
    expect(screen.queryByText('尚未连接 115 网盘')).toBeNull()
    expect(screen.getByText('存储空间加载失败')).toBeInTheDocument()

    // 点击 115 卡片的重试按钮后恢复正常展示
    const retryButtons = screen.getAllByRole('button', { name: /重试/ })
    fireEvent.click(retryButtons[1])
    expect(await screen.findByText('恢复账号')).toBeInTheDocument()
  })

  it('Cloud115Widget 展示 429 冷却倒计时与「前往云盘处理」入口，且双通道带清晰 title 释义', () => {
    const futureIso = new Date(Date.now() + 125_000).toISOString()
    render(
      wrapQuery(
        <Cloud115Widget
          loading={false}
          account={{
            configured: true,
            user_name: '测试账号',
            total: 1000,
            used: 300,
            has_openapi: true,
            has_cookie: true,
          }}
          guard={{
            state: 'cooldown',
            tripped: true,
            reason: '触发 429 频率限制',
            cooldown_end: futureIso,
          }}
        />,
      ),
    )

    expect(screen.getByText('触发 429 频率限制')).toBeInTheDocument()
    expect(screen.getByTestId('cloud115-cooldown-countdown').textContent).toMatch(/剩余\s+02:0[45]/)
    expect(screen.getByRole('link', { name: /前往云盘处理/ })).toHaveAttribute('href', '/cloud')
    const dualBadge = screen.getByText('双通道')
    expect(dualBadge.getAttribute('title')).toContain('OpenAPI')
  })

  it('AiringTodayWidget 合并今日播出集号、展示隐私脱敏类名并在无排期时展示活跃订阅追更摘要', () => {
    const today = new Date()
    const todayKey = `${today.getFullYear()}-${String(today.getMonth() + 1).padStart(2, '0')}-${String(today.getDate()).padStart(2, '0')}`

    const { container } = render(
      wrapQuery(
        <AiringTodayWidget
          loading={false}
          calendarItems={[
            {
              subscribe_id: 10,
              name: '药屋少女的呢喃',
              season: 2,
              poster: '/poster.jpg',
              state: 'R',
              episodes: [
                { date: todayKey, season: 2, episode: 5, name: '月下独酌' },
                { date: todayKey, season: 2, episode: 6, name: '第 6 集' },
              ],
            },
          ]}
        />,
      ),
    )

    expect(screen.getByRole('heading', { name: '今日播出 / 追更' })).toBeInTheDocument()
    expect(screen.getByText('今日 1')).toBeInTheDocument()
    expect(screen.getByText('S02E05-E06')).toBeInTheDocument()
    expect(screen.getByText('月下独酌')).toBeInTheDocument()
    expect(container.querySelector('.mp-privacy')).toBeTruthy()
    expect(container.querySelector('.mp-privacy-media')).toBeTruthy()
  })

  it('编辑态：支持高危操作 Undo 撤销、Esc 退出编辑、persistLayout 失败弹出 warning toast、触控热区与触屏隐藏拖高柄', async () => {
    mockHealthyDashboardApis()
    const postSpy = vi.spyOn(api, 'post').mockRejectedValue(new Error('网络不可达'))
    const warnSpy = vi.spyOn(toast, 'warning')

    const { container } = render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()

    // 进入编辑态
    fireEvent.click(screen.getByRole('button', { name: /自定义/ }))
    const incBtn = await screen.findByRole('button', { name: '增加 115 网盘 高度' })
    const resizeBar = incBtn.closest('[title*="拖拽调节高度"]') as HTMLElement
    expect(resizeBar).toBeTruthy()
    expect(resizeBar.getAttribute('draggable')).toBe('false')
    expect(resizeBar.className).toContain('[@media(pointer:coarse)]:hidden')
    expect(incBtn.className).toContain('mp-touch-target')
    expect(incBtn.className).toContain('focus-visible:outline-2')

    // 步进增高并验证 body 落实显式高度
    fireEvent.click(incBtn)
    const resetHeightBtn = await screen.findByRole('button', { name: '恢复 115 网盘 自动高度' })
    expect(resetHeightBtn.textContent).toBe('352px')

    // 远端持久化失败时弹出 warning toast（不再静默吞错）
    await waitFor(
      () => {
        expect(postSpy).toHaveBeenCalled()
        expect(warnSpy).toHaveBeenCalledWith('布局云端同步失败，已暂存本地', '网络不可达')
      },
      { timeout: 1500 },
    )

    // 点击「运维监控」预设后弹出撤销 toast，点击「撤销」一键回滚回 6 张默认卡
    fireEvent.click(screen.getByRole('button', { name: '运维监控' }))
    expect(await screen.findByTestId('dashboard-undo-toast')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'CPU 占用' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '撤销' }))
    await waitFor(() => {
      expect(screen.queryByRole('heading', { name: 'CPU 占用' })).toBeNull()
      const h2s = Array.from(container.querySelectorAll('h2')).map(el => el.textContent)
      expect(h2s).toContain('115 网盘')
      expect(h2s).toContain('今日播出 / 追更')
    })

    // 按 Esc 退出编辑态
    fireEvent.keyDown(window, { key: 'Escape' })
    await waitFor(() => {
      expect(screen.queryByText('布局预设')).toBeNull()
    })
  })

  it('高度拖拽期间卸载组件会清理 window 监听且不再触发 persistLayout，非法日期与 NaN 指标安全降级', async () => {
    mockHealthyDashboardApis()
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)

    const { unmount } = render(wrapQuery(<DashboardPage />))
    expect(await screen.findByRole('heading', { name: '仪表板' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /自定义/ }))
    const incBtn = await screen.findByRole('button', { name: '增加 115 网盘 高度' })
    const resizeBar = incBtn.closest('[title*="拖拽调节高度"]') as HTMLElement
    fireEvent.pointerDown(resizeBar, { pointerId: 9, clientY: 200 })

    // 拖拽实时浮标在内容容器外部
    expect(screen.getByTestId('dashboard-resize-height-badge')).toBeInTheDocument()

    unmount()
    fireEvent.pointerMove(window, { pointerId: 9, clientY: 260 })
    fireEvent.pointerUp(window, { pointerId: 9 })
    expect(postSpy).not.toHaveBeenCalled()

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

  it('SchedulerWidget 支持 Set 并发运行态并在任务运行中禁用对应触发按钮防止重入', () => {
    const onTrigger = vi.fn()
    render(
      wrapQuery(
        <SchedulerWidget
          loading={false}
          runningJobIds={new Set(['job-a'])}
          jobs={[
            { id: 'job-a', name: '订阅刷新', status: 'waiting' },
            { id: 'job-b', name: '站点签到', status: 'waiting' },
          ]}
          onTrigger={onTrigger}
        />,
      ),
    )

    const btnA = screen.getByRole('button', { name: '立即执行 订阅刷新' })
    const btnB = screen.getByRole('button', { name: '立即执行 站点签到' })
    expect(btnA).toBeDisabled()
    expect(btnB).not.toBeDisabled()

    fireEvent.click(btnA)
    fireEvent.click(btnB)
    expect(onTrigger).toHaveBeenCalledTimes(1)
    expect(onTrigger).toHaveBeenCalledWith('job-b')
  })

  it('MediaRecommendHeroWidget 单一语义 Link、焦点可达翻页箭与 prefers-reduced-motion 关闭自动轮播', () => {
    vi.useFakeTimers()
    vi.spyOn(window, 'matchMedia').mockImplementation(
      (query: string) =>
        ({
          matches: query === '(prefers-reduced-motion: reduce)',
          media: query,
          onchange: null,
          addEventListener: vi.fn(),
          removeEventListener: vi.fn(),
          addListener: vi.fn(),
          removeListener: vi.fn(),
          dispatchEvent: vi.fn(),
        }) as unknown as MediaQueryList,
    )

    const { container } = render(
      wrapQuery(
        <MediaRecommendHeroWidget
          items={[
            { title: '电影 A', year: '2026', type: '电影', tmdb_id: 1, backdrop_path: '/a.jpg' },
            { title: '电影 B', year: '2026', type: '电影', tmdb_id: 2, backdrop_path: '/b.jpg' },
          ]}
          loading={false}
          sourcePath="recommend/tmdb_trending"
          onChangeSource={() => undefined}
        />,
      ),
    )

    // 单一语义主链接 + 无 outline-none
    const detailLinks = screen.getAllByRole('link', { name: /查看 .* 详情/ })
    expect(detailLinks).toHaveLength(1)
    expect(container.innerHTML).not.toContain('outline-none')

    // 翻页箭支持键盘 focus-visible 显现
    const prevBtn = screen.getByRole('button', { name: '上一条推荐' })
    const nextBtn = screen.getByRole('button', { name: '下一条推荐' })
    expect(prevBtn.className).toContain('focus-visible:opacity-100')
    expect(nextBtn.className).toContain('focus-visible:opacity-100')

    // prefers-reduced-motion 下经过 16 秒不自动轮播
    act(() => {
      vi.advanceTimersByTime(16_000)
    })
    expect(screen.getByRole('heading', { name: '电影 A' })).toBeInTheDocument()
  })

  it('P2 诚实化与反套娃：CPU 真实采样窗口、4 张监控图 role=img、Library 中性徽标、Latest 隐私脱敏、NeoWarp 无框 Well 与术语释义', () => {
    const { container } = render(
      wrapQuery(
        <>
          <CpuWidget history={[10, 20, 30]} />
          <MemoryWidget history={[30, 40]} latest={{ memory_usage: 40, process_memory: 1024 ** 2 * 100 }} />
          <NetworkWidget upHistory={[1024, 2048]} downHistory={[4096, 8192]} />
          <WeeklyOverviewWidget counts={[1, 2, 3, 4, 5, 6, 7]} loading={false} />
          <MediaServerLibraryWidget
            loading={false}
            items={[{ id: '1', name: '电影库', server: 'EmbyHome', item_count: 120, image: '/cover.jpg' }]}
          />
          <MediaServerLatestWidget
            loading={false}
            items={[
              { id: 'a', title: '剧集 A', server: 'EmbyA', type: 'tv' },
              { id: 'b', title: '电影 B', server: 'EmbyB', type: 'movie' },
            ]}
          />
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
          <NeoWarpWidget
            loading={false}
            warp={{
              enabled: true,
              listen_port: 8097,
              requests_today: 50,
              redirect_hit_rate: 0.9,
              preheat_hit_rate: 0.7,
              avg_latency_ms: 12,
              mediainfo_cached: 88,
              mediainfo_pending: 3,
              ffprobe_blocked_today: 9,
            }}
          />
        </>,
      ),
    )

    // 1. CPU 诚实采样窗口标注，不再出现误导性的 1m/5m/15m
    expect(screen.getByText('近 12s')).toBeInTheDocument()
    expect(screen.getByText('近 40s')).toBeInTheDocument()
    expect(screen.getByText('近 2m')).toBeInTheDocument()
    expect(screen.queryByText('1m')).toBeNull()
    expect(screen.queryByText('5m')).toBeNull()
    expect(screen.queryByText('15m')).toBeNull()

    // 2. 4 张监控图表全部补齐 role="img" + 摘要 aria-label
    expect(screen.getByRole('img', { name: /CPU 占用趋势图/ })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: /内存占用趋势图/ })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: /网络流量趋势图/ })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: /近 7 天入库趋势图/ })).toBeInTheDocument()

    // 3. LibraryCoverTile 移除 45° 紫色折角，改为水平中性徽标
    const countBadge = screen.getByLabelText('数量 120')
    expect(countBadge.className).not.toContain('rotate-45')
    expect(container.innerHTML).not.toContain('clip-path')

    // 4. MediaServerLatestWidget 命名消歧为「媒体库最近新增」且多服务器分组标题含 mp-privacy
    expect(screen.getByRole('heading', { name: '媒体库最近新增' })).toBeInTheDocument()
    const serverLabels = screen.getAllByText('EmbyA')
    expect(serverLabels.some(el => el.className.includes('mp-privacy'))).toBe(true)

    // 5. NeoWarp 未启用态改用无框 Well (mp-well)，启用态术语带 title 释义
    const inactiveHeading = screen.getByText('302 直链反代尚未启用')
    const wellBox = inactiveHeading.closest('.mp-well')
    expect(wellBox).toBeTruthy()
    expect(screen.getByText(/拦截探针 9/).getAttribute('title')).toContain('ffprobe')
    expect(screen.getByText(/待补全 3/).getAttribute('title')).toContain('MediaInfo')

    // 6. 清理卡片内部残留 lg:col-span-* 与硬编码暗色 rgba 底值
    expect(container.innerHTML).not.toContain('lg:col-span-')
    expect(container.innerHTML).not.toContain('rgba(6,10,17,0.64)')
    expect(container.innerHTML).not.toContain('rgba(12,15,24,0.88)')
  })
})
