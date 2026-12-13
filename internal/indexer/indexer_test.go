package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type memConfigStore struct {
	mu   sync.RWMutex
	data map[string]any
}

func newMemConfigStore() *memConfigStore {
	return &memConfigStore{data: make(map[string]any)}
}

func (s *memConfigStore) GetConfig(_ context.Context, key string) (any, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok, nil
}

func (s *memConfigStore) SetConfig(_ context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
	return nil
}

func (s *memConfigStore) ListConfigs(_ context.Context) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make(map[string]any, len(s.data))
	for k, v := range s.data {
		cp[k] = v
	}
	return cp, nil
}

type memEventPublisher struct {
	mu     sync.Mutex
	events []domain.Event
}

func (p *memEventPublisher) Publish(_ context.Context, eventType domain.EventType, payload any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, domain.Event{Type: eventType, Payload: payload, Timestamp: time.Now()})
}

func (p *memEventPublisher) DispatchChain(_ context.Context, eventType domain.EventType, payload any) (*domain.ChainEvent, error) {
	return &domain.ChainEvent{Event: domain.Event{Type: eventType, Payload: payload}}, nil
}

func TestEmbeddedBundleAndHotOverlaySHA256(t *testing.T) {
	tmpDir := t.TempDir()
	reg, err := NewBundleRegistry(tmpDir)
	if err != nil {
		t.Fatalf("加载内嵌 sites bundle 失败: %v", err)
	}

	authSites := reg.GetAuthSites()
	if len(authSites) < 40 {
		t.Fatalf("期望 >=40 个可认证站点，实际 %d", len(authSites))
	}
	indexSites := reg.GetIndexSites()
	if len(indexSites) < 190 {
		t.Fatalf("期望 >=190 个索引站点，实际 %d", len(indexSites))
	}

	// 未认证 (authLevel=1) 时：公开站可读，私有站被拦
	if _, ok := reg.ResolveSite("mikanani.me", 1, nil); !ok {
		t.Fatal("未认证时公开站 mikanani.me 应可访问")
	}
	if _, ok := reg.ResolveSite("audiences.me", 1, nil); ok {
		t.Fatal("未认证时私有站 audiences.me 不应解锁")
	}
	if rs, ok := reg.ResolveSite("audiences.me", 2, nil); !ok || rs.Def.Torrents == nil {
		t.Fatal("认证后私有站 audiences.me 应解锁并继承 NexusPhp 声明式模板")
	}

	// 测试 SHA-256 校验通过与篡改拒载
	sitesDir := filepath.Join(tmpDir, "sites")
	if err := os.MkdirAll(sitesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hotJSON := []byte(`{"version":"1.0.9","supplements":{"neotest.pt":{"id":"neotest","name":"NeoTest","domain":"neotest.pt","url":"https://neotest.pt/","public":true,"parser":"NexusPhp","schema":"NexusPhp"}}}`)
	sum := sha256.Sum256(hotJSON)
	badManifest := []byte(`{"version":"1.0.9","files":{"neo.sites.json":"0000000000000000000000000000000000000000000000000000000000000000"}}`)
	_ = os.WriteFile(filepath.Join(sitesDir, "neo.sites.json"), hotJSON, 0o600)
	_ = os.WriteFile(filepath.Join(sitesDir, "manifest.json"), badManifest, 0o600)
	reg.ReloadHotOverlay()
	if _, ok := reg.ResolveSite("neotest.pt", 1, nil); ok {
		t.Fatal("SHA-256 校验失败的热更站点不应加载")
	}

	goodManifest := []byte(`{"version":"1.0.9","files":{"neo.sites.json":"` + hex.EncodeToString(sum[:]) + `"}}`)
	// 确保 mtime 变化触发惰性刷新
	time.Sleep(10 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(sitesDir, "manifest.json"), goodManifest, 0o600)
	reg.ReloadHotOverlay()
	if rs, ok := reg.ResolveSite("neotest.pt", 1, nil); !ok || rs.Def.Name != "NeoTest" {
		t.Fatal("SHA-256 校验通过的热更站点应成功加载")
	}
}

func TestSiteAuthReceiptGraceBackupAndDiagnostics(t *testing.T) {
	reg, err := NewBundleRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	store := newMemConfigStore()
	ev := &memEventPublisher{}
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	var diagMu sync.Mutex
	var currentDiag AuthDiagCode = DiagOK
	var backupDiag AuthDiagCode = DiagInvalidCredentials
	setDiags := func(p, b AuthDiagCode) {
		diagMu.Lock()
		currentDiag = p
		backupDiag = b
		diagMu.Unlock()
	}
	getDiags := func() (AuthDiagCode, AuthDiagCode) {
		diagMu.Lock()
		defer diagMu.Unlock()
		return currentDiag, backupDiag
	}

	mgr := NewSiteAuthManager(SiteAuthOptions{
		Registry:      reg,
		Store:         store,
		Events:        ev,
		SecretKey:     "test-secret-key-32bytes-minimum!",
		GraceDuration: 30 * 24 * time.Hour,
		NowFunc:       func() time.Time { return now },
		Verifier: func(_ context.Context, siteKey string, _ AuthSiteSpec, _ map[string]string) (AuthDiagCode, string) {
			p, b := getDiags()
			if siteKey == "audiences" {
				return p, "primary-" + string(p)
			}
			return b, "backup-" + string(b)
		},
	})

	// 1. 主站成功认证 -> 签发 30 天宽限票据 + AES-GCM 加密落盘
	res := mgr.Authenticate(context.Background(), UserSiteAuthParams{
		Site:         "audiences",
		Params:       map[string]string{"uid": "12345", "passkey": "super-secret-passkey"},
		BackupSite:   "mteam",
		BackupParams: map[string]string{"apikey": "backup-api-key"},
	})
	if !res.Success || res.AuthLevel != 2 || res.DiagCode != DiagOK || res.GraceUntil == nil {
		t.Fatalf("期望主站认证成功，实际: %+v", res)
	}

	// 验证落盘参数已 AES-GCM 加密，严禁明文存储
	rawStored, ok, _ := store.GetConfig(context.Background(), SystemConfigKeyUserSiteAuthParams)
	if !ok {
		t.Fatal("UserSiteAuthParams 未落盘")
	}
	storedJSON, _ := json.Marshal(rawStored)
	if strings.Contains(string(storedJSON), "super-secret-passkey") || !strings.Contains(string(storedJSON), encParamPrefix) {
		t.Fatalf("敏感认证参数未正确 AES-GCM 加密: %s", string(storedJSON))
	}

	// 2. 模拟重启：零阻塞 Bootstrap 验签立即解锁 auth_level=2（不等待慢网络）
	setDiags(DiagSiteMaintenance, DiagInvalidCredentials)
	bgDone := make(chan struct{}, 1)
	restarted := NewSiteAuthManager(SiteAuthOptions{
		Registry:      reg,
		Store:         store,
		Events:        ev,
		SecretKey:     "test-secret-key-32bytes-minimum!",
		GraceDuration: 30 * 24 * time.Hour,
		NowFunc:       func() time.Time { return now.Add(5 * 24 * time.Hour) },
		Verifier: func(_ context.Context, siteKey string, _ AuthSiteSpec, _ map[string]string) (AuthDiagCode, string) {
			p, b := getDiags()
			if siteKey == "audiences" {
				return p, "503 maintenance"
			}
			select {
			case bgDone <- struct{}{}:
			default:
			}
			return b, "backup fail"
		},
	})
	st := restarted.Bootstrap(context.Background())
	if !st.Authenticated || st.AuthLevel != 2 || !st.InGraceMode {
		t.Fatalf("启动验签应零阻塞解锁宽限模式: %+v", st)
	}
	// 等待 Bootstrap 后台首次复验结束，确保后续步骤无并发干扰
	restarted.WaitBackground()
	_ = bgDone

	// 3. 站点 5xx/维护 与 断网复验绝不伪掉认证
	revRes, _ := restarted.Reverify(context.Background())
	if !revRes.Success || revRes.AuthLevel != 2 || revRes.DiagCode != DiagSiteMaintenance {
		t.Fatalf("站点 5xx 维护期不应降级: %+v", revRes)
	}
	setDiags(DiagNetworkError, DiagInvalidCredentials)
	revRes2, _ := restarted.Reverify(context.Background())
	if !revRes2.Success || revRes2.AuthLevel != 2 || revRes2.DiagCode != DiagNetworkError {
		t.Fatalf("网络错误期间不应降级: %+v", revRes2)
	}

	// 4. 主站凭据吊销但备用站有效 -> 自动容灾兜底
	setDiags(DiagInvalidCredentials, DiagOK)
	revRes3, _ := restarted.Reverify(context.Background())
	if !revRes3.Success || !revRes3.UsedBackup || revRes3.AuthLevel != 2 {
		t.Fatalf("主站失效且备用站有效时应自动容灾兜底: %+v", revRes3)
	}

	// 5. 主备双双明确凭据失效 -> 必须降级为 auth_level=1 并广播告警
	setDiags(DiagInvalidCredentials, DiagRequirementNotMet)
	revRes4, _ := restarted.Reverify(context.Background())
	if revRes4.Success || revRes4.AuthLevel != 1 || revRes4.DiagCode != DiagInvalidCredentials {
		t.Fatalf("主备凭据均明确失效时必须降级: %+v", revRes4)
	}

	// 6. 验证存量 user.db 明文大写带前缀参数键（如 AUDIENCES_UID / AUDIENCES_PASSKEY）无感续验并升级加密
	legacyStore := newMemConfigStore()
	_ = legacyStore.SetConfig(context.Background(), SystemConfigKeyUserSiteAuthParams, map[string]any{
		"site": "audiences",
		"params": map[string]string{
			"AUDIENCES_UID":     "8888",
			"AUDIENCES_PASSKEY": "legacy-pk-val",
		},
	})
	var receivedUID, receivedPK string
	legacyMgr := NewSiteAuthManager(SiteAuthOptions{
		Registry:  reg,
		Store:     legacyStore,
		SecretKey: "test-secret-key-32bytes-minimum!",
		Verifier: func(_ context.Context, _ string, _ AuthSiteSpec, params map[string]string) (AuthDiagCode, string) {
			receivedUID = params["uid"]
			receivedPK = params["passkey"]
			return DiagOK, "legacy ok"
		},
	})
	lRes, _ := legacyMgr.Reverify(context.Background())
	if !lRes.Success || lRes.AuthLevel != 2 || receivedUID != "8888" || receivedPK != "legacy-pk-val" {
		t.Fatalf("存量大写带前缀参数无感续验失败: res=%+v uid=%q pk=%q", lRes, receivedUID, receivedPK)
	}
}

func TestSiteHealthSentinelCircuitAndHalfOpen(t *testing.T) {
	ev := &memEventPublisher{}
	sentinel := NewSiteHealthSentinel(ev)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	sentinel.nowFunc = func() time.Time { return now }
	sentinel.Configure(true, 3, 10*time.Minute)

	// 连续 2 次失败未触发熔断
	if sentinel.RecordFailure(context.Background(), "https://example.org/", "timeout", false) {
		t.Fatal("第 1 次普通失败不应告警")
	}
	if open, _ := sentinel.IsCircuitOpen("example.org", true); open {
		t.Fatal("未达阈值不应熔断")
	}
	sentinel.RecordFailure(context.Background(), "example.org", "timeout", false)
	// 第 3 次触发熔断并告警
	if !sentinel.RecordFailure(context.Background(), "example.org", "timeout", false) {
		t.Fatal("达到阈值应触发首次熔断告警")
	}
	if open, _ := sentinel.IsCircuitOpen("example.org", true); !open {
		t.Fatal("达到阈值后应处于熔断开启态")
	}

	// 冷却到期后：仅放行单个半开试探，第二个并发跟风请求必须拦截
	now = now.Add(11 * time.Minute)
	if open, _ := sentinel.IsCircuitOpen("example.org", true); open {
		t.Fatal("冷却到期首个试探请求应放行")
	}
	if open, _ := sentinel.IsCircuitOpen("example.org", true); !open {
		t.Fatal("半开试探期间并发跟风请求应被拦截防惊群")
	}

	// 鉴权失败立即熔断止损
	if !sentinel.RecordFailure(context.Background(), "authfail.org", "HTTP 401", true) {
		t.Fatal("鉴权失败应立即触发熔断告警")
	}
	if open, _ := sentinel.IsCircuitOpen("authfail.org", true); !open {
		t.Fatal("鉴权失败应立即进入熔断保护")
	}
}

func TestCookieCloudAESCBCAndOnlyReplaceWhenExpired(t *testing.T) {
	uuid := "demo-uuid-001"
	pass := "demo-password"
	plainJSON := `{
		"user_agent": "Mozilla/5.0 CustomCC/1.0",
		"cookie_data": {
			"healthy.pt": [
				{"domain": ".healthy.pt", "name": "c_uid", "value": "new_from_cc"},
				{"domain": ".healthy.pt", "name": "cf_clearance", "value": "cf_fresh_999"}
			],
			"expired.pt": [
				{"domain": ".expired.pt", "name": "c_uid", "value": "fresh_uid_222"},
				{"domain": ".expired.pt", "name": "cf_clearance", "value": "cf_exp_111"}
			],
			"onlycf.pt": [
				{"domain": ".onlycf.pt", "name": "cf_clearance", "value": "only_cf"}
			]
		}
	}`
	enc, err := EncryptCryptoJSAESCBC([]byte(plainJSON), deriveCookieCloudKey(uuid, pass), []byte("12345678"))
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get/"+uuid {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"encrypted": enc})
	}))
	defer srv.Close()

	cc := NewCookieCloudClient(CookieCloudConfig{
		ServerURL: srv.URL,
		UUID:      uuid,
		Password:  pass,
	}, srv.Client())

	downloaded, err := cc.Download(context.Background())
	if err != nil {
		t.Fatalf("下载解密失败: %v", err)
	}
	if _, exists := downloaded["onlycf.pt"]; exists {
		t.Fatal("仅含 cf_clearance 的站点应被过滤")
	}
	if downloaded["expired.pt"].UserAgent != "Mozilla/5.0 CustomCC/1.0" {
		t.Fatalf("未透传 CookieCloud UA: %+v", downloaded["expired.pt"])
	}

	updated := map[int64]struct{ cookie, ua string }{}
	sites := []RuntimeSiteConfig{
		{ID: 1, Domain: "healthy.pt", Cookie: "c_uid=old_still_valid", UA: "ExistingUA"},
		{ID: 2, Domain: "expired.pt", Cookie: "c_uid=dead_cookie", UA: ""},
	}
	report, err := cc.SyncOnlyWhenExpired(context.Background(), sites, func(_ context.Context, s RuntimeSiteConfig) bool {
		return s.Domain == "healthy.pt"
	}, func(_ context.Context, siteID int64, cookie, ua string) error {
		updated[siteID] = struct{ cookie, ua string }{cookie: cookie, ua: ua}
		return nil
	})
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	// 健康站点严禁覆盖原始 c_uid，仅增量补全 cf_clearance
	if !strings.Contains(updated[1].cookie, "c_uid=old_still_valid") || !strings.Contains(updated[1].cookie, "cf_clearance=cf_fresh_999") {
		t.Fatalf("健康站点 Cookie 不应被覆盖，仅可补充 cf_clearance，实际: %s", updated[1].cookie)
	}
	// 失效站点应完整替换为新 Cookie 并透传 UA
	if !strings.Contains(updated[2].cookie, "c_uid=fresh_uid_222") || updated[2].ua != "Mozilla/5.0 CustomCC/1.0" {
		t.Fatalf("失效站点应完整更新 Cookie 与 UA，实际: %+v", updated[2])
	}
	if len(report.UpdatedDomains) != 1 || report.UpdatedDomains[0] != "expired.pt" {
		t.Fatalf("同步报告异常: %+v", report)
	}
}

