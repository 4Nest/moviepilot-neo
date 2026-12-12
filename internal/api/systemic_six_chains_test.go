package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type stubOverlayDownloadDriver struct {
	torrents []downloader.TorrentItem
	files    map[string][]downloader.TorrentFile
}

func (d *stubOverlayDownloadDriver) Type() string                         { return downloader.TypeQBittorrent }
func (d *stubOverlayDownloadDriver) Name() string                         { return "qb" }
func (d *stubOverlayDownloadDriver) Ping(context.Context) (string, error) { return "v5.0.0", nil }
func (d *stubOverlayDownloadDriver) AddTorrent(context.Context, downloader.AddOptions) (*downloader.AddResult, error) {
	return &downloader.AddResult{Hash: "0000000000000000000000000000000000000001"}, nil
}
func (d *stubOverlayDownloadDriver) ListTorrents(context.Context, downloader.ListFilter) ([]downloader.TorrentItem, error) {
	return d.torrents, nil
}
func (d *stubOverlayDownloadDriver) GetTorrentFiles(_ context.Context, hash string) ([]downloader.TorrentFile, error) {
	return d.files[strings.ToLower(hash)], nil
}
func (d *stubOverlayDownloadDriver) SetWantedFiles(context.Context, string, []int, []int) error {
	return nil
}
func (d *stubOverlayDownloadDriver) StartTorrents(context.Context, []string) error { return nil }
func (d *stubOverlayDownloadDriver) StopTorrents(context.Context, []string) error  { return nil }
func (d *stubOverlayDownloadDriver) RemoveTorrents(context.Context, []string, bool) (*downloader.DeleteResult, error) {
	return &downloader.DeleteResult{}, nil
}
func (d *stubOverlayDownloadDriver) SetTorrentTags(context.Context, []string, []string, bool) error {
	return nil
}
func (d *stubOverlayDownloadDriver) SetTorrentCategory(context.Context, []string, string) error {
	return nil
}
func (d *stubOverlayDownloadDriver) SetSpeedLimit(context.Context, downloader.SpeedLimit) error {
	return nil
}
func (d *stubOverlayDownloadDriver) GetTransferStats(context.Context) (*downloader.TransferStats, error) {
	return &downloader.TransferStats{}, nil
}
func (d *stubOverlayDownloadDriver) Reannounce(context.Context, []string) error { return nil }

