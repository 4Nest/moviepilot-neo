package eventbus_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
)

func TestBusAsyncAndChain(t *testing.T) {
	bus := eventbus.New(16)
	defer bus.Close()

	var received atomic.Int32
	done := make(chan struct{}, 2)
	unsub := bus.Subscribe(domain.EventTransferComplete, func(_ context.Context, ev domain.Event) {
		if ev.Payload == "ok" {
			received.Add(1)
			done <- struct{}{}
		}
	})
	defer unsub()

	bus.Publish(context.Background(), domain.EventTransferComplete, "ok")
	bus.Publish(context.Background(), domain.EventTransferFailed, "ignore")

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("未收到异步事件")
	}
	if received.Load() != 1 {
		t.Fatalf("期望收到 1 条事件，实际 %d", received.Load())
	}

	// 同步 ChainEvent 优先级与阻断短路测试
	order := []int{}
	bus.RegisterChain(domain.EventSubscribeIntercept, 20, func(_ context.Context, ev *domain.ChainEvent) error {
		order = append(order, 20)
		return nil
	})
	bus.RegisterChain(domain.EventSubscribeIntercept, 10, func(_ context.Context, ev *domain.ChainEvent) error {
		order = append(order, 10)
		ev.Blocked = true
		ev.Reason = "等待管理员审批"
		return nil
	})

	res, err := bus.DispatchChain(context.Background(), domain.EventSubscribeIntercept, map[string]any{"name": "Dune"})
	if err != nil {
		t.Fatalf("DispatchChain 返回异常: %v", err)
	}
	if !res.Blocked || res.Reason != "等待管理员审批" {
		t.Fatalf("ChainEvent 应被优先级 10 处理器阻断: %+v", res)
	}
	if len(order) != 1 || order[0] != 10 {
		t.Fatalf("优先级 20 处理器在被阻断后不应执行: order=%v", order)
	}
}

func TestBusNoDropBurstAndWaitIdle(t *testing.T) {
	// 故意传入极小初始容量 8 并突发 500 条事件，确认零丢弃且 WaitIdle 等待级联完成
	bus := eventbus.New(8)
	defer bus.Close()

	var stage1 atomic.Int32
	var stage2 atomic.Int32
	unsub1 := bus.Subscribe(domain.EventTransferComplete, func(ctx context.Context, _ domain.Event) {
		time.Sleep(50 * time.Microsecond)
		stage1.Add(1)
		bus.Publish(ctx, domain.EventSubscribeComplete, "cascade")
	})
	defer unsub1()
	unsub2 := bus.Subscribe(domain.EventSubscribeComplete, func(_ context.Context, _ domain.Event) {
		stage2.Add(1)
	})
	defer unsub2()

	const total = 500
	for i := 0; i < total; i++ {
		bus.Publish(context.Background(), domain.EventTransferComplete, i)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := bus.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle 失败: %v", err)
	}
	if bus.DroppedCount() != 0 {
		t.Fatalf("突发事件不应丢弃，dropped=%d", bus.DroppedCount())
	}
	if got := stage1.Load(); got != total {
		t.Fatalf("stage1 应消费全部 %d 条事件，实际 %d", total, got)
	}
	if got := stage2.Load(); got != total {
		t.Fatalf("级联 stage2 应消费全部 %d 条事件，实际 %d", total, got)
	}
}
