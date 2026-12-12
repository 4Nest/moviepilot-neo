package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// SpiderResult 表示单个专站或通用站点单页抓取的结果。
type SpiderResult struct {
	Torrents   []domain.TorrentInfo
	AuthFailed bool
	PageSize   int
}

// SiteSpiderAdapter 定义 14 专站 + 公开动漫站统一适配器接口。
type SiteSpiderAdapter interface {
	Name() string
	PageSize() int
	Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error)
}

// SpiderRegistry 管理 14 套专站 JSON/API 适配器、Unit3D/Gazelle JSON、Mikan/AniBT 公开站及通用 HTML/RSS 回退。
type SpiderRegistry struct {
	httpClient   *http.Client
	flareSolverr *FlareSolverrClient
	adapters     map[string]SiteSpiderAdapter

	csrfMu    sync.RWMutex
	csrfCache map[string]string // 按 domain 隔离 TNode CSRF Token 防串站

	detailSubMu    sync.RWMutex
	detailSubCache map[string]detailSubCacheEntry // 按 PageURL 缓存详情页完整副标题（防重复抓站）
}

type detailSubCacheEntry struct {
	subtitle  string
	expiresAt time.Time
}

// NewSpiderRegistry 注册全部 14 套专站 JSON/API 适配器 + Mikan/AniBT/Unit3D/Gazelle。
func NewSpiderRegistry(cli *http.Client, fs *FlareSolverrClient) *SpiderRegistry {
	if cli == nil {
		cli = &http.Client{Timeout: 15 * time.Second}
	}
	r := &SpiderRegistry{
		httpClient:   cli,
		flareSolverr: fs,
		adapters:       make(map[string]SiteSpiderAdapter),
		csrfCache:      make(map[string]string),
		detailSubCache: make(map[string]detailSubCacheEntry),
	}
	// 14 套专站适配器（严格对齐 moviepilot-neo SPIDER_PARSER_CLASSES）
	r.register(&mtorrentAdapter{cli: cli})
	r.register(&hddolbyAdapter{cli: cli})
	r.register(&haidanAdapter{cli: cli})
	r.register(&yemaAdapter{cli: cli})
	r.register(&rousiProAdapter{cli: cli})
	r.register(&sunnyPTAdapter{cli: cli})
	r.register(&hdareaAdapter{cli: cli})
	r.register(&hdwingAdapter{cli: cli, fs: fs})
	r.register(&piggoAdapter{cli: cli})
	r.register(&fluxTorrentAdapter{cli: cli})
	r.register(&colaPTAdapter{cli: cli})
	r.register(&milkieAdapter{cli: cli})
	r.register(&torrentLeechAdapter{cli: cli})
	r.register(&tnodeAdapter{cli: cli, reg: r})

	// 公开站 & 国际站 JSON API
	r.register(&mikanAdapter{cli: cli})
	r.register(&anibtAdapter{cli: cli})
	r.register(&unit3dJSONAdapter{cli: cli})
	r.register(&gazelleJSONAdapter{cli: cli})
	return r
}

func (r *SpiderRegistry) register(a SiteSpiderAdapter) {
	r.adapters[strings.ToLower(a.Name())] = a
}

// SupportedSpecialSpiders 返回已注册的专站适配器名称列表。
func (r *SpiderRegistry) SupportedSpecialSpiders() []string {
	out := make([]string, 0, len(r.adapters))
	for _, a := range r.adapters {
		out = append(out, a.Name())
	}
	return out
}

