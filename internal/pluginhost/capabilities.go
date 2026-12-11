package pluginhost

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// DefaultHookTimeout 是同步拦截 Hook（AuthIntercept / SubscribeIntercept）的硬超时熔断上限。
const DefaultHookTimeout = 800 * time.Millisecond

// KVStore 封装 plugindata 表的按 plugin_id 隔离读写（由 L4 装配 internal/db 实现）。
type KVStore interface {
	GetPluginData(ctx context.Context, pluginID, key string) (any, bool, error)
	SetPluginData(ctx context.Context, pluginID, key string, value any) error
	DeletePluginData(ctx context.Context, pluginID, key string) error
	DeleteAllPluginData(ctx context.Context, pluginID string) error
}

// ConfigStore 封装单个插件配置的持久化读写（对应存量 systemconfig 中 PluginConfig:<id>）。
type ConfigStore interface {
	GetPluginConfig(ctx context.Context, pluginID string) (map[string]any, error)
	SavePluginConfig(ctx context.Context, pluginID string, cfg map[string]any) error
	DeletePluginConfig(ctx context.Context, pluginID string) error
}

// DownloaderGateway 为 SeedCleaner 等插件提供下载器快照与删种能力。
type DownloaderGateway interface {
	ListDownloaders(ctx context.Context) ([]pluginsdk.DownloaderSnapshot, error)
	DeleteTorrent(ctx context.Context, req pluginsdk.DeleteTorrentRequest) (bool, string, error)
}

// TransferSafetyProvider 为 SeedCleaner 提供单次 SQL 整理安全锁记录（可由 domain.TransferSafetyChecker 适配）。
type TransferSafetyProvider interface {
	ListSafeTransferredItems(ctx context.Context) ([]pluginsdk.TransferSafetyItem, error)
}

// EmbyUserGateway 为 EmbyUserManager 提供多实例 Emby 用户与媒体库 CRUD 能力。
type EmbyUserGateway interface {
	ListEmbyServers(ctx context.Context) ([]pluginsdk.EmbyServerInfo, error)
	GetEmbyUser(ctx context.Context, server, userID string) (string, *pluginsdk.EmbyUserSummary, []pluginsdk.EmbyFolder, error)
	CreateEmbyUser(ctx context.Context, req pluginsdk.CreateEmbyUserRequest) (*pluginsdk.CreateEmbyUserResponse, error)
	UpdateEmbyUser(ctx context.Context, req pluginsdk.UpdateEmbyUserRequest) error
	DeleteEmbyUser(ctx context.Context, server, userID string) error
}

// LocalUserGateway 为 EmbyUserManager 提供本地非超管用户状态、改名全表级联迁移与删除能力。
type LocalUserGateway interface {
	ListMPUsers(ctx context.Context) ([]pluginsdk.MPUserSummary, error)
	SetMPUserStatus(ctx context.Context, username string, isActive bool) error
	RenameMPUserCascade(ctx context.Context, oldUsername, newUsername string) error
	DeleteMPUser(ctx context.Context, username string) error
}

// SubscribeGateway 为 EmbyUserManager 提供订阅查询、审批通过提交、手动入库历史与删除订阅能力。
type SubscribeGateway interface {
	ListSubscribes(ctx context.Context, username string) ([]pluginsdk.SubscribeItem, error)
	UserHasSubscribe(ctx context.Context, req pluginsdk.SubscribeExistsRequest) (bool, error)
	AddSubscribe(ctx context.Context, req pluginsdk.AddSubscribeRequest) (*pluginsdk.AddSubscribeResponse, error)
	AddSubscribeHistory(ctx context.Context, req pluginsdk.AddSubscribeRequest) error
	DeleteUserSubscribes(ctx context.Context, username string) (*pluginsdk.DeleteUserSubscribesResponse, error)
}

// NotifyGateway 封装发送与原地编辑通知（含 Telegram 海报 + 三按钮及审批人鉴权）。
type NotifyGateway interface {
	SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error)
	EditMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) error
	CheckTGApprover(ctx context.Context, req pluginsdk.CheckTGApproverRequest) (bool, error)
}

// LogSink 接收宿主捕获的插件 stdout/stderr 日志并写入 NeoLog v2 独立板块 plugin:<id>。
type LogSink interface {
	WritePluginLog(scope string, level string, msg string, fields map[string]any)
}

