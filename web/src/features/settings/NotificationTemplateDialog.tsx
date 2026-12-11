import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertCircle,
  AlertTriangle,
  Bold,
  Braces,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  ChevronsUpDown,
  Code,
  Code2,
  Copy,
  CornerDownLeft,
  EyeOff,
  FileText,
  Film,
  Heading,
  HelpCircle,
  Image as ImageIcon,
  Info,
  Italic,
  Link2,
  Loader2,
  MessageSquareText,
  Minus,
  PanelBottom,
  Pilcrow,
  RefreshCw,
  Rows3,
  Strikethrough,
  Table,
  TextCursorInput,
  Tv,
  Underline,
  Variable,
} from 'lucide-react'
import {
  Button,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
  Tooltip,
  TooltipContent,
  TooltipTrigger,
  cn,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import {
  PLAIN_TOOLBAR_ACTIONS,
  RICH_TOOLBAR_ACTIONS,
  applyPreviewSelectionFormat,
  applyTextareaFormatAction,
  insertTextareaSnippet,
  sanitizeTelegramRichHtmlForPreview,
  transformTemplateSelection,
  type TemplateFormatActionId,
  type TemplateToolbarAction,
} from './notificationTemplateEditorActions'
import {
  NOTIFICATION_TEMPLATE_VARIABLES,
  PLAIN_TEMPLATE_SYNTAX_ITEMS,
  TELEGRAM_RICH_HTML_TAGS,
  getNotificationTemplateVariableLabel,
  getNotificationTemplateVariables,
  type NotificationTemplateKey,
} from './notificationTemplatePresets'
import './NotificationTemplateDialog.css'

export type { NotificationTemplateKey }

export interface NotificationTemplateEntry {
  title_template: string
  text_template: string
}

export type NotificationTemplatesMap = Record<NotificationTemplateKey, NotificationTemplateEntry>

export interface NotificationTemplateMeta {
  key: NotificationTemplateKey
  label: string
  desc: string
  defaultTitle: string
  defaultText: string
  variables: Array<{ key: string; label: string }>
}

function buildMetaVariables(key: NotificationTemplateKey): Array<{ key: string; label: string }> {
  return NOTIFICATION_TEMPLATE_VARIABLES[key].map(varKey => ({
    key: varKey,
    label: getNotificationTemplateVariableLabel(varKey),
  }))
}

export const NOTIFICATION_TEMPLATE_METAS: NotificationTemplateMeta[] = [
  {
    key: 'organizeSuccess',
    label: '整理成功',
    desc: '媒体文件整理入库与刮削完成后发送',
    defaultTitle: '{{ title_year }}{% if season_episode %} {{ season_episode }}{% endif %} 已入库',
    defaultText:
      '类型：{{ type }}\n分类：{{ category }}\n评分：{{ vote_average }}\n质量：{{ resource_term }}\n文件数：{{ file_count }}（{{ total_size }}）',
    variables: buildMetaVariables('organizeSuccess'),
  },
  {
    key: 'downloadAdded',
    label: '添加下载',
    desc: '命中种子推送至下载器或 115 离线时发送',
    defaultTitle: '{{ title_year }}{% if season_episode %} {{ season_episode }}{% endif %} 开始下载',
    defaultText:
      '站点：{{ site_name }}\n质量：{{ resource_term }}\n大小：{{ size }}\n做种：{{ seeders }}\n种子：{{ torrent_title }}',
    variables: buildMetaVariables('downloadAdded'),
  },
  {
    key: 'subscribeAdded',
    label: '添加订阅',
    desc: '创建新的影视追更订阅时发送',
    defaultTitle: '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅',
    defaultText:
      '类型：{{ type }}\n分类：{{ category }}\n评分：{{ vote_average }}\n来自用户：{{ username }}\n简介：{{ overview }}',
    variables: buildMetaVariables('subscribeAdded'),
  },
  {
    key: 'subscribeComplete',
    label: '订阅完成',
    desc: '订阅全部目标集数下载并入库完成后发送',
    defaultTitle: '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 订阅已完成',
    defaultText:
      '评分：{{ vote_average }}\n完成动作：{{ msgstr }}\n来自用户：{{ username }}\n简介：{{ overview }}',
    variables: buildMetaVariables('subscribeComplete'),
  },
]

export function getDefaultNotificationTemplates(): NotificationTemplatesMap {
  const out = {} as NotificationTemplatesMap
  for (const meta of NOTIFICATION_TEMPLATE_METAS) {
    out[meta.key] = {
      title_template: meta.defaultTitle,
      text_template: meta.defaultText,
    }
  }
  return out
}

function extractPythonDictField(raw: string, field: 'title' | 'text'): string | null {
  const re = new RegExp(`['"]${field}['"]\\s*:\\s*(['"])((?:\\\\.|(?!\\1)[\\s\\S])*)\\1`)
  const m = raw.match(re)
  if (!m) return null
  return m[2].replace(/\\n/g, '\n').replace(/\\'/g, "'").replace(/\\"/g, '"')
}

/** 兼容解析后端 NotificationTemplates（支持结构化对象、Python/JSON 字符串或缺失键回退默认）。 */
export function normalizeNotificationTemplates(raw: unknown): NotificationTemplatesMap {
  const defaults = getDefaultNotificationTemplates()
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return defaults
  const src = raw as Record<string, any>
  const out: NotificationTemplatesMap = { ...defaults }

  for (const meta of NOTIFICATION_TEMPLATE_METAS) {
    const val = src[meta.key]
    if (!val) continue
    if (typeof val === 'object' && !Array.isArray(val)) {
      out[meta.key] = {
        title_template:
          typeof val.title_template === 'string'
            ? val.title_template
            : typeof val.title === 'string'
              ? val.title
              : defaults[meta.key].title_template,
        text_template:
          typeof val.text_template === 'string'
            ? val.text_template
            : typeof val.text === 'string'
              ? val.text
              : defaults[meta.key].text_template,
      }
    } else if (typeof val === 'string' && val.trim()) {
      try {
        const parsed = JSON.parse(val)
        if (parsed && typeof parsed === 'object') {
          out[meta.key] = {
            title_template: String(parsed.title_template ?? parsed.title ?? defaults[meta.key].title_template),
            text_template: String(parsed.text_template ?? parsed.text ?? defaults[meta.key].text_template),
          }
          continue
        }
      } catch {
        // 尝试从 Python 字典模板提取 title/text 用于卡片摘要
        const pyTitle = extractPythonDictField(val, 'title')
        const pyText = extractPythonDictField(val, 'text')
        if (pyTitle !== null || pyText !== null) {
          out[meta.key] = {
            title_template: pyTitle ?? defaults[meta.key].title_template,
            text_template: pyText ?? defaults[meta.key].text_template,
          }
          continue
        }
      }
      out[meta.key] = {
        title_template: defaults[meta.key].title_template,
        text_template: val,
      }
    }
  }
  return out
}

// ==================== 编辑器内部类型与常量 ====================

type TemplateModeTab = 'plain' | 'rich'
type TestMediaKind = 'movie' | 'tv'
type EditorViewMode = 'source' | 'split' | 'preview'
type ValidationState = 'idle' | 'validating' | 'valid' | 'invalid' | 'unavailable'

interface TemplateValidationError {
  line: number
  column?: number
  message: string
  severity: 'error'
}

interface TemplateValidationWarning {
  target: TemplateModeTab
  line: number
  column?: number
  message: string
  severity: 'warning'
}

interface TemplatePreviewSample {
  sample_label: string
  image: string
  plain_title: string
  plain_text: string
  rich_html: string
}

interface TemplateValidationResponseData {
  valid: boolean
  plain_errors: TemplateValidationError[]
  rich_errors: TemplateValidationError[]
  warnings: TemplateValidationWarning[]
  previews?: Partial<Record<TestMediaKind, Partial<TemplatePreviewSample>>>
}

interface TemplateDiagnosticItem {
  target: TemplateModeTab
  line: number
  column?: number
  message: string
  severity: 'error' | 'warning'
}

interface PendingCursorTarget {
  target: TemplateModeTab
  line: number
  column?: number
}

export interface NotificationTemplateSavePayload {
  templateType: NotificationTemplateKey
  plainTemplate: string
  richHtml: string
  rawTemplate?: string
}

export interface NotificationTemplateDialogProps {
  open: boolean
  templateType: NotificationTemplateKey
  /** 当后端 GET system/notification/template/${type} 不可用时的兜底模板映射 */
  fallbackTemplates?: NotificationTemplatesMap
  /** 可选直接覆盖副标题（默认显示当前场景中文名称） */
  subtitle?: string
  /** 外部保存态锁（可选） */
  saving?: boolean
  onOpenChange: (open: boolean) => void
  /** 保存成功回调，供父组件刷新 ['system', 'settings-hydration'] 缓存 */
  onSaved?: (payload: NotificationTemplateSavePayload) => void
}

const VALIDATION_DEBOUNCE_MS = 350
const CODE_LINE_HEIGHT_PX = 22

function normalizeLineEndings(text: string): string {
  return text.replace(/\r\n?/g, '\n')
}

function escapeSingleQuotedPython(str: string): string {
  return str.replace(/\\/g, '\\\\').replace(/'/g, "\\'").replace(/\r?\n/g, '\\n')
}

function buildFallbackPlainTemplate(
  templateType: NotificationTemplateKey,
  fallbackTemplates?: NotificationTemplatesMap,
): string {
  const meta = NOTIFICATION_TEMPLATE_METAS.find(item => item.key === templateType) ?? NOTIFICATION_TEMPLATE_METAS[0]
  const entry = fallbackTemplates?.[templateType]
  const title = entry?.title_template || meta.defaultTitle
  const text = entry?.text_template || meta.defaultText
  return `{\n  'title': '${escapeSingleQuotedPython(title)}',\n  'text': '${escapeSingleQuotedPython(text)}'\n}`
}

function createEmptyPreviewSample(kind: TestMediaKind): TemplatePreviewSample {
  return {
    sample_label: kind === 'tv' ? '示例剧集 (2024)' : '示例电影 (2024)',
    image: '',
    plain_title: '',
    plain_text: '',
    rich_html: '',
  }
}

function resolvePreviewCoverUrl(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ''
  if (trimmed.startsWith('/api/') || trimmed.startsWith('data:')) return trimmed
  return `/api/v1/system/img/0?imgurl=${encodeURIComponent(trimmed)}`
}

function formatClockHHMM(): string {
  const now = new Date()
  const hours = String(now.getHours()).padStart(2, '0')
  const minutes = String(now.getMinutes()).padStart(2, '0')
  return `${hours}:${minutes}`
}

function getActionTooltip(action: TemplateToolbarAction): string {
  return action.shortcut ? `${action.label}（${action.shortcut}）` : action.label
}

function getTabLabel(target: TemplateModeTab): string {
  return target === 'plain' ? '普通模板' : 'Rich Message'
}

function formatDiagnosticText(item: TemplateDiagnosticItem): string {
  return `${getTabLabel(item.target)} 第 ${Math.max(1, item.line || 1)} 行：${item.message}`
}

function renderActionIcon(id: TemplateFormatActionId, size = 15): React.ReactNode {
  const cls = size === 16 ? 'h-4 w-4' : 'h-[15px] w-[15px]'
  switch (id) {
    case 'bold':
      return <Bold className={cls} />
    case 'italic':
      return <Italic className={cls} />
    case 'underline':
      return <Underline className={cls} />
    case 'strike':
      return <Strikethrough className={cls} />
    case 'code':
      return <Code className={cls} />
    case 'spoiler':
      return <EyeOff className={cls} />
    case 'link':
      return <Link2 className={cls} />
    case 'paragraph':
      return <Pilcrow className={cls} />
    case 'break':
      return <CornerDownLeft className={cls} />
    case 'divider':
      return <Minus className={cls} />
    case 'table':
      return <Table className={cls} />
    case 'tableRow':
      return <Rows3 className={cls} />
    case 'details':
      return <ChevronsUpDown className={cls} />
    case 'footer':
      return <PanelBottom className={cls} />
    case 'plainTitle':
      return <Heading className={cls} />
    case 'plainText':
      return <FileText className={cls} />
    case 'plainIf':
      return <Braces className={cls} />
    case 'plainNewline':
      return <CornerDownLeft className={cls} />
    default:
      return null
  }
}

function computeLineOffsets(text: string, lineNumber: number, columnNumber?: number) {
  const lines = text.split('\n')
  const safeLine = Math.max(1, Math.min(Math.floor(lineNumber || 1), Math.max(1, lines.length)))
  let lineStart = 0
  for (let i = 0; i < safeLine - 1; i += 1) {
    lineStart += lines[i].length + 1
  }
  const lineText = lines[safeLine - 1] ?? ''
  const lineEnd = lineStart + lineText.length
  const safeCol =
    columnNumber && Number.isFinite(columnNumber)
      ? Math.max(0, Math.min(Math.floor(columnNumber) - 1, lineText.length))
      : 0
  const start = lineStart + safeCol
  const end = start < lineEnd ? lineEnd : lineStart + lineText.length
  return { line: safeLine, lineStart, lineEnd, start, end }
}

function useIsDesktopViewport(): boolean {
  const [isDesktop, setIsDesktop] = useState<boolean>(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true
    return !window.matchMedia('(max-width: 960px)').matches
  })

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(max-width: 960px)')
    const onChange = () => setIsDesktop(!mq.matches)
    onChange()
    if (typeof mq.addEventListener === 'function') {
      mq.addEventListener('change', onChange)
      return () => mq.removeEventListener('change', onChange)
    }
    mq.addListener(onChange)
    return () => mq.removeListener(onChange)
  }, [])

  return isDesktop
}

