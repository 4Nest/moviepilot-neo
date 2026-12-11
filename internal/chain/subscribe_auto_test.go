package chain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type staticSiteRepo struct {
	sites []indexer.RuntimeSiteConfig
}

func (r *staticSiteRepo) ListActiveSites(_ context.Context) ([]indexer.RuntimeSiteConfig, error) {
	return r.sites, nil
}
func (r *staticSiteRepo) UpdateSiteCredentials(_ context.Context, _ int64, _, _ string) error { return nil }
func (r *staticSiteRepo) SaveSiteUserData(_ context.Context, _ *indexer.SiteUserData) error   { return nil }

type captureDownloaderDriver struct {
	name string
	mu   sync.Mutex
	opts []downloader.AddOptions
}

func (d *captureDownloaderDriver) Name() string                                          { return d.name }
func (d *captureDownloaderDriver) Type() string                                          { return downloader.TypeQBittorrent }
func (d *captureDownloaderDriver) Ping(_ context.Context) (string, error)                { return "v4.6", nil }
func (d *captureDownloaderDriver) ListTorrents(_ context.Context, _ downloader.ListFilter) ([]downloader.TorrentItem, error) {
	return nil, nil
}
func (d *captureDownloaderDriver) AddTorrent(_ context.Context, opts downloader.AddOptions) (*downloader.AddResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.opts = append(d.opts, opts)
	h, _ := downloader.ExtractInfoHash(opts.TorrentBytes, firstNonEmptyStr(opts.Magnet, opts.URL))
	if h == "" {
		h = "capturedhash0000000000000000000000000001"
	}
	return &downloader.AddResult{Hash: h, Name: opts.FileName}, nil
}
func (d *captureDownloaderDriver) StartTorrents(_ context.Context, _ []string) error { return nil }
func (d *captureDownloaderDriver) StopTorrents(_ context.Context, _ []string) error  { return nil }
func (d *captureDownloaderDriver) RemoveTorrents(_ context.Context, _ []string, _ bool) (*downloader.DeleteResult, error) {
	return &downloader.DeleteResult{}, nil
}
func (d *captureDownloaderDriver) SetTorrentTags(_ context.Context, _ []string, _ []string, _ bool) error {
	return nil
}
func (d *captureDownloaderDriver) SetTorrentCategory(_ context.Context, _ []string, _ string) error {
	return nil
}
func (d *captureDownloaderDriver) SetSpeedLimit(_ context.Context, _ downloader.SpeedLimit) error {
	return nil
}
func (d *captureDownloaderDriver) GetTransferStats(_ context.Context) (*downloader.TransferStats, error) {
	return &downloader.TransferStats{}, nil
}
func (d *captureDownloaderDriver) GetTorrentFiles(_ context.Context, _ string) ([]downloader.TorrentFile, error) {
	return nil, nil
}
func (d *captureDownloaderDriver) SetWantedFiles(_ context.Context, _ string, _ []int, _ []int) error {
	return nil
}
func (d *captureDownloaderDriver) Reannounce(_ context.Context, _ []string) error {
	return nil
}

type detailMetadataGW struct {
	mockMetadataGW
	details map[string]*domain.MediaInfo
}

func (g *detailMetadataGW) GetMediaDetail(_ context.Context, _ string, id string, _ domain.MediaType) (*domain.MediaInfo, error) {
	if g.details != nil {
		if m, ok := g.details[id]; ok {
			cp := *m
			return &cp, nil
		}
	}
	return nil, nil
}

