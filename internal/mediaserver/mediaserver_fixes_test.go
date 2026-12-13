package mediaserver

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// TestEmbyJellyfinFetchImageAndStandardAuthHeader 验证 P1-3 与 P2-6：
// 1. Jellyfin FetchImage 不带 /emby 前缀且同时发送 X-Emby-Token 与标准 Authorization: MediaBrowser 头；
// 2. Host 尾缀已含 /emby/ 的 Emby 客户端 FetchImage 不会拼出 /emby/emby；
// 3. AuthenticateUser 同时携带 Authorization 与 X-Emby-Authorization。
func TestEmbyJellyfinFetchImageAndStandardAuthHeader(t *testing.T) {
	var jfSeenPath, jfSeenAuth, jfSeenToken, jfAuthByNameAuth string
	jfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/abc123/Images/Primary":
			jfSeenPath = r.URL.Path
			jfSeenAuth = r.Header.Get("Authorization")
			jfSeenToken = r.Header.Get("X-Emby-Token")
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("fake-webp-bytes"))
		case "/Users/AuthenticateByName":
			jfAuthByNameAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessToken": "jf_access_tok",
				"User":        map[string]any{"Id": "u1", "Name": "alice"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer jfSrv.Close()

	jfCli := NewJellyfinClient(ServerConfig{
		Name:    "jf-main",
		Host:    jfSrv.URL,
		APIKey:  "jf_secret_key",
		Enabled: true,
	})
	body, ct, code, err := jfCli.FetchImage(context.Background(), "abc123", "Primary", 400)
	if err != nil || code != http.StatusOK || ct != "image/webp" || string(body) != "fake-webp-bytes" {
		t.Fatalf("Jellyfin FetchImage 异常: err=%v code=%d ct=%q body=%q", err, code, ct, string(body))
	}
	if jfSeenPath != "/Items/abc123/Images/Primary" {
		t.Fatalf("Jellyfin FetchImage 路径不应带 /emby: %q", jfSeenPath)
	}
	if jfSeenToken != "jf_secret_key" || !strings.HasPrefix(jfSeenAuth, "MediaBrowser ") || !strings.Contains(jfSeenAuth, `Token="jf_secret_key"`) {
		t.Fatalf("Jellyfin 请求应同时携带 X-Emby-Token 与标准 Authorization: MediaBrowser 头，got token=%q auth=%q", jfSeenToken, jfSeenAuth)
	}
	if _, _, _, err := jfCli.AuthenticateUser(context.Background(), "alice", "pw"); err != nil {
		t.Fatalf("Jellyfin AuthenticateUser 失败: %v", err)
	}
	if !strings.HasPrefix(jfAuthByNameAuth, "MediaBrowser ") {
		t.Fatalf("AuthenticateUser 应同步发送标准 Authorization 头，实际=%q", jfAuthByNameAuth)
	}

	// Emby Host 带 /emby/ 尾缀 -> 不可拼出 /emby/emby/
	var embySeenPath string
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embySeenPath = r.URL.Path
		if r.URL.Path == "/emby/Items/99/Images/Backdrop" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("fake-jpg"))
			return
		}
		http.NotFound(w, r)
	}))
	defer embySrv.Close()

	embyCli := NewEmbyClient(ServerConfig{
		Name:    "emby-suffix",
		Host:    embySrv.URL + "/emby/",
		APIKey:  "emby_k",
		Enabled: true,
	})
	body, ct, code, err = embyCli.FetchImage(context.Background(), "99", "Backdrop", 600)
	if err != nil || code != http.StatusOK || ct != "image/jpeg" || string(body) != "fake-jpg" {
		t.Fatalf("带 /emby 后缀 Emby FetchImage 失败: err=%v code=%d seenPath=%q", err, code, embySeenPath)
	}
	if strings.Contains(embySeenPath, "/emby/emby") {
		t.Fatalf("Emby FetchImage 出现重复前缀: %q", embySeenPath)
	}
	// 路径穿越应被拒绝
	if _, _, _, err := embyCli.FetchImage(context.Background(), "../secret", "Primary", 400); err == nil {
		t.Fatalf("非法 itemID 应被 SanitizeItemID 拦截")
	}
}

