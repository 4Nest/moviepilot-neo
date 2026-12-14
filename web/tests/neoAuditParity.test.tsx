import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'

vi.hoisted(() => {
  const store = new Map<string, string>()
  const mockStorage: Storage = {
    get length() {
      return store.size
    },
    clear: () => store.clear(),
    getItem: (k: string) => (store.has(k) ? store.get(k)! : null),
    key: (i: number) => Array.from(store.keys())[i] ?? null,
    removeItem: (k: string) => {
      store.delete(k)
    },
    setItem: (k: string, v: string) => {
      store.set(k, String(v))
    },
  }
  Object.defineProperty(globalThis, 'localStorage', { value: mockStorage, configurable: true })
})

import { toast } from '@/design-system'
import * as apiClientModule from '@/lib/api/client'
import { api } from '@/lib/api/client'
import type { SubscribeItem } from '@/lib/api/types'
import SubscribePage from '@/features/subscribe/SubscribePage'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import DiscoverPage from '@/features/discover/DiscoverPage'
import MediaDetailPage from '@/features/media/MediaDetailPage'
import FilesPage from '@/features/files/FilesPage'
import SitesPage from '@/features/sites/SitesPage'
import SettingsPage from '@/features/settings/SettingsPage'
import CloudWorkbenchPage from '@/features/cloud/CloudWorkbenchPage'
import ProfilePage from '@/features/profile/ProfilePage'
import { LogConsolePanel } from '@/features/logs/LogConsolePanel'
import DownloadsPage from '@/features/downloads/DownloadsPage'
import HistoryPage from '@/features/history/HistoryPage'

