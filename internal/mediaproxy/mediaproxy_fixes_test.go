package mediaproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// TestNeoWarpVideoStreamVerifyItemAndMediaSourceBinding 验证 P0-3：
// neo_sig 验签后必须强制校验 payload.ItemID == itemID 及 MediaSourceId 绑定，严禁跨条目/跨版本复放令牌。
func TestNeoWarpVideoStreamVerifyItemAndMediaSourceBinding(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("upstream-auth-required"))
	}))
	defer upstream.Close()

	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			return &domain.CloudDirectLink{
				URL:       "https://cdn.115.test/" + req.PickCode,
				ExpiresAt: time.Now().Add(10 * time.Minute),
			}, nil
		},
	}

	const secret = "binding-test-secret"
	proxy, err := NewProxy(Config{
		ServerName:    "emby-main",
		ServerType:    "emby",
		UpstreamURL:   upstream.URL,
		SigningSecret: secret,
		CloudResolver: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	sig, err := SignNeoSig(secret, NeoSigPayload{
		ItemID:        "1001",
		MediaSourceID: "ms_4k",
		StorageSlug:   "u115",
		PickCode:      "pc_4k",
		FileSize:      1024,
		Container:     "mkv",
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 跨 ItemID 复放合法签名（拿着 1001 的 neo_sig 访问 2002）-> 必须丢弃 fast-path 并回源上游鉴权
	reqMismatchItem := httptest.NewRequest(http.MethodGet, "/emby/Videos/2002/stream.mkv?MediaSourceId=ms_4k&neo_sig="+sig, nil)
	rwItem := httptest.NewRecorder()
	proxy.ServeHTTP(rwItem, reqMismatchItem)
	if rwItem.Code != http.StatusUnauthorized {
		t.Fatalf("跨 ItemID 复放 neo_sig 应回源上游鉴权(401)，实际=%d Location=%q", rwItem.Code, rwItem.Header().Get("Location"))
	}
	if resolver.calls.Load() != 0 {
		t.Fatalf("跨 ItemID 复放不应触发云盘直链解析，calls=%d", resolver.calls.Load())
	}

	// 2. 同 ItemID 但 MediaSourceId 不一致 -> 必须丢弃 fast-path 并回源上游
	reqMismatchMS := httptest.NewRequest(http.MethodGet, "/emby/Videos/1001/stream.mkv?MediaSourceId=mediasource_ms_1080p&neo_sig="+sig, nil)
	rwMS := httptest.NewRecorder()
	proxy.ServeHTTP(rwMS, reqMismatchMS)
	if rwMS.Code != http.StatusUnauthorized {
		t.Fatalf("MediaSourceId 不匹配时应回源上游鉴权(401)，实际=%d Location=%q", rwMS.Code, rwMS.Header().Get("Location"))
	}
	if resolver.calls.Load() != 0 {
		t.Fatalf("MediaSourceId 不匹配不应触发云盘直链解析，calls=%d", resolver.calls.Load())
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("期望 2 次不匹配请求均透传上游，实际=%d", upstreamHits.Load())
	}

	// 3. ItemID 与 MediaSourceId（含 mediasource_ 前缀归一化）完全匹配 -> 命中 fast-path 秒回 302
	reqOK := httptest.NewRequest(http.MethodGet, "/emby/Videos/1001/stream.mkv?MediaSourceId=mediasource_ms_4k&neo_sig="+sig, nil)
	rwOK := httptest.NewRecorder()
	proxy.ServeHTTP(rwOK, reqOK)
	if rwOK.Code != http.StatusFound || rwOK.Header().Get("Location") != "https://cdn.115.test/pc_4k" {
		t.Fatalf("合法绑定请求应 302 命中 fast-path，实际 code=%d loc=%q", rwOK.Code, rwOK.Header().Get("Location"))
	}
	if proxy.metrics.neoSigFastPath.Load() != 1 {
		t.Fatalf("期望 neoSigFastPath=1，实际=%d", proxy.metrics.neoSigFastPath.Load())
	}
}

// TestNeoWarpPlaybackInfoGET 验证 P1-11：
// 拦截 GET (/emby)?/Items/{id}/PlaybackInfo，跳过请求体改写但完整执行 Query 阻断 ffprobe、MediaStreams 回填与 neo_sig 签发。
func TestNeoWarpPlaybackInfoGET(t *testing.T) {
	var gotMethod, gotAutoOpen, gotEnableTranscode atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emby/Items/777/PlaybackInfo" {
			gotMethod.Store(r.Method)
			gotAutoOpen.Store(r.URL.Query().Get("AutoOpenLiveStream"))
			gotEnableTranscode.Store(r.URL.Query().Get("EnableTranscoding"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                 "mediasource_777a",
						"Path":               "/strm/Movies/Interstellar.strm",
						"SupportsDirectPlay": true,
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	store := newStubStrmStore()
	_ = store.UpsertStrmRecord(context.Background(), &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Interstellar.strm",
		MediaRelPath: "Movies/Interstellar.mkv",
		StorageSlug:  "u115",
		PickCode:     "pc_interstellar",
		FileSize:     8_000_000_000,
	})
	_ = store.UpsertStrmMediaInfo(context.Background(), &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "pc_interstellar",
		MediaRelPath: "Movies/Interstellar.mkv",
		Container:    "mkv",
		FileSize:     8_000_000_000,
		RuntimeTicks: 101_400_000_000,
		Streams: []domain.MediaStream{
			{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160},
		},
	})
	reader := &stubMediaReader{
		itemMeta: map[string]*domain.MediaServerItemMeta{
			"777": {ItemID: "777", MediaSourceID: "777a", Path: "/strm/Movies/Interstellar.strm"},
		},
	}
	resolver := &stubCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			return &domain.CloudDirectLink{
				URL:       "https://cdn.115.test/" + req.PickCode,
				ExpiresAt: time.Now().Add(time.Hour),
			}, nil
		},
	}

	proxy, err := NewProxy(Config{
		ServerName:              "emby-main",
		ServerType:              "emby",
		UpstreamURL:             upstream.URL,
		SigningSecret:           "get-pb-secret",
		StrmStore:               store,
		MediaReader:             reader,
		CloudResolver:           resolver,
		BlockFFprobeOnHit:       true,
		DisableTranscodeForStrm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	req := httptest.NewRequest(http.MethodGet, "/emby/Items/777/PlaybackInfo?UserId=u1", nil)
	req.Header.Set("X-Emby-Authorization", `MediaBrowser Client="Infuse", Device="AppleTV", Token="tok_from_xemby_header"`)
	rw := httptest.NewRecorder()
	proxy.ServeHTTP(rw, req)

	if rw.Code != http.StatusOK {
		t.Fatalf("GET PlaybackInfo 期望 200，实际=%d body=%s", rw.Code, rw.Body.String())
	}
	if gotMethod.Load() != http.MethodGet {
		t.Fatalf("应保持 GET 转发上游，实际=%v", gotMethod.Load())
	}
	if gotAutoOpen.Load() != "false" || gotEnableTranscode.Load() != "false" {
		t.Fatalf("GET PlaybackInfo 应阻断 ffprobe，AutoOpen=%v EnableTranscode=%v", gotAutoOpen.Load(), gotEnableTranscode.Load())
	}

	var doc struct {
		MediaSources []struct {
			Container       string           `json:"Container"`
			Size            int64            `json:"Size"`
			DirectStreamUrl string           `json:"DirectStreamUrl"`
			MediaStreams    []map[string]any `json:"MediaStreams"`
		} `json:"MediaSources"`
	}
	if err := json.Unmarshal(rw.Body.Bytes(), &doc); err != nil {
		t.Fatalf("解析 GET PlaybackInfo 响应失败: %v", err)
	}
	if len(doc.MediaSources) != 1 || len(doc.MediaSources[0].MediaStreams) != 1 {
		t.Fatalf("GET PlaybackInfo 未补全 MediaStreams: %+v", doc.MediaSources)
	}
	directURL := doc.MediaSources[0].DirectStreamUrl
	if !strings.Contains(directURL, "neo_sig=") || !strings.Contains(directURL, "api_key=tok_from_xemby_header") {
		t.Fatalf("DirectStreamUrl 应同时注入 neo_sig 与从 X-Emby-Authorization 提取的 api_key: %q", directURL)
	}

	// 验证使用签发的 DirectStreamUrl 请求视频流可秒级 302
	u, err := url.Parse(directURL)
	if err != nil {
		t.Fatal(err)
	}
	streamReq := httptest.NewRequest(http.MethodGet, u.RequestURI(), nil)
	streamRW := httptest.NewRecorder()
	proxy.ServeHTTP(streamRW, streamReq)
	if streamRW.Code != http.StatusFound || streamRW.Header().Get("Location") != "https://cdn.115.test/pc_interstellar" {
		t.Fatalf("GET PlaybackInfo 签发的 DirectStreamUrl 应 302 直连，实际 code=%d loc=%q", streamRW.Code, streamRW.Header().Get("Location"))
	}
}

// TestExtractEmbyAuthTokenXEmbyAuthorization 验证 P2-5：
// 同时解析 Authorization 与 X-Emby-Authorization 中的 Token="..."（含 Token 位于首段带认证方案前缀的场景）。
func TestExtractEmbyAuthTokenXEmbyAuthorization(t *testing.T) {
	cases := []struct {
		name   string
		header string
		value  string
		want   string
	}{
		{
			name:   "X-Emby-Authorization 标准多字段",
			header: "X-Emby-Authorization",
			value:  `MediaBrowser Client="Infuse", Device="iPhone", DeviceId="d1", Version="7.8", Token="tok_x_emby_1"`,
			want:   "tok_x_emby_1",
		},
		{
			name:   "X-Emby-Authorization Token 位于首段",
			header: "X-Emby-Authorization",
			value:  `MediaBrowser Token="tok_x_emby_first", Client="VidHub"`,
			want:   "tok_x_emby_first",
		},
		{
			name:   "Authorization 标准头",
			header: "Authorization",
			value:  `MediaBrowser Client="Jellyfin Web", Token="tok_auth_std"`,
			want:   "tok_auth_std",
		},
		{
			name:   "Authorization Emby Token 首段",
			header: "Authorization",
			value:  `Emby Token="tok_emby_first"`,
			want:   "tok_emby_first",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/Items/1/PlaybackInfo", nil)
			req.Header.Set(tc.header, tc.value)
			if got := extractEmbyAuthToken(req); got != tc.want {
				t.Fatalf("extractEmbyAuthToken(%s) = %q, want %q", tc.header, got, tc.want)
			}
		})
	}
}
