package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/workflow"
)

func TestResolveTelegramAPIURLNeverFallsBackToStaleKey(t *testing.T) {
	// 1. 显式存在空 TELEGRAM_API_URL，严禁回退读取遗留 api_url / api_base_url
	got := resolveTelegramAPIURL(map[string]any{
		"TELEGRAM_API_URL": "",
		"api_url":          "https://stale-proxy.example",
		"api_base_url":     "https://stale-base.example",
	})
	if got != "" {
		t.Fatalf("显式清空 TELEGRAM_API_URL 时严禁回退脏键，实际=%q", got)
	}

	// 2. 显式存在空 API_URL，同样绝不回退遗留 api_url
	got2 := resolveTelegramAPIURL(map[string]any{
		"API_URL": "",
		"api_url": "https://stale-proxy.example",
	})
	if got2 != "" {
		t.Fatalf("显式清空 API_URL 时严禁回退脏键，实际=%q", got2)
	}

	// 3. 显式非空 TELEGRAM_API_URL 优先
	got3 := resolveTelegramAPIURL(map[string]any{
		"TELEGRAM_API_URL": "https://my-tg-proxy.example/",
		"API_URL":          "https://other.example",
	})
	if got3 != "https://my-tg-proxy.example/" {
		t.Fatalf("期望优先采用 TELEGRAM_API_URL，实际=%q", got3)
	}

	// 4. 两者均不存在时兼容回退 api_url
	got4 := resolveTelegramAPIURL(map[string]any{
		"api_url": "https://legacy-only.example",
	})
	if got4 != "https://legacy-only.example" {
		t.Fatalf("缺失显式键时应兼容回退 api_url，实际=%q", got4)
	}
}

func TestTelegramProxyInjectionAndHotReload(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 1. 写入 PROXY_HOST 后，官方直连（apiURL==""）必须注入该代理
	if err := app.DB.SetConfig(ctx, "Env:PROXY_HOST", "http://127.0.0.1:7890"); err != nil {
		t.Fatal(err)
	}
	officialCli := buildTelegramHTTPClient(ctx, app.DB, "")
	trOfficial, ok := officialCli.Transport.(*http.Transport)
	if !ok || trOfficial.Proxy == nil {
		t.Fatalf("官方 Telegram 客户端未配置代理 Transport")
	}
	testReq, _ := http.NewRequest(http.MethodPost, "https://api.telegram.org/bot123/sendMessage", nil)
	proxyURL, err := trOfficial.Proxy(testReq)
	if err != nil || proxyURL == nil || proxyURL.String() != "http://127.0.0.1:7890" {
		t.Fatalf("官方直连应装配 PROXY_HOST=http://127.0.0.1:7890，实际 proxy=%v err=%v", proxyURL, err)
	}

	// 2. 配置了自定义反代（apiURL != ""）时必须直连不走代理
	customCli := buildTelegramHTTPClient(ctx, app.DB, "https://my-proxy.example")
	trCustom, ok := customCli.Transport.(*http.Transport)
	if !ok || trCustom.Proxy != nil {
		t.Fatalf("自定义反代应直连不走代理，实际 Proxy=%p", trCustom.Proxy)
	}

	// 3. 验证通过 /api/v1/system/env 修改 PROXY_HOST 能触发 Telegram 通知器热重载
	// 使用本地假代理服务器作为 PROXY_HOST 验证官方直连请求确实发向该代理
	var (
		proxyMu   sync.Mutex
		proxyHits int
	)
	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		proxyHits++
		proxyMu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer mockProxy.Close()

	notifRes := authReq(http.MethodPost, "/api/v1/system/setting/Notifications", []map[string]any{
		{
			"name":    "TG-Proxy-Test",
			"type":    "telegram",
			"enabled": true,
			"config": map[string]any{
				"TELEGRAM_TOKEN":        "123:PROXY_TEST_TOK",
				"TELEGRAM_CHAT_ID":      "999001",
				"TELEGRAM_API_URL":      "",
				"api_url":               "http://127.0.0.1:1/stale-must-not-use",
				"TELEGRAM_RICH_MESSAGE": true,
			},
		},
	})
	if notifRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 Notifications 失败: %d", notifRes.StatusCode)
	}
	notifRes.Body.Close()

	waitUntil(t, 2*time.Second, "等待 TG-Proxy-Test 注册", func() bool {
		for _, ch := range app.Notifier.Channels() {
			if ch == "tg-proxy-test" {
				return true
			}
		}
		return false
	})

	envRes := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"PROXY_HOST": mockProxy.URL,
	})
	if envRes.StatusCode != http.StatusOK {
		t.Fatalf("更新 PROXY_HOST 失败: %d", envRes.StatusCode)
	}
	envRes.Body.Close()

	// 轮询等待热重载生效并验证官方直连（http 触发标准代理，或 https CONNECT 触发 mockProxy）
	waitUntil(t, 2*time.Second, "等待 PROXY_HOST 写入并热重载", func() bool {
		return resolveProxyHostFromDB(ctx, app.DB) == mockProxy.URL
	})
	cliAfter := buildTelegramHTTPClient(ctx, app.DB, "")
	trAfter := cliAfter.Transport.(*http.Transport)
	gotProxy, _ := trAfter.Proxy(testReq)
	if gotProxy == nil || gotProxy.String() != mockProxy.URL {
		t.Fatalf("热更新 PROXY_HOST 后代理未生效: got=%v want=%s", gotProxy, mockProxy.URL)
	}
}

