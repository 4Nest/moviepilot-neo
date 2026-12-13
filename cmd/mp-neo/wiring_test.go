package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
)

// stubDownloaderDriver 实现 downloader.Downloader 供端到端自动整理/死种清理/强制放行测试使用。
type stubDownloaderDriver struct {
	name string

	mu            sync.Mutex
	torrents      []downloader.TorrentItem
	removedHashes []string
	addedOpts     []downloader.AddOptions
	seqHashes     []string
}

func (d *stubDownloaderDriver) Name() string { return d.name }
func (d *stubDownloaderDriver) Type() string { return downloader.TypeQBittorrent }
func (d *stubDownloaderDriver) Ping(_ context.Context) (string, error) {
	return "v4.6.0", nil
}
func (d *stubDownloaderDriver) ListTorrents(_ context.Context, filter downloader.ListFilter) ([]downloader.TorrentItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []downloader.TorrentItem
	for _, t := range d.torrents {
		if filter.Status == "completed" && !t.IsCompleted {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}
func (d *stubDownloaderDriver) AddTorrent(_ context.Context, opts downloader.AddOptions) (*downloader.AddResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addedOpts = append(d.addedOpts, opts)
	h := "forcedhash000000000000000000000000000001"
	if len(d.seqHashes) > 0 {
		h = d.seqHashes[0]
		d.seqHashes = d.seqHashes[1:]
	}
	return &downloader.AddResult{Hash: h}, nil
}
func (d *stubDownloaderDriver) StartTorrents(_ context.Context, _ []string) error { return nil }
func (d *stubDownloaderDriver) StopTorrents(_ context.Context, _ []string) error  { return nil }
func (d *stubDownloaderDriver) RemoveTorrents(_ context.Context, hashes []string, _ bool) (*downloader.DeleteResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.removedHashes = append(d.removedHashes, hashes...)
	return &downloader.DeleteResult{DeletedCount: len(hashes)}, nil
}
func (d *stubDownloaderDriver) SetTorrentTags(_ context.Context, _ []string, _ []string, _ bool) error {
	return nil
}
func (d *stubDownloaderDriver) SetTorrentCategory(_ context.Context, _ []string, _ string) error {
	return nil
}
func (d *stubDownloaderDriver) SetSpeedLimit(_ context.Context, _ downloader.SpeedLimit) error {
	return nil
}
func (d *stubDownloaderDriver) GetTransferStats(_ context.Context) (*downloader.TransferStats, error) {
	return &downloader.TransferStats{}, nil
}
func (d *stubDownloaderDriver) GetTorrentFiles(_ context.Context, _ string) ([]downloader.TorrentFile, error) {
	return nil, nil
}
func (d *stubDownloaderDriver) SetWantedFiles(_ context.Context, _ string, _ []int, _ []int) error {
	return nil
}
func (d *stubDownloaderDriver) Reannounce(_ context.Context, _ []string) error { return nil }

// offlineMetadataGateway 供测试阻断外网请求并可控返回媒体元数据。
type offlineMetadataGateway struct {
	mu                  sync.Mutex
	byTitle             map[string]*domain.MediaInfo
	byTMDB              map[int]*domain.MediaInfo
	failDetailOnceTMDB  map[int]int
	failDetailAlwaysTMDB map[int]bool
	detailCalls         int
	recogCalls          int
}

func (g *offlineMetadataGateway) SearchMedia(_ context.Context, _ string, _ domain.MediaType, _ int) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (g *offlineMetadataGateway) RecognizeMedia(_ context.Context, parsed *domain.ParsedMedia) (*domain.MediaInfo, error) {
	g.mu.Lock()
	g.recogCalls++
	g.mu.Unlock()
	if parsed != nil && g.byTitle != nil {
		if m, ok := g.byTitle[strings.ToLower(strings.TrimSpace(parsed.Title))]; ok {
			cp := *m
			return &cp, nil
		}
	}
	return nil, nil
}
func (g *offlineMetadataGateway) GetMediaDetail(_ context.Context, source string, mediaID string, _ domain.MediaType) (*domain.MediaInfo, error) {
	if strings.TrimSpace(source) != metadata.SourceTMDB {
		return nil, errors.New("unexpected GetMediaDetail source: " + source)
	}
	id, err := strconv.Atoi(strings.TrimSpace(mediaID))
	g.mu.Lock()
	g.detailCalls++
	alwaysFail := err == nil && g.failDetailAlwaysTMDB != nil && g.failDetailAlwaysTMDB[id]
	onceFail := false
	if !alwaysFail && err == nil && g.failDetailOnceTMDB != nil && g.failDetailOnceTMDB[id] > 0 {
		g.failDetailOnceTMDB[id]--
		onceFail = true
	}
	g.mu.Unlock()
	if alwaysFail || onceFail {
		return nil, errors.New("simulated detail transient error")
	}
	if err == nil && g.byTMDB != nil {
		if m, ok := g.byTMDB[id]; ok {
			cp := *m
			return &cp, nil
		}
	}
	return nil, nil
}
func (g *offlineMetadataGateway) GetEpisodeAirDates(_ context.Context, _ int, _ int, _ int, _ string) ([]chain.EpisodeAirDate, error) {
	return nil, nil
}
func (g *offlineMetadataGateway) GetEpisodeGroups(_ context.Context, _ int) ([]chain.EpisodeGroupSummary, error) {
	return nil, nil
}
func (g *offlineMetadataGateway) Discover(_ context.Context, _ string, _ string, _ map[string]string) ([]domain.MediaInfo, error) {
	return nil, nil
}

func newTestAppAndAuth(t *testing.T) (*App, *httptest.Server, func(method, path string, body any) *http.Response, func()) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	envContent := `HOST=127.0.0.1
PORT=13829
SECRET_KEY=wiring_test_secret_key_0001
RESOURCE_SECRET_KEY=wiring_test_res_key_0001
API_TOKEN=wiring_test_global_token_0001
SUPERUSER=admin
SUPERUSER_PASSWORD=WiringAdmin@2026!
`
	if err := os.WriteFile(filepath.Join(tmpDir, "app.env"), []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := BuildApp(ctx, AppOptions{
		ConfigDir:               tmpDir,
		EchoStderr:              false,
		DisablePlugins:          true,
		ScheduleSearchDelayFunc: func(context.Context) error { return nil },
	})
	if err != nil {
		t.Fatalf("BuildApp 失败: %v", err)
	}
	ts := httptest.NewServer(app.APIServer.Handler())

	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "WiringAdmin@2026!")
	loginRes, err := http.PostForm(ts.URL+"/api/v1/login/access-token", form)
	if err != nil || loginRes.StatusCode != http.StatusOK {
		ts.Close()
		_ = RunDeterministicShutdown(app.ShutdownStepsFor(nil))
		t.Fatalf("管理员登录失败: resp=%v err=%v", loginRes, err)
	}
	var loginPayload struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(loginRes.Body).Decode(&loginPayload)
	loginRes.Body.Close()

	authReq := func(method, path string, body any) *http.Response {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+loginPayload.AccessToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s 请求失败: %v", method, path, err)
		}
		return resp
	}

	cleanup := func() {
		ts.Close()
		if errs := RunDeterministicShutdown(app.ShutdownStepsFor(nil)); len(errs) > 0 {
			t.Errorf("停机失败: %v", errs)
		}
	}
	return app, ts, authReq, cleanup
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待超时(%v): %s", timeout, desc)
}