// FetchDetailSubtitle 按需抓取 PT 站点种子详情页（如 NexusPHP details.php）的完整副标题，
// 用于解决彩虹岛等站点在 torrents.php 列表页服务端硬截断副标题（末尾 `..`）丢失 `| 第18集 |` 的问题。
// 内置按 PageURL 1 小时缓存与 5 秒单次超时，避免对站点产生冗余请求。
func (r *SpiderRegistry) FetchDetailSubtitle(ctx context.Context, tor domain.TorrentInfo) (string, error) {
	if r == nil {
		return "", nil
	}
	pageURL := strings.TrimSpace(tor.PageURL)
	if pageURL == "" || (!strings.HasPrefix(pageURL, "http://") && !strings.HasPrefix(pageURL, "https://")) {
		return "", nil
	}
	now := time.Now()
	r.detailSubMu.RLock()
	if ent, ok := r.detailSubCache[pageURL]; ok && now.Before(ent.expiresAt) {
		r.detailSubMu.RUnlock()
		return ent.subtitle, nil
	}
	r.detailSubMu.RUnlock()

	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(qCtx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", err
	}
	ua := strings.TrimSpace(tor.SiteUA)
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	if ck := strings.TrimSpace(tor.SiteCookie); ck != "" {
		req.Header.Set("Cookie", ck)
	}
	cli := r.httpClient
	if cli == nil {
		cli = &http.Client{Timeout: 6 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("详情页 HTTP %d", resp.StatusCode)
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if rerr != nil {
		return "", rerr
	}
	body := string(raw)
	if looksLikeLoginRedirect(body) {
		return "", fmt.Errorf("详情页返回登录页")
	}
	sub := ExtractDetailPageSubtitle(body)
	r.detailSubMu.Lock()
	if len(r.detailSubCache) > 2048 {
		for k, v := range r.detailSubCache {
			if now.After(v.expiresAt) {
				delete(r.detailSubCache, k)
			}
		}
	}
	ttl := time.Hour
	if sub == "" {
		ttl = 10 * time.Minute
	}
	r.detailSubCache[pageURL] = detailSubCacheEntry{
		subtitle:  sub,
		expiresAt: now.Add(ttl),
	}
	r.detailSubMu.Unlock()
	return sub, nil
}

// SearchSite 自动按站点 parser/schema 路由至对应专站 JSON/API、公开 RSS 或通用 HTML CSS 爬虫。
func (r *SpiderRegistry) SearchSite(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	if site == nil {
		return SpiderResult{}, fmt.Errorf("站点配置为空")
	}
	for _, key := range []string{site.Def.Parser, site.Def.Schema} {
		if a, ok := r.adapters[strings.ToLower(strings.TrimSpace(key))]; ok {
			return a.Search(ctx, site, keyword, mtype, cat, page)
		}
	}
	// 公开 RSS 搜索站点（Nyaa / DMHY / ACG.RIP / TorrentGalaxy）
	if site.Def.RSSSearchURL != "" {
		return r.searchPublicRSS(ctx, site, keyword)
	}
	// 通用声明式 CSS + 模板 HTML 爬虫
	sp := NewHTMLSpider(site, r.httpClient, r.flareSolverr)
	torrents, authFailed, err := sp.Search(ctx, keyword, mtype, cat, page)
	return SpiderResult{
		Torrents:   torrents,
		AuthFailed: authFailed,
		PageSize:   sp.PageSize(),
	}, err
}

func (r *SpiderRegistry) searchPublicRSS(ctx context.Context, site *ResolvedSite, keyword string) (SpiderResult, error) {
	cleanKW := strings.TrimSpace(keyword)
	isDMHY := strings.Contains(strings.ToLower(site.Def.Domain), "dmhy") || strings.Contains(strings.ToLower(site.Def.RSSSearchURL), "dmhy.org")
	if isDMHY && cleanKW != "" {
		cleanKW = cleanPublicRSSSearchKeyword(cleanKW)
	}
	res, status, err := r.doPublicRSSFetch(ctx, site, cleanKW)
	// 若原关键词触发 400（如部分 RSS 引擎对标点连字符解析异常），清洗标点后再试一次
	if err != nil && status == http.StatusBadRequest && cleanKW != "" {
		fallbackKW := cleanPublicRSSSearchKeyword(cleanKW)
		if fallbackKW != "" && fallbackKW != cleanKW {
			res2, _, err2 := r.doPublicRSSFetch(ctx, site, fallbackKW)
			if err2 == nil {
				return res2, nil
			}
		}
	}
	return res, err
}

func (r *SpiderRegistry) doPublicRSSFetch(ctx context.Context, site *ResolvedSite, keyword string) (SpiderResult, int, error) {
	targetURL := strings.ReplaceAll(site.Def.RSSSearchURL, "{keyword}", url.QueryEscape(strings.TrimSpace(keyword)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return SpiderResult{}, 0, err
	}
	req.Header.Set("User-Agent", firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"))
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return SpiderResult{}, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return SpiderResult{}, resp.StatusCode, fmt.Errorf("公开 RSS 站点返回 HTTP %d", resp.StatusCode)
	}
	items, err := ParseRSSStream(resp.Body, site)
	return SpiderResult{Torrents: items, PageSize: 100}, resp.StatusCode, err
}

var rePublicRSSPunctSep = regexp.MustCompile(`[\-—–：:·~～/]+`)

func cleanPublicRSSSearchKeyword(kw string) string {
	cleaned := rePublicRSSPunctSep.ReplaceAllString(strings.TrimSpace(kw), " ")
	return strings.Join(strings.Fields(cleaned), " ")
}

func doJSONRequest(ctx context.Context, cli *http.Client, method, targetURL string, headers map[string]string, body any) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, rerr
}

func baseTorrentMeta(site *ResolvedSite) domain.TorrentInfo {
	return domain.TorrentInfo{
		SiteID:               site.Runtime.ID,
		SiteName:             firstNonEmpty(site.Runtime.Name, site.Def.Name),
		SiteDomain:           site.Def.Domain,
		SiteCookie:           site.Runtime.Cookie,
		SiteUA:               site.Runtime.UA,
		SiteProxy:            site.Runtime.Proxy,
		SitePublic:           site.Runtime.Public || site.Def.Public,
		SiteDownloader:       site.Runtime.Downloader,
		SiteOrder:            site.Runtime.Pri,
		DownloadVolumeFactor: 1.0,
		UploadVolumeFactor:   1.0,
		Freeleech:            "普通",
	}
}

func parseDiscountFactors(discount string) (dl, ul float64) {
	switch strings.ToUpper(strings.TrimSpace(discount)) {
	case "FREE", "_2X_FREE", "FREELEECH":
		if strings.Contains(strings.ToUpper(discount), "2X") {
			return 0, 2
		}
		return 0, 1
	case "PERCENT_50", "50%", "HALF":
		return 0.5, 1
	case "_2X_PERCENT_50":
		return 0.5, 2
	case "PERCENT_30", "30%":
		return 0.3, 1
	case "_2X":
		return 1, 2
	default:
		return 1, 1
	}
}

func jsonInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(x))
		return i
	}
	return 0
}

func jsonInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case string:
		i, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return i
	}
	return 0
}

func jsonStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprintf("%v", v))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

func jsonBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		l := strings.ToLower(strings.TrimSpace(x))
		return l != "" && l != "0" && l != "false" && l != "no"
	}
	return false
}

// 1. mTorrent (M-Team)
type mtorrentAdapter struct{ cli *http.Client }

func (a *mtorrentAdapter) Name() string  { return "mTorrent" }
func (a *mtorrentAdapter) PageSize() int { return 100 }
func (a *mtorrentAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	apiBase := strings.TrimRight(firstNonEmpty(site.Def.APIURL, "https://api."+site.Def.Domain+"/api"), "/")
	searchURL := apiBase + "/torrent/search"
	kw := strings.TrimSpace(keyword)
	if reIMDBExact.MatchString(kw) {
		kw = "https://www.imdb.com/title/" + kw
	}
	var cats []string
	if strings.TrimSpace(cat) != "" {
		for _, c := range strings.Split(cat, ",") {
			if s := strings.TrimSpace(c); s != "" {
				cats = append(cats, s)
			}
		}
	} else if mtype == domain.MediaTypeMovie {
		cats = []string{"401", "419", "420", "421", "439", "405", "404"}
	} else if mtype == domain.MediaTypeTV {
		cats = []string{"403", "402", "435", "438", "404", "405"}
	}
	payload := map[string]any{
		"keyword":    kw,
		"categories": cats,
		"pageNumber": page + 1,
		"pageSize":   a.PageSize(),
		"visible":    1,
	}
	headers := map[string]string{
		"x-api-key":  firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"User-Agent": firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	code, raw, err := doJSONRequest(ctx, a.cli, http.MethodPost, searchURL, headers, payload)
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return SpiderResult{AuthFailed: true, PageSize: a.PageSize()}, fmt.Errorf("M-Team 鉴权失效（HTTP %d）", code)
	}
	var resp struct {
		Code string `json:"code"`
		Data struct {
			Data []map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	if resp.Code != "" && resp.Code != "0" {
		return SpiderResult{AuthFailed: resp.Code == "401" || resp.Code == "403", PageSize: a.PageSize()}, fmt.Errorf("M-Team 返回业务码 %s", resp.Code)
	}
	siteURL := ensureTrailingSlash(firstNonEmpty(site.Runtime.URL, site.Def.URL))
	out := make([]domain.TorrentInfo, 0, len(resp.Data.Data))
	for _, row := range resp.Data.Data {
		t := baseTorrentMeta(site)
		id := jsonStr(row, "id")
		t.Title = jsonStr(row, "name")
		t.Description = jsonStr(row, "smallDescr")
		t.Size = jsonInt64(row["size"])
		t.PubDate = jsonStr(row, "createdDate")
		t.PageURL = siteURL + "detail/" + id
		t.Enclosure = apiBase + "/torrent/genDlToken?id=" + id
		if status, ok := row["status"].(map[string]any); ok {
			t.Seeders = jsonInt(status["seeders"])
			t.Peers = jsonInt(status["leechers"])
			t.Grabs = jsonInt(status["timesCompleted"])
			dl, ul := parseDiscountFactors(jsonStr(status, "discount"))
			if promo, ok := status["promotionRule"].(map[string]any); ok {
				pdl, pul := parseDiscountFactors(jsonStr(promo, "discount"))
				if pdl < dl {
					dl = pdl
				}
				if pul > ul {
					ul = pul
				}
			}
			t.DownloadVolumeFactor = dl
			t.UploadVolumeFactor = ul
			t.Freeleech = formatVolumeFactorLabel(dl, ul)
		}
		if lbls, ok := row["labelsNew"].([]any); ok {
			for _, l := range lbls {
				if s := strings.TrimSpace(fmt.Sprintf("%v", l)); s != "" {
					t.Labels = append(t.Labels, s)
				}
			}
		}
		out = append(out, t)
	}
	return SpiderResult{Torrents: out, PageSize: a.PageSize()}, nil
}

// 2. HDDolby (含 uhddolby.com 别名，1:1 对齐原版 hddolby.py 协议与促销/标签映射)
type hddolbyAdapter struct{ cli *http.Client }

var hddolbyLabelMap = map[string]string{
	"gf": "官方", "gy": "国语", "yy": "粤语", "ja": "日语", "ko": "韩语",
	"zz": "中文字幕", "jz": "禁转", "xz": "限转", "diy": "DIY", "sf": "首发",
	"yq": "应求", "m0": "零魔", "yc": "原创", "gz": "官字", "db": "Dolby Vision",
	"hdr10": "HDR10", "hdrm": "HDR10+", "tx": "特效", "lz": "连载", "wj": "完结",
	"hdrv": "HDR Vivid", "hlg": "HLG", "hq": "高码率", "hfr": "高帧率",
}

func (a *hddolbyAdapter) Name() string  { return "HDDolby" }
func (a *hddolbyAdapter) PageSize() int { return 100 }
func (a *hddolbyAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	searchURL := "https://api." + site.Def.Domain + "/api/v1/torrent/search"
	if site.Def.Domain == "uhddolby.com" {
		searchURL = "https://www.uhddolby.com/api/v1/torrent/search"
	}
	if site.Def.APIURL != "" {
		searchURL = strings.TrimRight(site.Def.APIURL, "/") + "/torrent/search"
	}
	var categories []int
	if strings.TrimSpace(cat) != "" {
		for _, part := range strings.Split(cat, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
				categories = append(categories, n)
			}
		}
	}
	if len(categories) == 0 {
		switch mtype {
		case domain.MediaTypeMovie:
			categories = []int{401, 405}
		case domain.MediaTypeTV:
			categories = []int{402, 403, 404, 405}
		default:
			categories = []int{401, 402, 403, 404, 405}
		}
	}
	payload := map[string]any{
		"keyword":     strings.TrimSpace(keyword),
		"page_number": page,
		"page_size":   a.PageSize(),
		"categories":  categories,
		"visible":     1,
	}
	siteURL := ensureTrailingSlash(firstNonEmpty(site.Runtime.URL, site.Def.URL))
	headers := map[string]string{
		"Accept":     "application/json, text/plain, */*",
		"Referer":    siteURL,
		"x-api-key":  firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"Cookie":     site.Runtime.Cookie,
		"User-Agent": firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	code, raw, err := doJSONRequest(ctx, a.cli, http.MethodPost, searchURL, headers, payload)
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return SpiderResult{AuthFailed: true, PageSize: a.PageSize()}, fmt.Errorf("HDDolby 鉴权失效（HTTP %d）", code)
	}
	if code >= 400 {
		return SpiderResult{PageSize: a.PageSize()}, fmt.Errorf("HDDolby 返回 HTTP %d", code)
	}
	var resp struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return SpiderResult{PageSize: a.PageSize()}, nil
	}
	if resp.Error != nil && resp.Error.Message != "" {
		return SpiderResult{PageSize: a.PageSize()}, fmt.Errorf("HDDolby 搜索失败: %s", resp.Error.Message)
	}
	out := make([]domain.TorrentInfo, 0, len(resp.Data))
	for _, row := range resp.Data {
		title := jsonStr(row, "name", "title")
		if title == "" {
			continue
		}
		t := baseTorrentMeta(site)
		id := jsonStr(row, "id")
		t.Title = title
		t.Description = jsonStr(row, "small_descr", "subtitle")
		t.Size = jsonInt64(row["size"])
		t.Seeders = jsonInt(row["seeders"])
		t.Peers = jsonInt(row["leechers"])
		t.Grabs = jsonInt(row["times_completed"])
		t.PubDate = jsonStr(row, "added")
		t.HitAndRun = jsonBool(row["hr"])
		t.PageURL = siteURL + "details.php?id=" + id + "&hit=1"
		downhash := jsonStr(row, "downhash")
		if downhash != "" {
			t.Enclosure = siteURL + "download.php?id=" + id + "&downhash=" + url.QueryEscape(downhash)
		} else {
			t.Enclosure = siteURL + "download.php?id=" + id
		}
		if imdb := jsonStr(row, "imdb_id"); imdb != "" && imdb != "0" {
			t.IMDBID = imdb
		}
		promo := jsonInt(row["promotion_time_type"])
		dl, ul := 1.0, 1.0
		switch promo {
		case 2:
			dl = 0
		case 3:
			ul = 2
		case 4:
			dl, ul = 0, 2
		case 5:
			dl = 0.5
		case 6:
			dl, ul = 0.5, 2
		case 7:
			dl = 0.3
		}
		t.DownloadVolumeFactor = dl
		t.UploadVolumeFactor = ul
		t.Freeleech = formatVolumeFactorLabel(dl, ul)
		if freeUntil := jsonStr(row, "promotion_until"); freeUntil != "" && !strings.HasPrefix(freeUntil, "0000-00-00") {
			t.FreeDate = freeUntil
		}
		if rawTags := jsonStr(row, "tags"); rawTags != "" {
			for _, part := range strings.Split(rawTags, ";") {
				if mapped, ok := hddolbyLabelMap[strings.TrimSpace(part)]; ok {
					t.Labels = append(t.Labels, mapped)
				}
			}
		}
		out = append(out, t)
	}
	return SpiderResult{Torrents: out, PageSize: a.PageSize()}, nil
}

