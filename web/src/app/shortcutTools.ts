import type React from 'react'
import { Activity, BookText, Clock, Cloud, Database, FlaskConical, ScanText, Wifi } from 'lucide-react'
import type { ActiveShortcutModal } from './ShortcutModals'

/**
 * 顶栏「工具」下拉、⌘K 搜索与移动端「更多」抽屉共用的快捷工具清单。
 * 实时日志在顶栏有独立直达按钮，因此不在这里重复出现。
 */
export type ShortcutToolAction =
  | { kind: 'modal'; modal: Exclude<ActiveShortcutModal, null> }
  | { kind: 'route'; to: string }

export interface ShortcutTool {
  id: string
  label: string
  desc: string
  icon: React.ComponentType<{ className?: string }>
  keywords: string[]
  action: ShortcutToolAction
}

export const SHORTCUT_TOOLS: ShortcutTool[] = [
  {
    id: 'recognize',
    label: '名称识别',
    desc: '粘贴文件名，查看识别结果与重命名预览',
    icon: ScanText,
    keywords: ['识别', '名称识别', '文件名', '重命名', 'neolex', 'recognize'],
    action: { kind: 'modal', modal: 'recognize' },
  },
  {
    id: 'words',
    label: '自定义词表',
    desc: '管理识别词、制作组与整理屏蔽词',
    icon: BookText,
    keywords: ['词表', '识别词', '制作组', '屏蔽词', '占位符', 'words'],
    action: { kind: 'modal', modal: 'words' },
  },
  {
    id: 'ruletest',
    label: '规则测试',
    desc: '用资源标题试跑过滤规则，看保留还是淘汰',
    icon: FlaskConical,
    keywords: ['规则', '过滤', '规则测试', '优先级', 'filter', 'rule'],
    action: { kind: 'modal', modal: 'ruletest' },
  },
  {
    id: 'nettest',
    label: '网络测试',
    desc: '检测站点与外部服务能否连通及延迟',
    icon: Wifi,
    keywords: ['网络', '连通', '延迟', '代理', 'network', 'ping'],
    action: { kind: 'modal', modal: 'nettest' },
  },
  {
    id: 'cache',
    label: '缓存管理',
    desc: '查看命中率，按分区清理缓存',
    icon: Database,
    keywords: ['缓存', '清理缓存', 'cache'],
    action: { kind: 'modal', modal: 'cache' },
  },
  {
    id: 'scheduler',
    label: '定时服务',
    desc: '查看后台定时任务，可立即运行',
    icon: Clock,
    keywords: ['定时', '定时服务', '计划任务', '后台任务', 'scheduler', 'cron'],
    action: { kind: 'modal', modal: 'scheduler' },
  },
  {
    id: 'health',
    label: '系统健康',
    desc: '运行状态、风控与模块自检',
    icon: Activity,
    keywords: ['健康', '系统健康', '自检', '风控', '模块', 'health'],
    action: { kind: 'modal', modal: 'health' },
  },
  {
    id: 'cloud',
    label: '云盘 STRM',
    desc: '115 网盘 STRM 生成与 302 播放',
    icon: Cloud,
    keywords: ['云盘', '115', 'strm', '302', '网盘'],
    action: { kind: 'route', to: '/cloud' },
  },
]

export function matchShortcutTools(query: string, limit = 6): ShortcutTool[] {
  const lower = query.trim().toLowerCase()
  if (!lower) return []
  return SHORTCUT_TOOLS.filter(
    tool =>
      tool.label.toLowerCase().includes(lower) ||
      tool.keywords.some(k => k.toLowerCase().includes(lower) || lower.includes(k.toLowerCase())),
  ).slice(0, limit)
}
