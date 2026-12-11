import path from 'node:path'
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { VitePWA } from 'vite-plugin-pwa'

import { PWA_NAVIGATE_FALLBACK_DENYLIST } from './src/app/pwaDenylist'

export default defineConfig({
  plugins: [
    react(),
    tailwindcss(),
    VitePWA({
      registerType: 'autoUpdate',
      injectRegister: 'auto',
      includeAssets: ['icons/logo.png', 'icons/icon-192.png', 'icons/icon-512.png'],
      manifest: {
        name: 'MoviePilot Neo',
        short_name: 'MP Neo',
        description: '新一代影视媒体自动化管理与极速 302 播放平台',
        theme_color: '#0C0D10',
        background_color: '#0C0D10',
        display: 'standalone',
        start_url: '/',
        scope: '/',
        icons: [
          {
            src: '/icons/icon-192.png',
            sizes: '192x192',
            type: 'image/png',
            purpose: 'any',
          },
          {
            src: '/icons/icon-512.png',
            sizes: '512x512',
            type: 'image/png',
            purpose: 'any maskable',
          },
        ],
      },
      workbox: {
        // 仅预缓存带内容哈希的静态资源与图标；严禁预缓存 index.html 避免发版后 SW 锁死旧壳
        globPatterns: ['assets/**/*.{js,css,svg,png,woff2}', 'icons/*.{svg,png}'],
        cleanupOutdatedCaches: true,
        clientsClaim: true,
        skipWaiting: true,
        navigateFallback: null,
        navigateFallbackDenylist: PWA_NAVIGATE_FALLBACK_DENYLIST,
        runtimeCaching: [
          {
            // 对完整 URL 的 pathname 匹配，确保 http(s)://host/api/... /redirect /emby /Videos /Items 100% 走 NetworkOnly
            urlPattern: ({ url }: { url: URL }) => /^\/(api\/|redirect|emby|Videos\/|Items\/)/.test(url.pathname),
            handler: 'NetworkOnly',
          },
          {
            // 页面导航请求始终优先走网络获取最新 index.html
            urlPattern: ({ request }: { request: Request }) => request.mode === 'navigate',
            handler: 'NetworkFirst',
            options: {
              cacheName: 'mp-html-pages',
              networkTimeoutSeconds: 3,
            },
          },
        ],
      },
    }),
  ],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, 'src'),
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: process.env.VITE_API_PROXY_TARGET || 'http://127.0.0.1:3001',
        changeOrigin: true,
      },
      '/redirect': {
        target: process.env.VITE_API_PROXY_TARGET || 'http://127.0.0.1:3001',
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks: {
          'react-vendor': ['react', 'react-dom', 'react-router-dom'],
          'query-table': ['@tanstack/react-query', '@tanstack/react-table', '@tanstack/react-virtual', 'zustand'],
          'xyflow-vendor': ['@xyflow/react'],
          'radix-vendor': [
            '@radix-ui/react-dialog',
            '@radix-ui/react-dropdown-menu',
            '@radix-ui/react-popover',
            '@radix-ui/react-select',
            '@radix-ui/react-switch',
            '@radix-ui/react-tabs',
            '@radix-ui/react-tooltip',
            '@radix-ui/react-checkbox',
            '@radix-ui/react-scroll-area',
            '@radix-ui/react-separator',
          ],
          'icons-vendor': ['lucide-react'],
        },
      },
    },
  },
})
