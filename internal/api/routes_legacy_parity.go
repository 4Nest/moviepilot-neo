package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
)

// registerLegacyParityRoutes 注册前端 1:1 复刻老 Neo 所需的补齐后端端点。
func (s *Server) registerLegacyParityRoutes() {
	// 1. 媒体详情分季与剧集组实查
	s.mux.HandleFunc("GET /api/v1/tmdb/{tmdbid}/{season}", s.RequireUser(s.handleTMDBSeasonEpisodes))
	s.mux.HandleFunc("GET /api/v1/media/group/seasons/{groupId}", s.RequireUser(s.handleMediaGroupSeasons))

	// 2. 媒体库逐集/分季入库状态与批量检查
	s.mux.HandleFunc("POST /api/v1/mediaserver/notexists", s.RequireUser(s.handleMediaServerNotExists))
	s.mux.HandleFunc("POST /api/v1/mediaserver/exists_remote", s.RequireUser(s.handleMediaServerExistsRemote))
	s.mux.HandleFunc("GET /api/v1/mediaserver/exists_remote", s.RequireUser(s.handleMediaServerExistsRemote))

	// 3. 文件管理独立原地刮削、下载、图片预览与目录识别
	s.mux.HandleFunc("POST /api/v1/media/scrape/{storage}", s.RequireAdmin(s.handleMediaScrape))
	s.mux.HandleFunc("GET /api/v1/media/recognize_file", s.RequireUser(s.handleMediaRecognizeFile))
	s.mux.HandleFunc("GET /api/v1/storage/download", s.requireAdminOrResource(s.handleStorageDownload))
	s.mux.HandleFunc("POST /api/v1/storage/download", s.requireAdminOrResource(s.handleStorageDownload))
	s.mux.HandleFunc("GET /api/v1/storage/image", s.requireAdminOrResource(s.handleStorageImage))
	s.mux.HandleFunc("POST /api/v1/storage/image", s.requireAdminOrResource(s.handleStorageImage))

	// 5. 顶栏 3 大系统工具真实后端
	s.mux.HandleFunc("GET /api/v1/system/nettest/targets", s.RequireAdmin(s.handleSystemNetTestTargets))
	s.mux.HandleFunc("GET /api/v1/system/nettest", s.RequireAdmin(s.handleSystemNetTest))
	s.mux.HandleFunc("GET /api/v1/system/modulelist", s.RequireAdmin(s.handleSystemModuleList))
	s.mux.HandleFunc("GET /api/v1/system/moduletest/{id}", s.RequireAdmin(s.handleSystemModuleTest))
	s.mux.HandleFunc("GET /api/v1/system/cache/stats", s.RequireAdmin(s.handleSystemCacheStats))
	s.mux.HandleFunc("DELETE /api/v1/system/cache/clear", s.RequireAdmin(s.handleSystemCacheClear))

	// 6. 站点图标缓存代理、资源自动拉取、优先级排序 & 订阅文件统计
	s.mux.HandleFunc("GET /api/v1/site/icon/{id}", s.requireUserOrResource(s.handleSiteIcon))
	s.mux.HandleFunc("GET /api/v1/site/resource/{id}", s.RequireAdmin(s.handleSiteResource))
	s.mux.HandleFunc("POST /api/v1/site/priorities", s.RequireInteractiveAdmin(s.handleSitePriorities))
	s.mux.HandleFunc("GET /api/v1/subscribe/files/{id}", s.RequireUser(s.handleSubscribeFiles))
}

func (s *Server) requireAdminOrResource(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuthOrResource(next, true)
}

func (s *Server) requireUserOrResource(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuthOrResource(next, false)
}

// requireAuthOrResource 同时兼容 Bearer JWT、全局 API_TOKEN 与浏览器直出资源 Cookie，
// 并严格维持角色权限隔离（管理员端点拒绝普通用户 403）。
func (s *Server) requireAuthOrResource(next http.HandlerFunc, requireAdmin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		p, status, msg := s.authenticateRequest(w, r, requireAdmin, false)
		if status == 0 && p != nil {
			next(w, r.WithContext(context.WithValue(ctx, ctxKeyPrincipal, p)))
			return
		}
		if status == http.StatusForbidden {
			writeDetailError(w, status, msg)
			return
		}
		cookieName := "MoviePilot"
		if s.deps.Config != nil && s.deps.Config.Bootstrap != nil && s.deps.Config.Bootstrap.ProjectName != "" {
			cookieName = s.deps.Config.Bootstrap.ProjectName
		}
		if c, err := r.Cookie(cookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			payload, user, err := s.deps.Auth.ValidateToken(ctx, c.Value, auth.PurposeResource, requireAdmin)
			if err != nil {
				code := http.StatusUnauthorized
				if errors.Is(err, auth.ErrForbiddenAdmin) {
					code = http.StatusForbidden
				}
				writeDetailError(w, code, err.Error())
				return
			}
			rp := &Principal{Payload: payload, User: user, AuthMethod: "resource_cookie", Interactive: true}
			next(w, r.WithContext(context.WithValue(ctx, ctxKeyPrincipal, rp)))
			return
		}
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		writeDetailError(w, status, msg)
	}
}

// ==================== 1. 媒体详情分季与剧集组实查 ====================

type tmdbSeasonEpisodeView struct {
	SeasonNumber  int     `json:"season_number"`
	EpisodeNumber int     `json:"episode_number"`
	Name          string  `json:"name"`
	Overview      string  `json:"overview"`
	AirDate       string  `json:"air_date"`
	Runtime       int     `json:"runtime,omitempty"`
	StillPath     string  `json:"still_path,omitempty"`
	VoteAverage   float64 `json:"vote_average"`
}

type episodeGroupSeasonView struct {
	SeasonNumber int                     `json:"season_number"`
	Name         string                  `json:"name"`
	Overview     string                  `json:"overview,omitempty"`
	AirDate      string                  `json:"air_date,omitempty"`
	PosterPath   string                  `json:"poster_path,omitempty"`
	EpisodeCount int                     `json:"episode_count"`
	Episodes     []tmdbSeasonEpisodeView `json:"episodes"`
}

func (s *Server) buildTMDBDirectClient(ctx context.Context) (*metadata.TMDBClient, string, string, string) {
	if s.deps.Config == nil {
		return nil, "", "", ""
	}
	apiKey := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_KEY", ""))
	if apiKey == "" {
		return nil, "", "", ""
	}
	apiDomain := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_DOMAIN", "api.themoviedb.org"))
	imgDomain := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_IMAGE_DOMAIN", "image.tmdb.org"))
	baseURL := normalizeDomainToBaseURL(apiDomain, "/3")
	imgBaseURL := normalizeDomainToBaseURL(imgDomain, "/t/p/w500")
	bgBaseURL := normalizeDomainToBaseURL(imgDomain, "/t/p/original")

	httpCli := s.newConfiguredHTTPClient(ctx, 15*time.Second, true)
	cli := metadata.NewTMDBClient(metadata.TMDBConfig{
		APIKeyOrToken:   apiKey,
		BaseURL:         baseURL,
		ImageBaseURL:    imgBaseURL,
		BackdropBaseURL: bgBaseURL,
		Language:        "zh-CN",
		HTTPClient:      httpCli,
	})
	return cli, apiKey, baseURL, imgBaseURL
}

func normalizeDomainToBaseURL(raw, suffix string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		trimmed = "https://" + trimmed
	}
	if suffix != "" && !strings.HasSuffix(trimmed, suffix) {
		trimmed += suffix
	}
	return trimmed
}

