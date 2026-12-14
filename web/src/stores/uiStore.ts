import { create } from 'zustand'
import { createJSONStorage, persist, type StateStorage } from 'zustand/middleware'

const safeLocalStorage: StateStorage = {
  getItem: name => {
    try {
      if (typeof window !== 'undefined' && typeof window.localStorage?.getItem === 'function') {
        return window.localStorage.getItem(name)
      }
    } catch {
      // ignore
    }
    return null
  },
  setItem: (name, value) => {
    try {
      if (typeof window !== 'undefined' && typeof window.localStorage?.setItem === 'function') {
        window.localStorage.setItem(name, value)
      }
    } catch {
      // ignore
    }
  },
  removeItem: name => {
    try {
      if (typeof window !== 'undefined' && typeof window.localStorage?.removeItem === 'function') {
        window.localStorage.removeItem(name)
      }
    } catch {
      // ignore
    }
  },
}

export type ThemeMode = 'dark' | 'light'
export type ThemePreference = 'dark' | 'light' | 'system'
export type NavLayoutMode = 'vertical' | 'collapsed' | 'horizontal'
export type DensityMode = 'default' | 'compact'
export type ContentWidthMode = 'standard' | 'wide' | 'full'

// 1:1 复刻旧版 ThemeCustomizer 的 12 色强调色预设（持久化/单测保留 #8B7CF6，渲染时映射为达标对比度色阶）
export const DEFAULT_DARK_ACCENT = '#8B7CF6'
export const DEFAULT_LIGHT_ACCENT = '#6450C8'
const RESOLVED_DARK_ACCENT = '#6C5AE0'

export const ACCENT_PRESETS: Array<{ hex: string; name: string }> = [
  { hex: '#8B7CF6', name: '鸢尾紫（默认）' },
  { hex: '#3F51B5', name: '靛蓝' },
  { hex: '#1976D2', name: '钴蓝' },
  { hex: '#00BCD4', name: '青蓝' },
  { hex: '#009688', name: '松石绿' },
  { hex: '#3FB984', name: '翡翠绿' },
  { hex: '#E5A93B', name: '琥珀金' },
  { hex: '#FF9800', name: '落日橙' },
  { hex: '#F46868', name: '珊瑚红' },
  { hex: '#E91E63', name: '洋红' },
  { hex: '#58A6FF', name: '天穹蓝' },
  { hex: '#607D8B', name: '蓝灰' },
]

export type BentoWidgetId =
  | 'storage'
  | 'cloud115'
  | 'mediaStatistic'
  | 'mediaRecommend'
  | 'recentImports'
  | 'airingToday'
  | 'speed'
  | 'scheduler'
  | 'neowarp'
  | 'weeklyOverview'
  | 'cpu'
  | 'memory'
  | 'network'
  | 'library'
  | 'playing'
  | 'latest'
  | 'quickActions'
  | 'systemInfo'
  | 'downloader'
  | 'recent'
  | 'pending_actions'

export interface BentoWidgetPref {
  id: BentoWidgetId
  label: string
  visible: boolean
}

// 默认首屏收敛为 6 张高信噪比核心卡（4+8 / 4+8 / 6+6 严密对齐 12 列网格），其余卡片在编辑模式或预设中一键加入
export const DEFAULT_BENTO_WIDGETS: BentoWidgetPref[] = [
  { id: 'storage', label: '存储空间', visible: true },
  { id: 'mediaStatistic', label: '媒体统计', visible: true },
  { id: 'cloud115', label: '115 网盘', visible: true },
  { id: 'neowarp', label: '302 直链反代', visible: true },
  { id: 'recentImports', label: '整理入库记录', visible: true },
  { id: 'airingToday', label: '今日播出 / 追更', visible: true },
  { id: 'scheduler', label: '后台任务', visible: false },
  { id: 'speed', label: '实时速率', visible: false },
  { id: 'mediaRecommend', label: '推荐媒体', visible: false },
  { id: 'library', label: '媒体库', visible: false },
  { id: 'latest', label: '媒体库最近新增', visible: false },
  { id: 'playing', label: '继续观看', visible: false },
  { id: 'weeklyOverview', label: '近 7 天入库', visible: false },
  { id: 'cpu', label: 'CPU 占用', visible: false },
  { id: 'memory', label: '内存占用', visible: false },
  { id: 'network', label: '网络流量', visible: false },
  { id: 'quickActions', label: '快捷工具', visible: false },
  { id: 'systemInfo', label: '系统信息', visible: false },
]

