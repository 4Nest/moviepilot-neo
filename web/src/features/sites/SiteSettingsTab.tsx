import { useEffect, useId, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Copy,
  KeyRound,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldAlert,
  ShieldCheck,
} from 'lucide-react'
import {
  Badge,
  Button,
  ConfirmDialog,
  Input,
  Label,
  NumberInput,
  Select,
  Switch,
  UnsavedChangesBar,
  cn,
  formatRelativeTime,
  toast,
  useUnsavedGuard,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { copyTextToClipboard } from '@/lib/clipboard'
import type { SiteAuthStatus, SiteStatisticItem } from '@/lib/api/types'
import {
  getApiFailureMessage,
  normalizeSiteAuthStatus,
} from './siteHelpers'

export interface SiteSettingsTabProps {
  stats: SiteStatisticItem[]
  onTriggerCookieCloudSync: () => void
  cookieCloudSyncing: boolean
  onRegisterConfirmLeave?: (fn: ((proceed: () => void) => void) | null) => void
}

const INLINE_COPY_BTN_CLS =
  'mp-touch-target absolute right-1 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors focus-visible:outline-2 focus-visible:outline-[var(--accent-primary)] focus-visible:outline-offset-1'

/**
 * 站点配置 Tab（统一收口：站点认证 + CookieCloud 同步 + 健康与熔断保护）：
 * - CookieCloud 卡与熔断保护卡彻底解耦，各自只提交本卡字段，杜绝跨卡串写；
 * - 接入 useUnsavedGuard 与底部 UnsavedChangesBar 统一护栏，严格收敛同屏 primary 按钮数量；
 * - 全部敏感凭据/主认证站/熔断域名与报错均纳入 .mp-privacy 保护。
 */
export function SiteSettingsTab({
  stats,
  onTriggerCookieCloudSync,
  cookieCloudSyncing,
  onRegisterConfirmLeave,
}: SiteSettingsTabProps) {
  const qc = useQueryClient()
  const formId = useId()

  const siteAuthQ = useQuery({
    queryKey: ['sites', 'auth'],
    queryFn: async () => {
      try {
        const res = await api.get<SiteAuthStatus>('site/auth')
        return normalizeSiteAuthStatus(res)
      } catch {
        return null
      }
    },
  })

  const envQ = useQuery({
    queryKey: ['system', 'env', 'site-setting'],
    queryFn: async () => {
      try {
        const res = await api.get<{ data?: Record<string, any> } | Record<string, any>>('system/env', {
          reveal: 'all',
        })
        return (res && 'data' in res && res.data ? res.data : res) as Record<string, any>
      } catch {
        return {}
      }
    },
  })

  const siteNetQ = useQuery({
    queryKey: ['system', 'setting', 'SiteNetwork'],
    queryFn: async () => {
      try {
        const res: any = await api.get('system/setting/SiteNetwork')
        return (res?.data?.value ?? res?.data ?? res ?? {}) as Record<string, any>
      } catch {
        return {}
      }
    },
  })

  // 站点认证
  const [authSiteKey, setAuthSiteKey] = useState('')
  const [authParams, setAuthParams] = useState<Record<string, string>>({})

  // CookieCloud 同步卡字段
  const [ccHost, setCcHost] = useState('')
  const [ccKey, setCcKey] = useState('')
  const [ccPassword, setCcPassword] = useState('')
  const [ccInterval, setCcInterval] = useState(1440)
  const [ccOnlyOnInvalid, setCcOnlyOnInvalid] = useState(true)
  const [globalUa, setGlobalUa] = useState('')

  // 健康与熔断保护卡字段
  const [failThreshold, setFailThreshold] = useState(3)
  const [resetAllConfirmOpen, setResetAllConfirmOpen] = useState(false)

  // 服务端基线值（用于精确计算各卡脏态与「放弃」回滚）
  const baseline = useMemo(() => {
    const env = envQ.data || {}
    const sn = siteNetQ.data && typeof siteNetQ.data === 'object' ? siteNetQ.data : {}
    return {
      ccHost: String(env.COOKIECLOUD_HOST ?? ''),
      ccKey: String(env.COOKIECLOUD_KEY ?? ''),
      ccPassword: String(env.COOKIECLOUD_PASSWORD ?? ''),
      ccInterval: Number(env.COOKIECLOUD_INTERVAL) || 1440,
      globalUa: String(env.USER_AGENT ?? ''),
      ccOnlyOnInvalid:
        typeof sn.cookiecloud_only_on_invalid === 'boolean'
          ? sn.cookiecloud_only_on_invalid
          : typeof env.COOKIECLOUD_ONLY_ON_INVALID === 'boolean'
            ? env.COOKIECLOUD_ONLY_ON_INVALID
            : true,
      failThreshold:
        Number.isFinite(Number(sn.sentinel_fail_threshold)) && Number(sn.sentinel_fail_threshold) > 0
          ? Number(sn.sentinel_fail_threshold)
          : 3,
    }
  }, [envQ.data, siteNetQ.data])

  useEffect(() => {
    const auth = siteAuthQ.data
    if (!auth) return
    if (!authSiteKey) {
      const def = auth.primary_site || auth.available_sites[0]?.site || ''
      if (def) setAuthSiteKey(def)
    }
  }, [siteAuthQ.data, authSiteKey])

  useEffect(() => {
    if (!envQ.data) return
    setCcHost(baseline.ccHost)
    setCcKey(baseline.ccKey)
    setCcPassword(baseline.ccPassword)
    setCcInterval(baseline.ccInterval)
    setGlobalUa(baseline.globalUa)
  }, [envQ.data, baseline.ccHost, baseline.ccKey, baseline.ccPassword, baseline.ccInterval, baseline.globalUa])

  useEffect(() => {
    if (!siteNetQ.data) return
    setCcOnlyOnInvalid(baseline.ccOnlyOnInvalid)
    setFailThreshold(baseline.failThreshold)
  }, [siteNetQ.data, baseline.ccOnlyOnInvalid, baseline.failThreshold])

  const selectedAuthSpec = useMemo(() => {
    const list = siteAuthQ.data?.available_sites || []
    return list.find(s => s.site === authSiteKey) || null
  }, [siteAuthQ.data?.available_sites, authSiteKey])

  const dataReady = Boolean(envQ.data && siteNetQ.data)

  const ccDirtyCount = useMemo(() => {
    if (!dataReady) return 0
    let n = 0
    if (ccHost.trim() !== baseline.ccHost.trim()) n += 1
    if (ccKey.trim() !== baseline.ccKey.trim()) n += 1
    if (ccPassword !== baseline.ccPassword) n += 1
    if ((ccInterval || 1440) !== baseline.ccInterval) n += 1
    if (globalUa.trim() !== baseline.globalUa.trim()) n += 1
    if (ccOnlyOnInvalid !== baseline.ccOnlyOnInvalid) n += 1
    return n
  }, [dataReady, ccHost, ccKey, ccPassword, ccInterval, globalUa, ccOnlyOnInvalid, baseline])

  const sentinelDirtyCount = useMemo(() => {
    if (!dataReady) return 0
    return (failThreshold || 3) !== baseline.failThreshold ? 1 : 0
  }, [dataReady, failThreshold, baseline.failThreshold])

  const totalDirtyCount = ccDirtyCount + sentinelDirtyCount
  const isDirty = totalDirtyCount > 0

  const { confirmLeave, guardDialog } = useUnsavedGuard(isDirty, { count: totalDirtyCount })

  useEffect(() => {
    onRegisterConfirmLeave?.(confirmLeave)
    return () => {
      onRegisterConfirmLeave?.(null)
    }
  }, [confirmLeave, onRegisterConfirmLeave])

  const handleDiscardAll = () => {
    setCcHost(baseline.ccHost)
    setCcKey(baseline.ccKey)
    setCcPassword(baseline.ccPassword)
    setCcInterval(baseline.ccInterval)
    setGlobalUa(baseline.globalUa)
    setCcOnlyOnInvalid(baseline.ccOnlyOnInvalid)
    setFailThreshold(baseline.failThreshold)
  }

  const siteAuthMut = useMutation({
    mutationFn: async () => {
      if (!authSiteKey) throw new Error('请选择认证站点')
      const res = await api.post<unknown>('site/auth', {
        site: authSiteKey,
        params: authParams,
      })
      const fail = getApiFailureMessage(res, '站点认证失败')
      if (fail) throw new Error(fail)
      return res
    },
    onSuccess: () => {
      toast.success('站点认证已通过')
      void qc.invalidateQueries({ queryKey: ['sites', 'auth'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '站点认证失败，请核对凭据后重试'),
  })

  const reverifyAuthMut = useMutation({
    mutationFn: async () => {
      const res = await api.post<unknown>('site/auth/reverify')
      const fail = getApiFailureMessage(res, '站点认证复验失败，请稍后重试')
      if (fail) throw new Error(fail)
      return res
    },
    onSuccess: () => {
      toast.success('站点认证复验通过')
      void qc.invalidateQueries({ queryKey: ['sites', 'auth'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '站点认证复验失败，请稍后重试'),
  })

  // CookieCloud 同步卡独立保存：绝不写入未保存的 sentinel_fail_threshold
  const saveCookieCloudMut = useMutation({
    mutationFn: async () => {
      const serverNet = siteNetQ.data && typeof siteNetQ.data === 'object' ? siteNetQ.data : {}
      const [envRes, netRes] = await Promise.all([
        api.post<unknown>('system/env', {
          COOKIECLOUD_HOST: ccHost.trim(),
          COOKIECLOUD_KEY: ccKey.trim(),
          COOKIECLOUD_PASSWORD: ccPassword,
          COOKIECLOUD_INTERVAL: Math.max(5, ccInterval || 1440),
          COOKIECLOUD_ONLY_ON_INVALID: ccOnlyOnInvalid,
          USER_AGENT: globalUa.trim(),
        }),
        api.post<unknown>('system/setting/SiteNetwork', {
          ...serverNet,
          cookiecloud_only_on_invalid: ccOnlyOnInvalid,
        }),
      ])
      const fail =
        getApiFailureMessage(envRes, '保存 CookieCloud 配置失败，请稍后重试') ||
        getApiFailureMessage(netRes, '保存 CookieCloud 覆盖策略失败，请稍后重试')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('CookieCloud 同步配置已保存')
      void qc.invalidateQueries({ queryKey: ['system', 'env'] })
      void qc.invalidateQueries({ queryKey: ['system', 'setting', 'SiteNetwork'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存 CookieCloud 配置失败，请稍后重试'),
  })

  // 健康与熔断保护卡独立保存：绝不写入未保存的 cookiecloud_only_on_invalid
  const saveSentinelMut = useMutation({
    mutationFn: async () => {
      const serverNet = siteNetQ.data && typeof siteNetQ.data === 'object' ? siteNetQ.data : {}
      const res = await api.post<unknown>('system/setting/SiteNetwork', {
        ...serverNet,
        sentinel_fail_threshold: Math.max(1, failThreshold || 3),
      })
      const fail = getApiFailureMessage(res, '保存熔断阈值失败，请稍后重试')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('熔断阈值已保存')
      void qc.invalidateQueries({ queryKey: ['system', 'setting', 'SiteNetwork'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存熔断阈值失败，请稍后重试'),
  })

  // 底部 UnsavedChangesBar 统一保存全部脏卡（合并单次 SiteNetwork 提交，避免并发覆写）
  const saveAllDirtyMut = useMutation({
    mutationFn: async () => {
      const serverNet = siteNetQ.data && typeof siteNetQ.data === 'object' ? siteNetQ.data : {}
      const tasks: Array<Promise<{ res: unknown; fallback: string }>> = []
      const nextNet: Record<string, unknown> = { ...serverNet }
      let needUpdateNet = false

      if (ccDirtyCount > 0) {
        tasks.push(
          api
            .post<unknown>('system/env', {
              COOKIECLOUD_HOST: ccHost.trim(),
              COOKIECLOUD_KEY: ccKey.trim(),
              COOKIECLOUD_PASSWORD: ccPassword,
              COOKIECLOUD_INTERVAL: Math.max(5, ccInterval || 1440),
              COOKIECLOUD_ONLY_ON_INVALID: ccOnlyOnInvalid,
              USER_AGENT: globalUa.trim(),
            })
            .then(res => ({ res, fallback: '保存 CookieCloud 配置失败，请稍后重试' })),
        )
        nextNet.cookiecloud_only_on_invalid = ccOnlyOnInvalid
        needUpdateNet = true
      }

      if (sentinelDirtyCount > 0) {
        nextNet.sentinel_fail_threshold = Math.max(1, failThreshold || 3)
        needUpdateNet = true
      }

      if (needUpdateNet) {
        tasks.push(
          api
            .post<unknown>('system/setting/SiteNetwork', nextNet)
            .then(res => ({ res, fallback: '保存站点网络保护配置失败，请稍后重试' })),
        )
      }

      const settled = await Promise.all(tasks)
      for (const item of settled) {
        const fail = getApiFailureMessage(item.res, item.fallback)
        if (fail) throw new Error(fail)
      }
    },
    onSuccess: () => {
      toast.success('站点配置已全部保存')
      void qc.invalidateQueries({ queryKey: ['system', 'env'] })
      void qc.invalidateQueries({ queryKey: ['system', 'setting', 'SiteNetwork'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存站点配置失败，请稍后重试'),
  })

  const resetCircuitMut = useMutation({
    mutationFn: async (domain?: string) => {
      const res = await api.post<unknown>('site/circuit/reset', domain ? { domain } : {})
      const fail = getApiFailureMessage(res, '解除站点熔断失败，请稍后重试')
      if (fail) throw new Error(fail)
    },
    onSuccess: (_, domain) => {
      toast.success(domain ? `已解除 ${domain} 熔断` : '已解除全部站点熔断')
      if (!domain) setResetAllConfirmOpen(false)
      void qc.invalidateQueries({ queryKey: ['sites', 'statistic'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '解除站点熔断失败，请稍后重试'),
  })

  const circuitSites = stats.filter(s => s.circuit_open || (s.consecutive_fails || 0) > 0)
  const savingAny = saveCookieCloudMut.isPending || saveSentinelMut.isPending || saveAllDirtyMut.isPending
  const hasAuthParamInput = Object.values(authParams).some(v => v.trim().length > 0)

  return (
    <div className="space-y-4">
      {/* 行 1：宽屏 7:5 双列（左 CookieCloud 同步｜右站点认证） */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-stretch">
        {/* Card 1: CookieCloud 同步 */}
        <section className="mp-setting-card overflow-hidden xl:col-span-7 flex flex-col">
          <header className="px-[18px] py-3.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-info-soft)] text-[var(--status-info)] inline-flex items-center justify-center shrink-0">
                <KeyRound className="h-[17px] w-[17px]" aria-hidden="true" />
              </div>
              <div className="flex items-center gap-2 min-w-0">
                <h2 className="text-sm font-semibold text-[var(--fg-primary)]">CookieCloud 同步</h2>
                {ccDirtyCount > 0 && <Badge tone="warn">未保存</Badge>}
              </div>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="sm" variant="secondary" loading={cookieCloudSyncing} onClick={onTriggerCookieCloudSync}>
                立即同步
              </Button>
              <Button
                size="sm"
                variant="secondary"
                disabled={savingAny}
                loading={saveCookieCloudMut.isPending}
                onClick={() => saveCookieCloudMut.mutate()}
              >
                <Save className="h-3.5 w-3.5" />
                保存
              </Button>
            </div>
          </header>

          <div className="p-[18px] space-y-4 flex-1">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <div className="sm:col-span-2">
                <Label htmlFor={`${formId}-cc-host`}>服务地址</Label>
                <div className="relative">
                  <Input
                    id={`${formId}-cc-host`}
                    type="text"
                    value={ccHost}
                    onChange={e => setCcHost(e.target.value)}
                    placeholder="https://cookiecloud.example.com"
                    className={cn('font-mono text-xs mp-privacy', ccHost && 'pr-8')}
                  />
                  {ccHost && (
                    <button
                      type="button"
                      title="复制服务地址"
                      aria-label="复制服务地址"
                      onClick={async () => {
                        const ok = await copyTextToClipboard(ccHost)
                        if (ok) toast.info('已复制服务地址')
                        else toast.error('复制服务地址失败，请手动选中复制')
                      }}
                      className={INLINE_COPY_BTN_CLS}
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
              <div>
                <Label htmlFor={`${formId}-cc-key`}>用户 Key (UUID)</Label>
                <div className="relative">
                  <Input
                    id={`${formId}-cc-key`}
                    type="text"
                    value={ccKey}
                    onChange={e => setCcKey(e.target.value)}
                    placeholder="CookieCloud UUID"
                    className={cn('font-mono text-xs mp-privacy', ccKey && 'pr-8')}
                  />
                  {ccKey && (
                    <button
                      type="button"
                      title="复制用户 Key"
                      aria-label="复制用户 Key"
                      onClick={async () => {
                        const ok = await copyTextToClipboard(ccKey)
                        if (ok) toast.info('已复制用户 Key')
                        else toast.error('复制用户 Key 失败，请手动选中复制')
                      }}
                      className={INLINE_COPY_BTN_CLS}
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
              <div>
                <Label htmlFor={`${formId}-cc-password`}>端对端密码</Label>
                <div className="relative">
                  <Input
                    id={`${formId}-cc-password`}
                    type="text"
                    value={ccPassword}
                    onChange={e => setCcPassword(e.target.value)}
                    placeholder="端对端加密密码"
                    className={cn('font-mono text-xs mp-privacy', ccPassword && 'pr-8')}
                  />
                  {ccPassword && (
                    <button
                      type="button"
                      title="复制端对端密码"
                      aria-label="复制端对端密码"
                      onClick={async () => {
                        const ok = await copyTextToClipboard(ccPassword)
                        if (ok) toast.info('已复制端对端密码')
                        else toast.error('复制端对端密码失败，请手动选中复制')
                      }}
                      className={INLINE_COPY_BTN_CLS}
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
              <div>
                <Label htmlFor={`${formId}-cc-interval`}>同步间隔</Label>
                <NumberInput id={`${formId}-cc-interval`} min={5} unit="分钟" value={ccInterval} onValueChange={setCcInterval} />
              </div>
              <div>
                <Label htmlFor={`${formId}-global-ua`}>全局 User-Agent</Label>
                <Input
                  id={`${formId}-global-ua`}
                  value={globalUa}
                  onChange={e => setGlobalUa(e.target.value)}
                  placeholder="Mozilla/5.0 ..."
                  className="font-mono text-xs"
                />
              </div>
            </div>

            <div>
              <div className="mp-switch-card flex items-center justify-between min-h-[38px] px-3.5">
                <label
                  htmlFor={`${formId}-cc-only-invalid`}
                  className="text-xs font-medium text-[var(--fg-primary)] cursor-pointer select-none flex-1"
                >
                  仅在 Cookie 失效时同步覆盖
                </label>
                <Switch
                  id={`${formId}-cc-only-invalid`}
                  checked={ccOnlyOnInvalid}
                  onCheckedChange={setCcOnlyOnInvalid}
                />
              </div>
            </div>
          </div>
        </section>

        {/* Card 2: 站点认证 */}
        <section className="mp-setting-card overflow-hidden xl:col-span-5 flex flex-col">
          <header className="px-[18px] py-3.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                <ShieldCheck className="h-[17px] w-[17px]" aria-hidden="true" />
              </div>
              <div className="min-w-0">
                <div className="flex items-center gap-2 flex-wrap">
                  <h2 className="text-sm font-semibold text-[var(--fg-primary)]">站点认证</h2>
                  <Badge tone={siteAuthQ.data?.authenticated ? 'ok' : 'warn'}>
                    {siteAuthQ.data?.authenticated ? `Lv.${siteAuthQ.data.auth_level} 已认证` : '未认证'}
                  </Badge>
                  {siteAuthQ.data?.in_grace_period && <Badge tone="warn">离线宽限中</Badge>}
                </div>
                {siteAuthQ.data?.primary_site && (
                  <div className="text-[11px] text-[var(--fg-muted)] tabular-nums mt-0.5 truncate">
                    <span className="mp-privacy">{siteAuthQ.data.primary_site}</span>
                    {siteAuthQ.data.last_verified_at ? ` · ${formatRelativeTime(siteAuthQ.data.last_verified_at)}` : ''}
                  </div>
                )}
              </div>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button
                size="sm"
                variant="secondary"
                loading={reverifyAuthMut.isPending}
                onClick={() => reverifyAuthMut.mutate()}
              >
                <RefreshCw className="h-3.5 w-3.5" />
                复验
              </Button>
              <Button
                size="sm"
                variant={!isDirty && hasAuthParamInput ? 'primary' : 'secondary'}
                disabled={!authSiteKey}
                loading={siteAuthMut.isPending}
                onClick={() => siteAuthMut.mutate()}
              >
                <CheckCircle2 className="h-3.5 w-3.5" />
                提交认证
              </Button>
            </div>
          </header>

          <div className="p-[18px] space-y-3.5 flex-1">
            <div>
              <Label htmlFor={`${formId}-auth-site`}>认证站点</Label>
              <Select
                id={`${formId}-auth-site`}
                value={authSiteKey}
                onValueChange={v => {
                  setAuthSiteKey(v)
                  setAuthParams({})
                }}
                placeholder="选择支持的认证站点"
                options={(siteAuthQ.data?.available_sites || []).map(s => ({
                  value: s.site,
                  label: s.name || s.site,
                }))}
              />
            </div>
            {selectedAuthSpec?.params.map(p => {
              const val = authParams[p.key] || ''
              return (
                <div key={p.key}>
                  <Label htmlFor={`${formId}-auth-param-${p.key}`}>{p.label}</Label>
                  <div className="relative">
                    <Input
                      id={`${formId}-auth-param-${p.key}`}
                      type="text"
                      value={val}
                      onChange={e => setAuthParams(prev => ({ ...prev, [p.key]: e.target.value }))}
                      placeholder={p.placeholder || `输入 ${p.label}`}
                      className={cn('font-mono text-xs mp-privacy', val && 'pr-8')}
                    />
                    {val && (
                      <button
                        type="button"
                        title={`复制 ${p.label}`}
                        aria-label={`复制 ${p.label}`}
                        onClick={async () => {
                          const ok = await copyTextToClipboard(val)
                          if (ok) toast.info(`已复制 ${p.label}`)
                          else toast.error(`复制 ${p.label} 失败，请手动选中复制`)
                        }}
                        className={INLINE_COPY_BTN_CLS}
                      >
                        <Copy className="h-3.5 w-3.5" />
                      </button>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        </section>
      </div>

      {/* 行 2：健康与熔断保护（左阈值配置｜右异常熔断列表） */}
      <section className="mp-setting-card overflow-hidden">
        <header className="px-[18px] py-3.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3 min-w-0">
            <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] inline-flex items-center justify-center shrink-0">
              <ShieldAlert className="h-[17px] w-[17px]" aria-hidden="true" />
            </div>
            <div className="flex items-center gap-2 flex-wrap">
              <h2 className="text-sm font-semibold text-[var(--fg-primary)]">健康与熔断保护</h2>
              <Badge tone={circuitSites.length > 0 ? 'err' : 'ok'}>
                {circuitSites.length > 0 ? `${circuitSites.length} 异常` : '全部正常'}
              </Badge>
              {sentinelDirtyCount > 0 && <Badge tone="warn">未保存</Badge>}
            </div>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <Button
              size="sm"
              variant="secondary"
              disabled={circuitSites.length === 0 || resetCircuitMut.isPending}
              onClick={() => setResetAllConfirmOpen(true)}
            >
              <RotateCcw className="h-3.5 w-3.5" />
              全部解除
            </Button>
            <Button
              size="sm"
              variant="secondary"
              disabled={savingAny}
              loading={saveSentinelMut.isPending}
              onClick={() => saveSentinelMut.mutate()}
            >
              <Save className="h-3.5 w-3.5" />
              保存
            </Button>
          </div>
        </header>

        <div className="p-[18px] grid grid-cols-1 lg:grid-cols-[240px_1fr] gap-4 items-end">
          <div>
            <Label htmlFor={`${formId}-fail-threshold`}>连续失败熔断阈值</Label>
            <NumberInput
              id={`${formId}-fail-threshold`}
              min={1}
              max={20}
              unit="次"
              value={failThreshold}
              onValueChange={setFailThreshold}
            />
          </div>

          {circuitSites.length === 0 ? (
            <div className="mp-well h-8.5 px-3.5 flex items-center text-xs text-[var(--fg-muted)]">
              当前无异常或熔断站点，全部启用站运行健康
            </div>
          ) : (
            <div className="mp-well divide-y divide-[var(--mp-hairline)] overflow-hidden max-h-[260px] overflow-y-auto">
              {circuitSites.map(st => (
                <div key={st.domain} className="px-3.5 py-2.5 flex items-center justify-between gap-3 text-xs">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="font-mono font-medium text-[var(--fg-primary)] mp-privacy">{st.domain}</span>
                      {st.circuit_open && <Badge tone="err">熔断中</Badge>}
                      <span className="text-[var(--fg-muted)] tabular-nums">连续失败 {st.consecutive_fails ?? 0} 次</span>
                    </div>
                    {st.last_error && (
                      <div className="mt-0.5 text-[11px] text-[var(--status-err)] truncate mp-privacy">
                        {st.last_error}
                      </div>
                    )}
                  </div>
                  <Button
                    size="xs"
                    variant="secondary"
                    loading={resetCircuitMut.isPending && resetCircuitMut.variables === st.domain}
                    onClick={() => resetCircuitMut.mutate(st.domain)}
                    className="mp-touch-target shrink-0"
                  >
                    解除
                  </Button>
                </div>
              ))}
            </div>
          )}
        </div>
      </section>

      {/* 吸底未保存更改条（唯一 primary 主保存按钮） */}
      <UnsavedChangesBar
        visible={isDirty}
        count={totalDirtyCount}
        saving={savingAny}
        onSave={() => saveAllDirtyMut.mutate()}
        onDiscard={handleDiscardAll}
      />

      {/* 路由 / 切 Tab 未保存护栏弹窗 */}
      {guardDialog}

      {/* 「全部解除」熔断二次确认 */}
      <ConfirmDialog
        open={resetAllConfirmOpen}
        onOpenChange={setResetAllConfirmOpen}
        title="解除全部站点熔断？"
        description={`将清空当前 ${circuitSites.length} 个异常/熔断站点的连续失败计数与熔断保护锁，站点会立即恢复参与搜索与订阅。`}
        confirmText="确认解除"
        cancelText="取消"
        tone="danger"
        loading={resetCircuitMut.isPending}
        onConfirm={() => resetCircuitMut.mutate(undefined)}
      />
    </div>
  )
}
