/**
 * 全站集中式领域枚举中文展示字典，彻底杜绝后端内部英文 key、状态码与 `[object Object]` 泄漏到界面。
 */

export function formatMediaTypeLabel(raw?: string | null): string {
  const s = (raw || '').trim().toLowerCase()
  if (!s) return '未知'
  if (s === '电影' || s === 'movie' || s === 'movies' || s === 'film') return '电影'
  if (s === '电视剧' || s === '剧集' || s === 'tv' || s === 'series' || s === 'tvshows') return '电视剧'
  if (s === '动漫' || s === '动画' || s === 'anime') return '动漫'
  if (s === '系列' || s === '合集' || s === 'collection') return '合集'
  return raw!.trim()
}

export function formatGenreName(raw: unknown): string {
  if (!raw) return ''
  if (typeof raw === 'string') return raw.trim()
  if (typeof raw === 'object' && 'name' in raw) {
    const n = (raw as { name?: unknown }).name
    return typeof n === 'string' ? n.trim() : ''
  }
  return ''
}

const DEPARTMENT_LABELS: Record<string, string> = {
  acting: '演员',
  directing: '导演',
  writing: '编剧',
  production: '制片',
  sound: '音效',
  camera: '摄影',
  editing: '剪辑',
  art: '美术',
  'visual effects': '视效',
  'costume & make-up': '服化道',
  lighting: '灯光',
  crew: '剧组',
  creator: '主创',
}

export function formatDepartmentLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return ''
  return DEPARTMENT_LABELS[s.toLowerCase()] || s
}

const COUNTRY_LABELS: Record<string, string> = {
  CN: '中国大陆',
  HK: '中国香港',
  TW: '中国台湾',
  MO: '中国澳门',
  US: '美国',
  GB: '英国',
  UK: '英国',
  JP: '日本',
  KR: '韩国',
  FR: '法国',
  DE: '德国',
  IT: '意大利',
  ES: '西班牙',
  CA: '加拿大',
  AU: '澳大利亚',
  NZ: '新西兰',
  IN: '印度',
  TH: '泰国',
  RU: '俄罗斯',
  SE: '瑞典',
  NO: '挪威',
  DK: '丹麦',
  FI: '芬兰',
  NL: '荷兰',
  BE: '比利时',
  CH: '瑞士',
  AT: '奥地利',
  IE: '爱尔兰',
  PL: '波兰',
  CZ: '捷克',
  RO: '罗马尼亚',
  MX: '墨西哥',
  BR: '巴西',
  AR: '阿根廷',
  SG: '新加坡',
  MY: '马来西亚',
  VN: '越南',
  ID: '印度尼西亚',
  PH: '菲律宾',
  TR: '土耳其',
  IL: '以色列',
  IR: '伊朗',
  ZA: '南非',
}

export function formatCountryLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return ''
  return COUNTRY_LABELS[s.toUpperCase()] || s
}

const STORAGE_LABELS: Record<string, string> = {
  local: '本地存储',
  u115: '115 网盘',
  '115': '115 网盘',
  alipan: '阿里云盘',
  aliyun: '阿里云盘',
  rclone: 'Rclone',
  smb: 'SMB 共享',
  alist: 'AList',
  openlist: 'OpenList',
}

export function formatStorageLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return '本地存储'
  return STORAGE_LABELS[s.toLowerCase()] || s
}

const MEDIA_SERVER_LABELS: Record<string, string> = {
  emby: 'Emby',
  jellyfin: 'Jellyfin',
  plex: 'Plex',
}

export function formatMediaServerTypeLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return ''
  return MEDIA_SERVER_LABELS[s.toLowerCase()] || s
}

const TRANSFER_STATE_LABELS: Record<string, string> = {
  pending: '等待中',
  queued: '排队中',
  running: '进行中',
  downloading: '下载中',
  transferring: '整理中',
  transferred: '已整理',
  completed: '已完成',
  done: '已完成',
  success: '成功',
  failed: '失败',
  error: '异常',
  skipped: '已跳过',
  cancelled: '已取消',
  canceled: '已取消',
  paused: '已暂停',
  seeding: '做种中',
}

export function formatTransferStateLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return '未知'
  return TRANSFER_STATE_LABELS[s.toLowerCase()] || s
}

const STRM_SOURCE_LABELS: Record<string, string> = {
  local: '本地整理',
  organize: '自动整理',
  transfer: '媒体整理',
  share_mount: '分享秒传挂载',
  offline: '离线下载入库',
  cloud_scan: '云盘全量扫描',
  full_scan: '云盘全量扫描',
  cloud_sync: '云盘增量同步',
  life_event: 'LifeEvent 增量',
  manual: '手动创建',
  u115: '115 网盘',
}

export function formatStrmSourceLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return '未知来源'
  return STRM_SOURCE_LABELS[s.toLowerCase()] || s
}

const WORKFLOW_SCENARIO_LABELS: Record<string, string> = {
  live_dry_run: '实时沙盒演练',
  normal: '常规执行',
  empty: '空输入边界',
  error: '异常容错演练',
  timeout: '超时演练',
}

export function formatWorkflowScenarioLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return '常规演练'
  return WORKFLOW_SCENARIO_LABELS[s.toLowerCase()] || s
}

const CLOUD_CHANNEL_LABELS: Record<string, string> = {
  hybrid: '双通道混合',
  cookie: 'Cookie 主通道',
  openapi: 'OpenAPI 通道',
  oauth: 'OpenAPI 通道',
  web: 'Web 通道',
}

export function formatCloudChannelLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return '双通道混合'
  return CLOUD_CHANNEL_LABELS[s.toLowerCase()] || s
}

const PLUGIN_RENDER_MODE_LABELS: Record<string, string> = {
  esm: '扩展面板',
  declarative: '表单面板',
  iframe: '内嵌页面',
}

export function formatPluginRenderModeLabel(raw?: string | null): string {
  const s = (raw || '').trim()
  if (!s) return ''
  return PLUGIN_RENDER_MODE_LABELS[s.toLowerCase()] || s
}
