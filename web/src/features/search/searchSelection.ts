export const SEARCH_RULE_NONE_TOKEN = 'none'
export const LEGACY_RULE_NONE_TOKEN = '__NONE__'
const SEARCH_SELECTION_STORAGE_KEY = 'mp-neo-search-selection'

export type SearchRuleMode = 'default' | 'custom' | 'none'

export interface RuleProfileOption {
  name: string
  media_type?: string
}

export interface StoredSearchSelection {
  sites?: number[]
  ruleGroups?: string
}

export function isNoFilterRule(value?: string | null): boolean {
  const v = (value || '').trim().toLowerCase()
  return v === SEARCH_RULE_NONE_TOKEN || v === LEGACY_RULE_NONE_TOKEN.toLowerCase()
}

export function normalizeRuleGroupsParam(value?: string | null): string {
  const raw = (value || '').trim()
  if (!raw) return ''
  if (isNoFilterRule(raw)) return SEARCH_RULE_NONE_TOKEN
  return raw
}

export function parseSiteIdsParam(raw?: string | null): number[] {
  if (!raw) return []
  const out: number[] = []
  for (const part of raw.split(',')) {
    const id = Number.parseInt(part.trim(), 10)
    if (Number.isInteger(id) && id > 0 && !out.includes(id)) {
      out.push(id)
    }
  }
  return out
}

export function extractRuleProfiles(res: unknown): RuleProfileOption[] {
  let payload: unknown = res
  if (payload && typeof payload === 'object' && 'data' in payload) {
    const d = (payload as Record<string, unknown>).data
    payload = d && typeof d === 'object' && 'value' in d ? (d as Record<string, unknown>).value : d
  } else if (payload && typeof payload === 'object' && 'value' in payload) {
    payload = (payload as Record<string, unknown>).value
  }
  if (typeof payload === 'string') {
    try {
      payload = JSON.parse(payload)
    } catch {
      return []
    }
  }
  if (!Array.isArray(payload)) return []
  const list: RuleProfileOption[] = []
  const seen = new Set<string>()
  for (const item of payload) {
    if (typeof item === 'string') {
      const name = item.trim()
      if (name && !seen.has(name)) {
        seen.add(name)
        list.push({ name })
      }
    } else if (item && typeof item === 'object') {
      const obj = item as Record<string, unknown>
      const name = typeof obj.name === 'string' ? obj.name.trim() : ''
      if (name && !seen.has(name)) {
        seen.add(name)
        list.push({
          name,
          media_type: typeof obj.media_type === 'string' ? obj.media_type : undefined,
        })
      }
    }
  }
  return list
}

export function loadStoredSearchSelection(): StoredSearchSelection | null {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return null
    const raw = window.localStorage.getItem(SEARCH_SELECTION_STORAGE_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw) as StoredSearchSelection
    if (!parsed || typeof parsed !== 'object') return null
    return {
      sites: Array.isArray(parsed.sites)
        ? parsed.sites.filter((n): n is number => typeof n === 'number' && Number.isInteger(n) && n > 0)
        : undefined,
      ruleGroups: typeof parsed.ruleGroups === 'string' ? parsed.ruleGroups : undefined,
    }
  } catch {
    return null
  }
}

export function saveStoredSearchSelection(selection: StoredSearchSelection): void {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.setItem !== 'function') return
    window.localStorage.setItem(SEARCH_SELECTION_STORAGE_KEY, JSON.stringify(selection))
  } catch {
    // 忽略存储不可用错误
  }
}
