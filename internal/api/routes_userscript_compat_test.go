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

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type captureAddDownloadDriver struct {
	mu       sync.Mutex
	captured []downloader.AddOptions
}

func (d *captureAddDownloadDriver) Name() string                         { return "qB-Main" }
func (d *captureAddDownloadDriver) Type() string                         { return downloader.TypeQBittorrent }
func (d *captureAddDownloadDriver) Ping(context.Context) (string, error) { return "v5.0", nil }
func (d *captureAddDownloadDriver) AddTorrent(_ context.Context, opts downloader.AddOptions) (*downloader.AddResult, error) {
	d.mu.Lock()
	d.captured = append(d.captured, opts)
	idx := len(d.captured)
	d.mu.Unlock()
	return &downloader.AddResult{
		Hash: strings.Repeat("a", 39) + string(rune('0'+idx)),
		Name: opts.FileName,
	}, nil
}
func (d *captureAddDownloadDriver) StartTorrents(context.Context, []string) error { return nil }
func (d *captureAddDownloadDriver) StopTorrents(context.Context, []string) error  { return nil }
func (d *captureAddDownloadDriver) RemoveTorrents(context.Context, []string, bool) (*downloader.DeleteResult, error) {
	return &downloader.DeleteResult{}, nil
}
func (d *captureAddDownloadDriver) SetTorrentTags(context.Context, []string, []string, bool) error {
	return nil
}
func (d *captureAddDownloadDriver) SetTorrentCategory(context.Context, []string, string) error {
	return nil
}
func (d *captureAddDownloadDriver) SetSpeedLimit(context.Context, downloader.SpeedLimit) error {
	return nil
}
func (d *captureAddDownloadDriver) GetTransferStats(context.Context) (*downloader.TransferStats, error) {
	return &downloader.TransferStats{}, nil
}
func (d *captureAddDownloadDriver) GetTorrentFiles(context.Context, string) ([]downloader.TorrentFile, error) {
	return nil, nil
}
func (d *captureAddDownloadDriver) SetWantedFiles(context.Context, string, []int, []int) error {
	return nil
}
func (d *captureAddDownloadDriver) Reannounce(context.Context, []string) error { return nil }
func (d *captureAddDownloadDriver) ListTorrents(context.Context, downloader.ListFilter) ([]downloader.TorrentItem, error) {
	return nil, nil
}

