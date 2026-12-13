package downloader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const qbTagsCacheTTL = 60 * time.Second

type qbControlStyle uint8

const (
	qbControlStyleUnknown qbControlStyle = iota
	qbControlStyleV5                     // qB 5.x: /api/v2/torrents/start & /stop
	qbControlStyleV4                     // qB 4.x: /api/v2/torrents/resume & /pause
	qbControlStyleLegacy                 // 旧版 qB: /command/resume & /command/pause
)

// QBittorrentClient 实现兼容 qBittorrent 4.x / 5.x / 旧版 Web API 的原生 Go 驱动。
type QBittorrentClient struct {
	cfg     InstanceConfig
	baseURL string

	mu                sync.Mutex
	client            *http.Client
	transport         http.RoundTripper
	loggedIn          bool
	freeSpaceCached   int64
	freeSpaceKnown    bool
	freeSpaceCachedAt time.Time
	tagsCached        []string
	tagsKnown         bool
	tagsCachedAt      time.Time
	startStyle        qbControlStyle
	stopStyle         qbControlStyle
}

// NewQBittorrentClient 构造 qBittorrent 驱动实例。
func NewQBittorrentClient(cfg InstanceConfig, httpClient *http.Client) (*QBittorrentClient, error) {
	baseURL, err := resolveBaseURL(cfg, "")
	if err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	var transport http.RoundTripper
	if httpClient != nil {
		transport = httpClient.Transport
	}
	return &QBittorrentClient{
		cfg:       cfg,
		baseURL:   baseURL,
		transport: transport,
	}, nil
}

func (q *QBittorrentClient) Name() string { return q.cfg.Name }
func (q *QBittorrentClient) Type() string { return TypeQBittorrent }

type qbResponse struct {
	statusCode int
	body       []byte
}

func (r qbResponse) text() string {
	return strings.TrimSpace(string(r.body))
}

func isQBLoginSuccess(statusCode int, bodyText string) bool {
	if statusCode == http.StatusNoContent {
		return true
	}
	if statusCode >= 200 && statusCode < 300 {
		lower := strings.ToLower(strings.TrimSpace(bodyText))
		return strings.HasPrefix(lower, "ok") || lower == ""
	}
	return false
}

func (q *QBittorrentClient) useAPIKey() bool {
	return strings.TrimSpace(q.cfg.APIKey) != ""
}

func (q *QBittorrentClient) hasCredentials() bool {
	return strings.TrimSpace(q.cfg.Username) != "" || strings.TrimSpace(q.cfg.Password) != ""
}

func (q *QBittorrentClient) ensureSessionUnlocked(ctx context.Context, forceLogin bool) (*http.Client, error) {
	if q.client == nil {
		jar, err := cookiejar.New(nil)
		if err != nil {
			return nil, &DriverError{Driver: TypeQBittorrent, Message: fmt.Sprintf("初始化 CookieJar 失败: %v", err)}
		}
		q.client = &http.Client{
			Jar:       jar,
			Timeout:   q.cfg.Timeout,
			Transport: q.transport,
		}
		q.loggedIn = false
	}
	// API Key 认证模式（qBittorrent 5.x 原生 Authorization: Bearer）：绝不调用 /api/v2/auth/login，避免 403 时误触发 IP 封禁
	if q.useAPIKey() {
		q.loggedIn = true
		return q.client, nil
	}
	// 未配置账密时（如本地白名单免认证）直接放行
	if !q.hasCredentials() {
		q.loggedIn = true
		return q.client, nil
	}
	if q.loggedIn && !forceLogin {
		return q.client, nil
	}

	form := url.Values{}
	form.Set("username", q.cfg.Username)
	form.Set("password", q.cfg.Password)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: "构造登录请求失败"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.baseURL+"/")

	resp, err := q.client.Do(req)
	if err != nil {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: "qBittorrent 连接失败"}
	}
	defer resp.Body.Close()

	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	bodyText := strings.TrimSpace(string(rawBody))
	if !isQBLoginSuccess(resp.StatusCode, bodyText) {
		q.loggedIn = false
		detail := bodyText
		if detail == "" {
			detail = strconv.Itoa(resp.StatusCode)
		}
		return nil, &DriverError{
			Driver:     TypeQBittorrent,
			Message:    "qBittorrent 登录失败: " + detail,
			StatusCode: resp.StatusCode,
		}
	}
	q.loggedIn = true
	return q.client, nil
}

