package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
)

// TestDownloaderTorrentTagIsolationAndZeroStrayNotify 验证混用下载器（如 MoviePilot + nesutomediasys）的完整标签隔离闭环：
// 1. 默认仅整理带 TORRENT_TAG（默认 MOVIEPILOT，大小写不敏感）的已完成种子；
// 2. nesutomediasys 标签种子、无标签种子、带「已整理」标签种子、命中全局 TransferExcludeTags 的种子全部跳过，严禁整理且严禁触发通知；
// 3. GET /api/v1/download 默认仅显示带 TORRENT_TAG 的下载中任务，?include_all_tags=true 可查看全部；
// 4. POST /api/v1/download 手动下单自动附带当前 TORRENT_TAG；
// 5. 动态修改 TORRENT_TAG（自定义标签或显式清空）实时热生效。
func TestDownloaderTorrentTagIsolationAndZeroStrayNotify(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	libRoot := filepath.Join(t.TempDir(), "media_lib")
	dlRoot := filepath.Join(t.TempDir(), "dl")

	// 配置全局排除标签（模拟前端设置页保存 TransferExcludeTags）
	if err := app.DB.SetConfig(ctx, "TransferExcludeTags", []string{"保种", "keep"}); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.SetConfig(ctx, "Directories", []map[string]any{
		{"library_storage": "local", "library_path": libRoot, "transfer_type": "copy", "library_category_folder": false},
	}); err != nil {
		t.Fatal(err)
	}

	makeVideo := func(dirName, fileName string) {
		p := filepath.Join(dlRoot, dirName)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, fileName), []byte("video-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeVideo("MP_Owned", "Inception.2010.1080p.BluRay.x264-GROUP.mkv")
	makeVideo("Nesuto_External", "Interstellar.2014.1080p.BluRay.x264-GROUP.mkv")
	makeVideo("Manual_Untagged", "Tenet.2020.1080p.BluRay.x264-GROUP.mkv")
	makeVideo("MP_AlreadyDone", "Dunkirk.2017.1080p.BluRay.x264-GROUP.mkv")
	makeVideo("MP_ExcludedSeed", "Memento.2000.1080p.BluRay.x264-GROUP.mkv")
	makeVideo("CustomTag_Item", "Prestige.2006.1080p.BluRay.x264-GROUP.mkv")

	// 捕获所有整理完成/失败广播事件，确保外部种子 0 通知
	var (
		evMu          sync.Mutex
		completeEvs   []chain.TransferCompleteEventPayload
		failedEvCount int
	)
	unsubDone := app.Bus.Subscribe(domain.EventTransferComplete, func(_ context.Context, ev domain.Event) {
		if p, ok := ev.Payload.(chain.TransferCompleteEventPayload); ok {
			evMu.Lock()
			completeEvs = append(completeEvs, p)
			evMu.Unlock()
		}
	})
	defer unsubDone()
	unsubFail := app.Bus.Subscribe(domain.EventTransferFailed, func(_ context.Context, _ domain.Event) {
		evMu.Lock()
		failedEvCount++
		evMu.Unlock()
	})
	defer unsubFail()

	stubDL := &stubDownloaderDriver{
		name: "qb-mixed",
		torrents: []downloader.TorrentItem{
			// 1. 本系统合法待整理（大小写兼容 MoviePilot == MOVIEPILOT）
			{Hash: "1111000000000000000000000000000000000001", Name: "MP_Owned", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/MP_Owned", Tags: []string{"MoviePilot"}},
			// 2. nesutomediasys 混用外部种子（无 MOVIEPILOT）-> 必须跳过，0 整理 0 通知
			{Hash: "1111000000000000000000000000000000000002", Name: "Nesuto_External", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/Nesuto_External", Tags: []string{"nesutomediasys"}},
			// 3. 无标签手动下载种子 -> 必须跳过，0 整理 0 通知
			{Hash: "1111000000000000000000000000000000000003", Name: "Manual_Untagged", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/Manual_Untagged"},
			// 4. 已带「已整理」标签 -> 必须跳过，0 整理 0 通知
			{Hash: "1111000000000000000000000000000000000004", Name: "MP_AlreadyDone", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/MP_AlreadyDone", Tags: []string{"MOVIEPILOT", "已整理"}},
			// 5. 带全局排除标签「保种」-> 必须跳过，0 整理 0 通知
			{Hash: "1111000000000000000000000000000000000005", Name: "MP_ExcludedSeed", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/MP_ExcludedSeed", Tags: []string{"MOVIEPILOT", "保种"}},
			// 6. 下载中任务：1 个本系统 + 1 个 nesutomediasys（测试 GET /api/v1/download 隔离）
			{Hash: "1111000000000000000000000000000000000006", Name: "MP_Downloading", Progress: 45, IsCompleted: false, State: "downloading", Tags: []string{"MOVIEPILOT"}},
			{Hash: "1111000000000000000000000000000000000007", Name: "Nesuto_Downloading", Progress: 60, IsCompleted: false, State: "downloading", Tags: []string{"nesutomediasys"}},
			// 7. 自定义标签种子（用于后续切换 TORRENT_TAG="MP-Custom" 验证）
			{Hash: "1111000000000000000000000000000000000008", Name: "CustomTag_Item", Progress: 100, IsCompleted: true, SavePath: "/dl", ContentPath: "/dl/CustomTag_Item", Tags: []string{"MP-Custom"}},
		},
	}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name: "qb-mixed", Type: downloader.TypeQBittorrent, Default: true, Enabled: true,
		PathMappings: []downloader.PathMapping{{RemotePrefix: "/dl", LocalPrefix: dlRoot}},
	}, stubDL)

	gw := &offlineMetadataGateway{
		byTitle: map[string]*domain.MediaInfo{
			"inception":    {Type: domain.MediaTypeMovie, Title: "盗梦空间", Year: "2010", TMDBID: 27205},
			"interstellar": {Type: domain.MediaTypeMovie, Title: "星际穿越", Year: "2014", TMDBID: 157336},
			"tenet":        {Type: domain.MediaTypeMovie, Title: "信条", Year: "2020", TMDBID: 577922},
			"dunkirk":      {Type: domain.MediaTypeMovie, Title: "敦刻尔克", Year: "2017", TMDBID: 374720},
			"memento":      {Type: domain.MediaTypeMovie, Title: "记忆碎片", Year: "2000", TMDBID: 77},
			"prestige":     {Type: domain.MediaTypeMovie, Title: "致命魔术", Year: "2006", TMDBID: 1124},
		},
	}
	mc := chain.NewMediaChain(app.APIServer.Deps().Recognizer, gw)

	tfDeps := transferJobDeps{
		DB: app.DB, Config: app.Config, Downloader: app.Downloader,
		MediaChain: mc, Recognizer: app.APIServer.Deps().Recognizer,
		CategoryMatcher: app.APIServer.Deps().CategoryMatcher,
		TransferChain:   app.TransferChain, SubscribeChain: app.SubscribeChain,
		SubscribeRepo: app.SubscribeRepo, EventBus: app.Bus, DefaultMediaRoot: libRoot,
	}

	// Step 1: 默认模式执行自动整理 -> 仅整理 MP_Owned（1 条），nesutomediasys/无标签/已整理/保种 0 整理 0 通知
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("runTransferJob 失败: %v", err)
	}
	hists, total, err := app.DB.ListTransferHistory(ctx, "", nil, 1, 20)
	if err != nil || total != 1 || len(hists) != 1 {
		t.Fatalf("默认 MOVIEPILOT 隔离下应仅整理 1 条 MP_Owned，实际 total=%d hists=%+v err=%v", total, hists, err)
	}
	if hists[0].DownloadHash != "1111000000000000000000000000000000000001" {
		t.Fatalf("误整理了非 MOVIEPILOT 种子: %+v", hists[0])
	}
	evMu.Lock()
	gotComplete := len(completeEvs)
	gotFail := failedEvCount
	evMu.Unlock()
	if gotComplete != 1 || gotFail != 0 {
		t.Fatalf("仅应广播 1 条本系统整理完成通知（外部种子 0 通知），实际 complete=%d failed=%d", gotComplete, gotFail)
	}

	// Step 2: 验证 GET /api/v1/download 默认按 TORRENT_TAG 隐藏 nesutomediasys 任务，?include_all_tags=true 显示全部
	respDef := authReq(http.MethodGet, "/api/v1/download", nil)
	var defList []map[string]any
	_ = json.NewDecoder(respDef.Body).Decode(&defList)
	_ = respDef.Body.Close()
	if len(defList) != 1 || defList[0]["name"] != "MP_Downloading" {
		t.Fatalf("GET /api/v1/download 默认应仅展示带 TORRENT_TAG 的 MP_Downloading，实际=%+v", defList)
	}
	respAll := authReq(http.MethodGet, "/api/v1/download?include_all_tags=true", nil)
	var allList []map[string]any
	_ = json.NewDecoder(respAll.Body).Decode(&allList)
	_ = respAll.Body.Close()
	if len(allList) != 2 {
		t.Fatalf("GET /api/v1/download?include_all_tags=true 应返回全部 2 个下载中任务，实际=%d", len(allList))
	}

	// Step 3: 验证手动下单 POST /api/v1/download 自动附带默认 TORRENT_TAG（MOVIEPILOT）
	respAdd := authReq(http.MethodPost, "/api/v1/download", map[string]any{
		"magnet": "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
		"title":  "ManualTest",
	})
	_ = respAdd.Body.Close()
	stubDL.mu.Lock()
	if len(stubDL.addedOpts) == 0 || !downloader.HasAllTags(stubDL.addedOpts[len(stubDL.addedOpts)-1].Tags, []string{"MOVIEPILOT"}) {
		stubDL.mu.Unlock()
		t.Fatalf("手动下单未自动打上默认 TORRENT_TAG=MOVIEPILOT: addedOpts=%+v", stubDL.addedOpts)
	}
	stubDL.mu.Unlock()

	// Step 4: 通过 /api/v1/system/env 动态切换 TORRENT_TAG="MP-Custom" -> 热更新生效，仅整理 CustomTag_Item 且新下单打 MP-Custom
	respEnv := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"TORRENT_TAG": "MP-Custom",
	})
	_ = respEnv.Body.Close()
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_ = app.Bus.WaitIdle(waitCtx)
	cancel()
	if reqTags := app.Downloader.RequiredTags(); len(reqTags) != 1 || !strings.EqualFold(reqTags[0], "MP-Custom") {
		t.Fatalf("修改 TORRENT_TAG 后未热更新 MultiManager.RequiredTags: got=%v", reqTags)
	}

	respAdd2 := authReq(http.MethodPost, "/api/v1/download", map[string]any{
		"magnet": "magnet:?xt=urn:btih:fedcba9876543210fedcba9876543210fedcba98",
		"title":  "CustomTagAddTest",
	})
	_ = respAdd2.Body.Close()
	stubDL.mu.Lock()
	lastTags := stubDL.addedOpts[len(stubDL.addedOpts)-1].Tags
	stubDL.mu.Unlock()
	if !downloader.HasAllTags(lastTags, []string{"MP-Custom"}) {
		t.Fatalf("切换 TORRENT_TAG 后手动下单应打 MP-Custom，实际=%v", lastTags)
	}

	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("切换标签后 runTransferJob 失败: %v", err)
	}
	_, total2, err := app.DB.ListTransferHistory(ctx, "", nil, 1, 20)
	if err != nil || total2 != 2 {
		t.Fatalf("切换 TORRENT_TAG=MP-Custom 后应新增整理 1 条 CustomTag_Item（累计 2 条），实际 total=%d err=%v", total2, err)
	}

	// Step 5: 显式清空 TORRENT_TAG="" -> 关闭标签隔离后可接管剩余未整理种子（仍跳过「已整理」与全局排除标签「保种」）
	respClear := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"TORRENT_TAG": "",
	})
	_ = respClear.Body.Close()
	waitCtx2, cancel2 := context.WithTimeout(ctx, 3*time.Second)
	_ = app.Bus.WaitIdle(waitCtx2)
	cancel2()
	if reqTags := app.Downloader.RequiredTags(); len(reqTags) != 0 {
		t.Fatalf("显式清空 TORRENT_TAG 后应关闭必需标签过滤，实际=%v", reqTags)
	}
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("清空标签后 runTransferJob 失败: %v", err)
	}
	_, total3, err := app.DB.ListTransferHistory(ctx, "", nil, 1, 20)
	// 应新增 Nesuto_External + Manual_Untagged（累计 4 条），仍跳过 MP_AlreadyDone（「已整理」）与 MP_ExcludedSeed（「保种」）
	if err != nil || total3 != 4 {
		t.Fatalf("清空 TORRENT_TAG 后应放行无标签/外部种子但仍拦截「已整理」与「保种」（累计 4 条），实际 total=%d err=%v", total3, err)
	}
}
