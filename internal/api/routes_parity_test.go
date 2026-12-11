package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func doAuthedJSON(t *testing.T, method, targetURL, token string, payload any) (*http.Response, []byte) {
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
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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

func loginTestToken(t *testing.T, baseURL, username, password string) string {
	t.Helper()
	form := url.Values{}
	form.Set("username", username)
	form.Set("password", password)
	resp, err := http.PostForm(baseURL+"/api/v1/login/access-token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.AccessToken == "" {
		t.Fatalf("登录失败 status=%d", resp.StatusCode)
	}
	return out.AccessToken
}

func TestParityP0BackendClosures(t *testing.T) {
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
		SecretKey:                        "parity_test_secret_key_001",
		ResourceSecretKey:                "parity_test_res_secret_001",
		APIToken:                         "parity_global_api_token",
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
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	// 创建一个非管理员普通用户验证个人资料与 MFA 权限放行
	hashedNormal, err := auth.HashPassword("Normal@2026!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(ctx,
		`INSERT INTO user (name, email, hashed_password, is_active, is_superuser, is_otp) VALUES (?, ?, ?, ?, ?, ?)`,
		"alice", "alice@example.com", hashedNormal, true, false, false,
	); err != nil {
		t.Fatal(err)
	}

	// 真实 qBittorrent HTTP API 仿真桩：校验 multipart 二进制 .torrent 文件上传
	var (
		qbMu              sync.Mutex
		qbUploadCount     int
		qbUploadedTorrent []byte
		qbActiveHash      string
	)
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "mock-sid"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v5.0.0-parity"))
		case "/api/v2/torrents/add":
			if err := r.ParseMultipartForm(8 << 20); err == nil {
				if f, _, ferr := r.FormFile("torrents"); ferr == nil {
					defer f.Close()
					b, _ := io.ReadAll(f)
					qbMu.Lock()
					qbUploadCount++
					qbUploadedTorrent = b
					qbMu.Unlock()
				}
			}
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			w.Header().Set("Content-Type", "application/json")
			qbMu.Lock()
			h := qbActiveHash
			qbMu.Unlock()
			if h != "" {
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"hash":      h,
					"name":      "Your.Name.2016.2160p.UHD.BluRay",
					"size":      56700000000,
					"progress":  0.01,
					"state":     "downloading",
					"dlspeed":   650000,
					"upspeed":   0,
					"save_path": "/downloads/movies",
				}})
				return
			}
			_, _ = w.Write([]byte("[]"))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer qbSrv.Close()

	dlMgr := downloader.NewMultiManager(qbSrv.Client())
	if _, err := dlMgr.Register(downloader.InstanceConfig{
		Name:     "qBittorrent-主",
		Type:     downloader.TypeQBittorrent,
		Host:     qbSrv.URL,
		Username: "admin",
		Password: "secret",
		Enabled:  true,
	}); err != nil {
		t.Fatal(err)
	}

	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	srv := api.NewServer(api.Dependencies{
		Config:     cfgMgr,
		DB:         database,
		Logs:       logMgr,
		Cache:      cache.NewShardedLRU(256, 4),
		Bus:        bus,
		Auth:       authSvc,
		Downloader: dlMgr,
		Recognizer: engine,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	adminTok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")
	aliceTok := loginTestToken(t, ts.URL, "alice", "Normal@2026!")

	// 模拟私有 PT 站下载服务器：校验站点 Cookie 并返回真实 bencode 种子；/login-trap 返回 HTML 登录页
	var receivedCookie string
	const fakeBencode = "d8:announce19:http://tracker/test4:infod4:name8:test.mkvee"
	ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedCookie = r.Header.Get("Cookie")
		if r.URL.Path == "/login-trap" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Please login</body></html>"))
			return
		}
		if receivedCookie != "uid=42; pass=secret" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write([]byte(fakeBencode))
	}))
	defer ptSrv.Close()

	// 1. P0 #15: 新增站点传 boolean proxy=false（验证不再报 400）
	resp, data := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/site/", adminTok, map[string]any{
		"name":      "MockPT",
		"url":       ptSrv.URL,
		"cookie":    "uid=42; pass=secret",
		"proxy":     false,
		"is_active": true,
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"success":true`) {
		t.Fatalf("新增站点（boolean proxy）失败: status=%d body=%s", resp.StatusCode, string(data))
	}

	// 2. P0 #5: 搜索页嵌套 torrent_in 推送下载 -> 后端自动带站点 Cookie 预拉 .torrent 二进制字节经真 qB 驱动 multipart 上传 + 写入 downloadhistory
	resp, data = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/download/add", adminTok, map[string]any{
		"torrent_in": map[string]any{
			"title":     "Your.Name.2016.2160p.UHD.BluRay",
			"site_name": "MockPT",
			"enclosure": ptSrv.URL + "/download.php?id=5705",
		},
		"media_in": map[string]any{
			"title":       "你的名字。",
			"year":        "2016",
			"type":        "电影",
			"tmdbid":      372058,
			"poster_path": "https://image.tmdb.org/t/p/w500/yourname.jpg",
		},
		"save_path": "/downloads/movies",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"success":true`) {
		t.Fatalf("torrent_in 推送下载失败: status=%d body=%s", resp.StatusCode, string(data))
	}
	if receivedCookie != "uid=42; pass=secret" {
		t.Fatalf("PT 下载未携带站点 Cookie: got=%q", receivedCookie)
	}
	qbMu.Lock()
	gotTorrent := string(qbUploadedTorrent)
	gotCnt := qbUploadCount
	qbMu.Unlock()
	if gotCnt != 1 || gotTorrent != fakeBencode {
		t.Fatalf("真 qB 驱动未收到后端预拉的 .torrent 二进制文件: count=%d content=%q", gotCnt, gotTorrent)
	}
	hist, err := database.ListDownloadHistory(ctx, 1, 10)
	if err != nil || len(hist) != 1 || hist[0].Title != "你的名字。" || hist[0].TMDBID != 372058 || hist[0].Poster != "https://image.tmdb.org/t/p/w500/yourname.jpg" {
		t.Fatalf("下载历史未正确落库: err=%v hist=%+v", err, hist)
	}

	// 2b. 验证 GET /api/v1/download 关联 downloadhistory 返回完整媒体识别标题、类型、海报与来源站点
	qbMu.Lock()
	qbActiveHash = hist[0].DownloadHash
	qbMu.Unlock()
	if qbActiveHash == "" {
		qbActiveHash = "abc1234567890"
		_, _ = database.Exec(ctx, `UPDATE downloadhistory SET download_hash = ? WHERE id = ?`, qbActiveHash, hist[0].ID)
	}
	_, dlListRaw := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/download", adminTok, nil)
	if !strings.Contains(string(dlListRaw), `"title":"你的名字。"`) ||
		!strings.Contains(string(dlListRaw), `"poster":"https://image.tmdb.org/t/p/w500/yourname.jpg"`) ||
		!strings.Contains(string(dlListRaw), `"site_name":"MockPT"`) {
		t.Fatalf("下载队列未关联返回媒体识别与海报信息: %s", string(dlListRaw))
	}

	// 3. PT 站返回 HTML 登录页必须明确拦截报错（不推给 qB）
	_, data = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/download/add", adminTok, map[string]any{
		"torrent_in": map[string]any{
			"title":     "TrapTorrent",
			"site_name": "MockPT",
			"enclosure": ptSrv.URL + "/login-trap",
		},
	})
	qbMu.Lock()
	afterCnt := qbUploadCount
	qbMu.Unlock()
	if !strings.Contains(string(data), `"success":false`) || afterCnt != 1 {
		t.Fatalf("HTML 登录页未被正确拦截: body=%s uploadCount=%d", string(data), afterCnt)
	}

	// 4. P0 #22: 下载器真实测活接口返回 qB 版本
	resp, data = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/download/test?name=qBittorrent-主", adminTok, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), "v5.0.0-parity") {
		t.Fatalf("下载器真实测活异常: status=%d body=%s", resp.StatusCode, string(data))
	}

	// 5. P0 #24: STRM 分区审计返回真实统计而非硬编码 0（且「其他」不重复）
	if err := database.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StrmPath:      filepath.Join(tmpDir, "电视剧/动漫番剧/Frieren.S01E01.strm"),
		MediaRelPath:  "电视剧/动漫番剧/葬送的芙莉莲 (2023)/Season 1/S01E01.mkv",
		StorageSlug:   "u115",
		CloudPath:     "/Emby/电视剧/动漫番剧/葬送的芙莉莲 (2023)/Season 1/S01E01.mkv",
		CloudUploaded: true,
	}); err != nil {
		t.Fatal(err)
	}
	_, data = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/cloud/strm/audit", adminTok, nil)
	if !strings.Contains(string(data), `"name":"电视剧/动漫番剧","total":1`) || strings.Count(string(data), `"name":"其他"`) != 2 {
		t.Fatalf("STRM 分区实数审计异常: %s", string(data))
	}

	// 6. P0 #11: 手动整理预览返回 source/target 双键且绝对 target_path 自动归并为 dest_root
	_, data = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", adminTok, map[string]any{
		"fileitems": []map[string]any{
			{"storage": "local", "path": "/downloads/Your.Name.2016.2160p.mkv"},
		},
		"target_path":    "/media/movies",
		"target_storage": "local",
		"dry_run":        true,
	})
	if !strings.Contains(string(data), `"source":"/downloads/Your.Name.2016.2160p.mkv"`) || !strings.Contains(string(data), `"target":"/media/movies/`) {
		t.Fatalf("手动整理预览字段错位: %s", string(data))
	}

	// 7. P0 #27: 日志下载 all.log 返回 text/plain 纯文本而非 ZIP
	logMgr.Logger(domain.ScopeSystem).Info("parity_log_probe_line")
	resp, data = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/logging/download/all.log", adminTok, nil)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("all.log 应返回 text/plain，实际 Content-Type=%q", ct)
	}
	if len(data) >= 2 && data[0] == 'P' && data[1] == 'K' {
		t.Fatalf("all.log 不应返回 ZIP 压缩包")
	}

	// 8. P0 #26: 普通用户（非管理员）可修改本人资料与触发本人 OTP 生成（不再 403）
	resp, data = doAuthedJSON(t, http.MethodPut, ts.URL+"/api/v1/user/current", aliceTok, map[string]any{
		"nickname": "AliceDisplay",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"success":true`) {
		t.Fatalf("普通用户修改个人资料被拒: status=%d body=%s", resp.StatusCode, string(data))
	}
	resp, data = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/mfa/otp/generate", aliceTok, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"secret"`) {
		t.Fatalf("普通用户生成 OTP 被拒: status=%d body=%s", resp.StatusCode, string(data))
	}

	// 9. P1: 仪表盘内存返回真实非零 memory_total
	_, data = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/dashboard/memory", adminTok, nil)
	var memResp struct {
		MemoryTotal uint64  `json:"memory_total"`
		MemoryUsage float64 `json:"memory_usage"`
	}
	if err := json.Unmarshal(data, &memResp); err != nil || memResp.MemoryTotal == 0 {
		t.Fatalf("仪表盘内存返回无效: %s", string(data))
	}
}

