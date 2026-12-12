package domain

import (
	"context"
	"time"
)

// QoSPriority 标识 115 三级抢占优先级。
type QoSPriority int

const (
	QoSP0Realtime QoSPriority = 0 // 实时播放直链与选集预解析（最高优）
	QoSP1Transfer QoSPriority = 1 // 整理上传 / 云端秒移 / 离线转存
	QoSP2Backfill QoSPriority = 2 // 后台 MediaInfo 探测 / 巡检扫描
)

// SystemConfigStore 是 L0 配置读写窄接口（让 internal/config、auth 等无需直接耦合 internal/db）。
type SystemConfigStore interface {
	GetConfig(ctx context.Context, key string) (any, bool, error)
	SetConfig(ctx context.Context, key string, value any) error
	ListConfigs(ctx context.Context) (map[string]any, error)
}

// CloudLinkRequest 表示向 115 / 云盘网关请求直链的统一入参。
type CloudLinkRequest struct {
	StorageSlug      string      `json:"storage_slug"`
	PickCode         string      `json:"pick_code,omitempty"`
	CloudPath        string      `json:"cloud_path,omitempty"`
	ShareCode        string      `json:"share_code,omitempty"`
	ShareReceiveCode string      `json:"share_receive_code,omitempty"`
	RemoteFileID     string      `json:"remote_file_id,omitempty"`
	UserAgent        string      `json:"user_agent,omitempty"`
	ClientIP         string      `json:"client_ip,omitempty"`
	Priority         QoSPriority `json:"priority"`
	ForceRefresh     bool        `json:"force_refresh,omitempty"`
}

// CloudDirectLink 表示签发出的云端直链及其元信息（严禁将 URL 签名打印到日志）。
type CloudDirectLink struct {
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers,omitempty"`
	FileSize   int64             `json:"file_size,omitempty"`
	FileName   string            `json:"file_name,omitempty"`
	ExpiresAt  time.Time         `json:"expires_at"`
	Channel    string            `json:"channel,omitempty"` // openapi | cookie_web | cookie_tv | cookie_android | cache
	FromCache  bool              `json:"from_cache,omitempty"`
	PickCode   string            `json:"pick_code,omitempty"`
	ResolvedAt time.Time         `json:"resolved_at"`
}

// CloudGuardState 描述 115 风控护盾状态。
type CloudGuardState struct {
	Tripped     bool       `json:"tripped"`
	Reason      string     `json:"reason,omitempty"`
	CooldownEnd *time.Time `json:"cooldown_end,omitempty"`
	FrozenP1P2  bool       `json:"frozen_p1_p2"`
}

// CloudLinkResolver 跨 L2 窄接口：供 mediaproxy / strm 解析与预热 115 直链，严禁跨导入 internal/cloud115。
type CloudLinkResolver interface {
	ResolveDirectLink(ctx context.Context, req CloudLinkRequest) (*CloudDirectLink, error)
	PrewarmDirectLink(ctx context.Context, req CloudLinkRequest) error
	GuardState(ctx context.Context, storageSlug string) CloudGuardState
}

