package api_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/internal/workflow"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func buildHyruleStarterBinaryForTest(t *testing.T, outBin string) string {
	t.Helper()
	starterDir, err := filepath.Abs(filepath.Join("..", "..", "docs", "plugin-sdk", "templates", "hyrule-starter"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outBin, ".")
	cmd.Dir = starterDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, bErr := cmd.CombinedOutput(); bErr != nil {
		t.Fatalf("编译 hyrule-starter 测试二进制失败: %v\n%s", bErr, string(out))
	}
	return starterDir
}

func makePluginTarGzForTest(t *testing.T, manifestContent string, binPath string, binRelName string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	mBytes := []byte(manifestContent)
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.yaml", Mode: 0o644, Size: int64(len(mBytes))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(mBytes); err != nil {
		t.Fatal(err)
	}

	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: binRelName, Mode: 0o755, Size: int64(len(binBytes))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binBytes); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPluginEcosystemProxyC3AndStageBCapabilities(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	mediaRoot := filepath.Join(tmpDir, "media")
	strmRoot := filepath.Join(tmpDir, "strm")
	pluginsDir := filepath.Join(tmpDir, "plugins")
	_ = os.MkdirAll(mediaRoot, 0o755)
	_ = os.MkdirAll(strmRoot, 0o755)
	_ = os.MkdirAll(pluginsDir, 0o755)

	// 1. 准备真实数据库与认证服务（含超管 admin 与普通用户 bob）
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3801,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "eco_test_secret_key_001",
		ResourceSecretKey:                "eco_test_res_secret_001",
		APIToken:                         "eco_global_api_token_xyz",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	bus := eventbus.New(64)
	defer bus.Close()
	lru := cache.NewShardedLRU(256, 4)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}
	// 创建普通非超管用户 bob
	pwHash, err := auth.HashPassword("Bob@2026!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateUser(ctx, &db.User{
		Name:           "bob",
		HashedPassword: pwHash,
		IsActive:       true,
		IsSuperuser:    false,
	}); err != nil {
		t.Fatal(err)
	}

	// 写入 Directories、敏感 Site、TransferHistory 与引用插件的 Workflow 供 Stage B 验证
	_ = database.SetConfig(ctx, "Directories", []map[string]any{
		{
			"name":            "主媒体库",
			"storage":         "local",
			"library_storage": "local",
			"download_path":   filepath.Join(tmpDir, "downloads"),
			"library_path":    mediaRoot,
			"strm_dir":        strmRoot,
			"media_type":      "电影",
		},
	})
	_, _ = database.Exec(ctx, `INSERT INTO site (name, domain, url, cookie, ua, is_active, public, rss) VALUES (?, ?, ?, ?, ?, 1, 0, ?)`,
		"SecretPT", "secret.pt.test", "https://secret.pt.test", "SECRET_COOKIE_DO_NOT_LEAK=1", "SecretUA/9.9", "https://secret.pt.test/rss?passkey=LEAK999")
	_, _ = database.Exec(ctx, `INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, title, year, tmdbid, status, date) VALUES (?, 'local', ?, 'local', 'copy', '电影', '星际穿越', '2014', 157336, 1, '2026-12-11 10:00:00')`,
		"/downloads/Interstellar.mkv", filepath.Join(mediaRoot, "Interstellar.mkv"))
	_, _ = database.Exec(ctx, `INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, title, year, tmdbid, status, date) VALUES (?, 'local', ?, 'local', 'copy', '电影', '盗梦空间', '2010', 27205, 1, '2026-12-11 10:01:00')`,
		"/downloads/Inception.mkv", filepath.Join(mediaRoot, "Inception.mkv"))
	_, _ = database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name: "字幕自动匹配流",
		Actions: []any{
			map[string]any{"id": "n1", "type": "plugin.HyruleStarter.scan_subtitles", "name": "扫描字幕"},
		},
	})

	// 模拟 Emby 服务器用于验证 scheduled_task 刷新
	var embyTaskTriggered atomic.Bool
	embyMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "emby-secret-key-stay-in-host" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/emby/ScheduledTasks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"Id":"task-sub-1","Key":"ScanExternalTrackTask","Name":"Scan External Subtitles"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/emby/ScheduledTasks/Running/task-sub-1":
			embyTaskTriggered.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer embyMock.Close()

	msMgr := mediaserver.NewManager(time.Second, bus)
	defer msMgr.Close(context.Background())
	_, _ = msMgr.Register(mediaserver.ServerConfig{
		Name:   "emby-main",
		Type:   "emby",
		Host:   embyMock.URL,
		APIKey: "emby-secret-key-stay-in-host",
	})
	_ = database.SetConfig(ctx, "MediaServers", []map[string]any{
		{"name": "emby-main", "type": "emby", "config": map[string]any{"host": embyMock.URL, "apikey": "emby-secret-key-stay-in-host"}},
	})

	// 2. 预安装真实编译的 HyruleStarter（去掉 requires.binaries 避免无 ffmpeg 环境干扰）
	hyruleDir := filepath.Join(pluginsDir, "HyruleStarter")
	_ = os.MkdirAll(hyruleDir, 0o755)
	builtBin := filepath.Join(hyruleDir, "hyrule-starter")
	_ = buildHyruleStarterBinaryForTest(t, builtBin)
	hyruleManifest := `api_version: 1
id: HyruleStarter
name: 海拉鲁字幕工坊
version: 1.0.0
runtime: binary
binary: ./hyrule-starter
storage_namespace: HyruleStarter
permissions:
  - kv:read
  - kv:write
  - config:read
  - storage:read
  - storage:write
  - transfer:read
  - media:recognize
  - mediaserver:write
http_proxy:
  enabled: true
  max_body_mb: 16
  routes:
    - prefix: /ping
      min_role: user
    - prefix: /status
      min_role: admin
    - prefix: /upload
      min_role: admin
    - prefix: /download
      min_role: user
events:
  - transfer.complete
workflow_actions:
  - id: scan_subtitles
    name: 海拉鲁扫描并匹配字幕
    action: /workflow/scan_subtitles
mcp_tools:
  - name: lookup_subtitles
    description: 查询字幕队列
    read_only: true
    action: /mcp/lookup_subtitles
`
	_ = os.WriteFile(filepath.Join(hyruleDir, "manifest.yaml"), []byte(hyruleManifest), 0o644)

	// 写入官方已授权快照让 HyruleStarter 完整获权运行
	_ = database.SetConfig(ctx, "PluginGrants:HyruleStarter", map[string]any{
		"plugin_id":  "HyruleStarter",
		"version":    "1.0.0",
		"granted":    []string{"kv:read", "kv:write", "config:read", "storage:read", "storage:write", "transfer:read", "media:recognize", "mediaserver:write"},
		"granted_by": "admin",
	})

	// 搭建 httptest 模拟自定义插件源
	customRegSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/registry.json" {
			idx := pluginsdk.RegistryIndex{
				SchemaVersion: 1,
				Name:          "Test Community Source",
				Plugins: []pluginsdk.RegistryPlugin{
					{
						ID:             "HyruleStarter",
						Name:           "海拉鲁字幕工坊",
						Version:        "1.1.0",
						APIVersion:     1,
						Runtime:        "binary",
						MinCoreVersion: "v2.0.0",
						Permissions:    []string{"kv:read", "storage:write"},
						Artifacts: map[string]pluginsdk.RegistryArtifact{
							runtime.GOOS + "/" + runtime.GOARCH: {
								URL:    "https://example.invalid/hyrule.tar.gz",
								SHA256: strings.Repeat("a", 64),
								Size:   1024,
							},
						},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(idx)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer customRegSrv.Close()

	// 3. 装配全量 Stage B 能力桥与 pluginhost.Manager
	lexEng := metainfo.NewEngine(metainfo.ParseOptions{})
	caps := api.NewFullPluginCapabilities(api.PluginCapabilitiesDeps{
		DB:                     database,
		Logs:                   logMgr,
		Bus:                    bus,
		MediaServer:            msMgr,
		Recognizer:             lexEng,
		DefaultMediaRoot:       mediaRoot,
		DefaultStrmRoot:        strmRoot,
		DefaultRedirectBaseURL: "http://127.0.0.1:3801/redirect",
		StreamSignSecret:       boot.ResourceSecretKey,
	})
	pluginMgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir:          pluginsDir,
		ConfigDir:           tmpDir,
		CoreVersion:         "v2.0.0-go",
		Superuser:           boot.Superuser,
		ProxySignSecret:     []byte(boot.ResourceSecretKey),
		OfficialRegistryURL: customRegSrv.URL + "/missing-official.json",
		HTTPClient:          customRegSrv.Client(),
	}, caps)
	if err != nil {
		t.Fatal(err)
	}
	defer pluginMgr.Shutdown(context.Background())

	if err := pluginMgr.StartAll(ctx); err != nil {
		t.Fatalf("启动 HyruleStarter 失败: %v", err)
	}

	wfReg := workflow.NewRegistry()
	wfDeps := &workflow.ActionDeps{
		ConfigStore:   database,
		PluginGateway: pluginMgr,
		PluginActions: api.NewWorkflowPluginActionAdapter(pluginMgr),
	}
	wfEngine := workflow.NewEngine(wfReg, wfDeps)
	wfSim := workflow.NewSimulator(wfReg, wfDeps)

	srv := api.NewServer(api.Dependencies{
		Config:         cfgMgr,
		DB:             database,
		Logs:           logMgr,
		Cache:          lru,
		Bus:            bus,
		Auth:           authSvc,
		MediaServer:    msMgr,
		WorkflowEngine: wfEngine,
		WorkflowSim:    wfSim,
		PluginManager:  pluginMgr,
		PluginHost:     pluginMgr,
	})
	handler := srv.Handler()

	// 签发超管 JWT 与普通用户 bob JWT
	adminUser, _ := database.GetUserByName(ctx, "admin")
	bobUser, _ := database.GetUserByName(ctx, "bob")
	adminJWT, err := authSvc.CreateToken(adminUser.ID, adminUser.Name, adminUser.IsSuperuser, 2, auth.PurposeAuthentication, auth.ComputePasswordFingerprint(boot.SecretKey, adminUser.HashedPassword), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	bobJWT, err := authSvc.CreateToken(bobUser.ID, bobUser.Name, bobUser.IsSuperuser, 2, auth.PurposeAuthentication, auth.ComputePasswordFingerprint(boot.SecretKey, bobUser.HashedPassword), time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// ==================== 验证 1：Stage B 能力桥直接契约 ====================
	t.Run("StageB_Capabilities", func(t *testing.T) {
		dirs, err := caps.Directories.ListDirectories(ctx)
		if err != nil || len(dirs) == 0 || dirs[0].LibraryPath != mediaRoot {
			t.Fatalf("Directories 适配器异常: dirs=%+v err=%v", dirs, err)
		}
		entries, hasMore, err := caps.TransferHistory.ListTransferHistorySince(ctx, 0, 1)
		if err != nil || len(entries) != 1 || !hasMore || entries[0].Title != "星际穿越" {
			t.Fatalf("TransferHistory 游标首翻异常: entries=%+v hasMore=%v err=%v", entries, hasMore, err)
		}
		entries2, hasMore2, err := caps.TransferHistory.ListTransferHistorySince(ctx, entries[0].ID, 10)
		if err != nil || len(entries2) != 1 || hasMore2 || entries2[0].Title != "盗梦空间" {
			t.Fatalf("TransferHistory 游标续翻异常: entries=%+v hasMore=%v err=%v", entries2, hasMore2, err)
		}
		sites, err := caps.Sites.ListSites(ctx)
		if err != nil || len(sites) != 1 {
			t.Fatalf("Sites 适配器异常: sites=%+v err=%v", sites, err)
		}
		siteJSON, _ := json.Marshal(sites)
		if strings.Contains(string(siteJSON), "SECRET_COOKIE") || strings.Contains(string(siteJSON), "LEAK999") || strings.Contains(string(siteJSON), "SecretUA") {
			t.Fatalf("Sites 响应泄露敏感凭据: %s", string(siteJSON))
		}
		refs, err := caps.WorkflowRefs.FindPluginWorkflowRefs(ctx, "HyruleStarter")
		if err != nil || len(refs) != 1 || refs[0].ActionType != "plugin.HyruleStarter.scan_subtitles" {
			t.Fatalf("WorkflowRefs 检测异常: refs=%+v err=%v", refs, err)
		}
		refRes, err := caps.MediaServerRefresh.Refresh(ctx, pluginsdk.MediaServerRefreshRequest{
			Server:   "emby-main",
			Mode:     pluginsdk.RefreshModeScheduledTask,
			TaskName: "ScanExternalTrackTask",
		})
		if err != nil || !refRes.Success || !embyTaskTriggered.Load() {
			t.Fatalf("Emby scheduled_task 刷新失败: res=%+v err=%v triggered=%v", refRes, err, embyTaskTriggered.Load())
		}
		// 短时 115 流令牌验签 & 非法令牌 403
		tok, exp, err := api.SignPluginStorageStreamToken(boot.ResourceSecretKey, "u115", "pk1", "/media/a.mkv", "a.mkv", 2*time.Minute)
		if err != nil || tok == "" || exp <= time.Now().Unix() {
			t.Fatalf("签发短时存储流令牌失败: err=%v", err)
		}
		if claims, ok := api.VerifyPluginStorageStreamToken(boot.ResourceSecretKey, tok); !ok || claims.PickCode != "pk1" {
			t.Fatalf("校验短时存储流令牌失败: ok=%v claims=%+v", ok, claims)
		}
		badStreamReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/storage-stream?token=tampered.bad", nil)
		badStreamRec := httptest.NewRecorder()
		handler.ServeHTTP(badStreamRec, badStreamReq)
		if badStreamRec.Code != http.StatusForbidden {
			t.Fatalf("篡改存储流令牌应返回 403，实际 %d", badStreamRec.Code)
		}
	})

	// ==================== 验证 2：A6 透明代理（角色放宽、Multipart 上传、短时签名） ====================
	t.Run("A6_TransparentProxyAndSigning", func(t *testing.T) {
		// 2.1 普通用户 bob 访问放宽到 user 的 /ping 成功
		reqPing := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/proxy/HyruleStarter/ping", nil)
		reqPing.Header.Set("Authorization", "Bearer "+bobJWT)
		recPing := httptest.NewRecorder()
		handler.ServeHTTP(recPing, reqPing)
		if recPing.Code != http.StatusOK || !strings.Contains(recPing.Body.String(), `"role":"user"`) {
			t.Fatalf("普通用户访问放宽路径 /ping 失败: status=%d body=%s", recPing.Code, recPing.Body.String())
		}
		if recPing.Header().Get("X-Content-Type-Options") != "nosniff" || recPing.Header().Get("Content-Security-Policy") != "sandbox" {
			t.Fatalf("透明代理缺少安全响应头: nosniff=%q csp=%q", recPing.Header().Get("X-Content-Type-Options"), recPing.Header().Get("Content-Security-Policy"))
		}

		// 2.2 普通用户 bob 访问默认 admin 的 /status 被 403 拒绝
		reqDeny := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/proxy/HyruleStarter/status", nil)
		reqDeny.Header.Set("Authorization", "Bearer "+bobJWT)
		recDeny := httptest.NewRecorder()
		handler.ServeHTTP(recDeny, reqDeny)
		if recDeny.Code != http.StatusForbidden {
			t.Fatalf("普通用户访问管理员路径 /status 应 403，实际 %d", recDeny.Code)
		}

		// 2.3 管理员通过透明代理执行真实 Multipart 字幕上传并写回本地媒体库
		var mbuf bytes.Buffer
		mw := multipart.NewWriter(&mbuf)
		_ = mw.WriteField("target", "library_local")
		_ = mw.WriteField("dest_dir", mediaRoot)
		fw, _ := mw.CreateFormFile("file", "Interstellar.zh.srt")
		_, _ = fw.Write([]byte("1\n00:00:01,000 --> 00:00:03,000\n你好，海拉鲁！\n"))
		_ = mw.Close()

		reqUp := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/proxy/HyruleStarter/upload", &mbuf)
		reqUp.Header.Set("Authorization", "Bearer "+adminJWT)
		reqUp.Header.Set("Content-Type", mw.FormDataContentType())
		recUp := httptest.NewRecorder()
		handler.ServeHTTP(recUp, reqUp)
		if recUp.Code != http.StatusOK {
			t.Fatalf("透明代理 Multipart 上传失败: status=%d body=%s", recUp.Code, recUp.Body.String())
		}
		writtenSub := filepath.Join(mediaRoot, "Interstellar.zh.srt")
		if rawSub, rErr := os.ReadFile(writtenSub); rErr != nil || !strings.Contains(string(rawSub), "你好，海拉鲁") {
			t.Fatalf("字幕未通过宿主安全写回本地媒体库: err=%v content=%q", rErr, string(rawSub))
		}

		// 2.4 短时签名：普通用户试图签发 admin 路径 /status 被 403；签发 /download/Interstellar.zh.srt 成功并可匿名访问
		signDenyBody := bytes.NewBufferString(`{"plugin_id":"HyruleStarter","path":"/status"}`)
		reqSignDeny := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/proxy-sign", signDenyBody)
		reqSignDeny.Header.Set("Authorization", "Bearer "+bobJWT)
		recSignDeny := httptest.NewRecorder()
		handler.ServeHTTP(recSignDeny, reqSignDeny)
		if recSignDeny.Code != http.StatusForbidden {
			t.Fatalf("普通用户签发 admin 路径应 403，实际 %d", recSignDeny.Code)
		}

		signOKBody := bytes.NewBufferString(`{"plugin_id":"HyruleStarter","path":"/download/Interstellar.zh.srt"}`)
		reqSignOK := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/proxy-sign", signOKBody)
		reqSignOK.Header.Set("Authorization", "Bearer "+bobJWT)
		recSignOK := httptest.NewRecorder()
		handler.ServeHTTP(recSignOK, reqSignOK)
		if recSignOK.Code != http.StatusOK {
			t.Fatalf("签发短时下载链接失败: status=%d body=%s", recSignOK.Code, recSignOK.Body.String())
		}
		var signResp struct {
			Success bool                       `json:"success"`
			Data    pluginhost.ProxySignResult `json:"data"`
		}
		if err := json.Unmarshal(recSignOK.Body.Bytes(), &signResp); err != nil || signResp.Data.URL == "" {
			t.Fatalf("解析签发结果失败: err=%v body=%s", err, recSignOK.Body.String())
		}
		// 匿名携 ?sig= 直下成功
		reqDL := httptest.NewRequest(http.MethodGet, signResp.Data.URL, nil)
		recDL := httptest.NewRecorder()
		handler.ServeHTTP(recDL, reqDL)
		if recDL.Code != http.StatusOK || !strings.Contains(recDL.Body.String(), "你好，海拉鲁") {
			t.Fatalf("携带 ?sig= 匿名下载失败: status=%d body=%q", recDL.Code, recDL.Body.String())
		}
		// 篡改 sig 被 401 拒绝
		reqBadDL := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/proxy/HyruleStarter/download/Interstellar.zh.srt?sig=bad.sig", nil)
		recBadDL := httptest.NewRecorder()
		handler.ServeHTTP(recBadDL, reqBadDL)
		if recBadDL.Code != http.StatusUnauthorized {
			t.Fatalf("非法 ?sig= 应返回 401，实际 %d", recBadDL.Code)
		}
	})

	// ==================== 验证 3：C3 路由 RequireInteractiveAdmin 严禁 API_TOKEN + 源/安装/授权/回滚/卸载 ====================
	t.Run("C3_RequireInteractiveAdminAndLifecycle", func(t *testing.T) {
		c3Endpoints := []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/v1/plugin/registries"},
			{http.MethodPost, "/api/v1/plugin/registries"},
			{http.MethodDelete, "/api/v1/plugin/registries?id=custom"},
			{http.MethodGet, "/api/v1/plugin/registries/catalog"},
			{http.MethodPost, "/api/v1/plugin/install/inspect"},
			{http.MethodPost, "/api/v1/plugin/install"},
			{http.MethodPost, "/api/v1/plugin/install/upload"},
			{http.MethodPost, "/api/v1/plugin/HyruleStarter/grants"},
			{http.MethodPost, "/api/v1/plugin/HyruleStarter/rollback"},
			{http.MethodDelete, "/api/v1/plugin/HyruleStarter"},
		}
		for _, ep := range c3Endpoints {
			req := httptest.NewRequest(ep.method, ep.path, bytes.NewBufferString(`{}`))
			req.Header.Set("X-API-KEY", boot.APIToken)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("C3 路由 %s %s 必须拒绝全局 API_TOKEN (403)，实际 %d body=%s", ep.method, ep.path, rec.Code, rec.Body.String())
			}
		}

		// 管理员 JWT 添加自定义源 + 配置下载加速代理
		addRegReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/registries", bytes.NewBufferString(`{"id":"community-test","name":"社区测试源","url":"`+customRegSrv.URL+`/registry.json","download_proxy":"https://ghproxy.example.com/"}`))
		addRegReq.Header.Set("Authorization", "Bearer "+adminJWT)
		addRegRec := httptest.NewRecorder()
		handler.ServeHTTP(addRegRec, addRegReq)
		if addRegRec.Code != http.StatusOK || !strings.Contains(addRegRec.Body.String(), "community-test") {
			t.Fatalf("添加自定义插件源失败: status=%d body=%s", addRegRec.Code, addRegRec.Body.String())
		}

		// 拉取 catalog（应发现 HyruleStarter v1.1.0 upgradable=true）
		catReq := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/registries/catalog?registry_id=community-test", nil)
		catReq.Header.Set("Authorization", "Bearer "+adminJWT)
		catRec := httptest.NewRecorder()
		handler.ServeHTTP(catRec, catReq)
		if catRec.Code != http.StatusOK || !strings.Contains(catRec.Body.String(), `"upgradable":true`) {
			t.Fatalf("拉取插件源目录失败或未识别可升级版本: status=%d body=%s", catRec.Code, catRec.Body.String())
		}

		// 预检源内插件升级
		inspReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/install/inspect", bytes.NewBufferString(`{"registry_id":"community-test","plugin_id":"HyruleStarter"}`))
		inspReq.Header.Set("Authorization", "Bearer "+adminJWT)
		inspRec := httptest.NewRecorder()
		handler.ServeHTTP(inspRec, inspReq)
		if inspRec.Code != http.StatusOK || !strings.Contains(inspRec.Body.String(), `"is_upgrade":true`) {
			t.Fatalf("安装预检失败: status=%d body=%s", inspRec.Code, inspRec.Body.String())
		}

		// 更新授权快照
		grantReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/HyruleStarter/grants", bytes.NewBufferString(`{"granted":["kv:read","kv:write","config:read","storage:read","storage:write","transfer:read","media:recognize","mediaserver:write"]}`))
		grantReq.Header.Set("Authorization", "Bearer "+adminJWT)
		grantRec := httptest.NewRecorder()
		handler.ServeHTTP(grantRec, grantReq)
		if grantRec.Code != http.StatusOK || !strings.Contains(grantRec.Body.String(), `"grant_status":"granted"`) {
			t.Fatalf("更新插件授权快照失败: status=%d body=%s", grantRec.Code, grantRec.Body.String())
		}

		// 删除自定义插件源
		delRegReq := httptest.NewRequest(http.MethodDelete, "/api/v1/plugin/registries?id=community-test", nil)
		delRegReq.Header.Set("Authorization", "Bearer "+adminJWT)
		delRegRec := httptest.NewRecorder()
		handler.ServeHTTP(delRegRec, delRegReq)
		if delRegRec.Code != http.StatusOK {
			t.Fatalf("删除自定义插件源失败: status=%d body=%s", delRegRec.Code, delRegRec.Body.String())
		}

		// 本地归档上传：预检 -> 升级安装 v1.0.1 -> 回滚回 v1.0.0 -> 卸载
		v101Manifest := strings.Replace(hyruleManifest, "version: 1.0.0", "version: 1.0.1", 1)
		tarBytes := makePluginTarGzForTest(t, v101Manifest, builtBin, "hyrule-starter")

		uploadArchive := func(inspectOnly bool) *httptest.ResponseRecorder {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			if inspectOnly {
				_ = mw.WriteField("inspect_only", "true")
			} else {
				_ = mw.WriteField("confirmed_permissions", `["kv:read","kv:write","config:read","storage:read","storage:write","transfer:read","media:recognize","mediaserver:write"]`)
			}
			fw, _ := mw.CreateFormFile("file", "hyrule-1.0.1.tar.gz")
			_, _ = io.Copy(fw, bytes.NewReader(tarBytes))
			_ = mw.Close()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/install/upload", &b)
			req.Header.Set("Authorization", "Bearer "+adminJWT)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}

		recUpInspect := uploadArchive(true)
		if recUpInspect.Code != http.StatusOK || !strings.Contains(recUpInspect.Body.String(), `"trust_level":"community"`) {
			t.Fatalf("本地归档预检失败: status=%d body=%s", recUpInspect.Code, recUpInspect.Body.String())
		}
		recUpInstall := uploadArchive(false)
		if recUpInstall.Code != http.StatusOK || !strings.Contains(recUpInstall.Body.String(), `"version":"1.0.1"`) {
			t.Fatalf("本地归档安装升级失败: status=%d body=%s", recUpInstall.Code, recUpInstall.Body.String())
		}

		// 回滚回 v1.0.0
		rbReq := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/HyruleStarter/rollback", bytes.NewBufferString(`{"version":"1.0.0"}`))
		rbReq.Header.Set("Authorization", "Bearer "+adminJWT)
		rbRec := httptest.NewRecorder()
		handler.ServeHTTP(rbRec, rbReq)
		if rbRec.Code != http.StatusOK || !strings.Contains(rbRec.Body.String(), `"version":"1.0.0"`) {
			t.Fatalf("回滚插件失败: status=%d body=%s", rbRec.Code, rbRec.Body.String())
		}

		// 验证 D2 GET /api/v1/workflow/actions 动态包含 plugin.HyruleStarter.scan_subtitles
		wfActReq := httptest.NewRequest(http.MethodGet, "/api/v1/workflow/actions", nil)
		wfActReq.Header.Set("Authorization", "Bearer "+adminJWT)
		wfActRec := httptest.NewRecorder()
		handler.ServeHTTP(wfActRec, wfActReq)
		if wfActRec.Code != http.StatusOK || !strings.Contains(wfActRec.Body.String(), "plugin.HyruleStarter.scan_subtitles") {
			t.Fatalf("GET /api/v1/workflow/actions 未合并动态插件动作: status=%d body=%s", wfActRec.Code, wfActRec.Body.String())
		}

		// 卸载插件（返回工作流引用预警）
		unReq := httptest.NewRequest(http.MethodDelete, "/api/v1/plugin/HyruleStarter?purge_data=false", nil)
		unReq.Header.Set("Authorization", "Bearer "+adminJWT)
		unRec := httptest.NewRecorder()
		handler.ServeHTTP(unRec, unReq)
		if unRec.Code != http.StatusOK || !strings.Contains(unRec.Body.String(), "plugin.HyruleStarter.scan_subtitles") {
			t.Fatalf("卸载插件失败或未回报引用工作流: status=%d body=%s", unRec.Code, unRec.Body.String())
		}
	})
}
