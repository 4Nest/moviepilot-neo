package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaproxy"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/notify"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

func (s *Server) registerCloudWarpNotifyRoutes() {
	// /api/v1/cloud/*（115 双通道、CloudGuard、离线、分享树转存、STRM 索引/审计、LifeEvent、Emby 删片确认）
	s.mux.HandleFunc("GET /api/v1/cloud/115/avatar", s.requireUserOrResource(s.handleCloud115Avatar))
	s.mux.HandleFunc("GET /api/v1/cloud/guard", s.RequireAdmin(s.handleCloudGuard))
	s.mux.HandleFunc("POST /api/v1/cloud/guard/reset", s.RequireInteractiveAdmin(s.handleCloudGuardReset))
	s.mux.HandleFunc("GET /api/v1/cloud/status", s.RequireAdmin(s.handleCloudGuard))
	s.mux.HandleFunc("POST /api/v1/cloud/auth/oauth/url", s.RequireInteractiveAdmin(s.handleCloud115OAuthURL))
	s.mux.HandleFunc("GET /api/v1/cloud/auth/oauth/poll", s.RequireInteractiveAdmin(s.handleCloud115OAuthPoll))
	s.mux.HandleFunc("POST /api/v1/cloud/auth/pkce/qrcode", s.RequireInteractiveAdmin(s.handleCloud115PKCEQR))
	s.mux.HandleFunc("GET /api/v1/cloud/auth/pkce/poll", s.RequireInteractiveAdmin(s.handleCloud115PKCEPoll))
	s.mux.HandleFunc("POST /api/v1/cloud/auth/cookie/qrcode", s.RequireInteractiveAdmin(s.handleCloud115CookieQR))
	s.mux.HandleFunc("GET /api/v1/cloud/auth/cookie/poll", s.RequireInteractiveAdmin(s.handleCloud115CookiePoll))
	s.mux.HandleFunc("GET /api/v1/cloud/offline/tasks", s.RequireAdmin(s.handleCloudOfflineTasks))
	s.mux.HandleFunc("POST /api/v1/cloud/offline/submit", s.RequireAdmin(s.handleCloudOfflineSubmit))
	s.mux.HandleFunc("POST /api/v1/cloud/share/tree", s.RequireAdmin(s.handleCloudShareTree))
	s.mux.HandleFunc("POST /api/v1/cloud/share/transfer", s.RequireAdmin(s.handleCloudShareTransfer))
	s.mux.HandleFunc("POST /api/v1/cloud/share/mount", s.RequireAdmin(s.handleCloudShareMount))
	s.mux.HandleFunc("GET /api/v1/cloud/strm/overview", s.RequireAdmin(s.handleCloudStrmOverview))
	s.mux.HandleFunc("GET /api/v1/cloud/strm/records", s.RequireAdmin(s.handleCloudStrmRecords))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/records/action", s.RequireAdmin(s.handleCloudStrmRecordAction))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/mappings", s.RequireAdmin(s.handleCloudStrmSaveMappings))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/generate", s.RequireAdmin(s.handleCloudStrmGenerate))
	s.mux.HandleFunc("GET /api/v1/cloud/strm/generate/status", s.RequireAdmin(s.handleCloudStrmGenerateStatus))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/generate/cancel", s.RequireAdmin(s.handleCloudStrmGenerateCancel))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/rewrite", s.RequireAdmin(s.handleCloudStrmRewrite))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/mediainfo/backfill", s.RequireAdmin(s.handleCloudStrmMediaInfoBackfill))
	s.mux.HandleFunc("GET /api/v1/cloud/strm/audit", s.RequireAdmin(s.handleCloudStrmAudit))
	s.mux.HandleFunc("POST /api/v1/cloud/strm/audit/run", s.RequireAdmin(s.handleCloudStrmAuditRun))
	s.mux.HandleFunc("POST /api/v1/cloud/lifeevent/sync", s.RequireAdmin(s.handleCloudLifeEventSync))
	s.mux.HandleFunc("GET /api/v1/cloud/emby-delete-confirm", s.RequireAdmin(s.handleListEmbyDeleteConfirms))
	s.mux.HandleFunc("POST /api/v1/cloud/emby-delete-confirm/{id}/{action}", s.RequireAdmin(s.handleActionEmbyDeleteConfirm))
	s.mux.HandleFunc("GET /api/v1/cloud/sync-delete/config", s.RequireAdmin(s.handleGetSyncDeleteConfig))
	s.mux.HandleFunc("POST /api/v1/cloud/sync-delete/config", s.RequireInteractiveAdmin(s.handleSaveSyncDeleteConfig))
	s.mux.HandleFunc("GET /api/v1/cloud/sync-delete/scripterx/status", s.RequireAdmin(s.handleScripterXStatus))
	s.mux.HandleFunc("POST /api/v1/cloud/sync-delete/scripterx/setup", s.RequireInteractiveAdmin(s.handleScripterXSetup))
	s.mux.HandleFunc("POST /api/v1/cloud/sync-delete/scripterx/remove", s.RequireInteractiveAdmin(s.handleScripterXRemove))

	// /api/v1/mediaproxy/*（Neo-Warp Emby/Jellyfin 302 反代监控与启停 — 严禁 Plex 反代）
	s.mux.HandleFunc("GET /api/v1/mediaproxy/metrics", s.RequireAdmin(s.handleMediaProxyMetrics))
	s.mux.HandleFunc("GET /api/v1/mediaproxy/status", s.RequireAdmin(s.handleMediaProxyStatus))
	s.mux.HandleFunc("GET /api/v1/mediaproxy/config", s.RequireInteractiveAdmin(s.handleGetMediaProxyConfig))
	s.mux.HandleFunc("POST /api/v1/mediaproxy/config", s.RequireInteractiveAdmin(s.handleSaveMediaProxyConfig))
	s.mux.HandleFunc("POST /api/v1/mediaproxy/start", s.RequireInteractiveAdmin(s.handleStartMediaProxy))
	s.mux.HandleFunc("POST /api/v1/mediaproxy/stop", s.RequireInteractiveAdmin(s.handleStopMediaProxy))

	// 通用 /redirect 302（支持 Disney+/HDR10+ 裸 +/& 双候选解码）
	if s.deps.RedirectHandler != nil {
		s.mux.Handle("/redirect", s.deps.RedirectHandler)
		s.mux.Handle("/redirect/", s.deps.RedirectHandler)
	}

	// /api/v1/message/* & /api/v1/notification/*
	s.mux.HandleFunc("GET /api/v1/message", s.RequireUser(s.handleListMessages))
	s.mux.HandleFunc("GET /api/v1/message/{$}", s.RequireUser(s.handleListMessages))
	s.mux.HandleFunc("GET /api/v1/message/web", s.RequireUser(s.handleListMessages))
	s.mux.HandleFunc("POST /api/v1/message/web", s.RequireUser(s.handlePostWebMessage))
	s.mux.HandleFunc("GET /api/v1/message/notification", s.RequireUser(s.handleGetNotificationMessages))
	s.mux.HandleFunc("DELETE /api/v1/message/notification", s.RequireAdmin(s.handleClearNotificationMessages))
	s.mux.HandleFunc("GET /api/v1/notification/templates", s.RequireAdmin(s.handleListNotificationTemplates))
	s.mux.HandleFunc("POST /api/v1/notification/preview", s.RequireAdmin(s.handlePreviewNotificationTemplate))
	s.mux.HandleFunc("POST /api/v1/notification/test", s.RequireInteractiveAdmin(s.handleNotificationTest))
	s.registerNotificationTemplateRoutes()

	// /api/v1/webhook（支持 Emby 4.10 GET 未编码 +/& 与 POST JSON 删片二次确认 + TG Webhook 回调）
	s.mux.HandleFunc("GET /api/v1/webhook", s.handleWebhook)
	s.mux.HandleFunc("POST /api/v1/webhook", s.handleWebhook)
	s.mux.HandleFunc("GET /api/v1/webhook/{$}", s.handleWebhook)
	s.mux.HandleFunc("POST /api/v1/webhook/{$}", s.handleWebhook)
	s.mux.HandleFunc("POST /api/v1/webhook/telegram", s.handleTelegramWebhook)

	// 接线图片代理 / 外链校验私网白名单（兼容 systemconfig 与 app.env 中的 IMAGE_PROXY_ALLOWED_PRIVATE_RANGES）
	if s.deps.Config != nil {
		notify.SetAllowedPrivateRangesResolver(func(ctx context.Context) []string {
			if val, ok := s.deps.Config.GetRuntimeEnv(ctx, "IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"); ok && val != nil {
				return notify.ExtractAllowedPrivateRangeTokens(val)
			}
			if s.deps.Config.Bootstrap != nil {
				if raw := strings.TrimSpace(s.deps.Config.Bootstrap.RawLegacyEnv["IMAGE_PROXY_ALLOWED_PRIVATE_RANGES"]); raw != "" {
					return notify.ExtractAllowedPrivateRangeTokens(raw)
				}
			}
			return nil
		})
	}
}

