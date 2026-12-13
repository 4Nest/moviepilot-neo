package mediaserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// DeleteActionCallback 由 L4 装配实际删除本地 STRM 与可选删除 115 云端文件的执行回调。
type DeleteActionCallback func(ctx context.Context, rec *DeleteConfirmRecord, deleteCloud bool) error

// SyncDeleteMode 定义收到 Emby 删片事件后的处理模式。
const (
	SyncDeleteModeConfirm  = "confirm"   // 写入待确认列表 + TG 三按钮审批（默认最安全）
	SyncDeleteModeAutoStrm = "auto_strm" // 自动安全删除本地 STRM，保留 115 云端与外挂字幕
	SyncDeleteModeAutoBoth = "auto_both" // 自动同步删除本地 STRM 与 115 云端源文件
)

// SyncDeletePolicy 定义同步删除策略（支持运行期热更新）。
type SyncDeletePolicy struct {
	Enabled        bool   `json:"enabled"`
	Mode           string `json:"mode"`             // confirm | auto_strm | auto_both
	NotifyTelegram bool   `json:"notify_telegram"`  // 是否发送 TG 通知
	SkipVirtual    bool   `json:"skip_virtual"`     // 是否自动忽略 Emby 虚拟占位条目 (item_isvirtual=true)
	EmbyPathPrefix string `json:"emby_path_prefix"` // 可选：Emby 内部 STRM 根路径前缀（如 /media/strm）
	LocalStrmRoot  string `json:"local_strm_root"`  // 本机 STRM 输出根目录（用于前缀映射）
}

// NormalizeSyncDeleteMode 规范化同步删除模式，未知值回退到 confirm。
func NormalizeSyncDeleteMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case SyncDeleteModeAutoStrm:
		return SyncDeleteModeAutoStrm
	case SyncDeleteModeAutoBoth:
		return SyncDeleteModeAutoBoth
	default:
		return SyncDeleteModeConfirm
	}
}

// WebhookProcessor 统一解析 Emby / Jellyfin / Plex Webhook（支持 POST JSON、POST Form 与 GET 未编码 +/& 兼容），
// 并按 SyncDeletePolicy 驱动 Emby 同步删除（待确认审批 / 自动仅删 STRM / 自动同步删云端）。
type WebhookProcessor struct {
	mu                   sync.RWMutex
	policy               SyncDeletePolicy
	policyConfigured     bool
	DeleteConfirmEnabled bool // 兼容旧字段；调用 SetSyncDeletePolicy 后以 policy 为准
	ConfirmStore         DeleteConfirmStore
	StrmStore            domain.StrmMetaStore
	FindStrmsByPrefix    func(ctx context.Context, pathPrefix string) ([]domain.StrmRecord, error)
	Notifier             domain.NotificationSender
	Publisher            domain.EventPublisher
	OnExecuteDelete      DeleteActionCallback
	Logger               *slog.Logger
}

// SetSyncDeletePolicy 线程安全地热更新同步删除策略。
func (p *WebhookProcessor) SetSyncDeletePolicy(pol SyncDeletePolicy) {
	if p == nil {
		return
	}
	pol.Mode = NormalizeSyncDeleteMode(pol.Mode)
	pol.EmbyPathPrefix = strings.TrimRight(strings.TrimSpace(pol.EmbyPathPrefix), "/")
	pol.LocalStrmRoot = strings.TrimRight(strings.TrimSpace(pol.LocalStrmRoot), "/")
	p.mu.Lock()
	p.policy = pol
	p.policyConfigured = true
	p.DeleteConfirmEnabled = pol.Enabled
	p.mu.Unlock()
}