func TestSubscribeNewStateTransitionAndIdempotentNewSub(t *testing.T) {
	now := time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)
	repo := newMockSubRepo()
	disp := &mockDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Filter:     &mockScoringFilter{},
		NowFunc:    func() time.Time { return now },
	})

	// 1. 新建订阅未显式传 State 时默认落库为 'N'（新建态）
	subID, err := sc.AddSubscribe(context.Background(), &SubscribeRecord{
		Name:         "信号",
		Year:         "2016",
		Type:         domain.MediaTypeTV,
		TMDBID:       64840,
		Season:       2,
		TotalEpisode: 8,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatalf("新建订阅失败: %v", err)
	}
	created, _ := repo.GetSubscribe(context.Background(), subID)
	if created == nil || created.State != SubscribeStateNew {
		t.Fatalf("新建订阅初始状态应为 'N'，实际: %+v", created)
	}

	// 2. 异步 immediate 首搜命中并推送下载后，状态自动推进为 'R'
	s2, e1 := 2, 1
	round1, err := sc.ExecuteSubscribeSearch(context.Background(), subID, "immediate", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{Title: "Signal.S02E01.2160p.NF.WEB-DL-Test", InfoHash: "sig_s2e1"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &e1, ResourcePix: "2160p", ResourceType: "WEB-DL"},
		},
	})
	if err != nil || round1.SelectedCount != 1 {
		t.Fatalf("immediate 首搜应命中 1 条，实际 round=%+v err=%v", round1, err)
	}
	after1, _ := repo.GetSubscribe(context.Background(), subID)
	if after1.State != SubscribeStateRunning {
		t.Fatalf("首搜完成后状态应从 'N' 推进为 'R'，实际: %q", after1.State)
	}

	// 3. 随后 5 分钟定时 new_sub 任务再次扫到时必须幂等跳过，不得重复搜索
	round2, err := sc.ExecuteSubscribeSearch(context.Background(), subID, "new_sub", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{Title: "Signal.S02E02.2160p.NF.WEB-DL-Test", InfoHash: "sig_s2e2"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &s2, ResourcePix: "2160p", ResourceType: "WEB-DL"},
		},
	})
	if err != nil || round2.SelectedCount != 0 || round2.DormantReason == "" {
		t.Fatalf("状态已为 'R' 时 new_sub 必须幂等跳过，实际 round=%+v err=%v", round2, err)
	}

	// 4. 模拟进程重启漏掉 immediate：新建停留在 'N' 的订阅由 new_sub 定时兜底搜完下单并推进 'R'
	subID2, err := sc.AddSubscribe(context.Background(), &SubscribeRecord{
		Name:   "星际穿越",
		Year:   "2014",
		Type:   domain.MediaTypeMovie,
		TMDBID: 157336,
	}, true, false)
	if err != nil {
		t.Fatalf("新建电影订阅失败: %v", err)
	}
	roundMovie, err := sc.ExecuteSubscribeSearch(context.Background(), subID2, "new_sub", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{Title: "Interstellar.2014.2160p.UHD.BluRay.REMUX", InfoHash: "movie_interstellar"},
			Parsed:  &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "REMUX"},
		},
	})
	if err != nil || roundMovie.SelectedCount != 1 {
		t.Fatalf("电影订阅 new_sub 兜底首搜应命中 1 条，实际 round=%+v err=%v", roundMovie, err)
	}
	afterMovie, _ := repo.GetSubscribe(context.Background(), subID2)
	if afterMovie.State != SubscribeStateRunning {
		t.Fatalf("电影订阅首搜完成后状态应变为 'R'，实际: %q", afterMovie.State)
	}

	// 5. 暂停态订阅必须跳过非手动搜索
	pausedID, _ := sc.AddSubscribe(context.Background(), &SubscribeRecord{
		Name:  "已暂停影片",
		Type:  domain.MediaTypeMovie,
		State: SubscribeStatePaused,
	}, true, false)
	roundPaused, err := sc.ExecuteSubscribeSearch(context.Background(), pausedID, "immediate", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{Title: "Paused.Movie.2026.1080p", InfoHash: "paused_hash"}},
	})
	if err != nil || roundPaused.SelectedCount != 0 {
		t.Fatalf("暂停态订阅不应执行自动下载，实际: %+v", roundPaused)
	}
}

