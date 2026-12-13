package api_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

// TestWorkflowActionsSanitizePreserveAndLexTokens 验证 P1-1 & P2-4：
// 1. GET /api/v1/workflow 与 GET /api/v1/workflow/{id} 对 row.Actions 深度脱敏，绝不泄漏明文凭据；
// 2. meta_info.tokens 词法数组及结构化切片不被误替换为 "******"；
// 3. PUT /api/v1/workflow/{id} 收到前端回传的 "******" 掩码时，按 action id（兜底按索引）保留数据库原真实密钥。
func TestWorkflowActionsSanitizePreserveAndLexTokens(t *testing.T) {
	srv, database, _, _, _, cleanup := newUnraidAuditAPIServer(t, nil)
	defer cleanup()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	jwt := loginAdminJWT(t, ts.URL)
	ctx := context.Background()

	origRow, err := database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "cred-and-tokens-wf",
		TriggerType: "timer",
		State:       "W",
		Actions: []any{
			map[string]any{
				"id":   "act-1",
				"type": "InvokeWebhookAction",
				"data": map[string]any{
					"label":       "before",
					"api_key":     "REAL_API_KEY_9988",
					"token":       "REAL_BEARER_TOKEN_7766",
					"password":    "REAL_PASS_5544",
					"site_cookie": "uid=1; pass=REAL_COOKIE_3322",
					"url":         "https://pt.example.com/rss.php?passkey=REAL_PASSKEY_1100&cat=1",
					"meta_info": map[string]any{
						"tokens": []any{"Spy", "x", "Family", "1080p"},
					},
					"auth_tokens": []any{
						map[string]any{"name": "primary", "token": "NESTED_SECRET_AAA"},
					},
				},
			},
			map[string]any{
				"type": "FallbackIndexAction",
				"data": map[string]any{
					"secret": "INDEX_FALLBACK_SECRET_ZZZ",
					"note":   "old-note",
				},
			},
		},
		Context: map[string]any{
			"meta_info": map[string]any{
				"tokens": []any{"Dune", "2024", "2160p"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 列表接口（默认 & include_details=true）与详情接口均不得泄漏明文凭据，且不得误伤 meta_info.tokens
	for _, endpoint := range []string{
		"/api/v1/workflow",
		"/api/v1/workflow?include_details=true",
		"/api/v1/workflow/" + itoa64(origRow.ID),
	} {
		resp, body := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, endpoint, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s 状态异常: %d %s", endpoint, resp.StatusCode, string(body))
		}
		text := string(body)
		for _, leak := range []string{
			"REAL_API_KEY_9988",
			"REAL_BEARER_TOKEN_7766",
			"REAL_PASS_5544",
			"REAL_COOKIE_3322",
			"REAL_PASSKEY_1100",
			"NESTED_SECRET_AAA",
			"INDEX_FALLBACK_SECRET_ZZZ",
		} {
			if strings.Contains(text, leak) {
				t.Fatalf("GET %s 泄漏明文凭据 %q: %s", endpoint, leak, text)
			}
		}
	}

	// 精确解析详情 JSON 检查脱敏结果与词法数组完好性
	_, detailBody := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, "/api/v1/workflow/"+itoa64(origRow.ID), nil)
	var detailRow db.WorkflowRow
	if err := json.Unmarshal(detailBody, &detailRow); err != nil {
		t.Fatalf("解析工作流详情失败: %v", err)
	}
	act0 := detailRow.Actions[0].(map[string]any)
	data0 := act0["data"].(map[string]any)
	if data0["api_key"] != "******" || data0["token"] != "******" || data0["password"] != "******" || data0["site_cookie"] != "******" {
		t.Fatalf("Actions[0].data 凭据未正确掩码: %+v", data0)
	}
	if !strings.Contains(data0["url"].(string), "passkey=******") {
		t.Fatalf("Actions[0].data.url passkey 未正确掩码: %v", data0["url"])
	}
	metaInfo := data0["meta_info"].(map[string]any)
	toks, ok := metaInfo["tokens"].([]any)
	if !ok || len(toks) != 4 || toks[0] != "Spy" || toks[3] != "1080p" {
		t.Fatalf("meta_info.tokens 词法数组被误伤: %#v", metaInfo["tokens"])
	}
	authToks, ok := data0["auth_tokens"].([]any)
	if !ok || len(authToks) != 1 {
		t.Fatalf("结构化切片 auth_tokens 不应被整体替换为星号: %#v", data0["auth_tokens"])
	}
	if authToks[0].(map[string]any)["token"] != "******" || authToks[0].(map[string]any)["name"] != "primary" {
		t.Fatalf("结构化切片内部标量 token 应被脱敏、非敏感字段保留: %#v", authToks[0])
	}
	ctxMeta := detailRow.Context["meta_info"].(map[string]any)
	if ctxToks, ok := ctxMeta["tokens"].([]any); !ok || len(ctxToks) != 3 || ctxToks[0] != "Dune" {
		t.Fatalf("context.meta_info.tokens 被误伤: %#v", ctxMeta["tokens"])
	}

	// 2. 前端带着掩码占位符提交 PUT 更新（故意修改普通字段，并保持 act-1 按 id 匹配、无 id 项兜底按索引匹配）
	putPayload := map[string]any{
		"name":         "cred-and-tokens-wf",
		"trigger_type": "timer",
		"actions": []any{
			map[string]any{
				"id":   "act-1",
				"type": "InvokeWebhookAction",
				"data": map[string]any{
					"label":       "after-edited",
					"api_key":     "******",
					"token":       "******",
					"password":    "******",
					"site_cookie": "******",
					"url":         "https://pt.example.com/rss.php?passkey=******&cat=1",
					"meta_info": map[string]any{
						"tokens": []any{"Spy", "x", "Family", "1080p"},
					},
					"auth_tokens": []any{
						map[string]any{"name": "primary", "token": "******"},
					},
				},
			},
			map[string]any{
				"type": "FallbackIndexAction",
				"data": map[string]any{
					"secret": "******",
					"note":   "new-note",
				},
			},
		},
	}
	putResp, putBody := doAdminJSONReq(t, ts.URL, jwt, http.MethodPut, "/api/v1/workflow/"+itoa64(origRow.ID), putPayload)
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT workflow 失败: %d %s", putResp.StatusCode, string(putBody))
	}

	// 3. 回读数据库原始行：确认真实密钥全部保留、非敏感修改生效
	persisted, err := database.GetWorkflowByID(ctx, origRow.ID)
	if err != nil || persisted == nil {
		t.Fatalf("回读工作流失败: %v", err)
	}
	pData0 := persisted.Actions[0].(map[string]any)["data"].(map[string]any)
	if pData0["label"] != "after-edited" {
		t.Fatalf("普通字段修改未生效: %v", pData0["label"])
	}
	if pData0["api_key"] != "REAL_API_KEY_9988" ||
		pData0["token"] != "REAL_BEARER_TOKEN_7766" ||
		pData0["password"] != "REAL_PASS_5544" ||
		pData0["site_cookie"] != "uid=1; pass=REAL_COOKIE_3322" ||
		pData0["url"] != "https://pt.example.com/rss.php?passkey=REAL_PASSKEY_1100&cat=1" {
		t.Fatalf("PUT 覆盖了既有真实密钥: %+v", pData0)
	}
	pAuthToks := pData0["auth_tokens"].([]any)
	if pAuthToks[0].(map[string]any)["token"] != "NESTED_SECRET_AAA" {
		t.Fatalf("嵌套切片真实密钥被掩码覆盖: %+v", pAuthToks[0])
	}
	pData1 := persisted.Actions[1].(map[string]any)["data"].(map[string]any)
	if pData1["secret"] != "INDEX_FALLBACK_SECRET_ZZZ" || pData1["note"] != "new-note" {
		t.Fatalf("兜底按索引匹配的 action 真实密钥未保留或 note 未更新: %+v", pData1)
	}
}