export const DEFAULT_PINNED_SHORTCUT_TOOLS: string[] = ['recognize', 'words', 'ruletest']

export interface LogModalState {
  open: boolean
  scope: string
  traceId?: string
  search?: string
}

interface UIState {
  theme: ThemeMode
  themePreference: ThemePreference
  accentColor: string
  navLayout: NavLayoutMode
  density: DensityMode
  contentWidth: ContentWidthMode
  sidebarCollapsed: boolean
  privacyMode: boolean
  customizerOpen: boolean
  mobileMoreOpen: boolean
  logModal: LogModalState
  bentoWidgets: BentoWidgetPref[]
  pinnedShortcutTools: string[]

  setTheme: (theme: ThemeMode) => void
  setThemePreference: (pref: ThemePreference) => void
  toggleTheme: () => void
  setAccentColor: (hex: string) => void
  setNavLayout: (layout: NavLayoutMode) => void
  setDensity: (density: DensityMode) => void
  setContentWidth: (width: ContentWidthMode) => void
  toggleSidebar: () => void
  setSidebarCollapsed: (v: boolean) => void
  setPrivacyMode: (v: boolean) => void
  togglePrivacyMode: () => void
  setCustomizerOpen: (v: boolean) => void
  setMobileMoreOpen: (v: boolean) => void
  resetAppearance: () => void
  openLogModal: (opts?: Partial<Omit<LogModalState, 'open'>>) => void
  closeLogModal: () => void
  toggleBentoWidget: (id: BentoWidgetId) => void
  setBentoWidgetsVisible: (visibleIds: BentoWidgetId[]) => void
  moveBentoWidget: (id: BentoWidgetId, dir: 'up' | 'down') => void
  resetBentoWidgets: () => void
  togglePinnedShortcutTool: (id: string) => void
  setPinnedShortcutTools: (ids: string[]) => void
  resetPinnedShortcutTools: () => void
}

function resolveSystemTheme(): ThemeMode {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return 'dark'
  return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
}

function hexToRgb(hex: string): [number, number, number] | null {
  const clean = hex.replace('#', '')
  if (!/^[0-9a-fA-F]{6}$/.test(clean)) return null
  return [
    parseInt(clean.slice(0, 2), 16),
    parseInt(clean.slice(2, 4), 16),
    parseInt(clean.slice(4, 6), 16),
  ]
}

function rgbToHex(r: number, g: number, b: number): string {
  const toByte = (v: number) => Math.max(0, Math.min(255, Math.round(v))).toString(16).padStart(2, '0')
  return `#${toByte(r)}${toByte(g)}${toByte(b)}`.toUpperCase()
}

function rgbToHsl(r: number, g: number, b: number): [number, number, number] {
  const rn = r / 255
  const gn = g / 255
  const bn = b / 255
  const max = Math.max(rn, gn, bn)
  const min = Math.min(rn, gn, bn)
  const l = (max + min) / 2
  const d = max - min
  if (d === 0) return [0, 0, l]
  const s = l > 0.5 ? d / (2 - max - min) : d / (max + min)
  let h = 0
  if (max === rn) {
    h = ((gn - bn) / d + (gn < bn ? 6 : 0)) / 6
  } else if (max === gn) {
    h = ((bn - rn) / d + 2) / 6
  } else {
    h = ((rn - gn) / d + 4) / 6
  }
  return [h * 360, s, l]
}

