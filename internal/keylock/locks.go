// Package keylock 提供动态并发信号量、基于 MediaRelPath 的细粒度路径互斥锁以及订阅双层锁，
// 属于 L1 基础设施层，仅依赖标准库与 L0 internal/domain。
package keylock

import (
	"context"
	"fmt"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// DynamicSemaphore 支持在运行期无重启热调节并发容量上限（移植自 NesutoMediaSys）。
type DynamicSemaphore struct {
	mu      sync.Mutex
	limit   int
	inUse   int
	waiters []chan struct{}
}

// NewDynamicSemaphore 创建初始上限为 limit 的动态信号量。
func NewDynamicSemaphore(limit int) *DynamicSemaphore {
	if limit < 1 {
		limit = 1
	}
	return &DynamicSemaphore{limit: limit}
}

// SetLimit 动态调整并发上限并立即唤醒排队的协程。
func (s *DynamicSemaphore) SetLimit(newLimit int) {
	if newLimit < 1 {
		newLimit = 1
	}
	s.mu.Lock()
	s.limit = newLimit
	s.wakeLocked()
	s.mu.Unlock()
}

// Limit 返回当前并发上限。
func (s *DynamicSemaphore) Limit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

// InUse 返回当前占用中的槽位数。
func (s *DynamicSemaphore) InUse() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inUse
}

// Acquire 获取一个并发槽位，支持 ctx 取消。
func (s *DynamicSemaphore) Acquire(ctx context.Context) error {
	s.mu.Lock()
	if len(s.waiters) == 0 && s.inUse < s.limit {
		s.inUse++
		s.mu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	s.waiters = append(s.waiters, ch)
	s.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		removed := false
		for i, w := range s.waiters {
			if w == ch {
				s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
				removed = true
				break
			}
		}
		if !removed {
			// 刚被唤醒就碰上 ctx.Done()：立即归还槽位并唤醒下一个等待者
			s.inUse--
			s.wakeLocked()
		}
		s.mu.Unlock()
		return ctx.Err()
	}
}

// Release 释放一个并发槽位。
func (s *DynamicSemaphore) Release() {
	s.mu.Lock()
	if s.inUse > 0 {
		s.inUse--
	}
	s.wakeLocked()
	s.mu.Unlock()
}

func (s *DynamicSemaphore) wakeLocked() {
	for len(s.waiters) > 0 && s.inUse < s.limit {
		next := s.waiters[0]
		s.waiters = s.waiters[1:]
		s.inUse++
		close(next)
	}
}

type keyedEntry struct {
	ch   chan struct{}
	refs int
}

// KeyedMutex 按任意字符串键提供带引用计数自动回收与 ctx 超时取消能力的细粒度互斥锁。
type KeyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedEntry
}

// NewKeyedMutex 创建细粒度键控互斥锁表。
func NewKeyedMutex() *KeyedMutex {
	return &KeyedMutex{
		locks: make(map[string]*keyedEntry),
	}
}

// Acquire 获取 key 对应的互斥锁，支持 ctx 超时取消；调用返回的 unlock 函数释放并自动回收空闲条目。
func (k *KeyedMutex) Acquire(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	entry, ok := k.locks[key]
	if !ok {
		ch := make(chan struct{}, 1)
		ch <- struct{}{}
		entry = &keyedEntry{ch: ch}
		k.locks[key] = entry
	}
	entry.refs++
	k.mu.Unlock()

	select {
	case <-entry.ch:
		var once sync.Once
		return func() {
			once.Do(func() {
				k.mu.Lock()
				entry.refs--
				entry.ch <- struct{}{}
				if entry.refs == 0 {
					delete(k.locks, key)
				}
				k.mu.Unlock()
			})
		}, nil
	case <-ctx.Done():
		k.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
		return nil, ctx.Err()
	}
}

// ActiveCount 返回当前活跃锁键数量（用于监控与单测验证无泄漏）。
func (k *KeyedMutex) ActiveCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.locks)
}

// PathMutex 严格按 domain.MediaRelPath 互斥（用于整理上传、云端秒移与原子 .strm 写入防重）。
type PathMutex struct {
	km *KeyedMutex
}

// NewPathMutex 创建媒体相对路径互斥锁管理器。
func NewPathMutex() *PathMutex {
	return &PathMutex{km: NewKeyedMutex()}
}

// Acquire 锁定规范化后的 MediaRelPath。
func (p *PathMutex) Acquire(ctx context.Context, rel domain.MediaRelPath) (func(), error) {
	return p.km.Acquire(ctx, rel.String())
}

// AcquireRaw 先校验规范化 raw 路径再加锁。
func (p *PathMutex) AcquireRaw(ctx context.Context, raw string) (func(), error) {
	rel, err := domain.NewMediaRelPath(raw)
	if err != nil {
		return nil, err
	}
	return p.km.Acquire(ctx, rel.String())
}

// ActiveCount 返回当前持有的路径锁数量。
func (p *PathMutex) ActiveCount() int {
	return p.km.ActiveCount()
}

// SubscribeLock 严格遵循「全局字典锁 -> 单订阅锁」规范，保障多协程更新同一订阅时写前 Rebase 原子性。
type SubscribeLock struct {
	km *KeyedMutex
}

// NewSubscribeLock 创建订阅互斥锁管理器。
func NewSubscribeLock() *SubscribeLock {
	return &SubscribeLock{km: NewKeyedMutex()}
}

// Acquire 锁定指定 subscribeID（内部先短暂持字典锁登记引用，随后等待单订阅锁，绝不持字典锁等待）。
func (s *SubscribeLock) Acquire(ctx context.Context, subscribeID int64) (func(), error) {
	return s.km.Acquire(ctx, fmt.Sprintf("sub:%d", subscribeID))
}

// ActiveCount 返回当前活跃的订阅锁数量。
func (s *SubscribeLock) ActiveCount() int {
	return s.km.ActiveCount()
}
