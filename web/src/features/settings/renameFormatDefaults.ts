export type RenameMediaType = 'movie' | 'tv'

export const DEFAULT_RENAME_FORMATS: Record<RenameMediaType, string> = {
  movie:
    '{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}{% if videoFormat %} - {{videoFormat}}{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}',
  tv: '{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/Season {{(season|string).zfill(2)}}/{{title}} - {{season_episode}}{% if videoFormat %} - {{videoFormat}}{% endif %}{% if variant %} [{{variant}}]{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}',
}
