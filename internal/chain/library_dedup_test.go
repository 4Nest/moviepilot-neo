package chain

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type stubLibraryChecker struct {
	byTMDB map[int]LibraryPresence
}

func (s *stubLibraryChecker) CheckLibraryPresence(_ context.Context, sub *SubscribeRecord) (LibraryPresence, error) {
	if sub == nil {
		return LibraryPresence{}, nil
	}
	if p, ok := s.byTMDB[sub.TMDBID]; ok {
		return p, nil
	}
	return LibraryPresence{}, nil
}

func TestSubscribeLibraryDedup_PreventDuplicateMovieTVAndPartialSeasonPack(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	dl := &captureSubscribeDispatcher{}

	// 构造真实生产场景：
	// 1) 电影 157336 已在媒体库
	// 2) 长番 101172（吞噬星空，总 300 集）媒体库里已有 S01 E01..E253
	// 3) 完结短剧 332261（Political Lupin，总 9 集）媒体库里已有 S01 E01..E09 全齐
	swallowedEps := make([]int, 0, 253)
	for i := 1; i <= 253; i++ {
		swallowedEps = append(swallowedEps, i)
	}
	lib := &stubLibraryChecker{
		byTMDB: map[int]LibraryPresence{
			157336: {MovieExists: true},
			101172: {SeasonEpisodes: map[int][]int{1: swallowedEps}},
			332261: {SeasonEpisodes: map[int][]int{1: {1, 2, 3, 4, 5, 6, 7, 8, 9}}},
		},
	}

	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:           repo,
		Recognizer:     rec,
		LibraryChecker: lib,
		Dispatcher:     dl,
	})

	// 场景 A：媒体库已有电影且非洗版 -> ExecuteSubscribeSearch 自动归档且绝不下载
	mvID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:   "星际穿越",
		Year:   "2014",
		Type:   domain.MediaTypeMovie,
		TMDBID: 157336,
	}, true, false)
	if err != nil {
		t.Fatalf("新建电影订阅失败: %v", err)
	}
	roundMV, err := sc.ExecuteSubscribeSearch(ctx, mvID, "manual", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{Title: "Interstellar.2014.2160p.UHD.BluRay.REMUX", InfoHash: "dup_mv"}},
	})
	if err != nil {
		t.Fatalf("电影执行失败: %v", err)
	}
	if roundMV.SelectedCount != 0 || len(dl.dispatched) != 0 {
		t.Fatalf("媒体库已有电影不应重复下载: selected=%d dispatched=%d", roundMV.SelectedCount, len(dl.dispatched))
	}
	if cur, _ := repo.GetSubscribe(ctx, mvID); cur != nil {
		t.Fatalf("媒体库已有电影的非洗版订阅应自动归档移除，实际仍残留: %+v", cur)
	}

	// 场景 B：吞噬星空（total=300，库里已有 1..253）：
	//   - 老合集包 `Swallowed Star S01 2020 ...`（副标题 `吞噬星空 第一季 全26集`）必须按 [1..26] 识别并被拒（绝不膨胀成 1..300！）
	//   - 库里已有单集 `S01E155` 必须被拒
	//   - 真正缺失的新集 `S01E254` 必须正常下载！
	tvID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "吞噬星空",
		Year:         "2020",
		Type:         domain.MediaTypeTV,
		TMDBID:       101172,
		Season:       1,
		TotalEpisode: 300,
	}, true, false)
	if err != nil {
		t.Fatalf("新建吞噬星空订阅失败: %v", err)
	}
	subAfterAdd, _ := repo.GetSubscribe(ctx, tvID)
	if subAfterAdd.LackEpisode != 47 {
		t.Fatalf("新建订阅时应已扣减媒体库已有 253 集，期望 lack=47，实际=%d", subAfterAdd.LackEpisode)
	}

	roundTV, err := sc.ExecuteSubscribeSearch(ctx, tvID, "manual", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{
			Title:       "Swallowed Star S01 2020 2160p WEB-DL H265 AAC-ADWeb",
			Description: "[热门] 官方国语中字动画完结应求吞噬星空 第一季 全26集 *云视听极光*",
			InfoHash:    "old_pack_26",
		}},
		{Torrent: domain.TorrentInfo{
			Title:    "Swallowed.Star.S01E155.2020.2160p.WEB-DL.H265.AAC-ADWeb",
			InfoHash: "already_have_155",
		}},
		{Torrent: domain.TorrentInfo{
			Title:    "Swallowed.Star.S01E254.2026.2160p.WEB-DL.H265.AAC-ADWeb",
			InfoHash: "real_missing_254",
		}},
	})
	if err != nil {
		t.Fatalf("吞噬星空执行失败: %v", err)
	}
	if roundTV.SelectedCount != 1 || len(dl.dispatched) != 1 || dl.dispatched[0].InfoHash != "real_missing_254" {
		t.Fatalf("期望仅下载真正缺失的第 254 集，实际 selected=%d dispatched=%+v cands=%+v", roundTV.SelectedCount, dl.dispatched, roundTV.Candidates)
	}

	// 场景 C：SkipLibraryCheck=true 时尊重用户忽略媒体库存在检查
	skipID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:             "星际穿越-重下",
		Year:             "2014",
		Type:             domain.MediaTypeMovie,
		TMDBID:           157336,
		SkipLibraryCheck: true,
	}, true, false)
	if err != nil {
		t.Fatalf("新建跳过查重订阅失败: %v", err)
	}
	roundSkip, err := sc.ExecuteSubscribeSearch(ctx, skipID, "manual", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{Title: "Interstellar.2014.2160p.UHD.BluRay.REMUX", InfoHash: "skip_lib_ok"}},
	})
	if err != nil || roundSkip.SelectedCount != 1 {
		t.Fatalf("SkipLibraryCheck=true 时应允许重新下载: selected=%d err=%v", roundSkip.SelectedCount, err)
	}

	// 场景 D：SyncActiveSubscribesWithLibrary 批量对齐：全季已齐的 Political Lupin 自动归档
	lupinID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "Political Lupin",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		TMDBID:       332261,
		Season:       1,
		TotalEpisode: 9,
	}, true, false)
	if err != nil {
		t.Fatalf("新建 Political Lupin 订阅失败: %v", err)
	}
	_, archived := sc.SyncActiveSubscribesWithLibrary(ctx)
	if archived != 1 {
		t.Fatalf("期望批量对齐自动归档 1 个已全齐订阅，实际 archived=%d", archived)
	}
	if cur, _ := repo.GetSubscribe(ctx, lupinID); cur != nil {
		t.Fatalf("全季已在库的 Political Lupin 应已归档，实际仍活跃: %+v", cur)
	}
}

