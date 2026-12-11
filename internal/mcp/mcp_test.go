package mcp

import (
	"bytes"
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

// ==================== 测试用 Mock 业务后端 ====================

type stubMediaBackend struct{}

func (stubMediaBackend) Search(_ context.Context, title, _ string) (*domain.ParsedMedia, []domain.MediaInfo, error) {
	return &domain.ParsedMedia{Title: title, Type: domain.MediaTypeTV}, []domain.MediaInfo{
		{Title: title, Year: "2026", Type: domain.MediaTypeTV, TMDBID: 12345},
	}, nil
}
func (stubMediaBackend) Recognize(_ context.Context, title, _, _ string) (*domain.ParsedMedia, *domain.MediaInfo, error) {
	return &domain.ParsedMedia{Title: title, Type: domain.MediaTypeMovie, ContentVariant: domain.VariantMain},
		&domain.MediaInfo{Title: title, Year: "2026", Type: domain.MediaTypeMovie, TMDBID: 54321}, nil
}
func (stubMediaBackend) Exists(_ context.Context, title string, tmdbID int, _ domain.MediaType, _ *int, _ string) (*MediaExistResult, error) {
	return &MediaExistResult{
		Exists:     true,
		Recognized: true,
		Server:     "Emby",
		ServerType: "emby",
		ItemID:     "item-1",
		Media:      &domain.MediaInfo{Title: title, TMDBID: tmdbID, Type: domain.MediaTypeTV},
		Seasons:    map[int][]int{1: {1, 2, 3}},
	}, nil
}

type stubTorrentBackend struct{}

func (stubTorrentBackend) Search(_ context.Context, _ TorrentSearchRequest) ([]TorrentSearchItem, error) {
	return []TorrentSearchItem{
		{
			Torrent: domain.TorrentInfo{SiteID: 1, SiteName: "DemoPT", Title: "Demo.S01E01.2160p", Size: 4 << 30, Seeders: 10},
			Meta:    &domain.ParsedMedia{ResourcePix: "2160p", VideoEncode: "H.265"},
		},
	}, nil
}

type stubSubscribeBackend struct {
	mu          sync.Mutex
	records     map[int64]SubscribeRecord
	updateCalls atomic.Int32
	searchCalls atomic.Int32
}

func newStubSubscribeBackend() *stubSubscribeBackend {
	return &stubSubscribeBackend{
		records: map[int64]SubscribeRecord{
			1: {ID: 1, Name: "管理员的剧", Type: string(domain.MediaTypeTV), Username: "admin", State: "R"},
			2: {ID: 2, Name: "Alice的剧", Type: string(domain.MediaTypeTV), Username: "alice", State: "R"},
		},
	}
}

func (b *stubSubscribeBackend) List(_ context.Context, state string) ([]SubscribeRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []SubscribeRecord
	for _, r := range b.records {
		if state != "" && r.State != state {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}
func (b *stubSubscribeBackend) Get(_ context.Context, id int64) (*SubscribeRecord, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.records[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}
func (b *stubSubscribeBackend) Add(_ context.Context, username string, args map[string]any) (int64, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := int64(len(b.records) + 1)
	b.records[id] = SubscribeRecord{ID: id, Name: args["title"].(string), Username: username, State: "R"}
	return id, "添加成功", nil
}
func (b *stubSubscribeBackend) Update(_ context.Context, id int64, patch map[string]any) (*SubscribeRecord, error) {
	b.updateCalls.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.records[id]
	if st, ok := patch["state"].(string); ok {
		r.State = st
	}
	b.records[id] = r
	cp := r
	return &cp, nil
}
func (b *stubSubscribeBackend) Delete(_ context.Context, id int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.records, id)
	return nil
}
func (b *stubSubscribeBackend) TriggerSearch(_ context.Context, _ *int64, _ bool) error {
	b.searchCalls.Add(1)
	return nil
}

type stubDownloadBackend struct{}

func (stubDownloadBackend) List(context.Context, string) ([]DownloadItem, error) {
	return []DownloadItem{{Hash: "abc123", Name: "Demo", Progress: 50}}, nil
}
func (stubDownloadBackend) Control(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (stubDownloadBackend) Add(context.Context, string, map[string]any) (bool, string, any, error) {
	return true, "ok", map[string]any{"hash": "abc123"}, nil
}
func (stubDownloadBackend) History(context.Context, int, int) ([]DownloadHistoryItem, error) {
	return []DownloadHistoryItem{{ID: 1, Title: "Demo"}}, nil
}

type stubTransferBackend struct{}

func (stubTransferBackend) Preview(context.Context, map[string]any) (bool, string, any, error) {
	return true, "ok", map[string]any{"target": "/media/Demo.mkv"}, nil
}
func (stubTransferBackend) History(context.Context, string, *bool, int, int) ([]TransferHistoryItem, error) {
	return []TransferHistoryItem{{ID: 1, Title: "Demo", Status: false, ErrMsg: "conflict"}}, nil
}
func (stubTransferBackend) Queue(context.Context) ([]TransferQueueJob, error) {
	return []TransferQueueJob{{Title: "Demo", Tasks: []TransferQueueTask{{Name: "a.mkv"}}}}, nil
}
func (stubTransferBackend) RunAsync(context.Context) error { return nil }

type stubSiteBackend struct{}

func (stubSiteBackend) List(context.Context, bool) ([]SiteSummary, error) {
	return []SiteSummary{{ID: 1, Name: "DemoPT", Domain: "demo.pt", IsActive: true, CookieConfigured: true}}, nil
}

type stubWorkflowBackend struct{}

func (stubWorkflowBackend) List(context.Context) ([]WorkflowSummary, error) {
	return []WorkflowSummary{{ID: 1, Name: "WF1", State: "W"}}, nil
}
func (stubWorkflowBackend) Get(_ context.Context, id int64) (*WorkflowSummary, error) {
	return &WorkflowSummary{ID: id, Name: "WF1", State: "W"}, nil
}
func (stubWorkflowBackend) Run(context.Context, int64, bool) (bool, string, error) {
	return true, "ok", nil
}

type stubLogBackend struct{}

func (stubLogBackend) Query(_ context.Context, _ domain.LogQueryParams) (*LogQueryResult, error) {
	return &LogQueryResult{
		HasMore: false,
		Items:   []domain.LogRecord{{Seq: 1, Level: "ERROR", Scope: "system", Message: "test error"}},
	}, nil
}

type spyEventPub struct {
	mu     sync.Mutex
	events []domain.EventType
}

func (p *spyEventPub) Publish(_ context.Context, et domain.EventType, _ any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, et)
}
func (p *spyEventPub) DispatchChain(_ context.Context, et domain.EventType, payload any) (*domain.ChainEvent, error) {
	return &domain.ChainEvent{Event: domain.Event{Type: et, Payload: payload}}, nil
}

type testEnv struct {
	server       *Server
	keyStore     *MemoryKeyStore
	subBackend   *stubSubscribeBackend
	events       *spyEventPub
	globalToken  string
	adminKey     string
	userKey      string
	expiredKey   string
	inactiveKey  string
	userKeyID    string
	now          time.Time
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ks := NewMemoryKeyStore()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	makeKey := func(userID int64, username string, active, superuser bool, exp *time.Time) (string, string) {
		kid, pref, plain, hash, err := GeneratePersonalKey()
		if err != nil {
			t.Fatalf("生成密钥失败: %v", err)
		}
		ks.Put(&PersonalKeyAuthRecord{
			KeyID:             kid,
			KeyHash:           hash,
			KeyPrefix:         pref,
			Name:              username + "-key",
			OwnerIdentity:     "ident-" + username,
			CreatedAt:         now,
			ExpiresAt:         exp,
			UserID:            userID,
			Username:          username,
			UserActive:        active,
			UserSuperuser:     superuser,
			UserOwnerIdentity: "ident-" + username,
		})
		return plain, kid
	}

	future := now.Add(24 * time.Hour)
	past := now.Add(-1 * time.Hour)
	adminKey, _ := makeKey(1, "admin", true, true, &future)
	userKey, userKID := makeKey(2, "alice", true, false, &future)
	expiredKey, _ := makeKey(3, "bob", true, false, &past)
	inactiveKey, _ := makeKey(4, "charlie", false, false, &future)

	sub := newStubSubscribeBackend()
	ev := &spyEventPub{}
	globalTok := "global-secret-token-xyz"

	auth := NewAuthenticator(AuthConfig{
		APITokenProvider: func() string { return globalTok },
		Superuser:        "admin",
		KeyStore:         ks,
		Clock:            func() time.Time { return now },
	})
	srv := NewServer(auth, &Backend{
		Version:   "2.0.0-test",
		Superuser: "admin",
		Media:     stubMediaBackend{},
		Torrent:   stubTorrentBackend{},
		Subscribe: sub,
		Download:  stubDownloadBackend{},
		Transfer:  stubTransferBackend{},
		Site:      stubSiteBackend{},
		Workflow:  stubWorkflowBackend{},
		Logs:      stubLogBackend{},
		Events:    ev,
	})

	return &testEnv{
		server:      srv,
		keyStore:    ks,
		subBackend:  sub,
		events:      ev,
		globalToken: globalTok,
		adminKey:    adminKey,
		userKey:     userKey,
		expiredKey:  expiredKey,
		inactiveKey: inactiveKey,
		userKeyID:   userKID,
		now:         now,
	}
}

func doRPC(t *testing.T, handler http.Handler, headerKey, headerVal, query string, body map[string]any, accept string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	target := "/api/v1/mcp"
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if headerKey != "" {
		req.Header.Set(headerKey, headerVal)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

// ==================== 1. 22 工具 / 4 资源 / 3 提示词与协议协商 ====================

func TestMCPProtocolAndFull22Tools4Resources3Prompts(t *testing.T) {
	env := newTestEnv(t)

	// 1. Initialize 版本协商 + SSE 流式响应协商
	for _, ver := range SupportedProtocolVersions {
		rr := doRPC(t, env.server, "Authorization", "Bearer "+env.adminKey, "", map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params":  map[string]any{"protocolVersion": ver, "clientInfo": map[string]any{"name": "claude"}},
		}, "")
		if rr.Code != http.StatusOK {
			t.Fatalf("initialize %s 失败: code=%d body=%s", ver, rr.Code, rr.Body.String())
		}
		if gotVer := rr.Header().Get("Mcp-Protocol-Version"); gotVer != ver {
			t.Fatalf("Mcp-Protocol-Version 期望 %s, 实际 %s", ver, gotVer)
		}
	}

	// SSE 协商测试
	rrSSE := doRPC(t, env.server, "X-API-KEY", env.globalToken, "", map[string]any{
		"jsonrpc": "2.0", "id": 99, "method": "ping",
	}, "text/event-stream")
	if rrSSE.Code != http.StatusOK || !strings.Contains(rrSSE.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(rrSSE.Body.String(), "event: message\ndata: ") {
		t.Fatalf("SSE 协商输出不符合预期: code=%d ct=%s body=%s", rrSSE.Code, rrSSE.Header().Get("Content-Type"), rrSSE.Body.String())
	}

	// notifications/initialized 返回 204
	rrNotif := doRPC(t, env.server, "X-API-KEY", env.globalToken, "", map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized",
	}, "")
	if rrNotif.Code != http.StatusNoContent {
		t.Fatalf("notifications/initialized 应返回 204，实际 %d", rrNotif.Code)
	}

	// GET 返回 405, DELETE 返回 204
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/mcp", nil)
	reqGet.Header.Set("X-API-KEY", env.globalToken)
	rrGet := httptest.NewRecorder()
	env.server.ServeHTTP(rrGet, reqGet)
	if rrGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/v1/mcp 期望 405，实际 %d", rrGet.Code)
	}

	// 2. 验证管理员可见全部 22 工具、4 资源、3 提示词
	expectedTools := []string{
		"media.search", "media.recognize", "media.exists", "torrent.search",
		"subscribe.list", "subscribe.add", "subscribe.update", "subscribe.search", "subscribe.delete",
		"download.list", "download.control", "download.add", "download.history",
		"transfer.preview", "transfer.history", "transfer.queue", "transfer.run",
		"site.list", "workflow.list", "workflow.run", "system.status", "system.logs",
	}
	rrTools := doRPC(t, env.server, "X-API-KEY", env.adminKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	}, "")
	var toolsResp struct {
		Result struct {
			Tools []ToolInfo `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rrTools.Body.Bytes(), &toolsResp); err != nil {
		t.Fatalf("解码 tools/list 失败: %v", err)
	}
	if len(toolsResp.Result.Tools) != 22 {
		t.Fatalf("管理员应看到全部 22 个工具，实际 %d", len(toolsResp.Result.Tools))
	}
	toolSet := make(map[string]bool)
	for _, tl := range toolsResp.Result.Tools {
		toolSet[tl.Name] = true
	}
	for _, want := range expectedTools {
		if !toolSet[want] {
			t.Fatalf("缺少工具注册: %s", want)
		}
	}

	rrRes := doRPC(t, env.server, "X-API-KEY", env.adminKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "resources/list",
	}, "")
	var resResp struct {
		Result struct {
			Resources []ResourceInfo `json:"resources"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rrRes.Body.Bytes(), &resResp)
	if len(resResp.Result.Resources) != 4 {
		t.Fatalf("管理员应看到全部 4 个资源，实际 %d", len(resResp.Result.Resources))
	}

	rrPr := doRPC(t, env.server, "X-API-KEY", env.adminKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "prompts/list",
	}, "")
	var prResp struct {
		Result struct {
			Prompts []PromptInfo `json:"prompts"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rrPr.Body.Bytes(), &prResp)
	if len(prResp.Result.Prompts) != 3 {
		t.Fatalf("管理员应看到全部 3 个提示词，实际 %d", len(prResp.Result.Prompts))
	}

	// 验证下划线别名解析（media_search -> media.search）与 structuredContent
	rrCall := doRPC(t, env.server, "X-API-KEY", env.adminKey, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params":  map[string]any{"name": "media_search", "arguments": map[string]any{"title": "庆余年"}},
	}, "")
	if rrCall.Code != http.StatusOK || !strings.Contains(rrCall.Body.String(), `"structuredContent"`) {
		t.Fatalf("下划线别名 tools/call 失败: code=%d body=%s", rrCall.Code, rrCall.Body.String())
	}
}

// ==================== 2. 管理员 vs 非管理员实时裁剪 + 个人归属隔离 ====================

func TestMCPAdminVsUserRealtimePruningAndOwnership(t *testing.T) {
	env := newTestEnv(t)

	// 非管理员仅看到 8 个普通工具、1 个资源、2 个提示词
	rrTools := doRPC(t, env.server, "Authorization", "Bearer "+env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	}, "")
	var toolsResp struct {
		Result struct {
			Tools []ToolInfo `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rrTools.Body.Bytes(), &toolsResp)
	if len(toolsResp.Result.Tools) != 8 {
		t.Fatalf("非管理员应仅见 8 个工具，实际 %d", len(toolsResp.Result.Tools))
	}

	rrRes := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "resources/list",
	}, "")
	var resResp struct {
		Result struct {
			Resources []ResourceInfo `json:"resources"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rrRes.Body.Bytes(), &resResp)
	if len(resResp.Result.Resources) != 1 || resResp.Result.Resources[0].URI != "moviepilot://subscribes/active" {
		t.Fatalf("非管理员应仅见 subscribes/active 资源，实际 %+v", resResp.Result.Resources)
	}

	rrPr := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "prompts/list",
	}, "")
	var prResp struct {
		Result struct {
			Prompts []PromptInfo `json:"prompts"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rrPr.Body.Bytes(), &prResp)
	if len(prResp.Result.Prompts) != 2 {
		t.Fatalf("非管理员应仅见 2 个提示词，实际 %d", len(prResp.Result.Prompts))
	}

	// 非管理员尝试直接调用管理员工具、资源、提示词一律 HTTP 403 + -32003
	for _, forbiddenTool := range []string{"system.status", "torrent.search", "site.list", "workflow.run", "download.list"} {
		rr := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
			"jsonrpc": "2.0", "id": 10, "method": "tools/call",
			"params": map[string]any{"name": forbiddenTool, "arguments": map[string]any{}},
		}, "")
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "-32003") {
			t.Fatalf("非管理员调用管理员工具 %s 应被 403/-32003 拦截，实际 code=%d body=%s", forbiddenTool, rr.Code, rr.Body.String())
		}
	}

	rrReadAdminRes := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": "resources/read",
		"params": map[string]any{"uri": "moviepilot://system/status"},
	}, "")
	if rrReadAdminRes.Code != http.StatusForbidden {
		t.Fatalf("非管理员读取管理员资源应 403，实际 %d", rrReadAdminRes.Code)
	}

	rrAdminPrompt := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 12, "method": "prompts/get",
		"params": map[string]any{"name": "check_transfer_failures"},
	}, "")
	if rrAdminPrompt.Code != http.StatusForbidden {
		t.Fatalf("非管理员使用管理员提示词应 403，实际 %d", rrAdminPrompt.Code)
	}

	// 非管理员 subscribe.list 仅返回自己的订阅（id=2），绝不泄漏 admin 的订阅（id=1）
	rrList := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 13, "method": "tools/call",
		"params": map[string]any{"name": "subscribe.list", "arguments": map[string]any{}},
	}, "")
	if rrList.Code != http.StatusOK || strings.Contains(rrList.Body.String(), "管理员的剧") || !strings.Contains(rrList.Body.String(), "Alice的剧") {
		t.Fatalf("非管理员 subscribe.list 越权或遗漏: %s", rrList.Body.String())
	}

	// 非管理员修改/删除他人订阅（id=1）被 403 拒绝
	rrSteal := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 14, "method": "tools/call",
		"params": map[string]any{"name": "subscribe.delete", "arguments": map[string]any{"id": 1}},
	}, "")
	if rrSteal.Code != http.StatusForbidden {
		t.Fatalf("非管理员删除他人订阅应 403，实际 %d", rrSteal.Code)
	}

	// 实时吊销/过期/停用密钥立刻返回 401
	for _, badKey := range []string{env.expiredKey, env.inactiveKey} {
		rr := doRPC(t, env.server, "X-API-KEY", badKey, "", map[string]any{
			"jsonrpc": "2.0", "id": 15, "method": "ping",
		}, "")
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("过期或停用密钥应返回 401，实际 %d", rr.Code)
		}
	}
	env.keyStore.Revoke(env.userKeyID)
	rrRevoked := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 16, "method": "ping",
	}, "")
	if rrRevoked.Code != http.StatusUnauthorized {
		t.Fatalf("吊销后的 mpm_ 密钥应立即返回 401，实际 %d", rrRevoked.Code)
	}
}

