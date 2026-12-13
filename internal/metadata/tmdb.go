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
	defaultTMDBBaseURL      = "https://api.themoviedb.org/3"
	defaultTMDBImageBaseURL = "https://image.tmdb.org/t/p/w500"
	defaultTMDBBackdropBase = "https://image.tmdb.org/t/p/original"

	tmdbDetailCacheTTL   = 6 * time.Hour
	tmdbCalendarCacheTTL = 3 * time.Hour
	tmdbDetailCacheMax   = 2048
	tmdbCalendarCacheMax = 4096
)

var reTMDBV3HexKey = regexp.MustCompile(`(?i)^[0-9a-f]{32}$`)

// TMDBConfig 配置 TMDB 客户端（自动识别 v3 32 位 hex api_key 与 v4 Bearer Token）。
type TMDBConfig struct {
	APIKeyOrToken   string
	BaseURL         string
	ImageBaseURL    string
	BackdropBaseURL string
	Language        string
	HTTPClient      *http.Client
}

// TMDBEpisodeGroup 描述 TMDB 剧集分组（例如按播出顺序/DVD/分篇分组）。
type TMDBEpisodeGroup struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	EpisodeCount int    `json:"episode_count"`
	GroupCount   int    `json:"group_count"`
	Type         int    `json:"type"`
}