// 3. Haidan (海胆之家)
type haidanAdapter struct{ cli *http.Client }

func (a *haidanAdapter) Name() string  { return "Haidan" }
func (a *haidanAdapter) PageSize() int { return 50 }
func (a *haidanAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	sp := NewHTMLSpider(site, a.cli, nil)
	torrents, authFailed, err := sp.Search(ctx, keyword, mtype, cat, page)
	return SpiderResult{Torrents: torrents, AuthFailed: authFailed, PageSize: a.PageSize()}, err
}

// 4. Yema (野马 PT)
type yemaAdapter struct{ cli *http.Client }

func (a *yemaAdapter) Name() string  { return "Yema" }
func (a *yemaAdapter) PageSize() int { return 50 }
func (a *yemaAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Def.APIURL, site.Runtime.URL, site.Def.URL), "/")
	target := base + "/api/torrent/fetchOpenTorrentList"
	headers := map[string]string{
		"Cookie":     site.Runtime.Cookie,
		"User-Agent": firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	payload := map[string]any{"keyword": keyword, "pageNum": page + 1, "pageSize": a.PageSize()}
	return executeGenericJSONList(ctx, a.cli, http.MethodPost, target, headers, payload, site, a.PageSize())
}

// 5. RousiPro (Rousi.pro API v1 Bearer Token)
type rousiProAdapter struct{ cli *http.Client }

