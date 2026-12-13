package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultMaxWorkers 工作流并发 DAG 调度默认最大并发 worker 数。
	DefaultMaxWorkers = 4
)

var (
	// ErrWorkflowAlreadyRunning 同一 workflow_id 正在执行时再次触发返回该错误。
	ErrWorkflowAlreadyRunning = errors.New("工作流正在执行中")
	// ErrWorkflowCycleDetected 工作流存在有向环路时返回该错误。
	ErrWorkflowCycleDetected = errors.New("工作流存在有向环路")
	// ErrWorkflowCancelled 工作流被取消令牌中止时返回该错误。
	ErrWorkflowCancelled = errors.New("工作流已取消")
)

var artifactFields = map[string]struct{}{
	"torrents": {}, "medias": {}, "fileitems": {}, "downloads": {}, "sites": {}, "subscribes": {},
}

// ==================== 防重入互斥锁（按 workflow_id） ====================

// RunLocker 按 workflow_id 提供进程内非阻塞互斥锁，防止定时/事件/手动并发覆写同一工作流状态。
type RunLocker struct {
	mu     sync.Mutex
	active map[int64]struct{}
}

// NewRunLocker 创建按 workflow_id 防重入互斥管理器。
func NewRunLocker() *RunLocker {
	return &RunLocker{active: make(map[int64]struct{})}
}

// TryAcquire 尝试非阻塞获取指定 workflow_id 的运行锁；若已在运行则返回 false。
func (l *RunLocker) TryAcquire(workflowID int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, busy := l.active[workflowID]; busy {
		return false
	}
	l.active[workflowID] = struct{}{}
	return true
}

// Release 释放指定 workflow_id 的运行锁。
func (l *RunLocker) Release(workflowID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.active, workflowID)
}

// IsRunning 查询指定 workflow_id 当前是否持有运行锁。
func (l *RunLocker) IsRunning(workflowID int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.active[workflowID]
	return ok
}

// ==================== 取消令牌 ====================

