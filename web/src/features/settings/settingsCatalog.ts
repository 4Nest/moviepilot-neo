export type SettingsDomainId = 'connectivity' | 'neowarp' | 'recognition' | 'transfer' | 'rules_system'

export interface SettingsDomainMeta {
  id: SettingsDomainId
  title: string
  subtitle: string
}

export interface SettingsModuleMeta {
  id: string
  domain: SettingsDomainId
  title: string
  description: string
  pinyin: string
  envKeys: string[]
  keywords: string[]
}

export const SETTINGS_DOMAINS: SettingsDomainMeta[] = [
  { id: 'connectivity', title: '连接与节点', subtitle: '115、下载器、媒体服、站点认证与代理' },
  { id: 'neowarp', title: '播放加速（Neo-Warp 302）', subtitle: 'Emby/Jellyfin 302 直链播放、预热与字幕缓存' },
  { id: 'recognition', title: '识别与刮削', subtitle: '内置词法（NeoLex v2）、外置识别模型（TSLM）与二级分类' },
  { id: 'transfer', title: '整理与 STRM', subtitle: '目录流水线、重命名模板与云端变更同步（LifeEvent）' },
  { id: 'rules_system', title: '规则、通知与系统', subtitle: '三层过滤规则（L1-L3）、通知渠道与系统维护' },
]

