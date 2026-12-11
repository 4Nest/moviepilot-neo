package mediaserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type mockNotifier struct {
	mu   sync.Mutex
	sent []domain.NotificationMessage
}

func (n *mockNotifier) Send(_ context.Context, msg domain.NotificationMessage) (string, error) {
	n.mu.Lock()
	n.sent = append(n.sent, msg)
	n.mu.Unlock()
	return "tg_msg_42", nil
}
func (n *mockNotifier) Edit(_ context.Context, _ domain.NotificationMessage) error { return nil }

type mockStrmStore struct {
	byPath map[string]*domain.StrmRecord
}

func (s *mockStrmStore) GetStrmByPath(_ context.Context, p string) (*domain.StrmRecord, error) {
	return s.byPath[p], nil
}
func (s *mockStrmStore) GetStrmByRelPath(_ context.Context, _ string) (*domain.StrmRecord, error) {
	return nil, nil
}
func (s *mockStrmStore) GetStrmByPickCode(_ context.Context, _, _ string) (*domain.StrmRecord, error) {
	return nil, nil
}
func (s *mockStrmStore) GetStrmByTransferID(_ context.Context, _ int64) (*domain.StrmRecord, error) {
	return nil, nil
}
func (s *mockStrmStore) UpsertStrmRecord(_ context.Context, _ *domain.StrmRecord) error { return nil }
func (s *mockStrmStore) DeleteStrmByPath(_ context.Context, _ string) error             { return nil }
func (s *mockStrmStore) RecordStrmPlayOutcome(_ context.Context, _ string, _ bool) error {
	return nil
}
func (s *mockStrmStore) GetStrmMediaInfo(_ context.Context, _, _ string) (*domain.StrmMediaInfo, error) {
	return nil, nil
}
func (s *mockStrmStore) GetStrmMediaInfoByRelPath(_ context.Context, _ string) (*domain.StrmMediaInfo, error) {
	return nil, nil
}
func (s *mockStrmStore) UpsertStrmMediaInfo(_ context.Context, _ *domain.StrmMediaInfo) error {
	return nil
}

