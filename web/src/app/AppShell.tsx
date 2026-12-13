import React, { Suspense, lazy, useEffect, useMemo, useRef, useState } from 'react'
import { Link, NavLink, Navigate, Outlet, useLocation, useNavigate } from 'react-router-dom'
import { AppErrorBoundary } from './RouteErrorBoundary'
import { TransferQueueNavbarIndicator } from '@/features/history/TransferQueuePanel'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Bell,
  CalendarDays,
  CheckCheck,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Clock,
  Cloud,
  Code2,
  Compass,
  CornerDownLeft,
  Download,
  Eye,
  EyeOff,
  ExternalLink,
  Film,
  FolderOpen,
  Clapperboard,
  Globe,
  History,
  Home,
  Info,
  KeyRound,
  Layers,
  Loader2,
  LogOut,
  Menu,
  Monitor,
  Palette,
  Power,
  Puzzle,
  RefreshCw,
  ScrollText,
  Search,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  Smartphone,
  Sparkles,
  Star,
  Trash2,
  Tv,
  User,
  Users,
  Wand2,
  Workflow,
  X,
} from 'lucide-react'
import {
  Badge,
  Button,
  DangerConfirmDialog,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Drawer,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  HEADER_TAB_SLOT_ID,
  NeoLogoMark,
  Popover,
  PopoverContent,
  PopoverTrigger,
  SegmentedControl,
  Skeleton,
  StatusDot,
  Textarea,
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
  Well,
  cn,
  formatDuration,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess, getApiFailureReason } from '@/lib/api/assertSuccess'
import type { SubscribeItem } from '@/lib/api/types'
import { useAuthStore } from '@/stores/authStore'
import { type ContentWidthMode, useUIStore } from '@/stores/uiStore'
import { normalizeLogScopesResponse, type RawLogScopesPayload } from '@/features/logs/logScopes'
import { loadStoredSearchSelection } from '@/features/search/searchSelection'
import { ShortcutToolsMenu } from './ShortcutToolsMenu'
import type { ActiveShortcutModal } from './ShortcutModals'
import { SHORTCUT_TOOLS, type ShortcutTool, matchShortcutTools } from './shortcutTools'

const LazyLogModal = lazy(() =>
  import('@/features/logs/LogModal').then(m => ({ default: m.LogModal })),
)
const LazySearchSiteDialog = lazy(() =>
  import('@/features/search/SearchSiteDialog').then(m => ({ default: m.SearchSiteDialog })),
)
const LazyThemeCustomizer = lazy(() =>
  import('./ThemeCustomizer').then(m => ({ default: m.ThemeCustomizer })),
)
const LazyShortcutModalsHost = lazy(() =>
  import('./ShortcutModals').then(m => ({ default: m.ShortcutModalsHost })),
)

interface NavItem {
  to: string
  label: string
  icon: React.ComponentType<{ className?: string }>
  exact?: boolean
  matchPrefixes?: string[]
}

interface NavGroup {
  id: string
  label?: string
  items: NavItem[]
}

// 5 个分组严格按旧版 MoviePilot-Neo 顺序排列
const NAV_GROUPS: NavGroup[] = [
  {
    id: 'start',
    items: [
      { to: '/', label: '仪表板', icon: Home, exact: true },
      { to: '/resource', label: '搜索结果', icon: Search, matchPrefixes: ['/resource', '/search'] },
    ],
  },
  {
    id: 'discover',
    label: '发现',
    items: [
      { to: '/recommend', label: '推荐', icon: Star },
      { to: '/discover', label: '探索', icon: Compass },
      { to: '/calendar', label: '播出日历', icon: CalendarDays },
    ],
  },
  {
    id: 'subscribe',
    label: '订阅',
    items: [
      { to: '/subscribe/movie', label: '电影', icon: Film },
      { to: '/subscribe/tv', label: '电视剧', icon: Tv },
      { to: '/workflows', label: '工作流', icon: Workflow },
    ],
  },
  {
    id: 'organize',
    label: '整理',
    items: [
      { to: '/downloads', label: '下载管理', icon: Download },
      { to: '/history', label: '媒体整理', icon: Clapperboard },
      { to: '/files', label: '文件管理', icon: FolderOpen },
      { to: '/cloud', label: '云盘与 STRM', icon: Cloud },
    ],
  },
  {
    id: 'system',
    label: '系统',
    items: [
      { to: '/plugins', label: '插件', icon: Puzzle },
      { to: '/sites', label: '站点', icon: Globe },
      { to: '/settings', label: '设定', icon: Settings },
      { to: '/logs', label: '日志', icon: ScrollText },
    ],
  },
]

const ALL_NAV_ITEMS: NavItem[] = NAV_GROUPS.flatMap(g => g.items)

const MOBILE_PRIMARY_TABS: NavItem[] = [
  { to: '/', label: '仪表板', icon: Home, exact: true },
  { to: '/subscribe/tv', label: '订阅', icon: Tv, matchPrefixes: ['/subscribe'] },
  { to: '/downloads', label: '下载', icon: Download },
  { to: '/history', label: '整理', icon: Clapperboard },
]

// 移动端「更多」抽屉分组（剔除底部主导航已直达的仪表板/订阅/下载/整理，避免重复堆砌）
const MOBILE_MORE_MEDIA_ITEMS: Array<NavItem & { desc: string }> = [
  { to: '/recommend', label: '推荐', desc: '热门榜单', icon: Star },
  { to: '/discover', label: '探索', desc: '按条件找片', icon: Compass },
  { to: '/calendar', label: '播出日历', desc: '追剧排期', icon: CalendarDays },
  { to: '/resource', label: '搜索结果', desc: '站点检索', icon: Search, matchPrefixes: ['/resource', '/search'] },
  { to: '/files', label: '文件管理', desc: '本地与网盘', icon: FolderOpen },
  { to: '/cloud', label: '云盘与 STRM', desc: '115 与直链', icon: Cloud },
]

const MOBILE_MORE_SYSTEM_ITEMS: NavItem[] = [
  { to: '/sites', label: '站点', icon: Globe },
  { to: '/workflows', label: '工作流', icon: Workflow },
  { to: '/plugins', label: '插件', icon: Puzzle },
  { to: '/settings', label: '设定', icon: Settings },
  { to: '/logs', label: '日志', icon: ScrollText },
]

const RECENT_SEARCH_KEY = 'mp-neo-recent-searches'
const READ_NOTIFY_TS_KEY = 'mp-neo-notify-read-at'
const UI_MODE_KEY = 'mp-neo-ui-mode'
const CUSTOM_CSS_KEY = 'mp-neo-custom-css'
const CUSTOM_CSS_STYLE_ID = 'mp-custom-css'

function applyCustomCssToHead(cssText: string) {
  if (typeof document === 'undefined') return
  let styleEl = document.getElementById(CUSTOM_CSS_STYLE_ID) as HTMLStyleElement | null
  const trimmed = cssText.trim()
  if (!trimmed) {
    styleEl?.remove()
    return
  }
  if (!styleEl) {
    styleEl = document.createElement('style')
    styleEl.id = CUSTOM_CSS_STYLE_ID
    document.head.appendChild(styleEl)
  }
  styleEl.textContent = cssText
}

function loadLocalCustomCss(): string {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return ''
    return window.localStorage.getItem(CUSTOM_CSS_KEY) || ''
  } catch {
    return ''
  }
}

type UIModeOption = 'auto' | 'desktop' | 'mobile'

interface NotificationRecord {
  id?: number
  channel?: string
  source?: string
  mtype?: string
  title?: string
  text?: string
  image?: string
  link?: string
  date?: string
  reg_time?: string
}

function getContentWidthClass(mode: ContentWidthMode): string {
  if (mode === 'wide') return 'max-w-[1920px]'
  if (mode === 'full') return 'max-w-none'
  return 'max-w-[1440px]'
}

function isNavItemActive(item: NavItem, pathname: string): boolean {
  if (item.exact) return pathname === item.to
  if (item.matchPrefixes) {
    return item.matchPrefixes.some(p => pathname === p || pathname.startsWith(`${p}/`))
  }
  return pathname === item.to || pathname.startsWith(`${item.to}/`)
}

/** 解析当前路由对应的紧凑中文页面名，供桌面折叠侧栏与移动端顶栏作为当前位置锚点 */
function resolveCurrentPageLabel(pathname: string): string {
  const matched = ALL_NAV_ITEMS.find(item => isNavItemActive(item, pathname))
  if (matched) return matched.label
  if (pathname === '/profile' || pathname.startsWith('/profile/')) return '个人资料'
  if (pathname === '/subscribe' || pathname.startsWith('/subscribe/')) return '订阅'
  if (pathname.startsWith('/browse/')) return '媒体浏览'
  if (pathname.startsWith('/media/')) return '媒体详情'
  if (pathname.startsWith('/person/')) return '人物详情'
  if (pathname.startsWith('/plugins/')) return '插件详情'
  if (pathname === '/setup') return '初始化向导'
  return '仪表板'
}

function isSystemNotification(msg: NotificationRecord): boolean {
  const mtype = msg.mtype || ''
  if (!mtype) return true
  return mtype.includes('系统') || mtype.includes('站点') || mtype.includes('插件') || mtype.includes('告警')
}

function isNotificationUnread(msg: NotificationRecord, readAt: number): boolean {
  const raw = msg.date || msg.reg_time
  const ts = raw ? Date.parse(raw) : 0
  if (Number.isFinite(ts) && ts > 0) return ts > readAt
  return readAt === 0
}

function getNotificationCategoryMeta(msg: NotificationRecord): {
  label: string
  badgeClass: string
  iconBgClass: string
  kind: 'organize' | 'download' | 'subscribe' | 'system'
} {
  const mtype = (msg.mtype || '').trim()
  const probe = `${mtype} ${msg.title || ''}`
  if (/告警|异常|失败|错误|系统|站点|插件|error|warn/i.test(probe) || isSystemNotification(msg)) {
    return {
      label: mtype || '系统通知',
      badgeClass: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
      iconBgClass: 'bg-[var(--status-warn-soft)] text-[var(--status-warn)]',
      kind: 'system',
    }
  }
  if (/订阅|追更|洗版|subscribe/i.test(probe)) {
    return {
      label: mtype || '订阅',
      badgeClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
      iconBgClass: 'bg-[var(--accent-soft)] text-[var(--accent-text)]',
      kind: 'subscribe',
    }
  }
  if (/下载|资源|种子|download|torrent/i.test(probe)) {
    return {
      label: mtype || '资源下载',
      badgeClass: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
      iconBgClass: 'bg-[var(--status-info-soft)] text-[var(--status-info)]',
      kind: 'download',
    }
  }
  return {
    label: mtype || '整理入库',
    badgeClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
    iconBgClass: 'bg-[var(--status-ok-soft)] text-[var(--status-ok)]',
    kind: 'organize',
  }
}