func dedupBoolPtr(v bool) *bool { return &v }

type dedupTestEventBus struct {
	mu       sync.Mutex
	dlEvents []map[string]any
}

func (b *dedupTestEventBus) Publish(_ context.Context, topic domain.EventType, payload any) {
	if topic != domain.EventDownloadAdded {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if m, ok := payload.(map[string]any); ok {
		b.dlEvents = append(b.dlEvents, m)
	}
}

func (b *dedupTestEventBus) DispatchChain(_ context.Context, _ domain.EventType, _ any) (*domain.ChainEvent, error) {
	return nil, nil
}

func (b *dedupTestEventBus) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.dlEvents)
}

func (b *dedupTestEventBus) last() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.dlEvents) == 0 {
		return nil
	}
	return b.dlEvents[len(b.dlEvents)-1]
}

type alreadyExistsDispatcher struct {
	calls int
	hash  string
}

func (d *alreadyExistsDispatcher) DispatchDownload(_ context.Context, _ *SubscribeRecord, tor domain.TorrentInfo, _ string) (string, error) {
	d.calls++
	h := d.hash
	if h == "" {
		h = tor.InfoHash
	}
	return h, ErrTorrentAlreadyInDownloader
}

func (d *alreadyExistsDispatcher) CancelDownload(_ context.Context, _, _ string, _ bool) error {
	return nil
}

