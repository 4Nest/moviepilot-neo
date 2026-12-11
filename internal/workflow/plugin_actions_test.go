package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

type stubPluginActionGateway struct {
	specs     []PluginActionSpec
	invoked   int
	lastPid   string
	lastAid   string
	lastParam map[string]any
	result    map[string]any
	err       error
}

func (s *stubPluginActionGateway) ListPluginActions() []PluginActionSpec {
	return append([]PluginActionSpec(nil), s.specs...)
}

func (s *stubPluginActionGateway) InvokePluginAction(_ context.Context, pluginID, actionID string, params map[string]any, _ map[string]any) (map[string]any, error) {
	s.invoked++
	s.lastPid = pluginID
	s.lastAid = actionID
	s.lastParam = params
	for _, sp := range s.specs {
		if sp.PluginID == pluginID && sp.ActionID == actionID {
			if !sp.Enabled || !sp.Running {
				return nil, fmt.Errorf("插件 %s 未启用", pluginID)
			}
			if s.err != nil {
				return nil, s.err
			}
			return s.result, nil
		}
	}
	return nil, fmt.Errorf("插件 %s 未启用", pluginID)
}

func TestPluginWorkflowActionsMergeExecuteAndDisabledGuard(t *testing.T) {
	gw := &stubPluginActionGateway{
		specs: []PluginActionSpec{
			{
				Type:        "plugin.HyruleStarter.scan_subtitles",
				PluginID:    "HyruleStarter",
				ActionID:    "scan_subtitles",
				PluginName:  "海拉鲁字幕工坊",
				Name:        "海拉鲁扫描并匹配字幕",
				Description: "演示工作流插件节点",
				Running:     true,
				Enabled:     true,
			},
			{
				Type:       "plugin.StoppedPlugin.do_work",
				PluginID:   "StoppedPlugin",
				ActionID:   "do_work",
				PluginName: "已停用插件",
				Name:       "已停用动作",
				Running:    false,
				Enabled:    false,
			},
		},
		result: map[string]any{"success": true, "matched": 3},
	}

	reg := NewRegistry()
	deps := &ActionDeps{PluginActions: gw}
	eng := NewEngine(reg, deps)
	sim := NewSimulator(reg, deps)

	// 1. 验证 Registry.ListActions 动态合并了内置节点 + 插件节点
	list := reg.ListActions()
	foundEnabled := false
	foundStopped := false
	for _, a := range list {
		if a.Type == "plugin.HyruleStarter.scan_subtitles" {
			foundEnabled = true
		}
		if a.Type == "plugin.StoppedPlugin.do_work" {
			foundStopped = true
		}
	}
	if !foundEnabled || !foundStopped {
		t.Fatalf("期望 ListActions 合并插件节点，实际 foundEnabled=%v foundStopped=%v", foundEnabled, foundStopped)
	}

	// 2. 已启用插件节点执行成功
	wfOK := &Workflow{
		ID:   101,
		Name: "字幕自动匹配",
		Actions: []Action{
			{
				ID:   "n1",
				Type: "plugin.HyruleStarter.scan_subtitles",
				Name: "扫描字幕",
				Data: map[string]any{"path": "/media/test.mkv", "refresh_emby": true},
			},
		},
	}
	res := eng.Execute(context.Background(), wfOK, true, nil)
	if !res.Success {
		t.Fatalf("已启用插件节点执行失败: %+v", res)
	}
	if gw.invoked != 1 || gw.lastPid != "HyruleStarter" || gw.lastAid != "scan_subtitles" {
		t.Fatalf("插件动作调用参数不匹配: invoked=%d pid=%s aid=%s", gw.invoked, gw.lastPid, gw.lastAid)
	}

	// 3. 已停用插件节点：执行返回明确「插件 StoppedPlugin 未启用」
	wfDisabled := &Workflow{
		ID:   102,
		Name: "已停用插件测试",
		Actions: []Action{
			{ID: "n1", Type: "plugin.StoppedPlugin.do_work", Name: "停用节点"},
		},
	}
	resDisabled := eng.Execute(context.Background(), wfDisabled, true, nil)
	if resDisabled.Success || !strings.Contains(resDisabled.ErrMsg, "插件 StoppedPlugin 未启用") {
		t.Fatalf("期望停用插件返回 '插件 StoppedPlugin 未启用'，实际: %+v", resDisabled)
	}

	// 4. 未安装插件节点：执行返回明确「插件 MissingPlugin 未启用」
	wfMissing := &Workflow{
		ID:   103,
		Name: "未安装插件测试",
		Actions: []Action{
			{ID: "n1", Type: "plugin.MissingPlugin.run", Name: "缺失节点"},
		},
	}
	resMissing := eng.Execute(context.Background(), wfMissing, true, nil)
	if resMissing.Success || !strings.Contains(resMissing.ErrMsg, "插件 MissingPlugin 未启用") {
		t.Fatalf("期望未安装插件返回 '插件 MissingPlugin 未启用'，实际: %+v", resMissing)
	}

	// 5. Simulate 沙盒：已启用节点通过，未启用/未安装节点失败并标红 error 诊断
	simOK := sim.Simulate(context.Background(), WorkflowSimulateRequest{
		Scenario: "normal",
		Actions:  wfOK.Actions,
	})
	if !simOK.Success || simOK.Nodes["n1"].State != "success" {
		t.Fatalf("期望已启用插件节点模拟通过，实际: %+v", simOK)
	}

	simDisabled := sim.Simulate(context.Background(), WorkflowSimulateRequest{
		Scenario: "normal",
		Actions:  wfDisabled.Actions,
	})
	if simDisabled.Success || simDisabled.Nodes["n1"].State != "failed" {
		t.Fatalf("期望已停用插件节点模拟失败，实际: %+v", simDisabled)
	}
	if !strings.Contains(simDisabled.Nodes["n1"].Message, "插件 StoppedPlugin 未启用") {
		t.Fatalf("期望模拟节点错误消息包含 '插件 StoppedPlugin 未启用'，实际: %q", simDisabled.Nodes["n1"].Message)
	}
	hasRedDiag := false
	for _, d := range simDisabled.Diagnostics {
		if d.Level == "error" && d.NodeID != nil && *d.NodeID == "n1" && strings.Contains(d.Message, "插件 StoppedPlugin 未启用") {
			hasRedDiag = true
		}
	}
	if !hasRedDiag {
		t.Fatalf("期望模拟器输出节点 n1 的 error 级标红诊断，实际: %+v", simDisabled.Diagnostics)
	}
}