// GetSyncDeletePolicy 返回当前生效的同步删除策略（未显式设置时平滑兼容 DeleteConfirmEnabled）。
func (p *WebhookProcessor) GetSyncDeletePolicy() SyncDeletePolicy {
	if p == nil {
		return SyncDeletePolicy{Enabled: true, Mode: SyncDeleteModeConfirm, NotifyTelegram: true, SkipVirtual: true}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.policyConfigured {
		return p.policy
	}
	return SyncDeletePolicy{
		Enabled:        p.DeleteConfirmEnabled,
		Mode:           SyncDeleteModeConfirm,
		NotifyTelegram: true,
		SkipVirtual:    true,
	}
}

// ParseHTTPWebhook 解析 Emby / Jellyfin HTTP Webhook 请求：
// - POST application/json：直接解析 JSON 正文；
// - POST multipart/form-data 或 x-www-form-urlencoded：提取 data 字段 JSON；
// - GET 请求：按已知键名边界无损解析 RawQuery，绝不把片名/路径里的 '+' 变空格、绝不被 '&' 截断！
func ParseHTTPWebhook(r *http.Request) (*WebhookEvent, error) {
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	if r.Method == http.MethodGet {
		ev, err := ParseEmbyGetRawQuery(r.URL.RawQuery)
		if err != nil {
			return nil, err
		}
		if ev != nil && source != "" {
			ev.ServerName = source
		}
		return ev, nil
	}

	ct := strings.ToLower(r.Header.Get("Content-Type"))

	// POST multipart/form-data：使用 MultipartReader 流式逐 part 读取，
	// 跳过 Plex >2MB thumb 等大二进制 part，同时兼容 Emby 4.8 带 filename 的文件型 data part。
	if strings.Contains(ct, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			return nil, err
		}
		const maxJSONPartBytes = 2 << 20
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			name := strings.ToLower(strings.TrimSpace(part.FormName()))
			if name == "data" || name == "payload" {
				partData, rerr := io.ReadAll(io.LimitReader(part, maxJSONPartBytes+1))
				_ = part.Close()
				if rerr != nil {
					return nil, rerr
				}
				if len(partData) > maxJSONPartBytes {
					return nil, fmt.Errorf("webhook %s 字段超过 2MB 上限", name)
				}
				if len(strings.TrimSpace(string(partData))) > 0 {
					return parseWebhookJSON(partData, source)
				}
				continue
			}
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
		}
		if r.URL.RawQuery != "" {
			ev, err := ParseEmbyGetRawQuery(r.URL.RawQuery)
			if err == nil && ev != nil && source != "" {
				ev.ServerName = source
			}
			return ev, err
		}
		return nil, nil
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return nil, err
	}

	// POST x-www-form-urlencoded 中的 data=<json> 或 payload=<json>
	if strings.Contains(ct, "application/x-www-form-urlencoded") {
		if vals, err := url.ParseQuery(string(body)); err == nil {
			if data := vals.Get("data"); data != "" {
				return parseWebhookJSON([]byte(data), source)
			}
			if payload := vals.Get("payload"); payload != "" {
				return parseWebhookJSON([]byte(payload), source)
			}
		}
	}
	// 默认按 POST JSON 解析
	if len(strings.TrimSpace(string(body))) > 0 {
		return parseWebhookJSON(body, source)
	}
	// 若 POST 空正文但携带 query 参数，兼容回退 GET 解析
	if r.URL.RawQuery != "" {
		ev, err := ParseEmbyGetRawQuery(r.URL.RawQuery)
		if err == nil && ev != nil && source != "" {
			ev.ServerName = source
		}
		return ev, err
	}
	return nil, nil
}