func (d *alreadyExistsDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

type alreadyExistsQBDriver struct {
	captureDownloaderDriver
	already bool
}

func (d *alreadyExistsQBDriver) AddTorrent(_ context.Context, opts downloader.AddOptions) (*downloader.AddResult, error) {
	d.opts = append(d.opts, opts)
	return &downloader.AddResult{
		Hash:          "8cf852ad00000000000000000000000000000001",
		Name:          opts.FileName,
		AlreadyExists: d.already,
	}, nil
}

func TestSubscribeLibraryDedup_SingleVersionWithReleaseGroupSyncsAndSkipsExisting(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	dl := &captureSubscribeDispatcher{}
	evBus := &dedupTestEventBus{}

	// 复刻生产 #466《乱世千金倪亚·利斯顿》：
	// 单条启用非洗版 version_rule 带 release_group，旧 version_progress 仅有 episode_priority 缺失 completed_episodes，
	// Emby 实时库已有 S01E01..E10。
	lib := &stubLibraryChecker{
		byTMDB: map[int]LibraryPresence{
			284512: {SeasonEpisodes: map[int][]int{1: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10}}},
			332262: {SeasonEpisodes: map[int][]int{1: {1, 2, 3}}},
		},
	}

	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:           repo,
		Recognizer:     rec,
		LibraryChecker: lib,
		Dispatcher:     dl,
		Events:         evBus,
	})

	vid := "v-mv0m2kcu-v5sh0xvk"
	subID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:              "乱世千金倪亚·利斯顿～转生为娇弱千金的弑神武人华丽无双录～",
		Year:              "2026",
		Type:              domain.MediaTypeTV,
		TMDBID:            284512,
		Season:            1,
		TotalEpisode:      25,
		LackEpisode:       15,
		CompletedEpisodes: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
		State:             SubscribeStateRunning,
		VersionRules: []VersionRule{
			{
				ID:           vid,
				Name:         "默认版本",
				Enabled:      dedupBoolPtr(true),
				ReleaseGroup: "三明治摆烂组&LoliHouse",
			},
		},
		VersionProgress: map[string]VersionProgress{
			vid: {
				EpisodePriority: map[string]int{"1": 4590, "10": 4590},
				CurrentPriority: 4590,
				LackEpisode:     15,
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateSubscribe 失败: %v", err)
	}

	// 1. 媒体库批量同步应将 Emby 的 1..10 同步回写到单版本带字幕组的 version_progress.CompletedEpisodes
	updated, archived := sc.SyncActiveSubscribesWithLibrary(ctx)
	if updated != 1 || archived != 0 {
		t.Fatalf("期望 updated=1 archived=0，实际 updated=%d archived=%d", updated, archived)
	}
	afterSync, _ := repo.GetSubscribe(ctx, subID)
	wantCompleted := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if !reflect.DeepEqual(afterSync.VersionProgress[vid].CompletedEpisodes, wantCompleted) {
		t.Fatalf("单版本带字幕组的 version_progress.CompletedEpisodes 未对齐: got=%v want=%v",
			afterSync.VersionProgress[vid].CompletedEpisodes, wantCompleted)
	}
	if afterSync.VersionProgress[vid].LackEpisode != 15 {
		t.Fatalf("单版本 LackEpisode 应为 15，实际=%d", afterSync.VersionProgress[vid].LackEpisode)
	}

	// 2. RSS 再次推送 S01E10（已入库）与 S01E11（真缺失）-> E10 必须跳过，仅下 E11，且通知中 Anibt 复读片名描述被清空
	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{
			SiteName:    "Anibt",
			Title:       "[三明治摆烂组&LoliHouse] 乱世千金倪亚·利斯顿转生为娇弱千金的弑神武人华丽无双录 / Kyouran Reijou Nia Liston - 10 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]",
			Description: "乱世千金倪亚·利斯顿转生为娇弱千金的弑神武人华丽无双录",
			InfoHash:    "8cf852ad00000000000000000000000000000010",
			Size:        525754368,
		}},
		{Torrent: domain.TorrentInfo{
			SiteName:    "Anibt",
			Title:       "[三明治摆烂组&LoliHouse] 乱世千金倪亚·利斯顿转生为娇弱千金的弑神武人华丽无双录 / Kyouran Reijou Nia Liston - 11 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]",
			Description: "乱世千金倪亚·利斯顿转生为娇弱千金的弑神武人华丽无双录",
			InfoHash:    "8cf852ad00000000000000000000000000000011",
			Size:        525754368,
		}},
	})
	if err != nil {
		t.Fatalf("ExecuteSubscribeSearch 失败: %v", err)
	}
	if round.SelectedCount != 1 || len(dl.dispatched) != 1 || dl.dispatched[0].InfoHash != "8cf852ad00000000000000000000000000000011" {
		t.Fatalf("已入库的 E10 不得重下，应仅下缺失的 E11: selected=%d dispatched=%+v", round.SelectedCount, dl.dispatched)
	}
	if evBus.count() != 1 {
		t.Fatalf("期望广播 1 次 EventDownloadAdded，实际=%d", evBus.count())
	}
	if gotDesc, _ := evBus.last()["description"].(string); gotDesc != "" {
		t.Fatalf("通知 payload 中与片名/标题纯重复的描述应清空，实际=%q", gotDesc)
	}

	// 3. 单版本带字幕组且全集已入库（3/3）-> SyncActiveSubscribesWithLibrary 自动标记 vp.Completed=true 并归档
	fullID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:         "完结单版本测试",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		TMDBID:       332262,
		Season:       1,
		TotalEpisode: 3,
		LackEpisode:  3,
		State:        SubscribeStateRunning,
		VersionRules: []VersionRule{
			{ID: "v-single", Name: "默认版本", Enabled: dedupBoolPtr(true), ReleaseGroup: "LoliHouse"},
		},
	})
	if err != nil {
		t.Fatalf("CreateSubscribe 完结单版本失败: %v", err)
	}
	_, archived2 := sc.SyncActiveSubscribesWithLibrary(ctx)
	if archived2 != 1 {
		t.Fatalf("全集已入库的单版本带字幕组订阅应自动归档，实际 archived=%d", archived2)
	}
	if cur, _ := repo.GetSubscribe(ctx, fullID); cur != nil {
		t.Fatalf("已全齐单版本订阅应已归档移除，实际仍活跃: %+v", cur)
	}
}

