import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { FileItem } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'

const FILE_ITEMS: FileItem[] = [
  { storage: 'local', type: 'dir', name: 'Movies', path: '/Movies' },
  {
    storage: 'local',
    type: 'file',
    name: 'Demo.2024.1080p.mkv',
    path: '/Demo.2024.1080p.mkv',
    extension: 'mkv',
    size: 2048,
    modify_time: 1_700_000_000,
    pickcode: 'abc123pick',
  },
]

const apiGetMock = vi.fn()
const apiPostMock = vi.fn()
const copyTextMock = vi.fn(async (_text: string) => true)

vi.mock('@/lib/api/client', () => ({
  api: {
    get: (...args: unknown[]) => apiGetMock(...args),
    post: (...args: unknown[]) => apiPostMock(...args),
  },
  apiRequest: vi.fn(),
}))

vi.mock('@/lib/clipboard', () => ({
  copyTextToClipboard: (text: string) => copyTextMock(text),
}))

import FilesPage from './FilesPage'
import { FileInfoDrawer } from './FileInfoDrawer'
import { ReorganizeDialog } from './ReorganizeDialog'
import { ScrapeDialog } from './ScrapeDialog'
import { StoragePathPickerDialog } from './StoragePathPickerDialog'

function resetDefaultApiMocks() {
  apiGetMock.mockImplementation(async (path: string) => {
    if (path === 'system/setting/public/Storages') return { data: { value: [] } }
    if (path === 'system/setting/Directories') return { data: { value: [] } }
    if (path.startsWith('user/config/')) return {}
    if (path === 'storage/usage/u115') return { configured: false }
    if (path.startsWith('media/groups/')) return []
    if (path === 'transfer/name') return { success: true, data: { name: '' } }
    return null
  })
  apiPostMock.mockImplementation(async (path: string, payload?: { path?: string }) => {
    if (path === 'storage/list') return payload?.path === '/' ? FILE_ITEMS : []
    return { success: true }
  })
}

function renderPage(withRouter = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const ui = <FilesPage />
  return render(
    <QueryClientProvider client={client}>
      {withRouter ? <MemoryRouter>{ui}</MemoryRouter> : ui}
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  useUIStore.setState({ privacyMode: false })
  resetDefaultApiMocks()
})

afterEach(() => {
  cleanup()
  useUIStore.setState({ privacyMode: false })
})

