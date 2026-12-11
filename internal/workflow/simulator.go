package workflow

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	maxPreviewItems  = 10
	maxLiveRecognize = 12
)

var validSimulateScenarios = map[string]string{
	"live_dry_run": "真实数据演练（不执行下载/入库/通知）",
	"normal":       "离线沙盒：常规有数据",
	"empty_source": "离线沙盒：源数据为空",
	"empty_filter": "离线沙盒：过滤结果为空",
}

var dynamicContextActions = map[string]struct{}{
	"InvokePluginAction": {},
	"SendEventAction":    {},
}

var writeSideEffectActions = map[string]struct{}{
	"AddDownloadAction":  {},
	"AddSubscribeAction": {},
	"TransferFileAction": {},
	"ScrapeFileAction":   {},
	"SendMessageAction":  {},
	"SendEventAction":    {},
	"InvokePluginAction": {},
}

// Simulator 实现 /api/v1/workflow/simulate 零副作用推演沙盒。
// 绝不执行真实下载、订阅、整理、刮削、发信、事件广播、插件执行或持久化基线修改。
type Simulator struct {
	Registry *Registry
	Deps     *ActionDeps // 仅在 scenario == "live_dry_run" 时用于只读查询，严禁调用任何写方法
}

// NewSimulator 创建工作流模拟器。
func NewSimulator(registry *Registry, deps *ActionDeps) *Simulator {
	if registry == nil {
		registry = NewRegistry()
	}
	if deps != nil && deps.PluginActions != nil && registry.PluginActionGateway() == nil {
		registry.SetPluginActionGateway(deps.PluginActions)
	}
	return &Simulator{Registry: registry, Deps: deps}
}

func isDynamicContextAction(actionType string) bool {
	if _, ok := dynamicContextActions[actionType]; ok {
		return true
	}
	_, _, isPlugin := ParsePluginActionType(actionType)
	return isPlugin
}

func isWriteSideEffectAction(actionType string) bool {
	if _, ok := writeSideEffectActions[actionType]; ok {
		return true
	}
	_, _, isPlugin := ParsePluginActionType(actionType)
	return isPlugin
}

func (s *Simulator) pluginActionGateway() PluginActionGateway {
	if s.Deps != nil && s.Deps.PluginActions != nil {
		return s.Deps.PluginActions
	}
	if s.Registry != nil {
		return s.Registry.PluginActionGateway()
	}
	return nil
}

// Simulate 执行无副作用模拟推演，返回完整的节点状态、边评估结果、产出预览与静态/动态诊断报告。
func (s *Simulator) Simulate(ctx context.Context, req WorkflowSimulateRequest) WorkflowSimulateResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	var diagnostics []WorkflowSimulateDiagnostic

	scenario := strings.TrimSpace(req.Scenario)
	if scenario == "" {
		scenario = "normal"
	}
	if _, ok := validSimulateScenarios[scenario]; !ok {
		diagnostics = append(diagnostics, WorkflowSimulateDiagnostic{
			Level:   "warning",
			Message: fmt.Sprintf("未知模拟场景「%s」，已自动回退为 normal（常规有数据）", scenario),
		})
		scenario = "normal"
	}

	if len(req.Actions) == 0 {
		diagnostics = append(diagnostics, WorkflowSimulateDiagnostic{
			Level:   "warning",
			Message: "工作流尚未添加任何动作节点",
		})
		return WorkflowSimulateResponse{
			Success:        true,
			Scenario:       scenario,
			Summary:        "工作流为空，无可执行动作节点",
			ExecutionOrder: []string{},
			Nodes:          map[string]SimulatedNodeState{},
			Edges:          map[string]SimulatedEdgeState{},
			Diagnostics:    diagnostics,
		}
	}

	actions, order := s.parseActions(req.Actions, &diagnostics)
	if len(actions) == 0 {
		return WorkflowSimulateResponse{
			Success:        false,
			Scenario:       scenario,
			Summary:        "所有动作节点均缺少有效 ID，无法模拟",
			ExecutionOrder: []string{},
			Nodes:          map[string]SimulatedNodeState{},
			Edges:          map[string]SimulatedEdgeState{},
			Diagnostics:    diagnostics,
		}
	}

	flows, edgeKeys, outgoing, incoming := s.parseFlows(req.Flows, actions, &diagnostics)

	// 1. 静态图结构诊断：环路/起点、孤立节点、输入契约断层
	hasCycleErr := s.diagnoseCyclesAndRoots(actions, order, incoming, flows, &diagnostics)
	s.diagnoseIsolatedNodes(actions, order, incoming, outgoing, &diagnostics)
	s.diagnoseInputContracts(actions, order, flows, incoming, &diagnostics)

	// 2. 按完整拓扑与策略语义执行纯内存无副作用模拟
	simRes := s.runTopologicalSimulation(ctx, actions, order, flows, edgeKeys, outgoing, incoming, scenario, req.ExecutionState, &diagnostics)

	overallSuccess := simRes.success && !hasCycleErr
	summary := s.buildSummary(scenario, overallSuccess, hasCycleErr, len(actions), simRes.nodes, simRes.executionOrder)

	if diagnostics == nil {
		diagnostics = []WorkflowSimulateDiagnostic{}
	}
	return WorkflowSimulateResponse{
		Success:        overallSuccess,
		Scenario:       scenario,
		Summary:        summary,
		ExecutionOrder: simRes.executionOrder,
		Nodes:          simRes.nodes,
		Edges:          simRes.edges,
		Diagnostics:    diagnostics,
	}
}

func (s *Simulator) displayName(a Action) string {
	if a.Name != "" {
		return a.Name
	}
	if h, ok := s.Registry.Get(a.Type); ok && h.Name() != "" {
		return h.Name()
	}
	if a.Type != "" {
		return a.Type
	}
	if a.ID != "" {
		return a.ID
	}
	return "未命名节点"
}

func (s *Simulator) parseActions(raw []Action, diags *[]WorkflowSimulateDiagnostic) (map[string]Action, []string) {
	actions := make(map[string]Action, len(raw))
	order := make([]string, 0, len(raw))
	for i, a := range raw {
		if a.ID == "" {
			*diags = append(*diags, WorkflowSimulateDiagnostic{
				Level:   "error",
				Message: fmt.Sprintf("第 %d 个动作节点缺少节点 ID", i+1),
			})
			continue
		}
		if _, dup := actions[a.ID]; dup {
			nid := a.ID
			*diags = append(*diags, WorkflowSimulateDiagnostic{
				Level:   "warning",
				NodeID:  &nid,
				Message: fmt.Sprintf("存在重复的节点 ID「%s」，后续定义已覆盖前序节点", a.ID),
			})
		} else {
			order = append(order, a.ID)
		}
		actions[a.ID] = a
	}
	return actions, order
}

