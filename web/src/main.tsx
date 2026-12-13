import React from 'react'
import ReactDOM from 'react-dom/client'
import { RouterProvider } from 'react-router-dom'
import { QueryClientProvider } from '@tanstack/react-query'
import { ToastViewport, TooltipProvider } from '@/design-system'
import { initHostPluginSDK } from '@/plugin-runtime/hostBridge'
import { queryClient } from '@/app/queryClient'
import { AppErrorBoundary } from '@/app/RouteErrorBoundary'
import { router } from '@/app/router'
import '@/design-system/tokens.css'

// 启动即暴露 Host Singleton Bridge，供共享 ESM 插件无冲突复用 React/Query/UI 原语
initHostPluginSDK()

// 主动探测 Service Worker 更新，新版本接管后自动重载一次，避免浏览器停留在旧版预缓存壳
if (typeof window !== 'undefined' && 'serviceWorker' in navigator) {
  const SW_RELOAD_GUARD_KEY = 'mp-neo-sw-reloaded-at'
  const hadController = Boolean(navigator.serviceWorker.controller)
  navigator.serviceWorker.addEventListener('controllerchange', () => {
    if (!hadController) return
    try {
      const last = Number(sessionStorage.getItem(SW_RELOAD_GUARD_KEY) || '0')
      if (Date.now() - last < 10_000) return
      sessionStorage.setItem(SW_RELOAD_GUARD_KEY, String(Date.now()))
    } catch {
      // ignore storage errors
    }
    window.location.reload()
  })
  void navigator.serviceWorker
    .getRegistrations()
    .then(regs => Promise.all(regs.map(reg => reg.update().catch(() => undefined))))
    .catch(() => undefined)
}

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <AppErrorBoundary fullScreen>
      <QueryClientProvider client={queryClient}>
        <TooltipProvider delayDuration={250}>
          <RouterProvider router={router} />
          <ToastViewport />
        </TooltipProvider>
      </QueryClientProvider>
    </AppErrorBoundary>
  </React.StrictMode>,
)
