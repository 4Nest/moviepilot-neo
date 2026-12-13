package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestQBittorrentSingleTagCaseInsensitivePushdownAndCache(t *testing.T) {
	ctx := context.Background()

	t.Run("唯一大小写匹配透传原标签串且命中缓存并在写操作后失效", func(t *testing.T) {
		var tagsEndpointHits atomic.Int32
		var mu sync.Mutex
		serverTags := []string{"MoviePilot", "anime"}
		var infoTagQueries []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/torrents/tags":
				tagsEndpointHits.Add(1)
				mu.Lock()
				snapshot := append([]string(nil), serverTags...)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(snapshot)
			case "/api/v2/torrents/info":
				tagQ := r.URL.Query().Get("tag")
				mu.Lock()
				infoTagQueries = append(infoTagQueries, tagQ)
				mu.Unlock()
				// 严格模拟 qB 服务端 tag 参数区分大小写
				all := []map[string]any{
					{
						"hash":     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
						"name":     "Legacy.Movie.mkv",
						"progress": 1.0,
						"state":    "uploading",
						"tags":     "MoviePilot",
					},
					{
						"hash":     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						"name":     "Other.Movie.mkv",
						"progress": 1.0,
						"state":    "uploading",
						"tags":     "anime",
					},
				}
				var filtered []map[string]any
				for _, row := range all {
					if tagQ == "" || row["tags"] == tagQ {
						filtered = append(filtered, row)
					}
				}
				_ = json.NewEncoder(w).Encode(filtered)
			case "/api/v2/torrents/addTags":
				mu.Lock()
				serverTags = append(serverTags, "NewTag")
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			case "/api/v2/torrents/add":
				_, _ = w.Write([]byte("Ok."))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		qb, err := NewQBittorrentClient(InstanceConfig{
			Name: "qb-p0-1",
			Type: TypeQBittorrent,
			Host: srv.URL,
		}, srv.Client())
		if err != nil {
			t.Fatalf("构造 qB 客户端失败: %v", err)
		}

		// 1. 查 MOVIEPILOT -> 匹配服务端原串 MoviePilot 并透传 tag=MoviePilot
		items, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"MOVIEPILOT"}})
		if err != nil {
			t.Fatalf("ListTorrents 失败: %v", err)
		}
		if len(items) != 1 || items[0].Hash != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
			t.Fatalf("期望命中存量 MoviePilot 种子，实际=%+v", items)
		}
		if tagsEndpointHits.Load() != 1 {
			t.Fatalf("期望首次查询拉取 /torrents/tags 1 次，实际=%d", tagsEndpointHits.Load())
		}

		// 2. 第二次在 TTL 内应命中缓存，不重复请求 /torrents/tags
		items2, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"moviepilot"}})
		if err != nil || len(items2) != 1 {
			t.Fatalf("第二次 ListTorrents 失败: items=%+v err=%v", items2, err)
		}
		if tagsEndpointHits.Load() != 1 {
			t.Fatalf("期望 TTL 内命中标签缓存，实际请求 /torrents/tags=%d", tagsEndpointHits.Load())
		}

		mu.Lock()
		if len(infoTagQueries) != 2 || infoTagQueries[0] != "MoviePilot" || infoTagQueries[1] != "MoviePilot" {
			mu.Unlock()
			t.Fatalf("期望透传服务端原标签串 MoviePilot，实际=%v", infoTagQueries)
		}
		mu.Unlock()

		// 3. SetTorrentTags 成功后应立即失效标签缓存
		if err := qb.SetTorrentTags(ctx, []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, []string{"NewTag"}, true); err != nil {
			t.Fatalf("SetTorrentTags 失败: %v", err)
		}
		if _, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"MOVIEPILOT"}}); err != nil {
			t.Fatalf("SetTorrentTags 后查询失败: %v", err)
		}
		if tagsEndpointHits.Load() != 2 {
			t.Fatalf("SetTorrentTags 成功后应立即失效标签缓存并重新拉取，实际 hits=%d", tagsEndpointHits.Load())
		}

		// 4. AddTorrent 成功后也应立即失效标签缓存
		if _, err := qb.AddTorrent(ctx, AddOptions{
			Magnet: "magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc",
			Tags:   []string{"MOVIEPILOT"},
		}); err != nil {
			t.Fatalf("AddTorrent 失败: %v", err)
		}
		if _, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"MOVIEPILOT"}}); err != nil {
			t.Fatalf("AddTorrent 后查询失败: %v", err)
		}
		if tagsEndpointHits.Load() != 3 {
			t.Fatalf("AddTorrent 成功后应立即失效标签缓存并重新拉取，实际 hits=%d", tagsEndpointHits.Load())
		}
	})

	t.Run("多大小写变体共存时不下推tag改为全量本地过滤", func(t *testing.T) {
		var sawTagParam atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/torrents/tags":
				_ = json.NewEncoder(w).Encode([]string{"MOVIEPILOT", "MoviePilot", "other"})
			case "/api/v2/torrents/info":
				if r.URL.Query().Has("tag") {
					sawTagParam.Store(true)
				}
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"hash": "1111111111111111111111111111111111111111", "name": "Upper.mkv", "progress": 1.0, "state": "uploading", "tags": "MOVIEPILOT"},
					{"hash": "2222222222222222222222222222222222222222", "name": "Camel.mkv", "progress": 1.0, "state": "uploading", "tags": "MoviePilot"},
					{"hash": "3333333333333333333333333333333333333333", "name": "Other.mkv", "progress": 1.0, "state": "uploading", "tags": "other"},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		qb, err := NewQBittorrentClient(InstanceConfig{Name: "qb-variants", Type: TypeQBittorrent, Host: srv.URL}, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		items, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"MOVIEPILOT"}})
		if err != nil {
			t.Fatalf("ListTorrents 失败: %v", err)
		}
		if sawTagParam.Load() {
			t.Fatalf("存在多个大小写变体时不应下推 tag 参数")
		}
		if len(items) != 2 {
			t.Fatalf("期望同时召回 MOVIEPILOT 与 MoviePilot 两个种子，实际=%d (%+v)", len(items), items)
		}
	})

	t.Run("标签表0命中或服务端不支持torrents_tags时静默降级不下推tag", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			tagsStatus int
			tagsBody   string
		}{
			{name: "非空标签表0命中防缓存陈旧", tagsStatus: http.StatusOK, tagsBody: `["other-tag"]`},
			{name: "服务端404不支持torrents_tags", tagsStatus: http.StatusNotFound, tagsBody: `Not Found`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var sawTagParam atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v2/torrents/tags":
						w.WriteHeader(tc.tagsStatus)
						_, _ = w.Write([]byte(tc.tagsBody))
					case "/api/v2/torrents/info":
						if r.URL.Query().Has("tag") {
							sawTagParam.Store(true)
						}
						_ = json.NewEncoder(w).Encode([]map[string]any{
							{"hash": "4444444444444444444444444444444444444444", "name": "Fresh.mkv", "progress": 1.0, "state": "uploading", "tags": "moviepilot"},
						})
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()

				qb, err := NewQBittorrentClient(InstanceConfig{Name: "qb-fallback", Type: TypeQBittorrent, Host: srv.URL}, srv.Client())
				if err != nil {
					t.Fatal(err)
				}
				items, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"MOVIEPILOT"}})
				if err != nil {
					t.Fatalf("ListTorrents 失败: %v", err)
				}
				if sawTagParam.Load() {
					t.Fatalf("场景 %s 不应下推 tag 参数", tc.name)
				}
				if len(items) != 1 || items[0].Hash != "4444444444444444444444444444444444444444" {
					t.Fatalf("本地过滤应召回 moviepilot 种子，实际=%+v", items)
				}
			})
		}
	})
}

