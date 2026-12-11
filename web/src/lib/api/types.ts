// 全量前后端共享领域契约（100% 对齐存量 /api/v1/* 与 Go 后端新增端点）

export interface ApiResponse<T = any> {
  success: boolean
  message?: string
  data?: T
}

export interface Cloud115AccountInfo {
  user_id?: string
  user_name?: string
  avatar?: string
  vip_level?: string
  vip_expire?: number
  total?: number
  available?: number
  used?: number
  total_format?: string
  used_format?: string
  remain_format?: string
  configured?: boolean
  active_channel?: string
  has_openapi?: boolean
  has_cookie?: boolean
}

export interface StorageStat {
  total_storage: number
  used_storage: number
  cloud115_total?: number
  cloud115_used?: number
  cloud115_available?: number
  cloud115_account?: Cloud115AccountInfo
}

export interface MediaStatistic {
  movie_count: number
  tv_count: number
  episode_count: number | null
  user_count: number
  movie_count_month?: number
  tv_count_month?: number
  episode_count_month?: number
}

export interface DownloaderInfo {
  download_speed: number
  upload_speed: number
  download_size: number
  upload_size: number
  free_space: number
}

export interface NeoWarpMetrics {
  enabled: boolean
  listen_port: number
  requests_today: number
  redirect_hit_rate: number
  preheat_hit_rate: number
  avg_latency_ms: number
  mediainfo_cached: number
  mediainfo_pending: number
  ffprobe_blocked_today: number
  active_clients?: number
}

export interface CloudGuardStatus {
  state: 'healthy' | 'degraded' | 'cooldown'
  cooldown_until?: string | null
  p0_queue: number
  p1_queue: number
  p2_queue: number
  active_channel: 'openapi' | 'cookie' | 'hybrid' | 'none'
  has_cookie?: boolean
  has_openapi?: boolean
  openapi_qps_limit: number
  downurl_qps_limit: number
  last_event_cursor?: string
  last_sync_at?: string
  life_event_mode: 'life_event' | 'p2_fallback'
  account?: Cloud115AccountInfo
}

export interface MediaItem {
  source?: string
  type?: string
  title?: string
  original_title?: string
  year?: string
  season?: number
  tmdb_id?: number
  imdb_id?: string
  tvdb_id?: string
  douban_id?: string
  bangumi_id?: string | number
  anilist_id?: number
  mediaid_prefix?: string
  media_id?: string
  poster_path?: string
  backdrop_path?: string
  vote_average?: number
  vote_count?: number
  overview?: string
  category?: string
  genres?: string[]
  status?: string
  runtime?: number
  release_date?: string
  first_air_date?: string
  number_of_seasons?: number
  number_of_episodes?: number
  origin_country?: string[]
  original_language?: string
  season_info?: MediaSeason[]
  episode_group?: string
  episode_groups?: EpisodeGroup[]
  actors?: PersonItem[]
  directors?: PersonItem[]
}

export interface MediaSeason {
  season_number?: number
  name?: string
  episode_count?: number
  air_date?: string
  overview?: string
  poster_path?: string
  vote_average?: number
}

export interface EpisodeGroup {
  id: string
  name: string
  description?: string
  episode_count: number
  group_count: number
  type?: number
}

export interface PersonItem {
  id?: number | string
  source?: string
  name?: string
  original_name?: string
  character?: string
  known_for_department?: string
  profile_path?: string
  birthday?: string
  place_of_birth?: string
  biography?: string
  also_known_as?: string[]
  popularity?: number
}

export interface FilterTraceScoreItem {
  feature: string
  label: string
  delta: number
  matched_text?: string
}

export interface FilterTrace {
  passed: boolean
  l1_passed: boolean
  l1_reject_reasons?: string[]
  l2_tier?: string
  l2_tier_index?: number
  l3_score: number
  encoded_priority: number
  per_episode_gb?: number | null
  score_breakdown: FilterTraceScoreItem[]
  negated_features?: string[]
  existing_real_score?: number | null
  upgrade_delta?: number | null
}

export interface TorrentInfo {
  site?: number
  site_name?: string
  title?: string
  description?: string
  imdbid?: string
  enclosure?: string
  page_url?: string
  size: number
  seeders: number
  peers: number
  grabs?: number
  pubdate?: string
  date_elapsed?: string
  uploadvolumefactor?: number | null
  downloadvolumefactor?: number | null
  hit_and_run?: boolean
  labels?: string[]
  pri_order?: number
  volume_factor?: string
  freedate_diff?: string
  category?: string
}

