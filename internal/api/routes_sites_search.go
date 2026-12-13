package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
)

func (s *Server) registerSiteAndSearchRoutes() {
	// /api/v1/site/*
	s.mux.HandleFunc("GET /api/v1/site", s.RequireAdmin(s.handleListSites))
	s.mux.HandleFunc("GET /api/v1/site/{$}", s.RequireAdmin(s.handleListSites))
	s.mux.HandleFunc("POST /api/v1/site", s.RequireInteractiveAdmin(s.handleCreateSite))
	s.mux.HandleFunc("POST /api/v1/site/{$}", s.RequireInteractiveAdmin(s.handleCreateSite))
	s.mux.HandleFunc("PUT /api/v1/site", s.RequireInteractiveAdmin(s.handleUpdateSite))
	s.mux.HandleFunc("PUT /api/v1/site/{$}", s.RequireInteractiveAdmin(s.handleUpdateSite))
	s.mux.HandleFunc("DELETE /api/v1/site/{id}", s.RequireInteractiveAdmin(s.handleDeleteSite))
	s.mux.HandleFunc("GET /api/v1/site/auth", s.RequireAdmin(s.handleGetSiteAuth))
	s.mux.HandleFunc("POST /api/v1/site/auth", s.RequireInteractiveAdmin(s.handlePostSiteAuth))
	s.mux.HandleFunc("POST /api/v1/site/auth/reverify", s.RequireInteractiveAdmin(s.handleReverifySiteAuth))
	s.mux.HandleFunc("GET /api/v1/site/test/{id}", s.RequireAdmin(s.handleTestSite))
	s.mux.HandleFunc("GET /api/v1/site/statistic", s.RequireAdmin(s.handleSiteStatistics))
	s.mux.HandleFunc("GET /api/v1/site/rss", s.RequireUser(s.handleListRssSites))
	s.mux.HandleFunc("GET /api/v1/site/userdata/latest", s.RequireAdmin(s.handleSiteUserDataLatest))
	s.mux.HandleFunc("POST /api/v1/site/userdata/refresh", s.RequireAdmin(s.handleSiteUserDataRefresh))
	s.mux.HandleFunc("POST /api/v1/site/cookiecloud", s.RequireInteractiveAdmin(s.handleSiteCookieCloudSync))
	s.mux.HandleFunc("POST /api/v1/site/{id}/cookiecloud-blacklist", s.RequireInteractiveAdmin(s.handleSiteCookieCloudBlacklist))
	s.mux.HandleFunc("POST /api/v1/site/circuit/reset", s.RequireInteractiveAdmin(s.handleSiteCircuitReset))
	s.mux.HandleFunc("GET /api/v1/site/domain/{domain}", s.RequireAdmin(s.handleGetSiteByDomain))

	// /api/v1/search/*
	s.mux.HandleFunc("GET /api/v1/search/last", s.RequireUser(s.handleSearchLast))
	s.mux.HandleFunc("GET /api/v1/search/title", s.RequireUser(s.handleSearchTitle))
	s.mux.HandleFunc("GET /api/v1/search/title/stream", s.RequireUser(s.handleSearchTitleStream))
	s.mux.HandleFunc("GET /api/v1/search/media/{mediaid}", s.RequireUser(s.handleSearchMedia))
	s.mux.HandleFunc("GET /api/v1/search/media/{mediaid}/stream", s.RequireUser(s.handleSearchMediaStream))

	// /api/v1/torrent/*
	s.mux.HandleFunc("POST /api/v1/torrent/parse", s.RequireUser(s.handleTorrentParse))
}

func canRevealSiteSecrets(r *http.Request) bool {
	if !isRevealParam(r.URL.Query().Get("reveal")) {
		return false
	}
	p, ok := PrincipalFromContext(r.Context())
	return ok && p.Interactive && p.User != nil && p.User.IsSuperuser
}

func maskSiteRow(r db.SiteRow) db.SiteRow {
	r.Cookie = config.MaskSecretValue(r.Cookie)
	r.APIKey = config.MaskSecretValue(r.APIKey)
	r.Token = config.MaskSecretValue(r.Token)
	return r
}