// 严格对齐第八章 5 大业务域 × 15 个高内聚模块
export const SETTINGS_MODULES: SettingsModuleMeta[] = [
  // 域 1：连接与节点 (①-④)
  {
    id: 'u115-storage',
    domain: 'connectivity',
    title: '115 与存储实例',
    description: '115 自建应用（PKCE）+ 多端 Cookie 双扫码、直链通道优先级、速率与风控熔断（CloudGuard）',
    pinyin: '115yccsl u115 cloudguard',
    envKeys: ['U115_AUTH_MODE', 'U115_QPS_LIMIT', 'U115_DOWNURL_QPS', 'STORAGE_CONF'],
    keywords: ['115', '云盘', 'PKCE', 'Cookie', '扫码', 'CloudGuard', 'QPS', 'WebDAV', 'OpenList', '存储'],
  },
  {
    id: 'downloaders',
    domain: 'connectivity',
    title: '下载器与路径映射',
    description: 'qBittorrent / Transmission / rTorrent 实例管理、容器路径映射与排除标签',
    pinyin: 'xzqyljys qbittorrent transmission rtorrent',
    envKeys: ['DOWNLOADER_CONF', 'TRANSFER_EXCLUDE_TAGS'],
    keywords: ['下载器', 'qB', 'TR', 'rTorrent', '路径映射', '保种', '标签'],
  },
  {
    id: 'mediaservers',
    domain: 'connectivity',
    title: '媒体服务器',
    description: 'Emby / Jellyfin / Plex 多实例连接、30s 局部刷新与 Emby 删片二次确认总开关',
    pinyin: 'mtfwq emby jellyfin plex',
    envKeys: ['MEDIASERVER_CONF', 'EMBY_DELETE_CONFIRM_ENABLED', 'EMBY_REFRESH_DEBOUNCE_SEC'],
    keywords: ['Emby', 'Jellyfin', 'Plex', '媒体服务器', '局部刷新', '删片确认'],
  },
  {
    id: 'site-auth',
    domain: 'connectivity',
    title: '站点认证、同步与网络代理',
    description: '站点用户认证状态卡（30 天离线宽限/主备切换）、CookieCloud、代理、DoH 与熔断哨兵',
    pinyin: 'zdrztbywldl cookiecloud proxy doh sentinel',
    envKeys: ['USER_SITE_AUTH_PARAMS', 'COOKIECLOUD_HOST', 'COOKIECLOUD_KEY', 'PROXY_HOST', 'GITHUB_TOKEN'],
    keywords: ['站点认证', '宽限', '主备站', 'CookieCloud', '代理', 'PROXY', 'DoH', '熔断', 'FlareSolverr'],
  },

  // 域 2：直链与反代 Neo-Warp (⑤-⑦)
  {
    id: 'neowarp-core',
    domain: 'neowarp',
    title: 'Emby/Jellyfin 302 反代总控',
    description: '反代独立端口、/redirect 前缀、PlaybackInfo 强制直连禁转码与 Web 跨域补丁（不含 Plex）',
    pinyin: 'emby jellyfin 302 fdzk neowarp redirect',
    envKeys: ['NEOWARP_ENABLED', 'NEOWARP_PORT', 'REDIRECT_BASE_URL', 'DISABLE_TRANSCODE_FOR_STRM'],
    keywords: ['Neo-Warp', '302', '反代', 'PlaybackInfo', 'basehtmlplayer', '外置播放器', 'IINA', 'Infuse'],
  },
  {
    id: 'neowarp-preheat',
    domain: 'neowarp',
    title: '极速起播与预热缓存',
    description: '直链缓存 TTL、UA/IP 分桶模式、详情页与片尾下一集预解析、MediaStreams 持久化补全',
    pinyin: 'jsqbyyrhc preheat mediainfo streams',
    envKeys: ['NEOWARP_IP_BUCKET_MODE', 'NEOWARP_PREHEAT_LEAD_SECONDS', 'MEDIAINFO_PERSIST_ENABLED'],
    keywords: ['预热', '直链缓存', 'server_egress', 'client_ip', 'MediaStreams', 'ffprobe', '秒开', 'T-180s'],
  },
  {
    id: 'neowarp-edge',
    domain: 'neowarp',
    title: '字幕、图片缓存与客户端管控',
    description: '海报/字幕热缓存 TTL、Emby SRT→ASS 自动样式增强护栏与客户端 UA 黑白名单',
    pinyin: 'zmtphcykhdgk subtitle image clientfilter',
    envKeys: ['NEOWARP_IMAGE_CACHE_TTL', 'NEOWARP_SUBTITLE_SRT_TO_ASS', 'NEOWARP_CLIENT_FILTER'],
    keywords: ['字幕', 'SRT', 'ASS', '图片缓存', 'UA', '黑名单', '白名单', 'ClientFilter'],
  },

  // 域 3：识别与刮削 (⑧-⑩)
  {
    id: 'neolex-words',
    domain: 'recognition',
    title: '内置词法识别与词表（NeoLex v2）',
    description: '四类 CustomIdentifiers、集格式规则、内容变体词、制作组、同步源与内置识别对比沙盒',
    pinyin: 'gocf neolex cb customidentifiers',
    envKeys: ['CUSTOM_IDENTIFIERS', 'CUSTOM_RELEASE_GROUPS', 'WORDS_SYNC_SOURCES'],
    keywords: ['NeoLex', '词法', '识别词', '屏蔽词', '集偏移', '制作组', '变体', '沙盒'],
  },
  {
    id: 'tslm-gateway',
    domain: 'recognition',
    title: '外置识别模型网关（TSLM）',
    description: 'extmodel Endpoint 与 Token、5 档协同模式、置信度阈值、熔断退回与一键连通探活',
    pinyin: 'wztslmmxwg extmodel tslm',
    envKeys: ['EXTMODEL_MODE', 'EXTMODEL_ENDPOINT', 'EXTMODEL_TOKEN', 'EXTMODEL_CONFIDENCE_THRESHOLD'],
    keywords: ['TSLM', 'extmodel', '模型', 'ingest_and_fallback', 'shadow_compare', '探活', 'model_hash'],
  },
  {
    id: 'metadata-category',
    domain: 'recognition',
    title: '元数据源与二级分类',
    description: 'TMDB / 豆瓣 / Bangumi / TVDB 优先级与缓存天数、可视化与 YAML 双模 category.yaml 编辑器',
    pinyin: 'ysjyyyjfl tmdb douban bangumi category yaml',
    envKeys: ['TMDB_API_KEY', 'TMDB_IMAGE_DOMAIN', 'META_CACHE_EXPIRE', 'CATEGORY_YAML'],
    keywords: ['TMDB', '豆瓣', 'Bangumi', 'TVDB', '刮削', '二级分类', 'category.yaml'],
  },

  // 域 4：整理与 STRM (⑪-⑬)
  {
    id: 'transfer-pipeline',
    domain: 'transfer',
    title: '目录整理与入库流水线',
    description: '源目录 → 目标存储（目标选 115 时就地联动 STRM 输出目录）与排除词',
    pinyin: 'mlzlyrklsx transfer directory strm',
    envKeys: ['TRANSFER_DIRECTORIES', 'TRANSFER_EXCLUDE_WORDS'],
    keywords: ['目录', '整理', '硬链', '115', 'STRM', '流水线', '排除词'],
  },
  {
    id: 'rename-templates',
    domain: 'transfer',
    title: '重命名模板与占位符',
    description: '电影/剧集 Jinja2 (pongo2) 模板、一键预设、自定义占位符与 208B 实时预览校验条',
    pinyin: 'cmmmb yzwf pongo2 rename',
    envKeys: ['MOVIE_RENAME_FORMAT', 'TV_RENAME_FORMAT', 'CUSTOMIZATION_PLACEHOLDER'],
    keywords: ['重命名', '模板', 'pongo2', 'Jinja2', '占位符', 'standard', 'library', 'collector'],
  },
  {
    id: 'strm-lifeevent',
    domain: 'transfer',
    title: '直链文件与云端变更同步（STRM / LifeEvent）',
    description: 'STRM URL 模板预设、伴生字幕跟随策略、115 生活事件游标轮询与 12 个媒体分区巡检（12 子库）',
    pinyin: 'strmcl y lifeevent tb',
    envKeys: ['STRM_URL_TEMPLATE', 'STRM_FOLLOW_SUBTITLES', 'U115_LIFEEVENT_INTERVAL_SEC'],
    keywords: ['STRM', 'LifeEvent', '生活事件', '伴生字幕', 'ass', 'srt', 'nfo', '12 子库'],
  },

  // 域 5：规则、通知与系统 (⑭-⑮)
  {
    id: 'filter-subscribe',
    domain: 'rules_system',
    title: '过滤洗版与订阅搜索策略',
    description: '三层过滤规则组管理（L1-L3 含同档分差与规则对比模拟器）、二级分类自动填充与早停策略',
    pinyin: 'glxbydysscl filter l1 l2 l3 subscribe',
    envKeys: ['STRUCTURED_FILTER_PROFILES', 'SUBSCRIBE_CATEGORY_RULES', 'SEARCH_EARLY_STOP'],
    keywords: ['过滤', '洗版', 'L1', 'L2', 'L3', '规则组', 'PK', '模拟器', '早停', 'DVP5', '分差'],
  },
  {
    id: 'notify-system',
    domain: 'rules_system',
    title: '通知、权限外观与系统维护',
    description: 'Telegram Rich HTML / WeCom / AppPush 渠道、暗亮主题与密度、内置定时任务与加密备份自检',
    pinyin: 'tzqxwgyxtwh telegram wecom apppush backup scheduler',
    envKeys: ['NOTIFICATION_CHANNELS', 'TELEGRAM_RICH_MESSAGE', 'BACKUP_SCHEDULE'],
    keywords: ['通知', 'Telegram', '企业微信', 'AppPush', 'Webhook', '定时任务', '备份', '密度', '主题', '自检'],
  },
]

