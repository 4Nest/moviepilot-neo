package cloud115

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// RateBucketKind 区分 115 目录/通用 API (3 QPS) 与直链 downurl (1 QPS) 两套独立限流桶。
type RateBucketKind int

const (
	BucketAPI RateBucketKind = iota
	BucketDownURL
)

type qosWaiter struct {
	priority domain.QoSPriority
	bucket   RateBucketKind
	ch       chan struct{}
	canceled bool
}

// tokenBucket 是轻量无外部依赖的平滑令牌桶。
type tokenBucket struct {
	mu       sync.Mutex
	rate     float64 // tokens per second
	capacity float64
	tokens   float64
	last     time.Time
}

func newTokenBucket(qps float64) *tokenBucket {
	if qps <= 0 {
		qps = 1
	}
	capVal := math.Max(1, qps)
	return &tokenBucket{
		rate:     qps,
		capacity: capVal,
		tokens:   capVal,
		last:     time.Now(),
	}
}

func (b *tokenBucket) tryTake(now time.Time) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(b.capacity, b.tokens+elapsed*b.rate)
		b.last = now
	}
	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true, 0
	}
	need := (1.0 - b.tokens) / b.rate
	wait := time.Duration(need * float64(time.Second))
	if wait < time.Millisecond {
		wait = time.Millisecond
	}
	return false, wait
}

// QoSScheduler 实现 P0 > P1 > P2 严格三级抢占队列、双独立 QPS 令牌桶与 CloudGuard 风控护盾。
type QoSScheduler struct {
	storageSlug string
	cooldown    time.Duration
	publisher   domain.EventPublisher
	notifier    domain.NotificationSender
	logger      *slog.Logger

	mu        sync.Mutex
	queues    [2][3][]*qosWaiter // [bucket][priority]
	buckets   [2]*tokenBucket
	dispatchW [2]bool

	// CloudGuard 全局熔断状态
	guardMu           sync.RWMutex
	guardUntil        time.Time
	guardReason       string
	guardActiveLogged bool
	channelCoolMu     sync.RWMutex
	channelCool       map[string]time.Time // openapi | cookie:<id> -> cooldown end

	// 可观测统计
	p0Count atomic.Int64
	p1Count atomic.Int64
	p2Count atomic.Int64
	frozen  atomic.Int64

	closed chan struct{}
	once   sync.Once
}

// NewQoSScheduler 创建 115 三级 QoS 抢占调度器与 CloudGuard 护盾。
func NewQoSScheduler(storageSlug string, apiQPS, downURLQPS float64, cooldown time.Duration, pub domain.EventPublisher, notifier domain.NotificationSender) *QoSScheduler {
	if cooldown <= 0 {
		cooldown = DefaultGuardCooldown
	}
	return &QoSScheduler{
		storageSlug: storageSlug,
		cooldown:    cooldown,
		publisher:   pub,
		notifier:    notifier,
		buckets: [2]*tokenBucket{
			BucketAPI:     newTokenBucket(apiQPS),
			BucketDownURL: newTokenBucket(downURLQPS),
		},
		channelCool: make(map[string]time.Time),
		closed:      make(chan struct{}),
	}
}

// Close 停止调度器内部唤醒协程。
func (s *QoSScheduler) Close() {
	s.once.Do(func() {
		close(s.closed)
	})
}

// SetLogger 注入 115 云盘板块结构化日志记录器。
func (s *QoSScheduler) SetLogger(l *slog.Logger) {
	if s == nil {
		return
	}
	s.guardMu.Lock()
	s.logger = l
	s.guardMu.Unlock()
}

