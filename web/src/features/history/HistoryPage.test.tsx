import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, within } from '@testing-library/react'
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
})
