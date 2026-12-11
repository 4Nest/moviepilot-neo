// Package logging 实现 NeoLog v2 结构化可观测日志引擎：
// Go slog NDJSON + zstd 归档轮转、13 隔离板块（metadata/mediaproxy 高频降噪）、
// 免重启分板块动态调级（自动 TTL 回落）、5s 突发重复折叠（Burst Guard）、
// context trace_id/span_ms 穿透、出口深度脱敏、事件驱动 SSE 订阅与诊断包导出。
// 本包属于 L1 基础设施层，仅依赖标准库、klauspost/compress/zstd 与 L0 internal/domain。
package logging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"
)

type ctxKey int

const (
	ctxKeyTraceID ctxKey = iota + 1
	ctxKeySpanStart
	ctxKeyScope
)

// NewTraceID 生成 16 字节十六进制（32 字符）随机链路追踪 ID。
func NewTraceID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// WithTraceID 将 trace_id 注入 context，贯穿全链路日志与 SSE 聚合。
func WithTraceID(ctx context.Context, traceID string) context.Context {
	if traceID == "" {
		traceID = NewTraceID()
	}
	return context.WithValue(ctx, ctxKeyTraceID, traceID)
}

// EnsureTraceID 确保 context 携带 trace_id，若尚未存在则自动生成并注入。
func EnsureTraceID(ctx context.Context) (context.Context, string) {
	if existing := TraceIDFromContext(ctx); existing != "" {
		return ctx, existing
	}
	id := NewTraceID()
	return WithTraceID(ctx, id), id
}

// TraceIDFromContext 从 context 读取 trace_id。
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(ctxKeyTraceID).(string); ok {
		return v
	}
	return ""
}

// WithSpanStart 在 context 中记录当前操作起始时刻，日志写出时自动计算 span_ms。
func WithSpanStart(ctx context.Context, start time.Time) context.Context {
	if start.IsZero() {
		start = time.Now()
	}
	return context.WithValue(ctx, ctxKeySpanStart, start)
}

// SpanMsFromContext 计算从 WithSpanStart 至今经过的毫秒数（未设置时返回 0）。
func SpanMsFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	if start, ok := ctx.Value(ctxKeySpanStart).(time.Time); ok && !start.IsZero() {
		ms := time.Since(start).Milliseconds()
		if ms < 0 {
			return 0
		}
		return ms
	}
	return 0
}

// WithScope 在 context 中绑定默认日志板块。
func WithScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, ctxKeyScope, scope)
}

// ScopeFromContext 读取 context 中绑定的日志板块。
func ScopeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(ctxKeyScope).(string); ok {
		return v
	}
	return ""
}
