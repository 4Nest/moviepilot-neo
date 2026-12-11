package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo/extmodel"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
)

var publicSettingKeys = map[string]bool{
	"TMDB_IMAGE_DOMAIN":  true,
	"GLOBAL_IMAGE_CACHE": true,
	"ADVANCED_MODE":      true,
	"RECOGNIZE_SOURCE":   true,
	"SEARCH_SOURCE":      true,
}

func (s *Server) registerSystemRoutes() {
	s.mux.HandleFunc("GET /api/v1/system/ping", s.RequireUser(s.handleSystemPing))
	s.mux.HandleFunc("GET /api/v1/system/global", s.handleSystemGlobal)
	s.mux.HandleFunc("GET /api/v1/system/global/user", s.RequireUser(s.handleSystemGlobalUser))

	s.mux.HandleFunc("GET /api/v1/system/env", s.RequireInteractiveAdmin(s.handleGetEnv))
	s.mux.HandleFunc("POST /api/v1/system/env", s.RequireInteractiveAdmin(s.handleSetEnv))
	s.mux.HandleFunc("GET /api/v1/system/settings/domains", s.RequireInteractiveAdmin(s.handleSettingsDomains))

	s.mux.HandleFunc("GET /api/v1/system/setting/public/{key}", s.RequireUser(s.handleGetPublicSetting))
	s.mux.HandleFunc("GET /api/v1/system/setting/{key}", s.RequireInteractiveAdmin(s.handleGetSetting))
	s.mux.HandleFunc("POST /api/v1/system/setting/{key}", s.RequireInteractiveAdmin(s.handleSetSetting))

	// NeoLog v2 全量端点（Fetch-SSE Bearer + Resource Cookie 双鉴权）
	s.mux.HandleFunc("GET /api/v1/system/logging", s.RequireResourceAdmin(s.handleLegacyLogging))
	s.mux.HandleFunc("GET /api/v1/system/logging/scopes", s.RequireResourceAdmin(s.handleLoggingScopes))
	s.mux.HandleFunc("GET /api/v1/system/logging/query", s.RequireResourceAdmin(s.handleLoggingQuery))
	s.mux.HandleFunc("GET /api/v1/system/logging/stream", s.RequireResourceAdmin(s.handleLoggingStream))
	s.mux.HandleFunc("PUT /api/v1/system/logging/level", s.RequireInteractiveAdmin(s.handleLoggingSetLevel))
	s.mux.HandleFunc("GET /api/v1/system/logging/trace/{trace_id}", s.RequireResourceAdmin(s.handleLoggingTrace))
	s.mux.HandleFunc("GET /api/v1/system/logging/download/{target}", s.RequireResourceAdmin(s.handleLoggingDownload))

	// 系统工具端点（定时触发 / 规则 PK 模拟 / 外置 TSLM 探活与状态 / 二级分类 YAML / 通知测试 / 图片代理）
	s.mux.HandleFunc("GET /api/v1/system/runscheduler", s.RequireInteractiveAdmin(s.handleRunScheduler))
	s.mux.HandleFunc("GET /api/v1/system/ruletest", s.RequireAdmin(s.handleRuleTest))
	s.mux.HandleFunc("POST /api/v1/system/ruletest/pk", s.RequireAdmin(s.handleRuleTestPK))
	s.mux.HandleFunc("POST /api/v1/system/tslm/probe", s.RequireInteractiveAdmin(s.handleTSLMProbe))
	s.mux.HandleFunc("GET /api/v1/system/tslm/status", s.RequireAdmin(s.handleTSLMStatus))
	s.mux.HandleFunc("GET /api/v1/system/category", s.RequireAdmin(s.handleGetCategoryYAML))
	s.mux.HandleFunc("PUT /api/v1/system/category", s.RequireInteractiveAdmin(s.handleSaveCategoryYAML))
	s.mux.HandleFunc("POST /api/v1/system/notification/test", s.RequireInteractiveAdmin(s.handleNotificationTest))
	s.mux.HandleFunc("GET /api/v1/system/img/{proxy}", s.handleSystemImageProxyEntry)
	s.mux.HandleFunc("GET /api/v1/system/cache/image", s.handleSystemImageProxyEntry)
}

