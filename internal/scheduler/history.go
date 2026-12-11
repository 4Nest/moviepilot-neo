package scheduler

import (
	"context"
	"sort"
	"sync"
)

const (
	// DefaultHistoryKeepPerJob 每个任务默认滚动保留最新 20 条运行历史（对齐存量 schedulerhistory 表）。
	DefaultHistoryKeepPerJob = 20

	// StatusSuccess / StatusFailed / StatusSkipped 任务单次执行历史状态枚举。
	StatusSuccess = "success"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

// HistoryRecord 对应存量 schedulerhistory 表语义的单条任务执行历史。
type HistoryRecord struct {
	ID         int64  `json:"id"`
	JobID      string `json:"job_id"`
	Name       string `json:"name,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Status     string `json:"status"` // success | failed | skipped
	Success    bool   `json:"success"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at"`
	Error      string `json:"error,omitempty"`
}

// HistoryStore 定义定时任务执行历史的持久化窄接口（由 L1/L4 适配 DB，默认提供内存实现）。
type HistoryStore interface {
	Record(ctx context.Context, rec HistoryRecord, keepPerJob int) (HistoryRecord, error)
	ListRecent(ctx context.Context, limit int, failedOnly bool) ([]HistoryRecord, error)
	ListByJob(ctx context.Context, jobID string, limit int) ([]HistoryRecord, error)
}

// MemoryHistoryStore 线程安全的内存运行历史存储，按 job_id 严格滚动保留最新 keepPerJob 条。
type MemoryHistoryStore struct {
	mu      sync.RWMutex
	nextID  int64
	byJob   map[string][]HistoryRecord
}

// NewMemoryHistoryStore 创建内存调度历史存储。
func NewMemoryHistoryStore() *MemoryHistoryStore {
	return &MemoryHistoryStore{
		byJob: make(map[string][]HistoryRecord),
	}
}

// Record 写入一条历史记录，并对同一 job_id 滚动裁剪保留最新 keepPerJob 条。
func (s *MemoryHistoryStore) Record(_ context.Context, rec HistoryRecord, keepPerJob int) (HistoryRecord, error) {
	if keepPerJob <= 0 {
		keepPerJob = DefaultHistoryKeepPerJob
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	rec.ID = s.nextID
	if rec.Status == "" {
		if rec.Success {
			rec.Status = StatusSuccess
		} else {
			rec.Status = StatusFailed
		}
	}
	list := append(s.byJob[rec.JobID], rec)
	if len(list) > keepPerJob {
		list = list[len(list)-keepPerJob:]
	}
	s.byJob[rec.JobID] = list
	return rec, nil
}

// ListRecent 按完成时间与 ID 倒序返回最近执行历史。
func (s *MemoryHistoryStore) ListRecent(_ context.Context, limit int, failedOnly bool) ([]HistoryRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	s.mu.RLock()
	var all []HistoryRecord
	for _, list := range s.byJob {
		for _, rec := range list {
			if failedOnly && rec.Status != StatusFailed {
				continue
			}
			all = append(all, rec)
		}
	}
	s.mu.RUnlock()

	sort.Slice(all, func(i, j int) bool {
		if all[i].FinishedAt != all[j].FinishedAt {
			return all[i].FinishedAt > all[j].FinishedAt
		}
		return all[i].ID > all[j].ID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// ListByJob 按完成时间倒序返回单个 job_id 的历史记录。
func (s *MemoryHistoryStore) ListByJob(_ context.Context, jobID string, limit int) ([]HistoryRecord, error) {
	if limit <= 0 {
		limit = DefaultHistoryKeepPerJob
	}
	s.mu.RLock()
	list := s.byJob[jobID]
	out := make([]HistoryRecord, len(list))
	copy(out, list)
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].FinishedAt != out[j].FinishedAt {
			return out[i].FinishedAt > out[j].FinishedAt
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