// CancelToken 控制单个工作流执行周期的协同取消。
type CancelToken struct {
	ctx       context.Context
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

// NewCancelToken 基于父 context 创建工作流取消令牌。
func NewCancelToken(parent context.Context) *CancelToken {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &CancelToken{ctx: ctx, cancel: cancel}
}

// Cancel 主动触发工作流取消。
func (t *CancelToken) Cancel() {
	if t == nil {
		return
	}
	t.cancelled.Store(true)
	t.cancel()
}

// IsCancelled 判断当前工作流是否已取消或父 context 已结束。
func (t *CancelToken) IsCancelled() bool {
	if t == nil {
		return false
	}
	return t.cancelled.Load() || t.ctx.Err() != nil
}

// Context 返回关联的只读取消上下文。
func (t *CancelToken) Context() context.Context {
	if t == nil {
		return context.Background()
	}
	return t.ctx
}

// ==================== Kahn 拓扑环路检测 ====================

// DetectCycleNodes 使用 Kahn 拓扑排序检测有向环路，并反向剥离纯汇点精确返回环路涉及的节点 ID 列表。
func DetectCycleNodes(actions map[string]Action, actionOrder []string, flows []ActionFlow) []string {
	if len(actions) == 0 {
		return nil
	}
	inDegree := make(map[string]int, len(actions))
	adj := make(map[string][]string, len(actions))
	rev := make(map[string][]string, len(actions))
	for _, id := range actionOrder {
		inDegree[id] = 0
	}
	for _, f := range flows {
		if _, ok1 := actions[f.Source]; !ok1 {
			continue
		}
		if _, ok2 := actions[f.Target]; !ok2 {
			continue
		}
		adj[f.Source] = append(adj[f.Source], f.Target)
		rev[f.Target] = append(rev[f.Target], f.Source)
		inDegree[f.Target]++
	}

	queue := make([]string, 0, len(actions))
	for _, id := range actionOrder {
		if inDegree[id] == 0 {
			queue = append(queue, id)
		}
	}
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, nxt := range adj[cur] {
			inDegree[nxt]--
			if inDegree[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if visited == len(actions) {
		return nil
	}

	// 反向剥离残余子图中出度为 0 的纯汇点，精确锁定环路核心节点
	remaining := make(map[string]struct{})
	for _, id := range actionOrder {
		if inDegree[id] > 0 {
			remaining[id] = struct{}{}
		}
	}
	outDegree := make(map[string]int, len(remaining))
	for id := range remaining {
		cnt := 0
		for _, nxt := range adj[id] {
			if _, ok := remaining[nxt]; ok {
				cnt++
			}
		}
		outDegree[id] = cnt
	}
	sinks := make([]string, 0)
	for _, id := range actionOrder {
		if _, ok := remaining[id]; ok && outDegree[id] == 0 {
			sinks = append(sinks, id)
		}
	}
	for len(sinks) > 0 {
		sink := sinks[0]
		sinks = sinks[1:]
		delete(remaining, sink)
		for _, src := range rev[sink] {
			if _, ok := remaining[src]; ok {
				outDegree[src]--
				if outDegree[src] == 0 {
					sinks = append(sinks, src)
				}
			}
		}
	}

	var cycle []string
	for _, id := range actionOrder {
		if _, ok := remaining[id]; ok {
			cycle = append(cycle, id)
		}
	}
	if len(cycle) == 0 {
		for _, id := range actionOrder {
			if inDegree[id] > 0 {
				cycle = append(cycle, id)
			}
		}
	}
	return cycle
}

// ==================== 工作流并发 DAG 调度执行器 ====================

// StepCallback 每当节点完成、失败或跳过时触发，供调用方断点持久化上下文与 execution_state。
type StepCallback func(action Action, ctx *ActionContext, state *ExecutionState, completed bool)

// ExecuteResult 描述整个工作流一次执行完成后的终态结果。
type ExecuteResult struct {
	Success        bool            `json:"success"`
	Stopped        bool            `json:"stopped"`
	ErrMsg         string          `json:"errmsg,omitempty"`
	Err            error           `json:"-"`
	Context        *ActionContext  `json:"context"`
	ExecutionState *ExecutionState `json:"execution_state"`
}

// ExecuteOptions 配置 Executor 运行时行为。
type ExecuteOptions struct {
	Registry     *Registry
	Deps         *ActionDeps
	Locker       *RunLocker
	OnStart      func()
	StepCallback     StepCallback
	ProgressCallback func(action Action, completed bool) // 轻量进度回调：无需深拷贝 ActionContext 与 ExecutionState
	CancelToken      *CancelToken
	FromBegin        bool // true 表示忽略旧 execution_state 从头执行，false 表示断点恢复
	Logger           *slog.Logger
}

// Engine 是面向 L4 / 外部装配层的无状态门面，持有默认注册表、依赖与按 workflow_id 的运行互斥锁。
type Engine struct {
	Registry *Registry
	Deps     *ActionDeps
	Locker   *RunLocker

	mu     sync.Mutex
	tokens map[int64]*CancelToken
}

// NewEngine 创建工作流执行引擎实例。
func NewEngine(registry *Registry, deps *ActionDeps) *Engine {
	if registry == nil {
		registry = NewRegistry()
	}
	if deps == nil {
		deps = &ActionDeps{}
	}
	if deps.PluginActions != nil && registry.PluginActionGateway() == nil {
		registry.SetPluginActionGateway(deps.PluginActions)
	}
	return &Engine{
		Registry: registry,
		Deps:     deps,
		Locker:   NewRunLocker(),
		tokens:   make(map[int64]*CancelToken),
	}
}

// Execute 执行指定工作流（自动加 workflow_id 互斥锁，支持断点恢复与外部取消）。
func (e *Engine) Execute(ctx context.Context, wf *Workflow, fromBegin bool, cb StepCallback) ExecuteResult {
	return e.ExecuteWithHooks(ctx, wf, fromBegin, nil, cb)
}

// ExecuteWithHooks 执行指定工作流并在获取运行锁后回调 onStart 以便调用方持久化运行态 'R'。
func (e *Engine) ExecuteWithHooks(ctx context.Context, wf *Workflow, fromBegin bool, onStart func(), cb StepCallback) ExecuteResult {
	return e.executeWithOptions(ctx, wf, fromBegin, onStart, cb, nil)
}

// ExecuteWithProgressHook 执行指定工作流并通过轻量回调上报节点进度，跳过每节点结束时的整树 JSON 深拷贝。
func (e *Engine) ExecuteWithProgressHook(ctx context.Context, wf *Workflow, fromBegin bool, onStart func(), progressCB func(action Action, completed bool)) ExecuteResult {
	return e.executeWithOptions(ctx, wf, fromBegin, onStart, nil, progressCB)
}

func (e *Engine) executeWithOptions(ctx context.Context, wf *Workflow, fromBegin bool, onStart func(), cb StepCallback, progressCB func(action Action, completed bool)) ExecuteResult {
	token := NewCancelToken(ctx)
	if wf != nil && wf.ID > 0 {
		e.mu.Lock()
		e.tokens[wf.ID] = token
		e.mu.Unlock()
		defer func() {
			e.mu.Lock()
			if e.tokens[wf.ID] == token {
				delete(e.tokens, wf.ID)
			}
			e.mu.Unlock()
		}()
	}
	return ExecuteWorkflow(ctx, wf, ExecuteOptions{
		Registry:         e.Registry,
		Deps:             e.Deps,
		Locker:           e.Locker,
		OnStart:          onStart,
		StepCallback:     cb,
		ProgressCallback: progressCB,
		CancelToken:      token,
		FromBegin:        fromBegin,
	})
}

// Stop 主动取消正在运行的指定工作流。
func (e *Engine) Stop(workflowID int64) bool {
	e.mu.Lock()
	token := e.tokens[workflowID]
	e.mu.Unlock()
	if token == nil {
		return false
	}
	token.Cancel()
	return true
}

// ExecuteWorkflow 执行一次完整 DAG 工作流调度。
func ExecuteWorkflow(ctx context.Context, wf *Workflow, opts ExecuteOptions) ExecuteResult {
	if wf == nil {
		return ExecuteResult{Success: false, ErrMsg: "工作流为空", Err: errors.New("工作流为空")}
	}
	if opts.Registry == nil {
		opts.Registry = NewRegistry()
	}
	if opts.Deps == nil {
		opts.Deps = &ActionDeps{}
	}
	if opts.Deps.PluginActions != nil && opts.Registry.PluginActionGateway() == nil {
		opts.Registry.SetPluginActionGateway(opts.Deps.PluginActions)
	}
	if opts.CancelToken == nil {
		opts.CancelToken = NewCancelToken(ctx)
	}
	if opts.Logger == nil && opts.Deps != nil {
		opts.Logger = opts.Deps.Logger
	}
	if opts.Locker != nil && wf.ID > 0 {
		if !opts.Locker.TryAcquire(wf.ID) {
			if opts.Logger != nil {
				opts.Logger.WarnContext(ctx, fmt.Sprintf("工作流[%s]正在运行中，跳过重叠触发", wf.Name),
					"wf_id", wf.ID, "wf_name", wf.Name, "reason", "already_running")
			}
			return ExecuteResult{
				Success: false,
				ErrMsg:  ErrWorkflowAlreadyRunning.Error(),
				Err:     ErrWorkflowAlreadyRunning,
			}
		}
		defer opts.Locker.Release(wf.ID)
	}
	if opts.OnStart != nil {
		opts.OnStart()
	}

	exec := newDAGExecutor(wf, opts)
	return exec.run()
}

type dagExecutor struct {
	wf               *Workflow
	registry         *Registry
	deps             *ActionDeps
	stepCallback     StepCallback
	progressCallback func(action Action, completed bool)
	cancelToken      *CancelToken
	stateAccess  *StateAccess
	logger       *slog.Logger
	fromBegin    bool

	actions       map[string]Action
	actionOrder   []string
	flows         []ActionFlow
	flowKeys      map[int]string
	outgoingFlows map[string][]int // flow index
	incomingFlows map[string][]int // flow index

	maxWorkers int

	mu                    sync.Mutex
	cond                  *sync.Cond
	ctx                   *ActionContext
	nodeMetadata          map[string]*NodeExecutionMeta
	nodeStates            map[string]string
	nodeAttempts          map[string]int
	errorsMap             map[string]string
	finishedActions       int
	flowFinished          map[string]struct{}
	flowSatisfied         map[string]struct{}
	flowFailed            map[string]struct{}
	queue                 []string
	queuedSet             map[string]struct{}
	activeConcurrencyKeys map[string]struct{}
	runningTasks          int

	success    bool
	hasFailure bool
	stopped    bool
	errMsg     string
	fatalErr   error
}

func newDAGExecutor(wf *Workflow, opts ExecuteOptions) *dagExecutor {
	actions := make(map[string]Action, len(wf.Actions))
	order := make([]string, 0, len(wf.Actions))
	for _, a := range wf.Actions {
		if a.ID == "" {
			continue
		}
		if _, dup := actions[a.ID]; !dup {
			order = append(order, a.ID)
		}
		actions[a.ID] = a
	}

	flows := make([]ActionFlow, 0, len(wf.Flows))
	flowKeys := make(map[int]string, len(wf.Flows))
	outgoing := make(map[string][]int)
	incoming := make(map[string][]int)
	usedKeys := make(map[string]struct{})
	for _, f := range wf.Flows {
		if f.Source == "" || f.Target == "" {
			continue
		}
		idx := len(flows)
		flows = append(flows, f)
		key := f.ID
		if key == "" {
			key = fmt.Sprintf("%s->%s", f.Source, f.Target)
		}
		if _, exists := usedKeys[key]; exists {
			key = fmt.Sprintf("%s:%d", key, idx)
		}
		usedKeys[key] = struct{}{}
		flowKeys[idx] = key
		outgoing[f.Source] = append(outgoing[f.Source], idx)
		incoming[f.Target] = append(incoming[f.Target], idx)
	}

	maxWorkers := DefaultMaxWorkers
	if wf.ExecutionConfig != nil && wf.ExecutionConfig.MaxWorkers > 0 {
		maxWorkers = wf.ExecutionConfig.MaxWorkers
	}

	// 即使 FromBegin == true，也保留既有 execution_state.Incremental 和 ActionCache，
	// 以保障 only_new 增量基线跨次运行持久生效！
	sa := NewStateAccess(wf.ExecutionState)

	var restoredState *ExecutionState
	if !opts.FromBegin && wf.ExecutionState != nil {
		restoredState = wf.ExecutionState
	}

	// 恢复上下文
	ac := NewActionContext()
	if !opts.FromBegin && wf.Context != nil {
		ac = cloneViaJSON(wf.Context)
		ac.EnsurePartitions()
	}
	if restoredState != nil && len(restoredState.Outputs) > 0 && len(ac.NodeOutputs) == 0 {
		for k, v := range restoredState.Outputs {
			ac.NodeOutputs[k] = deepCloneMap(v)
		}
	}

	// 同步旧字段到 artifacts
	syncArtifacts(ac)

	nodeMeta := make(map[string]*NodeExecutionMeta, len(actions))
	nodeStates := make(map[string]string, len(actions))
	nodeAttempts := make(map[string]int, len(actions))
	errorsMap := make(map[string]string)

	legacyDone := make(map[string]struct{})
	if !opts.FromBegin && wf.CurrentAction != "" {
		for _, id := range strings.Split(wf.CurrentAction, ",") {
			id = strings.TrimSpace(id)
			if id != "" {
				legacyDone[id] = struct{}{}
			}
		}
	}

	if restoredState != nil {
		for k, v := range restoredState.Errors {
			errorsMap[k] = v
		}
		for id, meta := range restoredState.Nodes {
			if meta != nil {
				cp := cloneViaJSON(meta)
				nodeMeta[id] = cp
				if cp.Attempt > 0 {
					nodeAttempts[id] = cp.Attempt
				}
			}
		}
	}

	finishedCount := 0
	for _, id := range order {
		state := ""
		if m := nodeMeta[id]; m != nil {
			state = m.State
		}
		if state == "completed" {
			state = "success"
		}
		if state == "running" || state == "queued" {
			state = "pending"
		}
		if state == "" {
			if _, ok := legacyDone[id]; ok {
				state = "success"
			} else {
				state = "pending"
			}
		}
		nodeStates[id] = state
		if state == "success" || state == "failed" || state == "skipped" {
			finishedCount++
		}
	}

	ex := &dagExecutor{
		wf:                    wf,
		registry:              opts.Registry,
		deps:                  opts.Deps,
		stepCallback:          opts.StepCallback,
		progressCallback:      opts.ProgressCallback,
		cancelToken:           opts.CancelToken,
		stateAccess:           sa,
		logger:                opts.Logger,
		fromBegin:             opts.FromBegin,
		actions:               actions,
		actionOrder:           order,
		flows:                 flows,
		flowKeys:              flowKeys,
		outgoingFlows:         outgoing,
		incomingFlows:         incoming,
		maxWorkers:            maxWorkers,
		ctx:                   ac,
		nodeMetadata:          nodeMeta,
		nodeStates:            nodeStates,
		nodeAttempts:          nodeAttempts,
		errorsMap:             errorsMap,
		finishedActions:       finishedCount,
		flowFinished:          make(map[string]struct{}),
		flowSatisfied:         make(map[string]struct{}),
		flowFailed:            make(map[string]struct{}),
		queuedSet:             make(map[string]struct{}),
		activeConcurrencyKeys: make(map[string]struct{}),
		success:               true,
	}
	ex.cond = sync.NewCond(&ex.mu)
	ex.updateRuntimeStateLocked()
	return ex
}

func (e *dagExecutor) run() ExecuteResult {
	startAt := time.Now()
	runCtx := e.cancelToken.Context()
	if e.logger != nil {
		e.logger.DebugContext(runCtx, fmt.Sprintf("开始执行工作流[%s]", e.wf.Name),
			"wf_id", e.wf.ID, "wf_name", e.wf.Name, "nodes", len(e.actions), "from_begin", e.fromBegin)
	}

	// 1. Kahn 拓扑环路检测
	if cycle := DetectCycleNodes(e.actions, e.actionOrder, e.flows); len(cycle) > 0 {
		names := make([]string, len(cycle))
		for i, id := range cycle {
			if e.actions[id].Name != "" {
				names[i] = e.actions[id].Name
			} else {
				names[i] = id
			}
		}
		msg := fmt.Sprintf("工作流存在有向环路，无法执行，涉及节点：%s", strings.Join(names, "、"))
		e.success = false
		e.hasFailure = true
		e.errMsg = msg
		e.fatalErr = fmt.Errorf("%w: %s", ErrWorkflowCycleDetected, strings.Join(names, "、"))
		if e.logger != nil {
			e.logger.ErrorContext(runCtx, fmt.Sprintf("工作流[%s]环路检测拦截：%s", e.wf.Name, strings.Join(names, "、")),
				"wf_id", e.wf.ID, "wf_name", e.wf.Name, "reason", "cycle_detected",
				"span_ms", time.Since(startAt).Milliseconds(), "error", msg)
		}
		return e.buildResult()
	}

	// 2. 断点恢复：释放已终态节点出边，入队无入边起点
	e.mu.Lock()
	for _, id := range e.actionOrder {
		switch e.nodeStates[id] {
		case "success":
			e.releaseSuccessorsLocked(id, true)
		case "failed", "skipped":
			e.releaseSuccessorsLocked(id, false)
		}
	}
	for _, id := range e.actionOrder {
		if e.nodeStates[id] == "pending" && len(e.incomingFlows[id]) == 0 {
			e.enqueueNodeLocked(id)
		}
	}
	e.mu.Unlock()

	// 监听取消令牌以即时唤醒调度等待
	doneWatch := make(chan struct{})
	go func() {
		select {
		case <-e.cancelToken.Context().Done():
			e.mu.Lock()
			e.cond.Broadcast()
			e.mu.Unlock()
		case <-doneWatch:
		}
	}()
	defer close(doneWatch)

	// 3. 并发 DAG 调度主循环（带 maxWorkers 信号量与 concurrency_key 互斥）
	var wg sync.WaitGroup
	for {
		e.mu.Lock()
		for {
			if e.cancelToken.IsCancelled() {
				e.success = false
				e.stopped = true
				if e.errMsg == "" {
					e.errMsg = "工作流已停止"
				}
				if e.fatalErr == nil {
					e.fatalErr = ErrWorkflowCancelled
				}
				break
			}
			if !e.success {
				break
			}
			if len(e.queue) == 0 && e.runningTasks == 0 {
				break
			}
			if e.runningTasks < e.maxWorkers && len(e.queue) > 0 {
				nodeID := e.popDispatchableNodeLocked()
				if nodeID != "" {
					snapshot := cloneViaJSON(e.ctx)
					snapshot.EnsurePartitions()
					action := e.actions[nodeID]
					inputs := e.buildActionInputsLocked(action)
					runtimeData := e.buildActionRuntimeLocked(action)
					e.mu.Unlock()

					wg.Add(1)
					go func(act Action, snap *ActionContext, inp, rt map[string]any) {
						defer wg.Done()
						nodeStart := time.Now()
						res := e.executeActionWithRetry(act, snap, inp, rt)
						e.onNodeComplete(act, res, time.Since(nodeStart).Milliseconds())
					}(action, snapshot, inputs, runtimeData)
					goto nextLoop
				}
			}
			if e.runningTasks == 0 {
				// 队列非空但无任何节点可调度（理论上只有 concurrency_key 锁残留才会触发，安全退出防死锁）
				break
			}
			e.cond.Wait()
		}
		e.mu.Unlock()
		break
	nextLoop:
	}

	wg.Wait()
	result := e.buildResult()
	if e.logger != nil {
		elapsedMs := time.Since(startAt).Milliseconds()
		var okNodes, failNodes, skipNodes int
		if result.ExecutionState != nil {
			for _, meta := range result.ExecutionState.Nodes {
				if meta == nil {
					continue
				}
				switch meta.State {
				case "success", "completed":
					okNodes++
				case "failed":
					failNodes++
				case "skipped":
					skipNodes++
				}
			}
		}
		switch {
		case result.Success:
			e.logger.InfoContext(runCtx, fmt.Sprintf("工作流[%s]执行完成（成功 %d / 跳过 %d 节点）", e.wf.Name, okNodes, skipNodes),
				"wf_id", e.wf.ID, "wf_name", e.wf.Name, "succeeded", okNodes, "skipped", skipNodes, "failed", failNodes, "span_ms", elapsedMs)
		case result.Stopped:
			e.logger.WarnContext(runCtx, fmt.Sprintf("工作流[%s]已中止（成功 %d / 失败 %d / 跳过 %d）", e.wf.Name, okNodes, failNodes, skipNodes),
				"wf_id", e.wf.ID, "wf_name", e.wf.Name, "succeeded", okNodes, "failed", failNodes, "skipped", skipNodes,
				"reason", "cancelled", "span_ms", elapsedMs)
		default:
			e.logger.ErrorContext(runCtx, fmt.Sprintf("工作流[%s]执行失败（成功 %d / 失败 %d / 跳过 %d）：%s", e.wf.Name, okNodes, failNodes, skipNodes, result.ErrMsg),
				"wf_id", e.wf.ID, "wf_name", e.wf.Name, "succeeded", okNodes, "failed", failNodes, "skipped", skipNodes,
				"span_ms", elapsedMs, "error", result.ErrMsg)
		}
	}
	return result
}

func (e *dagExecutor) buildResult() ExecuteResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	ok := e.success && !e.hasFailure && !e.stopped
	err := e.fatalErr
	if !ok && err == nil && e.errMsg != "" {
		err = errors.New(e.errMsg)
	}
	return ExecuteResult{
		Success:        ok,
		Stopped:        e.stopped,
		ErrMsg:         e.errMsg,
		Err:            err,
		Context:        cloneViaJSON(e.ctx),
		ExecutionState: e.buildExecutionStateLocked(),
	}
}

func (e *dagExecutor) executeActionWithRetry(action Action, snap *ActionContext, inputs, runtimeData map[string]any) ActionResult {
	handler, ok := e.registry.Get(action.Type)
	if !ok {
		return ActionResult{
			Success:  false,
			Done:     true,
			Message:  fmt.Sprintf("未找到动作类型: %s", action.Type),
			Context:  snap,
			Attempts: 1,
		}
	}

	applyInputsToContext(handler.Contract(), inputs, snap)
	retryCfg := getRetryConfig(action)
	maxAttempts := max(retryCfg.MaxAttempts, 1)
	interval := max(retryCfg.Interval, 0)
	backoff := retryCfg.Backoff
	if backoff < 1 {
		backoff = 1
	}

	var lastRes ActionResult
	curCtx := snap
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if e.cancelToken.IsCancelled() {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: curCtx, Attempts: attempt}
		}
		rt := deepCloneMap(runtimeData)
		if rt == nil {
			rt = make(map[string]any)
		}
		rt["attempt"] = attempt
		rt["max_attempts"] = maxAttempts
		curCtx.EnsurePartitions()
		curCtx.RuntimeState["current_action_runtime"] = rt

		lastRes = e.runActionWithLoopAndTimeout(handler, action, curCtx, inputs, rt)
		lastRes.Attempts = attempt
		if lastRes.Context != nil {
			curCtx = lastRes.Context
		}
		if lastRes.Success {
			return lastRes
		}
		if attempt < maxAttempts && !e.cancelToken.IsCancelled() {
			waitSec := interval * math.Pow(backoff, float64(attempt-1))
			if waitSec > 0 {
				if !sleepContext(e.cancelToken.Context(), time.Duration(waitSec*float64(time.Second))) {
					return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: curCtx, Attempts: attempt}
				}
			}
		}
	}
	return lastRes
}

