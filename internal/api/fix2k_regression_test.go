package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func TestFix2K_RssSitesEmptyConfigAndSubscribeProgressAndSanitize(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3801,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "api_fix2k.db"),
		DBWALEnable:                      true,
		SecretKey:                        "fix2k_api_secret_key_001",
		ResourceSecretKey:                "fix2k_api_res_secret_001",
		APIToken:                         "fix2k_api_token_001",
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
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	var rssHits atomic.Int32
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rssHits.Add(1)
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>MockRSS</title></channel></rss>`))
	}))
	defer rssSrv.Close()

	// 插入一条带 RSS 地址的公开活跃站点
	if _, err := database.Exec(ctx, `
		INSERT INTO site (name, domain, url, rss, pri, public, is_active)
		VALUES ('MockPub', 'mockpub.local', ?, ?, 1, 1, 1)`,
		rssSrv.URL, rssSrv.URL+"/rss.xml",
	); err != nil {
		t.Fatal(err)
	}

	reg, err := indexer.NewBundleRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	siteRepo := chain.NewDBSiteRepository(database)
	siteChain := chain.NewSiteChain(reg, nil, nil, nil, siteRepo)
	subRepo := chain.NewDBSubscribeRepository(database)
	subChain := chain.NewSubscribeChain(chain.SubscribeChainDeps{
		Repo:       subRepo,
		Recognizer: engine,
		Events:     bus,
	})

	srv := api.NewServer(api.Dependencies{
		Config:         cfgMgr,
		DB:             database,
		Logs:           logMgr,
		Cache:          cache.NewShardedLRU(128, 4),
		Bus:            bus,
		Auth:           authSvc,
		Recognizer:     engine,
		SiteChain:      siteChain,
		SubscribeRepo:  subRepo,
		SubscribeChain: subChain,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 创建一条包含敏感 URL 的订阅用于同时校验 RssSites=[]、progress 重建及 PageURL/Enclosure 脱敏
	subID, err := subRepo.CreateSubscribe(ctx, &chain.SubscribeRecord{
		Name:              "进度与脱敏校验剧",
		Year:              "2026",
		Type:              domain.MediaTypeTV,
		TMDBID:            920001,
		Season:            1,
		TotalEpisode:      4,
		StartEpisode:      1,
		CompletedEpisodes: []int{1, 2},
		LackEpisode:       2,
		MissingEpisodes:   map[string][]int{"1": {3, 4}},
		State:             chain.SubscribeStateRunning,
		DecisionSummary: &chain.SubscribeDecisionHistory{
			Rounds: []chain.DecisionRoundSummary{{
				RoundID: "r1",
				Candidates: []chain.CandidateDecisionRecord{{
					CandidateID: "c1",
					Title:       "TestShow.S01E03.1080p",
					Enclosure:   "https://mockpub.local/dl.php?id=1&passkey=PASSKEY_XYZ",
					PageURL:     "https://mockpub.local/details.php?id=1&authkey=AUTHKEY_XYZ",
					Outcome:     "rejected_l1",
				}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 显式配置 RssSites=[]，调 /api/v1/subscribe/refresh 必须跳过所有站点 RSS 请求
	if err := database.SetConfig(ctx, "RssSites", []any{}); err != nil {
		t.Fatal(err)
	}
	resp, body := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/refresh", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/subscribe/refresh 返回非 200: %d body=%s", resp.StatusCode, string(body))
	}
	if got := rssHits.Load(); got != 0 {
		t.Fatalf("RssSites=[] 时应跳过 RSS 抓取 (0 次请求)，实际命中 %d 次", got)
	}

	// 2. 删除 RssSites（未配置态）后再次调 /api/v1/subscribe/refresh，应正常回退扫描活跃 RSS 站点
	if _, err := database.Exec(ctx, `DELETE FROM systemconfig WHERE key = 'RssSites'`); err != nil {
		t.Fatal(err)
	}
	resp2, body2 := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/refresh", tok, nil)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("删除 RssSites 后 /subscribe/refresh 失败: %d body=%s", resp2.StatusCode, string(body2))
	}
	if got := rssHits.Load(); got == 0 {
		t.Fatalf("未配置 RssSites 时应默认扫描活跃站点 RSS，实际 0 次请求")
	}

	// 3. 验证决策记录接口对 Enclosure 与 PageURL 同时脱敏
	_, decRaw := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/"+itoa64(subID)+"/decisions", tok, nil)
	if strings.Contains(string(decRaw), "PASSKEY_XYZ") || strings.Contains(string(decRaw), "AUTHKEY_XYZ") {
		t.Fatalf("decisions 接口存在敏感凭据泄漏: %s", string(decRaw))
	}

	// 4. clear-progress 必须清空 CompletedEpisodes 并完整重建 MissingEpisodes={"1":[1,2,3,4]}
	_, clrRaw := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/subscribe/"+itoa64(subID)+"/clear-progress", tok, nil)
	var clrResp struct {
		Success bool                  `json:"success"`
		Data    chain.SubscribeRecord `json:"data"`
	}
	if err := json.Unmarshal(clrRaw, &clrResp); err != nil || !clrResp.Success {
		t.Fatalf("clear-progress 解析失败: err=%v body=%s", err, string(clrRaw))
	}
	if clrResp.Data.LackEpisode != 4 || len(clrResp.Data.MissingEpisodes["1"]) != 4 {
		t.Fatalf("clear-progress 未完整重建 MissingEpisodes: lack=%d missing=%v", clrResp.Data.LackEpisode, clrResp.Data.MissingEpisodes)
	}

	// 5. recompute-progress：写入已完成集 [1, 3] 但缺集滞后时，recompute 必须重建 MissingEpisodes={"1":[2,4]}
	loaded, _ := subRepo.GetSubscribe(ctx, subID)
	loaded.CompletedEpisodes = []int{1, 3}
	loaded.MissingEpisodes = map[string][]int{"1": {1, 2, 3, 4}}
	if err := subRepo.SaveSubscribe(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	_, recRaw := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/subscribe/"+itoa64(subID)+"/recompute-progress", tok, nil)
	var recResp struct {
		Success bool                  `json:"success"`
		Data    chain.SubscribeRecord `json:"data"`
	}
	if err := json.Unmarshal(recRaw, &recResp); err != nil || !recResp.Success {
		t.Fatalf("recompute-progress 解析失败: err=%v body=%s", err, string(recRaw))
	}
	m1 := recResp.Data.MissingEpisodes["1"]
	if recResp.Data.LackEpisode != 2 || len(m1) != 2 || m1[0] != 2 || m1[1] != 4 {
		t.Fatalf("recompute-progress 未同步重建 MissingEpisodes，期望 [2 4]，实际 lack=%d missing=%v", recResp.Data.LackEpisode, recResp.Data.MissingEpisodes)
	}

	// 6. 验证 clear-progress 同步释放内存 in_flight 租约（防重搜时被旧租约锁死）
	subChain.AddSubscribe(ctx, &chain.SubscribeRecord{ID: subID}, true, false)
	_, err = subChain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
		{
			Torrent: domain.TorrentInfo{
				Title:     "进度与脱敏校验剧.S01E02.1080p",
				Enclosure: "magnet:?xt=urn:btih:leasecheck02",
			},
			Decision: &domain.FilterDecision{Passed: true, TierCount: 1, EncodedPriority: 2500},
		},
	})
	_ = err
	_, _ = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/subscribe/"+itoa64(subID)+"/clear-progress", tok, nil)
	for _, l := range subChain.ActiveLeasesSnapshot() {
		if l.Key.SubscribeID == subID {
			t.Fatalf("clear-progress 后不应再残留订阅 %d 的内存 in_flight 租约: %+v", subID, l)
		}
	}
}

func itoa64(v int64) string {
	return strconv.FormatInt(v, 10)
}
