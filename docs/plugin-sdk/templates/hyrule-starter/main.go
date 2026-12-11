package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	kvKeyLastTransferID = "last_transfer_id"
	kvKeySubtitleQueue  = "subtitle_queue"
	maxQueueItems       = 50
)

type queueEntry struct {
	TransferID int64  `json:"transfer_id"`
	Title      string `json:"title"`
	Year       string `json:"year,omitempty"`
	TMDBID     int    `json:"tmdb_id,omitempty"`
	Dest       string `json:"dest,omitempty"`
	StrmPath   string `json:"strm_path,omitempty"`
	CloudPath  string `json:"cloud_path,omitempty"`
	Status     string `json:"status"`
	UpdatedAt  string `json:"updated_at"`
}

type uploadRecord struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Target     string `json:"target,omitempty"`
	WrittenTo  string `json:"written_to,omitempty"`
	UploadedAt string `json:"uploaded_at"`
}

// HyruleStarterPlugin 演示 MoviePilot-Neo-Go Plugin API v1 全量能力的海拉鲁风格字幕插件模板。
type HyruleStarterPlugin struct {
	mu             sync.RWMutex
	host           *pluginsdk.HostClient
	dataDir        string
	tempDir        string
	enabled        bool
	autoRefresh    bool
	lastTransferID int64
	queue          []queueEntry
	uploads        []uploadRecord
}

var (
	_ pluginsdk.Plugin              = (*HyruleStarterPlugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*HyruleStarterPlugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*HyruleStarterPlugin)(nil)
	_ pluginsdk.EventPlugin         = (*HyruleStarterPlugin)(nil)
	_ pluginsdk.CronPlugin          = (*HyruleStarterPlugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*HyruleStarterPlugin)(nil)
)

func (p *HyruleStarterPlugin) Manifest() pluginsdk.Manifest {
	// 从同目录 manifest.yaml 加载（测试与运行期单源真值），缺失时回退最小清单
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(exeDir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		ID:               "HyruleStarter",
		Name:             "海拉鲁字幕工坊（参考模板）",
		Version:          "1.0.0",
		Runtime:          pluginsdk.RuntimeBinary,
		Binary:           "./hyrule-starter",
		StorageNamespace: "HyruleStarter",
	}
}

func (p *HyruleStarterPlugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.dataDir = strings.TrimSpace(req.DataDir)
	p.tempDir = strings.TrimSpace(req.TempDir)
	p.enabled = true
	p.autoRefresh = true
	if req.Config != nil {
		if v, ok := req.Config["enabled"].(bool); ok {
			p.enabled = v
		}
		if v, ok := req.Config["auto_refresh"].(bool); ok {
			p.autoRefresh = v
		}
	}
	p.mu.Unlock()

	// 从宿主 KV 恢复游标与队列，避免进程重启丢失上次同步进度
	if host != nil {
		var savedCursor int64
		if found, err := host.KVGet(ctx, kvKeyLastTransferID, &savedCursor); err == nil && found && savedCursor > 0 {
			p.mu.Lock()
			p.lastTransferID = savedCursor
			p.mu.Unlock()
		}
		var savedQueue []queueEntry
		if found, err := host.KVGet(ctx, kvKeySubtitleQueue, &savedQueue); err == nil && found {
			p.mu.Lock()
			p.queue = savedQueue
			p.mu.Unlock()
		}
		// 启动后主动执行一次轻量 since_id 游标补拉（防止停机期间错失 transfer.complete 事件）
		_, _ = p.catchupTransfers(ctx, 20)
	}

	m := p.Manifest()
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    p.isEnabled(),
		SidebarNav: m.SidebarNav,
		CronJobs:   m.CronJobs,
	}, nil
}

func (p *HyruleStarterPlugin) Stop(_ context.Context) error {
	return nil
}

func (p *HyruleStarterPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	m := p.Manifest()
	return p.isEnabled(), m.SidebarNav, m.CronJobs
}

func (p *HyruleStarterPlugin) isEnabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.enabled
}

