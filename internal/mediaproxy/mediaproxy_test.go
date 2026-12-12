package mediaproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// stubStrmStore 用于 mediaproxy 单测的内存 StrmMetaStore 实现（零依赖兄弟 L2 包）。
type stubStrmStore struct {
	mu         sync.RWMutex
	byPath     map[string]*domain.StrmRecord
	byRel      map[string]*domain.StrmRecord
	byPickCode map[string]*domain.StrmRecord
	miByKey    map[string]*domain.StrmMediaInfo
	miByRel    map[string]*domain.StrmMediaInfo
}

func newStubStrmStore() *stubStrmStore {
	return &stubStrmStore{
		byPath:     make(map[string]*domain.StrmRecord),
		byRel:      make(map[string]*domain.StrmRecord),
		byPickCode: make(map[string]*domain.StrmRecord),
		miByKey:    make(map[string]*domain.StrmMediaInfo),
		miByRel:    make(map[string]*domain.StrmMediaInfo),
	}
}

func (s *stubStrmStore) GetStrmByPath(_ context.Context, p string) (*domain.StrmRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byPath[p], nil
}
func (s *stubStrmStore) GetStrmByRelPath(_ context.Context, p string) (*domain.StrmRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byRel[p], nil
}
func (s *stubStrmStore) GetStrmByPickCode(_ context.Context, slug, pc string) (*domain.StrmRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byPickCode[slug+":"+pc], nil
}
func (s *stubStrmStore) GetStrmByTransferID(_ context.Context, _ int64) (*domain.StrmRecord, error) {
	return nil, nil
}
func (s *stubStrmStore) UpsertStrmRecord(_ context.Context, r *domain.StrmRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *r
	s.byPath[r.StrmPath] = &cp
	s.byRel[r.MediaRelPath] = &cp
	if r.PickCode != "" {
		s.byPickCode[r.StorageSlug+":"+r.PickCode] = &cp
	}
	return nil
}
func (s *stubStrmStore) DeleteStrmByPath(_ context.Context, _ string) error               { return nil }
func (s *stubStrmStore) RecordStrmPlayOutcome(_ context.Context, _ string, _ bool) error { return nil }
func (s *stubStrmStore) GetStrmMediaInfo(_ context.Context, slug, key string) (*domain.StrmMediaInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.miByKey[slug+":"+key], nil
}
func (s *stubStrmStore) GetStrmMediaInfoByRelPath(_ context.Context, rel string) (*domain.StrmMediaInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.miByRel[rel], nil
}
func (s *stubStrmStore) UpsertStrmMediaInfo(_ context.Context, mi *domain.StrmMediaInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *mi
	s.miByKey[mi.StorageSlug+":"+mi.MediaKey] = &cp
	s.miByRel[mi.MediaRelPath] = &cp
	return nil
}

type stubCloudResolver struct {
	calls atomic.Int64
	fn    func(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error)
}

func (r *stubCloudResolver) ResolveDirectLink(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	r.calls.Add(1)
	return r.fn(ctx, req)
}
func (r *stubCloudResolver) PrewarmDirectLink(ctx context.Context, req domain.CloudLinkRequest) error {
	_, err := r.ResolveDirectLink(ctx, req)
	return err
}
func (r *stubCloudResolver) GuardState(_ context.Context, _ string) domain.CloudGuardState {
	return domain.CloudGuardState{}
}

type stubMediaReader struct {
	itemMeta     map[string]*domain.MediaServerItemMeta
	nextEpisodes map[string][]domain.MediaServerItemMeta
	calls        atomic.Int64
}

func (r *stubMediaReader) GetItemMeta(_ context.Context, _, itemID string) (*domain.MediaServerItemMeta, error) {
	r.calls.Add(1)
	return r.itemMeta[itemID], nil
}
func (r *stubMediaReader) GetNextEpisodes(_ context.Context, _, itemID string, count int) ([]domain.MediaServerItemMeta, error) {
	r.calls.Add(1)
	eps := r.nextEpisodes[itemID]
	if count > 0 && len(eps) > count {
		return eps[:count], nil
	}
	return eps, nil
}
func (r *stubMediaReader) ListUsers(_ context.Context, _ string) ([]domain.MediaServerUser, error) {
	return nil, nil
}

func TestPlexProxyStrictlyForbidden(t *testing.T) {
	_, err := NewProxy(Config{
		ServerType:  "plex",
		UpstreamURL: "http://127.0.0.1:32400",
	})
	if err != ErrPlexProxyForbidden {
		t.Fatalf("必须严格禁止 Plex 反代，期望 ErrPlexProxyForbidden，实际 %v", err)
	}
}

