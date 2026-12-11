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

func TestDoubanDetailLinksTMDBAndDiscoverOmitsInternalCategory(t *testing.T) {
	ctx := context.Background()

	// 1. 模拟豆瓣 Rexxar（返回无 imdb 的新片详情 + 含 chart 推广卡的探索列表）
	doubanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/subject/36877090":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "36877090",
				"type":           "movie",
				"subtype":        "movie",
				"title":          "海豹小子",
				"original_title": "Way of the Warrior Kid",
				"year":           "2026",
				"intro":          "豆瓣中文简介：海豹突击队舅舅指导外甥成长。",
				"cover_url":      "https://img2.doubanio.com/view/photo/m_ratio_poster/public/p2936986471.jpg",
				"genres":         []string{"喜剧", "动作"},
				"durations":      []string{"106分钟"},
				"countries":      []string{"美国"},
				"languages":      []string{"英语"},
				"pubdate":        []string{"2026-11-25(美国网络)"},
				"rating":         map[string]any{"value": 6.7, "count": 794},
				"directors":      []map[string]any{{"id": "101", "name": "约瑟夫·麦克金提·尼彻"}},
				"actors":         []map[string]any{{"id": "201", "name": "克里斯·帕拉特"}, {"id": "202", "name": "裘德·希尔"}},
			})
		case r.URL.Path == "/movie/recommend":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "movie_comedy", "type": "chart", "title": "高分喜剧榜"},
					{
						"id":            "37154591",
						"type":          "movie",
						"title":         "泥面人",
						"year":          "2026",
						"card_subtitle": "2026 / 美国 / 科幻 惊悚 恐怖 / 导演 / 主演",
						"rating":        map[string]any{"value": 7.4, "count": 1200},
						"pic":           map[string]any{"large": "https://img2.doubanio.com/p1.jpg"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer doubanSrv.Close()

	// 2. 模拟 TMDB（返回《海豹小子》匹配与详情）
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search/movie"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"id":             1234567,
						"title":          "海豹小子",
						"original_title": "Way of the Warrior Kid",
						"release_date":   "2026-11-25",
						"poster_path":    "/tmdb_poster.jpg",
						"backdrop_path":  "/tmdb_backdrop.jpg",
						"vote_count":     50,
						"genre_ids":      []int{35, 28},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/movie/1234567"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             1234567,
				"title":          "海豹小子",
				"original_title": "Way of the Warrior Kid",
				"release_date":   "2026-11-25",
				"poster_path":    "/tmdb_poster.jpg",
				"backdrop_path":  "/tmdb_backdrop.jpg",
				"runtime":        106,
				"vote_average":   0.0,
				"genres":         []map[string]any{{"id": 35, "name": "喜剧"}, {"id": 28, "name": "动作"}},
				"credits": map[string]any{
					"cast": []map[string]any{
						{"id": 73457, "name": "克里斯·帕拉特", "character": "Jake", "profile_path": "/pratt.jpg"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	doubanCli := NewDoubanClient(DoubanConfig{RexxarBaseURL: doubanSrv.URL, HTTPClient: doubanSrv.Client()})
	tmdbCli := NewTMDBClient(TMDBConfig{
		APIKeyOrToken: "0123456789abcdef0123456789abcdef",
		BaseURL:       tmdbSrv.URL + "/3",
		ImageBaseURL:  "https://image.tmdb.org/t/p/w500",
		BackdropBaseURL: "https://image.tmdb.org/t/p/original",
		HTTPClient:    tmdbSrv.Client(),
	})
	agg := NewAggregator(AggregatorConfig{TMDB: tmdbCli, Douban: doubanCli})

	// 场景 A：只传 DoubanID 时，自动跨源联动 TMDB 补齐高清海报/剧照/TMDBID，同时保留豆瓣 ID、中文简介与豆瓣评分
	res, err := agg.Scrape(ctx, ScrapeQuery{DoubanID: "36877090", MediaType: domain.MediaTypeMovie})
	if err != nil || res == nil || res.Media == nil {
		t.Fatalf("豆瓣详情跨源刮削失败: err=%v res=%+v", err, res)
	}
	m := res.Media
	if m.DoubanID != "36877090" || m.TMDBID != 1234567 {
		t.Fatalf("应同时保留 douban_id 并补齐 tmdb_id: douban=%q tmdb=%d", m.DoubanID, m.TMDBID)
	}
	if !strings.Contains(m.BackdropPath, "/tmdb_backdrop.jpg") {
		t.Fatalf("应从 TMDB 补齐高清横幅背景图，实际=%q", m.BackdropPath)
	}
	if m.VoteAverage != 6.7 {
		t.Fatalf("TMDB 尚未出分时应回退保留豆瓣评分 6.7，实际=%v", m.VoteAverage)
	}
	if !strings.Contains(m.Overview, "豆瓣中文简介") {
		t.Fatalf("TMDB 无中文简介时应保留豆瓣简介，实际=%q", m.Overview)
	}

	// 场景 B：豆瓣独立详情在无 TMDB 时仍须提取 actors / directors / runtime
	aggDoubanOnly := NewAggregator(AggregatorConfig{Douban: doubanCli})
	resOnly, err := aggDoubanOnly.Scrape(ctx, ScrapeQuery{DoubanID: "36877090", MediaType: domain.MediaTypeMovie})
	if err != nil || resOnly == nil || resOnly.Media == nil {
		t.Fatalf("纯豆瓣详情抓取失败: %v", err)
	}
	if resOnly.Media.Runtime != 106 {
		t.Fatalf("豆瓣详情应解析 durations=106分钟，实际 runtime=%d", resOnly.Media.Runtime)
	}
	if _, ok := resOnly.Media.Extra["actors"]; !ok {
		t.Fatalf("纯豆瓣详情应包含解析后的 actors")
	}

	// 场景 C：豆瓣 Discover 应过滤 chart 推广卡、解析中文流派，且 JSON 序列化绝不透出内部英文 category
	items, err := agg.Discover(ctx, DiscoverRequest{
		Sources:   []string{SourceDouban},
		Category:  "discover",
		MediaType: domain.MediaTypeMovie,
		Tags:      "科幻",
		SortBy:    "T",
		Page:      1,
	})
	if err != nil || len(items) != 1 {
		t.Fatalf("豆瓣 Discover 应过滤 chart 仅返回 1 条有效电影，实际 len=%d err=%v", len(items), err)
	}
	if len(items[0].Genres) < 2 || items[0].Genres[0] != "科幻" {
		t.Fatalf("应从 card_subtitle 解析中文流派，实际=%v", items[0].Genres)
	}
	rawJSON, _ := json.Marshal(items[0])
	if strings.Contains(string(rawJSON), `"category"`) || strings.Contains(string(rawJSON), "movie_hot") || strings.Contains(string(rawJSON), `"discover"`) {
		t.Fatalf("DiscoverItem JSON 不得暴露内部英文 category: %s", string(rawJSON))
	}
}
