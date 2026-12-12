package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	defaultTVDBBaseURL  = "https://api4.thetvdb.com/v4"
	defaultTVDBTokenTTL = 25 * 24 * time.Hour
)

// TVDBConfig 配置 TVDB v4 API 客户端。
type TVDBConfig struct {
	APIKey     string
	PIN        string
	BaseURL    string
	TokenTTL   time.Duration
	HTTPClient *http.Client
}

// TVDBClient 实现 TVDB v4 JWT 登录缓存、剧集详情与分集播出日历查询。
type TVDBClient struct {
	apiKey   string
	pin      string
	baseURL  string
	tokenTTL time.Duration
	client   *http.Client

	mu        sync.Mutex
	jwtToken  string
	expiresAt time.Time
}

// NewTVDBClient 构造 TVDB v4 客户端。
func NewTVDBClient(cfg TVDBConfig) *TVDBClient {
	base := strings.TrimRight(firstNonEmpty(cfg.BaseURL, defaultTVDBBaseURL), "/")
	ttl := cfg.TokenTTL
	if ttl <= 0 {
		ttl = defaultTVDBTokenTTL
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	return &TVDBClient{
		apiKey:   strings.TrimSpace(cfg.APIKey),
		pin:      strings.TrimSpace(cfg.PIN),
		baseURL:  base,
		tokenTTL: ttl,
		client:   hc,
	}
}

// IsConfigured 返回 TVDB API Key 是否已配置。
func (c *TVDBClient) IsConfigured() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apiKey != ""
}

// SetAPIKey 并发安全地热更新 TVDB v4 API Key 并清空旧 JWT 缓存。
func (c *TVDBClient) SetAPIKey(apiKey string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.apiKey = strings.TrimSpace(apiKey)
	c.jwtToken = ""
	c.expiresAt = time.Time{}
	c.mu.Unlock()
}