// ParseEmbyGetRawQuery 无损解析 Emby GET Webhook RawQuery，
// 完整保留未编码 '+'（如 Disney+ / HDR10+）与路径/片名中的裸 '&'（如 Fast & Furious）。
func ParseEmbyGetRawQuery(rawQuery string) (*WebhookEvent, error) {
	if strings.TrimSpace(rawQuery) == "" {
		return nil, nil
	}
	knownKeys := map[string]bool{
		"token": true, "apikey": true, "source": true, "slug": true, "server": true,
		"event": true, "item_id": true, "itemid": true,
		"item_name": true, "itemname": true, "name": true,
		"item_path": true, "itempath": true, "path": true,
		"item_type": true, "itemtype": true, "media_type": true,
		"item_isvirtual": true, "year": true, "season_id": true, "episode_id": true, "mp_sync_del": true,
		"tmdb_id": true, "tmdbid": true, "user_name": true, "username": true,
		"server_name": true, "servername": true, "client": true,
		"device_name": true, "data": true,
	}

	rawMap := make(map[string]string)
	segments := strings.Split(rawQuery, "&")
	var currentKey string
	for _, seg := range segments {
		if eq := strings.IndexByte(seg, '='); eq > 0 {
			lk := strings.ToLower(seg[:eq])
			if knownKeys[lk] {
				currentKey = lk
				rawMap[currentKey] = seg[eq+1:]
				continue
			}
		}
		if currentKey != "" {
			rawMap[currentKey] += "&" + seg
		}
	}

	decodePreservingPlus := func(v string) string {
		if p, err := url.PathUnescape(v); err == nil {
			return p
		}
		return v
	}

	// 若 GET 携带 data=<json>
	if rawData, ok := rawMap["data"]; ok && strings.TrimSpace(rawData) != "" {
		decoded := decodePreservingPlus(rawData)
		return parseWebhookJSON([]byte(decoded), decodePreservingPlus(rawMap["source"]))
	}

	eventName := decodePreservingPlus(rawMap["event"])
	if eventName == "" {
		return nil, nil
	}
	itemName := firstNonEmpty(
		decodePreservingPlus(rawMap["item_name"]),
		decodePreservingPlus(rawMap["itemname"]),
		decodePreservingPlus(rawMap["name"]),
	)
	itemPath := firstNonEmpty(
		decodePreservingPlus(rawMap["item_path"]),
		decodePreservingPlus(rawMap["itempath"]),
		decodePreservingPlus(rawMap["path"]),
	)
	itemID := firstNonEmpty(
		decodePreservingPlus(rawMap["item_id"]),
		decodePreservingPlus(rawMap["itemid"]),
	)
	serverName := firstNonEmpty(
		decodePreservingPlus(rawMap["source"]),
		decodePreservingPlus(rawMap["server"]),
		decodePreservingPlus(rawMap["server_name"]),
		decodePreservingPlus(rawMap["servername"]),
		decodePreservingPlus(rawMap["slug"]),
	)

	rawAny := make(map[string]any, len(rawMap))
	for k, v := range rawMap {
		if k == "token" || k == "apikey" {
			continue // 绝不留存明文鉴权 token
		}
		rawAny[k] = decodePreservingPlus(v)
	}
	return &WebhookEvent{
		Channel:    ServerTypeEmby,
		ServerName: serverName,
		Event:      eventName,
		ItemID:     itemID,
		ItemName:   itemName,
		ItemPath:   itemPath,
		ItemType:   firstNonEmpty(decodePreservingPlus(rawMap["item_type"]), decodePreservingPlus(rawMap["itemtype"])),
		MediaType:  decodePreservingPlus(rawMap["media_type"]),
		TMDBID:     firstNonEmpty(decodePreservingPlus(rawMap["tmdb_id"]), decodePreservingPlus(rawMap["tmdbid"])),
		UserName:   firstNonEmpty(decodePreservingPlus(rawMap["user_name"]), decodePreservingPlus(rawMap["username"])),
		Client:     decodePreservingPlus(rawMap["client"]),
		DeviceName: decodePreservingPlus(rawMap["device_name"]),
		Raw:        rawAny,
	}, nil
}

