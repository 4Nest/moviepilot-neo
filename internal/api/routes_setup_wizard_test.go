package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

type setupWizardTestEnv struct {
	srv       *api.Server
	cfg       *config.Manager
	db        *db.DB
	bus       *eventbus.Bus
	filterEng *filter.Engine
	cleanup   func()
}

func newSetupWizardTestEnv(t *testing.T) *setupWizardTestEnv {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3801,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "setup_wizard_test_secret_key_01",
		ResourceSecretKey:                "setup_wizard_test_res_secret_01",
		APIToken:                         "setup_wizard_api_token_xyz",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: boot.DBSQLitePath,
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{
		LogDir:       boot.LogDir,
		DefaultLevel: "INFO",
	})
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.New(64)
	lru := cache.NewShardedLRU(256, 4)
	filterEng := filter.NewEngine(nil)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	srv := api.NewServer(api.Dependencies{
		Config:       cfgMgr,
		DB:           database,
		Logs:         logMgr,
		Cache:        lru,
		Bus:          bus,
		Auth:         authSvc,
		FilterEngine: filterEng,
	})
	return &setupWizardTestEnv{
		srv:       srv,
		cfg:       cfgMgr,
		db:        database,
		bus:       bus,
		filterEng: filterEng,
		cleanup: func() {
			bus.Close()
			_ = logMgr.Close(context.Background())
			_ = database.Close()
		},
	}
}

func loginAsAdminOnNewDevice(t *testing.T, baseURL string) (token string, wizard bool) {
	t.Helper()
	// 每次构造独立 http.Client，模拟全新设备/无历史 Cookie 登录
	client := &http.Client{Timeout: 5 * time.Second}
	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "Admin@2026!")
	resp, err := client.PostForm(baseURL+"/api/v1/login/access-token", form)
	if err != nil {
		t.Fatalf("登录请求失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("登录状态码异常: %d", resp.StatusCode)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		Wizard      bool   `json:"wizard"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	if body.AccessToken == "" {
		t.Fatalf("登录未返回 access_token")
	}
	return body.AccessToken, body.Wizard
}

func doWizardJSONReq(t *testing.T, method, fullURL, token string, payload any) (int, map[string]any) {
	t.Helper()
	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, fullURL, bytes.NewReader(bodyBytes))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败: %v", method, fullURL, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestSetupWizard_FreshSkipAndNewDeviceLogin(t *testing.T) {
	env := newSetupWizardTestEnv(t)
	defer env.cleanup()

	ts := httptest.NewServer(env.srv.Handler())
	defer ts.Close()

	// 1. 全新数据库首次登录应返回 wizard=true
	tok, wizard := loginAsAdminOnNewDevice(t, ts.URL)
	if !wizard {
		t.Fatalf("全新数据库登录期望 wizard=true，实际=%v", wizard)
	}

	// 2. API_TOKEN 严禁访问交互式初始化向导接口
	reqAPIKey, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/setup-wizard", nil)
	reqAPIKey.Header.Set("X-API-KEY", "setup_wizard_api_token_xyz")
	respAPIKey, err := http.DefaultClient.Do(reqAPIKey)
	if err != nil || respAPIKey.StatusCode != http.StatusForbidden {
		t.Fatalf("API_TOKEN 访问 /system/setup-wizard 应返回 403，实际=%v err=%v", respAPIKey.StatusCode, err)
	}
	respAPIKey.Body.Close()

	// 3. GET /api/v1/system/setup-wizard 应回显未完成与空默认状态
	status, getResp := doWizardJSONReq(t, http.MethodGet, ts.URL+"/api/v1/system/setup-wizard", tok, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /system/setup-wizard 失败: status=%d body=%v", status, getResp)
	}
	data := getResp["data"].(map[string]any)
	if data["completed"] != false || data["auto_detected"] != false {
		t.Fatalf("全新库 GET 状态异常: %v", data)
	}

	// 4. 提交跳过初始化
	status, skipResp := doWizardJSONReq(t, http.MethodPost, ts.URL+"/api/v1/system/setup-wizard", tok, map[string]any{
		"skip": true,
	})
	if status != http.StatusOK || skipResp["success"] != true {
		t.Fatalf("POST /system/setup-wizard skip 失败: status=%d body=%v", status, skipResp)
	}

	// 5. 模拟新设备再次登录，必须返回 wizard=false
	tok2, wizard2 := loginAsAdminOnNewDevice(t, ts.URL)
	if wizard2 {
		t.Fatalf("跳过向导后在新设备登录应返回 wizard=false，实际=true")
	}

	_, getAfter := doWizardJSONReq(t, http.MethodGet, ts.URL+"/api/v1/system/setup-wizard", tok2, nil)
	dataAfter := getAfter["data"].(map[string]any)
	if dataAfter["completed"] != true || dataAfter["skipped"] != true {
		t.Fatalf("跳过后 GET 状态应为 completed=true, skipped=true，实际=%v", dataAfter)
	}
}

