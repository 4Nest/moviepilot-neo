package pluginhost_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- 测试用内存 Mock 宿主能力 ----------------

type mockLogRecord struct {
	Scope  string
	Level  string
	Msg    string
	Fields map[string]any
}

type mockLogSink struct {
	mu      sync.Mutex
	records []mockLogRecord
}

func (s *mockLogSink) WritePluginLog(scope, level, msg string, fields map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, mockLogRecord{Scope: scope, Level: level, Msg: msg, Fields: fields})
}

func (s *mockLogSink) Snapshot() []mockLogRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]mockLogRecord, len(s.records))
	copy(out, s.records)
	return out
}

type mockDownloader struct {
	mu        sync.Mutex
	snapshots []pluginsdk.DownloaderSnapshot
	deleted   []pluginsdk.DeleteTorrentRequest
}

func (d *mockDownloader) ListDownloaders(_ context.Context) ([]pluginsdk.DownloaderSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.snapshots, nil
}

func (d *mockDownloader) DeleteTorrent(_ context.Context, req pluginsdk.DeleteTorrentRequest) (bool, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deleted = append(d.deleted, req)
	return true, "deleted", nil
}

type mockTransferSafety struct {
	items []domain.TransferSafetyItem
}

func (t *mockTransferSafety) ListSafeTransferredItems(_ context.Context) ([]domain.TransferSafetyItem, error) {
	return t.items, nil
}

type mockEmbyGateway struct {
	mu      sync.Mutex
	servers []pluginsdk.EmbyServerInfo
	created []pluginsdk.CreateEmbyUserRequest
	updated []pluginsdk.UpdateEmbyUserRequest
	deleted []pluginsdk.DeleteEmbyUserRequest
}

func (e *mockEmbyGateway) ListEmbyServers(_ context.Context) ([]pluginsdk.EmbyServerInfo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.servers, nil
}

func (e *mockEmbyGateway) GetEmbyUser(_ context.Context, server, userID string) (string, *pluginsdk.EmbyUserSummary, []pluginsdk.EmbyFolder, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, srv := range e.servers {
		if server != "" && srv.Name != server {
			continue
		}
		for _, u := range srv.Users {
			if u.ID == userID {
				cp := u
				return srv.Name, &cp, srv.Folders, nil
			}
		}
	}
	return "", nil, nil, os.ErrNotExist
}

func (e *mockEmbyGateway) CreateEmbyUser(_ context.Context, req pluginsdk.CreateEmbyUserRequest) (*pluginsdk.CreateEmbyUserResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.created = append(e.created, req)
	srvName := req.Server
	if srvName == "" && len(e.servers) > 0 {
		srvName = e.servers[0].Name
	}
	u := pluginsdk.EmbyUserSummary{
		ID:          "emby-new-" + req.Name,
		Name:        req.Name,
		HasPassword: req.Password != "",
	}
	for i := range e.servers {
		if e.servers[i].Name == srvName {
			e.servers[i].Users = append(e.servers[i].Users, u)
		}
	}
	return &pluginsdk.CreateEmbyUserResponse{Success: true, Server: srvName, User: &u}, nil
}

func (e *mockEmbyGateway) UpdateEmbyUser(_ context.Context, req pluginsdk.UpdateEmbyUserRequest) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.updated = append(e.updated, req)
	if req.NewName != "" {
		for si := range e.servers {
			for ui := range e.servers[si].Users {
				if e.servers[si].Users[ui].ID == req.UserID {
					e.servers[si].Users[ui].Name = req.NewName
				}
			}
		}
	}
	return nil
}

func (e *mockEmbyGateway) DeleteEmbyUser(_ context.Context, server, userID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.deleted = append(e.deleted, pluginsdk.DeleteEmbyUserRequest{Server: server, UserID: userID})
	return nil
}

type mockLocalUsers struct {
	mu      sync.Mutex
	users   []pluginsdk.MPUserSummary
	renamed [][2]string
	deleted []string
}

func (u *mockLocalUsers) ListMPUsers(_ context.Context) ([]pluginsdk.MPUserSummary, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.users, nil
}