// ==================== /api/v1/cloud/* ====================

func (s *Server) handleCloudGuard(w http.ResponseWriter, r *http.Request) {
	guard := domain.CloudGuardState{}
	var qosStats cloud115.QoSStats
	hasCookie := false
	hasHealthyCookie := false
	hasOpenAPI := false
	activeChannel := "none"
	openapiCooling := false
	openapiTier := 0
	var openapiCooldownEnd *time.Time
	openapiReason := ""
	var channels map[string]cloud115.ChannelGuardStatus
	apiQPS := cloud115.DefaultAPIQPS
	downURLQPS := cloud115.DefaultDownURLQPS
	maxCooldownMin := int(cloud115.DefaultGuardCooldown / time.Minute)
	var account *cloud115.AccountInfo
	if s.deps.Cloud115 != nil {
		guard = s.deps.Cloud115.GuardState(r.Context(), "u115")
		if q := s.deps.Cloud115.QoS(); q != nil {
			qosStats = q.Stats()
			channels = q.AllChannelGuardStatus()
			cooling, _, tier, until, reason := q.ChannelGuardInfo("openapi")
			openapiCooling = cooling
			openapiTier = tier
			openapiReason = reason
			if cooling && !until.IsZero() {
				u := until
				openapiCooldownEnd = &u
			}
		}
		var maxCd time.Duration
		_, apiQPS, downURLQPS, maxCd = s.deps.Cloud115.RuntimePolicy()
		if maxCd > 0 {
			maxCooldownMin = int(math.Ceil(maxCd.Minutes()))
		}
		hasCookie = s.deps.Cloud115.HasCookieChannel()
		hasHealthyCookie = s.deps.Cloud115.HasHealthyCookieChannel()
		hasOpenAPI = s.deps.Cloud115.HasOpenAPIChannel()
		activeChannel = s.deps.Cloud115.ActiveChannelLabel()
		if hasOpenAPI {
			uCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			if info, err := s.deps.Cloud115.AccountInfo(uCtx); err == nil && info != nil {
				account = info
			}
			cancel()
		}
	}
	state := "healthy"
	if guard.Tripped {
		state = "cooldown"
	} else if openapiCooling {
		state = "openapi_cooldown"
	} else if !hasCookie && !hasOpenAPI {
		state = "degraded"
	}
	resp := map[string]any{
		"state":                state,
		"active_channel":       activeChannel,
		"has_cookie":           hasCookie,
		"cookie_healthy":       hasHealthyCookie,
		"has_openapi":          hasOpenAPI,
		"tripped":              guard.Tripped,
		"reason":               guard.Reason,
		"cooldown_end":         guard.CooldownEnd,
		"frozen_p1_p2":         guard.FrozenP1P2 || openapiCooling,
		"openapi_cooling":      openapiCooling,
		"openapi_tier":         openapiTier,
		"openapi_cooldown_end": openapiCooldownEnd,
		"openapi_reason":       openapiReason,
		"channels":             channels,
		"api_qps":              apiQPS,
		"downurl_qps":          downURLQPS,
		"max_cooldown_min":     maxCooldownMin,
		"qos":                  qosStats,
		"p0_queue":             qosStats.P0Executed,
		"p1_queue":             qosStats.P1Executed,
		"p2_queue":             qosStats.P2Executed,
	}
	if account != nil {
		resp["account"] = account
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCloudGuardReset(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Cloud115 == nil || s.deps.Cloud115.QoS() == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	s.deps.Cloud115.QoS().ResetGuard()
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已解除 115 风控冷却并重置阶梯档位"})
}

func shortAuthRef(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 8 {
		return v[:8] + "..."
	}
	return v
}

func (s *Server) handleCloud115OAuthURL(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	sess, err := s.deps.Cloud115.GenerateOAuthURL(r.Context())
	if err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(r.Context(), "获取 115 Open OAuth2 授权链接失败", "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if s.deps.Logs != nil {
		s.deps.Logs.Logger(domain.ScopeCloud115).InfoContext(r.Context(), "已生成 115 Open OAuth2 授权会话", "state_ref", shortAuthRef(sess.State))
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: sess})
}

func (s *Server) handleCloud115OAuthPoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	res, err := s.deps.Cloud115.PollOAuthStatus(r.Context(), state)
	if err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(r.Context(), "轮询 115 Open OAuth2 状态失败", "state_ref", shortAuthRef(state), "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if s.deps.Logs != nil && res != nil && res.Status != 0 {
		s.deps.Logs.Logger(domain.ScopeCloud115).InfoContext(r.Context(), "115 Open OAuth2 授权状态更新",
			"state_ref", shortAuthRef(state), "status", res.Status, "authenticated", res.Authenticated, "tip", res.Tip)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: res})
}

