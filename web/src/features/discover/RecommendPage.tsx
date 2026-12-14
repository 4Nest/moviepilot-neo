import { useEffect, useMemo, useState } from 'react'
import { useQueries, useQuery } from '@tanstack/react-query'
import { AlertTriangle, CheckCheck, RefreshCw, SlidersHorizontal, Sparkles, XCircle } from 'lucide-react'
import {
  Badge,
  Button,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  EmptyState,
  HeaderTab,
  QueryErrorState,
  Switch,
  Well,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import type { SubscribeItem } from '@/lib/api/types'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import {
  type ExtendedMediaItem,
  MediaRail,
  buildSubscribedMediaKeySet,
  findMatchingSubscribe,
} from './MediaCard'
import { SubscribeSeasonDialog } from './SubscribeSeasonDialog'

export type RecommendTabKey = 'all' | 'movie' | 'tv' | 'anime' | 'rank'

export interface RecommendShelfConfig {
  id: string
  title: string
  apipath: string
  /** 当后端未独立注册旧路径时的平滑回退路径 */
  fallbackApiPath?: string
  source: string
  mediaType?: string
  category: Exclude<RecommendTabKey, 'all'>
  categories: RecommendTabKey[]
  moreHref: string
}

interface ExtraRecommendSource {
  name?: string
  api_path?: string
  type?: string
}

function buildBrowseHref(apipath: string, title: string): string {
  const sep = apipath.includes('?') ? '&' : '?'
  return `/browse/${apipath}${sep}title=${encodeURIComponent(title)}`
}

function makeShelf(
  id: string,
  title: string,
  apipath: string,
  source: string,
  category: Exclude<RecommendTabKey, 'all'>,
  mediaType?: string,
  fallbackApiPath?: string,
): RecommendShelfConfig {
  return {
    id,
    title,
    apipath,
    fallbackApiPath,
    source,
    mediaType,
    category,
    categories: ['all', category],
    moreHref: buildBrowseHref(apipath, title),
  }
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `recommendSources.ts` 全部 15 个内置横滑榜单。
 */
export const RECOMMEND_SHELVES: RecommendShelfConfig[] = [
  makeShelf('tmdb_trending', '流行趋势', 'recommend/tmdb_trending', 'tmdb', 'rank'),
  makeShelf('douban_showing', '正在热映', 'recommend/douban_showing', 'douban', 'movie', '电影'),
  makeShelf('bangumi_calendar', 'Bangumi 每日放送', 'recommend/bangumi_calendar', 'bangumi', 'anime', '电视剧'),
  makeShelf('anilist_trending', 'AniList 正在热播', 'anilist/trending', 'anilist', 'anime', '电视剧'),
  makeShelf(
    'anilist_popular_this_season',
    'AniList 本季热门',
    'anilist/popular-this-season',
    'anilist',
    'anime',
    '电视剧',
    'recommend/anilist_popular_this_season',
  ),
  makeShelf('tmdb_movies', 'TMDB 热门电影', 'recommend/tmdb_movies', 'tmdb', 'movie', '电影'),
  makeShelf(
    'tmdb_tvs',
    'TMDB 热门剧集',
    'recommend/tmdb_tvs?with_original_language=zh|en|ja|ko',
    'tmdb',
    'tv',
    '电视剧',
  ),
  makeShelf('douban_movie_hot', '豆瓣热门电影', 'recommend/douban_movie_hot', 'douban', 'movie', '电影'),
  makeShelf('douban_tv_hot', '豆瓣热门剧集', 'recommend/douban_tv_hot', 'douban', 'tv', '电视剧'),
  makeShelf('douban_tv_animation', '豆瓣热门动漫', 'recommend/douban_tv_animation', 'douban', 'anime', '电视剧'),
  makeShelf('douban_movies', '豆瓣最新电影', 'recommend/douban_movies', 'douban', 'movie', '电影'),
  makeShelf('douban_tvs', '豆瓣最新剧集', 'recommend/douban_tvs', 'douban', 'tv', '电视剧'),
  makeShelf('douban_movie_top250', '豆瓣电影 Top 250', 'recommend/douban_movie_top250', 'douban', 'rank', '电影'),
  makeShelf(
    'douban_tv_weekly_chinese',
    '豆瓣国产剧集榜',
    'recommend/douban_tv_weekly_chinese',
    'douban',
    'rank',
    '电视剧',
  ),
  makeShelf(
    'douban_tv_weekly_global',
    '豆瓣全球剧集榜',
    'recommend/douban_tv_weekly_global',
    'douban',
    'rank',
    '电视剧',
  ),
]

const RECOMMEND_TABS: Array<{ value: RecommendTabKey; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'movie', label: '电影' },
  { value: 'tv', label: '电视剧' },
  { value: 'anime', label: '动漫' },
  { value: 'rank', label: '榜单' },
]

const CATEGORY_LABEL: Record<Exclude<RecommendTabKey, 'all'>, string> = {
  movie: '电影',
  tv: '剧集',
  anime: '动漫',
  rank: '榜单',
}

const LOCAL_CONFIG_KEY = 'MP_RECOMMEND'
const LEGACY_HIDDEN_KEY = 'mp-neo-recommend-hidden-shelves'

function buildDefaultEnableConfig(shelves: RecommendShelfConfig[]): Record<string, boolean> {
  return Object.fromEntries(shelves.map(s => [s.title, true]))
}

function normalizeEnableConfig(value: unknown): Record<string, boolean> | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const entries = Object.entries(value as Record<string, unknown>)
  if (entries.length === 0) return null
  if (entries.some(([, enabled]) => typeof enabled !== 'boolean')) return null
  return Object.fromEntries(entries) as Record<string, boolean>
}

