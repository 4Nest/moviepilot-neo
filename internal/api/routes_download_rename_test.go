package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type stubMixedDownloadDriver struct {
	items []downloader.TorrentItem
}

func (d *stubMixedDownloadDriver) Name() string                         { return "qb-test" }
func (d *stubMixedDownloadDriver) Type() string                         { return downloader.TypeQBittorrent }
func (d *stubMixedDownloadDriver) Ping(context.Context) (string, error) { return "v5.0", nil }
func (d *stubMixedDownloadDriver) AddTorrent(context.Context, downloader.AddOptions) (*downloader.AddResult, error) {
	return &downloader.AddResult{}, nil
}
func (d *stubMixedDownloadDriver) StartTorrents(context.Context, []string) error { return nil }
func (d *stubMixedDownloadDriver) StopTorrents(context.Context, []string) error  { return nil }
func (d *stubMixedDownloadDriver) RemoveTorrents(context.Context, []string, bool) (*downloader.DeleteResult, error) {
	return &downloader.DeleteResult{}, nil
}
func (d *stubMixedDownloadDriver) SetTorrentTags(context.Context, []string, []string, bool) error {
	return nil
}
func (d *stubMixedDownloadDriver) SetTorrentCategory(context.Context, []string, string) error {
	return nil
}
func (d *stubMixedDownloadDriver) SetSpeedLimit(context.Context, downloader.SpeedLimit) error {
	return nil
}
func (d *stubMixedDownloadDriver) GetTransferStats(context.Context) (*downloader.TransferStats, error) {
	return &downloader.TransferStats{}, nil
}
func (d *stubMixedDownloadDriver) GetTorrentFiles(context.Context, string) ([]downloader.TorrentFile, error) {
	return nil, nil
}
func (d *stubMixedDownloadDriver) SetWantedFiles(context.Context, string, []int, []int) error {
	return nil
}
func (d *stubMixedDownloadDriver) Reannounce(context.Context, []string) error { return nil }
func (d *stubMixedDownloadDriver) ListTorrents(_ context.Context, filter downloader.ListFilter) ([]downloader.TorrentItem, error) {
	if filter.Status == "" {
		return d.items, nil
	}
	var out []downloader.TorrentItem
	for _, it := range d.items {
		if filter.Status == "seeding" && it.State == "seeding" {
			out = append(out, it)
		} else if filter.Status == "completed" && it.IsCompleted {
			out = append(out, it)
		} else if filter.Status == "paused" && it.IsPaused {
			out = append(out, it)
		}
	}
	return out, nil
}

