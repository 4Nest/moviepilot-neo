import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { FileItem } from '@/lib/api/types'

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
  },
]

vi.mock('@/lib/api/client', () => ({
  api: {
    get: vi.fn(async (path: string) => {
      if (path === 'system/setting/public/Storages') return { data: { value: [] } }
      if (path.startsWith('user/config/')) return {}
      return null
    }),
    post: vi.fn(async (path: string, payload?: { path?: string }) => {
      if (path === 'storage/list') return payload?.path === '/' ? FILE_ITEMS : []
      return { success: true }
    }),
  },
  apiRequest: vi.fn(),
}))

import FilesPage from './FilesPage'
import { FileInfoDrawer } from './FileInfoDrawer'

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <FilesPage />
    </QueryClientProvider>,
  )
}

afterEach(() => cleanup())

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

  it('目录树箭头、搜索框与工具栏图标按钮具备可读名称', async () => {
    renderPage()
    expect(screen.getByRole('heading', { level: 1, name: '文件管理' })).toBeInTheDocument()
    const arrow = await screen.findByRole('button', { name: '展开 Movies' })
    expect(arrow).toHaveAttribute('aria-expanded', 'false')
    expect(screen.getByRole('textbox', { name: /按名称过滤/ })).toBeInTheDocument()
    for (const name of ['根目录', '输入路径跳转', '新建文件夹', '默认路径与快捷目录', '刷新目录树', '区分大小写', '刷新目录']) {
      expect(screen.getByRole('button', { name })).toBeInTheDocument()
    }
  })
})

describe('FileInfoDrawer', () => {
  it('操作按钮复用传入的处理函数', async () => {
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
