package chain

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type fix2kPassAllFilter struct{}

func (f *fix2kPassAllFilter) Evaluate(_ context.Context, _ string, parsed *domain.ParsedMedia, _ *domain.TorrentInfo) (*domain.FilterDecision, error) {
	if parsed != nil && parsed.ContentVariant != "" && parsed.ContentVariant != domain.VariantMain {
		return &domain.FilterDecision{
			Passed:       false,
			RejectReason: "默认规则拒绝衍生变体",
		}, nil
	}
	return &domain.FilterDecision{
		Passed:          true,
		TierName:        "T1",
		TierCount:       1,
		L3Score:         90,
		EncodedPriority: 2500,
	}, nil
}

type fix2kCaptureDispatcher struct {
	mu    sync.Mutex
	calls []domain.TorrentInfo
	hash  string
}

func (d *fix2kCaptureDispatcher) DispatchDownload(_ context.Context, _ *SubscribeRecord, tor domain.TorrentInfo, _ string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, tor)
	if tor.InfoHash != "" {
		return strings.ToLower(tor.InfoHash), nil
	}
	if d.hash != "" {
		return d.hash, nil
	}
	return "dispatched_hash_001", nil
}

func (d *fix2kCaptureDispatcher) CancelDownload(_ context.Context, _, _ string, _ bool) error {
	return nil
}

func (d *fix2kCaptureDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

func (d *fix2kCaptureDispatcher) snapshot() []domain.TorrentInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]domain.TorrentInfo, len(d.calls))
	copy(out, d.calls)
	return out
}

func openFix2KChainDB(t *testing.T) (*db.DB, *DBSubscribeRepository, func()) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "fix2k_chain.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	return database, NewDBSubscribeRepository(database), func() { _ = database.Close() }
}

func TestFix2K_SubscribeVariantReevalSelfTitleAndLeaseBlacklist(t *testing.T) {
	ctx := context.Background()
	_, repo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	disp := &fix2kCaptureDispatcher{hash: "real_dl_hash_abc123"}
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Filter:     &fix2kPassAllFilter{},
		Recognizer: rec,
	})

	// 1. 单版本开启 IncludeVariants=true：上游 SearchStream L1 因变体先给出 Passed=false，SubscribeChain 必须按正片重评放行
	s1, e1 := 1, 1
	subID1, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:            "变体放行剧",
		Year:            "2026",
		Type:            domain.MediaTypeTV,
		TMDBID:          910001,
		Season:          1,
		TotalEpisode:    4,
		StartEpisode:    1,
		IncludeVariants: true,
	}, true, false)
	if err != nil {
		t.Fatalf("AddSubscribe 1 失败: %v", err)
	}
	round1, err := sc.ExecuteSubscribeSearch(ctx, subID1, "immediate", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:      "VarShow.S01E01.Extra.2026.1080p.WEB-DL-GRP",
				InfoHash:   "var_hash_001",
				Enclosure:  "https://pt.example/dl?id=1",
				SiteDomain: "pt.example",
			},
			Parsed:   &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1, ContentVariant: domain.VariantExtra},
			Decision: &domain.FilterDecision{Passed: false, RejectReason: "L1 blocked non-main variant"},
		},
	})
	if err != nil || round1.SelectedCount != 1 {
		t.Fatalf("IncludeVariants=true 应重评并选中 1 条，实际 err=%v round=%+v", err, round1)
	}

	// 2. 剧名自身包含 "未播" 变体触发词（Track B FutureSleepShow00）：IncludeVariants=false 下经掩码剧名重判应识别为正片并选中
	e2 := 2
	subID2, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:            "未来未播剧00",
		Keyword:         "FutureSleepShow00",
		Year:            "2026",
		Type:            domain.MediaTypeTV,
		TMDBID:          910002,
		Season:          1,
		TotalEpisode:    4,
		StartEpisode:    1,
		IncludeVariants: false,
	}, true, false)
	if err != nil {
		t.Fatalf("AddSubscribe 2 失败: %v", err)
	}
	round2, err := sc.ExecuteSubscribeSearch(ctx, subID2, "immediate", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:       "FutureSleepShow00.S01E02.2026.1080p.WEB-DL.H265-ADWeb",
				Description: "未来未播剧00 第02集 中字",
				InfoHash:    "self_unreleased_002",
				Enclosure:   "https://pt.example/dl?id=2",
				SiteDomain:  "pt.example",
			},
			Parsed: &domain.ParsedMedia{
				Title:          "FutureSleepShow00",
				BeginSeason:    &s1,
				BeginEpisode:   &e2,
				ContentVariant: domain.VariantExtra,
			},
			Decision: &domain.FilterDecision{Passed: false, RejectReason: "upstream false variant"},
		},
	})
	if err != nil || round2.SelectedCount != 1 {
		t.Fatalf("剧名自含未播词掩码重判应放行正片，实际 err=%v round=%+v", err, round2)
	}

	// 3. 无列表 InfoHash 的种子（仅 Enclosure 指纹）推送失败转 HandleTransferFailed，必须按租约原始 Fingerprint 拉黑
	subID3, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "无Hash拉黑验证剧",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		TMDBID:       910003,
		Season:       1,
		TotalEpisode: 4,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatalf("AddSubscribe 3 失败: %v", err)
	}
	noHashCand := indexer.SearchResultItem{
		Torrent: domain.TorrentInfo{
			Title:      "NoHashShow.S01E01.2026.1080p.WEB-DL-BAD",
			Enclosure:  "https://nohash.example/download.php?id=888",
			SiteDomain: "nohash.example",
		},
		Parsed: &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1},
	}
	round3, err := sc.ExecuteSubscribeSearch(ctx, subID3, "immediate", []indexer.SearchResultItem{noHashCand})
	if err != nil || round3.SelectedCount != 1 {
		t.Fatalf("首轮无 InfoHash 候选应正常推下载，实际 err=%v round=%+v", err, round3)
	}
	if err := sc.HandleTransferFailed(ctx, TransferFailedEventPayload{
		SubscribeID:  subID3,
		Season:       1,
		Episodes:     []int{1},
		DownloadHash: "real_dl_hash_abc123",
		SrcPath:      "/downloads/NoHashShow.S01E01.mkv",
		Reason:       "坏种损坏",
	}); err != nil {
		t.Fatalf("HandleTransferFailed 失败: %v", err)
	}
	round3Retry, err := sc.ExecuteSubscribeSearch(ctx, subID3, "manual", []indexer.SearchResultItem{noHashCand})
	if err != nil {
		t.Fatalf("次轮搜索失败: %v", err)
	}
	if round3Retry.SelectedCount != 0 || round3Retry.RejectedBlacklist != 1 {
		t.Fatalf("次轮同无 Hash 坏种应命中 downloadfailure 黑名单，实际 round=%+v", round3Retry)
	}
}

