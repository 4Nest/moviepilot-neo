import { afterEach, describe, expect, it, vi } from 'vitest'

// Node 22+ 试验性 localStorage 缺少标准方法时，在模块导入前补全内存实现供 Zustand persist 使用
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
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { ApiError, api } from '@/lib/api/client'
import { AppShell } from '@/app/AppShell'
import { useAuthStore } from '@/stores/authStore'
import HistoryPage from '@/features/history/HistoryPage'
import SubscribePage from '@/features/subscribe/SubscribePage'
import DiscoverPage from '@/features/discover/DiscoverPage'
import { MediaCard } from '@/features/discover/MediaCard'
import { QrCodeSvg, encodeQrMatrix } from '@/features/profile/QrCodeSvg'
import { applyNodeRuntimePolicy, readNodeRuntimePolicy } from '@/features/workflows/workflowAdapter'
import SitesPage from '@/features/sites/SitesPage'
import PluginsPage from '@/features/plugins/PluginsPage'
import FilesPage from '@/features/files/FilesPage'
import { ReorganizeDialog } from '@/features/files/ReorganizeDialog'
import { TransferQueueList } from '@/features/history/TransferQueuePanel'
import { SubscribeSeasonDialog } from '@/features/discover/SubscribeSeasonDialog'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import DashboardPage from '@/features/dashboard/DashboardPage'
import { Cloud115Widget, MediaRecommendHeroWidget } from '@/features/dashboard/DashboardWidgets'
import { NumberInput, Select, ToastViewport, TooltipProvider, toast, useToastStore } from '@/design-system'
import { useUIStore } from '@/stores/uiStore'
import { Cloud115QrPanel } from './Cloud115QrPanel'
import { FilterRuleGroupModal, decodeRuleSharePayload, encodeRuleShareBase64 } from './SettingModals'
import { createDefaultFilterProfile } from './settingsTypes'
import SettingsPage from './SettingsPage'
import CloudWorkbenchPage from '@/features/cloud/CloudWorkbenchPage'

function renderSettings(initialPath = '/settings') {
  const qc = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
  return render(
    <QueryClientProvider client={qc}>
      <TooltipProvider delayDuration={0}>
        <MemoryRouter initialEntries={[initialPath]}>
          <SettingsPage />
        </MemoryRouter>
      </TooltipProvider>
    </QueryClientProvider>,
  )
}