func (q *QBittorrentClient) requestUnlocked(
	ctx context.Context,
	method, reqPath string,
	queryParams url.Values,
	contentType string,
	bodyBytes []byte,
) (qbResponse, error) {
	didRelogin := false
	for {
		client, err := q.ensureSessionUnlocked(ctx, didRelogin)
		if err != nil {
			return qbResponse{}, err
		}

		fullURL := q.baseURL + "/" + strings.TrimLeft(reqPath, "/")
		if len(queryParams) > 0 {
			u, uerr := url.Parse(fullURL)
			if uerr != nil {
				return qbResponse{}, &DriverError{Driver: TypeQBittorrent, Message: "非法请求路径: " + reqPath}
			}
			qv := u.Query()
			for k, vals := range queryParams {
				for _, v := range vals {
					qv.Add(k, v)
				}
			}
			u.RawQuery = qv.Encode()
			fullURL = u.String()
		}

		var bodyReader io.Reader
		if len(bodyBytes) > 0 {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), fullURL, bodyReader)
		if err != nil {
			return qbResponse{}, &DriverError{Driver: TypeQBittorrent, Message: "构造请求失败"}
		}
		req.Header.Set("Referer", q.baseURL+"/")
		if q.useAPIKey() {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(q.cfg.APIKey))
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}

		resp, err := client.Do(req)
		if err != nil {
			return qbResponse{}, &DriverError{Driver: TypeQBittorrent, Message: "请求失败"}
		}
		rawBody, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return qbResponse{}, &DriverError{Driver: TypeQBittorrent, Message: "读取响应失败"}
		}

		if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized) && !didRelogin && !q.useAPIKey() && q.hasCredentials() {
			didRelogin = true
			q.loggedIn = false
			continue
		}
		if resp.StatusCode >= 400 {
			return qbResponse{}, &DriverError{
				Driver:     TypeQBittorrent,
				Message:    strings.TrimSpace(fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))),
				StatusCode: resp.StatusCode,
			}
		}
		return qbResponse{statusCode: resp.StatusCode, body: rawBody}, nil
	}
}

type qbAttempt struct {
	method string
	path   string
	params url.Values
	form   url.Values
	style  qbControlStyle
}

func reorderAttemptsByStyle(attempts []qbAttempt, preferred qbControlStyle) []qbAttempt {
	if preferred == qbControlStyleUnknown || len(attempts) <= 1 {
		return attempts
	}
	reordered := make([]qbAttempt, 0, len(attempts))
	for _, att := range attempts {
		if att.style == preferred {
			reordered = append(reordered, att)
		}
	}
	if len(reordered) == 0 {
		return attempts
	}
	for _, att := range attempts {
		if att.style != preferred {
			reordered = append(reordered, att)
		}
	}
	return reordered
}

func (q *QBittorrentClient) requestWithFallbackUnlocked(ctx context.Context, attempts []qbAttempt) (qbResponse, qbControlStyle, error) {
	var lastErr *DriverError
	tried := make([]string, 0, len(attempts))

	for _, att := range attempts {
		method := strings.ToUpper(strings.TrimSpace(att.method))
		if method == "" {
			method = http.MethodPost
		}
		p := strings.TrimSpace(att.path)
		if p == "" {
			continue
		}
		tried = append(tried, method+" "+p)

		var contentType string
		var body []byte
		if len(att.form) > 0 {
			contentType = "application/x-www-form-urlencoded"
			body = []byte(att.form.Encode())
		}
		resp, err := q.requestUnlocked(ctx, method, p, att.params, contentType, body)
		if err == nil {
			return resp, att.style, nil
		}
		var dErr *DriverError
		if errors.As(err, &dErr) {
			lastErr = dErr
			if dErr.StatusCode == http.StatusBadRequest || dErr.StatusCode == http.StatusNotFound || dErr.StatusCode == http.StatusMethodNotAllowed {
				continue
			}
			return qbResponse{}, qbControlStyleUnknown, dErr
		}
		return qbResponse{}, qbControlStyleUnknown, err
	}
	if lastErr != nil {
		return qbResponse{}, qbControlStyleUnknown, &DriverError{
			Driver:     TypeQBittorrent,
			Message:    fmt.Sprintf("%s（已尝试: %s）", lastErr.Message, strings.Join(tried, " -> ")),
			StatusCode: lastErr.StatusCode,
		}
	}
	return qbResponse{}, qbControlStyleUnknown, &DriverError{Driver: TypeQBittorrent, Message: "无可用请求端点"}
}

// Ping 返回 qBittorrent 版本号。
func (q *QBittorrentClient) Ping(ctx context.Context) (string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/app/version", nil, "", nil)
	if err != nil {
		return "", err
	}
	return resp.text(), nil
}

type qbRawTorrent struct {
	Hash          string  `json:"hash"`
	Name          string  `json:"name"`
	Size          int64   `json:"size"`
	TotalSize     int64   `json:"total_size"`
	Completed     int64   `json:"completed"`
	Progress      float64 `json:"progress"`
	State         string  `json:"state"`
	SavePath      string  `json:"save_path"`
	ContentPath   string  `json:"content_path"`
	Category      string  `json:"category"`
	Tags          string  `json:"tags"`
	Ratio         float64 `json:"ratio"`
	Dlspeed       int64   `json:"dlspeed"`
	Upspeed       int64   `json:"upspeed"`
	AddedOn       int64   `json:"added_on"`
	CompletionOn  int64   `json:"completion_on"`
	LastActivity  int64   `json:"last_activity"`
	NumSeeds      int     `json:"num_seeds"`
	NumComplete   int     `json:"num_complete"`
	NumLeechs     int     `json:"num_leechs"`
	NumIncomplete int     `json:"num_incomplete"`
}

func isQBPausedState(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	return strings.HasPrefix(s, "paused") || strings.HasPrefix(s, "stopped")
}

func isQBSeedingState(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	if isQBPausedState(s) {
		return false
	}
	switch s {
	case "uploading", "stalledup", "queuedup", "forcedup", "checkingup":
		return true
	default:
		return false
	}
}

func isQBStalledState(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	return s == "stalleddl" || s == "metadl" || s == "missingfiles" || s == "error"
}