func TestFix2K_DecisionSummaryDBSanitizeAndForceApproveRawURL(t *testing.T) {
	ctx := context.Background()
	database, repo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	disp := &fix2kCaptureDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Filter:     &fix2kPassAllFilter{},
	})

	subID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "脱敏与强放校验剧",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		TMDBID:       910004,
		Season:       1,
		TotalEpisode: 2,
		StartEpisode: 1,
		Exclude:      "RejectMe",
	}, true, false)
	if err != nil {
		t.Fatal(err)
	}

	s1, e1 := 1, 1
	rawEnc := "https://priv.example/download.php?id=777&passkey=SECRET_PK_999&sign=SIG_777"
	rawPage := "https://priv.example/details.php?id=777&authkey=AUTH_SECRET_888"
	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:      "SecShow.S01E01.RejectMe.1080p.WEB-DL",
				Enclosure:  rawEnc,
				PageURL:    rawPage,
				InfoHash:   "sec_hash_001",
				SiteDomain: "priv.example",
			},
			Parsed: &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1},
		},
	})
	if err != nil || len(round.Candidates) != 1 {
		t.Fatalf("搜索候选记录异常: err=%v round=%+v", err, round)
	}
	if strings.Contains(round.Candidates[0].Enclosure, "SECRET_PK_999") || strings.Contains(round.Candidates[0].PageURL, "AUTH_SECRET_888") {
		t.Fatalf("返回 DecisionRound 中不应包含明文敏感凭据: %+v", round.Candidates[0])
	}

	var dbDecSum string
	if err := database.QueryRow(ctx, `SELECT decision_summary FROM subscribe WHERE id = ?`, subID).Scan(&dbDecSum); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET_PK_999", "SIG_777", "AUTH_SECRET_888"} {
		if strings.Contains(dbDecSum, secret) {
			t.Fatalf("SQLite subscribe.decision_summary 严禁落盘明文 %q，实际=%s", secret, dbDecSum)
		}
	}

	// 同进程强放必须能从内存映射拿回原始带 passkey 的下载 URL 推送到下载器
	candID := round.Candidates[0].CandidateID
	if _, err := sc.ForceApproveCandidate(ctx, subID, candID); err != nil {
		t.Fatalf("ForceApproveCandidate 失败: %v", err)
	}
	calls := disp.snapshot()
	if len(calls) != 1 || calls[0].Enclosure != rawEnc || calls[0].PageURL != rawPage {
		t.Fatalf("强放推下载未恢复原始带鉴权 URL，实际 calls=%+v", calls)
	}
}