export function searchSettingsModules(query: string): SettingsModuleMeta[] {
  const q = query.trim().toLowerCase()
  if (!q) return SETTINGS_MODULES
  return SETTINGS_MODULES.filter(mod => {
    const haystack = [mod.title, mod.description, mod.pinyin, ...mod.envKeys, ...mod.keywords].join(' ').toLowerCase()
    return haystack.includes(q)
  })
}

// ==================== 设置中心 7 分组导航与配置搜索跳板索引 ====================

export type SettingTabId =
  | 'system'
  | 'directory'
  | 'rule'
  | 'search'
  | 'subscribe'
  | 'notification'
  | 'service'

export type AdvancedSettingTabId = 'system' | 'media' | 'network' | 'data' | 'log' | 'lab'

export interface SettingTabMeta {
  id: SettingTabId
  label: string
  hint: string
}

export const SETTING_TABS: SettingTabMeta[] = [
  { id: 'system', label: '系统', hint: '基础服务、下载器、媒体服、模型与代理' },
  { id: 'directory', label: '存储 & 目录', hint: '存储实例、目录流水线与重命名模板' },
  { id: 'rule', label: '规则', hint: '三层过滤规则组（L1-L3）、规则 PK 模拟与识别沙盒' },
  { id: 'search', label: '搜索 & 下载', hint: '检索策略、默认站点与选种排序' },
  { id: 'subscribe', label: '订阅', hint: '追更洗版、RSS 站点与自动填充' },
  { id: 'notification', label: '通知', hint: '推送渠道、场景开关与消息模板' },
  { id: 'service', label: '服务 & 自检', hint: '定时作业调度与模块健康自检' },
]

