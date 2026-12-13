package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/mcp"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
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

// ==================== 工作流载荷脱敏与执行器/调度器/EventBus 生命周期联动 ====================

const workflowSensitiveMask = "******"

var reWorkflowURLSensitiveParam = regexp.MustCompile(`(?i)([?&](?:passkey|authkey|apikey|api_key|token|sign|cookie|secret)=)([^&#\s]+)`)

func isWorkflowSensitiveKey(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "" || lk == "tokens" {
		return false
	}
	for _, marker := range []string{
		"site_cookie",
		"cookie",
		"apikey",
		"api_key",
		"token",
		"password",
		"passwd",
		"passkey",
		"authkey",
		"secret",
	} {
		if strings.Contains(lk, marker) {
			return true
		}
	}
	return false
}

func isWorkflowURLKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "enclosure", "page_url", "url", "link", "download_url":
		return true
	default:
		return false
	}
}

func sanitizeWorkflowURLString(raw string) string {
	if raw == "" {
		return ""
	}
	return reWorkflowURLSensitiveParam.ReplaceAllString(raw, "${1}"+workflowSensitiveMask)
}

func sanitizeWorkflowKV(k string, item any) any {
	if isWorkflowSensitiveKey(k) {
		switch v := item.(type) {
		case nil:
			return nil
		case string:
			if strings.TrimSpace(v) == "" {
				return ""
			}
			return workflowSensitiveMask
		case map[string]any, []any, []map[string]any, []string:
			// 结构化对象或切片不整块替换为掩码，仅递归脱敏内部标量敏感键
			return sanitizeWorkflowValue(v)
		default:
			return v
		}
	}
	if isWorkflowURLKey(k) {
		if s, ok := item.(string); ok {
			return sanitizeWorkflowURLString(s)
		}
	}
	return sanitizeWorkflowValue(item)
}

func sanitizeWorkflowValue(val any) any {
	switch v := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = sanitizeWorkflowKV(k, item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeWorkflowValue(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(v))
		for i, item := range v {
			if m, ok := sanitizeWorkflowValue(item).(map[string]any); ok {
				out[i] = m
			}
		}
		return out
	case []string:
		out := make([]string, len(v))
		copy(out, v)
		return out
	default:
		return val
	}
}

func sanitizeWorkflowActions(actions []any) []any {
	if actions == nil {
		return nil
	}
	out := make([]any, len(actions))
	for i, item := range actions {
		out[i] = sanitizeWorkflowValue(item)
	}
	return out
}

func preserveWorkflowActionsSecrets(existing, incoming []any) []any {
	if incoming == nil || len(existing) == 0 {
		return incoming
	}
	byID := make(map[string]any, len(existing))
	for _, item := range existing {
		if m, ok := item.(map[string]any); ok {
			if idStr, ok := m["id"].(string); ok {
				idStr = strings.TrimSpace(idStr)
				if idStr != "" {
					byID[idStr] = item
				}
			}
		}
	}
	out := make([]any, len(incoming))
	for i, item := range incoming {
		var orig any
		if incMap, ok := item.(map[string]any); ok {
			if idStr, ok := incMap["id"].(string); ok {
				if matched, exists := byID[strings.TrimSpace(idStr)]; exists {
					orig = matched
				}
			}
		}
		if orig == nil && i < len(existing) {
			orig = existing[i]
		}
		if orig != nil {
			out[i] = config.PreserveMaskedSecrets(orig, item)
		} else {
			out[i] = item
		}
	}
	return out
}

func sanitizeWorkflowMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	if out, ok := sanitizeWorkflowValue(m).(map[string]any); ok {
		return out
	}
	return m
}

