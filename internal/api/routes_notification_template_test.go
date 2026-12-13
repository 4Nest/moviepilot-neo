package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
)

func newNotificationTemplateTestEnv(t *testing.T) (*httptest.Server, *db.DB, *eventbus.Bus, *notify.Dispatcher, string, func()) {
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
		SecretKey:                        "tpl_test_secret_key_001",
		ResourceSecretKey:                "tpl_test_res_secret_001",
		APIToken:                         "tpl_test_api_token",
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
	disp := notify.NewDispatcher(notify.QueueOptions{
		MaxRetries:     0,
		BaseRetryDelay: time.Millisecond,
	})

	srv := api.NewServer(api.Dependencies{
		Config:   cfgMgr,
		DB:       database,
		Logs:     logMgr,
		Cache:    lru,
		Bus:      bus,
		Auth:     authSvc,
		Notifier: disp,
	})
	ts := httptest.NewServer(srv.Handler())

	// 登录获取交互式管理员 Bearer JWT
	loginBody := "username=admin&password=Admin%402026%21"
	resp, err := http.Post(ts.URL+"/api/v1/login/access-token", "application/x-www-form-urlencoded", strings.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("管理员登录失败: resp=%v err=%v", resp, err)
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tokResp)
	_ = resp.Body.Close()
	if tokResp.AccessToken == "" {
		t.Fatalf("未获取到管理员 access_token")
	}

	cleanup := func() {
		ts.Close()
		_ = disp.Close(context.Background())
		bus.Close()
		_ = logMgr.Close(context.Background())
		_ = database.Close()
	}
	return ts, database, bus, disp, tokResp.AccessToken, cleanup
}

