package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
)

// SyncDeleteConfigKey 为同步删除配置持久化键名（兼容旧 EmbyDeleteConfirmEnabled）。
const SyncDeleteConfigKey = "SyncDeleteConfig"

// SyncDeleteRuntimeConfig 描述同步删除运行期配置与计算后的回调地址。
type SyncDeleteRuntimeConfig struct {
	Enabled                 bool   `json:"enabled"`
	Mode                    string `json:"mode"` // confirm | auto_strm | auto_both
	NotifyTelegram          bool   `json:"notify_telegram"`
	SkipVirtual             bool   `json:"skip_virtual"`
	EmbyPathPrefix          string `json:"emby_path_prefix"`
	WebhookBaseURL          string `json:"webhook_base_url"`
	EffectiveWebhookBaseURL string `json:"effective_webhook_base_url"`
	LocalStrmRoot           string `json:"local_strm_root"`
}

// ToPolicy 转换为 mediaserver.WebhookProcessor 使用的策略结构。
func (c SyncDeleteRuntimeConfig) ToPolicy() mediaserver.SyncDeletePolicy {
	return mediaserver.SyncDeletePolicy{
		Enabled:        c.Enabled,
		Mode:           mediaserver.NormalizeSyncDeleteMode(c.Mode),
		NotifyTelegram: c.NotifyTelegram,
		SkipVirtual:    c.SkipVirtual,
		EmbyPathPrefix: c.EmbyPathPrefix,
		LocalStrmRoot:  c.LocalStrmRoot,
	}
}

func deriveWebhookBaseFromRedirect(redirectBase string) string {
	u := strings.TrimRight(strings.TrimSpace(redirectBase), "/")
	if u == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(u), "/redirect") {
		u = strings.TrimRight(u[:len(u)-len("/redirect")], "/")
	}
	return u
}

// LoadSyncDeleteRuntimeConfig 读取并合并同步删除策略配置，兼容旧 EmbyDeleteConfirmEnabled 开关。
func LoadSyncDeleteRuntimeConfig(ctx context.Context, database *db.DB, defaultStrmRoot, defaultRedirectBaseURL string) SyncDeleteRuntimeConfig {
	strmRt := LoadStrmRuntimeConfig(ctx, database, defaultStrmRoot, defaultRedirectBaseURL)
	cfg := SyncDeleteRuntimeConfig{
		Enabled:                 true,
		Mode:                    mediaserver.SyncDeleteModeConfirm,
		NotifyTelegram:          true,
		SkipVirtual:             true,
		LocalStrmRoot:           strmRt.StrmOutputDir,
		EffectiveWebhookBaseURL: deriveWebhookBaseFromRedirect(strmRt.EffectiveRedirectURL),
	}
	if database == nil {
		return cfg
	}

	// 1. 兼容读取旧总开关 EmbyDeleteConfirmEnabled
	if v, ok, _ := database.GetConfig(ctx, "EmbyDeleteConfirmEnabled"); ok {
		if b, isBool := v.(bool); isBool {
			cfg.Enabled = b
		}
	}

	// 2. 读取新 SyncDeleteConfig（优先生效）
	if raw, ok, err := database.GetConfig(ctx, SyncDeleteConfigKey); err == nil && ok && raw != nil {
		var m map[string]any
		switch v := raw.(type) {
		case map[string]any:
			m = v
		default:
			if b, merr := json.Marshal(v); merr == nil {
				_ = json.Unmarshal(b, &m)
			}
		}
		if m != nil {
			if b, ok := m["enabled"].(bool); ok {
				cfg.Enabled = b
			}
			if s, ok := m["mode"].(string); ok && strings.TrimSpace(s) != "" {
				cfg.Mode = mediaserver.NormalizeSyncDeleteMode(s)
			}
			if b, ok := m["notify_telegram"].(bool); ok {
				cfg.NotifyTelegram = b
			}
			if b, ok := m["skip_virtual"].(bool); ok {
				cfg.SkipVirtual = b
			}
			if s, ok := m["emby_path_prefix"].(string); ok {
				cfg.EmbyPathPrefix = strings.TrimRight(strings.TrimSpace(s), "/")
			}
			if s, ok := m["webhook_base_url"].(string); ok {
				cfg.WebhookBaseURL = strings.TrimRight(strings.TrimSpace(s), "/")
			}
		}
	}

	if cfg.WebhookBaseURL != "" {
		cfg.EffectiveWebhookBaseURL = cfg.WebhookBaseURL
	}
	if cfg.EffectiveWebhookBaseURL == "" {
		cfg.EffectiveWebhookBaseURL = deriveWebhookBaseFromRedirect(defaultRedirectBaseURL)
	}
	return cfg
}