// TMDBImageAsset 描述海报/背景图/Logo 图片资产。
type TMDBImageAsset struct {
	FilePath    string  `json:"file_path"`
	FullURL     string  `json:"full_url"`
	Language    string  `json:"iso_639_1,omitempty"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	VoteAverage float64 `json:"vote_average,omitempty"`
}

// TMDBActor 描述结构化演职员信息（含头像、角色与人物 ID，供媒体详情页跳转人物页）。
type TMDBActor struct {
	ID                 int    `json:"id"`
	Name               string `json:"name"`
	OriginalName       string `json:"original_name,omitempty"`
	Character          string `json:"character,omitempty"`
	Job                string `json:"job,omitempty"`
	Department         string `json:"known_for_department,omitempty"`
	ProfilePath        string `json:"profile_path,omitempty"`
	Gender             int    `json:"gender,omitempty"`
	Order              int    `json:"order,omitempty"`
}

// TMDBPersonDetail 描述 TMDB 演职员人物档案详情。
type TMDBPersonDetail struct {
	ID                 int      `json:"id"`
	Name               string   `json:"name"`
	AlsoKnownAs        []string `json:"also_known_as,omitempty"`
	Biography          string   `json:"biography,omitempty"`
	Birthday           string   `json:"birthday,omitempty"`
	Deathday           string   `json:"deathday,omitempty"`
	PlaceOfBirth       string   `json:"place_of_birth,omitempty"`
	KnownForDepartment string   `json:"known_for_department,omitempty"`
	ProfilePath        string   `json:"profile_path,omitempty"`
	Popularity         float64  `json:"popularity,omitempty"`
	Gender             int      `json:"gender,omitempty"`
	IMDbID             string   `json:"imdb_id,omitempty"`
	Homepage           string   `json:"homepage,omitempty"`
	Source             string   `json:"source"`
}

// TMDBDetailResult 聚合 7 路并发抓取后的完整 TMDB 条目结果。
type TMDBDetailResult struct {
	Media           domain.MediaInfo   `json:"media"`
	Directors       []string           `json:"directors,omitempty"`
	DirectorsInfo   []TMDBActor        `json:"directors_info,omitempty"`
	Writers         []string           `json:"writers,omitempty"`
	Cast            []string           `json:"cast,omitempty"`
	Actors          []TMDBActor        `json:"actors,omitempty"`
	Recommendations []DiscoverItem     `json:"recommendations,omitempty"`
	Certification   string             `json:"certification,omitempty"`
	Posters         []TMDBImageAsset   `json:"posters,omitempty"`
	Backdrops       []TMDBImageAsset   `json:"backdrops,omitempty"`
	EpisodeGroups   []TMDBEpisodeGroup `json:"episode_groups,omitempty"`
	Calendar        []EpisodeAirInfo   `json:"calendar,omitempty"`
	PartialErrors   map[string]string  `json:"partial_errors,omitempty"`
}

// TMDBClient 实现 TMDB v3/v4 自动识别、6 路并发刮削与有界 LRU+singleflight 缓存客户端。
type TMDBClient struct {
	mu              sync.RWMutex
	token           string
	isV3            bool
	baseURL         string
	imageBaseURL    string
	backdropBaseURL string
	language        string
	client          *http.Client

	detailCache    *ttlLRUCache[*TMDBDetailResult]
	calendarCache  *ttlLRUCache[*SeasonAirCalendar]
	epGroupCache   *ttlLRUCache[[]EpisodeAirInfo]
	altTitlesCache *ttlLRUCache[[]string]
	detailSF       *singleflightGroup[*TMDBDetailResult]
	calendarSF     *singleflightGroup[*SeasonAirCalendar]
	epGroupSF      *singleflightGroup[[]EpisodeAirInfo]
	altTitlesSF    *singleflightGroup[[]string]
	findSF         *singleflightGroup[*DiscoverItem]
}

// IsTMDBV3APIKey 判断凭证是否为 32 位十六进制 TMDB v3 API Key（非 v3 则按 v4 Bearer Token 处理）。
func IsTMDBV3APIKey(token string) bool {
	return reTMDBV3HexKey.MatchString(strings.TrimSpace(token))
}

// NewTMDBClient 构造 TMDB 客户端。
func NewTMDBClient(cfg TMDBConfig) *TMDBClient {
	tok := strings.TrimSpace(cfg.APIKeyOrToken)
	base := strings.TrimRight(firstNonEmpty(cfg.BaseURL, defaultTMDBBaseURL), "/")
	imgBase := strings.TrimRight(firstNonEmpty(cfg.ImageBaseURL, defaultTMDBImageBaseURL), "/")
	bgBase := strings.TrimRight(firstNonEmpty(cfg.BackdropBaseURL, defaultTMDBBackdropBase), "/")
	lang := firstNonEmpty(cfg.Language, "zh-CN")
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	return &TMDBClient{
		token:           tok,
		isV3:            IsTMDBV3APIKey(tok),
		baseURL:         base,
		imageBaseURL:    imgBase,
		backdropBaseURL: bgBase,
		language:        lang,
		client:          hc,
		detailCache:     newTTLLRUCache[*TMDBDetailResult](tmdbDetailCacheMax),
		calendarCache:   newTTLLRUCache[*SeasonAirCalendar](tmdbCalendarCacheMax),
		epGroupCache:    newTTLLRUCache[[]EpisodeAirInfo](1024),
		altTitlesCache:  newTTLLRUCache[[]string](tmdbDetailCacheMax),
		detailSF:        newSingleflightGroup[*TMDBDetailResult](),
		calendarSF:      newSingleflightGroup[*SeasonAirCalendar](),
		epGroupSF:       newSingleflightGroup[[]EpisodeAirInfo](),
		altTitlesSF:     newSingleflightGroup[[]string](),
		findSF:          newSingleflightGroup[*DiscoverItem](),
	}
}

// ClearCache 清空 TMDB 客户端详情、分集日历与别名缓存。
func (c *TMDBClient) ClearCache() {
	if c == nil {
		return
	}
	c.detailCache.clear()
	c.calendarCache.clear()
	c.epGroupCache.clear()
	c.altTitlesCache.clear()
}

func (c *TMDBClient) languageSnapshot() string {
	if c == nil {
		return "zh-CN"
	}
	c.mu.RLock()
	lang := c.language
	c.mu.RUnlock()
	if strings.TrimSpace(lang) == "" {
		return "zh-CN"
	}
	return lang
}

// IsConfigured 返回 TMDB 凭证是否已配置。
func (c *TMDBClient) IsConfigured() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token != ""
}

// UsesV3Auth 返回是否使用 v3 api_key 鉴权模式（false 表示 v4 Bearer Token）。
func (c *TMDBClient) UsesV3Auth() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isV3
}

// SetAPIKey 并发安全地热更新 TMDB v3 API Key 或 v4 Bearer Token（免重启即刻生效）。
func (c *TMDBClient) SetAPIKey(apiKeyOrToken string) {
	if c == nil {
		return
	}
	tok := strings.TrimSpace(apiKeyOrToken)
	c.mu.Lock()
	c.token = tok
	c.isV3 = IsTMDBV3APIKey(tok)
	c.mu.Unlock()
	c.ClearCache()
}

// SetHTTPClient 并发安全地热替换 TMDB HTTP 客户端（用于实时应用代理变更）。
func (c *TMDBClient) SetHTTPClient(hc *http.Client) {
	if c == nil {
		return
	}
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	c.mu.Lock()
	c.client = hc
	c.mu.Unlock()
}

// SetDomains 并发安全地热更新 TMDB API 域名与图片 CDN 基址（免重启即刻生效）。
func (c *TMDBClient) SetDomains(apiBaseURL, imageBaseURL, backdropBaseURL string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if strings.TrimSpace(apiBaseURL) != "" {
		c.baseURL = strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	} else {
		c.baseURL = defaultTMDBBaseURL
	}
	if strings.TrimSpace(imageBaseURL) != "" {
		c.imageBaseURL = strings.TrimRight(strings.TrimSpace(imageBaseURL), "/")
	} else {
		c.imageBaseURL = defaultTMDBImageBaseURL
	}
	if strings.TrimSpace(backdropBaseURL) != "" {
		c.backdropBaseURL = strings.TrimRight(strings.TrimSpace(backdropBaseURL), "/")
	} else {
		c.backdropBaseURL = defaultTMDBBackdropBase
	}
	c.mu.Unlock()
	c.ClearCache()
}

func (c *TMDBClient) credentialsSnapshot() (token string, isV3 bool, baseURL string, hc *http.Client) {
	c.mu.RLock()
	token = c.token
	isV3 = c.isV3
	baseURL = c.baseURL
	hc = c.client
	c.mu.RUnlock()
	if baseURL == "" {
		baseURL = defaultTMDBBaseURL
	}
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	return token, isV3, baseURL, hc
}

func (c *TMDBClient) imageBaseSnapshot() (imgBase, bgBase string) {
	c.mu.RLock()
	imgBase = c.imageBaseURL
	bgBase = c.backdropBaseURL
	c.mu.RUnlock()
	if imgBase == "" {
		imgBase = defaultTMDBImageBaseURL
	}
	if bgBase == "" {
		bgBase = defaultTMDBBackdropBase
	}
	return imgBase, bgBase
}

func safeTMDBNetErrReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ": timeout"
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ": timeout"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ": eof"
	}
	return ""
}

func (c *TMDBClient) getJSON(ctx context.Context, reqPath string, params map[string]string, dest any) error {
	tok, isV3, baseURL, hc := c.credentialsSnapshot()
	if tok == "" {
		return errors.New("TMDB API 凭证未配置")
	}
	fullURL := baseURL + "/" + strings.TrimLeft(reqPath, "/")
	u, err := url.Parse(fullURL)
	if err != nil {
		return errors.New("TMDB 请求地址无效")
	}
	q := u.Query()
	for k, v := range params {
		if strings.TrimSpace(v) != "" {
			q.Set(k, v)
		}
	}
	if isV3 {
		q.Set("api_key", tok)
	}
	u.RawQuery = q.Encode()
	reqURL := u.String()

	const retryBackoff = 300 * time.Millisecond
	doOnce := func() (bool, error) {
		if ctx.Err() != nil {
			return false, fmt.Errorf("TMDB 请求已取消或超时: %s (%v)", reqPath, ctx.Err())
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if reqErr != nil {
			return false, errors.New("TMDB 请求构造失败")
		}
		req.Header.Set("Accept", "application/json")
		if !isV3 {
			req.Header.Set("Authorization", "Bearer "+tok)
		}

		resp, doErr := hc.Do(req)
		if doErr != nil {
			// 严禁直接返回 *url.Error，防止 ?api_key= 泄露
			return ctx.Err() == nil, fmt.Errorf("TMDB 请求失败: %s%s", reqPath, safeTMDBNetErrReason(doErr))
		}
		defer resp.Body.Close()

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if readErr != nil {
			return ctx.Err() == nil, fmt.Errorf("TMDB 读取响应失败: %s%s", reqPath, safeTMDBNetErrReason(readErr))
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			// 4xx 与单测依赖的 500 不重试；502/503/504 网关临时故障可重试 1 次
			canRetry := ctx.Err() == nil && (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout)
			return canRetry, fmt.Errorf("TMDB HTTP %d (%s)", resp.StatusCode, reqPath)
		}
		if unmarshalErr := json.Unmarshal(body, dest); unmarshalErr != nil {
			return false, fmt.Errorf("TMDB JSON 解析失败 (%s)", reqPath)
		}
		return false, nil
	}

	retryable, err := doOnce()
	if err == nil || !retryable || ctx.Err() != nil {
		return err
	}
	timer := time.NewTimer(retryBackoff)
	select {
	case <-timer.C:
	case <-ctx.Done():
		timer.Stop()
		return err
	}
	_, retryErr := doOnce()
	return retryErr
}

func (c *TMDBClient) fullImageURL(base, p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return base + trimmed
}

func (c *TMDBClient) fullPosterURL(p string) string {
	imgBase, _ := c.imageBaseSnapshot()
	return c.fullImageURL(imgBase, p)
}

func (c *TMDBClient) fullBackdropURL(p string) string {
	_, bgBase := c.imageBaseSnapshot()
	return c.fullImageURL(bgBase, p)
}

func tmdbKind(mt domain.MediaType) string {
	if mt == domain.MediaTypeMovie {
		return "movie"
	}
	return "tv"
}

func fromTMDBKind(kind string) domain.MediaType {
	if strings.EqualFold(kind, "movie") {
		return domain.MediaTypeMovie
	}
	return domain.MediaTypeTV
}

type tmdbTranslationsPayload struct {
	Translations []struct {
		ISO3166_1 string `json:"iso_3166_1"`
		ISO639_1  string `json:"iso_639_1"`
		Data      struct {
			Title string `json:"title"`
			Name  string `json:"name"`
		} `json:"data"`
	} `json:"translations"`
}

type tmdbDetailPayload struct {
	ID                  int      `json:"id"`
	Title               string   `json:"title"`
	Name                string   `json:"name"`
	OriginalTitle       string   `json:"original_title"`
	OriginalName        string   `json:"original_name"`
	OriginalLanguage    string   `json:"original_language"`
	OriginCountry       []string `json:"origin_country"`
	ProductionCountries []struct {
		ISO3166_1 string `json:"iso_3166_1"`
	} `json:"production_countries"`
	Overview         string  `json:"overview"`
	PosterPath       string  `json:"poster_path"`
	BackdropPath     string  `json:"backdrop_path"`
	VoteAverage      float64 `json:"vote_average"`
	VoteCount        int     `json:"vote_count"`
	ReleaseDate      string  `json:"release_date"`
	FirstAirDate     string  `json:"first_air_date"`
	Runtime          int     `json:"runtime"`
	EpisodeRunTime   []int   `json:"episode_run_time"`
	NumberOfSeasons  int     `json:"number_of_seasons"`
	NumberOfEpisodes int     `json:"number_of_episodes"`
	Genres           []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"genres"`
	Seasons []struct {
		SeasonNumber int    `json:"season_number"`
		EpisodeCount int    `json:"episode_count"`
		Name         string `json:"name"`
		AirDate      string `json:"air_date"`
		PosterPath   string `json:"poster_path"`
	} `json:"seasons"`
	// append_to_response 内嵌字段（线上真 TMDB 1 次 HTTP 拿全，彻底消除 7 路请求风暴）
	Credits           *tmdbCreditsPayload        `json:"credits,omitempty"`
	ExternalIDs       *tmdbExternalIDsPayload    `json:"external_ids,omitempty"`
	ContentRatings    *tmdbContentRatingsPayload `json:"content_ratings,omitempty"`
	ReleaseDates      *tmdbReleaseDatesPayload   `json:"release_dates,omitempty"`
	Images            *tmdbImagesPayload         `json:"images,omitempty"`
	EpisodeGroups     *tmdbEpisodeGroupsPayload  `json:"episode_groups,omitempty"`
	AlternativeTitles *tmdbAltTitlesPayload      `json:"alternative_titles,omitempty"`
	Translations      *tmdbTranslationsPayload   `json:"translations,omitempty"`
	Recommendations   *tmdbListResponse          `json:"recommendations,omitempty"`
}

type tmdbCreditsPayload struct {
	Cast []struct {
		ID                 int    `json:"id"`
		Name               string `json:"name"`
		OriginalName       string `json:"original_name"`
		Character          string `json:"character"`
		KnownForDepartment string `json:"known_for_department"`
		ProfilePath        string `json:"profile_path"`
		Gender             int    `json:"gender"`
		Order              int    `json:"order"`
	} `json:"cast"`
	Crew []struct {
		ID                 int    `json:"id"`
		Name               string `json:"name"`
		OriginalName       string `json:"original_name"`
		Job                string `json:"job"`
		Department         string `json:"department"`
		KnownForDepartment string `json:"known_for_department"`
		ProfilePath        string `json:"profile_path"`
		Gender             int    `json:"gender"`
	} `json:"crew"`
}

