package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// ==================== 1. JSON 往返兼容与画布保存不覆盖 execution_state ====================

func TestWorkflowJSONRoundTripAndCanvasMerge(t *testing.T) {
	rawJSON := `{
		"id": 42,
		"name": "追新工作流",
		"trigger_type": "timer",
		"timer": "*/10 * * * *",
		"state": "S",
		"custom_top_key": {"nested": true},
		"actions": [
			{
				"id": "n1",
				"type": "FetchRssAction",
				"name": "获取RSS",
				"join_policy": "all",
				"fail_policy": "continue",
				"branch_policy": "exclusive",
				"concurrency_key": "rss-pool",
				"timeout": 30,
				"retry": {"max_attempts": 3, "interval": 1, "backoff": 2, "x_retry_meta": "keep"},
				"loop": true,
				"loop_interval": 5,
				"data": {"url": "https://example.com/rss", "only_new": true},
				"ui_collapsed": true
			}
		],
		"flows": [
			{
				"id": "e1",
				"source": "n1",
				"target": "n2",
				"condition": "last.torrents.count > 0",
				"sourceHandle": "out-1"
			}
		],
		"execution_config": {"max_workers": 6, "custom_cfg": "abc"},
		"execution_state": {
			"version": 1,
			"nodes": {"n1": {"state": "success", "attempt": 1}},
			"incremental": {
				"n1": {"scope_signature": "deadbeef12345678", "baseline_time": "2026-01-01 00:00:00", "seen": ["rss|url:https://a"]}
			},
			"unknown_state_field": 99
		}
	}`

	var wf Workflow
	if err := json.Unmarshal([]byte(rawJSON), &wf); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if wf.ID != 42 || len(wf.Actions) != 1 || wf.Actions[0].Retry == nil || wf.Actions[0].Retry.MaxAttempts != 3 {
		t.Fatalf("核心字段解析不完整: %+v", wf)
	}
	if _, ok := wf.Extra["custom_top_key"]; !ok {
		t.Fatalf("Workflow 顶层未知字段丢失")
	}
	if _, ok := wf.Actions[0].Extra["ui_collapsed"]; !ok {
		t.Fatalf("Action 未知字段 ui_collapsed 丢失")
	}
	if _, ok := wf.Flows[0].Extra["sourceHandle"]; !ok {
		t.Fatalf("ActionFlow 未知字段 sourceHandle 丢失")
	}
	if _, ok := wf.ExecutionConfig.Extra["custom_cfg"]; !ok {
		t.Fatalf("ExecutionConfig 未知字段丢失")
	}
	if _, ok := wf.ExecutionState.Extra["unknown_state_field"]; !ok {
		t.Fatalf("ExecutionState 未知字段丢失")
	}

	// 验证序列化往返无损
	outBytes, err := json.Marshal(wf)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(outBytes, &rawMap); err != nil {
		t.Fatalf("二次解析失败: %v", err)
	}
	if _, ok := rawMap["custom_top_key"]; !ok {
		t.Fatalf("往返后 custom_top_key 丢失: %s", string(outBytes))
	}

	// 验证画布保存严禁覆盖 execution_state
	incoming := &Workflow{
		Name:           "改名后的画布",
		Actions:        []Action{{ID: "n1", Type: "NoteAction", Name: "新备注"}},
		Flows:          []ActionFlow{},
		ExecutionState: &ExecutionState{Version: 999, Nodes: map[string]*NodeExecutionMeta{}},
	}
	merged := MergeCanvasUpdate(&wf, incoming)
	if merged.Name != "改名后的画布" {
		t.Fatalf("画布名称未更新")
	}
	if merged.ExecutionState == nil || merged.ExecutionState.Version != 1 || merged.ExecutionState.Incremental["n1"] == nil {
		t.Fatalf("保存画布误覆盖了 execution_state: %+v", merged.ExecutionState)
	}
}

// ==================== 2. 受限 AST 条件求值器 ====================

func TestEvaluateCondition(t *testing.T) {
	ctx := NewActionContext()
	ctx.NodeOutputs["fetch1"] = map[string]any{
		"title": "Tom && Jerry",
		"tag":   "A || B",
		"torrents": []map[string]any{
			{"title": "Ep01", "size": 100},
			{"title": "Ep02", "size": 200},
		},
		"score": 8.5,
		"tags":  []string{"HDR", "Atmos"},
	}
	ctx.RuntimeState["last_outputs"] = ctx.NodeOutputs["fetch1"]
	ctx.Torrents = []TorrentContext{
		{TorrentInfo: &domain.TorrentInfo{Title: "T1"}},
		{TorrentInfo: &domain.TorrentInfo{Title: "T2"}},
		{TorrentInfo: &domain.TorrentInfo{Title: "T3"}},
	}

	cases := []struct {
		expr string
		want bool
	}{
		{"", true},
		{`last.title == "Tom && Jerry"`, true},
		{`last.tag == 'A || B' && last.title == "Tom && Jerry"`, true},
		{`last.title == "Tom && Jerry" || last.score < 0`, true},
		{`last.torrents.count == 2 and last.torrents.length >= 2`, true},
		{`outputs.fetch1.torrents.count > 1 && torrents.length == 3`, true},
		{`1 <= last.torrents.count <= 5`, true},
		{`"HDR" in last.tags and "DV" not in last.tags`, true},
		{`not (last.score < 8.0) && !(last.torrents.count == 0)`, true},
		{`last.torrents[1].size == 200`, true},
		{`last.missing is None && last.score is not null`, true},
		{`last.title == "Other" || last.score > 9.0`, false},
	}

	for _, tc := range cases {
		got, err := EvaluateCondition(tc.expr, ctx)
		if err != nil {
			t.Errorf("表达式 %q 求值出错: %v", tc.expr, err)
			continue
		}
		if got != tc.want {
			t.Errorf("表达式 %q 期望 %v, 实际 %v", tc.expr, tc.want, got)
		}
	}

	// 安全拦截：拒绝函数调用、私有属性、切片与未知根变量
	invalidExprs := []string{
		`exec("rm -rf /")`,
		`last._private == 1`,
		`last.torrents[0:1]`,
		`unknown_var == 1`,
		`last.title == "unclosed`,
	}
	for _, expr := range invalidExprs {
		if _, err := EvaluateCondition(expr, ctx); err == nil {
			t.Errorf("非法/高危表达式 %q 应当报错，但被放行", expr)
		}
	}
}

// ==================== 3. only_new 3000 指纹基线与 LRU 淘汰 ====================

