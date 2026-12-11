package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

// Server 是完整的 MCP 2.0 Streamable HTTP 服务端，实现 http.Handler 供 L4 internal/api 挂载至 /api/v1/mcp。
type Server struct {
	auth    *Authenticator
	backend *Backend

	tools        []*registeredTool
	toolMap      map[string]*registeredTool
	toolAliasMap map[string]*registeredTool

	resources   []*registeredResource
	resourceMap map[string]*registeredResource

	prompts   []*registeredPrompt
	promptMap map[string]*registeredPrompt

	notifyMu         sync.RWMutex
	notifySubs       map[chan string]struct{}
	notifyHooks      []func(payload string)
	toolsListVersion atomic.Uint64
}

// NewServer 构建 MCP 2.0 Streamable HTTP 服务实例，自动注册全部 22 内建工具、动态插件工具、4 资源与 3 提示词。
func NewServer(auth *Authenticator, backend *Backend) *Server {
	if backend == nil {
		backend = &Backend{}
	}
	if auth == nil {
		auth = NewAuthenticator(AuthConfig{Superuser: backend.superuser()})
	}
	s := &Server{
		auth:       auth,
		backend:    backend,
		notifySubs: make(map[chan string]struct{}),
	}
	s.registerAllTools()
	s.registerAllResourcesAndPrompts()
	return s
}

// SubscribeNotifications 订阅 MCP 服务端推送的 JSON-RPC 2.0 通知帧（如 notifications/tools/list_changed）。
func (s *Server) SubscribeNotifications() (<-chan string, func()) {
	ch := make(chan string, 16)
	s.notifyMu.Lock()
	s.notifySubs[ch] = struct{}{}
	s.notifyMu.Unlock()
	unsub := func() {
		s.notifyMu.Lock()
		if _, ok := s.notifySubs[ch]; ok {
			delete(s.notifySubs, ch)
			close(ch)
		}
		s.notifyMu.Unlock()
	}
	return ch, unsub
}

// OnNotification 注册轻量回调钩子以观察服务端发出的 JSON-RPC 通知帧（供监控与单测使用）。
func (s *Server) OnNotification(fn func(payload string)) {
	if fn == nil {
		return
	}
	s.notifyMu.Lock()
	s.notifyHooks = append(s.notifyHooks, fn)
	s.notifyMu.Unlock()
}

// ToolsListVersion 返回工具列表动态变更递增版本号。
func (s *Server) ToolsListVersion() uint64 {
	return s.toolsListVersion.Load()
}

// NotifyToolsListChanged 在插件启停、安装、卸载或权限变更后广播 notifications/tools/list_changed。
func (s *Server) NotifyToolsListChanged() {
	s.toolsListVersion.Add(1)
	const frame = `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`

	s.notifyMu.RLock()
	subs := make([]chan string, 0, len(s.notifySubs))
	for ch := range s.notifySubs {
		subs = append(subs, ch)
	}
	hooks := append([]func(string){}, s.notifyHooks...)
	s.notifyMu.RUnlock()

	for _, ch := range subs {
		select {
		case ch <- frame:
		default:
		}
	}
	for _, fn := range hooks {
		fn(frame)
	}
}

// ServeHTTP 实现 http.Handler；支持直接挂载到 /api/v1/mcp 或通过 http.StripPrefix("/api/v1/mcp", srv) 挂载。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	principal, err := s.auth.Authenticate(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"detail":  err.Error(),
			"success": false,
		})
		return
	}

	subPath := normalizeMCPSubPath(r.URL.Path)

	switch {
	case subPath == "" || subPath == "/":
		switch r.Method {
		case http.MethodPost:
			s.handleJSONRPC(w, r, principal)
		case http.MethodGet:
			if clientWantsSSE(r) {
				s.handleNotificationSSE(w, r)
				return
			}
			// 非 SSE 协商的普通 GET 维持 405，引导使用 POST JSON-RPC 2.0 或 Accept: text/event-stream
			w.Header().Set("Allow", "POST, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Allow", "POST, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}

	case subPath == "/tools" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.visibleToolInfos(principal))

	case subPath == "/tools/call" && r.Method == http.MethodPost:
		s.handleRESTToolCall(w, r, principal)

	case strings.HasPrefix(subPath, "/tools/") && r.Method == http.MethodGet:
		toolName := strings.TrimPrefix(subPath, "/tools/")
		s.handleRESTGetTool(w, principal, toolName)

	case subPath == "/resources" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.visibleResourceInfos(principal))

	case subPath == "/prompts" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.visiblePromptInfos(principal))

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Not Found"})
	}
}

