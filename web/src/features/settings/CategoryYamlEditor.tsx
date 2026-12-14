import { useEffect, useState } from 'react'
import yaml from 'js-yaml'
import { useMutation, useQuery } from '@tanstack/react-query'
import { Code2, LayoutGrid, Plus, Save, Trash2 } from 'lucide-react'
import {
  Badge,
  Button,
  Input,
  Label,
  Tabs,
  TabsList,
  TabsTrigger,
  Textarea,
  toast,
} from '@/design-system'
import { api } from '@/lib/api/client'
import { assertApiSuccess } from '@/lib/api/assertSuccess'

interface CategoryRuleEntry {
  genre_ids?: string
  original_language?: string
  production_countries?: string
  origin_country?: string
  release_year?: string
}

interface ParsedCategoryYaml {
  movie: Record<string, CategoryRuleEntry>
  tv: Record<string, CategoryRuleEntry>
}

const DEFAULT_YAML = `movie:
  动画电影:
    genre_ids: '16'
  华语电影:
    original_language: 'zh,cn,bo,za'
  外语电影: {}
tv:
  国漫:
    genre_ids: '16'
    origin_country: 'CN,TW,HK'
  日番:
    genre_ids: '16'
    origin_country: 'JP'
  综艺:
    genre_ids: '10764,10767'
  国产剧:
    origin_country: 'CN,TW,HK'
  欧美剧:
    origin_country: 'US,FR,GB,DE,ES,IT,AU,CA'
  日韩剧:
    origin_country: 'JP,KP,KR,TH,IN,SG'
`

function parseYamlSafe(raw: string): { ok: true; data: ParsedCategoryYaml } | { ok: false; error: string } {
  try {
    const doc = (yaml.load(raw) || {}) as Record<string, any>
    const normalizeSection = (sec: any): Record<string, CategoryRuleEntry> => {
      if (!sec || typeof sec !== 'object') return {}
      const out: Record<string, CategoryRuleEntry> = {}
      for (const [k, v] of Object.entries(sec)) {
        out[k] = v && typeof v === 'object' ? (v as CategoryRuleEntry) : {}
      }
      return out
    }
    return {
      ok: true,
      data: {
        movie: normalizeSection(doc.movie),
        tv: normalizeSection(doc.tv),
      },
    }
  } catch (err) {
    return { ok: false, error: err instanceof Error ? err.message : 'YAML 解析错误' }
  }
}