function mergeWithDefaults(
  raw: Record<string, boolean> | null,
  shelves: RecommendShelfConfig[],
): Record<string, boolean> {
  const base = buildDefaultEnableConfig(shelves)
  if (!raw) return base
  const next: Record<string, boolean> = { ...base }
  for (const shelf of shelves) {
    if (shelf.title in raw) {
      next[shelf.title] = raw[shelf.title]
    } else if (shelf.id in raw) {
      next[shelf.title] = raw[shelf.id]
    }
  }
  return next
}

function readLocalEnableConfig(shelves: RecommendShelfConfig[]): Record<string, boolean> {
  try {
    const raw = localStorage.getItem(LOCAL_CONFIG_KEY)
    if (raw) {
      const parsed = normalizeEnableConfig(JSON.parse(raw))
      if (parsed) return mergeWithDefaults(parsed, shelves)
      localStorage.removeItem(LOCAL_CONFIG_KEY)
    }
  } catch {
    // ignore corrupt cache
  }
  // 兼容旧版 hiddenIds 本地缓存迁移
  try {
    const legacy = localStorage.getItem(LEGACY_HIDDEN_KEY)
    if (legacy) {
      const arr = JSON.parse(legacy)
      if (Array.isArray(arr)) {
        const hiddenSet = new Set(arr.filter(x => typeof x === 'string'))
        return Object.fromEntries(shelves.map(s => [s.title, !hiddenSet.has(s.id)]))
      }
    }
  } catch {
    // ignore
  }
  return buildDefaultEnableConfig(shelves)
}

function writeLocalEnableConfig(cfg: Record<string, boolean>) {
  try {
    localStorage.setItem(LOCAL_CONFIG_KEY, JSON.stringify(cfg))
  } catch {
    // ignore
  }
}

function mapExtraCategory(rawType?: string): Exclude<RecommendTabKey, 'all'> {
  const t = (rawType || '').trim().toLowerCase()
  if (t.includes('电影') || t === 'movie') return 'movie'
  if (t.includes('电视') || t.includes('剧') || t === 'tv') return 'tv'
  if (t.includes('动漫') || t.includes('动画') || t === 'anime') return 'anime'
  return 'rank'
}

