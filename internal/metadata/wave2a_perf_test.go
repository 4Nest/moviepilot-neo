package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestWave2A_MediaInfoLiteVsFullDetailContract(t *testing.T) {
	ctx := context.Background()

	// 构造含 20 位演员 + 16 部推荐 + 多张图片的模拟 TMDB 全量响应
	castList := make([]map[string]any, 0, 20)
	for i := 1; i <= 20; i++ {
		castList = append(castList, map[string]any{
			"id":                   1000 + i,
			"name":                 fmt.Sprintf("Actor %02d With Long Profile Name", i),
			"original_name":        fmt.Sprintf("Original Actor %02d", i),
			"character":            fmt.Sprintf("Character Role %02d in Series", i),
			"known_for_department": "Acting",
			"profile_path":         fmt.Sprintf("/actor_profile_image_path_%02d.jpg", i),
			"gender":               1,
			"order":                i - 1,
		})
	}
	recList := make([]map[string]any, 0, 16)
	for i := 1; i <= 16; i++ {
		recList = append(recList, map[string]any{
			"id":            20000 + i,
			"media_type":    "tv",
			"name":          fmt.Sprintf("Recommended Show %02d", i),
			"original_name": fmt.Sprintf("Recommended Original Show %02d", i),
			"overview":      strings.Repeat("这是一段很长的推荐剧集简介内容用于验证热路径瘦身效果。", 5),
			"poster_path":   fmt.Sprintf("/rec_poster_%02d.jpg", i),
			"backdrop_path": fmt.Sprintf("/rec_backdrop_%02d.jpg", i),
			"vote_average":  8.2,
			"vote_count":    500 + i,
			"genre_ids":     []int{16, 18},
		})
	}

	var appendParams []string
	var mu sync.Mutex
	var detailHTTPCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/tv":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"id":             209867,
						"media_type":     "tv",
						"name":           "葬送的芙莉莲",
						"original_name":  "葬送のフリーレン",
						"first_air_date": "2023-09-29",
						"vote_average":   8.9,
						"vote_count":     1800,
						"genre_ids":      []int{16, 18},
					},
				},
			})
		case "/tv/209867":
			detailHTTPCount.Add(1)
			app := r.URL.Query().Get("append_to_response")
			mu.Lock()
			appendParams = append(appendParams, app)
			mu.Unlock()

			payload := map[string]any{
				"id":                 209867,
				"name":               "葬送的芙莉莲",
				"original_name":      "葬送のフリーレン",
				"original_language":  "ja",
				"origin_country":     []string{"JP"},
				"first_air_date":     "2023-09-29",
				"overview":           "勇者小队打倒魔王后的旅程。",
				"poster_path":        "/frieren.jpg",
				"backdrop_path":      "/frieren_bg.jpg",
				"vote_average":       8.9,
				"vote_count":         1800,
				"number_of_seasons":  1,
				"number_of_episodes": 28,
				"genres":             []map[string]any{{"id": 16, "name": "动画"}, {"id": 18, "name": "剧情"}},
				"seasons":            []map[string]any{{"season_number": 1, "episode_count": 28, "air_date": "2023-09-29"}},
				"external_ids":       map[string]any{"imdb_id": "tt22248376", "tvdb_id": 424536},
				"alternative_titles": map[string]any{
					"results": []map[string]any{
						{"iso_3166_1": "US", "title": "Frieren: Beyond Journey's End"},
					},
				},
				"translations": map[string]any{
					"translations": []map[string]any{
						{"iso_639_1": "en", "data": map[string]any{"name": "Frieren: Beyond Journey's End"}},
					},
				},
			}
			if strings.Contains(app, "credits") {
				payload["credits"] = map[string]any{
					"cast": castList,
					"crew": []map[string]any{{"id": 99, "name": "斋藤圭一郎", "job": "Director", "department": "Directing"}},
				}
			}
			if strings.Contains(app, "recommendations") {
				payload["recommendations"] = map[string]any{"results": recList}
			}
			if strings.Contains(app, "images") {
				payload["images"] = map[string]any{
					"posters":   []map[string]any{{"file_path": "/p1.jpg", "iso_639_1": "zh", "width": 1000, "height": 1500}},
					"backdrops": []map[string]any{{"file_path": "/b1.jpg", "iso_639_1": "en", "width": 1920, "height": 1080}},
				}
			}
			if strings.Contains(app, "episode_groups") {
				payload["episode_groups"] = map[string]any{
					"results": []map[string]any{{"id": "grp-1", "name": "连续播出", "episode_count": 28, "group_count": 1, "type": 6}},
				}
			}
			if strings.Contains(app, "content_ratings") {
				payload["content_ratings"] = map[string]any{
					"results": []map[string]any{{"iso_3166_1": "JP", "rating": "PG-12"}},
				}
			}
			_ = json.NewEncoder(w).Encode(payload)
		case "/tv/209867/season/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"season_number": 1,
				"episodes": []map[string]any{
					{"season_number": 1, "episode_number": 1, "name": "冒险的终点", "air_date": "2023-09-29"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL, HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	// 1. 识别热路径（RecognizeMode: true）：必须走轻量模式，严禁抓取或携带 credits/recommendations/images
	recRes, err := agg.Scrape(ctx, ScrapeQuery{
		Title:         "葬送的芙莉莲",
		CNName:        "葬送的芙莉莲",
		Year:          "2023",
		Season:        1,
		Episode:       1,
		MediaType:     domain.MediaTypeTV,
		RecognizeMode: true,
	})
	if err != nil || recRes == nil || recRes.Media == nil {
		t.Fatalf("RecognizeMode Scrape 失败: %v", err)
	}
	if len(appendParams) != 1 {
		t.Fatalf("期望 1 次详情请求，实际=%d", len(appendParams))
	}
	if strings.Contains(appendParams[0], "credits") || strings.Contains(appendParams[0], "recommendations") || strings.Contains(appendParams[0], "images") {
		t.Fatalf("RecognizeMode 不得请求 credits/recommendations/images，实际 append_to_response=%q", appendParams[0])
	}
	for _, heavyKey := range []string{"actors", "recommendations", "directors_info", "directors", "cast", "writers", "episode_groups", "certification"} {
		if _, exists := recRes.Media.Extra[heavyKey]; exists {
			t.Fatalf("RecognizeMode MediaInfo.Extra 不应携带冗余大字段 %q", heavyKey)
		}
	}
	if names, ok := recRes.Media.Extra["names"].([]string); !ok || len(names) < 2 {
		t.Fatalf("RecognizeMode 应保留 Extra[\"names\"] 供搜种匹配，实际=%#v", recRes.Media.Extra["names"])
	}
	if len(recRes.Media.Seasons[1]) != 28 {
		t.Fatalf("RecognizeMode 应保留 Seasons[1]=28 集，实际=%v", recRes.Media.Seasons)
	}

	// 2. 详情页调用（GetDetail 与 Scrape RecognizeMode=false）：必须不受先前的轻量缓存影响，完整返回 20 演员 + 16 推荐 + 图集 + 剧集组
	detailRes, err := tmdb.GetDetail(ctx, domain.MediaTypeTV, 209867, 1, "")
	if err != nil || detailRes == nil {
		t.Fatalf("GetDetail 失败: %v", err)
	}
	if len(detailRes.Actors) != 20 || len(detailRes.Recommendations) != 16 || len(detailRes.Posters) != 1 || len(detailRes.EpisodeGroups) != 1 {
		t.Fatalf("GetDetail 必须完整返回演员/推荐/图集/剧集组，实际 actors=%d recs=%d posters=%d groups=%d",
			len(detailRes.Actors), len(detailRes.Recommendations), len(detailRes.Posters), len(detailRes.EpisodeGroups))
	}

	scrapeFull, err := agg.Scrape(ctx, ScrapeQuery{
		TMDBID:    209867,
		MediaType: domain.MediaTypeTV,
		Season:    1,
	})
	if err != nil || scrapeFull == nil || scrapeFull.Media == nil {
		t.Fatalf("详情刮削失败: %v", err)
	}
	if _, ok := scrapeFull.Media.Extra["actors"]; !ok {
		t.Fatalf("详情页 Scrape 必须保留 Extra[\"actors\"]")
	}
	if _, ok := scrapeFull.Media.Extra["recommendations"]; !ok {
		t.Fatalf("详情页 Scrape 必须保留 Extra[\"recommendations\"]")
	}
	if detailHTTPCount.Load() != 2 {
		t.Fatalf("全量 GetDetail 与 Scrape 应共享全量详情缓存（总计 1 次 lite + 1 次 full = 2），实际=%d", detailHTTPCount.Load())
	}

	// 对比序列化体积：轻量 MediaInfo 应显著小于全量 MediaInfo
	liteJSON, _ := json.Marshal(recRes.Media)
	fullJSON, _ := json.Marshal(scrapeFull.Media)
	if len(liteJSON) >= len(fullJSON)/3 {
		t.Fatalf("轻量 MediaInfo 体积瘦身不足: lite=%dB full=%dB", len(liteJSON), len(fullJSON))
	}

	// 3. 已有全量缓存时，新的轻量识别查询应直接命中全量缓存投影为瘦身结果（0 新增 HTTP 请求）
	liteAfterFull, err := agg.Scrape(ctx, ScrapeQuery{
		TMDBID:        209867,
		MediaType:     domain.MediaTypeTV,
		Season:        1,
		RecognizeMode: true,
	})
	if err != nil || liteAfterFull == nil || liteAfterFull.Media == nil {
		t.Fatalf("轻量识别复用全量缓存失败: %v", err)
	}
	if _, exists := liteAfterFull.Media.Extra["actors"]; exists {
		t.Fatalf("从全量缓存投影的轻量结果不应暴露 actors")
	}
	if detailHTTPCount.Load() != 2 {
		t.Fatalf("期望 0 新增详情请求，实际 detailHTTPCount=%d", detailHTTPCount.Load())
	}
}

func TestWave2A_RecognizeNormalizationCrossEpisodeAndForceRefresh(t *testing.T) {
	ctx := context.Background()
	var searchCalls atomic.Int32
	var detailCalls atomic.Int32
	var titleVersion atomic.Int32
	titleVersion.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/tv":
			searchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"id":             209867,
						"name":           "葬送的芙莉莲",
						"original_name":  "葬送のフリーレン",
						"first_air_date": "2023-09-29",
						"vote_count":     1800,
					},
				},
			})
		case "/tv/209867":
			detailCalls.Add(1)
			title := "葬送的芙莉莲"
			if titleVersion.Load() > 1 {
				title = "葬送的芙莉莲 v2"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                209867,
				"name":              title,
				"original_name":     "葬送のフリーレン",
				"original_language": "ja",
				"first_air_date":    "2023-09-29",
				"external_ids":      map[string]any{"imdb_id": "tt22248376"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: srv.URL, HTTPClient: srv.Client()})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

	// 同剧 S01E01..S01E24 + 不同压制组标签 + 繁简差异 + 标点差异，均应归一化命中同一缓存
	groups := []string{"[Lilith-Raws]", "[LoliHouse]", "[ANi]", "[BeanSub]"}
	for ep := 1; ep <= 24; ep++ {
		rawTitle := fmt.Sprintf("%s 葬送的芙莉莲 S01E%02d", groups[ep%len(groups)], ep)
		cn := "葬送的芙莉莲"
		en := "Frieren: Beyond Journey's End"
		if ep%2 == 0 {
			rawTitle = fmt.Sprintf("%s 葬送的芙莉蓮 第%02d集", groups[ep%len(groups)], ep)
			cn = "葬送的芙莉蓮"
			en = "Frieren Beyond Journeys End"
		}
		res, err := agg.Scrape(ctx, ScrapeQuery{
			Title:         rawTitle,
			CNName:        cn,
			ENName:        en,
			Year:          "2023",
			MediaType:     domain.MediaTypeTV,
			Season:        1,
			Episode:       ep,
			RecognizeMode: true,
		})
		if err != nil || res == nil || res.Media == nil || res.Media.TMDBID != 209867 {
			t.Fatalf("E%02d 识别失败: res=%+v err=%v", ep, res, err)
		}
	}
	if searchCalls.Load() != 1 || detailCalls.Load() != 1 {
		t.Fatalf("24 集不同压制组期望仅触发 1 次上游搜索+1 次轻量详情，实际 search=%d detail=%d",
			searchCalls.Load(), detailCalls.Load())
	}

	// 验证 Season 不同时不会串季缓存，但会复用底层 TMDB 基础详情缓存（仅新增 1 次搜索，0 新增详情请求）
	resS2, err := agg.Scrape(ctx, ScrapeQuery{
		Title:         "葬送的芙莉莲",
		CNName:        "葬送的芙莉莲",
		ENName:        "Frieren: Beyond Journey's End",
		Year:          "2023",
		MediaType:     domain.MediaTypeTV,
		Season:        2,
		Episode:       1,
		RecognizeMode: true,
	})
	if err != nil || resS2 == nil || resS2.Media == nil || resS2.Media.Season == nil || *resS2.Media.Season != 2 {
		t.Fatalf("Season 2 识别结果异常: %+v err=%v", resS2, err)
	}
	if detailCalls.Load() != 1 {
		t.Fatalf("Season 2 应复用 TMDB 基础详情缓存，期望 detailCalls=1，实际=%d", detailCalls.Load())
	}

	// 验证 ForceRefresh 旁路：上游更新后，ForceRefresh=true 穿透缓存并回写新值
	titleVersion.Store(2)
	resCached, err := agg.Scrape(ctx, ScrapeQuery{
		Title:         "葬送的芙莉莲",
		CNName:        "葬送的芙莉莲",
		ENName:        "Frieren: Beyond Journey's End",
		Year:          "2023",
		MediaType:     domain.MediaTypeTV,
		Season:        1,
		Episode:       5,
		RecognizeMode: true,
	})
	if err != nil || resCached.Media.Title != "葬送的芙莉莲" {
		t.Fatalf("非强制刷新应命中旧缓存，实际=%+v err=%v", resCached, err)
	}

	resFresh, err := agg.Scrape(ctx, ScrapeQuery{
		Title:         "葬送的芙莉莲",
		CNName:        "葬送的芙莉莲",
		ENName:        "Frieren: Beyond Journey's End",
		Year:          "2023",
		MediaType:     domain.MediaTypeTV,
		Season:        1,
		Episode:       5,
		RecognizeMode: true,
		ForceRefresh:  true,
	})
	if err != nil || resFresh.Media.Title != "葬送的芙莉莲 v2" {
		t.Fatalf("ForceRefresh 应绕过缓存获取最新数据，实际=%+v err=%v", resFresh, err)
	}
	resAfterFresh, err := agg.Scrape(ctx, ScrapeQuery{
		Title:         "葬送的芙莉莲",
		CNName:        "葬送的芙莉莲",
		ENName:        "Frieren: Beyond Journey's End",
		Year:          "2023",
		MediaType:     domain.MediaTypeTV,
		Season:        1,
		Episode:       12,
		RecognizeMode: true,
	})
	if err != nil || resAfterFresh.Media.Title != "葬送的芙莉莲 v2" {
		t.Fatalf("ForceRefresh 后新结果应回写缓存，实际=%+v err=%v", resAfterFresh, err)
	}

	// 验证特殊固有标题不被误剥离
	if got := normRecognizeTitle("【我推的孩子】"); got != "我推的孩子" {
		t.Fatalf("【我推的孩子】 归一化异常: %q", got)
	}
	if got := normRecognizeTitle("复仇者联盟5"); got != "复仇者联盟5" {
		t.Fatalf("复仇者联盟5 续集编号不应被剥离: %q", got)
	}
}