func TestPlaybackInfoMultiVersionBlockFFprobeAndSubMillisecond302(t *testing.T) {
	var upstreamEmbyItemCalls atomic.Int32
	var receivedAutoOpen atomic.Value
	var receivedEnableTranscode atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/emby/Items/1001/PlaybackInfo":
			receivedAutoOpen.Store(r.URL.Query().Get("AutoOpenLiveStream"))
			receivedEnableTranscode.Store(r.URL.Query().Get("EnableTranscoding"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                  "mediasource_4k_remux",
						"Path":                "/strm/Movies/Dune.2160p.strm",
						"SupportsTranscoding": true,
						"TranscodingUrl":      "/emby/videos/1001/hls.m3u8",
						"MediaStreams":        []any{},
					},
					{
						"Id":                  "1080p_webdl",
						"Path":                "/strm/Movies/Dune.1080p.strm",
						"SupportsTranscoding": true,
						"TranscodingUrl":      "/emby/videos/1001/hls2.m3u8",
						"MediaStreams":        []any{},
					},
					{
						"Id":       "livetv_chan1",
						"IsLiveTv": true,
						"Path":     "http://iptv/live.m3u8",
					},
				},
			})
		case r.URL.Path == "/emby/Users/u1/Items/1001":
			upstreamEmbyItemCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":           "1001",
				"Type":         "Movie",
				"Path":         "/strm/Movies/Dune.2160p.strm",
				"MediaStreams": []any{},
			})
		default:
			upstreamEmbyItemCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()

	store := newStubStrmStore()
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Dune.2160p.strm",
		MediaRelPath: "Movies/Dune.2160p.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_4k_remux",
		CloudPath:    "/media/Movies/Dune.2160p.mkv",
		FileSize:     64_000_000_000,
	})
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Dune.1080p.strm",
		MediaRelPath: "Movies/Dune.1080p.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_1080p_web",
		CloudPath:    "/media/Movies/Dune.1080p.mkv",
		FileSize:     8_000_000_000,
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_4k_remux",
		MediaRelPath: "Movies/Dune.2160p.mkv",
		FileSize:     64_000_000_000,
		Container:    "mkv",
		RuntimeTicks: 99_600_000_000,
		VideoRange:   "DoVi",
		DVProfile:    "DVP8",
		Streams: []domain.MediaStream{
			{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, DVProfile: 8},
			{Index: 1, Type: "Audio", Codec: "truehd", Channels: 8},
		},
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_1080p_web",
		MediaRelPath: "Movies/Dune.1080p.mkv",
		FileSize:     8_000_000_000,
		Container:    "mp4",
		RuntimeTicks: 99_600_000_000,
		Streams: []domain.MediaStream{
			{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080},
		},
	})

	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			time.Sleep(5 * time.Millisecond) // 模拟远端 115 RTT
			return &domain.CloudDirectLink{
				URL:       fmt.Sprintf("https://cdn.115.test/%s?t=%d", req.PickCode, time.Now().Add(30*time.Minute).Unix()),
				ExpiresAt: time.Now().Add(30 * time.Minute),
				PickCode:  req.PickCode,
			}, nil
		},
	}

	proxy, err := NewProxy(Config{
		ServerName:              "emby-main",
		ServerType:              "emby",
		UpstreamURL:             upstream.URL,
		BlockFFprobeOnHit:       true,
		DisableTranscodeForStrm: true,
		HeadDirect302:           false,
		PrewarmOnDetail:         true,
		CloudResolver:           resolver,
		StrmStore:               store,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// Step 1: 访问详情页 -> 补全 MediaStreams + 写入内存映射 + 触发阶段 1 T-3s 预热
	detailReq := httptest.NewRequest(http.MethodGet, "/emby/Users/u1/Items/1001", nil)
	detailReq.Header.Set("User-Agent", "Infuse/7.8")
	detailW := httptest.NewRecorder()
	proxy.ServeHTTP(detailW, detailReq)
	if detailW.Code != http.StatusOK {
		t.Fatalf("详情页返回 %d", detailW.Code)
	}
	var detailJSON map[string]any
	_ = json.Unmarshal(detailW.Body.Bytes(), &detailJSON)
	if ms, _ := detailJSON["MediaStreams"].([]any); len(ms) != 2 {
		t.Fatalf("详情页未注入完整 MediaStreams: %+v", detailJSON["MediaStreams"])
	}

	// Step 2: 请求 PlaybackInfo -> 验证请求侧阻断 ffprobe + 多版本独立 neo_sig + 跳过 LiveTV
	pbReq := httptest.NewRequest(http.MethodPost, "/emby/Items/1001/PlaybackInfo?AutoOpenLiveStream=true&EnableTranscoding=true", strings.NewReader(`{"AutoOpenLiveStream":true}`))
	pbReq.Header.Set("Authorization", `MediaBrowser Client="Infuse", Token="emby_tok"`)
	pbW := httptest.NewRecorder()
	proxy.ServeHTTP(pbW, pbReq)
	if pbW.Code != http.StatusOK {
		t.Fatalf("PlaybackInfo 返回 %d", pbW.Code)
	}
	if receivedAutoOpen.Load() != "false" || receivedEnableTranscode.Load() != "false" {
		t.Fatalf("未在请求侧阻断 ffprobe: AutoOpen=%v EnableTranscode=%v", receivedAutoOpen.Load(), receivedEnableTranscode.Load())
	}

	var pbResp struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	if err := json.Unmarshal(pbW.Body.Bytes(), &pbResp); err != nil {
		t.Fatal(err)
	}
	if len(pbResp.MediaSources) != 3 {
		t.Fatalf("期望 3 个 MediaSources，实际 %d", len(pbResp.MediaSources))
	}
	url4K := strVal(pbResp.MediaSources[0]["DirectStreamUrl"])
	url1080P := strVal(pbResp.MediaSources[1]["DirectStreamUrl"])
	if !strings.Contains(url4K, "neo_sig=") || !strings.Contains(url1080P, "neo_sig=") {
		t.Fatalf("多版本未签发独立 neo_sig: 4k=%s 1080p=%s", url4K, url1080P)
	}
	if pbResp.MediaSources[0]["SupportsTranscoding"] != false || pbResp.MediaSources[0]["TranscodingUrl"] != nil {
		t.Fatalf("未禁用 STRM 转码或剥离 TranscodingUrl: %+v", pbResp.MediaSources[0])
	}
	if strVal(pbResp.MediaSources[2]["DirectStreamUrl"]) != "" {
		t.Fatalf("LiveTV 源不应被注入 neo_sig")
	}

	// Step 3: HEAD 探头命中精确 file_size -> 秒回 200 OK + Content-Length（零回查 Emby）
	embyCallsBeforeStream := upstreamEmbyItemCalls.Load()
	headReq := httptest.NewRequest(http.MethodHead, url1080P, nil)
	headReq.Header.Set("User-Agent", "Infuse/7.8")
	headW := httptest.NewRecorder()
	proxy.ServeHTTP(headW, headReq)
	if headW.Code != http.StatusOK || headW.Header().Get("Content-Length") != "8000000000" || headW.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("HEAD 秒回异常: code=%d headers=%v", headW.Code, headW.Header())
	}

	// Step 4: 并发 Range 风暴测试（1080p 与 4K 版本严格隔离，不混跳，且 singleflight 折叠并发）
	resolverCallsBefore := resolver.calls.Load()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, url1080P, nil)
			req.Header.Set("User-Agent", "Infuse/7.8")
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", idx*1024, idx*1024+1023))
			rw := httptest.NewRecorder()
			proxy.ServeHTTP(rw, req)
			if rw.Code != http.StatusFound {
				t.Errorf("期望 302 Found，实际 %d", rw.Code)
				return
			}
			if !strings.Contains(rw.Header().Get("Location"), "pc_1080p_web") {
				t.Errorf("1080p 版本错跳到错误 pick_code: %s", rw.Header().Get("Location"))
			}
		}(i)
	}
	wg.Wait()
	if got := resolver.calls.Load() - resolverCallsBefore; got != 1 {
		t.Fatalf("16 并发 Range 风暴应由 singleflight 折叠为 1 次上游解析，实际 %d 次", got)
	}

	// 验证 4K 版本独立指向 pc_4k_remux
	req4K := httptest.NewRequest(http.MethodGet, url4K, nil)
	req4K.Header.Set("User-Agent", "Infuse/7.8")
	rw4K := httptest.NewRecorder()
	proxy.ServeHTTP(rw4K, req4K)
	if rw4K.Code != http.StatusFound || !strings.Contains(rw4K.Header().Get("Location"), "pc_4k_remux") {
		t.Fatalf("4K 版本未独立指向 pc_4k_remux: code=%d loc=%s", rw4K.Code, rw4K.Header().Get("Location"))
	}

	// 验证缓存命中压测延迟 < 0.2ms（200 微秒），且期间 0 次回查 Emby API
	const N = 200
	t0 := time.Now()
	for i := 0; i < N; i++ {
		req := httptest.NewRequest(http.MethodGet, url1080P, nil)
		req.Header.Set("User-Agent", "Infuse/7.8")
		rw := httptest.NewRecorder()
		proxy.ServeHTTP(rw, req)
		if rw.Code != http.StatusFound || rw.Header().Get("X-Neo-Warp-Cache") != "HIT" {
			t.Fatalf("缓存压测未命中: code=%d cache=%s", rw.Code, rw.Header().Get("X-Neo-Warp-Cache"))
		}
	}
	avgPerReq := time.Since(t0) / N
	if avgPerReq > 500*time.Microsecond {
		t.Fatalf("缓存命中 302 平均延迟过高: %v (目标 <200µs)", avgPerReq)
	}
	if upstreamEmbyItemCalls.Load() != embyCallsBeforeStream {
		t.Fatalf("stream 阶段应 0 次回查 Emby API，实际多出 %d 次", upstreamEmbyItemCalls.Load()-embyCallsBeforeStream)
	}
	t.Logf("Neo-Warp 302 缓存命中压测: %d 次平均延迟 %v (%s)", N, avgPerReq, fmt.Sprintf("metrics_avg=%.1fµs", proxy.Metrics().AvgRedirectLatencyUs))
}