// resolveQBContentPath 在 qB 4.3.0/4.3.1 等老版本缺失 content_path 时，安全回退为 save_path + name（兼容 POSIX 与 Windows 路径）。
func resolveQBContentPath(contentPath, savePath, name string) string {
	if cp := strings.TrimSpace(contentPath); cp != "" {
		return cp
	}
	sp := strings.TrimSpace(savePath)
	n := strings.TrimSpace(name)
	if sp == "" || n == "" {
		return ""
	}
	if strings.Contains(sp, "\\") && !strings.Contains(sp, "/") {
		return strings.TrimRight(sp, "\\") + "\\" + strings.TrimLeft(n, "\\/")
	}
	return path.Join(strings.ReplaceAll(sp, "\\", "/"), strings.ReplaceAll(n, "\\", "/"))
}

func (q *QBittorrentClient) rawToItem(r qbRawTorrent) TorrentItem {
	pct := math.Round(r.Progress*10000.0) / 100.0
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	size := r.Size
	if size <= 0 {
		size = r.TotalSize
	}
	rawState := strings.TrimSpace(r.State)
	paused := isQBPausedState(rawState)
	completed := pct >= 100 || isQBSeedingState(rawState) || (r.CompletionOn > 0 && r.Progress >= 0.9999)
	stalled := !completed && isQBStalledState(rawState)

	normState := rawState
	switch {
	case paused:
		normState = "paused"
	case completed:
		normState = "seeding"
	case stalled:
		normState = "stalled"
	default:
		normState = "downloading"
	}

	return TorrentItem{
		Downloader:    q.cfg.Name,
		Hash:          NormalizeHash(r.Hash),
		Name:          r.Name,
		Size:          size,
		Completed:     r.Completed,
		Progress:      pct,
		State:         normState,
		RawState:      rawState,
		SavePath:      r.SavePath,
		ContentPath:   resolveQBContentPath(r.ContentPath, r.SavePath, r.Name),
		Category:      strings.TrimSpace(r.Category),
		Tags:          NormalizeTags([]string{r.Tags}),
		Ratio:         r.Ratio,
		DownloadSpeed: max(int64(0), r.Dlspeed),
		UploadSpeed:   max(int64(0), r.Upspeed),
		AddedOn:       r.AddedOn,
		CompletionOn:  r.CompletionOn,
		LastActivity:  r.LastActivity,
		NumSeeds:      r.NumSeeds,
		NumComplete:   r.NumComplete,
		NumLeechs:     r.NumLeechs,
		NumIncomplete: r.NumIncomplete,
		IsCompleted:   completed,
		IsPaused:      paused,
		IsStalled:     stalled,
	}
}

func (q *QBittorrentClient) invalidateTagsCacheUnlocked() {
	q.tagsCached = nil
	q.tagsKnown = false
	q.tagsCachedAt = time.Time{}
}

func (q *QBittorrentClient) fetchServerTagsUnlocked(ctx context.Context) ([]string, bool) {
	if q.tagsKnown && time.Since(q.tagsCachedAt) < qbTagsCacheTTL {
		return q.tagsCached, true
	}
	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/torrents/tags", nil, "", nil)
	if err != nil {
		return nil, false
	}
	var tags []string
	if err := json.Unmarshal(resp.body, &tags); err != nil {
		return nil, false
	}
	q.tagsCached = tags
	q.tagsKnown = true
	q.tagsCachedAt = time.Now()
	return tags, true
}

