import { useMemo, useState } from 'react'
import {
  Activity,
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  Edit3,
  ExternalLink,
  Filter,
  Gauge,
  Globe,
  RefreshCw,
  RotateCcw,
  Rss,
  Trash2,
} from 'lucide-react'
import { Badge, Button, Checkbox, cn, formatBytes } from '@/design-system'
import type { SiteItem, SiteStatisticItem, SiteUserDataItem } from '@/lib/api/types'
import {
  SiteFavicon,
  formatRatio,
  formatSiteLatency,
  getConnectionStatus,
  getConnectionStatusLabel,
} from './siteHelpers'

type SortKey = 'pri' | 'name' | 'latency' | 'upload' | 'download' | 'ratio' | 'seeding'

export interface SiteTableViewProps {
  sites: SiteItem[]
  statMap: Map<string, SiteStatisticItem>
  userDataMap: Map<string, SiteUserDataItem>
  selectedIds: Set<number>
  testingId: number | null
  syncingId: number | null
  resettingCircuitDomain?: string | null
  onToggleSelect: (id: number) => void
  onToggleSelectAll: () => void
  onOpenResource: (site: SiteItem) => void
  onTest: (site: SiteItem) => void
  onSync: (site: SiteItem) => void
  onEdit: (site: SiteItem) => void
  onDelete: (site: SiteItem) => void
  onResetCircuit?: (site: SiteItem) => void
}

/**
 * 站点紧凑表格视图：专为 25+ 站点一屏巡检健康态、延迟、上传/下载/分享率/做种与批量测活设计。
 */
