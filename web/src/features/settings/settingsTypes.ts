// 设置中心全量结构化实例与表单契约（100% 兼容存量 user.db JSON 与 Go 后端运行期 API）

export type DownloaderType = 'qbittorrent' | 'transmission' | 'rtorrent' | 'custom'

export interface DownloaderConf {
  name: string
  type: DownloaderType | string
  default?: boolean
  bt_default?: boolean
  bt_save_path?: string
  enabled?: boolean
  path_mapping?: Array<[string, string]> | string
  config: {
    host?: string
    username?: string
    password?: string
    apikey?: string
    category?: boolean
    sequential?: boolean
    force_resume?: boolean
    first_last_piece?: boolean
    incomplete_files_ext?: boolean
    path_mapping?: Array<[string, string]> | string
    [key: string]: any
  }
  [key: string]: any
}

export type MediaServerType = 'emby' | 'jellyfin' | 'plex' | 'custom'

export interface MediaServerConf {
  name: string
  type: MediaServerType | string
  enabled?: boolean
  sync_libraries?: string[]
  config: {
    host?: string
    play_host?: string
    apikey?: string
    token?: string
    username?: string
    [key: string]: any
  }
  [key: string]: any
}

export type StorageType = 'local' | 'u115' | 'alipan' | 'openlist' | 'alist' | 'rclone' | 'smb' | 'custom'

export interface StorageConf {
  name: string
  type: StorageType | string
  config?: {
    path?: string
    root_path?: string
    host?: string
    username?: string
    password?: string
    access_token?: string
    refresh_token?: string
    cookies?: string
    cookie?: string
    remote?: string
    share?: string
    [key: string]: any
  }
  [key: string]: any
}

export interface TransferDirectoryConf {
  name: string
  storage?: string
  download_path?: string
  priority?: number
  monitor_type?: '' | 'downloader' | 'monitor' | 'manual' | string
  monitor_mode?: 'fast' | 'compatibility' | string
  media_type?: '' | '电影' | '电视剧' | string
  media_category?: string
  transfer_type?: 'move' | 'copy' | 'link' | 'softlink' | 'rclone_copy' | 'rclone_move' | string
  library_storage?: string
  library_path?: string
  library_type_folder?: boolean
  library_category_folder?: boolean
  renaming?: boolean
  scraping?: boolean
  notify?: boolean
  overwrite_mode?: 'never' | 'size' | 'always' | 'latest' | string
  download_type_folder?: boolean
  download_category_folder?: boolean
  strm_output_dir?: string
  [key: string]: any
}

export type NotificationChannelType = 'telegram' | 'wechat' | 'webhook' | 'apppush' | 'slack' | 'synologychat' | string

export interface NotificationConf {
  name: string
  type: NotificationChannelType
  enabled?: boolean
  switchs?: string[]
  config: {
    TELEGRAM_TOKEN?: string
    TELEGRAM_CHAT_ID?: string
    TELEGRAM_USERS?: string
    TELEGRAM_ADMINS?: string
    TELEGRAM_API_URL?: string
    TELEGRAM_RICH_MESSAGE?: boolean
    WECHAT_CORPID?: string
    WECHAT_APP_SECRET?: string
    WECHAT_APP_ID?: string
    WECHAT_PROXY?: string
    WECHAT_ADMINS?: string
    WEBHOOK_URL?: string
    WEBHOOK_METHOD?: string
    WEBHOOK_HEADERS?: string
    PUSH_RELAY_URL?: string
    PUSH_RELAY_KEY?: string
    [key: string]: any
  }
  [key: string]: any
}

// L1-L3 三层结构化过滤规则组（与 internal/domain/filter.go 1:1 对齐）
export interface L1HardGates {
  blocked_resolutions?: string[]
  blocked_sources?: string[]
  block_dvp5?: boolean
  require_chinese_sub?: boolean
  require_mandarin?: boolean
  block_hit_and_run?: boolean
  block_no_repost?: boolean
  require_freeleech?: boolean
  max_download_factor?: number
  allow_variants?: string[]
  min_size_gb_per_episode?: number
  max_size_gb_per_episode?: number
  min_seeders?: number
  exclude_patterns?: string[]
  include_patterns?: string[]
  include_rule_ids?: string[]
  exclude_rule_ids?: string[]
}

export interface L2QualityTier {
  name: string
  resolutions?: string[]
  sources?: string[]
  video_codecs?: string[]
  dynamic_ranges?: string[]
  match_regex?: string
  custom_rule_ids?: string[]
}

export interface L3WeightRule {
  id?: string
  label: string
  feature?: string
  rule_id?: string
  regex?: string
  weight: number
}

export interface StructuredFilterProfile {
  name: string
  description?: string
  enabled: boolean
  is_pre_filter?: boolean
  media_type?: '' | '电影' | '电视剧' | string
  category?: string
  l1: L1HardGates
  l2_tiers: L2QualityTier[]
  l3_weights: L3WeightRule[]
  upgrade_min_delta: number
}

