package mediaproxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// itemSourceMapping 缓存在内存中，支持 PlaybackInfo 请求侧判断与非 neo_sig 客户端兜底。
type itemSourceMapping struct {
	ItemID           string
	MediaSourceID    string
	StorageSlug      string
	PickCode         string
	ShareCode        string
	ShareReceiveCode string
	RemoteFileID     string
	CloudPath        string
	StrmPath         string
	MediaRelPath     string
	FileSize         int64
	Container        string
	RuntimeTicks     int64
	IsLiveTV         bool
	UpdatedAt        time.Time
}

// handlePlaybackInfo 处理 POST/GET (/emby)?/Items/{id}/PlaybackInfo：
// 1. 请求侧阻断 ffprobe：命中 strm_mediainfo_cache 时置 AutoOpenLiveStream=false / EnableTranscoding=false / EnableDirectStream=true；
// 2. GET 请求跳过请求体 JSON 读改，直接透传改写后的 Query 并走完整响应改写流程；
// 3. 响应侧跳过 LiveTV，对每个多版本 MediaSource.Id 独立映射专属 pick_code 并回填完整 MediaStreams / Container / Size / RunTimeTicks；
// 4. 分别签发独立 HMAC neo_sig 写入各版本 DirectStreamUrl，后续 /Videos/{id}/stream 0 次回查 Emby API。
func (p *Proxy) handlePlaybackInfo(w http.ResponseWriter, r *http.Request, itemID string) {
	isGet := r.Method == http.MethodGet
	var bodyBytes []byte
	if !isGet {
		var err error
		bodyBytes, err = io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		_ = r.Body.Close()
	}

	// 请求侧判断是否命中 strm_mediainfo_cache 且非 LiveTV -> 主动阻断 Emby 现场 ffprobe；
	// 对带 DeviceProfile 的 Web 浏览器保留编码转码协商（只阻断 AutoOpenLiveStream），避免 H265/EAC3/TrueHD 硬塞直连报「没有兼容的流」
	reqQuery := r.URL.Query()
	outBody := bodyBytes
	browserProfile := !isGet && isWebBrowserPlayback(r, bodyBytes)
	if p.cfg.BlockFFprobeOnHit && p.shouldBlockFFprobeOnRequest(r.Context(), itemID, reqQuery) {
		forceDirectOnly := p.cfg.DisableTranscodeForStrm && !browserProfile
		reqQuery.Set("AutoOpenLiveStream", "false")
		if forceDirectOnly {
			reqQuery.Set("EnableTranscoding", "false")
			reqQuery.Set("EnableDirectStream", "true")
			reqQuery.Set("EnableDirectPlay", "true")
		}
		if !isGet {
			outBody = patchPlaybackRequestJSON(bodyBytes, forceDirectOnly)
		}
		p.metrics.ffprobeBlocked.Add(1)
	}

	upURL := p.buildUpstreamURL(r.URL.Path, reqQuery.Encode())
	var upBody io.Reader
	if !isGet {
		upBody = bytes.NewReader(outBody)
	}
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, upURL, upBody)
	if err != nil {
		http.Error(w, "upstream request build error", http.StatusBadGateway)
		return
	}
	copyRequestHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding") // 明文 JSON 便于快速原地改写

	startAt := time.Now()
	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		if p.cfg.Logger != nil {
			p.cfg.Logger.WarnContext(r.Context(), "Neo-Warp 请求上游 PlaybackInfo 失败",
				"item_id", itemID, "reason", "upstream_playbackinfo_failed",
				"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
		}
		http.Error(w, "upstream playbackinfo error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	respBody, err := readMaybeGzipped(resp)
	if err != nil {
		http.Error(w, "failed reading upstream playbackinfo", http.StatusBadGateway)
		return
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		writeRawResponse(w, resp, respBody)
		return
	}

	rewritten, changed := p.rewritePlaybackInfoJSON(r.Context(), r, itemID, respBody, browserProfile)
	if !changed {
		writeRawResponse(w, resp, respBody)
		return
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rewritten)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(rewritten)
}

func (p *Proxy) shouldBlockFFprobeOnRequest(ctx context.Context, itemID string, q url.Values) bool {
	if strings.EqualFold(queryGetFold(q, "IsPlayback"), "false") {
		return false
	}
	if queryGetFold(q, "LiveStreamId") != "" {
		return false
	}
	// 1. 先查进程内映射（详情页访问过或历史播放过直接 O(1) 命中）
	msID := NormalizeMediaSourceID(queryGetFold(q, "MediaSourceId"))
	if m, ok := p.lookupSourceMapping(itemID, msID); ok {
		if m.IsLiveTV {
			return false
		}
		if p.hasReadyMediaInfo(ctx, m.StorageSlug, m.PickCode, m.ShareCode, m.RemoteFileID, m.MediaRelPath) {
			return true
		}
	}
	// 2. 尝试通过 MediaServerReader 获取条目路径并检查 strm_mediainfo_cache
	if p.cfg.MediaReader != nil && p.cfg.StrmStore != nil {
		meta, err := p.cfg.MediaReader.GetItemMeta(ctx, p.cfg.ServerName, itemID)
		if err == nil && meta != nil && !meta.IsLiveTV && isStrmPath(meta.Path) {
			rec, mi := p.resolveStrmAndMediaInfo(ctx, meta.Path)
			if rec != nil && mi != nil && len(mi.Streams) > 0 {
				p.saveSourceMapping(itemSourceMapping{
					ItemID:           itemID,
					MediaSourceID:    NormalizeMediaSourceID(meta.MediaSourceID),
					StorageSlug:      rec.StorageSlug,
					PickCode:         rec.PickCode,
					ShareCode:        rec.ShareCode,
					ShareReceiveCode: rec.ShareReceiveCode,
					RemoteFileID:     rec.RemoteFileID,
					CloudPath:        rec.CloudPath,
					StrmPath:         rec.StrmPath,
					MediaRelPath:     rec.MediaRelPath,
					FileSize:         firstNonZeroInt64(mi.FileSize, rec.FileSize),
					Container:        mi.Container,
					RuntimeTicks:     mi.RuntimeTicks,
					UpdatedAt:        time.Now(),
				})
				return true
			}
		}
	}
	return false
}

func isWebBrowserPlayback(r *http.Request, body []byte) bool {
	if r == nil || !bytes.Contains(body, []byte(`"DeviceProfile"`)) {
		return false
	}
	for _, cand := range []string{
		r.Header.Get("X-Emby-Client"),
		queryGetFold(r.URL.Query(), "X-Emby-Client"),
		r.Header.Get("Authorization"),
		r.Header.Get("X-Emby-Authorization"),
	} {
		lc := strings.ToLower(cand)
		if strings.Contains(lc, "emby web") || strings.Contains(lc, "jellyfin web") {
			return true
		}
	}
	return false
}

func patchPlaybackRequestJSON(body []byte, forceDirectOnly bool) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return body
	}
	var payload map[string]any
	if json.Unmarshal(trimmed, &payload) != nil || payload == nil {
		return body
	}
	payload["AutoOpenLiveStream"] = false
	if forceDirectOnly {
		payload["EnableTranscoding"] = false
		payload["EnableDirectStream"] = true
		payload["EnableDirectPlay"] = true
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return out
}

