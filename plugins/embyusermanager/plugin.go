package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// Config 是 EmbyUserManager 的完整配置结构（100% 兼容存量配置键）。
type Config struct {
	Enabled                  bool     `json:"enabled"`
	AllowMode                string   `json:"allow_mode"` // all | whitelist | blacklist
	Whitelist                []string `json:"whitelist"`
	Blacklist                []string `json:"blacklist"`
	AllowedServers           []string `json:"allowed_servers"`
	AllowEmbyAdmin           bool     `json:"allow_emby_admin"`
	SubscribeApprovalEnabled bool     `json:"subscribe_approval_enabled"`
	ApprovalBypassUsers      []string `json:"approval_bypass_users"`
	ApprovalNotifyTelegram   bool     `json:"approval_notify_telegram"`
	ApprovalTGChatID         string   `json:"approval_tg_chat_id"`
}

// DefaultConfig 返回与原版一致的默认配置。
func DefaultConfig() Config {
	return Config{
		Enabled:                  true,
		AllowMode:                "all",
		Whitelist:                []string{},
		Blacklist:                []string{},
		AllowedServers:           []string{},
		AllowEmbyAdmin:           true,
		SubscribeApprovalEnabled: false,
		ApprovalBypassUsers:      []string{},
		ApprovalNotifyTelegram:   true,
		ApprovalTGChatID:         "",
	}
}

// EmbyUserManagerPlugin 实现 EmbyUserManager Go 外挂插件。
type EmbyUserManagerPlugin struct {
	mu           sync.RWMutex
	approvalLock sync.Mutex
	cfg          Config
	superuser    string
	host         *pluginsdk.HostClient
}

// NewPlugin 创建 EmbyUserManager 插件实例。
func NewPlugin() *EmbyUserManagerPlugin {
	return &EmbyUserManagerPlugin{
		cfg:       DefaultConfig(),
		superuser: "admin",
	}
}

func (p *EmbyUserManagerPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:       pluginsdk.CurrentAPIVersion,
		Runtime:          pluginsdk.RuntimeBinary,
		ID:               "EmbyUserManager",
		StorageNamespace: "EmbyUserManager",
		Name:             "Emby用户管理",
		Version:          "2.0.0",
		MinCoreVersion:   "2.0.0",
		Description:      "多实例 Emby 用户与 Policy CRUD、复制模板建号、改名全表级联迁移、登录准入黑白名单与 Telegram 三按钮订阅审批闭环。",
		Author:           "4Nest",
		AuthorURL:        "https://github.com/4Nest",
		Icon:             "emby.png",
		Label:            "Emby,用户管理,订阅审批",
		Order:            10,
		AuthLevel:        1,
		Binary:           "embyusermanager",
		Permissions: []string{
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermMediaServerRead,
			pluginsdk.PermMediaServerWrite,
			pluginsdk.PermUserRead,
			pluginsdk.PermUserWrite,
			pluginsdk.PermSubscribeRead,
			pluginsdk.PermSubscribeWrite,
			pluginsdk.PermNotifySend,
			pluginsdk.PermEventEmit,
			pluginsdk.PermUIESM,
		},
		Hooks: []string{
			pluginsdk.HookAuthIntercept,
			pluginsdk.HookSubscribeIntercept,
			pluginsdk.HookMessageAction,
		},
		Events: []string{
			pluginsdk.EventMessageAction,
		},
		Resources: pluginsdk.ResourcesSpec{MaxMemoryMB: 512},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			ESMEntry:      "ui/dist/index.mjs",
			MountProtocol: pluginsdk.MountProtocolLegacyReact,
		},
	}
}

func (p *EmbyUserManagerPlugin) Init(_ context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	if strings.TrimSpace(req.Superuser) != "" {
		p.superuser = strings.TrimSpace(req.Superuser)
	}
	p.cfg = mergeConfig(DefaultConfig(), req.Config)
	active := p.isActiveLocked()
	nav := p.sidebarNavLocked()
	p.mu.Unlock()

	pluginsdk.LogInfo("EmbyUserManager 插件已初始化", map[string]any{
		"enabled":           p.getConfig().Enabled,
		"allow_mode":        p.getConfig().AllowMode,
		"approval_enabled":  p.getConfig().SubscribeApprovalEnabled,
	})
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    active,
		SidebarNav: nav,
	}, nil
}

func (p *EmbyUserManagerPlugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.isActiveLocked(), p.sidebarNavLocked(), nil
}

func (p *EmbyUserManagerPlugin) isActiveLocked() bool {
	return p.cfg.Enabled || p.cfg.SubscribeApprovalEnabled
}

func (p *EmbyUserManagerPlugin) sidebarNavLocked() []pluginsdk.SidebarNavItem {
	if !p.isActiveLocked() {
		return nil
	}
	return []pluginsdk.SidebarNavItem{
		{
			NavKey:     "main",
			Title:      "用户管理",
			Icon:       "users",
			Section:    "system",
			Permission: "admin",
			Order:      10,
		},
	}
}

func (p *EmbyUserManagerPlugin) Stop(_ context.Context) error {
	pluginsdk.LogInfo("EmbyUserManager 插件正在停止")
	return nil
}

func (p *EmbyUserManagerPlugin) getConfig() Config {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *EmbyUserManagerPlugin) getSuperuser() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.superuser
}

func (p *EmbyUserManagerPlugin) saveConfigPersist(ctx context.Context, next Config) error {
	norm := normalizeConfig(next)
	p.mu.Lock()
	p.cfg = norm
	host := p.host
	p.mu.Unlock()
	if host != nil {
		return host.ConfigSave(ctx, configToMap(norm))
	}
	return nil
}

// ---------------- 同步拦截 Hook 与异步事件回调 ----------------