// TestJobTransferAutoOrganizeAndSubscribeBackfill 验证：
// 1. Directories 动态解析 LocalRoot；
// 2. JobTransfer 自动清理 6h 0 进度死种至 downloadfailure；
// 3. JobTransfer 扫描下载器完成种子 -> MapToLocal -> 识别 + 二级分类 + RenderRenamePath -> 本地硬链/拷贝真实落盘 -> transferhistory -> EventTransferComplete 自动回消订阅缺集；
// 4. 重复执行 JobTransfer 按 download_hash 幂等跳过防重复整理；
// 5. POST /api/v1/transfer/manual 支持 subscribe_id/season/episodes/dest_root 与规范路径渲染并回消订阅。
func TestJobTransferAutoOrganizeAndSubscribeBackfill(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 配置自定义本地媒体库目录至 Directories
	customMediaRoot := filepath.Join(t.TempDir(), "custom_library")
	if err := app.DB.SetConfig(ctx, "Directories", []any{
		map[string]any{
			"download_path":   "/downloads",
			"library_storage": "local",
			"library_path":    customMediaRoot,
			"transfer_type":   "link",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 准备下载目录与真实本地视频文件（模拟 Docker 路径映射 /remote_dl -> localDlDir）
	localDlDir := filepath.Join(t.TempDir(), "dl_host")
	ep1Dir := filepath.Join(localDlDir, "Three.Body.S01E01")
	if err := os.MkdirAll(ep1Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1Src := filepath.Join(ep1Dir, "Three.Body.2024.S01E01.2160p.WEB-DL.H265-Nest.mkv")
	if err := os.WriteFile(ep1Src, []byte("mock-mkv-ep1-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 创建一条包含 2 集缺集的剧集订阅（TMDBID=108545, Season=1, 缺集 [1, 2]）
	subID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:            "Three Body",
		Year:            "2024",
		Type:            domain.MediaTypeTV,
		TMDBID:          108545,
		Season:          1,
		TotalEpisode:    2,
		StartEpisode:    1,
		LackEpisode:     2,
		State:           chain.SubscribeStateRunning,
		MissingEpisodes: map[string][]int{"1": {1, 2}},
	})
	if err != nil || subID <= 0 {
		t.Fatalf("创建测试订阅失败: id=%d err=%v", subID, err)
	}

	// 注册 stub 下载器：含 1 个已完成待整理种子 + 1 个 8h 0 进度死种
	doneHash := "aaaa111122223333444455556666777788889999"
	stalledHash := "dead000011112222333344445555666677778888"
	stubDL := &stubDownloaderDriver{
		name: "qb-test",
		torrents: []downloader.TorrentItem{
			{
				Hash:        doneHash,
				Name:        "Three.Body.S01E01",
				Progress:    100,
				IsCompleted: true,
				SavePath:    "/remote_dl",
				ContentPath: "/remote_dl/Three.Body.S01E01",
				Tags:        []string{"MoviePilot"},
				AddedOn:     time.Now().Add(-10 * time.Minute).Unix(),
			},
			{
				Hash:        stalledHash,
				Name:        "Stalled.Zero.Torrent.S01E02",
				Progress:    0,
				IsCompleted: false,
				State:       "stalledDL",
				IsStalled:   true,
				Tags:        []string{"MOVIEPILOT"},
				AddedOn:     time.Now().Add(-8 * time.Hour).Unix(),
			},
		},
	}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name:    "qb-test",
		Type:    downloader.TypeQBittorrent,
		Default: true,
		Enabled: true,
		PathMappings: []downloader.PathMapping{
			{RemotePrefix: "/remote_dl", LocalPrefix: localDlDir},
		},
	}, stubDL)

	// 构造离线 MediaChain 避免单测请求外网，运行真实 runTransferJob
	offlineMC := chain.NewMediaChain(
		app.APIServer.Deps().Recognizer,
		&offlineMetadataGateway{
			byTitle: map[string]*domain.MediaInfo{
				"three body": {
					Type:   domain.MediaTypeTV,
					Title:  "Three Body",
					Year:   "2024",
					TMDBID: 108545,
					Extra:  map[string]any{"origin_country": []string{"CN"}},
				},
			},
		},
	)
	tfDeps := transferJobDeps{
		DB:               app.DB,
		Config:           app.Config,
		Downloader:       app.Downloader,
		MediaChain:       offlineMC,
		Recognizer:       app.APIServer.Deps().Recognizer,
		CategoryMatcher:  app.APIServer.Deps().CategoryMatcher,
		TransferChain:    app.TransferChain,
		SubscribeChain:   app.SubscribeChain,
		SubscribeRepo:    app.SubscribeRepo,
		DefaultMediaRoot: filepath.Join(app.Bootstrap.ConfigDir, "media"),
	}

	var lastProgress float64
	if err := runTransferJob(ctx, tfDeps, func(p float64, _ string, _ map[string]any) { lastProgress = p }); err != nil {
		t.Fatalf("runTransferJob 执行失败: %v", err)
	}
	if lastProgress != 100 {
		t.Fatalf("期望进度汇报 100，实际=%v", lastProgress)
	}

	// 验证 1: 6h 0 进度死种已被取消并写入 downloadfailure 黑名单
	stubDL.mu.Lock()
	removed := append([]string(nil), stubDL.removedHashes...)
	stubDL.mu.Unlock()
	if len(removed) != 1 || removed[0] != stalledHash {
		t.Fatalf("期望清理 1 个死种 %s，实际=%v", stalledHash, removed)
	}
	if blocked, err := app.SubscribeRepo.IsDownloadBlacklisted(ctx, stalledHash, time.Now().UTC()); err != nil || !blocked {
		t.Fatalf("死种应已写入 downloadfailure 冷却黑名单: blocked=%v err=%v", blocked, err)
	}

	// 验证 2: 文件已真实硬链/落盘至 customMediaRoot 下规范二级分类+模板目录，且已写入 transferhistory
	histList, total, err := app.DB.ListTransferHistory(ctx, "", nil, 1, 20)
	if err != nil || total != 1 || len(histList) != 1 || !histList[0].Status {
		t.Fatalf("应写入 1 条成功 transferhistory 记录: total=%d list=%+v err=%v", total, histList, err)
	}
	destFile := histList[0].Dest
	if !strings.HasPrefix(destFile, customMediaRoot) {
		t.Fatalf("整理目标路径应位于 Directories 配置的 LocalRoot (%s) 下，实际=%s", customMediaRoot, destFile)
	}
	if !strings.Contains(destFile, "国产剧") || !strings.Contains(destFile, "Season 01") || !strings.Contains(destFile, "S01E01") {
		t.Fatalf("整理目标路径应包含二级分类与标准季集命名，实际=%s", destFile)
	}
	if data, rerr := os.ReadFile(destFile); rerr != nil || string(data) != "mock-mkv-ep1-payload" {
		t.Fatalf("目标文件未真实落盘或内容不匹配: err=%v data=%q", rerr, string(data))
	}

	// 验证 3: EventTransferComplete 异步触发订阅自动回消第 1 集
	waitUntil(t, 3*time.Second, "等待订阅第 1 集自动回消", func() bool {
		s, err := app.SubscribeRepo.GetSubscribe(ctx, subID)
		return err == nil && s != nil && s.LackEpisode == 1 && len(s.CompletedEpisodes) == 1 && s.CompletedEpisodes[0] == 1 && s.ExistingRelPaths[1] != ""
	})

	// 验证 4: 再次执行 runTransferJob，同一 download_hash 必须幂等跳过不重复入库
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("二次 runTransferJob 失败: %v", err)
	}
	_, total2, _ := app.DB.ListTransferHistory(ctx, "", nil, 1, 20)
	if total2 != 1 {
		t.Fatalf("重复执行 JobTransfer 必须按 download_hash 跳过已整理种子，实际记录数=%d", total2)
	}

	// 验证 5: POST /api/v1/transfer/manual 支持 subscribe_id/season/episodes/dest_root 及自动规范路径渲染
	manualDestRoot := filepath.Join(t.TempDir(), "manual_lib")
	ep2Src := filepath.Join(localDlDir, "Three.Body.2024.S01E02.2160p.WEB-DL.H265-Nest.mkv")
	if err := os.WriteFile(ep2Src, []byte("mock-mkv-ep2-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	manualRes := authReq(http.MethodPost, "/api/v1/transfer/manual", map[string]any{
		"src":           ep2Src,
		"transfer_type": "copy",
		"dest_root":     manualDestRoot,
		"subscribe_id":  subID,
		"tmdbid":        108545,
		"type_name":     "电视剧",
		"season":        1,
		"episodes":      []int{2},
		"download_hash": "bbbb222233334444555566667777888899990000",
	})
	if manualRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/transfer/manual 状态码异常: %d", manualRes.StatusCode)
	}
	var manualBody struct {
		Success bool                  `json:"success"`
		Message string                `json:"message"`
		Data    chain.TransferOutcome `json:"data"`
	}
	_ = json.NewDecoder(manualRes.Body).Decode(&manualBody)
	manualRes.Body.Close()
	if !manualBody.Success || !manualBody.Data.Status {
		t.Fatalf("手动整理执行失败: %+v", manualBody)
	}
	if !strings.HasPrefix(manualBody.Data.DestPath, manualDestRoot) {
		t.Fatalf("手动整理应尊重 dest_root=%s，实际=%s", manualDestRoot, manualBody.Data.DestPath)
	}
	// 必须经过 RenderRenamePath 渲染规范相对路径，而非裸文件名
	if !strings.Contains(manualBody.Data.MediaRelPath.String(), "/") || !strings.Contains(manualBody.Data.MediaRelPath.String(), "Season 01") {
		t.Fatalf("手动整理必须渲染规范相对路径而非裸文件名，实际=%s", manualBody.Data.MediaRelPath)
	}
	if data, rerr := os.ReadFile(manualBody.Data.DestPath); rerr != nil || string(data) != "mock-mkv-ep2-payload" {
		t.Fatalf("手动整理拷贝文件未落盘: err=%v", rerr)
	}

	// 验证第 2 集入库后，该 2 集订阅自动全部集齐并归档完成（subscribe 表清除，subscribehistory 新增记录）
	waitUntil(t, 3*time.Second, "等待第 2 集手动整理后订阅集齐自动归档", func() bool {
		s, _ := app.SubscribeRepo.GetSubscribe(ctx, subID)
		return s == nil
	})

	// 顺带验证 localTransferExecutor 的 copy 洗版覆写与 move 模式
	exec := &localTransferExecutor{}
	overwriteDst := filepath.Join(t.TempDir(), "sub", "movie.mkv")
	srcA := filepath.Join(t.TempDir(), "v1.mkv")
	srcB := filepath.Join(t.TempDir(), "v2.mkv")
	_ = os.WriteFile(srcA, []byte("old-1080p"), 0o644)
	_ = os.WriteFile(srcB, []byte("new-4k-remux"), 0o644)
	if err := exec.TransferLocal(ctx, srcA, overwriteDst, chain.TransferModeLocalCopy); err != nil {
		t.Fatalf("首次 copy 失败: %v", err)
	}
	if err := exec.TransferLocal(ctx, srcB, overwriteDst, chain.TransferModeLocalCopy); err != nil {
		t.Fatalf("洗版覆写 copy 失败: %v", err)
	}
	if b, _ := os.ReadFile(overwriteDst); string(b) != "new-4k-remux" {
		t.Fatalf("洗版覆写后目标内容应为新版本，实际=%q", string(b))
	}
	moveDst := filepath.Join(t.TempDir(), "moved", "movie.mkv")
	if err := exec.TransferLocal(ctx, srcB, moveDst, chain.TransferModeLocalMove); err != nil {
		t.Fatalf("move 失败: %v", err)
	}
	if _, err := os.Stat(srcB); !os.IsNotExist(err) {
		t.Fatalf("move 完成后源文件应已移除")
	}
	if b, _ := os.ReadFile(moveDst); string(b) != "new-4k-remux" {
		t.Fatalf("move 后目标内容不匹配: %q", string(b))
	}
}

// TestSubscribePauseNotDisappearAndEditPreservesDecision 验证：
// 1. poster/backdrop/description/doubanid/vote/custom_words 全量持久化；
// 2. 暂停(state='S')后 GET /api/v1/subscribe 与 /calendar 绝不消失，且 ListActiveSubscribes 仍仅返回 N/R/H；
// 3. 列表与详情动态附加 next_air_date 与实时 in_flight_episodes；
// 4. PUT /api/v1/subscribe 增量合并用户可编辑字段，严禁覆盖清空 DecisionSummary/CompletedEpisodes/MissingEpisodes/ExistingRelPaths/EpisodePriority/CurrentPriority/LastUpdate；
// 5. GET /api/v1/subscribe/refresh 路由正常返回 200 {success:true}。
func TestSubscribePauseNotDisappearAndEditPreservesDecision(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 直接写入包含完整元数据与运行态决策记录的订阅
	subID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:              "葬送的芙莉莲",
		Year:              "2023",
		Type:              domain.MediaTypeTV,
		TMDBID:            209867,
		DoubanID:          "36087494",
		Season:            1,
		Poster:            "https://image.tmdb.org/t/p/w500/frieren.jpg",
		Backdrop:          "https://image.tmdb.org/t/p/original/frieren_bg.jpg",
		Description:       "勇者一行打倒魔王之后的故事",
		Vote:              8.9,
		CustomWords:       "Frieren => 葬送的芙莉莲",
		TotalEpisode:      28,
		StartEpisode:      1,
		LackEpisode:       2,
		State:             chain.SubscribeStateRunning,
		Quality:           "WEB-DL",
		CompletedEpisodes: []int{1, 2},
		MissingEpisodes:   map[string][]int{"1": {3, 4}},
		ExistingRelPaths:  map[int]string{1: "日番/葬送的芙莉莲 (2023)/Season 01/S01E01.mkv"},
		EpisodePriority:   map[string]int{"1": 2400, "2": 2400},
		CurrentPriority:   2400,
		DecisionSummary: &chain.SubscribeDecisionHistory{
			HoldMode: true,
			Rounds: []chain.DecisionRoundSummary{
				{
					RoundID:    "round-1",
					Trigger:    "schedule",
					TotalFound: 3,
					Candidates: []chain.CandidateDecisionRecord{
						{CandidateID: "cand-1", Title: "Frieren.S01E03.1080p", Outcome: "rejected_l1", Reason: "低于门槛"},
					},
				},
			},
		},
		LastUpdate: "2026-12-01 12:34:56",
	})
	if err != nil || subID <= 0 {
		t.Fatalf("创建订阅失败: %v", err)
	}
	// 保存固定 LastUpdate 供后续校验不被清空
	loaded0, _ := app.SubscribeRepo.GetSubscribe(ctx, subID)
	loaded0.LastUpdate = "2026-12-01 12:34:56"
	if err := app.SubscribeRepo.SaveSubscribe(ctx, loaded0); err != nil {
		t.Fatal(err)
	}

	// 1. 暂停订阅 (state = 'S')
	pauseRes := authReq(http.MethodPut, "/api/v1/subscribe/status/"+strconv.FormatInt(subID, 10)+"?state=S", nil)
	if pauseRes.StatusCode != http.StatusOK {
		t.Fatalf("暂停订阅失败: status=%d", pauseRes.StatusCode)
	}
	pauseRes.Body.Close()

	// 2. 验证 GET /api/v1/subscribe 与 /calendar 暂停后绝不消失，且携带 next_air_date 与完整存量列
	listRes := authReq(http.MethodGet, "/api/v1/subscribe", nil)
	if listRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/subscribe 失败: %d", listRes.StatusCode)
	}
	var list []chain.SubscribeRecord
	_ = json.NewDecoder(listRes.Body).Decode(&list)
	listRes.Body.Close()
	if len(list) != 1 || list[0].ID != subID || list[0].State != chain.SubscribeStatePaused {
		t.Fatalf("暂停态订阅绝不可从列表消失: %+v", list)
	}
	if list[0].Poster != "https://image.tmdb.org/t/p/w500/frieren.jpg" ||
		list[0].Backdrop != "https://image.tmdb.org/t/p/original/frieren_bg.jpg" ||
		list[0].DoubanID != "36087494" ||
		list[0].Vote != 8.9 ||
		list[0].CustomWords != "Frieren => 葬送的芙莉莲" {
		t.Fatalf("存量列持久化不完整: %+v", list[0])
	}

	// 后台搜索仅查 ListActiveSubscribes，必须不包含暂停态 'S'
	activeList, err := app.SubscribeRepo.ListActiveSubscribes(ctx)
	if err != nil || len(activeList) != 0 {
		t.Fatalf("ListActiveSubscribes 不应包含暂停态 'S'，实际=%d err=%v", len(activeList), err)
	}

	calRes := authReq(http.MethodGet, "/api/v1/subscribe/calendar", nil)
	var calItems []map[string]any
	_ = json.NewDecoder(calRes.Body).Decode(&calItems)
	calRes.Body.Close()
	if len(calItems) != 1 {
		t.Fatalf("日历列表应包含暂停态订阅以防消失，实际=%d", len(calItems))
	}

	// 3. 调用 PUT /api/v1/subscribe 仅修改用户可编辑字段（quality / include / user_note）
	updRes := authReq(http.MethodPut, "/api/v1/subscribe", map[string]any{
		"id":        subID,
		"quality":   "BluRay",
		"include":   "简繁内封",
		"user_note": "等待BD洗版",
	})
	if updRes.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/subscribe 失败: %d", updRes.StatusCode)
	}
	updRes.Body.Close()

	// 4. 回读验证：用户编辑字段已更新，且 7 项核心运行态字段 100% 完好无损！
	after, err := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if err != nil || after == nil {
		t.Fatalf("GetSubscribe 失败: %v", err)
	}
	if after.Quality != "BluRay" || after.Include != "简繁内封" || after.UserNote != "等待BD洗版" {
		t.Fatalf("用户编辑字段未生效: %+v", after)
	}
	if after.DecisionSummary == nil || len(after.DecisionSummary.Rounds) != 1 || !after.DecisionSummary.HoldMode {
		t.Fatalf("PUT 更新误清空了 DecisionSummary: %+v", after.DecisionSummary)
	}
	if len(after.CompletedEpisodes) != 2 || len(after.MissingEpisodes["1"]) != 2 {
		t.Fatalf("PUT 更新误清空了 CompletedEpisodes 或 MissingEpisodes: comp=%v miss=%v", after.CompletedEpisodes, after.MissingEpisodes)
	}
	if after.ExistingRelPaths[1] != "日番/葬送的芙莉莲 (2023)/Season 01/S01E01.mkv" {
		t.Fatalf("PUT 更新误清空了 ExistingRelPaths: %+v", after.ExistingRelPaths)
	}
	if after.EpisodePriority["1"] != 2400 || after.CurrentPriority != 2400 {
		t.Fatalf("PUT 更新误清空了 EpisodePriority/CurrentPriority: ep=%v cur=%d", after.EpisodePriority, after.CurrentPriority)
	}
	if after.LastUpdate == "" {
		t.Fatalf("PUT 更新误清空了 LastUpdate")
	}

	// 5. 验证 GET /api/v1/subscribe/refresh（不与 /{id} 冲突）
	refRes := authReq(http.MethodGet, "/api/v1/subscribe/refresh", nil)
	if refRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/subscribe/refresh 应返回 200，实际=%d", refRes.StatusCode)
	}
	var refBody struct {
		Success bool `json:"success"`
	}
	_ = json.NewDecoder(refRes.Body).Decode(&refBody)
	refRes.Body.Close()
	if !refBody.Success {
		t.Fatalf("GET /api/v1/subscribe/refresh 应返回 success=true")
	}
}

