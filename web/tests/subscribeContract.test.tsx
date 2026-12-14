import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { api } from '@/lib/api/client'
import BroadcastCalendarPage from '@/features/calendar/BroadcastCalendarPage'
import SubscribePage from '@/features/subscribe/SubscribePage'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import type { SubscribeCalendarItem, SubscribeItem } from '@/lib/api/types'

function renderWithProviders(ui: React.ReactElement) {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('SubscribePage 与 Go 后端契约对齐验证', () => {
  const mockSubs: SubscribeItem[] = [
    {
      id: 101,
      name: '葬送的芙莉莲',
      year: '2023',
      type: '电视剧',
      tmdbid: 209867,
      season: 1,
      total_episode: 28,
      completed_episodes: [1, 2, 3, 4],
      lack_episode: 24,
      state: 'R',
      in_flight_episodes: [5, 6],
      note: { hold_for_best_version: true, user_note: '优先 ANi 简繁' },
      decision_summary: {
        hold_mode: false,
        rounds: [
          {
            round_id: 'sched-1',
            trigger: 'schedule',
            timestamp: '2026-04-29T08:00:00Z',
            total_found: 0,
            selected_count: 0,
            rejected_l1_count: 0,
            rejected_blacklist_count: 0,
            covered_inflight_count: 0,
            covered_existing_count: 0,
            delta_insufficient_count: 0,
            folded_by_season_pack_count: 0,
            skip_reason: '订阅处于暂停或待定态',
            candidates: [],
          },
          {
            round_id: 'man-2',
            trigger: 'manual',
            timestamp: '2026-04-30T10:00:00Z',
            total_found: 4,
            selected_count: 1,
            rejected_l1_count: 1,
            rejected_blacklist_count: 1,
            covered_inflight_count: 0,
            covered_existing_count: 0,
            delta_insufficient_count: 1,
            folded_by_season_pack_count: 0,
            candidates: [
              {
                candidate_id: 'c0-selected',
                title: '[ANi] Frieren - 05 [1080P][WEB-DL]',
                site_name: 'Mikan',
                enclosure: 'https://mikan.example/5.torrent',
                size: 700_000_000,
                seeders: 120,
                episodes: [5],
                outcome: 'selected',
                reason: '命中推送下载',
                tier_name: 'Tier 1',
                l3_score: 95,
                encoded_priority: 4595,
              },
              {
                candidate_id: 'c1-rejected',
                title: '[Sub] Frieren - 05 [2160P][DVP5]',
                site_name: 'Audiences',
                enclosure: 'https://aud.example/5.torrent',
                size: 2_000_000_000,
                seeders: 30,
                episodes: [5],
                outcome: 'rejected_l1',
                reason: '禁 DVP5 淘汰',
                tier_name: 'Tier 0',
                l3_score: 40,
                encoded_priority: 6540,
                traces: [
                  { layer: 'L1', rule_id: 'ban_dvp5', label: '禁杜比视界 P5', passed: false, reason: '命中 DVP5' },
                  { layer: 'L3', rule_id: 'zh_sub', label: '中字加分', delta: 40, passed: true },
                ],
              },
            ],
          },
        ],
      },
    },
    {
      id: 102,
      name: '沙丘 2',
      year: '2024',
      type: '电影',
      tmdbid: 693134,
      state: 'S',
      note: { hold_for_best_version: true },
    },
    {
      id: 103,
      name: '迷宫饭',
      year: '2024',
      type: '电视剧',
      tmdbid: 204832,
      season: 1,
      total_episode: 24,
      completed_episodes: Array.from({ length: 24 }, (_, i) => i + 1),
      lack_episode: 0,
      state: 'H',
    },
  ]

  const mockCalendar: SubscribeCalendarItem[] = [
    {
      subscribe_id: 101,
      name: '葬送的芙莉莲',
      season: 1,
      state: 'R',
      episodes: [{ date: '2026-05-02', season: 1, episode: 7, name: '仿佛童话一般' }],
    },
  ]

  it('正确展示状态机、进度、在途集数、备注，并验证 S ↔ R 切换、刷新与决策追踪卡强放载荷', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'subscribe/') return mockSubs
      if (path === 'subscribe/calendar') return mockCalendar
      if (path === 'subscribe/refresh') return { success: true }
      return []
    })
    const putSpy = vi.spyOn(api, 'put').mockResolvedValue({ success: true })
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })

    renderWithProviders(<SubscribePage />)

    // 状态、进度（已去除「已完成」）、在途集数、备注（绝无 [object Object]）；默认展示剧集订阅（电影独立在 /subscribe/movie）
    const cardTitle = await screen.findByText('葬送的芙莉莲')
    const cardEl = cardTitle.closest('[data-sub-card="true"]')
    expect(cardEl).toBeTruthy()
    expect(screen.getByText('4 / 28')).toBeInTheDocument()
    expect(screen.queryByText(/已完成\s*4/)).not.toBeInTheDocument()
    expect(cardEl?.textContent).not.toContain('订阅中')
    expect(screen.getByText('在途 E05–E06')).toBeInTheDocument()
    expect(screen.getByText('备注：优先 ANi 简繁')).toBeInTheDocument()
    expect(screen.getAllByText('完结洗版待机').length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByText('沙丘 2')).not.toBeInTheDocument()
    expect(screen.queryByText(/\[object Object\]/)).not.toBeInTheDocument()

    // 暂停切换 R -> S
    const pauseButtons = screen.getAllByTitle('暂停订阅')
    fireEvent.click(pauseButtons[0])
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith('subscribe/status/101', null, { params: { state: 'S' } })
    })

    // 切换至电影订阅页验证已暂停电影并恢复 S -> R
    renderWithProviders(<SubscribePage defaultMediaType="movie" />)
    expect(await screen.findByText('沙丘 2')).toBeInTheDocument()
    expect(screen.getAllByText('已暂停').length).toBeGreaterThanOrEqual(1)
    const resumeButton = screen.getByTitle('恢复订阅')
    fireEvent.click(resumeButton)
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith('subscribe/status/102', null, { params: { state: 'R' } })
    })

    // 从「更多」菜单点击「刷新订阅」调用 subscribe/refresh
    fireEvent.keyDown(screen.getAllByRole('button', { name: '订阅工具菜单' })[0], { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /刷新订阅/ }))
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('subscribe/refresh')
    })

    // 打开居中决策追踪弹窗：最新一轮大白话结论 -> 展开评分依据 -> 强制下载携带 candidate_id -> 切换旧轮次展示休眠条
    fireEvent.click(screen.getByRole('button', { name: '查看决策追踪卡 (2)' }))
    expect(await screen.findByText(/本轮已为你选中并推送 1 个最佳资源/)).toBeInTheDocument()
    expect(screen.getAllByText('规则未通过').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('已推送下载').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('已跳过').length).toBeGreaterThanOrEqual(1)

    // 展开通俗评分与过滤依据
    fireEvent.click(screen.getByText('查看评分与过滤依据（2 项）'))
    expect(screen.getByText('禁杜比视界 P5')).toBeInTheDocument()
    expect(screen.getByText('+40')).toBeInTheDocument()

    // 仅被拒候选展示「强制下载」并发送完整 candidate_id 载荷
    const forceButtons = screen.getAllByRole('button', { name: /强制下载/ })
    expect(forceButtons).toHaveLength(1)
    fireEvent.click(forceButtons[0])
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('subscribe/101/force-release', {
        candidate_id: 'c1-rejected',
        title: '[Sub] Frieren - 05 [2160P][DVP5]',
        site_name: 'Audiences',
        enclosure: 'https://aud.example/5.torrent',
      })
    })

    // 切换到历史跳过轮次，验证跳过提示条与「定时补搜」文案
    fireEvent.click(screen.getByRole('button', { name: /#1 · 定时补搜/ }))
    expect(await screen.findByText('本轮已跳过搜索')).toBeInTheDocument()
    expect(screen.getAllByText(/订阅处于暂停或待定态/).length).toBeGreaterThanOrEqual(1)
  })

  it('独立播出日历页融合 subscribe/calendar 展示日期分组、集数徽章与单集标题', async () => {
    const future = new Date()
    future.setDate(future.getDate() + 2)
    const futureDateStr = `${future.getFullYear()}-${String(future.getMonth() + 1).padStart(2, '0')}-${String(future.getDate()).padStart(2, '0')}`
    const dynamicCalendar: SubscribeCalendarItem[] = [
      {
        subscribe_id: 101,
        name: '葬送的芙莉莲',
        season: 1,
        state: 'R',
        episodes: [{ date: futureDateStr, season: 1, episode: 7, name: '仿佛童话一般' }],
      },
    ]
    vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'subscribe/') return mockSubs
      if (path === 'subscribe/calendar') return dynamicCalendar
      return []
    })

    renderWithProviders(<BroadcastCalendarPage />)
    expect(await screen.findByText('葬送的芙莉莲')).toBeInTheDocument()
    expect(screen.getByText(futureDateStr)).toBeInTheDocument()
    expect(screen.getByText('S01E07')).toBeInTheDocument()
    expect(screen.getByText('仿佛童话一般')).toBeInTheDocument()
  })
})

