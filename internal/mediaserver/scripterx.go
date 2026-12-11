package mediaserver

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

const (
	// ScripterXPluginID 为 Emby ScripterX 插件标准 GUID。
	ScripterXPluginID = "f11d0c04-e2b1-6445-ae12-b6f2e4c6b2de"

	// 固定合法 UUID，用于幂等更新/卸载本系统写入的两条 onMediaItemRemoved 动作，
	// 严格不覆盖、不干扰用户 Emby 中已存在的 Muvyo 或其他第三方动作。
	scripterXActionIDMovieSeries   = "6d706e65-6f31-4000-8000-000000000001"
	scripterXActionIDSeasonEpisode = "6d706e65-6f31-4000-8000-000000000002"
	scripterXActionMarker          = "mp_sync_del=1"
)

// ScripterXServerStatus 描述单台 Emby 实例上的 Scripter-X 插件与回调配置状态。
type ScripterXServerStatus struct {
	ServerName         string `json:"server_name"`
	Host               string `json:"host"`
	Reachable          bool   `json:"reachable"`
	Installed          bool   `json:"installed"`
	PluginID           string `json:"plugin_id,omitempty"`
	PluginVersion      string `json:"plugin_version,omitempty"`
	PluginEnabled      bool   `json:"plugin_enabled"`
	RemoveEventEnabled bool   `json:"remove_event_enabled"`
	Configured         bool   `json:"configured"`
	ManagedActionCount int    `json:"managed_action_count"`
	OtherActionCount   int    `json:"other_action_count"`
	CallbackBaseURL    string `json:"callback_base_url,omitempty"`
	Error              string `json:"error,omitempty"`
}

// FindScripterXPlugin 在 Emby 已安装插件中查找 Emby ScripterX（先匹配标准 GUID，再按名称模糊匹配）。
func FindScripterXPlugin(plugins []EmbyPluginInfo) *EmbyPluginInfo {
	for i := range plugins {
		if strings.EqualFold(strings.TrimSpace(plugins[i].ID), ScripterXPluginID) {
			return &plugins[i]
		}
	}
	for i := range plugins {
		if strings.Contains(strings.ToLower(plugins[i].Name), "scripterx") {
			return &plugins[i]
		}
	}
	return nil
}

func isManagedScripterXAction(act map[string]any) bool {
	if act == nil {
		return false
	}
	aid, _ := act["ActionID"].(string)
	if strings.EqualFold(aid, scripterXActionIDMovieSeries) || strings.EqualFold(aid, scripterXActionIDSeasonEpisode) {
		return true
	}
	script, _ := act["Script"].(string)
	return strings.Contains(script, "/api/v1/webhook") && strings.Contains(script, scripterXActionMarker)
}

func extractBaseURLFromScript(script string) string {
	idx := strings.Index(script, "/api/v1/webhook")
	if idx <= 0 {
		return ""
	}
	return strings.TrimRight(script[:idx], "/")
}

func buildScripterXConditions(firstType, secondType string) []map[string]any {
	return []map[string]any{
		{"Type": "Token", "TokenID": "%item.type%", "TokenGroup": "Item"},
		{"Type": "Operator", "Operator": "Equals", "Value": "Equals"},
		{"Type": "Operator", "Operator": "TEXTVALUE", "Value": firstType},
		{"Type": "Operator", "Operator": "OR", "Value": "OR"},
		{"Type": "Token", "TokenID": "%item.type%", "TokenGroup": "Item"},
		{"Type": "Operator", "Operator": "Equals", "Value": "Equals"},
		{"Type": "Operator", "Operator": "TEXTVALUE", "Value": secondType},
	}
}