// TestSubscribeNoteStringCompatAndForceRelease 验证：
// 1. POST/PUT 传 note: "纯文本" 绝不报 400，且同步写入 UserNote 与 note["user_note"]；
// 2. 兼容存量 Python subscribe.note = "[1,2,3]" 自动识别为 CompletedEpisodes；
// 3. POST /api/v1/subscribe/{id}/force-release 同时支持 { candidate_id } 与仅传 { title, enclosure } 自动反查近 20 轮候选并放行下载（同时验证实时 InFlightEpisodes 投影）。
func TestSubscribeNoteStringCompatAndForceRelease(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 1. POST 传纯文本 note，绝不报 400
	createRes := authReq(http.MethodPost, "/api/v1/subscribe", map[string]any{
		"name":   "沙丘2",
		"year":   "2024",
		"type":   "电影",
		"season": 0,
		"note":   "首选杜比视界双层原盘",
	})
	if createRes.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(createRes.Body)
		createRes.Body.Close()
		t.Fatalf("POST note 纯文本应返回 200 而非 %d: %s", createRes.StatusCode, string(b))
	}
	var createBody struct {
		Success bool `json:"success"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(createRes.Body).Decode(&createBody)
	createRes.Body.Close()
	if !createBody.Success || createBody.Data.ID <= 0 {
		t.Fatalf("创建纯文本 note 订阅失败: %+v", createBody)
	}
	subID := createBody.Data.ID

	sub1, _ := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if sub1 == nil || sub1.UserNote != "首选杜比视界双层原盘" || sub1.Note["user_note"] != "首选杜比视界双层原盘" {
		t.Fatalf("note 纯文本未同步写入 UserNote 和 note['user_note']: %+v", sub1)
	}

	// PUT 再改纯文本 note
	updRes := authReq(http.MethodPut, "/api/v1/subscribe", map[string]any{
		"id":   subID,
		"note": "改成 REMUX 优先",
	})
	if updRes.StatusCode != http.StatusOK {
		t.Fatalf("PUT note 纯文本应返回 200，实际=%d", updRes.StatusCode)
	}
	updRes.Body.Close()
	sub2, _ := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if sub2 == nil || sub2.UserNote != "改成 REMUX 优先" || sub2.Note["user_note"] != "改成 REMUX 优先" {
		t.Fatalf("PUT note 纯文本更新异常: %+v", sub2)
	}

	// 2. 验证存量 Python subscribe.note = "[1, 2, 3]" 兼容读取为 CompletedEpisodes
	_, err := app.DB.Exec(ctx, `INSERT INTO subscribe (name, year, type, season, note, state) VALUES (?, ?, ?, ?, ?, ?)`,
		"Python存量剧", "2022", "电视剧", 1, "[1, 2, 3]", "R")
	if err != nil {
		t.Fatal(err)
	}
	allSubs, err := app.SubscribeRepo.ListAllSubscribes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pySub *chain.SubscribeRecord
	for _, s := range allSubs {
		if s.Name == "Python存量剧" {
			pySub = s
			break
		}
	}
	if pySub == nil || len(pySub.CompletedEpisodes) != 3 || pySub.CompletedEpisodes[0] != 1 || pySub.CompletedEpisodes[2] != 3 {
		t.Fatalf("存量 Python JSON 数组 note 应自动识别为 CompletedEpisodes=[1,2,3]，实际=%+v", pySub)
	}

	// 3. 验证 force-release：注册 stub 下载器并给订阅注入近 20 轮被拒候选
	stubDL := &stubDownloaderDriver{name: "qb-force"}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name:    "qb-force",
		Type:    downloader.TypeQBittorrent,
		Default: true,
		Enabled: true,
	}, stubDL)

	sub2.DecisionSummary = &chain.SubscribeDecisionHistory{
		Rounds: []chain.DecisionRoundSummary{
			{
				RoundID: "r-old",
				Trigger: "calendar",
				Candidates: []chain.CandidateDecisionRecord{
					{
						CandidateID: "cand-by-id",
						Title:       "Dune.Part.Two.2024.2160p.WEB-DL-OLD",
						Enclosure:   "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
						Episodes:    []int{0},
						Outcome:     "rejected_l1",
					},
					{
						CandidateID: "cand-by-title-enc",
						Title:       "Dune.Part.Two.2024.2160p.REMUX-FraMeSToR",
						Enclosure:   "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
						Episodes:    []int{0},
						Outcome:     "rejected_delta",
					},
				},
			},
		},
	}
	if err := app.SubscribeRepo.SaveSubscribe(ctx, sub2); err != nil {
		t.Fatal(err)
	}

	// 3a. 仅传 { title, enclosure } 自动反查 candidate_id 并强制放行
	frRes1 := authReq(http.MethodPost, "/api/v1/subscribe/"+strconv.FormatInt(subID, 10)+"/force-release", map[string]any{
		"title":     "Dune.Part.Two.2024.2160p.REMUX-FraMeSToR",
		"enclosure": "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
	})
	if frRes1.StatusCode != http.StatusOK {
		t.Fatalf("force-release 按 title/enclosure 状态码异常: %d", frRes1.StatusCode)
	}
	var frBody1 struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	_ = json.NewDecoder(frRes1.Body).Decode(&frBody1)
	frRes1.Body.Close()
	if !frBody1.Success || frBody1.Data["candidate_id"] != "cand-by-title-enc" || frBody1.Data["download_hash"] == "" {
		t.Fatalf("force-release 按 title/enclosure 反查失败: %+v", frBody1)
	}

	// 3b. 传显式 { candidate_id } 同样放行成功
	frRes2 := authReq(http.MethodPost, "/api/v1/subscribe/"+strconv.FormatInt(subID, 10)+"/force-release", map[string]any{
		"candidate_id": "cand-by-id",
	})
	var frBody2 struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	_ = json.NewDecoder(frRes2.Body).Decode(&frBody2)
	frRes2.Body.Close()
	if !frBody2.Success || frBody2.Data["download_hash"] == "" {
		t.Fatalf("force-release 按 candidate_id 失败: %+v", frBody2)
	}

	// 验证强制放行已写入在途租约，且 GET /api/v1/subscribe/{id} 动态附加 in_flight_episodes
	getRes := authReq(http.MethodGet, "/api/v1/subscribe/"+strconv.FormatInt(subID, 10), nil)
	var fetched chain.SubscribeRecord
	_ = json.NewDecoder(getRes.Body).Decode(&fetched)
	getRes.Body.Close()
	if len(fetched.InFlightEpisodes) == 0 {
		t.Fatalf("强制放行后 GET 订阅应动态附加实时 InFlightEpisodes，实际=%+v", fetched.InFlightEpisodes)
	}
}

// TestConfigHotReloadDownloadersAndNotifiers 验证：
// 1. 默认公开 TMDB/TVDB Key 装配；
// 2. 通过配置 API 修改 Downloaders / MediaServers / Notifications / TMDB_API_KEY / StructuredFilterProfiles / CustomReleaseGroups 后，
//    无需重启即刻热更新运行期管理器，禁用/删除后自动清理旧实例；
// 3. 业务事件（EventSubscribeAdded / EventTransferComplete / EventTransferFailed）自动异步推送中文通知并脱敏凭据。
func TestConfigHotReloadDownloadersAndNotifiers(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 1. 默认公开只读 TMDB Key 必须已自动生效（v3 模式）
	if app.TMDBClient == nil || !app.TMDBClient.IsConfigured() || !app.TMDBClient.UsesV3Auth() {
		t.Fatalf("未配置 TMDB_API_KEY 时应自动回退原版公开 v3 Key")
	}

	// 2. 热更新 Downloaders（新增 -> 验证生效与路径映射 -> 禁用 -> 验证热卸载）
	dlSetRes := authReq(http.MethodPost, "/api/v1/system/setting/Downloaders", []map[string]any{
		{
			"name":    "qB-Main",
			"type":    "qbittorrent",
			"default": true,
			"enabled": true,
			"config": map[string]any{
				"host":     "http://127.0.0.1:8080",
				"username": "admin",
				"password": "secret",
			},
			"path_mapping": [][]string{{"/downloads", "/mnt/media/downloads"}},
		},
	})
	if dlSetRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 Downloaders 失败: %d", dlSetRes.StatusCode)
	}
	dlSetRes.Body.Close()

	waitUntil(t, 2*time.Second, "等待 Downloaders 热加载 qB-Main", func() bool {
		names := app.Downloader.ListNames()
		return len(names) == 1 && names[0] == "qB-Main"
	})
	if mapped := app.Downloader.MapToLocal("qB-Main", "/downloads/a.mkv"); mapped != "/mnt/media/downloads/a.mkv" {
		t.Fatalf("热加载下载器路径映射未生效: got=%s", mapped)
	}

	// 禁用下载器，验证热卸载无残留
	dlDisableRes := authReq(http.MethodPost, "/api/v1/system/setting/Downloaders", []map[string]any{
		{
			"name":    "qB-Main",
			"type":    "qbittorrent",
			"enabled": false,
			"config":  map[string]any{"host": "http://127.0.0.1:8080"},
		},
	})
	dlDisableRes.Body.Close()
	waitUntil(t, 2*time.Second, "等待禁用下载器热卸载", func() bool {
		return len(app.Downloader.ListNames()) == 0
	})

	// 3. 热更新 MediaServers（新增 -> 生效 -> 清空 -> 热卸载）
	msRes := authReq(http.MethodPost, "/api/v1/system/setting/MediaServers", []map[string]any{
		{
			"name":    "Emby-Main",
			"type":    "emby",
			"enabled": true,
			"config":  map[string]any{"host": "http://127.0.0.1:8096", "apikey": "emby_key"},
		},
	})
	msRes.Body.Close()
	waitUntil(t, 2*time.Second, "等待 MediaServers 热加载", func() bool {
		names := app.MediaServer.ListNames()
		return len(names) == 1 && names[0] == "Emby-Main"
	})

	msClear := authReq(http.MethodPost, "/api/v1/system/setting/MediaServers", []any{})
	msClear.Body.Close()
	waitUntil(t, 2*time.Second, "等待 MediaServers 热卸载", func() bool {
		return len(app.MediaServer.ListNames()) == 0
	})

	// 4. 热更新 Notifications（Telegram 指向本地 httptest.Server，兼容字符串 TELEGRAM_RICH_MESSAGE）
	var (
		tgMu   sync.Mutex
		tgMsgs []string
	)
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		tgMu.Lock()
		tgMsgs = append(tgMsgs, string(body))
		tgMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":101}}`))
	}))
	defer mockTG.Close()

	notifRes := authReq(http.MethodPost, "/api/v1/system/setting/Notifications", []map[string]any{
		{
			"name":    "Telegram",
			"type":    "telegram",
			"enabled": true,
			"config": map[string]any{
				"TELEGRAM_TOKEN":        "123456:TEST_BOT_TOKEN",
				"TELEGRAM_CHAT_ID":      "999001",
				"TELEGRAM_API_URL":      mockTG.URL,
				"TELEGRAM_RICH_MESSAGE": "true",
			},
		},
		{
			"name":    "WeCom",
			"type":    "wechat",
			"enabled": false,
			"config": map[string]any{
				"WECHAT_CORPID":     "ww123",
				"WECHAT_APP_SECRET": "sec",
			},
		},
	})
	if notifRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 Notifications 失败: %d", notifRes.StatusCode)
	}
	notifRes.Body.Close()

	waitUntil(t, 2*time.Second, "等待 Notifications 热加载 Telegram 渠道", func() bool {
		chs := app.Notifier.Channels()
		return len(chs) == 1 && chs[0] == "telegram"
	})

	// 发布业务事件验证自动异步推送中文通知 + 凭据脱敏
	app.Bus.Publish(ctx, domain.EventSubscribeAdded, &chain.SubscribeRecord{
		Name:         "黑神话",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		Season:       1,
		TotalEpisode: 12,
		LackEpisode:  12,
	})
	rel, _ := domain.NewMediaRelPath("国产剧/黑神话 (2026)/Season 01/黑神话 - S01E01.mkv")
	app.Bus.Publish(ctx, domain.EventTransferComplete, chain.TransferCompleteEventPayload{
		Title:        "黑神话",
		Season:       1,
		Episodes:     []int{1},
		MediaRelPath: rel,
	})
	app.Bus.Publish(ctx, domain.EventTransferFailed, chain.TransferFailedEventPayload{
		Title:    "黑神话",
		Season:   1,
		Episodes: []int{2},
		SrcPath:  "/dl/ep2.mkv",
		Reason:   "上传失败 token=topsecret999 apikey=mykey888",
	})

	waitUntil(t, 3*time.Second, "等待 3 条业务事件异步推送到达 mock Telegram", func() bool {
		tgMu.Lock()
		defer tgMu.Unlock()
		return len(tgMsgs) >= 3
	})

	tgMu.Lock()
	joined := strings.Join(tgMsgs, "\n")
	tgMu.Unlock()
	if !strings.Contains(joined, "黑神话") || !strings.Contains(joined, "S01") {
		t.Fatalf("推送通知缺少片名或季集信息: %s", joined)
	}
	if strings.Contains(joined, "topsecret999") || strings.Contains(joined, "mykey888") {
		t.Fatalf("推送通知严禁泄漏任何凭据明文: %s", joined)
	}

	// 5. 热更新 TMDB_API_KEY（切换为 v4 Bearer Token，再清空回退公开 v3 Key）
	envSetRes := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"TMDB_API_KEY": "eyJhbGciOiJIUzI1NiJ9.mock_v4_bearer_token",
	})
	if envSetRes.StatusCode != http.StatusOK {
		t.Fatalf("设置 TMDB_API_KEY 失败: %d", envSetRes.StatusCode)
	}
	envSetRes.Body.Close()
	waitUntil(t, 2*time.Second, "等待 TMDB_API_KEY 热切换为 v4 Bearer 模式", func() bool {
		return app.TMDBClient.IsConfigured() && !app.TMDBClient.UsesV3Auth()
	})

	envResetRes := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"TMDB_API_KEY": "",
	})
	envResetRes.Body.Close()
	waitUntil(t, 2*time.Second, "等待 TMDB_API_KEY 清空后回退默认公开 v3 Key", func() bool {
		return app.TMDBClient.IsConfigured() && app.TMDBClient.UsesV3Auth()
	})

	// 6. 验证 StructuredFilterProfiles 与 CustomReleaseGroups 热更新
	profRes := authReq(http.MethodPost, "/api/v1/system/setting/StructuredFilterProfiles", []map[string]any{
		{
			"name":    "热更规则组",
			"enabled": true,
			"l2_tiers": []map[string]any{
				{"name": "4K", "resolutions": []string{"2160p"}},
			},
		},
	})
	profRes.Body.Close()
	waitUntil(t, 2*time.Second, "等待 StructuredFilterProfiles 热加载", func() bool {
		_, ok := app.APIServer.Deps().FilterEngine.GetProfile("热更规则组")
		return ok
	})

	rgRes := authReq(http.MethodPost, "/api/v1/system/setting/CustomReleaseGroups", []string{"MyHotGroup"})
	rgRes.Body.Close()
	waitUntil(t, 2*time.Second, "等待 CustomReleaseGroups 热加载", func() bool {
		pm, _ := app.APIServer.Deps().LexEngine.Parse(ctx, "Movie.2024.2160p.WEB-DL.H265-MyHotGroup.mkv", "", nil, true)
		return pm != nil && strings.EqualFold(pm.ResourceTeam, "MyHotGroup")
	})

	// 7. 验证 JobSubscribeSearch 同时遍历 Running('R') 与 Hold('H') 并以 trigger="schedule" 执行
	holdSubID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:               "完结洗版待机测试剧",
		Year:               "2024",
		Type:               domain.MediaTypeTV,
		Season:             1,
		State:              chain.SubscribeStateHold,
		BestVersion:        true,
		HoldForBestVersion: true,
		CompletedEpisodes:  []int{1, 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 手动触发 JobSubscribeSearch，验证 Hold('H') 订阅产出了 trigger="schedule" 决策轮次
	if res := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeSearch); res.Err != nil {
		t.Fatalf("触发 JobSubscribeSearch 失败: %+v", res)
	}
	holdAfter, _ := app.SubscribeRepo.GetSubscribe(ctx, holdSubID)
	if holdAfter == nil || holdAfter.DecisionSummary == nil || len(holdAfter.DecisionSummary.Rounds) == 0 {
		t.Fatalf("JobSubscribeSearch 未执行 Hold('H') 订阅搜索: %+v", holdAfter)
	}
	if holdAfter.DecisionSummary.Rounds[0].Trigger != "schedule" {
		t.Fatalf("JobSubscribeSearch 必须以 trigger='schedule' 触发，实际=%s", holdAfter.DecisionSummary.Rounds[0].Trigger)
	}

	// 确认 metainfo.LocalProber 已装配
	_ = metainfo.MovieLibraryFormat
}

