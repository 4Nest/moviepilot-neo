import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { TooltipProvider } from '@/design-system'
import { api } from '@/lib/api/client'
import {
  getNotificationTemplateVariableLabel,
  getNotificationTemplateVariables,
  PLAIN_TEMPLATE_SYNTAX_ITEMS,
  TELEGRAM_RICH_HTML_TAGS,
} from './notificationTemplatePresets'
import {
  applyPreviewSelectionFormat,
  applyTextareaFormatAction,
  insertTextareaSnippet,
  sanitizeTelegramRichHtmlForPreview,
  transformTemplateSelection,
} from './notificationTemplateEditorActions'
import { NotificationTemplateDialog, getDefaultNotificationTemplates } from './NotificationTemplateDialog'
import { NotificationChannelModal } from './SettingModals'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const VALID_VALIDATE_RESPONSE = {
  success: true,
  data: {
    valid: true,
    plain_errors: [],
    rich_errors: [],
    warnings: [],
    previews: {
      movie: {
        sample_label: '示例电影 (2024)',
        image: 'https://image.tmdb.org/t/p/original/cached_movie.jpg',
        plain_title: '示例电影 (2024) 开始下载',
        plain_text: '站点：示例站点\n大小：42.5G',
        rich_html:
          '<p><b>📥 示例电影 (2024)</b> · 开始下载</p><table bordered striped compact><tr><td>站点</td><td><b>示例站点</b></td></tr></table><tg-spoiler>隐藏剧透</tg-spoiler><script>alert(1)</script>',
      },
      tv: {
        sample_label: '示例剧集 (2024)',
        image: 'https://image.tmdb.org/t/p/original/cached_tv.jpg',
        plain_title: '示例剧集 (2024) S01E01-E12 开始下载',
        plain_text: '站点：示例站点\n大小：36.8G',
        rich_html: '<p><b>📥 示例剧集 (2024) S01E01-E12</b> · 开始下载</p>',
      },
    },
  },
}

function renderWithTooltip(ui: React.ReactElement) {
  return render(<TooltipProvider delayDuration={0}>{ui}</TooltipProvider>)
}

describe('notificationTemplatePresets', () => {
  it('暴露 4 种场景变量清单、内容变体 variant 与中文释义', () => {
    expect(getNotificationTemplateVariables('downloadAdded')).toContain('variant')
    expect(getNotificationTemplateVariables('downloadAdded')).toContain('page_url')
    expect(getNotificationTemplateVariables('organizeSuccess')).toContain('variant')
    expect(getNotificationTemplateVariables('subscribeAdded')).not.toContain('variant')
    expect(getNotificationTemplateVariables('subscribeComplete')).toContain('msgstr')
    expect(getNotificationTemplateVariableLabel('variant')).toBe('内容变体')
    expect(PLAIN_TEMPLATE_SYNTAX_ITEMS).toContain("'title': ''")
    expect(TELEGRAM_RICH_HTML_TAGS).toContain('<b>粗体</b>')
  })
})