func (p *Proxy) rewritePlaybackInfoJSON(ctx context.Context, r *http.Request, itemID string, raw []byte, browserProfile bool) ([]byte, bool) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw, false
	}
	sourcesAny, ok := doc["MediaSources"].([]any)
	if !ok || len(sourcesAny) == 0 {
		return raw, false
	}

	prefix := ""
	if strings.HasPrefix(strings.ToLower(r.URL.Path), "/emby/") {
		prefix = "/emby"
	}
	tokenVal := extractEmbyAuthToken(r)
	modified := false

	for idx, srcItem := range sourcesAny {
		ms, ok := srcItem.(map[string]any)
		if !ok {
			continue
		}
		// 严格跳过 LiveTV 源（绝不因 Protocol=="Http" 误伤 Emby 4.10 自动解包后的 .strm 条目）
		if isLiveTVMediaSource(ms) {
			continue
		}
		msPath := strVal(ms["Path"])
		rawMSID := strVal(ms["Id"])
		normMSID := NormalizeMediaSourceID(rawMSID)

		rec, mi := p.resolveMediaSourceRecord(ctx, itemID, normMSID, msPath, len(sourcesAny))
		if rec == nil {
			continue
		}

		// 回填完整 MediaStreams / Container / Size / RunTimeTicks
		fileSize := firstNonZeroInt64(rec.FileSize, int64Val(ms["Size"]))
		container := strVal(ms["Container"])
		runtimeTicks := int64Val(ms["RunTimeTicks"])
		if mi != nil {
			if mi.FileSize > 0 {
				fileSize = mi.FileSize
			}
			if mi.Container != "" {
				container = mi.Container
			}
			if mi.RuntimeTicks > 0 {
				runtimeTicks = mi.RuntimeTicks
			}
			if len(mi.Streams) > 0 {
				ms["MediaStreams"] = mi.Streams
				p.metrics.mediaStreamsInjected.Add(1)
			}
		}
		if container == "" {
			container = strings.TrimPrefix(strings.ToLower(path.Ext(rec.MediaRelPath)), ".")
			if container == "" {
				container = "mkv"
			}
		}
		ms["Container"] = container
		if fileSize > 0 {
			ms["Size"] = fileSize
		}
		if runtimeTicks > 0 {
			ms["RunTimeTicks"] = runtimeTicks
		}

		// 仅在强制禁转码（非浏览器或禁用转码场景）或上游支持直连时签发 neo_sig 302 直通；
		// 若浏览器明确需要转封装/转码兼容（SupportsTranscoding=true 且 !SupportsDirectStream），保留 TranscodingUrl 兜底
		needsBrowserTranscode := (browserProfile || !p.cfg.DisableTranscodeForStrm) &&
			boolVal(ms["SupportsTranscoding"]) &&
			!boolVal(ms["SupportsDirectStream"]) &&
			strVal(ms["TranscodingUrl"]) != ""
		if !needsBrowserTranscode {
			ms["SupportsDirectPlay"] = true
			ms["SupportsDirectStream"] = true
			if p.cfg.DisableTranscodeForStrm && !browserProfile {
				ms["SupportsTranscoding"] = false
				delete(ms, "TranscodingUrl")
				delete(ms, "TranscodingSubProtocol")
				delete(ms, "TranscodingContainer")
			}

			// 为当前多版本 MediaSource.Id 单独签发专属 neo_sig 直通令牌（严防 4K Remux 与 1080p 混跳！）
			sigPayload := NeoSigPayload{
				ItemID:           itemID,
				MediaSourceID:    normMSID,
				StorageSlug:      rec.StorageSlug,
				PickCode:         rec.PickCode,
				ShareCode:        rec.ShareCode,
				ShareReceiveCode: rec.ShareReceiveCode,
				RemoteFileID:     rec.RemoteFileID,
				CloudPath:        rec.CloudPath,
				StrmPath:         rec.StrmPath,
				FileSize:         fileSize,
				Container:        container,
				ExpiresAt:        time.Now().Add(p.cfg.NeoSigTTL).Unix(),
			}
			neoSig, err := SignNeoSig(p.cfg.SigningSecret, sigPayload)
			if err == nil {
				directURL := buildDirectStreamURL(prefix, itemID, rawMSID, container, neoSig, tokenVal, strVal(ms["DirectStreamUrl"]))
				ms["DirectStreamUrl"] = directURL
			}
		}

		// 更新内存映射（按 itemID + MediaSourceID 精准隔离）
		p.saveSourceMapping(itemSourceMapping{
			ItemID:           itemID,
			MediaSourceID:    normMSID,
			StorageSlug:      rec.StorageSlug,
			PickCode:         rec.PickCode,
			ShareCode:        rec.ShareCode,
			ShareReceiveCode: rec.ShareReceiveCode,
			RemoteFileID:     rec.RemoteFileID,
			CloudPath:        rec.CloudPath,
			StrmPath:         rec.StrmPath,
			MediaRelPath:     rec.MediaRelPath,
			FileSize:         fileSize,
			Container:        container,
			RuntimeTicks:     runtimeTicks,
			UpdatedAt:        time.Now(),
		})

		sourcesAny[idx] = ms
		modified = true
	}

	if !modified {
		return raw, false
	}
	doc["MediaSources"] = sourcesAny
	out, err := json.Marshal(doc)
	if err != nil {
		return raw, false
	}
	return out, true
}