func (s *Server) handleCloud115PKCEQR(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	var req struct {
		AppID string `json:"app_id"`
	}
	_ = decodeJSONBody(r, &req)
	sess, err := s.deps.Cloud115.GeneratePKCEQRCodeWithAppID(r.Context(), req.AppID)
	if err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(r.Context(), "生成 115 PKCE 二维码失败", "app_id", strings.TrimSpace(req.AppID), "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if s.deps.Logs != nil {
		s.deps.Logs.Logger(domain.ScopeCloud115).InfoContext(r.Context(), "已生成 115 PKCE 二维码会话", "uid_ref", shortAuthRef(sess.UID), "app_id", sess.AppID)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: sess})
}

func (s *Server) handleCloud115PKCEPoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	res, err := s.deps.Cloud115.PollPKCEStatusWithUID(r.Context(), uid)
	if err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(r.Context(), "轮询 115 PKCE 扫码状态失败", "uid_ref", shortAuthRef(uid), "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if s.deps.Logs != nil && res != nil && res.Status != 0 {
		s.deps.Logs.Logger(domain.ScopeCloud115).InfoContext(r.Context(), "115 PKCE 扫码状态更新",
			"uid_ref", shortAuthRef(uid), "status", res.Status, "authenticated", res.Authenticated, "tip", res.Tip)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: res})
}

func (s *Server) handleCloud115CookieQR(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	var req struct {
		App string `json:"app"`
	}
	_ = decodeJSONBody(r, &req)
	app := cloud115.CookieChannelApp(strings.TrimSpace(req.App))
	if app == "" {
		app = cloud115.AppWeb
	}
	sess, err := s.deps.Cloud115.GenerateCookieQRCode(r.Context(), app)
	if err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(r.Context(), "生成 115 多端 Cookie 二维码失败", "app", string(app), "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if s.deps.Logs != nil {
		s.deps.Logs.Logger(domain.ScopeCloud115).InfoContext(r.Context(), "已生成 115 多端 Cookie 二维码会话", "app", string(app), "uid_ref", shortAuthRef(sess.UID))
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: sess})
}

func (s *Server) handleCloud115CookiePoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	res, err := s.deps.Cloud115.PollCookieQRCode(r.Context(), uid)
	if err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(r.Context(), "轮询 115 Cookie 扫码状态失败", "uid_ref", shortAuthRef(uid), "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if s.deps.Logs != nil && res != nil && res.Status != 0 {
		s.deps.Logs.Logger(domain.ScopeCloud115).InfoContext(r.Context(), "115 Cookie 扫码状态更新",
			"uid_ref", shortAuthRef(uid), "app", res.App, "status", res.Status, "authenticated", res.Authenticated, "tip", res.Tip)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: res})
}

func (s *Server) handleCloudOfflineTasks(w http.ResponseWriter, r *http.Request) {
	list, err := s.deps.DB.ListOfflineTaskTracks(r.Context(), "")
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询离线任务失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "items": list, "data": list})
}

func (s *Server) handleCloudOfflineSubmit(w http.ResponseWriter, r *http.Request) {
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	var req struct {
		URL       string   `json:"url"`
		URLs      []string `json:"urls"`
		TargetCID string   `json:"target_cid"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "离线链接参数无效")
		return
	}
	var links []string
	if u := strings.TrimSpace(req.URL); u != "" {
		links = append(links, u)
	}
	for _, u := range req.URLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			links = append(links, trimmed)
		}
	}
	if len(links) == 0 {
		writeDetailError(w, http.StatusBadRequest, "缺少离线链接")
		return
	}
	results := make([]any, 0, len(links))
	var failed []string
	for _, link := range links {
		rec, err := s.deps.Cloud115.AddOfflineTask(r.Context(), link, "", req.TargetCID)
		if err != nil {
			failed = append(failed, err.Error())
			continue
		}
		results = append(results, rec)
	}
	if len(results) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: strings.Join(failed, "; ")})
		return
	}
	msg := "已提交 115 离线任务"
	if len(failed) > 0 {
		msg = "部分离线任务提交成功（" + strconv.Itoa(len(results)) + "/" + strconv.Itoa(len(links)) + "）"
	}
	var data any = results
	if len(results) == 1 && len(links) == 1 {
		data = results[0]
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: msg, Data: data})
}

func (s *Server) handleCloudShareTree(w http.ResponseWriter, r *http.Request) {
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	var req struct {
		URL         string `json:"url"`
		ShareURL    string `json:"share_url"`
		ShareCode   string `json:"share_code"`
		ReceiveCode string `json:"receive_code"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "分享链接参数无效")
		return
	}
	sc, rc := strings.TrimSpace(req.ShareCode), strings.TrimSpace(req.ReceiveCode)
	rawURL := strings.TrimSpace(req.ShareURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(req.URL)
	}
	if rawURL != "" {
		if parsed, err := cloud115.ParseShareLink(rawURL); err == nil {
			sc = parsed.ShareCode
			if rc == "" {
				rc = parsed.ReceiveCode
			}
		}
	}
	if sc == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未能解析 115 分享码，请检查分享链接"})
		return
	}
	nodes, err := s.deps.Cloud115.SnapShareTree(r.Context(), sc, rc, 4)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "nodes": nodes, "data": nodes})
}