func (s *Simulator) parseFlows(
	raw []ActionFlow,
	actions map[string]Action,
	diags *[]WorkflowSimulateDiagnostic,
) ([]ActionFlow, []string, map[string][]int, map[string][]int) {
	flows := make([]ActionFlow, 0, len(raw))
	edgeKeys := make([]string, 0, len(raw))
	used := make(map[string]struct{})
	outgoing := make(map[string][]int)
	incoming := make(map[string][]int)

	for i, f := range raw {
		if f.Source == "" || f.Target == "" {
			var nid *string
			if f.Source != "" {
				v := f.Source
				nid = &v
			} else if f.Target != "" {
				v := f.Target
				nid = &v
			}
			*diags = append(*diags, WorkflowSimulateDiagnostic{
				Level:   "warning",
				NodeID:  nid,
				Message: "存在缺少源节点或目标节点的无效连线，模拟时已忽略",
			})
			continue
		}
		_, srcOK := actions[f.Source]
		_, dstOK := actions[f.Target]
		if !srcOK || !dstOK {
			missing := f.Source
			var nid *string
			if srcOK {
				missing = f.Target
				v := f.Source
				nid = &v
			}
			*diags = append(*diags, WorkflowSimulateDiagnostic{
				Level:   "warning",
				NodeID:  nid,
				Message: fmt.Sprintf("连线引用了不存在的节点「%s」，模拟时已忽略", missing),
			})
			continue
		}

		baseID := f.ID
		if baseID == "" {
			baseID = fmt.Sprintf("%s->%s", f.Source, f.Target)
		}
		ekey := baseID
		if _, dup := used[ekey]; dup {
			ekey = fmt.Sprintf("%s:%d", baseID, i)
		}
		used[ekey] = struct{}{}
		idx := len(flows)
		flows = append(flows, f)
		edgeKeys = append(edgeKeys, ekey)
		outgoing[f.Source] = append(outgoing[f.Source], idx)
		incoming[f.Target] = append(incoming[f.Target], idx)
	}
	return flows, edgeKeys, outgoing, incoming
}

func (s *Simulator) diagnoseCyclesAndRoots(
	actions map[string]Action,
	order []string,
	incoming map[string][]int,
	flows []ActionFlow,
	diags *[]WorkflowSimulateDiagnostic,
) bool {
	cycleIDs := DetectCycleNodes(actions, order, flows)
	if len(cycleIDs) == 0 {
		return false
	}
	hasRoot := false
	for _, id := range order {
		if len(incoming[id]) == 0 {
			hasRoot = true
			break
		}
	}
	names := make([]string, len(cycleIDs))
	for i, id := range cycleIDs {
		names[i] = fmt.Sprintf("「%s」", s.displayName(actions[id]))
	}
	first := cycleIDs[0]
	msg := fmt.Sprintf("工作流存在有向环路，无法完成拓扑调度，环路涉及节点：%s", strings.Join(names, "、"))
	if !hasRoot {
		msg = fmt.Sprintf("工作流缺少无入边的起始节点且存在有向环路，环路涉及节点：%s", strings.Join(names, "、"))
	}
	*diags = append(*diags, WorkflowSimulateDiagnostic{
		Level:   "error",
		NodeID:  &first,
		Message: msg,
	})
	return true
}

func (s *Simulator) diagnoseIsolatedNodes(
	actions map[string]Action,
	order []string,
	incoming, outgoing map[string][]int,
	diags *[]WorkflowSimulateDiagnostic,
) {
	if len(actions) <= 1 {
		return
	}
	for _, id := range order {
		a := actions[id]
		if a.Type == "NoteAction" {
			continue
		}
		if len(incoming[id]) == 0 && len(outgoing[id]) == 0 {
			nid := id
			*diags = append(*diags, WorkflowSimulateDiagnostic{
				Level:   "info",
				NodeID:  &nid,
				Message: fmt.Sprintf("节点「%s」未连接任何上下游连线，将作为独立节点运行", s.displayName(a)),
			})
		}
	}
}

func (s *Simulator) diagnoseInputContracts(
	actions map[string]Action,
	order []string,
	flows []ActionFlow,
	incoming map[string][]int,
	diags *[]WorkflowSimulateDiagnostic,
) {
	for _, id := range order {
		a := actions[id]
		required := s.effectiveRequiredInputs(a)
		if len(required) == 0 {
			continue
		}
		ancestors := collectAncestors(id, flows, incoming)
		hasDynamic := false
		produced := make(map[string]struct{})
		for ancID := range ancestors {
			anc, ok := actions[ancID]
			if !ok {
				continue
			}
			if isDynamicContextAction(anc.Type) {
				hasDynamic = true
				break
			}
			for name := range s.declaredOutputNames(anc) {
				produced[name] = struct{}{}
			}
		}
		if hasDynamic {
			continue
		}
		nodeName := s.displayName(a)
		for _, field := range required {
			if _, ok := produced[field.Name]; !ok {
				nid := id
				desc := field.Name
				if field.Label != "" && field.Label != field.Name {
					desc = fmt.Sprintf("%s(%s)", field.Label, field.Name)
				}
				*diags = append(*diags, WorkflowSimulateDiagnostic{
					Level:   "warning",
					NodeID:  &nid,
					Message: fmt.Sprintf("节点「%s」需要上游提供「%s」，但上游链路未产出该数据", nodeName, desc),
				})
			}
		}
	}
}

func (s *Simulator) effectiveRequiredInputs(a Action) []ContractField {
	contract := s.Registry.Contract(a.Type)
	if len(contract.Inputs) == 0 {
		return nil
	}
	if a.Type == "FetchTorrentsAction" {
		st := dataString(a.Data, "search_type")
		if st == "" || st == "keyword" {
			return nil
		}
	}
	if a.Type == "TransferFileAction" {
		src := dataString(a.Data, "source")
		expected := "downloads"
		if src != "" && src != "downloads" {
			expected = "fileitems"
		}
		var out []ContractField
		for _, f := range contract.Inputs {
			if f.Name == expected {
				out = append(out, f)
			}
		}
		return out
	}
	return contract.Inputs
}