func (s *Server) newConfiguredHTTPClient(ctx context.Context, timeout time.Duration, useProxy bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if useProxy {
		proxyStr := s.resolveProxyURL(ctx)
		if proxyStr != "" {
			if pu, err := url.Parse(proxyStr); err == nil {
				transport.Proxy = http.ProxyURL(pu)
			}
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

func (s *Server) resolveProxyURL(ctx context.Context) string {
	raw := ""
	if s.deps.Config != nil {
		raw = strings.TrimSpace(s.deps.Config.GetString(ctx, "PROXY_HOST", ""))
	}
	if raw == "" && s.deps.Config == nil && s.deps.DB != nil {
		for _, k := range []string{"Env:PROXY_HOST", "PROXY_HOST"} {
			if v, ok, _ := s.deps.DB.GetConfig(ctx, k); ok {
				if ps, ok := v.(string); ok {
					raw = strings.TrimSpace(ps)
					break
				}
			}
		}
	}
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return raw
}

func airInfoToEpisodeView(ep metadata.EpisodeAirInfo) tmdbSeasonEpisodeView {
	return tmdbSeasonEpisodeView{
		SeasonNumber:  ep.Season,
		EpisodeNumber: ep.Episode,
		Name:          ep.Name,
		Overview:      ep.Overview,
		AirDate:       ep.AirDate,
		Runtime:       ep.Runtime,
		StillPath:     ep.StillPath,
		VoteAverage:   ep.VoteAverage,
	}
}

func (s *Server) handleTMDBSeasonEpisodes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tmdbID, err1 := strconv.Atoi(strings.TrimSpace(r.PathValue("tmdbid")))
	seasonNum, err2 := strconv.Atoi(strings.TrimSpace(r.PathValue("season")))
	if err1 != nil || tmdbID <= 0 || err2 != nil || seasonNum < 0 {
		writeDetailError(w, http.StatusBadRequest, "无效的 TMDB ID 或季号")
		return
	}
	epGroup := strings.TrimSpace(r.URL.Query().Get("episode_group"))

	cacheKey := fmt.Sprintf("cal:tmdb_season:%d:%d:%s", tmdbID, seasonNum, epGroup)
	if s.deps.Cache != nil {
		if cached, ok := s.deps.Cache.Get(cacheKey); ok {
			if list, ok := cached.([]tmdbSeasonEpisodeView); ok {
				writeJSON(w, http.StatusOK, list)
				return
			}
		}
	}

	episodes := make([]tmdbSeasonEpisodeView, 0)

	// 特别篇 (Season 0) 且未指定剧集组时，Aggregator.Scrape 会默认回退 Season 1，优先直调 TMDBClient.GetSeasonCalendar
	if seasonNum == 0 && epGroup == "" {
		if directCli, _, _, _ := s.buildTMDBDirectClient(ctx); directCli != nil && directCli.IsConfigured() {
			if sc, serr := directCli.GetSeasonCalendar(ctx, tmdbID, 0); serr == nil && sc != nil {
				for _, ep := range sc.Episodes {
					episodes = append(episodes, airInfoToEpisodeView(ep))
				}
			}
		}
	}

	if len(episodes) == 0 && s.deps.Metadata != nil {
		q := metadata.ScrapeQuery{
			TMDBID:          tmdbID,
			MediaType:       domain.MediaTypeTV,
			Season:          seasonNum,
			EpisodeGroup:    epGroup,
			IncludeCalendar: true,
		}
		if res, err := s.deps.Metadata.Scrape(ctx, q); err == nil && res != nil {
			for _, ep := range res.Calendar {
				if epGroup != "" || seasonNum == 0 {
					if ep.Season != seasonNum {
						continue
					}
				}
				episodes = append(episodes, airInfoToEpisodeView(ep))
			}
			// 若为 Season 0 且日历未返回特别篇，基于 Media.Seasons[0] 兜底构造集号列表
			if len(episodes) == 0 && seasonNum == 0 && res.Media != nil && res.Media.Seasons != nil {
				if s0Eps, ok := res.Media.Seasons[0]; ok {
					for _, epNo := range s0Eps {
						episodes = append(episodes, tmdbSeasonEpisodeView{
							SeasonNumber:  0,
							EpisodeNumber: epNo,
							Name:          fmt.Sprintf("特别篇 %d", epNo),
						})
					}
				}
			}
		}
	}

	sort.Slice(episodes, func(i, j int) bool {
		return episodes[i].EpisodeNumber < episodes[j].EpisodeNumber
	})

	if len(episodes) > 0 && s.deps.Cache != nil {
		s.deps.Cache.Set(cacheKey, episodes, 15*time.Minute)
	}
	writeJSON(w, http.StatusOK, episodes)
}

func (s *Server) handleMediaGroupSeasons(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	groupID := strings.TrimSpace(r.PathValue("groupId"))
	if groupID == "" {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	tmdbID := parseIntQuery(r, "tmdbid", 0)
	if tmdbID <= 0 {
		tmdbID = parseIntQuery(r, "tmdb_id", 0)
	}

	cacheKey := fmt.Sprintf("cal:ep_group:%s:%d", groupID, tmdbID)
	if s.deps.Cache != nil {
		if cached, ok := s.deps.Cache.Get(cacheKey); ok {
			if list, ok := cached.([]episodeGroupSeasonView); ok {
				writeJSON(w, http.StatusOK, list)
				return
			}
		}
	}

	// 若未显式传 tmdbid，尝试从 subscribe 表关联同一剧集组反查 tmdbid
	if tmdbID <= 0 && s.deps.DB != nil {
		var foundID sql.NullInt64
		if err := s.deps.DB.QueryRow(ctx, `SELECT tmdbid FROM subscribe WHERE episode_group = ? AND tmdbid > 0 LIMIT 1`, groupID).Scan(&foundID); err == nil && foundID.Valid && foundID.Int64 > 0 {
			tmdbID = int(foundID.Int64)
		}
	}

	seasons := make([]episodeGroupSeasonView, 0)

	// 路径 A：优先通过 Aggregator.Scrape(TMDBID, EpisodeGroup, IncludeCalendar: true) 拼装完整分季与分集列表
	if tmdbID > 0 && s.deps.Metadata != nil {
		if res, err := s.deps.Metadata.Scrape(ctx, metadata.ScrapeQuery{
			TMDBID:          tmdbID,
			MediaType:       domain.MediaTypeTV,
			EpisodeGroup:    groupID,
			IncludeCalendar: true,
		}); err == nil && res != nil {
			seasons = buildEpisodeGroupSeasonsFromScrape(res)
		}
	}

	// 路径 B：无 tmdbid 或聚合器未返回时，使用系统配置的 TMDB 凭证直查 /tv/episode_group/{groupId} 保留原始分组名称
	if len(seasons) == 0 {
		if directSeasons, err := s.fetchTMDBEpisodeGroupDirect(ctx, groupID); err == nil && len(directSeasons) > 0 {
			seasons = directSeasons
		}
	}

	if len(seasons) > 0 && s.deps.Cache != nil {
		s.deps.Cache.Set(cacheKey, seasons, 15*time.Minute)
	}
	writeJSON(w, http.StatusOK, seasons)
}

func buildEpisodeGroupSeasonsFromScrape(res *metadata.ScrapeResult) []episodeGroupSeasonView {
	if res == nil {
		return []episodeGroupSeasonView{}
	}
	srcSeasons := res.Seasons
	if len(srcSeasons) == 0 && len(res.Calendar) > 0 {
		bySeason := make(map[int][]metadata.EpisodeAirInfo)
		for _, ep := range res.Calendar {
			bySeason[ep.Season] = append(bySeason[ep.Season], ep)
		}
		keys := make([]int, 0, len(bySeason))
		for k := range bySeason {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		for _, k := range keys {
			eps := bySeason[k]
			sort.Slice(eps, func(i, j int) bool { return eps[i].Episode < eps[j].Episode })
			airDate := ""
			if len(eps) > 0 {
				airDate = eps[0].AirDate
			}
			srcSeasons = append(srcSeasons, metadata.SeasonAirCalendar{
				Season:       k,
				AirDate:      airDate,
				EpisodeCount: len(eps),
				Episodes:     eps,
			})
		}
	}

	out := make([]episodeGroupSeasonView, 0, len(srcSeasons))
	for _, sc := range srcSeasons {
		epViews := make([]tmdbSeasonEpisodeView, 0, len(sc.Episodes))
		for _, ep := range sc.Episodes {
			epViews = append(epViews, airInfoToEpisodeView(ep))
		}
		sort.Slice(epViews, func(i, j int) bool {
			return epViews[i].EpisodeNumber < epViews[j].EpisodeNumber
		})
		name := strings.TrimSpace(sc.Name)
		if name == "" {
			if sc.Season == 0 {
				name = "特别篇"
			} else {
				name = fmt.Sprintf("第 %d 季", sc.Season)
			}
		}
		epCount := sc.EpisodeCount
		if epCount == 0 {
			epCount = len(epViews)
		}
		out = append(out, episodeGroupSeasonView{
			SeasonNumber: sc.Season,
			Name:         name,
			Overview:     sc.Overview,
			AirDate:      sc.AirDate,
			PosterPath:   sc.PosterPath,
			EpisodeCount: epCount,
			Episodes:     epViews,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].SeasonNumber < out[j].SeasonNumber
	})
	return out
}

func (s *Server) fetchTMDBEpisodeGroupDirect(ctx context.Context, groupID string) ([]episodeGroupSeasonView, error) {
	_, apiKey, baseURL, imgBaseURL := s.buildTMDBDirectClient(ctx)
	if apiKey == "" || baseURL == "" {
		return nil, errors.New("TMDB 未配置")
	}
	reqURL := baseURL + "/tv/episode_group/" + url.PathEscape(groupID) + "?language=zh-CN"
	isV3 := metadata.IsTMDBV3APIKey(apiKey)
	if isV3 {
		reqURL += "&api_key=" + url.QueryEscape(apiKey)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if !isV3 {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	cli := s.newConfiguredHTTPClient(ctx, 15*time.Second, true)
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("TMDB HTTP %d", resp.StatusCode)
	}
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	out := make([]episodeGroupSeasonView, 0, len(raw.Groups))
	for _, grp := range raw.Groups {
		eps := make([]tmdbSeasonEpisodeView, 0, len(grp.Episodes))
		airDate := ""
		for idx, ep := range grp.Episodes {
			still := strings.TrimSpace(ep.StillPath)
			if still != "" && !strings.HasPrefix(still, "http://") && !strings.HasPrefix(still, "https://") {
				if !strings.HasPrefix(still, "/") {
					still = "/" + still
				}
				still = imgBaseURL + still
			}
			if airDate == "" && strings.TrimSpace(ep.AirDate) != "" {
				airDate = strings.TrimSpace(ep.AirDate)
			}
			eps = append(eps, tmdbSeasonEpisodeView{
				SeasonNumber:  grp.Order,
				EpisodeNumber: idx + 1,
				Name:          strings.TrimSpace(ep.Name),
				Overview:      strings.TrimSpace(ep.Overview),
				AirDate:       strings.TrimSpace(ep.AirDate),
				Runtime:       ep.Runtime,
				StillPath:     still,
				VoteAverage:   ep.VoteAverage,
			})
		}
		name := strings.TrimSpace(grp.Name)
		if name == "" {
			name = fmt.Sprintf("第 %d 季", grp.Order)
		}
		out = append(out, episodeGroupSeasonView{
			SeasonNumber: grp.Order,
			Name:         name,
			AirDate:      airDate,
			EpisodeCount: len(eps),
			Episodes:     eps,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].SeasonNumber < out[j].SeasonNumber
	})
	return out, nil
}

// ==================== 2. 媒体库逐集/分季入库状态与批量检查 ====================

type mediaServerCheckQuery struct {
	TMDBID          int
	IMDBID          string
	Title           string
	Year            string
	MediaType       domain.MediaType
	Season          *int
	EpisodeGroup    string
	TotalEpisode    int
	ExpectedSeasons map[int][]int
}

type notExistMediaInfoView struct {
	Season       int   `json:"season"`
	Episodes     []int `json:"episodes"`
	TotalEpisode int   `json:"total_episode"`
	StartEpisode int   `json:"start_episode"`
}

func decodeMediaServerCheckQuery(r *http.Request) mediaServerCheckQuery {
	q := mediaServerCheckQuery{
		ExpectedSeasons: make(map[int][]int),
	}
	if r.Method == http.MethodGet {
		qv := r.URL.Query()
		q.TMDBID = parseIntQuery(r, "tmdbid", 0)
		if q.TMDBID <= 0 {
			q.TMDBID = parseIntQuery(r, "tmdb_id", 0)
		}
		q.IMDBID = strings.TrimSpace(qv.Get("imdbid"))
		if q.IMDBID == "" {
			q.IMDBID = strings.TrimSpace(qv.Get("imdb_id"))
		}
		q.Title = strings.TrimSpace(qv.Get("title"))
		q.Year = strings.TrimSpace(qv.Get("year"))
		q.MediaType = domain.NormalizeMediaType(qv.Get("mtype"))
		if q.MediaType == domain.MediaTypeUnknown {
			q.MediaType = domain.NormalizeMediaType(qv.Get("type"))
		}
		if rawS := strings.TrimSpace(qv.Get("season")); rawS != "" {
			if sn, err := strconv.Atoi(rawS); err == nil && sn >= 0 {
				q.Season = &sn
			}
		}
		q.EpisodeGroup = strings.TrimSpace(qv.Get("episode_group"))
		q.TotalEpisode = parseIntQuery(r, "total_episode", 0)
		return q
	}

	var raw map[string]any
	if err := decodeJSONBody(r, &raw); err != nil || raw == nil {
		return q
	}
	q.TMDBID = flexAnyToInt(raw["tmdbid"])
	if q.TMDBID <= 0 {
		q.TMDBID = flexAnyToInt(raw["tmdb_id"])
	}
	q.IMDBID = strings.TrimSpace(flexAnyToStr(raw["imdbid"]))
	if q.IMDBID == "" {
		q.IMDBID = strings.TrimSpace(flexAnyToStr(raw["imdb_id"]))
	}
	q.Title = strings.TrimSpace(flexAnyToStr(raw["title"]))
	q.Year = strings.TrimSpace(flexAnyToStr(raw["year"]))
	mt := domain.NormalizeMediaType(flexAnyToStr(raw["type"]))
	if mt == domain.MediaTypeUnknown {
		mt = domain.NormalizeMediaType(flexAnyToStr(raw["mtype"]))
	}
	q.MediaType = mt
	if sv, ok := raw["season"]; ok && sv != nil {
		if str, isStr := sv.(string); !isStr || strings.TrimSpace(str) != "" {
			sn := flexAnyToInt(sv)
			if sn >= 0 {
				q.Season = &sn
			}
		}
	}
	q.EpisodeGroup = strings.TrimSpace(flexAnyToStr(raw["episode_group"]))
	q.TotalEpisode = flexAnyToInt(raw["total_episode"])

	// 兼容 seasons（map[string][]int 或 []{season_number, episode_count}）与 season_info
	parseSeasonsField(raw["seasons"], q.ExpectedSeasons)
	if len(q.ExpectedSeasons) == 0 {
		parseSeasonsField(raw["season_info"], q.ExpectedSeasons)
	}
	if q.Season != nil && q.MediaType == domain.MediaTypeUnknown {
		q.MediaType = domain.MediaTypeTV
	}
	return q
}

func parseSeasonsField(raw any, dst map[int][]int) {
	if raw == nil || dst == nil {
		return
	}
	switch v := raw.(type) {
	case map[string]any:
		for k, val := range v {
			sn, err := strconv.Atoi(strings.TrimSpace(k))
			if err != nil || sn < 0 {
				continue
			}
			eps := parseIntListAny(val)
			if len(eps) > 0 {
				dst[sn] = eps
			}
		}
	case []any:
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			sn := flexAnyToInt(m["season_number"])
			if sn < 0 {
				continue
			}
			if epList := parseIntListAny(m["episodes"]); len(epList) > 0 {
				dst[sn] = epList
				continue
			}
			if cnt := flexAnyToInt(m["episode_count"]); cnt > 0 {
				eps := make([]int, cnt)
				for i := 0; i < cnt; i++ {
					eps[i] = i + 1
				}
				dst[sn] = eps
			}
		}
	}
}

func parseIntListAny(v any) []int {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	set := make(map[int]struct{}, len(arr))
	for _, it := range arr {
		switch x := it.(type) {
		case map[string]any:
			if ep := flexAnyToInt(x["episode_number"]); ep > 0 {
				set[ep] = struct{}{}
			} else if ep := flexAnyToInt(x["episode"]); ep > 0 {
				set[ep] = struct{}{}
			}
		default:
			if n := flexAnyToInt(it); n > 0 {
				set[n] = struct{}{}
			}
		}
	}
	return sortedIntSetKeys(set)
}

func sortedIntSetKeys(set map[int]struct{}) []int {
	if len(set) == 0 {
		return []int{}
	}
	out := make([]int, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func flexAnyToInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}

func flexAnyToStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

var (
	reSeasonRange  = regexp.MustCompile(`(?i)S?(\d+)\s*[-~]\s*S?(\d+)`)
	reEpisodeRange = regexp.MustCompile(`(?i)E?(\d+)\s*[-~]\s*E?(\d+)`)
	reNumToken     = regexp.MustCompile(`\d+`)
)

// parseNumberRangeString 解析存量 Python/Go 风格的季号或集号字符串（如 "S01" / "S01-S02" / "E01-E05" / "E01,E03" / "1,2,3"）。
func parseNumberRangeString(raw string, isSeason bool) []int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	set := make(map[int]struct{})
	for _, part := range strings.Split(s, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		re := reEpisodeRange
		if isSeason {
			re = reSeasonRange
		}
		if m := re.FindStringSubmatch(p); len(m) == 3 {
			start, _ := strconv.Atoi(m[1])
			end, _ := strconv.Atoi(m[2])
			if end < start {
				start, end = end, start
			}
			// 保护上限，防止误解析超大数字
			if end-start <= 2000 {
				for n := start; n <= end; n++ {
					if isSeason || n > 0 {
						set[n] = struct{}{}
					}
				}
			}
			continue
		}
		for _, tok := range reNumToken.FindAllString(p, -1) {
			if n, err := strconv.Atoi(tok); err == nil {
				if isSeason || n > 0 {
					set[n] = struct{}{}
				}
			}
		}
	}
	return sortedIntSetKeys(set)
}

func (s *Server) collectExistingLibraryState(ctx context.Context, q mediaServerCheckQuery) (movieExists bool, episodesBySeason map[int][]int) {
	episodesBySeason = make(map[int][]int)
	if s.deps.DB == nil {
		return false, episodesBySeason
	}
	seasonSets := make(map[int]map[int]struct{})
	addEp := func(season, ep int) {
		if season < 0 || ep <= 0 {
			return
		}
		if seasonSets[season] == nil {
			seasonSets[season] = make(map[int]struct{})
		}
		seasonSets[season][ep] = struct{}{}
	}

	// 1. 查询 mediaserveritem（按 q.MediaType 严格隔离 item_type，防同 TMDB ID 电影/剧集串台）
	var msWhere string
	var msArgs []any
	switch {
	case q.TMDBID > 0:
		msWhere = `tmdbid = ?`
		msArgs = []any{q.TMDBID}
	case q.IMDBID != "":
		msWhere = `LOWER(COALESCE(imdbid,'')) = LOWER(?)`
		msArgs = []any{q.IMDBID}
	case q.Title != "":
		if q.Year != "" {
			msWhere = `title = ? AND year = ?`
			msArgs = []any{q.Title, q.Year}
		} else {
			msWhere = `title = ?`
			msArgs = []any{q.Title}
		}
	}
	if msWhere != "" {
		switch q.MediaType {
		case domain.MediaTypeMovie:
			msWhere += ` AND LOWER(COALESCE(item_type,'')) IN ('movie', '电影')`
		case domain.MediaTypeTV:
			msWhere += ` AND LOWER(COALESCE(item_type,'')) IN ('series', '电视剧', 'tv', 'show')`
		}
		if rows, err := s.deps.DB.Query(ctx, `SELECT COALESCE(item_type,''), COALESCE(CAST(seasoninfo AS TEXT),'') FROM mediaserveritem WHERE `+msWhere, msArgs...); err == nil {
			defer rows.Close()
			for rows.Next() {
				var itemType, seasonInfo string
				if rows.Scan(&itemType, &seasonInfo) != nil {
					continue
				}
				normType := domain.NormalizeMediaType(itemType)
				if normType == domain.MediaTypeMovie {
					movieExists = true
				}
				if strings.TrimSpace(seasonInfo) != "" {
					var parsed map[string]any
					if json.Unmarshal([]byte(seasonInfo), &parsed) == nil {
						tmp := make(map[int][]int)
						parseSeasonsField(parsed, tmp)
						for sn, eps := range tmp {
							for _, ep := range eps {
								addEp(sn, ep)
							}
						}
					}
				}
			}
		}
	}

	// 2. 查询 transferhistory (仅成功记录 status = 1，并按 q.MediaType 严格隔离 type)
	var thWhere string
	var thArgs []any
	switch {
	case q.TMDBID > 0:
		thWhere = `tmdbid = ? AND status = ?`
		thArgs = []any{q.TMDBID, true}
	case q.IMDBID != "":
		thWhere = `LOWER(COALESCE(imdbid,'')) = LOWER(?) AND status = ?`
		thArgs = []any{q.IMDBID, true}
	case q.Title != "":
		if q.Year != "" {
			thWhere = `title = ? AND year = ? AND status = ?`
			thArgs = []any{q.Title, q.Year, true}
		} else {
			thWhere = `title = ? AND status = ?`
			thArgs = []any{q.Title, true}
		}
	}
	if thWhere != "" {
		switch q.MediaType {
		case domain.MediaTypeMovie:
			thWhere += ` AND LOWER(COALESCE(type,'')) IN ('movie', '电影')`
		case domain.MediaTypeTV:
			thWhere += ` AND LOWER(COALESCE(type,'')) IN ('series', '电视剧', 'tv', 'show')`
		}
		if rows, err := s.deps.DB.Query(ctx, `SELECT COALESCE(type,''), COALESCE(seasons,''), COALESCE(episodes,''), COALESCE(dest,'') FROM transferhistory WHERE `+thWhere, thArgs...); err == nil {
			defer rows.Close()
			for rows.Next() {
				var tp, seasonsRaw, episodesRaw, dest string
				if rows.Scan(&tp, &seasonsRaw, &episodesRaw, &dest) != nil {
					continue
				}
				normType := domain.NormalizeMediaType(tp)
				if normType == domain.MediaTypeMovie {
					movieExists = true
				}
				seasons := parseNumberRangeString(seasonsRaw, true)
				eps := parseNumberRangeString(episodesRaw, false)
				// 若整理历史字段缺失季集，尝试通过目标文件名补齐
				if (len(seasons) == 0 || len(eps) == 0) && dest != "" && s.deps.Recognizer != nil {
					if pm, perr := s.deps.Recognizer.Parse(ctx, filepath.Base(dest), "", extractDirChain(dest), true); perr == nil && pm != nil {
						if len(seasons) == 0 && pm.BeginSeason != nil {
							seasons = []int{*pm.BeginSeason}
						}
						if len(eps) == 0 {
							if len(pm.EpisodeList) > 0 {
								eps = append(eps, pm.EpisodeList...)
							} else if pm.BeginEpisode != nil {
								start := *pm.BeginEpisode
								end := start
								if pm.EndEpisode != nil && *pm.EndEpisode >= start {
									end = *pm.EndEpisode
								}
								for e := start; e <= end; e++ {
									eps = append(eps, e)
								}
							}
						}
					}
				}
				if len(eps) > 0 {
					if len(seasons) == 0 {
						seasons = []int{1}
					}
					for _, sn := range seasons {
						for _, ep := range eps {
							addEp(sn, ep)
						}
					}
				}
			}
		}
	}

	for sn, epSet := range seasonSets {
		episodesBySeason[sn] = sortedIntSetKeys(epSet)
	}
	return movieExists, episodesBySeason
}

func (s *Server) handleMediaServerExistsRemote(w http.ResponseWriter, r *http.Request) {
	q := decodeMediaServerCheckQuery(r)
	_, existing := s.collectExistingLibraryState(r.Context(), q)

	if q.Season != nil {
		eps := existing[*q.Season]
		if eps == nil {
			eps = []int{}
		}
		writeJSON(w, http.StatusOK, map[int][]int{*q.Season: eps})
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

func (s *Server) handleMediaServerNotExists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := decodeMediaServerCheckQuery(r)
	movieExists, existing := s.collectExistingLibraryState(ctx, q)

	if q.MediaType == domain.MediaTypeMovie {
		if movieExists {
			writeJSON(w, http.StatusOK, []notExistMediaInfoView{})
			return
		}
		writeJSON(w, http.StatusOK, []notExistMediaInfoView{{
			Season:       0,
			Episodes:     []int{},
			TotalEpisode: 0,
			StartEpisode: 0,
		}})
		return
	}

	// 补齐总季集元数据：优先用调用方传入，缺失时自动从 Metadata 刮削
	expected := q.ExpectedSeasons
	if len(expected) == 0 && q.TMDBID > 0 && s.deps.Metadata != nil {
		if res, err := s.deps.Metadata.Scrape(ctx, metadata.ScrapeQuery{
			TMDBID:          q.TMDBID,
			MediaType:       domain.MediaTypeTV,
			EpisodeGroup:    q.EpisodeGroup,
			IncludeCalendar: q.EpisodeGroup != "",
		}); err == nil && res != nil {
			if q.EpisodeGroup != "" && len(res.Seasons) > 0 {
				for _, sc := range res.Seasons {
					eps := make([]int, 0, len(sc.Episodes))
					for _, ep := range sc.Episodes {
						if ep.Episode > 0 {
							eps = append(eps, ep.Episode)
						}
					}
					if len(eps) > 0 {
						expected[sc.Season] = eps
					}
				}
			} else if res.Media != nil && len(res.Media.Seasons) > 0 {
				for sn, eps := range res.Media.Seasons {
					if len(eps) > 0 {
						cp := append([]int(nil), eps...)
						sort.Ints(cp)
						expected[sn] = cp
					}
				}
			}
		}
	}

	// 若指定了单季但总集数未在 seasons 中给出，使用 total_episode 兜底
	if q.Season != nil {
		sn := *q.Season
		if _, ok := expected[sn]; !ok && q.TotalEpisode > 0 {
			eps := make([]int, q.TotalEpisode)
			for i := 0; i < q.TotalEpisode; i++ {
				eps[i] = i + 1
			}
			expected[sn] = eps
		}
	}

	targetSeasons := make([]int, 0, len(expected))
	if q.Season != nil {
		if _, ok := expected[*q.Season]; ok {
			targetSeasons = append(targetSeasons, *q.Season)
		}
	} else {
		for sn := range expected {
			targetSeasons = append(targetSeasons, sn)
		}
		sort.Ints(targetSeasons)
	}

	notExists := make([]notExistMediaInfoView, 0)
	for _, sn := range targetSeasons {
		expEps := expected[sn]
		if len(expEps) == 0 {
			continue
		}
		existSet := make(map[int]struct{}, len(existing[sn]))
		for _, ep := range existing[sn] {
			existSet[ep] = struct{}{}
		}
		missing := make([]int, 0)
		for _, ep := range expEps {
			if _, ok := existSet[ep]; !ok {
				missing = append(missing, ep)
			}
		}
		if len(missing) == 0 {
			// 该季全部已入库，按老 Neo 契约不列入 notexists
			continue
		}
		sort.Ints(missing)
		startEp := expEps[0]
		notExists = append(notExists, notExistMediaInfoView{
			Season:       sn,
			Episodes:     missing,
			TotalEpisode: len(expEps),
			StartEpisode: startEp,
		})
	}
	writeJSON(w, http.StatusOK, notExists)
}

// ==================== 3. 文件管理独立原地刮削、下载、图片预览与目录识别 ====================

var (
	allowedImageExts = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
		".gif": true, ".bmp": true, ".avif": true, ".ico": true,
	}
	allowedDownloadExts = map[string]bool{
		// 视频
		".mp4": true, ".mkv": true, ".avi": true, ".mov": true, ".wmv": true,
		".flv": true, ".webm": true, ".ts": true, ".m2ts": true, ".iso": true,
		".rmvb": true, ".m4v": true, ".mpg": true, ".mpeg": true, ".strm": true,
		// 音频
		".mp3": true, ".flac": true, ".wav": true, ".aac": true, ".m4a": true,
		".ogg": true, ".opus": true, ".dts": true, ".ac3": true,
		// 字幕
		".srt": true, ".ass": true, ".ssa": true, ".sub": true, ".idx": true,
		".vtt": true, ".sup": true, ".lrc": true,
		// 图片
		".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
		".gif": true, ".bmp": true, ".avif": true, ".ico": true, ".tiff": true,
		// 元数据 / 种子 / 常规文本
		".nfo": true, ".xml": true, ".json": true, ".txt": true,
		".log": true, ".md": true, ".torrent": true, ".yaml": true, ".yml": true,
	}
	videoFileExts = map[string]bool{
		".mp4": true, ".mkv": true, ".avi": true, ".mov": true, ".wmv": true,
		".flv": true, ".webm": true, ".ts": true, ".m2ts": true, ".iso": true,
		".rmvb": true, ".m4v": true, ".mpg": true, ".mpeg": true, ".strm": true,
	}
	blockedSystemPrefixes = []string{
		"/etc", "/private/etc", "/proc", "/sys", "/dev", "/boot",
		"/sbin", "/usr/sbin", "/var/run", "/run",
	}
	blockedPathSegments = map[string]bool{
		".ssh": true, ".gnupg": true, ".aws": true, ".kube": true, ".git": true,
	}
	blockedFileNames = map[string]bool{
		"user.db": true, "user.db-wal": true, "user.db-shm": true,
		"app.env": true, ".env": true, "passwd": true, "shadow": true,
		"sudoers": true, "id_rsa": true, "id_ed25519": true, "id_ecdsa": true,
		"authorized_keys": true, "known_hosts": true, "credentials": true,
	}
)

// extractDirChain 按从上到下顺序（祖父 -> 父目录）提取路径的上级目录名链，与 NeoLex DirChain 契约一致。
func extractDirChain(rawPath string) []string {
	p := strings.ReplaceAll(strings.TrimSpace(rawPath), `\`, "/")
	p = strings.TrimRight(p, "/")
	if p == "" || !strings.Contains(p, "/") {
		return nil
	}
	dir := filepath.ToSlash(filepath.Dir(p))
	if dir == "" || dir == "." || dir == "/" {
		return nil
	}
	parts := strings.Split(dir, "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		s := strings.TrimSpace(seg)
		if s == "" || s == "." {
			continue
		}
		out = append(out, s)
	}
	if len(out) > 4 {
		out = out[len(out)-4:]
	}
	return out
}

func hasDotDotSegment(raw string) bool {
	replaced := strings.ReplaceAll(raw, `\`, "/")
	for _, seg := range strings.Split(replaced, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (s *Server) isBlockedSensitivePath(p string) bool {
	clean := filepath.Clean(p)
	low := strings.ToLower(filepath.ToSlash(clean))
	if clean == "/" || clean == "." {
		return true
	}
	for _, pref := range blockedSystemPrefixes {
		if low == pref || strings.HasPrefix(low, pref+"/") {
			return true
		}
	}
	for _, seg := range strings.Split(low, "/") {
		if blockedPathSegments[seg] {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(clean))
	if blockedFileNames[base] || strings.HasSuffix(base, ".db") || strings.HasSuffix(base, ".sqlite") || strings.HasSuffix(base, ".sqlite3") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return true
	}
	// 禁止泄露当前实例的 DB 文件或 ConfigDir 中的数据库/敏感凭证
	if s.deps.Config != nil && s.deps.Config.Bootstrap != nil {
		if dbPath := strings.TrimSpace(s.deps.Config.Bootstrap.DBSQLitePath); dbPath != "" {
			if absDB, err := filepath.Abs(dbPath); err == nil {
				if realDB, err := filepath.EvalSymlinks(absDB); err == nil {
					absDB = realDB
				}
				if filepath.Clean(clean) == filepath.Clean(absDB) {
					return true
				}
			}
		}
	}
	return false
}

func (s *Server) validateSafeLocalReadFile(rawPath string, imageOnly bool) (string, os.FileInfo, int, string) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
		return "", nil, http.StatusBadRequest, "缺少有效文件路径"
	}
	if hasDotDotSegment(trimmed) {
		return "", nil, http.StatusForbidden, "非法路径：禁止路径穿越"
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", nil, http.StatusBadRequest, "仅支持绝对路径"
	}
	if s.isBlockedSensitivePath(clean) {
		return "", nil, http.StatusForbidden, "禁止访问系统敏感路径"
	}

	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, http.StatusNotFound, "文件不存在"
		}
		return "", nil, http.StatusForbidden, "无法访问目标文件"
	}
	if s.isBlockedSensitivePath(resolved) {
		return "", nil, http.StatusForbidden, "禁止访问系统敏感路径"
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, http.StatusNotFound, "文件不存在"
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return "", nil, http.StatusBadRequest, "目标不是可读取的常规文件"
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	if imageOnly {
		if !allowedImageExts[ext] {
			return "", nil, http.StatusForbidden, "不支持的图片文件扩展名"
		}
		if info.Size() > 20*1024*1024 {
			return "", nil, http.StatusRequestEntityTooLarge, "图片文件超过 20MB 预览上限"
		}
	} else {
		if !allowedDownloadExts[ext] {
			return "", nil, http.StatusForbidden, "不支持下载该扩展名文件"
		}
	}
	return resolved, info, 0, ""
}

func (s *Server) extractStoragePathFromReq(r *http.Request) (storage, targetPath string) {
	storage = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("storage")))
	targetPath = strings.TrimSpace(r.URL.Query().Get("path"))
	if targetPath == "" && r.Method == http.MethodPost {
		var body struct {
			Storage string `json:"storage"`
			Path    string `json:"path"`
		}
		if decodeJSONBody(r, &body) == nil {
			if storage == "" {
				storage = strings.ToLower(strings.TrimSpace(body.Storage))
			}
			targetPath = strings.TrimSpace(body.Path)
		}
	}
	if storage == "" {
		storage = "local"
	}
	return storage, targetPath
}

func (s *Server) handleStorageDownload(w http.ResponseWriter, r *http.Request) {
	storage, rawPath := s.extractStoragePathFromReq(r)
	if storage != "local" {
		writeDetailError(w, http.StatusBadRequest, "当前仅支持下载本地存储文件")
		return
	}
	resolved, info, status, msg := s.validateSafeLocalReadFile(rawPath, false)
	if status != 0 {
		writeDetailError(w, status, msg)
		return
	}
	f, err := os.Open(resolved)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "打开文件失败")
		return
	}
	defer f.Close()

	baseName := filepath.Base(resolved)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
		strings.ReplaceAll(baseName, `"`, `_`), url.PathEscape(baseName)))
	http.ServeContent(w, r, baseName, info.ModTime(), f)
}

func (s *Server) handleStorageImage(w http.ResponseWriter, r *http.Request) {
	storage, rawPath := s.extractStoragePathFromReq(r)
	if storage != "local" {
		writeDetailError(w, http.StatusBadRequest, "当前仅支持预览本地存储图片")
		return
	}
	resolved, info, status, msg := s.validateSafeLocalReadFile(rawPath, true)
	if status != 0 {
		writeDetailError(w, status, msg)
		return
	}
	f, err := os.Open(resolved)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "读取图片失败")
		return
	}
	defer f.Close()

	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(resolved)))
	if ct == "" || !strings.HasPrefix(ct, "image/") {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, filepath.Base(resolved), info.ModTime(), f)
}

func (s *Server) handleMediaRecognizeFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" {
		writeDetailError(w, http.StatusBadRequest, "缺少 path 参数")
		return
	}
	dirChain := extractDirChain(rawPath)
	baseName := filepath.Base(strings.ReplaceAll(rawPath, `\`, "/"))

	var parsed *domain.ParsedMedia
	var media *domain.MediaInfo
	if s.deps.MediaChain != nil {
		parsed, media, _ = s.deps.MediaChain.Recognize(ctx, baseName, "", dirChain, true)
	} else if s.deps.Recognizer != nil {
		parsed, _ = s.deps.Recognizer.Parse(ctx, baseName, "", dirChain, true)
	}
	if parsed == nil {
		parsed = &domain.ParsedMedia{
			IsFile:    true,
			OrgString: baseName,
			DirChain:  dirChain,
			Title:     baseName,
			Type:      domain.MediaTypeUnknown,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"path":       rawPath,
		"meta_info":  parsed,
		"media_info": media,
		"data": map[string]any{
			"path":       rawPath,
			"meta_info":  parsed,
			"media_info": media,
		},
	})
}

// Kodi/Emby 兼容 NFO XML 模型。
type nfoUniqueID struct {
	Type    string `xml:"type,attr"`
	Default bool   `xml:"default,attr,omitempty"`
	Value   string `xml:",chardata"`
}

type nfoMovie struct {
	XMLName       xml.Name      `xml:"movie"`
	Title         string        `xml:"title"`
	OriginalTitle string        `xml:"originaltitle,omitempty"`
	Year          string        `xml:"year,omitempty"`
	TMDBID        int           `xml:"tmdbid,omitempty"`
	IMDBID        string        `xml:"imdbid,omitempty"`
	UniqueIDs     []nfoUniqueID `xml:"uniqueid,omitempty"`
	Plot          string        `xml:"plot,omitempty"`
	Rating        float64       `xml:"rating,omitempty"`
	Premiered     string        `xml:"premiered,omitempty"`
	Runtime       int           `xml:"runtime,omitempty"`
	Genres        []string      `xml:"genre,omitempty"`
}

type nfoTVShow struct {
	XMLName       xml.Name      `xml:"tvshow"`
	Title         string        `xml:"title"`
	OriginalTitle string        `xml:"originaltitle,omitempty"`
	Year          string        `xml:"year,omitempty"`
	TMDBID        int           `xml:"tmdbid,omitempty"`
	IMDBID        string        `xml:"imdbid,omitempty"`
	TVDBID        string        `xml:"tvdbid,omitempty"`
	UniqueIDs     []nfoUniqueID `xml:"uniqueid,omitempty"`
	Plot          string        `xml:"plot,omitempty"`
	Rating        float64       `xml:"rating,omitempty"`
	Premiered     string        `xml:"premiered,omitempty"`
	Genres        []string      `xml:"genre,omitempty"`
}

type nfoEpisodeDetails struct {
	XMLName   xml.Name      `xml:"episodedetails"`
	Title     string        `xml:"title"`
	ShowTitle string        `xml:"showtitle,omitempty"`
	Season    int           `xml:"season"`
	Episode   int           `xml:"episode"`
	Year      string        `xml:"year,omitempty"`
	TMDBID    int           `xml:"tmdbid,omitempty"`
	IMDBID    string        `xml:"imdbid,omitempty"`
	UniqueIDs []nfoUniqueID `xml:"uniqueid,omitempty"`
	Plot      string        `xml:"plot,omitempty"`
	Rating    float64       `xml:"rating,omitempty"`
	Aired     string        `xml:"aired,omitempty"`
}

func buildNFOUniqueIDs(m *domain.MediaInfo) []nfoUniqueID {
	var ids []nfoUniqueID
	if m == nil {
		return ids
	}
	if m.TMDBID > 0 {
		ids = append(ids, nfoUniqueID{Type: "tmdb", Default: true, Value: strconv.Itoa(m.TMDBID)})
	}
	if strings.TrimSpace(m.IMDBID) != "" {
		ids = append(ids, nfoUniqueID{Type: "imdb", Default: len(ids) == 0, Value: strings.TrimSpace(m.IMDBID)})
	}
	if strings.TrimSpace(m.TVDBID) != "" {
		ids = append(ids, nfoUniqueID{Type: "tvdb", Value: strings.TrimSpace(m.TVDBID)})
	}
	return ids
}

func marshalNFOXML(v any) ([]byte, error) {
	body, err := xml.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	buf.Write(body)
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

func atomicWriteFile(targetPath string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var rb [6]byte
	_, _ = rand.Read(rb[:])
	tmpPath := filepath.Join(dir, "."+filepath.Base(targetPath)+".tmp."+hex.EncodeToString(rb[:]))
	if err := os.WriteFile(tmpPath, content, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (s *Server) handleMediaScrape(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	storage := strings.ToLower(strings.TrimSpace(r.PathValue("storage")))
	if storage == "" {
		storage = "local"
	}
	var req struct {
		Storage     string `json:"storage"`
		Path        string `json:"path"`
		Name        string `json:"name"`
		Type        string `json:"type"`
		MediaSource string `json:"media_source"`
		MediaID     string `json:"media_id"`
		TMDBID      int    `json:"tmdbid"`
		TypeName    string `json:"type_name"`
	}
	_ = decodeJSONBody(r, &req)
	targetPath := strings.TrimSpace(req.Path)
	if targetPath == "" {
		targetPath = strings.TrimSpace(r.URL.Query().Get("path"))
	}
	if targetPath == "" || hasDotDotSegment(targetPath) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "刮削路径无效"})
		return
	}
	if storage != "local" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "当前仅支持本地存储原地刮削"})
		return
	}
	cleanPath := filepath.Clean(targetPath)
	if !filepath.IsAbs(cleanPath) || s.isBlockedSensitivePath(cleanPath) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "禁止刮削非法或系统敏感路径"})
		return
	}
	info, err := os.Stat(cleanPath)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "刮削路径不存在"})
		return
	}

	mediaSource := strings.ToLower(strings.TrimSpace(req.MediaSource))
	if mediaSource == "" {
		mediaSource = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("media_source")))
	}
	mediaID := strings.TrimSpace(req.MediaID)
	if mediaID == "" {
		mediaID = strings.TrimSpace(r.URL.Query().Get("media_id"))
	}
	tmdbID := req.TMDBID
	if tmdbID <= 0 {
		tmdbID = parseIntQuery(r, "tmdbid", 0)
	}
	typeHint := domain.NormalizeMediaType(req.TypeName)
	if typeHint == domain.MediaTypeUnknown {
		typeHint = domain.NormalizeMediaType(r.URL.Query().Get("type_name"))
	}

	dirChain := extractDirChain(cleanPath)
	baseName := filepath.Base(cleanPath)
	isFile := !info.IsDir()

	var parsed *domain.ParsedMedia
	var media *domain.MediaInfo

	// 若调用方显式指定了 tmdbid / media_id，直接走精确刮削；否则走 MediaChain.Recognize
	if (tmdbID > 0 || mediaID != "") && s.deps.Metadata != nil {
		if s.deps.Recognizer != nil {
			parsed, _ = s.deps.Recognizer.Parse(ctx, baseName, "", dirChain, isFile)
		}
		sq := metadata.ScrapeQuery{MediaType: typeHint}
		if tmdbID > 0 {
			sq.TMDBID = tmdbID
		} else if mediaID != "" {
			switch mediaSource {
			case "douban":
				sq.DoubanID = mediaID
			case "bangumi":
				sq.BangumiID, _ = strconv.Atoi(mediaID)
			case "anilist":
				sq.AniListID, _ = strconv.Atoi(mediaID)
			default:
				sq.TMDBID, _ = strconv.Atoi(mediaID)
			}
		}
		if res, serr := s.deps.Metadata.Scrape(ctx, sq); serr == nil && res != nil && res.Media != nil {
			media = res.Media
		}
	}

	if media == nil {
		if s.deps.MediaChain != nil {
			parsed, media, _ = s.deps.MediaChain.Recognize(ctx, baseName, "", dirChain, isFile)
		} else if s.deps.Recognizer != nil {
			parsed, _ = s.deps.Recognizer.Parse(ctx, baseName, "", dirChain, isFile)
			if parsed != nil && s.deps.Metadata != nil && strings.TrimSpace(parsed.Title) != "" {
				sq := metadata.ScrapeQuery{
					Title:     parsed.Title,
					Year:      parsed.Year,
					MediaType: parsed.Type,
				}
				if parsed.ExplicitTMDBID != nil && *parsed.ExplicitTMDBID > 0 {
					sq.TMDBID = *parsed.ExplicitTMDBID
				}
				if res, serr := s.deps.Metadata.Scrape(ctx, sq); serr == nil && res != nil && res.Media != nil {
					media = res.Media
				}
			}
		}
	}

	// 若未命中远端元数据但本地解析出有效标题，使用解析结果构造基础 MediaInfo 完成本地 NFO 写入
	if media == nil && parsed != nil && strings.TrimSpace(parsed.Title) != "" {
		mt := typeHint
		if mt == domain.MediaTypeUnknown {
			mt = parsed.Type
		}
		if mt == domain.MediaTypeUnknown {
			mt = domain.MediaTypeMovie
		}
		media = &domain.MediaInfo{
			Title: strings.TrimSpace(parsed.Title),
			Year:  strings.TrimSpace(parsed.Year),
			Type:  mt,
		}
		if parsed.ExplicitTMDBID != nil {
			media.TMDBID = *parsed.ExplicitTMDBID
		}
	}
	if media == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "刮削失败，无法识别媒体信息"})
		return
	}
	if typeHint != domain.MediaTypeUnknown {
		media.Type = typeHint
	}

	nfoFiles := make([]string, 0)
	posterDir := cleanPath
	if isFile {
		posterDir = filepath.Dir(cleanPath)
	}

	if media.Type == domain.MediaTypeTV {
		tvNFOBytes, err := marshalNFOXML(nfoTVShow{
			Title:         media.Title,
			OriginalTitle: media.OriginalTitle,
			Year:          media.Year,
			TMDBID:        media.TMDBID,
			IMDBID:        media.IMDBID,
			TVDBID:        media.TVDBID,
			UniqueIDs:     buildNFOUniqueIDs(media),
			Plot:          media.Overview,
			Rating:        media.VoteAverage,
			Premiered:     media.ReleaseDate,
			Genres:        media.Genres,
		})
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "生成剧集 NFO 失败: " + err.Error()})
			return
		}

		if !isFile {
			// 目录刮削：写入 tvshow.nfo 并为子视频文件生成 episodedetails .nfo
			tvNFOPath := filepath.Join(cleanPath, "tvshow.nfo")
			if err := atomicWriteFile(tvNFOPath, tvNFOBytes, 0o644); err != nil {
				writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "写入 tvshow.nfo 失败: " + err.Error()})
				return
			}
			nfoFiles = append(nfoFiles, tvNFOPath)

			// 扫描该目录及 Season 子目录下的视频文件生成单集 NFO
			_ = s.writeDirectoryEpisodeNFOs(ctx, cleanPath, media, &nfoFiles)
		} else {
			// 单文件刮削：写入同名 episodedetails .nfo，若目录缺 tvshow.nfo 同步补写
			epNFOPath := replaceFileExt(cleanPath, ".nfo")
			epXML, err := s.buildEpisodeNFOBytes(ctx, cleanPath, parsed, media)
			if err != nil {
				writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "生成单集 NFO 失败: " + err.Error()})
				return
			}
			if err := atomicWriteFile(epNFOPath, epXML, 0o644); err != nil {
				writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "写入单集 NFO 失败: " + err.Error()})
				return
			}
			nfoFiles = append(nfoFiles, epNFOPath)

			tvShowDir := posterDir
			if strings.HasPrefix(strings.ToLower(filepath.Base(posterDir)), "season") {
				tvShowDir = filepath.Dir(posterDir)
				posterDir = tvShowDir
			}
			tvNFOPath := filepath.Join(tvShowDir, "tvshow.nfo")
			if _, statErr := os.Stat(tvNFOPath); os.IsNotExist(statErr) && !s.isBlockedSensitivePath(tvShowDir) {
				if err := atomicWriteFile(tvNFOPath, tvNFOBytes, 0o644); err == nil {
					nfoFiles = append(nfoFiles, tvNFOPath)
				}
			}
		}
	} else {
		// 电影刮削：文件写同名 .nfo，目录写 movie.nfo
		nfoPath := filepath.Join(cleanPath, "movie.nfo")
		if isFile {
			nfoPath = replaceFileExt(cleanPath, ".nfo")
		}
		movieXML, err := marshalNFOXML(nfoMovie{
			Title:         media.Title,
			OriginalTitle: media.OriginalTitle,
			Year:          media.Year,
			TMDBID:        media.TMDBID,
			IMDBID:        media.IMDBID,
			UniqueIDs:     buildNFOUniqueIDs(media),
			Plot:          media.Overview,
			Rating:        media.VoteAverage,
			Premiered:     media.ReleaseDate,
			Runtime:       media.Runtime,
			Genres:        media.Genres,
		})
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "生成电影 NFO 失败: " + err.Error()})
			return
		}
		if err := atomicWriteFile(nfoPath, movieXML, 0o644); err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "写入电影 NFO 失败: " + err.Error()})
			return
		}
		nfoFiles = append(nfoFiles, nfoPath)
	}

	// 若含 poster_path，同步尝试原子下载同级 poster.jpg（失败不阻断 NFO 刮削成功）
	posterSavedPath := ""
	posterDownloaded := false
	posterErr := ""
	if pURL := strings.TrimSpace(media.PosterPath); strings.HasPrefix(pURL, "http://") || strings.HasPrefix(pURL, "https://") {
		dstPoster := filepath.Join(posterDir, "poster.jpg")
		if err := s.downloadPosterImageAtomic(ctx, pURL, dstPoster); err != nil {
			posterErr = err.Error()
		} else {
			posterSavedPath = dstPoster
			posterDownloaded = true
		}
	}

	firstNFO := ""
	if len(nfoFiles) > 0 {
		firstNFO = nfoFiles[0]
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: cleanPath + " 刮削完成",
		Data: map[string]any{
			"path":              cleanPath,
			"nfo_path":          firstNFO,
			"nfo_files":         nfoFiles,
			"poster_path":       posterSavedPath,
			"poster_downloaded": posterDownloaded,
			"poster_error":      posterErr,
			"media_info":        media,
			"meta_info":         parsed,
		},
	})
}

func replaceFileExt(path, newExt string) string {
	ext := filepath.Ext(path)
	if ext == "" {
		return path + newExt
	}
	return strings.TrimSuffix(path, ext) + newExt
}

func (s *Server) buildEpisodeNFOBytes(ctx context.Context, filePath string, parsed *domain.ParsedMedia, media *domain.MediaInfo) ([]byte, error) {
	pm := parsed
	if pm == nil && s.deps.Recognizer != nil {
		pm, _ = s.deps.Recognizer.Parse(ctx, filepath.Base(filePath), "", extractDirChain(filePath), true)
	}
	season := 1
	episode := 1
	if pm != nil {
		if pm.BeginSeason != nil && *pm.BeginSeason >= 0 {
			season = *pm.BeginSeason
		}
		if pm.BeginEpisode != nil && *pm.BeginEpisode > 0 {
			episode = *pm.BeginEpisode
		}
	} else if media.Season != nil && *media.Season >= 0 {
		season = *media.Season
	}
	epTitle := fmt.Sprintf("第 %d 集", episode)
	epPlot := media.Overview
	epAired := media.ReleaseDate
	epRating := media.VoteAverage
	return marshalNFOXML(nfoEpisodeDetails{
		Title:     epTitle,
		ShowTitle: media.Title,
		Season:    season,
		Episode:   episode,
		Year:      media.Year,
		TMDBID:    media.TMDBID,
		IMDBID:    media.IMDBID,
		UniqueIDs: buildNFOUniqueIDs(media),
		Plot:      epPlot,
		Rating:    epRating,
		Aired:     epAired,
	})
}

func (s *Server) writeDirectoryEpisodeNFOs(ctx context.Context, rootDir string, media *domain.MediaInfo, outFiles *[]string) error {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return err
	}
	writeVideoFile := func(fullPath string) {
		if !videoFileExts[strings.ToLower(filepath.Ext(fullPath))] {
			return
		}
		epXML, err := s.buildEpisodeNFOBytes(ctx, fullPath, nil, media)
		if err != nil {
			return
		}
		nfoPath := replaceFileExt(fullPath, ".nfo")
		if err := atomicWriteFile(nfoPath, epXML, 0o644); err == nil {
			*outFiles = append(*outFiles, nfoPath)
		}
	}
	for _, e := range entries {
		full := filepath.Join(rootDir, e.Name())
		if !e.IsDir() {
			writeVideoFile(full)
			continue
		}
		// 仅向下扫描一层 Season 目录，避免深层遍历耗时
		if strings.HasPrefix(strings.ToLower(e.Name()), "season") {
			if subEntries, err := os.ReadDir(full); err == nil {
				for _, se := range subEntries {
					if !se.IsDir() {
						writeVideoFile(filepath.Join(full, se.Name()))
					}
				}
			}
		}
	}
	return nil
}

func (s *Server) downloadPosterImageAtomic(ctx context.Context, imgURL, dstPath string) error {
	dlCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cli := s.newConfiguredHTTPClient(dlCtx, 8*time.Second, true)
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, imgURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MoviePilot-Neo-Go/1.0)")
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("海报下载 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("海报内容为空")
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.HasPrefix(ct, "image/") && !strings.HasPrefix(ct, "application/octet-stream") {
		return fmt.Errorf("非有效图片类型: %s", ct)
	}
	return atomicWriteFile(dstPath, data, 0o644)
}

// ==================== 5. 顶栏 3 大系统工具真实后端 ====================

type netTestTarget struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Icon     string `json:"icon"`
	URL      string `json:"url"`
	Category string `json:"category"`
	Proxy    bool   `json:"proxy"`
}

func (s *Server) buildNetTestTargets(ctx context.Context) []netTestTarget {
	tmdbDomain := "api.themoviedb.org"
	tmdbImgDomain := "image.tmdb.org"
	if s.deps.Config != nil {
		if d := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_DOMAIN", "")); d != "" {
			tmdbDomain = d
		}
		if d := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_IMAGE_DOMAIN", "")); d != "" {
			tmdbImgDomain = d
		}
	}

	targets := []netTestTarget{
		{ID: "tmdb_api", Name: "TMDB API", Icon: "tmdb", URL: normalizeDomainToBaseURL(tmdbDomain, "/3/configuration"), Category: "metadata", Proxy: true},
		{ID: "tmdb_image", Name: "TMDB 图片", Icon: "tmdb", URL: normalizeDomainToBaseURL(tmdbImgDomain, "/t/p/w92/wwemzKWzjKYJFfCeiB57q3r4Bcm.png"), Category: "metadata", Proxy: true},
		{ID: "douban", Name: "豆瓣", Icon: "douban", URL: "https://movie.douban.com/", Category: "metadata", Proxy: false},
		{ID: "bangumi", Name: "Bangumi", Icon: "bangumi", URL: "https://api.bgm.tv/v0/subjects/1", Category: "metadata", Proxy: true},
		{ID: "anilist", Name: "AniList", Icon: "anilist", URL: "https://anilist.co/", Category: "metadata", Proxy: true},
		{ID: "github", Name: "GitHub", Icon: "github", URL: "https://github.com/", Category: "system", Proxy: true},
	}

	// 动态追加已配置媒体服务器实例（Emby / Jellyfin）
	if s.deps.MediaServer != nil {
		names := s.deps.MediaServer.ListNames()
		sort.Strings(names)
		for _, n := range names {
			if cli, err := s.deps.MediaServer.GetClient(n); err == nil && cli != nil {
				cfg := cli.Config()
				host := strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
				if host != "" {
					probePath := "/System/Info/Public"
					switch strings.ToLower(cfg.Type) {
					case "emby":
						if strings.HasSuffix(strings.ToLower(host), "/emby") {
							probePath = "/System/Info/Public"
						} else {
							probePath = "/emby/System/Info/Public"
						}
					case "plex":
						probePath = "/identity"
					}
					targets = append(targets, netTestTarget{
						ID:       "mediaserver:" + n,
						Name:     "媒体服务器 · " + n,
						Icon:     strings.ToLower(cfg.Type),
						URL:      host + probePath,
						Category: "mediaserver",
						Proxy:    false,
					})
				}
			}
		}
	}

	// 动态追加已配置下载器实例
	if s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(ctx, "Downloaders"); ok {
			if arr, ok := raw.([]any); ok {
				for _, it := range arr {
					m, ok := it.(map[string]any)
					if !ok {
						continue
					}
					name := strings.TrimSpace(flexAnyToStr(m["name"]))
					tp := strings.ToLower(strings.TrimSpace(flexAnyToStr(m["type"])))
					var host string
					if cfgMap, ok := m["config"].(map[string]any); ok {
						host = strings.TrimRight(strings.TrimSpace(flexAnyToStr(cfgMap["host"])), "/")
					}
					if name != "" && host != "" {
						targets = append(targets, netTestTarget{
							ID:       "downloader:" + name,
							Name:     "下载器 · " + name,
							Icon:     tp,
							URL:      host,
							Category: "downloader",
							Proxy:    false,
						})
					}
				}
			}
		}
	}
	return targets
}

func (s *Server) handleSystemNetTestTargets(w http.ResponseWriter, r *http.Request) {
	targets := s.buildNetTestTargets(r.Context())
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    targets,
	})
}

func (s *Server) handleSystemNetTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetID := strings.TrimSpace(r.URL.Query().Get("target_id"))
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	useProxy := false
	targetName := rawURL

	targets := s.buildNetTestTargets(ctx)
	if targetID != "" {
		found := false
		for _, t := range targets {
			if t.ID == targetID {
				rawURL = t.URL
				useProxy = t.Proxy
				targetName = t.Name
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "测试目标不存在: " + targetID})
			return
		}
	} else if rawURL != "" {
		for _, t := range targets {
			if t.URL == rawURL {
				useProxy = t.Proxy
				targetName = t.Name
				break
			}
		}
	} else {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少 target_id 或 url 参数"})
		return
	}

	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "仅支持有效的 http/https 地址"})
		return
	}
	// 拦截云主机元数据 IP
	if host := strings.ToLower(u.Hostname()); host == "169.254.169.254" || host == "metadata.google.internal" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "禁止探测云元数据地址"})
		return
	}

	testCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	// 1. 媒体服务器优先调用已注册客户端真实探活（走真实 API + GET + 鉴权头 + 自动处理 /emby 前缀，根治 Emby 4.x HEAD 404）
	if strings.HasPrefix(targetID, "mediaserver:") && s.deps.MediaServer != nil {
		msName := strings.TrimPrefix(targetID, "mediaserver:")
		if msCli, merr := s.deps.MediaServer.GetClient(msName); merr == nil && msCli != nil {
			start := time.Now()
			terr := msCli.TestConnection(testCtx)
			elapsedMs := time.Since(start).Milliseconds()
			if terr == nil {
				writeJSON(w, http.StatusOK, APIResponse{
					Success: true,
					Message: fmt.Sprintf("HTTP 200 (%dms)", elapsedMs),
					Data: map[string]any{
						"time":        elapsedMs,
						"latency_ms":  elapsedMs,
						"status_code": http.StatusOK,
						"url":         rawURL,
						"method":      http.MethodGet,
					},
				})
				return
			}
			writeJSON(w, http.StatusOK, APIResponse{
				Success: false,
				Message: fmt.Sprintf("%s 连接失败: %s", targetName, terr.Error()),
				Data: map[string]any{
					"time":        elapsedMs,
					"latency_ms":  elapsedMs,
					"status_code": 0,
					"url":         rawURL,
					"method":      http.MethodGet,
				},
			})
			return
		}
	}

	// 2. 下载器优先调用已注册驱动真实探活（避免 qBittorrent 5.x 根路径 HEAD 返回 403/405 误报）
	if strings.HasPrefix(targetID, "downloader:") && s.deps.Downloader != nil {
		dlName := strings.TrimPrefix(targetID, "downloader:")
		if drv, derr := s.deps.Downloader.Get(dlName); derr == nil && drv != nil {
			start := time.Now()
			ver, perr := drv.Ping(testCtx)
			elapsedMs := time.Since(start).Milliseconds()
			if perr == nil {
				msg := fmt.Sprintf("HTTP 200 (%dms)", elapsedMs)
				if v := strings.TrimSpace(ver); v != "" {
					msg = fmt.Sprintf("HTTP 200 · %s (%dms)", v, elapsedMs)
				}
				writeJSON(w, http.StatusOK, APIResponse{
					Success: true,
					Message: msg,
					Data: map[string]any{
						"time":        elapsedMs,
						"latency_ms":  elapsedMs,
						"status_code": http.StatusOK,
						"url":         rawURL,
						"method":      http.MethodGet,
					},
				})
				return
			}
			writeJSON(w, http.StatusOK, APIResponse{
				Success: false,
				Message: fmt.Sprintf("%s 连接失败: %s", targetName, perr.Error()),
				Data: map[string]any{
					"time":        elapsedMs,
					"latency_ms":  elapsedMs,
					"status_code": 0,
					"url":         rawURL,
					"method":      http.MethodGet,
				},
			})
			return
		}
	}

	cli := s.newConfiguredHTTPClient(testCtx, 8*time.Second, useProxy)

	// 实际探测地址：对 TMDB API 自动附带已配置的只读 api_key（绝不回显至响应 JSON）
	probeURL := rawURL
	if strings.Contains(strings.ToLower(u.Hostname()), "themoviedb.org") && strings.Contains(u.Path, "/3/") && !strings.Contains(rawURL, "api_key=") {
		tmdbKey := ""
		if s.deps.Config != nil {
			tmdbKey = strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_KEY", ""))
		}
		if tmdbKey == "" {
			tmdbKey = "db55323b8d3e4154498498a75642b381"
		}
		sep := "?"
		if strings.Contains(probeURL, "?") {
			sep = "&"
		}
		probeURL = probeURL + sep + "api_key=" + url.QueryEscape(tmdbKey)
	}

	// 豆瓣等启用 WAF 反爬或 Emby 等仅允许 GET 的 REST 端点直接走 GET；其余目标优先 HEAD，遇 400/403/404/405/501 自动回退 GET
	isDouban := targetID == "douban" || strings.Contains(strings.ToLower(u.Hostname()), "douban.com")
	methods := []string{http.MethodHead, http.MethodGet}
	if isDouban || strings.HasPrefix(targetID, "mediaserver:") {
		methods = []string{http.MethodGet}
	}

	start := time.Now()
	var resp *http.Response
	usedMethod := methods[0]
	for _, method := range methods {
		usedMethod = method
		req, rerr := http.NewRequestWithContext(testCtx, method, probeURL, nil)
		if rerr != nil {
			err = rerr
			break
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,application/json;q=0.8,*/*;q=0.7")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
		if isDouban {
			req.Header.Set("Referer", "https://movie.douban.com/")
		}
		resp, err = cli.Do(req)
		if err != nil {
			if method == http.MethodHead {
				continue
			}
			break
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if method == http.MethodHead && (resp.StatusCode == http.StatusBadRequest ||
			resp.StatusCode == http.StatusForbidden ||
			resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusMethodNotAllowed ||
			resp.StatusCode == http.StatusNotImplemented) {
			continue
		}
		break
	}
	elapsedMs := time.Since(start).Milliseconds()

	if err != nil || resp == nil {
		errMsg := "连接失败"
		if err != nil {
			errMsg = err.Error()
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: false,
			Message: fmt.Sprintf("%s 连接失败: %s", targetName, errMsg),
			Data: map[string]any{
				"time":        elapsedMs,
				"latency_ms":  elapsedMs,
				"status_code": 0,
				"url":         rawURL,
				"method":      usedMethod,
			},
		})
		return
	}

	ok := resp.StatusCode >= 200 && resp.StatusCode < 400
	msg := fmt.Sprintf("HTTP %d (%dms)", resp.StatusCode, elapsedMs)
	if !ok {
		msg = fmt.Sprintf("%s 返回错误状态码 HTTP %d", targetName, resp.StatusCode)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: ok,
		Message: msg,
		Data: map[string]any{
			"time":        elapsedMs,
			"latency_ms":  elapsedMs,
			"status_code": resp.StatusCode,
			"url":         rawURL,
			"method":      usedMethod,
		},
	})
}

type systemModuleMeta struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NameI18n   string `json:"name_i18n"`
	NameKey    string `json:"name_key"`
	Category   string `json:"category"`
	Configured bool   `json:"configured"`
}

func (s *Server) handleSystemModuleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tmdbConfigured := false
	if s.deps.Config != nil && strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_KEY", "")) != "" {
		tmdbConfigured = true
	}
	dlCount := 0
	if s.deps.Downloader != nil {
		dlCount = len(s.deps.Downloader.ListNames())
	}
	msCount := 0
	if s.deps.MediaServer != nil {
		msCount = len(s.deps.MediaServer.ListNames())
	}

	modules := []systemModuleMeta{
		{ID: "database", Name: "数据库连接", NameI18n: "数据库连接", NameKey: "system.modules.database.name", Category: "infra", Configured: s.deps.DB != nil},
		{ID: "metadata", Name: "TMDB 元数据", NameI18n: "TMDB 元数据", NameKey: "system.modules.metadata.name", Category: "metadata", Configured: s.deps.Metadata != nil || tmdbConfigured},
		{ID: "downloader", Name: "下载器实例", NameI18n: "下载器实例", NameKey: "system.modules.downloader.name", Category: "download", Configured: dlCount > 0},
		{ID: "mediaserver", Name: "媒体服务器", NameI18n: "媒体服务器", NameKey: "system.modules.mediaserver.name", Category: "media", Configured: msCount > 0},
		{ID: "cloud115", Name: "115 云盘", NameI18n: "115 云盘", NameKey: "system.modules.cloud115.name", Category: "storage", Configured: s.deps.Cloud115 != nil},
		{ID: "mediaproxy", Name: "Neo-Warp 反代", NameI18n: "Neo-Warp 反代", NameKey: "system.modules.mediaproxy.name", Category: "media", Configured: s.deps.MediaProxyCtrl != nil || s.deps.MediaProxy != nil},
		{ID: "indexer", Name: "站点索引", NameI18n: "站点索引", NameKey: "system.modules.indexer.name", Category: "indexer", Configured: s.deps.SiteRegistry != nil || s.deps.SiteChain != nil},
		{ID: "pluginhost", Name: "插件宿主", NameI18n: "插件宿主", NameKey: "system.modules.pluginhost.name", Category: "plugin", Configured: s.deps.PluginManager != nil},
	}

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"modules": modules,
		},
	})
}

func (s *Server) handleSystemModuleTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	start := time.Now()

	var ok bool
	var msg string
	details := map[string]any{}

	switch id {
	case "database":
		if s.deps.DB == nil {
			msg = "数据库未初始化"
		} else {
			var probe int
			if err := s.deps.DB.QueryRow(ctx, `SELECT 1`).Scan(&probe); err != nil {
				msg = "数据库探活失败: " + err.Error()
			} else {
				ok = true
				details["dialect"] = string(s.deps.DB.Dialect)
				msg = fmt.Sprintf("数据库连接正常 (%s)", s.deps.DB.Dialect)
			}
		}

	case "metadata":
		if s.deps.Metadata == nil {
			msg = "元数据聚合器未初始化"
		} else {
			probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			items, err := s.deps.Metadata.Discover(probeCtx, metadata.DiscoverRequest{
				Sources:  []string{metadata.SourceTMDB},
				Category: "trending",
				Limit:    1,
			})
			cancel()
			if err != nil {
				msg = "TMDB 探测失败: " + err.Error()
			} else if len(items) == 0 {
				msg = "TMDB 未返回数据，请检查 TMDB API Key 或网络配置"
			} else {
				ok = true
				details["sample_title"] = items[0].Title
				msg = "TMDB 元数据服务连接正常"
			}
		}

	case "downloader":
		if s.deps.Downloader == nil {
			msg = "下载器管理器未初始化"
		} else {
			names := s.deps.Downloader.ListNames()
			if len(names) == 0 {
				msg = "未配置任何下载器实例"
			} else {
				online := 0
				instances := make([]map[string]any, 0, len(names))
				for _, n := range names {
					drv, err := s.deps.Downloader.Get(n)
					if err != nil || drv == nil {
						continue
					}
					pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					ver, perr := drv.Ping(pCtx)
					cancel()
					if perr == nil {
						online++
						instances = append(instances, map[string]any{"name": n, "type": drv.Type(), "ok": true, "version": ver})
					} else {
						instances = append(instances, map[string]any{"name": n, "type": drv.Type(), "ok": false, "error": perr.Error()})
					}
				}
				details["total"] = len(names)
				details["online"] = online
				details["instances"] = instances
				ok = online > 0
				if ok {
					msg = fmt.Sprintf("下载器在线 %d/%d", online, len(names))
				} else {
					msg = fmt.Sprintf("全部 %d 个下载器连接失败", len(names))
				}
			}
		}

	case "mediaserver":
		if s.deps.MediaServer == nil {
			msg = "媒体服务器管理器未初始化"
		} else {
			names := s.deps.MediaServer.ListNames()
			if len(names) == 0 {
				msg = "未配置任何媒体服务器实例"
			} else {
				online := 0
				servers := make([]map[string]any, 0, len(names))
				for _, n := range names {
					cli, err := s.deps.MediaServer.GetClient(n)
					if err != nil || cli == nil {
						continue
					}
					pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					libs, lerr := cli.GetLibraries(pCtx)
					cancel()
					if lerr == nil {
						online++
						servers = append(servers, map[string]any{"name": n, "type": cli.Config().Type, "ok": true, "libraries": len(libs)})
					} else {
						servers = append(servers, map[string]any{"name": n, "type": cli.Config().Type, "ok": false, "error": lerr.Error()})
					}
				}
				details["total"] = len(names)
				details["online"] = online
				details["servers"] = servers
				ok = online > 0
				if ok {
					msg = fmt.Sprintf("媒体服务器在线 %d/%d", online, len(names))
				} else {
					msg = fmt.Sprintf("全部 %d 个媒体服务器连接失败", len(names))
				}
			}
		}

	case "cloud115":
		if s.deps.Cloud115 == nil {
			msg = "115 云盘客户端未初始化"
		} else {
			guard := s.deps.Cloud115.GuardState(ctx, "u115")
			details["guard_tripped"] = guard.Tripped
			if guard.Tripped {
				msg = "115 云盘处于风控冷却期: " + guard.Reason
			} else {
				pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				usage, err := s.deps.Cloud115.Usage(pCtx)
				cancel()
				if err != nil {
					msg = "115 云盘未授权或连接失败: " + err.Error()
				} else {
					ok = true
					if usage != nil {
						details["total"] = usage.Total
						details["available"] = usage.Available
					}
					msg = "115 云盘连接正常"
				}
			}
		}

	case "mediaproxy":
		if s.deps.MediaProxyCtrl != nil {
			st := s.deps.MediaProxyCtrl.Status()
			metrics := s.deps.MediaProxyCtrl.Metrics()
			details["status"] = st
			details["metrics"] = metrics
			running, _ := st["running"].(bool)
			ok = running
			if ok {
				msg = "Neo-Warp 302 反代运行正常"
			} else {
				msg = "Neo-Warp 302 反代当前未启动"
			}
		} else if s.deps.MediaProxy != nil {
			ok = true
			details["metrics"] = s.deps.MediaProxy.Metrics()
			msg = "Neo-Warp 302 反代实例已加载"
		} else {
			msg = "Neo-Warp 反代模块未初始化"
		}

	case "indexer":
		siteCount := 0
		activeCount := 0
		if s.deps.DB != nil {
			if rows, err := s.deps.DB.ListSites(ctx); err == nil {
				siteCount = len(rows)
				for _, r := range rows {
					if r.IsActive {
						activeCount++
					}
				}
			}
		}
		bundleCount := 0
		if s.deps.SiteRegistry != nil {
			bundleCount = len(s.deps.SiteRegistry.GetIndexSites())
		}
		details["sites_total"] = siteCount
		details["sites_active"] = activeCount
		details["bundle_indexers"] = bundleCount
		if s.deps.SiteChain != nil {
			st := s.deps.SiteChain.AuthStatus()
			details["authenticated"] = st.Authenticated
			details["auth_level"] = st.AuthLevel
		}
		if s.deps.SiteRegistry != nil || s.deps.SiteChain != nil {
			ok = true
			msg = fmt.Sprintf("站点索引引擎就绪（内置 %d 站，已启用 %d/%d 站）", bundleCount, activeCount, siteCount)
		} else {
			msg = "站点索引引擎未初始化"
		}

	case "pluginhost":
		if s.deps.PluginManager == nil {
			msg = "插件宿主未初始化"
		} else {
			list := s.deps.PluginManager.ListPlugins(ctx)
			running := 0
			for _, p := range list {
				if p.State == "running" {
					running++
				}
			}
			ok = true
			details["total"] = len(list)
			details["running"] = running
			msg = fmt.Sprintf("插件宿主运行正常（运行中 %d/%d）", running, len(list))
		}

	default:
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未知模块 ID: " + id})
		return
	}

	elapsedMs := time.Since(start).Milliseconds()
	writeJSON(w, http.StatusOK, APIResponse{
		Success: ok,
		Message: msg,
		Data: map[string]any{
			"id":         id,
			"ok":         ok,
			"latency_ms": elapsedMs,
			"details":    details,
		},
	})
}

func (s *Server) handleSystemCacheStats(w http.ResponseWriter, _ *http.Request) {
	var st cache.Stats
	if s.deps.Cache != nil {
		st = s.deps.Cache.Stats()
	}
	hitRate := 0.0
	if total := st.Hits + st.Misses; total > 0 {
		hitRate = float64(st.Hits) / float64(total)
	}

	s.lastSearchMu.RLock()
	lastSearchCount := len(s.lastSearch)
	s.lastSearchMu.RUnlock()

	s.subCalMu.RLock()
	subCalCount := len(s.subCalItems)
	subCalActive := s.subCalItems != nil && time.Now().Before(s.subCalExpiresAt)
	s.subCalMu.RUnlock()

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"hits":              st.Hits,
			"misses":            st.Misses,
			"evictions":         st.Evictions,
			"size":              st.Size,
			"capacity":          st.Capacity,
			"hit_rate":          hitRate,
			"last_search_count": lastSearchCount,
			"calendar_cached":   subCalActive,
			"calendar_count":    subCalCount,
			"prefixes": []map[string]string{
				{"id": "all", "label": "全部缓存", "prefix": ""},
				{"id": "recognize", "label": "识别与海报缓存", "prefix": "recog:"},
				{"id": "search", "label": "搜索缓存", "prefix": "search:"},
				{"id": "calendar", "label": "日历与剧集组分季缓存", "prefix": "cal:"},
				{"id": "site_icon", "label": "站点图标缓存", "prefix": "site_icon:"},
			},
		},
	})
}

func (s *Server) handleSystemCacheClear(w http.ResponseWriter, r *http.Request) {
	prefix := strings.TrimSpace(r.URL.Query().Get("prefix"))
	if prefix == "" {
		prefix = strings.TrimSpace(r.URL.Query().Get("scope"))
	}
	if prefix == "" && r.Body != nil {
		var body struct {
			Prefix string `json:"prefix"`
			Scope  string `json:"scope"`
		}
		if decodeJSONBody(r, &body) == nil {
			prefix = strings.TrimSpace(body.Prefix)
			if prefix == "" {
				prefix = strings.TrimSpace(body.Scope)
			}
		}
	}

	removed := 0
	norm := strings.ToLower(prefix)
	switch norm {
	case "", "all", "*":
		if s.deps.Cache != nil {
			removed += s.deps.Cache.Stats().Size
			s.deps.Cache.Clear()
		}
		if s.deps.Metadata != nil {
			s.deps.Metadata.ClearRecognizeCache()
		}
		s.invalidateSubscribeCalendarCache()
		s.lastSearchMu.Lock()
		removed += len(s.lastSearch)
		s.lastSearch = nil
		s.lastSearchMu.Unlock()
		prefix = "all"

	case "calendar", "cal", "cal:":
		if s.deps.Cache != nil {
			removed += s.deps.Cache.DeleteByPrefix("cal:")
		}
		s.subCalMu.RLock()
		hadCal := len(s.subCalItems)
		s.subCalMu.RUnlock()
		s.invalidateSubscribeCalendarCache()
		if hadCal > 0 {
			removed += hadCal
		}

	case "search", "search:":
		if s.deps.Cache != nil {
			removed += s.deps.Cache.DeleteByPrefix("search:")
		}
		s.lastSearchMu.Lock()
		removed += len(s.lastSearch)
		s.lastSearch = nil
		s.lastSearchMu.Unlock()

	case "recognize", "recog", "recog:", "tmdb":
		if s.deps.Cache != nil {
			for _, p := range []string{"recog:", "dl_recog:", "dl_poster:", "tmdb:"} {
				removed += s.deps.Cache.DeleteByPrefix(p)
			}
		}
		if s.deps.Metadata != nil {
			s.deps.Metadata.ClearRecognizeCache()
		}

	case "icon", "site_icon", "site_icon:":
		if s.deps.Cache != nil {
			removed += s.deps.Cache.DeleteByPrefix("site_icon:")
		}

	default:
		if s.deps.Cache != nil {
			removed += s.deps.Cache.DeleteByPrefix(prefix)
		}
	}

	var after cache.Stats
	if s.deps.Cache != nil {
		after = s.deps.Cache.Stats()
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: fmt.Sprintf("已清理缓存（范围：%s，移除 %d 项）", prefix, removed),
		Data: map[string]any{
			"prefix":  prefix,
			"removed": removed,
			"stats":   after,
		},
	})
}

// ==================== 6. 站点图标缓存代理、资源拉取、优先级排序 & 订阅文件统计 ====================

type cachedSiteIcon struct {
	Data        []byte
	ContentType string
	DataURI     string
	Fallback    bool
}

const siteIconCacheTTL = 24 * time.Hour

func (s *Server) handleSiteIcon(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusNotFound, "站点不存在")
		return
	}
	site, err := s.deps.DB.GetSiteByID(ctx, id)
	if err != nil || site == nil {
		writeDetailError(w, http.StatusNotFound, "站点不存在")
		return
	}

	cacheKey := fmt.Sprintf("site_icon:%d", id)
	var icon *cachedSiteIcon
	fromCache := false
	if s.deps.Cache != nil {
		if v, hit := s.deps.Cache.Get(cacheKey); hit {
			if ci, ok := v.(*cachedSiteIcon); ok && ci != nil {
				icon = ci
				fromCache = true
			}
		}
	}

	if icon == nil {
		// 1. 优先复用存量 siteicon 表已缓存的 base64 图标
		icon = s.loadSiteIconFromDB(ctx, site.Domain)
	}
	if icon == nil {
		// 2. 后端携站点 Cookie/UA/Proxy 代拉 /favicon.ico
		icon = s.fetchRemoteSiteFavicon(ctx, site)
	}
	if icon == nil {
		// 3. 失败优雅回退干净 SVG 首字母图标，杜绝浏览器 403/CORS 裂图
		icon = buildFallbackSiteSVGIcon(site.Name, site.Domain)
	}

	if !fromCache && s.deps.Cache != nil {
		s.deps.Cache.Set(cacheKey, icon, siteIconCacheTTL)
	}

	// 支持浏览器 <img> 直连返回原始图片字节，同时兼容老 Neo axios JSON 请求返回 {success, data: {icon: dataURI}}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	accept := strings.ToLower(r.Header.Get("Accept"))
	wantRaw := format == "raw" || format == "image" ||
		(format != "json" && strings.Contains(accept, "image/") && !strings.Contains(accept, "application/json"))

	if wantRaw {
		w.Header().Set("Content-Type", icon.ContentType)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(icon.Data)
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"icon":         icon.DataURI,
			"content_type": icon.ContentType,
			"cached":       fromCache,
			"fallback":     icon.Fallback,
		},
	})
}

func (s *Server) loadSiteIconFromDB(ctx context.Context, domainStr string) *cachedSiteIcon {
	dom := strings.TrimSpace(domainStr)
	if dom == "" || s.deps.DB == nil {
		return nil
	}
	var b64 string
	if err := s.deps.DB.QueryRow(ctx, `SELECT COALESCE(base64,'') FROM siteicon WHERE LOWER(domain) = LOWER(?) LIMIT 1`, dom).Scan(&b64); err != nil {
		return nil
	}
	b64 = strings.TrimSpace(b64)
	if b64 == "" {
		return nil
	}
	ct := "image/png"
	rawB64 := b64
	if strings.HasPrefix(b64, "data:") {
		if idx := strings.Index(b64, ";base64,"); idx > 5 {
			ct = b64[5:idx]
			rawB64 = b64[idx+8:]
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil || len(decoded) == 0 {
		return nil
	}
	if !strings.HasPrefix(b64, "data:") {
		ct = detectIconContentType(decoded, ct)
		b64 = "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(decoded)
	}
	return &cachedSiteIcon{
		Data:        decoded,
		ContentType: ct,
		DataURI:     b64,
		Fallback:    false,
	}
}

func (s *Server) fetchRemoteSiteFavicon(ctx context.Context, site *db.SiteRow) *cachedSiteIcon {
	if site == nil {
		return nil
	}
	baseURL := strings.TrimSpace(site.URL)
	if baseURL == "" && strings.TrimSpace(site.Domain) != "" {
		baseURL = "https://" + strings.TrimSpace(site.Domain)
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil
	}
	faviconURL := u.Scheme + "://" + u.Host + "/favicon.ico"

	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cli := s.newConfiguredHTTPClient(fetchCtx, 5*time.Second, site.Proxy > 0)
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, faviconURL, nil)
	if err != nil {
		return nil
	}
	ua := strings.TrimSpace(site.UA)
	if ua == "" {
		ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	req.Header.Set("User-Agent", ua)
	if strings.TrimSpace(site.Cookie) != "" {
		req.Header.Set("Cookie", site.Cookie)
	}
	if strings.TrimSpace(site.URL) != "" {
		req.Header.Set("Referer", site.URL)
	}

	resp, err := cli.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil || len(data) == 0 {
		return nil
	}
	// 排除 HTML 错误页 / 防火墙拦截页
	trimmed := bytes.TrimSpace(data)
	prefixLow := strings.ToLower(string(trimmed[:min(64, len(trimmed))]))
	if strings.HasPrefix(prefixLow, "<!doctype") || strings.HasPrefix(prefixLow, "<html") {
		return nil
	}
	ct := detectIconContentType(data, resp.Header.Get("Content-Type"))
	if ct == "" {
		return nil
	}
	return &cachedSiteIcon{
		Data:        data,
		ContentType: ct,
		DataURI:     "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(data),
		Fallback:    false,
	}
}

func detectIconContentType(data []byte, headerCT string) string {
	// 优先通过魔数校验真实图片类型
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case len(data) >= 4 && data[0] == 0x00 && data[1] == 0x00 && (data[2] == 0x01 || data[2] == 0x02) && data[3] == 0x00:
		return "image/x-icon"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg"
	case len(data) >= 6 && (bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))):
		return "image/gif"
	case len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	case bytes.Contains(bytes.ToLower(bytes.TrimSpace(data[:min(256, len(data))])), []byte("<svg")):
		return "image/svg+xml"
	}
	low := strings.ToLower(strings.TrimSpace(strings.Split(headerCT, ";")[0]))
	if strings.HasPrefix(low, "image/") {
		return low
	}
	return ""
}

var fallbackIconColors = []string{
	"#3b82f6", "#10b981", "#8b5cf6", "#f59e0b", "#ef4444", "#06b6d4", "#ec4899", "#6366f1",
}

func buildFallbackSiteSVGIcon(siteName, domainStr string) *cachedSiteIcon {
	label := strings.TrimSpace(siteName)
	if label == "" {
		label = strings.TrimSpace(domainStr)
	}
	initial := "S"
	if label != "" {
		r, _ := utf8.DecodeRuneInString(label)
		if r != utf8.RuneError {
			initial = strings.ToUpper(string(r))
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(label))
	bg := fallbackIconColors[int(h.Sum32())%len(fallbackIconColors)]

	svg := fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="%s"/><text x="50%%" y="53%%" dominant-baseline="middle" text-anchor="middle" fill="#ffffff" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif" font-size="30" font-weight="700">%s</text></svg>`,
		bg, html.EscapeString(initial),
	)
	raw := []byte(svg)
	return &cachedSiteIcon{
		Data:        raw,
		ContentType: "image/svg+xml",
		DataURI:     "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(raw),
		Fallback:    true,
	}
}