describe('FilesPage 行交互与无障碍', () => {
  it('单击非图片文件打开文件信息侧栏而非整理弹窗', async () => {
    renderPage()
    const nameBtn = await screen.findByRole('button', { name: 'Demo.2024.1080p.mkv' })
    fireEvent.click(nameBtn)
    const drawer = await screen.findByRole('dialog', { name: '文件信息' })
    expect(within(drawer).getByText('/Demo.2024.1080p.mkv')).toBeInTheDocument()
    expect(within(drawer).getByRole('button', { name: '复制完整路径' })).toBeInTheDocument()
    expect(within(drawer).getByRole('button', { name: /整理/ })).toBeInTheDocument()
    expect(within(drawer).getByRole('button', { name: /刮削/ })).toBeInTheDocument()
    expect(screen.queryAllByRole('dialog')).toHaveLength(1)
  })

  it('行内仅露 2 个主操作 +「更多」菜单，菜单保留其余全部动作', async () => {
    renderPage()
    await screen.findByRole('button', { name: 'Demo.2024.1080p.mkv' })
    expect(screen.getByRole('button', { name: '手动整理 Demo.2024.1080p.mkv' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '原地刮削 Demo.2024.1080p.mkv' })).toBeInTheDocument()

    const moreTriggers = screen.getAllByRole('button', { name: '更多操作：Demo.2024.1080p.mkv' })
    // 桌面「更多」+ 移动端三点菜单
    expect(moreTriggers).toHaveLength(2)
    fireEvent.keyDown(moreTriggers[0], { key: 'Enter' })
    const menu = await screen.findByRole('menu')
    const labels = within(menu)
      .getAllByRole('menuitem')
      .map(el => el.textContent?.trim())
    expect(labels).toEqual(['文件信息', '下载文件', '识别媒体', '重命名', '删除'])
  })

  it('目录树箭头、搜索框与工具栏图标按钮具备可读名称，且零 div[role="button"] 嵌套交互', async () => {
    const { container } = renderPage()
    expect(screen.getByRole('heading', { level: 1, name: '文件管理' })).toBeInTheDocument()
    const arrow = await screen.findByRole('button', { name: '展开 Movies' })
    expect(arrow).toHaveAttribute('aria-expanded', 'false')
    expect(screen.getByRole('tree', { name: '目录结构' })).toBeInTheDocument()
    expect(container.querySelectorAll('div[role="button"]')).toHaveLength(0)

    // 键盘方向键导航目录树：ArrowDown 从根目录移到 Movies，ArrowRight 展开 Movies
    const rootTreeBtn = screen.getByRole('button', { name: /本地存储 \(\/\)/ })
    rootTreeBtn.focus()
    fireEvent.keyDown(screen.getByRole('tree', { name: '目录结构' }), { key: 'ArrowDown' })
    const moviesTreeBtn = screen.getByRole('button', { name: '目录 Movies' })
    expect(document.activeElement).toBe(moviesTreeBtn)
    fireEvent.keyDown(screen.getByRole('tree', { name: '目录结构' }), { key: 'ArrowRight' })
    await waitFor(() => {
      expect(screen.getByRole('button', { name: '收起 Movies' })).toHaveAttribute('aria-expanded', 'true')
    })

    expect(screen.getByRole('textbox', { name: /按名称过滤/ })).toBeInTheDocument()
    for (const name of ['根目录', '输入路径跳转', '新建文件夹', '默认路径与快捷目录', '刷新目录树', '区分大小写', '刷新目录']) {
      expect(screen.getByRole('button', { name })).toBeInTheDocument()
    }
  })

  it('隐私模式全覆盖 .mp-privacy 且抑制敏感原生 title', async () => {
    useUIStore.setState({ privacyMode: true })
    renderPage()
    const nameBtn = await screen.findByRole('button', { name: 'Demo.2024.1080p.mkv' })
    expect(nameBtn.getAttribute('title')).toBeNull()
    expect(nameBtn.querySelector('.mp-privacy')).toBeTruthy()
    expect(screen.getByRole('button', { name: '手动整理 Demo.2024.1080p.mkv' })).toHaveAttribute('title', '手动整理')
  })

  it('未授权 115 空态文案清晰并提供直达 /cloud 的授权入口', async () => {
    apiPostMock.mockImplementation(async (path: string, payload?: { storage?: string; path?: string }) => {
      if (path === 'storage/list') {
        return payload?.storage === 'u115' ? [] : FILE_ITEMS
      }
      return { success: true }
    })
    renderPage(true)
    await screen.findByRole('button', { name: 'Demo.2024.1080p.mkv' })
    fireEvent.keyDown(screen.getByRole('button', { name: '本地存储' }), { key: 'Enter' })
    const u115Item = await screen.findByRole('menuitem', { name: /115 网盘/ })
    fireEvent.click(u115Item)
    expect(await screen.findByText('尚未完成 115 网盘授权')).toBeInTheDocument()
    expect(screen.getByText('请前往「115 与云盘」完成 115 Open 授权后再浏览云盘目录')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /前往 115 授权/ })).toBeInTheDocument()
  })

  it('重命名按 Enter 复用同名校验不发请求，且识别媒体防慢请求竞态覆盖', async () => {
    let resolveFirst!: (val: unknown) => void
    let resolveSecond!: (val: unknown) => void
    let callCount = 0
    apiGetMock.mockImplementation((path: string) => {
      if (path === 'system/setting/public/Storages') return Promise.resolve({ data: { value: [] } })
      if (path === 'system/setting/Directories') return Promise.resolve({ data: { value: [] } })
      if (path.startsWith('user/config/')) return Promise.resolve({})
      if (path === 'media/recognize_file') {
        callCount += 1
        return new Promise(resolve => {
          if (callCount === 1) resolveFirst = resolve
          else resolveSecond = resolve
        })
      }
      return Promise.resolve(null)
    })

    renderPage()
    await screen.findByRole('button', { name: 'Demo.2024.1080p.mkv' })

    // 1. 打开重命名弹窗，未改动直接按 Enter 不应触发 storage/rename
    const moreBtn = screen.getAllByRole('button', { name: '更多操作：Demo.2024.1080p.mkv' })[0]
    fireEvent.keyDown(moreBtn, { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: '重命名' }))
    const renameInput = await screen.findByLabelText('新名称')
    fireEvent.keyDown(renameInput, { key: 'Enter' })
    expect(apiPostMock).not.toHaveBeenCalledWith('storage/rename', expect.anything())
    fireEvent.click(screen.getByRole('button', { name: '取消' }))

    // 2. 连续触发两次识别：先关闭再触发第二次，让第二次先返回、第一次慢返回不应覆盖
    fireEvent.keyDown(moreBtn, { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: '识别媒体' }))
    await screen.findByRole('dialog', { name: '媒体识别结果' })
    fireEvent.click(screen.getAllByRole('button', { name: '关闭' })[0])

    const moviesMore = screen.getAllByRole('button', { name: '更多操作：Movies' })[0]
    fireEvent.keyDown(moviesMore, { key: 'Enter' })
    fireEvent.click(await screen.findByRole('menuitem', { name: '识别媒体' }))
    await screen.findByRole('dialog', { name: '媒体识别结果' })

    resolveSecond({ media_info: { title: '最新识别结果', year: '2025' } })
    expect(await screen.findByText('最新识别结果')).toBeInTheDocument()

    resolveFirst({ media_info: { title: '过期慢请求结果', year: '2020' } })
    await waitFor(() => {
      expect(screen.queryByText('过期慢请求结果')).toBeNull()
      expect(screen.getByText('最新识别结果')).toBeInTheDocument()
    })
  })

  it('批量删除支持实时进度、可中止剩余任务并展示逐项汇总', async () => {
    let deleteCall = 0
    let resolveFirstDelete!: (val: unknown) => void
    apiPostMock.mockImplementation((path: string, payload?: { path?: string }) => {
      if (path === 'storage/list') return Promise.resolve(payload?.path === '/' ? FILE_ITEMS : [])
      if (path === 'storage/delete') {
        deleteCall += 1
        if (deleteCall === 1) {
          return new Promise(resolve => {
            resolveFirstDelete = resolve
          })
        }
        return Promise.resolve({ success: true })
      }
      return Promise.resolve({ success: true })
    })

    renderPage()
    await screen.findByRole('button', { name: 'Demo.2024.1080p.mkv' })
    fireEvent.click(screen.getByRole('button', { name: /多选/ }))
    fireEvent.click(screen.getByRole('button', { name: '全选' }))
    fireEvent.click(screen.getAllByRole('button', { name: /删除/ })[0])

    const confirmInput = await screen.findByLabelText(/输入 .* 以确认/)
    fireEvent.change(confirmInput, { target: { value: '删除' } })
    fireEvent.click(screen.getByRole('button', { name: '永久删除 2 项' }))

    expect(await screen.findByText('已完成 0 / 2')).toBeInTheDocument()
    const stopBtn = screen.getByRole('button', { name: /停止剩余任务/ })
    fireEvent.click(stopBtn)
    resolveFirstDelete({ success: true })

    expect(await screen.findByText('删除任务结果')).toBeInTheDocument()
    expect(screen.getByText('已手动停止')).toBeInTheDocument()
    expect(deleteCall).toBe(1)
  })
})

