import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { toast } from '@/design-system'
import { api } from '@/lib/api/client'
import { useUIStore } from '@/stores/uiStore'
import MediaDetailPage from './MediaDetailPage'
import PersonDetailPage from './PersonDetailPage'

function LocationProbe() {
  const loc = useLocation()
  return <div data-testid="loc">{`${loc.pathname}${loc.search}`}</div>
}

function renderWithRouter(ui: React.ReactElement, initialEntry: string) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route path="/media/:id" element={ui} />
          <Route
            path="/person/:id"
            element={
              <>
                <PersonDetailPage />
                <LocationProbe />
              </>
            }
          />
          <Route path="/resource" element={<LocationProbe />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('MediaDetailPage & PersonDetailPage 真实数据接通验证', () => {
  it('正确渲染 extra.actors/extra.directors（对象数组无 [object Object]）、相关推荐与相似双轨及在线播放 play_url', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path.startsWith('media/tmdb%3A37205')) {
        return {
          source: 'tmdb',
          type: '电影',
          title: '你的名字。',
          year: '2016',
          tmdb_id: 37205,
          overview: '千年后再度回归的彗星造访地球的一个月前...',
          poster_path: '/poster.jpg',
          backdrop_path: '/backdrop.jpg',
          extra: {
            directors: [{ id: 12345, name: '新海诚', job: 'Director' }],
            actors: [
              { id: 1001, name: '神木隆之介', character: '立花泷', profile_path: '/kamiki.jpg' },
              { id: 1002, name: '上白石萌音', character: '宫水三叶', profile_path: '/mone.jpg' },
            ],
            recommendations: [
              { id: 568160, title: '天气之子', year: '2019', media_type: 'movie', poster_path: '/weathering.jpg' },
            ],
            similar: [
              { id: 916224, title: '铃芽之旅', year: '2022', media_type: 'movie', poster_path: '/suzume.jpg' },
            ],
          },
        }
      }
      if (path === 'mediaserver/exists') {
        return {
          item: {
            id: 'emby-99',
            server: 'Emby',
            path: '/media/anime/YourName.mkv',
            play_url: 'https://emby.example/web/index.html#!/item?id=emby-99',
          },
        }
      }
      if (path === 'tmdb/person/1001') {
        return {
          id: 1001,
          name: '神木隆之介',
          known_for_department: '演艺',
          birthday: '1993-05-19',
          place_of_birth: '日本埼玉县',
          biography: '日本著名男演员、声优。',
          profile_path: '/kamiki.jpg',
        }
      }
      if (path === 'tmdb/person/credits/1001') {
        return [
          { tmdb_id: 37205, title: '你的名字。', year: '2016', type: '电影', poster_path: '/poster.jpg' },
          { tmdb_id: 129, title: '千与千寻', year: '2001', type: '电影', poster_path: '/spirited.jpg' },
        ]
      }
      return []
    })

    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)

    renderWithRouter(<MediaDetailPage />, '/media/tmdb%3A37205?type=%E7%94%B5%E5%BD%B1')

    expect(await screen.findByText('你的名字。')).toBeInTheDocument()
    // 导演与演员渲染且绝无 [object Object]
    expect(screen.getByText('新海诚')).toBeInTheDocument()
    expect(screen.getByText('神木隆之介')).toBeInTheDocument()
    expect(screen.getByText('立花泷')).toBeInTheDocument()
    expect(screen.queryByText(/\[object Object\]/)).not.toBeInTheDocument()

    // 相关推荐 & 相似影视双横滑轨（MediaCard 常态渲染 2:3 海报 img[alt=片名]）
    expect(screen.getByText('相关推荐')).toBeInTheDocument()
    expect(screen.getByAltText('天气之子')).toBeInTheDocument()
    expect(screen.getByText('相似影视')).toBeInTheDocument()
    expect(screen.getByAltText('铃芽之旅')).toBeInTheDocument()

    // 点击「在线播放」直接打开真实 Emby play_url
    const playBtn = await screen.findByRole('button', { name: '在线播放' })
    fireEvent.click(playBtn)
    expect(openSpy).toHaveBeenCalledWith(
      'https://emby.example/web/index.html#!/item?id=emby-99',
      '_blank',
      'noopener',
    )

    // 点击演员跳转到 PersonDetailPage 并完整渲染 TMDB 人物肖像、中文简介、生日、出生地与参演作品
    fireEvent.click(screen.getByText('神木隆之介'))
    expect(await screen.findByText('日本著名男演员、声优。')).toBeInTheDocument()
    expect(screen.getByText('1993-05-19')).toBeInTheDocument()
    expect(screen.getByText('日本埼玉县')).toBeInTheDocument()
    expect(await screen.findByAltText('千与千寻')).toBeInTheDocument()
    expect(screen.getByTestId('loc').textContent).toBe('/person/1001?source=tmdb')
  })

  it('已入库但无 play_url 时点击在线播放给出清晰提示而不抛错', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path.startsWith('media/')) {
        return { source: 'tmdb', type: '电影', title: '沙丘 2', year: '2024', tmdb_id: 693134 }
      }
      if (path === 'mediaserver/exists') {
        return { item: { id: 'emby-1', server: 'Emby', path: '/media/Dune2.mkv' } }
      }
      return []
    })
    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)
    const infoSpy = vi.spyOn(toast, 'info')

    renderWithRouter(<MediaDetailPage />, '/media/tmdb%3A693134?type=%E7%94%B5%E5%BD%B1')
    const playBtn = await screen.findByRole('button', { name: '在线播放' })
    fireEvent.click(playBtn)

    await waitFor(() => {
      expect(infoSpy).toHaveBeenCalledWith(expect.stringContaining('/media/Dune2.mkv'))
    })
    expect(openSpy).not.toHaveBeenCalled()
  })

  it('电视剧支持分季按需拉单集剧照与单集/分季入库状态、切换剧集组刷新分季，以及点搜索资源弹 SearchSiteDialog 选站', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path.startsWith('media/tmdb%3A209867')) {
        return {
          source: 'tmdb',
          type: '电视剧',
          title: '葬送的芙莉莲',
          year: '2023',
          tmdb_id: 209867,
          overview: '打倒魔王之后的故事。',
          poster_path: '/frieren.jpg',
          season_info: [
            { season_number: 1, name: '第 1 季', episode_count: 28, air_date: '2023-09-29' },
            { season_number: 2, name: '第 2 季', episode_count: 12, air_date: '2026-01-16' },
            { season_number: 3, name: '第 3 季', episode_count: 10, air_date: '2027-01-01' },
          ],
          extra: {
            recommendations: [],
            similar: [],
          },
        }
      }
      if (path === 'media/groups/209867') {
        return [{ id: 'grp-bd', name: 'BD 蓝光分段', group_count: 2, episode_count: 28 }]
      }
      if (path === 'media/group/seasons/grp-bd') {
        return [{ season_number: 1, name: 'BD Vol.1-4', episode_count: 14, air_date: '2024-01-24' }]
      }
      if (path === 'tmdb/209867/1') {
        return [
          {
            season_number: 1,
            episode_number: 1,
            name: '冒险的终点',
            air_date: '2023-09-29',
            runtime: 24,
            vote_average: 8.8,
            overview: '勇者小队归来后的五十年。',
            still_path: '/still-e01.jpg',
          },
          {
            season_number: 1,
            episode_number: 2,
            name: '没必要是魔法',
            air_date: '2023-09-29',
            runtime: 24,
            vote_average: 8.6,
            overview: '寻找苍月草。',
            still_path: '/still-e02.jpg',
          },
        ]
      }
      if (path === 'site/') {
        return [
          { id: 10, name: 'Mikan', domain: 'mikanani.me', is_active: true },
          { id: 11, name: 'U2', domain: 'u2.dmhy.org', is_active: true },
        ]
      }
      if (path === 'system/setting/StructuredFilterProfiles') {
        return { success: true, data: { value: [] } }
      }
      return []
    })

    const postSpy = vi.spyOn(api, 'post').mockImplementation(async (path: string) => {
      if (path === 'mediaserver/exists_remote') {
        return { data: { '1': [1], '2': [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12] } }
      }
      if (path === 'mediaserver/notexists') {
        return [
          // S01 缺 2 集；S02 不在数组 -> 已入库；S03 缺全部 10 集 -> 未入库
          { season: 1, episodes: [2, 3], total_episode: 28, start_episode: 1 },
          { season: 3, episodes: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10], total_episode: 10, start_episode: 1 },
        ]
      }
      return { success: true }
    })

    renderWithRouter(<MediaDetailPage />, '/media/tmdb%3A209867?type=%E7%94%B5%E8%A7%86%E5%89%A7')

    expect(await screen.findByText('葬送的芙莉莲')).toBeInTheDocument()

    // 验证页面加载即联查 notexists 并给每季头部打「缺 N 集 / 已入库 / 未入库」徽章
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('mediaserver/notexists', expect.objectContaining({ tmdbid: 209867 }))
    })
    expect(await screen.findByText('缺 2 集')).toBeInTheDocument()
    expect(screen.getByText('未入库')).toBeInTheDocument()
    expect(screen.getAllByText('已入库').length).toBeGreaterThan(0)

    // 展开第 1 季 -> 按需拉取 exists_remote 与 tmdb/209867/1，展示剧照、单集标题、时长、播出日与 E01 已入库绿勾
    fireEvent.click(screen.getByText('第 1 季'))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('mediaserver/exists_remote', expect.objectContaining({ tmdbid: 209867 }))
    })
    expect(await screen.findByText('冒险的终点')).toBeInTheDocument()
    expect(screen.getByText('勇者小队归来后的五十年。')).toBeInTheDocument()
    expect(screen.getByAltText('冒险的终点')).toHaveAttribute('src', 'https://image.tmdb.org/t/p/w500/still-e01.jpg')
    expect(getSpy).toHaveBeenCalledWith('tmdb/209867/1')

    // 切换剧集组 -> 立即调用 media/group/seasons/grp-bd 刷新分季，且右侧摘要联动同步
    const groupBtn = await screen.findByRole('button', { name: /BD 蓝光分段/ })
    fireEvent.click(groupBtn)
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('media/group/seasons/grp-bd', { tmdbid: 209867 })
    })
    expect(await screen.findByText('BD Vol.1-4')).toBeInTheDocument()
    expect(screen.getByText('组 / 集数')).toBeInTheDocument()
    expect(screen.getByText('1 组 · 14 集')).toBeInTheDocument()

    // 点击「搜索资源」先弹出 SearchSiteDialog，确认后跳转到 /resource
    fireEvent.click(screen.getByRole('button', { name: /搜索资源/ }))
    expect(await screen.findByText('搜索「葬送的芙莉莲」')).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: '开始搜索' }))
    await waitFor(() => {
      const loc = screen.getByTestId('loc').textContent || ''
      expect(loc).toContain('/resource?')
      expect(loc).toContain('mediaid=tmdb%3A209867')
    })
  })

  it('电影详情右侧事实表展示数字发行与实体蓝光发行日期', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path.startsWith('media/tmdb%3A693134')) {
        return {
          source: 'tmdb',
          type: '电影',
          title: '沙丘 2',
          year: '2024',
          tmdb_id: 693134,
          release_dates: [
            { type: 3, date: '2024-03-01', iso_code: 'US' },
            { type: 4, date: '2024-04-16', iso_code: 'US' },
            { type: 5, date: '2024-05-14', iso_code: 'US' },
          ],
          extra: { recommendations: [], similar: [] },
        }
      }
      return []
    })

    renderWithRouter(<MediaDetailPage />, '/media/tmdb%3A693134?type=%E7%94%B5%E5%BD%B1')

    expect(await screen.findByText('沙丘 2')).toBeInTheDocument()
    expect(screen.getByText('数字发行')).toBeInTheDocument()
    expect(screen.getByText('2024-04-16')).toBeInTheDocument()
    expect(screen.getByText('实体蓝光')).toBeInTheDocument()
    expect(screen.getByText('2024-05-14')).toBeInTheDocument()
  })

  it('国家/地区与职位英文枚举汉化、演职员头像带 no-referrer，且分季已订阅不重复渲染 Badge 与按钮', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path.startsWith('media/tmdb%3A209867')) {
        return {
          source: 'tmdb',
          type: '电视剧',
          title: '葬送的芙莉莲',
          year: '2023',
          tmdb_id: 209867,
          origin_country: ['JP', 'US'],
          season_info: [{ season_number: 1, name: '第 1 季', episode_count: 28 }],
          extra: {
            actors: [{ id: 1001, name: '种崎敦美', known_for_department: 'Acting', profile_path: '/atsumi.jpg' }],
            recommendations: [],
            similar: [],
          },
        }
      }
      if (path === 'subscribe/') {
        return [{ id: 11, name: '葬送的芙莉莲', tmdbid: 209867, type: '电视剧', season: 1, state: 'R' }]
      }
      if (path === 'tmdb/person/1001') {
        return {
          id: 1001,
          name: '种崎敦美',
          known_for_department: 'Acting',
          profile_path: '/atsumi.jpg',
        }
      }
      return []
    })
    vi.spyOn(api, 'post').mockResolvedValue([])

    renderWithRouter(<MediaDetailPage />, '/media/tmdb%3A209867?type=%E7%94%B5%E8%A7%86%E5%89%A7')

    expect(await screen.findByText('日本 / 美国')).toBeInTheDocument()
    expect(screen.getByText('演员')).toBeInTheDocument()
    expect(screen.queryByText('Acting')).not.toBeInTheDocument()
    const castImg = screen.getByAltText('种崎敦美')
    expect(castImg).toHaveAttribute('referrerpolicy', 'no-referrer')

    // 分季行右侧不再重复渲染独立 Badge「已订阅」+ 按钮「已订阅」（全页仅 Hero 1 处 + 第 1 季 1 处共 2 处）
    expect(screen.getAllByText('已订阅')).toHaveLength(2)

    // 跳转到 PersonDetailPage 校验英文职位汉化与头像 no-referrer
    fireEvent.click(screen.getByText('种崎敦美'))
    expect(await screen.findByText('演员')).toBeInTheDocument()
    expect(screen.queryByText('Acting')).not.toBeInTheDocument()
    expect(screen.getByAltText('种崎敦美')).toHaveAttribute('referrerpolicy', 'no-referrer')
  })

  it('Media 模块 P0/P1/P2 回归：隐私态屏蔽磁盘路径、无图播放按钮高对比、Hero 管理订阅文案、分季搜种与单集报错重试、Person credits 报错态', async () => {
    useUIStore.setState({ privacyMode: true })
    try {
      vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
        if (path.startsWith('media/tmdb%3A209867')) {
          return {
            source: 'tmdb',
            type: '电视剧',
            title: '葬送的芙莉莲',
            year: '2023',
            tmdb_id: 209867,
            season_info: [{ season_number: 1, name: '第 1 季', episode_count: 28 }],
            extra: {
              actors: [{ id: 'bgm-person-9', name: '种崎敦美', known_for_department: 'Acting' }],
              recommendations: [],
              similar: [],
            },
          }
        }
        if (path === 'mediaserver/exists') {
          return { item: { id: 'emby-1', server: 'Emby-Private', path: '/secret/media/Frieren' } }
        }
        if (path === 'subscribe/') {
          return [{ id: 11, name: '葬送的芙莉莲', tmdbid: 209867, type: '电视剧', season: 1, state: 'R', episode_group: '' }]
        }
        if (path === 'tmdb/209867/1') {
          throw new Error('单集接口超时')
        }
        if (path === 'tmdb/person/bgm-person-9') {
          return { id: 'bgm-person-9', name: '种崎敦美', known_for_department: 'Acting' }
        }
        if (path === 'tmdb/person/credits/bgm-person-9') {
          throw new Error('作品列表拉取失败')
        }
        return []
      })
      vi.spyOn(api, 'post').mockResolvedValue([])
      const infoSpy = vi.spyOn(toast, 'info')

      renderWithRouter(<MediaDetailPage />, '/media/tmdb%3A209867?type=%E7%94%B5%E8%A7%86%E5%89%A7')

      // 1. 隐私态无 play_url 不暴露 /secret/media/Frieren，且无背景图时在线播放按钮不含 text-white
      const playBtn = await screen.findByRole('button', { name: '在线播放' })
      expect(playBtn.className).not.toContain('text-white')
      expect(playBtn.className).toContain('text-[var(--accent-text)]')
      fireEvent.click(playBtn)
      expect(infoSpy).toHaveBeenCalledWith('未配置外链播放地址，请前往系统设置检查媒体服务器访问地址')

      // 2. Hero 已订阅按钮 hover 显示「管理订阅」而非「取消订阅」
      const heroSubBtn = screen.getByRole('button', { name: /已订阅，点击管理订阅/ })
      fireEvent.mouseEnter(heroSubBtn)
      expect(heroSubBtn).toHaveTextContent('管理订阅')

      // 3. 分季手风琴带 aria-expanded，展开报错展示行内错误与重试按钮，右侧提供「搜种」按钮
      const seasonToggle = screen.getByRole('button', { name: /S01.*第 1 季/ })
      expect(seasonToggle).toHaveAttribute('aria-expanded', 'false')
      fireEvent.click(seasonToggle)
      expect(seasonToggle).toHaveAttribute('aria-expanded', 'true')
      expect(await screen.findByText('单集接口超时')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: '搜索 第 1 季 资源' })).toBeInTheDocument()

      // 4. 放宽人物 ID 校验允许非纯数字 ID（bgm-person-9）跳转，且 PersonDetailPage credits 报错渲染 QueryErrorState
      fireEvent.click(screen.getByText('种崎敦美'))
      expect(await screen.findByText('加载参演作品失败')).toBeInTheDocument()
      expect(screen.queryByText('暂无关联作品记录')).not.toBeInTheDocument()
    } finally {
      useUIStore.setState({ privacyMode: false })
    }
  })
})
