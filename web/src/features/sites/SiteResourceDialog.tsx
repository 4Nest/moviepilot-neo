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
  Badge,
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

function cleanDesc(raw?: string): string {
  if (!raw) return ''
  return raw
    .replace(/<(style|script)\b[^>]*>[\s\S]*?<\/\1>/gi, ' ')
    .replace(/<[^>]+>/g, ' ')
    .replace(/&nbsp;/gi, ' ')
    .replace(/&amp;/gi, '&')
    .replace(/\s+/g, ' ')
    .trim()
}

function getPromoCls(kind: string): string {
  switch (kind) {
    case 'free':
      return 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]'
    case 'discount':
      return 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]'
    case 'bonus':
      return 'bg-[var(--status-info-soft)] text-[var(--status-info)]'
    default:
      return 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
  }
}

/**
 * 宽屏单站「站点资源」工作台大弹窗（max-w-[1280px] h-[86vh]）：
 * 顶栏轻展示站点信息与账号微指标；单行检索 + 动态分类 + Free/排除H&R快筛 + 排序 + 全站跳转；
 * 表格式高密度种子列表，支持多选批量下载、自然断词与一键复制链接。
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
  const [results, setResults] = useState<SearchResultContext[]>([])
  const [loading, setLoading] = useState(false)
  const [searchedOnce, setSearchedOnce] = useState(false)

  // 本地高效率快筛与排序
  const [categoryFilter, setCategoryFilter] = useState('all')
  const [freeOnly, setFreeOnly] = useState(false)
  const [excludeHR, setExcludeHR] = useState(false)
  const [sortKey, setSortKey] = useState<ResourceSortKey>('default')
  const [selectedKeys, setSelectedKeys] = useState<Set<string>>(new Set())

  const fetchSiteResources = async (target: SiteItem, kw: string) => {
    const trimmed = kw.trim()
    setLoading(true)
    setSearchedOnce(true)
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
      const cat = String((ctx.torrent_info as any)?.category || '').trim()
      if (cat) set.add(cat)
    }
    return Array.from(set).sort((a, b) => a.localeCompare(b, 'zh-CN'))
  }, [results])

  const visibleItems = useMemo(() => {
    let list = results
    if (categoryFilter !== 'all') {
      list = list.filter(ctx => String((ctx.torrent_info as any)?.category || '').trim() === categoryFilter)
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
      const pa = ta.pubdate ? Date.parse(ta.pubdate) || 0 : 0
      const pb = tb.pubdate ? Date.parse(tb.pubdate) || 0 : 0
      return pb - pa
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

  return (
    <Dialog open={Boolean(site)} onOpenChange={onOpenChange}>
      <DialogContent
        size="full"
        className="max-w-[1280px] h-[86vh] p-0 overflow-hidden"
      >
        {site && (
          <div className="flex flex-col h-full min-h-0">
            {/* 顶部精简头栏：站点身份 + 轻量化账号指标 + 编辑配置 */}
            <DialogHeader className="px-5 py-3.5 pr-12 flex flex-row flex-wrap items-center justify-between gap-3">
              <div className="flex items-center gap-2.5 min-w-0">
                <SiteFavicon site={site} size="sm" />
                <div className="min-w-0">
                  <div className="flex items-center gap-2">
                    <DialogTitle className="text-[15.5px] leading-5 truncate">{site.name}</DialogTitle>
                    {results.length > 0 && (
                      <Badge tone="neutral">{visibleItems.length}/{results.length}</Badge>
                    )}
                    <a
                      href={site.url}
                      target="_blank"
                      rel="noreferrer"
                      title="打开原站"
                      className="text-[var(--fg-muted)] hover:text-[var(--fg-primary)] transition-colors"
                    >
                      <ExternalLink className="h-3.5 w-3.5" />
                    </a>
                  </div>
                </div>
              </div>

              <div className="flex items-center gap-3 flex-wrap">
                {!site.public && userData && (
                  <div className="hidden lg:flex items-center gap-3 text-[11.5px] font-mono tabular-nums text-[var(--fg-muted)] mp-privacy">
                    <span className="inline-flex items-center gap-1">
                      <ArrowUp className="h-3 w-3 text-[var(--status-ok)]" />
                      <span className="text-[var(--fg-primary)]">{formatBytes(userData.upload || 0)}</span>
                    </span>
                    <span className="inline-flex items-center gap-1">
                      <ArrowDown className="h-3 w-3 text-[var(--status-info)]" />
                      <span>{formatBytes(userData.download || 0)}</span>
                    </span>
                    <span>分享率 {formatRatio(userData.ratio)}</span>
                    <span>做种 {userData.seeding}</span>
                  </div>
                )}

                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    onOpenChange(false)
                    onEditSite(site)
                  }}
                >
                  <Edit3 className="h-3.5 w-3.5" />
                  编辑配置
                </Button>
              </div>
            </DialogHeader>

            {/* 单行检索与快筛工作栏 */}
            <div className="px-5 py-2.5 border-b border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/45 flex flex-wrap items-center gap-2 shrink-0">
              <div className="flex items-center gap-1.5 flex-1 min-w-[220px] max-w-[380px]">
                <SearchInput
                  size="sm"
                  value={keyword}
                  onValueChange={setKeyword}
                  onKeyDown={e => {
                    if (e.key === 'Enter') void fetchSiteResources(site, keyword)
                  }}
                  placeholder={`在 ${site.name} 内检索种子资源...`}
                  aria-label={`在 ${site.name} 内检索种子资源`}
                  className="flex-1"
                />
                <Button
                  size="sm"
                  variant="primary"
                  loading={loading}
                  onClick={() => void fetchSiteResources(site, keyword)}
                >
                  <Search className="h-3.5 w-3.5" />
                  检索
                </Button>
              </div>

              {categories.length > 0 && (
                <Select
                  size="sm"
                  value={categoryFilter}
                  onValueChange={setCategoryFilter}
                  options={[
                    { value: 'all', label: '全部分类' },
                    ...categories.map(c => ({ value: c, label: c })),
                  ]}
                  className="w-[128px]"
                />
              )}

              <button
                type="button"
                onClick={() => setFreeOnly(v => !v)}
                className={cn(
                  'h-8 px-2.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer whitespace-nowrap',
                  freeOnly
                    ? 'bg-[var(--status-ok-soft)] text-[var(--status-ok)] border-[var(--status-ok)]/35'
                    : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-hairline)] hover:text-[var(--fg-primary)]',
                )}
              >
                仅 Free
              </button>

              <button
                type="button"
                onClick={() => setExcludeHR(v => !v)}
                className={cn(
                  'h-8 px-2.5 rounded-lg text-xs font-medium border transition-colors cursor-pointer whitespace-nowrap',
                  excludeHR
                    ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] border-[var(--accent-primary)]/35'
                    : 'bg-[var(--bg-surface)] text-[var(--fg-secondary)] border-[var(--border-hairline)] hover:text-[var(--fg-primary)]',
                )}
              >
                排除 H&amp;R
              </button>

              <Select
                size="sm"
                value={sortKey}
                onValueChange={v => setSortKey(v as ResourceSortKey)}
                options={[
                  { value: 'default', label: '默认顺序' },
                  { value: 'seeders', label: '按做种数' },
                  { value: 'size', label: '按体积' },
                  { value: 'pubdate', label: '按发布时间' },
                ]}
                className="w-[116px]"
              />

              <div className="flex items-center gap-1.5 ml-auto">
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
                    variant="ghost"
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
                  variant="ghost"
                  loading={loading}
                  onClick={() => void fetchSiteResources(site, keyword)}
                  title="刷新"
                >
                  <RefreshCw className="h-3.5 w-3.5" />
                </Button>
              </div>
            </div>

            {/* 宽屏全高种子数据表 */}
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
                  title={searchedOnce ? '未匹配到种子资源' : '输入关键词或直接刷新浏览'}
                  description={freeOnly || excludeHR || categoryFilter !== 'all' ? '尝试放宽上方筛选条件' : undefined}
                />
              ) : (
                <table className="w-full text-left border-collapse">
                  <thead className="sticky top-0 z-10 bg-[var(--bg-surface)] border-b border-[var(--mp-hairline)]">
                    <tr className="text-[11.5px] font-medium text-[var(--fg-muted)]">
                      <th className="w-10 pl-5 pr-1 py-2.5">
                        <Checkbox checked={allSelected} onCheckedChange={() => toggleAll()} aria-label="全选资源" />
                      </th>
                      <th className="px-3 py-2.5">种子标题与规格</th>
                      <th className="px-3 py-2.5 w-[112px] hidden md:table-cell">发布时间</th>
                      <th className="px-3 py-2.5 w-[160px] text-right">体积 / 做种</th>
                      <th className="pl-2 pr-5 py-2.5 w-[116px] text-right">操作</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--mp-hairline)]">
                    {visibleItems.map((ctx, idx) => {
                      const t = ctx.torrent_info
                      const key = getKey(ctx, idx)
                      const promo = getPromotionInfo(t)
                      const downloaded = Boolean(t.enclosure && downloadedEnclosures.has(t.enclosure))
                      const selected = selectedKeys.has(key)
                      const desc = cleanDesc(ctx.meta_info?.subtitle) || cleanDesc(t.description)
                      const cat = String((t as any)?.category || '').trim()
                      const timeText = t.date_elapsed?.trim() || (t.pubdate ? formatRelativeTime(t.pubdate) : '—')

                      return (
                        <tr
                          key={key}
                          onClick={() => onDownloadItems([ctx])}
                          className={cn(
                            'group cursor-pointer transition-colors hover:bg-[var(--tile-hover-bg)]/55',
                            selected && 'bg-[var(--accent-soft)]/30',
                          )}
                        >
                          <td className="pl-5 pr-1 py-3 align-top" onClick={e => e.stopPropagation()}>
                            <Checkbox
                              checked={selected}
                              onCheckedChange={() => {
                                setSelectedKeys(prev => {
                                  const next = new Set(prev)
                                  if (next.has(key)) next.delete(key)
                                  else next.add(key)
                                  return next
                                })
                              }}
                              aria-label={`选择 ${t.title}`}
                            />
                          </td>
                          <td className="px-3 py-3 min-w-0">
                            <div className="space-y-1">
                              <div className="text-[13px] font-medium text-[var(--fg-primary)] leading-[1.45] break-words [overflow-wrap:anywhere]">
                                {t.title}
                              </div>
                              {desc && (
                                <div className="text-[11.5px] text-[var(--fg-muted)] line-clamp-1 break-words [overflow-wrap:anywhere]">
                                  {desc}
                                </div>
                              )}
                              <div className="flex flex-wrap items-center gap-1 pt-0.5">
                                {promo && (
                                  <span
                                    className={cn(
                                      'inline-flex items-center h-5 px-1.5 rounded-[5px] text-[11px] font-semibold tabular-nums',
                                      getPromoCls(promo.kind),
                                    )}
                                  >
                                    {promo.label}
                                  </span>
                                )}
                                {t.freedate_diff && (
                                  <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px] tabular-nums">
                                    <Timer className="h-2.5 w-2.5" />
                                    {t.freedate_diff}
                                  </span>
                                )}
                                {t.hit_and_run && (
                                  <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-err-soft)] text-[var(--status-err)] text-[11px] font-semibold">
                                    <ShieldAlert className="h-2.5 w-2.5" />
                                    H&amp;R
                                  </span>
                                )}
                                {downloaded && (
                                  <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded-[5px] bg-[var(--status-ok-soft)] text-[var(--status-ok)] text-[11px] font-medium">
                                    <Check className="h-2.5 w-2.5" />
                                    已下载
                                  </span>
                                )}
                                {cat && (
                                  <span className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px]">
                                    {cat}
                                  </span>
                                )}
                                {Array.isArray(t.labels) &&
                                  t.labels.slice(0, 5).map((lb, li) => (
                                    <span
                                      key={`${lb}-${li}`}
                                      className="inline-flex items-center h-5 px-1.5 rounded-[5px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] text-[11px]"
                                    >
                                      {lb}
                                    </span>
                                  ))}
                              </div>
                            </div>
                          </td>
                          <td className="px-3 py-3 align-top hidden md:table-cell">
                            <div className="inline-flex items-center gap-1 text-[11.5px] font-mono text-[var(--fg-muted)] tabular-nums whitespace-nowrap">
                              <Clock className="h-3 w-3 shrink-0 opacity-70" />
                              <span>{timeText}</span>
                            </div>
                          </td>
                          <td className="px-3 py-3 align-top text-right">
                            <div className="flex flex-col items-end gap-1 font-mono text-[11.5px] tabular-nums">
                              <span className="inline-flex items-center gap-1 text-[var(--fg-primary)] font-medium whitespace-nowrap">
                                <HardDrive className="h-3 w-3 text-[var(--fg-muted)]" />
                                {t.size ? formatBytes(t.size) : '—'}
                              </span>
                              <div className="flex items-center gap-1.5">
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
                          <td className="pl-2 pr-5 py-3 align-top" onClick={e => e.stopPropagation()}>
                            <div className="flex items-center justify-end gap-1">
                              <Button
                                size="xs"
                                variant={downloaded ? 'secondary' : 'ghost'}
                                onClick={() => onDownloadItems([ctx])}
                                aria-label="下载"
                                title={downloaded ? '再次下载' : '下载'}
                                className="hover:bg-[var(--accent-soft)] hover:text-[var(--accent-text)]"
                              >
                                <Download className="h-3.5 w-3.5" />
                                下载
                              </Button>
                              {t.enclosure && (
                                <Button
                                  size="icon-xs"
                                  variant="ghost"
                                  onClick={() => {
                                    void navigator.clipboard?.writeText(t.enclosure || '')
                                    toast.info('已复制种子链接')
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
                                  className="h-6 w-6 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors"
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