func TestIncrementalBaselineAndLRUEviction(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local)
	stateMap := make(map[string]*IncrementalState)
	scopeSig := BuildScopeSignature("rss", "https://example.com/feed")

	// 构造 3200 条存量种子（每条产生 2 个指纹，总计 6400 指纹，测试 3000 条截断上限）
	initial := make([]TorrentContext, 3200)
	for i := 0; i < 3200; i++ {
		initial[i] = TorrentContext{
			TorrentInfo: &domain.TorrentInfo{
				SiteID:  1,
				Title:   fmt.Sprintf("Show S01E%04d", i),
				PageURL: fmt.Sprintf("https://example.com/t/%d", i),
				Size:    int64(1000 + i),
				PubDate: now.Add(-10 * time.Minute).Format("2006-01-02 15:04:05"),
			},
		}
	}

	fresh, initFlag, count := FilterIncremental(stateMap, "rss-1", scopeSig, initial, now, MaxSeenFingerprints)
	if !initFlag || len(fresh) != 0 || count != 3200 {
		t.Fatalf("首次建基线不符合预期: init=%v fresh=%d count=%d", initFlag, len(fresh), count)
	}
	if len(stateMap["rss-1"].Seen) != MaxSeenFingerprints {
		t.Fatalf("基线指纹数应截断至 %d, 实际 %d", MaxSeenFingerprints, len(stateMap["rss-1"].Seen))
	}

	// 第二次运行：包含 1 条已在基线中的旧种、1 条早于基线 1 小时的漏网旧种、1 条全新种子
	nextBatch := []TorrentContext{
		initial[3199], // 命中 seen
		{
			TorrentInfo: &domain.TorrentInfo{
				SiteID:  1,
				Title:   "Very Old Release",
				PageURL: "https://example.com/t/old-1",
				Size:    500,
				PubDate: now.Add(-2 * time.Hour).Format("2006-01-02 15:04:05"), // 早于 baseline - 5m
			},
		},
		{
			TorrentInfo: &domain.TorrentInfo{
				SiteID:  1,
				Title:   "Brand New Episode",
				PageURL: "https://example.com/t/new-1",
				Size:    9999,
				PubDate: now.Add(2 * time.Minute).Format("2006-01-02 15:04:05"),
			},
		},
	}

	fresh2, initFlag2, skipped := FilterIncremental(stateMap, "rss-1", scopeSig, nextBatch, now.Add(3*time.Minute), MaxSeenFingerprints)
	if initFlag2 {
		t.Fatalf("二次运行不应重新建基线")
	}
	if len(fresh2) != 1 || fresh2[0].TorrentInfo.Title != "Brand New Episode" || skipped != 2 {
		t.Fatalf("二次增量过滤结果异常: fresh=%d skipped=%d", len(fresh2), skipped)
	}
	if len(stateMap["rss-1"].Seen) > MaxSeenFingerprints {
		t.Fatalf("增量更新后指纹数不应超过 %d, 实际 %d", MaxSeenFingerprints, len(stateMap["rss-1"].Seen))
	}

	// 验证序列化到 ExecutionState 往返无损
	es := &ExecutionState{Version: 1, Incremental: stateMap}
	b, err := json.Marshal(es)
	if err != nil {
		t.Fatalf("序列化 execution_state 失败: %v", err)
	}
	var es2 ExecutionState
	if err := json.Unmarshal(b, &es2); err != nil {
		t.Fatalf("反序列化 execution_state 失败: %v", err)
	}
	if es2.Incremental["rss-1"] == nil || len(es2.Incremental["rss-1"].Seen) != MaxSeenFingerprints {
		t.Fatalf("execution_state 增量基线持久化恢复失败")
	}
}

// ==================== 4. 全部 15 Action 注册与 FilterTorrentsAction L1-L3 联动 ====================

type mockTorrentFilter struct{}

func (mockTorrentFilter) Evaluate(_ context.Context, profile string, _ *domain.ParsedMedia, torrent *domain.TorrentInfo) (*domain.FilterDecision, error) {
	if strings.Contains(torrent.Title, "DVP5") {
		return &domain.FilterDecision{
			Passed:       false,
			RejectReason: "L1 拦截 DVP5",
			Traces: []domain.FilterTraceItem{
				{Layer: "L1", RuleID: "block_dvp5", Label: "禁止杜比 P5", Passed: false, Reason: "命中 DVP5"},
			},
		}, nil
	}
	return &domain.FilterDecision{
		Passed:          true,
		TierIndex:       0,
		TierName:        "4K Remux",
		TierCount:       3,
		L3Score:         120,
		TotalScore:      120,
		EncodedPriority: domain.EncodePriority(3, 0, 120),
		Traces: []domain.FilterTraceItem{
			{Layer: "L2", RuleID: "tier-0", Label: "4K Remux", Passed: true},
			{Layer: "L3", RuleID: "zh-sub", Label: "中字加分 (" + profile + ")", Delta: 120, Passed: true},
		},
	}, nil
}

type mockEventPublisher struct {
	mu     sync.Mutex
	events []domain.EventType
}

func (m *mockEventPublisher) Publish(_ context.Context, et domain.EventType, _ any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, et)
}

func (m *mockEventPublisher) DispatchChain(_ context.Context, et domain.EventType, payload any) (*domain.ChainEvent, error) {
	return &domain.ChainEvent{Event: domain.Event{Type: et, Payload: payload}}, nil
}

type mockNotifier struct {
	mu   sync.Mutex
	sent []domain.NotificationMessage
}

func (m *mockNotifier) Send(_ context.Context, msg domain.NotificationMessage) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return "msg-1", nil
}

func (m *mockNotifier) Edit(_ context.Context, _ domain.NotificationMessage) error { return nil }

type mockPluginGateway struct {
	called atomic.Int32
}

func (m *mockPluginGateway) InvokeAuthIntercept(context.Context, string, bool, string, map[string]any) domain.HookDecision {
	return domain.HookDecision{Allow: true}
}
func (m *mockPluginGateway) InvokeSubscribeIntercept(context.Context, string, bool, map[string]any) domain.HookDecision {
	return domain.HookDecision{Allow: true}
}
func (m *mockPluginGateway) ListPlugins(context.Context) []domain.PluginInfo { return nil }
func (m *mockPluginGateway) GetPluginUISchema(context.Context, string) (map[string]any, error) {
	return nil, nil
}
func (m *mockPluginGateway) InvokeAction(_ context.Context, pluginID, action string, _ string, _ []byte, _ map[string]string) (int, []byte, string, error) {
	m.called.Add(1)
	resp, _ := json.Marshal(map[string]any{"success": true, "outputs": map[string]any{"plugin": pluginID, "action": action}})
	return 200, resp, "application/json", nil
}
func (m *mockPluginGateway) StartPlugin(context.Context, string) error  { return nil }
func (m *mockPluginGateway) StopPlugin(context.Context, string) error   { return nil }
func (m *mockPluginGateway) ReloadPlugin(context.Context, string) error { return nil }