func (s *Server) handleSystemPing(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleSystemGlobal(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if subtle.ConstantTimeCompare([]byte(token), []byte("moviepilot")) != 1 {
		writeDetailError(w, http.StatusForbidden, "Forbidden")
		return
	}
	ctx := r.Context()
	info := map[string]any{
		"TMDB_IMAGE_DOMAIN":  s.deps.Config.GetString(ctx, "TMDB_IMAGE_DOMAIN", "image.tmdb.org"),
		"GLOBAL_IMAGE_CACHE": s.deps.Config.GetBool(ctx, "GLOBAL_IMAGE_CACHE", false),
		"ADVANCED_MODE":      s.deps.Config.GetBool(ctx, "ADVANCED_MODE", false),
		"FRONTEND_VERSION":   config.AppVersion,
		"BACKEND_VERSION":    config.AppVersion,
	}
	if s.deps.Config.Bootstrap != nil && s.deps.Config.Bootstrap.Dev {
		info["BACKEND_DEV"] = true
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: info})
}

func (s *Server) handleSystemGlobalUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tvFmt := s.deps.Config.GetString(ctx, "TV_RENAME_FORMAT", "")
	info := map[string]any{
		"RECOGNIZE_SOURCE":            s.deps.Config.GetString(ctx, "RECOGNIZE_SOURCE", "themoviedb"),
		"SEARCH_SOURCE":               s.deps.Config.GetString(ctx, "SEARCH_SOURCE", "themoviedb"),
		"TV_RENAME_FORMAT_HAS_VARIANT": strings.Contains(tvFmt, "variant"),
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: info})
}

func isRevealParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "all", "secrets":
		return true
	default:
		return false
	}
}

func (s *Server) handleGetEnv(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	revealMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("reveal")))
	revealAll := isRevealParam(revealMode)
	proj, err := s.deps.Config.EnvProjection(ctx, !revealAll)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询系统配置失败")
		return
	}
	// 兼容旧版 ?reveal=tokens，仅回显 API_TOKEN 与 GITHUB_TOKEN 原文
	if !revealAll && revealMode == "tokens" {
		if rawProj, rerr := s.deps.Config.EnvProjection(ctx, false); rerr == nil {
			for _, tk := range []string{"API_TOKEN", "GITHUB_TOKEN"} {
				if v, ok := rawProj[tk]; ok {
					proj[tk] = v
				}
			}
		}
	}
	// 自动清洗历史 app.env 导入遗留的单引号反斜杠转义（如 MOVIE_RENAME_FORMAT 中的 \'）
	for _, rk := range []string{"MOVIE_RENAME_FORMAT", "TV_RENAME_FORMAT"} {
		if s, ok := proj[rk].(string); ok && strings.Contains(s, `\'`) {
			proj[rk] = strings.ReplaceAll(s, `\'`, `'`)
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: proj})
}

func (s *Server) handleSetEnv(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var envMap map[string]any
	if err := decodeJSONBody(r, &envMap); err != nil || envMap == nil {
		writeDetailError(w, http.StatusUnprocessableEntity, "配置载荷必须是 JSON 对象")
		return
	}
	succeeded, blocked, ignoredDeprecated, err := s.deps.Config.UpdateEnv(ctx, envMap)
	if len(blocked) > 0 {
		writeDetailError(w, http.StatusForbidden, "安全配置项禁止通过接口修改："+strings.Join(blocked, ", "))
		return
	}
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "更新配置失败")
		return
	}
	if len(succeeded) > 0 && s.deps.Bus != nil {
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{
			"keys":               succeeded,
			"ignored_deprecated": ignoredDeprecated,
		})
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "所有配置项更新成功",
		Data: map[string]any{
			"success_updates":    succeeded,
			"ignored_deprecated": ignoredDeprecated,
		},
	})
}

func (s *Server) handleSettingsDomains(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    config.SettingsDomainsMeta(),
	})
}

func (s *Server) handleGetPublicSetting(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key := strings.TrimSpace(r.PathValue("key"))
	if publicSettingKeys[key] {
		val, _ := s.deps.Config.GetRuntimeEnv(ctx, key)
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"value": val}})
		return
	}
	if key == "Storages" {
		raw, _, _ := s.deps.DB.GetConfig(ctx, "Storages")
		// 仅返回脱敏后的 {type, name} 投影，绝不暴露网盘凭据
		sanitized := sanitizePublicStorages(raw)
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"value": sanitized}})
		return
	}
	writeDetailError(w, http.StatusNotFound, "配置项不存在")
}

