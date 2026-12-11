package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
)

func newAuditSecServer(t *testing.T, apiToken string, rawLegacyEnv map[string]string, tgCli *notify.TelegramClient, tgHandler *notify.TelegramInteractionHandler) (*api.Server, *db.DB, *eventbus.Bus, func()) {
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
		DBSQLitePath:                     filepath.Join(tmpDir, "audit_sec.db"),
		DBWALEnable:                      true,
		SecretKey:                        "audit_sec_secret_key_0001",
		ResourceSecretKey:                "audit_sec_res_key_0001",
		APIToken:                         apiToken,
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
		RawLegacyEnv:                     rawLegacyEnv,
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
	if len(rawLegacyEnv) > 0 {
		if _, err := cfgMgr.AbsorbLegacyEnv(ctx); err != nil {
			_ = database.Close()
			t.Fatal(err)
		}
	}
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	bus := eventbus.New(64)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		bus.Close()
		_ = logMgr.Close(context.Background())
		_ = database.Close()
		t.Fatal(err)
	}

	webhookProc := &mediaserver.WebhookProcessor{
		Publisher: bus,
	}

	srv := api.NewServer(api.Dependencies{
		Config:          cfgMgr,
		DB:              database,
		Logs:            logMgr,
		Cache:           cache.NewShardedLRU(128, 4),
		Bus:             bus,
		Auth:            authSvc,
		WebhookProc:     webhookProc,
		TelegramClient:  tgCli,
		TelegramHandler: tgHandler,
	})

	cleanup := func() {
		notify.SetAllowedPrivateRangesResolver(nil)
		bus.Close()
		_ = logMgr.Close(context.Background())
		_ = database.Close()
	}
	return srv, database, bus, cleanup
}