func normalizeMCPSubPath(p string) string {
	for _, prefix := range []string{"/api/v1/mcp", "/mcp"} {
		if p == prefix {
			return "/"
		}
		if strings.HasPrefix(p, prefix+"/") {
			p = strings.TrimPrefix(p, prefix)
			break
		}
	}
	if p == "" {
		return "/"
	}
	if p != "/" {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// ==================== Streamable HTTP JSON-RPC 2.0 核心分发 ====================

func (s *Server) handleJSONRPC(w http.ResponseWriter, r *http.Request, principal *Principal) {
	wantsSSE := clientWantsSSE(r)

	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		s.writeRPC(w, http.StatusBadRequest, wantsSSE, rpcError(nil, RPCErrParseError, "Parse error", err.Error()))
		return
	}
	dec := json.NewDecoder(bytes.NewReader(bodyBytes))
	dec.UseNumber()
	var rawObj map[string]any
	if err := dec.Decode(&rawObj); err != nil || rawObj == nil {
		errMsg := "invalid JSON"
		if err != nil {
			errMsg = err.Error()
		}
		s.writeRPC(w, http.StatusBadRequest, wantsSSE, rpcError(nil, RPCErrParseError, "Parse error", errMsg))
		return
	}

	reqID, hasID := rawObj["id"]
	if reqID == nil {
		hasID = false
	}

	if ver, _ := rawObj["jsonrpc"].(string); ver != "2.0" {
		s.writeRPC(w, http.StatusBadRequest, wantsSSE, rpcError(reqID, RPCErrInvalidRequest, "Invalid Request", nil))
		return
	}

	method, _ := rawObj["method"].(string)
	params := map[string]any{}
	if rawParams, exists := rawObj["params"]; exists && rawParams != nil {
		pm, ok := rawParams.(map[string]any)
		if !ok {
			s.writeRPC(w, http.StatusBadRequest, wantsSSE, rpcError(reqID, RPCErrInvalidParams, "Invalid params", "params 必须为 JSON 对象"))
			return
		}
		params = pm
	}

	// 处理通知帧（例如 notifications/initialized）
	if strings.HasPrefix(method, "notifications/") {
		if !hasID {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.writeRPC(w, http.StatusBadRequest, wantsSSE, rpcError(reqID, RPCErrInvalidRequest, fmt.Sprintf("%s must be a notification", method), nil))
		return
	}

	var result any
	var dispatchErr error

	switch method {
	case "initialize":
		result, dispatchErr = s.handleInitialize(params)
		if dispatchErr == nil {
			if m, ok := result.(map[string]any); ok {
				if v, ok := m["protocolVersion"].(string); ok {
					w.Header().Set("Mcp-Protocol-Version", v)
				}
			}
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": s.visibleToolInfos(principal)}
	case "tools/call":
		result, dispatchErr = s.handleToolsCall(r.Context(), params, principal)
	case "resources/list":
		result = map[string]any{"resources": s.visibleResourceInfos(principal)}
	case "resources/read":
		result, dispatchErr = s.handleResourcesRead(r.Context(), params, principal)
	case "prompts/list":
		result = map[string]any{"prompts": s.visiblePromptInfos(principal)}
	case "prompts/get":
		result, dispatchErr = s.handlePromptsGet(params, principal)
	default:
		s.writeRPC(w, http.StatusOK, wantsSSE, rpcError(reqID, RPCErrMethodNotFound, fmt.Sprintf("Method not found: %s", method), nil))
		return
	}

	if dispatchErr != nil {
		switch {
		case errors.Is(dispatchErr, ErrPermissionDenied):
			s.writeRPC(w, http.StatusForbidden, wantsSSE, rpcError(reqID, RPCErrForbidden, "Forbidden", dispatchErr.Error()))
		case errors.Is(dispatchErr, ErrInvalidArgument):
			s.writeRPC(w, http.StatusBadRequest, wantsSSE, rpcError(reqID, RPCErrInvalidParams, "Invalid params", dispatchErr.Error()))
		default:
			s.writeRPC(w, http.StatusInternalServerError, wantsSSE, rpcError(reqID, RPCErrInternalError, "Internal error", dispatchErr.Error()))
		}
		return
	}

	s.writeRPC(w, http.StatusOK, wantsSSE, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      reqID,
		Result:  result,
	})
}

func (s *Server) handleInitialize(params map[string]any) (map[string]any, error) {
	if rawCI, exists := params["clientInfo"]; exists && rawCI != nil {
		if _, ok := rawCI.(map[string]any); !ok {
			return nil, invalidArg("clientInfo 必须为对象")
		}
	}
	negotiated := DefaultProtocolVersion
	if reqVer, ok := params["protocolVersion"].(string); ok {
		for _, supported := range SupportedProtocolVersions {
			if reqVer == supported {
				negotiated = reqVer
				break
			}
		}
	}
	return map[string]any{
		"protocolVersion": negotiated,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": true},
			"resources": map[string]any{"subscribe": false, "listChanged": false},
			"prompts":   map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":        "MoviePilot",
			"version":     s.backend.version(),
			"description": "MoviePilot Neo MCP Server - 影视识别、搜索、订阅、下载、整理与诊断工具",
		},
		"instructions": "MoviePilot Neo MCP 服务器，提供媒体搜索/识别/入库检查、站源检索、订阅全生命周期（含综艺衍生内容）、下载管理、重命名预览与整理历史、站点/工作流及结构化日志排查能力。",
	}, nil
}

func (s *Server) handleToolsCall(ctx context.Context, params map[string]any, principal *Principal) (map[string]any, error) {
	toolName, err := requireNonEmptyString(params, "name")
	if err != nil {
		return nil, invalidArg("缺少工具名称")
	}
	args := map[string]any{}
	if rawArgs, exists := params["arguments"]; exists && rawArgs != nil {
		m, ok := rawArgs.(map[string]any)
		if !ok {
			return nil, invalidArg("arguments 必须为对象")
		}
		args = m
	}

	tool := s.resolveTool(toolName)
	if tool == nil {
		return nil, invalidArg("工具 '%s' 未找到", toolName)
	}
	if tool.adminOnly && !principal.IsAdmin {
		return nil, permissionDenied("当前账号无权调用管理员级工具：%s", tool.name)
	}

	text, err := tool.handler(ctx, args, principal)
	if err != nil {
		if errors.Is(err, ErrInvalidArgument) || errors.Is(err, ErrPermissionDenied) {
			return nil, err
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "错误: " + err.Error()}},
			"isError": true,
		}, nil
	}

	payload := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(text), &parsed) == nil && parsed != nil {
		payload["structuredContent"] = parsed
	}
	return payload, nil
}