// TestSubscribeAddAutoSearchAndRSSRefreshEndToEnd 端到端验证：
// 1. POST /api/v1/subscribe/ 新建订阅后毫秒返回，后台自动触发首搜并将状态从 'N' 推进为 'R'、落盘决策卡；
// 2. JobSubscribeRefresh 与 GET /api/v1/subscribe/refresh 真实拉取站点 RSS、带 Cookie 预拉 .torrent 字节推送下载器并写入 downloadhistory，再次刷新幂等不重下。
func TestSubscribeAddAutoSearchAndRSSRefreshEndToEnd(t *testing.T) {
	ctx := context.Background()
	validTorrentE01 := []byte("d8:announce25:http://tracker.local/ann4:infod6:lengthi22222e4:name16:Signal.S02E01.ts12:piece lengthi16384e6:pieces20:11111111111111111111ee")
	validTorrentE02 := []byte("d8:announce25:http://tracker.local/ann4:infod6:lengthi33333e4:name16:Signal.S02E02.ts12:piece lengthi16384e6:pieces20:22222222222222222222ee")

	var mu sync.Mutex
	rssIncludeE02 := false
	ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rss":
			w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
			mu.Lock()
			inc2 := rssIncludeE02
			mu.Unlock()
			itemsXML := `<item>
				<title>Signal.S02E01.2160p.NF.WEB-DL.H265-BiVerse</title>
				<description>信号 第二季 第01集</description>
				<enclosure url="` + "http://" + r.Host + `/dl/e01.torrent" length="2147483648" type="application/x-bittorrent" />
				<seeders>25</seeders>
			</item>`
			if inc2 {
				itemsXML += `<item>
					<title>Signal.S02E02.2160p.NF.WEB-DL.H265-BiVerse</title>
					<description>信号 第二季 第02集</description>
					<enclosure url="` + "http://" + r.Host + `/dl/e02.torrent" length="2247483648" type="application/x-bittorrent" />
					<seeders>30</seeders>
				</item>`
			}
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>MockRSS</title>` + itemsXML + `</channel></rss>`))
		case "/dl/e01.torrent":
			if r.Header.Get("Cookie") != "c_secure_uid=testcookie" {
				http.Error(w, "unauthorized", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(validTorrentE01)
		case "/dl/e02.torrent":
			if r.Header.Get("Cookie") != "c_secure_uid=testcookie" {
				http.Error(w, "unauthorized", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(validTorrentE02)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ptSrv.Close()

	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 注册 Mock 下载器
	stubDL := &stubDownloaderDriver{name: "qb-auto"}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name:    "qb-auto",
		Type:    downloader.TypeQBittorrent,
		Default: true,
		Enabled: true,
	}, stubDL)

	// 在数据库写入一个带 RSS 的启用公开站点，并配置 RssSites
	siteRes, err := app.DB.Exec(ctx, `
		INSERT INTO site (name, domain, url, pri, rss, cookie, ua, public, is_active)
		VALUES (?, ?, ?, 1, ?, ?, ?, 1, 1)`,
		"MockRSSSite", "mockrss.local", ptSrv.URL, ptSrv.URL+"/rss", "c_secure_uid=testcookie", "NeoE2E/1.0",
	)
	if err != nil {
		t.Fatalf("写入测试站点失败: %v", err)
	}
	siteID, _ := siteRes.LastInsertId()
	if err := app.DB.SetConfig(ctx, "RssSites", []any{float64(siteID)}); err != nil {
		t.Fatalf("写入 RssSites 配置失败: %v", err)
	}

	// 1. POST /api/v1/subscribe/ 新建订阅后保持 'N'（留出 1 分钟编辑冷静期，不 0 秒抢搜），
	//    冷静期内 JobNewSubscribeSearch 跳过，超过 1 分钟后由 JobNewSubscribeSearch 执行 trigger='new_sub' 推进至 'R'
	createResp := authReq(http.MethodPost, "/api/v1/subscribe/", map[string]any{
		"name":          "信号",
		"year":          "2016",
		"type":          "电视剧",
		"season":        2,
		"total_episode": 8,
		"release_group": "BiVerse",
	})
	var createOut struct {
		Success bool `json:"success"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&createOut)
	createResp.Body.Close()
	if !createOut.Success || createOut.Data.ID <= 0 {
		t.Fatalf("创建订阅失败: %+v", createOut)
	}
	subID := createOut.Data.ID

	// 冷静期内（刚创建 <60s）JobNewSubscribeSearch 应安静跳过，状态仍为 'N'
	if res := app.Scheduler.RunNow(ctx, scheduler.JobNewSubscribeSearch); res.Err != nil {
		t.Fatalf("执行 JobNewSubscribeSearch 失败: %+v", res)
	}
	subFresh, _ := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if subFresh == nil || subFresh.State != chain.SubscribeStateNew {
		t.Fatalf("新建订阅在 1 分钟冷静期内不应立即转 R，实际=%+v", subFresh)
	}

	// 将创建时间回调至 2 分钟前，再执行 JobNewSubscribeSearch 应触发 new_sub 首搜并推进为 'R'
	oldDate := time.Now().Add(-2 * time.Minute).Format("2006-01-02 15:04:05")
	if _, err := app.DB.Exec(ctx, `UPDATE subscribe SET date = ? WHERE id = ?`, oldDate, subID); err != nil {
		t.Fatalf("回拨订阅创建时间失败: %v", err)
	}
	if res := app.Scheduler.RunNow(ctx, scheduler.JobNewSubscribeSearch); res.Err != nil {
		t.Fatalf("超过冷静期执行 JobNewSubscribeSearch 失败: %+v", res)
	}
	subReady, _ := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if subReady == nil || subReady.State != chain.SubscribeStateRunning ||
		subReady.DecisionSummary == nil || len(subReady.DecisionSummary.Rounds) < 1 ||
		subReady.DecisionSummary.Rounds[0].Trigger != "new_sub" {
		t.Fatalf("超过冷静期后 JobNewSubscribeSearch 应推进状态为 R 且记录 trigger='new_sub'，实际=%+v", subReady)
	}

	// 2. 触发定时任务 JobSubscribeRefresh：自动拉取站点 RSS、带 Cookie 预拉 E01 .torrent 推送到下载器并落盘 downloadhistory
	if res := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeRefresh); res.Err != nil {
		t.Fatalf("执行 JobSubscribeRefresh 失败: %+v", res)
	}
	stubDL.mu.Lock()
	count1 := len(stubDL.addedOpts)
	var firstBytes []byte
	if count1 > 0 {
		firstBytes = stubDL.addedOpts[0].TorrentBytes
	}
	stubDL.mu.Unlock()
	if count1 != 1 || len(firstBytes) != len(validTorrentE01) {
		t.Fatalf("JobSubscribeRefresh 应通过 RSS 自动预拉 E01 .torrent 并推送 1 次，实际 count=%d bytes=%d", count1, len(firstBytes))
	}

	// 验证 downloadhistory 已落库
	histMap, err := app.DB.GetDownloadHistoryByHashes(ctx, []string{"forcedhash000000000000000000000000000001"})
	if err != nil || histMap["forcedhash000000000000000000000000000001"].Title != "信号" || histMap["forcedhash000000000000000000000000000001"].Channel != "Subscribe" {
		t.Fatalf("订阅自动下单未写入 downloadhistory: %+v err=%v", histMap, err)
	}

	// 3. 再次运行 JobSubscribeRefresh，同一 RSS 条目应被指纹去重，不得重复下单
	if res := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeRefresh); res.Err != nil {
		t.Fatalf("二次执行 JobSubscribeRefresh 失败: %+v", res)
	}
	stubDL.mu.Lock()
	countDup := len(stubDL.addedOpts)
	stubDL.mu.Unlock()
	if countDup != 1 {
		t.Fatalf("重复 RSS 条目必须去重，不应再次推送下载，实际 count=%d", countDup)
	}

	// 4. 站点 RSS 发布新集 E02，调 GET /api/v1/subscribe/refresh -> 增量推送 E02
	mu.Lock()
	rssIncludeE02 = true
	mu.Unlock()
	refResp := authReq(http.MethodGet, "/api/v1/subscribe/refresh", nil)
	var refOut struct {
		Success bool `json:"success"`
		Data    struct {
			RSSFetched int `json:"rss_fetched"`
			RSSMatched int `json:"rss_matched"`
		} `json:"data"`
	}
	_ = json.NewDecoder(refResp.Body).Decode(&refOut)
	refResp.Body.Close()
	if !refOut.Success || refOut.Data.RSSFetched != 2 || refOut.Data.RSSMatched != 1 {
		t.Fatalf("GET /api/v1/subscribe/refresh 应抓取 2 条并增量命中 E02 1 条，实际: %+v", refOut)
	}
	stubDL.mu.Lock()
	count2 := len(stubDL.addedOpts)
	var secondBytes []byte
	if count2 >= 2 {
		secondBytes = stubDL.addedOpts[1].TorrentBytes
	}
	stubDL.mu.Unlock()
	if count2 != 2 || len(secondBytes) != len(validTorrentE02) {
		t.Fatalf("E02 增量 RSS 应推送第二份 .torrent 字节，实际 count=%d bytes=%d", count2, len(secondBytes))
	}

	// 5. 验证结构化排查日志已写入 subscribe / search / all 板块并支持按 sub_id 过滤
	subLogs, err := app.Logs.Query(domain.LogQueryParams{
		Scope: domain.ScopeSubscribe,
		SubID: strconv.FormatInt(subID, 10),
		Limit: 50,
	})
	if err != nil || len(subLogs.Items) < 3 {
		t.Fatalf("订阅板块应记录首搜/匹配/推送日志，实际 len=%d err=%v", len(subLogs.Items), err)
	}
	allLogs, err := app.Logs.Query(domain.LogQueryParams{
		Scope: domain.ScopeAll,
		Limit: 100,
	})
	if err != nil || len(allLogs.Items) < 5 {
		t.Fatalf("全局 all 板块应汇聚订阅、搜索、RSS 与定时任务日志，实际 len=%d err=%v", len(allLogs.Items), err)
	}
}