func (e *dagExecutor) runActionWithLoopAndTimeout(
	handler ActionHandler,
	action Action,
	ac *ActionContext,
	inputs, runtimeData map[string]any,
) ActionResult {
	timeoutSec := getActionTimeout(action)
	loopEnabled := getActionLoop(action)
	loopInterval := getActionLoopInterval(action)

	baseCtx := e.cancelToken.Context()
	var deadline time.Time
	if timeoutSec > 0 {
		deadline = time.Now().Add(time.Duration(timeoutSec) * time.Second)
	}

	callOnce := func(cur *ActionContext) ActionResult {
		callCtx := baseCtx
		var cancel context.CancelFunc
		if timeoutSec > 0 {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("动作执行超时（%d秒）", timeoutSec), Context: cur}
			}
			callCtx, cancel = context.WithTimeout(baseCtx, remaining)
			defer cancel()
		}
		resCh := make(chan ActionResult, 1)
		go func() {
			resCh <- handler.Execute(callCtx, ActionRequest{
				WorkflowID: e.wf.ID,
				Action:     action,
				Context:    cur,
				Inputs:     inputs,
				Runtime:    runtimeData,
				Deps:       e.deps,
				State:      e.stateAccess,
			})
		}()
		select {
		case res := <-resCh:
			return res
		case <-callCtx.Done():
			if e.cancelToken.IsCancelled() {
				return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: cur}
			}
			return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("动作执行超时（%d秒）", timeoutSec), Context: cur}
		}
	}

	res := callOnce(ac)
	if res.Context == nil {
		res.Context = ac
	}
	for loopEnabled && loopInterval > 0 && !res.Done {
		if e.cancelToken.IsCancelled() {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: res.Context}
		}
		waitDur := time.Duration(loopInterval) * time.Second
		if timeoutSec > 0 {
			rem := time.Until(deadline)
			if rem <= 0 {
				return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("动作执行超时（%d秒）", timeoutSec), Context: res.Context}
			}
			if waitDur > rem {
				waitDur = rem
			}
		}
		if !sleepContext(baseCtx, waitDur) {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: res.Context}
		}
		res = callOnce(res.Context)
		if res.Context == nil {
			res.Context = ac
		}
		if !res.Success && timeoutSec > 0 && time.Now().After(deadline) {
			return res
		}
	}
	return res
}