func (s *Server) handleResourcesRead(ctx context.Context, params map[string]any, principal *Principal) (map[string]any, error) {
	uri, err := requireNonEmptyString(params, "uri")
	if err != nil {
		return nil, invalidArg("缺少必填参数 uri")
	}
	res, ok := s.resourceMap[uri]
	if !ok {
		return nil, invalidArg("资源 '%s' 未找到", uri)
	}
	if res.adminOnly && !principal.IsAdmin {
		return nil, permissionDenied("当前账号无权读取管理员级资源：%s", res.uri)
	}
	text, err := res.handler(ctx, principal)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"contents": []map[string]any{
			{
				"uri":      res.uri,
				"mimeType": res.mimeType,
				"text":     text,
			},
		},
	}, nil
}

func (s *Server) handlePromptsGet(params map[string]any, principal *Principal) (map[string]any, error) {
	name, err := requireNonEmptyString(params, "name")
	if err != nil {
		return nil, invalidArg("缺少必填参数 name")
	}
	prompt, ok := s.promptMap[name]
	if !ok {
		return nil, invalidArg("提示词 '%s' 未找到", name)
	}
	if prompt.adminOnly && !principal.IsAdmin {
		return nil, permissionDenied("当前账号无权使用管理员级提示词：%s", prompt.name)
	}
	args := map[string]any{}
	if rawArgs, exists := params["arguments"]; exists && rawArgs != nil {
		m, ok := rawArgs.(map[string]any)
		if !ok {
			return nil, invalidArg("arguments 必须为对象")
		}
		args = m
	}
	for _, arg := range prompt.arguments {
		if arg.Required {
			v, exists := args[arg.Name]
			if !exists || v == nil || strings.TrimSpace(fmt.Sprint(v)) == "" {
				return nil, invalidArg("缺少必填提示词参数：%s", arg.Name)
			}
		}
	}
	return prompt.builder(args), nil
}

