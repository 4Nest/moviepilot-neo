package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func (s *Server) registerMediaAndDiscoverRoutes() {
	// /api/v1/media/*
	s.mux.HandleFunc("GET /api/v1/media/recognize", s.RequireUser(s.handleMediaRecognize))
	s.mux.HandleFunc("GET /api/v1/media/search", s.RequireUser(s.handleMediaSearch))
	s.mux.HandleFunc("GET /api/v1/media/groups/{tmdbid}", s.RequireUser(s.handleMediaEpisodeGroups))
	s.mux.HandleFunc("GET /api/v1/media/person/{id}", s.RequireUser(s.handlePersonDetail))
	s.mux.HandleFunc("GET /api/v1/media/person/credits/{id}", s.RequireUser(s.handlePersonCredits))
	s.mux.HandleFunc("GET /api/v1/media/category", s.RequireUser(s.handleMediaCategoryRaw))
	s.mux.HandleFunc("GET /api/v1/media/category/config", s.RequireUser(s.handleMediaCategoryConfig))
	s.mux.HandleFunc("GET /api/v1/media/category/config/raw", s.RequireAdmin(s.handleMediaCategoryRaw))
	s.mux.HandleFunc("PUT /api/v1/media/category/config/raw", s.RequireInteractiveAdmin(s.handleMediaCategorySaveRaw))
	s.mux.HandleFunc("GET /api/v1/media/{mediaid}", s.RequireUser(s.handleMediaDetail))

	// /api/v1/discover/* & /api/v1/recommend/*
	s.mux.HandleFunc("GET /api/v1/discover/{source}", s.RequireUser(s.handleDiscover))
	s.mux.HandleFunc("GET /api/v1/recommend/{source}", s.RequireUser(s.handleRecommend))

	// /api/v1/tmdb/*, /douban/*, /bangumi/*, /anilist/*
	s.mux.HandleFunc("GET /api/v1/tmdb/credits/{tmdbid}/{type}", s.RequireUser(s.handleTMDBCredits))
	s.mux.HandleFunc("GET /api/v1/tmdb/recommend/{tmdbid}/{type}", s.RequireUser(s.handleTMDBRecommend))
	s.mux.HandleFunc("GET /api/v1/tmdb/similar/{tmdbid}/{type}", s.RequireUser(s.handleTMDBSimilar))
	s.mux.HandleFunc("GET /api/v1/tmdb/person/{id}", s.RequireUser(s.handlePersonDetail))
	s.mux.HandleFunc("GET /api/v1/tmdb/person/credits/{id}", s.RequireUser(s.handlePersonCredits))
	s.mux.HandleFunc("GET /api/v1/tmdb/seasons/{tmdbid}", s.RequireUser(s.handleTMDBSeasons))
	s.mux.HandleFunc("GET /api/v1/douban/person/{id}", s.RequireUser(s.handlePersonDetail))
	s.mux.HandleFunc("GET /api/v1/douban/person/credits/{id}", s.RequireUser(s.handlePersonCredits))
	s.mux.HandleFunc("GET /api/v1/bangumi/person/{id}", s.RequireUser(s.handlePersonDetail))
	s.mux.HandleFunc("GET /api/v1/bangumi/person/credits/{id}", s.RequireUser(s.handlePersonCredits))
	s.mux.HandleFunc("GET /api/v1/bangumi/calendar", s.RequireUser(s.handleBangumiCalendar))
	s.mux.HandleFunc("GET /api/v1/anilist/trending", s.RequireUser(s.handleAniListTrending))
	s.mux.HandleFunc("GET /api/v1/anilist/popular-this-season", s.RequireUser(s.handleAniListPopularThisSeason))
	s.mux.HandleFunc("GET /api/v1/anilist/person/{id}", s.RequireUser(s.handlePersonDetail))
	s.mux.HandleFunc("GET /api/v1/anilist/person/credits/{id}", s.RequireUser(s.handlePersonCredits))
}