func (s *Server) handleSiteResource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusNotFound, "站点不存在")
		return
	}
	site, err := s.deps.DB.GetSiteByID(ctx, id)
	if err != nil || site == nil {
		writeDetailError(w, http.StatusNotFound, "站点不存在")
		return
	}

	keyword := strings.TrimSpace(r.URL.Query().Get("keyword"))
	cat := strings.TrimSpace(r.URL.Query().Get("cat"))
	var kws []string
	if keyword != "" {
		kws = []string{keyword}
	}

	torrents := make([]domain.TorrentInfo, 0)
	// 1. 优先通过 SearchChain 按站点 ID 拉取最新资源（keyword 为空时自动传 "" 浏览站点最新一页，并保留站点最新顺序）
	if s.deps.SearchChain != nil {
		items, serr := s.deps.SearchChain.SearchStream(ctx, chain.SearchChainParams{
			Keywords:        kws,
			Category:        cat,
			SiteIDs:         []int64{id},
			DisableFilter:   true,
			PreserveOrder:   keyword == "",
			MaxPagesPerSite: 1,
			MaxConcurrency:  1,
		}, nil)
		if serr == nil && len(items) > 0 {
			for _, it := range items {
				torrents = append(torrents, it.Torrent)
			}
		}
	}

	// 2. 若站点未命中内置爬虫或返回为空，但站点配置了 RSS 链接，兜底流式解析 RSS 返回最新种子列表
	if len(torrents) == 0 && strings.TrimSpace(site.RSS) != "" {
		if rssItems, rerr := s.fetchSiteRSSResources(ctx, site, keyword); rerr == nil && len(rssItems) > 0 {
			torrents = rssItems
		}
	}

	writeJSON(w, http.StatusOK, torrents)
}