// TestGetLibrariesVirtualFoldersCompat 验证 P1-4：
// Jellyfin 直接查 /Library/VirtualFolders 顶层数组；Emby 4.7 在 /Query 404 时降级查 /Library/VirtualFolders。
func TestGetLibrariesVirtualFoldersCompat(t *testing.T) {
	// 1. Jellyfin 10.8~10.10：绝不请求 /Library/VirtualFolders/Query，直接按顶层数组解析 Locations 与 PathInfos
	var jfHitQuery bool
	jfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "u1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}}})
		case "/Users/u1/Views":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{{"Id": "lib_mv", "Name": "电影", "CollectionType": "movies"}},
			})
		case "/Library/VirtualFolders/Query":
			jfHitQuery = true
			http.NotFound(w, r)
		case "/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"ItemId":    "lib_mv",
					"Name":      "电影",
					"Locations": []string{"/jellyfin/movies"},
					"LibraryOptions": map[string]any{
						"PathInfos": []map[string]any{
							{"Path": "/jellyfin/movies"},
							{"Path": "/jellyfin/movies_4k"},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer jfSrv.Close()

	jfCli := NewJellyfinClient(ServerConfig{Name: "jf", Host: jfSrv.URL, APIKey: "k", Enabled: true})
	jfLibs, err := jfCli.GetLibraries(context.Background())
	if err != nil {
		t.Fatalf("Jellyfin GetLibraries 失败: %v", err)
	}
	if jfHitQuery {
		t.Fatalf("Jellyfin 不应请求 /Library/VirtualFolders/Query")
	}
	wantJFPaths := []string{"/jellyfin/movies", "/jellyfin/movies_4k"}
	if len(jfLibs) != 1 || !reflect.DeepEqual(jfLibs[0].Paths, wantJFPaths) {
		t.Fatalf("Jellyfin GetLibraries 物理路径不匹配: got=%+v want=%v", jfLibs, wantJFPaths)
	}

	// 2. Emby 4.7：/Library/VirtualFolders/Query 返回 404 时自动降级 /Library/VirtualFolders
	var embyFallbackHit bool
	emby47Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "u1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}}})
		case "/emby/Users/u1/Views":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{{"Id": "lib_tv", "Name": "剧集", "CollectionType": "tvshows"}},
			})
		case "/emby/Library/VirtualFolders/Query":
			http.NotFound(w, r)
		case "/emby/Library/VirtualFolders":
			embyFallbackHit = true
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"ItemId":    "lib_tv",
					"Name":      "剧集",
					"Locations": []string{"/emby47/tv"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer emby47Srv.Close()

	emby47Cli := NewEmbyClient(ServerConfig{Name: "emby47", Host: emby47Srv.URL, APIKey: "k", Enabled: true})
	embyLibs, err := emby47Cli.GetLibraries(context.Background())
	if err != nil {
		t.Fatalf("Emby 4.7 GetLibraries 失败: %v", err)
	}
	if !embyFallbackHit {
		t.Fatalf("Emby 4.7 遇 404 应降级请求 /emby/Library/VirtualFolders")
	}
	if len(embyLibs) != 1 || !reflect.DeepEqual(embyLibs[0].Paths, []string{"/emby47/tv"}) {
		t.Fatalf("Emby 4.7 降级解析路径失败: %+v", embyLibs)
	}
}

