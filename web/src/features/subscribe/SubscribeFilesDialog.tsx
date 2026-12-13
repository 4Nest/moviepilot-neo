import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  CheckCircle2,
  Clock,
  Copy,
  Download,
  Film,
  FolderOpen,
  HardDrive,
  RefreshCw,
  Server,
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
  EmptyState,
  Skeleton,
  StatusDot,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import { formatMediaServerTypeLabel, formatStorageLabel } from '@/lib/displayLabels'
import type { SubscribeItem } from '@/lib/api/types'
import { formatEpisodesLabel, getSubscribeStateMeta } from './normalizeSubscribe'
import { formatSeasonBadge } from './subscribeHelpers'

interface SubscribeDownloadFileView {
  torrent_title?: string
  site_name?: string
  downloader?: string
  hash?: string
  file_path?: string
}

interface SubscribeLibraryFileView {
  storage?: string
  file_path?: string
  server?: string
  server_type?: string
  itemid?: string
}

interface SubscribeEpisodeFilesView {
  title?: string
  description?: string
  backdrop?: string
  download?: SubscribeDownloadFileView[]
  library?: SubscribeLibraryFileView[]
}

interface SubscribeFilesResponse {
  subscribe?: SubscribeItem
  episodes?: Record<string, SubscribeEpisodeFilesView>
  summary?: {
    total_episodes?: number
    downloaded_count?: number
    library_count?: number
    missing_count?: number
    missing_episodes?: number[]
  }
}

type EpisodeFilter = 'all' | 'library' | 'download' | 'missing'

interface EpisodeSlot {
  episode: number
  label: string
  title: string
  download: SubscribeDownloadFileView[]
  library: SubscribeLibraryFileView[]
  status: 'library' | 'download' | 'missing'
}

export interface SubscribeFilesDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  subscribe: SubscribeItem | null
}

function copyPathToClipboard(path?: string) {
  if (!path) return
  void copyTextToClipboard(path).then(ok => {
    if (ok) {
      toast.success('已复制文件路径')
    } else {
      toast.error('复制失败，请手动选中复制')
    }
  })
}

/**
 * 1:1 复刻老 Neo `SubscribeFilesDialog.vue` 订阅文件统计弹窗：
 * 调用 `GET /api/v1/subscribe/files/{id}` 展示逐集文件分布（下载目录 / 媒体库）、路径一键复制与缺集汇总。
 */