func doAPIKeyJSON(t *testing.T, method, targetURL, apiKey string, payload any) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, targetURL, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("X-Api-Key", apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestUserscriptPushV2V3Compatibility(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// Mock PT 种子下载服务：校验后端预拉 .torrent 时发送的是数据库真实 Cookie，绝非脱敏掩码
	var gotTorrentCookie string
	ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTorrentCookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write([]byte("d8:announce20:http://tracker.local4:infod4:name11:frieren.mkv12:piece lengthi16384e6:pieces20:01234567890123456789ee"))
	}))
	defer ptSrv.Close()

	// Mock TMDB 服务
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/3")
		switch p {
		case "/tv/1399":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                 1399,
				"name":               "葬送的芙莉莲",
				"original_name":      "葬送のフリーレン",
				"first_air_date":     "2023-09-29",
				"number_of_seasons":  2,
				"number_of_episodes": 28,
				"seasons": []map[string]any{
					{"season_number": 1, "episode_count": 4, "name": "第 1 季"},
					{"season_number": 2, "episode_count": 2, "name": "第 2 季"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	const apiKey = "userscript_compat_api_token_2026"
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3819,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "userscript_compat_secret_001",
		ResourceSecretKey:                "userscript_compat_res_secret_001",
		APIToken:                         apiKey,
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
	defer logMgr.Close(ctx)

	bus := eventbus.New(64)
	defer bus.Close()
	lru := cache.NewShardedLRU(128, 4)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	// 写入测试目录配置（供 GET /api/v1/download/paths 返回）
	if err := database.SetConfig(ctx, "Directories", []any{
		map[string]any{"name": "动漫剧集", "storage": "local", "download_path": "/downloads/anime", "priority": 2, "media_type": "电视剧", "media_category": "动漫", "enabled": true},
		map[string]any{"name": "电影目录", "storage": "local", "download_path": "/downloads/movies", "priority": 1, "media_type": "电影", "enabled": true},
		map[string]any{"name": "禁用目录", "storage": "local", "download_path": "/downloads/disabled", "priority": 0, "enabled": false},
		map[string]any{"name": "无路径目录", "storage": "local", "download_path": "", "priority": 0, "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}

	// 写入测试站点（根域 m-team.cc，开代理 proxy=1，有真实 Cookie）
	const realCookie = "uid=9527; pass=real_secret_pass_8888"
	insertedSite, err := database.UpsertSite(ctx, &db.SiteRow{
		Name:     "M-Team",
		Domain:   "m-team.cc",
		URL:      "https://m-team.cc",
		Pri:      1,
		Cookie:   realCookie,
		Proxy:    1,
		IsActive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	siteID := insertedSite.ID

	tmdbCli := metadata.NewTMDBClient(metadata.TMDBConfig{
		APIKeyOrToken: "0123456789abcdef0123456789abcdef",
		BaseURL:       tmdbSrv.URL + "/3",
		HTTPClient:    tmdbSrv.Client(),
	})
	metaAgg := metadata.NewAggregator(metadata.AggregatorConfig{TMDB: tmdbCli})
	lexEngine := metainfo.NewEngine(metainfo.ParseOptions{})
	mediaChain := chain.NewMediaChain(lexEngine, chain.NewMetadataAggregatorAdapter(metaAgg, tmdbCli))

	capDrv := &captureAddDownloadDriver{}
	dlMgr := downloader.NewMultiManager(nil)
	dlMgr.RegisterDriver(downloader.InstanceConfig{
		Name:    "qB-Main",
		Type:    downloader.TypeQBittorrent,
		Enabled: true,
		Default: true,
	}, capDrv)

	subRepo := chain.NewDBSubscribeRepository(database)
	subChain := chain.NewSubscribeChain(chain.SubscribeChainDeps{
		Repo: subRepo,
	})

	srv := api.NewServer(api.Dependencies{
		Config:         cfgMgr,
		DB:             database,
		Logs:           logMgr,
		Cache:          lru,
		Bus:            bus,
		Auth:           authSvc,
		Recognizer:     lexEngine,
		Metadata:       metaAgg,
		MediaChain:     mediaChain,
		Downloader:     dlMgr,
		SubscribeRepo:  subRepo,
		SubscribeChain: subChain,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 验证 X-Api-Key 登录校验
	resp, body := doAPIKeyJSON(t, http.MethodGet, ts.URL+"/api/v1/user/current", apiKey, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"admin"`) {
		t.Fatalf("GET /user/current 失败: status=%d body=%s", resp.StatusCode, string(body))
	}

	// 2. 验证新增的 GET /api/v1/download/paths
	resp, body = doAPIKeyJSON(t, http.MethodGet, ts.URL+"/api/v1/download/paths", apiKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /download/paths 失败: status=%d body=%s", resp.StatusCode, string(body))
	}
	var paths []struct {
		Name         string `json:"name"`
		DownloadPath string `json:"download_path"`
		SavePath     string `json:"save_path"`
		Priority     int    `json:"priority"`
	}
	if err := json.Unmarshal(body, &paths); err != nil || len(paths) != 2 {
		t.Fatalf("GET /download/paths 返回条目异常: err=%v body=%s", err, string(body))
	}
	if paths[0].DownloadPath != "/downloads/movies" || paths[0].SavePath != "/downloads/movies" || paths[1].DownloadPath != "/downloads/anime" {
		t.Fatalf("GET /download/paths 排序或字段异常: %+v", paths)
	}

	// 3. 验证 GET /api/v1/media/themoviedb:1399?type_name=电视剧
	resp, body = doAPIKeyJSON(t, http.MethodGet, ts.URL+"/api/v1/media/themoviedb:1399?type_name=%E7%94%B5%E8%A7%86%E5%89%A7", apiKey, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"葬送的芙莉莲"`) {
		t.Fatalf("GET /media/themoviedb:1399 失败: status=%d body=%s", resp.StatusCode, string(body))
	}

	// 4. 验证 POST /api/v1/subscribe/ + GET /api/v1/subscribe/media/themoviedb:1399?season=1
	resp, body = doAPIKeyJSON(t, http.MethodPost, ts.URL+"/api/v1/subscribe/", apiKey, map[string]any{
		"name":         "葬送的芙莉莲",
		"type":         "电视剧",
		"year":         "2023",
		"tmdbid":       1399,
		"media_source": "themoviedb",
		"media_id":     "1399",
		"season":       1,
		"best_version": 1,
		"save_path":    "local:/downloads/anime",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
		t.Fatalf("POST /subscribe/ 失败: status=%d body=%s", resp.StatusCode, string(body))
	}
	resp, body = doAPIKeyJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/media/themoviedb:1399?season=1", apiKey, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"tmdbid":1399`) || !strings.Contains(string(body), `"/downloads/anime"`) {
		t.Fatalf("GET /subscribe/media/themoviedb:1399?season=1 失败: status=%d body=%s", resp.StatusCode, string(body))
	}

	// 5. 验证 GET /api/v1/site/domain/kp.m-team.cc 子域名匹配 m-team.cc
	resp, body = doAPIKeyJSON(t, http.MethodGet, ts.URL+"/api/v1/site/domain/kp.m-team.cc", apiKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /site/domain/kp.m-team.cc 失败: status=%d body=%s", resp.StatusCode, string(body))
	}
	var siteResp struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Cookie string `json:"cookie"`
		Proxy  int    `json:"proxy"`
	}
	if err := json.Unmarshal(body, &siteResp); err != nil || siteResp.ID != siteID || siteResp.Proxy != 1 {
		t.Fatalf("GET /site/domain/kp.m-team.cc 字段异常: err=%v resp=%+v", err, siteResp)
	}
	if !strings.Contains(siteResp.Cookie, "******") {
		t.Fatalf("GET /site/domain 应返回脱敏 Cookie，实际=%q", siteResp.Cookie)
	}

	// 6. 验证 POST /api/v1/download/ 完整模拟油猴脚本剧集推送（seasons 为对象 + site_proxy 为整型 1 + 脱敏 cookie + local: 路径）
	resp, body = doAPIKeyJSON(t, http.MethodPost, ts.URL+"/api/v1/download/", apiKey, map[string]any{
		"media_in": map[string]any{
			"type":              "电视剧",
			"title":             "葬送的芙莉莲",
			"year":              2023,
			"tmdb_id":           1399,
			"number_of_seasons": 2,
			"seasons": map[string][]int{
				"1": {1, 2, 3, 4},
				"2": {1, 2},
			},
		},
		"torrent_in": map[string]any{
			"site":        0, // 刻意不传 site id，验证通过 page_url 子域 kp.m-team.cc 命中真实站点 Cookie
			"site_name":   "",
			"site_cookie": siteResp.Cookie,
			"site_ua":     "Mozilla/5.0",
			"site_proxy":  siteResp.Proxy, // int 1
			"site_order":  1,
			"title":       "Frieren.S01E01.1080p.WEB-DL",
			"description": "葬送的芙莉莲 第01集",
			"enclosure":   ptSrv.URL + "/download.php?id=999",
			"page_url":    "https://kp.m-team.cc/detail/999",
			"size":        1500000000,
			"seeders":     42,
			"hit_and_run": true,
		},
		"save_path": "local:/downloads/anime",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
		t.Fatalf("POST /download/ 油猴剧集推送失败: status=%d body=%s", resp.StatusCode, string(body))
	}
	if gotTorrentCookie != realCookie {
		t.Fatalf("预拉种子应使用数据库真实 Cookie=%q，实际=%q", realCookie, gotTorrentCookie)
	}
	if len(capDrv.captured) != 1 || capDrv.captured[0].SavePath != "/downloads/anime" || len(capDrv.captured[0].TorrentBytes) == 0 {
		t.Fatalf("下载器收到的参数异常: %+v", capDrv.captured)
	}

	// 7. 验证 POST /api/v1/download/add 强制未识别推送（allow_unrecognized + site_proxy: 0 + 磁力链接）
	resp, body = doAPIKeyJSON(t, http.MethodPost, ts.URL+"/api/v1/download/add", apiKey, map[string]any{
		"allow_unrecognized": true,
		"torrent_in": map[string]any{
			"site":        0,
			"site_cookie": "xx******yy",
			"site_proxy":  0,
			"title":       "Some.Unrecognized.Release.1080p",
			"enclosure":   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
			"page_url":    "https://nyaa.si/view/12345",
		},
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
		t.Fatalf("POST /download/add 强制推送失败: status=%d body=%s", resp.StatusCode, string(body))
	}
	if len(capDrv.captured) != 2 || !strings.HasPrefix(capDrv.captured[1].Magnet, "magnet:?") {
		t.Fatalf("下载器未收到磁力任务: %+v", capDrv.captured)
	}
}