func formatSiteRowForRequest(r *http.Request, row db.SiteRow) db.SiteRow {
	if canRevealSiteSecrets(r) {
		return row
	}
	return maskSiteRow(row)
}

func (s *Server) handleListSites(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.DB.ListSites(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询站点列表失败")
		return
	}
	reveal := canRevealSiteSecrets(r)
	out := make([]db.SiteRow, 0, len(rows))
	for _, row := range rows {
		if reveal {
			out = append(out, row)
		} else {
			out = append(out, maskSiteRow(row))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// decodeSiteRowFlexible 兼容前端对 proxy/render/public 传 boolean 或 int（0/1），避免保存站点报 400。
func decodeSiteRowFlexible(r *http.Request) (db.SiteRow, error) {
	var raw map[string]any
	if err := decodeJSONBody(r, &raw); err != nil {
		return db.SiteRow{}, err
	}
	for _, key := range []string{"proxy", "render", "public"} {
		if v, ok := raw[key]; ok {
			switch x := v.(type) {
			case bool:
				if x {
					raw[key] = 1
				} else {
					raw[key] = 0
				}
			case string:
				low := strings.ToLower(strings.TrimSpace(x))
				if low == "true" || low == "1" {
					raw[key] = 1
				} else if low == "false" || low == "0" || low == "" {
					raw[key] = 0
				}
			}
		}
	}
	if v, ok := raw["is_active"]; ok {
		switch x := v.(type) {
		case float64:
			raw["is_active"] = x != 0
		case string:
			raw["is_active"] = x == "1" || strings.EqualFold(x, "true")
		}
	}
	if v, ok := raw["note"]; ok {
		switch x := v.(type) {
		case string:
			trimmed := strings.TrimSpace(x)
			if trimmed == "" || trimmed == "{}" {
				raw["note"] = map[string]any{}
			} else {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && parsed != nil {
					raw["note"] = parsed
				} else {
					raw["note"] = map[string]any{"raw": trimmed}
				}
			}
		case nil:
			delete(raw, "note")
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return db.SiteRow{}, err
	}
	var row db.SiteRow
	if err := json.Unmarshal(b, &row); err != nil {
		return db.SiteRow{}, err
	}
	return row, nil
}

func (s *Server) handleCreateSite(w http.ResponseWriter, r *http.Request) {
	row, err := decodeSiteRowFlexible(r)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, "站点参数无效: "+err.Error())
		return
	}
	if strings.TrimSpace(row.Name) == "" {
		writeDetailError(w, http.StatusBadRequest, "站点名称不能为空")
		return
	}
	row.ID = 0
	if row.Domain == "" {
		row.Domain = indexer.NormalizeDomain(row.URL)
	}
	saved, err := s.deps.DB.UpsertSite(r.Context(), &row)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "新增站点失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: formatSiteRowForRequest(r, *saved)})
}

func (s *Server) handleUpdateSite(w http.ResponseWriter, r *http.Request) {
	row, err := decodeSiteRowFlexible(r)
	if err != nil {
		writeDetailError(w, http.StatusBadRequest, "站点更新参数无效: "+err.Error())
		return
	}
	if row.ID <= 0 {
		writeDetailError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	// 保留掩码凭据原值，防止前端编辑其他字段时把 Cookie/APIKey/Token 覆盖成星号
	if existing, err := s.deps.DB.GetSiteByID(r.Context(), row.ID); err == nil && existing != nil {
		if strings.Contains(row.Cookie, "******") {
			row.Cookie = existing.Cookie
		}
		if strings.Contains(row.APIKey, "******") {
			row.APIKey = existing.APIKey
		}
		if strings.Contains(row.Token, "******") {
			row.Token = existing.Token
		}
		if row.Note == nil {
			row.Note = existing.Note
		}
	}
	saved, err := s.deps.DB.UpsertSite(r.Context(), &row)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "更新站点失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: formatSiteRowForRequest(r, *saved)})
}

func (s *Server) handleDeleteSite(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	if err := s.deps.DB.DeleteSiteByID(r.Context(), id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除站点失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleGetSiteAuth(w http.ResponseWriter, _ *http.Request) {
	if s.deps.SiteChain == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":   false,
			"auth_level":      1,
			"sites":           map[string]any{},
			"available_sites": []any{},
		})
		return
	}
	status := s.deps.SiteChain.AuthStatus()
	sites := s.deps.SiteChain.GetAuthSites()
	avail := make([]map[string]any, 0, len(sites))
	for key, spec := range sites {
		avail = append(avail, map[string]any{
			"key":   key,
			"name":  spec.Name,
			"label": spec.Name,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           status,
		"authenticated":    status.Authenticated,
		"auth_level":       status.AuthLevel,
		"primary_site":     status.PrimarySite,
		"backup_site":      status.BackupSite,
		"in_grace_mode":    status.InGraceMode,
		"grace_until":      status.GraceUntil,
		"last_verified_at": status.LastVerifiedAt,
		"last_message":     status.LastMessage,
		"sites":            sites,
		"available_sites":  avail,
	})
}

func (s *Server) handlePostSiteAuth(w http.ResponseWriter, r *http.Request) {
	if s.deps.SiteChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点认证链未初始化"})
		return
	}
	var params indexer.UserSiteAuthParams
	if err := decodeJSONBody(r, &params); err != nil {
		writeDetailError(w, http.StatusBadRequest, "认证参数格式无效")
		return
	}
	res := s.deps.SiteChain.Authenticate(r.Context(), params)
	writeJSON(w, http.StatusOK, APIResponse{
		Success: res.Success,
		Message: res.Message,
		Data:    res,
	})
}

func (s *Server) handleReverifySiteAuth(w http.ResponseWriter, r *http.Request) {
	if s.deps.SiteChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点认证链未初始化"})
		return
	}
	res, err := s.deps.SiteChain.ReverifyAuth(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: res.Success, Message: res.Message, Data: res})
}

