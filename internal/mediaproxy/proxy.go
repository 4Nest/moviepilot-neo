package mediaproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const defaultASSHeader = `[Script Info]
ScriptType: v4.00+
PlayResX: 1920
PlayResY: 1080
ScaledBorderAndShadow: yes

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,PingFang SC,62,&H00FFFFFF,&H000000FF,&H00181818,&H64000000,-1,0,0,0,100,100,0,0,1,2.2,1.0,2,40,40,42,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
`

var (
	rePlaybackInfoPath = regexp.MustCompile(`(?i)^/(?:emby/)?items/([^/]+)/playbackinfo$`)
	reVideoStreamPath  = regexp.MustCompile(`(?i)^/(?:emby/)?(?:videos/([^/]+)/(?:stream|original)(?:\.[^/]+)?|items/([^/]+)/download)$`)
	reUserItemDetail   = regexp.MustCompile(`(?i)^/(?:emby/)?users/[^/]+/items/([^/]+)$`)
	rePlayingProgress  = regexp.MustCompile(`(?i)^/(?:emby/)?sessions/playing/progress$`)
	reImagePath        = regexp.MustCompile(`(?i)^/(?:emby/)?items/[^/]+/images/[^/]+(?:/[^/]+)?$`)
	reSubtitlePath     = regexp.MustCompile(`(?i)^/(?:emby/)?videos/[^/]+/[^/]+/subtitles/\d+/stream\.([^/?]+)$`)
	reSRTTimeLine      = regexp.MustCompile(`^(\d{2}):(\d{2}):(\d{2})[,.](\d{3})\s*-->\s*(\d{2}):(\d{2}):(\d{2})[,.](\d{3})`)
	reBaseHTMLCrossOrg = regexp.MustCompile(`(?i)(\.crossOrigin\s*=\s*["']anonymous["']|crossorigin\s*=\s*["']anonymous["'])`)
	reGetCrossOriginFn = regexp.MustCompile(`(?i)(getCrossOriginValue\s*=\s*function\s*\([^)]*\)\s*\{)[^}]*\}`)
	reGetCrossOriginMd = regexp.MustCompile(`(?i)(getCrossOriginValue\s*\([^)]*\)\s*\{)\s*return[^}]*\}`)
	reDataAppVersion   = regexp.MustCompile(`(?i)(data-appversion\s*=\s*["'])([^"']+)(["'])`)
)

const (
	maxSourceMappings = 8192
	sourceMappingTTL  = 24 * time.Hour
	maxPrewarmSeen    = 4096
)

// Proxy 是 Neo-Warp Emby/Jellyfin 极速起播 302 反代中间件（可直接挂入独立 http.Server 或子路由）。
type Proxy struct {
	cfg           Config
	upstreamURL   *url.URL
	transport     *http.Transport
	httpClient    *http.Client
	reverseProxy  *httputil.ReverseProxy
	linkCache     *LinkCache
	imageCache    *EdgeCache
	subtitleCache *EdgeCache
	metrics       *metricsCollector

	sourceMu    sync.RWMutex
	byItemMS    map[string]itemSourceMapping // key: itemID|msID
	byItemFirst map[string]itemSourceMapping // key: itemID

	prewarmMu    sync.Mutex
	prewarmSeen  map[string]time.Time
	prewarmTimes []time.Time
}

// NewProxy 构建 Neo-Warp Emby/Jellyfin 302 反代引擎；若 ServerType=="plex" 立即拒绝。
func NewProxy(cfg Config) (*Proxy, error) {
	upURL, trustedNets, err := cfg.validateAndApplyDefaults()
	if err != nil {
		return nil, err
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 45 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ClientSessionCache: tls.NewLRUClientSessionCache(128),
		},
	}

	metrics := &metricsCollector{}
	rp := httputil.NewSingleHostReverseProxy(upURL)
	rp.Transport = transport
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		origDirector(req)
		req.Host = upURL.Host
	}

	return &Proxy{
		cfg:           cfg,
		upstreamURL:   upURL,
		transport:     transport,
		httpClient:    &http.Client{Transport: transport, Timeout: 30 * time.Second},
		reverseProxy:  rp,
		linkCache:     NewLinkCache(cfg.CloudResolver, cfg.IPBucketMode, trustedNets, cfg.LinkRefreshAhead, cfg.LinkFallbackTTL, metrics),
		imageCache:    NewEdgeCache(cfg.ImageCacheMaxBytes, cfg.ImageCacheTTL),
		subtitleCache: NewEdgeCache(cfg.SubtitleCacheMaxBytes, cfg.SubtitleCacheTTL),
		metrics:       metrics,
		byItemMS:      make(map[string]itemSourceMapping),
		byItemFirst:   make(map[string]itemSourceMapping),
		prewarmSeen:   make(map[string]time.Time),
	}, nil
}

