import React, { useCallback, useEffect, useId, useMemo, useState } from 'react'
import { Copy } from 'lucide-react'
import {
  Badge,
  Button,
  ConfirmDialog,
  InlineNote,
  Input,
  Label,
  QueryErrorState,
  Select,
  Skeleton,
  StatusDot,
  Surface,
  Switch,
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
  Textarea,
  UnsavedChangesBar,
  cn,
  formatBytes,
  toast,
  useUnsavedGuard,
  type ButtonProps,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'
import { copyTextToClipboard } from '@/lib/clipboard'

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

function getDefaultFieldValue(field: PluginFormField): any {
  if (field.default !== undefined) return field.default
  if (field.type === 'boolean') return false
  if (field.type === 'multiselect' || field.type === 'tags') return []
  return ''
}

function normalizeComparableValue(val: unknown): string {
  if (val === undefined || val === null) return ''
  if (Array.isArray(val)) return JSON.stringify(val.map(v => String(v)))
  if (typeof val === 'object') return JSON.stringify(val)
  return String(val)
}

function isFieldValueEmpty(field: PluginFormField, val: any): boolean {
  if (val === undefined || val === null) return true
  if (field.type === 'boolean') return val !== true
  if (field.type === 'multiselect' || field.type === 'tags') {
    if (Array.isArray(val)) return val.length === 0
    return String(val).trim().length === 0
  }
  if (field.type === 'number') {
    if (val === '') return true
    return !Number.isFinite(Number(val))
  }
  return String(val).trim().length === 0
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
  const formUid = useId()
  const [formValues, setFormValues] = useState<Record<string, any>>({})
  const [initialFormValues, setInitialFormValues] = useState<Record<string, any>>({})
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({})
  const [dynamicRows, setDynamicRows] = useState<Record<string, Record<string, any>[]>>({})
  const [loadingActions, setLoadingActions] = useState<Record<string, boolean>>({})
  const [actionErrors, setActionErrors] = useState<Record<string, unknown>>({})
  const [retryTick, setRetryTick] = useState(0)
  const [busyAction, setBusyAction] = useState<string | null>(null)
  const [dryRunRows, setDryRunRows] = useState<Record<string, any>[] | null>(null)
  const [pendingConfirm, setPendingConfirm] = useState<{
    btn: PluginActionButton
    bodyOverride?: unknown
    onSuccessSnapshot?: Record<string, any>
  } | null>(null)

  const allSections = useMemo(
    () => (schema.tabs || []).flatMap(t => t.sections || []),
    [schema],
  )

  const formSections = useMemo(
    () => allSections.filter(sec => sec.kind === 'form'),
    [allSections],
  )

  const defaultFormValues = useMemo(() => {
    const defaults: Record<string, any> = {}
    for (const sec of formSections) {
      for (const field of sec.fields || []) {
        if (!(field.key in defaults)) {
          defaults[field.key] = getDefaultFieldValue(field)
        }
      }
    }
    return defaults
  }, [formSections])

  const buildActionUrl = useCallback(
    (actionPath: string) =>
      actionPath.startsWith('/api/')
        ? actionPath
        : `plugin/${encodeURIComponent(pluginId)}/action/${actionPath.replace(/^\/+/, '')}`,
    [pluginId],
  )

  // 拉取各区块声明的 data_action 初始数据，并在失败时记录错误而非静默吞错
  useEffect(() => {
    const actionsToFetch = new Set<string>()
    for (const sec of allSections) {
      if (sec.data_action) actionsToFetch.add(sec.data_action)
    }

    setFieldErrors({})

    if (actionsToFetch.size === 0) {
      setFormValues(defaultFormValues)
      setInitialFormValues(defaultFormValues)
      setLoadingActions({})
      setActionErrors({})
      return
    }

    let active = true
    const initLoading: Record<string, boolean> = {}
    actionsToFetch.forEach(act => {
      initLoading[act] = true
    })
    setLoadingActions(initLoading)
    setActionErrors({})

    // 若本次拉取包含 form 区块，先以默认值初始化，待后端数据返回后再合并为基线快照
    const hasFormDataAction = formSections.some(sec => Boolean(sec.data_action))
    if (!hasFormDataAction) {
      setFormValues(defaultFormValues)
      setInitialFormValues(defaultFormValues)
    }

    actionsToFetch.forEach(act => {
      api
        .get<any>(buildActionUrl(act))
        .then(res => {
          if (!active) return
          assertApiSuccess(res, '加载插件数据失败')
          const payload = res && typeof res === 'object' && 'data' in res ? res.data : res
          const mergedFormPatch: Record<string, any> = {}
          let hasFormPatch = false
          for (const sec of allSections) {
            if (sec.data_action !== act) continue
            const extracted = resolveDotPath(payload, sec.data_path)
            if (sec.kind === 'form' && extracted && typeof extracted === 'object' && !Array.isArray(extracted)) {
              Object.assign(mergedFormPatch, extracted)
              hasFormPatch = true
            } else if (Array.isArray(extracted)) {
              setDynamicRows(prev => ({ ...prev, [sec.id]: extracted }))
            }
          }
          if (hasFormPatch) {
            setFormValues(prev => ({ ...defaultFormValues, ...prev, ...mergedFormPatch }))
            setInitialFormValues(prev => ({ ...defaultFormValues, ...prev, ...mergedFormPatch }))
          } else if (formSections.some(sec => sec.data_action === act)) {
            setFormValues(prev => ({ ...defaultFormValues, ...prev }))
            setInitialFormValues(prev => ({ ...defaultFormValues, ...prev }))
          }
          setActionErrors(prev => {
            if (!(act in prev)) return prev
            const next = { ...prev }
            delete next[act]
            return next
          })
        })
        .catch(err => {
          if (!active) return
          setActionErrors(prev => ({
            ...prev,
            [act]: err instanceof Error ? err : new Error(String(err || '加载插件数据失败')),
          }))
        })
        .finally(() => {
          if (!active) return
          setLoadingActions(prev => ({ ...prev, [act]: false }))
        })
    })
    return () => {
      active = false
    }
  }, [pluginId, allSections, formSections, defaultFormValues, buildActionUrl, retryTick])

  // 计算脏字段数量（仅针对当前未处于加载或失败状态的表单字段）
  const dirtyFieldKeys = useMemo(() => {
    const dirty = new Set<string>()
    for (const sec of formSections) {
      if (sec.data_action && (loadingActions[sec.data_action] || actionErrors[sec.data_action])) {
        continue
      }
      for (const field of sec.fields || []) {
        const currentVal = formValues[field.key] ?? getDefaultFieldValue(field)
        const baseVal = initialFormValues[field.key] ?? getDefaultFieldValue(field)
        if (normalizeComparableValue(currentVal) !== normalizeComparableValue(baseVal)) {
          dirty.add(field.key)
        }
      }
    }
    return Array.from(dirty)
  }, [formSections, formValues, initialFormValues, loadingActions, actionErrors])

  const isDirty = dirtyFieldKeys.length > 0
  const { guardDialog } = useUnsavedGuard(isDirty, { count: dirtyFieldKeys.length })

  const updateFieldValue = (sectionId: string, fieldKey: string, nextValue: any) => {
    setFormValues(prev => ({ ...prev, [fieldKey]: nextValue }))
    const errKey = `${sectionId}:${fieldKey}`
    setFieldErrors(prev => {
      if (!(errKey in prev)) return prev
      const next = { ...prev }
      delete next[errKey]
      return next
    })
  }

  const validateFormSection = (sec: PluginUISection): boolean => {
    const nextErrors: Record<string, string> = {}
    let firstMissingLabel = ''
    for (const field of sec.fields || []) {
      if (field.visible_when) {
        const cur = formValues[field.visible_when.field] ?? defaultFormValues[field.visible_when.field]
        if (cur !== field.visible_when.equals) continue
      }
      if (!field.required) continue
      const val = formValues[field.key] ?? getDefaultFieldValue(field)
      if (isFieldValueEmpty(field, val)) {
        const errKey = `${sec.id}:${field.key}`
        nextErrors[errKey] = `请填写「${field.label}」`
        if (!firstMissingLabel) firstMissingLabel = field.label
      }
    }

    setFieldErrors(prev => {
      const cleaned: Record<string, string> = {}
      const prefix = `${sec.id}:`
      for (const [k, v] of Object.entries(prev)) {
        if (!k.startsWith(prefix)) cleaned[k] = v
      }
      return { ...cleaned, ...nextErrors }
    })

    if (Object.keys(nextErrors).length > 0) {
      toast.error(`请先补全必填项：${firstMissingLabel}`)
      return false
    }
    return true
  }

  const executeAction = async (
    btn: PluginActionButton,
    bodyOverride?: unknown,
    onSuccessSnapshot?: Record<string, any>,
  ) => {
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
        if (onSuccessSnapshot) {
          setInitialFormValues({ ...onSuccessSnapshot })
        }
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

  const invokeAction = (
    btn: PluginActionButton,
    bodyOverride?: unknown,
    onSuccessSnapshot?: Record<string, any>,
  ) => {
    if (btn.confirm_message || btn.confirm_title) {
      setPendingConfirm({ btn, bodyOverride, onSuccessSnapshot })
      return
    }
    void executeAction(btn, bodyOverride, onSuccessSnapshot)
  }

  const submitFormSection = (sec: PluginUISection) => {
    if (!sec.submit_action) return
    if (!validateFormSection(sec)) return
    invokeAction(
      {
        id: sec.submit_action,
        label: '保存配置',
        action: sec.submit_action,
        method: sec.submit_method || 'POST',
      },
      formValues,
      formValues,
    )
  }

  const discardFormChanges = () => {
    setFormValues({ ...initialFormValues })
    setFieldErrors({})
  }

  const primarySubmitSection = useMemo(
    () =>
      formSections.find(
        sec =>
          Boolean(sec.submit_action) &&
          !(sec.data_action && (loadingActions[sec.data_action] || actionErrors[sec.data_action])),
      ) || null,
    [formSections, loadingActions, actionErrors],
  )

  const handleCopySecret = async (text: string) => {
    if (!text) return
    const ok = await copyTextToClipboard(text)
    if (ok) toast.info('已复制到剪贴板')
    else toast.error('复制失败，请手动选中复制')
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

      case 'form': {
        const secAction = sec.data_action
        const secError = secAction ? actionErrors[secAction] : undefined
        const secLoading = secAction ? Boolean(loadingActions[secAction]) : false

        if (secError) {
          return (
            <QueryErrorState
              key={sec.id}
              title={sec.title ? `加载「${sec.title}」配置失败` : '加载插件配置失败'}
              error={secError}
              onRetry={() => setRetryTick(t => t + 1)}
              retrying={secLoading}
            />
          )
        }

        if (secLoading) {
          return (
            <Surface key={sec.id} padding="md" className="space-y-3">
              <Skeleton className="h-5 w-40" />
              <div className="grid grid-cols-1 md:grid-cols-2 gap-3.5">
                <Skeleton className="h-12 w-full" />
                <Skeleton className="h-12 w-full" />
              </div>
            </Surface>
          )
        }

        const sectionDirtyCount = (sec.fields || []).reduce((acc, field) => {
          const curVal = formValues[field.key] ?? getDefaultFieldValue(field)
          const baseVal = initialFormValues[field.key] ?? getDefaultFieldValue(field)
          return normalizeComparableValue(curVal) !== normalizeComparableValue(baseVal) ? acc + 1 : acc
        }, 0)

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
                  const cur = formValues[field.visible_when.field] ?? defaultFormValues[field.visible_when.field]
                  if (cur !== field.visible_when.equals) return null
                }
                const fieldId = `${formUid}-${sec.id}-${field.key}`
                const labelId = `${fieldId}-label`
                const errKey = `${sec.id}:${field.key}`
                const fieldError = fieldErrors[errKey]
                const val = formValues[field.key] ?? getDefaultFieldValue(field)

                if (field.type === 'boolean') {
                  return (
                    <div key={field.key} className="space-y-1">
                      <div className="mp-switch-card flex items-center justify-between gap-3 px-3 py-2">
                        <label htmlFor={fieldId} className="cursor-pointer min-w-0 flex-1">
                          <div className="text-xs font-medium text-[var(--fg-primary)]">
                            {field.label}
                            {field.required && (
                              <span className="text-[var(--status-err)] ml-0.5" aria-hidden="true">
                                *
                              </span>
                            )}
                          </div>
                          {field.help && <div className="text-[11px] text-[var(--fg-muted)]">{field.help}</div>}
                        </label>
                        <Switch
                          id={fieldId}
                          checked={Boolean(val)}
                          onCheckedChange={checked => updateFieldValue(sec.id, field.key, checked)}
                        />
                      </div>
                      {fieldError && (
                        <p role="alert" className="text-[11px] text-[var(--status-err)]">
                          {fieldError}
                        </p>
                      )}
                    </div>
                  )
                }

                const isSecretField = field.type === 'password'
                const strVal = Array.isArray(val) ? val.join(',') : String(val ?? '')

                return (
                  <div
                    key={field.key}
                    className={
                      field.col_span === 2 || field.type === 'textarea' || field.type === 'multiselect'
                        ? 'md:col-span-2'
                        : ''
                    }
                  >
                    <Label
                      id={labelId}
                      htmlFor={field.type === 'multiselect' ? undefined : fieldId}
                    >
                      {field.label}
                      {field.required && (
                        <span className="text-[var(--status-err)] ml-0.5" aria-hidden="true">
                          *
                        </span>
                      )}
                    </Label>
                    {field.type === 'textarea' ? (
                      <Textarea
                        id={fieldId}
                        rows={3}
                        required={field.required}
                        aria-invalid={Boolean(fieldError) || undefined}
                        value={Array.isArray(val) ? val.join('\n') : String(val ?? '')}
                        placeholder={field.placeholder}
                        className={fieldError ? 'border-[var(--status-err)]' : undefined}
                        onChange={e => updateFieldValue(sec.id, field.key, e.target.value)}
                      />
                    ) : field.type === 'select' ? (
                      <Select
                        id={fieldId}
                        value={String(val ?? '')}
                        options={(field.options || []).map(o => ({ value: o.value, label: o.label }))}
                        className={fieldError ? 'border-[var(--status-err)]' : undefined}
                        onValueChange={v => updateFieldValue(sec.id, field.key, v)}
                      />
                    ) : field.type === 'multiselect' ? (
                      <div
                        role="group"
                        aria-labelledby={labelId}
                        className="flex flex-wrap gap-1.5"
                      >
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
                              aria-pressed={active}
                              onClick={() => {
                                const next = active
                                  ? selectedList.filter(v => v !== opt.value)
                                  : [...selectedList, opt.value]
                                updateFieldValue(sec.id, field.key, next)
                              }}
                              className={cn(
                                'mp-tile mp-touch-target px-2.5 py-1 text-xs font-medium cursor-pointer',
                                active && 'is-selected text-[var(--accent-text)]',
                              )}
                            >
                              {opt.label}
                            </button>
                          )
                        })}
                      </div>
                    ) : isSecretField ? (
                      // 严格遵守本项目凭据红线：禁用 type="password"，统一明文 + mp-privacy + 一键复制
                      <div className="relative">
                        <Input
                          id={fieldId}
                          type="text"
                          autoComplete="off"
                          required={field.required}
                          aria-invalid={Boolean(fieldError) || undefined}
                          value={strVal}
                          placeholder={field.placeholder || '留空或输入凭据'}
                          className={cn(
                            'font-mono text-xs mp-privacy',
                            strVal && 'pr-9',
                            fieldError && 'border-[var(--status-err)]',
                          )}
                          onChange={e => updateFieldValue(sec.id, field.key, e.target.value)}
                        />
                        {strVal && (
                          <div className="absolute right-1.5 top-1/2 -translate-y-1/2 flex items-center">
                            <button
                              type="button"
                              title={`复制 ${field.label}`}
                              aria-label={`复制 ${field.label}`}
                              onClick={() => void handleCopySecret(strVal)}
                              className="mp-touch-target h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)]/40 cursor-pointer transition-colors"
                            >
                              <Copy className="h-3.5 w-3.5" />
                            </button>
                          </div>
                        )}
                      </div>
                    ) : (
                      <Input
                        id={fieldId}
                        type={field.type === 'number' ? 'number' : 'text'}
                        required={field.required}
                        aria-invalid={Boolean(fieldError) || undefined}
                        value={strVal}
                        placeholder={field.placeholder}
                        className={cn(
                          (field.type === 'regex' || field.type === 'cron') && 'font-mono text-xs',
                          fieldError && 'border-[var(--status-err)]',
                        )}
                        onChange={e =>
                          updateFieldValue(
                            sec.id,
                            field.key,
                            field.type === 'number'
                              ? e.target.value === ''
                                ? ''
                                : Number(e.target.value)
                              : field.type === 'tags'
                                ? e.target.value.split(',').map(s => s.trim()).filter(Boolean)
                                : e.target.value,
                          )
                        }
                      />
                    )}
                    {fieldError && (
                      <p role="alert" className="mt-1 text-[11px] text-[var(--status-err)]">
                        {fieldError}
                      </p>
                    )}
                    {field.help && <p className="mt-1 text-[11px] text-[var(--fg-muted)]">{field.help}</p>}
                  </div>
                )
              })}
            </div>
            {sec.submit_action && (
              <div className="pt-3 border-t border-[var(--border-hairline)] flex flex-wrap items-center justify-between gap-2">
                <div className="text-xs text-[var(--fg-muted)]">
                  {sectionDirtyCount > 0 ? (
                    <span className="inline-flex items-center gap-1.5 text-[var(--status-warn)] font-medium">
                      <span className="h-1.5 w-1.5 rounded-full bg-[var(--status-warn)]" />
                      有 {sectionDirtyCount} 项未保存更改
                    </span>
                  ) : (
                    <span>当前配置已同步</span>
                  )}
                </div>
                <div className="flex items-center gap-2">
                  {sectionDirtyCount > 0 && (
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={busyAction === sec.submit_action}
                      onClick={discardFormChanges}
                    >
                      放弃更改
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant="primary"
                    loading={busyAction === sec.submit_action}
                    onClick={() => submitFormSection(sec)}
                  >
                    保存配置
                  </Button>
                </div>
              </div>
            )}
          </Surface>
        )
      }

      case 'data_table':
      case 'rule_table':
      case 'dry_run_table': {
        const secAction = sec.data_action
        const secError = secAction ? actionErrors[secAction] : undefined
        const secLoading = secAction ? Boolean(loadingActions[secAction]) : false
        if (secError) {
          return (
            <QueryErrorState
              key={sec.id}
              title={sec.title ? `加载「${sec.title}」失败` : '加载表格数据失败'}
              error={secError}
              onRetry={() => setRetryTick(t => t + 1)}
              retrying={secLoading}
            />
          )
        }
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

      {primarySubmitSection && (
        <UnsavedChangesBar
          visible={isDirty}
          count={dirtyFieldKeys.length}
          saving={busyAction === primarySubmitSection.submit_action}
          onSave={() => submitFormSection(primarySubmitSection)}
          onDiscard={discardFormChanges}
          saveText="保存配置"
          discardText="放弃"
        />
      )}

      {guardDialog}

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
          const { btn, bodyOverride, onSuccessSnapshot } = pendingConfirm
          await executeAction(btn, bodyOverride, onSuccessSnapshot)
          setPendingConfirm(null)
        }}
      />
    </div>
  )
}