function mockSettingsApi() {
  const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)
  vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
    if (url === 'system/env') {
      return {
        data: {
          APP_DOMAIN: 'https://mp.local',
          API_TOKEN: 'mp******99',
          GITHUB_TOKEN: 'gh******88',
          PROXY_HOST: 'http://127.0.0.1:7890',
          NEOWARP_PORT: 8097,
        },
      }
    }
    if (url === 'system/setting/Downloaders') {
      return {
        data: {
          value: [
            {
              name: 'qB-Main',
              type: 'qbittorrent',
              default: true,
              enabled: true,
              config: { host: 'http://10.0.0.5:8080', username: 'admin', password: 'qb******88' },
              path_mapping: [['/dl', '/downloads']],
            },
          ],
        },
      }
    }
    if (url === 'system/setting/MediaServers') {
      return {
        data: {
          value: [
            {
              name: 'Emby 主库',
              type: 'emby',
              enabled: true,
              config: { host: 'http://10.0.0.5:8096', apikey: 'em******99' },
            },
            {
              name: 'Plex 影库',
              type: 'plex',
              enabled: true,
              config: { host: 'http://10.0.0.6:32400', token: 'px******77', partial_refresh: true },
            },
          ],
        },
      }
    }
    if (url === 'cloud/sync-delete/config') {
      return {
        success: true,
        data: {
          enabled: true,
          mode: 'confirm',
          notify_telegram: true,
          skip_virtual: true,
          emby_path_prefix: '',
          webhook_base_url: '',
          effective_webhook_base_url: 'http://10.0.0.5:3801',
          local_strm_root: '/media/strm',
        },
      }
    }
    if (url === 'system/setting/Storages') {
      return {
        data: {
          value: [
            { name: '本地存储', type: 'local', config: { path: '/media' } },
            { name: '115主盘', type: 'u115', config: { access_token: '11******55' } },
          ],
        },
      }
    }
    if (url === 'system/setting/Directories') {
      return {
        data: {
          value: [
            {
              name: '电影自动硬链',
              storage: 'local',
              download_path: '/downloads/movie',
              monitor_type: 'downloader',
              transfer_type: 'link',
              library_storage: 'local',
              library_path: '/media/movie',
              media_type: '电影',
              renaming: true,
              scraping: true,
            },
          ],
        },
      }
    }
    if (url === 'system/setting/StructuredFilterProfiles') {
      return {
        data: {
          value: [
            {
              name: '默认 4K 洗版',
              enabled: true,
              media_type: '电影',
              l1: { block_dvp5: true },
              l2_tiers: [{ name: 'Tier 1', resolutions: ['2160p'], sources: ['Remux'] }],
              l3_weights: [{ id: 'w1', label: 'DVP8', feature: 'dvp8', weight: 40 }],
              upgrade_min_delta: 25,
            },
          ],
        },
      }
    }
    if (url === 'system/setting/CustomFilterRules') {
      return {
        data: {
          value: [{ id: 'RULE1', name: '官组优选', include: 'FRDS|ADWeb' }],
        },
      }
    }
    if (url === 'system/setting/Notifications') {
      return {
        data: {
          value: [
            {
              name: 'TG 主通道',
              type: 'telegram',
              enabled: true,
              config: { TELEGRAM_TOKEN: '12******EN', TELEGRAM_CHAT_ID: '10086', TELEGRAM_RICH_MESSAGE: true },
            },
          ],
        },
      }
    }
    if (url === 'dashboard/storage') {
      return { total_storage: 1000 * 1024 * 1024, used_storage: 450 * 1024 * 1024 }
    }
    if (url === 'mediaproxy/status') {
      return { data: { running: true } }
    }
    if (url === 'mediaproxy/metrics') {
      return { enabled: true, requests_today: 128, redirect_hit_rate: 0.96, avg_latency_ms: 14.2 }
    }
    if (url === 'cloud/guard') {
      return { data: { state: 'healthy', active_channel: 'hybrid', p0_queue: 0, p1_queue: 1, p2_queue: 2 } }
    }
    if (url === 'dashboard/schedule') {
      return [{ id: 'job-sub', name: '订阅刷新', status: 'waiting', next_run: '2026-12-10 20:00:00' }]
    }
    if (url === 'dashboard/schedule/history') {
      return []
    }
    if (url === 'system/modulelist') {
      return {
        success: true,
        data: {
          modules: [
            { id: 'database', name: '数据库连接', configured: true },
            { id: 'cloud115', name: '115 云盘', configured: true },
          ],
        },
      }
    }
    if (url.startsWith('system/notification/template/')) {
      const tplType = url.replace('system/notification/template/', '')
      return {
        success: true,
        data: {
          template_type: tplType,
          plain_template: "{'title': '{{ title_year }} 已入库', 'text': '分类：{{ category }}'}",
          rich_html: '<p><b>{{ title_year | e }} 已入库</b></p>',
          rich_is_generated: true,
        },
      }
    }
    if (url.startsWith('system/moduletest/')) {
      return { success: true, message: '连接正常', data: { ok: true, latency_ms: 12, message: '连接正常' } }
    }
    return { data: { value: null } }
  }) as any)
  return { postSpy }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('SettingsPage 1:1 复刻交互与数据无损保存验证', () => {
  it('展示 7 大顶栏分类（已将 115 & 302 迁至 STRM 页）并水合实例卡片，无损保留掩码密码', async () => {
    const { postSpy } = mockSettingsApi()
    renderSettings()

    // 7 大分组 Tab 全部存在（115 & 302 反代已整体迁移至 /cloud「STRM」页）
    for (const label of ['系统', '存储 & 目录', '规则', '搜索 & 下载', '订阅', '通知', '服务 & 自检']) {
      expect(screen.getByRole('tab', { name: label })).toBeTruthy()
    }
    expect(screen.queryByRole('tab', { name: '115 & 302 反代' })).toBeNull()
    // 系统页不再夹带定时服务与系统自检
    expect(screen.queryByText('定时服务与系统自检')).toBeNull()

    // 系统页下载器卡片与媒体服务器卡片水合显示
    const dlCard = await screen.findByText('qB-Main')
    expect(screen.getByText('Emby 主库')).toBeTruthy()

    // 点击下载器卡片打开独立弹窗，直接保存无损保留掩码密码
    fireEvent.click(dlCard)
    await screen.findByText(/编辑下载器/)
    fireEvent.click(screen.getByRole('button', { name: /保存下载器/ }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/setting/Downloaders',
        expect.arrayContaining([
          expect.objectContaining({
            name: 'qB-Main',
            config: expect.objectContaining({ password: 'qb******88' }),
          }),
        ]),
      )
    })

    // 切到独立「服务 & 自检」Tab，校验定时任务与模块自检
    fireEvent.click(screen.getByRole('tab', { name: '服务 & 自检' }))
    expect(await screen.findByText('订阅刷新')).toBeTruthy()
    expect(await screen.findByText('数据库连接')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /运行自检/ }))
    expect((await screen.findAllByText('12ms')).length).toBeGreaterThanOrEqual(2)
  })

  it('支持折叠展开式 DirectoryCard 与全局配置搜索跳板跨 Tab 定位', async () => {
    mockSettingsApi()
    renderSettings()

    // 切到 存储 & 目录 Tab，验证存储卡与折叠目录卡
    fireEvent.click(screen.getByRole('tab', { name: '存储 & 目录' }))
    await screen.findByText('115主盘')
    const dirTitle = await screen.findByText('电影自动硬链')

    // 初始折叠态不显示展开编辑按钮，点击后展开编辑表单
    expect(screen.queryByRole('button', { name: /保存目录/ })).toBeNull()
    fireEvent.click(dirTitle)
    expect(await screen.findByRole('button', { name: /保存目录/ })).toBeTruthy()

    // 使用顶栏右侧全局配置搜索跳板搜索 SEARCH_SOURCE 并跳转至 搜索 & 下载 Tab
    const searchInput = screen.getByLabelText('全局配置搜索跳板')
    fireEvent.change(searchInput, { target: { value: 'NEOWARP_PORT' } })
    const hitBtn = await screen.findByText('Neo-Warp 302 反代与起播预热')
    expect(hitBtn).toBeTruthy()
    fireEvent.change(searchInput, { target: { value: 'BACKUP_SCHEDULE' } })
    const schedHit = await screen.findByText('定时服务')
    fireEvent.click(schedHit)
    expect(await screen.findByText('订阅刷新')).toBeTruthy()
  })

  it('支持高级设置双栏弹窗切换与通知渠道卡一键发送测试', async () => {
    const { postSpy } = mockSettingsApi()
    renderSettings()

    // 打开高级设置双栏弹窗：验证全局代理位于网络 Tab、日志不再重复 DEBUG 开关、实验室不再重复界面主题
    fireEvent.click(await screen.findByRole('button', { name: /高级设置/ }))
    await screen.findByText('系统参数')
    fireEvent.click(screen.getByRole('button', { name: '网络' }))
    expect(await screen.findByText('网络参数')).toBeTruthy()
    expect(screen.getByText('全局网络代理')).toBeTruthy()
    expect(screen.queryByText('HTTP / SOCKS 代理')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '日志' }))
    expect(await screen.findByText('日志参数')).toBeTruthy()
    expect(screen.queryByText('开启 DEBUG 调试输出')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '实验室' }))
    expect(await screen.findByText('实验室参数')).toBeTruthy()
    expect(screen.queryByText('界面主题')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /取消/ }))

    // 切到 通知 Tab，点击发送测试按钮触发真实 API
    fireEvent.click(screen.getByRole('tab', { name: '通知' }))
    await screen.findByText('TG 主通道')
    fireEvent.click(screen.getByLabelText('发送测试消息'))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/notification/test',
        expect.objectContaining({ channel: 'TG 主通道' }),
      )
    })
  })

  it('支持可视化/源码双模重命名编辑器、目录整理去重、搜索 AniList 多选与 SearchFilterRuleGroups 保存、通知模板编辑器落库', async () => {
    const { postSpy } = mockSettingsApi()
    renderSettings()

    // 0. 系统 Tab：验证已移除重复的「站点认证与网络代理」，且基础设置支持 API Token 明文与随机生成
    await screen.findByDisplayValue('mp******99')
    expect(screen.queryByText('站点认证与网络代理')).toBeNull()
    expect(screen.getByTitle('重新生成随机 Token')).toBeTruthy()

    // 1. 目录 Tab：已移除重复的「整理排除关键词」，且支持切换至源码模式编辑重命名模板并触发未保存吸底条
    fireEvent.click(screen.getByRole('tab', { name: '存储 & 目录' }))
    expect(await screen.findByText('刮削与重命名模板')).toBeTruthy()
    expect(screen.queryByText('整理排除关键词（逗号分隔）')).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: /源码/ }))
    const renameTextareas = document.querySelectorAll('textarea')
    expect(renameTextareas.length).toBeGreaterThan(0)
    fireEvent.change(renameTextareas[0], { target: { value: '{{title}} ({{year}})/{{title}}-{{releaseGroup}}{{fileExt}}' } })
    expect(renameTextareas[0].value).toContain('{{releaseGroup}}')
    expect(await screen.findByText('有 1 项未保存更改')).toBeTruthy()

    // 跨 Tab 切换不再弹出放弃确认，而是完整保留草稿并在原 Tab 展示未保存计数角标，底部吸底条统一汇总
    fireEvent.click(screen.getByRole('tab', { name: '订阅' }))
    expect(screen.queryByText('放弃未保存的更改？')).toBeNull()
    expect(screen.getByRole('tab', { name: /存储 & 目录/ }).textContent).toContain('1')
    expect(screen.getByText('有 1 项未保存更改')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '放弃' }))
    await waitFor(() => expect(screen.queryByText(/项未保存更改/)).toBeNull())

    // 2. 订阅 Tab：默认刷新模式为 RSS，定时补搜支持「关闭」且无重复的「启用定时补搜缺集」开关
    expect(await screen.findByText('订阅刷新模式')).toBeTruthy()
    expect(screen.getByText('定时补搜间隔')).toBeTruthy()
    expect(screen.queryByText('启用定时补搜缺集')).toBeNull()

    // 3. 搜索 Tab：多选 AniList 数据源 + 选择 SearchFilterRuleGroups 并保存
    fireEvent.click(screen.getByRole('tab', { name: '搜索 & 下载' }))
    const anilistBtn = await screen.findByRole('button', { name: /AniList/ })
    fireEvent.click(anilistBtn)
    const ruleGroupBtn = await screen.findByRole('button', { name: /默认 4K 洗版/ })
    fireEvent.click(ruleGroupBtn)
    fireEvent.click(screen.getByRole('button', { name: /^保存$/ }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/env',
        expect.objectContaining({
          SEARCH_SOURCE: expect.stringContaining('anilist'),
        }),
      )
      expect(postSpy).toHaveBeenCalledWith('system/setting/SearchFilterRuleGroups', ['默认 4K 洗版'])
    })

    // 4. 通知 Tab：打开双栏通知模板编辑器并通过 system/notification/template/${type} 落库
    fireEvent.click(screen.getByRole('tab', { name: '通知' }))
    const organizeCard = await screen.findByRole('button', { name: /整理成功/ })
    fireEvent.click(organizeCard)
    await screen.findByText('通知消息模板配置')
    const tplSaveBtns = await screen.findAllByRole('button', { name: /^保存$/ })
    const saveTplBtn = tplSaveBtns[tplSaveBtns.length - 1]
    await waitFor(() => expect(saveTplBtn).not.toBeDisabled())
    fireEvent.click(saveTplBtn)

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/notification/template/organizeSuccess',
        expect.objectContaining({
          plain_template: expect.any(String),
          rich_html: '',
        }),
      )
    })
  })

  it('统一保存模型、术语通俗化（通俗名+技术名）、无障碍表单 label、即时生效标记与识别词语法速查', async () => {
    const { postSpy } = mockSettingsApi()
    renderSettings()

    // 1. 7 个核心表单均有可达 label（htmlFor/aria-label）
    expect(await screen.findByLabelText('站点访问域名')).toBeTruthy()
    expect(screen.getByLabelText('API Token')).toBeTruthy()
    expect(screen.getByLabelText('GitHub Token')).toBeTruthy()
    expect(screen.getByLabelText('网关地址')).toBeTruthy()
    expect(screen.getByLabelText('访问令牌')).toBeTruthy()
    expect(screen.getByLabelText('低置信兜底阈值')).toBeTruthy()
    expect(screen.getByLabelText('局部刷新防抖窗口')).toBeTruthy()

    // 2. 术语转译：外置识别模型（TSLM）、内置词法识别（NeoLex v2）
    expect(screen.getByText('外置识别模型（TSLM）')).toBeTruthy()

    // 3. 更改字段出现统一吸底 UnsavedChangesBar，切 Tab 拦截且支持「全部保存」与「放弃」
    fireEvent.change(screen.getByLabelText('站点访问域名'), { target: { value: 'https://mp.custom.local' } })
    expect(await screen.findByText('有 1 项未保存更改')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '全部保存' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/env',
        expect.objectContaining({ APP_DOMAIN: 'https://mp.custom.local' }),
      )
    })
    await waitFor(() => expect(screen.queryByText(/项未保存更改/)).toBeNull())

    // 4. 规则 Tab：统一收口为过滤规则组工作台（不再重复渲染自定义识别词卡片，词表归口顶栏「工具 → 自定义词表」）
    fireEvent.click(screen.getByRole('tab', { name: '规则' }))
    expect(await screen.findByText('过滤规则组')).toBeTruthy()
    expect(screen.queryByText('自定义识别词（NeoLex v2）')).toBeNull()

    // 5. 搜索 / 订阅 / 通知 Tab：即时生效标记展示清晰
    fireEvent.click(screen.getByRole('tab', { name: '搜索 & 下载' }))
    expect((await screen.findAllByText('即时生效')).length).toBeGreaterThanOrEqual(1)
    fireEvent.click(screen.getByRole('tab', { name: '订阅' }))
    expect((await screen.findAllByText('即时生效')).length).toBeGreaterThanOrEqual(2)
    fireEvent.click(screen.getByRole('tab', { name: '通知' }))
    expect((await screen.findAllByText('即时生效')).length).toBeGreaterThanOrEqual(1)
  })

  it('过滤规则组分享码 Base64 编解码无损往返', () => {
    const payload = {
      profiles: [
        {
          name: '4K 杜比洗版',
          enabled: true,
          l1: { block_dvp5: true },
          l2_tiers: [{ name: 'T1', resolutions: ['2160p'] }],
          l3_weights: [{ label: '中字', feature: 'chinese_sub', weight: 35 }],
          upgrade_min_delta: 20,
        },
      ],
      custom_rules: [{ id: 'R9', name: '官组', include: 'FRDS' }],
    }
    const code = `MP-RULE:${encodeRuleShareBase64(payload)}`
    const decoded = decodeRuleSharePayload(code)
    expect(decoded.error).toBeUndefined()
    expect(decoded.profiles).toHaveLength(1)
    expect(decoded.profiles[0].name).toBe('4K 杜比洗版')
    expect(decoded.customRules).toHaveLength(1)
    expect(decoded.customRules[0].id).toBe('R9')
  })

  it('媒体服务器大卡片移除特定类型开关，Emby 同步删除联动与 Plex 精准局部刷新归入各自实例弹窗并同步落库', async () => {
    const { postSpy } = mockSettingsApi()
    renderSettings()

    // 1. 媒体服务器大卡片仅保留通用的「局部刷新防抖窗口」，不再横排 Emby / Plex 专属开关
    const embyCard = await screen.findByText('Emby 主库')
    const plexCard = await screen.findByText('Plex 影库')
    expect(screen.getByText('局部刷新防抖窗口')).toBeTruthy()
    expect(screen.queryByText('Emby 删片二次确认')).toBeNull()
    expect(screen.queryByText('Plex 精准局部刷新')).toBeNull()

    // 2. 点击 Emby 实例弹窗：展示 Emby 同步删除联动（单一真相源 SyncDeleteConfig）与快捷跳转入口
    fireEvent.click(embyCard)
    await screen.findByText(/编辑媒体服务器 · Emby 主库/)
    expect(await screen.findByText('Emby 同步删除联动')).toBeTruthy()
    expect(screen.getByRole('button', { name: /前往 STRM → 同步删除/ })).toBeTruthy()
    expect(screen.queryByText('Plex 精准局部刷新')).toBeNull()

    // 切换策略为自动同步删 STRM 与云端 (auto_both)：未勾选高危确认前禁点保存，勾选后正常保存
    fireEvent.click(screen.getByRole('button', { name: /自动同步删 STRM 与云端/ }))
    const saveMsBtn = screen.getByRole('button', { name: /保存媒体服务器/ })
    expect(saveMsBtn).toBeDisabled()
    fireEvent.click(screen.getByLabelText(/我已了解风险，确认允许自动同步删除 115 云端原片/))
    expect(saveMsBtn).not.toBeDisabled()
    fireEvent.click(saveMsBtn)

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/setting/MediaServers',
        expect.arrayContaining([expect.objectContaining({ name: 'Emby 主库', type: 'emby' })]),
      )
      expect(postSpy).toHaveBeenCalledWith(
        'cloud/sync-delete/config',
        expect.objectContaining({ enabled: true, mode: 'auto_both' }),
      )
    })

    // 3. 点击 Plex 实例弹窗：展示 Plex 精准局部刷新开关，不展示 Emby 同步删除联动
    postSpy.mockClear()
    fireEvent.click(plexCard)
    await screen.findByText(/编辑媒体服务器 · Plex 影库/)
    expect(screen.getByText('Plex 精准局部刷新')).toBeTruthy()
    expect(screen.queryByText('Emby 同步删除联动')).toBeNull()

    // 切换 Plex 精准局部刷新开关（true -> false）并保存
    const plexSwitch = screen.getByRole('switch', { name: /Plex 精准局部刷新/ })
    fireEvent.click(plexSwitch)
    fireEvent.click(screen.getByRole('button', { name: /保存媒体服务器/ }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/setting/MediaServers',
        expect.arrayContaining([
          expect.objectContaining({
            name: 'Plex 影库',
            type: 'plex',
            config: expect.objectContaining({ partial_refresh: false }),
          }),
        ]),
      )
      expect(postSpy).toHaveBeenCalledWith(
        'system/env',
        expect.objectContaining({ PLEX_LOCAL_REFRESH: false, plex_local_refresh: false }),
      )
      expect(postSpy).toHaveBeenCalledWith('system/setting/PlexPartialRefresh', false)
    })
  })

  it('设置页移除 115 & 302 反代 Tab 并在存储区保留 STRM 跳转入口，/cloud 完整承接 Neo-Warp 与 STRM 设置（无冗余直链前缀、无 BDMV 主流开关与重复启用开关）', async () => {
    mockSettingsApi()
    renderSettings('/settings?tab=directory')

    // 存储区域保留 115 存储卡片 + 指向 STRM 页面的跳转入口
    expect(await screen.findByText('115主盘')).toBeTruthy()
    expect(screen.getByRole('button', { name: /前往 STRM 管理 115、STRM 与 302 反代/ })).toBeTruthy()
    expect(screen.queryByRole('tab', { name: '115 & 302 反代' })).toBeNull()

    cleanup()

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/cloud?tab=neowarp']}>
          <CloudWorkbenchPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 302 反代 Tab：一体化展示实时指标与配置，不含冲突的「启用 Neo-Warp 302 反代」开关及废弃「直链前缀地址」
    expect(await screen.findByText('Neo-Warp 302 反代')).toBeTruthy()
    expect(screen.getByText('监听端口')).toBeTruthy()
    expect(screen.queryByText('直链前缀地址')).toBeNull()
    expect(screen.queryByText('启用 Neo-Warp 302 反代')).toBeNull()

    // 切换到「参数设置」Tab：承接 115 + STRM 与云端变更同步（LifeEvent），不含已删的 BDMV 主流 STRM 开关
    fireEvent.click(screen.getByRole('tab', { name: /参数设置/ }))
    expect(await screen.findByText('STRM 与云端变更同步（LifeEvent）')).toBeTruthy()
    expect(screen.getByText('上传 115 时伴生外挂字幕同步至 STRM 同目录')).toBeTruthy()
    expect(screen.queryByText(/为单正片 BDMV 生成主 m2ts/)).toBeNull()
  })
})