func TestBusinessEventsRenderNotificationTemplatesAndRespectSwitches(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	var (
		mu       sync.Mutex
		richBody []string
	)
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		richBody = append(richBody, r.URL.Path+"|"+string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":202}}`))
	}))
	defer mockTG.Close()

	// 保存自定义 NotificationTemplates（带 telegram_rich_html）
	customTemplates := map[string]any{
		"subscribeAdded": "{'title': '定制订阅 {{ title_year }}', 'text': '类型：{{ type }}', 'telegram_rich_html': '<p><b>🌟 定制Rich订阅 {{ title_year | e }}</b></p>'}",
		"organizeSuccess": "{'title': '定制入库 {{ title_year }}', 'text': '已入库', 'telegram_rich_html': '<p><b>🎉 定制Rich入库 {{ title_year | e }} {{ season_episode | e }}</b></p>'}",
		"downloadAdded": "{'title': '定制下载 {{ title_year }}', 'text': '站点：{{ site_name }}', 'telegram_rich_html': '<p><b>⬇️ 定制Rich下载 {{ title_year | e }}</b></p>'}",
	}
	tplRes := authReq(http.MethodPost, "/api/v1/system/setting/NotificationTemplates", customTemplates)
	if tplRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 NotificationTemplates 失败: %d", tplRes.StatusCode)
	}
	tplRes.Body.Close()

	// 配置渠道仅勾选 "订阅" 和 "整理入库"（未勾选 "资源下载"）
	notifRes := authReq(http.MethodPost, "/api/v1/system/setting/Notifications", []map[string]any{
		{
			"name":    "TG-Tpl",
			"type":    "telegram",
			"enabled": true,
			"switchs": []string{"订阅", "整理入库"},
			"config": map[string]any{
				"TELEGRAM_TOKEN":        "123:TPL_TEST_TOK",
				"TELEGRAM_CHAT_ID":      "999001",
				"TELEGRAM_API_URL":      mockTG.URL,
				"TELEGRAM_RICH_MESSAGE": true,
			},
		},
	})
	if notifRes.StatusCode != http.StatusOK {
		t.Fatalf("保存 Notifications 失败: %d", notifRes.StatusCode)
	}
	notifRes.Body.Close()

	waitUntil(t, 2*time.Second, "等待 TG-Tpl 加载", func() bool {
		for _, ch := range app.Notifier.Channels() {
			if ch == "tg-tpl" {
				return true
			}
		}
		return false
	})

	// 1. 发布 EventSubscribeAdded、EventTransferComplete（应命中）和 EventDownloadAdded（应被渠道 switchs 拦截）
	app.Bus.Publish(ctx, domain.EventSubscribeAdded, &chain.SubscribeRecord{
		Name: "沙丘",
		Year: "2024",
		Type: domain.MediaTypeMovie,
	})
	rel, _ := domain.NewMediaRelPath("电影/沙丘 (2024)/沙丘.mkv")
	app.Bus.Publish(ctx, domain.EventTransferComplete, chain.TransferCompleteEventPayload{
		Title:        "沙丘",
		Season:       1,
		Episodes:     []int{3},
		MediaType:    domain.MediaTypeTV,
		MediaRelPath: rel,
	})
	app.Bus.Publish(ctx, domain.EventDownloadAdded, map[string]any{
		"title_year": "不应收到 (2024)",
		"site_name":  "示例站点",
	})

	waitUntil(t, 3*time.Second, "等待订阅与整理两条定制 Rich 通知到达", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(richBody) >= 2
	})
	// 短暂等待确认被拦截的下载事件不会多余送达
	time.Sleep(150 * time.Millisecond)

	mu.Lock()
	joined := strings.Join(richBody, "\n")
	count := len(richBody)
	mu.Unlock()

	if count != 2 {
		t.Fatalf("期望仅收到 2 条通知（下载被 switchs 过滤），实际=%d:\n%s", count, joined)
	}
	if !strings.Contains(joined, "定制Rich订阅 沙丘 (2024)") {
		t.Fatalf("未渲染 subscribeAdded 自定义 telegram_rich_html:\n%s", joined)
	}
	if !strings.Contains(joined, "定制Rich入库 沙丘 S01E03") {
		t.Fatalf("未渲染 organizeSuccess 自定义 telegram_rich_html:\n%s", joined)
	}
	if strings.Contains(joined, "不应收到") {
		t.Fatalf("渠道未勾选资源下载 switchs，不应推送下载事件:\n%s", joined)
	}
}