func sanitizePublicStorages(raw any) []map[string]any {
	items, ok := raw.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, map[string]any{
			"type": m["type"],
			"name": m["name"],
		})
	}
	return out
}

func (s *Server) handleGetSetting(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key := strings.TrimSpace(r.PathValue("key"))
	upper := strings.ToUpper(key)
	if config.SensitiveReadBlocklist[upper] || key == "AppPushCredentials" {
		writeDetailError(w, http.StatusForbidden, "敏感安全配置不支持直接读取")
		return
	}
	if config.IsDeprecatedKey(upper) {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"value": nil}})
		return
	}
	var val any
	if v, ok, err := s.deps.DB.GetConfig(ctx, key); err == nil && ok {
		val = v
	} else if envVal, ok := s.deps.Config.GetRuntimeEnv(ctx, key); ok {
		val = envVal
	}
	// 默认对任意嵌套结构化配置执行递归脱敏；仅交互式超管前端显式请求 ?reveal=1/all 时返回原文（仍严格拦截敏感黑名单）
	if val != nil && !isRevealParam(r.URL.Query().Get("reveal")) {
		val = config.MaskStructuredValue(key, val)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"value": val}})
}

func (s *Server) handleSetSetting(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key := strings.TrimSpace(r.PathValue("key"))
	upper := strings.ToUpper(key)
	if config.SensitiveWriteBlocklist[upper] {
		writeDetailError(w, http.StatusForbidden, "安全配置项禁止通过接口修改")
		return
	}
	if config.IsDeprecatedKey(upper) {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "该配置项已在新版中废弃清理"})
		return
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, "读取配置内容失败")
		return
	}
	var val any
	if len(strings.TrimSpace(string(bodyBytes))) > 0 {
		if err := json.Unmarshal(bodyBytes, &val); err != nil {
			val = string(bodyBytes)
		}
	}
	// 写回结构化配置前合并保留掩码占位符（******）对应的原真实密钥，防止修改其它字段误覆盖密钥
	if existing, found, err := s.deps.DB.GetConfig(ctx, key); err == nil && found && existing != nil {
		val = config.PreserveMaskedSecrets(existing, val)
	}
	if err := s.deps.DB.SetConfig(ctx, key, val); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "写入系统配置失败")
		return
	}
	// 若同时存在 Env:<UPPER> 键（由旧 app.env 吸收或 /system/env 写入），同步刷新避免双键阴影
	if key == upper {
		envKey := config.EnvConfigKeyPrefix + upper
		if _, envExists, _ := s.deps.DB.GetConfig(ctx, envKey); envExists {
			_ = s.deps.DB.SetConfig(ctx, envKey, val)
		}
	}
	// 配置写回后按需热更新 Phase 2 NeoLex v2 词表与三层过滤规则组
	s.reloadPhase2OnConfigChange(ctx, key)
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{"key": key})
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) reloadPhase2OnConfigChange(ctx context.Context, key string) {
	switch key {
	case "StructuredFilterProfiles":
		if s.deps.FilterEngine != nil {
			s.deps.FilterEngine.SetProfiles(LoadStructuredFilterProfiles(ctx, s.deps.DB))
		}
	case "CustomFilterRules":
		if s.deps.FilterEngine != nil {
			s.deps.FilterEngine.SetCustomRules(LoadCustomFilterRules(ctx, s.deps.DB))
		}
	case "CustomIdentifiers", "CustomReleaseGroups", "ContentVariantRules", "EpisodeFormatRules", "WordsSyncSources", "Customization", "CustomizationMarkers":
		if s.deps.LexEngine != nil {
			s.deps.LexEngine.UpdateOptions(LoadNeoLexOptions(ctx, s.deps.DB))
		}
	case "Storages", "U115StrmConfig", cloud115CredsConfigKey:
		if key == "Storages" {
			BackfillCloud115CredentialsToStorages(ctx, s.deps.DB)
		}
		if s.deps.Cloud115 != nil {
			LoadCloud115CredentialsFromDB(ctx, s.deps.DB, s.deps.Cloud115)
		}
	case Cloud115UploadPolicyConfigKey:
		if s.deps.TransferChain != nil {
			s.deps.TransferChain.SetUploadPolicy(LoadCloud115UploadPolicy(ctx, s.deps.DB))
		}
	}
}

// ==================== NeoLog v2 全部端点 ====================