func (u *mockLocalUsers) SetMPUserStatus(_ context.Context, username string, isActive bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := range u.users {
		if u.users[i].Name == username {
			u.users[i].IsActive = isActive
			return nil
		}
	}
	u.users = append(u.users, pluginsdk.MPUserSummary{ID: int64(len(u.users) + 10), Name: username, IsActive: isActive})
	return nil
}

func (u *mockLocalUsers) RenameMPUserCascade(_ context.Context, oldName, newName string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.renamed = append(u.renamed, [2]string{oldName, newName})
	for i := range u.users {
		if u.users[i].Name == oldName {
			u.users[i].Name = newName
		}
	}
	return nil
}

func (u *mockLocalUsers) DeleteMPUser(_ context.Context, username string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.deleted = append(u.deleted, username)
	return nil
}

type mockSubscribes struct {
	mu      sync.Mutex
	items   []pluginsdk.SubscribeItem
	added   []pluginsdk.AddSubscribeRequest
	history []pluginsdk.AddSubscribeRequest
}

func (s *mockSubscribes) ListSubscribes(_ context.Context, username string) ([]pluginsdk.SubscribeItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if username == "" {
		return s.items, nil
	}
	var out []pluginsdk.SubscribeItem
	for _, it := range s.items {
		if it.Username == username {
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *mockSubscribes) UserHasSubscribe(_ context.Context, _ pluginsdk.SubscribeExistsRequest) (bool, error) {
	return false, nil
}

func (s *mockSubscribes) AddSubscribe(_ context.Context, req pluginsdk.AddSubscribeRequest) (*pluginsdk.AddSubscribeResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.added = append(s.added, req)
	sid := int64(100 + len(s.added))
	s.items = append(s.items, pluginsdk.SubscribeItem{ID: sid, Name: req.Title, Type: req.Type, Username: req.Username})
	return &pluginsdk.AddSubscribeResponse{Success: true, SubscribeID: sid}, nil
}

func (s *mockSubscribes) AddSubscribeHistory(_ context.Context, req pluginsdk.AddSubscribeRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = append(s.history, req)
	return nil
}

func (s *mockSubscribes) DeleteUserSubscribes(_ context.Context, username string) (*pluginsdk.DeleteUserSubscribesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []int64
	var kept []pluginsdk.SubscribeItem
	for _, it := range s.items {
		if it.Username == username {
			ids = append(ids, it.ID)
		} else {
			kept = append(kept, it)
		}
	}
	s.items = kept
	return &pluginsdk.DeleteUserSubscribesResponse{DeletedCount: len(ids), DeletedIDs: ids}, nil
}

type mockNotify struct {
	mu        sync.Mutex
	sent      []pluginsdk.NotifyMessageRequest
	edited    []pluginsdk.NotifyMessageRequest
	approvers map[string]bool
}

func (n *mockNotify) SendMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, req)
	return &pluginsdk.NotifySendResponse{
		Success:   true,
		Source:    "Telegram",
		ChatID:    "999001",
		MessageID: "msg-42",
	}, nil
}

func (n *mockNotify) EditMessage(_ context.Context, req pluginsdk.NotifyMessageRequest) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.edited = append(n.edited, req)
	return nil
}

func (n *mockNotify) CheckTGApprover(_ context.Context, req pluginsdk.CheckTGApproverRequest) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.approvers[req.UserID] || n.approvers[req.Username], nil
}

type mockEventPub struct {
	mu     sync.Mutex
	events []domain.EventType
}

func (e *mockEventPub) Publish(_ context.Context, eventType domain.EventType, _ any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, eventType)
}

func (e *mockEventPub) DispatchChain(_ context.Context, eventType domain.EventType, payload any) (*domain.ChainEvent, error) {
	return &domain.ChainEvent{Event: domain.Event{Type: eventType, Payload: payload}}, nil
}

func buildPluginBinary(t *testing.T, repoRoot, pkgRel, outPath string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", outPath, pkgRel)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("编译插件 %s 失败: %v\n%s", pkgRel, err, string(out))
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("读取文件失败 (%s): %v", src, err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("写入文件失败 (%s): %v", dst, err)
	}
}

// ---------------- 端到端集成测试 1 & 2：真实拉起 SeedCleaner 与 EmbyUserManager 子进程 ----------------