func TestFix2K_RemakeYearMegaPackAndSharedInfoHashConflict(t *testing.T) {
	ctx := context.Background()
	database, repo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	disp := &fix2kCaptureDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Filter:     &fix2kPassAllFilter{},
	})

	// 1. 乱马½ (2024) total_episode=36 绝不可误选无年份的 [001-161TV全集] 老版合集
	ranma2024, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "乱马½",
		Year:         "2024",
		Type:         domain.MediaTypeTV,
		TMDBID:       259140,
		Season:       1,
		TotalEpisode: 36,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s1, e1, e161 := 1, 1, 161
	roundRanma, err := sc.ExecuteSubscribeSearch(ctx, ranma2024, "manual", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:       "[DBD-Raws][乱马½/Ranma ½/らんま½][001-161TV全集+特别篇+OVA+剧场版]",
				Description: "全161集",
				InfoHash:    "bf986e3971507cbefec8dd529748364b74fab1a7",
			},
			Parsed: &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1, EndEpisode: &e161},
		},
	})
	if err != nil || roundRanma.SelectedCount != 0 {
		t.Fatalf("乱马½(2024) 必须拦截无年份 001-161 老版全集，实际 round=%+v", roundRanma)
	}

	// 2. 全职猎人 (2011) 绝不可误选 (1999 + 2011 + Movies) 跨代混合大包
	hxh2011, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "全职猎人",
		Year:         "2011",
		Type:         domain.MediaTypeTV,
		TMDBID:       46298,
		Season:       1,
		TotalEpisode: 148,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	roundHxH, err := sc.ExecuteSubscribeSearch(ctx, hxh2011, "manual", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:    "[Furretar] 台配 - Hunter x Hunter (1999 + 2011 + Movies)",
				InfoHash: "f73b7d83688b126373eecc666477adc4f0c68a45",
			},
			Parsed: &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1},
		},
	})
	if err != nil || roundHxH.SelectedCount != 0 {
		t.Fatalf("全职猎人(2011) 必须拦截 1999+2011 跨代混合包，实际 round=%+v", roundHxH)
	}

	// 3. 长青多季美剧 Season=5 (首播 Year=2015) 遇到 2021 年 S05E01 绝不可误杀
	longShow, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "LongShow",
		Year:         "2015",
		Type:         domain.MediaTypeTV,
		TMDBID:       910010,
		Season:       5,
		TotalEpisode: 22,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s5 := 5
	roundLong, err := sc.ExecuteSubscribeSearch(ctx, longShow, "manual", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:    "LongShow.S05E01.2021.1080p.WEB-DL",
				InfoHash: "long_show_s05e01",
			},
			Parsed: &domain.ParsedMedia{BeginSeason: &s5, BeginEpisode: &e1, Year: "2021"},
		},
	})
	if err != nil || roundLong.SelectedCount != 1 {
		t.Fatalf("多季续作 S05 (2021) 不应被跨年翻拍护栏误杀，实际 err=%v round=%+v", err, roundLong)
	}

	// 4. downloadhistory 已记录 tmdb=259140 的 hash，另一部不同 tmdb=57706 绝不能重复推送同 info_hash
	sharedHash := "deadbeef00001111222233334444555566667777"
	_, err = database.Exec(ctx, `
		INSERT INTO downloadhistory (path, type, title, year, tmdbid, download_hash, date)
		VALUES ('/downloads/r1', '电视剧', '乱马½ (2024)', '2024', 259140, ?, '2026-12-10 00:00:00')`, sharedHash)
	if err != nil {
		t.Fatal(err)
	}
	ranma1989, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "乱马½",
		Year:         "1989",
		Type:         domain.MediaTypeTV,
		TMDBID:       57706,
		Season:       1,
		TotalEpisode: 161,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	roundConflict, err := sc.ExecuteSubscribeSearch(ctx, ranma1989, "manual", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:    "Ranma.1989.S01.E01-E161.1080p.BluRay",
				InfoHash: sharedHash,
			},
			Parsed: &domain.ParsedMedia{BeginSeason: &s1, BeginEpisode: &e1, EndEpisode: &e161, Year: "1989"},
		},
	})
	if err != nil || roundConflict.SelectedCount != 0 {
		t.Fatalf("跨 TMDB 共享同 info_hash 必须拦截拒绝推送，实际 err=%v round=%+v", err, roundConflict)
	}
}

