package pluginhost_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type mockDirectories struct {
	dirs []pluginsdk.DirectoryMapping
}

func (d *mockDirectories) ListDirectories(_ context.Context) ([]pluginsdk.DirectoryMapping, error) {
	return d.dirs, nil
}

type mockStorage struct {
	mu          sync.Mutex
	cloudWrites []pluginhost.StorageWriteFileRequest
}

func (s *mockStorage) ListFiles(_ context.Context, storage, dirPath string) ([]pluginsdk.StorageEntry, error) {
	if storage == "u115" {
		return []pluginsdk.StorageEntry{{Name: "movie.mkv", Path: dirPath + "/movie.mkv", Storage: "u115", PickCode: "pc123"}}, nil
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}
	out := make([]pluginsdk.StorageEntry, 0, len(entries))
	for _, e := range entries {
		fi, _ := e.Info()
		out = append(out, pluginsdk.StorageEntry{Name: e.Name(), Path: filepath.Join(dirPath, e.Name()), IsDir: e.IsDir(), Size: fi.Size(), Storage: "local"})
	}
	return out, nil
}

func (s *mockStorage) OpenRead(_ context.Context, req pluginhost.StorageReadRequest) (*pluginhost.StorageReadResult, error) {
	if req.Storage == "u115" && req.Mode == "url" {
		return &pluginhost.StorageReadResult{
			ShortURL: &pluginsdk.StorageReadURLResponse{
				URL:       "http://127.0.0.1:3001/api/v1/stream/neo-warp?token=ephemeral5m&pc=" + req.PickCode,
				ExpiresAt: time.Now().Add(5 * time.Minute).Unix(),
				Storage:   "u115",
			},
		}, nil
	}
	f, err := os.Open(req.Path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &pluginhost.StorageReadResult{
		Stream:  f,
		Name:    st.Name(),
		Size:    st.Size(),
		ModTime: st.ModTime(),
	}, nil
}

func (s *mockStorage) WriteFile(_ context.Context, req pluginhost.StorageWriteFileRequest, content io.Reader) (*pluginsdk.StorageWriteResponse, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, err
	}
	if req.Target == pluginsdk.StorageWriteTargetCloud {
		s.mu.Lock()
		s.cloudWrites = append(s.cloudWrites, req)
		s.mu.Unlock()
		return &pluginsdk.StorageWriteResponse{Success: true, Path: req.Path, Target: req.Target, Size: int64(len(data))}, nil
	}
	if err := os.MkdirAll(filepath.Dir(req.Path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(req.Path, data, 0o644); err != nil {
		return nil, err
	}
	return &pluginsdk.StorageWriteResponse{Success: true, Path: req.Path, Target: req.Target, Size: int64(len(data))}, nil
}

type mockRecognize struct{}

func (mockRecognize) Recognize(_ context.Context, req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
	s1, e2 := 1, 2
	return &pluginsdk.MediaRecognizeResponse{Title: "三体", Year: "2023", Type: "电视剧", Season: &s1, Episode: &e2, Extra: map[string]any{"src": req.Title}}, nil
}

type mockMetadata struct{}

func (mockMetadata) GetTMDB(_ context.Context, mediaType string, tmdbID int, _ string) (*pluginsdk.TMDBMetadataResponse, error) {
	return &pluginsdk.TMDBMetadataResponse{MediaType: mediaType, TMDBID: tmdbID, Title: "沙丘2", Year: "2024"}, nil
}

type mockSites struct{}

func (mockSites) ListSites(_ context.Context) ([]pluginsdk.SiteSummary, error) {
	return []pluginsdk.SiteSummary{
		{ID: 1, Name: "PT站A", Domain: "pta.example.org", Enabled: true, RSS: true},
	}, nil
}

type mockRefresh struct {
	mu   sync.Mutex
	reqs []pluginsdk.MediaServerRefreshRequest
}

func (r *mockRefresh) Refresh(_ context.Context, req pluginsdk.MediaServerRefreshRequest) (*pluginsdk.MediaServerRefreshResponse, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	return &pluginsdk.MediaServerRefreshResponse{Success: true, Server: req.Server, Mode: req.Mode}, nil
}

type mockTransferHist struct {
	mu    sync.Mutex
	items []pluginsdk.TransferHistoryEntry
}

func (h *mockTransferHist) ListTransferHistorySince(_ context.Context, sinceID int64, limit int) ([]pluginsdk.TransferHistoryEntry, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []pluginsdk.TransferHistoryEntry
	for _, it := range h.items {
		if it.ID > sinceID {
			out = append(out, it)
		}
	}
	hasMore := false
	if len(out) > limit {
		out = out[:limit]
		hasMore = true
	}
	return out, hasMore, nil
}

func TestPhaseB_HyruleCapabilitiesEventsCrossPluginRPCAndDeps(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	baseTmp := t.TempDir()
	libRoot := filepath.Join(baseTmp, "media_lib")
	strmRoot := filepath.Join(baseTmp, "strm_root")
	outsideRoot := filepath.Join(baseTmp, "outside_secret")
	if err := os.MkdirAll(filepath.Join(libRoot, "Movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(strmRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// 准备测试媒体文件用于 Range 读取，并在 libRoot 内构造一个指向 outsideRoot 的恶意符号链接
	sampleMedia := filepath.Join(libRoot, "Movies", "sample.mkv")
	if err := os.WriteFile(sampleMedia, []byte("0123456789ABCDEFGHIJ0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outsideRoot, filepath.Join(libRoot, "escape_link"))

	// 准备 <CONFIG_DIR>/plugin_tmp 中的 25 小时前旧文件与 1 分钟前新文件（测试 B3 启动清理）
	configDir := filepath.Join(baseTmp, "config")
	pluginsDir := filepath.Join(configDir, "plugins")
	staleFile := filepath.Join(configDir, "plugin_tmp", "HyrulePlug", "old.tmp")
	freshFile := filepath.Join(configDir, "plugin_tmp", "HyrulePlug", "new.tmp")
	_ = os.MkdirAll(filepath.Dir(staleFile), 0o755)
	_ = os.WriteFile(staleFile, []byte("stale"), 0o644)
	_ = os.WriteFile(freshFile, []byte("fresh"), 0o644)
	oldTime := time.Now().Add(-25 * time.Hour)
	_ = os.Chtimes(staleFile, oldTime, oldTime)

	// 构造 3 个插件：
	// 1. HyrulePlug：具备全部阶段 B 能力权限 + plugin:call:TargetPlug + 私有 bin/mycustombin
	// 2. TargetPlug：导出 /echo 和 /chain-call（用于验证跨插件 RPC 白名单与深度上限 4）
	// 3. MissingDepPlug：声明不存在的外部二进制依赖，验证 missing_deps 状态
	hyruleDir := filepath.Join(pluginsDir, "HyrulePlug")
	_ = os.MkdirAll(filepath.Join(hyruleDir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(hyruleDir, "bin", "mycustombin"), []byte("#!/bin/sh\necho ok\n"), 0o755)

	hyruleSrc := `package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type hyrule struct {
	host   *pluginsdk.HostClient
	mu     sync.Mutex
	events []pluginsdk.PluginEvent
}

func (h *hyrule) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: 1,
		Runtime:    "binary",
		ID:         "HyrulePlug",
		Version:    "1.0.0",
		Binary:     "hyrule",
		Permissions: []string{
			pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
			pluginsdk.PermStorageRead, pluginsdk.PermStorageWrite,
			pluginsdk.PermMediaRecognize, pluginsdk.PermMetadataRead,
			pluginsdk.PermTransferRead, pluginsdk.PermSiteRead,
			pluginsdk.PermMediaServerWrite,
			pluginsdk.PluginCallPermission("TargetPlug"),
		},
		Events:   []string{pluginsdk.EventTransferComplete},
		Requires: pluginsdk.RequiresSpec{Binaries: []string{"mycustombin"}},
	}
}

func (h *hyrule) Init(_ context.Context, host *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	h.host = host
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}

func (h *hyrule) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	h.mu.Lock()
	h.events = append(h.events, ev)
	h.mu.Unlock()
	return nil
}

func (h *hyrule) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/env":
		return pluginsdk.OK(map[string]any{
			"data_dir":     os.Getenv(pluginsdk.EnvPluginDataDir),
			"temp_dir":     os.Getenv(pluginsdk.EnvPluginTempDir),
			"core_version": os.Getenv(pluginsdk.EnvCoreVersion),
			"custom_bin":   os.Getenv("MP_PLUGIN_BIN_MYCUSTOMBIN"),
		})
	case "/write":
		var body map[string]any
		_ = req.DecodeJSON(&body)
		tStr, _ := body["target"].(string)
		sStr, _ := body["storage"].(string)
		pStr, _ := body["path"].(string)
		cStr, _ := body["content"].(string)
		res, err := h.host.WriteStorageFile(ctx, tStr, sStr, pStr, []byte(cStr), true)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(res)
	case "/write-oversize":
		big := make([]byte, 21*1024*1024)
		res, err := h.host.WriteStorageFile(ctx, pluginsdk.StorageWriteTargetLibraryLocal, "local", req.Query["path"], big, true)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(res)
	case "/read-range":
		resp, err := h.host.ReadStorageStream(ctx, "local", req.Query["path"], "", "bytes=10-19")
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return pluginsdk.OK(map[string]any{"status": resp.StatusCode, "data": string(raw)})
	case "/read-115-url":
		res, err := h.host.GetStorageReadURL(ctx, "u115", "/movies/a.mkv", "pc999")
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(res)
	case "/list-dir":
		entries, err := h.host.ListStorageFiles(ctx, "local", req.Query["path"])
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(entries)
	case "/sites-raw":
		sites, err := h.host.ListSites(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(sites)
	case "/recognize":
		res, err := h.host.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{Title: "Three.Body.S01E02.mkv"})
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(res)
	case "/tmdb":
		res, err := h.host.GetTMDBMetadata(ctx, "movie", 693134, "zh-CN")
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(res)
	case "/refresh":
		res, err := h.host.RefreshMediaServer(ctx, pluginsdk.MediaServerRefreshRequest{
			Server: "Emby-Main", Mode: pluginsdk.RefreshModeByPath, Path: "/lib/Movies/Dune.mkv",
		})
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(res)
	case "/events":
		h.mu.Lock()
		cp := append([]pluginsdk.PluginEvent(nil), h.events...)
		h.mu.Unlock()
		return pluginsdk.OK(cp)
	case "/backfill":
		var body map[string]any
		_ = req.DecodeJSON(&body)
		var sinceID int64
		if f, ok := body["since_id"].(float64); ok {
			sinceID = int64(f)
		}
		page, err := h.host.ListTransferHistorySince(ctx, sinceID, 50)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(page)
	case "/rpc":
		var body map[string]any
		_ = req.DecodeJSON(&body)
		tgt, _ := body["target"].(string)
		act, _ := body["action"].(string)
		data, _ := body["data"].(map[string]any)
		var out map[string]any
		if err := h.host.CallPlugin(ctx, tgt, act, data, &out); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(out)
	}
	_ = json.Marshal
	return nil
}

func (h *hyrule) Stop(_ context.Context) error { return nil }
func main() { _ = pluginsdk.Serve(&hyrule{}) }
`
	buildTempGoPlugin(t, repoRoot, hyruleSrc, filepath.Join(hyruleDir, "hyrule"))
	_ = os.WriteFile(filepath.Join(hyruleDir, "manifest.yaml"), []byte(`api_version: 1
runtime: binary
id: HyrulePlug
name: 海拉鲁能力测试插件
version: 1.0.0
binary: hyrule
permissions:
  - kv:read
  - kv:write
  - storage:read
  - storage:write
  - media:recognize
  - metadata:read
  - transfer:read
  - site:read
  - mediaserver:write
  - plugin:call:TargetPlug
events:
  - transfer.complete
requires:
  binaries:
    - mycustombin
`), 0o644)

	// TargetPlug：导出 echo 与 chain（chain 会递归调用自己，验证深度上限 4 拦截）
	targetDir := filepath.Join(pluginsDir, "TargetPlug")
	_ = os.MkdirAll(targetDir, 0o755)
	targetSrc := `package main

import (
	"context"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type target struct {
	host *pluginsdk.HostClient
}

func (p *target) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:  1,
		Runtime:     "binary",
		ID:          "TargetPlug",
		Version:     "1.0.0",
		Binary:      "target",
		Exports:     []string{"echo", "chain"},
		Permissions: []string{pluginsdk.PluginCallPermission("TargetPlug")},
	}
}
func (p *target) Init(_ context.Context, host *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.host = host
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}
func (p *target) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/echo":
		return pluginsdk.OK(map[string]any{"caller": req.CallerPlugin, "depth": req.CallDepth})
	case "/secret":
		return pluginsdk.OK(map[string]any{"secret": "should-never-be-reachable"})
	case "/chain":
		var out map[string]any
		if err := p.host.CallPlugin(ctx, "TargetPlug", "chain", map[string]any{}, &out); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(out)
	}
	return nil
}
func (p *target) Stop(_ context.Context) error { return nil }
func main() { _ = pluginsdk.Serve(&target{}) }
`
	buildTempGoPlugin(t, repoRoot, targetSrc, filepath.Join(targetDir, "target"))
	_ = os.WriteFile(filepath.Join(targetDir, "manifest.yaml"), []byte(`api_version: 1
runtime: binary
id: TargetPlug
name: RPC目标插件
version: 1.0.0
binary: target
exports:
  - echo
  - chain
permissions:
  - plugin:call:TargetPlug
`), 0o644)

	// MissingDepPlug：声明不存在的外部依赖二进制
	missDir := filepath.Join(pluginsDir, "MissingDepPlug")
	_ = os.MkdirAll(missDir, 0o755)
	_ = os.WriteFile(filepath.Join(missDir, "dummy"), []byte("x"), 0o755)
	_ = os.WriteFile(filepath.Join(missDir, "manifest.yaml"), []byte(`api_version: 1
runtime: binary
id: MissingDepPlug
name: 缺失依赖测试插件
version: 1.0.0
binary: dummy
requires:
  binaries:
    - definitely_missing_tool_xyz_999
`), 0o644)

	bus := eventbus.New(64)
	defer bus.Close()

	storageMock := &mockStorage{}
	refreshMock := &mockRefresh{}
	histMock := &mockTransferHist{
		items: []pluginsdk.TransferHistoryEntry{
			{ID: 101, SrcPath: "/dl/a.mkv", DestPath: filepath.Join(libRoot, "Movies/a.mkv"), Status: true},
		},
	}

	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir:  pluginsDir,
		ConfigDir:   configDir,
		CoreVersion: "v2.0.0-go",
	}, pluginhost.Capabilities{
		EventBus:           bus,
		Events:             bus,
		Directories:        &mockDirectories{dirs: []pluginsdk.DirectoryMapping{{Name: "主库", Storage: "local", LibraryStorage: "local", LibraryPath: libRoot, StrmPath: strmRoot}}},
		Storage:            storageMock,
		MediaRecognize:     mockRecognize{},
		Metadata:           mockMetadata{},
		TransferHistory:    histMock,
		Sites:              mockSites{},
		MediaServerRefresh: refreshMock,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}

	// 验证 B3 启动清理 24 小时前临时文件，保留新临时文件
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("超过 24 小时的临时文件应在宿主启动时清理")
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("24 小时内的新临时文件不应被误删")
	}

	// 授权 HyrulePlug 与 TargetPlug 全部已声明权限
	hyruleDet := mgr.GetPluginDetail("HyrulePlug")
	if _, err := mgr.UpdatePluginGrants(ctx, "HyrulePlug", hyruleDet.Permissions, "admin"); err != nil {
		t.Fatal(err)
	}
	targetDet := mgr.GetPluginDetail("TargetPlug")
	if _, err := mgr.UpdatePluginGrants(ctx, "TargetPlug", targetDet.Permissions, "admin"); err != nil {
		t.Fatal(err)
	}

	// -------- 1. B2 依赖缺失与私有 bin/ 注入验证 --------
	missDet := mgr.GetPluginDetail("MissingDepPlug")
	if missDet == nil || missDet.State != pluginhost.StateMissingDeps || len(missDet.MissingBinaries) != 1 || !strings.Contains(missDet.LastError, "依赖缺失") {
		t.Fatalf("缺失二进制依赖状态异常: %+v", missDet)
	}

	_, envBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/env", http.MethodGet, nil, nil)
	if err != nil || !strings.Contains(string(envBody), "mycustombin") || !strings.Contains(string(envBody), "v2.0.0-go") || !strings.Contains(string(envBody), "plugin_data") {
		t.Fatalf("B2/B3 环境变量注入异常: %v %s", err, string(envBody))
	}

	// -------- 2. B storage:write 全部安全拦截 + 合法写入 --------
	writeCases := []struct {
		name    string
		payload map[string]any
		wantOK  bool
	}{
		{"拒绝 .. 穿越", map[string]any{"target": "library_local", "path": libRoot + "/../outside_secret/evil.srt", "content": "hi"}, false},
		{"拒绝非白名单扩展名 .sh", map[string]any{"target": "library_local", "path": filepath.Join(libRoot, "Movies/evil.sh"), "content": "#!/bin/sh"}, false},
		{"拒绝非白名单扩展名 .mkv", map[string]any{"target": "library_local", "path": filepath.Join(libRoot, "Movies/fake.mkv"), "content": "x"}, false},
		{"拒绝媒体库根外路径", map[string]any{"target": "library_local", "path": filepath.Join(outsideRoot, "escape.srt"), "content": "hi"}, false},
		{"拒绝通过符号链接逃逸根外", map[string]any{"target": "library_local", "path": filepath.Join(libRoot, "escape_link/escape.srt"), "content": "hi"}, false},
		{"拒绝非法 target", map[string]any{"target": "host_root", "path": filepath.Join(libRoot, "Movies/a.srt"), "content": "hi"}, false},
		{"允许合法 .ass 写入 library_local", map[string]any{"target": "library_local", "path": filepath.Join(libRoot, "Movies/sample.zh.ass"), "content": "[Script Info]\nTitle: OK"}, true},
		{"允许合法 .srt 写入 strm_dir", map[string]any{"target": "strm_dir", "path": filepath.Join(strmRoot, "Show/S01E01.srt"), "content": "1\n00:00:01,000 --> 00:00:02,000\n你好"}, true},
		{"允许合法 .nfo 写入 cloud", map[string]any{"target": "cloud", "storage": "u115", "path": "/Media/Movies/movie.nfo", "content": "<movie/>"}, true},
	}
	for _, tc := range writeCases {
		raw, _ := json.Marshal(tc.payload)
		_, respRaw, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/write", http.MethodPost, raw, nil)
		if err != nil {
			t.Fatalf("用例 [%s] 调用异常: %v", tc.name, err)
		}
		var apiRes pluginsdk.APIResponse
		_ = json.Unmarshal(respRaw, &apiRes)
		if apiRes.Success != tc.wantOK {
			t.Errorf("用例 [%s] 期望 success=%v，实际=%v (body=%s)", tc.name, tc.wantOK, apiRes.Success, string(respRaw))
		}
	}
	if rawAss, err := os.ReadFile(filepath.Join(libRoot, "Movies/sample.zh.ass")); err != nil || !strings.Contains(string(rawAss), "Title: OK") {
		t.Fatalf("合法字幕未正确落盘: %v", err)
	}
	if len(storageMock.cloudWrites) != 1 {
		t.Fatalf("cloud 写入未路由到 StorageGateway: %d", len(storageMock.cloudWrites))
	}
	// 超过 20 MB 写入必须被拒绝（413）
	_, bigResp, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/write-oversize", http.MethodPost, nil, map[string]string{"path": filepath.Join(libRoot, "Movies/huge.srt")})
	if err != nil || strings.Contains(string(bigResp), `"success":true`) || !strings.Contains(string(bigResp), "413") {
		t.Fatalf("超过 20MB 的 storage:write 必须返回 413 被拦截: err=%v body=%s", err, string(bigResp))
	}

	// -------- 3. B storage:read Range 206 & 115 短时 URL & storage/list --------
	_, rngBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/read-range", http.MethodGet, nil, map[string]string{"path": sampleMedia})
	if err != nil || !strings.Contains(string(rngBody), `"status":206`) || !strings.Contains(string(rngBody), `"data":"ABCDEFGHIJ"`) {
		t.Fatalf("本地 Range 读取失败: %v %s", err, string(rngBody))
	}
	_, outListBody, _, _ := mgr.InvokeAction(ctx, "HyrulePlug", "/list-dir", http.MethodGet, nil, map[string]string{"path": outsideRoot})
	if strings.Contains(string(outListBody), `"success":true`) {
		t.Fatalf("媒体库根外 storage/list 必须被拦截: %s", string(outListBody))
	}
	_, u115Body, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/read-115-url", http.MethodGet, nil, nil)
	if err != nil || !strings.Contains(string(u115Body), "neo-warp") || strings.Contains(strings.ToLower(string(u115Body)), "cookie") {
		t.Fatalf("115 短时 Range 流 URL 响应异常: %v %s", err, string(u115Body))
	}

	// -------- 4. B site:read 严禁含任何凭据字段 + recognize + tmdb + mediaserver/refresh --------
	_, sitesBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/sites-raw", http.MethodGet, nil, nil)
	if err != nil || !strings.Contains(string(sitesBody), "pta.example.org") {
		t.Fatalf("sites 读取失败: %v %s", err, string(sitesBody))
	}
	lowerSites := strings.ToLower(string(sitesBody))
	for _, forbidden := range []string{"cookie", "passkey", "token", "proxy", "user_agent", "ua"} {
		if strings.Contains(lowerSites, `"`+forbidden+`"`) {
			t.Fatalf("site:read 响应严禁包含凭据字段 %q: %s", forbidden, string(sitesBody))
		}
	}
	if _, recBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/recognize", http.MethodPost, nil, nil); err != nil || !strings.Contains(string(recBody), "三体") {
		t.Fatalf("media/recognize 失败: %v %s", err, string(recBody))
	}
	if _, tmdbBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/tmdb", http.MethodGet, nil, nil); err != nil || !strings.Contains(string(tmdbBody), "沙丘2") {
		t.Fatalf("metadata/tmdb 失败: %v %s", err, string(tmdbBody))
	}
	if _, refBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/refresh", http.MethodPost, nil, nil); err != nil || !strings.Contains(string(refBody), `"success":true`) || len(refreshMock.reqs) != 1 {
		t.Fatalf("mediaserver/refresh 失败: %v %s", err, string(refBody))
	}

	// -------- 5. B1 异步事件扇出 + 重启期间漏事件经 since_id 游标补拉 --------
	bus.Publish(ctx, domain.EventTransferComplete, map[string]any{
		"transfer_id": int64(101),
		"dest_path":   filepath.Join(libRoot, "Movies/a.mkv"),
		"title":       "沙丘2",
		"tmdb_id":     693134,
	})
	receivedEv := false
	for i := 0; i < 40; i++ {
		_, evBody, _, _ := mgr.InvokeAction(ctx, "HyrulePlug", "/events", http.MethodGet, nil, nil)
		if strings.Contains(string(evBody), `"primary_key":"101"`) && strings.Contains(string(evBody), `"seq":`) {
			receivedEv = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !receivedEv {
		t.Fatalf("插件未通过 L1 EventBus 收到 transfer.complete 事件")
	}

	// 停止插件，期间发生 102、103 两次整理 -> 重启后通过 since_id=101 补拉
	if err := mgr.StopPlugin(ctx, "HyrulePlug"); err != nil {
		t.Fatal(err)
	}
	histMock.mu.Lock()
	histMock.items = append(histMock.items,
		pluginsdk.TransferHistoryEntry{ID: 102, DestPath: "/lib/Movies/b.mkv", Status: true},
		pluginsdk.TransferHistoryEntry{ID: 103, DestPath: "/lib/Movies/c.mkv", Status: true},
	)
	histMock.mu.Unlock()
	bus.Publish(ctx, domain.EventTransferComplete, map[string]any{"transfer_id": int64(102)})

	if err := mgr.StartPlugin(ctx, "HyrulePlug"); err != nil {
		t.Fatal(err)
	}
	_, bfBody, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/backfill", http.MethodPost, []byte(`{"since_id":101}`), nil)
	if err != nil || !strings.Contains(string(bfBody), `"id":102`) || !strings.Contains(string(bfBody), `"id":103`) || !strings.Contains(string(bfBody), `"last_id":103`) {
		t.Fatalf("since_id 游标补拉失败: %v %s", err, string(bfBody))
	}

	// -------- 6. B 跨插件 RPC：导出白名单 + X-MP-Caller-Plugin + 未导出拒绝 + 深度上限 4 拦截 --------
	_, rpcOK, _, err := mgr.InvokeAction(ctx, "HyrulePlug", "/rpc", http.MethodPost, []byte(`{"target":"TargetPlug","action":"echo"}`), nil)
	if err != nil || !strings.Contains(string(rpcOK), `"caller":"HyrulePlug"`) || !strings.Contains(string(rpcOK), `"depth":1`) {
		t.Fatalf("合法跨插件 RPC 调用失败: %v %s", err, string(rpcOK))
	}
	_, rpcUnexported, _, _ := mgr.InvokeAction(ctx, "HyrulePlug", "/rpc", http.MethodPost, []byte(`{"target":"TargetPlug","action":"secret"}`), nil)
	if strings.Contains(string(rpcUnexported), "should-never-be-reachable") || !strings.Contains(string(rpcUnexported), "未在 exports 中导出") {
		t.Fatalf("未导出动作必须被 403 拒绝: %s", string(rpcUnexported))
	}
	_, rpcDeep, _, _ := mgr.InvokeAction(ctx, "HyrulePlug", "/rpc", http.MethodPost, []byte(`{"target":"TargetPlug","action":"chain"}`), nil)
	if !strings.Contains(string(rpcDeep), "深度超过上限") {
		t.Fatalf("跨插件递归调用超过深度上限 4 必须被拦截: %s", string(rpcDeep))
	}
}