func trimAndSanitizeListWorkflowContext(ctxMap map[string]any) map[string]any {
	if len(ctxMap) == 0 {
		return nil
	}
	out := make(map[string]any)
	for k, v := range ctxMap {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "torrents", "medias", "fileitems", "downloads", "sites", "subscribes", "node_outputs", "artifacts", "execute_history", "runtime_state", "current_action_runtime", "last_outputs":
			// 列表视图裁剪重型上下文载荷，避免大包与冗余数据拖垮列表接口
			continue
		}
		out[k] = sanitizeWorkflowKV(k, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildPersistedWorkflowContextMap 构建落盘摘要上下文（剔除大体积中间切片、嵌套 runtime_state 与演员/推荐明细，保留运行历史、进度与计数），将单行 PostgreSQL TOAST 从 21MB 压降至 <30KB。
func buildPersistedWorkflowContextMap(ac *workflow.ActionContext) map[string]any {
	if ac == nil {
		return nil
	}
	out := map[string]any{
		"progress": ac.Progress,
	}
	if len(ac.ExecuteHistory) > 0 {
		hist := ac.ExecuteHistory
		if len(hist) > 64 {
			hist = hist[len(hist)-64:]
		}
		out["execute_history"] = hist
	}
	if len(ac.WorkflowContext) > 0 {
		out["workflow_context"] = sanitizeWorkflowMap(ac.WorkflowContext)
	}
	if len(ac.RuntimeState) > 0 {
		rt := make(map[string]any, 8)
		for k, v := range ac.RuntimeState {
			switch k {
			case "current_action_runtime", "last_outputs":
				continue
			default:
				rt[k] = sanitizeWorkflowValue(v)
			}
		}
		if len(rt) > 0 {
			out["runtime_state"] = rt
		}
	}
	summary := map[string]int{
		"torrents":   len(ac.Torrents),
		"medias":     len(ac.Medias),
		"fileitems":  len(ac.FileItems),
		"downloads":  len(ac.Downloads),
		"subscribes": len(ac.Subscribes),
		"sites":      len(ac.Sites),
	}
	out["summary_counts"] = summary
	return out
}

// buildPersistedWorkflowStateMap 构建落盘摘要执行态（完整保留 Incremental 去重水位线、ActionCache、Nodes 状态与 Errors，剥离巨型 Outputs 与套娃 Runtime 字段）。
func buildPersistedWorkflowStateMap(st *workflow.ExecutionState) map[string]any {
	if st == nil {
		return nil
	}
	compact := map[string]any{
		"version": st.Version,
	}
	if len(st.Nodes) > 0 {
		compact["nodes"] = st.Nodes
	}
	if len(st.Errors) > 0 {
		compact["errors"] = st.Errors
	}
	if len(st.Incremental) > 0 {
		compact["incremental"] = st.Incremental
	}
	if len(st.ActionCache) > 0 {
		compact["action_cache"] = st.ActionCache
	}
	if len(st.Runtime) > 0 {
		rt := make(map[string]any, 8)
		for k, v := range st.Runtime {
			switch k {
			case "current_action_runtime", "last_outputs":
				continue
			default:
				rt[k] = sanitizeWorkflowValue(v)
			}
		}
		if len(rt) > 0 {
			compact["runtime"] = rt
		}
	}
	return compact
}

func sanitizeWorkflowRow(row *db.WorkflowRow) {
	if row == nil {
		return
	}
	row.Actions = sanitizeWorkflowActions(row.Actions)
	row.ExecutionState = sanitizeWorkflowMap(row.ExecutionState)
	row.Context = sanitizeWorkflowMap(row.Context)
	row.EventConditions = sanitizeWorkflowMap(row.EventConditions)
	row.ExecutionConfig = sanitizeWorkflowMap(row.ExecutionConfig)
}

// sanitizeExecuteResult 对执行结果执行就地字段级脱敏，避免重复多轮 JSON Marshal/Unmarshal 与整树深拷贝。
func sanitizeExecuteResult(res *workflow.ExecuteResult) {
	if res == nil {
		return
	}
	if res.Context != nil {
		for i := range res.Context.Torrents {
			if res.Context.Torrents[i].TorrentInfo != nil {
				res.Context.Torrents[i].TorrentInfo.SiteCookie = ""
				res.Context.Torrents[i].TorrentInfo.Enclosure = sanitizeWorkflowURLString(res.Context.Torrents[i].TorrentInfo.Enclosure)
				res.Context.Torrents[i].TorrentInfo.PageURL = sanitizeWorkflowURLString(res.Context.Torrents[i].TorrentInfo.PageURL)
			}
		}
		if len(res.Context.WorkflowContext) > 0 {
			res.Context.WorkflowContext = sanitizeWorkflowMap(res.Context.WorkflowContext)
		}
		if len(res.Context.RuntimeState) > 0 {
			delete(res.Context.RuntimeState, "current_action_runtime")
			res.Context.RuntimeState = sanitizeWorkflowMap(res.Context.RuntimeState)
		}
		if len(res.Context.NodeOutputs) > 0 {
			for nid, out := range res.Context.NodeOutputs {
				res.Context.NodeOutputs[nid] = sanitizeWorkflowMap(out)
			}
		}
	}
	if res.ExecutionState != nil {
		if len(res.ExecutionState.Outputs) > 0 {
			for nid, out := range res.ExecutionState.Outputs {
				res.ExecutionState.Outputs[nid] = sanitizeWorkflowMap(out)
			}
		}
		if len(res.ExecutionState.Runtime) > 0 {
			delete(res.ExecutionState.Runtime, "current_action_runtime")
			res.ExecutionState.Runtime = sanitizeWorkflowMap(res.ExecutionState.Runtime)
		}
	}
}

func structToMapAny(v any) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func eventPayloadToMap(payload any) map[string]any {
	if payload == nil {
		return map[string]any{}
	}
	if m, ok := payload.(map[string]any); ok {
		return m
	}
	if m, err := structToMapAny(payload); err == nil && m != nil {
		return m
	}
	return map[string]any{"value": payload}
}

// ExecuteAndPersistWorkflow 执行工作流并将脱敏后的最新 Context / ExecutionState / RunCount 写回数据库。
func ExecuteAndPersistWorkflow(
	ctx context.Context,
	database *db.DB,
	engine *workflow.Engine,
	row *db.WorkflowRow,
	fromBegin bool,
	eventType string,
	eventPayload map[string]any,
) (workflow.ExecuteResult, error) {
	if engine == nil {
		return workflow.ExecuteResult{Success: false, ErrMsg: "工作流引擎不可用"}, errors.New("工作流引擎不可用")
	}
	if row == nil {
		return workflow.ExecuteResult{Success: false, ErrMsg: "工作流不存在"}, errors.New("工作流不存在")
	}
	wf, err := decodeWorkflowFromRow(row)
	if err != nil {
		return workflow.ExecuteResult{Success: false, ErrMsg: err.Error(), Err: err}, err
	}
	if eventType != "" {
		if wf.Context == nil {
			wf.Context = workflow.NewActionContext()
		}
		wf.Context.EnsurePartitions()
		wf.Context.WorkflowContext["event_type"] = eventType
		if eventPayload != nil {
			wf.Context.WorkflowContext["event_data"] = sanitizeWorkflowMap(eventPayload)
		}
	}

	var (
		stepMu   sync.Mutex
		lastNode string
	)
	onStart := func() {
		if database != nil && row.ID > 0 {
			_ = database.UpdateWorkflowProgress(context.Background(), row.ID, "R", "准备执行...")
		}
	}
	progressCB := func(act workflow.Action, _ bool) {
		if database == nil || row.ID <= 0 {
			return
		}
		label := strings.TrimSpace(act.Name)
		if label == "" {
			label = act.ID
		}
		stepMu.Lock()
		changed := label != "" && label != lastNode
		if changed {
			lastNode = label
		}
		stepMu.Unlock()
		if changed {
			// onStart 已写入 state='R'，节点进度仅更新无索引列 current_action 以保留 PostgreSQL HOT Update
			_ = database.UpdateWorkflowProgress(context.Background(), row.ID, "", label)
		}
	}

	res := engine.ExecuteWithProgressHook(ctx, wf, fromBegin, onStart, progressCB)
	if errors.Is(res.Err, workflow.ErrWorkflowAlreadyRunning) {
		return res, res.Err
	}

	finalState := "S"
	curAction := ""
	if !res.Success {
		finalState = "F"
		if res.ExecutionState != nil {
			for nodeID := range res.ExecutionState.Errors {
				curAction = nodeID
				break
			}
		}
	}

	sanitizeExecuteResult(&res)
	ctxMap := row.Context
	if res.Context != nil {
		ctxMap = buildPersistedWorkflowContextMap(res.Context)
	}
	stateMap := row.ExecutionState
	if res.ExecutionState != nil {
		stateMap = buildPersistedWorkflowStateMap(res.ExecutionState)
	}
	if database != nil {
		_ = database.UpdateWorkflowRuntimeState(ctx, row.ID, finalState, curAction, res.ErrMsg, row.RunCount+1, ctxMap, stateMap)
	}
	return res, nil
}

type workflowEventEntry struct {
	eventType string
	unsub     func()
}

type workflowEventHub struct {
	mu      sync.Mutex
	gen     map[int64]uint64
	entries map[int64]workflowEventEntry
}

var (
	wfEventHubsMu sync.Mutex
	wfEventHubs   = make(map[*eventbus.Bus]*workflowEventHub)
)

func getOrCreateWorkflowEventHub(bus *eventbus.Bus, create bool) *workflowEventHub {
	if bus == nil {
		return nil
	}
	wfEventHubsMu.Lock()
	defer wfEventHubsMu.Unlock()
	hub := wfEventHubs[bus]
	if hub == nil && create {
		hub = &workflowEventHub{
			gen:     make(map[int64]uint64),
			entries: make(map[int64]workflowEventEntry),
		}
		wfEventHubs[bus] = hub
	}
	return hub
}

func makeWorkflowSchedulerJob(database *db.DB, engine *workflow.Engine, workflowID int64) scheduler.JobFunc {
	return func(jobCtx context.Context, _ scheduler.ProgressReporter) error {
		if database == nil || engine == nil {
			return nil
		}
		cur, err := database.GetWorkflowByID(jobCtx, workflowID)
		if err != nil {
			return err
		}
		if cur == nil || strings.ToUpper(strings.TrimSpace(cur.State)) == "P" {
			scheduler.SetJobOutcome(jobCtx, scheduler.JobOutcome{
				Changed: false,
				Summary: "工作流已暂停或不存在，跳过执行",
			})
			return nil
		}
		res, execErr := ExecuteAndPersistWorkflow(jobCtx, database, engine, cur, true, "", nil)
		if errors.Is(execErr, workflow.ErrWorkflowAlreadyRunning) {
			scheduler.SetJobOutcome(jobCtx, scheduler.JobOutcome{
				Changed: false,
				Summary: "工作流正在执行中，跳过重叠触发",
			})
			return nil
		}
		if execErr != nil {
			return execErr
		}
		if !res.Success {
			msg := strings.TrimSpace(res.ErrMsg)
			if msg == "" {
				msg = "工作流执行失败"
			}
			return errors.New(msg)
		}
		scheduler.SetJobOutcome(jobCtx, scheduler.JobOutcome{
			Changed: true,
			Summary: fmt.Sprintf("工作流[%s]执行完成", cur.Name),
		})
		return nil
	}
}

func syncWorkflowEventSubscription(database *db.DB, engine *workflow.Engine, bus *eventbus.Bus, row *db.WorkflowRow, active bool) {
	if bus == nil || row == nil || row.ID <= 0 {
		return
	}
	targetEv := strings.TrimSpace(row.EventType)
	hub := getOrCreateWorkflowEventHub(bus, active)
	if hub == nil {
		return
	}

	if !active || targetEv == "" {
		hub.mu.Lock()
		hub.gen[row.ID]++
		prev, exists := hub.entries[row.ID]
		if exists {
			delete(hub.entries, row.ID)
		}
		hub.mu.Unlock()
		if exists && prev.unsub != nil {
			prev.unsub()
		}
		return
	}

	hub.mu.Lock()
	if cur, exists := hub.entries[row.ID]; exists && cur.eventType == targetEv {
		// 相同事件类型已订阅，直接复用，防止重复订阅
		hub.mu.Unlock()
		return
	}
	hub.gen[row.ID]++
	expectedGen := hub.gen[row.ID]
	prev, hadPrev := hub.entries[row.ID]
	if hadPrev {
		delete(hub.entries, row.ID)
	}
	hub.mu.Unlock()

	if hadPrev && prev.unsub != nil {
		prev.unsub()
	}

	if database == nil || engine == nil {
		return
	}
	wfID := row.ID
	unsub := bus.Subscribe(domain.EventType(targetEv), func(evCtx context.Context, ev domain.Event) {
		cur, err := database.GetWorkflowByID(evCtx, wfID)
		if err != nil || cur == nil || strings.ToUpper(strings.TrimSpace(cur.State)) == "P" {
			return
		}
		if !strings.EqualFold(strings.TrimSpace(cur.TriggerType), "event") || strings.TrimSpace(cur.EventType) != targetEv {
			return
		}
		evMap := eventPayloadToMap(ev.Payload)
		if len(cur.EventConditions) > 0 && !workflow.MatchEventConditions(cur.EventConditions, evMap) {
			return
		}
		_, _ = ExecuteAndPersistWorkflow(evCtx, database, engine, cur, true, targetEv, evMap)
	})

	hub.mu.Lock()
	if hub.gen[wfID] != expectedGen {
		// 并发期间状态已再次变更，立即撤销本次过期订阅
		hub.mu.Unlock()
		unsub()
		return
	}
	hub.entries[wfID] = workflowEventEntry{eventType: targetEv, unsub: unsub}
	hub.mu.Unlock()
}

// SyncWorkflowTrigger 根据工作流最新状态同步调度器 Cron 任务与 EventBus 订阅（暂停 "P" 时自动移除，活跃 timer/event 自动热更新）。
func SyncWorkflowTrigger(
	_ context.Context,
	database *db.DB,
	sched *scheduler.Scheduler,
	engine *workflow.Engine,
	bus *eventbus.Bus,
	row *db.WorkflowRow,
	logger *slog.Logger,
) {
	if row == nil || row.ID <= 0 {
		return
	}
	state := strings.ToUpper(strings.TrimSpace(row.State))
	trigType := strings.ToLower(strings.TrimSpace(row.TriggerType))
	if trigType == "" {
		trigType = "timer"
	}

	if state == "P" {
		UnsyncWorkflowTrigger(sched, bus, row.ID)
		return
	}

	switch trigType {
	case "timer":
		syncWorkflowEventSubscription(database, engine, bus, row, false)
		timerExpr := strings.TrimSpace(row.Timer)
		if timerExpr == "" || sched == nil {
			if sched != nil {
				sched.RemoveWorkflowJob(row.ID)
			}
			return
		}
		if err := sched.UpsertWorkflowJob(row.ID, row.Name, timerExpr, makeWorkflowSchedulerJob(database, engine, row.ID)); err != nil && logger != nil {
			logger.Warn("注册定时工作流失败", "wf_id", row.ID, "name", row.Name, "timer", timerExpr, "error", err.Error())
		}
	case "event":
		if sched != nil {
			sched.RemoveWorkflowJob(row.ID)
		}
		syncWorkflowEventSubscription(database, engine, bus, row, strings.TrimSpace(row.EventType) != "")
	default:
		UnsyncWorkflowTrigger(sched, bus, row.ID)
	}
}

// UnsyncWorkflowTrigger 从调度器与 EventBus 同时摘除指定工作流。
func UnsyncWorkflowTrigger(sched *scheduler.Scheduler, bus *eventbus.Bus, workflowID int64) {
	if workflowID <= 0 {
		return
	}
	if sched != nil {
		sched.RemoveWorkflowJob(workflowID)
	}
	if bus != nil {
		if hub := getOrCreateWorkflowEventHub(bus, false); hub != nil {
			hub.mu.Lock()
			prev, exists := hub.entries[workflowID]
			if exists {
				delete(hub.entries, workflowID)
			}
			hub.mu.Unlock()
			if exists && prev.unsub != nil {
				prev.unsub()
			}
		}
	}
}

// BootstrapWorkflowTriggers 启动时加载所有非暂停（state != "P"）的 timer/event 工作流注册到调度器与事件总线，返回停机清理函数。
func BootstrapWorkflowTriggers(
	ctx context.Context,
	database *db.DB,
	sched *scheduler.Scheduler,
	engine *workflow.Engine,
	bus *eventbus.Bus,
	logger *slog.Logger,
) func() {
	if database != nil {
		rows, err := database.ListWorkflows(ctx)
		if err != nil {
			if logger != nil {
				logger.WarnContext(ctx, "启动加载工作流列表失败", "error", err.Error())
			}
		} else {
			for i := range rows {
				SyncWorkflowTrigger(ctx, database, sched, engine, bus, &rows[i], logger)
			}
		}
	}
	return func() {
		if bus == nil {
			return
		}
		wfEventHubsMu.Lock()
		hub := wfEventHubs[bus]
		if hub != nil {
			delete(wfEventHubs, bus)
		}
		wfEventHubsMu.Unlock()
		if hub != nil {
			hub.mu.Lock()
			unsubs := make([]func(), 0, len(hub.entries))
			for id, ent := range hub.entries {
				if ent.unsub != nil {
					unsubs = append(unsubs, ent.unsub)
				}
				delete(hub.entries, id)
				delete(hub.gen, id)
			}
			hub.mu.Unlock()
			for _, u := range unsubs {
				u()
			}
		}
	}
}

func (s *Server) workflowLogger() *slog.Logger {
	if s.deps.Logs != nil {
		return s.deps.Logs.Logger(domain.ScopeWorkflow)
	}
	return nil
}

func (s *Server) syncWorkflowTriggerByID(ctx context.Context, id int64) {
	if id <= 0 || s.deps.DB == nil {
		return
	}
	row, err := s.deps.DB.GetWorkflowByID(ctx, id)
	if err != nil || row == nil {
		return
	}
	SyncWorkflowTrigger(ctx, s.deps.DB, s.deps.Scheduler, s.deps.WorkflowEngine, s.deps.Bus, row, s.workflowLogger())
}

// ==================== /api/v1/workflow/* ====================

func (s *Server) handleListWorkflows(w http.ResponseWriter, r *http.Request) {
	includeDetails := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("include_details")), "true")
	var (
		list []db.WorkflowRow
		err  error
	)
	if includeDetails {
		list, err = s.deps.DB.ListWorkflows(r.Context())
	} else {
		// 列表默认走数据库列投影，绝不拖回 25-55MB context/execution_state TOAST 数据
		list, err = s.deps.DB.ListWorkflowSummaries(r.Context())
	}
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询工作流列表失败")
		return
	}
	for i := range list {
		list[i].Actions = sanitizeWorkflowActions(list[i].Actions)
		if !includeDetails {
			list[i].ExecutionState = nil
			list[i].Context = nil
		} else {
			list[i].ExecutionState = sanitizeWorkflowMap(list[i].ExecutionState)
			list[i].Context = trimAndSanitizeListWorkflowContext(list[i].Context)
		}
		list[i].EventConditions = sanitizeWorkflowMap(list[i].EventConditions)
		list[i].ExecutionConfig = sanitizeWorkflowMap(list[i].ExecutionConfig)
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
	sanitizeWorkflowRow(row)
	writeJSON(w, http.StatusOK, row)
}

