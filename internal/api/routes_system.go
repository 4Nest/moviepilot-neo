package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaproxy"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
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
	s.mux.HandleFunc("GET /api/v1/system/setting/{key}", s.RequireAdmin(s.handleGetSetting))
	s.mux.HandleFunc("POST /api/v1/system/setting/{key}", s.RequireAdmin(s.handleSetSetting))

	// 初始化向导（Setup Wizard v2：真实状态回显、跳过持久化、无损合并与连通性自检）
	s.mux.HandleFunc("GET /api/v1/system/setup-wizard", s.RequireInteractiveAdmin(s.handleGetSetupWizard))
	s.mux.HandleFunc("POST /api/v1/system/setup-wizard", s.RequireInteractiveAdmin(s.handleSaveSetupWizard))
	s.mux.HandleFunc("POST /api/v1/system/setup-wizard/test", s.RequireInteractiveAdmin(s.handleTestSetupWizardTarget))

	// NeoLog v2 全量端点（Fetch-SSE Bearer + Resource Cookie 双鉴权）
	s.mux.HandleFunc("GET /api/v1/system/logging", s.RequireResourceAdmin(s.handleLegacyLogging))
	s.mux.HandleFunc("GET /api/v1/system/logging/scopes", s.RequireResourceAdmin(s.handleLoggingScopes))
	s.mux.HandleFunc("GET /api/v1/system/logging/query", s.RequireResourceAdmin(s.handleLoggingQuery))
	s.mux.HandleFunc("GET /api/v1/system/logging/stream", s.RequireResourceAdmin(s.handleLoggingStream))
	s.mux.HandleFunc("PUT /api/v1/system/logging/level", s.RequireInteractiveAdmin(s.handleLoggingSetLevel))
	s.mux.HandleFunc("POST /api/v1/system/logging/clear", s.RequireInteractiveAdmin(s.handleLoggingClear))
	s.mux.HandleFunc("DELETE /api/v1/system/logging/clear", s.RequireInteractiveAdmin(s.handleLoggingClear))
	s.mux.HandleFunc("POST /api/v1/system/logging/ack", s.RequireInteractiveAdmin(s.handleLoggingAck))
	s.mux.HandleFunc("GET /api/v1/system/logging/trace/{trace_id}", s.RequireResourceAdmin(s.handleLoggingTrace))
	s.mux.HandleFunc("GET /api/v1/system/logging/download/{target}", s.RequireResourceAdmin(s.handleLoggingDownload))

	// 系统工具端点（定时触发 / 规则 PK 模拟 / 外置 TSLM 探活与状态 / 二级分类 YAML / 通知测试 / 图片代理）
	s.mux.HandleFunc("GET /api/v1/system/runscheduler", s.RequireInteractiveAdmin(s.handleRunScheduler))
	// 兼容老 MP 通过 API Token（?token=）远程触发指定定时任务
	s.mux.HandleFunc("GET /api/v1/system/runscheduler2", s.RequireAdmin(s.handleRunScheduler))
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
	if len(succeeded) > 0 {
		for k := range succeeded {
			s.reloadPhase2OnConfigChange(ctx, k)
			s.invokeOnConfigSaved(ctx, k)
		}
		if s.deps.Bus != nil {
			s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{
				"keys":               succeeded,
				"ignored_deprecated": ignoredDeprecated,
			})
		}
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

// apiTokenAccessibleSettingKeys 定义允许管理员全局 API_TOKEN 读写的非凭证业务规则与词表配置白名单。
// 凭证类、存储/下载器/媒体服/用户安全类及未知系统配置键仍严格要求交互式管理员 JWT 会话（Principal.Interactive == true）。
var apiTokenAccessibleSettingKeys = map[string]bool{
	"CUSTOMIDENTIFIERS":           true, // 自定义识别词
	"CUSTOMRELEASEGROUPS":         true, // 自定义制作组
	"CONTENTVARIANTRULES":         true, // 内容变体词表
	"EPISODEFORMATRULES":          true, // 集数格式词表
	"WORDSSYNCSOURCES":            true, // 远程词表同步源
	"CUSTOMIZATION":               true, // 自定义占位符
	"CUSTOMIZATIONMARKERS":        true, // 自定义标记词
	"DEFAULTFILTERRULES":          true, // 默认过滤规则
	"CUSTOMFILTERRULES":           true, // 自定义过滤规则
	"STRUCTUREDFILTERPROFILES":    true, // 结构化过滤策略组
	"SEARCHFILTERRULEGROUPS":      true, // 搜索过滤规则组
	"SUBSCRIBEFILTERRULEGROUPS":   true, // 订阅过滤规则组
	"BESTVERSIONFILTERRULEGROUPS": true, // 洗版过滤规则组
	"USERFILTERRULEGROUPS":        true, // 用户过滤规则组
	"TORRENTPRIORITY":             true, // 种子优先级
	"SUBSCRIBECATEGORYRULES":      true, // 二级分类自动填充规则
	"SUBSCRIBEDOWNLOADBACKFILL":   true, // 订阅下载后自动回填字段
	"SUBSCRIBEDEFAULTSITES":       true, // 订阅默认站点
	"RSSSITES":                    true, // RSS 站点列表
	"SEARCHSITES":                 true, // 搜索站点列表
}

func isAPITokenAllowedSettingKey(key string) bool {
	return apiTokenAccessibleSettingKeys[strings.ToUpper(strings.TrimSpace(key))]
}

func (s *Server) handleGetSetting(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key := strings.TrimSpace(r.PathValue("key"))
	upper := strings.ToUpper(key)
	p, _ := PrincipalFromContext(ctx)
	if p == nil || (!p.Interactive && !isAPITokenAllowedSettingKey(key)) {
		writeDetailError(w, http.StatusForbidden, "该系统配置仅允许交互式管理员会话访问，API 令牌仅可读写识别词与过滤/订阅规则配置")
		return
	}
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
	// 默认对任意嵌套结构化配置执行递归脱敏；仅交互式超管前端显式请求 ?reveal=1/all 时返回原文（API 令牌永不解掩码）
	if val != nil && (!p.Interactive || !isRevealParam(r.URL.Query().Get("reveal"))) {
		val = config.MaskStructuredValue(key, val)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"value": val}})
}