// ==================== 3. ?apikey=mpm_ 401 拒绝 & 普通 REST 携 mpm_ 403 硬隔离 ====================

func TestMCPQueryRejectionAndREST403Isolation(t *testing.T) {
	env := newTestEnv(t)

	// 1. 严禁通过 URL ?apikey=mpm_... 访问 MCP 端点（返回 401）
	rrQuery := doRPC(t, env.server, "", "", "apikey="+env.adminKey, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "ping",
	}, "")
	if rrQuery.Code != http.StatusUnauthorized {
		t.Fatalf("URL ?apikey=mpm_ 必须返回 401，实际 %d body=%s", rrQuery.Code, rrQuery.Body.String())
	}

	// 2. RejectPersonalMCPKeyOnREST / RestGuardMiddleware 硬拦截普通 REST 端点返回 403
	mux := http.NewServeMux()
	mux.Handle("/api/v1/mcp", env.server)
	mux.Handle("/api/v1/mcp/", env.server)
	mux.HandleFunc("/api/v1/subscribe/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	guarded := RestGuardMiddleware(mux)

	restVectors := []struct {
		name  string
		url   string
		hKey  string
		hVal  string
	}{
		{"X-API-KEY header", "/api/v1/subscribe/", "X-API-KEY", env.adminKey},
		{"Bearer header", "/api/v1/subscribe/", "Authorization", "Bearer " + env.userKey},
		{"query apikey", "/api/v1/subscribe/?apikey=" + env.adminKey, "", ""},
		{"query token", "/api/v1/subscribe/?token=" + env.userKey, "", ""},
	}
	for _, vec := range restVectors {
		req := httptest.NewRequest(http.MethodGet, vec.url, nil)
		if vec.hKey != "" {
			req.Header.Set(vec.hKey, vec.hVal)
		}
		rr := httptest.NewRecorder()
		guarded.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("普通 REST 携带 mpm_ (%s) 必须硬拦截返回 403，实际 %d", vec.name, rr.Code)
		}
	}

	// 全局 API_TOKEN 访问普通 REST 不被 403 误拦
	reqGlobal := httptest.NewRequest(http.MethodGet, "/api/v1/subscribe/", nil)
	reqGlobal.Header.Set("X-API-KEY", env.globalToken)
	rrGlobal := httptest.NewRecorder()
	guarded.ServeHTTP(rrGlobal, reqGlobal)
	if rrGlobal.Code != http.StatusOK {
		t.Fatalf("全局 API_TOKEN 访问普通 REST 应放行，实际 %d", rrGlobal.Code)
	}

	// mpm_ 通过 Header 访问 /api/v1/mcp 正常放行
	rrMCP := doRPC(t, guarded, "X-API-KEY", env.adminKey, "", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "ping",
	}, "")
	if rrMCP.Code != http.StatusOK {
		t.Fatalf("mpm_ 经由 RestGuardMiddleware 访问 /api/v1/mcp 应成功，实际 %d", rrMCP.Code)
	}
}

