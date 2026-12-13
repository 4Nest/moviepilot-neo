import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowLeft,
  ArrowRight,
  Bookmark,
  Check,
  ChevronDown,
  ChevronRight,
  Code2,
  Eye,
  Film,
  Folder,
  MousePointerClick,
  Plus,
  RotateCcw,
  Tv,
  X,
} from 'lucide-react'
import {
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  Input,
  Label,
  Popover,
  PopoverContent,
  PopoverTrigger,
  SegmentedControl,
  Select,
  Textarea,
  cn,
} from '@/design-system'
import {
  exprBody,
  parseFormat,
  renderFormatPreview,
  replaceTokenField,
  serializeTokens,
  setTokenExpr,
  type RenameToken,
} from './renameFormatTokens'

import { DEFAULT_RENAME_FORMATS, type RenameMediaType } from './renameFormatDefaults'

export { DEFAULT_RENAME_FORMATS, type RenameMediaType }
type EditorMode = 'simple' | 'advanced'

const MODE_STORAGE_KEY = 'MP_RENAME_FORMAT_MODE'

interface FormatPreset {
  id: string
  title: string
  desc: string
  value: string
}

const PRESETS_MAP: Record<RenameMediaType, FormatPreset[]> = {
  movie: [
    {
      id: 'standard',
      title: '标准简洁',
      desc: '标题 + 年份 + TMDB ID + 分辨率',
      value: DEFAULT_RENAME_FORMATS.movie,
    },
    {
      id: 'library',
      title: '媒体库规范',
      desc: '带方括号分辨率标识，便于多版本聚合',
      value:
        '{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}{% if videoFormat %} - [{{videoFormat}}]{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}',
    },
    {
      id: 'collector',
      title: '收藏完整规格',
      desc: '保留来源、编码、色深、HDR/DV、音轨与制作组',
      value:
        '{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}{% if videoFormat or webSource or resourceType or videoCodec or videoBit or effect or audioCodec or customization or releaseGroup %} - {% endif %}{% if videoFormat %}[{{videoFormat}}]{% endif %}{% if webSource %}.{{webSource|replace(" ", ".")}}{% endif %}{% if resourceType %}.{{resourceType|replace(" ", ".")}}{% endif %}{% if videoCodec %}.{{videoCodec|replace(" ", ".")}}{% endif %}{% if videoBit %}.{{videoBit}}{% endif %}{% if effect %}.{{effect|replace(" ", ".")}}{% endif %}{% if audioCodec %}.{{audioCodec|replace(" ", ".")}}{% endif %}{% if customization %}.{{customization}}{% endif %}{% if releaseGroup %}-{{releaseGroup}}{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}',
    },
  ],
  tv: [
    {
      id: 'standard',
      title: '标准简洁',
      desc: 'Season 01 分季目录 + S01E01 + 分辨率',
      value: DEFAULT_RENAME_FORMATS.tv,
    },
    {
      id: 'library',
      title: '媒体库规范',
      desc: '带方括号分辨率与内容变体标识',
      value:
        '{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/Season {{(season|string).zfill(2)}}/{{title}} - {{season_episode}}{% if videoFormat %} - [{{videoFormat}}]{% endif %}{% if variant %} [{{variant}}]{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}',
    },
    {
      id: 'collector',
      title: '收藏完整规格',
      desc: '保留流媒体平台、来源、编码、HDR/DV、音轨与制作组',
      value:
        '{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/Season {{(season|string).zfill(2)}}/{{title}} - {{season_episode}}{% if videoFormat or variant or webSource or resourceType or videoCodec or videoBit or effect or audioCodec or customization or releaseGroup %} - {% endif %}{% if videoFormat %}[{{videoFormat}}]{% endif %}{% if videoFormat and variant %} {% endif %}{% if variant %}[{{variant}}]{% endif %}{% if webSource %}.{{webSource|replace(" ", ".")}}{% endif %}{% if resourceType %}.{{resourceType|replace(" ", ".")}}{% endif %}{% if videoCodec %}.{{videoCodec|replace(" ", ".")}}{% endif %}{% if videoBit %}.{{videoBit}}{% endif %}{% if effect %}.{{effect|replace(" ", ".")}}{% endif %}{% if audioCodec %}.{{audioCodec|replace(" ", ".")}}{% endif %}{% if customization %}.{{customization}}{% endif %}{% if releaseGroup %}-{{releaseGroup}}{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}',
    },
  ],
}

