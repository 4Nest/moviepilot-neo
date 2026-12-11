package api

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/mcp"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/internal/workflow"
)

func (s *Server) registerWorkflowPluginMCPRoutes() {
	// /api/v1/workflow/*
	s.mux.HandleFunc("GET /api/v1/workflow", s.RequireAdmin(s.handleListWorkflows))
	s.mux.HandleFunc("GET /api/v1/workflow/{$}", s.RequireAdmin(s.handleListWorkflows))
	s.mux.HandleFunc("POST /api/v1/workflow", s.RequireInteractiveAdmin(s.handleCreateWorkflow))
	s.mux.HandleFunc("POST /api/v1/workflow/{$}", s.RequireInteractiveAdmin(s.handleCreateWorkflow))
	s.mux.HandleFunc("POST /api/v1/workflow/simulate", s.RequireAdmin(s.handleSimulateWorkflow))
	s.mux.HandleFunc("GET /api/v1/workflow/actions", s.RequireAdmin(s.handleWorkflowActions))
	s.mux.HandleFunc("GET /api/v1/workflow/{id}", s.RequireAdmin(s.handleGetWorkflow))
	s.mux.HandleFunc("PUT /api/v1/workflow/{id}", s.RequireInteractiveAdmin(s.handleUpdateWorkflow))
	s.mux.HandleFunc("DELETE /api/v1/workflow/{id}", s.RequireInteractiveAdmin(s.handleDeleteWorkflow))
	s.mux.HandleFunc("POST /api/v1/workflow/{id}/start", s.RequireInteractiveAdmin(s.handleStartWorkflow))
	s.mux.HandleFunc("POST /api/v1/workflow/{id}/pause", s.RequireInteractiveAdmin(s.handlePauseWorkflow))
	s.mux.HandleFunc("POST /api/v1/workflow/{id}/run", s.RequireInteractiveAdmin(s.handleRunWorkflow))
	s.mux.HandleFunc("POST /api/v1/workflow/{id}/reset", s.RequireInteractiveAdmin(s.handleResetWorkflow))

	// /api/v1/plugin/*（双模 JSON UI Schema + 轻量共享 ESM 静态托管 + Action 代理 + 单插件热启停/重载）
	s.mux.HandleFunc("GET /api/v1/plugin/{$}", s.RequireAdmin(s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugin", s.RequireAdmin(s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugin/installed", s.RequireAdmin(s.handleListPlugins))
	s.mux.HandleFunc("GET /api/v1/plugin/nav", s.RequireUser(s.handlePluginSidebarNav))
	s.mux.HandleFunc("GET /api/v1/plugin/page/{id}", s.RequireAdmin(s.handlePluginUISchema))
	s.mux.HandleFunc("GET /api/v1/plugin/reload/{id}", s.RequireInteractiveAdmin(s.handleReloadPlugin))
	s.mux.HandleFunc("GET /api/v1/plugin/{id}", s.RequireAdmin(s.handleGetPluginDetail))
	s.mux.HandleFunc("PUT /api/v1/plugin/{id}", s.RequireInteractiveAdmin(s.handleUpdatePluginConfig))
	s.mux.HandleFunc("POST /api/v1/plugin/{id}/start", s.RequireInteractiveAdmin(s.handleStartPlugin))
	s.mux.HandleFunc("POST /api/v1/plugin/{id}/stop", s.RequireInteractiveAdmin(s.handleStopPlugin))
	s.mux.HandleFunc("POST /api/v1/plugin/{id}/reset", s.RequireInteractiveAdmin(s.handleResetPlugin))
	// 阶段 A6 透明代理 / 签名、Stage B 短时流端点、阶段 C3 去中心化源与安装治理路由
	s.registerPluginEcosystemRoutes()
	// 统一分发深层插件路径：/plugin/assets/{id}/{filepath...} 与 /plugin/{id}/action/{action...}（GET 自动涵盖 HEAD）
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		s.mux.HandleFunc(m+" /api/v1/plugin/{seg1}/{seg2}/{rest...}", s.handlePluginDeepRoute)
	}

	// /api/v1/mcp/keys（交互式活跃用户管理本人 mpm_ 令牌，超管可附加 ?all=true 管理全站；严禁 API_TOKEN 越权）与 /api/v1/mcp（Streamable HTTP 2.0）
	s.mux.HandleFunc("GET /api/v1/mcp/keys", s.RequireInteractiveUser(s.handleListMCPKeys))
	s.mux.HandleFunc("POST /api/v1/mcp/keys", s.RequireInteractiveUser(s.handleCreateMCPKey))
	s.mux.HandleFunc("DELETE /api/v1/mcp/keys/{key_id}", s.RequireInteractiveUser(s.handleDeleteMCPKey))
	if s.deps.MCPServer != nil {
		s.mux.Handle("/api/v1/mcp", http.StripPrefix("/api/v1/mcp", s.deps.MCPServer))
		s.mux.Handle("/api/v1/mcp/", http.StripPrefix("/api/v1/mcp", s.deps.MCPServer))
	}
}