// TestStrmMappingsSameRequestStagingPrefixesGuard 验证 P1-3：
// 同一次 POST /api/v1/cloud/strm/mappings 请求里同时新增 staging_prefixes 与指向该前缀的 custom_mappings 时，
// 必须按本次生效的 staging_prefixes 拦截，绝不能绕过校验写入数据库。
func TestStrmMappingsSameRequestStagingPrefixesGuard(t *testing.T) {
	srv, _, _, _, _, cleanup := newUnraidAuditAPIServer(t, nil)
	defer cleanup()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	jwt := loginAdminJWT(t, ts.URL)

	// 同请求把 /CustomTemp 设为中转目录，同时试图将 /CustomTemp/Movies 添加为 STRM 同步目录
	resp, body := doAdminJSONReq(t, ts.URL, jwt, http.MethodPost, "/api/v1/cloud/strm/mappings", map[string]any{
		"staging_prefixes": []string{"/CustomTemp"},
		"custom_mappings": []strm.SyncMapping{
			{CloudDir: "/CustomTemp/Movies", Enabled: true},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /cloud/strm/mappings HTTP 异常: %d %s", resp.StatusCode, string(body))
	}
	var res api.APIResponse
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Success || !strings.Contains(res.Message, "禁止将中转目录") {
		t.Fatalf("应拦截同请求新增的 staging_prefixes 中转目录，实际=%+v", res)
	}

	// 同请求使用合法媒体目录应允许保存
	resp2, body2 := doAdminJSONReq(t, ts.URL, jwt, http.MethodPost, "/api/v1/cloud/strm/mappings", map[string]any{
		"staging_prefixes": []string{"/CustomTemp"},
		"custom_mappings": []strm.SyncMapping{
			{CloudDir: "/media/Movies", Enabled: true},
		},
	})
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST 合法映射 HTTP 异常: %d %s", resp2.StatusCode, string(body2))
	}
	var res2 api.APIResponse
	_ = json.Unmarshal(body2, &res2)
	if !res2.Success {
		t.Fatalf("合法目录映射保存失败: %+v", res2)
	}
}

func newRichAuditAPIServer(t *testing.T, siteChain *chain.SiteChain, filterEng *filter.Engine) (*api.Server, *db.DB, *config.Manager, func()) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3802,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "rich_audit_secret_001",
		ResourceSecretKey:                "rich_audit_res_001",
		APIToken:                         "rich_audit_api_token_001",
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
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.New(32)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}
	srv := api.NewServer(api.Dependencies{
		Config:       cfgMgr,
		DB:           database,
		Logs:         logMgr,
		Cache:        cache.NewShardedLRU(128, 4),
		Bus:          bus,
		Auth:         authSvc,
		SiteChain:    siteChain,
		Recognizer:   metainfo.NewEngine(metainfo.ParseOptions{}),
		Filter:       filterEng,
		FilterEngine: filterEng,
	})
	cleanup := func() {
		bus.Close()
		_ = logMgr.Close(context.Background())
		_ = database.Close()
	}
	return srv, database, cfgMgr, cleanup
}