func (s *Simulator) declaredOutputNames(a Action) map[string]struct{} {
	names := make(map[string]struct{})
	for _, f := range s.Registry.Contract(a.Type).Outputs {
		if f.Name != "" {
			names[f.Name] = struct{}{}
		}
	}
	rawOut := a.Outputs
	if rawOut == nil && a.Data != nil {
		rawOut = a.Data["outputs"]
	}
	switch v := rawOut.(type) {
	case map[string]any:
		for k, cfg := range v {
			names[k] = struct{}{}
			if m, ok := cfg.(map[string]any); ok {
				if t := dataString(m, "target"); t != "" {
					names[t] = struct{}{}
				}
			}
		}
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if n := dataString(m, "name"); n != "" {
					names[n] = struct{}{}
				}
				if t := dataString(m, "target"); t != "" {
					names[t] = struct{}{}
				}
			} else if str, ok := item.(string); ok && str != "" {
				names[str] = struct{}{}
			}
		}
	}
	return names
}

func collectAncestors(nodeID string, flows []ActionFlow, incoming map[string][]int) map[string]struct{} {
	ancestors := make(map[string]struct{})
	var stack []string
	for _, idx := range incoming[nodeID] {
		if src := flows[idx].Source; src != "" && src != nodeID {
			stack = append(stack, src)
		}
	}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, seen := ancestors[cur]; seen {
			continue
		}
		ancestors[cur] = struct{}{}
		for _, idx := range incoming[cur] {
			src := flows[idx].Source
			if src != "" && src != nodeID {
				if _, seen := ancestors[src]; !seen {
					stack = append(stack, src)
				}
			}
		}
	}
	return ancestors
}

// simRunOutput 汇总拓扑模拟结果。
type simRunOutput struct {
	success        bool
	executionOrder []string
	nodes          map[string]SimulatedNodeState
	edges          map[string]SimulatedEdgeState
}

