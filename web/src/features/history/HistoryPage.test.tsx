import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import HistoryPage from './HistoryPage'
import { api } from '@/lib/api/client'

describe('HistoryPage 实时上传与秒传置顶记录行', () => {
  it('将进行中的 115 上传任务直接作为置顶行融入表格，不再渲染顶部独立横幅', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation((url: string) => {
      if (url === 'transfer/queue') {
        return Promise.resolve([
          {
            key: 'upload-1',
            title: '光阴之外',
            type: '电视剧',
            seasons: 'S01',
            episodes: 'E52',
            category: '国漫',
            quality: '2160p',
            src: '/media/Raw/Beyond.Time.S01E52.2160p.mkv',
            dest: 'Anime/国漫/光阴之外 (2025)/Season 01/光阴之外 - S01E52 - [2160p] WEB-DL.H265.HQ.AAC-ADWeb.mkv',
            mode: 'upload_115',
            state: 'uploading',
            stage_label: '115 上传中',
            uploaded_bytes: 1600 * 1024 * 1024,
            total_bytes: 3500 * 1024 * 1024,
            progress: 44.3,
            speed_bps: 38 * 1024 * 1024,
            eta_seconds: 53,
            part_num: 26,
            total_parts: 57,
            can_cancel: true,
          },
        ]) as never
      }
      if (url === 'history/transfer') {
        return Promise.resolve({
          data: {
            list: [
              {
                id: 101,
                title: '轻松熊',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E36',
                category: '日番',
                src: '/media/Raw/Rilakkuma.S01E36.1080p.mkv',
                src_storage: 'local',
                dest: 'Anime/日番/轻松熊/Season 01/轻松熊 - S01E36 - [1080p].mkv',
                dest_storage: 'u115',
                mode: 'rapid_115',
                status: true,
                date: '2026-12-12 10:15:00',
              },
              {
                id: 102,
                title: '不擅交际的未亡人雪女与诅咒戒指',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E05',
                category: '日番',
                image: 'https://image.tmdb.org/t/p/w500/example.jpg',
                src: '/media/Raw/SnowWoman.S01E05.1080p.mkv',
                src_storage: 'local',
                dest: 'Anime/日番/不擅交际的未亡人雪女与诅咒戒指/Season 01/不擅交际的未亡人雪女与诅咒戒指 - S01E05 - [1080p].mkv',
                dest_storage: 'u115',
                mode: 'rapid_115',
                status: true,
                date: '2026-12-12 10:12:00',
              },
            ],
            total: 2,
          },
        }) as never
      }
      return Promise.resolve([]) as never
    })

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const activeRow = await screen.findByTestId('history-active-transfer-row')
    expect(activeRow.tagName).toBe('TR')
    expect(screen.queryByTestId('history-live-upload-panel')).toBeNull()
    expect(within(activeRow).getByText('光阴之外')).toBeTruthy()
    expect(within(activeRow).getByText('S01E52')).toBeTruthy()
    expect(within(activeRow).getByText('44.3%')).toBeTruthy()
    expect(within(activeRow).getByText('115 上传中')).toBeTruthy()
    expect(within(activeRow).getByRole('progressbar')).toBeTruthy()
    // 去海报高密度排版：不渲染海报 img，长日番片名与季集完整展示
    expect(document.querySelectorAll('table img').length).toBe(0)
    expect(screen.getAllByText('不擅交际的未亡人雪女与诅咒戒指').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('S01E05').length).toBeGreaterThanOrEqual(1)

    getSpy.mockRestore()
  })

  it('批量重新整理不沿用首条旧 TMDB ID、季号与指定集数，支持右栏独立列表与后台加入整理队列', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'history/transfer') {
        return {
          success: true,
          data: {
            list: [
              {
                id: 301,
                src: '/media/Raw/Anime/Show.S01E01.mkv',
                src_storage: 'local',
                dest: '/media/TV/Wrong/S01E01.mkv',
                dest_storage: 'u115',
                type: '电视剧',
                title: 'Kimi ga Shinu made Koi wo Shitai',
                tmdbid: 338046,
                seasons: 'S01',
                episodes: 'E01',
                mode: 'move',
                status: true,
              },
              {
                id: 302,
                src: '/media/Raw/Anime/Show.S01E02.mkv',
                src_storage: 'local',
                dest: '/media/TV/Wrong/S01E02.mkv',
                dest_storage: 'u115',
                type: '电视剧',
                title: 'Kimi ga Shinu made Koi wo Shitai',
                tmdbid: 338046,
                seasons: 'S01',
                episodes: 'E02',
                mode: 'move',
                status: true,
              },
            ],
            total: 2,
          },
        }
      }
      if (path === 'transfer/queue') return []
      if (path === 'transfer/name') return { success: true, data: { name: '' } }
      return { data: [] }
    })
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({
      success: true,
      message: '已添加 2 项到整理列表，正在后台顺序整理',
      data: { background: true, queued: 2 },
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findAllByText('Kimi ga Shinu made Koi wo Shitai')).toBeTruthy()
    const checkboxes = screen.getAllByRole('checkbox')
    fireEvent.click(checkboxes[1])
    fireEvent.click(checkboxes[2])
    fireEvent.click(screen.getByRole('button', { name: /重新整理/ }))

    const dialog = await screen.findByRole('dialog')
    // 批量重新整理不沿用首条旧 TMDB ID、季号与集数，默认开启「清理原目标」
    expect(within(dialog).queryByDisplayValue('338046')).toBeNull()
    expect(within(dialog).queryByDisplayValue('01')).toBeNull()
    const cleanupLabel = within(dialog).getByText('清理原目标')
    expect(cleanupLabel).toBeTruthy()
    // 多文件右栏采用独立「实时预览 / 待整理 2」标签页，点击可完整查看待整理清单
    const queueTab = within(dialog).getByRole('tab', { name: /待整理.*2/ })
    fireEvent.click(queueTab)
    expect(within(dialog).getByTestId('reorganize-queue-list')).toBeTruthy()
    expect(within(dialog).getByText('Show.S01E02.mkv')).toBeTruthy()

    // 点击「加入整理队列」以 background: true + cleanup_old_dest: true 后台整理，提交时不锁死旧 ID
    fireEvent.click(within(dialog).getByRole('button', { name: /加入整理队列/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'transfer/manual',
        expect.objectContaining({
          background: true,
          cleanup_old_dest: true,
          tmdbid: undefined,
          media_id: undefined,
          season: undefined,
          episodes: undefined,
          episode_detail: undefined,
          logids: [301, 302],
        }),
      )
    })

    // 再次打开弹窗并关闭「清理原目标」，验证透传 cleanup_old_dest: false
    fireEvent.click(screen.getAllByRole('checkbox')[1])
    fireEvent.click(screen.getByRole('button', { name: /重新整理/ }))
    const dialog2 = await screen.findByRole('dialog')
    fireEvent.click(within(dialog2).getByText('清理原目标'))
    fireEvent.click(within(dialog2).getByRole('button', { name: /执行整理/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenLastCalledWith(
        'transfer/manual',
        expect.objectContaining({
          cleanup_old_dest: false,
          reorganize: true,
        }),
      )
    })

    getSpy.mockRestore()
    postSpy.mockRestore()
  })

  it('分组模式 Shift 连选严格按当前可见渲染顺序切片，绝不越界误选无关分组或折叠分组', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
      if (url === 'transfer/queue') return []
      if (url === 'history/transfer') {
        return {
          data: {
            list: [
              {
                id: 501,
                title: '作品A',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E01',
                src: '/media/Raw/ShowA.S01E01.mkv',
                dest: '/media/TV/ShowA/S01E01.mkv',
                status: true,
              },
              {
                id: 502,
                title: '作品B',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E01',
                src: '/media/Raw/ShowB.S01E01.mkv',
                dest: '/media/TV/ShowB/S01E01.mkv',
                status: true,
              },
              {
                id: 503,
                title: '作品A',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E02',
                src: '/media/Raw/ShowA.S01E02.mkv',
                dest: '/media/TV/ShowA/S01E02.mkv',
                status: true,
              },
              {
                id: 504,
                title: '作品C',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E01',
                src: '/media/Raw/ShowC.S01E01.mkv',
                dest: '/media/TV/ShowC/S01E01.mkv',
                status: true,
              },
            ],
            total: 4,
          },
        }
      }
      return []
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    await screen.findAllByText('作品A')
    fireEvent.click(screen.getByRole('button', { name: '切换分组视图' }))

    // 分组后可见顺序为：作品A(501, 503) -> 作品B(502) -> 作品C(504)
    const cbA = screen.getAllByRole('checkbox', { name: '选择 作品A' })
    const cbB = screen.getByRole('checkbox', { name: '选择 作品B' })
    const cbC = screen.getByRole('checkbox', { name: '选择 作品C' })

    // 点击 作品A 第 1 条，再 Shift+点击 作品A 第 2 条：仅选 作品A 两条，绝不误选原始下标夹在中间的 作品B
    fireEvent.click(cbA[0])
    fireEvent.click(cbA[1], { shiftKey: true })

    expect(screen.getByText('已选 2 项')).toBeTruthy()
    expect(cbA[0].getAttribute('data-state')).toBe('checked')
    expect(cbA[1].getAttribute('data-state')).toBe('checked')
    expect(cbB.getAttribute('data-state')).toBe('unchecked')
    expect(cbC.getAttribute('data-state')).toBe('unchecked')

    // 折叠 作品B 后，从 作品A 第 2 条 Shift+点击 作品C：跳过折叠组 作品B，仅多选 作品C（总计 3 项）
    fireEvent.click(screen.getByRole('button', { name: '收起 作品B' }))
    fireEvent.click(cbC, { shiftKey: true })

    expect(screen.getByText('已选 3 项')).toBeTruthy()
    expect(cbC.getAttribute('data-state')).toBe('checked')
    fireEvent.click(screen.getByRole('button', { name: '展开 作品B' }))
    expect(screen.getByRole('checkbox', { name: '选择 作品B' }).getAttribute('data-state')).toBe('unchecked')

    getSpy.mockRestore()
  })

  it('状态分段（失败）与关键词搜索支持正交叠加筛选', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
      if (url === 'transfer/queue') return []
      if (url === 'history/transfer') {
        return {
          data: {
            list: [
              {
                id: 601,
                title: '光阴之外',
                type: '电视剧',
                seasons: 'S01',
                episodes: 'E09',
                src: '/media/Raw/Beyond.Time.S01E09.mkv',
                dest: '/media/TV/光阴之外/S01E09.mkv',
                status: false,
                errmsg: '115 秒传超时',
              },
            ],
            total: 1,
          },
        }
      }
      return []
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    await screen.findAllByText('光阴之外')

    // 点击桌面状态分段中的「失败」
    const desktopStatusGroup = screen.getByRole('radiogroup', { name: '按状态筛选' })
    fireEvent.click(within(desktopStatusGroup).getByRole('radio', { name: '失败' }))

    // 在搜索框输入关键词并回车
    const searchInput = screen.getByRole('combobox', { name: '搜索 (支持 * ? 通配符)' })
    fireEvent.change(searchInput, { target: { value: '光阴之外' } })
    fireEvent.keyDown(searchInput, { key: 'Enter' })

    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        'history/transfer',
        expect.objectContaining({
          page: 1,
          status: 'false',
          title: '光阴之外',
        }),
      )
    })

    getSpy.mockRestore()
  })

  it('队列接口出错时弹窗展示 QueryErrorState 与重试按钮，而非伪装为空队列', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
      if (url === 'transfer/queue') {
        throw new Error('队列服务连接超时')
      }
      if (url === 'history/transfer') {
        return { data: { list: [], total: 0 } }
      }
      return []
    })

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 打开整理队列弹窗
    fireEvent.click(screen.getByRole('button', { name: '整理队列' }))
    const dialog = await screen.findByRole('dialog')

    expect(await within(dialog).findByText('加载整理队列失败')).toBeTruthy()
    expect(within(dialog).getByText('队列服务连接超时')).toBeTruthy()
    expect(within(dialog).getByRole('button', { name: /重新加载/ })).toBeTruthy()
    expect(within(dialog).queryByText('当前整理队列为空')).toBeNull()

    getSpy.mockRestore()
  })
})