// ==================== 4. subscribe.update 字段白名单拦截与并发 -race 测试 ====================

func TestSubscribeUpdateWhitelistAndConcurrency(t *testing.T) {
	env := newTestEnv(t)

	// 非白名单字段（如 username / tmdbid / evil_col）必须拦截返回 400/-32602，且不触发后端 Update
	for _, badField := range []string{"username", "tmdbid", "lack_episode", "evil_col"} {
		rr := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
			"jsonrpc": "2.0",
			"id":      20,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "subscribe.update",
				"arguments": map[string]any{"id": 2, badField: "hacked"},
			},
		}, "")
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "-32602") {
			t.Fatalf("subscribe.update 越权字段 %s 应返回 400/-32602，实际 code=%d body=%s", badField, rr.Code, rr.Body.String())
		}
	}
	if env.subBackend.updateCalls.Load() != 0 {
		t.Fatalf("白名单拦截失败，后端 Update 被调用了 %d 次", env.subBackend.updateCalls.Load())
	}

	// 白名单字段正常更新并广播 SubscribeModified 事件
	rrOK := doRPC(t, env.server, "X-API-KEY", env.userKey, "", map[string]any{
		"jsonrpc": "2.0",
		"id":      21,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "subscribe.update",
			"arguments": map[string]any{
				"id":               2,
				"state":            "P",
				"best_version":     true,
				"include_variants": true,
				"filter_groups":    []string{"4K"},
			},
		},
	}, "")
	if rrOK.Code != http.StatusOK || env.subBackend.updateCalls.Load() != 1 {
		t.Fatalf("白名单字段更新失败: code=%d body=%s calls=%d", rrOK.Code, rrOK.Body.String(), env.subBackend.updateCalls.Load())
	}
	if len(env.events.events) != 1 || env.events.events[0] != domain.EventSubscribeModified {
		t.Fatalf("未广播 SubscribeModified 事件: %+v", env.events.events)
	}

	// 并发竞态压测（-race 验证）
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := env.adminKey
			if idx%2 == 0 {
				key = env.userKey
			}
			rr := doRPC(t, env.server, "X-API-KEY", key, "", map[string]any{
				"jsonrpc": "2.0", "id": idx, "method": "tools/list",
			}, "")
			if rr.Code != http.StatusOK {
				t.Errorf("并发 tools/list 失败: code=%d", rr.Code)
			}
		}(i)
	}
	wg.Wait()
}