func (s *Simulator) runTopologicalSimulation(
	ctx context.Context,
	actions map[string]Action,
	order []string,
	flows []ActionFlow,
	edgeKeys []string,
	outgoing, incoming map[string][]int,
	scenario string,
	execState *ExecutionState,
	diags *[]WorkflowSimulateDiagnostic,
) simRunOutput {
	ac := NewActionContext()

	nodeStates := make(map[string]string, len(order))
	nodeMessages := make(map[string]string, len(order))
	nodeSummaries := make(map[string]map[string]int, len(order))
	nodeSteps := make(map[string]*int, len(order))
	nodePreviews := make(map[string][]PreviewItem, len(order))
	nodeIntercepted := make(map[string]bool, len(order))
	for _, id := range order {
		nodeStates[id] = "pending"
		nodeMessages[id] = "[模拟] 未到达该节点"
		nodeSummaries[id] = map[string]int{}
		nodePreviews[id] = []PreviewItem{}
	}

	edgeStates := make(map[string]string, len(flows))
	for _, key := range edgeKeys {
		edgeStates[key] = "skipped"
	}

	flowFinished := make(map[string]struct{})
	flowSatisfied := make(map[string]struct{})
	flowFailed := make(map[string]struct{})
	queuedOrDone := make(map[string]struct{})
	var queue []string
	executionOrder := make([]string, 0, len(order))
	hasFailure := false
	halted := false

	getJoinPolicy := func(targetID string, inIdx []int) string {
		act := actions[targetID]
		if act.JoinPolicy != "" {
			return NormalizeJoinPolicy(act.JoinPolicy)
		}
		if v := dataString(act.Data, "join_policy"); v != "" {
			return NormalizeJoinPolicy(v)
		}
		for _, idx := range inIdx {
			f := flows[idx]
			if f.JoinPolicy != "" {
				return NormalizeJoinPolicy(f.JoinPolicy)
			}
			if v := dataString(f.Data, "join_policy"); v != "" {
				return NormalizeJoinPolicy(v)
			}
		}
		return "all_success"
	}

	getBranchPolicy := func(srcID string, outIdx []int) string {
		act := actions[srcID]
		if act.BranchPolicy != "" {
			return NormalizeBranchPolicy(act.BranchPolicy)
		}
		if v := dataString(act.Data, "branch_policy"); v != "" {
			return NormalizeBranchPolicy(v)
		}
		for _, idx := range outIdx {
			f := flows[idx]
			if f.BranchPolicy != "" {
				return NormalizeBranchPolicy(f.BranchPolicy)
			}
			if v := dataString(f.Data, "branch_policy"); v != "" {
				return NormalizeBranchPolicy(v)
			}
		}
		return "parallel"
	}

	getFailPolicy := func(act Action) string {
		if act.FailPolicy != "" {
			return NormalizeFailPolicy(act.FailPolicy)
		}
		return NormalizeFailPolicy(dataString(act.Data, "fail_policy"))
	}

	enqueue := func(nid string) {
		if halted {
			return
		}
		if nodeStates[nid] != "pending" {
			return
		}
		if _, seen := queuedOrDone[nid]; seen {
			return
		}
		queuedOrDone[nid] = struct{}{}
		nodeStates[nid] = "queued"
		queue = append(queue, nid)
	}

	var releaseSuccessors func(sourceID string, sourceOK bool)

	skipNode := func(nid, reason string) {
		if nodeStates[nid] != "pending" && nodeStates[nid] != "queued" {
			return
		}
		nodeStates[nid] = "skipped"
		nodeMessages[nid] = reason
		releaseSuccessors(nid, false)
	}

	evalTarget := func(targetID string) {
		if halted || nodeStates[targetID] != "pending" {
			return
		}
		inIdx := incoming[targetID]
		if len(inIdx) == 0 {
			enqueue(targetID)
			return
		}
		total := len(inIdx)
		finished, satisfied, failed := 0, 0, 0
		for _, idx := range inIdx {
			ekey := edgeKeys[idx]
			if _, ok := flowFinished[ekey]; ok {
				finished++
			}
			if _, ok := flowSatisfied[ekey]; ok {
				satisfied++
			}
			if _, ok := flowFailed[ekey]; ok {
				failed++
			}
		}
		jp := getJoinPolicy(targetID, inIdx)
		switch jp {
		case "fail_fast":
			if failed > 0 {
				skipNode(targetID, "[模拟] 上游失败触发 fail_fast，已取消后续节点")
			} else if finished == total && satisfied == total {
				enqueue(targetID)
			} else if finished == total {
				skipNode(targetID, "[模拟] 上游条件未全部满足，已跳过")
			}
		case "any_success":
			if satisfied > 0 {
				enqueue(targetID)
			} else if finished == total {
				skipNode(targetID, "[模拟] 所有上游条件均未满足，已跳过")
			}
		case "all_done":
			if finished == total {
				enqueue(targetID)
			}
		case "all_success":
			if finished != total {
				return
			}
			if satisfied == total {
				enqueue(targetID)
			} else {
				skipNode(targetID, "[模拟] 上游条件未全部满足，已跳过")
			}
		default:
			hasFailure = true
			halted = true
			nid := targetID
			*diags = append(*diags, WorkflowSimulateDiagnostic{
				Level:   "error",
				NodeID:  &nid,
				Message: fmt.Sprintf("节点「%s」汇合策略无效：%s", s.displayName(actions[targetID]), jp),
			})
		}
	}

	releaseSuccessors = func(sourceID string, sourceOK bool) {
		outIdx := outgoing[sourceID]
		bp := getBranchPolicy(sourceID, outIdx)
		matchedExclusive := ""
		srcState := nodeStates[sourceID]

		for _, idx := range outIdx {
			flow := flows[idx]
			ekey := edgeKeys[idx]
			if _, done := flowFinished[ekey]; done {
				continue
			}
			condMatched := false
			if sourceOK {
				ok, err := EvaluateCondition(getFlowCondition(flow), ac)
				if err != nil {
					hasFailure = true
					halted = true
					edgeStates[ekey] = "failed"
					flowFinished[ekey] = struct{}{}
					flowFailed[ekey] = struct{}{}
					nid := sourceID
					*diags = append(*diags, WorkflowSimulateDiagnostic{
						Level:   "error",
						NodeID:  &nid,
						Message: fmt.Sprintf("连线条件表达式求值失败：%v", err),
					})
					return
				}
				condMatched = ok
				if bp == "exclusive" && condMatched {
					if matchedExclusive != "" {
						condMatched = false
					} else {
						matchedExclusive = ekey
					}
				}
				if condMatched {
					edgeStates[ekey] = "matched"
				} else {
					edgeStates[ekey] = "unmatched"
				}
			} else {
				if srcState == "failed" {
					edgeStates[ekey] = "failed"
					flowFailed[ekey] = struct{}{}
				} else {
					edgeStates[ekey] = "skipped"
				}
			}
			flowFinished[ekey] = struct{}{}
			if sourceOK && condMatched {
				flowSatisfied[ekey] = struct{}{}
			}
			evalTarget(flow.Target)
		}
	}

	// 初始化无入边起点入队
	for _, id := range order {
		if len(incoming[id]) == 0 {
			enqueue(id)
		}
	}

	step := 0
	for len(queue) > 0 && !halted {
		curID := queue[0]
		queue = queue[1:]
		if nodeStates[curID] != "queued" {
			continue
		}
		act := actions[curID]
		step++
		stepNum := step
		nodeSteps[curID] = &stepNum
		executionOrder = append(executionOrder, curID)

		ok, msg, outputs, previews, intercepted := s.simulateSingleAction(ctx, act, len(incoming[curID]) > 0, ac, scenario, execState, diags)
		nodePreviews[curID] = previews
		nodeIntercepted[curID] = intercepted

		if !ok {
			nodeStates[curID] = "failed"
			nodeMessages[curID] = msg
			nodeSummaries[curID] = map[string]int{}
			fp := getFailPolicy(act)
			if fp != "ignore" {
				hasFailure = true
			}
			if fp != "continue" && fp != "ignore" {
				if fp != "stop" {
					nid := curID
					*diags = append(*diags, WorkflowSimulateDiagnostic{
						Level:   "error",
						NodeID:  &nid,
						Message: fmt.Sprintf("节点「%s」配置了无效失败策略：%s", s.displayName(act), fp),
					})
				}
				for _, idx := range outgoing[curID] {
					edgeStates[edgeKeys[idx]] = "failed"
				}
				halted = true
				queue = nil
				break
			}
			releaseSuccessors(curID, false)
			continue
		}

		nodeStates[curID] = "success"
		nodeMessages[curID] = msg
		summaryMap := make(map[string]int, len(outputs))
		for k, v := range outputs {
			summaryMap[k] = valueSummaryCount(v)
		}
		nodeSummaries[curID] = summaryMap
		ac.NodeOutputs[curID] = outputs
		ac.RuntimeState["last_outputs"] = outputs
		s.mergeSimulatedOutputs(act, outputs, ac)
		releaseSuccessors(curID, true)
	}

	nodesOut := make(map[string]SimulatedNodeState, len(order))
	for _, id := range order {
		st := nodeStates[id]
		if st == "pending" || st == "queued" {
			st = "unreached"
		}
		nodesOut[id] = SimulatedNodeState{
			ID:                id,
			Name:              s.displayName(actions[id]),
			Type:              actions[id].Type,
			State:             st,
			Message:           nodeMessages[id],
			OutputsSummary:    nodeSummaries[id],
			Step:              nodeSteps[id],
			PreviewItems:      nodePreviews[id],
			DryRunIntercepted: nodeIntercepted[id],
		}
	}

	edgesOut := make(map[string]SimulatedEdgeState, len(flows))
	for idx, flow := range flows {
		ekey := edgeKeys[idx]
		edgesOut[ekey] = SimulatedEdgeState{
			ID:        ekey,
			Source:    flow.Source,
			Target:    flow.Target,
			Condition: getFlowCondition(flow),
			State:     edgeStates[ekey],
		}
	}

	return simRunOutput{
		success:        !hasFailure,
		executionOrder: executionOrder,
		nodes:          nodesOut,
		edges:          edgesOut,
	}
}

