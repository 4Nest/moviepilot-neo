package domain

import (
	"context"
	"time"
)

// EventType 定义全系统同步 ChainEvent 与异步 EventBus 标准事件名。
type EventType string

const (
	// 整理与云盘事件
	EventTransferComplete EventType = "transfer.complete"
	EventTransferFailed   EventType = "transfer.failed"
	EventCloudUploaded    EventType = "cloud.uploaded"
	EventCloudLifeEvent   EventType = "cloud.life_event"
	EventCloudGuardTrip   EventType = "cloud.guard_tripped"
	EventStrmUpdated      EventType = "strm.updated"
	EventStrmDeleted      EventType = "strm.deleted"

	// 订阅与下载事件
	EventSubscribeAdded    EventType = "subscribe.added"
	EventSubscribeModified EventType = "subscribe.modified"
	EventSubscribeComplete EventType = "subscribe.complete"
	EventSubscribeDeleted  EventType = "subscribe.deleted"
	EventDownloadAdded     EventType = "download.added"
	EventDownloadFailed    EventType = "download.failed"

	// 媒体服与 Webhook 事件
	EventMediaServerRefresh EventType = "mediaserver.refresh"
	EventEmbyDeletePending  EventType = "mediaserver.emby_delete_pending"
	EventWebhookReceived    EventType = "webhook.received"

	// 站点与认证事件
	EventSiteAuthChanged   EventType = "site.auth_changed"
	EventSiteHealthTripped EventType = "site.health_tripped"

	// 插件、消息交互与系统事件
	EventAuthIntercept      EventType = "auth.intercept"
	EventSubscribeIntercept EventType = "subscribe.intercept"
	EventMessageAction      EventType = "message.action"
	EventNoticeMessage      EventType = "notice.message"
	EventPluginReloaded     EventType = "plugin.reloaded"
	EventConfigUpdated      EventType = "config.updated"
	EventSystemError        EventType = "system.error"
)

// Event 表示在异步 EventBus 上广播的一条系统事件。
type Event struct {
	ID        string    `json:"id"`
	Type      EventType `json:"type"`
	Source    string    `json:"source,omitempty"`
	TraceID   string    `json:"trace_id,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload,omitempty"`
}

// ChainEvent 表示同步拦截链事件（处理函数可就地改写 Payload 或拦截主流程）。
type ChainEvent struct {
	Event
	Blocked         bool   `json:"blocked"`
	Reason          string `json:"reason,omitempty"`
	ModifiedPayload any    `json:"modified_payload,omitempty"`
}

// EventHandler 处理异步事件。
type EventHandler func(ctx context.Context, ev Event)

// ChainEventHandler 处理同步拦截链事件（按优先级依次执行）。
type ChainEventHandler func(ctx context.Context, ev *ChainEvent) error

// EventPublisher 窄接口：仅用于向总线发布事件。
type EventPublisher interface {
	Publish(ctx context.Context, eventType EventType, payload any)
	DispatchChain(ctx context.Context, eventType EventType, payload any) (*ChainEvent, error)
}

// EventBus 完整总线契约（供 L1/L2/L3 依赖倒置）。
type EventBus interface {
	EventPublisher
	Subscribe(eventType EventType, handler EventHandler) (unsubscribe func())
	SubscribeAll(handler EventHandler) (unsubscribe func())
	RegisterChain(eventType EventType, priority int, handler ChainEventHandler) (unregister func())
}