func (e *dagExecutor) onNodeComplete(action Action, res ActionResult, nodeElapsedMs int64) {
	var cbCtx *ActionContext
	var cbState *ExecutionState
	var shouldCallback bool
	var cbCompleted bool
	var logFailMsg string
	var logFailPolicy string
	var logAttempts int

	e.mu.Lock()
	defer func() {
		if ck := e.getActionConcurrencyKey(action); ck != "" {
			delete(e.activeConcurrencyKeys, ck)
		}
		e.runningTasks--
		e.updateRuntimeStateLocked()
		e.cond.Broadcast()
		e.mu.Unlock()
		if e.logger != nil {
			runCtx := e.cancelToken.Context()
			nodeLabel := action.Name
			if nodeLabel == "" {
				nodeLabel = action.ID
			}
			if logFailMsg != "" {
				e.logger.WarnContext(runCtx, fmt.Sprintf("工作流[%s]节点[%s]执行失败", e.wf.Name, nodeLabel),
					"wf_id", e.wf.ID, "wf_name", e.wf.Name, "node_id", action.ID, "title", nodeLabel,
					"action", action.Type, "attempts", logAttempts, "fail_policy", logFailPolicy,
					"span_ms", nodeElapsedMs, "error", logFailMsg)
			} else if res.Success {
				e.logger.DebugContext(runCtx, fmt.Sprintf("工作流[%s]节点[%s]执行成功", e.wf.Name, nodeLabel),
					"wf_id", e.wf.ID, "node_id", action.ID, "title", nodeLabel,
					"action", action.Type, "attempts", logAttempts, "span_ms", nodeElapsedMs)
			}
		}
		if shouldCallback {
			if e.progressCallback != nil {
				e.progressCallback(action, cbCompleted)
			}
			if e.stepCallback != nil {
				e.stepCallback(action, cbCtx, cbState, cbCompleted)
			}
		}
	}()

	if e.cancelToken.IsCancelled() {
		e.success = false
		e.stopped = true
		e.errMsg = "工作流已停止"
		return
	}

	if res.Attempts > 0 {
		e.nodeAttempts[action.ID] = res.Attempts
	} else if e.nodeAttempts[action.ID] == 0 {
		e.nodeAttempts[action.ID] = 1
	}
	logAttempts = e.nodeAttempts[action.ID]

	e.finishedActions++
	e.updateProgressLocked()
	e.ctx.ExecuteHistory = append(e.ctx.ExecuteHistory, ActionExecution{
		Action:  action.Name,
		Result:  res.Success,
		Message: res.Message,
	})

	if !res.Success {
		errText := res.Message
		if errText == "" {
			errText = fmt.Sprintf("%s 失败", action.Name)
		}
		e.errorsMap[action.ID] = errText
		e.setNodeStateLocked(action.ID, "failed", res.Message)
		failPolicy := e.getActionFailPolicy(action)
		logFailMsg = errText
		logFailPolicy = failPolicy
		if failPolicy != "ignore" {
			e.hasFailure = true
			if strings.TrimSpace(res.Message) != "" {
				e.errMsg = fmt.Sprintf("%s 失败：%s", action.Name, strings.TrimSpace(res.Message))
			} else {
				e.errMsg = fmt.Sprintf("%s 失败", action.Name)
			}
		}
		switch failPolicy {
		case "stop":
			e.success = false
		case "continue", "ignore":
			e.releaseSuccessorsLocked(action.ID, false)
		default:
			e.success = false
			e.errMsg = fmt.Sprintf("%s 失败：无效失败策略 %s", action.Name, failPolicy)
		}
		shouldCallback = true
		cbCompleted = false
		if e.stepCallback != nil {
			cbCtx = cloneViaJSON(e.ctx)
			cbState = e.buildExecutionStateLocked()
		}
		return
	}

	resultCtx := res.Context
	if resultCtx == nil {
		resultCtx = NewActionContext()
	}
	resultCtx.EnsurePartitions()
	outputs := e.normalizeActionOutputs(action, res, resultCtx)
	e.mergeContextPartitionsLocked(resultCtx)
	e.mergeActionOutputsLocked(action, outputs)
	if len(outputs) > 0 {
		e.ctx.NodeOutputs[action.ID] = outputs
		e.ctx.RuntimeState["last_outputs"] = outputs
	}
	e.setNodeStateLocked(action.ID, "success", res.Message)
	e.releaseSuccessorsLocked(action.ID, true)

	shouldCallback = true
	cbCompleted = true
	if e.stepCallback != nil {
		cbCtx = cloneViaJSON(e.ctx)
		cbState = e.buildExecutionStateLocked()
	}
}