func TestWave2A_SingleflightCoalescesRecognizeDetailAndCalendar(t *testing.T) {
	t.Run("并发Recognize_GetDetail_季日历均合并为单次上游请求且无数据竞态", func(t *testing.T) {
		var searchHits atomic.Int32
		var detailHits atomic.Int32
		var seasonCalHits atomic.Int32
		var bgmCalHits atomic.Int32

		tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(25 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/search/tv":
				searchHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 100, "name": "并发番剧", "original_name": "Concurrent Anime", "first_air_date": "2026-01-01", "vote_count": 200},
					},
				})
			case "/tv/100":
				detailHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 100, "name": "并发番剧", "original_name": "Concurrent Anime",
					"first_air_date": "2026-01-01", "external_ids": map[string]any{"imdb_id": "tt1000001"},
				})
			case "/tv/100/season/1":
				seasonCalHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"season_number": 1,
					"episodes": []map[string]any{
						{"season_number": 1, "episode_number": 1, "name": "第1话", "air_date": "2026-01-01"},
					},
				})
			case "/tv/100/season/2":
				seasonCalHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"season_number": 2,
					"episodes": []map[string]any{
						{"season_number": 2, "episode_number": 1, "name": "第2季第1话", "air_date": "2026-07-01"},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer tmdbSrv.Close()

		bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(25 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v0/subjects/400602":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 400602, "type": 2, "name": "并发番剧", "date": "2026-01-01"})
			case "/v0/episodes":
				bgmCalHits.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{"id": 1, "sort": 1, "ep": 1, "name_cn": "第1话", "airdate": "2026-01-01"}},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer bgmSrv.Close()

		tmdb := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: tmdbSrv.URL, HTTPClient: tmdbSrv.Client()})
		bgm := NewBangumiClient(BangumiConfig{BaseURL: bgmSrv.URL, HTTPClient: bgmSrv.Client()})
		agg := NewAggregator(AggregatorConfig{TMDB: tmdb, Bangumi: bgm})

		// 1. 20 路并发 Recognize（E01..E20）合并为 1 次 search + 1 次 lite detail，并各自篡改返回 MediaInfo 测竞态
		const workers = 20
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			ep := i + 1
			go func(epNo int) {
				defer wg.Done()
				res, err := agg.Scrape(context.Background(), ScrapeQuery{
					Title:         fmt.Sprintf("[Group%d] 并发番剧 S01E%02d", epNo, epNo),
					CNName:        "并发番剧",
					Year:          "2026",
					MediaType:     domain.MediaTypeTV,
					Season:        1,
					Episode:       epNo,
					RecognizeMode: true,
				})
				if err != nil || res == nil || res.Media == nil || res.Media.TMDBID != 100 {
					t.Errorf("并发 Recognize E%02d 失败: res=%+v err=%v", epNo, res, err)
					return
				}
				// 模拟上层业务原地改写 Category/Season/Extra，验证克隆隔离无数据竞态
				res.Media.Category = "日番-" + strconv.Itoa(epNo)
				sn := epNo
				res.Media.Season = &sn
				res.Media.Extra["custom"] = epNo
			}(ep)
		}
		wg.Wait()
		if searchHits.Load() != 1 || detailHits.Load() != 1 {
			t.Fatalf("20 路并发 Recognize 应合并为 1 次 search + 1 次 detail，实际 search=%d detail=%d",
				searchHits.Load(), detailHits.Load())
		}

		// 2. 16 路并发 TMDB GetDetail(full) 合并为 1 次全量详情 + 1 次季日历
		wg.Add(16)
		for i := 0; i < 16; i++ {
			go func(idx int) {
				defer wg.Done()
				d, err := tmdb.GetDetail(context.Background(), domain.MediaTypeTV, 100, 1, "")
				if err != nil || d == nil || len(d.Calendar) != 1 {
					t.Errorf("并发 GetDetail 失败: d=%+v err=%v", d, err)
					return
				}
				d.Media.Category = "mutated-" + strconv.Itoa(idx)
			}(i)
		}
		wg.Wait()
		if detailHits.Load() != 2 {
			t.Fatalf("期望仅新增 1 次全量 /tv/100（总计 2），实际=%d", detailHits.Load())
		}
		if seasonCalHits.Load() != 1 {
			t.Fatalf("16 路并发 GetDetail(S01) 应合并为 1 次 /season/1，实际=%d", seasonCalHits.Load())
		}

		// 3. 查第 2 季时应复用第 1 季已缓存的 /tv/100 基础详情，仅拉取 /season/2
		d2, err := tmdb.GetDetail(context.Background(), domain.MediaTypeTV, 100, 2, "")
		if err != nil || d2 == nil || len(d2.Calendar) != 1 || d2.Calendar[0].Season != 2 {
			t.Fatalf("GetDetail S02 失败: %+v err=%v", d2, err)
		}
		if detailHits.Load() != 2 || seasonCalHits.Load() != 2 {
			t.Fatalf("S02 应复用 /tv/100（detailHits=2）并仅新增 /season/2（seasonCalHits=2），实际 detail=%d cal=%d",
				detailHits.Load(), seasonCalHits.Load())
		}

		// 4. 16 路并发模拟 GetEpisodeAirDates（IncludeCalendar=true, TMDBID+BangumiID）合并与 3h 缓存复用
		wg.Add(16)
		for i := 0; i < 16; i++ {
			go func() {
				defer wg.Done()
				res, err := agg.Scrape(context.Background(), ScrapeQuery{
					MediaType:       domain.MediaTypeTV,
					TMDBID:          100,
					BangumiID:       400602,
					Season:          1,
					IncludeCalendar: true,
				})
				if err != nil || res == nil || len(res.Calendar) == 0 {
					t.Errorf("并发 GetEpisodeAirDates 失败: res=%+v err=%v", res, err)
				}
			}()
		}
		wg.Wait()
		if bgmCalHits.Load() != 1 {
			t.Fatalf("16 路并发 GetEpisodeAirDates 应合并为 1 次 Bangumi 日历请求，实际=%d", bgmCalHits.Load())
		}
		// 二次顺序调用直接命中 3h 日历缓存
		if resCal2, err := agg.Scrape(context.Background(), ScrapeQuery{
			MediaType:       domain.MediaTypeTV,
			TMDBID:          100,
			BangumiID:       400602,
			Season:          1,
			IncludeCalendar: true,
		}); err != nil || len(resCal2.Calendar) == 0 {
			t.Fatalf("日历缓存二次命中失败: %v", err)
		}
		if bgmCalHits.Load() != 1 {
			t.Fatalf("二次 GetEpisodeAirDates 应命中 3h 缓存不重发请求，实际 bgmCalHits=%d", bgmCalHits.Load())
		}
	})

	t.Run("singleflight单等待方取消不误杀同组其余等待方且全员取消立即中止上游", func(t *testing.T) {
		sf := newSingleflightGroup[string]()

		// 场景 A：A 超时取消，B 仍能正常等待拿到结果
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		fn := func(callCtx context.Context) (string, error) {
			calls.Add(1)
			close(started)
			select {
			case <-release:
				return "ok", nil
			case <-callCtx.Done():
				return "", callCtx.Err()
			}
		}

		ctxA, cancelA := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancelA()
		ctxB, cancelB := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancelB()

		var errA, errB error
		var valB string
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errA = sf.Do(ctxA, "k1", fn)
		}()
		<-started
		go func() {
			defer wg.Done()
			valB, errB = sf.Do(ctxB, "k1", fn)
		}()
		time.Sleep(40 * time.Millisecond) // 确保 A 已超时退出
		close(release)
		wg.Wait()

		if errA == nil {
			t.Fatalf("等待方 A 超时应返回错误")
		}
		if errB != nil || valB != "ok" {
			t.Fatalf("等待方 A 取消不得误杀同组等待方 B，实际 val=%q err=%v", valB, errB)
		}
		if calls.Load() != 1 {
			t.Fatalf("期望仅执行 1 次 fn，实际=%d", calls.Load())
		}

		// 场景 B：唯一等待方取消，底层 callCtx 必须立即被取消
		var canceledByCaller atomic.Bool
		ctxOnly, cancelOnly := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancelOnly()
		_, errOnly := sf.Do(ctxOnly, "k2", func(callCtx context.Context) (string, error) {
			<-callCtx.Done()
			canceledByCaller.Store(true)
			return "", callCtx.Err()
		})
		if errOnly == nil {
			t.Fatalf("超时取消应返回错误")
		}
		// 稍等 goroutine 观察到 cancel
		deadline := time.Now().Add(200 * time.Millisecond)
		for !canceledByCaller.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !canceledByCaller.Load() {
			t.Fatalf("全部等待方取消后应立即取消底层 callCtx")
		}
	})
}