func (s *Simulator) mergeSimulatedOutputs(action Action, outputs map[string]any, ac *ActionContext) {
	if (action.Type == "TransferFileAction" || action.Type == "ScrapeFileAction") && outputs["fileitems"] != nil {
		applyMergeToContext(ac, "fileitems", outputs["fileitems"], "replace", "")
		return
	}
	contract := s.Registry.Contract(action.Type)
	for k, v := range outputs {
		targetKey, policy, id := resolveOutputMergeSpec(action, contract, k, v)
		if isEmptyValue(v) && policy != "replace" {
			continue
		}
		applyMergeToContext(ac, targetKey, v, policy, id)
	}
}

func (s *Simulator) simulateSingleAction(
	ctx context.Context,
	act Action,
	hasIncoming bool,
	ac *ActionContext,
	scenario string,
	execState *ExecutionState,
	diags *[]WorkflowSimulateDiagnostic,
) (ok bool, msg string, outputs map[string]any, previews []PreviewItem, intercepted bool) {
	if scenario == "live_dry_run" {
		return s.liveDryRunAction(ctx, act, hasIncoming, ac, execState, diags)
	}
	if pid, aid, isPlugin := ParsePluginActionType(act.Type); isPlugin {
		if okAvail, errMsg := checkPluginActionAvailable(s.pluginActionGateway(), pid, aid); !okAvail {
			if diags != nil {
				nid := act.ID
				*diags = append(*diags, WorkflowSimulateDiagnostic{
					Level:   "error",
					NodeID:  &nid,
					Message: errMsg,
				})
			}
			return false, errMsg, map[string]any{}, []PreviewItem{}, false
		}
		return true, fmt.Sprintf("[模拟] 预计调用插件「%s」动作「%s」（未实际执行插件代码）", pid, aid), map[string]any{}, []PreviewItem{}, true
	}
	ok, msg, outputs = s.offlineSimulateAction(act, hasIncoming, ac, scenario)
	previews = extractPreviewItems(outputs)
	if ok {
		if isWriteSideEffectAction(act.Type) {
			switch act.Type {
			case "SendMessageAction", "SendEventAction", "InvokePluginAction":
				intercepted = true
			default:
				for _, v := range outputs {
					if valueSummaryCount(v) > 0 {
						intercepted = true
						break
					}
				}
			}
		}
	}
	return ok, msg, outputs, previews, intercepted
}