func (s *Server) handleCloudShareTransfer(w http.ResponseWriter, r *http.Request) {
	if s.deps.Cloud115 == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
		return
	}
	var req struct {
		URL         string   `json:"url"`
		ShareURL    string   `json:"share_url"`
		ShareCode   string   `json:"share_code"`
		ReceiveCode string   `json:"receive_code"`
		FileIDs     []string `json:"file_ids"`
		TargetCID   string   `json:"target_cid"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "分享转存参数无效")
		return
	}
	sc, rc := strings.TrimSpace(req.ShareCode), strings.TrimSpace(req.ReceiveCode)
	rawURL := strings.TrimSpace(req.ShareURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(req.URL)
	}
	if sc == "" && rawURL != "" {
		if parsed, err := cloud115.ParseShareLink(rawURL); err == nil {
			sc = parsed.ShareCode
			if rc == "" {
				rc = parsed.ReceiveCode
			}
		}
	}
	if sc == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少有效分享码或分享链接"})
		return
	}
	if err := s.deps.Cloud115.ReceiveShareFiles(r.Context(), sc, rc, req.FileIDs, req.TargetCID); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "分享文件转存成功"})
}

func (s *Server) handleCloudShareMount(w http.ResponseWriter, r *http.Request) {
	if s.deps.ShareMounter == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "ShareMount 引擎未初始化"})
		return
	}
	var req struct {
		URL         string                `json:"url"`
		ShareURL    string                `json:"share_url"`
		ShareCode   string                `json:"share_code"`
		ReceiveCode string                `json:"receive_code"`
		FileIDs     []string              `json:"file_ids"`
		StorageSlug string                `json:"storage_slug"`
		MountPrefix string                `json:"mount_prefix"`
		Files       []strm.ShareMountFile `json:"files"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "分享直挂参数无效")
		return
	}
	if req.StorageSlug == "" {
		req.StorageSlug = "u115"
	}
	files := req.Files
	// 兼容前端传入 share_url + file_ids 直接挂载分享树节点
	if len(files) == 0 && s.deps.Cloud115 != nil {
		sc, rc := strings.TrimSpace(req.ShareCode), strings.TrimSpace(req.ReceiveCode)
		rawURL := strings.TrimSpace(req.ShareURL)
		if rawURL == "" {
			rawURL = strings.TrimSpace(req.URL)
		}
		if sc == "" && rawURL != "" {
			if parsed, err := cloud115.ParseShareLink(rawURL); err == nil {
				sc = parsed.ShareCode
				if rc == "" {
					rc = parsed.ReceiveCode
				}
			}
		}
		if sc != "" {
			if nodes, err := s.deps.Cloud115.SnapShareTree(r.Context(), sc, rc, 4); err == nil {
				wanted := make(map[string]bool, len(req.FileIDs))
				for _, fid := range req.FileIDs {
					wanted[strings.TrimSpace(fid)] = true
				}
				var walk func(list []cloud115.ShareNode)
				walk = func(list []cloud115.ShareNode) {
					for _, n := range list {
						if n.IsDir {
							walk(n.Children)
							continue
						}
						if len(wanted) > 0 && !wanted[n.FileID] {
							continue
						}
						rel := strings.TrimLeft(n.Path, "/")
						if rel == "" {
							rel = n.Name
						}
						files = append(files, strm.ShareMountFile{
							RemoteFileID:     n.FileID,
							RelPath:          rel,
							FileSize:         n.Size,
							ShareCode:        sc,
							ShareReceiveCode: rc,
						})
					}
				}
				walk(nodes)
			}
		}
	}
	if len(files) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到可挂载的视频文件"})
		return
	}
	res, err := s.deps.ShareMounter.MountFiles(r.Context(), req.MountPrefix, req.StorageSlug, files)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "分享直挂 STRM 已生成", Data: res})
}

func (s *Server) handleCloudStrmRecords(w http.ResponseWriter, r *http.Request) {
	keyword := strings.TrimSpace(r.URL.Query().Get("keyword"))
	if keyword == "" {
		keyword = strings.TrimSpace(r.URL.Query().Get("q"))
	}
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	limit := parseIntQuery(r, "limit", 100)
	offset := parseIntQuery(r, "offset", 0)
	list, err := s.deps.DB.ListStrmRecords(r.Context(), keyword, limit, offset)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询 STRM 索引失败")
		return
	}
	relPaths := make([]string, 0, len(list))
	for _, rec := range list {
		if rec.MediaRelPath != "" {
			relPaths = append(relPaths, rec.MediaRelPath)
		}
	}
	miStatusMap, _ := s.deps.DB.ListStrmMediaInfoStatusMap(r.Context(), relPaths)

	type strmRecordView struct {
		domain.StrmRecord
		MediaInfoStatus string `json:"mediainfo_status"`
	}
	items := make([]strmRecordView, 0, len(list))
	for _, rec := range list {
		miStatus := miStatusMap[rec.MediaRelPath]
		if miStatus == "" {
			miStatus = "pending"
		}
		switch statusFilter {
		case "ready":
			if miStatus != "ready" {
				continue
			}
		case "pending":
			if miStatus == "ready" {
				continue
			}
		case "failed":
			if rec.PlayFailCount <= 0 && miStatus != "failed" {
				continue
			}
		}
		items = append(items, strmRecordView{
			StrmRecord:      rec,
			MediaInfoStatus: miStatus,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "items": items, "data": items})
}

func (s *Server) handleCloudStrmAudit(w http.ResponseWriter, r *http.Request) {
	stats, err := s.deps.DB.SummarizeStrmPartitions(r.Context(), strm.DefaultLibraryPartitions)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "统计 STRM 审计状态失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "libraries": stats, "data": stats})
}

func (s *Server) handleCloudStrmAuditRun(w http.ResponseWriter, r *http.Request) {
	if s.deps.StrmAuditor == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "STRM 审计器未初始化"})
		return
	}
	var req struct {
		CleanOrphans bool `json:"clean_orphans"`
	}
	_ = decodeJSONBody(r, &req)
	report, err := s.deps.StrmAuditor.Run(r.Context(), !req.CleanOrphans)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: report})
}

func (s *Server) handleCloudLifeEventSync(w http.ResponseWriter, r *http.Request) {
	if s.deps.TreeSync == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 目录树同步器未初始化"})
		return
	}
	res, err := s.deps.TreeSync.SyncIncremental(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "115 目录增量同步完成", Data: res})
}

