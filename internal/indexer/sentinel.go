package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	DefaultCircuitThreshold       = 3
	DefaultCircuitCooldown        = 30 * time.Minute
	DefaultHalfOpenProbeTimeout   = 120 * time.Second
)

// SentinelStatus 对外展示的站点熔断实时状态快照。
type SentinelStatus struct {
	Domain           string     `json:"domain"`
	ConsecutiveFails int        `json:"consecutive_fails"`
	CircuitOpen      bool       `json:"circuit_open"`
	CircuitUntil     *time.Time `json:"circuit_until,omitempty"`
	LastError        string     `json:"last_error,omitempty"`
	AuthFailed       bool       `json:"auth_failed,omitempty"`
}

type siteHealthState struct {
	consecutiveFails  int
	circuitUntil      *time.Time
	lastError         string
	authFailed        bool
	alerted           bool
	halfOpenInFlight  bool
	halfOpenStartedAt *time.Time
	halfOpenPending   bool
}

// SiteHealthSentinel 维护线程安全的站点连续失败熔断、半开单试探防惊群及鉴权失效即时止损。
type SiteHealthSentinel struct {
	mu              sync.Mutex
	enabled         bool
	threshold       int
	cooldown        time.Duration
	halfOpenTimeout time.Duration
	nowFunc         func() time.Time
	events          domain.EventPublisher
	logger          *slog.Logger
	states          map[string]*siteHealthState

	// 单站滑动窗口限流记录: domain -> 请求时间戳列表
	rateMu   sync.Mutex
	rateLogs map[string][]time.Time
}

// NewSiteHealthSentinel 创建站点健康哨兵实例。
func NewSiteHealthSentinel(events domain.EventPublisher) *SiteHealthSentinel {
	return &SiteHealthSentinel{
		enabled:         true,
		threshold:       DefaultCircuitThreshold,
		cooldown:        DefaultCircuitCooldown,
		halfOpenTimeout: DefaultHalfOpenProbeTimeout,
		nowFunc:         time.Now,
		events:          events,
		states:          make(map[string]*siteHealthState),
		rateLogs:        make(map[string][]time.Time),
	}
}

// Configure 热更新熔断开关、失败阈值与冷却时长。
func (s *SiteHealthSentinel) Configure(enabled bool, threshold int, cooldown time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = enabled
	if threshold >= 1 {
		s.threshold = threshold
	}
	if cooldown >= time.Minute {
		s.cooldown = cooldown
	}
}

// SetLogger 注入站点健康哨兵日志记录器（由 L4 装配 ScopeSearch）。
func (s *SiteHealthSentinel) SetLogger(l *slog.Logger) {
	if s != nil {
		s.mu.Lock()
		s.logger = l
		s.mu.Unlock()
	}
}

// RecordSuccess 清除站点全部异常与熔断状态。
func (s *SiteHealthSentinel) RecordSuccess(domainRaw string) {
	norm := NormalizeDomain(domainRaw)
	if norm == "" {
		return
	}
	s.mu.Lock()
	prev := s.states[norm]
	hadTripped := prev != nil && (prev.circuitUntil != nil || prev.alerted)
	logger := s.logger
	delete(s.states, norm)
	s.mu.Unlock()
	if hadTripped && logger != nil {
		logger.Info(fmt.Sprintf("站点[%s]恢复健康，已解除熔断", norm), "site", norm, "reason", "recovered")
	}
}

// RecordFailure 记录站点失败；若 authFailed=true 则立即熔断止损（严防过期 Cookie 狂撞风控封号）。
// 返回值表示本轮连续故障是否需要触发首次告警。
func (s *SiteHealthSentinel) RecordFailure(ctx context.Context, domainRaw, reason string, authFailed bool) bool {
	norm := NormalizeDomain(domainRaw)
	if norm == "" {
		return false
	}
	now := s.nowFunc()

	s.mu.Lock()
	st := s.states[norm]
	if st == nil {
		st = &siteHealthState{}
		s.states[norm] = st
	}
	st.halfOpenInFlight = false
	st.halfOpenStartedAt = nil
	st.halfOpenPending = false
	st.consecutiveFails++
	if reason != "" {
		st.lastError = reason
	}
	if authFailed {
		st.authFailed = true
	}

	if s.enabled && (authFailed || st.consecutiveFails >= s.threshold) {
		until := now.Add(s.cooldown)
		st.circuitUntil = &until
	} else if !s.enabled {
		st.circuitUntil = nil
	}

	shouldAlert := authFailed || st.consecutiveFails >= s.threshold
	alertDue := shouldAlert && !st.alerted
	if alertDue {
		st.alerted = true
	}
	untilCopy := st.circuitUntil
	fails := st.consecutiveFails
	cooldownMin := int(s.cooldown.Minutes())
	logger := s.logger
	s.mu.Unlock()

	if alertDue && logger != nil {
		logger.WarnContext(ctx, fmt.Sprintf("站点[%s]触发健康熔断（冷却 %d 分钟）", norm, cooldownMin),
			"site", norm,
			"reason", reason,
			"auth_failed", authFailed,
			"fails", fails,
			"cooldown_min", cooldownMin,
		)
	}
	if alertDue && s.events != nil {
		s.events.Publish(ctx, domain.EventSiteHealthTripped, map[string]any{
			"domain":            norm,
			"reason":            reason,
			"auth_failed":       authFailed,
			"consecutive_fails": fails,
			"circuit_until":     untilCopy,
		})
	}
	return alertDue
}