func TestEmbyClientDebounceBatchRefreshAndNextEpisodes(t *testing.T) {
	var refreshBatchesMu sync.Mutex
	var refreshBatches [][]string
	var refreshCalls atomic.Int32

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "emby_secret_key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/emby/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u_admin", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
			})
		case "/emby/Users/u_admin/Items/ep1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "ep1", "Name": "E01", "Type": "Episode", "SeriesId": "series1",
				"ParentIndexNumber": 1, "IndexNumber": 1, "Path": "/strm/TV/Show/S01E01.strm",
			})
		case "/emby/Shows/series1/Episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "ep1", "Name": "E01", "SeriesId": "series1", "ParentIndexNumber": 1, "IndexNumber": 1, "Path": "/strm/TV/Show/S01E01.strm"},
					{"Id": "ep2", "Name": "E02", "SeriesId": "series1", "ParentIndexNumber": 1, "IndexNumber": 2, "Path": "/strm/TV/Show/S01E02.strm"},
					{"Id": "ep3", "Name": "S02E01", "SeriesId": "series1", "ParentIndexNumber": 2, "IndexNumber": 1, "Path": "/strm/TV/Show/S02E01.strm"},
				},
			})
		case "/emby/Library/Media/Updated":
			refreshCalls.Add(1)
			var payload struct {
				Updates []struct {
					Path string `json:"Path"`
				} `json:"Updates"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			var paths []string
			for _, u := range payload.Updates {
				paths = append(paths, u.Path)
			}
			refreshBatchesMu.Lock()
			refreshBatches = append(refreshBatches, paths)
			refreshBatchesMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer embySrv.Close()

	mgr := NewManager(80*time.Millisecond, nil)
	defer mgr.Close(context.Background())

	if _, err := mgr.Register(ServerConfig{
		Name:    "emby-main",
		Type:    ServerTypeEmby,
		Host:    embySrv.URL,
		APIKey:  "emby_secret_key",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 验证 GetNextEpisodes 跨季返回后 2 集
	nextEps, err := mgr.GetNextEpisodes(context.Background(), "emby-main", "ep1", 2)
	if err != nil || len(nextEps) != 2 || nextEps[0].ItemID != "ep2" || nextEps[1].ItemID != "ep3" {
		t.Fatalf("GetNextEpisodes 跨季顺延错误: err=%v eps=%+v", err, nextEps)
	}

	// 2. 验证防抖窗口内多条路径合并为单次批量局部刷新（并折叠重复路径）
	_ = mgr.ScheduleRefresh(context.Background(), "emby-main", "/strm/TV/Show/S01E01.strm", domain.MediaTypeTV)
	_ = mgr.ScheduleRefresh(context.Background(), "emby-main", "/strm/TV/Show/S01E02.strm", domain.MediaTypeTV)
	_ = mgr.ScheduleRefresh(context.Background(), "emby-main", "/strm/TV/Show/S01E01.strm", domain.MediaTypeTV)

	time.Sleep(220 * time.Millisecond)
	if calls := refreshCalls.Load(); calls != 1 {
		t.Fatalf("防抖窗口内应只触发 1 次批量刷新，实际 %d 次", calls)
	}
	refreshBatchesMu.Lock()
	defer refreshBatchesMu.Unlock()
	if len(refreshBatches) != 1 || len(refreshBatches[0]) != 2 {
		t.Fatalf("批量合并去重异常: %+v", refreshBatches)
	}
}

func TestPlexLongestPrefixPartialRefresh(t *testing.T) {
	var refreshedEndpoints []string
	var mu sync.Mutex

	plexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "plex_tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/library/sections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Directory": []map[string]any{
						{"key": "1", "title": "Movies", "type": "movie", "Location": []map[string]string{{"path": "/media/movies"}}},
						{"key": "2", "title": "Movies 4K Nested", "type": "movie", "Location": []map[string]string{{"path": "/media/movies/4k"}}},
						{"key": "3", "title": "Movies 4K Sibling", "type": "movie", "Location": []map[string]string{{"path": "/media/movies_4k"}}},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/library/sections/") && strings.HasSuffix(r.URL.Path, "/refresh"):
			mu.Lock()
			refreshedEndpoints = append(refreshedEndpoints, r.URL.Path+"?"+r.URL.RawQuery)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer plexSrv.Close()

	mgr := NewManager(50*time.Millisecond, nil)
	defer mgr.Close(context.Background())
	if _, err := mgr.Register(ServerConfig{
		Name:    "plex-main",
		Type:    ServerTypePlex,
		Host:    plexSrv.URL,
		APIKey:  "plex_tok",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 测试 1：嵌套子库 /media/movies/4k/Dune/Dune.mkv 必须最长前缀匹配 Section 2（而不是 Section 1）
	if err := mgr.ScheduleRefresh(context.Background(), "plex-main", "/media/movies/4k/Dune (2024)/Dune (2024).mkv", domain.MediaTypeMovie); err != nil {
		t.Fatal(err)
	}
	// 测试 2：兄弟前缀 /media/movies_4k/Avatar/Avatar.mkv 必须匹配 Section 3（绝不被 /media/movies 误匹配）
	if err := mgr.ScheduleRefresh(context.Background(), "plex-main", "/media/movies_4k/Avatar/Avatar.mkv", domain.MediaTypeMovie); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(refreshedEndpoints) != 2 {
		t.Fatalf("期望 2 次精准局部刷新，实际 %v", refreshedEndpoints)
	}
	if !strings.HasPrefix(refreshedEndpoints[0], "/library/sections/2/refresh?path=%2Fmedia%2Fmovies%2F4k%2FDune") {
		t.Fatalf("嵌套目录未命中更深 Section 2: %s", refreshedEndpoints[0])
	}
	if !strings.HasPrefix(refreshedEndpoints[1], "/library/sections/3/refresh?path=%2Fmedia%2Fmovies_4k%2FAvatar") {
		t.Fatalf("兄弟前缀路径碰撞错误: %s", refreshedEndpoints[1])
	}
}

func TestEmbyWebhookDeleteConfirmPostJSONAndGetPlusAmp(t *testing.T) {
	store := NewMemoryDeleteConfirmStore()
	notifier := &mockNotifier{}
	strmPath := "/strm/Disney+/Fast & Furious HDR10+ (2024).strm"
	var executedCloudFlag bool
	var executedCount int

	proc := &WebhookProcessor{
		DeleteConfirmEnabled: true,
		ConfirmStore:         store,
		StrmStore: &mockStrmStore{
			byPath: map[string]*domain.StrmRecord{
				strmPath: {
					StrmPath:  strmPath,
					CloudPath: "/media/Disney+/Fast & Furious HDR10+ (2024).mkv",
				},
			},
		},
		Notifier: notifier,
		OnExecuteDelete: func(_ context.Context, _ *DeleteConfirmRecord, deleteCloud bool) error {
			executedCount++
			executedCloudFlag = deleteCloud
			return nil
		},
	}

	// 1. GET RawQuery 兼容未编码 '+' 与 '&'（Disney+ / HDR10+ / Fast & Furious）
	rawGET := "/api/v1/webhook?source=emby-main&Event=library.deleted&ItemId=998&ItemName=Fast%20&%20Furious%20HDR10+&ItemPath=/strm/Disney+/Fast%20&%20Furious%20HDR10+%20(2024).strm&token=secret_do_not_keep"
	getReq := httptest.NewRequest(http.MethodGet, rawGET, nil)
	evGet, err := ParseHTTPWebhook(getReq)
	if err != nil || evGet == nil {
		t.Fatalf("GET Webhook 解析失败: err=%v ev=%+v", err, evGet)
	}
	if evGet.ItemName != "Fast & Furious HDR10+" || evGet.ItemPath != strmPath {
		t.Fatalf("GET 未无损保留 + 与 &: name=%q path=%q", evGet.ItemName, evGet.ItemPath)
	}
	if _, leaked := evGet.Raw["token"]; leaked {
		t.Fatalf("Webhook Raw 不得保留鉴权 token 明文")
	}

	rec1, err := proc.HandleWebhook(context.Background(), evGet)
	if err != nil || rec1 == nil || rec1.Status != "pending" {
		t.Fatalf("删片二次确认入队失败: err=%v rec=%+v", err, rec1)
	}
	if rec1.CloudPath != "/media/Disney+/Fast & Furious HDR10+ (2024).mkv" {
		t.Fatalf("未反查关联 cloud_path: %+v", rec1)
	}
	if len(notifier.sent) != 1 || len(notifier.sent[0].Buttons) != 1 || len(notifier.sent[0].Buttons[0]) != 3 {
		t.Fatalf("未发送 TG 三按钮删片确认卡片: %+v", notifier.sent)
	}

	// 审批通过并验证幂等防重复执行
	approved, err := proc.ApproveDelete(context.Background(), rec1.ID, true)
	if err != nil || approved.Status != "executed" || !executedCloudFlag || executedCount != 1 {
		t.Fatalf("审批执行异常: err=%v rec=%+v count=%d", err, approved, executedCount)
	}
	if _, err := proc.ApproveDelete(context.Background(), rec1.ID, true); err != ErrDeleteNotPending {
		t.Fatalf("重复审批应被幂等拦截，实际 %v", err)
	}

	// 2. POST JSON 删片事件 + 拒绝归档
	postBody := `{"Event":"library.deleted","Server":{"Name":"emby-main"},"Item":{"Id":"1002","Name":"Test Movie","Type":"Movie","Path":"/strm/Movies/Test.strm"}}`
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook?source=emby-main", strings.NewReader(postBody))
	postReq.Header.Set("Content-Type", "application/json")
	evPost, err := ParseHTTPWebhook(postReq)
	if err != nil || evPost == nil || evPost.ItemID != "1002" {
		t.Fatalf("POST JSON Webhook 解析失败: err=%v ev=%+v", err, evPost)
	}
	rec2, err := proc.HandleWebhook(context.Background(), evPost)
	if err != nil || rec2 == nil {
		t.Fatal(err)
	}
	rejected, err := proc.RejectDelete(context.Background(), rec2.ID)
	if err != nil || rejected.Status != "rejected" {
		t.Fatalf("拒绝删片失败: err=%v rec=%+v", err, rejected)
	}

	// 3. 安全工具测试
	if _, err := SanitizeItemID("../etc/passwd"); err == nil {
		t.Fatalf("SanitizeItemID 应阻断路径穿越")
	}
	cleanURL := StripURLCredentials("http://192.168.1.2:8096/Items/1?api_key=SECRET&X-Plex-Token=PTOK&maxWidth=400")
	if strings.Contains(cleanURL, "SECRET") || strings.Contains(cleanURL, "PTOK") || !strings.Contains(cleanURL, "maxWidth=400") {
		t.Fatalf("StripURLCredentials 剥离凭据异常: %s", cleanURL)
	}
}

func TestJellyfinClientNoEmbyPrefix(t *testing.T) {
	var hitPaths []string
	jfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPaths = append(hitPaths, r.URL.Path)
		switch r.URL.Path {
		case "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "jf1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}}})
		case "/Users/jf1/Views":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []map[string]any{{"Id": "lib1", "Name": "Movies", "CollectionType": "movies"}}})
		case "/Library/VirtualFolders/Query":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
		case "/Library/Media/Updated":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer jfSrv.Close()

	cli := NewJellyfinClient(ServerConfig{Name: "jf", Host: jfSrv.URL, APIKey: "k", Enabled: true})
	libs, err := cli.GetLibraries(context.Background())
	if err != nil || len(libs) != 1 || libs[0].Type != string(domain.MediaTypeMovie) {
		t.Fatalf("Jellyfin GetLibraries 失败: err=%v libs=%+v", err, libs)
	}
	if err := cli.RefreshByPaths(context.Background(), []string{"/strm/Movies/A.strm"}); err != nil {
		t.Fatalf("Jellyfin RefreshByPaths 失败: %v", err)
	}
	for _, p := range hitPaths {
		if strings.HasPrefix(p, "/emby/") {
			t.Fatalf("Jellyfin 客户端不应携带 /emby 前缀: %s", p)
		}
	}
}

func TestBuildLibraryURLs(t *testing.T) {
	emby := NewEmbyClient(ServerConfig{
		Name:     "EmbyMain",
		Type:     ServerTypeEmby,
		Host:     "http://user:secret@192.168.2.110:8096",
		PlayHost: "https://emby.example.com/",
		APIKey:   "super-secret-key",
	})
	gotEmby := emby.BuildLibraryURL("4610", "tvshows", "CollectionFolder", "srv-xyz")
	wantEmby := "https://emby.example.com/web/index.html#!/videos?serverId=srv-xyz&parentId=4610"
	if gotEmby != wantEmby {
		t.Fatalf("Emby 媒体库链接不符:\ngot:  %s\nwant: %s", gotEmby, wantEmby)
	}
	if strings.Contains(gotEmby, "secret") {
		t.Fatalf("Emby 链接泄露敏感凭据: %s", gotEmby)
	}

	jf := NewJellyfinClient(ServerConfig{
		Name:   "JF",
		Type:   ServerTypeJellyfin,
		Host:   "http://192.168.2.110:8097",
		APIKey: "jf-key",
	})
	if got := jf.BuildLibraryURL("lib1", "movies", "CollectionFolder", ""); got != "http://192.168.2.110:8097/web/index.html#!/movies.html?topParentId=lib1" {
		t.Fatalf("Jellyfin 电影库链接不符: %s", got)
	}
	if got := jf.BuildLibraryURL("lib2", "", "CollectionFolder", ""); got != "http://192.168.2.110:8097/web/index.html#!/mixed?topParentId=lib2&collectionType=mixed" {
		t.Fatalf("Jellyfin 混合库链接不符: %s", got)
	}

	plex := NewPlexClient(ServerConfig{
		Name:     "PlexMain",
		Host:     "http://192.168.2.110:32400",
		PlayHost: "http://192.168.2.110:32400/",
		APIKey:   "plex-token",
	})
	if got := plex.BuildLibraryURL("3", "mach-123"); got != "http://192.168.2.110:32400/web/index.html#!/media/mach-123/com.plexapp.plugins.library?source=3" {
		t.Fatalf("Plex 媒体库链接不符: %s", got)
	}
}