// OnAuthIntercept 挂载 Emby 登录准入拦截（本地超管由宿主与 SDK 双重无条件放行）。
func (p *EmbyUserManagerPlugin) OnAuthIntercept(ctx context.Context, req pluginsdk.AuthInterceptRequest) (pluginsdk.HookResponse, error) {
	cfg := p.getConfig()
	if !cfg.Enabled || req.IsSuperuser {
		return pluginsdk.HookResponse{Allow: true}, nil
	}
	if !strings.EqualFold(strings.TrimSpace(req.Channel), "Emby") {
		return pluginsdk.HookResponse{Allow: true}, nil
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || username == p.getSuperuser() {
		return pluginsdk.HookResponse{Allow: true}, nil
	}
	service := strings.TrimSpace(req.Service)

	if len(cfg.AllowedServers) > 0 && service != "" && !containsString(cfg.AllowedServers, service) {
		return pluginsdk.HookResponse{
			Allow:  false,
			Source: "Emby用户管理",
			Reason: fmt.Sprintf("Emby 服务器 %s 未开放登录", service),
		}, nil
	}
	if cfg.AllowMode == "whitelist" && !containsString(cfg.Whitelist, username) {
		return pluginsdk.HookResponse{
			Allow:  false,
			Source: "Emby用户管理",
			Reason: "用户不在允许登录白名单中",
		}, nil
	}
	if cfg.AllowMode == "blacklist" && containsString(cfg.Blacklist, username) {
		return pluginsdk.HookResponse{
			Allow:  false,
			Source: "Emby用户管理",
			Reason: "用户已被列入禁止登录黑名单",
		}, nil
	}
	if !cfg.AllowEmbyAdmin && p.isEmbyUserAdmin(ctx, service, username) {
		return pluginsdk.HookResponse{
			Allow:  false,
			Source: "Emby用户管理",
			Reason: "已禁止 Emby 管理员账号作为普通用户登录",
		}, nil
	}
	return pluginsdk.HookResponse{Allow: true}, nil
}

// OnSubscribeIntercept 挂载普通用户求片订阅审批拦截，推送 Telegram 带海报三按钮审批卡片。
func (p *EmbyUserManagerPlugin) OnSubscribeIntercept(ctx context.Context, req pluginsdk.SubscribeInterceptRequest) (pluginsdk.HookResponse, error) {
	cfg := p.getConfig()
	if !cfg.SubscribeApprovalEnabled || req.IsSuperuser {
		return pluginsdk.HookResponse{Allow: true}, nil
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || p.isMPSuperuser(ctx, username) {
		return pluginsdk.HookResponse{Allow: true}, nil
	}
	if containsString(cfg.ApprovalBypassUsers, username) {
		return pluginsdk.HookResponse{Allow: true}, nil
	}

	mi := req.MediaInfo
	payload := req.Payload
	if mi == nil {
		mi = map[string]any{}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if len(mi) == 0 && len(payload) == 0 {
		return pluginsdk.HookResponse{Allow: true}, nil
	}

	mtype := normalizeMediaType(firstNonEmptyAny(mi["type"], payload["type"]))
	season := req.Season
	if season == nil {
		season = safeIntPtr(firstNonEmptyAny(payload["season"], mi["season"]))
	}
	if mtype != "电视剧" {
		season = nil
	}
	epGroup := strings.TrimSpace(req.EpisodeGrp)
	if epGroup == "" {
		epGroup = mapString(payload, "episode_group")
	}

	candidate := ApprovalRecord{
		ID:           randomHexID(6),
		Status:       "pending",
		Username:     username,
		Title:        strings.TrimSpace(firstNonEmptyStr(mapString(mi, "title"), mapString(payload, "name"), mapString(payload, "title"))),
		Year:         strings.TrimSpace(firstNonEmptyStr(mapString(mi, "year"), mapString(payload, "year"))),
		Type:         mtype,
		Season:       season,
		Vote:         safeFloatPtr(firstNonEmptyAny(mi["vote_average"], mi["vote"], payload["vote"])),
		Overview:     strings.TrimSpace(firstNonEmptyStr(mapString(mi, "overview"), mapString(payload, "description"))),
		Poster:       strings.TrimSpace(firstNonEmptyStr(mapString(mi, "poster_path"), mapString(payload, "poster"))),
		Backdrop:     strings.TrimSpace(firstNonEmptyStr(mapString(mi, "backdrop_path"), mapString(payload, "backdrop"))),
		TMDBID:       safeIntPtr(firstNonEmptyAny(mi["tmdb_id"], payload["tmdbid"])),
		DoubanID:     strPtr(firstNonEmptyStr(mapString(mi, "douban_id"), mapString(payload, "doubanid"))),
		BangumiID:    safeIntPtr(firstNonEmptyAny(mi["bangumi_id"], payload["bangumiid"])),
		AniListID:    safeIntPtr(firstNonEmptyAny(mi["anilist_id"], payload["anilistid"])),
		IMDBID:       strPtr(firstNonEmptyStr(mapString(mi, "imdb_id"), mapString(payload, "imdbid"))),
		TVDBID:       safeIntPtr(firstNonEmptyAny(mi["tvdb_id"], payload["tvdbid"])),
		MediaSource:  strPtr(firstNonEmptyStr(mapString(mi, "source"), mapString(payload, "media_source"))),
		MediaID:      strPtr(firstNonEmptyStr(mapString(mi, "media_id"), mapString(payload, "media_id"))),
		MediaIDRaw:   strPtr(mapString(payload, "mediaid")),
		EpisodeGroup: strPtr(epGroup),
		TotalEpisode: safeIntPtr(payload["total_episode"]),
		BestVersion:  intVal(safeIntPtr(payload["best_version"])),
		CreatedAt:    nowStr(),
	}

	// 若该用户已在正式订阅表中拥有同一媒体同季，直接放行
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host != nil {
		exists, err := host.UserHasSubscribe(ctx, pluginsdk.SubscribeExistsRequest{
			Username:     username,
			Type:         candidate.Type,
			TMDBID:       candidate.TMDBID,
			DoubanID:     strVal(candidate.DoubanID),
			BangumiID:    candidate.BangumiID,
			AniListID:    candidate.AniListID,
			MediaSource:  strVal(candidate.MediaSource),
			MediaID:      strVal(candidate.MediaID),
			Season:       candidate.Season,
			EpisodeGroup: strVal(candidate.EpisodeGroup),
		})
		if err == nil && exists {
			return pluginsdk.HookResponse{Allow: true}, nil
		}
	}

	dedupKey := buildApprovalDedupKey(candidate)
	createdNew := false

	p.approvalLock.Lock()
	approvals := p.loadApprovals(ctx)
	for _, existing := range approvals {
		if existing.Status == "pending" && existing.Username == username && buildApprovalDedupKey(existing) == dedupKey {
			p.approvalLock.Unlock()
			return pluginsdk.HookResponse{
				Allow:  false,
				Source: "Emby用户管理",
				Reason: "该订阅申请已在审批队列中，等待管理员审核",
				ModifiedPayload: map[string]any{
					"pending_approval": true,
					"source_plugin":    "Emby用户管理",
					"request_id":       existing.ID,
				},
			}, nil
		}
	}
	approvals = append([]ApprovalRecord{candidate}, approvals...)
	p.saveApprovals(ctx, approvals)
	createdNew = true
	p.approvalLock.Unlock()

	if createdNew {
		tgSrc, tgChat, tgMsg := p.sendApprovalTelegramCard(ctx, candidate)
		if tgChat != "" || tgMsg != "" {
			p.approvalLock.Lock()
			list := p.loadApprovals(ctx)
			for i := range list {
				if list[i].ID == candidate.ID {
					list[i].TGSource = strPtr(tgSrc)
					list[i].TGChatID = strPtr(tgChat)
					list[i].TGMessageID = strPtr(tgMsg)
					break
				}
			}
			p.saveApprovals(ctx, list)
			p.approvalLock.Unlock()
		}
	}

	return pluginsdk.HookResponse{
		Allow:  false,
		Source: "Emby用户管理",
		Reason: "已提交订阅审批，等待管理员审核",
		ModifiedPayload: map[string]any{
			"pending_approval": true,
			"source_plugin":    "Emby用户管理",
			"request_id":       candidate.ID,
		},
	}, nil
}

// OnEvent 响应 Telegram 三按钮回调（message.action）并原地编辑更新卡片。
func (p *EmbyUserManagerPlugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type != pluginsdk.HookMessageAction || ev.Payload == nil {
		return nil
	}
	pluginID := strings.TrimSpace(mapString(ev.Payload, "plugin_id"))
	if pluginID != "EmbyUserManager" {
		return nil
	}
	rawText := strings.TrimSpace(mapString(ev.Payload, "text"))
	actionPrefixes := map[string]string{
		"sub_approve:": "approve",
		"sub_manual:":  "manual",
		"sub_reject:":  "reject",
	}
	matchedAction := ""
	reqID := ""
	for prefix, act := range actionPrefixes {
		if strings.HasPrefix(rawText, prefix) {
			matchedAction = act
			reqID = strings.TrimSpace(strings.TrimPrefix(rawText, prefix))
			break
		}
	}
	if matchedAction == "" || reqID == "" {
		return nil
	}

	userID := strings.TrimSpace(mapString(ev.Payload, "userid"))
	tgUsername := strings.TrimSpace(mapString(ev.Payload, "username"))
	source := strings.TrimSpace(mapString(ev.Payload, "source"))
	chatID := strings.TrimSpace(firstNonEmptyStr(mapString(ev.Payload, "original_chat_id"), mapString(ev.Payload, "chat_id")))
	msgID := strings.TrimSpace(mapString(ev.Payload, "original_message_id"))

	p.mu.RLock()
	host := p.host
	cfg := p.cfg
	p.mu.RUnlock()

	if host != nil {
		authorized, err := host.CheckTGApprover(ctx, pluginsdk.CheckTGApproverRequest{
			UserID:       userID,
			Username:     tgUsername,
			Source:       source,
			PluginChatID: cfg.ApprovalTGChatID,
		})
		if err != nil || !authorized {
			pluginsdk.LogWarn("拦截非授权 Telegram 用户的订阅审批点击", map[string]any{
				"userid":   userID,
				"username": tgUsername,
				"req_id":   reqID,
			})
			return nil
		}
	}

	actorLabel := firstNonEmptyStr(tgUsername, userID, "Telegram管理员")
	ok, msg, _ := p.executeApprovalAction(ctx, reqID, matchedAction, actorLabel, source, chatID, msgID)
	if !ok && host != nil {
		_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
			Channel: firstNonEmptyStr(mapString(ev.Payload, "channel"), "telegram"),
			Title:   "⚠️ 订阅审批操作未完成",
			Text:    msg,
			UserID:  firstNonEmptyStr(chatID, userID),
			ChatID:  firstNonEmptyStr(chatID, userID),
		})
	}
	return nil
}

// ---------------- 管理端 REST Action 接口 ----------------

func (p *EmbyUserManagerPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch {
	case req.Action == "/overview" && req.Method == http.MethodGet:
		return p.apiOverview(ctx)
	case req.Action == "/emby/user" && req.Method == http.MethodGet:
		return p.apiGetEmbyUser(ctx, req)
	case req.Action == "/emby/user/create" && req.Method == http.MethodPost:
		return p.apiCreateEmbyUser(ctx, req)
	case req.Action == "/emby/user/update" && req.Method == http.MethodPost:
		return p.apiUpdateEmbyUser(ctx, req)
	case req.Action == "/user/status" && req.Method == http.MethodPost:
		return p.apiUpdateUserStatus(ctx, req)
	case req.Action == "/user/access-list" && req.Method == http.MethodPost:
		return p.apiUpdateAccessList(ctx, req)
	case req.Action == "/config" && req.Method == http.MethodGet:
		return pluginsdk.OK(p.getConfig())
	case req.Action == "/config" && (req.Method == http.MethodPost || req.Method == http.MethodPut):
		return p.apiSaveConfig(ctx, req)
	case req.Action == "/user/subscribes" && req.Method == http.MethodGet:
		return p.apiUserSubscribes(ctx, req)
	case req.Action == "/user/delete" && req.Method == http.MethodPost:
		return p.apiDeleteUser(ctx, req)
	case req.Action == "/approvals" && req.Method == http.MethodGet:
		return p.apiListApprovals(ctx, req)
	case req.Action == "/approval/action" && req.Method == http.MethodPost:
		return p.apiApprovalAction(ctx, req)
	case req.Action == "/approval/clear" && req.Method == http.MethodPost:
		return p.apiClearApprovals(ctx)
	default:
		return nil
	}
}

func (p *EmbyUserManagerPlugin) apiOverview(ctx context.Context) *pluginsdk.ActionResponse {
	p.mu.RLock()
	host := p.host
	cfg := p.cfg
	superuser := p.superuser
	p.mu.RUnlock()

	var servers []pluginsdk.EmbyServerInfo
	var mpUserList []pluginsdk.MPUserSummary
	var allSubs []pluginsdk.SubscribeItem
	if host != nil {
		servers, _ = host.ListEmbyServers(ctx)
		mpUserList, _ = host.ListMPUsers(ctx)
		allSubs, _ = host.ListSubscribes(ctx, "")
	}

	type embyAgg struct {
		username         string
		embyID           string
		embyServers      []string
		embyIsAdmin      bool
		embyIsDisabled   bool
		hasPassword      bool
		lastLoginDate    *string
		lastActivityDate *string
		serverAccounts   map[string]map[string]any
	}

	serverList := make([]map[string]any, 0, len(servers))
	embyMap := make(map[string]*embyAgg)
	for _, srv := range servers {
		tplUsers := make([]map[string]string, 0, len(srv.Users))
		for _, u := range srv.Users {
			if u.ID != "" && u.Name != "" {
				tplUsers = append(tplUsers, map[string]string{"id": u.ID, "name": u.Name})
			}
			uname := strings.TrimSpace(u.Name)
			if uname == "" || uname == superuser {
				continue
			}
			agg, ok := embyMap[uname]
			if !ok {
				agg = &embyAgg{
					username:       uname,
					embyID:         u.ID,
					embyServers:    []string{},
					serverAccounts: make(map[string]map[string]any),
				}
				embyMap[uname] = agg
			}
			if !containsString(agg.embyServers, srv.Name) {
				agg.embyServers = append(agg.embyServers, srv.Name)
			}
			if agg.embyID == "" && u.ID != "" {
				agg.embyID = u.ID
			}
			agg.embyIsAdmin = agg.embyIsAdmin || u.IsAdmin
			if len(agg.embyServers) > 1 {
				agg.embyIsDisabled = agg.embyIsDisabled && u.IsDisabled
			} else {
				agg.embyIsDisabled = u.IsDisabled
			}
			agg.hasPassword = agg.hasPassword || u.HasPassword
			enabledFolders := u.EnabledFolders
			if enabledFolders == nil {
				enabledFolders = []string{}
			}
			agg.serverAccounts[srv.Name] = map[string]any{
				"server":                    srv.Name,
				"user_id":                   u.ID,
				"name":                      uname,
				"has_password":              u.HasPassword,
				"is_admin":                  u.IsAdmin,
				"is_disabled":               u.IsDisabled,
				"is_hidden":                 u.IsHidden,
				"enable_all_folders":        u.EnableAllFolders,
				"enabled_folders":           enabledFolders,
				"enable_remote_access":      u.EnableRemoteAccess,
				"enable_downloading":        u.EnableDownloading,
				"enable_video_transcoding":  u.EnableVideoTranscoding,
				"enable_audio_transcoding":  u.EnableAudioTranscoding,
				"simultaneous_stream_limit": u.SimultaneousStreamLimit,
			}
			if u.LastLoginDate != nil && (agg.lastLoginDate == nil || *u.LastLoginDate > *agg.lastLoginDate) {
				v := *u.LastLoginDate
				agg.lastLoginDate = &v
			}
			if u.LastActivityDate != nil && (agg.lastActivityDate == nil || *u.LastActivityDate > *agg.lastActivityDate) {
				v := *u.LastActivityDate
				agg.lastActivityDate = &v
			}
		}
		folders := srv.Folders
		if folders == nil {
			folders = []pluginsdk.EmbyFolder{}
		}
		serverList = append(serverList, map[string]any{
			"name":       srv.Name,
			"user_count": len(srv.Users),
			"folders":    folders,
			"users":      tplUsers,
		})
	}

	mpUsers := make(map[string]pluginsdk.MPUserSummary)
	for _, u := range mpUserList {
		if u.Name != "" && u.Name != superuser && !u.IsSuperuser {
			mpUsers[u.Name] = u
		}
	}

	type subCount struct{ movie, tv, total int }
	subCounts := make(map[string]*subCount)
	for _, sub := range allSubs {
		owner := strings.TrimSpace(sub.Username)
		if owner == "" || owner == superuser {
			continue
		}
		c, ok := subCounts[owner]
		if !ok {
			c = &subCount{}
			subCounts[owner] = c
		}
		if sub.Type == "电影" {
			c.movie++
		} else {
			c.tv++
		}
		c.total++
	}

	approvals := p.loadApprovals(ctx)
	pendingByUser := make(map[string]int)
	pendingApprovalCount := 0
	for _, req := range approvals {
		if req.Status == "pending" {
			pendingApprovalCount++
			owner := strings.TrimSpace(req.Username)
			if owner != "" && owner != superuser {
				pendingByUser[owner]++
			}
		}
	}

	nameSet := make(map[string]struct{})
	for k := range embyMap {
		nameSet[k] = struct{}{}
	}
	for k := range mpUsers {
		nameSet[k] = struct{}{}
	}
	for k := range subCounts {
		nameSet[k] = struct{}{}
	}
	for k := range pendingByUser {
		nameSet[k] = struct{}{}
	}
	allUsernames := make([]string, 0, len(nameSet))
	for k := range nameSet {
		allUsernames = append(allUsernames, k)
	}
	sort.Strings(allUsernames)

	usersPayload := make([]map[string]any, 0, len(allUsernames))
	allowedCount := 0
	totalSubCount := 0

	for _, uname := range allUsernames {
		embyInfo := embyMap[uname]
		mpUser, hasMP := mpUsers[uname]
		sc := subCounts[uname]
		if sc == nil {
			sc = &subCount{}
		}
		isActive := true
		var userID any
		if hasMP {
			isActive = mpUser.IsActive
			userID = mpUser.ID
		}
		embyIsAdmin := false
		embyIsDisabled := false
		hasPassword := false
		embyID := ""
		var embyServers []string
		var serverAccounts map[string]map[string]any
		var lastLogin, lastActivity *string
		if embyInfo != nil {
			embyIsAdmin = embyInfo.embyIsAdmin
			embyIsDisabled = embyInfo.embyIsDisabled
			hasPassword = embyInfo.hasPassword
			embyID = embyInfo.embyID
			embyServers = embyInfo.embyServers
			serverAccounts = embyInfo.serverAccounts
			lastLogin = embyInfo.lastLoginDate
			lastActivity = embyInfo.lastActivityDate
		}
		if embyServers == nil {
			embyServers = []string{}
		}
		if serverAccounts == nil {
			serverAccounts = map[string]map[string]any{}
		}

		accessStatus, accessReason := computeAccessStatus(cfg, uname, isActive, embyIsAdmin, embyIsDisabled, embyServers)
		if accessStatus == "allowed" {
			allowedCount++
		}
		totalSubCount += sc.total

		usersPayload = append(usersPayload, map[string]any{
			"username":           uname,
			"user_id":            userID,
			"registered_in_mp":   hasMP,
			"is_active":          isActive,
			"emby_id":            embyID,
			"emby_servers":       embyServers,
			"emby_is_admin":      embyIsAdmin,
			"emby_is_disabled":   embyIsDisabled,
			"has_password":       hasPassword,
			"server_accounts":    serverAccounts,
			"last_login_date":    lastLogin,
			"last_activity_date": lastActivity,
			"movie_sub_count":    sc.movie,
			"tv_sub_count":       sc.tv,
			"total_sub_count":    sc.total,
			"pending_sub_count":  pendingByUser[uname],
			"in_whitelist":       containsString(cfg.Whitelist, uname),
			"in_blacklist":       containsString(cfg.Blacklist, uname),
			"in_approval_bypass": containsString(cfg.ApprovalBypassUsers, uname),
			"access_status":      accessStatus,
			"access_reason":      accessReason,
		})
	}

	return pluginsdk.OK(map[string]any{
		"config":  cfg,
		"servers": serverList,
		"stats": map[string]any{
			"emby_user_count":        len(embyMap),
			"mp_registered_count":    len(mpUsers),
			"allowed_user_count":     allowedCount,
			"total_subscribe_count":  totalSubCount,
			"pending_approval_count": pendingApprovalCount,
		},
		"users":     usersPayload,
		"approvals": approvals,
	})
}

func (p *EmbyUserManagerPlugin) apiGetEmbyUser(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	userID := strings.TrimSpace(req.Query["user_id"])
	server := strings.TrimSpace(req.Query["server"])
	if userID == "" {
		return pluginsdk.Fail("缺少 user_id 参数")
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return pluginsdk.Fail("宿主客户端未就绪")
	}
	resolved, u, folders, err := host.GetEmbyUser(ctx, server, userID)
	if err != nil || u == nil {
		msg := "未查询到指定的 Emby 用户"
		if err != nil {
			msg = err.Error()
		}
		return pluginsdk.Fail(msg)
	}
	enabledFolders := u.EnabledFolders
	if enabledFolders == nil {
		enabledFolders = []string{}
	}
	if folders == nil {
		folders = []pluginsdk.EmbyFolder{}
	}
	return pluginsdk.OK(map[string]any{
		"server":             resolved,
		"user_id":            firstNonEmptyStr(u.ID, userID),
		"username":           u.Name,
		"has_password":       u.HasPassword,
		"last_login_date":    u.LastLoginDate,
		"last_activity_date": u.LastActivityDate,
		"policy": map[string]any{
			"is_admin":                  u.IsAdmin,
			"is_disabled":               u.IsDisabled,
			"is_hidden":                 u.IsHidden,
			"enable_all_folders":        u.EnableAllFolders,
			"enabled_folders":           enabledFolders,
			"enable_remote_access":      u.EnableRemoteAccess,
			"enable_downloading":        u.EnableDownloading,
			"enable_video_transcoding":  u.EnableVideoTranscoding,
			"enable_audio_transcoding":  u.EnableAudioTranscoding,
			"simultaneous_stream_limit": u.SimultaneousStreamLimit,
		},
		"folders": folders,
	})
}

func (p *EmbyUserManagerPlugin) apiCreateEmbyUser(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil || data == nil {
		return pluginsdk.Fail("请求参数不正确")
	}
	username := strings.TrimSpace(mapString(data, "username"))
	if username == "" {
		return pluginsdk.Fail("用户名不能为空")
	}
	superuser := p.getSuperuser()
	if username == superuser {
		return pluginsdk.Fail(fmt.Sprintf("不允许创建与 MoviePilot 超级管理员 (%s) 同名的账号", superuser))
	}

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return pluginsdk.Fail("宿主客户端未就绪")
	}

	rawPassword := strings.TrimSpace(mapString(data, "password"))
	generatedPassword := rawPassword == ""
	password := rawPassword
	if generatedPassword {
		password = generateURLSafePassword(12)
	}
	policyUpdates := buildPolicyUpdates(data)

	res, err := host.CreateEmbyUser(ctx, pluginsdk.CreateEmbyUserRequest{
		Server:         strings.TrimSpace(mapString(data, "server")),
		Name:           username,
		Password:       password,
		CopyFromUserID: strings.TrimSpace(mapString(data, "copy_from_user_id")),
		PolicyUpdates:  policyUpdates,
	})
	if err != nil || res == nil || !res.Success {
		msg := "创建 Emby 用户失败"
		if err != nil {
			msg = err.Error()
		} else if res != nil && res.Message != "" {
			msg = res.Message
		}
		return pluginsdk.Fail(msg)
	}

	cfg := p.getConfig()
	changed := false
	if mapBool(data, "add_to_whitelist", false) && !containsString(cfg.Whitelist, username) {
		cfg.Whitelist = append(cfg.Whitelist, username)
		changed = true
	}
	if mapBool(data, "add_to_approval_bypass", false) && !containsString(cfg.ApprovalBypassUsers, username) {
		cfg.ApprovalBypassUsers = append(cfg.ApprovalBypassUsers, username)
		changed = true
	}
	if changed {
		_ = p.saveConfigPersist(ctx, cfg)
	}

	createdID := ""
	if res.User != nil {
		createdID = res.User.ID
	}
	return pluginsdk.OK(map[string]any{
		"server":             res.Server,
		"user_id":            createdID,
		"username":           username,
		"password":           password,
		"generated_password": generatedPassword,
	}, fmt.Sprintf("已在 %s 创建 Emby 用户 %s", res.Server, username))
}