func (s *Server) handleTestSite(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	site, err := s.deps.DB.GetSiteByID(r.Context(), id)
	if err != nil || site == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点不存在"})
		return
	}
	if s.deps.SiteChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点索引器未初始化"})
		return
	}
	ok := s.deps.SiteChain.TestSiteLiveness(r.Context(), indexer.RuntimeSiteConfig{
		ID: site.ID, Name: site.Name, Domain: site.Domain, URL: site.URL,
		RSS: site.RSS, Cookie: site.Cookie, UA: site.UA, APIKey: site.APIKey, Token: site.Token,
		Proxy: site.Proxy != 0, Render: site.Render != 0, Public: site.Public != 0,
		Timeout: site.Timeout, IsActive: site.IsActive,
	})
	if ok {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "站点连接正常"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点测活失败或凭证已失效"})
}

func (s *Server) handleSiteStatistics(w http.ResponseWriter, r *http.Request) {
	list, err := s.deps.DB.ListSiteStatistics(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询站点统计失败")
		return
	}
	// 默认仅保留当前仍存在于站点列表中的统计记录，避免早已删除的历史僵尸站点在仪表盘常驻「站点异常」红灯
	if !parseBoolParam(r.URL.Query().Get("include_orphans")) {
		if sites, sErr := s.deps.DB.ListSites(r.Context()); sErr == nil {
			activeDomains := make(map[string]struct{}, len(sites))
			for _, st := range sites {
				dom := strings.ToLower(strings.TrimSpace(st.Domain))
				if dom != "" {
					activeDomains[dom] = struct{}{}
				}
			}
			filtered := make([]db.SiteStatisticRow, 0, len(list))
			for _, row := range list {
				if _, ok := activeDomains[strings.ToLower(strings.TrimSpace(row.Domain))]; ok {
					filtered = append(filtered, row)
				}
			}
			list = filtered
		}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleSiteUserDataLatest(w http.ResponseWriter, r *http.Request) {
	list, err := s.deps.DB.ListLatestSiteUserData(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询站点数据快照失败")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// handleListRssSites 返回可用于订阅的站点列表（若全局配置了 RssSites 优先标注/返回，对齐老 Neo site/rss）。
func (s *Server) handleListRssSites(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.deps.DB.ListSites(ctx)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询订阅站点失败")
		return
	}
	rssSet := make(map[int64]bool)
	if raw, ok, _ := s.deps.DB.GetConfig(ctx, "RssSites"); ok && raw != nil {
		if arr, ok := raw.([]any); ok {
			for _, it := range arr {
				switch v := it.(type) {
				case float64:
					if v > 0 {
						rssSet[int64(v)] = true
					}
				case int:
					if v > 0 {
						rssSet[int64(v)] = true
					}
				case string:
					if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
						rssSet[n] = true
					}
				}
			}
		}
	}
	out := make([]db.SiteRow, 0, len(rows))
	for _, row := range rows {
		if !row.IsActive {
			continue
		}
		if len(rssSet) > 0 && !rssSet[row.ID] {
			continue
		}
		out = append(out, maskSiteRow(row))
	}
	// 若全局 RssSites 全指向已禁用站点导致为空，则兜底返回所有启用站点
	if len(out) == 0 {
		for _, row := range rows {
			if row.IsActive {
				out = append(out, maskSiteRow(row))
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSiteUserDataRefresh 刷新单个或全部站点的实时用户数据（替代误触发全量 CookieCloud）。
func (s *Server) handleSiteUserDataRefresh(w http.ResponseWriter, r *http.Request) {
	if s.deps.SiteChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点链未初始化"})
		return
	}
	var req struct {
		Domain string `json:"domain"`
		SiteID int64  `json:"site_id"`
	}
	_ = decodeJSONBody(r, &req)
	target := strings.TrimSpace(req.Domain)
	if target == "" && req.SiteID > 0 {
		target = strconv.FormatInt(req.SiteID, 10)
	}
	if target != "" {
		ud, err := s.deps.SiteChain.RefreshSingleUserData(r.Context(), target)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "站点数据已刷新", Data: ud})
		return
	}
	list, err := s.deps.SiteChain.RefreshAllUserData(r.Context(), 4)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: fmt.Sprintf("已刷新 %d 个站点数据", len(list)), Data: list})
}

// handleSiteCookieCloudBlacklist 切换站点 CookieCloud 同步黑名单（对齐老 Neo site/{id}/cookiecloud-blacklist）。
func (s *Server) handleSiteCookieCloudBlacklist(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "站点 ID 无效")
		return
	}
	site, err := s.deps.DB.GetSiteByID(r.Context(), id)
	if err != nil || site == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点不存在"})
		return
	}
	var req struct {
		Blacklist *bool `json:"blacklist"`
	}
	_ = decodeJSONBody(r, &req)
	if site.Note == nil {
		site.Note = map[string]any{}
	}
	cur, _ := site.Note["cookiecloud_blacklist"].(bool)
	next := !cur
	if req.Blacklist != nil {
		next = *req.Blacklist
	}
	site.Note["cookiecloud_blacklist"] = next
	if _, err := s.deps.DB.UpsertSite(r.Context(), site); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "更新黑名单失败")
		return
	}
	msg := "已移出 CookieCloud 黑名单"
	if next {
		msg = "已加入 CookieCloud 黑名单"
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: msg, Data: map[string]any{"blacklist": next}})
}