export function SiteTableView({
  sites,
  statMap,
  userDataMap,
  selectedIds,
  testingId,
  syncingId,
  resettingCircuitDomain,
  onToggleSelect,
  onToggleSelectAll,
  onOpenResource,
  onTest,
  onSync,
  onEdit,
  onDelete,
  onResetCircuit,
}: SiteTableViewProps) {
  const [sortKey, setSortKey] = useState<SortKey>('pri')
  const [sortDir, setSortDir] = useState<'asc' | 'desc'>('asc')

  const toggleSort = (key: SortKey) => {
    if (sortKey === key) {
      setSortDir(d => (d === 'asc' ? 'desc' : 'asc'))
    } else {
      setSortKey(key)
      setSortDir(key === 'pri' || key === 'name' || key === 'latency' ? 'asc' : 'desc')
    }
  }

  const sortedSites = useMemo(() => {
    const dir = sortDir === 'asc' ? 1 : -1
    return [...sites].sort((a, b) => {
      const sa = statMap.get(a.domain)
      const sb = statMap.get(b.domain)
      const ua = userDataMap.get(a.domain)
      const ub = userDataMap.get(b.domain)
      switch (sortKey) {
        case 'pri':
          return ((a.pri ?? 999) - (b.pri ?? 999)) * dir
        case 'name':
          return (a.name || '').localeCompare(b.name || '', 'zh-CN') * dir
        case 'latency':
          return ((sa?.seconds ?? 9999) - (sb?.seconds ?? 9999)) * dir
        case 'upload':
          return ((ua?.upload ?? -1) - (ub?.upload ?? -1)) * dir
        case 'download':
          return ((ua?.download ?? -1) - (ub?.download ?? -1)) * dir
        case 'ratio':
          return ((ua?.ratio ?? -1) - (ub?.ratio ?? -1)) * dir
        case 'seeding':
          return ((ua?.seeding ?? -1) - (ub?.seeding ?? -1)) * dir
      }
    })
  }, [sites, statMap, userDataMap, sortKey, sortDir])

  const allSelected = sites.length > 0 && sites.every(s => selectedIds.has(s.id))

  const getAriaSort = (key: SortKey): 'ascending' | 'descending' | 'none' => {
    if (sortKey !== key) return 'none'
    return sortDir === 'asc' ? 'ascending' : 'descending'
  }

  const renderSortHeader = (key: SortKey, label: string, alignRight = false, hint?: string) => {
    const active = sortKey === key
    return (
      <button
        type="button"
        onClick={() => toggleSort(key)}
        title={hint}
        className={cn(
          'inline-flex items-center gap-1 text-xs font-medium transition-colors cursor-pointer select-none rounded-sm focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2',
          alignRight && 'ml-auto',
          active ? 'text-[var(--fg-primary)]' : 'text-[var(--fg-muted)] hover:text-[var(--fg-primary)]',
        )}
      >
        <span>{label}</span>
        {active ? (
          sortDir === 'asc' ? (
            <ArrowUp className="h-3 w-3 text-[var(--accent-text)]" aria-hidden="true" />
          ) : (
            <ArrowDown className="h-3 w-3 text-[var(--accent-text)]" aria-hidden="true" />
          )
        ) : (
          <ArrowUpDown className="h-3 w-3 opacity-45" aria-hidden="true" />
        )}
      </button>
    )
  }

  return (
    <div className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] [box-shadow:var(--card-shadow)] overflow-hidden">
      <div className="overflow-x-auto">
        <table className="w-full text-left border-collapse">
          <thead>
            <tr className="border-b border-[var(--mp-hairline)] bg-[var(--surface-recessed)]/55">
              <th className="w-9 pl-3.5 pr-1 py-2.5">
                <Checkbox
                  checked={allSelected}
                  onCheckedChange={() => onToggleSelectAll()}
                  aria-label="全选站点"
                  className="mp-touch-target"
                />
              </th>
              <th className="w-[68px] px-2 py-2.5" aria-sort={getAriaSort('pri')}>
                {renderSortHeader('pri', '优先级', false, '数字越小，搜索与下载时越优先使用该站点')}
              </th>
              <th className="px-3 py-2.5 min-w-[200px]" aria-sort={getAriaSort('name')}>
                {renderSortHeader('name', '站点')}
              </th>
              <th className="px-3 py-2.5 w-[144px]" aria-sort={getAriaSort('latency')}>
                {renderSortHeader('latency', '状态 / 延迟')}
              </th>
              <th className="px-3 py-2.5 w-[104px] text-right" aria-sort={getAriaSort('upload')}>
                {renderSortHeader('upload', '上传', true)}
              </th>
              <th className="px-3 py-2.5 w-[104px] text-right" aria-sort={getAriaSort('download')}>
                {renderSortHeader('download', '下载', true)}
              </th>
              <th className="px-3 py-2.5 w-[82px] text-right" aria-sort={getAriaSort('ratio')}>
                {renderSortHeader('ratio', '分享率', true)}
              </th>
              <th className="px-3 py-2.5 w-[88px] text-right" aria-sort={getAriaSort('seeding')}>
                {renderSortHeader('seeding', '做种', true)}
              </th>
              <th className="px-3 py-2.5 w-[88px] text-xs font-medium text-[var(--fg-muted)]">特性</th>
              <th className="pl-2 pr-3.5 py-2.5 w-[160px] text-right text-xs font-medium text-[var(--fg-muted)]">
                操作
              </th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--mp-hairline)] text-xs">
            {sortedSites.map(site => {
              const stat = statMap.get(site.domain)
              const ud = userDataMap.get(site.domain)
              const conn = getConnectionStatus(stat)
              const connLabel = getConnectionStatusLabel(conn)
              const dotCls =
                conn === 'connected'
                  ? 'bg-[var(--status-ok)]'
                  : conn === 'slow'
                    ? 'bg-[var(--status-warn)]'
                    : conn === 'failed'
                      ? 'bg-[var(--status-err)]'
                      : 'bg-[var(--fg-muted)]'
              const isPublic = Boolean(site.public)
              const selected = selectedIds.has(site.id)
              const displayHost = (site.domain || site.url || '').replace(/^https?:\/\//i, '').replace(/\/$/, '')
              const ratioVal = typeof ud?.ratio === 'number' && Number.isFinite(ud.ratio) ? ud.ratio : null
              const ratioToneCls =
                isPublic || ratioVal === null
                  ? 'text-[var(--fg-muted)]'
                  : ratioVal < 1
                    ? 'text-[var(--status-warn)] font-semibold'
                    : ratioVal >= 2
                      ? 'text-[var(--status-ok)] font-medium'
                      : 'text-[var(--fg-primary)]'

              return (
                <tr
                  key={site.id}
                  className={cn(
                    'group transition-colors hover:bg-[var(--tile-hover-bg)]/60',
                    site.is_active === false && 'opacity-55',
                    selected && 'bg-[var(--accent-soft)]/35',
                  )}
                >
                  <td className="pl-3.5 pr-1 py-2 align-middle">
                    <Checkbox
                      checked={selected}
                      onCheckedChange={() => onToggleSelect(site.id)}
                      aria-label={`选择 ${site.name}`}
                      className="mp-touch-target"
                    />
                  </td>
                  <td
                    className="px-2 py-2 align-middle text-[11px] text-[var(--fg-muted)] tabular-nums"
                    title={site.pri ? `优先级 ${site.pri}（数字越小越优先）` : undefined}
                  >
                    {site.pri ?? '—'}
                  </td>
                  <td className="px-3 py-2 align-middle">
                    <div className="flex items-center gap-2.5 min-w-0">
                      <SiteFavicon site={site} size="sm" />
                      <div className="min-w-0">
                        <div className="flex items-center gap-1.5">
                          <button
                            type="button"
                            onClick={() => onOpenResource(site)}
                            aria-label={`浏览 ${site.name} 资源`}
                            className="font-semibold text-[var(--fg-primary)] hover:text-[var(--accent-text)] truncate text-left cursor-pointer rounded-sm transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2"
                          >
                            {site.name}
                          </button>
                          {isPublic && (
                            <Badge tone="ok" className="text-[11px] px-1 py-0 shrink-0">
                              公开
                            </Badge>
                          )}
                          {site.is_active === false && (
                            <Badge tone="neutral" className="text-[11px] px-1 py-0 shrink-0">
                              停用
                            </Badge>
                          )}
                        </div>
                        <div className="text-[11px] font-mono text-[var(--fg-muted)] truncate max-w-[220px] mp-privacy">
                          {displayHost}
                        </div>
                      </div>
                    </div>
                  </td>
                  <td className="px-3 py-2 align-middle">
                    <div className="inline-flex items-center gap-1.5 text-[11px] tabular-nums flex-wrap">
                      <span className={cn('h-2 w-2 rounded-full shrink-0', dotCls)} aria-hidden="true" />
                      {stat?.circuit_open ? (
                        <>
                          <span
                            className="text-[var(--status-err)] font-sans font-medium"
                            title={stat.last_error || undefined}
                          >
                            已熔断
                          </span>
                          {onResetCircuit && (
                            <Button
                              size="xs"
                              variant="ghost"
                              loading={resettingCircuitDomain === site.domain}
                              onClick={() => onResetCircuit(site)}
                              aria-label={`解除 ${site.name} 熔断`}
                              className="mp-touch-target h-5 px-1.5 text-[11px] text-[var(--status-err)] hover:bg-[var(--status-err-soft)]"
                            >
                              <RotateCcw className="h-3 w-3" />
                              解除
                            </Button>
                          )}
                        </>
                      ) : conn === 'failed' ? (
                        <span className="text-[var(--status-err)] font-sans">{connLabel}</span>
                      ) : (
                        <span
                          className={
                            conn === 'slow' ? 'text-[var(--status-warn)]' : 'text-[var(--fg-secondary)]'
                          }
                        >
                          {formatSiteLatency(stat?.seconds) || connLabel}
                        </span>
                      )}
                    </div>
                  </td>
                  <td className="px-3 py-2 align-middle text-right tabular-nums text-[var(--fg-primary)] mp-privacy">
                    {isPublic || !ud ? '—' : formatBytes(ud.upload || 0)}
                  </td>
                  <td className="px-3 py-2 align-middle text-right tabular-nums text-[var(--fg-secondary)] mp-privacy">
                    {isPublic || !ud ? '—' : formatBytes(ud.download || 0)}
                  </td>
                  <td className={cn('px-3 py-2 align-middle text-right tabular-nums mp-privacy', ratioToneCls)}>
                    {isPublic ? '—' : formatRatio(ud?.ratio)}
                  </td>
                  <td
                    className="px-3 py-2 align-middle text-right tabular-nums text-[var(--fg-secondary)] mp-privacy"
                    title={ud?.seeding_size ? `保种体积 ${formatBytes(ud.seeding_size)}` : undefined}
                  >
                    {isPublic || !ud ? '—' : ud.seeding}
                  </td>
                  <td className="px-3 py-2 align-middle">
                    <div className="flex items-center gap-1.5 text-[var(--fg-muted)]">
                      {Boolean(site.proxy) && (
                        <span title="代理" className="inline-flex items-center">
                          <Globe className="h-3.5 w-3.5" aria-hidden="true" />
                          <span className="sr-only">代理</span>
                        </span>
                      )}
                      {Number(site.limit_interval) > 0 && (
                        <span title="限流" className="inline-flex items-center">
                          <Gauge className="h-3.5 w-3.5" aria-hidden="true" />
                          <span className="sr-only">限流</span>
                        </span>
                      )}
                      {Boolean(site.filter) && (
                        <span title="过滤" className="inline-flex items-center">
                          <Filter className="h-3.5 w-3.5" aria-hidden="true" />
                          <span className="sr-only">过滤</span>
                        </span>
                      )}
                      {Boolean(site.rss) && (
                        <span title="RSS" className="inline-flex items-center">
                          <Rss className="h-3.5 w-3.5" aria-hidden="true" />
                          <span className="sr-only">RSS</span>
                        </span>
                      )}
                    </div>
                  </td>
                  <td className="pl-2 pr-3.5 py-2 align-middle">
                    <div className="flex items-center justify-end gap-0.5">
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        loading={testingId === site.id}
                        onClick={() => onTest(site)}
                        title="测活"
                        aria-label={`测活 ${site.name}`}
                      >
                        <Activity className="h-3.5 w-3.5" />
                      </Button>
                      {!isPublic && (
                        <Button
                          size="icon-sm"
                          variant="ghost"
                          loading={syncingId === site.id}
                          onClick={() => onSync(site)}
                          title="同步数据"
                          aria-label={`同步 ${site.name} 站点数据`}
                        >
                          <RefreshCw className="h-3.5 w-3.5" />
                        </Button>
                      )}
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        onClick={() => onEdit(site)}
                        title="编辑"
                        aria-label={`编辑 ${site.name}`}
                      >
                        <Edit3 className="h-3.5 w-3.5" />
                      </Button>
                      <a
                        href={site.url}
                        target="_blank"
                        rel="noreferrer"
                        title="打开站点"
                        aria-label={`在新标签页打开 ${site.name}`}
                        className="mp-touch-target h-7 w-7 rounded-md inline-flex items-center justify-center text-[var(--fg-secondary)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-bg)] transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-2"
                      >
                        <ExternalLink className="h-3.5 w-3.5" />
                      </a>
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        onClick={() => onDelete(site)}
                        title="删除"
                        aria-label={`删除 ${site.name}`}
                        className="hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)]"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </div>
  )
}