describe('notificationTemplateEditorActions', () => {
  it('支持选区包裹、双向 Toggle 剥离与空选区占位选中', () => {
    const wrapped = transformTemplateSelection('<p>站点名称</p>', 3, 7, 'bold')
    expect(wrapped).toEqual({
      nextText: '<p><b>站点名称</b></p>',
      selectionStart: 6,
      selectionEnd: 10,
    })

    // 紧邻内侧再次点击 -> 撤销包裹
    const unwrappedInner = transformTemplateSelection(
      wrapped.nextText,
      wrapped.selectionStart,
      wrapped.selectionEnd,
      'bold',
    )
    expect(unwrappedInner).toEqual({
      nextText: '<p>站点名称</p>',
      selectionStart: 3,
      selectionEnd: 7,
    })

    // 选区含成对标签 -> 撤销包裹
    const unwrappedOuter = transformTemplateSelection('质量：<code>4K HDR</code>', 3, 22, 'code')
    expect(unwrappedOuter).toEqual({
      nextText: '质量：4K HDR',
      selectionStart: 3,
      selectionEnd: 9,
    })

    // 空选区点击剧透遮罩
    const emptySpoiler = transformTemplateSelection('<p></p>', 3, 3, 'spoiler')
    expect(emptySpoiler).toEqual({
      nextText: '<p><tg-spoiler>剧透内容</tg-spoiler></p>',
      selectionStart: 15,
      selectionEnd: 19,
    })
  })

  it('处理超链接 URL 识别、常规链接包裹、剥离与块级/普通模板结构', () => {
    const wrappedText = transformTemplateSelection('{{ torrent_title | e }}', 0, 23, 'link')
    expect(wrappedText.nextText).toBe('<a href="{{ page_url | e }}">{{ torrent_title | e }}</a>')

    const wrappedUrl = transformTemplateSelection('https://example.com/sample/movie', 0, 32, 'link')
    expect(wrappedUrl.nextText).toBe('<a href="https://example.com/sample/movie">查看详情</a>')
    expect(wrappedUrl.nextText.slice(wrappedUrl.selectionStart, wrappedUrl.selectionEnd)).toBe('查看详情')

    const unwrapped = transformTemplateSelection(wrappedUrl.nextText, 0, wrappedUrl.nextText.length, 'link')
    expect(unwrapped.nextText).toBe('查看详情')

    const row = transformTemplateSelection('</table>', 0, 0, 'tableRow')
    expect(row.nextText).toBe('  <tr><td>字段</td><td colspan="3">{{ torrent_title | e }}</td></tr>\n</table>')

    const table = transformTemplateSelection('', 0, 0, 'table')
    expect(table.nextText).toContain('<table bordered striped compact>')
    expect(table.nextText.slice(table.selectionStart, table.selectionEnd)).toBe('字段名')

    const details = transformTemplateSelection('详细报错', 0, 4, 'details')
    expect(details.nextText).toBe('<details><summary>展开详情</summary><p>详细报错</p></details>')

    const plainIf = transformTemplateSelection('站点：{{ site_name }}', 0, 18, 'plainIf')
    expect(plainIf.nextText).toBe('{% if site_name %}站点：{{ site_name }}{% endif %}')

    const plainTitle = transformTemplateSelection('{{ title_year }}', 0, 16, 'plainTitle')
    expect(plainTitle.nextText).toBe("'title': '{{ title_year }}'")
  })

  it('在原生 textarea 上执行格式化与变量插入并保持精确选区', () => {
    const textarea = document.createElement('textarea')
    textarea.value = '<p>开始下载</p>'
    document.body.appendChild(textarea)
    textarea.setSelectionRange(3, 7)

    let latest = textarea.value
    const onChange = vi.fn((next: string) => {
      latest = next
      textarea.value = next
    })

    const res = applyTextareaFormatAction(textarea, latest, 'bold', onChange)
    expect(latest).toBe('<p><b>开始下载</b></p>')
    expect(res.selectionStart).toBe(6)
    expect(res.selectionEnd).toBe(10)

    textarea.setSelectionRange(10, 10)
    insertTextareaSnippet(textarea, latest, ' {{ site_name | e }}', onChange)
    expect(latest).toBe('<p><b>开始下载 {{ site_name | e }}</b></p>')

    document.body.removeChild(textarea)
  })

  it('预览选区反套支持字面文本、脱敏样例变量与歧义拦截', () => {
    const source = [
      '<p><b>📥 {{ title_year | e }}</b> · 开始下载</p>',
      '<table bordered striped compact>',
      '  <tr><td>站点</td><td>{{ site_name | e }}</td></tr>',
      '</table>',
    ].join('\n')

    const literalRes = applyPreviewSelectionFormat(source, '开始下载', 'italic')
    expect(literalRes.applied).toBe(true)
    expect(literalRes.nextText).toContain('· <i>开始下载</i></p>')

    const varRes = applyPreviewSelectionFormat(source, '示例站点', 'bold')
    expect(varRes.applied).toBe(true)
    expect(varRes.nextText).toContain('<td><b>{{ site_name | e }}</b></td>')

    const dupSource = '<p>站点</p><p>站点</p>'
    expect(applyPreviewSelectionFormat(dupSource, '站点', 'bold')).toEqual({
      applied: false,
      nextText: dupSource,
      reason: 'ambiguous',
    })

    expect(applyPreviewSelectionFormat(source, '开始下载', 'table')).toEqual({
      applied: false,
      nextText: source,
      reason: 'unsupported',
    })
  })

  it('白名单净化 Telegram Rich HTML：保留安全表格/链接/剧透并彻底剥离 XSS', () => {
    const dirtyHtml = [
      '<p onclick="alert(1)"><b>📥 示例电影 (2024)</b></p>',
      '<table bordered striped compact data-evil="1">',
      '  <tr><td>站点</td><td colspan="3"><code>示例站点</code></td></tr>',
      '</table>',
      '<a href="https://example.com/sample/movie" onmouseover="evil()">安全链接</a>',
      '<a href="java\tscript:alert(1)">恶意链接</a>',
      '<details open><summary>详情</summary><tg-spoiler>剧透</tg-spoiler></details>',
      '<script>window.__xss = true</script>',
      '<img src="x" onerror="alert(2)">',
      '<div class="custom">普通包裹文本</div>',
    ].join('')

    const safeHtml = sanitizeTelegramRichHtmlForPreview(dirtyHtml)

    expect(safeHtml).toContain('<p><b>📥 示例电影 (2024)</b></p>')
    expect(safeHtml).toContain('<table bordered="" striped="" compact="">')
    expect(safeHtml).toContain('<td colspan="3"><code>示例站点</code></td>')
    expect(safeHtml).toContain(
      '<a href="https://example.com/sample/movie" target="_blank" rel="noopener noreferrer">安全链接</a>',
    )
    expect(safeHtml).toContain('<a>恶意链接</a>')
    expect(safeHtml).toContain('<details open=""><summary>详情</summary><tg-spoiler>剧透</tg-spoiler></details>')
    expect(safeHtml).toContain('普通包裹文本')
    expect(safeHtml).not.toContain('<script')
    expect(safeHtml).not.toContain('onclick')
    expect(safeHtml).not.toContain('onmouseover')
    expect(safeHtml).not.toContain('onerror')
    expect(safeHtml).not.toContain('javascript:')
    expect(safeHtml).not.toContain('data-evil')
  })
})