func buildDirectStreamURL(prefix, itemID, mediaSourceID, container, neoSig, apiKey, existingURL string) string {
	if existingURL != "" {
		if u, err := url.Parse(existingURL); err == nil {
			q := u.Query()
			q.Set("neo_sig", neoSig)
			if mediaSourceID != "" && q.Get("MediaSourceId") == "" {
				q.Set("MediaSourceId", mediaSourceID)
			}
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	q := url.Values{}
	q.Set("Static", "true")
	if mediaSourceID != "" {
		q.Set("MediaSourceId", mediaSourceID)
	}
	q.Set("neo_sig", neoSig)
	if apiKey != "" {
		q.Set("api_key", apiKey)
	}
	ext := container
	if ext == "" {
		ext = "mkv"
	}
	return fmt.Sprintf("%s/Videos/%s/stream.%s?%s", prefix, itemID, ext, q.Encode())
}

// handleItemDetail 处理 GET (/emby)?/Users/{uid}/Items/{id}：
// 1. 响应侧补全缺失的 MediaStreams；
// 2. 阶段 1 详情页 T-3s 后台异步 P0 抢跑预热直链。
func (p *Proxy) handleItemDetail(w http.ResponseWriter, r *http.Request, itemID string) {
	upURL := p.buildUpstreamURL(r.URL.Path, r.URL.RawQuery)
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, upURL, nil)
	if err != nil {
		http.Error(w, "upstream item detail request error", http.StatusBadGateway)
		return
	}
	copyRequestHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding")

	resp, err := p.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, "upstream item detail error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := readMaybeGzipped(resp)
	if err != nil {
		http.Error(w, "read item detail error", http.StatusBadGateway)
		return
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		writeRawResponse(w, resp, body)
		return
	}

	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		writeRawResponse(w, resp, body)
		return
	}

	ua := r.Header.Get("User-Agent")
	ipBucket := p.linkCache.ResolveIPBucket(r)
	changed := false

	itemPath := strVal(doc["Path"])
	itemType := strVal(doc["Type"])
	if isStrmPath(itemPath) {
		rec, mi := p.resolveStrmAndMediaInfo(r.Context(), itemPath)
		if rec != nil {
			if mi != nil && len(mi.Streams) > 0 {
				if existingStreams, ok := doc["MediaStreams"].([]any); !ok || len(existingStreams) == 0 {
					doc["MediaStreams"] = mi.Streams
					p.metrics.mediaStreamsInjected.Add(1)
					changed = true
				}
			}
			// 写入默认 itemID 映射，同时遍历 doc["MediaSources"] 按各 MediaSource.Id（兼容 Emby 4.10 解包为 Http URL 的源）分别补全并落盘映射
			baseSize := rec.FileSize
			baseContainer := ""
			baseTicks := int64(0)
			if mi != nil {
				baseSize = firstNonZeroInt64(mi.FileSize, rec.FileSize)
				baseContainer = mi.Container
				baseTicks = mi.RuntimeTicks
			}
			savedAnyMS := false
			if sources, ok := doc["MediaSources"].([]any); ok {
				for i, s := range sources {
					ms, ok := s.(map[string]any)
					if !ok || isLiveTVMediaSource(ms) {
						continue
					}
					msPath := strVal(ms["Path"])
					normMSID := NormalizeMediaSourceID(strVal(ms["Id"]))
					if !isStrmPath(msPath) && !isHTTPURL(msPath) && msPath != "" {
						continue
					}
					msRec, msMI := rec, mi
					if isStrmPath(msPath) && msPath != itemPath {
						if r2, m2 := p.resolveStrmAndMediaInfo(r.Context(), msPath); r2 != nil {
							msRec, msMI = r2, m2
						}
					} else if isHTTPURL(msPath) {
						if r2, m2 := p.resolveStrmFromHTTPURL(r.Context(), msPath); r2 != nil {
							msRec, msMI = r2, m2
						}
					}
					if msMI != nil && len(msMI.Streams) > 0 {
						if es, ok := ms["MediaStreams"].([]any); !ok || len(es) == 0 {
							ms["MediaStreams"] = msMI.Streams
							if msMI.Container != "" && strVal(ms["Container"]) == "" {
								ms["Container"] = msMI.Container
							}
							if msMI.FileSize > 0 && int64Val(ms["Size"]) == 0 {
								ms["Size"] = msMI.FileSize
							}
							if msMI.RuntimeTicks > 0 && int64Val(ms["RunTimeTicks"]) == 0 {
								ms["RunTimeTicks"] = msMI.RuntimeTicks
							}
							sources[i] = ms
							changed = true
						}
					}
					msSize := baseSize
					msContainer := baseContainer
					msTicks := baseTicks
					if msMI != nil {
						msSize = firstNonZeroInt64(msMI.FileSize, msRec.FileSize)
						msContainer = msMI.Container
						msTicks = msMI.RuntimeTicks
					}
					p.saveSourceMapping(itemSourceMapping{
						ItemID:           itemID,
						MediaSourceID:    normMSID,
						StorageSlug:      msRec.StorageSlug,
						PickCode:         msRec.PickCode,
						ShareCode:        msRec.ShareCode,
						ShareReceiveCode: msRec.ShareReceiveCode,
						RemoteFileID:     msRec.RemoteFileID,
						CloudPath:        msRec.CloudPath,
						StrmPath:         msRec.StrmPath,
						MediaRelPath:     msRec.MediaRelPath,
						FileSize:         msSize,
						Container:        msContainer,
						RuntimeTicks:     msTicks,
						UpdatedAt:        time.Now(),
					})
					savedAnyMS = true
				}
				if changed {
					doc["MediaSources"] = sources
				}
			}
			if !savedAnyMS {
				p.saveSourceMapping(itemSourceMapping{
					ItemID:           itemID,
					StorageSlug:      rec.StorageSlug,
					PickCode:         rec.PickCode,
					ShareCode:        rec.ShareCode,
					ShareReceiveCode: rec.ShareReceiveCode,
					RemoteFileID:     rec.RemoteFileID,
					CloudPath:        rec.CloudPath,
					StrmPath:         rec.StrmPath,
					MediaRelPath:     rec.MediaRelPath,
					FileSize:         baseSize,
					Container:        baseContainer,
					RuntimeTicks:     baseTicks,
					UpdatedAt:        time.Now(),
				})
			}
			// 阶段 1：打开电影/单集详情页 T-3s 后台异步 P0 抢跑预热
			if p.cfg.PrewarmOnDetail {
				p.triggerPrewarmRecord(rec, ua, ipBucket, "detail")
			}
		}
	} else if p.cfg.PrewarmOnDetail && (strings.EqualFold(itemType, "Series") || strings.EqualFold(itemType, "Season")) {
		// 打开剧集/季详情页时异步预热首播集或下一集
		p.triggerPrewarmNextEpisodes(itemID, ua, ipBucket, "detail")
	}

	out := body
	if changed {
		if encoded, err := json.Marshal(doc); err == nil {
			out = encoded
		}
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(out)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
}

func (p *Proxy) resolveStrmAndMediaInfo(ctx context.Context, strmPath string) (*domain.StrmRecord, *domain.StrmMediaInfo) {
	if p.cfg.StrmStore == nil || strmPath == "" {
		return nil, nil
	}
	normPath := strings.ReplaceAll(strings.TrimSpace(strmPath), "\\", "/")
	rec, _ := p.cfg.StrmStore.GetStrmByPath(ctx, normPath)
	if rec == nil {
		// 按配置的 StrmRoots 反推 MediaRelPath 查找
		for _, root := range p.cfg.StrmRoots {
			proj := domain.PathProjector{StrmRoot: root}
			if rel, err := proj.FromStrm(normPath); err == nil {
				// 同时兼容 .strm 扩展与原视频路径键
				if r2, _ := p.cfg.StrmStore.GetStrmByRelPath(ctx, rel.String()); r2 != nil {
					rec = r2
					break
				}
				baseNoExt := strings.TrimSuffix(rel.String(), path.Ext(rel.String()))
				for _, ext := range []string{".mkv", ".mp4", ".ts", ".m2ts", ".iso"} {
					if r2, _ := p.cfg.StrmStore.GetStrmByRelPath(ctx, baseNoExt+ext); r2 != nil {
						rec = r2
						break
					}
				}
				if rec != nil {
					break
				}
			}
		}
	}
	if rec == nil {
		return nil, nil
	}

	return rec, p.lookupMediaInfoForRecord(ctx, rec)
}

func (p *Proxy) lookupMediaInfoForRecord(ctx context.Context, rec *domain.StrmRecord) *domain.StrmMediaInfo {
	if p.cfg.StrmStore == nil || rec == nil {
		return nil
	}
	var mi *domain.StrmMediaInfo
	if rec.PickCode != "" {
		mi, _ = p.cfg.StrmStore.GetStrmMediaInfo(ctx, rec.StorageSlug, rec.PickCode)
	}
	if mi == nil && rec.ShareCode != "" && rec.RemoteFileID != "" {
		mi, _ = p.cfg.StrmStore.GetStrmMediaInfo(ctx, rec.StorageSlug, "share:"+rec.ShareCode+":"+rec.RemoteFileID)
	}
	if mi == nil && rec.MediaRelPath != "" {
		mi, _ = p.cfg.StrmStore.GetStrmMediaInfoByRelPath(ctx, rec.MediaRelPath)
	}
	return mi
}

// resolveMediaSourceRecord 对 PlaybackInfo 的每个 MediaSource 执行 3 级解析（100% 兼容 Emby 4.10 解包 .strm 为 Http URL）：
// 1. 若 msPath 以 .strm 结尾直接查 StrmStore；
// 2. 若 msPath 为 http(s)://（Emby 4.10 自动解包 .strm 内容），依次查：
//    (a) 内存缓存 lookupSourceMapping(itemID, normMSID)（精确 MediaSource.Id 优先）；
//    (b) 解包 URL 中的 pick_code / path / share_code 参数反查 StrmStore；
//    (c) 兜底调用 MediaReader.GetItemMeta（多版本先查 normMSID 再查 itemID）取顶层 .strm 路径反查 StrmStore。
func (p *Proxy) resolveMediaSourceRecord(ctx context.Context, itemID, normMSID, msPath string, totalSources int) (*domain.StrmRecord, *domain.StrmMediaInfo) {
	// 第 1 级：直接 .strm 路径（Emby <=4.8 / Jellyfin）
	if isStrmPath(msPath) {
		return p.resolveStrmAndMediaInfo(ctx, msPath)
	}
	// 非 .strm 且非 http(s)://（如本地直盘 .mkv/.mp4），跳过不劫持
	if !isHTTPURL(msPath) {
		return nil, nil
	}

	// 第 2 级（Emby 4.10 解包后的 http(s):// URL）：
	// 2a. 先查精确的 (itemID, normMSID) 内存映射（支持多版本独立隔离）
	if normMSID != "" {
		if m, ok := p.lookupExactSourceMapping(itemID, normMSID); ok && !m.IsLiveTV {
			if rec, mi := p.resolveFromMapping(ctx, m); rec != nil {
				return rec, mi
			}
		}
	}

	// 2b. 解析解包后的 HTTP URL 参数（pick_code / path / share_code）直查 StrmStore（多版本直接命中各自专属记录）
	if rec, mi := p.resolveStrmFromHTTPURL(ctx, msPath); rec != nil {
		return rec, mi
	}

	// 2c. 单版本或匹配顶层 itemID 时，回退查 byItemFirst[itemID] 缓存映射
	if totalSources == 1 || normMSID == "" || normMSID == itemID {
		if m, ok := p.lookupSourceMapping(itemID, normMSID); ok && !m.IsLiveTV {
			if rec, mi := p.resolveFromMapping(ctx, m); rec != nil {
				return rec, mi
			}
		}
	}

	// 第 3 级：兜底通过 MediaReader.GetItemMeta 取顶层 .strm Path 查 StrmStore
	if p.cfg.MediaReader != nil {
		// 多版本场景下，Emby mediasource_<subID> 的去前缀 ID 常为该版本独立 ItemID，先查它防串版本
		candidates := make([]string, 0, 2)
		if normMSID != "" && normMSID != itemID {
			candidates = append(candidates, normMSID)
		}
		candidates = append(candidates, itemID)
		for _, cid := range candidates {
			meta, err := p.cfg.MediaReader.GetItemMeta(ctx, p.cfg.ServerName, cid)
			if err != nil || meta == nil || meta.IsLiveTV {
				continue
			}
			if isStrmPath(meta.Path) {
				if rec, mi := p.resolveStrmAndMediaInfo(ctx, meta.Path); rec != nil {
					return rec, mi
				}
			}
		}
	}
	return nil, nil
}

func (p *Proxy) lookupExactSourceMapping(itemID, mediaSourceID string) (itemSourceMapping, bool) {
	if mediaSourceID == "" {
		return itemSourceMapping{}, false
	}
	now := time.Now()
	p.sourceMu.RLock()
	m, ok := p.byItemMS[itemID+"|"+mediaSourceID]
	p.sourceMu.RUnlock()
	if ok && now.Sub(m.UpdatedAt) <= sourceMappingTTL {
		return m, true
	}
	return itemSourceMapping{}, false
}

func (p *Proxy) resolveFromMapping(ctx context.Context, m itemSourceMapping) (*domain.StrmRecord, *domain.StrmMediaInfo) {
	if m.StrmPath != "" {
		if rec, mi := p.resolveStrmAndMediaInfo(ctx, m.StrmPath); rec != nil {
			return rec, mi
		}
	}
	if p.cfg.StrmStore != nil && m.PickCode != "" {
		slug := m.StorageSlug
		if slug == "" {
			slug = p.cfg.DefaultStorage
		}
		if rec, _ := p.cfg.StrmStore.GetStrmByPickCode(ctx, slug, m.PickCode); rec != nil {
			return rec, p.lookupMediaInfoForRecord(ctx, rec)
		}
	}
	if m.PickCode != "" || (m.ShareCode != "" && m.RemoteFileID != "") || m.CloudPath != "" {
		rec := &domain.StrmRecord{
			StrmPath:         m.StrmPath,
			MediaRelPath:     m.MediaRelPath,
			StorageSlug:      m.StorageSlug,
			RemoteFileID:     m.RemoteFileID,
			PickCode:         m.PickCode,
			ShareCode:        m.ShareCode,
			ShareReceiveCode: m.ShareReceiveCode,
			CloudPath:        m.CloudPath,
			FileSize:         m.FileSize,
		}
		return rec, p.lookupMediaInfoForRecord(ctx, rec)
	}
	return nil, nil
}

// resolveStrmFromHTTPURL 从 Emby 4.10 解包后的 .strm HTTP URL 反查 StrmStore，
// 同时兼容新版清爽路径格式（/redirect[/s/<storage>]/p/<pick_code>[/<sig>]/<filename>）与旧版 query 格式。
func (p *Proxy) resolveStrmFromHTTPURL(ctx context.Context, rawURL string) (*domain.StrmRecord, *domain.StrmMediaInfo) {
	if p.cfg.StrmStore == nil || !isHTTPURL(rawURL) {
		return nil, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil
	}
	q := u.Query()
	storage := queryGetFold(q, "storage")
	pc := strings.TrimSpace(queryGetFold(q, "pick_code"))
	if pc == "" {
		pc = strings.TrimSpace(queryGetFold(q, "pickcode"))
	}
	// 解析路径段格式：/redirect[/s/<storage>]/p/<pick_code>[/<sig>]/<filename>
	if pc == "" {
		pStorage, pPick := parseRedirectPathPickCode(u.Path)
		if storage == "" && pStorage != "" {
			storage = pStorage
		}
		if pPick != "" {
			pc = pPick
		}
	}
	if storage == "" {
		storage = p.cfg.DefaultStorage
	}
	if pc != "" {
		if rec, _ := p.cfg.StrmStore.GetStrmByPickCode(ctx, storage, pc); rec != nil {
			return rec, p.lookupMediaInfoForRecord(ctx, rec)
		}
	}
	// 兼容 path 参数（含 '+' 未编码双候选）
	rawPathVal := queryGetFold(q, "path")
	pathCands := make([]string, 0, 3)
	if rawPathVal != "" {
		pathCands = append(pathCands, rawPathVal)
	}
	// 若 RawQuery 里带裸 '+'，用 PathUnescape 保留字面 '+'
	if u.RawQuery != "" {
		for _, part := range strings.Split(u.RawQuery, "&") {
			if kv := strings.SplitN(part, "=", 2); len(kv) == 2 && strings.EqualFold(kv[0], "path") {
				if pUnesc, err := url.PathUnescape(kv[1]); err == nil && pUnesc != "" && pUnesc != rawPathVal {
					pathCands = append(pathCands, pUnesc)
				}
			}
		}
	}
	for _, cand := range pathCands {
		cand = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(cand), "\\", "/"), "/")
		if cand == "" {
			continue
		}
		if rec, _ := p.cfg.StrmStore.GetStrmByRelPath(ctx, cand); rec != nil {
			return rec, p.lookupMediaInfoForRecord(ctx, rec)
		}
		if rec, _ := p.cfg.StrmStore.GetStrmByPath(ctx, "/"+cand); rec != nil {
			return rec, p.lookupMediaInfoForRecord(ctx, rec)
		}
	}
	return nil, nil
}