func TestSystemicSixChains_APIAndDownloadAndNetTestAndDiagnosticZip(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(tmpDir, "neo.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	defer database.Close()

	const apiToken = "mp_admin_test_api_token_9876543210"
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		Superuser:                        "admin",
		SuperuserPassword:                "AdminPassword123!",
		SecretKey:                        "test-secret-key-for-six-chains-1234567890",
		ResourceSecretKey:                "test-resource-secret-key-for-six-chains",
		APIToken:                         apiToken,
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{
		LogDir:        boot.LogDir,
		DefaultLevel:  "INFO",
		MaxTotalBytes: 20 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("logging.NewManager failed: %v", err)
	}
	defer func() { _ = logMgr.Close(context.Background()) }()
	logMgr.Logger(domain.ScopeSystem).Info("系统初始化日志用于诊断包校验")
	logMgr.Logger(domain.ScopeSubscribe).Info("订阅执行日志用于诊断包校验")

	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatalf("EnsureDefaultAdmin failed: %v", err)
	}

	// 1. 模拟 Emby 4.x：HEAD 返回 404，GET /emby/Users 与 GET /emby/System/Info/Public 返回 200
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/emby/Users" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
			})
			return
		}
		if r.URL.Path == "/emby/System/Info/Public" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ServerName": "TestEmby", "Version": "4.10.0"})
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()

	msMgr := mediaserver.NewManager(time.Second, nil)
	if _, err := msMgr.Register(mediaserver.ServerConfig{
		Name:    "Emby",
		Type:    mediaserver.ServerTypeEmby,
		Host:    embySrv.URL + "/emby",
		APIKey:  "emby-key",
		Enabled: true,
	}); err != nil {
		t.Fatalf("register emby failed: %v", err)
	}

	// 2. 模拟下载器：裸 S01 种子《工地恋歌》，但选中视频文件为 S01E05.mkv
	const redLightHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := database.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path:         "/media/downloads/tv",
		Type:         string(domain.MediaTypeTV),
		Title:        "工地恋歌",
		Year:         "2026",
		TMDBID:       301234,
		Seasons:      "S01",
		Episodes:     "", // 模拟存量空 episodes
		Downloader:   "qb",
		DownloadHash: redLightHash,
		TorrentName:  "Red.Light.Elegy.S01.1080p.Disney+.WEB-DL.AAC.2.0.H.264-CHDWEB",
		TorrentSite:  "彩虹岛",
	}); err != nil {
		t.Fatalf("InsertDownloadHistory failed: %v", err)
	}
	dlMgr := downloader.NewMultiManager(nil)
	dlMgr.RegisterDriver(downloader.InstanceConfig{Name: "qb", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, &stubOverlayDownloadDriver{
		torrents: []downloader.TorrentItem{{
			Hash:     redLightHash,
			Name:     "Red.Light.Elegy.S01.1080p.Disney+.WEB-DL.AAC.2.0.H.264-CHDWEB",
			Size:     895 * 1024 * 1024,
			Progress: 50,
			State:    "downloading",
			Tags:     []string{downloader.DefaultTorrentTag},
		}},
		files: map[string][]downloader.TorrentFile{
			redLightHash: {
				{Index: 0, Name: "Red.Light.Elegy.S01/Red.Light.Elegy.S01E05.1080p.WEB-DL.mkv", Size: 895 * 1024 * 1024, Wanted: true},
				{Index: 1, Name: "Red.Light.Elegy.S01/Red.Light.Elegy.S01E06.1080p.WEB-DL.mkv", Size: 890 * 1024 * 1024, Wanted: false},
			},
		},
	})

	lexEng := metainfo.NewEngine(metainfo.ParseOptions{})
	srv := NewServer(Dependencies{
		Config:      cfgMgr,
		DB:          database,
		Auth:        authSvc,
		Logs:        logMgr,
		Cache:       cache.NewShardedLRU(256, 4),
		Downloader:  dlMgr,
		MediaServer: msMgr,
		Recognizer:  lexEng,
		LexEngine:   lexEng,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 登录拿交互式管理员 JWT
	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "AdminPassword123!")
	loginResp, err := http.PostForm(ts.URL+"/api/v1/login/access-token", form)
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("登录失败: resp=%v err=%v", loginResp, err)
	}
	var tokRes struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(loginResp.Body).Decode(&tokRes)
	_ = loginResp.Body.Close()
	adminJWT := tokRes.AccessToken
	if adminJWT == "" {
		t.Fatalf("登录未返回 access_token")
	}

	// 验证 A：下载页裸 S01 种子自动从下载器选中文件推导 E05 并回写历史
	t.Run("DownloadList_InfersEpisodesFromTorrentFiles", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/download", nil)
		req.Header.Set("Authorization", "Bearer "+adminJWT)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/v1/download error: %v", err)
		}
		defer resp.Body.Close()
		var rows []map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if len(rows) != 1 {
			t.Fatalf("期望 1 条下载任务，实际 %d", len(rows))
		}
		if got := rows[0]["season_episode"]; got != "S01 E05" {
			t.Fatalf("期望 season_episode=S01 E05，实际 %v", got)
		}
		histMap, _ := database.GetDownloadHistoryByHashes(ctx, []string{redLightHash})
		if histMap[redLightHash].Episodes != "E05" {
			t.Fatalf("期望自动回写 downloadhistory.episodes=E05，实际 %q", histMap[redLightHash].Episodes)
		}
	})

	// 验证 B：Emby 4.x 自检（HEAD 404 -> 走真实客户端 GET /emby/Users 返回 HTTP 200，且支持直接 URL GET 回退）
	t.Run("NetTest_EmbyHead404ResolvesTo200", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/nettest?target_id=mediaserver:Emby", nil)
		req.Header.Set("Authorization", "Bearer "+adminJWT)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("nettest error: %v", err)
		}
		defer resp.Body.Close()
		var res APIResponse
		_ = json.NewDecoder(resp.Body).Decode(&res)
		if !res.Success {
			t.Fatalf("Emby 自检应成功，实际 message=%q", res.Message)
		}

		// 直接按 URL 探测（模拟外部 URL HEAD 返回 404 / GET 返回 200）
		req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/nettest?url="+embySrv.URL+"/emby/System/Info/Public", nil)
		req2.Header.Set("Authorization", "Bearer "+adminJWT)
		resp2, err := http.DefaultClient.Do(req2)
		if err != nil {
			t.Fatalf("nettest url error: %v", err)
		}
		defer resp2.Body.Close()
		var res2 APIResponse
		_ = json.NewDecoder(resp2.Body).Decode(&res2)
		if !res2.Success {
			t.Fatalf("HEAD 返回 404 时应自动回退 GET 并成功，实际 message=%q", res2.Message)
		}
	})

	// 验证 C：管理员全局 API_TOKEN 允许读写识别词等业务规则，同时严格拦截 Downloaders/MediaServers 等凭证配置
	t.Run("SettingAuth_APITokenAllowsCustomIdentifiersBlocksCredentials", func(t *testing.T) {
		rules := []string{"S02E=>S01E && S01E<>2025 >> EP+12"}
		bodyBytes, _ := json.Marshal(rules)
		reqPost, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/system/setting/CustomIdentifiers", bytes.NewReader(bodyBytes))
		reqPost.Header.Set("X-API-KEY", apiToken)
		reqPost.Header.Set("Content-Type", "application/json")
		respPost, err := http.DefaultClient.Do(reqPost)
		if err != nil {
			t.Fatalf("POST CustomIdentifiers error: %v", err)
		}
		defer respPost.Body.Close()
		if respPost.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(respPost.Body)
			t.Fatalf("API_TOKEN 写 CustomIdentifiers 应返回 200，实际 %d: %s", respPost.StatusCode, string(raw))
		}

		reqGet, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/setting/CustomIdentifiers", nil)
		reqGet.Header.Set("X-API-KEY", apiToken)
		respGet, err := http.DefaultClient.Do(reqGet)
		if err != nil {
			t.Fatalf("GET CustomIdentifiers error: %v", err)
		}
		defer respGet.Body.Close()
		if respGet.StatusCode != http.StatusOK {
			t.Fatalf("API_TOKEN 读 CustomIdentifiers 应返回 200，实际 %d", respGet.StatusCode)
		}

		// 凭证/系统敏感键必须继续 403 拦截
		for _, blockedKey := range []string{"Downloaders", "MediaServers", "Storages", "API_TOKEN"} {
			reqBlk, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/setting/"+blockedKey, nil)
			reqBlk.Header.Set("X-API-KEY", apiToken)
			respBlk, err := http.DefaultClient.Do(reqBlk)
			if err != nil {
				t.Fatalf("GET %s error: %v", blockedKey, err)
			}
			_ = respBlk.Body.Close()
			if respBlk.StatusCode != http.StatusForbidden {
				t.Fatalf("API_TOKEN 读取敏感/凭证键 %s 必须返回 403，实际 %d", blockedKey, respBlk.StatusCode)
			}
		}
	})

	// 验证 D：诊断包下载 diagnostic-bundle.zip 返回非空标准 ZIP，含 all.log 与 diagnostic_summary.json
	t.Run("LoggingDownload_DiagnosticBundleNonEmptyZip", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/system/logging/download/diagnostic-bundle.zip", nil)
		req.Header.Set("Authorization", "Bearer "+adminJWT)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("download diagnostic bundle error: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("期望 HTTP 200，实际 %d", resp.StatusCode)
		}
		zipBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read zip failed: %v", err)
		}
		zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		if err != nil {
			t.Fatalf("invalid zip: %v", err)
		}
		found := make(map[string]uint64)
		for _, f := range zr.File {
			found[f.Name] = f.UncompressedSize64
		}
		if found["all.log"] == 0 {
			t.Fatalf("诊断包缺少非空 all.log，实际文件: %v", found)
		}
		if found["diagnostic_summary.json"] == 0 {
			t.Fatalf("诊断包缺少 diagnostic_summary.json，实际文件: %v", found)
		}
		if _, hasFakePlugin := found["plugin_diagnostic-bundle.log"]; hasFakePlugin {
			t.Fatalf("绝不应把 diagnostic-bundle 当作插件名打包: %v", found)
		}
	})
}