func (s *Server) fetchSiteRSSResources(ctx context.Context, site *db.SiteRow, keyword string) ([]domain.TorrentInfo, error) {
	rssURL := strings.TrimSpace(site.RSS)
	if rssURL == "" {
		return nil, nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cli := s.newConfiguredHTTPClient(fetchCtx, 15*time.Second, site.Proxy > 0)
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, rssURL, nil)
	if err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(site.UA)
	if ua == "" {
		ua = "Mozilla/5.0 (compatible; MoviePilot-Neo-Go/1.0)"
	}
	req.Header.Set("User-Agent", ua)
	if strings.TrimSpace(site.Cookie) != "" {
		req.Header.Set("Cookie", site.Cookie)
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("RSS HTTP %d", resp.StatusCode)
	}
	resolved := &indexer.ResolvedSite{
		Def: indexer.SiteDefinition{
			Name:   site.Name,
			Domain: site.Domain,
			URL:    site.URL,
		},
		Runtime: indexer.RuntimeSiteConfig{
			ID:     site.ID,
			Name:   site.Name,
			Domain: site.Domain,
			URL:    site.URL,
			RSS:    site.RSS,
			Pri:    site.Pri,
			UA:     site.UA,
			Proxy:  site.Proxy > 0,
		},
	}
	items, err := indexer.ParseRSSStreamWithURL(io.LimitReader(resp.Body, 8<<20), resolved, rssURL)
	if err != nil {
		return nil, err
	}
	kwLow := strings.ToLower(strings.TrimSpace(keyword))
	if kwLow == "" {
		return items, nil
	}
	filtered := make([]domain.TorrentInfo, 0, len(items))
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Title+" "+it.Description), kwLow) {
			filtered = append(filtered, it)
		}
	}
	return filtered, nil
}