func TestHTMLSpiderCSSAndRSSDepth2AndSpecialSpiders(t *testing.T) {
	// 1. 测试 RSS 严格锁定 depth == 2 防 <source><title> 污染
	rssXML := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:nyaa="https://nyaa.si/xmlns/nyaa">
  <channel>
    <title>Channel Title</title>
    <item>
      <title>[ANi] Frieren - 01 [1080P][Baha][WEB-DL]</title>
      <source url="https://evil.example"><title>POLLUTED_SOURCE_TITLE</title><link>https://evil.example/bad</link></source>
      <link>https://mikanani.me/Home/Episode/123</link>
      <enclosure url="https://mikanani.me/Download/123.torrent" length="524288000" type="application/x-bittorrent" />
      <torrent xmlns="https://mikanani.me/0.1/"><contentLength>524288000</contentLength></torrent>
      <nyaa:seeders>42</nyaa:seeders>
    </item>
  </channel>
</rss>`
	rssItems, err := ParseRSSStream(strings.NewReader(rssXML), nil)
	if err != nil || len(rssItems) != 1 {
		t.Fatalf("RSS 解析失败: len=%d err=%v", len(rssItems), err)
	}
	if rssItems[0].Title != "[ANi] Frieren - 01 [1080P][Baha][WEB-DL]" {
		t.Fatalf("RSS 标题被嵌套元素污染: %q", rssItems[0].Title)
	}
	if rssItems[0].Size != 524288000 || rssItems[0].Seeders != 42 {
		t.Fatalf("RSS 大小或做种数解析异常: %+v", rssItems[0])
	}

	// 2. 测试通用 NexusPHP HTML CSS 选择器解析
	reg, _ := NewBundleRegistry("")
	rs, ok := reg.ResolveSite("audiences.me", 2, &RuntimeSiteConfig{ID: 10, Name: "Audiences", Domain: "audiences.me", URL: "https://audiences.me/"})
	if !ok {
		t.Fatal("无法解析 audiences.me")
	}
	sampleHTML := `<html><body><table class="torrents"><tbody>
	<tr>
		<td class="rowfollow">Cat</td>
		<td class="rowfollow"><table class="torrentname"><tr><td class="embedded">
			<a href="details.php?id=9981" title="Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV-Audies">Dune 2</a>
			<img class="pro_free2up" /><img class="hitandrun" />
			<br/>沙丘2 杜比视界 特效中字
			<a href="download.php?id=9981">DL</a>
			<a href="https://www.imdb.com/title/tt15239678/">IMDb</a>
		</td></tr></table></td>
		<td class="rowfollow"><span title="2026-01-01 12:00:00">1d</span></td>
		<td class="rowfollow">68.5 GB</td>
		<td class="rowfollow">120</td>
		<td class="rowfollow">15</td>
		<td class="rowfollow">300</td>
		<td class="rowfollow">Audies</td>
	</tr>
	</tbody></table></body></html>`
	sp := NewHTMLSpider(rs, nil, nil)
	parsed, err := sp.ParseHTML(sampleHTML, false)
	if err != nil || len(parsed) != 1 {
		t.Fatalf("HTML 解析失败: len=%d err=%v", len(parsed), err)
	}
	if parsed[0].DownloadVolumeFactor != 0 || parsed[0].UploadVolumeFactor != 2 || !parsed[0].HitAndRun || parsed[0].IMDBID != "tt15239678" || parsed[0].Seeders != 120 {
		t.Fatalf("HTML 字段解析不符预期: %+v", parsed[0])
	}

	// 3. 测试专站注册数量与 24 套 siteuserdata 解析器
	spiders := NewSpiderRegistry(nil, nil)
	if len(spiders.SupportedSpecialSpiders()) < 16 {
		t.Fatalf("期望至少 16 套专站/API 适配器，实际 %d", len(spiders.SupportedSpecialSpiders()))
	}
	ude := NewUserDataEngine(nil)
	if len(ude.RegisteredSchemas()) != 24 {
		t.Fatalf("期望 24 套 siteuserdata 解析器，实际 %d", len(ude.RegisteredSchemas()))
	}
	ud, err := ude.ParsePayload("MTorrent", []byte(`{"code":"0","data":{"id":"888","username":"tester","memberCount":{"uploaded":"1099511627776","downloaded":"1073741824","bonus":9876.5,"shareRate":1024}}}`), rs)
	if err != nil || ud.Username != "tester" || ud.Bonus != 9876.5 || ud.Upload != 1099511627776 {
		t.Fatalf("M-Team userdata 解析失败: %+v err=%v", ud, err)
	}
}

func TestSearchEngineEarlyStopDedupAndSSEOrder(t *testing.T) {
	var pageHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pageHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"torrents": []map[string]any{
					{
						"id":        "101",
						"name":      "Frieren.S01E01.2160p.WEB-DL.DDP5.1.H.265-TEST",
						"size":      2147483648,
						"seeders":   80,
						"info_hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					},
				},
			},
		})
	}))
	defer srv.Close()

	spiders := NewSpiderRegistry(srv.Client(), nil)
	sentinel := NewSiteHealthSentinel(nil)
	engine := NewSearchEngine(spiders, sentinel)

	siteA := &ResolvedSite{
		Def: SiteDefinition{
			ID: "rousiA", Name: "RousiA", Domain: "a.rousi.test", URL: srv.URL + "/",
			APIURL: srv.URL, Parser: "RousiPro", Schema: "RousiPro", Language: "zh",
		},
		Runtime: RuntimeSiteConfig{ID: 1, Name: "RousiA", Domain: "a.rousi.test", URL: srv.URL + "/", Token: "tok", Pri: 1},
	}
	siteB := &ResolvedSite{
		Def: SiteDefinition{
			ID: "rousiB", Name: "RousiB", Domain: "b.rousi.test", URL: srv.URL + "/",
			APIURL: srv.URL, Parser: "RousiPro", Schema: "RousiPro", Language: "zh",
		},
		Runtime: RuntimeSiteConfig{ID: 2, Name: "RousiB", Domain: "b.rousi.test", URL: srv.URL + "/", Token: "tok", Pri: 2},
	}

	var mu sync.Mutex
	var events []SSEEventType
	items := engine.Search(context.Background(), SearchRequest{
		Keywords:        []string{"Frieren", "葬送的芙莉莲"},
		MediaType:       domain.MediaTypeTV,
		Sites:           []*ResolvedSite{siteA, siteB},
		MaxPagesPerSite: 5,
		MaxConcurrency:  2,
		FlushInterval:   20 * time.Millisecond,
	}, func(ev SearchSSEEvent) {
		mu.Lock()
		events = append(events, ev.Event)
		mu.Unlock()
	})

	// 两站都返回相同 info_hash -> 双键去重后仅剩 1 条
	if len(items) != 1 {
		t.Fatalf("双键去重后期望 1 条，实际 %d", len(items))
	}
	// 每站第 1 页返回 1 条 (<100) 早停 + 首个关键词已命中早停 -> 总计仅请求 2 次（每站 1 次），绝不多翻页或搜第二关键词！
	if got := pageHits.Load(); got != 2 {
		t.Fatalf("期望早停后总请求 2 次，实际 %d 次", got)
	}
	if len(events) < 3 || events[0] != SSEEventProgress || events[len(events)-2] != SSEEventReplace || events[len(events)-1] != SSEEventDone {
		t.Fatalf("SSE 事件序列不符合 progress->append->replace->done 规范: %v", events)
	}
}

func TestAudiencesPasskeyRSSAuthAnd404Fallback(t *testing.T) {
	reg, err := NewBundleRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	authSites := reg.GetAuthSites()
	audSpec, ok := authSites["audiences"]
	if !ok {
		t.Fatal("内嵌站点包缺少 audiences 认证定义")
	}
	if !strings.Contains(audSpec.Endpoint, "torrentrss.php") || !strings.Contains(audSpec.Endpoint, "{passkey}") {
		t.Fatalf("audiences 认证端点应为标准 NexusPHP Passkey RSS，实际: %q", audSpec.Endpoint)
	}

	// 模拟远端 NexusPHP 站点：/api/v1/user/verify 返回 404，/torrentrss.php?rows=1&passkey=valid_pk 返回合法 RSS，无效 passkey 返回登录页 HTML
	var rssHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/user/verify":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 Not Found"))
		case "/torrentrss.php":
			rssHits.Add(1)
			pk := r.URL.Query().Get("passkey")
			if pk == "valid_pk" {
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>Audiences</title></channel></rss>`))
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><body><form action="takelogin.php">Invalid passkey</form></body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. 直接验证 defaultVerifyRemote 对 audiences RSS + 存量大写键 AUDIENCES_PASSKEY 校验通过
	mgr := NewSiteAuthManager(SiteAuthOptions{
		Registry:   reg,
		Store:      newMemConfigStore(),
		SecretKey:  "test-secret-key-32bytes-minimum!",
		HTTPClient: srv.Client(),
	})
	testSpec := audSpec
	testSpec.BaseURL = srv.URL
	diagOK, msgOK := mgr.defaultVerifyRemote(context.Background(), "audiences", testSpec, map[string]string{
		"AUDIENCES_UID":     "10086",
		"AUDIENCES_PASSKEY": "valid_pk",
	})
	if diagOK != DiagOK {
		t.Fatalf("合法 passkey RSS 校验应返回 DiagOK，实际: diag=%s msg=%s", diagOK, msgOK)
	}

	// 2. 验证无效 passkey 返回 HTTP 200 登录页 HTML 时严禁误放行
	diagBad, _ := mgr.defaultVerifyRemote(context.Background(), "audiences", testSpec, map[string]string{
		"AUDIENCES_UID":     "10086",
		"AUDIENCES_PASSKEY": "wrong_pk",
	})
	if diagBad != DiagInvalidCredentials {
		t.Fatalf("无效 passkey 返回登录页 HTML 应判定 DiagInvalidCredentials，实际: %s", diagBad)
	}

	// 3. 验证主 endpoint 返回 404 时，含 passkey 凭据自动回退 /torrentrss.php?rows=1&passkey={passkey}
	fallbackSpec := audSpec
	fallbackSpec.BaseURL = srv.URL
	fallbackSpec.Protocol = "nexusphp_passkey_api"
	fallbackSpec.Endpoint = "/api/v1/user/verify"
	diagFB, msgFB := mgr.defaultVerifyRemote(context.Background(), "audiences", fallbackSpec, map[string]string{
		"uid":     "10086",
		"passkey": "valid_pk",
	})
	if diagFB != DiagOK {
		t.Fatalf("主端点 404 时 passkey 协议应自动回退 torrentrss.php 并通过，实际: diag=%s msg=%s", diagFB, msgFB)
	}
	if rssHits.Load() < 3 {
		t.Fatalf("期望至少触发 3 次 torrentrss.php 校验，实际 %d", rssHits.Load())
	}
}