func (q *QBittorrentClient) resolveSingleTagParamUnlocked(ctx context.Context, targetTag string) (string, bool) {
	target := strings.TrimSpace(targetTag)
	if target == "" {
		return "", false
	}
	serverTags, ok := q.fetchServerTagsUnlocked(ctx)
	if !ok {
		return "", false
	}
	var matches []string
	seenExact := make(map[string]struct{}, 2)
	for _, st := range serverTags {
		trimmed := strings.TrimSpace(st)
		if trimmed == "" || !strings.EqualFold(trimmed, target) {
			continue
		}
		if _, dup := seenExact[trimmed]; !dup {
			seenExact[trimmed] = struct{}{}
			matches = append(matches, trimmed)
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return "", false
}

func (q *QBittorrentClient) fetchRawTorrentsUnlocked(ctx context.Context, filter ListFilter) ([]qbRawTorrent, error) {
	params := url.Values{}
	if len(filter.Hashes) > 0 {
		norm := make([]string, 0, len(filter.Hashes))
		for _, h := range filter.Hashes {
			if nh := NormalizeHash(h); nh != "" {
				norm = append(norm, nh)
			}
		}
		if len(norm) > 0 {
			params.Set("hashes", strings.Join(norm, "|"))
		}
	}
	// 实例默认 Category 仅在 AddTorrent 写入时使用，查询时仅显式传入 filter.Category 才下推过滤
	if cat := strings.TrimSpace(filter.Category); cat != "" {
		params.Set("category", cat)
	}
	if normTags := NormalizeTags(filter.Tags); len(normTags) == 1 {
		// qB 服务端 tag 参数严格区分大小写：仅当服务端标签表按 EqualFold 唯一命中 1 个原串时下推，否则拉全量本地过滤
		if matched, ok := q.resolveSingleTagParamUnlocked(ctx, normTags[0]); ok {
			params.Set("tag", matched)
		}
	}
	if st := strings.ToLower(strings.TrimSpace(filter.Status)); st != "" {
		switch st {
		case "downloading", "completed", "seeding":
			params.Set("filter", st)
		case "paused", "stopped", "stalled":
			// qB 5.0 移除 filter=paused 后可能静默返回 200 []，不在服务端盲推，统一在本地按 isQBPausedState / isQBStalledState 精准过滤
		}
	}

	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/torrents/info", params, "", nil)
	if err != nil {
		var dErr *DriverError
		// 旧版 qB 不支持部分 filter 或 tag 参数遇到 400/404 时，降级全量拉取后本地内存过滤
		if (params.Has("filter") || params.Has("tag")) && errors.As(err, &dErr) && (dErr.StatusCode == http.StatusBadRequest || dErr.StatusCode == http.StatusNotFound) {
			params.Del("filter")
			params.Del("tag")
			resp, err = q.requestUnlocked(ctx, http.MethodGet, "/api/v2/torrents/info", params, "", nil)
		}
		if err != nil {
			return nil, err
		}
	}

	var rows []qbRawTorrent
	if err := json.Unmarshal(resp.body, &rows); err != nil {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: fmt.Sprintf("解析种子列表失败: %v", err)}
	}
	return rows, nil
}

// ListTorrents 查询种子列表并按状态、哈希、标签做本地精确过滤。
func (q *QBittorrentClient) ListTorrents(ctx context.Context, filter ListFilter) ([]TorrentItem, error) {
	q.mu.Lock()
	rows, err := q.fetchRawTorrentsUnlocked(ctx, filter)
	q.mu.Unlock()
	if err != nil {
		return nil, err
	}

	hashSet := make(map[string]struct{}, len(filter.Hashes))
	for _, h := range filter.Hashes {
		if nh := NormalizeHash(h); nh != "" {
			hashSet[nh] = struct{}{}
		}
	}
	reqTags := NormalizeTags(filter.Tags)
	statusFilter := strings.ToLower(strings.TrimSpace(filter.Status))

	out := make([]TorrentItem, 0, len(rows))
	for _, r := range rows {
		item := q.rawToItem(r)
		if len(hashSet) > 0 {
			if _, ok := hashSet[item.Hash]; !ok {
				continue
			}
		}
		if len(reqTags) > 0 && !containsAllTags(item.Tags, reqTags) {
			continue
		}
		switch statusFilter {
		case "completed":
			if !item.IsCompleted {
				continue
			}
		case "seeding":
			if !isQBSeedingState(item.RawState) {
				continue
			}
		case "downloading":
			if item.IsCompleted || item.IsPaused {
				continue
			}
		case "paused", "stopped":
			if !item.IsPaused {
				continue
			}
		case "stalled":
			if !item.IsStalled {
				continue
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// AddTorrent 支持 multipart 上传 .torrent 或提交磁力链接/种子 URL。
func (q *QBittorrentClient) AddTorrent(ctx context.Context, opts AddOptions) (*AddResult, error) {
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)

	expectedHash, _ := ExtractInfoHash(opts.TorrentBytes, firstNonEmpty(opts.Magnet, opts.URL))

	switch {
	case len(opts.TorrentBytes) > 0:
		fileName := strings.TrimSpace(opts.FileName)
		if fileName == "" {
			fileName = "release.torrent"
		}
		partHeader := make(textproto.MIMEHeader)
		partHeader.Set("Content-Disposition", fmt.Sprintf(`form-data; name="torrents"; filename=%q`, fileName))
		partHeader.Set("Content-Type", "application/x-bittorrent")
		part, err := mw.CreatePart(partHeader)
		if err != nil {
			return nil, &DriverError{Driver: TypeQBittorrent, Message: "创建 multipart 失败"}
		}
		if _, err := part.Write(opts.TorrentBytes); err != nil {
			return nil, &DriverError{Driver: TypeQBittorrent, Message: "写入种子内容失败"}
		}
	case strings.TrimSpace(opts.Magnet) != "" || strings.TrimSpace(opts.URL) != "":
		uri := firstNonEmpty(opts.Magnet, opts.URL)
		if err := mw.WriteField("urls", uri); err != nil {
			return nil, &DriverError{Driver: TypeQBittorrent, Message: "写入 urls 字段失败"}
		}
	default:
		return nil, &DriverError{Driver: TypeQBittorrent, Message: "缺少 torrent 字节、磁力或下载 URL"}
	}

	savePath := firstNonEmpty(opts.SavePath, q.cfg.SavePath)
	category := firstNonEmpty(opts.Category, q.cfg.Category)
	pausedStr := strconv.FormatBool(opts.Paused)

	writeIfNotEmpty := func(k, v string) error {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return mw.WriteField(k, v)
	}
	if err := writeIfNotEmpty("savepath", savePath); err != nil {
		return nil, err
	}
	if err := writeIfNotEmpty("category", category); err != nil {
		return nil, err
	}
	if tags := NormalizeTags(opts.Tags); len(tags) > 0 {
		if err := mw.WriteField("tags", strings.Join(tags, ",")); err != nil {
			return nil, err
		}
	}
	// 同时写入 paused 与 stopped 以兼容 qBittorrent 4.x 与 5.x
	_ = mw.WriteField("paused", pausedStr)
	_ = mw.WriteField("stopped", pausedStr)
	if opts.SkipChecking {
		_ = mw.WriteField("skip_checking", "true")
	}
	if opts.AutoTMM != nil {
		_ = mw.WriteField("autoTMM", strconv.FormatBool(*opts.AutoTMM))
	} else if savePath != "" {
		// 指定保存路径且未显式指定 AutoTMM 时强制关闭 autoTMM，防止开启自动管理的 qB 忽略 savepath
		_ = mw.WriteField("autoTMM", "false")
	}
	if opts.Sequential || q.cfg.Sequential {
		_ = mw.WriteField("sequentialDownload", "true")
	}
	if opts.FirstLastPiecePrio {
		_ = mw.WriteField("firstLastPiecePrio", "true")
	}
	if opts.UploadLimitBytes > 0 {
		_ = mw.WriteField("upLimit", strconv.FormatInt(opts.UploadLimitBytes, 10))
	}
	if opts.DownloadLimitBytes > 0 {
		_ = mw.WriteField("dlLimit", strconv.FormatInt(opts.DownloadLimitBytes, 10))
	}
	if opts.RatioLimit > 0 {
		_ = mw.WriteField("ratioLimit", strconv.FormatFloat(opts.RatioLimit, 'f', -1, 64))
	}
	if opts.SeedingTimeLimit > 0 {
		_ = mw.WriteField("seedingTimeLimit", strconv.Itoa(opts.SeedingTimeLimit))
	}
	if opts.Cookie != "" {
		_ = mw.WriteField("cookie", opts.Cookie)
	}
	if err := mw.Close(); err != nil {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: "封装 multipart 请求体失败"}
	}

	q.mu.Lock()
	resp, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/add", nil, mw.FormDataContentType(), bodyBuf.Bytes())
	if err != nil {
		// qBittorrent 5.x 对已存在于队列中的种子可能直接返回 HTTP 409 Conflict
		var dErr *DriverError
		if errors.As(err, &dErr) && dErr.StatusCode == http.StatusConflict && expectedHash != "" && q.torrentExistsUnlocked(ctx, expectedHash) {
			q.mu.Unlock()
			return &AddResult{
				Hash:          NormalizeHash(expectedHash),
				AlreadyExists: true,
			}, nil
		}
		q.mu.Unlock()
		return nil, err
	}

	addedHash, accepted := isQBAddAccepted(resp, expectedHash)
	alreadyExists := false
	if !accepted && isQBTorrentAlreadyPresentText(resp.text()) && expectedHash != "" {
		if q.torrentExistsUnlocked(ctx, expectedHash) {
			addedHash = expectedHash
			accepted = true
			alreadyExists = true
		}
	}
	if accepted {
		q.invalidateTagsCacheUnlocked()
	}
	q.mu.Unlock()

	if !accepted {
		detail := resp.text()
		if detail == "" {
			detail = strconv.Itoa(resp.statusCode)
		}
		return nil, &DriverError{
			Driver:     TypeQBittorrent,
			Message:    "qBittorrent 拒绝添加种子: " + detail,
			StatusCode: resp.statusCode,
		}
	}

	if opts.SuperSeeding && addedHash != "" {
		if opts.ActionDelay > 0 {
			timer := time.NewTimer(opts.ActionDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		}
		q.mu.Lock()
		form := url.Values{"hashes": {addedHash}, "value": {"true"}}
		_, serr := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/setSuperSeeding", nil, "application/x-www-form-urlencoded", []byte(form.Encode()))
		q.mu.Unlock()
		if serr != nil {
			return nil, serr
		}
	}

	return &AddResult{
		Hash:          NormalizeHash(addedHash),
		AlreadyExists: alreadyExists,
	}, nil
}

func isQBTorrentAlreadyPresentText(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	return lower == "fails." || lower == "fails"
}

func isQBAddAccepted(resp qbResponse, expectedHash string) (string, bool) {
	text := strings.ToLower(resp.text())
	if resp.statusCode == http.StatusNoContent || text == "" || text == "ok" || text == "ok." {
		return expectedHash, true
	}
	var payload struct {
		FailureCount    int      `json:"failure_count"`
		AddedTorrentIDs []string `json:"added_torrent_ids"`
	}
	if json.Unmarshal(resp.body, &payload) == nil && payload.FailureCount == 0 && len(payload.AddedTorrentIDs) > 0 {
		if expectedHash == "" {
			return NormalizeHash(payload.AddedTorrentIDs[0]), true
		}
		for _, id := range payload.AddedTorrentIDs {
			if strings.EqualFold(strings.TrimSpace(id), expectedHash) {
				return expectedHash, true
			}
		}
		return NormalizeHash(payload.AddedTorrentIDs[0]), true
	}
	return "", false
}

func (q *QBittorrentClient) torrentExistsUnlocked(ctx context.Context, hash string) bool {
	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/torrents/info", url.Values{"hashes": {hash}}, "", nil)
	if err != nil {
		return false
	}
	var rows []qbRawTorrent
	if json.Unmarshal(resp.body, &rows) != nil {
		return false
	}
	for _, r := range rows {
		if strings.EqualFold(strings.TrimSpace(r.Hash), hash) {
			return true
		}
	}
	return false
}

// StartTorrents 启动/恢复种子（自动在 qB 5.x /start <-> qB 4.x /resume <-> 旧版 /command/resume 三级回退并缓存已探测风格）。
func (q *QBittorrentClient) StartTorrents(ctx context.Context, hashes []string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	pipe := strings.Join(clean, "|")
	csv := strings.Join(clean, ",")
	attempts := []qbAttempt{
		{method: http.MethodPost, path: "/api/v2/torrents/start", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV5},
		{method: http.MethodPost, path: "/api/v2/torrents/start/", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV5},
		{method: http.MethodPost, path: "/api/v2/torrents/resume", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV4},
		{method: http.MethodPost, path: "/api/v2/torrents/resume/", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV4},
		{method: http.MethodPost, path: "/command/resume", form: url.Values{"hashes": {pipe}}, style: qbControlStyleLegacy},
		{method: http.MethodPost, path: "/command/resume", form: url.Values{"hashes": {csv}}, style: qbControlStyleLegacy},
		{method: http.MethodGet, path: "/command/resume", params: url.Values{"hashes": {pipe}}, style: qbControlStyleLegacy},
		{method: http.MethodPost, path: "/command/resume", form: url.Values{"hash": {pipe}}, style: qbControlStyleLegacy},
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	_, style, err := q.requestWithFallbackUnlocked(ctx, reorderAttemptsByStyle(attempts, q.startStyle))
	if err == nil && style != qbControlStyleUnknown {
		q.startStyle = style
	}
	return err
}

// StopTorrents 停止/暂停种子（自动在 qB 5.x /stop <-> qB 4.x /pause <-> 旧版 /command/pause 三级回退并缓存已探测风格）。
func (q *QBittorrentClient) StopTorrents(ctx context.Context, hashes []string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	pipe := strings.Join(clean, "|")
	csv := strings.Join(clean, ",")
	attempts := []qbAttempt{
		{method: http.MethodPost, path: "/api/v2/torrents/stop", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV5},
		{method: http.MethodPost, path: "/api/v2/torrents/stop/", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV5},
		{method: http.MethodPost, path: "/api/v2/torrents/pause", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV4},
		{method: http.MethodPost, path: "/api/v2/torrents/pause/", form: url.Values{"hashes": {pipe}}, style: qbControlStyleV4},
		{method: http.MethodPost, path: "/command/pause", form: url.Values{"hashes": {pipe}}, style: qbControlStyleLegacy},
		{method: http.MethodPost, path: "/command/pause", form: url.Values{"hashes": {csv}}, style: qbControlStyleLegacy},
		{method: http.MethodGet, path: "/command/pause", params: url.Values{"hashes": {pipe}}, style: qbControlStyleLegacy},
		{method: http.MethodPost, path: "/command/pause", form: url.Values{"hash": {pipe}}, style: qbControlStyleLegacy},
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	_, style, err := q.requestWithFallbackUnlocked(ctx, reorderAttemptsByStyle(attempts, q.stopStyle))
	if err == nil && style != qbControlStyleUnknown {
		q.stopStyle = style
	}
	return err
}

// RemoveTorrents 删除种子（支持 deleteFiles 与在 DownloadRoot 边界内的空目录安全回溯清理）。
func (q *QBittorrentClient) RemoveTorrents(ctx context.Context, hashes []string, deleteFiles bool) (*DeleteResult, error) {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return &DeleteResult{}, nil
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	var cleanupDirs []string
	if deleteFiles && strings.TrimSpace(q.cfg.DownloadRoot) != "" {
		rows, err := q.fetchRawTorrentsUnlocked(ctx, ListFilter{Hashes: clean})
		if err == nil {
			for _, r := range rows {
				contentPath := resolveQBContentPath(r.ContentPath, r.SavePath, r.Name)
				cleanupDirs = append(cleanupDirs, collectCleanupCandidates(contentPath, r.SavePath, q.cfg.PathMappings)...)
			}
		}
	}

	pipe := strings.Join(clean, "|")
	csv := strings.Join(clean, ",")
	delStr := strconv.FormatBool(deleteFiles)
	legacyCmd := "/command/delete"
	if deleteFiles {
		legacyCmd = "/command/deletePerm"
	}
	attempts := []qbAttempt{
		{method: http.MethodPost, path: "/api/v2/torrents/delete", form: url.Values{"hashes": {pipe}, "deleteFiles": {delStr}}},
		{method: http.MethodPost, path: "/api/v2/torrents/delete/", form: url.Values{"hashes": {pipe}, "deleteFiles": {delStr}}},
		{method: http.MethodPost, path: "/api/v2/torrents/remove", form: url.Values{"hashes": {pipe}, "deleteFiles": {delStr}}},
		{method: http.MethodPost, path: legacyCmd, form: url.Values{"hashes": {pipe}}},
		{method: http.MethodPost, path: legacyCmd, form: url.Values{"hashes": {csv}}},
		{method: http.MethodGet, path: legacyCmd, params: url.Values{"hashes": {pipe}}},
	}
	if _, _, err := q.requestWithFallbackUnlocked(ctx, attempts); err != nil {
		return nil, err
	}

	removedDirs := 0
	if deleteFiles && len(cleanupDirs) > 0 && strings.TrimSpace(q.cfg.DownloadRoot) != "" {
		removedDirs = CleanupEmptyDirTree(cleanupDirs, q.cfg.DownloadRoot)
	}
	return &DeleteResult{
		DeletedCount: len(clean),
		RemovedDirs:  removedDirs,
	}, nil
}

// SetTorrentTags 设置种子标签（appendMode=true 为追加，false 为覆盖替换为目标标签集）。
func (q *QBittorrentClient) SetTorrentTags(ctx context.Context, hashes []string, tags []string, appendMode bool) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	normTags := NormalizeTags(tags)
	pipe := strings.Join(clean, "|")

	q.mu.Lock()
	defer q.mu.Unlock()

	if !appendMode {
		// 先查出现有标签再删除不需要的旧标签，避免 qB addTags 仅追加的问题
		rows, err := q.fetchRawTorrentsUnlocked(ctx, ListFilter{Hashes: clean})
		if err == nil && len(rows) > 0 {
			keep := make(map[string]struct{}, len(normTags))
			for _, t := range normTags {
				keep[strings.ToLower(t)] = struct{}{}
			}
			var toRemove []string
			seenRm := make(map[string]struct{})
			for _, r := range rows {
				for _, old := range NormalizeTags([]string{r.Tags}) {
					low := strings.ToLower(old)
					if _, want := keep[low]; !want {
						if _, dup := seenRm[low]; !dup {
							seenRm[low] = struct{}{}
							toRemove = append(toRemove, old)
						}
					}
				}
			}
			if len(toRemove) > 0 {
				rmForm := url.Values{"hashes": {pipe}, "tags": {strings.Join(toRemove, ",")}}
				if _, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/removeTags", nil, "application/x-www-form-urlencoded", []byte(rmForm.Encode())); err != nil {
					return err
				}
				q.invalidateTagsCacheUnlocked()
			}
		}
	}

	if len(normTags) == 0 {
		return nil
	}
	addForm := url.Values{"hashes": {pipe}, "tags": {strings.Join(normTags, ",")}}
	_, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/addTags", nil, "application/x-www-form-urlencoded", []byte(addForm.Encode()))
	if err == nil {
		q.invalidateTagsCacheUnlocked()
	}
	return err
}

// SetTorrentCategory 设置种子分类（若分类不存在则自动尝试创建后重试）。
func (q *QBittorrentClient) SetTorrentCategory(ctx context.Context, hashes []string, category string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	cat := strings.TrimSpace(category)
	pipe := strings.Join(clean, "|")
	form := url.Values{"hashes": {pipe}, "category": {cat}}

	q.mu.Lock()
	defer q.mu.Unlock()

	_, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/setCategory", nil, "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil && cat != "" {
		var dErr *DriverError
		if errors.As(err, &dErr) && dErr.StatusCode == http.StatusConflict {
			createForm := url.Values{"category": {cat}}
			if _, cerr := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/createCategory", nil, "application/x-www-form-urlencoded", []byte(createForm.Encode())); cerr == nil {
				_, err = q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/setCategory", nil, "application/x-www-form-urlencoded", []byte(form.Encode()))
			}
		}
	}
	return err
}

// SetSpeedLimit 设置 qBittorrent 全局下载/上传限速（KB/s 转为 B/s）。
func (q *QBittorrentClient) SetSpeedLimit(ctx context.Context, limit SpeedLimit) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if limit.DownloadKBps != nil {
		val := max(int64(0), *limit.DownloadKBps) * 1024
		form := url.Values{"limit": {strconv.FormatInt(val, 10)}}
		if _, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/transfer/setDownloadLimit", nil, "application/x-www-form-urlencoded", []byte(form.Encode())); err != nil {
			return err
		}
	}
	if limit.UploadKBps != nil {
		val := max(int64(0), *limit.UploadKBps) * 1024
		form := url.Values{"limit": {strconv.FormatInt(val, 10)}}
		if _, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/transfer/setUploadLimit", nil, "application/x-www-form-urlencoded", []byte(form.Encode())); err != nil {
			return err
		}
	}
	return nil
}