describe('NotificationTemplateDialog 双栏富文本模板编辑器', () => {
  it('拉取后端双模板、实时校验、支持转译、预览代理与电影/剧集测试推送、以及跟随普通模板保存', async () => {
    vi.spyOn(api, 'get').mockImplementation((async (url: string) => {
      if (url === 'system/notification/template/downloadAdded') {
        return {
          success: true,
          data: {
            template_type: 'downloadAdded',
            plain_template: "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}",
            rich_html: '<p><b>默认转译 {{ title_year | e }}</b></p>\r\n<p>OK</p>',
            rich_is_generated: true,
          },
        }
      }
      return { success: false }
    }) as any)

    const postSpy = vi.spyOn(api, 'post').mockImplementation((async (url: string) => {
      if (url === 'system/notification/template/validate') {
        return VALID_VALIDATE_RESPONSE
      }
      if (url === 'system/notification/template/transpile') {
        return {
          success: true,
          data: { rich_html: '<p><b>重新转译 {{ title_year | e }}</b></p>' },
        }
      }
      if (url === 'system/notification/template/test') {
        return { success: true, message: '已发送测试' }
      }
      if (url === 'system/notification/template/downloadAdded') {
        return { success: true, message: '模板保存成功' }
      }
      return { success: true }
    }) as any)

    const onOpenChange = vi.fn()
    const onSaved = vi.fn()

    renderWithTooltip(
      <NotificationTemplateDialog
        open
        templateType="downloadAdded"
        fallbackTemplates={getDefaultNotificationTemplates()}
        onOpenChange={onOpenChange}
        onSaved={onSaved}
      />,
    )

    // 1. 打开后展示标题「通知消息模板配置」、副标题与实时语法检测通过
    expect(await screen.findByText('通知消息模板配置')).toBeTruthy()
    expect(await screen.findByText('语法检测通过')).toBeTruthy()

    // 2. 分屏模式默认可见源码区与 Telegram 预览区，海报图走 /api/v1/system/img/0 代理
    const plainPreview = await screen.findByTestId('template-preview-plain')
    expect(plainPreview.textContent).toContain('示例电影 (2024) 开始下载')
    const coverImg = screen.getByAltText('示例电影 (2024)') as HTMLImageElement
    expect(coverImg.getAttribute('src')).toBe(
      `/api/v1/system/img/0?imgurl=${encodeURIComponent('https://image.tmdb.org/t/p/original/cached_movie.jpg')}`,
    )

    // 3. 切换剧集预览样例 & 随机换图
    fireEvent.click(screen.getByRole('button', { name: '剧集' }))
    expect(screen.getByTestId('template-preview-plain').textContent).toContain('示例剧集 (2024) S01E01-E12 开始下载')

    postSpy.mockClear()
    fireEvent.click(screen.getByRole('button', { name: /随机换/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/notification/template/validate',
        expect.objectContaining({
          template_type: 'downloadAdded',
          randomize_image: true,
        }),
      )
    })

    // 4. 点击「测试电影推送」应以 mode=plain 发送
    fireEvent.click(screen.getByRole('button', { name: '测试电影推送' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/notification/template/test', {
        template_type: 'downloadAdded',
        plain_template: "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}",
        rich_html: '<p><b>默认转译 {{ title_year | e }}</b></p>\r\n<p>OK</p>',
        media_kind: 'movie',
        mode: 'plain',
      })
    })

    // 5. 切到 Rich Message Tab，预览区安全渲染 Rich HTML 且剥离 <script>，支持点击 tg-spoiler 显隐
    fireEvent.click(screen.getByRole('button', { name: '电影' }))
    fireEvent.click(screen.getByRole('tab', { name: /Rich Message/ }))
    const richPreview = await screen.findByTestId('template-preview-rich')
    expect(richPreview.querySelector('table[bordered][striped][compact]')).not.toBeNull()
    expect(richPreview.querySelector('script')).toBeNull()
    const spoiler = richPreview.querySelector('tg-spoiler')!
    expect(spoiler.classList.contains('is-revealed')).toBe(false)
    fireEvent.click(spoiler)
    expect(spoiler.classList.contains('is-revealed')).toBe(true)

    // 6. 自动转译态下保存时 rich_html 传空字符串（按跟随普通模板保存）
    postSpy.mockClear()
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/notification/template/downloadAdded', {
        plain_template: "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}",
        rich_html: '',
      })
      expect(onSaved).toHaveBeenCalled()
      expect(onOpenChange).toHaveBeenCalledWith(false)
    })
  })

  it('支持实时语法错误阻断、Tab 错误角标、保留上次预览、跨 Tab 点击诊断跳行及格式化工具栏', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      success: true,
      data: {
        template_type: 'downloadAdded',
        plain_template: "{'title': '{{ title_year }}'}",
        rich_html: '<p><b>第1行</b></p>\n<p>第2行</p>\n<p>第3行</p>',
        rich_is_generated: false,
      },
    } as any)

    vi.spyOn(api, 'post').mockImplementation((async (url: string, body?: any) => {
      if (url === 'system/notification/template/validate') {
        if (String(body?.rich_html || '').includes('<div>')) {
          return {
            success: true,
            data: {
              valid: false,
              plain_errors: [],
              rich_errors: [{ line: 3, column: 2, message: '不支持的 HTML 标签 <div>', severity: 'error' }],
              warnings: [],
            },
          }
        }
        return VALID_VALIDATE_RESPONSE
      }
      return { success: true }
    }) as any)

    renderWithTooltip(
      <NotificationTemplateDialog
        open
        templateType="downloadAdded"
        onOpenChange={() => undefined}
      />,
    )

    expect(await screen.findByText('语法检测通过')).toBeTruthy()

    // 切到 Rich Tab 并点击工具栏「粗体」和修改为非法 HTML
    fireEvent.click(screen.getByRole('tab', { name: /Rich Message/ }))
    const editor = screen.getByTestId('template-source-textarea') as HTMLTextAreaElement
    fireEvent.change(editor, { target: { value: '<p>L1</p>\n<p>L2</p>\n<div>非法容器</div>' } })

    // 350ms 防抖后出现错误条、温和过时预览提示，并禁用保存与测试按钮
    const errBtn = await screen.findByRole('button', { name: /Rich Message 第 3 行：不支持的 HTML 标签 <div>/ })
    expect(errBtn).toBeTruthy()
    expect(screen.getByText(/当前语法有误/)).toBeTruthy()
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '测试电影推送' })).toBeDisabled()
    expect(screen.getByRole('tab', { name: /Rich Message/ }).textContent).toContain('1')

    // 切回普通模板 Tab：点击诊断条应自动切回 Rich Tab 并把选区定位到第 3 行
    fireEvent.click(screen.getByRole('tab', { name: /普通模板/ }))
    expect(screen.getByRole('button', { name: '测试电影推送' })).not.toBeDisabled()
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled()

    fireEvent.click(screen.getByRole('button', { name: /Rich Message 第 3 行：不支持的 HTML 标签 <div>/ }))
    await waitFor(() => {
      expect(screen.getByRole('tab', { name: /Rich Message/ }).getAttribute('aria-selected')).toBe('true')
    })

    // 展开「语法与变量说明」并验证仅展示 Rich 标签与 | e 变量
    fireEvent.click(screen.getByRole('button', { name: /语法与变量说明/ }))
    expect(screen.getByRole('button', { name: '<b>粗体</b>' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '{{ page_url | e }}' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: "'title': ''" })).toBeNull()
  })

  it('单调递增 requestId 丢弃迟到的旧校验响应，避免覆盖最新通过状态', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      success: true,
      data: {
        template_type: 'organizeSuccess',
        plain_template: "{'title': 'init'}",
        rich_html: '<p>init</p>',
        rich_is_generated: true,
      },
    } as any)

    let resolveFirst!: (val: unknown) => void
    const firstPromise = new Promise(resolve => {
      resolveFirst = resolve
    })
    let callCount = 0
    vi.spyOn(api, 'post').mockImplementation((async (url: string) => {
      if (url === 'system/notification/template/validate') {
        callCount += 1
        if (callCount === 1) return firstPromise
        return VALID_VALIDATE_RESPONSE
      }
      return { success: true }
    }) as any)

    renderWithTooltip(
      <NotificationTemplateDialog open templateType="organizeSuccess" onOpenChange={() => undefined} />,
    )

    expect(await screen.findByText('语法检测中…')).toBeTruthy()
    const editor = screen.getByTestId('template-source-textarea') as HTMLTextAreaElement
    fireEvent.change(editor, { target: { value: "{'title': '{{ title_year }}'}" } })

    expect(await screen.findByText('语法检测通过')).toBeTruthy()

    // 迟到的旧请求返回错误，应被忽略
    resolveFirst({
      success: true,
      data: {
        valid: false,
        plain_errors: [{ line: 1, column: 1, message: '过期错误', severity: 'error' }],
        rich_errors: [],
        warnings: [],
      },
    })

    await waitFor(() => {
      expect(screen.getByText('语法检测通过')).toBeTruthy()
      expect(screen.queryByText(/过期错误/)).toBeNull()
    })
  })

  it('修改普通模板后切到 Rich 自动转译、支持快捷键 Ctrl+B 与 Tab 缩进、并支持点击芯片一键复制', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })

    vi.spyOn(api, 'get').mockResolvedValue({
      success: true,
      data: {
        template_type: 'downloadAdded',
        plain_template: "{'title': '{{ title_year }}'}",
        rich_html: '<p>默认</p>',
        rich_is_generated: true,
      },
    } as any)

    const postSpy = vi.spyOn(api, 'post').mockImplementation((async (url: string) => {
      if (url === 'system/notification/template/validate') return VALID_VALIDATE_RESPONSE
      if (url === 'system/notification/template/transpile') {
        return { success: true, data: { rich_html: '<p>站点名称</p>' } }
      }
      return { success: true }
    }) as any)

    renderWithTooltip(
      <NotificationTemplateDialog open templateType="downloadAdded" onOpenChange={() => undefined} />,
    )

    expect(await screen.findByText('语法检测通过')).toBeTruthy()

    // 1. 修改普通模板后切到 Rich Tab -> 自动触发 transpile
    const plainTextarea = screen.getByTestId('template-source-textarea') as HTMLTextAreaElement
    fireEvent.change(plainTextarea, { target: { value: "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}" } })

    fireEvent.click(screen.getByRole('tab', { name: /Rich Message/ }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        'system/notification/template/transpile',
        expect.objectContaining({ template_type: 'downloadAdded' }),
      )
    })

    const richTextarea = screen.getByTestId('template-source-textarea') as HTMLTextAreaElement
    await waitFor(() => expect(richTextarea.value).toBe('<p>站点名称</p>'))

    // 2. 在 Rich 编辑器选中「站点名称」按 Ctrl+B -> 包裹为 <b>站点名称</b>
    richTextarea.setSelectionRange(3, 7)
    fireEvent.keyDown(richTextarea, { key: 'b', ctrlKey: true })
    await waitFor(() => expect(richTextarea.value).toBe('<p><b>站点名称</b></p>'))

    // 3. 在行首按 Tab -> 插入 2 空格
    richTextarea.setSelectionRange(0, 0)
    fireEvent.keyDown(richTextarea, { key: 'Tab' })
    await waitFor(() => expect(richTextarea.value).toBe('  <p><b>站点名称</b></p>'))

    // 4. 展开语法说明并点击复制芯片
    fireEvent.click(screen.getByRole('button', { name: /语法与变量说明/ }))
    fireEvent.click(screen.getByRole('button', { name: '<b>粗体</b>' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('<b>粗体</b>'))

    // 5. 手动改动过 Rich 后保存应提交自定义 rich_html
    postSpy.mockClear()
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith('system/notification/template/downloadAdded', {
        plain_template: "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}",
        rich_html: '  <p><b>站点名称</b></p>',
      })
    })
  })

  it('告警不阻塞保存、校验失败时仍可编辑保存、GET 失败时回退 fallbackTemplates', async () => {
    const consoleErrSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    vi.spyOn(api, 'get').mockRejectedValueOnce(new Error('404'))
    vi.spyOn(api, 'post')
      .mockResolvedValueOnce({
        success: true,
        data: {
          valid: true,
          plain_errors: [],
          rich_errors: [],
          warnings: [
            { target: 'plain', line: 1, column: 1, message: '建议检查转义符号', severity: 'warning' },
          ],
        },
      } as any)
      .mockRejectedValueOnce(new Error('Network Error'))

    renderWithTooltip(
      <NotificationTemplateDialog
        open
        templateType="subscribeAdded"
        fallbackTemplates={getDefaultNotificationTemplates()}
        onOpenChange={() => undefined}
      />,
    )

    // GET 失败后自动用 fallbackTemplates 构造字典，且展示 warning 但不禁用保存
    expect(await screen.findByText('语法检测通过')).toBeTruthy()
    expect(screen.getByText(/普通模板 第 1 行：建议检查转义符号/)).toBeTruthy()
    expect(screen.getByRole('button', { name: '保存' })).not.toBeDisabled()

    const textarea = screen.getByTestId('template-source-textarea') as HTMLTextAreaElement
    expect(textarea.value).toContain("'title':")
    expect(textarea.value).toContain('已添加订阅')

    // 校验接口异常时不误锁保存与测试按钮
    fireEvent.change(textarea, { target: { value: "{'title': 'changed'}" } })
    expect(await screen.findByText('语法检测服务暂不可用，仍可继续编辑')).toBeTruthy()
    expect(screen.getByRole('button', { name: '保存' })).not.toBeDisabled()
    expect(screen.getByRole('button', { name: '测试电影推送' })).not.toBeDisabled()
    consoleErrSpy.mockRestore()
  })

  it('预览区选中文本后点击上方行内样式按钮可反向套用到 Rich 源码', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      success: true,
      data: {
        template_type: 'downloadAdded',
        plain_template: "{'title': '{{ title_year }}'}",
        rich_html: '<p><b>📥 {{ title_year | e }}</b> · 开始下载</p>',
        rich_is_generated: false,
      },
    } as any)
    vi.spyOn(api, 'post').mockResolvedValue(VALID_VALIDATE_RESPONSE as any)

    renderWithTooltip(
      <NotificationTemplateDialog open templateType="downloadAdded" onOpenChange={() => undefined} />,
    )

    expect(await screen.findByText('语法检测通过')).toBeTruthy()
    fireEvent.click(screen.getByRole('tab', { name: /Rich Message/ }))
    const richPreview = await screen.findByTestId('template-preview-rich')

    // 模拟在预览区划选「开始下载」文本
    const pNode = richPreview.querySelector('p')!
    vi.spyOn(window, 'getSelection').mockReturnValue({
      isCollapsed: false,
      anchorNode: pNode,
      focusNode: pNode,
      toString: () => '开始下载',
      removeAllRanges: vi.fn(),
    } as unknown as Selection)

    fireEvent.mouseUp(richPreview)
    expect(await screen.findByText('已选中预览文本，点击上方样式按钮可直接套用到源码')).toBeTruthy()

    // 点击上方「斜体」按钮，反向修改源码中的「开始下载」
    fireEvent.click(screen.getByRole('button', { name: '斜体' }))
    const richTextarea = screen.getByTestId('template-source-textarea') as HTMLTextAreaElement
    await waitFor(() => {
      expect(richTextarea.value).toBe('<p><b>📥 {{ title_year | e }}</b> · <i>开始下载</i></p>')
    })
  })
})

