package pluginhost

import (
	"context"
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
	KV             KVStore
	Config         ConfigStore
	Downloader     DownloaderGateway
	TransferSafety TransferSafetyProvider
	EmbyUsers      EmbyUserGateway
	LocalUsers     LocalUserGateway
	Subscribes     SubscribeGateway
	Notify         NotifyGateway
	Events         domain.EventPublisher
	LogSink        LogSink
}

// Config 定义插件宿主运行期参数。
type Config struct {
	PluginsDir            string        // 扫描目录：<CONFIG_DIR>/plugins
	RunDir                string        // Unix Socket 存放目录（过长自动回退到 /tmp 短路径）
	Superuser             string        // 本地超级管理员用户名（默认 "admin"）
	HookTimeout           time.Duration // 同步拦截 Hook 硬超时上限（默认 800ms）
	HealthInterval        time.Duration // Watchdog 心跳间隔（默认 10s）
	HealthFailThreshold   int           // 连续健康检查失败触发重启次数（默认 3）
	RestartBaseBackoff    time.Duration // 崩溃指数退避初始时长（默认 500ms）
	RestartMaxBackoff     time.Duration // 崩溃退避上限（默认 10s）
	MaxConsecutiveCrashes int           // 连续秒崩触发熔断次数（默认 3）
	CrashResetWindow      time.Duration // 稳定运行超过该时长后重置崩溃计数（默认 30s）
	StartTimeout          time.Duration // 子进程启动就绪等待超时（默认 8s）
	StopTimeout           time.Duration // 子进程优雅退出等待超时（默认 3s）
	EnableInternalCron    bool          // 是否启用内置轻量 5 段 Cron 触发器（默认 true）
}

func (c *Config) applyDefaults() {
	if c.Superuser == "" {
		c.Superuser = "admin"
	}
	if c.HookTimeout <= 0 {
		c.HookTimeout = DefaultHookTimeout
	}
	if c.HealthInterval <= 0 {
		c.HealthInterval = 10 * time.Second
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
}
