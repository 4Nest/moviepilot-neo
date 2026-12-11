package keylock_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/keylock"
)

func TestPathMutexAndAutoGC(t *testing.T) {
	pm := keylock.NewPathMutex()
	rel, err := domain.NewMediaRelPath("Anime/Frieren/Season 01/Frieren - S01E01.mkv")
	if err != nil {
		t.Fatal(err)
	}

	var inCritical atomic.Int32
	var maxOverlap atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := pm.Acquire(context.Background(), rel)
			if err != nil {
				t.Errorf("Acquire 失败: %v", err)
				return
			}
			cur := inCritical.Add(1)
			if cur > maxOverlap.Load() {
				maxOverlap.Store(cur)
			}
			time.Sleep(5 * time.Millisecond)
			inCritical.Add(-1)
			unlock()
		}()
	}
	wg.Wait()

	if maxOverlap.Load() != 1 {
		t.Fatalf("同一 MediaRelPath 发生并发进入临界区: maxOverlap=%d", maxOverlap.Load())
	}
	if pm.ActiveCount() != 0 {
		t.Fatalf("全部释放后应自动 GC 回收锁表，实际残留=%d", pm.ActiveCount())
	}
}

func TestDynamicSemaphoreHotResize(t *testing.T) {
	sem := keylock.NewDynamicSemaphore(1)
	if err := sem.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}

	acquired := make(chan struct{})
	go func() {
		if err := sem.Acquire(context.Background()); err == nil {
			close(acquired)
		}
	}()

	time.Sleep(15 * time.Millisecond)
	select {
	case <-acquired:
		t.Fatalf("容量为 1 时第二个协程不应提前获得槽位")
	default:
	}

	// 热扩容至 2，应立刻唤醒等待协程
	sem.SetLimit(2)
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatalf("热扩容后未唤醒等待协程")
	}
	sem.Release()
	sem.Release()
}

func TestSubscribeLockCancel(t *testing.T) {
	sl := keylock.NewSubscribeLock()
	unlock, err := sl.Acquire(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := sl.Acquire(ctx, 42); err == nil {
		t.Fatalf("应因超时取消返回错误")
	}
	unlock()
	if sl.ActiveCount() != 0 {
		t.Fatalf("锁释放后应清零: %d", sl.ActiveCount())
	}
}