type tmdbExternalIDsPayload struct {
	IMDbID string `json:"imdb_id"`
	TVDBID int    `json:"tvdb_id"`
}

type tmdbContentRatingsPayload struct {
	Results []struct {
		ISO3166_1 string `json:"iso_3166_1"`
		Rating    string `json:"rating"`
	} `json:"results"`
}

type tmdbReleaseDatesPayload struct {
	Results []struct {
		ISO3166_1    string `json:"iso_3166_1"`
		ReleaseDates []struct {
			Certification string `json:"certification"`
		} `json:"release_dates"`
	} `json:"results"`
}

type tmdbImagesPayload struct {
	Posters []struct {
		FilePath    string  `json:"file_path"`
		ISO639_1    string  `json:"iso_639_1"`
		Width       int     `json:"width"`
		Height      int     `json:"height"`
		VoteAverage float64 `json:"vote_average"`
	} `json:"posters"`
	Backdrops []struct {
		FilePath    string  `json:"file_path"`
		ISO639_1    string  `json:"iso_639_1"`
		Width       int     `json:"width"`
		Height      int     `json:"height"`
		VoteAverage float64 `json:"vote_average"`
	} `json:"backdrops"`
}

type tmdbEpisodeGroupsPayload struct {
	Results []TMDBEpisodeGroup `json:"results"`
}

type tmdbAltTitlesPayload struct {
	Titles []struct {
		ISO3166_1 string `json:"iso_3166_1"`
		Title     string `json:"title"`
	} `json:"titles"`
	Results []struct {
		ISO3166_1 string `json:"iso_3166_1"`
		Title     string `json:"title"`
	} `json:"results"`
}

// GetAlternativeTitles 拉取 TMDB 指定条目的全部多语言/罗马音官方别名（含电影 titles 与剧集 results）。
func (c *TMDBClient) GetAlternativeTitles(ctx context.Context, mediaType domain.MediaType, tmdbID int) ([]string, error) {
	return c.getAlternativeTitles(ctx, mediaType, tmdbID, false)
}