func TestWave2A_NegativeCacheWithDoubanWAFAndAmplificationLimit(t *testing.T) {
	ctx := context.Background()

	t.Run("主源TMDB正常空结果即使豆瓣风控失败仍写入30m负缓存且限制外网回退放大", func(t *testing.T) {
		var tmdbHits atomic.Int32
		var doubanHits atomic.Int32
		var bgmHits atomic.Int32

		tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tmdbHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}))
		defer tmdbSrv.Close()

		doubanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			doubanHits.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer doubanSrv.Close()

		bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bgmHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer bgmSrv.Close()

		tmdb := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: tmdbSrv.URL, HTTPClient: tmdbSrv.Client()})
		douban := NewDoubanClient(DoubanConfig{RexxarBaseURL: doubanSrv.URL, WebBaseURL: doubanSrv.URL, HTTPClient: doubanSrv.Client()})
		bgm := NewBangumiClient(BangumiConfig{BaseURL: bgmSrv.URL, HTTPClient: bgmSrv.Client()})
		agg := NewAggregator(AggregatorConfig{TMDB: tmdb, Douban: douban, Bangumi: bgm})

		q := ScrapeQuery{
			Title:          "Super Obscure Unlisted Release Title",
			CNName:         "某完全冷门未收录节目：第一部",
			ENName:         "Super Obscure Unlisted Release Title",
			SubtitleCNName: "冷门未收录别名",
			Year:           "2026",
			MediaType:      domain.MediaTypeTV,
			Season:         1,
			Episode:        1,
			RecognizeMode:  true,
		}
		if _, err := agg.Scrape(ctx, q); err == nil {
			t.Fatalf("未收录标题首次 Scrape 应返回无匹配错误")
		}
		firstTMDB := tmdbHits.Load()
		firstDouban := doubanHits.Load()
		firstBGM := bgmHits.Load()
		if firstTMDB == 0 || firstTMDB > 10 {
			t.Fatalf("单次识别失败 TMDB 外网回退放大次数应受控在 (0, 10]，实际=%d", firstTMDB)
		}
		if firstDouban == 0 {
			t.Fatalf("首次未命中应尝试过一次豆瓣兜底")
		}

		// 模拟随后 50 集/条相同冷门标题轰炸：必须全部命中 30m 负缓存，0 次外部请求！
		for ep := 2; ep <= 50; ep++ {
			qEp := q
			qEp.Episode = ep
			qEp.Title = fmt.Sprintf("[SubGroup%d] %s", ep, q.Title)
			if _, err := agg.Scrape(ctx, qEp); err == nil {
				t.Fatalf("E%02d 应命中负缓存返回错误", ep)
			}
		}
		if tmdbHits.Load() != firstTMDB || doubanHits.Load() != firstDouban || bgmHits.Load() != firstBGM {
			t.Fatalf("主源空结果+豆瓣风控后必须写入负缓存防重复轰炸，hits before=(%d,%d,%d) after=(%d,%d,%d)",
				firstTMDB, firstDouban, firstBGM, tmdbHits.Load(), doubanHits.Load(), bgmHits.Load())
		}
	})

	t.Run("主源TMDB遭遇429限流立即熔断不放大请求且绝不写负缓存", func(t *testing.T) {
		var rateLimited atomic.Bool
		rateLimited.Store(true)
		var tmdbHits atomic.Int32

		tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tmdbHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if rateLimited.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			switch r.URL.Path {
			case "/search/movie":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{
						{"id": 157336, "title": "星际穿越", "original_title": "Interstellar", "release_date": "2014-11-07", "vote_count": 32000},
					},
				})
			case "/movie/157336":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 157336, "title": "星际穿越", "original_title": "Interstellar", "release_date": "2014-11-07",
					"external_ids": map[string]any{"imdb_id": "tt0816692"},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer tmdbSrv.Close()

		tmdb := NewTMDBClient(TMDBConfig{APIKeyOrToken: "0123456789abcdef0123456789abcdef", BaseURL: tmdbSrv.URL, HTTPClient: tmdbSrv.Client()})
		agg := NewAggregator(AggregatorConfig{TMDB: tmdb})

		q := ScrapeQuery{
			Title:         "Interstellar",
			CNName:        "星际穿越",
			ENName:        "Interstellar",
			Year:          "2014",
			MediaType:     domain.MediaTypeMovie,
			RecognizeMode: true,
		}
		if _, err := agg.Scrape(ctx, q); err == nil {
			t.Fatalf("TMDB 429 时首次识别应返回错误")
		}
		if tmdbHits.Load() != 1 {
			t.Fatalf("遭遇 429 限流应立即熔断禁止继续回退放大，期望 1 次请求，实际=%d", tmdbHits.Load())
		}

		// 解除限流后立即重试，不得命中负缓存
		rateLimited.Store(false)
		res, err := agg.Scrape(ctx, q)
		if err != nil || res == nil || res.Media == nil || res.Media.TMDBID != 157336 {
			t.Fatalf("429 恢复后不得命中负缓存，期望命中 157336，实际 res=%+v err=%v", res, err)
		}
	})
}

