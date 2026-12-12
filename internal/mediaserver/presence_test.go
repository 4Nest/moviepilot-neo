package mediaserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestEmbyFindMediaPresenceAndSkipVirtualEpisodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/emby/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "u1", "Name": "admin"}})
		case "/emby/Users/u1/Items":
			if r.URL.Query().Get("IncludeItemTypes") == "Movie" && r.URL.Query().Get("AnyProviderIdEquals") == "tmdb.157336" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []map[string]any{
						{
							"Id":             "m1",
							"ParentId":       "lib_mv",
							"Type":           "Movie",
							"Name":           "星际穿越",
							"ProductionYear": 2014,
							"ProviderIds":    map[string]string{"Tmdb": "157336", "Imdb": "tt0816692"},
						},
					},
				})
				return
			}
			if r.URL.Query().Get("IncludeItemTypes") == "Series" && r.URL.Query().Get("AnyProviderIdEquals") == "tmdb.101172" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items": []map[string]any{
						{
							"Id":             "tv1",
							"ParentId":       "lib_tv",
							"Type":           "Series",
							"Name":           "吞噬星空",
							"ProductionYear": 2020,
							"ProviderIds":    map[string]string{"Tmdb": "101172"},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
		case "/emby/Shows/tv1/Episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"ParentIndexNumber": 1, "IndexNumber": 1, "LocationType": "FileSystem"},
					{"ParentIndexNumber": 1, "IndexNumber": 2, "IndexNumberEnd": 3, "LocationType": "FileSystem"},
					// Virtual 缺失占位集绝不可误判为已入库
					{"ParentIndexNumber": 1, "IndexNumber": 4, "LocationType": "Virtual"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager(DefaultRefreshDebounce, nil)
	_, err := mgr.Register(ServerConfig{Name: "Emby", Type: ServerTypeEmby, Host: srv.URL, APIKey: "k", Enabled: true})
	if err != nil {
		t.Fatalf("注册 Emby 失败: %v", err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	ctx := context.Background()
	mvPres := mgr.FindMediaPresence(ctx, domain.MediaTypeMovie, 157336, "", "星际穿越", "2014")
	if !mvPres.QueriedAny || !mvPres.MovieExists {
		t.Fatalf("期望实时探测到电影已存在: %+v", mvPres)
	}

	tvPres := mgr.FindMediaPresence(ctx, domain.MediaTypeTV, 101172, "", "吞噬星空", "2020")
	if !tvPres.QueriedAny {
		t.Fatalf("期望 QueriedAny=true")
	}
	wantEps := []int{1, 2, 3}
	if !reflect.DeepEqual(tvPres.SeasonEpisodes[1], wantEps) {
		t.Fatalf("期望剧集 S01 仅包含真实入库集 %v（跳过 Virtual 第 4 集），实际=%v", wantEps, tvPres.SeasonEpisodes[1])
	}
}
