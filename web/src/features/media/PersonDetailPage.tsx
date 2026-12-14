import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { ArrowLeft, Calendar, Film, MapPin, User } from 'lucide-react'
import {
  Badge,
  Button,
  EmptyState,
  ProgressiveGrid,
  QueryErrorState,
  Skeleton,
  Well,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { formatDepartmentLabel } from '@/lib/displayLabels'
import { resolveMediaImageUrl } from '@/lib/mediaImage'
import type { MediaItem, PersonItem, SubscribeItem } from '@/lib/api/types'
import { SubscribeFormDialog } from '@/features/subscribe/SubscribeFormDialog'
import {
  type ExtendedMediaItem,
  MediaCard,
  buildSubscribedMediaKeySet,
  findMatchingSubscribe,
  isMediaInSubscribedSet,
  normalizeMediaTypeText,
  resolveMediaRouteId,
} from '@/features/discover/MediaCard'
import { SubscribeSeasonDialog } from '@/features/discover/SubscribeSeasonDialog'
import { useUIStore } from '@/stores/uiStore'

interface ExtendedPersonItem extends PersonItem {
  deathday?: string
  avatar?: string
  images?: { large?: string; medium?: string }
  credits?: MediaItem[]
}

function resolvePersonImageUrl(raw?: string | null, size: 'w342' | 'w500' = 'w500'): string | undefined {
  return resolveMediaImageUrl(raw, size)
}

function unwrapPersonPayload(res: unknown): ExtendedPersonItem | null {
  if (!res || typeof res !== 'object') return null
  const rec = res as Record<string, unknown>
  const inner = rec.data && typeof rec.data === 'object' && !Array.isArray(rec.data) ? rec.data : rec
  const obj = inner as ExtendedPersonItem
  if (!obj.id && !obj.name && !obj.biography) return null
  return {
    ...obj,
    profile_path: resolvePersonImageUrl(obj.profile_path || obj.avatar || obj.images?.large || obj.images?.medium),
  }
}

function normalizeCreditWorks(res: unknown, fallbackSource: string): ExtendedMediaItem[] {
  let list: unknown[] = []
  if (Array.isArray(res)) {
    list = res
  } else if (res && typeof res === 'object') {
    const rec = res as Record<string, unknown>
    if (Array.isArray(rec.data)) list = rec.data
    else if (Array.isArray(rec.items)) list = rec.items
    else if (Array.isArray(rec.cast) || Array.isArray(rec.crew)) {
      list = [...(Array.isArray(rec.cast) ? rec.cast : []), ...(Array.isArray(rec.crew) ? rec.crew : [])]
    }
  }

  const out: ExtendedMediaItem[] = []
  const seen = new Set<string>()
  for (const entry of list) {
    if (!entry || typeof entry !== 'object') continue
    const raw = entry as Partial<ExtendedMediaItem> & {
      id?: number | string
      name?: string
      original_name?: string
      media_type?: string
    }
    const title = (raw.title || raw.name || raw.original_title || raw.original_name || '').trim()
    if (!title) continue
    const tmdbId =
      typeof raw.tmdb_id === 'number' && raw.tmdb_id > 0
        ? raw.tmdb_id
        : typeof raw.id === 'number' && raw.id > 0
          ? raw.id
          : undefined
    const rawDate = raw.release_date || raw.first_air_date || ''
    const year = raw.year || (typeof rawDate === 'string' && rawDate.length >= 4 ? rawDate.slice(0, 4) : undefined)
    const mtype = raw.type
      ? raw.type
      : raw.media_type === 'tv'
        ? '电视剧'
        : raw.media_type === 'movie'
          ? '电影'
          : '电影'

    const key = tmdbId ? `tmdb:${tmdbId}:${mtype}` : `${title.toLowerCase()}::${year || ''}`
    if (seen.has(key)) continue
    seen.add(key)

    out.push({
      ...raw,
      source: raw.source || fallbackSource,
      type: mtype,
      title,
      year,
      tmdb_id: tmdbId,
      poster_path: resolvePersonImageUrl(raw.poster_path),
      backdrop_path: resolvePersonImageUrl(raw.backdrop_path),
    })
  }
  return out
}

/**
 * 1:1 复刻旧版 MoviePilot-Neo `PersonDetailView.vue`：
 * 顶部人物头（9rem 2:3 肖像 + 姓名 1.625rem/700 + 生日·出生地 + 别名）
 * + 中部 .mp-well 简介 + 下方 ProgressiveGrid 参演作品墙（复用 MediaCard）。
 */
export default function PersonDetailPage() {
  const { id = '' } = useParams()
  const [params] = useSearchParams()
  const navigate = useNavigate()
  const privacyMode = useUIStore(s => s.privacyMode)
  const [bioExpanded, setBioExpanded] = useState(false)
  const [avatarError, setAvatarError] = useState(false)
  const [subTarget, setSubTarget] = useState<ExtendedMediaItem | null>(null)
  const [editingSub, setEditingSub] = useState<SubscribeItem | null>(null)
  const [seasonSubTarget, setSeasonSubTarget] = useState<ExtendedMediaItem | null>(null)

  const source = params.get('source') || 'themoviedb'
  const endpointPrefix =
    source === 'douban' ? 'douban' : source === 'bangumi' ? 'bangumi' : source === 'anilist' ? 'anilist' : 'tmdb'

  useEffect(() => {
    setAvatarError(false)
    setBioExpanded(false)
  }, [id, endpointPrefix])

  const personQ = useQuery({
    queryKey: ['person', endpointPrefix, id],
    queryFn: async () => {
      try {
        const res = await api.get<unknown>(`${endpointPrefix}/person/${encodeURIComponent(id)}`)
        const parsed = unwrapPersonPayload(res)
        if (parsed) return parsed
      } catch (err) {
        // 非 tmdb 源无回退端点，直接抛出以区分请求失败与真实未找到
        if (endpointPrefix !== 'tmdb') throw err
      }
      if (endpointPrefix === 'tmdb') {
        const fallback = await api.get<unknown>(`media/person/${encodeURIComponent(id)}`)
        return unwrapPersonPayload(fallback)
      }
      return null
    },
    enabled: Boolean(id),
    retry: false,
  })

  const creditsQ = useQuery({
    queryKey: ['person', 'credits', endpointPrefix, id],
    queryFn: async () => {
      const res = await api.get<unknown>(`${endpointPrefix}/person/credits/${encodeURIComponent(id)}`)
      return normalizeCreditWorks(res, source)
    },
    enabled: Boolean(id),
    retry: false,
  })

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
  const person = personQ.data

  const works = useMemo(() => {
    if (Array.isArray(creditsQ.data) && creditsQ.data.length > 0) return creditsQ.data
    if (Array.isArray(person?.credits) && person.credits.length > 0) {
      return normalizeCreditWorks(person.credits, source)
    }
    return []
  }, [creditsQ.data, person?.credits, source])

  if (personQ.isLoading) {
    return (
      <div className="space-y-5">
        <Skeleton className="h-8 w-20" />
        <div className="flex flex-col md:flex-row gap-5 items-center md:items-end">
          <Skeleton className="w-[9rem] aspect-[2/3] rounded-[10px]" />
          <div className="flex-1 space-y-2.5 w-full">
            <Skeleton className="h-7 w-48" />
            <Skeleton className="h-4 w-64" />
          </div>
        </div>
        <Skeleton className="h-28 w-full rounded-[10px]" />
      </div>
    )
  }

  if (personQ.isError) {
    return (
      <QueryErrorState
        title="加载人物信息失败"
        error={personQ.error}
        onRetry={() => void personQ.refetch()}
        retrying={personQ.isFetching}
      />
    )
  }

  if (!person) {
    return (
      <EmptyState
        icon={<User className="h-8 w-8" />}
        title="未找到人物信息"
        action={
          <Button
            variant="secondary"
            size="sm"
            onClick={() => (window.history.length > 1 ? navigate(-1) : navigate('/discover'))}
          >
            返回
          </Button>
        }
      />
    )
  }

  const bio = person.biography?.trim() || ''
  const canToggleBio = bio.length > 240
  const aliases = Array.isArray(person.also_known_as) ? person.also_known_as.filter(Boolean) : []

  return (
    <div className="space-y-5">
      <div>
        <button
          type="button"
          onClick={() => (window.history.length > 1 ? navigate(-1) : navigate('/discover'))}
          className="mp-touch-target inline-flex items-center gap-1.5 h-8 px-2 -ml-2 rounded-[8px] text-xs font-medium text-[var(--fg-secondary)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
        >
          <ArrowLeft className="h-3.5 w-3.5" />
          <span>返回</span>
        </button>
      </div>

      {/* 顶部人物头：9rem 2:3 肖像 + 姓名/生日/出生地/别名 */}
      <section className="flex flex-col md:flex-row items-center md:items-end gap-5">
        <div className="w-[9rem] aspect-[2/3] rounded-[10px] overflow-hidden bg-[var(--surface-recessed)] border border-[var(--border-hairline)] [box-shadow:var(--card-shadow)] flex items-center justify-center shrink-0">
          {person.profile_path && !avatarError ? (
            <img
              src={person.profile_path}
              alt={privacyMode ? '人物肖像' : person.name || ''}
              decoding="async"
              referrerPolicy="no-referrer"
              onError={() => setAvatarError(true)}
              className="mp-privacy-media w-full h-full object-cover"
            />
          ) : (
            <User className="h-10 w-10 text-[var(--fg-muted)]" />
          )}
        </div>

        <div className="min-w-0 flex-1 space-y-2 text-center md:text-left">
          <div className="flex flex-wrap items-center justify-center md:justify-start gap-2.5">
            <h1 className="mp-privacy text-[26px] font-bold tracking-[-0.02em] text-[var(--fg-primary)] leading-tight">
              {person.name || decodeURIComponent(id)}
            </h1>
            {person.known_for_department && (
              <Badge tone="accent">{formatDepartmentLabel(person.known_for_department)}</Badge>
            )}
          </div>

          {(person.birthday || person.place_of_birth) && (
            <div className="flex flex-wrap items-center justify-center md:justify-start gap-x-4 gap-y-1 text-[13px] text-[var(--fg-secondary)] tabular-nums">
              {person.birthday && (
                <span className="inline-flex items-center gap-1.5">
                  <Calendar className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <span>{person.deathday ? `${person.birthday} ~ ${person.deathday}` : person.birthday}</span>
                </span>
              )}
              {person.place_of_birth && (
                <span className="inline-flex items-center gap-1.5">
                  <MapPin className="h-3.5 w-3.5 text-[var(--fg-muted)]" />
                  <span className="mp-privacy">{person.place_of_birth}</span>
                </span>
              )}
            </div>
          )}

          {aliases.length > 0 && (
            <div className="flex flex-wrap items-center justify-center md:justify-start gap-1.5 pt-0.5">
              {aliases.slice(0, 8).map(alias => (
                <span
                  key={alias}
                  className="mp-privacy inline-flex items-center h-6 px-2 rounded-[6px] bg-[var(--tile-bg)] text-[11px] text-[var(--fg-secondary)]"
                >
                  {alias}
                </span>
              ))}
            </div>
          )}
        </div>
      </section>

      {/* 中部 .mp-well 人物简介 */}
      {bio && (
        <Well padding="none" className="p-[18px_20px]">
          <h2 className="text-[13.5px] font-semibold text-[var(--fg-primary)] mb-2">简介</h2>
          <p
            className={
              bioExpanded
                ? 'mp-privacy text-[13.5px] leading-[1.72] text-[var(--fg-secondary)] whitespace-pre-line'
                : 'mp-privacy text-[13.5px] leading-[1.72] text-[var(--fg-secondary)] whitespace-pre-line line-clamp-4'
            }
          >
            {bio}
          </p>
          {canToggleBio && (
            <button
              type="button"
              aria-expanded={bioExpanded}
              onClick={() => setBioExpanded(v => !v)}
              className="mp-touch-target mt-2 text-xs font-medium text-[var(--accent-text)] hover:underline cursor-pointer"
            >
              {bioExpanded ? '收起简介' : '展开全部'}
            </button>
          )}
        </Well>
      )}

      {/* 参演作品墙（复用 MediaCard + ProgressiveGrid） */}
      <section className="space-y-3">
        <div className="flex items-center justify-between">
          <h2 className="text-[16px] font-semibold tracking-[-0.01em] text-[var(--fg-primary)]">参演作品</h2>
          <span className="text-xs text-[var(--fg-muted)] tabular-nums">{works.length} 部</span>
        </div>

        {creditsQ.isLoading ? (
          <ProgressiveGrid minItemWidth={144} gap={16}>
            {Array.from({ length: 12 }).map((_, i) => (
              <Skeleton key={i} className="aspect-[2/3] w-full rounded-[12px]" />
            ))}
          </ProgressiveGrid>
        ) : creditsQ.isError && works.length === 0 ? (
          <QueryErrorState
            title="加载参演作品失败"
            error={creditsQ.error}
            onRetry={() => void creditsQ.refetch()}
            retrying={creditsQ.isFetching}
          />
        ) : works.length === 0 ? (
          <Well padding="md">
            <EmptyState icon={<Film className="h-7 w-7" />} title="暂无关联作品记录" className="py-6" />
          </Well>
        ) : (
          <ProgressiveGrid minItemWidth={144} gap={16}>
            {works.map((work, idx) => (
              <MediaCard
                key={`${resolveMediaRouteId(work, source)}-${idx}`}
                item={work}
                fallbackSource={source}
                subscribed={isMediaInSubscribedSet(work, subscribedKeys)}
                onSubscribe={item => {
                  const matched = findMatchingSubscribe(item, subscribesQ.data)
                  if (matched) {
                    setSubTarget(null)
                    setEditingSub(matched)
                  } else if (normalizeMediaTypeText(item.type) === '电视剧') {
                    setSeasonSubTarget({ ...item, type: '电视剧' })
                  } else {
                    setEditingSub(null)
                    setSubTarget(item)
                  }
                }}
              />
            ))}
          </ProgressiveGrid>
        )}
      </section>

      {seasonSubTarget && (
        <SubscribeSeasonDialog
          open={Boolean(seasonSubTarget)}
          onOpenChange={open => {
            if (!open) setSeasonSubTarget(null)
          }}
          media={seasonSubTarget}
          subscribes={subscribesQ.data}
        />
      )}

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
    </div>
  )
}