describe('SubscribeFormDialog 新建搜索、动态规则组与安全备注契约', () => {
  it('独立新建模式支持搜索选片、自动探测剧集组、动态规则组与 user_note 提交', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (path: string) => {
      if (path === 'system/setting/StructuredFilterProfiles') {
        return {
          success: true,
          data: {
            value: [{ name: '番剧高优组' }, { name: '4K REMUX 收藏' }],
          },
        }
      }
      if (path === 'media/search') {
        return [
          {
            title: '葬送的芙莉莲',
            year: '2023',
            type: '电视剧',
            tmdb_id: 209867,
            poster_path: 'https://img.example/frieren.jpg',
            backdrop_path: 'https://img.example/frieren-bg.jpg',
            number_of_episodes: 28,
            vote_average: 8.9,
          },
        ]
      }
      if (path === 'media/groups/209867') {
        return [
          { id: 'eg-1', name: 'BD 完整季', group_count: 1, episode_count: 28 },
        ]
      }
      return []
    })
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true })
    const onOpenChange = vi.fn()

    renderWithProviders(<SubscribeFormDialog open onOpenChange={onOpenChange} />)

    // 确认动态查询了规则组
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('system/setting/StructuredFilterProfiles')
    })

    // 搜索影视并选中
    const searchBox = screen.getByPlaceholderText(/输入影视名搜索/)
    fireEvent.change(searchBox, { target: { value: '芙莉莲' } })
    fireEvent.click(screen.getByRole('button', { name: /^搜索$/ }))

    const resultBtn = await screen.findByText('葬送的芙莉莲')
    fireEvent.click(resultBtn)

    // 自动探测多剧集组并点亮提示条
    expect(await screen.findByText(/检测到多剧集组/)).toBeInTheDocument()
    expect(screen.getByText('BD 完整季（1季 / 28集）')).toBeInTheDocument()

    // 填写备注并提交
    const noteInput = screen.getByPlaceholderText(/记录追更偏好/)
    fireEvent.change(noteInput, { target: { value: '追更中字' } })
    fireEvent.click(screen.getByRole('button', { name: '确认订阅' }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledTimes(1)
    })
    const [url, payload] = postSpy.mock.calls[0]
    expect(url).toBe('subscribe/')
    expect(payload).toMatchObject({
      name: '葬送的芙莉莲',
      year: '2023',
      type: '电视剧',
      tmdbid: 209867,
      total_episode: 28,
      poster: 'https://img.example/frieren.jpg',
      backdrop: 'https://img.example/frieren-bg.jpg',
      user_note: '追更中字',
      filter_groups: [],
    })
    expect(payload).not.toHaveProperty('note')
  })

  it('编辑订阅从 note 对象安全提取 user_note 且提交时不覆写 note 对象', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({ success: true, data: { value: [] } })
    const putSpy = vi.spyOn(api, 'put').mockResolvedValue({ success: true })

    const existing: SubscribeItem = {
      id: 7,
      name: '黑袍纠察队',
      year: '2019',
      type: '电视剧',
      season: 4,
      state: 'H',
      filter_groups: ['历史旧规则组'],
      note: { hold_for_best_version: true, user_note: '等 4K HDR 全季包' },
    }

    renderWithProviders(<SubscribeFormDialog open onOpenChange={vi.fn()} subscribe={existing} />)

    const noteInput = screen.getByPlaceholderText(/记录追更偏好/) as HTMLInputElement
    expect(noteInput.value).toBe('等 4K HDR 全季包')

    fireEvent.change(noteInput, { target: { value: '改等 REMUX' } })
    fireEvent.click(screen.getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledTimes(1)
    })
    const [url, payload] = putSpy.mock.calls[0]
    expect(url).toBe('subscribe/')
    expect(payload).toMatchObject({
      id: 7,
      name: '黑袍纠察队',
      filter_groups: ['历史旧规则组'],
      user_note: '改等 REMUX',
    })
    expect(payload).not.toHaveProperty('note')
  })
})
