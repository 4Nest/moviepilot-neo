export interface HydratedInstanceBadge {
  name: string
  type: string
  host?: string
  enabled?: boolean
  hasSecretMasked?: boolean
}

export interface SettingsHydrationBundle {
  env?: Record<string, any> | null
  downloaders?: any
  mediaServers?: any
  storages?: any
  u115StrmConfig?: any
  cloud115Config?: any
  extModelConfig?: any
  notifications?: any
  directories?: any
  customIdentifiers?: any
  customReleaseGroups?: any
  wordsSyncSources?: any
  transferExcludeTags?: any
  transferExcludeWords?: any
  siteNetwork?: any
  mountedLocalDiskDeleteEmptyDirs?: any
  transferMediaInfoProbe?: any
  searchStrategy?: any
  filterSubscribeStrategy?: any
  searchSourceSetting?: any
  searchFilterRuleGroups?: any
  subscribeFilterRuleGroups?: any
  bestVersionFilterRuleGroups?: any
  mediaProxyConfig?: Record<string, any> | null
}

export interface HydratedSettingsResult {
  patch: Record<string, any>
  downloaderBadges: HydratedInstanceBadge[]
  mediaServerBadges: HydratedInstanceBadge[]
  storageBadges: HydratedInstanceBadge[]
  notificationBadges: HydratedInstanceBadge[]
}

/** 解包 GET /api/v1/system/setting/{key} 的 { success, data: { value } } 信封。 */
export function unwrapSettingValue<T = any>(res: any): T | null {
  if (res === null || res === undefined) return null
  if (typeof res === 'object' && 'data' in res) {
    const d = res.data
    if (d && typeof d === 'object' && 'value' in d) {
      return d.value as T
    }
    return d as T
  }
  if (typeof res === 'object' && 'value' in res) {
    return res.value as T
  }
  return res as T
}

function asArray(val: any): any[] {
  return Array.isArray(val) ? val : []
}

function nonEmptyStr(val: unknown): string | undefined {
  if (typeof val !== 'string') return undefined
  const s = val.trim()
  return s.length > 0 ? s : undefined
}

function stringifyEntry(v: unknown): string {
  if (v === null || v === undefined) return ''
  if (typeof v === 'string') return v.trim()
  if (typeof v === 'number' || typeof v === 'boolean') return String(v)
  if (typeof v === 'object') {
    const obj = v as Record<string, unknown>
    for (const key of ['url', 'value', 'source', 'path', 'name']) {
      if (typeof obj[key] === 'string' && obj[key].trim()) {
        return obj[key].trim()
      }
    }
    return ''
  }
  return ''
}

function toLineString(val: unknown): string | undefined {
  if (Array.isArray(val)) {
    const items = val.map(stringifyEntry).filter(Boolean)
    return items.length > 0 ? items.join('\n') : undefined
  }
  return nonEmptyStr(val)
}

function toCommaString(val: unknown): string | undefined {
  if (Array.isArray(val)) {
    const items = val.map(stringifyEntry).filter(Boolean)
    return items.length > 0 ? items.join(',') : undefined
  }
  return nonEmptyStr(val)
}

function formatPathMapping(mapping: unknown): string | undefined {
  if (Array.isArray(mapping)) {
    const lines = mapping
      .map(pair => {
        if (Array.isArray(pair) && pair.length >= 2) {
          return `${pair[0]}:${pair[1]}`
        }
        if (typeof pair === 'string') return pair.trim()
        return ''
      })
      .filter(Boolean)
    return lines.length > 0 ? lines.join('\n') : undefined
  }
  return nonEmptyStr(mapping)
}

export function parsePathMappingLines(text: string): Array<[string, string]> {
  return text
    .split('\n')
    .map(l => l.trim())
    .filter(Boolean)
    .map(line => {
      const idx = line.indexOf(':')
      if (idx <= 0) return null
      return [line.slice(0, idx).trim(), line.slice(idx + 1).trim()] as [string, string]
    })
    .filter((x): x is [string, string] => x !== null && Boolean(x[0]) && Boolean(x[1]))
}

function pickPrimaryInstance(list: any[], preferTypes?: string[]): any | null {
  if (list.length === 0) return null
  if (preferTypes?.length) {
    const matchEnabled = list.find(i => i?.enabled !== false && preferTypes.includes(String(i?.type || '').toLowerCase()))
    if (matchEnabled) return matchEnabled
    const matchAny = list.find(i => preferTypes.includes(String(i?.type || '').toLowerCase()))
    if (matchAny) return matchAny
  }
  return list.find(i => i?.default) || list.find(i => i?.enabled !== false) || list[0]
}