const FIELD_LABELS: Record<string, string> = {
  title: '标题',
  en_title: '英文标题',
  original_title: '原始标题',
  original_name: '原文件名',
  year: '年份',
  title_year: '标题(年份)',
  season: '季号',
  season_fmt: '季 Sxx',
  season_year: '季年份',
  episode: '集号',
  season_episode: '季集 SxxExx',
  episode_title: '单集名',
  episode_date: '播出日期',
  part: '分集 Part',
  videoFormat: '分辨率',
  effect: 'HDR/DV',
  videoCodec: '视频编码',
  videoBit: '色深',
  audioCodec: '音频编码',
  fps: '帧率',
  edition: '版本',
  releaseGroup: '制作组',
  resourceType: '来源品质',
  tmdbid: 'TMDB ID',
  imdbid: 'IMDB ID',
  doubanid: '豆瓣 ID',
  bangumiid: 'Bangumi ID',
  anilistid: 'AniList ID',
  fileExt: '扩展名',
  variant: '内容变体',
  customization: '自定义占位符',
  webSource: '流媒体平台',
}

const SAMPLE_DATA: Record<RenameMediaType, Record<string, string>> = {
  movie: {
    title: '沙丘2',
    en_title: 'Dune Part Two',
    original_title: 'Dune: Part Two',
    original_name: 'Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.H.265-FRDS',
    year: '2024',
    title_year: '沙丘2 (2024)',
    part: '',
    videoFormat: '2160p',
    effect: 'DV',
    videoCodec: 'H265',
    videoBit: '10bit',
    audioCodec: 'DDP5.1.Atmos',
    fps: '24fps',
    edition: 'WEB-DL',
    releaseGroup: 'FRDS',
    resourceType: 'WEB-DL',
    tmdbid: '693134',
    imdbid: 'tt15239678',
    doubanid: '35633650',
    fileExt: '.mkv',
    variant: '',
    customization: '',
    webSource: 'MA',
  },
  tv: {
    title: '葬送的芙莉莲',
    en_title: 'Sousou no Frieren',
    original_title: '葬送のフリーレン',
    original_name: 'Sousou.no.Frieren.S01E28.2023.1080p.WEB-DL.AAC2.0.H.264-ANi',
    year: '2023',
    title_year: '葬送的芙莉莲 (2023)',
    season: '01',
    season_fmt: 'S01',
    season_year: '2023',
    episode: '28',
    season_episode: 'S01E28',
    episode_title: '重逢时会难为情的',
    episode_date: '2024-03-22',
    part: '',
    videoFormat: '1080p',
    effect: '',
    videoCodec: 'H264',
    videoBit: '8bit',
    audioCodec: 'AAC2.0',
    fps: '24fps',
    edition: 'WEB-DL',
    releaseGroup: 'ANi',
    resourceType: 'WEB-DL',
    tmdbid: '209867',
    imdbid: 'tt22248376',
    doubanid: '36087474',
    bangumiid: '400602',
    anilistid: '154587',
    fileExt: '.mkv',
    variant: '',
    customization: '',
    webSource: 'CR',
  },
}

const QUICK_SYMBOLS: Array<{ label: string; value: string }> = [
  { label: '/', value: '/' },
  { label: ' - ', value: ' - ' },
  { label: '.', value: '.' },
  { label: '空格', value: ' ' },
  { label: '()', value: '()' },
  { label: '[]', value: '[]' },
]

function isPathSeparator(token: RenameToken): boolean {
  return token.type === 'text' && !token.cond && token.value === '/'
}