func (e *dagExecutor) popDispatchableNodeLocked() string {
	n := len(e.queue)
	for i := 0; i < n; i++ {
		nodeID := e.queue[0]
		e.queue = e.queue[1:]
		delete(e.queuedSet, nodeID)
		if e.nodeStates[nodeID] != "queued" {
			continue
		}
		ck := e.getActionConcurrencyKey(e.actions[nodeID])
		if ck != "" {
			if _, busy := e.activeConcurrencyKeys[ck]; busy {
				e.queue = append(e.queue, nodeID)
				e.queuedSet[nodeID] = struct{}{}
				continue
			}
			e.activeConcurrencyKeys[ck] = struct{}{}
		}
		e.runningTasks++
		e.setNodeStateLocked(nodeID, "running", "")
		return nodeID
	}
	return ""
}

func (e *dagExecutor) enqueueNodeLocked(nodeID string) {
	if _, exists := e.actions[nodeID]; !exists {
		return
	}
	if e.nodeStates[nodeID] != "pending" {
		return
	}
	if _, queued := e.queuedSet[nodeID]; queued {
		return
	}
	e.queue = append(e.queue, nodeID)
	e.queuedSet[nodeID] = struct{}{}
	e.setNodeStateLocked(nodeID, "queued", "")
}

func (e *dagExecutor) skipNodeLocked(nodeID, reason string) {
	if _, exists := e.actions[nodeID]; !exists {
		return
	}
	state := e.nodeStates[nodeID]
	if state != "pending" && state != "queued" {
		return
	}
	delete(e.queuedSet, nodeID)
	e.finishedActions++
	e.updateProgressLocked()
	e.setNodeStateLocked(nodeID, "skipped", reason)
	e.ctx.ExecuteHistory = append(e.ctx.ExecuteHistory, ActionExecution{
		Action:  e.actions[nodeID].Name,
		Result:  true,
		Message: reason,
	})
	e.releaseSuccessorsLocked(nodeID, false)
}

func (e *dagExecutor) releaseSuccessorsLocked(sourceID string, sourceSuccess bool) {
	outIndices := e.outgoingFlows[sourceID]
	branchPolicy := e.getActionBranchPolicy(sourceID, outIndices)
	matchedExclusive := ""

	for _, fIdx := range outIndices {
		flow := e.flows[fIdx]
		fkey := e.flowKeys[fIdx]
		if _, done := e.flowFinished[fkey]; done {
			continue
		}
		condMatched := false
		if sourceSuccess {
			condExpr := getFlowCondition(flow)
			ok, err := EvaluateCondition(condExpr, e.ctx)
			if err != nil {
				e.success = false
				e.hasFailure = true
				e.errMsg = fmt.Sprintf("流程条件判断失败：%v", err)
				e.fatalErr = err
				return
			}
			condMatched = ok
			if branchPolicy == "exclusive" && condMatched {
				if matchedExclusive != "" {
					condMatched = false
				} else {
					matchedExclusive = fkey
				}
			}
		}
		e.flowFinished[fkey] = struct{}{}
		if sourceSuccess && condMatched {
			e.flowSatisfied[fkey] = struct{}{}
		}
		if !sourceSuccess && e.nodeStates[sourceID] == "failed" {
			e.flowFailed[fkey] = struct{}{}
		}
		e.evaluateTargetStateLocked(flow.Target)
	}
}