func (s *Server) handleSetSetting(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key := strings.TrimSpace(r.PathValue("key"))
	upper := strings.ToUpper(key)
	p, _ := PrincipalFromContext(ctx)
	if p == nil || (!p.Interactive && !isAPITokenAllowedSettingKey(key)) {
		writeDetailError(w, http.StatusForbidden, "该系统配置仅允许交互式管理员会话修改，API 令牌仅可读写识别词与过滤/订阅规则配置")
		return
	}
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
	// 校验订阅自动填充与下载后回填配置（拦截未知回填字段与非法正则）
	if errMsg := validateSubscribeAutofillSetting(key, val); errMsg != "" {
		writeDetailError(w, http.StatusUnprocessableEntity, errMsg)
		return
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
	// 配置写回后按需热更新 Phase 2 NeoLex v2 词表与三层过滤规则组，并同步刷新通知渠道等运行态驱动
	s.reloadPhase2OnConfigChange(ctx, key)
	s.invokeOnConfigSaved(ctx, key)
	// 兼容旧版前端仍写入 SetupWizard 的场景：同步持久化 SetupWizardState，杜绝新设备反复弹出向导
	if key == "SetupWizard" && !isExplicitSetupIncomplete(val) {
		_ = s.deps.DB.SetConfig(ctx, "SetupWizardState", map[string]any{
			"completed":    true,
			"skipped":      false,
			"version":      2,
			"legacy_sync":  true,
			"completed_at": time.Now().UTC().Format(time.RFC3339),
		})
	}
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{"key": key})
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func validateSubscribeAutofillSetting(key string, val any) string {
	if val == nil {
		return ""
	}
	switch key {
	case "SubscribeDownloadBackfill":
		arr, ok := val.([]any)
		if !ok {
			return "订阅下载回填配置必须是字段列表"
		}
		for _, item := range arr {
			s, ok := item.(string)
			if !ok || !chain.IsValidSubscribeBackfillField(s) {
				return fmt.Sprintf("订阅下载回填包含不支持的字段：%v", item)
			}
		}
	case "SubscribeCategoryRules":
		arr, ok := val.([]any)
		if !ok {
			return "分类订阅规则必须是列表格式"
		}
		for idx, item := range arr {
			m, ok := item.(map[string]any)
			if !ok {
				return fmt.Sprintf("分类订阅规则第 %d 条必须是对象", idx+1)
			}
			for _, pair := range [][2]string{{"include", "包含"}, {"exclude", "排除"}} {
				if raw, exists := m[pair[0]]; exists && raw != nil {
					if pattern, ok := raw.(string); ok && strings.TrimSpace(pattern) != "" {
						if _, err := regexp.Compile(pattern); err != nil {
							return fmt.Sprintf("分类订阅规则第 %d 条「%s」正则语法无效：%v", idx+1, pair[1], err)
						}
					}
				}
			}
		}
	}
	return ""
}

func (s *Server) reloadPhase2OnConfigChange(ctx context.Context, key string) {
	switch key {
	case "StructuredFilterProfiles":
		if s.deps.FilterEngine != nil {
			s.deps.FilterEngine.SetProfiles(LoadStructuredFilterProfiles(ctx, s.deps.DB))
		}
	case "SearchFilterRuleGroups", "SubscribeFilterRuleGroups", "BestVersionFilterRuleGroups":
		if s.deps.FilterEngine != nil {
			SyncAllSceneFilterRuleGroups(ctx, s.deps.DB, s.deps.FilterEngine)
		}
	case "CustomFilterRules":
		if s.deps.FilterEngine != nil {
			s.deps.FilterEngine.SetCustomRules(LoadCustomFilterRules(ctx, s.deps.DB))
		}
	case "CustomIdentifiers", "CustomReleaseGroups", "ContentVariantRules", "EpisodeFormatRules", "WordsSyncSources", "Customization", "CustomizationMarkers":
		if s.deps.LexEngine != nil {
			s.deps.LexEngine.UpdateOptions(LoadNeoLexOptions(ctx, s.deps.DB))
		}
	case "Storages", "U115StrmConfig", cloud115CredsConfigKey,
		"U115_QPS_LIMIT", "Env:U115_QPS_LIMIT",
		"U115_DOWNURL_QPS", "Env:U115_DOWNURL_QPS",
		"U115_AUTH_MODE", "Env:U115_AUTH_MODE":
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

func (s *Server) handleLoggingClear(w http.ResponseWriter, r *http.Request) {
	if s.deps.Logs == nil {
		writeDetailError(w, http.StatusInternalServerError, "日志服务未初始化")
		return
	}
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope == "" && r.Body != nil {
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		if err != nil {
			writeDetailError(w, http.StatusBadRequest, "读取请求体失败")
			return
		}
		if len(strings.TrimSpace(string(bodyBytes))) > 0 {
			var req struct {
				Scope string `json:"scope"`
			}
			if err := json.Unmarshal(bodyBytes, &req); err != nil {
				writeDetailError(w, http.StatusBadRequest, "请求体无效")
				return
			}
			scope = strings.TrimSpace(req.Scope)
		}
	}
	if scope == "" {
		scope = domain.ScopeAll
	}
	normScope, err := logging.NormalizeScope(scope)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	cleared, err := s.deps.Logs.ClearScope(normScope)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, fmt.Sprintf("清空日志失败: %v", err))
		return
	}
	msg := "已清空全部日志"
	if normScope != domain.ScopeAll {
		msg = fmt.Sprintf("已清空 %s 板块日志", normScope)
	}
	if cleared > 0 {
		msg = fmt.Sprintf("%s（清理 %d 条）", msg, cleared)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: msg,
		Data: map[string]any{
			"scope":   normScope,
			"cleared": cleared,
		},
	})
}