describe('FileInfoDrawer', () => {
  it('操作按钮复用传入的处理函数，复制路径复用 copyTextToClipboard 并受隐私模式保护', async () => {
    useUIStore.setState({ privacyMode: true })
    const handlers = {
      onTransfer: vi.fn(),
      onScrape: vi.fn(),
      onRecognize: vi.fn(),
      onRename: vi.fn(),
      onDownload: vi.fn(),
      onDelete: vi.fn(),
    }
    const item = FILE_ITEMS[1]
    render(
      <FileInfoDrawer
        item={item}
        storageName="本地存储"
        isLocalFile
        downloading={false}
        onOpenChange={() => {}}
        {...handlers}
      />,
    )
    const drawer = await screen.findByRole('dialog', { name: '文件信息' })
    expect(within(drawer).getByText(item.name)).toHaveClass('mp-privacy')
    expect(within(drawer).getByText(item.path)).toHaveClass('mp-privacy')
    expect(within(drawer).getByText('abc123pick')).toHaveClass('mp-privacy')

    fireEvent.click(within(drawer).getByRole('button', { name: '复制完整路径' }))
    await waitFor(() => {
      expect(copyTextMock).toHaveBeenCalledWith(item.path)
    })

    const click = (name: RegExp) => fireEvent.click(within(drawer).getByRole('button', { name }))
    click(/^整理$/)
    click(/^刮削$/)
    click(/识别媒体/)
    click(/重命名/)
    click(/下载文件/)
    click(/删除/)
    await waitFor(() => {
      for (const fn of Object.values(handlers)) expect(fn).toHaveBeenCalledWith(item)
    })
  })
})