// Metrics 返回实时指标快照。
func (p *Proxy) Metrics() MetricsSnapshot {
	return p.metrics.snapshot()
}

// Close 释放上游 HTTP/2 常驻连接池。
func (p *Proxy) Close() {
	p.transport.CloseIdleConnections()
}

func (p *Proxy) saveSourceMapping(m itemSourceMapping) {
	now := time.Now()
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = now
	}
	p.sourceMu.Lock()
	defer p.sourceMu.Unlock()

	// 容量或 TTL 守卫：防止大媒体库长跑内存无限增长
	if len(p.byItemMS) >= maxSourceMappings || len(p.byItemFirst) >= maxSourceMappings {
		p.evictSourceMappingsLocked(now)
	}
	if m.MediaSourceID != "" {
		p.byItemMS[m.ItemID+"|"+m.MediaSourceID] = m
	}
	p.byItemFirst[m.ItemID] = m
}

func (p *Proxy) evictSourceMappingsLocked(now time.Time) {
	cutoff := now.Add(-sourceMappingTTL)
	for k, v := range p.byItemMS {
		if v.UpdatedAt.Before(cutoff) {
			delete(p.byItemMS, k)
		}
	}
	for k, v := range p.byItemFirst {
		if v.UpdatedAt.Before(cutoff) {
			delete(p.byItemFirst, k)
		}
	}
	// 若仍超限，一次性按 UpdatedAt 排序淘汰最旧的 25%（O(N log N) <1ms，避免持锁抖动）
	evictOldest := func(m map[string]itemSourceMapping, target int) {
		if len(m) <= target {
			return
		}
		type kv struct {
			k  string
			ts time.Time
		}
		list := make([]kv, 0, len(m))
		for k, v := range m {
			list = append(list, kv{k: k, ts: v.UpdatedAt})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ts.Before(list[j].ts) })
		drop := len(m) - target
		for i := 0; i < drop; i++ {
			delete(m, list[i].k)
		}
	}
	target := maxSourceMappings * 3 / 4
	evictOldest(p.byItemMS, target)
	evictOldest(p.byItemFirst, target)
}

func (p *Proxy) lookupSourceMapping(itemID, mediaSourceID string) (itemSourceMapping, bool) {
	now := time.Now()
	p.sourceMu.RLock()
	defer p.sourceMu.RUnlock()
	if mediaSourceID != "" {
		if m, ok := p.byItemMS[itemID+"|"+mediaSourceID]; ok && now.Sub(m.UpdatedAt) <= sourceMappingTTL {
			return m, true
		}
	}
	m, ok := p.byItemFirst[itemID]
	if ok && now.Sub(m.UpdatedAt) <= sourceMappingTTL {
		return m, true
	}
	return itemSourceMapping{}, false
}

func (p *Proxy) buildUpstreamURL(reqPath, rawQuery string) string {
	u := *p.upstreamURL
	u.Path = singleJoiningSlash(p.upstreamURL.Path, reqPath)
	u.RawQuery = rawQuery
	return u.String()
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	}
	return a + b
}