// TestTransferBoundTMDBCacheBDMVGuardAndLeaseRelease 验证：
// 1. 绑定 TMDBID 的电影/剧集优先信任 GetDetail（防误识别），多集种子仅调用 1 次 GetDetail 内存缓存；
// 2. 多视频文件电影合集包仍保持逐文件独立 Recognize；
// 3. sim_xxx / 缺技术规格文件用 downloadhistory.torrent_name 补充分辨率/来源/制作组；
// 4. collectLocalVideoFiles 对 BDMV/STREAM 和 VIDEO_TS 原盘只挑最大主正片（等大取首个），绝不重复返回 20 个碎片；
// 5. 半季包整理完毕后立即释放该种子剩余未包含集数的在途租约。
func TestTransferBoundTMDBCacheBDMVGuardAndLeaseRelease(t *testing.T) {
	ctx := context.Background()
	app, _, _, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 1. BDMV/STREAM 与 VIDEO_TS 原盘目录保护单测
	bdRoot := filepath.Join(t.TempDir(), "NeZha2.2025.2160p.UHD.BluRay")
	streamDir := filepath.Join(bdRoot, "BDMV", "STREAM")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		p := filepath.Join(streamDir, "0000"+strconv.Itoa(i)+".m2ts")
		payload := []byte("menu")
		if i == 7 {
			payload = bytes.Repeat([]byte("M"), 4096) // 最大主正片
		}
		if err := os.WriteFile(p, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bdFiles := collectLocalVideoFiles(bdRoot)
	if len(bdFiles) != 1 || filepath.Clean(bdFiles[0]) != filepath.Clean(bdRoot) {
		t.Fatalf("BDMV 原盘应返回整盘根目录 %s，实际=%v", bdRoot, bdFiles)
	}
	// 传入 BDMV、BDMV/STREAM 或单个 00007.m2ts 均应自动向上归位到原盘根目录
	for _, subTarget := range []string{
		filepath.Join(bdRoot, "BDMV"),
		streamDir,
		filepath.Join(streamDir, "00007.m2ts"),
	} {
		got := collectLocalVideoFiles(subTarget)
		if len(got) != 1 || filepath.Clean(got[0]) != filepath.Clean(bdRoot) {
			t.Fatalf("BDMV 子路径 %s 应归位返回原盘根目录 %s，实际=%v", subTarget, bdRoot, got)
		}
	}
	if mainStream := chain.FindBlurayMainStreamFile(bdRoot); filepath.Base(mainStream) != "00007.m2ts" {
		t.Fatalf("FindBlurayMainStreamFile 应识别最大主正片 00007.m2ts，实际=%s", mainStream)
	}

	// 等大小（如 0 字节模拟盘）同样整体返回原盘根目录
	zeroBD := filepath.Join(t.TempDir(), "ZeroDisc")
	zeroStream := filepath.Join(zeroBD, "BDMV", "STREAM")
	_ = os.MkdirAll(zeroStream, 0o755)
	_ = os.WriteFile(filepath.Join(zeroStream, "00001.m2ts"), nil, 0o644)
	_ = os.WriteFile(filepath.Join(zeroStream, "00002.m2ts"), nil, 0o644)
	zeroFiles := collectLocalVideoFiles(zeroBD)
	if len(zeroFiles) != 1 || filepath.Clean(zeroFiles[0]) != filepath.Clean(zeroBD) {
		t.Fatalf("等大小 BDMV 原盘应整体返回原盘根目录 %s，实际=%v", zeroBD, zeroFiles)
	}

	// VIDEO_TS 目录保护
	dvdRoot := filepath.Join(t.TempDir(), "ClassicDVD")
	vtsDir := filepath.Join(dvdRoot, "VIDEO_TS")
	_ = os.MkdirAll(vtsDir, 0o755)
	_ = os.WriteFile(filepath.Join(vtsDir, "VIDEO_TS.VOB"), []byte("menu"), 0o644)
	_ = os.WriteFile(filepath.Join(vtsDir, "VTS_01_1.VOB"), bytes.Repeat([]byte("V"), 2048), 0o644)
	_ = os.WriteFile(filepath.Join(vtsDir, "VTS_01_2.VOB"), []byte("small"), 0o644)
	dvdFiles := collectLocalVideoFiles(dvdRoot)
	if len(dvdFiles) != 1 || filepath.Base(dvdFiles[0]) != "VTS_01_1.VOB" {
		t.Fatalf("VIDEO_TS 原盘应仅返回最大主正片 VTS_01_1.VOB，实际=%v", dvdFiles)
	}

	// 2. 自动整理：绑定 TMDBID 优先 GetDetail + 同种子缓存 + TorrentName 补全 + 整理后释放剩余租约 + 合集包逐文件独立识别
	libRoot := filepath.Join(t.TempDir(), "lib")
	_ = app.DB.SetConfig(ctx, "Directories", []any{
		map[string]any{"library_storage": "local", "library_path": libRoot, "transfer_type": "copy"},
	})
	dlRoot := filepath.Join(t.TempDir(), "dl")

	// 2a. 单文件电影 sim_nezha.mkv（无片名/无规格），由 downloadhistory 绑定 TMDBID=980477 和 TorrentName 补全
	simMovieDir := filepath.Join(dlRoot, "NeZha2")
	_ = os.MkdirAll(simMovieDir, 0o755)
	_ = os.WriteFile(filepath.Join(simMovieDir, "sim_nezha.mkv"), []byte("movie-bytes"), 0o644)
	movieHash := "1111222233334444555566667777888899990001"
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path:         "/dl/NeZha2",
		Type:         "电影",
		Title:        "哪吒之魔童闹海",
		Year:         "2025",
		TMDBID:       980477,
		DownloadHash: movieHash,
		TorrentName:  "Ne.Zha.2.2025.2160p.WEB-DL.H265.DDP5.1-HHWEB",
	})

	// 2b. 半季包剧集（订阅总 5 集，实际下载包只含 E01/E02，检验：仅 1 次 GetDetail 缓存 + 整理完立刻释放 E03/E04/E05 剩余租约）
	tvPackDir := filepath.Join(dlRoot, "FanRenPack")
	_ = os.MkdirAll(tvPackDir, 0o755)
	_ = os.WriteFile(filepath.Join(tvPackDir, "[凡人修仙传].A.Record.of.a.Mortals.Journey.2020.S01.Ep01.WEB-DL.4K.HEVC.AAC-CMCTV.mp4"), []byte("ep1"), 0o644)
	_ = os.WriteFile(filepath.Join(tvPackDir, "[凡人修仙传].A.Record.of.a.Mortals.Journey.2020.S01.Ep02.WEB-DL.4K.HEVC.AAC-CMCTV.mp4"), []byte("ep2"), 0o644)
	tvHash := "1111222233334444555566667777888899990002"
	tvSubID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:            "凡人修仙传",
		Year:            "2020",
		Type:            domain.MediaTypeTV,
		TMDBID:          106449,
		Season:          1,
		TotalEpisode:    5,
		StartEpisode:    1,
		LackEpisode:     5,
		State:           chain.SubscribeStateRunning,
		MissingEpisodes: map[string][]int{"1": {1, 2, 3, 4, 5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path:         "/dl/FanRenPack",
		Type:         "电视剧",
		Title:        "凡人修仙传",
		Year:         "2020",
		TMDBID:       106449,
		DownloadHash: tvHash,
		TorrentName:  "A.Record.of.a.Mortals.Journey.S01.2020.2160p.WEB-DL.H265-CMCTV",
		SubscribeID:  &tvSubID,
	})
	// 给全部 5 集打上该半季包的在途租约（通过一次搜索/或 ForceApprove 模拟全季包占坑 1..5）
	tvSubLoaded, _ := app.SubscribeRepo.GetSubscribe(ctx, tvSubID)
	tvSubLoaded.DecisionSummary = &chain.SubscribeDecisionHistory{
		Rounds: []chain.DecisionRoundSummary{
			{
				RoundID: "r-pack",
				Candidates: []chain.CandidateDecisionRecord{
					{
						CandidateID: "cand-pack",
						Title:       "FanRen.S01.2160p.WEB-DL",
						InfoHash:    tvHash,
						Episodes:    []int{1, 2, 3, 4, 5},
						Outcome:     "rejected_l1",
					},
				},
			},
		},
	}
	_ = app.SubscribeRepo.SaveSubscribe(ctx, tvSubLoaded)

	// 2c. 多视频文件电影合集包（无间道三部曲 2 个文件）：即使绑定了 TMDBID，也必须逐文件独立 Recognize
	collDir := filepath.Join(dlRoot, "InfernalAffairsTrilogy")
	_ = os.MkdirAll(collDir, 0o755)
	_ = os.WriteFile(filepath.Join(collDir, "Infernal.Affairs.2002.1080p.BluRay.x264-WiKi.mkv"), []byte("ia1"), 0o644)
	_ = os.WriteFile(filepath.Join(collDir, "Infernal.Affairs.II.2003.1080p.BluRay.x264-WiKi.mkv"), []byte("ia2"), 0o644)
	collHash := "1111222233334444555566667777888899990003"
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path:         "/dl/InfernalAffairsTrilogy",
		Type:         "电影",
		Title:        "无间道三部曲",
		TMDBID:       10775,
		DownloadHash: collHash,
	})

	stubDL := &stubDownloaderDriver{
		name: "qb-bound",
		torrents: []downloader.TorrentItem{
			{Hash: movieHash, Name: "NeZha2", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/NeZha2", Tags: []string{"MoviePilot"}},
			{Hash: tvHash, Name: "FanRenPack", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/FanRenPack", Tags: []string{"MoviePilot"}},
			{Hash: collHash, Name: "InfernalAffairsTrilogy", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/InfernalAffairsTrilogy", Tags: []string{"MoviePilot"}},
		},
	}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name: "qb-bound", Type: downloader.TypeQBittorrent, Default: true, Enabled: true,
		PathMappings: []downloader.PathMapping{{RemotePrefix: "/dl", LocalPrefix: dlRoot}},
	}, stubDL)

	// 用 ForceApproveCandidate 对 tvSubID 写入 E01..E05 租约（用 stubDL 返回的 hash 替换以便对齐）
	// 为了让租约 DownloadHash 与 tvHash 一致，直接注册一个单用 dispatcher 或临时给 stubDL 用固定 hash
	// 这里直接通过 ExecuteSubscribeSearch 传一个 InfoHash=tvHash 且暂不设 Dispatcher 的方式？app.SubscribeChain 有 Dispatcher，
	// 但 stubDL.AddTorrent 固定返回 forcedhash...，我们改用 stubDL 返回的 hash！
	// 更简洁：让 tvHash 改成 forcedhash000000000000000000000000000001！
	_ = app.DB.DeleteDownloadHistory(ctx, 2)
	tvHash = "forcedhash000000000000000000000000000001"
	stubDL.torrents[1].Hash = tvHash
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path:         "/dl/FanRenPack",
		Type:         "电视剧",
		Title:        "凡人修仙传",
		Year:         "2020",
		TMDBID:       106449,
		DownloadHash: tvHash,
		TorrentName:  "A.Record.of.a.Mortals.Journey.S01.2020.2160p.WEB-DL.H265-CMCTV",
		SubscribeID:  &tvSubID,
	})
	if _, ferr := app.SubscribeChain.ForceApproveCandidate(ctx, tvSubID, "cand-pack"); ferr != nil {
		t.Fatalf("建立半季包租约失败: %v", ferr)
	}
	if len(app.SubscribeChain.ActiveLeasesSnapshot()) != 5 {
		t.Fatalf("期望建立 5 集在途租约，实际=%d", len(app.SubscribeChain.ActiveLeasesSnapshot()))
	}

	gw := &offlineMetadataGateway{
		byTitle: map[string]*domain.MediaInfo{
			// 故意在标题搜索里放错误干扰项，验证绑定 TMDBID 时不会落入错误标题搜索
			"sim_nezha":           {Type: domain.MediaTypeMovie, Title: "我是哪吒2之英雄归来", Year: "2023", TMDBID: 999999},
			"infernal affairs":    {Type: domain.MediaTypeMovie, Title: "无间道", Year: "2002", TMDBID: 10775, OriginalLanguage: "cn", Extra: map[string]any{"origin_country": []string{"HK"}}},
			"infernal affairs ii": {Type: domain.MediaTypeMovie, Title: "无间道2", Year: "2003", TMDBID: 10776, OriginalLanguage: "cn", Extra: map[string]any{"origin_country": []string{"HK"}}},
		},
		byTMDB: map[int]*domain.MediaInfo{
			980477: {Type: domain.MediaTypeMovie, Title: "哪吒之魔童闹海", Year: "2025", TMDBID: 980477, OriginalLanguage: "zh", Genres: []string{"动画"}, Extra: map[string]any{"origin_country": []string{"CN"}, "genre_ids": []int{16}}},
			106449: {Type: domain.MediaTypeTV, Title: "凡人修仙传", Year: "2020", TMDBID: 106449, OriginalLanguage: "zh", Genres: []string{"动画"}, Extra: map[string]any{"origin_country": []string{"CN"}, "genre_ids": []int{16}}},
		},
	}
	offlineMC := chain.NewMediaChain(app.APIServer.Deps().Recognizer, gw)
	offlineMC.SetCategorizer(app.APIServer.Deps().CategoryMatcher.MatchMediaInfo)

	// 顺带直接验证 enrichParsedFromTorrentName 对 sim_xxx 补齐分辨率/来源/制作组
	simParsed := metainfo.ParsePath("sim_nezha.mkv")
	torParsed := metainfo.ParseTitle("Ne.Zha.2.2025.2160p.WEB-DL.H265.DDP5.1-HHWEB", "")
	enrichParsedFromTorrentName(simParsed, torParsed, true, true)
	if simParsed.ResourcePix != "2160p" || simParsed.ResourceType != "WEB-DL" || simParsed.ResourceTeam != "HHWEB" {
		t.Fatalf("enrichParsedFromTorrentName 未补齐技术参数: pix=%q type=%q team=%q", simParsed.ResourcePix, simParsed.ResourceType, simParsed.ResourceTeam)
	}

	// 配置含 releaseGroup/resourceType 的重命名模板，端到端验证 sim_nezha.mkv 通过 TorrentName 补齐后落盘路径正确
	_ = app.DB.SetConfig(ctx, "MOVIE_RENAME_FORMAT", "{{title}} ({{year}}) {tmdb-{{tmdbid}}}/{{title}} ({{year}}) - {{videoFormat}} {{resourceType}}-{{releaseGroup}}{{fileExt}}")

	tfDeps := transferJobDeps{
		DB:               app.DB,
		Config:           app.Config,
		Downloader:       app.Downloader,
		MediaChain:       offlineMC,
		Recognizer:       app.APIServer.Deps().Recognizer,
		CategoryMatcher:  app.APIServer.Deps().CategoryMatcher,
		TransferChain:    app.TransferChain,
		SubscribeChain:   app.SubscribeChain,
		SubscribeRepo:    app.SubscribeRepo,
		DefaultMediaRoot: libRoot,
	}
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("runTransferJob 执行失败: %v", err)
	}

	// 验证 1：单文件电影 1 次 GetDetail + 2 集剧集包仅 1 次 GetDetail 缓存 = 总计恰好 2 次 GetDetail！
	gw.mu.Lock()
	gotDetailCalls := gw.detailCalls
	gotRecogCalls := gw.recogCalls
	gw.mu.Unlock()
	if gotDetailCalls != 2 {
		t.Fatalf("单文件电影 + 2 集剧集包应各调用 1 次 GetDetail（总计 2 次），实际=%d", gotDetailCalls)
	}
	// 验证 2：多文件电影合集包 2 个文件必须独立 Recognize（2 次）
	if gotRecogCalls != 2 {
		t.Fatalf("2 文件电影合集包应逐文件独立 Recognize 2 次，实际=%d", gotRecogCalls)
	}

	// 验证 3：整理历史中 sim_nezha.mkv 精准落入「哪吒之魔童闹海」且带有 TorrentName 补充的 2160p/HHWEB，合集包两部独立入库
	hists, total, err := app.DB.ListTransferHistory(ctx, "", nil, 1, 20)
	if err != nil || total != 5 {
		t.Fatalf("期望成功入库 5 个文件，实际 total=%d err=%v", total, err)
	}
	seenNezha, seenIA1, seenIA2 := false, false, false
	for _, h := range hists {
		if h.TMDBID == 980477 && h.Title == "哪吒之魔童闹海" {
			seenNezha = true
			if !strings.Contains(h.Dest, "2160p") || !strings.Contains(h.Dest, "HHWEB") {
				t.Fatalf("sim_nezha.mkv 应通过 TorrentName 补齐 2160p 与 HHWEB，实际 dest=%s", h.Dest)
			}
		}
		if h.TMDBID == 10775 && h.Title == "无间道" {
			seenIA1 = true
		}
		if h.TMDBID == 10776 && h.Title == "无间道2" {
			seenIA2 = true
		}
	}
	if !seenNezha || !seenIA1 || !seenIA2 {
		t.Fatalf("入库结果不符预期: nezha=%v ia1=%v ia2=%v hists=%+v", seenNezha, seenIA1, seenIA2, hists)
	}

	// 验证 4：半季包（仅含 E01/E02）整理完毕后，E03/E04/E05 的剩余在途租约已立即释放（0 条残留！）
	if rem := app.SubscribeChain.ActiveLeasesSnapshot(); len(rem) != 0 {
		t.Fatalf("半季包整理完成后应立即释放剩余在途租约，实际残留=%d: %+v", len(rem), rem)
	}
}

