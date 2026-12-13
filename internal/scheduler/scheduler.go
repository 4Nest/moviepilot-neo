package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

// JobOutcome 描述一次定时任务执行后的结构化结果摘要，供调度器执行高信噪比降噪日志与进度汇总。
// 当定时触发执行成功且 Changed == false（空转无变更）时，调度器自动将结果日志降级为 DEBUG，不刷屏全局摘要 all。
type JobOutcome struct {
	Changed bool
	Summary string
	Metrics map[string]any
}

type jobOutcomeCtxKey struct{}

type jobOutcomeCollector struct {
	mu      sync.Mutex
	hasSet  bool
	outcome JobOutcome
}

// SetJobOutcome 由任务函数在执行期间或结束前调用，向调度器汇报本次是否产生实质变更、中文摘要及结构化指标。
func SetJobOutcome(ctx context.Context, out JobOutcome) {
	if ctx == nil {
		return
	}
	col, ok := ctx.Value(jobOutcomeCtxKey{}).(*jobOutcomeCollector)
	if !ok || col == nil {
		return
	}
	col.mu.Lock()
	defer col.mu.Unlock()
	col.hasSet = true
	if out.Changed {
		col.outcome.Changed = true
	}
	if out.Summary != "" {
		col.outcome.Summary = out.Summary
	}
	if len(out.Metrics) > 0 {
		if col.outcome.Metrics == nil {
			col.outcome.Metrics = make(map[string]any, len(out.Metrics))
		}
		for k, v := range out.Metrics {
			col.outcome.Metrics[k] = v
		}
	}
}

func (c *jobOutcomeCollector) snapshot() (JobOutcome, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := JobOutcome{
		Changed: c.outcome.Changed,
		Summary: c.outcome.Summary,
	}
	if len(c.outcome.Metrics) > 0 {
		cp.Metrics = make(map[string]any, len(c.outcome.Metrics))
		for k, v := range c.outcome.Metrics {
			cp.Metrics[k] = v
		}
	}
	return cp, c.hasSet
}

var (
	// ErrJobNotFound 请求手动触发或查询的任务不存在。
	ErrJobNotFound = errors.New("定时任务不存在")
	// ErrSchedulerStopped 调度器已停止时拒绝新调度或触发。
	ErrSchedulerStopped = errors.New("定时调度器已停止")
	// ErrJobSkipped 任务已在运行中，防重入锁跳过本次重叠执行。
	ErrJobSkipped = errors.New("定时任务正在运行，跳过重叠触发")
)

// ProgressReporter 允许长耗时任务向调度器回报实时进度百分比、说明文本与扩展数据。
type ProgressReporter func(percent float64, text string, data map[string]any)

// JobFunc 定义单个定时任务的可执行函数签名。
type JobFunc func(ctx context.Context, report ProgressReporter) error

// JobConfig 定义注册到调度器的任务配置。
type JobConfig struct {
	ID       string
	Name     string
	Provider string
	LogScope string
	Trigger  Trigger // 允许 nil（表示仅手动触发）
	Fn       JobFunc
}

