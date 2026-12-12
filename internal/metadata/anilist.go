package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const defaultAniListEndpoint = "https://graphql.anilist.co"

// AniListConfig 配置 AniList GraphQL 客户端。
type AniListConfig struct {
	Endpoint   string
	HTTPClient *http.Client
}

// AniListClient 实现 AniList GraphQL 番剧检索、详情与季番榜单查询。
type AniListClient struct {
	endpoint string
	mu       sync.RWMutex
	client   *http.Client
}

// NewAniListClient 构造 AniList GraphQL 客户端。
func NewAniListClient(cfg AniListConfig) *AniListClient {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &AniListClient{
		endpoint: firstNonEmpty(cfg.Endpoint, defaultAniListEndpoint),
		client:   hc,
	}
}

// SetHTTPClient 并发安全地热替换 AniList HTTP 客户端（用于实时应用代理变更）。
func (c *AniListClient) SetHTTPClient(hc *http.Client) {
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

func (c *AniListClient) httpClientSnapshot() *http.Client {
	c.mu.RLock()
	hc := c.client
	c.mu.RUnlock()
	if hc == nil {
		return &http.Client{Timeout: 15 * time.Second}
	}
	return hc
}

type aniListMedia struct {
	ID     int    `json:"id"`
	IDMal  int    `json:"idMal"`
	Format string `json:"format"` // TV, MOVIE, OVA, ONA, SPECIAL
	Title  struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native"`
	} `json:"title"`
	Season       string `json:"season"`
	SeasonYear   int    `json:"seasonYear"`
	Episodes     int    `json:"episodes"`
	Duration     int    `json:"duration"`
	AverageScore int    `json:"averageScore"` // 0..100
	Popularity   int    `json:"popularity"`
	Description  string `json:"description"`
	Genres       []string `json:"genres"`
	StartDate    struct {
		Year  int `json:"year"`
		Month int `json:"month"`
		Day   int `json:"day"`
	} `json:"startDate"`
	CoverImage struct {
		ExtraLarge string `json:"extraLarge"`
		Large      string `json:"large"`
	} `json:"coverImage"`
	BannerImage    string `json:"bannerImage"`
	AiringSchedule struct {
		Nodes []struct {
			Episode  int   `json:"episode"`
			AiringAt int64 `json:"airingAt"`
		} `json:"nodes"`
	} `json:"airingSchedule"`
}

func (m aniListMedia) mediaType() domain.MediaType {
	if strings.EqualFold(m.Format, "MOVIE") {
		return domain.MediaTypeMovie
	}
	return domain.MediaTypeTV
}

func (m aniListMedia) releaseDate() string {
	if m.StartDate.Year <= 0 {
		return ""
	}
	if m.StartDate.Month > 0 && m.StartDate.Day > 0 {
		return fmt.Sprintf("%04d-%02d-%02d", m.StartDate.Year, m.StartDate.Month, m.StartDate.Day)
	}
	if m.StartDate.Month > 0 {
		return fmt.Sprintf("%04d-%02d", m.StartDate.Year, m.StartDate.Month)
	}
	return fmt.Sprintf("%04d", m.StartDate.Year)
}

func (m aniListMedia) yearStr() string {
	if m.StartDate.Year > 0 {
		return fmt.Sprintf("%04d", m.StartDate.Year)
	}
	if m.SeasonYear > 0 {
		return fmt.Sprintf("%04d", m.SeasonYear)
	}
	return ""
}

func (m aniListMedia) toDiscoverItem(category string, rank int) DiscoverItem {
	alts := dedupeStrings([]string{m.Title.Romaji, m.Title.English, m.Title.Native})
	return DiscoverItem{
		Source:        SourceAniList,
		Category:      category,
		Type:          m.mediaType(),
		Title:         firstNonEmpty(m.Title.Native, m.Title.English, m.Title.Romaji),
		OriginalTitle: firstNonEmpty(m.Title.Native, m.Title.Romaji),
		EnTitle:       firstNonEmpty(m.Title.English, m.Title.Romaji),
		AltTitles:     alts,
		Year:          m.yearStr(),
		AniListID:     m.ID,
		PosterPath:    firstNonEmpty(m.CoverImage.ExtraLarge, m.CoverImage.Large),
		BackdropPath:  strings.TrimSpace(m.BannerImage),
		Overview:      strings.TrimSpace(m.Description),
		VoteAverage:   float64(m.AverageScore) / 10.0,
		VoteCount:     m.Popularity,
		ReleaseDate:   m.releaseDate(),
		Genres:        dedupeStrings(m.Genres),
		Rank:          rank,
		Extra: map[string]any{
			"mal_id":      m.IDMal,
			"format":      m.Format,
			"season":      m.Season,
			"season_year": m.SeasonYear,
			"episodes":    m.Episodes,
		},
	}
}

