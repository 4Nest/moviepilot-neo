import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// 兼容 Node 22+ 试验性 localStorage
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

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import * as clientModule from '@/lib/api/client'
import { api } from '@/lib/api/client'
import * as sseModule from '@/lib/api/sse'
import { AppShell } from '@/app/AppShell'
import { useAuthStore } from '@/stores/authStore'
import { useUIStore } from '@/stores/uiStore'
import { toast } from '@/design-system'
import { MediaCard } from '@/features/discover/MediaCard'
import MediaBrowsePage from '@/features/discover/MediaBrowsePage'
import MediaDetailPage from '@/features/media/MediaDetailPage'
import SitesPage from '@/features/sites/SitesPage'
import DownloadsPage from '@/features/downloads/DownloadsPage'
import HistoryPage from '@/features/history/HistoryPage'
import FilesPage from '@/features/files/FilesPage'
import { AddDownloadDialog } from './AddDownloadDialog'
import { clearSiteIconCache } from './useSiteIcon'
import SearchPage from './SearchPage'

function LocationProbe() {
  const loc = useLocation()
  return <div data-testid="location-probe">{`${loc.pathname}${loc.search}`}</div>
}

function makeQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
}

function renderSearchPage(initialEntry = '/resource') {
  const qc = makeQueryClient()
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route
            path="*"
            element={
              <>
                <SearchPage />
                <LocationProbe />
              </>
            }
          />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  window.localStorage.clear()
  clearSiteIconCache()
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('SearchPage 1:1 复刻：清爽页头、双接口精准搜索、8 维筛选与 FilterTrace 评分账单', () => {
  const cachedItems = [
    {
      media_info: { title: '葬送的芙莉莲' },
      meta_info: {
        title: '葬送的芙莉莲',
        season_episode: 'S01 E28',
        resource_pix: '1080p',
        resource_type: 'WEB-DL',
        video_encode: 'HEVC',
        resource_team: 'ANi',
      },
      torrent_info: {
        site_name: 'Mikan',
        title: '[ANi] Sousou no Frieren - 28 [1080P][WEB-DL][CHT]',
        description: '<p>简繁内封字幕</p>',
        enclosure: 'https://mikan.example/28.torrent',
        page_url: 'https://mikan.example/detail/28',
        size: 720 * 1024 * 1024,
        seeders: 188,
        peers: 12,
        downloadvolumefactor: 0,
        uploadvolumefactor: 1,
        labels: ['中字'],
      },
      filter_decision: {
        passed: true,
        tier_name: 'Tier 1 · 1080p WEB-DL',
        l3_score: 95,
        encoded_priority: 6595,
        traces: [
          { layer: 'L1', rule_id: 'ban_cam', label: '禁枪版', passed: true },
          { layer: 'L3', rule_id: 'zh_sub', label: '中文字幕加分', delta: 45, passed: true, reason: '命中 CHT' },
          { layer: 'L3', rule_id: 'team_ani', label: '主力字幕组', delta: 50, passed: true, reason: '命中 ANi' },
        ],
      },
    },
    {
      media_info: { title: '葬送的芙莉莲' },
      meta_info: {
        title: '葬送的芙莉莲',
        season_episode: 'S01 E28',
        resource_pix: '2160p',
        resource_type: 'WEB-DL',
        resource_effect: 'DoVi',
        video_encode: 'H265',
        resource_team: 'SubGrp',
      },
      torrent_info: {
        site_name: 'Audiences',
        title: 'Frieren.S01E28.2160p.DVP5',
        enclosure: 'https://aud.example/28.torrent',
        size: 2 * 1024 * 1024 * 1024,
        seeders: 25,
        peers: 3,
        downloadvolumefactor: 0.5,
        uploadvolumefactor: 1,
        hit_and_run: true,
      },
      filter_decision: {
        passed: false,
        reject_reason: '命中 L1 红线：禁 DVP5',
        l3_score: 10,
        encoded_priority: 0,
        traces: [{ layer: 'L1', rule_id: 'ban_dvp5', label: '禁 DVP5', passed: false, reason: '仅含 Profile 5' }],
      },
    },
  ]

  it('无 URL 参数时载入缓存结果、页头无重复搜索输入框，支持双视图切换、评分账单、已过滤资源与弹窗推送下载', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'search/last') return cachedItems
      if (path === 'system/setting/StructuredFilterProfiles') {
        return { success: true, data: { value: [{ name: '番剧主力组' }] } }
      }
      if (path === 'download/clients') {
        return [
          { name: 'qBittorrent', type: 'qbittorrent', default: true },
          { name: 'Transmission', type: 'transmission' },
        ]
      }
      if (path === 'system/setting/Directories') {
        return {
          success: true,
          data: {
            value: [{ name: '番剧下载', download_path: '/downloads/anime' }],
          },
        }
      }
      return []
    })
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })

    renderSearchPage('/resource')

    // 页头不再出现与顶栏重复的大搜索输入框
    expect(screen.queryByPlaceholderText(/输入片名、番名/)).not.toBeInTheDocument()

    // 命中 2 条，展示 1 条，已过滤 1 条
    expect(await screen.findByText('[ANi] Sousou no Frieren - 28 [1080P][WEB-DL][CHT]')).toBeInTheDocument()
    expect(screen.getByText('命中 2')).toBeInTheDocument()
    expect(screen.getByText('已过滤 1')).toBeInTheDocument()
    expect(screen.getByText('Free')).toBeInTheDocument()
    expect(screen.getByText('简繁内封字幕')).toBeInTheDocument()

    // 点击评分账单微标展开 L1-L3 FilterTrace 明细
    fireEvent.click(screen.getByTitle('展开规则评分明细（L1-L3）'))
    expect(screen.getByText('硬门槛通过（L1）')).toBeInTheDocument()
    expect(screen.getByText('品质分档（L2）· Tier 1 · 1080p WEB-DL')).toBeInTheDocument()
    expect(screen.getByText('中文字幕加分')).toBeInTheDocument()
    expect(screen.getByText('+45')).toBeInTheDocument()

    // 切换到列表视图并验证渲染与按钮高亮态
    const rowViewBtn = screen.getByRole('button', { name: '列表视图' })
    fireEvent.click(rowViewBtn)
    expect(rowViewBtn.className).toContain('text-[var(--accent-text)]')
    expect(screen.getByText('[ANi] Sousou no Frieren - 28 [1080P][WEB-DL][CHT]')).toBeInTheDocument()

    // 打开「查看已过滤资源」开关展示被 L1 拦截的资源及原因
    fireEvent.click(screen.getByRole('switch'))
    expect(await screen.findByText('Frieren.S01E28.2160p.DVP5')).toBeInTheDocument()
    expect(screen.getByText(/过滤原因：仅含 Profile 5/)).toBeInTheDocument()

    // 点击下载按钮弹出 AddDownloadDialog（拉取下载器与目录候选），点选快捷目录后确认推送并标记已下载
    const downloadBtns = screen.getAllByRole('button', { name: /^下载$/ })
    fireEvent.click(downloadBtns[0])

    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    expect(screen.getByText('添加下载')).toBeInTheDocument()
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('download/clients')
      expect(getSpy).toHaveBeenCalledWith('system/setting/Directories')
    })

    // 点击保存路径输入框弹出常用下载目录建议，选中后自动回填路径
    const savePathInput = screen.getByPlaceholderText('留空使用下载器默认目录')
    fireEvent.focus(savePathInput)
    fireEvent.click(await screen.findByRole('button', { name: '番剧下载 (/downloads/anime)' }))
    fireEvent.click(screen.getByRole('button', { name: '开始下载' }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'download/add',
        expect.objectContaining({
          torrent_in: expect.objectContaining({ title: '[ANi] Sousou no Frieren - 28 [1080P][WEB-DL][CHT]' }),
          media_in: expect.objectContaining({ title: '葬送的芙莉莲' }),
          downloader: 'qBittorrent',
          save_path: '/downloads/anime',
        }),
      )
    })
    expect(await screen.findByText('已下载')).toBeInTheDocument()
  })

  it('AddDownloadDialog 遇到后端返回 success=false 时弹出错误提示且不标记已下载', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'search/last') return cachedItems
      if (path === 'download/clients') return [{ name: 'qBittorrent', type: 'qbittorrent', default: true }]
      return []
    })
    vi.spyOn(api, 'post').mockResolvedValue({ success: false, message: '下载器连接超时' })
    const errToastSpy = vi.spyOn(toast, 'error')
    const okToastSpy = vi.spyOn(toast, 'success')

    renderSearchPage('/resource')
    expect(await screen.findByText('[ANi] Sousou no Frieren - 28 [1080P][WEB-DL][CHT]')).toBeInTheDocument()

    fireEvent.click(screen.getAllByRole('button', { name: /^下载$/ })[0])
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '开始下载' }))

    await waitFor(() => {
      expect(errToastSpy).toHaveBeenCalledWith('下载器连接超时')
    })
    expect(okToastSpy).not.toHaveBeenCalled()
    expect(screen.queryByText('已下载')).not.toBeInTheDocument()
  })

  it('SitesPage 站点资源弹窗接入 AddDownloadDialog 推送下载，且写操作 success=false 时拦截假成功', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'site/') {
        return [
          {
            id: 9,
            name: 'Mikan',
            domain: 'mikanani.me',
            url: 'https://mikanani.me',
            is_active: true,
            public: 1,
          },
        ]
      }
      if (path === 'search/title') {
        return [
          {
            media_info: { title: '迷宫饭' },
            meta_info: { title: '迷宫饭', season_episode: 'S01 E01' },
            torrent_info: {
              title: '[ANi] Dungeon Meshi - 01 [1080P]',
              enclosure: 'https://mikanani.me/dm01.torrent',
              size: 500 * 1024 * 1024,
              seeders: 80,
              peers: 5,
            },
          },
        ]
      }
      if (path === 'download/clients') {
        return [{ name: 'qBittorrent', type: 'qbittorrent', default: true }]
      }
      return []
    })
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/sites']}>
          <SitesPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByText('Mikan'))
    const input = await screen.findByPlaceholderText(/搜索 Mikan 种子/)
    fireEvent.change(input, { target: { value: '迷宫饭' } })
    fireEvent.click(screen.getByRole('button', { name: /检索/ }))

    expect(await screen.findByText('[ANi] Dungeon Meshi - 01 [1080P]')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /^下载$/ }))
    // 等待拉取下载器列表并自动选中默认下载器
    expect(await screen.findByText('qBittorrent（默认）')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '开始下载' }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'download/add',
        expect.objectContaining({
          torrent_in: expect.objectContaining({ title: '[ANi] Dungeon Meshi - 01 [1080P]' }),
          media_in: expect.objectContaining({ title: '迷宫饭' }),
          downloader: 'qBittorrent',
        }),
      )
    })
    expect(await screen.findByText('已下载')).toBeInTheDocument()
  })

  it('DownloadsPage 暂停任务遇到 { success: false } 拦截并弹 toast.error，不弹成功提示', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'download/clients') return [{ name: 'qBittorrent', type: 'qbittorrent' }]
      if (path === 'download/') {
        return [
          {
            hash: 'abc123',
            title: 'Test.Movie.2025.2160p',
            size: 1024 * 1024 * 1024,
            progress: 40,
            state: 'downloading',
            dlspeed: '10 MB/s',
            upspeed: '0 B/s',
            downloader: 'qBittorrent',
          },
        ]
      }
      if (path === 'download/stop/abc123') {
        return { success: false, message: '下载器拒绝暂停指令' }
      }
      return []
    })
    const errSpy = vi.spyOn(toast, 'error')
    const okSpy = vi.spyOn(toast, 'success')

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/downloads']}>
          <DownloadsPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const pauseBtn = await screen.findByTitle('暂停下载')
    fireEvent.click(pauseBtn)

    await waitFor(() => {
      expect(errSpy).toHaveBeenCalledWith('下载器拒绝暂停指令')
    })
    expect(okSpy).not.toHaveBeenCalled()
  })

  it('带 mediaid 参数时精准调用 search/media/{mediaid}/stream 并透传 title/year/mtype/season/sites/rule_groups', async () => {
    vi.spyOn(api, 'get').mockResolvedValue([])
    const sseSpy = vi.spyOn(sseModule, 'createFetchSSE').mockImplementation((_path, opts) => {
      queueMicrotask(() => {
        opts.onEvent({
          event: 'replace',
          data: JSON.stringify({
            items: [
              {
                media_info: { title: '你的名字。', year: '2016' },
                meta_info: { title: 'Kimi no Na wa', resource_pix: '2160p' },
                torrent_info: {
                  site_name: 'Audiences',
                  title: 'Kimi.no.Na.wa.2016.2160p.UHD.BluRay',
                  description: '<b>官方中字</b>',
                  size: 40 * 1024 * 1024 * 1024,
                  seeders: 120,
                  peers: 4,
                },
              },
            ],
          }),
        })
        opts.onEvent({ event: 'done', data: JSON.stringify({ total: 1 }) })
      })
      return { close: vi.fn(), getLastEventId: () => undefined }
    })

    renderSearchPage('/resource?mediaid=tmdb:37205&type=%E7%94%B5%E5%BD%B1&title=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&year=2016&sites=1,2&rule_groups=4K%E7%B2%BE%E9%80%89')

    await waitFor(() => {
      expect(sseSpy).toHaveBeenCalledWith(
        'search/media/tmdb%3A37205/stream',
        expect.objectContaining({
          params: expect.objectContaining({
            title: '你的名字',
            year: '2016',
            mtype: '电影',
            sites: '1,2',
            rule_groups: '4K精选',
          }),
        }),
      )
    })

    // 页头上下文胶囊与卡片标准片名（优先 media_info.title）
    expect(await screen.findByText('你的名字 (2016)')).toBeInTheDocument()
    expect(await screen.findByText('你的名字。')).toBeInTheDocument()
    expect(screen.getByText('官方中字')).toBeInTheDocument()
  })

  it('带普通 keyword 参数时调用 search/title/stream 并支持选站弹窗重搜与不过滤 rule_groups=none', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'site/') {
        return [
          { id: 1, name: 'Audiences', domain: 'audiences.me', url: 'https://audiences.me', is_active: true },
          { id: 2, name: 'MTeam', domain: 'm-team.cc', url: 'https://m-team.cc', is_active: true },
        ]
      }
      if (path === 'system/setting/StructuredFilterProfiles') {
        return { success: true, data: { value: [{ name: '主力规则' }] } }
      }
      return []
    })
    const sseSpy = vi.spyOn(sseModule, 'createFetchSSE').mockImplementation((_path, opts) => {
      queueMicrotask(() => {
        opts.onEvent({ event: 'done', data: JSON.stringify({ total: 0 }) })
      })
      return { close: vi.fn(), getLastEventId: () => undefined }
    })

    renderSearchPage('/resource?keyword=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&area=title')

    await waitFor(() => {
      expect(sseSpy).toHaveBeenCalledWith(
        'search/title/stream',
        expect.objectContaining({
          params: expect.objectContaining({ keyword: '你的名字' }),
        }),
      )
    })

    // 点击选站按钮打开选站与规则组弹窗，选择不过滤并确认
    fireEvent.click(screen.getByRole('button', { name: /选站/ }))
    expect(await screen.findByText('Audiences')).toBeInTheDocument()

    // 切换到过滤规则 Tab 并选择不过滤
    fireEvent.click(screen.getByRole('tab', { name: /过滤规则/ }))
    fireEvent.click(screen.getByRole('radio', { name: '不过滤' }))
    fireEvent.click(screen.getByRole('button', { name: '开始搜索' }))

    await waitFor(() => {
      expect(sseSpy).toHaveBeenLastCalledWith(
        'search/title/stream',
        expect.objectContaining({
          params: expect.objectContaining({
            keyword: '你的名字',
            sites: '1,2',
            rule_groups: 'none',
          }),
        }),
      )
    })
  })
})