// JobProgress 表示单个任务的实时运行进度快照。
type JobProgress struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Provider   string         `json:"provider"`
	Enable     bool           `json:"enable"`
	Value      float64        `json:"value"`
	Text       string         `json:"text,omitempty"`
	Status     string         `json:"status"` // waiting | running | success | failed | skipped
	Success    *bool          `json:"success,omitempty"`
	StartedAt  string         `json:"started_at,omitempty"`
	FinishedAt string         `json:"finished_at,omitempty"`
	Error      string         `json:"error,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

// JobInfo 表示面向前端/API 的定时任务列表条目。
type JobInfo struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Provider    string       `json:"provider"`
	Status      string       `json:"status"` // 正在运行 | 等待
	NextRun     string       `json:"next_run,omitempty"`
	NextRunAt   *time.Time   `json:"next_run_at,omitempty"`
	Trigger     string       `json:"trigger,omitempty"`
	LogScope    string       `json:"log_scope,omitempty"`
	Progress    *JobProgress `json:"progress_detail,omitempty"`
}

// RunResult 描述单次任务执行的返回结果。
type RunResult struct {
	JobID      string
	Status     string // success | failed | skipped
	StartedAt  time.Time
	FinishedAt time.Time
	Err        error
}

// Options 配置调度器可选依赖。
type Options struct {
	Location       *time.Location
	HistoryStore   HistoryStore
	KeepPerJob     int
	EventPublisher domain.EventPublisher
	Clock          func() time.Time
	Logger         func(scope string) *slog.Logger
}

type jobEntry struct {
	id       string
	name     string
	provider string
	logScope string
	trigger  Trigger
	fn       JobFunc

	running        atomic.Bool
	nextRun        time.Time
	lastStartedAt  string
	lastFinishedAt string
	lastError      string
	progress       JobProgress
}

// Scheduler 是防重入、支持热重载与优雅停机的 L3 纯 Go 定时任务调度器。
type Scheduler struct {
	location   *time.Location
	history    HistoryStore
	keepPerJob int
	events     domain.EventPublisher
	clock      func() time.Time
	loggerFn   func(scope string) *slog.Logger

	mu       sync.RWMutex
	jobs     map[string]*jobEntry
	started  bool
	stopping bool
	wakeupCh chan struct{}
	loopDone chan struct{}

	baseCtx    context.Context
	baseCancel context.CancelFunc
	inFlightWG sync.WaitGroup
}

// New 创建定时任务调度器实例。
func New(opts Options) *Scheduler {
	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}
	hist := opts.HistoryStore
	if hist == nil {
		hist = NewMemoryHistoryStore()
	}
	keep := opts.KeepPerJob
	if keep <= 0 {
		keep = DefaultHistoryKeepPerJob
	}
	clk := opts.Clock
	if clk == nil {
		clk = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		location:   loc,
		history:    hist,
		keepPerJob: keep,
		events:     opts.EventPublisher,
		clock:      clk,
		loggerFn:   opts.Logger,
		jobs:       make(map[string]*jobEntry),
		wakeupCh:   make(chan struct{}, 1),
		baseCtx:    ctx,
		baseCancel: cancel,
	}
}

// Register 注册或热更新一个定时任务；若该 job_id 当前正在运行，热更新时会完整保留运行态防重入。
func (s *Scheduler) Register(cfg JobConfig) error {
	if cfg.ID == "" {
		return errors.New("job_id 不能为空")
	}
	if cfg.Fn == nil {
		return fmt.Errorf("任务 %s 缺少执行函数", cfg.ID)
	}
	provider := cfg.Provider
	if provider == "" {
		provider = "[系统]"
	}
	name := cfg.Name
	if name == "" {
		name = cfg.ID
	}

	now := s.now()
	var nextRun time.Time
	if cfg.Trigger != nil {
		nextRun = cfg.Trigger.Next(now)
	}

	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return ErrSchedulerStopped
	}
	if existing, ok := s.jobs[cfg.ID]; ok {
		// 热更新复用同一 *jobEntry 实例，确保 existing.running 防重入原子位与正在运行快照绝不丢失！
		existing.name = name
		existing.provider = provider
		existing.logScope = cfg.LogScope
		existing.trigger = cfg.Trigger
		existing.fn = cfg.Fn
		existing.nextRun = nextRun
		existing.progress.Name = name
		existing.progress.Provider = provider
	} else {
		s.jobs[cfg.ID] = &jobEntry{
			id:       cfg.ID,
			name:     name,
			provider: provider,
			logScope: cfg.LogScope,
			trigger:  cfg.Trigger,
			fn:       cfg.Fn,
			nextRun:  nextRun,
			progress: JobProgress{
				ID:       cfg.ID,
				Name:     name,
				Provider: provider,
				Status:   "waiting",
			},
		}
	}
	s.mu.Unlock()
	s.signalWakeup()
	return nil
}

// Unregister 移除指定定时任务（不影响其已在途执行的那一轮任务收敛）。
func (s *Scheduler) Unregister(jobID string) bool {
	s.mu.Lock()
	_, ok := s.jobs[jobID]
	if ok {
		delete(s.jobs, jobID)
	}
	s.mu.Unlock()
	if ok {
		s.signalWakeup()
	}
	return ok
}

// UpdateJobTrigger 热更新已注册定时任务的触发器或将其置为禁用（trig == nil 时仅允许手动触发）。
func (s *Scheduler) UpdateJobTrigger(jobID string, trig Trigger) bool {
	s.mu.Lock()
	entry, ok := s.jobs[jobID]
	if ok {
		entry.trigger = trig
		if trig != nil {
			entry.nextRun = trig.Next(s.now())
		} else {
			entry.nextRun = time.Time{}
		}
	}
	s.mu.Unlock()
	if ok {
		s.signalWakeup()
	}
	return ok
}

// WorkflowJobID 返回指定工作流在调度器中的规范 job_id。
func WorkflowJobID(workflowID int64) string {
	return fmt.Sprintf("workflow-%d", workflowID)
}

// UpsertWorkflowJob 动态注册或热更新工作流 Cron 定时任务（不直接导入 internal/workflow）。
func (s *Scheduler) UpsertWorkflowJob(workflowID int64, name string, cronExpr string, fn JobFunc) error {
	if workflowID <= 0 {
		return errors.New("workflowID 必须为正整数")
	}
	trigger, err := ParseTrigger(cronExpr, s.location)
	if err != nil {
		return fmt.Errorf("解析工作流 %d Cron 表达式失败: %w", workflowID, err)
	}
	return s.Register(JobConfig{
		ID:       WorkflowJobID(workflowID),
		Name:     name,
		Provider: "工作流",
		LogScope: domain.ScopeWorkflow,
		Trigger:  trigger,
		Fn:       fn,
	})
}

// RemoveWorkflowJob 动态移除指定工作流的定时任务。
func (s *Scheduler) RemoveWorkflowJob(workflowID int64) bool {
	return s.Unregister(WorkflowJobID(workflowID))
}

// Start 启动后台事件驱动调度循环（幂等）。
func (s *Scheduler) Start() error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return ErrSchedulerStopped
	}
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	s.loopDone = make(chan struct{})
	s.mu.Unlock()

	go s.runLoop()
	return nil
}

// Stop 执行 6 步优雅停机步骤 2：立即停止所有新定时触发与后续调用，释放锁并等待全部在途任务退出。
func (s *Scheduler) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.stopping {
		loopDone := s.loopDone
		s.mu.Unlock()
		return s.waitShutdown(ctx, loopDone)
	}
	s.stopping = true
	loopDone := s.loopDone
	s.mu.Unlock()

	// 通知调度循环退出，并向在途任务发出取消信号
	s.signalWakeup()
	s.baseCancel()

	return s.waitShutdown(ctx, loopDone)
}

func (s *Scheduler) waitShutdown(ctx context.Context, loopDone chan struct{}) error {
	done := make(chan struct{})
	go func() {
		if loopDone != nil {
			<-loopDone
		}
		s.inFlightWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ShutdownHook 返回可直接注册进主进程 6 步确定性 SIGTERM 停机编排的 domain.ShutdownHook。
func (s *Scheduler) ShutdownHook() domain.ShutdownHook {
	return domain.ShutdownHook{
		Name: "scheduler",
		Fn:   s.Stop,
	}
}

// RunNow 同步立即手动触发指定任务；若该任务正在运行，防重入锁直接跳过并写入 skipped 历史记录。
func (s *Scheduler) RunNow(ctx context.Context, jobID string) RunResult {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.RLock()
	if s.stopping {
		s.mu.RUnlock()
		return RunResult{JobID: jobID, Status: StatusSkipped, Err: ErrSchedulerStopped}
	}
	entry := s.jobs[jobID]
	s.mu.RUnlock()

	if entry == nil {
		return RunResult{JobID: jobID, Status: StatusFailed, Err: ErrJobNotFound}
	}
	return s.executeEntry(ctx, entry, true)
}

// TriggerAsync 在后台 goroutine 异步立即触发指定任务。
func (s *Scheduler) TriggerAsync(jobID string) error {
	s.mu.RLock()
	if s.stopping {
		s.mu.RUnlock()
		return ErrSchedulerStopped
	}
	entry := s.jobs[jobID]
	s.mu.RUnlock()
	if entry == nil {
		return ErrJobNotFound
	}
	s.inFlightWG.Add(1)
	go func() {
		defer s.inFlightWG.Done()
		_ = s.executeEntry(s.baseCtx, entry, true)
	}()
	return nil
}

// List 返回当前所有已注册任务的运行态与下次触发时间摘要（按运行中优先、其次下次触发时间排序）。
func (s *Scheduler) List() []JobInfo {
	s.mu.RLock()
	out := make([]JobInfo, 0, len(s.jobs))
	for _, entry := range s.jobs {
		running := entry.running.Load()
		status := "等待"
		if running {
			status = "正在运行"
		}
		var nextPtr *time.Time
		nextStr := ""
		if !entry.nextRun.IsZero() {
			t := entry.nextRun
			nextPtr = &t
			nextStr = t.Format("2006-01-02 15:04:05")
		}
		trigStr := ""
		if entry.trigger != nil {
			trigStr = entry.trigger.String()
		}
		prog := entry.progress
		out = append(out, JobInfo{
			ID:        entry.id,
			Name:      entry.name,
			Provider:  entry.provider,
			Status:    status,
			NextRun:   nextStr,
			NextRunAt: nextPtr,
			Trigger:   trigStr,
			LogScope:  entry.logScope,
			Progress:  &prog,
		})
	}
	s.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if (out[i].Status == "正在运行") != (out[j].Status == "正在运行") {
			return out[i].Status == "正在运行"
		}
		if out[i].NextRunAt == nil && out[j].NextRunAt != nil {
			return false
		}
		if out[i].NextRunAt != nil && out[j].NextRunAt == nil {
			return true
		}
		if out[i].NextRunAt != nil && out[j].NextRunAt != nil && !out[i].NextRunAt.Equal(*out[j].NextRunAt) {
			return out[i].NextRunAt.Before(*out[j].NextRunAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// GetProgress 查询指定任务的当前实时进度快照。
func (s *Scheduler) GetProgress(jobID string) *JobProgress {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry := s.jobs[jobID]
	if entry == nil {
		return nil
	}
	cp := entry.progress
	if entry.progress.Data != nil {
		cp.Data = make(map[string]any, len(entry.progress.Data))
		for k, v := range entry.progress.Data {
			cp.Data[k] = v
		}
	}
	return &cp
}

// History 查询最近的定时任务执行历史。
func (s *Scheduler) History(ctx context.Context, limit int, failedOnly bool) ([]HistoryRecord, error) {
	return s.history.ListRecent(ctx, limit, failedOnly)
}

// JobHistory 查询指定任务的滚动执行历史（最多保留 keepPerJob 条）。
func (s *Scheduler) JobHistory(ctx context.Context, jobID string, limit int) ([]HistoryRecord, error) {
	return s.history.ListByJob(ctx, jobID, limit)
}

// ==================== 内部调度循环与防重入执行 ====================

func (s *Scheduler) runLoop() {
	defer close(s.loopDone)
	for {
		var waitDur time.Duration
		var due []*jobEntry

		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			return
		}
		now := s.now()
		var earliest time.Time
		for _, entry := range s.jobs {
			if entry.trigger == nil {
				continue
			}
			if entry.nextRun.IsZero() {
				entry.nextRun = entry.trigger.Next(now)
			}
			if entry.nextRun.IsZero() {
				continue
			}
			if !entry.nextRun.After(now) {
				due = append(due, entry)
				entry.nextRun = entry.trigger.Next(now)
			}
			if !entry.nextRun.IsZero() && (earliest.IsZero() || entry.nextRun.Before(earliest)) {
				earliest = entry.nextRun
			}
		}
		if !earliest.IsZero() {
			waitDur = earliest.Sub(now)
			if waitDur < 0 {
				waitDur = 0
			}
		} else {
			waitDur = time.Hour
		}
		s.mu.Unlock()

		for _, entry := range due {
			s.inFlightWG.Add(1)
			go func(e *jobEntry) {
				defer s.inFlightWG.Done()
				_ = s.executeEntry(s.baseCtx, e, false)
			}(entry)
		}

		timer := time.NewTimer(waitDur)
		select {
		case <-timer.C:
		case <-s.wakeupCh:
		case <-s.baseCtx.Done():
			timer.Stop()
			return
		}
		timer.Stop()
	}
}

func (s *Scheduler) executeEntry(ctx context.Context, entry *jobEntry, manual bool) RunResult {
	now := s.now()
	nowStr := now.Format("2006-01-02 15:04:05")
	triggerKind := "scheduled"
	if manual {
		triggerKind = "manual"
	}

	// 1. 原子防重入检查：运行中再次触发直接记 skipped，严禁重叠执行
	if !entry.running.CompareAndSwap(false, true) {
		s.mu.RLock()
		name, provider, logScope := entry.name, entry.provider, entry.logScope
		s.mu.RUnlock()
		if logScope == "" {
			logScope = domain.ScopeSystem
		}
		if s.loggerFn != nil {
			if jobLog := s.loggerFn(logScope); jobLog != nil {
				if manual {
					jobLog.WarnContext(ctx, fmt.Sprintf("手动任务[%s]跳过：上一轮仍在运行", name),
						"job_id", entry.id, "job_name", name, "trigger", triggerKind, "reason", "already_running")
				} else {
					jobLog.DebugContext(ctx, fmt.Sprintf("定时任务[%s]跳过重叠触发：上一轮仍在运行", name),
						"job_id", entry.id, "job_name", name, "trigger", triggerKind, "reason", "already_running")
				}
			}
		}
		_, _ = s.history.Record(context.Background(), HistoryRecord{
			JobID:      entry.id,
			Name:       name,
			Provider:   provider,
			Status:     StatusSkipped,
			Success:    false,
			StartedAt:  nowStr,
			FinishedAt: nowStr,
			Error:      ErrJobSkipped.Error(),
		}, s.keepPerJob)
		return RunResult{
			JobID:      entry.id,
			Status:     StatusSkipped,
			StartedAt:  now,
			FinishedAt: now,
			Err:        ErrJobSkipped,
		}
	}

	// 读取执行快照（不持锁执行业务函数，彻底杜绝 AB-BA 死锁）
	s.mu.Lock()
	fn := entry.fn
	name := entry.name
	provider := entry.provider
	logScope := entry.logScope
	if logScope == "" {
		logScope = domain.ScopeSystem
	}
	entry.lastStartedAt = nowStr
	entry.lastFinishedAt = ""
	entry.lastError = ""
	entry.progress = JobProgress{
		ID:        entry.id,
		Name:      name,
		Provider:  provider,
		Enable:    true,
		Value:     0,
		Text:      name + " 开始执行 ...",
		Status:    "running",
		StartedAt: nowStr,
	}
	s.mu.Unlock()

	reporter := func(percent float64, text string, data map[string]any) {
		if percent < 0 {
			percent = 0
		} else if percent > 100 {
			percent = 100
		}
		s.mu.Lock()
		entry.progress.Value = percent
		if text != "" {
			entry.progress.Text = text
		}
		if data != nil {
			cp := make(map[string]any, len(data))
			for k, v := range data {
				cp[k] = v
			}
			entry.progress.Data = cp
		}
		s.mu.Unlock()
	}

	// 自动注入 trace_id 与结果收集器，贯通整轮定时任务下属的所有引擎日志
	collector := &jobOutcomeCollector{}
	runCtx, _ := logging.EnsureTraceID(ctx)
	runCtx = context.WithValue(runCtx, jobOutcomeCtxKey{}, collector)

	var jobLog *slog.Logger
	if s.loggerFn != nil {
		jobLog = s.loggerFn(logScope)
	}
	if jobLog != nil {
		// 定时任务开始默认降为 DEBUG，彻底消灭每轮空洞「开始执行」刷屏全局摘要
		jobLog.DebugContext(runCtx, fmt.Sprintf("开始执行定时任务[%s]", name),
			"job_id", entry.id, "job_name", name, "trigger", triggerKind)
	}

	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				runErr = fmt.Errorf("任务执行 panic: %v", r)
			}
		}()
		runErr = fn(runCtx, reporter)
	}()

	finishedAt := s.now()
	finishedStr := finishedAt.Format("2006-01-02 15:04:05")
	elapsed := finishedAt.Sub(now)
	if elapsed < 0 {
		elapsed = 0
	}
	elapsedMs := elapsed.Milliseconds()
	ok := runErr == nil
	status := StatusSuccess
	errStr := ""
	if !ok {
		status = StatusFailed
		errStr = runErr.Error()
	}
	outcome, _ := collector.snapshot()

	if jobLog != nil {
		attrs := buildJobLogAttrs(entry.id, name, triggerKind, elapsedMs, outcome.Metrics, errStr)
		durText := formatDurationBrief(elapsed)
		switch {
		case !ok:
			jobLog.ErrorContext(runCtx, fmt.Sprintf("定时任务[%s]执行失败：%s（耗时 %s）", name, errStr, durText), attrs...)
		case outcome.Changed || manual:
			summary := outcome.Summary
			if summary == "" {
				if manual {
					summary = "无新增变更"
				} else {
					summary = "已完成处理"
				}
			}
			prefix := "定时巡检"
			if manual {
				prefix = "手动任务"
			}
			jobLog.InfoContext(runCtx, fmt.Sprintf("%s[%s]完成：%s（耗时 %s）", prefix, name, summary, durText), attrs...)
		default:
			// 自动定时巡检无实质变更/无产出 -> 降级为 DEBUG，绝不刷屏全局摘要 all
			summary := outcome.Summary
			if summary == "" {
				summary = "无新增变更"
			}
			jobLog.DebugContext(runCtx, fmt.Sprintf("定时巡检[%s]空转跳过：%s（耗时 %s）", name, summary, durText), attrs...)
		}
	}

	// 收敛运行态并释放防重入原子锁
	s.mu.Lock()
	entry.lastFinishedAt = finishedStr
	entry.lastError = errStr
	entry.progress.Enable = false
	entry.progress.Status = status
	entry.progress.Success = &ok
	entry.progress.FinishedAt = finishedStr
	entry.progress.Error = errStr
	if len(outcome.Metrics) > 0 {
		if entry.progress.Data == nil {
			entry.progress.Data = make(map[string]any, len(outcome.Metrics))
		}
		for k, v := range outcome.Metrics {
			entry.progress.Data[k] = v
		}
	}
	if ok {
		entry.progress.Value = 100
		if outcome.Summary != "" {
			entry.progress.Text = outcome.Summary
		} else {
			entry.progress.Text = name + " 执行完成"
		}
	} else {
		entry.progress.Text = name + " 执行失败"
	}
	s.mu.Unlock()
	entry.running.Store(false)

	// 持久化历史（按 job_id 滚动保留最新 keepPerJob=20 条）
	_, _ = s.history.Record(context.Background(), HistoryRecord{
		JobID:      entry.id,
		Name:       name,
		Provider:   provider,
		Status:     status,
		Success:    ok,
		StartedAt:  nowStr,
		FinishedAt: finishedStr,
		Error:      errStr,
	}, s.keepPerJob)

	if !ok && s.events != nil {
		s.events.Publish(context.Background(), domain.EventSystemError, map[string]any{
			"type":           "scheduler",
			"scheduler_id":   entry.id,
			"scheduler_name": name,
			"error":          errStr,
		})
	}

	return RunResult{
		JobID:      entry.id,
		Status:     status,
		StartedAt:  now,
		FinishedAt: finishedAt,
		Err:        runErr,
	}
}

func (s *Scheduler) now() time.Time {
	return s.clock().In(s.location)
}

func (s *Scheduler) signalWakeup() {
	select {
	case s.wakeupCh <- struct{}{}:
	default:
	}
}

func buildJobLogAttrs(jobID, jobName, trigger string, spanMs int64, metrics map[string]any, errStr string) []any {
	attrs := make([]any, 0, 10+len(metrics)*2)
	attrs = append(attrs,
		"job_id", jobID,
		"job_name", jobName,
		"trigger", trigger,
		"span_ms", spanMs,
	)
	if len(metrics) > 0 {
		keys := make([]string, 0, len(metrics))
		for k := range metrics {
			if k == "" || k == "job_id" || k == "job_name" || k == "trigger" || k == "span_ms" || k == "error" {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			attrs = append(attrs, k, metrics[k])
		}
	}
	if errStr != "" {
		attrs = append(attrs, "error", errStr)
	}
	return attrs
}

func formatDurationBrief(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%ds", mins, secs)
}
