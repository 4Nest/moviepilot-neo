package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
)

// TestUnraidAudit_BuildAppWorkflowBootstrapAndQuiet115Skip 验证：
// 1. [P0-#4] BuildApp 启动自动注册数据库中 state='S'/'W' 的定时与事件工作流，忽略 state='P' 暂停工作流；
// 2. [P1-#10] 未启用 115（仅有 local 存储）或无 115 有效凭证时，strm_audit_and_life_event 安静跳过且零 WARN 日志。
func TestUnraidAudit_BuildAppWorkflowBootstrapAndQuiet115Skip(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	envContent := `HOST=127.0.0.1
PORT=13829
SECRET_KEY=unraid_wiring_secret_key_0001
RESOURCE_SECRET_KEY=unraid_wiring_res_key_0001
API_TOKEN=unraid_wiring_api_token_0001
SUPERUSER=admin
SUPERUSER_PASSWORD=WiringAdmin@2026!
`
	if err := os.WriteFile(filepath.Join(tmpDir, "app.env"), []byte(envContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 启动前预置存量数据库：仅 local 存储 + 3 条不同状态工作流
	preDB, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(tmpDir, "user.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := preDB.SetConfig(ctx, "Storages", []map[string]any{
		{"type": "local", "name": "本地", "config": map[string]any{}},
	}); err != nil {
		t.Fatal(err)
	}
	wfActive, err := preDB.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "2026年04月新番",
		TriggerType: "timer",
		Timer:       "*/10 * * * *",
		State:       "S",
		Actions:     []any{map[string]any{"id": "n1", "type": "NoteAction", "name": "备注"}},
		Flows:       []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preDB.Exec(ctx, `UPDATE workflow SET run_count = ? WHERE id = ?`, 1743, wfActive.ID); err != nil {
		t.Fatal(err)
	}
	wfPaused, err := preDB.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "已暂停定时流",
		TriggerType: "timer",
		Timer:       "*/5 * * * *",
		State:       "P",
		Actions:     []any{map[string]any{"id": "n1", "type": "NoteAction", "name": "备注"}},
		Flows:       []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = preDB.Close()

	app, err := BuildApp(ctx, AppOptions{
		ConfigDir:      tmpDir,
		EchoStderr:     false,
		DisablePlugins: true,
	})
	if err != nil {
		t.Fatalf("BuildApp 失败: %v", err)
	}
	defer func() {
		if errs := RunDeterministicShutdown(app.ShutdownStepsFor(nil)); len(errs) > 0 {
			t.Errorf("优雅停机存在错误: %v", errs)
		}
	}()

	// 1. 验证存量 state='S' 定时工作流已在启动期注册至调度器，而 state='P' 未注册
	jobs := app.Scheduler.List()
	foundActive, foundPaused := false, false
	for _, j := range jobs {
		if j.ID == scheduler.WorkflowJobID(wfActive.ID) {
			foundActive = true
		}
		if j.ID == scheduler.WorkflowJobID(wfPaused.ID) {
			foundPaused = true
		}
	}
	if !foundActive {
		t.Fatalf("启动时未自动注册存量活跃定时工作流 %s", scheduler.WorkflowJobID(wfActive.ID))
	}
	if foundPaused {
		t.Fatalf("暂停态工作流 %s 不应注册到调度器", scheduler.WorkflowJobID(wfPaused.ID))
	}

	// 触发执行一次该存量工作流，验证正常跑通并更新 run_count
	wfRes := app.Scheduler.RunNow(ctx, scheduler.WorkflowJobID(wfActive.ID))
	if wfRes.Status != "success" {
		t.Fatalf("启动注册的定时工作流执行失败: %+v", wfRes)
	}
	reloadedWF, _ := app.DB.GetWorkflowByID(ctx, wfActive.ID)
	if reloadedWF == nil || reloadedWF.RunCount != 1744 {
		t.Fatalf("存量工作流执行后 run_count 应更新为 1744，实际=%+v", reloadedWF)
	}

	// 2. 验证仅有 local 存储且无 115 凭证时，执行 strm_audit_and_life_event 安静跳过且零 WARN 日志
	auditRes := app.Scheduler.RunNow(ctx, scheduler.JobStrmAuditAndLifeSync)
	if auditRes.Status != "success" {
		t.Fatalf("无 115 凭证时 strm_audit_and_life_event 应安静跳过返回 success，实际=%+v", auditRes)
	}
	// 再测配置了 u115 存储但未登录（无任何凭证）场景
	if err := app.DB.SetConfig(ctx, "Storages", []map[string]any{
		{"type": "local", "name": "本地", "config": map[string]any{}},
		{"type": "u115", "name": "115网盘", "config": map[string]any{}},
	}); err != nil {
		t.Fatal(err)
	}
	auditRes2 := app.Scheduler.RunNow(ctx, scheduler.JobStrmAuditAndLifeSync)
	if auditRes2.Status != "success" {
		t.Fatalf("u115 未登录时 strm_audit_and_life_event 应安静跳过返回 success，实际=%+v", auditRes2)
	}

	logRes, err := app.Logs.Query(domain.LogQueryParams{
		Scope: domain.ScopeCloud115,
		Limit: 100,
	})
	if err != nil {
		t.Fatalf("查询 cloud115 日志失败: %v", err)
	}
	for _, rec := range logRes.Items {
		if strings.EqualFold(rec.Level, "WARN") || strings.EqualFold(rec.Level, "ERROR") ||
			strings.Contains(rec.Message, "目录树巡检失败") || strings.Contains(rec.Message, "cloud115: 未登录") {
			t.Fatalf("无 115 凭证巡检不应向 cloud115 写入 WARN/ERROR 报错日志，实际发现: %+v", rec)
		}
	}
}