// UISchema 返回声明式降级配置表单，同时在前端以 hybrid 模式优先加载 Shadow DOM / iframe 界面。
func (p *HyruleStarterPlugin) UISchema(_ context.Context) (*pluginsdk.UISchema, error) {
	p.mu.RLock()
	enabled := p.enabled
	autoRefresh := p.autoRefresh
	cursor := p.lastTransferID
	qLen := len(p.queue)
	p.mu.RUnlock()

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      "HyruleStarter",
		Title:         "海拉鲁字幕工坊（参考模板）",
		Subtitle:      "演示 Multipart 上传、transfer.complete 游标补拉、识别/TMDB、Emby 局部刷新与工作流/MCP 挂点",
		RenderMode:    "hybrid",
		ESMEntry:      "ui/dist/index.mjs",
		KPIs: []pluginsdk.KPICard{
			{ID: "cursor", Label: "整理游标 ID", Value: strconv.FormatInt(cursor, 10), Tone: "info"},
			{ID: "queue", Label: "队列记录数", Value: strconv.Itoa(qLen), Tone: "success"},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "settings",
				Label: "基础配置",
				Sections: []pluginsdk.UISection{
					{
						ID:    "general",
						Title: "插件开关与自动化",
						Kind:  pluginsdk.SectionKindForm,
						Fields: []pluginsdk.UIFormField{
							{Key: "enabled", Label: "启用插件", Type: "boolean", Default: enabled},
							{Key: "auto_refresh", Label: "写回字幕后自动局部刷新 Emby", Type: "boolean", Default: autoRefresh},
						},
					},
				},
			},
		},
	}, nil
}

// ==================== 事件消费与定时游标补拉 ====================

// OnEvent 接收宿主推送的 transfer.complete 实时事件，入队并持久化递增游标。
func (p *HyruleStarterPlugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type != pluginsdk.EventTransferComplete {
		return nil
	}
	transferID := toInt64Any(ev.Payload["transfer_id"])
	if transferID == 0 {
		transferID = toInt64Any(ev.Payload["id"])
	}
	if transferID == 0 && ev.PrimaryKey != "" {
		transferID, _ = strconv.ParseInt(strings.TrimSpace(ev.PrimaryKey), 10, 64)
	}
	title := strings.TrimSpace(fmt.Sprint(ev.Payload["title"]))
	if title == "" || title == "<nil>" {
		title = "未命名入库媒体"
	}
	entry := queueEntry{
		TransferID: transferID,
		Title:      title,
		Year:       stringField(ev.Payload, "year"),
		TMDBID:     int(toInt64Any(ev.Payload["tmdb_id"])),
		Dest:       stringField(ev.Payload, "dest"),
		StrmPath:   stringField(ev.Payload, "strm_path"),
		CloudPath:  stringField(ev.Payload, "cloud_path"),
		Status:     "queued_from_event",
		UpdatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	p.appendQueueAndSave(ctx, []queueEntry{entry}, transferID)
	return nil
}

// OnCron 定时按 since_id 游标补拉整理历史，兜底补偿停机或丢弃事件。
func (p *HyruleStarterPlugin) OnCron(ctx context.Context, jobID string) error {
	if jobID == "catchup_transfers" {
		_, err := p.catchupTransfers(ctx, 50)
		return err
	}
	return nil
}

func (p *HyruleStarterPlugin) catchupTransfers(ctx context.Context, limit int) (int, error) {
	p.mu.RLock()
	host := p.host
	sinceID := p.lastTransferID
	p.mu.RUnlock()
	if host == nil {
		return 0, nil
	}
	page, err := host.ListTransferHistorySince(ctx, sinceID, limit)
	if err != nil {
		return 0, err
	}
	if page == nil || len(page.Items) == 0 {
		return 0, nil
	}
	added := make([]queueEntry, 0, len(page.Items))
	maxID := sinceID
	for _, it := range page.Items {
		if it.ID > maxID {
			maxID = it.ID
		}
		if !it.Status {
			continue
		}
		added = append(added, queueEntry{
			TransferID: it.ID,
			Title:      it.Title,
			Year:       it.Year,
			TMDBID:     it.TMDBID,
			Dest:       it.DestPath,
			StrmPath:   it.StrmPath,
			CloudPath:  it.CloudPath,
			Status:     "queued_from_catchup",
			UpdatedAt:  time.Now().UTC().Format(time.RFC3339),
		})
	}
	if page.LastID > maxID {
		maxID = page.LastID
	}
	p.appendQueueAndSave(ctx, added, maxID)
	return len(added), nil
}

func (p *HyruleStarterPlugin) appendQueueAndSave(ctx context.Context, entries []queueEntry, newCursor int64) {
	p.mu.Lock()
	host := p.host
	if newCursor > p.lastTransferID {
		p.lastTransferID = newCursor
	}
	if len(entries) > 0 {
		seen := make(map[int64]bool, len(p.queue))
		for _, q := range p.queue {
			if q.TransferID > 0 {
				seen[q.TransferID] = true
			}
		}
		for _, e := range entries {
			if e.TransferID > 0 && seen[e.TransferID] {
				continue
			}
			if e.TransferID > 0 {
				seen[e.TransferID] = true
			}
			p.queue = append([]queueEntry{e}, p.queue...)
		}
		if len(p.queue) > maxQueueItems {
			p.queue = p.queue[:maxQueueItems]
		}
	}
	cur := p.lastTransferID
	qCopy := append([]queueEntry(nil), p.queue...)
	p.mu.Unlock()

	if host != nil {
		_ = host.KVSet(ctx, kvKeyLastTransferID, cur)
		_ = host.KVSet(ctx, kvKeySubtitleQueue, qCopy)
	}
}

// ==================== 透明 HTTP 代理（/_proxy/*） ====================

// ServeProxyHTTP 接管宿主 /api/v1/plugin/proxy/HyruleStarter/* 透明代理转发的全部原始 HTTP 请求。
// SDK 已剥离 /_proxy 前缀，宿主已完成鉴权、头清洗与响应安全头加固。
func (p *HyruleStarterPlugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	sub := path.Clean("/" + strings.TrimSpace(r.URL.Path))
	switch {
	case sub == "/ping" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		writeJSON(w, http.StatusOK, pluginsdk.APIResponse{
			Success: true,
			Message: "pong",
			Data: map[string]any{
				"plugin":  "HyruleStarter",
				"version": p.Manifest().Version,
				"actor":   r.Header.Get(pluginsdk.HeaderActor),
				"role":    r.Header.Get(pluginsdk.HeaderRole),
			},
		})
	case sub == "/status" && r.Method == http.MethodGet:
		p.handleProxyStatus(w, r)
	case sub == "/catchup" && r.Method == http.MethodPost:
		p.handleProxyCatchup(w, r)
	case sub == "/upload" && r.Method == http.MethodPost:
		p.handleProxyUpload(w, r)
	case strings.HasPrefix(sub, "/download/") && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		p.handleProxyDownload(w, r, strings.TrimPrefix(sub, "/download/"))
	case sub == "/recognize" && r.Method == http.MethodPost:
		p.handleProxyRecognize(w, r)
	case sub == "/refresh-emby" && r.Method == http.MethodPost:
		p.handleProxyRefreshEmby(w, r)
	default:
		writeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{
			Success: false,
			Message: fmt.Sprintf("未知代理路径: %s %s", r.Method, sub),
		})
	}
}