func (p *EmbyUserManagerPlugin) apiUpdateEmbyUser(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil || data == nil {
		return pluginsdk.Fail("请求参数不正确")
	}
	server := strings.TrimSpace(mapString(data, "server"))
	userID := strings.TrimSpace(mapString(data, "user_id"))
	oldUsername := strings.TrimSpace(mapString(data, "username"))
	newUsername := strings.TrimSpace(firstNonEmptyStr(mapString(data, "new_username"), oldUsername))
	if userID == "" {
		return pluginsdk.Fail("缺少 Emby 用户 ID")
	}
	superuser := p.getSuperuser()
	if newUsername == superuser {
		return pluginsdk.Fail(fmt.Sprintf("不允许将用户名修改为 MoviePilot 超级管理员 (%s)", superuser))
	}

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return pluginsdk.Fail("宿主客户端未就绪")
	}

	policyUpdates := buildPolicyUpdates(data)
	changePassword := mapBool(data, "change_password", false)
	newPassword := mapString(data, "new_password")
	renamed := newUsername != "" && oldUsername != "" && newUsername != oldUsername

	embyReq := pluginsdk.UpdateEmbyUserRequest{
		Server:         server,
		UserID:         userID,
		ChangePassword: changePassword,
		NewPassword:    newPassword,
		PolicyUpdates:  policyUpdates,
	}
	if renamed {
		embyReq.NewName = newUsername
	}

	if renamed || changePassword || len(policyUpdates) > 0 {
		res, err := host.UpdateEmbyUser(ctx, embyReq)
		if err != nil || (res != nil && !res.Success) {
			msg := "更新 Emby 用户失败"
			if err != nil {
				msg = err.Error()
			} else if res != nil && res.Message != "" {
				msg = res.Message
			}
			return pluginsdk.Fail(msg)
		}
	}

	effectiveUsername := oldUsername
	if renamed {
		// 全表级联迁移：本地 MP user / subscribe / subscribehistory / userconfig + 插件审批单与白黑免审名单
		if err := host.RenameMPUserCascade(ctx, oldUsername, newUsername); err != nil {
			pluginsdk.LogWarn("全表级联迁移本地用户名异常", map[string]any{"old": oldUsername, "new": newUsername, "error": err.Error()})
		}
		p.migratePluginUsername(ctx, oldUsername, newUsername)
		effectiveUsername = newUsername
	}

	if rawActive, exists := data["mp_is_active"]; exists && rawActive != nil && effectiveUsername != "" {
		_ = host.SetMPUserStatus(ctx, effectiveUsername, mapBool(data, "mp_is_active", true))
	}

	return pluginsdk.OK(map[string]any{
		"server":   server,
		"username": effectiveUsername,
	}, fmt.Sprintf("已更新 Emby 用户 %s", firstNonEmptyStr(effectiveUsername, userID)))
}