func parseWebhookJSON(raw []byte, source string) (*WebhookEvent, error) {
	var msg map[string]any
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, err
	}
	if len(msg) == 0 {
		return nil, nil
	}

	// Jellyfin 格式（NotificationType）
	if nt, ok := msg["NotificationType"].(string); ok && nt != "" {
		itemName := strFromMap(msg, "Name")
		seriesName := strFromMap(msg, "SeriesName")
		mediaType := strFromMap(msg, "ItemType")
		if seriesName != "" {
			if itemName == "" {
				itemName = seriesName
			} else if strings.EqualFold(mediaType, "Episode") && !strings.HasPrefix(itemName, seriesName) {
				itemName = fmt.Sprintf("%s %s", seriesName, itemName)
			}
		}
		ev := &WebhookEvent{
			Channel:    ServerTypeJellyfin,
			ServerName: firstNonEmpty(source, strFromMap(msg, "ServerName")),
			Event:      nt,
			ItemID:     strFromMap(msg, "ItemId"),
			ItemName:   itemName,
			MediaType:  mediaType,
			ItemPath:   firstNonEmpty(strFromMap(msg, "ItemPath"), strFromMap(msg, "Path"), strFromMap(msg, "FilePath")),
			TMDBID:     firstNonEmpty(lookupProviderIDAny(msg, "Provider_tmdb"), strFromMap(msg, "Provider_tmdb")),
			SeriesID:   firstNonEmpty(strFromMap(msg, "SeriesId"), strFromMap(msg, "SeriesID")),
			SeasonID:   firstNonEmpty(strFromMap(msg, "SeasonNumber"), strFromMap(msg, "SeasonNumber00"), strFromMap(msg, "SeasonId")),
			EpisodeID:  firstNonEmpty(strFromMap(msg, "EpisodeNumber"), strFromMap(msg, "EpisodeNumber00"), strFromMap(msg, "EpisodeId")),
			UserName:   strFromMap(msg, "NotificationUsername"),
			Client:     strFromMap(msg, "ClientName"),
			DeviceName: strFromMap(msg, "DeviceName"),
			Raw:        msg,
		}
		if ev.MediaType == "Episode" || ev.MediaType == "Series" || ev.MediaType == "Season" {
			ev.ItemType = "TV"
		} else {
			ev.ItemType = "MOV"
		}
		return ev, nil
	}

	// Emby 4.x 格式（Event + Item + Server + User + Session）
	if eventType, ok := msg["Event"].(string); ok && eventType != "" {
		ev := &WebhookEvent{
			Channel:    ServerTypeEmby,
			ServerName: source,
			Event:      eventType,
			Raw:        msg,
		}
		if srv, ok := msg["Server"].(map[string]any); ok && ev.ServerName == "" {
			ev.ServerName = strFromMap(srv, "Name")
		}
		if usr, ok := msg["User"].(map[string]any); ok {
			ev.UserName = strFromMap(usr, "Name")
		}
		if sess, ok := msg["Session"].(map[string]any); ok {
			ev.IP = strFromMap(sess, "RemoteEndPoint")
			ev.Client = strFromMap(sess, "Client")
			ev.DeviceName = strFromMap(sess, "DeviceName")
		}
		if item, ok := msg["Item"].(map[string]any); ok {
			ev.ItemID = strFromMap(item, "Id")
			ev.ItemPath = strFromMap(item, "Path")
			ev.MediaType = strFromMap(item, "Type")
			ev.SeriesID = strFromMap(item, "SeriesId")
			switch ev.MediaType {
			case "Episode", "Series", "Season":
				ev.ItemType = "TV"
				seriesName := strFromMap(item, "SeriesName")
				if seriesName != "" {
					ev.ItemName = fmt.Sprintf("%s %s", seriesName, strFromMap(item, "Name"))
				} else {
					ev.ItemName = strFromMap(item, "Name")
				}
			default:
				ev.ItemType = "MOV"
				ev.ItemName = strFromMap(item, "Name")
			}
			if pids, ok := item["ProviderIds"].(map[string]any); ok {
				ev.TMDBID = lookupProviderIDAny(pids, "Tmdb")
			}
		}
		return ev, nil
	}

	// Plex Webhook 格式（event + Metadata + Server + Account + Player）
	if eventType, ok := msg["event"].(string); ok && eventType != "" {
		ev := &WebhookEvent{
			Channel:    ServerTypePlex,
			ServerName: source,
			Event:      eventType,
			Raw:        msg,
		}
		if srv, ok := msg["Server"].(map[string]any); ok && ev.ServerName == "" {
			ev.ServerName = strFromMap(srv, "title")
		}
		if acc, ok := msg["Account"].(map[string]any); ok {
			ev.UserName = strFromMap(acc, "title")
		}
		if player, ok := msg["Player"].(map[string]any); ok {
			playerTitle := strFromMap(player, "title")
			ev.DeviceName = playerTitle
			ev.Client = playerTitle
			ev.IP = strFromMap(player, "publicAddress")
		}
		if md, ok := msg["Metadata"].(map[string]any); ok {
			ev.ItemID = strFromMap(md, "ratingKey")
			ev.ItemName = strFromMap(md, "title")
			ev.MediaType = strFromMap(md, "type")
			ev.SeasonID = strFromMap(md, "parentIndex")
			ev.EpisodeID = strFromMap(md, "index")
			switch strings.ToLower(strings.TrimSpace(ev.MediaType)) {
			case "episode", "show", "season":
				ev.ItemType = "TV"
				if gp := strFromMap(md, "grandparentTitle"); gp != "" && ev.ItemName != "" && !strings.HasPrefix(ev.ItemName, gp) {
					ev.ItemName = fmt.Sprintf("%s %s", gp, ev.ItemName)
				}
			case "track", "album", "artist":
				ev.ItemType = "AUD"
			default:
				if ev.MediaType != "" {
					ev.ItemType = "MOV"
				}
			}
			ev.TMDBID = extractPlexMetadataTMDB(md)
		}
		return ev, nil
	}
	return nil, nil
}