// TestSiteLivenessCustomPublicSitePassesPublicRSSRender 验证 P2-1：
// GET /api/v1/site/test/{id} 补齐 Public/RSS/Render 后，自定义公开站（不在内置 bundle、无 Cookie）测活走公开 HTTP 探活成功。
func TestSiteLivenessCustomPublicSitePassesPublicRSSRender(t *testing.T) {
	var hits atomic.Int32
	pubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>ok</html>"))
	}))
	defer pubSrv.Close()

	// 即使挂载了空 BundleRegistry + UserDataEngine，Public=true 的自定义公开站也必须走 probePublicSite 成功
	reg, err := indexer.NewBundleRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	udEng := indexer.NewUserDataEngine(nil)
	sc := chain.NewSiteChain(reg, nil, nil, udEng, nil)
	sc.SetHTTPClient(pubSrv.Client())

	srv, database, _, cleanup := newRichAuditAPIServer(t, sc, nil)
	defer cleanup()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	jwt := loginAdminJWT(t, ts.URL)

	siteRow, err := database.UpsertSite(context.Background(), &db.SiteRow{
		Name:     "MyCustomPublic",
		Domain:   "custom-public.example.local",
		URL:      pubSrv.URL,
		RSS:      pubSrv.URL + "/rss.xml",
		Public:   1,
		Render:   1,
		IsActive: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, body := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, "/api/v1/site/test/"+itoa64(siteRow.ID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /site/test 状态异常: %d %s", resp.StatusCode, string(body))
	}
	var res api.APIResponse
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Success {
		t.Fatalf("自定义公开站测活应成功，实际=%+v", res)
	}
	if hits.Load() == 0 {
		t.Fatalf("自定义公开站测活未实际发起 HTTP 探活请求")
	}
}

// TestRuleTestAndPKPromoAndDefaultSeeders 验证 P2-2 & P3-2：
// 1. 单条 ruletest 默认 DownloadVolumeFactor=1.0（非免费）且默认 seeders=10，不被 min_seeders>=1 误拦，同时支持 seeders / free_percent 覆盖；
// 2. 规则 PK 正确按 free_percent（0/50/100）计算 DownloadVolumeFactor（1.0/0.5/0.0）与 Freeleech 标签。
func TestRuleTestAndPKPromoAndDefaultSeeders(t *testing.T) {
	profiles := []domain.StructuredFilterProfile{
		{
			Name:    "min_seeders_only",
			Enabled: true,
			L1:      domain.L1HardGates{MinSeeders: 5},
			L2Tiers: []domain.L2QualityTier{{Name: "any"}},
		},
		{
			Name:    "free_required",
			Enabled: true,
			L1:      domain.L1HardGates{RequireFreeleech: true},
			L2Tiers: []domain.L2QualityTier{{Name: "any"}},
		},
	}
	filterEng := filter.NewEngine(profiles)

	srv, _, _, cleanup := newRichAuditAPIServer(t, nil, filterEng)
	defer cleanup()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	jwt := loginAdminJWT(t, ts.URL)

	title := url.QueryEscape("Dune.Part.Two.2024.2160p.WEB-DL.H265-TEST")

	// 1. 未传 seeders 时默认 10 >= min_seeders(5) -> 必须通过
	_, b1 := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, "/api/v1/system/ruletest?title="+title+"&rulegroup_name=min_seeders_only", nil)
	var r1 struct {
		Success bool `json:"success"`
		Data    struct {
			Matched bool `json:"matched"`
		} `json:"data"`
	}
	_ = json.Unmarshal(b1, &r1)
	if !r1.Success || !r1.Data.Matched {
		t.Fatalf("ruletest 默认 seeders=10 应通过 min_seeders=5，实际=%s", string(b1))
	}

	// 显式传 seeders=2 < 5 -> 必须被拦截
	_, b2 := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, "/api/v1/system/ruletest?title="+title+"&rulegroup_name=min_seeders_only&seeders=2", nil)
	var r2 struct {
		Data struct {
			Matched bool `json:"matched"`
		} `json:"data"`
	}
	_ = json.Unmarshal(b2, &r2)
	if r2.Data.Matched {
		t.Fatalf("ruletest seeders=2 应被 min_seeders=5 拦截，实际=%s", string(b2))
	}

	// 2. 单条 ruletest 默认 DownloadVolumeFactor=1.0（普通种），遇到 RequireFreeleech 必须拦截；传 free_percent=100 时必须通过
	_, b3 := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, "/api/v1/system/ruletest?title="+title+"&rulegroup_name=free_required", nil)
	var r3 struct {
		Data struct {
			Matched bool `json:"matched"`
		} `json:"data"`
	}
	_ = json.Unmarshal(b3, &r3)
	if r3.Data.Matched {
		t.Fatalf("ruletest 默认普通种不应通过 RequireFreeleech，实际=%s", string(b3))
	}

	_, b4 := doAdminJSONReq(t, ts.URL, jwt, http.MethodGet, "/api/v1/system/ruletest?title="+title+"&rulegroup_name=free_required&free_percent=100", nil)
	var r4 struct {
		Data struct {
			Matched bool `json:"matched"`
		} `json:"data"`
	}
	_ = json.Unmarshal(b4, &r4)
	if !r4.Data.Matched {
		t.Fatalf("ruletest free_percent=100 应通过 RequireFreeleech，实际=%s", string(b4))
	}

	// 3. 规则 PK：分别传入 free_percent = 0 / 50 / 100
	_, bPK := doAdminJSONReq(t, ts.URL, jwt, http.MethodPost, "/api/v1/system/ruletest/pk", map[string]any{
		"profile_name": "free_required",
		"candidates": []map[string]any{
			{"title": "Dune.Part.Two.2024.2160p.WEB-DL.H265-NORM", "seeders": 20, "free_percent": 0},
			{"title": "Dune.Part.Two.2024.2160p.WEB-DL.H265-HALF", "seeders": 20, "free_percent": 50},
			{"title": "Dune.Part.Two.2024.2160p.WEB-DL.H265-FREE", "seeders": 20, "free_percent": 100},
		},
	})
	var rPK struct {
		Success bool `json:"success"`
		Data    struct {
			Results []filter.RankedCandidate `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bPK, &rPK); err != nil {
		t.Fatalf("解析 PK 响应失败: %v body=%s", err, string(bPK))
	}
	if !rPK.Success || len(rPK.Data.Results) != 3 {
		t.Fatalf("PK 返回结果异常: %s", string(bPK))
	}
	byIdx := make(map[int]filter.RankedCandidate, 3)
	for _, rc := range rPK.Data.Results {
		byIdx[rc.Index] = rc
	}
	if byIdx[0].Torrent.DownloadVolumeFactor != 1.0 || byIdx[0].Decision.Passed {
		t.Fatalf("free_percent=0 应映射为 1.0 且被 RequireFreeleech 拦截，实际=%+v / %+v", byIdx[0].Torrent, byIdx[0].Decision)
	}
	if byIdx[1].Torrent.DownloadVolumeFactor != 0.5 || byIdx[1].Torrent.Freeleech != "50%" || byIdx[1].Decision.Passed {
		t.Fatalf("free_percent=50 应映射为 0.5 / 50%% 且被 RequireFreeleech 拦截，实际=%+v / %+v", byIdx[1].Torrent, byIdx[1].Decision)
	}
	if byIdx[2].Torrent.DownloadVolumeFactor != 0.0 || byIdx[2].Torrent.Freeleech != "免费" || !byIdx[2].Decision.Passed {
		t.Fatalf("free_percent=100 应映射为 0.0 / 免费 且通过 RequireFreeleech，实际=%+v / %+v", byIdx[2].Torrent, byIdx[2].Decision)
	}
}

// TestSiteCookieCloudSyncAPIHonorsBlacklistAndOnlyOnInvalid 验证战线 C（API 路由透传）：
// POST /api/v1/site/cookiecloud 正确读取 COOKIECLOUD_BLACKLIST（含站点级黑名单）与 COOKIECLOUD_ONLY_ON_INVALID。
func TestSiteCookieCloudSyncAPIHonorsBlacklistAndOnlyOnInvalid(t *testing.T) {
	ctx := context.Background()
	uuid, pass := "api-cc-uuid", "api-cc-pass"

	cookieData := map[string][]map[string]string{
		"bl.example.com":     {{"domain": ".bl.example.com", "name": "uid", "value": "new_bl"}},
		"ok.example.com":     {{"domain": ".ok.example.com", "name": "uid", "value": "new_ok"}},
		"empty.example.com":  {{"domain": ".empty.example.com", "name": "uid", "value": "new_empty"}},
		"note.example.com":   {{"domain": ".note.example.com", "name": "uid", "value": "new_note"}},
	}
	plainBytes, _ := json.Marshal(map[string]any{"cookie_data": cookieData, "user_agent": "CC-UA"})
	sum := md5.Sum([]byte(uuid + "-" + pass))
	passphrase := []byte(hex.EncodeToString(sum[:])[:16])
	enc, err := indexer.EncryptCryptoJSAESCBC(plainBytes, passphrase, []byte("87654321"))
	if err != nil {
		t.Fatal(err)
	}
	envBytes, _ := json.Marshal(map[string]string{"encrypted": enc, "user_agent": "CC-UA"})
	ccSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(envBytes)
	}))
	defer ccSrv.Close()

	// 先构建 DB 与 DBSiteRepository 再装配 SiteChain 与 Server
	srv, database, cfgMgr, cleanup := newRichAuditAPIServer(t, nil, nil)
	defer cleanup()

	siteRepo := chain.NewDBSiteRepository(database)
	siteChain := chain.NewSiteChain(nil, nil, nil, nil, siteRepo)
	siteChain.SetHTTPClient(ccSrv.Client())

	// 重新构建带真实 SiteChain 的 Server（共享同一 database 与 cfgMgr）
	srv2 := api.NewServer(api.Dependencies{
		Config:    cfgMgr,
		DB:        database,
		Auth:      auth.NewService(cfgMgr.Bootstrap, database, nil, nil, nil),
		SiteChain: siteChain,
	})
	_ = srv
	ts := httptest.NewServer(srv2.Handler())
	defer ts.Close()
	jwt := loginAdminJWT(t, ts.URL)

	rowBL, _ := database.UpsertSite(ctx, &db.SiteRow{Name: "BL", Domain: "bl.example.com", URL: "https://bl.example.com", Cookie: "old_bl", UA: "OldUA", IsActive: true})
	rowOK, _ := database.UpsertSite(ctx, &db.SiteRow{Name: "OK", Domain: "ok.example.com", URL: "https://ok.example.com", Cookie: "old_ok", UA: "OldUA", IsActive: true})
	rowEmpty, _ := database.UpsertSite(ctx, &db.SiteRow{Name: "Empty", Domain: "empty.example.com", URL: "https://empty.example.com", Cookie: "", UA: "", IsActive: true})
	rowNote, _ := database.UpsertSite(ctx, &db.SiteRow{Name: "NoteBL", Domain: "note.example.com", URL: "https://note.example.com", Cookie: "", UA: "", Note: map[string]any{"cookiecloud_blacklist": true}, IsActive: true})

	_ = database.SetConfig(ctx, config.EnvConfigKeyPrefix+"COOKIECLOUD_HOST", ccSrv.URL)
	_ = database.SetConfig(ctx, config.EnvConfigKeyPrefix+"COOKIECLOUD_KEY", uuid)
	_ = database.SetConfig(ctx, config.EnvConfigKeyPrefix+"COOKIECLOUD_PASSWORD", pass)
	_ = database.SetConfig(ctx, config.EnvConfigKeyPrefix+"COOKIECLOUD_BLACKLIST", "bl.example.com")
	_ = database.SetConfig(ctx, config.EnvConfigKeyPrefix+"COOKIECLOUD_ONLY_ON_INVALID", true)

	// 1. OnlyOnInvalid=true：仅 empty 更新，bl/note 黑名单跳过，ok 健康不覆盖
	resp1, body1 := doAdminJSONReq(t, ts.URL, jwt, http.MethodPost, "/api/v1/site/cookiecloud", nil)
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("POST /site/cookiecloud 失败: %d %s", resp1.StatusCode, string(body1))
	}
	sBL, _ := database.GetSiteByID(ctx, rowBL.ID)
	sOK, _ := database.GetSiteByID(ctx, rowOK.ID)
	sEmpty, _ := database.GetSiteByID(ctx, rowEmpty.ID)
	sNote, _ := database.GetSiteByID(ctx, rowNote.ID)
	if sBL.Cookie != "old_bl" {
		t.Fatalf("COOKIECLOUD_BLACKLIST 站点不应被覆盖: %q", sBL.Cookie)
	}
	if sNote.Cookie != "" {
		t.Fatalf("站点级 cookiecloud_blacklist 不应被覆盖: %q", sNote.Cookie)
	}
	if sOK.Cookie != "old_ok" {
		t.Fatalf("COOKIECLOUD_ONLY_ON_INVALID=true 时健康站点不应被覆盖: %q", sOK.Cookie)
	}
	if sEmpty.Cookie != "uid=new_empty" {
		t.Fatalf("空 Cookie 站点应被更新: %q", sEmpty.Cookie)
	}

	// 2. 切换 COOKIECLOUD_ONLY_ON_INVALID=false：ok 站点应被覆盖，黑名单站仍跳过
	_ = database.SetConfig(ctx, config.EnvConfigKeyPrefix+"COOKIECLOUD_ONLY_ON_INVALID", false)
	resp2, body2 := doAdminJSONReq(t, ts.URL, jwt, http.MethodPost, "/api/v1/site/cookiecloud", nil)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /site/cookiecloud (OnlyOnInvalid=false) 失败: %d %s", resp2.StatusCode, string(body2))
	}
	sBL, _ = database.GetSiteByID(ctx, rowBL.ID)
	sOK, _ = database.GetSiteByID(ctx, rowOK.ID)
	sNote, _ = database.GetSiteByID(ctx, rowNote.ID)
	if sBL.Cookie != "old_bl" || sNote.Cookie != "" {
		t.Fatalf("OnlyOnInvalid=false 时黑名单站点仍应跳过: bl=%q note=%q", sBL.Cookie, sNote.Cookie)
	}
	if sOK.Cookie != "uid=new_ok" {
		t.Fatalf("OnlyOnInvalid=false 时非黑名单健康站点应被覆盖: %q", sOK.Cookie)
	}
}