// ---------------- 阶段 B：海拉鲁级能力桥窄接口 ----------------

// DirectoryGateway 提供宿主已配置的下载/媒体库/STRM 目录映射（仅路径与存储类型，无凭据）。
type DirectoryGateway interface {
	ListDirectories(ctx context.Context) ([]pluginsdk.DirectoryMapping, error)
}

// StorageReadRequest 描述宿主代读文件或签发 115 短时 Range 流 URL 的入参。
type StorageReadRequest struct {
	Storage     string // local | u115 | ...
	Path        string
	PickCode    string
	Mode        string // stream | url
	RangeHeader string
}

// StorageReadResult 描述读取结果：
// - 若 Stream != nil，宿主直接流式透传（支持本地 ReadSeekCloser 自动 Range 处理）；
// - 若 ShortURL != nil，宿主返回 5 分钟短时 Range 流 URL（经 Neo-Warp 转发，不含 115 Cookie）。
type StorageReadResult struct {
	Stream      io.ReadCloser // 若同时实现 io.ReadSeeker，host_bridge 自动用 http.ServeContent 支持 Range
	Name        string
	Size        int64
	ModTime     time.Time
	ContentType string
	StatusCode  int    // 可选：透传远端 Range 206 状态码
	ContentRange string // 可选：透传远端 Content-Range
	ShortURL    *pluginsdk.StorageReadURLResponse
}

// StorageWriteFileRequest 描述校验通过后的文件写入请求（宿主已完成扩展名白名单、≤20MB 与媒体库根校验）。
type StorageWriteFileRequest struct {
	Target    string // library_local | strm_dir | cloud
	Storage   string // cloud 写入时可选存储 slug（如 u115）
	Path      string // 已规范化的目标绝对路径
	Size      int64
	Overwrite bool
}

// StorageGateway 为插件提供受控的媒体库目录列举、流式 Range 读取、115 短时流与附属文件写回能力。
type StorageGateway interface {
	ListFiles(ctx context.Context, storage, dirPath string) ([]pluginsdk.StorageEntry, error)
	OpenRead(ctx context.Context, req StorageReadRequest) (*StorageReadResult, error)
	WriteFile(ctx context.Context, req StorageWriteFileRequest, content io.Reader) (*pluginsdk.StorageWriteResponse, error)
}

// MediaRecognizeGateway 封装 NeoLex v2 媒体名称识别能力。
type MediaRecognizeGateway interface {
	Recognize(ctx context.Context, req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error)
}

// MetadataGateway 复用宿主 TMDB 缓存与代理（API Key 永不出宿主）。
type MetadataGateway interface {
	GetTMDB(ctx context.Context, mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error)
}

// TransferHistoryGateway 为插件提供按 id 递增游标分页的整理历史查询（用于事件丢失补偿）。
type TransferHistoryGateway interface {
	ListTransferHistorySince(ctx context.Context, sinceID int64, limit int) ([]pluginsdk.TransferHistoryEntry, bool, error)
}

// SiteGateway 提供脱敏后的站点摘要列表（结构层面不含 Cookie/UA/Token/代理凭据）。
type SiteGateway interface {
	ListSites(ctx context.Context) ([]pluginsdk.SiteSummary, error)
}

// MediaServerRefreshGateway 封装 Emby / Jellyfin / Plex 刷新能力（API Key 永不出宿主）。
type MediaServerRefreshGateway interface {
	Refresh(ctx context.Context, req pluginsdk.MediaServerRefreshRequest) (*pluginsdk.MediaServerRefreshResponse, error)
}

// WorkflowReference 表示引用某个插件节点的工作流摘要（卸载前展示预警）。
type WorkflowReference struct {
	WorkflowID   int64  `json:"workflow_id"`
	WorkflowName string `json:"workflow_name"`
	NodeID       string `json:"node_id,omitempty"`
	ActionType   string `json:"action_type"`
}

// WorkflowRefFinder 供卸载插件前查询哪些工作流引用了该插件的自定义节点。
type WorkflowRefFinder interface {
	FindPluginWorkflowRefs(ctx context.Context, pluginID string) ([]WorkflowReference, error)
}

