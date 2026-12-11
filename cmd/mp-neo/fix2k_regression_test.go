package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
)

func TestFix2K_NotificationMetadataAndWaitIdle(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	var (
		mu       sync.Mutex
		sentText []string
	)
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		sentText = append(sentText, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":101}}`))
	}))
	defer mockTG.Close()

	notifRes := authReq(http.MethodPost, "/api/v1/system/setting/Notifications", []map[string]any{
		{
			"name":    "TG-Meta",
			"type":    "telegram",
			"enabled": true,
			"switchs": []string{"订阅", "整理入库"},
			"config": map[string]any{
				"TELEGRAM_TOKEN":        "123:META_TOK",
				"TELEGRAM_CHAT_ID":      "888001",
				"TELEGRAM_API_URL":      mockTG.URL,
				"TELEGRAM_RICH_MESSAGE": false,
			},
		},
	})
	if notifRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 Notifications 失败: %d", notifRes.StatusCode)
	}
	notifRes.Body.Close()

	// 配置整理成功自定义模板验证全部上下文元数据字段渲染（绝不再退化为 "-"）
	tplRes := authReq(http.MethodPost, "/api/v1/system/setting/NotificationTemplates", map[string]any{
		"organizeSuccess": map[string]any{
			"title": "{{ title_year }} 已入库",
			"text":  "分类={{ category }}|评分={{ vote_average }}|规格={{ resource_term }}|大小={{ total_size }}|年份={{ year }}",
		},
		"subscribeAdded": map[string]any{
			"title": "新增订阅 {{ title_year }}",
			"text":  "分类={{ category }}",
		},
	})
	if tplRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 NotificationTemplates 失败: %d", tplRes.StatusCode)
	}
	tplRes.Body.Close()

	waitUntil(t, 2*time.Second, "等待 TG-Meta 渠道上线", func() bool {
		for _, ch := range app.Notifier.Channels() {
			if ch == "tg-meta" {
				return true
			}
		}
		return false
	})

	// 1. 验证 EventSubscribeAdded 兜底补齐 category
	app.Bus.Publish(ctx, domain.EventSubscribeAdded, &chain.SubscribeRecord{
		Name:   "沙丘2",
		Year:   "2024",
		Type:   domain.MediaTypeMovie,
		TMDBID: 693134,
	})

	// 2. 验证 EventTransferComplete 完整渲染 metadata
	rel, _ := domain.NewMediaRelPath("电影/华语电影/沙丘2 (2024)/沙丘2.mkv")
	app.Bus.Publish(ctx, domain.EventTransferComplete, chain.TransferCompleteEventPayload{
		Title:        "沙丘2",
		Year:         "2024",
		VoteAverage:  8.8,
		Category:     "华语电影",
		MediaType:    domain.MediaTypeMovie,
		MediaRelPath: rel,
		FileSize:     2 * 1024 * 1024 * 1024,
		TotalSize:    2 * 1024 * 1024 * 1024,
		ResourceTerm: "2160p WEB-DL H265",
		Image:        "https://img.example/dune2.jpg",
	})

	waitUntil(t, 3*time.Second, "等待 subscribeAdded + organizeSuccess TG 推送到达", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sentText) >= 2
	})

	mu.Lock()
	rawPayload := strings.Join(sentText, "\n")
	mu.Unlock()
	decoded, err := url.QueryUnescape(rawPayload)
	if err != nil {
		decoded = rawPayload
	}
	bodyCheck := rawPayload + "\n" + decoded
	for _, expected := range []string{"沙丘2 (2024)", "分类=华语电影", "评分=8.8", "规格=2160p WEB-DL H265", "大小=2.00 GB", "年份=2024"} {
		if !strings.Contains(bodyCheck, expected) {
			t.Fatalf("organizeSuccess 通知缺少期望字段 %q，实际=%s", expected, bodyCheck)
		}
	}
}