func parseCookieCloudBlacklistValue(raw any) []string {
	var out []string
	appendTokens := func(s string) {
		for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
		}) {
			if t := strings.TrimSpace(tok); t != "" {
				out = append(out, t)
			}
		}
	}
	switch v := raw.(type) {
	case string:
		appendTokens(v)
	case []string:
		for _, item := range v {
			appendTokens(item)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				appendTokens(s)
			}
		}
	}
	return out
}

func (s *Server) handleSiteCookieCloudSync(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.deps.SiteChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "站点链未初始化"})
		return
	}
	cfg := indexer.CookieCloudConfig{
		ServerURL: s.deps.Config.GetString(ctx, "COOKIECLOUD_HOST", ""),
		UUID:      s.deps.Config.GetString(ctx, "COOKIECLOUD_KEY", ""),
		Password:  s.deps.Config.GetString(ctx, "COOKIECLOUD_PASSWORD", ""),
	}
	var blacklist []string
	if s.deps.Config != nil {
		if rawBL, ok := s.deps.Config.GetRuntimeEnv(ctx, "COOKIECLOUD_BLACKLIST"); ok {
			blacklist = append(blacklist, parseCookieCloudBlacklistValue(rawBL)...)
		}
	}
	if s.deps.DB != nil {
		if rows, err := s.deps.DB.ListSites(ctx); err == nil {
			for _, row := range rows {
				if row.Note != nil {
					if bl, ok := row.Note["cookiecloud_blacklist"].(bool); ok && bl {
						if d := strings.TrimSpace(row.Domain); d != "" {
							blacklist = append(blacklist, d)
						} else if u := strings.TrimSpace(row.URL); u != "" {
							blacklist = append(blacklist, u)
						}
					}
				}
			}
		}
	}
	onlyOnInvalid := true
	if s.deps.Config != nil {
		onlyOnInvalid = s.deps.Config.GetBool(ctx, "COOKIECLOUD_ONLY_ON_INVALID", true)
	}
	report, err := s.deps.SiteChain.SyncCookieCloudWithOptions(ctx, cfg, chain.CookieCloudSyncOptions{
		Blacklist:     blacklist,
		OnlyOnInvalid: onlyOnInvalid,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "CookieCloud 同步完成", Data: report})
}

