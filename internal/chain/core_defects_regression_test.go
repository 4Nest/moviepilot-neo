package chain

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

type flakyRSSDispatcher struct {
	mu           sync.Mutex
	failNext     bool
	failErr      error
	dispatched   []string
	dispatchedBy map[int64][]string
}

func (d *flakyRSSDispatcher) DispatchDownload(_ context.Context, sub *SubscribeRecord, torrent domain.TorrentInfo, _ string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failNext {
		if d.failErr != nil {
			return "", d.failErr
		}
		return "", errors.New("http 503 downloader offline")
	}
	d.dispatched = append(d.dispatched, torrent.Title)
	if d.dispatchedBy == nil {
		d.dispatchedBy = make(map[int64][]string)
	}
	d.dispatchedBy[sub.ID] = append(d.dispatchedBy[sub.ID], torrent.Title)
	return "hash-" + torrent.InfoHash, nil
}

func (d *flakyRSSDispatcher) CancelDownload(_ context.Context, _, _ string, _ bool) error {
	return nil
}

func (d *flakyRSSDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

func newRSSRegressionSubscribeChain(t *testing.T, nowPtr *time.Time, disp *flakyRSSDispatcher) (*SubscribeChain, *DBSubscribeRepository, *db.DB) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "rss_seen.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	repo := NewDBSubscribeRepository(database)
	s1, e1 := 1, 1
	rec := &unraidAuditStubRecognizer{
		parseFn: func(title, _ string) *domain.ParsedMedia {
			return &domain.ParsedMedia{
				Title:        "Frieren",
				Type:         domain.MediaTypeTV,
				BeginSeason:  &s1,
				BeginEpisode: &e1,
				EpisodeList:  []int{1},
			}
		},
	}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Recognizer: rec,
		Filter:     &unraidAuditPassFilter{},
		Dispatcher: disp,
		NowFunc:    func() time.Time { return *nowPtr },
	})
	return sc, repo, database
}

// TestUnraidAudit_ProcessRSSBatch_TransientDispatchFailureAndTTL 验证 P1-2：
// 1. 下载器离线/5xx 等临时推送失败时绝不写入 seen，下载器恢复后下一轮 RSS 立刻补推成功；
// 2. 推送成功后写入该订阅的 seen，在 TTL 内不重复触发；
// 3. 超过 6h TTL 后缓存自动过期。
func TestUnraidAudit_ProcessRSSBatch_TransientDispatchFailureAndTTL(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	disp := &flakyRSSDispatcher{failNext: true, failErr: errors.New("connection refused: qBittorrent offline")}
	sc, repo, _ := newRSSRegressionSubscribeChain(t, &now, disp)

	subID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:            "Frieren",
		Type:            domain.MediaTypeTV,
		TMDBID:          209867,
		Season:          1,
		TotalEpisode:    12,
		LackEpisode:     12,
		MissingEpisodes: map[string][]int{"1": {1, 2, 3}},
		State:           SubscribeStateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	tor := domain.TorrentInfo{
		Title:    "Frieren.S01E01.1080p.WEB-DL.H265-TEST",
		InfoHash: "aabbccddeeff00112233445566778899aabbccdd",
		SiteName: "TestSite",
	}

	// 第 1 轮：下载器离线，推送失败，绝不能写入 seen
	n1, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor})
	if err != nil {
		t.Fatalf("第 1 轮 ProcessRSSBatch 异常: %v", err)
	}
	if n1 != 0 {
		t.Fatalf("下载器离线时应返回 0，实际=%d", n1)
	}

	// 第 2 轮：下载器恢复在线，同一 RSS 种子必须立刻补推成功！
	disp.mu.Lock()
	disp.failNext = false
	disp.mu.Unlock()

	n2, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor})
	if err != nil {
		t.Fatalf("第 2 轮 ProcessRSSBatch 异常: %v", err)
	}
	if n2 != 1 {
		t.Fatalf("下载器恢复后应立刻补推成功 (selected=1)，实际=%d", n2)
	}
	if len(disp.dispatchedBy[subID]) != 1 {
		t.Fatalf("期望订阅 %d 推送 1 次，实际=%d", subID, len(disp.dispatchedBy[subID]))
	}

	// 第 3 轮：已在 seen 中（TTL 6h 内），不再重复评估推送
	n3, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor})
	if err != nil || n3 != 0 {
		t.Fatalf("TTL 内重复 RSS 应跳过，实际 n=%d err=%v", n3, err)
	}

	// 验证 TTL 6h 过期后 seen 自动释放（释放租约后可重新评估）
	sc.ReleaseLeasesBySubscribeID(subID)
	now = now.Add(DefaultRSSSeenTTL + time.Minute)
	n4, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor})
	if err != nil || n4 != 1 {
		t.Fatalf("超过 6h TTL 后 seen 应自动失效并允许重评，实际 n=%d err=%v", n4, err)
	}
}