/**
 * 将后端存量 systemconfig 各类结构化配置与 /system/env 统一水合到设置中心扁平表单字段，
 * 确保老用户挂载存量 user.db 打开 /settings 即刻看到全部已迁移参数且敏感密钥保持脱敏掩码。
 */
export function hydrateSettingsForm(bundle: SettingsHydrationBundle): HydratedSettingsResult {
  const patch: Record<string, any> = {}

  // 1. /api/v1/system/env（大小写兼容吸收）
  const env = bundle.env && typeof bundle.env === 'object' ? bundle.env : {}
  const envLookup = (key: string) => env[key] ?? env[key.toUpperCase()] ?? env[key.toLowerCase()]
  const envStringMap: Array<[string, string]> = [
    ['PROXY_HOST', 'proxy_host'],
    ['COOKIECLOUD_HOST', 'cookiecloud_host'],
    ['COOKIECLOUD_KEY', 'cookiecloud_key'],
    ['COOKIECLOUD_PASSWORD', 'cookiecloud_password'],
    ['TMDB_IMAGE_DOMAIN', 'tmdb_image_domain'],
    ['MOVIE_RENAME_FORMAT', 'movie_rename_format'],
    ['TV_RENAME_FORMAT', 'tv_rename_format'],
    ['REDIRECT_BASE_URL', 'redirect_base_url'],
    ['U115_AUTH_MODE', 'u115_channel_priority'],
    ['CUSTOMIZATION_PLACEHOLDER', 'customization_placeholder'],
    ['TORRENT_TAG', 'torrent_tag'],
    ['SEARCH_SOURCE', 'search_source'],
    ['SUBSCRIBE_SEARCH_INTERVAL', 'subscribe_search_interval'],
  ]
  for (const [envKey, field] of envStringMap) {
    const v = nonEmptyStr(envLookup(envKey))
    if (v !== undefined) patch[field] = v
  }
  const envNumMap: Array<[string, string]> = [
    ['U115_QPS_LIMIT', 'u115_api_qps'],
    ['U115_DOWNURL_QPS', 'u115_downurl_qps'],
    ['NEOWARP_PORT', 'neowarp_port'],
    ['META_CACHE_EXPIRE', 'meta_cache_days'],
    ['EMBY_REFRESH_DEBOUNCE_SEC', 'emby_refresh_debounce'],
    ['SEARCH_RESOURCE_PAGES', 'search_resource_pages'],
  ]
  for (const [envKey, field] of envNumMap) {
    const raw = envLookup(envKey)
    if (raw !== undefined && raw !== null && raw !== '') {
      const n = Number(raw)
      if (Number.isFinite(n) && n > 0) patch[field] = n
    }
  }
  const delConfirmEnv = envLookup('EMBY_DELETE_CONFIRM_ENABLED')
  if (typeof delConfirmEnv === 'boolean') patch.emby_delete_confirm = delConfirmEnv
  const plexLocalEnv = envLookup('PLEX_LOCAL_REFRESH')
  if (typeof plexLocalEnv === 'boolean') patch.plex_local_refresh = plexLocalEnv
  const searchMultiEnv = envLookup('SEARCH_MULTIPLE_NAME')
  if (typeof searchMultiEnv === 'boolean') patch.search_multiple_name = searchMultiEnv
  const subIntervalNum = envLookup('SUBSCRIBE_SEARCH_INTERVAL')
  if (subIntervalNum !== undefined && subIntervalNum !== null && String(subIntervalNum).trim() !== '') {
    patch.subscribe_search_interval = String(subIntervalNum).trim()
  }

  // 2. Downloaders（数组对象回显主下载器 host、路径映射与实例清单）
  const downloaders = asArray(bundle.downloaders)
  const downloaderBadges: HydratedInstanceBadge[] = downloaders.map(d => ({
    name: String(d?.name || d?.type || '下载器'),
    type: String(d?.type || 'qbittorrent'),
    host: nonEmptyStr(d?.config?.host),
    enabled: d?.enabled !== false,
    hasSecretMasked: Boolean(d?.config?.password),
  }))
  const primaryDl = pickPrimaryInstance(downloaders)
  if (primaryDl) {
    const host = nonEmptyStr(primaryDl.config?.host)
    if (host) patch.qb_host = host
    const pm = formatPathMapping(primaryDl.path_mapping ?? primaryDl.config?.path_mapping)
    if (pm) patch.qb_path_mapping = pm
  }

  // 3. MediaServers（数组对象回显 Emby/Jellyfin 主实例与全量列表）
  const mediaServers = asArray(bundle.mediaServers)
  const mediaServerBadges: HydratedInstanceBadge[] = mediaServers.map(ms => ({
    name: String(ms?.name || ms?.type || '媒体服'),
    type: String(ms?.type || 'emby'),
    host: nonEmptyStr(ms?.config?.host),
    enabled: ms?.enabled !== false,
    hasSecretMasked: Boolean(ms?.config?.apikey || ms?.config?.token),
  }))
  const primaryEmby = pickPrimaryInstance(mediaServers, ['emby', 'jellyfin']) || pickPrimaryInstance(mediaServers)
  if (primaryEmby) {
    const host = nonEmptyStr(primaryEmby.config?.host)
    if (host) patch.emby_host = host
    const name = nonEmptyStr(primaryEmby.name)
    if (name) patch.neowarp_upstream_server = name
  }

  // 4. Storages + Cloud115Config / U115StrmConfig
  const storages = asArray(bundle.storages)
  const storageBadges: HydratedInstanceBadge[] = storages.map(st => ({
    name: String(st?.name || st?.type || '存储'),
    type: String(st?.type || 'local'),
    enabled: true,
    hasSecretMasked: Boolean(st?.config?.access_token || st?.config?.cookies || st?.config?.cookie),
  }))
  const u115Obj = {
    ...(bundle.cloud115Config && typeof bundle.cloud115Config === 'object' ? bundle.cloud115Config : {}),
    ...(bundle.u115StrmConfig && typeof bundle.u115StrmConfig === 'object' ? bundle.u115StrmConfig : {}),
  }
  if (nonEmptyStr(u115Obj.channel_priority || u115Obj.u115_channel_priority)) {
    patch.u115_channel_priority = nonEmptyStr(u115Obj.channel_priority || u115Obj.u115_channel_priority)
  }
  if (Number.isFinite(Number(u115Obj.api_qps ?? u115Obj.u115_api_qps)) && Number(u115Obj.api_qps ?? u115Obj.u115_api_qps) > 0) {
    patch.u115_api_qps = Number(u115Obj.api_qps ?? u115Obj.u115_api_qps)
  }
  if (Number.isFinite(Number(u115Obj.downurl_qps ?? u115Obj.u115_downurl_qps)) && Number(u115Obj.downurl_qps ?? u115Obj.u115_downurl_qps) > 0) {
    patch.u115_downurl_qps = Number(u115Obj.downurl_qps ?? u115Obj.u115_downurl_qps)
  }
  if (nonEmptyStr(u115Obj.strm_output_dir || u115Obj.dir_strm_output)) {
    patch.dir_strm_output = nonEmptyStr(u115Obj.strm_output_dir || u115Obj.dir_strm_output)
  }
  if (nonEmptyStr(u115Obj.strm_url_template || u115Obj.dir_strm_template)) {
    patch.dir_strm_template = nonEmptyStr(u115Obj.strm_url_template || u115Obj.dir_strm_template)
  }
  if (nonEmptyStr(u115Obj.redirect_base_url)) {
    patch.redirect_base_url = nonEmptyStr(u115Obj.redirect_base_url)
  }
  if (Number.isFinite(Number(u115Obj.lifeevent_interval_sec)) && Number(u115Obj.lifeevent_interval_sec) > 0) {
    patch.lifeevent_interval_sec = Number(u115Obj.lifeevent_interval_sec)
  }
  if (
    Number.isFinite(Number(u115Obj.cloudguard_cooldown_min)) &&
    Number(u115Obj.cloudguard_cooldown_min) > 0
  ) {
    patch.cloudguard_cooldown_min = Number(u115Obj.cloudguard_cooldown_min)
  }
  if (typeof u115Obj.strm_follow_subtitles === 'boolean') {
    patch.strm_follow_subtitles = u115Obj.strm_follow_subtitles
  }
  if (typeof u115Obj.bdmv_main_stream_strm === 'boolean') {
    patch.bdmv_main_stream_strm = u115Obj.bdmv_main_stream_strm
  }
  if (nonEmptyStr(u115Obj.audit_12libs_cron)) {
    patch.audit_12libs_cron = nonEmptyStr(u115Obj.audit_12libs_cron)
  }

  // 5. ExtModelConfig (外置 TSLM 网关)
  if (bundle.extModelConfig && typeof bundle.extModelConfig === 'object') {
    const ext = bundle.extModelConfig
    if (nonEmptyStr(ext.mode || ext.tslm_mode)) patch.tslm_mode = nonEmptyStr(ext.mode || ext.tslm_mode)
    if (nonEmptyStr(ext.endpoint || ext.tslm_endpoint)) patch.tslm_endpoint = nonEmptyStr(ext.endpoint || ext.tslm_endpoint)
    if (nonEmptyStr(ext.token || ext.api_key || ext.tslm_token)) patch.tslm_token = nonEmptyStr(ext.token || ext.api_key || ext.tslm_token)
    if (Number.isFinite(Number(ext.confidence_threshold ?? ext.tslm_confidence))) {
      patch.tslm_confidence = Number(ext.confidence_threshold ?? ext.tslm_confidence)
    }
  }

  // 6. Notifications（数组对象回显 Telegram 脱敏令牌与 Chat ID）
  const notifs = asArray(bundle.notifications)
  const notificationBadges: HydratedInstanceBadge[] = notifs.map(n => ({
    name: String(n?.name || n?.type || '通知渠道'),
    type: String(n?.type || 'telegram'),
    enabled: n?.enabled !== false,
    hasSecretMasked: Boolean(n?.config?.TELEGRAM_TOKEN || n?.config?.WECHAT_APP_SECRET || n?.config?.PUSH_RELAY_KEY),
  }))
  const tg = pickPrimaryInstance(notifs, ['telegram'])
  if (tg?.config) {
    const tok = nonEmptyStr(tg.config.TELEGRAM_TOKEN || tg.config.token)
    if (tok) patch.tg_bot_token = tok
    const chatId = nonEmptyStr(String(tg.config.TELEGRAM_CHAT_ID ?? tg.config.chat_id ?? ''))
    if (chatId) patch.tg_chat_id = chatId
    if (typeof tg.config.TELEGRAM_RICH_MESSAGE === 'boolean') {
      patch.tg_rich_html = tg.config.TELEGRAM_RICH_MESSAGE
    }
  }

  // 7. Directories
  const dirs = asArray(bundle.directories)
  if (dirs.length > 0) {
    const d0 = dirs[0]
    if (nonEmptyStr(d0?.download_path)) patch.dir_src_path = nonEmptyStr(d0.download_path)
    if (nonEmptyStr(d0?.library_storage)) patch.dir_dest_storage = nonEmptyStr(d0.library_storage)
    if (nonEmptyStr(d0?.library_path)) patch.dir_dest_path = nonEmptyStr(d0.library_path)
    if (nonEmptyStr(d0?.transfer_type)) patch.dir_transfer_type = nonEmptyStr(d0.transfer_type)
  }

  // 8. 词表、排除项与全局策略配置
  const ci = toLineString(bundle.customIdentifiers)
  if (ci) patch.custom_identifiers = ci
  const cg = toCommaString(bundle.customReleaseGroups)
  if (cg) patch.custom_release_groups = cg
  const ws = toLineString(bundle.wordsSyncSources)
  if (ws) patch.words_sync_sources = ws
  const excTags = toCommaString(bundle.transferExcludeTags)
  if (excTags) patch.transfer_exclude_tags = excTags
  const excWords = toCommaString(bundle.transferExcludeWords)
  if (excWords) patch.transfer_exclude_words = excWords

  if (bundle.siteNetwork && typeof bundle.siteNetwork === 'object') {
    const sn = bundle.siteNetwork
    if (nonEmptyStr(sn.auth_primary_site)) patch.auth_primary_site = nonEmptyStr(sn.auth_primary_site)
    if (nonEmptyStr(sn.auth_backup_site)) patch.auth_backup_site = nonEmptyStr(sn.auth_backup_site)
    if (typeof sn.cookiecloud_only_on_invalid === 'boolean') {
      patch.cookiecloud_only_on_invalid = sn.cookiecloud_only_on_invalid
    }
    if (Number.isFinite(Number(sn.sentinel_fail_threshold)) && Number(sn.sentinel_fail_threshold) > 0) {
      patch.sentinel_fail_threshold = Number(sn.sentinel_fail_threshold)
    }
  }
  if (typeof bundle.mountedLocalDiskDeleteEmptyDirs === 'boolean') {
    patch.mounted_delete_empty_dirs = bundle.mountedLocalDiskDeleteEmptyDirs
  }
  if (typeof bundle.transferMediaInfoProbe === 'boolean') {
    patch.transfer_mediainfo_probe = bundle.transferMediaInfoProbe
  }
  if (bundle.searchStrategy && typeof bundle.searchStrategy === 'object') {
    const ss = bundle.searchStrategy
    if (typeof ss.search_early_stop === 'boolean') patch.search_early_stop = ss.search_early_stop
    if (Number.isFinite(Number(ss.search_timeout_sec)) && Number(ss.search_timeout_sec) > 0) {
      patch.search_timeout_sec = Number(ss.search_timeout_sec)
    }
  }
  if (bundle.filterSubscribeStrategy && typeof bundle.filterSubscribeStrategy === 'object') {
    const fs = bundle.filterSubscribeStrategy
    if (nonEmptyStr(fs.subscribe_mode)) patch.subscribe_mode = nonEmptyStr(fs.subscribe_mode)
    if (Number.isFinite(Number(fs.subscribe_rss_interval)) && Number(fs.subscribe_rss_interval) > 0) {
      patch.subscribe_rss_interval = Number(fs.subscribe_rss_interval)
    }
    if (
      Number.isFinite(Number(fs.subscribe_search_concurrency)) &&
      Number(fs.subscribe_search_concurrency) > 0
    ) {
      patch.subscribe_search_concurrency = Number(fs.subscribe_search_concurrency)
    }
    if (Number.isFinite(Number(fs.subscribe_search_timeout)) && Number(fs.subscribe_search_timeout) > 0) {
      patch.subscribe_search_timeout = Number(fs.subscribe_search_timeout)
    }
    if (nonEmptyStr(fs.default_sub_rule_group)) patch.default_sub_rule_group = nonEmptyStr(fs.default_sub_rule_group)
    if (nonEmptyStr(fs.best_version_rule_group)) patch.best_version_rule_group = nonEmptyStr(fs.best_version_rule_group)
    if (typeof fs.subscribe_search_schedule === 'boolean') {
      patch.subscribe_search_schedule = fs.subscribe_search_schedule
      if (!fs.subscribe_search_schedule) {
        patch.subscribe_search_interval = '0'
      }
    }
    if (typeof fs.subscribe_local_check === 'boolean') {
      patch.subscribe_local_check = fs.subscribe_local_check
    }
    if (typeof fs.first_download_backfill === 'boolean') {
      patch.first_download_backfill = fs.first_download_backfill
    }
    if (fs.subscribe_search_interval !== undefined && fs.subscribe_search_interval !== null && String(fs.subscribe_search_interval).trim() !== '') {
      const ivStr = String(fs.subscribe_search_interval).trim()
      patch.subscribe_search_interval = ivStr
      if (ivStr === '0' || ivStr.toLowerCase() === 'off') {
        patch.subscribe_search_interval = '0'
        patch.subscribe_search_schedule = false
      }
    }
  }

  // 搜索源与多选有序过滤规则组水合
  const searchSrcSetting = toCommaString(bundle.searchSourceSetting)
  if (searchSrcSetting) patch.search_source = searchSrcSetting

  const normalizeRuleGroupNames = (raw: unknown): string[] | undefined => {
    if (Array.isArray(raw)) {
      const out = raw.map(v => String(v || '').trim()).filter(Boolean)
      return out.length > 0 ? Array.from(new Set(out)) : []
    }
    if (typeof raw === 'string' && raw.trim()) {
      return Array.from(
        new Set(
          raw
            .split(/[,，]/)
            .map(s => s.trim())
            .filter(Boolean),
        ),
      )
    }
    return undefined
  }

  const searchGroups = normalizeRuleGroupNames(bundle.searchFilterRuleGroups)
  if (searchGroups !== undefined) patch.search_filter_rule_groups = searchGroups
  const subGroups = normalizeRuleGroupNames(bundle.subscribeFilterRuleGroups)
  if (subGroups !== undefined) {
    patch.subscribe_filter_rule_groups = subGroups
  } else if (patch.default_sub_rule_group) {
    patch.subscribe_filter_rule_groups = [patch.default_sub_rule_group]
  }
  const bestGroups = normalizeRuleGroupNames(bundle.bestVersionFilterRuleGroups)
  if (bestGroups !== undefined) {
    patch.best_version_filter_rule_groups = bestGroups
  } else if (patch.best_version_rule_group) {
    patch.best_version_filter_rule_groups = [patch.best_version_rule_group]
  }

  // 9. /api/v1/mediaproxy/config (Neo-Warp)
  const mp = bundle.mediaProxyConfig && typeof bundle.mediaProxyConfig === 'object' ? bundle.mediaProxyConfig : null
  if (mp) {
    if (typeof mp.enabled === 'boolean') patch.neowarp_enabled = mp.enabled
    if (Number.isFinite(Number(mp.listen_port)) && Number(mp.listen_port) > 0) patch.neowarp_port = Number(mp.listen_port)
    if (nonEmptyStr(mp.redirect_base_url)) patch.redirect_base_url = nonEmptyStr(mp.redirect_base_url)
    if (nonEmptyStr(mp.ip_bucket_mode)) patch.neowarp_ip_bucket_mode = nonEmptyStr(mp.ip_bucket_mode)
    if (Number.isFinite(Number(mp.preheat_lead_seconds)) && Number(mp.preheat_lead_seconds) > 0) {
      patch.neowarp_lead_seconds = Number(mp.preheat_lead_seconds)
    }
    if (typeof mp.disable_transcode_for_strm === 'boolean') patch.neowarp_disable_strm_transcode = mp.disable_transcode_for_strm
  }

  return {
    patch,
    downloaderBadges,
    mediaServerBadges,
    storageBadges,
    notificationBadges,
  }
}