// ReleaseHalfOpen 半开试探未真正发出请求（例如命中站点流控）时释放占位并保留护栏防惊群。
func (s *SiteHealthSentinel) ReleaseHalfOpen(domainRaw string) {
	norm := NormalizeDomain(domainRaw)
	if norm == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.states[norm]; st != nil && st.halfOpenInFlight {
		st.halfOpenInFlight = false
		st.halfOpenStartedAt = nil
		st.halfOpenPending = true
	}
}

// IsCircuitOpen 判断站点是否处于熔断期；冷却到期后仅放行单个半开试探令牌。
func (s *SiteHealthSentinel) IsCircuitOpen(domainRaw string, consumeHalfOpen bool) (bool, *time.Time) {
	norm := NormalizeDomain(domainRaw)
	if norm == "" {
		return false, nil
	}
	now := s.nowFunc()

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return false, nil
	}
	st := s.states[norm]
	if st == nil {
		return false, nil
	}
	if st.circuitUntil != nil {
		if now.Before(*st.circuitUntil) {
			cp := *st.circuitUntil
			return true, &cp
		}
		if !consumeHalfOpen {
			return false, nil
		}
		st.circuitUntil = nil
		if s.threshold > 1 {
			st.consecutiveFails = s.threshold - 1
		} else {
			st.consecutiveFails = 0
		}
		st.halfOpenInFlight = true
		started := now
		st.halfOpenStartedAt = &started
		st.halfOpenPending = false
		return false, nil
	}
	if st.halfOpenInFlight {
		if st.halfOpenStartedAt != nil && now.Sub(*st.halfOpenStartedAt) < s.halfOpenTimeout {
			until := st.halfOpenStartedAt.Add(s.halfOpenTimeout)
			return true, &until
		}
		if !consumeHalfOpen {
			return false, nil
		}
		started := now
		st.halfOpenStartedAt = &started
		return false, nil
	}
	if st.halfOpenPending {
		if !consumeHalfOpen {
			return false, nil
		}
		st.halfOpenPending = false
		st.halfOpenInFlight = true
		started := now
		st.halfOpenStartedAt = &started
		return false, nil
	}
	return false, nil
}

// GetStatus 获取单个站点的熔断快照。
func (s *SiteHealthSentinel) GetStatus(domainRaw string) SentinelStatus {
	norm := NormalizeDomain(domainRaw)
	now := s.nowFunc()

	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.states[norm]
	if st == nil {
		return SentinelStatus{Domain: norm}
	}
	open := s.enabled && st.circuitUntil != nil && now.Before(*st.circuitUntil)
	out := SentinelStatus{
		Domain:           norm,
		ConsecutiveFails: st.consecutiveFails,
		CircuitOpen:      open,
		LastError:        st.lastError,
		AuthFailed:       st.authFailed,
	}
	if open && st.circuitUntil != nil {
		cp := *st.circuitUntil
		out.CircuitUntil = &cp
	}
	return out
}

// ResetAll 清空全部站点的熔断状态，返回清理数量。
func (s *SiteHealthSentinel) ResetAll() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.states)
	s.states = make(map[string]*siteHealthState)
	return n
}

// CheckRateLimit 检查站点滑动窗口流控（limitInterval 秒内最多 limitCount 次，每次至少间隔 limitSeconds 秒）。
// 返回 limited=true 表示应限流跳过。
func (s *SiteHealthSentinel) CheckRateLimit(domainRaw string, limitInterval, limitCount, limitSeconds int) (bool, string) {
	if limitInterval <= 0 && limitCount <= 0 && limitSeconds <= 0 {
		return false, ""
	}
	norm := NormalizeDomain(domainRaw)
	if norm == "" {
		return false, ""
	}
	now := s.nowFunc()

	s.rateMu.Lock()
	defer s.rateMu.Unlock()

	logs := s.rateLogs[norm]
	if limitSeconds > 0 && len(logs) > 0 {
		last := logs[len(logs)-1]
		if now.Sub(last) < time.Duration(limitSeconds)*time.Second {
			return true, "触发站点最小请求间隔流控"
		}
	}
	if limitInterval > 0 && limitCount > 0 {
		cutoff := now.Add(-time.Duration(limitInterval) * time.Second)
		kept := logs[:0]
		for _, ts := range logs {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		logs = kept
		if len(logs) >= limitCount {
			s.rateLogs[norm] = logs
			return true, "触发站点时间窗口次数流控"
		}
	}
	s.rateLogs[norm] = append(logs, now)
	return false, ""
}