func (s *Server) handleSiteCircuitReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Domain string `json:"domain"`
	}
	_ = decodeJSONBody(r, &req)
	if s.deps.SiteSentinel != nil {
		if strings.TrimSpace(req.Domain) != "" {
			s.deps.SiteSentinel.RecordSuccess(req.Domain)
		} else {
			s.deps.SiteSentinel.ResetAll()
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "站点熔断状态已重置"})
}

func (s *Server) handleGetSiteByDomain(w http.ResponseWriter, r *http.Request) {
	dom := indexer.NormalizeDomain(r.PathValue("domain"))
	rows, err := s.deps.DB.ListSites(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询站点失败")
		return
	}
	for _, row := range rows {
		if indexer.NormalizeDomain(row.Domain) == dom || indexer.NormalizeDomain(row.URL) == dom {
			writeJSON(w, http.StatusOK, formatSiteRowForRequest(r, row))
			return
		}
	}
	// 精确未命中时兼容子域名匹配（例如 kp.m-team.cc 匹配 m-team.cc）
	for _, row := range rows {
		if hostMatchesSiteDomain(dom, indexer.NormalizeDomain(row.Domain)) ||
			hostMatchesSiteDomain(dom, indexer.NormalizeDomain(row.URL)) {
			writeJSON(w, http.StatusOK, formatSiteRowForRequest(r, row))
			return
		}
	}
	writeDetailError(w, http.StatusNotFound, "站点不存在")
}

// ==================== /api/v1/search/* ====================

func (s *Server) handleSearchLast(w http.ResponseWriter, _ *http.Request) {
	s.lastSearchMu.RLock()
	items := make([]indexer.SearchResultItem, len(s.lastSearch))
	copy(items, s.lastSearch)
	s.lastSearchMu.RUnlock()
	writeJSON(w, http.StatusOK, items)
}

func parseSiteIDsParam(raw string) []int64 {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []int64
	for _, part := range strings.Split(raw, ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
			out = append(out, id)
		}
	}
	return out
}

func looksLikeMediaIdentifier(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "themoviedb:") || strings.HasPrefix(s, "tmdb:") || strings.HasPrefix(s, "douban:") || strings.HasPrefix(s, "bangumi:") || strings.HasPrefix(s, "anilist:") {
		return true
	}
	if len(s) >= 7 && strings.HasPrefix(s, "tt") {
		for _, ch := range s[2:] {
			if ch < '0' || ch > '9' {
				return false
			}
		}
		return true
	}
	return false
}