func (a *rousiProAdapter) Name() string  { return "RousiPro" }
func (a *rousiProAdapter) PageSize() int { return 100 }
func (a *rousiProAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Def.APIURL, site.Runtime.URL, site.Def.URL), "/")
	u, _ := url.Parse(base + "/api/v1/torrents")
	q := u.Query()
	q.Set("page", strconv.Itoa(page+1))
	q.Set("page_size", strconv.Itoa(a.PageSize()))
	if keyword != "" {
		q.Set("keyword", keyword)
	}
	if mtype == domain.MediaTypeMovie {
		q.Set("category", "movie")
	} else if mtype == domain.MediaTypeTV {
		q.Set("category", "tv")
	}
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.Token, site.Runtime.APIKey),
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 6. SunnyPT
type sunnyPTAdapter struct{ cli *http.Client }

func (a *sunnyPTAdapter) Name() string  { return "SunnyPT" }
func (a *sunnyPTAdapter) PageSize() int { return 100 }
func (a *sunnyPTAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Def.APIURL, site.Runtime.URL, site.Def.URL), "/")
	u, _ := url.Parse(base + "/api/v1/torrents")
	q := u.Query()
	q.Set("keyword", keyword)
	q.Set("page", strconv.Itoa(page+1))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"X-API-Key":     firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 7. HDArea (高清视界 API v1)
type hdareaAdapter struct{ cli *http.Client }