// IsEmbyDeleteEvent 判断是否为 Emby 删片事件（兼容原生 Webhooks 与 Emby ScripterX 的 media_del / onMediaItemRemoved）。
func IsEmbyDeleteEvent(ev *WebhookEvent) bool {
	if ev == nil {
		return false
	}
	le := strings.ToLower(strings.TrimSpace(ev.Event))
	return le == "library.deleted" || le == "item.deleted" || le == "itemdeleted" || le == "media_del" || le == "onmediaitemremoved"
}

func isTruthyFlag(raw any) bool {
	if raw == nil {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s == "true" || s == "1" || s == "yes"
	default:
		return false
	}
}

func extractPlexMetadataTMDB(md map[string]any) string {
	if md == nil {
		return ""
	}
	if guidList, ok := md["Guid"].([]any); ok {
		for _, g := range guidList {
			if gm, ok := g.(map[string]any); ok {
				if idStr := strFromMap(gm, "id"); idStr != "" {
					if m := rePlexGUIDTMDB.FindStringSubmatch(idStr); len(m) >= 2 {
						return m[1]
					}
				}
			}
		}
	}
	if primary := strFromMap(md, "guid"); primary != "" {
		if m := rePlexGUIDTMDB.FindStringSubmatch(primary); len(m) >= 2 {
			return m[1]
		}
	}
	return ""
}

func isVirtualDeleteEvent(ev *WebhookEvent) bool {
	if ev == nil || len(ev.Raw) == 0 {
		return false
	}
	if isTruthyFlag(ev.Raw["item_isvirtual"]) || isTruthyFlag(ev.Raw["IsVirtualItem"]) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(strFromMap(ev.Raw, "LocationType")), "Virtual") {
		return true
	}
	if item, ok := ev.Raw["Item"].(map[string]any); ok && item != nil {
		if isTruthyFlag(item["IsVirtualItem"]) {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(strFromMap(item, "LocationType")), "Virtual") {
			return true
		}
	}
	return false
}

func mapEmbyPathToLocal(itemPath, embyPrefix, localRoot string) string {
	p := strings.TrimSpace(itemPath)
	if p == "" || embyPrefix == "" || localRoot == "" {
		return p
	}
	norm := strings.ReplaceAll(p, "\\", "/")
	ep := strings.TrimRight(strings.ReplaceAll(embyPrefix, "\\", "/"), "/")
	if norm == ep {
		return localRoot
	}
	if strings.HasPrefix(norm, ep+"/") {
		rel := strings.TrimPrefix(norm, ep+"/")
		return filepath.Join(localRoot, filepath.FromSlash(rel))
	}
	return p
}