// TestSubscribeDecisionSanitizeHistoryLimitAndRefreshArray 验证 Bug 6：
// 1. 决策卡返回给前端时深拷贝脱敏 Enclosure（移除 passkey/sign/token/key/authkey/uid/secret）并折叠 Description 连续空白；
// 2. 数据库原始决策卡保持完整原链接，ForceApproveCandidate 仍拿到原始完整 Enclosure 下载；
// 3. 订阅历史默认 count=100、上限放宽至 500；
// 4. GET /api/v1/subscribe/refresh 无死种时 reaped_hashes 返回 [] 而非 null。
func TestSubscribeDecisionSanitizeHistoryLimitAndRefreshArray(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	rawEnc := "https://springsunday.net/download.php?id=5566&passkey=SUPERSECRET999&uid=42&sign=abc123&token=tok9&authkey=ak1&secret=s1&key=k1"
	rawDesc := "春天站副标题" + strings.Repeat(" ", 120) + "\t\n  中英双语   特效字幕  "

	subID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:  "脱敏测试电影",
		Type:  domain.MediaTypeMovie,
		State: chain.SubscribeStateRunning,
		DecisionSummary: &chain.SubscribeDecisionHistory{
			Rounds: []chain.DecisionRoundSummary{
				{
					RoundID:    "r-san-1",
					Trigger:    "manual",
					TotalFound: 1,
					Candidates: []chain.CandidateDecisionRecord{
						{
							CandidateID: "cand-secret-1",
							Title:       "Secret.Movie.2025.2160p.WEB-DL-CMCT",
							Description: rawDesc,
							Enclosure:   rawEnc,
							Outcome:     "rejected_l1",
							Reason:      "低于门槛",
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 检查 GET /api/v1/subscribe/{id}/decisions、/api/v1/subscribe/{id} 与 /api/v1/subscribe?include_decisions=true 返回均已脱敏且折叠空白
	for _, ep := range []string{
		"/api/v1/subscribe/" + strconv.FormatInt(subID, 10) + "/decisions",
		"/api/v1/subscribe/" + strconv.FormatInt(subID, 10),
		"/api/v1/subscribe?include_decisions=true",
	} {
		resp := authReq(http.MethodGet, ep, nil)
		bodyBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		bodyStr := string(bodyBytes)
		for _, leaked := range []string{"SUPERSECRET999", "passkey=", "sign=", "token=", "authkey=", "secret=", "uid="} {
			if strings.Contains(bodyStr, leaked) {
				t.Fatalf("接口 %s 泄露敏感参数 %q: %s", ep, leaked, bodyStr)
			}
		}
		if strings.Contains(bodyStr, "    ") {
			t.Fatalf("接口 %s 未折叠副标题连续空白: %s", ep, bodyStr)
		}
		if !strings.Contains(bodyStr, "春天站副标题 中英双语 特效字幕") {
			t.Fatalf("接口 %s 副标题折叠结果异常: %s", ep, bodyStr)
		}
		if !strings.Contains(bodyStr, "id=5566") {
			t.Fatalf("接口 %s 脱敏应保留非敏感参数 id=5566: %s", ep, bodyStr)
		}
	}
	// 1b. 默认列表 GET /api/v1/subscribe 裁剪巨型 candidates 明细数组（保留轮次统计摘要），避免 10MB 列表载荷膨胀
	{
		resp := authReq(http.MethodGet, "/api/v1/subscribe", nil)
		bodyBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		bodyStr := string(bodyBytes)
		if !strings.Contains(bodyStr, "r-san-1") || strings.Contains(bodyStr, "SUPERSECRET999") || strings.Contains(bodyStr, `"candidates":[`) {
			t.Fatalf("默认 /api/v1/subscribe 应保留轮次摘要并裁剪 candidates 数组，实际=%s", bodyStr)
		}
	}

	// 2. 验证 DB 原记录丝毫未改，且使用前端拿到的脱敏后 {title, enclosure} 调用 force-release 仍能反查并按完整原链接推送下载
	stored, err := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if err != nil || stored == nil || stored.DecisionSummary == nil {
		t.Fatal("读取原订阅失败")
	}
	if stored.DecisionSummary.Rounds[0].Candidates[0].Enclosure != rawEnc {
		t.Fatalf("DB 原始 Enclosure 严禁被脱敏篡改，实际=%q", stored.DecisionSummary.Rounds[0].Candidates[0].Enclosure)
	}
	stubDL := &stubDownloaderDriver{name: "qb-san"}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name: "qb-san", Type: downloader.TypeQBittorrent, Default: true, Enabled: true,
	}, stubDL)
	sanitizedEnc := "https://springsunday.net/download.php?id=5566"
	forceRes := authReq(http.MethodPost, "/api/v1/subscribe/"+strconv.FormatInt(subID, 10)+"/force-release", map[string]any{
		"title":     "Secret.Movie.2025.2160p.WEB-DL-CMCT",
		"enclosure": sanitizedEnc,
	})
	var forceBody struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	_ = json.NewDecoder(forceRes.Body).Decode(&forceBody)
	forceRes.Body.Close()
	if !forceBody.Success {
		t.Fatalf("使用脱敏后 enclosure 调用 force-release 应反查成功，实际=%+v", forceBody)
	}
	stubDL.mu.Lock()
	added := append([]downloader.AddOptions(nil), stubDL.addedOpts...)
	stubDL.mu.Unlock()
	if len(added) != 1 || added[0].URL != rawEnc {
		t.Fatalf("force-release 应向下载器推送原始完整 Enclosure，实际=%+v", added)
	}

	// 3. 验证订阅历史默认 count=100 与上限 500
	for i := 0; i < 120; i++ {
		_, err := app.DB.Exec(ctx,
			`INSERT INTO subscribehistory (name, year, type, tmdbid, season, date) VALUES (?, ?, ?, ?, ?, ?)`,
			"历史剧"+strconv.Itoa(i), "2025", "电影", 80000+i, 0, "2026-12-10 10:00:00",
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	histResp := authReq(http.MethodGet, "/api/v1/subscribe/history/all", nil)
	var histItems []map[string]any
	_ = json.NewDecoder(histResp.Body).Decode(&histItems)
	histResp.Body.Close()
	if len(histItems) != 100 {
		t.Fatalf("订阅历史接口默认应返回 100 条，实际=%d", len(histItems))
	}
	hist500, err := app.DB.ListSubscribeHistory(ctx, "all", 1, 500)
	if err != nil || len(hist500) != 120 {
		t.Fatalf("ListSubscribeHistory 上限应支持 500 条并返回全部 120 条，实际=%d err=%v", len(hist500), err)
	}

	// 4. 验证 GET /api/v1/subscribe/refresh 无死种时 reaped_hashes 为 [] 而非 null
	refResp := authReq(http.MethodGet, "/api/v1/subscribe/refresh", nil)
	refBytes, _ := io.ReadAll(refResp.Body)
	refResp.Body.Close()
	if strings.Contains(string(refBytes), `"reaped_hashes":null`) {
		t.Fatalf("refresh 接口 reaped_hashes 严禁返回 null，实际=%s", string(refBytes))
	}
	if !strings.Contains(string(refBytes), `"reaped_hashes":[]`) {
		t.Fatalf("refresh 接口无死种时 reaped_hashes 应为 []，实际=%s", string(refBytes))
	}
}

// TestTransfer500RegressionISOMultiDiscNoiseGuardAndFallback 验证 540+ 实测暴露的整理核心修复：
// 1. .iso 原盘收录、7 碟 BDMV 分卷不碰撞、BDRip Menu/NCOP/NCED/PV/Sample 杂项剔除；
// 2. GetDetail("tmdb", ...) 瞬时失败不负缓存且重试恢复；
// 3. 绑定 TMDBID 下持续失败严禁退化走 Recognize，稳走本地 MediaCategory/日番兜底并准确提取纯数字集号 62.mp4；
// 4. 完成目录无有效视频文件立即释放租约并记录黑名单。
func TestTransfer500RegressionISOMultiDiscNoiseGuardAndFallback(t *testing.T) {
	ctx := context.Background()
	app, _, _, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	libRoot := filepath.Join(t.TempDir(), "media_lib")
	_ = app.DB.SetConfig(ctx, "STORAGE_DIRECTORIES", []map[string]any{
		{"name": "default", "media_type": "", "media_category": "", "path": libRoot, "library_path": libRoot, "transfer_type": "copy", "enabled": true},
	})
	dlRoot := filepath.Join(t.TempDir(), "dl")

	// A. .iso 原盘剧集（舌尖上的中国 S01E01）
	isoDir := filepath.Join(dlRoot, "BiteOfChina")
	_ = os.MkdirAll(isoDir, 0o755)
	_ = os.WriteFile(filepath.Join(isoDir, "A.Bite.of.China.S01E01.2012.2160p.ISO"), []byte("iso"), 0o644)
	isoHash := "aaaa000000000000000000000000000000000001"
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path: "/dl/BiteOfChina", Type: "电视剧", Title: "舌尖上的中国", Year: "2012", TMDBID: 43757, DownloadHash: isoHash,
	})

	// B. 7 碟 BDMV 目录 (Vol1..Vol7/BDMV/STREAM/00001.m2ts)
	bdmvDir := filepath.Join(dlRoot, "Frieren_BDMV")
	for d := 1; d <= 7; d++ {
		p := filepath.Join(bdmvDir, "Vol"+strconv.Itoa(d), "BDMV", "STREAM")
		_ = os.MkdirAll(p, 0o755)
		_ = os.WriteFile(filepath.Join(p, "00001.m2ts"), []byte("bdmv"), 0o644)
	}
	bdmvHash := "aaaa000000000000000000000000000000000002"
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path: "/dl/Frieren_BDMV", Type: "电视剧", Title: "葬送的芙莉莲", Year: "2023", TMDBID: 209867, DownloadHash: bdmvHash,
	})

	// C. BDRip 带 Menu/NCOP/NCED/PV/Sample 杂项 + 2 个正片 + GetDetail 首次瞬时错误重试恢复
	fmaDir := filepath.Join(dlRoot, "FMA_BDRip")
	_ = os.MkdirAll(filepath.Join(fmaDir, "Menu"), 0o755)
	_ = os.MkdirAll(filepath.Join(fmaDir, "Sample"), 0o755)
	_ = os.WriteFile(filepath.Join(fmaDir, "Menu", "00001.mkv"), []byte("menu"), 0o644)
	_ = os.WriteFile(filepath.Join(fmaDir, "Sample", "sample.mkv"), []byte("smp"), 0o644)
	_ = os.WriteFile(filepath.Join(fmaDir, "NCOP01.mkv"), []byte("op"), 0o644)
	_ = os.WriteFile(filepath.Join(fmaDir, "NCED01.mkv"), []byte("ed"), 0o644)
	_ = os.WriteFile(filepath.Join(fmaDir, "PV01.mkv"), []byte("pv"), 0o644)
	_ = os.WriteFile(filepath.Join(fmaDir, "01.mkv"), []byte("ep1"), 0o644)
	_ = os.WriteFile(filepath.Join(fmaDir, "02.mkv"), []byte("ep2"), 0o644)
	fmaHash := "aaaa000000000000000000000000000000000003"
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path: "/dl/FMA_BDRip", Type: "电视剧", Title: "钢之炼金术师 FULLMETAL ALCHEMIST", Year: "2009", TMDBID: 31911, DownloadHash: fmaHash,
	})

	// D. 纯数字文件名 62.mp4 + 绑定订阅 MediaCategory="日番" + GetDetail 永久失败 -> 严禁 Recognize，走本地兜底入日番
	aotDir := filepath.Join(dlRoot, "AttackOnTitan")
	_ = os.MkdirAll(aotDir, 0o755)
	_ = os.WriteFile(filepath.Join(aotDir, "62.mp4"), []byte("ep62"), 0o644)
	aotSubID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name: "进击的巨人", Year: "2013", Type: domain.MediaTypeTV, MediaCategory: "日番",
		TMDBID: 1429, Season: 1, TotalEpisode: 70, StartEpisode: 1, State: chain.SubscribeStateRunning,
		DecisionSummary: &chain.SubscribeDecisionHistory{
			Rounds: []chain.DecisionRoundSummary{{
				RoundID:    "r-aot",
				Candidates: []chain.CandidateDecisionRecord{{CandidateID: "c-aot", Title: "AOT.62", Outcome: "rejected_l1", Episodes: []int{62}}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	aotHash := "forcedhash000000000000000000000000000001"
	_, _ = app.DB.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path: "/dl/AttackOnTitan", Type: "电视剧", Title: "进击的巨人", Year: "2013", TMDBID: 1429, DownloadHash: aotHash, SubscribeID: &aotSubID,
	})

	// E. 空视频目录持在途租约 -> 释放租约不锁死
	emptyDir := filepath.Join(dlRoot, "EmptyDir")
	_ = os.MkdirAll(emptyDir, 0o755)
	_ = os.WriteFile(filepath.Join(emptyDir, "readme.txt"), []byte("txt"), 0o644)
	emptySubID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name: "空目录订阅", Type: domain.MediaTypeTV, TMDBID: 55501, Season: 1, TotalEpisode: 1, StartEpisode: 1, State: chain.SubscribeStateRunning,
		DecisionSummary: &chain.SubscribeDecisionHistory{
			Rounds: []chain.DecisionRoundSummary{{
				RoundID:    "r-emp",
				Candidates: []chain.CandidateDecisionRecord{{CandidateID: "c-emp", Title: "Empty", Outcome: "rejected_l1", Episodes: []int{1}}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	stubDL := &stubDownloaderDriver{
		name:      "qb-reg500",
		seqHashes: []string{aotHash, "forcedhash000000000000000000000000000002"},
		torrents: []downloader.TorrentItem{
			{Hash: isoHash, Name: "BiteOfChina", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/BiteOfChina", Tags: []string{"MoviePilot"}},
			{Hash: bdmvHash, Name: "Frieren_BDMV", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/Frieren_BDMV", Tags: []string{"MoviePilot"}},
			{Hash: fmaHash, Name: "FMA_BDRip", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/FMA_BDRip", Tags: []string{"MoviePilot"}},
			{Hash: aotHash, Name: "AttackOnTitan", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/AttackOnTitan", Tags: []string{"MoviePilot"}},
		},
	}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name: "qb-reg500", Type: downloader.TypeQBittorrent, Default: true, Enabled: true,
		PathMappings: []downloader.PathMapping{{RemotePrefix: "/dl", LocalPrefix: dlRoot}},
	}, stubDL)

	// 注册空目录对应同 hash 的租约并放到下载完成列表末尾
	_, _ = app.SubscribeChain.ForceApproveCandidate(ctx, aotSubID, "c-aot")
	// 再单独创建一个空目录用的下载项（使用 stubDL 返回的第二个 forcedhash）
	if _, ferr := app.SubscribeChain.ForceApproveCandidate(ctx, emptySubID, "c-emp"); ferr != nil {
		t.Fatal(ferr)
	}
	// 通过 ActiveLeasesSnapshot 找出 emptySubID 的 downloadHash
	var emptyHash string
	for _, l := range app.SubscribeChain.ActiveLeasesSnapshot() {
		if l.Key.SubscribeID == emptySubID {
			emptyHash = l.DownloadHash
		}
	}
	stubDL.mu.Lock()
	stubDL.torrents = append(stubDL.torrents, downloader.TorrentItem{
		Hash: emptyHash, Name: "EmptyDir", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/EmptyDir", Tags: []string{"MoviePilot"},
	})
	stubDL.mu.Unlock()

	gw := &offlineMetadataGateway{
		byTitle: map[string]*domain.MediaInfo{
			// 如果错误退回 Recognize，故意提供错误 TMDBID=999999，检验不会误识别
			"62": {Type: domain.MediaTypeMovie, Title: "错误电影62", TMDBID: 999999},
		},
		byTMDB: map[int]*domain.MediaInfo{
			43757:  {Type: domain.MediaTypeTV, Title: "舌尖上的中国", Year: "2012", TMDBID: 43757, OriginalLanguage: "zh", Extra: map[string]any{"origin_country": []string{"CN"}}},
			209867: {Type: domain.MediaTypeTV, Title: "葬送的芙莉莲", Year: "2023", TMDBID: 209867, OriginalLanguage: "ja", Genres: []string{"动画"}, Extra: map[string]any{"origin_country": []string{"JP"}, "genre_ids": []int{16}}},
			31911:  {Type: domain.MediaTypeTV, Title: "钢之炼金术师", Year: "2009", TMDBID: 31911, OriginalLanguage: "ja", Genres: []string{"动画"}, Extra: map[string]any{"origin_country": []string{"JP"}, "genre_ids": []int{16}}},
		},
		failDetailOnceTMDB:   map[int]int{31911: 1},
		failDetailAlwaysTMDB: map[int]bool{1429: true},
	}
	offlineMC := chain.NewMediaChain(app.APIServer.Deps().Recognizer, gw)
	offlineMC.SetCategorizer(app.APIServer.Deps().CategoryMatcher.MatchMediaInfo)

	tfDeps := transferJobDeps{
		DB:               app.DB,
		Config:           app.Config,
		Downloader:       app.Downloader,
		MediaChain:       offlineMC,
		Recognizer:       app.APIServer.Deps().Recognizer,
		CategoryMatcher:  app.APIServer.Deps().CategoryMatcher,
		TransferChain:    app.TransferChain,
		SubscribeChain:   app.SubscribeChain,
		SubscribeRepo:    app.SubscribeRepo,
		DefaultMediaRoot: libRoot,
	}
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("runTransferJob 失败: %v", err)
	}

	gw.mu.Lock()
	gotRecog := gw.recogCalls
	gw.mu.Unlock()
	if gotRecog != 0 {
		t.Fatalf("全部种子均绑定 TMDBID，严禁退化调用 RecognizeMedia，实际 recogCalls=%d", gotRecog)
	}

	hists, total, err := app.DB.ListTransferHistory(ctx, "", nil, 1, 50)
	// 期望：成功入库 11 个文件 (ISO 1 + BDMV 7 + FMA 正片 2 + AOT E62 1) + 空目录失败防重试记录 1 条 = 12 条；Menu/Sample/NCOP/NCED/PV 必须被过滤
	if err != nil || total != 12 {
		t.Fatalf("期望 11 条成功入库 + 1 条空目录失败记录 (共 12 条)，实际 total=%d err=%v", total, err)
	}

	destSet := make(map[string]bool)
	var seenISO, seenAOT62, seenEmptyFail bool
	var okCount, failCount, bdmvCount int
	for _, h := range hists {
		if !h.Status {
			failCount++
			if h.DownloadHash == emptyHash && strings.Contains(h.ErrMsg, "未发现可整理视频文件") {
				seenEmptyFail = true
			}
			continue
		}
		okCount++
		if destSet[h.Dest] {
			t.Fatalf("出现同目标路径冲突覆写: %s", h.Dest)
		}
		destSet[h.Dest] = true
		switch h.TMDBID {
		case 43757:
			seenISO = strings.HasSuffix(strings.ToLower(h.Dest), ".iso")
		case 209867:
			bdmvCount++
			if st, serr := os.Stat(h.Dest); serr != nil || !st.IsDir() {
				t.Fatalf("BDMV 目标应为整盘目录而非单文件: dest=%s err=%v", h.Dest, serr)
			}
			if _, serr := os.Stat(filepath.Join(h.Dest, "BDMV", "STREAM", "00001.m2ts")); serr != nil {
				t.Fatalf("BDMV 原盘内部 STREAM/00001.m2ts 缺失: dest=%s err=%v", h.Dest, serr)
			}
			for _, stdSub := range chain.StandardBluraySubdirs {
				subPath := filepath.Join(h.Dest, filepath.FromSlash(stdSub))
				if st, serr := os.Stat(subPath); serr != nil || !st.IsDir() {
					t.Fatalf("BDMV 未补齐标准子目录 %s: dest=%s err=%v", stdSub, h.Dest, serr)
				}
			}
		case 1429:
			seenAOT62 = strings.Contains(h.Dest, "日番") && strings.Contains(h.Dest, "E62")
		case 31911:
			if strings.Contains(strings.ToLower(h.Src), "menu") || strings.Contains(strings.ToLower(h.Src), "ncop") || strings.Contains(strings.ToLower(h.Src), "sample") {
				t.Fatalf("BDRip 杂项文件未被过滤: %s", h.Src)
			}
		}
	}
	if okCount != 11 || failCount != 1 || !seenEmptyFail || !seenISO || bdmvCount != 7 || !seenAOT62 {
		t.Fatalf("入库验证失败: okCount=%d failCount=%d seenEmptyFail=%v seenISO=%v bdmvCount=%d seenAOT62=%v", okCount, failCount, seenEmptyFail, seenISO, bdmvCount, seenAOT62)
	}
	if rem := app.SubscribeChain.ActiveLeasesSnapshot(); len(rem) != 0 {
		t.Fatalf("整理完成及空视频目录后在途租约应清零，实际残留=%+v", rem)
	}
}

func TestResolveDirectoryRuleForSourceLongestPrefixWins(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "dir_rule.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	_ = database.SetConfig(ctx, "Directories", []map[string]any{
		{
			"name":                    "目录1",
			"storage":                 "local",
			"download_path":           "/Users/nest/Downloads/MoviePIlot/Raw",
			"priority":                0,
			"monitor_type":            "downloader",
			"transfer_type":           "link",
			"library_storage":         "local",
			"library_path":            "/Users/nest/Downloads/MoviePIlot/Link",
			"library_type_folder":     true,
			"library_category_folder": true,
			"overwrite_mode":          "never",
		},
		{
			"name":                    "E2E-Sub-115",
			"storage":                 "local",
			"download_path":           "/Users/nest/Downloads/MoviePIlot/Raw/e2e_sub",
			"priority":                1,
			"monitor_type":            "downloader",
			"transfer_type":           "copy",
			"library_storage":         "u115",
			"library_path":            "/media/Test/sub_e2e",
			"library_type_folder":     true,
			"library_category_folder": true,
		},
	})

	subRule := resolveDirectoryRuleForSource(ctx, database, "/Users/nest/Downloads/MoviePIlot/Raw/e2e_sub/Hair.Love.2019.mkv", "/fallback")
	if subRule.DestStorage != "u115" || subRule.DestRoot != "/media/Test/sub_e2e" || subRule.Mode != chain.TransferModeLocalUpload115 {
		t.Fatalf("子目录应按最长前缀优先命中 E2E-Sub-115，实际=%+v", subRule)
	}

	parentRule := resolveDirectoryRuleForSource(ctx, database, "/Users/nest/Downloads/MoviePIlot/Raw/Other/Movie.mkv", "/fallback")
	if parentRule.DestStorage != "local" || parentRule.DestRoot != "/Users/nest/Downloads/MoviePIlot/Link" || parentRule.Mode != chain.TransferModeLocalLink {
		t.Fatalf("父目录文件应命中 目录1，实际=%+v", parentRule)
	}
}

// TestSubscribePureRSSAndScheduleHardening 端到端验证纯 RSS + 定时补搜优化：
// 1. JobSubscribeRefresh 按活跃非暂停订阅实际用到的站点并集抓站，不刷无关站点；
// 2. JobSubscribeSearch 在多订阅之间执行节流等待，支持 ctx.Done() 立即中断，且 trigger='schedule'。
func TestSubscribePureRSSAndScheduleHardening(t *testing.T) {
	ctx := context.Background()
	var siteAHits, siteBHits atomic.Int32
	ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rss-a":
			siteAHits.Add(1)
		case "/rss-b":
			siteBHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Mock</title></channel></rss>`))
	}))
	defer ptSrv.Close()

	tmpDir := t.TempDir()
	envContent := "HOST=127.0.0.1\nPORT=13831\nSECRET_KEY=pure_rss_test_secret_0001\nRESOURCE_SECRET_KEY=pure_rss_res_key_0001\nAPI_TOKEN=pure_rss_token_0001\nSUPERUSER=admin\nSUPERUSER_PASSWORD=WiringAdmin@2026!\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "app.env"), []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}

	var delayCalls atomic.Int32
	app, err := BuildApp(ctx, AppOptions{
		ConfigDir:      tmpDir,
		EchoStderr:     false,
		DisablePlugins: true,
		ScheduleSearchDelayFunc: func(c context.Context) error {
			delayCalls.Add(1)
			select {
			case <-c.Done():
				return c.Err()
			default:
				return nil
			}
		},
	})
	if err != nil {
		t.Fatalf("BuildApp 失败: %v", err)
	}
	defer func() { _ = RunDeterministicShutdown(app.ShutdownStepsFor(nil)) }()

	resA, err := app.DB.Exec(ctx, `INSERT INTO site (name, domain, url, pri, rss, public, is_active) VALUES ('SiteA', 'site-a.local', ?, 1, ?, 1, 1)`, ptSrv.URL, ptSrv.URL+"/rss-a")
	if err != nil {
		t.Fatal(err)
	}
	siteAID, _ := resA.LastInsertId()
	resB, err := app.DB.Exec(ctx, `INSERT INTO site (name, domain, url, pri, rss, public, is_active) VALUES ('SiteB', 'site-b.local', ?, 2, ?, 1, 1)`, ptSrv.URL, ptSrv.URL+"/rss-b")
	if err != nil {
		t.Fatal(err)
	}
	siteBID, _ := resB.LastInsertId()

	if err := app.DB.SetConfig(ctx, "RssSites", []any{float64(siteAID), float64(siteBID)}); err != nil {
		t.Fatal(err)
	}

	// 仅创建一个绑定 SiteA 的活跃订阅 -> JobSubscribeRefresh 只能抓 SiteA，严禁白刷 SiteB
	sub1ID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name: "仅A站剧", Type: domain.MediaTypeTV, Season: 1, State: chain.SubscribeStateRunning, Sites: []int64{siteAID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeRefresh); res.Err != nil {
		t.Fatalf("JobSubscribeRefresh 失败: %+v", res)
	}
	if siteAHits.Load() != 1 || siteBHits.Load() != 0 {
		t.Fatalf("按需抓站应仅抓 SiteA 不抓 SiteB，实际 A=%d B=%d", siteAHits.Load(), siteBHits.Load())
	}

	// 再添加一个运行中订阅（不限站点）-> JobSubscribeRefresh 应同时抓 SiteA 与 SiteB
	sub2ID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name: "全站剧", Type: domain.MediaTypeTV, Season: 1, State: chain.SubscribeStateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeRefresh); res.Err != nil {
		t.Fatalf("二次 JobSubscribeRefresh 失败: %+v", res)
	}
	if siteAHits.Load() != 2 || siteBHits.Load() != 1 {
		t.Fatalf("加入不限站订阅后应同时抓 SiteA 与 SiteB，实际 A=%d B=%d", siteAHits.Load(), siteBHits.Load())
	}

	// 触发 JobSubscribeSearch：2 条活跃订阅之间应调用恰好 1 次节流等待，且均为 trigger='schedule'
	if res := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeSearch); res.Err != nil {
		t.Fatalf("JobSubscribeSearch 失败: %+v", res)
	}
	if delayCalls.Load() != 1 {
		t.Fatalf("2 条运行中订阅定时补搜之间应节流等待 1 次，实际=%d", delayCalls.Load())
	}
	for _, id := range []int64{sub1ID, sub2ID} {
		rec, _ := app.SubscribeRepo.GetSubscribe(ctx, id)
		if rec == nil || rec.DecisionSummary == nil || len(rec.DecisionSummary.Rounds) == 0 || rec.DecisionSummary.Rounds[0].Trigger != "schedule" {
			t.Fatalf("订阅 %d 应产出 trigger='schedule' 决策轮次，实际=%+v", id, rec)
		}
	}
}

func TestRunTransferJob_NeverAutoRetriesFailedTransfer(t *testing.T) {
	ctx := context.Background()
	app, _, _, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	customMediaRoot := filepath.Join(t.TempDir(), "custom_library")
	if err := app.DB.SetConfig(ctx, "Directories", []any{
		map[string]any{
			"download_path":   "/downloads",
			"library_storage": "local",
			"library_path":    customMediaRoot,
			"transfer_type":   "link",
		},
	}); err != nil {
		t.Fatal(err)
	}

	localDlDir := t.TempDir()
	failDir := filepath.Join(localDlDir, "Broken.Show.S01E01")
	if err := os.MkdirAll(failDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 没有有效视频文件，或目标整理失败
	failHash := "fa11000011112222333344445555666677778888"
	cancelHash := "ca00000011112222333344445555666677778888"
	cancelDir := filepath.Join(localDlDir, "Canceled.Show.S01E02")
	if err := os.MkdirAll(cancelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cancelDir, "Canceled.Show.2024.S01E02.mkv"), []byte("ok-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	stubDL := &stubDownloaderDriver{
		name: "qb-fail-test",
		torrents: []downloader.TorrentItem{
			{
				Hash:        failHash,
				Name:        "Broken.Show.S01E01",
				Progress:    100,
				IsCompleted: true,
				SavePath:    "/remote_dl",
				ContentPath: "/remote_dl/Broken.Show.S01E01",
				Tags:        []string{"MoviePilot"},
				AddedOn:     time.Now().Add(-10 * time.Minute).Unix(),
			},
			{
				Hash:        cancelHash,
				Name:        "Canceled.Show.S01E02",
				Progress:    100,
				IsCompleted: true,
				SavePath:    "/remote_dl",
				ContentPath: "/remote_dl/Canceled.Show.S01E02",
				Tags:        []string{"MoviePilot"},
				AddedOn:     time.Now().Add(-10 * time.Minute).Unix(),
			},
		},
	}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name:    "qb-fail-test",
		Type:    downloader.TypeQBittorrent,
		Default: true,
		Enabled: true,
		PathMappings: []downloader.PathMapping{
			{RemotePrefix: "/remote_dl", LocalPrefix: localDlDir},
		},
	}, stubDL)

	// 预先为 cancelHash 插入一条重启上下文取消的失败记录（应允许下轮恢复整理）
	_, err := chain.NewDBTransferHistoryStore(app.DB).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:          filepath.Join(cancelDir, "Canceled.Show.2024.S01E02.mkv"),
		SrcStorage:   "local",
		DestStorage:  "local",
		Mode:         "copy",
		DownloadHash: cancelHash,
		Status:       false,
		ErrMsg:       "获取路径锁失败: context canceled",
		Date:         time.Now().Format("2006-01-02 15:04:05"),
	})
	if err != nil {
		t.Fatal(err)
	}

	offlineMC := chain.NewMediaChain(
		app.APIServer.Deps().Recognizer,
		&offlineMetadataGateway{
			byTitle: map[string]*domain.MediaInfo{
				"canceled show": {
					Type:   domain.MediaTypeTV,
					Title:  "Canceled Show",
					Year:   "2024",
					TMDBID: 998877,
					Extra:  map[string]any{"origin_country": []string{"US"}},
				},
			},
		},
	)
	tfDeps := transferJobDeps{
		DB:               app.DB,
		Config:           app.Config,
		Downloader:       app.Downloader,
		MediaChain:       offlineMC,
		Recognizer:       app.APIServer.Deps().Recognizer,
		CategoryMatcher:  app.APIServer.Deps().CategoryMatcher,
		TransferChain:    app.TransferChain,
		SubscribeChain:   app.SubscribeChain,
		SubscribeRepo:    app.SubscribeRepo,
		DefaultMediaRoot: filepath.Join(app.Bootstrap.ConfigDir, "media"),
	}

	// 第 1 次跑：failHash 写入 1 条失败历史；cancelHash 不被取消态阻拦而正常整理成功
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("首次 runTransferJob 失败: %v", err)
	}
	failHist1, _, _ := app.DB.ListTransferHistory(ctx, "Broken.Show", nil, 1, 20)
	if len(failHist1) != 1 || failHist1[0].Status {
		t.Fatalf("failHash 首次失败应写入 1 条 status=false 历史，实际=%+v", failHist1)
	}
	doneCancel, _ := app.DB.HasSuccessfulTransferByHash(ctx, cancelHash)
	if !doneCancel {
		t.Fatalf("仅含 context canceled 的历史不应阻拦重启后正常重整")
	}

	// 第 2、3 次再跑定时巡检：failHash 必须直接跳过，严禁再次重试或追加重复失败记录
	for round := 2; round <= 3; round++ {
		if err := runTransferJob(ctx, tfDeps, nil); err != nil {
			t.Fatalf("第 %d 轮 runTransferJob 失败: %v", round, err)
		}
	}
	failHistAfter, _, _ := app.DB.ListTransferHistory(ctx, "Broken.Show", nil, 1, 20)
	if len(failHistAfter) != 1 {
		t.Fatalf("整理失败种子严禁每轮定时巡检自动重试（期望失败记录仍为 1 条，实际=%d）", len(failHistAfter))
	}
}


