package chain

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

func TestDBAdaptersRealSQLiteIntegration(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "user.db")
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: dbPath,
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	defer database.Close()

	// 1. 验证 DBSiteRepository + siteuserdata
	_, err = database.Exec(ctx, `INSERT INTO site (name, domain, url, pri, cookie, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
		"Audiences", "audiences.me", "https://audiences.me/", 1, "c_uid=100", true)
	if err != nil {
		t.Fatal(err)
	}
	siteRepo := NewDBSiteRepository(database)
	sites, err := siteRepo.ListActiveSites(ctx)
	if err != nil || len(sites) != 1 || sites[0].Domain != "audiences.me" {
		t.Fatalf("ListActiveSites 失败: sites=%+v err=%v", sites, err)
	}
	if err := siteRepo.UpdateSiteCredentials(ctx, sites[0].ID, "c_uid=200; cf_clearance=abc", "CustomUA"); err != nil {
		t.Fatal(err)
	}
	if err := siteRepo.SaveSiteUserData(ctx, &indexer.SiteUserData{
		Domain:      "audiences.me",
		SiteName:    "Audiences",
		Username:    "nest",
		Upload:      1024 * 1024 * 1024,
		SeedingInfo: [][]float64{{5, 100000}},
		UpdatedAt:   time.Now(),
	}); err != nil {
		t.Fatalf("SaveSiteUserData 失败: %v", err)
	}

	// 2. 验证 DBSubscribeRepository（三态 episode_group + decision_summary + downloadfailure + archive）
	subRepo := NewDBSubscribeRepository(database)
	emptyEG := ""
	subID, err := subRepo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:               "三体",
		Type:               domain.MediaTypeTV,
		TMDBID:             108545,
		Season:             1,
		TotalEpisode:       30,
		StartEpisode:       1,
		LackEpisode:        30,
		State:              SubscribeStateRunning,
		HoldForBestVersion: true,
		EpisodeGroup:       &emptyEG, // 显式清空态 ""
		MissingEpisodes:    map[string][]int{"1": {1, 2, 3}},
		DecisionSummary: &SubscribeDecisionHistory{
			HoldMode: true,
			Rounds:   []DecisionRoundSummary{{RoundID: "r1", Trigger: "manual", TotalFound: 5}},
		},
	})
	if err != nil || subID <= 0 {
		t.Fatalf("CreateSubscribe 失败: id=%d err=%v", subID, err)
	}
	loaded, err := subRepo.GetSubscribe(ctx, subID)
	if err != nil || loaded == nil {
		t.Fatalf("GetSubscribe 失败: %v", err)
	}
	if loaded.Type != domain.MediaTypeTV || loaded.EpisodeGroup == nil || *loaded.EpisodeGroup != "" || !loaded.HoldForBestVersion || loaded.Date == "" {
		t.Fatalf("Subscribe 三态与字段回读不匹配: %+v", loaded)
	}
	if loaded.DecisionSummary == nil || len(loaded.DecisionSummary.Rounds) != 1 || !loaded.DecisionSummary.HoldMode {
		t.Fatalf("decision_summary 持久化回读不匹配: %+v", loaded.DecisionSummary)
	}

	now := time.Now().UTC()
	if err := subRepo.RecordDownloadFailure(ctx, DownloadFailureRecord{
		Fingerprint: "deadhash001",
		InfoHash:    "deadhash001",
		Title:       "Dead Torrent",
		Reason:      "6h zero progress",
		FailedAt:    now,
		CooldownEnd: now.Add(24 * time.Hour),
	}); err != nil {
		t.Fatalf("RecordDownloadFailure 失败: %v", err)
	}
	blocked, err := subRepo.IsDownloadBlacklisted(ctx, "deadhash001", now.Add(time.Hour))
	if err != nil || !blocked {
		t.Fatalf("期望在冷却期内命中黑名单，实际 blocked=%v err=%v", blocked, err)
	}
	if err := subRepo.ArchiveSubscribe(ctx, loaded); err != nil {
		t.Fatalf("ArchiveSubscribe 失败: %v", err)
	}

	// 3. 验证 TransferChain + DBTransferHistoryStore + real db.DB (StrmMetaStore) -> ListSafeTransferredItems 端到端安全锁、整理日志与重新整理去重！
	var logBuf bytes.Buffer
	testLogger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	histStore := NewDBTransferHistoryStore(database)
	// 先人为预插一条同源旧失败记录，验证重新整理成功后自动清理旧记录不重复堆叠
	if _, err := histStore.InsertTransferHistory(ctx, &TransferHistoryRecord{
		Src:         "/downloads/Inception.mkv",
		SrcStorage:  "local",
		DestStorage: "u115",
		Mode:        string(TransferModeLocalUpload115),
		Type:        domain.MediaTypeMovie,
		Title:       "Inception",
		Status:      false,
		ErrMsg:      "模拟首次上传失败",
		Date:        "2026-05-01 10:00:00",
	}); err != nil {
		t.Fatalf("插入旧失败记录失败: %v", err)
	}

	tc := NewTransferChain(TransferChainDeps{
		Projector:    domain.PathProjector{LocalRoot: "/media", CloudRoot: "/media", StrmRoot: "/strm"},
		CloudExec:    &mockCloudTransfer{},
		StrmWriter:   &mockStrmWriter{},
		Prober:       &mockProber{},
		StrmStore:    database, // 直接注入真实 internal/db.DB！
		HistoryStore: histStore,
		Logger:       testLogger,
	})
	rel, _ := domain.NewMediaRelPath("Movies/Inception (2010)/Inception.2010.2160p.REMUX.mkv")
	out, err := tc.Execute(ctx, TransferTask{
		SrcStorage:   "local",
		SrcPath:      "/downloads/Inception.mkv",
		DestStorage:  "u115",
		StorageSlug:  "u115_main",
		MediaRelPath: rel,
		Mode:         TransferModeLocalUpload115,
		DownloadHash: "CAFEBABE0011223344556677889900AABBCCDDEE",
		Media:        &domain.MediaInfo{Type: domain.MediaTypeMovie, Title: "Inception", Year: "2010", TMDBID: 27205},
	})
	if err != nil || !out.Status || !out.CloudUploaded || !out.MediaProbed {
		t.Fatalf("真实 SQLite 整理状态机执行失败: out=%+v err=%v", out, err)
	}
	// 验证同源旧失败记录已被清理，transferhistory 仅保留最新 1 条成功记录
	histRows, histTotal, err := database.ListTransferHistory(ctx, "Inception", nil, 1, 20)
	if err != nil || histTotal != 1 || len(histRows) != 1 || !histRows[0].Status {
		t.Fatalf("重新整理应自动删除同源旧失败记录，实际 total=%d rows=%+v err=%v", histTotal, histRows, err)
	}
	// 验证整理全流程日志完整输出
	logText := logBuf.String()
	for _, want := range []string{"开始整理", "开始上传 115", "115 分片上传完成", "已生成 STRM", "整理入库完成"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("整理日志缺失关键节点 %q，实际输出:\n%s", want, logText)
		}
	}
	safeItems, err := database.ListSafeTransferredItems(ctx)
	if err != nil || len(safeItems) != 1 || !safeItems[0].CloudUploaded || safeItems[0].DownloadHash != "cafebabe0011223344556677889900aabbccddee" {
		t.Fatalf("SeedCleaner 上云安全锁 LEFT JOIN 投影校验失败: items=%+v err=%v", safeItems, err)
	}
}

type mockProgressCloudTransfer struct {
	rapidHit     bool
	uploadedOnce bool
}

func (m *mockProgressCloudTransfer) UploadToCloud(ctx context.Context, slug, localPath, cloudPath string) (*CloudUploadResult, error) {
	return m.UploadToCloudWithOptions(ctx, slug, localPath, cloudPath, CloudUploadOptions{})
}

func (m *mockProgressCloudTransfer) UploadToCloudWithOptions(_ context.Context, _ string, _ string, cloudPath string, opts CloudUploadOptions) (*CloudUploadResult, error) {
	if opts.OnProgress != nil {
		opts.OnProgress(UploadProgressSnapshot{Stage: "rapid_checking", TotalBytes: 200 * 1024 * 1024, Percent: 0})
	}
	if m.rapidHit {
		if opts.OnProgress != nil {
			opts.OnProgress(UploadProgressSnapshot{Stage: "rapid_hit", UploadedBytes: 200 * 1024 * 1024, TotalBytes: 200 * 1024 * 1024, Percent: 100})
		}
		return &CloudUploadResult{
			RemoteFileID: "fid-rapid-1",
			PickCode:     "pc-rapid-1",
			CloudPath:    cloudPath,
			FileSize:     200 * 1024 * 1024,
			Rapid:        true,
		}, nil
	}
	if opts.RapidOnly {
		return &CloudUploadResult{
			CloudPath:  cloudPath,
			FileSize:   200 * 1024 * 1024,
			Rapid:      false,
			NeedUpload: true,
		}, nil
	}
	m.uploadedOnce = true
	if opts.OnProgress != nil {
		opts.OnProgress(UploadProgressSnapshot{
			Stage: "uploading", UploadedBytes: 100 * 1024 * 1024, TotalBytes: 200 * 1024 * 1024,
			Percent: 50, SpeedBytesPerSec: 25 * 1024 * 1024, ETASeconds: 4, PartNumber: 1, TotalParts: 2,
		})
	}
	return &CloudUploadResult{
		RemoteFileID: "fid-oss-1",
		PickCode:     "pc-oss-1",
		CloudPath:    cloudPath,
		FileSize:     200 * 1024 * 1024,
		Rapid:        false,
	}, nil
}

func (m *mockProgressCloudTransfer) RenameCloudFile(context.Context, string, string, string) error {
	return nil
}

func (m *mockProgressCloudTransfer) MoveCloudFile(_ context.Context, _, _, dir string) (*CloudUploadResult, error) {
	return &CloudUploadResult{CloudPath: dir + "/moved.mkv"}, nil
}

func TestTransferChain115RapidVsUploadAndDelayPolicy(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(tmpDir, "policy.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// 1. 秒传命中：history.mode 精确写入 rapid_115
	rapidExec := &mockProgressCloudTransfer{rapidHit: true}
	tcRapid := NewTransferChain(TransferChainDeps{
		Projector:    domain.PathProjector{LocalRoot: filepath.Join(tmpDir, "media"), CloudRoot: "/media", StrmRoot: filepath.Join(tmpDir, "strm")},
		CloudExec:    rapidExec,
		StrmWriter:   &mockStrmWriter{},
		StrmStore:    database,
		HistoryStore: NewDBTransferHistoryStore(database),
	})
	defer tcRapid.Close()

	rel1, _ := domain.NewMediaRelPath("TV/Signal/Season 02/Signal - S02E01.mkv")
	out1, err := tcRapid.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: "/downloads/Signal.S02E01.mkv", DestStorage: "u115",
		MediaRelPath: rel1, Mode: TransferModeLocalUpload115, FileSize: 200 * 1024 * 1024, AsyncUpload: true,
		Media: &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "Signal"},
	})
	if err != nil || !out1.Rapid || out1.ActualMode != TransferModeLocalRapid115 || out1.Queued {
		t.Fatalf("秒传命中应同步完成并标记 rapid_115，实际 out=%+v err=%v", out1, err)
	}
	rows1, _, _ := database.ListTransferHistory(ctx, "Signal", nil, 1, 10)
	if len(rows1) != 1 || rows1[0].Mode != string(TransferModeLocalRapid115) {
		t.Fatalf("秒传历史记录 mode 必须为 rapid_115，实际=%+v", rows1)
	}

	// 2. 仅秒传模式未命中：返回 ErrRapidOnlyMiss，零实传
	missExec := &mockProgressCloudTransfer{rapidHit: false}
	rapidOnlyPol := domain.DefaultCloud115UploadPolicy()
	rapidOnlyPol.NonRapidStrategy = domain.NonRapidRapidOnly
	tcMiss := NewTransferChain(TransferChainDeps{
		Projector:    domain.PathProjector{LocalRoot: filepath.Join(tmpDir, "media"), CloudRoot: "/media", StrmRoot: filepath.Join(tmpDir, "strm")},
		CloudExec:    missExec,
		StrmWriter:   &mockStrmWriter{},
		StrmStore:    database,
		HistoryStore: NewDBTransferHistoryStore(database),
		UploadPolicy: &rapidOnlyPol,
	})
	defer tcMiss.Close()

	rel2, _ := domain.NewMediaRelPath("TV/Signal/Season 02/Signal - S02E02.mkv")
	_, err = tcMiss.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: "/downloads/Signal.S02E02.mkv", DestStorage: "u115",
		MediaRelPath: rel2, Mode: TransferModeLocalUpload115, FileSize: 200 * 1024 * 1024, AsyncUpload: true,
		Media: &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "Signal"},
	})
	if !errors.Is(err, ErrRapidOnlyMiss) || missExec.uploadedOnce {
		t.Fatalf("仅秒传模式未命中应返回 ErrRapidOnlyMiss 且不发起实传，err=%v uploaded=%v", err, missExec.uploadedOnce)
	}

	// 3. Muvyo 延迟秒传模式 + 本地临时 STRM + ForceUploadNow 立即放行实传 -> 历史记录 mode=upload_115
	delayExec := &mockProgressCloudTransfer{rapidHit: false}
	delayPol := domain.DefaultCloud115UploadPolicy()
	delayPol.NonRapidStrategy = domain.NonRapidDelayThenUpload
	delayPol.DelayUploadSeconds = 120
	delayPol.InstantCheckInterval = 30
	delayPol.InstantCheckCount = 2
	delayPol.SmallFileThresholdMB = 50
	delayPol.PreUploadLocalStrm = true
	tcDelay := NewTransferChain(TransferChainDeps{
		Projector:    domain.PathProjector{LocalRoot: filepath.Join(tmpDir, "media"), CloudRoot: "/media", StrmRoot: filepath.Join(tmpDir, "strm")},
		CloudExec:    delayExec,
		StrmWriter:   &mockStrmWriter{},
		StrmStore:    database,
		HistoryStore: NewDBTransferHistoryStore(database),
		UploadPolicy: &delayPol,
	})
	defer tcDelay.Close()

	rel3, _ := domain.NewMediaRelPath("TV/Signal/Season 02/Signal - S02E03.mkv")
	out3, err := tcDelay.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: "/downloads/Signal.S02E03.mkv", DestStorage: "u115",
		MediaRelPath: rel3, Mode: TransferModeLocalUpload115, FileSize: 200 * 1024 * 1024, AsyncUpload: true,
		Media: &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "SignalDelay"},
	})
	if err != nil || !out3.Queued || out3.QueueState != "waiting_rapid" {
		t.Fatalf("延迟策略未命中秒传应进入 waiting_rapid 队列，实际 out=%+v err=%v", out3, err)
	}
	if len(tcDelay.ActiveTasks()) != 1 || tcDelay.ActiveTasks()[0].State != "waiting_rapid" || !tcDelay.ActiveTasks()[0].LocalStrmReady {
		t.Fatalf("队列快照应显示 waiting_rapid 与 local_strm_ready=true，实际=%+v", tcDelay.ActiveTasks())
	}
	if !tcDelay.ForceUploadNow(out3.QueueKey) {
		t.Fatalf("ForceUploadNow 应唤醒等待任务")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(tcDelay.ActiveTasks()) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(tcDelay.ActiveTasks()) != 0 {
		t.Fatalf("ForceUploadNow 后后台分片上传应在短时间内结束，剩余队列=%+v", tcDelay.ActiveTasks())
	}
	rows3, _, _ := database.ListTransferHistory(ctx, "SignalDelay", nil, 1, 10)
	if len(rows3) != 1 || rows3[0].Mode != string(TransferModeLocalUpload115) || !rows3[0].Status {
		t.Fatalf("实传完成后历史记录 mode 必须为 upload_115，实际=%+v", rows3)
	}

	// 4. 验证 HasActiveDownloadHash、OnAsyncComplete（移出队列后触发）、用户主动取消落失败历史、以及 Close() 停机取消不写假失败
	rel4, _ := domain.NewMediaRelPath("TV/Signal/Season 02/Signal - S02E04.mkv")
	doneCh := make(chan bool, 1)
	out4, err := tcDelay.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: "/downloads/Signal.S02E04.mkv", DestStorage: "u115",
		MediaRelPath: rel4, Mode: TransferModeLocalUpload115, FileSize: 200 * 1024 * 1024, AsyncUpload: true,
		DownloadHash: "HashDelayCancel001",
		Media:        &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "SignalUserCancel"},
		OnAsyncComplete: func(_ context.Context, _ *TransferOutcome, _ error) {
			// 回调时必须已经从活跃队列移除，避免调用方 HasActiveDownloadHash 误判
			doneCh <- tcDelay.HasActiveDownloadHash("hashdelaycancel001")
		},
	})
	if err != nil || !out4.Queued {
		t.Fatalf("预期进入延迟秒传队列，实际 out=%+v err=%v", out4, err)
	}
	if !tcDelay.HasActiveDownloadHash("hashdelaycancel001") || !tcDelay.HasActiveSrcPath("/downloads/Signal.S02E04.mkv") {
		t.Fatalf("排队中必须可被 HasActiveDownloadHash 与 HasActiveSrcPath 检出")
	}
	if !tcDelay.CancelTask(out4.QueueKey) {
		t.Fatalf("CancelTask 应取消延迟秒传任务")
	}
	select {
	case stillActive := <-doneCh:
		if stillActive {
			t.Fatalf("OnAsyncComplete 触发时该任务不应仍留在活跃队列")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("超时未触发 OnAsyncComplete")
	}
	rows4, _, _ := database.ListTransferHistory(ctx, "SignalUserCancel", nil, 1, 10)
	if len(rows4) != 1 || rows4[0].Status || !strings.Contains(rows4[0].ErrMsg, "取消") {
		t.Fatalf("用户主动取消延迟秒传应写入可见失败历史供重新整理，实际=%+v", rows4)
	}

	// 5. 容器停机 Close() 取消延迟秒传：绝不写假失败历史，留待重启后自动巡检重新接管
	tcShutdown := NewTransferChain(TransferChainDeps{
		Projector:    domain.PathProjector{LocalRoot: filepath.Join(tmpDir, "media"), CloudRoot: "/media", StrmRoot: filepath.Join(tmpDir, "strm")},
		CloudExec:    delayExec,
		StrmWriter:   &mockStrmWriter{},
		StrmStore:    database,
		HistoryStore: NewDBTransferHistoryStore(database),
		UploadPolicy: &delayPol,
	})
	rel5, _ := domain.NewMediaRelPath("TV/Signal/Season 02/Signal - S02E05.mkv")
	shutdownDone := make(chan struct{}, 1)
	out5, err := tcShutdown.Execute(ctx, TransferTask{
		SrcStorage: "local", SrcPath: "/downloads/Signal.S02E05.mkv", DestStorage: "u115",
		MediaRelPath: rel5, Mode: TransferModeLocalUpload115, FileSize: 200 * 1024 * 1024, AsyncUpload: true,
		DownloadHash: "HashShutdown002",
		Media:        &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "SignalShutdown"},
		OnAsyncComplete: func(_ context.Context, _ *TransferOutcome, _ error) {
			shutdownDone <- struct{}{}
		},
	})
	if err != nil || !out5.Queued {
		t.Fatalf("预期进入延迟秒传队列，实际 out=%+v err=%v", out5, err)
	}
	tcShutdown.Close()
	select {
	case <-shutdownDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("Close() 停机取消超时")
	}
	rows5, _, _ := database.ListTransferHistory(ctx, "SignalShutdown", nil, 1, 10)
	if len(rows5) != 0 {
		t.Fatalf("停机取消不应写入假失败历史（应交由重启后自动巡检无缝续跑），实际=%+v", rows5)
	}
}

func TestPublicSiteLivenessWhenDBPublicIsFalse(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy_sites.db")
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: dbPath,
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	defer database.Close()

	// 模拟存量 user.db：公开站 dmhy.org / mikanani.me / anibt.net 在 site 表中 public 为 0 或 NULL
	_, err = database.Exec(ctx, `INSERT INTO site (name, domain, url, pri, public, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
		"动漫花园", "dmhy.org", "https://dmhy.org/", 1, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.Exec(ctx, `INSERT INTO site (name, domain, url, pri, public, is_active) VALUES (?, ?, ?, ?, NULL, ?)`,
		"蜜柑计划", "mikanani.me", "https://mikanani.me/", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.Exec(ctx, `INSERT INTO site (name, domain, url, pri, public, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
		"AniBT", "anibt.net", "https://anibt.net/", 3, 0, true)
	if err != nil {
		t.Fatal(err)
	}

	siteRepo := NewDBSiteRepository(database)
	sites, err := siteRepo.ListActiveSites(ctx)
	if err != nil || len(sites) != 3 {
		t.Fatalf("ListActiveSites 失败: len=%d err=%v", len(sites), err)
	}
	for _, s := range sites {
		if !s.Public {
			t.Fatalf("DBSiteRepository 应对内置 bundle 公开站 %s 回填 Public=true", s.Domain)
		}
	}

	// 模拟公开站：HEAD 返回 405，GET 返回 200（无任何私有站用户数据页面）
	pubOKSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body>Public RSS Index</body></html>"))
	}))
	defer pubOKSrv.Close()

	pubFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer pubFailSrv.Close()

	reg, err := indexer.NewBundleRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	sc := NewSiteChain(reg, nil, nil, indexer.NewUserDataEngine(pubOKSrv.Client()), siteRepo)
	sc.SetHTTPClient(pubOKSrv.Client())

	// 即使调用方传入的 RuntimeSiteConfig.Public == false（还原存量 DB public=0/NULL 场景），
	// ResolveSite 识别出 dmhy.org / mikanani.me / anibt.net 为公开站后应走只读 HTTP 探活返回 true！
	for _, dom := range []string{"dmhy.org", "mikanani.me", "anibt.net"} {
		ok := sc.TestSiteLiveness(ctx, indexer.RuntimeSiteConfig{
			Domain: dom,
			URL:    pubOKSrv.URL,
			Public: false,
		})
		if !ok {
			t.Fatalf("公开站 %s 在入参 Public=false 时应通过只读探活返回 true", dom)
		}
	}

	// 公开站返回 503 时应准确返回 false
	sc.SetHTTPClient(pubFailSrv.Client())
	if sc.TestSiteLiveness(ctx, indexer.RuntimeSiteConfig{Domain: "mikanani.me", URL: pubFailSrv.URL, Public: false}) {
		t.Fatal("公开站返回 503 时 TestSiteLiveness 应返回 false")
	}
}

type stubMetaDetailGateway struct {
	detail *domain.MediaInfo
	err    error
}

func (g *stubMetaDetailGateway) SearchMedia(_ context.Context, _ string, _ domain.MediaType, _ int) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (g *stubMetaDetailGateway) RecognizeMedia(_ context.Context, _ *domain.ParsedMedia) (*domain.MediaInfo, error) {
	return nil, nil
}
func (g *stubMetaDetailGateway) GetMediaDetail(_ context.Context, _ string, _ string, _ domain.MediaType) (*domain.MediaInfo, error) {
	if g.err != nil {
		return nil, g.err
	}
	return g.detail, nil
}
func (g *stubMetaDetailGateway) GetEpisodeAirDates(_ context.Context, _ int, _ int, _ int, _ string) ([]EpisodeAirDate, error) {
	return nil, nil
}
func (g *stubMetaDetailGateway) GetEpisodeGroups(_ context.Context, _ int) ([]EpisodeGroupSummary, error) {
	return nil, nil
}
func (g *stubMetaDetailGateway) Discover(_ context.Context, _ string, _ string, _ map[string]string) ([]domain.MediaInfo, error) {
	return nil, nil
}

func TestSubscribeChainAddAutoFillAndUpgradeMediaInfoRecalc(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "sub_upgrade.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer database.Close()

	subRepo := NewDBSubscribeRepository(database)
	filterEng := filter.NewEngine([]domain.StructuredFilterProfile{
		{
			Name:    "4K洗版档",
			Enabled: true,
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
				{Name: "1080p WEB-DL", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{Label: "中字", Feature: "chinese_sub", Weight: 20},
				{Label: "Atmos", Feature: "atmos", Weight: 15},
			},
		},
	})

	// 1. AddSubscribe 自动调用 MediaChain.GetDetail 回填 Poster/TotalEpisode/Year/Backdrop/Vote
	okGW := &stubMetaDetailGateway{
		detail: &domain.MediaInfo{
			Title:        "三体",
			Year:         "2024",
			Type:         domain.MediaTypeTV,
			TMDBID:       108545,
			PosterPath:   "https://image.tmdb.org/t/p/w500/3body.jpg",
			BackdropPath: "https://image.tmdb.org/t/p/original/3body_bg.jpg",
			Overview:     "纳米科学家汪淼...",
			VoteAverage:  8.5,
			Seasons:      map[int][]int{1: {1, 2, 3, 4}},
		},
	}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       subRepo,
		MediaChain: NewMediaChain(nil, okGW),
		Filter:     filterEng,
		StrmStore:  database,
	})

	subID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:               "三体",
		Type:               domain.MediaTypeTV,
		TMDBID:             108545,
		Season:             1,
		FilterGroups:       []string{"4K洗版档"},
		BestVersion:        true,
		HoldForBestVersion: true,
	}, true, false)
	if err != nil || subID <= 0 {
		t.Fatalf("AddSubscribe 失败: id=%d err=%v", subID, err)
	}
	loaded, err := subRepo.GetSubscribe(ctx, subID)
	if err != nil || loaded == nil {
		t.Fatalf("GetSubscribe 失败: %v", err)
	}
	if loaded.Poster != "https://image.tmdb.org/t/p/w500/3body.jpg" || loaded.Year != "2024" || loaded.TotalEpisode != 4 || loaded.LackEpisode != 4 {
		t.Fatalf("AddSubscribe 未自动回填详情基础字段: %+v", loaded)
	}

	// 1b. 详情接口报错时绝不阻断新建订阅
	failSC := NewSubscribeChain(SubscribeChainDeps{
		Repo:       subRepo,
		MediaChain: NewMediaChain(nil, &stubMetaDetailGateway{err: errors.New("tmdb timeout")}),
	})
	if failID, err := failSC.AddSubscribe(ctx, &SubscribeRecord{Name: "离线容错测试", Type: domain.MediaTypeMovie, TMDBID: 999}, true, false); err != nil || failID <= 0 {
		t.Fatalf("详情查询失败时不应阻断新建订阅: id=%d err=%v", failID, err)
	}

	// 2. 验证 HandleIngestEvent 高画质洗版成功：先入库 1080p WEB-DL，再洗版为 2160p REMUX + Atmos + 中字
	lowRel, _ := domain.NewMediaRelPath("国产剧/三体 (2024)/Season 01/三体 - S01E01 - 1080p.WEB-DL.mkv")
	if err := database.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
		StorageSlug:  "local",
		MediaKey:     lowRel.String(),
		MediaRelPath: lowRel.String(),
		ProbeStatus:  "ready",
		Streams: []domain.MediaStream{
			{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080},
			{Type: "Audio", Codec: "aac", Channels: 2},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sc.HandleIngestEvent(ctx, TransferCompleteEventPayload{
		SubscribeID:  subID,
		Season:       1,
		Episodes:     []int{1},
		MediaRelPath: lowRel,
	}); err != nil {
		t.Fatal(err)
	}
	afterLow, _ := subRepo.GetSubscribe(ctx, subID)
	lowPri := afterLow.EpisodePriority["1"]
	if afterLow.ExistingRelPaths[1] != lowRel.String() || lowPri <= 0 {
		t.Fatalf("首次低画质入库基线异常: rel=%q pri=%d", afterLow.ExistingRelPaths[1], lowPri)
	}

	// 洗版高画质 4K REMUX + Atmos + 中字入库同集 E01
	highRel, _ := domain.NewMediaRelPath("国产剧/三体 (2024)/Season 01/三体 - S01E01 - 2160p.REMUX.mkv")
	if err := database.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
		StorageSlug:  "local",
		MediaKey:     highRel.String(),
		MediaRelPath: highRel.String(),
		ProbeStatus:  "ready",
		Streams: []domain.MediaStream{
			{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160},
			{Type: "Audio", Codec: "truehd", Title: "TrueHD Atmos 7.1"},
			{Type: "Subtitle", Codec: "ass", Language: "chi", Title: "简体特效"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sc.HandleIngestEvent(ctx, TransferCompleteEventPayload{
		SubscribeID:  subID,
		Season:       1,
		Episodes:     []int{1},
		MediaRelPath: highRel,
	}); err != nil {
		t.Fatal(err)
	}
	afterHigh, _ := subRepo.GetSubscribe(ctx, subID)
	highPri := afterHigh.EpisodePriority["1"]
	if afterHigh.ExistingRelPaths[1] != highRel.String() {
		t.Fatalf("高画质洗版后 ExistingRelPaths[1] 应更新为新路径，实际=%q", afterHigh.ExistingRelPaths[1])
	}
	if highPri <= lowPri || afterHigh.CurrentPriority != highPri {
		t.Fatalf("高画质洗版后应以真实 MediaInfo 重算更新 EpisodePriority 与 CurrentPriority: low=%d high=%d cur=%d", lowPri, highPri, afterHigh.CurrentPriority)
	}
}

type cloudMoveStatStub struct {
	statSize int64
}

func (s *cloudMoveStatStub) UploadToCloud(_ context.Context, _, _, p string) (*CloudUploadResult, error) {
	return &CloudUploadResult{CloudPath: p}, nil
}
func (s *cloudMoveStatStub) RenameCloudFile(_ context.Context, _, _, _ string) error { return nil }
func (s *cloudMoveStatStub) MoveCloudFile(_ context.Context, _, fid, targetDir string) (*CloudUploadResult, error) {
	return &CloudUploadResult{
		RemoteFileID: fid,
		PickCode:     "pc-moved",
		CloudPath:    targetDir + "/moved.mkv",
	}, nil
}
func (s *cloudMoveStatStub) StatCloudPath(_ context.Context, _, _ string) (*CloudFileStat, error) {
	return &CloudFileStat{RemoteFileID: "fid-1", Size: s.statSize}, nil
}
func (s *cloudMoveStatStub) DeleteCloudFile(_ context.Context, _, _, _ string, _ bool) error {
	return nil
}

func TestCloud115MoveSizeBackfillEpisodeGroupAndSeasonZeroHistory(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(tmpDir, "cloud_move_size.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	const realBytes = int64(2147483648)
	tc := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "media"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:    &cloudMoveStatStub{statSize: realBytes},
		StrmWriter:   &mockStrmWriter{},
		StrmStore:    database,
		HistoryStore: NewDBTransferHistoryStore(database),
	})

	rel, err := domain.NewMediaRelPath("日韩剧/测试剧集 (2024)/Season 00/测试剧集 - S00E00 - 1080p.mkv")
	if err != nil {
		t.Fatal(err)
	}
	out, err := tc.Execute(ctx, TransferTask{
		SrcStorage:      "u115",
		SrcPath:         "/BT/test.mkv",
		SrcRemoteFileID: "fid-src-1",
		DestStorage:     "u115",
		StorageSlug:     "u115",
		MediaRelPath:    rel,
		Mode:            TransferModeCloud115Move,
		Media:           &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "测试剧集", Year: "2024", TMDBID: 71446},
		Season:          0,
		HasSeason:       true,
		Episodes:        []int{0},
		EpisodeGroup:    "5ae0275b0e0a26156c00de9f",
	})
	if err != nil || !out.Status {
		t.Fatalf("cloud_rename_move 失败: out=%+v err=%v", out, err)
	}

	rows, total, err := database.ListTransferHistory(ctx, "", nil, 1, 10)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("查询历史失败: total=%d err=%v", total, err)
	}
	r := rows[0]
	if r.Size != realBytes {
		t.Fatalf("cloud_rename_move 应回填 115 云端真实字节数 %d，实际=%d (src=%+v dest=%+v)", realBytes, r.Size, r.SrcFileItem, r.DestFileItem)
	}
	if r.Seasons != "S00" || r.Episodes != "E00" {
		t.Fatalf("S00/E00 应精确写入历史，实际 seasons=%q episodes=%q", r.Seasons, r.Episodes)
	}
	if r.EpisodeGroup != "5ae0275b0e0a26156c00de9f" {
		t.Fatalf("episode_group 应写入历史，实际=%q", r.EpisodeGroup)
	}

	// 验证云端同目录伴生字幕采集与防撞车命名
	cloudComps := CollectCloudCompanionFiles(
		"/media/Test/_inbox/Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.mkv",
		"沙丘2 (2024) - [1080p].mkv",
		[]CloudCompanionEntry{
			{Name: "Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.mkv", RemoteFileID: "fid-vid", Size: realBytes},
			{Name: "Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.sc.ass", RemoteFileID: "fid-sub-sc", Path: "/media/Test/_inbox/Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.sc.ass"},
			{Name: "Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.srt", RemoteFileID: "fid-sub-srt"},
			{Name: "OtherMovie.2024.sc.ass", RemoteFileID: "fid-other"},
		},
		make(map[string]bool),
	)
	if len(cloudComps) != 2 {
		t.Fatalf("期望精确匹配 2 个云端伴生字幕，实际=%+v", cloudComps)
	}
	if cloudComps[0].RemoteFileID != "fid-sub-sc" || cloudComps[0].TargetName != "沙丘2 (2024) - [1080p].sc.ass" {
		t.Fatalf("云端伴生字幕目标名或 FileID 异常: %+v", cloudComps[0])
	}
}


