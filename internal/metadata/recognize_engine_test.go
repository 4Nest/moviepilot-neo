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
