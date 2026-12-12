package metadata

import (
	"context"
	"encoding/json"
	"errors"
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

const (
	defaultDoubanRexxarBase    = "https://m.douban.com/rexxar/api/v2"
	defaultDoubanWebBase       = "https://movie.douban.com"
	defaultDoubanUA            = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/126.0 Safari/537.36"
	defaultDoubanReferer       = "https://movie.douban.com/"
	defaultDoubanRexxarReferer = "https://m.douban.com/movie/"
)

var (
	reDoubanSubjectID = regexp.MustCompile(`(?i)(?:douban\.com(?:/[^\s?#]*)?/subject(?:ie)?/|^)(\d+)`)
	reDoubanIMDbID    = regexp.MustCompile(`\b(tt\d{6,10})\b`)
	reJSONLDScript    = regexp.MustCompile(`(?is)<script[^>]*type=["']application/ld\+json["'][^>]*>(.*?)</script>`)
	reHTMLTitle       = regexp.MustCompile(`(?is)<title>(.*?)</title>`)
)

// DoubanConfig 配置豆瓣双通道（移动端 Rexxar/Frodo + Web 兜底）客户端。
type DoubanConfig struct {
	RexxarBaseURL string
	WebBaseURL    string
	Cookie        string
	UserAgent     string
	HTTPClient    *http.Client
}

// DoubanClient 实现豆瓣移动端 Rexxar 主通道 + Web 页面/Suggest 兜底并发补全客户端。
type DoubanClient struct {
	rexxarBase string
	webBase    string
	cookie     string
	ua         string
	mu         sync.RWMutex
	client     *http.Client
}

// NewDoubanClient 构造豆瓣双通道客户端。
func NewDoubanClient(cfg DoubanConfig) *DoubanClient {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &DoubanClient{
		rexxarBase: strings.TrimRight(firstNonEmpty(cfg.RexxarBaseURL, defaultDoubanRexxarBase), "/"),
		webBase:    strings.TrimRight(firstNonEmpty(cfg.WebBaseURL, defaultDoubanWebBase), "/"),
		cookie:     strings.TrimSpace(cfg.Cookie),
		ua:         firstNonEmpty(cfg.UserAgent, defaultDoubanUA),
		client:     hc,
	}
}

// SetHTTPClient 并发安全地热替换豆瓣 HTTP 客户端（用于实时应用代理变更）。
func (c *DoubanClient) SetHTTPClient(hc *http.Client) {
	if c == nil {
		return
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	c.mu.Lock()
	c.client = hc
	c.mu.Unlock()
}

func (c *DoubanClient) httpClientSnapshot() *http.Client {
	c.mu.RLock()
	hc := c.client
	c.mu.RUnlock()
	if hc == nil {
		return &http.Client{Timeout: 15 * time.Second}
	}
	return hc
}

// ExtractDoubanID 从豆瓣链接或纯数字 ID 中提取标准数字 subject ID。
func ExtractDoubanID(raw string) string {
	s := strings.TrimSpace(raw)
	if reDigitsOnly.MatchString(s) {
		return s
	}
	if m := reDoubanSubjectID.FindStringSubmatch(s); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func (c *DoubanClient) doGet(ctx context.Context, targetURL string, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, errors.New("豆瓣请求构造失败")
	}
	req.Header.Set("User-Agent", c.ua)
	if strings.Contains(targetURL, "/rexxar/") {
		req.Header.Set("Referer", defaultDoubanRexxarReferer)
	} else {
		req.Header.Set("Referer", defaultDoubanReferer)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.httpClientSnapshot().Do(req)
	if err != nil {
		return nil, errors.New("豆瓣网络请求失败")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, errors.New("豆瓣读取响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("豆瓣请求失败: HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func (c *DoubanClient) getJSONMap(ctx context.Context, targetURL string) (map[string]any, error) {
	body, err := c.doGet(ctx, targetURL, "application/json")
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return nil, errors.New("豆瓣 JSON 解析失败")
	}
	return m, nil
}

// GetSubject 采用「Rexxar 移动端 API -> Web subject 页面 JSON-LD 兜底」双通道拉取条目详情。
func (c *DoubanClient) GetSubject(ctx context.Context, idOrURL string) (*domain.MediaInfo, error) {
	subjectID := ExtractDoubanID(idOrURL)
	if subjectID == "" {
		return nil, errors.New("无效的豆瓣条目 ID 或链接")
	}

	// 主通道：移动端 Rexxar API
	rexxarURL := fmt.Sprintf("%s/subject/%s", c.rexxarBase, subjectID)
	detail, rexxarErr := c.getJSONMap(ctx, rexxarURL)
	if rexxarErr == nil && strings.TrimSpace(anyToStr(detail["title"])) != "" {
		return parseDoubanRexxarDetail(subjectID, detail), nil
	}

	// 兜底通道：Web 详情页 JSON-LD + IMDb 解析
	webInfo, webErr := c.fetchWebSubjectFallback(ctx, subjectID)
	if webErr == nil && webInfo != nil {
		return webInfo, nil
	}
	if rexxarErr != nil {
		return nil, fmt.Errorf("豆瓣双通道均失败 (rexxar: %v; web: %v)", rexxarErr, webErr)
	}
	return nil, errors.New("豆瓣未返回可用条目详情")
}

func parseDoubanRexxarDetail(subjectID string, detail map[string]any) *domain.MediaInfo {
	title := strings.TrimSpace(anyToStr(detail["title"]))
	origTitle := strings.TrimSpace(anyToStr(detail["original_title"]))
	subtype := strings.ToLower(strings.TrimSpace(firstNonEmpty(anyToStr(detail["subtype"]), anyToStr(detail["type"]))))
	mt := domain.MediaTypeTV
	if subtype == "movie" {
		mt = domain.MediaTypeMovie
	}

	enTitle := ""
	if isASCII(origTitle) {
		enTitle = origTitle
	} else {
		for _, aka := range anyToStrSlice(detail["aka"]) {
			if isASCII(aka) {
				enTitle = aka
				break
			}
		}
	}

	var voteAvg float64
	var voteCount int
	if ratingMap, ok := detail["rating"].(map[string]any); ok {
		switch v := ratingMap["value"].(type) {
		case float64:
			voteAvg = v
		case json.Number:
			voteAvg, _ = v.Float64()
		}
		voteCount = anyToInt(ratingMap["count"])
	}

	epCount := anyToInt(detail["episodes_count"])
	if epCount <= 0 {
		epCount = anyToInt(detail["episode_count"])
	}

	runtimeMin := parseDoubanRuntimeMinutes(anyToStrSlice(detail["durations"]))
	countries := anyToStrSlice(detail["countries"])
	languages := anyToStrSlice(detail["languages"])
	origLang := inferDoubanLangCode(languages)
	actors := parseDoubanPersonList(detail["actors"], "主演")
	directors := parseDoubanPersonList(detail["directors"], "导演")

	imdbID := ""
	if rawIMDb := strings.TrimSpace(anyToStr(detail["imdb"])); rawIMDb != "" {
		if m := reDoubanIMDbID.FindStringSubmatch(rawIMDb); len(m) >= 2 {
			imdbID = m[1]
		}
	}

	pubDates := anyToStrSlice(detail["pubdate"])
	relDate := ""
	if len(pubDates) > 0 {
		relDate = strings.Split(pubDates[0], "(")[0]
	}

	extra := map[string]any{
		"countries": countries,
		"languages": languages,
		"aka":       anyToStrSlice(detail["aka"]),
	}
	if len(actors) > 0 {
		extra["actors"] = actors
	}
	if len(directors) > 0 {
		extra["directors_info"] = directors
		dirNames := make([]string, 0, len(directors))
		for _, d := range directors {
			if n, _ := d["name"].(string); n != "" {
				dirNames = append(dirNames, n)
			}
		}
		if len(dirNames) > 0 {
			extra["directors"] = dirNames
		}
	}
	if voteAvg > 0 {
		extra["douban_rating"] = voteAvg
	}

	return &domain.MediaInfo{
		Source:           SourceDouban,
		Type:             mt,
		Title:            title,
		EnTitle:          enTitle,
		OriginalTitle:    origTitle,
		OriginalLanguage: origLang,
		OriginCountry:    countries,
		Year:             firstNonEmpty(extractYearStr(anyToStr(detail["year"])), extractYearStr(relDate)),
		DoubanID:         subjectID,
		IMDBID:           imdbID,
		Overview:         strings.TrimSpace(anyToStr(detail["intro"])),
		PosterPath:       extractDoubanPoster(detail),
		VoteAverage:      voteAvg,
		VoteCount:        voteCount,
		Runtime:          runtimeMin,
		NumberOfEpisodes: epCount,
		Genres:           anyToStrSlice(detail["genres"]),
		ReleaseDate:      strings.TrimSpace(relDate),
		Extra:            extra,
	}
}

func (c *DoubanClient) fetchWebSubjectFallback(ctx context.Context, subjectID string) (*domain.MediaInfo, error) {
	webURL := fmt.Sprintf("%s/subject/%s/", c.webBase, subjectID)
	rawHTML, err := c.doGet(ctx, webURL, "text/html")
	if err != nil {
		return nil, err
	}
	htmlStr := string(rawHTML)

	imdbID := ""
	if m := reDoubanIMDbID.FindStringSubmatch(htmlStr); len(m) >= 2 {
		imdbID = m[1]
	}

	if m := reJSONLDScript.FindStringSubmatch(htmlStr); len(m) >= 2 {
		var ld struct {
			Type            string   `json:"@type"`
			Name            string   `json:"name"`
			Image           string   `json:"image"`
			DatePublished   string   `json:"datePublished"`
			Description     string   `json:"description"`
			Genre           []string `json:"genre"`
			AggregateRating struct {
				RatingValue any `json:"ratingValue"`
			} `json:"aggregateRating"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(m[1])), &ld) == nil && strings.TrimSpace(ld.Name) != "" {
			mt := domain.MediaTypeTV
			if strings.EqualFold(ld.Type, "Movie") {
				mt = domain.MediaTypeMovie
			}
			ratingVal, _ := strconv.ParseFloat(strings.TrimSpace(anyToStr(ld.AggregateRating.RatingValue)), 64)
			return &domain.MediaInfo{
				Source:      SourceDouban,
				Type:        mt,
				Title:       strings.TrimSpace(ld.Name),
				Year:        extractYearStr(ld.DatePublished),
				DoubanID:    subjectID,
				IMDBID:      imdbID,
				Overview:    strings.TrimSpace(ld.Description),
				PosterPath:  strings.TrimSpace(ld.Image),
				VoteAverage: ratingVal,
				Genres:      dedupeStrings(ld.Genre),
				ReleaseDate: strings.TrimSpace(ld.DatePublished),
			}, nil
		}
	}

	if m := reHTMLTitle.FindStringSubmatch(htmlStr); len(m) >= 2 {
		title := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(m[1]), "(豆瓣)"))
		if title != "" {
			return &domain.MediaInfo{
				Source:   SourceDouban,
				Type:     domain.MediaTypeUnknown,
				Title:    title,
				DoubanID: subjectID,
				IMDBID:   imdbID,
			}, nil
		}
	}
	return nil, errors.New("Web 兜底页未提取到有效豆瓣条目")
}

type doubanSearchCandidate struct {
	id            string
	title         string
	originalTitle string
	year          string
	poster        string
	mediaType     domain.MediaType
	rating        float64
	subtitle      string
}

// Search 双通道搜索豆瓣（Rexxar 搜索失败自动回退 Web subject_suggest），并并发补全前 N 条详情。
func (c *DoubanClient) Search(ctx context.Context, keyword string, limit int) ([]DiscoverItem, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}

	candidates, err := c.searchRexxar(ctx, kw, limit)
	if err != nil {
		candidates, err = c.searchWebSuggest(ctx, kw, limit)
		if err != nil {
			return nil, err
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	// 并发补全详情（最大 4 路并发）
	enriched := make([]*domain.MediaInfo, len(candidates))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, cand := range candidates {
		wg.Add(1)
		go func(idx int, subjectID string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if info, derr := c.GetSubject(ctx, subjectID); derr == nil && info != nil {
				enriched[idx] = info
			}
		}(i, cand.id)
	}
	wg.Wait()

	out := make([]DiscoverItem, 0, len(candidates))
	for i, cand := range candidates {
		info := enriched[i]
		item := DiscoverItem{
			Source:        SourceDouban,
			Category:      "search",
			Type:          cand.mediaType,
			Title:         cand.title,
			OriginalTitle: cand.originalTitle,
			Year:          cand.year,
			DoubanID:      cand.id,
			PosterPath:    cand.poster,
			Overview:      cand.subtitle,
			VoteAverage:   cand.rating,
		}
		if info != nil {
			item.Title = firstNonEmpty(info.Title, item.Title)
			item.OriginalTitle = firstNonEmpty(info.OriginalTitle, item.OriginalTitle)
			item.EnTitle = firstNonEmpty(info.EnTitle, item.EnTitle)
			item.Year = firstNonEmpty(info.Year, item.Year)
			item.IMDBID = firstNonEmpty(info.IMDBID, item.IMDBID)
			item.PosterPath = firstNonEmpty(info.PosterPath, item.PosterPath)
			item.Overview = firstNonEmpty(info.Overview, item.Overview)
			if info.VoteAverage > 0 {
				item.VoteAverage = info.VoteAverage
			}
			if info.Type != "" && info.Type != domain.MediaTypeUnknown {
				item.Type = info.Type
			}
			item.Genres = info.Genres
			item.ReleaseDate = info.ReleaseDate
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *DoubanClient) searchRexxar(ctx context.Context, keyword string, limit int) ([]doubanSearchCandidate, error) {
	u, err := url.Parse(c.rexxarBase + "/search")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", keyword)
	q.Set("type", "movie")
	u.RawQuery = q.Encode()

	payload, err := c.getJSONMap(ctx, u.String())
	if err != nil {
		return nil, err
	}
	subjectsMap, _ := payload["subjects"].(map[string]any)
	rawItems, _ := subjectsMap["items"].([]any)
	out := make([]doubanSearchCandidate, 0, min(limit, len(rawItems)))
	for _, raw := range rawItems {
		itemMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		target, _ := itemMap["target"].(map[string]any)
		if target == nil {
			continue
		}
		sid := strings.TrimSpace(firstNonEmpty(anyToStr(target["id"]), anyToStr(itemMap["target_id"])))
		if !reDigitsOnly.MatchString(sid) {
			continue
		}
		mt := domain.MediaTypeTV
		if strings.EqualFold(anyToStr(itemMap["target_type"]), "movie") {
			mt = domain.MediaTypeMovie
		}
		var rating float64
		if rm, ok := target["rating"].(map[string]any); ok {
			if v, ok := rm["value"].(float64); ok {
				rating = v
			}
		}
		out = append(out, doubanSearchCandidate{
			id:            sid,
			title:         strings.TrimSpace(anyToStr(target["title"])),
			originalTitle: strings.TrimSpace(anyToStr(target["original_title"])),
			year:          extractYearStr(anyToStr(target["year"])),
			poster:        extractDoubanPoster(target),
			mediaType:     mt,
			rating:        rating,
			subtitle:      strings.TrimSpace(anyToStr(target["card_subtitle"])),
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (c *DoubanClient) searchWebSuggest(ctx context.Context, keyword string, limit int) ([]doubanSearchCandidate, error) {
	u, err := url.Parse(c.webBase + "/j/subject_suggest")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", keyword)
	u.RawQuery = q.Encode()

	body, err := c.doGet(ctx, u.String(), "application/json")
	if err != nil {
		return nil, err
	}
	var items []map[string]any
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, errors.New("豆瓣 Web suggest 返回数据解析失败")
	}
	out := make([]doubanSearchCandidate, 0, min(limit, len(items)))
	for _, it := range items {
		sid := strings.TrimSpace(anyToStr(it["id"]))
		if !reDigitsOnly.MatchString(sid) {
			continue
		}
		mt := domain.MediaTypeTV
		if strings.EqualFold(anyToStr(it["type"]), "movie") {
			mt = domain.MediaTypeMovie
		}
		out = append(out, doubanSearchCandidate{
			id:            sid,
			title:         strings.TrimSpace(anyToStr(it["title"])),
			originalTitle: strings.TrimSpace(anyToStr(it["sub_title"])),
			year:          extractYearStr(anyToStr(it["year"])),
			poster:        strings.TrimSpace(anyToStr(it["img"])),
			mediaType:     mt,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// GetChart 拉取豆瓣榜单（完整支持 movie_showing / movie_hot / tv_hot / tv_animation /
// tv_chinese_best_weekly / tv_global_best_weekly / movie_top250 / movie_latest / tv_latest 等合集），
// Rexxar 失败时自动回退 Web j/search_subjects。
func (c *DoubanClient) GetChart(ctx context.Context, chartType string, start, count int) ([]DiscoverItem, error) {
	if count <= 0 {
		count = 20
	}
	if start < 0 {
		start = 0
	}
	collectionID := ""
	defaultType := domain.MediaTypeMovie
	webType := "movie"
	webTag := "热门"
	isAnimationChart := false
	switch strings.ToLower(strings.TrimSpace(chartType)) {
	case "showing", "movie_showing":
		collectionID = "movie_showing"
		webTag = "热映"
	case "movie_hot", "hot_movie", "popular_movie", "movie_hot_gaia":
		collectionID = "movie_hot_gaia"
		webTag = "热门"
	case "movie_soon":
		collectionID = "movie_soon"
		webTag = "最新"
	case "tv_hot", "hot_tv", "popular_tv":
		collectionID = "tv_hot"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "热门"
	case "tv_animation", "animation", "anime", "douban_tv_animation":
		collectionID = "tv_animation"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "日本动画"
		isAnimationChart = true
	case "tv_chinese_best_weekly", "tv_weekly_chinese", "weekly_chinese":
		collectionID = "tv_chinese_best_weekly"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "国产剧"
	case "tv_global_best_weekly", "tv_weekly_global", "weekly_global":
		collectionID = "tv_global_best_weekly"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "美剧"
	case "tv_domestic":
		collectionID = "tv_domestic"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "国产剧"
	case "tv_american":
		collectionID = "tv_american"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "美剧"
	case "tv_japanese":
		collectionID = "tv_japanese"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "日剧"
	case "tv_korean":
		collectionID = "tv_korean"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "韩剧"
	case "tv_variety_show", "show_hot":
		collectionID = "tv_variety_show"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "综艺"
	case "top250", "movie_top250", "top_rated":
		collectionID = "movie_top250"
		webTag = "豆瓣高分"
	case "movie_latest", "latest_movie":
		collectionID = "movie_latest"
		webTag = "最新"
	case "tv_latest", "latest_tv":
		collectionID = "tv_domestic"
		defaultType = domain.MediaTypeTV
		webType = "tv"
		webTag = "最新"
	default:
		collectionID = "movie_hot_gaia"
	}

	// 主通道：移动端 Rexxar subject_collection
	rexxarURL := fmt.Sprintf("%s/subject_collection/%s/items?start=%d&count=%d", c.rexxarBase, collectionID, start, count)
	if payload, err := c.getJSONMap(ctx, rexxarURL); err == nil {
		rawItems, _ := payload["subject_collection_items"].([]any)
		out := make([]DiscoverItem, 0, len(rawItems))
		for idx, raw := range rawItems {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			sid := strings.TrimSpace(anyToStr(m["id"]))
			if sid == "" {
				continue
			}
			mt := defaultType
			if t := strings.ToLower(anyToStr(m["type"])); t == "movie" {
				mt = domain.MediaTypeMovie
			} else if t == "tv" {
				mt = domain.MediaTypeTV
			}
			var voteAvg float64
			var voteCount int
			if rm, ok := m["rating"].(map[string]any); ok {
				if v, ok := rm["value"].(float64); ok {
					voteAvg = v
				}
				voteCount = anyToInt(rm["count"])
			}
			cardSub := strings.TrimSpace(anyToStr(m["card_subtitle"]))
			genres := parseDoubanCardSubtitleGenres(cardSub)
			if isAnimationChart {
				hasAnimeGenre := false
				for _, g := range genres {
					if g == "动画" || g == "动漫" {
						hasAnimeGenre = true
						break
					}
				}
				if !hasAnimeGenre {
					genres = append([]string{"动画"}, genres...)
				}
			}
			out = append(out, DiscoverItem{
				Source:        SourceDouban,
				Category:      chartType,
				Type:          mt,
				Title:         strings.TrimSpace(anyToStr(m["title"])),
				OriginalTitle: strings.TrimSpace(anyToStr(m["original_title"])),
				Year:          firstNonEmpty(extractYearStr(anyToStr(m["year"])), extractYearStr(cardSub)),
				DoubanID:      sid,
				PosterPath:    extractDoubanPoster(m),
				Overview:      cardSub,
				VoteAverage:   voteAvg,
				VoteCount:     voteCount,
				Genres:        genres,
				Rank:          start + idx + 1,
			})
		}
		if len(out) > 0 {
			return out, nil
		}
	}

	// 兜底通道：Web /j/search_subjects
	u, err := url.Parse(c.webBase + "/j/search_subjects")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("type", webType)
	q.Set("tag", webTag)
	q.Set("page_limit", strconv.Itoa(count))
	q.Set("page_start", strconv.Itoa(start))
	u.RawQuery = q.Encode()

	payload, err := c.getJSONMap(ctx, u.String())
	if err != nil {
		return nil, err
	}
	subjects, _ := payload["subjects"].([]any)
	out := make([]DiscoverItem, 0, len(subjects))
	for idx, raw := range subjects {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rating, _ := strconv.ParseFloat(strings.TrimSpace(anyToStr(m["rate"])), 64)
		out = append(out, DiscoverItem{
			Source:      SourceDouban,
			Category:    chartType,
			Type:        defaultType,
			Title:       strings.TrimSpace(anyToStr(m["title"])),
			DoubanID:    strings.TrimSpace(anyToStr(m["id"])),
			PosterPath:  strings.TrimSpace(anyToStr(m["cover"])),
			VoteAverage: rating,
			Rank:        start + idx + 1,
		})
	}
	return out, nil
}

// Discover 对接豆瓣 6 维探索筛选接口（rexxar/api/v2/{movie|tv}/recommend），支持排序、风格/地区/年代标签及翻页；
// 自动剔除 type=="chart" 的推广榜单卡片，失败时安全回退 GetChart。
func (c *DoubanClient) Discover(ctx context.Context, mediaType domain.MediaType, sortBy, tags string, start, count int) ([]DiscoverItem, error) {
	if count <= 0 {
		count = 20
	}
	if start < 0 {
		start = 0
	}
	kind := "movie"
	defaultType := domain.MediaTypeMovie
	fallbackChart := "movie_hot"
	if mediaType == domain.MediaTypeTV {
		kind = "tv"
		defaultType = domain.MediaTypeTV
		fallbackChart = "tv_hot"
	}
	sortVal := strings.TrimSpace(sortBy)
	if sortVal == "" {
		sortVal = "U"
	}

	u, err := url.Parse(fmt.Sprintf("%s/%s/recommend", c.rexxarBase, kind))
	if err != nil {
		return c.GetChart(ctx, fallbackChart, start, count)
	}
	q := u.Query()
	q.Set("refresh", "0")
	q.Set("start", strconv.Itoa(start))
	q.Set("count", strconv.Itoa(count+4)) // 多拉几条抵消 chart 推广卡片被过滤的损耗
	q.Set("selected_categories", "{}")
	q.Set("uncollect", "false")
	q.Set("tags", strings.TrimSpace(tags))
	q.Set("sort", sortVal)
	u.RawQuery = q.Encode()

	payload, err := c.getJSONMap(ctx, u.String())
	if err == nil {
		rawItems, _ := payload["items"].([]any)
		out := make([]DiscoverItem, 0, count)
		for idx, raw := range rawItems {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			itemType := strings.ToLower(strings.TrimSpace(anyToStr(m["type"])))
			if itemType == "chart" || itemType == "playlist" || itemType == "doulist" {
				continue
			}
			sid := strings.TrimSpace(anyToStr(m["id"]))
			if !reDigitsOnly.MatchString(sid) {
				continue
			}
			mt := defaultType
			if itemType == "movie" {
				mt = domain.MediaTypeMovie
			} else if itemType == "tv" {
				mt = domain.MediaTypeTV
			}
			var voteAvg float64
			var voteCount int
			if rm, ok := m["rating"].(map[string]any); ok {
				if v, ok := rm["value"].(float64); ok {
					voteAvg = v
				}
				voteCount = anyToInt(rm["count"])
			}
			cardSub := strings.TrimSpace(anyToStr(m["card_subtitle"]))
			out = append(out, DiscoverItem{
				Source:        SourceDouban,
				Category:      "discover",
				Type:          mt,
				Title:         strings.TrimSpace(anyToStr(m["title"])),
				OriginalTitle: strings.TrimSpace(anyToStr(m["original_title"])),
				Year:          firstNonEmpty(extractYearStr(anyToStr(m["year"])), extractYearStr(cardSub)),
				DoubanID:      sid,
				PosterPath:    extractDoubanPoster(m),
				Overview:      cardSub,
				VoteAverage:   voteAvg,
				VoteCount:     voteCount,
				Genres:        parseDoubanCardSubtitleGenres(cardSub),
				Rank:          start + idx + 1,
			})
			if len(out) >= count {
				break
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return c.GetChart(ctx, fallbackChart, start, count)
}

func parseDoubanCardSubtitleGenres(cardSubtitle string) []string {
	// 典型格式："2026 / 美国 / 科幻 惊悚 恐怖 / 导演 / 主演"
	parts := strings.Split(strings.TrimSpace(cardSubtitle), "/")
	if len(parts) < 3 {
		return nil
	}
	rawGenres := strings.Fields(strings.TrimSpace(parts[2]))
	out := make([]string, 0, len(rawGenres))
	for _, g := range rawGenres {
		g = strings.TrimSpace(g)
		if g == "" || len([]rune(g)) > 8 {
			continue
		}
		out = append(out, g)
	}
	return dedupeStrings(out)
}

func parseDoubanRuntimeMinutes(durations []string) int {
	reNum := regexp.MustCompile(`\d+`)
	for _, d := range durations {
		if m := reNum.FindString(d); m != "" {
			if n, err := strconv.Atoi(m); err == nil && n > 0 && n < 1000 {
				return n
			}
		}
	}
	return 0
}

func inferDoubanLangCode(langs []string) string {
	for _, l := range langs {
		s := strings.TrimSpace(l)
		switch {
		case strings.Contains(s, "汉语") || strings.Contains(s, "普通话") || strings.Contains(s, "中文") || strings.Contains(s, "粤语"):
			return "zh"
		case strings.Contains(s, "英语") || strings.EqualFold(s, "english"):
			return "en"
		case strings.Contains(s, "日语") || strings.EqualFold(s, "japanese"):
			return "ja"
		case strings.Contains(s, "韩语") || strings.EqualFold(s, "korean"):
			return "ko"
		case strings.Contains(s, "法语"):
			return "fr"
		case strings.Contains(s, "德语"):
			return "de"
		case strings.Contains(s, "西班牙语"):
			return "es"
		}
	}
	return ""
}

func parseDoubanPersonList(raw any, defaultRole string) []map[string]any {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, min(len(arr), 20))
	for _, entry := range arr {
		if len(out) >= 20 {
			break
		}
		switch v := entry.(type) {
		case string:
			name := strings.TrimSpace(v)
			if name != "" {
				out = append(out, map[string]any{
					"name":      name,
					"character": defaultRole,
					"job":       defaultRole,
					"source":    SourceDouban,
				})
			}
		case map[string]any:
			name := strings.TrimSpace(anyToStr(v["name"]))
			if name == "" {
				continue
			}
			item := map[string]any{
				"name":      name,
				"character": defaultRole,
				"job":       defaultRole,
				"source":    SourceDouban,
			}
			if id := strings.TrimSpace(anyToStr(v["id"])); id != "" {
				item["id"] = id
			}
			if orig := strings.TrimSpace(anyToStr(v["latin_name"])); orig != "" {
				item["original_name"] = orig
			}
			if av, ok := v["avatar"].(map[string]any); ok {
				if img := firstNonEmpty(anyToStr(av["large"]), anyToStr(av["normal"])); img != "" {
					item["profile_path"] = img
				}
			}
			out = append(out, item)
		}
	}
	return out
}

func extractDoubanPoster(detail map[string]any) string {
	if c := strings.TrimSpace(anyToStr(detail["cover_url"])); c != "" {
		return c
	}
	if pic, ok := detail["pic"].(map[string]any); ok {
		if c := firstNonEmpty(anyToStr(pic["large"]), anyToStr(pic["normal"])); c != "" {
			return c
		}
	}
	if cover, ok := detail["cover"].(map[string]any); ok {
		if c := strings.TrimSpace(anyToStr(cover["url"])); c != "" {
			return c
		}
	}
	return ""
}