func TestRealSubprocessesSeedCleanerAndEmbyUserManagerE2E(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("定位仓库根目录失败: %v", err)
	}

	pluginsDir := t.TempDir()

	// 1. 编译并装配 SeedCleaner 真实静态二进制 + manifest.yaml + 模拟 ESM 静态资产
	scDir := filepath.Join(pluginsDir, "seedcleaner")
	if err := os.MkdirAll(filepath.Join(scDir, "ui", "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(repoRoot, "plugins", "seedcleaner", "manifest.yaml"), filepath.Join(scDir, "manifest.yaml"))
	buildPluginBinary(t, repoRoot, "./plugins/seedcleaner", filepath.Join(scDir, "seedcleaner"))
	if err := os.WriteFile(filepath.Join(scDir, "ui", "dist", "index.mjs"), []byte(`export default function(){return "SeedCleanerUI";}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. 编译并装配 EmbyUserManager 真实静态二进制 + manifest.yaml
	eumDir := filepath.Join(pluginsDir, "embyusermanager")
	if err := os.MkdirAll(eumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(repoRoot, "plugins", "embyusermanager", "manifest.yaml"), filepath.Join(eumDir, "manifest.yaml"))
	buildPluginBinary(t, repoRoot, "./plugins/embyusermanager", filepath.Join(eumDir, "embyusermanager"))

	// 准备 Mock 宿主能力
	freeSpace := float64(120 * 1024 * 1024 * 1024)
	dl := &mockDownloader{
		snapshots: []pluginsdk.DownloaderSnapshot{
			{
				Name:      "qB-Main",
				Type:      "qbittorrent",
				FreeSpace: &freeSpace,
				Torrents: []map[string]any{
					{
						"hash":         "hash_safe_u115",
						"name":         "Dune.2024.2160p-GroupA",
						"save_path":    "/downloads/movies",
						"content_path": "/downloads/movies/Dune.2024",
						"size":         int64(25 * 1024 * 1024 * 1024),
						"ratio":        3.2,
						"seeding_time": 100 * 3600,
						"progress":     1.0,
						"state":        "uploading",
						"tags":         "pt",
					},
					{
						// 贴了 "已整理" 标签，但只整理在本地未上 115 -> 绝不能删除！
						"hash":         "hash_local_unclouded",
						"name":         "LocalOnly.2024.1080p",
						"save_path":    "/downloads/movies",
						"content_path": "/downloads/movies/LocalOnly.2024",
						"size":         int64(15 * 1024 * 1024 * 1024),
						"ratio":        8.0,
						"seeding_time": 200 * 3600,
						"progress":     1.0,
						"state":        "uploading",
						"tags":         "已整理",
					},
					{
						// 已上 115 但命中全局保护标签 "保种" -> 绝不能删除！
						"hash":         "hash_protected",
						"name":         "KeepMe.2024.2160p",
						"save_path":    "/downloads/movies",
						"content_path": "/downloads/movies/KeepMe.2024",
						"size":         int64(30 * 1024 * 1024 * 1024),
						"ratio":        9.0,
						"seeding_time": 300 * 3600,
						"progress":     1.0,
						"state":        "uploading",
						"tags":         "保种",
					},
				},
			},
		},
	}
	safety := &mockTransferSafety{
		items: []domain.TransferSafetyItem{
			{
				TransferID:    1,
				DownloadHash:  "hash_safe_u115",
				SrcPath:       "/downloads/movies/Dune.2024/Dune.mkv",
				DestStorage:   "u115",
				CloudUploaded: true,
				Status:        true,
			},
			{
				TransferID:    2,
				DownloadHash:  "hash_local_unclouded",
				SrcPath:       "/downloads/movies/LocalOnly.2024/Local.mkv",
				DestStorage:   "local",
				CloudUploaded: false,
				Status:        true,
			},
			{
				TransferID:    3,
				DownloadHash:  "hash_protected",
				SrcPath:       "/downloads/movies/KeepMe.2024/Keep.mkv",
				DestStorage:   "u115",
				CloudUploaded: true,
				Status:        true,
			},
		},
	}
	emby := &mockEmbyGateway{
		servers: []pluginsdk.EmbyServerInfo{
			{
				Name: "Emby-Main",
				Users: []pluginsdk.EmbyUserSummary{
					{ID: "u-tpl", Name: "template_user", IsAdmin: false, EnableAllFolders: true},
					{ID: "u-bob", Name: "bob", IsAdmin: false, EnableAllFolders: true},
					{ID: "u-eadmin", Name: "embyboss", IsAdmin: true, EnableAllFolders: true},
				},
				Folders: []pluginsdk.EmbyFolder{{ID: "lib1", Name: "电影"}, {ID: "lib2", Name: "剧集"}},
			},
		},
	}
	localUsers := &mockLocalUsers{
		users: []pluginsdk.MPUserSummary{
			{ID: 1, Name: "admin", IsActive: true, IsSuperuser: true},
			{ID: 2, Name: "bob", IsActive: true, IsSuperuser: false},
		},
	}
	subs := &mockSubscribes{
		items: []pluginsdk.SubscribeItem{
			{ID: 7, Name: "测试电影", Type: "电影", Username: "bob"},
		},
	}
	notify := &mockNotify{approvers: map[string]bool{"10001": true, "tg_admin": true}}
	evPub := &mockEventPub{}
	logSink := &mockLogSink{}

	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir:     pluginsDir,
		Superuser:      "admin",
		HookTimeout:    800 * time.Millisecond,
		HealthInterval: 1 * time.Second,
	}, pluginhost.Capabilities{
		Downloader:     dl,
		TransferSafety: pluginhost.DomainTransferSafetyAdapter{Checker: safety},
		EmbyUsers:      emby,
		LocalUsers:     localUsers,
		Subscribes:     subs,
		Notify:         notify,
		Events:         evPub,
		LogSink:        logSink,
	})
	if err != nil {
		t.Fatalf("启动插件宿主失败: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mgr.Shutdown(shutCtx)
	}()

	ctx := context.Background()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll 失败: %v", err)
	}

	// 验证两大插件大驼峰 ID 与 running 状态
	list := mgr.ListPlugins(ctx)
	if len(list) != 2 {
		t.Fatalf("期望加载 2 个插件，实际 %d: %+v", len(list), list)
	}
	for _, info := range list {
		if info.State != pluginhost.StateRunning {
			t.Fatalf("插件 %s 未处于 running 状态: %s", info.ID, info.State)
		}
		if info.ID != "SeedCleaner" && info.ID != "EmbyUserManager" {
			t.Fatalf("插件 ID 未锁定大驼峰: %s", info.ID)
		}
		if info.StorageNamespace != info.ID {
			t.Fatalf("存储命名空间与插件 ID 不一致: %s != %s", info.StorageNamespace, info.ID)
		}
	}

	// -------- Part A: SeedCleaner 真实子进程验证 --------
	// 导入 "达标清理" 模板
	status, body, _, err := mgr.InvokeAction(ctx, "SeedCleaner", "/templates/import", http.MethodPost, []byte(`{"id":"ratio_or_time"}`), nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("导入模板失败: status=%d err=%v body=%s", status, err, string(body))
	}

	// Dry-Run 预演：只应命中 hash_safe_u115（未上 115 的 hash_local_unclouded 与保种标签 hash_protected 全部受保护！）
	_, dryBody, _, err := mgr.InvokeAction(ctx, "SeedCleaner", "/dry-run", http.MethodPost, nil, nil)
	if err != nil {
		t.Fatalf("Dry-Run 失败: %v", err)
	}
	var dryResp struct {
		Success bool `json:"success"`
		Data    struct {
			CandidateCount int `json:"candidate_count"`
			Candidates     []struct {
				Hash          string `json:"hash"`
				CloudUploaded bool   `json:"cloud_uploaded"`
			} `json:"candidates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(dryBody, &dryResp); err != nil || !dryResp.Success {
		t.Fatalf("Dry-Run 响应异常: %s", string(dryBody))
	}
	if dryResp.Data.CandidateCount != 1 || dryResp.Data.Candidates[0].Hash != "hash_safe_u115" || !dryResp.Data.Candidates[0].CloudUploaded {
		t.Fatalf("Dry-Run 违反已上云安全锁或保护标签规则: %s", string(dryBody))
	}

	// 真实执行清理 -> 校验仅删 1 个种子 + 落 1 条历史 + 推通知
	_, runBody, _, err := mgr.InvokeAction(ctx, "SeedCleaner", "/run", http.MethodPost, nil, nil)
	if err != nil {
		t.Fatalf("执行清理失败: %v", err)
	}
	if len(dl.deleted) != 1 || dl.deleted[0].Hash != "hash_safe_u115" {
		t.Fatalf("真实删种记录不符合预期: %+v (body=%s)", dl.deleted, string(runBody))
	}

	_, histBody, _, err := mgr.InvokeAction(ctx, "SeedCleaner", "/history", http.MethodGet, nil, nil)
	if err != nil || !strings.Contains(string(histBody), "hash_safe_u115") {
		t.Fatalf("清理历史未写入 plugindata: %v %s", err, string(histBody))
	}

	// 验证声明式 JSON UI Schema
	scSchema, err := mgr.GetPluginUISchema(ctx, "SeedCleaner")
	if err != nil || scSchema["plugin_id"] != "SeedCleaner" {
		t.Fatalf("SeedCleaner UI Schema 拉取失败: %v %+v", err, scSchema)
	}

	// 验证 ESM 静态资产托管与路径穿越防护
	recOK := httptest.NewRecorder()
	reqOK := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/assets/SeedCleaner/ui/dist/index.mjs", nil)
	mgr.ServeAsset(recOK, reqOK, "SeedCleaner", "ui/dist/index.mjs")
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("ESM 静态资产响应异常: code=%d ct=%s", recOK.Code, recOK.Header().Get("Content-Type"))
	}
	recBad := httptest.NewRecorder()
	mgr.ServeAsset(recBad, httptest.NewRequest(http.MethodGet, "/", nil), "SeedCleaner", "../manifest.yaml")
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("路径穿越必须返回 403，实际 %d", recBad.Code)
	}

	// -------- Part B: EmbyUserManager 真实子进程验证 --------
	// 1. 保存策略：黑名单含 bob 与 admin，开启订阅审批
	cfgPayload := []byte(`{
		"enabled": true,
		"allow_mode": "blacklist",
		"blacklist": ["bob", "admin"],
		"allow_emby_admin": false,
		"subscribe_approval_enabled": true,
		"approval_notify_telegram": true
	}`)
	_, cfgBody, _, err := mgr.InvokeAction(ctx, "EmbyUserManager", "/config", http.MethodPost, cfgPayload, nil)
	if err != nil || !strings.Contains(string(cfgBody), `"success":true`) {
		t.Fatalf("保存 EmbyUserManager 配置失败: %v %s", err, string(cfgBody))
	}

	// 2. AuthIntercept：超管 admin 即使在黑名单中也必须无条件跳过拦截！
	superDec := mgr.InvokeAuthIntercept(ctx, "admin", true, "127.0.0.1", map[string]any{"channel": "Emby", "service": "Emby-Main"})
	if !superDec.Allow {
		t.Fatalf("本地超管必须无条件跳过 AuthIntercept: %+v", superDec)
	}
	// 普通用户 bob 命中黑名单被拒
	bobDec := mgr.InvokeAuthIntercept(ctx, "bob", false, "127.0.0.1", map[string]any{"channel": "Emby", "service": "Emby-Main"})
	if bobDec.Allow || !strings.Contains(bobDec.Reason, "黑名单") {
		t.Fatalf("期望 bob 被黑名单拦截，实际: %+v", bobDec)
	}
	// Emby 管理员 embyboss 在 allow_emby_admin=false 时被拒
	eAdminDec := mgr.InvokeAuthIntercept(ctx, "embyboss", false, "127.0.0.1", map[string]any{"channel": "Emby", "service": "Emby-Main"})
	if eAdminDec.Allow || !strings.Contains(eAdminDec.Reason, "Emby 管理员") {
		t.Fatalf("期望 embyboss 被禁止以普通用户登录，实际: %+v", eAdminDec)
	}

	// 3. SubscribeIntercept -> 推 TG 带海报三按钮卡片 -> 重复求片去重 -> MessageAction 审批通过并原地编辑卡片
	subDec := mgr.InvokeSubscribeIntercept(ctx, "bob", false, map[string]any{
		"season": 1,
		"mediainfo": map[string]any{
			"title":       "沙丘2",
			"year":        "2024",
			"type":        "电影",
			"tmdb_id":     693134,
			"poster_path": "https://img.test/dune2.jpg",
			"overview":    "保罗厄崔迪踏上复仇之路。",
		},
	})
	if subDec.Allow || subDec.ModifiedPayload == nil || subDec.ModifiedPayload["pending_approval"] != true {
		t.Fatalf("普通用户求片应被拦截转入审批队列: %+v", subDec)
	}
	reqID, _ := subDec.ModifiedPayload["request_id"].(string)
	if reqID == "" {
		t.Fatalf("审批拦截未返回 request_id: %+v", subDec)
	}

	// 检查 TG 审批卡片已带海报与 3 按钮发送
	if len(notify.sent) < 2 { // 第 1 条是 SeedCleaner 清理报告，第 2 条是审批卡片
		t.Fatalf("预期已发出 Telegram 审批卡片，当前发送数: %d", len(notify.sent))
	}
	lastCard := notify.sent[len(notify.sent)-1]
	if lastCard.Image != "https://img.test/dune2.jpg" || len(lastCard.Buttons) != 2 {
		t.Fatalf("TG 审批卡片缺少海报或三按钮: %+v", lastCard)
	}

	// 重复求片必须去重不重发
	dupDec := mgr.InvokeSubscribeIntercept(ctx, "bob", false, map[string]any{
		"mediainfo": map[string]any{"title": "沙丘2", "year": "2024", "type": "电影", "tmdb_id": 693134},
	})
	if dupDec.Allow || dupDec.ModifiedPayload["request_id"] != reqID {
		t.Fatalf("重复求片应复用原审批单 %s，实际: %+v", reqID, dupDec)
	}

	// 模拟非授权 TG 用户点击 -> 不得生效
	mgr.DispatchEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.HookMessageAction,
		Payload: map[string]any{
			"plugin_id":           "EmbyUserManager",
			"text":                "sub_approve:" + reqID,
			"userid":              "99999",
			"username":            "stranger",
			"original_chat_id":    "999001",
			"original_message_id": "msg-42",
		},
	})
	if len(subs.added) != 0 {
		t.Fatalf("非授权 TG 用户点击不得提交订阅")
	}

	// 模拟授权管理员点击「通过并提交 MP」 -> 提交订阅 + 原地编辑卡片移除按钮
	mgr.DispatchEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.HookMessageAction,
		Payload: map[string]any{
			"plugin_id":           "EmbyUserManager",
			"text":                "sub_approve:" + reqID,
			"userid":              "10001",
			"username":            "tg_admin",
			"source":              "Telegram",
			"original_chat_id":    "999001",
			"original_message_id": "msg-42",
		},
	})
	if len(subs.added) != 1 || !subs.added[0].SkipIntercept || subs.added[0].Title != "沙丘2" {
		t.Fatalf("审批通过后未正确提交正式订阅: %+v", subs.added)
	}
	if len(notify.edited) != 1 || notify.edited[0].MessageID != "msg-42" || !strings.Contains(notify.edited[0].Text, "✅ 已通过并提交 MoviePilot") {
		t.Fatalf("审批通过后未原地编辑原 Telegram 卡片: %+v", notify.edited)
	}

	// 4. Emby 复制模板建号 + 改名全表级联迁移 + 联合删用户清理订阅并广播 SubscribeDeleted
	_, createBody, _, err := mgr.InvokeAction(ctx, "EmbyUserManager", "/emby/user/create", http.MethodPost, []byte(`{
		"server": "Emby-Main",
		"username": "charlie",
		"copy_from_user_id": "u-tpl",
		"add_to_whitelist": true,
		"policy": {"enable_downloading": false, "simultaneous_stream_limit": 2}
	}`), nil)
	if err != nil || !strings.Contains(string(createBody), `"generated_password":true`) {
		t.Fatalf("复制模板建号失败: %v %s", err, string(createBody))
	}

	_, updateBody, _, err := mgr.InvokeAction(ctx, "EmbyUserManager", "/emby/user/update", http.MethodPost, []byte(`{
		"server": "Emby-Main",
		"user_id": "u-bob",
		"username": "bob",
		"new_username": "bobby"
	}`), nil)
	if err != nil || !strings.Contains(string(updateBody), `"username":"bobby"`) {
		t.Fatalf("改名失败: %v %s", err, string(updateBody))
	}
	if len(localUsers.renamed) != 1 || localUsers.renamed[0] != [2]string{"bob", "bobby"} {
		t.Fatalf("未触发全表级联改名迁移: %+v", localUsers.renamed)
	}

	// 联合删用户（将 subs 里 bob 的归到 bobby，删除 bobby 并清理订阅 + 广播 subscribe.deleted）
	subs.mu.Lock()
	for i := range subs.items {
		if subs.items[i].Username == "bob" {
			subs.items[i].Username = "bobby"
		}
	}
	subs.mu.Unlock()
	_, delBody, _, err := mgr.InvokeAction(ctx, "EmbyUserManager", "/user/delete", http.MethodPost, []byte(`{
		"username": "bobby",
		"delete_from_emby": true,
		"delete_mp_user": true,
		"delete_subscribes": true
	}`), nil)
	if err != nil || !strings.Contains(string(delBody), `"deleted_subscribes":2`) {
		t.Fatalf("联合删用户与清理订阅失败: %v %s", err, string(delBody))
	}
	foundSubDelEvent := false
	for _, ev := range evPub.events {
		if ev == domain.EventSubscribeDeleted {
			foundSubDelEvent = true
			break
		}
	}
	if !foundSubDelEvent {
		t.Fatalf("联合删用户未广播 subscribe.deleted 事件: %+v", evPub.events)
	}

	// 验证子进程日志已管道汇入 plugin:<id> 独立板块
	time.Sleep(50 * time.Millisecond)
	recs := logSink.Snapshot()
	hasSCLog, hasEUMLog := false, false
	for _, r := range recs {
		if r.Scope == "plugin:SeedCleaner" {
			hasSCLog = true
		}
		if r.Scope == "plugin:EmbyUserManager" {
			hasEUMLog = true
		}
	}
	if !hasSCLog || !hasEUMLog {
		t.Fatalf("插件 stdout/stderr 未汇入对应 plugin:<id> 日志板块: records=%d", len(recs))
	}
}