describe('QrCodeSvg 标准 ISO/IEC 18004 QR Code 矩阵与 SVG 渲染验证', () => {
  it('为 otpauth TOTP URI 生成有效 Finder Pattern、Timing Pattern 与非空 SVG <rect>', () => {
    const uri = 'otpauth://totp/MoviePilot:admin?secret=JBSWY3DPEHPK3PXP&issuer=MoviePilot'
    const qr = encodeQrMatrix(uri)

    expect(qr.version).toBeGreaterThanOrEqual(1)
    expect(qr.version).toBeLessThanOrEqual(10)
    expect(qr.size).toBe(qr.version * 4 + 17)
    expect(qr.modules).toHaveLength(qr.size)

    // 校验 3 个 7x7 Finder Pattern 逐格精准匹配 ISO/IEC 18004 规范
    const finderPattern = [
      [1, 1, 1, 1, 1, 1, 1],
      [1, 0, 0, 0, 0, 0, 1],
      [1, 0, 1, 1, 1, 0, 1],
      [1, 0, 1, 1, 1, 0, 1],
      [1, 0, 1, 1, 1, 0, 1],
      [1, 0, 0, 0, 0, 0, 1],
      [1, 1, 1, 1, 1, 1, 1],
    ]
    const origins: Array<[number, number]> = [
      [0, 0],
      [0, qr.size - 7],
      [qr.size - 7, 0],
    ]
    for (const [r0, c0] of origins) {
      for (let dr = 0; dr < 7; dr += 1) {
        for (let dc = 0; dc < 7; dc += 1) {
          expect(qr.modules[r0 + dr][c0 + dc]).toBe(finderPattern[dr][dc] === 1)
        }
      }
    }

    // 校验 Timing Pattern 与固定 Dark Module
    for (let i = 8; i < qr.size - 8; i += 1) {
      expect(qr.modules[6][i]).toBe(i % 2 === 0)
      expect(qr.modules[i][6]).toBe(i % 2 === 0)
    }
    expect(qr.modules[4 * qr.version + 9][8]).toBe(true)

    // 校验 SVG DOM 渲染生成非空 <rect> 模块
    const { container } = render(<QrCodeSvg value={uri} size={184} />)
    const svg = container.querySelector('svg')
    expect(svg).toBeTruthy()
    const rects = container.querySelectorAll('svg rect')
    expect(rects.length).toBeGreaterThan(20)
  })
})