func TestFix2K_RssSitesEmptyScheduleOverrideAndTransferWaitIdle(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	envContent := `HOST=127.0.0.1
PORT=13831
SECRET_KEY=fix2k_sched_secret_0001
RESOURCE_SECRET_KEY=fix2k_sched_res_0001
API_TOKEN=fix2k_sched_token_0001
SUPERUSER=admin
SUPERUSER_PASSWORD=SchedAdmin@2026!
SUBSCRIBE_RSS_INTERVAL=999
`
	if err := os.WriteFile(filepath.Join(tmpDir, "app.env"), []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := BuildApp(ctx, AppOptions{
		ConfigDir:      tmpDir,
		EchoStderr:     false,
		DisablePlugins: true,
	})
	if err != nil {
		t.Fatalf("BuildApp 失败: %v", err)
	}
	defer func() {
		if errs := RunDeterministicShutdown(app.ShutdownStepsFor(nil)); len(errs) > 0 {
			t.Errorf("停机失败: %v", errs)
		}
	}()

	// 1. 验证 SUBSCRIBE_RSS_INTERVAL=999 已真实覆写 JobSubscribeRefresh 调度间隔（不再固化 30m）
	jobs := app.Scheduler.List()
	foundRefresh := false
	for _, jb := range jobs {
		if jb.ID == scheduler.JobSubscribeRefresh {
			foundRefresh = true
			if !strings.Contains(jb.Trigger, "16h39m") && !strings.Contains(jb.Trigger, "999m") {
				t.Fatalf("SUBSCRIBE_RSS_INTERVAL=999 未覆写 JobSubscribeRefresh 触发器，实际=%q", jb.Trigger)
			}
		}
	}
	if !foundRefresh {
		t.Fatalf("未找到内置调度任务 %s", scheduler.JobSubscribeRefresh)
	}

	// 2. 验证 RssSites=[] 时 JobSubscribeRefresh 跳过扫描活跃 RSS 站点，而 IndexerSites 仍可用于搜站
	var rssHits atomic.Int32
	mockSite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rssHits.Add(1)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel></channel></rss>`))
	}))
	defer mockSite.Close()

	res, err := app.DB.Exec(ctx, `
		INSERT INTO site (name, domain, url, rss, pri, public, is_active)
		VALUES ('MockSiteA', 'mocka.local', ?, ?, 1, 1, 1)`,
		mockSite.URL, mockSite.URL+"/rss",
	)
	if err != nil {
		t.Fatal(err)
	}
	siteID, _ := res.LastInsertId()

	if err := app.DB.SetConfig(ctx, "RssSites", []any{}); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.SetConfig(ctx, "IndexerSites", []int64{siteID}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec(ctx, `
		INSERT INTO subscribe (name, year, type, tmdbid, season, total_episode, start_episode, lack_episode, state, date, last_update)
		VALUES ('RSS隔离校验剧', '2026', '电视剧', 930001, 1, 4, 1, 4, 'R', '2026-12-10', '2026-12-10')`,
	); err != nil {
		t.Fatal(err)
	}
	if runRes := app.Scheduler.RunNow(ctx, scheduler.JobSubscribeRefresh); runRes.Err != nil {
		t.Fatalf("RunNow(subscribe_refresh) 失败: %v", runRes.Err)
	}
	if rssHits.Load() != 0 {
		t.Fatalf("RssSites=[] 时 JobSubscribeRefresh 绝不能扫描站点 RSS，实际命中 %d 次", rssHits.Load())
	}

	rssIDs, explicit := loadRssSiteIDsFromDB(ctx, app.DB, nil)
	if !explicit || len(rssIDs) != 0 {
		t.Fatalf("RssSites=[] 应返回 explicit=true, ids=nil，实际 explicit=%v ids=%v", explicit, rssIDs)
	}
	idxIDs := loadIndexerSiteIDsFromDB(ctx, app.DB, nil)
	if len(idxIDs) != 1 || idxIDs[0] != siteID {
		t.Fatalf("IndexerSites 回退期望 [%d]，实际 %v", siteID, idxIDs)
	}

	// 3. 验证 SUBSCRIBE_RSS_INTERVAL="0" 判定为禁用
	if _, _, _, err := app.Config.UpdateEnv(ctx, map[string]any{"SUBSCRIBE_RSS_INTERVAL": "0"}); err != nil {
		t.Fatal(err)
	}
	if !isSubscribeRSSDisabled(ctx, app.Config, app.DB) {
		t.Fatal("SUBSCRIBE_RSS_INTERVAL='0' 时应判定为关闭")
	}

	// 4. 验证 runTransferJob 凭借 EventBus.WaitIdle 在函数返回瞬间即完成异步订阅回消（零 sleep）
	localDlDir := filepath.Join(t.TempDir(), "dl_host")
	epDir := filepath.Join(localDlDir, "WaitIdle.Show.S01E01")
	if err := os.MkdirAll(epDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(epDir, "WaitIdle.Show.2026.S01E01.1080p.WEB-DL.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	mediaRoot := filepath.Join(t.TempDir(), "media")
	_ = app.DB.SetConfig(ctx, "Directories", []any{
		map[string]any{
			"download_path":   "/downloads",
			"library_storage": "local",
			"library_path":    mediaRoot,
			"transfer_type":   "copy",
		},
	})
	subID, err := app.SubscribeRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:            "WaitIdle Show",
		Year:            "2026",
		Type:            domain.MediaTypeTV,
		TMDBID:          930099,
		Season:          1,
		TotalEpisode:    2,
		StartEpisode:    1,
		LackEpisode:     2,
		State:           chain.SubscribeStateRunning,
		MissingEpisodes: map[string][]int{"1": {1, 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	doneHash := "bbbb111122223333444455556666777788889999"
	stubDL := &stubDownloaderDriver{
		name: "qb-waitidle",
		torrents: []downloader.TorrentItem{{
			Hash:        doneHash,
			Name:        "WaitIdle.Show.S01E01",
			Progress:    100,
			IsCompleted: true,
			SavePath:    "/remote_dl",
			ContentPath: "/remote_dl/WaitIdle.Show.S01E01",
			Tags:        []string{"MoviePilot"},
			AddedOn:     time.Now().Add(-time.Minute).Unix(),
		}},
	}
	app.Downloader.RegisterDriver(downloader.InstanceConfig{
		Name:         "qb-waitidle",
		Type:         downloader.TypeQBittorrent,
		Default:      true,
		Enabled:      true,
		PathMappings: []downloader.PathMapping{{RemotePrefix: "/remote_dl", LocalPrefix: localDlDir}},
	}, stubDL)

	offlineMC := chain.NewMediaChain(
		app.APIServer.Deps().Recognizer,
		&offlineMetadataGateway{
			byTitle: map[string]*domain.MediaInfo{
				"waitidle show": {
					Type:   domain.MediaTypeTV,
					Title:  "WaitIdle Show",
					Year:   "2026",
					TMDBID: 930099,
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
		EventBus:         app.Bus,
		DefaultMediaRoot: mediaRoot,
	}
	if err := runTransferJob(ctx, tfDeps, nil); err != nil {
		t.Fatalf("runTransferJob 失败: %v", err)
	}
	// 返回后立即断言订阅已完成第 1 集回消（不依赖任何 sleep 轮询）
	after, err := app.SubscribeRepo.GetSubscribe(ctx, subID)
	if err != nil || after == nil {
		t.Fatalf("读取订阅失败: %v", err)
	}
	if len(after.CompletedEpisodes) != 1 || after.CompletedEpisodes[0] != 1 || after.LackEpisode != 1 {
		t.Fatalf("runTransferJob 返回后订阅状态应立即可见收敛完成，实际 completed=%v lack=%d missing=%v",
			after.CompletedEpisodes, after.LackEpisode, after.MissingEpisodes)
	}
}
