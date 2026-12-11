import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import { EsmPluginMount, type EsmModuleExports } from '@/plugin-runtime/EsmPluginMount'
import {
  MP_PLUGIN_BRIDGE_CHANNEL,
  createPluginMountContext,
  resolveScopedProxyUrl,
} from '@/plugin-runtime/hostBridge'
import {
  isAllowedPluginAssetUrl,
  resolvePluginCssUrl,
  resolvePluginEsmUrl,
  resolvePluginIframeUrl,
} from '@/plugin-runtime/resolvePluginUrl'
import { useAuthStore } from '@/stores/authStore'
import { useUIStore } from '@/stores/uiStore'
import { useToastStore } from '@/design-system'

describe('阶段 D1: 插件 URL 安全隔离、Shadow DOM 挂载与 community iframe 桥', () => {
  beforeEach(() => {
    useUIStore.setState({ theme: 'dark', themePreference: 'dark' })
    const origAuthState = useAuthStore.getState()
    vi.spyOn(useAuthStore, 'getState').mockReturnValue({
      ...origAuthState,
      token: 'secret-superadmin-jwt-token',
      user: null,
    })
    useToastStore.setState({ items: [] })
  })

  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  describe('resolvePluginUrl 资产白名单与防缓存参数', () => {
    it('彻底拒绝 https://、http://、//、javascript:、data: 等远程或非法 ESM 入口', () => {
      expect(resolvePluginEsmUrl('SubtitleMaster', 'https://evil.example.com/panel.mjs')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', 'http://evil.example.com/panel.mjs')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', '//evil.example.com/panel.mjs')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', 'javascript:alert(1)')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', 'data:text/javascript,alert(1)')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', '../OtherPlugin/ui/index.mjs')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', 'ui/%2e%2e/%2e%2e/secret.mjs')).toBeUndefined()
      expect(resolvePluginEsmUrl('SubtitleMaster', '/api/v1/plugin/assets/OtherPlugin/ui/index.mjs')).toBeUndefined()
      expect(isAllowedPluginAssetUrl('SubtitleMaster', 'https://cdn.example.com/a.mjs')).toBe(false)
    })

    it('允许本插件 /api/v1/plugin/assets/<id>/... 并自动附加 ?v=<version>-<sha8>', () => {
      expect(
        resolvePluginEsmUrl('SubtitleMaster', 'ui/dist/index.mjs', {
          version: '1.2.24',
          sha: 'a1b2c3d4e5f67890',
        }),
      ).toBe('/api/v1/plugin/assets/SubtitleMaster/ui/dist/index.mjs?v=1.2.24-a1b2c3d4')

      expect(
        resolvePluginCssUrl('SubtitleMaster', './ui/dist/style.css', '1.2.24-deadbeef'),
      ).toBe('/api/v1/plugin/assets/SubtitleMaster/ui/dist/style.css?v=1.2.24-deadbeef')

      expect(
        resolvePluginIframeUrl('SubtitleMaster', undefined, { version: '1.2.24', sha: '123456789abc' }),
      ).toBe('/api/v1/plugin/assets/SubtitleMaster/ui/index.html?v=1.2.24-12345678')

      // 显式传入远程 iframe URL 也必须拒绝
      expect(resolvePluginIframeUrl('SubtitleMaster', 'https://evil.example.com/frame.html')).toBeUndefined()
    })
  })

  describe('hostBridge proxyBaseUrl 范围限定与 signUrl', () => {
    it('resolveScopedProxyUrl 严格限定在本插件 proxy 前缀内，拒绝路径穿越与跨插件访问', () => {
      expect(resolveScopedProxyUrl('HyruleSub', 'upload')).toBe('/api/v1/plugin/proxy/HyruleSub/upload')
      expect(resolveScopedProxyUrl('HyruleSub', '/subtitles/list?page=1')).toBe(
        '/api/v1/plugin/proxy/HyruleSub/subtitles/list?page=1',
      )
      expect(resolveScopedProxyUrl('HyruleSub', '/api/v1/plugin/proxy/HyruleSub/status')).toBe(
        '/api/v1/plugin/proxy/HyruleSub/status',
      )

      expect(() => resolveScopedProxyUrl('HyruleSub', 'https://evil.example.com/x')).toThrow(/越界/)
      expect(() => resolveScopedProxyUrl('HyruleSub', '/api/v1/system/setting')).toThrow(/越界/)
      expect(() => resolveScopedProxyUrl('HyruleSub', '/api/v1/plugin/proxy/OtherPlugin/secret')).toThrow(/越界/)
      expect(() => resolveScopedProxyUrl('HyruleSub', '../OtherPlugin/secret')).toThrow(/越界/)
    })

    it('ctx.fetch 附带 Bearer 并剥离伪造 X-MP-* 头，ctx.signUrl 调 POST /api/v1/plugin/proxy-sign', async () => {
      const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
        const url = String(input)
        if (url === '/api/v1/plugin/proxy-sign') {
          return new Response(
            JSON.stringify({ url: '/api/v1/plugin/proxy/HyruleSub/thumb.jpg?sig=short-lived-token' }),
            { status: 200, headers: { 'content-type': 'application/json' } },
          )
        }
        const headers = new Headers(init?.headers)
        expect(headers.get('Authorization')).toBe('Bearer secret-superadmin-jwt-token')
        expect(headers.get('X-MP-Actor')).toBeNull()
        return new Response(JSON.stringify({ ok: true }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        })
      })

      const managed = createPluginMountContext({
        pluginId: 'HyruleSub',
        trustLevel: 'verified',
        portalRoot: null,
      })

      const res = await managed.ctx.fetch('subtitles/ping', {
        headers: { 'X-MP-Actor': 'spoofed-admin' },
      })
      expect(res.ok).toBe(true)
      expect(fetchSpy).toHaveBeenCalledWith(
        '/api/v1/plugin/proxy/HyruleSub/subtitles/ping',
        expect.objectContaining({ credentials: 'same-origin' }),
      )

      const signed = await managed.ctx.signUrl('thumb.jpg')
      expect(signed).toBe('/api/v1/plugin/proxy/HyruleSub/thumb.jpg?sig=short-lived-token')
      managed.dispose()
    })
  })

  describe('official / verified Shadow DOM 挂载与卸载', () => {
    it('verified 插件在 open Shadow DOM 内挂载，注入 esm_css、提供 portalRoot、同步 data-theme 并在卸载时清理', async () => {
      const cleanupSpy = vi.fn()
      const themeEvents: string[] = []
      let capturedPortalRoot: HTMLElement | null = null
      let capturedProxyBase = ''

      const loader = vi.fn(async (url: string): Promise<EsmModuleExports> => {
        expect(url).toBe('/api/v1/plugin/assets/VerifiedSub/ui/dist/index.mjs?v=1.2.0-abcdef12')
        return {
          mount: (container, ctx) => {
            capturedPortalRoot = ctx.portalRoot
            capturedProxyBase = ctx.proxyBaseUrl
            const el = document.createElement('div')
            el.id = 'verified-plugin-inner'
            el.textContent = `Theme:${ctx.theme}`
            container.appendChild(el)

            const unsub = ctx.onThemeChange(next => {
              themeEvents.push(next)
              el.textContent = `Theme:${next}`
            })
            return () => {
              unsub()
              cleanupSpy()
            }
          },
        }
      })

      const { container, unmount } = render(
        <EsmPluginMount
          pluginId="VerifiedSub"
          trustLevel="verified"
          esmUrl="ui/dist/index.mjs"
          esmCss="ui/dist/style.css"
          assetsVersion={{ version: '1.2.0', sha: 'abcdef123456' }}
          moduleLoader={loader}
        />,
      )

      await waitFor(() => {
        const host = container.querySelector('[data-plugin-shadow-host="VerifiedSub"]') as HTMLElement | null
        expect(host?.shadowRoot?.querySelector('#verified-plugin-inner')?.textContent).toBe('Theme:dark')
      })

      const host = container.querySelector('[data-plugin-shadow-host="VerifiedSub"]') as HTMLElement
      const shadow = host.shadowRoot!
      expect(shadow).toBeTruthy()
      expect(host.dataset.theme).toBe('dark')

      // 自动注入 esm_css（带版本参数）
      const cssLink = shadow.querySelector('link[rel="stylesheet"]') as HTMLLinkElement | null
      expect(cssLink).toBeTruthy()
      expect(cssLink?.getAttribute('href')).toBe(
        '/api/v1/plugin/assets/VerifiedSub/ui/dist/style.css?v=1.2.0-abcdef12',
      )

      // portalRoot 位于 shadowRoot 内且存在
      expect(capturedPortalRoot).toBeTruthy()
      expect(shadow.contains(capturedPortalRoot)).toBe(true)
      expect(capturedProxyBase).toBe('/api/v1/plugin/proxy/VerifiedSub')

      // 切换宿主主题，Shadow DOM 内部 data-theme 与插件回调同步更新
      act(() => {
        useUIStore.getState().setTheme('light')
      })

      expect(host.dataset.theme).toBe('light')
      expect((shadow.querySelector('[data-mp-plugin-root="true"]') as HTMLElement).dataset.theme).toBe('light')
      expect((shadow.querySelector('[data-mp-portal-root="true"]') as HTMLElement).dataset.theme).toBe('light')
      expect(themeEvents).toEqual(['light'])
      expect(shadow.querySelector('#verified-plugin-inner')?.textContent).toBe('Theme:light')

      // 卸载时触发 cleanup 并清空 shadowRoot
      unmount()
      expect(cleanupSpy).toHaveBeenCalledTimes(1)
      expect(shadow.childNodes.length).toBe(0)
    })

    it('official 插件向下兼容旧 React default 导出直挂', async () => {
      const LegacyPanel: React.FC<{ pluginId: string }> = ({ pluginId }) => (
        <div data-testid="legacy-official-panel">Legacy {pluginId}</div>
      )

      const loader = vi.fn(async (): Promise<EsmModuleExports> => ({
        default: LegacyPanel,
      }))

      render(
        <EsmPluginMount
          pluginId="SeedCleaner"
          trustLevel="official"
          esmUrl="ui/dist/index.mjs"
          moduleLoader={loader}
        />,
      )

      expect(await screen.findByTestId('legacy-official-panel')).toHaveTextContent('Legacy SeedCleaner')
    })

    it('拒绝直接传入 https:// 远程 ESM 地址，绝不触发 moduleLoader', () => {
      const loader = vi.fn()
      render(
        <EsmPluginMount
          pluginId="VerifiedSub"
          trustLevel="verified"
          esmUrl="https://attacker.example.com/steal-jwt.mjs"
          moduleLoader={loader}
        />,
      )

      expect(screen.getByText(/已拦截非本地插件资产地址/)).toBeInTheDocument()
      expect(loader).not.toHaveBeenCalled()
    })
  })

  describe('community 沙箱 iframe 与 postMessage 受限桥', () => {
    it('community 渲染 sandbox="allow-scripts allow-forms"（严禁 allow-same-origin），支持 resize 与受限 postMessage 桥', async () => {
      const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async input => {
        const url = String(input)
        if (url === '/api/v1/plugin/proxy/HyruleCommunity/subtitles') {
          return new Response(JSON.stringify({ items: ['zh.ass'] }), {
            status: 200,
            headers: { 'content-type': 'application/json' },
          })
        }
        return new Response('not found', { status: 404 })
      })

      const { container } = render(
        <EsmPluginMount
          pluginId="HyruleCommunity"
          trustLevel="community"
          assetsVersion="1.2.24-cafe1234"
        />,
      )

      const iframe = container.querySelector('iframe[data-plugin-iframe="HyruleCommunity"]') as HTMLIFrameElement
      expect(iframe).toBeTruthy()
      expect(iframe.getAttribute('sandbox')).toBe('allow-scripts allow-forms')
      expect(iframe.getAttribute('sandbox')).not.toContain('allow-same-origin')
      expect(iframe.getAttribute('src')).toBe(
        '/api/v1/plugin/assets/HyruleCommunity/ui/index.html?v=1.2.24-cafe1234',
      )

      // 模拟 iframe contentWindow
      const postedToIframe: unknown[] = []
      const fakeContentWindow = {
        postMessage: (msg: unknown) => {
          postedToIframe.push(msg)
        },
      } as unknown as Window
      Object.defineProperty(iframe, 'contentWindow', {
        value: fakeContentWindow,
        configurable: true,
      })

      // 1) ResizeObserver 高度消息自适应
      act(() => {
        window.dispatchEvent(
          new MessageEvent('message', {
            source: fakeContentWindow,
            data: { channel: MP_PLUGIN_BRIDGE_CHANNEL, version: 1, type: 'resize', height: 680 },
          }),
        )
      })
      expect(iframe.style.height).toBe('680px')

      // 2) 合法 proxy 前缀 fetch 请求由宿主代发并返回响应
      await act(async () => {
        window.dispatchEvent(
          new MessageEvent('message', {
            source: fakeContentWindow,
            data: {
              channel: MP_PLUGIN_BRIDGE_CHANNEL,
              version: 1,
              type: 'request',
              id: 'req-1',
              method: 'fetch',
              payload: { path: 'subtitles', method: 'GET' },
            },
          }),
        )
      })

      await waitFor(() => {
        expect(postedToIframe).toContainEqual(
          expect.objectContaining({
            channel: MP_PLUGIN_BRIDGE_CHANNEL,
            type: 'response',
            id: 'req-1',
            ok: true,
            data: expect.objectContaining({
              status: 200,
              body: '{"items":["zh.ass"]}',
              bodyEncoding: 'text',
            }),
          }),
        )
      })
      expect(fetchSpy).toHaveBeenCalledWith(
        '/api/v1/plugin/proxy/HyruleCommunity/subtitles',
        expect.anything(),
      )

      // 3) 越界路径（试图访问主站 API 或其他插件）被宿主桥拒绝
      await act(async () => {
        window.dispatchEvent(
          new MessageEvent('message', {
            source: fakeContentWindow,
            data: {
              channel: MP_PLUGIN_BRIDGE_CHANNEL,
              version: 1,
              type: 'request',
              id: 'req-evil',
              method: 'fetch',
              payload: { path: '/api/v1/user/list', method: 'GET' },
            },
          }),
        )
      })

      await waitFor(() => {
        expect(postedToIframe).toContainEqual(
          expect.objectContaining({
            channel: MP_PLUGIN_BRIDGE_CHANNEL,
            type: 'response',
            id: 'req-evil',
            ok: false,
            error: expect.stringContaining('越界'),
          }),
        )
      })

      // 4) 宿主主题切换主动推送到 iframe
      act(() => {
        useUIStore.getState().setTheme('light')
      })
      expect(postedToIframe).toContainEqual(
        expect.objectContaining({
          channel: MP_PLUGIN_BRIDGE_CHANNEL,
          type: 'theme',
          theme: 'light',
        }),
      )
    })

    it('community 传入远程 https:// iframe 入口时被安全拦截', () => {
      const { container } = render(
        <EsmPluginMount
          pluginId="HyruleCommunity"
          trustLevel="community"
          iframeUrl="https://evil.example.com/phish.html"
        />,
      )
      expect(screen.getByText(/已拦截非本地插件资产地址/)).toBeInTheDocument()
      expect(container.querySelector('iframe')).toBeNull()
    })
  })
})