func (s *Server) handleLegacyLogging(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("logfile")
	if scope == "" || strings.EqualFold(scope, "moviepilot.log") {
		scope = domain.ScopeAll
	}
	limit := parseIntQuery(r, "length", 200)
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_ = s.deps.Logs.WritePlainTextLog(w, scope, limit)
}

func (s *Server) handleLoggingScopes(w http.ResponseWriter, _ *http.Request) {
	scopes := s.deps.Logs.ScopesStatus()
	totalSize, quotaMB, _ := s.deps.Logs.DiskUsage()
	writeJSON(w, http.StatusOK, map[string]any{
		"success":        true,
		"scopes":         scopes,
		"data":           scopes,
		"total_size":     totalSize,
		"total_quota_mb": quotaMB,
	})
}

func parseLogQueryParams(r *http.Request) domain.LogQueryParams {
	q := r.URL.Query()
	scope := q.Get("scope")
	if scope == "" {
		scope = domain.ScopeAll
	}
	keyword := q.Get("keyword")
	if keyword == "" {
		keyword = q.Get("q")
	}
	subID := q.Get("sub_id")
	if subID == "" {
		subID = q.Get("subscribe_id")
	}
	wfID := q.Get("wf_id")
	if wfID == "" {
		wfID = q.Get("workflow_id")
	}
	beforeSeq := parseInt64Query(r, "before_seq", 0)
	if beforeSeq == 0 {
		beforeSeq = parseInt64Query(r, "before_cursor", 0)
	}
	return domain.LogQueryParams{
		Scope:      scope,
		Level:      q.Get("level"),
		Keyword:    keyword,
		TraceID:    q.Get("trace_id"),
		Site:       q.Get("site"),
		SubID:      subID,
		WorkflowID: wfID,
		TransferID: q.Get("transfer_id"),
		PickCode:   q.Get("pick_code"),
		BeforeSeq:  beforeSeq,
		AfterSeq:   parseInt64Query(r, "after_seq", 0),
		Limit:      parseIntQuery(r, "limit", 200),
	}
}

func (s *Server) handleLoggingQuery(w http.ResponseWriter, r *http.Request) {
	params := parseLogQueryParams(r)
	res, err := s.deps.Logs.Query(params)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"scope":       res.Scope,
		"items":       res.Items,
		"has_more":    res.HasMore,
		"next_cursor": res.NextCursor,
		"data":        res,
	})
}