func (e *dagExecutor) evaluateTargetStateLocked(targetID string) {
	if _, exists := e.actions[targetID]; !exists {
		return
	}
	if e.nodeStates[targetID] != "pending" {
		return
	}
	inIndices := e.incomingFlows[targetID]
	if len(inIndices) == 0 {
		e.enqueueNodeLocked(targetID)
		return
	}

	total := len(inIndices)
	finished, satisfied, failed := 0, 0, 0
	for _, fIdx := range inIndices {
		fkey := e.flowKeys[fIdx]
		if _, ok := e.flowFinished[fkey]; ok {
			finished++
		}
		if _, ok := e.flowSatisfied[fkey]; ok {
			satisfied++
		}
		if _, ok := e.flowFailed[fkey]; ok {
			failed++
		}
	}

	joinPolicy := e.getActionJoinPolicy(targetID, inIndices)
	switch joinPolicy {
	case "fail_fast":
		if failed > 0 {
			e.skipNodeLocked(targetID, "上游失败触发 fail_fast，已取消后续节点")
		} else if finished == total && satisfied == total {
			e.enqueueNodeLocked(targetID)
		} else if finished == total {
			e.skipNodeLocked(targetID, "上游条件未全部满足，已跳过")
		}
	case "any_success":
		if satisfied > 0 {
			e.enqueueNodeLocked(targetID)
		} else if finished == total {
			e.skipNodeLocked(targetID, "所有上游条件均未满足，已跳过")
		}
	case "all_done":
		if finished == total {
			e.enqueueNodeLocked(targetID)
		}
	case "all_success":
		if finished != total {
			return
		}
		if satisfied == total {
			e.enqueueNodeLocked(targetID)
		} else {
			e.skipNodeLocked(targetID, "上游条件未全部满足，已跳过")
		}
	default:
		e.success = false
		e.hasFailure = true
		e.errMsg = fmt.Sprintf("%s 汇合策略无效：%s", e.actions[targetID].Name, joinPolicy)
	}
}

func (e *dagExecutor) setNodeStateLocked(actionID, state, message string) {
	now := e.deps.now().Format("2006-01-02 15:04:05")
	meta := e.nodeMetadata[actionID]
	if meta == nil {
		meta = &NodeExecutionMeta{}
		e.nodeMetadata[actionID] = meta
	}
	meta.State = state
	if a := e.nodeAttempts[actionID]; a > 0 {
		meta.Attempt = a
	}
	if state == "running" {
		meta.StartedAt = now
	}
	if state == "success" || state == "failed" || state == "skipped" {
		meta.FinishedAt = now
	}
	if message != "" {
		meta.Message = message
	}
	e.nodeStates[actionID] = state
	e.updateRuntimeStateLocked()
}

func (e *dagExecutor) updateProgressLocked() {
	if len(e.actions) == 0 {
		e.ctx.Progress = 100
	} else {
		e.ctx.Progress = int(math.Round(float64(e.finishedActions) / float64(len(e.actions)) * 100))
	}
	e.updateRuntimeStateLocked()
}

func (e *dagExecutor) updateRuntimeStateLocked() {
	e.ctx.EnsurePartitions()
	statesCopy := make(map[string]string, len(e.nodeStates))
	for k, v := range e.nodeStates {
		statesCopy[k] = v
	}
	attemptsCopy := make(map[string]int, len(e.nodeAttempts))
	for k, v := range e.nodeAttempts {
		attemptsCopy[k] = v
	}
	errorsCopy := make(map[string]string, len(e.errorsMap))
	for k, v := range e.errorsMap {
		errorsCopy[k] = v
	}
	e.ctx.RuntimeState["progress"] = e.ctx.Progress
	e.ctx.RuntimeState["finished_actions"] = e.finishedActions
	e.ctx.RuntimeState["running_tasks"] = e.runningTasks
	e.ctx.RuntimeState["errors"] = errorsCopy
	e.ctx.RuntimeState["node_states"] = statesCopy
	e.ctx.RuntimeState["attempts"] = attemptsCopy
}

func (e *dagExecutor) buildExecutionStateLocked() *ExecutionState {
	e.updateRuntimeStateLocked()
	nodes := make(map[string]*NodeExecutionMeta, len(e.nodeMetadata))
	for k, v := range e.nodeMetadata {
		nodes[k] = cloneViaJSON(v)
	}
	outputs := make(map[string]map[string]any, len(e.ctx.NodeOutputs))
	for k, v := range e.ctx.NodeOutputs {
		outputs[k] = deepCloneMap(v)
	}
	errs := make(map[string]string, len(e.errorsMap))
	for k, v := range e.errorsMap {
		errs[k] = v
	}
	return &ExecutionState{
		Version:     1,
		Nodes:       nodes,
		Outputs:     outputs,
		Errors:      errs,
		Runtime:     deepCloneMap(e.ctx.RuntimeState),
		Incremental: e.stateAccess.SnapshotIncremental(),
		ActionCache: e.stateAccess.SnapshotActionCache(),
	}
}

func (e *dagExecutor) buildActionInputsLocked(action Action) map[string]any {
	inputs := make(map[string]any)
	paths := parseInputPaths(action, e.registry.Contract(action.Type))
	for _, p := range paths {
		if val, err := resolveActionInput(p, e.ctx); err == nil {
			inputs[p] = val
		}
	}
	return inputs
}

func (e *dagExecutor) buildActionRuntimeLocked(action Action) map[string]any {
	var cfg any
	if e.wf.ExecutionConfig != nil {
		cfg = cloneViaJSON(e.wf.ExecutionConfig)
	}
	// 仅拷贝轻标量运行态，严禁嵌套 current_action_runtime 或大对象 last_outputs，彻底消除多层套娃膨胀
	lightRT := make(map[string]any, 8)
	for k, v := range e.ctx.RuntimeState {
		switch k {
		case "current_action_runtime", "last_outputs":
			continue
		default:
			lightRT[k] = v
		}
	}
	return map[string]any{
		"workflow_id":      e.wf.ID,
		"action_id":        action.ID,
		"execution_config": cfg,
		"runtime_state":    deepCloneMap(lightRT),
	}
}

func (e *dagExecutor) normalizeActionOutputs(action Action, res ActionResult, resultCtx *ActionContext) map[string]any {
	if len(res.Outputs) > 0 {
		return res.Outputs
	}
	out := make(map[string]any)
	for _, f := range e.registry.Contract(action.Type).Outputs {
		val := readContextField(resultCtx, f.Name)
		if !isEmptyValue(val) || f.Merge == "replace" {
			out[f.Name] = val
		}
	}
	return out
}