function isTvMedia(media: ExtendedMediaItem, fallbackType?: string): boolean {
  const raw = String(media.type || fallbackType || '').toLowerCase()
  return raw === 'tv' || raw.includes('电视') || raw.includes('剧') || raw.includes('动漫')
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `recommend.vue`：
 * 顶栏动态 HeaderTab（全部 / 电影 / 电视剧 / 动漫 / 榜单 + 右侧自定义内容按钮）+ 15 个内置横向滑动媒体轨道 + 扩展源合并；
 * 自定义推荐弹窗支持全选 / 全不选，持久化至 `/user/config/Recommend`（本地兜底）。
 */
export default function RecommendPage() {
  const [activeTab, setActiveTab] = useState<RecommendTabKey>('all')
  const [configOpen, setConfigOpen] = useState(false)
  const [enableConfig, setEnableConfig] = useState<Record<string, boolean>>(() =>
    readLocalEnableConfig(RECOMMEND_SHELVES),
  )
  const [draftConfig, setDraftConfig] = useState<Record<string, boolean>>(() =>
    readLocalEnableConfig(RECOMMEND_SHELVES),
  )
  const [savingConfig, setSavingConfig] = useState(false)
  const [discardConfigOpen, setDiscardConfigOpen] = useState(false)

  const [subTarget, setSubTarget] = useState<ExtendedMediaItem | null>(null)
  const [seasonSubTarget, setSeasonSubTarget] = useState<ExtendedMediaItem | null>(null)
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)

  // 拉取插件/扩展推荐源（若后端无扩展源则平滑回退内置 15 榜单）
  const extraSourcesQ = useQuery({
    queryKey: ['recommend', 'extra-sources'],
    queryFn: async () => {
      try {
        const res = await api.get<ExtraRecommendSource[] | { data?: ExtraRecommendSource[] }>('recommend/source')
        const list = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
        return list.filter(s => Boolean(s?.api_path && s?.name))
      } catch {
        return []
      }
    },
    staleTime: 10 * 60_000,
    retry: false,
  })

  const allShelves = useMemo<RecommendShelfConfig[]>(() => {
    const base = [...RECOMMEND_SHELVES]
    const extras = extraSourcesQ.data || []
    for (const src of extras) {
      if (!src.api_path || !src.name) continue
      if (base.some(item => item.apipath === src.api_path)) continue
      const cat = mapExtraCategory(src.type)
      base.push(
        makeShelf(
          `extra_${src.api_path}`,
          src.name,
          src.api_path,
          src.api_path.includes('douban')
            ? 'douban'
            : src.api_path.includes('bangumi')
              ? 'bangumi'
              : src.api_path.includes('anilist')
                ? 'anilist'
                : 'tmdb',
          cat,
          cat === 'movie' ? '电影' : cat === 'tv' || cat === 'anime' ? '电视剧' : undefined,
        ),
      )
    }
    return base
  }, [extraSourcesQ.data])

  // 从服务端 `/user/config/Recommend` 同步跨设备权威配置
  const remoteConfigQ = useQuery({
    queryKey: ['user', 'config', 'Recommend'],
    queryFn: async () => {
      try {
        const res = await api.get<{ success?: boolean; data?: { value?: unknown } }>('user/config/Recommend')
        return normalizeEnableConfig(res?.data?.value ?? res)
      } catch {
        return null
      }
    },
    staleTime: 5 * 60_000,
    retry: false,
  })

  useEffect(() => {
    if (!remoteConfigQ.data) return
    const merged = mergeWithDefaults(remoteConfigQ.data, allShelves)
    setEnableConfig(merged)
    writeLocalEnableConfig(merged)
  }, [remoteConfigQ.data, allShelves])

  const subscribesQ = useQuery({
    queryKey: ['subscribe', 'list', 'for-cards'],
    queryFn: async () => {
      const res = await api.get<SubscribeItem[]>('subscribe/')
      return Array.isArray(res) ? res : []
    },
    staleTime: 60_000,
    retry: false,
  })

  const subscribedKeys = useMemo(() => buildSubscribedMediaKeySet(subscribesQ.data), [subscribesQ.data])

  const visibleShelves = useMemo(
    () =>
      allShelves.filter(
        shelf => shelf.categories.includes(activeTab) && (enableConfig[shelf.title] ?? true),
      ),
    [allShelves, activeTab, enableConfig],
  )

  const shelfQueries = useQueries({
    queries: visibleShelves.map(shelf => ({
      queryKey: ['recommend', 'shelf', shelf.id, shelf.apipath],
      queryFn: async () => {
        try {
          const res = await api.get<ExtendedMediaItem[] | { data?: ExtendedMediaItem[] }>(shelf.apipath)
          return Array.isArray(res) ? res : res?.data || []
        } catch (err) {
          if (shelf.fallbackApiPath) {
            const fallbackRes = await api.get<ExtendedMediaItem[] | { data?: ExtendedMediaItem[] }>(
              shelf.fallbackApiPath,
            )
            return Array.isArray(fallbackRes) ? fallbackRes : fallbackRes?.data || []
          }
          throw err
        }
      },
      staleTime: 5 * 60_000,
      retry: false,
    })),
  })

  const openConfigDialog = () => {
    setDraftConfig(mergeWithDefaults(enableConfig, allShelves))
    setConfigOpen(true)
  }

  const persistConfig = async (nextConfig: Record<string, boolean>, closeAfter = true) => {
    setSavingConfig(true)
    try {
      const res = await api.post('user/config/Recommend', nextConfig)
      assertApiSuccess(res, '保存推荐榜单配置失败')
      setEnableConfig(nextConfig)
      writeLocalEnableConfig(nextConfig)
      toast.success('推荐榜单配置已保存')
      if (closeAfter) setConfigOpen(false)
    } catch (err) {
      // 网络或后端异常时同步写入本地兜底并提示
      setEnableConfig(nextConfig)
      writeLocalEnableConfig(nextConfig)
      const detail = err instanceof Error && err.message.trim() ? err.message.trim() : '云端保存失败'
      toast.error(`${detail}，已暂存至本地`)
      if (closeAfter) setConfigOpen(false)
    } finally {
      setSavingConfig(false)
    }
  }

  const handleSelectAll = () => {
    setDraftConfig(Object.fromEntries(allShelves.map(s => [s.title, true])))
  }

  const handleSelectNone = () => {
    setDraftConfig(Object.fromEntries(allShelves.map(s => [s.title, false])))
  }

  const handleResetAll = () => {
    const allEnabled = buildDefaultEnableConfig(allShelves)
    void persistConfig(allEnabled, false)
  }

  const enabledDraftCount = useMemo(
    () => allShelves.filter(s => draftConfig[s.title] ?? true).length,
    [allShelves, draftConfig],
  )

  const isConfigDirty = useMemo(
    () => allShelves.some(s => (draftConfig[s.title] ?? true) !== (enableConfig[s.title] ?? true)),
    [allShelves, draftConfig, enableConfig],
  )

  const handleConfigDialogOpenChange = (next: boolean) => {
    if (savingConfig) return
    if (!next && isConfigDirty) {
      setDiscardConfigOpen(true)
      return
    }
    setConfigOpen(next)
  }

  const allLoadedError =
    visibleShelves.length > 0 &&
    shelfQueries.every(q => !q.isLoading && q.isError)
  const firstShelfError = shelfQueries.find(q => q.isError)?.error
  const anyShelfFetching = shelfQueries.some(q => q.isFetching)

  const allLoadedEmpty =
    visibleShelves.length > 0 &&
    !allLoadedError &&
    shelfQueries.every(q => !q.isLoading && !q.isError && (!q.data || q.data.length === 0))

  return (
    <div className="space-y-6">
      <h1 className="sr-only">推荐榜单</h1>
      {/* 顶栏第二行动态 HeaderTab */}
      <HeaderTab
        items={RECOMMEND_TABS}
        value={activeTab}
        onChange={v => setActiveTab(v as RecommendTabKey)}
        append={
          <Button
            variant="secondary"
            size="sm"
            aria-label="自定义推荐内容"
            onClick={openConfigDialog}
            className="h-[32px]"
          >
            <SlidersHorizontal className="h-3.5 w-3.5" />
            <span className="hidden sm:inline">自定义内容</span>
          </Button>
        }
      />

      {visibleShelves.length === 0 ? (
        <EmptyState
          icon={<Sparkles className="h-8 w-8" />}
          title="当前分类下没有启用的推荐榜单"
          description="可在右上角「自定义内容」中重新勾选榜单，或直接恢复全部默认推荐。"
          action={
            <Button variant="secondary" size="sm" onClick={handleResetAll} loading={savingConfig}>
              恢复全部推荐榜单
            </Button>
          }
        />
      ) : allLoadedError ? (
        <QueryErrorState
          title="加载推荐榜单失败"
          error={firstShelfError}
          retrying={anyShelfFetching}
          onRetry={() => {
            for (const q of shelfQueries) {
              void q.refetch()
            }
          }}
        />
      ) : allLoadedEmpty ? (
        <EmptyState
          icon={<Sparkles className="h-8 w-8" />}
          title="暂无可展示的推荐内容"
          description="请确认元数据服务凭证（TMDB / 豆瓣 / Bangumi / AniList）配置正确且网络连通。"
        />
      ) : (
        <div className="space-y-6">
          {visibleShelves.map((shelf, index) => {
            const q = shelfQueries[index]
            if (q?.isError && (!q.data || q.data.length === 0)) {
              const errMsg =
                q.error instanceof Error && q.error.message.trim()
                  ? q.error.message.trim()
                  : '上游数据源响应异常或超时'
              return (
                <section key={shelf.id} className="space-y-2">
                  <div className="flex items-center justify-between gap-3">
                    <h2 className="text-[16px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)]">
                      {shelf.title}
                    </h2>
                  </div>
                  <div className="mp-well px-3.5 py-2.5 flex items-center justify-between gap-3 text-xs">
                    <span className="inline-flex items-center gap-2 text-[var(--fg-secondary)] min-w-0">
                      <AlertTriangle className="h-3.5 w-3.5 text-[var(--status-err)] shrink-0" />
                      <span className="truncate">加载失败：{errMsg}</span>
                    </span>
                    <Button
                      size="xs"
                      variant="secondary"
                      loading={q.isFetching}
                      onClick={() => void q.refetch()}
                      className="mp-touch-target shrink-0"
                    >
                      {!q.isFetching && <RefreshCw className="h-3 w-3" />}
                      重试
                    </Button>
                  </div>
                </section>
              )
            }
            return (
              <MediaRail
                key={shelf.id}
                title={shelf.title}
                moreHref={shelf.moreHref}
                items={q?.data || []}
                loading={Boolean(q?.isLoading)}
                fallbackSource={shelf.source}
                fallbackType={shelf.mediaType}
                subscribedKeys={subscribedKeys}
                onSubscribe={media => {
                  const matched = findMatchingSubscribe(media, subscribesQ.data)
                  if (matched) {
                    setSubTarget(null)
                    setSeasonSubTarget(null)
                    setEditingSub(matched)
                  } else if (isTvMedia(media, shelf.mediaType)) {
                    setEditingSub(null)
                    setSubTarget(null)
                    setSeasonSubTarget(media)
                  } else {
                    setEditingSub(null)
                    setSeasonSubTarget(null)
                    setSubTarget(media)
                  }
                }}
              />
            )
          })}
        </div>
      )}

      {/* 自定义推荐内容弹窗：支持全选 / 全不选并持久化 /user/config/Recommend（带脏态关闭保护） */}
      <Dialog open={configOpen} onOpenChange={handleConfigDialogOpenChange}>
        <DialogContent size="md">
          <DialogHeader>
            <div className="flex items-center justify-between gap-3 pr-6">
              <DialogTitle>自定义推荐内容</DialogTitle>
              <Badge tone="accent">
                已启用 {enabledDraftCount} / {allShelves.length}
              </Badge>
            </div>
          </DialogHeader>
          <DialogBody className="space-y-3">
            <div className="flex items-center justify-between gap-2 text-xs text-[var(--fg-muted)]">
              <span>选择要在推荐页显示的榜单内容</span>
              <div className="flex items-center gap-1.5">
                <Button variant="ghost" size="xs" onClick={handleSelectAll}>
                  <CheckCheck className="h-3.5 w-3.5" />
                  全选
                </Button>
                <Button variant="ghost" size="xs" onClick={handleSelectNone}>
                  <XCircle className="h-3.5 w-3.5" />
                  全不选
                </Button>
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 max-h-[55vh] overflow-y-auto pr-0.5">
              {allShelves.map(shelf => {
                const enabled = draftConfig[shelf.title] ?? true
                return (
                  <Well key={shelf.id} padding="xs" className="flex items-center justify-between gap-2.5">
                    <div className="min-w-0 flex items-center gap-2">
                      <Badge tone="neutral" className="shrink-0">
                        {CATEGORY_LABEL[shelf.category]}
                      </Badge>
                      <span className="text-[13px] text-[var(--fg-primary)] truncate" title={shelf.title}>
                        {shelf.title}
                      </span>
                    </div>
                    <Switch
                      checked={enabled}
                      aria-label={`启用推荐榜单：${shelf.title}`}
                      onCheckedChange={checked =>
                        setDraftConfig(prev => ({
                          ...prev,
                          [shelf.title]: checked,
                        }))
                      }
                    />
                  </Well>
                )
              })}
            </div>
          </DialogBody>
          <DialogFooter>
            <Button
              variant="ghost"
              size="sm"
              onClick={() => handleConfigDialogOpenChange(false)}
              disabled={savingConfig}
            >
              取消
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={savingConfig}
              onClick={() => void persistConfig(draftConfig, true)}
            >
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <DangerConfirmDialog
        open={discardConfigOpen}
        onOpenChange={setDiscardConfigOpen}
        title="放弃未保存的榜单配置？"
        description="您对推荐榜单显示项的修改尚未保存，关闭弹窗将还原为当前已生效配置。"
        confirmText="放弃修改"
        cancelText="继续编辑"
        onConfirm={() => {
          setDiscardConfigOpen(false)
          setConfigOpen(false)
        }}
      />

      {/* 一键订阅电影 / 编辑已有订阅弹窗 */}
      <SubscribeFormDialog
        open={Boolean(subTarget || editingSub)}
        onOpenChange={open => {
          if (!open) {
            setSubTarget(null)
            setEditingSub(null)
          }
        }}
        subscribe={editingSub}
        media={editingSub ? undefined : subTarget || undefined}
      />

      {/* 电视剧分季多选订阅弹窗 */}
      <SubscribeSeasonDialog
        open={Boolean(seasonSubTarget)}
        onOpenChange={open => {
          if (!open) setSeasonSubTarget(null)
        }}
        media={seasonSubTarget}
        subscribes={subscribesQ.data}
      />
    </div>
  )
}
