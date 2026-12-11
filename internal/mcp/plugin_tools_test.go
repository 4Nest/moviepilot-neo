package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubPluginToolBackend struct {
	tools      []PluginToolSpec
	calledWith string
	calledBy   string
}

func (s *stubPluginToolBackend) ListTools() []PluginToolSpec {
	return append([]PluginToolSpec(nil), s.tools...)
}

func (s *stubPluginToolBackend) InvokeTool(_ context.Context, pluginID, toolName string, args map[string]any, principal *Principal) (any, error) {
	s.calledWith = pluginID + ":" + toolName
	if principal != nil {
		s.calledBy = principal.Username
	}
	return map[string]any{
		"plugin_id": pluginID,
		"tool":      toolName,
		"args":      args,
		"ok":        true,
	}, nil
}

func TestFormatPluginToolName(t *testing.T) {
	got := FormatPluginToolName("Hyrule.Starter/v1", "lookup subtitles!")
	if !IsValidMCPToolName(got) || len(got) > 64 {
		t.Fatalf("生成非法 MCP 工具名: %q", got)
	}
	longName := FormatPluginToolName("VeryLongPluginIdentifierNameForStressTesting", "extremely_long_tool_action_name_exceeding_sixty_four_chars")
	if !IsValidMCPToolName(longName) || len(longName) > 64 {
		t.Fatalf("超长插件工具名未正确截断或包含非法字符: len=%d name=%q", len(longName), longName)
	}
}