func (c *AniListClient) queryGraphQL(ctx context.Context, query string, variables map[string]any, dest any) error {
	payload, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return errors.New("AniList GraphQL 请求序列化失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return errors.New("AniList GraphQL 请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClientSnapshot().Do(req)
	if err != nil {
		return errors.New("AniList GraphQL 连接失败")
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return errors.New("AniList GraphQL 读取响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("AniList HTTP %d", resp.StatusCode)
	}

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return errors.New("AniList GraphQL 响应解析失败")
	}
	if len(envelope.Errors) > 0 {
		return fmt.Errorf("AniList GraphQL 错误: %s", envelope.Errors[0].Message)
	}
	if err := json.Unmarshal(envelope.Data, dest); err != nil {
		return errors.New("AniList GraphQL data 解码失败")
	}
	return nil
}

const aniListMediaFields = `
id idMal format season seasonYear episodes duration averageScore popularity description(asHtml: false) genres
title { romaji english native }
startDate { year month day }
coverImage { extraLarge large }
bannerImage
`

// SearchAnime 按关键词检索 AniList 番剧。
func (c *AniListClient) SearchAnime(ctx context.Context, keyword string, page, perPage int) ([]DiscoverItem, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	if page <= 0 {
		page = 1
	}
	if perPage <= 0 {
		perPage = 10
	}
	query := `query ($search: String, $page: Int, $perPage: Int) {
		Page(page: $page, perPage: $perPage) {
			media(search: $search, type: ANIME, sort: SEARCH_MATCH) {` + aniListMediaFields + `}
		}
	}`
	var data struct {
		Page struct {
			Media []aniListMedia `json:"media"`
		} `json:"Page"`
	}
	if err := c.queryGraphQL(ctx, query, map[string]any{
		"search":  kw,
		"page":    page,
		"perPage": perPage,
	}, &data); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(data.Page.Media))
	for i, m := range data.Page.Media {
		out = append(out, m.toDiscoverItem("search", i+1))
	}
	return out, nil
}

// GetMedia 获取 AniList 单条番剧详情及播出日程（airingSchedule）。
func (c *AniListClient) GetMedia(ctx context.Context, aniListID int) (*domain.MediaInfo, []EpisodeAirInfo, error) {
	if aniListID <= 0 {
		return nil, nil, errors.New("AniList ID 必须大于 0")
	}
	query := `query ($id: Int) {
		Media(id: $id, type: ANIME) {` + aniListMediaFields + `
			airingSchedule(perPage: 50) {
				nodes { episode airingAt }
			}
		}
	}`
	var data struct {
		Media *aniListMedia `json:"Media"`
	}
	if err := c.queryGraphQL(ctx, query, map[string]any{"id": aniListID}, &data); err != nil {
		return nil, nil, err
	}
	if data.Media == nil || data.Media.ID == 0 {
		return nil, nil, errors.New("AniList 未找到指定番剧")
	}
	m := data.Media
	info := &domain.MediaInfo{
		Source:           SourceAniList,
		Type:             m.mediaType(),
		Title:            firstNonEmpty(m.Title.Native, m.Title.English, m.Title.Romaji),
		EnTitle:          firstNonEmpty(m.Title.English, m.Title.Romaji),
		OriginalTitle:    firstNonEmpty(m.Title.Native, m.Title.Romaji),
		Year:             m.yearStr(),
		Overview:         strings.TrimSpace(m.Description),
		PosterPath:       firstNonEmpty(m.CoverImage.ExtraLarge, m.CoverImage.Large),
		BackdropPath:     strings.TrimSpace(m.BannerImage),
		VoteAverage:      float64(m.AverageScore) / 10.0,
		NumberOfEpisodes: m.Episodes,
		Genres:           dedupeStrings(m.Genres),
		ReleaseDate:      m.releaseDate(),
		Runtime:          m.Duration,
		Extra: map[string]any{
			"anilist_id":  m.ID,
			"mal_id":      m.IDMal,
			"format":      m.Format,
			"season":      m.Season,
			"season_year": m.SeasonYear,
		},
	}

	cal := make([]EpisodeAirInfo, 0, len(m.AiringSchedule.Nodes))
	for _, node := range m.AiringSchedule.Nodes {
		airDate := ""
		if node.AiringAt > 0 {
			airDate = time.Unix(node.AiringAt, 0).UTC().Format("2006-01-02")
		}
		cal = append(cal, EpisodeAirInfo{
			Season:        1,
			Episode:       node.Episode,
			AbsoluteIndex: node.Episode,
			AirDate:       airDate,
			Runtime:       m.Duration,
			Source:        SourceAniList,
		})
	}
	return info, cal, nil
}

// GetSeasonChart 获取 AniList 季番榜单（season: WINTER/SPRING/SUMMER/FALL；sort 默认 POPULARITY_DESC）。
func (c *AniListClient) GetSeasonChart(ctx context.Context, season string, seasonYear int, sortBy string, page, perPage int) ([]DiscoverItem, error) {
	if page <= 0 {
		page = 1
	}
	if perPage <= 0 {
		perPage = 20
	}
	normSeason := strings.ToUpper(strings.TrimSpace(season))
	if normSeason == "" {
		normSeason = currentAnimeSeason(time.Now())
	}
	if seasonYear <= 0 {
		seasonYear = time.Now().Year()
	}
	normSort := strings.ToUpper(strings.TrimSpace(sortBy))
	if normSort == "" {
		normSort = "POPULARITY_DESC"
	}

	query := `query ($season: MediaSeason, $seasonYear: Int, $sort: [MediaSort], $page: Int, $perPage: Int) {
		Page(page: $page, perPage: $perPage) {
			media(season: $season, seasonYear: $seasonYear, type: ANIME, sort: $sort) {` + aniListMediaFields + `}
		}
	}`
	var data struct {
		Page struct {
			Media []aniListMedia `json:"media"`
		} `json:"Page"`
	}
	if err := c.queryGraphQL(ctx, query, map[string]any{
		"season":     normSeason,
		"seasonYear": seasonYear,
		"sort":       []string{normSort},
		"page":       page,
		"perPage":    perPage,
	}, &data); err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(data.Page.Media))
	for i, m := range data.Page.Media {
		out = append(out, m.toDiscoverItem("season", (page-1)*perPage+i+1))
	}
	return out, nil
}

func currentAnimeSeason(t time.Time) string {
	switch t.Month() {
	case time.January, time.February, time.March:
		return "WINTER"
	case time.April, time.May, time.June:
		return "SPRING"
	case time.July, time.August, time.September:
		return "SUMMER"
	default:
		return "FALL"
	}
}
