package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
)

func readTestRespBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应体失败: %v", err)
	}
	return b
}

// TestScripterXOneClickSetupAndSyncDeleteAutoModes 验证：
// 1. Emby Scripter-X 一键配置幂等下发 2 条条件动作（Movie/Series + Season/Episode），严保第三方已有脚本不被覆盖，且支持一键移除；
// 2. 收到 Scripter-X GET media_del 回调时：自动忽略 item_isvirtual=True、无损保留路径中的 '&'/'+'、支持 Emby 容器路径前缀映射；
// 3. 同步删除策略支持 auto_strm 自动执行（安全删除本地 STRM 并保留同目录 .ass 字幕）。
func TestScripterXOneClickSetupAndSyncDeleteAutoModes(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 1. 模拟 Emby 4.10 ScripterX 插件服务端（预置 1 条第三方 Muvyo 动作）
	var mu sync.Mutex
	pluginCfg := map[string]any{
		"PluginOptions": map[string]any{
			"Enabled":                    false,
			"onMediaItemRemoved_Enabled": false,
		},
		"Actions_onMediaItemRemoved": []any{
			map[string]any{
				"ActionID":    "d4643e69-9d13-4d93-bd44-1ad9f2656837",
				"Enabled":     true,
				"ActionType":  "onMediaItemRemoved",
				"Interpreter": "web:get",
				"Script":      "http://192.168.2.110:7811/emby/webhook?Event=media_del",
			},
		},
	}

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/emby/Plugins":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"Id":      mediaserver.ScripterXPluginID,
					"Name":    "Emby ScripterX",
					"Version": "6.1.0.1",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/emby/Plugins/"+mediaserver.ScripterXPluginID+"/Configuration":
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(pluginCfg)
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Plugins/"+mediaserver.ScripterXPluginID+"/Configuration":
			var updated map[string]any
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			pluginCfg = updated
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer embySrv.Close()

	// 注册模拟 Emby 服务器
	if _, err := app.MediaServer.Register(mediaserver.ServerConfig{
		Name:    "Emby-Test",
		Type:    mediaserver.ServerTypeEmby,
		Host:    embySrv.URL,
		APIKey:  "test-emby-key",
		Enabled: true,
	}); err != nil {
		t.Fatalf("注册模拟 Emby 失败: %v", err)
	}

	// 1a. 初始状态检测：已安装、未配置、存在 1 条其他脚本
	resp := authReq(http.MethodGet, "/api/v1/cloud/sync-delete/scripterx/status", nil)
	rawBody := readTestRespBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status HTTP=%d body=%s", resp.StatusCode, string(rawBody))
	}
	var stResp struct {
		Success bool `json:"success"`
		Data    struct {
			Servers []mediaserver.ScripterXServerStatus `json:"servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &stResp); err != nil || len(stResp.Data.Servers) != 1 {
		t.Fatalf("解析 ScripterX 状态失败: %s", string(rawBody))
	}
	s0 := stResp.Data.Servers[0]
	if !s0.Installed || s0.Configured || s0.OtherActionCount != 1 {
		t.Fatalf("初始 ScripterX 状态不符: %+v", s0)
	}

	// 1b. 执行一键配置（调用两次验证幂等性）
	for i := 0; i < 2; i++ {
		setupResp := authReq(http.MethodPost, "/api/v1/cloud/sync-delete/scripterx/setup", map[string]any{
			"server_name":       "Emby-Test",
			"callback_base_url": "http://192.168.2.20:3801",
		})
		sBody := readTestRespBody(t, setupResp)
		if setupResp.StatusCode != http.StatusOK {
			t.Fatalf("setup HTTP=%d body=%s", setupResp.StatusCode, string(sBody))
		}
		var body struct {
			Success bool `json:"success"`
			Data    struct {
				Servers []mediaserver.ScripterXServerStatus `json:"servers"`
			} `json:"data"`
		}
		if err := json.Unmarshal(sBody, &body); err != nil || !body.Success {
			t.Fatalf("setup 应成功: %s", string(sBody))
		}
		got := body.Data.Servers[0]
		if !got.Configured || got.ManagedActionCount != 2 || got.OtherActionCount != 1 || got.CallbackBaseURL != "http://192.168.2.20:3801" {
			t.Fatalf("第 %d 次一键配置后状态异常: %+v", i+1, got)
		}
	}

	// 1c. 执行一键移除，验证第三方 Muvyo 动作完好保留
	rmResp := authReq(http.MethodPost, "/api/v1/cloud/sync-delete/scripterx/remove", map[string]any{
		"server_name": "Emby-Test",
	})
	rmBody := readTestRespBody(t, rmResp)
	if rmResp.StatusCode != http.StatusOK {
		t.Fatalf("remove HTTP=%d body=%s", rmResp.StatusCode, string(rmBody))
	}
	mu.Lock()
	actionsAfterRm, _ := pluginCfg["Actions_onMediaItemRemoved"].([]any)
	mu.Unlock()
	if len(actionsAfterRm) != 1 {
		t.Fatalf("移除后应只保留原有 1 条第三方动作，实际 %d 条", len(actionsAfterRm))
	}

	// 2. 配置同步删除策略为 auto_strm + Emby 路径前缀 /media/strm → 本地 strmRoot
	strmRoot := filepath.Join(t.TempDir(), "local_strm")
	if err := app.DB.SetConfig(ctx, "U115StrmConfig", map[string]any{"strm_output_dir": strmRoot}); err != nil {
		t.Fatal(err)
	}
	saveCfgResp := authReq(http.MethodPost, "/api/v1/cloud/sync-delete/config", map[string]any{
		"enabled":          true,
		"mode":             "auto_strm",
		"notify_telegram":  false,
		"skip_virtual":     true,
		"emby_path_prefix": "/media/strm",
	})
	saveBody := readTestRespBody(t, saveCfgResp)
	if saveCfgResp.StatusCode != http.StatusOK {
		t.Fatalf("保存同步删除策略失败: %d %s", saveCfgResp.StatusCode, string(saveBody))
	}

	// 准备一条带 '&' 与 '+' 的真实本地 .strm 和伴生外挂字幕 .ass
	rel := "电影/Fast & Furious HDR10+ (2024)/Fast & Furious HDR10+.strm"
	localStrm := filepath.Join(strmRoot, filepath.FromSlash(rel))
	localAss := strings.TrimSuffix(localStrm, ".strm") + ".zh.ass"
	if err := os.MkdirAll(filepath.Dir(localStrm), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localStrm, []byte("http://127.0.0.1:3801/redirect/demo.mkv?pick_code=pc1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localAss, []byte("[Script Info]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StrmPath:     localStrm,
		MediaRelPath: strings.TrimSuffix(rel, ".strm") + ".mkv",
		StorageSlug:  "u115",
		PickCode:     "pc1",
		CloudPath:    "/media/电影/Fast & Furious HDR10+ (2024)/Fast & Furious HDR10+.mkv",
		Source:       "organize",
	}); err != nil {
		t.Fatal(err)
	}

	// 2a. 先发一条 item_isvirtual=True 的虚拟条目删除事件 -> 必须忽略，文件不动
	escRel := strings.ReplaceAll(rel, " ", "%20")
	virtReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/webhook?token=wiring_test_global_token_0001&source=Emby-Test&Event=media_del&mp_sync_del=1&item_type=Movie&item_name=Fast%20&%20Furious&item_path=/media/strm/"+escRel+"&item_isvirtual=True",
		nil,
	)
	virtRec := httptest.NewRecorder()
	app.APIServer.Handler().ServeHTTP(virtRec, virtReq)
	if virtRec.Code != http.StatusOK {
		t.Fatalf("virtual webhook HTTP=%d", virtRec.Code)
	}
	if _, err := os.Stat(localStrm); err != nil {
		t.Fatalf("虚拟条目事件不应删除本地 .strm: %v", err)
	}

	// 2b. 再发真实删片回调（含裸 '&' 与 '+' 且 item_isvirtual=False） -> auto_strm 自动删 .strm、保 .ass、写 executed 审计记录
	realReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/webhook?token=wiring_test_global_token_0001&source=Emby-Test&Event=media_del&mp_sync_del=1&item_type=Movie&item_name=Fast%20&%20Furious%20HDR10+&item_path=/media/strm/"+escRel+"&item_isvirtual=False&year=2024",
		nil,
	)
	realRec := httptest.NewRecorder()
	app.APIServer.Handler().ServeHTTP(realRec, realReq)
	if realRec.Code != http.StatusOK {
		t.Fatalf("real webhook HTTP=%d body=%s", realRec.Code, realRec.Body.String())
	}
	if _, err := os.Stat(localStrm); !os.IsNotExist(err) {
		t.Fatalf("auto_strm 应已删除本地 .strm，但文件仍存在")
	}
	if _, err := os.Stat(localAss); err != nil {
		t.Fatalf("auto_strm 必须保护同目录外挂字幕 .ass，实际丢失: %v", err)
	}
	list, err := app.DB.ListEmbyDeleteConfirms(ctx, "executed")
	if err != nil || len(list) == 0 {
		t.Fatalf("auto_strm 应写入 executed 审计记录: list=%+v err=%v", list, err)
	}
	if list[0].ItemName != "Fast & Furious HDR10+" {
		t.Fatalf("未编码 '&'/'+' 片名解析被破坏: got=%q", list[0].ItemName)
	}
}
