import React from 'react'
import ReactDOM from 'react-dom'
import * as ReactQuery from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  ArrowUpRight,
  Calendar,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Cloud,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  Eye,
  File,
  Film,
  Filter,
  FlaskConical,
  Folder,
  Globe,
  HardDrive,
  Info,
  KeyRound,
  Lock,
  Pause,
  Play,
  Plus,
  Power,
  Puzzle,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  Search,
  Settings,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  Upload,
  User,
  UserPlus,
  Users,
  Workflow,
  X,
  XCircle,
  Zap,
} from 'lucide-react'
import * as DesignSystem from '@/design-system'
import { api } from '@/lib/api/client'
import { createFetchSSE } from '@/lib/api/sse'
import { useUIStore } from '@/stores/uiStore'

export const pluginIconRegistry = {
  Activity,
  AlertTriangle,
  ArrowLeft,
  ArrowUpRight,
  Calendar,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Cloud,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  Eye,
  File,
  Film,
  Filter,
  FlaskConical,
  Folder,
  Globe,
  HardDrive,
  Info,
  KeyRound,
  Lock,
  Pause,
  Play,
  Plus,
  Power,
  Puzzle,
  RefreshCw,
  RotateCcw,
  Save,
  ScrollText,
  Search,
  Settings,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  Upload,
  User,
  UserPlus,
  Users,
  Workflow,
  X,
  XCircle,
  Zap,
}

export interface MPPluginSDK {
  version: string
  React: typeof React
  ReactDOM: typeof ReactDOM
  ReactQuery: typeof ReactQuery
  lucide: typeof pluginIconRegistry
  ui: typeof DesignSystem
  api: typeof api
  createFetchSSE: typeof createFetchSSE
  toast: typeof DesignSystem.toast
  openLogModal: (opts?: { scope?: string; traceId?: string; search?: string }) => void
}

declare global {
  interface Window {
    __MP_PLUGIN_SDK__?: MPPluginSDK
    MoviePilotAPI?: typeof api
  }
}

/**
 * Host Singleton Bridge：向轻量共享 ESM 插件面板暴露唯一 React/Query/UI 原语实例，
 * 避免双 React Hook 冲突与 Shadow DOM 样式割裂，确保暗/亮主题与 Radix 浮层原生一致。
 */
export function initHostPluginSDK(): MPPluginSDK {
  if (typeof window === 'undefined') {
    return buildSDK()
  }
  if (!window.__MP_PLUGIN_SDK__) {
    window.__MP_PLUGIN_SDK__ = buildSDK()
  }
  if (!window.MoviePilotAPI) {
    window.MoviePilotAPI = api
  }
  return window.__MP_PLUGIN_SDK__
}

function buildSDK(): MPPluginSDK {
  return {
    version: '2.0.0',
    React,
    ReactDOM,
    ReactQuery,
    lucide: pluginIconRegistry,
    ui: DesignSystem,
    api,
    createFetchSSE,
    toast: DesignSystem.toast,
    openLogModal: opts => useUIStore.getState().openLogModal(opts),
  }
}