func TestNexus11ColumnSizeAnchorAndSiteCookieAuth(t *testing.T) {
	// 1. 验证 11 列现代 NexusPHP（如观众站带进度列与管理列）不因 nth-last-child(5) 错位
	htmlDoc := `<html><body><table class="torrents">
	<tr><td class="colhead">类型</td><td class="colhead">标题</td></tr>
	<tr>
		<td class="rowfollow torrent-type-cell">Movie</td>
		<td class="rowfollow torrents-box">
			<table class="torrentname"><tr><td class="embedded">
				<a href="details.php?id=999" title="Your Name 2016 2160p HKG UHD BluRay"><b>Your Name 2016 2160p HKG UHD BluRay</b></a>
				<br/><span>你的名字 港版原盘</span>
				<a href="download.php?id=999">dl</a>
			</td></tr></table>
		</td>
		<td class="rowfollow torrent-comments-cell">7</td>
		<td class="rowfollow torrent-time-cell"><span title="2025-11-11 22:52:53">1天</span></td>
		<td class="rowfollow torrent-size-cell">60.76<br/>GB</td>
		<td class="rowfollow torrent-seeders-cell">36</td>
		<td class="rowfollow torrent-leechers-cell">2</td>
		<td class="rowfollow torrent-completed-cell">342</td>
		<td class="rowfollow torrent-progress-cell">100%</td>
		<td class="rowfollow torrent-uploader-col">匿名</td>
		<td class="rowfollow torrent-manage-cell">-</td>
	</tr>
	</table></body></html>`

	reg, err := NewBundleRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("加载站点包失败: %v", err)
	}
	rs, ok := reg.ResolveSite("audiences.me", 2, &RuntimeSiteConfig{ID: 3, Name: "观众", Domain: "audiences.me", URL: "https://audiences.me/"})
	if !ok {
		t.Fatal("无法解析 audiences.me")
	}
	sp := NewHTMLSpider(rs, nil, nil)
	items, err := sp.ParseHTML(htmlDoc, false)
	if err != nil || len(items) != 1 {
		t.Fatalf("解析 11 列观众站失败: err=%v len=%d", err, len(items))
	}
	got := items[0]
	wantMin := int64(60 * 1024 * 1024 * 1024)
	if got.Size < wantMin {
		t.Fatalf("期望体积 >= 60GB，实际 %d", got.Size)
	}
	if got.Seeders != 36 || got.Peers != 2 || got.Grabs != 342 {
		t.Fatalf("期望 seed=36 peer=2 grabs=342，实际 seed=%d peer=%d grabs=%d", got.Seeders, got.Peers, got.Grabs)
	}
	if got.PubDate != "2025-11-11 22:52:53" {
		t.Fatalf("期望精准解析发布时间 2025-11-11 22:52:53，实际 %q", got.PubDate)
	}

	// 2. 验证 torrentrss.php 返回 403 missing rsskey 时通过同域 Cookie + userdetails 核验解锁
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/torrentrss.php":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("missing rsskey"))
		case "/userdetails.php":
			if r.Header.Get("Cookie") == "c_secure_uid=abc" && r.URL.Query().Get("id") == "10086" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("<html><body><a href='userdetails.php?id=10086'>User Profile</a>" + strings.Repeat(" ok ", 600) + "</body></html>"))
				return
			}
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewSiteAuthManager(SiteAuthOptions{
		Registry:   reg,
		SecretKey:  "cookie-verify-key",
		HTTPClient: srv.Client(),
		SiteCookieLookup: func(_ context.Context, _ string) (string, string) {
			return "c_secure_uid=abc", "TestUA/1.0"
		},
	})
	spec := AuthSiteSpec{
		Name:     "Audiences",
		Domain:   "audiences.me",
		BaseURL:  srv.URL,
		Protocol: "nexusphp_uid_passkey",
		Endpoint: "/torrentrss.php?rows=1&passkey={passkey}",
	}
	diag, msg := mgr.defaultVerifyRemote(context.Background(), "audiences", spec, map[string]string{
		"AUDIENCES_UID":     "10086",
		"AUDIENCES_PASSKEY": "old_pk",
	})
	if diag != DiagOK {
		t.Fatalf("Cookie+UID 回退核验应返回 DiagOK，实际: diag=%s msg=%s", diag, msg)
	}

	// 3. 验证按媒体精准搜索的相关性过滤（含异年同名子串防误命中）
	target := &domain.MediaInfo{
		Type:          domain.MediaTypeMovie,
		Title:         "你的名字。",
		EnTitle:       "Your Name.",
		OriginalTitle: "君の名は。",
		Year:          "2016",
		TMDBID:        37205,
		IMDBID:        "tt5311514",
	}
	if !matchesExpectedMedia(domain.TorrentInfo{Title: "Your Name 2016 2160p HKG UHD BluRay-Kibo@Audies"}, &domain.ParsedMedia{Title: "Your Name", Year: "2016"}, target) {
		t.Fatal("匹配的英文片名种子不应被误过滤")
	}
	if matchesExpectedMedia(domain.TorrentInfo{Title: "Call Me by Your Name 2017 2160p UHD Blu-ray"}, &domain.ParsedMedia{Title: "Call Me by Your Name", Year: "2017"}, target) {
		t.Fatal("异年子串电影 Call Me by Your Name (2017) 应被过滤")
	}
	if matchesExpectedMedia(domain.TorrentInfo{Title: "De Gaulle The Sovereign Edge 2026 2160p WEB-DL"}, &domain.ParsedMedia{Title: "De Gaulle The Sovereign Edge", Year: "2026"}, target) {
		t.Fatal("完全无关的电影种子应被过滤")
	}

	// 4. 真实观众站回归：订阅《信号》(Signal) 时绝不可误匹配《心动的信号》(Heart Signal) 与副标题简介含“信号”的《有你的恋歌》(Sing for You)
	signalTV := &domain.MediaInfo{
		Type:          domain.MediaTypeTV,
		Title:         "信号",
		EnTitle:       "Signal",
		OriginalTitle: "시그널",
		Year:          "2016",
		TMDBID:        64840,
	}
	if !matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Signal S01 Complete 2016 BluRay 1080p x264 DTS-CMCT",
			Description: "中字完结信号/解码追凶(港)/暗号 第一季 (全16集) | 主演: 李帝勋 赵震雄 金惠秀",
		},
		&domain.ParsedMedia{Title: "Signal", Year: "2016"},
		signalTV,
	) {
		t.Fatal("《信号》本体种子应通过片名相关性校验")
	}
	if matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Heart Signal S09E29 2026 1080p WEB-DL H265 AAC-ADWeb",
			Description: "[热门]  官方国语中字心动的信号 第九季 正片 第09期上：思译泼水约会浪漫满分",
		},
		&domain.ParsedMedia{Title: "Heart Signal", SubtitleCNName: "心动的信号", Year: "2026"},
		signalTV,
	) {
		t.Fatal("《心动的信号》不应误匹配《信号》")
	}
	if matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Sing for You S03E16 2026 1080p MGTV WEB-DL H264 AAC-ADWeb",
			Description: "官方国语中字有你的恋歌 第三季 正片 第08期（下）：爱是身体诚实的信号 集体旅行放大现实与梦幻的差距",
		},
		&domain.ParsedMedia{Title: "Sing for You", SubtitleCNName: "有你的恋歌", Year: "2026"},
		signalTV,
	) {
		t.Fatal("副标题剧情简介含“信号”的《有你的恋歌》不应误匹配《信号》")
	}
}