func (s *Server) resolveSearchMedia(ctx context.Context, mediaID string, mtype domain.MediaType, titleHint, yearHint string) *domain.MediaInfo {
	if s.deps.Metadata == nil || strings.TrimSpace(mediaID) == "" {
		return nil
	}
	q := metadata.ScrapeQuery{
		MediaType: mtype,
		Title:     strings.TrimSpace(titleHint),
		Year:      strings.TrimSpace(yearHint),
	}
	low := strings.ToLower(strings.TrimSpace(mediaID))
	switch {
	case strings.HasPrefix(low, "themoviedb:"):
		q.TMDBID, _ = strconv.Atoi(strings.TrimPrefix(low, "themoviedb:"))
	case strings.HasPrefix(low, "tmdb:"):
		q.TMDBID, _ = strconv.Atoi(strings.TrimPrefix(low, "tmdb:"))
	case strings.HasPrefix(low, "douban:"):
		q.DoubanID = strings.TrimPrefix(strings.TrimSpace(mediaID), "douban:")
	case strings.HasPrefix(low, "bangumi:"):
		q.BangumiID, _ = strconv.Atoi(strings.TrimPrefix(low, "bangumi:"))
	case strings.HasPrefix(low, "anilist:"):
		q.AniListID, _ = strconv.Atoi(strings.TrimPrefix(low, "anilist:"))
	case strings.HasPrefix(low, "tt"):
		q.IMDBID = low
	default:
		if n, err := strconv.Atoi(low); err == nil && n > 0 {
			q.TMDBID = n
		} else {
			q.Title = strings.TrimSpace(mediaID)
		}
	}
	res, err := s.deps.Metadata.Scrape(ctx, q)
	if err == nil && res != nil && res.Media != nil {
		return res.Media
	}
	if strings.TrimSpace(titleHint) != "" {
		return &domain.MediaInfo{
			Title:  strings.TrimSpace(titleHint),
			Year:   strings.TrimSpace(yearHint),
			Type:   mtype,
			TMDBID: q.TMDBID,
			IMDBID: q.IMDBID,
		}
	}
	return nil
}

func (s *Server) loadDefaultIndexerSiteIDs(ctx context.Context) []int64 {
	if s.deps.DB == nil {
		return nil
	}
	raw, ok, err := s.deps.DB.GetConfig(ctx, "IndexerSites")
	if err != nil || !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var ids []int64
	if json.Unmarshal(b, &ids) == nil && len(ids) > 0 {
		return ids
	}
	return nil
}

func (s *Server) buildSearchParams(r *http.Request, mediaID string) chain.SearchChainParams {
	ctx := r.Context()
	q := r.URL.Query()
	keyword := strings.TrimSpace(q.Get("keyword"))
	titleHint := strings.TrimSpace(q.Get("title"))
	yearHint := strings.TrimSpace(q.Get("year"))
	mtype := domain.NormalizeMediaType(q.Get("mtype"))
	if mtype == domain.MediaTypeUnknown {
		mtype = domain.NormalizeMediaType(q.Get("type"))
	}

	resolvedMediaID := strings.TrimSpace(mediaID)
	if resolvedMediaID == "" && looksLikeMediaIdentifier(keyword) {
		resolvedMediaID = keyword
		keyword = ""
	}

	var targetMedia *domain.MediaInfo
	if resolvedMediaID != "" {
		targetMedia = s.resolveSearchMedia(ctx, resolvedMediaID, mtype, titleHint, yearHint)
		if targetMedia != nil && mtype == domain.MediaTypeUnknown {
			mtype = targetMedia.Type
		}
	}

	var kws []string
	if keyword != "" {
		kws = append(kws, keyword)
	} else if targetMedia == nil && titleHint != "" {
		kws = append(kws, titleHint)
	} else if targetMedia == nil && resolvedMediaID != "" {
		kws = append(kws, resolvedMediaID)
	}

	var seasonPtr *int
	if sv := parseIntQuery(r, "season", -1); sv >= 0 {
		seasonPtr = &sv
	}

	rawSites := strings.TrimSpace(q.Get("sites"))
	siteIDs := parseSiteIDsParam(rawSites)
	if len(siteIDs) == 0 && !strings.EqualFold(rawSites, "all") {
		if defSites := s.loadDefaultIndexerSiteIDs(ctx); len(defSites) > 0 {
			// 仅当默认索引站点中至少有 1 个当前可用站点时才应用，避免启动瞬态认证未完成导致返回空列表
			if s.deps.SiteChain == nil {
				siteIDs = defSites
			} else if resolved, rerr := s.deps.SiteChain.ResolveActiveSites(ctx, defSites); rerr == nil && len(resolved) > 0 {
				siteIDs = defSites
			}
		}
	}

	rawRule := strings.TrimSpace(q.Get("rule_group"))
	if rawRule == "" {
		rawRule = strings.TrimSpace(q.Get("rule_groups"))
	}
	disableFilter := false
	var filterNames []string
	switch strings.ToLower(rawRule) {
	case "none", "__none__", "off", "false":
		disableFilter = true
		rawRule = ""
	default:
		if strings.Contains(rawRule, ",") {
			for _, part := range strings.Split(rawRule, ",") {
				if p := strings.TrimSpace(part); p != "" {
					filterNames = append(filterNames, p)
				}
			}
			rawRule = ""
		}
	}

	mediaCategory := ""
	if targetMedia != nil {
		mediaCategory = strings.TrimSpace(targetMedia.Category)
		if mediaCategory == "" && s.deps.CategoryMatcher != nil {
			mediaCategory = strings.TrimSpace(s.deps.CategoryMatcher.MatchMediaInfo(targetMedia))
			targetMedia.Category = mediaCategory
		}
	}

	return chain.SearchChainParams{
		Keywords:           kws,
		Media:              targetMedia,
		MediaType:          mtype,
		MediaCategory:      mediaCategory,
		Season:             seasonPtr,
		SiteIDs:            siteIDs,
		FilterProfileName:  rawRule,
		FilterProfileNames: filterNames,
		DisableFilter:      disableFilter,
	}
}