func (e *dagExecutor) mergeContextPartitionsLocked(rc *ActionContext) {
	e.ctx.EnsurePartitions()
	for k, v := range rc.WorkflowContext {
		e.ctx.WorkflowContext[k] = v
	}
	for k, v := range rc.RuntimeState {
		if k == "node_states" || k == "attempts" || k == "errors" || k == "progress" || k == "finished_actions" || k == "running_tasks" || k == "current_action_runtime" || k == "last_outputs" {
			continue
		}
		e.ctx.RuntimeState[k] = v
	}
	for k, v := range rc.Artifacts {
		e.ctx.Artifacts[k] = v
	}
}

func (e *dagExecutor) mergeActionOutputsLocked(action Action, outputs map[string]any) {
	contract := e.registry.Contract(action.Type)
	for key, val := range outputs {
		targetKey, mergePolicy, identity := resolveOutputMergeSpec(action, contract, key, val)
		if isEmptyValue(val) && mergePolicy != "replace" {
			continue
		}
		applyMergeToContext(e.ctx, targetKey, val, mergePolicy, identity)
	}
}

// ==================== 策略与输出合并辅助函数 ====================

func (e *dagExecutor) getActionJoinPolicy(actionID string, inIndices []int) string {
	act := e.actions[actionID]
	if act.JoinPolicy != "" {
		return NormalizeJoinPolicy(act.JoinPolicy)
	}
	if v := dataString(act.Data, "join_policy"); v != "" {
		return NormalizeJoinPolicy(v)
	}
	for _, idx := range inIndices {
		f := e.flows[idx]
		if f.JoinPolicy != "" {
			return NormalizeJoinPolicy(f.JoinPolicy)
		}
		if v := dataString(f.Data, "join_policy"); v != "" {
			return NormalizeJoinPolicy(v)
		}
	}
	return "all_success"
}

func (e *dagExecutor) getActionBranchPolicy(sourceID string, outIndices []int) string {
	if act, ok := e.actions[sourceID]; ok {
		if act.BranchPolicy != "" {
			return NormalizeBranchPolicy(act.BranchPolicy)
		}
		if v := dataString(act.Data, "branch_policy"); v != "" {
			return NormalizeBranchPolicy(v)
		}
	}
	for _, idx := range outIndices {
		f := e.flows[idx]
		if f.BranchPolicy != "" {
			return NormalizeBranchPolicy(f.BranchPolicy)
		}
		if v := dataString(f.Data, "branch_policy"); v != "" {
			return NormalizeBranchPolicy(v)
		}
	}
	return "parallel"
}

func (e *dagExecutor) getActionFailPolicy(action Action) string {
	if action.FailPolicy != "" {
		return NormalizeFailPolicy(action.FailPolicy)
	}
	return NormalizeFailPolicy(dataString(action.Data, "fail_policy"))
}

func (e *dagExecutor) getActionConcurrencyKey(action Action) string {
	if action.ConcurrencyKey != "" {
		return action.ConcurrencyKey
	}
	if v := dataString(action.Data, "concurrency_key"); v != "" {
		return v
	}
	return e.registry.Contract(action.Type).ConcurrencyKey
}

func getFlowCondition(flow ActionFlow) string {
	if flow.Condition != "" {
		return flow.Condition
	}
	return dataString(flow.Data, "condition")
}

func getActionTimeout(action Action) int {
	if action.Timeout > 0 {
		return action.Timeout
	}
	return dataPositiveInt(action.Data, "timeout")
}

func getActionLoop(action Action) bool {
	if action.Loop {
		return true
	}
	return dataBool(action.Data, "loop")
}

func getActionLoopInterval(action Action) int {
	if action.LoopInterval > 0 {
		return action.LoopInterval
	}
	return dataPositiveInt(action.Data, "loop_interval")
}

func getRetryConfig(action Action) RetryConfig {
	if action.Retry != nil {
		return *action.Retry
	}
	if action.Data != nil {
		if raw, ok := action.Data["retry"]; ok && raw != nil {
			if b, err := json.Marshal(raw); err == nil {
				var cfg RetryConfig
				if json.Unmarshal(b, &cfg) == nil {
					return cfg
				}
			}
		}
	}
	return RetryConfig{MaxAttempts: 1, Interval: 0, Backoff: 1}
}

func parseInputPaths(action Action, contract ActionContract) []string {
	raw := action.Inputs
	if raw == nil && action.Data != nil {
		raw = action.Data["inputs"]
	}
	var paths []string
	switch v := raw.(type) {
	case string:
		for _, line := range strings.Split(v, "\n") {
			if s := strings.TrimSpace(line); s != "" {
				paths = append(paths, s)
			}
		}
	case []string:
		paths = append(paths, v...)
	case []any:
		for _, item := range v {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				paths = append(paths, s)
			}
		}
	}
	if len(paths) == 0 {
		for _, f := range contract.Inputs {
			paths = append(paths, f.Name)
		}
	}
	return paths
}

func resolveActionInput(inputPath string, ctx *ActionContext) (any, error) {
	if isTopContextField(inputPath) {
		val := readContextField(ctx, inputPath)
		if !isEmptyValue(val) {
			return val, nil
		}
		if ctx != nil && ctx.Artifacts != nil {
			if art, ok := ctx.Artifacts[inputPath]; ok {
				return art, nil
			}
		}
		return val, nil
	}
	return ResolveContextPath(inputPath, ctx)
}

func isTopContextField(name string) bool {
	switch name {
	case "content", "torrents", "medias", "fileitems", "downloads", "sites", "subscribes",
		"workflow_context", "node_outputs", "runtime_state", "artifacts", "execute_history", "progress":
		return true
	default:
		return false
	}
}

func readContextField(ctx *ActionContext, field string) any {
	if ctx == nil {
		return nil
	}
	switch field {
	case "content":
		return ctx.Content
	case "torrents":
		return ctx.Torrents
	case "medias":
		return ctx.Medias
	case "fileitems":
		return ctx.FileItems
	case "downloads":
		return ctx.Downloads
	case "sites":
		return ctx.Sites
	case "subscribes":
		return ctx.Subscribes
	case "workflow_context":
		return ctx.WorkflowContext
	case "node_outputs":
		return ctx.NodeOutputs
	case "runtime_state":
		return ctx.RuntimeState
	case "artifacts":
		return ctx.Artifacts
	case "execute_history":
		return ctx.ExecuteHistory
	case "progress":
		return ctx.Progress
	default:
		return nil
	}
}

func syncArtifacts(ctx *ActionContext) {
	if ctx == nil {
		return
	}
	ctx.EnsurePartitions()
	for field := range artifactFields {
		val := readContextField(ctx, field)
		if !isEmptyValue(val) {
			if _, ok := ctx.Artifacts[field]; !ok {
				ctx.Artifacts[field] = val
			}
		}
	}
}

func applyInputsToContext(contract ActionContract, inputs map[string]any, ctx *ActionContext) {
	if len(inputs) == 0 || ctx == nil {
		return
	}
	for _, field := range contract.Inputs {
		val, ok := inputs[field.Name]
		if !ok {
			for k, v := range inputs {
				parts := strings.Split(k, ".")
				if parts[len(parts)-1] == field.Name {
					val = v
					ok = true
					break
				}
			}
		}
		if !ok || val == nil {
			continue
		}
		setContextField(ctx, field.Name, val)
	}
}