// ---------------- L0 领域接口适配器 ----------------

// DomainTransferSafetyAdapter 将 L0 domain.TransferSafetyChecker 适配为 pluginhost.TransferSafetyProvider。
type DomainTransferSafetyAdapter struct {
	Checker domain.TransferSafetyChecker
}

// ListSafeTransferredItems 转换 domain.TransferSafetyItem 到 pluginsdk.TransferSafetyItem。
func (a DomainTransferSafetyAdapter) ListSafeTransferredItems(ctx context.Context) ([]pluginsdk.TransferSafetyItem, error) {
	if a.Checker == nil {
		return nil, nil
	}
	items, err := a.Checker.ListSafeTransferredItems(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]pluginsdk.TransferSafetyItem, 0, len(items))
	for _, it := range items {
		out = append(out, pluginsdk.TransferSafetyItem{
			TransferID:    it.TransferID,
			DownloadHash:  it.DownloadHash,
			SrcPath:       it.SrcPath,
			DestPath:      it.DestPath,
			DestStorage:   it.DestStorage,
			CloudUploaded: it.CloudUploaded,
			CloudPath:     it.CloudPath,
			StrmPath:      it.StrmPath,
			Status:        it.Status,
		})
	}
	return out, nil
}

// DomainNotifyAdapter 将 L0 domain.NotificationSender 适配为 pluginhost.NotifyGateway。
type DomainNotifyAdapter struct {
	Sender       domain.NotificationSender
	ApproverFunc func(ctx context.Context, req pluginsdk.CheckTGApproverRequest) (bool, error)
}

// SendMessage 转换并发信。
func (a DomainNotifyAdapter) SendMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
	if a.Sender == nil {
		return &pluginsdk.NotifySendResponse{Success: false, Message: "通知网关未配置"}, nil
	}
	buttons := make([][]domain.ActionButton, 0, len(req.Buttons))
	for _, row := range req.Buttons {
		drow := make([]domain.ActionButton, 0, len(row))
		for _, b := range row {
			drow = append(drow, domain.ActionButton{
				Text:         b.Text,
				CallbackData: b.CallbackData,
				URL:          b.URL,
			})
		}
		buttons = append(buttons, drow)
	}
	msgID, err := a.Sender.Send(ctx, domain.NotificationMessage{
		Channel: req.Channel,
		MType:   req.MType,
		Title:   req.Title,
		Text:    req.Text,
		Image:   req.Image,
		Link:    req.Link,
		UserID:  req.UserID,
		Buttons: buttons,
	})
	if err != nil {
		return &pluginsdk.NotifySendResponse{Success: false, Message: err.Error()}, err
	}
	return &pluginsdk.NotifySendResponse{
		Success:   true,
		Source:    req.Source,
		ChatID:    req.ChatID,
		MessageID: msgID,
	}, nil
}

// EditMessage 原地编辑消息。
func (a DomainNotifyAdapter) EditMessage(ctx context.Context, req pluginsdk.NotifyMessageRequest) error {
	if a.Sender == nil {
		return nil
	}
	return a.Sender.Edit(ctx, domain.NotificationMessage{
		Channel:   req.Channel,
		MType:     req.MType,
		Title:     req.Title,
		Text:      req.Text,
		Image:     req.Image,
		UserID:    req.UserID,
		MessageID: req.MessageID,
	})
}

// CheckTGApprover 校验 Telegram 审批管理员。
func (a DomainNotifyAdapter) CheckTGApprover(ctx context.Context, req pluginsdk.CheckTGApproverRequest) (bool, error) {
	if a.ApproverFunc == nil {
		return false, nil
	}
	return a.ApproverFunc(ctx, req)
}

// Capabilities 聚合宿主注入给插件内核的全部受权能力（均通过 L0/L2 窄接口解耦）。
type Capabilities struct {
	KV                 KVStore
	Config             ConfigStore
	SystemConfig       domain.SystemConfigStore // 存取 PluginGrants:<id>、PluginRegistries、PluginDownloadProxy、PluginMeta:<id>
	Downloader         DownloaderGateway
	TransferSafety     TransferSafetyProvider
	TransferHistory    TransferHistoryGateway
	EmbyUsers          EmbyUserGateway
	MediaServerRefresh MediaServerRefreshGateway
	LocalUsers         LocalUserGateway
	Subscribes         SubscribeGateway
	Notify             NotifyGateway
	Directories        DirectoryGateway
	Storage            StorageGateway
	MediaRecognize     MediaRecognizeGateway
	Metadata           MetadataGateway
	Sites              SiteGateway
	WorkflowRefs       WorkflowRefFinder
	Events             domain.EventPublisher
	EventBus           domain.EventBus // 若为空且 Events 实现了 domain.EventBus，则自动复用
	LogSink            LogSink
}