func (p *HyruleStarterPlugin) handleProxyStatus(w http.ResponseWriter, r *http.Request) {
	p.mu.RLock()
	host := p.host
	cursor := p.lastTransferID
	queue := append([]queueEntry(nil), p.queue...)
	uploads := append([]uploadRecord(nil), p.uploads...)
	enabled := p.enabled
	p.mu.RUnlock()

	var dirs []pluginsdk.DirectoryMapping
	if host != nil {
		if d, err := host.ListDirectories(r.Context()); err == nil {
			dirs = d
		}
	}
	writeJSON(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Data: map[string]any{
			"enabled":          enabled,
			"last_transfer_id": cursor,
			"queue":            queue,
			"uploads":          uploads,
			"directories":      dirs,
			"bin_paths": map[string]string{
				"ffmpeg":  os.Getenv("MP_PLUGIN_BIN_FFMPEG"),
				"ffprobe": os.Getenv("MP_PLUGIN_BIN_FFPROBE"),
			},
		},
	})
}

func (p *HyruleStarterPlugin) handleProxyCatchup(w http.ResponseWriter, r *http.Request) {
	n, err := p.catchupTransfers(r.Context(), 50)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		return
	}
	p.mu.RLock()
	cursor := p.lastTransferID
	p.mu.RUnlock()
	writeJSON(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: fmt.Sprintf("游标补拉完成，新增 %d 条待处理入库记录（当前游标 #%d）", n, cursor),
		Data: map[string]any{
			"added":            n,
			"last_transfer_id": cursor,
		},
	})
}