func TestFix2K_TransferCompletePayloadMetadata(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "src", "Demo.Movie.2024.2160p.WEB-DL.H265-GRP.mkv")
	if err := os.MkdirAll(filepath.Dir(srcFile), 0o755); err != nil {
		t.Fatal(err)
	}
	payloadBytes := make([]byte, 2048)
	if err := os.WriteFile(srcFile, payloadBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	destRoot := filepath.Join(tmpDir, "media")
	bus := eventbus.New(16)
	defer bus.Close()

	var (
		mu       sync.Mutex
		received *TransferCompleteEventPayload
	)
	unsub := bus.Subscribe(domain.EventTransferComplete, func(_ context.Context, ev domain.Event) {
		if p, ok := ev.Payload.(TransferCompleteEventPayload); ok {
			mu.Lock()
			received = &p
			mu.Unlock()
		}
	})
	defer unsub()

	tc := NewTransferChain(TransferChainDeps{
		LocalExec: &localCopyTestExec{},
		Projector: domain.PathProjector{LocalRoot: destRoot},
		Events:    bus,
	})
	rel, _ := domain.NewMediaRelPath("电影/华语电影/演示影片 (2024)/演示影片.mkv")
	_, err := tc.Execute(ctx, TransferTask{
		SrcStorage:   "local",
		SrcPath:      srcFile,
		DestStorage:  "local",
		MediaRelPath: rel,
		Mode:         TransferModeLocalCopy,
		Media: &domain.MediaInfo{
			TMDBID:       880001,
			Title:        "演示影片",
			Year:         "2024",
			Type:         domain.MediaTypeMovie,
			Category:     "华语电影",
			VoteAverage:  8.6,
			BackdropPath: "https://image.tmdb.org/t/p/original/demo_bg.jpg",
		},
		Parsed: &domain.ParsedMedia{
			ResourcePix:  "2160p",
			ResourceType: "WEB-DL",
			VideoEncode:  "H265",
		},
	})
	if err != nil {
		t.Fatalf("TransferChain.Execute 失败: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = bus.WaitIdle(waitCtx)

	mu.Lock()
	got := received
	mu.Unlock()
	if got == nil {
		t.Fatal("未收到 EventTransferComplete 事件")
	}
	if got.Year != "2024" || got.VoteAverage != 8.6 || got.Category != "华语电影" ||
		got.FileSize != 2048 || got.TotalSize != 2048 ||
		!strings.Contains(got.ResourceTerm, "2160p WEB-DL H265") ||
		got.Image != "https://image.tmdb.org/t/p/original/demo_bg.jpg" {
		t.Fatalf("TransferCompleteEventPayload 元数据透传不完整: %+v", got)
	}
}

func TestFix2K_OverwriteSkipRecordsHistoryAndPreservesFile(t *testing.T) {
	ctx := context.Background()
	database, _, closeDB := openFix2KChainDB(t)
	defer closeDB()

	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "src", "SkipTest.2024.1080p.mkv")
	if err := os.MkdirAll(filepath.Dir(srcFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcFile, []byte("NEW_BYTES_1024"), 0o644); err != nil {
		t.Fatal(err)
	}
	destRoot := filepath.Join(tmpDir, "media")
	rel, _ := domain.NewMediaRelPath("电影/测试/SkipTest (2024)/SkipTest.mkv")
	destPath := filepath.Join(destRoot, rel.String())
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// 预先写入更大的旧文件，overwrite_mode=size 必须保留旧文件内容但仍记录历史（含 download_hash 与 transfer_id）防后续重扫覆盖
	if err := os.WriteFile(destPath, []byte("OLD_BIGGER_BYTES_CONTENT_0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}

	histStore := NewDBTransferHistoryStore(database)
	tc := NewTransferChain(TransferChainDeps{
		LocalExec:    &localCopyTestExec{},
		HistoryStore: histStore,
		Projector:    domain.PathProjector{LocalRoot: destRoot},
	})
	oc, err := tc.Execute(ctx, TransferTask{
		SrcStorage:    "local",
		SrcPath:       srcFile,
		DestStorage:   "local",
		MediaRelPath:  rel,
		Mode:          TransferModeLocalCopy,
		OverwriteMode: "size",
		DownloadHash:  "skiphash00001111222233334444555566667777",
		Media:         &domain.MediaInfo{Title: "SkipTest", Year: "2024", Type: domain.MediaTypeMovie, TMDBID: 990099},
	})
	if err != nil {
		t.Fatalf("Execute 失败: %v", err)
	}
	if !oc.Skipped || oc.TransferID <= 0 {
		t.Fatalf("跳过覆写时应置 Skipped=true 且记录有效 TransferID > 0，实际=%+v", oc)
	}
	gotBytes, _ := os.ReadFile(destPath)
	if string(gotBytes) != "OLD_BIGGER_BYTES_CONTENT_0123456789" {
		t.Fatalf("跳过覆写时目标文件必须保持旧内容，实际=%q", string(gotBytes))
	}
	done, herr := database.HasSuccessfulTransferByHash(ctx, "skiphash00001111222233334444555566667777")
	if herr != nil || !done {
		t.Fatalf("跳过覆写后 download_hash 应已标记为完成防下次重复扫描覆盖: done=%v err=%v", done, herr)
	}
}

type localCopyTestExec struct{}

func (e *localCopyTestExec) TransferLocal(_ context.Context, src, dst string, _ TransferMode) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

func TestFix2K_DispatchDownloadPreFetchHashConflictBlocksAddTorrent(t *testing.T) {
	ctx := context.Background()
	database, repo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	// 构造最小合法 bencode .torrent 并计算其真实 SHA1 info_hash
	infoBencode := "d6:lengthi1024e4:name9:test.file12:piece lengthi16384e6:pieces20:01234567890123456789e"
	torrentBytes := []byte("d4:info" + infoBencode + "e")
	sum := sha1.Sum([]byte(infoBencode))
	realHash := strings.ToLower(hex.EncodeToString(sum[:]))

	conflictSubID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:   "乱马½",
		Year:   "2024",
		Type:   domain.MediaTypeTV,
		TMDBID: 259140,
		Season: 1,
		State:  SubscribeStatePaused,
	})
	if err != nil {
		t.Fatalf("CreateSubscribe 失败: %v", err)
	}
	_, err = database.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
		Path:         "/downloads/r1",
		Type:         string(domain.MediaTypeTV),
		Title:        "乱马½ (2024)",
		Year:         "2024",
		TMDBID:       259140,
		DownloadHash: realHash,
		Downloader:   "qb-main",
		Channel:      "Subscribe",
	})
	if err != nil {
		t.Fatalf("InsertDownloadHistory 失败: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(torrentBytes)
	}))
	defer srv.Close()

	mgr := downloader.NewMultiManager(nil)
	drv := &captureDownloaderDriver{name: "qb-main"}
	mgr.RegisterDriver(downloader.InstanceConfig{Name: "qb-main", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, drv)

	adapter := NewDownloaderDispatcherAdapter(mgr).WithHistoryDB(database)
	sub := &SubscribeRecord{
		ID:     99,
		Name:   "乱马½",
		Year:   "1989",
		Type:   domain.MediaTypeTV,
		TMDBID: 57706,
		Season: 1,
	}

	// 1. 冲突订阅仍存在时，即便站内搜索未提前提供 InfoHash，预拉取 .torrent 后也必须发现跨 TMDB hash 冲突并阻止 AddTorrent
	_, err = adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		Title:      "Ranma.1989.S01.1080p",
		SiteName:   "MockPT",
		SiteCookie: "uid=1",
		Enclosure:  srv.URL + "/download.php?id=1",
	}, "")
	if err == nil || !strings.Contains(err.Error(), "259140") {
		t.Fatalf("期望拦截跨作品 info_hash 冲突并返回关联 TMDBID=259140 错误，实际 err=%v", err)
	}
	if len(drv.opts) != 0 {
		t.Fatalf("跨作品 info_hash 冲突时绝不能推入下载器，实际 added=%d", len(drv.opts))
	}

	// 2. 删除未归档且未入库的旧订阅后（对应 DELETE 删订阅重建纠偏场景），不再永久封锁同一 hash
	if err := database.DeleteSubscribeByID(ctx, conflictSubID); err != nil {
		t.Fatalf("DeleteSubscribeByID 失败: %v", err)
	}
	gotHash, err := adapter.DispatchDownload(ctx, sub, domain.TorrentInfo{
		Title:      "Ranma.1989.S01.1080p",
		SiteName:   "MockPT",
		SiteCookie: "uid=1",
		Enclosure:  srv.URL + "/download.php?id=1",
	}, "")
	if err != nil || gotHash != realHash || len(drv.opts) != 1 {
		t.Fatalf("删除未入库旧订阅后应允许重新推送同 hash 种子: gotHash=%q err=%v added=%d", gotHash, err, len(drv.opts))
	}

	// 3. 仅磁力 enclosure 携带冲突 btih（未填 Tor.InfoHash）时也应在候选阶段提前提取识别
	gotMagHash := extractCandidateInfoHash(domain.TorrentInfo{
		Enclosure: "magnet:?xt=urn:btih:" + realHash + "&dn=Ranma",
	})
	if gotMagHash != realHash {
		t.Fatalf("extractCandidateInfoHash 磁力提取失败: got=%q want=%q", gotMagHash, realHash)
	}
}

