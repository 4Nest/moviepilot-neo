import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  ArrowRight,
  BookText,
  Check,
  ChevronDown,
  ChevronRight,
  Clock,
  Cloud,
  Copy,
  Database,
  Film,
  FlaskConical,
  FolderOutput,
  HelpCircle,
  LayoutGrid,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  ScanText,
  ScrollText,
  Search,
  ShieldCheck,
  Sparkles,
  Tag,
  Trash2,
  Tv,
  Wifi,
} from 'lucide-react'
import {
  Badge,
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  Label,
  Popover,
  PopoverContent,
  PopoverTrigger,
  Select,
  Skeleton,
  StatusDot,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Textarea,
  Well,
  cn,
  formatBytes,
  formatDuration,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { MediaItem, ParsedMetaInfo } from '@/lib/api/types'
import { extractRuleProfiles } from '@/features/search/SearchSiteDialog'
import { useUIStore } from '@/stores/uiStore'
import { CacheManagerModal, ModuleHealthCheckPanel, NetTestModal } from './NetTestAndCacheModals'

export type ActiveShortcutModal =
  | null
  | 'recognize'
  | 'words'
  | 'ruletest'
  | 'scheduler'
  | 'health'
  | 'health:modules'
  | 'nettest'
  | 'cache'

interface RecognizeResponse {
  success?: boolean
  meta_info?: ParsedMetaInfo & {
    org_string?: string
    original_name?: string
    cn_name?: string
    en_name?: string
    episode_list?: number[]
    dynamic_range?: string
    dv_profile?: string
    overall_confidence?: number
    source_engine?: string
    edition?: string
    subtitle_tags?: string[]
    audio_tags?: string[]
    apply_words?: string[]
    customization?: string
  }
  media_info?: MediaItem | null
  data?: {
    meta_info?: RecognizeResponse['meta_info']
    media_info?: MediaItem | null
  }
}

interface TransferNamePreviewResponse {
  success?: boolean
  message?: string
  data?: {
    filename?: string
    name?: string
  }
}

function parseSavableCustomWordLines(raw: string): string[] {
  return raw
    .split(/\r?\n/)
    .map(l => l.trim())
    .filter(l => l.length > 0 && l.toLowerCase() !== '@global')
}

async function copyTextToClipboard(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // fallback below
  }
  try {
    const el = document.createElement('textarea')
    el.value = text
    el.style.position = 'fixed'
    el.style.opacity = '0'
    document.body.appendChild(el)
    el.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(el)
    return ok
  } catch {
    return false
  }
}

/**
 * 名称识别弹窗（桌面双栏 max-w-[65rem]）：
 * - 左栏：标题、副标题、文件路径模式、临时自定义识别词（支持 @global）、追加到全局词表、打开词表
 * - 右栏：Hero 卡片（跳转 /media/...）、识别前后对比 & 命中识别词 apply_words、NeoLex v2 dialect/confidence/dv_profile、整理命名路径预览（一键复制）
 */