func (s *Server) handleLoggingAck(w http.ResponseWriter, r *http.Request) {
	if s.deps.Logs == nil {
		writeDetailError(w, http.StatusInternalServerError, "日志服务未初始化")
		return
	}
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope == "" && r.Body != nil {
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		if err != nil {
			writeDetailError(w, http.StatusBadRequest, "读取请求体失败")
			return
		}
		if len(strings.TrimSpace(string(bodyBytes))) > 0 {
			var req struct {
				Scope string `json:"scope"`
			}
			if err := json.Unmarshal(bodyBytes, &req); err != nil {
				writeDetailError(w, http.StatusBadRequest, "请求体无效")
				return
			}
			scope = strings.TrimSpace(req.Scope)
		}
	}
	if scope == "" {
		scope = domain.ScopeAll
	}
	normScope, err := logging.NormalizeScope(scope)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	ackMs, err := s.deps.Logs.AckScope(normScope)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, fmt.Sprintf("确认日志失败: %v", err))
		return
	}
	msg := "已将全部板块异常标为已读（历史日志已保留）"
	if normScope != domain.ScopeAll {
		msg = fmt.Sprintf("已将 %s 板块异常标为已读（历史日志已保留）", normScope)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: msg,
		Data: map[string]any{
			"scope":        normScope,
			"ack_until_ms": ackMs,
		},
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

func resolveRuleTestPromo(freePercent float64) (dlFactor float64, freeleechLabel string) {
	if freePercent < 0 {
		freePercent = 0
	}
	if freePercent > 100 {
		freePercent = 100
	}
	switch {
	case freePercent >= 100:
		return 0.0, "免费"
	case freePercent > 0:
		dlFactor = (100.0 - freePercent) / 100.0
		return dlFactor, fmt.Sprintf("%.0f%%", 100.0-freePercent)
	default:
		return 1.0, "普通"
	}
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
	seeders := 10
	if rawSeeders := strings.TrimSpace(r.URL.Query().Get("seeders")); rawSeeders != "" {
		if n, err := strconv.Atoi(rawSeeders); err == nil && n >= 0 {
			seeders = n
		}
	}
	dlFactor, freeleechLabel := 1.0, "普通"
	if rawFree := strings.TrimSpace(r.URL.Query().Get("free_percent")); rawFree != "" {
		if fp, err := strconv.ParseFloat(rawFree, 64); err == nil {
			dlFactor, freeleechLabel = resolveRuleTestPromo(fp)
		}
	}
	var parsed *domain.ParsedMedia
	if s.deps.Recognizer != nil {
		parsed, _ = s.deps.Recognizer.Parse(ctx, title, subtitle, nil, false)
	}
	if parsed == nil {
		parsed = &domain.ParsedMedia{OrgString: title, Subtitle: subtitle, Title: title, Type: domain.MediaTypeUnknown}
	}
	ti := &domain.TorrentInfo{
		Title:                title,
		Description:          subtitle,
		Seeders:              seeders,
		DownloadVolumeFactor: dlFactor,
		Freeleech:            freeleechLabel,
	}
	var decision *domain.FilterDecision
	if s.deps.Filter != nil {
		if ma, ok := s.deps.Filter.(domain.MediaAwareTorrentFilter); ok {
			mediaTypeParam := strings.TrimSpace(r.URL.Query().Get("media_type"))
			categoryParam := strings.TrimSpace(r.URL.Query().Get("category"))
			var mtype domain.MediaType
			if mediaTypeParam != "" {
				mtype = domain.NormalizeMediaType(mediaTypeParam)
			} else if parsed != nil && parsed.Type != domain.MediaTypeUnknown {
				mtype = parsed.Type
			}
			decision, _ = ma.EvaluateForMedia(ctx, profileName, domain.FilterMediaContext{
				MediaType: mtype,
				Category:  categoryParam,
				Scene:     "subscribe",
			}, parsed, ti)
		} else {
			decision, _ = s.deps.Filter.Evaluate(ctx, profileName, parsed, ti)
		}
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
		dlFactor, freeleechLabel := resolveRuleTestPromo(c.FreePercent)
		cands = append(cands, filter.RankedCandidate{
			Index:  i,
			Parsed: pm,
			Torrent: &domain.TorrentInfo{
				Title:                c.Title,
				Description:          c.Subtitle,
				Size:                 c.SizeBytes,
				Seeders:              c.Seeders,
				SiteName:             c.SiteName,
				DownloadVolumeFactor: dlFactor,
				Freeleech:            freeleechLabel,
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
		Channel     string `json:"channel"`
		Title       string `json:"title"`
		Text        string `json:"text"`
		RichMessage *bool  `json:"rich_message,omitempty"`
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
	msg := domain.NotificationMessage{
		Channel: req.Channel,
		// 连通性测试不绑定业务分类，避免被渠道的 switchs（如缺少"系统"分类）静默过滤导致假成功
		MType: "",
		Title: req.Title,
		Text:  req.Text,
	}
	if req.RichMessage != nil {
		if *req.RichMessage {
			msg.ForceRich = true
		} else {
			msg.ForcePlain = true
		}
	}
	msgID, err := s.deps.Notifier.Send(ctx, msg)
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

var doubanImgShardHostRe = regexp.MustCompile(`^img\d+\.doubanio\.com$`)

// doubanStableCDNHosts 列出与 img9 共享同一回源、在服务端代理下稳定返回原图的豆瓣官方图片 CDN 节点。
var doubanStableCDNHosts = []string{
	"img3.doubanio.com",
	"img1.doubanio.com",
	"img2.doubanio.com",
}

// BuildImageProxyCandidates 为豆瓣多节点图片 CDN 构建优选与容错回退序列：
// - img9.doubanio.com 在非浏览器代理请求下易被上游返回非图片页，优先使用同源稳定节点 img3/img1/img2；
// - 其余 img*.doubanio.com 优先请求原地址，异常或非有效图片时依次回退其余同源节点；
// - 非豆瓣图片域名保持原地址单次请求。
func BuildImageProxyCandidates(rawURL string) []string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return []string{rawURL}
	}
	host := strings.ToLower(u.Hostname())
	if !doubanImgShardHostRe.MatchString(host) {
		return []string{rawURL}
	}
	port := u.Port()
	withHost := func(targetHost string) string {
		cp := *u
		if port != "" {
			cp.Host = targetHost + ":" + port
		} else {
			cp.Host = targetHost
		}
		return cp.String()
	}

	var hostOrder []string
	if host == "img9.doubanio.com" {
		hostOrder = append(hostOrder, doubanStableCDNHosts...)
		hostOrder = append(hostOrder, host)
	} else {
		hostOrder = append(hostOrder, host)
		hostOrder = append(hostOrder, doubanStableCDNHosts...)
	}

	out := make([]string, 0, len(hostOrder))
	seen := make(map[string]struct{}, len(hostOrder))
	for _, h := range hostOrder {
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, withHost(h))
	}
	return out
}

type cachedImageEntry struct {
	contentType string
	etag        string
	body        []byte
	expiresAt   time.Time
}

var (
	imgProxyPoolMu      sync.RWMutex
	imgProxyPoolClients = make(map[string]*http.Client)

	imgMemCacheMu    sync.RWMutex
	imgMemCache      = make(map[string]cachedImageEntry)
	imgMemCacheBytes int64
)

const (
	imgMemCacheMaxBytes = 32 * 1024 * 1024 // 32MB 有界海报热缓存
	imgMemCacheMaxItem  = 2 * 1024 * 1024  // 单张 <= 2MB 入热缓存
	imgMemCacheTTL      = 6 * time.Hour
)

func (s *Server) getImageProxyClient(ctx context.Context) *http.Client {
	if s != nil {
		// 优先按当前系统 PROXY_HOST 复用长连接池（修复先前被 s.imgProxyClient 遮蔽的代理配置死代码）
		if proxyStr := s.resolveProxyURL(ctx); proxyStr != "" {
			imgProxyPoolMu.RLock()
			if cli, ok := imgProxyPoolClients[proxyStr]; ok && cli != nil {
				imgProxyPoolMu.RUnlock()
				return cli
			}
			imgProxyPoolMu.RUnlock()
			if pu, err := url.Parse(proxyStr); err == nil && pu.Host != "" {
				tr := http.DefaultTransport.(*http.Transport).Clone()
				tr.MaxIdleConnsPerHost = 16
				tr.IdleConnTimeout = 90 * time.Second
				tr.Proxy = func(req *http.Request) (*url.URL, error) {
					if req != nil && req.URL != nil {
						h := strings.ToLower(strings.Trim(req.URL.Hostname(), "[]"))
						if h == "localhost" || h == "127.0.0.1" || h == "::1" {
							return nil, nil
						}
					}
					return pu, nil
				}
				cli := &http.Client{Timeout: 10 * time.Second, Transport: tr}
				imgProxyPoolMu.Lock()
				if len(imgProxyPoolClients) > 8 {
					clear(imgProxyPoolClients)
				}
				imgProxyPoolClients[proxyStr] = cli
				imgProxyPoolMu.Unlock()
				return cli
			}
		}
		if s.imgProxyClient != nil {
			return s.imgProxyClient
		}
	}
	return notify.NewSSRFSafeHTTPClient(10*time.Second, false)
}

// isAllowedImageProxyDomain 检查图片代理目标 URL 是否符合 SECURITY_IMAGE_DOMAINS 白名单。
// 未配置（为空）时默认放行（仅受 SSRF 校验保护）；配置非空列表时允许精确域名或子域名匹配，
// 并自动放行当前配置的 TMDB_IMAGE_DOMAIN 以防误拦截媒体海报。
func (s *Server) isAllowedImageProxyDomain(ctx context.Context, rawURL string) bool {
	if s == nil || s.deps.Config == nil {
		return true
	}
	raw, ok := s.deps.Config.GetRuntimeEnv(ctx, "SECURITY_IMAGE_DOMAINS")
	if !ok || raw == nil {
		return true
	}
	domains := parseSecurityImageDomains(raw)
	if len(domains) == 0 {
		return true
	}
	if tmdbImg := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_IMAGE_DOMAIN", "")); tmdbImg != "" {
		domains = append(domains, tmdbImg)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "" {
		return false
	}
	for _, d := range domains {
		cand := strings.ToLower(strings.TrimSpace(d))
		cand = strings.TrimPrefix(cand, "https://")
		cand = strings.TrimPrefix(cand, "http://")
		if idx := strings.IndexByte(cand, '/'); idx >= 0 {
			cand = cand[:idx]
		}
		if idx := strings.IndexByte(cand, ':'); idx >= 0 {
			cand = cand[:idx]
		}
		cand = strings.TrimPrefix(cand, "*.")
		cand = strings.TrimPrefix(cand, ".")
		if cand == "" {
			continue
		}
		if host == cand || strings.HasSuffix(host, "."+cand) {
			return true
		}
	}
	return false
}

func parseSecurityImageDomains(raw any) []string {
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil
		}
		if strings.HasPrefix(trimmed, "[") {
			var arr []string
			if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
				return parseSecurityImageDomains(arr)
			}
		}
		parts := strings.FieldsFunc(trimmed, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r'
		})
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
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
	if !s.isAllowedImageProxyDomain(r.Context(), imgURL) {
		writeDetailError(w, http.StatusForbidden, "目标图片域名不在安全图片白名单中")
		return
	}

	// 命中内存海报热缓存（支持 ETag 304 零字节返回，消除滚屏海报墙重复穿透 TMDB CDN）
	now := time.Now()
	imgMemCacheMu.RLock()
	cached, hit := imgMemCache[imgURL]
	imgMemCacheMu.RUnlock()
	if hit && now.Before(cached.expiresAt) {
		w.Header().Set("Content-Type", cached.contentType)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		if cached.etag != "" {
			w.Header().Set("ETag", cached.etag)
			if r.Header.Get("If-None-Match") == cached.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(cached.body)
		return
	}

	cli := s.getImageProxyClient(r.Context())
	candidates := BuildImageProxyCandidates(imgURL)
	var lastErrStatus = http.StatusBadGateway
	var lastErrMsg = "获取远程图片失败"

	for _, candURL := range candidates {
		if candURL != imgURL {
			if err := notify.ValidateExternalURL(r.Context(), candURL, false); err != nil {
				continue
			}
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, candURL, nil)
		if err != nil {
			lastErrStatus = http.StatusBadRequest
			lastErrMsg = "构造图片请求失败"
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
		if strings.Contains(strings.ToLower(candURL), "doubanio.com") {
			req.Header.Set("Referer", "https://movie.douban.com/")
		}
		resp, err := cli.Do(req)
		if err != nil {
			lastErrStatus = http.StatusBadGateway
			lastErrMsg = "获取远程图片失败"
			continue
		}
		ct := resp.Header.Get("Content-Type")
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices || !strings.HasPrefix(strings.ToLower(ct), "image/") {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErrStatus = http.StatusBadGateway
			lastErrMsg = "目标响应非有效图片"
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, 15*1024*1024))
		resp.Body.Close()
		if rerr != nil || len(data) == 0 {
			lastErrStatus = http.StatusBadGateway
			lastErrMsg = "读取远程图片失败"
			continue
		}
		etag := fmt.Sprintf(`"%x-%d"`, fnv32aBytes(data), len(data))
		if len(data) <= imgMemCacheMaxItem {
			imgMemCacheMu.Lock()
			if imgMemCacheBytes+int64(len(data)) > imgMemCacheMaxBytes {
				// 优先清理过期或半数旧条目维持 32MB 预算上限
				for k, v := range imgMemCache {
					delete(imgMemCache, k)
					imgMemCacheBytes -= int64(len(v.body))
					if imgMemCacheBytes+int64(len(data)) <= imgMemCacheMaxBytes/2 {
						break
					}
				}
				if imgMemCacheBytes < 0 {
					imgMemCacheBytes = 0
				}
			}
			if old, exists := imgMemCache[imgURL]; exists {
				imgMemCacheBytes -= int64(len(old.body))
			}
			imgMemCache[imgURL] = cachedImageEntry{
				contentType: ct,
				etag:        etag,
				body:        data,
				expiresAt:   time.Now().Add(imgMemCacheTTL),
			}
			imgMemCacheBytes += int64(len(data))
			imgMemCacheMu.Unlock()
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("ETag", etag)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(data)
		return
	}
	writeDetailError(w, lastErrStatus, lastErrMsg)
}

func fnv32aBytes(b []byte) uint32 {
	var h uint32 = 2166136261
	for _, c := range b {
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}

// ==================== Setup Wizard v2（状态智能判定 / 回显 / 无损落盘 / 连通性测活） ====================

type setupWizardDownloaderInput struct {
	Skip     bool   `json:"skip"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
	APIKey   string `json:"apikey"`
}

type setupWizardMediaServerInput struct {
	Skip     bool   `json:"skip"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Host     string `json:"host"`
	PlayHost string `json:"play_host"`
	APIKey   string `json:"apikey"`
	Username string `json:"username"`
}

type setupWizardDirectoryInput struct {
	Skip           bool   `json:"skip"`
	Name           string `json:"name"`
	Storage        string `json:"storage"`
	DownloadPath   string `json:"download_path"`
	LibraryStorage string `json:"library_storage"`
	LibraryPath    string `json:"library_path"`
	TransferType   string `json:"transfer_type"`
}

type setupWizardNeoWarpInput struct {
	Enabled     *bool  `json:"enabled,omitempty"`
	Port        *int   `json:"port,omitempty"`
	ServerType  string `json:"server_type,omitempty"`
	UpstreamURL string `json:"upstream_url,omitempty"`
}

type setupWizardSaveRequest struct {
	Skip         bool                         `json:"skip"`
	ProxyHost    *string                      `json:"proxy_host,omitempty"`
	TMDBAPIKey   string                       `json:"tmdb_api_key,omitempty"`
	Downloader   *setupWizardDownloaderInput  `json:"downloader,omitempty"`
	Directory    *setupWizardDirectoryInput   `json:"directory,omitempty"`
	MediaServer  *setupWizardMediaServerInput `json:"media_server,omitempty"`
	NeoWarp      *setupWizardNeoWarpInput     `json:"neowarp,omitempty"`
	FilterPreset string                       `json:"filter_preset,omitempty"`
}

type setupWizardTestRequest struct {
	Kind     string `json:"kind"` // downloader | mediaserver
	Name     string `json:"name"`
	Type     string `json:"type"`
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
	APIKey   string `json:"apikey"`
}

func asBoolValue(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1" || s == "yes" || s == "on"
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	default:
		return false
	}
}

func isExplicitSetupIncomplete(val any) bool {
	if b, ok := val.(bool); ok {
		return !b
	}
	if m, ok := val.(map[string]any); ok {
		if c, has := m["completed"]; has && !asBoolValue(c) {
			return true
		}
	}
	return false
}

func hasNonEmptySlice(raw any) bool {
	switch s := raw.(type) {
	case []any:
		return len(s) > 0
	case []map[string]any:
		return len(s) > 0
	default:
		return false
	}
}

func isMaskedInputPlaceholder(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	return strings.Contains(s, "******") || strings.Contains(s, "***")
}

// isSetupWizardCompleted 统一判定当前系统是否已完成初始化向导：
// ① SetupWizardState 为 true 或 map 中 completed == true；
// ② 兼容历史 SetupWizard 非空 map 且未显式 completed: false；
// ③ 存量自动判定：已有下载器/媒体服务器/整理目录、或已有站点/整理记录、或开启 ADVANCED_MODE。
func (s *Server) isSetupWizardCompleted(ctx context.Context) (completed bool, autoDetected bool) {
	if s.deps.DB != nil {
		if raw, found, err := s.deps.DB.GetConfig(ctx, "SetupWizardState"); err == nil && found && raw != nil {
			switch v := raw.(type) {
			case bool:
				if v {
					return true, false
				}
			case map[string]any:
				if c, ok := v["completed"]; ok && asBoolValue(c) {
					return true, false
				}
			}
		}
		if rawLegacy, found, err := s.deps.DB.GetConfig(ctx, "SetupWizard"); err == nil && found && rawLegacy != nil {
			switch v := rawLegacy.(type) {
			case bool:
				if v {
					return true, false
				}
			case map[string]any:
				if len(v) > 0 {
					c, has := v["completed"]
					if !has || asBoolValue(c) {
						return true, false
					}
				}
			}
		}
	}

	if s.deps.Config != nil && s.deps.Config.GetBool(ctx, "ADVANCED_MODE", false) {
		return true, true
	}

	if s.deps.DB != nil {
		for _, key := range []string{"Downloaders", "MediaServers", "Directories"} {
			if raw, found, err := s.deps.DB.GetConfig(ctx, key); err == nil && found && hasNonEmptySlice(raw) {
				return true, true
			}
		}
		var siteCount int64
		if err := s.deps.DB.QueryRow(ctx, `SELECT COUNT(*) FROM site`).Scan(&siteCount); err == nil && siteCount > 0 {
			return true, true
		}
		var transferCount int64
		if err := s.deps.DB.QueryRow(ctx, `SELECT COUNT(*) FROM transferhistory`).Scan(&transferCount); err == nil && transferCount > 0 {
			return true, true
		}
	}

	return false, false
}

func (s *Server) loadConfigMapSlice(ctx context.Context, key string) []map[string]any {
	if s.deps.DB == nil {
		return nil
	}
	raw, ok, err := s.deps.DB.GetConfig(ctx, key)
	if err != nil || !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

func cloneStringAnyMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func mapNestedString(item map[string]any, key string) string {
	if cfg, ok := item["config"].(map[string]any); ok && cfg != nil {
		if v, ok2 := cfg[key].(string); ok2 && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if v, ok := item[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// handleGetSetupWizard 返回初始化向导完成状态与脱敏后的真实系统配置摘要。
func (s *Server) handleGetSetupWizard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	completed, autoDetected := s.isSetupWizardCompleted(ctx)

	var (
		skipped     bool
		version     int
		completedAt string
		stateObj    any
	)
	if s.deps.DB != nil {
		if raw, found, err := s.deps.DB.GetConfig(ctx, "SetupWizardState"); err == nil && found && raw != nil {
			stateObj = raw
			if m, ok := raw.(map[string]any); ok {
				skipped = asBoolValue(m["skipped"])
				if ver, ok := m["version"].(float64); ok {
					version = int(ver)
				}
				if ts, ok := m["completed_at"].(string); ok {
					completedAt = ts
				}
			}
		}
	}

	rawProxy := ""
	rawTMDBKey := ""
	if s.deps.Config != nil {
		rawProxy = strings.TrimSpace(s.deps.Config.GetString(ctx, "PROXY_HOST", ""))
		rawTMDBKey = strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_KEY", ""))
	}

	siteCount := 0
	activeSiteCount := 0
	if s.deps.DB != nil {
		if sites, err := s.deps.DB.ListSites(ctx); err == nil {
			siteCount = len(sites)
			for _, st := range sites {
				if st.IsActive {
					activeSiteCount++
				}
			}
		}
	}

	rawDownloaders := s.loadConfigMapSlice(ctx, "Downloaders")
	dlSummaries := make([]map[string]any, 0, len(rawDownloaders))
	for _, item := range rawDownloaders {
		dlSummaries = append(dlSummaries, map[string]any{
			"name":         stringVal(item, "name", ""),
			"type":         strings.ToLower(stringVal(item, "type", "")),
			"host":         mapNestedString(item, "host"),
			"username":     mapNestedString(item, "username"),
			"default":      asBoolValue(item["default"]),
			"enabled":      item["enabled"] == nil || asBoolValue(item["enabled"]),
			"has_password": mapNestedString(item, "password") != "",
			"has_apikey":   mapNestedString(item, "apikey") != "" || mapNestedString(item, "api_key") != "",
		})
	}

	rawMediaServers := s.loadConfigMapSlice(ctx, "MediaServers")
	msSummaries := make([]map[string]any, 0, len(rawMediaServers))
	for _, item := range rawMediaServers {
		hasKey := mapNestedString(item, "apikey") != "" ||
			mapNestedString(item, "api_key") != "" ||
			mapNestedString(item, "token") != ""
		msSummaries = append(msSummaries, map[string]any{
			"name":       stringVal(item, "name", ""),
			"type":       strings.ToLower(stringVal(item, "type", "")),
			"host":       mapNestedString(item, "host"),
			"play_host":  mapNestedString(item, "play_host"),
			"username":   mapNestedString(item, "username"),
			"enabled":    item["enabled"] == nil || asBoolValue(item["enabled"]),
			"has_apikey": hasKey,
		})
	}

	rawDirs := s.loadConfigMapSlice(ctx, "Directories")
	dirSummaries := make([]map[string]any, 0, len(rawDirs))
	for _, item := range rawDirs {
		dirSummaries = append(dirSummaries, map[string]any{
			"name":            stringVal(item, "name", ""),
			"storage":         stringVal(item, "storage", "local"),
			"download_path":   stringVal(item, "download_path", ""),
			"library_storage": stringVal(item, "library_storage", "local"),
			"library_path":    stringVal(item, "library_path", ""),
			"transfer_type":   stringVal(item, "transfer_type", "link"),
			"monitor_type":    stringVal(item, "monitor_type", "downloader"),
		})
	}

	neoWarpCfg := DefaultMediaProxyConfig()
	neoWarpPort := 8097
	if s.deps.DB != nil {
		if rawNW, ok, _ := s.deps.DB.GetConfig(ctx, "NeoWarpConfig"); ok && rawNW != nil {
			if b, err := json.Marshal(rawNW); err == nil {
				_ = json.Unmarshal(b, &neoWarpCfg)
			}
		}
	}
	if p := parsePortFromListenAddr(neoWarpCfg.ListenAddr); p > 0 {
		neoWarpPort = p
	} else if s.deps.Config != nil {
		if rawPort, ok := s.deps.Config.GetRuntimeEnv(ctx, "NEOWARP_PORT"); ok {
			if p := asIntValue(rawPort); p > 0 {
				neoWarpPort = p
			}
		}
	}

	profiles := LoadStructuredFilterProfiles(ctx, s.deps.DB)
	profileSummaries := make([]map[string]any, 0, len(profiles))
	activeProfile := ""
	for _, p := range profiles {
		profileSummaries = append(profileSummaries, map[string]any{
			"name":        p.Name,
			"description": p.Description,
			"enabled":     p.Enabled,
			"media_type":  p.MediaType,
		})
		if activeProfile == "" && p.Enabled {
			activeProfile = p.Name
		}
	}
	if activeProfile == "" && len(profiles) > 0 {
		activeProfile = profiles[0].Name
	}

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"completed":     completed,
			"auto_detected": autoDetected,
			"skipped":       skipped,
			"version":       version,
			"completed_at":  completedAt,
			"state":         stateObj,
			"summary": map[string]any{
				"proxy_host":              config.MaskProxyURL(rawProxy),
				"tmdb_api_key_configured": rawTMDBKey != "",
				"tmdb_api_key_masked":     config.MaskSecretValue(rawTMDBKey),
				"site_count":              siteCount,
				"active_site_count":       activeSiteCount,
				"downloaders":             dlSummaries,
				"media_servers":           msSummaries,
				"directories":             dirSummaries,
				"directory_count":         len(dirSummaries),
				"neowarp": map[string]any{
					"enabled":      neoWarpCfg.Enabled,
					"listen_port":  neoWarpPort,
					"server_type":  neoWarpCfg.ServerType,
					"server_name":  neoWarpCfg.ServerName,
					"upstream_url": neoWarpCfg.UpstreamURL,
				},
				"filter_profiles":       profileSummaries,
				"active_filter_profile": activeProfile,
			},
		},
	})
}

func stringVal(m map[string]any, key, def string) string {
	if m == nil {
		return def
	}
	if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func asIntValue(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}

// handleSaveSetupWizard 持久化初始化状态，支持一键跳过或将用户配置无损合并到真实设置项并广播热重载。
func (s *Server) handleSaveSetupWizard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusInternalServerError, "数据库未初始化")
		return
	}
	var req setupWizardSaveRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "初始化请求体格式无效")
		return
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	if req.Skip {
		state := map[string]any{
			"completed":    true,
			"skipped":      true,
			"version":      2,
			"completed_at": nowStr,
		}
		if err := s.deps.DB.SetConfig(ctx, "SetupWizardState", state); err != nil {
			writeDetailError(w, http.StatusInternalServerError, "写入初始化状态失败")
			return
		}
		if s.deps.Bus != nil {
			s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{
				"keys":   []string{"SetupWizardState"},
				"source": "setup_wizard_skip",
			})
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Message: "已跳过初始化向导",
			Data:    state,
		})
		return
	}

	// 校验关键参数红线与范围
	if req.NeoWarp != nil {
		if strings.EqualFold(strings.TrimSpace(req.NeoWarp.ServerType), "plex") {
			writeDetailError(w, http.StatusBadRequest, mediaproxy.ErrPlexProxyForbidden.Error())
			return
		}
		if req.NeoWarp.Port != nil && (*req.NeoWarp.Port < 1 || *req.NeoWarp.Port > 65535) {
			writeDetailError(w, http.StatusBadRequest, "Neo-Warp 反代端口必须在 1-65535 之间")
			return
		}
	}

	updatedKeys := make([]string, 0, 8)
	appendKey := func(k string) {
		for _, existing := range updatedKeys {
			if existing == k {
				return
			}
		}
		updatedKeys = append(updatedKeys, k)
	}

	// 1. 代理与 TMDB API Key（仅当真正改动或非空非掩码时落盘 Env:*）
	if s.deps.Config != nil {
		if req.ProxyHost != nil {
			incomingProxy := strings.TrimSpace(*req.ProxyHost)
			currProxy := strings.TrimSpace(s.deps.Config.GetString(ctx, "PROXY_HOST", ""))
			maskedCurr := config.MaskProxyURL(currProxy)
			if incomingProxy != currProxy && incomingProxy != maskedCurr && !isMaskedInputPlaceholder(incomingProxy) {
				if _, blocked, _, err := s.deps.Config.UpdateEnv(ctx, map[string]any{"PROXY_HOST": incomingProxy}); err != nil || len(blocked) > 0 {
					writeDetailError(w, http.StatusInternalServerError, "保存代理设置失败")
					return
				}
				appendKey("PROXY_HOST")
				appendKey("Env:PROXY_HOST")
			}
		}

		tmdbTrim := strings.TrimSpace(req.TMDBAPIKey)
		if tmdbTrim != "" && !isMaskedInputPlaceholder(tmdbTrim) {
			currTMDB := strings.TrimSpace(s.deps.Config.GetString(ctx, "TMDB_API_KEY", ""))
			if tmdbTrim != currTMDB && tmdbTrim != config.MaskSecretValue(currTMDB) {
				if _, blocked, _, err := s.deps.Config.UpdateEnv(ctx, map[string]any{"TMDB_API_KEY": tmdbTrim}); err != nil || len(blocked) > 0 {
					writeDetailError(w, http.StatusInternalServerError, "保存 TMDB API Key 失败")
					return
				}
				appendKey("TMDB_API_KEY")
				appendKey("Env:TMDB_API_KEY")
			}
		}
	}

	// 2. 下载器无损合并（按 name 匹配更新非空字段，掩码/空密钥保留原值；新名称则追加且不破坏存量多实例）
	if req.Downloader != nil && !req.Downloader.Skip && strings.TrimSpace(req.Downloader.Host) != "" {
		existing := s.loadConfigMapSlice(ctx, "Downloaders")
		merged, changed := mergeSetupDownloader(existing, *req.Downloader)
		if changed {
			if err := s.deps.DB.SetConfig(ctx, "Downloaders", merged); err != nil {
				writeDetailError(w, http.StatusInternalServerError, "保存下载器配置失败")
				return
			}
			appendKey("Downloaders")
		}
	}

	// 3. 整理目录无损合并
	if req.Directory != nil && !req.Directory.Skip &&
		(strings.TrimSpace(req.Directory.DownloadPath) != "" || strings.TrimSpace(req.Directory.LibraryPath) != "") {
		existing := s.loadConfigMapSlice(ctx, "Directories")
		merged, changed := mergeSetupDirectory(existing, *req.Directory)
		if changed {
			if err := s.deps.DB.SetConfig(ctx, "Directories", merged); err != nil {
				writeDetailError(w, http.StatusInternalServerError, "保存整理目录失败")
				return
			}
			appendKey("Directories")
		}
	}

	// 4. 媒体服务器无损合并
	var savedPrimaryMS struct {
		name string
		tp   string
		host string
	}
	if req.MediaServer != nil && !req.MediaServer.Skip && strings.TrimSpace(req.MediaServer.Host) != "" {
		existing := s.loadConfigMapSlice(ctx, "MediaServers")
		merged, changed, msName, msType, msHost := mergeSetupMediaServer(existing, *req.MediaServer)
		savedPrimaryMS.name = msName
		savedPrimaryMS.tp = msType
		savedPrimaryMS.host = msHost
		if changed {
			if err := s.deps.DB.SetConfig(ctx, "MediaServers", merged); err != nil {
				writeDetailError(w, http.StatusInternalServerError, "保存媒体服务器配置失败")
				return
			}
			appendKey("MediaServers")
		}
	}

	// 5. Neo-Warp 302 反代无损合并（保留其余高阶字段，严禁 Plex 反代）
	if req.NeoWarp != nil && (req.NeoWarp.Enabled != nil || req.NeoWarp.Port != nil) {
		nwMap := s.loadNeoWarpRawMap(ctx)
		if req.NeoWarp.Enabled != nil {
			nwMap["enabled"] = *req.NeoWarp.Enabled
		}
		if req.NeoWarp.Port != nil && *req.NeoWarp.Port > 0 {
			nwMap["listen_addr"] = fmt.Sprintf(":%d", *req.NeoWarp.Port)
		}
		if up := strings.TrimSpace(req.NeoWarp.UpstreamURL); up != "" {
			nwMap["upstream_url"] = up
		} else if stringVal(nwMap, "upstream_url", "") == "" {
			if savedPrimaryMS.host != "" && (savedPrimaryMS.tp == "emby" || savedPrimaryMS.tp == "jellyfin") {
				nwMap["server_type"] = savedPrimaryMS.tp
				nwMap["server_name"] = savedPrimaryMS.name
				nwMap["upstream_url"] = savedPrimaryMS.host
			}
		}
		if st := strings.ToLower(strings.TrimSpace(req.NeoWarp.ServerType)); st == "emby" || st == "jellyfin" {
			nwMap["server_type"] = st
		}
		if err := s.deps.DB.SetConfig(ctx, "NeoWarpConfig", nwMap); err != nil {
			writeDetailError(w, http.StatusInternalServerError, "保存 Neo-Warp 配置失败")
			return
		}
		appendKey("NeoWarpConfig")
	}

	// 6. 过滤规则预设（无损启用/追加，绝不覆盖已有自定义规则组）
	presetID := strings.TrimSpace(req.FilterPreset)
	if presetID != "" && presetID != "keep_existing" && presetID != "skip" {
		if tpl, ok := buildSetupFilterPreset(presetID); ok {
			existingProfiles := LoadStructuredFilterProfiles(ctx, s.deps.DB)
			mergedProfiles, changed := mergeSetupFilterProfile(existingProfiles, tpl)
			if changed {
				if err := s.deps.DB.SetConfig(ctx, "StructuredFilterProfiles", mergedProfiles); err != nil {
					writeDetailError(w, http.StatusInternalServerError, "保存过滤规则预设失败")
					return
				}
				s.reloadPhase2OnConfigChange(ctx, "StructuredFilterProfiles")
				appendKey("StructuredFilterProfiles")
			}
		}
	}

	// 7. 持久化 SetupWizardState
	state := map[string]any{
		"completed":    true,
		"skipped":      false,
		"version":      2,
		"completed_at": nowStr,
	}
	if err := s.deps.DB.SetConfig(ctx, "SetupWizardState", state); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "写入初始化完成状态失败")
		return
	}

	if s.deps.Bus != nil {
		keysToPublish := append([]string(nil), updatedKeys...)
		keysToPublish = append(keysToPublish, "SetupWizardState")
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{
			"keys":   keysToPublish,
			"source": "setup_wizard",
		})
	}

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "初始化配置已保存并生效",
		Data: map[string]any{
			"state":        state,
			"updated_keys": updatedKeys,
		},
	})
}

