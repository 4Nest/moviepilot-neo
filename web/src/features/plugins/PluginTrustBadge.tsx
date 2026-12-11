import { BadgeCheck, ShieldAlert, ShieldCheck } from 'lucide-react'
import { Badge, cn } from '@/design-system'
import type { PluginTrustLevel } from '@/plugin-runtime/hostBridge'

const TRUST_META: Record<
  PluginTrustLevel,
  {
    label: string
    tone: 'ok' | 'info' | 'warn' | 'err'
    Icon: typeof ShieldCheck
    title: string
  }
> = {
  official: {
    label: '官方',
    tone: 'ok',
    Icon: ShieldCheck,
    title: '官方签名源（内置 ed25519 公钥验证），同源 Shadow DOM 运行',
  },
  verified: {
    label: '认证作者',
    tone: 'info',
    Icon: BadgeCheck,
    title: '官方信任名单认证作者（ed25519 验签），同源 Shadow DOM 运行',
  },
  community: {
    label: '社区来源',
    tone: 'warn',
    Icon: ShieldAlert,
    title: '未经官方签名的第三方或本地导入插件，仅校验 sha256，在无同源沙箱 iframe 中隔离运行',
  },
}

export function PluginTrustBadge({
  level,
  author,
  dangerCommunity = false,
  className,
}: {
  level: PluginTrustLevel
  author?: string
  dangerCommunity?: boolean
  className?: string
}) {
  const meta = TRUST_META[level] || TRUST_META.community
  const tone = level === 'community' && dangerCommunity ? 'err' : meta.tone
  const Icon = meta.Icon

  return (
    <Badge tone={tone} title={meta.title} className={cn('shrink-0', className)}>
      <Icon className="h-3 w-3 shrink-0" />
      <span>{meta.label}</span>
      {level === 'verified' && author && (
        <span className="opacity-80 font-normal max-w-[96px] truncate">· {author}</span>
      )}
    </Badge>
  )
}