func (a *hdareaAdapter) Name() string  { return "HDArea" }
func (a *hdareaAdapter) PageSize() int { return 100 }
func (a *hdareaAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	apiBase := strings.TrimRight(firstNonEmpty(site.Def.APIURL, strings.TrimRight(site.Def.URL, "/")+"/api/v1"), "/")
	u, _ := url.Parse(apiBase + "/torrents")
	q := u.Query()
	q.Set("keyword", keyword)
	q.Set("page", strconv.Itoa(page+1))
	q.Set("page_size", strconv.Itoa(a.PageSize()))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"X-API-Key":     firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 8. HDWing (基于 HTMLSpider 解析 table.torrent_list)
type hdwingAdapter struct {
	cli *http.Client
	fs  *FlareSolverrClient
}

func (a *hdwingAdapter) Name() string  { return "HDWing" }
func (a *hdwingAdapter) PageSize() int { return 100 }
func (a *hdwingAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	sp := NewHTMLSpider(site, a.cli, a.fs)
	torrents, authFailed, err := sp.Search(ctx, keyword, mtype, cat, page)
	return SpiderResult{Torrents: torrents, AuthFailed: authFailed, PageSize: sp.PageSize()}, err
}

// 9. Piggo (猪猪实验室 API)
type piggoAdapter struct{ cli *http.Client }

func (a *piggoAdapter) Name() string  { return "Piggo" }
func (a *piggoAdapter) PageSize() int { return 100 }
func (a *piggoAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	apiBase := strings.TrimRight(firstNonEmpty(site.Def.APIURL, "https://api.piggo.me/v1/api"), "/")
	u, _ := url.Parse(apiBase + "/torrents")
	q := u.Query()
	q.Set("page", strconv.Itoa(page+1))
	q.Set("per_page", strconv.Itoa(a.PageSize()))
	kw := strings.TrimSpace(keyword)
	if reIMDBExact.MatchString(kw) {
		q.Set("imdb_id", kw)
	} else if kw != "" {
		q.Set("keyword", kw)
	}
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 10. FluxTorrent (好学 hxpt.org)
type fluxTorrentAdapter struct{ cli *http.Client }

func (a *fluxTorrentAdapter) Name() string  { return "FluxTorrent" }
func (a *fluxTorrentAdapter) PageSize() int { return 100 }
func (a *fluxTorrentAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Def.APIURL, site.Runtime.URL, site.Def.URL), "/")
	u, _ := url.Parse(base + "/api/v1/torrents")
	q := u.Query()
	q.Set("keyword", keyword)
	q.Set("page", strconv.Itoa(page+1))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.Token, site.Runtime.APIKey),
		"Cookie":        site.Runtime.Cookie,
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 11. ColaPT
type colaPTAdapter struct{ cli *http.Client }

func (a *colaPTAdapter) Name() string  { return "ColaPT" }
func (a *colaPTAdapter) PageSize() int { return 100 }
func (a *colaPTAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Def.APIURL, site.Runtime.URL, site.Def.URL), "/")
	u, _ := url.Parse(base + "/api/torrents")
	q := u.Query()
	q.Set("keyword", keyword)
	q.Set("page", strconv.Itoa(page+1))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.Token, site.Runtime.APIKey),
		"Cookie":        site.Runtime.Cookie,
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 12. Milkie
type milkieAdapter struct{ cli *http.Client }

func (a *milkieAdapter) Name() string  { return "Milkie" }
func (a *milkieAdapter) PageSize() int { return 100 }
func (a *milkieAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL, "https://milkie.cc"), "/")
	u, _ := url.Parse(base + "/api/v1/torrents")
	q := u.Query()
	q.Set("query", keyword)
	q.Set("pi", strconv.Itoa(page))
	q.Set("ps", strconv.Itoa(a.PageSize()))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"x-milkie-auth": firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 13. TorrentLeech
type torrentLeechAdapter struct{ cli *http.Client }

func (a *torrentLeechAdapter) Name() string  { return "TorrentLeech" }
func (a *torrentLeechAdapter) PageSize() int { return 100 }
func (a *torrentLeechAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL), "/")
	target := base + "/torrents/browse/list/page/" + strconv.Itoa(page+1)
	if strings.TrimSpace(keyword) != "" {
		target = base + "/torrents/browse/list/query/" + url.PathEscape(keyword) + "/page/" + strconv.Itoa(page+1)
	}
	headers := map[string]string{
		"Cookie":     site.Runtime.Cookie,
		"User-Agent": firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, target, headers, nil, site, a.PageSize())
}

// 14. TNodeSpider (按域名隔离 CSRF Token 缓存)
type tnodeAdapter struct {
	cli *http.Client
	reg *SpiderRegistry
}

func (a *tnodeAdapter) Name() string  { return "TNodeSpider" }
func (a *tnodeAdapter) PageSize() int { return 50 }
func (a *tnodeAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL), "/")
	a.reg.csrfMu.RLock()
	csrf := a.reg.csrfCache[site.Def.Domain]
	a.reg.csrfMu.RUnlock()

	headers := map[string]string{
		"Cookie":       site.Runtime.Cookie,
		"X-CSRF-TOKEN": csrf,
		"User-Agent":   firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	payload := map[string]any{"keyword": keyword, "page": page + 1, "size": a.PageSize()}
	return executeGenericJSONList(ctx, a.cli, http.MethodPost, base+"/api/torrent/advancedSearch", headers, payload, site, a.PageSize())
}

// 15. Mikan 公开番剧 RSS 适配器
type mikanAdapter struct{ cli *http.Client }