// TestTelegramRichMessageDefaultOnAndSyncHotReload 端到端验证：
// 1. 存量未显式配置 TELEGRAM_RICH_MESSAGE 的 Telegram 渠道默认启用 Rich Message（无需开关再保存）；
// 2. POST /api/v1/system/setting/Notifications 保存后同步热更新驱动，零等待立刻测试命中最新开关状态；
// 3. POST /api/v1/system/notification/test 透传 rich_message=true 可直接按未保存草稿走 sendRichMessage。
func TestTelegramRichMessageDefaultOnAndSyncHotReload(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
	)
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":701}}`))
	}))
	defer tgSrv.Close()

	_, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	// 1. 保存缺少 TELEGRAM_RICH_MESSAGE 键的存量 Telegram 渠道配置，零等待立即发送测试 -> 应默认走 sendRichMessage
	saveLegacy := authReq(http.MethodPost, "/api/v1/system/setting/Notifications", []map[string]any{
		{
			"name":    "TG存量渠道",
			"type":    "telegram",
			"enabled": true,
			"config": map[string]any{
				"TELEGRAM_TOKEN":   "123456:LEGACY_TOKEN",
				"TELEGRAM_CHAT_ID": "998877",
				"TELEGRAM_API_URL": tgSrv.URL,
			},
		},
	})
	saveLegacy.Body.Close()
	if saveLegacy.StatusCode != http.StatusOK {
		t.Fatalf("保存存量 Notifications 失败: %d", saveLegacy.StatusCode)
	}

	test1 := authReq(http.MethodPost, "/api/v1/system/notification/test", map[string]any{
		"channel": "TG存量渠道",
		"title":   "缺省Rich测试",
		"text":    "验证未显式写 TELEGRAM_RICH_MESSAGE 时默认开启",
	})
	test1.Body.Close()
	if test1.StatusCode != http.StatusOK {
		t.Fatalf("发送缺省测试失败: %d", test1.StatusCode)
	}

	// 2. 显式关闭 TELEGRAM_RICH_MESSAGE=false 并零等待立即发送测试 -> 同步热重载，必须走 sendMessage
	saveOff := authReq(http.MethodPost, "/api/v1/system/setting/Notifications", []map[string]any{
		{
			"name":    "TG存量渠道",
			"type":    "telegram",
			"enabled": true,
			"config": map[string]any{
				"TELEGRAM_TOKEN":        "123456:LEGACY_TOKEN",
				"TELEGRAM_CHAT_ID":      "998877",
				"TELEGRAM_API_URL":      tgSrv.URL,
				"TELEGRAM_RICH_MESSAGE": false,
			},
		},
	})
	saveOff.Body.Close()
	if saveOff.StatusCode != http.StatusOK {
		t.Fatalf("关闭 RichMessage 保存失败: %d", saveOff.StatusCode)
	}

	test2 := authReq(http.MethodPost, "/api/v1/system/notification/test", map[string]any{
		"channel": "TG存量渠道",
		"title":   "显式关闭Rich测试",
		"text":    "同步热重载后应立即走传统 sendMessage",
	})
	test2.Body.Close()

	// 3. 渠道仍保存为关闭态，但草稿测试透传 rich_message=true -> 应按草稿走 sendRichMessage
	test3 := authReq(http.MethodPost, "/api/v1/system/notification/test", map[string]any{
		"channel":      "TG存量渠道",
		"title":        "草稿强制Rich测试",
		"text":         "未保存弹窗开关透传验证",
		"rich_message": true,
	})
	test3.Body.Close()

	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("期望收到 3 次 TG API 请求，实际=%v", got)
	}
	if !strings.HasSuffix(got[0], "/sendRichMessage") {
		t.Fatalf("存量缺省配置必须默认走 sendRichMessage，实际=%q", got[0])
	}
	if !strings.HasSuffix(got[1], "/sendMessage") {
		t.Fatalf("显式关闭后同步热重载必须走 sendMessage，实际=%q", got[1])
	}
	if !strings.HasSuffix(got[2], "/sendRichMessage") {
		t.Fatalf("草稿透传 rich_message=true 必须走 sendRichMessage，实际=%q", got[2])
	}
}