// SetHTTPClient 并发安全地热替换 TVDB HTTP 客户端（用于实时应用代理变更）。
func (c *TVDBClient) SetHTTPClient(hc *http.Client) {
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

func (c *TVDBClient) httpClientSnapshot() *http.Client {
	c.mu.Lock()
	hc := c.client
	c.mu.Unlock()
	if hc == nil {
		return &http.Client{Timeout: 20 * time.Second}
	}
	return hc
}

func (c *TVDBClient) ensureToken(ctx context.Context, forceRefresh bool) (string, error) {
	if !c.IsConfigured() {
		return "", errors.New("TVDB API Key 未配置")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.apiKey == "" {
		return "", errors.New("TVDB API Key 未配置")
	}
	if !forceRefresh && c.jwtToken != "" && time.Now().Before(c.expiresAt) {
		return c.jwtToken, nil
	}

	bodyMap := map[string]string{"apikey": c.apiKey}
	if c.pin != "" {
		bodyMap["pin"] = c.pin
	}
	rawReq, err := json.Marshal(bodyMap)
	if err != nil {
		return "", errors.New("TVDB 登录请求序列化失败")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/login", bytes.NewReader(rawReq))
	if err != nil {
		return "", errors.New("TVDB 登录请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	// token 已持有 c.mu.Lock()，直接读取当前 c.client 避免锁重入
	cli := c.client
	if cli == nil {
		cli = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return "", errors.New("TVDB 登录请求连接失败")
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", errors.New("TVDB 读取登录响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("TVDB 登录失败: HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Status string `json:"status"`
		Data   struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil || strings.TrimSpace(parsed.Data.Token) == "" {
		return "", errors.New("TVDB 登录响应缺少有效 JWT token")
	}
	c.jwtToken = strings.TrimSpace(parsed.Data.Token)
	c.expiresAt = time.Now().Add(c.tokenTTL)
	return c.jwtToken, nil
}

func (c *TVDBClient) getJSON(ctx context.Context, reqPath string, query url.Values, dest any) error {
	didRefresh := false
	for {
		tok, err := c.ensureToken(ctx, didRefresh)
		if err != nil {
			return err
		}
		fullURL := c.baseURL + "/" + strings.TrimLeft(reqPath, "/")
		if len(query) > 0 {
			fullURL += "?" + query.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
		if err != nil {
			return errors.New("TVDB 构造请求失败")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")

		resp, err := c.httpClientSnapshot().Do(req)
		if err != nil {
			return fmt.Errorf("TVDB 请求失败: %s", reqPath)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return fmt.Errorf("TVDB 读取响应失败: %s", reqPath)
		}

		if resp.StatusCode == http.StatusUnauthorized && !didRefresh {
			didRefresh = true
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("TVDB HTTP %d (%s)", resp.StatusCode, reqPath)
		}
		if err := json.Unmarshal(body, dest); err != nil {
			return fmt.Errorf("TVDB 解析 JSON 失败 (%s)", reqPath)
		}
		return nil
	}
}

// GetSeriesExtended 获取 TVDB 剧集扩展详情并映射为标准 domain.MediaInfo。
func (c *TVDBClient) GetSeriesExtended(ctx context.Context, tvdbID string) (*domain.MediaInfo, error) {
	id := strings.TrimSpace(tvdbID)
	if id == "" {
		return nil, errors.New("TVDB ID 不能为空")
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			ID               int     `json:"id"`
			Name             string  `json:"name"`
			Image            string  `json:"image"`
			FirstAired       string  `json:"firstAired"`
			Overview         string  `json:"overview"`
			Score            float64 `json:"score"`
			OriginalLanguage string  `json:"originalLanguage"`
			AverageRuntime   int     `json:"averageRuntime"`
			Genres           []struct {
				Name string `json:"name"`
			} `json:"genres"`
			RemoteIDs []struct {
				ID         string `json:"id"`
				SourceName string `json:"sourceName"`
			} `json:"remoteIds"`
			Translations struct {
				NameTranslations []struct {
					Language string `json:"language"`
					Name     string `json:"name"`
				} `json:"nameTranslations"`
				OverviewTranslations []struct {
					Language string `json:"language"`
					Overview string `json:"overview"`
				} `json:"overviewTranslations"`
			} `json:"translations"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, "/series/"+url.PathEscape(id)+"/extended", url.Values{"meta": {"translations"}}, &resp); err != nil {
		return nil, err
	}

	d := resp.Data
	title := strings.TrimSpace(d.Name)
	overview := strings.TrimSpace(d.Overview)
	enTitle := ""
	if isASCII(title) {
		enTitle = title
	}
	for _, tr := range d.Translations.NameTranslations {
		lang := strings.ToLower(strings.TrimSpace(tr.Language))
		if (lang == "zho" || lang == "zh" || lang == "zht") && strings.TrimSpace(tr.Name) != "" {
			title = strings.TrimSpace(tr.Name)
			break
		}
		if lang == "eng" && enTitle == "" && strings.TrimSpace(tr.Name) != "" {
			enTitle = strings.TrimSpace(tr.Name)
		}
	}
	for _, tr := range d.Translations.OverviewTranslations {
		lang := strings.ToLower(strings.TrimSpace(tr.Language))
		if (lang == "zho" || lang == "zh") && strings.TrimSpace(tr.Overview) != "" {
			overview = strings.TrimSpace(tr.Overview)
			break
		}
	}

	var imdbID string
	var tmdbID int
	for _, rid := range d.RemoteIDs {
		src := strings.ToLower(strings.TrimSpace(rid.SourceName))
		switch {
		case src == "imdb" || strings.HasPrefix(rid.ID, "tt"):
			if imdbID == "" {
				imdbID = strings.TrimSpace(rid.ID)
			}
		case strings.Contains(src, "themoviedb") || src == "tmdb":
			if n, err := strconv.Atoi(strings.TrimSpace(rid.ID)); err == nil && n > 0 {
				tmdbID = n
			}
		}
	}

	genres := make([]string, 0, len(d.Genres))
	for _, g := range d.Genres {
		if name := strings.TrimSpace(g.Name); name != "" {
			genres = append(genres, name)
		}
	}

	return &domain.MediaInfo{
		Source:           SourceTVDB,
		Type:             domain.MediaTypeTV,
		Title:            title,
		EnTitle:          enTitle,
		OriginalTitle:    strings.TrimSpace(d.Name),
		OriginalLanguage: d.OriginalLanguage,
		Year:             extractYearStr(d.FirstAired),
		TMDBID:           tmdbID,
		IMDBID:           imdbID,
		TVDBID:           strconv.Itoa(d.ID),
		Overview:         overview,
		PosterPath:       strings.TrimSpace(d.Image),
		VoteAverage:      d.Score,
		Genres:           genres,
		ReleaseDate:      strings.TrimSpace(d.FirstAired),
		Runtime:          d.AverageRuntime,
	}, nil
}

// GetSeriesEpisodesCalendar 查询 TVDB 剧集分集播出日历（seasonType 默认 "default"）。
func (c *TVDBClient) GetSeriesEpisodesCalendar(ctx context.Context, tvdbID string, seasonType string, page int) ([]EpisodeAirInfo, error) {
	id := strings.TrimSpace(tvdbID)
	if id == "" {
		return nil, errors.New("TVDB ID 不能为空")
	}
	st := strings.TrimSpace(seasonType)
	if st == "" {
		st = "default"
	}
	if page < 0 {
		page = 0
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			Episodes []struct {
				SeasonNumber   int    `json:"seasonNumber"`
				Number         int    `json:"number"`
				AbsoluteNumber int    `json:"absoluteNumber"`
				Name           string `json:"name"`
				Overview       string `json:"overview"`
				Aired          string `json:"aired"`
				Runtime        int    `json:"runtime"`
				Image          string `json:"image"`
			} `json:"episodes"`
		} `json:"data"`
	}
	q := url.Values{"page": {strconv.Itoa(page)}}
	if err := c.getJSON(ctx, fmt.Sprintf("/series/%s/episodes/%s", url.PathEscape(id), url.PathEscape(st)), q, &resp); err != nil {
		return nil, err
	}
	out := make([]EpisodeAirInfo, 0, len(resp.Data.Episodes))
	for _, ep := range resp.Data.Episodes {
		out = append(out, EpisodeAirInfo{
			Season:        ep.SeasonNumber,
			Episode:       ep.Number,
			AbsoluteIndex: ep.AbsoluteNumber,
			Name:          strings.TrimSpace(ep.Name),
			Overview:      strings.TrimSpace(ep.Overview),
			AirDate:       strings.TrimSpace(ep.Aired),
			Runtime:       ep.Runtime,
			StillPath:     strings.TrimSpace(ep.Image),
			Source:        SourceTVDB,
		})
	}
	return out, nil
}

// Search 检索 TVDB 剧集或电影条目。
func (c *TVDBClient) Search(ctx context.Context, query string, mediaType domain.MediaType) ([]DiscoverItem, error) {
	kw := strings.TrimSpace(query)
	if kw == "" {
		return nil, nil
	}
	q := url.Values{"query": {kw}}
	switch mediaType {
	case domain.MediaTypeMovie:
		q.Set("type", "movie")
	case domain.MediaTypeTV:
		q.Set("type", "series")
	}
	var resp struct {
		Data []struct {
			TVDBID       string            `json:"tvdb_id"`
			ObjectID     string            `json:"objectID"`
			Name         string            `json:"name"`
			Type         string            `json:"type"`
			Year         string            `json:"year"`
			FirstAirTime string            `json:"first_air_time"`
			ImageURL     string            `json:"image_url"`
			Overview     string            `json:"overview"`
			Translations map[string]string `json:"translations"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, "/search", q, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Data))
	for _, item := range resp.Data {
		mt := domain.MediaTypeTV
		if strings.EqualFold(item.Type, "movie") {
			mt = domain.MediaTypeMovie
		}
		title := firstNonEmpty(item.Translations["zho"], item.Translations["zh"], item.Name)
		out = append(out, DiscoverItem{
			Source:        SourceTVDB,
			Category:      "search",
			Type:          mt,
			Title:         title,
			OriginalTitle: strings.TrimSpace(item.Name),
			Year:          firstNonEmpty(extractYearStr(item.Year), extractYearStr(item.FirstAirTime)),
			TVDBID:        strings.TrimSpace(item.TVDBID),
			PosterPath:    strings.TrimSpace(item.ImageURL),
			Overview:      strings.TrimSpace(item.Overview),
			ReleaseDate:   strings.TrimSpace(item.FirstAirTime),
		})
	}
	return out, nil
}