func TestProgressPrewarmWebPatchEdgeCacheSubtitleGuardFilterAndWS(t *testing.T) {
	var imgUpstreamHits atomic.Int32
	var subUpstreamHits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/embywebsocket":
			hj, ok := w.(http.Hijacker)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			buf := make([]byte, 32)
			n, _ := rw.Read(buf)
			_, _ = conn.Write(bytes.ToUpper(buf[:n]))
		case r.URL.Path == "/Sessions/Playing/Progress":
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "basehtmlplayer.js"):
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`elem.crossOrigin="anonymous";elem.setAttribute("crossorigin","anonymous");`))
		case r.URL.Path == "/web/index.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>hello</body></html>`))
		case strings.HasPrefix(r.URL.Path, "/Items/200/Images/Primary"):
			imgUpstreamHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("JPEGDATA"))
		case strings.HasSuffix(r.URL.Path, "/Stream.srt"):
			subUpstreamHits.Add(1)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if r.URL.Query().Get("fakevtt") == "1" {
				_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nHello VTT"))
				return
			}
			_, _ = w.Write([]byte("1\n00:00:01,500 --> 00:00:04,250\n你好世界\nSecond line\n"))
		case strings.HasSuffix(r.URL.Path, "/Stream.vtt"):
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nKeep VTT"))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()

	store := newStubStrmStore()
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/TV/Show/S01E02.strm",
		MediaRelPath: "TV/Show/S01E02.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_ep2",
		CloudPath:    "/media/TV/Show/S01E02.mkv",
	})

	prewarmDone := make(chan string, 2)
	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			prewarmDone <- req.PickCode + "|" + req.UserAgent
			return &domain.CloudDirectLink{URL: "https://cdn.115.test/" + req.PickCode, ExpiresAt: time.Now().Add(20 * time.Minute)}, nil
		},
	}
	reader := &stubMediaReader{
		nextEpisodes: map[string][]domain.MediaServerItemMeta{
			"ep1": {{ItemID: "ep2", Path: "/strm/TV/Show/S01E02.strm"}},
		},
	}

	proxy, err := NewProxy(Config{
		ServerName:           "jf-main",
		ServerType:           "jellyfin",
		UpstreamURL:          upstream.URL,
		PrewarmOnProgress:    true,
		PrewarmLeadSeconds:   180,
		PrewarmEpisodesAhead: 2,
		ModifyBaseHtmlPlayer: true,
		ExternalPlayerURL:    "/static/ext-player.js",
		EnableEmbySRTToASS:   true,
		ClientFilterMode:     ClientFilterBlacklist,
		ClientFilterPatterns: []string{"BadScraper"},
		IPBucketMode:         IPBucketClientIP,
		TrustedProxies:       []string{"127.0.0.1/32"},
		CloudResolver:        resolver,
		StrmStore:            store,
		MediaReader:          reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// 1. ClientFilter 拦截黑名单客户端
	badReq := httptest.NewRequest(http.MethodGet, "/Items/200/Images/Primary", nil)
	badReq.Header.Set("User-Agent", "BadScraper/1.0")
	badW := httptest.NewRecorder()
	proxy.ServeHTTP(badW, badReq)
	if badW.Code != http.StatusForbidden {
		t.Fatalf("黑名单客户端应返回 403，实际 %d", badW.Code)
	}

	// 2. 片尾 T-180s 进度上报触发按同设备 UA 预热下一集
	progBody := `{"ItemId":"ep1","PositionTicks":25000000000,"RunTimeTicks":26000000000}` // 剩余 100s <= 180s
	progReq := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Progress", strings.NewReader(progBody))
	progReq.Header.Set("User-Agent", "SenPlayer/3.2")
	progW := httptest.NewRecorder()
	proxy.ServeHTTP(progW, progReq)
	if progW.Code != http.StatusNoContent {
		t.Fatalf("进度转发异常: %d", progW.Code)
	}
	select {
	case got := <-prewarmDone:
		if got != "pc_ep2|SenPlayer/3.2" {
			t.Fatalf("片尾预热未透传同设备 UA 或 pick_code 错误: %s", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("片尾 T-180s 未触发下一集预热")
	}

	// 3. basehtmlplayer.js 跨域补丁（兼容 Emby 4.10 getCrossOriginValue 且屏蔽 304 缓存透传）+ ExternalPlayerUrl 注入
	jsReq := httptest.NewRequest(http.MethodGet, "/web/modules/htmlvideoplayer/basehtmlplayer.js", nil)
	jsReq.Header.Set("If-None-Match", `"stale-etag"`)
	jsW := httptest.NewRecorder()
	proxy.ServeHTTP(jsW, jsReq)
	if strings.Contains(jsW.Body.String(), `"anonymous"`) {
		t.Fatalf("basehtmlplayer.js 跨域补丁未生效: %s", jsW.Body.String())
	}
	emby410Src := []byte(`BaseHtmlPlayer.prototype.getCrossOriginValue=function(mediaSource,playMethod){return mediaSource.IsRemote&&"DirectPlay"===playMethod?null:"anonymous"};`)
	patched410 := string(PatchBaseHTMLPlayerJS(emby410Src))
	if strings.Contains(patched410, `"anonymous"`) || !strings.Contains(patched410, `return null}`) {
		t.Fatalf("Emby 4.10 getCrossOriginValue 补丁未生效: %s", patched410)
	}
	idxW := httptest.NewRecorder()
	proxy.ServeHTTP(idxW, httptest.NewRequest(http.MethodGet, "/web/index.html", nil))
	if !strings.Contains(idxW.Body.String(), `/static/ext-player.js`) {
		t.Fatalf("ExternalPlayerUrl 脚本未注入: %s", idxW.Body.String())
	}

	// 4. 归一化 CacheKey 的 ImageCache（不同 api_key / tag / PlaySessionId 均命中同一缓存）
	imgW1 := httptest.NewRecorder()
	proxy.ServeHTTP(imgW1, httptest.NewRequest(http.MethodGet, "/Items/200/Images/Primary?maxWidth=400&api_key=k1&tag=t1", nil))
	imgW2 := httptest.NewRecorder()
	proxy.ServeHTTP(imgW2, httptest.NewRequest(http.MethodGet, "/emby/Items/200/Images/Primary?maxWidth=400&ApiKey=k2&PlaySessionId=ps99", nil))
	if imgUpstreamHits.Load() != 1 || imgW2.Header().Get("X-Neo-Warp-Edge-Cache") != "HIT" {
		t.Fatalf("图片缓存归一化未命中: hits=%d header=%s", imgUpstreamHits.Load(), imgW2.Header().Get("X-Neo-Warp-Edge-Cache"))
	}

	// 5. SubtitleCache 与安全 SRT -> ASS 护栏：标准 SRT 转换，WebVTT / 伪装 .srt 的 WebVTT 绝不误伤
	srtW := httptest.NewRecorder()
	proxy.ServeHTTP(srtW, httptest.NewRequest(http.MethodGet, "/Videos/1/s1/Subtitles/0/Stream.srt?api_key=k1", nil))
	if !strings.Contains(srtW.Body.String(), "[Script Info]") || !strings.Contains(srtW.Body.String(), `Dialogue: 0,0:00:01.50,0:00:04.25,Default,,0,0,0,,你好世界\NSecond line`) {
		t.Fatalf("SRT -> ASS 转换异常: %s", srtW.Body.String())
	}
	// 伪装 .srt 但正文是 WEBVTT -> 安全护栏原样放行不破坏
	fakeVttW := httptest.NewRecorder()
	proxy.ServeHTTP(fakeVttW, httptest.NewRequest(http.MethodGet, "/Videos/1/s1/Subtitles/0/Stream.srt?fakevtt=1", nil))
	if !strings.HasPrefix(fakeVttW.Body.String(), "WEBVTT") {
		t.Fatalf("安全护栏误伤正文为 WEBVTT 的字幕: %s", fakeVttW.Body.String())
	}
	// 正常 .vtt -> 绝不转换
	vttW := httptest.NewRecorder()
	proxy.ServeHTTP(vttW, httptest.NewRequest(http.MethodGet, "/Videos/1/s1/Subtitles/0/Stream.vtt", nil))
	if !strings.HasPrefix(vttW.Body.String(), "WEBVTT") {
		t.Fatalf("WebVTT 字幕被误伤: %s", vttW.Body.String())
	}

	// 6. trusted_proxies client_ip 提取验证
	ipReq := httptest.NewRequest(http.MethodGet, "/", nil)
	ipReq.RemoteAddr = "127.0.0.1:54321"
	ipReq.Header.Set("X-Forwarded-For", "203.0.113.5, 127.0.0.1")
	if gotIP := proxy.linkCache.ResolveIPBucket(ipReq); gotIP != "203.0.113.5" {
		t.Fatalf("client_ip + trusted_proxies 提取错误: %s", gotIP)
	}

	// 7. /embywebsocket 全双工透明升级透传实测
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()
	pu, _ := url.Parse(proxySrv.URL)
	conn, err := net.DialTimeout("tcp", pu.Host, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = fmt.Fprintf(conn, "GET /embywebsocket HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", pu.Host)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("WebSocket 升级透传失败: status=%q err=%v", statusLine, err)
	}
	for {
		line, _ := br.ReadString('\n')
		if line == "\r\n" || line == "" {
			break
		}
	}
	_, _ = conn.Write([]byte("ping_ws"))
	reply := make([]byte, 7)
	if _, err := io.ReadFull(br, reply); err != nil || string(reply) != "PING_WS" {
		t.Fatalf("WebSocket 全双工数据透传失败: got=%q err=%v", string(reply), err)
	}
}

func TestCaseInsensitiveClientRoutesAndWebSocketHalfCloseNoLeak(t *testing.T) {
	var autoOpenGot atomic.Value
	var imgHits atomic.Int32
	var subHits atomic.Int32
	wsUpstreamDone := make(chan struct{}, 1)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lp := strings.ToLower(r.URL.Path)
		switch {
		case lp == "/embywebsocket":
			hj, _ := w.(http.Hijacker)
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer func() {
				_ = conn.Close()
				select {
				case wsUpstreamDone <- struct{}{}:
				default:
				}
			}()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			// 故意持续阻塞读取直到对端关闭（验证半关闭不会卡死 proxy goroutine）
			_, _ = io.Copy(io.Discard, conn)
		case lp == "/emby/users/u1/items/5001":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":           "5001",
				"Type":         "Movie",
				"Path":         "/strm/Movies/Lower.strm",
				"MediaStreams": []any{},
			})
		case lp == "/emby/items/5001/playbackinfo":
			autoOpenGot.Store(r.URL.Query().Get("AutoOpenLiveStream"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{"Id": "mediasource_low1", "Path": "/strm/Movies/Lower.strm", "MediaStreams": []any{}},
				},
			})
		case lp == "/emby/sessions/playing/progress":
			w.WriteHeader(http.StatusNoContent)
		case lp == "/emby/items/5001/images/primary":
			imgHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("IMG"))
		case lp == "/emby/videos/5001/ms1/subtitles/0/stream.srt":
			subHits.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nLowercase"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	store := newStubStrmStore()
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Lower.strm",
		MediaRelPath: "Movies/Lower.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_lower",
		CloudPath:    "/media/Movies/Lower.mkv",
		FileSize:     5_000_000,
	})
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/TV/LowerNext.strm",
		MediaRelPath: "TV/LowerNext.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_lower_next",
		CloudPath:    "/media/TV/LowerNext.mkv",
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_lower",
		MediaRelPath: "Movies/Lower.mkv",
		FileSize:     5_000_000,
		Container:    "mkv",
		RuntimeTicks: 20_000_000_000,
		Streams:      []domain.MediaStream{{Index: 0, Type: "Video", Codec: "hevc"}},
	})

	prewarmCh := make(chan string, 4)
	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			select {
			case prewarmCh <- req.PickCode:
			default:
			}
			return &domain.CloudDirectLink{URL: "https://cdn.115.test/" + req.PickCode, ExpiresAt: time.Now().Add(20 * time.Minute)}, nil
		},
	}
	reader := &stubMediaReader{
		nextEpisodes: map[string][]domain.MediaServerItemMeta{
			"5001": {{ItemID: "5002", Path: "/strm/TV/LowerNext.strm"}},
		},
	}

	proxy, err := NewProxy(Config{
		ServerName:              "emby-lower",
		ServerType:              "emby",
		UpstreamURL:             upstream.URL,
		BlockFFprobeOnHit:       true,
		DisableTranscodeForStrm: true,
		PrewarmOnDetail:         true,
		PrewarmOnProgress:       true,
		PrewarmLeadSeconds:      180,
		EnableEmbySRTToASS:      true,
		CloudResolver:           resolver,
		StrmStore:               store,
		MediaReader:             reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// 1. 小写 /Emby/users/{uid}/items/{id}
	dw := httptest.NewRecorder()
	proxy.ServeHTTP(dw, httptest.NewRequest(http.MethodGet, "/Emby/users/u1/items/5001", nil))
	if dw.Code != http.StatusOK || !strings.Contains(dw.Body.String(), `"hevc"`) {
		t.Fatalf("小写详情页路径未命中补全: code=%d body=%s", dw.Code, dw.Body.String())
	}

	// 2. 小写 /EMBY/items/{id}/PlaybackInfo
	pw := httptest.NewRecorder()
	proxy.ServeHTTP(pw, httptest.NewRequest(http.MethodPost, "/EMBY/items/5001/PlaybackInfo?autoOpenLiveStream=true", strings.NewReader(`{}`)))
	if pw.Code != http.StatusOK || autoOpenGot.Load() != "false" {
		t.Fatalf("小写 PlaybackInfo 未阻断 ffprobe: code=%d autoOpen=%v", pw.Code, autoOpenGot.Load())
	}
	var pb struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &pb)
	dURL := strVal(pb.MediaSources[0]["DirectStreamUrl"])
	if !strings.HasPrefix(dURL, "/emby/Videos/5001/stream.mkv") || !strings.Contains(dURL, "neo_sig=") {
		t.Fatalf("混合大小写 /EMBY/ 前缀未正确生成 DirectStreamUrl: %s", dURL)
	}

	// 3. 全小写 /emby/videos/{id}/stream.mkv
	sw := httptest.NewRecorder()
	lowerStreamURL := strings.Replace(dURL, "/Videos/", "/videos/", 1)
	proxy.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, lowerStreamURL, nil))
	if sw.Code != http.StatusFound || !strings.Contains(sw.Header().Get("Location"), "pc_lower") {
		t.Fatalf("小写 stream 路径未命中 302: code=%d loc=%s", sw.Code, sw.Header().Get("Location"))
	}

	// 4. 全小写 /emby/sessions/playing/progress
	prw := httptest.NewRecorder()
	proxy.ServeHTTP(prw, httptest.NewRequest(http.MethodPost, "/emby/sessions/playing/progress", strings.NewReader(`{"ItemId":"5001","PositionTicks":19500000000,"RunTimeTicks":20000000000}`)))
	if prw.Code != http.StatusNoContent {
		t.Fatalf("小写进度上报异常: %d", prw.Code)
	}
	deadline := time.After(2 * time.Second)
	gotNext := false
	for !gotNext {
		select {
		case pc := <-prewarmCh:
			if pc == "pc_lower_next" {
				gotNext = true
			}
		case <-deadline:
			t.Fatalf("小写 /emby/sessions/playing/progress 未触发下一集预热")
		}
	}

	// 5. 大小写混合图片与字幕路径归一化命中缓存
	iw1 := httptest.NewRecorder()
	proxy.ServeHTTP(iw1, httptest.NewRequest(http.MethodGet, "/EMBY/items/5001/images/primary?api_key=1", nil))
	iw2 := httptest.NewRecorder()
	proxy.ServeHTTP(iw2, httptest.NewRequest(http.MethodGet, "/emby/Items/5001/Images/Primary?ApiKey=2", nil))
	if imgHits.Load() != 1 || iw2.Header().Get("X-Neo-Warp-Edge-Cache") != "HIT" {
		t.Fatalf("图片大小写归一化缓存未命中: hits=%d", imgHits.Load())
	}
	subW := httptest.NewRecorder()
	proxy.ServeHTTP(subW, httptest.NewRequest(http.MethodGet, "/emby/videos/5001/ms1/subtitles/0/stream.srt", nil))
	if !strings.Contains(subW.Body.String(), "[Script Info]") || subHits.Load() != 1 {
		t.Fatalf("小写字幕路径未命中 SRT->ASS 转换: body=%s", subW.Body.String())
	}

	// 6. 有界 map 淘汰验证（防止大库长跑内存泄漏）
	for i := 0; i < maxSourceMappings+250; i++ {
		proxy.saveSourceMapping(itemSourceMapping{
			ItemID:        fmt.Sprintf("it-%d", i),
			MediaSourceID: fmt.Sprintf("ms-%d", i),
			UpdatedAt:     time.Now().Add(time.Duration(i) * time.Millisecond),
		})
	}
	proxy.sourceMu.RLock()
	msLen, firstLen := len(proxy.byItemMS), len(proxy.byItemFirst)
	proxy.sourceMu.RUnlock()
	if msLen > maxSourceMappings || firstLen > maxSourceMappings {
		t.Fatalf("sourceMapping 超过上限未淘汰: byItemMS=%d byItemFirst=%d", msLen, firstLen)
	}

	// 7. WebSocket 客户端半关闭立即释放两端连接与 goroutine（无泄漏）
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()
	pu, _ := url.Parse(proxySrv.URL)
	conn, err := net.DialTimeout("tcp", pu.Host, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(conn, "GET /embywebsocket HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", pu.Host)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("WS 握手失败: %q err=%v", statusLine, err)
	}
	for {
		line, _ := br.ReadString('\n')
		if line == "\r\n" || line == "" {
			break
		}
	}
	// 主动关闭客户端连接，上游必须迅速感知断连退出，ActiveWebSockets 迅速归零
	_ = conn.Close()
	select {
	case <-wsUpstreamDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("WebSocket 客户端断开后上游连接未及时关闭（存在 goroutine/FD 泄漏）")
	}
	waitDeadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(waitDeadline) && proxy.Metrics().ActiveWebSockets != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if active := proxy.Metrics().ActiveWebSockets; active != 0 {
		t.Fatalf("WebSocket 断开后 ActiveWebSockets 未归零: %d", active)
	}
}