describe('顶栏搜索栏双通道交互、MediaBrowsePage 与 MediaCard/MediaDetailPage 参数透传', () => {
  it('顶栏输入关键词回车默认跳 /browse/media/search 且绝不边输边查 media/search，下拉支持切源、选站、历史与订阅匹配', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'subscribe/') {
        return [{ id: 101, name: '你的名字', year: '2016', type: '电影', state: 'R' }]
      }
      if (path === 'site/') {
        return [{ id: 7, name: 'Mikan', domain: 'mikanani.me', url: 'https://mikanani.me', is_active: true }]
      }
      if (path === 'system/setting/StructuredFilterProfiles') {
        return { success: true, data: { value: [{ name: '动漫优先' }] } }
      }
      if (path.includes('logging/scopes')) return { scopes: [] }
      return []
    })

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<AppShell />}>
              <Route index element={<LocationProbe />} />
              <Route path="browse/*" element={<LocationProbe />} />
              <Route path="resource" element={<LocationProbe />} />
              <Route path="history" element={<LocationProbe />} />
              <Route path="subscribe/movie" element={<LocationProbe />} />
              <Route path="settings" element={<LocationProbe />} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const input = screen.getByLabelText('搜索媒体或资源')
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: '你的名字' } })

    // 下拉卡完整分组可见，且输入时不自动请求 media/search
    expect(screen.getByText('电影、电视剧')).toBeInTheDocument()
    expect(screen.getByText('合集')).toBeInTheDocument()
    expect(screen.getByText('人物')).toBeInTheDocument()
    expect(screen.getByText('站点资源')).toBeInTheDocument()
    expect(screen.getByText('整理历史')).toBeInTheDocument()
    expect(await screen.findByText('匹配的订阅')).toBeInTheDocument()
    expect(getSpy).not.toHaveBeenCalledWith('media/search', expect.anything())

    // 直接回车默认跳 /browse/media/search?title=你的名字&type=media&source=themoviedb
    fireEvent.submit(input.closest('form')!)
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/browse/media/search?title=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&type=media&source=themoviedb',
      )
    })

    // 再次聚焦下拉，切来源到「豆瓣」不关闭下拉，点行主体跳 source=douban
    fireEvent.focus(input)
    const doubanBtns = screen.getAllByRole('button', { name: '豆瓣' })
    fireEvent.click(doubanBtns[0])
    expect(screen.getByText('电影、电视剧')).toBeInTheDocument()
    fireEvent.click(screen.getByText('电影、电视剧'))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/browse/media/search?title=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&type=media&source=douban',
      )
    })

    // 再次聚焦点击「搜索站点资源」直搜行 -> 跳 /resource?keyword=你的名字&area=title
    fireEvent.focus(input)
    fireEvent.click(screen.getByText('搜索站点资源'))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/resource?keyword=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&area=title',
      )
    })

    // 再次聚焦点击「选站」弹出站点选择弹窗，确认直跳 /resource 携带 sites
    fireEvent.focus(input)
    fireEvent.click(screen.getByRole('button', { name: /选站/ }))
    expect(await screen.findByText('Mikan')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '开始搜索' }))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/resource?keyword=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&area=title&sites=7',
      )
    })

    // 输入「设置」匹配到功能菜单「设定」
    fireEvent.focus(input)
    fireEvent.change(input, { target: { value: '设置' } })
    fireEvent.click(screen.getByRole('button', { name: /设定/ }))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe('/settings')
    })
  })

  it('MediaBrowsePage 展示海报搜索结果、支持切源、直搜站点资源以及卡片精准跳 /resource', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'media/search') {
        return [
          {
            source: 'themoviedb',
            type: '电影',
            title: '你的名字。',
            year: '2016',
            tmdb_id: 37205,
            vote_average: 8.5,
            poster_path: 'https://image.tmdb.org/t/p/w500/kimi.jpg',
          },
        ]
      }
      return []
    })

    const qc = makeQueryClient()
    const { container } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/browse/media/search?title=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&type=media&source=themoviedb']}>
          <Routes>
            <Route
              path="/browse/*"
              element={
                <>
                  <MediaBrowsePage />
                  <LocationProbe />
                </>
              }
            />
            <Route path="/resource" element={<LocationProbe />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        'media/search',
        expect.objectContaining({
          title: '你的名字',
          type: 'media',
          source: 'themoviedb',
          page: 1,
        }),
      )
    })

    expect(await screen.findByText(/你的名字.*搜索结果/)).toBeInTheDocument()

    // Hover 海报卡片点击「搜索」弹出选站弹窗，确认「开始搜索」后跳精准 /resource?mediaid=tmdb:37205&type=电影&title=你的名字。&year=2016
    const cardImg = await screen.findByAltText('你的名字。')
    const cardRoot = cardImg.closest('[data-media-card]') || container
    fireEvent.mouseEnter(cardRoot)
    fireEvent.click(screen.getByRole('button', { name: '搜索 你的名字。' }))
    fireEvent.click(await screen.findByRole('button', { name: '开始搜索' }))

    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/resource?mediaid=tmdb%3A37205&type=%E7%94%B5%E5%BD%B1&title=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97%E3%80%82&year=2016',
      )
    })
  })

  it('MediaBrowsePage 支持 HeaderTab 切换数据源、点击直搜站点资源以及人物搜索卡片跳转', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string, params?: Record<string, any>) => {
      if (path === 'media/search' && params?.type === 'person') {
        return [{ id: 1234, source: 'themoviedb', name: '新海诚', known_for_department: '导演' }]
      }
      if (path === 'media/search') {
        return [
          {
            source: params?.source || 'themoviedb',
            type: '电影',
            title: '你的名字。',
            year: '2016',
            tmdb_id: 37205,
          },
        ]
      }
      return []
    })

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/browse/media/search?title=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&type=media&source=themoviedb']}>
          <Routes>
            <Route
              path="/browse/*"
              element={
                <>
                  <MediaBrowsePage />
                  <LocationProbe />
                </>
              }
            />
            <Route path="/resource" element={<LocationProbe />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 切换 HeaderTab 到豆瓣
    fireEvent.click(await screen.findByRole('tab', { name: '豆瓣' }))
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        'media/search',
        expect.objectContaining({
          title: '你的名字',
          type: 'media',
          source: 'douban',
          page: 1,
        }),
      )
    })

    // 点击右侧「直搜站点资源」按钮跳 /resource?keyword=你的名字&area=title
    fireEvent.click(screen.getByRole('button', { name: /直搜站点资源/ }))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/resource?keyword=%E4%BD%A0%E7%9A%84%E5%90%8D%E5%AD%97&area=title',
      )
    })

    // 人物搜索模式渲染人物卡片并点击跳转 /person/:id
    cleanup()
    const qc2 = makeQueryClient()
    render(
      <QueryClientProvider client={qc2}>
        <MemoryRouter initialEntries={['/browse/media/search?title=%E6%96%B0%E6%B5%B7%E8%AF%9A&type=person&source=themoviedb']}>
          <Routes>
            <Route path="/browse/*" element={<MediaBrowsePage />} />
            <Route path="/person/:id" element={<LocationProbe />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByText('新海诚'))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe('/person/1234?source=themoviedb')
    })
  })

  it('SearchPage 自动识别 IMDb ID (tt...) 前缀关键词走 search/media/{mediaid}/stream', async () => {
    vi.spyOn(api, 'get').mockResolvedValue([])
    const sseSpy = vi.spyOn(sseModule, 'createFetchSSE').mockImplementation((_path, opts) => {
      queueMicrotask(() => {
        opts.onEvent({ event: 'done', data: JSON.stringify({ total: 0 }) })
      })
      return { close: vi.fn(), getLastEventId: () => undefined }
    })

    renderSearchPage('/resource?keyword=tt5311514')
    await waitFor(() => {
      expect(sseSpy).toHaveBeenCalledWith(
        'search/media/tt5311514/stream',
        expect.anything(),
      )
    })
  })

  it('MediaCard 与 MediaDetailPage 点击搜索资源时均完整携带 mediaid + title + type + year', async () => {
    const qc = makeQueryClient()
    const { container } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/discover']}>
          <Routes>
            <Route
              path="/discover"
              element={
                <MediaCard
                  item={{
                    source: 'tmdb',
                    type: '电影',
                    title: '星际穿越',
                    year: '2014',
                    tmdb_id: 157336,
                  }}
                />
              }
            />
            <Route path="/resource" element={<LocationProbe />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    fireEvent.mouseEnter(container.firstElementChild!)
    fireEvent.click(screen.getByRole('button', { name: '搜索 星际穿越' }))
    fireEvent.click(await screen.findByRole('button', { name: '开始搜索' }))
    await waitFor(() => {
      expect(screen.getByTestId('location-probe').textContent).toBe(
        '/resource?mediaid=tmdb%3A157336&type=%E7%94%B5%E5%BD%B1&title=%E6%98%9F%E9%99%85%E7%A9%BF%E8%B6%8A&year=2014',
      )
    })

    cleanup()
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path.startsWith('media/')) {
        return {
          source: 'tmdb',
          type: '电影',
          title: '星际穿越',
          year: '2014',
          tmdb_id: 157336,
          overview: '太空冒险',
        }
      }
      return []
    })

    const qc2 = makeQueryClient()
    render(
      <QueryClientProvider client={qc2}>
        <MemoryRouter initialEntries={['/media/tmdb%3A157336?type=%E7%94%B5%E5%BD%B1']}>
          <Routes>
            <Route path="/media/:id" element={<MediaDetailPage />} />
            <Route path="/resource" element={<LocationProbe />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const searchBtn = await screen.findByRole('button', { name: /搜索资源/ })
    fireEvent.click(searchBtn)
    // 前端组 A 升级 MediaDetailPage「搜索资源」为先弹选站弹窗，确认「开始搜索」后跳转
    const confirmSearchBtn = screen.queryByRole('button', { name: '开始搜索' })
    if (confirmSearchBtn) fireEvent.click(confirmSearchBtn)
    await waitFor(() => {
      const loc = screen.getByTestId('location-probe').textContent || ''
      expect(loc).toContain('/resource?')
      const qs = new URLSearchParams(loc.split('?')[1])
      expect(qs.get('mediaid')).toBe('tmdb:157336')
      expect(qs.get('title')).toBe('星际穿越')
      expect(qs.get('type')).toBe('电影')
      expect(qs.get('year')).toBe('2014')
    })
  })
})