func TestExtractCandidateYearsIgnoresInfoHashAndURL(t *testing.T) {
	text := `[Gecko] Chiikawa - S01E351 (ちいかわ) [TVER.WEB-DL 1080P AVC, AAC][06094EC9] <a href="https://nyaa.si/view/19542020">link</a> 8c76902be55d5de7b1954da6d7fd34ace49d5474`
	years := extractCandidateYears(text, nil)
	if len(years) != 0 {
		t.Fatalf("InfoHash/CRC32/URL 中子串不得误提取为年份，实际=%v", years)
	}
	years2 := extractCandidateYears("Movie Title (2026) 1080p https://example.com/1999/test 8c76902be55d5de7b1954da6d7fd34ace49d5474", nil)
	if len(years2) != 1 || years2[0] != 2026 {
		t.Fatalf("应仅提取真实年份 [2026]，实际=%v", years2)
	}
}

type trackingDispatcher struct {
	mu         sync.Mutex
	dispatched []string
	cancelled  []string
}

func (d *trackingDispatcher) DispatchDownload(_ context.Context, _ *SubscribeRecord, tor domain.TorrentInfo, _ string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dispatched = append(d.dispatched, tor.Title)
	return "hash-" + strings.ToLower(strings.ReplaceAll(tor.Title, " ", "")), nil
}