func TestFetchSiteRSSAndHTMLDefense(t *testing.T) {
	var gotCookie, gotUA, gotReferer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rss.xml":
			gotCookie = r.Header.Get("Cookie")
			gotUA = r.Header.Get("User-Agent")
			gotReferer = r.Header.Get("Referer")
			w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>MockPT</title>
    <item>
      <title>Signal.S02E01.2160p.NF.WEB-DL.H265-BiVerse</title>
      <description>信号 第二季 第1集 简繁中字</description>
      <enclosure url="https://mockpt.local/download.php?id=1001" length="2147483648" type="application/x-bittorrent" />
      <link>https://mockpt.local/details.php?id=1001</link>
      <seeders>18</seeders>
    </item>
    <item>
      <title>Signal.S01E01.1080p.WEB-DL-Other</title>
      <enclosure url="https://mockpt.local/download.php?id=1002" length="1073741824" type="application/x-bittorrent" />
    </item>
  </channel>
</rss>`))
		case "/attendance.php":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Login</title></head><body>Please login</body></html>`))
		default:
			http.Error(w, "forbidden", http.StatusForbidden)
		}
	}))
	defer srv.Close()

	site := &ResolvedSite{
		Def: SiteDefinition{Name: "MockPT", Domain: "mockpt.local"},
		Runtime: RuntimeSiteConfig{
			ID:     3,
			Name:   "MockPT",
			Domain: "mockpt.local",
			URL:    srv.URL,
			RSS:    srv.URL + "/rss.xml",
			Cookie: "c_secure_uid=42",
			UA:     "NeoTestUA/1.0",
		},
	}
	items, err := FetchSiteRSS(context.Background(), srv.Client(), site)
	if err != nil {
		t.Fatalf("FetchSiteRSS 失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("期望解析 2 条 RSS，实际 %d", len(items))
	}
	if gotCookie != "c_secure_uid=42" || gotUA != "NeoTestUA/1.0" || gotReferer != srv.URL {
		t.Fatalf("RSS 请求头未正确透传: cookie=%q ua=%q referer=%q", gotCookie, gotUA, gotReferer)
	}
	if items[0].SiteID != 3 || items[0].SiteName != "MockPT" || items[0].SiteCookie != "c_secure_uid=42" {
		t.Fatalf("RSS 条目未补齐站点元信息: %+v", items[0])
	}
	if items[0].Size != 2147483648 || items[0].Seeders != 18 {
		t.Fatalf("RSS 体积或做种数异常: %+v", items[0])
	}

	// 误填 HTML 签到页应返回错误，避免静默误解析
	htmlSite := *site
	htmlSite.Runtime.RSS = srv.URL + "/attendance.php"
	if _, err := FetchSiteRSS(context.Background(), srv.Client(), &htmlSite); err == nil {
		t.Fatal("HTML 页面应被 FetchSiteRSS 拦截报错")
	}

	// HTTP 403 应返回错误
	errSite := *site
	errSite.Runtime.RSS = srv.URL + "/forbidden"
	if _, err := FetchSiteRSS(context.Background(), srv.Client(), &errSite); err == nil {
		t.Fatal("HTTP 403 应返回错误")
	}
}