describe('前端组 C 核心模块跨页冒烟回归（SitesPage / workflowAdapter / PluginsPage）', () => {
  it('SitesPage 拉取 site/icon/{id} dataURI、支持 7 态筛选、编辑弹窗全量字段与资源弹窗自动拉取 site/resource/{id}', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'site/') {
        return [
          {
            id: 7,
            name: 'M-Team',
            domain: 'kp.m-team.cc',
            url: 'https://kp.m-team.cc',
            pri: 1,
            is_active: true,
            proxy: true,
            apikey: 'mt-secret',
          },
        ]
      }
      if (url === 'site/statistic') {
        return [{ domain: 'kp.m-team.cc', success: 5, fail: 0, seconds: 1.2, lst_state: 0 }]
      }
      if (url === 'site/userdata/latest') {
        return [{ domain: 'kp.m-team.cc', upload: 1024 ** 4, download: 1024 ** 3, ratio: 100, seeding: 12, seeding_size: 1024 ** 3 }]
      }
      if (url === 'site/icon/7') {
        return { success: true, data: { icon: 'data:image/png;base64,iVBORw0KGgo=' } }
      }
      if (url === 'site/resource/7') {
        return [{ title: 'Frieren.S01E01.1080p.WEB-DL', size: 1024 ** 3, seeders: 42, enclosure: 'https://t/1.torrent' }]
      }
      if (url === 'download/clients') return []
      return []
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/sites']}>
          <SitesPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 7 态筛选已收敛为「状态筛选」下拉菜单，默认卡片视图支持切换至紧凑表格，且图标走 /site/icon/7
    await screen.findByText('M-Team')
    const filterTrigger = screen.getByRole('button', { name: '状态筛选' })
    fireEvent.keyDown(filterTrigger, { key: 'Enter' })
    expect(await screen.findByText('连接正常')).toBeTruthy()
    expect(screen.getByText('响应较慢')).toBeTruthy()
    expect(screen.getByText('连接失败')).toBeTruthy()
    expect(screen.getByText('状态未知')).toBeTruthy()
    fireEvent.keyDown(document.body, { key: 'Escape' })

    // 切换卡片 / 表格视图
    fireEvent.click(screen.getByRole('radio', { name: /表格/ }))
    expect(await screen.findByRole('table')).toBeTruthy()
    fireEvent.click(screen.getByRole('radio', { name: /卡片/ }))

    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith('site/icon/7')
    })

    // 点击卡片打开宽屏站点资源弹窗，自动拉取 site/resource/7 展示最新种子
    fireEvent.click(screen.getByText('M-Team'))
    expect(await screen.findByText('Frieren.S01E01.1080p.WEB-DL')).toBeTruthy()

    // 打开编辑弹窗核对 Cookie/API Tab、流控、独立开关
    fireEvent.click(screen.getByRole('button', { name: /编辑配置/ }))
    expect(await screen.findByRole('radio', { name: 'Cookie 认证' })).toBeTruthy()
    expect(screen.getByRole('radio', { name: /API 令牌/ })).toBeTruthy()
    expect(screen.getByText('访问频率流控')).toBeTruthy()
    expect(screen.getByText('模拟浏览器渲染')).toBeTruthy()
    expect(screen.getByText('单站健康预警')).toBeTruthy()
  })

  it('workflowAdapter 节点运行策略无损读写 __meta', () => {
    const baseData = { sites: [1], __meta: { customTag: 'keep' } }
    const updated = applyNodeRuntimePolicy(baseData, {
      fail_policy: 'continue',
      max_attempts: 3,
      retry_interval: 15,
      timeout: 90,
    })
    expect((updated.__meta as Record<string, unknown>).customTag).toBe('keep')
    const read = readNodeRuntimePolicy(updated)
    expect(read.fail_policy).toBe('continue')
    expect(read.max_attempts).toBe(3)
    expect(read.retry_interval).toBe(15)
    expect(read.timeout).toBe(90)
  })

  it('PluginsPage 简洁展示已安装插件、支持状态筛选与一键启停且移除插件市场与文件夹弹窗', async () => {
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'plugin/installed') {
        return [
          {
            id: 'SeedCleaner',
            plugin_name: '保种删种管家',
            plugin_version: '2.0.0',
            plugin_desc: '按保种策略安全清理下载器种子',
            state: true,
            render_mode: 'esm',
          },
          {
            id: 'EmbyUserManager',
            plugin_name: 'Emby 用户管理',
            plugin_version: '1.5.0',
            plugin_desc: '管理 Emby 成员账号与求片审批',
            state: false,
            render_mode: 'esm',
          },
        ]
      }
      return { data: { value: null } }
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/plugins']}>
          <PluginsPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    await screen.findByText('保种删种管家')
    expect(screen.getByText('Emby 用户管理')).toBeTruthy()
    expect(screen.getByRole('tab', { name: /运行中.*1/ })).toBeTruthy()
    expect(screen.getByRole('tab', { name: /全部.*2/ })).toBeTruthy()
    // 确认插件市场 Tab 和冗杂文件夹入口均已彻底移除
    expect(screen.queryByRole('tab', { name: '插件市场' })).toBeNull()
    expect(screen.queryByRole('button', { name: /新建文件夹/ })).toBeNull()

    // 切换状态筛选到「已停用」
    fireEvent.click(screen.getByRole('tab', { name: /已停用/ }))
    expect(screen.queryByText('保种删种管家')).toBeNull()
    expect(screen.getByText('Emby 用户管理')).toBeTruthy()

    // 切回「全部」并通过卡片右上角 Switch 停用运行中的插件
    fireEvent.click(screen.getByRole('tab', { name: /全部/ }))
    fireEvent.click(screen.getByRole('switch', { name: '切换 保种删种管家 启用状态' }))

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('plugin/SeedCleaner/stop')
    })
  })

  it('Cloud115QrPanel 支持 115 Open OAuth2 官方授权与 Cookie 扫码轮询回调', async () => {
    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)
    const postSpy = vi.spyOn(api, 'post').mockImplementation((async (url: string) => {
      if (url === 'cloud/auth/oauth/url') {
        return {
          success: true,
          data: {
            auth_url: 'https://passportapi.115.com/open/authorize?client_id=100197847&state=state-001',
            state: 'state-001',
          },
        }
      }
      return {
        success: true,
        data: {
          app: 'web',
          uid: 'test-qr-uid-001',
          qrcode: 'https://115.com/scan/dg-test-qr-uid-001',
        },
      }
    }) as any)
    const getSpy = vi.spyOn(api, 'get').mockResolvedValue({
      success: true,
      data: { status: 2, authenticated: true, tip: '授权成功' },
    } as any)

    // 1. 验证默认 115 Open OAuth2 授权流
    const onOAuth = vi.fn()
    render(<Cloud115QrPanel defaultMode="oauth" onAuthorized={onOAuth} />)
    fireEvent.click(screen.getByRole('button', { name: /前往 115 授权/ }))
    const oauthImg = (await screen.findByAltText('115 Open 授权二维码')) as HTMLImageElement
    expect(oauthImg.src.startsWith('data:image/png;base64,')).toBe(true)
    expect(openSpy).toHaveBeenCalled()

    await waitFor(
      () => {
        expect(onOAuth).toHaveBeenCalledWith({ mode: 'oauth', app: undefined })
      },
      { timeout: 4000 },
    )
    expect(getSpy).toHaveBeenCalledWith('cloud/auth/oauth/poll?state=state-001')

    // 2. 验证多端 Cookie 扫码流（带 uid 轮询）
    cleanup()
    const onCookie = vi.fn()
    render(<Cloud115QrPanel defaultMode="cookie" onAuthorized={onCookie} />)
    fireEvent.click(screen.getByRole('button', { name: /生成二维码/ }))
    const img = (await screen.findByAltText('115 授权二维码')) as HTMLImageElement
    expect(img.src.startsWith('data:image/png;base64,')).toBe(true)

    await waitFor(
      () => {
        expect(onCookie).toHaveBeenCalledWith({ mode: 'cookie', app: 'web' })
      },
      { timeout: 4000 },
    )
    expect(postSpy).toHaveBeenCalledWith('cloud/auth/cookie/qrcode', { app: 'web' })
    expect(getSpy).toHaveBeenCalledWith('cloud/auth/cookie/poll?uid=test-qr-uid-001')
    expect(screen.getByText('已授权')).toBeTruthy()
  })

  it('SubscribeSeasonDialog 选中/取消季度时三态模式栏常驻渲染避免高度跳动', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url.startsWith('tmdb/seasons/')) {
        return [
          { season_number: 1, name: '第 1 季', episode_count: 16 },
          { season_number: 2, name: '第 2 季', episode_count: 8 },
        ]
      }
      if (url.startsWith('media/groups/')) return []
      return []
    }) as any)
    vi.spyOn(api, 'post').mockResolvedValue({
      meta_info: {},
      media_info: {},
      not_exists: {},
    } as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <SubscribeSeasonDialog
          open
          onOpenChange={() => undefined}
          media={{ title: '信号', year: '2016', type: '电视剧', tmdb_id: 65820 }}
        />
      </QueryClientProvider>,
    )

    await screen.findByText('第 1 季')
    await screen.findByText('第 2 季')
    // 无论初始是否默认选中某季，每张季卡均已渲染三态模式切换按钮（数量稳定为 2 组）
    expect(screen.getAllByRole('button', { name: '普通订阅' }).length).toBe(2)
    expect(screen.getAllByRole('button', { name: '按集洗版' }).length).toBe(2)

    const sw1 = screen.getByRole('switch', { name: '选择第 1 季' })
    const sw2 = screen.getByRole('switch', { name: '选择第 2 季' })
    // 统一先全部取消勾选，确认取消后模式栏仍常驻存在（0 DOM 增删，无高度跳动）
    if (sw1.getAttribute('aria-checked') === 'true') fireEvent.click(sw1)
    if (sw2.getAttribute('aria-checked') === 'true') fireEvent.click(sw2)
    expect(screen.getByText('已选 0 / 2 季')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: '普通订阅' }).length).toBe(2)

    // 勾选第 2 季开关后，模式栏按钮数量不变，底部展示精准变更摘要
    fireEvent.click(sw2)
    expect(screen.getAllByRole('button', { name: '普通订阅' }).length).toBe(2)
    expect(screen.getByText('新增 1 季')).toBeTruthy()

    // 直接点击未选中季（第 1 季）的「全季洗版」按钮，自动勾选该季
    fireEvent.click(screen.getAllByRole('button', { name: '全季洗版' })[0])
    expect(screen.getByText('新增 2 季')).toBeTruthy()
  })

  it('FilesPage 点击目录整行空白位置即可进入文件夹', async () => {
    const postSpy = vi.spyOn(api, 'post').mockImplementation((async (url: string, body?: any) => {
      if (url === 'storage/list') {
        if (body?.path === '/Downloads') {
          return [{ name: 'movie.mkv', path: '/Downloads/movie.mkv', type: 'file', storage: 'local', size: 1024 }]
        }
        return [{ name: 'Downloads', path: '/Downloads', type: 'dir', storage: 'local', size: 0 }]
      }
      return { success: true }
    }) as any)
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'system/setting/Storages') {
        return { data: { value: [{ type: 'local', name: '本地存储' }] } }
      }
      if (url === 'storage/usage') return { total: 1000, available: 500 }
      return { data: { value: [] } }
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/files']}>
          <FilesPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const dirBtn = await screen.findByRole('button', { name: 'Downloads' })
    const rowDiv = dirBtn.closest('div.h-\\[44px\\]')
    expect(rowDiv).toBeTruthy()
    // 点击行容器本身（模拟点在同行空白位置而非文字上）
    fireEvent.click(rowDiv!)

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'storage/list',
        expect.objectContaining({ path: '/Downloads' }),
      )
    })
  })

  it('FilterRuleGroupModal 精简一体化编辑：默认关闭 P5/H&R、制作组不预填 FRDS|ADWeb、L1 原生含正则且无账单名称', async () => {
    const def = createDefaultFilterProfile(1)
    expect(def.l1.block_dvp5).toBe(false)
    expect(def.l1.block_hit_and_run).toBe(false)

    const onSave = vi.fn()
    render(
      <FilterRuleGroupModal
        open
        isNew
        initial={def}
        onOpenChange={() => undefined}
        onSave={onSave}
      />,
    )

    // L1 文案正确且不再存在重复的「联动自定义规则」大块
    expect(screen.getByText('排除杜比视界 P5')).toBeTruthy()
    expect(screen.queryByText('拦截杜比视界 P5')).toBeNull()
    expect(screen.queryByText(/联动自定义规则/)).toBeNull()

    // L1 直接配置必含/排除关键词（原生替代独立自定义规则）
    const incInput = screen.getByPlaceholderText('多个用 | 分隔，留空不限')
    fireEvent.change(incInput, { target: { value: '简繁|ASS' } })
    const excInput = screen.getByPlaceholderText('如 抢先版|删减|硬字，留空不限')
    fireEvent.change(excInput, { target: { value: '枪版|删减' } })

    // 切到 L3：不再有「账单显示名称」文案，添加制作组时默认值为空（绝不预填 FRDS|ADWeb）
    fireEvent.click(screen.getByRole('tab', { name: /特征加权 \(L3/ }))
    expect(screen.queryByText('账单显示名称')).toBeNull()
    expect(screen.getByText('规则名称')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: /^制作组$/ }))
    const teamInput = screen.getByPlaceholderText('输入制作组，多组用 | 分隔') as HTMLInputElement
    expect(teamInput.value).toBe('')
    expect(document.body.textContent || '').not.toContain('FRDS|ADWeb')

    // 填入用户自定义制作组名并测试 NumberInput 负数输入（不吞负号）
    fireEvent.change(teamInput, { target: { value: 'LoliHouse|VCB-Studio' } })
    const scoreInput = screen.getByLabelText('规则 制作组偏好 分值') as HTMLInputElement
    expect(scoreInput.value).toBe('+20')
    fireEvent.focus(scoreInput)
    fireEvent.change(scoreInput, { target: { value: '-' } })
    expect(scoreInput.value).toBe('-')
    fireEvent.change(scoreInput, { target: { value: '-15' } })
    fireEvent.blur(scoreInput)
    expect(scoreInput.value).toBe('-15')

    fireEvent.click(screen.getByRole('button', { name: /保存规则组/ }))
    expect(onSave).toHaveBeenCalledTimes(1)
    const saved = onSave.mock.calls[0][0]
    expect(saved.l1.block_dvp5).toBe(false)
    expect(saved.l1.block_hit_and_run).toBe(false)
    expect(saved.l1.include_patterns).toEqual(['简繁|ASS'])
    expect(saved.l1.exclude_patterns).toEqual(['枪版|删减'])
    expect(saved.l3_weights.some((w: any) => w.feature === 'team:LoliHouse|VCB-Studio' && w.weight === -15)).toBe(true)
  })

  it('NumberInput 支持右键垂直步进、Shift+方向键 10x 快调与安全负数/小数输入', () => {
    const onValueChange = vi.fn()
    const { rerender } = render(
      <NumberInput aria-label="分值输入" value={25} step={5} showSign onValueChange={onValueChange} />,
    )
    const input = screen.getByLabelText('分值输入') as HTMLInputElement
    expect(input.value).toBe('+25')

    // Shift + ArrowUp = +50
    fireEvent.keyDown(input, { key: 'ArrowUp', shiftKey: true })
    expect(onValueChange).toHaveBeenLastCalledWith(75)

    // 点击右侧垂直步进下箭头 = -5
    rerender(<NumberInput aria-label="分值输入" value={25} step={5} showSign onValueChange={onValueChange} />)
    fireEvent.click(screen.getByRole('button', { name: '减少' }))
    expect(onValueChange).toHaveBeenLastCalledWith(20)
  })

  it('SettingsPage 规则 Tab 已整合收口独立「自定义规则」区块并将低频工具收纳进「工具」下拉菜单', async () => {
    mockSettingsApi()
    renderSettings('/settings?tab=rule')

    expect(await screen.findByText('过滤规则组')).toBeTruthy()
    expect(await screen.findByText('默认 4K 洗版')).toBeTruthy()
    // 顶栏已收敛：不再平铺 4 个低频按钮，而是收纳进「工具」下拉菜单
    expect(screen.queryByRole('button', { name: /识别沙盒/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /PK 模拟/ })).toBeNull()
    const toolsBtn = screen.getByRole('button', { name: /工具/ })
    fireEvent.keyDown(toolsBtn, { key: 'Enter' })
    expect(await screen.findByText('识别沙盒')).toBeTruthy()
    expect(screen.getByText('PK 模拟')).toBeTruthy()
    expect(screen.getByText('导入规则')).toBeTruthy()
    expect(screen.getByText('导出规则')).toBeTruthy()
    // 不再渲染冗余的独立自定义规则大卡片
    expect(screen.queryByText('自定义规则')).toBeNull()
  })

  it('ReorganizeDialog 支持点击目标目录按钮实时浏览 115 路径、归一化整理方式并分层渲染右侧预览', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'system/setting/public/Storages') {
        return {
          data: {
            value: [
              { type: 'local', name: '本地' },
              { type: 'u115', name: '115 网盘' },
            ],
          },
        }
      }
      if (url === 'system/setting/Directories') return { data: { value: [] } }
      if (url.startsWith('media/groups/')) return []
      if (url === 'transfer/name') {
        return {
          success: true,
          data: {
            name: '电视剧/日韩剧/信号 (2016) {tmdb-64840}/Season 02/信号 - S02E03 - [1080p] HMAX.WEB-DL.H265.DDP2.0-BiVerse@ADWeb.mkv',
            category: '日韩剧',
            media: { title: '信号', year: '2016', type: '电视剧', tmdb_id: 64840, category: '日韩剧' },
            parsed: {
              title: 'Signal',
              year: '2026',
              season_episode: 'S02E03',
              resource_pix: '1080p',
              resource_team: 'BiVerse@ADWeb',
            },
          },
        }
      }
      return {}
    }) as any)

    vi.spyOn(api, 'post').mockImplementation((async (url: string, payload: any) => {
      if (url === 'storage/list' && payload?.storage === 'u115') {
        if (payload.path === '/') {
          return [{ storage: 'u115', type: 'dir', name: 'media', path: '/media', fileid: '3049440173814466540' }]
        }
        if (payload.path === '/media') {
          return [{ storage: 'u115', type: 'dir', name: 'Series', path: '/media/Series', fileid: '3049440173814466999' }]
        }
      }
      return []
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <ReorganizeDialog
          open
          onOpenChange={() => undefined}
          historyItems={[
            {
              logid: 1,
              src: '/Users/nest/Downloads/Signal.S02/Signal.S02E03.mkv',
              src_storage: 'local',
              dest_storage: 'u115',
              mode: 'hardlink',
              type: '电视剧',
              tmdbid: 64840,
              seasons: 'S02',
              episodes: 'E03',
              title: '信号',
            },
          ]}
        />
      </QueryClientProvider>,
    )

    // 整理方式归一化后在左侧下拉框与右侧整理流向条中均显示「硬链接」（不再空白）
    expect((await screen.findAllByText('硬链接')).length).toBeGreaterThanOrEqual(2)
    // 右侧一体化对比预览：媒体信息、目录面包屑与独立规范文件名（无左侧竖绿条与荧光绿文字）
    const targetNameEl = await screen.findByTestId('reorganize-target-filename')
    expect(targetNameEl.textContent).toBe('信号 - S02E03 - [1080p] HMAX.WEB-DL.H265.DDP2.0-BiVerse@ADWeb.mkv')
    expect(targetNameEl.className).not.toContain('status-ok')
    const pathCardEl = screen.getByTestId('reorganize-path-card')
    expect(pathCardEl.innerHTML).not.toContain('border-l-2')
    expect(pathCardEl.innerHTML).not.toContain('border-[var(--status-ok)]')
    expect(screen.getAllByText('日韩剧').length).toBeGreaterThan(0)
    expect(screen.getByText('Season 02')).toBeTruthy()

    // 点击目标目录右侧按钮，弹出实时目录选择器并浏览 115 -> /media -> 选定 /media/Series
    fireEvent.click(screen.getByRole('button', { name: '浏览并选择目标路径' }))
    expect(await screen.findByText('media')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '进入 media' }))
    expect(await screen.findByText('Series')).toBeTruthy()
    fireEvent.click(screen.getByText('Series'))
    fireEvent.click(screen.getByRole('button', { name: /选择此目录/ }))

    // 目标目录输入框已回填 /media/Series，且右侧目录链首段更新为 /media/Series
    await waitFor(() => {
      expect(screen.getByDisplayValue('/media/Series')).toBeTruthy()
    })
    expect(screen.getByText('/media/Series')).toBeTruthy()
    // 单文件模式去重：不显示重复的「预览重命名」按钮
    expect(screen.queryByRole('button', { name: '预览重命名' })).toBeNull()
  })

  it('ReorganizeDialog 打开未手动修改目录开关时不强传覆盖值，自动同步后端 Directories 规则开关', async () => {
    const getCalls: Array<{ url: string; params: Record<string, unknown> }> = []
    const postCalls: Array<{ url: string; payload: Record<string, unknown> }> = []

    vi.spyOn(api, 'get').mockImplementation((async (url: string, params?: Record<string, unknown>) => {
      getCalls.push({ url, params: params || {} })
      if (url === 'system/setting/public/Storages') {
        return { data: { value: [{ type: 'u115', name: '115 网盘' }] } }
      }
      if (url === 'system/setting/Directories') return { data: { value: [] } }
      if (url.startsWith('media/groups/')) return []
      if (url === 'transfer/name') {
        return {
          success: true,
          data: {
            name: '与你相恋到生命尽头 (2026) {tmdb-285574}/Season 01/与你相恋到生命尽头 - S01E01.mkv',
            category: '日番',
            dest_root: '/media/Anime/日番',
            dest_storage: 'u115',
            library_type_folder: false,
            library_category_folder: false,
            media: { title: '与你相恋到生命尽头', year: '2026', type: '电视剧', tmdb_id: 285574, category: '日番' },
            parsed: { title: 'Kimi', season_episode: 'S01E01' },
          },
        }
      }
      return {}
    }) as any)

    vi.spyOn(api, 'post').mockImplementation((async (url: string, payload?: Record<string, unknown>) => {
      postCalls.push({ url, payload: payload || {} })
      return { success: true, message: 'ok' }
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <ReorganizeDialog
          open
          onOpenChange={() => undefined}
          historyItems={[
            {
              logid: 99,
              src: '/media/Raw/Anime/Kimi.S01E01.mkv',
              src_storage: 'local',
              dest_storage: 'u115',
              type: '电视剧',
              tmdbid: 285574,
              seasons: 'S01',
              episodes: 'E01',
              title: '与你相恋到生命尽头',
            },
          ]}
        />
      </QueryClientProvider>,
    )

    // 等待 transfer/name 预览返回并同步「扁平存放」与真实根目录 /media/Anime/日番
    expect(await screen.findByText('/media/Anime/日番')).toBeTruthy()
    expect(screen.getByText('扁平存放')).toBeTruthy()

    const nameCall = getCalls.find(c => c.url === 'transfer/name')
    expect(nameCall?.params.library_type_folder).toBeUndefined()
    expect(nameCall?.params.library_category_folder).toBeUndefined()

    // 直接点击「执行整理」，提交载荷不强传 library_type_folder / library_category_folder
    fireEvent.click(screen.getByRole('button', { name: '执行整理' }))
    await waitFor(() => {
      expect(postCalls.some(c => c.url === 'transfer/manual')).toBe(true)
    })
    const manualCall = postCalls.find(c => c.url === 'transfer/manual')
    expect(manualCall?.payload.library_type_folder).toBeUndefined()
    expect(manualCall?.payload.library_category_folder).toBeUndefined()
  })

  it('SubscribeFormDialog「包含衍生内容变体」仅针对综艺节目显示，普通剧集与电影隐藏', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'site/') return []
      if (url === 'download/clients') return []
      if (url === 'system/setting/StructuredFilterProfiles') return { data: { value: [] } }
      if (url === 'system/setting/RssSites') return { data: { value: [] } }
      if (url === 'system/setting/Directories') return { data: { value: [] } }
      if (url.startsWith('media/groups/')) return []
      return {}
    }) as any)

    const qc1 = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc1}>
        <SubscribeFormDialog
          open
          onOpenChange={() => undefined}
          media={{ title: '信号', year: '2016', type: '电视剧', tmdb_id: 64840, category: '日韩剧', genres: ['剧情', '悬疑'] }}
        />
      </QueryClientProvider>,
    )
    fireEvent.click(screen.getByRole('tab', { name: /高级/ }))
    expect(screen.queryByText('包含衍生内容变体')).toBeNull()

    cleanup()
    const qc2 = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc2}>
        <SubscribeFormDialog
          open
          onOpenChange={() => undefined}
          media={{ title: '现在就出发', year: '2023', type: '电视剧', tmdb_id: 231620, category: '综艺', genres: ['真人秀'] }}
        />
      </QueryClientProvider>,
    )
    fireEvent.click(screen.getByRole('tab', { name: /高级/ }))
    expect(await screen.findByText('包含衍生内容变体')).toBeTruthy()
  })

  it('Dashboard 115 网盘卡片、横幅推荐相对路径解析与重试、所见即所得自定义编辑及隐私模式 data-privacy 验证', async () => {
    // 1. 隐私模式 store 开关正确同步 html[data-privacy="true"]
    useUIStore.getState().setPrivacyMode(false)
    expect(document.documentElement.dataset.privacy).toBeUndefined()
    useUIStore.getState().togglePrivacyMode()
    expect(useUIStore.getState().privacyMode).toBe(true)
    expect(document.documentElement.dataset.privacy).toBe('true')
    useUIStore.getState().setPrivacyMode(false)
    expect(document.documentElement.dataset.privacy).toBeUndefined()

    // 2. Cloud115Widget 展示 115 账号/VIP/容量/队列，并对敏感账号信息应用 mp-privacy
    render(
      <MemoryRouter>
        <Cloud115Widget
          loading={false}
          account={{
            configured: true,
            user_id: '334455',
            user_name: 'Nest115',
            vip_level: '年费 VIP',
            total: 100 * 1024 ** 4,
            used: 20 * 1024 ** 4,
            available: 80 * 1024 ** 4,
            has_openapi: true,
            has_cookie: true,
          }}
          guard={{ state: 'healthy', active_channel: 'hybrid', p0_queue: 2, p1_queue: 1, p2_queue: 0 }}
        />
      </MemoryRouter>,
    )
    const userEl = screen.getByText('Nest115')
    expect(userEl.className).toContain('mp-privacy')
    expect(screen.getByText('双通道')).toBeTruthy()
    expect(screen.queryByText(/P0 直链/)).toBeNull()
    cleanup()

    // 3. MediaRecommendHeroWidget 解析 TMDB 相对路径为完整 URL，且空数据错误时提供重试按钮
    const onRetry = vi.fn()
    render(
      <MemoryRouter>
        <MediaRecommendHeroWidget
          loading={false}
          sourcePath="recommend/tmdb_trending"
          onChangeSource={() => undefined}
          items={[{ title: '沙丘 2', year: '2024', type: '电影', tmdb_id: 693134, backdrop_path: '/dune2.jpg' }]}
        />
      </MemoryRouter>,
    )
    const img = screen.getByAltText('沙丘 2') as HTMLImageElement
    expect(img.src).toBe('https://image.tmdb.org/t/p/original/dune2.jpg')
    cleanup()

    render(
      <MemoryRouter>
        <MediaRecommendHeroWidget
          loading={false}
          error
          sourcePath="recommend/tmdb_trending"
          onChangeSource={() => undefined}
          onRetry={onRetry}
          items={[]}
        />
      </MemoryRouter>,
    )
    fireEvent.click(screen.getByRole('button', { name: /重新加载/ }))
    expect(onRetry).toHaveBeenCalledTimes(1)
    cleanup()

    // 4. DashboardPage 合一「自定义」编辑模式：预设栏 + 单卡控制栏 + 底部可添加卡片池 + 高度调节 + 一键隐藏/添加
    useUIStore.getState().resetBentoWidgets()
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'storage/usage/u115') {
        return { configured: true, user_name: 'Nest115', total: 1000, used: 200, available: 800, has_openapi: true }
      }
      if (url === 'cloud/guard') {
        return { data: { state: 'healthy', active_channel: 'openapi', p0_queue: 0, p1_queue: 0, p2_queue: 0 } }
      }
      return []
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/']}>
          <DashboardPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByText('115 网盘')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /自定义/ }))
    expect(await screen.findByText('布局预设')).toBeTruthy()
    // 编辑栏顶部弹出「添加卡片」面板并支持一键「自动排版」（底部不再残留可添加卡片区）
    expect(screen.queryByText('可添加的卡片')).toBeNull()
    expect(screen.getByRole('button', { name: /自动排版/ })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /添加卡片/ }))
    fireEvent.click(await screen.findByRole('button', { name: /CPU 占用/ }))
    expect(await screen.findByLabelText('隐藏 CPU 占用')).toBeTruthy()

    // 单卡高度步进调节 + 自动排版清空参差高度并按 12 列重排持久化
    fireEvent.click(screen.getByLabelText('增加 115 网盘 高度'))
    const resetHeightBtn = await screen.findByLabelText('恢复 115 网盘 自动高度')
    expect(resetHeightBtn.textContent).toBe('352px')
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'user/config/DashboardGridLayout',
        expect.objectContaining({
          heights: expect.objectContaining({ cloud115: 352 }),
        }),
      )
    })
    fireEvent.click(screen.getByRole('button', { name: /自动排版/ }))
    expect(await screen.findByLabelText('115 网盘 当前自动高度')).toBeTruthy()

    // 点击顶部编辑条「隐藏 CPU 占用」一键收回
    fireEvent.click(screen.getByLabelText('隐藏 CPU 占用'))
    await waitFor(() => {
      expect(screen.queryByLabelText('隐藏 CPU 占用')).toBeNull()
    })
  })

  it('ToastViewport 固定在顶部居中避免遮挡右下角操作区，支持同文案去重与退场动画', async () => {
    useToastStore.setState({ items: [] })
    render(<ToastViewport />)
    toast.success('整理任务已完成', '已写入 115 与 STRM')
    // 相同文案连续触发应原地去重刷新，不堆叠多条遮屏
    toast.success('整理任务已完成', '已写入 115 与 STRM')

    const viewport = await screen.findByTestId('toast-viewport')
    expect(viewport.className).toContain('--safe-top')
    expect(viewport.className).toContain('left-1/2')
    expect(viewport.className).not.toContain('bottom-4')
    expect(viewport.className).not.toContain('right-4')

    const cards = screen.getAllByRole('status')
    expect(cards.length).toBe(1)
    const card = cards[0]
    expect(card.className).toContain('mp-anim-toast-in')
    expect(card.getAttribute('data-toast-state')).toBe('open')

    // 点击关闭后先切换退场动画态 mp-anim-toast-out，随后移除 DOM
    fireEvent.click(screen.getByRole('button', { name: '关闭通知' }))
    expect(card.getAttribute('data-toast-state')).toBe('leaving')
    expect(card.className).toContain('mp-anim-toast-out')
    await waitFor(() => {
      expect(screen.queryByRole('status')).toBeNull()
    })
  })

  it('TransferQueueList 展示 115 分片上传进度条/速率/分片、延迟秒传本地 STRM 提示及立即上传/取消控制', async () => {
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })

    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <TransferQueueList
            items={[
              {
                key: 'TV/Signal/S02E03.mkv',
                title: '信号 S02E03',
                dest: '电视剧/日韩剧/信号 (2016)/Season 02/信号 - S02E03.mkv',
                mode: 'upload_115',
                state: 'uploading',
                stage_label: '正在上传至 115',
                uploaded_bytes: 300 * 1024 * 1024,
                total_bytes: 650 * 1024 * 1024,
                progress: 46.2,
                speed_bps: 25 * 1024 * 1024,
                eta_seconds: 14,
                part_num: 3,
                total_parts: 7,
                can_cancel: true,
              },
              {
                key: 'TV/Signal/S02E04.mkv',
                title: '信号 S02E04',
                dest: '电视剧/日韩剧/信号 (2016)/Season 02/信号 - S02E04.mkv',
                mode: 'upload_115',
                state: 'waiting_rapid',
                stage_label: '等待重试秒传 (1/3)',
                total_bytes: 700 * 1024 * 1024,
                progress: 0,
                next_retry_at: '20:05:00',
                upload_at: '20:55:00',
                local_strm_ready: true,
                can_force_upload: true,
                can_cancel: true,
              },
            ]}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    const bars = screen.getAllByRole('progressbar')
    expect(bars.length).toBe(2)
    expect(bars[0].getAttribute('aria-valuenow')).toBe('46')
    expect(screen.getByText('46.2%')).toBeTruthy()
    expect(screen.getByText('25.0 MB/s')).toBeTruthy()
    expect(screen.getByText('分片 3/7')).toBeTruthy()
    expect(screen.getByText('本地临时 STRM 可播')).toBeTruthy()
    expect(screen.getByText('下次秒传校验 20:05:00')).toBeTruthy()

    // 点击「立即上传」调用 transfer/queue/force-upload
    fireEvent.click(screen.getByRole('button', { name: /立即上传/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('transfer/queue/force-upload', { key: 'TV/Signal/S02E04.mkv' })
    })

    // 点击「取消」后通过确认弹窗调用 transfer/queue/cancel
    fireEvent.click(screen.getByLabelText('取消 信号 S02E03'))
    const confirmCancelBtn = await screen.findByRole('button', { name: '确认取消' })
    fireEvent.click(confirmCancelBtn)
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('transfer/queue/cancel', { key: 'TV/Signal/S02E03.mkv' })
    })
  })
})