func TestAll15BuiltinActionsAndFilterTorrentsL1L3(t *testing.T) {
	reg := NewRegistry()
	list := reg.ListActions()
	if len(list) != 15 {
		t.Fatalf("内置动作总数应为 15，实际 %d", len(list))
	}
	for _, name := range BuiltinActionTypes {
		if _, ok := reg.Get(name); !ok {
			t.Fatalf("缺少内置动作注册: %s", name)
		}
	}

	// 测试 FilterTorrentsAction 联动 domain.TorrentFilter 与 FilterTrace 保留
	h, _ := reg.Get("FilterTorrentsAction")
	ac := NewActionContext()
	ac.Torrents = []TorrentContext{
		{TorrentInfo: &domain.TorrentInfo{Title: "Movie.2026.2160p.REMUX.DVP5-Bad", Size: 50 << 30}},
		{TorrentInfo: &domain.TorrentInfo{Title: "Movie.2026.2160p.REMUX.HDR10.ZH-Good", Size: 60 << 30}},
	}
	res := h.Execute(context.Background(), ActionRequest{
		WorkflowID: 1,
		Action: Action{
			ID:   "filter1",
			Type: "FilterTorrentsAction",
			Data: map[string]any{"rule_groups": []string{"4K精选"}},
		},
		Context: ac,
		Deps:    &ActionDeps{TorrentFilter: mockTorrentFilter{}},
	})
	if !res.Success {
		t.Fatalf("FilterTorrentsAction 执行失败: %s", res.Message)
	}
	if len(res.Context.Torrents) != 1 || res.Context.Torrents[0].TorrentInfo.Title != "Movie.2026.2160p.REMUX.HDR10.ZH-Good" {
		t.Fatalf("过滤结果不符预期: %+v", res.Context.Torrents)
	}
	dec := res.Context.Torrents[0].FilterDecision
	if dec == nil || !dec.Passed || dec.TierName != "4K Remux" || len(dec.Traces) != 2 {
		t.Fatalf("FilterDecision 与 FilterTrace 未完整保留: %+v", dec)
	}
	traces, ok := res.Outputs["filter_traces"].([]TorrentFilterTraceRecord)
	if !ok || len(traces) != 2 || traces[0].Passed || !traces[1].Passed {
		t.Fatalf("输出 filter_traces 未记录淘汰与通过明细: %+v", res.Outputs["filter_traces"])
	}

	// 验证 InvokePluginAction / SendEventAction / SendMessageAction 窄接口联动
	ep := &mockEventPublisher{}
	nt := &mockNotifier{}
	pg := &mockPluginGateway{}
	deps := &ActionDeps{EventPublisher: ep, Notifier: nt, PluginGateway: pg}

	pAct, _ := reg.Get("InvokePluginAction")
	pRes := pAct.Execute(context.Background(), ActionRequest{
		WorkflowID: 1,
		Action:     Action{ID: "p1", Type: "InvokePluginAction", Data: map[string]any{"plugin_id": "SeedCleaner", "action_id": "dry_run"}},
		Context:    NewActionContext(),
		Deps:       deps,
	})
	if !pRes.Success || pg.called.Load() != 1 {
		t.Fatalf("InvokePluginAction 联动失败: %+v", pRes)
	}

	eAct, _ := reg.Get("SendEventAction")
	if !eAct.Execute(context.Background(), ActionRequest{WorkflowID: 1, Action: Action{ID: "e1", Type: "SendEventAction"}, Context: NewActionContext(), Deps: deps}).Success || len(ep.events) != 1 {
		t.Fatalf("SendEventAction 联动失败")
	}

	mAct, _ := reg.Get("SendMessageAction")
	acMsg := NewActionContext()
	acMsg.Progress = 100
	acMsg.ExecuteHistory = []ActionExecution{{Action: "过滤资源", Result: true, Message: "保留 1 条"}}
	if !mAct.Execute(context.Background(), ActionRequest{WorkflowID: 1, Action: Action{ID: "m1", Type: "SendMessageAction"}, Context: acMsg, Deps: deps}).Success || len(nt.sent) != 1 {
		t.Fatalf("SendMessageAction 联动失败")
	}
}

// ==================== 5. Kahn 环路检测 + 并发 DAG + concurrency_key + 防重入 + 断点恢复 ====================

type customFuncAction struct {
	typ      string
	contract ActionContract
	fn       func(ctx context.Context, req ActionRequest) ActionResult
}

func (c customFuncAction) Type() string            { return c.typ }
func (c customFuncAction) Name() string            { return c.typ }
func (c customFuncAction) Description() string     { return c.typ }
func (c customFuncAction) Contract() ActionContract { return c.contract }
func (c customFuncAction) DefaultData() map[string]any {
	return map[string]any{}
}
func (c customFuncAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	return c.fn(ctx, req)
}

func TestExecutorCycleDetection(t *testing.T) {
	wf := &Workflow{
		ID: 100,
		Actions: []Action{
			{ID: "a", Type: "NoteAction", Name: "节点A"},
			{ID: "b", Type: "NoteAction", Name: "节点B"},
			{ID: "c", Type: "NoteAction", Name: "节点C"},
		},
		Flows: []ActionFlow{
			{ID: "f1", Source: "a", Target: "b"},
			{ID: "f2", Source: "b", Target: "a"},
			{ID: "f3", Source: "b", Target: "c"},
		},
	}
	res := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{FromBegin: true})
	if res.Success || !errors.Is(res.Err, ErrWorkflowCycleDetected) {
		t.Fatalf("应检测到有向环路并失败: %+v", res)
	}
	if strings.Contains(res.ErrMsg, "节点C") || !strings.Contains(res.ErrMsg, "节点A") || !strings.Contains(res.ErrMsg, "节点B") {
		t.Fatalf("环路检测应精确锁定 A/B 排除纯汇点 C, 实际消息: %s", res.ErrMsg)
	}
}