func TestSubscribeFiltersSeasonReleaseGroupExcludeAndDBPersistence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sub_filter.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	defer database.Close()

	repo := NewDBSubscribeRepository(database)
	disp := &mockDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Filter:     &mockScoringFilter{},
	})

	// 1. 验证 DBSubscribeRepository 完整存取 ReleaseGroup / EpisodeOffset / TargetStorage
	subID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:          "信号",
		Year:          "2016",
		Type:          domain.MediaTypeTV,
		TMDBID:        64840,
		Season:        2,
		TotalEpisode:  8,
		StartEpisode:  1,
		ReleaseGroup:  "BiVerse",
		Exclude:       "HDCAM|韩版",
		Resolution:    "2160p|1080p",
		EpisodeOffset: "EP+0",
		TargetStorage: "u115",
	}, true, false)
	if err != nil {
		t.Fatalf("创建订阅失败: %v", err)
	}
	loaded, err := repo.GetSubscribe(ctx, subID)
	if err != nil || loaded == nil {
		t.Fatalf("读取订阅失败: %v", err)
	}
	if loaded.ReleaseGroup != "BiVerse" || loaded.EpisodeOffset != "EP+0" || loaded.TargetStorage != "u115" {
		t.Fatalf("DBSubscribeRepository 漏读 note 扩展字段: rg=%q eo=%q ts=%q", loaded.ReleaseGroup, loaded.EpisodeOffset, loaded.TargetStorage)
	}

	// 2. 验证季号防串季 + 排除词 + 制作组 + 分辨率精确过滤并写入决策追踪卡
	s1, s2, e1 := 1, 2, 1
	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
		{
			// 串季：S01 不能进入 S02
			Torrent: domain.TorrentInfo{Title: "Signal.S01E01.2160p.WEB-DL-BiVerse", InfoHash: "wrong_season"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1, ResourcePix: "2160p", ResourceType: "WEB-DL", ResourceTeam: "BiVerse"},
		},
		{
			// 无季号老种（默认视为 S01）：不能进入 S02
			Torrent: domain.TorrentInfo{Title: "Signal.2016.2160p.BluRay-BiVerse", InfoHash: "unmarked_season"},
			Parsed:  &domain.ParsedMedia{BeginEpisode: &e1, ResourcePix: "2160p", ResourceType: "BluRay", ResourceTeam: "BiVerse"},
		},
		{
			// 命中排除词
			Torrent: domain.TorrentInfo{Title: "Signal.S02E01.1080p.韩版.WEB-DL-BiVerse", InfoHash: "excluded_kr"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &e1, ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "BiVerse"},
		},
		{
			// 制作组不匹配
			Torrent: domain.TorrentInfo{Title: "Signal.S02E01.2160p.WEB-DL-OtherTeam", InfoHash: "wrong_group"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &e1, ResourcePix: "2160p", ResourceType: "WEB-DL", ResourceTeam: "OtherTeam"},
		},
		{
			// 分辨率不匹配
			Torrent: domain.TorrentInfo{Title: "Signal.S02E01.720p.WEB-DL-BiVerse", InfoHash: "wrong_res"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &e1, ResourcePix: "720p", ResourceType: "WEB-DL", ResourceTeam: "BiVerse"},
		},
		{
			// 精准命中
			Torrent: domain.TorrentInfo{Title: "Signal.S02E01.2160p.NF.WEB-DL.H265-BiVerse@ADWeb", InfoHash: "perfect_match"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &e1, ResourcePix: "2160p", ResourceType: "WEB-DL", ReleaseGroupSource: "BiVerse@ADWeb", ResourceTeam: "ADWeb"},
		},
	})
	if err != nil {
		t.Fatalf("执行订阅过滤测试失败: %v", err)
	}
	if round.SelectedCount != 1 || round.RejectedL1Count != 5 {
		t.Fatalf("期望精准选中 1 条、过滤 5 条，实际: %+v", round)
	}
	if len(disp.dispatched) != 1 || disp.dispatched[0].InfoHash != "perfect_match" {
		t.Fatalf("应仅推送 perfect_match，实际推送: %+v", disp.dispatched)
	}

	// 3. 验证清空 ReleaseGroup 保存后不会复活旧值
	loaded2, _ := repo.GetSubscribe(ctx, subID)
	loaded2.ReleaseGroup = ""
	if err := repo.SaveSubscribe(ctx, loaded2); err != nil {
		t.Fatalf("保存清空 ReleaseGroup 失败: %v", err)
	}
	loaded3, _ := repo.GetSubscribe(ctx, subID)
	if loaded3.ReleaseGroup != "" {
		t.Fatalf("清空 ReleaseGroup 后不应复活，实际: %q", loaded3.ReleaseGroup)
	}
}