// TestSyncLibrariesWildcardAllAndPathMappings 验证 P1-5 与 P1-6：
// 1. sync_libraries 包含 ["all"] 或 ["*"] 时视作同步全部库；
// 2. Manager.ScheduleRefresh 按实例 PathMappings 执行最长前缀映射后再下发给 Emby 与 Plex。
func TestSyncLibrariesWildcardAllAndPathMappings(t *testing.T) {
	// 1. Emby/Jellyfin sync_libraries: ["all"]
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "u1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}}})
		case "/emby/Users/u1/Views":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "lib1", "Name": "Movies", "CollectionType": "movies"},
					{"Id": "lib2", "Name": "Anime", "CollectionType": "tvshows"},
				},
			})
		case "/emby/Library/VirtualFolders/Query":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
		case "/emby/Users/u1/Items":
			pid := r.URL.Query().Get("ParentId")
			if pid == "lib1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"TotalRecordCount": 1,
					"Items": []map[string]any{
						{"Id": "m1", "ParentId": "lib1", "Type": "Movie", "Name": "Dune", "ProviderIds": map[string]string{"TMDB": "438631", "IMDB": "tt1160419"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"TotalRecordCount": 1,
				"Items": []map[string]any{
					{"Id": "s1", "ParentId": "lib2", "Type": "Series", "Name": "Frieren", "ProviderIds": map[string]string{"tmdb": "209867", "tvdb": "424536"}},
				},
			})
		case "/emby/Shows/s1/Episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{{"ParentIndexNumber": 1, "IndexNumber": 1, "LocationType": "FileSystem"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embySrv.Close()

	embyCli := NewEmbyClient(ServerConfig{
		Name:          "emby-all",
		Host:          embySrv.URL,
		APIKey:        "k",
		SyncLibraries: []string{"ALL"},
		Enabled:       true,
	})
	items, err := embyCli.ListAllMediaItemsWithSeasons(context.Background())
	if err != nil {
		t.Fatalf("ListAllMediaItemsWithSeasons 失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("sync_libraries=[\"ALL\"] 应同步全部 2 个库条目，实际=%d (%+v)", len(items), items)
	}
	// 同时顺带校验 P1-8 ProviderIds 大小写不敏感解析（TMDB/IMDB/tmdb/tvdb）
	byID := map[string]MediaItem{}
	for _, it := range items {
		byID[it.ItemID] = it
	}
	if byID["m1"].TMDBID != 438631 || byID["m1"].IMDBID != "tt1160419" {
		t.Fatalf("大写 TMDB/IMDB ProviderIds 解析失败: %+v", byID["m1"])
	}
	if byID["s1"].TMDBID != 209867 || byID["s1"].TVDBID != "424536" {
		t.Fatalf("小写 tmdb/tvdb ProviderIds 解析失败: %+v", byID["s1"])
	}

	// 2. Plex allowedSyncSections 兼容 ["all"] / ["*"]
	plexCli := NewPlexClient(ServerConfig{
		Name:          "plex-all",
		Host:          "http://127.0.0.1:32400",
		APIKey:        "k",
		SyncLibraries: []string{"all"},
	})
	allSecs := []PlexSection{
		{Key: "1", Title: "电影", Type: "movie"},
		{Key: "2", Title: "番剧", Type: "show"},
	}
	if got := plexCli.allowedSyncSections(allSecs); len(got) != 2 {
		t.Fatalf("Plex sync_libraries=[\"all\"] 应返回全部 sections，实际=%+v", got)
	}
	plexCli.cfg.SyncLibraries = []string{"*"}
	if got := plexCli.allowedSyncSections(allSecs); len(got) != 2 {
		t.Fatalf("Plex sync_libraries=[\"*\"] 应返回全部 sections，实际=%+v", got)
	}

	// 3. Manager.ScheduleRefresh 最长前缀 PathMappings（同时测试 Emby 防抖与 Plex 精准刷新）
	var (
		mu          sync.Mutex
		embyPaths   []string
		plexRefresh []string
	)
	embyRefreshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/emby/Library/Media/Updated" {
			var payload struct {
				Updates []struct {
					Path string `json:"Path"`
				} `json:"Updates"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			for _, u := range payload.Updates {
				embyPaths = append(embyPaths, u.Path)
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer embyRefreshSrv.Close()

	plexRefreshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/library/sections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Directory": []map[string]any{
						{"key": "10", "title": "Movies 4K", "type": "movie", "Location": []map[string]string{{"path": "/plex_media/4k"}}},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/library/sections/10/refresh"):
			mu.Lock()
			plexRefresh = append(plexRefresh, r.URL.Query().Get("path"))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer plexRefreshSrv.Close()

	mgr := NewManager(30*time.Millisecond, nil)
	defer mgr.Close(context.Background())

	_, _ = mgr.Register(ServerConfig{
		Name:    "emby-map",
		Type:    ServerTypeEmby,
		Host:    embyRefreshSrv.URL,
		APIKey:  "k",
		Enabled: true,
		PathMappings: []PathMapping{
			{LocalPrefix: "/mp/strm", RemotePrefix: "/emby_media"},
			{LocalPrefix: "/mp/strm/4k", RemotePrefix: "/emby_media_4k"},
		},
	})
	_, _ = mgr.Register(ServerConfig{
		Name:    "plex-map",
		Type:    ServerTypePlex,
		Host:    plexRefreshSrv.URL,
		APIKey:  "k",
		Enabled: true,
		PathMappings: []PathMapping{
			{LocalPrefix: "/mp/strm/4k", RemotePrefix: "/plex_media/4k"},
		},
	})

	if err := mgr.ScheduleRefresh(context.Background(), "", "/mp/strm/4k/Dune/Dune.strm", domain.MediaTypeMovie); err != nil {
		t.Fatalf("ScheduleRefresh 失败: %v", err)
	}
	if err := mgr.FlushRefreshes(context.Background()); err != nil {
		t.Fatalf("FlushRefreshes 失败: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(embyPaths, []string{"/emby_media_4k/Dune/Dune.strm"}) {
		t.Fatalf("Emby 最长前缀映射异常: got=%v", embyPaths)
	}
	if !reflect.DeepEqual(plexRefresh, []string{"/plex_media/4k/Dune"}) {
		t.Fatalf("Plex 映射后局部刷新路径异常: got=%v", plexRefresh)
	}
}

// TestWebhookJellyfinPlexMultipartAndVirtualDelete 验证 P1-8、P1-9、P2-3、P2-4、P3-1：
// 1. Jellyfin ItemDeleted 提取路径与 SeriesName/SeasonNumber/EpisodeNumber；
// 2. Emby 4.8 文件型 multipart data part 正确解析；
// 3. Plex multipart 包含 >2.5MB thumb 大二进制 part 仍可流式解析 payload，且补齐 Server/Account/Player/ItemType/TMDBID；
// 4. Emby 4.8+ 原生 JSON Item.LocationType=Virtual / IsVirtualItem=true 在 SkipVirtual=true 时自动过滤。
func TestWebhookJellyfinPlexMultipartAndVirtualDelete(t *testing.T) {
	// 1. Jellyfin ItemDeleted Webhook
	jfBody := `{
		"NotificationType": "ItemDeleted",
		"ServerName": "MyJellyfin",
		"ItemId": "jf_ep_1",
		"Name": "Pilot",
		"SeriesName": "Breaking Bad",
		"ItemType": "Episode",
		"SeasonNumber": 1,
		"EpisodeNumber": 1,
		"FilePath": "/media/tv/Breaking Bad/S01E01.strm",
		"Provider_Tmdb": "1396"
	}`
	jfReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(jfBody))
	jfReq.Header.Set("Content-Type", "application/json")
	jfEv, err := ParseHTTPWebhook(jfReq)
	if err != nil || jfEv == nil {
		t.Fatalf("Jellyfin Webhook 解析失败: err=%v ev=%+v", err, jfEv)
	}
	if jfEv.ItemPath != "/media/tv/Breaking Bad/S01E01.strm" ||
		jfEv.SeasonID != "1" || jfEv.EpisodeID != "1" ||
		jfEv.TMDBID != "1396" || jfEv.ItemType != "TV" ||
		!strings.Contains(jfEv.ItemName, "Breaking Bad") {
		t.Fatalf("Jellyfin ItemDeleted 字段提取不完整: %+v", jfEv)
	}

	// 2. Emby 4.8 文件型 multipart data part（带 filename="data.json"）+ 小写 tmdb ProviderIds
	var embyMP bytes.Buffer
	mw := multipart.NewWriter(&embyMP)
	hdr := make(textproto.MIMEHeader)
	hdr.Set("Content-Disposition", `form-data; name="data"; filename="data.json"`)
	hdr.Set("Content-Type", "application/json")
	part, err := mw.CreatePart(hdr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte(`{
		"Event": "library.deleted",
		"Server": {"Name": "Emby48"},
		"Item": {
			"Id": "e48_1",
			"Name": "Dune",
			"Type": "Movie",
			"Path": "/strm/Movies/Dune.strm",
			"ProviderIds": {"tmdb": "438631"}
		}
	}`))
	_ = mw.Close()

	embyReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", &embyMP)
	embyReq.Header.Set("Content-Type", mw.FormDataContentType())
	embyEv, err := ParseHTTPWebhook(embyReq)
	if err != nil || embyEv == nil {
		t.Fatalf("Emby 4.8 文件型 multipart data 解析失败: err=%v ev=%+v", err, embyEv)
	}
	if embyEv.ItemID != "e48_1" || embyEv.TMDBID != "438631" || embyEv.ServerName != "Emby48" {
		t.Fatalf("Emby 4.8 multipart 解析结果异常: %+v", embyEv)
	}

	// 3. Plex multipart 包含 >2.5MB thumb 图片 part（位于 payload 之前）+ 完整元数据补齐
	var plexMP bytes.Buffer
	pmw := multipart.NewWriter(&plexMP)
	thumbPart, err := pmw.CreateFormFile("thumb", "thumb.jpg")
	if err != nil {
		t.Fatal(err)
	}
	// 写入 2.5MB 二进制缩略图（超过原先 2MB 整包上限）
	bigThumb := bytes.Repeat([]byte{0xFF, 0xD8, 0xAA, 0x55}, (2560*1024)/4)
	_, _ = thumbPart.Write(bigThumb)
	_ = pmw.WriteField("payload", `{
		"event": "media.play",
		"Server": {"title": "HomePlex"},
		"Account": {"title": "Nest"},
		"Player": {"title": "Apple TV 4K", "publicAddress": "203.0.113.9"},
		"Metadata": {
			"ratingKey": "5566",
			"type": "episode",
			"title": "The End of the Journey",
			"grandparentTitle": "Frieren",
			"parentIndex": 1,
			"index": 1,
			"Guid": [
				{"id": "imdb://tt1234567"},
				{"id": "tmdb://209867"}
			]
		}
	}`)
	_ = pmw.Close()

	plexReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", &plexMP)
	plexReq.Header.Set("Content-Type", pmw.FormDataContentType())
	plexEv, err := ParseHTTPWebhook(plexReq)
	if err != nil || plexEv == nil {
		t.Fatalf("Plex >2MB thumb multipart Webhook 应解析成功，实际 err=%v ev=%+v", err, plexEv)
	}
	if plexEv.ServerName != "HomePlex" ||
		plexEv.UserName != "Nest" ||
		plexEv.DeviceName != "Apple TV 4K" ||
		plexEv.Client != "Apple TV 4K" ||
		plexEv.ItemType != "TV" ||
		plexEv.TMDBID != "209867" ||
		plexEv.SeasonID != "1" ||
		plexEv.EpisodeID != "1" {
		t.Fatalf("Plex Webhook 元数据字段补全不完整: %+v", plexEv)
	}

	// 4. Emby 4.8+ 原生 JSON 删片过滤虚拟条目（LocationType=Virtual / IsVirtualItem=true）
	store := NewMemoryDeleteConfirmStore()
	proc := &WebhookProcessor{
		ConfirmStore: store,
	}
	proc.SetSyncDeletePolicy(SyncDeletePolicy{
		Enabled:     true,
		Mode:        SyncDeleteModeConfirm,
		SkipVirtual: true,
	})

	for _, rawJSON := range []string{
		`{"Event":"library.deleted","Item":{"Id":"v1","Name":"Missing Ep","Type":"Episode","LocationType":"Virtual"}}`,
		`{"Event":"library.deleted","Item":{"Id":"v2","Name":"Virtual Ep","Type":"Episode","IsVirtualItem":true}}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(rawJSON))
		req.Header.Set("Content-Type", "application/json")
		ev, err := ParseHTTPWebhook(req)
		if err != nil || ev == nil {
			t.Fatalf("解析虚拟条目 Webhook 失败: err=%v", err)
		}
		rec, err := proc.HandleWebhook(context.Background(), ev)
		if err != nil || rec != nil {
			t.Fatalf("虚拟条目删片事件应被 SkipVirtual 忽略，实际 err=%v rec=%+v", err, rec)
		}
	}
	if pending, _ := store.ListPending(context.Background()); len(pending) != 0 {
		t.Fatalf("不应为虚拟条目创建待确认记录: %+v", pending)
	}
}