func TestSubscribeLibraryDedup_MultiVersionLegacyPriorityFallback(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	dl := &captureSubscribeDispatcher{}

	// 双版本订阅（ADWeb + LoliHouse）：
	// v1 为老迁移数据（仅有 episode_priority[1,2]，缺 completed_episodes），v2 尚未下载任何集；
	// Emby 已有 1,2 集。期望 v1 跳过 E01/E02（只下缺失 E03），而真正独立的 v2 仍补全 E01。
	subID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:              "双版本迁移测试",
		Year:              "2026",
		Type:              domain.MediaTypeTV,
		TMDBID:            399001,
		Season:            1,
		TotalEpisode:      3,
		LackEpisode:       1,
		CompletedEpisodes: []int{1, 2},
		State:             SubscribeStateRunning,
		VersionMode:       "all",
		VersionRules: []VersionRule{
			{ID: "v-adweb", Name: "ADWeb", Enabled: dedupBoolPtr(true), ReleaseGroup: "ADWeb"},
			{ID: "v-loli", Name: "LoliHouse", Enabled: dedupBoolPtr(true), ReleaseGroup: "LoliHouse"},
		},
		VersionProgress: map[string]VersionProgress{
			"v-adweb": {
				EpisodePriority: map[string]int{"1": 4590, "2": 4590},
				CurrentPriority: 4590,
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateSubscribe 失败: %v", err)
	}

	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Recognizer: rec,
		Dispatcher: dl,
	})

	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{
			Title:    "Dual.Test.S01E01.2026.1080p.WEB-DL.H265-ADWeb",
			InfoHash: "v1_ep1_dup",
		}},
		{Torrent: domain.TorrentInfo{
			Title:    "Dual.Test.S01E03.2026.1080p.WEB-DL.H265-ADWeb",
			InfoHash: "v1_ep3_need",
		}},
		{Torrent: domain.TorrentInfo{
			Title:    "[LoliHouse] Dual Test - 01 [WebRip 1080p HEVC-10bit AAC]",
			InfoHash: "v2_ep1_need",
		}},
	})
	if err != nil {
		t.Fatalf("ExecuteSubscribeSearch 失败: %v", err)
	}
	if round.SelectedCount != 2 || len(dl.dispatched) != 2 {
		t.Fatalf("期望 v1 下 E03、v2 下 E01（共 2 条），实际 selected=%d dispatched=%+v", round.SelectedCount, dl.dispatched)
	}
	gotHashes := map[string]bool{}
	for _, d := range dl.dispatched {
		gotHashes[d.InfoHash] = true
	}
	if gotHashes["v1_ep1_dup"] || !gotHashes["v1_ep3_need"] || !gotHashes["v2_ep1_need"] {
		t.Fatalf("多版本老数据兜底选种不符合预期: got=%+v", gotHashes)
	}
}