func TestUnraidAuditWebhookTokenAndTelegramAuth(t *testing.T) {
	const apiTok = "audit_global_api_token_001"
	var tgHits atomic.Int32
	tgHandler := &notify.TelegramInteractionHandler{
		OnTextMessage: func(_ context.Context, _ *notify.TelegramMessage) error {
			tgHits.Add(1)
			return nil
		},
	}
	tgNoSecret := notify.NewTelegramClient(notify.TelegramConfig{
		BotToken: "123456:NOSECRET",
	})

	srv, _, bus, cleanup := newAuditSecServer(t, apiTok, nil, tgNoSecret, tgHandler)
	defer cleanup()

	var whBusHits atomic.Int32
	unsub := bus.Subscribe(domain.EventWebhookReceived, func(_ context.Context, _ domain.Event) {
		whBusHits.Add(1)
	})
	defer unsub()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. handleWebhook 在配置 API_TOKEN 时，严禁匿名绕过与无效 token 放行
	embyPayload := `{"Event":"library.deleted","Item":{"Id":"it1","Name":"TestMovie"}}`
	unauthReqs := []*http.Request{
		mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/webhook?event=library.deleted&item_id=1", nil, nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook", strings.NewReader(embyPayload), map[string]string{"Content-Type": "application/json"}),
		mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/webhook?event=library.deleted&token=wrong", nil, nil),
		mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/webhook?event=library.deleted&apikey=wrong", nil, nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook", strings.NewReader(embyPayload), map[string]string{"X-API-Key": "wrong"}),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook", strings.NewReader(embyPayload), map[string]string{"Authorization": "Bearer wrong"}),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook?token="+apiTok, strings.NewReader(embyPayload), map[string]string{"X-API-Key": "wrong"}),
	}
	for i, req := range unauthReqs {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("req#%d 失败: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("req#%d 必须返回 401 Unauthorized，实际=%d", i, resp.StatusCode)
		}
	}
	// mpm_ 个人 MCP 令牌被 mcpRESTGuardMiddleware 硬隔离拦截返回 403
	mpmWhResp, err := http.DefaultClient.Do(mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook", strings.NewReader(embyPayload), map[string]string{"Authorization": "Bearer mpm_personal_token_bad"}))
	if err != nil {
		t.Fatal(err)
	}
	mpmWhResp.Body.Close()
	if mpmWhResp.StatusCode != http.StatusForbidden {
		t.Fatalf("mpm_ 令牌调用 webhook 必须返回 403，实际=%d", mpmWhResp.StatusCode)
	}
	if whBusHits.Load() != 0 {
		t.Fatalf("未鉴权 Webhook 不得发布事件，实际=%d", whBusHits.Load())
	}

	// 2. handleWebhook 支持 query token/apikey 与 Header X-API-Key/Authorization Bearer 四种合法鉴权方式及未编码 +/&
	authReqs := []*http.Request{
		mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/webhook?event=library.deleted&server_name=Emby&item_id=i1&item_name=Disney+&item_path=/strm/Disney+/Fast%20&%20Furious.strm&token="+apiTok, nil, nil),
		mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/webhook?event=library.deleted&item_id=i2&apikey="+apiTok, nil, nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook", strings.NewReader(embyPayload), map[string]string{"Content-Type": "application/json", "X-API-Key": apiTok}),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook", strings.NewReader(embyPayload), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + apiTok}),
	}
	for i, req := range authReqs {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("合法 req#%d 失败: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("合法 req#%d 期望 200 OK，实际=%d", i, resp.StatusCode)
		}
	}

	// 3. Telegram Webhook: 未配置 webhookSecret 时回落要求合法 API_TOKEN
	tgBody, _ := json.Marshal(notify.TelegramUpdate{
		UpdateID: 10,
		Message: &notify.TelegramMessage{
			MessageID: 1,
			Chat:      notify.TelegramChat{ID: 100},
			Text:      "hello",
		},
	})
	for i, req := range []*http.Request{
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram?token=wrong", bytes.NewReader(tgBody), nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), map[string]string{"Authorization": "Bearer wrong"}),
	} {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("TG 未鉴权 req#%d 失败: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("TG 未鉴权 req#%d 必须返回 401，实际=%d", i, resp.StatusCode)
		}
	}
	mpmTGResp, err := http.DefaultClient.Do(mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), map[string]string{"Authorization": "Bearer mpm_bad"}))
	if err != nil {
		t.Fatal(err)
	}
	mpmTGResp.Body.Close()
	if mpmTGResp.StatusCode != http.StatusForbidden {
		t.Fatalf("mpm_ 令牌调用 TG webhook 必须返回 403，实际=%d", mpmTGResp.StatusCode)
	}
	if tgHits.Load() != 0 {
		t.Fatalf("未鉴权 TG Webhook 不得触发分发，实际=%d", tgHits.Load())
	}

	// 未配置 webhookSecret 但带合法 API_TOKEN 放行并分发
	for i, req := range []*http.Request{
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram?token="+apiTok, bytes.NewReader(tgBody), nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), map[string]string{"X-API-Key": apiTok}),
	} {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("TG API_TOKEN req#%d 失败: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("TG API_TOKEN req#%d 期望 200，实际=%d", i, resp.StatusCode)
		}
	}
	if tgHits.Load() != 2 {
		t.Fatalf("期望触发 2 次 TG 分发，实际=%d", tgHits.Load())
	}

	// 4. Telegram Webhook: 配置了 webhookSecret 后严格校 X-Telegram-Bot-Api-Secret-Token（即使带了 API_TOKEN 缺 Secret 仍拒）
	tgWithSecret := notify.NewTelegramClient(notify.TelegramConfig{
		BotToken:      "123456:WITHSECRET",
		WebhookSecret: "tg-secret-999",
	})
	srv.SetTelegramClient(tgWithSecret)

	for i, req := range []*http.Request{
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram?token="+apiTok, bytes.NewReader(tgBody), nil),
		mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), map[string]string{"X-Telegram-Bot-Api-Secret-Token": "wrong-secret"}),
	} {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("TG Secret 拦截 req#%d 失败: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("TG Secret 拦截 req#%d 必须返回 401，实际=%d", i, resp.StatusCode)
		}
	}

	okSecReq := mustNewReq(t, http.MethodPost, ts.URL+"/api/v1/webhook/telegram", bytes.NewReader(tgBody), map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": "tg-secret-999",
	})
	okSecResp, err := http.DefaultClient.Do(okSecReq)
	if err != nil {
		t.Fatal(err)
	}
	okSecResp.Body.Close()
	if okSecResp.StatusCode != http.StatusOK || tgHits.Load() != 3 {
		t.Fatalf("TG 正确 Secret 校验失败: status=%d hits=%d", okSecResp.StatusCode, tgHits.Load())
	}

	// 5. webhookSecret 和 API_TOKEN 皆未配置时，Telegram Webhook 一律拒绝 401
	srvNoTok, _, _, cleanupNoTok := newAuditSecServer(t, "", nil, tgNoSecret, tgHandler)
	defer cleanupNoTok()
	tsNoTok := httptest.NewServer(srvNoTok.Handler())
	defer tsNoTok.Close()

	noCfgResp, err := http.Post(tsNoTok.URL+"/api/v1/webhook/telegram", "application/json", bytes.NewReader(tgBody))
	if err != nil {
		t.Fatal(err)
	}
	noCfgResp.Body.Close()
	if noCfgResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("webhookSecret 与 API_TOKEN 皆未配置时必须返回 401，实际=%d", noCfgResp.StatusCode)
	}

	// 系统未配置 API_TOKEN 时，handleWebhook 无 token 兼容放行，但传无效 token 仍返回 401
	badTokResp, err := http.Get(tsNoTok.URL + "/api/v1/webhook?event=library.deleted&token=invalid")
	if err != nil {
		t.Fatal(err)
	}
	badTokResp.Body.Close()
	if badTokResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("系统未配 API_TOKEN 但请求携带伪造 token 仍应返回 401，实际=%d", badTokResp.StatusCode)
	}
	compatResp, err := http.Get(tsNoTok.URL + "/api/v1/webhook?event=library.deleted&item_id=compat1")
	if err != nil {
		t.Fatal(err)
	}
	compatResp.Body.Close()
	if compatResp.StatusCode != http.StatusOK {
		t.Fatalf("系统未配 API_TOKEN 且未传 token 时应保持兼容放行 200，实际=%d", compatResp.StatusCode)
	}
}