func (p *HyruleStarterPlugin) handleProxyUpload(w http.ResponseWriter, r *http.Request) {
	// 限制单次 Multipart 表单在 25MB 内（字幕写回上限为 20MB）
	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "解析 Multipart 上传失败: " + err.Error()})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "缺少上传文件字段 file"})
		return
	}
	defer file.Close()

	origName := "subtitle.srt"
	if header != nil && strings.TrimSpace(header.Filename) != "" {
		origName = filepath.Base(header.Filename)
	}
	safeName := sanitizeUploadName(origName)
	data, err := io.ReadAll(io.LimitReader(file, (20<<20)+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		return
	}
	if int64(len(data)) > 20<<20 {
		writeJSON(w, http.StatusRequestEntityTooLarge, pluginsdk.APIResponse{Success: false, Message: "字幕文件超过 20MB 上限"})
		return
	}

	// 1. 先归档一份到插件私有持久化目录（供后续短时签名链接 /download/<name> 预览或下载）
	p.mu.RLock()
	dataDir := p.dataDir
	host := p.host
	autoRefresh := p.autoRefresh
	p.mu.RUnlock()
	if dataDir == "" {
		dataDir = os.TempDir()
	}
	uploadDir := filepath.Join(dataDir, "uploads")
	_ = os.MkdirAll(uploadDir, 0o700)
	_ = os.WriteFile(filepath.Join(uploadDir, safeName), data, 0o600)

	// 2. 若前端指定了目标媒体目录与白名单字幕后缀，通过宿主 /host/v1/storage/write 受控写回媒体库
	target := strings.ToLower(strings.TrimSpace(r.FormValue("target")))
	if target == "" {
		target = pluginsdk.StorageWriteTargetLibraryLocal
	}
	destDir := strings.TrimSpace(r.FormValue("dest_dir"))
	writtenPath := ""
	writeNote := "已保存在插件私有上传目录"
	if host != nil && destDir != "" && isAllowedSubtitleExt(safeName) {
		destPath := path.Join(destDir, safeName)
		storage := ""
		if target == pluginsdk.StorageWriteTargetCloud {
			storage = "u115"
		}
		if wRes, wErr := host.WriteStorageFile(r.Context(), target, storage, destPath, data, true); wErr == nil && wRes != nil {
			writtenPath = wRes.Path
			writeNote = fmt.Sprintf("已通过宿主安全写入媒体库: %s", writtenPath)
			if autoRefresh {
				_, _ = host.RefreshMediaServer(r.Context(), pluginsdk.MediaServerRefreshRequest{
					Mode: pluginsdk.RefreshModeByPath,
					Path: writtenPath,
				})
			}
		} else if wErr != nil {
			writeNote = "已保存在插件私有目录（写回媒体库跳过: " + wErr.Error() + "）"
		}
	}

	rec := uploadRecord{
		Name:       safeName,
		Size:       int64(len(data)),
		Target:     target,
		WrittenTo:  writtenPath,
		UploadedAt: time.Now().UTC().Format(time.RFC3339),
	}
	p.mu.Lock()
	p.uploads = append([]uploadRecord{rec}, p.uploads...)
	if len(p.uploads) > 20 {
		p.uploads = p.uploads[:20]
	}
	p.mu.Unlock()

	writeJSON(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Message: writeNote,
		Data: map[string]any{
			"name":          safeName,
			"size":          len(data),
			"written_to":    writtenPath,
			"download_path": "/download/" + safeName,
		},
	})
}

func (p *HyruleStarterPlugin) handleProxyDownload(w http.ResponseWriter, r *http.Request, name string) {
	safeName := sanitizeUploadName(name)
	p.mu.RLock()
	dataDir := p.dataDir
	p.mu.RUnlock()
	if dataDir == "" {
		dataDir = os.TempDir()
	}
	fullPath := filepath.Join(dataDir, "uploads", safeName)
	f, err := os.Open(fullPath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "文件不存在"})
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		writeJSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "文件不可用"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName))
	http.ServeContent(w, r, safeName, fi.ModTime(), f)
}

func (p *HyruleStarterPlugin) handleProxyRecognize(w http.ResponseWriter, r *http.Request) {
	var req pluginsdk.MediaRecognizeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "无效的识别请求"})
		return
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		writeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "宿主客户端未就绪"})
		return
	}
	rec, err := host.RecognizeMedia(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		return
	}
	var tmdb *pluginsdk.TMDBMetadataResponse
	if rec != nil && rec.TMDBID > 0 {
		mtype := "movie"
		if strings.Contains(strings.ToLower(rec.Type), "tv") || strings.Contains(rec.Type, "剧") {
			mtype = "tv"
		}
		if detail, tErr := host.GetTMDBMetadata(r.Context(), mtype, rec.TMDBID, "zh-CN"); tErr == nil {
			tmdb = detail
		}
	}
	writeJSON(w, http.StatusOK, pluginsdk.APIResponse{
		Success: true,
		Data: map[string]any{
			"recognized": rec,
			"tmdb":       tmdb,
		},
	})
}