func TestDownloadListHidesCompletedAndRenameComplexJinjaEndToEnd(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3809,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "download_rename_secret_key_001",
		ResourceSecretKey:                "download_rename_res_secret_001",
		APIToken:                         "download_rename_api_token",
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

	bus := eventbus.New(32)
	defer bus.Close()
	lru := cache.NewShardedLRU(128, 4)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. 注入含「下载中 / 暂停未完成 / 做种已完成 / 暂停已完成」4 种任务的模拟下载器
	dlMgr := downloader.NewMultiManager(nil)
	dlMgr.RegisterDriver(downloader.InstanceConfig{
		Name: "qb-test", Type: downloader.TypeQBittorrent, Enabled: true,
	}, &stubMixedDownloadDriver{
		items: []downloader.TorrentItem{
			{Hash: "1111111111111111111111111111111111111111", Name: "Active.Download.2026.1080p", Progress: 42.5, State: "downloading", IsCompleted: false},
			{Hash: "2222222222222222222222222222222222222222", Name: "Paused.Unfinished.2026.1080p", Progress: 18.0, State: "paused", IsPaused: true, IsCompleted: false},
			{Hash: "3333333333333333333333333333333333333333", Name: "Your.Name.2016.2160p.UHD.BluRay.Remux", Progress: 100.0, State: "seeding", IsCompleted: true, Tags: []string{"MOVIEPILOT", "已整理"}},
			{Hash: "4444444444444444444444444444444444444444", Name: "Pending.Transfer.Done.2025.2160p", Progress: 100.0, State: "seeding", IsCompleted: true, Tags: []string{"MOVIEPILOT"}},
		},
	})

	srv := api.NewServer(api.Dependencies{
		Config:     cfgMgr,
		DB:         database,
		Logs:       logMgr,
		Cache:      lru,
		Bus:        bus,
		Auth:       authSvc,
		Recognizer: metainfo.NewEngine(metainfo.ParseOptions{}),
		Downloader: dlMgr,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	adminToken := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 默认 GET /api/v1/download 必须仅返回 2 条未完成任务（彻底隐藏已做种/已完成的任务）
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/download", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/download status=%d", resp.StatusCode)
	}
	var activeList []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&activeList); err != nil {
		t.Fatalf("decode activeList: %v", err)
	}
	if len(activeList) != 2 {
		t.Fatalf("默认下载管理应隐藏已完成/做种中任务，仅保留 2 条未完成任务，实际=%d", len(activeList))
	}

	// 显式 ?status=active 返回未完成任务 + 已下完但尚未整理的任务（排除带「已整理」标签的保种任务）
	reqActive, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/download?status=active", nil)
	reqActive.Header.Set("Authorization", "Bearer "+adminToken)
	respActive, err := http.DefaultClient.Do(reqActive)
	if err != nil {
		t.Fatal(err)
	}
	defer respActive.Body.Close()
	var activeAndPending []map[string]any
	_ = json.NewDecoder(respActive.Body).Decode(&activeAndPending)
	if len(activeAndPending) != 3 {
		t.Fatalf("?status=active 应排除已整理保种并保留 3 条（2 未完成 + 1 待整理），实际=%d", len(activeAndPending))
	}

	// 显式 ?status=all 返回全部 4 条
	reqAll, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/download?status=all", nil)
	reqAll.Header.Set("Authorization", "Bearer "+adminToken)
	respAll, err := http.DefaultClient.Do(reqAll)
	if err != nil {
		t.Fatal(err)
	}
	defer respAll.Body.Close()
	var allList []map[string]any
	_ = json.NewDecoder(respAll.Body).Decode(&allList)
	if len(allList) != 4 {
		t.Fatalf("?status=all 应返回全部 4 条，实际=%d", len(allList))
	}

	// 2. 验证复杂 Jinja2 模板（带历史 \' 转义）与非法后缀 .1-Kibo@ADE 防护
	complexTpl := `{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/{{title}}{% if year %} ({{year}}){% endif %}{% set aud = audioCodec | replace(\'DTS-HD MA \', \'DTS-HD.MA\') if audioCodec else \'\' %}{% if videoFormat or resourceType or videoCodec or effect or aud or releaseGroup %} - {% if videoFormat %}[{{videoFormat}}] {% endif %}{{ [resourceType, videoCodec, effect, aud] | select | join(\'.\') | replace(\' \', \'.\') }}{% if releaseGroup %}-{{releaseGroup}}{% endif %}{% endif %}{{fileExt}}`
	_ = database.SetConfig(ctx, "Env:MOVIE_RENAME_FORMAT", complexTpl)
	mediaRoot := filepath.Join(tmpDir, "media")
	_ = database.SetConfig(ctx, "Directories", []map[string]any{{
		"name":                    "默认",
		"library_path":            mediaRoot,
		"library_storage":         "local",
		"library_type_folder":     false,
		"library_category_folder": false,
	}})

	rawName := "Your Name 2016 2160p UHD BluRay Remux HEVC HDR DTS-HD MA 5.1-Kibo@ADE"
	reqName, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/transfer/name?filename="+url.QueryEscape(rawName), nil)
	reqName.Header.Set("Authorization", "Bearer "+adminToken)
	respName, err := http.DefaultClient.Do(reqName)
	if err != nil {
		t.Fatal(err)
	}
	defer respName.Body.Close()
	var nameResp struct {
		Success bool `json:"success"`
		Data    struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	_ = json.NewDecoder(respName.Body).Decode(&nameResp)
	want := "Your Name (2016)/Your Name (2016) - [2160p] UHD.BluRay.REMUX.HEVC.HDR.DTS-HD.MA5.1-Kibo@ADE.mkv"
	if !nameResp.Success || nameResp.Data.Name != want {
		t.Fatalf("transfer/name 复杂 Jinja2 预览不符:\nwant: %s\ngot:  %s", want, nameResp.Data.Name)
	}

	// 显式开启 library_type_folder=true 时自动加类型目录前缀
	reqNameType, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/transfer/name?filename="+url.QueryEscape(rawName)+"&library_type_folder=true", nil)
	reqNameType.Header.Set("Authorization", "Bearer "+adminToken)
	respNameType, err := http.DefaultClient.Do(reqNameType)
	if err != nil {
		t.Fatal(err)
	}
	defer respNameType.Body.Close()
	var nameTypeResp struct {
		Success bool `json:"success"`
		Data    struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	_ = json.NewDecoder(respNameType.Body).Decode(&nameTypeResp)
	if !nameTypeResp.Success || !strings.HasPrefix(nameTypeResp.Data.Name, "电影/") {
		t.Fatalf("library_type_folder=true 应自动添加电影/前缀，实际=%s", nameTypeResp.Data.Name)
	}

	// 3. 验证 POST /api/v1/transfer/manual (dry_run=true) 支持目录展开与复杂 Jinja2 重命名
	srcDir := filepath.Join(tmpDir, "downloads", "Your.Name.2016.2160p.UHD.BluRay.Remux.HEVC.HDR.DTS-HD.MA.5.1-Kibo@ADE")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "Your.Name.2016.2160p.UHD.BluRay.Remux.HEVC.HDR.DTS-HD.MA.5.1.-Kibo@ADE.mkv")
	if err := os.WriteFile(srcFile, []byte("mock-mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"path":    srcDir,
		"dry_run": true,
	})
	reqManual, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/transfer/manual", bytes.NewReader(bodyBytes))
	reqManual.Header.Set("Authorization", "Bearer "+adminToken)
	reqManual.Header.Set("Content-Type", "application/json")
	respManual, err := http.DefaultClient.Do(reqManual)
	if err != nil {
		t.Fatal(err)
	}
	defer respManual.Body.Close()
	var manualResp struct {
		Success bool `json:"success"`
		Data    struct {
			Items []struct {
				Src        string `json:"src"`
				TargetPath string `json:"target_path"`
				Target     string `json:"target"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.NewDecoder(respManual.Body).Decode(&manualResp)
	if !manualResp.Success || len(manualResp.Data.Items) != 1 {
		t.Fatalf("目录手动整理 dry_run 应展开 1 个视频文件，实际=%+v", manualResp)
	}
	gotItem := manualResp.Data.Items[0]
	if gotItem.Src != srcFile || gotItem.TargetPath != want {
		t.Fatalf("manual dry_run 重命名不符:\nsrc=%s\nwant=%s\ngot=%s", gotItem.Src, want, gotItem.TargetPath)
	}
	if !strings.HasPrefix(gotItem.Target, mediaRoot+"/") {
		t.Fatalf("dest_root 为空时应自动采用 Directories 默认本地库根目录 %s，实际=%s", mediaRoot, gotItem.Target)
	}
}