func (c *TMDBClient) getAlternativeTitles(ctx context.Context, mediaType domain.MediaType, tmdbID int, forceRefresh bool) ([]string, error) {
	if tmdbID <= 0 {
		return nil, errors.New("TMDB ID 必须大于 0")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	kind := tmdbKind(mediaType)
	cacheKey := fmt.Sprintf("%s:%d", kind, tmdbID)
	if !forceRefresh && c.altTitlesCache != nil {
		if cached, ok := c.altTitlesCache.get(cacheKey); ok {
			return append([]string(nil), cached...), nil
		}
	}
	fetch := func(callCtx context.Context) ([]string, error) {
		reqPath := fmt.Sprintf("/%s/%d/alternative_titles", kind, tmdbID)
		var payload tmdbAltTitlesPayload
		if err := c.getJSON(callCtx, reqPath, nil, &payload); err != nil {
			return nil, err
		}
		raw := make([]string, 0, len(payload.Titles)+len(payload.Results))
		for _, it := range payload.Titles {
			if t := strings.TrimSpace(it.Title); t != "" {
				raw = append(raw, t)
			}
		}
		for _, it := range payload.Results {
			if t := strings.TrimSpace(it.Title); t != "" {
				raw = append(raw, t)
			}
		}
		deduped := dedupeStrings(raw)
		if c.altTitlesCache != nil {
			c.altTitlesCache.set(cacheKey, append([]string(nil), deduped...), tmdbDetailCacheTTL)
		}
		return deduped, nil
	}
	var out []string
	var err error
	if !forceRefresh && c.altTitlesSF != nil {
		out, err = c.altTitlesSF.Do(ctx, cacheKey, fetch)
	} else {
		out, err = fetch(ctx)
	}
	if err != nil {
		return nil, err
	}
	return append([]string(nil), out...), nil
}

// GetDetail 优先通过单次 append_to_response HTTP 拉取全部详情、演职员、外链、别名、翻译与推荐，
// 若服务端未返回内嵌块（如测试桩）则按需并发降级补拉；内置 6h 详情缓存、3h 日历缓存与 singleflight 请求合并。
func (c *TMDBClient) GetDetail(ctx context.Context, mediaType domain.MediaType, tmdbID int, season int, episodeGroupID string) (*TMDBDetailResult, error) {
	return c.getDetailWithOptions(ctx, mediaType, tmdbID, season, episodeGroupID, false, true, false)
}

// GetDetailLite 拉取轻量级 TMDB 作品核心信息（仅含基础字段、external_ids、translations/alternative_titles），
// 跳过演职员、推荐列表与图片资产抓取，避免识别热路径与工作流种子上下文携带 19KB 冗余大对象。
func (c *TMDBClient) GetDetailLite(ctx context.Context, mediaType domain.MediaType, tmdbID int, season int, episodeGroupID string) (*TMDBDetailResult, error) {
	return c.getDetailWithOptions(ctx, mediaType, tmdbID, season, episodeGroupID, true, false, false)
}

func hasTransientTMDBPartialErr(partialErrs map[string]string) bool {
	for _, msg := range partialErrs {
		low := strings.ToLower(msg)
		if strings.Contains(low, "timeout") || strings.Contains(low, "eof") ||
			strings.Contains(low, "429") || strings.Contains(low, "502") ||
			strings.Contains(low, "503") || strings.Contains(low, "504") {
			return true
		}
	}
	return false
}

func (c *TMDBClient) getDetailWithOptions(
	ctx context.Context,
	mediaType domain.MediaType,
	tmdbID int,
	season int,
	episodeGroupID string,
	lite bool,
	includeCalendar bool,
	forceRefresh bool,
) (*TMDBDetailResult, error) {
	if tmdbID <= 0 {
		return nil, errors.New("TMDB ID 必须大于 0")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	kind := tmdbKind(mediaType)
	lang := c.languageSnapshot()
	fullKey := fmt.Sprintf("%s:%d:%s:false", kind, tmdbID, lang)
	baseKey := fmt.Sprintf("%s:%d:%s:%t", kind, tmdbID, lang, lite)

	var res *TMDBDetailResult
	if !forceRefresh && c.detailCache != nil {
		if lite {
			if fullCached, ok := c.detailCache.get(fullKey); ok && fullCached != nil {
				res = cloneTMDBDetailResultLite(fullCached)
			}
		}
		if res == nil {
			if cached, ok := c.detailCache.get(baseKey); ok && cached != nil {
				res = cloneTMDBDetailResult(cached)
			}
		}
	}

	if res == nil {
		fetchBase := func(callCtx context.Context) (*TMDBDetailResult, error) {
			return c.fetchDetailBase(callCtx, kind, tmdbID, lang, lite)
		}
		var (
			fetched *TMDBDetailResult
			err     error
		)
		if !forceRefresh && c.detailSF != nil {
			fetched, err = c.detailSF.Do(ctx, baseKey, fetchBase)
		} else {
			fetched, err = fetchBase(ctx)
		}
		if err != nil {
			return nil, err
		}
		res = cloneTMDBDetailResult(fetched)
	}

	if season > 0 {
		s := season
		res.Media.Season = &s
	} else {
		res.Media.Season = nil
	}
	trimmedGroup := strings.TrimSpace(episodeGroupID)
	res.Media.EpisodeGroup = trimmedGroup

	// TV 剧集按需拉取单季或剧集组播出日历（各自独立 3h LRU 缓存与 singleflight）
	if kind == "tv" && includeCalendar {
		if trimmedGroup != "" {
			if cal, err := c.getEpisodeGroupCalendar(ctx, trimmedGroup, forceRefresh); err == nil {
				res.Calendar = cal
			} else {
				if res.PartialErrors == nil {
					res.PartialErrors = make(map[string]string)
				}
				res.PartialErrors["episode_group_detail"] = err.Error()
			}
		} else if season > 0 {
			if sc, err := c.getSeasonCalendar(ctx, tmdbID, season, forceRefresh); err == nil && sc != nil {
				res.Calendar = cloneEpisodeAirInfos(sc.Episodes)
			} else if err != nil {
				if res.PartialErrors == nil {
					res.PartialErrors = make(map[string]string)
				}
				res.PartialErrors["season_calendar"] = err.Error()
			}
		}
	}
	return res, nil
}

func (c *TMDBClient) fetchDetailBase(ctx context.Context, kind string, tmdbID int, lang string, lite bool) (*TMDBDetailResult, error) {
	basePath := fmt.Sprintf("/%s/%d", kind, tmdbID)

	appendFields := "credits,external_ids,release_dates,images,alternative_titles,translations,recommendations"
	if kind == "tv" {
		appendFields = "credits,external_ids,content_ratings,images,episode_groups,alternative_titles,translations,recommendations"
	}
	if lite {
		appendFields = "external_ids,alternative_titles,translations"
	}

	var (
		detail      tmdbDetailPayload
		credits     tmdbCreditsPayload
		externalIDs tmdbExternalIDsPayload
		tvRatings   tmdbContentRatingsPayload
		movieDates  tmdbReleaseDatesPayload
		images      tmdbImagesPayload
		epGroups    tmdbEpisodeGroupsPayload
		altTitles   tmdbAltTitlesPayload
		trans       tmdbTranslationsPayload
		recsResp    tmdbListResponse
		partialMu   sync.Mutex
		partialErrs = make(map[string]string)
	)
	recordPartial := func(name string, err error) {
		if err == nil {
			return
		}
		partialMu.Lock()
		partialErrs[name] = err.Error()
		partialMu.Unlock()
	}

	reqParams := map[string]string{
		"language":           lang,
		"append_to_response": appendFields,
	}
	if !lite {
		reqParams["include_image_language"] = "zh,en,null"
	}

	if err := c.getJSON(ctx, basePath, reqParams, &detail); err != nil {
		return nil, err
	}

	// 检查 append_to_response 是否已返回内嵌数据；若未返回（如精简 mock 服务器）再按需并发补拉
	if lite {
		hasEmbedded := detail.ExternalIDs != nil || detail.AlternativeTitles != nil || detail.Translations != nil
		if hasEmbedded {
			if detail.ExternalIDs != nil {
				externalIDs = *detail.ExternalIDs
			}
			if detail.AlternativeTitles != nil {
				altTitles = *detail.AlternativeTitles
			}
			if detail.Translations != nil {
				trans = *detail.Translations
			}
		} else {
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				recordPartial("external_ids", c.getJSON(ctx, basePath+"/external_ids", nil, &externalIDs))
			}()
			go func() {
				defer wg.Done()
				recordPartial("alternative_titles", c.getJSON(ctx, basePath+"/alternative_titles", nil, &altTitles))
			}()
			wg.Wait()
		}
	} else {
		hasEmbedded := detail.Credits != nil || detail.ExternalIDs != nil || detail.Images != nil ||
			detail.EpisodeGroups != nil || detail.AlternativeTitles != nil || detail.Translations != nil || detail.Recommendations != nil
		if hasEmbedded {
			if detail.Credits != nil {
				credits = *detail.Credits
			}
			if detail.ExternalIDs != nil {
				externalIDs = *detail.ExternalIDs
			}
			if detail.ContentRatings != nil {
				tvRatings = *detail.ContentRatings
			}
			if detail.ReleaseDates != nil {
				movieDates = *detail.ReleaseDates
			}
			if detail.Images != nil {
				images = *detail.Images
			}
			if detail.EpisodeGroups != nil {
				epGroups = *detail.EpisodeGroups
			}
			if detail.AlternativeTitles != nil {
				altTitles = *detail.AlternativeTitles
			}
			if detail.Translations != nil {
				trans = *detail.Translations
			}
			if detail.Recommendations != nil {
				recsResp = *detail.Recommendations
			}
		} else {
			var wg sync.WaitGroup
			wg.Add(6)
			go func() {
				defer wg.Done()
				recordPartial("credits", c.getJSON(ctx, basePath+"/credits", map[string]string{"language": lang}, &credits))
			}()
			go func() {
				defer wg.Done()
				recordPartial("external_ids", c.getJSON(ctx, basePath+"/external_ids", nil, &externalIDs))
			}()
			go func() {
				defer wg.Done()
				if kind == "movie" {
					recordPartial("release_dates", c.getJSON(ctx, basePath+"/release_dates", nil, &movieDates))
				} else {
					recordPartial("content_ratings", c.getJSON(ctx, basePath+"/content_ratings", nil, &tvRatings))
				}
			}()
			go func() {
				defer wg.Done()
				recordPartial("images", c.getJSON(ctx, basePath+"/images", map[string]string{"include_image_language": "zh,en,null"}, &images))
			}()
			go func() {
				defer wg.Done()
				if kind == "tv" {
					recordPartial("episode_groups", c.getJSON(ctx, basePath+"/episode_groups", nil, &epGroups))
				} else {
					recordPartial("alternative_titles", c.getJSON(ctx, basePath+"/alternative_titles", nil, &altTitles))
				}
			}()
			go func() {
				defer wg.Done()
				recordPartial("recommendations", c.getJSON(ctx, basePath+"/recommendations", map[string]string{"language": lang, "page": "1"}, &recsResp))
			}()
			wg.Wait()
		}
	}

	title := firstNonEmpty(detail.Title, detail.Name)
	origTitle := firstNonEmpty(detail.OriginalTitle, detail.OriginalName)
	enTitle := ""
	if isLatinTitle(origTitle) {
		enTitle = origTitle
	}
	// 汇总全部多语译名/别称写入 Extra["names"]，并优先补全 EnTitle（供搜种匹配与中文/英文双语消歧）
	allNames := make([]string, 0, 16)
	addName := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" {
			allNames = append(allNames, s)
		}
	}
	addName(title)
	addName(origTitle)
	for _, tr := range trans.Translations {
		tName := firstNonEmpty(tr.Data.Title, tr.Data.Name)
		if tName == "" {
			continue
		}
		if strings.EqualFold(tr.ISO639_1, "en") && enTitle == "" {
			enTitle = strings.TrimSpace(tName)
		}
		if strings.EqualFold(tr.ISO639_1, "zh") || strings.EqualFold(tr.ISO639_1, "en") || strings.EqualFold(tr.ISO639_1, "ja") {
			addName(tName)
		}
	}
	for _, alt := range altTitles.Titles {
		if strings.EqualFold(alt.ISO3166_1, "US") && enTitle == "" && strings.TrimSpace(alt.Title) != "" {
			enTitle = strings.TrimSpace(alt.Title)
		}
		addName(alt.Title)
	}
	for _, alt := range altTitles.Results {
		if strings.EqualFold(alt.ISO3166_1, "US") && enTitle == "" && strings.TrimSpace(alt.Title) != "" {
			enTitle = strings.TrimSpace(alt.Title)
		}
		addName(alt.Title)
	}
	addName(enTitle)
	allNames = dedupeStrings(allNames)

	releaseDate := firstNonEmpty(detail.ReleaseDate, detail.FirstAirDate)
	genres := make([]string, 0, len(detail.Genres))
	genreIDs := make([]int, 0, len(detail.Genres))
	for _, g := range detail.Genres {
		if g.ID > 0 {
			genreIDs = append(genreIDs, g.ID)
		}
		if name := strings.TrimSpace(g.Name); name != "" {
			genres = append(genres, name)
		}
	}
	originCountries := append([]string(nil), detail.OriginCountry...)
	if len(originCountries) == 0 {
		for _, pc := range detail.ProductionCountries {
			if code := strings.TrimSpace(pc.ISO3166_1); code != "" {
				originCountries = append(originCountries, code)
			}
		}
	}

	seasonsMap := make(map[int][]int)
	seasonAirDates := make(map[int]string)
	for _, s := range detail.Seasons {
		if s.SeasonNumber < 0 {
			continue
		}
		if strings.TrimSpace(s.AirDate) != "" {
			seasonAirDates[s.SeasonNumber] = strings.TrimSpace(s.AirDate)
		}
		eps := make([]int, 0, s.EpisodeCount)
		for i := 1; i <= s.EpisodeCount; i++ {
			eps = append(eps, i)
		}
		seasonsMap[s.SeasonNumber] = eps
	}

	runtimeMin := detail.Runtime
	if runtimeMin <= 0 && len(detail.EpisodeRunTime) > 0 {
		runtimeMin = detail.EpisodeRunTime[0]
	}

	tvdbStr := ""
	if externalIDs.TVDBID > 0 {
		tvdbStr = strconv.Itoa(externalIDs.TVDBID)
	}

	if lite {
		extra := make(map[string]any, 2)
		if len(allNames) > 0 {
			extra["names"] = allNames
		}
		if len(seasonAirDates) > 0 {
			extra["seasons_air_dates"] = seasonAirDates
		}
		media := domain.MediaInfo{
			Source:           SourceTMDB,
			Type:             fromTMDBKind(kind),
			Title:            title,
			EnTitle:          enTitle,
			OriginalTitle:    origTitle,
			OriginalLanguage: detail.OriginalLanguage,
			Year:             extractYearStr(releaseDate),
			TMDBID:           detail.ID,
			IMDBID:           strings.TrimSpace(externalIDs.IMDbID),
			TVDBID:           tvdbStr,
			Overview:         strings.TrimSpace(detail.Overview),
			PosterPath:       c.fullPosterURL(detail.PosterPath),
			BackdropPath:     c.fullBackdropURL(detail.BackdropPath),
			VoteAverage:      detail.VoteAverage,
			VoteCount:        detail.VoteCount,
			NumberOfSeasons:  detail.NumberOfSeasons,
			NumberOfEpisodes: detail.NumberOfEpisodes,
			Seasons:          seasonsMap,
			Genres:           genres,
			GenreIDs:         genreIDs,
			OriginCountry:    originCountries,
			ReleaseDate:      releaseDate,
			Runtime:          runtimeMin,
			Extra:            extra,
		}
		res := &TMDBDetailResult{
			Media: media,
		}
		if len(partialErrs) > 0 {
			res.PartialErrors = partialErrs
		}
		if c.detailCache != nil && !hasTransientTMDBPartialErr(partialErrs) {
			cacheKey := fmt.Sprintf("%s:%d:%s:true", kind, tmdbID, lang)
			c.detailCache.set(cacheKey, cloneTMDBDetailResult(res), tmdbDetailCacheTTL)
		}
		return res, nil
	}

	certification := extractTMDBCertification(kind, tvRatings, movieDates)

	cast := make([]string, 0, min(15, len(credits.Cast)))
	actors := make([]TMDBActor, 0, min(20, len(credits.Cast)))
	for _, person := range credits.Cast {
		name := strings.TrimSpace(person.Name)
		if name == "" {
			continue
		}
		if len(cast) < 15 {
			cast = append(cast, name)
		}
		if len(actors) < 20 {
			actors = append(actors, TMDBActor{
				ID:           person.ID,
				Name:         name,
				OriginalName: strings.TrimSpace(person.OriginalName),
				Character:    strings.TrimSpace(person.Character),
				Department:   firstNonEmpty(person.KnownForDepartment, "Acting"),
				ProfilePath:  c.fullPosterURL(person.ProfilePath),
				Gender:       person.Gender,
				Order:        person.Order,
			})
		}
	}
	var directors, writers []string
	var directorsInfo []TMDBActor
	seenDir := make(map[int]bool)
	for _, crew := range credits.Crew {
		name := strings.TrimSpace(crew.Name)
		if name == "" {
			continue
		}
		if crew.Job == "Director" {
			directors = append(directors, name)
			if !seenDir[crew.ID] {
				seenDir[crew.ID] = true
				directorsInfo = append(directorsInfo, TMDBActor{
					ID:           crew.ID,
					Name:         name,
					OriginalName: strings.TrimSpace(crew.OriginalName),
					Job:          crew.Job,
					Department:   firstNonEmpty(crew.Department, "Directing"),
					ProfilePath:  c.fullPosterURL(crew.ProfilePath),
					Gender:       crew.Gender,
				})
			}
		} else if crew.Department == "Writing" || crew.Job == "Writer" || crew.Job == "Screenplay" {
			writers = append(writers, name)
		}
	}
	directors = dedupeStrings(directors)
	writers = dedupeStrings(writers)

	recommendations := make([]DiscoverItem, 0, min(16, len(recsResp.Results)))
	for i, it := range recsResp.Results {
		if i >= 16 {
			break
		}
		d := c.listItemToDiscover(it, fromTMDBKind(kind), "recommend")
		d.Rank = i + 1
		recommendations = append(recommendations, d)
	}

	posters := make([]TMDBImageAsset, 0, len(images.Posters))
	for _, p := range images.Posters {
		posters = append(posters, TMDBImageAsset{
			FilePath:    p.FilePath,
			FullURL:     c.fullPosterURL(p.FilePath),
			Language:    p.ISO639_1,
			Width:       p.Width,
			Height:      p.Height,
			VoteAverage: p.VoteAverage,
		})
	}
	backdrops := make([]TMDBImageAsset, 0, len(images.Backdrops))
	for _, b := range images.Backdrops {
		backdrops = append(backdrops, TMDBImageAsset{
			FilePath:    b.FilePath,
			FullURL:     c.fullBackdropURL(b.FilePath),
			Language:    b.ISO639_1,
			Width:       b.Width,
			Height:      b.Height,
			VoteAverage: b.VoteAverage,
		})
	}

	media := domain.MediaInfo{
		Source:           SourceTMDB,
		Type:             fromTMDBKind(kind),
		Title:            title,
		EnTitle:          enTitle,
		OriginalTitle:    origTitle,
		OriginalLanguage: detail.OriginalLanguage,
		Year:             extractYearStr(releaseDate),
		TMDBID:           detail.ID,
		IMDBID:           strings.TrimSpace(externalIDs.IMDbID),
		TVDBID:           tvdbStr,
		Overview:         strings.TrimSpace(detail.Overview),
		PosterPath:       c.fullPosterURL(detail.PosterPath),
		BackdropPath:     c.fullBackdropURL(detail.BackdropPath),
		VoteAverage:      detail.VoteAverage,
		VoteCount:        detail.VoteCount,
		NumberOfSeasons:  detail.NumberOfSeasons,
		NumberOfEpisodes: detail.NumberOfEpisodes,
		Seasons:          seasonsMap,
		Genres:           genres,
		GenreIDs:         genreIDs,
		OriginCountry:    originCountries,
		ReleaseDate:      releaseDate,
		Runtime:          runtimeMin,
		Extra: map[string]any{
			"certification":     certification,
			"directors":         directors,
			"directors_info":    directorsInfo,
			"writers":           writers,
			"cast":              cast,
			"actors":            actors,
			"recommendations":   recommendations,
			"episode_groups":    epGroups.Results,
			"names":             allNames,
			"seasons_air_dates": seasonAirDates,
		},
	}

	res := &TMDBDetailResult{
		Media:           media,
		Directors:       directors,
		DirectorsInfo:   directorsInfo,
		Writers:         writers,
		Cast:            cast,
		Actors:          actors,
		Recommendations: recommendations,
		Certification:   certification,
		Posters:         posters,
		Backdrops:       backdrops,
		EpisodeGroups:   epGroups.Results,
	}
	if len(partialErrs) > 0 {
		res.PartialErrors = partialErrs
	}
	if c.detailCache != nil && !hasTransientTMDBPartialErr(partialErrs) {
		cacheKey := fmt.Sprintf("%s:%d:%s:false", kind, tmdbID, lang)
		c.detailCache.set(cacheKey, cloneTMDBDetailResult(res), tmdbDetailCacheTTL)
	}
	return res, nil
}