func TestMatchesExpectedMediaTVYearAndSpinoffGuards(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	// 1. 衍生剧 Spin-off 护栏：拦截 Solitary Gourmet Spin-off II 2023 混入 孤独的美食家 2012
	gourmet := &domain.MediaInfo{
		Type:          domain.MediaTypeTV,
		Title:         "孤独的美食家",
		EnTitle:       "Solitary Gourmet",
		OriginalTitle: "孤独のグルメ",
		Year:          "2012",
		TMDBID:        55582,
	}
	if matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Solitary.Gourmet.Spin-off.II.2023.1080p.WEB-DL.H264.AAC-PTerWEB",
			Description: "孤独的美食家 衍生剧 / 番外篇",
		},
		&domain.ParsedMedia{
			Title:       "Solitary Gourmet Spin-off II",
			ENName:      "Solitary Gourmet Spin-off II",
			Year:        "2023",
			BeginSeason: intPtr(1),
		},
		gourmet,
	) {
		t.Fatal("衍生剧 Solitary Gourmet Spin-off II (2023) 不应混入 孤独的美食家 (2012)")
	}
	// 即使标注了续季 S02，衍生剧 Spin-off 依然必须拦截
	if matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Solitary.Gourmet.Spinoff.S02.2023.1080p.WEB-DL",
			Description: "孤独的美食家 番外",
		},
		&domain.ParsedMedia{
			Title:       "Solitary Gourmet Spinoff",
			ENName:      "Solitary Gourmet Spinoff",
			Year:        "2023",
			BeginSeason: intPtr(2),
		},
		gourmet,
	) {
		t.Fatal("带 S02 的 Spin-off 衍生剧同样应被拦截")
	}
	// 若目标剧本身就是衍生剧（含 spin-off），应放行
	gourmetSpinoff := &domain.MediaInfo{
		Type:    domain.MediaTypeTV,
		Title:   "Solitary Gourmet Spin-off",
		EnTitle: "Solitary Gourmet Spin-off",
		Year:    "2023",
	}
	if !matchesExpectedMedia(
		domain.TorrentInfo{Title: "Solitary.Gourmet.Spin-off.2023.1080p.WEB-DL"},
		&domain.ParsedMedia{Title: "Solitary Gourmet Spin-off", ENName: "Solitary Gourmet Spin-off", Year: "2023", BeginSeason: intPtr(1)},
		gourmetSpinoff,
	) {
		t.Fatal("目标剧本身为 Spin-off 时应正常放行")
	}

	// 2. 年份差 >= 2 年且非明确续季：拦截 2024 版《幕府将军》混入 1980 老版《幕府将军》
	shogun1980 := &domain.MediaInfo{
		Type:          domain.MediaTypeTV,
		Title:         "幕府将军",
		EnTitle:       "Shogun",
		OriginalTitle: "Shōgun",
		Year:          "1980",
		TMDBID:        13862,
	}
	if matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Shogun.2024.S01.2160p.DSNP.WEB-DL.DDP5.1.H265-HHWEB",
			Description: "幕府将军 第一季",
		},
		&domain.ParsedMedia{
			Title:       "Shogun",
			ENName:      "Shogun",
			Year:        "2024",
			BeginSeason: intPtr(1),
		},
		shogun1980,
	) {
		t.Fatal("Shogun 2024 (S01) 与 1980 版相差 44 年应被拦截")
	}
	// 若明确是续季 S02（如《庆余年》2019 首播，2024 年播 S02），允许通过
	joyOfLife := &domain.MediaInfo{
		Type:          domain.MediaTypeTV,
		Title:         "庆余年",
		EnTitle:       "Joy of Life",
		OriginalTitle: "庆余年",
		Year:          "2019",
		TMDBID:        95874,
	}
	if !matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Joy.of.Life.S02.2024.2160p.WEB-DL.H265-HHWEB",
			Description: "庆余年 第二季",
		},
		&domain.ParsedMedia{
			Title:       "Joy Of Life",
			ENName:      "Joy Of Life",
			Year:        "2024",
			BeginSeason: intPtr(2),
		},
		joyOfLife,
	) {
		t.Fatal("明确续季 S02 (2024) 应允许匹配 2019 首播剧《庆余年》")
	}

	// 3. 年份差 == 1 年：拦截中/美同名异版撞车（美版 3 Body Problem 2024 vs 国产 三体 2023），同时允许年底首播跨年完结同剧
	threeBodyCN := &domain.MediaInfo{
		Type:          domain.MediaTypeTV,
		Title:         "三体",
		EnTitle:       "Three-Body",
		OriginalTitle: "三体",
		Year:          "2023",
		TMDBID:        197067,
	}
	if matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "3.Body.Problem.S01.2024.2160p.NF.WEB-DL.DDP5.1.Atmos.DV.H265-ADWeb",
			Description: "三体 第一季 / Netflix美版三体",
		},
		&domain.ParsedMedia{
			Title:          "3 Body Problem",
			ENName:         "3 Body Problem",
			SubtitleCNName: "三体",
			Year:           "2024",
			BeginSeason:    intPtr(1),
		},
		threeBodyCN,
	) {
		t.Fatal("美版 3 Body Problem (2024) 不应混入国产剧 三体 (2023)")
	}
	// 同剧跨年完结（英文名匹配 Three-Body）必须放行
	if !matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "Three-Body.S01.2024.2160p.WEB-DL.H265-HHWEB",
			Description: "三体 第一季 全30集",
		},
		&domain.ParsedMedia{
			Title:          "Three Body",
			ENName:         "Three Body",
			SubtitleCNName: "三体",
			Year:           "2024",
			BeginSeason:    intPtr(1),
		},
		threeBodyCN,
	) {
		t.Fatal("同英文名跨年完结的 Three-Body (2024) 应放行")
	}
	// 主标题明确包含目标中文名（如 CMCTV `[三体].San.Ti.2024.S01...`）的跨年完结包必须放行
	if !matchesExpectedMedia(
		domain.TorrentInfo{
			Title:       "[三体].San.Ti.2024.S01.Ep30.WEB-DL.1080p.H264.AAC-CMCTV",
			Description: "三体 第一季",
		},
		&domain.ParsedMedia{
			Title:       "三体",
			CNName:      "三体",
			ENName:      "San Ti",
			Year:        "2024",
			BeginSeason: intPtr(1),
		},
		threeBodyCN,
	) {
		t.Fatal("主标题含目标中文名的跨年完结包应放行")
	}
}