export function SubscribeFilesDialog({ open, onOpenChange, subscribe }: SubscribeFilesDialogProps) {
  const [epFilter, setEpFilter] = useState<EpisodeFilter>('all')
  const [selectedEp, setSelectedEp] = useState<number | null>(null)
  const [fileTab, setFileTab] = useState<'library' | 'download'>('library')

  const filesQuery = useQuery({
    queryKey: ['subscribe', 'files', subscribe?.id],
    queryFn: async () => {
      if (!subscribe?.id) return null
      return api.get<SubscribeFilesResponse>(`subscribe/files/${subscribe.id}`)
    },
    enabled: open && Boolean(subscribe?.id),
    staleTime: 15_000,
  })

  useEffect(() => {
    if (!open) return
    setEpFilter('all')
    setSelectedEp(null)
    setFileTab('library')
  }, [open, subscribe?.id])

  const detailSub = filesQuery.data?.subscribe || subscribe
  const isMovie = detailSub?.type === '电影'

  const episodeSlots = useMemo<EpisodeSlot[]>(() => {
    const rawMap = filesQuery.data?.episodes || {}
    return Object.entries(rawMap)
      .map(([key, val]) => {
        const epNum = Number(key)
        const download = Array.isArray(val?.download) ? val.download : []
        const library = Array.isArray(val?.library) ? val.library : []
        const status: EpisodeSlot['status'] =
          library.length > 0 ? 'library' : download.length > 0 ? 'download' : 'missing'
        return {
          episode: Number.isFinite(epNum) ? epNum : 0,
          label: isMovie ? '正片' : `E${String(epNum).padStart(2, '0')}`,
          title: val?.title || (isMovie ? detailSub?.name || '电影正片' : `第 ${epNum} 集`),
          download,
          library,
          status,
        }
      })
      .sort((a, b) => a.episode - b.episode)
  }, [filesQuery.data?.episodes, isMovie, detailSub?.name])

  const filteredSlots = useMemo(() => {
    if (epFilter === 'all') return episodeSlots
    return episodeSlots.filter(slot => slot.status === epFilter)
  }, [episodeSlots, epFilter])

  useEffect(() => {
    if (filteredSlots.length === 0) {
      setSelectedEp(null)
      return
    }
    if (selectedEp === null || !filteredSlots.some(s => s.episode === selectedEp)) {
      setSelectedEp(filteredSlots[0].episode)
    }
  }, [filteredSlots, selectedEp])

  const activeSlot = useMemo(
    () => filteredSlots.find(s => s.episode === selectedEp) || filteredSlots[0] || null,
    [filteredSlots, selectedEp],
  )

  // 自动优先展示有文件的 Tab
  useEffect(() => {
    if (!activeSlot) return
    if (fileTab === 'library' && activeSlot.library.length === 0 && activeSlot.download.length > 0) {
      setFileTab('download')
    } else if (fileTab === 'download' && activeSlot.download.length === 0 && activeSlot.library.length > 0) {
      setFileTab('library')
    }
  }, [activeSlot, fileTab])

  const summary = filesQuery.data?.summary
  const totalCount = summary?.total_episodes ?? episodeSlots.length
  const downloadedCount = summary?.downloaded_count ?? episodeSlots.filter(s => s.download.length > 0).length
  const libraryCount = summary?.library_count ?? episodeSlots.filter(s => s.library.length > 0).length
  const missingEpisodes = useMemo(
    () =>
      Array.isArray(summary?.missing_episodes)
        ? summary.missing_episodes
        : episodeSlots.filter(s => s.status === 'missing').map(s => s.episode),
    [summary?.missing_episodes, episodeSlots],
  )
  const missingCount = summary?.missing_count ?? missingEpisodes.length
  const missingLabel = formatEpisodesLabel(missingEpisodes)
  const stateMeta = getSubscribeStateMeta(detailSub?.state)
  const seasonBadge = formatSeasonBadge(detailSub?.season, detailSub?.type)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="xl" className="max-w-4xl">
        <DialogHeader>
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              {detailSub?.poster ? (
                <img
                  src={detailSub.poster}
                  alt={detailSub.name}
                  loading="lazy"
                  decoding="async"
                  className="w-9 aspect-[2/3] rounded object-cover border border-[var(--mp-hairline)] shrink-0"
                />
              ) : (
                <span className="h-9 w-9 rounded-lg bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                  <FolderOpen className="h-4.5 w-4.5" />
                </span>
              )}
              <div className="min-w-0">
                <div className="flex items-center gap-1.5 flex-wrap">
                  <DialogTitle className="truncate">订阅文件 · {detailSub?.name || ''}</DialogTitle>
                  {seasonBadge && <Badge tone="accent">{seasonBadge}</Badge>}
                  <Badge tone={stateMeta.badgeTone}>{stateMeta.label}</Badge>
                </div>
                <DialogDescription className="truncate">
                  逐集核对下载目录与媒体库入库路径，快速定位缺集
                </DialogDescription>
              </div>
            </div>
            <Button
              size="xs"
              variant="secondary"
              disabled={filesQuery.isFetching}
              onClick={() => void filesQuery.refetch()}
              className="shrink-0"
            >
              <RefreshCw className={cn('h-3 w-3', filesQuery.isFetching && 'animate-spin')} />
              刷新
            </Button>
          </div>
        </DialogHeader>

        <DialogBody className="space-y-4">
          {filesQuery.isLoading ? (
            <div className="space-y-3">
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                <Skeleton className="h-16 rounded-xl" />
                <Skeleton className="h-16 rounded-xl" />
                <Skeleton className="h-16 rounded-xl" />
              </div>
              <Skeleton className="h-64 rounded-xl" />
            </div>
          ) : filesQuery.isError ? (
            <EmptyState
              icon={<FolderOpen className="h-8 w-8" />}
              title="加载订阅文件统计失败"
              description={filesQuery.error instanceof Error ? filesQuery.error.message : '请稍后重试'}
              action={
                <Button size="sm" variant="secondary" onClick={() => void filesQuery.refetch()}>
                  重新加载
                </Button>
              }
            />
          ) : (
            <>
              {/* 顶部 3 格统计汇总 */}
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                <div className="mp-well p-3 flex items-center justify-between gap-2">
                  <div>
                    <div className="text-[11px] text-[var(--fg-muted)]">已入库（媒体库）</div>
                    <div className="mt-0.5 text-lg font-semibold tabular-nums text-[var(--status-ok)]">
                      {libraryCount}
                      <span className="text-xs font-normal text-[var(--fg-muted)]"> / {totalCount}</span>
                    </div>
                  </div>
                  <CheckCircle2 className="h-5 w-5 text-[var(--status-ok)] opacity-80 shrink-0" />
                </div>

                <div className="mp-well p-3 flex items-center justify-between gap-2">
                  <div>
                    <div className="text-[11px] text-[var(--fg-muted)]">下载目录命中</div>
                    <div className="mt-0.5 text-lg font-semibold tabular-nums text-[var(--status-info)]">
                      {downloadedCount}
                      <span className="text-xs font-normal text-[var(--fg-muted)]"> / {totalCount}</span>
                    </div>
                  </div>
                  <Download className="h-5 w-5 text-[var(--status-info)] opacity-80 shrink-0" />
                </div>

                <div className="mp-well p-3 flex items-center justify-between gap-2">
                  <div className="min-w-0">
                    <div className="text-[11px] text-[var(--fg-muted)]">缺失集数</div>
                    <div className="mt-0.5 flex items-baseline gap-1.5">
                      <span
                        className={cn(
                          'text-lg font-semibold tabular-nums',
                          missingCount > 0 ? 'text-[var(--status-warn)]' : 'text-[var(--fg-primary)]',
                        )}
                      >
                        {missingCount}
                      </span>
                      {!isMovie && missingLabel && (
                        <span
                          className="text-[11px] font-mono text-[var(--status-warn)] truncate"
                          title={missingLabel}
                        >
                          {missingLabel}
                        </span>
                      )}
                    </div>
                  </div>
                  <Clock className="h-5 w-5 text-[var(--status-warn)] opacity-80 shrink-0" />
                </div>
              </div>

              {/* 状态筛选条 */}
              {episodeSlots.length > 0 && (
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="mp-tab-groove inline-flex items-center gap-0.5">
                    {(
                      [
                        { id: 'all', label: `全部 (${episodeSlots.length})` },
                        { id: 'library', label: `已入库 (${libraryCount})` },
                        {
                          id: 'download',
                          label: `仅下载 (${episodeSlots.filter(s => s.status === 'download').length})`,
                        },
                        { id: 'missing', label: `缺失 (${missingCount})` },
                      ] as const
                    ).map(tab => (
                      <button
                        key={tab.id}
                        type="button"
                        onClick={() => setEpFilter(tab.id)}
                        className={cn(
                          'h-7 px-2.5 rounded-[6px] text-xs font-medium cursor-pointer border transition-colors',
                          epFilter === tab.id
                            ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                            : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                        )}
                      >
                        {tab.label}
                      </button>
                    ))}
                  </div>
                </div>
              )}

              {/* 双栏逐集文件明细 */}
              {filteredSlots.length === 0 ? (
                <EmptyState
                  icon={<Film className="h-7 w-7" />}
                  title="当前筛选下无集数记录"
                  description="可切换到其他状态分组或刷新订阅文件统计"
                  className="py-10"
                />
              ) : (
                <div className="grid grid-cols-1 md:grid-cols-12 gap-3.5 min-h-[280px]">
                  {/* 左栏：逐集槽位列表 */}
                  <div className="md:col-span-4 mp-well p-1.5 max-h-[380px] overflow-y-auto space-y-1">
                    {filteredSlots.map(slot => {
                      const active = activeSlot?.episode === slot.episode
                      const dotStatus =
                        slot.status === 'library' ? 'ok' : slot.status === 'download' ? 'accent' : 'warn'
                      return (
                        <button
                          key={slot.episode}
                          type="button"
                          onClick={() => setSelectedEp(slot.episode)}
                          className={cn(
                            'w-full px-2.5 py-2 rounded-lg text-left flex items-center justify-between gap-2 transition-colors cursor-pointer',
                            active
                              ? 'bg-[var(--bg-surface)] text-[var(--fg-primary)] [box-shadow:var(--mp-tab-active-shadow)]'
                              : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          <div className="flex items-center gap-2 min-w-0">
                            <StatusDot status={dotStatus} />
                            <span className="font-mono text-xs font-semibold shrink-0">{slot.label}</span>
                            <span className="text-xs truncate">{slot.title}</span>
                          </div>
                          <span className="text-[10.5px] font-mono tabular-nums text-[var(--fg-muted)] shrink-0">
                            库 {slot.library.length} · 下 {slot.download.length}
                          </span>
                        </button>
                      )
                    })}
                  </div>

                  {/* 右栏：当前选中集的文件分布 */}
                  <div className="md:col-span-8 mp-well p-3.5 flex flex-col gap-3">
                    {activeSlot && (
                      <>
                        <div className="flex items-center justify-between gap-2 flex-wrap border-b border-[var(--mp-hairline)] pb-2.5">
                          <div className="flex items-center gap-2 min-w-0">
                            <Badge tone="accent" className="font-mono">
                              {activeSlot.label}
                            </Badge>
                            <span className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate">
                              {activeSlot.title}
                            </span>
                          </div>

                          <div className="mp-tab-groove inline-flex items-center gap-0.5">
                            <button
                              type="button"
                              onClick={() => setFileTab('library')}
                              className={cn(
                                'h-7 px-2.5 rounded-[6px] text-xs font-medium cursor-pointer border transition-colors',
                                fileTab === 'library'
                                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                                  : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                              )}
                            >
                              媒体库 ({activeSlot.library.length})
                            </button>
                            <button
                              type="button"
                              onClick={() => setFileTab('download')}
                              className={cn(
                                'h-7 px-2.5 rounded-[6px] text-xs font-medium cursor-pointer border transition-colors',
                                fileTab === 'download'
                                  ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)]'
                                  : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                              )}
                            >
                              下载目录 ({activeSlot.download.length})
                            </button>
                          </div>
                        </div>

                        <div className="flex-1 overflow-y-auto max-h-[300px] space-y-2">
                          {fileTab === 'library' ? (
                            activeSlot.library.length === 0 ? (
                              <EmptyState
                                title="该集暂无媒体库文件"
                                description="尚未整理入库或媒体服务器尚未扫描到该集"
                                className="py-8"
                              />
                            ) : (
                              activeSlot.library.map((lf, idx) => (
                                <div
                                  key={`${lf.file_path || lf.itemid || idx}-${idx}`}
                                  className="mp-well bg-[var(--bg-surface)] p-3 space-y-1.5"
                                >
                                  <div className="flex items-center justify-between gap-2">
                                    <div className="flex items-center gap-1.5 flex-wrap">
                                      <Badge tone="ok" className="gap-1">
                                        {lf.server ? <Server className="h-2.5 w-2.5" /> : <HardDrive className="h-2.5 w-2.5" />}
                                        {lf.server ? formatMediaServerTypeLabel(lf.server) : formatStorageLabel(lf.storage)}
                                      </Badge>
                                      {lf.server_type && (
                                        <Badge tone="neutral">{formatMediaServerTypeLabel(lf.server_type)}</Badge>
                                      )}
                                      {lf.itemid && (
                                        <span className="text-[10.5px] font-mono text-[var(--fg-muted)]">
                                          ID: {lf.itemid}
                                        </span>
                                      )}
                                    </div>
                                    {lf.file_path && (
                                      <Button
                                        size="xs"
                                        variant="ghost"
                                        onClick={() => copyPathToClipboard(lf.file_path)}
                                      >
                                        <Copy className="h-3 w-3" />
                                        复制路径
                                      </Button>
                                    )}
                                  </div>
                                  <div className="text-xs font-mono text-[var(--fg-secondary)] break-all leading-relaxed">
                                    {lf.file_path || '（媒体服务器未返回本地路径）'}
                                  </div>
                                </div>
                              ))
                            )
                          ) : activeSlot.download.length === 0 ? (
                            <EmptyState
                              title="该集暂无下载目录记录"
                              description="尚未通过本系统下载过该集或下载记录已被清理"
                              className="py-8"
                            />
                          ) : (
                            activeSlot.download.map((df, idx) => (
                              <div
                                key={`${df.hash || df.file_path || idx}-${idx}`}
                                className="mp-well bg-[var(--bg-surface)] p-3 space-y-1.5"
                              >
                                <div className="flex items-center justify-between gap-2">
                                  <div className="flex items-center gap-1.5 flex-wrap">
                                    {df.site_name && <Badge tone="accent">{df.site_name}</Badge>}
                                    {df.downloader && <Badge tone="neutral">{df.downloader}</Badge>}
                                    {df.hash && (
                                      <span className="text-[10.5px] font-mono text-[var(--fg-muted)]">
                                        {df.hash.slice(0, 10)}
                                      </span>
                                    )}
                                  </div>
                                  {df.file_path && (
                                    <Button
                                      size="xs"
                                      variant="ghost"
                                      onClick={() => copyPathToClipboard(df.file_path)}
                                    >
                                      <Copy className="h-3 w-3" />
                                      复制路径
                                    </Button>
                                  )}
                                </div>
                                {df.torrent_title && (
                                  <div className="text-xs font-medium text-[var(--fg-primary)] break-all">
                                    {df.torrent_title}
                                  </div>
                                )}
                                <div className="text-xs font-mono text-[var(--fg-secondary)] break-all leading-relaxed">
                                  {df.file_path || '—'}
                                </div>
                              </div>
                            ))
                          )}
                        </div>
                      </>
                    )}
                  </div>
                </div>
              )}
            </>
          )}
        </DialogBody>

        <DialogFooter>
          <Button size="sm" variant="ghost" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