func (a *mikanAdapter) Name() string  { return "Mikan" }
func (a *mikanAdapter) PageSize() int { return 100 }
func (a *mikanAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL, "https://mikanani.me"), "/")
	target := base + "/RSS/Classic"
	if strings.TrimSpace(keyword) != "" {
		target = base + "/RSS/Search?searchstr=" + url.QueryEscape(keyword)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	req.Header.Set("User-Agent", firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"))
	resp, err := a.cli.Do(req)
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return SpiderResult{PageSize: a.PageSize()}, fmt.Errorf("Mikan 返回 HTTP %d", resp.StatusCode)
	}
	items, err := ParseRSSStream(resp.Body, site)
	return SpiderResult{Torrents: items, PageSize: a.PageSize()}, err
}

// 16. AniBT 公开站适配器（官方 RSS XML：https://anibt.net/rss/magnets.xml?q=）
type anibtAdapter struct{ cli *http.Client }

func (a *anibtAdapter) Name() string  { return "AniBT" }
func (a *anibtAdapter) PageSize() int { return 50 }
func (a *anibtAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	// AniBT RSS 不提供分页游标，翻页直接返回空
	if page > 0 {
		return SpiderResult{PageSize: a.PageSize()}, nil
	}
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL, "https://anibt.net"), "/")
	u, err := url.Parse(base + "/rss/magnets.xml")
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	// 规避波浪号 `~` / `～` 引发 AniBT 308 -> %7E 重定向死循环
	cleanedKW := strings.NewReplacer("～", " ", "~", " ").Replace(strings.TrimSpace(keyword))
	cleanedKW = strings.Join(strings.Fields(cleanedKW), " ")
	if cleanedKW != "" {
		q := u.Query()
		q.Set("q", cleanedKW)
		u.RawQuery = q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	req.Header.Set("Accept", "application/rss+xml, application/xml;q=0.9, text/xml;q=0.8")
	req.Header.Set("User-Agent", firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"))
	resp, err := a.cli.Do(req)
	if err != nil {
		return SpiderResult{PageSize: a.PageSize()}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return SpiderResult{PageSize: a.PageSize()}, fmt.Errorf("AniBT 返回 HTTP %d", resp.StatusCode)
	}
	items, err := ParseRSSStream(resp.Body, site)
	for i := range items {
		items[i].DownloadVolumeFactor = 0
		items[i].UploadVolumeFactor = 1
		items[i].Freeleech = formatVolumeFactorLabel(0, 1)
	}
	return SpiderResult{Torrents: items, PageSize: a.PageSize()}, err
}

// 17. Unit3D JSON API 适配器 (/api/torrents/filter)
type unit3dJSONAdapter struct{ cli *http.Client }

func (a *unit3dJSONAdapter) Name() string  { return "Unit3d" }
func (a *unit3dJSONAdapter) PageSize() int { return 100 }
func (a *unit3dJSONAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	if strings.TrimSpace(site.Runtime.APIKey) == "" && strings.TrimSpace(site.Runtime.Token) == "" {
		sp := NewHTMLSpider(site, a.cli, nil)
		items, authFailed, err := sp.Search(ctx, keyword, mtype, cat, page)
		return SpiderResult{Torrents: items, AuthFailed: authFailed, PageSize: sp.PageSize()}, err
	}
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL), "/")
	u, _ := url.Parse(base + "/api/torrents/filter")
	q := u.Query()
	q.Set("name", keyword)
	q.Set("page", strconv.Itoa(page+1))
	q.Set("perPage", strconv.Itoa(a.PageSize()))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": "Bearer " + firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// 18. Gazelle JSON API 适配器 (ajax.php?action=browse)
type gazelleJSONAdapter struct{ cli *http.Client }

func (a *gazelleJSONAdapter) Name() string  { return "Gazelle" }
func (a *gazelleJSONAdapter) PageSize() int { return 50 }
func (a *gazelleJSONAdapter) Search(ctx context.Context, site *ResolvedSite, keyword string, mtype domain.MediaType, cat string, page int) (SpiderResult, error) {
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL), "/")
	u, _ := url.Parse(base + "/ajax.php")
	q := u.Query()
	q.Set("action", "browse")
	q.Set("searchstr", keyword)
	q.Set("page", strconv.Itoa(page+1))
	u.RawQuery = q.Encode()
	headers := map[string]string{
		"Authorization": firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token),
		"Cookie":        site.Runtime.Cookie,
		"User-Agent":    firstNonEmpty(site.Runtime.UA, "MoviePilot-Neo-Go/2.0"),
	}
	return executeGenericJSONList(ctx, a.cli, http.MethodGet, u.String(), headers, nil, site, a.PageSize())
}