export interface ParsedMetaInfo {
  title?: string
  subtitle?: string
  type?: string
  cn_name?: string
  en_name?: string
  year?: string
  season_episode?: string
  begin_season?: number
  begin_episode?: number
  end_episode?: number
  resource_pix?: string
  resource_type?: string
  resource_effect?: string
  resource_team?: string
  release_group?: string
  video_encode?: string
  audio_encode?: string
  web_source?: string
  content_variant?: string | null
  confidence?: number
  dialect?: string
  negated_features?: string[]
  ambiguity_flags?: string[]
  apply_words?: string[]
}

export interface SearchResultContext {
  meta_info: ParsedMetaInfo
  media_info: MediaItem
  torrent_info: TorrentInfo
  filter_trace?: FilterTrace
}

export interface CandidateDecisionTrace {
  layer?: string
  stage?: string
  rule_id?: string
  rule?: string
  rule_name?: string
  label?: string
  delta?: number
  passed?: boolean
  matched?: boolean
  reason?: string
}

export type CandidateDecisionOutcome =
  | 'selected'
  | 'forced'
  | 'rejected_l1'
  | 'rejected_blacklisted'
  | 'rejected_variant'
  | 'rejected_inflight'
  | 'rejected_existing'
  | 'rejected_delta'
  | 'folded_by_pack'
  | (string & {})

export interface CandidateDecisionRecord {
  candidate_id: string
  title: string
  description?: string
  site_name?: string
  site_domain?: string
  enclosure?: string
  page_url?: string
  info_hash?: string
  size?: number
  seeders?: number
  episodes?: number[]
  is_season_pack?: boolean
  outcome: CandidateDecisionOutcome
  reason?: string
  tier_name?: string
  l3_score?: number
  encoded_priority?: number
  existing_score?: number
  traces?: CandidateDecisionTrace[]
}

export interface DecisionRoundSummary {
  round_id: string
  trigger: string
  timestamp: string
  total_found: number
  selected_count: number
  rejected_l1_count: number
  rejected_blacklist_count: number
  covered_inflight_count: number
  covered_existing_count: number
  delta_insufficient_count: number
  folded_by_season_pack_count: number
  season_pack_used?: boolean
  dormant_reason?: string
  trace_id?: string
  candidates?: CandidateDecisionRecord[]
}

export interface SubscribeDecisionHistory {
  rounds: DecisionRoundSummary[]
  next_air_date?: string
  countdown_days?: number
  hold_mode?: boolean
}

export interface SubscribeCalendarPlan {
  subscribe_id?: number
  should_search: boolean
  dormant: boolean
  target_episodes?: number[]
  unaired_episodes?: number[]
  next_air_date?: string
  countdown_days?: number
  reason?: string
}

export interface SubscribeCalendarItem {
  subscribe_id: number
  name: string
  season?: number
  state: string
  plan: SubscribeCalendarPlan
}

export interface SubscribeDecisionCandidate {
  candidate_id?: string
  title: string
  site_name: string
  size: number
  seeders: number
  stage: 'l1_rejected' | 'inflight_covered' | 'existing_better' | 'delta_insufficient' | 'selected'
  reason: string
  l2_tier?: string
  l3_score?: number
  enclosure?: string
  page_url?: string
  torrent_info?: TorrentInfo
}

export interface SubscribeDecisionSummary {
  target?: string
  searched: number
  matched: number
  downloaded: number
  l1_rejected?: number
  inflight_covered?: number
  delta_insufficient?: number
  result: string
  reason?: string
  updated_at: string
  trace_id?: string
  candidates?: SubscribeDecisionCandidate[]
}

export interface SubscribeVersionRule {
  id?: string
  version_id?: string
  name: string
  enabled?: boolean
  release_group?: string
  filter_groups?: string[]
  sites?: number[]
  best_version?: boolean
  save_path?: string | null
  settings?: {
    filter_groups: string[]
    sites: number[]
    best_version?: boolean
    save_path?: string | null
    custom_words?: string
    episode_group?: string
  }
}