// TestBTPT500SiteAdaptersAndFallbacks 验证 540+ 实测暴露的 BT/PT 站点适配修复：
// AniBT XML 命名空间与波浪号规避、DMHY 连字符清洗与 400 重试、TTG browse.php 搜索与 {@}、HHanclub 现代布局兜底。
func TestBTPT500SiteAdaptersAndFallbacks(t *testing.T) {
	ctx := context.Background()

	// 1. AniBT 官方 /rss/magnets.xml 适配器（~ 替换 + 翻页截断 + <anibt:*> 字段提取）
	var anibtReqURLs []string
	anibtSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anibtReqURLs = append(anibtReqURLs, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:anibt="https://anibt.net/ns">
  <channel><title>AniBT</title>
    <item>
      <title>[VCB-Studio] Frieren S01E01 1080p</title>
      <link>https://anibt.net/torrent/101</link>
      <anibt:torrenturl>magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567</anibt:torrenturl>
      <anibt:releasepageurl>https://anibt.net/release/101</anibt:releasepageurl>
      <anibt:filesize>1.45 GiB</anibt:filesize>
      <anibt:animetitle>葬送的芙莉莲</anibt:animetitle>
    </item>
  </channel>
</rss>`))
	}))
	defer anibtSrv.Close()

	aniAdp := &anibtAdapter{cli: anibtSrv.Client()}
	aniSite := &ResolvedSite{
		Def: SiteDefinition{Name: "Anibt", Domain: "anibt.net", URL: anibtSrv.URL, Public: true},
		Runtime: RuntimeSiteConfig{Name: "Anibt", Domain: "anibt.net", URL: anibtSrv.URL, Public: true},
	}
	resAni, err := aniAdp.Search(ctx, aniSite, "葬送的芙莉莲～Beyond", domain.MediaTypeTV, "", 0)
	if err != nil || len(resAni.Torrents) != 1 {
		t.Fatalf("AniBT XML 搜索失败: err=%v items=%d", err, len(resAni.Torrents))
	}
	if len(anibtReqURLs) != 1 || !strings.HasPrefix(anibtReqURLs[0], "/rss/magnets.xml?") || strings.Contains(anibtReqURLs[0], "%7E") {
		t.Fatalf("AniBT 请求应走 /rss/magnets.xml 并清除波浪号，实际 URI=%v", anibtReqURLs)
	}
	itAni := resAni.Torrents[0]
	if !strings.HasPrefix(itAni.Enclosure, "magnet:?xt=urn:btih:") || itAni.PageURL != "https://anibt.net/release/101" || itAni.Size <= 0 || !strings.Contains(itAni.Description, "葬送的芙莉莲") {
		t.Fatalf("AniBT 命名空间字段提取异常: %+v", itAni)
	}
	resAniPage2, err := aniAdp.Search(ctx, aniSite, "Frieren", domain.MediaTypeTV, "", 1)
	if err != nil || len(resAniPage2.Torrents) != 0 {
		t.Fatalf("AniBT page>0 应直接返回空页: err=%v len=%d", err, len(resAniPage2.Torrents))
	}

	// 2. DMHY 公开 RSS `-` 连字符清洗 & 遇 HTTP 400 自动重发无连字符查询
	var dmhyHits []string
	dmhySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kw := r.URL.Query().Get("keyword")
		dmhyHits = append(dmhyHits, kw)
		if strings.Contains(kw, "-") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><item><title>[LoliHouse] 物理魔法使 马修 - 01 [1080p]</title><enclosure url="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" type="application/x-bittorrent" length="524288000"/></item></channel></rss>`))
	}))
	defer dmhySrv.Close()

	dmhySite := &ResolvedSite{
		Def: SiteDefinition{
			Name:         "动漫花园",
			Domain:       "dmhy.org",
			Public:       true,
			RSSSearchURL: dmhySrv.URL + "/topics/rss/rss.xml?keyword={keyword}",
		},
		Runtime: RuntimeSiteConfig{ID: 10, Name: "动漫花园", Domain: "dmhy.org", Public: true},
	}
	sr := NewSpiderRegistry(dmhySrv.Client(), nil)
	dmhyRes, err := sr.searchPublicRSS(ctx, dmhySite, "物理魔法使-马修-")
	if err != nil || len(dmhyRes.Torrents) != 1 {
		t.Fatalf("DMHY 连字符搜索清洗失败: err=%v len=%d hits=%v", err, len(dmhyRes.Torrents), dmhyHits)
	}
	if len(dmhyHits) == 0 || strings.Contains(dmhyHits[0], "-") {
		t.Fatalf("DMHY 首次请求即应去掉 `-`，实际 hits=%v", dmhyHits)
	}

	// 3. TTG (totheglory.im) 默认 browse.php + search_field + c=M，无无效 cat401，且 {@} -> @ 还原
	reg, err := NewBundleRegistry("")
	if err != nil {
		t.Fatalf("NewBundleRegistry 失败: %v", err)
	}
	ttgSite, ok := reg.ResolveSite("totheglory.im", 2, &RuntimeSiteConfig{ID: 88, Name: "听听歌", Domain: "totheglory.im", Cookie: "uid=1", Passkey: "k"})
	if !ok || ttgSite == nil {
		t.Fatal("ResolveSite(totheglory.im) 失败")
	}
	ttgSpider := NewHTMLSpider(ttgSite, nil, nil)
	ttgURL, err := ttgSpider.BuildSearchURL("Frieren", domain.MediaTypeTV, "", 0)
	if err != nil {
		t.Fatalf("TTG BuildSearchURL 失败: %v", err)
	}
	if !strings.Contains(ttgURL, "/browse.php?") || !strings.Contains(ttgURL, "search_field=Frieren") || !strings.Contains(ttgURL, "c=M") || strings.Contains(ttgURL, "cat401") || strings.Contains(ttgURL, "cat402") {
		t.Fatalf("TTG URL 构建异常（应走 browse.php?c=M 且不含 cat401/cat402）: %s", ttgURL)
	}
	ttgHTML := `<table id="torrent_table"><tbody><tr>
	  <td>Movie</td>
	  <td><div class="name_left"><a href="/t/777/"><b>Demo.Movie.2025.2160p.WEB-DL.DDP5{@}1-WiKi<span>中英双字</span></b></a></div></td>
	  <td><a class="dl_a" href="/dl/777/passkey123">DL</a></td>
	  <td>4.50 GB</td><td>2025-12-01 12:00:00</td><td>25</td><td>3</td><td>80</td>
	</tr></tbody></table>`
	ttgItems, err := ttgSpider.ParseHTML(ttgHTML, false)
	if err != nil || len(ttgItems) != 1 || ttgItems[0].Title == "" || strings.Contains(ttgItems[0].Title, "{@}") || !strings.Contains(ttgItems[0].Enclosure, "/dl/777/") {
		t.Fatalf("TTG HTML 解析或 {@} 还原失败: err=%v items=%+v", err, ttgItems)
	}

	// 4. HHanclub 现代 Tailwind 卡片 DOM（无 table.torrentname，且存在外层嵌套 div）兜底解析与防重复
	hhSite, ok := reg.ResolveSite("hhanclub.net", 2, &RuntimeSiteConfig{ID: 89, Name: "憨憨", Domain: "hhanclub.net", Cookie: "uid=1"})
	if !ok || hhSite == nil {
		t.Fatal("ResolveSite(hhanclub.net) 失败")
	}
	hhSpider := NewHTMLSpider(hhSite, nil, nil)
	hhHTML := `<div class="torrent-list-wrapper">
	  <div class="torrent-row flex border rounded">
	    <div class="title-col">
	      <a href="details.php?id=9001" title="Frieren.S01.1080p.BluRay.x265-HHWEB">Frieren S01</a>
	      <div class="torrent-subtitle">葬送的芙莉莲 全28集 简繁外挂</div>
	    </div>
	    <div class="metrics-col pro_free">
	      <span class="size">32.40 GiB</span>
	      <span class="seeders">120</span>
	      <span class="leechers">5</span>
	      <a href="download.php?id=9001">Download</a>
	    </div>
	  </div>
	  <div class="torrent-row flex border rounded">
	    <div class="title-col">
	      <a href="details.php?id=9002" title="Dandadan.S01.2160p.WEB-DL-HHWEB">Dandadan S01</a>
	      <div class="torrent-subtitle">胆大党 4K</div>
	    </div>
	    <div class="metrics-col">
	      <span class="size">18.10 GiB</span>
	      <span class="seeders">42</span>
	      <a href="download.php?id=9002">Download</a>
	    </div>
	  </div>
	</div>`
	hhItems, err := hhSpider.ParseHTML(hhHTML, false)
	if err != nil || len(hhItems) != 2 {
		t.Fatalf("HHanclub 现代 DOM 兜底应恰好解析 2 条唯一种子（防外层 div 重复），实际 err=%v items=%+v", err, hhItems)
	}
	if hhItems[0].Title != "Frieren.S01.1080p.BluRay.x265-HHWEB" || hhItems[0].DownloadVolumeFactor != 0 || hhItems[0].Size <= 0 || !strings.Contains(hhItems[0].Enclosure, "download.php?id=9001") {
		t.Fatalf("HHanclub 现代卡片字段提取异常: %+v", hhItems[0])
	}
}

