import { createApp } from 'vue'
import App from './App.vue'
import { createShadowBridge, type HostMountContext } from './bridge'
import './style.css'

/**
 * official / verified 信任等级同源 Shadow DOM 挂载入口。
 * 宿主创建 open ShadowRoot、注入 esm_css 并传入 portalRoot 与受限 ctx。
 */
export function mount(container: HTMLElement, ctx: HostMountContext): () => void {
  const bridge = createShadowBridge(ctx)
  const app = createApp(App, { bridge })
  app.mount(container)
  return () => {
    app.unmount()
  }
}