// TestUnraidAudit_ProcessRSSBatch_PerSubscribeIsolationPauseResumeAndRuleChange 验证 P1-2：
// 1. 按订阅 (subID, fp) 隔离：订阅 B 消费后绝不阻塞暂停中的订阅 A；
// 2. 订阅 A 从 S 恢复 R 后，同条 RSS 立刻补推；
// 3. 规则过滤导致确定性跳过写入 seen 后，修改规则或调用 InvalidateRSSSeenForSubscribe 均可立即重新评估。
func TestUnraidAudit_ProcessRSSBatch_PerSubscribeIsolationPauseResumeAndRuleChange(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	disp := &flakyRSSDispatcher{}
	sc, repo, database := newRSSRegressionSubscribeChain(t, &now, disp)

	subAID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:            "Frieren",
		Type:            domain.MediaTypeTV,
		TMDBID:          209867,
		Season:          1,
		Sites:           []int64{1},
		TotalEpisode:    12,
		LackEpisode:     12,
		MissingEpisodes: map[string][]int{"1": {1}},
		State:           SubscribeStatePaused,
	})
	if err != nil {
		t.Fatal(err)
	}
	subBID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:            "Frieren",
		Type:            domain.MediaTypeTV,
		TMDBID:          209867,
		Season:          1,
		Sites:           []int64{2},
		TotalEpisode:    12,
		LackEpisode:     12,
		MissingEpisodes: map[string][]int{"1": {1}},
		State:           SubscribeStateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	tor := domain.TorrentInfo{
		Title:    "Frieren.S01E01.1080p.WEB-DL.H265-SUBA",
		InfoHash: "11223344556677889900aabbccddeeff11223344",
		SiteName: "SiteBoth",
	}

	// 第 1 轮：B(R) 推送成功，A(S) 跳过且不写 seen
	n1, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor})
	if err != nil || n1 != 1 {
		t.Fatalf("第 1 轮应仅 B 推送成功，实际 n=%d err=%v", n1, err)
	}
	if len(disp.dispatchedBy[subBID]) != 1 || len(disp.dispatchedBy[subAID]) != 0 {
		t.Fatalf("第 1 轮推送归属错误: A=%d B=%d", len(disp.dispatchedBy[subAID]), len(disp.dispatchedBy[subBID]))
	}

	// 将 A 从暂停 S 恢复为 R，再次送入相同 RSS 条目：A 必须立刻命中推送！
	if err := database.UpdateSubscribeState(ctx, subAID, SubscribeStateRunning); err != nil {
		t.Fatal(err)
	}
	n2, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor})
	if err != nil || n2 != 1 {
		t.Fatalf("A 从 S 恢复 R 后应立即命中推送，实际 n=%d err=%v", n2, err)
	}
	if len(disp.dispatchedBy[subAID]) != 1 {
		t.Fatalf("期望 A 推送 1 次，实际=%d", len(disp.dispatchedBy[subAID]))
	}

	// 验证规则变更自动清理 seen：创建一条 Include 严格不匹配的订阅 C -> 第 1 轮被规则跳过写入 seen -> 放宽 Include 后第 2 轮立即推送
	subCID, err := repo.CreateSubscribe(ctx, &SubscribeRecord{
		Name:            "Frieren",
		Type:            domain.MediaTypeTV,
		TMDBID:          209867,
		Season:          1,
		Sites:           []int64{3},
		Include:         "MUST_NOT_MATCH_REGEX",
		TotalEpisode:    12,
		LackEpisode:     12,
		MissingEpisodes: map[string][]int{"1": {1}},
		State:           SubscribeStateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	tor2 := domain.TorrentInfo{
		Title:    "Frieren.S01E01.2160p.WEB-DL.H265-SUBC",
		InfoHash: "99887766554433221100ffeeddccbbaa99887766",
		SiteName: "SiteC",
	}
	// 放行前先确保 A/B 已在途或忽略，重点验证 C
	_, _ = sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor2})
	if len(disp.dispatchedBy[subCID]) != 0 {
		t.Fatalf("Include 不匹配时 C 不应推送，实际=%d", len(disp.dispatchedBy[subCID]))
	}
	// 修改 C 的 Include 规则为空并保存
	subC, err := repo.GetSubscribe(ctx, subCID)
	if err != nil {
		t.Fatal(err)
	}
	subC.Include = ""
	if err := repo.SaveSubscribe(ctx, subC); err != nil {
		t.Fatal(err)
	}
	_, _ = sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{tor2})
	if len(disp.dispatchedBy[subCID]) != 1 {
		t.Fatalf("修改 C 的 Include 规则后应自动失效 seen 并立即推送，实际=%d", len(disp.dispatchedBy[subCID]))
	}

	// 验证显式 InvalidateRSSSeenForSubscribe(subCID)
	removed := sc.InvalidateRSSSeenForSubscribe(subCID)
	if removed == 0 {
		t.Fatalf("InvalidateRSSSeenForSubscribe 应清理出至少 1 条缓存，实际=%d", removed)
	}
}