export function CategoryYamlEditor({ onDirtyChange }: { onDirtyChange?: (dirty: boolean) => void } = {}) {
  const [mode, setMode] = useState<'visual' | 'yaml'>('visual')
  const [section, setSection] = useState<'tv' | 'movie'>('tv')
  const [yamlText, setYamlText] = useState(DEFAULT_YAML)
  const [savedYamlText, setSavedYamlText] = useState(DEFAULT_YAML)
  const [newCatName, setNewCatName] = useState('')
  const [parseError, setParseError] = useState<string | null>(null)

  const rawQ = useQuery({
    queryKey: ['media', 'category', 'raw'],
    queryFn: async () => {
      const res = await api.get<{ data?: { content?: string }; content?: string } | string>('media/category/config/raw')
      if (typeof res === 'string') return res
      return res?.data?.content || res?.content || DEFAULT_YAML
    },
  })

  useEffect(() => {
    if (rawQ.data && typeof rawQ.data === 'string' && rawQ.data.trim()) {
      setYamlText(rawQ.data)
      setSavedYamlText(rawQ.data)
    }
  }, [rawQ.data])

  const isDirty = yamlText !== savedYamlText
  useEffect(() => {
    onDirtyChange?.(isDirty)
  }, [isDirty, onDirtyChange])

  const parsed = parseYamlSafe(yamlText)
  const currentData: ParsedCategoryYaml = parsed.ok ? parsed.data : { movie: {}, tv: {} }

  const syncFromData = (next: ParsedCategoryYaml) => {
    const dumped = yaml.dump(next, { lineWidth: 120, noRefs: true })
    setYamlText(dumped)
    setParseError(null)
  }

  const updateRuleField = (catName: string, field: keyof CategoryRuleEntry, val: string) => {
    const next = structuredClone(currentData)
    if (!next[section][catName]) next[section][catName] = {}
    if (val.trim()) next[section][catName][field] = val.trim()
    else delete next[section][catName][field]
    syncFromData(next)
  }

  const addCategory = () => {
    const name = newCatName.trim()
    if (!name) return
    const next = structuredClone(currentData)
    if (next[section][name]) {
      toast.warning(`分类「${name}」已存在，请使用其他名称`)
      return
    }
    next[section][name] = {}
    syncFromData(next)
    setNewCatName('')
  }

  const removeCategory = (catName: string) => {
    const next = structuredClone(currentData)
    delete next[section][catName]
    syncFromData(next)
  }

  const saveMut = useMutation({
    mutationFn: async () => {
      const res = await api.put('media/category/config/raw', { content: yamlText })
      return assertApiSuccess(res, '保存二级分类配置失败')
    },
    onSuccess: () => {
      setSavedYamlText(yamlText)
      toast.success('二级分类已保存')
    },
    onError: err => toast.error(err instanceof Error ? err.message : '保存二级分类配置失败'),
  })

  const entries = Object.entries(currentData[section])

  return (
    <div className="space-y-3.5 rounded-[10px] bg-[var(--surface-recessed,color-mix(in_srgb,var(--fg-primary)_3.5%,transparent))] p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <span className="text-[13px] font-semibold text-[var(--fg-primary)]">二级分类规则</span>
          {parseError && <Badge tone="err">YAML 语法错误</Badge>}
        </div>
        <div className="flex items-center gap-2">
          <Tabs value={mode} onValueChange={v => setMode(v as 'visual' | 'yaml')}>
            <TabsList variant="segmented">
              <TabsTrigger value="visual" variant="segmented">
                <LayoutGrid className="h-3 w-3" /> 可视化
              </TabsTrigger>
              <TabsTrigger value="yaml" variant="segmented">
                <Code2 className="h-3 w-3" /> YAML
              </TabsTrigger>
            </TabsList>
          </Tabs>
          <Button size="xs" variant="secondary" disabled={Boolean(parseError)} loading={saveMut.isPending} onClick={() => saveMut.mutate()}>
            <Save className="h-3 w-3" /> 保存分类
          </Button>
        </div>
      </div>

      {mode === 'yaml' ? (
        <div className="space-y-1.5">
          <Textarea
            aria-label="二级分类 YAML 配置"
            rows={12}
            value={yamlText}
            onChange={e => {
              const v = e.target.value
              setYamlText(v)
              const check = parseYamlSafe(v)
              setParseError(check.ok ? null : check.error)
            }}
            className="font-mono text-xs leading-5"
          />
          {parseError && <p className="text-xs text-[var(--status-err)] font-mono">{parseError}</p>}
        </div>
      ) : (
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Tabs value={section} onValueChange={v => setSection(v as 'tv' | 'movie')}>
              <TabsList variant="segmented">
                <TabsTrigger value="tv" variant="segmented">
                  剧集 / 动漫 ({Object.keys(currentData.tv).length})
                </TabsTrigger>
                <TabsTrigger value="movie" variant="segmented">
                  电影 ({Object.keys(currentData.movie).length})
                </TabsTrigger>
              </TabsList>
            </Tabs>
            <div className="flex items-center gap-1.5">
              <Input
                aria-label="新增二级分类名称"
                value={newCatName}
                onChange={e => setNewCatName(e.target.value)}
                onKeyDown={e => {
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    addCategory()
                  }
                }}
                placeholder="新增分类名..."
                className="h-7.5 w-40 text-xs"
              />
              <Button size="xs" variant="secondary" onClick={addCategory}>
                <Plus className="h-3 w-3" /> 添加
              </Button>
            </div>
          </div>

          <div className="space-y-2 max-h-72 overflow-y-auto pr-1">
            {entries.map(([catName, rule]) => (
              <div key={catName} className="rounded-lg bg-[var(--bg-surface)]/85 p-3 space-y-2">
                <div className="flex items-center justify-between">
                  <span className="text-xs font-semibold text-[var(--fg-primary)]">{catName}</span>
                  <Button
                    size="icon"
                    variant="ghost"
                    onClick={() => removeCategory(catName)}
                    title="移除分类"
                    aria-label={`移除分类 ${catName}`}
                    className="mp-touch-target h-6 w-6"
                  >
                    <Trash2 className="h-3.5 w-3.5 text-[var(--status-err)]" />
                  </Button>
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                  <div>
                    <Label htmlFor={`cat-${section}-${catName}-genre`} className="text-[11px] mb-1" title="TMDB genre_ids">
                      类型 ID
                    </Label>
                    <Input
                      id={`cat-${section}-${catName}-genre`}
                      value={rule.genre_ids || ''}
                      onChange={e => updateRuleField(catName, 'genre_ids', e.target.value)}
                      placeholder="16,10765"
                      className="h-7.5 text-xs font-mono"
                    />
                  </div>
                  <div>
                    <Label
                      htmlFor={`cat-${section}-${catName}-country`}
                      className="text-[11px] mb-1"
                      title={section === 'tv' ? 'TMDB origin_country' : 'TMDB production_countries'}
                    >
                      出品国家
                    </Label>
                    <Input
                      id={`cat-${section}-${catName}-country`}
                      value={(section === 'tv' ? rule.origin_country : rule.production_countries) || ''}
                      onChange={e => updateRuleField(catName, section === 'tv' ? 'origin_country' : 'production_countries', e.target.value)}
                      placeholder="CN,JP,US"
                      className="h-7.5 text-xs font-mono"
                    />
                  </div>
                  <div>
                    <Label htmlFor={`cat-${section}-${catName}-lang`} className="text-[11px] mb-1" title="TMDB original_language">
                      原始语言
                    </Label>
                    <Input
                      id={`cat-${section}-${catName}-lang`}
                      value={rule.original_language || ''}
                      onChange={e => updateRuleField(catName, 'original_language', e.target.value)}
                      placeholder="zh,en,ja"
                      className="h-7.5 text-xs font-mono"
                    />
                  </div>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}