func extractTMDBCertification(kind string, tv tmdbContentRatingsPayload, mv tmdbReleaseDatesPayload) string {
	preferredRegions := []string{"CN", "US", "HK", "TW", "JP", "GB"}
	if kind == "tv" {
		byRegion := make(map[string]string, len(tv.Results))
		for _, r := range tv.Results {
			if strings.TrimSpace(r.Rating) != "" {
				byRegion[strings.ToUpper(r.ISO3166_1)] = strings.TrimSpace(r.Rating)
			}
		}
		for _, reg := range preferredRegions {
			if v, ok := byRegion[reg]; ok {
				return v
			}
		}
		for _, r := range tv.Results {
			if strings.TrimSpace(r.Rating) != "" {
				return strings.TrimSpace(r.Rating)
			}
		}
		return ""
	}

	byRegion := make(map[string]string, len(mv.Results))
	for _, r := range mv.Results {
		for _, rd := range r.ReleaseDates {
			if c := strings.TrimSpace(rd.Certification); c != "" {
				byRegion[strings.ToUpper(r.ISO3166_1)] = c
				break
			}
		}
	}
	for _, reg := range preferredRegions {
		if v, ok := byRegion[reg]; ok {
			return v
		}
	}
	for _, v := range byRegion {
		return v
	}
	return ""
}

// GetSeasonCalendar 拉取 TMDB 指定季的分集 air_date 播出日历（内置 3h LRU 缓存与 singleflight）。
func (c *TMDBClient) GetSeasonCalendar(ctx context.Context, tmdbID int, seasonNumber int) (*SeasonAirCalendar, error) {
	return c.getSeasonCalendar(ctx, tmdbID, seasonNumber, false)
}

