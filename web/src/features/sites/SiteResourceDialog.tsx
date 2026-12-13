import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ArrowDown,
  ArrowUp,
  Check,
  Clock,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  HardDrive,
  RefreshCw,
  Search,
  ShieldAlert,
  Timer,
} from 'lucide-react'
import {
  Button,
  Checkbox,
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  EmptyState,
  SearchInput,
  Select,
  Skeleton,
  cn,
  formatBytes,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { SearchResultContext, SiteItem, SiteUserDataItem } from '@/lib/api/types'
import { getPromotionInfo } from '@/features/search/torrentFilter'
import { SiteFavicon, formatRatio, normalizeSiteResourceItem } from './siteHelpers'

type ResourceSortKey = 'default' | 'pubdate' | 'seeders' | 'size'

export interface SiteResourceDialogProps {
  site: SiteItem | null
  userData?: SiteUserDataItem
  downloadedEnclosures: Set<string>
  onOpenChange: (open: boolean) => void
  onEditSite: (site: SiteItem) => void
  onDownloadItems: (items: SearchResultContext[]) => void
}

function cleanText(raw?: string): string {
  if (!raw) return ''
  return raw
    .replace(/[\u00ad\u200b\u200c\u200d\ufeff]/g, '')
    .replace(/<(style|script)\b[^>]*>[\s\S]*?<\/\1>/gi, ' ')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&nbsp;/gi, ' ')
    .replace(/&amp;/gi, '&')
    .replace(/\s+/g, ' ')
    .trim()
}

/**
 * 过滤掉与站点标签完全重复的孤立副标题词（如历史爬虫把单一标签「中字」误抓成副标题），
 * 仅展示具备实质信息量的副标题文本。
 */
function resolveCleanSubtitle(rawSub: string | undefined, rawDesc: string | undefined, labels?: string[]): string {
  const candidate = cleanText(rawSub) || cleanText(rawDesc)
  if (!candidate) return ''
  if (Array.isArray(labels) && labels.length > 0) {
    const low = candidate.toLowerCase()
    if (labels.some(lb => cleanText(lb).toLowerCase() === low)) {
      return ''
    }
  }
  return candidate
}

/**
 * 解析标准时间字符串或中文相对时间（如 "4天 11小时"、"23时 17分"）为可排序的时间戳毫秒值。
 */
function parseTorrentTimeMs(pubdate?: string, dateElapsed?: string): number {
  const std = cleanText(pubdate)
  if (std) {
    const normalized = std.includes('T') ? std : std.replace(' ', 'T')
    const parsed = Date.parse(normalized)
    if (Number.isFinite(parsed)) return parsed
  }
  const rel = cleanText(dateElapsed) || std
  if (!rel) return 0
  let totalSec = 0
  const re = /(\d+)\s*(年|月|周|週|天|日|小时|小時|时|時|分钟|分鐘|分|秒)/g
  let m: RegExpExecArray | null
  let matched = false
  while ((m = re.exec(rel)) !== null) {
    matched = true
    const n = Number(m[1])
    const unit = m[2]
    if (unit === '年') totalSec += n * 365 * 86400
    else if (unit === '月') totalSec += n * 30 * 86400
    else if (unit === '周' || unit === '週') totalSec += n * 7 * 86400
    else if (unit === '天' || unit === '日') totalSec += n * 86400
    else if (unit.includes('时') || unit.includes('時')) totalSec += n * 3600
    else if (unit.includes('分')) totalSec += n * 60
    else if (unit === '秒') totalSec += n
  }
  return matched ? Date.now() - totalSec * 1000 : 0
}

/**
 * 统一格式化发布时间：优先基于标准 pubdate 输出一致的相对时间（如 "52 分钟前" / "6 天前"），
 * 悬停 tooltip 保留完整绝对时间；若仅有站点原始相对文案则清理软连字符与格式不统一后再展示。
 */
function formatResourceTime(pubdate?: string, dateElapsed?: string): { display: string; full: string } {
  const std = cleanText(pubdate)
  if (std) {
    const normalized = std.includes('T') ? std : std.replace(' ', 'T')
    const parsed = Date.parse(normalized)
    if (Number.isFinite(parsed)) {
      return {
        display: formatRelativeTime(new Date(parsed).toISOString()),
        full: std,
      }
    }
  }
  const rawRel = cleanText(dateElapsed) || std
  if (!rawRel) return { display: '—', full: '' }
  const prettyRel = rawRel
    .replace(/(\d+)\s*时(?![间間])/g, '$1小时')
    .replace(/(\d+)\s*分(?![钟鐘])/g, '$1分钟')
    .replace(/\s+/g, ' ')
  return {
    display: prettyRel.endsWith('前') ? prettyRel : `${prettyRel}前`,
    full: rawRel,
  }
}