export const MEDIA_CATEGORY_PRESETS: Record<'电影' | '电视剧', string[]> = {
  电影: ['华语电影', '外语电影', '动画电影', '现场'],
  电视剧: ['日番', '国漫', '国产剧', '综艺', '欧美剧', '日韩剧', '欧美漫', '纪录片'],
}

export interface CustomFilterRule {
  id: string
  name: string
  include?: string
  exclude?: string
  size_range?: string
  seeders?: string
  publish_time?: string
  description?: string
  [key: string]: any
}

export interface SubscribeCategoryRule {
  id: string
  enabled: boolean
  type: '电影' | '电视剧'
  categories: string[]
  resolution?: string
  quality?: string
  effect?: string
  include?: string
  exclude?: string
  sites?: number[]
  filter_groups?: string[]
  downloader?: string
  save_path?: string
}

export const SUBSCRIBE_BACKFILL_OPTIONS: ReadonlyArray<{ key: string; label: string }> = [
  { key: 'resolution', label: '分辨率' },
  { key: 'quality', label: '质量' },
  { key: 'effect', label: '特效' },
  { key: 'web_source', label: '流媒体平台' },
  { key: 'include', label: '制作组' },
  { key: 'sites', label: '站点' },
]

export function newSubscribeCategoryRuleId(): string {
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`
}

function normalizeStringArray(raw: unknown): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  const push = (v: unknown) => {
    const s = String(v ?? '').trim()
    if (!s || seen.has(s)) return
    seen.add(s)
    out.push(s)
  }
  if (Array.isArray(raw)) {
    for (const item of raw) push(item)
  } else if (typeof raw === 'string' && raw.trim()) {
    for (const part of raw.split(/[,，、/]/)) push(part)
  }
  return out
}

function normalizePositiveSiteIds(raw: unknown): number[] {
  if (!Array.isArray(raw)) return []
  const seen = new Set<number>()
  const out: number[] = []
  for (const item of raw) {
    const n = Number(item)
    if (Number.isInteger(n) && n > 0 && !seen.has(n)) {
      seen.add(n)
      out.push(n)
    }
  }
  return out
}

/**
 * 归一化单条二级分类订阅自动填充规则：
 * 100% 兼容原版 { id, enabled, type, categories, resolution, quality, effect, include, exclude, sites, filter_groups, downloader, save_path }，
 * 同时向下兼容旧 neo-go 草稿的 { media_type, category } 字段，防止存量数据回显为空。
 */
export function normalizeSubscribeCategoryRule(raw: any, fallbackIdx = 0): SubscribeCategoryRule {
  const obj = raw && typeof raw === 'object' ? raw : {}
  const rawType = String(obj.type || obj.media_type || '').trim()
  const type: '电影' | '电视剧' = rawType === '电影' || rawType.toLowerCase() === 'movie' ? '电影' : '电视剧'
  const categories = normalizeStringArray(
    Array.isArray(obj.categories) && obj.categories.length > 0 ? obj.categories : obj.category,
  )
  const trimOpt = (v: unknown) => {
    const s = typeof v === 'string' ? v.trim() : ''
    return s || undefined
  }
  const sites = normalizePositiveSiteIds(obj.sites)
  const filterGroups = normalizeStringArray(obj.filter_groups)
  return {
    id: trimOpt(obj.id) || `cat-${fallbackIdx}-${newSubscribeCategoryRuleId()}`,
    enabled: obj.enabled !== false,
    type,
    categories,
    resolution: trimOpt(obj.resolution),
    quality: trimOpt(obj.quality),
    effect: trimOpt(obj.effect),
    include: trimOpt(obj.include),
    exclude: trimOpt(obj.exclude),
    sites: sites.length > 0 ? sites : undefined,
    filter_groups: filterGroups.length > 0 ? filterGroups : undefined,
    downloader: trimOpt(obj.downloader),
    save_path: trimOpt(obj.save_path),
  }
}

/**
 * 序列化规则写入 SubscribeCategoryRules：仅保留实际配置的非空覆盖项，与原版 Python/Vue 契约逐字段一致。
 */
export function serializeSubscribeCategoryRule(rule: SubscribeCategoryRule): Record<string, unknown> {
  const out: Record<string, unknown> = {
    id: rule.id || newSubscribeCategoryRuleId(),
    enabled: Boolean(rule.enabled),
    type: rule.type === '电影' ? '电影' : '电视剧',
    categories: normalizeStringArray(rule.categories),
  }
  const strFields = ['resolution', 'quality', 'effect', 'include', 'exclude', 'downloader', 'save_path'] as const
  for (const field of strFields) {
    const v = typeof rule[field] === 'string' ? rule[field]!.trim() : ''
    if (v) out[field] = v
  }
  const sites = normalizePositiveSiteIds(rule.sites)
  if (sites.length > 0) out.sites = sites
  const filterGroups = normalizeStringArray(rule.filter_groups)
  if (filterGroups.length > 0) out.filter_groups = filterGroups
  return out
}

export type NotificationSwitchScope = 'all' | 'admin' | 'off'

export interface NotificationSwitchItem {
  mtype: string
  label: string
  desc: string
  action: NotificationSwitchScope
}

export const DEFAULT_NOTIFICATION_SCENARIOS: NotificationSwitchItem[] = [
  { mtype: '资源下载', label: '资源下载', desc: '种子添加、离线提交与下载开始', action: 'all' },
  { mtype: '整理入库', label: '整理入库', desc: '文件整理、STRM 生成与刮削完成', action: 'all' },
  { mtype: '订阅', label: '订阅动态', desc: '新增订阅、追更命中与洗版升级', action: 'all' },
  { mtype: '站点', label: '站点与签到', desc: '站点同步、熔断告警与 Cookie 过期', action: 'admin' },
  { mtype: '115风控', label: '115 风控保护（CloudGuard）', desc: '限流冷却、凭据失效与云端变更同步（LifeEvent）异常', action: 'admin' },
  { mtype: '媒体服务器', label: '媒体服务器', desc: 'Emby 删片二次确认与刷新失败', action: 'admin' },
  { mtype: '系统', label: '系统与插件', desc: '任务异常、版本更新与定时维护报告', action: 'admin' },
]

export const DOWNLOADER_TYPE_META: Record<string, { label: string; short: string; toneClass: string }> = {
  qbittorrent: { label: 'qBittorrent', short: 'qB', toneClass: 'bg-[var(--tone-sky-soft)] text-[var(--tone-sky)]' },
  transmission: { label: 'Transmission', short: 'TR', toneClass: 'bg-[var(--tone-rose-soft)] text-[var(--tone-rose)]' },
  rtorrent: { label: 'rTorrent', short: 'rT', toneClass: 'bg-[var(--tone-amber-soft)] text-[var(--tone-amber)]' },
  custom: { label: '自定义下载器', short: 'DL', toneClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]' },
}

export const MEDIASERVER_TYPE_META: Record<string, { label: string; short: string; toneClass: string }> = {
  emby: { label: 'Emby', short: 'EM', toneClass: 'bg-[var(--tone-emerald-soft)] text-[var(--tone-emerald)]' },
  jellyfin: { label: 'Jellyfin', short: 'JF', toneClass: 'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]' },
  plex: { label: 'Plex', short: 'PX', toneClass: 'bg-[var(--tone-amber-soft)] text-[var(--tone-amber)]' },
  custom: { label: '自定义媒体服', short: 'MS', toneClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]' },
}

export const STORAGE_TYPE_META: Record<string, { label: string; short: string; toneClass: string }> = {
  local: { label: '本地存储', short: '本地', toneClass: 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]' },
  u115: { label: '115 网盘', short: '115', toneClass: 'bg-[var(--tone-sky-soft)] text-[var(--tone-sky)]' },
  alipan: { label: '阿里云盘', short: '阿里', toneClass: 'bg-[var(--tone-indigo-soft)] text-[var(--tone-indigo)]' },
  openlist: { label: 'OpenList', short: 'OL', toneClass: 'bg-[var(--tone-cyan-soft)] text-[var(--tone-cyan)]' },
  alist: { label: 'Alist / WebDAV', short: 'AL', toneClass: 'bg-[var(--tone-teal-soft)] text-[var(--tone-teal)]' },
  rclone: { label: 'Rclone', short: 'RC', toneClass: 'bg-[var(--tone-emerald-soft)] text-[var(--tone-emerald)]' },
  smb: { label: 'SMB / NAS', short: 'SMB', toneClass: 'bg-[var(--tone-amber-soft)] text-[var(--tone-amber)]' },
  custom: { label: '自定义存储', short: '盘', toneClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]' },
}

export const NOTIFICATION_TYPE_META: Record<string, { label: string; short: string; toneClass: string }> = {
  telegram: { label: 'Telegram', short: 'TG', toneClass: 'bg-[var(--tone-sky-soft)] text-[var(--tone-sky)]' },
  wechat: { label: '企业微信', short: '企微', toneClass: 'bg-[var(--tone-emerald-soft)] text-[var(--tone-emerald)]' },
  webhook: { label: 'Webhook', short: 'WH', toneClass: 'bg-[var(--tone-amber-soft)] text-[var(--tone-amber)]' },
  apppush: { label: 'App 推送', short: 'APP', toneClass: 'bg-[var(--tone-violet-soft)] text-[var(--tone-violet)]' },
}

export const TRANSFER_TYPE_LABELS: Record<string, string> = {
  move: '移动',
  copy: '复制',
  link: '硬链接',
  softlink: '软链接',
  rclone_copy: 'Rclone 复制',
  rclone_move: 'Rclone 移动',
}

export const MONITOR_TYPE_LABELS: Record<string, string> = {
  '': '不整理',
  downloader: '下载器监控',
  monitor: '目录监控',
  manual: '手动整理',
}

export const TORRENT_PRIORITY_OPTIONS = [
  { value: 'torrent', label: '资源优先级（规则组）' },
  { value: 'site', label: '站点优先级' },
  { value: 'seeder', label: '做种人数优先' },
  { value: 'upload', label: '站点上传量优先' },
]

export const SEARCH_SOURCE_OPTIONS = [
  { value: 'themoviedb', label: 'TMDB (TheMovieDb)', desc: '主力影视元数据与全语种海报' },
  { value: 'douban', label: '豆瓣 (Douban)', desc: '中文片名、简介与国产剧集补全' },
  { value: 'bangumi', label: 'Bangumi 番组计划', desc: '日番/动画分季与放送信息' },
  { value: 'anilist', label: 'AniList', desc: '国际动漫索引与罗马音/英文别名' },
] as const

export const SUBSCRIBE_SEARCH_INTERVAL_OPTIONS = [
  { value: '0', label: '关闭' },
  { value: '24', label: '每 24 小时' },
  { value: '72', label: '每 72 小时' },
  { value: '168', label: '每 168 小时' },
] as const

export const RENAME_JINJA_VARIABLES: Array<{ token: string; label: string }> = [
  { token: '{{title}}', label: '媒体标题' },
  { token: '{{en_title}}', label: '英文标题' },
  { token: '{{year}}', label: '年份' },
  { token: '{{season_episode}}', label: '季集 SxxExx' },
  { token: '{{videoFormat}}', label: '分辨率' },
  { token: '{{resourceType}}', label: '来源品质' },
  { token: '{{resourceEffect}}', label: 'HDR / 杜比' },
  { token: '{{videoCodec}}', label: '视频编码' },
  { token: '{{audioCodec}}', label: '音频编码' },
  { token: '{{resourceTeam}}', label: '制作组' },
  { token: '{{variant}}', label: '版本变体' },
  { token: '{{fileExt}}', label: '扩展名' },
]

export interface L3FeatureMeta {
  value: string
  label: string
  shortLabel: string
  group: '画质与动态范围' | '字幕与音轨' | '站点与制作'
  defaultWeight: number
}

export const L3_FEATURE_CATALOG: L3FeatureMeta[] = [
  { value: 'dvp8', label: '杜比视界 P8 (兼容 HDR10)', shortLabel: '杜比视界 P8', group: '画质与动态范围', defaultWeight: 40 },
  { value: 'dvp7', label: '杜比视界 P7 (蓝光原盘)', shortLabel: '杜比视界 P7', group: '画质与动态范围', defaultWeight: 35 },
  { value: 'dolby', label: '任意杜比视界 (DV)', shortLabel: '杜比视界', group: '画质与动态范围', defaultWeight: 30 },
  { value: 'hdr10p', label: 'HDR10+ 动态元数据', shortLabel: 'HDR10+', group: '画质与动态范围', defaultWeight: 25 },
  { value: 'hdr', label: 'HDR / HDR10', shortLabel: 'HDR10', group: '画质与动态范围', defaultWeight: 15 },
  { value: 'remux', label: 'REMUX 原盘直出', shortLabel: 'REMUX', group: '画质与动态范围', defaultWeight: 20 },
  { value: 'bluray', label: 'BluRay 蓝光', shortLabel: '蓝光', group: '画质与动态范围', defaultWeight: 15 },
  { value: 'bdrip', label: 'BDRip 蓝光压制', shortLabel: 'BDRip', group: '画质与动态范围', defaultWeight: 15 },
  { value: 'pure_webdl', label: '纯正 WEB-DL (非 WEBRip)', shortLabel: '纯正 WEB-DL', group: '画质与动态范围', defaultWeight: 12 },
  { value: 'webdl', label: 'WEB-DL 流媒体原盘', shortLabel: 'WEB-DL', group: '画质与动态范围', defaultWeight: 10 },
  { value: 'hq', label: 'HQ 高码 / 臻彩 / EDR', shortLabel: 'HQ 高码', group: '画质与动态范围', defaultWeight: 20 },
  { value: 'hevc', label: 'HEVC / H.265 编码', shortLabel: 'HEVC', group: '画质与动态范围', defaultWeight: 10 },
  { value: 'av1', label: 'AV1 高效编码', shortLabel: 'AV1', group: '画质与动态范围', defaultWeight: 10 },
  { value: '60fps', label: '60fps 高帧率', shortLabel: '60fps', group: '画质与动态范围', defaultWeight: 15 },
  { value: 'chinese_sub', label: '中文字幕 (简繁/内封)', shortLabel: '中文字幕', group: '字幕与音轨', defaultWeight: 35 },
  { value: 'effect_sub', label: '特效字幕 (ASS/特效)', shortLabel: '特效字幕', group: '字幕与音轨', defaultWeight: 25 },
  { value: 'mandarin', label: '国语配音', shortLabel: '国语配音', group: '字幕与音轨', defaultWeight: 25 },
  { value: 'cantonese', label: '粤语配音', shortLabel: '粤语配音', group: '字幕与音轨', defaultWeight: 15 },
  { value: 'ddp', label: '高规音轨 (DDP/TrueHD/DTS/FLAC)', shortLabel: '高规音轨', group: '字幕与音轨', defaultWeight: 12 },
  { value: 'atmos', label: '杜比全景声 (Atmos)', shortLabel: '杜比全景声', group: '字幕与音轨', defaultWeight: 20 },
  { value: 'truehd', label: 'TrueHD 无损音轨', shortLabel: 'TrueHD', group: '字幕与音轨', defaultWeight: 15 },
  { value: 'dtshd', label: 'DTS-HD MA / DTS:X 无损', shortLabel: 'DTS-HD', group: '字幕与音轨', defaultWeight: 15 },
  { value: 'flac', label: 'FLAC 无损音轨', shortLabel: 'FLAC', group: '字幕与音轨', defaultWeight: 15 },
  { value: 'complete', label: '全集合集 (Complete/全集/完结)', shortLabel: '全集合集', group: '站点与制作', defaultWeight: 15 },
  { value: 'official', label: '官方压制组 / 官种标签', shortLabel: '官组/官种', group: '站点与制作', defaultWeight: 20 },
  { value: 'diy', label: 'DIY 原盘加字', shortLabel: 'DIY', group: '站点与制作', defaultWeight: 10 },
  { value: 'freeleech', label: '免费促销种 (Free)', shortLabel: '免费种', group: '站点与制作', defaultWeight: 15 },
  { value: 'seeders>=10', label: '活跃高做种 (≥10 人)', shortLabel: '高活跃做种', group: '站点与制作', defaultWeight: 10 },
]

export const L3_FEATURE_PRESETS = L3_FEATURE_CATALOG.map(item => ({
  value: item.value,
  label: item.shortLabel,
  defaultWeight: item.defaultWeight,
}))

export const RESOLUTION_OPTIONS = ['2160p', '1080p', '720p', '480p']
export const SOURCE_OPTIONS = ['Remux', 'BluRay', 'WEB-DL', 'HDTV', 'DVDRip', 'CAM']
export const CODEC_OPTIONS = ['HEVC', 'AVC', 'AV1', 'VP9']
export const DYNAMIC_OPTIONS = ['DVP8', 'DVP7', 'HDR10+', 'HDR10', 'HLG', 'SDR']

export const SOURCE_OPTION_ITEMS: Array<{ value: string; label: string }> = [
  { value: 'BDRIP', label: 'BDRip 蓝光压制' },
  { value: 'Remux', label: 'REMUX' },
  { value: 'BluRay', label: 'BluRay 蓝光' },
  { value: 'PUREWEBDL', label: '纯正 WEB-DL' },
  { value: 'WEB-DL', label: 'WEB-DL / Rip' },
  { value: 'BLU', label: '蓝光原盘 (BLU)' },
  { value: 'HDTV', label: 'HDTV' },
  { value: 'DVDRip', label: 'DVDRip' },
  { value: 'CAM', label: 'CAM 枪版' },
]

export const DYNAMIC_OPTION_ITEMS: Array<{ value: string; label: string }> = [
  { value: 'DVP8', label: '杜比视界 P8' },
  { value: 'DVP7', label: '杜比视界 P7' },
  { value: 'DOLBY', label: '任意杜比视界' },
  { value: 'HDR10+', label: 'HDR10+' },
  { value: 'HDR10', label: 'HDR10' },
  { value: 'HLG', label: 'HLG' },
  { value: 'SDR', label: 'SDR' },
]

export function normalizeDynamicRangeValue(raw: string): string {
  const s = String(raw || '').trim().toUpperCase().replace(/[\s_-]+/g, '')
  if (s === 'DVP8' || s === 'DOLBYP8') return 'DVP8'
  if (s === 'DVP7' || s === 'DOLBYP7') return 'DVP7'
  if (s === 'DVP5' || s === 'DOLBYP5') return 'DVP5'
  if (s === 'DOLBY' || s === 'DV' || s === 'DOVI') return 'DOLBY'
  if (s === 'HDR10+' || s === 'HDR10P' || s === 'HDR10PLUS') return 'HDR10+'
  if (s === 'HDR10' || s === 'HDR') return 'HDR10'
  if (s === 'HLG') return 'HLG'
  if (s === 'SDR') return 'SDR'
  return String(raw || '').trim()
}

export function formatDynamicRangeLabel(raw: string): string {
  const norm = normalizeDynamicRangeValue(raw)
  return DYNAMIC_OPTION_ITEMS.find(i => i.value === norm)?.label || raw
}

export const L2_TIER_QUICK_PRESETS: Array<{ label: string; tier: L2QualityTier }> = [
  {
    label: '4K REMUX / 蓝光',
    tier: { name: '4K REMUX / 蓝光', resolutions: ['2160p'], sources: ['Remux', 'BluRay'], video_codecs: ['HEVC'], dynamic_ranges: [] },
  },
  {
    label: '4K WEB-DL',
    tier: { name: '4K WEB-DL', resolutions: ['2160p'], sources: ['WEB-DL'], video_codecs: ['HEVC'], dynamic_ranges: [] },
  },
  {
    label: '1080p 蓝光',
    tier: { name: '1080p 蓝光 / REMUX', resolutions: ['1080p'], sources: ['Remux', 'BluRay'], video_codecs: [], dynamic_ranges: [] },
  },
  {
    label: '1080p WEB-DL',
    tier: { name: '1080p WEB-DL', resolutions: ['1080p'], sources: ['WEB-DL'], video_codecs: [], dynamic_ranges: [] },
  },
  {
    label: '任意兜底档',
    tier: { name: '通用兜底档', resolutions: [], sources: [], video_codecs: [], dynamic_ranges: [] },
  },
]

export interface FilterProfileTemplate {
  id: string
  label: string
  hint: string
  build: (name: string) => StructuredFilterProfile
}

export const FILTER_PROFILE_TEMPLATES: FilterProfileTemplate[] = [
  {
    id: '4k_collect',
    label: '4K 影音收藏',
    hint: '4K REMUX → 4K WEB-DL → 1080p 逐级洗版',
    build: name => ({
      name,
      description: '4K REMUX / BluRay / WEB-DL 逐级洗版，偏好杜比视界、中字与全景声',
      enabled: true,
      media_type: '',
      l1: {
        blocked_resolutions: ['480p'],
        blocked_sources: ['CAM'],
        block_dvp5: false,
        require_chinese_sub: false,
        block_hit_and_run: false,
        min_seeders: 1,
      },
      l2_tiers: [
        { name: '4K REMUX / 蓝光', resolutions: ['2160p'], sources: ['Remux', 'BluRay'], video_codecs: ['HEVC'], dynamic_ranges: [] },
        { name: '4K WEB-DL', resolutions: ['2160p'], sources: ['WEB-DL'], video_codecs: ['HEVC'], dynamic_ranges: [] },
        { name: '1080p 蓝光 / WEB', resolutions: ['1080p'], sources: ['Remux', 'BluRay', 'WEB-DL'], video_codecs: [], dynamic_ranges: [] },
      ],
      l3_weights: [
        { id: 'w-dvp8', label: '杜比视界 P8', feature: 'dvp8', weight: 40 },
        { id: 'w-zhsub', label: '中文字幕', feature: 'chinese_sub', weight: 35 },
        { id: 'w-atmos', label: '杜比全景声', feature: 'atmos', weight: 20 },
        { id: 'w-free', label: '免费种', feature: 'freeleech', weight: 15 },
      ],
      upgrade_min_delta: 25,
    }),
  },
  {
    id: 'jp_kr_drama',
    label: '日韩剧追更',
    hint: '4K/1080p WEB-DL，优先中字与官组',
    build: name => ({
      name,
      description: '适合日剧/韩剧/美剧追更，优先熟肉中字、特效字幕与一线官组',
      enabled: true,
      media_type: '电视剧',
      l1: {
        blocked_resolutions: ['480p'],
        blocked_sources: ['CAM', 'DVDRip'],
        block_dvp5: false,
        require_chinese_sub: true,
        block_hit_and_run: false,
        min_seeders: 1,
      },
      l2_tiers: [
        { name: '4K WEB-DL', resolutions: ['2160p'], sources: ['WEB-DL'], video_codecs: [], dynamic_ranges: [] },
        { name: '1080p WEB-DL / 蓝光', resolutions: ['1080p'], sources: ['WEB-DL', 'BluRay'], video_codecs: [], dynamic_ranges: [] },
        { name: '1080p 通用兜底', resolutions: ['1080p'], sources: [], video_codecs: [], dynamic_ranges: [] },
      ],
      l3_weights: [
        { id: 'w-effect', label: '特效字幕', feature: 'effect_sub', weight: 30 },
        { id: 'w-zhsub', label: '中文字幕', feature: 'chinese_sub', weight: 25 },
        { id: 'w-official', label: '官组/官种', feature: 'official', weight: 20 },
        { id: 'w-free', label: '免费种', feature: 'freeleech', weight: 10 },
      ],
      upgrade_min_delta: 20,
    }),
  },
  {
    id: 'anime',
    label: '动漫番剧',
    hint: 'BDRip 收藏优先，兼顾新番熟肉字幕组',
    build: name => ({
      name,
      description: '适合日漫番剧追更与 BD 洗版，优先简繁特效字幕与知名字幕组',
      enabled: true,
      media_type: '电视剧',
      l1: {
        blocked_resolutions: ['480p'],
        blocked_sources: ['CAM'],
        block_dvp5: false,
        require_chinese_sub: false,
        block_hit_and_run: false,
        min_seeders: 1,
      },
      l2_tiers: [
        { name: 'BD 蓝光洗版档', resolutions: ['2160p', '1080p'], sources: ['BluRay', 'Remux'], video_codecs: [], dynamic_ranges: [] },
        { name: '1080p WEB 新番档', resolutions: ['1080p'], sources: ['WEB-DL'], video_codecs: [], dynamic_ranges: [] },
        { name: '番剧通用兜底', resolutions: [], sources: [], video_codecs: [], dynamic_ranges: [] },
      ],
      l3_weights: [
        { id: 'w-effect', label: '特效字幕', feature: 'effect_sub', weight: 35 },
        { id: 'w-zhsub', label: '中文字幕', feature: 'chinese_sub', weight: 30 },
        { id: 'w-team', label: '知名番剧字幕组', feature: 'team:LoliHouse|VCB-Studio|Nekomoe|ANi|Sakurato|Snow-Raws', weight: 25 },
        { id: 'w-flac', label: 'FLAC 无损音轨', feature: 'flac', weight: 15 },
      ],
      upgrade_min_delta: 20,
    }),
  },
  {
    id: 'slim_1080p',
    label: '省流 1080P',
    hint: '屏蔽 4K、限制单集体积、优先 HEVC',
    build: name => ({
      name,
      description: '控制硬盘空间占用，仅收 1080p 资源并限制单集最大体积',
      enabled: true,
      media_type: '',
      l1: {
        blocked_resolutions: ['2160p', '480p'],
        blocked_sources: ['CAM', 'Remux'],
        block_dvp5: false,
        require_chinese_sub: false,
        block_hit_and_run: false,
        min_seeders: 1,
        max_size_gb_per_episode: 5,
      },
      l2_tiers: [
        { name: '1080p HEVC 优选', resolutions: ['1080p'], sources: ['WEB-DL', 'BluRay'], video_codecs: ['HEVC'], dynamic_ranges: [] },
        { name: '1080p 通用档', resolutions: ['1080p'], sources: [], video_codecs: [], dynamic_ranges: [] },
      ],
      l3_weights: [
        { id: 'w-zhsub', label: '中文字幕', feature: 'chinese_sub', weight: 35 },
        { id: 'w-hevc', label: 'HEVC', feature: 'hevc', weight: 15 },
        { id: 'w-free', label: '免费种', feature: 'freeleech', weight: 15 },
      ],
      upgrade_min_delta: 20,
    }),
  },
  {
    id: 'blank',
    label: '空白自定义',
    hint: '干净模板，按需自由配置',
    build: name => ({
      name,
      description: '',
      enabled: true,
      media_type: '',
      l1: {
        blocked_resolutions: [],
        blocked_sources: ['CAM'],
        block_dvp5: false,
        require_chinese_sub: false,
        block_hit_and_run: false,
        min_seeders: 0,
      },
      l2_tiers: [
        { name: '通用档', resolutions: [], sources: [], video_codecs: [], dynamic_ranges: [] },
      ],
      l3_weights: [],
      upgrade_min_delta: 25,
    }),
  },
]

export const CUSTOM_RULE_TEMPLATES: Array<{
  label: string
  name: string
  include?: string
  exclude?: string
  size_range?: string
  seeders?: string
  description: string
}> = [
  {
    label: '一线官组',
    name: '一线官组',
    include: '(FRDS|ADWeb|HHWEB|UBWEB|CHDWEB|WiKi|HDSWEB)',
    description: '命中常见 PT 一线官组发布',
  },
  {
    label: '知名字幕组',
    name: '知名字幕组',
    include: '(LoliHouse|VCB-Studio|Nekomoe|ANi|Sakurato|Snow-Raws)',
    description: '命中常见优质动漫/剧集字幕组',
  },
  {
    label: '排除抢先/删减版',
    name: '排除抢先与删减版',
    exclude: 'CAM|TS|TC|枪版|抢先版|解说|删减|韩版硬字',
    description: '屏蔽枪版、解说或硬字幕劣质源',
  },
  {
    label: '单集合理体积',
    name: '单集 1-8GB 且活跃做种',
    size_range: '1-8',
    seeders: '2',
    description: '限制单集等效体积 1-8 GB 且至少 2 人做种',
  },
]

/** 统计单条 L1-L3 规则组共引用了多少条去重后的自定义规则 ID */
export function getProfileReferencedRuleIds(profile: StructuredFilterProfile): string[] {
  const set = new Set<string>()
  for (const id of profile.l1?.include_rule_ids || []) if (id) set.add(id)
  for (const id of profile.l1?.exclude_rule_ids || []) if (id) set.add(id)
  for (const tier of profile.l2_tiers || []) {
    for (const id of tier.custom_rule_ids || []) if (id) set.add(id)
  }
  for (const w of profile.l3_weights || []) {
    if (w.rule_id) set.add(w.rule_id)
    else if (typeof w.feature === 'string' && w.feature.toLowerCase().startsWith('rule:')) {
      const rid = w.feature.slice(5).trim()
      if (rid) set.add(rid)
    }
  }
  return Array.from(set)
}

export type ScrapingPolicyValue = 'skip' | 'missingOnly' | 'overwrite'

export const SCRAPING_SECTIONS: Array<{
  section: string
  label: string
  items: Array<{ key: string; label: string }>
}> = [
  {
    section: 'movie',
    label: '电影刮削',
    items: [
      { key: 'movie_nfo', label: 'NFO 元数据' },
      { key: 'movie_poster', label: '封面海报 (Poster)' },
      { key: 'movie_backdrop', label: '背景图 (Backdrop)' },
      { key: 'movie_logo', label: '透明 Logo' },
      { key: 'movie_disc', label: '光盘图 (Disc)' },
      { key: 'movie_thumb', label: '缩略图 (Thumb)' },
    ],
  },
  {
    section: 'tv',
    label: '剧集刮削',
    items: [
      { key: 'tv_nfo', label: '剧集 NFO' },
      { key: 'tv_poster', label: '剧集海报' },
      { key: 'tv_backdrop', label: '剧集背景图' },
      { key: 'tv_logo', label: '剧集 Logo' },
      { key: 'season_poster', label: '季海报' },
      { key: 'episode_nfo', label: '单集 NFO' },
      { key: 'episode_thumb', label: '单集缩略图' },
    ],
  },
]

/** 检测是否为后端脱敏返回的掩码密钥（如 "ab******yz" 或 "******"）。 */
export function isMaskedSecret(val: unknown): boolean {
  if (typeof val !== 'string') return false
  const s = val.trim()
  return s.length > 0 && (s.includes('***') || /^•{4,}$/.test(s))
}

export function formatBytes(bytes?: number): string {
  if (!bytes || !Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let i = 0
  let v = bytes
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`
}