// ==================== /api/v1/workflow/* ====================

func (s *Server) handleListWorkflows(w http.ResponseWriter, r *http.Request) {
	list, err := s.deps.DB.ListWorkflows(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询工作流列表失败")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	row, err := s.deps.DB.GetWorkflowByID(r.Context(), id)
	if err != nil || row == nil {
		writeDetailError(w, http.StatusNotFound, "工作流不存在")
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (s *Server) handleCreateWorkflow(w http.ResponseWriter, r *http.Request) {
	var row db.WorkflowRow
	if err := decodeJSONBody(r, &row); err != nil || strings.TrimSpace(row.Name) == "" {
		writeDetailError(w, http.StatusBadRequest, "工作流参数无效")
		return
	}
	saved, err := s.deps.DB.CreateWorkflow(r.Context(), &row)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "创建工作流失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: saved})
}

func (s *Server) handleUpdateWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	var incoming db.WorkflowRow
	if err := decodeJSONBody(r, &incoming); err != nil {
		writeDetailError(w, http.StatusBadRequest, "工作流画布 JSON 无效")
		return
	}
	incoming.ID = id
	// 严格保护：保存画布仅更新定义列，绝不覆盖数据库既有 execution_state / run_count / last_time！
	if err := s.deps.DB.UpdateWorkflowCanvas(r.Context(), &incoming); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存工作流画布失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "工作流画布已保存（运行态已保留）"})
}

func (s *Server) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	if s.deps.Scheduler != nil {
		s.deps.Scheduler.RemoveWorkflowJob(id)
	}
	if err := s.deps.DB.DeleteWorkflow(r.Context(), id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除工作流失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleStartWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.deps.DB.UpdateWorkflowStateOnly(r.Context(), id, "W"); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "启用工作流失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handlePauseWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.deps.DB.UpdateWorkflowStateOnly(r.Context(), id, "P"); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "暂停工作流失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleResetWorkflow(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.deps.DB.UpdateWorkflowRuntimeState(r.Context(), id, "W", "", "", 0, map[string]any{}, map[string]any{}); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "重置工作流状态失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleRunWorkflow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || s.deps.WorkflowEngine == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "工作流引擎不可用"})
		return
	}
	row, err := s.deps.DB.GetWorkflowByID(ctx, id)
	if err != nil || row == nil {
		writeDetailError(w, http.StatusNotFound, "工作流不存在")
		return
	}
	wf, err := decodeWorkflowFromRow(row)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	fromBegin := r.URL.Query().Get("from_begin") != "false"
	res := s.deps.WorkflowEngine.Execute(ctx, wf, fromBegin, nil)
	finalState := "S"
	if !res.Success {
		finalState = "F"
	}
	_ = s.deps.DB.UpdateWorkflowRuntimeState(ctx, id, finalState, "", res.ErrMsg, row.RunCount+1, row.Context, row.ExecutionState)
	writeJSON(w, http.StatusOK, APIResponse{Success: res.Success, Message: res.ErrMsg, Data: res})
}