func (s *Server) currentSyncDeleteConfig(r *http.Request) SyncDeleteRuntimeConfig {
	cfg := LoadSyncDeleteRuntimeConfig(r.Context(), s.deps.DB, s.deps.DefaultStrmRoot, s.deps.DefaultRedirectBaseURL)
	// 若未配置显式 webhook_base_url 且推导地址仍是本机 127.0.0.1，且请求来自局域网域名/IP，优先采用请求 Host 便于 Emby 容器可达
	if cfg.WebhookBaseURL == "" && r != nil && r.Host != "" {
		host := strings.TrimSpace(r.Host)
		isLoopbackHost := strings.HasPrefix(host, "127.0.0.1") || strings.HasPrefix(strings.ToLower(host), "localhost")
		if !isLoopbackHost && (cfg.EffectiveWebhookBaseURL == "" || strings.Contains(cfg.EffectiveWebhookBaseURL, "127.0.0.1") || strings.Contains(cfg.EffectiveWebhookBaseURL, "localhost")) {
			scheme := "http"
			if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
				scheme = "https"
			}
			cfg.EffectiveWebhookBaseURL = scheme + "://" + host
		}
	}
	return cfg
}

func (s *Server) handleGetSyncDeleteConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.currentSyncDeleteConfig(r)
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: cfg})
}

