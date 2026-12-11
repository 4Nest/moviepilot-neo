package auth

import (
	"strings"
	"sync"
	"time"
)

type rateKey struct {
	dim   string // "ip" | "account"
	scope string
	val   string
}

// RateLimiter 提供线程安全、按客户端 IP 与账号双维度的认证与 MFA 防爆破滑动窗口限流器。
type RateLimiter struct {
	mu                 sync.Mutex
	window             time.Duration
	maxAccountFailures int
	maxIPFailures      int
	maxBuckets         int
	buckets            map[rateKey][]time.Time
}

// NewRateLimiter 创建滑动窗口限流器（默认 5 分钟窗口、单账号 8 次、单 IP 25 次）。
func NewRateLimiter(window time.Duration, maxAccountFailures, maxIPFailures int) *RateLimiter {
	if window <= 0 {
		window = 5 * time.Minute
	}
	if maxAccountFailures <= 0 {
		maxAccountFailures = 8
	}
	if maxIPFailures <= 0 {
		maxIPFailures = 25
	}
	return &RateLimiter{
		window:             window,
		maxAccountFailures: maxAccountFailures,
		maxIPFailures:      maxIPFailures,
		maxBuckets:         4096,
		buckets:            make(map[rateKey][]time.Time),
	}
}

func (l *RateLimiter) prune(ts []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(ts) && !ts[i].After(cutoff) {
		i++
	}
	if i == 0 {
		return ts
	}
	return append(ts[:0], ts[i:]...)
}

func (l *RateLimiter) evictIfNeededLocked(now time.Time) {
	if len(l.buckets) < l.maxBuckets {
		return
	}
	cutoff := now.Add(-l.window)
	for k, ts := range l.buckets {
		pruned := l.prune(ts, cutoff)
		if len(pruned) == 0 {
			delete(l.buckets, k)
		} else {
			l.buckets[k] = pruned
		}
	}
	for len(l.buckets) >= l.maxBuckets {
		for k := range l.buckets {
			delete(l.buckets, k)
			break
		}
	}
}

// Check 检查是否触发限流；若被限流返回 (false, retryAfterSeconds)。
func (l *RateLimiter) Check(scope, clientIP, account string) (allowed bool, retryAfter int) {
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	type checkItem struct {
		key   rateKey
		limit int
	}
	var checks []checkItem
	if ip := strings.TrimSpace(clientIP); ip != "" {
		checks = append(checks, checkItem{key: rateKey{"ip", scope, ip}, limit: l.maxIPFailures})
	}
	if acc := strings.ToLower(strings.TrimSpace(account)); acc != "" {
		checks = append(checks, checkItem{key: rateKey{"account", scope, acc}, limit: l.maxAccountFailures})
	}

	maxWait := 0
	for _, c := range checks {
		ts, ok := l.buckets[c.key]
		if !ok {
			continue
		}
		ts = l.prune(ts, cutoff)
		if len(ts) == 0 {
			delete(l.buckets, c.key)
			continue
		}
		l.buckets[c.key] = ts
		if len(ts) >= c.limit {
			rem := int(l.window.Seconds() - now.Sub(ts[0]).Seconds())
			if rem < 1 {
				rem = 1
			}
			if rem > maxWait {
				maxWait = rem
			}
		}
	}
	if maxWait > 0 {
		return false, maxWait
	}
	return true, 0
}

// RecordFailure 记录一次失败的登录或 MFA 尝试。
func (l *RateLimiter) RecordFailure(scope, clientIP, account string) {
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.evictIfNeededLocked(now)

	if ip := strings.TrimSpace(clientIP); ip != "" {
		k := rateKey{"ip", scope, ip}
		l.buckets[k] = append(l.prune(l.buckets[k], cutoff), now)
	}
	if acc := strings.ToLower(strings.TrimSpace(account)); acc != "" {
		k := rateKey{"account", scope, acc}
		l.buckets[k] = append(l.prune(l.buckets[k], cutoff), now)
	}
}

// RecordSuccess 登录成功后仅清理账号维度失败计数（保留 IP 维度防分布式撞库）。
func (l *RateLimiter) RecordSuccess(scope, account string) {
	acc := strings.ToLower(strings.TrimSpace(account))
	if acc == "" {
		return
	}
	l.mu.Lock()
	delete(l.buckets, rateKey{"account", scope, acc})
	l.mu.Unlock()
}

// Reset 清空全部限流桶（用于单测隔离）。
func (l *RateLimiter) Reset() {
	l.mu.Lock()
	clear(l.buckets)
	l.mu.Unlock()
}