func (s *Server) handleSimulateWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.deps.WorkflowSim == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "工作流推演沙盒未初始化"})
		return
	}
	var req workflow.WorkflowSimulateRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "推演请求参数无效")
		return
	}
	resp := s.deps.WorkflowSim.Simulate(r.Context(), req)
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: resp})
}

func (s *Server) handleWorkflowActions(w http.ResponseWriter, _ *http.Request) {
	if s.deps.WorkflowEngine != nil && s.deps.WorkflowEngine.Registry != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: s.deps.WorkflowEngine.Registry.ListActions()})
		return
	}
	reg := workflow.NewRegistry()
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: reg.ListActions()})
}

// ==================== /api/v1/plugin/* ====================

func (s *Server) handleListPlugins(w http.ResponseWriter, _ *http.Request) {
	if s.deps.PluginManager != nil {
		writeJSON(w, http.StatusOK, s.deps.PluginManager.ListPluginDetails())
		return
	}
	if s.deps.PluginHost != nil {
		writeJSON(w, http.StatusOK, s.deps.PluginHost.ListPlugins(nil))
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) handlePluginSidebarNav(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	isSuper := p != nil && p.User != nil && p.User.IsSuperuser
	if s.deps.PluginManager != nil {
		writeJSON(w, http.StatusOK, s.deps.PluginManager.GetSidebarNav(isSuper))
		return
	}
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) handleGetPluginDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginManager != nil {
		if d := s.deps.PluginManager.GetPluginDetail(id); d != nil {
			writeJSON(w, http.StatusOK, d)
			return
		}
	}
	writeDetailError(w, http.StatusNotFound, "插件不存在")
}

func (s *Server) handleUpdatePluginConfig(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginManager == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "插件宿主未启用"})
		return
	}
	var cfg map[string]any
	if err := decodeJSONBody(r, &cfg); err != nil {
		writeDetailError(w, http.StatusBadRequest, "插件配置无效")
		return
	}
	if err := s.deps.PluginManager.SavePluginConfig(r.Context(), id, cfg); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "插件配置已保存并热生效"})
}

func (s *Server) handlePluginUISchema(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginHost == nil {
		writeDetailError(w, http.StatusNotFound, "插件宿主未启用")
		return
	}
	schema, err := s.deps.PluginHost.GetPluginUISchema(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: schema})
}

func (s *Server) handleReloadPlugin(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginHost == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "插件宿主未启用"})
		return
	}
	if err := s.deps.PluginHost.ReloadPlugin(r.Context(), id); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "插件已热重载"})
}

func (s *Server) handleStartPlugin(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginHost == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "插件宿主未启用"})
		return
	}
	if err := s.deps.PluginHost.StartPlugin(r.Context(), id); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleStopPlugin(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginHost == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "插件宿主未启用"})
		return
	}
	if err := s.deps.PluginHost.StopPlugin(r.Context(), id); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleResetPlugin(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if s.deps.PluginManager == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "插件宿主未启用"})
		return
	}
	if err := s.deps.PluginManager.ResetPlugin(r.Context(), id); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handlePluginDeepRoute(w http.ResponseWriter, r *http.Request) {
	seg1 := strings.TrimSpace(r.PathValue("seg1"))
	seg2 := strings.TrimSpace(r.PathValue("seg2"))
	rest := strings.TrimSpace(r.PathValue("rest"))
	if seg1 == "assets" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if s.deps.PluginManager == nil {
			writeDetailError(w, http.StatusNotFound, "插件资产不可用")
			return
		}
		s.deps.PluginManager.ServeAsset(w, r, seg2, rest)
		return
	}
	if seg2 == "action" {
		s.RequireAdmin(func(rw http.ResponseWriter, req *http.Request) {
			s.proxyPluginAction(rw, req, seg1, "/"+strings.TrimLeft(rest, "/"))
		})(w, r)
		return
	}
	writeDetailError(w, http.StatusNotFound, "插件接口路径不存在")
}

