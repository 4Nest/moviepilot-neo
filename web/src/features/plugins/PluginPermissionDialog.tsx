import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { AlertTriangle, CheckCircle2, Lock, ShieldAlert, ShieldCheck, Sparkles, Terminal } from 'lucide-react'
import {
  Badge,
  Button,
  Checkbox,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  InlineNote,
  Skeleton,
  Well,
  cn,
  toast,
} from '@/design-system'
import {
  describePermission,
  inspectPluginInstall,
  installPlugin,
  installUploadedPluginArchive,
  isHighRiskPermission,
  updatePluginGrants,
  type InstalledPlugin,
  type PluginInstallInspectRequest,
  type PluginInstallInspectResult,
  type PluginPermissionDescriptor,
} from '@/api/plugins'
import { PluginTrustBadge } from './PluginTrustBadge'

export interface PluginPermissionDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 模式 1：从插件源安装或升级（弹窗打开时自动调用 POST /api/v1/plugin/install/inspect） */
  inspectRequest?: PluginInstallInspectRequest | null
  /** 模式 2：本地归档上传后已拿到的预检结果 */
  initialInspect?: PluginInstallInspectResult | null
  /** 模式 2 关联的本地归档文件 */
  uploadFile?: File | null
  /** 模式 3：为已安装的待授权插件授予权限 */
  grantPlugin?: InstalledPlugin | null
  onCompleted?: () => void
}

function buildInspectFromInstalledPlugin(plugin: InstalledPlugin): PluginInstallInspectResult {
  const grantedSet = new Set(plugin.granted_permissions)
  const pendingSet = new Set(
    plugin.pending_permissions.length > 0
      ? plugin.pending_permissions
      : plugin.permissions.filter(p => !grantedSet.has(p)),
  )

  const descriptors: PluginPermissionDescriptor[] = plugin.permissions.map(p =>
    describePermission(p, {
      granted: grantedSet.has(p),
      is_new: pendingSet.has(p),
    }),
  )

  return {
    plugin_id: plugin.id,
    name: plugin.name,
    description: plugin.description,
    author: plugin.author,
    version: plugin.version,
    current_version: plugin.version,
    is_upgrade: false,
    trust_level: plugin.trust_level,
    compatible: true,
    platform_supported: true,
    permissions: descriptors,
    declared_permissions: plugin.permissions,
    existing_permissions: plugin.granted_permissions,
    added_permissions: Array.from(pendingSet),
    missing_binaries: plugin.missing_binaries,
  }
}