// Config 定义插件宿主运行期参数。
type Config struct {
	PluginsDir            string        // 扫描目录：<CONFIG_DIR>/plugins
	ConfigDir             string        // <CONFIG_DIR>，用于 plugin_data/、plugin_tmp/、plugin_backups/（空则取 PluginsDir 父目录）
	RunDir                string        // Unix Socket 与 pids 存放目录（Socket 路径过长自动回退到 /tmp 短路径）
	CoreVersion           string        // 当前核心版本号（注入 MP_CORE_VERSION，默认 "v2.0.0-go"）
	Superuser             string        // 本地超级管理员用户名（默认 "admin"）
	HookTimeout           time.Duration // 同步拦截 Hook 硬超时上限（默认 800ms）
	HealthInterval        time.Duration // Watchdog 心跳间隔（默认 10s）
	ResourceCheckInterval time.Duration // 进程组 RSS 资源看门狗采样间隔（默认 15s）
	HealthFailThreshold   int           // 连续健康检查失败触发重启次数（默认 3）
	RestartBaseBackoff    time.Duration // 崩溃指数退避初始时长（默认 500ms）
	RestartMaxBackoff     time.Duration // 崩溃退避上限（默认 10s）
	MaxConsecutiveCrashes int           // 连续秒崩触发熔断次数（默认 3）
	CrashResetWindow      time.Duration // 稳定运行超过该时长后重置崩溃计数（默认 30s）
	StartTimeout          time.Duration // 子进程启动就绪等待超时（默认 8s）
	StopTimeout           time.Duration // 子进程优雅退出等待超时（默认 3s）
	EnableInternalCron    bool          // 是否启用内置轻量 5 段 Cron 触发器
	OfficialRegistryURL   string        // 内置官方源 registry.json URL（空则使用默认内置地址）
	OfficialPublicKey     string        // 内置官方源 ed25519 公钥 hex（空则使用内置常量）
	ProxySignSecret       []byte        // 短时代理 URL 签名 HMAC 密钥（空则每次启动随机生成 32 字节）
	HTTPClient            *http.Client  // 拉取插件源与下载安装包的 HTTP 客户端（可选，供测试覆盖）
}

func (c *Config) applyDefaults() {
	if c.Superuser == "" {
		c.Superuser = "admin"
	}
	if c.CoreVersion == "" {
		c.CoreVersion = "v2.0.0-go"
	}
	if c.HookTimeout <= 0 {
		c.HookTimeout = DefaultHookTimeout
	}
	if c.HealthInterval <= 0 {
		c.HealthInterval = 10 * time.Second
	}
	if c.ResourceCheckInterval <= 0 {
		c.ResourceCheckInterval = 15 * time.Second
	}
	if c.HealthFailThreshold <= 0 {
		c.HealthFailThreshold = 3
	}
	if c.RestartBaseBackoff <= 0 {
		c.RestartBaseBackoff = 500 * time.Millisecond
	}
	if c.RestartMaxBackoff <= 0 {
		c.RestartMaxBackoff = 10 * time.Second
	}
	if c.MaxConsecutiveCrashes <= 0 {
		c.MaxConsecutiveCrashes = 3
	}
	if c.CrashResetWindow <= 0 {
		c.CrashResetWindow = 30 * time.Second
	}
	if c.StartTimeout <= 0 {
		c.StartTimeout = 8 * time.Second
	}
	if c.StopTimeout <= 0 {
		c.StopTimeout = 3 * time.Second
	}
	if c.OfficialRegistryURL == "" {
		c.OfficialRegistryURL = DefaultOfficialRegistryURL
	}
	if c.OfficialPublicKey == "" {
		c.OfficialPublicKey = OfficialRegistryPublicKeyHex
	}
}
