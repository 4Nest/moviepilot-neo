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
	defaultBangumiBaseURL = "https://api.bgm.tv"
	defaultBangumiUA      = "MoviePilot-Neo-Go/2.0 (https://github.com/4Nest/moviepilot-neo-go)"
)

// BangumiConfig 配置 Bangumi API v0 客户端。
type BangumiConfig struct {
	BaseURL     string
	AccessToken string
	UserAgent   string
	HTTPClient  *http.Client
}

// BangumiCalendarDay 表示 Bangumi 每日放送的单个星期日历分组。
type BangumiCalendarDay struct {
	WeekdayID   int            `json:"weekday_id"` // 1..7 (周一..周日)
	WeekdayCN   string         `json:"weekday_cn"`
	WeekdayEN   string         `json:"weekday_en"`
	WeekdayJA   string         `json:"weekday_ja"`
	Items       []DiscoverItem `json:"items"`
}

// BangumiClient 实现 Bangumi API v0 搜索、条目详情、分集 airdate 日历与每日放送查询。
type BangumiClient struct {
	baseURL string
	token   string
	ua      string
	mu      sync.RWMutex
	client  *http.Client
}

// NewBangumiClient 构造 Bangumi API v0 客户端。
func NewBangumiClient(cfg BangumiConfig) *BangumiClient {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &BangumiClient{
		baseURL: strings.TrimRight(firstNonEmpty(cfg.BaseURL, defaultBangumiBaseURL), "/"),
		token:   strings.TrimSpace(cfg.AccessToken),
		ua:      firstNonEmpty(cfg.UserAgent, defaultBangumiUA),
		client:  hc,
	}
}

// SetHTTPClient 并发安全地热替换 Bangumi HTTP 客户端（用于实时应用代理变更）。
func (c *BangumiClient) SetHTTPClient(hc *http.Client) {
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

func (c *BangumiClient) httpClientSnapshot() *http.Client {
	c.mu.RLock()
	hc := c.client
	c.mu.RUnlock()
	if hc == nil {
		return &http.Client{Timeout: 15 * time.Second}
	}
	return hc
}

func (c *BangumiClient) doJSON(ctx context.Context, method, reqPath string, query url.Values, bodyObj any, dest any) error {
	fullURL := c.baseURL + "/" + strings.TrimLeft(reqPath, "/")
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}
	var bodyReader io.Reader
	if bodyObj != nil {
		raw, err := json.Marshal(bodyObj)
		if err != nil {
			return errors.New("Bangumi 请求序列化失败")
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return errors.New("Bangumi 请求构造失败")
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "application/json")
	if bodyObj != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.httpClientSnapshot().Do(req)
	if err != nil {
		return fmt.Errorf("Bangumi 请求失败: %s", reqPath)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("Bangumi 读取响应失败: %s", reqPath)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Bangumi HTTP %d (%s)", resp.StatusCode, reqPath)
	}
	if err := json.Unmarshal(rawResp, dest); err != nil {
		return fmt.Errorf("Bangumi JSON 解析失败 (%s)", reqPath)
	}
	return nil
}

type bgmImages struct {
	Large  string `json:"large"`
	Common string `json:"common"`
	Medium string `json:"medium"`
}

func (b bgmImages) best() string {
	return firstNonEmpty(b.Large, b.Common, b.Medium)
}

type bgmSubject struct {
	ID            int       `json:"id"`
	Type          int       `json:"type"` // 2=Anime, 6=Real
	Name          string    `json:"name"`
	NameCN        string    `json:"name_cn"`
	Summary       string    `json:"summary"`
	Date          string    `json:"date"`
	AirDate       string    `json:"air_date"`
	Eps           int       `json:"eps"`
	TotalEpisodes int       `json:"total_episodes"`
	Platform      string    `json:"platform"`
	Images        bgmImages `json:"images"`
	Rating        struct {
		Score float64 `json:"score"`
		Total int     `json:"total"`
		Rank  int     `json:"rank"`
	} `json:"rating"`
	Tags []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	} `json:"tags"`
}

func bgmMediaType(sub bgmSubject) domain.MediaType {
	plat := strings.ToLower(strings.TrimSpace(sub.Platform))
	if plat == "剧场版" || plat == "movie" {
		return domain.MediaTypeMovie
	}
	return domain.MediaTypeTV
}