func (s *Simulator) liveDryRunAction(
	ctx context.Context,
	act Action,
	hasIncoming bool,
	ac *ActionContext,
	execState *ExecutionState,
	diags *[]WorkflowSimulateDiagnostic,
) (bool, string, map[string]any, []PreviewItem, bool) {
	data := act.Data
	if pid, aid, isPlugin := ParsePluginActionType(act.Type); isPlugin {
		if okAvail, errMsg := checkPluginActionAvailable(s.pluginActionGateway(), pid, aid); !okAvail {
			if diags != nil {
				nid := act.ID
				*diags = append(*diags, WorkflowSimulateDiagnostic{
					Level:   "error",
					NodeID:  &nid,
					Message: errMsg,
				})
			}
			return false, errMsg, map[string]any{}, []PreviewItem{}, false
		}
		return true, fmt.Sprintf("[演练拦截] 预计调用插件「%s」动作「%s」（已安全拦截，未实际执行插件）", pid, aid), map[string]any{}, []PreviewItem{}, true
	}
	// 写动作 100% 拦截，严禁发起任何真实写入、下载、订阅、整理、通知或插件调用
	if isWriteSideEffectAction(act.Type) {
		switch act.Type {
		case "AddDownloadAction":
			upstream := readUpstreamSlice("torrents", act, ac)
			if len(upstream) == 0 {
				return true, "[演练] 上游无命中资源，本次不会添加任何下载任务", map[string]any{"downloads": []any{}}, []PreviewItem{}, false
			}
			capVal := dataPositiveInt(data, "max_downloads")
			planned := upstream
			capNote := ""
			if capVal > 0 && len(planned) > capVal {
				capNote = fmt.Sprintf("，受单次上限 %d 截断（其余 %d 条跳过）", capVal, len(planned)-capVal)
				planned = planned[:capVal]
			}
			previews := extractPreviewItems(map[string]any{"torrents": planned})
			dlTarget := dataString(data, "downloader")
			if dlTarget == "" {
				dlTarget = "默认下载器"
			}
			return true,
				fmt.Sprintf("[演练拦截] 预计向「%s」推送 %d 个下载任务%s（已安全拦截，未实际提交下载器）", dlTarget, len(planned), capNote),
				map[string]any{"downloads": makeSimSamples("downloads", len(planned))},
				previews,
				true
		case "AddSubscribeAction":
			upstream := readUpstreamSlice("medias", act, ac)
			if len(upstream) == 0 {
				return true, "[演练] 上游无命中媒体，本次不会添加任何订阅", map[string]any{"subscribes": []any{}}, []PreviewItem{}, false
			}
			return true,
				fmt.Sprintf("[演练拦截] 预计新增 %d 个媒体订阅（已安全拦截，未写入订阅库）", len(upstream)),
				map[string]any{"subscribes": makeSimSamples("subscribes", len(upstream))},
				extractPreviewItems(map[string]any{"medias": upstream}),
				true
		case "TransferFileAction":
			src := dataString(data, "source")
			if src == "" {
				src = "downloads"
			}
			field := "downloads"
			if src != "downloads" {
				field = "fileitems"
			}
			upstream := readUpstreamSlice(field, act, ac)
			if len(upstream) == 0 {
				return true, "[演练] 上游无待整理条目，本次不执行文件整理", map[string]any{"fileitems": []any{}}, []PreviewItem{}, false
			}
			return true,
				fmt.Sprintf("[演练拦截] 预计整理归档 %d 个项目（已安全拦截，未移动或硬链接磁盘文件）", len(upstream)),
				map[string]any{"fileitems": makeSimSamples("fileitems", len(upstream))},
				extractPreviewItems(map[string]any{field: upstream}),
				true
		case "ScrapeFileAction":
			upstream := readUpstreamSlice("fileitems", act, ac)
			if len(upstream) == 0 {
				return true, "[演练] 上游无待刮削文件，本次不执行刮削", map[string]any{"fileitems": []any{}}, []PreviewItem{}, false
			}
			return true,
				fmt.Sprintf("[演练拦截] 预计刮削 %d 个媒体文件元数据（已安全拦截，未写入磁盘）", len(upstream)),
				map[string]any{"fileitems": makeSimSamples("fileitems", len(upstream))},
				extractPreviewItems(map[string]any{"fileitems": upstream}),
				true
		case "SendMessageAction":
			return true, "[演练拦截] 预计发送工作流通知消息（已安全拦截，未实际推送）", map[string]any{}, []PreviewItem{}, true
		case "SendEventAction":
			return true, "[演练拦截] 预计广播系统事件（已安全拦截，未实际触发）", map[string]any{}, []PreviewItem{}, true
		case "InvokePluginAction":
			pid := strings.TrimSpace(dataString(data, "plugin_id"))
			aid := strings.TrimSpace(dataString(data, "action_id"))
			if pid == "" || aid == "" {
				return false, "[演练] 未选择要调用的插件或动作", map[string]any{}, []PreviewItem{}, false
			}
			return true, fmt.Sprintf("[演练拦截] 预计调用插件「%s」动作「%s」（已安全拦截，未实际执行插件）", pid, aid), map[string]any{}, []PreviewItem{}, true
		}
	}

	// 只读源与过滤动作在注入了 Deps 时走真实只读逻辑（绝不写库/改基线）
	if s.Deps != nil {
		switch act.Type {
		case "FetchRssAction":
			if s.Deps.RSS != nil {
				rssURL := strings.TrimSpace(dataString(data, "url"))
				if rssURL == "" {
					return false, "[演练] 缺少必填参数：RSS 地址 (url)", map[string]any{}, []PreviewItem{}, false
				}
				items, err := s.Deps.RSS.FetchRSS(ctx, RSSRequest{URL: rssURL, Proxy: dataBool(data, "proxy"), Timeout: 15})
				if err != nil {
					return false, fmt.Sprintf("[演练] RSS 地址请求失败：%v", err), map[string]any{}, []PreviewItem{}, false
				}
				cands := make([]TorrentContext, 0, len(items))
				for _, it := range items {
					if strings.TrimSpace(it.Title) == "" {
						continue
					}
					pub := ""
					if it.PubDate != nil {
						pub = it.PubDate.Format("2006-01-02 15:04:05")
					}
					ti := &domain.TorrentInfo{Title: it.Title, Description: it.Description, Enclosure: it.Enclosure, PageURL: it.Link, Size: it.Size, PubDate: pub}
					var meta *domain.ParsedMedia
					if s.Deps.Recognizer != nil {
						meta, _ = s.Deps.Recognizer.Parse(ctx, ti.Title, ti.Description, nil, false)
					}
					cands = append(cands, TorrentContext{MetaInfo: meta, TorrentInfo: ti})
				}
				note := ""
				if dataBool(data, "only_new") {
					sig := BuildScopeSignature("rss", rssURL)
					var st *IncrementalState
					if execState != nil {
						st = execState.Incremental[act.ID]
					}
					fresh, skipped, inited := ReadonlyCheckIncremental(st, sig, cands)
					cands = fresh
					if inited {
						note = fmt.Sprintf("（已比对追新基线：新资源 %d 条，跳过存量 %d 条）", len(fresh), skipped)
					} else {
						note = fmt.Sprintf("（当前尚未建立追新基线：首次正式运行将记录这 %d 条为存量不下载）", len(fresh))
					}
				}
				if dataBool(data, "match_media") && s.Deps.Media != nil {
					for i := range cands {
						if i >= maxLiveRecognize {
							break
						}
						cands[i].MediaInfo, _ = s.Deps.Media.RecognizeByMeta(ctx, cands[i].MetaInfo)
					}
				}
				out := map[string]any{"torrents": cands}
				return true, fmt.Sprintf("[演练] RSS 获取到 %d 条候选资源%s", len(cands), note), out, extractPreviewItems(out), false
			}
		case "FilterTorrentsAction":
			if s.Deps.TorrentFilter != nil {
				tmpCtx := cloneViaJSON(ac)
				if upstream := readUpstreamSlice("torrents", act, ac); len(upstream) > 0 {
					setContextField(tmpCtx, "torrents", upstream)
				}
				res := (filterTorrentsAction{}).Execute(ctx, ActionRequest{
					Action:  act,
					Context: tmpCtx,
					Deps:    s.Deps,
				})
				return res.Success, "[演练] " + res.Message, res.Outputs, extractPreviewItems(res.Outputs), false
			}
		}
	}

	// 未注入只读网关时优雅回退到离线沙盒推演
	if diags != nil && s.Deps == nil && act.Type != "NoteAction" {
		nid := act.ID
		*diags = append(*diags, WorkflowSimulateDiagnostic{
			Level:   "info",
			NodeID:  &nid,
			Message: "未配置实时只读数据源，该节点已回退为离线静态推演",
		})
	}
	ok, msg, outputs := s.offlineSimulateAction(act, hasIncoming, ac, "normal")
	return ok, msg, outputs, extractPreviewItems(outputs), false
}