func (s *Server) handleSitePriorities(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusInternalServerError, "数据库未初始化")
		return
	}
	type priItem struct {
		ID  int64 `json:"id"`
		Pri int   `json:"pri"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, "读取请求体失败")
		return
	}
	var items []priItem
	if err := json.Unmarshal(raw, &items); err != nil {
		var wrapped struct {
			Priorities []priItem `json:"priorities"`
		}
		if err2 := json.Unmarshal(raw, &wrapped); err2 != nil {
			writeDetailError(w, http.StatusBadRequest, "站点优先级参数格式无效")
			return
		}
		items = wrapped.Priorities
	}
	if len(items) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "无待更新站点", Data: map[string]any{"updated": 0}})
		return
	}

	updated := 0
	if err := s.deps.DB.WithTx(r.Context(), func(tx *db.Tx) error {
		for _, it := range items {
			if it.ID <= 0 {
				continue
			}
			res, execErr := tx.Exec(r.Context(), `UPDATE site SET pri = ? WHERE id = ?`, it.Pri, it.ID)
			if execErr != nil {
				return execErr
			}
			if n, _ := res.RowsAffected(); n > 0 {
				updated++
			}
		}
		return nil
	}); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "更新站点优先级失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: fmt.Sprintf("已更新 %d 个站点优先级", updated),
		Data:    map[string]any{"updated": updated},
	})
}

type subscribeDownloadFileView struct {
	TorrentTitle string `json:"torrent_title,omitempty"`
	SiteName     string `json:"site_name,omitempty"`
	Downloader   string `json:"downloader,omitempty"`
	Hash         string `json:"hash,omitempty"`
	FilePath     string `json:"file_path,omitempty"`
}

type subscribeLibraryFileView struct {
	Storage    string `json:"storage"`
	FilePath   string `json:"file_path,omitempty"`
	Server     string `json:"server,omitempty"`
	ServerType string `json:"server_type,omitempty"`
	ItemID     string `json:"itemid,omitempty"`
}

type subscribeEpisodeFilesView struct {
	Title       string                      `json:"title,omitempty"`
	Description string                      `json:"description,omitempty"`
	Backdrop    string                      `json:"backdrop,omitempty"`
	Download    []subscribeDownloadFileView `json:"download"`
	Library     []subscribeLibraryFileView  `json:"library"`
}

func (s *Server) handleSubscribeFiles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeRepo == nil {
		writeDetailError(w, http.StatusNotFound, "订阅不存在")
		return
	}
	sub, err := s.deps.SubscribeRepo.GetSubscribe(ctx, id)
	if err != nil || sub == nil {
		writeDetailError(w, http.StatusNotFound, "订阅不存在")
		return
	}
	s.enrichSubscribeViews([]*chain.SubscribeRecord{sub})

	episodes := make(map[int]*subscribeEpisodeFilesView)
	ensureEp := func(ep int) *subscribeEpisodeFilesView {
		if ep <= 0 {
			ep = 1
		}
		if episodes[ep] == nil {
			title := fmt.Sprintf("第 %d 集", ep)
			if sub.Type == domain.MediaTypeMovie {
				title = sub.Name
			}
			episodes[ep] = &subscribeEpisodeFilesView{
				Title:    title,
				Backdrop: sub.Backdrop,
				Download: make([]subscribeDownloadFileView, 0),
				Library:  make([]subscribeLibraryFileView, 0),
			}
		}
		return episodes[ep]
	}

	// 预填充订阅总集数槽位
	if sub.Type == domain.MediaTypeMovie {
		ensureEp(1)
	} else if sub.TotalEpisode > 0 {
		startEp := sub.StartEpisode
		if startEp <= 0 {
			startEp = 1
		}
		for ep := startEp; ep <= sub.TotalEpisode; ep++ {
			ensureEp(ep)
		}
	}

	targetSeason := sub.Season
	if targetSeason <= 0 && sub.Type == domain.MediaTypeTV {
		targetSeason = 1
	}

	flatFiles := make([]map[string]any, 0)
	if s.deps.DB != nil {
		// 1. 汇总 transferhistory（关联 strm_record）
		var thWhere string
		var thArgs []any
		if sub.TMDBID > 0 {
			thWhere = `t.tmdbid = ? AND t.status = ?`
			thArgs = []any{sub.TMDBID, true}
		} else {
			thWhere = `t.title = ? AND t.status = ?`
			thArgs = []any{sub.Name, true}
		}
		thQuery := `SELECT COALESCE(t.src,''), COALESCE(t.dest,''), COALESCE(t.dest_storage,'local'),
			COALESCE(t.seasons,''), COALESCE(t.episodes,''), COALESCE(t.downloader,''), COALESCE(t.download_hash,''),
			COALESCE(s.strm_path,''), COALESCE(s.cloud_path,'')
			FROM transferhistory t
			LEFT JOIN strm_record s ON s.transfer_id = t.id
			WHERE ` + thWhere + ` ORDER BY t.id DESC`
		if rows, qerr := s.deps.DB.Query(ctx, thQuery, thArgs...); qerr == nil {
			defer rows.Close()
			for rows.Next() {
				var src, dest, destStorage, seasonsRaw, episodesRaw, dlName, dlHash, strmPath, cloudPath string
				if rows.Scan(&src, &dest, &destStorage, &seasonsRaw, &episodesRaw, &dlName, &dlHash, &strmPath, &cloudPath) != nil {
					continue
				}
				if destStorage == "" {
					destStorage = "local"
				}
				epNums := []int{1}
				if sub.Type != domain.MediaTypeMovie {
					seasons := parseNumberRangeString(seasonsRaw, true)
					if len(seasons) > 0 && !containsInt(seasons, targetSeason) {
						continue
					}
					parsedEps := parseNumberRangeString(episodesRaw, false)
					if len(parsedEps) == 0 {
						continue
					}
					epNums = parsedEps
				}
				libPath := dest
				if strmPath != "" {
					libPath = strmPath
				} else if cloudPath != "" && libPath == "" {
					libPath = cloudPath
				}
				for _, ep := range epNums {
					slot := ensureEp(ep)
					if src != "" {
						slot.Download = append(slot.Download, subscribeDownloadFileView{
							Downloader: dlName,
							Hash:       dlHash,
							FilePath:   src,
						})
					}
					if libPath != "" {
						slot.Library = append(slot.Library, subscribeLibraryFileView{
							Storage:  destStorage,
							FilePath: libPath,
						})
					}
					flatFiles = append(flatFiles, map[string]any{
						"episode":  ep,
						"src":      src,
						"dest":     libPath,
						"storage":  destStorage,
						"status":   "transferred",
						"hash":     dlHash,
					})
				}
			}
		}

		// 2. 汇总 downloadhistory（按 subscribe_id 或 tmdbid）
		var dhWhere string
		var dhArgs []any
		if sub.TMDBID > 0 {
			dhWhere = `(subscribe_id = ? OR tmdbid = ?)`
			dhArgs = []any{sub.ID, sub.TMDBID}
		} else {
			dhWhere = `(subscribe_id = ? OR title = ?)`
			dhArgs = []any{sub.ID, sub.Name}
		}
		if rows, qerr := s.deps.DB.Query(ctx, `SELECT COALESCE(path,''), COALESCE(seasons,''), COALESCE(episodes,''), COALESCE(downloader,''), COALESCE(download_hash,''), COALESCE(torrent_name,''), COALESCE(torrent_site,'') FROM downloadhistory WHERE `+dhWhere+` ORDER BY id DESC`, dhArgs...); qerr == nil {
			defer rows.Close()
			for rows.Next() {
				var path, seasonsRaw, episodesRaw, dlName, dlHash, tName, tSite string
				if rows.Scan(&path, &seasonsRaw, &episodesRaw, &dlName, &dlHash, &tName, &tSite) != nil {
					continue
				}
				epNums := []int{1}
				if sub.Type != domain.MediaTypeMovie {
					seasons := parseNumberRangeString(seasonsRaw, true)
					if len(seasons) > 0 && !containsInt(seasons, targetSeason) {
						continue
					}
					parsedEps := parseNumberRangeString(episodesRaw, false)
					if len(parsedEps) == 0 {
						continue
					}
					epNums = parsedEps
				}
				for _, ep := range epNums {
					slot := ensureEp(ep)
					dup := false
					for _, existing := range slot.Download {
						if dlHash != "" && strings.EqualFold(existing.Hash, dlHash) {
							dup = true
							break
						}
					}
					if !dup {
						slot.Download = append(slot.Download, subscribeDownloadFileView{
							TorrentTitle: tName,
							SiteName:     tSite,
							Downloader:   dlName,
							Hash:         dlHash,
							FilePath:     path,
						})
					}
				}
			}
		}

		// 3. 汇总 mediaserveritem 媒体库入库条目
		var msWhere string
		var msArgs []any
		if sub.TMDBID > 0 {
			msWhere = `tmdbid = ?`
			msArgs = []any{sub.TMDBID}
		} else {
			msWhere = `title = ?`
			msArgs = []any{sub.Name}
		}
		if rows, qerr := s.deps.DB.Query(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,''), COALESCE(CAST(seasoninfo AS TEXT),'') FROM mediaserveritem WHERE `+msWhere, msArgs...); qerr == nil {
			defer rows.Close()
			for rows.Next() {
				var srv, itemID, itemPath, seasonInfo string
				if rows.Scan(&srv, &itemID, &itemPath, &seasonInfo) != nil {
					continue
				}
				_, srvType := s.resolveMediaServerPlayURL(srv, itemID)
				if sub.Type == domain.MediaTypeMovie {
					slot := ensureEp(1)
					slot.Library = append(slot.Library, subscribeLibraryFileView{
						Storage:    "mediaserver",
						FilePath:   itemPath,
						Server:     srv,
						ServerType: srvType,
						ItemID:     itemID,
					})
					flatFiles = append(flatFiles, map[string]any{
						"episode": 1,
						"dest":    itemPath,
						"storage": "mediaserver",
						"server":  srv,
						"itemid":  itemID,
						"status":  "in_library",
					})
					continue
				}
				if strings.TrimSpace(seasonInfo) != "" {
					var parsed map[string]any
					if json.Unmarshal([]byte(seasonInfo), &parsed) == nil {
						seasonsMap := make(map[int][]int)
						parseSeasonsField(parsed, seasonsMap)
						for _, ep := range seasonsMap[targetSeason] {
							slot := ensureEp(ep)
							slot.Library = append(slot.Library, subscribeLibraryFileView{
								Storage:    "mediaserver",
								FilePath:   itemPath,
								Server:     srv,
								ServerType: srvType,
								ItemID:     itemID,
							})
							flatFiles = append(flatFiles, map[string]any{
								"episode": ep,
								"dest":    itemPath,
								"storage": "mediaserver",
								"server":  srv,
								"itemid":  itemID,
								"status":  "in_library",
							})
						}
					}
				}
			}
		}
	}

	downloadedCount := 0
	libraryCount := 0
	missingEps := make([]int, 0)
	epKeys := make([]int, 0, len(episodes))
	for ep := range episodes {
		epKeys = append(epKeys, ep)
	}
	sort.Ints(epKeys)
	for _, ep := range epKeys {
		info := episodes[ep]
		if len(info.Download) > 0 {
			downloadedCount++
		}
		if len(info.Library) > 0 {
			libraryCount++
		} else {
			missingEps = append(missingEps, ep)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"subscribe": sub,
		"episodes":  episodes,
		"files":     flatFiles,
		"summary": map[string]any{
			"total_episodes":   len(episodes),
			"downloaded_count": downloadedCount,
			"library_count":    libraryCount,
			"missing_count":    len(missingEps),
			"missing_episodes": missingEps,
		},
	})
}

func containsInt(list []int, target int) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}
