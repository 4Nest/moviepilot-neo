import React, { useEffect, useState } from 'react'
import { Check, Copy, Download, Pencil, ScanSearch, Sparkles, Trash2, Wand2 } from 'lucide-react'
import { Button, Drawer, formatBytes, toast } from '@/design-system'
import type { FileItem } from '@/lib/api/types'

function formatFullDate(tsSec?: number): string {
  if (!tsSec) return '—'
  const d = new Date(tsSec * 1000)
  if (Number.isNaN(d.getTime())) return '—'
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

// 局域网 HTTP 访问时 navigator.clipboard 不可用，回退到 execCommand 复制
async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 继续走回退方案
  }
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch {
    return false
  }
}

function InfoRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="grid grid-cols-[72px_1fr] gap-3 py-2 border-b border-[var(--mp-hairline)] last:border-b-0 text-xs">
      <dt className="text-[var(--fg-muted)]">{label}</dt>
      <dd className="min-w-0 text-[var(--fg-primary)]">{children}</dd>
    </div>
  )
}

export interface FileInfoDrawerProps {
  item: FileItem | null
  storageName: string
  isLocalFile: boolean
  downloading: boolean
  onOpenChange: (open: boolean) => void
  onTransfer: (item: FileItem) => void
  onScrape: (item: FileItem) => void
  onRecognize: (item: FileItem) => void
  onRename: (item: FileItem) => void
  onDownload: (item: FileItem) => void
  onDelete: (item: FileItem) => void
}

export function FileInfoDrawer({
  item,
  storageName,
  isLocalFile,
  downloading,
  onOpenChange,
  onTransfer,
  onScrape,
  onRecognize,
  onRename,
  onDownload,
  onDelete,
}: FileInfoDrawerProps) {
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    setCopied(false)
  }, [item?.path])

  useEffect(() => {
    if (!copied) return
    const t = window.setTimeout(() => setCopied(false), 1500)
    return () => window.clearTimeout(t)
  }, [copied])

  const handleCopyPath = async () => {
    if (!item) return
    const ok = await copyText(item.path)
    if (ok) {
      setCopied(true)
      toast.success('已复制完整路径')
    } else {
      toast.error('复制失败，请手动选择路径文本')
    }
  }

  const ext = item ? (item.extension || item.name.split('.').pop() || '').toUpperCase() : ''

  return (
    <Drawer open={Boolean(item)} onOpenChange={onOpenChange} title="文件信息" description={item?.name}>
      {item && (
        <div className="space-y-5">
          <dl className="mp-well px-3.5 py-1">
            <InfoRow label="名称">
              <span className="break-all">{item.name}</span>
            </InfoRow>
            <InfoRow label="大小">
              <span className="font-mono tabular-nums">{formatBytes(item.size || 0)}</span>
              {typeof item.size === 'number' && item.size > 0 && (
                <span className="ml-1.5 font-mono tabular-nums text-[var(--fg-muted)]">
                  （{item.size.toLocaleString()} 字节）
                </span>
              )}
            </InfoRow>
            <InfoRow label="完整路径">
              <div className="flex items-start gap-1.5">
                <span className="flex-1 min-w-0 font-mono break-all select-all text-[var(--fg-secondary)]">
                  {item.path}
                </span>
                <Button
                  size="icon-sm"
                  variant="ghost"
                  onClick={() => void handleCopyPath()}
                  aria-label="复制完整路径"
                  title="复制完整路径"
                  className="-mt-1 shrink-0"
                >
                  {copied ? (
                    <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" />
                  ) : (
                    <Copy className="h-3.5 w-3.5" />
                  )}
                </Button>
              </div>
            </InfoRow>
            <InfoRow label="修改时间">
              <span className="font-mono tabular-nums">{formatFullDate(item.modify_time)}</span>
            </InfoRow>
            <InfoRow label="存储">{storageName}</InfoRow>
            {ext && (
              <InfoRow label="类型">
                <span className="font-mono">{ext}</span>
              </InfoRow>
            )}
            {item.pickcode && (
              <InfoRow label="提取码">
                <span className="font-mono">{item.pickcode}</span>
              </InfoRow>
            )}
          </dl>

          <div className="space-y-2">
            <div className="grid grid-cols-2 gap-2">
              <Button variant="primary" size="md" onClick={() => onTransfer(item)}>
                <Wand2 className="h-3.5 w-3.5" />
                整理
              </Button>
              <Button variant="secondary" size="md" onClick={() => onScrape(item)}>
                <Sparkles className="h-3.5 w-3.5" />
                刮削
              </Button>
            </div>
            <div className="grid grid-cols-2 gap-2">
              <Button variant="ghost" size="sm" onClick={() => onRecognize(item)}>
                <ScanSearch className="h-3.5 w-3.5" />
                识别媒体
              </Button>
              <Button variant="ghost" size="sm" onClick={() => onRename(item)}>
                <Pencil className="h-3.5 w-3.5" />
                重命名
              </Button>
              {isLocalFile && (
                <Button variant="ghost" size="sm" loading={downloading} onClick={() => onDownload(item)}>
                  {!downloading && <Download className="h-3.5 w-3.5" />}
                  下载文件
                </Button>
              )}
              <Button
                variant="ghost"
                size="sm"
                onClick={() => onDelete(item)}
                className="text-[var(--status-err)] hover:text-[var(--status-err)] hover:bg-[var(--status-err-soft)]"
              >
                <Trash2 className="h-3.5 w-3.5" />
                删除
              </Button>
            </div>
          </div>
        </div>
      )}
    </Drawer>
  )
}