export function formatSpeed(bytesPerSec?: number): string {
  if (!bytesPerSec || !Number.isFinite(bytesPerSec) || bytesPerSec <= 0) return '0 B/s'
  return `${formatBytes(bytesPerSec)}/s`
}

export function createDefaultDownloader(type: DownloaderType = 'qbittorrent', existingCount = 0): DownloaderConf {
  const meta = DOWNLOADER_TYPE_META[type] || DOWNLOADER_TYPE_META.custom
  return {
    name: existingCount === 0 ? meta.label : `${meta.label}-${existingCount + 1}`,
    type,
    default: existingCount === 0,
    bt_default: false,
    enabled: true,
    path_mapping: [],
    config: {
      host: '',
      username: '',
      password: '',
      category: true,
      sequential: false,
      force_resume: false,
    },
  }
}

export function createDefaultMediaServer(type: MediaServerType = 'emby', existingCount = 0): MediaServerConf {
  const meta = MEDIASERVER_TYPE_META[type] || MEDIASERVER_TYPE_META.custom
  return {
    name: existingCount === 0 ? meta.label : `${meta.label}-${existingCount + 1}`,
    type,
    enabled: true,
    sync_libraries: ['all'],
    config: {
      host: '',
      play_host: '',
      apikey: '',
      username: '',
    },
  }
}