// HandleWebhook 统一处理媒体服 Webhook：广播 EventWebhookReceived，
// 若为 Emby 删片事件且开启同步删除，则按模式执行「待确认审批」「自动仅删 STRM」或「自动同步删 STRM+云端」。
func (p *WebhookProcessor) HandleWebhook(ctx context.Context, ev *WebhookEvent) (*DeleteConfirmRecord, error) {
	if ev == nil {
		return nil, nil
	}
	if p.Publisher != nil {
		p.Publisher.Publish(ctx, domain.EventWebhookReceived, ev)
	}
	pol := p.GetSyncDeletePolicy()
	if !IsEmbyDeleteEvent(ev) || !pol.Enabled || p.ConfirmStore == nil {
		if p.Logger != nil {
			p.Logger.DebugContext(ctx, "收到媒体服 Webhook 事件",
				"server", ev.ServerName, "channel", ev.Channel, "event", ev.Event, "title", ev.ItemName)
		}
		return nil, nil
	}
	if pol.SkipVirtual && isVirtualDeleteEvent(ev) {
		if p.Logger != nil {
			p.Logger.DebugContext(ctx, "忽略 Emby 虚拟占位条目删片事件",
				"server", ev.ServerName, "title", ev.ItemName, "path", ev.ItemPath)
		}
		return nil, nil
	}

	mappedPath := mapEmbyPathToLocal(ev.ItemPath, pol.EmbyPathPrefix, pol.LocalStrmRoot)
	var cloudPath, strmPath string
	if mappedPath != "" {
		if strings.HasSuffix(strings.ToLower(mappedPath), ".strm") {
			strmPath = mappedPath
		}
		if p.StrmStore != nil {
			if rec, _ := p.StrmStore.GetStrmByPath(ctx, mappedPath); rec != nil {
				cloudPath = rec.CloudPath
				strmPath = rec.StrmPath
			} else if ev.ItemPath != "" && ev.ItemPath != mappedPath {
				if rec, _ := p.StrmStore.GetStrmByPath(ctx, ev.ItemPath); rec != nil {
					cloudPath = rec.CloudPath
					strmPath = rec.StrmPath
				}
			}
		}
		// 若为整剧/整季/电影目录，按路径前缀检索首个关联 STRM，填充摘要以便日志与云端联动
		if strmPath == "" && p.FindStrmsByPrefix != nil {
			if matches, _ := p.FindStrmsByPrefix(ctx, mappedPath); len(matches) > 0 {
				strmPath = mappedPath
				cloudPath = matches[0].CloudPath
				if len(matches) > 1 {
					// 多文件目录场景：取共同父目录作为云端目录展示
					cloudPath = filepath.ToSlash(filepath.Dir(matches[0].CloudPath))
				}
			}
		}
	}

	rawJSON, _ := json.Marshal(ev.Raw)
	rec := &DeleteConfirmRecord{
		ServerName: ev.ServerName,
		ItemID:     ev.ItemID,
		ItemName:   ev.ItemName,
		ItemPath:   ev.ItemPath,
		CloudPath:  cloudPath,
		StrmPath:   strmPath,
		EventRaw:   string(rawJSON),
		Status:     "pending",
		CreatedAt:  time.Now(),
	}
	id, err := p.ConfirmStore.Create(ctx, rec)
	if err != nil {
		if p.Logger != nil {
			p.Logger.ErrorContext(ctx, "写入 Emby 同步删除记录失败",
				"server", rec.ServerName, "title", rec.ItemName, "error", err.Error())
		}
		return nil, err
	}
	rec.ID = id

	// 自动同步删除模式（auto_strm / auto_both）：直接执行删除并归档审计记录
	if pol.Mode == SyncDeleteModeAutoStrm || pol.Mode == SyncDeleteModeAutoBoth {
		deleteCloud := pol.Mode == SyncDeleteModeAutoBoth
		execErr := error(nil)
		if p.OnExecuteDelete != nil {
			execErr = p.OnExecuteDelete(ctx, rec, deleteCloud)
		}
		if execErr == nil {
			_ = p.ConfirmStore.UpdateStatus(ctx, id, "executed", "")
			rec.Status = "executed"
			modeLabel := "自动仅删本地 STRM"
			if deleteCloud {
				modeLabel = "自动同步删 STRM + 115 云端"
			}
			if p.Logger != nil {
				p.Logger.InfoContext(ctx, fmt.Sprintf("Emby 同步删除已自动执行：%s（%s）", rec.ItemName, modeLabel),
					"server", rec.ServerName, "title", rec.ItemName, "confirm_id", id,
					"strm_path", rec.StrmPath, "cloud_path", rec.CloudPath, "delete_cloud", deleteCloud)
			}
			if pol.NotifyTelegram && p.Notifier != nil {
				_, _ = p.Notifier.Send(ctx, domain.NotificationMessage{
					Channel: "telegram",
					MType:   "媒体库通知",
					Title:   "Emby 同步删除已完成",
					Text:    fmt.Sprintf("模式：%s\n服务器：%s\n条目：%s\n路径：%s\n云端：%s", modeLabel, rec.ServerName, rec.ItemName, rec.ItemPath, rec.CloudPath),
				})
			}
			return rec, nil
		}
		// 自动执行出错时保留为 pending 状态供人工兜底，不静默丢失
		if p.Logger != nil {
			p.Logger.WarnContext(ctx, fmt.Sprintf("Emby 自动同步删除失败，已转为待确认：%s", rec.ItemName),
				"server", rec.ServerName, "title", rec.ItemName, "confirm_id", id, "error", execErr.Error())
		}
	}

	if p.Logger != nil {
		p.Logger.InfoContext(ctx, fmt.Sprintf("收到媒体服删片事件，已进入同步删除待确认：%s", rec.ItemName),
			"server", rec.ServerName, "event", ev.Event, "title", rec.ItemName,
			"confirm_id", id, "strm_path", rec.StrmPath, "cloud_path", rec.CloudPath)
	}

	if pol.NotifyTelegram && p.Notifier != nil {
		msgID, sendErr := p.Notifier.Send(ctx, domain.NotificationMessage{
			Channel: "telegram",
			MType:   "媒体库通知",
			Title:   "Emby 同步删除确认",
			Text:    fmt.Sprintf("服务器：%s\n条目：%s\n路径：%s\n云端路径：%s", rec.ServerName, rec.ItemName, rec.ItemPath, rec.CloudPath),
			Buttons: [][]domain.ActionButton{
				{
					{Text: "仅删 STRM", CallbackData: fmt.Sprintf("emby_del:%d:strm", id)},
					{Text: "同步删 115 云端", CallbackData: fmt.Sprintf("emby_del:%d:both", id)},
					{Text: "保留忽略", CallbackData: fmt.Sprintf("emby_del:%d:reject", id)},
				},
			},
		})
		if sendErr != nil {
			if p.Logger != nil {
				p.Logger.WarnContext(ctx, "发送同步删除确认通知失败",
					"server", rec.ServerName, "confirm_id", id, "title", rec.ItemName, "error", sendErr.Error())
			}
		} else if msgID != "" {
			rec.TGMsgID = msgID
			_ = p.ConfirmStore.UpdateStatus(ctx, id, "pending", msgID)
		}
	}

	if p.Publisher != nil {
		p.Publisher.Publish(ctx, domain.EventEmbyDeletePending, rec)
	}
	return rec, nil
}