func (p *EmbyUserManagerPlugin) migratePluginUsername(ctx context.Context, oldName, newName string) {
	p.approvalLock.Lock()
	approvals := p.loadApprovals(ctx)
	changed := false
	for i := range approvals {
		if approvals[i].Username == oldName {
			approvals[i].Username = newName
			changed = true
		}
	}
	if changed {
		p.saveApprovals(ctx, approvals)
	}
	p.approvalLock.Unlock()

	cfg := p.getConfig()
	cfgChanged := false
	if replaceString(&cfg.Whitelist, oldName, newName) {
		cfgChanged = true
	}
	if replaceString(&cfg.Blacklist, oldName, newName) {
		cfgChanged = true
	}
	if replaceString(&cfg.ApprovalBypassUsers, oldName, newName) {
		cfgChanged = true
	}
	if cfgChanged {
		_ = p.saveConfigPersist(ctx, cfg)
	}
}

func (p *EmbyUserManagerPlugin) apiUpdateUserStatus(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil || data == nil {
		return pluginsdk.Fail("请求参数不正确")
	}
	username := strings.TrimSpace(mapString(data, "username"))
	if username == "" || username == p.getSuperuser() {
		return pluginsdk.Fail("非法的用户名")
	}
	isActive := mapBool(data, "is_active", true)
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host != nil {
		if err := host.SetMPUserStatus(ctx, username, isActive); err != nil {
			return pluginsdk.Fail(err.Error())
		}
	}
	label := "已禁用"
	if isActive {
		label = "已启用"
	}
	return pluginsdk.OK(nil, fmt.Sprintf("用户 %s %s", username, label))
}