function hslToHex(h: number, s: number, l: number): string {
  const hn = (((h % 360) + 360) % 360) / 360
  const sn = Math.max(0, Math.min(1, s))
  const ln = Math.max(0, Math.min(1, l))
  if (sn === 0) {
    const v = ln * 255
    return rgbToHex(v, v, v)
  }
  const q = ln < 0.5 ? ln * (1 + sn) : ln + sn - ln * sn
  const p = 2 * ln - q
  const hue2rgb = (t: number) => {
    let tt = t
    if (tt < 0) tt += 1
    if (tt > 1) tt -= 1
    if (tt < 1 / 6) return p + (q - p) * 6 * tt
    if (tt < 1 / 2) return q
    if (tt < 2 / 3) return p + (q - p) * (2 / 3 - tt) * 6
    return p
  }
  return rgbToHex(hue2rgb(hn + 1 / 3) * 255, hue2rgb(hn) * 255, hue2rgb(hn - 1 / 3) * 255)
}

function relativeLuminance(hex: string): number {
  const rgb = hexToRgb(hex)
  if (!rgb) return 0.2
  const toLinear = (v: number) => (v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4))
  const r = toLinear(rgb[0] / 255)
  const g = toLinear(rgb[1] / 255)
  const b = toLinear(rgb[2] / 255)
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrastRatio(lumA: number, lumB: number): number {
  return (Math.max(lumA, lumB) + 0.05) / (Math.min(lumA, lumB) + 0.05)
}

const DARK_SURFACE_LUM = relativeLuminance('#181A20')
// 以亮色微灰素纸底 #F7F8FA 为最严苛基准：在此处满足 ≥4.5:1 时，在 #FFFFFF 上必然更高
const LIGHT_SURFACE_LUM = relativeLuminance('#F7F8FA')
const MIN_ACCENT_TEXT_CONTRAST = 4.5

/**
 * 基于相对亮度与 HSL 亮度二分派生可读的 `--accent-text`：
 * 暗色下自动提亮保证在 `#181A20` 炭底对比度 ≥ 4.5:1；亮色下自动压深保证在 `#FFFFFF`/`#F7F8FA` 素纸底对比度 ≥ 4.5:1。
 */
export function deriveAccentTextColor(hex: string, resolvedTheme: ThemeMode): string {
  const rgb = hexToRgb(hex)
  if (!rgb) return resolvedTheme === 'light' ? '#5B47C2' : '#A78BFA'

  const normalized = rgbToHex(rgb[0], rgb[1], rgb[2])
  const bgLum = resolvedTheme === 'light' ? LIGHT_SURFACE_LUM : DARK_SURFACE_LUM
  if (contrastRatio(relativeLuminance(normalized), bgLum) >= MIN_ACCENT_TEXT_CONTRAST) {
    return normalized
  }

  const [h, s, l] = rgbToHsl(rgb[0], rgb[1], rgb[2])
  if (resolvedTheme === 'dark') {
    let low = l
    let high = 1
    let best = '#FFFFFF'
    for (let i = 0; i < 24; i++) {
      const mid = (low + high) / 2
      const candidate = hslToHex(h, s, mid)
      if (contrastRatio(relativeLuminance(candidate), bgLum) >= MIN_ACCENT_TEXT_CONTRAST) {
        best = candidate
        high = mid
      } else {
        low = mid
      }
    }
    return best
  }

  let low = 0
  let high = l
  let best = '#181A22'
  for (let i = 0; i < 24; i++) {
    const mid = (low + high) / 2
    const candidate = hslToHex(h, s, mid)
    if (contrastRatio(relativeLuminance(candidate), bgLum) >= MIN_ACCENT_TEXT_CONTRAST) {
      best = candidate
      low = mid
    } else {
      high = mid
    }
  }
  return best
}

export function applyAccentToDocument(hex: string, resolvedTheme: ThemeMode) {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  const isDefaultIris = hex.toUpperCase() === DEFAULT_DARK_ACCENT.toUpperCase()
  const effectiveHex = isDefaultIris
    ? resolvedTheme === 'light'
      ? DEFAULT_LIGHT_ACCENT
      : RESOLVED_DARK_ACCENT
    : hex
  const bgLum = relativeLuminance(effectiveHex)
  const whiteContrast = contrastRatio(bgLum, 1)
  const darkContrast = contrastRatio(bgLum, relativeLuminance('#181A22'))
  root.style.setProperty('--accent-primary', effectiveHex)
  root.style.setProperty('--accent-fg', whiteContrast >= 4.5 || whiteContrast >= darkContrast ? '#FFFFFF' : '#181A22')
  if (isDefaultIris) {
    // 切回默认鸢尾紫时清理内联覆盖，还原 CSS token 中的双主题 --accent-text 默认值
    root.style.removeProperty('--accent-text')
  } else {
    root.style.setProperty('--accent-text', deriveAccentTextColor(effectiveHex, resolvedTheme))
  }
}