func (p *HyruleStarterPlugin) handleProxyRefreshEmby(w http.ResponseWriter, r *http.Request) {
	var req pluginsdk.MediaServerRefreshRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, pluginsdk.APIResponse{Success: false, Message: "无效的刷新参数"})
		return
	}
	if req.Mode == "" {
		req.Mode = pluginsdk.RefreshModeByPath
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		writeJSON(w, http.StatusServiceUnavailable, pluginsdk.APIResponse{Success: false, Message: "宿主客户端未就绪"})
		return
	}
	res, err := host.RefreshMediaServer(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, pluginsdk.APIResponse{
		Success: res.Success,
		Message: res.Message,
		Data:    res,
	})
}

// ==================== 工作流节点 / MCP 工具 / 跨插件 RPC 导出 ====================

func (p *HyruleStarterPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/workflow/scan_subtitles", "/scan_subtitles":
		return p.handleWorkflowScanSubtitles(ctx, req)
	case "/mcp/lookup_subtitles", "/lookup_subtitles":
		return p.handleMCPLookupSubtitles(ctx, req)
	default:
		return pluginsdk.JSON(http.StatusNotFound, pluginsdk.APIResponse{
			Success: false,
			Message: "未知插件动作: " + req.Action,
		})
	}
}

func (p *HyruleStarterPlugin) handleWorkflowScanSubtitles(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var payload struct {
		Params struct {
			Path        string `json:"path"`
			RefreshEmby bool   `json:"refresh_emby"`
		} `json:"params"`
		Path        string `json:"path"`
		RefreshEmby bool   `json:"refresh_emby"`
	}
	_ = req.DecodeJSON(&payload)
	targetPath := strings.TrimSpace(payload.Params.Path)
	if targetPath == "" {
		targetPath = strings.TrimSpace(payload.Path)
	}
	refresh := payload.Params.RefreshEmby || payload.RefreshEmby

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()

	if targetPath == "" {
		added, err := p.catchupTransfers(ctx, 20)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{
			"mode":          "catchup",
			"queued_added":  added,
			"caller_plugin": req.CallerPlugin,
		}, fmt.Sprintf("游标补拉完成，新增 %d 条记录", added))
	}

	var recognized *pluginsdk.MediaRecognizeResponse
	if host != nil {
		recognized, _ = host.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{Path: targetPath, IsFile: true})
		if refresh {
			_, _ = host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
				Mode: pluginsdk.RefreshModeByPath,
				Path: targetPath,
			})
		}
	}
	return pluginsdk.OK(map[string]any{
		"mode":         "path_scan",
		"path":         targetPath,
		"recognized":   recognized,
		"refreshed":    refresh,
		"caller_actor": req.Actor,
	}, "海拉鲁字幕扫描完成")
}

func (p *HyruleStarterPlugin) handleMCPLookupSubtitles(_ context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	_ = req.DecodeJSON(&args)
	if args.Limit <= 0 || args.Limit > 50 {
		args.Limit = 20
	}
	qLower := strings.ToLower(strings.TrimSpace(args.Query))

	p.mu.RLock()
	cursor := p.lastTransferID
	matched := make([]queueEntry, 0, len(p.queue))
	for _, it := range p.queue {
		if qLower != "" && !strings.Contains(strings.ToLower(it.Title+" "+it.Dest), qLower) {
			continue
		}
		matched = append(matched, it)
		if len(matched) >= args.Limit {
			break
		}
	}
	p.mu.RUnlock()

	return pluginsdk.OK(map[string]any{
		"last_transfer_id": cursor,
		"count":            len(matched),
		"items":            matched,
	})
}

// ==================== 工具辅助函数 ====================

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func sanitizeUploadName(raw string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "._")
	if s == "" {
		return "subtitle.srt"
	}
	return s
}

func isAllowedSubtitleExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".srt", ".ass", ".ssa", ".vtt", ".sup", ".sub", ".idx":
		return true
	default:
		return false
	}
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func toInt64Any(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return i
	default:
		return 0
	}
}

func main() {
	pluginsdk.Serve(&HyruleStarterPlugin{})
}
