package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func newTestServer(t *testing.T) (*api.Server, *logging.Manager, *db.DB, func()) {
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
		SecretKey:                        "integration_test_secret_key_001",
		ResourceSecretKey:                "integration_test_res_secret_001",
		APIToken:                         "integration_global_api_token",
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
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	srv := api.NewServer(api.Dependencies{
		Config: cfgMgr,
		DB:     database,
		Logs:   logMgr,
		Cache:  lru,
		Bus:    bus,
		Auth:   authSvc,
	})
	cleanup := func() {
		bus.Close()
		_ = logMgr.Close(context.Background())
		_ = database.Close()
	}
	return srv, logMgr, database, cleanup
}

func TestPhase1APIEndToEnd(t *testing.T) {
	srv, logMgr, _, cleanup := newTestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 公开健康检查与占位 SPA 托管
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz 失败: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	spaResp, err := http.Get(ts.URL + "/settings")
	if err != nil || spaResp.StatusCode != http.StatusOK || !strings.Contains(spaResp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("SPA fallback 失败: %v %v", spaResp, err)
	}
	spaResp.Body.Close()

	// 2. 确认无 Cirvel 兼容路由（404）且 mpm_ 令牌调用普通 REST 硬拦截 403
	cirvelResp, _ := http.Get(ts.URL + "/api/v1/compat/muvyo")
	if cirvelResp.StatusCode != http.StatusNotFound {
		t.Fatalf("严禁存在 Cirvel 兼容路由，实际状态码=%d", cirvelResp.StatusCode)
	}
	cirvelResp.Body.Close()

	mpmReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/user/current", nil)
	mpmReq.Header.Set("Authorization", "Bearer mpm_personal_secret_token_xyz")
	mpmResp, err := http.DefaultClient.Do(mpmReq)
	if err != nil || mpmResp.StatusCode != http.StatusForbidden {
		t.Fatalf("mpm_ 令牌调用普通 REST 必须硬拦截 403，实际=%d err=%v", mpmResp.StatusCode, err)
	}
	mpmResp.Body.Close()

	// 3. 登录获取 HS256 JWT 与 MoviePilot resource Cookie
	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "Admin@2026!")
	loginResp, err := http.PostForm(ts.URL+"/api/v1/login/access-token", form)
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("登录失败: status=%d err=%v", loginResp.StatusCode, err)
	}
	var loginBody struct {
		AccessToken string `json:"access_token"`
		UserName    string `json:"user_name"`
		SuperUser   bool   `json:"super_user"`
	}
	_ = json.NewDecoder(loginResp.Body).Decode(&loginBody)
	loginResp.Body.Close()
	if loginBody.AccessToken == "" || loginBody.UserName != "admin" || !loginBody.SuperUser {
		t.Fatalf("登录响应异常: %+v", loginBody)
	}

	// 4. API_TOKEN 严禁访问交互式敏感管理端点（/api/v1/system/env 返回 403）
	apiTokReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/env", nil)
	apiTokReq.Header.Set("X-API-KEY", "integration_global_api_token")
	apiTokResp, _ := http.DefaultClient.Do(apiTokReq)
	if apiTokResp.StatusCode != http.StatusForbidden {
		t.Fatalf("API_TOKEN 应禁止读取 /system/env，实际=%d", apiTokResp.StatusCode)
	}
	apiTokResp.Body.Close()

	// 5. 管理员 JWT 读取 /system/env 与 /system/settings/domains
	doAuthReq := func(method, path string, body any) *http.Response {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+loginBody.AccessToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s 失败: %v", method, path, err)
		}
		return res
	}

	envResp := doAuthReq(http.MethodGet, "/api/v1/system/env", nil)
	if envResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /system/env 失败: %d", envResp.StatusCode)
	}
	var envMaskedBody struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(envResp.Body).Decode(&envMaskedBody)
	envResp.Body.Close()
	if envMaskedBody.Data["API_TOKEN"] == "integration_global_api_token" {
		t.Fatalf("默认 GET /system/env 应对 API_TOKEN 脱敏，实际=%v", envMaskedBody.Data["API_TOKEN"])
	}

	envRevealResp := doAuthReq(http.MethodGet, "/api/v1/system/env?reveal=tokens", nil)
	if envRevealResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /system/env?reveal=tokens 失败: %d", envRevealResp.StatusCode)
	}
	var envRevealBody struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(envRevealResp.Body).Decode(&envRevealBody)
	envRevealResp.Body.Close()
	if envRevealBody.Data["API_TOKEN"] != "integration_global_api_token" {
		t.Fatalf("GET /system/env?reveal=tokens 应返回 API_TOKEN 原文，实际=%v", envRevealBody.Data["API_TOKEN"])
	}

	// 6. NeoLog v2 全链路接口测试（scopes / 动态调级 PUT /logging/level / trace 聚合 / Fetch-SSE stream）
	lvlResp := doAuthReq(http.MethodPut, "/api/v1/system/logging/level", map[string]any{
		"scope":       domain.ScopeCloud115,
		"level":       "DEBUG",
		"ttl_minutes": 15,
	})
	if lvlResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /logging/level 失败: %d", lvlResp.StatusCode)
	}
	lvlResp.Body.Close()

	traceCtx := logging.WithTraceID(context.Background(), "tr-e2e-777")
	logMgr.Logger(domain.ScopeCloud115).DebugContext(traceCtx, "115 debug probe event", "pick_code", "pk01")
	logMgr.Logger(domain.ScopeTransfer).InfoContext(traceCtx, "transfer complete", "transfer_id", 99)

	traceResp := doAuthReq(http.MethodGet, "/api/v1/system/logging/trace/tr-e2e-777", nil)
	var traceBody struct {
		Count int `json:"count"`
	}
	_ = json.NewDecoder(traceResp.Body).Decode(&traceBody)
	traceResp.Body.Close()
	if traceBody.Count != 2 {
		t.Fatalf("GET /logging/trace 期望 2 条，实际=%d", traceBody.Count)
	}

	// Fetch-SSE 实时事件流验证（携带 Authorization Bearer + event: batch）
	sseCtx, cancelSSE := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelSSE()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/system/logging/stream?scope=cloud115&initial_limit=10", nil)
	sseReq.Header.Set("Authorization", "Bearer "+loginBody.AccessToken)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /logging/stream 失败: resp=%v err=%v", sseResp, err)
	}
	scanner := bufio.NewScanner(sseResp.Body)
	gotBatchEvent := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "event: batch" {
			gotBatchEvent = true
			break
		}
	}
	cancelSSE()
	sseResp.Body.Close()
	if !gotBatchEvent {
		t.Fatalf("SSE 未收到 event: batch 帧")
	}

	// 7. 仪表盘接口与全局 API_TOKEN 端点测试
	statResp := doAuthReq(http.MethodGet, "/api/v1/dashboard/statistic", nil)
	if statResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /dashboard/statistic 失败: %d", statResp.StatusCode)
	}
	statResp.Body.Close()

	stat2Resp, _ := http.Get(ts.URL + "/api/v1/dashboard/statistic2?token=integration_global_api_token")
	if stat2Resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /dashboard/statistic2 失败: %d", stat2Resp.StatusCode)
	}
	stat2Resp.Body.Close()

	// 8. 嵌套结构化配置脱敏回显与回写保留原密钥端到端验证（MediaServers / Notifications）
	saveMSResp := doAuthReq(http.MethodPost, "/api/v1/system/setting/MediaServers", []map[string]any{
		{
			"name": "Emby-Prod",
			"type": "emby",
			"config": map[string]any{
				"host":   "http://192.168.2.110:8096",
				"apikey": "emby_super_real_apikey_9988",
			},
		},
	})
	if saveMSResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /system/setting/MediaServers 失败: %d", saveMSResp.StatusCode)
	}
	saveMSResp.Body.Close()

	getMSResp := doAuthReq(http.MethodGet, "/api/v1/system/setting/MediaServers", nil)
	var msBody struct {
		Data struct {
			Value []map[string]any `json:"value"`
		} `json:"data"`
	}
	_ = json.NewDecoder(getMSResp.Body).Decode(&msBody)
	getMSResp.Body.Close()
	gotAPIKey := msBody.Data.Value[0]["config"].(map[string]any)["apikey"].(string)
	if gotAPIKey != "em******88" || strings.Contains(gotAPIKey, "real_apikey") {
		t.Fatalf("GET /system/setting/MediaServers 嵌套 apikey 必须脱敏，实际=%q", gotAPIKey)
	}

	// 模拟前端回传掩码 apikey 同时更新 host，校验后端保留真实密钥
	resaveResp := doAuthReq(http.MethodPost, "/api/v1/system/setting/MediaServers", []map[string]any{
		{
			"name": "Emby-Prod",
			"type": "emby",
			"config": map[string]any{
				"host":   "http://192.168.2.110:8097",
				"apikey": gotAPIKey,
			},
		},
	})
	resaveResp.Body.Close()

	// 直接核验 DB 内真实值未被星号覆盖且新 host 已保存
	rawStored, ok, err := srv.Deps().DB.GetConfig(context.Background(), "MediaServers")
	if err != nil || !ok {
		t.Fatalf("读取 DB MediaServers 失败: %v", err)
	}
	storedCfg := rawStored.([]any)[0].(map[string]any)["config"].(map[string]any)
	if storedCfg["apikey"] != "emby_super_real_apikey_9988" || storedCfg["host"] != "http://192.168.2.110:8097" {
		t.Fatalf("回写合并未正确保留原密钥或更新 host: %+v", storedCfg)
	}

	// 9. 交互式超管 ?reveal=1 / ?reveal=all 原文回显 & COOKIECLOUD_HOST 不误脱敏验证
	revealMSResp := doAuthReq(http.MethodGet, "/api/v1/system/setting/MediaServers?reveal=1", nil)
	var msRevealBody struct {
		Data struct {
			Value []map[string]any `json:"value"`
		} `json:"data"`
	}
	_ = json.NewDecoder(revealMSResp.Body).Decode(&msRevealBody)
	revealMSResp.Body.Close()
	if got := msRevealBody.Data.Value[0]["config"].(map[string]any)["apikey"].(string); got != "emby_super_real_apikey_9988" {
		t.Fatalf("GET /system/setting/MediaServers?reveal=1 应返回真实 apikey，实际=%q", got)
	}

	saveCCResp := doAuthReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"COOKIECLOUD_HOST":     "https://cc.example.com",
		"COOKIECLOUD_KEY":      "cc-uuid-1234567890",
		"COOKIECLOUD_PASSWORD": "cc-secret-password",
	})
	saveCCResp.Body.Close()

	getEnvDefault := doAuthReq(http.MethodGet, "/api/v1/system/env", nil)
	var envDefBody struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(getEnvDefault.Body).Decode(&envDefBody)
	getEnvDefault.Body.Close()
	if envDefBody.Data["COOKIECLOUD_HOST"] != "https://cc.example.com" {
		t.Fatalf("COOKIECLOUD_HOST 不应被误脱敏，实际=%v", envDefBody.Data["COOKIECLOUD_HOST"])
	}

	getEnvReveal := doAuthReq(http.MethodGet, "/api/v1/system/env?reveal=all", nil)
	var envRevBody struct {
		Data map[string]any `json:"data"`
	}
	_ = json.NewDecoder(getEnvReveal.Body).Decode(&envRevBody)
	getEnvReveal.Body.Close()
	if envRevBody.Data["COOKIECLOUD_KEY"] != "cc-uuid-1234567890" || envRevBody.Data["COOKIECLOUD_PASSWORD"] != "cc-secret-password" {
		t.Fatalf("GET /system/env?reveal=all 应返回 CookieCloud 原文，实际=%v / %v", envRevBody.Data["COOKIECLOUD_KEY"], envRevBody.Data["COOKIECLOUD_PASSWORD"])
	}
	if _, leaked := envRevBody.Data["SECRET_KEY"]; leaked {
		t.Fatalf("GET /system/env?reveal=all 仍严禁返回 SECRET_KEY")
	}

	createSiteResp := doAuthReq(http.MethodPost, "/api/v1/site?reveal=1", map[string]any{
		"name":   "DemoPT",
		"domain": "demo.pt",
		"url":    "https://demo.pt",
		"cookie": "c_secure_uid=10086; c_secure_pass=real_cookie_secret",
	})
	createSiteResp.Body.Close()
	listSitesReveal := doAuthReq(http.MethodGet, "/api/v1/site?reveal=1", nil)
	var sitesRev []map[string]any
	_ = json.NewDecoder(listSitesReveal.Body).Decode(&sitesRev)
	listSitesReveal.Body.Close()
	if len(sitesRev) == 0 || sitesRev[0]["cookie"] != "c_secure_uid=10086; c_secure_pass=real_cookie_secret" {
		t.Fatalf("GET /api/v1/site?reveal=1 交互式超管应返回真实 Cookie，实际=%+v", sitesRev)
	}
}
