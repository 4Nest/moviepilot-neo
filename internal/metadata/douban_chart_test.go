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

func TestDoubanGetChartCollectionsMapping(t *testing.T) {
	var hitPaths []string
	var hitReferers []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPaths = append(hitPaths, r.URL.Path)
		hitReferers = append(hitReferers, r.Header.Get("Referer"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"subject_collection_items": []map[string]any{
				{
					"id":            "36888888",
					"title":         "测试番剧",
					"type":          "tv",
					"year":          "2026",
					"card_subtitle": "2026 / 日本 / 科幻 奇幻 / 监督",
					"rating":        map[string]any{"value": 8.9, "count": 12000},
				},
			},
		})
	}))
	defer srv.Close()

	cli := NewDoubanClient(DoubanConfig{
		RexxarBaseURL: srv.URL + "/rexxar/api/v2",
		WebBaseURL:    srv.URL,
		HTTPClient:    srv.Client(),
	})

	cases := []struct {
		chart      string
		wantSuffix string
		wantAnime  bool
	}{
		{"tv_animation", "/rexxar/api/v2/subject_collection/tv_animation/items", true},
		{"tv_chinese_best_weekly", "/rexxar/api/v2/subject_collection/tv_chinese_best_weekly/items", false},
		{"tv_global_best_weekly", "/rexxar/api/v2/subject_collection/tv_global_best_weekly/items", false},
		{"movie_showing", "/rexxar/api/v2/subject_collection/movie_showing/items", false},
		{"movie_top250", "/rexxar/api/v2/subject_collection/movie_top250/items", false},
	}

	for i, tc := range cases {
		items, err := cli.GetChart(context.Background(), tc.chart, 0, 10)
		if err != nil {
			t.Fatalf("chart %s failed: %v", tc.chart, err)
		}
		if len(items) != 1 {
			t.Fatalf("chart %s expected 1 item, got %d", tc.chart, len(items))
		}
		if hitPaths[i] != tc.wantSuffix {
			t.Fatalf("chart %s path = %q, want %q", tc.chart, hitPaths[i], tc.wantSuffix)
		}
		if !strings.Contains(hitReferers[i], "m.douban.com") {
			t.Fatalf("chart %s expected mobile referer, got %q", tc.chart, hitReferers[i])
		}
		if tc.wantAnime {
			found := false
			for _, g := range items[0].Genres {
				if g == "动画" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("tv_animation expected genre 动画, got %v", items[0].Genres)
			}
		}
	}

	// 验证 Aggregator.Recommend 对 latest 与 tv_animation 分发准确
	agg := NewAggregator(AggregatorConfig{Douban: cli})
	items, err := agg.Recommend(context.Background(), DiscoverRequest{
		Sources:   []string{SourceDouban},
		MediaType: domain.MediaTypeTV,
		Category:  "tv_animation",
		Page:      1,
		Limit:     10,
	})
	if err != nil || len(items) == 0 {
		t.Fatalf("aggregator tv_animation failed: %v, len=%d", err, len(items))
	}
	if got := hitPaths[len(hitPaths)-1]; got != "/rexxar/api/v2/subject_collection/tv_animation/items" {
		t.Fatalf("aggregator tv_animation hit %q", got)
	}
}