// TestUnraidAudit_FindDuplicateSubscribe_DisjointSitesWithExternalID 验证 P3-1：
// 有外部 TMDB ID 时，若新旧订阅均显式指定非空 Sites 且互不相交，允许分站双订阅共存；
// 若存在交集或任一方为空（全站），则继续防重拦截。
func TestUnraidAudit_FindDuplicateSubscribe_DisjointSitesWithExternalID(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	sc, _, _ := newRSSRegressionSubscribeChain(t, &now, &flakyRSSDispatcher{})

	id1, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "Frieren",
		Type:         domain.MediaTypeTV,
		TMDBID:       209867,
		Season:       1,
		Sites:        []int64{1, 2},
		TotalEpisode: 12,
	}, true, false)
	if err != nil || id1 <= 0 {
		t.Fatalf("创建首个订阅失败: id=%d err=%v", id1, err)
	}

	// 1. 显式互不相交站点 [3, 4] -> 允许共存，返回全新 ID
	id2, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:         "Frieren",
		Type:         domain.MediaTypeTV,
		TMDBID:       209867,
		Season:       1,
		Sites:        []int64{3, 4},
		TotalEpisode: 12,
	}, true, false)
	if err != nil || id2 <= 0 || id2 == id1 {
		t.Fatalf("同片显式互不相交站点应允许共存返回新 ID，实际 id1=%d id2=%d err=%v", id1, id2, err)
	}

	// 2. 与已有订阅存在交集站点 [2, 5] -> 必须判重返回已存在订阅 id1
	dupOverlap, err := sc.findDuplicateSubscribe(ctx, &SubscribeRecord{
		Name:   "Frieren",
		Type:   domain.MediaTypeTV,
		TMDBID: 209867,
		Season: 1,
		Sites:  []int64{2, 5},
	})
	if err != nil || dupOverlap == nil || dupOverlap.ID != id1 {
		t.Fatalf("存在站点交集应判重命中 id1=%d，实际=%+v err=%v", id1, dupOverlap, err)
	}

	// 3. 新订阅未指定站点（全站 nil）-> 必须判重命中
	dupAll, err := sc.findDuplicateSubscribe(ctx, &SubscribeRecord{
		Name:   "Frieren",
		Type:   domain.MediaTypeTV,
		TMDBID: 209867,
		Season: 1,
		Sites:  nil,
	})
	if err != nil || dupAll == nil {
		t.Fatalf("未指定站点的全站订阅应判重命中，实际=%+v err=%v", dupAll, err)
	}
}

type memCCSiteRepo struct {
	mu      sync.Mutex
	sites   []indexer.RuntimeSiteConfig
	updated map[int64]string
}

func (r *memCCSiteRepo) ListActiveSites(_ context.Context) ([]indexer.RuntimeSiteConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := make([]indexer.RuntimeSiteConfig, len(r.sites))
	copy(cp, r.sites)
	return cp, nil
}

func (r *memCCSiteRepo) UpdateSiteCredentials(_ context.Context, siteID int64, cookie, ua string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.updated == nil {
		r.updated = make(map[int64]string)
	}
	r.updated[siteID] = cookie
	for i := range r.sites {
		if r.sites[i].ID == siteID {
			r.sites[i].Cookie = cookie
			if ua != "" {
				r.sites[i].UA = ua
			}
		}
	}
	return nil
}

func (r *memCCSiteRepo) SaveSiteUserData(_ context.Context, _ *indexer.SiteUserData) error {
	return nil
}