func (c *TMDBClient) getSeasonCalendar(ctx context.Context, tmdbID int, seasonNumber int, forceRefresh bool) (*SeasonAirCalendar, error) {
	if tmdbID <= 0 {
		return nil, errors.New("TMDB ID 必须大于 0")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lang := c.languageSnapshot()
	cacheKey := fmt.Sprintf("season:%d:%d:%s", tmdbID, seasonNumber, lang)
	if !forceRefresh && c.calendarCache != nil {
		if cached, ok := c.calendarCache.get(cacheKey); ok && cached != nil {
			return cloneSeasonAirCalendar(cached), nil
		}
	}
	fetch := func(callCtx context.Context) (*SeasonAirCalendar, error) {
		var raw struct {
			SeasonNumber int    `json:"season_number"`
			Name         string `json:"name"`
			Overview     string `json:"overview"`
			AirDate      string `json:"air_date"`
			PosterPath   string `json:"poster_path"`
			Episodes     []struct {
				SeasonNumber  int     `json:"season_number"`
				EpisodeNumber int     `json:"episode_number"`
				Name          string  `json:"name"`
				Overview      string  `json:"overview"`
				AirDate       string  `json:"air_date"`
				Runtime       int     `json:"runtime"`
				StillPath     string  `json:"still_path"`
				VoteAverage   float64 `json:"vote_average"`
			} `json:"episodes"`
		}
		path := fmt.Sprintf("/tv/%d/season/%d", tmdbID, seasonNumber)
		if err := c.getJSON(callCtx, path, map[string]string{"language": lang}, &raw); err != nil {
			return nil, err
		}
		eps := make([]EpisodeAirInfo, 0, len(raw.Episodes))
		for _, ep := range raw.Episodes {
			sn := ep.SeasonNumber
			if sn == 0 {
				sn = seasonNumber
			}
			eps = append(eps, EpisodeAirInfo{
				Season:      sn,
				Episode:     ep.EpisodeNumber,
				Name:        strings.TrimSpace(ep.Name),
				Overview:    strings.TrimSpace(ep.Overview),
				AirDate:     strings.TrimSpace(ep.AirDate),
				Runtime:     ep.Runtime,
				StillPath:   c.fullPosterURL(ep.StillPath),
				VoteAverage: ep.VoteAverage,
				Source:      SourceTMDB,
			})
		}
		sc := &SeasonAirCalendar{
			Season:       seasonNumber,
			Name:         raw.Name,
			Overview:     raw.Overview,
			AirDate:      raw.AirDate,
			PosterPath:   c.fullPosterURL(raw.PosterPath),
			EpisodeCount: len(eps),
			Episodes:     eps,
		}
		if c.calendarCache != nil {
			c.calendarCache.set(cacheKey, cloneSeasonAirCalendar(sc), tmdbCalendarCacheTTL)
		}
		return sc, nil
	}
	var (
		sc  *SeasonAirCalendar
		err error
	)
	if !forceRefresh && c.calendarSF != nil {
		sc, err = c.calendarSF.Do(ctx, cacheKey, fetch)
	} else {
		sc, err = fetch(ctx)
	}
	if err != nil {
		return nil, err
	}
	return cloneSeasonAirCalendar(sc), nil
}

// GetEpisodeGroupCalendar 拉取指定剧集组（episode_group）的重排分集播出日历（内置 3h LRU 缓存与 singleflight）。
func (c *TMDBClient) GetEpisodeGroupCalendar(ctx context.Context, groupID string) ([]EpisodeAirInfo, error) {
	return c.getEpisodeGroupCalendar(ctx, groupID, false)
}

func (c *TMDBClient) getEpisodeGroupCalendar(ctx context.Context, groupID string, forceRefresh bool) ([]EpisodeAirInfo, error) {
	trimmedID := strings.TrimSpace(groupID)
	if trimmedID == "" {
		return nil, errors.New("剧集组 ID 不能为空")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lang := c.languageSnapshot()
	cacheKey := fmt.Sprintf("epgroup:%s:%s", trimmedID, lang)
	if !forceRefresh && c.epGroupCache != nil {
		if cached, ok := c.epGroupCache.get(cacheKey); ok {
			return cloneEpisodeAirInfos(cached), nil
		}
	}
	fetch := func(callCtx context.Context) ([]EpisodeAirInfo, error) {
		var raw struct {
			Groups []struct {
				Order    int    `json:"order"`
				Name     string `json:"name"`
				Episodes []struct {
					Order         int     `json:"order"`
					SeasonNumber  int     `json:"season_number"`
					EpisodeNumber int     `json:"episode_number"`
					Name          string  `json:"name"`
					Overview      string  `json:"overview"`
					AirDate       string  `json:"air_date"`
					Runtime       int     `json:"runtime"`
					StillPath     string  `json:"still_path"`
					VoteAverage   float64 `json:"vote_average"`
				} `json:"episodes"`
			} `json:"groups"`
		}
		path := fmt.Sprintf("/tv/episode_group/%s", url.PathEscape(trimmedID))
		if err := c.getJSON(callCtx, path, map[string]string{"language": lang}, &raw); err != nil {
			return nil, err
		}
		var out []EpisodeAirInfo
		absIdx := 0
		for _, grp := range raw.Groups {
			for epIdx, ep := range grp.Episodes {
				absIdx++
				out = append(out, EpisodeAirInfo{
					Season:        grp.Order,
					Episode:       epIdx + 1,
					AbsoluteIndex: absIdx,
					Name:          strings.TrimSpace(ep.Name),
					Overview:      strings.TrimSpace(ep.Overview),
					AirDate:       strings.TrimSpace(ep.AirDate),
					Runtime:       ep.Runtime,
					StillPath:     c.fullPosterURL(ep.StillPath),
					VoteAverage:   ep.VoteAverage,
					Source:        SourceTMDB,
				})
			}
		}
		if c.epGroupCache != nil {
			c.epGroupCache.set(cacheKey, cloneEpisodeAirInfos(out), tmdbCalendarCacheTTL)
		}
		return out, nil
	}
	var (
		out []EpisodeAirInfo
		err error
	)
	if !forceRefresh && c.epGroupSF != nil {
		out, err = c.epGroupSF.Do(ctx, cacheKey, fetch)
	} else {
		out, err = fetch(ctx)
	}
	if err != nil {
		return nil, err
	}
	return cloneEpisodeAirInfos(out), nil
}

// FindByExternalID 通过外部 ID（imdb_id / tvdb_id）反查 TMDB 条目。
func (c *TMDBClient) FindByExternalID(ctx context.Context, externalID, externalSource string) (*DiscoverItem, error) {
	extID := strings.TrimSpace(externalID)
	extSrc := strings.TrimSpace(externalSource)
	if extID == "" || extSrc == "" {
		return nil, errors.New("缺少 external_id 或 external_source")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lang := c.languageSnapshot()
	sfKey := fmt.Sprintf("%s:%s:%s", extSrc, extID, lang)
	fetch := func(callCtx context.Context) (*DiscoverItem, error) {
		var raw struct {
			MovieResults []tmdbListItem `json:"movie_results"`
			TVResults    []tmdbListItem `json:"tv_results"`
		}
		if err := c.getJSON(callCtx, "/find/"+url.PathEscape(extID), map[string]string{
			"external_source": extSrc,
			"language":        lang,
		}, &raw); err != nil {
			return nil, err
		}
		if len(raw.TVResults) > 0 {
			item := c.listItemToDiscover(raw.TVResults[0], domain.MediaTypeTV, "find")
			return &item, nil
		}
		if len(raw.MovieResults) > 0 {
			item := c.listItemToDiscover(raw.MovieResults[0], domain.MediaTypeMovie, "find")
			return &item, nil
		}
		return nil, nil
	}
	var (
		item *DiscoverItem
		err  error
	)
	if c.findSF != nil {
		item, err = c.findSF.Do(ctx, sfKey, fetch)
	} else {
		item, err = fetch(ctx)
	}
	if err != nil || item == nil {
		return nil, err
	}
	cp := cloneDiscoverItem(*item)
	return &cp, nil
}

type tmdbListItem struct {
	ID               int     `json:"id"`
	MediaType        string  `json:"media_type"`
	Title            string  `json:"title"`
	Name             string  `json:"name"`
	OriginalTitle    string  `json:"original_title"`
	OriginalName     string  `json:"original_name"`
	ReleaseDate      string  `json:"release_date"`
	FirstAirDate     string  `json:"first_air_date"`
	Overview         string  `json:"overview"`
	PosterPath       string  `json:"poster_path"`
	BackdropPath     string  `json:"backdrop_path"`
	VoteAverage      float64 `json:"vote_average"`
	VoteCount        int     `json:"vote_count"`
	GenreIDs         []int   `json:"genre_ids"`
}

var tmdbGenreZHNames = map[int]string{
	12: "冒险", 14: "奇幻", 16: "动画", 18: "剧情", 27: "恐怖", 28: "动作",
	35: "喜剧", 36: "历史", 37: "西部", 53: "惊悚", 80: "犯罪", 99: "纪录片",
	878: "科幻", 9648: "悬疑", 10402: "音乐", 10749: "爱情", 10751: "家庭",
	10752: "战争", 10759: "动作冒险", 10762: "儿童", 10763: "新闻", 10764: "真人秀",
	10765: "科幻奇幻", 10766: "肥皂剧", 10767: "脱口秀", 10768: "战争政治", 10770: "电视电影",
}

type tmdbListResponse struct {
	Page         int            `json:"page"`
	Results      []tmdbListItem `json:"results"`
	TotalPages   int            `json:"total_pages"`
	TotalResults int            `json:"total_results"`
}

func (c *TMDBClient) listItemToDiscover(it tmdbListItem, fallbackType domain.MediaType, category string) DiscoverItem {
	mt := fallbackType
	if it.MediaType != "" {
		mt = fromTMDBKind(it.MediaType)
	}
	if mt == "" || mt == domain.MediaTypeUnknown {
		if it.Title != "" && it.Name == "" {
			mt = domain.MediaTypeMovie
		} else {
			mt = domain.MediaTypeTV
		}
	}
	relDate := firstNonEmpty(it.ReleaseDate, it.FirstAirDate)
	orig := firstNonEmpty(it.OriginalTitle, it.OriginalName)
	enTitle := ""
	if isLatinTitle(orig) {
		enTitle = orig
	}
	genres := make([]string, 0, len(it.GenreIDs))
	for _, gid := range it.GenreIDs {
		if gname, ok := tmdbGenreZHNames[gid]; ok {
			genres = append(genres, gname)
		}
	}
	return DiscoverItem{
		Source:        SourceTMDB,
		Category:      category,
		Type:          mt,
		Title:         firstNonEmpty(it.Title, it.Name, orig),
		OriginalTitle: orig,
		EnTitle:       enTitle,
		Year:          extractYearStr(relDate),
		TMDBID:        it.ID,
		PosterPath:    c.fullPosterURL(it.PosterPath),
		BackdropPath:  c.fullBackdropURL(it.BackdropPath),
		Overview:      strings.TrimSpace(it.Overview),
		VoteAverage:   it.VoteAverage,
		VoteCount:     it.VoteCount,
		ReleaseDate:   relDate,
		GenreIDs:      append([]int(nil), it.GenreIDs...),
		Genres:        genres,
	}
}

// Search 检索 TMDB 电影、剧集或综合结果（使用客户端默认语言）。
func (c *TMDBClient) Search(ctx context.Context, query string, mediaType domain.MediaType, year string, page int) ([]DiscoverItem, error) {
	return c.SearchWithLang(ctx, query, mediaType, year, page, c.language)
}

// SearchWithLang 按指定语言（如 zh-CN 或 en-US）检索 TMDB，便于英文 0day 片名准确命中非英语原语作品。
func (c *TMDBClient) SearchWithLang(ctx context.Context, query string, mediaType domain.MediaType, year string, page int, lang string) ([]DiscoverItem, error) {
	kw := strings.TrimSpace(query)
	if kw == "" {
		return nil, nil
	}
	if page <= 0 {
		page = 1
	}
	if strings.TrimSpace(lang) == "" {
		lang = c.language
	}
	endpoint := "/search/multi"
	params := map[string]string{
		"query":    kw,
		"language": lang,
		"page":     strconv.Itoa(page),
	}
	switch mediaType {
	case domain.MediaTypeMovie:
		endpoint = "/search/movie"
		if y := extractYearStr(year); y != "" {
			params["year"] = y
		}
	case domain.MediaTypeTV:
		endpoint = "/search/tv"
		if y := extractYearStr(year); y != "" {
			params["first_air_date_year"] = y
		}
	}
	var resp tmdbListResponse
	if err := c.getJSON(ctx, endpoint, params, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Results))
	for _, it := range resp.Results {
		if endpoint == "/search/multi" && it.MediaType != "movie" && it.MediaType != "tv" {
			continue
		}
		d := c.listItemToDiscover(it, mediaType, "search")
		if strings.HasPrefix(strings.ToLower(lang), "en") && d.EnTitle == "" && isLatinTitle(d.Title) {
			d.EnTitle = d.Title
		}
		out = append(out, d)
	}
	return out, nil
}

// Discover 按筛选参数发现电影或剧集。
func (c *TMDBClient) Discover(ctx context.Context, mediaType domain.MediaType, params map[string]string) ([]DiscoverItem, error) {
	kind := tmdbKind(mediaType)
	q := map[string]string{"language": c.language}
	for k, v := range params {
		if strings.TrimSpace(v) != "" {
			q[k] = v
		}
	}
	var resp tmdbListResponse
	if err := c.getJSON(ctx, "/discover/"+kind, q, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Results))
	for i, it := range resp.Results {
		d := c.listItemToDiscover(it, fromTMDBKind(kind), "discover")
		d.Rank = i + 1
		out = append(out, d)
	}
	return out, nil
}

// Trending 拉取 TMDB 流行趋势榜（timeWindow: day | week）。
func (c *TMDBClient) Trending(ctx context.Context, mediaType domain.MediaType, timeWindow string, page int) ([]DiscoverItem, error) {
	scope := "all"
	switch mediaType {
	case domain.MediaTypeMovie:
		scope = "movie"
	case domain.MediaTypeTV:
		scope = "tv"
	}
	tw := strings.ToLower(strings.TrimSpace(timeWindow))
	if tw != "day" && tw != "week" {
		tw = "week"
	}
	if page <= 0 {
		page = 1
	}
	var resp tmdbListResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/trending/%s/%s", scope, tw), map[string]string{
		"language": c.language,
		"page":     strconv.Itoa(page),
	}, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Results))
	for i, it := range resp.Results {
		if scope == "all" && it.MediaType != "movie" && it.MediaType != "tv" {
			continue
		}
		d := c.listItemToDiscover(it, mediaType, "trending")
		d.Rank = i + 1
		out = append(out, d)
	}
	return out, nil
}