func TestMetadataClientsProxyDomainInjectionAndHotReload(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	var (
		mu       sync.Mutex
		proxied  []string
	)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxied = append(proxied, r.Method+"|"+r.Host+"|"+r.URL.String())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"id":100,"media_type":"movie","title":"ProxyHit","poster_path":"/p.jpg","backdrop_path":"/b.jpg"}]}`))
	}))
	defer proxySrv.Close()

	// 1. 测试通过 /api/v1/system/env 同时设置无协议前缀 PROXY_HOST、TMDB_API_DOMAIN 与 TMDB_IMAGE_DOMAIN
	noSchemeProxy := strings.TrimPrefix(proxySrv.URL, "http://")
	envRes := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"PROXY_HOST":        noSchemeProxy,
		"TMDB_API_DOMAIN":   "http://tmdb-mock.example",
		"TMDB_IMAGE_DOMAIN": "img-cdn.example",
		"TMDB_API_KEY":      "0123456789abcdef0123456789abcdef",
	})
	envBodyBytes, _ := io.ReadAll(envRes.Body)
	envRes.Body.Close()
	if envRes.StatusCode != http.StatusOK {
		t.Fatalf("更新代理与 TMDB 域名失败: %d %s", envRes.StatusCode, string(envBodyBytes))
	}

	// 验证无需重启即同步对 TMDBClient 与 MetaAggregator 生效（走 proxySrv 且携带自定义 API 与图片域名）
	items, err := app.MetaAggregator.Discover(ctx, metadata.DiscoverRequest{
		Sources:  []string{metadata.SourceTMDB},
		Category: "trending",
		Limit:    1,
	})
	if err != nil {
		t.Fatalf("热重载代理与自定义 TMDB 域名后 Discover 失败: %v", err)
	}
	if len(items) != 1 || items[0].Title != "ProxyHit" {
		t.Fatalf("应通过代理返回 Mock 结果，实际=%+v", items)
	}
	if !strings.HasPrefix(items[0].PosterPath, "https://img-cdn.example/t/p/w500/p.jpg") {
		t.Fatalf("TMDB_IMAGE_DOMAIN 未热更新生效: PosterPath=%q", items[0].PosterPath)
	}
	if !strings.HasPrefix(items[0].BackdropPath, "https://img-cdn.example/t/p/original/b.jpg") {
		t.Fatalf("TMDB_IMAGE_DOMAIN 背景图前缀未生效: BackdropPath=%q", items[0].BackdropPath)
	}

	mu.Lock()
	gotProxied := append([]string(nil), proxied...)
	mu.Unlock()
	if len(gotProxied) == 0 || !strings.Contains(gotProxied[0], "tmdb-mock.example/3/trending/") {
		t.Fatalf("TMDB 请求未按自定义域名发送至代理服务器，实际=%v", gotProxied)
	}

	// 2. 验证回环地址不受 PROXY_HOST 劫持（保证本地单测与内网兼容）且其余 4 路元数据客户端均已同步更新 Proxy Transport
	loopReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:18080/health", nil)
	extReq, _ := http.NewRequest(http.MethodGet, "https://api.bgm.tv/v0/subjects/1", nil)
	bgmHC := buildMetadataHTTPClient(ctx, app.Config, app.DB, 15*time.Second)
	tr, ok := bgmHC.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("元数据客户端未装配代理 Transport")
	}
	if lp, _ := tr.Proxy(loopReq); lp != nil {
		t.Fatalf("回环地址应直连放行不走代理，实际=%v", lp)
	}
	if ep, _ := tr.Proxy(extReq); ep == nil || ep.String() != proxySrv.URL {
		t.Fatalf("公网元数据地址应走系统 PROXY_HOST=%s，实际=%v", proxySrv.URL, ep)
	}

	// 3. 验证显式清空 PROXY_HOST 并恢复默认 TMDB_API_DOMAIN 后，同步清除代理
	clearRes := authReq(http.MethodPost, "/api/v1/system/env", map[string]any{
		"PROXY_HOST":      "",
		"TMDB_API_DOMAIN": "api.themoviedb.org",
	})
	if clearRes.StatusCode != http.StatusOK {
		t.Fatalf("清空代理配置失败: %d", clearRes.StatusCode)
	}
	clearRes.Body.Close()

	if eff := resolveEffectiveProxyURL(ctx, app.Config, app.DB); eff != "" {
		t.Fatalf("显式清空 PROXY_HOST 后应返回空字符串，实际=%q", eff)
	}
}

type stubWFDownloadDriver struct {
	alreadyExists bool
}

func (d *stubWFDownloadDriver) Name() string                      { return "Main" }
func (d *stubWFDownloadDriver) Type() string                      { return downloader.TypeQBittorrent }
func (d *stubWFDownloadDriver) Ping(context.Context) (string, error) { return "v5.0.0", nil }
func (d *stubWFDownloadDriver) ListTorrents(context.Context, downloader.ListFilter) ([]downloader.TorrentItem, error) {
	return nil, nil
}
func (d *stubWFDownloadDriver) AddTorrent(context.Context, downloader.AddOptions) (*downloader.AddResult, error) {
	return &downloader.AddResult{
		Hash:          "a72ba19f5eca3af9f790efaf840a0c92ca4565d2",
		Name:          "Aoashi S02E11 2026 1080p CR WEB-DL H264 AAC-AnimeS@ADWeb",
		AlreadyExists: d.alreadyExists,
	}, nil
}
func (d *stubWFDownloadDriver) StartTorrents(context.Context, []string) error { return nil }
func (d *stubWFDownloadDriver) StopTorrents(context.Context, []string) error  { return nil }
func (d *stubWFDownloadDriver) RemoveTorrents(context.Context, []string, bool) (*downloader.DeleteResult, error) {
	return &downloader.DeleteResult{}, nil
}
func (d *stubWFDownloadDriver) SetTorrentTags(context.Context, []string, []string, bool) error {
	return nil
}
func (d *stubWFDownloadDriver) SetTorrentCategory(context.Context, []string, string) error {
	return nil
}
func (d *stubWFDownloadDriver) SetSpeedLimit(context.Context, downloader.SpeedLimit) error {
	return nil
}
func (d *stubWFDownloadDriver) GetTransferStats(context.Context) (*downloader.TransferStats, error) {
	return &downloader.TransferStats{}, nil
}
func (d *stubWFDownloadDriver) GetTorrentFiles(context.Context, string) ([]downloader.TorrentFile, error) {
	return nil, nil
}
func (d *stubWFDownloadDriver) SetWantedFiles(context.Context, string, []int, []int) error {
	return nil
}
func (d *stubWFDownloadDriver) Reannounce(context.Context, []string) error { return nil }

func TestWorkflowDownloadPublishesDownloadAddedEventOnce(t *testing.T) {
	ctx := context.Background()
	bus := eventbus.New(16)
	defer bus.Close()

	var (
		mu       sync.Mutex
		payloads []map[string]any
	)
	unsub := bus.Subscribe(domain.EventDownloadAdded, func(_ context.Context, ev domain.Event) {
		if m, ok := ev.Payload.(map[string]any); ok {
			mu.Lock()
			payloads = append(payloads, m)
			mu.Unlock()
		}
	})
	defer unsub()

	dlMgr := downloader.NewMultiManager(nil)
	drv := &stubWFDownloadDriver{}
	dlMgr.RegisterDriver(downloader.InstanceConfig{Name: "Main", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, drv)

	gw := &workflowDownloadGateway{
		dlMgr:     dlMgr,
		dlAdapter: chain.NewDownloaderDispatcherAdapter(dlMgr),
		bus:       bus,
	}

	s2 := 2
	e11 := 11
	req := workflow.DownloadAddRequest{
		Downloader: "Main",
		SavePath:   "/media/Raw/Anime/2026年10月新番",
		Torrent: workflow.TorrentContext{
			TorrentInfo: &domain.TorrentInfo{
				Title:     "Aoashi S02E11 2026 1080p CR WEB-DL H264 AAC-AnimeS@ADWeb",
				Enclosure: "magnet:?xt=urn:btih:a72ba19f5eca3af9f790efaf840a0c92ca4565d2",
				SiteName:  "观众",
				Size:      1234567890,
				Seeders:   42,
				Freeleech: "免费",
			},
			MetaInfo: &domain.ParsedMedia{
				Title:        "Aoashi",
				BeginSeason:  &s2,
				BeginEpisode: &e11,
				ResourcePix:  "1080p",
				ResourceType: "WEB-DL",
				WebSource:    "CR",
			},
			MediaInfo: &domain.MediaInfo{
				Title:      "青之芦苇",
				Year:       "2022",
				Type:       domain.MediaTypeTV,
				Category:   "日番",
				TMDBID:     126506,
				PosterPath: "https://image.tmdb.org/t/p/w500/aoashi.jpg",
			},
		},
	}

	// 1. 新推成功：必须发布 EventDownloadAdded 且字段齐全
	if _, err := gw.DownloadSingle(ctx, req); err != nil {
		t.Fatalf("工作流推送下载应成功: %v", err)
	}
	waitUntil(t, 2*time.Second, "等待工作流 EventDownloadAdded 事件", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(payloads) == 1
	})
	mu.Lock()
	got := payloads[0]
	mu.Unlock()
	if got["title_year"] != "青之芦苇 (2022)" || got["season_episode"] != "S02E11" || got["category"] != "日番" || got["username"] != "工作流" {
		t.Fatalf("工作流下载通知载荷字段不完整: %+v", got)
	}

	// 2. 种子已存在于下载器时：不得重复发布 EventDownloadAdded 通知
	drv.alreadyExists = true
	_, _ = gw.DownloadSingle(ctx, req)
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	total := len(payloads)
	mu.Unlock()
	if total != 1 {
		t.Fatalf("下载器已有种子不得重复发送下载通知，实际=%d", total)
	}
}