func (p *EmbyUserManagerPlugin) apiUpdateAccessList(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil || data == nil {
		return pluginsdk.Fail("请求参数不正确")
	}
	username := strings.TrimSpace(mapString(data, "username"))
	listType := strings.ToLower(strings.TrimSpace(mapString(data, "list_type")))
	action := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(mapString(data, "action"), "add")))
	if username == "" || username == p.getSuperuser() {
		return pluginsdk.Fail("非法的用户名")
	}
	if listType != "whitelist" && listType != "blacklist" && listType != "approval_bypass" {
		return pluginsdk.Fail("无效的名单类型")
	}
	if action != "add" && action != "remove" {
		return pluginsdk.Fail("无效的操作类型")
	}

	cfg := p.getConfig()
	var target *[]string
	switch listType {
	case "whitelist":
		target = &cfg.Whitelist
	case "blacklist":
		target = &cfg.Blacklist
	case "approval_bypass":
		target = &cfg.ApprovalBypassUsers
	}
	if action == "add" {
		if !containsString(*target, username) {
			*target = append(*target, username)
		}
	} else {
		*target = removeString(*target, username)
	}
	_ = p.saveConfigPersist(ctx, cfg)
	finalCfg := p.getConfig()
	return pluginsdk.OK(map[string]any{
		"whitelist":             finalCfg.Whitelist,
		"blacklist":             finalCfg.Blacklist,
		"approval_bypass_users": finalCfg.ApprovalBypassUsers,
	}, "名单已更新")
}