export interface SubscribeItem {
  id: number
  name: string
  year: string
  type: string
  keyword?: string
  tmdbid?: number
  imdbid?: string
  doubanid?: string
  bangumiid?: number
  media_source?: string
  media_id?: string
  season?: number
  poster?: string
  backdrop?: string
  vote?: number
  description?: string
  total_episode?: number | null
  start_episode?: number | null
  lack_episode?: number
  completed_episode?: number
  completed_episodes?: number[]
  missing_episodes?: Record<string, number[]>
  state: string // N=新建 R=订阅中 H=完结洗版待机 S=已暂停 P=待定
  last_update?: string
  username?: string
  sites?: number[]
  best_version?: boolean | number
  best_version_full?: boolean | number
  hold_for_best_version?: boolean
  in_flight_episodes?: number[]
  next_air_date?: string | null
  next_air_episode?: number | null
  countdown_days?: number
  save_path?: string | null
  target_storage?: string
  date?: string
  custom_words?: string
  release_group?: string
  include?: string
  exclude?: string
  media_category?: string
  filter_groups?: string[]
  downloader?: string
  episode_group?: string | null
  episode_groups_hint?: EpisodeGroup[]
  include_variants?: boolean | number
  include_variant_types?: string[]
  episode_offset?: string
  user_note?: string
  note?: string | Record<string, unknown> | null
  current_priority?: number
  version_rules?: SubscribeVersionRule[]
  version_progress?: Record<
    string,
    {
      state?: string
      completed?: boolean
      completed_episodes?: number[]
      lack_episode?: number
      total_episode?: number | null
      current_priority?: number
      decision_summary?: SubscribeDecisionHistory | SubscribeDecisionSummary
    }
  >
  decision_summary?: SubscribeDecisionHistory | SubscribeDecisionSummary | null
  last_error_trace_id?: string
}

export interface DownloadingTask {
  hash: string
  title: string
  name?: string
  year?: string
  season_episode?: string
  size: number
  progress: number
  state: string
  dlspeed: string
  upspeed: string
  left_time?: string
  save_path?: string
  downloader?: string
  tags?: string[]
  username?: string
}

export interface FileItem {
  storage: string
  type: 'dir' | 'file'
  name: string
  basename?: string
  path: string
  extension?: string
  size?: number
  modify_time?: number
  fileid?: string
  parent_fileid?: string
  pickcode?: string
}

export interface TransferHistoryFileItem {
  storage?: string
  type?: string
  path?: string
  name?: string
  size?: number
  fileid?: string
}

export interface TransferHistoryItem {
  id: number
  src_storage?: string
  dest_storage?: string
  src?: string
  dest?: string
  src_fileitem?: TransferHistoryFileItem | null
  dest_fileitem?: TransferHistoryFileItem | null
  size?: number
  filesize?: number
  mode?: string
  type?: string
  category?: string
  title?: string
  year?: string
  tmdbid?: number
  seasons?: string
  episodes?: string
  image?: string
  download_hash?: string
  status: boolean
  errmsg?: string
  date?: string
  cloud_uploaded?: boolean
  strm_path?: string | null
  cloud_path?: string | null
  trace_id?: string | null
}

export interface OfflineTaskTrack {
  id: number
  storage_slug: string
  info_hash: string
  name: string
  status: string
  percent: number
  transfer_state: 'pending' | 'transferred' | 'failed' | 'manual'
  retries: number
  last_error?: string
  updated_at: string
  trace_id?: string
}

export interface ShareTreeNode {
  file_id: string
  name: string
  is_dir: boolean
  size: number
  pick_code?: string
  children?: ShareTreeNode[]
}

export interface StrmRecordItem {
  id: number
  strm_path: string
  media_rel_path: string
  storage_slug: string
  pick_code?: string
  share_code?: string
  cloud_path: string
  file_size: number
  source: 'organize' | 'life_event' | 'share_mount'
  cloud_uploaded: boolean
  play_ok_count: number
  play_fail_count: number
  last_play_at?: string
  updated_at: string
}

export interface StrmSubLibraryAudit {
  library: string
  total_strm: number
  healthy: number
  dead_links: number
  orphan_strm: number
  last_checked_at?: string
}

export interface EmbyDeleteConfirmItem {
  id: number
  server_name: string
  item_id: string
  item_name: string
  item_path: string
  cloud_path?: string
  strm_path?: string
  status: 'pending' | 'executed' | 'rejected'
  created_at: string
}

export interface SiteItem {
  id: number
  name: string
  domain: string
  url: string
  pri?: number
  rss?: string
  downloader?: string
  cookie?: string
  apikey?: string
  token?: string
  passkey?: string
  ua?: string
  proxy?: boolean | number
  filter?: string
  public?: number
  timeout?: number
  limit_interval?: number
  limit_count?: number
  limit_seconds?: number
  is_active: boolean
}

export interface SiteStatisticItem {
  domain: string
  success: number
  fail: number
  seconds: number
  lst_state: number
  lst_mod_date?: string
  consecutive_fails?: number
  circuit_open?: boolean
  circuit_until?: string | null
  last_error?: string | null
}