function renderWithRouter(ui: React.ReactElement, initialEntries: string[] = ['/']) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={initialEntries}>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('老 Neo 逐页对标审计 P0 + P1 清零回归验证', () => {
  it('1. 订阅编辑清空字段显式传 "" / []，普通剧集不展示衍生内容变体，且 ?id= 自动打开编辑、订阅历史支持查询删除、热门订阅已移除', async () => {
    const richSub: SubscribeItem = {
      id: 301,
      name: '葬送的芙莉莲',
      year: '2023',
      type: '电视剧',
      tmdbid: 209867,
      season: 1,
      state: 'R',
      keyword: 'Frieren',
      sites: [1],
      filter_groups: ['番剧优选'],
      downloader: 'qB-Main',
      save_path: '/downloads/anime',
      include: 'ANi|LoliHouse',
      exclude: 'CAM',
      release_group: 'ANi',
      episode_offset: 'EP-1',
      target_storage: 'u115',
      user_note: '原备注',
    }
    const putSpy = vi.spyOn(api, 'put').mockResolvedValue({ success: true })
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'site/') return [{ id: 1, name: 'Mikan', domain: 'mikan.me', url: 'https://mikan.me', is_active: true }]
      if (path === 'system/setting/StructuredFilterProfiles') return { data: { value: [{ name: '番剧优选' }] } }
      if (path === 'subscribe/') return [richSub]
      if (path === 'subscribe/calendar') return []
      if (path.startsWith('subscribe/history/')) {
        return [{ id: 88, name: '进击的巨人', year: '2013', type: '电视剧', season: 1, date: '2026-04-01' }]
      }
      if (path === 'subscribe/popular') {
        return [{ title: '迷宫饭', year: '2024', type: '电视剧', tmdbid: 204832, vote_average: 8.6, subscribed: true }]
      }
      return []
    })
    const delSpy = vi.spyOn(api, 'delete').mockResolvedValue({ success: true })
    vi.spyOn(window, 'confirm').mockReturnValue(true)

    // 1a. 编辑态清空字段提交
    const { unmount } = renderWithRouter(<SubscribeFormDialog open onOpenChange={vi.fn()} subscribe={richSub} />)
    fireEvent.change(screen.getByDisplayValue('Frieren'), { target: { value: '' } })
    fireEvent.change(screen.getByDisplayValue('/downloads/anime'), { target: { value: '' } })
    fireEvent.change(screen.getByDisplayValue('原备注'), { target: { value: '' } })
    fireEvent.click(await screen.findByRole('button', { name: '移除 Mikan' }))
    // 优先级过滤规则组已提至「基本」Tab 紧凑多选 Combobox，支持点击芯片内移除按钮直接清空
    fireEvent.click(await screen.findByRole('button', { name: '移除 番剧优选' }))
    fireEvent.click(screen.getByRole('tab', { name: /高级/ }))
    // 普通剧集/番剧不应显示「包含衍生内容变体」
    expect(screen.queryByText('包含衍生内容变体')).not.toBeInTheDocument()
    fireEvent.change(screen.getByDisplayValue('ANi|LoliHouse'), { target: { value: '' } })
    fireEvent.change(screen.getByDisplayValue('ANi'), { target: { value: '' } })
    fireEvent.change(screen.getByDisplayValue('CAM'), { target: { value: '' } })
    fireEvent.change(screen.getByDisplayValue('EP-1'), { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: '保存修改' }))

    await waitFor(() => expect(putSpy).toHaveBeenCalledTimes(1))
    const [, editPayload] = putSpy.mock.calls[0] as [string, Record<string, unknown>]
    expect(editPayload.sites).toEqual([])
    expect(editPayload.filter_groups).toEqual([])
    expect(editPayload.keyword).toBe('')
    expect(editPayload.save_path).toBe('')
    expect(editPayload.user_note).toBe('')
    expect(editPayload.include).toBe('')
    expect(editPayload.exclude).toBe('')
    expect(editPayload.release_group).toBe('')
    expect(editPayload.episode_offset).toBe('')
    unmount()

    // 1b. SubscribePage ?id=301 自动打开编辑弹窗 + 订阅历史（热门订阅 Tab 已删除）
    renderWithRouter(<SubscribePage />, ['/subscribe?id=301'])
    expect(await screen.findByRole('heading', { name: '编辑订阅' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '取消' }))
    await waitFor(() => expect(screen.queryByRole('heading', { name: '编辑订阅' })).not.toBeInTheDocument())

    fireEvent.keyDown(screen.getByRole('button', { name: '订阅工具菜单' }), { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /订阅历史/ }))
    expect(await screen.findByText('进击的巨人')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /删除订阅历史 进击的巨人/ }))
    fireEvent.click(await screen.findByRole('button', { name: '删除归档记录' }))
    await waitFor(() => expect(delSpy).toHaveBeenCalledWith('subscribe/history/88'))
    fireEvent.click(screen.getAllByRole('button', { name: '关闭' })[0])

    expect(screen.queryByRole('tab', { name: /热门订阅/ })).not.toBeInTheDocument()
  })

  it('2. 发现页剧集筛选使用 first_air_date/TV Genre/年代区间/评分透传，且已订阅点击进入编辑而非新建；MediaDetailPage 调真实 TMDB 推荐接口', async () => {
    const existingSub: SubscribeItem = {
      id: 401,
      name: '葬送的芙莉莲',
      year: '2023',
      type: '电视剧',
      tmdbid: 209867,
      season: 1,
      state: 'R',
    }
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'subscribe/') return [existingSub]
      if (path === 'discover/tmdb_movies' || path === 'discover/tmdb_tvs') {
        return [{ title: '葬送的芙莉莲', year: '2023', type: '电视剧', tmdb_id: 209867, vote_average: 8.9, source: 'tmdb' }]
      }
      if (path === 'media/tmdb%3A209867') {
        return { title: '葬送的芙莉莲', year: '2023', type: '电视剧', tmdb_id: 209867, season_info: [{ season_number: 1, episode_count: 28 }] }
      }
      if (path === 'tmdb/recommend/209867/tv') {
        return [{ title: '迷宫饭', year: '2024', type: '电视剧', tmdb_id: 204832 }]
      }
      if (path === 'tmdb/similar/209867/tv') {
        return [{ title: '药屋少女的呢喃', year: '2023', type: '电视剧', tmdb_id: 210506 }]
      }
      return []
    })

    const { unmount } = renderWithRouter(<DiscoverPage />, ['/discover'])
    fireEvent.click(screen.getByRole('button', { name: '电视剧' }))
    fireEvent.click(screen.getByRole('button', { name: '首播时间' }))
    fireEvent.click(screen.getByRole('button', { name: /^筛选/ }))
    fireEvent.click(screen.getByRole('button', { name: '动作冒险' }))
    fireEvent.click(screen.getByRole('button', { name: '2010s' }))
    fireEvent.change(screen.getByLabelText('最低评分'), { target: { value: '7.5' } })

    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        'discover/tmdb_tvs',
        expect.objectContaining({
          sort_by: 'first_air_date.desc',
          with_genres: '10759',
          date_gte: '2010-01-01',
          date_lte: '2019-12-31',
          'vote_average.gte': 7.5,
        }),
      )
    })
    const lastTvCall = getSpy.mock.calls.filter(c => c[0] === 'discover/tmdb_tvs').pop()
    expect((lastTvCall?.[1] as Record<string, unknown>)?.year).toBeUndefined()

    // 点击已订阅卡片 → 应打开「编辑订阅」而非空白新建
    const cardTitle = await screen.findByText('葬送的芙莉莲')
    const cardWrapper = cardTitle.closest('.select-none')!
    fireEvent.mouseEnter(cardWrapper)
    fireEvent.click(await screen.findByRole('button', { name: /已订阅 葬送的芙莉莲/ }))
    expect(await screen.findByRole('heading', { name: '编辑订阅' })).toBeInTheDocument()
    unmount()

    // MediaDetailPage 优先调 tmdb/recommend & tmdb/similar，绝不调全局热门榜
    renderWithRouter(
      <Routes>
        <Route path="/media/:id" element={<MediaDetailPage />} />
      </Routes>,
      ['/media/tmdb%3A209867?type=%E7%94%B5%E8%A7%86%E5%89%A7'],
    )
    expect(await screen.findByText('相关推荐')).toBeInTheDocument()
    expect(await screen.findByText('相似影视')).toBeInTheDocument()
    expect(getSpy).toHaveBeenCalledWith('tmdb/recommend/209867/tv')
    expect(getSpy).toHaveBeenCalledWith('tmdb/similar/209867/tv')
    expect(getSpy).not.toHaveBeenCalledWith('recommend/tmdb_tvs')

    // 点击主按钮「已订阅」进入编辑弹窗
    const subButtons = screen.getAllByRole('button', { name: /已订阅/ })
    fireEvent.click(subButtons[0])
    expect(await screen.findByRole('heading', { name: '编辑订阅' })).toBeInTheDocument()
  })

  it('3. 文件管理 115 目录钻取透传 fileid，手动整理仅传 dest_root 并兼容 src / target_path 预览', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({ data: { value: [] } })
    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string, body?: any) => {
      if (path === 'storage/list') {
        if (body?.fileid === 'cid-anime') {
          return [
            { storage: 'u115', type: 'file', name: 'ep01.mkv', path: '/动漫/ep01.mkv', fileid: 'fid-1', size: 1024 },
          ]
        }
        return [{ storage: 'u115', type: 'dir', name: '动漫', path: '/动漫', fileid: 'cid-anime', size: 0 }]
      }
      if (path === 'transfer/manual') {
        return {
          success: true,
          data: {
            items: [{ src: '/动漫/ep01.mkv', target_path: '番剧/芙莉莲/S01E01.mkv' }],
          },
        }
      }
      return { success: true }
    })

    renderWithRouter(<FilesPage />)
    const dirBtns = await screen.findAllByRole('button', { name: '动漫' })
    fireEvent.click(dirBtns[0])

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'storage/list',
        expect.objectContaining({ path: '/动漫', fileid: 'cid-anime' }),
      )
    })

    const fileBtn = await screen.findByRole('button', { name: 'ep01.mkv' })
    fireEvent.click(fileBtn)
    expect(await screen.findByText('/动漫/ep01.mkv')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /^整理$/ }))
    expect(await screen.findByRole('heading', { name: '手动整理' })).toBeInTheDocument()
    // 单文件模式已去除重复的「预览重命名」按钮，默认自动按系统目录规则整理（不强塞 dest_root 且无 target_path）
    expect(screen.queryByRole('button', { name: '预览重命名' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '执行整理' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'transfer/manual',
        expect.objectContaining({
          src_storage: 'u115',
          fileitems: [expect.objectContaining({ path: '/动漫/ep01.mkv', fileid: 'fid-1' })],
        }),
      )
    })
    const transferCall = postSpy.mock.calls.find(c => c[0] === 'transfer/manual')
    expect(transferCall?.[1]).not.toHaveProperty('target_path')
    expect((transferCall?.[1] as Record<string, unknown>)?.dest_root).toBeFalsy()
  })

  it('4. 站点管理单站刷新调 site/userdata/refresh 且兼容 auth 结构；设置中心 CookieCloud 双键分离、测试调 download/test、ScrapingSwitchs 回显', async () => {
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })
    const putSpy = vi.spyOn(api, 'put').mockResolvedValue({ success: true })
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'site/') {
        return [{ id: 12, name: '观众', domain: 'audiences.me', url: 'https://audiences.me', is_active: true, note: { cookiecloud_blacklist: false } }]
      }
      if (path === 'site/auth') {
        return {
          status: { authenticated: true, auth_level: 2, primary_site: 'audiences' },
          sites: { audiences: { name: '观众', params: { uid: { name: '用户 ID' } } } },
          available_sites: [{ key: 'audiences', name: '观众', label: '观众' }],
        }
      }
      if (path === 'download/clients') return [{ name: 'qB-Main', type: 'qbittorrent', default: true }]
      if (path === 'download/test') return { success: false, message: 'qB 认证失败' }
      if (path === 'system/env') {
        return {
          data: {
            COOKIECLOUD_HOST: 'https://cc.test',
            COOKIECLOUD_KEY: 'uuid-1234',
            COOKIECLOUD_PASSWORD: 'e2e-password',
            PLEX_LOCAL_REFRESH: true,
          },
        }
      }
      if (path === 'system/setting/Downloaders') {
        return { data: { value: [{ name: 'qB-Main', type: 'qbittorrent', default: true, enabled: true, config: { host: 'http://qb:8080' } }] } }
      }
      if (path === 'system/setting/ScrapingSwitchs') {
        return { data: { value: { movie_nfo: 'overwrite' } } }
      }
      if (path === 'transfer/name') {
        return { success: true, data: { name: '沙丘2 (2024)/Dune.2024.2160p.mkv' } }
      }
      return []
    })
    const errSpy = vi.spyOn(toast, 'error')

    // 4a. SitesPage 单站同步数据（收口至卡片更多菜单）& 黑名单纳入草稿随保存提交 + 站点配置 Tab（CookieCloud 双键分离 + 立即复验）
    const { unmount } = renderWithRouter(<SitesPage />, ['/sites'])
    expect(await screen.findByText('观众')).toBeInTheDocument()
    const siteMoreBtn = screen.getByRole('button', { name: '观众 更多操作' })
    fireEvent.keyDown(siteMoreBtn, { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /同步数据/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('site/userdata/refresh', { domain: 'audiences.me' })
    })
    fireEvent.click(screen.getByTitle('编辑站点'))
    expect(await screen.findByText('CookieCloud 黑名单')).toBeInTheDocument()
    const blacklistSwitch = screen.getByRole('switch', { name: 'CookieCloud 黑名单' })
    fireEvent.click(blacklistSwitch)
    // 黑名单纳入草稿，拨动开关尚未写库，点击「保存」后随 PUT site/ 原子落库
    expect(postSpy).not.toHaveBeenCalledWith('site/12/cookiecloud-blacklist', { blacklist: true })
    fireEvent.click(screen.getByRole('button', { name: /^保存$/ }))
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith(
        'site/',
        expect.objectContaining({
          id: 12,
          note: expect.objectContaining({ cookiecloud_blacklist: true }),
        }),
      )
    })

    // 切到「站点配置」Tab：验证 CookieCloud 双键分离 + 认证复验调 site/auth/reverify
    fireEvent.click(screen.getByRole('tab', { name: /站点配置/ }))
    expect(await screen.findByDisplayValue('uuid-1234')).toBeInTheDocument()
    expect(screen.getByDisplayValue('e2e-password')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /复验/ }))
    await waitFor(() => expect(postSpy).toHaveBeenCalledWith('site/auth/reverify'))

    fireEvent.click(screen.getAllByRole('button', { name: /^保存$/ })[0])
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/env',
        expect.objectContaining({
          COOKIECLOUD_KEY: 'uuid-1234',
          COOKIECLOUD_PASSWORD: 'e2e-password',
        }),
      )
    })
    unmount()

    // 4b. SettingsPage 去重验证（无重复站点认证卡）+ 下载器测活 + ScrapingSwitchs 回显 + 实时模板面包屑预览
    renderWithRouter(<SettingsPage />, ['/settings'])
    expect(await screen.findByTitle('连通测活')).toBeInTheDocument()
    expect(document.getElementById('sec-system-auth-network')).toBeNull()

    // 下载器测试调 download/test 且拦截 success: false
    fireEvent.click(screen.getByTitle('连通测活'))
    await waitFor(() => expect(getSpy).toHaveBeenCalledWith('download/test', { name: 'qB-Main' }))
    expect(errSpy).toHaveBeenCalledWith('qB 认证失败')

    // 高级设置拉取并回显 ScrapingSwitchs
    fireEvent.click(screen.getByRole('button', { name: /高级设置/ }))
    await waitFor(() => expect(getSpy).toHaveBeenCalledWith('system/setting/ScrapingSwitchs'))
    fireEvent.click(screen.getByRole('button', { name: /取消/ }))

    // 目录 Tab 实时预览调 GET transfer/name 并按路径面包屑呈现
    fireEvent.click(screen.getByRole('tab', { name: '存储 & 目录' }))
    expect(await screen.findByText('沙丘2 (2024)')).toBeInTheDocument()
    expect(screen.getByText('Dune.2024.2160p.mkv')).toBeInTheDocument()
  })

  it('5. 云盘工作台兼容 tripped/qos 熔断结构与 STRM 12 分区 name/total/dead/orphaned 字段', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'cloud/guard') {
        return {
          tripped: true,
          reason: '触发 429 频率保护',
          cooldown_end: '2026-12-10T15:30:00Z',
          frozen_p1_p2: true,
          qos: { p0_executed: 42, p1_executed: 5, p2_executed: 9, frozen_hits: 3 },
        }
      }
      if (path === 'cloud/strm/audit') {
        return { success: true, libraries: [{ name: '日番动漫', total: 120, dead: 2, orphaned: 1 }] }
      }
      return []
    })

    renderWithRouter(<CloudWorkbenchPage />, ['/cloud'])
    expect(await screen.findByText('冷却保护中')).toBeInTheDocument()
    expect(screen.getByText(/触发 429 频率保护/)).toBeInTheDocument()

    fireEvent.mouseDown(screen.getByRole('tab', { name: /STRM 维护/ }))
    fireEvent.click(screen.getByRole('tab', { name: /STRM 维护/ }))
    expect(await screen.findByText('2 / 1')).toBeInTheDocument()
  })

  it('6. 个人中心 MFA 载荷与密码确认、日志导出 ?format=log、下载管理多行批量与 0% 进度条、整理历史 ?search= 筛选', async () => {
    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string) => {
      if (path === 'mfa/otp/disable') return { success: false, message: '密码错误' }
      return { success: true }
    })
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'user/current') return { id: 1, name: 'admin', is_superuser: true, is_otp: true }
      if (path === 'mfa/passkey/list') return { success: true, data: [{ id: 9, name: 'Mac TouchID', created_at: '2026-04-01' }] }
      if (path === 'download/clients') return [{ name: 'qB-Main' }]
      if (path === 'download/') {
        return [{ hash: 'h0', title: '零进度测试', name: 'Zero.mkv', progress: 0, state: 'downloading', size: 1000 }]
      }
      if (path === 'history/transfer') return { data: { list: [], total: 0 } }
      return []
    })
    const errSpy = vi.spyOn(toast, 'error')

    // 6a. ProfilePage 关闭 OTP 与删除 Passkey 要求密码并拦截 success: false
    const u1 = renderWithRouter(<ProfilePage />)
    fireEvent.click(await screen.findByRole('button', { name: /停用 OTP/ }))
    fireEvent.change(await screen.findByPlaceholderText('请输入当前登录密码'), { target: { value: 'wrong-pass' } })
    fireEvent.click(screen.getByRole('button', { name: '确认停用' }))
    await waitFor(() => expect(postSpy).toHaveBeenCalledWith('mfa/otp/disable', { password: 'wrong-pass' }))
    expect(errSpy).toHaveBeenCalledWith('密码错误')
    fireEvent.click(screen.getByRole('button', { name: '取消' }))

    fireEvent.click(await screen.findByTitle('移除 Passkey'))
    fireEvent.change(await screen.findByPlaceholderText('请输入当前登录密码'), { target: { value: 'correct-pass' } })
    fireEvent.click(screen.getByRole('button', { name: '确认移除' }))
    await waitFor(() =>
      expect(postSpy).toHaveBeenCalledWith('mfa/passkey/delete', { passkey_id: 9, id: 9, password: 'correct-pass' }),
    )
    u1.unmount()

    // 6b. LogConsolePanel 下载 .log 显式附带 ?format=log
    const reqSpy = vi
      .spyOn(apiClientModule, 'apiRequest')
      .mockResolvedValue({ blob: async () => new Blob(['ok']) } as unknown as Response)
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    Object.defineProperty(URL, 'createObjectURL', { value: vi.fn(() => 'blob:mock'), configurable: true })
    Object.defineProperty(URL, 'revokeObjectURL', { value: vi.fn(), configurable: true })
    const u2 = renderWithRouter(<LogConsolePanel initialScope="subscribe" initialTraceId="tr-1" />)
    fireEvent.keyDown(screen.getByRole('button', { name: '更多日志操作' }), { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /下载当前板块日志/ }))
    await waitFor(() => {
      expect(reqSpy).toHaveBeenCalledWith('system/logging/download/subscribe.log?format=log', expect.anything())
    })
    u2.unmount()

    // 6c. DownloadsPage 0% 进度正常渲染 + 批量多行提交全部链接
    const u3 = renderWithRouter(<DownloadsPage />)
    expect(await screen.findByText('0%')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /添加种子/ }))
    fireEvent.change(screen.getByPlaceholderText(/每行一条/), {
      target: { value: 'magnet:?xt=urn:btih:111\nmagnet:?xt=urn:btih:222\n' },
    })
    fireEvent.click(screen.getByRole('button', { name: '推送下载' }))
    await waitFor(() => {
      const addCalls = postSpy.mock.calls.filter(c => c[0] === 'download/add')
      expect(addCalls).toHaveLength(2)
      expect(addCalls[0][1]).toMatchObject({ enclosure: 'magnet:?xt=urn:btih:111' })
      expect(addCalls[1][1]).toMatchObject({ enclosure: 'magnet:?xt=urn:btih:222' })
    })
    u3.unmount()

    // 6d. HistoryPage 读取 ?search= 自动填入筛选框并传参查询
    renderWithRouter(<HistoryPage />, ['/history?search=%E8%8A%99%E8%8E%89%E8%8E%B2'])
    expect(screen.getAllByDisplayValue('芙莉莲').length).toBeGreaterThan(0)
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        'history/transfer',
        expect.objectContaining({ title: '芙莉莲' }),
      )
    })
  })
})