func (p *EmbyUserManagerPlugin) apiSaveConfig(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil {
		return pluginsdk.Fail("配置格式不正确")
	}
	next := mergeConfig(p.getConfig(), data)
	if err := p.saveConfigPersist(ctx, next); err != nil {
		return pluginsdk.Fail("保存配置失败：" + err.Error())
	}
	return pluginsdk.OK(p.getConfig(), "策略配置已保存")
}

func (p *EmbyUserManagerPlugin) apiUserSubscribes(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	username := strings.TrimSpace(req.Query["username"])
	if username == "" {
		return pluginsdk.OK([]pluginsdk.SubscribeItem{})
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return pluginsdk.OK([]pluginsdk.SubscribeItem{})
	}
	items, err := host.ListSubscribes(ctx, username)
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	if items == nil {
		items = []pluginsdk.SubscribeItem{}
	}
	return pluginsdk.OK(items)
}

func (p *EmbyUserManagerPlugin) apiDeleteUser(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil || data == nil {
		return pluginsdk.Fail("请求参数不正确")
	}
	username := strings.TrimSpace(mapString(data, "username"))
	if username == "" || username == p.getSuperuser() {
		return pluginsdk.Fail("不允许删除管理员或空用户名")
	}
	if p.isMPSuperuser(ctx, username) {
		return pluginsdk.Fail("不允许删除管理员账号")
	}

	deleteFromEmby := mapBool(data, "delete_from_emby", false)
	deleteMPUser := mapBool(data, "delete_mp_user", true)
	deleteSubscribes := mapBool(data, "delete_subscribes", false)
	targetServers := extractStrings(data["emby_servers"])

	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()

	deletedEmbyServers := make([]string, 0)
	var embyErrors []string
	if deleteFromEmby && host != nil {
		servers, _ := host.ListEmbyServers(ctx)
		for _, srv := range servers {
			if len(targetServers) > 0 && !containsString(targetServers, srv.Name) {
				continue
			}
			for _, u := range srv.Users {
				if u.Name == username && u.ID != "" {
					res, err := host.DeleteEmbyUser(ctx, srv.Name, u.ID)
					if err != nil || (res != nil && !res.Success) {
						msg := "删除失败"
						if err != nil {
							msg = err.Error()
						} else if res != nil && res.Message != "" {
							msg = res.Message
						}
						embyErrors = append(embyErrors, fmt.Sprintf("%s: %s", srv.Name, msg))
					} else {
						deletedEmbyServers = append(deletedEmbyServers, srv.Name)
					}
				}
			}
		}
		if len(embyErrors) > 0 && len(deletedEmbyServers) == 0 {
			return pluginsdk.Fail("删除 Emby 账号失败：" + strings.Join(embyErrors, "；"))
		}
	}

	deletedSubCount := 0
	if deleteSubscribes && host != nil {
		subRes, err := host.DeleteUserSubscribes(ctx, username)
		if err == nil && subRes != nil {
			deletedSubCount = subRes.DeletedCount
			for _, sid := range subRes.DeletedIDs {
				_ = host.EmitEvent(ctx, "subscribe.deleted", map[string]any{
					"subscribe_id": sid,
					"username":     username,
				})
			}
		}
	}

	if deleteSubscribes || deleteMPUser || deleteFromEmby {
		p.approvalLock.Lock()
		approvals := p.loadApprovals(ctx)
		filtered := make([]ApprovalRecord, 0, len(approvals))
		for _, item := range approvals {
			if item.Username != username {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) != len(approvals) {
			p.saveApprovals(ctx, filtered)
		}
		p.approvalLock.Unlock()
	}

	mpDeleted := false
	if deleteMPUser || deleteFromEmby {
		cfg := p.getConfig()
		cfgChanged := false
		if containsString(cfg.Whitelist, username) {
			cfg.Whitelist = removeString(cfg.Whitelist, username)
			cfgChanged = true
		}
		if containsString(cfg.Blacklist, username) {
			cfg.Blacklist = removeString(cfg.Blacklist, username)
			cfgChanged = true
		}
		if containsString(cfg.ApprovalBypassUsers, username) {
			cfg.ApprovalBypassUsers = removeString(cfg.ApprovalBypassUsers, username)
			cfgChanged = true
		}
		if cfgChanged {
			_ = p.saveConfigPersist(ctx, cfg)
		}
		if host != nil {
			if err := host.DeleteMPUser(ctx, username); err == nil {
				mpDeleted = true
			}
		}
	}

	var summary []string
	if len(deletedEmbyServers) > 0 {
		summary = append(summary, fmt.Sprintf("已从 Emby (%s) 删除账号", strings.Join(deletedEmbyServers, "、")))
	}
	if mpDeleted {
		summary = append(summary, "已移除本地 MP 记录")
	}
	if deleteSubscribes {
		summary = append(summary, fmt.Sprintf("清理 %d 条订阅", deletedSubCount))
	}
	if len(summary) == 0 {
		summary = append(summary, "已处理用户 "+username)
	}
	return pluginsdk.OK(map[string]any{
		"deleted_emby_servers": deletedEmbyServers,
		"deleted_subscribes":   deletedSubCount,
	}, fmt.Sprintf("用户 %s：%s", username, strings.Join(summary, "，")))
}

func (p *EmbyUserManagerPlugin) apiListApprovals(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	statusFilter := strings.TrimSpace(req.Query["status"])
	items := p.loadApprovals(ctx)
	if statusFilter != "" && statusFilter != "all" {
		filtered := make([]ApprovalRecord, 0, len(items))
		for _, it := range items {
			if it.Status == statusFilter {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	return pluginsdk.OK(items)
}

func (p *EmbyUserManagerPlugin) apiApprovalAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	var data map[string]any
	if err := req.DecodeJSON(&data); err != nil || data == nil {
		return pluginsdk.Fail("请求参数不正确")
	}
	action := strings.ToLower(strings.TrimSpace(mapString(data, "action")))
	actor := firstNonEmptyStr(req.Actor, p.getSuperuser(), "admin")

	reqIDs := extractStrings(data["request_ids"])
	if len(reqIDs) == 0 {
		if single := strings.TrimSpace(mapString(data, "request_id")); single != "" {
			reqIDs = []string{single}
		}
	}
	if len(reqIDs) == 0 {
		return pluginsdk.Fail("缺少审批单 ID")
	}

	succeeded := 0
	lastMsg := ""
	var errs []string
	for _, rid := range reqIDs {
		ok, msg, _ := p.executeApprovalAction(ctx, rid, action, actor, "", "", "")
		if ok {
			succeeded++
			lastMsg = msg
		} else {
			errs = append(errs, msg)
		}
	}
	if succeeded == 0 {
		return pluginsdk.Fail(firstNonEmptyStr(strings.Join(errs, "；"), "审批操作失败"))
	}
	summaryMsg := lastMsg
	if len(reqIDs) > 1 || len(errs) > 0 {
		summaryMsg = fmt.Sprintf("已处理 %d/%d 条申请", succeeded, len(reqIDs))
		if len(errs) > 0 {
			summaryMsg += fmt.Sprintf("（失败：%s）", strings.Join(errs, "；"))
		}
	}
	return pluginsdk.OK(map[string]any{
		"approvals": p.loadApprovals(ctx),
	}, summaryMsg)
}

func (p *EmbyUserManagerPlugin) apiClearApprovals(ctx context.Context) *pluginsdk.ActionResponse {
	p.approvalLock.Lock()
	items := p.loadApprovals(ctx)
	pendingOnly := make([]ApprovalRecord, 0, len(items))
	for _, it := range items {
		if it.Status == "pending" {
			pendingOnly = append(pendingOnly, it)
		}
	}
	removed := len(items) - len(pendingOnly)
	p.saveApprovals(ctx, pendingOnly)
	p.approvalLock.Unlock()

	return pluginsdk.OK(map[string]any{
		"approvals": pendingOnly,
	}, fmt.Sprintf("已清理 %d 条历史审批记录", removed))
}

// UISchema 返回标准声明式 JSON UI Schema（模式 A 零前端构建 + 模式 B ESM 共用结构）。
func (p *EmbyUserManagerPlugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	cfg := p.getConfig()
	approvals := p.loadApprovals(ctx)
	pending := 0
	for _, a := range approvals {
		if a.Status == "pending" {
			pending++
		}
	}
	modeLabel := map[string]string{
		"all":       "全部允许",
		"whitelist": "白名单模式",
		"blacklist": "黑名单模式",
	}[cfg.AllowMode]
	if modeLabel == "" {
		modeLabel = "全部允许"
	}

	approvalState := "未开启"
	approvalTone := "neutral"
	if cfg.SubscribeApprovalEnabled {
		approvalState = "已开启"
		approvalTone = "info"
	}

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      "EmbyUserManager",
		Title:         "Emby 用户管理与订阅审批",
		Subtitle:      "多实例 Emby 用户 & Policy CRUD · 改名全表级联迁移 · 登录黑白名单 · Telegram 三按钮审批闭环",
		RenderMode:    pluginsdk.RenderModeHybrid,
		ESMEntry:      "/api/v1/plugin/assets/EmbyUserManager/ui/dist/index.mjs",
		KPIs: []pluginsdk.KPICard{
			{ID: "allow_mode", Label: "准入管控模式", Value: modeLabel, Tone: "info"},
			{ID: "approval_state", Label: "求片订阅审批", Value: approvalState, Tone: approvalTone},
			{ID: "pending_approvals", Label: "待审批求片", Value: strconv.Itoa(pending), Unit: "条", Tone: pendingTone(pending)},
			{ID: "bypass_users", Label: "免审名单", Value: strconv.Itoa(len(cfg.ApprovalBypassUsers)), Unit: "人", Tone: "neutral"},
		},
		Tabs: []pluginsdk.UITab{
			{
				ID:    "users",
				Label: "Emby 用户管理",
				Icon:  "users",
				Sections: []pluginsdk.UISection{
					{
						ID:         "users_table",
						Title:      "跨实例 Emby 与本地用户视图",
						Kind:       pluginsdk.SectionKindDataTable,
						DataAction: "/overview",
						DataPath:   "data.users",
						Columns: []pluginsdk.UITableColumn{
							{Key: "username", Label: "用户名", Type: "text"},
							{Key: "emby_servers", Label: "所属 Emby 实例", Type: "tags"},
							{Key: "access_status", Label: "登录准入", Type: "badge"},
							{Key: "access_reason", Label: "准入原因", Type: "text"},
							{Key: "total_sub_count", Label: "活跃订阅", Type: "number", Mono: true},
							{Key: "pending_sub_count", Label: "待审求片", Type: "number", Mono: true},
							{Key: "last_login_date", Label: "最近登录", Type: "datetime", Mono: true},
						},
						EmptyText: "暂无 Emby 用户记录",
					},
				},
			},
			{
				ID:    "approvals",
				Label: "订阅审批队列",
				Icon:  "check-square",
				Badge: strconv.Itoa(pending),
				Sections: []pluginsdk.UISection{
					{
						ID:         "approvals_table",
						Title:      "普通用户求片审批单",
						Kind:       pluginsdk.SectionKindDataTable,
						DataAction: "/approvals",
						DataPath:   "data",
						Actions: []pluginsdk.UIActionButton{
							{
								ID:             "clear_handled",
								Label:          "清理已处理历史",
								Variant:        "ghost",
								Action:         "/approval/clear",
								Method:         "POST",
								ConfirmTitle:   "清理历史审批记录？",
								ConfirmMessage: "仅删除已通过/手动入库/已拒绝的历史单，待审申请保持不动。",
								RefreshAfter:   true,
							},
						},
						Columns: []pluginsdk.UITableColumn{
							{Key: "status", Label: "状态", Type: "badge"},
							{Key: "username", Label: "申请人", Type: "text"},
							{Key: "title", Label: "影片/剧集", Type: "text"},
							{Key: "type", Label: "类型", Type: "badge"},
							{Key: "season", Label: "季", Type: "number", Mono: true},
							{Key: "created_at", Label: "申请时间", Type: "datetime", Mono: true},
							{Key: "handled_by", Label: "操作人", Type: "text"},
						},
						EmptyText: "当前无订阅审批记录",
					},
				},
			},
			{
				ID:    "policy",
				Label: "登录准入与审批策略",
				Icon:  "shield",
				Sections: []pluginsdk.UISection{
					{
						ID:           "policy_form",
						Title:        "准入拦截与求片审批配置",
						Kind:         pluginsdk.SectionKindForm,
						DataAction:   "/config",
						DataPath:     "data",
						SubmitAction: "/config",
						SubmitMethod: "POST",
						Fields: []pluginsdk.UIFormField{
							{Key: "enabled", Label: "启用 Emby 登录准入拦截", Type: "boolean", Default: true},
							{
								Key: "allow_mode", Label: "准入模式", Type: "select", Default: "all",
								Options: []pluginsdk.UIOption{
									{Label: "全部允许", Value: "all"},
									{Label: "仅白名单允许", Value: "whitelist"},
									{Label: "黑名单禁止", Value: "blacklist"},
								},
							},
							{Key: "allow_emby_admin", Label: "允许 Emby 管理员作为普通用户登录", Type: "boolean", Default: true},
							{Key: "allowed_servers", Label: "允许登录的 Emby 服务器", Type: "tags", ColSpan: 2},
							{Key: "whitelist", Label: "登录白名单", Type: "tags", ColSpan: 2},
							{Key: "blacklist", Label: "登录黑名单", Type: "tags", ColSpan: 2},
							{Key: "subscribe_approval_enabled", Label: "开启普通用户求片订阅审批", Type: "boolean", Default: false},
							{Key: "approval_notify_telegram", Label: "求片推送 Telegram 带海报三按钮审批卡片", Type: "boolean", Default: true},
							{Key: "approval_tg_chat_id", Label: "指定 Telegram 审批 Chat ID（留空走默认通知）", Type: "text"},
							{Key: "approval_bypass_users", Label: "免审直通用户名单", Type: "tags", ColSpan: 2},
						},
					},
					{
						ID:       "plugin_logs",
						Title:    "插件实时日志",
						Kind:     pluginsdk.SectionKindLogStream,
						LogScope: "plugin:EmbyUserManager",
					},
				},
			},
		},
	}, nil
}

// ---------------- 内部辅助函数 ----------------

func pendingTone(n int) string {
	if n > 0 {
		return "warning"
	}
	return "success"
}

func (p *EmbyUserManagerPlugin) isEmbyUserAdmin(ctx context.Context, serviceName, username string) bool {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return false
	}
	servers, err := host.ListEmbyServers(ctx)
	if err != nil {
		return false
	}
	for _, srv := range servers {
		if serviceName != "" && srv.Name != serviceName {
			continue
		}
		for _, u := range srv.Users {
			if u.Name == username && u.IsAdmin {
				return true
			}
		}
	}
	return false
}

func (p *EmbyUserManagerPlugin) isMPSuperuser(ctx context.Context, username string) bool {
	if username == "" {
		return false
	}
	if username == p.getSuperuser() {
		return true
	}
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return false
	}
	users, err := host.ListMPUsers(ctx)
	if err != nil {
		return false
	}
	for _, u := range users {
		if u.Name == username && u.IsSuperuser {
			return true
		}
	}
	return false
}

