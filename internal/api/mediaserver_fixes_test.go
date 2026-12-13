package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
)

func setupMediaServerFixesTestServer(t *testing.T, msMgr *mediaserver.Manager, bus *eventbus.Bus, wp *mediaserver.WebhookProcessor) (*api.Server, *db.DB, string, string) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3805,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "ms_fix_secret_key_001",
		ResourceSecretKey:                "ms_fix_res_secret_001",
		APIToken:                         "ms_fix_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logMgr.Close(ctx) })

	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	srv := api.NewServer(api.Dependencies{
		Config:      cfgMgr,
		DB:          database,
		Logs:        logMgr,
		Cache:       cache.NewShardedLRU(64, 2),
		Auth:        authSvc,
		Bus:         bus,
		MediaServer: msMgr,
		WebhookProc: wp,
	})

	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "Admin@2026!")
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/login/access-token", strings.NewReader(form.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(loginRW, loginReq)
	if loginRW.Code != http.StatusOK {
		t.Fatalf("登录获取测试 Token 失败: code=%d body=%s", loginRW.Code, loginRW.Body.String())
	}
	var loginResp struct {
		AccessToken   string `json:"access_token"`
		ResourceToken string `json:"resource_token"`
	}
	if err := json.Unmarshal(loginRW.Body.Bytes(), &loginResp); err != nil {
		t.Fatal(err)
	}
	resTok := loginResp.ResourceToken
	if resTok == "" {
		for _, ck := range loginRW.Result().Cookies() {
			if ck.Name == "resource_token" {
				resTok = ck.Value
				break
			}
		}
	}
	return srv, database, loginResp.AccessToken, resTok
}

var testFixPNGBytes = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	0xde, 0x00, 0x00, 0x00, 0x0c, 'I', 'D', 'A',
	'T', 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
	0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
	0xb0, 0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N',
	'D', 0xae, 0x42, 0x60, 0x82,
}

// TestMediaServerImageProxyJellyfinAndEmbySuffix 验证 P1-3：
// /api/v1/mediaserver/image/{item_id} 对 Jellyfin（无 /emby 前缀）与带 /emby 尾缀的 Emby 均可正常返回 200 图片。
func TestMediaServerImageProxyJellyfinAndEmbySuffix(t *testing.T) {
	jfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Items/jf99/Images/Primary" && strings.HasPrefix(r.Header.Get("Authorization"), "MediaBrowser ") {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testFixPNGBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer jfSrv.Close()

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emby/Items/emby88/Images/Primary" && r.Header.Get("X-Emby-Token") == "ekey" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testFixPNGBytes)
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()

	bus := eventbus.New(16)
	defer bus.Close()
	msMgr := mediaserver.NewManager(time.Second, bus)
	defer msMgr.Close(context.Background())

	_, _ = msMgr.Register(mediaserver.ServerConfig{
		Name: "JF-Main", Type: mediaserver.ServerTypeJellyfin, Host: jfSrv.URL, APIKey: "jkey", Enabled: true,
	})
	_, _ = msMgr.Register(mediaserver.ServerConfig{
		Name: "Emby-Suffix", Type: mediaserver.ServerTypeEmby, Host: embySrv.URL + "/emby", APIKey: "ekey", Enabled: true,
	})

	srv, _, jwtTok, _ := setupMediaServerFixesTestServer(t, msMgr, bus, nil)
	handler := srv.Handler()

	for _, tc := range []struct {
		name string
		url  string
	}{
		{"Jellyfin 图片代理", "/api/v1/mediaserver/image/jf99?server=JF-Main&type=Primary"},
		{"带 /emby 后缀 Emby 图片代理", "/api/v1/mediaserver/image/emby88?server=Emby-Suffix&type=Primary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			req.Header.Set("Authorization", "Bearer "+jwtTok)
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, req)
			if rw.Code != http.StatusOK {
				t.Fatalf("%s 期望 200，实际=%d", tc.name, rw.Code)
			}
			if !strings.HasPrefix(rw.Header().Get("Content-Type"), "image/png") {
				t.Fatalf("%s Content-Type 异常: %q", tc.name, rw.Header().Get("Content-Type"))
			}
		})
	}
}