export function applyThemeToDocument(theme: ThemeMode, accentColor?: string) {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  root.classList.remove('dark', 'light')
  root.classList.add(theme)
  root.dataset.theme = theme
  const bg = theme === 'dark' ? '#131418' : '#ECEEF4'
  root.style.backgroundColor = bg
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) {
    meta.setAttribute('content', bg)
  }
  if (accentColor) {
    applyAccentToDocument(accentColor, theme)
  }
  try {
    localStorage.setItem('mp-neo-theme', theme)
  } catch {
    // ignore storage errors
  }
}

export function applyDensityToDocument(density: DensityMode) {
  if (typeof document === 'undefined') return
  document.documentElement.dataset.density = density
}

export function applyContentWidthToDocument(contentWidth: ContentWidthMode) {
  if (typeof document === 'undefined') return
  document.documentElement.dataset.contentWidth = contentWidth
}

export function applyPrivacyModeToDocument(enabled: boolean) {
  if (typeof document === 'undefined') return
  if (enabled) {
    document.documentElement.dataset.privacy = 'true'
  } else {
    delete document.documentElement.dataset.privacy
  }
}

export const useUIStore = create<UIState>()(
  persist(
    (set, get) => ({
      theme: 'dark',
      themePreference: 'dark',
      accentColor: DEFAULT_DARK_ACCENT,
      navLayout: 'vertical',
      density: 'default',
      contentWidth: 'standard',
      sidebarCollapsed: false,
      privacyMode: false,
      customizerOpen: false,
      mobileMoreOpen: false,
      logModal: { open: false, scope: 'all' },
      bentoWidgets: DEFAULT_BENTO_WIDGETS,
      pinnedShortcutTools: DEFAULT_PINNED_SHORTCUT_TOOLS,

      setTheme: theme => {
        applyThemeToDocument(theme, get().accentColor)
        set({ theme, themePreference: theme })
      },
      setThemePreference: pref => {
        const resolved = pref === 'system' ? resolveSystemTheme() : pref
        applyThemeToDocument(resolved, get().accentColor)
        set({ themePreference: pref, theme: resolved })
      },
      toggleTheme: () => {
        const next: ThemeMode = get().theme === 'dark' ? 'light' : 'dark'
        applyThemeToDocument(next, get().accentColor)
        set({ theme: next, themePreference: next })
      },
      setAccentColor: hex => {
        const normalized = /^#[0-9a-fA-F]{6}$/.test(hex) ? hex.toUpperCase() : DEFAULT_DARK_ACCENT
        applyAccentToDocument(normalized, get().theme)
        set({ accentColor: normalized })
      },
      setNavLayout: navLayout => {
        set({
          navLayout,
          sidebarCollapsed: navLayout === 'collapsed',
        })
      },
      setDensity: density => {
        applyDensityToDocument(density)
        set({ density })
      },
      setContentWidth: contentWidth => {
        applyContentWidthToDocument(contentWidth)
        set({ contentWidth })
      },
      toggleSidebar: () =>
        set(s => {
          const nextCollapsed = !s.sidebarCollapsed
          return {
            sidebarCollapsed: nextCollapsed,
            navLayout: s.navLayout === 'horizontal' ? 'horizontal' : nextCollapsed ? 'collapsed' : 'vertical',
          }
        }),
      setSidebarCollapsed: sidebarCollapsed =>
        set(s => ({
          sidebarCollapsed,
          navLayout: s.navLayout === 'horizontal' ? 'horizontal' : sidebarCollapsed ? 'collapsed' : 'vertical',
        })),
      setPrivacyMode: privacyMode => {
        applyPrivacyModeToDocument(privacyMode)
        set({ privacyMode })
      },
      togglePrivacyMode: () => {
        const next = !get().privacyMode
        applyPrivacyModeToDocument(next)
        set({ privacyMode: next })
      },
      setCustomizerOpen: customizerOpen => set({ customizerOpen }),
      setMobileMoreOpen: mobileMoreOpen => set({ mobileMoreOpen }),
      resetAppearance: () => {
        applyThemeToDocument('dark', DEFAULT_DARK_ACCENT)
        applyContentWidthToDocument('standard')
        set({
          theme: 'dark',
          themePreference: 'dark',
          accentColor: DEFAULT_DARK_ACCENT,
          navLayout: 'vertical',
          sidebarCollapsed: false,
          contentWidth: 'standard',
        })
      },

      openLogModal: opts =>
        set({
          logModal: {
            open: true,
            scope: opts?.scope || 'all',
            traceId: opts?.traceId,
            search: opts?.search,
          },
        }),
      closeLogModal: () => set(s => ({ logModal: { ...s.logModal, open: false } })),

      toggleBentoWidget: id =>
        set(s => ({
          bentoWidgets: s.bentoWidgets.map(w => (w.id === id ? { ...w, visible: !w.visible } : w)),
        })),
      setBentoWidgetsVisible: visibleIds =>
        set(s => {
          const vis = new Set(visibleIds)
          return {
            bentoWidgets: s.bentoWidgets.map(w => ({ ...w, visible: vis.has(w.id) })),
          }
        }),
      moveBentoWidget: (id, dir) =>
        set(s => {
          const idx = s.bentoWidgets.findIndex(w => w.id === id)
          if (idx < 0) return s
          const target = dir === 'up' ? idx - 1 : idx + 1
          if (target < 0 || target >= s.bentoWidgets.length) return s
          const next = [...s.bentoWidgets]
          ;[next[idx], next[target]] = [next[target], next[idx]]
          return { bentoWidgets: next }
        }),
      resetBentoWidgets: () => set({ bentoWidgets: DEFAULT_BENTO_WIDGETS }),
      togglePinnedShortcutTool: id =>
        set(s => {
          const exists = s.pinnedShortcutTools.includes(id)
          const next = exists
            ? s.pinnedShortcutTools.filter(item => item !== id)
            : [...s.pinnedShortcutTools, id]
          return { pinnedShortcutTools: next }
        }),
      setPinnedShortcutTools: ids => set({ pinnedShortcutTools: ids }),
      resetPinnedShortcutTools: () => set({ pinnedShortcutTools: DEFAULT_PINNED_SHORTCUT_TOOLS }),
    }),
    {
      name: 'mp-neo-ui',
      storage: createJSONStorage(() => safeLocalStorage),
      partialize: state => ({
        theme: state.theme,
        themePreference: state.themePreference,
        accentColor: state.accentColor,
        navLayout: state.navLayout,
        density: state.density,
        contentWidth: state.contentWidth,
        sidebarCollapsed: state.sidebarCollapsed,
        privacyMode: state.privacyMode,
        bentoWidgets: state.bentoWidgets,
        pinnedShortcutTools: state.pinnedShortcutTools,
      }),
      onRehydrateStorage: () => state => {
        if (state) {
          const resolved = state.themePreference === 'system' ? resolveSystemTheme() : state.theme || 'dark'
          applyThemeToDocument(resolved, state.accentColor || DEFAULT_DARK_ACCENT)
          applyDensityToDocument(state.density || 'default')
          applyContentWidthToDocument(state.contentWidth || 'standard')
          applyPrivacyModeToDocument(Boolean(state.privacyMode))
          // 合并新增默认仪表盘组件，避免旧版 localStorage 丢失新卡片
          if (Array.isArray(state.bentoWidgets)) {
            const existing = new Set(state.bentoWidgets.map(w => w.id))
            const validIds = new Set(DEFAULT_BENTO_WIDGETS.map(w => w.id))
            const cleaned = state.bentoWidgets.filter(w => validIds.has(w.id))
            for (const def of DEFAULT_BENTO_WIDGETS) {
              if (!existing.has(def.id)) cleaned.push(def)
            }
            if (cleaned.length !== state.bentoWidgets.length) {
              state.bentoWidgets = cleaned
            }
          }
        }
      },
    },
  ),
)