func (s *Simulator) offlineSimulateAction(act Action, hasIncoming bool, ac *ActionContext, scenario string) (bool, string, map[string]any) {
	data := act.Data
	switch act.Type {
	case "FetchRssAction":
		if strings.TrimSpace(dataString(data, "url")) == "" {
			return false, "[模拟] 缺少必填参数：RSS 地址 (url)", map[string]any{}
		}
		hint := ""
		if dataBool(data, "only_new") {
			hint = "（增量追新：首次运行仅建档，后续仅放行新资源）"
		}
		if scenario == "empty_source" {
			return true, fmt.Sprintf("[模拟] RSS 源返回 0 条资源（空源数据场景）%s", hint), map[string]any{"torrents": []any{}}
		}
		return true, fmt.Sprintf("[模拟] 成功获取 3 条 RSS 资源样本%s", hint), map[string]any{"torrents": makeSimSamples("torrents", 3)}

	case "FetchTorrentsAction":
		st := dataString(data, "search_type")
		if st == "" {
			st = "keyword"
		}
		hint := ""
		if dataBool(data, "only_new") {
			hint = "（增量追新：首次运行仅建档，后续仅放行新资源）"
		}
		if st == "keyword" {
			name := strings.TrimSpace(dataString(data, "name"))
			if name == "" {
				return false, "[模拟] 按名称搜索时缺少资源名称", map[string]any{}
			}
			if scenario == "empty_source" {
				return true, fmt.Sprintf("[模拟] 按名称「%s」搜索返回 0 条资源（空源数据场景）%s", name, hint), map[string]any{"torrents": []any{}}
			}
			return true, fmt.Sprintf("[模拟] 按名称「%s」模拟搜索到 3 条资源%s", name, hint), map[string]any{"torrents": makeSimSamples("torrents", 3)}
		}
		upstream := readUpstreamSlice("medias", act, ac)
		if scenario == "empty_source" {
			return true, fmt.Sprintf("[模拟] 按媒体列表搜索返回 0 条资源（空源数据场景）%s", hint), map[string]any{"torrents": []any{}}
		}
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待处理数据，本次不产生实际操作", map[string]any{"torrents": []any{}}
		}
		return true, fmt.Sprintf("[模拟] 基于上游 %d 条媒体搜索到 3 条资源%s", len(upstream), hint), map[string]any{"torrents": makeSimSamples("torrents", 3)}

	case "FetchMediasAction":
		if scenario == "empty_source" {
			return true, "[模拟] 获取到 0 条媒体数据（空源数据场景）", map[string]any{"medias": []any{}}
		}
		return true, "[模拟] 成功获取 3 条媒体推荐样本", map[string]any{"medias": makeSimSamples("medias", 3)}

	case "ScanFileAction":
		dir := strings.TrimSpace(dataString(data, "directory"))
		if dir == "" {
			return false, "[模拟] 缺少扫描目录路径 (directory)", map[string]any{}
		}
		if scenario == "empty_source" {
			return true, fmt.Sprintf("[模拟] 扫描目录「%s」发现 0 个媒体文件（空源数据场景）", dir), map[string]any{"fileitems": []any{}}
		}
		return true, fmt.Sprintf("[模拟] 扫描目录「%s」发现 3 个媒体文件", dir), map[string]any{"fileitems": makeSimSamples("fileitems", 3)}

	case "FetchDownloadsAction":
		if scenario == "empty_source" {
			return true, "[模拟] 当前队列无下载任务（空源数据场景）", map[string]any{"downloads": []any{}}
		}
		upstream := readUpstreamSlice("downloads", act, ac)
		if len(upstream) > 0 {
			return true, fmt.Sprintf("[模拟] 已同步 %d 个下载任务状态（全部完成）", len(upstream)), map[string]any{"downloads": makeSimSamples("downloads", len(upstream))}
		}
		if !hasIncoming {
			return true, "[模拟] 获取到 3 个下载任务状态样本", map[string]any{"downloads": makeSimSamples("downloads", 3)}
		}
		return true, "[模拟] 上游无待处理数据，本次不产生实际操作", map[string]any{"downloads": []any{}}

	case "FilterTorrentsAction":
		for _, pair := range [][2]string{{"include", "包含规则"}, {"exclude", "排除规则"}} {
			if pat := strings.TrimSpace(dataString(data, pair[0])); pat != "" {
				if _, err := regexp.Compile(pat); err != nil {
					return false, fmt.Sprintf("[模拟] %s正则表达式非法：%v", pair[1], err), map[string]any{}
				}
			}
		}
		upstream := readUpstreamSlice("torrents", act, ac)
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待过滤资源，过滤结果 0 条", map[string]any{"torrents": []any{}}
		}
		if scenario == "empty_filter" {
			return true, fmt.Sprintf("[模拟] 过滤 %d 条资源后匹配 0 条（过滤为空场景）", len(upstream)), map[string]any{"torrents": []any{}}
		}
		outCount := min(2, len(upstream))
		return true, fmt.Sprintf("[模拟] 过滤 %d 条资源后保留 %d 条", len(upstream), outCount), map[string]any{"torrents": upstream[:outCount]}

	case "FilterMediasAction":
		upstream := readUpstreamSlice("medias", act, ac)
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待过滤媒体，过滤结果 0 条", map[string]any{"medias": []any{}}
		}
		if scenario == "empty_filter" {
			return true, fmt.Sprintf("[模拟] 过滤 %d 条媒体后匹配 0 条（过滤为空场景）", len(upstream)), map[string]any{"medias": []any{}}
		}
		outCount := min(2, len(upstream))
		return true, fmt.Sprintf("[模拟] 过滤 %d 条媒体后保留 %d 条", len(upstream), outCount), map[string]any{"medias": upstream[:outCount]}

	case "AddDownloadAction":
		upstream := readUpstreamSlice("torrents", act, ac)
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待处理数据，本次不产生实际操作", map[string]any{"downloads": []any{}}
		}
		capVal := dataPositiveInt(data, "max_downloads")
		actual := len(upstream)
		capHint := ""
		if capVal > 0 && actual > capVal {
			actual = capVal
			capHint = fmt.Sprintf("（单次上限 %d）", capVal)
		}
		return true, fmt.Sprintf("[模拟] 预计添加 %d 个下载任务%s（未实际提交下载器）", actual, capHint), map[string]any{"downloads": makeSimSamples("downloads", actual)}

	case "AddSubscribeAction":
		upstream := readUpstreamSlice("medias", act, ac)
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待处理数据，本次不产生实际操作", map[string]any{"subscribes": []any{}}
		}
		return true, fmt.Sprintf("[模拟] 预计添加 %d 个媒体订阅（未实际写入数据库）", len(upstream)), map[string]any{"subscribes": makeSimSamples("subscribes", len(upstream))}

	case "TransferFileAction":
		src := dataString(data, "source")
		if src == "" {
			src = "downloads"
		}
		field := "downloads"
		if src != "downloads" {
			field = "fileitems"
		}
		upstream := readUpstreamSlice(field, act, ac)
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待处理数据，本次不产生实际操作", map[string]any{"fileitems": []any{}}
		}
		return true, fmt.Sprintf("[模拟] 预计整理 %d 个媒体文件（未实际移动或硬链接文件）", len(upstream)), map[string]any{"fileitems": makeSimSamples("fileitems", len(upstream))}

	case "ScrapeFileAction":
		upstream := readUpstreamSlice("fileitems", act, ac)
		if len(upstream) == 0 {
			return true, "[模拟] 上游无待处理数据，本次不产生实际操作", map[string]any{"fileitems": []any{}}
		}
		return true, fmt.Sprintf("[模拟] 预计刮削 %d 个媒体文件元数据（未实际写入磁盘）", len(upstream)), map[string]any{"fileitems": makeSimSamples("fileitems", len(upstream))}

	case "SendMessageAction":
		return true, "[模拟] 预计发送工作流执行通知消息（未实际发送）", map[string]any{}

	case "SendEventAction":
		return true, "[模拟] 预计广播工作流执行事件（未实际发送）", map[string]any{}

	case "InvokePluginAction":
		pid := strings.TrimSpace(dataString(data, "plugin_id"))
		aid := strings.TrimSpace(dataString(data, "action_id"))
		if pid == "" || aid == "" {
			return false, "[模拟] 未选择要调用的插件或动作", map[string]any{}
		}
		return true, fmt.Sprintf("[模拟] 预计调用插件「%s」动作「%s」（未实际执行插件代码）", pid, aid), map[string]any{}

	case "NoteAction":
		return true, "[模拟] 备注节点，不参与实际业务处理", map[string]any{}

	default:
		if _, ok := s.Registry.Get(act.Type); ok {
			return true, fmt.Sprintf("[模拟] 动作「%s」已模拟通过", s.displayName(act)), map[string]any{}
		}
		return false, fmt.Sprintf("[模拟] 未知动作类型：%s", act.Type), map[string]any{}
	}
}