func TestSubscribeAlreadyInDownloaderSkipsNotificationAndLeases(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	evBus := &dedupTestEventBus{}
	disp := &alreadyExistsDispatcher{hash: "8cf852ad00000000000000000000000000000010"}

	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Recognizer: rec,
		Dispatcher: disp,
		Events:     evBus,
	})

	subID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:         "已存在种子防重测试",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		TMDBID:       399002,
		Season:       1,
		TotalEpisode: 12,
		LackEpisode:  12,
		State:        SubscribeStateRunning,
	})
	if err != nil {
		t.Fatalf("CreateSubscribe 失败: %v", err)
	}

	cand := []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{
			SiteName: "Anibt",
			Title:    "[LoliHouse] Already Seeded Show - 10 [WebRip 1080p HEVC-10bit AAC]",
			InfoHash: "8cf852ad00000000000000000000000000000010",
			Size:     500 * 1024 * 1024,
		}},
	}

	// 第 1 轮：下载器回报 ErrTorrentAlreadyInDownloader -> SelectedCount=0、零通知、建立租约
	r1, err := sc.ExecuteSubscribeSearch(ctx, subID, "rss", cand)
	if err != nil {
		t.Fatalf("第 1 轮执行失败: %v", err)
	}
	if r1.SelectedCount != 0 {
		t.Fatalf("下载器已有种子时 SelectedCount 必须为 0，实际=%d", r1.SelectedCount)
	}
	if evBus.count() != 0 {
		t.Fatalf("下载器已有种子绝不可重复发送 EventDownloadAdded 通知，实际=%d", evBus.count())
	}
	if disp.calls != 1 {
		t.Fatalf("期望首轮调用 DispatchDownload 1 次，实际=%d", disp.calls)
	}

	// 第 2 轮：租约已建立 -> 直接拦截，不再访问下载器，依旧零通知
	r2, err := sc.ExecuteSubscribeSearch(ctx, subID, "rss", cand)
	if err != nil {
		t.Fatalf("第 2 轮执行失败: %v", err)
	}
	if r2.SelectedCount != 0 || disp.calls != 1 || evBus.count() != 0 {
		t.Fatalf("第 2 轮应被在途租约直接拦截: selected=%d dispCalls=%d events=%d", r2.SelectedCount, disp.calls, evBus.count())
	}

	// 顺带验证真实 DownloaderDispatcherAdapter 在 AlreadyExists=true 时返回 ErrTorrentAlreadyInDownloader 且不重复插历史
	dbPath := filepath.Join(t.TempDir(), "already_exists.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("打开测试 DB 失败: %v", err)
	}
	defer database.Close()

	mgr := downloader.NewMultiManager(nil)
	drv := &alreadyExistsQBDriver{captureDownloaderDriver: captureDownloaderDriver{name: "qb-bt"}, already: true}
	mgr.RegisterDriver(downloader.InstanceConfig{Name: "qb-bt", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, drv)

	adapter := NewDownloaderDispatcherAdapter(mgr).WithHistoryDB(database)
	subRec, _ := repo.GetSubscribe(ctx, subID)
	gotHash, derr := adapter.DispatchDownload(ctx, subRec, domain.TorrentInfo{
		Title:     "[LoliHouse] Already Seeded Show - 10",
		Enclosure: "magnet:?xt=urn:btih:8cf852ad00000000000000000000000000000010",
	}, "default")
	if !errors.Is(derr, ErrTorrentAlreadyInDownloader) {
		t.Fatalf("DownloaderDispatcherAdapter 在 AlreadyExists=true 时应返回 ErrTorrentAlreadyInDownloader，实际 hash=%q err=%v", gotHash, derr)
	}
	if gotHash == "" {
		t.Fatalf("AlreadyExists 时仍应返回有效 hash 供上层建立租约")
	}
}