func TestDynamicPluginMCPToolsPermissionsAndListChangedNotification(t *testing.T) {
	const apiToken = "mcp-admin-secret-token"
	keyID, keyPrefix, userKeyPlain, userKeyHash, err := GeneratePersonalKey()
	if err != nil {
		t.Fatal(err)
	}

	keyStore := &stubMCPKeyStore{
		records: map[string]*PersonalKeyAuthRecord{
			userKeyHash: {
				KeyID:         keyID,
				KeyHash:       userKeyHash,
				KeyPrefix:     keyPrefix,
				UserID:        2,
				Username:      "alice",
				UserSuperuser: false,
				UserActive:    true,
			},
		},
	}

	pluginBackend := &stubPluginToolBackend{
		tools: []PluginToolSpec{
			{
				FullName:       "plugin_hyrule_lookup_subtitles",
				PluginID:       "HyruleStarter",
				ToolName:       "lookup_subtitles",
				Description:    "只读查询已授权字幕队列",
				ReadOnly:       true,
				AllowedForUser: true,
				InputSchema:    map[string]any{"type": "object"},
			},
			{
				FullName:       "plugin_hyrule_pending_readonly",
				PluginID:       "HyruleStarter",
				ToolName:       "pending_readonly",
				Description:    "只读但尚未完成授权快照",
				ReadOnly:       true,
				AllowedForUser: false,
			},
			{
				FullName:       "plugin_hyrule_write_subtitle",
				PluginID:       "HyruleStarter",
				ToolName:       "write_subtitle",
				Description:    "写操作仅限管理员",
				ReadOnly:       false,
				AllowedForUser: false,
			},
		},
	}

	auth := NewAuthenticator(AuthConfig{
		APITokenProvider: func() string { return apiToken },
		Superuser:        "admin",
		KeyStore:         keyStore,
	})
	srv := NewServer(auth, &Backend{
		Version: "2.0.0-test",
		Plugins: pluginBackend,
	})

	callRPCWithStatus := func(token, method string, params any) (int, JSONRPCResponse) {
		t.Helper()
		payload := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  method,
		}
		if params != nil {
			payload["params"] = params
		}
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out JSONRPCResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("解码 JSON-RPC 失败: status=%d err=%v body=%s", rec.Code, err, rec.Body.String())
		}
		return rec.Code, out
	}
	callRPC := func(token, method string, params any) JSONRPCResponse {
		t.Helper()
		code, out := callRPCWithStatus(token, method, params)
		if code != http.StatusOK {
			t.Fatalf("%s 返回非 200: status=%d out=%+v", method, code, out)
		}
		return out
	}

	// 1. initialize 必须宣告 capabilities.tools.listChanged = true
	initResp := callRPC(apiToken, "initialize", map[string]any{"protocolVersion": DefaultProtocolVersion})
	initMap, _ := initResp.Result.(map[string]any)
	capsMap, _ := initMap["capabilities"].(map[string]any)
	toolsCap, _ := capsMap["tools"].(map[string]any)
	if lc, _ := toolsCap["listChanged"].(bool); !lc {
		t.Fatalf("期望 capabilities.tools.listChanged=true，实际: %+v", initResp.Result)
	}

	// 2. 管理员 tools/list 可见全部 3 个动态插件工具
	adminList := callRPC(apiToken, "tools/list", nil)
	adminTools := extractToolNames(adminList.Result)
	for _, want := range []string{"plugin_hyrule_lookup_subtitles", "plugin_hyrule_pending_readonly", "plugin_hyrule_write_subtitle"} {
		if !adminTools[want] {
			t.Fatalf("管理员应可见动态插件工具 %s，实际列表缺少该项", want)
		}
	}

	// 3. 普通用户 tools/list 仅可见 read_only && AllowedForUser 的工具
	userList := callRPC(userKeyPlain, "tools/list", nil)
	userTools := extractToolNames(userList.Result)
	if !userTools["plugin_hyrule_lookup_subtitles"] {
		t.Fatalf("普通用户应可见已授权只读插件工具 plugin_hyrule_lookup_subtitles")
	}
	if userTools["plugin_hyrule_pending_readonly"] {
		t.Fatalf("普通用户不应可见未授权只读工具 plugin_hyrule_pending_readonly")
	}
	if userTools["plugin_hyrule_write_subtitle"] {
		t.Fatalf("普通用户不应可见写操作工具 plugin_hyrule_write_subtitle")
	}

	// 4. 普通用户调用已授权只读工具成功，越权调用写工具被 -32003 拦截
	okCall := callRPC(userKeyPlain, "tools/call", map[string]any{
		"name":      "plugin_hyrule_lookup_subtitles",
		"arguments": map[string]any{"query": "Interstellar"},
	})
	if okCall.Error != nil {
		t.Fatalf("普通用户调用已授权只读工具失败: %+v", okCall.Error)
	}
	if pluginBackend.calledWith != "HyruleStarter:lookup_subtitles" || pluginBackend.calledBy != "alice" {
		t.Fatalf("工具调用未正确透传身份: calledWith=%s calledBy=%s", pluginBackend.calledWith, pluginBackend.calledBy)
	}

	deniedStatus, deniedCall := callRPCWithStatus(userKeyPlain, "tools/call", map[string]any{
		"name":      "plugin_hyrule_write_subtitle",
		"arguments": map[string]any{},
	})
	if deniedStatus != http.StatusForbidden || deniedCall.Error == nil || deniedCall.Error.Code != RPCErrForbidden {
		t.Fatalf("普通用户越权调用管理员插件工具应被 403 / %d 拒绝，实际 status=%d resp=%+v", RPCErrForbidden, deniedStatus, deniedCall)
	}

	// 5. 普通无 Accept: text/event-stream 的 GET 保持 405
	plainGet := httptest.NewRequest(http.MethodGet, "/api/v1/mcp", nil)
	plainGet.Header.Set("Authorization", "Bearer "+apiToken)
	plainRec := httptest.NewRecorder()
	srv.ServeHTTP(plainRec, plainGet)
	if plainRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("普通 GET 应保持 405，实际 %d", plainRec.Code)
	}

	// 6. SSE 订阅流实时收到 notifications/tools/list_changed 广播
	ts := httptest.NewServer(srv)
	defer ts.Close()

	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/mcp", nil)
	sseReq.Header.Set("Authorization", "Bearer "+apiToken)
	sseReq.Header.Set("Accept", "text/event-stream")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("建立 MCP SSE 通知流失败: %v", err)
	}
	defer sseResp.Body.Close()

	// 延迟 50ms 触发插件生命周期变更广播
	go func() {
		time.Sleep(50 * time.Millisecond)
		srv.NotifyToolsListChanged()
	}()

	scanner := bufio.NewScanner(sseResp.Body)
	gotNotif := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") && strings.Contains(line, "notifications/tools/list_changed") {
			gotNotif = true
			sseCancel()
			break
		}
	}
	if !gotNotif {
		t.Fatalf("未在 SSE 流中收到 notifications/tools/list_changed 广播")
	}
}

func extractToolNames(result any) map[string]bool {
	out := make(map[string]bool)
	m, _ := result.(map[string]any)
	arr, _ := m["tools"].([]any)
	for _, it := range arr {
		if tm, ok := it.(map[string]any); ok {
			if name, ok := tm["name"].(string); ok {
				out[name] = true
			}
		}
	}
	return out
}

type stubMCPKeyStore struct {
	records map[string]*PersonalKeyAuthRecord
}

func (s *stubMCPKeyStore) LookupByHash(_ context.Context, keyHash string) (*PersonalKeyAuthRecord, error) {
	return s.records[keyHash], nil
}

func (s *stubMCPKeyStore) TouchLastUsed(_ context.Context, _ string, _ time.Time) error {
	return nil
}