func (s *Server) handleSearchTitle(w http.ResponseWriter, r *http.Request) {
	s.executeSyncSearch(w, r, "")
}

func (s *Server) handleSearchMedia(w http.ResponseWriter, r *http.Request) {
	s.executeSyncSearch(w, r, r.PathValue("mediaid"))
}

func (s *Server) executeSyncSearch(w http.ResponseWriter, r *http.Request, mediaID string) {
	if s.deps.SearchChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: []any{}})
		return
	}
	items, err := s.deps.SearchChain.SearchStream(r.Context(), s.buildSearchParams(r, mediaID), nil)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error(), Data: []any{}})
		return
	}
	s.lastSearchMu.Lock()
	s.lastSearch = items
	s.lastSearchMu.Unlock()
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: items})
}

func (s *Server) handleSearchTitleStream(w http.ResponseWriter, r *http.Request) {
	s.executeSSESearch(w, r, "")
}

func (s *Server) handleSearchMediaStream(w http.ResponseWriter, r *http.Request) {
	s.executeSSESearch(w, r, r.PathValue("mediaid"))
}

func (s *Server) executeSSESearch(w http.ResponseWriter, r *http.Request, mediaID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeDetailError(w, http.StatusInternalServerError, "当前连接不支持 SSE 推流")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	emit := func(evName string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evName, raw)
		flusher.Flush()
	}

	if s.deps.SearchChain == nil {
		emit("done", map[string]any{"total": 0})
		return
	}
	items, err := s.deps.SearchChain.SearchStream(r.Context(), s.buildSearchParams(r, mediaID), func(ev indexer.SearchSSEEvent) {
		emit(string(ev.Event), ev)
	})
	if err != nil {
		emit("error", map[string]any{"message": err.Error()})
		return
	}
	s.lastSearchMu.Lock()
	s.lastSearch = items
	s.lastSearchMu.Unlock()
	emit("done", map[string]any{"total": len(items)})
}

func (s *Server) handleTorrentParse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title    string `json:"title"`
		Subtitle string `json:"subtitle"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "请求体无效")
		return
	}
	if s.deps.Recognizer != nil {
		parsed, err := s.deps.Recognizer.Parse(r.Context(), req.Title, req.Subtitle, nil, false)
		if err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: parsed})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    &domain.ParsedMedia{OrgString: req.Title, Subtitle: req.Subtitle, Title: req.Title, Type: domain.MediaTypeUnknown},
	})
}