// executeGenericJSONList 解析各专站常见 JSON 列表信封并映射为标准 domain.TorrentInfo。
func executeGenericJSONList(
	ctx context.Context,
	cli *http.Client,
	method, targetURL string,
	headers map[string]string,
	payload any,
	site *ResolvedSite,
	pageSize int,
) (SpiderResult, error) {
	code, raw, err := doJSONRequest(ctx, cli, method, targetURL, headers, payload)
	if err != nil {
		return SpiderResult{PageSize: pageSize}, err
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return SpiderResult{AuthFailed: true, PageSize: pageSize}, fmt.Errorf("%s 鉴权失败（HTTP %d）", site.Def.Name, code)
	}
	if code >= 400 {
		return SpiderResult{PageSize: pageSize}, fmt.Errorf("%s 返回异常 HTTP %d", site.Def.Name, code)
	}

	rows := extractJSONTorrentArray(raw)
	baseURL := ensureTrailingSlash(firstNonEmpty(site.Runtime.URL, site.Def.URL))
	out := make([]domain.TorrentInfo, 0, len(rows))
	for _, row := range rows {
		// 兼容 Unit3D {id, attributes: {...}} 结构
		if attrs, ok := row["attributes"].(map[string]any); ok {
			merged := make(map[string]any, len(attrs)+1)
			for k, v := range attrs {
				merged[k] = v
			}
			if _, hasID := merged["id"]; !hasID {
				merged["id"] = row["id"]
			}
			row = merged
		}
		title := jsonStr(row, "name", "title", "releaseName", "torrent_name")
		if title == "" {
			continue
		}
		t := baseTorrentMeta(site)
		t.Title = title
		t.Description = jsonStr(row, "small_descr", "subtitle", "description", "smallDescr")
		t.Size = jsonInt64(firstAny(row["size"], row["file_size"], row["length"]))
		if t.Size == 0 {
			t.Size = ParseFileSizeBytes(jsonStr(row, "size_text"))
		}
		t.Seeders = jsonInt(firstAny(row["seeders"], row["seed_count"]))
		t.Peers = jsonInt(firstAny(row["leechers"], row["peers"], row["leech_count"]))
		t.Grabs = jsonInt(firstAny(row["times_completed"], row["grabs"], row["completed"], row["snatched"]))
		t.PubDate = jsonStr(row, "added", "created_at", "pubdate", "createdDate")
		t.IMDBID = jsonStr(row, "imdb_id", "imdbid", "imdb")
		t.InfoHash = strings.ToLower(jsonStr(row, "info_hash", "infoHash", "hash"))
		t.HitAndRun = jsonBool(firstAny(row["hr"], row["hit_and_run"], row["is_hr"]))

		idStr := jsonStr(row, "id", "fid", "torrent_id")
		pageURL := jsonStr(row, "details_link", "page_url", "details")
		if pageURL == "" && idStr != "" {
			pageURL = baseURL + "details.php?id=" + idStr
		}
		t.PageURL = resolveRelURL(baseURL, pageURL)

		dlURL := jsonStr(row, "download_link", "download_url", "enclosure", "magnet")
		if dlURL == "" && idStr != "" {
			dlURL = baseURL + "download.php?id=" + idStr
		}
		t.Enclosure = resolveRelURL(baseURL, dlURL)

		if freeVal, ok := row["freeleech"]; ok && jsonBool(freeVal) {
			t.DownloadVolumeFactor = 0
		}
		if disc := jsonStr(row, "discount", "promotion", "sale_status"); disc != "" {
			dl, ul := parseDiscountFactors(disc)
			t.DownloadVolumeFactor = dl
			t.UploadVolumeFactor = ul
		}
		if rawDL, ok := row["downloadvolumefactor"]; ok {
			t.DownloadVolumeFactor = toFloat64(rawDL, t.DownloadVolumeFactor)
		}
		if rawUL, ok := row["uploadvolumefactor"]; ok {
			t.UploadVolumeFactor = toFloat64(rawUL, t.UploadVolumeFactor)
		}
		t.Freeleech = formatVolumeFactorLabel(t.DownloadVolumeFactor, t.UploadVolumeFactor)
		out = append(out, t)
	}
	return SpiderResult{Torrents: out, PageSize: pageSize}, nil
}

func firstAny(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func extractJSONTorrentArray(raw []byte) []map[string]any {
	var top any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil
	}
	if arr, ok := top.([]any); ok {
		return toMapSlice(arr)
	}
	m, ok := top.(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range []string{"torrents", "torrentList", "items", "list", "results", "data"} {
		if v, exists := m[key]; exists {
			if arr, ok := v.([]any); ok {
				return toMapSlice(arr)
			}
			if sub, ok := v.(map[string]any); ok {
				for _, subKey := range []string{"torrents", "data", "items", "list", "results", "rows"} {
					if sv, ok := sub[subKey]; ok {
						if arr, ok := sv.([]any); ok {
							return toMapSlice(arr)
						}
					}
				}
			}
		}
	}
	if respObj, ok := m["response"].(map[string]any); ok {
		if results, ok := respObj["results"].([]any); ok {
			return toMapSlice(results)
		}
	}
	return nil
}

func toMapSlice(in []any) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, item := range in {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
