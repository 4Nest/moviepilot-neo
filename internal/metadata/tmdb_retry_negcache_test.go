package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestTMDBGetJSONRetryOnTransientErrorAndNoAPIKeyLeak(t *testing.T) {
	const v3Key = "0123456789abcdef0123456789abcdef"

	t.Run("EOF临时中断重试一次后成功", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			if n == 1 {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						_ = conn.Close()
						return
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           157336,
				"title":        "星际穿越",
				"release_date": "2014-11-07",
			})
		}))
		defer srv.Close()

		cli := NewTMDBClient(TMDBConfig{
			APIKeyOrToken: v3Key,
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
		})
		var out map[string]any
		err := cli.getJSON(context.Background(), "/movie/157336", nil, &out)
		if err != nil {
			t.Fatalf("期望首次 EOF 重试后成功，实际 err=%v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("期望精确请求 2 次（1 次失败 + 1 次重试），实际=%d", hits.Load())
		}
		if out["title"] != "星际穿越" {
			t.Fatalf("返回内容异常: %+v", out)
		}
	})

	t.Run("读超时重试一次且连续失败绝不泄露api_key", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			time.Sleep(150 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 157336})
		}))
		defer srv.Close()

		hc := &http.Client{Timeout: 40 * time.Millisecond}
		cli := NewTMDBClient(TMDBConfig{
			APIKeyOrToken: v3Key,
			BaseURL:       srv.URL,
			HTTPClient:    hc,
		})
		var out map[string]any
		err := cli.getJSON(context.Background(), "/movie/157336", nil, &out)
		if err == nil {
			t.Fatalf("连续超时应返回错误")
		}
		if hits.Load() != 2 {
			t.Fatalf("期望超时后自动重试 1 次共 2 次请求，实际=%d", hits.Load())
		}
		if strings.Contains(err.Error(), v3Key) || strings.Contains(err.Error(), "api_key") {
			t.Fatalf("错误信息严禁泄露 api_key: %v", err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "timeout") {
			t.Fatalf("超时错误应保留安全 timeout 标记以便错误分类，实际=%v", err)
		}
	})

	t.Run("4xx错误不重试且尊重ctx取消", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		cli := NewTMDBClient(TMDBConfig{
			APIKeyOrToken: v3Key,
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
		})
		var out map[string]any
		err := cli.getJSON(context.Background(), "/movie/157336", nil, &out)
		if err == nil || !strings.Contains(err.Error(), "429") {
			t.Fatalf("期望返回 429 错误，实际=%v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("4xx 绝不应重试，期望请求 1 次，实际=%d", hits.Load())
		}

		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		err = cli.getJSON(cctx, "/movie/157336", nil, &out)
		if err == nil {
			t.Fatalf("已取消 ctx 应立即报错")
		}
		if hits.Load() != 1 {
			t.Fatalf("ctx 已取消时不该发起 HTTP 请求，实际总请求=%d", hits.Load())
		}
	})
}

func TestAggregatorNegCacheSkipsTransientErrorsAndCachesNotFound(t *testing.T) {
	const v3Key = "0123456789abcdef0123456789abcdef"

	t.Run("搜到157336但详情临时超时时绝不写入负缓存", func(t *testing.T) {
		var failDetail atomic.Bool
		failDetail.Store(true)
		var detailHits atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/search/movie", "/search/multi":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{
							"id":             157336,
							"media_type":     "movie",
							"title":          "星际穿越",
							"original_title": "Interstellar",
							"release_date":   "2014-11-07",
							"vote_average":   8.6,
							"vote_count":     32000,
						},
					},
				})
			case "/movie/157336":
				detailHits.Add(1)
				if failDetail.Load() {
					if hj, ok := w.(http.Hijacker); ok {
						conn, _, err := hj.Hijack()
						if err == nil {
							_ = conn.Close()
							return
						}
					}
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":                157336,
					"title":             "星际穿越",
					"original_title":    "Interstellar",
					"original_language": "en",
					"release_date":      "2014-11-07",
					"vote_average":      8.6,
				})
			case "/movie/157336/credits", "/movie/157336/external_ids", "/movie/157336/release_dates", "/movie/157336/images":
				_ = json.NewEncoder(w).Encode(map[string]any{})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		tmdb := NewTMDBClient(TMDBConfig{
			APIKeyOrToken: v3Key,
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
		})
		agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

		q := ScrapeQuery{
			Title:         "Interstellar",
			ENName:        "Interstellar",
			Year:          "2014",
			MediaType:     domain.MediaTypeMovie,
			RecognizeMode: true,
		}
		if _, err := agg.Scrape(context.Background(), q); err == nil {
			t.Fatalf("详情持续失败时首次 Scrape 应返回错误")
		}
		if detailHits.Load() < 2 {
			t.Fatalf("期望 /movie/157336 至少触发过 1 次重试，实际=%d", detailHits.Load())
		}

		// 恢复上游详情接口后立即使用同一识别参数重试，必须不能命中负缓存
		failDetail.Store(false)
		res, err := agg.Scrape(context.Background(), q)
		if err != nil || res == nil || res.Media == nil {
			t.Fatalf("上游恢复后再次识别不应命中负缓存，实际 res=%+v err=%v", res, err)
		}
		if res.Media.TMDBID != 157336 || res.Media.Title != "星际穿越" {
			t.Fatalf("期望识别为《星际穿越》TMDBID=157336，实际=%+v", res.Media)
		}
	})

	t.Run("明确not_found无错误时正常写入负缓存", func(t *testing.T) {
		var searchHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			searchHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}))
		defer srv.Close()

		tmdb := NewTMDBClient(TMDBConfig{
			APIKeyOrToken: v3Key,
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
		})
		agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

		q := ScrapeQuery{
			Title:         "DefinitelyNonExistentFilmXYZ",
			Year:          "2099",
			MediaType:     domain.MediaTypeMovie,
			RecognizeMode: true,
		}
		if _, err := agg.Scrape(context.Background(), q); err == nil {
			t.Fatalf("无结果时应返回错误")
		}
		firstHits := searchHits.Load()
		if firstHits == 0 {
			t.Fatalf("首次查询应发出搜索请求")
		}
		if _, err := agg.Scrape(context.Background(), q); err == nil {
			t.Fatalf("二次查询应命中负缓存返回错误")
		}
		if searchHits.Load() != firstHits {
			t.Fatalf("明确 not_found 应命中负缓存不重发请求，before=%d after=%d", firstHits, searchHits.Load())
		}
	})
}