func TestSubscribeDedup_SkipLibraryCheckLegacyEpisodePriority(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	dl := &captureSubscribeDispatcher{}
	evBus := &dedupTestEventBus{}

	vid := "v-mvvowktn-tqbxtibk"
	subID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:              "药屋少女的呢喃",
		Year:              "2023",
		Type:              domain.MediaTypeTV,
		TMDBID:            220542,
		Season:            1,
		StartEpisode:      49,
		TotalEpisode:      60,
		LackEpisode:       11,
		CompletedEpisodes: []int{59},
		MissingEpisodes:   map[string][]int{"1": {49, 50, 58, 60}},
		SkipLibraryCheck:  true,
		State:             SubscribeStateRunning,
		VersionMode:       "all",
		VersionRules: []VersionRule{
			{ID: vid, Name: "默认版本", Enabled: dedupBoolPtr(true), ReleaseGroup: "喵萌奶茶屋&LoliHouse"},
		},
		VersionProgress: map[string]VersionProgress{
			vid: {
				CompletedEpisodes: []int{59},
				EpisodePriority:   map[string]int{"49": 4590, "50": 4590, "59": 4550},
				CurrentPriority:   4590,
				LackEpisode:       11,
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateSubscribe 失败: %v", err)
	}

	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Recognizer: rec,
		Dispatcher: dl,
		Events:     evBus,
	})

	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "schedule", []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{
			SiteName: "MiKan",
			Title:    "[喵萌奶茶屋&LoliHouse] 药师少女的独语 / 药屋少女的呢喃 / Kusuriya no Hitorigoto - 49 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]",
			InfoHash: "ccf2ba69dce88049ccd30595769993d6fed99f82",
			Size:     385 * 1024 * 1024,
		}},
		{Torrent: domain.TorrentInfo{
			SiteName: "MiKan",
			Title:    "[喵萌奶茶屋&LoliHouse] 药师少女的独语 / 药屋少女的呢喃 / Kusuriya no Hitorigoto - 50 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]",
			InfoHash: "9471b996dc493ae76c3011deed17cdbc438c82db",
			Size:     405 * 1024 * 1024,
		}},
		{Torrent: domain.TorrentInfo{
			SiteName: "MiKan",
			Title:    "[喵萌奶茶屋&LoliHouse] 药师少女的独语 / 药屋少女的呢喃 / Kusuriya no Hitorigoto - 58 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]",
			InfoHash: "1111111111111111111111111111111111111158",
			Size:     390 * 1024 * 1024,
		}},
	})
	if err != nil {
		t.Fatalf("ExecuteSubscribeSearch 失败: %v", err)
	}
	if round.SelectedCount != 1 || len(dl.dispatched) != 1 || dl.dispatched[0].InfoHash != "1111111111111111111111111111111111111158" {
		t.Fatalf("skip_library_check=true 且已有 episode_priority 的 49/50 不应重下，应仅下缺失 E58: selected=%d dispatched=%+v", round.SelectedCount, dl.dispatched)
	}
	if evBus.count() != 1 {
		t.Fatalf("期望仅发送 1 条新集开始下载通知，实际=%d", evBus.count())
	}
}

func TestDownloaderDispatcher_InterceptsAlreadyTransferredHash(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "transferred_hash_guard.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("打开测试 DB 失败: %v", err)
	}
	defer database.Close()

	const doneHash = "ccf2ba69dce88049ccd30595769993d6fed99f82"
	if _, err := NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &TransferHistoryRecord{
		Src:          "/media/Raw/AnimeBT/Kusuriya - 49.mkv",
		Dest:         "/media/Anime/日番/药屋少女的呢喃/Season 01/S01E49.mkv",
		SrcStorage:   "local",
		DestStorage:  "u115",
		Mode:         "copy",
		Type:         "电视剧",
		Title:        "药屋少女的呢喃",
		TMDBID:       220542,
		Seasons:      "S01",
		Episodes:     "E49",
		DownloadHash: doneHash,
		Status:       true,
		Date:         "2026-10-31 09:01:52",
	}); err != nil {
		t.Fatalf("插入成功整理历史失败: %v", err)
	}

	mgr := downloader.NewMultiManager(nil)
	drv := &captureDownloaderDriver{name: "BT"}
	mgr.RegisterDriver(downloader.InstanceConfig{Name: "BT", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, drv)

	adapter := NewDownloaderDispatcherAdapter(mgr).WithHistoryDB(database)
	sub := &SubscribeRecord{ID: 489, Name: "药屋少女的呢喃", Type: domain.MediaTypeTV, TMDBID: 220542, Season: 1, SkipLibraryCheck: true}
	tor := domain.TorrentInfo{
		Title:     "[喵萌奶茶屋&LoliHouse] Kusuriya no Hitorigoto - 49",
		Enclosure: "magnet:?xt=urn:btih:" + doneHash,
		InfoHash:  doneHash,
	}

	// 1. 非洗版模式：必须拦截，禁止推送到下载器
	nonBestCtx := WithSubscribeDispatchMeta(ctx, SubscribeDispatchMeta{Episodes: []int{49}, BestVersion: false})
	if _, derr := adapter.DispatchDownload(nonBestCtx, sub, tor, "v-mvvowktn-tqbxtibk"); !errors.Is(derr, ErrTorrentEpisodesAlreadyCovered) {
		t.Fatalf("非洗版模式遇到已成功整理 hash 应返回 ErrTorrentEpisodesAlreadyCovered，实际 err=%v", derr)
	}
	if len(drv.opts) != 0 {
		t.Fatalf("已成功整理 hash 不得推入下载器，实际 added=%d", len(drv.opts))
	}

	// 2. 洗版模式：允许继续按原有流程推进
	bestCtx := WithSubscribeDispatchMeta(ctx, SubscribeDispatchMeta{Episodes: []int{49}, BestVersion: true})
	if _, derr := adapter.DispatchDownload(bestCtx, sub, tor, "v-mvvowktn-tqbxtibk"); derr != nil {
		t.Fatalf("洗版模式不应被同 hash 非洗版护栏拦截，实际 err=%v", derr)
	}
	if len(drv.opts) != 1 {
		t.Fatalf("洗版模式应正常推送下载器 1 次，实际 added=%d", len(drv.opts))
	}
}