func (s *Server) proxyPluginAction(w http.ResponseWriter, r *http.Request, id, action string) {
	if s.deps.PluginHost == nil {
		writeDetailError(w, http.StatusServiceUnavailable, "插件宿主未启用")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	query := make(map[string]string, len(r.URL.Query()))
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			query[k] = vals[0]
		}
	}
	ctx := r.Context()
	if p, ok := PrincipalFromContext(ctx); ok && p.User != nil {
		ctx = pluginhost.WithActionContext(ctx, pluginhost.ActionContext{
			Actor:       p.User.Name,
			IsSuperuser: p.User.IsSuperuser,
		})
	}
	status, respBody, contentType, err := s.deps.PluginHost.InvokeAction(ctx, id, action, r.Method, body, query)
	if err != nil {
		writeDetailError(w, http.StatusBadGateway, err.Error())
		return
	}
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(respBody)
}

// ==================== /api/v1/mcp/keys ====================

func (s *Server) handleListMCPKeys(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	if p.User.IsSuperuser && strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("all")), "true") {
		keys, err := s.deps.DB.ListAllMcpApiKeys(r.Context())
		if err != nil {
			writeDetailError(w, http.StatusInternalServerError, "查询全部 MCP 个人密钥失败")
			return
		}
		writeJSON(w, http.StatusOK, keys)
		return
	}
	keys, err := s.deps.DB.ListMcpApiKeysByUser(r.Context(), p.User.ID, userOwnerIdentity(p.User))
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询 MCP 个人密钥失败")
		return
	}
	writeJSON(w, http.StatusOK, keys)
}

func (s *Server) handleCreateMCPKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	var req struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"expires_in_days,omitempty"`
		ExpiresDays   int    `json:"expires_days,omitempty"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "参数无效")
		return
	}
	if req.ExpiresInDays <= 0 && req.ExpiresDays > 0 {
		req.ExpiresInDays = req.ExpiresDays
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "MCP Personal Key"
	}
	keyID, keyPrefix, plaintext, keyHash, err := mcp.GeneratePersonalKey()
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "生成 MCP 个人密钥失败")
		return
	}
	var exp *time.Time
	if req.ExpiresInDays > 0 {
		t := time.Now().UTC().AddDate(0, 0, req.ExpiresInDays)
		exp = &t
	}
	ownerID := userOwnerIdentity(p.User)
	saved, err := s.deps.DB.CreateMcpApiKey(ctx, &db.McpApiKey{
		UserID:        p.User.ID,
		OwnerIdentity: ownerID,
		KeyID:         keyID,
		KeyHash:       keyHash,
		KeyPrefix:     keyPrefix,
		Name:          name,
		ExpiresAt:     exp,
	})
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "持久化 MCP 个人密钥失败")
		return
	}
	// 明文仅在创建瞬间返回给用户一次，数据库绝不存储明文
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         saved.ID,
		"key_id":     saved.KeyID,
		"key_prefix": saved.KeyPrefix,
		"name":       saved.Name,
		"created_at": saved.CreatedAt,
		"expires_at": saved.ExpiresAt,
		"api_key":    plaintext,
	})
}

func (s *Server) handleDeleteMCPKey(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	keyID := strings.TrimSpace(r.PathValue("key_id"))
	deleted, err := s.deps.DB.DeleteMcpApiKey(r.Context(), p.User.ID, keyID, userOwnerIdentity(p.User))
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "吊销 MCP 密钥失败")
		return
	}
	// 超级管理员允许吊销任意用户的泄露密钥；非超管严禁越权删除他人密钥
	if !deleted && p.User.IsSuperuser {
		deleted, err = s.deps.DB.DeleteMcpApiKeyByKeyID(r.Context(), keyID)
		if err != nil {
			writeDetailError(w, http.StatusInternalServerError, "吊销 MCP 密钥失败")
			return
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: deleted})
}