// Acquire 按优先级（P0 > P1 > P2）和目标桶获取一次 115 API 调用配额。
// 当 CloudGuard 处于全局熔断冷却期时，所有 P1/P2 立即返回 ErrCloudGuardFrozen 冻结保号，绝不消耗令牌。
func (s *QoSScheduler) Acquire(ctx context.Context, priority domain.QoSPriority, bucket RateBucketKind) error {
	if priority < domain.QoSP0Realtime {
		priority = domain.QoSP0Realtime
	}
	if priority > domain.QoSP2Backfill {
		priority = domain.QoSP2Backfill
	}
	if bucket != BucketAPI && bucket != BucketDownURL {
		bucket = BucketAPI
	}

	// 风控熔断检查：冻结 P1/P2
	if s.IsGlobalGuardActive() {
		if priority >= domain.QoSP1Transfer {
			s.frozen.Add(1)
			return ErrCloudGuardFrozen
		}
		// P0 同样不撞全局已触发的限流，交由调用方优先回退有效直链缓存
		return ErrCloudGuardTripped
	}

	// 若当前无更高优先级等待且令牌充足，快速直通（零协程开销）
	s.mu.Lock()
	if !s.hasHigherOrEqualWaitingLocked(bucket, priority) {
		if ok, _ := s.buckets[bucket].tryTake(time.Now()); ok {
			s.mu.Unlock()
			s.recordPriority(priority)
			return nil
		}
	}

	w := &qosWaiter{
		priority: priority,
		bucket:   bucket,
		ch:       make(chan struct{}),
	}
	s.queues[bucket][priority] = append(s.queues[bucket][priority], w)
	if !s.dispatchW[bucket] {
		s.dispatchW[bucket] = true
		go s.dispatchLoop(bucket)
	}
	s.mu.Unlock()

	select {
	case <-w.ch:
		// 唤醒后再次校验风控（等待期间可能已触发熔断）
		if s.IsGlobalGuardActive() {
			if priority >= domain.QoSP1Transfer {
				s.frozen.Add(1)
				return ErrCloudGuardFrozen
			}
			return ErrCloudGuardTripped
		}
		s.recordPriority(priority)
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		w.canceled = true
		s.mu.Unlock()
		return ctx.Err()
	case <-s.closed:
		return context.Canceled
	}
}

func (s *QoSScheduler) hasHigherOrEqualWaitingLocked(bucket RateBucketKind, p domain.QoSPriority) bool {
	for prio := domain.QoSP0Realtime; prio <= p; prio++ {
		if len(s.queues[bucket][prio]) > 0 {
			return true
		}
	}
	return false
}

func (s *QoSScheduler) dispatchLoop(bucket RateBucketKind) {
	for {
		s.mu.Lock()
		// 若全局熔断触发，立刻唤醒所有 P1/P2 等待者让其快速失败退出
		if s.IsGlobalGuardActive() {
			for prio := domain.QoSP0Realtime; prio <= domain.QoSP2Backfill; prio++ {
				for _, w := range s.queues[bucket][prio] {
					if !w.canceled {
						close(w.ch)
					}
				}
				s.queues[bucket][prio] = nil
			}
			s.dispatchW[bucket] = false
			s.mu.Unlock()
			return
		}

		// 严格按 P0 -> P1 -> P2 查找队首有效等待者
		var next *qosWaiter
		var nextPrio domain.QoSPriority
		for prio := domain.QoSP0Realtime; prio <= domain.QoSP2Backfill; prio++ {
			q := s.queues[bucket][prio]
			for len(q) > 0 && q[0].canceled {
				q = q[1:]
			}
			s.queues[bucket][prio] = q
			if len(q) > 0 {
				next = q[0]
				nextPrio = prio
				break
			}
		}

		if next == nil {
			s.dispatchW[bucket] = false
			s.mu.Unlock()
			return
		}

		ok, wait := s.buckets[bucket].tryTake(time.Now())
		if ok {
			s.queues[bucket][nextPrio] = s.queues[bucket][nextPrio][1:]
			close(next.ch)
			s.mu.Unlock()
			continue
		}
		s.mu.Unlock()

		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-s.closed:
			timer.Stop()
			return
		}
	}
}

func (s *QoSScheduler) recordPriority(p domain.QoSPriority) {
	switch p {
	case domain.QoSP0Realtime:
		s.p0Count.Add(1)
	case domain.QoSP1Transfer:
		s.p1Count.Add(1)
	default:
		s.p2Count.Add(1)
	}
}

// TripGuard 触发全局 CloudGuard 熔断冷却，冻结所有 P1/P2 保号并广播告警事件。
func (s *QoSScheduler) TripGuard(ctx context.Context, reason string, customCooldown time.Duration) {
	cd := customCooldown
	if cd <= 0 {
		cd = s.cooldown
	}
	until := time.Now().Add(cd)

	s.guardMu.Lock()
	alreadyTripped := time.Now().Before(s.guardUntil)
	if until.After(s.guardUntil) {
		s.guardUntil = until
	}
	s.guardReason = reason
	s.guardActiveLogged = true
	actualUntil := s.guardUntil
	logger := s.logger
	s.guardMu.Unlock()

	if !alreadyTripped {
		if logger != nil {
			logger.WarnContext(ctx, fmt.Sprintf("115 CloudGuard 风控冷却触发（冷却 %d 秒），已冻结 P1/P2 任务保号", int(cd.Seconds())),
				"storage", s.storageSlug,
				"reason", reason,
				"cooldown_sec", int(cd.Seconds()),
			)
		}
		state := domain.CloudGuardState{
			Tripped:     true,
			Reason:      reason,
			CooldownEnd: &actualUntil,
			FrozenP1P2:  true,
		}
		if s.publisher != nil {
			s.publisher.Publish(ctx, domain.EventCloudGuardTrip, map[string]any{
				"storage_slug": s.storageSlug,
				"state":        state,
			})
		}
		if s.notifier != nil {
			_, _ = s.notifier.Send(ctx, domain.NotificationMessage{
				Channel: "telegram",
				MType:   "系统通知",
				Title:   "115 CloudGuard 风控护盾触发",
				Text:    "存储 [" + s.storageSlug + "] 触发限流冷却（原因：" + reason + "），已自动冻结 P1/P2 后台任务保号，P0 播放优先使用直链缓存。",
			})
		}
	}
}