// ==================== 带同步滚动行号槽的源码编辑器 ====================

interface CodeEditorWithGutterProps {
  value: string
  mode: TemplateModeTab
  textareaRef: React.RefObject<HTMLTextAreaElement | null>
  errors: TemplateValidationError[]
  warnings: TemplateValidationWarning[]
  onChange: (next: string) => void
  onActivate: () => void
  onFormatShortcut: (actionId: TemplateFormatActionId) => void
}

function CodeEditorWithGutter({
  value,
  mode,
  textareaRef,
  errors,
  warnings,
  onChange,
  onActivate,
  onFormatShortcut,
}: CodeEditorWithGutterProps) {
  const [scrollTop, setScrollTop] = useState(0)
  const [activeLine, setActiveLine] = useState(1)

  const lineCount = useMemo(() => Math.max(1, value.split('\n').length), [value])

  // 按行号汇总当前 Tab 错误与警告（同一行若同时有错误和警告，以错误为主）
  const lineDiagnostics = useMemo(() => {
    const map = new Map<number, { severity: 'error' | 'warning'; messages: string[] }>()
    for (const w of warnings) {
      const line = Math.max(1, Math.floor(w.line || 1))
      const existing = map.get(line)
      if (!existing) {
        map.set(line, { severity: 'warning', messages: [w.message] })
      } else {
        existing.messages.push(w.message)
      }
    }
    for (const err of errors) {
      const line = Math.max(1, Math.floor(err.line || 1))
      const existing = map.get(line)
      if (!existing) {
        map.set(line, { severity: 'error', messages: [err.message] })
      } else {
        existing.severity = 'error'
        existing.messages.unshift(err.message)
      }
    }
    return map
  }, [errors, warnings])

  const syncActiveLineFromCursor = useCallback((el: HTMLTextAreaElement | null) => {
    if (!el) return
    const pos = el.selectionStart ?? 0
    const before = el.value.slice(0, pos)
    setActiveLine(before.split('\n').length)
  }, [])

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    const el = e.currentTarget

    // Tab / Shift+Tab 2 空格缩进
    if (e.key === 'Tab') {
      e.preventDefault()
      const start = el.selectionStart ?? 0
      const end = el.selectionEnd ?? start
      if (!e.shiftKey) {
        insertTextareaSnippet(el, value, '  ', onChange)
      } else {
        const lineStart = value.lastIndexOf('\n', Math.max(0, start - 1)) + 1
        const linePrefix = value.slice(lineStart, lineStart + 2)
        const removeLen = linePrefix === '  ' ? 2 : linePrefix.startsWith(' ') || linePrefix.startsWith('\t') ? 1 : 0
        if (removeLen > 0) {
          const next = `${value.slice(0, lineStart)}${value.slice(lineStart + removeLen)}`
          const nextStart = Math.max(lineStart, start - removeLen)
          const nextEnd = Math.max(lineStart, end - removeLen)
          onChange(next)
          requestAnimationFrame(() => {
            el.focus()
            el.setSelectionRange(nextStart, nextEnd)
          })
        }
      }
      return
    }

    // Rich 模式下支持 Ctrl/Cmd + B / I / U / E / K 快捷键
    if (mode === 'rich' && (e.ctrlKey || e.metaKey) && !e.altKey) {
      const key = e.key.toLowerCase()
      const shortcutMap: Record<string, TemplateFormatActionId> = {
        b: 'bold',
        i: 'italic',
        u: 'underline',
        e: 'code',
        k: 'link',
      }
      const actionId = shortcutMap[key]
      if (actionId) {
        e.preventDefault()
        onFormatShortcut(actionId)
      }
    }
  }

  const lineNumbers = useMemo(() => Array.from({ length: lineCount }, (_, idx) => idx + 1), [lineCount])

  return (
    <div className="template-code-editor">
      <div className="template-code-gutter" aria-hidden="true">
        <div className="template-code-gutter-inner" style={{ transform: `translateY(-${scrollTop}px)` }}>
          {lineNumbers.map(num => {
            const diag = lineDiagnostics.get(num)
            return (
              <div
                key={num}
                title={diag?.messages.join('；')}
                data-line={num}
                data-severity={diag?.severity ?? undefined}
                className={cn(
                  'template-gutter-line',
                  activeLine === num && !diag && 'is-active',
                  diag?.severity === 'warning' && 'is-warning',
                  diag?.severity === 'error' && 'is-error',
                )}
              >
                {diag && (
                  <span
                    className={cn(
                      'template-gutter-dot',
                      diag.severity === 'error' ? 'template-gutter-dot--error' : 'template-gutter-dot--warning',
                    )}
                  />
                )}
                <span>{num}</span>
              </div>
            )
          })}
        </div>
      </div>

      <div className="template-code-stage">
        <div className="template-code-highlights" aria-hidden="true">
          <div className="template-code-highlights-inner" style={{ transform: `translateY(-${scrollTop}px)` }}>
            {lineNumbers.map(num => {
              const diag = lineDiagnostics.get(num)
              return (
                <div
                  key={num}
                  className={cn(
                    'template-highlight-line',
                    activeLine === num && !diag && 'is-active',
                    diag?.severity === 'warning' && 'is-warning',
                    diag?.severity === 'error' && 'is-error',
                  )}
                />
              )
            })}
          </div>
        </div>

        <textarea
          ref={textareaRef}
          data-testid="template-source-textarea"
          data-mode={mode}
          value={value}
          spellCheck={false}
          autoCapitalize="off"
          autoCorrect="off"
          wrap="off"
          aria-label={mode === 'plain' ? '普通模板源码编辑器' : 'Rich Message HTML 源码编辑器'}
          className="template-code-textarea"
          onFocus={e => {
            onActivate()
            syncActiveLineFromCursor(e.currentTarget)
          }}
          onMouseDown={onActivate}
          onChange={e => {
            onChange(e.target.value)
            syncActiveLineFromCursor(e.currentTarget)
          }}
          onScroll={e => setScrollTop(e.currentTarget.scrollTop)}
          onKeyUp={e => syncActiveLineFromCursor(e.currentTarget)}
          onClick={e => syncActiveLineFromCursor(e.currentTarget)}
          onSelect={e => syncActiveLineFromCursor(e.currentTarget)}
          onKeyDown={handleKeyDown}
        />
      </div>
    </div>
  )
}