func computeAccessStatus(cfg Config, username string, isActive, embyIsAdmin, embyIsDisabled bool, embyServers []string) (string, string) {
	if !isActive {
		return "disabled", "已在 MoviePilot 中禁用"
	}
	if embyIsDisabled {
		return "disabled", "在 Emby 媒体服务器中已被禁用"
	}
	if !cfg.Enabled {
		return "allowed", "准入管控未开启（默认允许）"
	}
	if len(cfg.AllowedServers) > 0 && len(embyServers) > 0 {
		ok := false
		for _, srv := range embyServers {
			if containsString(cfg.AllowedServers, srv) {
				ok = true
				break
			}
		}
		if !ok {
			return "blocked", "所属 Emby 服务器未开放登录"
		}
	}
	if !cfg.AllowEmbyAdmin && embyIsAdmin {
		return "blocked", "已禁止 Emby 管理员账号登录"
	}
	if cfg.AllowMode == "whitelist" {
		if containsString(cfg.Whitelist, username) {
			return "allowed", "白名单允许登录"
		}
		return "blocked", "不在登录白名单中"
	}
	if cfg.AllowMode == "blacklist" {
		if containsString(cfg.Blacklist, username) {
			return "blocked", "已在登录黑名单中"
		}
		return "allowed", "允许登录"
	}
	return "allowed", "允许登录"
}

