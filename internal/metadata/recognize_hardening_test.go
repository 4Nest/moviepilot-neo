package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestRecognizeEngine_SequelTypeAndYearHardening(t *testing.T) {
	// 1. 续集号严格隔离：高人气老片《复仇者联盟》(2012) 不得凭借 VoteCount 反杀《复仇者联盟5》(2026)
	av1 := DiscoverItem{
		TMDBID:    24428,
		Type:      domain.MediaTypeMovie,
		Title:     "复仇者联盟",
		EnTitle:   "The Avengers",
		Year:      "2012",
		VoteCount: 31000,
	}
	av5 := DiscoverItem{
		TMDBID:    1003596,
		Type:      domain.MediaTypeMovie,
		Title:     "复仇者联盟5",
		EnTitle:   "Avengers: Doomsday",
		Year:      "2026",
		VoteCount: 18,
	}
	sc1, ts1 := scoreDiscoverCandidate(av1, []string{normTitleKey("复仇者联盟5")}, nil, 2026, domain.MediaTypeMovie, 0, 0)
	sc5, ts5 := scoreDiscoverCandidate(av5, []string{normTitleKey("复仇者联盟5")}, nil, 2026, domain.MediaTypeMovie, 0, 0)
	if sc5 <= sc1 || ts1 >= ts5 {
		t.Fatalf("复仇者联盟5 得分必须远高于第一部: av5=(%.2f, ts=%.2f) vs av1=(%.2f, ts=%.2f)", sc5, ts5, sc1, ts1)
	}

	// 无年份查询《复仇者联盟5》时同样不得把第一部当高分前缀匹配
	sc1NoY, ts1NoY := scoreDiscoverCandidate(av1, []string{normTitleKey("复仇者联盟5")}, nil, 0, domain.MediaTypeMovie, 0, 0)
	if ts1NoY >= 5 || sc1NoY >= 10 {
		t.Fatalf("无年份查询复仇者联盟5时，第一部不应获得前缀高分: sc=%.2f ts=%.2f", sc1NoY, ts1NoY)
	}

	// 2. 媒体类型强互斥：新开播电视剧 (VoteCount=5) 绝不可被高人气同名电影 (VoteCount=12000) 反杀
	tvNew := DiscoverItem{
		TMDBID:    290001,
		Type:      domain.MediaTypeTV,
		Title:     "Ignite",
		EnTitle:   "Ignite",
		Year:      "2025",
		VoteCount: 5,
	}
	movieHot := DiscoverItem{
		TMDBID:    990001,
		Type:      domain.MediaTypeMovie,
		Title:     "Ignite",
		EnTitle:   "Ignite",
		Year:      "2025",
		VoteCount: 12000,
	}
	scTV, _ := scoreDiscoverCandidate(tvNew, []string{"ignite"}, nil, 2025, domain.MediaTypeTV, 1, 0)
	scMV, _ := scoreDiscoverCandidate(movieHot, []string{"ignite"}, nil, 2025, domain.MediaTypeTV, 1, 0)
	if scTV <= scMV {
		t.Fatalf("明确 TV 查询时低人气新剧应战胜高人气同名电影: tv=%.2f vs movie=%.2f", scTV, scMV)
	}

	// 3. 电影带明确年份时，高人气 1995 老片不得触发早停压过 2025 新片（Mock TMDB 端到端验证）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		y := r.URL.Query().Get("year")
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/search/movie") {
			if y == "2025" && q == "火种" {
				// 模拟中文名带年份未返回，逼迫进入英文名检索
				_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
				return
			}
			if y == "" && q == "火种" {
				// 无年份时返回一个超高人气的 1995 年同名老片
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 199501, "title": "火种", "original_title": "火种", "release_date": "1995-05-01", "vote_count": 20000},
					},
				})
				return
			}
			if q == "Hope" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 1553498, "title": "火种", "original_title": "Hope", "release_date": "2025-10-01", "vote_count": 12},
					},
				})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})
	best, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		CNName:    "火种",
		ENName:    "Hope",
		Year:      "2025",
		MediaType: domain.MediaTypeMovie,
	})
	if err != nil || best == nil {
		t.Fatalf("期望识别成功，实际 best=%+v err=%v", best, err)
	}
	if best.TMDBID != 1553498 {
		t.Fatalf("2025 新电影《火种》不应被 1995 高人气老片早停劫持，期望 TMDB#1553498，实际=%d", best.TMDBID)
	}

	// 4. 简体查询自动派生安全繁体回退词
	_, fallbacks := buildRecognizeKeywordPlan(ScrapeQuery{CNName: "复仇者联盟5", MediaType: domain.MediaTypeMovie})
	hasTrad := false
	for _, f := range fallbacks {
		if strings.Contains(f, "復仇者聯盟") {
			hasTrad = true
			break
		}
	}
	if !hasTrad {
		t.Fatalf("简体片名应自动生成安全繁体回退搜索词，实际 fallbacks=%v", fallbacks)
	}
}

func TestRecognizeEngine_RomajiPlaceholderCannotHijackCanonicalAnime(t *testing.T) {
	// 复现真实线上故障：搜索日漫罗马音 "Kimi ga Shinu made Koi wo Shitai" (2026) 时，
	// TMDB 返回无年份/无海报/0 投票的野鸡重复条目 #338046（标题恰好字面等于罗马音）与真正主条目 #285574《与你相恋到生命尽头》(2026)，
	// 引擎绝不可因 #338046 标题精确匹配触发早停，必须通过 alternative_titles 核验正确命中 #285574。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/search/tv"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"id":                338046,
						"name":              "Kimi ga Shinu made Koi wo Shitai",
						"original_name":     "Kimi ga Shinu made Koi wo Shitai",
						"first_air_date":    "",
						"poster_path":       "",
						"vote_count":        0,
						"original_language": "pt",
						"origin_country":    []string{"BR"},
					},
					{
						"id":                285574,
						"name":              "与你相恋到生命尽头",
						"original_name":     "きみが死ぬまで恋をしたい",
						"first_air_date":    "2026-07-04",
						"poster_path":       "/poster-285574.jpg",
						"vote_count":        20,
						"vote_average":      8.2,
						"original_language": "ja",
						"origin_country":    []string{"JP"},
					},
				},
			})
		case strings.Contains(r.URL.Path, "/tv/285574/alternative_titles"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"iso_3166_1": "JP", "title": "Kimi ga Shinu made Koi wo Shitai"},
					{"iso_3166_1": "US", "title": "I Want to Love You Till Your Dying Day"},
				},
			})
		case strings.Contains(r.URL.Path, "/tv/338046/alternative_titles"):
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}
	}))
	defer srv.Close()

	tmdbCli := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL + "/3", HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli})
	best, err := agg.resolveBestTMDBCandidate(context.Background(), ScrapeQuery{
		Title:         "Kimi Ga Shinu Made Koi Wo Shitai",
		ENName:        "Kimi Ga Shinu Made Koi Wo Shitai",
		Year:          "2026",
		Season:        1,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || best == nil {
		t.Fatalf("期望识别成功，实际 best=%+v err=%v", best, err)
	}
	if best.TMDBID != 285574 {
		t.Fatalf("无年份无海报占位条目 #338046 不得劫持正式主条目 #285574，实际=%d (%s)", best.TMDBID, best.Title)
	}
}