func (s *Simulator) buildSummary(
	scenario string,
	overallSuccess, hasCycle bool,
	totalNodes int,
	nodes map[string]SimulatedNodeState,
	execOrder []string,
) string {
	label := validSimulateScenarios[scenario]
	if hasCycle {
		return fmt.Sprintf("【%s】检测到有向环路，无法完成完整拓扑模拟（共 %d 个节点）", label, totalNodes)
	}
	succ, fail, skip := 0, 0, 0
	for _, n := range nodes {
		switch n.State {
		case "success":
			succ++
		case "failed":
			fail++
		case "skipped":
			skip++
		}
	}
	if overallSuccess {
		return fmt.Sprintf("【%s】模拟通过：共 %d 个节点，执行 %d 个（成功 %d / 跳过 %d）", label, totalNodes, len(execOrder), succ, skip)
	}
	return fmt.Sprintf("【%s】模拟发现异常：成功 %d / 失败 %d / 跳过 %d", label, succ, fail, skip)
}

func readUpstreamSlice(field string, act Action, ac *ActionContext) []any {
	paths := parseInputPaths(act, ActionContract{})
	for _, p := range paths {
		if p == field || strings.HasSuffix(p, "."+field) {
			if val, err := resolveActionInput(p, ac); err == nil {
				if sl := toAnySlice(val); len(sl) > 0 {
					return sl
				}
			}
		}
	}
	val, err := resolveActionInput(field, ac)
	if err != nil {
		return nil
	}
	return toAnySlice(val)
}

func makeSimSamples(kind string, count int) []any {
	if count <= 0 {
		return []any{}
	}
	out := make([]any, 0, count)
	for i := 1; i <= count; i++ {
		switch kind {
		case "torrents":
			out = append(out, map[string]any{
				"title": fmt.Sprintf("示例番剧 S01E%02d 1080p WEB-DL AAC", i),
				"site":  "示例站点",
				"size":  int64((1.1 + float64(i)*0.25) * 1024 * 1024 * 1024),
			})
		case "medias":
			out = append(out, map[string]any{
				"title":        fmt.Sprintf("示例影视作品 %d", i),
				"year":         "2026",
				"type":         string(domain.MediaTypeTV),
				"vote_average": 8.5,
			})
		case "downloads":
			out = append(out, map[string]any{
				"download_id": fmt.Sprintf("sim-dl-%d", i),
				"title":       fmt.Sprintf("示例下载任务 %d", i),
				"path":        fmt.Sprintf("/downloads/sample_%02d.mkv", i),
				"completed":   true,
			})
		case "fileitems":
			out = append(out, map[string]any{
				"storage":   "local",
				"path":      fmt.Sprintf("/media/Sample/S01E%02d.mkv", i),
				"name":      fmt.Sprintf("S01E%02d.mkv", i),
				"extension": "mkv",
			})
		case "subscribes":
			out = append(out, map[string]any{
				"id":    i,
				"name":  fmt.Sprintf("示例订阅 %d", i),
				"state": "R",
			})
		}
	}
	return out
}

func extractPreviewItems(outputs map[string]any) []PreviewItem {
	keys := []string{"torrents", "medias", "downloads", "fileitems", "subscribes"}
	for _, k := range keys {
		raw, ok := outputs[k]
		if !ok || raw == nil {
			continue
		}
		list := toAnySlice(raw)
		if len(list) == 0 {
			continue
		}
		limit := min(len(list), maxPreviewItems)
		previews := make([]PreviewItem, 0, limit)
		for _, entry := range list[:limit] {
			switch v := entry.(type) {
			case TorrentContext:
				if v.TorrentInfo != nil {
					parts := []string{}
					if v.TorrentInfo.SiteName != "" {
						parts = append(parts, v.TorrentInfo.SiteName)
					}
					if v.TorrentInfo.PubDate != "" {
						parts = append(parts, v.TorrentInfo.PubDate)
					}
					previews = append(previews, PreviewItem{Title: v.TorrentInfo.Title, Subtitle: strings.Join(parts, " · ")})
				}
			case domain.MediaInfo:
				parts := []string{}
				if v.Year != "" {
					parts = append(parts, v.Year)
				}
				if v.VoteAverage > 0 {
					parts = append(parts, fmt.Sprintf("★ %.1f", v.VoteAverage))
				}
				previews = append(previews, PreviewItem{Title: v.Title, Subtitle: strings.Join(parts, " · ")})
			case map[string]any:
				title := dataString(v, "title")
				if title == "" {
					title = dataString(v, "name")
				}
				if title == "" {
					title = dataString(v, "download_id")
				}
				if title == "" {
					title = dataString(v, "path")
				}
				if title == "" {
					title = "样本条目"
				}
				parts := []string{}
				if st := dataString(v, "site"); st != "" {
					parts = append(parts, st)
				}
				if yr := dataString(v, "year"); yr != "" {
					parts = append(parts, yr)
				}
				previews = append(previews, PreviewItem{Title: title, Subtitle: strings.Join(parts, " · ")})
			default:
				previews = append(previews, PreviewItem{Title: fmt.Sprint(v)})
			}
		}
		return previews
	}
	return []PreviewItem{}
}

func valueSummaryCount(v any) int {
	if v == nil {
		return 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return rv.Len()
	default:
		return 1
	}
}