func TestTransmissionAddTorrentLabelsRPC16VsRPC17(t *testing.T) {
	ctx := context.Background()

	newMockTR := func(t *testing.T, version string, rpcVersion int, addSupportsLabels bool) (*httptest.Server, *atomic.Int32, func() []string) {
		t.Helper()
		var mu sync.Mutex
		var storedLabels []string
		var setCalls atomic.Int32
		const hash = "abcdef0123456789abcdef0123456789abcdef01"

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req trRPCRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch req.Method {
			case "session-get":
				args := map[string]any{"version": version}
				if rpcVersion > 0 {
					args["rpc-version"] = rpcVersion
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": args})
			case "torrent-add":
				if addSupportsLabels {
					if raw, ok := req.Arguments["labels"].([]any); ok {
						mu.Lock()
						storedLabels = nil
						for _, v := range raw {
							storedLabels = append(storedLabels, v.(string))
						}
						mu.Unlock()
					}
				}
				// RPC < 17 时严格忽略 torrent-add 中的 labels
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrent-added": map[string]any{
							"id":         1,
							"name":       "Test.Movie.mkv",
							"hashString": hash,
						},
					},
				})
			case "torrent-get":
				mu.Lock()
				labelsCopy := append([]string(nil), storedLabels...)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": "success",
					"arguments": map[string]any{
						"torrents": []map[string]any{
							{
								"id":          1,
								"name":        "Test.Movie.mkv",
								"status":      4,
								"labels":      labelsCopy,
								"hashString":  hash,
								"downloadDir": "/downloads",
							},
						},
					},
				})
			case "torrent-set":
				setCalls.Add(1)
				if raw, ok := req.Arguments["labels"].([]any); ok {
					mu.Lock()
					storedLabels = nil
					for _, v := range raw {
						storedLabels = append(storedLabels, v.(string))
					}
					mu.Unlock()
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"result": "success"})
			}
		}))
		getLabels := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), storedLabels...)
		}
		return srv, &setCalls, getLabels
	}

	t.Run("Transmission 3.0 RPC16 先Ping后AddTorrent自动补调SetTorrentTags", func(t *testing.T) {
		srv, setCalls, getLabels := newMockTR(t, "3.00 (bb6b5a062e)", 16, false)
		defer srv.Close()

		tr, err := NewTransmissionClient(InstanceConfig{Name: "tr3", Type: TypeTransmission, BaseURL: srv.URL + "/transmission/rpc"}, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Ping(ctx); err != nil {
			t.Fatalf("Ping 失败: %v", err)
		}
		res, err := tr.AddTorrent(ctx, AddOptions{
			Magnet: "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
			Tags:   []string{"MOVIEPILOT", "anime"},
		})
		if err != nil || res == nil || res.AlreadyExists {
			t.Fatalf("AddTorrent 失败: res=%+v err=%v", res, err)
		}
		if setCalls.Load() != 1 {
			t.Fatalf("RPC16 应自动补调 1 次 torrent-set，实际=%d", setCalls.Load())
		}
		got := getLabels()
		if len(got) != 2 || got[0] != "MOVIEPILOT" || got[1] != "anime" {
			t.Fatalf("RPC16 补打标签结果不符: %v", got)
		}
	})

	t.Run("Transmission 3.0 RPC16 未先Ping直接AddTorrent也能探测并补打标签", func(t *testing.T) {
		srv, setCalls, getLabels := newMockTR(t, "3.00", 16, false)
		defer srv.Close()

		tr, err := NewTransmissionClient(InstanceConfig{Name: "tr3-noping", Type: TypeTransmission, BaseURL: srv.URL + "/transmission/rpc"}, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.AddTorrent(ctx, AddOptions{
			Magnet: "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
			Tags:   []string{"MOVIEPILOT"},
		}); err != nil {
			t.Fatalf("AddTorrent 失败: %v", err)
		}
		if setCalls.Load() != 1 {
			t.Fatalf("未先 Ping 的 RPC16 也应补调 1 次 torrent-set，实际=%d", setCalls.Load())
		}
		got := getLabels()
		if len(got) != 1 || got[0] != "MOVIEPILOT" {
			t.Fatalf("未先 Ping 的 RPC16 补打标签结果不符: %v", got)
		}
	})

	t.Run("Transmission RPC版本未知时保守补调SetTorrentTags", func(t *testing.T) {
		srv, setCalls, getLabels := newMockTR(t, "3.00-custom", 0, false)
		defer srv.Close()

		tr, err := NewTransmissionClient(InstanceConfig{Name: "tr-unknown", Type: TypeTransmission, BaseURL: srv.URL + "/transmission/rpc"}, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.AddTorrent(ctx, AddOptions{
			Magnet: "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
			Tags:   []string{"MOVIEPILOT"},
		}); err != nil {
			t.Fatalf("AddTorrent 失败: %v", err)
		}
		if setCalls.Load() != 1 || len(getLabels()) != 1 {
			t.Fatalf("未知 RPC 版本应保守补打标签: setCalls=%d labels=%v", setCalls.Load(), getLabels())
		}
	})

	t.Run("Transmission 4.0 RPC17 原生支持labels不再多余补调torrent-set", func(t *testing.T) {
		srv, setCalls, getLabels := newMockTR(t, "4.0.6", 17, true)
		defer srv.Close()

		tr, err := NewTransmissionClient(InstanceConfig{Name: "tr4", Type: TypeTransmission, BaseURL: srv.URL + "/transmission/rpc"}, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Ping(ctx); err != nil {
			t.Fatalf("Ping 失败: %v", err)
		}
		if _, err := tr.AddTorrent(ctx, AddOptions{
			Magnet: "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
			Tags:   []string{"MOVIEPILOT"},
		}); err != nil {
			t.Fatalf("AddTorrent 失败: %v", err)
		}
		if setCalls.Load() != 0 {
			t.Fatalf("RPC17 无需多余调用 torrent-set，实际=%d", setCalls.Load())
		}
		got := getLabels()
		if len(got) != 1 || got[0] != "MOVIEPILOT" {
			t.Fatalf("RPC17 原生 labels 应已生效: %v", got)
		}
	})

	t.Run("Transmission 4.0 RPC17 未先Ping直接AddTorrent探测后不再多余补调torrent-set", func(t *testing.T) {
		srv, setCalls, getLabels := newMockTR(t, "4.0.6", 17, true)
		defer srv.Close()

		tr, err := NewTransmissionClient(InstanceConfig{Name: "tr4-noping", Type: TypeTransmission, BaseURL: srv.URL + "/transmission/rpc"}, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.AddTorrent(ctx, AddOptions{
			Magnet: "magnet:?xt=urn:btih:abcdef0123456789abcdef0123456789abcdef01",
			Tags:   []string{"MOVIEPILOT"},
		}); err != nil {
			t.Fatalf("AddTorrent 失败: %v", err)
		}
		if setCalls.Load() != 0 {
			t.Fatalf("未先 Ping 的 RPC17 探测后也不应多余调用 torrent-set，实际=%d", setCalls.Load())
		}
		got := getLabels()
		if len(got) != 1 || got[0] != "MOVIEPILOT" {
			t.Fatalf("未先 Ping 的 RPC17 原生 labels 应已生效: %v", got)
		}
	})
}

func TestQBittorrentDefaultCategoryNotImplicitlyFilteredOnList(t *testing.T) {
	ctx := context.Background()
	var seenCategories []string
	var addedCategory string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			cat := r.URL.Query().Get("category")
			seenCategories = append(seenCategories, cat)
			all := []map[string]any{
				{"hash": "1111111111111111111111111111111111111111", "name": "M1.mkv", "category": "movies", "progress": 1.0, "state": "uploading"},
				{"hash": "2222222222222222222222222222222222222222", "name": "T1.mkv", "category": "tv", "progress": 1.0, "state": "uploading"},
				{"hash": "3333333333333333333333333333333333333333", "name": "U1.mkv", "category": "", "progress": 1.0, "state": "uploading"},
			}
			var out []map[string]any
			for _, row := range all {
				if cat == "" || row["category"] == cat {
					out = append(out, row)
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/api/v2/torrents/add":
			_ = r.ParseMultipartForm(4 << 20)
			addedCategory = r.FormValue("category")
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	qb, err := NewQBittorrentClient(InstanceConfig{
		Name:     "qb-cat",
		Type:     TypeQBittorrent,
		Host:     srv.URL,
		Category: "movies",
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	// 1. 不传 filter.Category 时绝不隐式附加 cfg.Category
	allItems, err := qb.ListTorrents(ctx, ListFilter{})
	if err != nil {
		t.Fatalf("ListTorrents 失败: %v", err)
	}
	if len(allItems) != 3 {
		t.Fatalf("未传 filter.Category 应返回全部分类种子(3)，实际=%d (queries=%v)", len(allItems), seenCategories)
	}
	if seenCategories[0] != "" {
		t.Fatalf("未传 filter.Category 不应下推 category 参数，实际=%q", seenCategories[0])
	}

	// 2. 显式传 filter.Category 时才透传
	tvItems, err := qb.ListTorrents(ctx, ListFilter{Category: "tv"})
	if err != nil || len(tvItems) != 1 || tvItems[0].Category != "tv" {
		t.Fatalf("显式传 filter.Category=tv 结果不符: items=%+v err=%v", tvItems, err)
	}

	// 3. AddTorrent 仍保留 cfg.Category 作为写入默认值
	if _, err := qb.AddTorrent(ctx, AddOptions{Magnet: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}); err != nil {
		t.Fatalf("AddTorrent 失败: %v", err)
	}
	if addedCategory != "movies" {
		t.Fatalf("AddTorrent 应使用实例默认 category=movies，实际=%q", addedCategory)
	}
}

func TestQBittorrentAddTorrentAutoTMMWithSavePath(t *testing.T) {
	ctx := context.Background()
	type capturedForm struct {
		savePath   string
		hasAutoTMM bool
		autoTMM    string
	}
	var got capturedForm

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/torrents/add" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = r.ParseMultipartForm(4 << 20)
		vals := r.MultipartForm.Value["autoTMM"]
		got = capturedForm{
			savePath:   r.FormValue("savepath"),
			hasAutoTMM: len(vals) > 0,
		}
		if len(vals) > 0 {
			got.autoTMM = vals[0]
		}
		_, _ = w.Write([]byte("Ok."))
	}))
	defer srv.Close()

	// 1. 指定 opts.SavePath 且 AutoTMM==nil -> 必须显式下发 autoTMM=false
	qbNoDefault, err := NewQBittorrentClient(InstanceConfig{Name: "qb-tmm", Type: TypeQBittorrent, Host: srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qbNoDefault.AddTorrent(ctx, AddOptions{
		Magnet:   "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
		SavePath: "/media/movies",
	}); err != nil {
		t.Fatalf("AddTorrent 失败: %v", err)
	}
	if got.savePath != "/media/movies" || !got.hasAutoTMM || got.autoTMM != "false" {
		t.Fatalf("指定 SavePath 且 AutoTMM=nil 时应下发 autoTMM=false，实际=%+v", got)
	}

	// 2. 指定 SavePath 且显式 AutoTMM=true -> 尊重显式配置
	tmmTrue := true
	if _, err := qbNoDefault.AddTorrent(ctx, AddOptions{
		Magnet:   "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
		SavePath: "/media/movies",
		AutoTMM:  &tmmTrue,
	}); err != nil {
		t.Fatalf("AddTorrent 失败: %v", err)
	}
	if !got.hasAutoTMM || got.autoTMM != "true" {
		t.Fatalf("显式 AutoTMM=true 应被保留，实际=%+v", got)
	}

	// 3. 未指定 SavePath（实例与选项均空）且 AutoTMM=nil -> 不强写 autoTMM
	if _, err := qbNoDefault.AddTorrent(ctx, AddOptions{
		Magnet: "magnet:?xt=urn:btih:3333333333333333333333333333333333333333",
	}); err != nil {
		t.Fatalf("AddTorrent 失败: %v", err)
	}
	if got.hasAutoTMM {
		t.Fatalf("未指定 savePath 且 AutoTMM=nil 不应写入 autoTMM，实际=%+v", got)
	}

	// 4. 实例配置默认 SavePath 且 AutoTMM=nil -> 同样下发 autoTMM=false
	qbWithDefault, err := NewQBittorrentClient(InstanceConfig{Name: "qb-tmm-def", Type: TypeQBittorrent, Host: srv.URL, SavePath: "/media/default"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qbWithDefault.AddTorrent(ctx, AddOptions{
		Magnet: "magnet:?xt=urn:btih:4444444444444444444444444444444444444444",
	}); err != nil {
		t.Fatalf("AddTorrent 失败: %v", err)
	}
	if got.savePath != "/media/default" || !got.hasAutoTMM || got.autoTMM != "false" {
		t.Fatalf("实例默认 SavePath 且 AutoTMM=nil 应下发 autoTMM=false，实际=%+v", got)
	}
}

func TestQBittorrent5SeedingExcludesStoppedUPAndPausedFilterFallback(t *testing.T) {
	ctx := context.Background()

	// 直接单测状态判定函数
	if isQBSeedingState("stoppedUP") || isQBSeedingState("pausedUP") || isQBSeedingState("stoppedDL") || isQBSeedingState("pausedDL") {
		t.Fatalf("isQBSeedingState 不应将 stoppedUP/pausedUP 判定为 seeding")
	}
	for _, s := range []string{"uploading", "stalledUP", "queuedUP", "forcedUP", "checkingUP"} {
		if !isQBSeedingState(s) {
			t.Fatalf("isQBSeedingState 应将 %q 判定为 seeding", s)
		}
	}

	var mu sync.Mutex
	var filterQueries []string
	var failDownloadingFilter atomic.Bool

	allRows := []map[string]any{
		{"hash": "0000000000000000000000000000000000000001", "name": "S1", "progress": 1.0, "state": "uploading"},
		{"hash": "0000000000000000000000000000000000000002", "name": "S2", "progress": 1.0, "state": "stalledUP"},
		{"hash": "0000000000000000000000000000000000000003", "name": "S3", "progress": 1.0, "state": "queuedUP"},
		{"hash": "0000000000000000000000000000000000000004", "name": "S4", "progress": 1.0, "state": "forcedUP"},
		{"hash": "0000000000000000000000000000000000000005", "name": "S5", "progress": 1.0, "state": "checkingUP"},
		{"hash": "0000000000000000000000000000000000000006", "name": "P1", "progress": 1.0, "state": "stoppedUP"},
		{"hash": "0000000000000000000000000000000000000007", "name": "P2", "progress": 1.0, "state": "pausedUP"},
		{"hash": "0000000000000000000000000000000000000008", "name": "P3", "progress": 0.4, "state": "stoppedDL"},
		{"hash": "0000000000000000000000000000000000000009", "name": "D1", "progress": 0.5, "state": "downloading"},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/torrents/info" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f := r.URL.Query().Get("filter")
		mu.Lock()
		filterQueries = append(filterQueries, f)
		mu.Unlock()

		// 模拟 qB 5.0 收到 filter=paused 时静默返回 200 []
		if f == "paused" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		if f == "downloading" && failDownloadingFilter.Load() {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(allRows)
	}))
	defer srv.Close()

	qb, err := NewQBittorrentClient(InstanceConfig{Name: "qb5", Type: TypeQBittorrent, Host: srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	// 1. seeding 绝不含 stoppedUP / pausedUP，但包含 checkingUP
	seeding, err := qb.ListTorrents(ctx, ListFilter{Status: "seeding"})
	if err != nil {
		t.Fatalf("ListTorrents(seeding) 失败: %v", err)
	}
	if len(seeding) != 5 {
		t.Fatalf("期望 seeding 返回 5 条（排除 stoppedUP/pausedUP），实际=%d (%+v)", len(seeding), seeding)
	}

	// 2. paused / stopped 不下推 filter=paused（避免 qB 5.0 200 空列表），精准返回 3 条
	for _, st := range []string{"paused", "stopped"} {
		paused, err := qb.ListTorrents(ctx, ListFilter{Status: st})
		if err != nil {
			t.Fatalf("ListTorrents(%s) 失败: %v", st, err)
		}
		if len(paused) != 3 {
			t.Fatalf("Status=%s 期望返回 3 条已暂停/停止种子，实际=%d", st, len(paused))
		}
	}
	mu.Lock()
	for _, qf := range filterQueries {
		if qf == "paused" || qf == "stopped" {
			mu.Unlock()
			t.Fatalf("不应向服务端盲推 filter=%q，全部查询=%v", qf, filterQueries)
		}
	}
	mu.Unlock()

	// 3. downloading 透传 filter=downloading 并在 400 时降级拉全量本地过滤
	failDownloadingFilter.Store(true)
	dl, err := qb.ListTorrents(ctx, ListFilter{Status: "downloading"})
	if err != nil || len(dl) != 1 || dl[0].Name != "D1" {
		t.Fatalf("downloading 400 降级过滤失败: dl=%+v err=%v", dl, err)
	}
}

func TestQBittorrent43ContentPathFallbackOnListAndRemove(t *testing.T) {
	ctx := context.Background()
	tmpRoot := t.TempDir()
	// 模拟一个多文件种子目录 /downloads/movie/LegacyPack
	torrentDir := filepath.Join(tmpRoot, "movie", "LegacyPack")
	if err := os.MkdirAll(torrentDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			// 模拟 qB 4.3.0 / 4.3.1 响应中不含 content_path 字段
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"hash":      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"name":      "LegacyPack",
					"progress":  1.0,
					"state":     "uploading",
					"save_path": "/downloads/movie/",
				},
				{
					"hash":      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
					"name":      "WinMovie.mkv",
					"progress":  1.0,
					"state":     "uploading",
					"save_path": `D:\downloads\movies\`,
				},
			})
		case "/api/v2/torrents/delete":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	qb, err := NewQBittorrentClient(InstanceConfig{
		Name:         "qb43",
		Type:         TypeQBittorrent,
		Host:         srv.URL,
		DownloadRoot: tmpRoot,
		PathMappings: []PathMapping{{RemotePrefix: "/downloads", LocalPrefix: tmpRoot}},
	}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	// 1. rawToItem 在 content_path 缺失时回退拼接 save_path + name（兼容 POSIX 与 Windows）
	items, err := qb.ListTorrents(ctx, ListFilter{})
	if err != nil || len(items) != 2 {
		t.Fatalf("ListTorrents 失败: len=%d err=%v", len(items), err)
	}
	if items[0].ContentPath != "/downloads/movie/LegacyPack" {
		t.Fatalf("POSIX content_path 回退错误: got=%q want=%q", items[0].ContentPath, "/downloads/movie/LegacyPack")
	}
	if items[1].ContentPath != `D:\downloads\movies\WinMovie.mkv` {
		t.Fatalf("Windows content_path 回退错误: got=%q want=%q", items[1].ContentPath, `D:\downloads\movies\WinMovie.mkv`)
	}

	// 2. RemoveTorrents 在 content_path 缺失时也能借助回退路径清理多文件种子空目录 LegacyPack 及父目录 movie
	delRes, err := qb.RemoveTorrents(ctx, []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, true)
	if err != nil {
		t.Fatalf("RemoveTorrents 失败: %v", err)
	}
	if delRes.RemovedDirs != 2 {
		t.Fatalf("期望清理 LegacyPack 与 movie 共 2 层空目录，实际=%d", delRes.RemovedDirs)
	}
	if _, err := os.Stat(torrentDir); !os.IsNotExist(err) {
		t.Fatalf("LegacyPack 空目录应已被清理: err=%v", err)
	}
}

func TestQBittorrentControlEndpointStyleCacheAndRemoveTagsError(t *testing.T) {
	ctx := context.Background()
	var isV5 atomic.Bool
	var notFoundCount atomic.Int32
	var removeTagsFail atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/stop", "/api/v2/torrents/start":
			if isV5.Load() {
				w.WriteHeader(http.StatusOK)
				return
			}
			notFoundCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/torrents/stop/", "/api/v2/torrents/start/":
			notFoundCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/torrents/pause", "/api/v2/torrents/resume":
			if !isV5.Load() {
				w.WriteHeader(http.StatusOK)
				return
			}
			notFoundCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/torrents/pause/", "/api/v2/torrents/resume/":
			notFoundCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "name": "Demo", "tags": "old-tag"},
			})
		case "/api/v2/torrents/removeTags":
			if removeTagsFail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("remove failed"))
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/api/v2/torrents/addTags":
			w.WriteHeader(http.StatusOK)
		default:
			notFoundCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	qb, err := NewQBittorrentClient(InstanceConfig{Name: "qb-cache", Type: TypeQBittorrent, Host: srv.URL}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	const h = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	// 1. qB 4.x 首次 Stop 探测 /stop -> /stop/ -> /pause（产生 2 次 404）
	if err := qb.StopTorrents(ctx, []string{h}); err != nil {
		t.Fatalf("首次 Stop 失败: %v", err)
	}
	if notFoundCount.Load() != 2 {
		t.Fatalf("期望首次 Stop 探测产生 2 次 404，实际=%d", notFoundCount.Load())
	}
	// 后续 2 次 Stop 直接命中缓存的 /pause，不再产生任何 404
	for i := 0; i < 2; i++ {
		if err := qb.StopTorrents(ctx, []string{h}); err != nil {
			t.Fatalf("第 %d 次缓存 Stop 失败: %v", i+2, err)
		}
	}
	if notFoundCount.Load() != 2 {
		t.Fatalf("缓存生效后后续 Stop 不应再产生 404，实际累计 404=%d", notFoundCount.Load())
	}

	// 2. qB 4.x 首次 Start 探测 /start -> /start/ -> /resume（再产生 2 次 404）
	if err := qb.StartTorrents(ctx, []string{h}); err != nil {
		t.Fatalf("首次 Start 失败: %v", err)
	}
	if notFoundCount.Load() != 4 {
		t.Fatalf("期望首次 Start 探测后累计 4 次 404，实际=%d", notFoundCount.Load())
	}
	// 后续 2 次 Start 直接命中缓存的 /resume，0 新增 404
	for i := 0; i < 2; i++ {
		if err := qb.StartTorrents(ctx, []string{h}); err != nil {
			t.Fatalf("第 %d 次缓存 Start 失败: %v", i+2, err)
		}
	}
	if notFoundCount.Load() != 4 {
		t.Fatalf("缓存生效后后续 Start 不应再产生 404，实际累计 404=%d", notFoundCount.Load())
	}

	// 3. 服务端升级到 qB 5.0：自动回退到 /stop 并刷新缓存
	isV5.Store(true)
	if err := qb.StopTorrents(ctx, []string{h}); err != nil {
		t.Fatalf("升级 v5 后 Stop 回退失败: %v", err)
	}
	afterUpgrade404 := notFoundCount.Load()
	if err := qb.StopTorrents(ctx, []string{h}); err != nil {
		t.Fatalf("升级 v5 后二次 Stop 失败: %v", err)
	}
	if notFoundCount.Load() != afterUpgrade404 {
		t.Fatalf("刷新 v5 缓存后不应再产生 404: before=%d after=%d", afterUpgrade404, notFoundCount.Load())
	}

	// 4. SetTorrentTags(appendMode=false) 在 removeTags 报错时必须返回错误
	removeTagsFail.Store(true)
	err = qb.SetTorrentTags(ctx, []string{h}, []string{"new-tag"}, false)
	if err == nil {
		t.Fatal("removeTags 返回 500 时 SetTorrentTags 必须返回错误")
	}
	var dErr *DriverError
	if !errors.As(err, &dErr) || dErr.StatusCode != http.StatusInternalServerError || !strings.Contains(dErr.Message, "remove failed") {
		t.Fatalf("期望返回 removeTags 的 500 DriverError，实际=%v", err)
	}
}

func TestQBittorrentAndTransmissionConcurrentCacheSafety(t *testing.T) {
	ctx := context.Background()
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/tags":
			_ = json.NewEncoder(w).Encode([]string{"MoviePilot"})
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "name": "Demo", "progress": 1.0, "state": "uploading", "tags": "MoviePilot"},
			})
		case "/api/v2/torrents/pause", "/api/v2/torrents/resume", "/api/v2/torrents/addTags":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbSrv.Close()

	qb, err := NewQBittorrentClient(InstanceConfig{Name: "qb-race", Type: TypeQBittorrent, Host: qbSrv.URL}, qbSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if _, err := qb.ListTorrents(ctx, ListFilter{Tags: []string{"MOVIEPILOT"}}); err != nil {
					t.Errorf("并发 ListTorrents 失败: %v", err)
				}
				if idx%2 == 0 {
					_ = qb.StopTorrents(ctx, []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
					_ = qb.SetTorrentTags(ctx, []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, []string{"MoviePilot"}, true)
				} else {
					_ = qb.StartTorrents(ctx, []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
				}
			}
		}(i)
	}
	wg.Wait()
}