func TestSetupWizard_FullCommitAndHotReload(t *testing.T) {
	env := newSetupWizardTestEnv(t)
	defer env.cleanup()

	ts := httptest.NewServer(env.srv.Handler())
	defer ts.Close()

	var (
		mu          sync.Mutex
		updatedKeys []string
	)
	unsub := env.bus.Subscribe(domain.EventConfigUpdated, func(_ context.Context, ev domain.Event) {
		if m, ok := ev.Payload.(map[string]any); ok {
			if ks, ok := m["keys"].([]string); ok {
				mu.Lock()
				updatedKeys = append(updatedKeys, ks...)
				mu.Unlock()
			}
		}
	})
	defer unsub()

	tok, wizard := loginAsAdminOnNewDevice(t, ts.URL)
	if !wizard {
		t.Fatalf("全新库登录期望 wizard=true")
	}

	// 提交完整向导配置（含 qB 5.x apikey、本地目录、Emby、Neo-Warp 302、过滤预设）
	payload := map[string]any{
		"proxy_host":   "http://127.0.0.1:7890",
		"tmdb_api_key": "tmdb_live_secret_123456",
		"downloader": map[string]any{
			"name":     "qB-Main",
			"type":     "qbittorrent",
			"host":     "http://192.168.1.50:8080",
			"username": "qbadmin",
			"apikey":   "qb5_token_secret_abc",
		},
		"directory": map[string]any{
			"name":            "主力影视目录",
			"storage":         "local",
			"download_path":   "/downloads/movies",
			"library_storage": "local",
			"library_path":    "/media/movies",
			"transfer_type":   "link",
		},
		"media_server": map[string]any{
			"name":   "Emby-Home",
			"type":   "emby",
			"host":   "http://192.168.1.60:8096",
			"apikey": "emby_secret_key_xyz",
		},
		"neowarp": map[string]any{
			"enabled": true,
			"port":    8197,
		},
		"filter_preset": "4k_collect",
	}
	status, saveResp := doWizardJSONReq(t, http.MethodPost, ts.URL+"/api/v1/system/setup-wizard", tok, payload)
	if status != http.StatusOK || saveResp["success"] != true {
		t.Fatalf("POST /system/setup-wizard 提交失败: status=%d body=%v", status, saveResp)
	}

	// 1. 验证全部真实配置项落盘
	ctx := context.Background()
	if got := env.cfg.GetString(ctx, "PROXY_HOST", ""); got != "http://127.0.0.1:7890" {
		t.Fatalf("PROXY_HOST 未落盘: %q", got)
	}
	if got := env.cfg.GetString(ctx, "TMDB_API_KEY", ""); got != "tmdb_live_secret_123456" {
		t.Fatalf("TMDB_API_KEY 未落盘: %q", got)
	}

	rawDL, ok, _ := env.db.GetConfig(ctx, "Downloaders")
	if !ok || rawDL == nil {
		t.Fatalf("Downloaders 未落盘")
	}
	dlList := rawDL.([]any)
	if len(dlList) != 1 {
		t.Fatalf("Downloaders 数量期望 1，实际=%d", len(dlList))
	}
	dlCfg := dlList[0].(map[string]any)["config"].(map[string]any)
	if dlCfg["host"] != "http://192.168.1.50:8080" || dlCfg["apikey"] != "qb5_token_secret_abc" {
		t.Fatalf("Downloaders 字段不符: %v", dlCfg)
	}

	rawMS, ok, _ := env.db.GetConfig(ctx, "MediaServers")
	if !ok || len(rawMS.([]any)) != 1 {
		t.Fatalf("MediaServers 未正确落盘: %v", rawMS)
	}
	rawDirs, ok, _ := env.db.GetConfig(ctx, "Directories")
	if !ok || len(rawDirs.([]any)) != 1 {
		t.Fatalf("Directories 未正确落盘: %v", rawDirs)
	}

	rawNW, ok, _ := env.db.GetConfig(ctx, "NeoWarpConfig")
	if !ok || rawNW == nil {
		t.Fatalf("NeoWarpConfig 未落盘")
	}
	nwMap := rawNW.(map[string]any)
	if nwMap["enabled"] != true || nwMap["listen_addr"] != ":8197" || nwMap["upstream_url"] != "http://192.168.1.60:8096" {
		t.Fatalf("NeoWarpConfig 内容异常: %v", nwMap)
	}

	if _, found := env.filterEng.GetProfile("4K 影音收藏"); !found {
		t.Fatalf("FilterEngine 未热重载预设规则组 4K 影音收藏")
	}

	// 2. 验证 EventBus 热重载事件广播
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := slices.Contains(updatedKeys, "Downloaders") &&
			slices.Contains(updatedKeys, "MediaServers") &&
			slices.Contains(updatedKeys, "Directories") &&
			slices.Contains(updatedKeys, "NeoWarpConfig") &&
			slices.Contains(updatedKeys, "StructuredFilterProfiles") &&
			slices.Contains(updatedKeys, "SetupWizardState")
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	for _, wantKey := range []string{"PROXY_HOST", "TMDB_API_KEY", "Downloaders", "MediaServers", "Directories", "NeoWarpConfig", "StructuredFilterProfiles", "SetupWizardState"} {
		if !slices.Contains(updatedKeys, wantKey) {
			t.Fatalf("EventConfigUpdated 缺少热重载键 %s，实际=%v", wantKey, updatedKeys)
		}
	}
	mu.Unlock()

	// 3. 新设备再次登录必返回 wizard=false，且 GET summary 绝不泄露密钥明文
	tok2, wizard2 := loginAsAdminOnNewDevice(t, ts.URL)
	if wizard2 {
		t.Fatalf("提交完成向导后新设备登录应返回 wizard=false")
	}
	_, getRes := doWizardJSONReq(t, http.MethodGet, ts.URL+"/api/v1/system/setup-wizard", tok2, nil)
	summary := getRes["data"].(map[string]any)["summary"].(map[string]any)
	if summary["tmdb_api_key_configured"] != true {
		t.Fatalf("summary 应标记 tmdb_api_key_configured=true")
	}
	if summary["tmdb_api_key_masked"] == "tmdb_live_secret_123456" {
		t.Fatalf("summary 绝不能明文暴露 TMDB_API_KEY")
	}
}