export function PluginPermissionDialog({
  open,
  onOpenChange,
  inspectRequest,
  initialInspect,
  uploadFile,
  grantPlugin,
  onCompleted,
}: PluginPermissionDialogProps) {
  const isGrantMode = Boolean(grantPlugin)
  const isUploadMode = Boolean(uploadFile && initialInspect)
  const shouldFetchInspect = open && !isGrantMode && !isUploadMode && Boolean(inspectRequest)

  const inspectQ = useQuery({
    queryKey: ['plugin', 'install', 'inspect', inspectRequest],
    queryFn: () => inspectPluginInstall(inspectRequest!),
    enabled: shouldFetchInspect,
    retry: false,
  })

  const inspectData: PluginInstallInspectResult | null = useMemo(() => {
    if (grantPlugin) return buildInspectFromInstalledPlugin(grantPlugin)
    if (initialInspect) return initialInspect
    return inspectQ.data || null
  }, [grantPlugin, initialInspect, inspectQ.data])

  const [checkedPerms, setCheckedPerms] = useState<Record<string, boolean>>({})
  const [communityRiskAck, setCommunityRiskAck] = useState(false)

  // 每次预检结果切换时重置勾选状态（绝不对高危或社区权限默认勾选）
  useEffect(() => {
    if (!open || !inspectData) {
      setCheckedPerms({})
      setCommunityRiskAck(false)
      return
    }
    const next: Record<string, boolean> = {}
    const isCommunity = inspectData.trust_level === 'community'
    for (const item of inspectData.permissions) {
      const highRisk = isHighRiskPermission(item.permission, item.risk, item.high_risk)
      // community 级强制全部逐项勾选；official/verified 仅高危项要求显式勾选
      if (isCommunity) {
        next[item.permission] = false
      } else {
        next[item.permission] = !highRisk
      }
    }
    setCheckedPerms(next)
    setCommunityRiskAck(false)
  }, [open, inspectData])

  const sortedPermissions = useMemo(() => {
    if (!inspectData) return []
    const weight = (p: PluginPermissionDescriptor) => {
      const high = isHighRiskPermission(p.permission, p.risk, p.high_risk) ? 0 : 10
      const added = p.is_new ? 0 : 5
      return high + added
    }
    return [...inspectData.permissions].sort((a, b) => weight(a) - weight(b))
  }, [inspectData])

  const isCommunity = inspectData?.trust_level === 'community'
  const requiredPermKeys = useMemo(() => {
    if (!inspectData) return []
    if (isCommunity) {
      return inspectData.permissions.map(p => p.permission)
    }
    return inspectData.permissions
      .filter(p => isHighRiskPermission(p.permission, p.risk, p.high_risk))
      .map(p => p.permission)
  }, [inspectData, isCommunity])

  const allRequiredChecked = useMemo(
    () => requiredPermKeys.every(k => Boolean(checkedPerms[k])),
    [requiredPermKeys, checkedPerms],
  )

  const canSubmit = useMemo(() => {
    if (!inspectData) return false
    if (!inspectData.compatible || !inspectData.platform_supported) return false
    if (!allRequiredChecked) return false
    if (isCommunity && !communityRiskAck) return false
    return true
  }, [inspectData, allRequiredChecked, isCommunity, communityRiskAck])

  const submitMut = useMutation({
    mutationFn: async () => {
      if (!inspectData) return
      const grantedList = inspectData.permissions.map(p => p.permission)
      if (isGrantMode && grantPlugin) {
        return updatePluginGrants(grantPlugin.id, grantedList)
      }
      if (isUploadMode && uploadFile) {
        return installUploadedPluginArchive(uploadFile, grantedList)
      }
      return installPlugin({
        plugin_id: inspectData.plugin_id,
        registry_id: inspectData.registry_id || inspectRequest?.registry_id,
        version: inspectData.version || inspectRequest?.version,
        confirmed_permissions: grantedList,
        granted_permissions: grantedList,
        upload_token: inspectData.upload_token,
      })
    },
    onSuccess: () => {
      if (isGrantMode) {
        toast.success(`已更新 ${inspectData?.name || grantPlugin?.id} 权限授权`)
      } else if (inspectData?.is_upgrade) {
        toast.success(`已升级插件 ${inspectData.name} 至 v${inspectData.version}`)
      } else {
        toast.success(`已安装插件 ${inspectData?.name || inspectData?.plugin_id}`)
      }
      onCompleted?.()
      onOpenChange(false)
    },
    onError: err => {
      const fallback = isGrantMode
        ? '更新插件权限授权失败，请稍后重试'
        : inspectData?.is_upgrade
          ? '升级插件失败，请检查网络或插件包后重试'
          : '安装插件失败，请检查网络或插件包后重试'
      toast.error(err instanceof Error ? err.message : fallback)
    },
  })

  const togglePerm = (perm: string, checked: boolean) => {
    setCheckedPerms(prev => ({ ...prev, [perm]: checked }))
  }

  const highRiskCount = sortedPermissions.filter(p => isHighRiskPermission(p.permission, p.risk, p.high_risk)).length
  const addedCount = sortedPermissions.filter(p => p.is_new).length

  const actionTitle = isGrantMode
    ? '插件权限审批与授权'
    : inspectData?.is_upgrade
      ? '升级插件与新增权限审批'
      : '安装插件权限审批'

  const submitLabel = isGrantMode
    ? '确认授权'
    : inspectData?.is_upgrade
      ? '同意并升级'
      : '同意并安装'

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="md">
        <DialogHeader>
          <div className="flex items-center gap-2 flex-wrap">
            <DialogTitle>{actionTitle}</DialogTitle>
            {inspectData && (
              <PluginTrustBadge
                level={inspectData.trust_level}
                author={inspectData.publisher || inspectData.author}
                dangerCommunity
              />
            )}
          </div>
          {inspectData && (
            <DialogDescription className="flex items-center gap-2 flex-wrap mt-1">
              <span className="font-medium text-[var(--fg-secondary)]">{inspectData.name}</span>
              <span className="font-mono text-[11px]">{inspectData.plugin_id}</span>
              {inspectData.is_upgrade && inspectData.current_version ? (
                <span className="tabular-nums text-[11px] text-[var(--accent-text)]">
                  v{inspectData.current_version} → v{inspectData.version}
                </span>
              ) : (
                inspectData.version && <span className="tabular-nums text-[11px]">v{inspectData.version}</span>
              )}
            </DialogDescription>
          )}
        </DialogHeader>

        <DialogBody className="space-y-3.5">
          {inspectQ.isLoading ? (
            <div className="space-y-3 py-2">
              <Skeleton className="h-12 w-full" />
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-16 w-full" />
            </div>
          ) : inspectQ.isError ? (
            <InlineNote tone="err">
              <p className="font-medium">预检失败</p>
              <p className="mt-0.5 opacity-90">
                {inspectQ.error instanceof Error ? inspectQ.error.message : '无法获取插件清单与权限信息'}
              </p>
            </InlineNote>
          ) : inspectData ? (
            <>
              {/* 1. 核心版本或目标架构不兼容阻断 */}
              {(!inspectData.compatible || !inspectData.platform_supported) && (
                <InlineNote tone="err">
                  <p className="font-semibold">
                    {!inspectData.platform_supported ? '当前运行平台架构不支持，无法安装' : '核心版本不兼容，无法安装'}
                  </p>
                  <p className="mt-0.5 opacity-90">
                    {!inspectData.platform_supported
                      ? `该插件未提供适配当前平台 (${inspectData.platform || 'unknown'}) 的构建产物`
                      : inspectData.compat_reason ||
                        `要求核心版本 ${inspectData.min_core_version || '*'} ~ ${inspectData.max_core_version || '*'}`}
                  </p>
                </InlineNote>
              )}

              {/* 2. community 插件强制红色风险警告 */}
              {isCommunity && (
                <InlineNote tone="err" icon={<ShieldAlert className="h-4 w-4 shrink-0 mt-0.5" />}>
                  <p className="font-semibold">高风险提示：社区来源 / 本地导入插件未经官方签名验证</p>
                  <p className="mt-0.5 leading-relaxed opacity-95">
                    该插件仅校验包体 SHA-256 哈希，不受官方签名担保。自定义前端将强制运行于无同源权限的沙箱 iframe 中以隔离主站登录态；后端进程将按你本次授予的权限快照执行。请逐项核对并勾选确认全部请求权限后再安装。
                  </p>
                </InlineNote>
              )}

              {/* 3. 索引经代理获取提示 */}
              {inspectData.fetched_via_proxy && (
                <InlineNote tone="warn">
                  插件索引直连失败后经加速代理回退获取，请额外核对插件来源与请求权限。
                </InlineNote>
              )}

              {/* 4. 升级新增权限差异高亮提醒 */}
              {(inspectData.is_upgrade || isGrantMode) && addedCount > 0 && (
                <InlineNote tone="warn" icon={<Sparkles className="h-3.5 w-3.5 shrink-0 mt-0.5" />}>
                  <span className="font-medium">
                    {isGrantMode
                      ? `该插件有 ${addedCount} 项待授权权限，授权前对应宿主能力将被拦截（403）`
                      : `本次升级新增 ${addedCount} 项权限，已在下方清单中高亮标出`}
                  </span>
                </InlineNote>
              )}

              {/* 5. 外部二进制依赖缺失提醒 */}
              {inspectData.missing_binaries.length > 0 && (
                <InlineNote tone="warn" icon={<Terminal className="h-3.5 w-3.5 shrink-0 mt-0.5" />}>
                  当前宿主机未检测到外部命令依赖：
                  <span className="font-mono font-semibold ml-1">{inspectData.missing_binaries.join(', ')}</span>
                  ，安装后插件将显示「依赖缺失」直至补齐环境。
                </InlineNote>
              )}

              {/* 6. 权限风险目录清单 */}
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-[var(--fg-secondary)]">
                    申请的宿主权限（{sortedPermissions.length}）
                  </h3>
                  <div className="flex items-center gap-1.5">
                    {highRiskCount > 0 && (
                      <Badge tone="err">含 {highRiskCount} 项高危权限</Badge>
                    )}
                    {addedCount > 0 && (
                      <Badge tone="warn">新增 {addedCount} 项</Badge>
                    )}
                  </div>
                </div>

                {sortedPermissions.length === 0 ? (
                  <Well padding="sm" className="flex items-center gap-2 text-xs text-[var(--fg-secondary)]">
                    <ShieldCheck className="h-4 w-4 text-[var(--status-ok)] shrink-0" />
                    该插件未声明任何宿主敏感权限。
                  </Well>
                ) : (
                  <div className="space-y-2">
                    {sortedPermissions.map(item => {
                      const highRisk = isHighRiskPermission(item.permission, item.risk, item.high_risk)
                      const needsCheck = isCommunity || highRisk
                      const checked = Boolean(checkedPerms[item.permission])

                      return (
                        <label
                          key={item.permission}
                          data-permission-item={item.permission}
                          data-high-risk={highRisk ? 'true' : 'false'}
                          data-added={item.is_new ? 'true' : 'false'}
                          className={cn(
                            'flex items-start gap-3 rounded-[10px] p-3 transition-colors',
                            needsCheck && 'cursor-pointer',
                            highRisk
                              ? 'bg-[var(--status-err-soft)] border border-[var(--status-err)]/35'
                              : item.is_new
                                ? 'bg-[var(--status-warn-soft)]/70 border border-[var(--status-warn)]/30'
                                : 'bg-[var(--surface-recessed)] border border-transparent',
                          )}
                        >
                          <div className="pt-0.5 shrink-0">
                            {needsCheck ? (
                              <Checkbox
                                aria-label={`确认权限 ${item.permission}`}
                                checked={checked}
                                onCheckedChange={val => togglePerm(item.permission, val === true)}
                              />
                            ) : (
                              <CheckCircle2 className="h-4 w-4 text-[var(--status-ok)]" />
                            )}
                          </div>

                          <div className="min-w-0 flex-1 space-y-1">
                            <div className="flex items-center gap-1.5 flex-wrap">
                              {highRisk && <ShieldAlert className="h-3.5 w-3.5 text-[var(--status-err)] shrink-0" />}
                              <span
                                className={cn(
                                  'text-[13px] font-semibold',
                                  highRisk ? 'text-[var(--status-err)]' : 'text-[var(--fg-primary)]',
                                )}
                              >
                                {item.name}
                              </span>
                              <code className="px-1.5 py-0.5 rounded bg-black/20 font-mono text-[11px] text-[var(--fg-secondary)]">
                                {item.permission}
                              </code>
                              {highRisk && <Badge tone="err">高危</Badge>}
                              {!highRisk && item.risk === 'medium' && <Badge tone="warn">中危</Badge>}
                              {!highRisk && item.risk === 'low' && <Badge tone="neutral">低危</Badge>}
                              {item.is_new && (
                                <Badge tone="accent">{isGrantMode ? '待授权' : '新增权限'}</Badge>
                              )}
                            </div>
                            <p className="text-xs text-[var(--fg-secondary)] leading-relaxed">{item.description}</p>
                          </div>
                        </label>
                      )
                    })}
                  </div>
                )}
              </div>

              {/* 7. community 强制风险总确认 */}
              {isCommunity && (
                <label className="flex items-start gap-2.5 rounded-[10px] bg-[var(--status-err-soft)]/75 border border-[var(--status-err)]/40 p-3 cursor-pointer">
                  <Checkbox
                    aria-label="我已知晓社区插件风险并确认授予上述全部权限"
                    checked={communityRiskAck}
                    onCheckedChange={val => setCommunityRiskAck(val === true)}
                    className="mt-0.5"
                  />
                  <span className="text-xs text-[var(--fg-primary)] leading-relaxed">
                    我已核实该社区插件来源，知晓其未经官方签名验证，并确认逐项授予上述全部权限。
                  </span>
                </label>
              )}

              {!allRequiredChecked && requiredPermKeys.length > 0 && (
                <div className="flex items-center gap-1.5 text-[11.5px] text-[var(--fg-muted)]">
                  <Lock className="h-3.5 w-3.5 shrink-0" />
                  <span>
                    {isCommunity
                      ? `请先逐项勾选确认全部 ${requiredPermKeys.length} 项权限及风险提示后再提交`
                      : `请先勾选确认全部 ${requiredPermKeys.length} 项高危权限后再提交`}
                  </span>
                </div>
              )}

              {inspectData.warnings && inspectData.warnings.length > 0 && (
                <InlineNote tone="warn" icon={<AlertTriangle className="h-3.5 w-3.5 shrink-0 mt-0.5" />}>
                  <ul className="list-disc pl-4 space-y-0.5">
                    {inspectData.warnings.map((w, idx) => (
                      <li key={idx}>{w}</li>
                    ))}
                  </ul>
                </InlineNote>
              )}
            </>
          ) : null}
        </DialogBody>

        <DialogFooter>
          <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)} disabled={submitMut.isPending}>
            取消
          </Button>
          <Button
            variant={isCommunity ? 'danger' : 'primary'}
            size="sm"
            disabled={!canSubmit || inspectQ.isLoading}
            loading={submitMut.isPending}
            onClick={() => submitMut.mutate()}
          >
            {submitLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