// GetTransferStats 获取 qBittorrent 全局传输速率、累计流量与磁盘剩余空间。
// 注：qBittorrent 的 /api/v2/transfer/info 不包含 free_space_on_disk，因此附加带 15s 缓存的
// /api/v2/sync/maindata?rid=0 探测 server_state.free_space_on_disk，失败时静默降级为未知。
func (q *QBittorrentClient) GetTransferStats(ctx context.Context) (*TransferStats, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/transfer/info", nil, "", nil)
	if err != nil {
		return nil, err
	}
	var raw struct {
		DlInfoSpeed      int64  `json:"dl_info_speed"`
		UpInfoSpeed      int64  `json:"up_info_speed"`
		DlInfoData       int64  `json:"dl_info_data"`
		UpInfoData       int64  `json:"up_info_data"`
		ConnectionStatus string `json:"connection_status"`
	}
	if err := json.Unmarshal(resp.body, &raw); err != nil {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: fmt.Sprintf("解析传输状态失败: %v", err)}
	}

	freeSpace, hasFreeSpace := q.fetchFreeSpaceUnlocked(ctx)
	return &TransferStats{
		DownloadSpeed:    raw.DlInfoSpeed,
		UploadSpeed:      raw.UpInfoSpeed,
		DownloadData:     raw.DlInfoData,
		UploadData:       raw.UpInfoData,
		FreeSpace:        freeSpace,
		HasFreeSpace:     hasFreeSpace,
		ConnectionStatus: raw.ConnectionStatus,
	}, nil
}