func (s *Server) handleMediaRecognize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	subtitle := strings.TrimSpace(r.URL.Query().Get("subtitle"))
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	rawCustomWords := strings.TrimRight(r.URL.Query().Get("custom_words"), "\r\n")
	if strings.TrimSpace(rawCustomWords) == "" {
		rawCustomWords = ""
	}
	isFile := r.URL.Query().Get("isfile") == "true" || r.URL.Query().Get("isfile") == "1"

	var dirChain []string
	if rawPath != "" {
		dirChain = extractDirChain(rawPath)
		isFile = true
		if title == "" {
			title = filepath.Base(strings.ReplaceAll(rawPath, `\`, "/"))
		}
	}

	var customWords []string
	if rawCustomWords != "" {
		// 支持每行一条临时识别词（含 @global 占位符展开全局自定义识别词），单行非正则场景兼容逗号分隔
		hasMultiOrRegex := strings.ContainsAny(rawCustomWords, "\n\r") ||
			strings.Contains(rawCustomWords, "=>") ||
			strings.Contains(rawCustomWords, "<>") ||
			strings.Contains(rawCustomWords, ">>") ||
			strings.ContainsAny(rawCustomWords, "{([")
		var parts []string
		if hasMultiOrRegex {
			parts = strings.Split(strings.ReplaceAll(rawCustomWords, "\r\n", "\n"), "\n")
		} else {
			parts = strings.Split(rawCustomWords, ",")
		}
		for _, part := range parts {
			noCR := strings.TrimRight(part, "\r\n")
			p := strings.TrimSpace(noCR)
			if p == "" {
				continue
			}
			if strings.Contains(noCR, "=>") {
				customWords = append(customWords, strings.TrimLeft(noCR, " \t"))
			} else {
				customWords = append(customWords, p)
			}
		}
	}

	var parsed *domain.ParsedMedia
	var media *domain.MediaInfo
	if len(customWords) > 0 {
		// 临时词表试跑：绝不修改全局引擎配置，完整支持 @global 展开与即时 TMDB 识别
		opts := LoadNeoLexOptions(ctx, s.deps.DB)
		expanded := make([]string, 0, len(customWords)+len(opts.CustomIdentifiers))
		for _, w := range customWords {
			if strings.EqualFold(w, "@global") {
				expanded = append(expanded, opts.CustomIdentifiers...)
			} else {
				expanded = append(expanded, w)
			}
		}
		opts.CustomIdentifiers = expanded
		parsed = metainfo.ParseWithOptions(title, subtitle, dirChain, isFile, opts)
		if s.deps.Metadata != nil && parsed != nil {
			q := metadata.ScrapeQuery{
				Title:          parsed.Title,
				CNName:         parsed.CNName,
				ENName:         parsed.ENName,
				SubtitleCNName: parsed.SubtitleCNName,
				Year:           parsed.Year,
				MediaType:      parsed.Type,
				RecognizeMode:  true,
			}
			if parsed.BeginSeason != nil {
				q.Season = *parsed.BeginSeason
			}
			if parsed.BeginEpisode != nil && *parsed.BeginEpisode > 0 {
				q.Episode = *parsed.BeginEpisode
			}
			if parsed.ExplicitTMDBID != nil && *parsed.ExplicitTMDBID > 0 {
				q.TMDBID = *parsed.ExplicitTMDBID
			}
			if parsed.ExplicitDoubanID != "" {
				q.DoubanID = parsed.ExplicitDoubanID
			}
			if parsed.ExplicitBangumiID != nil && *parsed.ExplicitBangumiID > 0 {
				q.BangumiID = *parsed.ExplicitBangumiID
			}
			if parsed.ExplicitAnilistID != nil && *parsed.ExplicitAnilistID > 0 {
				q.AniListID = *parsed.ExplicitAnilistID
			}
			if res, err := s.deps.Metadata.Scrape(ctx, q); err == nil && res != nil && res.Media != nil {
				media = res.Media
				if media.Category == "" && s.deps.CategoryMatcher != nil {
					media.Category = s.deps.CategoryMatcher.MatchMediaInfo(media)
				}
			}
		}
	} else if s.deps.MediaChain != nil {
		parsed, media, _ = s.deps.MediaChain.Recognize(ctx, title, subtitle, dirChain, isFile)
	} else if s.deps.Recognizer != nil {
		parsed, _ = s.deps.Recognizer.Parse(ctx, title, subtitle, dirChain, isFile)
	}
	if parsed == nil {
		parsed = &domain.ParsedMedia{
			IsFile:    isFile,
			OrgString: title,
			Subtitle:  subtitle,
			DirChain:  dirChain,
			Title:     title,
			Type:      domain.MediaTypeUnknown,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"path":         rawPath,
		"custom_words": customWords,
		"meta_info":    parsed,
		"media_info":   media,
		"data": map[string]any{
			"path":         rawPath,
			"custom_words": customWords,
			"meta_info":    parsed,
			"media_info":   media,
		},
	})
}

func (s *Server) handleMediaSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	if title == "" {
		title = strings.TrimSpace(r.URL.Query().Get("keyword"))
	}
	if title == "" {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	page := parseIntQuery(r, "page", 1)
	rawType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	source := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))

	// 人物 / 合集专用通道（对齐旧版顶栏搜索分组与 /browse/media/search?type=person|collection）
	if rawType == "person" && s.deps.Metadata != nil {
		persons, err := s.deps.Metadata.SearchPersons(ctx, title, page)
		if err != nil || persons == nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		writeJSON(w, http.StatusOK, persons)
		return
	}
	if rawType == "collection" && s.deps.Metadata != nil {
		cols, err := s.deps.Metadata.SearchCollections(ctx, title, page)
		if err != nil || cols == nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		out := make([]domain.MediaInfo, 0, len(cols))
		for _, c := range cols {
			out = append(out, c.ToMediaInfo())
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	mtype := domain.NormalizeMediaType(rawType)
	if rawType == "media" || rawType == "all" {
		mtype = domain.MediaTypeUnknown
	}
	if source != "" && s.deps.Metadata != nil {
		items, err := s.deps.Metadata.SearchBySource(ctx, source, title, mtype, page)
		if err == nil {
			writeJSON(w, http.StatusOK, items)
			return
		}
	}
	if s.deps.MediaChain == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := s.deps.MediaChain.Search(ctx, title, mtype, page)
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleMediaDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mediaID := strings.TrimSpace(r.PathValue("mediaid"))
	mtype := domain.NormalizeMediaType(r.URL.Query().Get("type_name"))
	if mtype == domain.MediaTypeUnknown {
		mtype = domain.NormalizeMediaType(r.URL.Query().Get("type"))
	}
	if s.deps.Metadata == nil {
		writeDetailError(w, http.StatusNotFound, "元数据服务未初始化")
		return
	}
	q := metadata.ScrapeQuery{MediaType: mtype}
	lowMediaID := strings.ToLower(mediaID)
	switch {
	case strings.HasPrefix(lowMediaID, "themoviedb:"):
		q.TMDBID, _ = strconv.Atoi(strings.TrimSpace(mediaID[len("themoviedb:"):]))
	case strings.HasPrefix(lowMediaID, "tmdb:"):
		q.TMDBID, _ = strconv.Atoi(strings.TrimSpace(mediaID[len("tmdb:"):]))
	case strings.HasPrefix(lowMediaID, "douban:"):
		q.DoubanID = strings.TrimSpace(mediaID[len("douban:"):])
	case strings.HasPrefix(lowMediaID, "bangumi:"):
		q.BangumiID, _ = strconv.Atoi(strings.TrimSpace(mediaID[len("bangumi:"):]))
	case strings.HasPrefix(lowMediaID, "anilist:"):
		q.AniListID, _ = strconv.Atoi(strings.TrimSpace(mediaID[len("anilist:"):]))
	case strings.HasPrefix(lowMediaID, "imdb:"):
		q.IMDBID = strings.TrimSpace(mediaID[len("imdb:"):])
	case strings.HasPrefix(lowMediaID, "tt") && len(mediaID) >= 7:
		q.IMDBID = mediaID
	default:
		if n, err := strconv.Atoi(mediaID); err == nil {
			q.TMDBID = n
		} else {
			q.Title = mediaID
		}
	}
	res, err := s.deps.Metadata.Scrape(ctx, q)
	if err != nil || res == nil || res.Media == nil {
		writeDetailError(w, http.StatusNotFound, "未查询到对应影视详情")
		return
	}
	// 将 Extra 中的演职员与推荐提升至响应顶层字段，同时保留完整 MediaInfo 字段
	payload := struct {
		*domain.MediaInfo
		Actors          any `json:"actors,omitempty"`
		Directors       any `json:"directors,omitempty"`
		Recommendations any `json:"recommendations,omitempty"`
	}{
		MediaInfo: res.Media,
	}
	if res.Media.Extra != nil {
		if v, ok := res.Media.Extra["actors"]; ok {
			payload.Actors = v
		}
		if v, ok := res.Media.Extra["directors_info"]; ok {
			payload.Directors = v
		} else if v, ok := res.Media.Extra["directors"]; ok {
			payload.Directors = v
		}
		if v, ok := res.Media.Extra["recommendations"]; ok {
			payload.Recommendations = v
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleMediaEpisodeGroups(w http.ResponseWriter, r *http.Request) {
	tmdbID, _ := strconv.Atoi(r.PathValue("tmdbid"))
	if tmdbID <= 0 || s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	res, err := s.deps.Metadata.Scrape(r.Context(), metadata.ScrapeQuery{
		TMDBID:    tmdbID,
		MediaType: domain.MediaTypeTV,
	})
	if err != nil || res == nil || res.Media == nil || res.Media.Extra == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if groups, ok := res.Media.Extra["episode_groups"]; ok && groups != nil {
		writeJSON(w, http.StatusOK, groups)
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) categoryYAMLPath() string {
	if s.deps.Config != nil && s.deps.Config.Bootstrap != nil && s.deps.Config.Bootstrap.ConfigDir != "" {
		return filepath.Join(s.deps.Config.Bootstrap.ConfigDir, "category.yaml")
	}
	return "category.yaml"
}

func (s *Server) handleMediaCategoryConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var cfg metainfo.CategoryConfig
	if s.deps.CategoryMatcher != nil {
		cfg = s.deps.CategoryMatcher.Config()
	}
	if len(cfg.Movie) == 0 && len(cfg.TV) == 0 {
		rawContent := ""
		if s.deps.DB != nil {
			if raw, ok, _ := s.deps.DB.GetConfig(ctx, "CategoryYAML"); ok {
				if str, ok := raw.(string); ok {
					rawContent = str
				}
			}
		}
		if rawContent == "" {
			if b, err := os.ReadFile(s.categoryYAMLPath()); err == nil {
				rawContent = string(b)
			}
		}
		if rawContent != "" {
			if parsed, err := metainfo.ParseCategoryYAML(rawContent); err == nil {
				cfg = parsed
			}
		}
	}
	movieMap := make(map[string]any, len(cfg.Movie))
	movieOrder := make([]string, 0, len(cfg.Movie))
	for _, item := range cfg.Movie {
		if item.Name == "" {
			continue
		}
		movieMap[item.Name] = item.Conditions
		movieOrder = append(movieOrder, item.Name)
	}
	tvMap := make(map[string]any, len(cfg.TV))
	tvOrder := make([]string, 0, len(cfg.TV))
	for _, item := range cfg.TV {
		if item.Name == "" {
			continue
		}
		tvMap[item.Name] = item.Conditions
		tvOrder = append(tvOrder, item.Name)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"movie":       movieMap,
			"tv":          tvMap,
			"movie_order": movieOrder,
			"tv_order":    tvOrder,
		},
	})
}

func (s *Server) handleMediaCategoryRaw(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	content := ""
	if raw, ok, _ := s.deps.DB.GetConfig(ctx, "CategoryYAML"); ok {
		if str, ok := raw.(string); ok {
			content = str
		}
	}
	if content == "" {
		if b, err := os.ReadFile(s.categoryYAMLPath()); err == nil {
			content = string(b)
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    map[string]any{"content": content},
	})
}

func (s *Server) handleMediaCategorySaveRaw(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	if s.deps.CategoryMatcher != nil {
		if err := s.deps.CategoryMatcher.SaveRawYAML(req.Content); err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "二级分类 YAML 校验失败: " + err.Error()})
			return
		}
	}
	if err := s.deps.DB.SetConfig(r.Context(), "CategoryYAML", req.Content); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存二级分类配置失败")
		return
	}
	_ = os.WriteFile(s.categoryYAMLPath(), []byte(req.Content), 0o644)
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "category.yaml 已保存并实时热生效"})
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	s.handleCatalogQuery(w, r, false)
}

func (s *Server) handleRecommend(w http.ResponseWriter, r *http.Request) {
	s.handleCatalogQuery(w, r, true)
}

func (s *Server) handleCatalogQuery(w http.ResponseWriter, r *http.Request, isRecommend bool) {
	if s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	source := strings.ToLower(strings.TrimSpace(r.PathValue("source")))
	page := parseIntQuery(r, "page", 1)
	req := metadata.DiscoverRequest{
		Page:         page,
		Category:     source,
		SortBy:       firstNonEmptyQuery(r, "sort_by", "sort"),
		Genre:        r.URL.Query().Get("with_genres"),
		Networks:     strings.TrimSpace(r.URL.Query().Get("with_networks")),
		Tags:         strings.TrimSpace(r.URL.Query().Get("tags")),
		Language:     r.URL.Query().Get("with_original_language"),
		Year:         parseIntQuery(r, "year", 0),
		DateGte:      strings.TrimSpace(r.URL.Query().Get("date_gte")),
		DateLte:      strings.TrimSpace(r.URL.Query().Get("date_lte")),
		VoteAvgGte:   strings.TrimSpace(r.URL.Query().Get("vote_average.gte")),
		VoteCountGte: firstNonEmptyQuery(r, "vote_count.gte", "vote_count"),
		AnimeSeason:  strings.TrimSpace(r.URL.Query().Get("season")),
	}
	if req.DateGte == "" {
		req.DateGte = strings.TrimSpace(r.URL.Query().Get("primary_release_date.gte"))
	}
	if req.DateGte == "" {
		req.DateGte = strings.TrimSpace(r.URL.Query().Get("first_air_date.gte"))
	}
	if req.DateLte == "" {
		req.DateLte = strings.TrimSpace(r.URL.Query().Get("primary_release_date.lte"))
	}
	if req.DateLte == "" {
		req.DateLte = strings.TrimSpace(r.URL.Query().Get("first_air_date.lte"))
	}
	switch {
	case strings.HasPrefix(source, "tmdb"):
		req.Sources = []string{metadata.SourceTMDB}
		if strings.Contains(source, "tv") {
			req.MediaType = domain.MediaTypeTV
		} else if strings.Contains(source, "movie") {
			req.MediaType = domain.MediaTypeMovie
		}
		if strings.Contains(source, "trending") {
			req.Category = "trending"
		} else if !isRecommend {
			// /api/v1/discover/tmdb_* 必须走真正的 /discover 接口让全部筛选条件生效
			req.Category = "discover"
		} else {
			req.Category = "popular"
		}
	case strings.HasPrefix(source, "douban"):
		req.Sources = []string{metadata.SourceDouban}
		if strings.Contains(source, "tv") {
			req.MediaType = domain.MediaTypeTV
		} else if strings.Contains(source, "movie") {
			req.MediaType = domain.MediaTypeMovie
		}
		switch source {
		case "douban_showing", "douban_movie_showing":
			req.MediaType = domain.MediaTypeMovie
			req.Category = "movie_showing"
		case "douban_movie_hot":
			req.MediaType = domain.MediaTypeMovie
			req.Category = "movie_hot"
		case "douban_tv_hot":
			req.MediaType = domain.MediaTypeTV
			req.Category = "tv_hot"
		case "douban_tv_animation":
			req.MediaType = domain.MediaTypeTV
			req.Category = "tv_animation"
		case "douban_movie_top250":
			req.MediaType = domain.MediaTypeMovie
			req.Category = "movie_top250"
		case "douban_tv_weekly_chinese":
			req.MediaType = domain.MediaTypeTV
			req.Category = "tv_chinese_best_weekly"
		case "douban_tv_weekly_global":
			req.MediaType = domain.MediaTypeTV
			req.Category = "tv_global_best_weekly"
		case "douban_movies":
			req.MediaType = domain.MediaTypeMovie
			if isRecommend {
				req.Category = "latest"
				if req.SortBy == "" {
					req.SortBy = "R"
				}
			} else {
				req.Category = "discover"
			}
		case "douban_tvs":
			req.MediaType = domain.MediaTypeTV
			if isRecommend {
				req.Category = "latest"
				if req.SortBy == "" {
					req.SortBy = "R"
				}
			} else {
				req.Category = "discover"
			}
		default:
			if strings.Contains(source, "animation") {
				req.MediaType = domain.MediaTypeTV
				req.Category = "tv_animation"
			} else if strings.Contains(source, "weekly_chinese") {
				req.MediaType = domain.MediaTypeTV
				req.Category = "tv_chinese_best_weekly"
			} else if strings.Contains(source, "weekly_global") {
				req.MediaType = domain.MediaTypeTV
				req.Category = "tv_global_best_weekly"
			} else if strings.Contains(source, "top250") {
				req.Category = "movie_top250"
			} else if strings.Contains(source, "showing") {
				req.Category = "movie_showing"
			} else if !isRecommend {
				req.Category = "discover"
			} else {
				req.Category = "popular"
			}
		}
	case strings.HasPrefix(source, "bangumi"):
		req.Sources = []string{metadata.SourceBangumi}
		req.Category = "calendar"
	case strings.HasPrefix(source, "anilist"):
		req.Sources = []string{metadata.SourceAniList}
		req.Category = "trending"
		// anilist_popular_this_season 等「热门」榜按人气排序，避免与「正在热播」(TRENDING_DESC) 榜单重复
		if req.SortBy == "" && strings.Contains(source, "popular") {
			req.SortBy = "POPULARITY_DESC"
		}
	default:
		req.Sources = []string{source}
	}

	var items []metadata.DiscoverItem
	var err error
	if isRecommend {
		items, err = s.deps.Metadata.Recommend(r.Context(), req)
	} else {
		items, err = s.deps.Metadata.Discover(r.Context(), req)
	}
	if err != nil {
		if !isRecommend {
			writeDetailError(w, http.StatusBadGateway, "上游数据源暂时不可用: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleBangumiCalendar(w http.ResponseWriter, r *http.Request) {
	if s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := s.deps.Metadata.Recommend(r.Context(), metadata.DiscoverRequest{
		Sources:  []string{metadata.SourceBangumi},
		Category: "calendar",
	})
	if err != nil {
		writeDetailError(w, http.StatusBadGateway, "Bangumi 每日放送数据源暂时不可用: "+err.Error())
		return
	}
	if items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleAniListTrending(w http.ResponseWriter, r *http.Request) {
	s.writeAniListSeasonChart(w, r, "TRENDING_DESC")
}

// handleAniListPopularThisSeason 返回 AniList 本季（可用 season/year 覆盖）按人气排序的季番榜。
func (s *Server) handleAniListPopularThisSeason(w http.ResponseWriter, r *http.Request) {
	s.writeAniListSeasonChart(w, r, "POPULARITY_DESC")
}

func (s *Server) writeAniListSeasonChart(w http.ResponseWriter, r *http.Request, sortBy string) {
	if s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := s.deps.Metadata.Discover(r.Context(), metadata.DiscoverRequest{
		Sources:     []string{metadata.SourceAniList},
		Category:    "trending",
		SortBy:      sortBy,
		AnimeSeason: strings.TrimSpace(r.URL.Query().Get("season")),
		Year:        parseIntQuery(r, "year", 0),
		Page:        parseIntQuery(r, "page", 1),
	})
	if err != nil || items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleTMDBSeasons(w http.ResponseWriter, r *http.Request) {
	tmdbID, _ := strconv.Atoi(r.PathValue("tmdbid"))
	if tmdbID <= 0 || s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	res, err := s.deps.Metadata.Scrape(r.Context(), metadata.ScrapeQuery{
		TMDBID:    tmdbID,
		MediaType: domain.MediaTypeTV,
	})
	if err != nil || res == nil || res.Media == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, res.Media.Seasons)
}

func (s *Server) handleTMDBCredits(w http.ResponseWriter, r *http.Request) {
	tmdbID, _ := strconv.Atoi(r.PathValue("tmdbid"))
	mtype := domain.NormalizeMediaType(r.PathValue("type"))
	if tmdbID <= 0 || s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	actors, err := s.deps.Metadata.GetMediaCredits(r.Context(), mtype, tmdbID)
	if err != nil || actors == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, actors)
}

func (s *Server) handleTMDBRecommend(w http.ResponseWriter, r *http.Request) {
	tmdbID, _ := strconv.Atoi(r.PathValue("tmdbid"))
	mtype := domain.NormalizeMediaType(r.PathValue("type"))
	page := parseIntQuery(r, "page", 1)
	if tmdbID <= 0 || s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := s.deps.Metadata.GetMediaRecommend(r.Context(), mtype, tmdbID, page)
	if err != nil || items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleTMDBSimilar(w http.ResponseWriter, r *http.Request) {
	tmdbID, _ := strconv.Atoi(r.PathValue("tmdbid"))
	mtype := domain.NormalizeMediaType(r.PathValue("type"))
	page := parseIntQuery(r, "page", 1)
	if tmdbID <= 0 || s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := s.deps.Metadata.GetMediaSimilar(r.Context(), mtype, tmdbID, page)
	if err != nil || items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handlePersonDetail(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(r.PathValue("id"))
	personID, err := strconv.Atoi(rawID)
	if err == nil && personID > 0 && s.deps.Metadata != nil {
		if detail, derr := s.deps.Metadata.GetPersonDetail(r.Context(), personID); derr == nil && detail != nil {
			writeJSON(w, http.StatusOK, detail)
			return
		}
	}
	writeDetailError(w, http.StatusNotFound, "未查询到对应人物档案")
}

func (s *Server) handlePersonCredits(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(r.PathValue("id"))
	personID, err := strconv.Atoi(rawID)
	if err != nil || personID <= 0 || s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	items, err := s.deps.Metadata.GetPersonCredits(r.Context(), personID)
	if err != nil || items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func firstNonEmptyQuery(r *http.Request, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
			return v
		}
	}
	return ""
}
