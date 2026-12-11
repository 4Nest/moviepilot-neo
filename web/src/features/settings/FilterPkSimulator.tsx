import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { FlaskConical, Swords } from 'lucide-react'
import { Badge, Button, Input, Label, NumberInput, StatusDot, toast } from '@/design-system'
import { api } from '@/lib/api/client'
import { normalizeFilterTrace, type RawFilterDecision } from '@/features/search/normalizeSearch'

interface PkCandidateResult {
  title: string
  passed: boolean
  tier: string
  score: number
  encodedPriority: number
  reasons: string[]
}

export function FilterPkSimulator({ ruleGroups }: { ruleGroups?: string[] } = {}) {
  const [ruleGroup, setRuleGroup] = useState(ruleGroups?.[0] || '默认 4K 洗版')
  const [minDelta, setMinDelta] = useState(25)
  const [candA, setCandA] = useState('Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.P8.TrueHD.7.1.Atmos-FRDS')
  const [candB, setCandB] = useState('Dune.Part.Two.2024.2160p.WEB-DL.DV.P5.DDP5.1.H.265-NTb')
  const [pkResult, setPkResult] = useState<{ a: PkCandidateResult; b: PkCandidateResult; winner: string } | null>(null)

  const runPkMut = useMutation({
    mutationFn: async () => {
      const [resA, resB] = await Promise.all([
        api.get<{ data?: { filter_trace?: RawFilterDecision; filter_decision?: RawFilterDecision; priority?: number; matched?: boolean } }>('system/ruletest', {
          title: candA,
          rulegroup_name: ruleGroup,
        }),
        api.get<{ data?: { filter_trace?: RawFilterDecision; filter_decision?: RawFilterDecision; priority?: number; matched?: boolean } }>('system/ruletest', {
          title: candB,
          rulegroup_name: ruleGroup,
        }),
      ])
      const toItem = (title: string, res: any): PkCandidateResult => {
        const ft = normalizeFilterTrace(res?.data?.filter_trace || res?.data?.filter_decision || res?.filter_decision)
        if (ft) {
          return {
            title,
            passed: ft.passed,
            tier: ft.l2_tier || '未入档',
            score: ft.l3_score,
            encodedPriority: ft.encoded_priority,
            reasons: ft.l1_reject_reasons?.length
              ? ft.l1_reject_reasons
              : (ft.score_breakdown || []).map(s => `${s.label} (${s.delta >= 0 ? `+${s.delta}` : s.delta})`),
          }
        }
        return {
          title,
          passed: Boolean(res?.data?.matched),
          tier: res?.data?.matched ? 'Tier 1' : '淘汰',
          score: res?.data?.priority ?? 0,
          encodedPriority: res?.data?.priority ?? 0,
          reasons: res?.data?.matched ? ['通过规则组校验'] : ['未命中规则组'],
        }
      }
      const a = toItem(candA, resA)
      const b = toItem(candB, resB)
      let winner = '双方均未通过硬性门槛（L1）'
      if (a.passed && !b.passed) winner = '候选 A 胜出（候选 B 被拦截）'
      else if (!a.passed && b.passed) winner = '候选 B 胜出（候选 A 被拦截）'
      else if (a.passed && b.passed) {
        const diff = a.encodedPriority - b.encodedPriority
        if (Math.abs(diff) < minDelta && a.tier === b.tier) {
          winner = `同档分差 (${Math.abs(diff)}) 小于阈值 (${minDelta})，保持现状`
        } else {
          winner = diff >= 0 ? `候选 A 胜出（分差 +${diff}）` : `候选 B 胜出（分差 +${Math.abs(diff)}）`
        }
      }
      return { a, b, winner }
    },
    onSuccess: data => setPkResult(data),
    onError: err => toast.error(err instanceof Error ? err.message : '规则对比失败'),
  })

  return (
    <div className="space-y-3.5 rounded-[10px] bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_3.5%,transparent))] p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Swords className="h-3.5 w-3.5 text-[var(--accent-text)]" />
          <span className="text-[13px] font-semibold text-[var(--fg-primary)]">规则对比模拟</span>
        </div>
        <Button size="xs" variant="secondary" loading={runPkMut.isPending} onClick={() => runPkMut.mutate()}>
          <FlaskConical className="h-3 w-3" /> 运行对比
        </Button>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <div className="sm:col-span-2">
          <Label htmlFor="filter-pk-rule-group" className="text-[11px]">规则组</Label>
          <Input id="filter-pk-rule-group" value={ruleGroup} onChange={e => setRuleGroup(e.target.value)} className="h-8 text-xs" />
          {ruleGroups && ruleGroups.length > 0 && (
            <div className="mt-1.5 flex flex-wrap gap-1">
              {ruleGroups.map(name => (
                <button
                  key={name}
                  type="button"
                  onClick={() => setRuleGroup(name)}
                  className="px-2 py-0.5 rounded text-[11px] bg-[var(--bg-surface)] text-[var(--fg-secondary)] hover:text-[var(--accent-text)] cursor-pointer"
                >
                  {name}
                </button>
              ))}
            </div>
          )}
        </div>
        <div>
          <Label htmlFor="filter-pk-min-delta" className="text-[11px]">最小洗版分差</Label>
          <NumberInput id="filter-pk-min-delta" aria-label="最小洗版分差" size="sm" min={1} value={minDelta} onValueChange={setMinDelta} />
        </div>
        <div className="sm:col-span-3">
          <Label htmlFor="filter-pk-cand-a" className="text-[11px]">候选 A</Label>
          <Input id="filter-pk-cand-a" value={candA} onChange={e => setCandA(e.target.value)} className="h-8 text-xs font-mono" />
        </div>
        <div className="sm:col-span-3">
          <Label htmlFor="filter-pk-cand-b" className="text-[11px]">候选 B</Label>
          <Input id="filter-pk-cand-b" value={candB} onChange={e => setCandB(e.target.value)} className="h-8 text-xs font-mono" />
        </div>
      </div>

      {pkResult && (
        <div className="space-y-2.5 pt-3 border-t border-[var(--border-hairline)]">
          <div className="flex items-center gap-2 text-xs font-medium text-[var(--fg-primary)]">
            <StatusDot status="accent" />
            <span>{pkResult.winner}</span>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            {[
              { tag: '候选 A', item: pkResult.a },
              { tag: '候选 B', item: pkResult.b },
            ].map(({ tag, item }) => (
              <div key={tag} className="rounded-lg bg-[var(--bg-surface)]/80 p-3 space-y-1.5 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-semibold text-[var(--fg-primary)]">{tag}</span>
                  <div className="flex items-center gap-1.5">
                    <Badge tone={item.passed ? 'ok' : 'err'}>{item.passed ? item.tier : '已拦截'}</Badge>
                    <Badge tone="neutral">{item.score >= 0 ? `+${item.score}` : item.score} 分</Badge>
                  </div>
                </div>
                <div className="text-[11px] text-[var(--fg-secondary)] leading-relaxed">{item.reasons.join(' · ') || '—'}</div>
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}