func TestAudiencesNewUserbarParsing(t *testing.T) {
	// 复现 audiences.me 新版顶部用户栏（指标封装在 data-uploader-stats 属性与 mytorrent 链接中，页面正文其他数字会误污染普通正则）
	rawHTML := `<html><body>
	<div class="site-userbar"
		data-uploader-label="群鸟逐孤雁"
		data-uploader-badge="(总版主)Moderator"
		data-uploader-meta-primary="UID 17318"
		data-uploader-stats="[{&quot;label&quot;:&quot;上传量：&quot;,&quot;value&quot;:&quot;757.544 TB&quot;,&quot;icon&quot;:&quot;fal fa-upload&quot;,&quot;tone&quot;:&quot;uploaded&quot;},{&quot;label&quot;:&quot;爆米花：&quot;,&quot;value&quot;:&quot;5,550,351&quot;,&quot;icon&quot;:&quot;fal fa-popcorn&quot;,&quot;tone&quot;:&quot;bonus&quot;},{&quot;label&quot;:&quot;下载量：&quot;,&quot;value&quot;:&quot;30.122 TB&quot;,&quot;icon&quot;:&quot;fal fa-download&quot;,&quot;tone&quot;:&quot;downloaded&quot;},{&quot;label&quot;:&quot;做种积分：&quot;,&quot;value&quot;:&quot;3,613,424.5&quot;,&quot;icon&quot;:&quot;fal fa-seedling&quot;,&quot;tone&quot;:&quot;seeding-bonus&quot;},{&quot;label&quot;:&quot;活跃&quot;,&quot;value&quot;:&quot;↑ 404 / ↓ 5&quot;,&quot;icon&quot;:&quot;fal fa-signal&quot;,&quot;tone&quot;:&quot;active&quot;}]">
		<a href="torrents.php?mytorrent=seeding">↑ 404</a>
		<a href="torrents.php?mytorrent=leeching">↓ 5</a>
	</div>
	<div>公告：爆米花 17420678539 做种 2</div>
	</body></html>`

	ude := NewUserDataEngine(nil)
	rs := &ResolvedSite{
		Def:     SiteDefinition{Domain: "audiences.me", Name: "观众", Schema: "NexusAudiences"},
		Runtime: RuntimeSiteConfig{ID: 3, Name: "观众"},
	}
	ud, err := ude.ParsePayload("NexusAudiences", []byte(rawHTML), rs)
	if err != nil || ud == nil {
		t.Fatalf("解析 audiences 新版用户栏失败: err=%v ud=%+v", err, ud)
	}
	if ud.Username != "群鸟逐孤雁" || ud.UserID != "17318" || ud.UserLevel != "(总版主)Moderator" {
		t.Fatalf("基础用户身份字段提取异常: %+v", ud)
	}
	wantUp := ParseFileSizeBytes("757.544 TB")
	wantDown := ParseFileSizeBytes("30.122 TB")
	if ud.Upload != wantUp || ud.Download != wantDown {
		t.Fatalf("上传/下载解析错误: got=(%d,%d) want=(%d,%d)", ud.Upload, ud.Download, wantUp, wantDown)
	}
	if ud.Ratio < 25.0 || ud.Ratio > 25.3 {
		t.Fatalf("分享率应由上传/下载算出约 25.15，实际=%.4f", ud.Ratio)
	}
	if ud.Seeding != 404 || ud.Leeching != 5 {
		t.Fatalf("做种/下载中解析错误: got=(%d,%d) want=(404,5)", ud.Seeding, ud.Leeching)
	}
	if ud.Bonus != 5550351 {
		t.Fatalf("爆米花应精准为 5550351（不被正文数字污染），实际=%.2f", ud.Bonus)
	}
}