func buildPolicyUpdates(payload map[string]any) map[string]any {
	raw := payload
	if sub, ok := payload["policy"].(map[string]any); ok && sub != nil {
		raw = sub
	}
	policy := make(map[string]any)
	boolPairs := [][2]string{
		{"is_admin", "IsAdministrator"},
		{"IsAdministrator", "IsAdministrator"},
		{"is_disabled", "IsDisabled"},
		{"IsDisabled", "IsDisabled"},
		{"is_hidden", "IsHidden"},
		{"IsHidden", "IsHidden"},
		{"enable_all_folders", "EnableAllFolders"},
		{"EnableAllFolders", "EnableAllFolders"},
		{"enable_remote_access", "EnableRemoteAccess"},
		{"EnableRemoteAccess", "EnableRemoteAccess"},
		{"enable_downloading", "EnableContentDownloading"},
		{"EnableContentDownloading", "EnableContentDownloading"},
		{"enable_video_transcoding", "EnableVideoPlaybackTranscoding"},
		{"EnableVideoPlaybackTranscoding", "EnableVideoPlaybackTranscoding"},
		{"enable_audio_transcoding", "EnableAudioPlaybackTranscoding"},
		{"EnableAudioPlaybackTranscoding", "EnableAudioPlaybackTranscoding"},
	}
	for _, pair := range boolPairs {
		if v, exists := raw[pair[0]]; exists && v != nil {
			policy[pair[1]] = toBool(v)
		}
	}
	for _, key := range []string{"enabled_folders", "EnabledFolders"} {
		if v, exists := raw[key]; exists && v != nil {
			policy["EnabledFolders"] = extractStrings(v)
		}
	}
	for _, key := range []string{"simultaneous_stream_limit", "SimultaneousStreamLimit"} {
		if v, exists := raw[key]; exists && v != nil {
			if n := safeIntPtr(v); n != nil {
				val := *n
				if val < 0 {
					val = 0
				}
				policy["SimultaneousStreamLimit"] = val
			}
		}
	}
	return policy
}

func generateURLSafePassword(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func normalizeConfig(c Config) Config {
	mode := strings.ToLower(strings.TrimSpace(c.AllowMode))
	if mode != "whitelist" && mode != "blacklist" {
		mode = "all"
	}
	c.AllowMode = mode
	c.Whitelist = dedupStrings(c.Whitelist)
	c.Blacklist = dedupStrings(c.Blacklist)
	c.AllowedServers = dedupStrings(c.AllowedServers)
	c.ApprovalBypassUsers = dedupStrings(c.ApprovalBypassUsers)
	c.ApprovalTGChatID = strings.TrimSpace(c.ApprovalTGChatID)
	return c
}

func mergeConfig(base Config, raw map[string]any) Config {
	if len(raw) == 0 {
		return normalizeConfig(base)
	}
	merged := configToMap(base)
	for k, v := range raw {
		switch k {
		case "whitelist", "blacklist", "allowed_servers", "approval_bypass_users":
			merged[k] = extractStrings(v)
		default:
			merged[k] = v
		}
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return normalizeConfig(base)
	}
	var out Config
	if err := json.Unmarshal(b, &out); err != nil {
		return normalizeConfig(base)
	}
	return normalizeConfig(out)
}

func configToMap(cfg Config) map[string]any {
	b, _ := json.Marshal(cfg)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func dedupStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		v := strings.TrimSpace(s)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func extractStrings(v any) []string {
	if v == nil {
		return []string{}
	}
	switch x := v.(type) {
	case string:
		r := strings.NewReplacer("\n", ",", "，", ",")
		return dedupStrings(strings.Split(r.Replace(x), ","))
	case []string:
		return dedupStrings(x)
	case []any:
		raw := make([]string, 0, len(x))
		for _, it := range x {
			if it != nil {
				raw = append(raw, fmt.Sprintf("%v", it))
			}
		}
		return dedupStrings(raw)
	default:
		return []string{}
	}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func removeString(list []string, target string) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if item != target {
			out = append(out, item)
		}
	}
	return out
}

func replaceString(list *[]string, oldVal, newVal string) bool {
	changed := false
	for i, item := range *list {
		if item == oldVal {
			(*list)[i] = newVal
			changed = true
		}
	}
	if changed {
		*list = dedupStrings(*list)
	}
	return changed
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func mapBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	return toBool(v)
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "0" && s != "false" && s != "no" && s != "off" && s != "否"
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstNonEmptyAny(vals ...any) any {
	for _, v := range vals {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			continue
		}
		return v
	}
	return nil
}

func intVal(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
