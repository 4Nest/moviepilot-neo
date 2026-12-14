import type { NeoLogRecord } from '@/lib/api/types'

export interface LogActionHint {
  title: string
  actionLabel: string
  to: string
}

/**
 * 根据日志所属板块与正文关键字，生成可直达处置的配置/排查入口，避免用户面对报错只能乾看或清空。
 */
export function resolveLogTroubleshootingHint(rec: NeoLogRecord): LogActionHint | null {
  const scope = (rec.scope || '').toLowerCase()
  const msg = (rec.msg || rec.message || '').toLowerCase()
  const fieldsText = rec.fields ? JSON.stringify(rec.fields).toLowerCase() : ''
  const combined = `${msg} ${fieldsText}`

  if (
    combined.includes('permission denied') ||
    combined.includes('/media/strm') ||
    combined.includes('strm')
  ) {
    return {
      title: '本地 STRM 写入权限或路径投影异常，可在 STRM 工作台核对根目录与巡检自愈。',
      actionLabel: '前往 STRM 维护',
      to: '/cloud?tab=strm',
    }
  }

  if (
    scope === 'cloud115' ||
    combined.includes('115') ||
    combined.includes('refresh_token') ||
    combined.includes('pick_code') ||
    combined.includes('40140137')
  ) {
    return {
      title: '115 网盘授权或风控状态异常，请检查 OpenAPI / Cookie 通道状态并确认风控冷却。',
      actionLabel: '检查 115 通道',
      to: '/cloud?tab=cloud115',
    }
  }

  if (scope === 'mediaproxy' || combined.includes('mediaproxy') || combined.includes('302') || combined.includes('neowarp')) {
    return {
      title: 'Neo-Warp 302 反代请求异常，建议检查上游 Emby/Jellyfin 地址与直链预热参数。',
      actionLabel: '检查 302 反代',
      to: '/cloud?tab=neowarp',
    }
  }

  if (
    scope === 'download' ||
    combined.includes('qbittorrent') ||
    combined.includes('transmission') ||
    combined.includes('403 forbidden')
  ) {
    return {
      title: '下载器连接或鉴权失败（常见于主机地址、账号密码变更或路径映射不一致）。',
      actionLabel: '检查下载器配置',
      to: '/settings?tab=system&section=sec-system-downloaders',
    }
  }

  if (
    combined.includes('站点') ||
    combined.includes('cookie') ||
    combined.includes('代理') ||
    combined.includes('proxy') ||
    combined.includes('cloudflare') ||
    scope === 'search'
  ) {
    return {
      title: '站点请求或代理链路受阻，可在站点管理测试连通性与更新 Cookie。',
      actionLabel: '检查站点与代理',
      to: '/sites',
    }
  }

  if (scope === 'mediaserver' || combined.includes('emby') || combined.includes('plex') || combined.includes('jellyfin')) {
    return {
      title: '媒体服务器连通或刷新失败，请检查媒体服主机地址与 API Key。',
      actionLabel: '检查媒体服务器',
      to: '/settings?tab=system&section=sec-system-mediaservers',
    }
  }

  if (scope === 'notification' || combined.includes('telegram') || combined.includes('推送')) {
    return {
      title: '消息通知发送受阻，请确认推送开关、代理出口与 Bot 凭据配置。',
      actionLabel: '检查通知渠道',
      to: '/settings?tab=notification',
    }
  }

  if (scope === 'transfer' || scope === 'metadata') {
    return {
      title: '识别或整理环节异常，可检查目录整理规则或前往媒体整理台重试。',
      actionLabel: '前往媒体整理',
      to: '/history',
    }
  }

  if (scope === 'subscribe') {
    return {
      title: '订阅追更处理遇到异常，可查看订阅规则与站点绑定配置。',
      actionLabel: '查看订阅列表',
      to: '/subscribe/tv',
    }
  }

  if (scope === 'workflow') {
    return {
      title: '工作流节点执行异常，建议检查流程编排与节点参数。',
      actionLabel: '打开工作流',
      to: '/workflows',
    }
  }

  return null
}
