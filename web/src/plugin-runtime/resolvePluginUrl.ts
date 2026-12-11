/**
 * 将插件 manifest.yaml / UISchema 中的 esm_entry（可能是相对路径 "ui/dist/index.mjs"
 * 或完整路径 "/api/v1/plugin/assets/SeedCleaner/ui/dist/index.mjs"）安全归一化为可加载的静态托管 URL。
 */
export function resolvePluginEsmUrl(pluginId: string, rawEntry?: string | null): string | undefined {
  const trimmed = (rawEntry || '').trim()
  if (!trimmed) {
    if (pluginId === 'SeedCleaner' || pluginId === 'EmbyUserManager') {
      return `/api/v1/plugin/assets/${encodeURIComponent(pluginId)}/ui/dist/index.mjs`
    }
    return undefined
  }
  if (/^https?:\/\//i.test(trimmed) || trimmed.startsWith('/')) {
    return trimmed
  }
  return `/api/v1/plugin/assets/${encodeURIComponent(pluginId)}/${trimmed.replace(/^\.?\//, '')}`
}