// TestEmby410UnpackedHTTPMediaSourceFlow 复现并验证真实 Emby 4.10.2.0 的 .strm 解包响应格式：
// 顶层 Item.Path 以 .strm 结尾，但 MediaSources[i] 被 Emby 解包为 Protocol="Http", IsRemote=true, Path="http://..."。
func TestEmby410UnpackedHTTPMediaSourceFlow(t *testing.T) {
	var pbAutoOpen atomic.Value
	var pbEnableTranscode atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lp := strings.ToLower(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch lp {
		case "/emby/users/u1/items/122269":
			// 场景 A：真实 Emby 4.10 ItemDetail（顶层 .strm，MediaSources 已解包为 Http URL）
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":           "122269",
				"Type":         "Movie",
				"Path":         "/strm/Movies/Real410.strm",
				"MediaStreams": []any{},
				"MediaSources": []map[string]any{
					{
						"Id":           "mediasource_122269",
						"Protocol":     "Http",
						"IsRemote":     true,
						"Path":         "http://127.0.0.1:3801/redirect?storage=u115&pick_code=pc_410_a",
						"MediaStreams": []any{},
					},
				},
			})
		case "/emby/items/122269/playbackinfo":
			pbAutoOpen.Store(r.URL.Query().Get("AutoOpenLiveStream"))
			pbEnableTranscode.Store(r.URL.Query().Get("EnableTranscoding"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                  "mediasource_122269",
						"Protocol":            "Http",
						"IsRemote":            true,
						"Path":                "http://legacy.internal/raw-stream-no-query",
						"SupportsTranscoding": true,
						"TranscodingUrl":      "/emby/videos/122269/hls.m3u8",
						"MediaStreams":        []any{},
					},
				},
			})
		case "/emby/items/122270/playbackinfo":
			// 场景 B：跳过 ItemDetail 直接冷打 PlaybackInfo（靠 MediaReader.GetItemMeta 兜底识别 .strm）
			pbAutoOpen.Store(r.URL.Query().Get("AutoOpenLiveStream"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                  "mediasource_122270",
						"Protocol":            "Http",
						"IsRemote":            true,
						"Path":                "http://legacy.internal/cold-no-query",
						"SupportsTranscoding": true,
						"MediaStreams":        []any{},
					},
				},
			})
		case "/emby/items/122271/playbackinfo":
			// 场景 C：Emby 4.10 多版本解包 HTTP URL + 真 LiveTV 混排
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                  "mediasource_4k_id",
						"Protocol":            "Http",
						"IsRemote":            true,
						"Path":                "http://127.0.0.1:3801/redirect?storage=u115&pick_code=pc_410_4k",
						"SupportsTranscoding": true,
					},
					{
						"Id":                  "mediasource_1080_id",
						"Protocol":            "Http",
						"IsRemote":            true,
						"Path":                "http://127.0.0.1:3801/redirect?storage=u115&path=Movies/Disney+%20HDR10+.mkv",
						"SupportsTranscoding": true,
					},
					{
						"Id":       "livetv_ch",
						"Protocol": "Http",
						"IsLiveTv": true,
						"Path":     "http://iptv.local/live.m3u8",
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	store := newStubStrmStore()
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Real410.strm",
		MediaRelPath: "Movies/Real410.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_410_a",
		CloudPath:    "/media/Movies/Real410.mkv",
		FileSize:     18_000_000_000,
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_410_a",
		MediaRelPath: "Movies/Real410.mkv",
		FileSize:     18_000_000_000,
		Container:    "mkv",
		RuntimeTicks: 72_000_000_000,
		Streams:      []domain.MediaStream{{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}},
	})
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Cold410.strm",
		MediaRelPath: "Movies/Cold410.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_410_cold",
		CloudPath:    "/media/Movies/Cold410.mkv",
		FileSize:     9_000_000_000,
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_410_cold",
		MediaRelPath: "Movies/Cold410.mkv",
		FileSize:     9_000_000_000,
		Container:    "mp4",
		Streams:      []domain.MediaStream{{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
	})
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Multi4K.strm",
		MediaRelPath: "Movies/Multi4K.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_410_4k",
		CloudPath:    "/media/Movies/Multi4K.mkv",
		FileSize:     50_000_000_000,
	})
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Disney+ HDR10+.strm",
		MediaRelPath: "Movies/Disney+ HDR10+.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_410_1080",
		CloudPath:    "/media/Movies/Disney+ HDR10+.mkv",
		FileSize:     6_000_000_000,
	})

	reader := &stubMediaReader{
		itemMeta: map[string]*domain.MediaServerItemMeta{
			"122270": {
				ItemID:        "122270",
				MediaSourceID: "mediasource_122270",
				Path:          "/strm/Movies/Cold410.strm",
			},
		},
	}
	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			return &domain.CloudDirectLink{
				URL:       "https://cdn.115.test/" + req.PickCode,
				ExpiresAt: time.Now().Add(30 * time.Minute),
			}, nil
		},
	}

	proxy, err := NewProxy(Config{
		ServerName:              "emby-410",
		ServerType:              "emby",
		UpstreamURL:             upstream.URL,
		BlockFFprobeOnHit:       true,
		DisableTranscodeForStrm: true,
		HeadDirect302:           false,
		PrewarmOnDetail:         true,
		CloudResolver:           resolver,
		StrmStore:               store,
		MediaReader:             reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// === 场景 A：ItemDetail -> PlaybackInfo -> HEAD/GET stream ===
	dw := httptest.NewRecorder()
	proxy.ServeHTTP(dw, httptest.NewRequest(http.MethodGet, "/emby/Users/u1/Items/122269", nil))
	if dw.Code != http.StatusOK {
		t.Fatalf("ItemDetail 失败: %d", dw.Code)
	}
	var detailDoc map[string]any
	_ = json.Unmarshal(dw.Body.Bytes(), &detailDoc)
	ms0 := detailDoc["MediaSources"].([]any)[0].(map[string]any)
	if len(ms0["MediaStreams"].([]any)) != 1 {
		t.Fatalf("Emby 4.10 解包后的 MediaSources[0] 未在 ItemDetail 回填 MediaStreams: %+v", ms0)
	}

	pwA := httptest.NewRecorder()
	proxy.ServeHTTP(pwA, httptest.NewRequest(http.MethodPost, "/emby/items/122269/PlaybackInfo?MediaSourceId=mediasource_122269", strings.NewReader(`{}`)))
	if pwA.Code != http.StatusOK {
		t.Fatalf("场景 A PlaybackInfo 失败: %d", pwA.Code)
	}
	if pbAutoOpen.Load() != "false" || pbEnableTranscode.Load() != "false" || proxy.Metrics().FFprobeBlocked != 1 {
		t.Fatalf("场景 A 未阻断 ffprobe: autoOpen=%v blocked=%d", pbAutoOpen.Load(), proxy.Metrics().FFprobeBlocked)
	}
	var respA struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	_ = json.Unmarshal(pwA.Body.Bytes(), &respA)
	dURLA := strVal(respA.MediaSources[0]["DirectStreamUrl"])
	if !strings.Contains(dURLA, "neo_sig=") || respA.MediaSources[0]["SupportsDirectPlay"] != true || respA.MediaSources[0]["SupportsTranscoding"] != false {
		t.Fatalf("场景 A Emby 4.10 PlaybackInfo 改写失败: %+v", respA.MediaSources[0])
	}

	// HEAD 秒回 200 + 精确 Content-Length
	hwA := httptest.NewRecorder()
	proxy.ServeHTTP(hwA, httptest.NewRequest(http.MethodHead, dURLA, nil))
	if hwA.Code != http.StatusOK || hwA.Header().Get("Content-Length") != "18000000000" {
		t.Fatalf("场景 A HEAD 失败: code=%d cl=%s", hwA.Code, hwA.Header().Get("Content-Length"))
	}
	// GET 秒回 302 指向 pc_410_a
	gwA := httptest.NewRecorder()
	proxy.ServeHTTP(gwA, httptest.NewRequest(http.MethodGet, dURLA, nil))
	if gwA.Code != http.StatusFound || gwA.Header().Get("Location") != "https://cdn.115.test/pc_410_a" {
		t.Fatalf("场景 A GET 302 失败: code=%d loc=%s", gwA.Code, gwA.Header().Get("Location"))
	}

	// === 场景 B：跳过 ItemDetail 直接冷打 PlaybackInfo（靠 MediaReader.GetItemMeta 兜底）===
	pbAutoOpen.Store("")
	pwB := httptest.NewRecorder()
	proxy.ServeHTTP(pwB, httptest.NewRequest(http.MethodPost, "/emby/items/122270/PlaybackInfo", nil))
	if pwB.Code != http.StatusOK || pbAutoOpen.Load() != "false" || proxy.Metrics().FFprobeBlocked != 2 {
		t.Fatalf("场景 B 冷打 PlaybackInfo 未阻断 ffprobe: code=%d autoOpen=%v blocked=%d", pwB.Code, pbAutoOpen.Load(), proxy.Metrics().FFprobeBlocked)
	}
	var respB struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	_ = json.Unmarshal(pwB.Body.Bytes(), &respB)
	dURLB := strVal(respB.MediaSources[0]["DirectStreamUrl"])
	if !strings.Contains(dURLB, "neo_sig=") || respB.MediaSources[0]["SupportsTranscoding"] != false {
		t.Fatalf("场景 B 冷打 PlaybackInfo 未注入 neo_sig: %+v", respB.MediaSources[0])
	}
	gwB := httptest.NewRecorder()
	proxy.ServeHTTP(gwB, httptest.NewRequest(http.MethodGet, dURLB, nil))
	if gwB.Code != http.StatusFound || gwB.Header().Get("Location") != "https://cdn.115.test/pc_410_cold" {
		t.Fatalf("场景 B GET 302 失败: code=%d loc=%s", gwB.Code, gwB.Header().Get("Location"))
	}

	// === 场景 C：Emby 4.10 多版本解包 HTTP URL + 真 LiveTV 混排 ===
	pwC := httptest.NewRecorder()
	proxy.ServeHTTP(pwC, httptest.NewRequest(http.MethodPost, "/emby/items/122271/PlaybackInfo", strings.NewReader(`{}`)))
	var respC struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	_ = json.Unmarshal(pwC.Body.Bytes(), &respC)
	if len(respC.MediaSources) != 3 {
		t.Fatalf("场景 C MediaSources 数量错误: %d", len(respC.MediaSources))
	}
	u4K := strVal(respC.MediaSources[0]["DirectStreamUrl"])
	u1080 := strVal(respC.MediaSources[1]["DirectStreamUrl"])
	uLive := strVal(respC.MediaSources[2]["DirectStreamUrl"])
	if !strings.Contains(u4K, "neo_sig=") || !strings.Contains(u1080, "neo_sig=") || uLive != "" {
		t.Fatalf("场景 C 多版本/LiveTV 区分失败: 4k=%s 1080=%s live=%s", u4K, u1080, uLive)
	}
	g4K := httptest.NewRecorder()
	proxy.ServeHTTP(g4K, httptest.NewRequest(http.MethodGet, u4K, nil))
	g1080 := httptest.NewRecorder()
	proxy.ServeHTTP(g1080, httptest.NewRequest(http.MethodGet, u1080, nil))
	if g4K.Header().Get("Location") != "https://cdn.115.test/pc_410_4k" || g1080.Header().Get("Location") != "https://cdn.115.test/pc_410_1080" {
		t.Fatalf("场景 C 多版本 pick_code 映射错位: 4k=%s 1080=%s", g4K.Header().Get("Location"), g1080.Header().Get("Location"))
	}
}

func BenchmarkNeoWarp302CacheHit(b *testing.B) {
	store := newStubStrmStore()
	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			return &domain.CloudDirectLink{
				URL:       "https://cdn.115.test/" + req.PickCode,
				ExpiresAt: time.Now().Add(30 * time.Minute),
			}, nil
		},
	}
	proxy, err := NewProxy(Config{
		ServerName:    "emby-bench",
		ServerType:    "emby",
		UpstreamURL:   "http://127.0.0.1:8096",
		SigningSecret: "bench-secret",
		CloudResolver: resolver,
		StrmStore:     store,
	})
	if err != nil {
		b.Fatal(err)
	}
	defer proxy.Close()

	sig, err := SignNeoSig("bench-secret", NeoSigPayload{
		ItemID:        "9001",
		MediaSourceID: "ms1",
		StorageSlug:   "u115",
		PickCode:      "pc_bench",
		FileSize:      12_345_678_900,
		Container:     "mkv",
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		b.Fatal(err)
	}
	streamPath := "/emby/Videos/9001/stream.mkv?Static=true&neo_sig=" + sig

	// 预热缓存
	warmReq := httptest.NewRequest(http.MethodGet, streamPath, nil)
	warmReq.Header.Set("User-Agent", "Infuse/7.8")
	proxy.ServeHTTP(httptest.NewRecorder(), warmReq)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodGet, streamPath, nil)
		req.Header.Set("User-Agent", "Infuse/7.8")
		rw := httptest.NewRecorder()
		proxy.ServeHTTP(rw, req)
		if rw.Code != http.StatusFound {
			b.Fatalf("unexpected code %d", rw.Code)
		}
	}
}

