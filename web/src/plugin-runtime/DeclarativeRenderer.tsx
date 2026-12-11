import React, { useEffect, useState } from 'react'
import {
  Badge,
  Button,
  ConfirmDialog,
  InlineNote,
  Input,
  Label,
  Select,
  StatusDot,
  Surface,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Textarea,
  cn,
  formatBytes,
  toast,
  type ButtonProps,
} from '@/design-system'
import { api } from '@/lib/api/client'

// 100% 对齐 pkg/pluginsdk/ui_schema.go 协议
export interface PluginKPICard {
  id: string
  label: string
  value: string
  unit?: string
  hint?: string
  tone?: 'neutral' | 'info' | 'success' | 'warning' | 'danger' | string
  data_action?: string
  data_path?: string
}

export interface PluginActionButton {
  id: string
  label: string
  variant?: 'primary' | 'secondary' | 'ghost' | 'danger' | 'outline' | string
  icon?: string
  action: string
  method?: 'GET' | 'POST' | 'PUT' | 'DELETE' | string
  confirm_title?: string
  confirm_message?: string
  payload?: Record<string, any>
  refresh_after?: boolean
  opens_dry_run_view?: boolean
}

export interface PluginFormField {
  key: string
  label: string
  type: string // text | textarea | number | boolean | select | multiselect | tags | password | cron | regex
  placeholder?: string
  help?: string
  required?: boolean
  default?: any
  options?: Array<{ label: string; value: string; description?: string }>
  col_span?: number
  visible_when?: { field: string; equals?: any }
}

export interface PluginTableColumn {
  key: string
  label: string
  type?: string // text | number | bytes | badge | datetime | boolean | tags | actions
  mono?: boolean
}

export interface PluginUISection {
  id: string
  title?: string
  description?: string
  kind: 'form' | 'rule_table' | 'dry_run_table' | 'data_table' | 'log_stream' | 'action_bar' | 'card_grid' | 'alert' | string
  tone?: string
  data_action?: string
  data_path?: string
  submit_action?: string
  submit_method?: string
  fields?: PluginFormField[]
  columns?: PluginTableColumn[]
  rows?: Record<string, any>[]
  actions?: PluginActionButton[]
  log_scope?: string
  empty_text?: string
}

export interface PluginUITab {
  id: string
  label: string
  icon?: string
  badge?: string
  sections: PluginUISection[]
}

export interface DeclarativeSchema {
  schema_version?: string
  plugin_id?: string
  title?: string
  subtitle?: string
  render_mode?: 'json_schema' | 'esm' | 'hybrid' | string
  esm_entry?: string
  esm_css?: string | string[]
  iframe_entry?: string
  mount_protocol?: string
  kpis?: PluginKPICard[]
  header_actions?: PluginActionButton[]
  tabs?: PluginUITab[]
}

function resolveDotPath(obj: any, path?: string): any {
  if (!path) return obj
  return path.split('.').reduce((acc, part) => (acc && typeof acc === 'object' ? acc[part] : undefined), obj)
}

function mapTone(tone?: string): 'ok' | 'warn' | 'err' | 'accent' | 'idle' {
  if (tone === 'success' || tone === 'ok') return 'ok'
  if (tone === 'warning' || tone === 'warn') return 'warn'
  if (tone === 'danger' || tone === 'err') return 'err'
  if (tone === 'info' || tone === 'accent') return 'accent'
  return 'idle'
}

function mapAlertTone(tone?: string): 'info' | 'ok' | 'warn' | 'err' | 'neutral' {
  if (tone === 'success' || tone === 'ok') return 'ok'
  if (tone === 'warning' || tone === 'warn') return 'warn'
  if (tone === 'danger' || tone === 'err') return 'err'
  if (tone === 'info' || tone === 'accent') return 'info'
  return 'neutral'
}

function resolveActionVariant(variant?: string): ButtonProps['variant'] {
  if (variant === 'primary' || variant === 'tonal' || variant === 'secondary' || variant === 'ghost' || variant === 'danger') {
    return variant
  }
  return 'secondary'
}

/**
 * 模式 A：零前端构建声明式 JSON UI 渲染器（完整对接 pkg/pluginsdk.UISchema v1.0）。
 */
