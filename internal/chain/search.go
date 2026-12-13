package chain

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

// SearchChainParams 定义聚合搜索入参（支持媒体身份多关键词自动扩展与 L1-L3 过滤）。
type SearchChainParams struct {
	Keywords          []string
	Media             *domain.MediaInfo
	MediaType         domain.MediaType
	Season            *int
	Episode           *int
	Category          string
	SiteIDs            []int64
	FilterProfileName  string
	FilterProfileNames []string
	MediaCategory      string
	DisableFilter      bool
	PreserveOrder      bool
	MaxPagesPerSite   int
	MaxConcurrency    int
	SearchIMDBID      bool
}

// SearchChain 编排多站并发 SSE 聚合搜索、关键词构造与 L1-L3 规则打分账单输出。
type SearchChain struct {
	siteChain  *SiteChain
	engine     *indexer.SearchEngine
	recognizer domain.MediaRecognizer
	filter     domain.TorrentFilter
	logger     *slog.Logger
}

// SetLogger 注入搜索板块结构化日志记录器。
func (c *SearchChain) SetLogger(l *slog.Logger) {
	c.logger = l
}

// NewSearchChain 创建 SearchChain 实例。
func NewSearchChain(
	siteChain *SiteChain,
	engine *indexer.SearchEngine,
	recognizer domain.MediaRecognizer,
	filter domain.TorrentFilter,
) *SearchChain {
	return &SearchChain{
		siteChain:  siteChain,
		engine:     engine,
		recognizer: recognizer,
		filter:     filter,
	}
}

// SearchStream 执行聚合搜索并实时回调 SSE 事件（progress -> append -> replace -> done）。
func (c *SearchChain) SearchStream(ctx context.Context, params SearchChainParams, emit func(indexer.SearchSSEEvent)) ([]indexer.SearchResultItem, error) {
	if c.engine == nil || c.siteChain == nil {
		return nil, nil
	}
	sites, err := c.siteChain.ResolveActiveSites(ctx, params.SiteIDs)
	if err != nil {
		if c.logger != nil {
			c.logger.WarnContext(ctx, "解析可用搜索站点失败", "error", err.Error())
		}
		return nil, err
	}
	keywords := buildSearchKeywords(params)
	mtype := params.MediaType
	var expectedTMDB int
	var expectedIMDB string
	if params.Media != nil {
		if mtype == "" {
			mtype = params.Media.Type
		}
		expectedTMDB = params.Media.TMDBID
		expectedIMDB = params.Media.IMDBID
	}

	startAt := time.Now()
	if c.logger != nil {
		siteNames := make([]string, 0, len(sites))
		for _, st := range sites {
			if st != nil {
				siteNames = append(siteNames, st.Def.Name)
			}
		}
		seasonVal := 0
		if params.Season != nil {
			seasonVal = *params.Season
		}
		c.logger.DebugContext(ctx, "开始多站聚合搜索",
			"keywords", strings.Join(keywords, ", "),
			"media_type", string(mtype),
			"season", seasonVal,
			"site_count", len(sites),
			"sites", strings.Join(siteNames, ", "),
			"filter_profile", params.FilterProfileName,
		)
	}

	mediaCat := strings.TrimSpace(params.MediaCategory)
	if mediaCat == "" && params.Media != nil {
		mediaCat = strings.TrimSpace(params.Media.Category)
	}
	req := indexer.SearchRequest{
		Keywords:           keywords,
		MediaType:          mtype,
		Category:           params.Category,
		MediaCategory:      mediaCat,
		Sites:              sites,
		MaxPagesPerSite:    params.MaxPagesPerSite,
		MaxConcurrency:     params.MaxConcurrency,
		FilterProfileName:  params.FilterProfileName,
		FilterProfileNames: params.FilterProfileNames,
		DisableFilter:      params.DisableFilter,
		PreserveOrder:      params.PreserveOrder,
		RequireSeason:     params.Season,
		RequireEpisode:    params.Episode,
		ExpectedTMDBID:    expectedTMDB,
		ExpectedIMDBID:    expectedIMDB,
		ExpectedMedia:     params.Media,
		Recognizer:        c.recognizer,
		Filter:            c.filter,
	}
	items := c.engine.Search(ctx, req, emit)
	if c.logger != nil && !c.engine.HasLogger() {
		c.logger.InfoContext(ctx, "多站聚合搜索完成",
			"keywords", strings.Join(keywords, ", "),
			"site_count", len(sites),
			"count", len(items),
			"span_ms", time.Since(startAt).Milliseconds(),
		)
	}
	return items, nil
}

func buildSearchKeywords(params SearchChainParams) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(s string) {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return
		}
		low := strings.ToLower(trimmed)
		if _, dup := seen[low]; dup {
			return
		}
		seen[low] = struct{}{}
		out = append(out, trimmed)
	}
	if params.SearchIMDBID && params.Media != nil && params.Media.IMDBID != "" {
		add(params.Media.IMDBID)
	}
	for _, kw := range params.Keywords {
		low := strings.ToLower(strings.TrimSpace(kw))
		// 若已展开 Media，丢弃字面 mediaid 前缀（如 tmdb:37205 / douban:123），避免把 ID 字面串发给 PT 站
		if params.Media != nil && (strings.HasPrefix(low, "themoviedb:") || strings.HasPrefix(low, "tmdb:") || strings.HasPrefix(low, "douban:") || strings.HasPrefix(low, "bangumi:") || strings.HasPrefix(low, "anilist:")) {
			continue
		}
		add(kw)
	}
	if params.Media != nil {
		add(params.Media.Title)
		add(params.Media.EnTitle)
		add(params.Media.OriginalTitle)
		if params.Media.IMDBID != "" {
			add(params.Media.IMDBID)
		}
	}
	// 追加去标点变体作为兜底（如 TMDB "Vivy -Fluorite Eye's Song-" / "Re：从零" -> "Vivy Fluorite Eye's Song"），命中主词后自动早停不会多发请求
	baseSnapshot := append([]string(nil), out...)
	for _, kw := range baseSnapshot {
		if strings.HasPrefix(strings.ToLower(kw), "tt") {
			continue
		}
		cleaned := cleanSearchPunctuationFallback(kw)
		if cleaned != "" && cleaned != kw {
			add(cleaned)
		}
	}
	return out
}

func cleanSearchPunctuationFallback(s string) string {
	r := strings.NewReplacer("—", " ", "–", " ", "-", " ", "：", " ", ":", " ", "·", " ", "～", " ", "~", " ")
	return strings.Join(strings.Fields(r.Replace(strings.TrimSpace(s))), " ")
}
