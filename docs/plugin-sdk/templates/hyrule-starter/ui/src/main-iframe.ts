import { createApp } from 'vue'
import App from './App.vue'
import { createIframeBridge, observeIframeHeight } from './bridge'
import './style.css'

/**
 * community 信任等级 sandbox iframe 入口（不带 allow-same-origin）。
 * 通过 postMessage 桥与主站通信，并通过 ResizeObserver 自动同步高度。
 */
const root = document.getElementById('app')!
const bridge = createIframeBridge('HyruleSubtitleStarter')
const app = createApp(App, { bridge })
app.mount(root)
observeIframeHeight(root)