func (s *Server) handleSaveSyncDeleteConfig(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil {
		writeDetailError(w, http.StatusInternalServerError, "数据库未初始化")
		return
	}
	var req struct {
		Enabled        *bool   `json:"enabled"`
		Mode           *string `json:"mode"`
		NotifyTelegram *bool   `json:"notify_telegram"`
		SkipVirtual    *bool   `json:"skip_virtual"`
		EmbyPathPrefix *string `json:"emby_path_prefix"`
		WebhookBaseURL *string `json:"webhook_base_url"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "同步删除配置参数无效")
		return
	}
	ctx := r.Context()
	cur := LoadSyncDeleteRuntimeConfig(ctx, s.deps.DB, s.deps.DefaultStrmRoot, s.deps.DefaultRedirectBaseURL)
	if req.Enabled != nil {
		cur.Enabled = *req.Enabled
	}
	if req.Mode != nil {
		cur.Mode = mediaserver.NormalizeSyncDeleteMode(*req.Mode)
	}
	if req.NotifyTelegram != nil {
		cur.NotifyTelegram = *req.NotifyTelegram
	}
	if req.SkipVirtual != nil {
		cur.SkipVirtual = *req.SkipVirtual
	}
	if req.EmbyPathPrefix != nil {
		cur.EmbyPathPrefix = strings.TrimRight(strings.TrimSpace(*req.EmbyPathPrefix), "/")
	}
	if req.WebhookBaseURL != nil {
		u := strings.TrimRight(strings.TrimSpace(*req.WebhookBaseURL), "/")
		if u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "回调地址必须以 http:// 或 https:// 开头"})
			return
		}
		cur.WebhookBaseURL = u
	}

	payload := map[string]any{
		"enabled":          cur.Enabled,
		"mode":             cur.Mode,
		"notify_telegram":  cur.NotifyTelegram,
		"skip_virtual":     cur.SkipVirtual,
		"emby_path_prefix": cur.EmbyPathPrefix,
		"webhook_base_url": cur.WebhookBaseURL,
	}
	if err := s.deps.DB.SetConfig(ctx, SyncDeleteConfigKey, payload); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "保存同步删除配置失败")
		return
	}
	// 同步写回旧开关保持兼容
	_ = s.deps.DB.SetConfig(ctx, "EmbyDeleteConfirmEnabled", cur.Enabled)

	updated := s.currentSyncDeleteConfig(r)
	if s.deps.WebhookProc != nil {
		s.deps.WebhookProc.SetSyncDeletePolicy(updated.ToPolicy())
	}
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(ctx, domain.EventConfigUpdated, map[string]any{"key": SyncDeleteConfigKey})
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "同步删除策略已保存并生效",
		Data:    updated,
	})
}

func (s *Server) listEmbyClients() []*mediaserver.EmbyJellyfinClient {
	if s.deps.MediaServer == nil {
		return nil
	}
	clients := s.deps.MediaServer.ListClients()
	out := make([]*mediaserver.EmbyJellyfinClient, 0, len(clients))
	for _, cli := range clients {
		ec, ok := cli.(*mediaserver.EmbyJellyfinClient)
		if !ok || ec == nil {
			continue
		}
		if strings.EqualFold(ec.Config().Type, mediaserver.ServerTypeEmby) {
			out = append(out, ec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Config().Name < out[j].Config().Name
	})
	return out
}

func (s *Server) currentWebhookAPIToken() string {
	if s.deps.Config != nil && strings.TrimSpace(s.deps.Config.Bootstrap.APIToken) != "" {
		return strings.TrimSpace(s.deps.Config.Bootstrap.APIToken)
	}
	return ""
}

func (s *Server) handleScripterXStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.currentSyncDeleteConfig(r)
	embyClients := s.listEmbyClients()
	servers := make([]mediaserver.ScripterXServerStatus, 0, len(embyClients))
	for _, ec := range embyClients {
		servers = append(servers, mediaserver.InspectScripterX(ctx, ec))
	}

	tokenForManual := "<API_TOKEN>"
	if r.URL.Query().Get("reveal") == "1" {
		if tok := s.currentWebhookAPIToken(); tok != "" {
			tokenForManual = tok
		}
	}
	defaultServerName := "emby"
	if len(embyClients) > 0 {
		defaultServerName = embyClients[0].Config().Name
	}
	msURL, seURL := mediaserver.BuildScripterXWebhookURLs(cfg.EffectiveWebhookBaseURL, tokenForManual, defaultServerName)

	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"servers":                    servers,
			"default_callback_base_url":  cfg.EffectiveWebhookBaseURL,
			"manual_movie_series_url":    msURL,
			"manual_season_episode_url":  seURL,
			"has_api_token":              s.currentWebhookAPIToken() != "",
		},
	})
}

func (s *Server) handleScripterXSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerName      string `json:"server_name"`
		CallbackBaseURL string `json:"callback_base_url"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "Scripter-X 一键配置参数无效")
		return
	}
	ctx := r.Context()
	cfg := s.currentSyncDeleteConfig(r)
	callbackBase := strings.TrimRight(strings.TrimSpace(req.CallbackBaseURL), "/")
	if callbackBase == "" {
		callbackBase = cfg.EffectiveWebhookBaseURL
	}
	if callbackBase == "" || (!strings.HasPrefix(callbackBase, "http://") && !strings.HasPrefix(callbackBase, "https://")) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "请填写有效的回调地址（以 http:// 或 https:// 开头）"})
		return
	}

	embyClients := s.listEmbyClients()
	if len(embyClients) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "尚未配置 Emby 媒体服务器，请先在「设置 → 系统 → 媒体服务器」添加 Emby"})
		return
	}
	targetName := strings.TrimSpace(req.ServerName)
	targets := make([]*mediaserver.EmbyJellyfinClient, 0, len(embyClients))
	for _, ec := range embyClients {
		if targetName == "" || ec.Config().Name == targetName {
			targets = append(targets, ec)
		}
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: fmt.Sprintf("未找到名称为 %q 的 Emby 实例", targetName)})
		return
	}

	apiToken := s.currentWebhookAPIToken()
	results := make([]mediaserver.ScripterXServerStatus, 0, len(targets))
	var errs []string
	for _, ec := range targets {
		st, err := mediaserver.SetupScripterX(ctx, ec, callbackBase, apiToken)
		results = append(results, st)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", ec.Config().Name, err))
		}
	}

	// 若用户填了自定义回调地址且至少成功 1 台，顺便持久化到 SyncDeleteConfig 方便下次沿用
	if len(errs) < len(targets) && strings.TrimSpace(req.CallbackBaseURL) != "" && s.deps.DB != nil {
		cur := LoadSyncDeleteRuntimeConfig(ctx, s.deps.DB, s.deps.DefaultStrmRoot, s.deps.DefaultRedirectBaseURL)
		cur.WebhookBaseURL = callbackBase
		_ = s.deps.DB.SetConfig(ctx, SyncDeleteConfigKey, map[string]any{
			"enabled":          cur.Enabled,
			"mode":             cur.Mode,
			"notify_telegram":  cur.NotifyTelegram,
			"skip_virtual":     cur.SkipVirtual,
			"emby_path_prefix": cur.EmbyPathPrefix,
			"webhook_base_url": cur.WebhookBaseURL,
		})
	}

	if len(errs) > 0 {
		writeJSON(w, http.StatusOK, APIResponse{
			Success: false,
			Message: strings.Join(errs, "；"),
			Data:    map[string]any{"servers": results},
		})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: fmt.Sprintf("已为 %d 台 Emby 完成 Scripter-X 一键配置（已保留原有其他脚本）", len(results)),
		Data:    map[string]any{"servers": results},
	})
}

func (s *Server) handleScripterXRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerName string `json:"server_name"`
	}
	_ = decodeJSONBody(r, &req)
	ctx := r.Context()
	embyClients := s.listEmbyClients()
	targetName := strings.TrimSpace(req.ServerName)
	targets := make([]*mediaserver.EmbyJellyfinClient, 0, len(embyClients))
	for _, ec := range embyClients {
		if targetName == "" || ec.Config().Name == targetName {
			targets = append(targets, ec)
		}
	}
	if len(targets) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到目标 Emby 服务器"})
		return
	}
	results := make([]mediaserver.ScripterXServerStatus, 0, len(targets))
	var errs []string
	for _, ec := range targets {
		st, err := mediaserver.RemoveScripterX(ctx, ec)
		results = append(results, st)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", ec.Config().Name, err))
		}
	}
	if len(errs) > 0 {
		writeJSON(w, http.StatusOK, APIResponse{
			Success: false,
			Message: strings.Join(errs, "；"),
			Data:    map[string]any{"servers": results},
		})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "已移除本系统写入的 Scripter-X 删片动作（其他脚本不受影响）",
		Data:    map[string]any{"servers": results},
	})
}