func TestSubscribeBestVersionNotLockedByAutoBackfill(t *testing.T) {
	now := time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC)
	repo := newMockSubRepo()
	disp := &mockDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Filter:     &mockScoringFilter{},
		NowFunc:    func() time.Time { return now },
	})

	subID, _ := sc.AddSubscribe(context.Background(), &SubscribeRecord{
		Name:              "洗版剧",
		Type:              domain.MediaTypeTV,
		Season:            1,
		TotalEpisode:      2,
		StartEpisode:      1,
		BestVersion:       true,
		BackfillOnFirstDL: true,
		UpgradeMinDelta:   10,
	}, true, false)

	s1, e1 := 1, 1
	// 首轮下载 1080p WEB-DL-GroupA，触发自动回填 Resolution=1080p / Quality=WEB-DL / Include=GroupA
	r1, _ := sc.ExecuteSubscribeSearch(context.Background(), subID, "immediate", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{Title: "WashShow.S01E01.1080p.WEB-DL-GroupA", InfoHash: "hash_1080"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1, ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "GroupA"},
		},
	})
	if r1.SelectedCount != 1 {
		t.Fatalf("首轮应下载 1080p 源，实际: %+v", r1)
	}

	// 下一轮更高档 2160p REMUX-GroupB 出现：开启洗版时不得被自动回填的 1080p/WEB-DL/GroupA 锁死！
	r2, _ := sc.ExecuteSubscribeSearch(context.Background(), subID, "rss", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{Title: "WashShow.S01E01.2160p.UHD.BluRay.REMUX-GroupB", InfoHash: "hash_remux"},
			Parsed:  &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1, ResourcePix: "2160p", ResourceType: "REMUX", ResourceTeam: "GroupB"},
		},
	})
	if r2.SelectedCount != 1 {
		t.Fatalf("洗版模式不应被自动回填低规格锁死，应升级 2160p REMUX，实际: %+v", r2)
	}
}