func TestExecutorConcurrencyKeyAndReentryLockAndResume(t *testing.T) {
	reg := NewRegistry()

	var currentInPool atomic.Int32
	var maxObservedInPool atomic.Int32
	var parallelCount atomic.Int32
	var maxParallelObserved atomic.Int32

	reg.Register(customFuncAction{
		typ: "MutexWork",
		fn: func(_ context.Context, req ActionRequest) ActionResult {
			cur := currentInPool.Add(1)
			for {
				prev := maxObservedInPool.Load()
				if cur <= prev || maxObservedInPool.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(35 * time.Millisecond)
			currentInPool.Add(-1)
			return ActionResult{Success: true, Done: true, Context: req.Context, Outputs: map[string]any{"done_by": req.Action.ID}}
		},
	})

	reg.Register(customFuncAction{
		typ: "ParallelWork",
		fn: func(_ context.Context, req ActionRequest) ActionResult {
			cur := parallelCount.Add(1)
			for {
				prev := maxParallelObserved.Load()
				if cur <= prev || maxParallelObserved.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			parallelCount.Add(-1)
			return ActionResult{Success: true, Done: true, Context: req.Context, Outputs: map[string]any{"ok": true}}
		},
	})

	wf := &Workflow{
		ID:              200,
		ExecutionConfig: &ExecutionConfig{MaxWorkers: 4},
		Actions: []Action{
			{ID: "p1", Type: "ParallelWork", Name: "并行1"},
			{ID: "p2", Type: "ParallelWork", Name: "并行2"},
			{ID: "m1", Type: "MutexWork", Name: "互斥1", ConcurrencyKey: "shared-key"},
			{ID: "m2", Type: "MutexWork", Name: "互斥2", ConcurrencyKey: "shared-key"},
			{ID: "join", Type: "NoteAction", Name: "汇合", JoinPolicy: "all"},
		},
		Flows: []ActionFlow{
			{Source: "p1", Target: "join"},
			{Source: "p2", Target: "join"},
			{Source: "m1", Target: "join"},
			{Source: "m2", Target: "join"},
		},
	}

	locker := NewRunLocker()
	var wg sync.WaitGroup
	var res1, res2 ExecuteResult
	wg.Add(2)
	go func() {
		defer wg.Done()
		res1 = ExecuteWorkflow(context.Background(), wf, ExecuteOptions{Registry: reg, Locker: locker, FromBegin: true})
	}()
	time.Sleep(10 * time.Millisecond)
	go func() {
		defer wg.Done()
		res2 = ExecuteWorkflow(context.Background(), wf, ExecuteOptions{Registry: reg, Locker: locker, FromBegin: true})
	}()
	wg.Wait()

	if !res1.Success {
		t.Fatalf("首次执行应成功: %+v", res1)
	}
	if res2.Success || !errors.Is(res2.Err, ErrWorkflowAlreadyRunning) {
		t.Fatalf("并发重入同一 workflow_id 应被互斥锁拦截: %+v", res2)
	}
	if maxObservedInPool.Load() != 1 {
		t.Fatalf("concurrency_key 互斥失效，同时进入数=%d", maxObservedInPool.Load())
	}
	if maxParallelObserved.Load() < 2 {
		t.Fatalf("并发节点未并发调度，最大并发=%d", maxParallelObserved.Load())
	}

	// 测试断点恢复：已成功节点 n1 不再执行，仅执行未完成节点 n2
	var n1Runs, n2Runs atomic.Int32
	reg.Register(customFuncAction{
		typ: "StepCheck",
		fn: func(_ context.Context, req ActionRequest) ActionResult {
			if req.Action.ID == "n1" {
				n1Runs.Add(1)
			} else {
				n2Runs.Add(1)
			}
			return ActionResult{Success: true, Done: true, Context: req.Context, Outputs: map[string]any{"ran": req.Action.ID}}
		},
	})
	resumeWF := &Workflow{
		ID: 201,
		Actions: []Action{
			{ID: "n1", Type: "StepCheck", Name: "步骤1"},
			{ID: "n2", Type: "StepCheck", Name: "步骤2"},
		},
		Flows: []ActionFlow{{Source: "n1", Target: "n2"}},
		ExecutionState: &ExecutionState{
			Version: 1,
			Nodes: map[string]*NodeExecutionMeta{
				"n1": {State: "success", Attempt: 1},
				"n2": {State: "pending"},
			},
			Outputs: map[string]map[string]any{"n1": {"ran": "n1"}},
		},
	}
	resumeRes := ExecuteWorkflow(context.Background(), resumeWF, ExecuteOptions{Registry: reg, FromBegin: false})
	if !resumeRes.Success || n1Runs.Load() != 0 || n2Runs.Load() != 1 {
		t.Fatalf("断点恢复异常: ok=%v n1Runs=%d n2Runs=%d", resumeRes.Success, n1Runs.Load(), n2Runs.Load())
	}
}

func TestExecutorRetryAndExclusiveBranchAndJoinAny(t *testing.T) {
	reg := NewRegistry()
	var attempts atomic.Int32
	reg.Register(customFuncAction{
		typ: "FlakySource",
		fn: func(_ context.Context, req ActionRequest) ActionResult {
			if attempts.Add(1) < 2 {
				return ActionResult{Success: false, Done: true, Message: "临时网络抖动", Context: req.Context}
			}
			return ActionResult{Success: true, Done: true, Context: req.Context, Outputs: map[string]any{"score": 95}}
		},
	})

	wf := &Workflow{
		ID: 300,
		Actions: []Action{
			{ID: "src", Type: "FlakySource", Name: "抖动源", BranchPolicy: "exclusive", Retry: &RetryConfig{MaxAttempts: 3, Interval: 0.01, Backoff: 1}},
			{ID: "b1", Type: "NoteAction", Name: "分支1"},
			{ID: "b2", Type: "NoteAction", Name: "分支2"},
			{ID: "end", Type: "NoteAction", Name: "汇合终点", JoinPolicy: "any"},
		},
		Flows: []ActionFlow{
			{ID: "e1", Source: "src", Target: "b1", Condition: "last.score >= 90"},
			{ID: "e2", Source: "src", Target: "b2", Condition: "last.score >= 60"},
			{ID: "e3", Source: "b1", Target: "end"},
			{ID: "e4", Source: "b2", Target: "end"},
		},
	}

	res := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{Registry: reg, FromBegin: true})
	if !res.Success {
		t.Fatalf("重试 + exclusive + any 汇合应成功: %+v", res)
	}
	if attempts.Load() != 2 {
		t.Fatalf("期望重试至第 2 次成功，实际 %d", attempts.Load())
	}
	if res.ExecutionState.Nodes["b1"].State != "success" || res.ExecutionState.Nodes["b2"].State != "skipped" {
		t.Fatalf("exclusive 分支策略不符合预期: b1=%s b2=%s", res.ExecutionState.Nodes["b1"].State, res.ExecutionState.Nodes["b2"].State)
	}
	if res.ExecutionState.Nodes["end"].State != "success" {
		t.Fatalf("join_policy=any 节点应成功执行，实际=%s", res.ExecutionState.Nodes["end"].State)
	}
}

// ==================== 6. Simulator 零副作用推演沙盒 ====================

type spyDownloadGateway struct {
	addCalls atomic.Int32
}

func (s *spyDownloadGateway) DownloadSingle(context.Context, DownloadAddRequest) (string, error) {
	s.addCalls.Add(1)
	return "should-never-happen", nil
}
func (s *spyDownloadGateway) ListTorrents(context.Context, []string, string) ([]DownloadTask, error) {
	return nil, nil
}

type spyRSSGateway struct{}

func (spyRSSGateway) FetchRSS(context.Context, RSSRequest) ([]RSSItem, error) {
	now := time.Now()
	return []RSSItem{
		{Title: "Movie.2026.2160p.REMUX.DVP5-Bad", Link: "https://ex/1", Size: 40 << 30, PubDate: &now},
		{Title: "Movie.2026.2160p.REMUX.HDR10.ZH-Good", Link: "https://ex/2", Size: 50 << 30, PubDate: &now},
	}, nil
}

func TestSimulatorZeroSideEffects(t *testing.T) {
	spyDL := &spyDownloadGateway{}
	sim := NewSimulator(NewRegistry(), &ActionDeps{
		RSS:           spyRSSGateway{},
		TorrentFilter: mockTorrentFilter{},
		Download:      spyDL,
	})

	req := WorkflowSimulateRequest{
		Scenario: "live_dry_run",
		Actions: []Action{
			{ID: "n1", Type: "FetchRssAction", Name: "拉取RSS", Data: map[string]any{"url": "https://ex/rss"}},
			{ID: "n2", Type: "FilterTorrentsAction", Name: "三层过滤", Data: map[string]any{"rule_groups": []string{"4K"}}},
			{ID: "n3", Type: "AddDownloadAction", Name: "添加下载", Data: map[string]any{"downloader": "qB"}},
			{ID: "n4", Type: "SendMessageAction", Name: "通知"},
		},
		Flows: []ActionFlow{
			{ID: "f1", Source: "n1", Target: "n2", Condition: "last.torrents.count > 0"},
			{ID: "f2", Source: "n2", Target: "n3", Condition: "last.torrents.count > 0"},
			{ID: "f3", Source: "n3", Target: "n4"},
		},
	}

	resp := sim.Simulate(context.Background(), req)
	if !resp.Success {
		t.Fatalf("live_dry_run 推演应成功: %+v", resp)
	}
	if spyDL.addCalls.Load() != 0 {
		t.Fatalf("Simulate 沙盒发生副作用，调用了真实下载器 %d 次!", spyDL.addCalls.Load())
	}
	if !resp.Nodes["n3"].DryRunIntercepted || !resp.Nodes["n4"].DryRunIntercepted {
		t.Fatalf("写节点应标记 DryRunIntercepted=true: n3=%+v n4=%+v", resp.Nodes["n3"], resp.Nodes["n4"])
	}
	if resp.Nodes["n2"].OutputsSummary["torrents"] != 1 {
		t.Fatalf("live_dry_run FilterTorrentsAction 应过滤留存 1 条，实际 %+v", resp.Nodes["n2"].OutputsSummary)
	}
	if len(resp.Nodes["n3"].PreviewItems) != 1 || resp.Nodes["n3"].PreviewItems[0].Title != "Movie.2026.2160p.REMUX.HDR10.ZH-Good" {
		t.Fatalf("预览条目不匹配: %+v", resp.Nodes["n3"].PreviewItems)
	}

	// 验证 empty_filter 场景条件阻断下游
	reqEmpty := req
	reqEmpty.Scenario = "empty_filter"
	respEmpty := sim.Simulate(context.Background(), reqEmpty)
	if !respEmpty.Success {
		t.Fatalf("empty_filter 推演应成功完成: %+v", respEmpty)
	}
	if respEmpty.Edges["f2"].State != "unmatched" || respEmpty.Nodes["n3"].State != "skipped" {
		t.Fatalf("empty_filter 下 f2 应 unmatched 且 n3 应 skipped: f2=%s n3=%s", respEmpty.Edges["f2"].State, respEmpty.Nodes["n3"].State)
	}
}

func TestExecutorTimeoutLoopCancelAndFailPolicyAndIncrementalPersistence(t *testing.T) {
	reg := NewRegistry()

	// 1. Timeout 测试
	reg.Register(customFuncAction{
		typ: "HangAction",
		fn: func(ctx context.Context, req ActionRequest) ActionResult {
			select {
			case <-ctx.Done():
				return ActionResult{Success: false, Done: true, Message: "被取消", Context: req.Context}
			case <-time.After(3 * time.Second):
				return ActionResult{Success: true, Done: true, Context: req.Context}
			}
		},
	})
	resTimeout := ExecuteWorkflow(context.Background(), &Workflow{
		ID:      401,
		Actions: []Action{{ID: "h1", Type: "HangAction", Name: "超时测试", Timeout: 1}},
	}, ExecuteOptions{Registry: reg, FromBegin: true})
	if resTimeout.Success || !strings.Contains(resTimeout.ExecutionState.Errors["h1"], "超时") {
		t.Fatalf("期望超时失败，实际: %+v", resTimeout)
	}

	// 2. fail_policy=ignore + join_policy=all_done 测试
	reg.Register(customFuncAction{
		typ: "AlwaysFail",
		fn: func(_ context.Context, req ActionRequest) ActionResult {
			return ActionResult{Success: false, Done: true, Message: "预期错误", Context: req.Context}
		},
	})
	resIgnore := ExecuteWorkflow(context.Background(), &Workflow{
		ID: 402,
		Actions: []Action{
			{ID: "f1", Type: "AlwaysFail", Name: "可忽略节点", FailPolicy: "ignore"},
			{ID: "f2", Type: "NoteAction", Name: "收敛节点", JoinPolicy: "all_done"},
		},
		Flows: []ActionFlow{{Source: "f1", Target: "f2"}},
	}, ExecuteOptions{Registry: reg, FromBegin: true})
	if !resIgnore.Success || resIgnore.ExecutionState.Nodes["f2"].State != "success" {
		t.Fatalf("fail_policy=ignore + all_done 应成功到达收敛节点: %+v", resIgnore)
	}

	// 3. CancelToken 中途取消测试
	started := make(chan struct{})
	reg.Register(customFuncAction{
		typ: "WaitCancel",
		fn: func(ctx context.Context, req ActionRequest) ActionResult {
			close(started)
			<-ctx.Done()
			return ActionResult{Success: false, Done: true, Message: "已取消", Context: req.Context}
		},
	})
	tok := NewCancelToken(context.Background())
	var cancelRes ExecuteResult
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		cancelRes = ExecuteWorkflow(context.Background(), &Workflow{
			ID:      403,
			Actions: []Action{{ID: "w1", Type: "WaitCancel", Name: "等待取消"}},
		}, ExecuteOptions{Registry: reg, CancelToken: tok, FromBegin: true})
	}()
	<-started
	tok.Cancel()
	wg.Wait()
	if cancelRes.Success || !cancelRes.Stopped {
		t.Fatalf("取消令牌中止后应返回 Stopped=true: %+v", cancelRes)
	}

	// 4. FetchRssAction + only_new 端到端持久化写入 ExecutionState 并跨次去重
	now := time.Date(2026, 7, 1, 10, 0, 0, 0, time.Local)
	t1 := now.Add(-1 * time.Minute)
	t2 := now.Add(2 * time.Minute)
	rssFeeds := [][]RSSItem{
		{{Title: "Ep01", Link: "https://ex/1", Size: 1000, PubDate: &t1}},
		{
			{Title: "Ep01", Link: "https://ex/1", Size: 1000, PubDate: &t1},
			{Title: "Ep02", Link: "https://ex/2", Size: 2000, PubDate: &t2},
		},
	}
	round := 0
	mockRSS := rssFuncGateway(func(context.Context, RSSRequest) ([]RSSItem, error) {
		items := rssFeeds[round]
		round++
		return items, nil
	})
	wf := &Workflow{
		ID: 404,
		Actions: []Action{
			{ID: "rss1", Type: "FetchRssAction", Name: "RSS追新", Data: map[string]any{"url": "https://ex/feed", "only_new": true}},
		},
	}
	r1 := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{
		Registry:  reg,
		Deps:      &ActionDeps{RSS: mockRSS, Clock: func() time.Time { return now }},
		FromBegin: true,
	})
	if !r1.Success || len(r1.Context.Torrents) != 0 || r1.ExecutionState.Incremental["rss1"] == nil {
		t.Fatalf("首轮 only_new 应建立基线并返回 0 条: %+v", r1)
	}
	// 将首轮 execution_state 写回工作流后执行第二轮（即使 FromBegin=true 也必须保留增量基线！）
	wf.ExecutionState = r1.ExecutionState
	r2 := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{
		Registry:  reg,
		Deps:      &ActionDeps{RSS: mockRSS, Clock: func() time.Time { return now.Add(3 * time.Minute) }},
		FromBegin: true,
	})
	if !r2.Success || len(r2.Context.Torrents) != 1 || r2.Context.Torrents[0].TorrentInfo.Title != "Ep02" {
		t.Fatalf("次轮 only_new 应仅放行 Ep02，实际: %+v", r2.Context.Torrents)
	}
}