func isLiveTVMediaSource(ms map[string]any) bool {
	if boolVal(ms["IsLiveTv"]) || strVal(ms["LiveStreamId"]) != "" {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(strVal(ms["Type"])))
	return t == "livetv" || t == "tvchannel"
}

func isHTTPURL(p string) bool {
	l := strings.ToLower(strings.TrimSpace(p))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// parseRedirectPathPickCode 解析新版清爽路径格式：/redirect[/s/<storage>]/p/<pick_code>[/<sig>]/<filename>
func parseRedirectPathPickCode(reqPath string) (storage, pickCode string) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(reqPath), "/redirect")
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" {
		return "", ""
	}
	segs := strings.Split(trimmed, "/")
	idx := 0
	if len(segs) >= 3 && segs[0] == "s" && segs[1] != "" {
		storage = segs[1]
		idx = 2
	}
	if idx+1 < len(segs) && segs[idx] == "p" && strings.TrimSpace(segs[idx+1]) != "" {
		return storage, strings.TrimSpace(segs[idx+1])
	}
	return storage, ""
}

func (p *Proxy) hasReadyMediaInfo(ctx context.Context, storage, pickCode, shareCode, fileID, relPath string) bool {
	if p.cfg.StrmStore == nil {
		return false
	}
	if pickCode != "" {
		if mi, _ := p.cfg.StrmStore.GetStrmMediaInfo(ctx, storage, pickCode); mi != nil && len(mi.Streams) > 0 {
			return true
		}
	}
	if shareCode != "" && fileID != "" {
		if mi, _ := p.cfg.StrmStore.GetStrmMediaInfo(ctx, storage, "share:"+shareCode+":"+fileID); mi != nil && len(mi.Streams) > 0 {
			return true
		}
	}
	if relPath != "" {
		if mi, _ := p.cfg.StrmStore.GetStrmMediaInfoByRelPath(ctx, relPath); mi != nil && len(mi.Streams) > 0 {
			return true
		}
	}
	return false
}