func mergeSetupDownloader(existing []map[string]any, in setupWizardDownloaderInput) ([]map[string]any, bool) {
	host := strings.TrimSpace(in.Host)
	if host == "" {
		return existing, false
	}
	tp := strings.ToLower(strings.TrimSpace(in.Type))
	if tp == "" {
		tp = downloader.TypeQBittorrent
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		switch tp {
		case downloader.TypeTransmission:
			name = "Transmission"
		case downloader.TypeRTorrent:
			name = "rTorrent"
		default:
			name = "qBittorrent"
		}
	}

	out := make([]map[string]any, 0, len(existing)+1)
	matchedIdx := -1
	hasDefault := false
	for i, item := range existing {
		cp := cloneStringAnyMap(item)
		if asBoolValue(cp["default"]) {
			hasDefault = true
		}
		itemName := stringVal(cp, "name", "")
		if matchedIdx < 0 && strings.EqualFold(itemName, name) {
			matchedIdx = i
		}
		out = append(out, cp)
	}

	if matchedIdx >= 0 {
		target := out[matchedIdx]
		target["type"] = tp
		if target["enabled"] == nil {
			target["enabled"] = true
		}
		cfg := cloneStringAnyMap(asStringAnyMap(target["config"]))
		cfg["host"] = host
		if u := strings.TrimSpace(in.Username); u != "" {
			cfg["username"] = u
		}
		if p := strings.TrimSpace(in.Password); p != "" && !isMaskedInputPlaceholder(p) {
			cfg["password"] = p
		}
		if k := strings.TrimSpace(in.APIKey); k != "" && !isMaskedInputPlaceholder(k) {
			cfg["apikey"] = k
		}
		target["config"] = cfg
		out[matchedIdx] = target
		return out, true
	}

	cfg := map[string]any{
		"host":     host,
		"category": true,
	}
	if u := strings.TrimSpace(in.Username); u != "" {
		cfg["username"] = u
	}
	if p := strings.TrimSpace(in.Password); p != "" && !isMaskedInputPlaceholder(p) {
		cfg["password"] = p
	}
	if k := strings.TrimSpace(in.APIKey); k != "" && !isMaskedInputPlaceholder(k) {
		cfg["apikey"] = k
	}
	out = append(out, map[string]any{
		"name":         name,
		"type":         tp,
		"default":      !hasDefault,
		"enabled":      true,
		"path_mapping": []any{},
		"config":       cfg,
	})
	return out, true
}

