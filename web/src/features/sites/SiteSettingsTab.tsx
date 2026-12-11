import { useEffect, useState } from 'react'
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
  Input,
  Label,
  NumberInput,
  Select,
  Switch,
  formatRelativeTime,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import type { SiteAuthStatus, SiteStatisticItem } from '@/lib/api/types'
import {
  getApiFailureMessage,
  normalizeSiteAuthStatus,
} from './siteHelpers'

export interface SiteSettingsTabProps {
  stats: SiteStatisticItem[]
  onTriggerCookieCloudSync: () => void
  cookieCloudSyncing: boolean
}

/**
 * 站点配置 Tab（统一收口：站点认证 + CookieCloud 同步 + 健康与熔断保护），
 * 消除与系统设置页的重复配置，统一使用 NumberInput 与对齐栅格并精简文案。
 */
export function SiteSettingsTab({
  stats,
  onTriggerCookieCloudSync,
  cookieCloudSyncing,
}: SiteSettingsTabProps) {
  const qc = useQueryClient()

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

  // CookieCloud 与站点网络策略
  const [ccHost, setCcHost] = useState('')
  const [ccKey, setCcKey] = useState('')
  const [ccPassword, setCcPassword] = useState('')
  const [ccInterval, setCcInterval] = useState(1440)
  const [ccEnableLocal, setCcEnableLocal] = useState(false)
  const [ccOnlyOnInvalid, setCcOnlyOnInvalid] = useState(true)
  const [globalUa, setGlobalUa] = useState('')
  const [failThreshold, setFailThreshold] = useState(3)

  useEffect(() => {
    const auth = siteAuthQ.data
    if (!auth) return
    if (!authSiteKey) {
      const def = auth.primary_site || auth.available_sites[0]?.site || ''
      if (def) setAuthSiteKey(def)
    }
  }, [siteAuthQ.data, authSiteKey])

  useEffect(() => {
    const env = envQ.data
    if (!env) return
    setCcHost(String(env.COOKIECLOUD_HOST ?? ''))
    setCcKey(String(env.COOKIECLOUD_KEY ?? ''))
    setCcPassword(String(env.COOKIECLOUD_PASSWORD ?? ''))
    setCcInterval(Number(env.COOKIECLOUD_INTERVAL) || 1440)
    setCcEnableLocal(Boolean(env.COOKIECLOUD_ENABLE_LOCAL))
    setGlobalUa(String(env.USER_AGENT ?? ''))
  }, [envQ.data])

  useEffect(() => {
    const sn = siteNetQ.data
    if (!sn || typeof sn !== 'object') return
    if (typeof sn.cookiecloud_only_on_invalid === 'boolean') {
      setCcOnlyOnInvalid(sn.cookiecloud_only_on_invalid)
    }
    if (Number.isFinite(Number(sn.sentinel_fail_threshold)) && Number(sn.sentinel_fail_threshold) > 0) {
      setFailThreshold(Number(sn.sentinel_fail_threshold))
    }
  }, [siteNetQ.data])

  const selectedAuthSpec = useMemoSpec(siteAuthQ.data?.available_sites || [], authSiteKey)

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
    onError: err => toast.error(err instanceof Error ? err.message : '认证失败'),
  })

  const reverifyAuthMut = useMutation({
    mutationFn: async () => {
      const res = await api.post<unknown>('site/auth/reverify')
      const fail = getApiFailureMessage(res, '复验失败')
      if (fail) throw new Error(fail)
      return res
    },
    onSuccess: () => {
      toast.success('站点认证复验通过')
      void qc.invalidateQueries({ queryKey: ['sites', 'auth'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '复验失败'),
  })

  const saveCookieCloudMut = useMutation({
    mutationFn: async () => {
      const [envRes, netRes] = await Promise.all([
        api.post<unknown>('system/env', {
          COOKIECLOUD_HOST: ccHost.trim(),
          COOKIECLOUD_KEY: ccKey.trim(),
          COOKIECLOUD_PASSWORD: ccPassword,
          COOKIECLOUD_INTERVAL: Math.max(5, ccInterval || 1440),
          COOKIECLOUD_ENABLE_LOCAL: ccEnableLocal,
          USER_AGENT: globalUa.trim(),
        }),
        api.post<unknown>('system/setting/SiteNetwork', {
          ...(siteNetQ.data && typeof siteNetQ.data === 'object' ? siteNetQ.data : {}),
          cookiecloud_only_on_invalid: ccOnlyOnInvalid,
          sentinel_fail_threshold: Math.max(1, failThreshold || 3),
        }),
      ])
      const fail = getApiFailureMessage(envRes, '保存失败') || getApiFailureMessage(netRes, '保存失败')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('站点同步与保护配置已保存')
      void qc.invalidateQueries({ queryKey: ['system', 'env'] })
      void qc.invalidateQueries({ queryKey: ['system', 'setting', 'SiteNetwork'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存失败'),
  })

  const saveSentinelMut = useMutation({
    mutationFn: async () => {
      const res = await api.post<unknown>('system/setting/SiteNetwork', {
        ...(siteNetQ.data && typeof siteNetQ.data === 'object' ? siteNetQ.data : {}),
        cookiecloud_only_on_invalid: ccOnlyOnInvalid,
        sentinel_fail_threshold: Math.max(1, failThreshold || 3),
      })
      const fail = getApiFailureMessage(res, '保存失败')
      if (fail) throw new Error(fail)
    },
    onSuccess: () => {
      toast.success('熔断阈值已保存')
      void qc.invalidateQueries({ queryKey: ['system', 'setting', 'SiteNetwork'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存失败'),
  })

  const resetCircuitMut = useMutation({
    mutationFn: async (domain?: string) => {
      const res = await api.post<unknown>('site/circuit/reset', domain ? { domain } : {})
      const fail = getApiFailureMessage(res, '解除熔断失败')
      if (fail) throw new Error(fail)
    },
    onSuccess: (_, domain) => {
      toast.success(domain ? `已解除 ${domain} 熔断` : '已解除全部站点熔断')
      void qc.invalidateQueries({ queryKey: ['sites', 'statistic'] })
    },
    onError: err => toast.error(err instanceof Error ? err.message : '操作失败'),
  })

  const circuitSites = stats.filter(s => s.circuit_open || (s.consecutive_fails || 0) > 0)

  return (
    <div className="space-y-4">
      {/* 行 1：宽屏 7:5 双列（左 CookieCloud 同步｜右站点认证） */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-stretch">
        {/* Card 1: CookieCloud 同步 */}
        <section className="mp-setting-card overflow-hidden xl:col-span-7 flex flex-col">
          <header className="px-[18px] py-3.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-info-soft)] text-[var(--status-info)] inline-flex items-center justify-center shrink-0">
                <KeyRound className="h-[17px] w-[17px]" />
              </div>
              <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)]">CookieCloud 同步</h2>
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="sm" variant="secondary" loading={cookieCloudSyncing} onClick={onTriggerCookieCloudSync}>
                立即同步
              </Button>
              <Button
                size="sm"
                variant="primary"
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
                <Label>服务地址</Label>
                <div className="relative">
                  <Input
                    value={ccHost}
                    onChange={e => setCcHost(e.target.value)}
                    placeholder="https://cookiecloud.example.com"
                    className={`font-mono text-xs mp-privacy ${ccHost ? 'pr-8' : ''}`}
                  />
                  {ccHost && (
                    <button
                      type="button"
                      title="复制服务地址"
                      aria-label="复制服务地址"
                      onClick={() => {
                        void navigator.clipboard?.writeText(ccHost)
                        toast.info('已复制到剪贴板')
                      }}
                      className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
              <div>
                <Label>用户 Key (UUID)</Label>
                <div className="relative">
                  <Input
                    value={ccKey}
                    onChange={e => setCcKey(e.target.value)}
                    placeholder="CookieCloud UUID"
                    className={`font-mono text-xs mp-privacy ${ccKey ? 'pr-8' : ''}`}
                  />
                  {ccKey && (
                    <button
                      type="button"
                      title="复制用户 Key"
                      aria-label="复制用户 Key"
                      onClick={() => {
                        void navigator.clipboard?.writeText(ccKey)
                        toast.info('已复制到剪贴板')
                      }}
                      className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
              <div>
                <Label>端对端密码</Label>
                <div className="relative">
                  <Input
                    type="text"
                    value={ccPassword}
                    onChange={e => setCcPassword(e.target.value)}
                    placeholder="端对端加密密码"
                    className={`font-mono text-xs mp-privacy ${ccPassword ? 'pr-8' : ''}`}
                  />
                  {ccPassword && (
                    <button
                      type="button"
                      title="复制端对端密码"
                      aria-label="复制端对端密码"
                      onClick={() => {
                        void navigator.clipboard?.writeText(ccPassword)
                        toast.info('已复制到剪贴板')
                      }}
                      className="absolute right-1.5 top-1/2 -translate-y-1/2 h-6 w-6 rounded flex items-center justify-center text-[var(--fg-muted)] hover:text-[var(--fg-primary)] hover:bg-[var(--tile-hover-bg)] cursor-pointer transition-colors"
                    >
                      <Copy className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>
              </div>
              <div>
                <Label>同步间隔</Label>
                <NumberInput min={5} unit="分钟" value={ccInterval} onValueChange={setCcInterval} />
              </div>
              <div>
                <Label>全局 User-Agent</Label>
                <Input
                  value={globalUa}
                  onChange={e => setGlobalUa(e.target.value)}
                  placeholder="Mozilla/5.0 ..."
                  className="font-mono text-xs"
                />
              </div>
            </div>

            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
              <label className="mp-switch-card flex items-center justify-between min-h-[38px] px-3.5 cursor-pointer select-none">
                <span className="text-xs font-medium text-[var(--fg-primary)]">启用内置本地 CookieCloud 服务</span>
                <Switch checked={ccEnableLocal} onCheckedChange={setCcEnableLocal} />
              </label>
              <label className="mp-switch-card flex items-center justify-between min-h-[38px] px-3.5 cursor-pointer select-none">
                <span className="text-xs font-medium text-[var(--fg-primary)]">仅在 Cookie 失效时同步覆盖</span>
                <Switch checked={ccOnlyOnInvalid} onCheckedChange={setCcOnlyOnInvalid} />
              </label>
            </div>
          </div>
        </section>

        {/* Card 2: 站点认证 */}
        <section className="mp-setting-card overflow-hidden xl:col-span-5 flex flex-col">
          <header className="px-[18px] py-3.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-3 min-w-0">
              <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--accent-soft)] text-[var(--accent-text)] inline-flex items-center justify-center shrink-0">
                <ShieldCheck className="h-[17px] w-[17px]" />
              </div>
              <div className="min-w-0">
                <div className="flex items-center gap-2 flex-wrap">
                  <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)]">站点认证</h2>
                  <Badge tone={siteAuthQ.data?.authenticated ? 'ok' : 'warn'}>
                    {siteAuthQ.data?.authenticated ? `Lv.${siteAuthQ.data.auth_level} 已认证` : '未认证'}
                  </Badge>
                  {siteAuthQ.data?.in_grace_period && <Badge tone="warn">离线宽限中</Badge>}
                </div>
                {siteAuthQ.data?.primary_site && (
                  <div className="text-[11px] text-[var(--fg-muted)] font-mono mt-0.5 truncate">
                    {siteAuthQ.data.primary_site}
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
                variant="primary"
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
              <Label>认证站点</Label>
              <Select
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
            {selectedAuthSpec?.params.map(p => (
              <div key={p.key}>
                <Label>{p.label}</Label>
                <Input
                  type="text"
                  value={authParams[p.key] || ''}
                  onChange={e => setAuthParams(prev => ({ ...prev, [p.key]: e.target.value }))}
                  placeholder={p.placeholder || `输入 ${p.label}`}
                  className="font-mono text-xs mp-privacy"
                />
              </div>
            ))}
          </div>
        </section>
      </div>

      {/* 行 2：健康与熔断保护（左阈值配置｜右异常熔断列表，彻底消除大片空荡） */}
      <section className="mp-setting-card overflow-hidden">
        <header className="px-[18px] py-3.5 border-b border-[var(--mp-hairline)] flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3 min-w-0">
            <div className="h-[34px] w-[34px] rounded-[9px] bg-[var(--status-warn-soft)] text-[var(--status-warn)] inline-flex items-center justify-center shrink-0">
              <ShieldAlert className="h-[17px] w-[17px]" />
            </div>
            <div className="flex items-center gap-2">
              <h2 className="text-[14.5px] font-semibold text-[var(--fg-primary)]">健康与熔断保护</h2>
              <Badge tone={circuitSites.length > 0 ? 'err' : 'ok'}>
                {circuitSites.length > 0 ? `${circuitSites.length} 异常` : '全部正常'}
              </Badge>
            </div>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <Button
              size="sm"
              variant="secondary"
              disabled={circuitSites.length === 0}
              loading={resetCircuitMut.isPending}
              onClick={() => resetCircuitMut.mutate(undefined)}
            >
              <RotateCcw className="h-3.5 w-3.5" />
              全部解除
            </Button>
            <Button
              size="sm"
              variant="primary"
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
            <Label>连续失败熔断阈值</Label>
            <NumberInput min={1} max={20} unit="次" value={failThreshold} onValueChange={setFailThreshold} />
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
                    <div className="flex items-center gap-2">
                      <span className="font-mono font-medium text-[var(--fg-primary)]">{st.domain}</span>
                      {st.circuit_open && <Badge tone="err">熔断中</Badge>}
                      <span className="text-[var(--fg-muted)] tabular-nums">连续失败 {st.consecutive_fails ?? 0} 次</span>
                    </div>
                    {st.last_error && (
                      <div className="mt-0.5 text-[11px] text-[var(--status-err)] truncate">{st.last_error}</div>
                    )}
                  </div>
                  <Button size="xs" variant="secondary" onClick={() => resetCircuitMut.mutate(st.domain)}>
                    解除
                  </Button>
                </div>
              ))}
            </div>
          )}
        </div>
      </section>
    </div>
  )
}

function useMemoSpec<T extends { site: string }>(list: T[], key: string): T | null {
  return list.find(s => s.site === key) || null
}