export interface SettingJumpEntry {
  id: string
  tab: SettingTabId
  sectionId: string
  title: string
  subtitle: string
  envKeys: string[]
  keywords: string[]
  advancedTab?: AdvancedSettingTabId
  openModal?: 'category' | 'filterPk' | 'neolex'
  externalPath?: string
}

export const SETTING_JUMP_ENTRIES: SettingJumpEntry[] = [
  // 1. 系统
  {
    id: 'sec-system-basic',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '基础设置',
    subtitle: '站点域名、API Token、GitHub Token 与高级设置',
    envKeys: ['APP_DOMAIN', 'API_TOKEN', 'GITHUB_TOKEN'],
    keywords: ['基础', '域名', '令牌', 'token', 'github', '系统', 'jcsz'],
  },
  {
    id: 'sec-system-downloaders',
    tab: 'system',
    sectionId: 'sec-system-downloaders',
    title: '下载器实例',
    subtitle: 'qBittorrent / Transmission / rTorrent 与路径映射',
    envKeys: ['DOWNLOADER_CONF'],
    keywords: ['下载器', 'qbittorrent', 'transmission', 'rtorrent', 'qb', 'tr', '路径映射', 'xzq'],
  },
  {
    id: 'sec-system-mediaservers',
    tab: 'system',
    sectionId: 'sec-system-mediaservers',
    title: '媒体服务器实例',
    subtitle: 'Emby / Jellyfin / Plex、局部刷新与删片确认',
    envKeys: ['MEDIASERVER_CONF', 'EMBY_DELETE_CONFIRM_ENABLED', 'EMBY_REFRESH_DEBOUNCE_SEC'],
    keywords: ['媒体服务器', 'emby', 'jellyfin', 'plex', '局部刷新', '删片确认', 'mtfwq'],
  },
  {
    id: 'sec-system-tslm',
    tab: 'system',
    sectionId: 'sec-system-tslm',
    title: '外置识别模型（TSLM）',
    subtitle: '网关地址、协同模式、置信度阈值与探活',
    envKeys: ['EXTMODEL_MODE', 'EXTMODEL_ENDPOINT', 'EXTMODEL_TOKEN', 'EXTMODEL_CONFIDENCE_THRESHOLD'],
    keywords: ['ai', 'tslm', 'extmodel', '模型', '网关', '探活', '识别模型', 'wzmx'],
  },
  {
    id: 'sec-system-auth-network',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '站点认证与 CookieCloud（站点配置）',
    subtitle: '前往站点管理 → 站点配置',
    envKeys: ['USER_SITE_AUTH_PARAMS', 'COOKIECLOUD_HOST', 'COOKIECLOUD_KEY'],
    keywords: ['站点认证', 'cookiecloud', '熔断', '宽限', 'zdrz'],
    externalPath: '/sites?tab=setting',
  },
  // 高级设置 6 子面板直达
  {
    id: 'adv-system',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '高级设置 · 系统与性能',
    subtitle: '图片缓存、大内存模式与自动更新',
    envKeys: ['GLOBAL_IMAGE_CACHE', 'BIG_MEMORY_MODE', 'DB_WAL_ENABLE', 'ADVANCED_MODE'],
    keywords: ['高级设置', '缓存', '大内存', 'wal', '自动更新', 'gjsz'],
    advancedTab: 'system',
  },
  {
    id: 'adv-media',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '高级设置 · 媒体与刮削策略',
    subtitle: 'TMDB 域名/密钥、主识别源与三态刮削策略',
    envKeys: ['TMDB_API_KEY', 'TMDB_IMAGE_DOMAIN', 'TMDB_API_DOMAIN', 'RECOGNIZE_SOURCE', 'META_CACHE_EXPIRE'],
    keywords: ['tmdb', '刮削', 'nfo', 'poster', 'fanart', '元数据', 'mt'],
    advancedTab: 'media',
  },
  {
    id: 'adv-network',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '高级设置 · 网络代理与 DoH',
    subtitle: '全局网络代理、GitHub 加速、DoH 与图片域名',
    envKeys: ['PROXY_HOST', 'GITHUB_PROXY', 'DOH_ENABLE', 'DOH_RESOLVERS', 'SECURITY_IMAGE_DOMAINS'],
    keywords: ['网络', '代理', 'proxy', 'github', 'doh', 'dns', '安全图片', 'wl'],
    advancedTab: 'network',
  },
  {
    id: 'adv-data',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '高级设置 · 数据清理保留期',
    subtitle: '消息、下载与整理历史保留天数',
    envKeys: ['DATA_CLEANUP_ENABLE', 'DATA_CLEANUP_TRANSFER_HISTORY_DAYS'],
    keywords: ['数据清理', '历史保留', '数据库', 'sjql'],
    advancedTab: 'data',
  },
  {
    id: 'adv-log',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '高级设置 · 日志与调试',
    subtitle: '全局日志级别与滚动配额',
    envKeys: ['LOG_LEVEL', 'DEBUG', 'LOG_MAX_FILE_SIZE'],
    keywords: ['日志', 'debug', 'log', '级别', 'rz'],
    advancedTab: 'log',
  },
  {
    id: 'adv-lab',
    tab: 'system',
    sectionId: 'sec-system-basic',
    title: '高级设置 · 实验室',
    subtitle: '信息密度、并发整理协程与插件热重载',
    envKeys: ['TRANSFER_THREADS', 'PLUGIN_AUTO_RELOAD'],
    keywords: ['实验室', '密度', '线程', '热重载', 'sys'],
    advancedTab: 'lab',
  },

  // 2. 存储 & 目录
  {
    id: 'sec-dir-storage',
    tab: 'directory',
    sectionId: 'sec-dir-storage',
    title: '存储实例',
    subtitle: '本地 / 115 / 阿里云盘 / OpenList / Rclone / SMB 存储与容量监控',
    envKeys: ['STORAGE_CONF'],
    keywords: ['存储', '本地', '115', '阿里云盘', 'openlist', 'alist', 'rclone', 'smb', '容量', 'cc'],
  },
  {
    id: 'sec-dir-list',
    tab: 'directory',
    sectionId: 'sec-dir-list',
    title: '目录整理流水线',
    subtitle: '折叠展开式目录映射卡片：源目录 → 目标媒体库、监控与 STRM 联动',
    envKeys: ['TRANSFER_DIRECTORIES', 'TRANSFER_EXCLUDE_WORDS'],
    keywords: ['目录', '下载目录', '媒体库', '整理', '硬链接', '排除词', 'ml'],
  },
  {
    id: 'sec-dir-organize',
    tab: 'directory',
    sectionId: 'sec-dir-organize',
    title: '刮削与重命名模板',
    subtitle: '刮削源、电影/剧集 Jinja2 (pongo2) 重命名模板、3 档预设与实时预览',
    envKeys: ['SCRAP_SOURCE', 'MOVIE_RENAME_FORMAT', 'TV_RENAME_FORMAT', 'CUSTOMIZATION_PLACEHOLDER'],
    keywords: ['重命名', '模板', 'jinja', 'pongo2', '占位符', '刮削', 'cmm'],
  },
  {
    id: 'sec-dir-category',
    tab: 'directory',
    sectionId: 'sec-dir-list',
    title: '二级分类策略 (category.yaml)',
    subtitle: '可视化与 YAML 双模二级分类规则编辑器',
    envKeys: ['CATEGORY_YAML'],
    keywords: ['二级分类', 'category.yaml', 'yaml', '自动分类', 'ejfl'],
    openModal: 'category',
  },

  // 3. 规则
  {
    id: 'sec-rule-groups',
    tab: 'rule',
    sectionId: 'sec-rule-groups',
    title: '过滤规则组',
    subtitle: '硬门槛（含正则/体积/做种）、品质分档与特征/制作组加权',
    envKeys: ['STRUCTURED_FILTER_PROFILES', 'CustomFilterRules'],
    keywords: ['规则组', '过滤', '洗版', '自定义规则', '正则', '体积', '做种', 'l1', 'l2', 'l3', 'dvp5', '分档', '优先级', 'gzz'],
  },
  {
    id: 'sec-rule-identifiers',
    tab: 'rule',
    sectionId: 'sec-rule-identifiers',
    title: '自定义识别词（NeoLex v2）',
    subtitle: '按行纠正片名替换、定位偏移或组合规则，内置语法速查',
    envKeys: ['CUSTOM_IDENTIFIERS'],
    keywords: ['识别词', '替换', '偏移', 'NeoLex', '词表', 'sbm'],
  },
  {
    id: 'sec-rule-pk',
    tab: 'rule',
    sectionId: 'sec-rule-groups',
    title: '规则对比模拟器（Filter PK）',
    subtitle: '两枚候选种子实时跑三层过滤规则组（L1-L3）并裁决洗版分差',
    envKeys: ['STRUCTURED_FILTER_PROFILES'],
    keywords: ['pk', '模拟', '对比', '测试规则', 'filter'],
    openModal: 'filterPk',
  },
  {
    id: 'sec-rule-neolex',
    tab: 'rule',
    sectionId: 'sec-rule-groups',
    title: '词法识别对比沙盒（NeoLex v2）',
    subtitle: '输入种子标题与副标题实时检验词法解析、变体与置信度',
    envKeys: ['CUSTOM_IDENTIFIERS'],
    keywords: ['沙盒', 'neolex', '识别测试', 'sandbox'],
    openModal: 'neolex',
  },

  // 4. 搜索 & 下载
  {
    id: 'sec-search-basic',
    tab: 'search',
    sectionId: 'sec-search-basic',
    title: '搜索基础策略与下载优先规则',
    subtitle: '搜索数据源、多站早停策略、排除标签与种子排序优先级',
    envKeys: ['SEARCH_SOURCE', 'SEARCH_EARLY_STOP', 'TorrentsPriority', 'TRANSFER_EXCLUDE_TAGS'],
    keywords: ['搜索', '早停', '下载优先', '排序', '排除标签', 'ss'],
  },
  {
    id: 'sec-search-sites',
    tab: 'search',
    sectionId: 'sec-search-sites',
    title: '默认搜索站点',
    subtitle: '一键勾选参与全局检索的站点磁贴网格',
    envKeys: ['IndexerSites'],
    keywords: ['搜索站点', '站点', '索引', 'sszd'],
  },

  // 5. 订阅
  {
    id: 'sec-subscribe-basic',
    tab: 'subscribe',
    sectionId: 'sec-subscribe-basic',
    title: '订阅基础与洗版策略',
    subtitle: '订阅模式、RSS 刷新周期、默认订阅/洗版规则组与压制组回填',
    envKeys: ['SUBSCRIBE_MODE', 'SUBSCRIBE_RSS_INTERVAL', 'SubscribeFilterRuleGroup', 'BestVersionFilterRuleGroup'],
    keywords: ['订阅', '洗版', 'rss', '回填', '补搜', '本地库检查', 'dy'],
  },
  {
    id: 'sec-subscribe-sites',
    tab: 'subscribe',
    sectionId: 'sec-subscribe-sites',
    title: 'RSS 订阅站点',
    subtitle: '勾选参与自动订阅与 RSS 追踪的站点磁贴网格',
    envKeys: ['RssSites'],
    keywords: ['rss站点', '订阅站点', 'dyzd'],
  },
  {
    id: 'sec-subscribe-autofill',
    tab: 'subscribe',
    sectionId: 'sec-subscribe-autofill',
    title: '分类自动填充与回填策略',
    subtitle: '按媒体类型与二级分类自动应用规则组、保存路径与下载后回填字段',
    envKeys: ['SUBSCRIBE_CATEGORY_RULES'],
    keywords: ['自动填充', '分类填充', '回填', 'zdtc'],
  },

  // 6. 通知
  {
    id: 'sec-notif-channels',
    tab: 'notification',
    sectionId: 'sec-notif-channels',
    title: '通知渠道实例',
    subtitle: 'Telegram / 企业微信 / Webhook / App 推送卡片与一键测试发送',
    envKeys: ['NOTIFICATION_CHANNELS', 'TELEGRAM_RICH_MESSAGE'],
    keywords: ['通知', '渠道', 'telegram', '微信', 'webhook', 'apppush', '测试通知', 'tz'],
  },
  {
    id: 'sec-notif-matrix',
    tab: 'notification',
    sectionId: 'sec-notif-matrix',
    title: '场景通知开关矩阵',
    subtitle: '按下载、整理、订阅、站点、115 风控、媒体服等场景独立控制推送范围',
    envKeys: ['NotificationSwitchs'],
    keywords: ['通知开关', '场景通知', '推送范围', 'tzkg'],
  },
  {
    id: 'sec-notif-schedule',
    tab: 'notification',
    sectionId: 'sec-notif-schedule',
    title: '通知发送时段',
    subtitle: '限定消息推送的免打扰允许时间窗口',
    envKeys: ['MESSAGER_TIME_RANGE'],
    keywords: ['免打扰', '发送时段', '时间段', 'mdr'],
  },

  // 7. STRM / 115 / Neo-Warp 快捷跳板（统一收口在 /cloud「STRM」页面）
  {
    id: 'sec-cloud-u115',
    tab: 'directory',
    sectionId: 'sec-cloud-u115',
    title: '115 速率与防风控',
    subtitle: '前往「STRM → 设置」管理授权通道、QPS 与 429 冷却',
    envKeys: ['U115_AUTH_MODE', 'U115_QPS_LIMIT', 'U115_DOWNURL_QPS'],
    keywords: ['115', 'cloudguard', 'pkce', 'cookie', '扫码', 'qps', '限流', '429', '风控'],
    externalPath: '/cloud?tab=settings',
  },
  {
    id: 'sec-cloud-upload-policy',
    tab: 'directory',
    sectionId: 'sec-cloud-upload-policy',
    title: '115 秒传与上传策略',
    subtitle: '前往「STRM → 设置」管理秒传未命中方案与并发控制',
    envKeys: [],
    keywords: ['115', '秒传', '上传', '延迟上传', '仅秒传', '小文件', '本地strm', '并发', '重试', 'rapid', 'muvyo'],
    externalPath: '/cloud?tab=settings',
  },
  {
    id: 'sec-cloud-neowarp',
    tab: 'directory',
    sectionId: 'sec-cloud-neowarp',
    title: 'Neo-Warp 302 反代与起播预热',
    subtitle: '前往「STRM → 302 反代」管理端口、直连预热与 UA 管控',
    envKeys: [
      'NEOWARP_ENABLED',
      'NEOWARP_PORT',
      'DISABLE_TRANSCODE_FOR_STRM',
      'NEOWARP_IP_BUCKET_MODE',
      'NEOWARP_PREHEAT_LEAD_SECONDS',
      'NEOWARP_SUBTITLE_SRT_TO_ASS',
      'NEOWARP_CLIENT_FILTER',
    ],
    keywords: ['neowarp', '302', '反代', 'playbackinfo', '预热', 'server_egress', 'client_ip', '字幕', 'srt', 'ass', 'ua', 'iina', 'infuse', 'fd', 'yr'],
    externalPath: '/cloud?tab=neowarp',
  },
  {
    id: 'sec-cloud-strm',
    tab: 'directory',
    sectionId: 'sec-cloud-strm',
    title: '直链与云端变更同步（STRM / LifeEvent）',
    subtitle: '前往「STRM → 设置」管理 STRM 目录、URL 模板、伴生字幕与生活事件',
    envKeys: ['STRM_URL_TEMPLATE', 'STRM_FOLLOW_SUBTITLES', 'U115_LIFEEVENT_INTERVAL_SEC'],
    keywords: ['strm', 'lifeevent', '生活事件', '伴生字幕', '巡检', '增量同步'],
    externalPath: '/cloud?tab=settings',
  },

  // 8. 服务 & 自检
  {
    id: 'sec-system-scheduler',
    tab: 'service',
    sectionId: 'sec-system-scheduler',
    title: '定时服务',
    subtitle: '查看全部后台定时作业与立即触发运行',
    envKeys: ['BACKUP_SCHEDULE'],
    keywords: ['定时任务', '定时服务', '调度', '计划任务', 'scheduler', 'dsrw'],
  },
  {
    id: 'sec-service-health',
    tab: 'service',
    sectionId: 'sec-service-health',
    title: '系统自检',
    subtitle: '核心模块连通探活与延迟诊断',
    envKeys: [],
    keywords: ['自检', '系统自检', '健康检查', '探活', '模块测试', 'ping', 'zj'],
  },
]

