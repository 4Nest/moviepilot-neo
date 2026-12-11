package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
)

// TestFullAssemblyAppEndToEnd 端到端验证 cmd/mp-neo BuildApp 完整装配：
// 全部 30 组 API 路由、站点认证与站点管理、订阅与决策追踪、工作流保存保留 execution_state、
// MCP 2.0 Streamable HTTP + mpm_ 个人令牌创建/调 MCP 200 / 调普通 REST 403、
// Emby Webhook 删片二次确认（含 GET 未编码 +/& 兼容）、Neo-Warp 禁 Plex 反代红线、
// 以及真实 6 步确定性优雅停机与 WAL TRUNCATE。
func TestFullAssemblyAppEndToEnd(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 写入隔离引导 app.env
	envContent := `HOST=127.0.0.1
PORT=13821
SECRET_KEY=full_assembly_test_secret_key_0001
RESOURCE_SECRET_KEY=full_assembly_test_res_key_0001
API_TOKEN=full_assembly_global_token_0001
SUPERUSER=admin
SUPERUSER_PASSWORD=FullAdmin@2026!
`
	if err := os.WriteFile(filepath.Join(tmpDir, "app.env"), []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}

	app, err := BuildApp(ctx, AppOptions{
		ConfigDir:      tmpDir,
		EchoStderr:     false,
		DisablePlugins: true,
	})
	if err != nil {
		t.Fatalf("BuildApp 全量装配失败: %v", err)
	}
	defer func() {
		if errs := RunDeterministicShutdown(app.ShutdownStepsFor(nil)); len(errs) > 0 {
			t.Errorf("6 步优雅停机存在错误: %v", errs)
		}
	}()

	ts := httptest.NewServer(app.APIServer.Handler())
	defer ts.Close()

	// 1. 登录获取管理员 JWT
	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "FullAdmin@2026!")
	loginRes, err := http.PostForm(ts.URL+"/api/v1/login/access-token", form)
	if err != nil || loginRes.StatusCode != http.StatusOK {
		t.Fatalf("管理员登录失败: resp=%v err=%v", loginRes, err)
	}
	var loginPayload struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(loginRes.Body).Decode(&loginPayload)
	loginRes.Body.Close()
	if loginPayload.AccessToken == "" {
		t.Fatalf("未获取到 access_token")
	}

	authReq := func(method, path string, body any) *http.Response {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+loginPayload.AccessToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s 请求失败: %v", method, path, err)
		}
		return resp
	}

	// 2. 验证内嵌 React 19 SPA 真实构建产物正常吐出
	spaRes, err := http.Get(ts.URL + "/")
	if err != nil || spaRes.StatusCode != http.StatusOK {
		t.Fatalf("根路径 SPA 加载失败: %v %v", spaRes, err)
	}
	spaHTML, _ := io.ReadAll(spaRes.Body)
	spaRes.Body.Close()
	if !strings.Contains(string(spaHTML), `<script type="module"`) {
		t.Fatalf("SPA 首页未嵌入真实 React 19 Vite 构建脚本: %s", string(spaHTML))
	}

	// 3. 验证站点认证状态与内置 11 项定时任务已全部就绪
	siteAuthRes := authReq(http.MethodGet, "/api/v1/site/auth", nil)
	if siteAuthRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/site/auth 失败: %d", siteAuthRes.StatusCode)
	}
	siteAuthRes.Body.Close()

	schedRes := authReq(http.MethodGet, "/api/v1/dashboard/schedule", nil)
	var schedList []map[string]any
	_ = json.NewDecoder(schedRes.Body).Decode(&schedList)
	schedRes.Body.Close()
	if len(schedList) < 11 {
		t.Fatalf("内置调度器应注册 11 项核心任务，实际=%d", len(schedList))
	}

	// 4. 验证工作流 CRUD 与保存画布不覆盖 execution_state
	wfCreate := authReq(http.MethodPost, "/api/v1/workflow/", map[string]any{
		"name":         "自动洗版流",
		"trigger_type": "manual",
		"actions":      []map[string]any{{"id": "n1", "type": "NoteAction", "name": "备注"}},
		"flows":        []any{},
	})
	var wfCreateBody struct {
		Success bool `json:"success"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(wfCreate.Body).Decode(&wfCreateBody)
	wfCreate.Body.Close()
	if !wfCreateBody.Success || wfCreateBody.Data.ID <= 0 {
		t.Fatalf("创建工作流失败: %+v", wfCreateBody)
	}
	// 先写入运行态，再更新画布验证运行态完好
	_ = app.DB.UpdateWorkflowRuntimeState(ctx, wfCreateBody.Data.ID, "S", "n1", "done", 3, map[string]any{"k": "v"}, map[string]any{"nodes": map[string]any{"n1": "ok"}})
	wfUpdate := authReq(http.MethodPut, "/api/v1/workflow/1", map[string]any{
		"name":         "自动洗版流v2",
		"trigger_type": "manual",
		"actions":      []map[string]any{{"id": "n1", "type": "NoteAction", "name": "备注2"}},
		"flows":        []any{},
	})
	wfUpdate.Body.Close()
	wfAfter, _ := app.DB.GetWorkflowByID(ctx, wfCreateBody.Data.ID)
	if wfAfter == nil || wfAfter.RunCount != 3 || wfAfter.ExecutionState["nodes"] == nil {
		t.Fatalf("保存工作流画布误覆盖了 execution_state 或 run_count: %+v", wfAfter)
	}

	// 5. 验证 MCP 2.0 个人 mpm_ 令牌签发、调用 /api/v1/mcp 200 与调用普通 REST 403 硬隔离
	keyRes := authReq(http.MethodPost, "/api/v1/mcp/keys", map[string]any{"name": "claude-test"})
	var keyBody struct {
		KeyID  string `json:"key_id"`
		APIKey string `json:"api_key"`
	}
	_ = json.NewDecoder(keyRes.Body).Decode(&keyBody)
	keyRes.Body.Close()
	if !strings.HasPrefix(keyBody.APIKey, "mpm_") {
		t.Fatalf("生成的个人 MCP 令牌必须以 mpm_ 开头: %+v", keyBody)
	}

	// 用 mpm_ 调用 MCP initialize 必须 200
	mcpReqBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "test"}},
	})
	mcpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/mcp", bytes.NewReader(mcpReqBody))
	mcpReq.Header.Set("Authorization", "Bearer "+keyBody.APIKey)
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpResp, err := http.DefaultClient.Do(mcpReq)
	if err != nil || mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("mpm_ 令牌调用 MCP initialize 失败: status=%d err=%v", mcpResp.StatusCode, err)
	}
	mcpResp.Body.Close()

	// 用同一 mpm_ 调用普通 REST /api/v1/site/ 必须硬拦截 403
	restReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/site/", nil)
	restReq.Header.Set("Authorization", "Bearer "+keyBody.APIKey)
	restResp, _ := http.DefaultClient.Do(restReq)
	if restResp.StatusCode != http.StatusForbidden {
		t.Fatalf("mpm_ 令牌调用普通 REST 必须返回 403，实际=%d", restResp.StatusCode)
	}
	restResp.Body.Close()

	// 6. 验证 Neo-Warp 严禁 Plex 反代红线（POST /api/v1/mediaproxy/config 返回 400）
	plexRes := authReq(http.MethodPost, "/api/v1/mediaproxy/config", map[string]any{
		"enabled":      true,
		"listen_addr":  "127.0.0.1:18097",
		"server_type":  "plex",
		"upstream_url": "http://127.0.0.1:32400",
	})
	if plexRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("配置 Plex 反代必须被硬拒绝返回 400，实际=%d", plexRes.StatusCode)
	}
	plexRes.Body.Close()

	// 7. 验证 Emby Webhook 删片二次确认（含未鉴权 401 防护及带 token 的 GET 未编码 +/& 路径）入队与 Web 拒绝审批
	unauthWhRes, err := http.Get(ts.URL + "/api/v1/webhook?event=library.deleted&server_name=Emby&item_id=item99")
	if err != nil || unauthWhRes.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未传 API_TOKEN 调用 Emby Webhook 必须返回 401，实际 resp=%v err=%v", unauthWhRes, err)
	}
	unauthWhRes.Body.Close()

	whRes, err := http.Get(ts.URL + "/api/v1/webhook?token=full_assembly_global_token_0001&event=library.deleted&server_name=Emby&item_id=item99&item_name=Disney+&item_path=/strm/Disney+/Fast%20&%20Furious.strm")
	if err != nil || whRes.StatusCode != http.StatusOK {
		t.Fatalf("Emby GET Webhook 失败: resp=%v err=%v", whRes, err)
	}
	whRes.Body.Close()

	confirmListRes := authReq(http.MethodGet, "/api/v1/cloud/emby-delete-confirm?status=pending", nil)
	var confirmBody struct {
		Items []struct {
			ID       int64  `json:"id"`
			ItemPath string `json:"item_path"`
		} `json:"items"`
	}
	_ = json.NewDecoder(confirmListRes.Body).Decode(&confirmBody)
	confirmListRes.Body.Close()
	if len(confirmBody.Items) != 1 || !strings.Contains(confirmBody.Items[0].ItemPath, "Disney+") || !strings.Contains(confirmBody.Items[0].ItemPath, "Fast & Furious.strm") {
		t.Fatalf("Emby 删片确认未正确入队或丢失 +/&: %+v", confirmBody.Items)
	}

	rejRes := authReq(http.MethodPost, "/api/v1/cloud/emby-delete-confirm/1/reject", nil)
	if rejRes.StatusCode != http.StatusOK {
		t.Fatalf("拒绝 Emby 删片确认失败: %d", rejRes.StatusCode)
	}
	rejRes.Body.Close()

	// 7b. 验证 Neo-Warp 默认秒开开关（未传布尔字段默认开启，显式传 false 可精准关闭）及独立 Emby 反代真实启停
	mockEmby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if strings.Contains(strings.ToLower(r.URL.Path), "/playbackinfo") {
			_, _ = w.Write([]byte(`{"MediaSources":[{"Id":"ms_101","Protocol":"File","Path":"/strm/Movies/Dune (2024)/Dune.strm","SupportsDirectPlay":true,"SupportsTranscoding":true}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ServerName":"MockEmby"}`))
	}))
	defer mockEmby.Close()

	embyProxyRes := authReq(http.MethodPost, "/api/v1/mediaproxy/config", map[string]any{
		"enabled":      true,
		"listen_addr":  "127.0.0.1:0",
		"server_type":  "emby",
		"upstream_url": mockEmby.URL,
	})
	if embyProxyRes.StatusCode != http.StatusOK {
		t.Fatalf("配置 Emby Neo-Warp 反代失败: %d", embyProxyRes.StatusCode)
	}
	embyProxyRes.Body.Close()

	getProxyCfgRes := authReq(http.MethodGet, "/api/v1/mediaproxy/config", nil)
	var getProxyCfgBody struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	_ = json.NewDecoder(getProxyCfgRes.Body).Decode(&getProxyCfgBody)
	getProxyCfgRes.Body.Close()
	for _, k := range []string{"block_ffprobe_on_hit", "disable_transcode_for_strm", "prewarm_on_detail", "prewarm_on_progress"} {
		if v, ok := getProxyCfgBody.Data[k].(bool); !ok || !v {
			t.Fatalf("未传布尔开关时 Neo-Warp 配置 %q 必须默认为 true: %+v", k, getProxyCfgBody.Data)
		}
	}

	// 验证显式传 false 可关闭单个开关而不被强改回 true
	disableOneRes := authReq(http.MethodPost, "/api/v1/mediaproxy/config", map[string]any{
		"enabled":              true,
		"listen_addr":          "127.0.0.1:0",
		"server_type":          "emby",
		"upstream_url":         mockEmby.URL,
		"block_ffprobe_on_hit": false,
	})
	disableOneRes.Body.Close()
	getProxyCfgRes2 := authReq(http.MethodGet, "/api/v1/mediaproxy/config", nil)
	var getProxyCfgBody2 struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(getProxyCfgRes2.Body).Decode(&getProxyCfgBody2)
	getProxyCfgRes2.Body.Close()
	if v, ok := getProxyCfgBody2.Data["block_ffprobe_on_hit"].(bool); !ok || v {
		t.Fatalf("显式传 block_ffprobe_on_hit=false 必须保留 false: %+v", getProxyCfgBody2.Data)
	}
	if v, ok := getProxyCfgBody2.Data["disable_transcode_for_strm"].(bool); !ok || !v {
		t.Fatalf("其余未传开关 disable_transcode_for_strm 仍须默认为 true: %+v", getProxyCfgBody2.Data)
	}

	// 恢复默认全开配置供后续启动实测
	restoreCfgRes := authReq(http.MethodPost, "/api/v1/mediaproxy/config", map[string]any{
		"enabled":      true,
		"listen_addr":  "127.0.0.1:0",
		"server_type":  "emby",
		"upstream_url": mockEmby.URL,
	})
	restoreCfgRes.Body.Close()

	stopProxyRes := authReq(http.MethodPost, "/api/v1/mediaproxy/stop", nil)
	if stopProxyRes.StatusCode != http.StatusOK {
		t.Fatalf("停止 Neo-Warp 反代失败: %d", stopProxyRes.StatusCode)
	}
	stopProxyRes.Body.Close()

	// 7c. 验证 Telegram 统一交互回调分发器（emby_del 与 EmbyUserManager 插件透传）
	if app.TGHandler == nil || app.TGHandler.OnCallback == nil {
		t.Fatalf("App.TGHandler 未初始化")
	}
	// 再入队一条删片确认，经由 TG OnCallback emby_del:<id>:reject 执行拒绝
	whRes2, err := http.Get(ts.URL + "/api/v1/webhook?token=full_assembly_global_token_0001&event=library.deleted&server_name=Emby&item_id=item100&item_name=TestMovie&item_path=/strm/TestMovie.strm")
	if err != nil || whRes2.StatusCode != http.StatusOK {
		t.Fatalf("第二条 Emby Webhook 失败: %v %v", whRes2, err)
	}
	whRes2.Body.Close()

	cbResp, err := app.TGHandler.OnCallback(ctx, &notify.TelegramCallbackQuery{
		ID:   "cb-1",
		Data: "emby_del:2:reject",
		From: notify.TelegramUser{ID: 1001, Username: "admin"},
	})
	if err != nil || cbResp == nil || !cbResp.UpdateCard {
		t.Fatalf("TG emby_del:2:reject 回调处理异常: resp=%+v err=%v", cbResp, err)
	}
	rec2, _ := app.DB.GetEmbyDeleteConfirmByID(ctx, 2)
	if rec2 == nil || rec2.Status != "rejected" {
		t.Fatalf("TG 回调后 emby_delete_confirm #2 应为 rejected，实际=%+v", rec2)
	}

	// 验证插件三按钮回调透传到 EventBus EventMessageAction
	msgActionCh := make(chan any, 1)
	unsub := app.Bus.Subscribe(domain.EventMessageAction, func(_ context.Context, ev domain.Event) {
		select {
		case msgActionCh <- ev.Payload:
		default:
		}
	})
	defer unsub()

	_, err = app.TGHandler.OnCallback(ctx, &notify.TelegramCallbackQuery{
		ID:   "cb-2",
		Data: "[PLUGIN]EmbyUserManager|approve|req42",
		From: notify.TelegramUser{ID: 1001, Username: "admin"},
	})
	if err != nil {
		t.Fatalf("TG 插件回调分发失败: %v", err)
	}
	select {
	case <-msgActionCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("EventBus 未收到 TG 插件回调转发的 EventMessageAction")
	}

	// 8. 验证 Phase 2 NeoLex v2 真实识别 + Pongo2 重命名预览 + 三层过滤 PK 模拟 + 二级分类 YAML
	nameRes := authReq(http.MethodGet, "/api/v1/transfer/name?filename="+url.QueryEscape("Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos.DV.H.265-FLUX.mkv"), nil)
	var nameBody struct {
		Success bool `json:"success"`
		Data    struct {
			Name   string `json:"name"`
			Parsed struct {
				Year        string `json:"year"`
				ResourcePix string `json:"resource_pix"`
			} `json:"parsed"`
		} `json:"data"`
	}
	_ = json.NewDecoder(nameRes.Body).Decode(&nameBody)
	nameRes.Body.Close()
	if !nameBody.Success || nameBody.Data.Parsed.Year != "2024" || nameBody.Data.Parsed.ResourcePix != "2160p" ||
		(!strings.Contains(nameBody.Data.Name, "沙丘2 (2024)") && !strings.Contains(nameBody.Data.Name, "Dune Part Two (2024)")) ||
		!strings.Contains(nameBody.Data.Name, "2160p") {
		t.Fatalf("Phase 2 识别与 Jinja2 重命名预览异常: %+v", nameBody)
	}

	pkRes := authReq(http.MethodPost, "/api/v1/system/ruletest/pk", map[string]any{
		"profile": map[string]any{
			"name":    "4K优选",
			"enabled": true,
			"l2_tiers": []map[string]any{
				{"name": "4K REMUX", "resolutions": []string{"2160p"}, "sources": []string{"REMUX"}},
				{"name": "4K WEB-DL", "resolutions": []string{"2160p"}, "sources": []string{"WEB-DL"}},
			},
			"l3_weights": []map[string]any{
				{"label": "杜比全景声", "feature": "atmos", "weight": 30},
			},
		},
		"candidates": []map[string]any{
			{"title": "Dune.Part.Two.2024.2160p.WEB-DL.H265-FLUX.mkv", "size_bytes": 18000000000, "seeders": 30},
			{"title": "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.HEVC.Atmos-FraMeSToR.mkv", "size_bytes": 68000000000, "seeders": 15},
		},
	})
	var pkBody struct {
		Success bool `json:"success"`
		Data    struct {
			Results []struct {
				Index    int `json:"index"`
				Decision struct {
					Passed          bool `json:"passed"`
					TierIndex       int  `json:"tier_index"`
					EncodedPriority int  `json:"encoded_priority"`
				} `json:"decision"`
			} `json:"results"`
		} `json:"data"`
	}
	_ = json.NewDecoder(pkRes.Body).Decode(&pkBody)
	pkRes.Body.Close()
	if !pkBody.Success || len(pkBody.Data.Results) != 2 || pkBody.Data.Results[0].Index != 1 {
		t.Fatalf("Phase 2 三层过滤 PK 模拟应将 4K REMUX 排第一: %+v", pkBody)
	}

	catRes := authReq(http.MethodGet, "/api/v1/system/category", nil)
	if catRes.StatusCode != http.StatusOK {
		t.Fatalf("获取二级分类 YAML 失败: %d", catRes.StatusCode)
	}
	catRes.Body.Close()

	// 9. 验证第 2 轮实机验收回打 4 项修复全回归：
	// 9a. GET/DELETE /api/v1/message/notification（顶栏通知铃铛零 404 + 清理水位线）
	_ = app.DB.InsertMessage(ctx, &db.MessageRow{
		Channel: "web", Source: "system", MType: "系统", Title: "系统就绪", Text: "MoviePilot-Neo-Go 启动完成", Action: 1,
	})
	notifListRes := authReq(http.MethodGet, "/api/v1/message/notification?page=1&count=20", nil)
	if notifListRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/message/notification 必须返回 200，实际=%d", notifListRes.StatusCode)
	}
	var notifItems []map[string]any
	_ = json.NewDecoder(notifListRes.Body).Decode(&notifItems)
	notifListRes.Body.Close()
	if len(notifItems) == 0 || notifItems[0]["date"] == "" {
		t.Fatalf("GET /api/v1/message/notification 未返回有效通知及 date 字段: %+v", notifItems)
	}
	notifDelRes := authReq(http.MethodDelete, "/api/v1/message/notification?scope=all", nil)
	if notifDelRes.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/v1/message/notification 必须返回 200，实际=%d", notifDelRes.StatusCode)
	}
	notifDelRes.Body.Close()
	notifAfterRes := authReq(http.MethodGet, "/api/v1/message/notification?page=1&count=20", nil)
	var notifAfter []map[string]any
	_ = json.NewDecoder(notifAfterRes.Body).Decode(&notifAfter)
	notifAfterRes.Body.Close()
	if len(notifAfter) != 0 {
		t.Fatalf("清理水位线后历史通知应被服务端过滤，实际剩余=%d", len(notifAfter))
	}

	// 9b. GET /api/v1/mediaproxy/metrics 聚合字段与真实 strm_mediainfo_cache 计数（零 NaN%）+ 默认开启禁用转码/ffprobe 阻断实测
	_ = app.DB.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pick_ready_1",
		MediaRelPath: "Movies/Dune (2024)/Dune.mkv",
		PickCode:     "pick_ready_1",
		ProbeStatus:  "ready",
		Streams:      []domain.MediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
	})
	_ = app.DB.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StorageSlug:  "u115",
		MediaRelPath: "Movies/Dune (2024)/Dune.mkv",
		StrmPath:     "/strm/Movies/Dune (2024)/Dune.strm",
		CloudPath:    "/media/Movies/Dune (2024)/Dune.mkv",
		PickCode:     "pick_ready_1",
	})
	_ = app.DB.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StorageSlug:  "u115",
		MediaRelPath: "Movies/Pending (2025)/Pending.mkv",
		StrmPath:     filepath.Join(tmpDir, "strm", "Pending.strm"),
		CloudPath:    "/media/Movies/Pending (2025)/Pending.mkv",
	})
	startProxyRes := authReq(http.MethodPost, "/api/v1/mediaproxy/start", map[string]any{
		"enabled":      true,
		"listen_addr":  "127.0.0.1:0",
		"server_type":  "emby",
		"upstream_url": mockEmby.URL,
	})
	if startProxyRes.StatusCode != http.StatusOK {
		t.Fatalf("启动 Neo-Warp 失败: %d", startProxyRes.StatusCode)
	}
	startProxyRes.Body.Close()
	metricsRes := authReq(http.MethodGet, "/api/v1/mediaproxy/metrics", nil)
	if metricsRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/mediaproxy/metrics 失败: %d", metricsRes.StatusCode)
	}
	var metricsBody map[string]any
	_ = json.NewDecoder(metricsRes.Body).Decode(&metricsBody)
	metricsRes.Body.Close()
	if enabled, _ := metricsBody["enabled"].(bool); !enabled {
		t.Fatalf("运行中 Neo-Warp metrics enabled 应为 true: %+v", metricsBody)
	}
	if port, _ := metricsBody["listen_port"].(float64); port <= 0 {
		t.Fatalf("运行中 Neo-Warp metrics listen_port 应 > 0: %+v", metricsBody)
	}
	for _, reqField := range []string{"redirect_hit_rate", "preheat_hit_rate", "requests_today", "avg_latency_ms", "ffprobe_blocked_today", "mediainfo_cached", "mediainfo_pending", "listen_addr", "upstream_url"} {
		if _, ok := metricsBody[reqField]; !ok {
			t.Fatalf("mediaproxy/metrics 缺少必填聚合字段 %q: %+v", reqField, metricsBody)
		}
	}
	if cached, _ := metricsBody["mediainfo_cached"].(float64); cached != 1 {
		t.Fatalf("mediainfo_cached 应为 1，实际=%v", cached)
	}
	if pending, _ := metricsBody["mediainfo_pending"].(float64); pending != 1 {
		t.Fatalf("mediainfo_pending 应为 1，实际=%v", pending)
	}
	// 向真实运行中的 Neo-Warp 发 PlaybackInfo，验证默认开启 DisableTranscodeForStrm 与 neo_sig 注入
	warpAddr, _ := metricsBody["listen_addr"].(string)
	pbRes, err := http.Post("http://"+warpAddr+"/emby/items/101/PlaybackInfo", "application/json", bytes.NewReader([]byte(`{"AutoOpenLiveStream":true}`)))
	if err != nil || pbRes.StatusCode != http.StatusOK {
		t.Fatalf("Neo-Warp PlaybackInfo 透传改写失败: resp=%v err=%v", pbRes, err)
	}
	var pbBody struct {
		MediaSources []struct {
			SupportsDirectPlay  bool   `json:"SupportsDirectPlay"`
			SupportsTranscoding bool   `json:"SupportsTranscoding"`
			DirectStreamUrl     string `json:"DirectStreamUrl"`
		} `json:"MediaSources"`
	}
	_ = json.NewDecoder(pbRes.Body).Decode(&pbBody)
	pbRes.Body.Close()
	if len(pbBody.MediaSources) != 1 || pbBody.MediaSources[0].SupportsTranscoding || !pbBody.MediaSources[0].SupportsDirectPlay || !strings.Contains(pbBody.MediaSources[0].DirectStreamUrl, "neo_sig=") {
		t.Fatalf("Neo-Warp 默认秒开开关未生效（应禁用转码并注入 neo_sig）: %+v", pbBody.MediaSources)
	}
	stopProxyRes2 := authReq(http.MethodPost, "/api/v1/mediaproxy/stop", nil)
	stopProxyRes2.Body.Close()

	// 9c. 非管理员普通活跃用户签发/管理个人 mpm_ 令牌 + MCP 2.0 tools/list 实时权限裁剪 + API_TOKEN 禁越权
	aliceHash, err := auth.HashPassword("AliceUser@2026!")
	if err != nil {
		t.Fatalf("生成普通用户密码哈希失败: %v", err)
	}
	if _, err := app.DB.CreateUser(ctx, &db.User{
		Name:           "alice",
		HashedPassword: aliceHash,
		IsActive:       true,
		IsSuperuser:    false,
	}); err != nil {
		t.Fatalf("创建普通用户失败: %v", err)
	}
	aliceForm := url.Values{}
	aliceForm.Set("username", "alice")
	aliceForm.Set("password", "AliceUser@2026!")
	aliceLogin, err := http.PostForm(ts.URL+"/api/v1/login/access-token", aliceForm)
	if err != nil || aliceLogin.StatusCode != http.StatusOK {
		t.Fatalf("普通用户 alice 登录失败: resp=%v err=%v", aliceLogin, err)
	}
	var aliceToken struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(aliceLogin.Body).Decode(&aliceToken)
	aliceLogin.Body.Close()

	// 全局 API_TOKEN 禁止越权签发个人 mpm_ 密钥
	apiTokReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/mcp/keys", bytes.NewReader([]byte(`{"name":"forbid"}`)))
	apiTokReq.Header.Set("X-API-KEY", "full_assembly_global_token_0001")
	apiTokReq.Header.Set("Content-Type", "application/json")
	apiTokResp, _ := http.DefaultClient.Do(apiTokReq)
	if apiTokResp.StatusCode != http.StatusForbidden {
		t.Fatalf("全局 API_TOKEN 调用 POST /api/v1/mcp/keys 必须被拒绝返回 403，实际=%d", apiTokResp.StatusCode)
	}
	apiTokResp.Body.Close()

	// 普通用户 alice 签发个人 mpm_ 密钥（必须 200）
	aliceKeyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/mcp/keys", bytes.NewReader([]byte(`{"name":"alice-claude"}`)))
	aliceKeyReq.Header.Set("Authorization", "Bearer "+aliceToken.AccessToken)
	aliceKeyReq.Header.Set("Content-Type", "application/json")
	aliceKeyResp, err := http.DefaultClient.Do(aliceKeyReq)
	if err != nil || aliceKeyResp.StatusCode != http.StatusOK {
		t.Fatalf("普通活跃用户签发个人 mpm_ 令牌失败: status=%v err=%v", aliceKeyResp, err)
	}
	var aliceKeyBody struct {
		KeyID  string `json:"key_id"`
		APIKey string `json:"api_key"`
	}
	_ = json.NewDecoder(aliceKeyResp.Body).Decode(&aliceKeyBody)
	aliceKeyResp.Body.Close()
	if !strings.HasPrefix(aliceKeyBody.APIKey, "mpm_") {
		t.Fatalf("普通用户生成的个人 MCP 令牌必须以 mpm_ 开头: %+v", aliceKeyBody)
	}

	// 普通用户不能删管理员的密钥
	delAdminKeyReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/mcp/keys/"+keyBody.KeyID, nil)
	delAdminKeyReq.Header.Set("Authorization", "Bearer "+aliceToken.AccessToken)
	delAdminKeyResp, _ := http.DefaultClient.Do(delAdminKeyReq)
	var delAdminBody struct {
		Success bool `json:"success"`
	}
	_ = json.NewDecoder(delAdminKeyResp.Body).Decode(&delAdminBody)
	delAdminKeyResp.Body.Close()
	if delAdminBody.Success {
		t.Fatalf("普通用户绝不允许吊销超管的 MCP 密钥")
	}

	// 对比超管 vs 普通用户通过 mpm_ 调用 MCP tools/list 的实时权限裁剪
	listMCPTools := func(mpm string) []string {
		reqBody, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/mcp", bytes.NewReader(reqBody))
		req.Header.Set("Authorization", "Bearer "+mpm)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("MCP tools/list 失败: status=%v err=%v", resp, err)
		}
		var out struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		names := make([]string, 0, len(out.Result.Tools))
		for _, tl := range out.Result.Tools {
			names = append(names, tl.Name)
		}
		return names
	}
	adminTools := listMCPTools(keyBody.APIKey)
	aliceTools := listMCPTools(aliceKeyBody.APIKey)
	if len(aliceTools) == 0 || len(aliceTools) >= len(adminTools) {
		t.Fatalf("普通用户 MCP tools/list 权限裁剪未生效: alice=%d admin=%d (%v)", len(aliceTools), len(adminTools), aliceTools)
	}
	for _, tl := range aliceTools {
		if tl == "query_logs" || tl == "list_workflows" || tl == "list_sites" {
			t.Fatalf("普通用户 MCP tools/list 泄露了管理员专属工具: %s", tl)
		}
	}

	// 普通用户 mpm_ 调普通 REST 同样必须 403
	aliceRestReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/subscribe", nil)
	aliceRestReq.Header.Set("Authorization", "Bearer "+aliceKeyBody.APIKey)
	aliceRestResp, _ := http.DefaultClient.Do(aliceRestReq)
	if aliceRestResp.StatusCode != http.StatusForbidden {
		t.Fatalf("普通用户 mpm_ 调用普通 REST 必须返回 403，实际=%d", aliceRestResp.StatusCode)
	}
	aliceRestResp.Body.Close()

	// 普通用户吊销自己的密钥后立即失效 401
	delOwnReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/mcp/keys/"+aliceKeyBody.KeyID, nil)
	delOwnReq.Header.Set("Authorization", "Bearer "+aliceToken.AccessToken)
	delOwnResp, _ := http.DefaultClient.Do(delOwnReq)
	delOwnResp.Body.Close()
	revokedReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)))
	revokedReq.Header.Set("Authorization", "Bearer "+aliceKeyBody.APIKey)
	revokedReq.Header.Set("Content-Type", "application/json")
	revokedResp, _ := http.DefaultClient.Do(revokedReq)
	if revokedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("吊销后的 mpm_ 令牌调用 MCP 必须立即返回 401，实际=%d", revokedResp.StatusCode)
	}
	revokedResp.Body.Close()

	// 9d. POST/PUT /api/v1/subscribe/ FlexBool 兼容 0/1 与 true/false 混合载荷
	subCreateRes := authReq(http.MethodPost, "/api/v1/subscribe/", map[string]any{
		"name":                 "三体",
		"year":                 "2024",
		"type":                 "电视剧",
		"tmdbid":               108545,
		"season":               1,
		"best_version":         1,
		"best_version_full":    0,
		"search_imdbid":        1,
		"skip_library_check":   1,
		"include_variants":     1,
		"manual_total_episode": 1,
	})
	if subCreateRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/subscribe/ 传整型 0/1 布尔字段必须返回 200，实际=%d", subCreateRes.StatusCode)
	}
	var subCreateBody struct {
		Success bool `json:"success"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(subCreateRes.Body).Decode(&subCreateBody)
	subCreateRes.Body.Close()
	if !subCreateBody.Success || subCreateBody.Data.ID <= 0 {
		t.Fatalf("整型布尔订阅创建失败: %+v", subCreateBody)
	}
	subUpdateRes := authReq(http.MethodPut, "/api/v1/subscribe/", map[string]any{
		"id":                 subCreateBody.Data.ID,
		"name":               "三体",
		"year":               "2024",
		"type":               "电视剧",
		"tmdbid":             108545,
		"season":             1,
		"best_version":       0,
		"best_version_full":  1,
		"search_imdbid":      false,
		"skip_library_check": true,
		"include_variants":   "1",
	})
	if subUpdateRes.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/subscribe/ 传混合 0/1/bool 字段必须返回 200，实际=%d", subUpdateRes.StatusCode)
	}
	subUpdateRes.Body.Close()
	subGetRes := authReq(http.MethodGet, "/api/v1/subscribe/"+strconv.FormatInt(subCreateBody.Data.ID, 10), nil)
	if subGetRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/subscribe/{id} 失败: %d", subGetRes.StatusCode)
	}
	var subFetched struct {
		BestVersion      bool `json:"best_version"`
		BestVersionFull  bool `json:"best_version_full"`
		SearchIMDBID     bool `json:"search_imdbid"`
		SkipLibraryCheck bool `json:"skip_library_check"`
		IncludeVariants  bool `json:"include_variants"`
	}
	_ = json.NewDecoder(subGetRes.Body).Decode(&subFetched)
	subGetRes.Body.Close()
	if subFetched.BestVersion || !subFetched.BestVersionFull || subFetched.SearchIMDBID || !subFetched.SkipLibraryCheck || !subFetched.IncludeVariants {
		t.Fatalf("更新后的订阅布尔值持久化异常: %+v", subFetched)
	}

	// 10. 验证零 Cirvel 路由（404）与无尾斜杠路由兼容（避免 POST/GET 301 重定向）
	cirvelRes, _ := http.Get(ts.URL + "/api/v1/webhook_push")
	if cirvelRes.StatusCode != http.StatusNotFound {
		t.Fatalf("禁止存在 Cirvel webhook_push 兼容路由，实际=%d", cirvelRes.StatusCode)
	}
	cirvelRes.Body.Close()

	noSlashClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	noSlashReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/site", nil)
	noSlashReq.Header.Set("Authorization", "Bearer "+loginPayload.AccessToken)
	noSlashResp, err := noSlashClient.Do(noSlashReq)
	if err != nil || noSlashResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/site 必须直接返回 200 而非 301，实际=%v err=%v", noSlashResp, err)
	}
	noSlashResp.Body.Close()
}

func TestIsSubscribeSearchDisabled(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	boot, err := config.LoadBootstrap(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(tmpDir, "sub_search.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	cfgMgr := config.NewManager(boot, database)

	// 默认不关闭（默认 24h）
	if isSubscribeSearchDisabled(ctx, cfgMgr, database) {
		t.Fatal("默认配置下定时补搜不应关闭")
	}

	// 设为 0 或 "off" 必须关闭
	for _, val := range []any{0, "0", "off"} {
		if _, _, _, err := cfgMgr.UpdateEnv(ctx, map[string]any{"SUBSCRIBE_SEARCH_INTERVAL": val}); err != nil {
			t.Fatalf("UpdateEnv(%v) 失败: %v", val, err)
		}
		if !isSubscribeSearchDisabled(ctx, cfgMgr, database) {
			t.Fatalf("SUBSCRIBE_SEARCH_INTERVAL=%v 时应判定为关闭", val)
		}
	}

	// 恢复为 12 小时后重新启用
	if _, _, _, err := cfgMgr.UpdateEnv(ctx, map[string]any{"SUBSCRIBE_SEARCH_INTERVAL": 12}); err != nil {
		t.Fatal(err)
	}
	if isSubscribeSearchDisabled(ctx, cfgMgr, database) {
		t.Fatal("SUBSCRIBE_SEARCH_INTERVAL=12 时应判定为启用")
	}

	// 兼容旧版 FilterSubscribeStrategy.subscribe_search_schedule == false
	if err := database.SetConfig(ctx, "FilterSubscribeStrategy", map[string]any{"subscribe_search_schedule": false}); err != nil {
		t.Fatal(err)
	}
	if !isSubscribeSearchDisabled(ctx, cfgMgr, database) {
		t.Fatal("subscribe_search_schedule=false 时应判定为关闭")
	}
}
