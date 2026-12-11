package notify

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

type stubNotifyChannel struct {
	name string
	err  error
}

func (c *stubNotifyChannel) Name() string { return c.name }
func (c *stubNotifyChannel) Send(context.Context, domain.NotificationMessage) (string, error) {
	if c.err != nil {
		return "", c.err
	}
	return "msg-1", nil
}
func (c *stubNotifyChannel) Edit(context.Context, domain.NotificationMessage) error { return c.err }

func TestNotifyDispatcherStructuredLogging(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	d := NewDispatcher(QueueOptions{
		Capacity:       1,
		MaxRetries:     0,
		BaseRetryDelay: time.Millisecond,
		Logger:         logMgr.Logger(domain.ScopeNotification),
	})
	d.Register(&stubNotifyChannel{name: "telegram"})
	d.Register(&stubNotifyChannel{name: "wecom", err: &HTTPStatusError{Channel: "wecom", StatusCode: http.StatusBadRequest, Body: "invalid corp"}})

	ctx := logging.WithTraceID(context.Background(), "trace-notify-001")
	if _, err := d.Send(ctx, domain.NotificationMessage{Channel: "telegram", MType: "订阅", Title: "追更通知"}); err != nil {
		t.Fatal(err)
	}
	_, _ = d.Send(ctx, domain.NotificationMessage{Channel: "wecom", MType: "订阅", Title: "失败通知"})

	// 制造队列满丢弃告警
	_ = d.Enqueue(domain.NotificationMessage{Channel: "telegram", Title: "占坑消息"})
	if err := d.Enqueue(domain.NotificationMessage{Channel: "telegram", Title: "溢出消息"}); err != ErrQueueFull {
		t.Fatalf("期望 ErrQueueFull，实际=%v", err)
	}

	res, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeNotification, Limit: 20})
	var hasOK, hasFail, hasDrop bool
	for _, rec := range res.Items {
		if rec.Level == "INFO" && strings.Contains(rec.Message, "通知发送成功[telegram]") {
			hasOK = true
		}
		if rec.Level == "ERROR" && strings.Contains(rec.Message, "通知发送失败[wecom]") {
			hasFail = true
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "异步通知队列已满") {
			hasDrop = true
		}
	}
	if !hasOK || !hasFail || !hasDrop {
		t.Fatalf("notify 日志覆盖不足: ok=%v fail=%v drop=%v items=%+v", hasOK, hasFail, hasDrop, res.Items)
	}
}