const qbFreeSpaceCacheTTL = 15 * time.Second

func (q *QBittorrentClient) fetchFreeSpaceUnlocked(ctx context.Context) (int64, bool) {
	if q.freeSpaceKnown && time.Since(q.freeSpaceCachedAt) < qbFreeSpaceCacheTTL {
		return q.freeSpaceCached, true
	}
	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/sync/maindata", url.Values{"rid": {"0"}}, "", nil)
	if err != nil {
		if q.freeSpaceKnown {
			return q.freeSpaceCached, true
		}
		return 0, false
	}
	var md struct {
		ServerState struct {
			FreeSpaceOnDisk *int64 `json:"free_space_on_disk"`
		} `json:"server_state"`
	}
	if err := json.Unmarshal(resp.body, &md); err != nil || md.ServerState.FreeSpaceOnDisk == nil || *md.ServerState.FreeSpaceOnDisk < 0 {
		if q.freeSpaceKnown {
			return q.freeSpaceCached, true
		}
		return 0, false
	}
	q.freeSpaceCached = *md.ServerState.FreeSpaceOnDisk
	q.freeSpaceKnown = true
	q.freeSpaceCachedAt = time.Now()
	return q.freeSpaceCached, true
}

// GetTorrentFiles 获取单个种子的文件列表。
func (q *QBittorrentClient) GetTorrentFiles(ctx context.Context, hash string) ([]TorrentFile, error) {
	nh := NormalizeHash(hash)
	if nh == "" {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: "缺少种子 hash"}
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	resp, err := q.requestUnlocked(ctx, http.MethodGet, "/api/v2/torrents/files", url.Values{"hash": {nh}}, "", nil)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Index    int     `json:"index"`
		Name     string  `json:"name"`
		Size     int64   `json:"size"`
		Progress float64 `json:"progress"`
		Priority int     `json:"priority"`
	}
	if err := json.Unmarshal(resp.body, &raw); err != nil {
		return nil, &DriverError{Driver: TypeQBittorrent, Message: fmt.Sprintf("解析种子文件列表失败: %v", err)}
	}
	out := make([]TorrentFile, 0, len(raw))
	for i, f := range raw {
		idx := f.Index
		if idx == 0 && i > 0 {
			idx = i
		}
		out = append(out, TorrentFile{
			Index:    idx,
			Name:     f.Name,
			Size:     f.Size,
			Progress: math.Round(f.Progress*10000.0) / 100.0,
			Priority: f.Priority,
			Wanted:   f.Priority > 0,
		})
	}
	return out, nil
}