func isStrmPath(p string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(p)), ".strm")
}

func readMaybeGzipped(resp *http.Response) ([]byte, error) {
	var reader io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		reader = gr
	}
	return io.ReadAll(io.LimitReader(reader, 16<<20))
}

func writeRawResponse(w http.ResponseWriter, resp *http.Response, body []byte) {
	copyResponseHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// extractEmbyAuthToken 完整兼容 Emby / Jellyfin 全鉴权格式：
// X-Emby-Token / X-MediaBrowser-Token / Authorization / X-Emby-Authorization (Token="...") / ?api_key= / ?ApiKey=
func extractEmbyAuthToken(r *http.Request) string {
	for _, h := range []string{"X-Emby-Token", "X-MediaBrowser-Token"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return v
		}
	}
	for _, h := range []string{"Authorization", "X-Emby-Authorization"} {
		auth := strings.TrimSpace(r.Header.Get(h))
		if auth == "" {
			continue
		}
		for _, field := range strings.Split(auth, ",") {
			kv := strings.SplitN(strings.TrimSpace(field), "=", 2)
			if len(kv) != 2 {
				continue
			}
			key := strings.TrimSpace(kv[0])
			// 兼容首段包含认证方案前缀（如 `MediaBrowser Token="abc"` 或 `Emby Token="abc"`）
			if idx := strings.LastIndexAny(key, " \t"); idx >= 0 {
				key = strings.TrimSpace(key[idx+1:])
			}
			if strings.EqualFold(key, "Token") {
				if tok := strings.Trim(strings.TrimSpace(kv[1]), `"`); tok != "" {
					return tok
				}
			}
		}
	}
	q := r.URL.Query()
	if v := strings.TrimSpace(q.Get("api_key")); v != "" {
		return v
	}
	if v := strings.TrimSpace(q.Get("ApiKey")); v != "" {
		return v
	}
	return ""
}

func queryGetFold(q url.Values, name string) string {
	if v := q.Get(name); v != "" {
		return v
	}
	for k, vals := range q {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func int64Val(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	default:
		return 0
	}
}

func firstNonZeroInt64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