func TestSiteChainFetchRSSFeedsAndSubscribeSiteSeasonFiltering(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/site1/rss":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>SiteOne</title>
  <item>
    <title>Signal.S01E01.1080p.WEB-DL</title>
    <description>信号 第一季</description>
    <enclosure url="https://site1.local/dl?id=1" length="1000000" type="application/x-bittorrent" />
  </item>
  <item>
    <title>Signal.S02E01.2160p.NF.WEB-DL.H265-BiVerse</title>
    <description>信号 第二季 第01集</description>
    <enclosure url="https://site1.local/dl?id=2" length="2000000" type="application/x-bittorrent" />
  </item>
</channel></rss>`))
		case "/site2/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><body>attendance page</body></html>`))
		}
	}))
	defer srv.Close()

	reg, err := indexer.NewBundleRegistry("")
	if err != nil {
		t.Fatalf("加载站点 registry 失败: %v", err)
	}
	siteRepo := &staticSiteRepo{
		sites: []indexer.RuntimeSiteConfig{
			{ID: 10, Name: "SiteOne", Domain: "site1.local", URL: srv.URL, RSS: srv.URL + "/site1/rss", Public: true, IsActive: true},
			{ID: 20, Name: "SiteBrokenHTML", Domain: "site2.local", URL: srv.URL, RSS: srv.URL + "/site2/html", Public: true, IsActive: true},
			{ID: 30, Name: "PrivateUnauthSite", Domain: "priv.local", URL: srv.URL, RSS: srv.URL + "/site1/rss", Public: false, IsActive: true},
		},
	}
	siteChain := NewSiteChain(reg, nil, nil, nil, siteRepo)
	siteChain.SetHTTPClient(srv.Client())

	torrents, err := siteChain.FetchRSSFeeds(ctx, nil, 2)
	if err != nil {
		t.Fatalf("FetchRSSFeeds 不应因单站 HTML 错页失败: %v", err)
	}
	if len(torrents) != 2 {
		t.Fatalf("应从正常站拉回 2 条 RSS，实际 %d", len(torrents))
	}

	subRepo := newMockSubRepo()
	disp := &mockDispatcher{}
	lex := metainfo.NewEngine(metainfo.ParseOptions{})
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       subRepo,
		Dispatcher: disp,
		Recognizer: lex,
		Filter:     &mockScoringFilter{},
	})

	// 订阅 A：允许站点 10，要 S02 -> 应精准命中 S02E01，跳过 S01E01
	subA, _ := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "信号",
		Type:         domain.MediaTypeTV,
		Season:       2,
		TotalEpisode: 8,
		StartEpisode: 1,
		Sites:        []int64{10},
	}, true, false)

	// 订阅 B：限定站点 99（不在站点 10 白名单内）-> 不应命中
	subB, _ := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "信号",
		Type:         domain.MediaTypeTV,
		Season:       2,
		TotalEpisode: 8,
		StartEpisode: 1,
		Sites:        []int64{99},
	}, true, false)

	matched, err := sc.ProcessRSSBatch(ctx, torrents)
	if err != nil || matched != 1 {
		t.Fatalf("RSS 匹配应仅命中订阅 A 的 S02E01 共 1 条，实际 matched=%d err=%v", matched, err)
	}
	recA, _ := subRepo.GetSubscribe(ctx, subA)
	recB, _ := subRepo.GetSubscribe(ctx, subB)
	if recA.State != SubscribeStateRunning {
		t.Fatalf("订阅 A 经 RSS 首命后状态应推进为 'R'，实际: %q", recA.State)
	}
	if recB.State != SubscribeStateNew {
		t.Fatalf("站点白名单外的订阅 B 不应被 RSS 触发，实际 state=%q", recB.State)
	}
	// 同批 RSS 再次投喂必须严格去重为 0
	matched2, _ := sc.ProcessRSSBatch(ctx, torrents)
	if matched2 != 0 {
		t.Fatalf("重复 RSS 指纹应去重返回 0，实际 %d", matched2)
	}
}