func (d *trackingDispatcher) CancelDownload(_ context.Context, _, downloadHash string, _ bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cancelled = append(d.cancelled, downloadHash)
	return nil
}

func (d *trackingDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

func TestSameRoundMultiEpPackFoldsSinglesAndProtectsOverlappingPacks(t *testing.T) {
	ctx := context.Background()
	disp := &trackingDispatcher{}
	repo := newMockSubRepo()
	ch := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Recognizer: metainfo.NewEngine(metainfo.ParseOptions{}),
		Filter:     &fix2kPassAllFilter{},
	})

	missing := make([]int, 0, 21)
	for ep := 360; ep <= 380; ep++ {
		missing = append(missing, ep)
	}
	sub := &SubscribeRecord{
		Name:            "Chiikawa",
		Type:            domain.MediaTypeTV,
		TMDBID:          202601,
		Season:          1,
		StartEpisode:    360,
		TotalEpisode:    380,
		LackEpisode:     21,
		MissingEpisodes: map[string][]int{"1": missing},
		State:           SubscribeStateRunning,
	}
	id, err := repo.CreateSubscribe(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	sub.ID = id

	// 构造：E361..E364 单集（高 L3Score 先排）+ 2 个部分多集包（E01-E368 覆盖 E360..E368，E363-E382 覆盖 E363..E380，含重叠集 363..368）
	s1 := 1
	mkParsed := func(b, e int) *domain.ParsedMedia {
		p := &domain.ParsedMedia{
			Title:        "Chiikawa",
			Type:         domain.MediaTypeTV,
			BeginSeason:  &s1,
			BeginEpisode: &b,
		}
		if e > b {
			p.EndEpisode = &e
		}
		return p
	}
	var cands []indexer.SearchResultItem
	for ep := 361; ep <= 364; ep++ {
		cands = append(cands, indexer.SearchResultItem{
			Torrent: domain.TorrentInfo{
				Title:     "Chiikawa.S01E" + strconv.Itoa(ep) + ".1080p.WEB-DL",
				Enclosure: "magnet:?xt=urn:btih:single" + strconv.Itoa(ep),
				Seeders:   20,
			},
			Parsed:   mkParsed(ep, ep),
			Decision: &domain.FilterDecision{Passed: true, TierCount: 2, TierIndex: 1, L3Score: 50, EncodedPriority: 2550},
		})
	}
	cands = append(cands,
		indexer.SearchResultItem{
			Torrent: domain.TorrentInfo{
				Title:     "Chiikawa.S01E01-E368.1080p.WEB-DL",
				Enclosure: "magnet:?xt=urn:btih:pack1",
				Seeders:   10,
			},
			Parsed:   mkParsed(1, 368),
			Decision: &domain.FilterDecision{Passed: true, TierCount: 2, TierIndex: 1, L3Score: 10, EncodedPriority: 2510},
		},
		indexer.SearchResultItem{
			Torrent: domain.TorrentInfo{
				Title:     "Chiikawa.S01E363-E382.1080p.WEB-DL",
				Enclosure: "magnet:?xt=urn:btih:pack2",
				Seeders:   10,
			},
			Parsed:   mkParsed(363, 382),
			Decision: &domain.FilterDecision{Passed: true, TierCount: 2, TierIndex: 1, L3Score: 10, EncodedPriority: 2510},
		},
	)

	round, err := ch.ExecuteSubscribeSearch(ctx, id, "manual", cands)
	if err != nil {
		t.Fatal(err)
	}
	if len(disp.dispatched) != 2 || len(disp.cancelled) != 0 {
		t.Fatalf("应直接折叠单集且重叠合集包同轮不互删：dispatched=%v cancelled=%v cands=%+v", disp.dispatched, disp.cancelled, round.Candidates)
	}
	if round.SelectedCount != 2 || round.FoldedBySeasonPack != 4 {
		t.Fatalf("统计口径应为 selected=2, folded=4，实际 selected=%d folded=%d", round.SelectedCount, round.FoldedBySeasonPack)
	}
}