describe('NotificationChannelModal Telegram API 地址配置与旧键清理', () => {
  it('兼容读取旧 API_URL/api_url，保存时写入去空白的 TELEGRAM_API_URL 并删除 api_url / api_base_url / API_URL', () => {
    const onSave = vi.fn()
    const onTest = vi.fn().mockResolvedValue(undefined)

    render(
      <NotificationChannelModal
        open
        isNew={false}
        initial={{
          name: 'TG 主通道',
          type: 'telegram',
          enabled: true,
          config: {
            TELEGRAM_TOKEN: '123456:ABC',
            TELEGRAM_CHAT_ID: '10086',
            TELEGRAM_RICH_MESSAGE: true,
            api_url: 'https://tg-proxy.example.com',
            api_base_url: 'https://legacy-base.example.com',
            API_URL: 'https://legacy-upper.example.com',
          },
        }}
        onOpenChange={() => undefined}
        onSave={onSave}
        onTest={onTest}
      />,
    )

    // 优先级：TELEGRAM_API_URL ?? API_URL ?? api_url
    const apiUrlInput = screen.getByPlaceholderText('https://api.telegram.org（留空使用官方地址）') as HTMLInputElement
    expect(apiUrlInput.value).toBe('https://legacy-upper.example.com')

    // 编辑填入带首尾空格的新反代地址并保存
    fireEvent.change(apiUrlInput, { target: { value: '  https://my-tg.example.com  ' } })
    fireEvent.click(screen.getByRole('button', { name: /保存渠道/ }))

    expect(onSave).toHaveBeenCalledTimes(1)
    const saved = onSave.mock.calls[0][0]
    expect(saved.config.TELEGRAM_API_URL).toBe('https://my-tg.example.com')
    expect('api_url' in saved.config).toBe(false)
    expect('api_base_url' in saved.config).toBe(false)
    expect('API_URL' in saved.config).toBe(false)

    // 清空后再保存：TELEGRAM_API_URL 应为空字符串且不被幽灵旧键回填
    fireEvent.change(apiUrlInput, { target: { value: '   ' } })
    fireEvent.click(screen.getByRole('button', { name: /保存渠道/ }))

    expect(onSave).toHaveBeenCalledTimes(2)
    const cleared = onSave.mock.calls[1][0]
    expect(cleared.config.TELEGRAM_API_URL).toBe('')
    expect('api_url' in cleared.config).toBe(false)
    expect('api_base_url' in cleared.config).toBe(false)
    expect('API_URL' in cleared.config).toBe(false)
  })
})