func mergeSetupMediaServer(existing []map[string]any, in setupWizardMediaServerInput) ([]map[string]any, bool, string, string, string) {
	host := strings.TrimSpace(in.Host)
	if host == "" {
		return existing, false, "", "", ""
	}
	tp := strings.ToLower(strings.TrimSpace(in.Type))
	if tp == "" {
		tp = mediaserver.ServerTypeEmby
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		switch tp {
		case mediaserver.ServerTypeJellyfin:
			name = "Jellyfin"
		case mediaserver.ServerTypePlex:
			name = "Plex"
		default:
			name = "Emby"
		}
	}

	out := make([]map[string]any, 0, len(existing)+1)
	matchedIdx := -1
	for i, item := range existing {
		cp := cloneStringAnyMap(item)
		itemName := stringVal(cp, "name", "")
		if matchedIdx < 0 && strings.EqualFold(itemName, name) {
			matchedIdx = i
		}
		out = append(out, cp)
	}

	secretField := "apikey"
	if tp == mediaserver.ServerTypePlex {
		secretField = "token"
	}

	if matchedIdx >= 0 {
		target := out[matchedIdx]
		target["type"] = tp
		if target["enabled"] == nil {
			target["enabled"] = true
		}
		cfg := cloneStringAnyMap(asStringAnyMap(target["config"]))
		cfg["host"] = host
		if ph := strings.TrimSpace(in.PlayHost); ph != "" {
			cfg["play_host"] = ph
		}
		if u := strings.TrimSpace(in.Username); u != "" {
			cfg["username"] = u
		}
		if k := strings.TrimSpace(in.APIKey); k != "" && !isMaskedInputPlaceholder(k) {
			cfg[secretField] = k
		}
		target["config"] = cfg
		out[matchedIdx] = target
		return out, true, name, tp, host
	}

	cfg := map[string]any{
		"host": host,
	}
	if ph := strings.TrimSpace(in.PlayHost); ph != "" {
		cfg["play_host"] = ph
	}
	if u := strings.TrimSpace(in.Username); u != "" {
		cfg["username"] = u
	}
	if k := strings.TrimSpace(in.APIKey); k != "" && !isMaskedInputPlaceholder(k) {
		cfg[secretField] = k
	}
	out = append(out, map[string]any{
		"name":           name,
		"type":           tp,
		"enabled":        true,
		"sync_libraries": []string{"all"},
		"config":         cfg,
	})
	return out, true, name, tp, host
}