type emptyHashFailDispatcher struct{}

func (d *emptyHashFailDispatcher) DispatchDownload(_ context.Context, _ *SubscribeRecord, _ domain.TorrentInfo, _ string) (string, error) {
	return "", nil
}
func (d *emptyHashFailDispatcher) CancelDownload(_ context.Context, _, _ string, _ bool) error {
	return nil
}
func (d *emptyHashFailDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

func TestForceApproveReturnsErrorWhenDispatcherReturnsEmptyHash(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	ch := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: &emptyHashFailDispatcher{},
	})
	sub := &SubscribeRecord{
		Name: "TestShow",
		Type: domain.MediaTypeTV,
		DecisionSummary: &SubscribeDecisionHistory{
			Rounds: []DecisionRoundSummary{
				{
					RoundID: "r1",
					Candidates: []CandidateDecisionRecord{
						{
							CandidateID: "c0-abc",
							Title:       "TestShow.S01E01.1080p",
							Enclosure:   "https://pt.local/download.php?id=1",
							Outcome:     "rejected_l1",
						},
					},
				},
			},
		},
	}
	id, err := repo.CreateSubscribe(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ch.ForceApproveCandidate(ctx, id, "c0-abc"); err == nil {
		t.Fatal("当推送下载器未返回有效 Hash 时 ForceApproveCandidate 必须报错而非假成功")
	}
}

type overwriteCloudExecStub struct {
	statResult *CloudFileStat
	deletedIDs []string
	uploadSeq  int
}

func (s *overwriteCloudExecStub) UploadToCloud(_ context.Context, _, _, targetCloudPath string) (*CloudUploadResult, error) {
	s.uploadSeq++
	return &CloudUploadResult{
		RemoteFileID: "new-fid-" + strconv.Itoa(s.uploadSeq),
		PickCode:     "new-pc-" + strconv.Itoa(s.uploadSeq),
		CloudPath:    targetCloudPath,
		FileSize:     200,
		Rapid:        true,
	}, nil
}
func (s *overwriteCloudExecStub) RenameCloudFile(_ context.Context, _, _, _ string) error { return nil }
func (s *overwriteCloudExecStub) MoveCloudFile(_ context.Context, _, _, _ string) (*CloudUploadResult, error) {
	return nil, nil
}
func (s *overwriteCloudExecStub) StatCloudPath(_ context.Context, _, _ string) (*CloudFileStat, error) {
	return s.statResult, nil
}
func (s *overwriteCloudExecStub) DeleteCloudFile(_ context.Context, _, remoteFileID, _ string, _ bool) error {
	s.deletedIDs = append(s.deletedIDs, remoteFileID)
	return nil
}