func TestHHanclubOpenCDAndTjuptUserbarParsing(t *testing.T) {
	ude := NewUserDataEngine(nil)

	// 1. hhanclub.net：指标标签在 <img alt="上传|下载|憨豆|做种数"> 与 [分享率]:&nbsp;4.265 中
	hhHTML := `<html><body>
	<a href="https://hhanclub.net/userdetails.php?id=627"><b class="rainbow">群鸟逐孤雁</b></a>
	<div id="user-info-scroll">
		<div><img src="icon-ratio.svg" alt="分享率"><div>[分享率]:&nbsp;4.265</div></div>
		<div><img src="icon-bean.svg" alt="憨豆"><a href="mybonus.php"><div>71,552</div></a></div>
		<div><img src="icon-user-upload.svg" alt="上传">&nbsp;44.629 TB</div>
		<a href="userdetails.php?id=627&action=2"><div><img src="icon-now-upload.svg" alt="做种数">&nbsp;4</div></a>
		<div><img src="icon-user-download.svg" alt="下载">&nbsp;10.464 TB</div>
		<a href="userdetails.php?id=627&action=3"><div><img src="icon-downloading.svg" alt="下载数">&nbsp;0</div></a>
	</div>
	<div>正文干扰：憨豆 100000 做种 72</div>
	</body></html>`
	hhUD, err := ude.ParsePayload("NexusHhanclub", []byte(hhHTML), &ResolvedSite{Def: SiteDefinition{Domain: "hhanclub.net", Name: "憨憨"}})
	if err != nil || hhUD == nil {
		t.Fatalf("hhanclub 解析失败: err=%v", err)
	}
	if hhUD.Upload != ParseFileSizeBytes("44.629 TB") || hhUD.Download != ParseFileSizeBytes("10.464 TB") || hhUD.Seeding != 4 || hhUD.Bonus != 71552 || hhUD.Username != "群鸟逐孤雁" {
		t.Fatalf("hhanclub 字段解析异常: %+v", hhUD)
	}

	// 2. open.cd：繁体 上傳量 / 下載量 / 當前做種 + 头像链接排在用户名链接前
	ocHTML := `<html><body>
	<table id="info_block"><tr>
		<td><a href="/userdetails.php?id=78496"><div class="user-avatar"><img src="nest.gif" alt="avatar" /></div></a></td>
		<td>
			<a href="userdetails.php?id=78496"><b>群鸟逐孤雁</b></a>
			[<font class='color_bonus'>魔力值 </font>: 176,066.7]
			<font class="color_ratio">分享率：</font>21.263
			<font class='color_uploaded'>上傳量：</font>3.051 TB
			<font class='color_downloaded'>下載量：</font>146.91 GB
			<a href="/torrents.php?option-torrents=3"><img class="arrowup" alt="Torrents seeding" title="當前做種" src="pic/trans.gif" />0</a>
			<a href="/torrents.php?option-torrents=5"><img class="arrowdown" alt="Torrents leeching" title="當前下載" src="pic/trans.gif" />0</a>
		</td>
	</tr></table>
	</body></html>`
	ocUD, err := ude.ParsePayload("NexusPhp", []byte(ocHTML), &ResolvedSite{Def: SiteDefinition{Domain: "open.cd", Name: "皇后"}})
	if err != nil || ocUD == nil {
		t.Fatalf("open.cd 解析失败: err=%v", err)
	}
	if ocUD.Username != "群鸟逐孤雁" || ocUD.Upload != ParseFileSizeBytes("3.051 TB") || ocUD.Download != ParseFileSizeBytes("146.91 GB") || ocUD.Bonus != 176066.7 {
		t.Fatalf("open.cd 字段解析异常: %+v", ocUD)
	}

	// 3. script 内含 userdetails.php 绝不可污染用户名（qingwapt 回归）
	scriptHTML := `<html><head><script>function f(){ let a = document.createElement("a"); a.href="userdetails.php?id=1"; }</script></head>
	<body><table id="info_block"><a href="userdetails.php?id=99"><b>正常用户名</b></a> 上传量：1.5 TB 下载量：100 GB</table></body></html>`
	scUD, err := ude.ParsePayload("NexusPhp", []byte(scriptHTML), &ResolvedSite{Def: SiteDefinition{Domain: "qingwapt.com", Name: "青蛙"}})
	if err != nil || scUD == nil || scUD.Username != "正常用户名" {
		t.Fatalf("script 块不得污染用户名，实际=%+v err=%v", scUD, err)
	}
}



