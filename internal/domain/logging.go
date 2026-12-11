package domain

import "time"

// NeoLog v2 13 个精准隔离日志板块常量。
const (
	ScopeAll          = "all"
	ScopeSubscribe    = "subscribe"
	ScopeSearch       = "search"
	ScopeDownload     = "download"
	ScopeTransfer     = "transfer"
	ScopeCloud115     = "cloud115"
	ScopeMediaProxy   = "mediaproxy"
	ScopeMetadata     = "metadata"
	ScopeMediaServer  = "mediaserver"
	ScopeWorkflow     = "workflow"
	ScopeNotification = "notification"
	ScopePlugin       = "plugin"
	ScopeSystem       = "system"
)

// CoreLogScopes 返回 13 个标准核心日志板块列表（按展示顺序）。
func CoreLogScopes() []string {
	return []string{
		ScopeAll,
		ScopeSubscribe,
		ScopeSearch,
		ScopeDownload,
		ScopeTransfer,
		ScopeCloud115,
		ScopeMediaProxy,
		ScopeMetadata,
		ScopeMediaServer,
		ScopeWorkflow,
		ScopeNotification,
		ScopePlugin,
		ScopeSystem,
	}
}

// LogRecord 表示 NeoLog v2 单条结构化 JSONL 日志事件。
type LogRecord struct {
	Seq             int64          `json:"seq"`
	TimestampMs     int64          `json:"ts_ms"`
	Timestamp       string         `json:"timestamp"`
	Level           string         `json:"level"`
	Scope           string         `json:"scope"`
	Message         string         `json:"msg"`
	TraceID         string         `json:"trace_id,omitempty"`
	SpanMs          int64          `json:"span_ms,omitempty"`
	SuppressedCount int            `json:"suppressed_count,omitempty"`
	Fields          map[string]any `json:"fields,omitempty"`
}

// LogScopeStatus 表示单个日志板块的运行态摘要（含 1 小时内红/黄告警计数、磁盘占用及临时调级状态）。
type LogScopeStatus struct {
	Scope          string     `json:"scope"`
	Label          string     `json:"label"`
	Level          string     `json:"level"`
	DefaultLevel   string     `json:"default_level"`
	OverrideUntil  *time.Time `json:"override_until,omitempty"`
	ErrorCount1h   int        `json:"error_count_1h"`
	WarningCount1h int        `json:"warning_count_1h"`
	TotalBuffered  int        `json:"total_buffered"`
	FileSize       int64      `json:"file_size"`
}

// LogQueryParams 定义 /api/v1/logging/query 结构化倒序游标查询参数。
type LogQueryParams struct {
	Scope      string `json:"scope"`
	Level      string `json:"level,omitempty"`
	Keyword    string `json:"keyword,omitempty"`
	TraceID    string `json:"trace_id,omitempty"`
	Site       string `json:"site,omitempty"`
	SubID      string `json:"sub_id,omitempty"`
	WorkflowID string `json:"wf_id,omitempty"`
	TransferID string `json:"transfer_id,omitempty"`
	PickCode   string `json:"pick_code,omitempty"`
	BeforeSeq  int64  `json:"before_seq,omitempty"`
	AfterSeq   int64  `json:"after_seq,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}
