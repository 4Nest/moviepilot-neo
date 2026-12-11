package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestWorkflowEngineStructuredLogging(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	reg := NewRegistry()
	deps := &ActionDeps{Logger: logMgr.Logger(domain.ScopeWorkflow)}
	eng := NewEngine(reg, deps)

	ctx := logging.WithTraceID(context.Background(), "trace-wf-001")
	// 1. 正常执行成功工作流（未知节点前先测正常空流 / 延迟节点，再用未知节点测节点失败）
	wfOK := &Workflow{
		ID:   11,
		Name: "追新自动化",
		Actions: []Action{
			{ID: "n1", Type: "NoteAction", Name: "备注节点", Data: map[string]any{"content": "ok"}},
		},
	}
	resOK := eng.Execute(ctx, wfOK, true, nil)
	if !resOK.Success {
		t.Fatalf("工作流应成功: %+v", resOK)
	}

	// 2. 节点失败工作流
	wfFail := &Workflow{
		ID:   12,
		Name: "异常工作流",
		Actions: []Action{
			{ID: "bad1", Type: "NonExistentAction", Name: "坏节点"},
		},
	}
	resFail := eng.Execute(ctx, wfFail, true, nil)
	if resFail.Success {
		t.Fatal("未知动作节点的工作流应失败")
	}

	res, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeWorkflow, Limit: 20})
	var hasOKSummary, hasNodeWarn, hasFailErr bool
	for _, rec := range res.Items {
		if rec.TraceID != "trace-wf-001" {
			t.Fatalf("工作流日志未透传 trace_id: %q", rec.TraceID)
		}
		if rec.Level == "INFO" && strings.Contains(rec.Message, "工作流[追新自动化]执行完成") {
			hasOKSummary = true
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "工作流[异常工作流]节点[坏节点]执行失败") {
			hasNodeWarn = true
		}
		if rec.Level == "ERROR" && strings.Contains(rec.Message, "工作流[异常工作流]执行失败") {
			hasFailErr = true
		}
	}
	if !hasOKSummary || !hasNodeWarn || !hasFailErr {
		t.Fatalf("workflow 日志覆盖不足: ok=%v nodeWarn=%v failErr=%v items=%+v", hasOKSummary, hasNodeWarn, hasFailErr, res.Items)
	}
}