// Popular 拉取 TMDB 热门电影或剧集榜。
func (c *TMDBClient) Popular(ctx context.Context, mediaType domain.MediaType, page int) ([]DiscoverItem, error) {
	return c.fetchCategoryList(ctx, mediaType, "popular", page)
}

// TopRated 拉取 TMDB 高分电影或剧集榜。
func (c *TMDBClient) TopRated(ctx context.Context, mediaType domain.MediaType, page int) ([]DiscoverItem, error) {
	return c.fetchCategoryList(ctx, mediaType, "top_rated", page)
}

func (c *TMDBClient) fetchCategoryList(ctx context.Context, mediaType domain.MediaType, category string, page int) ([]DiscoverItem, error) {
	if page <= 0 {
		page = 1
	}
	kind := tmdbKind(mediaType)
	var resp tmdbListResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/%s/%s", kind, category), map[string]string{
		"language": c.language,
		"page":     strconv.Itoa(page),
	}, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Results))
	for i, it := range resp.Results {
		d := c.listItemToDiscover(it, fromTMDBKind(kind), category)
		d.Rank = i + 1
		out = append(out, d)
	}
	return out, nil
}

// GetCredits 拉取指定影视条目的结构化演职员列表（导演前置 + 主要演员）。
func (c *TMDBClient) GetCredits(ctx context.Context, mediaType domain.MediaType, tmdbID int) ([]TMDBActor, error) {
	if tmdbID <= 0 {
		return nil, errors.New("TMDB ID 必须大于 0")
	}
	kind := tmdbKind(mediaType)
	var credits tmdbCreditsPayload
	if err := c.getJSON(ctx, fmt.Sprintf("/%s/%d/credits", kind, tmdbID), map[string]string{"language": c.language}, &credits); err != nil {
		return nil, err
	}
	out := make([]TMDBActor, 0, min(24, len(credits.Cast)+4))
	seen := make(map[int]bool)
	for _, crew := range credits.Crew {
		if crew.Job == "Director" && strings.TrimSpace(crew.Name) != "" && !seen[crew.ID] {
			seen[crew.ID] = true
			out = append(out, TMDBActor{
				ID:           crew.ID,
				Name:         strings.TrimSpace(crew.Name),
				OriginalName: strings.TrimSpace(crew.OriginalName),
				Job:          crew.Job,
				Character:    "导演",
				Department:   firstNonEmpty(crew.Department, "Directing"),
				ProfilePath:  c.fullPosterURL(crew.ProfilePath),
				Gender:       crew.Gender,
			})
		}
	}
	for _, person := range credits.Cast {
		name := strings.TrimSpace(person.Name)
		if name == "" || seen[person.ID] {
			continue
		}
		seen[person.ID] = true
		out = append(out, TMDBActor{
			ID:           person.ID,
			Name:         name,
			OriginalName: strings.TrimSpace(person.OriginalName),
			Character:    strings.TrimSpace(person.Character),
			Department:   firstNonEmpty(person.KnownForDepartment, "Acting"),
			ProfilePath:  c.fullPosterURL(person.ProfilePath),
			Gender:       person.Gender,
			Order:        person.Order,
		})
		if len(out) >= 24 {
			break
		}
	}
	return out, nil
}