func doAuthJSON(t *testing.T, tsURL, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, tsURL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestNotificationTemplateFiveEndpointsAndRandomCachedPosters(t *testing.T) {
	ctx := context.Background()
	ts, database, bus, disp, jwtToken, cleanup := newNotificationTemplateTestEnv(t)
	defer cleanup()

	// 1. GET 空库时返回默认模板 + 自动转译 rich_html (rich_is_generated=true)
	code, getBody := doAuthJSON(t, ts.URL, jwtToken, http.MethodGet, "/api/v1/system/notification/template/downloadAdded", nil)
	if code != http.StatusOK || getBody["success"] != true {
		t.Fatalf("GET downloadAdded 失败: code=%d body=%v", code, getBody)
	}
	data, _ := getBody["data"].(map[string]any)
	plainTpl, _ := data["plain_template"].(string)
	richHTML, _ := data["rich_html"].(string)
	if data["rich_is_generated"] != true || plainTpl == "" || !strings.Contains(richHTML, "<table bordered striped compact>") {
		t.Fatalf("GET 默认模板转译结果异常: %+v", data)
	}

	// 非法 template_type 返回 422
	badCode, _ := doAuthJSON(t, ts.URL, jwtToken, http.MethodGet, "/api/v1/system/notification/template/unknownType", nil)
	if badCode != http.StatusUnprocessableEntity {
		t.Fatalf("非法 template_type 期望 422，实际=%d", badCode)
	}

	// 2. 空库时 validate 优雅降级无图 ""
	code, valEmpty := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/validate", map[string]any{
		"template_type":  "downloadAdded",
		"plain_template": plainTpl,
		"rich_html":      richHTML,
	})
	if code != http.StatusOK || valEmpty["success"] != true {
		t.Fatalf("validate 空库失败: code=%d body=%v", code, valEmpty)
	}
	valData, _ := valEmpty["data"].(map[string]any)
	if valData["valid"] != true {
		t.Fatalf("合法默认模板应校验通过: %+v", valData)
	}
	previews, _ := valData["previews"].(map[string]any)
	mvPrev, _ := previews["movie"].(map[string]any)
	if mvPrev["image"] != "" || mvPrev["sample_label"] != "示例电影 (2024)" {
		t.Fatalf("空库预览应无图且脱敏: %+v", mvPrev)
	}

	// 3. 写入多张本地 DB 海报/背景图，验证按媒体类型优先取 backdrop 及 randomize_image 换图
	_, err := database.Exec(ctx, `INSERT INTO subscribe (name, year, type, backdrop, poster, state) VALUES
		('电影A', '2024', '电影', '/mv_bd_1.jpg', '/mv_ps_1.jpg', 'R'),
		('电影B', '2024', '电影', '/mv_bd_2.jpg', '/mv_ps_2.jpg', 'R'),
		('剧集A', '2024', '电视剧', 'https://image.tmdb.org/t/p/original/tv_bd_1.jpg', '', 'R')`)
	if err != nil {
		t.Fatalf("写入测试海报记录失败: %v", err)
	}

	_, val1 := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/validate", map[string]any{
		"template_type":   "downloadAdded",
		"plain_template":  plainTpl,
		"rich_html":       richHTML,
		"randomize_image": true,
	})
	p1 := val1["data"].(map[string]any)["previews"].(map[string]any)
	mvImg1 := p1["movie"].(map[string]any)["image"].(string)
	tvImg1 := p1["tv"].(map[string]any)["image"].(string)
	if !strings.Contains(mvImg1, "image.tmdb.org/t/p/original/mv_bd_") {
		t.Fatalf("电影样例未从本地缓存抽取 TMDB backdrop: %q", mvImg1)
	}
	if tvImg1 != "https://image.tmdb.org/t/p/original/tv_bd_1.jpg" {
		t.Fatalf("剧集样例未按类型抽取 backdrop: %q", tvImg1)
	}

	_, val2 := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/validate", map[string]any{
		"template_type":   "downloadAdded",
		"plain_template":  plainTpl,
		"rich_html":       richHTML,
		"randomize_image": true,
	})
	mvImg2 := val2["data"].(map[string]any)["previews"].(map[string]any)["movie"].(map[string]any)["image"].(string)
	if mvImg2 == mvImg1 {
		t.Fatalf("randomize_image=true 在候选集>=2 时应避开上次图片换新图: img1=%q img2=%q", mvImg1, mvImg2)
	}

	// 4. validate 校验拦截非法标签/块级嵌套/危险 Jinja 与生成 h1/blockquote warnings
	_, valBad := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/validate", map[string]any{
		"template_type":  "organizeSuccess",
		"plain_template": "{'title': '{{ title_year }}', 'text': 'ok'}",
		"rich_html":      "<h1>告警标题</h1>\n<table><tr><td><p>禁止嵌套</p></td></tr></table>\n<a href=\"javascript:void(0)\">bad</a>",
	})
	badData := valBad["data"].(map[string]any)
	if badData["valid"] != false {
		t.Fatalf("非法 Rich HTML 应校验不通过: %+v", badData)
	}
	if len(badData["rich_errors"].([]any)) < 2 || len(badData["warnings"].([]any)) < 1 {
		t.Fatalf("期望至少 2 条 rich_errors 和 1 条 warning: %+v", badData)
	}

	// 5. POST transpile
	code, transResp := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/transpile", map[string]any{
		"template_type":  "organizeSuccess",
		"plain_template": notify.DefaultNotificationTemplate("organizeSuccess"),
	})
	if code != http.StatusOK || transResp["success"] != true {
		t.Fatalf("transpile 失败: code=%d body=%v", code, transResp)
	}
	transRich := transResp["data"].(map[string]any)["rich_html"].(string)
	if !strings.Contains(transRich, "<b>⚠️ 处理失败</b>") || strings.Contains(transRich, "<details") {
		t.Fatalf("organizeSuccess 转译结果应直接外显处理失败信息而不折叠: %s", transRich)
	}

	// 6. POST save（门禁拦 422 + 合法落库 + 广播 EventConfigUpdated + GET 读回 rich_is_generated=false）
	var (
		evMu      sync.Mutex
		gotConfig bool
	)
	unsub := bus.Subscribe(domain.EventConfigUpdated, func(_ context.Context, ev domain.Event) {
		if m, ok := ev.Payload.(map[string]any); ok && m["key"] == "NotificationTemplates" {
			evMu.Lock()
			gotConfig = true
			evMu.Unlock()
		}
	})
	defer unsub()

	badSaveCode, _ := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/organizeSuccess", map[string]any{
		"plain_template": "{'title': '{{ eval(1) }}', 'text': 'x'}",
		"rich_html":      "<p>ok</p>",
	})
	if badSaveCode != http.StatusUnprocessableEntity {
		t.Fatalf("危险模板保存必须返回 422，实际=%d", badSaveCode)
	}

	customRich := "<p><b>🎬 {{ title_year | e }}</b></p>\n<p>类型：{{ type | e }} · 大小：{{ total_size | e }}</p>"
	saveCode, saveResp := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/organizeSuccess", map[string]any{
		"plain_template": "{'title': '{{ title_year }} 已入库', 'text': '类型：{{ type }}'}",
		"rich_html":      customRich,
	})
	if saveCode != http.StatusOK || saveResp["success"] != true {
		t.Fatalf("保存模板失败: code=%d body=%v", saveCode, saveResp)
	}

	// 等待异步事件广播
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		evMu.Lock()
		ok := gotConfig
		evMu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	evMu.Lock()
	if !gotConfig {
		t.Fatalf("保存模板后未广播 EventConfigUpdated(NotificationTemplates)")
	}
	evMu.Unlock()

	_, getSaved := doAuthJSON(t, ts.URL, jwtToken, http.MethodGet, "/api/v1/system/notification/template/organizeSuccess", nil)
	savedData := getSaved["data"].(map[string]any)
	if savedData["rich_is_generated"] != false || savedData["rich_html"] != customRich {
		t.Fatalf("保存后回读自定义 rich_html 异常: %+v", savedData)
	}

	// 7. POST test（Rich 模式与 Plain 模式真实调用 mock Telegram）
	var (
		tgMu    sync.Mutex
		tgPaths []string
		tgTexts []string
	)
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		tgMu.Lock()
		tgPaths = append(tgPaths, r.URL.Path)
		tgTexts = append(tgTexts, string(raw))
		tgMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":999}}`))
	}))
	defer mockTG.Close()

	// 写入已启用 Telegram 渠道配置并注册到 Dispatcher
	_ = database.SetConfig(ctx, "Notifications", []map[string]any{
		{
			"name":    "主TG",
			"type":    "telegram",
			"enabled": true,
			"switchs": []string{"整理入库", "资源下载", "订阅"},
			"config": map[string]any{
				"TELEGRAM_TOKEN":        "123:MOCK_TOKEN",
				"TELEGRAM_CHAT_ID":      "888001",
				"TELEGRAM_API_URL":      mockTG.URL,
				"TELEGRAM_RICH_MESSAGE": true,
			},
		},
	})
	disp.Register(notify.NewTelegramClient(notify.TelegramConfig{
		Name:               "主TG",
		BotToken:           "123:MOCK_TOKEN",
		DefaultChatID:      "888001",
		APIBaseURL:         mockTG.URL,
		RichMessageEnabled: true,
		HTTPClient:         mockTG.Client(),
	}))

	// 7a. mode=rich -> 必须走 /sendRichMessage 并使用未保存草稿 + 脱敏剧集样例
	testCode, testRichResp := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/test", map[string]any{
		"template_type":  "organizeSuccess",
		"plain_template": "{'title': '{{ title_year }} 草稿入库', 'text': '站点：{{ site_name }}'}",
		"rich_html":      "<p><b>草稿Rich {{ title_year | e }}</b></p>",
		"media_kind":     "tv",
		"mode":           "rich",
	})
	if testCode != http.StatusOK || testRichResp["success"] != true {
		t.Fatalf("Rich 模式模板测试失败: code=%d body=%v", testCode, testRichResp)
	}

	// 7b. mode=plain -> ForcePlain=true，必须跳过 /sendRichMessage 走传统 sendPhoto/sendMessage
	testCode2, testPlainResp := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/system/notification/template/test", map[string]any{
		"template_type":  "organizeSuccess",
		"plain_template": "{'title': '{{ title_year }} 普通测试', 'text': '类型：{{ type }}'}",
		"rich_html":      "<p>不应走Rich</p>",
		"media_kind":     "movie",
		"mode":           "plain",
	})
	if testCode2 != http.StatusOK || testPlainResp["success"] != true {
		t.Fatalf("Plain 模式模板测试失败: code=%d body=%v", testCode2, testPlainResp)
	}

	tgMu.Lock()
	defer tgMu.Unlock()
	if len(tgPaths) < 2 {
		t.Fatalf("期望至少 2 次 mock TG 请求，实际=%v", tgPaths)
	}
	if !strings.HasSuffix(tgPaths[0], "/sendRichMessage") {
		t.Fatalf("Rich 模式测试应走 sendRichMessage，实际=%q", tgPaths[0])
	}
	if !strings.Contains(tgTexts[0], "草稿Rich 示例剧集 (2024)") {
		t.Fatalf("Rich 测试内容未包含草稿或脱敏剧集样例: %s", tgTexts[0])
	}
	if strings.HasSuffix(tgPaths[1], "/sendRichMessage") {
		t.Fatalf("Plain 模式测试严禁走 sendRichMessage，实际=%q", tgPaths[1])
	}
	if !strings.Contains(tgTexts[1], "示例电影 (2024) 普通测试") {
		t.Fatalf("Plain 测试内容未包含脱敏电影样例: %s", tgTexts[1])
	}
}

