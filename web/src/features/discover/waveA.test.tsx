import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'

// Node 22+ 试验性 localStorage 缺少标准方法时，在模块导入前补全内存实现供 Zustand persist 使用
vi.hoisted(() => {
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
})

import { act, cleanup, render, screen, fireEvent, waitFor } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { HEADER_TAB_SLOT_ID } from '@/design-system'
import { AppShell } from '@/app/AppShell'
import { AppErrorBoundary } from '@/app/RouteErrorBoundary'
import { ShortcutModalsHost, type ActiveShortcutModal } from '@/app/ShortcutModals'
import { NetTestModal, CacheManagerModal } from '@/app/NetTestAndCacheModals'
import LoginPage from '@/features/auth/LoginPage'
import {
  CpuWidget,
  MediaRecommendHeroWidget,
  MediaServerLibraryWidget,
  NeoWarpWidget,
  PlayingWidget,
  QuickActionsWidget,
  StorageWidget,
} from '@/features/dashboard/DashboardWidgets'
import SetupWizardPage from '@/features/setup/SetupWizardPage'
import DiscoverPage from './DiscoverPage'
import MediaBrowsePage from './MediaBrowsePage'
import { MediaSourceBadge } from './MediaSourceBadge'
import RecommendPage, { RECOMMEND_SHELVES } from './RecommendPage'
import { MediaCard, buildSubscribedMediaKeySet, isMediaInSubscribedSet } from './MediaCard'
import { useUIStore } from '@/stores/uiStore'
import { api } from '@/lib/api/client'

vi.mock('@/lib/api/client', () => ({
  ApiError: class ApiError extends Error {
    status: number
    payload: unknown
    constructor(message: string, status: number, payload?: unknown) {
      super(message)
      this.status = status
      this.payload = payload
    }
  },
  api: {
    get: vi.fn(async (path: string) => {
      if (path.includes('logging/scopes')) return { scopes: [] }
      if (path.includes('notification')) return []
      if (path.includes('auth/providers')) return []
      return []
    }),
    post: vi.fn(async () => ({ success: true })),
    postForm: vi.fn(async () => ({})),
    delete: vi.fn(async () => ({ success: true })),
  },
}))

const mockedGet = vi.mocked(api.get)
const mockedPost = vi.mocked(api.post)
const mockedDelete = vi.mocked(api.delete)

function createClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
}

function resetDefaultApiMocks() {
  mockedGet.mockReset()
  mockedPost.mockReset()
  mockedDelete.mockReset()
  mockedGet.mockImplementation(async (path: string) => {
    if (path.includes('logging/scopes')) return { scopes: [] }
    if (path.includes('notification')) return []
    if (path.includes('auth/providers')) return []
    return []
  })
  mockedPost.mockImplementation(async () => ({ success: true }))
  mockedDelete.mockImplementation(async () => ({ success: true }))
}