func mergeSetupDirectory(existing []map[string]any, in setupWizardDirectoryInput) ([]map[string]any, bool) {
	dlPath := strings.TrimSpace(in.DownloadPath)
	libPath := strings.TrimSpace(in.LibraryPath)
	if dlPath == "" && libPath == "" {
		return existing, false
	}
	storage := strings.TrimSpace(in.Storage)
	if storage == "" {
		storage = "local"
	}
	libStorage := strings.TrimSpace(in.LibraryStorage)
	if libStorage == "" {
		libStorage = storage
	}
	transferType := strings.TrimSpace(in.TransferType)
	if transferType == "" {
		if storage == "local" && libStorage == "local" {
			transferType = "link"
		} else {
			transferType = "copy"
		}
	}
	name := strings.TrimSpace(in.Name)

	out := make([]map[string]any, 0, len(existing)+1)
	matchedIdx := -1
	for i, item := range existing {
		cp := cloneStringAnyMap(item)
		itemName := stringVal(cp, "name", "")
		if name != "" && strings.EqualFold(itemName, name) {
			matchedIdx = i
		} else if name == "" &&
			stringVal(cp, "storage", "local") == storage &&
			stringVal(cp, "download_path", "") == dlPath &&
			stringVal(cp, "library_storage", "local") == libStorage &&
			stringVal(cp, "library_path", "") == libPath {
			matchedIdx = i
		}
		out = append(out, cp)
	}

	if matchedIdx >= 0 {
		target := out[matchedIdx]
		target["storage"] = storage
		if dlPath != "" {
			target["download_path"] = dlPath
		}
		target["library_storage"] = libStorage
		if libPath != "" {
			target["library_path"] = libPath
		}
		target["transfer_type"] = transferType
		out[matchedIdx] = target
		return out, true
	}

	if name == "" {
		name = fmt.Sprintf("目录配置 %d", len(out)+1)
	}
	entry := map[string]any{
		"name":                    name,
		"storage":                 storage,
		"download_path":           dlPath,
		"priority":                len(out),
		"monitor_type":            "downloader",
		"monitor_mode":            "fast",
		"media_type":              "",
		"media_category":          "",
		"transfer_type":           transferType,
		"library_storage":         libStorage,
		"library_path":            libPath,
		"library_type_folder":     true,
		"library_category_folder": true,
		"renaming":                true,
		"scraping":                true,
		"notify":                  true,
		"overwrite_mode":          "size",
	}
	out = append(out, entry)
	return out, true
}