func TestCloud115UploadOverwriteModeAndOldFileCleanup(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srcSmall := filepath.Join(tmpDir, "small.mkv")
	srcBig := filepath.Join(tmpDir, "big.mkv")
	_ = os.WriteFile(srcSmall, make([]byte, 100), 0o644)
	_ = os.WriteFile(srcBig, make([]byte, 500), 0o644)

	stub := &overwriteCloudExecStub{
		statResult: &CloudFileStat{
			RemoteFileID: "old-fid-999",
			Size:         300,
			ModifyTime:   time.Now().Add(time.Hour).Unix(),
		},
	}
	tc := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{LocalRoot: filepath.Join(tmpDir, "strm"), CloudRoot: "/media/Test"},
		CloudExec: stub,
	})
	rel, _ := domain.NewMediaRelPath("Movies/Movie (2024)/Movie (2024).mkv")

	// 1. overwrite_mode=never 跳过
	resNever, err := tc.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: srcBig, DestStorage: "u115", Mode: TransferModeLocalUpload115,
		MediaRelPath: rel, OverwriteMode: "never",
	})
	if err != nil || !resNever.Skipped || stub.uploadSeq != 0 {
		t.Fatalf("overwrite_mode=never 应跳过上传: err=%v res=%+v seq=%d", err, resNever, stub.uploadSeq)
	}

	// 2. overwrite_mode=size 小文件跳过，大文件放行并删除旧 fileid
	resSmall, err := tc.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: srcSmall, DestStorage: "u115", Mode: TransferModeLocalUpload115,
		MediaRelPath: rel, OverwriteMode: "size",
	})
	if err != nil || !resSmall.Skipped || stub.uploadSeq != 0 {
		t.Fatalf("overwrite_mode=size 小文件(100<=300) 应跳过: err=%v res=%+v seq=%d", err, resSmall, stub.uploadSeq)
	}
	resBig, err := tc.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: srcBig, DestStorage: "u115", Mode: TransferModeLocalUpload115,
		MediaRelPath: rel, OverwriteMode: "size",
	})
	if err != nil || resBig.Skipped || stub.uploadSeq != 1 || len(stub.deletedIDs) != 1 || stub.deletedIDs[0] != "old-fid-999" {
		t.Fatalf("overwrite_mode=size 大文件(500>300) 应覆盖上传并删除旧 fileid: err=%v res=%+v deleted=%v", err, resBig, stub.deletedIDs)
	}
}

func TestHandleTransferFailed_SkipBlacklistOnContextCancel(t *testing.T) {
	ctx := context.Background()
	_, repo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: &fix2kCaptureDispatcher{},
		Filter:     &fix2kPassAllFilter{},
	})

	subID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "重启中断不拉黑剧",
		Year:         "2026",
		Type:         domain.MediaTypeTV,
		TMDBID:       910099,
		Season:       2,
		TotalEpisode: 12,
		StartEpisode: 1,
	}, true, false)
	if err != nil {
		t.Fatalf("AddSubscribe 失败: %v", err)
	}

	s2, e4 := 2, 4
	cand := indexer.SearchResultItem{
		Torrent: domain.TorrentInfo{
			Title:      "Black.Clover.S02E04.2026.1080p.CR.WEB-DL-ADWeb",
			InfoHash:   "20d5805dc81203abb19d134dddbb849e6aef8498",
			SiteDomain: "test.example",
		},
		Parsed: &domain.ParsedMedia{BeginSeason: &s2, BeginEpisode: &e4},
	}

	round1, err := sc.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{cand})
	if err != nil || round1.SelectedCount != 1 {
		t.Fatalf("首轮搜索应选中 1 条，实际 err=%v round=%+v", err, round1)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := sc.HandleTransferFailed(canceledCtx, TransferFailedEventPayload{
		SubscribeID:  subID,
		Season:       2,
		Episodes:     []int{4},
		DownloadHash: "20d5805dc81203abb19d134dddbb849e6aef8498",
		SrcPath:      "/media/Raw/Anime/Black.Clover.S02/Black.Clover.S02E04.mkv",
		Reason:       "获取路径锁失败: context canceled",
	}); err != nil {
		t.Fatalf("HandleTransferFailed 取消场景失败: %v", err)
	}

	round2, err := sc.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{cand})
	if err != nil {
		t.Fatalf("次轮搜索失败: %v", err)
	}
	if round2.RejectedBlacklist != 0 || round2.SelectedCount != 1 {
		t.Fatalf("context canceled 不得误拉黑坏种且应恢复缺失集重新拾取，实际 round=%+v", round2)
	}
}