/**
 * 无损回写 Downloaders 数组：仅修改主下载器的 host 与 path_mapping，完整保留其余实例与掩码密码。
 */
export function mergeDownloadersForSave(existing: any, qbHost: string, qbPathMapping: string): any[] {
  const list = Array.isArray(existing) && existing.length > 0 ? structuredClone(existing) : []
  const parsedMapping = parsePathMappingLines(qbPathMapping)
  if (list.length === 0) {
    return [
      {
        name: 'qBittorrent',
        type: 'qbittorrent',
        default: true,
        enabled: true,
        config: { host: qbHost.trim() },
        path_mapping: parsedMapping,
      },
    ]
  }
  const target = list.find(i => i?.default) || list.find(i => i?.enabled !== false) || list[0]
  target.config = { ...(target.config || {}), host: qbHost.trim() }
  target.path_mapping = parsedMapping
  return list
}

/**
 * 无损回写 MediaServers 数组：仅修改主 Emby/Jellyfin 实例的 host，完整保留其余实例与掩码 apikey。
 */
export function mergeMediaServersForSave(existing: any, embyHost: string): any[] {
  const list = Array.isArray(existing) && existing.length > 0 ? structuredClone(existing) : []
  if (list.length === 0) {
    return [
      {
        name: 'Emby',
        type: 'emby',
        enabled: true,
        config: { host: embyHost.trim() },
      },
    ]
  }
  const target =
    list.find(i => i?.enabled !== false && ['emby', 'jellyfin'].includes(String(i?.type || '').toLowerCase())) ||
    list.find(i => ['emby', 'jellyfin'].includes(String(i?.type || '').toLowerCase())) ||
    list[0]
  target.config = { ...(target.config || {}), host: embyHost.trim() }
  return list
}

/**
 * 无损回写 Notifications 数组：仅更新 Telegram 实例字段，其余渠道与掩码 Token 交由后端 PreserveMaskedSecrets 保留。
 */
export function mergeNotificationsForSave(existing: any, tgToken: string, tgChatId: string, tgRichHtml: boolean): any[] {
  const list = Array.isArray(existing) && existing.length > 0 ? structuredClone(existing) : []
  const target = list.find(i => String(i?.type || '').toLowerCase() === 'telegram')
  if (!target) {
    return [
      ...list,
      {
        name: 'Telegram',
        type: 'telegram',
        enabled: true,
        config: {
          TELEGRAM_TOKEN: tgToken.trim(),
          TELEGRAM_CHAT_ID: tgChatId.trim(),
          TELEGRAM_RICH_MESSAGE: tgRichHtml,
        },
      },
    ]
  }
  target.config = {
    ...(target.config || {}),
    TELEGRAM_TOKEN: tgToken.trim(),
    TELEGRAM_CHAT_ID: tgChatId.trim(),
    TELEGRAM_RICH_MESSAGE: tgRichHtml,
  }
  return list
}