func (s *Server) handleListEmbyDeleteConfirms(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	list, err := s.deps.DB.ListEmbyDeleteConfirms(r.Context(), status)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询 Emby 删片确认队列失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "items": list, "data": list})
}

func (s *Server) handleActionEmbyDeleteConfirm(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "确认单 ID 无效")
		return
	}
	action := strings.ToLower(strings.TrimSpace(r.PathValue("action")))
	if s.deps.WebhookProc == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "删片确认处理器未初始化"})
		return
	}
	switch action {
	case "approve", "strm", "confirm_strm":
		rec, err := s.deps.WebhookProc.ApproveDelete(r.Context(), id, false)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已仅删除本地 STRM", Data: rec})
	case "both", "confirm_both", "approve_cloud":
		rec, err := s.deps.WebhookProc.ApproveDelete(r.Context(), id, true)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已删除 STRM 及云端文件", Data: rec})
	case "reject", "ignore":
		rec, err := s.deps.WebhookProc.RejectDelete(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已拒绝该删片请求", Data: rec})
	default:
		writeDetailError(w, http.StatusBadRequest, "不支持的删片操作: "+action)
	}
}

// ==================== /api/v1/mediaproxy/* (Neo-Warp，零 Plex 反代) ====================

type mediaProxyMetricsResponse struct {
	mediaproxy.MetricsSnapshot
	Enabled             bool    `json:"enabled"`
	ListenAddr          string  `json:"listen_addr,omitempty"`
	ListenPort          int     `json:"listen_port"`
	ServerType          string  `json:"server_type,omitempty"`
	UpstreamURL         string  `json:"upstream_url,omitempty"`
	RedirectHitRate     float64 `json:"redirect_hit_rate"`
	PreheatHitRate      float64 `json:"preheat_hit_rate"`
	RequestsToday       int64   `json:"requests_today"`
	AvgLatencyMs        float64 `json:"avg_latency_ms"`
	FFprobeBlockedToday int64   `json:"ffprobe_blocked_today"`
	MediaInfoCached     int64   `json:"mediainfo_cached"`
	MediaInfoPending    int64   `json:"mediainfo_pending"`
}

func safeFiniteFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func parsePortFromListenAddr(addr string) int {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return 0
	}
	if _, portStr, err := net.SplitHostPort(addr); err == nil {
		if p, err := strconv.Atoi(portStr); err == nil && p > 0 {
			return p
		}
	}
	if idx := strings.LastIndex(addr, ":"); idx >= 0 && idx+1 < len(addr) {
		if p, err := strconv.Atoi(addr[idx+1:]); err == nil && p > 0 {
			return p
		}
	}
	return 0
}

func (s *Server) handleMediaProxyMetrics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var snap mediaproxy.MetricsSnapshot
	var enabled bool
	var listenAddr, serverType, upstreamURL string

	if s.deps.MediaProxyCtrl != nil {
		snap = s.deps.MediaProxyCtrl.Metrics()
		st := s.deps.MediaProxyCtrl.Status()
		if b, ok := st["running"].(bool); ok {
			enabled = b
		}
		listenAddr, _ = st["listen_addr"].(string)
		serverType, _ = st["server_type"].(string)
		upstreamURL, _ = st["upstream_url"].(string)
	} else if s.deps.MediaProxy != nil {
		snap = s.deps.MediaProxy.Metrics()
		enabled = true
	}

	// 若尚未运行，补充回显数据库中已保存的配置监听地址与上游（不覆盖 running=false 状态）
	if listenAddr == "" && s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(ctx, "NeoWarpConfig"); ok && raw != nil {
			if m, ok := raw.(map[string]any); ok {
				if addr, ok := m["listen_addr"].(string); ok && listenAddr == "" {
					listenAddr = strings.TrimSpace(addr)
				}
				if up, ok := m["upstream_url"].(string); ok && upstreamURL == "" {
					upstreamURL = strings.TrimSpace(up)
				}
				if stp, ok := m["server_type"].(string); ok && serverType == "" {
					serverType = strings.TrimSpace(stp)
				}
			}
		}
	}

	var miCached, miPending int64
	if s.deps.DB != nil {
		miCached, miPending, _ = s.deps.DB.CountStrmMediaInfoStats(ctx)
	}

	redirectHitRate := safeFiniteFloat(snap.CacheHitRate)
	if redirectHitRate < 0 {
		redirectHitRate = 0
	} else if redirectHitRate > 1 {
		redirectHitRate = 1
	}

	var preheatHitRate float64
	prewarmTotal := snap.PrewarmDetailCount + snap.PrewarmProgressCount
	if totalCache := snap.CacheHits + snap.CacheMisses; totalCache > 0 && prewarmTotal > 0 {
		preheatHitRate = safeFiniteFloat(float64(snap.CacheHits) / float64(totalCache))
	} else if prewarmTotal > 0 && snap.Redirect302Total > 0 {
		ratio := float64(prewarmTotal) / float64(snap.Redirect302Total+prewarmTotal)
		preheatHitRate = safeFiniteFloat(ratio)
	}

	avgLatencyMs := safeFiniteFloat(snap.AvgRedirectLatencyUs / 1000.0)
	if avgLatencyMs < 0 {
		avgLatencyMs = 0
	}

	resp := mediaProxyMetricsResponse{
		MetricsSnapshot:     snap,
		Enabled:             enabled,
		ListenAddr:          listenAddr,
		ListenPort:          parsePortFromListenAddr(listenAddr),
		ServerType:          serverType,
		UpstreamURL:         upstreamURL,
		RedirectHitRate:     redirectHitRate,
		PreheatHitRate:      preheatHitRate,
		RequestsToday:       snap.Redirect302Total,
		AvgLatencyMs:        avgLatencyMs,
		FFprobeBlockedToday: snap.FFprobeBlocked,
		MediaInfoCached:     miCached,
		MediaInfoPending:    miPending,
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleMediaProxyStatus(w http.ResponseWriter, _ *http.Request) {
	if s.deps.MediaProxyCtrl != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: s.deps.MediaProxyCtrl.Status()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{"running": s.deps.MediaProxy != nil}})
}

func (s *Server) handleGetMediaProxyConfig(w http.ResponseWriter, r *http.Request) {
	raw, _, _ := s.deps.DB.GetConfig(r.Context(), "NeoWarpConfig")
	if raw != nil && !isRevealParam(r.URL.Query().Get("reveal")) {
		raw = config.MaskStructuredValue("NeoWarpConfig", raw)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: raw})
}