func TestUnraidAuditImageProxyAllowedPrivateRanges(t *testing.T) {
	srv, database, _, cleanup := newAuditSecServer(t, "img_proxy_tok", map[string]string{
		"IMAGE_PROXY_ALLOWED_PRIVATE_RANGES": `["198.18.0.0/16","10.22.0.0/16"]`,
	}, nil, nil)
	defer cleanup()

	ctx := context.Background()
	if err := notify.ValidateExternalURL(ctx, "https://198.18.0.10/poster.jpg", false); err != nil {
		t.Fatalf("从 app.env 吸收的 198.18.0.0/16 白名单应放行: %v", err)
	}
	if err := notify.ValidateExternalURL(ctx, "http://10.22.3.4/poster.jpg", false); err != nil {
		t.Fatalf("从 app.env 吸收的 10.22.0.0/16 白名单应放行: %v", err)
	}
	if err := notify.ValidateExternalURL(ctx, "http://192.168.1.10/poster.jpg", false); !errors.Is(err, notify.ErrSSRFBlocked) {
		t.Fatalf("未列入白名单的私网地址必须继续阻断，实际 err=%v", err)
	}

	// 端到端走 /api/v1/system/img/proxy 验证：先阻断 127.0.0.1，再将 127.0.0.1/32 写入运行期 systemconfig 后放行拉图
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNG_FAKE_BYTES"))
	}))
	defer imgSrv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	jwtTok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	blockedReq := mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/system/img/proxy?imgurl="+imgSrv.URL+"/p.png", nil, map[string]string{
		"Authorization": "Bearer " + jwtTok,
	})
	blockedResp, err := http.DefaultClient.Do(blockedReq)
	if err != nil {
		t.Fatal(err)
	}
	blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("未放行 127.0.0.1 时图片代理必须返回 403，实际=%d", blockedResp.StatusCode)
	}

	if err := database.SetConfig(ctx, config.EnvConfigKeyPrefix+"IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", `["198.18.0.0/16","127.0.0.1/32"]`); err != nil {
		t.Fatal(err)
	}
	allowedReq := mustNewReq(t, http.MethodGet, ts.URL+"/api/v1/system/img/proxy?imgurl="+imgSrv.URL+"/p.png", nil, map[string]string{
		"Authorization": "Bearer " + jwtTok,
	})
	allowedResp, err := http.DefaultClient.Do(allowedReq)
	if err != nil {
		t.Fatal(err)
	}
	allowedResp.Body.Close()
	if allowedResp.StatusCode != http.StatusOK {
		t.Fatalf("将白名单配置为 127.0.0.1/32 后图片代理应返回 200，实际=%d", allowedResp.StatusCode)
	}
}

func mustNewReq(t *testing.T, method, urlStr string, body io.Reader, headers map[string]string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, urlStr, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func TestBuildImageProxyCandidatesDoubanFallback(t *testing.T) {
	cands9 := api.BuildImageProxyCandidates("https://img9.doubanio.com/view/photo/m_ratio_poster/public/p2934074566.jpg")
	want9 := []string{
		"https://img3.doubanio.com/view/photo/m_ratio_poster/public/p2934074566.jpg",
		"https://img1.doubanio.com/view/photo/m_ratio_poster/public/p2934074566.jpg",
		"https://img2.doubanio.com/view/photo/m_ratio_poster/public/p2934074566.jpg",
		"https://img9.doubanio.com/view/photo/m_ratio_poster/public/p2934074566.jpg",
	}
	if len(cands9) != len(want9) {
		t.Fatalf("img9 候选长度异常: got=%v want=%v", cands9, want9)
	}
	for i := range want9 {
		if cands9[i] != want9[i] {
			t.Fatalf("img9 候选[%d] 不匹配: got=%q want=%q", i, cands9[i], want9[i])
		}
	}

	cands2 := api.BuildImageProxyCandidates("https://img2.doubanio.com/view/photo/m_ratio_poster/public/p2937582871.jpg")
	if len(cands2) != 3 || cands2[0] != "https://img2.doubanio.com/view/photo/m_ratio_poster/public/p2937582871.jpg" ||
		cands2[1] != "https://img3.doubanio.com/view/photo/m_ratio_poster/public/p2937582871.jpg" ||
		cands2[2] != "https://img1.doubanio.com/view/photo/m_ratio_poster/public/p2937582871.jpg" {
		t.Fatalf("img2 候选序列异常: %v", cands2)
	}

	tmdb := api.BuildImageProxyCandidates("https://image.tmdb.org/t/p/w500/abc.jpg")
	if len(tmdb) != 1 || tmdb[0] != "https://image.tmdb.org/t/p/w500/abc.jpg" {
		t.Fatalf("非豆瓣域名不应改写: %v", tmdb)
	}
}