describe('前端组 B 1:1 复刻行为回归：交互反转修复、站点图标、AddDownloadDialog、Downloads/History/Files 升级', () => {
  it('点击 TorrentCard 本体与列表行本体直接弹出 AddDownloadDialog；点独立评分账单按钮才展开 FilterTracePanel，且 useSiteIcon 拉取真实图标并缓存', async () => {
    const iconDataUri = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=='
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'search/last') {
        return [
          {
            media_info: { title: '葬送的芙莉莲' },
            meta_info: { title: '葬送的芙莉莲', season_episode: 'S01 E01', resource_pix: '1080p' },
            torrent_info: {
              site: 7,
              site_name: 'Mikan',
              title: '[ANi] Frieren - 01 [1080P]',
              enclosure: 'https://mikan.example/01.torrent',
              size: 500 * 1024 * 1024,
              seeders: 120,
              peers: 5,
            },
            filter_decision: {
              passed: true,
              tier_name: 'Tier 1',
              l3_score: 88,
              traces: [{ layer: 'L3', rule_id: 'r1', label: '中字加分', delta: 40, passed: true }],
            },
          },
        ]
      }
      if (path === 'site/icon/7') {
        return { success: true, data: { icon: iconDataUri } }
      }
      if (path === 'download/clients') return [{ name: 'qBittorrent', default: true }]
      return []
    })

    renderSearchPage('/resource')

    const titleEl = await screen.findByText('[ANi] Frieren - 01 [1080P]')

    // useSiteIcon 拉取真实站点图标
    await waitFor(() => {
      const iconImg = screen.getByAltText('Mikan') as HTMLImageElement
      expect(iconImg.src).toBe(iconDataUri)
    })
    expect(getSpy).toHaveBeenCalledWith('site/icon/7', { format: 'json' })

    // 点击卡片本体直接弹出 AddDownloadDialog（不误展开评分账单）
    fireEvent.click(titleEl)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    expect(screen.getByText('添加下载')).toBeInTheDocument()
    expect(screen.queryByText('中字加分')).not.toBeInTheDocument()

    // 关闭弹窗后，点底部独立评分账单按钮才展开 FilterTracePanel，且不弹下载窗
    fireEvent.click(screen.getByRole('button', { name: '取消' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    fireEvent.click(screen.getByTitle('展开规则评分明细（L1-L3）'))
    expect(await screen.findByText('中字加分')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 切列表视图后，点击列表行本体同样直接弹出 AddDownloadDialog，且站点图标命中内存缓存不再重复请求
    fireEvent.click(screen.getByRole('button', { name: '列表视图' }))
    const rowTitle = await screen.findByText('[ANi] Frieren - 01 [1080P]')
    fireEvent.click(rowTitle)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    const iconCalls = getSpy.mock.calls.filter(([p]) => p === 'site/icon/7')
    expect(iconCalls).toHaveLength(1)
  })

  it('AddDownloadDialog 支持 .torrent 上传（Base64 torrent_content）、高级媒体 ID 绑定与 requires_confirmation 应用内确认重试', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'download/clients') return [{ name: 'qBittorrent', default: true }]
      if (path === 'system/setting/Directories') {
        return { success: true, data: { value: [{ name: '电影库', download_path: '/dl/movies' }] } }
      }
      if (path === 'media/search') {
        return [{ source: 'themoviedb', type: '电影', title: '星际穿越', year: '2014', tmdb_id: 157336 }]
      }
      return []
    })

    let addCallCount = 0
    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string, body?: unknown) => {
      if (path === 'download/add') {
        addCallCount += 1
        if (addCallCount === 1) {
          return { success: false, message: '未识别媒体', data: { requires_confirmation: true } }
        }
        return { success: true, data: { body } }
      }
      return { success: true }
    })

    const onSuccess = vi.fn()
    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <AddDownloadDialog open manualMode onOpenChange={vi.fn()} onSuccess={onSuccess} />
      </QueryClientProvider>,
    )

    // 切到 .torrent 文件上传 Tab 并选择文件（Dialog 经由 Portal 挂载在 document.body）
    fireEvent.click(await screen.findByRole('tab', { name: /上传 \.torrent 文件/ }))
    const fileInput = document.body.querySelector('input[type="file"]') as HTMLInputElement
    expect(fileInput).toBeTruthy()
    const fakeTorrent = new File(['d8:announce10:http://a/be'], 'Interstellar.torrent', {
      type: 'application/x-bittorrent',
    })
    fireEvent.change(fileInput, { target: { files: [fakeTorrent] } })
    expect(await screen.findByText('Interstellar.torrent')).toBeInTheDocument()

    // 展开高级媒体绑定，通过 MediaIdSelector 搜索并选中 TMDB 157336
    fireEvent.click(screen.getByRole('button', { name: /高级媒体绑定/ }))
    fireEvent.click(screen.getByRole('button', { name: '搜索 TMDB ID' }))
    const searchInput = await screen.findByPlaceholderText(/输入片名、番名或关键词搜索/)
    fireEvent.change(searchInput, { target: { value: '星际穿越' } })
    fireEvent.submit(searchInput.closest('form')!)
    fireEvent.click(await screen.findByText(/星际穿越/))

    // 提交推送下载 → 首次触发 requires_confirmation → 弹应用内确认框 → 点击仍要下载
    fireEvent.click(screen.getByRole('button', { name: '推送下载' }))
    expect(await screen.findByText('未识别到媒体信息')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '仍要下载' }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledTimes(2)
    })

    const firstPayload = postSpy.mock.calls[0]?.[1] as Record<string, unknown>
    expect(typeof firstPayload.torrent_content).toBe('string')
    expect((firstPayload.torrent_content as string).length).toBeGreaterThan(4)
    expect(firstPayload.media_in).toEqual(expect.objectContaining({ tmdbid: 157336, title: '星际穿越' }))

    const secondPayload = postSpy.mock.calls[1]?.[1] as Record<string, unknown>
    expect(secondPayload.allow_unrecognized).toBe(true)
    expect(onSuccess).toHaveBeenCalledTimes(1)
  })

  it('SearchPage 持久化排序字段与方向到 localStorage 并重新加载恢复', async () => {
    window.localStorage.setItem('MPTorrentsSortField', 'size')
    window.localStorage.setItem('MPTorrentsSortOrder', 'asc')

    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'search/last') {
        return [
          {
            meta_info: { title: '大文件' },
            torrent_info: { site_name: 'A', title: 'Big.mkv', enclosure: 'm1', size: 5_000_000_000, seeders: 10 },
          },
          {
            meta_info: { title: '小文件' },
            torrent_info: { site_name: 'A', title: 'Small.mkv', enclosure: 'm2', size: 500_000_000, seeders: 100 },
          },
        ]
      }
      return []
    })

    renderSearchPage('/resource')
    expect(await screen.findByText('Small.mkv')).toBeInTheDocument()
    // 升序排体积：Small.mkv 应位于 Big.mkv 之前
    const smallEl = screen.getByText('Small.mkv')
    const bigEl = screen.getByText('Big.mkv')
    expect(smallEl.compareDocumentPosition(bigEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('DownloadsPage 下载历史弹窗展示 64×96 海报缩略图并支持分页「加载更多」', async () => {
    const page1 = Array.from({ length: 30 }, (_, i) => ({
      id: i + 1,
      title: `历史任务-${i + 1}`,
      year: '2024',
      type: '电影',
      image: `https://img.example/poster-${i + 1}.jpg`,
      downloader: 'qBittorrent',
      date: '2026-05-01 10:00:00',
    }))
    const page2 = [
      {
        id: 31,
        title: '第二页历史任务',
        year: '2025',
        type: '电视剧',
        image: 'https://img.example/poster-31.jpg',
        downloader: 'qBittorrent',
        date: '2026-05-01 09:00:00',
      },
    ]

    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string, params?: Record<string, unknown>) => {
      if (path === 'download/clients') return [{ name: 'qBittorrent', type: 'qbittorrent', default: true }]
      if (path === 'download/') return []
      if (path === 'history/download') {
        return params?.page === 2 ? page2 : page1
      }
      return []
    })

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <DownloadsPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    fireEvent.click(await screen.findByRole('button', { name: '下载历史' }))
    const img = (await screen.findByAltText('历史任务-1')) as HTMLImageElement
    expect(img.src).toBe('https://img.example/poster-1.jpg')
    expect(img.parentElement?.className).toContain('w-[64px]')
    expect(img.parentElement?.className).toContain('h-[96px]')

    fireEvent.click(await screen.findByRole('button', { name: /加载更多/ }))
    expect(await screen.findByText('第二页历史任务')).toBeInTheDocument()
    expect(getSpy).toHaveBeenCalledWith('history/download', expect.objectContaining({ page: 2, count: 30 }))
  })

  it('HistoryPage 4 选项删除弹窗精确传 deletesrc/deletedest，重新整理弹出 ReorganizeDialog 预填且每页支持 500/1000', async () => {
    const historyRow = {
      id: 901,
      src: '/downloads/Frieren.S01E01.mkv',
      src_storage: 'local',
      dest: '/media/TV/Frieren/S01E01.mkv',
      dest_storage: 'local',
      mode: 'move',
      type: '电视剧',
      title: '葬送的芙莉莲',
      year: '2023',
      tmdbid: 209867,
      seasons: 'S01',
      episodes: 'E01',
      status: true,
      date: '2026-05-01 12:00:00',
    }

    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'history/transfer') {
        return { success: true, data: { list: [historyRow], total: 1 } }
      }
      if (path === 'transfer/name') {
        return { success: true, data: { name: '葬送的芙莉莲 S01E01.mkv' } }
      }
      return []
    })
    const deleteSpy = vi.spyOn(api, 'delete').mockResolvedValue({ success: true })

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect((await screen.findAllByText('葬送的芙莉莲')).length).toBeGreaterThan(0)

    // 每页条数下拉包含 500 与 1000 选项（jsdom 为 Radix Select 补 scrollIntoView）
    const origScrollIntoView = Element.prototype.scrollIntoView
    Element.prototype.scrollIntoView = vi.fn()
    try {
      const pageSizeTrigger = screen.getAllByRole('combobox').find(el => el.tagName === 'BUTTON')
      expect(pageSizeTrigger).toBeTruthy()
      fireEvent.click(pageSizeTrigger!)
      expect(await screen.findByRole('option', { name: '500 条/页' })).toBeInTheDocument()
      expect(screen.getByRole('option', { name: '1000 条/页' })).toBeInTheDocument()
      fireEvent.keyDown(document.activeElement || document.body, { key: 'Escape' })
    } finally {
      Element.prototype.scrollIntoView = origScrollIntoView
    }

    // 勾选单条记录后点击顶部批量「删除」弹出新版分层删除确认面板：默认「仅删除记录」，开启「同时删除媒体库文件」后按钮联动为「删除记录与媒体库文件」并传 deletesrc=false & deletedest=true
    const checkboxes = screen.getAllByRole('checkbox')
    fireEvent.click(checkboxes[1])
    fireEvent.click(screen.getByRole('button', { name: /删除/ }))
    expect(await screen.findByRole('button', { name: /仅删除记录/ })).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: '同时删除源文件' })).toBeInTheDocument()
    const destSwitch = screen.getByRole('switch', { name: '同时删除媒体库文件' })
    expect(destSwitch).toBeInTheDocument()

    fireEvent.click(destSwitch)
    const confirmDestBtn = await screen.findByRole('button', { name: /删除记录与媒体库文件/ })
    fireEvent.click(confirmDestBtn)
    await waitFor(() => {
      expect(deleteSpy).toHaveBeenCalledWith('history/transfer', {
        params: {
          id: 901,
          logid: 901,
          deletesrc: false,
          deletedest: true,
        },
      })
    })

    // 删除完成后选中已清空，重新勾选后点击批量「重新整理」打开全功能 ReorganizeDialog，自动预填 TMDB ID 209867 并调 transfer/name 实时预览
    await waitFor(() => {
      expect(screen.queryByText('删除整理记录')).not.toBeInTheDocument()
    })
    fireEvent.click(screen.getAllByRole('checkbox')[1])
    fireEvent.click(screen.getByRole('button', { name: /重新整理/ }))
    expect(await screen.findByDisplayValue('209867')).toBeInTheDocument()
    expect(await screen.findByText('葬送的芙莉莲 S01E01.mkv')).toBeInTheDocument()
  })

  it('HistoryPage 对齐老版 4 列表头、过滤电影 E00、展示体积/分类、支持分组视图与数字分页条', async () => {
    const movieRow = {
      id: 951,
      src: '/downloads/Your.Name.2016.mkv',
      src_storage: 'local',
      dest: '/media/动画电影/你的名字。 (2016)/你的名字。 (2016).mkv',
      dest_storage: 'local',
      size: 636348006,
      mode: 'link',
      type: '电影',
      category: '动画电影',
      title: '你的名字。',
      year: '2016',
      tmdbid: 372058,
      episodes: 'E00',
      status: true,
      date: '2026-12-10 15:32:00',
    }
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'history/transfer') {
        return { success: true, data: { list: [movieRow], total: 120 } }
      }
      return []
    })

    const qc = makeQueryClient()
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect((await screen.findAllByText('你的名字。')).length).toBeGreaterThan(0)
    // 老版精准 4 列表头
    expect(screen.getByRole('columnheader', { name: '标题' })).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: '路径' })).toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: '状态 / 大小' })).toBeInTheDocument()
    // 电影彻底不展示 E00，展示二级分类与文件大小
    expect(screen.queryByText(/E00/)).not.toBeInTheDocument()
    expect(screen.getAllByText('动画电影').length).toBeGreaterThan(0)
    expect(screen.getAllByText(/606\.87 MB/).length).toBeGreaterThan(0)
    // 明确文字的「分组视图」切换与数字分页条（total=120, pageSize=50 -> 3 页）
    expect(screen.getByRole('button', { name: '切换分组视图' })).toHaveTextContent('分组视图')
    const page2Btn = screen.getByRole('button', { name: '2' })
    fireEvent.click(page2Btn)
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('history/transfer', expect.objectContaining({ page: 2, count: 50 }))
    })
  })

  it('FilesPage 原地刮削调 POST media/scrape/{storage}（不走移动整理），支持 recognize_file、重命名自动推荐、带认证下载与图片预览', async () => {
    const fileList = [
      {
        storage: 'local',
        type: 'file',
        name: 'Frieren.S01E01.mkv',
        path: '/media/Frieren.S01E01.mkv',
        size: 1024 * 1024,
        extension: 'mkv',
      },
      {
        storage: 'local',
        type: 'file',
        name: 'poster.jpg',
        path: '/media/poster.jpg',
        size: 64 * 1024,
        extension: 'jpg',
      },
    ]

    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'system/setting/public/Storages') {
        return { data: { value: [{ type: 'local', name: '本地存储' }] } }
      }
      if (path === 'media/recognize_file') {
        return {
          success: true,
          media_info: { title: '葬送的芙莉莲', year: '2023', type: '电视剧', tmdb_id: 209867 },
          meta_info: { season_episode: 'S01E01' },
        }
      }
      if (path === 'transfer/name') {
        return { success: true, data: { name: '葬送的芙莉莲 - S01E01.mkv' } }
      }
      return { data: { value: [] } }
    })

    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string) => {
      if (path === 'storage/list') return fileList
      if (path === 'media/scrape/local') return { success: true, message: '原地刮削完成' }
      return { success: true }
    })

    const rawReqSpy = vi.spyOn(clientModule, 'apiRequest').mockResolvedValue(
      new Response(new Blob(['fake-image-bytes'], { type: 'image/jpeg' }), { status: 200 }),
    )
    const origCreateObjectURL = URL.createObjectURL
    const origRevokeObjectURL = URL.revokeObjectURL
    const createUrlSpy = vi.fn(() => 'blob:mock-preview')
    const revokeUrlSpy = vi.fn()
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, writable: true, value: createUrlSpy })
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, writable: true, value: revokeUrlSpy })

    try {
      const qc = makeQueryClient()
      render(
        <QueryClientProvider client={qc}>
          <MemoryRouter>
            <FilesPage />
          </MemoryRouter>
        </QueryClientProvider>,
      )

      expect(await screen.findByText('Frieren.S01E01.mkv')).toBeInTheDocument()

      // 1. 点击行内「原地刮削」打开独立 ScrapeDialog，不调用 transfer/manual，提交调 POST media/scrape/local
      const scrapeBtns = screen.getAllByRole('button', { name: /^原地刮削/ })
      fireEvent.click(scrapeBtns[0])
      expect(await screen.findByText('原地刮削元数据')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: '开始原地刮削' }))
      await waitFor(() => {
        expect(postSpy).toHaveBeenCalledWith(
          'media/scrape/local',
          expect.objectContaining({ path: '/media/Frieren.S01E01.mkv', storage: 'local' }),
          expect.anything(),
        )
      })
      expect(postSpy).not.toHaveBeenCalledWith('transfer/manual', expect.anything())

      // 2. 从行内「更多操作」点击「识别媒体」调 GET media/recognize_file?path=...
      const openRowMoreMenu = async (fileName: string) => {
        const moreBtn = screen.getAllByRole('button', { name: `更多操作：${fileName}` })[0]
        fireEvent.keyDown(moreBtn, { key: 'Enter' })
      }
      await openRowMoreMenu('Frieren.S01E01.mkv')
      fireEvent.click(await screen.findByRole('menuitem', { name: /识别媒体/ }))
      await waitFor(() => {
        expect(getSpy).toHaveBeenCalledWith('media/recognize_file', { path: '/media/Frieren.S01E01.mkv' })
      })
      expect(await screen.findByText('葬送的芙莉莲')).toBeInTheDocument()
      fireEvent.click(screen.getAllByRole('button', { name: '关闭' })[0])

      // 3. 从行内「更多操作」点击「重命名」弹窗内「自动识别推荐名」调 GET transfer/name 并回填输入框
      await openRowMoreMenu('Frieren.S01E01.mkv')
      fireEvent.click(await screen.findByRole('menuitem', { name: /重命名/ }))
      fireEvent.click(await screen.findByRole('button', { name: /自动识别推荐名/ }))
      expect(await screen.findByDisplayValue('葬送的芙莉莲 - S01E01.mkv')).toBeInTheDocument()
      fireEvent.click(screen.getByRole('button', { name: '取消' }))

      // 4. 图片内联预览通过带认证 apiRequest('storage/image', ..., { rawResponse: true }) 生成 Blob URL
      await openRowMoreMenu('poster.jpg')
      fireEvent.click(await screen.findByRole('menuitem', { name: /预览图片/ }))
      await waitFor(() => {
        expect(rawReqSpy).toHaveBeenCalledWith(
          'storage/image',
          expect.objectContaining({
            params: { storage: 'local', path: '/media/poster.jpg' },
            rawResponse: true,
          }),
        )
      })
      expect(createUrlSpy).toHaveBeenCalled()
      expect(await screen.findByAltText('poster.jpg')).toHaveAttribute('src', 'blob:mock-preview')
      fireEvent.click(screen.getAllByRole('button', { name: '关闭' })[0])

      // 5. 文件下载通过带认证 apiRequest('storage/download', ..., { rawResponse: true }) 触发
      await openRowMoreMenu('Frieren.S01E01.mkv')
      fireEvent.click(await screen.findByRole('menuitem', { name: /下载文件/ }))
      await waitFor(() => {
        expect(rawReqSpy).toHaveBeenCalledWith(
          'storage/download',
          expect.objectContaining({
            params: { storage: 'local', path: '/media/Frieren.S01E01.mkv' },
            rawResponse: true,
          }),
        )
      })
      cleanup()
    } finally {
      Object.defineProperty(URL, 'createObjectURL', { configurable: true, writable: true, value: origCreateObjectURL })
      Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, writable: true, value: origRevokeObjectURL })
    }
  })

  it('TorrentCard 卡片对齐、语义微色标签上限收敛（6 + +N）与 +N 源原地展开/收起', async () => {
    const multiSourceItems = [
      {
        media_info: { title: '葬送的芙莉莲' },
        meta_info: {
          title: '葬送的芙莉莲',
          season_episode: 'S01 E12',
          resource_pix: '2160p',
          resource_type: 'WEB-DL',
          resource_effect: 'HDR',
          video_encode: 'HEVC',
          web_source: 'CR',
          resource_team: 'ANi',
        },
        torrent_info: {
          site: 1,
          site_name: 'Mikan',
          title: '[ANi] Frieren - 12 [2160p][HDR][WEB-DL][CHT][HEVC][10bit]',
          description: '简体繁体双语特效字幕 4K HDR 版',
          enclosure: 'https://mikan.example/12.torrent',
          page_url: 'https://mikan.example/detail/12',
          size: 1600 * 1024 * 1024,
          seeders: 210,
          peers: 15,
          downloadvolumefactor: 0,
          uploadvolumefactor: 1,
          labels: ['中字', '特效', '国语', '高码', '完结'],
        },
      },
      {
        media_info: { title: '葬送的芙莉莲' },
        meta_info: {
          title: '葬送的芙莉莲',
          season_episode: 'S01 E12',
          resource_pix: '2160p',
          resource_type: 'WEB-DL',
          resource_effect: 'HDR',
          video_encode: 'HEVC',
          web_source: 'CR',
          resource_team: 'ANi',
        },
        torrent_info: {
          site: 2,
          site_name: 'Audiences',
          title: '[ANi] Frieren - 12 [2160p][HDR][WEB-DL][CHT][HEVC][10bit]',
          enclosure: 'https://aud.example/12.torrent',
          page_url: 'https://aud.example/detail/12',
          size: 1600 * 1024 * 1024,
          seeders: 96,
          peers: 4,
          downloadvolumefactor: 0.5,
          uploadvolumefactor: 1,
          labels: ['中字'],
        },
      },
    ]

    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'search/last') return multiSourceItems
      return []
    })

    const { container } = renderSearchPage('/resource')

    expect(await screen.findByText('[ANi] Frieren - 12 [2160p][HDR][WEB-DL][CHT][HEVC][10bit]')).toBeInTheDocument()

    // 外层网格使用 items-stretch，保证同排卡片等高齐平
    const gridEl = container.querySelector('.grid.items-stretch')
    expect(gridEl).toBeTruthy()

    // 标签超过 6 枚时自动收敛并展示 +N 胶囊，且中字/分辨率具语义微色区分
    expect(screen.getByText(/^\+\d+$/)).toBeInTheDocument()
    const pixChip = screen.getByText('2160p')
    const subChip = screen.getByText('中字')
    expect(pixChip.className).toContain('status-info')
    expect(subChip.className).toContain('status-ok')

    // 聚合多源紧凑展示「+1 源」胶囊，点击原地展开同源站点列表，再点收起
    const moreBtn = screen.getByRole('button', { name: /\+1 源/ })
    expect(screen.queryByText('Audiences')).not.toBeInTheDocument()
    fireEvent.click(moreBtn)
    expect(await screen.findByText('Audiences')).toBeInTheDocument()
    fireEvent.click(moreBtn)
    await waitFor(() => {
      expect(screen.queryByText('Audiences')).not.toBeInTheDocument()
    })
  })

  it('AppShell 通知中心：紧凑卡片、语义色微标、正文去空行浓缩展示与点击原地展开/收起', async () => {
    const prevToken = useAuthStore.getState().token
    useAuthStore.setState({ token: 'test-token' })
    const nowIso = new Date().toISOString()
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'message/notification') {
        return [
          {
            id: 11,
            mtype: '整理入库',
            title: '葬送的芙莉莲 第 10 集已整理入库（含字幕与 NFO 元数据）',
            text: '\n\n集数：S01 E10\n\n画质：1080p WEB-DL\n大小：1.24 GB\n站点：Mikan\n完整路径：/media/Anime/Frieren/S01E10.mkv',
            image: 'https://img.example/frieren.jpg',
            date: nowIso,
          },
          {
            id: 12,
            mtype: '资源下载',
            title: '迷宫饭 S01E05 开始下载',
            text: '集数：S01 E05\n站点：Audiences\n大小：850 MB',
            date: nowIso,
          },
          {
            id: 13,
            mtype: '订阅',
            title: '新增订阅：进击的巨人 最终季',
            text: '用户：admin\n自动追更已开启',
            date: nowIso,
          },
          {
            id: 14,
            mtype: '系统告警',
            title: '站点签到异常',
            text: '连接超时，将在下轮自动重试',
            date: nowIso,
          },
        ]
      }
      if (path.includes('logging/scopes')) return { scopes: [] }
      return []
    })

    try {
      const qc = makeQueryClient()
      render(
        <QueryClientProvider client={qc}>
          <MemoryRouter initialEntries={['/']}>
            <Routes>
              <Route path="/" element={<AppShell />}>
                <Route index element={<div>home</div>} />
              </Route>
            </Routes>
          </MemoryRouter>
        </QueryClientProvider>,
      )

      fireEvent.click(screen.getByRole('button', { name: '打开通知中心' }))

      // 顶部未读数徽章（限定在通知中心 Popover 内断言，避免与侧栏分组文案碰撞）
      const unreadBadge = await screen.findByText('4 未读')
      const popoverRoot = unreadBadge.closest('[role="dialog"]') as HTMLElement
      expect(popoverRoot).toBeTruthy()
      const scoped = within(popoverRoot)

      // 收起态正文去除多余空行并浓缩展示集数/画质/大小/站点
      expect(scoped.getByText(/集数：S01 E10 · 画质：1080p WEB-DL · 大小：1\.24 GB/)).toBeInTheDocument()

      // 分类语义色微标区分（整理入库翠绿 / 资源下载天蓝 / 订阅紫 / 系统告警琥珀）
      const organizeBadge = scoped.getByText('整理入库')
      const downloadBadge = scoped.getByText('资源下载')
      const subBadge = scoped.getByText('订阅')
      const warnBadge = scoped.getByText('系统告警')
      expect(organizeBadge.className).toContain('status-ok')
      expect(downloadBadge.className).toContain('status-info')
      expect(subBadge.className).toContain('accent')
      expect(warnBadge.className).toContain('status-warn')

      // 点击单条通知原地平滑展开完整多行正文，再点收起
      const firstItem = scoped.getByText(/葬送的芙莉莲 第 10 集已整理入库/).closest('button')!
      expect(firstItem).toHaveAttribute('aria-expanded', 'false')
      fireEvent.click(firstItem)
      expect(firstItem).toHaveAttribute('aria-expanded', 'true')
      expect(scoped.getByText(/完整路径：\/media\/Anime\/Frieren\/S01E10\.mkv/)).toBeInTheDocument()

      // 一键全部已读后消除未读徽章
      fireEvent.click(scoped.getByRole('button', { name: /全部已读/ }))
      await waitFor(() => {
        expect(scoped.queryByText('4 未读')).not.toBeInTheDocument()
      })
    } finally {
      useAuthStore.setState({ token: prevToken })
    }
  })

  it('Search 模块 P0/P1/P2 回归：SSE 报错渲染 QueryErrorState、TorrentCard 消除嵌套与隐私抑制、AddDownloadDialog 脏态拦截与批量部分失败重试', async () => {
    // 1. SSE 报错且无结果时展示 QueryErrorState 而非「暂无搜索结果」
    vi.spyOn(api, 'get').mockResolvedValue([])
    vi.spyOn(sseModule, 'createFetchSSE').mockImplementation((_path, opts) => {
      queueMicrotask(() => {
        opts.onEvent({ event: 'error', data: JSON.stringify({ message: '索引器响应超时' }) })
      })
      return { close: vi.fn(), getLastEventId: () => undefined }
    })
    const rErr = renderSearchPage('/resource?keyword=Frieren&area=title')
    expect(await screen.findByText('资源搜索失败')).toBeInTheDocument()
    expect(screen.getByText('索引器响应超时')).toBeInTheDocument()
    expect(screen.queryByText('暂无搜索结果')).not.toBeInTheDocument()
    rErr.unmount()

    // 2. TorrentCard 语义 article 容器 + 批量模式独立 checkbox 且禁用单卡下载 + 隐私态抑制原生 title
    useUIStore.setState({ privacyMode: true })
    try {
      vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
        if (path === 'search/last') {
          return [
            {
              media_info: { title: '葬送的芙莉莲' },
              meta_info: { title: '葬送的芙莉莲', resource_pix: '1080p' },
              torrent_info: {
                site_name: 'PrivateSite',
                title: 'Frieren.S01E01.1080p',
                enclosure: 'https://priv.example/1.torrent',
                size: 1024 * 1024 * 1024,
                seeders: 50,
                peers: 2,
              },
            },
          ]
        }
        return []
      })
      const rCard = renderSearchPage('/resource')
      const titleBtn = await screen.findByRole('button', { name: 'Frieren.S01E01.1080p' })
      expect(titleBtn.className).toContain('mp-privacy')
      expect(titleBtn.getAttribute('title')).toBeNull()
      expect(titleBtn.closest('article')).toBeTruthy()

      // 进入批量模式：独立 checkbox 出现且单卡下载按钮禁用
      fireEvent.click(screen.getByRole('button', { name: '批量选择资源' }))
      const cb = await screen.findByRole('checkbox', { name: /选择资源/ })
      expect(cb).toHaveAttribute('aria-checked', 'false')
      fireEvent.click(cb)
      expect(cb).toHaveAttribute('aria-checked', 'true')
      expect(screen.getByRole('button', { name: '下载' })).toBeDisabled()
      rCard.unmount()
    } finally {
      useUIStore.setState({ privacyMode: false })
    }

    // 3. AddDownloadDialog 手动模式脏态拦截 + 预设批量部分失败保留失败项与原因并支持重试
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'download/clients') return [{ name: 'qBittorrent', default: true }]
      return []
    })
    const onOpenChange = vi.fn()
    const qc = makeQueryClient()
    const rDirty = render(
      <QueryClientProvider client={qc}>
        <AddDownloadDialog open manualMode onOpenChange={onOpenChange} />
      </QueryClientProvider>,
    )
    fireEvent.change(screen.getByLabelText('种子或磁力链接'), {
      target: { value: 'magnet:?xt=urn:btih:abcdef123456' },
    })
    fireEvent.click(screen.getByRole('button', { name: '取消' }))
    expect(await screen.findByText('放弃未推送的下载配置？')).toBeInTheDocument()
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    fireEvent.click(screen.getByRole('button', { name: '放弃并关闭' }))
    expect(onOpenChange).toHaveBeenCalledWith(false)
    rDirty.unmount()

    let batchCall = 0
    vi.spyOn(api, 'post').mockImplementation(async () => {
      batchCall += 1
      if (batchCall === 1) return { success: true }
      return { success: false, message: '种子已存在于队列' }
    })
    const batchClose = vi.fn()
    const batchSuccess = vi.fn()
    const qc2 = makeQueryClient()
    const rBatch = render(
      <QueryClientProvider client={qc2}>
        <AddDownloadDialog
          open
          onOpenChange={batchClose}
          onSuccess={batchSuccess}
          items={[
            {
              meta_info: { title: '片A' },
              media_info: { title: '片A' },
              torrent_info: { title: 'Torrent-OK', enclosure: 'm1', size: 100, seeders: 10, peers: 1 },
            },
            {
              meta_info: { title: '片B' },
              media_info: { title: '片B' },
              torrent_info: { title: 'Torrent-FAIL', enclosure: 'm2', size: 200, seeders: 5, peers: 1 },
            },
          ]}
        />
      </QueryClientProvider>,
    )
    fireEvent.click(screen.getByRole('button', { name: '批量开始下载 (2)' }))
    expect(await screen.findByText('种子已存在于队列')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '重试失败项 (1)' })).toBeInTheDocument()
    expect(batchClose).not.toHaveBeenCalledWith(false)
    expect(batchSuccess).toHaveBeenCalledTimes(1)
    rBatch.unmount()
  })
})
