package mediaserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestPlexFindMediaPresenceAndSyncAndEmbySuffixDedup(t *testing.T) {
	// 1. 模拟 Plex 服务端（sections + includeGuids + allLeaves）
	plexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "plex-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/library/sections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Directory": []map[string]any{
						{"key": "1", "title": "电影", "type": "movie"},
						{"key": "2", "title": "国漫", "type": "show"},
					},
				},
			})
		case r.URL.Path == "/library/sections/2/all":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"totalSize": 1,
					"size":      1,
					"Metadata": []map[string]any{
						{
							"ratingKey":     "888",
							"type":          "show",
							"title":         "凡人修仙传",
							"originalTitle": "A Mortal's Journey",
							"year":          2020,
							"Guid": []map[string]any{
								{"id": "tmdb://106449"},
								{"id": "imdb://tt12748084"},
							},
						},
					},
				},
			})
		case r.URL.Path == "/library/sections/1/all":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{"totalSize": 0, "size": 0, "Metadata": []any{}},
			})
		case r.URL.Path == "/library/metadata/888/allLeaves":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{
						{"type": "episode", "parentIndex": 1, "index": 1},
						{"type": "episode", "parentIndex": 1, "index": 18},
						{"type": "episode", "parentIndex": 1, "index": 211},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer plexSrv.Close()

	mgr := NewManager(time.Second, nil)
	if _, err := mgr.Register(ServerConfig{
		Name:    "PlexMain",
		Type:    ServerTypePlex,
		Host:    plexSrv.URL,
		APIKey:  "plex-secret",
		Enabled: true,
	}); err != nil {
		t.Fatalf("注册 Plex 失败: %v", err)
	}

	pres := mgr.FindMediaPresence(context.Background(), domain.MediaTypeTV, 106449, "", "凡人修仙传", "2020")
	if !pres.QueriedAny {
		t.Fatalf("Manager.FindMediaPresence 未能查询 Plex 实例")
	}
	wantEps := []int{1, 18, 211}
	if !reflect.DeepEqual(pres.SeasonEpisodes[1], wantEps) {
		t.Fatalf("Plex 实时剧集查重季集不匹配: got %v, want %v", pres.SeasonEpisodes[1], wantEps)
	}

	// 全库同步拉取验证
	cli, _ := mgr.GetClient("PlexMain")
	syncer, ok := cli.(MediaLibrarySyncer)
	if !ok {
		t.Fatalf("PlexClient 必须实现 MediaLibrarySyncer")
	}
	items, err := syncer.ListAllMediaItemsWithSeasons(context.Background())
	if err != nil {
		t.Fatalf("Plex ListAllMediaItemsWithSeasons 失败: %v", err)
	}
	if len(items) != 1 || items[0].TMDBID != 106449 || !reflect.DeepEqual(items[0].SeasonInfo[1], wantEps) {
		t.Fatalf("Plex 全库同步条目不符: %+v", items)
	}

	// 2. 验证 Emby Host 末尾已带 `/emby` 时自动去重，不拼 `/emby/emby/...`
	var seenPath string
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		if r.URL.Path == "/emby/Users" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()

	ec := NewEmbyClient(ServerConfig{
		Name:    "EmbyDupPrefix",
		Host:    embySrv.URL + "/emby/",
		APIKey:  "k",
		Enabled: true,
	})
	if err := ec.TestConnection(context.Background()); err != nil {
		t.Fatalf("带 /emby 尾缀的 Emby Host 应自动去重并连通成功，实际 err=%v (seenPath=%q)", err, seenPath)
	}
	if strings.Contains(seenPath, "/emby/emby") {
		t.Fatalf("出现了重复的 /emby/emby 路径: %q", seenPath)
	}
}
