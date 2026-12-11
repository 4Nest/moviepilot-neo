package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestRecognizeEngine_YourNameDisambiguationAndBilingual(t *testing.T) {
	var detailCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		lang := q.Get("language")
		switch r.URL.Path {
		case "/search/movie":
			query := q.Get("query")
			if lang == "en-US" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 372058, "title": "Your Name.", "original_title": "君の名は。", "release_date": "2016-08-26", "vote_average": 8.5, "vote_count": 11500, "genre_ids": []int{16, 10749, 18}},
					},
				})
				return
			}
			// zh-CN 返回：冷门特摄排第一，热门正主排第二（模拟真实 TMDB 排序陷阱）
			if query == "Your Name" || query == "你的名字。" || query == "你的名字" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 553301, "title": "你的名字：特摄", "original_title": "Your Name Special", "release_date": "2016-01-01", "vote_average": 5.0, "vote_count": 3, "genre_ids": []int{28}},
						{"id": 372058, "title": "你的名字。", "original_title": "君の名は。", "release_date": "2016-08-26", "vote_average": 8.5, "vote_count": 11500, "genre_ids": []int{16, 10749, 18}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/movie/372058":
			detailCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 372058, "title": "你的名字。", "original_title": "君の名は。", "original_language": "ja",
				"release_date": "2016-08-26", "vote_average": 8.5, "vote_count": 11500,
				"genres":         []map[string]any{{"id": 16, "name": "动画"}, {"id": 10749, "name": "爱情"}},
				"origin_country": []string{"JP"},
				"external_ids":   map[string]any{"imdb_id": "tt5311514"},
				"alternative_titles": map[string]any{
					"titles": []map[string]any{{"title": "Your Name."}, {"title": "君之名"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "test-key", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:          "Your Name",
		ENName:         "Your Name",
		SubtitleCNName: "你的名字。",
		Year:           "2016",
		MediaType:      domain.MediaTypeMovie,
		RecognizeMode:  true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("Scrape failed: %v", err)
	}
	info := res.Media
	if info.TMDBID != 372058 || info.Title != "你的名字。" {
		t.Fatalf("expected TMDB 372058 你的名字。, got %d %q", info.TMDBID, info.Title)
	}
	if len(info.GenreIDs) != 2 || info.GenreIDs[0] != 16 {
		t.Fatalf("expected GenreIDs populated, got %v", info.GenreIDs)
	}
	if len(info.OriginCountry) != 1 || info.OriginCountry[0] != "JP" {
		t.Fatalf("expected OriginCountry=[JP], got %v", info.OriginCountry)
	}
	if detailCalls.Load() != 1 {
		t.Fatalf("expected single append_to_response detail call, got %d", detailCalls.Load())
	}

	// 验证二次调用命中 24h 识别缓存，不再触发网络请求
	res2, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:          "Your Name",
		ENName:         "Your Name",
		SubtitleCNName: "你的名字。",
		Year:           "2016",
		MediaType:      domain.MediaTypeMovie,
		RecognizeMode:  true,
	})
	if err != nil || res2 == nil || res2.Media == nil || res2.Media.TMDBID != 372058 {
		t.Fatalf("cache hit failed: %v %+v", err, res2)
	}
	if detailCalls.Load() != 1 {
		t.Fatalf("expected cache hit with detailCalls still 1, got %d", detailCalls.Load())
	}
}

func TestRecognizeEngine_SequelSeasonYearAndSubtitleCNFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search/tv":
			// 严禁把续季播出年 2026 作为 first_air_date_year 硬传给 TMDB！
			if q.Get("first_air_date_year") != "" {
				t.Errorf("TV recognition must not pass hard first_air_date_year, got %q", q.Get("first_air_date_year"))
			}
			query := q.Get("query")
			if query == "现在就出发" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 231620, "name": "现在就出发", "original_name": "现在就出发", "first_air_date": "2023-08-13", "vote_average": 8.0, "vote_count": 32, "genre_ids": []int{10764}},
					},
				})
				return
			}
			// 英文名 Natural High 查不到中文综艺
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/231620":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 231620, "name": "现在就出发", "original_name": "现在就出发", "original_language": "zh",
				"first_air_date": "2023-08-13", "vote_average": 8.0, "vote_count": 32,
				"origin_country": []string{"CN"},
				"genres":         []map[string]any{{"id": 10764, "name": "真人秀"}},
				"seasons": []map[string]any{
					{"season_number": 1, "air_date": "2023-08-13", "episode_count": 10},
					{"season_number": 4, "air_date": "2026-06-01", "episode_count": 20},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "test-key", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:          "Natural High",
		ENName:         "Natural High",
		SubtitleCNName: "现在就出发",
		Year:           "2026",
		Season:         4,
		MediaType:      domain.MediaTypeTV,
		RecognizeMode:  true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("Sequel TV scrape failed: %v", err)
	}
	info := res.Media
	if info.TMDBID != 231620 || info.Title != "现在就出发" {
		t.Fatalf("expected 231620 现在就出发, got %d %q", info.TMDBID, info.Title)
	}
}