func (s *Server) handleCreateWorkflow(w http.ResponseWriter, r *http.Request) {
	var row db.WorkflowRow
	if err := decodeJSONBody(r, &row); err != nil || strings.TrimSpace(row.Name) == "" {
		writeDetailError(w, http.StatusBadRequest, "工作流参数无效")
		return
	}
	row.ExecutionState = sanitizeWorkflowMap(row.ExecutionState)
	row.Context = sanitizeWorkflowMap(row.Context)
	saved, err := s.deps.DB.CreateWorkflow(r.Context(), &row)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "创建工作流失败")
		return
	}
	SyncWorkflowTrigger(r.Context(), s.deps.DB, s.deps.Scheduler, s.deps.WorkflowEngine, s.deps.Bus, saved, s.workflowLogger())
	sanitizeWorkflowRow(saved)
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
	if cur, cerr := s.deps.DB.GetWorkflowByID(r.Context(), id); cerr == nil && cur != nil {
		if strings.TrimSpace(incoming.Name) == "" {
			incoming.Name = cur.Name
		}
		if strings.TrimSpace(incoming.TriggerType) == "" {
			incoming.TriggerType = cur.TriggerType
		}
		if incoming.Actions == nil {
			incoming.Actions = cur.Actions
		} else if len(cur.Actions) > 0 {
			incoming.Actions = preserveWorkflowActionsSecrets(cur.Actions, incoming.Actions)
		}
		if incoming.Flows == nil {
			incoming.Flows = cur.Flows
		}
		if incoming.EventConditions == nil {
			incoming.EventConditions = cur.EventConditions
		} else if cur.EventConditions != nil {
			if merged, ok := config.PreserveMaskedSecrets(cur.EventConditions, incoming.EventConditions).(map[string]any); ok {
				incoming.EventConditions = merged
			}
		}
		if incoming.ExecutionConfig == nil {
			incoming.ExecutionConfig = cur.ExecutionConfig
		} else if cur.ExecutionConfig != nil {
			if merged, ok := config.PreserveMaskedSecrets(cur.ExecutionConfig, incoming.ExecutionConfig).(map[string]any); ok {
				incoming.ExecutionConfig = merged
			}
		}
	}
	// 严格保护：保存画布仅更新定义列，绝不覆盖数据库既有 execution_state / run_count / last_time！
	if err := s.deps.DB.UpdateWorkflowCanvas(r.Context(), &incoming); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存工作流画布失败")
		return
	}
	s.syncWorkflowTriggerByID(r.Context(), id)
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "工作流画布已保存（运行态已保留）"})
}

