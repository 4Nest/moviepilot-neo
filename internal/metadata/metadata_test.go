package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestTMDBAuthDetectionAnd6WayConcurrentWithFallback(t *testing.T) {
	ctx := context.Background()
	v3Key := "0123456789abcdef0123456789abcdef"
	v4Token := "eyJhbGciOiJIUzI1NiJ9.mock-v4-bearer-token"

	if !IsTMDBV3APIKey(v3Key) {
		t.Fatalf("期望 32 位 hex 识别为 TMDB v3 key")
	}
	if IsTMDBV3APIKey(v4Token) {
		t.Fatalf("期望 JWT Token 识别为 TMDB v4 Bearer")
	}

	var authHeaderCount int32
	var queryKeyCount int32
	var sixWayHits int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") == v3Key {
			atomic.AddInt32(&queryKeyCount, 1)
		}
		if r.Header.Get("Authorization") == "Bearer "+v4Token {
			atomic.AddInt32(&authHeaderCount, 1)
		}
		switch r.URL.Path {
		case "/tv/100":
			atomic.AddInt32(&sixWayHits, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                 100,
				"name":               "葬送的芙莉莲",
				"original_name":      "葬送のフリーレン",
				"original_language":  "ja",
				"first_air_date":     "2023-09-29",
				"overview":           "勇者小队打倒魔王后的旅程。",
				"poster_path":        "/frieren.jpg",
				"backdrop_path":      "/frieren_bg.jpg",
				"vote_average":       8.9,
				"number_of_seasons":  1,
				"number_of_episodes": 28,
				"genres":             []map[string]any{{"id": 16, "name": "动画"}, {"id": 18, "name": "剧情"}},
				"seasons":            []map[string]any{{"season_number": 1, "episode_count": 28}},
			})
		case "/tv/100/credits":
			atomic.AddInt32(&sixWayHits, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cast": []map[string]any{{"name": "种崎敦美"}},
				"crew": []map[string]any{{"name": "斋藤圭一郎", "job": "Director"}},
			})
		case "/tv/100/external_ids":
			atomic.AddInt32(&sixWayHits, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"imdb_id": "tt22248376", "tvdb_id": 424536})
		case "/tv/100/content_ratings":
			atomic.AddInt32(&sixWayHits, 1)
			// 模拟单支路 500 故障，验证其余 5 路容错降级不拖垮主详情
			w.WriteHeader(http.StatusInternalServerError)
		case "/tv/100/images":
			atomic.AddInt32(&sixWayHits, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"posters": []map[string]any{{"file_path": "/p1.jpg", "iso_639_1": "zh", "width": 1000, "height": 1500}},
			})
		case "/tv/100/episode_groups":
			atomic.AddInt32(&sixWayHits, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"id": "grp-1", "name": "B站分段", "episode_count": 28, "group_count": 1, "type": 6}},
			})
		case "/tv/100/season/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"season_number": 1,
				"name":          "第 1 季",
				"air_date":      "2023-09-29",
				"episodes": []map[string]any{
					{"season_number": 1, "episode_number": 1, "name": "冒险的终点", "air_date": "2023-09-29", "runtime": 24},
					{"season_number": 1, "episode_number": 2, "name": "没必要是魔法", "air_date": "2023-09-29", "runtime": 24},
				},
			})
		case "/trending/all/week":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 100, "media_type": "tv", "name": "葬送的芙莉莲", "first_air_date": "2023-09-29", "vote_average": 8.9},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// v4 Bearer Token 验证 6 路并发与容错降级
	v4Client := NewTMDBClient(TMDBConfig{APIKeyOrToken: v4Token, BaseURL: srv.URL, HTTPClient: srv.Client()})
	if v4Client.UsesV3Auth() {
		t.Fatalf("v4 客户端不应走 v3 模式")
	}
	res, err := v4Client.GetDetail(ctx, domain.MediaTypeTV, 100, 1, "")
	if err != nil {
		t.Fatalf("TMDB GetDetail 失败: %v", err)
	}
	if atomic.LoadInt32(&sixWayHits) != 6 {
		t.Fatalf("期望 6 路并发全部发出，实际=%d", atomic.LoadInt32(&sixWayHits))
	}
	if atomic.LoadInt32(&authHeaderCount) < 6 {
		t.Fatalf("期望 v4 请求携带 Authorization Bearer，实际=%d", atomic.LoadInt32(&authHeaderCount))
	}
	if res.Media.Title != "葬送的芙莉莲" || res.Media.IMDBID != "tt22248376" || res.Media.TVDBID != "424536" {
		t.Fatalf("TMDB 详情合并错误: %+v", res.Media)
	}
	if len(res.EpisodeGroups) != 1 || res.EpisodeGroups[0].ID != "grp-1" {
		t.Fatalf("TMDB 剧集组提取错误: %+v", res.EpisodeGroups)
	}
	if len(res.Calendar) != 2 || res.Calendar[0].AirDate != "2023-09-29" {
		t.Fatalf("TMDB 分集日历提取错误: %+v", res.Calendar)
	}
	if res.PartialErrors["content_ratings"] == "" {
		t.Fatalf("期望记录 content_ratings 容错降级错误")
	}

	// v3 API Key 验证
	v3Client := NewTMDBClient(TMDBConfig{APIKeyOrToken: v3Key, BaseURL: srv.URL, HTTPClient: srv.Client()})
	if !v3Client.UsesV3Auth() {
		t.Fatalf("v3 客户端应识别为 v3 模式")
	}
	if items, err := v3Client.Trending(ctx, domain.MediaTypeUnknown, "week", 1); err != nil || len(items) != 1 {
		t.Fatalf("TMDB v3 Trending 失败: len=%d err=%v", len(items), err)
	}
	if atomic.LoadInt32(&queryKeyCount) != 1 {
		t.Fatalf("期望 v3 请求携带 query api_key，实际=%d", atomic.LoadInt32(&queryKeyCount))
	}
}