// ==================== 主弹窗组件 ====================

export function NotificationTemplateDialog({
  open,
  templateType,
  fallbackTemplates,
  subtitle,
  saving = false,
  onOpenChange,
  onSaved,
}: NotificationTemplateDialogProps) {
  const isDesktop = useIsDesktopViewport()

  const [activeTab, setActiveTab] = useState<TemplateModeTab>('plain')
  const [viewMode, setViewMode] = useState<EditorViewMode>(() => (isDesktop ? 'split' : 'source'))
  const [previewMediaKind, setPreviewMediaKind] = useState<TestMediaKind>('movie')

  const [editablePlain, setEditablePlain] = useState('')
  const [editableRich, setEditableRich] = useState('')
  const [isGeneratedRich, setIsGeneratedRich] = useState(false)
  const [plainChangedSinceTranspile, setPlainChangedSinceTranspile] = useState(false)

  const [loadingTemplate, setLoadingTemplate] = useState(false)
  const [transpilingRich, setTranspilingRich] = useState(false)
  const [shufflingImage, setShufflingImage] = useState(false)
  const [internalSaving, setInternalSaving] = useState(false)
  const [testingMediaKind, setTestingMediaKind] = useState<TestMediaKind | null>(null)

  const [showSyntaxHelp, setShowSyntaxHelp] = useState(false)
  const [copiedHelpSnippet, setCopiedHelpSnippet] = useState<string | null>(null)

  const [validationState, setValidationState] = useState<ValidationState>('idle')
  const [plainErrors, setPlainErrors] = useState<TemplateValidationError[]>([])
  const [richErrors, setRichErrors] = useState<TemplateValidationError[]>([])
  const [validationWarnings, setValidationWarnings] = useState<TemplateValidationWarning[]>([])
  const [previewSamples, setPreviewSamples] = useState<Record<TestMediaKind, TemplatePreviewSample>>(() => ({
    movie: createEmptyPreviewSample('movie'),
    tv: createEmptyPreviewSample('tv'),
  }))
  const [previewImageFailed, setPreviewImageFailed] = useState(false)
  const [previewSelectionText, setPreviewSelectionText] = useState('')
  const [previewClockText, setPreviewClockText] = useState(formatClockHHMM)

  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const previewContentRef = useRef<HTMLDivElement | null>(null)
  const lastInteractionPaneRef = useRef<'source' | 'preview'>('source')
  const pendingCursorTargetRef = useRef<PendingCursorTarget | null>(null)
  const generatedRichBaselineRef = useRef('')
  const [savedPlainSnapshot, setSavedPlainSnapshot] = useState('')
  const [savedRichSnapshot, setSavedRichSnapshot] = useState('')

  const plainRef = useRef(editablePlain)
  plainRef.current = editablePlain
  const richRef = useRef(editableRich)
  richRef.current = editableRich
  const openRef = useRef(open)
  openRef.current = open

  const loadRequestIdRef = useRef(0)
  const validationRequestIdRef = useRef(0)
  const validationTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const copiedResetTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  const sceneMeta = useMemo(
    () => NOTIFICATION_TEMPLATE_METAS.find(item => item.key === templateType) ?? NOTIFICATION_TEMPLATE_METAS[0],
    [templateType],
  )
  const resolvedSubtitle = subtitle || sceneMeta.label

  const effectiveViewMode: EditorViewMode = !isDesktop && viewMode === 'split' ? 'source' : viewMode
  const showSourcePane = effectiveViewMode !== 'preview'
  const showPreviewPane = effectiveViewMode !== 'source'

  const templateVariables = useMemo(() => getNotificationTemplateVariables(templateType), [templateType])
  const variableMenuItems = useMemo(
    () =>
      templateVariables.map(variable => ({
        name: variable,
        label: getNotificationTemplateVariableLabel(variable),
        snippet: activeTab === 'plain' ? `{{ ${variable} }}` : `{{ ${variable} | e }}`,
      })),
    [templateVariables, activeTab],
  )

  const richInlineActions = useMemo(() => RICH_TOOLBAR_ACTIONS.filter(item => item.group === 'inline'), [])
  const richBlockActions = useMemo(() => RICH_TOOLBAR_ACTIONS.filter(item => item.group === 'block'), [])

  const currentHelpSummary =
    activeTab === 'plain'
      ? 'Python 字典格式，用于通知中心与常规推送渠道；点击下方标签或变量可直接复制。'
      : '直接编写 Telegram Rich HTML，无需外层字典；动态变量建议保留 | e 转义，点击下方芯片可直接复制。'
  const currentHelpSyntaxLabel = activeTab === 'plain' ? '常用结构' : '常用标签'
  const currentHelpSyntaxItems = activeTab === 'plain' ? PLAIN_TEMPLATE_SYNTAX_ITEMS : TELEGRAM_RICH_HTML_TAGS
  const currentHelpVariableItems = useMemo(() => variableMenuItems.map(item => item.snippet), [variableMenuItems])

  const hasCustomRichTemplate = !isGeneratedRich && editableRich.trim().length > 0
  const hasPlainErrors = plainErrors.length > 0
  const hasRichErrors = richErrors.length > 0
  const currentTabHasErrors = activeTab === 'plain' ? hasPlainErrors : hasRichErrors

  const activePreviewSample = previewSamples[previewMediaKind]
  const previewImageUrl = useMemo(
    () => resolvePreviewCoverUrl(activePreviewSample.image),
    [activePreviewSample.image],
  )
  const showPreviewImage = Boolean(previewImageUrl) && !previewImageFailed
  const sanitizedPreviewRichHtml = useMemo(
    () => sanitizeTelegramRichHtmlForPreview(activePreviewSample.rich_html),
    [activePreviewSample.rich_html],
  )
  const hasPreviewContent =
    activeTab === 'rich'
      ? sanitizedPreviewRichHtml.length > 0
      : Boolean(activePreviewSample.plain_title.trim() || activePreviewSample.plain_text.trim())

  const isBusy = saving || internalSaving || transpilingRich || loadingTemplate
  // 存在普通模板错误，或自定义/已编辑 Rich 模板存在错误时禁止保存。
  const isSaveBlocked = hasPlainErrors || (!isGeneratedRich && hasRichErrors)
  // 普通模式测试受 plain_errors 约束；Rich 模式测试受 plain_errors 与 rich_errors 约束。
  const isTestBlocked = activeTab === 'plain' ? hasPlainErrors : hasPlainErrors || hasRichErrors

  const allErrors = useMemo<TemplateDiagnosticItem[]>(() => {
    const plainItems: TemplateDiagnosticItem[] = plainErrors.map(item => ({ ...item, target: 'plain' }))
    const richItems: TemplateDiagnosticItem[] = richErrors.map(item => ({ ...item, target: 'rich' }))
    return activeTab === 'rich' ? [...richItems, ...plainItems] : [...plainItems, ...richItems]
  }, [activeTab, plainErrors, richErrors])

  const sortedWarnings = useMemo<TemplateDiagnosticItem[]>(() => {
    const current = validationWarnings.filter(item => item.target === activeTab)
    const other = validationWarnings.filter(item => item.target !== activeTab)
    return [...current, ...other]
  }, [activeTab, validationWarnings])

  const primaryError = allErrors[0] ?? null
  const primaryWarning = sortedWarnings[0] ?? null
  const primaryErrorText = primaryError ? formatDiagnosticText(primaryError) : ''
  const primaryWarningText = primaryWarning ? formatDiagnosticText(primaryWarning) : ''

  const currentTabErrors = activeTab === 'plain' ? plainErrors : richErrors
  const currentTabWarnings = useMemo(
    () => validationWarnings.filter(item => item.target === activeTab),
    [validationWarnings, activeTab],
  )

  const clearValidationTimer = useCallback(() => {
    if (validationTimerRef.current !== null) {
      clearTimeout(validationTimerRef.current)
      validationTimerRef.current = null
    }
  }, [])

  const clearCopiedResetTimer = useCallback(() => {
    if (copiedResetTimerRef.current !== null) {
      clearTimeout(copiedResetTimerRef.current)
      copiedResetTimerRef.current = null
    }
  }, [])

  const mergePreviewData = useCallback((rawPreviews?: Partial<Record<TestMediaKind, Partial<TemplatePreviewSample>>>) => {
    if (!rawPreviews || typeof rawPreviews !== 'object') return
    setPreviewSamples(prev => {
      const next: Record<TestMediaKind, TemplatePreviewSample> = {
        movie: { ...prev.movie },
        tv: { ...prev.tv },
      }
      for (const kind of ['movie', 'tv'] as const) {
        const incoming = rawPreviews[kind]
        if (!incoming || typeof incoming !== 'object') continue
        if (typeof incoming.sample_label === 'string' && incoming.sample_label.trim()) {
          next[kind].sample_label = incoming.sample_label.trim()
        }
        if (typeof incoming.image === 'string') {
          next[kind].image = incoming.image.trim()
        }
        if (typeof incoming.plain_title === 'string' && incoming.plain_title.trim()) {
          next[kind].plain_title = incoming.plain_title
        }
        if (typeof incoming.plain_text === 'string' && incoming.plain_text.trim()) {
          next[kind].plain_text = incoming.plain_text
        }
        if (typeof incoming.rich_html === 'string' && incoming.rich_html.trim()) {
          next[kind].rich_html = incoming.rich_html
        }
      }
      return next
    })
    setPreviewClockText(formatClockHHMM())
  }, [])

  // 调用后端权威语法校验并顺带拉取实时预览（单调递增 requestId 防止异步乱序回写）
  const validateTemplates = useCallback(
    async (options: { plain?: string; rich?: string; randomizeImage?: boolean } = {}) => {
      clearValidationTimer()
      if (!openRef.current || !templateType) return

      const requestId = ++validationRequestIdRef.current
      setValidationState('validating')
      if (options.randomizeImage) {
        setShufflingImage(true)
      }

      try {
        const payload: Record<string, unknown> = {
          template_type: templateType,
          plain_template: options.plain ?? plainRef.current,
          rich_html: options.rich ?? richRef.current,
        }
        if (options.randomizeImage) {
          payload.randomize_image = true
        }

        const result = (await api.post('system/notification/template/validate', payload)) as {
          success?: boolean
          data?: TemplateValidationResponseData
        }

        if (requestId !== validationRequestIdRef.current) return

        if (result?.success && result.data && typeof result.data === 'object') {
          const nextPlainErrors = Array.isArray(result.data.plain_errors) ? result.data.plain_errors : []
          const nextRichErrors = Array.isArray(result.data.rich_errors) ? result.data.rich_errors : []
          const nextWarnings = Array.isArray(result.data.warnings) ? result.data.warnings : []

          setPlainErrors(nextPlainErrors)
          setRichErrors(nextRichErrors)
          setValidationWarnings(nextWarnings)
          setValidationState(nextPlainErrors.length > 0 || nextRichErrors.length > 0 ? 'invalid' : 'valid')
          mergePreviewData(result.data.previews)
        } else {
          setPlainErrors([])
          setRichErrors([])
          setValidationWarnings([])
          setValidationState('unavailable')
        }
      } catch (error) {
        if (requestId !== validationRequestIdRef.current) return
        console.error(error)
        setPlainErrors([])
        setRichErrors([])
        setValidationWarnings([])
        setValidationState('unavailable')
      } finally {
        if (requestId === validationRequestIdRef.current) {
          setShufflingImage(false)
        }
      }
    },
    [clearValidationTimer, mergePreviewData, templateType],
  )

  const scheduleValidation = useCallback(
    (nextPlain?: string, nextRich?: string) => {
      if (!openRef.current || !templateType) return
      clearValidationTimer()
      validationTimerRef.current = setTimeout(() => {
        validationTimerRef.current = null
        void validateTemplates({ plain: nextPlain, rich: nextRich })
      }, VALIDATION_DEBOUNCE_MS)
    },
    [clearValidationTimer, templateType, validateTemplates],
  )

  // 打开弹窗或切换场景时拉取后端双模板（失败回退至父组件普通模板字典兜底）
  useEffect(() => {
    if (!open || !templateType) {
      clearValidationTimer()
      validationRequestIdRef.current += 1
      loadRequestIdRef.current += 1
      pendingCursorTargetRef.current = null
      setPreviewSelectionText('')
      return
    }

    const loadId = ++loadRequestIdRef.current
    setActiveTab('plain')
    setPreviewMediaKind('movie')
    setViewMode(isDesktop ? 'split' : 'source')
    setShowSyntaxHelp(false)
    setPreviewSelectionText('')
    setPlainErrors([])
    setRichErrors([])
    setValidationWarnings([])
    setValidationState('idle')
    setPreviewSamples({
      movie: createEmptyPreviewSample('movie'),
      tv: createEmptyPreviewSample('tv'),
    })
    setLoadingTemplate(true)

    void (async () => {
      let nextPlain = buildFallbackPlainTemplate(templateType, fallbackTemplates)
      let nextRich = ''
      let nextIsGenerated = false

      try {
        const res = (await api.get(`system/notification/template/${templateType}`)) as {
          success?: boolean
          data?: {
            template_type?: string
            plain_template?: string
            rich_html?: string
            rich_is_generated?: boolean
          }
        }
        if (loadId !== loadRequestIdRef.current) return
        if (res?.success && res.data && typeof res.data.plain_template === 'string') {
          nextPlain = res.data.plain_template || '{}'
          nextRich = typeof res.data.rich_html === 'string' ? res.data.rich_html : ''
          nextIsGenerated = Boolean(res.data.rich_is_generated)
        }
      } catch (error) {
        if (loadId !== loadRequestIdRef.current) return
        console.error(error)
      } finally {
        if (loadId === loadRequestIdRef.current) {
          setLoadingTemplate(false)
        }
      }

      if (loadId !== loadRequestIdRef.current) return
      plainRef.current = nextPlain
      richRef.current = nextRich
      generatedRichBaselineRef.current = nextIsGenerated ? normalizeLineEndings(nextRich) : ''
      setEditablePlain(nextPlain)
      setEditableRich(nextRich)
      setSavedPlainSnapshot(nextPlain)
      setSavedRichSnapshot(nextRich)
      setIsGeneratedRich(nextIsGenerated)
      setPlainChangedSinceTranspile(false)

      void validateTemplates({ plain: nextPlain, rich: nextRich })
    })()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, templateType])

  useEffect(() => {
    setPreviewImageFailed(false)
  }, [previewImageUrl])

  useEffect(() => {
    return () => {
      clearValidationTimer()
      clearCopiedResetTimer()
      validationRequestIdRef.current += 1
      loadRequestIdRef.current += 1
    }
  }, [clearCopiedResetTimer, clearValidationTimer])

  const applyCursorTargetToTextarea = useCallback((text: string, line: number, column?: number) => {
    const el = textareaRef.current
    if (!el) return
    const offsets = computeLineOffsets(text, line, column)
    el.focus()
    try {
      el.setSelectionRange(offsets.start, offsets.end)
      const targetScrollTop = Math.max(
        0,
        (offsets.line - 1) * CODE_LINE_HEIGHT_PX - Math.max(0, el.clientHeight / 3),
      )
      el.scrollTop = targetScrollTop
    } catch {
      // 忽略测试环境无布局高度
    }
  }, [])

  // 消费跨 Tab 或切回源码视图后的挂起跳行指令
  useEffect(() => {
    const target = pendingCursorTargetRef.current
    if (!target || !showSourcePane || target.target !== activeTab) return
    pendingCursorTargetRef.current = null
    const text = activeTab === 'plain' ? plainRef.current : richRef.current
    if (typeof requestAnimationFrame === 'function') {
      requestAnimationFrame(() => applyCursorTargetToTextarea(text, target.line, target.column))
    } else {
      applyCursorTargetToTextarea(text, target.line, target.column)
    }
  }, [activeTab, showSourcePane, applyCursorTargetToTextarea])

  const handlePlainChange = useCallback(
    (next: string) => {
      plainRef.current = next
      setEditablePlain(next)
      setPlainChangedSinceTranspile(true)
      scheduleValidation(next, richRef.current)
    },
    [scheduleValidation],
  )

  const handleRichChange = useCallback(
    (next: string) => {
      richRef.current = next
      setEditableRich(next)
      if (isGeneratedRich) {
        if (normalizeLineEndings(next) !== generatedRichBaselineRef.current) {
          setIsGeneratedRich(false)
          scheduleValidation(plainRef.current, next)
        }
      } else {
        scheduleValidation(plainRef.current, next)
      }
    },
    [isGeneratedRich, scheduleValidation],
  )

  // 按当前普通模板实时转译 Rich Message HTML 模板
  const transpileFromPlain = useCallback(
    async (silent = false) => {
      if (transpilingRich || !templateType) return
      setTranspilingRich(true)
      try {
        const result = (await api.post('system/notification/template/transpile', {
          template_type: templateType,
          plain_template: plainRef.current,
        })) as { success?: boolean; message?: string; data?: { rich_html?: string } }
        if (result?.success && typeof result.data?.rich_html === 'string') {
          const nextRich = result.data.rich_html
          richRef.current = nextRich
          generatedRichBaselineRef.current = normalizeLineEndings(nextRich)
          setEditableRich(nextRich)
          setIsGeneratedRich(true)
          setPlainChangedSinceTranspile(false)
          void validateTemplates({ plain: plainRef.current, rich: nextRich })
        } else if (!silent) {
          toast.error(result?.message || '按普通模板转译失败，请检查普通模板语法')
        }
      } catch (error) {
        if (!silent) {
          console.error(error)
          toast.error(error instanceof Error ? error.message : '按普通模板转译失败，请检查普通模板语法')
        }
      } finally {
        setTranspilingRich(false)
      }
    },
    [templateType, transpilingRich, validateTemplates],
  )

  const switchTab = async (tab: TemplateModeTab) => {
    setActiveTab(tab)
    setPreviewSelectionText('')
    if (tab === 'rich' && isGeneratedRich && plainChangedSinceTranspile) {
      await transpileFromPlain(false)
    }
  }

  const switchViewMode = (mode: EditorViewMode) => {
    setViewMode(mode)
    if (mode === 'source') {
      setPreviewSelectionText('')
      lastInteractionPaneRef.current = 'source'
    }
  }

  // 兼容安全上下文与局域网 HTTP 环境的一键复制
  const copyHelpSnippet = async (snippet: string) => {
    let copied = false
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(snippet)
        copied = true
      }
    } catch {
      copied = false
    }

    if (!copied && typeof document !== 'undefined') {
      const el = document.createElement('textarea')
      el.value = snippet
      el.setAttribute('readonly', '')
      el.style.position = 'fixed'
      el.style.opacity = '0'
      document.body.appendChild(el)
      el.select()
      try {
        copied = document.execCommand('copy')
      } catch {
        copied = false
      } finally {
        document.body.removeChild(el)
      }
    }

    if (copied) {
      setCopiedHelpSnippet(snippet)
      clearCopiedResetTimer()
      copiedResetTimerRef.current = setTimeout(() => {
        setCopiedHelpSnippet(null)
        copiedResetTimerRef.current = null
      }, 1400)
      toast.success(`已复制：${snippet}`)
    } else {
      toast.error('复制失败，请手动复制')
    }
  }

  const clearBrowserSelection = () => {
    try {
      window.getSelection?.()?.removeAllRanges?.()
    } catch {
      // 忽略无选区实现
    }
  }

  const updatePreviewSelection = () => {
    if (typeof window === 'undefined' || !previewContentRef.current) {
      setPreviewSelectionText('')
      return
    }
    const selection = window.getSelection?.()
    if (!selection || selection.isCollapsed) {
      setPreviewSelectionText('')
      return
    }
    const anchorNode = selection.anchorNode
    const focusNode = selection.focusNode
    if (
      anchorNode &&
      focusNode &&
      previewContentRef.current.contains(anchorNode) &&
      previewContentRef.current.contains(focusNode)
    ) {
      const text = selection.toString().trim()
      setPreviewSelectionText(text)
      if (text) {
        lastInteractionPaneRef.current = 'preview'
      }
      return
    }
    setPreviewSelectionText('')
  }

  const handlePreviewBodyClick = (event: React.MouseEvent<HTMLDivElement>) => {
    const target = event.target as HTMLElement | null
    const spoiler = target?.closest?.('tg-spoiler')
    if (spoiler) {
      spoiler.classList.toggle('is-revealed')
    }
  }

  // 顶部样式按钮：优先处理可视化预览区划选反套，常规场景直接对源码选区套用/Toggle 标签
  const handleFormatAction = (actionId: TemplateFormatActionId) => {
    if (activeTab === 'rich') {
      const selectedFromPreview = previewSelectionText.trim()
      const shouldTryPreviewApply =
        selectedFromPreview.length > 0 &&
        (effectiveViewMode === 'preview' || lastInteractionPaneRef.current === 'preview')

      if (shouldTryPreviewApply) {
        const outcome = applyPreviewSelectionFormat(richRef.current, selectedFromPreview, actionId)
        if (outcome.applied) {
          handleRichChange(outcome.nextText)
          setPreviewSelectionText('')
          clearBrowserSelection()
          return
        }
        if (outcome.reason === 'ambiguous') {
          toast.info('该片段在源码中出现多处，请在源码区选中目标位置后套用')
          return
        }
        if (outcome.reason === 'not_found') {
          toast.info('所选内容由动态表达式拼接，请在源码区选中对应变量后套用')
          return
        }
        if (outcome.reason === 'unsupported' && effectiveViewMode === 'preview') {
          toast.info('块级结构请在源码或分屏模式下插入')
          switchViewMode(isDesktop ? 'split' : 'source')
        }
      }
    }

    const wasPreviewOnly = effectiveViewMode === 'preview'
    if (wasPreviewOnly) {
      switchViewMode(isDesktop ? 'split' : 'source')
    }

    const currentVal = activeTab === 'plain' ? plainRef.current : richRef.current
    const onValueChange = activeTab === 'plain' ? handlePlainChange : handleRichChange

    if (!wasPreviewOnly && textareaRef.current) {
      applyTextareaFormatAction(textareaRef.current, currentVal, actionId, onValueChange)
      return
    }

    const transformed = transformTemplateSelection(currentVal, currentVal.length, currentVal.length, actionId)
    onValueChange(transformed.nextText)
  }

  const handleInsertVariable = (snippet: string) => {
    const wasPreviewOnly = effectiveViewMode === 'preview'
    if (wasPreviewOnly) {
      switchViewMode(isDesktop ? 'split' : 'source')
    }

    const currentVal = activeTab === 'plain' ? plainRef.current : richRef.current
    const onValueChange = activeTab === 'plain' ? handlePlainChange : handleRichChange

    if (!wasPreviewOnly && textareaRef.current) {
      insertTextareaSnippet(textareaRef.current, currentVal, snippet, onValueChange)
      return
    }

    onValueChange(`${currentVal}${snippet}`)
  }

  // 点击诊断条时跨 Tab 自动切回并精准定位到目标行
  const jumpToDiagnostic = async (item: TemplateDiagnosticItem | null) => {
    if (!item) return

    const needsViewSwitch = effectiveViewMode === 'preview'
    const needsTabSwitch = activeTab !== item.target

    if (needsViewSwitch || needsTabSwitch) {
      pendingCursorTargetRef.current = {
        target: item.target,
        line: item.line,
        column: item.column,
      }
      if (needsViewSwitch) {
        switchViewMode(isDesktop ? 'split' : 'source')
      }
      if (needsTabSwitch) {
        await switchTab(item.target)
      }
      return
    }

    const text = item.target === 'plain' ? plainRef.current : richRef.current
    applyCursorTargetToTextarea(text, item.line, item.column)
  }

  // 使用未保存草稿实时发送脱敏测试推送
  const sendTemplateTest = async (mediaKind: TestMediaKind) => {
    if (testingMediaKind || !templateType || isTestBlocked || isBusy) return
    setTestingMediaKind(mediaKind)
    try {
      const result = (await api.post('system/notification/template/test', {
        template_type: templateType,
        plain_template: plainRef.current,
        rich_html: richRef.current,
        media_kind: mediaKind,
        mode: activeTab,
      })) as { success?: boolean; message?: string }
      if (result?.success) {
        toast.success(result.message || '测试通知发送成功')
      } else {
        toast.error(result?.message || '测试通知发送失败')
      }
    } catch (error) {
      console.error(error)
      toast.error(error instanceof Error ? error.message : '测试通知发送失败')
    } finally {
      setTestingMediaKind(null)
    }
  }

  // 保存普通模板与 Rich Message 模板（自动转译未改版传 rich_html: "" 按跟随普通模板保存）
  const submitTemplate = async () => {
    if (isSaveBlocked || isBusy || !templateType) return
    setInternalSaving(true)
    try {
      const richPayload = isGeneratedRich ? '' : richRef.current
      const result = (await api.post(`system/notification/template/${templateType}`, {
        plain_template: plainRef.current,
        rich_html: richPayload,
      })) as { success?: boolean; message?: string; data?: { raw_template?: string } }
      if (result?.success === false) {
        toast.error(result.message || '模板保存失败！')
        return
      }
      toast.success(result?.message || '模板保存成功')
      setSavedPlainSnapshot(plainRef.current)
      setSavedRichSnapshot(richPayload)
      onSaved?.({
        templateType,
        plainTemplate: plainRef.current,
        richHtml: richPayload,
        rawTemplate: result?.data?.raw_template,
      })
      onOpenChange(false)
    } catch (error) {
      console.error(error)
      toast.error(error instanceof Error ? error.message : '模板保存失败！')
    } finally {
      setInternalSaving(false)
    }
  }

  const handleSourcePaneActivate = useCallback(() => {
    lastInteractionPaneRef.current = 'source'
    setPreviewSelectionText('')
  }, [])

  const isDirty = open && !loadingTemplate && (editablePlain !== savedPlainSnapshot || editableRich !== savedRichSnapshot)
  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty)

  return (
    <>
    <Dialog open={open} onOpenChange={next => (next ? onOpenChange(true) : confirmLeave(() => onOpenChange(false)))}>
      <DialogContent
        className={cn(
          'notification-template-editor-dialog max-h-[calc(100dvh-1.5rem)]',
          effectiveViewMode === 'split' ? 'max-w-[84rem]' : 'max-w-[60rem]',
        )}
      >
        {/* 顶部标题栏 */}
        <div className="template-editor-header">
          <div className="template-editor-header-badge" aria-hidden="true">
            <Code2 className="h-5 w-5" />
          </div>
          <div className="template-editor-header-copy">
            <DialogTitle>通知消息模板配置</DialogTitle>
            <DialogDescription className="truncate">
              {resolvedSubtitle}
              {sceneMeta.desc ? ` · ${sceneMeta.desc}` : ''}
            </DialogDescription>
          </div>
        </div>

        {/* 第一工具栏：普通模板 / Rich Message 切换 + 重新转译 + 语法与变量说明 */}
        <div className="template-editor-toolbar">
          <div className="mp-segmented" role="tablist" aria-label="模板类型切换">
            <button
              type="button"
              role="tab"
              className={cn('mp-segmented__btn', activeTab === 'plain' && 'is-active', hasPlainErrors && 'has-error')}
              aria-selected={activeTab === 'plain'}
              onClick={() => void switchTab('plain')}
            >
              <span>普通模板</span>
              {hasPlainErrors && (
                <span className="template-error-badge" aria-hidden="true">
                  {plainErrors.length}
                </span>
              )}
            </button>
            <button
              type="button"
              role="tab"
              className={cn('mp-segmented__btn', activeTab === 'rich' && 'is-active', hasRichErrors && 'has-error')}
              aria-selected={activeTab === 'rich'}
              onClick={() => void switchTab('rich')}
            >
              <span>Rich Message</span>
              {hasRichErrors ? (
                <span className="template-error-badge" aria-hidden="true">
                  {richErrors.length}
                </span>
              ) : hasCustomRichTemplate ? (
                <span className="template-rich-dot" aria-hidden="true" />
              ) : null}
            </button>
          </div>

          <div className="template-toolbar-actions">
            {activeTab === 'rich' && (
              <Button
                size="xs"
                variant="ghost"
                loading={transpilingRich}
                disabled={saving || internalSaving || loadingTemplate}
                onClick={() => void transpileFromPlain(false)}
              >
                {!transpilingRich && <RefreshCw className="h-3.5 w-3.5" />}
                按普通模板重新转译
              </Button>
            )}
            <Button
              size="xs"
              variant="ghost"
              className="text-[var(--accent-text)] hover:text-[var(--accent-text)] hover:bg-[var(--accent-soft)]"
              onClick={() => setShowSyntaxHelp(prev => !prev)}
            >
              {showSyntaxHelp ? <ChevronUp className="h-3.5 w-3.5" /> : <HelpCircle className="h-3.5 w-3.5" />}
              语法与变量说明
            </Button>
          </div>
        </div>

        {/* 第二格式化工具栏：MD 样式工具组 + 插入变量菜单 + 三态视图切换 */}
        <div className="template-format-bar" role="toolbar" aria-label="样式工具栏">
          <div className="template-format-groups">
            {activeTab === 'rich' ? (
              <>
                <div className="template-format-group">
                  {richInlineActions.map(action => (
                    <Tooltip key={action.id}>
                      <TooltipTrigger asChild>
                        <button
                          type="button"
                          className="template-format-btn"
                          aria-label={action.label}
                          onMouseDown={e => e.preventDefault()}
                          onClick={() => handleFormatAction(action.id)}
                        >
                          {renderActionIcon(action.id, 16)}
                        </button>
                      </TooltipTrigger>
                      <TooltipContent side="top">{getActionTooltip(action)}</TooltipContent>
                    </Tooltip>
                  ))}
                </div>
                <span className="template-format-divider" aria-hidden="true" />
                <div className="template-format-group">
                  {richBlockActions.map(action => (
                    <Tooltip key={action.id}>
                      <TooltipTrigger asChild>
                        <button
                          type="button"
                          className="template-format-btn"
                          aria-label={action.label}
                          onMouseDown={e => e.preventDefault()}
                          onClick={() => handleFormatAction(action.id)}
                        >
                          {renderActionIcon(action.id, 16)}
                        </button>
                      </TooltipTrigger>
                      <TooltipContent side="top">{getActionTooltip(action)}</TooltipContent>
                    </Tooltip>
                  ))}
                </div>
              </>
            ) : (
              <div className="template-format-group">
                {PLAIN_TOOLBAR_ACTIONS.map(action => (
                  <button
                    key={action.id}
                    type="button"
                    className="template-format-btn template-format-btn--labeled"
                    title={action.label}
                    aria-label={action.label}
                    onMouseDown={e => e.preventDefault()}
                    onClick={() => handleFormatAction(action.id)}
                  >
                    {renderActionIcon(action.id, 15)}
                    <span>{action.label}</span>
                  </button>
                ))}
              </div>
            )}

            {variableMenuItems.length > 0 && (
              <>
                <span className="template-format-divider" aria-hidden="true" />
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <button
                      type="button"
                      className="template-format-btn template-format-btn--labeled template-format-btn--var"
                      aria-label="插入变量"
                      onMouseDown={e => e.preventDefault()}
                    >
                      <Variable className="h-[15px] w-[15px]" />
                      <span>插入变量</span>
                      <ChevronDown className="h-3.5 w-3.5" />
                    </button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent
                    align="start"
                    className="min-w-[260px] max-h-[260px] overflow-y-auto"
                  >
                    {variableMenuItems.map(item => (
                      <DropdownMenuItem
                        key={item.name}
                        className="justify-between gap-3"
                        onSelect={() => handleInsertVariable(item.snippet)}
                      >
                        <span className="text-[12.5px] text-[var(--fg-primary)]">{item.label}</span>
                        <code className="rounded bg-[var(--tile-bg)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--fg-secondary)]">
                          {item.snippet}
                        </code>
                      </DropdownMenuItem>
                    ))}
                  </DropdownMenuContent>
                </DropdownMenu>
              </>
            )}
          </div>

          {/* 三态视图分段切换 */}
          <div className="mp-segmented" role="group" aria-label="视图切换">
            <button
              type="button"
              className={cn('mp-segmented__btn', effectiveViewMode === 'source' && 'is-active')}
              aria-pressed={effectiveViewMode === 'source'}
              onClick={() => switchViewMode('source')}
            >
              源码
            </button>
            {isDesktop && (
              <button
                type="button"
                className={cn('mp-segmented__btn', effectiveViewMode === 'split' && 'is-active')}
                aria-pressed={effectiveViewMode === 'split'}
                onClick={() => switchViewMode('split')}
              >
                分屏
              </button>
            )}
            <button
              type="button"
              className={cn('mp-segmented__btn', effectiveViewMode === 'preview' && 'is-active')}
              aria-pressed={effectiveViewMode === 'preview'}
              onClick={() => switchViewMode('preview')}
            >
              预览
            </button>
          </div>
        </div>

        {/* 可折叠语法与变量说明面板 */}
        {showSyntaxHelp && (
          <div className="template-editor-help">
            <p className="template-editor-help-desc">{currentHelpSummary}</p>
            <div className="template-editor-help-row">
              <span className="template-editor-help-label">{currentHelpSyntaxLabel}</span>
              <div className="template-editor-help-codes">
                {currentHelpSyntaxItems.map(item => {
                  const isCopied = copiedHelpSnippet === item
                  return (
                    <button
                      key={item}
                      type="button"
                      className={cn('template-help-chip', isCopied && 'is-copied')}
                      title={item}
                      onClick={() => void copyHelpSnippet(item)}
                    >
                      <code>{item}</code>
                      {isCopied ? (
                        <Check className="h-3 w-3 template-help-chip-icon" />
                      ) : (
                        <Copy className="h-3 w-3 template-help-chip-icon" />
                      )}
                    </button>
                  )
                })}
              </div>
            </div>
            {currentHelpVariableItems.length > 0 && (
              <div className="template-editor-help-row">
                <span className="template-editor-help-label">可用变量</span>
                <div className="template-editor-help-codes">
                  {currentHelpVariableItems.map(variable => {
                    const isCopied = copiedHelpSnippet === variable
                    return (
                      <button
                        key={variable}
                        type="button"
                        className={cn('template-help-chip', isCopied && 'is-copied')}
                        title={variable}
                        onClick={() => void copyHelpSnippet(variable)}
                      >
                        <code>{variable}</code>
                        {isCopied ? (
                          <Check className="h-3 w-3 template-help-chip-icon" />
                        ) : (
                          <Copy className="h-3 w-3 template-help-chip-icon" />
                        )}
                      </button>
                    )
                  })}
                </div>
              </div>
            )}
          </div>
        )}

        {/* 中间主工作区：左侧源码编辑 + 右侧可视化 Telegram 预览 */}
        <div className={cn('template-editor-body', `template-editor-body--${effectiveViewMode}`)}>
          {showSourcePane && (
            <div className="template-source-pane" onMouseDown={handleSourcePaneActivate}>
              {loadingTemplate ? (
                <div className="flex flex-1 items-center justify-center gap-2 text-xs text-[var(--fg-muted)]">
                  <Loader2 className="h-4 w-4 animate-spin text-[var(--accent-text)]" />
                  <span>正在加载模板配置…</span>
                </div>
              ) : (
                <CodeEditorWithGutter
                  key={`${templateType}-${activeTab}`}
                  value={activeTab === 'plain' ? editablePlain : editableRich}
                  mode={activeTab}
                  textareaRef={textareaRef}
                  errors={currentTabErrors}
                  warnings={currentTabWarnings}
                  onChange={activeTab === 'plain' ? handlePlainChange : handleRichChange}
                  onActivate={handleSourcePaneActivate}
                  onFormatShortcut={handleFormatAction}
                />
              )}
            </div>
          )}

          {showPreviewPane && (
            <div className="template-preview-pane" data-testid="template-preview-pane">
              <div className="template-preview-bar">
                <div className="template-preview-bar-left">
                  <div className="mp-segmented" role="group" aria-label="预览样例切换">
                    <button
                      type="button"
                      className={cn('mp-segmented__btn', previewMediaKind === 'movie' && 'is-active')}
                      aria-pressed={previewMediaKind === 'movie'}
                      onClick={() => setPreviewMediaKind('movie')}
                    >
                      电影
                    </button>
                    <button
                      type="button"
                      className={cn('mp-segmented__btn', previewMediaKind === 'tv' && 'is-active')}
                      aria-pressed={previewMediaKind === 'tv'}
                      onClick={() => setPreviewMediaKind('tv')}
                    >
                      剧集
                    </button>
                  </div>
                  <span className="template-preview-mode-label">
                    {activeTab === 'rich' ? 'Telegram Rich Message 预览' : '普通通知预览'}
                  </span>
                </div>

                <Tooltip>
                  <TooltipTrigger asChild>
                    <button
                      type="button"
                      className="template-format-btn"
                      aria-label="随机换图"
                      disabled={shufflingImage}
                      onClick={() => void validateTemplates({ randomizeImage: true })}
                    >
                      {shufflingImage ? (
                        <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--accent-text)]" />
                      ) : (
                        <ImageIcon className="h-4 w-4" />
                      )}
                    </button>
                  </TooltipTrigger>
                  <TooltipContent side="top">从 TMDB 缓存随机换一张海报</TooltipContent>
                </Tooltip>
              </div>

              {currentTabHasErrors && hasPreviewContent && (
                <div className="template-preview-stale-note">
                  <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
                  <span>当前语法有误，预览为上次有效结果</span>
                </div>
              )}

              <div className="template-preview-canvas">
                {hasPreviewContent ? (
                  <div className="tg-preview-bubble">
                    {showPreviewImage && (
                      <div className="tg-preview-cover">
                        <img
                          src={previewImageUrl}
                          alt={activePreviewSample.sample_label}
                          loading="lazy"
                          onError={() => setPreviewImageFailed(true)}
                        />
                      </div>
                    )}
                    <div
                      ref={previewContentRef}
                      className="tg-preview-content"
                      onMouseUp={updatePreviewSelection}
                      onKeyUp={updatePreviewSelection}
                      onClick={handlePreviewBodyClick}
                    >
                      {activeTab === 'rich' ? (
                        <div
                          className="tg-rich-html"
                          data-testid="template-preview-rich"
                          dangerouslySetInnerHTML={{ __html: sanitizedPreviewRichHtml }}
                        />
                      ) : (
                        <div className="tg-plain-message" data-testid="template-preview-plain">
                          {activePreviewSample.plain_title && (
                            <div className="tg-plain-title">{activePreviewSample.plain_title}</div>
                          )}
                          {activePreviewSample.plain_text && (
                            <div className="tg-plain-text">{activePreviewSample.plain_text}</div>
                          )}
                        </div>
                      )}
                      <span className="tg-preview-time" aria-hidden="true">
                        {previewClockText}
                      </span>
                    </div>
                  </div>
                ) : (
                  <div className="template-preview-empty">
                    <MessageSquareText className="h-6 w-6 opacity-60" />
                    <span>正在生成实时预览…</span>
                  </div>
                )}
              </div>

              {activeTab === 'rich' && previewSelectionText && (
                <div className="template-preview-selection-hint">
                  <TextCursorInput className="h-3.5 w-3.5 shrink-0" />
                  <span>已选中预览文本，点击上方样式按钮可直接套用到源码</span>
                </div>
              )}
            </div>
          )}
        </div>

        {/* 底部实时诊断状态条 */}
        {validationState !== 'idle' && (
          <div className="template-diagnostic-strip" role="status" aria-live="polite">
            {validationState === 'validating' ? (
              <div className="template-diagnostic-row">
                <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--accent-text)] template-diagnostic-spinner" />
                <span className="template-diagnostic-text">语法检测中…</span>
              </div>
            ) : primaryError ? (
              <button
                type="button"
                className="template-diagnostic-row template-diagnostic-row--error template-diagnostic-row--interactive"
                title={primaryErrorText}
                onClick={() => void jumpToDiagnostic(primaryError)}
              >
                <AlertCircle className="h-[15px] w-[15px] template-diagnostic-icon" />
                <span className="template-diagnostic-text">{primaryErrorText}</span>
                {allErrors.length > 1 && (
                  <span className="template-diagnostic-count">等 {allErrors.length} 处</span>
                )}
                <span className="template-diagnostic-jump">点击跳转</span>
              </button>
            ) : validationState === 'valid' && primaryWarning ? (
              <button
                type="button"
                className="template-diagnostic-row template-diagnostic-row--valid template-diagnostic-row--interactive"
                title={primaryWarningText}
                onClick={() => void jumpToDiagnostic(primaryWarning)}
              >
                <CheckCircle2 className="h-[15px] w-[15px] template-diagnostic-icon" />
                <span className="template-diagnostic-pass-label">语法检测通过</span>
                <span className="template-diagnostic-sep" aria-hidden="true">
                  ·
                </span>
                <span className="template-diagnostic-warning-text">{primaryWarningText}</span>
                {sortedWarnings.length > 1 && (
                  <span className="template-diagnostic-count">等 {sortedWarnings.length} 处</span>
                )}
              </button>
            ) : validationState === 'valid' ? (
              <div className="template-diagnostic-row template-diagnostic-row--valid">
                <CheckCircle2 className="h-[15px] w-[15px] template-diagnostic-icon" />
                <span className="template-diagnostic-text">语法检测通过</span>
              </div>
            ) : (
              <div className="template-diagnostic-row template-diagnostic-row--unavailable">
                <Info className="h-[15px] w-[15px] template-diagnostic-icon" />
                <span className="template-diagnostic-text">语法检测服务暂不可用，仍可继续编辑</span>
              </div>
            )}
          </div>
        )}

        {/* 底部操作栏：测试电影/剧集推送 + 取消/保存 */}
        <div className="template-editor-actions">
          <div className="template-test-actions">
            <Button
              size="sm"
              variant="secondary"
              loading={testingMediaKind === 'movie'}
              disabled={isTestBlocked || isBusy || (testingMediaKind !== null && testingMediaKind !== 'movie')}
              onClick={() => void sendTemplateTest('movie')}
            >
              {testingMediaKind !== 'movie' && <Film className="h-3.5 w-3.5" />}
              测试电影推送
            </Button>
            <Button
              size="sm"
              variant="secondary"
              loading={testingMediaKind === 'tv'}
              disabled={isTestBlocked || isBusy || (testingMediaKind !== null && testingMediaKind !== 'tv')}
              onClick={() => void sendTemplateTest('tv')}
            >
              {testingMediaKind !== 'tv' && <Tv className="h-3.5 w-3.5" />}
              测试剧集推送
            </Button>
          </div>

          <div className="template-submit-actions">
            <Button size="sm" variant="ghost" onClick={() => confirmLeave(() => onOpenChange(false))}>
              取消
            </Button>
            <Button
              size="sm"
              variant="primary"
              className="px-4"
              loading={saving || internalSaving}
              disabled={isSaveBlocked || isBusy}
              onClick={() => void submitTemplate()}
            >
              保存
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
    {guardDialog}
    </>
  )
}