func TestRecognizeEngine_TraditionalChineseNormalization(t *testing.T) {
	if got := normTitleKey("無職轉生：到了異世界就拿出真本事"); got != normTitleKey("无职转生：到了异世界就拿出真本事") {
		t.Fatalf("trad->simp norm mismatch: %q vs %q", got, normTitleKey("无职转生：到了异世界就拿出真本事"))
	}
	if got := normTitleKey("葬送的芙莉蓮"); got != normTitleKey("葬送的芙莉莲") {
		t.Fatalf("trad->simp norm mismatch for Frieren: %q", got)
	}
}

func TestRecognizeEngine_RomajiAnimeNoSuffixTrap(t *testing.T) {
	var altCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search/tv":
			query := q.Get("query")
			if query == "To Boku" {
				t.Errorf("must not query trailing stopword slice %q", query)
			}
			if query == "Seihantai Na Kimi To Boku" && q.Get("language") == "en-US" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						// 模拟同时存在山寨/同名候选与正确正主，但正主当前结果中只有英文和日文标题
						{"id": 314300, "name": "旅行和我和猫", "original_name": "旅と僕と猫", "first_air_date": "2026-03-06", "vote_count": 1, "genre_ids": []int{18}},
						{"id": 278043, "name": "You and I Are Polar Opposites", "original_name": "正反対な君と僕", "first_air_date": "2026-01-11", "vote_count": 42, "genre_ids": []int{16, 35}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/314300/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/278043/alternative_titles":
			altCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"iso_3166_1": "JP", "title": "Seihantai na Kimi to Boku"},
					{"iso_3166_1": "CN", "title": "正相反的你与我"},
				},
			})
		case "/tv/278043":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 278043, "name": "正相反的你与我", "original_name": "正反対な君と僕", "original_language": "ja",
				"first_air_date": "2026-01-11", "vote_average": 7.9, "vote_count": 42,
				"origin_country": []string{"JP"},
				"genres":         []map[string]any{{"id": 16, "name": "动画"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "test-key", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:         "Seihantai Na Kimi To Boku",
		ENName:        "Seihantai Na Kimi To Boku",
		Year:          "2026",
		Season:        1,
		Episode:       25,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("Romaji anime scrape failed: %v", err)
	}
	if res.Media.TMDBID != 278043 || res.Media.Title != "正相反的你与我" {
		t.Fatalf("expected TMDB 278043 正相反的你与我, got %d %q", res.Media.TMDBID, res.Media.Title)
	}
	if altCalls.Load() == 0 {
		t.Fatalf("expected GetAlternativeTitles verification to be called")
	}
}

func TestRecognizeEngine_RomajiLongAnimeCrossYearAbsoluteEpisode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search/tv":
			if q.Get("query") == "Kusuriya No Hitorigoto" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 220542, "name": "药屋少女的呢喃", "original_name": "薬屋のひとりごと", "first_air_date": "2023-10-22", "vote_average": 8.7, "vote_count": 728, "genre_ids": []int{16, 18, 9648}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/220542/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"iso_3166_1": "JP", "title": "Kusuriya no Hitorigoto"},
				},
			})
		case "/tv/220542":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 220542, "name": "药屋少女的呢喃", "original_name": "薬屋のひとりごと", "original_language": "ja",
				"first_air_date": "2023-10-22", "vote_average": 8.7, "vote_count": 728,
				"origin_country": []string{"JP"},
				"genres":         []map[string]any{{"id": 16, "name": "动画"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "test-key", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:         "Kusuriya No Hitorigoto",
		ENName:        "Kusuriya No Hitorigoto",
		Year:          "2026",
		Season:        1,
		Episode:       59,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("Long anime S01E59 scrape failed: %v", err)
	}
	if res.Media.TMDBID != 220542 || res.Media.Title != "药屋少女的呢喃" {
		t.Fatalf("expected TMDB 220542 药屋少女的呢喃, got %d %q", res.Media.TMDBID, res.Media.Title)
	}
}

func TestRecognizeEngine_RomajiZeroTitleMismatchMustReject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/tv", "/search/multi":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					// 同年份(+8) + 同类型(+4) = 12 分，但标题与别名完全无关，必须拒绝
					{"id": 314300, "name": "旅行和我和猫", "original_name": "旅と僕と猫", "first_air_date": "2026-03-06", "media_type": "tv", "vote_count": 1},
				},
			})
		case "/tv/314300/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "test-key", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	cand, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title:         "Totally Unrelated Title",
		Year:          "2026",
		Season:        1,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if cand != nil {
		t.Fatalf("expected nil candidate for zero title match, got %+v", cand)
	}
}