func TestTVDBJWTCache401RefreshAndCalendar(t *testing.T) {
	ctx := context.Background()
	var loginCalls int32
	var forceExpired int32 = 1

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			n := atomic.AddInt32(&loginCalls, 1)
			tok := "jwt-v1"
			if n > 1 {
				tok = "jwt-v2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"token": tok}})
		case "/series/424536/extended":
			if atomic.CompareAndSwapInt32(&forceExpired, 1, 0) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer jwt-v2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"id":         424536,
					"name":       "Frieren",
					"firstAired": "2023-09-29",
					"remoteIds":  []map[string]any{{"id": "tt22248376", "sourceName": "IMDB"}},
					"translations": map[string]any{
						"nameTranslations": []map[string]any{{"language": "zho", "name": "葬送的芙莉莲"}},
					},
				},
			})
		case "/series/424536/episodes/default":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"episodes": []map[string]any{
						{"seasonNumber": 1, "number": 1, "absoluteNumber": 1, "name": "The Journey's End", "aired": "2023-09-29", "runtime": 24},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tvdb := NewTVDBClient(TVDBConfig{APIKey: "tvdb-secret-key", BaseURL: srv.URL, HTTPClient: srv.Client()})
	info, err := tvdb.GetSeriesExtended(ctx, "424536")
	if err != nil {
		t.Fatalf("TVDB GetSeriesExtended 失败: %v", err)
	}
	if info.Title != "葬送的芙莉莲" || info.IMDBID != "tt22248376" {
		t.Fatalf("TVDB 详情解析不符预期: %+v", info)
	}
	// 再次请求应直接复用缓存的 jwt-v2，不再次触发 /login
	cal, err := tvdb.GetSeriesEpisodesCalendar(ctx, "424536", "default", 0)
	if err != nil || len(cal) != 1 || cal[0].AirDate != "2023-09-29" {
		t.Fatalf("TVDB 日历查询失败: cal=%+v err=%v", cal, err)
	}
	if atomic.LoadInt32(&loginCalls) != 2 {
		t.Fatalf("期望 1 次初始登录 + 1 次 401 刷新，共 2 次登录，实际=%d", atomic.LoadInt32(&loginCalls))
	}
}