type rssFuncGateway func(context.Context, RSSRequest) ([]RSSItem, error)

func (f rssFuncGateway) FetchRSS(ctx context.Context, req RSSRequest) ([]RSSItem, error) {
	return f(ctx, req)
}

// ==================== 7. 存量 Python 迁移工作流异形 JSON 兼容反序列化 ====================

func TestLegacyPythonWorkflowCompatUnmarshal(t *testing.T) {
	// 场景 1：真实 Python MoviePilot 存量 workflow（含 MediaInfo.genres 为对象数组、tvdb_id 数字、TorrentInfo.size 浮点、
	// execution_state.outputs/errors/action_cache/incremental.seen_at 异形字段、event_conditions 为 []、retry 为数字）
	legacyPayload := `{
		"id": 99,
		"name": "2026年04月新番",
		"trigger_type": "timer",
		"timer": "0 */4 * * *",
		"event_conditions": [],
		"state": "S",
		"actions": [
			{
				"id": "n1",
				"type": "NoteAction",
				"name": "备注步骤",
				"retry": 3,
				"timeout": "30",
				"loop": 0,
				"loop_interval": 15.0,
				"data": []
			},
			{
				"id": "n2",
				"type": "FilterMediasAction",
				"name": "过滤新番",
				"data": {"vote": 7.5}
			}
		],
		"flows": [
			{
				"id": "e1",
				"source": "n1",
				"target": "n2",
				"sourceHandle": "output",
				"targetHandle": "input",
				"animated": 1,
				"data": []
			}
		],
		"context": {
			"content": {"legacy_note": "ok"},
			"progress": 100.0,
			"medias": [
				{
					"source": "themoviedb",
					"type": "电视剧",
					"title": "葬送的芙莉莲",
					"year": 2026,
					"tmdb_id": 209867,
					"tvdb_id": 424536,
					"douban_id": 35927475,
					"vote_average": 8.9,
					"genres": [{"id": 16, "name": "动画"}, {"id": 10759, "name": "动作冒险"}],
					"origin_country": ["JP"],
					"seasons": {"1": [1, 2, {"episode_number": 3}]}
				}
			],
			"torrents": [
				{
					"meta_info": {"title": "Frieren", "year": 2026, "episode_list": [1.0, "2"]},
					"media_info": {
						"title": "葬送的芙莉莲",
						"tvdb_id": 424536,
						"genres": [{"id": 16, "name": "动画"}]
					},
					"torrent_info": {
						"site": 12.0,
						"title": "[ANi] Frieren - 01 [1080P]",
						"size": 1073741824.0,
						"labels": "中字,1080p",
						"site_proxy": 1
					}
				}
			],
			"node_outputs": {
				"n1": ["raw-list-output"],
				"n2": {"count": 1}
			},
			"execute_history": [
				{"action": "过滤新番", "result": null, "message": {"detail": "ok"}}
			]
		},
		"execution_config": [],
		"execution_state": {
			"version": 1.0,
			"nodes": {
				"n1": {"state": "success", "attempt": 1.0, "message": {"ok": true}}
			},
			"outputs": {
				"n1": ["array-output"],
				"n2": {"kept": 1}
			},
			"errors": {
				"n0": {"code": 500, "msg": "legacy-err"}
			},
			"incremental": {
				"rss1": {
					"scope_signature": "abcdef1234567890",
					"baseline_time": "2026-04-01 00:00:00",
					"seen": ["fp1", 12345],
					"seen_at": {"fp1": 1775000000.75}
				}
			},
			"action_cache": {
				"a1": ["k1", 42, {"id": "k3"}],
				"a2": "single-key"
			}
		}
	}`

	var wf Workflow
	if err := json.Unmarshal([]byte(legacyPayload), &wf); err != nil {
		t.Fatalf("存量 Python 迁移工作流反序列化应成功，实际失败: %v", err)
	}
	if len(wf.Actions) != 2 || wf.Actions[0].Retry == nil || wf.Actions[0].Retry.MaxAttempts != 3 || wf.Actions[0].Timeout != 30 {
		t.Fatalf("Action 兼容解析异常: %+v", wf.Actions)
	}
	if len(wf.Flows) != 1 || wf.Flows[0].Animated == nil || !*wf.Flows[0].Animated {
		t.Fatalf("ActionFlow 兼容解析异常: %+v", wf.Flows)
	}
	if wf.Context == nil || len(wf.Context.Medias) != 1 {
		t.Fatalf("Context.Medias 兼容解析异常: %+v", wf.Context)
	}
	m := wf.Context.Medias[0]
	if m.TVDBID != "424536" || m.Year != "2026" || len(m.Genres) != 2 || m.Genres[0] != "动画" || len(m.Seasons[1]) != 3 {
		t.Fatalf("MediaInfo 异形字段归一异常: %+v", m)
	}
	if len(wf.Context.Torrents) != 1 || wf.Context.Torrents[0].TorrentInfo == nil || wf.Context.Torrents[0].TorrentInfo.Size != 1073741824 {
		t.Fatalf("TorrentContext 兼容解析异常: %+v", wf.Context.Torrents)
	}
	if wf.ExecutionState == nil || wf.ExecutionState.Incremental["rss1"] == nil || wf.ExecutionState.Incremental["rss1"].SeenAt["fp1"] != 1775000000 {
		t.Fatalf("ExecutionState.Incremental 浮点时间戳兼容异常: %+v", wf.ExecutionState)
	}
	if len(wf.ExecutionState.ActionCache["a1"]) != 3 || len(wf.ExecutionState.ActionCache["a2"]) != 1 {
		t.Fatalf("ExecutionState.ActionCache 兼容异常: %+v", wf.ExecutionState.ActionCache)
	}

	// 验证解码后的工作流可直接执行成功
	res := ExecuteWorkflow(context.Background(), &wf, ExecuteOptions{FromBegin: true})
	if !res.Success {
		t.Fatalf("解码后的存量工作流执行应成功，实际失败: %+v", res)
	}

	// 场景 2：actions / flows 为 JSON object 字典形态（以 ID 为 key）
	objectShapePayload := `{
		"id": 100,
		"name": "对象形态动作流",
		"actions": {
			"act_a": {"type": "NoteAction", "name": "步骤A"},
			"act_b": {"type": "NoteAction", "name": "步骤B"}
		},
		"flows": {
			"flow_1": {"source": "act_a", "target": "act_b"}
		},
		"context": [],
		"execution_state": []
	}`
	var wfObj Workflow
	if err := json.Unmarshal([]byte(objectShapePayload), &wfObj); err != nil {
		t.Fatalf("actions/flows 为对象形态时反序列化应成功，实际失败: %v", err)
	}
	if len(wfObj.Actions) != 2 || wfObj.Actions[0].ID != "act_a" || wfObj.Actions[1].ID != "act_b" {
		t.Fatalf("对象形态 actions 转换异常: %+v", wfObj.Actions)
	}
	if len(wfObj.Flows) != 1 || wfObj.Flows[0].ID != "flow_1" || wfObj.Flows[0].Source != "act_a" {
		t.Fatalf("对象形态 flows 转换异常: %+v", wfObj.Flows)
	}
	if NormalizeFailPolicy("abort") != "stop" || NormalizeFailPolicy("") != "stop" || NormalizeFailPolicy("continue") != "continue" {
		t.Fatalf("NormalizeFailPolicy 未正确归一化 abort -> stop")
	}
}