func TestSetupWizard_AutoDetectExistingInstances(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, env *setupWizardTestEnv)
	}{
		{
			name: "存量已有下载器",
			setup: func(t *testing.T, env *setupWizardTestEnv) {
				_ = env.db.SetConfig(context.Background(), "Downloaders", []map[string]any{
					{"name": "qB", "type": "qbittorrent", "enabled": true, "config": map[string]any{"host": "http://127.0.0.1:8080"}},
				})
			},
		},
		{
			name: "存量已有媒体服务器",
			setup: func(t *testing.T, env *setupWizardTestEnv) {
				_ = env.db.SetConfig(context.Background(), "MediaServers", []map[string]any{
					{"name": "Emby", "type": "emby", "enabled": true, "config": map[string]any{"host": "http://127.0.0.1:8096"}},
				})
			},
		},
		{
			name: "存量已有整理目录",
			setup: func(t *testing.T, env *setupWizardTestEnv) {
				_ = env.db.SetConfig(context.Background(), "Directories", []map[string]any{
					{"name": "目录1", "storage": "local", "download_path": "/dl", "library_path": "/media"},
				})
			},
		},
		{
			name: "存量已有站点",
			setup: func(t *testing.T, env *setupWizardTestEnv) {
				if _, err := env.db.UpsertSite(context.Background(), &db.SiteRow{
					Name:     "DemoPT",
					Domain:   "demo.pt",
					URL:      "https://demo.pt",
					Pri:      1,
					IsActive: true,
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "存量已有整理历史",
			setup: func(t *testing.T, env *setupWizardTestEnv) {
				if _, err := env.db.Exec(context.Background(),
					`INSERT INTO transferhistory (src, dest, dest_storage, type, title, status, date) VALUES (?, ?, ?, ?, ?, ?, ?)`,
					"/dl/a.mkv", "/media/a.mkv", "local", "电影", "Demo", true, "2026-12-11 00:00:00",
				); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "开启高级模式 ADVANCED_MODE",
			setup: func(t *testing.T, env *setupWizardTestEnv) {
				_ = env.db.SetConfig(context.Background(), "Env:ADVANCED_MODE", true)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newSetupWizardTestEnv(t)
			defer env.cleanup()
			tc.setup(t, env)

			ts := httptest.NewServer(env.srv.Handler())
			defer ts.Close()

			tok, wizard := loginAsAdminOnNewDevice(t, ts.URL)
			if wizard {
				t.Fatalf("%s 场景登录应自动判定 wizard=false，实际=true", tc.name)
			}
			_, res := doWizardJSONReq(t, http.MethodGet, ts.URL+"/api/v1/system/setup-wizard", tok, nil)
			data := res["data"].(map[string]any)
			if data["completed"] != true || data["auto_detected"] != true {
				t.Fatalf("%s 场景 GET 应返回 completed=true, auto_detected=true，实际=%v", tc.name, data)
			}
		})
	}
}

func TestSetupWizard_LosslessMergePreservesMultiInstancesAndSecrets(t *testing.T) {
	env := newSetupWizardTestEnv(t)
	defer env.cleanup()
	ctx := context.Background()

	// 预置多实例与真实密钥/高阶字段
	_ = env.db.SetConfig(ctx, "Env:PROXY_HOST", "http://proxyuser:proxypass99@127.0.0.1:7890")
	_ = env.db.SetConfig(ctx, "Env:TMDB_API_KEY", "super_real_tmdb_key_999")
	_ = env.db.SetConfig(ctx, "Downloaders", []map[string]any{
		{
			"name":         "qB-Main",
			"type":         "qbittorrent",
			"default":      true,
			"enabled":      true,
			"path_mapping": [][]string{{"/downloads", "/host/downloads"}},
			"config": map[string]any{
				"host":       "http://10.0.0.1:8080",
				"username":   "admin",
				"password":   "qb_real_password_123",
				"sequential": true,
			},
		},
		{
			"name":    "TR-Seed",
			"type":    "transmission",
			"enabled": true,
			"config": map[string]any{
				"host":     "http://10.0.0.2:9091",
				"username": "truser",
				"password": "tr_real_password_456",
			},
		},
	})
	_ = env.db.SetConfig(ctx, "MediaServers", []map[string]any{
		{
			"name":           "Emby-Main",
			"type":           "emby",
			"enabled":        true,
			"sync_libraries": []string{"电影"},
			"config": map[string]any{
				"host":   "http://10.0.0.5:8096",
				"apikey": "emby_real_key_777",
			},
		},
		{
			"name":    "Plex-Backup",
			"type":    "plex",
			"enabled": true,
			"config": map[string]any{
				"host":  "http://10.0.0.6:32400",
				"token": "plex_real_token_888",
			},
		},
	})
	_ = env.db.SetConfig(ctx, "NeoWarpConfig", map[string]any{
		"enabled":                false,
		"listen_addr":            ":8097",
		"server_type":            "emby",
		"upstream_url":           "http://10.0.0.5:8096",
		"trusted_proxies":        []string{"10.0.0.0/8"},
		"client_filter_mode":     "blacklist",
		"client_filter_patterns": []string{"Infuse"},
	})
	_ = env.db.SetConfig(ctx, "StructuredFilterProfiles", []domain.StructuredFilterProfile{
		{
			Name:            "我的自定义规则",
			Enabled:         true,
			UpgradeMinDelta: 30,
		},
	})

	ts := httptest.NewServer(env.srv.Handler())
	defer ts.Close()

	tok, _ := loginAsAdminOnNewDevice(t, ts.URL)
	_, getRes := doWizardJSONReq(t, http.MethodGet, ts.URL+"/api/v1/system/setup-wizard", tok, nil)
	summary := getRes["data"].(map[string]any)["summary"].(map[string]any)
	echoedProxy := summary["proxy_host"].(string)
	if strings.Contains(echoedProxy, "proxypass99") {
		t.Fatalf("GET summary 代理账密未脱敏: %s", echoedProxy)
	}

	// 在向导中仅修改 qB-Main 地址、新增 Jellyfin-Guest、改 NeoWarp 端口、启用动漫预设；回传脱敏代理和掩码密码
	savePayload := map[string]any{
		"proxy_host":   echoedProxy,
		"tmdb_api_key": "",
		"downloader": map[string]any{
			"name":     "qB-Main",
			"type":     "qbittorrent",
			"host":     "http://10.0.0.11:8080",
			"password": "******",
		},
		"media_server": map[string]any{
			"name":   "Jellyfin-Guest",
			"type":   "jellyfin",
			"host":   "http://10.0.0.8:8096",
			"apikey": "jf_new_key_123",
		},
		"neowarp": map[string]any{
			"enabled": true,
			"port":    8297,
		},
		"filter_preset": "anime",
	}
	status, saveRes := doWizardJSONReq(t, http.MethodPost, ts.URL+"/api/v1/system/setup-wizard", tok, savePayload)
	if status != http.StatusOK || saveRes["success"] != true {
		t.Fatalf("无损合并提交失败: status=%d body=%v", status, saveRes)
	}

	// 验证代理密码与 TMDB Key 均未丢失
	if got := env.cfg.GetString(ctx, "PROXY_HOST", ""); got != "http://proxyuser:proxypass99@127.0.0.1:7890" {
		t.Fatalf("PROXY_HOST 原密码被覆盖或篡改: %q", got)
	}
	if got := env.cfg.GetString(ctx, "TMDB_API_KEY", ""); got != "super_real_tmdb_key_999" {
		t.Fatalf("TMDB_API_KEY 被意外清空: %q", got)
	}

	// 验证 Downloaders 保留双实例、qB-Main 保留真实密码与路径映射/sequential、仅更新 host
	rawDL, _, _ := env.db.GetConfig(ctx, "Downloaders")
	dlList := rawDL.([]any)
	if len(dlList) != 2 {
		t.Fatalf("Downloaders 数量被破坏，期望 2 实际=%d", len(dlList))
	}
	qb := dlList[0].(map[string]any)
	qbCfg := qb["config"].(map[string]any)
	if qbCfg["host"] != "http://10.0.0.11:8080" || qbCfg["password"] != "qb_real_password_123" || qbCfg["sequential"] != true {
		t.Fatalf("qB-Main 无损合并失败: %v", qb)
	}
	trCfg := dlList[1].(map[string]any)["config"].(map[string]any)
	if trCfg["password"] != "tr_real_password_456" {
		t.Fatalf("TR-Seed 密码被破坏: %v", trCfg)
	}

	// 验证 MediaServers 保留原 2 实例 + 新增 Jellyfin-Guest
	rawMS, _, _ := env.db.GetConfig(ctx, "MediaServers")
	msList := rawMS.([]any)
	if len(msList) != 3 {
		t.Fatalf("MediaServers 数量期望 3，实际=%d", len(msList))
	}
	if msList[0].(map[string]any)["config"].(map[string]any)["apikey"] != "emby_real_key_777" {
		t.Fatalf("Emby-Main 密钥被破坏")
	}
	if msList[1].(map[string]any)["config"].(map[string]any)["token"] != "plex_real_token_888" {
		t.Fatalf("Plex-Backup 令牌被破坏")
	}

	// 验证 NeoWarpConfig 保留高级字段
	rawNW, _, _ := env.db.GetConfig(ctx, "NeoWarpConfig")
	nw := rawNW.(map[string]any)
	if nw["enabled"] != true || nw["listen_addr"] != ":8297" || nw["client_filter_mode"] != "blacklist" {
		t.Fatalf("NeoWarpConfig 无损保留失败: %v", nw)
	}

	// 验证 StructuredFilterProfiles 保留自定义规则并追加「动漫番剧」
	profiles := api.LoadStructuredFilterProfiles(ctx, env.db)
	if len(profiles) != 2 || profiles[0].Name != "我的自定义规则" || profiles[1].Name != "动漫番剧" {
		t.Fatalf("StructuredFilterProfiles 无损保留失败: %+v", profiles)
	}
}

func TestSetupWizard_LegacySettingCompatibilityAndTargetProbe(t *testing.T) {
	env := newSetupWizardTestEnv(t)
	defer env.cleanup()

	// 模拟本地 qBittorrent 5.x 与 Emby 测试服务
	mockQB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/app/version" {
			if r.Header.Get("Authorization") != "Bearer qb5_probe_key" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("v5.0.3"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockQB.Close()

	mockEmby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/Users"):
			_, _ = w.Write([]byte(`[{"Id":"u1","Name":"admin","Policy":{"IsAdministrator":true}}]`))
		case strings.HasSuffix(r.URL.Path, "/Users/u1/Views"):
			_, _ = w.Write([]byte(`{"Items":[{"Id":"lib1","ServerId":"s1","Name":"电影","CollectionType":"movies"}]}`))
		case strings.HasSuffix(r.URL.Path, "/Library/VirtualFolders/Query"):
			_, _ = w.Write([]byte(`{"Items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockEmby.Close()

	ts := httptest.NewServer(env.srv.Handler())
	defer ts.Close()

	tok, wizard := loginAsAdminOnNewDevice(t, ts.URL)
	if !wizard {
		t.Fatalf("全新库期望 wizard=true")
	}

	// 1. 测试未保存前直接调用 /system/setup-wizard/test 检测 qB 5.x 与 Emby
	stDL, resDL := doWizardJSONReq(t, http.MethodPost, ts.URL+"/api/v1/system/setup-wizard/test", tok, map[string]any{
		"kind":   "downloader",
		"type":   "qbittorrent",
		"host":   mockQB.URL,
		"apikey": "qb5_probe_key",
	})
	if stDL != http.StatusOK || resDL["success"] != true {
		t.Fatalf("qBittorrent 连通性测试失败: status=%d body=%v", stDL, resDL)
	}

	stMS, resMS := doWizardJSONReq(t, http.MethodPost, ts.URL+"/api/v1/system/setup-wizard/test", tok, map[string]any{
		"kind":   "mediaserver",
		"type":   "emby",
		"host":   mockEmby.URL,
		"apikey": "emby_probe_key",
	})
	if stMS != http.StatusOK || resMS["success"] != true {
		t.Fatalf("Emby 连通性测试失败: status=%d body=%v", stMS, resMS)
	}

	// 2. 老前端仍调用 POST /api/v1/system/setting/SetupWizard 时，应自动同步写入 SetupWizardState
	stLegacy, resLegacy := doWizardJSONReq(t, http.MethodPost, ts.URL+"/api/v1/system/setting/SetupWizard", tok, map[string]any{
		"proxy_host": "",
	})
	if stLegacy != http.StatusOK || resLegacy["success"] != true {
		t.Fatalf("旧端点 POST /system/setting/SetupWizard 失败: status=%d body=%v", stLegacy, resLegacy)
	}

	_, wizardAfterLegacy := loginAsAdminOnNewDevice(t, ts.URL)
	if wizardAfterLegacy {
		t.Fatalf("兼容写入旧 SetupWizard 后新设备登录必须返回 wizard=false")
	}

	// 3. 验证仅有历史非空 SetupWizard（无 SetupWizardState）时自动判定已完成；显式 completed:false 则仍弹出
	envLegacy := newSetupWizardTestEnv(t)
	defer envLegacy.cleanup()
	_ = envLegacy.db.SetConfig(context.Background(), "SetupWizard", map[string]any{"proxy_host": "http://127.0.0.1:7890"})
	tsLegacy := httptest.NewServer(envLegacy.srv.Handler())
	defer tsLegacy.Close()
	if _, wiz := loginAsAdminOnNewDevice(t, tsLegacy.URL); wiz {
		t.Fatalf("历史非空 SetupWizard map 未显式 completed:false 时应判定 wizard=false")
	}
	_ = envLegacy.db.SetConfig(context.Background(), "SetupWizard", map[string]any{"completed": false})
	if _, wiz := loginAsAdminOnNewDevice(t, tsLegacy.URL); !wiz {
		t.Fatalf("历史 SetupWizard 显式 completed:false 且无存量数据时应返回 wizard=true")
	}
}