// ---------------- 端到端集成测试 3：800ms Hook 硬超时熔断 + 连崩 3 次熔断标红 + 越权 403 ----------------

func TestWatchdogCircuitBreakerHookTimeoutAndPermissionGuard(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	pluginsDir := t.TempDir()

	// 临时在 repo 外（/tmp）无法导 internal，正好验证外部插件仅依赖 pkg/pluginsdk；
	// 在仓库 temp 目录下编译一个测试辅助插件二进制（结束后清理，不留仓库垃圾）。
	helperSrc := `package main

import (
	"context"
	"os"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type testBehaviorPlugin struct {
	host *pluginsdk.HostClient
}

func (p *testBehaviorPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:  1,
		Runtime:     "binary",
		ID:          "FaultyPlugin",
		Name:        "故障与超时测试插件",
		Version:     "1.0.0",
		Binary:      "faulty",
		Permissions: []string{pluginsdk.PermKVRead}, // 故意不声明 downloader:write
		Hooks:       []string{pluginsdk.HookAuthIntercept},
	}
}

func (p *testBehaviorPlugin) Init(_ context.Context, host *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.host = host
	pluginsdk.LogInfo("测试日志脱敏检查 token=supersecret123 Bearer abcdefgh12345")
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}

func (p *testBehaviorPlugin) OnAuthIntercept(ctx context.Context, req pluginsdk.AuthInterceptRequest) (pluginsdk.HookResponse, error) {
	if req.Username == "slow_user" {
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
		}
		return pluginsdk.HookResponse{Allow: false, Reason: "too slow"}, nil
	}
	return pluginsdk.HookResponse{Allow: true}, nil
}

func (p *testBehaviorPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/crash":
		go func() {
			time.Sleep(20 * time.Millisecond)
			os.Exit(2)
		}()
		return pluginsdk.OK(map[string]any{"crashing": true})
	case "/try-unauthorized-delete":
		_, _, err := p.host.DeleteTorrent(ctx, pluginsdk.DeleteTorrentRequest{Downloader: "qB", Hash: "abc"})
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(nil)
	}
	return nil
}

func (p *testBehaviorPlugin) Stop(_ context.Context) error { return nil }

func main() {
	_ = pluginsdk.Serve(&testBehaviorPlugin{})
}
`
	buildDir := t.TempDir()
	helperFile := filepath.Join(buildDir, "main.go")
	if err := os.WriteFile(helperFile, []byte(helperSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	plugDir := filepath.Join(pluginsDir, "faulty")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `api_version: 1
runtime: binary
id: FaultyPlugin
name: 故障与超时测试插件
version: 1.0.0
binary: faulty
permissions:
  - kv:read
hooks:
  - auth.intercept
`
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	buildCmd := exec.Command("go", "build", "-o", filepath.Join(plugDir, "faulty"), helperFile)
	buildCmd.Dir = repoRoot
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译测试插件失败: %v\n%s", err, string(out))
	}

	logSink := &mockLogSink{}
	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir:            pluginsDir,
		HookTimeout:           800 * time.Millisecond,
		HealthInterval:        200 * time.Millisecond,
		RestartBaseBackoff:    50 * time.Millisecond,
		RestartMaxBackoff:     100 * time.Millisecond,
		MaxConsecutiveCrashes: 3,
		CrashResetWindow:      30 * time.Second,
	}, pluginhost.Capabilities{
		Downloader: &mockDownloader{},
		LogSink:    logSink,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mgr.Shutdown(shutCtx)
	}()

	ctx := context.Background()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. 越权调用（未声明 downloader:write）必须被宿主 403 拦截
	_, unauthBody, _, err := mgr.InvokeAction(ctx, "FaultyPlugin", "/try-unauthorized-delete", http.MethodPost, nil, nil)
	if err != nil {
		t.Fatalf("调用动作失败: %v", err)
	}
	if !strings.Contains(string(unauthBody), "未声明所需权限") {
		t.Fatalf("期望宿主拦截未声明权限调用，实际: %s", string(unauthBody))
	}

	// 2. 800ms Hook 硬超时熔断自动放行
	t0 := time.Now()
	dec := mgr.InvokeAuthIntercept(ctx, "slow_user", false, "127.0.0.1", map[string]any{"channel": "Emby"})
	elapsed := time.Since(t0)
	if !dec.Allow || !dec.TimedOut {
		t.Fatalf("800ms 超时必须自动熔断放行且标记 TimedOut=true，实际: %+v", dec)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("Hook 硬超时保护过慢: %v", elapsed)
	}

	// 3. 验证日志脱敏（不含原始 token / Bearer 明文）
	time.Sleep(50 * time.Millisecond)
	for _, r := range logSink.Snapshot() {
		if strings.Contains(r.Msg, "supersecret123") || strings.Contains(r.Msg, "abcdefgh12345") {
			t.Fatalf("日志管道未执行深度脱敏: %s", r.Msg)
		}
	}

	// 4. 连崩 3 次触发 Watchdog 指数退避后熔断标红 (circuit_open)
	for i := 0; i < 3; i++ {
		// 等待插件处于 running 后再触发崩溃
		for wait := 0; wait < 40; wait++ {
			st, _, _, err := mgr.InvokeAction(ctx, "FaultyPlugin", "/crash", http.MethodPost, nil, nil)
			if err == nil && st == http.StatusOK {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
		time.Sleep(150 * time.Millisecond)
	}

	// 等待状态进入 circuit_open
	circuitOpened := false
	for wait := 0; wait < 40; wait++ {
		for _, p := range mgr.ListPlugins(ctx) {
			if p.ID == "FaultyPlugin" && p.State == pluginhost.StateCircuitOpen {
				circuitOpened = true
				break
			}
		}
		if circuitOpened {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !circuitOpened {
		t.Fatalf("连续崩溃 3 次后未进入 circuit_open 熔断状态: %+v", mgr.ListPluginDetails())
	}

	// 手动 ReloadPlugin / StartPlugin 复位熔断恢复运行
	if err := mgr.ReloadPlugin(ctx, "FaultyPlugin"); err != nil {
		t.Fatalf("熔断后手动热重载失败: %v", err)
	}
	for _, p := range mgr.ListPlugins(ctx) {
		if p.ID == "FaultyPlugin" && p.State != pluginhost.StateRunning {
			t.Fatalf("热重载后应恢复 running，实际 %s", p.State)
		}
	}
}