type stubSearchGateway struct {
	titleCalls int
	mediaCalls int
	items      []TorrentContext
}

func (s *stubSearchGateway) SearchByTitle(_ context.Context, _ string, _ []int64) ([]TorrentContext, error) {
	s.titleCalls++
	return s.items, nil
}

func (s *stubSearchGateway) SearchByMedia(_ context.Context, _ domain.MediaInfo, _ []int64) ([]TorrentContext, error) {
	s.mediaCalls++
	return s.items, nil
}

func TestFetchTorrentsActionWithSearchGateway(t *testing.T) {
	reg := NewRegistry()
	wf := &Workflow{
		ID:   501,
		Name: "动漫压制",
		Actions: []Action{
			{
				ID:         "search1",
				Type:       "FetchTorrentsAction",
				Name:       "搜索站点资源",
				FailPolicy: "abort",
				Data: map[string]any{
					"search_type": "keyword",
					"name":        "芙莉莲",
					"year":        "2026",
					"sites":       []int64{1, 2},
				},
			},
		},
	}

	// 未装配 SearchGateway 时返回明确错误（且 abort 失败策略归一化为 stop，不再误报无效失败策略）
	resMissing := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{Registry: reg, Deps: &ActionDeps{}, FromBegin: true})
	if resMissing.Success || !strings.Contains(resMissing.ErrMsg, "站源搜索服务未装配") || strings.Contains(resMissing.ErrMsg, "无效失败策略") {
		t.Fatalf("未装配 SearchGateway 时错误信息异常: %+v", resMissing)
	}

	// 装配 SearchGateway 后可正常执行并按年份筛选命中结果
	gw := &stubSearchGateway{
		items: []TorrentContext{
			{MetaInfo: &domain.ParsedMedia{Title: "Frieren", Year: "2026"}, TorrentInfo: &domain.TorrentInfo{SiteID: 1, Title: "Frieren 2026 1080p"}},
			{MetaInfo: &domain.ParsedMedia{Title: "Old", Year: "2020"}, TorrentInfo: &domain.TorrentInfo{SiteID: 1, Title: "Old 2020 1080p"}},
		},
	}
	resOK := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{Registry: reg, Deps: &ActionDeps{Search: gw}, FromBegin: true})
	if !resOK.Success || gw.titleCalls != 1 || len(resOK.Context.Torrents) != 1 || resOK.Context.Torrents[0].TorrentInfo.Title != "Frieren 2026 1080p" {
		t.Fatalf("装配 SearchGateway 后搜索结果异常: ok=%v calls=%d torrents=%+v", resOK.Success, gw.titleCalls, resOK.Context.Torrents)
	}
}