func TestWave2A_LRUEvictionAndConcurrentStressNoRace(t *testing.T) {
	// 1. 验证确定性 LRU 淘汰顺序（最近访问的 A 不应被淘汰，最久未使用的 B 应被淘汰）
	lru := newTTLLRUCache[int](3)
	lru.set("A", 1, time.Hour)
	lru.set("B", 2, time.Hour)
	lru.set("C", 3, time.Hour)
	if v, ok := lru.get("A"); !ok || v != 1 {
		t.Fatalf("期望命中 A=1，实际 ok=%v v=%d", ok, v)
	}
	// 当前顺序（MRU -> LRU）：A, C, B；插入 D 应精确淘汰 B
	lru.set("D", 4, time.Hour)
	if _, ok := lru.get("B"); ok {
		t.Fatalf("最久未使用的 B 应被 LRU 淘汰")
	}
	for _, k := range []string{"A", "C", "D"} {
		if _, ok := lru.get(k); !ok {
			t.Fatalf("活跃键 %q 不应被淘汰", k)
		}
	}
	if lru.len() != 3 {
		t.Fatalf("有界 LRU 大小应保持 3，实际=%d", lru.len())
	}

	// 验证过期键自动失效
	lru.set("EXP", 99, 10*time.Millisecond)
	time.Sleep(25 * time.Millisecond)
	if _, ok := lru.get("EXP"); ok {
		t.Fatalf("已过期键 EXP 不应命中")
	}

	// 2. 高并发读写淘汰压测（配合 go test -race 验证零数据竞态）
	rc := newRecognizeCacheWithCap(8)
	var wg sync.WaitGroup
	for g := 0; g < 24; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := fmt.Sprintf("k-%d", (gid*7+i)%20)
				if i%17 == 0 {
					rc.set(key, nil, 50*time.Millisecond)
				} else if i%3 == 0 {
					rc.set(key, &ScrapeResult{
						Media: &domain.MediaInfo{
							Title:  "标题-" + key,
							TMDBID: i + 1,
							Extra:  map[string]any{"names": []string{"别名1", "别名2"}},
						},
					}, time.Minute)
				} else {
					if res, hit := rc.get(key); hit && res != nil && res.Media != nil {
						res.Media.Category = "concurrent-cat"
					}
				}
			}
		}(g)
	}
	wg.Wait()
	if rc.lru.len() > 8 {
		t.Fatalf("并发淘汰后容量不得超出上限 8，实际=%d", rc.lru.len())
	}
}
