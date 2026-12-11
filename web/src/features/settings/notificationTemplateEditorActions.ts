export type TemplateEditorMode = 'plain' | 'rich'

export type RichFormatActionId =
  | 'bold'
  | 'italic'
  | 'underline'
  | 'strike'
  | 'code'
  | 'spoiler'
  | 'link'
  | 'paragraph'
  | 'break'
  | 'divider'
  | 'table'
  | 'tableRow'
  | 'details'
  | 'footer'

export type PlainFormatActionId = 'plainTitle' | 'plainText' | 'plainIf' | 'plainNewline'

export type TemplateFormatActionId = RichFormatActionId | PlainFormatActionId

export interface TemplateToolbarAction {
  id: TemplateFormatActionId
  label: string
  shortcut?: string
  group: 'inline' | 'block' | 'plain'
  supportsPreviewSelection?: boolean
}

export interface SelectionTransformResult {
  nextText: string
  selectionStart: number
  selectionEnd: number
}

export interface PreviewSelectionApplyResult {
  applied: boolean
  nextText: string
  reason?: 'unsupported' | 'empty' | 'not_found' | 'ambiguous'
}

export const RICH_TOOLBAR_ACTIONS: TemplateToolbarAction[] = [
  {
    id: 'bold',
    label: '粗体',
    shortcut: 'Ctrl+B',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  {
    id: 'italic',
    label: '斜体',
    shortcut: 'Ctrl+I',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  {
    id: 'underline',
    label: '下划线',
    shortcut: 'Ctrl+U',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  {
    id: 'strike',
    label: '删除线',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  {
    id: 'code',
    label: '行内代码',
    shortcut: 'Ctrl+E',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  {
    id: 'spoiler',
    label: '剧透遮罩',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  {
    id: 'link',
    label: '超链接',
    shortcut: 'Ctrl+K',
    group: 'inline',
    supportsPreviewSelection: true,
  },
  { id: 'paragraph', label: '段落', group: 'block' },
  { id: 'break', label: '换行', group: 'block' },
  { id: 'divider', label: '分割线', group: 'block' },
  { id: 'table', label: '插入表格', group: 'block' },
  { id: 'tableRow', label: '插入表格行', group: 'block' },
  { id: 'details', label: '折叠块', group: 'block' },
  { id: 'footer', label: '页脚', group: 'block' },
]

export const PLAIN_TOOLBAR_ACTIONS: TemplateToolbarAction[] = [
  { id: 'plainTitle', label: '标题字段', group: 'plain' },
  { id: 'plainText', label: '正文字段', group: 'plain' },
  { id: 'plainIf', label: '条件语句', group: 'plain' },
  { id: 'plainNewline', label: '换行符 \\n', group: 'plain' },
]

interface InlineTagRule {
  openTag: string
  closeTag: string
  placeholder: string
}

const INLINE_TAG_RULES: Partial<Record<TemplateFormatActionId, InlineTagRule>> = {
  bold: { openTag: '<b>', closeTag: '</b>', placeholder: '粗体文本' },
  italic: { openTag: '<i>', closeTag: '</i>', placeholder: '斜体文本' },
  underline: { openTag: '<u>', closeTag: '</u>', placeholder: '下划线文本' },
  strike: { openTag: '<s>', closeTag: '</s>', placeholder: '删除线文本' },
  code: { openTag: '<code>', closeTag: '</code>', placeholder: '代码内容' },
  spoiler: { openTag: '<tg-spoiler>', closeTag: '</tg-spoiler>', placeholder: '剧透内容' },
  paragraph: { openTag: '<p>', closeTag: '</p>', placeholder: '段落内容' },
  footer: { openTag: '<footer>', closeTag: '</footer>', placeholder: '页脚说明' },
}

const PREVIEW_SAMPLE_VARIABLE_FALLBACKS: Array<{ sample: string; patterns: string[] }> = [
  { sample: '示例电影 (2024)', patterns: ['{{ title_year | e }}', '{{ title_year }}'] },
  { sample: '示例剧集 (2024)', patterns: ['{{ title_year | e }}', '{{ title_year }}'] },
  { sample: '示例站点', patterns: ["{{ (site_name or '-') | e }}", '{{ site_name | e }}', '{{ site_name }}'] },
  { sample: '42.5G', patterns: ["{{ (size or '-') | e }}", '{{ size | e }}', '{{ total_size | e }}'] },
  { sample: '36.8G', patterns: ["{{ (size or '-') | e }}", '{{ size | e }}', '{{ total_size | e }}'] },
  {
    sample: 'Sample.Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.HDR.DTS-HD.MA.5.1',
    patterns: ['{{ torrent_title | e }}', '{{ torrent_title }}'],
  },
  {
    sample: 'Sample.Series.S01.2024.1080p.BluRay.10bit.HEVC.FLAC.2.0',
    patterns: ['{{ torrent_title | e }}', '{{ torrent_title }}'],
  },
  {
    sample: '示例电影 / Sample Movie【4K原盘REMUX / 双语字幕示例】',
    patterns: ['{{ description | e }}', '{{ description }}'],
  },
  {
    sample: '示例剧集 / Sample Series【全12集 / 1080p双语字幕示例】',
    patterns: ['{{ description | e }}', '{{ description }}'],
  },
  { sample: '示例用户', patterns: ['{{ username | e }}', '{{ username }}'] },
]

function clampOffset(value: number, max: number): number {
  if (!Number.isFinite(value)) return 0
  return Math.max(0, Math.min(Math.floor(value), max))
}

function toggleTagWrap(
  source: string,
  startOffset: number,
  endOffset: number,
  rule: InlineTagRule,
): SelectionTransformResult {
  const { openTag, closeTag, placeholder } = rule
  const selected = source.slice(startOffset, endOffset)

  // 情况 1：选区本身已包含首尾成对标签 -> 直接取消包裹
  if (
    selected.length >= openTag.length + closeTag.length &&
    selected.startsWith(openTag) &&
    selected.endsWith(closeTag)
  ) {
    const inner = selected.slice(openTag.length, selected.length - closeTag.length)
    const nextText = `${source.slice(0, startOffset)}${inner}${source.slice(endOffset)}`
    return {
      nextText,
      selectionStart: startOffset,
      selectionEnd: startOffset + inner.length,
    }
  }

  // 情况 2：选区紧贴外侧一对同名标签内部 -> 剥离紧邻外层标签
  const before = source.slice(0, startOffset)
  const after = source.slice(endOffset)
  if (before.endsWith(openTag) && after.startsWith(closeTag)) {
    const nextStart = startOffset - openTag.length
    const nextText = `${before.slice(0, nextStart)}${selected}${after.slice(closeTag.length)}`
    return {
      nextText,
      selectionStart: nextStart,
      selectionEnd: nextStart + selected.length,
    }
  }

  // 情况 3：标准包裹（空选区自动插入占位并选中，便于直接键入覆盖）
  const inner = selected || placeholder
  const wrapped = `${openTag}${inner}${closeTag}`
  const nextText = `${before}${wrapped}${after}`
  return {
    nextText,
    selectionStart: startOffset + openTag.length,
    selectionEnd: startOffset + openTag.length + inner.length,
  }
}

function applyLinkWrap(source: string, startOffset: number, endOffset: number): SelectionTransformResult {
  const selected = source.slice(startOffset, endOffset)
  const before = source.slice(0, startOffset)
  const after = source.slice(endOffset)

  // 已包裹为 <a ...>...</a> 时一键剥离还原（线性扫描避免正则回溯）
  const lowerSelected = selected.toLowerCase()
  if (lowerSelected.startsWith('<a ') && lowerSelected.endsWith('</a>')) {
    const closeOpenTagIdx = selected.indexOf('>')
    if (closeOpenTagIdx > 2 && closeOpenTagIdx < selected.length - 4) {
      const inner = selected.slice(closeOpenTagIdx + 1, -4)
      return {
        nextText: `${before}${inner}${after}`,
        selectionStart: startOffset,
        selectionEnd: startOffset + inner.length,
      }
    }
  }

  // 若选中文本本身是 URL，自动填入 href 并高亮链接文案
  if (/^https?:\/\/\S+$/i.test(selected.trim())) {
    const cleanUrl = selected.trim()
    const label = '查看详情'
    const open = `<a href="${cleanUrl}">`
    const replacement = `${open}${label}</a>`
    return {
      nextText: `${before}${replacement}${after}`,
      selectionStart: startOffset + open.length,
      selectionEnd: startOffset + open.length + label.length,
    }
  }

  const label = selected || '链接文本'
  const open = '<a href="{{ page_url | e }}">'
  const replacement = `${open}${label}</a>`
  return {
    nextText: `${before}${replacement}${after}`,
    selectionStart: startOffset + open.length,
    selectionEnd: startOffset + open.length + label.length,
  }
}

/**
 * 纯函数：对模板文本指定字符区间套用样式或插入结构，返回新文本与新选区起止偏移。
 */
export function transformTemplateSelection(
  source: string,
  rawStart: number,
  rawEnd: number,
  actionId: TemplateFormatActionId,
): SelectionTransformResult {
  const start = clampOffset(Math.min(rawStart, rawEnd), source.length)
  const end = clampOffset(Math.max(rawStart, rawEnd), source.length)
  const before = source.slice(0, start)
  const selected = source.slice(start, end)
  const after = source.slice(end)

  const inlineRule = INLINE_TAG_RULES[actionId]
  if (inlineRule) {
    return toggleTagWrap(source, start, end, inlineRule)
  }

  switch (actionId) {
    case 'link':
      return applyLinkWrap(source, start, end)

    case 'break': {
      const snippet = '<br>'
      const nextText = `${before}${selected}${snippet}${after}`
      const cursor = start + selected.length + snippet.length
      return { nextText, selectionStart: cursor, selectionEnd: cursor }
    }

    case 'divider': {
      const prefix = before.length > 0 && !before.endsWith('\n') ? '\n' : ''
      const suffix = after.length > 0 && !after.startsWith('\n') ? '\n' : ''
      const snippet = `${prefix}<hr/>${suffix}`
      const nextText = `${before}${selected}${snippet}${after}`
      const cursor = start + selected.length + snippet.length
      return { nextText, selectionStart: cursor, selectionEnd: cursor }
    }

    case 'table': {
      const prefix = before.length > 0 && !before.endsWith('\n') ? '\n' : ''
      const suffix = after.length > 0 && !after.startsWith('\n') ? '\n' : ''
      const body = [
        '<table bordered striped compact>',
        "  <tr><td>字段名</td><td><b>{{ (site_name or '-') | e }}</b></td><td>字段名</td><td><b>{{ (size or '-') | e }}</b></td></tr>",
        "  <tr><td>备注</td><td colspan=\"3\">{{ (description or '-') | e }}</td></tr>",
        '</table>',
      ].join('\n')
      const replacement = `${prefix}${body}${suffix}`
      const firstLabelOffset = replacement.indexOf('字段名')
      return {
        nextText: `${before}${replacement}${after}`,
        selectionStart: start + firstLabelOffset,
        selectionEnd: start + firstLabelOffset + '字段名'.length,
      }
    }

    case 'tableRow': {
      const prefix = before.length > 0 && !before.endsWith('\n') ? '\n' : ''
      const cellContent = selected || '{{ torrent_title | e }}'
      const label = '字段'
      const line = `  <tr><td>${label}</td><td colspan="3">${cellContent}</td></tr>`
      const suffix = after.length > 0 && !after.startsWith('\n') ? '\n' : ''
      const replacement = `${prefix}${line}${suffix}`
      const labelIdx = replacement.indexOf(label)
      return {
        nextText: `${before}${replacement}${after}`,
        selectionStart: start + labelIdx,
        selectionEnd: start + labelIdx + label.length,
      }
    }

    case 'details': {
      const prefix = before.length > 0 && !before.endsWith('\n') ? '\n' : ''
      const suffix = after.length > 0 && !after.startsWith('\n') ? '\n' : ''
      const summary = '展开详情'
      const content = selected || '补充说明内容'
      const body = `<details><summary>${summary}</summary><p>${content}</p></details>`
      const replacement = `${prefix}${body}${suffix}`
      const highlightTarget = selected ? summary : content
      const idx = replacement.indexOf(highlightTarget)
      return {
        nextText: `${before}${replacement}${after}`,
        selectionStart: start + idx,
        selectionEnd: start + idx + highlightTarget.length,
      }
    }

    case 'plainTitle': {
      const inner = selected || '{{ title_year }}'
      const prefix = "'title': '"
      const replacement = `${prefix}${inner}'`
      return {
        nextText: `${before}${replacement}${after}`,
        selectionStart: start + prefix.length,
        selectionEnd: start + prefix.length + inner.length,
      }
    }

    case 'plainText': {
      const inner = selected || '站点：{{ site_name }}'
      const prefix = "'text': '"
      const replacement = `${prefix}${inner}'`
      return {
        nextText: `${before}${replacement}${after}`,
        selectionStart: start + prefix.length,
        selectionEnd: start + prefix.length + inner.length,
      }
    }

    case 'plainIf': {
      const cond = 'site_name'
      const open = `{% if ${cond} %}`
      const inner = selected || '内容'
      const close = '{% endif %}'
      const replacement = `${open}${inner}${close}`
      const targetStart = start + '{% if '.length
      return {
        nextText: `${before}${replacement}${after}`,
        selectionStart: targetStart,
        selectionEnd: targetStart + cond.length,
      }
    }

    case 'plainNewline': {
      const snippet = '\\n'
      const nextText = `${before}${selected}${snippet}${after}`
      const cursor = start + selected.length + snippet.length
      return { nextText, selectionStart: cursor, selectionEnd: cursor }
    }

    default:
      return { nextText: source, selectionStart: start, selectionEnd: end }
  }
}

function applyMinimalTextareaReplacement(
  textarea: HTMLTextAreaElement | null,
  source: string,
  result: SelectionTransformResult,
  onChange: (nextValue: string) => void,
) {
  if (!textarea) {
    onChange(result.nextText)
    return
  }

  // 计算公共前后缀，仅替换真正变动的最小区间，尽量保留浏览器原生 Ctrl+Z 撤销栈
  let prefixLen = 0
  const minLen = Math.min(source.length, result.nextText.length)
  while (prefixLen < minLen && source[prefixLen] === result.nextText[prefixLen]) {
    prefixLen += 1
  }

  let oldSuffixEnd = source.length
  let newSuffixEnd = result.nextText.length
  while (
    oldSuffixEnd > prefixLen &&
    newSuffixEnd > prefixLen &&
    source[oldSuffixEnd - 1] === result.nextText[newSuffixEnd - 1]
  ) {
    oldSuffixEnd -= 1
    newSuffixEnd -= 1
  }

  const diffInsert = result.nextText.slice(prefixLen, newSuffixEnd)
  const prevScrollTop = textarea.scrollTop
  const prevScrollLeft = textarea.scrollLeft

  textarea.focus()
  let usedExecCommand = false
  try {
    if (typeof document !== 'undefined' && typeof document.execCommand === 'function') {
      textarea.setSelectionRange(prefixLen, oldSuffixEnd)
      usedExecCommand = document.execCommand('insertText', false, diffInsert) && textarea.value === result.nextText
    }
  } catch {
    usedExecCommand = false
  }

  if (!usedExecCommand) {
    onChange(result.nextText)
  } else {
    // 同步受控 React state，确保不因浏览器是否派发原生 input 事件而产生状态分歧
    onChange(result.nextText)
  }

  const restoreSelection = () => {
    try {
      textarea.focus()
      textarea.setSelectionRange(result.selectionStart, result.selectionEnd)
      textarea.scrollTop = prevScrollTop
      textarea.scrollLeft = prevScrollLeft
    } catch {
      // 忽略测试环境或已卸载节点
    }
  }

  if (textarea.value === result.nextText) {
    restoreSelection()
  }
  if (typeof requestAnimationFrame === 'function') {
    requestAnimationFrame(restoreSelection)
  } else {
    restoreSelection()
  }
}

/**
 * 将格式化动作直接应用到原生 <textarea> 编辑器（支持尽量保留焦点、光标选区与原生撤销栈）。
 */
export function applyTextareaFormatAction(
  textarea: HTMLTextAreaElement | null,
  currentValue: string,
  actionId: TemplateFormatActionId,
  onChange: (nextValue: string) => void,
): SelectionTransformResult {
  const start = textarea?.selectionStart ?? currentValue.length
  const end = textarea?.selectionEnd ?? start
  const result = transformTemplateSelection(currentValue, start, end, actionId)
  if (result.nextText === currentValue) {
    textarea?.focus()
    return result
  }
  applyMinimalTextareaReplacement(textarea, currentValue, result, onChange)
  return result
}

/**
 * 在原生 <textarea> 当前选区/光标位置插入文本片段（如模板变量），自动保留焦点与撤销栈。
 */
export function insertTextareaSnippet(
  textarea: HTMLTextAreaElement | null,
  currentValue: string,
  snippet: string,
  onChange: (nextValue: string) => void,
): SelectionTransformResult {
  const rawStart = textarea?.selectionStart ?? currentValue.length
  const rawEnd = textarea?.selectionEnd ?? rawStart
  const start = clampOffset(Math.min(rawStart, rawEnd), currentValue.length)
  const end = clampOffset(Math.max(rawStart, rawEnd), currentValue.length)

  if (!snippet) {
    return { nextText: currentValue, selectionStart: start, selectionEnd: end }
  }

  const nextText = `${currentValue.slice(0, start)}${snippet}${currentValue.slice(end)}`
  const cursor = start + snippet.length
  const result: SelectionTransformResult = {
    nextText,
    selectionStart: cursor,
    selectionEnd: cursor,
  }
  applyMinimalTextareaReplacement(textarea, currentValue, result, onChange)
  return result
}

function findAllOccurrences(haystack: string, needle: string): number[] {
  const indexes: number[] = []
  if (!needle) return indexes
  let pos = haystack.indexOf(needle, 0)
  while (pos !== -1) {
    indexes.push(pos)
    pos = haystack.indexOf(needle, pos + needle.length)
  }
  return indexes
}

/**
 * 在可视化预览区选中文字后点击行内样式按钮：若能在 Rich 源码中唯一定位（字面文本或样例变量表达式），
 * 自动对其套用/取消对应 HTML 样式标签。
 */
export function applyPreviewSelectionFormat(
  source: string,
  selectedText: string,
  actionId: TemplateFormatActionId,
): PreviewSelectionApplyResult {
  const action = RICH_TOOLBAR_ACTIONS.find(item => item.id === actionId)
  if (!action?.supportsPreviewSelection) {
    return { applied: false, nextText: source, reason: 'unsupported' }
  }

  const cleaned = selectedText.trim()
  if (!cleaned) {
    return { applied: false, nextText: source, reason: 'empty' }
  }

  // 1) 优先精确匹配源码中的字面文本
  const literalHits = findAllOccurrences(source, cleaned)
  if (literalHits.length === 1) {
    const start = literalHits[0]
    const transformed = transformTemplateSelection(source, start, start + cleaned.length, actionId)
    return { applied: true, nextText: transformed.nextText }
  }
  if (literalHits.length > 1) {
    return { applied: false, nextText: source, reason: 'ambiguous' }
  }

  // 2) 回退：识别预览中由脱敏测试样例渲染出的变量表达式
  const sampleMapping = PREVIEW_SAMPLE_VARIABLE_FALLBACKS.find(item => item.sample === cleaned)
  if (sampleMapping) {
    for (const pattern of sampleMapping.patterns) {
      const exprHits = findAllOccurrences(source, pattern)
      if (exprHits.length === 1) {
        const start = exprHits[0]
        const transformed = transformTemplateSelection(source, start, start + pattern.length, actionId)
        return { applied: true, nextText: transformed.nextText }
      }
      if (exprHits.length > 1) {
        return { applied: false, nextText: source, reason: 'ambiguous' }
      }
    }
  }

  return { applied: false, nextText: source, reason: 'not_found' }
}

// -------------------- Telegram Rich HTML 预览白名单安全净化器 --------------------

const PREVIEW_ALLOWED_TAGS = new Set([
  'a',
  'b',
  'strong',
  'i',
  'em',
  'u',
  'ins',
  's',
  'strike',
  'del',
  'code',
  'mark',
  'sub',
  'sup',
  'tg-spoiler',
  'br',
  'h1',
  'h2',
  'h3',
  'h4',
  'h5',
  'h6',
  'p',
  'pre',
  'footer',
  'hr',
  'ul',
  'ol',
  'li',
  'blockquote',
  'cite',
  'aside',
  'figure',
  'figcaption',
  'table',
  'caption',
  'tr',
  'th',
  'td',
  'details',
  'summary',
])

const PREVIEW_DROP_WITH_CONTENT_TAGS = new Set([
  'script',
  'style',
  'iframe',
  'object',
  'embed',
  'noscript',
  'template',
  'svg',
  'math',
  'form',
])

const PREVIEW_ALLOWED_HREF_PREFIXES = ['http://', 'https://', 'mailto:', 'tel:', 'tg://', '#']
const PREVIEW_TABLE_BOOL_ATTRS = new Set(['bordered', 'striped', 'compact'])
const PREVIEW_CELL_ALIGN_VALUES = new Set(['left', 'center', 'right'])
const PREVIEW_CELL_VALIGN_VALUES = new Set(['top', 'middle', 'bottom'])

function escapePlainHtml(text: string): string {
  return text
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;')
}

function isSafePreviewHref(rawHref: string): boolean {
  const cleaned = Array.from(rawHref)
    .filter(ch => {
      const code = ch.charCodeAt(0)
      return code > 0x1f && code !== 0x7f
    })
    .join('')
    .trim()
    .toLowerCase()
  if (!cleaned) return false
  return PREVIEW_ALLOWED_HREF_PREFIXES.some(prefix => cleaned.startsWith(prefix))
}

function sanitizeDomNode(node: Node, ownerDoc: Document): Node | null {
  if (node.nodeType === Node.TEXT_NODE) {
    return ownerDoc.createTextNode(node.textContent ?? '')
  }

  if (node.nodeType !== Node.ELEMENT_NODE) {
    return null
  }

  const el = node as Element
  const tag = el.tagName.toLowerCase()

  if (PREVIEW_DROP_WITH_CONTENT_TAGS.has(tag)) {
    return null
  }

  // 非白名单但非危险容器的标签做脱壳处理，保留其安全子节点文本
  if (!PREVIEW_ALLOWED_TAGS.has(tag)) {
    const fragment = ownerDoc.createDocumentFragment()
    for (const child of Array.from(el.childNodes)) {
      const cleanChild = sanitizeDomNode(child, ownerDoc)
      if (cleanChild) fragment.appendChild(cleanChild)
    }
    return fragment
  }

  const cleanEl = ownerDoc.createElement(tag)

  if (tag === 'a') {
    const rawHref = el.getAttribute('href') ?? ''
    if (isSafePreviewHref(rawHref)) {
      cleanEl.setAttribute('href', rawHref.trim())
      cleanEl.setAttribute('target', '_blank')
      cleanEl.setAttribute('rel', 'noopener noreferrer')
    }
  } else if (tag === 'table') {
    for (const attr of PREVIEW_TABLE_BOOL_ATTRS) {
      if (el.hasAttribute(attr)) {
        cleanEl.setAttribute(attr, '')
      }
    }
  } else if (tag === 'td' || tag === 'th') {
    for (const spanAttr of ['colspan', 'rowspan'] as const) {
      const rawVal = el.getAttribute(spanAttr)
      if (rawVal && /^\d{1,2}$/.test(rawVal.trim())) {
        const num = Number.parseInt(rawVal.trim(), 10)
        if (num >= 1 && num <= 12) {
          cleanEl.setAttribute(spanAttr, String(num))
        }
      }
    }
    const align = (el.getAttribute('align') ?? '').trim().toLowerCase()
    if (PREVIEW_CELL_ALIGN_VALUES.has(align)) {
      cleanEl.setAttribute('align', align)
    }
    const valign = (el.getAttribute('valign') ?? '').trim().toLowerCase()
    if (PREVIEW_CELL_VALIGN_VALUES.has(valign)) {
      cleanEl.setAttribute('valign', valign)
    }
  } else if (tag === 'details') {
    if (el.hasAttribute('open')) {
      cleanEl.setAttribute('open', '')
    }
  }

  for (const child of Array.from(el.childNodes)) {
    const cleanChild = sanitizeDomNode(child, ownerDoc)
    if (cleanChild) cleanEl.appendChild(cleanChild)
  }
  return cleanEl
}

/**
 * 基于浏览器原生 DOMParser 的 Telegram Rich HTML 白名单净化器（仅用于前端安全可视化预览）。
 * 彻底剥离脚本、事件处理器与不安全协议链接，保留表格属性与合法 Rich 排版语义。
 */
export function sanitizeTelegramRichHtmlForPreview(rawHtml: string): string {
  const text = String(rawHtml || '').trim()
  if (!text) return ''

  if (typeof DOMParser === 'undefined' || typeof document === 'undefined') {
    return escapePlainHtml(text)
  }

  const parsed = new DOMParser().parseFromString(text, 'text/html')
  const container = document.createElement('div')
  for (const child of Array.from(parsed.body.childNodes)) {
    const cleanChild = sanitizeDomNode(child, document)
    if (cleanChild) container.appendChild(cleanChild)
  }
  return container.innerHTML
}