function RecognizeModal({
  open,
  onOpenChange,
  onOpenWords,
}: {
  open: boolean
  onOpenChange: (v: boolean) => void
  onOpenWords?: () => void
}) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [title, setTitle] = useState('')
  const [subtitle, setSubtitle] = useState('')
  const [customWords, setCustomWords] = useState('@global')
  const [isFile, setIsFile] = useState(false)
  const [result, setResult] = useState<RecognizeResponse | null>(null)
  const [previewPath, setPreviewPath] = useState<string>('')
  const [previewLoading, setPreviewLoading] = useState(false)
  const [previewCopied, setPreviewCopied] = useState(false)

  const savableWords = useMemo(() => parseSavableCustomWordLines(customWords), [customWords])

  const recognizeMut = useMutation({
    mutationFn: async () => {
      const cleanTitle = title.trim()
      const cleanSubtitle = subtitle.trim()
      const cleanWords = customWords.trim()
      const data = await api.get<RecognizeResponse>('media/recognize', {
        title: cleanTitle,
        subtitle: cleanSubtitle || undefined,
        custom_words: cleanWords || undefined,
        isfile: isFile ? 'true' : undefined,
      })
      return { data, cleanTitle, cleanSubtitle }
    },
    onSuccess: async ({ data, cleanTitle, cleanSubtitle }) => {
      setResult(data)
      setPreviewPath('')
      const mInfo = data?.media_info || data?.data?.media_info
      const metaInfo = data?.meta_info || data?.data?.meta_info
      const filetype = mInfo?.type || metaInfo?.type
      const tmdbid = mInfo?.tmdb_id
      setPreviewLoading(true)
      try {
        const prev = await api.get<TransferNamePreviewResponse>('transfer/name', {
          filename: cleanTitle,
          subtitle: cleanSubtitle || undefined,
          filetype: filetype || undefined,
          tmdbid: tmdbid ? String(tmdbid) : undefined,
        })
        if (prev?.data?.name) {
          setPreviewPath(prev.data.name)
        }
      } catch {
        // 整理预览失败不阻断识别结果展示
      } finally {
        setPreviewLoading(false)
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '名称识别失败'),
  })

  const appendGlobalWordsMut = useMutation({
    mutationFn: async () => {
      if (savableWords.length === 0) return { status: 'empty' as const }
      const existingRes = await api.get<{ success?: boolean; data?: { value?: unknown } }>(
        'system/setting/CustomIdentifiers',
      )
      if (existingRes?.success === false) {
        throw new Error('读取全局识别词失败')
      }
      const rawExisting = existingRes?.data?.value
      const existingLines = Array.isArray(rawExisting)
        ? rawExisting.map(v => String(v ?? '').trim()).filter(Boolean)
        : typeof rawExisting === 'string'
          ? rawExisting
              .split(/\r?\n/)
              .map(s => s.trim())
              .filter(Boolean)
          : []
      const toAppend = savableWords.filter(line => !existingLines.includes(line))
      if (toAppend.length === 0) return { status: 'unchanged' as const }
      await api.post('system/setting/CustomIdentifiers', [...existingLines, ...toAppend])
      return { status: 'saved' as const, count: toAppend.length }
    },
    onSuccess: res => {
      if (res.status === 'unchanged') {
        toast.info('输入的识别词已存在于全局词表中')
      } else if (res.status === 'saved') {
        toast.success(`已追加 ${res.count} 条识别词至全局词表`)
        void queryClient.invalidateQueries({ queryKey: ['system', 'setting', 'CustomIdentifiers'] })
      }
    },
    onError: err => toast.error(err instanceof Error ? err.message : '追加全局词表失败'),
  })

  const meta = result?.meta_info || result?.data?.meta_info
  const media = result?.media_info || result?.data?.media_info
  const appliedWords = Array.isArray(meta?.apply_words) ? meta.apply_words.filter(Boolean) : []

  const seasonEpisodeText = (() => {
    if (!meta) return ''
    if (meta.season_episode) return meta.season_episode
    const parts: string[] = []
    if (meta.begin_season !== undefined && meta.begin_season !== null) {
      parts.push(`S${String(meta.begin_season).padStart(2, '0')}`)
    }
    if (meta.begin_episode !== undefined && meta.begin_episode !== null) {
      const end =
        meta.end_episode && meta.end_episode > meta.begin_episode
          ? `-E${String(meta.end_episode).padStart(2, '0')}`
          : ''
      parts.push(`E${String(meta.begin_episode).padStart(2, '0')}${end}`)
    }
    return parts.join('')
  })()

  const openDetail = () => {
    if (!media) return
    const routeId = media.tmdb_id
      ? `tmdb:${media.tmdb_id}`
      : media.douban_id
        ? `douban:${media.douban_id}`
        : media.bangumi_id
          ? `bangumi:${media.bangumi_id}`
          : encodeURIComponent(media.title || '')
    onOpenChange(false)
    navigate(`/media/${encodeURIComponent(routeId)}?type=${encodeURIComponent(media.type || '电影')}`)
  }

  const handleCopyPreview = async () => {
    if (!previewPath) return
    const ok = await copyTextToClipboard(previewPath)
    if (ok) {
      setPreviewCopied(true)
      toast.success('整理路径已复制')
      window.setTimeout(() => setPreviewCopied(false), 1800)
    } else {
      toast.error('复制失败')
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-[65rem]">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <ScanText className="h-4 w-4 text-[var(--accent-primary)]" />
            名称识别
          </DialogTitle>
          <DialogDescription>输入标题或文件名并可叠加临时识别词，实时查看 NeoLex v2 解析与整理路径预览</DialogDescription>
        </DialogHeader>
        <DialogBody className="p-0 overflow-hidden">
          <div className="grid grid-cols-1 lg:grid-cols-12 divide-y lg:divide-y-0 lg:divide-x divide-[var(--border-subtle)] max-h-[72vh] overflow-y-auto lg:overflow-hidden">
            {/* 左栏：输入与临时识别词 */}
            <form
              onSubmit={e => {
                e.preventDefault()
                if (!title.trim()) {
                  toast.warning('请输入要识别的标题或文件名')
                  return
                }
                recognizeMut.mutate()
              }}
              className="lg:col-span-5 p-5 space-y-3.5 lg:overflow-y-auto"
            >
              <div>
                <Label htmlFor="recognize-title">标题 / 文件名</Label>
                <Textarea
                  id="recognize-title"
                  rows={2}
                  value={title}
                  onChange={e => setTitle(e.target.value)}
                  placeholder="例如：[ANi] 葬送的芙莉莲 - 01 [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4"
                />
              </div>

              <div>
                <Label htmlFor="recognize-subtitle">副标题（可选）</Label>
                <Input
                  id="recognize-subtitle"
                  value={subtitle}
                  onChange={e => setSubtitle(e.target.value)}
                  placeholder="种子站副标题或目录备注"
                />
              </div>

              <div>
                <div className="flex items-center justify-between gap-2 mb-1">
                  <Label htmlFor="recognize-custom-words" className="mb-0">
                    临时自定义识别词
                  </Label>
                  {onOpenWords && (
                    <button
                      type="button"
                      onClick={onOpenWords}
                      className="text-[11.5px] font-medium text-[var(--accent-primary)] hover:underline inline-flex items-center gap-1 cursor-pointer"
                    >
                      <BookText className="h-3 w-3" />
                      <span>打开词表</span>
                    </button>
                  )}
                </div>
                <Textarea
                  id="recognize-custom-words"
                  rows={4}
                  value={customWords}
                  onChange={e => setCustomWords(e.target.value)}
                  placeholder={'每行一条，仅本次试跑生效\n保留 @global 引用全局词表'}
                  className="font-mono text-xs leading-5"
                />
                <p className="mt-1 text-[11px] text-[var(--fg-muted)]">
                  支持 <code className="font-mono">@global</code> 引用全局词表，临时试跑不会修改系统配置。
                </p>
              </div>

              <div className="flex items-center justify-between gap-2 pt-0.5">
                <label className="inline-flex items-center gap-2 text-xs text-[var(--fg-secondary)] cursor-pointer">
                  <Switch checked={isFile} onCheckedChange={setIsFile} />
                  <span>按文件路径模式识别</span>
                </label>
              </div>

              <div className="flex items-center justify-between gap-2 pt-2 border-t border-[var(--mp-hairline)] flex-wrap">
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  disabled={savableWords.length === 0}
                  loading={appendGlobalWordsMut.isPending}
                  onClick={() => appendGlobalWordsMut.mutate()}
                >
                  <Plus className="h-3.5 w-3.5" />
                  追加到全局词表
                </Button>
                <Button type="submit" variant="primary" size="sm" loading={recognizeMut.isPending}>
                  <Search className="h-3.5 w-3.5" />
                  开始识别
                </Button>
              </div>
            </form>

            {/* 右栏：Hero 卡片 + 识别前后对比 + 整理路径预览 */}
            <div className="lg:col-span-7 p-5 space-y-3.5 lg:overflow-y-auto bg-[var(--surface-recessed)]/45">
              {!meta ? (
                <div className="h-full min-h-[260px] flex flex-col items-center justify-center text-center gap-2 text-xs text-[var(--fg-muted)]">
                  <ScanText className="h-8 w-8 opacity-45" />
                  <p>在左侧输入标题后点击「开始识别」查看解析详情与重命名预览</p>
                </div>
              ) : (
                <>
                  {/* 1. 媒体匹配 Hero 卡片 */}
                  {media && (
                    <Well
                      padding="none"
                      interactive
                      onClick={openDetail}
                      className="overflow-hidden relative cursor-pointer"
                    >
                      {media.backdrop_path && (
                        <div className="pointer-events-none absolute inset-0 opacity-20">
                          <img src={media.backdrop_path} alt="" className="w-full h-full object-cover" />
                          <div className="absolute inset-0 bg-gradient-to-r from-[var(--bg-surface)] via-[var(--bg-surface)]/80 to-transparent" />
                        </div>
                      )}
                      <div className="relative p-3.5 flex items-center gap-3.5">
                        <div className="w-[54px] h-[80px] rounded-[8px] overflow-hidden bg-[var(--bg-elevated)] border border-[var(--border-hairline)] shrink-0 flex items-center justify-center">
                          {media.poster_path ? (
                            <img src={media.poster_path} alt={media.title || ''} className="w-full h-full object-cover" />
                          ) : media.type === '电视剧' ? (
                            <Tv className="h-5 w-5 text-[var(--fg-muted)]" />
                          ) : (
                            <Film className="h-5 w-5 text-[var(--fg-muted)]" />
                          )}
                        </div>
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center gap-2 flex-wrap">
                            <span className="text-[15px] font-bold text-[var(--fg-primary)] truncate">
                              {media.title}
                            </span>
                            {media.year && (
                              <span className="text-xs text-[var(--fg-muted)] tabular-nums">({media.year})</span>
                            )}
                            {media.tmdb_id && <Badge tone="accent">TMDB #{media.tmdb_id}</Badge>}
                            {media.category && <Badge tone="neutral">{media.category}</Badge>}
                          </div>
                          {media.overview && (
                            <p className="mt-1 text-xs text-[var(--fg-secondary)] line-clamp-2 leading-5">
                              {media.overview}
                            </p>
                          )}
                        </div>
                        <Button size="xs" variant="secondary" type="button" className="shrink-0">
                          详情
                          <ArrowRight className="h-3 w-3" />
                        </Button>
                      </div>
                    </Well>
                  )}

                  {/* 2. NeoLex v2 词法解析与保留字段 */}
                  <Well padding="sm" className="space-y-2.5">
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <span className="text-[14px] font-semibold text-[var(--fg-primary)]">
                          {meta.title || meta.cn_name || meta.en_name || '未提取片名'}
                        </span>
                        {meta.year && <Badge tone="neutral">{meta.year}</Badge>}
                        {meta.type && <Badge tone="accent">{meta.type}</Badge>}
                        {seasonEpisodeText && <Badge tone="ok">{seasonEpisodeText}</Badge>}
                        {meta.content_variant && <Badge tone="warn">变体: {meta.content_variant}</Badge>}
                      </div>
                      <div className="flex items-center gap-2 text-[11px] font-mono text-[var(--fg-muted)] tabular-nums">
                        {meta.dialect && <Badge tone="neutral">方言:{meta.dialect}</Badge>}
                        {typeof meta.overall_confidence === 'number' && meta.overall_confidence > 0 && (
                          <Badge tone="ok">置信 {(meta.overall_confidence * 100).toFixed(0)}%</Badge>
                        )}
                        {meta.dv_profile && <Badge tone="accent">{meta.dv_profile}</Badge>}
                      </div>
                    </div>

                    <div className="flex flex-wrap gap-1.5">
                      {[
                        meta.resource_pix,
                        meta.resource_type,
                        meta.web_source,
                        meta.edition,
                        meta.video_encode,
                        meta.audio_encode,
                        meta.dynamic_range || meta.resource_effect,
                        meta.dv_profile,
                        meta.resource_team || meta.release_group,
                        meta.customization ? `占位:${meta.customization}` : undefined,
                        ...(meta.subtitle_tags || []),
                        ...(meta.audio_tags || []),
                      ]
                        .filter(Boolean)
                        .map((tag, i) => (
                          <span
                            key={`${tag}-${i}`}
                            className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[11px] text-[var(--fg-secondary)]"
                          >
                            {tag}
                          </span>
                        ))}
                    </div>
                  </Well>

                  {/* 3. 识别前后对比与命中识别词 */}
                  <Well padding="sm" className="space-y-2 text-xs">
                    <div className="font-semibold text-[var(--fg-primary)] flex items-center gap-1.5">
                      <Tag className="h-3.5 w-3.5 text-[var(--accent-primary)]" />
                      <span>识别前后对比</span>
                    </div>
                    <div className="space-y-1.5 font-mono text-[11.5px]">
                      <div className="flex items-start gap-2">
                        <span className="text-[var(--fg-muted)] shrink-0 w-14">原始输入</span>
                        <span className="text-[var(--fg-secondary)] break-all">{title.trim()}</span>
                      </div>
                      <div className="flex items-start gap-2">
                        <span className="text-[var(--fg-muted)] shrink-0 w-14">清洗结果</span>
                        <span className="text-[var(--fg-primary)] break-all">
                          {meta.org_string || meta.title || '—'}
                        </span>
                      </div>
                    </div>
                    {appliedWords.length > 0 && (
                      <div className="pt-2 border-t border-[var(--mp-hairline)] space-y-1">
                        <div className="text-[11px] text-[var(--fg-muted)]">命中识别词 ({appliedWords.length})</div>
                        <div className="flex flex-wrap gap-1.5">
                          {appliedWords.map((w, idx) => (
                            <span
                              key={`${w}-${idx}`}
                              className="inline-flex items-center px-2 py-0.5 rounded-[5px] bg-[var(--accent-soft)] text-[var(--accent-primary)] font-mono text-[11px]"
                            >
                              {w}
                            </span>
                          ))}
                        </div>
                      </div>
                    )}
                  </Well>

                  {/* 4. 整理命名路径预览（一键复制） */}
                  <Well padding="sm" className="space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <div className="text-xs font-semibold text-[var(--fg-primary)] flex items-center gap-1.5">
                        <FolderOutput className="h-3.5 w-3.5 text-[var(--status-ok)]" />
                        <span>整理路径预览</span>
                      </div>
                      {previewPath && (
                        <Button size="xs" variant="ghost" type="button" onClick={() => void handleCopyPreview()}>
                          {previewCopied ? <Check className="h-3 w-3 text-[var(--status-ok)]" /> : <Copy className="h-3 w-3" />}
                          <span>{previewCopied ? '已复制' : '复制路径'}</span>
                        </Button>
                      )}
                    </div>
                    {previewLoading ? (
                      <Skeleton className="h-8 w-full" />
                    ) : previewPath ? (
                      <div className="rounded-[7px] bg-[var(--bg-surface)] border border-[var(--border-subtle)] px-2.5 py-2 font-mono text-[11.5px] text-[var(--fg-primary)] break-all">
                        {previewPath}
                      </div>
                    ) : (
                      <div className="text-[11.5px] text-[var(--fg-muted)]">暂无可用的重命名路径预览</div>
                    )}
                  </Well>
                </>
              )}
            </div>
          </div>
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

/* ==================== 自定义词表（6 大分区） ==================== */

const TEXT_WORD_TABS = [
  {
    key: 'CustomIdentifiers',
    label: '自定义识别词',
    shortLabel: '识别词',
    placeholder: '每行一条，支持：\n屏蔽词\n被替换词 => 替换词\n前定位词 <> 后定位词 >> 集偏移量',
    hint: '按行保存，支持屏蔽词、替换词与集数偏移规则，保存后热更新 NeoLex v2。',
  },
  {
    key: 'CustomReleaseGroups',
    label: '自定义制作组',
    shortLabel: '制作组',
    placeholder: '每行一个制作组/字幕组名称，例如：\nLoliHouse\nANi\nVCB-Studio',
    hint: '补充高优先级官组与字幕组白名单，支持正则匹配。',
  },
  {
    key: 'Customization',
    label: '自定义占位符',
    shortLabel: '占位符',
    placeholder: '每行一条匹配词，命中后注入重命名模板 {{customization}} 变量',
    hint: '命中的自定义标记可直接在重命名模板中通过 {{customization}} 引用。',
  },
  {
    key: 'ContentVariantRules',
    label: '内容变体规则',
    shortLabel: '变体规则',
    placeholder: '每行一条变体匹配规则（如 Plus/Pure/Special 正则）',
    hint: '区分衍生内容与正片，避免国综加更/纯享/花絮误认正片集数。',
  },
  {
    key: 'TransferExcludeWords',
    label: '整理屏蔽词',
    shortLabel: '整理屏蔽',
    placeholder: '每行一条关键字或正则，命中则跳过自动整理入库，例如：\nSample\nNCOP',
    hint: '整理阶段忽略命中的预告片、样片或特典文件。',
  },
] as const

type TextWordKey = (typeof TEXT_WORD_TABS)[number]['key']
type WordSectionKey = TextWordKey | 'WordsSyncSources'

interface WordsSyncSourceItem {
  url: string
  enabled: boolean
  interval_days: number
  tables: string[]
}

const SYNC_TABLE_LABELS: Array<{ id: string; label: string }> = [
  { id: 'identifiers', label: '识别词' },
  { id: 'releaseGroups', label: '制作组' },
  { id: 'customization', label: '占位符' },
  { id: 'excludeWords', label: '整理屏蔽' },
]

function serializeSettingToLines(val: unknown): string {
  if (Array.isArray(val)) return val.map(v => String(v ?? '')).join('\n')
  if (typeof val === 'string') return val
  if (val && typeof val === 'object') return JSON.stringify(val, null, 2)
  return ''
}

function countNonEmptyLines(text: string): number {
  return text
    .split(/\r?\n/)
    .map(s => s.trim())
    .filter(Boolean).length
}

function normalizeSyncSources(val: unknown): WordsSyncSourceItem[] {
  if (!Array.isArray(val)) return []
  return val
    .filter(item => item && typeof item === 'object')
    .map(item => {
      const obj = item as Record<string, unknown>
      return {
        url: typeof obj.url === 'string' ? obj.url : '',
        enabled: obj.enabled !== false,
        interval_days: typeof obj.interval_days === 'number' && obj.interval_days > 0 ? obj.interval_days : 7,
        tables: Array.isArray(obj.tables)
          ? obj.tables.map(t => String(t)).filter(Boolean)
          : SYNC_TABLE_LABELS.map(t => t.id),
      }
    })
}

/**
 * 自定义词表弹窗（完整 6 大分区 + 条数统计 + 未保存脏标 + 可折叠识别词语法指南）
 */
function CustomWordsModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient()
  const [activeKey, setActiveKey] = useState<WordSectionKey>('CustomIdentifiers')
  const [syntaxHelpOpen, setSyntaxHelpOpen] = useState(false)
  const [drafts, setDrafts] = useState<Record<TextWordKey, string>>({
    CustomIdentifiers: '',
    CustomReleaseGroups: '',
    Customization: '',
    ContentVariantRules: '',
    TransferExcludeWords: '',
  })
  const [savedSnapshots, setSavedSnapshots] = useState<Record<TextWordKey, string>>({
    CustomIdentifiers: '',
    CustomReleaseGroups: '',
    Customization: '',
    ContentVariantRules: '',
    TransferExcludeWords: '',
  })
  const [syncSources, setSyncSources] = useState<WordsSyncSourceItem[]>([])
  const [savedSyncJson, setSavedSyncJson] = useState('[]')
  const [loadingAll, setLoadingAll] = useState(false)

  useEffect(() => {
    if (!open) return
    let cancelled = false
    setLoadingAll(true)
    Promise.all([
      ...TEXT_WORD_TABS.map(async tab => {
        try {
          const res = await api.get<{ data?: { value?: unknown } }>(`system/setting/${tab.key}`)
          return [tab.key, serializeSettingToLines(res?.data?.value)] as const
        } catch {
          return [tab.key, ''] as const
        }
      }),
      (async () => {
        try {
          const res = await api.get<{ data?: { value?: unknown } }>('system/setting/WordsSyncSources')
          return normalizeSyncSources(res?.data?.value)
        } catch {
          return [] as WordsSyncSourceItem[]
        }
      })(),
    ])
      .then(results => {
        if (cancelled) return
        const nextText = {
          CustomIdentifiers: '',
          CustomReleaseGroups: '',
          Customization: '',
          ContentVariantRules: '',
          TransferExcludeWords: '',
        } as Record<TextWordKey, string>
        for (let i = 0; i < TEXT_WORD_TABS.length; i++) {
          const [k, v] = results[i] as readonly [TextWordKey, string]
          nextText[k] = v
        }
        const loadedSync = results[TEXT_WORD_TABS.length] as WordsSyncSourceItem[]
        setDrafts(nextText)
        setSavedSnapshots(nextText)
        setSyncSources(loadedSync)
        setSavedSyncJson(JSON.stringify(loadedSync))
      })
      .finally(() => {
        if (!cancelled) setLoadingAll(false)
      })
    return () => {
      cancelled = true
    }
  }, [open])

  const saveMut = useMutation({
    mutationFn: async () => {
      if (activeKey === 'WordsSyncSources') {
        const cleaned = syncSources
          .map(s => ({
            ...s,
            url: s.url.trim(),
            interval_days: Math.max(1, Number(s.interval_days) || 7),
          }))
          .filter(s => s.url.length > 0)
        await api.post('system/setting/WordsSyncSources', cleaned)
        return { kind: 'sync' as const, cleaned }
      }
      const raw = drafts[activeKey]
      const lines = raw
        .split(/\r?\n/)
        .map(s => s.trim())
        .filter(Boolean)
      await api.post(`system/setting/${activeKey}`, lines)
      return { kind: 'text' as const, key: activeKey, value: raw }
    },
    onSuccess: res => {
      if (res.kind === 'sync') {
        setSyncSources(res.cleaned)
        setSavedSyncJson(JSON.stringify(res.cleaned))
        toast.success('远程同步源已保存')
      } else {
        setSavedSnapshots(prev => ({ ...prev, [res.key]: res.value }))
        toast.success('词表已保存并即时热加载')
      }
      void queryClient.invalidateQueries({ queryKey: ['system', 'setting', activeKey] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存词表失败'),
  })

  const isSectionDirty = (key: WordSectionKey): boolean => {
    if (key === 'WordsSyncSources') return JSON.stringify(syncSources) !== savedSyncJson
    return drafts[key] !== savedSnapshots[key]
  }

  const getSectionCount = (key: WordSectionKey): number => {
    if (key === 'WordsSyncSources') return syncSources.length
    return countNonEmptyLines(drafts[key])
  }

  const activeTextMeta = TEXT_WORD_TABS.find(t => t.key === activeKey)
  const activeDirty = isSectionDirty(activeKey)

  const resetActive = () => {
    if (activeKey === 'WordsSyncSources') {
      try {
        setSyncSources(JSON.parse(savedSyncJson) as WordsSyncSourceItem[])
      } catch {
        setSyncSources([])
      }
    } else {
      setDrafts(prev => ({ ...prev, [activeKey]: savedSnapshots[activeKey] }))
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <BookText className="h-4 w-4 text-[var(--accent-primary)]" />
            自定义词表
          </DialogTitle>
          <DialogDescription>6 大词表分区修改后实时热更新至 NeoLex v2 词法与整理引擎，无需重启</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-3.5 max-h-[68vh]">
          {/* 6 分区切换条（含条数统计与脏标） */}
          <div className="mp-tab-groove flex items-center gap-0.5 max-w-full overflow-x-auto mp-no-scrollbar">
            {[
              ...TEXT_WORD_TABS.map(t => ({ key: t.key as WordSectionKey, label: t.shortLabel })),
              { key: 'WordsSyncSources' as WordSectionKey, label: '远程同步' },
            ].map(tab => {
              const active = tab.key === activeKey
              const dirty = isSectionDirty(tab.key)
              const count = getSectionCount(tab.key)
              return (
                <button
                  key={tab.key}
                  type="button"
                  onClick={() => setActiveKey(tab.key)}
                  className={cn(
                    'h-[30px] px-2.5 rounded-[6px] text-[12px] whitespace-nowrap inline-flex items-center gap-1.5 transition-all cursor-pointer border shrink-0',
                    active
                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                      : 'bg-transparent text-[var(--fg-secondary)] border-transparent hover:text-[var(--fg-primary)]',
                  )}
                >
                  <span>{tab.label}</span>
                  <span className="text-[10.5px] font-mono tabular-nums text-[var(--fg-muted)]">{count}</span>
                  {dirty && (
                    <span
                      title="有未保存修改"
                      className="h-1.5 w-1.5 rounded-full bg-[var(--status-warn)] shrink-0"
                    />
                  )}
                </button>
              )
            })}
          </div>

          {loadingAll ? (
            <Skeleton className="h-56 w-full" />
          ) : activeKey === 'WordsSyncSources' ? (
            <div className="space-y-3">
              <div className="flex items-center justify-between gap-2">
                <p className="text-xs text-[var(--fg-muted)]">配置远程词表订阅地址（JSON / 文本源），定期增量追加生效。</p>
                <Button
                  size="xs"
                  variant="secondary"
                  onClick={() =>
                    setSyncSources(prev => [
                      ...prev,
                      {
                        url: '',
                        enabled: true,
                        interval_days: 7,
                        tables: SYNC_TABLE_LABELS.map(t => t.id),
                      },
                    ])
                  }
                >
                  <Plus className="h-3 w-3" />
                  新增同步源
                </Button>
              </div>

              {syncSources.length === 0 ? (
                <Well padding="md" className="text-center text-xs text-[var(--fg-muted)]">
                  暂无远程同步源，可点击「新增同步源」配置 GitHub / Gist 词表地址。
                </Well>
              ) : (
                <div className="space-y-2.5">
                  {syncSources.map((src, idx) => (
                    <Well key={idx} padding="sm" className="space-y-2.5">
                      <div className="flex items-center gap-2">
                        <Switch
                          checked={src.enabled}
                          onCheckedChange={checked =>
                            setSyncSources(prev => prev.map((it, i) => (i === idx ? { ...it, enabled: checked } : it)))
                          }
                        />
                        <Input
                          value={src.url}
                          onChange={e =>
                            setSyncSources(prev =>
                              prev.map((it, i) => (i === idx ? { ...it, url: e.target.value } : it)),
                            )
                          }
                          placeholder="https://raw.githubusercontent.com/..."
                          className="flex-1 font-mono text-xs"
                        />
                        <Input
                          type="number"
                          min={1}
                          value={src.interval_days}
                          onChange={e =>
                            setSyncSources(prev =>
                              prev.map((it, i) =>
                                i === idx ? { ...it, interval_days: Math.max(1, Number(e.target.value) || 1) } : it,
                              ),
                            )
                          }
                          aria-label="同步间隔天数"
                          className="w-20 text-xs tabular-nums"
                        />
                        <span className="text-[11px] text-[var(--fg-muted)] shrink-0">天</span>
                        <Button
                          size="icon"
                          variant="ghost"
                          aria-label="删除同步源"
                          onClick={() => setSyncSources(prev => prev.filter((_, i) => i !== idx))}
                        >
                          <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                        </Button>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        {SYNC_TABLE_LABELS.map(tb => {
                          const checked = src.tables.includes(tb.id)
                          return (
                            <button
                              key={tb.id}
                              type="button"
                              onClick={() =>
                                setSyncSources(prev =>
                                  prev.map((it, i) => {
                                    if (i !== idx) return it
                                    const nextTables = checked
                                      ? it.tables.filter(x => x !== tb.id)
                                      : [...it.tables, tb.id]
                                    return { ...it, tables: nextTables }
                                  }),
                                )
                              }
                              className={cn(
                                'h-6 px-2 rounded-[6px] text-[11px] border transition-colors cursor-pointer',
                                checked
                                  ? 'bg-[var(--accent-soft)] border-[color-mix(in_srgb,var(--accent-primary)_40%,transparent)] text-[var(--accent-primary)] font-medium'
                                  : 'bg-[var(--tile-bg)] border-transparent text-[var(--fg-muted)] hover:text-[var(--fg-primary)]',
                              )}
                            >
                              {tb.label}
                            </button>
                          )
                        })}
                      </div>
                    </Well>
                  ))}
                </div>
              )}
            </div>
          ) : (
            <div className="space-y-2.5">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <p className="text-xs text-[var(--fg-muted)]">{activeTextMeta?.hint}</p>
                {activeKey === 'CustomIdentifiers' && (
                  <button
                    type="button"
                    onClick={() => setSyntaxHelpOpen(v => !v)}
                    className="inline-flex items-center gap-1 text-xs text-[var(--accent-primary)] hover:underline cursor-pointer"
                  >
                    <HelpCircle className="h-3.5 w-3.5" />
                    <span>{syntaxHelpOpen ? '收起语法说明' : '语法说明'}</span>
                    {syntaxHelpOpen ? <ChevronDown className="h-3 w-3" /> : <ChevronRight className="h-3 w-3" />}
                  </button>
                )}
              </div>

              {activeKey === 'CustomIdentifiers' && syntaxHelpOpen && (
                <Well padding="sm" className="text-[11.5px] text-[var(--fg-secondary)] space-y-1 font-mono leading-5">
                  <div>
                    <strong className="text-[var(--fg-primary)]">1. 屏蔽词：</strong>直接填写正则或关键字（如 <code>某广告前缀</code>）
                  </div>
                  <div>
                    <strong className="text-[var(--fg-primary)]">2. 替换词：</strong><code>被替换正则 =&gt; 替换文本</code>
                  </div>
                  <div>
                    <strong className="text-[var(--fg-primary)]">3. 集数偏移：</strong><code>前定位词 &lt;&gt; 后定位词 &gt;&gt; EP-12</code>
                  </div>
                  <div>
                    <strong className="text-[var(--fg-primary)]">4. 指定锚点：</strong><code>{[ '{[tmdbid=12345;type=tv;s=2]}' ]}</code>
                  </div>
                </Well>
              )}

              <Textarea
                rows={11}
                value={drafts[activeKey]}
                onChange={e => setDrafts(prev => ({ ...prev, [activeKey]: e.target.value }))}
                placeholder={activeTextMeta?.placeholder}
                className="font-mono text-xs leading-5"
              />
            </div>
          )}
        </DialogBody>
        <DialogFooter className="justify-between">
          <div className="flex items-center gap-2 text-xs text-[var(--fg-muted)] tabular-nums">
            <span>当前共 {getSectionCount(activeKey)} 条</span>
            {activeDirty && <Badge tone="warn">未保存</Badge>}
          </div>
          <div className="flex items-center gap-2">
            {activeDirty && (
              <Button variant="ghost" size="sm" onClick={resetActive}>
                <RotateCcw className="h-3.5 w-3.5" />
                还原
              </Button>
            )}
            <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
              关闭
            </Button>
            <Button variant="primary" size="sm" loading={saveMut.isPending} onClick={() => saveMut.mutate()}>
              <Save className="h-3.5 w-3.5" />
              保存词表
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/* ==================== 规则测试弹窗（动态规则组下拉 + L1-L3 透明账单） ==================== */

interface RuleTestTraceItem {
  layer?: string
  rule_id?: string
  label?: string
  delta?: number
  passed?: boolean
  reason?: string
}

interface RuleTestResultPayload {
  matched?: boolean
  priority?: number
  parsed?: ParsedMetaInfo
  decision?: {
    passed?: boolean
    tier_name?: string
    tier_index?: number
    tier_count?: number
    l3_score?: number
    total_score?: number
    encoded_priority?: number
    reject_reason?: string
    reject_reasons?: string[]
    traces?: RuleTestTraceItem[]
  }
  filter_trace?: {
    passed?: boolean
    tier_name?: string
    l3_score?: number
    total_score?: number
    reject_reason?: string
    traces?: RuleTestTraceItem[]
  }
}

/**
 * 规则测试弹窗：拉取 StructuredFilterProfiles 动态下拉选择，完整展示 L1-L3 透明账单明细。
 */
function RuleTestModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const [title, setTitle] = useState('')
  const [subtitle, setSubtitle] = useState('')
  const [profile, setProfile] = useState('')
  const [result, setResult] = useState<RuleTestResultPayload | null>(null)

  const profilesQ = useQuery({
    queryKey: ['system', 'setting', 'StructuredFilterProfiles', 'profiles'],
    queryFn: async () => {
      try {
        const res = await api.get('system/setting/StructuredFilterProfiles')
        return extractRuleProfiles(res)
      } catch {
        return []
      }
    },
    enabled: open,
    staleTime: 60_000,
  })

  const profileOptions = useMemo(
    () => [
      { value: '', label: '默认规则组' },
      ...(profilesQ.data || []).map(p => ({
        value: p.name,
        label: p.media_type ? `${p.name} (${p.media_type})` : p.name,
      })),
    ],
    [profilesQ.data],
  )

  const testMut = useMutation({
    mutationFn: async () => {
      const res = await api.get<{ data?: RuleTestResultPayload }>('system/ruletest', {
        title: title.trim(),
        subtitle: subtitle.trim() || undefined,
        rulegroup_name: profile.trim() || undefined,
      })
      return res?.data || null
    },
    onSuccess: data => setResult(data),
    onError: err => toast.error(err instanceof Error ? err.message : '规则测试失败'),
  })

  const decision = result?.decision || result?.filter_trace
  const traces = decision?.traces || []
  const rejectReason =
    result?.decision?.reject_reason ||
    result?.decision?.reject_reasons?.join('；') ||
    result?.filter_trace?.reject_reason

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <FlaskConical className="h-4 w-4 text-[var(--accent-primary)]" />
            过滤规则测试
          </DialogTitle>
          <DialogDescription>验证单条种子标题在 L1-L3 结构化过滤与优先级打分引擎中的裁决账单</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-4 max-h-[68vh]">
          <div className="space-y-3">
            <div>
              <Label>种子标题</Label>
              <Input
                value={title}
                onChange={e => setTitle(e.target.value)}
                placeholder="例如：Dune.Part.Two.2024.2160p.BluRay.REMUX.HEVC.DV.TrueHD.7.1-WiKi"
              />
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <Label>副标题（可选）</Label>
                <Input value={subtitle} onChange={e => setSubtitle(e.target.value)} placeholder="中字 / 特效字幕" />
              </div>
              <div>
                <Label>过滤规则组</Label>
                <Select
                  value={profile}
                  onValueChange={setProfile}
                  options={profileOptions}
                  placeholder="默认规则组"
                />
              </div>
            </div>
            <div className="flex justify-end">
              <Button
                variant="primary"
                size="sm"
                loading={testMut.isPending}
                onClick={() => {
                  if (!title.trim()) {
                    toast.warning('请输入测试标题')
                    return
                  }
                  testMut.mutate()
                }}
              >
                执行测试
              </Button>
            </div>
          </div>

          {result && (
            <div className="space-y-3 pt-2 border-t border-[var(--border-subtle)]">
              <Well padding="sm" className="space-y-2">
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2">
                    <Badge tone={result.matched ? 'ok' : 'err'}>{result.matched ? '通过过滤' : '已被拦截'}</Badge>
                    {decision?.tier_name && <Badge tone="accent">L2: {decision.tier_name}</Badge>}
                    {typeof decision?.l3_score === 'number' && (
                      <Badge tone="neutral">L3 得分 {decision.l3_score >= 0 ? `+${decision.l3_score}` : decision.l3_score}</Badge>
                    )}
                  </div>
                  {typeof result.priority === 'number' && (
                    <span className="font-mono text-xs font-semibold text-[var(--fg-primary)] tabular-nums">
                      编码优先级 #{result.priority}
                    </span>
                  )}
                </div>
                {rejectReason && <div className="text-xs text-[var(--status-err)]">拦截原因：{rejectReason}</div>}
              </Well>

              {/* L1-L3 透明账单明细 */}
              {traces.length > 0 && (
                <div className="rounded-[10px] border border-[var(--border-subtle)] bg-[var(--surface-recessed)] overflow-hidden">
                  <div className="px-3.5 py-2 border-b border-[var(--mp-hairline)] text-xs font-semibold text-[var(--fg-primary)]">
                    L1-L3 透明裁决账单 ({traces.length} 项)
                  </div>
                  <div className="divide-y divide-[var(--mp-hairline)]">
                    {traces.map((tr, idx) => (
                      <div key={`${tr.layer}-${tr.rule_id || tr.label}-${idx}`} className="px-3.5 py-2 flex items-center justify-between gap-3 text-xs">
                        <div className="flex items-center gap-2 min-w-0">
                          <Badge tone={tr.layer === 'L1' ? (tr.passed ? 'ok' : 'err') : tr.layer === 'L2' ? 'accent' : 'neutral'}>
                            {tr.layer || 'L3'}
                          </Badge>
                          <div className="min-w-0">
                            <div className="font-medium text-[var(--fg-primary)] truncate">{tr.label || tr.rule_id || '规则项'}</div>
                            {tr.reason && <div className="text-[11px] text-[var(--fg-muted)] truncate">{tr.reason}</div>}
                          </div>
                        </div>
                        <div className="flex items-center gap-2 shrink-0 font-mono tabular-nums">
                          {typeof tr.delta === 'number' && tr.delta !== 0 && (
                            <span className={tr.delta > 0 ? 'text-[var(--status-ok)] font-semibold' : 'text-[var(--status-err)] font-semibold'}>
                              {tr.delta > 0 ? `+${tr.delta}` : tr.delta}
                            </span>
                          )}
                          <Badge tone={tr.passed === false ? 'err' : 'ok'}>{tr.passed === false ? '未通过' : '命中'}</Badge>
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

interface ScheduleJobItem {
  id: string
  name: string
  provider?: string
  status?: string
  next_run?: string
}

/**
 * 定时服务弹窗：查看并手动触发后台调度任务。
 */
function SchedulerModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const queryClient = useQueryClient()
  const jobsQ = useQuery({
    queryKey: ['dashboard', 'schedule'],
    queryFn: async () => {
      const res = await api.get<ScheduleJobItem[] | { data?: ScheduleJobItem[] }>('dashboard/schedule')
      return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
    },
    enabled: open,
  })

  const runMut = useMutation({
    mutationFn: (jobid: string) => api.get<{ success?: boolean; message?: string }>('system/runscheduler', { jobid }),
    onSuccess: res => {
      if (res?.success === false) {
        toast.warning(res.message || '触发失败')
      } else {
        toast.success(res?.message || '已触发后台执行')
      }
      void queryClient.invalidateQueries({ queryKey: ['dashboard', 'schedule'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '触发失败'),
  })

  const jobs = Array.isArray(jobsQ.data) ? jobsQ.data : []

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Clock className="h-4 w-4 text-[var(--accent-primary)]" />
            定时服务
          </DialogTitle>
          <DialogDescription>查看当前全部调度作业并按需手动立即触发</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-2 max-h-[60vh]">
          {jobsQ.isLoading ? (
            <div className="space-y-2">
              {Array.from({ length: 5 }).map((_, i) => (
                <Skeleton key={i} className="h-12 w-full" />
              ))}
            </div>
          ) : jobs.length === 0 ? (
            <div className="py-8 text-center text-xs text-[var(--fg-muted)]">暂无已注册定时任务</div>
          ) : (
            jobs.map(job => {
              const running = String(job.status || '').toLowerCase() === 'running' || job.status === '正在运行'
              return (
                <Well key={job.id} padding="xs" className="flex items-center justify-between gap-3">
                  <div className="min-w-0">
                    <div className="text-[13px] font-medium text-[var(--fg-primary)] truncate">{job.name}</div>
                    <div className="text-[11px] text-[var(--fg-muted)] tabular-nums truncate">
                      {[job.provider, job.next_run].filter(Boolean).join(' · ') || job.id}
                    </div>
                  </div>
                  <div className="flex items-center gap-2 shrink-0">
                    <Badge tone={running ? 'accent' : 'neutral'}>{running ? '运行中' : '等待'}</Badge>
                    <Button
                      size="xs"
                      variant="secondary"
                      disabled={runMut.isPending}
                      onClick={() => runMut.mutate(job.id)}
                      title="立即运行"
                    >
                      <Play className="h-3 w-3" />
                      运行
                    </Button>
                  </div>
                </Well>
              )
            })
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 系统健康双 Tab 弹窗：
 * - Tab 1：完整保留新版 Go 运行时与 115 CloudGuard 风控状态卡片
 * - Tab 2：8 大核心模块逐项自检与进度条
 */
function SystemHealthModal({
  open,
  defaultTab = 'runtime',
  onOpenChange,
}: {
  open: boolean
  defaultTab?: 'runtime' | 'modules'
  onOpenChange: (v: boolean) => void
}) {
  const [tab, setTab] = useState<'runtime' | 'modules'>(defaultTab)

  useEffect(() => {
    if (open) {
      setTab(defaultTab)
    }
  }, [open, defaultTab])

  const sysQ = useQuery({
    queryKey: ['dashboard', 'system'],
    queryFn: () =>
      api.get<{
        version?: string
        go_version?: string
        os?: string
        arch?: string
        hostname?: string
        cpu_count?: number
        goroutines?: number
        uptime_seconds?: number
        memory_alloc?: number
      }>('dashboard/system'),
    enabled: open && tab === 'runtime',
  })

  const guardQ = useQuery({
    queryKey: ['cloud', 'guard', 'modal'],
    queryFn: () => api.get<{ tripped?: boolean; reason?: string; cooldown_end?: string }>('cloud/guard'),
    enabled: open && tab === 'runtime',
    retry: false,
  })

  const sys = sysQ.data

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Activity className="h-4 w-4 text-[var(--accent-primary)]" />
            系统健康与模块自检
          </DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-3.5 max-h-[68vh]">
          <Tabs value={tab} onValueChange={v => setTab(v as 'runtime' | 'modules')}>
            <TabsList variant="segmented" className="w-full grid grid-cols-2">
              <TabsTrigger variant="segmented" value="runtime">
                <Activity className="h-3.5 w-3.5" />
                运行时与风控
              </TabsTrigger>
              <TabsTrigger variant="segmented" value="modules">
                <ShieldCheck className="h-3.5 w-3.5" />
                模块自检
              </TabsTrigger>
            </TabsList>

            <TabsContent value="runtime" className="mt-3.5 space-y-3">
              {sysQ.isLoading ? (
                <Skeleton className="h-36 w-full" />
              ) : (
                <Well padding="sm" className="divide-y divide-[var(--mp-hairline)] text-xs">
                  {[
                    ['版本', sys?.version || 'Neo-Go'],
                    ['主机名', sys?.hostname || '—'],
                    ['平台', [sys?.os, sys?.arch].filter(Boolean).join('/') || '—'],
                    ['运行时', `${sys?.go_version || 'Go'} · ${sys?.goroutines ?? 0} Goroutines`],
                    ['内存分配', formatBytes(sys?.memory_alloc)],
                    ['已运行', formatDuration(sys?.uptime_seconds)],
                  ].map(([k, v]) => (
                    <div key={k} className="py-2 first:pt-0 last:pb-0 flex items-center justify-between gap-2">
                      <span className="text-[var(--fg-muted)]">{k}</span>
                      <span className="font-mono text-[var(--fg-primary)] tabular-nums">{v}</span>
                    </div>
                  ))}
                </Well>
              )}
              <Well padding="sm" className="flex items-center justify-between gap-2 text-xs">
                <span className="text-[var(--fg-secondary)]">115 CloudGuard 风控</span>
                <StatusDot
                  status={guardQ.data?.tripped ? 'warn' : 'ok'}
                  label={guardQ.data?.tripped ? guardQ.data.reason || '熔断冷却中' : '正常'}
                />
              </Well>
            </TabsContent>

            <TabsContent value="modules" className="mt-3.5">
              <ModuleHealthCheckPanel active={open && tab === 'modules'} />
            </TabsContent>
          </Tabs>
        </DialogBody>
        <DialogFooter>
          {tab === 'runtime' && (
            <Button variant="secondary" size="sm" onClick={() => void sysQ.refetch()}>
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
          )}
          <Button variant="primary" size="sm" onClick={() => onOpenChange(false)}>
            完成
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 顶栏「捷径网格菜单」Popover（420px 宽 2 列无框 .mp-tile 网格）
 */
export function ShortcutMenuPopover({
  onOpenModal,
}: {
  onOpenModal: (modal: ActiveShortcutModal) => void
}) {
  const [open, setOpen] = useState(false)
  const navigate = useNavigate()
  const openLogModal = useUIStore(s => s.openLogModal)

  const tiles = [
    {
      id: 'recognize',
      label: '名称识别',
      desc: 'NeoLex v2 解析与重命名',
      icon: ScanText,
      action: () => onOpenModal('recognize'),
    },
    {
      id: 'words',
      label: '自定义词表',
      desc: '6 大分区词表热加载',
      icon: BookText,
      action: () => onOpenModal('words'),
    },
    {
      id: 'ruletest',
      label: '规则测试',
      desc: 'L1-L3 过滤与透明账单',
      icon: FlaskConical,
      action: () => onOpenModal('ruletest'),
    },
    {
      id: 'nettest',
      label: '网络测试',
      desc: '连通性检测与延迟色标',
      icon: Wifi,
      action: () => onOpenModal('nettest'),
    },
    {
      id: 'cache',
      label: '缓存管理',
      desc: '命中率统计与分区清理',
      icon: Database,
      action: () => onOpenModal('cache'),
    },
    {
      id: 'logs',
      label: '实时日志',
      desc: '13 域流式日志弹窗',
      icon: ScrollText,
      action: () => openLogModal({ scope: 'all' }),
    },
    {
      id: 'scheduler',
      label: '定时服务',
      desc: '后台任务立即触发',
      icon: Clock,
      action: () => onOpenModal('scheduler'),
    },
    {
      id: 'health',
      label: '系统健康',
      desc: '运行时、风控与模块自检',
      icon: Activity,
      action: () => onOpenModal('health'),
    },
    {
      id: 'cloud',
      label: '云盘与 STRM',
      desc: '115 / Neo-Warp 302',
      icon: Cloud,
      action: () => navigate('/cloud'),
    },
    {
      id: 'setup',
      label: '装机向导',
      desc: '快速引导配置',
      icon: Sparkles,
      action: () => navigate('/setup'),
    },
  ]

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          title="捷径"
          aria-label="打开捷径菜单"
          className="h-[34px] w-[34px] rounded-[8px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
        >
          <LayoutGrid className="h-[18px] w-[18px]" />
        </button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-[min(432px,calc(100vw-24px))] p-3">
        <div className="px-1 pb-2.5 flex items-center justify-between">
          <span className="text-[13px] font-semibold text-[var(--fg-primary)]">快捷工具</span>
          <span className="text-[11px] text-[var(--fg-muted)]">{tiles.length} 项</span>
        </div>
        <div className="grid grid-cols-2 gap-2">
          {tiles.map(tile => {
            const Icon = tile.icon
            return (
              <button
                key={tile.id}
                type="button"
                onClick={() => {
                  setOpen(false)
                  tile.action()
                }}
                className="mp-tile flex items-center gap-2.5 px-3 py-2.5 text-left cursor-pointer"
              >
                <span className="h-8 w-8 rounded-[8px] bg-[var(--accent-soft)] text-[var(--accent-primary)] flex items-center justify-center shrink-0">
                  <Icon className="h-4 w-4" />
                </span>
                <div className="min-w-0">
                  <div className="text-[13px] font-medium text-[var(--fg-primary)] truncate leading-4">
                    {tile.label}
                  </div>
                  <div className="mt-0.5 text-[11px] text-[var(--fg-muted)] truncate leading-3.5">{tile.desc}</div>
                </div>
              </button>
            )
          })}
        </div>
      </PopoverContent>
    </Popover>
  )
}

/**
 * 聚合挂载全部顶栏快捷弹窗，供 AppShell 统一托管。
 */
export function ShortcutModalsHost({
  activeModal,
  onClose,
  onSelectModal,
}: {
  activeModal: ActiveShortcutModal
  onClose: () => void
  onSelectModal?: (modal: ActiveShortcutModal) => void
}) {
  return (
    <>
      <RecognizeModal
        open={activeModal === 'recognize'}
        onOpenChange={v => !v && onClose()}
        onOpenWords={onSelectModal ? () => onSelectModal('words') : undefined}
      />
      <CustomWordsModal open={activeModal === 'words'} onOpenChange={v => !v && onClose()} />
      <RuleTestModal open={activeModal === 'ruletest'} onOpenChange={v => !v && onClose()} />
      <NetTestModal open={activeModal === 'nettest'} onOpenChange={v => !v && onClose()} />
      <CacheManagerModal open={activeModal === 'cache'} onOpenChange={v => !v && onClose()} />
      <SchedulerModal open={activeModal === 'scheduler'} onOpenChange={v => !v && onClose()} />
      <SystemHealthModal
        open={activeModal === 'health' || activeModal === 'health:modules'}
        defaultTab={activeModal === 'health:modules' ? 'modules' : 'runtime'}
        onOpenChange={v => !v && onClose()}
      />
    </>
  )
}