// BuildScripterXWebhookURLs 构造标准的两条 Emby ScripterX onMediaItemRemoved web:get 回调 URL。
func BuildScripterXWebhookURLs(callbackBaseURL, apiToken, serverName string) (movieSeriesURL, seasonEpisodeURL string) {
	base := strings.TrimRight(strings.TrimSpace(callbackBaseURL), "/")
	prefix := base + "/api/v1/webhook?"
	var common []string
	if tok := strings.TrimSpace(apiToken); tok != "" {
		common = append(common, "token="+url.QueryEscape(tok))
	}
	if srv := strings.TrimSpace(serverName); srv != "" {
		common = append(common, "source="+url.QueryEscape(srv))
	}
	common = append(common, "Event=media_del", scripterXActionMarker)
	head := prefix + strings.Join(common, "&")

	movieSeriesURL = head + "&item_type=%item.type%&item_name=%item.name%&item_path=%item.path%&tmdb_id=%item.meta.tmdb%&item_isvirtual=%item.isvirtual%&year=%item.productionyear%"
	seasonEpisodeURL = head + "&item_type=%item.type%&item_name=%series.name%&item_path=%item.path%&tmdb_id=%series.meta.tmdb%&season_id=%season.number%&episode_id=%episode.number%&item_isvirtual=%item.isvirtual%&year=%item.productionyear%"
	return movieSeriesURL, seasonEpisodeURL
}

func buildManagedScripterXActions(callbackBaseURL, apiToken, serverName string) []map[string]any {
	msURL, seURL := BuildScripterXWebhookURLs(callbackBaseURL, apiToken, serverName)
	return []map[string]any{
		{
			"ActionID":      scripterXActionIDMovieSeries,
			"Enabled":       true,
			"ActionType":    "onMediaItemRemoved",
			"Interpreter":   "web:get",
			"Script":        msURL,
			"Parameters":    "",
			"MacroCommands": []any{},
			"Conditions":    buildScripterXConditions("Movie", "Series"),
			"CmdParameters": []any{},
		},
		{
			"ActionID":      scripterXActionIDSeasonEpisode,
			"Enabled":       true,
			"ActionType":    "onMediaItemRemoved",
			"Interpreter":   "web:get",
			"Script":        seURL,
			"Parameters":    "",
			"MacroCommands": []any{},
			"Conditions":    buildScripterXConditions("Season", "Episode"),
			"CmdParameters": []any{},
		},
	}
}

// InspectScripterX 只读检测指定 Emby 实例上的 Scripter-X 安装与配置状态。
func InspectScripterX(ctx context.Context, cli *EmbyJellyfinClient) ScripterXServerStatus {
	st := ScripterXServerStatus{
		ServerName: cli.Config().Name,
		Host:       cli.Config().Host,
	}
	plugins, err := cli.ListPlugins(ctx)
	if err != nil {
		st.Error = fmt.Sprintf("连接 Emby 失败: %v", err)
		return st
	}
	st.Reachable = true
	plug := FindScripterXPlugin(plugins)
	if plug == nil {
		return st
	}
	st.Installed = true
	st.PluginID = plug.ID
	st.PluginVersion = plug.Version

	cfg, err := cli.GetPluginConfiguration(ctx, plug.ID)
	if err != nil {
		st.Error = fmt.Sprintf("读取 ScripterX 配置失败: %v", err)
		return st
	}
	if opts, ok := cfg["PluginOptions"].(map[string]any); ok {
		st.PluginEnabled, _ = opts["Enabled"].(bool)
		st.RemoveEventEnabled, _ = opts["onMediaItemRemoved_Enabled"].(bool)
	}
	if rawActions, ok := cfg["Actions_onMediaItemRemoved"].([]any); ok {
		for _, item := range rawActions {
			act, isMap := item.(map[string]any)
			if !isMap {
				continue
			}
			if isManagedScripterXAction(act) {
				st.ManagedActionCount++
				if st.CallbackBaseURL == "" {
					if sc, ok := act["Script"].(string); ok {
						st.CallbackBaseURL = extractBaseURLFromScript(sc)
					}
				}
			} else {
				st.OtherActionCount++
			}
		}
	}
	st.Configured = st.PluginEnabled && st.RemoveEventEnabled && st.ManagedActionCount >= 2
	return st
}