function tokenDisplayLabel(token: RenameToken): string {
  if (token.type === 'field') return FIELD_LABELS[token.value] || token.value
  if (token.type === 'raw') {
    return token.value.length > 26 ? `${token.value.slice(0, 24)}…` : token.value
  }
  if (token.value === ' ') return '␣'
  if (token.value === '/') return '/'
  return token.value
}

function condDisplayLabel(cond: string): string {
  if (FIELD_LABELS[cond]) return `有${FIELD_LABELS[cond]}`
  if (cond.includes(' or ')) return '有规格项'
  if (cond.includes(' and ')) return '同时存在'
  return '条件'
}

interface PathLevel {
  kind: 'folder' | 'file'
  groups: Array<{ cond?: string; items: Array<{ token: RenameToken; index: number }> }>
  separator?: { token: RenameToken; index: number }
}

function buildPathLevels(tokens: RenameToken[]): PathLevel[] {
  const levels: PathLevel[] = []
  let current: Array<{ token: RenameToken; index: number }> = []

  const pushLevel = (kind: 'folder' | 'file', sep?: { token: RenameToken; index: number }) => {
    const groups: PathLevel['groups'] = []
    for (const entry of current) {
      const last = groups[groups.length - 1]
      if (last && last.cond === entry.token.cond) {
        last.items.push(entry)
      } else {
        groups.push({ cond: entry.token.cond, items: [entry] })
      }
    }
    levels.push({ kind, groups, separator: sep })
    current = []
  }

  tokens.forEach((token, index) => {
    if (isPathSeparator(token)) {
      pushLevel('folder', { token, index })
    } else {
      current.push({ token, index })
    }
  })
  pushLevel('file')
  return levels
}

export interface RenameFormatEditorProps {
  mediaType: RenameMediaType
  onMediaTypeChange: (next: RenameMediaType) => void
  value: string
  onChange: (next: string) => void
  serverPreview?: {
    loading?: boolean
    error?: string
    name?: string
  }
}

/**
 * 可视化积木 + 源码双模重命名模板编辑器（参考旧版 RenameFormatEditor.vue，遵循炭黑中性美学）：
 * - 顶栏：电影/剧集分段 + 预设菜单 | 可视化/源码切换 + 重置默认
 * - 统一凹槽工作台：面包屑实时预览 + 目录层级可视化积木轨道（拖拽排序 / 点选编辑 / 条件组）或 Jinja2 源码框 + 单行字段与符号插入栏
 */