function getPromoCls(kind: string): string {
  switch (kind) {
    case 'free':
      return 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] border-[var(--status-ok)]/25'
    case 'discount':
      return 'bg-[var(--status-warn-soft)] text-[var(--status-warn)] border-[var(--status-warn)]/25'
    case 'bonus':
      return 'bg-[var(--status-info-soft)] text-[var(--status-info)] border-[var(--status-info)]/25'
    default:
      return 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--accent-primary)]/25'
  }
}

/**
 * 单站「站点资源」浏览与检索工作台弹窗（max-w-[1160px] h-[84vh]）：
 * - 分层精简头栏：站名身份与轻量化私站概况分两行，避免与编辑按钮和关闭键挤撞；
 * - 一体筛选栏：站内检索 + 动态分类 + Free / 排除 H&R 快筛 + 排序 + 批量下载 + 刷新；
 * - 精准比例数据表（table-fixed 桌面 + 移动端自适应行）：取消整行误触下载，支持自由划选标题。
 */
export function SiteResourceDialog({
  site,
  userData,
  downloadedEnclosures,
  onOpenChange,
  onEditSite,
  onDownloadItems,
}: SiteResourceDialogProps) {
  const navigate = useNavigate()
  const [keyword, setKeyword] = useState('')
  const [appliedKeyword, setAppliedKeyword] = useState('')
  const [results, setResults] = useState<SearchResultContext[]>([])
  const [loading, setLoading] = useState(false)
  const [searchedOnce, setSearchedOnce] = useState(false)

  // 本地高频快筛与排序
  const [categoryFilter, setCategoryFilter] = useState('all')
  const [freeOnly, setFreeOnly] = useState(false)
  const [excludeHR, setExcludeHR] = useState(false)
  const [sortKey, setSortKey] = useState<ResourceSortKey>('default')
  const [selectedKeys, setSelectedKeys] = useState<Set<string>>(new Set())

  const fetchSiteResources = async (target: SiteItem, kw: string) => {
    const trimmed = kw.trim()
    setLoading(true)
    setSearchedOnce(true)
    setAppliedKeyword(trimmed)
    setSelectedKeys(new Set())
    try {
      let rawList: unknown[] = []
      if (!trimmed) {
        const res = await api.get<unknown>(`site/resource/${target.id}`)
        rawList = Array.isArray(res) ? res : Array.isArray((res as any)?.data) ? (res as any).data : []
      } else {
        let fetched = false
        try {
          const res = await api.get<unknown>('search/title', { keyword: trimmed, sites: String(target.id) })
          const arr = Array.isArray(res) ? res : Array.isArray((res as any)?.data) ? (res as any).data : []
          if (arr.length > 0) {
            rawList = arr
            fetched = true
          }
        } catch {
          // 回退单站直抓
        }
        if (!fetched) {
          const res = await api.get<unknown>(`site/resource/${target.id}`, { keyword: trimmed })
          rawList = Array.isArray(res) ? res : Array.isArray((res as any)?.data) ? (res as any).data : []
        }
      }
      setResults(rawList.map(item => normalizeSiteResourceItem(item, target.name)))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '拉取站点资源失败')
      setResults([])
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    if (!site) return
    setKeyword('')
    setAppliedKeyword('')
    setCategoryFilter('all')
    setFreeOnly(false)
    setExcludeHR(false)
    setSortKey('default')
    setResults([])
    setSelectedKeys(new Set())
    void fetchSiteResources(site, '')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [site?.id])

  const categories = useMemo(() => {
    const set = new Set<string>()
    for (const ctx of results) {
      const cat = cleanText(String((ctx.torrent_info as any)?.category || ''))
      if (cat) set.add(cat)
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b, 'zh-CN'))
  }, [results])

  const promoStats = useMemo(() => {
    let freeCount = 0
    let hrCount = 0
    for (const ctx of results) {
      if (getPromotionInfo(ctx.torrent_info)?.kind === 'free') freeCount += 1
      if (ctx.torrent_info.hit_and_run) hrCount += 1
    }
    return { freeCount, hrCount }
  }, [results])

  const visibleItems = useMemo(() => {
    let list = results
    if (categoryFilter !== 'all') {
      list = list.filter(ctx => cleanText(String((ctx.torrent_info as any)?.category || '')) === categoryFilter)
    }
    if (freeOnly) {
      list = list.filter(ctx => getPromotionInfo(ctx.torrent_info)?.kind === 'free')
    }
    if (excludeHR) {
      list = list.filter(ctx => !ctx.torrent_info.hit_and_run)
    }
    if (sortKey === 'default') return list
    return [...list].sort((a, b) => {
      const ta = a.torrent_info
      const tb = b.torrent_info
      if (sortKey === 'seeders') return (tb.seeders || 0) - (ta.seeders || 0)
      if (sortKey === 'size') return (tb.size || 0) - (ta.size || 0)
      return parseTorrentTimeMs(tb.pubdate, tb.date_elapsed) - parseTorrentTimeMs(ta.pubdate, ta.date_elapsed)
    })
  }, [results, categoryFilter, freeOnly, excludeHR, sortKey])

  const getKey = (ctx: SearchResultContext, idx: number) =>
    ctx.torrent_info.enclosure || ctx.torrent_info.page_url || `${ctx.torrent_info.title}-${idx}`

  const selectedList = useMemo(
    () => visibleItems.filter((ctx, idx) => selectedKeys.has(getKey(ctx, idx))),
    [visibleItems, selectedKeys],
  )

  const allSelected = visibleItems.length > 0 && visibleItems.every((ctx, idx) => selectedKeys.has(getKey(ctx, idx)))

  const toggleAll = () => {
    if (allSelected) {
      setSelectedKeys(new Set())
    } else {
      setSelectedKeys(new Set(visibleItems.map((ctx, idx) => getKey(ctx, idx))))
    }
  }

  const toggleOne = (key: string) => {
    setSelectedKeys(prev => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const hasLocalFilter = categoryFilter !== 'all' || freeOnly || excludeHR
  const countText =
    results.length === 0
      ? ''
      : visibleItems.length === results.length
        ? `${results.length} 条`
        : `${visibleItems.length} / ${results.length} 条`

  return (
    <Dialog open={Boolean(site)} onOpenChange={onOpenChange}>
      <DialogContent
        size="full"
        className="max-w-[1160px] h-[84vh] p-0 overflow-hidden"
      >
        {site && (
          <div className="flex flex-col h-full min-h-0">
            {/* 顶部精简分层头栏：左站名与次级微指标，右留白放编辑按钮并避让关闭键 */}
            <DialogHeader className="px-5 py-3 pr-14 flex flex-row items-center justify-between gap-4 border-b border-[var(--mp-hairline)]">
              <div className="flex items-center gap-3 min-w-0">
                <SiteFavicon site={site} size="sm" />
                <div className="min-w-0">
                  <div className="flex items-center gap-2 min-w-0">
                    <DialogTitle className="text-[15.5px] leading-5 truncate">{site.name}</DialogTitle>
                    {countText && (
                      <span className="px-1.5 h-[19px] rounded-md bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] font-medium tabular-nums inline-flex items-center shrink-0">
                        {countText}
                      </span>
                    )}
                    <a
                      href={site.url}
                      target="_blank"
                      rel="noreferrer"
                      title="打开原站"
                      aria-label="打开原站"
                      className="text-[var(--fg-muted)] hover:text-[var(--fg-primary)] transition-colors shrink-0"
                    >
                      <ExternalLink className="h-3.5 w-3.5" />
                    </a>
                  </div>
                  <div className="mt-0.5 flex items-center gap-2 text-[11.5px] text-[var(--fg-muted)] truncate mp-privacy">
                    <span className="font-mono truncate">{site.domain}</span>
                    {!site.public && userData && (
                      <>
                        <span aria-hidden="true" className="opacity-45">·</span>
                        <span className="hidden sm:inline font-mono tabular-nums">
                          上传 {formatBytes(userData.upload || 0)}
                        </span>
                        <span aria-hidden="true" className="hidden sm:inline opacity-45">·</span>
                        <span className="hidden sm:inline font-mono tabular-nums">
                          分享率 {formatRatio(userData.ratio)}
                        </span>
                      </>
                    )}
                  </div>
                </div>
              </div>

              <div className="flex items-center gap-1.5 shrink-0">
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    onOpenChange(false)
                    onEditSite(site)
                  }}
                >
                  <Edit3 className="h-3.5 w-3.5" />
                  <span className="hidden sm:inline">编辑配置</span>
                </Button>
              </div>
            </DialogHeader>

            {/* 一体化检索与筛选工作栏 */}
            <div className="px-5 py-2.5 border-b border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/50 flex flex-wrap items-center justify-between gap-2 shrink-0">
              <div className="flex flex-wrap items-center gap-2 flex-1 min-w-0">
                <div className="flex items-center gap-1.5 w-full sm:w-auto sm:min-w-[260px] sm:max-w-[340px] flex-1">
                  <SearchInput
                    size="sm"
                    value={keyword}
                    onValueChange={val => {
                      setKeyword(val)
                      if (!val.trim() && appliedKeyword) {
                        void fetchSiteResources(site, '')
                      }
                    }}
                    onKeyDown={e => {
                      if (e.key === 'Enter') void fetchSiteResources(site, keyword)
                    }}
                    placeholder={`搜索 ${site.name} 种子...`}
                    aria-label={`在 ${site.name} 内检索种子资源`}
                    className="flex-1"
                  />
                  <Button
                    size="sm"
                    variant="primary"
                    loading={loading}
                    onClick={() => void fetchSiteResources(site, keyword)}
                    className="shrink-0"
                  >
                    <Search className="h-3.5 w-3.5" />
                    检索
                  </Button>
                </div>

                {categories.length > 1 && (
                  <Select
                    size="sm"
                    value={categoryFilter}
                    onValueChange={setCategoryFilter}
                    options={[
                      { value: 'all', label: '全部分类' },
                      ...categories.map(c => ({ value: c, label: c })),
                    ]}
                    className="w-[124px] shrink-0"
                  />
                )}

                <button
                  type="button"
                  onClick={() => setFreeOnly(v => !v)}
                  className={cn(
                    'h-8 px-2.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer whitespace-nowrap inline-flex items-center gap-1',
                    freeOnly
                      ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] border-[var(--status-ok)]/35'
                      : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-hairline)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  <span>仅 Free</span>
                  {promoStats.freeCount > 0 && (
                    <span className="text-[11px] font-mono tabular-nums opacity-75">{promoStats.freeCount}</span>
                  )}
                </button>

                {promoStats.hrCount > 0 || excludeHR ? (
                  <button
                    type="button"
                    onClick={() => setExcludeHR(v => !v)}
                    className={cn(
                      'h-8 px-2.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer whitespace-nowrap inline-flex items-center gap-1',
                      excludeHR
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--accent-primary)]/35'
                        : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-hairline)] hover:text-[var(--fg-primary)]',
                    )}
                  >
                    <span>排除 H&amp;R</span>
                  </button>
                ) : null}

                <Select
                  size="sm"
                  value={sortKey}
                  onValueChange={v => setSortKey(v as ResourceSortKey)}
                  options={[
                    { value: 'default', label: appliedKeyword ? '默认排序' : '最新发布' },
                    { value: 'pubdate', label: '按发布时间' },
                    { value: 'seeders', label: '按做种数' },
                    { value: 'size', label: '按体积' },
                  ]}
                  className="w-[116px] shrink-0"
                />
              </div>

              <div className="flex items-center gap-1.5 shrink-0">
                {selectedList.length > 0 && (
                  <Button
                    size="sm"
                    variant="primary"
                    onClick={() => onDownloadItems(selectedList)}
                  >
                    <Download className="h-3.5 w-3.5" />
                    批量下载 ({selectedList.length})
                  </Button>
                )}
                {keyword.trim() && (
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() => {
                      onOpenChange(false)
                      navigate(`/resource?keyword=${encodeURIComponent(keyword.trim())}&sites=${site.id}`)
                    }}
                  >
                    跨站搜索
                  </Button>
                )}
                <Button
                  size="icon-sm"
                  variant="secondary"
                  loading={loading}
                  onClick={() => void fetchSiteResources(site, keyword)}
                  title="刷新列表"
                  aria-label="刷新列表"
                >
                  <RefreshCw className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>

            {/* 种子资源列表主体 */}
            <div className="flex-1 min-h-0 overflow-y-auto">
              {loading && results.length === 0 ? (
                <div className="p-5 space-y-2.5">
                  {Array.from({ length: 8 }).map((_, i) => (
                    <Skeleton key={i} className="h-14 w-full rounded-lg" />
                  ))}
                </div>
              ) : visibleItems.length === 0 ? (
                <EmptyState
                  className="h-full"
                  title={searchedOnce ? '未匹配到种子资源' : '输入关键词或刷新浏览'}
                  description={hasLocalFilter ? '当前筛选条件过严，可一键重置查看全部结果' : undefined}
                  action={
                    hasLocalFilter ? (
                      <Button
                        size="sm"
                        variant="secondary"
                        onClick={() => {
                          setCategoryFilter('all')
                          setFreeOnly(false)
                          setExcludeHR(false)
                        }}
                      >
                        重置筛选
                      </Button>
                    ) : undefined
                  }
                />
              ) : (
                <table className="w-full table-fixed text-left border-collapse">
                  <thead className="sticky top-0 z-10 bg-[var(--bg-surface)] border-b border-[var(--mp-hairline)]">
                    <tr className="text-[11.5px] font-medium text-[var(--fg-muted)]">
                      <th className="w-[36px] sm:w-[42px] pl-3 sm:pl-5 pr-1 py-2.5">
                        <Checkbox checked={allSelected} onCheckedChange={() => toggleAll()} aria-label="全选资源" />
                      </th>
                      <th className="px-3 py-2.5">资源标题与规格</th>
                      <th className="px-3 py-2.5 w-[104px] hidden md:table-cell">发布时间</th>
                      <th className="px-3 py-2.5 w-[124px] text-right hidden sm:table-cell">体积 / 做种</th>
                      <th className="pl-2 pr-3 sm:pr-5 py-2.5 w-[84px] sm:w-[128px] text-right">操作</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--mp-hairline)]">
                    {visibleItems.map((ctx, idx) => {
                      const t = ctx.torrent_info
                      const key = getKey(ctx, idx)
                      const promo = getPromotionInfo(t)
                      const downloaded = Boolean(t.enclosure && downloadedEnclosures.has(t.enclosure))
                      const selected = selectedKeys.has(key)
                      const desc = resolveCleanSubtitle(ctx.meta_info?.subtitle, t.description, t.labels)
                      const cat = cleanText(String((t as any)?.category || ''))
                      const timeInfo = formatResourceTime(t.pubdate, t.date_elapsed)
                      const freeDiff = cleanText(t.freedate_diff)
                      const dedupLabels = Array.isArray(t.labels)
                        ? t.labels.filter(lb => {
                            const cl = cleanText(lb)
                            return Boolean(cl) && cl.toLowerCase() !== cat.toLowerCase()
                          })
                        : []
                      const hasBadges =
                        Boolean(promo || freeDiff || t.hit_and_run || downloaded || cat) || dedupLabels.length > 0

                      return (
                        <tr
                          key={key}
                          className={cn(
                            'group transition-colors hover:bg-[var(--tile-hover-bg)]/50',
                            selected && 'bg-[var(--accent-soft)]/28',
                          )}
                        >
                          <td className="pl-3 sm:pl-5 pr-1 py-3 align-middle">
                            <Checkbox
                              checked={selected}
                              onCheckedChange={() => toggleOne(key)}
                              aria-label={`选择 ${t.title}`}
                            />
                          </td>

                          <td className="px-3 py-3 align-middle min-w-0">
                            <div className="space-y-1 min-w-0">
                              <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-[1.45] break-words [overflow-wrap:anywhere]">
                                {t.title}
                              </div>

                              {desc && (
                                <div
                                  className="text-[12px] text-[var(--fg-secondary)] leading-[1.4] line-clamp-1 break-words [overflow-wrap:anywhere]"
                                  title={desc}
                                >
                                  {desc}
                                </div>
                              )}

                              {hasBadges && (
                                <div className="flex flex-wrap items-center gap-1 pt-0.5">
                                  {promo && (
                                    <span
                                      className={cn(
                                        'inline-flex items-center h-[20px] px-1.5 rounded-[5px] border text-[11px] font-semibold tabular-nums',
                                        getPromoCls(promo.kind),
                                      )}
                                    >
                                      {promo.label}
                                    </span>
                                  )}
                                  {freeDiff && (
                                    <span className="inline-flex items-center gap-0.5 h-[20px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] tabular-nums">
                                      <Timer className="h-2.5 w-2.5 shrink-0" />
                                      {freeDiff}
                                    </span>
                                  )}
                                  {t.hit_and_run && (
                                    <span className="inline-flex items-center gap-0.5 h-[20px] px-1.5 rounded-[5px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-semibold">
                                      <ShieldAlert className="h-2.5 w-2.5 shrink-0" />
                                      H&amp;R
                                    </span>
                                  )}
                                  {downloaded && (
                                    <span className="inline-flex items-center gap-0.5 h-[20px] px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium">
                                      <Check className="h-2.5 w-2.5 shrink-0" />
                                      已下载
                                    </span>
                                  )}
                                  {cat && (
                                    <span className="inline-flex items-center h-[20px] px-1.5 rounded-[5px] bg-[var(--accent-soft)]/70 text-[var(--accent-text)] text-[11px] font-medium">
                                      {cat}
                                    </span>
                                  )}
                                  {dedupLabels.slice(0, 6).map((lb, li) => (
                                    <span
                                      key={`${lb}-${li}`}
                                      className="inline-flex items-center h-[20px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px]"
                                    >
                                      {cleanText(lb)}
                                    </span>
                                  ))}
                                </div>
                              )}

                              {/* 窄屏内联补充元信息 */}
                              <div className="flex sm:hidden items-center flex-wrap gap-x-3 gap-y-0.5 pt-0.5 text-[11px] font-mono tabular-nums text-[var(--fg-muted)]">
                                <span>{t.size ? formatBytes(t.size) : '—'}</span>
                                <span className="text-[var(--status-ok)]">↑ {t.seeders ?? 0}</span>
                                <span className="text-[var(--status-warn)]">↓ {t.peers ?? 0}</span>
                                <span>{timeInfo.display}</span>
                              </div>
                            </div>
                          </td>

                          <td className="px-3 py-3 align-middle hidden md:table-cell">
                            <span
                              title={timeInfo.full || undefined}
                              className="inline-flex items-center gap-1 text-[11.5px] font-mono text-[var(--fg-muted)] tabular-nums whitespace-nowrap"
                            >
                              <Clock className="h-3 w-3 shrink-0 opacity-65" />
                              <span>{timeInfo.display}</span>
                            </span>
                          </td>

                          <td className="px-3 py-3 align-middle text-right hidden sm:table-cell">
                            <div className="flex flex-col items-end gap-1 font-mono text-[11.5px] tabular-nums">
                              <span className="inline-flex items-center gap-1 text-[var(--fg-primary)] font-medium whitespace-nowrap">
                                <HardDrive className="h-3 w-3 text-[var(--fg-muted)] shrink-0" />
                                {t.size ? formatBytes(t.size) : '—'}
                              </span>
                              <div className="flex items-center gap-2">
                                <span className="inline-flex items-center gap-0.5 text-[var(--status-ok)]">
                                  <ArrowUp className="h-3 w-3" />
                                  {t.seeders ?? 0}
                                </span>
                                <span className="inline-flex items-center gap-0.5 text-[var(--status-warn)]">
                                  <ArrowDown className="h-3 w-3" />
                                  {t.peers ?? 0}
                                </span>
                              </div>
                            </div>
                          </td>

                          <td className="pl-2 pr-3 sm:pr-5 py-3 align-middle">
                            <div className="flex items-center justify-end gap-1">
                              <Button
                                size="xs"
                                variant={downloaded ? 'secondary' : 'tonal'}
                                onClick={() => onDownloadItems([ctx])}
                                aria-label="下载"
                                title={downloaded ? '再次下载' : '推送下载'}
                              >
                                <Download className="h-3.5 w-3.5" />
                                下载
                              </Button>
                              {t.enclosure && (
                                <Button
                                  size="icon-xs"
                                  variant="ghost"
                                  className="hidden sm:inline-flex"
                                  onClick={async () => {
                                    const ok = await copyTextToClipboard(t.enclosure || '')
                                    if (ok) toast.info('已复制种子链接')
                                    else toast.error('复制种子链接失败，请检查剪贴板权限')
                                  }}
                                  title="复制链接"
                                  aria-label="复制链接"
                                >
                                  <Copy className="h-3.5 w-3.5" />
                                </Button>
                              )}
                              {t.page_url && (
                                <a
                                  href={t.page_url}
                                  target="_blank"
                                  rel="noreferrer"
                                  title="站点详情"
                                  aria-label="站点详情"
                                  className="hidden sm:inline-flex h-6 w-6 rounded-md items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors"
                                >
                                  <ExternalLink className="h-3.5 w-3.5" />
                                </a>
                              )}
                            </div>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              )}
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