// SearchSubjects 使用 Bangumi API v0 POST /v0/search/subjects 检索番剧/剧集。
func (c *BangumiClient) SearchSubjects(ctx context.Context, keyword string, subjectTypes []int, limit, offset int) ([]DiscoverItem, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if len(subjectTypes) == 0 {
		subjectTypes = []int{2} // 默认动画
	}
	reqBody := map[string]any{
		"keyword": kw,
		"filter": map[string]any{
			"type": subjectTypes,
		},
	}
	q := url.Values{
		"limit":  {strconv.Itoa(limit)},
		"offset": {strconv.Itoa(max(0, offset))},
	}
	var resp struct {
		Data []bgmSubject `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v0/search/subjects", q, reqBody, &resp); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(resp.Data))
	for _, s := range resp.Data {
		rel := firstNonEmpty(s.Date, s.AirDate)
		out = append(out, DiscoverItem{
			Source:        SourceBangumi,
			Category:      "search",
			Type:          bgmMediaType(s),
			Title:         firstNonEmpty(s.NameCN, s.Name),
			OriginalTitle: strings.TrimSpace(s.Name),
			Year:          extractYearStr(rel),
			BangumiID:     s.ID,
			PosterPath:    s.Images.best(),
			Overview:      strings.TrimSpace(s.Summary),
			VoteAverage:   s.Rating.Score,
			VoteCount:     s.Rating.Total,
			ReleaseDate:   rel,
			Rank:          s.Rating.Rank,
		})
	}
	return out, nil
}

// GetSubject 拉取 Bangumi API v0 条目详情并映射为 domain.MediaInfo。
func (c *BangumiClient) GetSubject(ctx context.Context, subjectID int) (*domain.MediaInfo, error) {
	if subjectID <= 0 {
		return nil, errors.New("Bangumi subject_id 必须大于 0")
	}
	var s bgmSubject
	if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/v0/subjects/%d", subjectID), nil, nil, &s); err != nil {
		return nil, err
	}
	rel := firstNonEmpty(s.Date, s.AirDate)
	eps := s.TotalEpisodes
	if eps <= 0 {
		eps = s.Eps
	}
	genres := make([]string, 0, min(6, len(s.Tags)))
	for _, t := range s.Tags {
		if name := strings.TrimSpace(t.Name); name != "" {
			genres = append(genres, name)
			if len(genres) >= 6 {
				break
			}
		}
	}
	return &domain.MediaInfo{
		Source:           SourceBangumi,
		Type:             bgmMediaType(s),
		Title:            firstNonEmpty(s.NameCN, s.Name),
		OriginalTitle:    strings.TrimSpace(s.Name),
		Year:             extractYearStr(rel),
		BangumiID:        s.ID,
		Overview:         strings.TrimSpace(s.Summary),
		PosterPath:       s.Images.best(),
		VoteAverage:      s.Rating.Score,
		NumberOfEpisodes: eps,
		Genres:           genres,
		ReleaseDate:      rel,
		Extra: map[string]any{
			"platform":     s.Platform,
			"bangumi_rank": s.Rating.Rank,
		},
	}, nil
}

// GetEpisodesCalendar 查询 Bangumi v0 分集列表（epType: 0=本篇, 1=SP, -1=全部）并提取单集 airdate 播出日历。
func (c *BangumiClient) GetEpisodesCalendar(ctx context.Context, subjectID int, epType int, limit, offset int) ([]EpisodeAirInfo, error) {
	if subjectID <= 0 {
		return nil, errors.New("Bangumi subject_id 必须大于 0")
	}
	if limit <= 0 {
		limit = 100
	}
	q := url.Values{
		"subject_id": {strconv.Itoa(subjectID)},
		"limit":      {strconv.Itoa(limit)},
		"offset":     {strconv.Itoa(max(0, offset))},
	}
	if epType >= 0 {
		q.Set("type", strconv.Itoa(epType))
	}
	var resp struct {
		Data []struct {
			ID       int     `json:"id"`
			Type     int     `json:"type"`
			Name     string  `json:"name"`
			NameCN   string  `json:"name_cn"`
			Sort     float64 `json:"sort"`
			Ep       float64 `json:"ep"`
			AirDate  string  `json:"airdate"`
			Duration string  `json:"duration"`
			Desc     string  `json:"desc"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v0/episodes", q, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]EpisodeAirInfo, 0, len(resp.Data))
	for _, ep := range resp.Data {
		season := 1
		if ep.Type == 1 {
			season = 0 // SP 归入第 0 季
		}
		epNum := int(ep.Ep)
		if epNum <= 0 {
			epNum = int(ep.Sort)
		}
		out = append(out, EpisodeAirInfo{
			Season:        season,
			Episode:       epNum,
			AbsoluteIndex: int(ep.Sort),
			Name:          firstNonEmpty(ep.NameCN, ep.Name),
			OriginalName:  strings.TrimSpace(ep.Name),
			Overview:      strings.TrimSpace(ep.Desc),
			AirDate:       strings.TrimSpace(ep.AirDate),
			Source:        SourceBangumi,
		})
	}
	return out, nil
}

// GetDailyCalendar 获取 Bangumi 每日放送日历（周一至周日）。
func (c *BangumiClient) GetDailyCalendar(ctx context.Context) ([]BangumiCalendarDay, error) {
	var raw []struct {
		Weekday struct {
			ID int    `json:"id"`
			EN string `json:"en"`
			CN string `json:"cn"`
			JA string `json:"ja"`
		} `json:"weekday"`
		Items []bgmSubject `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/calendar", nil, nil, &raw); err != nil {
		return nil, err
	}
	days := make([]BangumiCalendarDay, 0, len(raw))
	for _, day := range raw {
		items := make([]DiscoverItem, 0, len(day.Items))
		for idx, s := range day.Items {
			rel := firstNonEmpty(s.AirDate, s.Date)
			items = append(items, DiscoverItem{
				Source:        SourceBangumi,
				Category:      "calendar",
				Type:          bgmMediaType(s),
				Title:         firstNonEmpty(s.NameCN, s.Name),
				OriginalTitle: strings.TrimSpace(s.Name),
				Year:          extractYearStr(rel),
				BangumiID:     s.ID,
				PosterPath:    s.Images.best(),
				Overview:      strings.TrimSpace(s.Summary),
				VoteAverage:   s.Rating.Score,
				VoteCount:     s.Rating.Total,
				Genres:        []string{"动画"},
				ReleaseDate:   rel,
				Rank:          idx + 1,
				Extra: map[string]any{
					"weekday_id": day.Weekday.ID,
					"weekday_cn": day.Weekday.CN,
				},
			})
		}
		days = append(days, BangumiCalendarDay{
			WeekdayID: day.Weekday.ID,
			WeekdayCN: day.Weekday.CN,
			WeekdayEN: day.Weekday.EN,
			WeekdayJA: day.Weekday.JA,
			Items:     items,
		})
	}
	return days, nil
}