type mockAddDLSearchGW struct {
	items []TorrentContext
}

func (m *mockAddDLSearchGW) SearchByTitle(context.Context, string, []int64) ([]TorrentContext, error) {
	return m.items, nil
}
func (m *mockAddDLSearchGW) SearchByMedia(context.Context, domain.MediaInfo, []int64) ([]TorrentContext, error) {
	return nil, nil
}

type mockAddDLGateway struct {
	existing []DownloadTask
	calls    []string
	failOn   string
}

func (m *mockAddDLGateway) DownloadSingle(_ context.Context, req DownloadAddRequest) (string, error) {
	m.calls = append(m.calls, req.Torrent.TorrentInfo.Title)
	if m.failOn != "" && strings.Contains(req.Torrent.TorrentInfo.Title, m.failOn) {
		return "", errors.New("模拟下载器连接拒绝")
	}
	return "newhash123", nil
}

func (m *mockAddDLGateway) ListTorrents(context.Context, []string, string) ([]DownloadTask, error) {
	return m.existing, nil
}

func TestAddDownloadActionSkipsExistingAndTreatsAllSkippedAsSuccess(t *testing.T) {
	reg := NewRegistry()

	// 场景 1：待添加种子全部已存在于下载器中（qB 已有 hash），应直接跳过、写入 cache 且返回 Success=true
	dlSkip := &mockAddDLGateway{
		existing: []DownloadTask{{DownloadID: "DeadBeef001", Downloader: "Main"}},
	}
	searchSkip := &mockAddDLSearchGW{
		items: []TorrentContext{
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 1, Title: "Show S01E01", InfoHash: "deadbeef001"},
				MediaInfo:   &domain.MediaInfo{Title: "Show", Type: domain.MediaTypeTV},
			},
		},
	}
	wfSkip := &Workflow{
		ID:   502,
		Name: "全跳过不误报失败",
		Actions: []Action{
			{ID: "fetch", Type: "FetchTorrentsAction", Name: "搜索", Data: map[string]any{"search_type": "keyword", "name": "Show"}},
			{ID: "dl", Type: "AddDownloadAction", Name: "添加下载", Data: map[string]any{"downloader": "Main"}},
		},
		Flows: []ActionFlow{
			{ID: "f1", Source: "fetch", Target: "dl"},
		},
	}
	resSkip := ExecuteWorkflow(context.Background(), wfSkip, ExecuteOptions{Registry: reg, Deps: &ActionDeps{Search: searchSkip, Download: dlSkip}, FromBegin: true})
	if !resSkip.Success {
		t.Fatalf("下载器已存在的种子跳过后应成功，不应报 0 个下载任务失败: %+v", resSkip)
	}
	if len(dlSkip.calls) != 0 {
		t.Fatalf("已知 InfoHash 存在于下载器时应提前跳过且不调用 DownloadSingle，实际=%d", len(dlSkip.calls))
	}
	if resSkip.ExecutionState == nil || len(resSkip.ExecutionState.ActionCache["dl"]) != 1 {
		t.Fatalf("跳过已有任务后应写入 action_cache 避免下次重复处理，实际=%+v", resSkip.ExecutionState)
	}

	// 场景 2：无任何已添加且下载器返回真实报错，应返回 Success=false 并携带真实错因
	dlErr := &mockAddDLGateway{failOn: "Broken"}
	searchErr := &mockAddDLSearchGW{
		items: []TorrentContext{
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 1, Title: "Broken Release"},
				MediaInfo:   &domain.MediaInfo{Title: "Broken", Type: domain.MediaTypeTV},
			},
		},
	}
	wfErr := &Workflow{
		ID:   503,
		Name: "真错误需告警",
		Actions: []Action{
			{ID: "fetch", Type: "FetchTorrentsAction", Name: "搜索", Data: map[string]any{"search_type": "keyword", "name": "Broken"}},
			{ID: "dl", Type: "AddDownloadAction", Name: "添加下载", Data: map[string]any{"downloader": "Main"}},
		},
		Flows: []ActionFlow{
			{ID: "f1", Source: "fetch", Target: "dl"},
		},
	}
	resErr := ExecuteWorkflow(context.Background(), wfErr, ExecuteOptions{Registry: reg, Deps: &ActionDeps{Search: searchErr, Download: dlErr}, FromBegin: true})
	if resErr.Success || !strings.Contains(resErr.ErrMsg, "模拟下载器连接拒绝") {
		t.Fatalf("真实错误应失败并携带原因，实际: %+v", resErr)
	}
}

type mockOnlyLackMediaGW struct {
	existCalls int
	existByID  map[int]*ExistMediaInfo
}

func (m *mockOnlyLackMediaGW) RecognizeByMeta(context.Context, *domain.ParsedMedia) (*domain.MediaInfo, error) {
	return nil, nil
}
func (m *mockOnlyLackMediaGW) RecognizeByPath(context.Context, string) (*domain.ParsedMedia, *domain.MediaInfo, error) {
	return nil, nil, nil
}
func (m *mockOnlyLackMediaGW) ScrapeMetadata(context.Context, FileItem, *domain.ParsedMedia, *domain.MediaInfo) error {
	return nil
}
func (m *mockOnlyLackMediaGW) MediaExists(_ context.Context, media *domain.MediaInfo) (*ExistMediaInfo, error) {
	m.existCalls++
	if media != nil && m.existByID != nil {
		if ex, ok := m.existByID[media.TMDBID]; ok {
			return ex, nil
		}
	}
	return &ExistMediaInfo{Exists: false}, nil
}
func (m *mockOnlyLackMediaGW) FetchRanking(context.Context, string) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (m *mockOnlyLackMediaGW) FetchCustomAPI(context.Context, string) ([]domain.MediaInfo, error) {
	return nil, nil
}

type mockConflictDLGateway struct {
	calls []string
}

func (m *mockConflictDLGateway) DownloadSingle(_ context.Context, req DownloadAddRequest) (string, error) {
	m.calls = append(m.calls, req.Torrent.TorrentInfo.Title)
	return "", errors.New("info_hash 65206c50dda11c8a24c4b3fa1c967a2b1d77fb64 已归属另一作品 (tmdb-205493)，拒绝跨作品复下")
}

func (m *mockConflictDLGateway) ListTorrents(context.Context, []string, string) ([]DownloadTask, error) {
	return nil, nil
}