func TestHasDownloadHashConflict_SeasonPackAfterEpisodeTransfers(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "conflict_season_pack.db"),
	})
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}
	defer database.Close()

	packHash := "1071024a985d1422ebb178f9a2e9cbe1ccbcda23"
	epHash := "e8f15a166ad8f16bb1e197c8eeca8de463fa2c9d"

	// 模拟真实线上场景：306121 无订阅，靠单集种子 epHash 整理入库，后来又下过整季包 packHash（因库已全，整季包未写 transferhistory）
	if _, err := database.Exec(ctx, `
		INSERT INTO downloadhistory (path, type, title, year, tmdbid, seasons, torrent_name, torrent_site, download_hash, date)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"/media/Raw/Anime/Kami.no.Shizuku.S01", "电视剧", "神之水滴", "2026", 306121, "S01",
		"Kami no Shizuku S01 2026 1080p CR WEB-DL x264 AAC-ADWeb", "观众", packHash, "2026-09-26 15:32:01",
	); err != nil {
		t.Fatalf("insert downloadhistory: %v", err)
	}
	if _, err := NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &TransferHistoryRecord{
		Src:          "/media/Raw/Anime/Kami.no.Shizuku.S01E24.mkv",
		SrcStorage:   "local",
		Dest:         "/media/link/Anime/神之水滴 (2026)/Season 01/S01E24.mkv",
		DestStorage:  "local",
		Mode:         "link",
		Type:         "电视剧",
		Title:        "神之水滴",
		TMDBID:       306121,
		Seasons:      "S01",
		Episodes:     "E24",
		DownloadHash: epHash,
		Status:       true,
		Date:         "2026-09-18 23:45:00",
	}); err != nil {
		t.Fatalf("insert transferhistory: %v", err)
	}

	// 新任务误识别成老日剧 18434 并携带同一 packHash 时，必须命中跨作品冲突拦截
	conflict, conflictTMDB, err := hasDownloadHashConflictForOtherTMDB(ctx, database, packHash, 18434)
	if err != nil {
		t.Fatalf("hasDownloadHashConflictForOtherTMDB err: %v", err)
	}
	if !conflict || conflictTMDB != 306121 {
		t.Fatalf("已通过单集入库的 tmdb-306121 合集 hash 必须拦截跨作品误识 18434，实际 conflict=%v conflictTMDB=%d", conflict, conflictTMDB)
	}

	// 未入库且无订阅的废弃历史 hash 仍不封锁
	orphanHash := "ffffffffffffffffffffffffffffffffffffffff"
	if _, err := database.Exec(ctx, `
		INSERT INTO downloadhistory (path, type, title, year, tmdbid, seasons, torrent_name, torrent_site, download_hash, date)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"/media/Raw/Orphan", "电视剧", "孤立旧记录", "2020", 888888, "S01", "Orphan S01", "站点", orphanHash, "2026-09-01 00:00:00",
	); err != nil {
		t.Fatalf("insert orphan downloadhistory: %v", err)
	}
	conflictOrphan, _, err := hasDownloadHashConflictForOtherTMDB(ctx, database, orphanHash, 999999)
	if err != nil {
		t.Fatalf("check orphan err: %v", err)
	}
	if conflictOrphan {
		t.Fatalf("无订阅且从未入库的孤立历史不应永久封锁重新识别")
	}
}
