import {
  NOTIFICATION_TEMPLATE_VARIABLES,
  getNotificationTemplateVariableLabel,
  type NotificationTemplateKey,
} from './notificationTemplatePresets'

export type { NotificationTemplateKey }

export interface NotificationTemplateEntry {
  title_template: string
  text_template: string
}

export type NotificationTemplatesMap = Record<NotificationTemplateKey, NotificationTemplateEntry>

export interface NotificationTemplateMeta {
  key: NotificationTemplateKey
  label: string
  desc: string
  defaultTitle: string
  defaultText: string
  variables: Array<{ key: string; label: string }>
}

function buildMetaVariables(key: NotificationTemplateKey): Array<{ key: string; label: string }> {
  return NOTIFICATION_TEMPLATE_VARIABLES[key].map(varKey => ({
    key: varKey,
    label: getNotificationTemplateVariableLabel(varKey),
  }))
}

export const NOTIFICATION_TEMPLATE_METAS: NotificationTemplateMeta[] = [
  {
    key: 'organizeSuccess',
    label: '整理成功',
    desc: '媒体文件整理入库与刮削完成后发送',
    defaultTitle: '{{ title_year }}{% if season_episode %} {{ season_episode }}{% endif %} 已入库',
    defaultText:
      '类型：{{ type }}\n分类：{{ category }}\n评分：{{ vote_average }}\n质量：{{ resource_term }}\n文件数：{{ file_count }}（{{ total_size }}）',
    variables: buildMetaVariables('organizeSuccess'),
  },
  {
    key: 'downloadAdded',
    label: '添加下载',
    desc: '命中种子推送至下载器或 115 离线时发送',
    defaultTitle: '{{ title_year }}{% if season_episode %} {{ season_episode }}{% endif %} 开始下载',
    defaultText:
      '站点：{{ site_name }}\n质量：{{ resource_term }}\n大小：{{ size }}\n做种：{{ seeders }}\n种子：{{ torrent_title }}',
    variables: buildMetaVariables('downloadAdded'),
  },
  {
    key: 'subscribeAdded',
    label: '添加订阅',
    desc: '创建新的影视追更订阅时发送',
    defaultTitle: '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅',
    defaultText:
      '类型：{{ type }}\n分类：{{ category }}\n评分：{{ vote_average }}\n来自用户：{{ username }}\n简介：{{ overview }}',
    variables: buildMetaVariables('subscribeAdded'),
  },
  {
    key: 'subscribeComplete',
    label: '订阅完成',
    desc: '订阅全部目标集数下载并入库完成后发送',
    defaultTitle: '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 订阅已完成',
    defaultText:
      '评分：{{ vote_average }}\n完成动作：{{ msgstr }}\n来自用户：{{ username }}\n简介：{{ overview }}',
    variables: buildMetaVariables('subscribeComplete'),
  },
]

export function getDefaultNotificationTemplates(): NotificationTemplatesMap {
  const out = {} as NotificationTemplatesMap
  for (const meta of NOTIFICATION_TEMPLATE_METAS) {
    out[meta.key] = {
      title_template: meta.defaultTitle,
      text_template: meta.defaultText,
    }
  }
  return out
}

function extractPythonDictField(raw: string, field: 'title' | 'text'): string | null {
  const re = new RegExp(`['"]${field}['"]\\s*:\\s*(['"])((?:\\\\.|(?!\\1)[\\s\\S])*)\\1`)
  const m = raw.match(re)
  if (!m) return null
  return m[2].replace(/\\n/g, '\n').replace(/\\'/g, "'").replace(/\\"/g, '"')
}

/** 兼容解析后端 NotificationTemplates（支持结构化对象、Python/JSON 字符串或缺失键回退默认）。 */
export function normalizeNotificationTemplates(raw: unknown): NotificationTemplatesMap {
  const defaults = getDefaultNotificationTemplates()
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return defaults
  const src = raw as Record<string, any>
  const out: NotificationTemplatesMap = { ...defaults }

  for (const meta of NOTIFICATION_TEMPLATE_METAS) {
    const val = src[meta.key]
    if (!val) continue
    if (typeof val === 'object' && !Array.isArray(val)) {
      out[meta.key] = {
        title_template:
          typeof val.title_template === 'string'
            ? val.title_template
            : typeof val.title === 'string'
              ? val.title
              : defaults[meta.key].title_template,
        text_template:
          typeof val.text_template === 'string'
            ? val.text_template
            : typeof val.text === 'string'
              ? val.text
              : defaults[meta.key].text_template,
      }
    } else if (typeof val === 'string' && val.trim()) {
      try {
        const parsed = JSON.parse(val)
        if (parsed && typeof parsed === 'object') {
          out[meta.key] = {
            title_template: String(parsed.title_template ?? parsed.title ?? defaults[meta.key].title_template),
            text_template: String(parsed.text_template ?? parsed.text ?? defaults[meta.key].text_template),
          }
          continue
        }
      } catch {
        const pyTitle = extractPythonDictField(val, 'title')
        const pyText = extractPythonDictField(val, 'text')
        if (pyTitle !== null || pyText !== null) {
          out[meta.key] = {
            title_template: pyTitle ?? defaults[meta.key].title_template,
            text_template: pyText ?? defaults[meta.key].text_template,
          }
          continue
        }
      }
      out[meta.key] = {
        title_template: defaults[meta.key].title_template,
        text_template: val,
      }
    }
  }
  return out
}