// SetupScripterX 一键向指定 Emby 实例的 Scripter-X 幂等下发 2 条同步删除动作（严格保留其他第三方动作）。
func SetupScripterX(ctx context.Context, cli *EmbyJellyfinClient, callbackBaseURL, apiToken string) (ScripterXServerStatus, error) {
	base := strings.TrimRight(strings.TrimSpace(callbackBaseURL), "/")
	if base == "" || (!strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://")) {
		return ScripterXServerStatus{ServerName: cli.Config().Name, Host: cli.Config().Host}, fmt.Errorf("回调地址必须以 http:// 或 https:// 开头")
	}

	plugins, err := cli.ListPlugins(ctx)
	if err != nil {
		return ScripterXServerStatus{ServerName: cli.Config().Name, Host: cli.Config().Host, Error: err.Error()}, fmt.Errorf("连接 Emby 失败: %w", err)
	}
	plug := FindScripterXPlugin(plugins)
	if plug == nil {
		return ScripterXServerStatus{
			ServerName: cli.Config().Name,
			Host:       cli.Config().Host,
			Reachable:  true,
		}, fmt.Errorf("Emby [%s] 未安装 Emby ScripterX 插件，请先在 Emby 插件目录安装并重启 Emby", cli.Config().Name)
	}

	cfg, err := cli.GetPluginConfiguration(ctx, plug.ID)
	if err != nil {
		return ScripterXServerStatus{
			ServerName:    cli.Config().Name,
			Host:          cli.Config().Host,
			Reachable:     true,
			Installed:     true,
			PluginID:      plug.ID,
			PluginVersion: plug.Version,
		}, fmt.Errorf("读取 ScripterX 当前配置失败: %w", err)
	}

	opts, ok := cfg["PluginOptions"].(map[string]any)
	if !ok || opts == nil {
		opts = make(map[string]any)
	}
	opts["Enabled"] = true
	opts["onMediaItemRemoved_Enabled"] = true
	cfg["PluginOptions"] = opts

	// 保留所有非本系统动作，幂等替换本系统的 2 条 Movie/Series & Season/Episode 动作
	preserved := make([]any, 0)
	if rawActions, ok := cfg["Actions_onMediaItemRemoved"].([]any); ok {
		for _, item := range rawActions {
			if act, isMap := item.(map[string]any); isMap && isManagedScripterXAction(act) {
				continue
			}
			preserved = append(preserved, item)
		}
	}
	for _, act := range buildManagedScripterXActions(base, apiToken, cli.Config().Name) {
		preserved = append(preserved, act)
	}
	cfg["Actions_onMediaItemRemoved"] = preserved

	if err := cli.UpdatePluginConfiguration(ctx, plug.ID, cfg); err != nil {
		return ScripterXServerStatus{
			ServerName:    cli.Config().Name,
			Host:          cli.Config().Host,
			Reachable:     true,
			Installed:     true,
			PluginID:      plug.ID,
			PluginVersion: plug.Version,
		}, fmt.Errorf("写入 ScripterX 配置失败: %w", err)
	}
	return InspectScripterX(ctx, cli), nil
}

// RemoveScripterX 安全移除本系统写入 Scripter-X 的同步删除动作，严禁影响其他第三方动作。
func RemoveScripterX(ctx context.Context, cli *EmbyJellyfinClient) (ScripterXServerStatus, error) {
	plugins, err := cli.ListPlugins(ctx)
	if err != nil {
		return ScripterXServerStatus{ServerName: cli.Config().Name, Host: cli.Config().Host, Error: err.Error()}, fmt.Errorf("连接 Emby 失败: %w", err)
	}
	plug := FindScripterXPlugin(plugins)
	if plug == nil {
		return ScripterXServerStatus{ServerName: cli.Config().Name, Host: cli.Config().Host, Reachable: true}, nil
	}
	cfg, err := cli.GetPluginConfiguration(ctx, plug.ID)
	if err != nil {
		return ScripterXServerStatus{}, fmt.Errorf("读取 ScripterX 配置失败: %w", err)
	}
	preserved := make([]any, 0)
	if rawActions, ok := cfg["Actions_onMediaItemRemoved"].([]any); ok {
		for _, item := range rawActions {
			if act, isMap := item.(map[string]any); isMap && isManagedScripterXAction(act) {
				continue
			}
			preserved = append(preserved, item)
		}
	}
	cfg["Actions_onMediaItemRemoved"] = preserved
	if err := cli.UpdatePluginConfiguration(ctx, plug.ID, cfg); err != nil {
		return ScripterXServerStatus{}, fmt.Errorf("移除 ScripterX 动作失败: %w", err)
	}
	return InspectScripterX(ctx, cli), nil
}
