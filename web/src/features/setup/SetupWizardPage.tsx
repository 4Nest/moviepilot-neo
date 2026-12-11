import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ArrowLeft, ArrowRight, Check, CheckCircle2, Cloud, Download, ShieldCheck, Sparkles, Zap } from 'lucide-react'
import { Badge, Button, InlineNote, Input, Label, Select, Surface, Switch, cn, toast } from '@/design-system'
import { api } from '@/lib/api/client'

const RECESSED_WELL =
  'rounded-[10px] bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_3.5%,transparent))]'

const STEPS = [
  { id: 1, title: '站点与网络', icon: ShieldCheck },
  { id: 2, title: '云盘与下载器', icon: Cloud },
  { id: 3, title: '媒体服与反代', icon: Zap },
  { id: 4, title: '规则与完成', icon: Sparkles },
]

export default function SetupWizardPage() {
  const navigate = useNavigate()
  const [step, setStep] = useState(1)
  const [saving, setSaving] = useState(false)
  const [submitError, setSubmitError] = useState('')

  const [form, setForm] = useState({
    proxy_host: '',
    auth_site: 'audiences',
    u115_channel: 'cookie_first',
    qb_host: 'http://127.0.0.1:8080',
    emby_host: 'http://127.0.0.1:8096',
    neowarp_enabled: true,
    neowarp_port: '8097',
    emby_delete_confirm: true,
    filter_preset: '4k_dv_remux',
  })

  const setField = (k: keyof typeof form, v: any) => {
    setSubmitError('')
    setForm(prev => ({ ...prev, [k]: v }))
  }

  const finishSetup = async () => {
    setSaving(true)
    setSubmitError('')
    try {
      const res = await api.post<{ success?: boolean; message?: string }>('system/setting/SetupWizard', form)
      if (res && typeof res === 'object' && res.success === false) {
        const msg = res.message?.trim() || '保存初始化配置失败，请检查后端服务状态后重试'
        setSubmitError(msg)
        toast.error(msg)
        return
      }
      toast.success('初始化完成')
      navigate('/', { replace: true })
    } catch (err) {
      const msg = err instanceof Error && err.message ? err.message : '保存初始化配置失败，请检查网络或后端服务后重试'
      setSubmitError(msg)
      toast.error(msg)
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="min-h-screen bg-[var(--bg-canvas)] text-[var(--fg-primary)] py-10 px-4">
      <div className="max-w-2xl mx-auto space-y-5">
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2.5">
            <img src="/icons/logo.png" alt="MoviePilot Neo" className="h-8 w-8 object-contain" />
            <h1 className="text-[18px] font-semibold tracking-[-0.015em]">初始化设置</h1>
          </div>
          <Badge tone="accent" className="font-mono">
            {step} / 4
          </Badge>
        </div>

        {/* 步骤指示条（无框瓦片，仅当前步亮主色描边） */}
        <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
          {STEPS.map(s => {
            const Icon = s.icon
            const active = step === s.id
            const done = step > s.id
            return (
              <button
                key={s.id}
                type="button"
                onClick={() => setStep(s.id)}
                className={cn(
                  'rounded-[10px] border px-3 py-2.5 text-left transition-colors cursor-pointer',
                  active
                    ? 'bg-[var(--accent-soft)] border-[var(--accent-primary)]/50 text-[var(--fg-primary)]'
                    : done
                      ? 'bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_4%,transparent))] border-transparent text-[var(--fg-primary)]'
                      : 'bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_3%,transparent))] border-transparent text-[var(--fg-muted)] hover:text-[var(--fg-secondary)]',
                )}
              >
                <div className="flex items-center justify-between">
                  <Icon className="h-3.5 w-3.5" />
                  {done && <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" />}
                </div>
                <div className="mt-1.5 text-xs font-medium truncate">{s.title}</div>
              </button>
            )
          })}
        </div>

        <Surface padding="lg" className="space-y-5">
          {step === 1 && (
            <div className="space-y-4">
              <h2 className="text-[14px] font-semibold">站点认证与网络</h2>
              <div>
                <Label>主认证站点</Label>
                <Input value={form.auth_site} onChange={e => setField('auth_site', e.target.value)} />
              </div>
              <div>
                <Label>网络代理</Label>
                <Input value={form.proxy_host} onChange={e => setField('proxy_host', e.target.value)} placeholder="http://127.0.0.1:7890（可选）" className="font-mono text-xs" />
              </div>
            </div>
          )}

          {step === 2 && (
            <div className="space-y-4">
              <h2 className="text-[14px] font-semibold">115 云盘与下载器</h2>
              <div>
                <Label>115 直链策略</Label>
                <Select
                  value={form.u115_channel}
                  onValueChange={v => setField('u115_channel', v)}
                  options={[
                    { value: 'cookie_first', label: 'Cookie 优先，OpenAPI 兜底' },
                    { value: 'openapi_only', label: '仅 OpenAPI' },
                  ]}
                />
              </div>
              <div>
                <Label>下载器地址</Label>
                <div className="flex items-center gap-2">
                  <Download className="h-4 w-4 text-[var(--fg-muted)] shrink-0" />
                  <Input value={form.qb_host} onChange={e => setField('qb_host', e.target.value)} placeholder="http://127.0.0.1:8080" className="font-mono text-xs" />
                </div>
              </div>
            </div>
          )}

          {step === 3 && (
            <div className="space-y-4">
              <h2 className="text-[14px] font-semibold">媒体服务器与 302 反代</h2>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-3.5">
                <div className="sm:col-span-2">
                  <Label>Emby / Jellyfin 地址</Label>
                  <Input value={form.emby_host} onChange={e => setField('emby_host', e.target.value)} className="font-mono text-xs" />
                </div>
                <div>
                  <Label>反代端口</Label>
                  <Input value={form.neowarp_port} onChange={e => setField('neowarp_port', e.target.value)} className="font-mono" />
                </div>
              </div>
              <div className={cn(RECESSED_WELL, 'flex items-center justify-between gap-3 px-3.5 py-2.5')}>
                <div>
                  <div className="text-xs font-medium text-[var(--fg-primary)]">启用 302 直链反代</div>
                  <div className="text-[11px] text-[var(--fg-muted)]">支持预热与直连起播</div>
                </div>
                <Switch checked={form.neowarp_enabled} onCheckedChange={v => setField('neowarp_enabled', v)} />
              </div>
              <div className={cn(RECESSED_WELL, 'flex items-center justify-between gap-3 px-3.5 py-2.5')}>
                <div>
                  <div className="text-xs font-medium text-[var(--fg-primary)]">Emby 删片二次确认</div>
                  <div className="text-[11px] text-[var(--fg-muted)]">防止误删云端源文件</div>
                </div>
                <Switch checked={form.emby_delete_confirm} onCheckedChange={v => setField('emby_delete_confirm', v)} />
              </div>
            </div>
          )}

          {step === 4 && (
            <div className="space-y-4">
              <h2 className="text-[14px] font-semibold">默认过滤规则</h2>
              <div>
                <Label>默认洗版预设</Label>
                <Select
                  value={form.filter_preset}
                  onValueChange={v => setField('filter_preset', v)}
                  options={[
                    { value: '4k_dv_remux', label: '4K 画质优先（REMUX / DVP8 / 中字）' },
                    { value: 'webdl_fast', label: '追更优先（WEB-DL 1080p/2160p）' },
                    { value: 'compact_1080p', label: '轻量收藏（1080p x265）' },
                  ]}
                />
              </div>
              <div className="rounded-[10px] bg-[var(--status-ok-soft)] p-3.5 flex items-center gap-2.5 text-xs text-[var(--fg-primary)]">
                <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)] shrink-0" />
                <span>基础配置已就绪，完成后可随时在「设置」中调整。</span>
              </div>
            </div>
          )}

          {submitError && (
            <InlineNote tone="err" role="alert">
              {submitError}
            </InlineNote>
          )}

          <div className="pt-4 border-t border-[var(--border-hairline)] flex items-center justify-between">
            <Button variant="ghost" size="sm" disabled={step === 1} onClick={() => setStep(s => Math.max(1, s - 1))}>
              <ArrowLeft className="h-3.5 w-3.5" /> 上一步
            </Button>
            {step < 4 ? (
              <Button variant="primary" size="sm" onClick={() => setStep(s => Math.min(4, s + 1))}>
                下一步 <ArrowRight className="h-3.5 w-3.5" />
              </Button>
            ) : (
              <Button variant="primary" size="sm" loading={saving} onClick={() => void finishSetup()}>
                完成并进入系统
              </Button>
            )}
          </div>
        </Surface>
      </div>
    </div>
  )
}