// ServeHTTP 是 Neo-Warp 统一入口，路由所有 Emby/Jellyfin 流量并执行按需加速、缓存与透传。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 1. ClientFilter UA / X-Emby-Client 黑白名单校验
	if !p.allowClient(r) {
		if p.cfg.Logger != nil {
			p.cfg.Logger.WarnContext(r.Context(), "Neo-Warp 客户端过滤规则拦截请求",
				"client", r.Header.Get("X-Emby-Client"), "path", r.URL.Path, "reason", "client_filtered")
		}
		http.Error(w, "client blocked by Neo-Warp filter", http.StatusForbidden)
		return
	}

	// 2. WebSocket (/embywebsocket / /socket) 原生全双工透明升级透传
	if isWebSocketUpgrade(r) {
		p.proxyWebSocket(w, r)
		return
	}

	reqPath := r.URL.Path

	// 3. GET/HEAD /Videos/{id}/stream -> 毫秒级 302 直连（<0.2ms 缓存直出 + singleflight Range 折叠）
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if m := reVideoStreamPath.FindStringSubmatch(reqPath); len(m) > 0 {
			itemID := m[1]
			if itemID == "" {
				itemID = m[2]
			}
			p.handleVideoStream(w, r, itemID)
			return
		}
	}

	// 4. POST/GET /Items/{id}/PlaybackInfo -> 请求侧阻断 ffprobe + 响应侧回填 + 多版本独立 neo_sig
	if r.Method == http.MethodPost || r.Method == http.MethodGet {
		if m := rePlaybackInfoPath.FindStringSubmatch(reqPath); len(m) > 1 {
			p.handlePlaybackInfo(w, r, m[1])
			return
		}
	}

	// 5. POST /Sessions/Playing/Progress -> 阶段 2 片尾 T-180s 按同设备 UA 预解析后 1~2 集
	if r.Method == http.MethodPost && rePlayingProgress.MatchString(reqPath) {
		p.handlePlayingProgress(w, r)
		return
	}

	// 6. GET /Users/{uid}/Items/{id} -> 补全 MediaStreams + 阶段 1 详情页 T-3s 抢跑预热
	if r.Method == http.MethodGet {
		if m := reUserItemDetail.FindStringSubmatch(reqPath); len(m) > 1 {
			p.handleItemDetail(w, r, m[1])
			return
		}
	}

	// 7. Web 端 basehtmlplayer.js 跨域 302 补丁 & 可选 ExternalPlayerUrl 注入
	if r.Method == http.MethodGet {
		lowerPath := strings.ToLower(reqPath)
		if p.cfg.ModifyBaseHtmlPlayer && strings.Contains(lowerPath, "basehtmlplayer.js") {
			p.handleBaseHTMLPlayerPatch(w, r)
			return
		}
		if (p.cfg.ModifyBaseHtmlPlayer || p.cfg.ExternalPlayerURL != "") && (lowerPath == "/web/index.html" || lowerPath == "/index.html") {
			p.handleWebIndexInject(w, r)
			return
		}
	}

	// 8. 归一化缓存键的图片缓存（ImageCache）
	if r.Method == http.MethodGet && reImagePath.MatchString(reqPath) {
		p.handleCachedImage(w, r)
		return
	}

	// 9. 归一化缓存键的字幕缓存 + 带安全护栏的 Emby SRT -> ASS 转换
	if r.Method == http.MethodGet {
		if m := reSubtitlePath.FindStringSubmatch(reqPath); len(m) > 1 {
			p.handleCachedSubtitle(w, r, m[1])
			return
		}
	}

	// 10. 其余全部接口透明反向代理至上游 Emby / Jellyfin
	p.reverseProxy.ServeHTTP(w, r)
}

// handlePlayingProgress 透明转发进度上报并在片尾前 lead_seconds (默认 T-180s) 异步按同设备 UA 预热后 1~2 集。
func (p *Proxy) handlePlayingProgress(w http.ResponseWriter, r *http.Request) {
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		p.reverseProxy.ServeHTTP(w, r)
		return
	}
	_ = r.Body.Close()

	if p.cfg.PrewarmOnProgress && len(bodyBytes) > 0 {
		var prog struct {
			ItemID        string `json:"ItemId"`
			PositionTicks int64  `json:"PositionTicks"`
			RunTimeTicks  int64  `json:"RunTimeTicks"`
		}
		if json.Unmarshal(bodyBytes, &prog) == nil && prog.ItemID != "" {
			rt := prog.RunTimeTicks
			if rt <= 0 {
				if m, ok := p.lookupSourceMapping(prog.ItemID, ""); ok && m.RuntimeTicks > 0 {
					rt = m.RuntimeTicks
				}
			}
			if rt > 0 && prog.PositionTicks > 0 {
				remainSec := (rt - prog.PositionTicks) / 10_000_000
				if remainSec >= 0 && remainSec <= int64(p.cfg.PrewarmLeadSeconds) {
					p.triggerPrewarmNextEpisodes(prog.ItemID, r.Header.Get("User-Agent"), p.linkCache.ResolveIPBucket(r), "progress")
				}
			}
		}
	}

	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	r.ContentLength = int64(len(bodyBytes))
	p.reverseProxy.ServeHTTP(w, r)
}