// SetWantedFiles 设置指定种子要下载与不下载的文件索引集合。
func (q *QBittorrentClient) SetWantedFiles(ctx context.Context, hash string, wantedIDs []int, unwantedIDs []int) error {
	nh := NormalizeHash(hash)
	if nh == "" {
		return &DriverError{Driver: TypeQBittorrent, Message: "缺少种子 hash"}
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(unwantedIDs) > 0 {
		form := url.Values{"hash": {nh}, "id": {joinIntIDs(unwantedIDs, "|")}, "priority": {"0"}}
		if _, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/filePrio", nil, "application/x-www-form-urlencoded", []byte(form.Encode())); err != nil {
			return err
		}
	}
	if len(wantedIDs) > 0 {
		form := url.Values{"hash": {nh}, "id": {joinIntIDs(wantedIDs, "|")}, "priority": {"1"}}
		if _, err := q.requestUnlocked(ctx, http.MethodPost, "/api/v2/torrents/filePrio", nil, "application/x-www-form-urlencoded", []byte(form.Encode())); err != nil {
			return err
		}
	}
	return nil
}

// Reannounce 触发种子 Tracker 强制汇报（支持三级端点回退）。
func (q *QBittorrentClient) Reannounce(ctx context.Context, hashes []string) error {
	clean := normalizeHashes(hashes)
	if len(clean) == 0 {
		return nil
	}
	pipe := strings.Join(clean, "|")
	csv := strings.Join(clean, ",")
	attempts := []qbAttempt{
		{method: http.MethodPost, path: "/api/v2/torrents/reannounce", form: url.Values{"hashes": {pipe}}},
		{method: http.MethodPost, path: "/api/v2/torrents/reannounce/", form: url.Values{"hashes": {pipe}}},
		{method: http.MethodPost, path: "/command/reannounce", form: url.Values{"hashes": {pipe}}},
		{method: http.MethodPost, path: "/command/reannounce", form: url.Values{"hashes": {csv}}},
		{method: http.MethodGet, path: "/command/reannounce", params: url.Values{"hashes": {pipe}}},
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	_, _, err := q.requestWithFallbackUnlocked(ctx, attempts)
	return err
}

func normalizeHashes(hashes []string) []string {
	seen := make(map[string]struct{}, len(hashes))
	out := make([]string, 0, len(hashes))
	for _, h := range hashes {
		nh := NormalizeHash(h)
		if nh == "" {
			continue
		}
		if _, dup := seen[nh]; dup {
			continue
		}
		seen[nh] = struct{}{}
		out = append(out, nh)
	}
	return out
}

func joinIntIDs(ids []int, sep string) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.Itoa(id))
	}
	return strings.Join(parts, sep)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