/** 将历史 ?module=<15模块id> 映射到当前 7 分组 Tab 或外部路由 */
export const LEGACY_MODULE_TO_SECTION: Record<
  string,
  { tab: SettingTabId; sectionId: string; externalPath?: string }
> = {
  'u115-storage': { tab: 'directory', sectionId: 'sec-cloud-u115', externalPath: '/cloud?tab=settings' },
  downloaders: { tab: 'system', sectionId: 'sec-system-downloaders' },
  mediaservers: { tab: 'system', sectionId: 'sec-system-mediaservers' },
  'site-auth': { tab: 'system', sectionId: 'sec-system-auth-network' },
  'neowarp-core': { tab: 'directory', sectionId: 'sec-cloud-neowarp', externalPath: '/cloud?tab=neowarp' },
  'neowarp-preheat': { tab: 'directory', sectionId: 'sec-cloud-neowarp', externalPath: '/cloud?tab=neowarp' },
  'neowarp-edge': { tab: 'directory', sectionId: 'sec-cloud-neowarp', externalPath: '/cloud?tab=neowarp' },
  'neolex-words': { tab: 'rule', sectionId: 'sec-rule-custom' },
  'tslm-gateway': { tab: 'system', sectionId: 'sec-system-tslm' },
  'metadata-category': { tab: 'directory', sectionId: 'sec-dir-organize' },
  'transfer-pipeline': { tab: 'directory', sectionId: 'sec-dir-list' },
  'rename-templates': { tab: 'directory', sectionId: 'sec-dir-organize' },
  'strm-lifeevent': { tab: 'directory', sectionId: 'sec-cloud-strm', externalPath: '/cloud?tab=settings' },
  'filter-subscribe': { tab: 'rule', sectionId: 'sec-rule-groups' },
  'notify-system': { tab: 'notification', sectionId: 'sec-notif-channels' },
}

export function searchSettingJumpEntries(query: string): SettingJumpEntry[] {
  const q = query.trim().toLowerCase()
  if (!q) return []
  return SETTING_JUMP_ENTRIES.filter(entry => {
    const haystack = [entry.title, entry.subtitle, ...entry.envKeys, ...entry.keywords].join(' ').toLowerCase()
    return haystack.includes(q)
  })
}