// ApproveDelete 执行已审批通过的 Emby 删片记录（幂等状态流转：pending -> executed）。
func (p *WebhookProcessor) ApproveDelete(ctx context.Context, id int64, deleteCloud bool) (*DeleteConfirmRecord, error) {
	startAt := time.Now()
	if p.ConfirmStore == nil {
		return nil, ErrDeleteNotPending
	}
	rec, err := p.ConfirmStore.GetByID(ctx, id)
	if err != nil || rec == nil || rec.Status != "pending" {
		return nil, ErrDeleteNotPending
	}
	if p.OnExecuteDelete != nil {
		if err := p.OnExecuteDelete(ctx, rec, deleteCloud); err != nil {
			if p.Logger != nil {
				p.Logger.ErrorContext(ctx, fmt.Sprintf("执行删片二次审批失败：%s", rec.ItemName),
					"action", "approve_delete", "confirm_id", id, "server", rec.ServerName,
					"title", rec.ItemName, "delete_cloud", deleteCloud,
					"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
			}
			return nil, err
		}
	}
	if err := p.ConfirmStore.UpdateStatus(ctx, id, "executed", ""); err != nil {
		return nil, err
	}
	rec.Status = "executed"
	if p.Logger != nil {
		mode := "仅删 STRM"
		if deleteCloud {
			mode = "同步删除 STRM 与云端文件"
		}
		p.Logger.InfoContext(ctx, fmt.Sprintf("删片二次审批已执行：%s（%s）", rec.ItemName, mode),
			"action", "approve_delete", "confirm_id", id, "server", rec.ServerName,
			"title", rec.ItemName, "delete_cloud", deleteCloud, "span_ms", time.Since(startAt).Milliseconds())
	}
	return rec, nil
}

// RejectDelete 拒绝并归档 Emby 删片确认记录（pending -> rejected）。
func (p *WebhookProcessor) RejectDelete(ctx context.Context, id int64) (*DeleteConfirmRecord, error) {
	if p.ConfirmStore == nil {
		return nil, ErrDeleteNotPending
	}
	rec, err := p.ConfirmStore.GetByID(ctx, id)
	if err != nil || rec == nil || rec.Status != "pending" {
		return nil, ErrDeleteNotPending
	}
	if err := p.ConfirmStore.UpdateStatus(ctx, id, "rejected", ""); err != nil {
		return nil, err
	}
	rec.Status = "rejected"
	if p.Logger != nil {
		p.Logger.InfoContext(ctx, fmt.Sprintf("已拒绝并忽略删片审批：%s", rec.ItemName),
			"action", "reject_delete", "confirm_id", id, "server", rec.ServerName, "title", rec.ItemName)
	}
	return rec, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func strFromMap(m map[string]any, key string) string {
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
	return fmt.Sprint(v)
}
