import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  MoreHorizontal,
  Puzzle,
  RefreshCw,
  RotateCcw,
  ScrollText,
  User,
} from 'lucide-react'
import {
  Button,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  EmptyState,
  ProgressiveGrid,
  SearchInput,
  Skeleton,
  Switch,
  cn,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { PluginInfo } from '@/lib/api/types'
import { useUIStore } from '@/stores/uiStore'

const ICON_TONE_PALETTE = [
  'bg-sky-500/12 text-sky-400',
  'bg-emerald-500/12 text-emerald-400',
  'bg-violet-500/12 text-violet-400',
  'bg-amber-500/12 text-amber-400',
  'bg-rose-500/12 text-rose-400',
  'bg-cyan-500/12 text-cyan-400',
]

function hashString(input: string): number {
  let h = 2166136261
  for (let i = 0; i < input.length; i += 1) {
    h ^= input.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return Math.abs(h)
}

function getPluginHealthMeta(plugin: PluginInfo): {
  dotClass: string
  statusText: string
  textClass: string
} {
  if (plugin.health === 'circuit_open') {
    return { dotClass: 'bg-[var(--status-err)] mp-dot-pulse', statusText: '已熔断', textClass: 'text-[var(--status-err)]' }
  }
  if (plugin.health === 'degraded') {
    return { dotClass: 'bg-[var(--status-warn)]', statusText: '降级', textClass: 'text-[var(--status-warn)]' }
  }
  if (plugin.state) {
    return { dotClass: 'bg-[var(--status-ok)]', statusText: '运行中', textClass: 'text-[var(--status-ok)]' }
  }
  return { dotClass: 'bg-[var(--fg-muted)]', statusText: '已停用', textClass: 'text-[var(--fg-muted)]' }
}

function resolvePluginIconUrl(id: string, rawIcon?: string): string {
  const trimmed = (rawIcon || '').trim()
  if (trimmed.startsWith('http://') || trimmed.startsWith('https://') || trimmed.startsWith('data:')) {
    return trimmed
  }
  if (trimmed && !trimmed.includes('..')) {
    return `/api/v1/plugin/assets/${encodeURIComponent(id)}/${trimmed.replace(/^\/+/, '')}`
  }
  return `/api/v1/plugin/assets/${encodeURIComponent(id)}/icon.png`
}

function PluginIcon({ id, name, icon }: { id: string; name?: string; icon?: string }) {
  const [imgFailed, setImgFailed] = useState(false)
  const src = useMemo(() => resolvePluginIconUrl(id, icon), [id, icon])

  useEffect(() => {
    setImgFailed(false)
  }, [src])

  const displayName = (name || id).trim()
  const initial = displayName.slice(0, 2).toUpperCase()
  const toneClass = ICON_TONE_PALETTE[hashString(id) % ICON_TONE_PALETTE.length]

  if (!imgFailed && src) {
    return (
      <div className="h-10 w-10 rounded-[10px] bg-[var(--surface-recessed)] p-1.5 flex items-center justify-center shrink-0 overflow-hidden">
        <img
          src={src}
          alt={displayName}
          loading="lazy"
          onError={() => setImgFailed(true)}
          className="h-full w-full object-contain rounded-[5px]"
        />
      </div>
    )
  }

  return (
    <div
      className={cn(
        'h-10 w-10 rounded-[10px] flex items-center justify-center shrink-0 select-none font-semibold text-xs tracking-tight',
        toneClass,
      )}
    >
      {initial}
    </div>
  )
}

export default function PluginsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const openLogModal = useUIStore(s => s.openLogModal)

  const [search, setSearch] = useState('')
  const [stateFilter, setStateFilter] = useState<'all' | 'enabled' | 'disabled'>('all')
  const [togglingId, setTogglingId] = useState<string | null>(null)

  const listQ = useQuery({
    queryKey: ['plugin', 'installed'],
    queryFn: async () => {
      const res = await api.get<PluginInfo[]>('plugin/installed')
      return Array.isArray(res) ? res : []
    },
  })

  const reloadMut = useMutation({
    mutationFn: (id: string) => api.get(`plugin/reload/${encodeURIComponent(id)}`),
    onSuccess: (_, id) => {
      toast.success(`已重载 ${id}`)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重载失败'),
  })

  const toggleMut = useMutation({
    mutationFn: async (plugin: PluginInfo) => {
      setTogglingId(plugin.id)
      return api.post(`plugin/${encodeURIComponent(plugin.id)}/${plugin.state ? 'stop' : 'start'}`).catch(() =>
        api.put(`plugin/${encodeURIComponent(plugin.id)}`, { state: !plugin.state }),
      )
    },
    onSuccess: (_, plugin) => {
      toast.success(plugin.state ? `已停用 ${plugin.plugin_name || plugin.id}` : `已启用 ${plugin.plugin_name || plugin.id}`)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '切换状态失败'),
    onSettled: () => setTogglingId(null),
  })

  const resetMut = useMutation({
    mutationFn: (id: string) => api.post(`plugin/${encodeURIComponent(id)}/reset`),
    onSuccess: (_, id) => {
      toast.success(`已重置 ${id}`)
      void queryClient.invalidateQueries({ queryKey: ['plugin'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '重置失败'),
  })

  const plugins = listQ.data || []
  const enabledCount = useMemo(() => plugins.filter(p => p.state).length, [plugins])

  const filteredPlugins = useMemo(() => {
    const q = search.trim().toLowerCase()
    return plugins.filter(p => {
      if (stateFilter === 'enabled' && !p.state) return false
      if (stateFilter === 'disabled' && p.state) return false
      if (!q) return true
      return `${p.plugin_name || ''} ${p.id} ${p.plugin_desc || ''} ${p.plugin_author || ''}`.toLowerCase().includes(q)
    })
  }, [plugins, search, stateFilter])

  return (
    <div className="space-y-4">
      {/* 单行极简顶栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5 min-w-0">
          <h1 className="text-[19px] font-semibold tracking-[-0.02em] text-[var(--fg-primary)]">插件</h1>
          {plugins.length > 0 && (
            <span className="h-5 px-2 rounded-full bg-[var(--tile-bg)] text-[11px] font-mono tabular-nums text-[var(--fg-secondary)] inline-flex items-center">
              {enabledCount}/{plugins.length} 运行中
            </span>
          )}
        </div>

        <div className="flex items-center gap-2 flex-wrap">
          {plugins.length > 0 && (
            <div className="mp-tab-groove inline-flex items-center gap-0.5">
              {(
                [
                  { id: 'all', label: '全部' },
                  { id: 'enabled', label: '运行中' },
                  { id: 'disabled', label: '已停用' },
                ] as const
              ).map(item => (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setStateFilter(item.id)}
                  className={cn(
                    'h-[26px] px-2.5 rounded-[6px] text-xs font-medium transition-all cursor-pointer border',
                    stateFilter === item.id
                      ? 'bg-[var(--mp-tab-active-bg)] text-[var(--fg-primary)] border-[var(--mp-tab-active-border)] [box-shadow:var(--mp-tab-active-shadow)]'
                      : 'border-transparent text-[var(--fg-secondary)] hover:text-[var(--fg-primary)]',
                  )}
                >
                  {item.label}
                </button>
              ))}
            </div>
          )}

          {plugins.length > 2 && (
            <SearchInput
              size="sm"
              value={search}
              onValueChange={setSearch}
              placeholder="搜索插件..."
              className="w-44 sm:w-52"
            />
          )}

          <Button
            size="icon"
            variant="secondary"
            onClick={() => void listQ.refetch()}
            title="刷新插件列表"
          >
            <RefreshCw className={cn('h-3.5 w-3.5', listQ.isFetching && 'animate-spin')} />
          </Button>
        </div>
      </div>

      {/* 插件网格 */}
      {listQ.isLoading ? (
        <ProgressiveGrid minItemWidth={300} gap={14}>
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-[132px] w-full rounded-xl" />
          ))}
        </ProgressiveGrid>
      ) : filteredPlugins.length === 0 ? (
        <div className="mp-card">
          <EmptyState
            icon={<Puzzle className="h-8 w-8" />}
            title={plugins.length === 0 ? '暂无已安装插件' : '没有匹配的插件'}
            description={plugins.length === 0 ? '将外置插件放入配置目录 plugins 文件夹后刷新即可加载' : undefined}
          />
        </div>
      ) : (
        <ProgressiveGrid minItemWidth={300} gap={14}>
          {filteredPlugins.map(plugin => {
            const health = getPluginHealthMeta(plugin)
            const detailPath = `/plugins/${encodeURIComponent(plugin.id)}`
            const displayName = plugin.plugin_name || plugin.id

            return (
              <div
                key={plugin.id}
                role="button"
                tabIndex={0}
                onClick={() => navigate(detailPath)}
                onKeyDown={e => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault()
                    navigate(detailPath)
                  }
                }}
                className={cn(
                  'group mp-card mp-hover-lift p-4 flex flex-col justify-between gap-3.5 cursor-pointer transition-all',
                  !plugin.state && 'opacity-75 hover:opacity-100',
                )}
              >
                {/* 头部：图标 + 名称/版本 + 启停开关 & 更多 */}
                <div className="flex items-start justify-between gap-3">
                  <div className="flex items-center gap-3 min-w-0">
                    <PluginIcon
                      id={plugin.id}
                      name={displayName}
                      icon={(plugin as PluginInfo & { plugin_icon?: string }).plugin_icon}
                    />
                    <div className="min-w-0">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <h3 className="text-[14.5px] font-semibold text-[var(--fg-primary)] truncate leading-snug">
                          {displayName}
                        </h3>
                        {plugin.plugin_version && (
                          <span className="text-[11px] font-mono tabular-nums text-[var(--fg-muted)] shrink-0">
                            v{plugin.plugin_version}
                          </span>
                        )}
                      </div>
                      <div className="mt-0.5 flex items-center gap-1.5 text-[11.5px]">
                        <span className={cn('h-1.5 w-1.5 rounded-full shrink-0', health.dotClass)} />
                        <span className={cn('font-medium', health.textClass)}>{health.statusText}</span>
                        {plugin.plugin_author && (
                          <>
                            <span className="text-[var(--border-strong)]">·</span>
                            <span className="inline-flex items-center gap-1 text-[var(--fg-muted)] truncate">
                              <User className="h-3 w-3 shrink-0" />
                              <span className="truncate">{plugin.plugin_author}</span>
                            </span>
                          </>
                        )}
                      </div>
                    </div>
                  </div>

                  <div
                    className="flex items-center gap-1.5 shrink-0 pt-0.5"
                    onClick={e => e.stopPropagation()}
                    onKeyDown={e => e.stopPropagation()}
                  >
                    <Switch
                      aria-label={`切换 ${displayName} 启用状态`}
                      checked={Boolean(plugin.state)}
                      disabled={togglingId === plugin.id}
                      onCheckedChange={() => toggleMut.mutate(plugin)}
                    />
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <button
                          type="button"
                          aria-label={`${displayName} 更多操作`}
                          className="h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] transition-colors cursor-pointer"
                        >
                          <MoreHorizontal className="h-4 w-4" />
                        </button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem onSelect={() => reloadMut.mutate(plugin.id)}>
                          <RefreshCw className="h-3.5 w-3.5" />
                          热重载
                        </DropdownMenuItem>
                        <DropdownMenuItem onSelect={() => openLogModal({ scope: `plugin:${plugin.id}` })}>
                          <ScrollText className="h-3.5 w-3.5" />
                          查看日志
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem danger onSelect={() => resetMut.mutate(plugin.id)}>
                          <RotateCcw className="h-3.5 w-3.5" />
                          重置状态
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>
                </div>

                {/* 简介与进入引导 */}
                <div className="flex items-end justify-between gap-3">
                  <p className="text-xs text-[var(--fg-secondary)] leading-[1.55] line-clamp-2 flex-1 min-w-0">
                    {plugin.plugin_desc || '点击进入插件面板与设置'}
                  </p>
                  <span className="inline-flex items-center gap-0.5 text-[11.5px] font-medium text-[var(--fg-muted)] group-hover:text-[var(--accent-primary)] transition-colors shrink-0">
                    进入
                    <ArrowRight className="h-3.5 w-3.5 transition-transform duration-150 group-hover:translate-x-0.5" />
                  </span>
                </div>
              </div>
            )
          })}
        </ProgressiveGrid>
      )}
    </div>
  )
}
