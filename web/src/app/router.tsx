import React, { Suspense, lazy, useEffect, useState } from 'react'
import { Navigate, createBrowserRouter } from 'react-router-dom'
import { Skeleton } from '@/design-system'
import { AppShell } from './AppShell'
import { RouteErrorElement } from './RouteErrorBoundary'

const LoginPage = lazy(() => import('@/features/auth/LoginPage'))

const DashboardPage = lazy(() => import('@/features/dashboard/DashboardPage'))
const RecommendPage = lazy(() => import('@/features/discover/RecommendPage'))
const DiscoverPage = lazy(() => import('@/features/discover/DiscoverPage'))
const BroadcastCalendarPage = lazy(() => import('@/features/calendar/BroadcastCalendarPage'))
const MediaBrowsePage = lazy(() => import('@/features/discover/MediaBrowsePage'))
const MediaDetailPage = lazy(() => import('@/features/media/MediaDetailPage'))
const PersonDetailPage = lazy(() => import('@/features/media/PersonDetailPage'))
const SearchPage = lazy(() => import('@/features/search/SearchPage'))
const SubscribePage = lazy(() => import('@/features/subscribe/SubscribePage'))
const DownloadsPage = lazy(() => import('@/features/downloads/DownloadsPage'))
const FilesPage = lazy(() => import('@/features/files/FilesPage'))
const HistoryPage = lazy(() => import('@/features/history/HistoryPage'))
const CloudWorkbenchPage = lazy(() => import('@/features/cloud/CloudWorkbenchPage'))
const SitesPage = lazy(() => import('@/features/sites/SitesPage'))
const WorkflowsPage = lazy(() => import('@/features/workflows/WorkflowsPage'))
const SettingsPage = lazy(() => import('@/features/settings/SettingsPage'))
const PluginsPage = lazy(() => import('@/features/plugins/PluginsPage'))
const PluginDetailPage = lazy(() => import('@/features/plugins/PluginDetailPage'))
const LogsPage = lazy(() => import('@/features/logs/LogsPage'))
const ProfilePage = lazy(() => import('@/features/profile/ProfilePage'))
const SetupWizardPage = lazy(() => import('@/features/setup/SetupWizardPage'))

/**
 * 路由分包加载兜底：延迟 180ms 再淡入骨架屏，避免局域网快速刷新/切页时闪现空白灰块。
 */
function PageFallback({ fullScreen = false }: { fullScreen?: boolean }) {
  const [visible, setVisible] = useState(false)
  useEffect(() => {
    const timer = window.setTimeout(() => setVisible(true), 180)
    return () => window.clearTimeout(timer)
  }, [])
  if (!visible) return null
  return (
    <div className={fullScreen ? 'min-h-dvh bg-[var(--bg-canvas)] p-6 space-y-4 animate-in fade-in duration-150' : 'space-y-4 animate-in fade-in duration-150'}>
      <Skeleton className="h-9 w-56" />
      <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
        <Skeleton className="h-36 w-full" />
        <Skeleton className="h-36 w-full" />
        <Skeleton className="h-36 w-full" />
      </div>
    </div>
  )
}

function withSuspense(node: React.ReactNode, fullScreen = false) {
  return <Suspense fallback={<PageFallback fullScreen={fullScreen} />}>{node}</Suspense>
}

// 存量旧路由与别名兼容重定向，防止 TG 卡片与旧书签 404
export const LEGACY_REDIRECTS: Array<{ from: string; to: string }> = [
  { from: '/dashboard', to: '/' },
  { from: '/setting', to: '/settings' },
  { from: '/downloading', to: '/downloads' },
  { from: '/filemanager', to: '/files' },
  { from: '/site', to: '/sites' },
  { from: '/workflow', to: '/workflows' },
  { from: '/plugin', to: '/plugins' },
  { from: '/subscribe-movie', to: '/subscribe/movie' },
  { from: '/subscribe-tv', to: '/subscribe/tv' },
]

export const routes = [
  {
    path: '/login',
    element: withSuspense(<LoginPage />, true),
    errorElement: <RouteErrorElement fullScreen />,
  },
  {
    path: '/setup',
    element: withSuspense(<SetupWizardPage />, true),
    errorElement: <RouteErrorElement fullScreen />,
  },
  {
    path: '/',
    element: <AppShell requireAuth />,
    errorElement: <RouteErrorElement fullScreen />,
    children: [
      {
        errorElement: <RouteErrorElement fullScreen={false} />,
        children: [
          { index: true, element: withSuspense(<DashboardPage />) },
          { path: 'recommend', element: withSuspense(<RecommendPage />) },
          { path: 'discover', element: withSuspense(<DiscoverPage />) },
          { path: 'calendar', element: withSuspense(<BroadcastCalendarPage />) },
          { path: 'browse/*', element: withSuspense(<MediaBrowsePage />) },
          { path: 'media/:id', element: withSuspense(<MediaDetailPage />) },
          { path: 'person/:id', element: withSuspense(<PersonDetailPage />) },
          { path: 'search', element: withSuspense(<SearchPage />) },
          { path: 'resource', element: withSuspense(<SearchPage />) },
          { path: 'subscribe', element: withSuspense(<SubscribePage />) },
          { path: 'subscribe/movie', element: withSuspense(<SubscribePage defaultMediaType="movie" />) },
          { path: 'subscribe/tv', element: withSuspense(<SubscribePage defaultMediaType="tv" />) },
          { path: 'downloads', element: withSuspense(<DownloadsPage />) },
          { path: 'files', element: withSuspense(<FilesPage />) },
          { path: 'history', element: withSuspense(<HistoryPage />) },
          { path: 'cloud', element: withSuspense(<CloudWorkbenchPage />) },
          { path: 'sites', element: withSuspense(<SitesPage />) },
          { path: 'workflows', element: withSuspense(<WorkflowsPage />) },
          { path: 'settings', element: withSuspense(<SettingsPage />) },
          { path: 'plugins', element: withSuspense(<PluginsPage />) },
          { path: 'plugins/:id', element: withSuspense(<PluginDetailPage />) },
          { path: 'logs', element: withSuspense(<LogsPage />) },
          { path: 'profile', element: withSuspense(<ProfilePage />) },
          ...LEGACY_REDIRECTS.map(r => ({
            path: r.from.replace(/^\//, ''),
            element: <Navigate to={r.to} replace />,
          })),
          { path: '*', element: <Navigate to="/" replace /> },
        ],
      },
    ],
  },
]

export const router = createBrowserRouter(routes)