func TestDoubanDualChannelFallbackBangumiAniListAndAggregator(t *testing.T) {
	ctx := context.Background()

	// Mock 豆瓣双通道（移动端 Rexxar 返回 403，自动降级 Web 兜底）
	doubanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/rexxar/subject/35633650"):
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/subject/35633650/":
			_, _ = w.Write([]byte(`<html><head><script type="application/ld+json">{
				"@type": "TVSeries",
				"name": "葬送的芙莉莲",
				"image": "https://img.doubanio.com/frieren.jpg",
				"datePublished": "2023-09-29",
				"description": "豆瓣高分奇幻治愈番剧。",
				"genre": ["动画", "奇幻"],
				"aggregateRating": {"ratingValue": "9.5"}
			}</script></head><body>IMDb: tt22248376</body></html>`))
		case strings.HasPrefix(r.URL.Path, "/rexxar/subject_collection/movie_showing/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subject_collection_items": []map[string]any{
					{"id": "1292052", "type": "movie", "title": "肖申克的救赎", "year": "1994", "rating": map[string]any{"value": 9.7, "count": 3000000}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer doubanSrv.Close()

	// Mock Bangumi API v0
	bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/subjects/400602":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 400602, "type": 2, "name": "葬送のフリーレン", "name_cn": "葬送的芙莉莲",
				"date": "2023-09-29", "total_episodes": 28,
				"rating": map[string]any{"score": 8.6, "total": 18000, "rank": 20},
			})
		case "/v0/episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 1, "type": 0, "sort": 1, "ep": 1, "name": "冒険の終わり", "name_cn": "冒险的终点", "airdate": "2023-09-29"},
					{"id": 2, "type": 0, "sort": 2, "ep": 2, "name": "別に魔法じゃなくたって…", "name_cn": "没必要非得是魔法", "airdate": "2023-09-29"},
				},
			})
		case "/calendar":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"weekday": map[string]any{"id": 5, "en": "Fri", "cn": "星期五", "ja": "金曜日"},
					"items":   []map[string]any{{"id": 400602, "name": "葬送のフリーレン", "name_cn": "葬送的芙莉莲", "air_date": "2023-09-29"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer bgmSrv.Close()

	// Mock AniList GraphQL
	aniSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.Contains(body.Query, "Media(id:") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"Media": map[string]any{
						"id": 154587, "format": "TV", "episodes": 28, "averageScore": 91,
						"title":     map[string]any{"romaji": "Sousou no Frieren", "english": "Frieren: Beyond Journey's End", "native": "葬送のフリーレン"},
						"startDate": map[string]any{"year": 2023, "month": 9, "day": 29},
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"Page": map[string]any{
					"media": []map[string]any{
						{
							"id": 154587, "format": "TV", "averageScore": 91, "popularity": 250000,
							"title":     map[string]any{"romaji": "Sousou no Frieren", "english": "Frieren: Beyond Journey's End", "native": "葬送のフリーレン"},
							"startDate": map[string]any{"year": 2023, "month": 9, "day": 29},
						},
					},
				},
			},
		})
	}))
	defer aniSrv.Close()

	// Mock TMDB（用于外部 ID tt22248376 反查与推荐）
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/find/tt22248376":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tv_results": []map[string]any{{"id": 209867, "name": "葬送的芙莉莲", "first_air_date": "2023-09-29"}},
			})
		case "/tv/209867":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 209867, "name": "葬送的芙莉莲", "original_name": "葬送のフリーレン",
				"first_air_date": "2023-09-29", "poster_path": "/tmdb_frieren.jpg", "vote_average": 8.9,
			})
		case "/tv/209867/external_ids":
			_ = json.NewEncoder(w).Encode(map[string]any{"imdb_id": "tt22248376", "tvdb_id": 424536})
		case "/trending/all/week":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"id": 209867, "media_type": "tv", "name": "葬送的芙莉莲", "first_air_date": "2023-09-29", "vote_average": 8.9}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tmdbSrv.Close()

	douban := NewDoubanClient(DoubanConfig{RexxarBaseURL: doubanSrv.URL + "/rexxar", WebBaseURL: doubanSrv.URL, HTTPClient: doubanSrv.Client()})
	bgm := NewBangumiClient(BangumiConfig{BaseURL: bgmSrv.URL, HTTPClient: bgmSrv.Client()})
	anilist := NewAniListClient(AniListConfig{Endpoint: aniSrv.URL, HTTPClient: aniSrv.Client()})
	tmdb := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: tmdbSrv.URL, HTTPClient: tmdbSrv.Client()})

	agg := NewAggregator(AggregatorConfig{
		TMDB:    tmdb,
		Douban:  douban,
		Bangumi: bgm,
		AniList: anilist,
	})

	// 仅传 DoubanID + BangumiID + AniListID，验证豆瓣 Web 兜底提取 tt22248376 -> 反向互查 TMDB 209867 -> 多源合并与日历聚合
	scraped, err := agg.Scrape(ctx, ScrapeQuery{
		DoubanID:        "35633650",
		BangumiID:       400602,
		AniListID:       154587,
		IncludeCalendar: true,
	})
	if err != nil {
		t.Fatalf("Aggregator Scrape 失败: %v", err)
	}
	if scraped.Media.TMDBID != 209867 || scraped.Media.DoubanID != "35633650" || scraped.Media.BangumiID != 400602 || scraped.Media.IMDBID != "tt22248376" {
		t.Fatalf("多源外部 ID 互通不完整: %+v", scraped.Media)
	}
	if scraped.Media.EnTitle != "Frieren: Beyond Journey's End" {
		t.Fatalf("期望从 AniList 补全英文名，实际=%q", scraped.Media.EnTitle)
	}
	if len(scraped.Calendar) != 2 || scraped.Calendar[0].AirDate != "2023-09-29" {
		t.Fatalf("期望聚合 Bangumi 单集播出日历，实际=%+v", scraped.Calendar)
	}

	// 验证 /recommend 多榜单聚合
	recs, err := agg.Recommend(ctx, DiscoverRequest{Limit: 10})
	if err != nil {
		t.Fatalf("Aggregator Recommend 失败: %v", err)
	}
	if len(recs) < 3 {
		t.Fatalf("期望聚合至少 3 条多源推荐，实际=%d (%+v)", len(recs), recs)
	}
}