// handleBaseHTMLPlayerPatch 替换 Emby Web basehtmlplayer.js 中的 crossOrigin="anonymous" 约束以支持浏览器直连 302。
func (p *Proxy) handleBaseHTMLPlayerPatch(w http.ResponseWriter, r *http.Request) {
	upURL := p.buildUpstreamURL(r.URL.Path, r.URL.RawQuery)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upURL, nil)
	if err != nil {
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	copyRequestHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding")
	// 防止浏览器条件缓存返回 304 空体从而绕过 JS 跨域补丁
	upReq.Header.Del("If-None-Match")
	upReq.Header.Del("If-Modified-Since")

	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := readMaybeGzipped(resp)
	if err != nil {
		http.Error(w, "read error", http.StatusBadGateway)
		return
	}

	patched := PatchBaseHTMLPlayerJS(body)
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	if etag := strings.TrimSpace(w.Header().Get("ETag")); etag != "" {
		if strings.HasSuffix(etag, `"`) {
			w.Header().Set("ETag", strings.TrimSuffix(etag, `"`)+`-neowarp2"`)
		} else {
			w.Header().Set("ETag", etag+`-neowarp2`)
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(patched)))
	w.Header().Set("X-Neo-Warp-Patched", "basehtmlplayer")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(patched)
}

// PatchBaseHTMLPlayerJS 移除或中和 Emby/Jellyfin Web 播放器脚本的 anonymous CORS 约束，允许跨域 302 播 115。
func PatchBaseHTMLPlayerJS(src []byte) []byte {
	out := reGetCrossOriginFn.ReplaceAllString(string(src), `${1}return null}`)
	out = reGetCrossOriginMd.ReplaceAllString(out, `${1}return null}`)
	out = reBaseHTMLCrossOrg.ReplaceAllStringFunc(out, func(m string) string {
		if strings.HasPrefix(m, ".") {
			return ".crossOrigin=null"
		}
		return ""
	})
	out = strings.ReplaceAll(out, `setAttribute("crossorigin","anonymous")`, `removeAttribute("crossorigin")`)
	out = strings.ReplaceAll(out, `setAttribute('crossorigin','anonymous')`, `removeAttribute('crossorigin')`)
	return []byte(out)
}

