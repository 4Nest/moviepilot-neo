import { cn } from '@/design-system'
import bangumiLogo from '@/assets/logos/bangumi.png'
import doubanLogo from '@/assets/logos/douban.png'
import tmdbLogo from '@/assets/logos/tmdb.png'

export type NormalizedMediaSource = 'tmdb' | 'douban' | 'bangumi' | 'anilist'

export function normalizeMediaSource(raw?: unknown): NormalizedMediaSource | null {
  const s = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (s === 'tmdb' || s === 'themoviedb') return 'tmdb'
  if (s === 'douban') return 'douban'
  if (s === 'bangumi') return 'bangumi'
  if (s === 'anilist') return 'anilist'
  return null
}

const SOURCE_META: Record<NormalizedMediaSource, { label: string; img?: string }> = {
  tmdb: {
    label: 'TheMovieDb',
    img: tmdbLogo,
  },
  douban: {
    label: '豆瓣',
    img: doubanLogo,
  },
  bangumi: {
    label: 'Bangumi',
    img: bangumiLogo,
  },
  anilist: {
    label: 'AniList',
  },
}

/**
 * 官方品牌数据源角标（统一哑光实底标签 + 官方 TMDB / 豆瓣 / Bangumi 小电视 Logo）
 */
export function MediaSourceBadge({
  source,
  lightSurface = false,
  className,
}: {
  source?: string
  lightSurface?: boolean
  className?: string
}) {
  const norm = normalizeMediaSource(source)
  if (!norm) return null
  const meta = SOURCE_META[norm]

  return (
    <span
      title={meta.label}
      aria-label={meta.label}
      data-source={norm}
      className={cn(
        'pointer-events-none inline-flex items-center justify-center h-[20px] w-[20px] rounded-[6px] border',
        lightSurface
          ? 'bg-[var(--bg-elevated)]/95 border-[var(--border-hairline)] shadow-[0_2px_6px_rgba(15,23,42,0.08)]'
          : 'bg-[var(--media-pill-hover-bg)] border-white/14 shadow-[0_2px_6px_rgba(0,0,0,0.28)]',
        className,
      )}
    >
      {meta.img ? (
        <img
          src={meta.img}
          alt={meta.label}
          loading="lazy"
          decoding="async"
          className="h-[14px] w-[14px] rounded-[3px] object-contain"
          draggable={false}
        />
      ) : (
        <svg viewBox="0 0 24 24" className="h-[13.5px] w-[13.5px]" aria-hidden="true">
          <path d="M9.7 4.2L3.2 19.8h3.7l1.2-3.2h4.7l1.2 3.2h3.7L11.2 4.2H9.7zm-.6 9.5l1.4-3.9 1.4 3.9H9.1z" fill="#ffffff" />
          <path d="M15.4 5.4h3.2v11.5h3.2v2.9h-6.4V5.4z" fill="#02a9ff" />
        </svg>
      )}
    </span>
  )
}