// DefaultMediaProxyConfig 返回 Neo-Warp 302 反代默认配置（未显式传布尔字段时默认开启秒开与预热核心开关）。
func DefaultMediaProxyConfig() mediaproxy.Config {
	return mediaproxy.Config{
		ServerType:              "emby",
		DefaultStorage:          "u115",
		BlockFFprobeOnHit:       true,
		DisableTranscodeForStrm: true,
		PrewarmOnDetail:         true,
		PrewarmOnProgress:       true,
		ModifyBaseHtmlPlayer:    true,
	}
}

func (s *Server) loadBaseMediaProxyConfig(r *http.Request) mediaproxy.Config {
	cfg := DefaultMediaProxyConfig()
	if s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(r.Context(), "NeoWarpConfig"); ok && raw != nil {
			if b, err := json.Marshal(raw); err == nil {
				_ = json.Unmarshal(b, &cfg)
			}
		}
	}
	return cfg
}

func (s *Server) handleSaveMediaProxyConfig(w http.ResponseWriter, r *http.Request) {
	// 以现有落库配置 + 当前实时运行态为底，避免仅保存参数时意外篡改主开关启停态
	cfg := s.loadBaseMediaProxyConfig(r)
	wasRunning := false
	if s.deps.MediaProxyCtrl != nil {
		if st := s.deps.MediaProxyCtrl.Status(); st != nil {
			wasRunning, _ = st["running"].(bool)
		}
		cfg.Enabled = wasRunning
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if len(strings.TrimSpace(string(bodyBytes))) > 0 {
		if err := json.Unmarshal(bodyBytes, &cfg); err != nil {
			writeDetailError(w, http.StatusBadRequest, "Neo-Warp 配置格式无效")
			return
		}
		var rawFields map[string]any
		if json.Unmarshal(bodyBytes, &rawFields) == nil {
			if _, hasEnabled := rawFields["enabled"]; !hasEnabled && s.deps.MediaProxyCtrl != nil {
				cfg.Enabled = wasRunning
			}
		}
	}
	// 硬红线：严禁配置 Plex 反代
	if strings.EqualFold(strings.TrimSpace(cfg.ServerType), "plex") {
		writeDetailError(w, http.StatusBadRequest, mediaproxy.ErrPlexProxyForbidden.Error())
		return
	}
	if err := s.deps.DB.SetConfig(r.Context(), "NeoWarpConfig", cfg); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存 Neo-Warp 配置失败")
		return
	}
	// 若反代正在运行且保存后仍为启用态，自动以新参数热重载
	if s.deps.MediaProxyCtrl != nil && wasRunning && cfg.Enabled {
		if err := s.deps.MediaProxyCtrl.Start(r.Context(), cfg); err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "配置已保存，但热重载失败：" + err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "Neo-Warp 配置已保存"})
}

func (s *Server) handleStartMediaProxy(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaProxyCtrl == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "Neo-Warp 控制器未初始化"})
		return
	}
	// 先以默认秒开开关为底叠加 DB 已存 NeoWarpConfig，再叠加本次请求体 JSON
	cfg := s.loadBaseMediaProxyConfig(r)
	if r.Body != nil {
		bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
		if len(strings.TrimSpace(string(bodyBytes))) > 0 {
			if err := json.Unmarshal(bodyBytes, &cfg); err != nil {
				writeDetailError(w, http.StatusBadRequest, "Neo-Warp 启动参数格式无效")
				return
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(cfg.ServerType), "plex") {
		writeDetailError(w, http.StatusBadRequest, mediaproxy.ErrPlexProxyForbidden.Error())
		return
	}
	cfg.Enabled = true
	if err := s.deps.MediaProxyCtrl.Start(r.Context(), cfg); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	// 启动成功后持久化 enabled=true，与主开关状态保持单一真源
	if s.deps.DB != nil {
		_ = s.deps.DB.SetConfig(r.Context(), "NeoWarpConfig", cfg)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "Neo-Warp 302 反代已启动"})
}

func (s *Server) handleStopMediaProxy(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaProxyCtrl == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "Neo-Warp 控制器未初始化"})
		return
	}
	if err := s.deps.MediaProxyCtrl.Stop(r.Context()); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	// 停止成功后持久化 enabled=false，避免容器重启后与主开关状态冲突
	if s.deps.DB != nil {
		cfg := s.loadBaseMediaProxyConfig(r)
		cfg.Enabled = false
		_ = s.deps.DB.SetConfig(r.Context(), "NeoWarpConfig", cfg)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "Neo-Warp 302 反代已停止"})
}

// ==================== /api/v1/message/* & /api/v1/notification/* ====================

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	page := parseIntQuery(r, "page", 1)
	count := parseIntQuery(r, "count", 30)
	list, err := s.deps.DB.ListMessages(r.Context(), page, count)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询消息记录失败")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

type notificationHistoryItem struct {
	ID      int64  `json:"id"`
	Channel string `json:"channel,omitempty"`
	Source  string `json:"source,omitempty"`
	MType   string `json:"mtype,omitempty"`
	Title   string `json:"title,omitempty"`
	Text    string `json:"text,omitempty"`
	Image   string `json:"image,omitempty"`
	Link    string `json:"link,omitempty"`
	UserID  string `json:"userid,omitempty"`
	RegTime string `json:"reg_time,omitempty"`
	Date    string `json:"date,omitempty"`
	Action  int    `json:"action"`
	Note    any    `json:"note,omitempty"`
}

func (s *Server) loadNotificationClearBefore(r *http.Request) map[string]int64 {
	out := map[string]int64{"all": 0, "system": 0, "media": 0}
	if s.deps.DB == nil {
		return out
	}
	raw, ok, err := s.deps.DB.GetConfig(r.Context(), "NotificationClearBefore")
	if err != nil || !ok || raw == nil {
		return out
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return out
	}
	for _, k := range []string{"all", "system", "media"} {
		switch v := m[k].(type) {
		case float64:
			out[k] = int64(v)
		case int64:
			out[k] = v
		case int:
			out[k] = int64(v)
		}
	}
	return out
}