// TestMediaServerExistsAndNotExistsIsolateItemType 验证 P1-7：
// 同 TMDB ID 的电影与电视剧必须严格隔离 item_type，不得因回退宽泛查询或类型误判串台。
func TestMediaServerExistsAndNotExistsIsolateItemType(t *testing.T) {
	ctx := context.Background()
	bus := eventbus.New(16)
	defer bus.Close()
	msMgr := mediaserver.NewManager(time.Second, bus)
	defer msMgr.Close(ctx)

	srv, database, jwtTok, _ := setupMediaServerFixesTestServer(t, msMgr, bus, nil)
	handler := srv.Handler()

	// 仅插入一条电视剧记录（tmdbid=55555, item_type=Series）与一条电视剧整理历史
	if _, err := database.Exec(ctx,
		`INSERT INTO mediaserveritem (server, library, item_id, item_type, title, year, tmdbid, path, seasoninfo)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"Emby", "TV", "tv_55555", "Series", "CollisionTitle", "2024", 55555, "/tv/Collision", `{"1":[1,2]}`,
	); err != nil {
		t.Fatalf("插入 mediaserveritem 失败: %v", err)
	}
	if _, err := database.Exec(ctx,
		`INSERT INTO transferhistory (src, dest, mode, type, title, year, tmdbid, seasons, episodes, status)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"/dl/a.mkv", "/tv/Collision/S01E01.mkv", "link", "电视剧", "CollisionTitle", "2024", 55555, "S01", "E01", true,
	); err != nil {
		t.Fatalf("插入 transferhistory 失败: %v", err)
	}

	// 1. /api/v1/mediaserver/exists 显式查电影(mtype=电影) -> 不可命中同 TMDB ID 的剧集！
	reqExistsMovie := httptest.NewRequest(http.MethodGet, "/api/v1/mediaserver/exists?tmdbid=55555&mtype=%E7%94%B5%E5%BD%B1", nil)
	reqExistsMovie.Header.Set("Authorization", "Bearer "+jwtTok)
	rwExistsMovie := httptest.NewRecorder()
	handler.ServeHTTP(rwExistsMovie, reqExistsMovie)
	if rwExistsMovie.Code != http.StatusOK {
		t.Fatalf("exists(movie) status=%d body=%s", rwExistsMovie.Code, rwExistsMovie.Body.String())
	}
	var existsMovieResp struct {
		Item any `json:"item"`
	}
	_ = json.Unmarshal(rwExistsMovie.Body.Bytes(), &existsMovieResp)
	if existsMovieResp.Item != nil {
		t.Fatalf("显式查电影不应命中同 TMDB ID 的电视剧记录: %+v", existsMovieResp.Item)
	}

	// 2. /api/v1/mediaserver/exists 显式查电视剧(mtype=电视剧) -> 应正常命中
	reqExistsTV := httptest.NewRequest(http.MethodGet, "/api/v1/mediaserver/exists?tmdbid=55555&mtype=%E7%94%B5%E8%A7%86%E5%89%A7", nil)
	reqExistsTV.Header.Set("Authorization", "Bearer "+jwtTok)
	rwExistsTV := httptest.NewRecorder()
	handler.ServeHTTP(rwExistsTV, reqExistsTV)
	var existsTVResp struct {
		Item map[string]any `json:"item"`
	}
	_ = json.Unmarshal(rwExistsTV.Body.Bytes(), &existsTVResp)
	if existsTVResp.Item == nil || existsTVResp.Item["id"] != "tv_55555" {
		t.Fatalf("显式查电视剧应命中 tv_55555，实际=%s", rwExistsTV.Body.String())
	}

	// 3. /api/v1/mediaserver/exists 按 title 显式查电影 -> 也不得命中同名剧集
	reqTitleMovie := httptest.NewRequest(http.MethodGet, "/api/v1/mediaserver/exists?title=CollisionTitle&mtype=%E7%94%B5%E5%BD%B1", nil)
	reqTitleMovie.Header.Set("Authorization", "Bearer "+jwtTok)
	rwTitleMovie := httptest.NewRecorder()
	handler.ServeHTTP(rwTitleMovie, reqTitleMovie)
	var existsTitleResp struct {
		Item any `json:"item"`
	}
	_ = json.Unmarshal(rwTitleMovie.Body.Bytes(), &existsTitleResp)
	if existsTitleResp.Item != nil {
		t.Fatalf("按标题显式查电影不应命中同名剧集: %+v", existsTitleResp.Item)
	}

	// 4. /api/v1/mediaserver/notexists 查同 TMDB ID 的电影 -> 应判定为「不存在」(返回 1 条缺失占位)，不可被剧集记录污染为 movieExists=true
	notExistsBody := `{"tmdb_id":55555,"type":"电影","title":"CollisionTitle"}`
	reqNotExists := httptest.NewRequest(http.MethodPost, "/api/v1/mediaserver/notexists", strings.NewReader(notExistsBody))
	reqNotExists.Header.Set("Authorization", "Bearer "+jwtTok)
	reqNotExists.Header.Set("Content-Type", "application/json")
	rwNotExists := httptest.NewRecorder()
	handler.ServeHTTP(rwNotExists, reqNotExists)
	if rwNotExists.Code != http.StatusOK {
		t.Fatalf("notexists status=%d body=%s", rwNotExists.Code, rwNotExists.Body.String())
	}
	var missing []map[string]any
	if err := json.Unmarshal(rwNotExists.Body.Bytes(), &missing); err != nil {
		t.Fatalf("解析 notexists 响应失败: %v", err)
	}
	if len(missing) != 1 {
		t.Fatalf("库内仅有剧集时，notexists 查电影应返回缺失(len=1)，实际=%s", rwNotExists.Body.String())
	}
}

// TestWebhookSingleEventPublish 验证 P1-10：
// 收到 Webhook 请求时，EventWebhookReceived 严格仅发布 1 次（消除路由与 WebhookProc 的双重发布）。
func TestWebhookSingleEventPublish(t *testing.T) {
	bus := eventbus.New(16)
	defer bus.Close()

	var publishCount atomic.Int32
	unsub := bus.Subscribe(domain.EventWebhookReceived, func(_ context.Context, _ domain.Event) {
		publishCount.Add(1)
	})
	defer unsub()

	wp := &mediaserver.WebhookProcessor{
		Publisher:    bus,
		ConfirmStore: mediaserver.NewMemoryDeleteConfirmStore(),
	}
	srv, _, _, _ := setupMediaServerFixesTestServer(t, nil, bus, wp)
	handler := srv.Handler()

	payload := `{"Event":"playback.start","Server":{"Name":"Emby"},"Item":{"Id":"101","Name":"Dune","Type":"Movie"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook?token=ms_fix_api_token", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rw := httptest.NewRecorder()
	handler.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("Webhook 期望 200，实际=%d body=%s", rw.Code, rw.Body.String())
	}

	// 等待异步事件总线投递稳定
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && publishCount.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	if got := publishCount.Load(); got != 1 {
		t.Fatalf("EventWebhookReceived 必须严格发布 1 次，实际=%d", got)
	}
}