describe('ReorganizeDialog 安全默认值与键盘可达联想', () => {
  it('默认采用自动按目录规则（不硬编码 115 与移动），目标目录联想支持方向键/Enter/Escape 键盘选择', async () => {
    apiGetMock.mockImplementation(async (path: string) => {
      if (path === 'system/setting/public/Storages') return { data: { value: [] } }
      if (path === 'system/setting/Directories') {
        return {
          data: {
            value: [
              { name: '电影库', library_path: '/media/Movies', library_storage: 'local', transfer_type: 'move' },
              { name: '剧集库', library_path: '/media/TV', library_storage: 'local', transfer_type: 'copy' },
            ],
          },
        }
      }
      if (path === 'transfer/name') return { success: true, data: { name: 'Demo (2024)/Demo.mkv' } }
      return {}
    })

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <ReorganizeDialog
          open
          onOpenChange={() => {}}
          items={[
            { storage: 'local', path: '/downloads/Demo.2024.mkv', name: 'Demo.2024.mkv', type: 'file' },
            { storage: 'local', path: '/downloads/Demo2.2024.mkv', name: 'Demo2.2024.mkv', type: 'file' },
          ]}
        />
      </QueryClientProvider>,
    )

    // 默认非移动模式，不应展示移动模式警告
    expect(screen.queryByText(/移动模式将在整理成功后删除源文件/)).toBeNull()

    // 右侧多文件切换已收编为 SegmentedControl (role=tablist)
    expect(screen.getByRole('tablist', { name: '右侧预览视图切换' })).toBeInTheDocument()

    // 直接执行整理，验证默认不强传 target_storage / dest_root / transfer_type
    fireEvent.click(screen.getByRole('button', { name: '执行整理' }))
    await waitFor(() => {
      expect(apiPostMock).toHaveBeenCalledWith(
        'transfer/manual',
        expect.objectContaining({
          target_storage: undefined,
          dest_root: undefined,
          transfer_type: undefined,
        }),
      )
    })

    // 聚焦目标目录并按 ArrowDown + Enter 选中第一项（带 transfer_type='move'），温和提示出现
    const pathInput = screen.getByRole('combobox', { name: '目标目录' })
    fireEvent.focus(pathInput)
    const listbox = await screen.findByRole('listbox', { name: '配置目录联想' })
    expect(listbox).toBeInTheDocument()
    fireEvent.keyDown(pathInput, { key: 'ArrowDown' })
    fireEvent.keyDown(pathInput, { key: 'Enter' })

    expect(pathInput).toHaveValue('/media/Movies')
    expect(await screen.findByText('移动模式将在整理成功后删除源文件，保种目录请谨慎选择')).toBeInTheDocument()
  })
})

describe('ScrapeDialog 批量进度、中止与汇总', () => {
  it('批量原地刮削展示实时进度条、支持停止剩余任务并呈现逐项结果', async () => {
    let scrapeCount = 0
    let resolveFirst!: (val: unknown) => void
    apiPostMock.mockImplementation((path: string) => {
      if (path.startsWith('media/scrape/')) {
        scrapeCount += 1
        if (scrapeCount === 1) {
          return new Promise(resolve => {
            resolveFirst = resolve
          })
        }
        return Promise.resolve({ success: false, message: '未匹配到刮削信息' })
      }
      return Promise.resolve({ success: true })
    })

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <ScrapeDialog
          open
          onOpenChange={() => {}}
          items={[
            { storage: 'local', type: 'file', name: 'Ep01.mkv', path: '/Ep01.mkv' },
            { storage: 'local', type: 'file', name: 'Ep02.mkv', path: '/Ep02.mkv' },
          ]}
        />
      </QueryClientProvider>,
    )

    fireEvent.click(screen.getByRole('button', { name: /开始原地刮削/ }))
    expect(await screen.findByText('已完成 0 / 2')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /停止剩余任务/ }))
    resolveFirst({ success: true, data: { nfo_files: ['/Ep01.nfo'] } })

    expect(await screen.findByText('成功（写入 1 份 NFO）')).toBeInTheDocument()
    expect(screen.getByText('已手动停止')).toBeInTheDocument()
    expect(scrapeCount).toBe(1)
  })
})

describe('StoragePathPickerDialog 无障碍与隐私保护', () => {
  it('零 div[role="button"] 嵌套，隐私态隐藏目录 title 并添加 .mp-privacy', async () => {
    useUIStore.setState({ privacyMode: true })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <StoragePathPickerDialog
          open
          onOpenChange={() => {}}
          storage="local"
          initialPath="/"
          storageOptions={[{ value: 'local', label: '本地存储' }]}
          onSelect={() => {}}
        />
      </QueryClientProvider>,
    )

    const dirBtn = await screen.findByRole('button', { name: '选择目录 Movies' })
    expect(dirBtn.querySelector('.mp-privacy')).toBeTruthy()
    expect(document.querySelectorAll('div[role="button"]')).toHaveLength(0)
    expect(screen.getByRole('button', { name: '进入 Movies' })).toHaveAttribute('title', '进入下级目录')
  })
})