func TestDownloaderDispatcherPreFetchTorrentAndHistoryPersistence(t *testing.T) {
	ctx := context.Background()
	validTorrent := []byte("d8:announce25:http://tracker.local/ann4:infod6:lengthi12345e4:name16:Signal.S02E01.ts12:piece lengthi16384e6:pieces20:12345678901234567890ee")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download.php":
			if r.Header.Get("Cookie") != "c_secure_uid=secret" {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html>login required</html>"))
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(validTorrent)
		case "/magnet-redir":
			w.Header().Set("Location", "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
			w.WriteHeader(http.StatusFound)
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "dl_dispatch.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("打开测试 DB 失败: %v", err)
	}
	defer database.Close()

	mgr := downloader.NewMultiManager(nil)
	drv := &captureDownloaderDriver{name: "qb-main"}
	mgr.RegisterDriver(downloader.InstanceConfig{Name: "qb-main", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, drv)

	adapter := NewDownloaderDispatcherAdapter(mgr).WithHistoryDB(database)

	sub := &SubscribeRecord{
		ID:       3,
		Name:     "信号",
		Year:     "2016",
		Type:     domain.MediaTypeTV,
		TMDBID:   64840,
		Season:   2,
		Poster:   "https://img.local/p.jpg",
		SavePath: "/downloads/tv",
		Username: "admin",
	}

	// 1. 携带有效 Cookie 预拉私有站 .torrent 字节并写入 downloadhistory
	hash, err := adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		Title:      "Signal.S02E01.2160p.NF.WEB-DL-BiVerse",
		SiteName:   "MockPT",
		SiteCookie: "c_secure_uid=secret",
		Enclosure:  srv.URL + "/download.php",
	}, "default")
	if err != nil || hash == "" {
		t.Fatalf("带 Cookie 预拉 .torrent 推送失败: hash=%q err=%v", hash, err)
	}
	if len(drv.opts) != 1 || len(drv.opts[0].TorrentBytes) != len(validTorrent) {
		t.Fatalf("下载器应收到预拉后的真实 .torrent 字节而非裸 URL: %+v", drv.opts)
	}
	histMap, err := database.GetDownloadHistoryByHashes(ctx, []string{hash})
	if err != nil || histMap[hash].TMDBID != 64840 || histMap[hash].Seasons != "S02" || histMap[hash].Channel != "Subscribe" {
		t.Fatalf("订阅下单后未正确写入 downloadhistory: %+v err=%v", histMap, err)
	}

	// 2. 私有站错误 Cookie 拉回 HTML 时必须报错拦截，绝不把 HTML 推给下载器
	if _, err := adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		Title:      "BadCookie",
		SiteCookie: "c_secure_uid=expired",
		Enclosure:  srv.URL + "/download.php",
	}, "default"); err == nil {
		t.Fatal("私有站返回 HTML 登录页时应报错拒绝")
	}

	// 3. 302 跳转 magnet: 链接时自动转为 opts.Magnet 推送
	mHash, err := adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		Title:     "MagnetRedir",
		Enclosure: srv.URL + "/magnet-redir",
	}, "default")
	if err != nil || mHash != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("302 magnet 跳转处理异常: hash=%q err=%v", mHash, err)
	}
	if len(drv.opts) != 2 || !strings.HasPrefix(drv.opts[1].Magnet, "magnet:?") {
		t.Fatalf("应转换为 Magnet 推送: %+v", drv.opts)
	}
}