func parseMessageTimeMs(regTime string) int64 {
	s := strings.TrimSpace(regTime)
	if s == "" {
		return 0
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		time.RFC3339,
		"2006-01-02T15:04:05",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

// handleGetNotificationMessages 对齐旧版 GET /api/v1/message/notification（供顶栏通知铃铛全站轮询）。
func (s *Server) handleGetNotificationMessages(w http.ResponseWriter, r *http.Request) {
	page := parseIntQuery(r, "page", 1)
	count := parseIntQuery(r, "count", 20)
	if page < 1 {
		page = 1
	}
	if count <= 0 || count > 200 {
		count = 20
	}
	p, _ := PrincipalFromContext(r.Context())
	isAdmin := p != nil && p.User != nil && p.User.IsSuperuser

	rows, err := s.deps.DB.ListMessages(r.Context(), page, count)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询通知消息失败")
		return
	}
	clearBefore := s.loadNotificationClearBefore(r)
	allCutoff := clearBefore["all"]
	sysCutoff := clearBefore["system"]
	mediaCutoff := clearBefore["media"]

	out := make([]notificationHistoryItem, 0, len(rows))
	for _, row := range rows {
		// 非管理员仅可见与自身关联或未限定用户的通知
		if !isAdmin && p != nil && p.User != nil && row.UserID != "" && row.UserID != p.User.Name && row.UserID != strconv.FormatInt(p.User.ID, 10) {
			continue
		}
		ts := parseMessageTimeMs(row.RegTime)
		if ts > 0 {
			if allCutoff > 0 && ts <= allCutoff {
				continue
			}
			isSystem := row.MType == "" || strings.Contains(row.MType, "系统") || strings.Contains(row.MType, "站点") || strings.Contains(row.MType, "插件")
			if isSystem && sysCutoff > 0 && ts <= sysCutoff {
				continue
			}
			if !isSystem && mediaCutoff > 0 && ts <= mediaCutoff {
				continue
			}
		}
		out = append(out, notificationHistoryItem{
			ID:      row.ID,
			Channel: row.Channel,
			Source:  row.Source,
			MType:   row.MType,
			Title:   row.Title,
			Text:    row.Text,
			Image:   row.Image,
			Link:    row.Link,
			UserID:  row.UserID,
			RegTime: row.RegTime,
			Date:    row.RegTime,
			Action:  row.Action,
			Note:    row.Note,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleClearNotificationMessages 对齐旧版 DELETE /api/v1/message/notification（记录清理水位线）。
func (s *Server) handleClearNotificationMessages(w http.ResponseWriter, r *http.Request) {
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "system" && scope != "media" {
		writeDetailError(w, http.StatusBadRequest, "无效的通知清理范围，仅支持 all/system/media")
		return
	}
	val := s.loadNotificationClearBefore(r)
	val[scope] = time.Now().UnixMilli()
	if err := s.deps.DB.SetConfig(r.Context(), "NotificationClearBefore", val); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "记录通知清理水位线失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    map[string]any{"clear_before": val},
	})
}

func (s *Server) handlePostWebMessage(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFromContext(r.Context())
	var req struct {
		Text string `json:"text"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "消息格式无效")
		return
	}
	uname := ""
	if p != nil && p.User != nil {
		uname = p.User.Name
	}
	_ = s.deps.DB.InsertMessage(r.Context(), &db.MessageRow{
		Channel: "web", Source: uname, MType: "交互", Text: req.Text, UserID: uname, Action: 0,
	})
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(r.Context(), domain.EventNoticeMessage, map[string]any{"channel": "web", "user": uname, "text": req.Text})
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleListNotificationTemplates(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: s.deps.TemplateSandbox.ListBuiltins()})
}

func (s *Server) handlePreviewNotificationTemplate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TitleTemplate string         `json:"title_template"`
		TextTemplate  string         `json:"text_template"`
		Variables     map[string]any `json:"variables,omitempty"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "模板预览参数无效")
		return
	}
	vars := req.Variables
	if len(vars) == 0 {
		vars = notify.DefaultPreviewSampleVars()
	}
	preview, err := s.deps.TemplateSandbox.Preview(req.TitleTemplate, req.TextTemplate, vars)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: preview})
}

// ==================== /api/v1/webhook (Emby 删片确认 + TG Webhook) ====================

func extractWebhookTokens(r *http.Request) []string {
	var out []string
	for _, raw := range []string{
		r.URL.Query().Get("token"),
		r.URL.Query().Get("apikey"),
		r.Header.Get("X-API-Key"),
		extractBearerToken(r),
	} {
		if tok := strings.TrimSpace(raw); tok != "" {
			out = append(out, tok)
		}
	}
	return out
}

func (s *Server) configuredAPIToken(ctx context.Context) string {
	if s.deps.Config != nil && s.deps.Config.Bootstrap != nil {
		if tok := strings.TrimSpace(s.deps.Config.Bootstrap.APIToken); tok != "" {
			return tok
		}
	}
	if s.deps.DB != nil {
		if raw, ok, err := s.deps.DB.GetConfig(ctx, config.EnvConfigKeyPrefix+"API_TOKEN"); err == nil && ok {
			if tok, ok2 := raw.(string); ok2 && strings.TrimSpace(tok) != "" {
				return strings.TrimSpace(tok)
			}
		}
	}
	return ""
}

func (s *Server) verifyWebhookAPIToken(ctx context.Context, tok string) bool {
	trimmed := strings.TrimSpace(tok)
	if trimmed == "" || strings.HasPrefix(trimmed, "mpm_") {
		return false
	}
	if s.deps.Auth != nil {
		return s.deps.Auth.VerifyAPIToken(trimmed)
	}
	expected := s.configuredAPIToken(ctx)
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(trimmed), []byte(expected)) == 1
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tokens := extractWebhookTokens(r)
	hasAPIToken := s.configuredAPIToken(ctx) != "" || (s.deps.Config == nil && s.deps.Auth != nil)
	if len(tokens) > 0 {
		for _, tok := range tokens {
			if !s.verifyWebhookAPIToken(ctx, tok) {
				writeDetailError(w, http.StatusUnauthorized, "Webhook token 校验不通过")
				return
			}
		}
	} else if hasAPIToken {
		writeDetailError(w, http.StatusUnauthorized, "Webhook 缺少有效鉴权 token")
		return
	}
	ev, err := mediaserver.ParseHTTPWebhook(r)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	var confirm *mediaserver.DeleteConfirmRecord
	if s.deps.WebhookProc != nil {
		confirm, _ = s.deps.WebhookProc.HandleWebhook(ctx, ev)
		// 仅在 WebhookProc 未注入 Publisher 时由路由兜底发布一次，杜绝 EventWebhookReceived 双重广播
		if s.deps.WebhookProc.Publisher == nil && s.deps.Bus != nil && ev != nil {
			s.deps.Bus.Publish(ctx, domain.EventWebhookReceived, ev)
		}
	} else if s.deps.Bus != nil && ev != nil {
		s.deps.Bus.Publish(ctx, domain.EventWebhookReceived, ev)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: confirm})
}