// handleLoggingStream 实现 Fetch-SSE 事件驱动批量日志流：
// - 支持 query after_seq 与 Header Last-Event-ID 断点续传
// - 按 100ms 或 50 条合批输出 event: batch / id: <seq> / data: [...]
// - 空闲 15 秒发送 : keepalive 心跳保活
func (s *Server) handleLoggingStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeDetailError(w, http.StatusInternalServerError, "当前响应不支持 SSE 流式刷新")
		return
	}

	params := parseLogQueryParams(r)
	normScope, err := logging.NormalizeScope(params.Scope)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	params.Scope = normScope

	afterSeq := params.AfterSeq
	if afterSeq <= 0 {
		if rawLastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawLastID != "" {
			if n, err := strconv.ParseInt(rawLastID, 10, 64); err == nil && n > 0 {
				afterSeq = n
			}
		}
	}
	initialLimit := parseIntQuery(r, "initial_limit", 100)
	if initialLimit < 0 || initialLimit > 1000 {
		initialLimit = 100
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// 先注册订阅再补发历史初始记录，确保建连瞬间零丢日志
	subCh, unsub := s.deps.Logs.Subscribe(normScope, func(rec domain.LogRecord) bool {
		return logging.MatchRecord(rec, params)
	})
	defer unsub()

	lastSentSeq := afterSeq
	emitBatch := func(items []domain.LogRecord) bool {
		if len(items) == 0 {
			return true
		}
		maxSeq := lastSentSeq
		for _, it := range items {
			if it.Seq > maxSeq {
				maxSeq = it.Seq
			}
		}
		payload, err := json.Marshal(items)
		if err != nil {
			return true
		}
		lastSentSeq = maxSeq
		if _, err := fmt.Fprintf(w, "event: batch\nid: %d\ndata: %s\n\n", maxSeq, payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	initialItems, _ := s.deps.Logs.StreamInitial(params, afterSeq, initialLimit)
	if len(initialItems) > 0 {
		if !emitBatch(initialItems) {
			return
		}
	} else {
		_, _ = fmt.Fprint(w, ": connected\n\n")
		flusher.Flush()
	}

	ctx := r.Context()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	batchTicker := time.NewTicker(100 * time.Millisecond)
	defer batchTicker.Stop()

	var pending []domain.LogRecord
	for {
		select {
		case <-ctx.Done():
			return
		case rec, open := <-subCh:
			if !open {
				return
			}
			if rec.Seq > lastSentSeq {
				pending = append(pending, rec)
				if len(pending) >= 50 {
					if !emitBatch(pending) {
						return
					}
					pending = pending[:0]
				}
			}
		case <-batchTicker.C:
			if len(pending) > 0 {
				if !emitBatch(pending) {
					return
				}
				pending = pending[:0]
			}
		case <-keepalive.C:
			if len(pending) > 0 {
				if !emitBatch(pending) {
					return
				}
				pending = pending[:0]
				continue
			}
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleLoggingSetLevel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope      string `json:"scope"`
		Level      string `json:"level"`
		TTLMinutes int    `json:"ttl_minutes,omitempty"`
		TTLSeconds int    `json:"ttl_seconds,omitempty"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	var ttl time.Duration
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	} else if req.TTLMinutes > 0 {
		ttl = time.Duration(req.TTLMinutes) * time.Minute
	}
	ov, err := s.deps.Logs.SetScopeLevel(req.Scope, req.Level, ttl)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "日志级别已动态生效",
		Data:    ov,
	})
}

func (s *Server) handleLoggingTrace(w http.ResponseWriter, r *http.Request) {
	traceID := strings.TrimSpace(r.PathValue("trace_id"))
	if traceID == "" {
		writeDetailError(w, http.StatusBadRequest, "缺少 trace_id")
		return
	}
	limit := parseIntQuery(r, "limit", 500)
	items := s.deps.Logs.QueryByTraceID(traceID, limit)
	if items == nil {
		items = []domain.LogRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"trace_id": traceID,
		"items":    items,
		"count":    len(items),
		"data":     items,
	})
}

func (s *Server) handleLoggingDownload(w http.ResponseWriter, r *http.Request) {
	rawTarget := strings.TrimSpace(r.PathValue("target"))
	if rawTarget == "" {
		rawTarget = domain.ScopeAll
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	lowerTarget := strings.ToLower(rawTarget)
	target := rawTarget
	// 兼容 /system/logging/download/all.log 或 *.txt 直下纯文本日志（避免返回 ZIP 二进制）
	if strings.HasSuffix(lowerTarget, ".log") {
		target = strings.TrimSuffix(rawTarget, rawTarget[len(rawTarget)-4:])
		if format == "" {
			format = "log"
		}
	} else if strings.HasSuffix(lowerTarget, ".txt") {
		target = strings.TrimSuffix(rawTarget, rawTarget[len(rawTarget)-4:])
		if format == "" {
			format = "txt"
		}
	} else if strings.HasSuffix(lowerTarget, ".zip") {
		target = strings.TrimSuffix(rawTarget, rawTarget[len(rawTarget)-4:])
		if format == "" {
			format = "zip"
		}
	}
	if strings.TrimSpace(target) == "" {
		target = domain.ScopeAll
	}
	safeName := strings.ReplaceAll(strings.ReplaceAll(target, "/", "_"), ":", "_")
	if format == "log" || format == "txt" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.log"`, safeName))
		_ = s.deps.Logs.WritePlainTextLog(w, target, 2000)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="mp-neo-logs-%s.zip"`, safeName))
	_ = s.deps.Logs.WriteDiagnosticZip(w, target)
}

func parseIntQuery(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return n
}

func parseInt64Query(r *http.Request, key string, def int64) int64 {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func (s *Server) handleRunScheduler(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimSpace(r.URL.Query().Get("jobid"))
	if jobID == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少 jobid 参数"})
		return
	}
	if s.deps.Scheduler == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "调度器未启用"})
		return
	}
	if err := s.deps.Scheduler.TriggerAsync(jobID); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "后台任务已触发执行"})
}

func (s *Server) handleRuleTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	subtitle := strings.TrimSpace(r.URL.Query().Get("subtitle"))
	profileName := strings.TrimSpace(r.URL.Query().Get("rulegroup_name"))
	if profileName == "" {
		profileName = strings.TrimSpace(r.URL.Query().Get("profile"))
	}
	if title == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "请输入测试标题"})
		return
	}
	var parsed *domain.ParsedMedia
	if s.deps.Recognizer != nil {
		parsed, _ = s.deps.Recognizer.Parse(ctx, title, subtitle, nil, false)
	}
	if parsed == nil {
		parsed = &domain.ParsedMedia{OrgString: title, Subtitle: subtitle, Title: title, Type: domain.MediaTypeUnknown}
	}
	var decision *domain.FilterDecision
	if s.deps.Filter != nil {
		decision, _ = s.deps.Filter.Evaluate(ctx, profileName, parsed, &domain.TorrentInfo{Title: title, Description: subtitle})
	}
	if decision == nil {
		decision = &domain.FilterDecision{Passed: true, TierIndex: 0, TierCount: 1, EncodedPriority: domain.EncodePriority(1, 0, 0)}
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"matched":      decision.Passed,
			"priority":     decision.EncodedPriority,
			"parsed":       parsed,
			"decision":     decision,
			"filter_trace": decision,
		},
	})
}

func (s *Server) handleRuleTestPK(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		ProfileName string                           `json:"profile_name"`
		Profile     *domain.StructuredFilterProfile  `json:"profile,omitempty"`
		Candidates  []struct {
			Title       string  `json:"title"`
			Subtitle    string  `json:"subtitle,omitempty"`
			SizeBytes   int64   `json:"size_bytes,omitempty"`
			Seeders     int     `json:"seeders,omitempty"`
			SiteName    string  `json:"site_name,omitempty"`
			FreePercent float64 `json:"free_percent,omitempty"`
		} `json:"candidates"`
	}
	if err := decodeJSONBody(r, &req); err != nil || len(req.Candidates) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "请至少提供一条待对比种子候选"})
		return
	}
	var prof domain.StructuredFilterProfile
	if req.Profile != nil {
		prof = *req.Profile
	} else if s.deps.FilterEngine != nil && req.ProfileName != "" {
		if p, ok := s.deps.FilterEngine.GetProfile(req.ProfileName); ok {
			prof = p
		}
	}
	cands := make([]filter.RankedCandidate, 0, len(req.Candidates))
	for i, c := range req.Candidates {
		var pm *domain.ParsedMedia
		if s.deps.Recognizer != nil {
			pm, _ = s.deps.Recognizer.Parse(ctx, c.Title, c.Subtitle, nil, false)
		}
		cands = append(cands, filter.RankedCandidate{
			Index:  i,
			Parsed: pm,
			Torrent: &domain.TorrentInfo{
				Title:       c.Title,
				Description: c.Subtitle,
				Size:        c.SizeBytes,
				Seeders:     c.Seeders,
				SiteName:    c.SiteName,
			},
		})
	}
	var ranked []filter.RankedCandidate
	if s.deps.FilterEngine != nil {
		ranked = s.deps.FilterEngine.SimulatePK(prof, cands)
	} else {
		ranked = filter.SimulatePK(prof, cands)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"profile": prof.Name,
			"results": ranked,
		},
	})
}

func (s *Server) handleTSLMProbe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Endpoint string `json:"endpoint"`
		Token    string `json:"token"`
	}
	_ = decodeJSONBody(r, &req)
	endpoint := strings.TrimRight(strings.TrimSpace(req.Endpoint), "/")
	if endpoint == "" {
		if raw, ok, _ := s.deps.DB.GetConfig(ctx, "ExtModelConfig"); ok {
			if m, ok := raw.(map[string]any); ok {
				if ep, ok := m["endpoint"].(string); ok {
					endpoint = strings.TrimRight(strings.TrimSpace(ep), "/")
				}
				if req.Token == "" {
					if tok, ok := m["bearer_token"].(string); ok {
						req.Token = tok
					} else {
						req.Token, _ = m["token"].(string)
					}
				}
			}
		}
	}
	if endpoint == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "未配置外置 TSLM Endpoint"})
		return
	}
	probeCli := extmodel.NewClient(extmodel.Config{
		Endpoint:    endpoint,
		BearerToken: req.Token,
		Mode:        extmodel.ModeIngestAndFallback,
		Timeout:     5 * time.Second,
	})
	caps, err := probeCli.ProbeCapabilities(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "连接外置 TSLM 失败: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"capabilities": caps,
		"model_hash":   caps.ModelHash,
		"version":      caps.Version,
		"protocol":     caps.Protocol,
		"data":         caps,
	})
}

func (s *Server) handleTSLMStatus(w http.ResponseWriter, _ *http.Request) {
	if s.deps.ExtModelClient == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"enabled": false}})
		return
	}
	cfg := s.deps.ExtModelClient.Config()
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"enabled":      cfg.Endpoint != "" && cfg.Mode != extmodel.ModeOff,
			"mode":         cfg.Mode,
			"endpoint":     cfg.Endpoint,
			"metrics":      s.deps.ExtModelClient.Metrics(),
			"shadow_diffs": s.deps.ExtModelClient.ShadowDiffs(),
		},
	})
}

func (s *Server) handleGetCategoryYAML(w http.ResponseWriter, _ *http.Request) {
	if s.deps.CategoryMatcher == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"yaml": "", "config": metainfo.CategoryConfig{}}})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"yaml":   s.deps.CategoryMatcher.RawYAML(),
			"config": s.deps.CategoryMatcher.Config(),
		},
	})
}

func (s *Server) handleSaveCategoryYAML(w http.ResponseWriter, r *http.Request) {
	if s.deps.CategoryMatcher == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "二级分类管理器未初始化"})
		return
	}
	var req struct {
		YAML string `json:"yaml"`
	}
	if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.YAML) == "" {
		writeDetailError(w, http.StatusBadRequest, "二级分类 YAML 内容无效")
		return
	}
	if err := s.deps.CategoryMatcher.SaveRawYAML(req.YAML); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "二级分类策略已校验并原子保存"})
}

func (s *Server) handleNotificationTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Channel string `json:"channel"`
		Title   string `json:"title"`
		Text    string `json:"text"`
	}
	_ = decodeJSONBody(r, &req)
	if req.Title == "" {
		req.Title = "MoviePilot-Neo-Go 测试通知"
	}
	if req.Text == "" {
		req.Text = "通知渠道连通性验证正常。"
	}
	if s.deps.Notifier == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "通知分发器未初始化"})
		return
	}
	msgID, err := s.deps.Notifier.Send(ctx, domain.NotificationMessage{
		Channel: req.Channel,
		// 连通性测试不绑定业务分类，避免被渠道的 switchs（如缺少"系统"分类）静默过滤导致假成功
		MType: "",
		Title: req.Title,
		Text:  req.Text,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "测试通知已发送", Data: map[string]any{"message_id": msgID}})
}

func isTrustedPosterCDN(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "doubanio.com" || strings.HasSuffix(host, ".doubanio.com") ||
		host == "image.tmdb.org" || host == "lain.bgm.tv" || host == "s4.anilist.co"
}

func (s *Server) handleSystemImageProxyEntry(w http.ResponseWriter, r *http.Request) {
	imgURL := strings.TrimSpace(r.URL.Query().Get("imgurl"))
	if imgURL == "" {
		imgURL = strings.TrimSpace(r.URL.Query().Get("url"))
	}
	if isTrustedPosterCDN(imgURL) {
		s.handleSystemImageProxy(w, r)
		return
	}
	s.RequireResourceAdmin(s.handleSystemImageProxy)(w, r)
}

func (s *Server) handleSystemImageProxy(w http.ResponseWriter, r *http.Request) {
	imgURL := strings.TrimSpace(r.URL.Query().Get("imgurl"))
	if imgURL == "" {
		imgURL = strings.TrimSpace(r.URL.Query().Get("url"))
	}
	if imgURL == "" || (!strings.HasPrefix(imgURL, "http://") && !strings.HasPrefix(imgURL, "https://")) {
		writeDetailError(w, http.StatusBadRequest, "无效图片地址")
		return
	}
	if err := notify.ValidateExternalURL(r.Context(), imgURL, false); err != nil {
		writeDetailError(w, http.StatusForbidden, "目标图片地址被安全策略拦截")
		return
	}
	cli := notify.NewSSRFSafeHTTPClient(10*time.Second, false)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, imgURL, nil)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, "构造图片请求失败")
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if strings.Contains(strings.ToLower(imgURL), "doubanio.com") {
		req.Header.Set("Referer", "https://movie.douban.com/")
	}
	resp, err := cli.Do(req)
	if err != nil {
		writeDetailError(w, http.StatusBadGateway, "获取远程图片失败")
		return
	}
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(ct), "image/") {
		writeDetailError(w, http.StatusBadGateway, "目标响应非有效图片")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 15*1024*1024))
}