func TestDownloaderDispatcherRespectsDefaultAndBTDefaultRouting(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "dl_routing.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("打开测试 DB 失败: %v", err)
	}
	defer database.Close()

	// 写入 1 个私有 PT 站（观众）和 1 个公开 BT 站（蜜柑）
	_, err = database.Exec(ctx, `
		INSERT INTO site (id, name, domain, url, public, is_active, downloader)
		VALUES (3, '观众', 'audiences.me', 'https://audiences.me', 0, 1, ''),
		       (9, '蜜柑', 'mikanani.me', 'https://mikanani.me', 1, 1, '')`)
	if err != nil {
		t.Fatalf("写入测试站点失败: %v", err)
	}

	mgr := downloader.NewMultiManager(nil)
	btDrv := &captureDownloaderDriver{name: "BT"}
	mainDrv := &captureDownloaderDriver{name: "Main"}
	// 故意先注册字母序排前的 BT (default=false, bt_default=true)，再注册 Main (default=true)
	mgr.RegisterDriver(downloader.InstanceConfig{
		Name:       "BT",
		Type:       downloader.TypeQBittorrent,
		Default:    false,
		BTDefault:  true,
		BTSavePath: "/media/Raw/AnimeBT",
		Enabled:    true,
	}, btDrv)
	mgr.RegisterDriver(downloader.InstanceConfig{
		Name:    "Main",
		Type:    downloader.TypeQBittorrent,
		Default: true,
		Enabled: true,
	}, mainDrv)

	adapter := NewDownloaderDispatcherAdapter(mgr).WithHistoryDB(database)
	sub := &SubscribeRecord{
		ID:       528,
		Name:     "灵境行者",
		Year:     "2026",
		Type:     domain.MediaTypeTV,
		TMDBID:   280001,
		Season:   1,
		Username: "admin",
	}

	// 1. 私有 PT 站《观众》未指定下载器 -> 必须投递到 default=true 的 Main（绝不误投到字母序首个 BT）
	h1, err := adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		SiteID:     3,
		SiteName:   "观众",
		SiteDomain: "audiences.me",
		Title:      "LingJing.S01E01.2160p",
		Enclosure:  "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
	}, "default")
	if err != nil || h1 == "" {
		t.Fatalf("PT 订阅投递失败: hash=%q err=%v", h1, err)
	}
	if len(mainDrv.opts) != 1 || len(btDrv.opts) != 0 {
		t.Fatalf("私有 PT 站必须投递到 Main，实际 Main=%d BT=%d", len(mainDrv.opts), len(btDrv.opts))
	}
	if mainDrv.opts[0].SavePath != "" {
		t.Fatalf("私有 PT 站不应套用 BT 保存路径，实际=%q", mainDrv.opts[0].SavePath)
	}

	// 2. 公开 BT 站《蜜柑》未指定下载器 -> 必须投递到 bt_default=true 的 BT 且自动使用 bt_save_path
	h2, err := adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		SiteID:     9,
		SiteName:   "蜜柑",
		SiteDomain: "mikanani.me",
		Title:      "[ANi] Demo - 01 [1080P]",
		Enclosure:  "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
	}, "default")
	if err != nil || h2 == "" {
		t.Fatalf("公开 BT 订阅投递失败: hash=%q err=%v", h2, err)
	}
	if len(btDrv.opts) != 1 || btDrv.opts[0].SavePath != "/media/Raw/AnimeBT" {
		t.Fatalf("公开 BT 站必须投递到 BT 且保存路径为 /media/Raw/AnimeBT，实际=%+v", btDrv.opts)
	}
}

func TestSubscribeSearchEnrichesEnglishTitleFromMediaChain(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("search")
		w.Header().Set("Content-Type", "application/rss+xml")
		if strings.Contains(strings.ToLower(q), "signal") {
			_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel>
			<item><title>Signal.S02E01.1080p.NF.WEB-DL.H264</title><enclosure url="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" length="1500000000" /></item>
			</channel></rss>`))
			return
		}
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel></channel></rss>`))
	}))
	defer srv.Close()

	reg, err := indexer.NewBundleRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	// 注入一个仅对英文关键字 "Signal" 返回结果的公开 RSS 站点
	siteRepo := &staticSiteRepo{
		sites: []indexer.RuntimeSiteConfig{
			{ID: 1, Name: "Nyaa", Domain: "nyaa.si", URL: srv.URL, IsActive: true, Public: true},
		},
	}
	siteChain := NewSiteChain(reg, nil, nil, nil, siteRepo)
	// 验证 MediaChain 补全英文别名后的搜索参数构造
	gw := &detailMetadataGW{
		details: map[string]*domain.MediaInfo{
			"64840": {
				Type:          domain.MediaTypeTV,
				Title:         "信号",
				EnTitle:       "Signal",
				OriginalTitle: "시그널",
				Year:          "2016",
				TMDBID:        64840,
				IMDBID:        "tt5332206",
			},
		},
	}
	mc := NewMediaChain(nil, gw)
	_ = siteChain
	detail, err := mc.GetDetail(ctx, "tmdb", "64840", domain.MediaTypeTV)
	if err != nil || detail == nil || detail.EnTitle != "Signal" {
		t.Fatalf("MediaChain 未返回英文片名: %+v err=%v", detail, err)
	}
	kws := buildSearchKeywords(SearchChainParams{
		Keywords: []string{"信号"},
		Media:    detail,
	})
	hasEn := false
	for _, k := range kws {
		if k == "Signal" {
			hasEn = true
		}
	}
	if !hasEn {
		t.Fatalf("扩展关键词中应包含英文名 Signal，实际: %v", kws)
	}
}