func (s *Server) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	UnsyncWorkflowTrigger(s.deps.Scheduler, s.deps.Bus, id)
	if err := s.deps.DB.DeleteWorkflow(r.Context(), id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除工作流失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleStartWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	if err := s.deps.DB.UpdateWorkflowStateOnly(r.Context(), id, "W"); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "启用工作流失败")
		return
	}
	s.syncWorkflowTriggerByID(r.Context(), id)
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handlePauseWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	if err := s.deps.DB.UpdateWorkflowStateOnly(r.Context(), id, "P"); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "暂停工作流失败")
		return
	}
	UnsyncWorkflowTrigger(s.deps.Scheduler, s.deps.Bus, id)
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleResetWorkflow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "工作流 ID 无效")
		return
	}
	if err := s.deps.DB.UpdateWorkflowRuntimeState(r.Context(), id, "W", "", "", 0, map[string]any{}, map[string]any{}); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "重置工作流状态失败")
		return
	}
	s.syncWorkflowTriggerByID(r.Context(), id)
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
	fromBegin := r.URL.Query().Get("from_begin") != "false"
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("async")), "true") {
		if s.deps.WorkflowEngine.Locker != nil && s.deps.WorkflowEngine.Locker.IsRunning(row.ID) {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "工作流正在执行中"})
			return
		}
		rowCopy := *row
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			_, _ = ExecuteAndPersistWorkflow(bgCtx, s.deps.DB, s.deps.WorkflowEngine, &rowCopy, fromBegin, "", nil)
		}()
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "工作流已开始执行"})
		return
	}
	res, execErr := ExecuteAndPersistWorkflow(ctx, s.deps.DB, s.deps.WorkflowEngine, row, fromBegin, "", nil)
	if execErr != nil && !errors.Is(execErr, workflow.ErrWorkflowAlreadyRunning) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: execErr.Error()})
		return
	}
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