describe('Wave A 壳层、外观抽屉、登录页与媒体卡片复刻验证', () => {
  beforeEach(() => {
    localStorage.clear()
    resetDefaultApiMocks()
    useUIStore.setState({
      theme: 'dark',
      themePreference: 'dark',
      accentColor: '#8B7CF6',
      navLayout: 'vertical',
      sidebarCollapsed: false,
      contentWidth: 'standard',
      customizerOpen: false,
    })
  })

  afterEach(() => {
    cleanup()
    const styleEl = document.getElementById('mp-custom-css')
    if (styleEl) styleEl.remove()
  })

  it('AppShell 渲染 5 个导航分组与顶栏 HeaderTab 挂载槽，且支持打开 ThemeCustomizer 切换外观与 uiMode 生效', async () => {
    const qc = createClient()
    const { container } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<AppShell />}>
              <Route index element={<div>测试内容</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 校验 5 组核心路由导航文案存在
    expect(screen.getAllByText('仪表板').length).toBeGreaterThan(0)
    expect(screen.getAllByText('搜索结果').length).toBeGreaterThan(0)
    expect(screen.getAllByText('推荐').length).toBeGreaterThan(0)
    expect(screen.getAllByText('探索').length).toBeGreaterThan(0)
    expect(screen.getByText('电影')).toBeInTheDocument()
    expect(screen.getByText('电视剧')).toBeInTheDocument()
    expect(screen.getByText('工作流')).toBeInTheDocument()
    expect(screen.getByText('下载管理')).toBeInTheDocument()
    expect(screen.getByText('媒体整理')).toBeInTheDocument()
    expect(screen.getByText('文件管理')).toBeInTheDocument()
    expect(screen.getByText('云盘与 STRM')).toBeInTheDocument()
    expect(screen.getByText('插件')).toBeInTheDocument()
    expect(screen.getByText('站点')).toBeInTheDocument()
    expect(screen.getByText('设定')).toBeInTheDocument()
    expect(screen.getByText('日志')).toBeInTheDocument()

    // 校验顶栏第二行 HeaderTab 挂载槽存在且无 Tab 时默认不占高度
    const slot = container.querySelector(`#${HEADER_TAB_SLOT_ID}`)
    expect(slot).not.toBeNull()
    expect(slot?.getAttribute('data-has-tabs')).toBeNull()

    // 打开右侧外观抽屉并验证 4 组可视化控制项
    act(() => {
      useUIStore.getState().setCustomizerOpen(true)
    })
    expect(await screen.findByRole('dialog', { name: '外观与布局' })).toBeInTheDocument()
    expect(screen.getByText('色彩模式')).toBeInTheDocument()
    expect(screen.getByText('强调色')).toBeInTheDocument()
    expect(screen.getByText('桌面导航布局')).toBeInTheDocument()
    expect(screen.getByText('页面内容宽度')).toBeInTheDocument()

    // 切换水平导航与宽屏宽度
    fireEvent.click(screen.getByText('顶部水平'))
    expect(useUIStore.getState().navLayout).toBe('horizontal')
    fireEvent.click(screen.getByText('宽屏'))
    expect(useUIStore.getState().contentWidth).toBe('wide')

    // 校验 AppShell 写入默认 uiMode 到 documentElement，且 localStorage 预置 mobile 模式时生效
    expect(document.documentElement.dataset.uiMode).toBe('auto')
  })

  it('AppShell 在 uiMode=mobile 与自定义 CSS 预置下真实驱动布局与 <style id="mp-custom-css"> 注入', async () => {
    localStorage.setItem('mp-neo-ui-mode', 'mobile')
    localStorage.setItem('mp-neo-custom-css', '.mp-demo-rule { color: rgb(1, 2, 3); }')

    render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<AppShell />}>
              <Route index element={<div>移动布局测试</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(document.documentElement.dataset.uiMode).toBe('mobile')
    expect(screen.getByLabelText('移动端主导航')).toBeInTheDocument()
    await waitFor(() => {
      const styleEl = document.getElementById('mp-custom-css')
      expect(styleEl).not.toBeNull()
      expect(styleEl?.textContent).toContain('.mp-demo-rule')
    })
  })

  it('LoginPage 渲染建筑感工作台与密码显隐切换', () => {
    const qc = createClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/login']}>
          <LoginPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(screen.getByText('MOVIEPILOT')).toBeInTheDocument()
    expect(screen.getByText('NEO')).toBeInTheDocument()
    expect(screen.getByLabelText('账号')).toBeInTheDocument()
    const pwdInput = screen.getByLabelText('密码') as HTMLInputElement
    expect(pwdInput.type).toBe('password')

    fireEvent.click(screen.getByRole('button', { name: '显示密码' }))
    expect(pwdInput.type).toBe('text')
    expect(screen.getByText('保持登录')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '登录' })).toBeInTheDocument()
  })

  it('MediaCard 常态渲染品牌角标，Hover 展示全幅遮罩与搜索/订阅按钮，支持 IntersectionObserver 自动入库检测', async () => {
    const onSubscribe = vi.fn()
    const onSearch = vi.fn()
    const item = {
      source: 'tmdb',
      type: '电视剧',
      title: '葬送的芙莉莲',
      year: '2023',
      tmdb_id: 209867,
      vote_average: 8.9,
      genres: ['动画', '奇幻'],
      poster_path: 'https://image.tmdb.org/t/p/w500/example.jpg',
    }

    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'mediaserver/exists') {
        return { item: { id: 'emby-frieren', server: 'Emby' } }
      }
      return []
    })

    // 模拟 IntersectionObserver 立即触发进入视口
    const originalIO = globalThis.IntersectionObserver
    class MockIO {
      cb: IntersectionObserverCallback
      constructor(cb: IntersectionObserverCallback) {
        this.cb = cb
      }
      observe(target: Element) {
        this.cb([{ isIntersecting: true, target } as IntersectionObserverEntry], this as unknown as IntersectionObserver)
      }
      disconnect() {}
      unobserve() {}
      takeRecords() {
        return []
      }
    }
    Object.defineProperty(globalThis, 'IntersectionObserver', {
      configurable: true,
      value: MockIO,
    })

    try {
      const subSet = buildSubscribedMediaKeySet([
        { id: 1, name: '葬送的芙莉莲', year: '2023', type: '电视剧', tmdbid: 209867, state: 'R' },
      ])
      expect(isMediaInSubscribedSet(item, subSet)).toBe(true)

      const { container } = render(
        <QueryClientProvider client={createClient()}>
          <MemoryRouter>
            <MediaCard item={item} subscribed onSubscribe={onSubscribe} onSearch={onSearch} />
          </MemoryRouter>
        </QueryClientProvider>,
      )

      // 常态：显示类型微胶囊与金星评分（角标收敛为最多 2 个），且卡片为原生 <a href> 链接
      const detailLink = screen.getByRole('link', { name: '葬送的芙莉莲' })
      expect(detailLink.getAttribute('href')).toBe('/media/tmdb%3A209867?type=%E7%94%B5%E8%A7%86%E5%89%A7')
      expect(screen.getByText('剧集')).toBeInTheDocument()
      expect(screen.getByText('8.9')).toBeInTheDocument()

      // IntersectionObserver 触发 mediaserver/exists 查询后自动亮绿勾
      await waitFor(() => {
        expect(mockedGet).toHaveBeenCalledWith('mediaserver/exists', expect.objectContaining({ tmdbid: 209867 }))
      })
      expect(await screen.findByTitle('已入库')).toBeInTheDocument()

      // Hover 展开全幅渐变详情遮罩
      fireEvent.mouseEnter(container.firstElementChild!)
      expect(screen.getByText('葬送的芙莉莲')).toBeInTheDocument()
      expect(screen.getByText('动画 · 奇幻')).toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: '搜索 葬送的芙莉莲' }))
      expect(onSearch).toHaveBeenCalledTimes(1)

      fireEvent.click(screen.getByRole('button', { name: '已订阅 葬送的芙莉莲' }))
      expect(onSubscribe).toHaveBeenCalledTimes(1)
    } finally {
      Object.defineProperty(globalThis, 'IntersectionObserver', {
        configurable: true,
        value: originalIO,
      })
    }
  })

  it('ShortcutModals 覆盖网络测试、缓存管理应用内二次确认、系统健康双 Tab 模块自检、名称识别双栏与整理预览、6 分区词表及规则测试动态下拉', async () => {
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'system/nettest/targets') {
        return {
          success: true,
          data: [{ id: 'tmdb', name: 'TMDB API', url: 'https://api.themoviedb.org/3', category: 'metadata', proxy: true }],
        }
      }
      if (path === 'system/nettest') {
        return { success: true, data: { ok: true, status_code: 200, latency_ms: 142, message: '连接成功' } }
      }
      if (path === 'system/cache/stats') {
        return { success: true, data: { size: 128, capacity: 1024, hits: 90, misses: 10, hit_rate: 90, last_search_count: 24, calendar_count: 7 } }
      }
      if (path === 'dashboard/system') {
        return {
          app: 'MoviePilot NEO',
          version: '2.0.0',
          go_version: 'go1.24.0',
          os: 'linux',
          arch: 'arm64',
          goroutines: 42,
          num_cpu: 4,
          mem_alloc_bytes: 32 * 1024 * 1024,
        }
      }
      if (path === 'system/health/cloud115') {
        return { success: true, data: { enabled: true, state: 'NORMAL', consecutive_errors: 0 } }
      }
      if (path === 'system/modulelist') {
        return {
          success: true,
          data: {
            modules: [
              { id: 'downloader', name: '下载器模块', description: '检查下载器连通性' },
              { id: 'mediaserver', name: '媒体服务器模块', description: '检查 Emby/Jellyfin 连通性' },
            ],
          },
        }
      }
      if (path.startsWith('system/moduletest/')) {
        return { success: true, data: { ok: true, latency_ms: 35, message: '正常' } }
      }
      if (path === 'media/recognize') {
        return {
          success: true,
          meta_info: {
            title: '葬送的芙莉莲',
            year: '2023',
            type: '电视剧',
            season_episode: 'S01 E01',
            resource_pix: '1080p',
            dialect: 'anime',
            overall_confidence: 0.96,
            dv_profile: 'P8.1',
            apply_words: ['Frieren => 葬送的芙莉莲'],
          },
          media_info: {
            source: 'tmdb',
            type: '电视剧',
            title: '葬送的芙莉莲',
            year: '2023',
            tmdb_id: 209867,
            vote_average: 8.9,
            overview: '打倒魔王之后的故事。',
          },
        }
      }
      if (path === 'transfer/name') {
        return {
          success: true,
          data: { name: '动漫/葬送的芙莉莲 (2023)/Season 1/葬送的芙莉莲 - S01E01.mkv' },
        }
      }
      if (path.startsWith('system/setting/StructuredFilterProfiles')) {
        return {
          success: true,
          data: { value: [{ name: '动漫 1080p 优选', media_type: '电视剧' }, { name: '4K HDR 电影', media_type: '电影' }] },
        }
      }
      if (path.startsWith('system/setting/')) {
        return { success: true, data: { value: ['DemoRule => 测试'] } }
      }
      return []
    })
    mockedDelete.mockResolvedValue({ success: true, data: { removed: 42, prefix: 'search' } })

    const qc = createClient()

    // 1) 网络测试弹窗（打开即自动拉目标并逐项测活，支持一键全测）
    const r1 = render(
      <QueryClientProvider client={qc}>
        <NetTestModal open onOpenChange={() => {}} />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('TMDB API')).toBeInTheDocument()
    await waitFor(() => {
      expect(mockedGet).toHaveBeenCalledWith(
        'system/nettest',
        expect.objectContaining({ target_id: 'tmdb' }),
        expect.anything(),
      )
    })
    expect(await screen.findByText('142 ms')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /一键全测/ })).toBeInTheDocument()
    r1.unmount()

    // 2) 缓存管理弹窗（应用内二次确认 + DELETE system/cache/clear?prefix=search）
    const r2 = render(
      <QueryClientProvider client={qc}>
        <CacheManagerModal open onOpenChange={() => {}} />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('128 / 1024')).toBeInTheDocument()
    expect(screen.getByText('搜索缓存')).toBeInTheDocument()
    const clearButtons = screen.getAllByRole('button', { name: /^清理$/ })
    // 索引 1 为「搜索缓存」分区清理按钮
    fireEvent.click(clearButtons[1])
    fireEvent.click(await screen.findByRole('button', { name: /确认清理/ }))
    await waitFor(() => {
      expect(mockedDelete).toHaveBeenCalledWith('system/cache/clear', { params: { prefix: 'search' } })
    })
    r2.unmount()

    // 3) 名称识别双栏 + 默认叠加全局词表（空输入不冗余传 @global）+ NeoLex v2 + 整理命名预览
    let current: ActiveShortcutModal = 'recognize'
    const onChange = vi.fn((next: ActiveShortcutModal) => {
      current = next
    })
    const r3 = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ShortcutModalsHost activeModal={current} onClose={() => {}} onSelectModal={onChange} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const titleInput = await screen.findByLabelText('标题 / 文件名')
    fireEvent.change(titleInput, { target: { value: '[ANi] Frieren - 01 [1080P][DV].mkv' } })
    fireEvent.click(screen.getByRole('button', { name: /开始识别/ }))

    await waitFor(() => {
      expect(mockedGet).toHaveBeenCalledWith(
        'media/recognize',
        expect.objectContaining({
          title: '[ANi] Frieren - 01 [1080P][DV].mkv',
        }),
      )
      const lastRecCall = mockedGet.mock.calls.filter(c => c[0] === 'media/recognize').at(-1)
      expect((lastRecCall?.[1] as Record<string, unknown> | undefined)?.custom_words).toBeUndefined()
      expect(mockedGet).toHaveBeenCalledWith(
        'transfer/name',
        expect.objectContaining({ filename: '[ANi] Frieren - 01 [1080P][DV].mkv' }),
      )
    })
    expect((await screen.findAllByText(/P8\.1/)).length).toBeGreaterThan(0)
    expect(screen.getByText('Frieren => 葬送的芙莉莲')).toBeInTheDocument()
    expect(
      await screen.findByText('动漫/葬送的芙莉莲 (2023)/Season 1/葬送的芙莉莲 - S01E01.mkv'),
    ).toBeInTheDocument()
    r3.unmount()

    // 4) 系统健康双 Tab（Tab 1 Go 运行时 + 115 CloudGuard；Tab 2 模块自检）
    const r4 = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ShortcutModalsHost activeModal="health:modules" onClose={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByText('下载器模块')).toBeInTheDocument()
    expect(screen.getByText('媒体服务器模块')).toBeInTheDocument()
    await waitFor(() => {
      expect(mockedGet).toHaveBeenCalledWith('system/moduletest/downloader')
    })
    r4.unmount()

    // 5) 自定义词表 6 大分区 Tab
    const r5 = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ShortcutModalsHost activeModal="words" onClose={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByText('识别词')).toBeInTheDocument()
    expect(screen.getByText('制作组')).toBeInTheDocument()
    expect(screen.getByText('占位符')).toBeInTheDocument()
    expect(screen.getByText('变体规则')).toBeInTheDocument()
    expect(screen.getByText('整理屏蔽')).toBeInTheDocument()
    expect(screen.getByText('远程同步')).toBeInTheDocument()
    r5.unmount()

    // 6) 规则测试拉取 StructuredFilterProfiles 动态下拉
    const r6 = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ShortcutModalsHost activeModal="ruletest" onClose={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await waitFor(() => {
      expect(mockedGet).toHaveBeenCalledWith('system/setting/StructuredFilterProfiles')
    })
    r6.unmount()
  })

  it('DashboardWidgets 呈现 CPU 1m/5m/15m 均值、LibraryCard 4 图拼贴与 45° 斜角折角、NeoWarp/Storage 115 保留卡及快捷工具直达弹窗', () => {
    const openSpy = vi.fn()
    const handler = (e: Event) => openSpy((e as CustomEvent).detail)
    window.addEventListener('mp:open-shortcut', handler)

    try {
      render(
        <MemoryRouter>
          <div>
            <CpuWidget history={[8, 12, 16, 14, 18, 22]} />
            <MediaServerLibraryWidget
              loading={false}
              items={[
                {
                  id: 'lib-1',
                  name: '动画番剧',
                  server: 'Emby',
                  item_count: 356,
                  image_list: ['/a.jpg', '/b.jpg', '/c.jpg', '/d.jpg'],
                },
              ]}
            />
            <NeoWarpWidget
              loading={false}
              warp={{
                enabled: true,
                listen_port: 8097,
                requests_today: 120,
                redirect_hit_rate: 0.8,
                preheat_hit_rate: 0.65,
                avg_latency_ms: 18,
                mediainfo_cached: 48,
                mediainfo_pending: 2,
                ffprobe_blocked_today: 15,
              }}
            />
            <StorageWidget
              loading={false}
              storage={{
                used_storage: 50 * 1024 ** 3,
                total_storage: 100 * 1024 ** 3,
                cloud115_used: 200 * 1024 ** 3,
                cloud115_total: 1000 * 1024 ** 3,
              }}
            />
            <QuickActionsWidget onOpenLogs={() => {}} />
          </div>
        </MemoryRouter>,
      )

      // CPU 滑动采样窗口均值（近 12s / 近 40s / 近 2m）
      expect(screen.getByText('近 12s')).toBeInTheDocument()
      expect(screen.getByText('近 40s')).toBeInTheDocument()
      expect(screen.getByText('近 2m')).toBeInTheDocument()

      // LibraryCard 4 图拼贴 + 右上角 45° 斜角数量折角
      expect(screen.getByText('动画番剧')).toBeInTheDocument()
      expect(screen.getByLabelText('数量 356')).toBeInTheDocument()

      // 新版独有 Neo-Warp 302 与 115 云盘容量进度条保留
      expect(screen.getByText('302 直链反代')).toBeInTheDocument()
      expect(screen.getByText('115 云盘')).toBeInTheDocument()

      // 快捷工具点击直达对应 ShortcutModal
      fireEvent.click(screen.getByRole('button', { name: /网络测试/ }))
      fireEvent.click(screen.getByRole('button', { name: /缓存管理/ }))
      fireEvent.click(screen.getByRole('button', { name: /模块自检/ }))
      expect(openSpy).toHaveBeenNthCalledWith(1, 'nettest')
      expect(openSpy).toHaveBeenNthCalledWith(2, 'cache')
      expect(openSpy).toHaveBeenNthCalledWith(3, 'health:modules')
    } finally {
      window.removeEventListener('mp:open-shortcut', handler)
    }
  })

  it('DiscoverPage 复刻 4 大源全维度筛选（TMDB/豆瓣6维/Bangumi双模今日标/AniList7维）', async () => {
    mockedGet.mockResolvedValue([])
    render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/discover']}>
          <DiscoverPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // TMDB 专属：切到电视剧 + 首播时间排序，验证流媒体平台、包含未上映、剔除短剧、最低评分数
    expect(screen.getByLabelText('最低评分数')).toBeInTheDocument()
    // 默认收起高维筛选：折叠区不可交互，展开按钮显示「筛选」
    const toggle = screen.getByRole('button', { name: /^筛选/ })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('button', { name: '科幻' })).not.toBeInTheDocument()
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    fireEvent.click(screen.getByRole('button', { name: '科幻' }))
    // 收起后以摘要胶囊展示已激活筛选，可逐个移除
    fireEvent.click(toggle)
    expect(screen.getByRole('button', { name: '筛选 (1)' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '移除筛选：风格：科幻' }))
    expect(screen.getByRole('button', { name: /^筛选/ })).toHaveTextContent(/^筛选$/)
    fireEvent.click(screen.getByRole('button', { name: /^筛选/ }))

    fireEvent.click(screen.getByRole('button', { name: '电视剧' }))
    expect(await screen.findByText('剔除短剧')).toBeInTheDocument()
    expect(screen.getByText('平台')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Netflix' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '首播时间' }))
    expect(await screen.findByText('包含未上映')).toBeInTheDocument()

    // 切换到豆瓣：6 维筛选 + 剔除短剧
    fireEvent.click(screen.getByRole('tab', { name: '豆瓣' }))
    expect(await screen.findByText('华语')).toBeInTheDocument()
    expect(screen.getByText('剔除短剧')).toBeInTheDocument()

    // 切换到 Bangumi：索引筛选 + 每日放送双模（带今日标）
    fireEvent.click(screen.getByRole('tab', { name: 'Bangumi' }))
    const dailyBtn = await screen.findByRole('button', { name: /每日放送/ })
    fireEvent.click(dailyBtn)
    expect(await screen.findByText('今日')).toBeInTheDocument()

    // 切换到 AniList：7 维筛选（排序/格式/风格/季度/年份/状态/国家）
    fireEvent.click(screen.getByRole('tab', { name: 'AniList' }))
    expect(await screen.findByText('季度')).toBeInTheDocument()
    expect(screen.getByText('状态')).toBeInTheDocument()
    expect(screen.getByText('国家')).toBeInTheDocument()
  })

  it('RecommendPage 补齐全部 15 个内置横滑榜单、/browse 跳转链接，以及自定义弹窗全选/全不选并持久化 /user/config/Recommend', async () => {
    expect(RECOMMEND_SHELVES).toHaveLength(15)

    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'user/config/Recommend') return { success: true, data: { value: null } }
      if (path === 'recommend/source') return []
      if (path === 'subscribe/') return []
      return [
        {
          source: 'tmdb',
          type: '电影',
          title: '星际穿越',
          year: '2014',
          tmdb_id: 157336,
          poster_path: '/interstellar.jpg',
        },
      ]
    })

    render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/recommend']}>
          <RecommendPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 验证 15 个榜单全部渲染，且「更多」均指向 /browse/{apipath}?title=...
    expect(await screen.findByText('流行趋势')).toBeInTheDocument()
    expect(screen.getByText('豆瓣全球剧集榜')).toBeInTheDocument()
    expect(screen.getByText('AniList 本季热门')).toBeInTheDocument()

    const moreLinks = screen.getAllByRole('link', { name: /更多/ })
    expect(moreLinks).toHaveLength(15)
    expect(moreLinks[0].getAttribute('href')).toBe(
      `/browse/recommend/tmdb_trending?title=${encodeURIComponent('流行趋势')}`,
    )

    // 打开自定义推荐内容弹窗，测试「全不选」->「全选」->「保存」调用 POST user/config/Recommend
    fireEvent.click(screen.getByRole('button', { name: /自定义推荐内容/ }))
    expect(await screen.findByText('已启用 15 / 15')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /全不选/ }))
    expect(await screen.findByText('已启用 0 / 15')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /全选/ }))
    expect(await screen.findByText('已启用 15 / 15')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => {
      expect(mockedPost).toHaveBeenCalledWith(
        'user/config/Recommend',
        expect.objectContaining({
          流行趋势: true,
          豆瓣全球剧集榜: true,
        }),
      )
    })
  })

  it('分组 A 精修回归：DashboardWidgets 中文标签与未看、MediaSourceBadge 唯一渐变 ID、MediaBrowsePage 剧集季订阅与职位汉化、ThemeCustomizer z-index、LoginPage 复选框/保持登录/或、SetupWizardPage 失败拦截', async () => {
    // 1. DashboardWidgets: 对象 genres 无 [object Object]、type 汉化、PlayingWidget 0% 展示「未看」
    const rDash = render(
      <MemoryRouter>
        <MediaRecommendHeroWidget
          loading={false}
          sourcePath="recommend/tmdb_trending"
          onChangeSource={() => {}}
          items={[
            {
              title: '葬送的芙莉莲',
              year: '2023',
              type: 'tv',
              tmdb_id: 209867,
              backdrop_path: '/frieren-bg.jpg',
              genres: [{ id: 16, name: '动画' }, { id: 14, name: '奇幻' }] as unknown as string[],
            },
          ]}
        />
        <PlayingWidget
          items={[{ id: 'p1', title: '沙丘 2', percent: 0, backdrop_image: '/dune.jpg' }]}
        />
      </MemoryRouter>,
    )
    expect(screen.getByText('2023 · 电视剧 · 动画 · 奇幻')).toBeInTheDocument()
    expect(screen.queryByText(/\[object Object\]/)).not.toBeInTheDocument()
    expect(screen.getByText('未看')).toBeInTheDocument()
    expect(screen.queryByText('NEW')).not.toBeInTheDocument()
    rDash.unmount()

    // 2. MediaSourceBadge: 使用官方品牌 Logo 图标且具备正确 data-source 标识
    const rBadge = render(
      <div>
        <MediaSourceBadge source="tmdb" />
        <MediaSourceBadge source="bangumi" />
        <MediaSourceBadge source="douban" />
      </div>,
    )
    expect(rBadge.container.querySelector('[data-source="tmdb"] img[alt="TheMovieDb"]')).toBeInTheDocument()
    expect(rBadge.container.querySelector('[data-source="bangumi"] img[alt="Bangumi"]')).toBeInTheDocument()
    expect(rBadge.container.querySelector('[data-source="douban"] img[alt="豆瓣"]')).toBeInTheDocument()
    rBadge.unmount()

    // 3. MediaBrowsePage: 人物职位汉化 + 电视剧点击订阅弹出 SubscribeSeasonDialog
    mockedGet.mockImplementation(async (path: string, params?: Record<string, unknown>) => {
      if (path === 'media/search' && params?.type === 'person') {
        return [{ id: 501, source: 'themoviedb', name: '宫崎骏', known_for_department: 'Directing' }]
      }
      if (path === 'media/search') {
        return [{ source: 'themoviedb', type: '电视剧', title: '葬送的芙莉莲', year: '2023', tmdb_id: 209867 }]
      }
      if (path.startsWith('media/tmdb%3A209867')) {
        return {
          title: '葬送的芙莉莲',
          type: '电视剧',
          tmdb_id: 209867,
          season_info: [{ season_number: 1, name: '第 1 季', episode_count: 28 }],
        }
      }
      return []
    })
    const rPerson = render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/browse/media/search?title=%E5%AE%AB%E5%B4%8E%E9%AA%8F&type=person&source=themoviedb']}>
          <Routes>
            <Route path="/browse/*" element={<MediaBrowsePage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByText('导演')).toBeInTheDocument()
    expect(screen.queryByText('Directing')).not.toBeInTheDocument()
    rPerson.unmount()

    const rTvBrowse = render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/browse/media/search?title=%E8%8A%99%E8%8E%89%E8%8E%B2&type=media&source=themoviedb']}>
          <Routes>
            <Route path="/browse/*" element={<MediaBrowsePage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const tvTitle = await screen.findByText('葬送的芙莉莲')
    const cardRoot = tvTitle.closest('.select-none')!
    fireEvent.mouseEnter(cardRoot)
    fireEvent.click(screen.getByRole('button', { name: '订阅 葬送的芙莉莲' }))
    expect(await screen.findByText('选择订阅季')).toBeInTheDocument()
    rTvBrowse.unmount()

    // 4. ThemeCustomizer 使用 z-[var(--z-drawer)] 而非 z-[2102]
    act(() => {
      useUIStore.getState().setCustomizerOpen(true)
    })
    const rShell = render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<AppShell />}>
              <Route index element={<div>壳层</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const drawerEl = screen.getByRole('dialog', { name: '外观与布局' })
    const drawerHost = drawerEl.parentElement
    expect(drawerHost?.className ?? drawerEl.className).toContain('z-[75]')
    expect(drawerEl.className).not.toContain('z-[2102]')
    rShell.unmount()

    // 5. LoginPage: Radix Checkbox、分隔线「或」、保持登录生效
    const origPKC = (window as unknown as Record<string, unknown>).PublicKeyCredential
    const origCreds = navigator.credentials
    const origSecure = window.isSecureContext
    Object.defineProperty(window, 'PublicKeyCredential', { configurable: true, value: function MockPKC() {} })
    Object.defineProperty(window, 'isSecureContext', { configurable: true, value: true })
    Object.defineProperty(navigator, 'credentials', {
      configurable: true,
      value: { get: vi.fn(), create: vi.fn() },
    })
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'auth/providers') {
        return [{ type: 'system', method: 'passkey', enabled: true }]
      }
      return []
    })
    const mockedPostForm = vi.mocked(api.postForm)
    mockedPostForm.mockResolvedValue({ access_token: 'tok-1', user_id: 1, user_name: 'nest', super_user: true })
    try {
      const rLogin = render(
        <QueryClientProvider client={createClient()}>
          <MemoryRouter initialEntries={['/login']}>
            <Routes>
              <Route path="/login" element={<LoginPage />} />
              <Route path="/" element={<div>首页</div>} />
            </Routes>
          </MemoryRouter>
        </QueryClientProvider>,
      )
      const rememberBox = screen.getByRole('checkbox')
      expect(rememberBox.tagName).toBe('BUTTON')
      expect(await screen.findByText('或')).toBeInTheDocument()
      expect(screen.queryByText('OR')).not.toBeInTheDocument()

      // 1) 默认勾选「保持登录」登录时，记住用户名且在重新进入登录页时自动回填
      fireEvent.change(screen.getByLabelText('账号'), { target: { value: 'admin_remember' } })
      fireEvent.change(screen.getByLabelText('密码'), { target: { value: 'secret' } })
      fireEvent.click(screen.getByRole('button', { name: '登录' }))
      expect(await screen.findByText('首页')).toBeInTheDocument()
      expect(localStorage.getItem('mp-neo-login-username')).toBe('nest')
      rLogin.unmount()

      const rLogin2 = render(
        <QueryClientProvider client={createClient()}>
          <MemoryRouter initialEntries={['/login']}>
            <Routes>
              <Route path="/login" element={<LoginPage />} />
              <Route path="/" element={<div>首页</div>} />
            </Routes>
          </MemoryRouter>
        </QueryClientProvider>,
      )
      expect((screen.getByLabelText('账号') as HTMLInputElement).value).toBe('nest')

      // 2) 取消勾选「保持登录」后登录，不应在 localStorage 中持久化 mp-neo-auth 与用户名
      fireEvent.click(screen.getByRole('checkbox'))
      fireEvent.change(screen.getByLabelText('密码'), { target: { value: 'secret' } })
      fireEvent.click(screen.getByRole('button', { name: '登录' }))
      expect(await screen.findByText('首页')).toBeInTheDocument()
      expect(localStorage.getItem('mp-neo-auth')).toBeNull()
      expect(localStorage.getItem('mp-neo-login-username')).toBeNull()
      rLogin2.unmount()
    } finally {
      Object.defineProperty(window, 'PublicKeyCredential', { configurable: true, value: origPKC })
      Object.defineProperty(window, 'isSecureContext', { configurable: true, value: origSecure })
      Object.defineProperty(navigator, 'credentials', { configurable: true, value: origCreds })
    }

    // 6. SetupWizardPage: 保存异常与 { success: false } 时均不跳转首页并展示错误提示
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'system/setup-wizard') {
        return { success: true, data: { completed: false, auto_detected: false, summary: {} } }
      }
      return []
    })
    mockedPost.mockRejectedValueOnce(new Error('后端写入失败'))
    mockedPost.mockResolvedValueOnce({ success: false, message: '配置校验不通过' })
    const rWizard = render(
      <MemoryRouter initialEntries={['/setup']}>
        <Routes>
          <Route path="/setup" element={<SetupWizardPage />} />
          <Route path="/" element={<div>首页已跳转</div>} />
        </Routes>
      </MemoryRouter>,
    )
    fireEvent.click(await screen.findByText('规则与完成'))
    fireEvent.click(await screen.findByRole('button', { name: '完成并进入系统' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('后端写入失败')
    expect(screen.queryByText('首页已跳转')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: '完成并进入系统' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('配置校验不通过')
    expect(screen.queryByText('首页已跳转')).not.toBeInTheDocument()
    rWizard.unmount()
  })

  it('SetupWizardPage v2：已完成初始化直接重定向首页（仅初次部署出现），未完成时支持存量回显、qB 5.x 测活、跳过与无损提交', async () => {
    // 场景 A0：已完成初始化（completed: true）直接重定向回仪表板首页，不再展示装机向导
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'system/setup-wizard') {
        return { success: true, data: { completed: true, needs_setup: false } }
      }
      return []
    })
    const rDone = render(
      <MemoryRouter initialEntries={['/setup']}>
        <Routes>
          <Route path="/setup" element={<SetupWizardPage />} />
          <Route path="/" element={<div>已自动回到首页</div>} />
        </Routes>
      </MemoryRouter>,
    )
    expect(await screen.findByText('已自动回到首页')).toBeInTheDocument()
    rDone.unmount()

    // 场景 A：初次部署检测到存量配置（completed: false, auto_detected: true）回显真实摘要且无废弃开关
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'system/setup-wizard') {
        return {
          success: true,
          data: {
            completed: false,
            needs_setup: true,
            auto_detected: true,
            skipped: false,
            summary: {
              proxy_host: 'http://10.0.0.2:7890',
              tmdb_api_key_configured: true,
              tmdb_api_key_masked: 'tk******88',
              site_count: 5,
              active_site_count: 4,
              downloaders: [
                { name: 'qB-Main', type: 'qbittorrent', host: 'http://10.0.0.5:8080', default: true },
                { name: 'TR-Seed', type: 'transmission', host: 'http://10.0.0.6:9091' },
              ],
              media_servers: [
                { name: 'Emby-Home', type: 'emby', host: 'http://10.0.0.7:8096' },
              ],
              directories: [
                { name: '目录1', storage: 'local', download_path: '/dl', library_storage: 'local', library_path: '/media', transfer_type: 'link' },
              ],
              neowarp: { enabled: true, listen_port: 8197 },
              filter_profiles: [{ name: '我的自定义规则', enabled: true }],
            },
          },
        }
      }
      return []
    })

    const rExisting = render(
      <MemoryRouter initialEntries={['/setup']}>
        <Routes>
          <Route path="/setup" element={<SetupWizardPage />} />
          <Route path="/" element={<div>进入首页</div>} />
        </Routes>
      </MemoryRouter>,
    )

    expect(await screen.findByText('已识别存量配置')).toBeInTheDocument()
    const proxyInput = screen.getByLabelText('HTTP / SOCKS 代理地址') as HTMLInputElement
    expect(proxyInput.value).toBe('http://10.0.0.2:7890')
    expect(screen.getByText(/已接入 5 个站点/)).toBeInTheDocument()
    expect(screen.getByText('tk******88')).toBeInTheDocument()

    // 切到 Step 2 验证下载器与目录已有徽标
    fireEvent.click(screen.getByText('下载器与目录'))
    expect(await screen.findByText('已配置 2 个，可保留跳过')).toBeInTheDocument()
    expect(screen.getByText('已配置 1 个目录')).toBeInTheDocument()

    // 切到 Step 3 验证媒体服徽标与废弃开关已被彻底清除
    fireEvent.click(screen.getByText('媒体服与反代'))
    expect(await screen.findByText('已配置 1 个，可保留跳过')).toBeInTheDocument()
    expect(screen.queryByText('Emby 删片二次确认')).not.toBeInTheDocument()
    expect((screen.getByLabelText('反代监听端口') as HTMLInputElement).value).toBe('8197')

    // 点击「跳过引导，直接进入」→ 弹出确认框点击「确认跳过」→ 调用 POST system/setup-wizard { skip: true }
    mockedPost.mockResolvedValueOnce({ success: true })
    const skipButtons = screen.getAllByRole('button', { name: /跳过引导，直接进入/ })
    fireEvent.click(skipButtons[0])
    fireEvent.click(await screen.findByRole('button', { name: '确认跳过' }))
    await waitFor(() => {
      expect(mockedPost).toHaveBeenCalledWith('system/setup-wizard', { skip: true })
    })
    expect(await screen.findByText('进入首页')).toBeInTheDocument()
    rExisting.unmount()

    // 场景 B：全新空库无硬编码假地址，填写 qB 5.x API Key 测试连通性并提交完成
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'system/setup-wizard') {
        return {
          success: true,
          data: {
            completed: false,
            auto_detected: false,
            summary: {
              proxy_host: '',
              tmdb_api_key_configured: false,
              site_count: 0,
              active_site_count: 0,
              downloaders: [],
              media_servers: [],
              directories: [],
              neowarp: { enabled: false, listen_port: 8097 },
              filter_profiles: [],
            },
          },
        }
      }
      return []
    })

    const rFresh = render(
      <MemoryRouter initialEntries={['/setup']}>
        <Routes>
          <Route path="/setup" element={<SetupWizardPage />} />
          <Route path="/" element={<div>全新初始化完成进入首页</div>} />
        </Routes>
      </MemoryRouter>,
    )

    expect(await screen.findByLabelText('HTTP / SOCKS 代理地址')).toBeInTheDocument()
    fireEvent.click(screen.getByText('下载器与目录'))
    const dlHostInput = await screen.findByLabelText('访问地址') as HTMLInputElement
    expect(dlHostInput.value).toBe('')
    fireEvent.change(dlHostInput, { target: { value: 'http://192.168.50.10:8080' } })
    const dlApiKeyInput = screen.getByLabelText(/qBittorrent 5\.x API Key/) as HTMLInputElement
    expect(dlApiKeyInput.className).toContain('mp-privacy')
    fireEvent.change(dlApiKeyInput, { target: { value: 'qb5-secret-key' } })

    mockedPost.mockResolvedValueOnce({
      success: true,
      message: '下载器连接与认证正常 (v5.0.3)',
      data: { ok: true, latency_ms: 8 },
    })
    fireEvent.click(screen.getByRole('button', { name: /测试连通性/ }))
    await waitFor(() => {
      expect(mockedPost).toHaveBeenCalledWith(
        'system/setup-wizard/test',
        expect.objectContaining({
          kind: 'downloader',
          type: 'qbittorrent',
          host: 'http://192.168.50.10:8080',
          apikey: 'qb5-secret-key',
        }),
      )
    })
    expect(await screen.findByText(/下载器连接与认证正常/)).toBeInTheDocument()

    // 切到 Step 3 校验媒体服无假默认值
    fireEvent.click(screen.getByText('媒体服与反代'))
    const msHostInput = (await screen.findByLabelText('服务器地址')) as HTMLInputElement
    expect(msHostInput.value).toBe('')

    // Step 4 提交完成
    fireEvent.click(screen.getByText('规则与完成'))
    mockedPost.mockResolvedValueOnce({ success: true })
    fireEvent.click(screen.getByRole('button', { name: '完成并进入系统' }))
    await waitFor(() => {
      expect(mockedPost).toHaveBeenCalledWith(
        'system/setup-wizard',
        expect.objectContaining({
          skip: false,
          filter_preset: '4k_collect',
          downloader: expect.objectContaining({
            host: 'http://192.168.50.10:8080',
            apikey: 'qb5-secret-key',
          }),
        }),
      )
    })
    expect(await screen.findByText('全新初始化完成进入首页')).toBeInTheDocument()
    rFresh.unmount()
  })

  it('仪表盘媒体库点击打开媒体服务器外链而非 /files，且 AppErrorBoundary 展示中文恢复卡片', () => {
    const rLib = render(
      <MemoryRouter>
        <MediaServerLibraryWidget
          loading={false}
          items={[
            {
              id: '4610',
              name: '日番',
              server: '服务器1',
              item_count: 128,
              link: 'http://192.168.2.110:8096/web/index.html#!/videos?serverId=abc&parentId=4610',
            },
            {
              id: '4161',
              name: '国漫无外链',
              server: '服务器1',
            },
          ]}
        />
      </MemoryRouter>,
    )
    const linkEl = screen.getByTitle('打开媒体库：日番')
    expect(linkEl.tagName).toBe('A')
    expect(linkEl).toHaveAttribute(
      'href',
      'http://192.168.2.110:8096/web/index.html#!/videos?serverId=abc&parentId=4610',
    )
    expect(linkEl).toHaveAttribute('target', '_blank')
    // 无外链卡片绝不能跳转到 /files
    const noLinkBtn = screen.getByTitle('国漫无外链（未配置媒体服务器外链地址）')
    expect(noLinkBtn.tagName).toBe('BUTTON')
    expect(rLib.container.querySelector('a[href="/files"]')).toBeNull()
    rLib.unmount()

    // ErrorBoundary 捕获运行时异常展示友好中文降级 UI
    const spyErr = vi.spyOn(console, 'error').mockImplementation(() => {})
    function BrokenChild(): React.ReactNode {
      throw new TypeError('l.trim is not a function')
    }
    try {
      const rErr = render(
        <AppErrorBoundary resetKey="/subscribe">
          <BrokenChild />
        </AppErrorBoundary>,
      )
      expect(screen.getByText('页面渲染出现异常')).toBeInTheDocument()
      expect(screen.getByText('l.trim is not a function')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: '重试当前视图' })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: '返回仪表板' })).toBeInTheDocument()
      rErr.unmount()
    } finally {
      spyErr.mockRestore()
    }
  })

  it('Discover 模块 P0/P1/P2 修复回归：退订二次确认与报错不伪造、榜单路由纠偏、单行榜单报错重试、AniList 亮色图标、筛选 URL 持久化', async () => {
    // 1. MediaSourceBadge 亮色 AniList 使用 var(--fg-primary) 而非白字隐身
    const rAni = render(<MediaSourceBadge source="anilist" lightSurface />)
    const firstPath = rAni.container.querySelector('svg path')
    expect(firstPath).toHaveAttribute('fill', 'var(--fg-primary)')
    rAni.unmount()

    // 2. MediaBrowsePage 榜单「更多」路由不渲染数据源 HeaderTab、不拼接「搜索结果」，提供返回推荐
    mockedGet.mockResolvedValue([
      { source: 'tmdb', type: '电影', title: '沙丘 2', year: '2024', tmdb_id: 693134 },
    ])
    const rList = render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/browse/recommend/tmdb_trending?title=%E6%B5%81%E8%A1%8C%E8%B6%8B%E5%8A%BF']}>
          <Routes>
            <Route path="/browse/*" element={<MediaBrowsePage />} />
            <Route path="/recommend" element={<div>推荐首页</div>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByRole('heading', { level: 1, name: '流行趋势' })).toBeInTheDocument()
    expect(screen.queryByRole('tablist')).not.toBeInTheDocument()
    expect(screen.queryByText(/搜索结果/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /返回推荐/ }))
    expect(await screen.findByText('推荐首页')).toBeInTheDocument()
    rList.unmount()

    // 3. RecommendPage 单条榜单失败展示紧凑行内错误条+重试按钮而非静默消失
    mockedGet.mockImplementation(async (path: string) => {
      if (path === 'user/config/Recommend') return { success: true, data: { value: null } }
      if (path === 'recommend/source') return []
      if (path === 'subscribe/') return []
      if (path === 'recommend/tmdb_trending') throw new Error('TMDB 限流')
      return [{ source: 'douban', type: '电影', title: '霸王别姬', year: '1993', douban_id: '1291546' }]
    })
    const rRec = render(
      <QueryClientProvider client={createClient()}>
        <MemoryRouter initialEntries={['/recommend']}>
          <RecommendPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByText(/加载失败：TMDB 限流/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /重试/ })).toBeInTheDocument()
    rRec.unmount()

    // 4. SubscribeSeasonDialog：取消勾选已订阅季弹 DangerConfirmDialog 二次确认 + 接口失败不伪造假第 1 季
    const { SubscribeSeasonDialog } = await import('./SubscribeSeasonDialog')
    mockedGet.mockImplementation(async (path: string) => {
      if (path.startsWith('media/tmdb%3A99999') || path === 'tmdb/seasons/99999') {
        throw new Error('TMDB 分季超时')
      }
      return []
    })
    const rFailSeason = render(
      <QueryClientProvider client={createClient()}>
        <SubscribeSeasonDialog
          open
          onOpenChange={vi.fn()}
          media={{ title: '测试剧集', type: '电视剧', tmdb_id: 99999 }}
          subscribes={[]}
        />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('加载分季信息失败')).toBeInTheDocument()
    expect(screen.queryByText('第 1 季')).not.toBeInTheDocument()
    rFailSeason.unmount()

    mockedGet.mockResolvedValue([])
    mockedPost.mockResolvedValue([])
    const rSub = render(
      <QueryClientProvider client={createClient()}>
        <SubscribeSeasonDialog
          open
          onOpenChange={vi.fn()}
          media={{
            title: '葬送的芙莉莲',
            type: '电视剧',
            tmdb_id: 209867,
            season_info: [{ season_number: 1, name: '第 1 季', episode_count: 28 }],
          }}
          subscribes={[{ id: 10, name: '葬送的芙莉莲', year: '2023', tmdbid: 209867, type: '电视剧', season: 1, state: 'R' }]}
        />
      </QueryClientProvider>,
    )
    const subBadge = await screen.findByText('已订阅')
    expect(subBadge.className).toContain('status-ok')
    fireEvent.click(screen.getByRole('switch', { name: '选择第 1 季' }))
    expect(screen.getByText('将取消 1 季订阅')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '确认订阅' }))
    expect(await screen.findByText('确认取消 1 季订阅？')).toBeInTheDocument()
    rSub.unmount()
  })
})
