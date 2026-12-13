import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Sparkles } from 'lucide-react'
import { Badge, Button, Input, Label, toast } from '@/design-system'
import { api } from '@/lib/api/client'
import type { ParsedMetaInfo } from '@/lib/api/types'

export function NeoLexSandbox() {
  const [title, setTitle] = useState('[ANi] 葬送的芙莉莲 / Sousou no Frieren - 28v2 [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4')
  const [subtitle, setSubtitle] = useState('第28话 完结 不含国语 简繁内封')
  const [result, setResult] = useState<{ meta?: ParsedMetaInfo; rename_path?: string; elapsed_ms?: number } | null>(null)

  const testMut = useMutation({
    mutationFn: async () => {
      const t0 = performance.now()
      const res = await api.get<{ meta_info?: ParsedMetaInfo; data?: { meta_info?: ParsedMetaInfo }; rename_path?: string }>(
        'media/recognize',
        { title, subtitle },
      )
      return {
        meta: res?.meta_info || res?.data?.meta_info,
        rename_path: res?.rename_path,
        elapsed_ms: performance.now() - t0,
      }
    },
    onSuccess: data => setResult(data),
    onError: err => toast.error(err instanceof Error ? err.message : '识别测试失败'),
  })

  return (
    <div className="space-y-3.5 rounded-[10px] bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_3.5%,transparent))] p-4">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Sparkles className="h-3.5 w-3.5 text-[var(--accent-text)]" />
          <span className="text-[13px] font-semibold text-[var(--fg-primary)]">识别测试</span>
        </div>
        <Button size="xs" variant="secondary" loading={testMut.isPending} onClick={() => testMut.mutate()}>
          测试识别
        </Button>
      </div>

      <div className="grid grid-cols-1 gap-3">
        <div>
          <Label htmlFor="neolex-sandbox-title" className="text-[11px]">主标题</Label>
          <Input id="neolex-sandbox-title" value={title} onChange={e => setTitle(e.target.value)} className="h-8 text-xs font-mono" />
        </div>
        <div>
          <Label htmlFor="neolex-sandbox-subtitle" className="text-[11px]">副标题</Label>
          <Input id="neolex-sandbox-subtitle" value={subtitle} onChange={e => setSubtitle(e.target.value)} placeholder="可选" className="h-8 text-xs" />
        </div>
      </div>

      {result?.meta && (
        <div className="pt-3 border-t border-[var(--border-hairline)] space-y-2.5 text-xs">
          <div className="flex flex-wrap items-center gap-1.5">
            <Badge tone="accent">{result.meta.type || '未知'}</Badge>
            {result.meta.dialect && <Badge tone="neutral">{result.meta.dialect}</Badge>}
            {typeof result.meta.confidence === 'number' && Number.isFinite(result.meta.confidence) && (
              <Badge tone={result.meta.confidence >= 0.85 ? 'ok' : 'warn'}>
                置信度 {(result.meta.confidence * 100).toFixed(0)}%
              </Badge>
            )}
            {result.meta.resource_pix && <Badge tone="neutral">{result.meta.resource_pix}</Badge>}
            {result.meta.resource_team && <Badge tone="neutral">{result.meta.resource_team}</Badge>}
            {result.meta.content_variant && <Badge tone="warn">{result.meta.content_variant}</Badge>}
            {typeof result.elapsed_ms === 'number' && Number.isFinite(result.elapsed_ms) && (
              <span className="font-mono text-[11px] text-[var(--fg-muted)] tabular-nums ml-auto">
                {result.elapsed_ms.toFixed(0)}ms
              </span>
            )}
          </div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5 font-mono text-[11px] bg-[var(--bg-surface)]/80 rounded-lg p-3">
            <div>
              <span className="text-[var(--fg-muted)]">片名：</span>
              <span className="text-[var(--fg-primary)]">{result.meta.cn_name || result.meta.en_name || result.meta.title || '—'}</span>
            </div>
            <div>
              <span className="text-[var(--fg-muted)]">季集：</span>
              <span className="text-[var(--accent-text)]">{result.meta.season_episode || '—'}</span>
            </div>
            <div>
              <span className="text-[var(--fg-muted)]">编码：</span>
              <span className="text-[var(--fg-primary)]">{result.meta.video_encode || '—'}</span>
            </div>
            <div>
              <span className="text-[var(--fg-muted)]">排除特征：</span>
              <span className="text-[var(--status-warn)]">{(result.meta.negated_features || []).join(',') || '无'}</span>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