export interface SiteUserDataItem {
  domain: string
  username?: string
  user_level?: string
  bonus: number
  upload: number
  download: number
  ratio: number
  seeding: number
  leeching: number
  seeding_size: number
  updated_time?: string
  err_msg?: string | null
}

export interface SiteAuthStatus {
  authenticated: boolean
  auth_level: number
  primary_site?: string
  backup_site?: string
  last_verified_at?: string
  grace_until?: string
  in_grace_period?: boolean
  diagnostic_code?: 'ok' | 'network_error' | 'site_maintenance' | 'invalid_credentials' | 'requirement_not_met'
  latency_ms?: number
  available_sites?: Array<{
    site: string
    name: string
    params: Array<{ key: string; label: string; secret?: boolean; placeholder?: string }>
  }>
}

export interface WorkflowItem {
  id: string | number
  name: string
  description?: string
  timer?: string
  trigger_type?: 'timer' | 'event' | 'manual' | string
  event_type?: string
  event_conditions?: Record<string, unknown>
  state?: string
  current_action?: string
  result?: string
  run_count?: number
  actions?: Record<string, any>[]
  flows?: Record<string, any>[]
  execution_config?: Record<string, any>
  execution_state?: Record<string, any>
  add_time?: string
  last_time?: string
}

export interface WorkflowSimulationResult {
  success: boolean
  scenario: string
  summary: string
  execution_order: string[]
  nodes: Record<
    string,
    {
      id: string
      name: string
      type: string
      state: 'success' | 'failed' | 'skipped' | 'unreached'
      message: string
      outputs_summary: Record<string, number>
      preview_items?: Array<{ title: string; subtitle?: string }>
      dry_run_intercepted?: boolean
    }
  >
  edges: Record<
    string,
    {
      id: string
      source: string
      target: string
      condition?: string
      state: 'matched' | 'unmatched' | 'skipped' | 'failed'
    }
  >
  diagnostics: Array<{ level: 'error' | 'warning' | 'info'; node_id?: string; message: string }>
}

export type NeoLogScopeId =
  | 'all'
  | 'subscribe'
  | 'search'
  | 'download'
  | 'transfer'
  | 'cloud115'
  | 'mediaproxy'
  | 'metadata'
  | 'mediaserver'
  | 'workflow'
  | 'notification'
  | 'plugin'
  | 'system'
  | (string & {})

export interface NeoLogScopeInfo {
  id: NeoLogScopeId
  name: string
  description?: string
  category?: string
  file_size: number
  latest_seq: number
  error_count_1h: number
  warn_count_1h: number
  level?: 'DEBUG' | 'INFO' | 'WARN' | 'ERROR'
  debug_ttl_until?: string | null
}

export interface NeoLogRecord {
  seq: number
  ts_ms: number
  timestamp?: string
  level: 'DEBUG' | 'INFO' | 'WARN' | 'ERROR' | string
  scope: string
  msg: string
  message?: string
  source?: string
  trace_id?: string | null
  span_ms?: number | null
  suppressed_count?: number
  fields?: Record<string, unknown>
  raw?: string
}

export interface PluginInfo {
  id: string
  plugin_name: string
  plugin_desc?: string
  plugin_version?: string
  plugin_author?: string
  state: boolean
  health?: 'healthy' | 'degraded' | 'circuit_open' | 'stopped'
  render_mode: 'declarative' | 'json_schema' | 'esm' | 'dual' | 'hybrid' | string
  esm_url?: string
  permissions?: string[]
  hooks?: string[]
  restart_count?: number
  sidebar_nav?: Array<{ nav_key: string; title: string; section: string; order: number }>
}

export interface McpApiKeyItem {
  key_id: string
  name: string
  key_prefix: string
  created_at?: string | null
  expires_at?: string | null
  last_used_at?: string | null
  is_expired: boolean
}

export interface PasskeyItem {
  id: number
  name: string
  created_at: string
  last_used_at?: string
}

export interface StructuredFilterProfile {
  name: string
  media_type?: string
  category?: string
  upgrade_min_delta: number
  l1_gates: {
    ban_cam_ts_dvd: boolean
    ban_dvp5: boolean
    ban_hr: boolean
    ban_no_forward: boolean
    require_free: boolean
    min_episode_gb?: number | null
    max_episode_gb?: number | null
    block_variants: boolean
  }
  l2_tiers: Array<{
    name: string
    resolutions: string[]
    sources: string[]
  }>
  l3_weights: Array<{
    key: string
    label: string
    weight: number
    regex?: string
  }>
}