// ResetGuard 手动解除全局 CloudGuard 熔断（用于管理台人工恢复或测试）。
func (s *QoSScheduler) ResetGuard() {
	s.guardMu.Lock()
	wasActive := s.guardActiveLogged || time.Now().Before(s.guardUntil)
	logger := s.logger
	s.guardUntil = time.Time{}
	s.guardReason = ""
	s.guardActiveLogged = false
	s.guardMu.Unlock()
	if wasActive && logger != nil {
		logger.Info("115 CloudGuard 风控冷却已手动解除，恢复正常调度",
			"storage", s.storageSlug, "reason", "manual_reset")
	}
}

// IsGlobalGuardActive 返回当前是否处于全局风控冷却期；冷却期刚自然结束时自动记录一次恢复日志。
func (s *QoSScheduler) IsGlobalGuardActive() bool {
	now := time.Now()
	s.guardMu.RLock()
	active := now.Before(s.guardUntil)
	needRecoverLog := !active && s.guardActiveLogged
	s.guardMu.RUnlock()

	if needRecoverLog {
		s.guardMu.Lock()
		stillRecovered := !time.Now().Before(s.guardUntil) && s.guardActiveLogged
		var logger *slog.Logger
		if stillRecovered {
			s.guardActiveLogged = false
			logger = s.logger
		}
		s.guardMu.Unlock()
		if stillRecovered && logger != nil {
			logger.Info("115 CloudGuard 风控冷却已结束，自动恢复正常调度",
				"storage", s.storageSlug, "reason", "cooldown_expired")
		}
	}
	return active
}

// GuardState 返回标准化 L0 CloudGuardState 快照。
func (s *QoSScheduler) GuardState() domain.CloudGuardState {
	s.guardMu.RLock()
	defer s.guardMu.RUnlock()
	now := time.Now()
	if now.Before(s.guardUntil) {
		end := s.guardUntil
		return domain.CloudGuardState{
			Tripped:     true,
			Reason:      s.guardReason,
			CooldownEnd: &end,
			FrozenP1P2:  true,
		}
	}
	return domain.CloudGuardState{Tripped: false}
}

// CoolChannel 标记单个通道（如 "openapi" 或 "cookie:<id>"）进入独立冷却，支持另一通道热切。
func (s *QoSScheduler) CoolChannel(channelKey string, d time.Duration) {
	if d <= 0 {
		d = s.cooldown
	}
	now := time.Now()
	s.channelCoolMu.Lock()
	wasCooling := now.Before(s.channelCool[channelKey])
	s.channelCool[channelKey] = now.Add(d)
	s.channelCoolMu.Unlock()
	if !wasCooling {
		s.guardMu.RLock()
		logger := s.logger
		s.guardMu.RUnlock()
		if logger != nil {
			logger.Warn(fmt.Sprintf("115 通道[%s]触发限流，进入 %d 秒独立冷却", channelKey, int(d.Seconds())),
				"storage", s.storageSlug, "channel", channelKey, "cooldown_sec", int(d.Seconds()), "reason", "channel_rate_limited")
		}
	}
}

// IsChannelCooling 返回指定通道是否处于独立冷却期。
func (s *QoSScheduler) IsChannelCooling(channelKey string) bool {
	s.channelCoolMu.RLock()
	until := s.channelCool[channelKey]
	s.channelCoolMu.RUnlock()
	return time.Now().Before(until)
}

// Stats 返回调度器执行统计。
type QoSStats struct {
	P0Executed int64 `json:"p0_executed"`
	P1Executed int64 `json:"p1_executed"`
	P2Executed int64 `json:"p2_executed"`
	FrozenHits int64 `json:"frozen_hits"`
}

func (s *QoSScheduler) Stats() QoSStats {
	return QoSStats{
		P0Executed: s.p0Count.Load(),
		P1Executed: s.p1Count.Load(),
		P2Executed: s.p2Count.Load(),
		FrozenHits: s.frozen.Load(),
	}
}
