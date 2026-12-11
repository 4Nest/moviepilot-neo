<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import type { HyruleBridge, ThemeMode } from './bridge'

const props = defineProps<{ bridge: HyruleBridge }>()

const theme = ref<ThemeMode>(props.bridge.getTheme())
const loading = ref(false)
const statusData = ref<any>(null)
const selectedFile = ref<File | null>(null)
const targetDir = ref('/media')
const uploadTarget = ref<'library_local' | 'strm_dir' | 'cloud'>('library_local')
const recognizeTitle = ref('Interstellar.2014.1080p.BluRay.H264-Test.mkv')
const recognizeResult = ref<any>(null)
const embyPath = ref('/media/外语电影/星际穿越 (2014)')
const modalOpen = ref(false)
const modalTitle = ref('')
const modalContent = ref('')
const signedPreviewUrl = ref('')

let unsubTheme: (() => void) | null = null

async function loadStatus() {
  loading.value = true
  try {
    const res = await props.bridge.fetchJSON('/status')
    statusData.value = res.data || res
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '获取状态失败')
  } finally {
    loading.value = false
  }
}

async function triggerCatchup() {
  loading.value = true
  try {
    const res = await props.bridge.fetchJSON('/catchup', { method: 'POST', body: {} })
    props.bridge.toast('success', res.message || '游标补拉完成')
    await loadStatus()
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '游标补拉失败')
  } finally {
    loading.value = false
  }
}

async function handleUpload() {
  if (!selectedFile.value) {
    props.bridge.toast('info', '请先选择字幕文件（.srt / .ass / .zip）')
    return
  }
  loading.value = true
  try {
    const res = await props.bridge.uploadFile('/upload', selectedFile.value, {
      target: uploadTarget.value,
      dest_dir: targetDir.value,
    })
    props.bridge.toast('success', res.message || '上传成功')
    if (res?.data?.download_path) {
      signedPreviewUrl.value = await props.bridge.signUrl(res.data.download_path)
    }
    await loadStatus()
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '上传失败')
  } finally {
    loading.value = false
  }
}

async function handleRecognize() {
  loading.value = true
  try {
    const res = await props.bridge.fetchJSON('/recognize', {
      method: 'POST',
      body: { title: recognizeTitle.value },
    })
    recognizeResult.value = res.data || res
    modalTitle.value = '识别与 TMDB 详情'
    modalContent.value = JSON.stringify(recognizeResult.value, null, 2)
    modalOpen.value = true
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '识别失败')
  } finally {
    loading.value = false
  }
}

async function handleRefreshEmby() {
  loading.value = true
  try {
    const res = await props.bridge.fetchJSON('/refresh-emby', {
      method: 'POST',
      body: { path: embyPath.value, mode: 'by_path' },
    })
    props.bridge.toast('success', res.message || '已触发 Emby 局部刷新')
  } catch (err: any) {
    props.bridge.toast('error', err?.message || '刷新失败')
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  unsubTheme = props.bridge.onThemeChange(t => {
    theme.value = t
  })
  void loadStatus()
})

onBeforeUnmount(() => {
  unsubTheme?.()
})
</script>

<template>
  <div class="hyrule-root" :data-theme="theme">
    <header class="hyrule-header">
      <div>
        <h2>海拉鲁字幕工坊（Plugin API v1 参考模板）</h2>
        <p class="hyrule-sub">
          挂载模式：<strong>{{ bridge.mode }}</strong> · 游标 ID：
          <code>{{ statusData?.last_transfer_id ?? 0 }}</code>
        </p>
      </div>
      <div class="hyrule-actions">
        <button class="hyrule-btn" :disabled="loading" @click="loadStatus">刷新状态</button>
        <button class="hyrule-btn hyrule-btn-primary" :disabled="loading" @click="triggerCatchup">
          游标补拉整理历史
        </button>
      </div>
    </header>

    <section class="hyrule-grid">
      <div class="hyrule-card">
        <h3>1. Multipart 字幕上传与写回</h3>
        <input
          type="file"
          accept=".srt,.ass,.ssa,.vtt,.sup,.zip"
          @change="e => (selectedFile = (e.target as HTMLInputElement).files?.[0] || null)"
        />
        <div class="hyrule-row">
          <select v-model="uploadTarget" class="hyrule-input">
            <option value="library_local">本地媒体库 (library_local)</option>
            <option value="strm_dir">STRM 目录 (strm_dir)</option>
            <option value="cloud">115 云盘限速队列 (cloud)</option>
          </select>
          <input v-model="targetDir" class="hyrule-input" placeholder="目标目录，如 /media/电影" />
        </div>
        <button class="hyrule-btn hyrule-btn-primary" :disabled="loading" @click="handleUpload">
          上传并落地字幕
        </button>
        <a v-if="signedPreviewUrl" :href="signedPreviewUrl" target="_blank" rel="noreferrer" class="hyrule-link">
          下载已上传文件（60s 短时签名链接）
        </a>
      </div>

      <div class="hyrule-card">
        <h3>2. NeoLex 识别 / TMDB 查询 & Emby 局部刷新</h3>
        <div class="hyrule-row">
          <input v-model="recognizeTitle" class="hyrule-input" placeholder="输入文件名或标题" />
          <button class="hyrule-btn" :disabled="loading" @click="handleRecognize">识别</button>
        </div>
        <div class="hyrule-row">
          <input v-model="embyPath" class="hyrule-input" placeholder="Emby 媒体路径" />
          <button class="hyrule-btn" :disabled="loading" @click="handleRefreshEmby">按路径刷新 Emby</button>
        </div>
      </div>
    </section>

    <section class="hyrule-card">
      <h3>3. 自动入库字幕队列（transfer.complete + since_id 补拉）</h3>
      <ul v-if="statusData?.queue?.length" class="hyrule-list">
        <li v-for="item in statusData.queue" :key="item.transfer_id">
          <span>#{{ item.transfer_id }} {{ item.title }}</span>
          <code>{{ item.dest || item.strm_path || item.cloud_path }}</code>
        </li>
      </ul>
      <p v-else class="hyrule-empty">暂无队列记录，可触发一次整理或点击「游标补拉整理历史」。</p>
    </section>

    <!-- 演示 Shadow DOM 规范：弹窗必须 Teleport 到 ctx.portalRoot 避免样式丢失 -->
    <Teleport :to="bridge.portalRoot">
      <div v-if="modalOpen" class="hyrule-modal-mask" @click.self="modalOpen = false">
        <div class="hyrule-modal">
          <div class="hyrule-modal-head">
            <strong>{{ modalTitle }}</strong>
            <button class="hyrule-btn" @click="modalOpen = false">关闭</button>
          </div>
          <pre class="hyrule-pre">{{ modalContent }}</pre>
        </div>
      </div>
    </Teleport>
  </div>
</template>