func setContextField(ctx *ActionContext, field string, val any) {
	switch field {
	case "content":
		if s, ok := val.(string); ok {
			ctx.Content = s
		}
	case "torrents":
		if list, ok := convertTorrentSliceCompat(val); ok {
			ctx.Torrents = list
		}
	case "medias":
		if list, ok := convertMediaSliceCompat(val); ok {
			ctx.Medias = list
		}
	case "fileitems":
		if list, ok := convertSlice[FileItem](val); ok {
			ctx.FileItems = list
		}
	case "downloads":
		if list, ok := convertSlice[DownloadTask](val); ok {
			ctx.Downloads = list
		}
	case "sites":
		if list, ok := convertSlice[SiteItem](val); ok {
			ctx.Sites = list
		}
	case "subscribes":
		if list, ok := convertSlice[SubscribeItem](val); ok {
			ctx.Subscribes = list
		}
	}
}

func convertSlice[T any](val any) ([]T, bool) {
	if typed, ok := val.([]T); ok {
		return typed, true
	}
	b, err := json.Marshal(val)
	if err != nil {
		return nil, false
	}
	var out []T
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, false
	}
	return out, true
}

func convertSliceFromJSON[T any](val any, dst *[]T) ([]T, bool) {
	if typed, ok := val.([]T); ok {
		*dst = typed
		return typed, true
	}
	b, err := json.Marshal(val)
	if err != nil {
		return nil, false
	}
	var out []T
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, false
	}
	*dst = out
	return out, true
}

func resolveOutputMergeSpec(action Action, contract ActionContract, key string, val any) (targetKey, mergePolicy, identity string) {
	targetKey = key
	rawOutputs := action.Outputs
	if rawOutputs == nil && action.Data != nil {
		rawOutputs = action.Data["outputs"]
	}
	if m, ok := rawOutputs.(map[string]any); ok {
		if cfg, ok := m[key].(map[string]any); ok {
			if t := dataString(cfg, "target"); t != "" {
				targetKey = t
			}
			mergePolicy = dataString(cfg, "merge")
			identity = dataString(cfg, "identity")
		}
	}
	if mergePolicy == "" {
		for _, f := range contract.Outputs {
			if f.Name == key {
				if f.Merge != "" {
					mergePolicy = f.Merge
				}
				if identity == "" {
					identity = f.Identity
				}
				break
			}
		}
	}
	if mergePolicy == "" {
		rv := reflect.ValueOf(val)
		if rv.IsValid() && rv.Kind() == reflect.Slice {
			_, isArtifact := artifactFields[targetKey]
			if isArtifact && (strings.HasPrefix(action.Type, "Filter") || strings.HasPrefix(action.Name, "过滤")) {
				mergePolicy = "replace"
			} else {
				mergePolicy = "append_unique"
			}
		} else if rv.IsValid() && rv.Kind() == reflect.Map {
			mergePolicy = "merge_dict"
		} else {
			mergePolicy = "first_non_empty"
		}
	}
	return targetKey, mergePolicy, identity
}

func applyMergeToContext(ctx *ActionContext, key string, val any, policy, identity string) {
	if isTopContextField(key) {
		cur := readContextField(ctx, key)
		merged := applyMergePolicy(cur, val, policy, identity)
		setContextField(ctx, key, merged)
	}
	if _, ok := artifactFields[key]; ok {
		ctx.EnsurePartitions()
		curArt := ctx.Artifacts[key]
		ctx.Artifacts[key] = applyMergePolicy(curArt, val, policy, identity)
	}
}

func applyMergePolicy(cur, incoming any, policy, identity string) any {
	switch policy {
	case "replace":
		return incoming
	case "merge_dict":
		dst := make(map[string]any)
		if cm, ok := cur.(map[string]any); ok {
			for k, v := range cm {
				dst[k] = v
			}
		}
		if im, ok := incoming.(map[string]any); ok {
			for k, v := range im {
				dst[k] = v
			}
			return dst
		}
		if !isEmptyValue(cur) {
			return cur
		}
		return incoming
	case "append_unique":
		return appendUniqueAny(cur, incoming, identity)
	default: // first_non_empty
		if !isEmptyValue(cur) {
			return cur
		}
		return incoming
	}
}

func appendUniqueAny(cur, incoming any, identity string) any {
	curSlice := toAnySlice(cur)
	inSlice := toAnySlice(incoming)
	seen := make(map[string]struct{}, len(curSlice))
	out := make([]any, 0, len(curSlice)+len(inSlice))
	for _, item := range curSlice {
		id := extractItemIdentity(item, identity)
		seen[id] = struct{}{}
		out = append(out, item)
	}
	for _, item := range inSlice {
		id := extractItemIdentity(item, identity)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, item)
	}
	return out
}

func toAnySlice(v any) []any {
	if v == nil {
		return nil
	}
	if s, ok := v.([]any); ok {
		return s
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return []any{v}
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func extractItemIdentity(item any, identityPath string) string {
	if identityPath != "" {
		cur := item
		for _, seg := range strings.Split(identityPath, ".") {
			var err error
			if idx, convErr := strconv.Atoi(seg); convErr == nil {
				cur, err = readValue(cur, idx)
			} else {
				cur, err = readValue(cur, seg)
			}
			if err != nil {
				cur = nil
				break
			}
		}
		b, _ := json.Marshal(cur)
		return string(b)
	}
	b, _ := json.Marshal(item)
	return string(b)
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok {
		return s == ""
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return rv.Len() == 0
	default:
		return false
	}
}

// ==================== 事件触发条件匹配器（兼容 workflow.event_conditions） ====================

// MatchEventConditions 判断事件负载是否满足工作流 event_conditions 规则。
// 支持直接相等及复杂操作符：equals / not_equals / contains / not_contains / in / not_in / regex。
func MatchEventConditions(conditions map[string]any, eventData map[string]any) bool {
	if len(conditions) == 0 {
		return true
	}
	for field, expected := range conditions {
		actual, ok := eventData[field]
		if !ok {
			return false
		}
		if condMap, isMap := expected.(map[string]any); isMap {
			if !matchComplexCondition(actual, condMap) {
				return false
			}
		} else if !valuesEqual(actual, expected) {
			return false
		}
	}
	return true
}

func matchComplexCondition(actual any, cond map[string]any) bool {
	for op, expected := range cond {
		switch op {
		case "equals":
			if !valuesEqual(actual, expected) {
				return false
			}
		case "not_equals":
			if valuesEqual(actual, expected) {
				return false
			}
		case "contains":
			if !strings.Contains(fmt.Sprint(actual), fmt.Sprint(expected)) {
				return false
			}
		case "not_contains":
			if strings.Contains(fmt.Sprint(actual), fmt.Sprint(expected)) {
				return false
			}
		case "in":
			if !valueIn(actual, expected) {
				return false
			}
		case "not_in":
			if valueIn(actual, expected) {
				return false
			}
		case "regex":
			re, err := regexp.Compile(fmt.Sprint(expected))
			if err != nil || !re.MatchString(fmt.Sprint(actual)) {
				return false
			}
		}
	}
	return true
}