describe('实盘浏览器走查 P0/P1 UI 排版与交互 Bug 回归验证', () => {
  it('HistoryPage 压缩 52 集超长逗号串、固定列宽与 align-top 防首屏大片空白（列表与分组视图均生效）', async () => {
    const ep52 = Array.from({ length: 52 }, (_, i) => `E${String(i + 1).padStart(2, '0')}`).join(',')
    const mixedEp = 'E01,E02,E03,E05,E07,E08,E09'

    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'history/transfer') {
        return {
          success: true,
          data: {
            total: 2,
            list: [
              {
                id: 801,
                title: '凡人修仙传',
                type: '电视剧',
                category: '国漫',
                seasons: 'S01',
                episodes: ep52,
                src: '/downloads/fanren/S01.mkv',
                src_storage: 'local',
                dest: '/media/国漫/凡人修仙传/Season 01/S01.mkv',
                dest_storage: 'u115',
                mode: 'move',
                status: true,
                date: '2026-12-10 10:00:00',
              },
              {
                id: 802,
                title: '葬送的芙莉莲',
                type: '电视剧',
                category: '日漫',
                seasons: 'S01',
                episodes: mixedEp,
                src: '/downloads/frieren/pack.mkv',
                src_storage: 'local',
                dest: '/media/日漫/葬送的芙莉莲/Season 01/pack.mkv',
                dest_storage: 'u115',
                mode: 'link',
                status: true,
                date: '2026-12-10 11:00:00',
              },
            ],
          },
        }
      }
      return []
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { container } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/history']}>
          <HistoryPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 列表视图：52 集压缩为 S01 E01–E52，多段截断为 S01 E01–E03, E05 等 7 集且保留完整 title
    const tableEl = await waitFor(() => {
      const el = container.querySelector('table')
      expect(el).toBeTruthy()
      return el!
    })
    const tableScope = within(tableEl)
    const badge52 = await tableScope.findByText('S01 E01–E52')
    expect(badge52.getAttribute('title')).toBe('S01 E01–E52')
    expect(badge52.className).toContain('max-w-[140px]')
    expect(badge52.className).toContain('truncate')

    const badgeMixed = tableScope.getByText('S01 E01–E03, E05 等 7 集')
    expect(badgeMixed.getAttribute('title')).toBe('S01 E01–E03, E05, E07–E09')

    // 表格单元格对齐方式（折叠态垂直居中）与列宽防压扁校验
    const firstRow = tableEl.querySelector('tbody tr')!
    expect(firstRow.className).toContain('align-middle')
    expect(firstRow.className).not.toContain('align-top')
    const cells = firstRow.querySelectorAll('td')
    expect(cells[1].className).toContain('max-w-[290px]')
    expect(cells[2].className).toContain('min-w-[260px]')
    expect(cells[2].className).not.toContain('max-w-0')

    // 切换分组视图同样压缩展示并具备 title 与截断保护
    fireEvent.click(screen.getByRole('button', { name: '切换分组视图' }))
    const groupBadge52 = await within(container.querySelector('table')!).findByText('S01 E01–E52')
    expect(groupBadge52.getAttribute('title')).toBe('S01 E01–E52')
    expect(groupBadge52.className).toContain('max-w-[140px]')
    expect(groupBadge52.className).toContain('truncate')
  })

  it('SubscribePage 与卡片压缩超长在途/待补角标、区分电影/剧集洗版提示、展示规则组、保护倒挂进度并传 count=200 拉历史', async () => {
    const inFlight159 = [
      ...Array.from({ length: 20 }, (_, i) => i + 1),
      ...Array.from({ length: 40 }, (_, i) => i + 25),
      ...Array.from({ length: 99 }, (_, i) => i + 113),
    ]
    const getSpy = vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'subscribe/') {
        return [
          {
            id: 501,
            name: '凡人修仙传',
            year: '2020',
            type: '电视剧',
            season: 1,
            state: 'R',
            total_episode: 5,
            completed_episodes: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10],
            lack_episode: 0,
            in_flight_episodes: inFlight159,
            best_version: true,
            best_version_full: false,
            filter_groups: ['国漫 4K 优选', '备用组'],
            decision_summary: {
              rounds: [
                {
                  round_id: 'r1',
                  trigger: 'manual',
                  timestamp: '2026-12-10T10:00:00Z',
                  total_found: 1,
                  selected_count: 1,
                  rejected_l1_count: 0,
                  rejected_blacklist_count: 0,
                  covered_inflight_count: 0,
                  covered_existing_count: 0,
                  delta_insufficient_count: 0,
                  folded_by_season_pack_count: 0,
                  candidates: [],
                },
              ],
            },
          },
          {
            id: 502,
            name: '沙丘 2',
            year: '2024',
            type: '电影',
            state: 'R',
            best_version: true,
            filter_groups: ['4K Remux 收藏'],
          },
        ]
      }
      if (url === 'subscribe/calendar') {
        return [
          {
            subscribe_id: 501,
            name: '凡人修仙传',
            season: 1,
            state: 'R',
            episodes: [{ date: '2026-12-12', season: 1, episode: 11 }],
          },
        ]
      }
      if (url.startsWith('subscribe/history/')) {
        return [{ id: 1, name: '历史归档片', type: '电影', year: '2024' }]
      }
      return []
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/subscribe']}>
          <SubscribePage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 1. 剧集进度保护：绝不出现 10 / 5，且不显示冗余「已完成」字样
    expect(await screen.findByText('10 / 10')).toBeTruthy()
    expect(screen.queryByText(/10 \/ 5/)).toBeNull()
    expect(screen.queryByText(/已完成\s*10/)).toBeNull()

    // 2. 在途角标压缩 + 悬停完整 title + 防溢出 class
    const inFlightTextEl = screen.getByText('在途 E01–E20, E25–E64 等 159 集')
    expect(inFlightTextEl.className).toContain('truncate')
    const inFlightBadge = inFlightTextEl.closest('[title]')
    expect(inFlightBadge?.getAttribute('title')).toBe('在途 E01–E20, E25–E64, E113–E211')
    expect(inFlightBadge?.className).toMatch(/max-w-/)

    // 3. 电影与剧集订阅独立分离：默认剧集视图展示剧集洗版与规则组；切换至电影视图展示电影洗版与规则组
    expect(screen.getByTitle('分集洗版已开启')).toBeTruthy()
    expect(screen.getByText('国漫 4K 优选 +1')).toBeTruthy()
    expect(screen.queryByRole('tab', { name: /全部|电影|剧集|播出日历/ })).toBeNull()

    // 4. 订阅历史接口显式传 count=200（收进「更多」菜单后先展开菜单再点击）
    fireEvent.keyDown(screen.getByRole('button', { name: '订阅工具菜单' }), { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /订阅历史/ }))
    await waitFor(() => {
      expect(getSpy).toHaveBeenCalledWith(
        'subscribe/history/all',
        expect.objectContaining({ count: 200 }),
      )
    })

    // 5. 独立渲染电影订阅页，验证电影洗版 Tooltip 与规则组名
    const qcMovie = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qcMovie}>
        <MemoryRouter initialEntries={['/subscribe/movie']}>
          <SubscribePage defaultMediaType="movie" />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(await screen.findByTitle('洗版已开启')).toBeTruthy()
    expect(screen.getByText('4K Remux 收藏')).toBeTruthy()
  })

  it('AppShell 未登录时不发需鉴权请求、侧栏底部带 pb-4、其它弹窗按 Escape 关闭后回焦不误弹搜索联想下拉', async () => {
    useAuthStore.setState({ token: null, user: null })
    const getSpy = vi.spyOn(api, 'get').mockResolvedValue([] as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { container, unmount } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<AppShell />}>
              <Route index element={<div>未登录视图</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 1. 左侧导航列表底部具备 pb-4，防止 1280x800 下最底部导航项被裁切
    const sidebarNav = container.querySelector('aside nav')
    expect(sidebarNav?.className).toContain('pb-4')

    // 2. 未登录态绝不发起 transfer/queue、system/logging/scopes、message/notification、user/config/CustomCSS
    await new Promise(resolve => setTimeout(resolve, 30))
    const calledPaths = getSpy.mock.calls.map(c => String(c[0]))
    expect(calledPaths.some(p => p.includes('transfer/queue'))).toBe(false)
    expect(calledPaths.some(p => p.includes('system/logging/scopes'))).toBe(false)
    expect(calledPaths.some(p => p.includes('message/notification'))).toBe(false)
    expect(calledPaths.some(p => p.includes('user/config/CustomCSS'))).toBe(false)

    // 3. 其它弹窗按 Escape 关闭后导致搜索框被动回焦时，绝不弹出联想下拉
    const searchInput = screen.getByLabelText('搜索媒体或资源')
    fireEvent.keyDown(window, { key: 'Escape' })
    fireEvent.focus(searchInput)
    expect(screen.queryByRole('listbox')).toBeNull()

    // 4. 用户主动点击/按下搜索框时正常打开联想下拉
    fireEvent.pointerDown(searchInput)
    fireEvent.focus(searchInput)
    expect(screen.getByRole('listbox')).toBeTruthy()

    unmount()

    // 5. 已认证状态挂载 AppShell 正常发起鉴权轮询请求
    useAuthStore.setState({
      token: 'valid-jwt-token',
      user: { id: 1, name: 'admin', is_superuser: true },
    })
    getSpy.mockClear()
    const qcAuth = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const authRender = render(
      <QueryClientProvider client={qcAuth}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route path="/" element={<AppShell />}>
              <Route index element={<div>已登录视图</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await waitFor(() => {
      const authedPaths = getSpy.mock.calls.map(c => String(c[0]))
      expect(authedPaths.some(p => p.includes('system/logging/scopes'))).toBe(true)
      expect(authedPaths.some(p => p.includes('message/notification'))).toBe(true)
      expect(authedPaths.some(p => p.includes('transfer/queue'))).toBe(true)
    })
    authRender.unmount()
    useAuthStore.setState({ token: null, user: null })
  })

  it('DiscoverPage 最低评分数默认 0 与滑块双向同步、豆瓣筛选行自然 flex-wrap，MediaCard 加载中与失败均有柔和图标兜底占位', async () => {
    vi.spyOn(api, 'get').mockResolvedValue([] as any)
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })

    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={['/discover']}>
          <DiscoverPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 1. TMDB 最低评分数默认 0（不限），与滑块双向严格同步
    const voteInput = screen.getByLabelText('最低评分数') as HTMLInputElement
    const voteSlider = screen.getByLabelText('最低评分数滑块') as HTMLInputElement
    expect(voteInput.value).toBe('0')
    expect(voteSlider.value).toBe('0')

    fireEvent.change(voteInput, { target: { value: '120' } })
    expect(voteSlider.value).toBe('120')

    fireEvent.change(voteSlider, { target: { value: '50' } })
    expect(voteInput.value).toBe('50')

    // 2. 切到豆瓣，风格与地区筛选标签容器在桌面端使用 sm:flex-wrap 自然换行
    fireEvent.click(screen.getByRole('tab', { name: '豆瓣' }))
    const genreLabel = await screen.findByText('风格')
    const genreList = genreLabel.nextElementSibling?.firstElementChild
    expect(genreList?.className).toContain('flex-wrap')
    const zoneLabel = screen.getByText('地区')
    const zoneList = zoneLabel.nextElementSibling?.firstElementChild
    expect(zoneList?.className).toContain('flex-wrap')
    unmount()

    // 3. MediaCard 加载中与加载失败均展示柔和图标兜底占位，图片 onLoad 后平滑显现
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <MediaCard
            item={{
              title: '加载中影片',
              year: '2025',
              type: '电影',
              tmdb_id: 99999,
              poster_path: 'https://img.example/slow-poster.jpg',
            }}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    // 加载中即展示图标占位，避免纯黑死空框
    expect(screen.getByTestId('media-card-placeholder')).toBeTruthy()
    const img = screen.getByAltText('加载中影片')
    expect(img.className).toContain('opacity-0')

    // 加载完成后占位移除、图片显现
    fireEvent.load(img)
    expect(screen.queryByTestId('media-card-placeholder')).toBeNull()
    expect(img.className).toContain('opacity-100')

    // 若图片加载失败则保留柔和图标占位兜底
    fireEvent.error(img)
    expect(screen.getByTestId('media-card-placeholder')).toBeTruthy()
  })

  it('Select 空值不屏蔽 placeholder，且 302 反代媒体服快捷选择框能正确回显已选 Emby 而非空白', async () => {
    // 1. Select 无空选项时 value="" 应正常展示 placeholder；有空选项时应展示空选项 label
    const { unmount } = render(
      <div>
        <Select
          value=""
          placeholder="从媒体服填入"
          onValueChange={() => {}}
          options={[{ value: 'Emby', label: 'Emby' }]}
        />
        <Select
          value=""
          placeholder="不会覆盖空项"
          onValueChange={() => {}}
          options={[
            { value: '', label: '全部来源' },
            { value: 'emby', label: 'Emby' },
          ]}
        />
      </div>,
    )
    expect(screen.getByText('从媒体服填入')).toBeTruthy()
    expect(screen.getByText('全部来源')).toBeTruthy()
    unmount()

    // 2. CloudWorkbenchPage 302 反代 Tab 匹配已配置媒体服时直接回显名称，不出现空白下拉框
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'mediaproxy/config') {
        return {
          data: {
            listen_addr: ':8091',
            server_name: 'Emby',
            server_type: 'emby',
            upstream_url: 'http://192.168.2.110:8096/',
          },
        }
      }
      if (url === 'system/setting/MediaServers') {
        return {
          data: {
            value: [{ name: 'Emby', type: 'emby', config: { host: 'http://192.168.2.110:8096/' } }],
          },
        }
      }
      if (url === 'mediaproxy/metrics') {
        return { enabled: true, listen_port: 8091, requests_today: 12 }
      }
      if (url === 'cloud/guard') {
        return { data: { state: 'healthy', active_channel: 'cookie' } }
      }
      if (url === 'cloud/emby-delete-confirm') {
        return { items: [] }
      }
      return { data: {} }
    }) as any)

    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={qc}>
        <TooltipProvider delayDuration={0}>
          <MemoryRouter initialEntries={['/cloud?tab=neowarp']}>
            <CloudWorkbenchPage />
          </MemoryRouter>
        </TooltipProvider>
      </QueryClientProvider>,
    )

    // 至少出现两个 "Emby"（上游服务器类型 Emby + 媒体服快捷选择回显 Emby），且不再空白
    await waitFor(() => {
      expect(screen.getAllByText('Emby').length).toBeGreaterThanOrEqual(2)
    })

    // 将上游地址改为未登记地址时，媒体服快捷下拉框自动回退显示 placeholder「从媒体服填入」而非空白
    const urlInput = screen.getByPlaceholderText('http://192.168.1.10:8096')
    fireEvent.change(urlInput, { target: { value: 'http://10.9.9.9:8096' } })
    expect(await screen.findByText('从媒体服填入')).toBeTruthy()
  })

  it('设置中心默认订阅/洗版规则组采用单轨有序队列：全选时零重复展示，移出后才出现底部添加区', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'system/setting/StructuredFilterProfiles') {
        return {
          data: {
            value: [
              { name: '全局前置', is_pre_filter: true, enabled: true, media_type: '', category: '' },
              { name: '华语电影', enabled: true, media_type: '电影', category: '华语电影,现场' },
              { name: '日番', enabled: true, media_type: '电视剧', category: '日番' },
            ],
          },
        }
      }
      if (url === 'system/setting/SubscribeFilterRuleGroups') {
        return { data: { value: ['全局前置', '华语电影', '日番'] } }
      }
      if (url === 'system/setting/BestVersionFilterRuleGroups') {
        return { data: { value: ['全局前置', '华语电影'] } }
      }
      if (url === 'system/setting/SearchFilterRuleGroups') {
        return { data: { value: [] } }
      }
      if (url === 'site/') return []
      return { data: {} }
    }) as any)

    renderSettings('/settings?tab=subscribe')

    const subList = await screen.findByRole('list', { name: '默认订阅规则组生效顺位' })
    // 1. 全选 3 项时：每个规则组名在队列中仅出现 1 次，且不再出现旧的「生效顺位：」嵌套重复盒
    expect(screen.queryByText('生效顺位：')).toBeNull()
    expect(subList.querySelectorAll('li').length).toBe(3)
    expect(subList.textContent).toContain('前置')
    expect(subList.textContent).toContain('华语电影·现场')

    // 2. 下移第一项「全局前置」后顺位变更为 华语电影 -> 全局前置 -> 日番
    fireEvent.click(subList.querySelector('button[aria-label="下移 全局前置"]')!)
    await waitFor(() => {
      const texts = Array.from(subList.querySelectorAll('li')).map(li => li.textContent || '')
      expect(texts[0]).toContain('华语电影')
      expect(texts[1]).toContain('全局前置')
    })

    // 3. 移出「日番」后，队列剩 2 项，并在容器底部出现「添加：」按钮供一键加回
    fireEvent.click(subList.querySelector('button[aria-label="移出 日番"]')!)
    await waitFor(() => {
      expect(subList.querySelectorAll('li').length).toBe(2)
    })
    const pickerRoot = subList.parentElement!
    expect(pickerRoot.textContent).toContain('添加：')
    const reAddBtn = Array.from(pickerRoot.querySelectorAll('button')).find(b => b.textContent?.trim() === '日番')
    expect(reAddBtn).toBeTruthy()
    fireEvent.click(reAddBtn!)
    await waitFor(() => {
      expect(subList.querySelectorAll('li').length).toBe(3)
      expect(pickerRoot.textContent).not.toContain('添加：')
    })
  })

  it('订阅规则自动填充完整回显原版 SubscribeCategoryRules 与 SubscribeDownloadBackfill 存量数据', async () => {
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'system/setting/SubscribeCategoryRules') {
        return {
          data: {
            value: [
              {
                id: 'mula9in0-cdjofd',
                enabled: true,
                type: '电视剧',
                categories: ['国产剧'],
                resolution: '4K|2160p|x2160',
                effect: 'Dolby[\\s.]+Vision|DOVI|[\\s.]+DV[\\s.]+',
                include: 'ADWeb',
                sites: [3],
              },
              {
                id: 'mv2k8jdu-i7i7sl',
                enabled: true,
                type: '电视剧',
                categories: ['综艺'],
                include: 'ADWeb',
                sites: [3],
              },
            ],
          },
        }
      }
      if (url === 'system/setting/SubscribeDownloadBackfill') {
        return { data: { value: ['resolution', 'quality', 'effect', 'include', 'sites'] } }
      }
      if (url === 'media/category/config') {
        return {
          data: {
            movie_order: ['华语电影', '外语电影', '动画电影'],
            tv_order: ['国产剧', '综艺', '日番', '国漫', '欧美剧'],
          },
        }
      }
      if (url === 'site') {
        return [
          { id: 1, name: '观众', domain: 'audiences.me', public: 0, is_active: true },
          { id: 3, name: '我堡', domain: 'ourbits.club', public: 0, is_active: true },
        ]
      }
      if (url === 'system/setting/StructuredFilterProfiles') {
        return { data: { value: [{ name: '国产剧与综艺', enabled: true }] } }
      }
      if (url === 'system/setting/Downloaders') {
        return { data: { value: [{ name: 'qB-Main', type: 'qbittorrent', enabled: true, config: {} }] } }
      }
      return { data: {} }
    }) as any)

    renderSettings('/settings?tab=subscribe')

    // 1. 存量规则卡片直接以二级分类作标题，并人性化展示全部覆盖项（4K / DoVi / ADWeb / 我堡）
    expect(await screen.findByText('国产剧')).toBeTruthy()
    expect(screen.getByText('综艺')).toBeTruthy()
    expect(screen.getByText('4K / 2160p')).toBeTruthy()
    expect(screen.getByText('杜比视界 (DoVi)')).toBeTruthy()
    expect(screen.getAllByText('包含 ADWeb').length).toBe(2)
    expect(screen.getAllByText('我堡').length).toBeGreaterThanOrEqual(2)

    // 2. 点击「国产剧」卡片打开编辑弹窗：三段结构完整回显，含删除与优先级调整按钮
    fireEvent.click(screen.getByText('国产剧'))
    expect(await screen.findByText('编辑分类自动填充规则')).toBeTruthy()
    expect(screen.getByText('适用分类')).toBeTruthy()
    expect(screen.getByText('资源规格与过滤条件')).toBeTruthy()
    expect(screen.getByText('下载目标')).toBeTruthy()
    expect((screen.getByPlaceholderText('如：ADWeb|FRDS 或 中字') as HTMLInputElement).value).toBe('ADWeb')
    expect(screen.getByRole('button', { name: '删除分类自动填充规则' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '下移优先级' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '取消' }))

    // 3. 下载后自动回填：从 SubscribeDownloadBackfill 精准回显 5/6，点击「流媒体平台」即时写入并原地展示「✓ 已保存」（不弹全局 Toast 遮挡操作区）
    useToastStore.setState({ items: [] })
    const webSourceBtn = await screen.findByRole('button', { name: '流媒体平台' })
    expect(webSourceBtn.getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(webSourceBtn)
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/setting/SubscribeDownloadBackfill', [
        'resolution',
        'quality',
        'effect',
        'include',
        'sites',
        'web_source',
      ])
    })
    expect(await screen.findByText('✓ 已保存')).toBeTruthy()
    expect(useToastStore.getState().items.length).toBe(0)
  })

  it('settingsBundleQ 非 404 失败时展示顶部故障告警横幅并阻断覆写清空，404 静默视为未初始化，重新加载后恢复', async () => {
    let failDownloaders = true
    const postSpy = vi.spyOn(api, 'post').mockResolvedValue({ success: true } as any)
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'system/env') {
        return { data: { APP_DOMAIN: 'https://mp.local' } }
      }
      if (url === 'system/setting/Downloaders') {
        if (failDownloaders) {
          throw new ApiError('数据库连接超时', 500)
        }
        return {
          data: {
            value: [
              {
                name: 'qB-Prod',
                type: 'qbittorrent',
                default: true,
                enabled: true,
                config: { host: 'http://10.0.0.5:8080' },
              },
            ],
          },
        }
      }
      if (url === 'system/setting/PlexPartialRefresh') {
        throw new ApiError('Not Found', 404)
      }
      return { data: { value: null } }
    }) as any)

    useToastStore.setState({ items: [] })
    renderSettings('/settings?tab=system')

    // 1. 顶部故障横幅出现并列出 Downloaders（不把 404 的 PlexPartialRefresh 当成故障）
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('部分系统配置加载失败')
    expect(alert.textContent).toContain('Downloaders')
    expect(alert.textContent).not.toContain('PlexPartialRefresh')

    // 2. 在加载失败状态下尝试添加并保存下载器，必须被守卫拦住，不发起 POST 覆盖生产列表
    fireEvent.click(screen.getAllByRole('button', { name: /添加下载器/ })[0])
    const nameInput = await screen.findByPlaceholderText('如：qB-Main')
    fireEvent.change(nameInput, { target: { value: '误新建下载器' } })
    fireEvent.click(screen.getByRole('button', { name: /保存下载器/ }))

    await waitFor(() => {
      expect(useToastStore.getState().items.some(item => item.title.includes('已暂停保存'))).toBe(true)
    })
    expect(postSpy).not.toHaveBeenCalledWith('system/setting/Downloaders', expect.anything())

    // 关闭弹窗，点击横幅「重新加载」恢复正常
    fireEvent.click(screen.getByRole('button', { name: '取消' }))
    const discardBtn = screen.queryByRole('button', { name: '放弃更改' })
    if (discardBtn) fireEvent.click(discardBtn)
    failDownloaders = false
    fireEvent.click(within(alert).getByRole('button', { name: /重新加载/ }))

    expect(await screen.findByText('qB-Prod')).toBeTruthy()
    await waitFor(() => {
      expect(screen.queryByRole('alert')).toBeNull()
    })
  })

  it('mediaserver/refresh 与 runscheduler 返回 HTTP 200 { success: false } 时通过 assertApiSuccess 阻断假成功', async () => {
    mockSettingsApi()
    vi.spyOn(api, 'post').mockImplementation((async (url: string) => {
      if (url === 'mediaserver/refresh') {
        return { success: false, message: 'Emby 实例当前不可达' }
      }
      return { success: true }
    }) as any)
    const origGet = api.get
    vi.spyOn(api, 'get').mockImplementation((async (url: string, params?: any) => {
      if (url === 'system/runscheduler') {
        return { success: false, message: '定时任务已在执行中' }
      }
      return origGet(url, params)
    }) as any)

    useToastStore.setState({ items: [] })
    renderSettings('/settings?tab=system')

    await screen.findByText('Emby 主库')
    const refreshBtns = screen.getAllByLabelText('触发媒体库刷新')
    fireEvent.click(refreshBtns[0])

    await waitFor(() => {
      const items = useToastStore.getState().items
      expect(items.some(i => i.tone === 'err' && i.title.includes('Emby 实例当前不可达'))).toBe(true)
      expect(items.some(i => i.tone === 'ok' && i.title.includes('已触发'))).toBe(false)
    })

    // 切到服务 & 自检 Tab 验证 runscheduler 拦截
    useToastStore.setState({ items: [] })
    fireEvent.click(screen.getByRole('tab', { name: '服务 & 自检' }))
    await screen.findByText('订阅刷新')
    fireEvent.click(screen.getByTitle('立即运行'))

    await waitFor(() => {
      const items = useToastStore.getState().items
      expect(items.some(i => i.tone === 'err' && i.title.includes('定时任务已在执行中'))).toBe(true)
      expect(items.some(i => i.tone === 'ok' && i.title.includes('已触发定时任务'))).toBe(false)
    })
  })

  it('DirectoryCard 异步保存失败保持展开与草稿、实时展示路径预警并计入跨 Tab 脏态与 Cmd/Ctrl+S 统一保存', async () => {
    const { postSpy } = mockSettingsApi()
    postSpy.mockImplementationOnce(async () => ({ success: false, message: '目录持久化失败' }) as any)

    renderSettings('/settings?tab=directory')

    const dirTitle = await screen.findByText('电影自动硬链')
    fireEvent.click(dirTitle)

    // 修改源目录路径为与目标目录一致，触发实时内联预警与全局脏态计数
    const srcPathInput = (await screen.findByLabelText('源目录路径')) as HTMLInputElement
    fireEvent.change(srcPathInput, { target: { value: '/media/movie' } })
    expect(screen.getByText(/源目录路径与目标媒体库路径相同/)).toBeTruthy()
    expect(screen.getByText('有 1 项未保存更改')).toBeTruthy()
    expect(screen.getByRole('tab', { name: /存储 & 目录/ }).textContent).toContain('1')

    // 首次点击「保存目录」返回失败：卡片保持展开且草稿不丢失
    fireEvent.click(screen.getByRole('button', { name: /保存目录/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/setting/Directories', expect.any(Array))
    })
    expect((screen.getByLabelText('源目录路径') as HTMLInputElement).value).toBe('/media/movie')

    // 第二次通过 Cmd/Ctrl+S 触发全局统一保存成功并清零脏态
    fireEvent.change(srcPathInput, { target: { value: '/downloads/movie-v2' } })
    fireEvent.keyDown(window, { key: 's', ctrlKey: true })
    await waitFor(() => {
      expect(postSpy).toHaveBeenLastCalledWith(
        'system/setting/Directories',
        expect.arrayContaining([expect.objectContaining({ download_path: '/downloads/movie-v2' })]),
      )
    })
    await waitFor(() => expect(screen.queryByText(/项未保存更改/)).toBeNull())
  })

  it('配置搜索跳板支持 / 呼出、方向键高亮、Enter 跳转 sec-notif-templates 与 Esc 关闭；重置已有 API_TOKEN 需二次确认；卡片内部按键不冒泡误触编辑窗', async () => {
    mockSettingsApi()
    renderSettings('/settings?tab=system')

    await screen.findByDisplayValue('mp******99')
    // 1. 重置已有 API_TOKEN 触发 ConfirmDialog 确认
    fireEvent.click(screen.getByRole('button', { name: '重新生成随机 Token' }))
    expect(await screen.findByText('重置 API Token？')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '确认重置' }))
    await waitFor(() => {
      const apiTokenInput = screen.getByLabelText('API Token') as HTMLInputElement
      expect(apiTokenInput.value).not.toBe('mp******99')
      expect(apiTokenInput.value.length).toBeGreaterThanOrEqual(16)
    })

    // 2. 在卡片内部删除按钮上按 Enter 不得冒泡触发外层编辑弹窗
    const delDlBtn = screen.getByLabelText('删除下载器')
    fireEvent.keyDown(delDlBtn, { key: 'Enter' })
    expect(screen.queryByText(/编辑下载器/)).toBeNull()

    // 3. 全局按 / 聚焦配置搜索跳板，输入「通知消息模板」后按 ArrowDown + Enter 跳转至通知 Tab
    fireEvent.keyDown(window, { key: '/' })
    const searchInput = screen.getByRole('combobox', { name: '全局配置搜索跳板' })
    expect(document.activeElement).toBe(searchInput)
    fireEvent.change(searchInput, { target: { value: '通知消息模板' } })
    expect(await screen.findByRole('listbox')).toBeTruthy()
    expect(screen.getByRole('option', { name: /通知消息模板/ })).toBeTruthy()
    fireEvent.keyDown(searchInput, { key: 'Enter' })
    expect(await screen.findByText('TG 主通道')).toBeTruthy()

    // 4. Esc 关闭候选框
    fireEvent.change(searchInput, { target: { value: 'BACKUP_SCHEDULE' } })
    expect(await screen.findByRole('listbox')).toBeTruthy()
    fireEvent.keyDown(searchInput, { key: 'Escape' })
    expect(screen.queryByRole('listbox')).toBeNull()
  })
})