func TestRecognizeEngine_RomajiAniListAndBangumiBridge(t *testing.T) {
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search/tv", "/search/multi":
			query := q.Get("query")
			if query == "正反対な君と僕" || query == "相反的你和我" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 278043, "name": "正相反的你与我", "original_name": "正反対な君と僕", "first_air_date": "2026-01-11", "vote_count": 42, "genre_ids": []int{16}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/278043/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/278043":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 278043, "name": "正相反的你与我", "original_name": "正反対な君と僕", "original_language": "ja",
				"first_air_date": "2026-01-11", "vote_average": 7.9, "vote_count": 42,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	anilistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"Page": map[string]any{
					"media": []map[string]any{
						{
							"id": 182301, "format": "TV",
							"title": map[string]any{
								"romaji":  "Seihantai na Kimi to Boku",
								"english": "You and I Are Polar Opposites",
								"native":  "正反対な君と僕",
							},
							"startDate": map[string]any{"year": 2026, "month": 1, "day": 11},
						},
					},
				},
			},
		})
	}))
	defer anilistSrv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: tmdbSrv.URL, APIKeyOrToken: "test-key", HTTPClient: tmdbSrv.Client()})
	anilist := NewAniListClient(AniListConfig{Endpoint: anilistSrv.URL, HTTPClient: anilistSrv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb, AniList: anilist})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:         "Seihantai Na Kimi To Boku",
		Year:          "2026",
		Season:        1,
		Episode:       25,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("AniList-bridged TMDB scrape failed: %v", err)
	}
	if res.Media.TMDBID != 278043 {
		t.Fatalf("expected TMDB 278043 via AniList bridge, got %d", res.Media.TMDBID)
	}
}

func TestRecognizeEngine_RomajiBangumiBridgeWithTMDBAltCrossVerify(t *testing.T) {
	// 场景：TMDB 直接搜 "Kusuriya No Hitorigoto" 返回空，通过 Bangumi 搜到原生片名 "薬屋のひとりごと"，
	// 再反查 TMDB 拉回 #220542 后由 TMDB alternative_titles 验证 "Kusuriya no Hitorigoto" 精确匹配。
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search/tv", "/search/multi":
			query := q.Get("query")
			if query == "薬屋のひとりごと" || query == "药屋少女的呢喃" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 220542, "name": "药屋少女的呢喃", "original_name": "薬屋のひとりごと", "first_air_date": "2023-10-22", "vote_count": 728, "genre_ids": []int{16}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/220542/alternative_titles":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"iso_3166_1": "JP", "title": "Kusuriya no Hitorigoto"},
				},
			})
		case "/tv/220542":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 220542, "name": "药屋少女的呢喃", "original_name": "薬屋のひとりごと", "original_language": "ja",
				"first_air_date": "2023-10-22", "vote_average": 8.7, "vote_count": 728,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v0/search/subjects" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id": 486347, "type": 2, "name": "薬屋のひとりごと", "name_cn": "药屋少女的呢喃",
						"date": "2023-10-22", "platform": "TV", "rating": map[string]any{"score": 8.2, "total": 5000},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer bgmSrv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: tmdbSrv.URL, APIKeyOrToken: "test-key", HTTPClient: tmdbSrv.Client()})
	bgm := NewBangumiClient(BangumiConfig{BaseURL: bgmSrv.URL, HTTPClient: bgmSrv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb, Bangumi: bgm})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:         "Kusuriya No Hitorigoto",
		Year:          "2026",
		Season:        1,
		Episode:       59,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("Bangumi-bridged TMDB scrape failed: %v", err)
	}
	if res.Media.TMDBID != 220542 || res.Media.Title != "药屋少女的呢喃" {
		t.Fatalf("expected TMDB 220542 药屋少女的呢喃, got %d %q", res.Media.TMDBID, res.Media.Title)
	}
}

func TestRecognizeEngine_LongASCIIPrefixFallbackNoRegression(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/search/tv", "/search/multi":
			// 完整无冒号片名搜空，但前两词 "Mushoku Tensei" 能搜出 TMDB 条目
			if q.Get("query") == "Mushoku Tensei" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 94664, "name": "Mushoku Tensei: Jobless Reincarnation", "original_name": "無職転生 ～異世界行ったら本気だす～", "first_air_date": "2021-01-11", "vote_count": 1200, "genre_ids": []int{16}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		case "/tv/94664":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 94664, "name": "无职转生：到了异世界就拿出真本事", "original_name": "無職転生 ～異世界行ったら本気だす～",
				"first_air_date": "2021-01-11", "vote_count": 1200,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "test-key", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	res, err := agg.Scrape(context.Background(), ScrapeQuery{
		Title:         "Mushoku Tensei Jobless Reincarnation",
		ENName:        "Mushoku Tensei Jobless Reincarnation",
		Year:          "2026",
		Season:        3,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("Long ASCII prefix fallback failed: %v", err)
	}
	if res.Media.TMDBID != 94664 {
		t.Fatalf("expected TMDB 94664, got %d", res.Media.TMDBID)
	}
}