func startMockCookieCloudServer(t *testing.T, uuid, password string, domainCookies map[string]string) *httptest.Server {
	t.Helper()
	cookieData := make(map[string][]map[string]string, len(domainCookies))
	for dom, kv := range domainCookies {
		cookieData[dom] = []map[string]string{
			{"domain": "." + dom, "name": "uid", "value": kv},
		}
	}
	plainObj := map[string]any{
		"cookie_data": cookieData,
		"user_agent":  "Mozilla/5.0 TestCC",
	}
	plainBytes, err := json.Marshal(plainObj)
	if err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum([]byte(uuid + "-" + password))
	passphrase := []byte(hex.EncodeToString(sum[:])[:16])
	enc, err := indexer.EncryptCryptoJSAESCBC(plainBytes, passphrase, []byte("12345678"))
	if err != nil {
		t.Fatal(err)
	}
	envBytes, _ := json.Marshal(map[string]string{"encrypted": enc, "user_agent": "Mozilla/5.0 TestCC"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get/"+uuid {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(envBytes)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestSiteChain_SyncCookieCloudWithOptions 验证战线 C：
// 1. Blacklist 跳过命中域名（含子域名匹配）；
// 2. OnlyOnInvalid=true 时：空 Cookie、哨兵存在错误/熔断的站点覆盖更新，健康站点保留原 Cookie；
// 3. OnlyOnInvalid=false 时：非黑名单健康站点也会被直接覆盖更新。
func TestSiteChain_SyncCookieCloudWithOptions(t *testing.T) {
	ctx := context.Background()
	uuid, pass := "cc-uuid-test", "cc-pass-test"
	ccSrv := startMockCookieCloudServer(t, uuid, pass, map[string]string{
		"blocked.example.com": "new_blocked",
		"healthy.example.com": "new_healthy",
		"broken.example.com":  "new_broken",
		"empty.example.com":   "new_empty",
	})

	repo := &memCCSiteRepo{
		sites: []indexer.RuntimeSiteConfig{
			{ID: 1, Name: "Blocked", Domain: "sub.blocked.example.com", URL: "https://sub.blocked.example.com", Cookie: "old_blocked", UA: "OldUA", IsActive: true},
			{ID: 2, Name: "Healthy", Domain: "healthy.example.com", URL: "https://healthy.example.com", Cookie: "old_healthy", UA: "OldUA", IsActive: true},
			{ID: 3, Name: "Broken", Domain: "broken.example.com", URL: "https://broken.example.com", Cookie: "old_broken", UA: "OldUA", IsActive: true},
			{ID: 4, Name: "Empty", Domain: "empty.example.com", URL: "https://empty.example.com", Cookie: "", UA: "", IsActive: true},
		},
	}
	sentinel := indexer.NewSiteHealthSentinel(nil)
	// 让 broken.example.com 处于哨兵失败状态
	sentinel.RecordFailure(ctx, "broken.example.com", "401 unauthorized", true)

	// registry/userdata 为 nil 时，TestSiteLiveness 对非空 Cookie 返回 true（健康）
	sc := NewSiteChain(nil, nil, sentinel, nil, repo)
	sc.SetHTTPClient(ccSrv.Client())

	cfg := indexer.CookieCloudConfig{
		ServerURL: ccSrv.URL,
		UUID:      uuid,
		Password:  pass,
	}

	// 场景 1：OnlyOnInvalid=true + Blacklist=["blocked.example.com"]
	rep1, err := sc.SyncCookieCloudWithOptions(ctx, cfg, CookieCloudSyncOptions{
		Blacklist:     []string{"blocked.example.com"},
		OnlyOnInvalid: true,
	})
	if err != nil {
		t.Fatalf("SyncCookieCloudWithOptions(OnlyOnInvalid=true) 失败: %v", err)
	}
	if _, hitBlocked := repo.updated[1]; hitBlocked {
		t.Fatalf("黑名单子域名站点不应被同步更新")
	}
	if _, hitHealthy := repo.updated[2]; hitHealthy {
		t.Fatalf("OnlyOnInvalid=true 时健康站点不应被覆盖")
	}
	if repo.updated[3] != "uid=new_broken" {
		t.Fatalf("哨兵熔断/失效站点应被覆盖更新，实际=%q", repo.updated[3])
	}
	if repo.updated[4] != "uid=new_empty" {
		t.Fatalf("空 Cookie 站点应被覆盖更新，实际=%q", repo.updated[4])
	}
	if len(rep1.SkippedHealthy) != 1 || rep1.SkippedHealthy[0] != "healthy.example.com" {
		t.Fatalf("期望 healthy.example.com 计入 SkippedHealthy，实际=%+v", rep1)
	}

	// 场景 2：OnlyOnInvalid=false + Blacklist=["blocked.example.com"] -> 健康站也被覆盖，黑名单站仍跳过
	repo.updated = nil
	_, err = sc.SyncCookieCloudWithOptions(ctx, cfg, CookieCloudSyncOptions{
		Blacklist:     []string{"blocked.example.com"},
		OnlyOnInvalid: false,
	})
	if err != nil {
		t.Fatalf("SyncCookieCloudWithOptions(OnlyOnInvalid=false) 失败: %v", err)
	}
	if _, hitBlocked := repo.updated[1]; hitBlocked {
		t.Fatalf("OnlyOnInvalid=false 时黑名单站点仍必须跳过")
	}
	if repo.updated[2] != "uid=new_healthy" {
		t.Fatalf("OnlyOnInvalid=false 时健康站点应被覆盖更新，实际=%q", repo.updated[2])
	}
}
