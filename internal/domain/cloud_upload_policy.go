package domain

import "strings"

// NonRapidStrategy 定义本地文件未命中 115 秒传时的处理方案（参考 Muvyo 上传与预处理策略）。
type NonRapidStrategy string

const (
	// NonRapidDirect 秒传未命中后立即走 115 OSS 分片上传。
	NonRapidDirect NonRapidStrategy = "direct"
	// NonRapidDelayThenUpload 延迟等待并在等待期定期重试秒传，超时未命中再转入实传（Muvyo 经典方案）。
	NonRapidDelayThenUpload NonRapidStrategy = "delay_then_upload"
	// NonRapidRapidOnly 仅允许秒传，未命中时不消耗上行带宽直接跳过。
	NonRapidRapidOnly NonRapidStrategy = "rapid_only"
)

// NormalizeNonRapidStrategy 规范化非秒传处理策略。
func NormalizeNonRapidStrategy(raw string) NonRapidStrategy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "delay", "delay_then_upload", "delayed", "wait_rapid":
		return NonRapidDelayThenUpload
	case "rapid_only", "only_rapid", "instant_only", "skip":
		return NonRapidRapidOnly
	case "direct", "upload", "immediate":
		return NonRapidDirect
	default:
		return NonRapidDirect
	}
}

// Cloud115UploadPolicy 描述全局 115 秒传与分片上传策略配置（持久化于 systemconfig: Cloud115UploadPolicy）。
type Cloud115UploadPolicy struct {
	// NonRapidStrategy 未命中秒传时的默认策略：direct | delay_then_upload | rapid_only。
	NonRapidStrategy NonRapidStrategy `json:"non_rapid_strategy"`
	// CheckInstantUpload 是否先预校验秒传（默认 true）。
	CheckInstantUpload bool `json:"check_instant_upload"`
	// DelayUploadSeconds 延迟上传等待时间（秒），默认 3600（1 小时）；0 表示立即上传。
	DelayUploadSeconds int `json:"delay_upload_seconds"`
	// InstantCheckInterval 延迟等待期间的秒传重试间隔（秒），默认 300（5 分钟）。
	InstantCheckInterval int `json:"instant_check_interval"`
	// InstantCheckCount 延迟等待期间最多重试秒传次数，默认 3；0 表示等待期间不重试。
	InstantCheckCount int `json:"instant_check_count"`
	// SmallFileThresholdMB 小文件直传阈值（MB），小于此值跳过延迟直接上传，默认 100；0 表示不跳过。
	SmallFileThresholdMB int `json:"small_file_threshold_mb"`
	// PreUploadLocalStrm 延迟等待上传期间先生成指向本地源文件的临时 STRM，传完后无缝切换 115 云盘 STRM。
	PreUploadLocalStrm bool `json:"pre_upload_local_strm"`
	// MaxUploadTasks 最大并发分片上传任务数，默认 2（范围 1~6）。
	MaxUploadTasks int `json:"max_upload_tasks"`
	// UploadRetryCount 分片上传失败自动重试次数，默认 3（范围 0~10）。
	UploadRetryCount int `json:"upload_retry_count"`
	// UploadRetryInterval 上传失败重试间隔（秒），默认 60。
	UploadRetryInterval int `json:"upload_retry_interval"`
}

// DefaultCloud115UploadPolicy 返回安全且贴合 115 实战的默认策略。
func DefaultCloud115UploadPolicy() Cloud115UploadPolicy {
	return Cloud115UploadPolicy{
		NonRapidStrategy:     NonRapidDirect,
		CheckInstantUpload:   true,
		DelayUploadSeconds:   3600,
		InstantCheckInterval: 300,
		InstantCheckCount:    3,
		SmallFileThresholdMB: 100,
		PreUploadLocalStrm:   false,
		MaxUploadTasks:       2,
		UploadRetryCount:     3,
		UploadRetryInterval:  60,
	}
}

// Normalized 对配置项做边界约束，避免非法负值或零并发死锁。
func (p Cloud115UploadPolicy) Normalized() Cloud115UploadPolicy {
	out := p
	out.NonRapidStrategy = NormalizeNonRapidStrategy(string(out.NonRapidStrategy))
	if out.DelayUploadSeconds < 0 {
		out.DelayUploadSeconds = 0
	}
	if out.DelayUploadSeconds > 86400*7 {
		out.DelayUploadSeconds = 86400 * 7
	}
	if out.InstantCheckInterval < 10 {
		if out.InstantCheckInterval <= 0 {
			out.InstantCheckInterval = 300
		} else {
			out.InstantCheckInterval = 10
		}
	}
	if out.InstantCheckCount < 0 {
		out.InstantCheckCount = 0
	}
	if out.InstantCheckCount > 50 {
		out.InstantCheckCount = 50
	}
	if out.SmallFileThresholdMB < 0 {
		out.SmallFileThresholdMB = 0
	}
	if out.MaxUploadTasks <= 0 {
		out.MaxUploadTasks = 2
	}
	if out.MaxUploadTasks > 6 {
		out.MaxUploadTasks = 6
	}
	if out.UploadRetryCount < 0 {
		out.UploadRetryCount = 0
	}
	if out.UploadRetryCount > 10 {
		out.UploadRetryCount = 10
	}
	if out.UploadRetryInterval < 5 {
		if out.UploadRetryInterval <= 0 {
			out.UploadRetryInterval = 60
		} else {
			out.UploadRetryInterval = 5
		}
	}
	return out
}