func (s *Server) loadNeoWarpRawMap(ctx context.Context) map[string]any {
	defBytes, _ := json.Marshal(DefaultMediaProxyConfig())
	out := map[string]any{}
	_ = json.Unmarshal(defBytes, &out)
	if s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(ctx, "NeoWarpConfig"); ok && raw != nil {
			if m, ok2 := raw.(map[string]any); ok2 {
				for k, v := range m {
					out[k] = v
				}
			}
		}
	}
	return out
}

func asStringAnyMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func buildSetupFilterPreset(presetID string) (domain.StructuredFilterProfile, bool) {
	switch strings.ToLower(strings.TrimSpace(presetID)) {
	case "4k_collect", "4k_dv_remux":
		return domain.StructuredFilterProfile{
			Name:        "4K 影音收藏",
			Description: "4K REMUX / BluRay / WEB-DL 逐级洗版，偏好杜比视界、中字与全景声",
			Enabled:     true,
			L1: domain.L1HardGates{
				BlockedResolutions: []string{"480p"},
				BlockedSources:     []string{"CAM"},
				MinSeeders:         1,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K REMUX / 蓝光", Resolutions: []string{"2160p"}, Sources: []string{"Remux", "BluRay"}, VideoCodecs: []string{"HEVC"}},
				{Name: "4K WEB-DL", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL"}, VideoCodecs: []string{"HEVC"}},
				{Name: "1080p 蓝光 / WEB", Resolutions: []string{"1080p"}, Sources: []string{"Remux", "BluRay", "WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "w-dvp8", Label: "杜比视界 P8", Feature: "dvp8", Weight: 40},
				{ID: "w-zhsub", Label: "中文字幕", Feature: "chinese_sub", Weight: 35},
				{ID: "w-atmos", Label: "杜比全景声", Feature: "atmos", Weight: 20},
				{ID: "w-free", Label: "免费种", Feature: "freeleech", Weight: 15},
			},
			UpgradeMinDelta: 25,
		}, true
	case "jp_kr_drama", "webdl_fast":
		return domain.StructuredFilterProfile{
			Name:        "日韩剧追更",
			Description: "适合日剧/韩剧/美剧追更，优先熟肉中字、特效字幕与一线官组",
			Enabled:     true,
			MediaType:   "电视剧",
			L1: domain.L1HardGates{
				BlockedResolutions: []string{"480p"},
				BlockedSources:     []string{"CAM", "DVDRip"},
				RequireChineseSub:  true,
				MinSeeders:         1,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K WEB-DL", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL"}},
				{Name: "1080p WEB-DL / 蓝光", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL", "BluRay"}},
				{Name: "1080p 通用兜底", Resolutions: []string{"1080p"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "w-effect", Label: "特效字幕", Feature: "effect_sub", Weight: 30},
				{ID: "w-zhsub", Label: "中文字幕", Feature: "chinese_sub", Weight: 25},
				{ID: "w-official", Label: "官组/官种", Feature: "official", Weight: 20},
				{ID: "w-free", Label: "免费种", Feature: "freeleech", Weight: 10},
			},
			UpgradeMinDelta: 20,
		}, true
	case "anime":
		return domain.StructuredFilterProfile{
			Name:        "动漫番剧",
			Description: "适合日漫番剧追更与 BD 洗版，优先简繁特效字幕与知名字幕组",
			Enabled:     true,
			MediaType:   "电视剧",
			L1: domain.L1HardGates{
				BlockedResolutions: []string{"480p"},
				BlockedSources:     []string{"CAM"},
				MinSeeders:         1,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "BD 蓝光洗版档", Resolutions: []string{"2160p", "1080p"}, Sources: []string{"BluRay", "Remux"}},
				{Name: "1080p WEB 新番档", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL"}},
				{Name: "番剧通用兜底"},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "w-effect", Label: "特效字幕", Feature: "effect_sub", Weight: 35},
				{ID: "w-zhsub", Label: "中文字幕", Feature: "chinese_sub", Weight: 30},
				{ID: "w-team", Label: "知名番剧字幕组", Feature: "team:LoliHouse|VCB-Studio|Nekomoe|ANi|Sakurato|Snow-Raws", Weight: 25},
				{ID: "w-flac", Label: "FLAC 无损音轨", Feature: "flac", Weight: 15},
			},
			UpgradeMinDelta: 20,
		}, true
	case "slim_1080p", "compact_1080p":
		return domain.StructuredFilterProfile{
			Name:        "省流 1080P",
			Description: "控制硬盘空间占用，仅收 1080p 资源并限制单集最大体积",
			Enabled:     true,
			L1: domain.L1HardGates{
				BlockedResolutions:  []string{"2160p", "480p"},
				BlockedSources:      []string{"CAM", "Remux"},
				MinSeeders:          1,
				MaxSizeGBPerEpisode: 5,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "1080p HEVC 优选", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL", "BluRay"}, VideoCodecs: []string{"HEVC"}},
				{Name: "1080p 通用档", Resolutions: []string{"1080p"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "w-zhsub", Label: "中文字幕", Feature: "chinese_sub", Weight: 35},
				{ID: "w-hevc", Label: "HEVC", Feature: "hevc", Weight: 15},
				{ID: "w-free", Label: "免费种", Feature: "freeleech", Weight: 15},
			},
			UpgradeMinDelta: 20,
		}, true
	default:
		return domain.StructuredFilterProfile{}, false
	}
}

func mergeSetupFilterProfile(existing []domain.StructuredFilterProfile, tpl domain.StructuredFilterProfile) ([]domain.StructuredFilterProfile, bool) {
	out := make([]domain.StructuredFilterProfile, len(existing))
	copy(out, existing)
	for i := range out {
		if strings.EqualFold(strings.TrimSpace(out[i].Name), strings.TrimSpace(tpl.Name)) {
			if out[i].Enabled {
				return out, false
			}
			out[i].Enabled = true
			return out, true
		}
	}
	out = append(out, tpl)
	return out, true
}

// handleTestSetupWizardTarget 支持在向导保存前即时检测下载器或媒体服务器连通性与认证状态。
func (s *Server) handleTestSetupWizardTarget(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req setupWizardTestRequest
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "测试请求格式无效")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	host := strings.TrimSpace(req.Host)
	name := strings.TrimSpace(req.Name)
	tp := strings.ToLower(strings.TrimSpace(req.Type))
	username := strings.TrimSpace(req.Username)
	password := strings.TrimSpace(req.Password)
	apiKey := strings.TrimSpace(req.APIKey)

	switch kind {
	case "downloader":
		// 若凭证未填或为掩码占位符，从库中同名既有实例无损补齐真实凭据再探测
		if name != "" {
			for _, item := range s.loadConfigMapSlice(ctx, "Downloaders") {
				if strings.EqualFold(stringVal(item, "name", ""), name) {
					if host == "" {
						host = mapNestedString(item, "host")
					}
					if tp == "" {
						tp = strings.ToLower(stringVal(item, "type", ""))
					}
					if username == "" {
						username = mapNestedString(item, "username")
					}
					if password == "" || isMaskedInputPlaceholder(password) {
						password = mapNestedString(item, "password")
					}
					if apiKey == "" || isMaskedInputPlaceholder(apiKey) {
						apiKey = mapNestedString(item, "apikey")
						if apiKey == "" {
							apiKey = mapNestedString(item, "api_key")
						}
					}
					break
				}
			}
		}
		if tp == "" {
			tp = downloader.TypeQBittorrent
		}
		if host == "" || (!strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://")) {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "请填写以 http:// 或 https:// 开头的下载器访问地址"})
			return
		}
		drv, err := downloader.NewDriver(downloader.InstanceConfig{
			Name:     name,
			Type:     tp,
			Host:     host,
			Username: username,
			Password: password,
			APIKey:   apiKey,
			Enabled:  true,
			Timeout:  6 * time.Second,
		}, nil)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "初始化下载器驱动失败: " + err.Error()})
			return
		}
		start := time.Now()
		testCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		ver, err := drv.Ping(testCtx)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "连接下载器失败: " + err.Error()})
			return
		}
		msg := "下载器连接与认证正常"
		if strings.TrimSpace(ver) != "" {
			msg += " (" + strings.TrimSpace(ver) + ")"
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Message: msg,
			Data: map[string]any{
				"ok":         true,
				"version":    ver,
				"latency_ms": time.Since(start).Milliseconds(),
			},
		})

	case "mediaserver":
		if name != "" {
			for _, item := range s.loadConfigMapSlice(ctx, "MediaServers") {
				if strings.EqualFold(stringVal(item, "name", ""), name) {
					if host == "" {
						host = mapNestedString(item, "host")
					}
					if tp == "" {
						tp = strings.ToLower(stringVal(item, "type", ""))
					}
					if username == "" {
						username = mapNestedString(item, "username")
					}
					if apiKey == "" || isMaskedInputPlaceholder(apiKey) {
						apiKey = mapNestedString(item, "apikey")
						if apiKey == "" {
							apiKey = mapNestedString(item, "token")
						}
					}
					break
				}
			}
		}
		if tp == "" {
			tp = mediaserver.ServerTypeEmby
		}
		if host == "" || (!strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://")) {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "请填写以 http:// 或 https:// 开头的媒体服务器地址"})
			return
		}
		scfg := mediaserver.ServerConfig{
			Name:           name,
			Type:           tp,
			Host:           host,
			APIKey:         apiKey,
			Username:       username,
			Enabled:        true,
			RequestTimeout: 6 * time.Second,
		}
		var cli mediaserver.ServerClient
		switch tp {
		case mediaserver.ServerTypeEmby:
			cli = mediaserver.NewEmbyClient(scfg)
		case mediaserver.ServerTypeJellyfin:
			cli = mediaserver.NewJellyfinClient(scfg)
		case mediaserver.ServerTypePlex:
			cli = mediaserver.NewPlexClient(scfg)
		default:
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "不支持的媒体服务器类型: " + tp})
			return
		}
		start := time.Now()
		testCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		libs, err := cli.GetLibraries(testCtx)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "连接媒体服务器失败: " + err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Message: fmt.Sprintf("媒体服务器连接正常（共 %d 个媒体库）", len(libs)),
			Data: map[string]any{
				"ok":         true,
				"libraries":  len(libs),
				"latency_ms": time.Since(start).Milliseconds(),
			},
		})

	default:
		writeDetailError(w, http.StatusBadRequest, "不支持的测试目标类型")
	}
}
