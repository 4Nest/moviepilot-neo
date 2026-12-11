export type NotificationTemplateKey = 'downloadAdded' | 'organizeSuccess' | 'subscribeAdded' | 'subscribeComplete'

// 各通知场景常用 Jinja2 变量速查（供编辑器「插入变量」菜单与语法说明展示）
export const NOTIFICATION_TEMPLATE_VARIABLES: Record<NotificationTemplateKey, string[]> = {
  downloadAdded: [
    'title_year',
    'season_fmt',
    'season_episode',
    'download_episodes',
    'variant',
    'site_name',
    'resource_term',
    'size',
    'torrent_title',
    'page_url',
    'description',
    'seeders',
    'volume_factor',
    'hit_and_run',
    'labels',
    'pubdate',
    'freedate',
  ],
  organizeSuccess: [
    'title_year',
    'season_episode',
    'variant',
    'vote_average',
    'type',
    'category',
    'resource_term',
    'file_count',
    'total_size',
    'err_msg',
  ],
  subscribeAdded: ['title_year', 'season_fmt', 'type', 'category', 'vote_average', 'username', 'actors', 'overview'],
  subscribeComplete: ['title_year', 'season_fmt', 'msgstr', 'vote_average', 'username', 'actors', 'overview'],
}

// 普通模板（Python 字典 + Jinja2）支持的字段与常用语法速查
export const PLAIN_TEMPLATE_SYNTAX_ITEMS = [
  "'title': ''",
  "'text': ''",
  "'image': ''",
  "'link': ''",
  '{% if 变量 %}...{% endif %}',
  '\\n',
]

// Telegram Bot API 10.1+ Rich HTML 常用标签速查
export const TELEGRAM_RICH_HTML_TAGS = [
  '<b>粗体</b>',
  '<i>斜体</i>',
  '<code>可点击复制</code>',
  '<a href="">链接</a>',
  '<p>段落</p>',
  '<br>',
  '<hr/>',
  '<table bordered striped compact>',
  '<td colspan="3">',
  '<details><summary>标题</summary>内容</details>',
  '<footer>页脚</footer>',
]

// 常用变量中文释义映射（用于「插入变量」下拉菜单）
export const NOTIFICATION_TEMPLATE_VARIABLE_LABELS: Record<string, string> = {
  title_year: '片名与年份',
  season_fmt: '季号',
  season_episode: '季集编号',
  download_episodes: '下载集数',
  variant: '内容变体',
  site_name: '站点名称',
  resource_term: '质量规格',
  size: '资源大小',
  torrent_title: '种子名称',
  page_url: '种子链接',
  description: '种子描述',
  seeders: '做种数',
  volume_factor: '促销类型',
  hit_and_run: 'Hit & Run',
  labels: '标签',
  pubdate: '发布时间',
  freedate: '免费截止',
  vote_average: '评分',
  type: '媒体类型',
  category: '二级分类',
  file_count: '文件数量',
  total_size: '总体积',
  err_msg: '失败原因',
  username: '触发用户',
  actors: '主要演员',
  overview: '剧情简介',
  msgstr: '完成动作',
}

export function getNotificationTemplateVariableLabel(variable: string): string {
  return NOTIFICATION_TEMPLATE_VARIABLE_LABELS[variable] ?? variable
}

export function isNotificationTemplateKey(value: string): value is NotificationTemplateKey {
  return value in NOTIFICATION_TEMPLATE_VARIABLES
}

export function getNotificationTemplateVariables(templateType: string): string[] {
  if (!isNotificationTemplateKey(templateType)) return []
  return NOTIFICATION_TEMPLATE_VARIABLES[templateType]
}