export function createDefaultStorage(type: StorageType = 'local', existingCount = 0): StorageConf {
  const meta = STORAGE_TYPE_META[type] || STORAGE_TYPE_META.custom
  return {
    name: existingCount === 0 ? meta.label : `${meta.label}-${existingCount + 1}`,
    type,
    config: type === 'local' ? { path: '/media' } : {},
  }
}

export function createDefaultDirectory(existingCount = 0): TransferDirectoryConf {
  return {
    name: `目录配置 ${existingCount + 1}`,
    storage: 'local',
    download_path: '/downloads',
    priority: existingCount,
    monitor_type: 'downloader',
    monitor_mode: 'fast',
    media_type: '',
    media_category: '',
    transfer_type: 'link',
    library_storage: 'local',
    library_path: '/media',
    library_type_folder: true,
    library_category_folder: true,
    renaming: true,
    scraping: true,
    notify: true,
    overwrite_mode: 'size',
    strm_output_dir: '/media/strm',
  }
}

export function createDefaultNotification(type: NotificationChannelType = 'telegram', existingCount = 0): NotificationConf {
  const meta = NOTIFICATION_TYPE_META[type] || { label: '通知渠道' }
  return {
    name: existingCount === 0 ? meta.label : `${meta.label}-${existingCount + 1}`,
    type,
    enabled: true,
    config:
      type === 'telegram'
        ? { TELEGRAM_TOKEN: '', TELEGRAM_CHAT_ID: '', TELEGRAM_API_URL: '', TELEGRAM_RICH_MESSAGE: true }
        : type === 'wechat'
          ? { WECHAT_CORPID: '', WECHAT_APP_SECRET: '', WECHAT_APP_ID: '' }
          : type === 'webhook'
            ? { WEBHOOK_URL: '', WEBHOOK_METHOD: 'POST' }
            : { PUSH_RELAY_URL: '', PUSH_RELAY_KEY: '' },
  }
}

export function createDefaultFilterProfile(existingCount = 0): StructuredFilterProfile {
  return FILTER_PROFILE_TEMPLATES[0].build(existingCount === 0 ? '默认 4K 洗版' : `规则组 ${existingCount + 1}`)
}

export function createDefaultCustomRule(existingIds: string[]): CustomFilterRule {
  let idx = existingIds.length + 1
  let id = `RULE${idx}`
  while (existingIds.includes(id)) {
    idx += 1
    id = `RULE${idx}`
  }
  return {
    id,
    name: `自定义规则 ${idx}`,
    include: '',
    exclude: '',
    size_range: '',
    seeders: '',
    description: '',
  }
}