// StrmRecord 对应数据库 strm_record 表（完整支持 ShareMount 与 SeedCleaner 保种安全锁）。
type StrmRecord struct {
	ID               int64      `json:"id"`
	StrmPath         string     `json:"strm_path"`
	MediaRelPath     string     `json:"media_rel_path"`
	StorageSlug      string     `json:"storage_slug"`
	RemoteFileID     string     `json:"remote_file_id,omitempty"`
	PickCode         string     `json:"pick_code,omitempty"`
	ShareCode        string     `json:"share_code,omitempty"`
	ShareReceiveCode string     `json:"share_receive_code,omitempty"`
	CloudPath        string     `json:"cloud_path"`
	FileSize         int64      `json:"file_size"`
	SHA1             string     `json:"sha1,omitempty"`
	Source           string     `json:"source"` // organize | life_event | share_mount
	TransferID       *int64     `json:"transfer_id,omitempty"`
	CloudUploaded    bool       `json:"cloud_uploaded"`
	PlayOKCount      int64      `json:"play_ok_count"`
	PlayFailCount    int64      `json:"play_fail_count"`
	LastPlayAt       *time.Time `json:"last_play_at,omitempty"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// StrmMetaStore 跨 L2 窄接口：供 mediaproxy / strm / cloud115 / chain / pluginhost 共享 STRM 与 MediaInfo 缓存读写。
type StrmMetaStore interface {
	GetStrmByPath(ctx context.Context, strmPath string) (*StrmRecord, error)
	GetStrmByRelPath(ctx context.Context, mediaRelPath string) (*StrmRecord, error)
	GetStrmByPickCode(ctx context.Context, storageSlug, pickCode string) (*StrmRecord, error)
	GetStrmByTransferID(ctx context.Context, transferID int64) (*StrmRecord, error)
	UpsertStrmRecord(ctx context.Context, rec *StrmRecord) error
	DeleteStrmByPath(ctx context.Context, strmPath string) error
	RecordStrmPlayOutcome(ctx context.Context, strmPath string, ok bool) error

	GetStrmMediaInfo(ctx context.Context, storageSlug, mediaKey string) (*StrmMediaInfo, error)
	GetStrmMediaInfoByRelPath(ctx context.Context, mediaRelPath string) (*StrmMediaInfo, error)
	UpsertStrmMediaInfo(ctx context.Context, info *StrmMediaInfo) error
}

// MediaServerItemMeta 表示媒体服条目的精简只读信息（供 Neo-Warp 定位 .strm 路径与下一集预热）。
type MediaServerItemMeta struct {
	ServerName    string            `json:"server_name"`
	ServerType    string            `json:"server_type"` // emby | jellyfin | plex
	ItemID        string            `json:"item_id"`
	MediaSourceID string            `json:"media_source_id,omitempty"`
	Name          string            `json:"name"`
	Path          string            `json:"path"`
	SeriesID      string            `json:"series_id,omitempty"`
	SeasonID      string            `json:"season_id,omitempty"`
	SeasonNumber  int               `json:"season_number,omitempty"`
	EpisodeNumber int               `json:"episode_number,omitempty"`
	Container     string            `json:"container,omitempty"`
	Size          int64             `json:"size,omitempty"`
	RuntimeTicks  int64             `json:"runtime_ticks,omitempty"`
	IsLiveTV      bool              `json:"is_live_tv,omitempty"`
	Extra         map[string]string `json:"extra,omitempty"`
}

// MediaServerUser 表示媒体服用户摘要（供 EmbyUserManager 插件与宿主通信）。
type MediaServerUser struct {
	ServerName string         `json:"server_name"`
	UserID     string         `json:"user_id"`
	Name       string         `json:"name"`
	IsAdmin    bool           `json:"is_admin"`
	IsDisabled bool           `json:"is_disabled"`
	Policy     map[string]any `json:"policy,omitempty"`
}

// MediaServerReader 跨 L2 窄接口：供 mediaproxy / chain 只读查询 Emby/Jellyfin 条目与相邻剧集。
type MediaServerReader interface {
	GetItemMeta(ctx context.Context, serverName, itemID string) (*MediaServerItemMeta, error)
	GetNextEpisodes(ctx context.Context, serverName, itemID string, count int) ([]MediaServerItemMeta, error)
	ListUsers(ctx context.Context, serverName string) ([]MediaServerUser, error)
}

// MediaServerRefresher 跨 L2 窄接口：供整理与 STRM 触发媒体服局部刷新（Emby 30s 防抖 / Plex 最长前缀局部刷新）。
type MediaServerRefresher interface {
	ScheduleRefresh(ctx context.Context, serverName string, targetPath string, mediaType MediaType) error
}

// MediaRecognizer 跨 L2 窄接口：统一封装 NeoLex v2 + 外置 TSLM 识别能力。
type MediaRecognizer interface {
	Parse(ctx context.Context, title string, subtitle string, dirChain []string, isFile bool) (*ParsedMedia, error)
	ParseBatch(ctx context.Context, items []RecognizeInput) ([]*ParsedMedia, error)
}

// RecognizeInput 批量识别输入项。
type RecognizeInput struct {
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle,omitempty"`
	DirChain []string `json:"dir_chain,omitempty"`
	IsFile   bool     `json:"isfile,omitempty"`
}

// TorrentFilter 跨 L2 窄接口：封装 L1+L2+L3 三层过滤与洗版裁决。
type TorrentFilter interface {
	Evaluate(ctx context.Context, profileName string, parsed *ParsedMedia, torrent *TorrentInfo) (*FilterDecision, error)
}

// MediaAwareTorrentFilter 为支持「全局前置串联叠加 + 按媒体类型与二级分类自动路由」的增强型过滤接口。
type MediaAwareTorrentFilter interface {
	TorrentFilter
	EvaluateForMedia(ctx context.Context, profileName string, mediaCtx FilterMediaContext, parsed *ParsedMedia, torrent *TorrentInfo) (*FilterDecision, error)
}

