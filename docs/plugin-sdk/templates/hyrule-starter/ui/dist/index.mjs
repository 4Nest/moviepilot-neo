// 开箱即用的 Shadow DOM ESM 入口（完整 Vue 3 SFC 源码位于 ../src/App.vue）
// official / verified 信任等级下由主站加载并注入 ShadowRoot、portalRoot 与受限 ctx。
export function mount(container, ctx) {
  let theme = ctx?.theme === 'light' ? 'light' : 'dark'
  const cleanSub = p => (p.startsWith('/') ? p : `/${p}`)

  const fetchJSON = async (subPath, opts = {}) => {
    const headers = {}
    let body
    if (opts.body !== undefined) {
      headers['Content-Type'] = 'application/json'
      body = JSON.stringify(opts.body)
    }
    const res = await ctx.fetch(cleanSub(subPath), {
      method: opts.method || 'GET',
      headers,
      body,
    })
    const payload = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(payload?.message || payload?.detail || `HTTP ${res.status}`)
    return payload
  }

  const root = document.createElement('div')
  root.className = 'hyrule-root'
  root.setAttribute('data-theme', theme)
  root.innerHTML = `
    <header class="hyrule-header">
      <div>
        <h2>海拉鲁字幕工坊（Shadow DOM 模式）</h2>
        <p class="hyrule-sub">挂载协议：<strong>shadow_v1</strong> · 游标 ID：<code data-role="cursor">0</code></p>
      </div>
      <div class="hyrule-actions">
        <button type="button" class="hyrule-btn" data-act="refresh">刷新状态</button>
        <button type="button" class="hyrule-btn hyrule-btn-primary" data-act="catchup">游标补拉整理历史</button>
      </div>
    </header>
    <section class="hyrule-grid">
      <div class="hyrule-card">
        <h3>1. Multipart 字幕上传与写回</h3>
        <input type="file" data-role="file" accept=".srt,.ass,.ssa,.vtt,.sup,.zip" />
        <div class="hyrule-row">
          <select class="hyrule-input" data-role="target">
            <option value="library_local">本地媒体库 (library_local)</option>
            <option value="strm_dir">STRM 目录 (strm_dir)</option>
            <option value="cloud">115 云盘限速队列 (cloud)</option>
          </select>
          <input class="hyrule-input" data-role="dest" value="/media" placeholder="目标目录" />
        </div>
        <button type="button" class="hyrule-btn hyrule-btn-primary" data-act="upload">上传并落地字幕</button>
        <a class="hyrule-link" data-role="signed-link" style="display:none" target="_blank" rel="noreferrer">下载已上传文件（60s 短时签名链接）</a>
      </div>
      <div class="hyrule-card">
        <h3>2. NeoLex 识别 / TMDB 查询 & Emby 局部刷新</h3>
        <div class="hyrule-row">
          <input class="hyrule-input" data-role="rec-title" value="Interstellar.2014.1080p.BluRay.H264-Test.mkv" />
          <button type="button" class="hyrule-btn" data-act="recognize">识别</button>
        </div>
        <div class="hyrule-row">
          <input class="hyrule-input" data-role="emby-path" value="/media/外语电影/星际穿越 (2014)" />
          <button type="button" class="hyrule-btn" data-act="emby">按路径刷新 Emby</button>
        </div>
      </div>
    </section>
    <section class="hyrule-card">
      <h3>3. 自动入库字幕队列</h3>
      <ul class="hyrule-list" data-role="queue"></ul>
      <p class="hyrule-empty" data-role="empty">暂无队列记录</p>
    </section>
  `
  container.appendChild(root)

  const q = sel => root.querySelector(sel)
  const portalHost = ctx?.portalRoot || root

  const showModal = (title, content) => {
    const mask = document.createElement('div')
    mask.className = 'hyrule-modal-mask'
    mask.innerHTML = `
      <div class="hyrule-modal">
        <div class="hyrule-modal-head">
          <strong></strong>
          <button type="button" class="hyrule-btn">关闭</button>
        </div>
        <pre class="hyrule-pre"></pre>
      </div>
    `
    mask.querySelector('strong').textContent = title
    mask.querySelector('pre').textContent = content
    mask.querySelector('button').onclick = () => mask.remove()
    mask.onclick = ev => {
      if (ev.target === mask) mask.remove()
    }
    portalHost.appendChild(mask)
  }

  const refresh = async () => {
    try {
      const res = await fetchJSON('/status')
      const data = res.data || res
      q('[data-role="cursor"]').textContent = String(data.last_transfer_id ?? 0)
      const list = Array.isArray(data.queue) ? data.queue : []
      const ul = q('[data-role="queue"]')
      ul.innerHTML = ''
      q('[data-role="empty"]').style.display = list.length ? 'none' : 'block'
      for (const item of list) {
        const li = document.createElement('li')
        const left = document.createElement('span')
        left.textContent = `#${item.transfer_id} ${item.title || ''}`
        const right = document.createElement('code')
        right.textContent = item.dest || item.strm_path || item.cloud_path || ''
        li.append(left, right)
        ul.appendChild(li)
      }
    } catch (err) {
      ctx?.toast?.error?.(err?.message || '获取状态失败')
    }
  }

  q('[data-act="refresh"]').onclick = () => void refresh()
  q('[data-act="catchup"]').onclick = async () => {
    try {
      const res = await fetchJSON('/catchup', { method: 'POST', body: {} })
      ctx?.toast?.success?.(res.message || '游标补拉完成')
      await refresh()
    } catch (err) {
      ctx?.toast?.error?.(err?.message || '游标补拉失败')
    }
  }
  q('[data-act="upload"]').onclick = async () => {
    const file = q('[data-role="file"]').files?.[0]
    if (!file) {
      ctx?.toast?.info?.('请先选择字幕或 zip 文件')
      return
    }
    try {
      const fd = new FormData()
      fd.append('file', file, file.name)
      fd.append('target', q('[data-role="target"]').value)
      fd.append('dest_dir', q('[data-role="dest"]').value)
      const resp = await ctx.fetch('/upload', { method: 'POST', body: fd })
      const payload = await resp.json().catch(() => ({}))
      if (!resp.ok) throw new Error(payload?.message || payload?.detail || `HTTP ${resp.status}`)
      ctx?.toast?.success?.(payload.message || '上传成功')
      if (payload?.data?.download_path && ctx?.signUrl) {
        const signed = await ctx.signUrl(payload.data.download_path)
        const a = q('[data-role="signed-link"]')
        a.href = signed
        a.style.display = 'inline'
      }
      await refresh()
    } catch (err) {
      ctx?.toast?.error?.(err?.message || '上传失败')
    }
  }
  q('[data-act="recognize"]').onclick = async () => {
    try {
      const res = await fetchJSON('/recognize', {
        method: 'POST',
        body: { title: q('[data-role="rec-title"]').value },
      })
      showModal('识别与 TMDB 详情', JSON.stringify(res.data || res, null, 2))
    } catch (err) {
      ctx?.toast?.error?.(err?.message || '识别失败')
    }
  }
  q('[data-act="emby"]').onclick = async () => {
    try {
      const res = await fetchJSON('/refresh-emby', {
        method: 'POST',
        body: { path: q('[data-role="emby-path"]').value, mode: 'by_path' },
      })
      ctx?.toast?.success?.(res.message || '已触发 Emby 刷新')
    } catch (err) {
      ctx?.toast?.error?.(err?.message || '触发刷新失败')
    }
  }

  const unsubTheme = ctx?.onThemeChange?.(next => {
    theme = next === 'light' ? 'light' : 'dark'
    root.setAttribute('data-theme', theme)
  })
  void refresh()

  return () => {
    if (typeof unsubTheme === 'function') unsubTheme()
    root.remove()
  }
}