func TestNotificationTestBypassesSwitchFilter(t *testing.T) {
	ts, _, _, disp, jwtToken, cleanup := newNotificationTemplateTestEnv(t)
	defer cleanup()

	var tgCalls int
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tgCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":999}}`))
	}))
	defer mockTG.Close()

	// 模拟真实渠道配置：switchs 仅含标准 8 个业务开关（不含 "系统"）
	disp.ReplaceAllWithMeta([]notify.ChannelRegistration{
		{
			Driver: notify.NewTelegramClient(notify.TelegramConfig{
				Name:          "通知1",
				BotToken:      "123:MOCK_TOKEN",
				DefaultChatID: "888001",
				APIBaseURL:    mockTG.URL,
				HTTPClient:    mockTG.Client(),
			}),
			Type:     "telegram",
			Switches: []string{"资源下载", "整理入库", "订阅", "站点", "媒体服务器", "手动处理", "插件", "其它"},
		},
	}, nil)

	code, resp := doAuthJSON(t, ts.URL, jwtToken, http.MethodPost, "/api/v1/notification/test", map[string]any{
		"title": "连通性测试",
		"text":  "测试通知必须绕过业务 switchs 开关实际送达",
	})
	if code != http.StatusOK || resp["success"] != true {
		t.Fatalf("POST /api/v1/notification/test 失败: code=%d resp=%v", code, resp)
	}
	if tgCalls != 1 {
		t.Fatalf("期望测试通知真实触发 1 次 Telegram 请求，实际=%d", tgCalls)
	}
	dataMap, _ := resp["data"].(map[string]any)
	if dataMap["message_id"] != "999" {
		t.Fatalf("期望返回 message_id=999，实际=%v", dataMap["message_id"])
	}
}