// NotificationMessage 表示待发送或待编辑的通知消息。
type NotificationMessage struct {
	Channel      string           `json:"channel,omitempty"` // telegram | wechat | apppush | webhook
	MType        string           `json:"mtype,omitempty"`   // 中文分类枚举兼容存量 message 表
	Title        string           `json:"title"`
	Text         string           `json:"text"`
	Image        string           `json:"image,omitempty"`
	Link         string           `json:"link,omitempty"`
	UserID       string           `json:"userid,omitempty"`
	Username     string           `json:"username,omitempty"`
	Buttons      [][]ActionButton `json:"buttons,omitempty"`
	MessageID    string           `json:"message_id,omitempty"`    // 原地编辑时传入
	ParseMode    string           `json:"parse_mode,omitempty"`    // 可选：HTML / MarkdownV2
	RichHTML     string           `json:"rich_html,omitempty"`     // 可选：Telegram Bot API 10.1+ 自定义 Rich HTML
	RichMarkdown string           `json:"rich_markdown,omitempty"` // 可选：Telegram Bot API 10.1+ 自定义 Rich Markdown
	ForcePlain   bool             `json:"force_plain,omitempty"`   // 为 true 时跳过 sendRichMessage 直接走传统渠道
	ForceRich    bool             `json:"force_rich,omitempty"`    // 为 true 时优先走 sendRichMessage（用于未保存草稿测试）
}

// ActionButton 表示交互式卡片按钮（如 TG 删片确认 / 求片审批）。
type ActionButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

// NotificationSender 跨 L2 窄接口：供各业务模块异步发信与回调原地更新。
type NotificationSender interface {
	Send(ctx context.Context, msg NotificationMessage) (string, error)
	Edit(ctx context.Context, msg NotificationMessage) error
}

// HookDecision 表示外挂插件同步拦截 Hook（800ms 硬超时熔断）的决策结果。
type HookDecision struct {
	Allow           bool           `json:"allow"`
	Reason          string         `json:"reason,omitempty"`
	ModifiedPayload map[string]any `json:"modified_payload,omitempty"`
	TimedOut        bool           `json:"timed_out,omitempty"`
	PluginID        string         `json:"plugin_id,omitempty"`
}

// PluginHookInvoker 跨 L2 窄接口：供 auth 与 chain/subscribe 触发插件同步 Hook。
// 架构铁律：is_superuser == true 的用户登录自动绕过 AuthIntercept。
type PluginHookInvoker interface {
	InvokeAuthIntercept(ctx context.Context, username string, isSuperuser bool, clientIP string, extra map[string]any) HookDecision
	InvokeSubscribeIntercept(ctx context.Context, username string, isSuperuser bool, payload map[string]any) HookDecision
}

// PluginInfo 描述已加载外挂插件的摘要状态。
type PluginInfo struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Version          string   `json:"version"`
	Description      string   `json:"description,omitempty"`
	State            string   `json:"state"` // running | stopped | crashed | circuit_open
	Permissions      []string `json:"permissions,omitempty"`
	HasESMUI         bool     `json:"has_esm_ui"`
	ESMEntry         string   `json:"esm_entry,omitempty"`
	StorageNamespace string   `json:"storage_namespace"`
}

// PluginHostGateway 跨 L2 窄接口：供 L4 API 与 MCP 管理插件与转发子路由。
type PluginHostGateway interface {
	PluginHookInvoker
	ListPlugins(ctx context.Context) []PluginInfo
	GetPluginUISchema(ctx context.Context, pluginID string) (map[string]any, error)
	InvokeAction(ctx context.Context, pluginID, action string, method string, body []byte, query map[string]string) (int, []byte, string, error)
	StartPlugin(ctx context.Context, pluginID string) error
	StopPlugin(ctx context.Context, pluginID string) error
	ReloadPlugin(ctx context.Context, pluginID string) error
}

// SiteAuthProvider 跨 L2 窄接口：提供当前站点认证等级（替代旧 SitesHelper().auth_level）。
type SiteAuthProvider interface {
	AuthLevel(ctx context.Context) int
}

// TransferSafetyItem 表示供 SeedCleaner 校验的精确已整理且已上云安全记录。
type TransferSafetyItem struct {
	TransferID    int64  `json:"transfer_id"`
	DownloadHash  string `json:"download_hash,omitempty"`
	SrcPath       string `json:"src_path"`
	DestPath      string `json:"dest_path"`
	DestStorage   string `json:"dest_storage"`
	CloudUploaded bool   `json:"cloud_uploaded"`
	CloudPath     string `json:"cloud_path,omitempty"`
	StrmPath      string `json:"strm_path,omitempty"`
	Status        bool   `json:"status"`
}

// TransferSafetyChecker 跨层窄接口：供 pluginhost 为 SeedCleaner 提供单次 SQL 已上云安全锁校验。
type TransferSafetyChecker interface {
	ListSafeTransferredItems(ctx context.Context) ([]TransferSafetyItem, error)
}

// ShutdownHook 定义可注册到 6 步确定性 SIGTERM 优雅停机流程中的具名钩子。
type ShutdownHook struct {
	Name string
	Fn   func(ctx context.Context) error
}