func TestAddDownloadActionOnlyLackSkipsExistingEpisodesAndCachesMediaLookup(t *testing.T) {
	reg := NewRegistry()
	s1 := 1
	ep1 := 1
	mediaGW := &mockOnlyLackMediaGW{
		existByID: map[int]*ExistMediaInfo{
			99001: {Exists: true, Seasons: map[int][]int{1: {1, 2}}},
		},
	}
	dlGW := &mockAddDLGateway{}
	searchGW := &mockAddDLSearchGW{
		items: []TorrentContext{
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 3, Title: "Anime S01E01 1080p CR ADWeb"},
				MetaInfo:    &domain.ParsedMedia{Title: "Anime", BeginSeason: &s1, BeginEpisode: &ep1},
				MediaInfo:   &domain.MediaInfo{Title: "Anime", Year: "2026", Type: domain.MediaTypeTV, TMDBID: 99001},
			},
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 3, Title: "Anime S01E02 1080p CR ADWeb"},
				MetaInfo:    &domain.ParsedMedia{Title: "Anime", BeginSeason: &s1, EpisodeList: []int{2}},
				MediaInfo:   &domain.MediaInfo{Title: "Anime", Year: "2026", Type: domain.MediaTypeTV, TMDBID: 99001},
			},
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 3, Title: "Anime S01E03 1080p CR ADWeb"},
				MetaInfo:    &domain.ParsedMedia{Title: "Anime", BeginSeason: &s1, EpisodeList: []int{3}},
				MediaInfo:   &domain.MediaInfo{Title: "Anime", Year: "2026", Type: domain.MediaTypeTV, TMDBID: 99001},
			},
		},
	}
	wf := &Workflow{
		ID:   504,
		Name: "新番 only_lack 查重跳过",
		Actions: []Action{
			{ID: "fetch", Type: "FetchTorrentsAction", Name: "搜索", Data: map[string]any{"search_type": "keyword", "name": "Anime"}},
			{ID: "dl", Type: "AddDownloadAction", Name: "添加下载", Data: map[string]any{"only_lack": true}},
		},
		Flows: []ActionFlow{{ID: "f1", Source: "fetch", Target: "dl"}},
	}
	res := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{
		Registry: reg,
		Deps:     &ActionDeps{Search: searchGW, Media: mediaGW, Download: dlGW},
		FromBegin: true,
	})
	if !res.Success {
		t.Fatalf("工作流应执行成功: %+v", res)
	}
	if len(dlGW.calls) != 1 || dlGW.calls[0] != "Anime S01E03 1080p CR ADWeb" {
		t.Fatalf("应仅下载媒体库缺失的 E03，实际 calls=%v", dlGW.calls)
	}
	if mediaGW.existCalls != 1 {
		t.Fatalf("同部剧多集单轮内应复用 MediaExists 缓存仅查 1 次，实际=%d", mediaGW.existCalls)
	}
}

func TestAddDownloadActionTreatsCrossWorkHashConflictAsSkipAndCaches(t *testing.T) {
	reg := NewRegistry()
	dlGW := &mockConflictDLGateway{}
	searchGW := &mockAddDLSearchGW{
		items: []TorrentContext{
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 3, Title: "The Prince of Tennis II S03E10 2026 1080p CR WEB-DL-ADWeb"},
				MediaInfo:   &domain.MediaInfo{Title: "新网球王子", Type: domain.MediaTypeTV, TMDBID: 67249},
			},
		},
	}
	wf := &Workflow{
		ID:   505,
		Name: "跨作品冲突不刷红牌",
		Actions: []Action{
			{ID: "fetch", Type: "FetchTorrentsAction", Name: "搜索", Data: map[string]any{"search_type": "keyword", "name": "Prince"}},
			{ID: "dl", Type: "AddDownloadAction", Name: "添加下载", Data: map[string]any{}},
		},
		Flows: []ActionFlow{{ID: "f1", Source: "fetch", Target: "dl"}},
	}
	res1 := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{
		Registry:  reg,
		Deps:      &ActionDeps{Search: searchGW, Download: dlGW},
		FromBegin: true,
	})
	if !res1.Success {
		t.Fatalf("跨作品历史冲突属于防护跳过，不应标失败: %+v", res1)
	}
	if res1.ExecutionState == nil || len(res1.ExecutionState.ActionCache["dl"]) != 1 {
		t.Fatalf("跳过跨作品冲突后应写入 action_cache，实际=%+v", res1.ExecutionState)
	}

	// 第二轮带入持久化后的 ExecutionState，不应再重复调 DownloadSingle
	wf.ExecutionState = res1.ExecutionState
	res2 := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{
		Registry:  reg,
		Deps:      &ActionDeps{Search: searchGW, Download: dlGW},
		FromBegin: true,
	})
	if !res2.Success || len(dlGW.calls) != 1 {
		t.Fatalf("第二轮应直接命中 cache 不再重调 DownloadSingle: ok=%v calls=%d", res2.Success, len(dlGW.calls))
	}
}

type mockCoveredPackDLGateway struct {
	reqs []DownloadAddRequest
}

func (m *mockCoveredPackDLGateway) DownloadSingle(_ context.Context, req DownloadAddRequest) (string, error) {
	m.reqs = append(m.reqs, req)
	return "", errors.New("种子内实际视频集号均已在媒体库覆盖，拦截误下: E01-E12")
}

func (m *mockCoveredPackDLGateway) ListTorrents(context.Context, []string, string) ([]DownloadTask, error) {
	return nil, nil
}

func TestAddDownloadActionOnlyLackForwardsExistingEpisodesForBareSeasonPack(t *testing.T) {
	reg := NewRegistry()
	s1 := 1
	mediaGW := &mockOnlyLackMediaGW{
		existByID: map[int]*ExistMediaInfo{
			324335: {Exists: true, Seasons: map[int][]int{1: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}}},
		},
	}
	dlGW := &mockCoveredPackDLGateway{}
	searchGW := &mockAddDLSearchGW{
		items: []TorrentContext{
			{
				TorrentInfo: &domain.TorrentInfo{SiteID: 3, Title: "Iwamoto-senpai no Suisen S01 2026 1080p CR WEB-DL x264 AAC-ADWeb"},
				// 裸季号整季包：无 EpisodeList，且轻量 MediaInfo.Seasons 为空
				MetaInfo:  &domain.ParsedMedia{Title: "Iwamoto-senpai no Suisen", BeginSeason: &s1},
				MediaInfo: &domain.MediaInfo{Title: "岩元前辈的推荐", Year: "2026", Type: domain.MediaTypeTV, TMDBID: 324335},
			},
		},
	}
	wf := &Workflow{
		ID:   506,
		Name: "裸季号整季包透传媒体库已有集数",
		Actions: []Action{
			{ID: "fetch", Type: "FetchTorrentsAction", Name: "搜索", Data: map[string]any{"search_type": "keyword", "name": "Iwamoto"}},
			{ID: "dl", Type: "AddDownloadAction", Name: "添加下载", Data: map[string]any{"only_lack": true}},
		},
		Flows: []ActionFlow{{ID: "f1", Source: "fetch", Target: "dl"}},
	}
	res := ExecuteWorkflow(context.Background(), wf, ExecuteOptions{
		Registry:  reg,
		Deps:      &ActionDeps{Search: searchGW, Media: mediaGW, Download: dlGW},
		FromBegin: true,
	})
	if !res.Success {
		t.Fatalf("媒体库覆盖拦截属于防护性跳过，工作流应成功: %+v", res)
	}
	if len(dlGW.reqs) != 1 {
		t.Fatalf("应调用 DownloadSingle 1 次交由 .torrent 真实集号核验，实际=%d", len(dlGW.reqs))
	}
	if !dlGW.reqs[0].OnlyLack || len(dlGW.reqs[0].ExistingEpisodes) != 12 {
		t.Fatalf("应透传 OnlyLack=true 与媒体库已有 12 集，实际 OnlyLack=%v ExistingEpisodes=%v", dlGW.reqs[0].OnlyLack, dlGW.reqs[0].ExistingEpisodes)
	}
	if res.ExecutionState == nil || len(res.ExecutionState.ActionCache["dl"]) != 1 {
		t.Fatalf("媒体库覆盖跳过后应写入 action_cache 避免反复拉种，实际=%+v", res.ExecutionState)
	}
}