func (s *Server) handleTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tgCli := s.telegramClient()
	secretHeader := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
	if tgCli != nil && tgCli.HasWebhookSecret() {
		if !tgCli.VerifyWebhookSecret(secretHeader) {
			writeDetailError(w, http.StatusUnauthorized, "Telegram Webhook Secret 校验不通过")
			return
		}
	} else {
		if s.configuredAPIToken(ctx) == "" && !(s.deps.Config == nil && s.deps.Auth != nil) {
			writeDetailError(w, http.StatusUnauthorized, "Telegram Webhook 未配置鉴权密钥")
			return
		}
		tokens := extractWebhookTokens(r)
		if len(tokens) == 0 {
			writeDetailError(w, http.StatusUnauthorized, "Telegram Webhook 缺少有效鉴权 token")
			return
		}
		for _, tok := range tokens {
			if !s.verifyWebhookAPIToken(ctx, tok) {
				writeDetailError(w, http.StatusUnauthorized, "Telegram Webhook token 校验不通过")
				return
			}
		}
	}

	if tgCli == nil || s.deps.TelegramHandler == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, "读取 Telegram Webhook 请求体失败")
		return
	}
	if err := tgCli.HandleVerifiedWebhookUpdate(ctx, body, *s.deps.TelegramHandler); err != nil {
		writeDetailError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

type cloud115AvatarCacheEntry struct {
	url         string
	contentType string
	data        []byte
	fetchedAt   time.Time
}

var (
	cloud115AvatarCacheMu sync.RWMutex
	cloud115AvatarCache   cloud115AvatarCacheEntry
)

// handleCloud115Avatar 代理并缓存当前 115 账号头像，自动回退公共 DNS 绕过局域网失效 CDN 节点。
func (s *Server) handleCloud115Avatar(w http.ResponseWriter, r *http.Request) {
	if s.deps.Cloud115 == nil || !s.deps.Cloud115.HasOpenAPIChannel() {
		http.NotFound(w, r)
		return
	}
	uCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	info, err := s.deps.Cloud115.AccountInfo(uCtx)
	cancel()
	if err != nil || info == nil || strings.TrimSpace(info.Avatar) == "" {
		http.NotFound(w, r)
		return
	}
	rawURL := strings.TrimSpace(info.Avatar)

	cloud115AvatarCacheMu.RLock()
	cached := cloud115AvatarCache
	cloud115AvatarCacheMu.RUnlock()
	if cached.url == rawURL && len(cached.data) > 0 && time.Since(cached.fetchedAt) < 6*time.Hour {
		w.Header().Set("Content-Type", cached.contentType)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(cached.data)
		return
	}

	data, ct, fetchErr := s.fetchCloud115AvatarBytes(r.Context(), rawURL)
	if fetchErr != nil || len(data) == 0 {
		http.Error(w, "avatar unavailable", http.StatusBadGateway)
		return
	}

	cloud115AvatarCacheMu.Lock()
	cloud115AvatarCache = cloud115AvatarCacheEntry{
		url:         rawURL,
		contentType: ct,
		data:        data,
		fetchedAt:   time.Now(),
	}
	cloud115AvatarCacheMu.Unlock()

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(data)
}

func (s *Server) fetchCloud115AvatarBytes(ctx context.Context, rawURL string) ([]byte, string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, "", http.ErrNotSupported
	}
	host := strings.ToLower(parsed.Hostname())
	if !strings.HasSuffix(host, ".115.com") && host != "115.com" && !strings.HasSuffix(host, ".115cdn.net") {
		return nil, "", http.ErrNotSupported
	}

	tryFetch := func(tr *http.Transport, timeout time.Duration) ([]byte, string, error) {
		defer tr.CloseIdleConnections()
		cli := &http.Client{Transport: tr, Timeout: timeout}
		req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if rErr != nil {
			return nil, "", rErr
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")
		req.Header.Set("Referer", "https://115.com/")
		resp, doErr := cli.Do(req)
		if doErr != nil {
			return nil, "", doErr
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, "", http.ErrBodyNotAllowed
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		if readErr != nil || len(body) == 0 {
			return nil, "", readErr
		}
		ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
		if ct == "" || !strings.HasPrefix(strings.ToLower(ct), "image/") {
			ct = http.DetectContentType(body)
		}
		return body, ct, nil
	}

	// 1. 优先尝试系统默认网络（2.5s 快速失败，避免撞死黑洞 CDN IP 拖慢首屏）
	if data, ct, err := tryFetch(&http.Transport{
		DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	}, 3*time.Second); err == nil {
		return data, ct, nil
	}

	// 2. 回退国内公共 DNS（阿里 223.5.5.5 / 腾讯 119.29.29.29）做标准 TLS 证书校验直连，绕开软路由失效 CDN 解析
	for _, dnsAddr := range []string{"223.5.5.5:53", "119.29.29.29:53"} {
		resolver := &net.Resolver{
			PreferGo: true,
			Dial: func(dCtx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(dCtx, "udp", dnsAddr)
			},
		}
		dialer := &net.Dialer{Timeout: 2500 * time.Millisecond, Resolver: resolver}
		tr := &http.Transport{DialContext: dialer.DialContext}
		if data, ct, err := tryFetch(tr, 4*time.Second); err == nil {
			return data, ct, nil
		}
	}

	// 3. 最后兜底尝试已配置的全局代理（若存在）
	if s.deps.Config != nil {
		if rawProxy, ok := s.deps.Config.GetRuntimeEnv(ctx, "PROXY_HOST"); ok && rawProxy != nil {
			if proxyStr, ok := rawProxy.(string); ok && strings.TrimSpace(proxyStr) != "" {
				if pURL, pErr := url.Parse(strings.TrimSpace(proxyStr)); pErr == nil {
					tr := &http.Transport{
						Proxy:       http.ProxyURL(pURL),
						DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
					}
					if data, ct, err := tryFetch(tr, 5*time.Second); err == nil {
						return data, ct, nil
					}
				}
			}
		}
	}
	return nil, "", context.DeadlineExceeded
}