function formatNotificationSummary(raw?: string): string {
  if (!raw) return ''
  const lines = raw
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map(line => line.replace(/[*_`~]/g, '').replace(/\s+/g, ' ').trim())
    .filter(Boolean)
  return lines.join(' · ')
}

function formatNotificationExpandedText(raw?: string): string {
  if (!raw) return ''
  return raw
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map(line => line.replace(/\s+$/g, ''))
    .filter((line, idx, arr) => line.trim() !== '' || (idx > 0 && arr[idx - 1].trim() !== ''))
    .join('\n')
    .trim()
}

function loadRecentSearches(): string[] {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return []
    const raw = window.localStorage.getItem(RECENT_SEARCH_KEY)
    const arr = raw ? JSON.parse(raw) : []
    return Array.isArray(arr) ? arr.filter(x => typeof x === 'string' && x.trim()).slice(0, 5) : []
  } catch {
    return []
  }
}

function saveRecentSearch(term: string): string[] {
  const clean = term.trim()
  if (!clean) return loadRecentSearches()
  const next = [clean, ...loadRecentSearches().filter(x => x !== clean)].slice(0, 5)
  try {
    window.localStorage.setItem(RECENT_SEARCH_KEY, JSON.stringify(next))
  } catch {
    // ignore storage errors
  }
  return next
}

type NavbarMediaSource = 'themoviedb' | 'douban' | 'bangumi' | 'anilist'
type NavbarMediaType = 'media' | 'collection' | 'person'

const MEDIA_SEARCH_SOURCES: Record<NavbarMediaType, Array<{ value: NavbarMediaSource; label: string }>> = {
  media: [
    { value: 'themoviedb', label: 'TMDB' },
    { value: 'douban', label: '豆瓣' },
    { value: 'bangumi', label: 'Bangumi' },
    { value: 'anilist', label: 'AniList' },
  ],
  collection: [{ value: 'themoviedb', label: 'TMDB' }],
  person: [
    { value: 'themoviedb', label: 'TMDB' },
    { value: 'douban', label: '豆瓣' },
  ],
}

const NAV_ITEM_KEYWORDS: Record<string, string[]> = {
  '/': ['仪表板', '首页', '概览', 'dashboard', 'home'],
  '/resource': ['搜索', '搜索结果', '站点资源', '种子', 'resource', 'search'],
  '/recommend': ['推荐', '榜单', '热门', 'recommend'],
  '/discover': ['探索', '发现', '筛选', 'discover'],
  '/calendar': ['播出日历', '日历', '追番', '放送', '排期', 'calendar'],
  '/subscribe/movie': ['电影', '电影订阅', '订阅', 'subscribe', 'movie'],
  '/subscribe/tv': ['电视剧', '剧集', '剧集订阅', '番剧', '订阅', 'subscribe', 'tv'],
  '/workflows': ['工作流', '自动化', '流程', 'workflow'],
  '/downloads': ['下载', '下载管理', '下载器', '任务', 'download'],
  '/history': ['整理', '媒体整理', '整理历史', '历史', '转移', 'history'],
  '/files': ['文件', '文件管理', '目录', 'files'],
  '/cloud': ['云盘', 'strm', '115', '网盘', 'cloud'],
  '/plugins': ['插件', '扩展', 'plugin'],
  '/sites': ['站点', '索引', 'pt', 'site'],
  '/settings': ['设定', '设置', '系统设置', '配置', '规则', 'setting'],
  '/logs': ['日志', '实时日志', 'log'],
}

/**
 * 顶栏原生行内聚焦搜索栏（1:1 复刻旧版 `SearchBarDialog.vue` 双通道逻辑）：
 * - 回车默认跳 `/browse/media/search?title=<kw>&type=media&source=<src>` 展示海报选片；
 * - 下拉分组覆盖：媒体搜索（电影/剧集+4源分段、合集、人物+2源分段）、站点资源（直搜+选站弹窗）、站内直达（整理历史、匹配订阅、匹配功能菜单）；
 * - 无输入时展示最近搜索芯片（支持单条删除/清空）与常用入口。
 */
/**
 * 包裹纯图标按钮提供一致的 Radix Tooltip 悬浮提示；无 TooltipProvider 时（如部分单元测试）安全退回纯按钮。
 */
function IconTooltip({
  label,
  side = 'bottom',
  enabled = true,
  children,
}: {
  label: string
  side?: 'top' | 'right' | 'bottom' | 'left'
  enabled?: boolean
  children: React.ReactElement
}) {
  if (!enabled) return children
  return (
    <Tooltip>
      <TooltipTrigger asChild>{children}</TooltipTrigger>
      <TooltipContent side={side}>{label}</TooltipContent>
    </Tooltip>
  )
}

function NavbarInlineSearch({
  onNavigate,
  onRunTool,
}: {
  onNavigate?: () => void
  onRunTool: (tool: ShortcutTool) => void
}) {
  const navigate = useNavigate()
  const wrapperRef = useRef<HTMLDivElement | null>(null)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const lastEscapeAtRef = useRef(0)
  const lastDialogCloseAtRef = useRef(0)

  const [query, setQuery] = useState('')
  const [dropdownOpen, setDropdownOpen] = useState(false)
  const [mobileExpanded, setMobileExpanded] = useState(false)
  const [recentSearches, setRecentSearches] = useState<string[]>(() => loadRecentSearches())
  const [selectedSources, setSelectedSources] = useState<Record<NavbarMediaType, NavbarMediaSource>>({
    media: 'themoviedb',
    collection: 'themoviedb',
    person: 'themoviedb',
  })
  const [siteDialogOpen, setSiteDialogOpen] = useState(false)
  const [siteSelection, setSiteSelection] = useState<{ sites?: number[]; ruleGroups?: string }>(() => {
    const stored = loadStoredSearchSelection()
    return stored ? { sites: stored.sites, ruleGroups: stored.ruleGroups } : {}
  })
  const [activeOptionIndex, setActiveOptionIndex] = useState(-1)

  const trimmedQuery = query.trim()

  // ⌘K / Ctrl+K 直接聚焦行内搜索框，展开原地行内下拉卡；捕获全局 Escape 防止其它弹窗关闭回焦时误弹下拉
  useEffect(() => {
    const onKeyDownCapture = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        lastEscapeAtRef.current = Date.now()
      }
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        lastEscapeAtRef.current = 0
        lastDialogCloseAtRef.current = 0
        setMobileExpanded(true)
        setDropdownOpen(true)
        requestAnimationFrame(() => inputRef.current?.focus())
      } else if (e.key === 'Escape' && dropdownOpen) {
        setDropdownOpen(false)
        setMobileExpanded(false)
        inputRef.current?.blur()
      }
    }
    const onPointerDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return
      if (wrapperRef.current?.contains(e.target)) return
      setDropdownOpen(false)
      if (document.activeElement === inputRef.current) {
        inputRef.current?.blur()
      }
      if (!query.trim()) setMobileExpanded(false)
    }
    window.addEventListener('keydown', onKeyDownCapture, true)
    window.addEventListener('keydown', onKeyDown)
    document.addEventListener('pointerdown', onPointerDown, true)
    return () => {
      window.removeEventListener('keydown', onKeyDownCapture, true)
      window.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('pointerdown', onPointerDown, true)
    }
  }, [dropdownOpen, query])

  // 懒加载订阅列表用于关键词即时匹配
  const subscribesQ = useQuery({
    queryKey: ['navbar', 'subscribes'],
    queryFn: async () => {
      try {
        const res = await api.get<SubscribeItem[] | { data?: SubscribeItem[] }>('subscribe/')
        return Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      } catch {
        return []
      }
    },
    enabled: dropdownOpen,
    staleTime: 60_000,
    retry: false,
  })

  const matchedSubscribes = useMemo(() => {
    if (!trimmedQuery) return []
    const lower = trimmedQuery.toLowerCase()
    return (subscribesQ.data || [])
      .filter(sub => Boolean(sub?.name && sub.name.toLowerCase().includes(lower)))
      .slice(0, 6)
  }, [subscribesQ.data, trimmedQuery])

  const matchedMenus = useMemo(() => {
    if (!trimmedQuery) return []
    const lower = trimmedQuery.toLowerCase()
    return ALL_NAV_ITEMS.filter(item => {
      if (item.label.toLowerCase().includes(lower) || item.to.toLowerCase().includes(lower)) return true
      const aliases = NAV_ITEM_KEYWORDS[item.to] || []
      return aliases.some(alias => alias.toLowerCase().includes(lower))
    }).slice(0, 6)
  }, [trimmedQuery])

  const matchedTools = useMemo(() => matchShortcutTools(trimmedQuery, 6), [trimmedQuery])

  const closeOverlay = () => {
    setDropdownOpen(false)
    setMobileExpanded(false)
    inputRef.current?.blur()
    onNavigate?.()
  }

  const goMediaBrowse = (type: NavbarMediaType, overrideKeyword?: string) => {
    const kw = (overrideKeyword ?? query).trim()
    if (!kw) return
    setRecentSearches(saveRecentSearch(kw))
    closeOverlay()
    const params = new URLSearchParams()
    params.set('title', kw)
    params.set('type', type)
    params.set('source', selectedSources[type])
    navigate(`/browse/media/search?${params.toString()}`)
  }

  const goSiteResourceSearch = (override?: { sites?: number[]; ruleGroups?: string; keyword?: string }) => {
    const kw = (override?.keyword ?? query).trim()
    if (!kw) return
    setRecentSearches(saveRecentSearch(kw))
    closeOverlay()
    const params = new URLSearchParams()
    params.set('keyword', kw)
    params.set('area', 'title')
    const targetSites = override?.sites ?? siteSelection.sites
    const targetRules = override?.ruleGroups !== undefined ? override.ruleGroups : siteSelection.ruleGroups
    if (targetSites && targetSites.length > 0) {
      params.set('sites', targetSites.join(','))
    }
    if (targetRules) {
      params.set('rule_groups', targetRules)
    }
    navigate(`/resource?${params.toString()}`)
  }

  const goHistorySearch = () => {
    if (!trimmedQuery) return
    setRecentSearches(saveRecentSearch(trimmedQuery))
    closeOverlay()
    navigate(`/history?search=${encodeURIComponent(trimmedQuery)}`)
  }

  const goSubscribeItem = (sub: SubscribeItem) => {
    closeOverlay()
    const basePath = sub.type === '电影' ? '/subscribe/movie' : '/subscribe/tv'
    navigate(`${basePath}?id=${encodeURIComponent(String(sub.id))}`)
  }

  const goMenuPage = (to: string) => {
    closeOverlay()
    navigate(to)
  }

  const removeRecent = (term: string) => {
    const next = recentSearches.filter(x => x !== term)
    setRecentSearches(next)
    try {
      if (next.length === 0) window.localStorage.removeItem(RECENT_SEARCH_KEY)
      else window.localStorage.setItem(RECENT_SEARCH_KEY, JSON.stringify(next))
    } catch {
      // ignore
    }
  }

  const clearRecent = () => {
    setRecentSearches([])
    try {
      window.localStorage.removeItem(RECENT_SEARCH_KEY)
    } catch {
      // ignore
    }
  }

  const mediaActions: Array<{
    type: NavbarMediaType
    title: string
    subtitle: string
    icon: React.ComponentType<{ className?: string }>
    isDefault?: boolean
  }> = [
    {
      type: 'media',
      title: '电影、电视剧',
      subtitle: '相关影视',
      icon: Film,
      isDefault: true,
    },
    {
      type: 'collection',
      title: '合集',
      subtitle: '相关的系列作品',
      icon: Layers,
    },
    {
      type: 'person',
      title: '人物',
      subtitle: '相关的演员、导演等',
      icon: Users,
    },
  ]

  const quickEntries = [
    { to: '/recommend', label: '推荐', icon: Star },
    { to: '/discover', label: '探索', icon: Compass },
    { to: '/subscribe/tv', label: '剧集订阅', icon: Tv },
    { to: '/downloads', label: '下载管理', icon: Download },
    { to: '/history', label: '媒体整理', icon: Clapperboard },
    { to: '/cloud', label: '云盘与 STRM', icon: Cloud },
  ] as const

  // 构建有序键盘候选项列表，驱动 ArrowDown / ArrowUp / Enter 与 aria-activedescendant
  const keyboardOptions: Array<{ id: string; onSelect: () => void }> = trimmedQuery
    ? [
        ...mediaActions.map(action => ({
          id: `navbar-search-opt-media-${action.type}`,
          onSelect: () => goMediaBrowse(action.type),
        })),
        {
          id: 'navbar-search-opt-history',
          onSelect: () => goHistorySearch(),
        },
        ...matchedSubscribes.map(sub => ({
          id: `navbar-search-opt-sub-${sub.id}`,
          onSelect: () => goSubscribeItem(sub),
        })),
        ...matchedMenus.map(item => ({
          id: `navbar-search-opt-menu-${item.to.replace(/[^a-z0-9]/gi, '-')}`,
          onSelect: () => goMenuPage(item.to),
        })),
        ...matchedTools.map(tool => ({
          id: `navbar-search-opt-tool-${tool.id}`,
          onSelect: () => {
            closeOverlay()
            onRunTool(tool)
          },
        })),
        {
          id: 'navbar-search-opt-site-resource',
          onSelect: () => goSiteResourceSearch(),
        },
      ]
    : [
        ...recentSearches.map((term, idx) => ({
          id: `navbar-search-opt-recent-${idx}`,
          onSelect: () => {
            setQuery(term)
            setDropdownOpen(true)
            inputRef.current?.focus()
          },
        })),
        ...quickEntries.map(entry => ({
          id: `navbar-search-opt-entry-${entry.to.replace(/[^a-z0-9]/gi, '-')}`,
          onSelect: () => goMenuPage(entry.to),
        })),
      ]

  const optionIndexById = new Map(keyboardOptions.map((opt, idx) => [opt.id, idx]))

  // 输入词变化或下拉展开时，有查询词默认高亮第一项（电影/电视剧），无查询词不预设高亮
  useEffect(() => {
    if (!dropdownOpen) {
      setActiveOptionIndex(-1)
      return
    }
    setActiveOptionIndex(trimmedQuery ? 0 : -1)
  }, [dropdownOpen, trimmedQuery])

  // 候选项数量收缩时钳制索引边界
  useEffect(() => {
    if (activeOptionIndex >= keyboardOptions.length) {
      setActiveOptionIndex(keyboardOptions.length > 0 ? keyboardOptions.length - 1 : -1)
    }
  }, [activeOptionIndex, keyboardOptions.length])

  const activeOptionId =
    dropdownOpen && activeOptionIndex >= 0 && activeOptionIndex < keyboardOptions.length
      ? keyboardOptions[activeOptionIndex].id
      : undefined

  useEffect(() => {
    if (!activeOptionId || typeof document === 'undefined') return
    document.getElementById(activeOptionId)?.scrollIntoView?.({ block: 'nearest' })
  }, [activeOptionId])

  return (
    <div
      ref={wrapperRef}
      className={cn(
        'flex items-center min-w-0',
        mobileExpanded
          ? 'max-sm:absolute max-sm:inset-x-3 max-sm:inset-y-0 max-sm:z-20 max-sm:bg-[var(--bg-canvas)] max-sm:gap-1.5 sm:relative'
          : 'relative',
      )}
    >
      {/* 小屏未展开时为 40×40 触摸热区图标按钮 */}
      {!mobileExpanded && (
        <IconTooltip label="搜索媒体或资源">
          <button
            type="button"
            onClick={() => {
              setMobileExpanded(true)
              setDropdownOpen(true)
              requestAnimationFrame(() => inputRef.current?.focus())
            }}
            title="搜索媒体或资源"
            aria-label="展开搜索"
            className="sm:hidden h-10 w-10 rounded-[8px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer"
          >
            <Search className="h-[18px] w-[18px]" />
          </button>
        </IconTooltip>
      )}

      {/* 桌面常驻 clamp(15rem, 32vw, 22rem) × 34px 凹槽输入：回车默认跳转媒体搜索结果页 */}
      <form
        onSubmit={e => {
          e.preventDefault()
          goMediaBrowse('media')
        }}
        className={cn(
          'relative items-center',
          mobileExpanded
            ? 'flex flex-1 min-w-0 sm:flex-none sm:w-[clamp(15rem,32vw,22rem)]'
            : 'hidden sm:flex w-[clamp(15rem,32vw,22rem)]',
        )}
      >
        <Search className="h-[16px] w-[16px] text-[var(--fg-muted)] absolute left-3 top-1/2 -translate-y-1/2 pointer-events-none" />
        <input
          ref={inputRef}
          type="text"
          role="combobox"
          aria-expanded={dropdownOpen}
          aria-controls="navbar-search-listbox"
          aria-autocomplete="list"
          aria-activedescendant={activeOptionId}
          value={query}
          onPointerDown={() => {
            lastEscapeAtRef.current = 0
            lastDialogCloseAtRef.current = 0
            setDropdownOpen(true)
          }}
          onFocus={() => {
            const now = Date.now()
            if (now - lastEscapeAtRef.current < 300 || now - lastDialogCloseAtRef.current < 300) {
              return
            }
            setDropdownOpen(true)
          }}
          onChange={e => {
            setQuery(e.target.value)
            setDropdownOpen(true)
          }}
          onKeyDown={e => {
            if (e.nativeEvent.isComposing) {
              if (e.key === 'Enter') e.preventDefault()
              return
            }
            if (e.key === 'ArrowDown') {
              e.preventDefault()
              if (!dropdownOpen) {
                setDropdownOpen(true)
                setActiveOptionIndex(keyboardOptions.length > 0 ? 0 : -1)
                return
              }
              if (keyboardOptions.length > 0) {
                setActiveOptionIndex(prev => (prev < 0 ? 0 : (prev + 1) % keyboardOptions.length))
              }
              return
            }
            if (e.key === 'ArrowUp') {
              e.preventDefault()
              if (!dropdownOpen) {
                setDropdownOpen(true)
                setActiveOptionIndex(keyboardOptions.length > 0 ? keyboardOptions.length - 1 : -1)
                return
              }
              if (keyboardOptions.length > 0) {
                setActiveOptionIndex(prev => (prev <= 0 ? keyboardOptions.length - 1 : prev - 1))
              }
              return
            }
            if (e.key === 'Enter' && dropdownOpen && activeOptionIndex >= 0 && keyboardOptions[activeOptionIndex]) {
              e.preventDefault()
              keyboardOptions[activeOptionIndex].onSelect()
            }
          }}
          placeholder="搜索电影、剧集以及更多..."
          aria-label="搜索媒体或资源"
          className="h-[34px] w-full rounded-[9px] bg-[var(--field-bg)] hover:bg-[var(--field-hover-bg)] [box-shadow:var(--field-inset-shadow)] pl-9 pr-14 text-[13px] text-[var(--fg-primary)] placeholder:text-[var(--fg-muted)] border border-[var(--border-subtle)] hover:border-[var(--border-hairline)] focus:border-[var(--accent-primary)] focus:bg-[var(--bg-surface)] focus:outline-none transition-colors duration-150"
        />
        {query ? (
          <button
            type="button"
            onClick={() => {
              setQuery('')
              inputRef.current?.focus()
            }}
            aria-label="清空搜索"
            className="absolute right-2.5 top-1/2 -translate-y-1/2 h-5 w-5 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        ) : (
          <kbd className="pointer-events-none hidden md:inline-flex items-center gap-0.5 absolute right-2 top-1/2 -translate-y-1/2 h-[20px] px-1.5 rounded-[5px] bg-[var(--tile-bg)] border border-[var(--border-subtle)] font-mono mp-text-ui text-[var(--fg-muted)]">
            ⌘K
          </kbd>
        )}
      </form>

      {mobileExpanded && (
        <button
          type="button"
          onClick={closeOverlay}
          aria-label="收起搜索"
          className="sm:hidden mp-touch-target h-9 px-2.5 rounded-[8px] text-xs font-medium text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] shrink-0 cursor-pointer"
        >
          取消
        </button>
      )}

      {/* 原生行内聚焦下拉卡（1:1 复刻旧版 SearchBarDialog.vue template 顺序，绝不边输入边请求 media/search） */}
      {dropdownOpen && (
        <div
          id="navbar-search-listbox"
          role="listbox"
          aria-label="搜索建议"
          className="absolute left-0 top-[calc(100%+4px)] sm:top-[calc(100%+8px)] z-50 w-full sm:w-[min(34rem,calc(100vw-2rem))] rounded-[12px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] overflow-hidden"
        >
          <div className="max-h-[min(520px,70vh)] overflow-y-auto p-2 space-y-2">
            {trimmedQuery ? (
              <>
                {/* 1. 媒体搜索区块：电影/电视剧（默认回车高亮项）+ 合集 + 人物 + 整理历史 */}
                <div className="space-y-0.5">
                  <div className="px-2.5 pt-0.5 pb-1 text-[11px] font-semibold tracking-wide text-[var(--fg-muted)]">
                    媒体搜索
                  </div>
                  {mediaActions.map(action => {
                    const Icon = action.icon
                    const sourceOptions = MEDIA_SEARCH_SOURCES[action.type]
                    const activeSource = selectedSources[action.type]
                    const optId = `navbar-search-opt-media-${action.type}`
                    const optIdx = optionIndexById.get(optId) ?? -1
                    const isHighlighted = activeOptionIndex === optIdx
                    return (
                      <div
                        key={action.type}
                        onMouseEnter={() => setActiveOptionIndex(optIdx)}
                        className={cn(
                          'rounded-[9px] px-2.5 py-2 flex flex-wrap sm:flex-nowrap items-center justify-between gap-2 transition-colors',
                          isHighlighted
                            ? 'bg-[var(--tile-hover-bg)]'
                            : action.isDefault
                              ? 'bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)]'
                              : 'hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        {/* 主选项为纯触发按钮，严格避免在 role="option" 内嵌套来源切换按钮 */}
                        <button
                          id={optId}
                          type="button"
                          role="option"
                          aria-selected={isHighlighted}
                          onClick={() => goMediaBrowse(action.type)}
                          className="flex-1 min-w-0 flex items-center gap-2.5 text-left cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)] rounded-[6px]"
                        >
                          <span
                            className={cn(
                              'h-7 w-7 rounded-[7px] flex items-center justify-center shrink-0',
                              action.isDefault || isHighlighted
                                ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                                : 'bg-[var(--tile-bg)] text-[var(--fg-secondary)]',
                            )}
                          >
                            <Icon className="h-3.5 w-3.5" />
                          </span>
                          <span className="min-w-0 block">
                            <span className="flex items-center gap-1.5">
                              <span className="text-[13px] font-medium text-[var(--fg-primary)]">
                                {action.title}
                              </span>
                              {action.isDefault && (
                                <kbd
                                  title="按回车默认搜索"
                                  className="inline-flex items-center gap-0.5 h-[18px] px-1.5 rounded-[4px] bg-[var(--accent-soft)] text-[var(--accent-text)] font-mono mp-text-ui font-medium"
                                >
                                  <CornerDownLeft className="h-2.5 w-2.5" />
                                </kbd>
                              )}
                            </span>
                            <span className="block text-[11px] text-[var(--fg-muted)] truncate">
                              搜索 <span className="text-[var(--accent-text)] font-medium">{trimmedQuery}</span>{' '}
                              {action.subtitle}
                            </span>
                          </span>
                        </button>

                        {/* 右侧平级内联凹槽分段来源切换（位于 role="option" 外部，点击不关闭下拉） */}
                        {sourceOptions.length > 1 ? (
                          <div
                            className="mp-tab-groove inline-flex items-center gap-0.5 p-[2px] rounded-[7px] shrink-0"
                            role="group"
                            aria-label={`${action.title}数据源`}
                          >
                            {sourceOptions.map(src => {
                              const selected = activeSource === src.value
                              return (
                                <button
                                  key={src.value}
                                  type="button"
                                  aria-pressed={selected}
                                  onClick={() => setSelectedSources(prev => ({ ...prev, [action.type]: src.value }))}
                                  className={cn(
                                    'h-[21px] px-1.5 rounded-[5px] text-[11px] whitespace-nowrap transition-[background-color,color,box-shadow] cursor-pointer',
                                    selected
                                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--accent-text)] font-semibold [box-shadow:var(--mp-tab-active-shadow)]'
                                      : 'text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                                  )}
                                >
                                  {src.label}
                                </button>
                              )
                            })}
                          </div>
                        ) : (
                          <span className="h-[21px] px-2 rounded-[5px] bg-[var(--tile-bg)] text-[11px] font-medium text-[var(--fg-muted)] inline-flex items-center shrink-0">
                            {sourceOptions[0].label}
                          </span>
                        )}
                      </div>
                    )
                  })}

                  {/* 整理历史（紧随媒体搜索动作，对齐旧版 SearchBarDialog.vue） */}
                  {(() => {
                    const optId = 'navbar-search-opt-history'
                    const optIdx = optionIndexById.get(optId) ?? -1
                    const isHighlighted = activeOptionIndex === optIdx
                    return (
                      <button
                        id={optId}
                        type="button"
                        role="option"
                        aria-selected={isHighlighted}
                        onMouseEnter={() => setActiveOptionIndex(optIdx)}
                        onClick={goHistorySearch}
                        className={cn(
                          'w-full rounded-[9px] px-2.5 py-2 flex items-center justify-between gap-2 text-left transition-colors cursor-pointer',
                          isHighlighted ? 'bg-[var(--tile-hover-bg)]' : 'hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <span className="flex items-center gap-2.5 min-w-0">
                          <span className="h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] flex items-center justify-center shrink-0">
                            <History className="h-3.5 w-3.5" />
                          </span>
                          <span className="min-w-0 block">
                            <span className="block text-[13px] font-medium text-[var(--fg-primary)]">整理历史</span>
                            <span className="block text-[11px] text-[var(--fg-muted)] truncate">
                              搜索 <span className="text-[var(--accent-text)] font-medium">{trimmedQuery}</span>{' '}
                              相关的历史记录
                            </span>
                          </span>
                        </span>
                        <ChevronRight className="h-3.5 w-3.5 text-[var(--fg-muted)] shrink-0" />
                      </button>
                    )
                  })()}
                </div>

                {/* 2. 本地匹配的订阅 */}
                {matchedSubscribes.length > 0 && (
                  <div className="space-y-0.5 pt-2 border-t border-[var(--border-subtle)]">
                    <div className="px-2.5 pb-1 text-[11px] font-semibold tracking-wide text-[var(--fg-muted)]">
                      匹配的订阅
                    </div>
                    {matchedSubscribes.map(sub => {
                      const optId = `navbar-search-opt-sub-${sub.id}`
                      const optIdx = optionIndexById.get(optId) ?? -1
                      const isHighlighted = activeOptionIndex === optIdx
                      return (
                        <button
                          key={sub.id}
                          id={optId}
                          type="button"
                          role="option"
                          aria-selected={isHighlighted}
                          onMouseEnter={() => setActiveOptionIndex(optIdx)}
                          onClick={() => goSubscribeItem(sub)}
                          className={cn(
                            'w-full rounded-[8px] px-2.5 py-1.5 flex items-center justify-between gap-2 text-left transition-colors cursor-pointer',
                            isHighlighted ? 'bg-[var(--tile-hover-bg)]' : 'hover:bg-[var(--tile-hover-bg)]',
                          )}
                        >
                          <span className="flex items-center gap-2.5 min-w-0">
                            <span className="h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] flex items-center justify-center shrink-0">
                              {sub.type === '电影' ? <Film className="h-3.5 w-3.5" /> : <Tv className="h-3.5 w-3.5" />}
                            </span>
                            <span className="min-w-0 block">
                              <span className="block text-[13px] font-medium text-[var(--fg-primary)] truncate">
                                {sub.name}
                                {sub.season ? (
                                  <span className="ml-1.5 text-[11px] text-[var(--fg-muted)]">
                                    第 {sub.season} 季
                                  </span>
                                ) : null}
                              </span>
                            </span>
                          </span>
                          <Badge tone="neutral">{sub.type || '订阅'}</Badge>
                        </button>
                      )
                    })}
                  </div>
                )}

                {/* 3. 本地匹配的功能菜单与快捷工具 */}
                {(matchedMenus.length > 0 || matchedTools.length > 0) && (
                  <div className="space-y-2 pt-2 border-t border-[var(--border-subtle)]">
                    {matchedMenus.length > 0 && (
                      <div className="space-y-1.5">
                        <div className="px-2.5 text-[11px] font-semibold tracking-wide text-[var(--fg-muted)]">
                          功能菜单
                        </div>
                        <div className="px-1.5 flex flex-wrap gap-1.5">
                          {matchedMenus.map(item => {
                            const Icon = item.icon
                            const optId = `navbar-search-opt-menu-${item.to.replace(/[^a-z0-9]/gi, '-')}`
                            const optIdx = optionIndexById.get(optId) ?? -1
                            const isHighlighted = activeOptionIndex === optIdx
                            return (
                              <button
                                key={item.to}
                                id={optId}
                                type="button"
                                data-active={isHighlighted || undefined}
                                onMouseEnter={() => setActiveOptionIndex(optIdx)}
                                onClick={() => goMenuPage(item.to)}
                                className={cn(
                                  'mp-tile h-7 px-2.5 inline-flex items-center gap-1.5 text-xs text-[var(--fg-primary)] cursor-pointer',
                                  isHighlighted && 'is-selected',
                                )}
                              >
                                <Icon className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                                <span>{item.label}</span>
                              </button>
                            )
                          })}
                        </div>
                      </div>
                    )}
                    {matchedTools.length > 0 && (
                      <div className="space-y-1.5">
                        <div className="px-2.5 text-[11px] font-semibold tracking-wide text-[var(--fg-muted)]">
                          快捷工具
                        </div>
                        <div className="px-1.5 flex flex-wrap gap-1.5">
                          {matchedTools.map(tool => {
                            const Icon = tool.icon
                            const optId = `navbar-search-opt-tool-${tool.id}`
                            const optIdx = optionIndexById.get(optId) ?? -1
                            const isHighlighted = activeOptionIndex === optIdx
                            return (
                              <button
                                key={tool.id}
                                id={optId}
                                type="button"
                                data-active={isHighlighted || undefined}
                                onMouseEnter={() => setActiveOptionIndex(optIdx)}
                                onClick={() => {
                                  closeOverlay()
                                  onRunTool(tool)
                                }}
                                className={cn(
                                  'mp-tile h-7 px-2.5 inline-flex items-center gap-1.5 text-xs text-[var(--fg-primary)] cursor-pointer',
                                  isHighlighted && 'is-selected',
                                )}
                              >
                                <Icon className="h-3.5 w-3.5 text-[var(--accent-text)]" />
                                <span>{tool.label}</span>
                              </button>
                            )
                          })}
                        </div>
                      </div>
                    )}
                  </div>
                )}

                {/* 4. 底部独立区块：站点资源（主触发与选站按钮平级，零 role="option" 嵌套 button） */}
                <div className="space-y-0.5 pt-2 border-t border-[var(--border-subtle)]">
                  <div className="px-2.5 pb-1 text-[11px] font-semibold tracking-wide text-[var(--fg-muted)]">
                    站点资源
                  </div>
                  {(() => {
                    const optId = 'navbar-search-opt-site-resource'
                    const optIdx = optionIndexById.get(optId) ?? -1
                    const isHighlighted = activeOptionIndex === optIdx
                    return (
                      <div
                        onMouseEnter={() => setActiveOptionIndex(optIdx)}
                        className={cn(
                          'rounded-[9px] px-2.5 py-2 flex items-center justify-between gap-2 transition-colors',
                          isHighlighted ? 'bg-[var(--tile-hover-bg)]' : 'hover:bg-[var(--tile-hover-bg)]',
                        )}
                      >
                        <button
                          id={optId}
                          type="button"
                          role="option"
                          aria-selected={isHighlighted}
                          onClick={() => goSiteResourceSearch()}
                          className="flex-1 min-w-0 flex items-center gap-2.5 text-left cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)] rounded-[6px]"
                        >
                          <span className="h-7 w-7 rounded-[7px] bg-[var(--tile-bg)] text-[var(--fg-secondary)] flex items-center justify-center shrink-0">
                            <Search className="h-3.5 w-3.5" />
                          </span>
                          <span className="min-w-0 block">
                            <span className="block text-[13px] font-medium text-[var(--fg-primary)] truncate">
                              搜索站点资源
                            </span>
                            <span className="block text-[11px] text-[var(--fg-muted)] truncate">
                              搜索 <span className="text-[var(--accent-text)] font-medium">{trimmedQuery}</span>{' '}
                              相关资源
                              {siteSelection.sites && siteSelection.sites.length > 0
                                ? ` · 已选 ${siteSelection.sites.length} 站`
                                : ''}
                            </span>
                          </span>
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            setDropdownOpen(false)
                            setSiteDialogOpen(true)
                          }}
                          className="h-[24px] px-2.5 rounded-[7px] bg-[var(--accent-soft)] text-[var(--accent-text)] hover:brightness-110 text-[11.5px] font-medium inline-flex items-center gap-1 shrink-0 cursor-pointer transition-[background-color,color,filter]"
                        >
                          <SlidersHorizontal className="h-3 w-3" />
                          <span>选站</span>
                        </button>
                      </div>
                    )
                  })()}
                </div>
              </>
            ) : (
              <>
                {/* 最近搜索芯片（最多 5 条，支持单条删除/一键清空） */}
                {recentSearches.length > 0 && (
                  <div className="space-y-2 p-1">
                    <div className="px-1 flex items-center justify-between text-[11.5px] font-medium text-[var(--fg-muted)]">
                      <span>最近搜索</span>
                      <button
                        type="button"
                        onClick={clearRecent}
                        className="text-[11px] hover:text-[var(--fg-primary)] cursor-pointer"
                      >
                        清空
                      </button>
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {recentSearches.map((term, idx) => {
                        const optId = `navbar-search-opt-recent-${idx}`
                        const optIdx = optionIndexById.get(optId) ?? -1
                        const isHighlighted = activeOptionIndex === optIdx
                        return (
                          <span
                            key={term}
                            onMouseEnter={() => setActiveOptionIndex(optIdx)}
                            className={cn(
                              'inline-flex items-center gap-1 h-7 pl-2.5 pr-1.5 rounded-[7px] text-xs text-[var(--fg-primary)]',
                              isHighlighted
                                ? 'bg-[var(--tile-hover-bg)] ring-1 ring-[var(--border-hairline)]'
                                : 'bg-[var(--tile-bg)] hover:bg-[var(--tile-hover-bg)]',
                            )}
                          >
                            <button
                              id={optId}
                              type="button"
                              data-active={isHighlighted || undefined}
                              onClick={() => {
                                setQuery(term)
                                setDropdownOpen(true)
                                inputRef.current?.focus()
                              }}
                              className="inline-flex items-center gap-1.5 cursor-pointer"
                            >
                              <Clock className="h-3 w-3 text-[var(--fg-muted)]" />
                              <span>{term}</span>
                            </button>
                            <button
                              type="button"
                              onClick={() => removeRecent(term)}
                              aria-label={`移除 ${term}`}
                              className="p-0.5 rounded text-[var(--fg-muted)] hover:text-[var(--fg-primary)] cursor-pointer"
                            >
                              <X className="h-3 w-3" />
                            </button>
                          </span>
                        )
                      })}
                    </div>
                  </div>
                )}

                {/* 常用入口 */}
                <div className="space-y-2 p-1">
                  <div className="px-1 text-[11.5px] font-medium text-[var(--fg-muted)]">常用入口</div>
                  <div className="grid grid-cols-3 gap-1.5">
                    {quickEntries.map(entry => {
                      const Icon = entry.icon
                      const optId = `navbar-search-opt-entry-${entry.to.replace(/[^a-z0-9]/gi, '-')}`
                      const optIdx = optionIndexById.get(optId) ?? -1
                      const isHighlighted = activeOptionIndex === optIdx
                      return (
                        <button
                          key={entry.to}
                          id={optId}
                          type="button"
                          data-active={isHighlighted || undefined}
                          onMouseEnter={() => setActiveOptionIndex(optIdx)}
                          onClick={() => goMenuPage(entry.to)}
                          className={cn(
                            'mp-tile px-2.5 py-2 flex items-center gap-2 text-xs text-[var(--fg-primary)] cursor-pointer',
                            isHighlighted && 'is-selected',
                          )}
                        >
                          <Icon className="h-3.5 w-3.5 text-[var(--accent-text)] shrink-0" />
                          <span className="truncate">{entry.label}</span>
                        </button>
                      )
                    })}
                  </div>
                </div>
              </>
            )}
          </div>
        </div>
      )}

      {/* 站点与规则组选择弹窗（按需懒加载，避免未点击时进入首屏主包） */}
      {siteDialogOpen && (
        <Suspense fallback={null}>
          <LazySearchSiteDialog
            open={siteDialogOpen}
            onOpenChange={nextOpen => {
              if (!nextOpen) {
                lastDialogCloseAtRef.current = Date.now()
              }
              setSiteDialogOpen(nextOpen)
            }}
            initialSiteIds={siteSelection.sites}
            initialRuleGroups={siteSelection.ruleGroups}
            onConfirm={(nextSites, nextRuleGroups) => {
              setSiteSelection({ sites: nextSites, ruleGroups: nextRuleGroups })
              goSiteResourceSearch({ sites: nextSites, ruleGroups: nextRuleGroups })
            }}
          />
        </Suspense>
      )}
    </div>
  )
}

/**
 * 顶栏通知中心 Popover（420px/440px 宽，紧凑海报排版、语义分类微标、正文去空行浓缩摘要与点击原地平滑展开/收起）。
 */
function NotificationPopover({
  notifications,
  hasMore,
  loadingMore,
  onLoadMore,
  onCleared,
}: {
  notifications: NotificationRecord[]
  hasMore: boolean
  loadingMore: boolean
  onLoadMore: () => void
  onCleared: () => void
}) {
  const queryClient = useQueryClient()
  const [tab, setTab] = useState<'all' | 'system' | 'media'>('all')
  const [expandedId, setExpandedId] = useState<string | null>(null)
  const [brokenImages, setBrokenImages] = useState<Record<string, boolean>>({})
  const [pendingClearScope, setPendingClearScope] = useState<null | 'all' | 'system' | 'media'>(null)
  const [readAt, setReadAt] = useState<number>(() => {
    try {
      return Number(localStorage.getItem(READ_NOTIFY_TS_KEY) || 0)
    } catch {
      return 0
    }
  })

  const clearMut = useMutation({
    mutationFn: async (scope: 'all' | 'system' | 'media') => {
      const res = await api.delete(`message/notification?scope=${encodeURIComponent(scope)}`)
      return assertApiSuccess(res, '清理失败')
    },
    onSuccess: () => {
      setPendingClearScope(null)
      toast.success('已清理通知记录')
      onCleared()
      void queryClient.invalidateQueries({ queryKey: ['message', 'notification'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '清理失败'),
  })

  const systemList = useMemo(() => notifications.filter(isSystemNotification), [notifications])
  const mediaList = useMemo(() => notifications.filter(n => !isSystemNotification(n)), [notifications])
  const filtered = tab === 'system' ? systemList : tab === 'media' ? mediaList : notifications

  const unreadCount = useMemo(
    () => notifications.filter(n => isNotificationUnread(n, readAt)).length,
    [notifications, readAt],
  )
  const hasUnread = unreadCount > 0

  const markAllRead = () => {
    const now = Date.now()
    setReadAt(now)
    try {
      localStorage.setItem(READ_NOTIFY_TS_KEY, String(now))
    } catch {
      // ignore
    }
  }

  const clearScopeLabel =
    pendingClearScope === 'system' ? '系统消息' : pendingClearScope === 'media' ? '媒体消息' : '全部通知'

  return (
    <Popover onOpenChange={open => !open && setPendingClearScope(null)}>
      <IconTooltip label="通知中心">
        <PopoverTrigger asChild>
          <button
            type="button"
            title="通知中心"
            aria-label="打开通知中心"
            className="relative h-10 w-10 sm:h-[34px] sm:w-[34px] rounded-[8px] flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
          >
            <Bell className="h-[18px] w-[18px]" />
            {hasUnread && (
              <span
                aria-hidden="true"
                className="absolute right-[9px] top-[9px] sm:right-[7px] sm:top-[7px] h-[7px] w-[7px] rounded-full bg-[var(--status-err-solid)] ring-2 ring-[var(--bg-canvas)]"
              />
            )}
          </button>
        </PopoverTrigger>
      </IconTooltip>
      <PopoverContent align="end" className="w-[min(420px,calc(100vw-24px))] sm:w-[440px] p-0 overflow-hidden">
        {/* 顶部清爽栏：标题 + 未读数徽章 + 一键全部已读 + 清空 */}
        <div className="px-3.5 py-2.5 border-b border-[var(--border-subtle)] flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0">
            <span className="text-[13.5px] font-semibold text-[var(--fg-primary)]">通知中心</span>
            {unreadCount > 0 ? (
              <Badge tone="accent">{unreadCount} 未读</Badge>
            ) : notifications.length > 0 ? (
              <Badge tone="neutral">{notifications.length}</Badge>
            ) : null}
          </div>
          <div className="flex items-center gap-1 shrink-0">
            <button
              type="button"
              onClick={markAllRead}
              disabled={!hasUnread}
              title="全部标为已读"
              className="h-7 px-2 rounded-[6px] inline-flex items-center gap-1 text-[11.5px] text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] disabled:opacity-40 disabled:pointer-events-none cursor-pointer transition-colors"
            >
              <CheckCheck className="h-3.5 w-3.5" />
              <span>全部已读</span>
            </button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <button
                  type="button"
                  title="清理通知"
                  aria-label="清理通知"
                  className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--status-err)] cursor-pointer transition-colors"
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => setPendingClearScope('system')}>
                  清理系统消息 ({systemList.length})
                </DropdownMenuItem>
                <DropdownMenuItem onSelect={() => setPendingClearScope('media')}>
                  清理媒体消息 ({mediaList.length})
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem danger onSelect={() => setPendingClearScope('all')}>
                  清理全部 ({notifications.length})
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>

        {/* 应用内二次确认清理条（零 window.confirm） */}
        {pendingClearScope && (
          <div className="px-3.5 py-2 bg-[var(--status-err-soft)] border-b border-[color-mix(in_srgb,var(--status-err)_28%,transparent)] flex items-center justify-between gap-2 text-xs">
            <span className="text-[var(--status-err)] font-medium">确认清理{clearScopeLabel}？</span>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="xs" variant="ghost" disabled={clearMut.isPending} onClick={() => setPendingClearScope(null)}>
                取消
              </Button>
              <Button
                size="xs"
                variant="danger"
                loading={clearMut.isPending}
                onClick={() => clearMut.mutate(pendingClearScope)}
              >
                确认清理
              </Button>
            </div>
          </div>
        )}

        {/* 分组切换分段控件（带平滑滑块指示器） */}
        <div className="px-3 py-2 border-b border-[var(--border-subtle)]">
          <SegmentedControl<'all' | 'media' | 'system'>
            fullWidth
            size="sm"
            ariaLabel="通知分类切换"
            value={tab}
            onValueChange={setTab}
            options={[
              { value: 'all', label: '全部', badge: notifications.length },
              { value: 'media', label: '媒体消息', badge: mediaList.length },
              { value: 'system', label: '系统消息', badge: systemList.length },
            ]}
          />
        </div>

        {/* 通知列表正文 */}
        <div key={`notify-tab-${tab}`} className="max-h-[min(480px,60vh)] overflow-y-auto divide-y divide-[var(--mp-hairline)] mp-anim-tab-in">
          {filtered.length === 0 ? (
            <div className="py-10 text-center text-xs text-[var(--fg-muted)]">暂无通知消息</div>
          ) : (
            <>
              {filtered.map((msg, idx) => {
                const key = String(msg.id ?? idx)
                const expanded = expandedId === key
                const unread = isNotificationUnread(msg, readAt)
                const cat = getNotificationCategoryMeta(msg)
                const summaryText = formatNotificationSummary(msg.text)
                const fullText = formatNotificationExpandedText(msg.text)
                const showPoster = Boolean(msg.image && !brokenImages[key])
                const canExpand = Boolean(fullText && (fullText.includes('\n') || fullText.length > 48))

                return (
                  <button
                    key={key}
                    type="button"
                    aria-expanded={expanded}
                    onClick={() => setExpandedId(expanded ? null : key)}
                    className={cn(
                      'w-full text-left px-3 py-2.5 flex items-start gap-2.5 transition-colors cursor-pointer',
                      expanded ? 'bg-[var(--tile-bg)]' : 'hover:bg-[var(--tile-bg)]',
                    )}
                  >
                    {/* 左侧海报 44×64 或柔和分类图标圆角块 + 未读蓝紫微点 */}
                    <div className="relative shrink-0 mt-0.5">
                      {showPoster ? (
                        <img
                          src={msg.image}
                          alt={msg.title || ''}
                          loading="lazy"
                          onError={() => setBrokenImages(prev => ({ ...prev, [key]: true }))}
                          className="w-[44px] h-[64px] rounded-[6px] object-cover bg-[var(--bg-elevated)] border border-[var(--border-hairline)]"
                        />
                      ) : (
                        <span
                          className={cn(
                            'w-[44px] h-[44px] rounded-[8px] flex items-center justify-center',
                            cat.iconBgClass,
                          )}
                        >
                          {cat.kind === 'download' ? (
                            <Download className="h-4 w-4" />
                          ) : cat.kind === 'subscribe' ? (
                            <Sparkles className="h-4 w-4" />
                          ) : cat.kind === 'system' ? (
                            <Bell className="h-4 w-4" />
                          ) : (
                            <Film className="h-4 w-4" />
                          )}
                        </span>
                      )}
                      {unread && (
                        <span
                          aria-label="未读"
                          className="absolute -top-1 -left-1 h-2 w-2 rounded-full bg-[var(--accent-primary)] ring-2 ring-[var(--bg-elevated)]"
                        />
                      )}
                    </div>

                    {/* 右侧紧凑三行结构 */}
                    <div className="flex-1 min-w-0 space-y-1">
                      {/* 第 1 行：分类语义小徽标 + 渠道 + 相对时间靠右 */}
                      <div className="flex items-center justify-between gap-2 min-w-0">
                        <div className="flex items-center gap-1.5 min-w-0">
                          <span
                            className={cn(
                              'inline-flex items-center h-[18px] px-1.5 rounded-[4px] text-[10.5px] font-medium leading-none shrink-0',
                              cat.badgeClass,
                            )}
                          >
                            {cat.label}
                          </span>
                          {msg.channel && (
                            <span className="text-[10.5px] text-[var(--fg-muted)] truncate">{msg.channel}</span>
                          )}
                        </div>
                        <div className="flex items-center gap-1 shrink-0">
                          <span className="text-[10.5px] text-[var(--fg-muted)] tabular-nums whitespace-nowrap">
                            {formatRelativeTime(msg.date || msg.reg_time)}
                          </span>
                          {canExpand && (
                            <ChevronDown
                              className={cn(
                                'h-3 w-3 text-[var(--fg-muted)] transition-transform duration-150',
                                expanded && 'rotate-180 text-[var(--accent-text)]',
                              )}
                            />
                          )}
                        </div>
                      </div>

                      {/* 第 2 行：完整可读标题（2 行截断，展开后全显） */}
                      <div
                        className={cn(
                          'text-[12.5px] font-medium leading-snug text-[var(--fg-primary)] break-words',
                          !expanded && 'line-clamp-2',
                        )}
                      >
                        {msg.title || msg.mtype || '系统通知'}
                      </div>

                      {/* 第 3 行：清洗去空行浓缩摘要，点击原地平滑展开完整正文 */}
                      {summaryText && (
                        <p
                          className={cn(
                            'text-[11.5px] text-[var(--fg-secondary)] leading-relaxed break-words',
                            expanded ? 'whitespace-pre-line pt-0.5 text-[var(--fg-primary)]/85' : 'line-clamp-2',
                          )}
                        >
                          {expanded ? fullText : summaryText}
                        </p>
                      )}
                    </div>
                  </button>
                )
              })}
              {hasMore && (
                <div className="p-2.5 text-center">
                  <Button size="xs" variant="secondary" loading={loadingMore} onClick={onLoadMore}>
                    加载更多
                  </Button>
                </div>
              )}
            </>
          )}
        </div>
      </PopoverContent>
    </Popover>
  )
}

/** 关于弹窗：读取系统运行信息与版本构建信息 */
function AboutModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const sysQ = useQuery({
    queryKey: ['dashboard', 'system', 'about'],
    queryFn: () =>
      api.get<{
        version?: string
        go_version?: string
        os?: string
        arch?: string
        hostname?: string
        goroutines?: number
        uptime_seconds?: number
      }>('dashboard/system'),
    enabled: open,
    retry: false,
  })
  const sys = sysQ.data

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Info className="h-4 w-4 text-[var(--accent-text)]" />
            关于 MoviePilot NEO
          </DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-3">
          {sysQ.isLoading ? (
            <Skeleton className="h-32 w-full" />
          ) : (
            <Well padding="sm" className="divide-y divide-[var(--mp-hairline)] text-xs">
              {[
                ['软件版本', sys?.version || 'Neo-Go'],
                ['Go 运行时', sys?.go_version || 'Go'],
                ['系统架构', [sys?.os, sys?.arch].filter(Boolean).join('/') || '—'],
                ['主机名', sys?.hostname || '—'],
                ['运行时长', formatDuration(sys?.uptime_seconds)],
                ['活跃协程', String(sys?.goroutines ?? '—')],
              ].map(([k, v]) => (
                <div key={k} className="py-2 first:pt-0 last:pb-0 flex items-center justify-between gap-2">
                  <span className="text-[var(--fg-muted)]">{k}</span>
                  <span className="font-mono text-[var(--fg-primary)] tabular-nums">{v}</span>
                </div>
              ))}
            </Well>
          )}
          <div className="flex items-center justify-between text-xs text-[var(--fg-muted)]">
            <span>开源仓库</span>
            <a
              href="https://github.com/4Nest/moviepilot-neo"
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 text-[var(--accent-text)] hover:underline"
            >
              <span>4Nest/moviepilot-neo</span>
              <ExternalLink className="h-3 w-3" />
            </a>
          </div>
        </DialogBody>
        <DialogFooter>
          <Button variant="primary" size="sm" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 自定义 CSS 弹窗：实时注入 <style id="mp-custom-css">，双写 localStorage 与 /user/config/CustomCSS */
function CustomCssModal({
  open,
  value,
  onChange,
  onSaved,
  onOpenChange,
}: {
  open: boolean
  value: string
  onChange: (next: string) => void
  onSaved: (next: string) => void
  onOpenChange: (v: boolean) => void
}) {
  const [draft, setDraft] = useState(value)

  useEffect(() => {
    if (open) setDraft(value)
  }, [open, value])

  const saveMut = useMutation({
    mutationFn: async (cssText: string) => {
      try {
        if (cssText.trim()) window.localStorage.setItem(CUSTOM_CSS_KEY, cssText)
        else window.localStorage.removeItem(CUSTOM_CSS_KEY)
      } catch {
        // ignore storage errors
      }
      applyCustomCssToHead(cssText)
      try {
        const res = await api.post('user/config/CustomCSS', cssText)
        assertApiSuccess(res, '远端同步失败')
      } catch {
        // 本地已生效，远端失败不回滚
      }
      return cssText
    },
    onSuccess: cssText => {
      onSaved(cssText)
      toast.success(cssText.trim() ? '自定义 CSS 已保存生效' : '已清空自定义 CSS')
      onOpenChange(false)
    },
  })

  return (
    <Dialog
      open={open}
      onOpenChange={nextOpen => {
        if (!nextOpen) {
          applyCustomCssToHead(value)
        }
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Code2 className="h-4 w-4 text-[var(--accent-text)]" />
            自定义 CSS
          </DialogTitle>
          <DialogDescription>输入自定义样式表即时预览，保存后持久化至当前账号配置</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-2.5">
          <Textarea
            rows={14}
            value={draft}
            onChange={e => {
              const next = e.target.value
              setDraft(next)
              onChange(next)
              applyCustomCssToHead(next)
            }}
            placeholder={'/* 示例：自定义页面圆角或字体 */\n:root {\n  /* --accent-primary: #8B7CF6; */\n}'}
            className="font-mono text-xs leading-5"
          />
        </DialogBody>
        <DialogFooter className="justify-between">
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              setDraft('')
              applyCustomCssToHead('')
            }}
          >
            清空样式
          </Button>
          <div className="flex items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                applyCustomCssToHead(value)
                onOpenChange(false)
              }}
            >
              取消
            </Button>
            <Button variant="primary" size="sm" loading={saveMut.isPending} onClick={() => saveMut.mutate(draft)}>
              保存生效
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 站点认证快入口弹窗：查看认证状态、触发复验或直达站点页配置 */
function SiteAuthQuickModal({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const authQ = useQuery({
    queryKey: ['site', 'auth', 'quick'],
    queryFn: async () => {
      const res = await api.get<{
        authenticated?: boolean
        auth_level?: number
        primary_site?: string
        backup_site?: string
        last_verified_at?: string
        status?: {
          authenticated?: boolean
          auth_level?: number
          primary_site?: string
          backup_site?: string
          last_verified_at?: string
        }
      }>('site/auth')
      return res?.status || res
    },
    enabled: open,
    retry: false,
  })

  const reverifyMut = useMutation({
    mutationFn: async () => {
      const res = await api.post<{ success?: boolean; message?: string }>('site/auth/reverify')
      return assertApiSuccess(res, '认证复验失败')
    },
    onSuccess: res => {
      toast.success(res?.message || '站点认证复验成功')
      void queryClient.invalidateQueries({ queryKey: ['site', 'auth'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '复验请求失败'),
  })

  const status = authQ.data

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <KeyRound className="h-4 w-4 text-[var(--accent-text)]" />
            站点认证
          </DialogTitle>
        </DialogHeader>
        <DialogBody className="space-y-3">
          {authQ.isLoading ? (
            <Skeleton className="h-28 w-full" />
          ) : (
            <Well padding="sm" className="divide-y divide-[var(--mp-hairline)] text-xs">
              <div className="py-2 first:pt-0 flex items-center justify-between gap-2">
                <span className="text-[var(--fg-muted)]">认证状态</span>
                <StatusDot
                  status={status?.authenticated ? 'ok' : 'warn'}
                  label={status?.authenticated ? `已认证 · Lv.${status.auth_level ?? 1}` : '未认证'}
                />
              </div>
              <div className="py-2 flex items-center justify-between gap-2">
                <span className="text-[var(--fg-muted)]">主认证站点</span>
                <span className="font-mono text-[var(--fg-primary)]">{status?.primary_site || '—'}</span>
              </div>
              <div className="py-2 last:pb-0 flex items-center justify-between gap-2">
                <span className="text-[var(--fg-muted)]">上次验证</span>
                <span className="font-mono text-[var(--fg-primary)] tabular-nums">
                  {status?.last_verified_at ? formatRelativeTime(status.last_verified_at) : '—'}
                </span>
              </div>
            </Well>
          )}
        </DialogBody>
        <DialogFooter className="justify-between">
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              onOpenChange(false)
              navigate('/sites')
            }}
          >
            前往站点管理
          </Button>
          <Button variant="primary" size="sm" loading={reverifyMut.isPending} onClick={() => reverifyMut.mutate()}>
            <ShieldCheck className="h-3.5 w-3.5" />
            立即复验
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 桌面水平导航条（`navLayout === 'horizontal'` 时展示在 56px 顶栏下方，高 48px）。
 */
function HorizontalNavBar({ containerTrackClass }: { containerTrackClass: string }) {
  const location = useLocation()
  const navigate = useNavigate()
  const [openGroupId, setOpenGroupId] = useState<string | null>(null)
  const triggerRefs = useRef<Record<string, HTMLButtonElement | null>>({})

  // 按 Escape 关闭当前展开的分组下拉，并将焦点归还至触发按钮
  useEffect(() => {
    if (!openGroupId) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        const closingId = openGroupId
        setOpenGroupId(null)
        triggerRefs.current[closingId]?.focus()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [openGroupId])

  return (
    <nav aria-label="主导航" className="hidden xl:block bg-[var(--bg-canvas)] border-b border-[var(--border-subtle)]">
      <div className={cn(containerTrackClass, 'h-[48px] flex items-center gap-1')}>
        {NAV_GROUPS.map(group => {
          const groupActive = group.items.some(item => isNavItemActive(item, location.pathname))
          // 单组“开始”直接平铺两项，其余 4 组采用悬停/点击下拉菜单
          if (!group.label) {
            return (
              <React.Fragment key={group.id}>
                {group.items.map(item => {
                  const Icon = item.icon
                  const active = isNavItemActive(item, location.pathname)
                  return (
                    <NavLink
                      key={item.to}
                      to={item.to}
                      end={item.exact}
                      className={cn(
                        'h-[34px] px-3 rounded-[8px] inline-flex items-center gap-2 text-[13px] border transition-[background-color,color,border-color,box-shadow]',
                        active
                          ? 'bg-[var(--mp-nav-pill-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-nav-pill-active-border)] [box-shadow:var(--mp-nav-pill-active-shadow)]'
                          : 'border-transparent text-[var(--fg-secondary)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)]',
                      )}
                    >
                      <Icon className={cn('h-4 w-4', active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)]')} />
                      <span>{item.label}</span>
                    </NavLink>
                  )
                })}
              </React.Fragment>
            )
          }

          const GroupIcon = group.items[0].icon
          const isOpen = openGroupId === group.id
          const menuId = `horizontal-nav-menu-${group.id}`

          return (
            <div
              key={group.id}
              className="relative"
              onMouseEnter={() => setOpenGroupId(group.id)}
              onMouseLeave={() => setOpenGroupId(curr => (curr === group.id ? null : curr))}
              onKeyDown={e => {
                if (e.key === 'Escape' && isOpen) {
                  e.preventDefault()
                  setOpenGroupId(null)
                  triggerRefs.current[group.id]?.focus()
                }
              }}
            >
              <button
                ref={el => {
                  triggerRefs.current[group.id] = el
                }}
                type="button"
                aria-expanded={isOpen}
                aria-haspopup="menu"
                aria-controls={isOpen ? menuId : undefined}
                onClick={() => setOpenGroupId(curr => (curr === group.id ? null : group.id))}
                className={cn(
                  'h-[34px] px-3 rounded-[8px] inline-flex items-center gap-1.5 text-[13px] border transition-[background-color,color,border-color,box-shadow] cursor-pointer',
                  groupActive
                    ? 'bg-[var(--mp-nav-pill-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-nav-pill-active-border)] [box-shadow:var(--mp-nav-pill-active-shadow)]'
                    : 'border-transparent text-[var(--fg-secondary)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)]',
                )}
              >
                <GroupIcon
                  className={cn('h-4 w-4', groupActive ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)]')}
                />
                <span>{group.label}</span>
                <ChevronDown className={cn('h-3.5 w-3.5 text-[var(--fg-muted)] transition-transform', isOpen && 'rotate-180')} />
              </button>

              {isOpen && (
                <div className="absolute left-0 top-full pt-1.5 z-50">
                  <div
                    id={menuId}
                    role="menu"
                    aria-label={`${group.label}导航菜单`}
                    className="min-w-[180px] rounded-[10px] bg-[var(--bg-elevated)] border border-[var(--border-hairline)] [box-shadow:var(--menu-shadow)] p-1.5 space-y-0.5"
                  >
                    {group.items.map(item => {
                      const Icon = item.icon
                      const active = isNavItemActive(item, location.pathname)
                      return (
                        <button
                          key={item.to}
                          type="button"
                          role="menuitem"
                          onClick={() => {
                            setOpenGroupId(null)
                            navigate(item.to)
                          }}
                          className={cn(
                            'w-full h-[34px] px-2.5 rounded-[8px] flex items-center gap-2.5 text-[13px] transition-colors cursor-pointer',
                            active
                              ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                              : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                          )}
                        >
                          <Icon className="h-4 w-4 shrink-0" />
                          <span>{item.label}</span>
                        </button>
                      )
                    })}
                  </div>
                </div>
              )}
            </div>
          )
        })}
      </div>
    </nav>
  )
}

export function AppShell({ requireAuth = false }: { requireAuth?: boolean } = {}) {
  const navigate = useNavigate()
  const location = useLocation()

  const [scrolled, setScrolled] = useState(false)
  const [avatarFailed, setAvatarFailed] = useState(false)
  const [overlayNavOpen, setOverlayNavOpen] = useState(false)
  const [activeShortcutModal, setActiveShortcutModal] = useState<ActiveShortcutModal>(null)
  const [aboutOpen, setAboutOpen] = useState(false)
  const [customCssOpen, setCustomCssOpen] = useState(false)
  const [siteAuthOpen, setSiteAuthOpen] = useState(false)
  const [userMenuOpen, setUserMenuOpen] = useState(false)
  const [restartConfirmOpen, setRestartConfirmOpen] = useState(false)
  const [restartingOverlay, setRestartingOverlay] = useState(false)
  const [customCss, setCustomCss] = useState<string>(() => loadLocalCustomCss())
  const [extraNotifications, setExtraNotifications] = useState<NotificationRecord[]>([])
  const [notifyPage, setNotifyPage] = useState(1)
  const [notifyHasMore, setNotifyHasMore] = useState(false)
  const [notifyLoadingMore, setNotifyLoadingMore] = useState(false)
  const [uiMode, setUiMode] = useState<UIModeOption>(() => {
    try {
      const saved = localStorage.getItem(UI_MODE_KEY)
      if (saved === 'desktop' || saved === 'mobile' || saved === 'auto') return saved
    } catch {
      // ignore
    }
    return 'auto'
  })

  const token = useAuthStore(s => s.token)
  const user = useAuthStore(s => s.user)
  const hydrated = useAuthStore(s => s.hydrated)
  const resetSession = useAuthStore(s => s.resetSession)
  const isAuthRoute = location.pathname === '/login' || location.pathname.startsWith('/login/')
  const isAuthenticated = !isAuthRoute && Boolean(token || user)

  useEffect(() => {
    setAvatarFailed(false)
  }, [user?.avatar])

  const themePreference = useUIStore(s => s.themePreference)
  const navLayout = useUIStore(s => s.navLayout)
  const contentWidth = useUIStore(s => s.contentWidth)
  const sidebarCollapsed = useUIStore(s => s.sidebarCollapsed)
  const toggleSidebar = useUIStore(s => s.toggleSidebar)
  const privacyMode = useUIStore(s => s.privacyMode)
  const togglePrivacyMode = useUIStore(s => s.togglePrivacyMode)
  const customizerOpen = useUIStore(s => s.customizerOpen)
  const setCustomizerOpen = useUIStore(s => s.setCustomizerOpen)
  const mobileMoreOpen = useUIStore(s => s.mobileMoreOpen)
  const setMobileMoreOpen = useUIStore(s => s.setMobileMoreOpen)
  const logModalOpen = useUIStore(s => s.logModal.open)
  const openLogModal = useUIStore(s => s.openLogModal)

  // 监测页面滚动 >5px 触发顶栏边界阴影
  useEffect(() => {
    const onScroll = () => setScrolled(window.scrollY > 5)
    onScroll()
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => window.removeEventListener('scroll', onScroll)
  }, [])

  // 路由切换时自动收起滑出式侧栏
  useEffect(() => {
    setOverlayNavOpen(false)
  }, [location.pathname])

  // 同步 UI 模式到根文档属性，驱动真实桌面/移动紧凑模式
  useEffect(() => {
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.uiMode = uiMode
    }
  }, [uiMode])

  // 监听跨页面触发快捷弹窗事件（供 Dashboard 快捷工具卡复用顶栏弹窗）
  useEffect(() => {
    const handler = (e: Event) => {
      const detail = (e as CustomEvent<ActiveShortcutModal>).detail
      if (detail) setActiveShortcutModal(detail)
    }
    window.addEventListener('mp:open-shortcut', handler)
    return () => window.removeEventListener('mp:open-shortcut', handler)
  }, [])

  // 首次挂载时注入本地自定义 CSS；仅已认证状态才后台同步远端配置
  useEffect(() => {
    const localCss = loadLocalCustomCss()
    if (localCss) applyCustomCssToHead(localCss)
    if (!isAuthenticated) return
    let cancelled = false
    void api
      .get<{ data?: { value?: unknown } }>('user/config/CustomCSS')
      .then(res => {
        if (cancelled) return
        const remote = typeof res?.data?.value === 'string' ? res.data.value : ''
        if (remote && remote !== localCss) {
          setCustomCss(remote)
          applyCustomCssToHead(remote)
          try {
            window.localStorage.setItem(CUSTOM_CSS_KEY, remote)
          } catch {
            // ignore
          }
        }
      })
      .catch(() => {
        // 忽略未配置或测试桩失败
      })
    return () => {
      cancelled = true
    }
  }, [isAuthenticated])

  const logScopesQuery = useQuery({
    queryKey: ['logging', 'scopes', 'badge'],
    queryFn: () => api.get<RawLogScopesPayload>('system/logging/scopes'),
    enabled: isAuthenticated,
    refetchInterval: isAuthenticated ? 30000 : false,
    retry: false,
  })

  const notificationsQuery = useQuery({
    queryKey: ['message', 'notification'],
    queryFn: () => api.get<NotificationRecord[]>('message/notification', { page: 1, count: 20 }),
    enabled: isAuthenticated,
    refetchInterval: isAuthenticated ? 45000 : false,
    retry: false,
  })

  // 仅在打开用户菜单时惰性查询初始化向导状态（未登录或用户菜单关闭时不额外发请求）
  const setupWizardQuery = useQuery({
    queryKey: ['system', 'setup-wizard', 'menu-check'],
    queryFn: () =>
      api.get<{
        needs_setup?: boolean
        completed?: boolean
        data?: { needs_setup?: boolean; completed?: boolean }
      }>('system/setup-wizard'),
    enabled: isAuthenticated && userMenuOpen,
    staleTime: 60_000,
    retry: false,
  })

  const showSetupWizardEntry = useMemo(() => {
    const raw = setupWizardQuery.data
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return false
    const payload = raw.data && typeof raw.data === 'object' ? raw.data : raw
    return payload.needs_setup === true || payload.completed === false
  }, [setupWizardQuery.data])

  useEffect(() => {
    if (Array.isArray(notificationsQuery.data)) {
      setNotifyHasMore(notificationsQuery.data.length >= 20)
    }
  }, [notificationsQuery.data])

  const errorCount1h = useMemo(() => normalizeLogScopesResponse(logScopesQuery.data).errorCount1h, [logScopesQuery.data])
  const notifications = useMemo(() => {
    const base = Array.isArray(notificationsQuery.data) ? notificationsQuery.data : []
    if (extraNotifications.length === 0) return base
    const seen = new Set(base.map((n, idx) => String(n.id ?? `base-${idx}`)))
    const merged = [...base]
    for (const item of extraNotifications) {
      const k = String(item.id ?? `${item.title}-${item.date || item.reg_time}`)
      if (!seen.has(k)) {
        seen.add(k)
        merged.push(item)
      }
    }
    return merged
  }, [notificationsQuery.data, extraNotifications])

  const loadMoreNotifications = async () => {
    if (notifyLoadingMore) return
    const nextPage = notifyPage + 1
    setNotifyLoadingMore(true)
    try {
      const nextItems = await api.get<NotificationRecord[]>('message/notification', { page: nextPage, count: 20 })
      const arr = Array.isArray(nextItems) ? nextItems : []
      setExtraNotifications(prev => [...prev, ...arr])
      setNotifyPage(nextPage)
      setNotifyHasMore(arr.length >= 20)
    } catch {
      toast.error('加载更多通知失败')
    } finally {
      setNotifyLoadingMore(false)
    }
  }

  // 重启系统逻辑（应用内确认 + POST system/restart + 轮询 system/ping 恢复）
  const restartMut = useMutation({
    mutationFn: () => api.post<{ success?: boolean; message?: string }>('system/restart'),
    onSuccess: res => {
      const failureReason = getApiFailureReason(res, '重启系统失败')
      if (failureReason) {
        toast.error(failureReason)
        return
      }
      setRestartConfirmOpen(false)
      setRestartingOverlay(true)
    },
    onError: err => {
      // 若为 404/405 等明确服务端不支持响应则提示；若为网络断连（服务端正在重启）则进入轮询等待恢复
      const status = (err as { status?: number })?.status
      if (status && status >= 400 && status < 500) {
        toast.error(err instanceof Error ? err.message : '当前实例不支持接口重启')
        return
      }
      setRestartConfirmOpen(false)
      setRestartingOverlay(true)
    },
  })

  useEffect(() => {
    if (!restartingOverlay) return
    let active = true
    const timer = window.setInterval(async () => {
      try {
        const res = await api.get<{ success?: boolean }>('system/ping', undefined, { skipAuthRedirect: true })
        if (active && res?.success !== false) {
          window.clearInterval(timer)
          toast.success('服务已恢复，正在刷新页面')
          window.location.reload()
        }
      } catch {
        // 服务仍在重启中，继续轮询
      }
    }, 2000)
    return () => {
      active = false
      window.clearInterval(timer)
    }
  }, [restartingOverlay])

  const isForcedDesktop = uiMode === 'desktop'
  const isForcedMobile = uiMode === 'mobile'
  const isHorizontalDesktop = navLayout === 'horizontal' && !isForcedMobile
  const isCollapsed = navLayout === 'collapsed' || sidebarCollapsed
  const desktopSidebarOffset = isHorizontalDesktop || isForcedMobile ? '0px' : isCollapsed ? '68px' : '260px'
  const sidebarOffsetClass =
    isHorizontalDesktop || isForcedMobile
      ? '[--mp-sidebar-offset:0px]'
      : isForcedDesktop
        ? isCollapsed
          ? '[--mp-sidebar-offset:68px]'
          : '[--mp-sidebar-offset:260px]'
        : isCollapsed
          ? '[--mp-sidebar-offset:0px] xl:[--mp-sidebar-offset:68px]'
          : '[--mp-sidebar-offset:0px] xl:[--mp-sidebar-offset:260px]'
  const containerTrackClass = cn(
    'w-full mx-auto px-5 lg:px-7',
    isForcedMobile ? 'max-w-[768px] px-4' : getContentWidthClass(contentWidth),
  )

  // 将当前桌面侧栏宽度同步到 :root，供同级挂载的 ToastViewport 对齐主内容区中线
  useEffect(() => {
    if (typeof document === 'undefined') return
    document.documentElement.style.setProperty('--mp-sidebar-offset', desktopSidebarOffset)
    return () => {
      document.documentElement.style.removeProperty('--mp-sidebar-offset')
    }
  }, [desktopSidebarOffset])

  const handleUIModeChange = (mode: UIModeOption) => {
    setUiMode(mode)
    try {
      localStorage.setItem(UI_MODE_KEY, mode)
    } catch {
      // ignore
    }
    toast.info(`已切换 UI 模式：${mode === 'auto' ? '自动' : mode === 'desktop' ? '桌面' : '移动'}`)
  }

  const handleLogout = () => {
    resetSession()
    navigate('/login', { replace: true })
  }

  const runShortcutTool = (tool: ShortcutTool) => {
    if (tool.action.kind === 'modal') {
      setActiveShortcutModal(tool.action.modal)
    } else {
      navigate(tool.action.to)
    }
  }

  const appearanceSummary = `${
    themePreference === 'system' ? '自动' : themePreference === 'light' ? '浅色' : '暗色'
  } · ${navLayout === 'horizontal' ? '水平' : isCollapsed ? '折叠' : '垂直'}`

  const currentPageLabel = useMemo(() => resolveCurrentPageLabel(location.pathname), [location.pathname])
  const showDesktopCollapsedAnchor = !isHorizontalDesktop && !isForcedMobile && isCollapsed

  // 未登录首屏零 401 门卫：在渲染受保护子路由与运行期轮询查询前直接重定向至 /login
  if (requireAuth && !isAuthenticated) {
    if (!hydrated) return null
    return <Navigate to="/login" replace state={{ from: `${location.pathname}${location.search}` }} />
  }

  const renderSidebarNavItems = (collapsed: boolean, onSelectItem?: () => void, navLabel = '主导航') => (
    <nav aria-label={navLabel} className="flex-1 min-h-0 overflow-y-auto pt-1.5 pb-4">
      {NAV_GROUPS.map((group, groupIdx) => (
        <div key={group.id}>
          {group.label &&
            (collapsed ? (
              <div className="my-2.5 flex items-center justify-center gap-1 px-3" aria-hidden="true">
                <span className="h-px flex-1 bg-[var(--mp-hairline)]" />
                <span className="text-[11px] font-medium text-[var(--fg-muted)] leading-none">{group.label}</span>
                <span className="h-px flex-1 bg-[var(--mp-hairline)]" />
              </div>
            ) : (
              <div
                className={cn(
                  'h-[19px] px-[20px] mb-[3px] flex items-center text-[11.5px] font-semibold tracking-[0.02em] text-[var(--fg-muted)]',
                  groupIdx > 0 && 'mt-[10px]',
                )}
              >
                {group.label}
              </div>
            ))}
          <div className="space-y-0.5">
            {group.items.map(item => {
              const Icon = item.icon
              const active = isNavItemActive(item, location.pathname)
              const linkNode = (
                <Link
                  to={item.to}
                  onClick={onSelectItem}
                  title={collapsed ? item.label : undefined}
                  aria-label={collapsed ? item.label : undefined}
                  className={cn(
                    'group h-[33px] mx-[10px] px-[10px] rounded-[8px] flex items-center text-[13.5px] font-medium border transition-[background-color,color,border-color,box-shadow] duration-150',
                    collapsed && 'justify-center px-0',
                    active
                      ? 'bg-[var(--mp-nav-pill-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-nav-pill-active-border)] [box-shadow:var(--mp-nav-pill-active-shadow)]'
                      : 'border-transparent text-[var(--fg-secondary)] hover:bg-[var(--tile-bg)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  <Icon
                    className={cn(
                      'h-[17px] w-[17px] shrink-0 transition-colors',
                      !collapsed && 'mr-[10px]',
                      active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-muted)] group-hover:text-[var(--fg-secondary)]',
                    )}
                  />
                  {!collapsed && <span className="truncate">{item.label}</span>}
                </Link>
              )
              return (
                <IconTooltip key={item.to} label={item.label} side="right" enabled={collapsed}>
                  {linkNode}
                </IconTooltip>
              )
            })}
          </div>
        </div>
      ))}
    </nav>
  )

  return (
    <TooltipProvider delayDuration={200}>
    <div className={cn('min-h-dvh flex bg-[var(--bg-canvas)] text-[var(--fg-primary)]', sidebarOffsetClass)}>
      {/* 键盘无障碍 Skip-to-content 链接：Tab 聚焦立即可见，回车直达主内容区 */}
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-[var(--z-system)] focus:px-3 focus:py-2 focus:rounded-[8px] focus:bg-[var(--bg-elevated)] focus:text-[var(--fg-primary)] focus:border focus:border-[var(--accent-primary)] focus:text-xs focus:font-medium focus:[box-shadow:var(--overlay-shadow)]"
      >
        跳至主内容
      </a>

      {/* 桌面固定左侧边栏（垂直/折叠布局，自动模式 >=1280px 展示，桌面模式常驻，移动模式隐藏） */}
      {!isHorizontalDesktop && !isForcedMobile && (
        <aside
          className={cn(
            'flex-col shrink-0 bg-[var(--bg-sidebar)] border-r border-[var(--border-subtle)] transition-[width] duration-150 sticky top-0 h-dvh pt-[var(--safe-top)] pb-[var(--safe-bottom)] pl-[var(--safe-left)]',
            isForcedDesktop ? 'flex' : 'hidden xl:flex',
            isCollapsed ? 'w-[68px]' : 'w-[260px]',
          )}
        >
          {/* 顶部 56px 品牌区：居中 NeoLogoMark (28×28) + NEO */}
          <div className="h-[56px] shrink-0 flex items-center justify-center px-3">
            <Link to="/" className="inline-flex items-center justify-center gap-[9px] text-[var(--fg-primary)]">
              <NeoLogoMark
                className={cn(
                  'shrink-0 transition-[width,height]',
                  isCollapsed ? 'h-[30px] w-[30px]' : 'h-[28px] w-[28px]',
                )}
              />
              {!isCollapsed && (
                <span className="text-[15px] font-bold tracking-[0.08em] leading-none">NEO</span>
              )}
            </Link>
          </div>

          {renderSidebarNavItems(isCollapsed, undefined, '主导航')}

          {/* 底部 .nav-collapse-footer 折叠键 */}
          <div
            className={cn(
              'shrink-0 border-t border-[var(--mp-hairline)] py-2 px-3 flex items-center',
              isCollapsed ? 'justify-center' : 'justify-end',
            )}
          >
            <IconTooltip label={isCollapsed ? '展开侧边栏' : '折叠侧边栏'} side="right">
              <button
                type="button"
                onClick={toggleSidebar}
                aria-label={isCollapsed ? '展开侧边栏' : '折叠侧边栏'}
                title={isCollapsed ? '展开侧边栏' : '折叠侧边栏'}
                className="h-[30px] w-[30px] rounded-[8px] flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
              >
                {isCollapsed ? <ChevronRight className="h-4 w-4" /> : <ChevronLeft className="h-4 w-4" />}
              </button>
            </IconTooltip>
          </div>
        </aside>
      )}

      {/* 小屏/平板/强制移动模式滑出式左侧导航抽屉 */}
      {overlayNavOpen && (
        <div className={cn('fixed inset-0 z-[var(--z-drawer)]', !isForcedMobile && 'xl:hidden')}>
          <div
            className="absolute inset-0 bg-black/60"
            onClick={() => setOverlayNavOpen(false)}
            aria-hidden="true"
          />
          <aside className="relative z-10 flex flex-col w-[260px] max-w-[82vw] h-full bg-[var(--bg-sidebar)] border-r border-[var(--border-subtle)] [box-shadow:var(--overlay-shadow)] pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px))] pb-[var(--safe-bottom)] pl-[var(--safe-left)]">
            <div className="h-[56px] shrink-0 px-4 flex items-center justify-between border-b border-[var(--border-subtle)]">
              <Link
                to="/"
                onClick={() => setOverlayNavOpen(false)}
                className="inline-flex items-center gap-[9px] text-[var(--fg-primary)]"
              >
                <NeoLogoMark className="h-[28px] w-[28px]" />
                <span className="text-[15px] font-bold tracking-[0.08em] leading-none">NEO</span>
              </Link>
              <IconTooltip label="关闭导航">
                <button
                  type="button"
                  onClick={() => setOverlayNavOpen(false)}
                  title="关闭导航"
                  aria-label="关闭导航"
                  className="h-10 w-10 rounded-[8px] flex items-center justify-center text-[var(--fg-muted)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] cursor-pointer"
                >
                  <X className="h-4 w-4" />
                </button>
              </IconTooltip>
            </div>
            {renderSidebarNavItems(false, () => setOverlayNavOpen(false), '侧边导航')}
          </aside>
        </div>
      )}

      {/* 右侧主区域 */}
      <div className="flex-1 min-w-0 flex flex-col min-h-dvh">
        {/* 固定实色顶栏（零 backdrop-filter，完整延展覆盖 iOS 26 顶部安全区与 Liquid Glass 状态栏衬底，严格双轨居中对齐） */}
        <header
          className={cn(
            'sticky top-0 z-[var(--z-dropdown)] bg-[var(--bg-canvas)] border-b transition-[box-shadow,border-color] duration-150 pt-[calc(var(--safe-top)+var(--pwa-top-buffer,0px))] pl-[var(--safe-left)] pr-[var(--safe-right)]',
            scrolled
              ? 'border-[var(--border-hairline)] [box-shadow:var(--mp-navbar-scrolled-shadow)]'
              : 'border-[var(--border-subtle)]',
          )}
        >
          {/* 第一行：主顶栏 56px */}
          <div className={cn(containerTrackClass, 'relative h-[56px] flex items-center justify-between gap-2 sm:gap-3')}>
            <div className="flex items-center gap-1.5 sm:gap-2.5 min-w-0">
              {/* 移动/平板汉堡按钮（桌面强制模式隐藏，移动强制模式常显，移动端 ≥40px 触摸热区） */}
              {!isForcedDesktop && (
                <IconTooltip label="打开导航菜单">
                  <button
                    type="button"
                    onClick={() => setOverlayNavOpen(true)}
                    title="打开导航菜单"
                    aria-label="打开导航菜单"
                    className={cn(
                      'h-10 w-10 sm:h-[34px] sm:w-[34px] rounded-[8px] items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] shrink-0 cursor-pointer',
                      isForcedMobile ? 'hidden' : 'hidden lg:flex xl:hidden',
                    )}
                  >
                    <Menu className="h-[19px] w-[19px]" />
                  </button>
                </IconTooltip>
              )}

              {/* 水平导航模式时在顶栏最左展示品牌标志 */}
              {isHorizontalDesktop && (
                <Link
                  to="/"
                  className="hidden xl:inline-flex items-center gap-[9px] mr-3 text-[var(--fg-primary)] shrink-0"
                >
                  <NeoLogoMark className="h-[28px] w-[28px]" />
                  <span className="text-[15px] font-bold tracking-[0.08em] leading-none">NEO</span>
                </Link>
              )}

              {/* 桌面侧栏折叠态紧凑当前页名称锚点（移动端由页面 h1/HeaderTab 承载，避免 390px 顶栏单字截断） */}
              {showDesktopCollapsedAnchor && (
                <div
                  data-testid="navbar-current-page"
                  className={cn(
                    'items-center gap-2 min-w-0 shrink-0',
                    isForcedDesktop ? 'inline-flex' : 'hidden xl:inline-flex',
                  )}
                >
                  <span className="text-[13px] font-semibold text-[var(--fg-primary)] truncate max-w-[140px]">
                    {currentPageLabel}
                  </span>
                  <span aria-hidden="true" className="h-4 w-px bg-[var(--border-hairline)] shrink-0" />
                </div>
              )}

              {/* 原生行内凹槽搜索栏（聚焦下拉卡，含 ⌘K 直达工具） */}
              <NavbarInlineSearch onRunTool={runShortcutTool} />
            </div>

            {/* 顶栏右侧动作区：带文字标签「工具」下拉 | 实时日志 + 隐私模式 + 通知中心 + 用户头像菜单 */}
            <div className="flex items-center gap-1 sm:gap-1.5 shrink-0">
              {/* 1. 「工具」下拉与自定义固定图标（桌面端外显全部 Pin，移动端外显前 2 个 Pin + 工具扳手菜单） */}
              <ShortcutToolsMenu onRunTool={runShortcutTool} className="inline-flex" />

              {/* 快捷工具与系统状态图标组之间的 1px 竖向发丝分隔线 */}
              <span
                aria-hidden="true"
                data-testid="navbar-tools-divider"
                className="h-4 w-px bg-[var(--border-hairline)] mx-0.5 shrink-0"
              />

              {/* 2. 实时日志弹窗 */}
              <IconTooltip label="实时日志">
                <button
                  type="button"
                  onClick={() => openLogModal({ scope: 'all' })}
                  title="实时日志"
                  aria-label="打开实时日志弹窗"
                  className="relative h-10 w-10 sm:h-[34px] sm:w-[34px] rounded-[8px] inline-flex items-center justify-center text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)] transition-colors cursor-pointer"
                >
                  <ScrollText className="h-[18px] w-[18px]" />
                  {errorCount1h > 0 && (
                    <span
                      title={`${errorCount1h} 条未读日志错误`}
                      className="absolute -top-0.5 -right-0.5 min-w-[15px] h-[15px] px-1 rounded-full bg-[var(--status-err-solid)] ring-2 ring-[var(--bg-surface)] text-white text-[10px] leading-none font-semibold tabular-nums flex items-center justify-center"
                    >
                      {errorCount1h > 99 ? '99+' : errorCount1h}
                    </span>
                  )}
                </button>
              </IconTooltip>

              {/* 2.2 全局 115 上传与秒传进度胶囊（仅已认证且活跃时显现） */}
              {isAuthenticated && <TransferQueueNavbarIndicator />}

              {/* 3. 全局隐私高斯模糊开关 */}
              <IconTooltip label={privacyMode ? '关闭隐私模式' : '开启隐私模式'}>
                <button
                  type="button"
                  onClick={togglePrivacyMode}
                  aria-pressed={privacyMode}
                  title={privacyMode ? '隐私模式已开启（点击恢复清晰，悬停单条可临时查看）' : '开启隐私模式（高斯模糊敏感信息）'}
                  aria-label={privacyMode ? '关闭隐私模式' : '开启隐私模式'}
                  className={cn(
                    'relative h-10 w-10 sm:h-[34px] sm:w-[34px] rounded-[8px] inline-flex items-center justify-center transition-colors cursor-pointer',
                    privacyMode
                      ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] ring-1 ring-[color-mix(in_srgb,var(--accent-primary)_35%,transparent)]'
                      : 'text-[var(--fg-secondary)] hover:bg-[var(--tile-hover-bg)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  {privacyMode ? <EyeOff className="h-[18px] w-[18px]" /> : <Eye className="h-[18px] w-[18px]" />}
                  {privacyMode && (
                    <span
                      aria-hidden="true"
                      className="absolute right-[8px] top-[8px] sm:right-[6px] sm:top-[6px] h-[6px] w-[6px] rounded-full bg-[var(--accent-primary)] mp-dot-pulse"
                    />
                  )}
                </button>
              </IconTooltip>

              {/* 4. 通知中心 */}
              <NotificationPopover
                notifications={notifications}
                hasMore={notifyHasMore}
                loadingMore={notifyLoadingMore}
                onLoadMore={() => void loadMoreNotifications()}
                onCleared={() => {
                  setExtraNotifications([])
                  setNotifyPage(1)
                }}
              />

              {/* 5. 用户头像菜单（三组分隔：账号 / 界面外观 / 系统维护） */}
              <DropdownMenu open={userMenuOpen} onOpenChange={setUserMenuOpen}>
                <IconTooltip label="用户菜单">
                  <DropdownMenuTrigger asChild>
                    <button
                      type="button"
                      title="用户菜单"
                      aria-label="用户菜单"
                      className="ml-0.5 h-10 w-10 sm:h-[34px] sm:w-[34px] rounded-full flex items-center justify-center hover:ring-2 hover:ring-[var(--border-strong)] transition-shadow cursor-pointer"
                    >
                      {user?.avatar && !avatarFailed ? (
                        <img
                          src={user.avatar}
                          alt={user.nickname || user.name || 'admin'}
                          onError={() => setAvatarFailed(true)}
                          className="h-[32px] w-[32px] rounded-full object-cover border border-[var(--mp-hairline)] mp-privacy-media"
                        />
                      ) : (
                        <span className="h-[32px] w-[32px] rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] border border-[var(--mp-hairline)] text-xs font-semibold flex items-center justify-center mp-privacy">
                          {(user?.nickname || user?.name || 'A').slice(0, 1).toUpperCase()}
                        </span>
                      )}
                    </button>
                  </DropdownMenuTrigger>
                </IconTooltip>
                <DropdownMenuContent align="end" className="w-[244px] p-1.5">
                  {/* 顶部 40px 头像与角色 */}
                  <div className="px-2 py-2 flex items-center gap-2.5">
                    {user?.avatar && !avatarFailed ? (
                      <img
                        src={user.avatar}
                        alt={user.nickname || user.name || 'admin'}
                        onError={() => setAvatarFailed(true)}
                        className="h-[40px] w-[40px] rounded-full object-cover border border-[var(--mp-hairline)] shrink-0 mp-privacy-media"
                      />
                    ) : (
                      <span className="h-[40px] w-[40px] rounded-full bg-[var(--accent-soft)] text-[var(--accent-text)] text-sm font-semibold flex items-center justify-center shrink-0 mp-privacy">
                        {(user?.nickname || user?.name || 'A').slice(0, 1).toUpperCase()}
                      </span>
                    )}
                    <div className="min-w-0">
                      <div className="text-[13.5px] font-semibold text-[var(--fg-primary)] truncate mp-privacy">
                        {user?.nickname || user?.name || 'admin'}
                      </div>
                      <div className="text-[11.5px] text-[var(--fg-muted)]">
                        {user?.is_superuser ? '超级管理员' : '普通成员'}
                      </div>
                    </div>
                  </div>
                  <DropdownMenuSeparator />

                  {/* 分组 1：账号 */}
                  <div className="px-2 pt-1 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">账号</div>
                  <DropdownMenuItem onSelect={() => navigate('/profile')}>
                    <User className="h-4 w-4 text-[var(--fg-muted)]" />
                    个人资料
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => setSiteAuthOpen(true)}>
                    <KeyRound className="h-4 w-4 text-[var(--fg-muted)]" />
                    站点认证
                  </DropdownMenuItem>

                  <DropdownMenuSeparator />

                  {/* 分组 2：界面外观 */}
                  <div className="px-2 pt-1 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">界面外观</div>
                  <div className="px-2 py-1.5 space-y-1.5" onClick={e => e.stopPropagation()}>
                    <div className="text-[11px] font-medium text-[var(--fg-muted)]">UI 模式</div>
                    <div className="mp-tab-groove grid grid-cols-3 gap-0.5">
                      {(
                        [
                          { id: 'auto', label: '自动', icon: Monitor },
                          { id: 'desktop', label: '桌面', icon: Monitor },
                          { id: 'mobile', label: '移动', icon: Smartphone },
                        ] as const
                      ).map(mode => {
                        const active = uiMode === mode.id
                        return (
                          <button
                            key={mode.id}
                            type="button"
                            onClick={() => handleUIModeChange(mode.id)}
                            className={cn(
                              'h-[24px] rounded-[6px] text-[11.5px] transition-[background-color,color,border-color,box-shadow] cursor-pointer border',
                              active
                                ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] font-semibold border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                                : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                            )}
                          >
                            {mode.label}
                          </button>
                        )
                      })}
                    </div>
                  </div>
                  <DropdownMenuItem onSelect={() => setCustomizerOpen(true)} className="justify-between mt-0.5">
                    <span className="inline-flex items-center gap-2">
                      <Palette className="h-4 w-4 text-[var(--accent-text)]" />
                      <span>主题外观</span>
                    </span>
                    <span className="text-[11px] text-[var(--fg-muted)]">{appearanceSummary}</span>
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => setCustomCssOpen(true)}>
                    <Code2 className="h-4 w-4 text-[var(--fg-muted)]" />
                    自定义 CSS
                  </DropdownMenuItem>

                  <DropdownMenuSeparator />

                  {/* 分组 3：系统维护（重启与退出同归最后一组） */}
                  <div className="px-2 pt-1 pb-0.5 text-[11px] font-medium text-[var(--fg-muted)]">系统维护</div>
                  <DropdownMenuItem onSelect={() => navigate('/settings')}>
                    <Settings className="h-4 w-4 text-[var(--fg-muted)]" />
                    系统设定
                  </DropdownMenuItem>
                  {showSetupWizardEntry && (
                    <DropdownMenuItem onSelect={() => navigate('/setup')}>
                      <Wand2 className="h-4 w-4 text-[var(--accent-text)]" />
                      初始化向导
                    </DropdownMenuItem>
                  )}
                  <DropdownMenuItem onSelect={() => setAboutOpen(true)}>
                    <Info className="h-4 w-4 text-[var(--fg-muted)]" />
                    关于
                  </DropdownMenuItem>
                  <DropdownMenuItem danger onSelect={() => setRestartConfirmOpen(true)}>
                    <Power className="h-4 w-4" />
                    重启系统
                  </DropdownMenuItem>
                  <DropdownMenuItem danger onSelect={handleLogout}>
                    <LogOut className="h-4 w-4" />
                    退出登录
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>

          {/* 水平导航模式第二行：48px 横向分组菜单条 */}
          {isHorizontalDesktop && <HorizontalNavBar containerTrackClass={containerTrackClass} />}

          {/* 第二行动态 HeaderTab Portal 挂载槽：无内容时完全隐藏，移动端与平板窄宽支持优雅折行不裁切 */}
          <div
            id={HEADER_TAB_SLOT_ID}
            className={cn(
              containerTrackClass,
              'hidden [&[data-has-tabs=true]]:flex items-center min-h-[44px] py-1.5 sm:py-0 sm:min-h-[44px] sm:pb-[6px]',
            )}
          />
        </header>

        {/* 主内容区：与顶栏及 HeaderTab 严格同轨对齐，并保留左右横屏安全区不被 px 覆盖 */}
        <main
          id="main-content"
          tabIndex={-1}
          className={cn(
            containerTrackClass,
            'flex-1 py-5 lg:py-[22px] focus:outline-none',
            isForcedMobile
              ? 'pl-[calc(1rem+var(--safe-left))] pr-[calc(1rem+var(--safe-right))] pb-[calc(5.75rem+var(--safe-bottom))]'
              : cn(
                  'pl-[calc(1.25rem+var(--safe-left))] pr-[calc(1.25rem+var(--safe-right))] lg:pl-[calc(1.75rem+var(--safe-left))] lg:pr-[calc(1.75rem+var(--safe-right))]',
                  isForcedDesktop
                    ? 'pb-[calc(2rem+var(--safe-bottom))]'
                    : 'pb-[calc(5.75rem+var(--safe-bottom))] lg:pb-[calc(2rem+var(--safe-bottom))]',
                ),
          )}
        >
          <AppErrorBoundary resetKey={`${location.pathname}${location.search}`}>
            <div key={location.pathname} className="mp-anim-page-in">
              <Outlet />
            </div>
          </AppErrorBoundary>
        </main>
      </div>

      {/* 移动端固定底部导航栏（实色 surface 背景；桌面模式隐藏，移动模式常显） */}
      {!isForcedDesktop && (
        <nav
          aria-label="移动端主导航"
          className={cn(
            'fixed bottom-0 left-0 right-0 z-30 bg-[var(--bg-surface)] border-t border-[var(--border-subtle)] pb-[var(--safe-bottom)] pl-[var(--safe-left)] pr-[var(--safe-right)]',
            !isForcedMobile && 'lg:hidden',
          )}
        >
        <div className="max-w-[640px] mx-auto px-2 py-1.5 grid grid-cols-5 gap-1">
          {MOBILE_PRIMARY_TABS.map(tab => {
            const Icon = tab.icon
            const active = isNavItemActive(tab, location.pathname)
            return (
              <Link
                key={tab.to}
                to={tab.to}
                className={cn(
                  'h-[46px] rounded-[10px] flex flex-col items-center justify-center gap-0.5 text-[11px] border transition-colors',
                  active
                    ? 'bg-[var(--accent-soft)] border-[color-mix(in_srgb,var(--accent-primary)_18%,transparent)] text-[var(--accent-text)] font-semibold'
                    : 'border-transparent text-[var(--fg-muted)]',
                )}
              >
                <Icon className="h-[20px] w-[20px]" />
                <span>{tab.label}</span>
              </Link>
            )
          })}
          {(() => {
            const onPrimaryTab = MOBILE_PRIMARY_TABS.some(t => isNavItemActive(t, location.pathname))
            const moreActive = mobileMoreOpen || !onPrimaryTab
            return (
              <button
                type="button"
                onClick={() => setMobileMoreOpen(true)}
                className={cn(
                  'h-[46px] rounded-[10px] flex flex-col items-center justify-center gap-0.5 text-[11px] border transition-colors cursor-pointer',
                  moreActive
                    ? 'bg-[var(--accent-soft)] border-[color-mix(in_srgb,var(--accent-primary)_18%,transparent)] text-[var(--accent-text)] font-semibold'
                    : 'border-transparent text-[var(--fg-muted)]',
                )}
              >
                <Menu className="h-[20px] w-[20px]" />
                <span>更多</span>
              </button>
            )
          })()}
        </div>
      </nav>
      )}

      {/* 移动端「更多」中心（去重底部主导航，清晰分「快捷状态 / 发现与媒体 / 系统与运维 / 快捷工具」） */}
      <Drawer
        open={mobileMoreOpen}
        onOpenChange={setMobileMoreOpen}
        side="bottom"
        title="全部功能"
        description="更多页面、系统运维与快捷工具"
      >
        <div className="space-y-5 pb-[var(--safe-bottom)]">
          {/* 1. 单手快捷控制条 */}
          <div className="grid grid-cols-3 gap-2">
            <button
              type="button"
              onClick={() => {
                setMobileMoreOpen(false)
                setCustomizerOpen(true)
              }}
              className="mp-tile h-10 px-2.5 flex items-center justify-center gap-1.5 text-xs font-medium text-[var(--fg-primary)] cursor-pointer"
            >
              <Palette className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
              <span>外观主题</span>
            </button>
            <button
              type="button"
              onClick={() => togglePrivacyMode()}
              className={cn(
                'mp-tile h-10 px-2.5 flex items-center justify-center gap-1.5 text-xs font-medium cursor-pointer',
                privacyMode ? 'is-selected text-[var(--accent-text)]' : 'text-[var(--fg-primary)]',
              )}
            >
              {privacyMode ? <EyeOff className="h-4 w-4 shrink-0" /> : <Eye className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />}
              <span>{privacyMode ? '隐私已开' : '隐私模式'}</span>
            </button>
            <Link
              to="/profile"
              onClick={() => setMobileMoreOpen(false)}
              className="mp-tile h-10 px-2.5 flex items-center justify-center gap-1.5 text-xs font-medium text-[var(--fg-primary)]"
            >
              <User className="h-4 w-4 text-[var(--fg-secondary)] shrink-0" />
              <span>个人中心</span>
            </Link>
          </div>

          {/* 2. 发现与媒体（2 列带说明卡片，触控宽敞） */}
          <div>
            <div className="text-[11.5px] font-medium text-[var(--fg-muted)] mb-2">发现与媒体</div>
            <div className="grid grid-cols-2 gap-2">
              {MOBILE_MORE_MEDIA_ITEMS.map(item => {
                const Icon = item.icon
                const active = isNavItemActive(item, location.pathname)
                return (
                  <Link
                    key={item.to}
                    to={item.to}
                    onClick={() => setMobileMoreOpen(false)}
                    className={cn(
                      'mp-tile min-h-[54px] px-3 py-2.5 flex items-center gap-2.5 text-left',
                      active && 'is-selected',
                    )}
                  >
                    <span
                      className={cn(
                        'h-8 w-8 rounded-[8px] flex items-center justify-center shrink-0',
                        active
                          ? 'bg-[var(--accent-soft)] text-[var(--accent-text)]'
                          : 'bg-[var(--bg-elevated)] text-[var(--fg-secondary)]',
                      )}
                    >
                      <Icon className="h-4 w-4" />
                    </span>
                    <span className="min-w-0">
                      <span
                        className={cn(
                          'block text-[13px] font-medium leading-tight truncate',
                          active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-primary)]',
                        )}
                      >
                        {item.label}
                      </span>
                      <span className="block mt-0.5 text-[11px] text-[var(--fg-muted)] truncate">{item.desc}</span>
                    </span>
                  </Link>
                )
              })}
            </div>
          </div>

          {/* 3. 系统与运维（分组原生列表风格，一目了然） */}
          <div>
            <div className="text-[11.5px] font-medium text-[var(--fg-muted)] mb-2">系统与运维</div>
            <div className="rounded-[10px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] divide-y divide-[var(--border-subtle)] overflow-hidden">
              {MOBILE_MORE_SYSTEM_ITEMS.map(item => {
                const Icon = item.icon
                const active = isNavItemActive(item, location.pathname)
                return (
                  <Link
                    key={item.to}
                    to={item.to}
                    onClick={() => setMobileMoreOpen(false)}
                    className={cn(
                      'min-h-[44px] px-3.5 py-2.5 flex items-center justify-between gap-2 transition-colors',
                      active
                        ? 'bg-[var(--accent-soft)] text-[var(--accent-text)] font-medium'
                        : 'text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)]',
                    )}
                  >
                    <span className="inline-flex items-center gap-2.5 text-[13.5px]">
                      <Icon className={cn('h-4 w-4', active ? 'text-[var(--accent-text)]' : 'text-[var(--fg-secondary)]')} />
                      <span>{item.label}</span>
                    </span>
                    <ChevronRight className="h-4 w-4 text-[var(--fg-muted)]" />
                  </Link>
                )
              })}
            </div>
          </div>

          {/* 4. 快捷工具（2 列宽胶囊，完整显示名称不截断） */}
          <div>
            <div className="text-[11.5px] font-medium text-[var(--fg-muted)] mb-2">快捷工具</div>
            <div className="grid grid-cols-2 gap-2">
              {SHORTCUT_TOOLS.filter(t => t.id !== 'cloud').map(tool => {
                const Icon = tool.icon
                return (
                  <button
                    key={tool.id}
                    type="button"
                    onClick={() => {
                      setMobileMoreOpen(false)
                      runShortcutTool(tool)
                    }}
                    className="mp-tile min-h-[42px] px-3 py-2 flex items-center gap-2 text-[12.5px] font-medium text-[var(--fg-primary)] cursor-pointer text-left"
                  >
                    <Icon className="h-4 w-4 text-[var(--accent-text)] shrink-0" />
                    <span className="truncate">{tool.label}</span>
                  </button>
                )
              })}
            </div>
          </div>
        </div>
      </Drawer>

      {/* 右侧外观与布局抽屉（按需懒加载） */}
      {customizerOpen && (
        <Suspense fallback={null}>
          <LazyThemeCustomizer />
        </Suspense>
      )}

      {/* 顶栏快捷弹窗集合（按需懒加载） */}
      {activeShortcutModal !== null && (
        <Suspense fallback={null}>
          <LazyShortcutModalsHost
            activeModal={activeShortcutModal}
            onClose={() => setActiveShortcutModal(null)}
            onSelectModal={setActiveShortcutModal}
          />
        </Suspense>
      )}

      {/* 用户菜单衍生弹窗：关于 / 自定义 CSS / 站点认证 / 重启确认 */}
      <AboutModal open={aboutOpen} onOpenChange={setAboutOpen} />
      <CustomCssModal
        open={customCssOpen}
        value={customCss}
        onChange={setCustomCss}
        onSaved={setCustomCss}
        onOpenChange={setCustomCssOpen}
      />
      <SiteAuthQuickModal open={siteAuthOpen} onOpenChange={setSiteAuthOpen} />

      <DangerConfirmDialog
        open={restartConfirmOpen}
        onOpenChange={setRestartConfirmOpen}
        title="确认重启系统？"
        description="将向服务进程发送重启指令。"
        impacts={['正在执行的下载查询、整理与媒体刷新会短暂中断', '重启完成前 Web 控制台暂不可操作']}
        confirmText="确认重启"
        loading={restartMut.isPending}
        onConfirm={() => restartMut.mutate()}
      />

      {/* 服务重启等待恢复全屏遮罩 */}
      {restartingOverlay && (
        <div
          role="alertdialog"
          aria-live="assertive"
          className="fixed inset-0 z-[var(--z-system)] bg-[var(--overlay-scrim)] flex items-center justify-center p-4"
        >
          <div className="w-full max-w-xs rounded-[14px] bg-[var(--bg-surface)] border border-[var(--border-strong)] [box-shadow:var(--overlay-shadow)] p-6 text-center space-y-3">
            <Loader2 className="h-7 w-7 animate-spin text-[var(--accent-text)] mx-auto" />
            <div className="text-[14px] font-semibold text-[var(--fg-primary)]">系统重启中</div>
            <p className="text-xs text-[var(--fg-muted)]">正在轮询服务健康探针，恢复后自动重新加载...</p>
            <Button size="xs" variant="ghost" onClick={() => window.location.reload()}>
              <RefreshCw className="h-3 w-3" />
              手动刷新
            </Button>
          </div>
        </div>
      )}

      {/* 全局 13 域结构化日志弹窗（按需懒加载） */}
      {logModalOpen && (
        <Suspense fallback={null}>
          <LazyLogModal />
        </Suspense>
      )}
    </div>
    </TooltipProvider>
  )
}