export function RenameFormatEditor({
  mediaType,
  onMediaTypeChange,
  value,
  onChange,
  serverPreview,
}: RenameFormatEditorProps) {
  const [mode, setMode] = useState<EditorMode>(() => {
    try {
      return window.localStorage?.getItem(MODE_STORAGE_KEY) === 'advanced' ? 'advanced' : 'simple'
    } catch {
      return 'simple'
    }
  })
  const [draggingIdx, setDraggingIdx] = useState<number | null>(null)
  const [editingIdx, setEditingIdx] = useState<number | null>(null)
  const [insertOptional, setInsertOptional] = useState(false)
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const manualHeightRef = useRef<number | null>(null)
  const lastAutoHeightRef = useRef<number>(180)

  const SOURCE_MIN_HEIGHT = 180
  const SOURCE_MAX_HEIGHT = 380

  const syncTextareaHeight = useCallback(() => {
    const el = textareaRef.current
    if (!el || mode !== 'advanced') return
    if (manualHeightRef.current !== null) return
    el.style.height = 'auto'
    const nextHeight = Math.min(Math.max(el.scrollHeight + 2, SOURCE_MIN_HEIGHT), SOURCE_MAX_HEIGHT)
    lastAutoHeightRef.current = nextHeight
    el.style.height = `${nextHeight}px`
  }, [mode])

  useLayoutEffect(() => {
    syncTextareaHeight()
  }, [syncTextareaHeight, value, mediaType])

  useEffect(() => {
    const el = textareaRef.current
    if (!el || mode !== 'advanced' || typeof ResizeObserver === 'undefined') return
    let lastWidth = el.clientWidth
    const observer = new ResizeObserver(() => {
      if (!textareaRef.current) return
      const w = textareaRef.current.clientWidth
      if (w !== lastWidth) {
        lastWidth = w
        manualHeightRef.current = null
        syncTextareaHeight()
      }
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [mode, syncTextareaHeight])

  const handleModeChange = (next: EditorMode) => {
    setMode(next)
    setEditingIdx(null)
    setDraggingIdx(null)
    manualHeightRef.current = null
    try {
      window.localStorage?.setItem(MODE_STORAGE_KEY, next)
    } catch {
      // 忽略存储异常
    }
  }

  useEffect(() => {
    setEditingIdx(null)
    setDraggingIdx(null)
    manualHeightRef.current = null
  }, [mediaType])

  const tokens = useMemo(() => parseFormat(value || ''), [value])
  const pathLevels = useMemo(() => buildPathLevels(tokens), [tokens])
  const presets = PRESETS_MAP[mediaType]

  const fieldGroups = useMemo(
    () => [
      {
        name: '基础信息',
        fields: [
          'title',
          'en_title',
          'year',
          'title_year',
          ...(mediaType === 'tv' ? ['season', 'season_fmt', 'episode', 'season_episode', 'episode_title'] : []),
          'part',
        ],
      },
      {
        name: '规格参数',
        fields: ['videoFormat', 'effect', 'videoCodec', 'videoBit', 'audioCodec', 'resourceType', 'webSource', 'releaseGroup'],
      },
      {
        name: '标识与扩展',
        fields: ['tmdbid', 'imdbid', 'doubanid', ...(mediaType === 'tv' ? ['bangumiid', 'variant'] : []), 'customization', 'fileExt'],
      },
    ],
    [mediaType],
  )

  const allFieldOptions = useMemo(
    () =>
      fieldGroups.flatMap(g => g.fields).map(key => ({
        value: key,
        label: `${FIELD_LABELS[key] || key} (${key})`,
      })),
    [fieldGroups],
  )

  const commitTokens = (nextTokens: RenameToken[]) => {
    onChange(serializeTokens(nextTokens))
  }

  const removeToken = (idx: number) => {
    const next = tokens.filter((_, i) => i !== idx)
    setEditingIdx(null)
    commitTokens(next)
  }

  const moveToken = (from: number, to: number) => {
    if (from === to || from < 0 || to < 0 || from >= tokens.length || to >= tokens.length) return
    const next = [...tokens]
    const [moved] = next.splice(from, 1)
    next.splice(to, 0, moved)
    commitTokens(next)
  }

  const insertField = (fieldKey: string) => {
    if (mode === 'advanced') {
      const snippet = insertOptional ? `{% if ${fieldKey} %} {{${fieldKey}}}{% endif %}` : `{{${fieldKey}}}`
      const el = textareaRef.current
      if (el) {
        const start = el.selectionStart ?? value.length
        const end = el.selectionEnd ?? value.length
        const next = value.slice(0, start) + snippet + value.slice(end)
        onChange(next)
        requestAnimationFrame(() => {
          el.focus()
          el.setSelectionRange(start + snippet.length, start + snippet.length)
        })
      } else {
        onChange(`${value}${snippet}`)
      }
      return
    }
    const next = [...tokens]
    const newToken: RenameToken = {
      type: 'field',
      value: fieldKey,
      cond: insertOptional ? fieldKey : undefined,
    }
    // 插到扩展名 {{fileExt}} 之前更符合直觉
    const extIdx = next.findIndex(t => t.type === 'field' && t.value === 'fileExt')
    if (extIdx >= 0 && fieldKey !== 'fileExt') {
      next.splice(extIdx, 0, newToken)
    } else {
      next.push(newToken)
    }
    commitTokens(next)
  }

  const insertSymbol = (sym: string) => {
    if (mode === 'advanced') {
      const el = textareaRef.current
      if (el) {
        const start = el.selectionStart ?? value.length
        const end = el.selectionEnd ?? value.length
        const next = value.slice(0, start) + sym + value.slice(end)
        onChange(next)
        requestAnimationFrame(() => {
          el.focus()
          el.setSelectionRange(start + sym.length, start + sym.length)
        })
      } else {
        onChange(`${value}${sym}`)
      }
      return
    }
    const next = [...tokens]
    const extIdx = next.findIndex(t => t.type === 'field' && t.value === 'fileExt')
    const token: RenameToken = { type: 'text', value: sym }
    if (extIdx >= 0 && sym !== '/') {
      next.splice(extIdx, 0, token)
    } else {
      next.push(token)
    }
    commitTokens(next)
  }

  // 本地即时预览 + 后端预览兜底
  const localPreview = useMemo(() => renderFormatPreview(value || '', SAMPLE_DATA[mediaType]).trim(), [value, mediaType])
  const previewText = serverPreview?.name?.trim() || localPreview
  const previewSegments = useMemo(
    () =>
      previewText
        .split('/')
        .map(s => s.trim())
        .filter(Boolean),
    [previewText],
  )

  return (
    <div className="space-y-3">
      {/* 工具栏：电影/剧集 + 预设 | 可视化/源码 + 重置 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 flex-wrap">
          <SegmentedControl
            size="sm"
            ariaLabel="模板媒体类型"
            value={mediaType}
            onValueChange={onMediaTypeChange}
            options={[
              { value: 'movie', label: '电影', icon: <Film className="h-3.5 w-3.5" /> },
              { value: 'tv', label: '剧集', icon: <Tv className="h-3.5 w-3.5" /> },
            ]}
          />

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="sm" variant="secondary">
                <Bookmark className="h-3.5 w-3.5" />
                <span>预设模板</span>
                <ChevronDown className="h-3 w-3 opacity-70" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="w-64">
              {presets.map(preset => {
                const active = value.trim() === preset.value.trim()
                return (
                  <DropdownMenuItem
                    key={preset.id}
                    onClick={() => {
                      manualHeightRef.current = null
                      onChange(preset.value)
                    }}
                    className="flex-col items-start gap-0.5 py-2"
                  >
                    <div className="w-full flex items-center justify-between gap-2">
                      <span className="font-medium text-[var(--fg-primary)]">{preset.title}</span>
                      {active && <Check className="h-3.5 w-3.5 text-[var(--accent-text)]" />}
                    </div>
                    <span className="text-[11px] text-[var(--fg-muted)]">{preset.desc}</span>
                  </DropdownMenuItem>
                )
              })}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>

        <div className="flex items-center gap-1.5">
          <SegmentedControl
            size="sm"
            ariaLabel="编辑器模式"
            value={mode}
            onValueChange={handleModeChange}
            options={[
              { value: 'simple', label: '可视化', icon: <MousePointerClick className="h-3.5 w-3.5" /> },
              { value: 'advanced', label: '源码', icon: <Code2 className="h-3.5 w-3.5" /> },
            ]}
          />
          <Button
            size="sm"
            variant="ghost"
            onClick={() => {
              manualHeightRef.current = null
              onChange(DEFAULT_RENAME_FORMATS[mediaType])
            }}
            title="恢复默认模板"
          >
            <RotateCcw className="h-3.5 w-3.5" />
            重置
          </Button>
        </div>
      </div>

      {/* 一体化凹槽编辑工作台：实时预览 + 轨道/源码 + 插入栏 */}
      <div className="mp-well overflow-hidden divide-y divide-[var(--mp-hairline)]">
        {/* 实时路径面包屑预览 */}
        <div className="px-3.5 py-2.5 flex items-center gap-2.5 text-xs overflow-x-auto mp-no-scrollbar">
          <span className="inline-flex items-center gap-1 text-[11px] text-[var(--fg-muted)] shrink-0">
            <Eye className="h-3.5 w-3.5" />
            预览
          </span>
          {serverPreview?.error ? (
            <span className="text-[var(--status-err)] font-mono text-[11.5px]">{serverPreview.error}</span>
          ) : previewSegments.length > 0 ? (
            <div className="flex items-center gap-1 min-w-0 font-mono text-[12px]">
              {previewSegments.map((seg, i) => {
                const isFile = i === previewSegments.length - 1
                return (
                  <React.Fragment key={`${seg}-${i}`}>
                    <span
                      className={cn(
                        'inline-flex items-center gap-1 px-1.5 py-0.5 rounded-md whitespace-nowrap',
                        isFile
                          ? 'bg-[var(--bg-surface)] text-[var(--fg-primary)] font-medium border border-[var(--border-hairline)]'
                          : 'text-[var(--fg-secondary)]',
                      )}
                    >
                      {isFile ? (
                        <Film className="h-3 w-3 text-[var(--accent-text)] shrink-0" />
                      ) : (
                        <Folder className="h-3 w-3 text-[var(--fg-muted)] shrink-0" />
                      )}
                      <span>{seg}</span>
                    </span>
                    {!isFile && <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />}
                  </React.Fragment>
                )
              })}
            </div>
          ) : (
            <span className="text-[var(--fg-muted)]">—</span>
          )}
        </div>

        {/* 主编辑区 */}
        {mode === 'simple' ? (
          <div className="p-3.5 space-y-2.5">
            {tokens.length === 0 ? (
              <div className="py-5 text-center text-xs text-[var(--fg-muted)]">点击下方「插入字段」构建模板</div>
            ) : (
              pathLevels.map((level, lIdx) => (
                <div
                  key={lIdx}
                  className="flex flex-col sm:flex-row sm:items-start gap-2 rounded-lg bg-[var(--bg-surface)]/55 px-3 py-2"
                >
                  <div className="inline-flex items-center gap-1.5 text-[11px] font-medium text-[var(--fg-muted)] w-16 shrink-0 pt-1">
                    {level.kind === 'file' ? (
                      <Film className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                    ) : (
                      <Folder className="h-3.5 w-3.5" />
                    )}
                    <span>{level.kind === 'file' ? '文件名' : `目录 ${lIdx + 1}`}</span>
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5 flex-1 min-w-0">
                    {level.groups.map((grp, gIdx) => (
                      <span
                        key={gIdx}
                        className={cn(
                          'inline-flex flex-wrap items-center gap-1',
                          grp.cond &&
                            'rounded-lg border border-dashed border-[var(--border-strong)] bg-[var(--surface-recessed)]/80 px-1.5 py-0.5',
                        )}
                      >
                        {grp.cond && (
                          <span className="text-[11px] text-[var(--fg-muted)] px-1 select-none">
                            {condDisplayLabel(grp.cond)}
                          </span>
                        )}
                        {grp.items.map(({ token, index }) => (
                          <Popover
                            key={index}
                            open={editingIdx === index}
                            onOpenChange={open => setEditingIdx(open ? index : null)}
                          >
                            <PopoverTrigger asChild>
                              <span
                                role="button"
                                tabIndex={0}
                                draggable
                                onKeyDown={e => {
                                  if (e.target !== e.currentTarget) return
                                  if (e.key === 'ArrowLeft' && index > 0) {
                                    e.preventDefault()
                                    moveToken(index, index - 1)
                                  } else if (e.key === 'ArrowRight' && index < tokens.length - 1) {
                                    e.preventDefault()
                                    moveToken(index, index + 1)
                                  } else if (e.key === 'Enter' || e.key === ' ') {
                                    e.preventDefault()
                                    setEditingIdx(prev => (prev === index ? null : index))
                                  }
                                }}
                                onDragStart={() => setDraggingIdx(index)}
                                onDragOver={e => e.preventDefault()}
                                onDrop={e => {
                                  e.preventDefault()
                                  if (draggingIdx !== null) moveToken(draggingIdx, index)
                                  setDraggingIdx(null)
                                }}
                                onDragEnd={() => setDraggingIdx(null)}
                                className={cn(
                                  'group inline-flex items-center gap-1 h-6.5 px-2 rounded-md text-[11.5px] cursor-grab active:cursor-grabbing select-none border transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/45',
                                  token.type === 'field'
                                    ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--accent-primary)]/25 font-medium'
                                    : token.type === 'raw'
                                      ? 'bg-[var(--status-warn-soft)] text-[var(--status-warn)] border-transparent font-mono'
                                      : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] border-transparent font-mono',
                                  editingIdx === index && 'ring-2 ring-[var(--accent-primary)]/40',
                                )}
                              >
                                <span>{tokenDisplayLabel(token)}</span>
                                <button
                                  type="button"
                                  aria-label="删除片段"
                                  onClick={e => {
                                    e.stopPropagation()
                                    removeToken(index)
                                  }}
                                  className="opacity-55 hover:opacity-100 rounded hover:bg-black/10 p-0.5 cursor-pointer"
                                >
                                  <X className="h-2.5 w-2.5" />
                                </button>
                              </span>
                            </PopoverTrigger>
                            <PopoverContent align="start" className="w-64 space-y-3">
                              {token.type === 'field' ? (
                                <>
                                  <div>
                                    <Label>字段</Label>
                                    <Select
                                      size="sm"
                                      value={token.value}
                                      onValueChange={nextKey => {
                                        const cloned = tokens.map(t => ({ ...t }))
                                        replaceTokenField(cloned, index, nextKey)
                                        commitTokens(cloned)
                                      }}
                                      options={allFieldOptions}
                                    />
                                  </div>
                                  <div>
                                    <Label>自定义表达式（可选）</Label>
                                    <Input
                                      value={exprBody(token)}
                                      onChange={e => {
                                        const cloned = tokens.map(t => ({ ...t }))
                                        setTokenExpr(cloned[index], e.target.value)
                                        commitTokens(cloned)
                                      }}
                                      placeholder={token.value}
                                      className="h-8 font-mono text-xs"
                                    />
                                  </div>
                                </>
                              ) : (
                                <div>
                                  <Label>{token.type === 'raw' ? '条件/模板语法片段（Jinja2）' : '固定文本'}</Label>
                                  <Input
                                    value={token.value}
                                    onChange={e => {
                                      const cloned = tokens.map(t => ({ ...t }))
                                      cloned[index] = { ...cloned[index], value: e.target.value }
                                      commitTokens(cloned)
                                    }}
                                    className="h-8 font-mono text-xs"
                                  />
                                </div>
                              )}
                              {token.type !== 'raw' && (
                                <div>
                                  <Label>可选显示条件（留空常显）</Label>
                                  <Input
                                    value={token.cond || ''}
                                    onChange={e => {
                                      const cloned = tokens.map(t => ({ ...t }))
                                      const c = e.target.value.trim()
                                      cloned[index] = { ...cloned[index], cond: c || undefined }
                                      commitTokens(cloned)
                                    }}
                                    placeholder={token.type === 'field' ? token.value : '例如 year'}
                                    className="h-8 font-mono text-xs"
                                  />
                                </div>
                              )}
                              {/* 触控/键盘顺序微调兜底（无需 HTML5 拖拽也可排序） */}
                              <div className="pt-2 border-t border-[var(--mp-hairline)] flex items-center justify-between gap-2">
                                <span className="text-[11px] text-[var(--fg-muted)]">调整位置</span>
                                <div className="flex items-center gap-1">
                                  <Button
                                    size="xs"
                                    variant="secondary"
                                    disabled={index === 0}
                                    aria-label="向左移动片段"
                                    onClick={() => {
                                      moveToken(index, index - 1)
                                      setEditingIdx(index - 1)
                                    }}
                                  >
                                    <ArrowLeft className="h-3 w-3" />
                                    前移
                                  </Button>
                                  <Button
                                    size="xs"
                                    variant="secondary"
                                    disabled={index >= tokens.length - 1}
                                    aria-label="向右移动片段"
                                    onClick={() => {
                                      moveToken(index, index + 1)
                                      setEditingIdx(index + 1)
                                    }}
                                  >
                                    后移
                                    <ArrowRight className="h-3 w-3" />
                                  </Button>
                                </div>
                              </div>
                            </PopoverContent>
                          </Popover>
                        ))}
                      </span>
                    ))}

                    {level.separator && (
                      <span className="inline-flex items-center gap-0.5 h-6.5 px-1.5 rounded-md bg-[var(--tile-bg)] text-[var(--fg-muted)] font-mono text-[11px]">
                        /
                        <button
                          type="button"
                          aria-label="删除目录分隔符"
                          onClick={() => removeToken(level.separator!.index)}
                          className="opacity-55 hover:opacity-100 p-0.5 cursor-pointer"
                        >
                          <X className="h-2.5 w-2.5" />
                        </button>
                      </span>
                    )}
                  </div>
                </div>
              ))
            )}
          </div>
        ) : (
          <div className="p-3.5">
            <Textarea
              ref={textareaRef}
              rows={8}
              value={value}
              onChange={e => onChange(e.target.value)}
              onPointerUp={e => {
                const currentH = e.currentTarget.offsetHeight
                if (Math.abs(currentH - lastAutoHeightRef.current) > 6) {
                  manualHeightRef.current = currentH
                }
              }}
              className="font-mono text-xs leading-[1.65] px-3 py-2.5 min-h-[180px] max-h-[380px] resize-y"
              placeholder="输入重命名模板（支持 {{title}} 等变量与 Jinja2 条件语法）..."
            />
          </div>
        )}

        {/* 底部紧凑单行插入栏 */}
        <div className="px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="xs" variant="tonal">
                  <Plus className="h-3 w-3" />
                  插入字段
                  <ChevronDown className="h-3 w-3" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start" className="w-56 max-h-72 overflow-y-auto">
                {fieldGroups.map((group, gi) => (
                  <React.Fragment key={group.name}>
                    {gi > 0 && <DropdownMenuSeparator />}
                    <div className="px-2.5 py-1 text-[11px] font-semibold text-[var(--fg-muted)]">
                      {group.name}
                    </div>
                    {group.fields.map(fk => (
                      <DropdownMenuItem
                        key={fk}
                        onClick={() => insertField(fk)}
                        className="justify-between"
                      >
                        <span>{FIELD_LABELS[fk] || fk}</span>
                        <span className="font-mono text-[11px] text-[var(--fg-muted)]">{fk}</span>
                      </DropdownMenuItem>
                    ))}
                  </React.Fragment>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>

            <span aria-hidden="true" className="h-4 w-px bg-[var(--border-subtle)] mx-0.5" />

            {QUICK_SYMBOLS.map(sym => (
              <button
                key={sym.label}
                type="button"
                onClick={() => insertSymbol(sym.value)}
                className="h-7 px-2 rounded-md bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)] text-[11px] font-mono text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
              >
                {sym.label}
              </button>
            ))}
          </div>

          <button
            type="button"
            role="switch"
            aria-checked={insertOptional}
            title="开启后，插入字段将自动包裹 {% if 字段 %}...{% endif %} 条件判断"
            onClick={() => setInsertOptional(v => !v)}
            className={cn(
              'inline-flex items-center gap-2 h-7 px-2.5 rounded-md text-[11.5px] font-medium transition-colors cursor-pointer select-none',
              insertOptional
                ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
            )}
          >
            <span
              aria-hidden="true"
              className={cn(
                'inline-flex items-center h-3.5 w-6 rounded-full p-0.5 transition-colors duration-150 shrink-0',
                insertOptional ? 'bg-[var(--accent-primary)]' : 'bg-[var(--mp-switch-off-bg)]',
              )}
            >
              <span
                className={cn(
                  'block h-2.5 w-2.5 rounded-full bg-white shadow-xs transition-transform duration-150',
                  insertOptional ? 'translate-x-2.5' : 'translate-x-0',
                )}
              />
            </span>
            <span>按可选条件插入</span>
          </button>
        </div>
      </div>
    </div>
  )
}