type mockSlowCalGateway struct{}

func (m mockSlowCalGateway) SearchMedia(_ context.Context, _ string, _ domain.MediaType, _ int) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (m mockSlowCalGateway) RecognizeMedia(_ context.Context, _ *domain.ParsedMedia) (*domain.MediaInfo, error) {
	return nil, nil
}
func (m mockSlowCalGateway) GetMediaDetail(_ context.Context, _, _ string, _ domain.MediaType) (*domain.MediaInfo, error) {
	return nil, nil
}
func (m mockSlowCalGateway) GetEpisodeAirDates(ctx context.Context, tmdbID, _ int, season int, _ string) ([]chain.EpisodeAirDate, error) {
	select {
	case <-time.After(150 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []chain.EpisodeAirDate{{SeasonNumber: season, EpisodeNumber: 1, AirDate: "2026-01-01"}}, nil
}
func (m mockSlowCalGateway) GetEpisodeGroups(_ context.Context, _ int) ([]chain.EpisodeGroupSummary, error) {
	return nil, nil
}
func (m mockSlowCalGateway) Discover(_ context.Context, _, _ string, _ map[string]string) ([]domain.MediaInfo, error) {
	return nil, nil
}

// TestSubscribeDeleteLeaseCleanupAndFastCalendar 验证：
// 1. DELETE /api/v1/subscribe/{id} 同步与异步释放关联全部在途租约，杜绝 ID 复用被残留锁死；
// 2. GET /api/v1/subscribe/calendar 并发调度多个订阅日历规划，不被串行 RTT 累加击穿超时。
func TestSubscribeDeleteLeaseCleanupAndFastCalendar(t *testing.T) {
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
		SecretKey:                        "cal_secret_0001",
		ResourceSecretKey:                "cal_res_0001",
		APIToken:                         "cal_token_0001",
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
	logMgr, _ := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	defer logMgr.Close(ctx)
	bus := eventbus.New(64)
	defer bus.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	_ = authSvc.EnsureDefaultAdmin(ctx)

	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	subRepo := chain.NewDBSubscribeRepository(database)
	mediaChain := chain.NewMediaChain(engine, mockSlowCalGateway{})
	subChain := chain.NewSubscribeChain(chain.SubscribeChainDeps{
		Repo:       subRepo,
		MediaChain: mediaChain,
		Recognizer: engine,
		Events:     bus,
	})
	unbind := subChain.BindEvents(bus)
	defer unbind()

	srv := api.NewServer(api.Dependencies{
		Config:         cfgMgr,
		DB:             database,
		Logs:           logMgr,
		Cache:          cache.NewShardedLRU(256, 4),
		Bus:            bus,
		Auth:           authSvc,
		Recognizer:     engine,
		MediaChain:     mediaChain,
		SubscribeRepo:  subRepo,
		SubscribeChain: subChain,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 1. 创建订阅并写入 3 集候选后强放产生租约，再调 DELETE /api/v1/subscribe/{id}
	subID, err := subRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name: "待删除订阅", Type: domain.MediaTypeTV, TMDBID: 55001, Season: 1, TotalEpisode: 3, StartEpisode: 1, State: chain.SubscribeStateRunning,
		DecisionSummary: &chain.SubscribeDecisionHistory{
			Rounds: []chain.DecisionRoundSummary{{
				RoundID: "r1",
				Candidates: []chain.CandidateDecisionRecord{{
					CandidateID: "c1", Title: "Show.S01.1080p", InfoHash: "deadbeef01", Episodes: []int{1, 2, 3}, Outcome: "rejected_l1",
				}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := subChain.ForceApproveCandidate(ctx, subID, "c1"); err != nil {
		t.Fatalf("ForceApproveCandidate 失败: %v", err)
	}
	if len(subChain.ActiveLeasesSnapshot()) != 3 {
		t.Fatalf("期望生成 3 条在途租约，实际=%d", len(subChain.ActiveLeasesSnapshot()))
	}
	resp, _ := doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/subscribe/"+strconv.FormatInt(subID, 10), tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("删除订阅接口失败: status=%d", resp.StatusCode)
	}
	if rem := subChain.ActiveLeasesSnapshot(); len(rem) != 0 {
		t.Fatalf("DELETE /subscribe/{id} 后租约必须立刻清空，实际残留=%+v", rem)
	}

	// 2. 创建 16 条带 150ms 延迟日历查询的活跃剧集订阅，验证 /subscribe/calendar 并发远快于串行 16*150ms = 2.4s
	for i := 0; i < 16; i++ {
		_, err := subRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
			Name:            fmt.Sprintf("并发日历剧-%02d", i),
			Type:            domain.MediaTypeTV,
			TMDBID:          70000 + i,
			Season:          1,
			TotalEpisode:    12,
			StartEpisode:    1,
			LackEpisode:     1,
			MissingEpisodes: map[string][]int{"1": {1}},
			State:           chain.SubscribeStateRunning,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	calResp, calBody := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/calendar?refresh=1", tok, nil)
	elapsed := time.Since(start)
	if calResp.StatusCode != http.StatusOK {
		t.Fatalf("calendar 返回非 200: %d body=%s", calResp.StatusCode, string(calBody))
	}
	var calItems []map[string]any
	if err := json.Unmarshal(calBody, &calItems); err != nil || len(calItems) != 16 {
		t.Fatalf("calendar 应返回保序 16 条，实际 len=%d err=%v", len(calItems), err)
	}
	if _, hasPlan := calItems[0]["plan"]; hasPlan {
		t.Fatalf("极简播出日历不应再返回旧 plan 字段: %+v", calItems[0])
	}
	if _, hasEpisodes := calItems[0]["episodes"]; !hasEpisodes {
		t.Fatalf("极简播出日历必须返回 episodes 字段: %+v", calItems[0])
	}
	if elapsed >= 1200*time.Millisecond {
		t.Fatalf("calendar 16 条并发延迟过高（疑似串行退化）: elapsed=%v", elapsed)
	}

	// 3. 验证通过 API 传入全拼状态 "running"/"paused" 自动归一化为标准 "R"/"S"，确保存入后能被 ListActiveSubscribes 命中
	addResp, addBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/subscribe", tok, map[string]any{
		"name":   "状态归一化校验剧",
		"type":   "电视剧",
		"tmdbid": 778899,
		"season": 1,
		"state":  "running",
	})
	var addOut struct {
		Success bool `json:"success"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(addBody, &addOut); err != nil || addResp.StatusCode != http.StatusOK || !addOut.Success || addOut.Data.ID <= 0 {
		t.Fatalf("创建 running 订阅失败: err=%v status=%d body=%s", err, addResp.StatusCode, string(addBody))
	}
	createdRec, err := subRepo.GetSubscribe(ctx, addOut.Data.ID)
	if err != nil || createdRec == nil || createdRec.State != chain.SubscribeStateRunning {
		t.Fatalf("传入 state=running 应归一化落库为 %q，实际=%+v err=%v", chain.SubscribeStateRunning, createdRec, err)
	}
	activeList, err := subRepo.ListActiveSubscribes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foundRunning := false
	for _, s := range activeList {
		if s.ID == addOut.Data.ID {
			foundRunning = true
			break
		}
	}
	if !foundRunning {
		t.Fatalf("state=running 归一化后应能被 ListActiveSubscribes 查询命中（防 RSS/巡检漏扫）")
	}
}