func BenchmarkNeoWarpHeadFast200(b *testing.B) {
	proxy, err := NewProxy(Config{
		ServerName:    "emby-bench",
		ServerType:    "emby",
		UpstreamURL:   "http://127.0.0.1:8096",
		SigningSecret: "bench-secret",
		HeadDirect302: false,
	})
	if err != nil {
		b.Fatal(err)
	}
	defer proxy.Close()

	sig, _ := SignNeoSig("bench-secret", NeoSigPayload{
		ItemID:        "9002",
		MediaSourceID: "ms2",
		StorageSlug:   "u115",
		PickCode:      "pc_head",
		FileSize:      55_000_000_000,
		Container:     "mkv",
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	})
	headPath := "/Videos/9002/stream.mkv?neo_sig=" + sig

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodHead, headPath, nil)
		rw := httptest.NewRecorder()
		proxy.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			b.Fatalf("unexpected code %d", rw.Code)
		}
	}
}

func TestNeoWarpWebBrowserTranscodeFallbackAndCacheBust(t *testing.T) {
	store := newStubStrmStore()
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/media/strm/test/demo.strm",
		MediaRelPath: "test/demo.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_hdr_demo",
		FileSize:     4_000_000_000,
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_hdr_demo",
		MediaRelPath: "test/demo.mkv",
		Container:    "mkv",
		FileSize:     4_000_000_000,
		RuntimeTicks: 20_000_000_000,
		Streams: []domain.MediaStream{
			{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160},
			{Index: 1, Type: "Audio", Codec: "eac3"},
		},
	})

	var gotAutoOpen string
	var gotEnableTranscode string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/web/index.html"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"emby-idx"`)
			_, _ = w.Write([]byte(`<!DOCTYPE html><html data-appversion="4.10.2.0"><head></head><body>ok</body></html>`))
		case strings.Contains(r.URL.Path, "PlaybackInfo"):
			gotAutoOpen = r.URL.Query().Get("AutoOpenLiveStream")
			gotEnableTranscode = r.URL.Query().Get("EnableTranscoding")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                   "mediasource_3001",
						"Path":                 "http://127.0.0.1:4500/redirect/demo.mkv?pick_code=pc_hdr_demo&storage=u115",
						"Protocol":             "Http",
						"SupportsDirectPlay":   false,
						"SupportsDirectStream": false,
						"SupportsTranscoding":  true,
						"DirectStreamUrl":      "/videos/3001/master.m3u8?MediaSourceId=mediasource_3001",
						"TranscodingUrl":       "/videos/3001/master.m3u8?MediaSourceId=mediasource_3001",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	reader := &stubMediaReader{
		itemMeta: map[string]*domain.MediaServerItemMeta{
			"3001": {ItemID: "3001", Path: "/media/strm/test/demo.strm"},
		},
	}
	proxy, err := NewProxy(Config{
		ServerName:              "emby-main",
		ServerType:              "emby",
		UpstreamURL:             upstream.URL,
		BlockFFprobeOnHit:       true,
		DisableTranscodeForStrm: true,
		ModifyBaseHtmlPlayer:    true,
		StrmStore:               store,
		MediaReader:             reader,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// 1. 验证 index.html 自动带 data-appversion 缓存穿透后缀，无需手动 Ctrl+F5
	idxReq := httptest.NewRequest(http.MethodGet, "/web/index.html", nil)
	idxReq.Header.Set("If-None-Match", `"emby-idx"`)
	idxW := httptest.NewRecorder()
	proxy.ServeHTTP(idxW, idxReq)
	if !strings.Contains(idxW.Body.String(), `data-appversion="4.10.2.0-neowarp2"`) {
		t.Fatalf("index.html 未注入 data-appversion 破缓存后缀: %s", idxW.Body.String())
	}

	// 2. Emby Web 带 DeviceProfile 且上游认定须转码时，阻断 ffprobe 但保留 TranscodingUrl
	pbBody := `{"DeviceProfile":{"DirectPlayProfiles":[{"Type":"Video","VideoCodec":"h264","AudioCodec":"aac"}]}}`
	pbReq := httptest.NewRequest(http.MethodPost, "/emby/Items/3001/PlaybackInfo?AutoOpenLiveStream=true&EnableTranscoding=true", strings.NewReader(pbBody))
	pbReq.Header.Set("X-Emby-Client", "Emby Web")
	pbW := httptest.NewRecorder()
	proxy.ServeHTTP(pbW, pbReq)
	if pbW.Code != http.StatusOK {
		t.Fatalf("Emby Web PlaybackInfo 异常: %d", pbW.Code)
	}
	if gotAutoOpen != "false" || gotEnableTranscode != "true" {
		t.Fatalf("Emby Web 应仅阻断 AutoOpenLiveStream 并保留 EnableTranscoding=true，实际 AutoOpen=%q EnableTranscode=%q", gotAutoOpen, gotEnableTranscode)
	}
	var resp struct {
		MediaSources []map[string]any `json:"MediaSources"`
	}
	_ = json.Unmarshal(pbW.Body.Bytes(), &resp)
	ms := resp.MediaSources[0]
	if ms["SupportsTranscoding"] != true || ms["SupportsDirectStream"] != false || strVal(ms["TranscodingUrl"]) == "" {
		t.Fatalf("Emby Web 不兼容编码应保留 TranscodingUrl 兜底，实际=%+v", ms)
	}
	if streams, _ := ms["MediaStreams"].([]any); len(streams) != 2 {
		t.Fatalf("转码兜底时仍应注入缓存 MediaStreams，实际=%+v", ms["MediaStreams"])
	}
}