func (p *Proxy) handleWebIndexInject(w http.ResponseWriter, r *http.Request) {
	upURL := p.buildUpstreamURL(r.URL.Path, r.URL.RawQuery)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upURL, nil)
	if err != nil {
		p.reverseProxy.ServeHTTP(w, r)
		return
	}
	copyRequestHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding")
	upReq.Header.Del("If-None-Match")
	upReq.Header.Del("If-Modified-Since")

	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	body, err := readMaybeGzipped(resp)
	if err != nil {
		http.Error(w, "read error", http.StatusBadGateway)
		return
	}

	htmlStr := string(body)
	if p.cfg.ModifyBaseHtmlPlayer {
		htmlStr = reDataAppVersion.ReplaceAllStringFunc(htmlStr, func(match string) string {
			sub := reDataAppVersion.FindStringSubmatch(match)
			if len(sub) != 4 || strings.Contains(sub[2], "-neowarp") {
				return match
			}
			return sub[1] + sub[2] + "-neowarp2" + sub[3]
		})
	}
	if p.cfg.ExternalPlayerURL != "" {
		scriptTag := fmt.Sprintf(`<script defer src=%q></script></body>`, p.cfg.ExternalPlayerURL)
		htmlStr = strings.Replace(htmlStr, "</body>", scriptTag, 1)
	}
	out := []byte(htmlStr)
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	if etag := strings.TrimSpace(w.Header().Get("ETag")); etag != "" {
		if strings.HasSuffix(etag, `"`) {
			w.Header().Set("ETag", strings.TrimSuffix(etag, `"`)+`-neowarp2"`)
		} else {
			w.Header().Set("ETag", etag+`-neowarp2`)
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(out)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
}

func (p *Proxy) handleCachedImage(w http.ResponseWriter, r *http.Request) {
	key := NormalizedCacheKey(r.URL)
	if body, ct, etag, ok := p.imageCache.Get(key); ok {
		p.metrics.imageCacheHits.Add(1)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("X-Neo-Warp-Edge-Cache", "HIT")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}

	upURL := p.buildUpstreamURL(r.URL.Path, r.URL.RawQuery)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upURL, nil)
	if err != nil {
		http.Error(w, "upstream image error", http.StatusBadGateway)
		return
	}
	copyRequestHeaders(upReq.Header, r.Header)
	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, "upstream image error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		http.Error(w, "image read error", http.StatusBadGateway)
		return
	}
	if resp.StatusCode == http.StatusOK && len(body) > 0 {
		p.imageCache.Set(key, body, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"))
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("X-Neo-Warp-Edge-Cache", "MISS")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func (p *Proxy) handleCachedSubtitle(w http.ResponseWriter, r *http.Request, format string) {
	ua := r.Header.Get("User-Agent")
	// 当客户端/格式允许安全 SRT->ASS 时纳入缓存键区分，避免污染不兼容客户端
	allowASS := p.cfg.EnableEmbySRTToASS && shouldConsiderSRTToASS(format, ua)
	key := NormalizedCacheKey(r.URL)
	if allowASS {
		key += "|ass=1"
	}

	if body, ct, etag, ok := p.subtitleCache.Get(key); ok {
		p.metrics.subtitleCacheHits.Add(1)
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("X-Neo-Warp-Edge-Cache", "HIT")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}

	upURL := p.buildUpstreamURL(r.URL.Path, r.URL.RawQuery)
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upURL, nil)
	if err != nil {
		http.Error(w, "upstream subtitle error", http.StatusBadGateway)
		return
	}
	copyRequestHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding")

	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, "upstream subtitle error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := readMaybeGzipped(resp)
	if err != nil {
		http.Error(w, "subtitle read error", http.StatusBadGateway)
		return
	}

	ct := resp.Header.Get("Content-Type")
	outBody := body
	if resp.StatusCode == http.StatusOK && allowASS {
		converted, didConvert := SafeConvertSRTToASS(body, p.cfg.ASSStyleHeader)
		if didConvert {
			outBody = converted
			ct = "text/x-ssa; charset=utf-8"
			p.metrics.srtConvertedToASS.Add(1)
		} else {
			p.metrics.srtGuardSkipped.Add(1)
		}
	}

	if resp.StatusCode == http.StatusOK && len(outBody) > 0 {
		p.subtitleCache.Set(key, outBody, ct, resp.Header.Get("ETag"))
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-Neo-Warp-Edge-Cache", "MISS")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(outBody)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(outBody)
}

func shouldConsiderSRTToASS(format, ua string) bool {
	f := strings.ToLower(strings.TrimSpace(format))
	// 严禁误伤 WebVTT / ASS / SSA / SUP / TTML
	if f != "srt" && f != "subrip" {
		return false
	}
	lua := strings.ToLower(ua)
	// Apple 原生 AVPlayer / Safari 对字幕 MIME/格式强校验时跳过转换
	if strings.Contains(lua, "applecoremedia") || strings.Contains(lua, "avplayer") {
		return false
	}
	return true
}

// SafeConvertSRTToASS 带严格格式安全护栏的 SRT -> ASS 样式转换：
// 仅在确认正文非 WebVTT / ASS / XML 且包含合法 SRT 时间轴行时才执行转换，杜绝破坏字幕。
func SafeConvertSRTToASS(raw []byte, assHeader string) ([]byte, bool) {
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) // 去除 UTF-8 BOM
	trimmed := strings.TrimSpace(string(cleaned))
	if trimmed == "" {
		return raw, false
	}
	upperHead := strings.ToUpper(trimmed)
	if strings.HasPrefix(upperHead, "WEBVTT") ||
		strings.Contains(upperHead, "[SCRIPT INFO]") ||
		strings.HasPrefix(upperHead, "<?XML") ||
		strings.HasPrefix(upperHead, "<TT") {
		return raw, false
	}

	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	blocks := strings.Split(normalized, "\n\n")
	var events strings.Builder
	dialogueCount := 0

	for _, blk := range blocks {
		lines := strings.Split(strings.TrimSpace(blk), "\n")
		if len(lines) < 2 {
			continue
		}
		timeIdx := -1
		var m []string
		for i := 0; i < len(lines) && i <= 2; i++ {
			if match := reSRTTimeLine.FindStringSubmatch(strings.TrimSpace(lines[i])); len(match) == 9 {
				timeIdx = i
				m = match
				break
			}
		}
		if timeIdx < 0 || timeIdx+1 >= len(lines) {
			continue
		}
		startTS := formatASSTime(m[1], m[2], m[3], m[4])
		endTS := formatASSTime(m[5], m[6], m[7], m[8])
		textLines := lines[timeIdx+1:]
		text := strings.Join(textLines, `\N`)
		events.WriteString(fmt.Sprintf("Dialogue: 0,%s,%s,Default,,0,0,0,,%s\n", startTS, endTS, text))
		dialogueCount++
	}

	if dialogueCount == 0 {
		return raw, false
	}
	if assHeader == "" {
		assHeader = defaultASSHeader
	}
	return []byte(assHeader + events.String()), true
}

func formatASSTime(hh, mm, ss, ms string) string {
	// ASS 时间格式 H:MM:SS.cc（百分秒）
	h := strings.TrimLeft(hh, "0")
	if h == "" {
		h = "0"
	}
	cs := ms
	if len(cs) >= 2 {
		cs = cs[:2]
	}
	return h + ":" + mm + ":" + ss + "." + cs
}

// allowClient 执行客户端 UA / X-Emby-Client 黑白名单检查。
func (p *Proxy) allowClient(r *http.Request) bool {
	if p.cfg.ClientFilterMode == ClientFilterOff || len(p.cfg.ClientFilterPatterns) == 0 {
		return true
	}
	haystack := strings.ToLower(r.Header.Get("User-Agent") + " " + r.Header.Get("X-Emby-Client") + " " + r.Header.Get("Authorization"))
	matched := false
	for _, pat := range p.cfg.ClientFilterPatterns {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat != "" && strings.Contains(haystack, pat) {
			matched = true
			break
		}
	}
	if p.cfg.ClientFilterMode == ClientFilterBlacklist {
		return !matched
	}
	if p.cfg.ClientFilterMode == ClientFilterWhitelist {
		return matched
	}
	return true
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") &&
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

// proxyWebSocket 通过 http.Hijacker 实现 /embywebsocket 与上游 Emby/Jellyfin 的全双工透明透传。
func (p *Proxy) proxyWebSocket(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket hijack unsupported", http.StatusInternalServerError)
		return
	}

	targetAddr := p.upstreamURL.Host
	if !strings.Contains(targetAddr, ":") {
		if strings.EqualFold(p.upstreamURL.Scheme, "https") {
			targetAddr += ":443"
		} else {
			targetAddr += ":80"
		}
	}

	var upConn net.Conn
	var err error
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if strings.EqualFold(p.upstreamURL.Scheme, "https") {
		upConn, err = tls.DialWithDialer(dialer, "tcp", targetAddr, &tls.Config{
			ServerName: p.upstreamURL.Hostname(),
			MinVersion: tls.VersionTLS12,
		})
	} else {
		upConn, err = dialer.DialContext(r.Context(), "tcp", targetAddr)
	}
	if err != nil {
		http.Error(w, "upstream websocket dial failed", http.StatusBadGateway)
		return
	}
	defer upConn.Close()

	clientConn, clientRW, err := hj.Hijack()
	if err != nil {
		return
	}
	defer clientConn.Close()

	p.metrics.activeWebSockets.Add(1)
	defer p.metrics.activeWebSockets.Add(-1)

	outReq := r.Clone(context.Background())
	outReq.URL.Scheme = p.upstreamURL.Scheme
	outReq.URL.Host = p.upstreamURL.Host
	outReq.Host = p.upstreamURL.Host
	outReq.RequestURI = ""
	if err := outReq.Write(upConn); err != nil {
		return
	}

	// 将 clientRW 缓冲中可能已读的字节先刷给上游
	if buffered := clientRW.Reader.Buffered(); buffered > 0 {
		buf := make([]byte, buffered)
		if n, _ := clientRW.Read(buf); n > 0 {
			_, _ = upConn.Write(buf[:n])
		}
	}

	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = upConn.Close()
			_ = clientConn.Close()
		})
	}
	defer closeBoth()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer closeBoth()
		_, _ = io.Copy(upConn, clientConn)
	}()
	go func() {
		defer wg.Done()
		defer closeBoth()
		upReader := bufio.NewReader(upConn)
		_, _ = io.Copy(clientConn, upReader)
	}()
	wg.Wait()
}

func copyRequestHeaders(dst, src http.Header) {
	for k, vals := range src {
		if strings.EqualFold(k, "Host") {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		lk := strings.ToLower(k)
		if lk == "content-length" || lk == "transfer-encoding" || lk == "connection" {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