export function DeclarativeRenderer({
  pluginId,
  schema,
  onRefresh,
}: {
  pluginId: string
  schema: DeclarativeSchema
  onRefresh?: () => void
}) {
  const [formValues, setFormValues] = useState<Record<string, any>>({})
  const [dynamicRows, setDynamicRows] = useState<Record<string, Record<string, any>[]>>({})
  const [busyAction, setBusyAction] = useState<string | null>(null)
  const [dryRunRows, setDryRunRows] = useState<Record<string, any>[] | null>(null)
  const [pendingConfirm, setPendingConfirm] = useState<{ btn: PluginActionButton; bodyOverride?: unknown } | null>(null)

  const buildActionUrl = (actionPath: string) =>
    actionPath.startsWith('/api/')
      ? actionPath
      : `plugin/${encodeURIComponent(pluginId)}/action/${actionPath.replace(/^\/+/, '')}`

  // 拉取各区块声明的 data_action 初始数据
  useEffect(() => {
    const sections = (schema.tabs || []).flatMap(t => t.sections || [])
    const actionsToFetch = new Set<string>()
    for (const sec of sections) {
      if (sec.data_action) actionsToFetch.add(sec.data_action)
    }
    if (actionsToFetch.size === 0) return

    let active = true
    actionsToFetch.forEach(act => {
      api
        .get<any>(buildActionUrl(act))
        .then(res => {
          if (!active) return
          const payload = res && typeof res === 'object' && 'data' in res ? res.data : res
          for (const sec of sections) {
            if (sec.data_action !== act) continue
            const extracted = resolveDotPath(payload, sec.data_path)
            if (sec.kind === 'form' && extracted && typeof extracted === 'object' && !Array.isArray(extracted)) {
              setFormValues(prev => ({ ...prev, ...extracted }))
            } else if (Array.isArray(extracted)) {
              setDynamicRows(prev => ({ ...prev, [sec.id]: extracted }))
            }
          }
        })
        .catch(() => {})
    })
    return () => {
      active = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pluginId, schema])

  const executeAction = async (btn: PluginActionButton, bodyOverride?: unknown) => {
    setBusyAction(btn.id || btn.action)
    try {
      const url = buildActionUrl(btn.action)
      const method = (btn.method || 'POST').toUpperCase()
      const res =
        method === 'GET'
          ? await api.get(url)
          : method === 'DELETE'
            ? await api.delete(url)
            : method === 'PUT'
              ? await api.put(url, bodyOverride ?? btn.payload ?? formValues)
              : await api.post(url, bodyOverride ?? btn.payload ?? formValues)

      if (res && typeof res === 'object' && 'success' in res && !res.success) {
        toast.error(res.message || '执行失败')
      } else {
        toast.success((res && res.message) || `${btn.label}完成`)
        if (btn.opens_dry_run_view) {
          const items = res?.data?.candidates || res?.data?.items || res?.data?.matched || []
          if (Array.isArray(items)) setDryRunRows(items)
        }
        if (btn.refresh_after) onRefresh?.()
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '操作请求失败')
    } finally {
      setBusyAction(null)
    }
  }

  const invokeAction = (btn: PluginActionButton, bodyOverride?: unknown) => {
    if (btn.confirm_message || btn.confirm_title) {
      setPendingConfirm({ btn, bodyOverride })
      return
    }
    void executeAction(btn, bodyOverride)
  }

  const renderCell = (col: PluginTableColumn, value: any): React.ReactNode => {
    if (value === undefined || value === null || value === '') return '—'
    if (col.type === 'bytes' && typeof value === 'number') return formatBytes(value)
    if (col.type === 'boolean') return <Badge tone={value ? 'ok' : 'neutral'}>{value ? '是' : '否'}</Badge>
    if (col.type === 'badge') return <Badge tone="accent">{String(value)}</Badge>
    if (col.type === 'tags' && Array.isArray(value)) {
      return (
        <div className="flex flex-wrap gap-1">
          {value.map((v, i) => (
            <Badge key={i} tone="neutral">
              {String(v)}
            </Badge>
          ))}
        </div>
      )
    }
    return String(value)
  }

  const renderSection = (sec: PluginUISection) => {
    switch (sec.kind) {
      case 'alert':
        return (
          <InlineNote key={sec.id} tone={mapAlertTone(sec.tone)}>
            {sec.title && <p className="font-medium">{sec.title}</p>}
            {sec.description && <p className="opacity-90 mt-0.5">{sec.description}</p>}
          </InlineNote>
        )

      case 'action_bar':
        return (
          <div key={sec.id} className="flex items-center gap-2 flex-wrap">
            {(sec.actions || []).map(act => (
              <Button
                key={act.id}
                size="sm"
                variant={resolveActionVariant(act.variant)}
                loading={busyAction === (act.id || act.action)}
                onClick={() => invokeAction(act)}
              >
                {act.label}
              </Button>
            ))}
          </div>
        )

      case 'form':
        return (
          <Surface key={sec.id} padding="md" className="space-y-4">
            {sec.title && (
              <div>
                <h3 className="text-sm font-semibold text-[var(--fg-primary)]">{sec.title}</h3>
                {sec.description && <p className="text-xs text-[var(--fg-muted)] mt-0.5">{sec.description}</p>}
              </div>
            )}
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
              {(sec.fields || []).map(field => {
                if (field.visible_when) {
                  const cur = formValues[field.visible_when.field]
                  if (cur !== field.visible_when.equals) return null
                }
                const val =
                  formValues[field.key] ??
                  field.default ??
                  (field.type === 'boolean' ? false : field.type === 'multiselect' ? [] : '')
                if (field.type === 'boolean') {
                  return (
                    <div key={field.key} className="mp-switch-card flex items-center justify-between gap-3 px-3 py-2">
                      <div>
                        <div className="text-xs font-medium text-[var(--fg-primary)]">{field.label}</div>
                        {field.help && <div className="text-[11px] text-[var(--fg-muted)]">{field.help}</div>}
                      </div>
                      <Switch checked={Boolean(val)} onCheckedChange={checked => setFormValues(prev => ({ ...prev, [field.key]: checked }))} />
                    </div>
                  )
                }
                return (
                  <div
                    key={field.key}
                    className={
                      field.col_span === 2 || field.type === 'textarea' || field.type === 'multiselect'
                        ? 'md:col-span-2'
                        : ''
                    }
                  >
                    <Label>{field.label}</Label>
                    {field.type === 'textarea' ? (
                      <Textarea
                        rows={3}
                        value={Array.isArray(val) ? val.join('\n') : String(val)}
                        placeholder={field.placeholder}
                        onChange={e => setFormValues(prev => ({ ...prev, [field.key]: e.target.value }))}
                      />
                    ) : field.type === 'select' ? (
                      <Select
                        value={String(val)}
                        options={(field.options || []).map(o => ({ value: o.value, label: o.label }))}
                        onValueChange={v => setFormValues(prev => ({ ...prev, [field.key]: v }))}
                      />
                    ) : field.type === 'multiselect' ? (
                      <div className="flex flex-wrap gap-1.5">
                        {(field.options || []).map(opt => {
                          const selectedList = Array.isArray(val)
                            ? val.map(String)
                            : typeof val === 'string' && val.trim()
                              ? val
                                  .split(',')
                                  .map(s => s.trim())
                                  .filter(Boolean)
                              : []
                          const active = selectedList.includes(opt.value)
                          return (
                            <button
                              key={opt.value}
                              type="button"
                              title={opt.description}
                              onClick={() => {
                                const next = active
                                  ? selectedList.filter(v => v !== opt.value)
                                  : [...selectedList, opt.value]
                                setFormValues(prev => ({ ...prev, [field.key]: next }))
                              }}
                              className={cn(
                                'mp-tile px-2.5 py-1 text-xs font-medium cursor-pointer',
                                active && 'is-selected text-[var(--accent-primary)]',
                              )}
                            >
                              {opt.label}
                            </button>
                          )
                        })}
                      </div>
                    ) : (
                      <Input
                        type={field.type === 'password' ? 'password' : field.type === 'number' ? 'number' : 'text'}
                        value={Array.isArray(val) ? val.join(',') : String(val)}
                        placeholder={field.placeholder}
                        className={field.type === 'regex' || field.type === 'cron' ? 'font-mono text-xs' : ''}
                        onChange={e =>
                          setFormValues(prev => ({
                            ...prev,
                            [field.key]:
                              field.type === 'number'
                                ? Number(e.target.value)
                                : field.type === 'tags'
                                  ? e.target.value.split(',').map(s => s.trim()).filter(Boolean)
                                  : e.target.value,
                          }))
                        }
                      />
                    )}
                    {field.help && <p className="mt-1 text-[11px] text-[var(--fg-muted)]">{field.help}</p>}
                  </div>
                )
              })}
            </div>
            {sec.submit_action && (
              <div className="pt-3 border-t border-[var(--border-hairline)] flex justify-end">
                <Button
                  size="sm"
                  variant="primary"
                  loading={busyAction === sec.submit_action}
                  onClick={() =>
                    invokeAction(
                      { id: sec.submit_action!, label: '保存配置', action: sec.submit_action!, method: sec.submit_method || 'POST' },
                      formValues,
                    )
                  }
                >
                  保存配置
                </Button>
              </div>
            )}
          </Surface>
        )

      case 'data_table':
      case 'rule_table':
      case 'dry_run_table': {
        const rows = sec.kind === 'dry_run_table' && dryRunRows ? dryRunRows : dynamicRows[sec.id] || sec.rows || []
        const cols = sec.columns || []
        return (
          <Surface key={sec.id} padding="none" className="overflow-x-auto">
            <div className="px-4 py-3 border-b border-[var(--border-hairline)] flex items-center justify-between gap-2">
              <div>
                {sec.title && <h3 className="text-sm font-semibold text-[var(--fg-primary)]">{sec.title}</h3>}
                {sec.description && <p className="text-xs text-[var(--fg-muted)]">{sec.description}</p>}
              </div>
              {sec.kind === 'dry_run_table' && <Badge tone="warn">Dry-Run 模拟预演</Badge>}
            </div>
            <table className="w-full text-left border-collapse">
              <thead>
                <tr className="bg-[var(--bg-sidebar)] border-b border-[var(--border-hairline)]">
                  {cols.map(col => (
                    <th key={col.key} className="px-3.5 py-2 text-[11px] font-medium text-[var(--fg-muted)] whitespace-nowrap">
                      {col.label}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--border-hairline)]">
                {rows.length === 0 ? (
                  <tr>
                    <td colSpan={Math.max(1, cols.length)} className="px-4 py-8 text-center text-xs text-[var(--fg-muted)]">
                      {sec.empty_text || '暂无记录'}
                    </td>
                  </tr>
                ) : (
                  rows.map((row, idx) => (
                    <tr key={idx} className="hover:bg-[var(--bg-elevated)]/60">
                      {cols.map(col => (
                        <td
                          key={col.key}
                          className={`px-3.5 py-2 text-[13px] text-[var(--fg-primary)] ${col.mono ? 'font-mono text-xs tabular-nums' : ''}`}
                        >
                          {renderCell(col, row[col.key])}
                        </td>
                      ))}
                    </tr>
                  ))
                )}
              </tbody>
            </table>
          </Surface>
        )
      }

      case 'log_stream':
        return (
          <Surface key={sec.id} padding="md" className="flex items-center justify-between gap-3">
            <div>
              <p className="text-[13px] font-medium text-[var(--fg-primary)]">{sec.title || '插件专属实时日志'}</p>
              <p className="text-xs text-[var(--fg-muted)] font-mono">{sec.log_scope || `plugin:${pluginId}`}</p>
            </div>
            <Button
              size="sm"
              variant="secondary"
              onClick={() => window.__MP_PLUGIN_SDK__?.openLogModal({ scope: sec.log_scope || `plugin:${pluginId}` })}
            >
              打开日志弹窗
            </Button>
          </Surface>
        )

      default:
        return null
    }
  }

  const tabs = schema.tabs || []

  return (
    <div className="space-y-4">
      {schema.header_actions && schema.header_actions.length > 0 && (
        <div className="flex items-center gap-2 flex-wrap">
          {schema.header_actions.map(act => (
            <Button
              key={act.id}
              size="sm"
              variant={resolveActionVariant(act.variant)}
              loading={busyAction === (act.id || act.action)}
              onClick={() => invokeAction(act)}
            >
              {act.label}
            </Button>
          ))}
        </div>
      )}

      {schema.kpis && schema.kpis.length > 0 && (
        <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
          {schema.kpis.map(kpi => (
            <Surface key={kpi.id} padding="md">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs text-[var(--fg-muted)]">{kpi.label}</span>
                <StatusDot status={mapTone(kpi.tone)} />
              </div>
              <div className="mt-1.5 text-xl font-semibold tabular-nums text-[var(--fg-primary)]">
                {kpi.value}
                {kpi.unit && <span className="ml-1 text-xs font-normal text-[var(--fg-muted)]">{kpi.unit}</span>}
              </div>
              {kpi.hint && <div className="mt-1 text-xs text-[var(--fg-secondary)]">{kpi.hint}</div>}
            </Surface>
          ))}
        </div>
      )}

      {tabs.length > 0 && (
        <Tabs defaultValue={tabs[0].id} className="space-y-4">
          <TabsList>
            {tabs.map(t => (
              <TabsTrigger key={t.id} value={t.id} className="gap-1.5">
                {t.label}
                {t.badge && <Badge tone="accent">{t.badge}</Badge>}
              </TabsTrigger>
            ))}
          </TabsList>
          {tabs.map(t => (
            <TabsContent key={t.id} value={t.id} className="space-y-4">
              {(t.sections || []).map(renderSection)}
            </TabsContent>
          ))}
        </Tabs>
      )}

      <ConfirmDialog
        open={Boolean(pendingConfirm)}
        onOpenChange={open => {
          if (!open && !busyAction) setPendingConfirm(null)
        }}
        title={pendingConfirm?.btn.confirm_title || `确认执行「${pendingConfirm?.btn.label || '此操作'}」`}
        description={pendingConfirm?.btn.confirm_message}
        confirmText={pendingConfirm?.btn.label || '确认执行'}
        tone={pendingConfirm?.btn.variant === 'danger' ? 'danger' : 'primary'}
        loading={Boolean(
          pendingConfirm && busyAction === (pendingConfirm.btn.id || pendingConfirm.btn.action),
        )}
        onConfirm={async () => {
          if (!pendingConfirm) return
          const { btn, bodyOverride } = pendingConfirm
          await executeAction(btn, bodyOverride)
          setPendingConfirm(null)
        }}
      />
    </div>
  )
}