// GetRecommendations 拉取 TMDB 相关推荐影片/剧集。
func (c *TMDBClient) GetRecommendations(ctx context.Context, mediaType domain.MediaType, tmdbID int, page int) ([]DiscoverItem, error) {
	return c.fetchRelatedList(ctx, mediaType, tmdbID, "recommendations", page)
}

// GetSimilar 拉取 TMDB 相似影片/剧集。
func (c *TMDBClient) GetSimilar(ctx context.Context, mediaType domain.MediaType, tmdbID int, page int) ([]DiscoverItem, error) {
	return c.fetchRelatedList(ctx, mediaType, tmdbID, "similar", page)
}

func (c *TMDBClient) fetchRelatedList(ctx context.Context, mediaType domain.MediaType, tmdbID int, sub string, page int) ([]DiscoverItem, error) {
	if tmdbID <= 0 {
		return nil, errors.New("TMDB ID 必须大于 0")
	}
	if page <= 0 {
		page = 1
	}
	kind := tmdbKind(mediaType)
	var resp tmdbListResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/%s/%d/%s", kind, tmdbID, sub), map[string]string{
		"language": c.language,
		"page":     strconv.Itoa(page),
	}, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Results))
	for i, it := range resp.Results {
		d := c.listItemToDiscover(it, fromTMDBKind(kind), sub)
		d.Rank = i + 1
		out = append(out, d)
	}
	return out, nil
}

// GetPersonDetail 拉取 TMDB 演职员人物档案详情（若中文简介为空自动回退英文简介）。
func (c *TMDBClient) GetPersonDetail(ctx context.Context, personID int) (*TMDBPersonDetail, error) {
	if personID <= 0 {
		return nil, errors.New("人物 ID 必须大于 0")
	}
	var raw struct {
		ID                 int      `json:"id"`
		Name               string   `json:"name"`
		AlsoKnownAs        []string `json:"also_known_as"`
		Biography          string   `json:"biography"`
		Birthday           string   `json:"birthday"`
		Deathday           string   `json:"deathday"`
		PlaceOfBirth       string   `json:"place_of_birth"`
		KnownForDepartment string   `json:"known_for_department"`
		ProfilePath        string   `json:"profile_path"`
		Popularity         float64  `json:"popularity"`
		Gender             int      `json:"gender"`
		IMDbID             string   `json:"imdb_id"`
		Homepage           string   `json:"homepage"`
	}
	reqPath := fmt.Sprintf("/person/%d", personID)
	if err := c.getJSON(ctx, reqPath, map[string]string{"language": c.language}, &raw); err != nil {
		return nil, err
	}
	bio := strings.TrimSpace(raw.Biography)
	if bio == "" && !strings.HasPrefix(strings.ToLower(c.language), "en") {
		var enRaw struct {
			Biography string `json:"biography"`
		}
		if err := c.getJSON(ctx, reqPath, map[string]string{"language": "en-US"}, &enRaw); err == nil && strings.TrimSpace(enRaw.Biography) != "" {
			bio = strings.TrimSpace(enRaw.Biography)
		}
	}
	return &TMDBPersonDetail{
		ID:                 raw.ID,
		Name:               strings.TrimSpace(raw.Name),
		AlsoKnownAs:        raw.AlsoKnownAs,
		Biography:          bio,
		Birthday:           strings.TrimSpace(raw.Birthday),
		Deathday:           strings.TrimSpace(raw.Deathday),
		PlaceOfBirth:       strings.TrimSpace(raw.PlaceOfBirth),
		KnownForDepartment: strings.TrimSpace(raw.KnownForDepartment),
		ProfilePath:        c.fullPosterURL(raw.ProfilePath),
		Popularity:         raw.Popularity,
		Gender:             raw.Gender,
		IMDbID:             strings.TrimSpace(raw.IMDbID),
		Homepage:           strings.TrimSpace(raw.Homepage),
		Source:             SourceTMDB,
	}, nil
}

// GetPersonCredits 拉取 TMDB 人物参演/执导的影视作品列表（按评分与人气去重排序）。
func (c *TMDBClient) GetPersonCredits(ctx context.Context, personID int) ([]DiscoverItem, error) {
	if personID <= 0 {
		return nil, errors.New("人物 ID 必须大于 0")
	}
	var raw struct {
		Cast []tmdbListItem `json:"cast"`
		Crew []tmdbListItem `json:"crew"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("/person/%d/combined_credits", personID), map[string]string{"language": c.language}, &raw); err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	out := make([]DiscoverItem, 0, len(raw.Cast)+len(raw.Crew))
	appendItems := func(list []tmdbListItem) {
		for _, it := range list {
			if it.ID <= 0 {
				continue
			}
			if it.MediaType != "" && it.MediaType != "movie" && it.MediaType != "tv" {
				continue
			}
			key := it.MediaType + ":" + strconv.Itoa(it.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, c.listItemToDiscover(it, domain.MediaTypeUnknown, "person_credits"))
		}
	}
	appendItems(raw.Cast)
	appendItems(raw.Crew)
	// 按投票数与年份综合排序（热门代表作靠前）
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			scoreI := float64(out[i].VoteCount)*0.1 + out[i].VoteAverage*10
			scoreJ := float64(out[j].VoteCount)*0.1 + out[j].VoteAverage*10
			if scoreJ > scoreI {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	if len(out) > 48 {
		out = out[:48]
	}
	return out, nil
}

// SearchPersons 按关键词检索 TMDB 演职员人物列表（供顶栏人物搜索与 /browse/media/search?type=person）。
func (c *TMDBClient) SearchPersons(ctx context.Context, query string, page int) ([]TMDBPersonDetail, error) {
	kw := strings.TrimSpace(query)
	if kw == "" {
		return []TMDBPersonDetail{}, nil
	}
	if page <= 0 {
		page = 1
	}
	var raw struct {
		Results []struct {
			ID                 int      `json:"id"`
			Name               string   `json:"name"`
			OriginalName       string   `json:"original_name"`
			KnownForDepartment string   `json:"known_for_department"`
			ProfilePath        string   `json:"profile_path"`
			Popularity         float64  `json:"popularity"`
			Gender             int      `json:"gender"`
		} `json:"results"`
	}
	if err := c.getJSON(ctx, "/search/person", map[string]string{
		"query":    kw,
		"language": c.language,
		"page":     strconv.Itoa(page),
	}, &raw); err != nil {
		return nil, err
	}
	out := make([]TMDBPersonDetail, 0, len(raw.Results))
	for _, p := range raw.Results {
		var aliases []string
		if orig := strings.TrimSpace(p.OriginalName); orig != "" && orig != strings.TrimSpace(p.Name) {
			aliases = []string{orig}
		}
		out = append(out, TMDBPersonDetail{
			ID:                 p.ID,
			Name:               strings.TrimSpace(p.Name),
			AlsoKnownAs:        aliases,
			KnownForDepartment: strings.TrimSpace(p.KnownForDepartment),
			ProfilePath:        c.fullPosterURL(p.ProfilePath),
			Popularity:         p.Popularity,
			Gender:             p.Gender,
			Source:             SourceTMDB,
		})
	}
	return out, nil
}

// SearchCollections 按关键词检索 TMDB 电影合集列表（供 /browse/media/search?type=collection）。
func (c *TMDBClient) SearchCollections(ctx context.Context, query string, page int) ([]DiscoverItem, error) {
	kw := strings.TrimSpace(query)
	if kw == "" {
		return []DiscoverItem{}, nil
	}
	if page <= 0 {
		page = 1
	}
	var raw struct {
		Results []struct {
			ID           int    `json:"id"`
			Name         string `json:"name"`
			OriginalName string `json:"original_name"`
			Overview     string `json:"overview"`
			PosterPath   string `json:"poster_path"`
			BackdropPath string `json:"backdrop_path"`
		} `json:"results"`
	}
	if err := c.getJSON(ctx, "/search/collection", map[string]string{
		"query":    kw,
		"language": c.language,
		"page":     strconv.Itoa(page),
	}, &raw); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(raw.Results))
	for _, it := range raw.Results {
		out = append(out, DiscoverItem{
			Source:        SourceTMDB,
			Category:      "collection",
			Type:          domain.MediaTypeMovie,
			Title:         firstNonEmpty(it.Name, it.OriginalName),
			OriginalTitle: it.OriginalName,
			TMDBID:        it.ID,
			PosterPath:    c.fullPosterURL(it.PosterPath),
			BackdropPath:  c.fullBackdropURL(it.BackdropPath),
			Overview:      strings.TrimSpace(it.Overview),
		})
	}
	return out, nil
}