// ==================== REST 便捷端点 ====================

func (s *Server) handleRESTToolCall(w http.ResponseWriter, r *http.Request, principal *Principal) {
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	dec.UseNumber()
	var req struct {
		ToolName  string         `json:"tool_name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "无效请求体"})
		return
	}
	tool := s.resolveTool(req.ToolName)
	if tool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": fmt.Sprintf("工具 '%s' 未找到", req.ToolName)})
		return
	}
	if tool.adminOnly && !principal.IsAdmin {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "当前账号无权调用管理员级 MCP 工具"})
		return
	}
	if req.Arguments == nil {
		req.Arguments = map[string]any{}
	}
	text, err := tool.handler(r.Context(), req.Arguments, principal)
	if err != nil {
		if errors.Is(err, ErrPermissionDenied) {
			writeJSON(w, http.StatusForbidden, map[string]any{"detail": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": fmt.Sprintf("调用工具失败: %v", err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"result": text}})
}

func (s *Server) handleRESTGetTool(w http.ResponseWriter, principal *Principal, toolName string) {
	tool := s.resolveTool(toolName)
	if tool == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": fmt.Sprintf("工具 '%s' 未找到", toolName)})
		return
	}
	if tool.adminOnly && !principal.IsAdmin {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "当前账号无权查看管理员级 MCP 工具"})
		return
	}
	writeJSON(w, http.StatusOK, ToolInfo{
		Name:        tool.name,
		Description: tool.description,
		InputSchema: tool.inputSchema,
		Annotations: tool.annotations,
	})
}

// ==================== 实时权限裁剪清单 ====================

func (s *Server) visibleToolInfos(principal *Principal) []ToolInfo {
	dynamic := s.dynamicPluginTools()
	out := make([]ToolInfo, 0, len(s.tools)+len(dynamic))
	for _, t := range s.tools {
		if t.adminOnly && !principal.IsAdmin {
			continue
		}
		out = append(out, ToolInfo{
			Name:        t.name,
			Description: t.description,
			InputSchema: t.inputSchema,
			Annotations: t.annotations,
		})
	}
	for _, t := range dynamic {
		if t.adminOnly && !principal.IsAdmin {
			continue
		}
		out = append(out, ToolInfo{
			Name:        t.name,
			Description: t.description,
			InputSchema: t.inputSchema,
			Annotations: t.annotations,
		})
	}
	return out
}

func (s *Server) handleNotificationSSE(w http.ResponseWriter, r *http.Request) {
	ch, unsub := s.SubscribeNotifications()
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (s *Server) visibleResourceInfos(principal *Principal) []ResourceInfo {
	out := make([]ResourceInfo, 0, len(s.resources))
	for _, r := range s.resources {
		if r.adminOnly && !principal.IsAdmin {
			continue
		}
		out = append(out, ResourceInfo{
			URI:         r.uri,
			Name:        r.name,
			Description: r.description,
			MimeType:    r.mimeType,
		})
	}
	return out
}

func (s *Server) visiblePromptInfos(principal *Principal) []PromptInfo {
	out := make([]PromptInfo, 0, len(s.prompts))
	for _, p := range s.prompts {
		if p.adminOnly && !principal.IsAdmin {
			continue
		}
		out = append(out, PromptInfo{
			Name:        p.name,
			Description: p.description,
			Arguments:   p.arguments,
		})
	}
	return out
}

// ==================== 响应输出与 SSE 协商 ====================

func clientWantsSSE(r *http.Request) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-MCP-Stream")), "true") ||
		strings.TrimSpace(r.Header.Get("X-MCP-Stream")) == "1" {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	hasSSE := strings.Contains(accept, "text/event-stream")
	hasJSON := strings.Contains(accept, "application/json")
	return hasSSE && !hasJSON
}

func (s *Server) writeRPC(w http.ResponseWriter, statusCode int, sse bool, resp JSONRPCResponse) {
	b, _ := json.Marshal(resp)
	if sse && statusCode == http.StatusOK {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	_, _ = w.Write(b)
}

func rpcError(id any, code int, msg string, data any) JSONRPCResponse {
	return JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &JSONRPCErrorBody{
			Code:    code,
			Message: msg,
			Data:    data,
		},
	}
}

func writeJSON(w http.ResponseWriter, statusCode int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(v)
}
