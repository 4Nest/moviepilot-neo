package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
	"github.com/4Nest/moviepilot-neo-go/internal/workflow"
)

func newUnraidAuditAPIServer(t *testing.T, wfActionCounter *atomic.Int32) (*api.Server, *db.DB, *scheduler.Scheduler, *eventbus.Bus, *workflow.Engine, func()) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3801,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "unraid_audit_core_secret_001",
		ResourceSecretKey:                "unraid_audit_core_res_001",
		APIToken:                         "unraid_audit_api_token_001",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: boot.DBSQLitePath,
		WALEnable:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{
		LogDir:       boot.LogDir,
		DefaultLevel: "INFO",
	})
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.New(64)
	lru := cache.NewShardedLRU(256, 4)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	wfReg := workflow.NewRegistry()
	if wfActionCounter != nil {
		wfReg.Register(auditTestAction{
			typ: "AuditCounterAction",
			fn: func(_ context.Context, req workflow.ActionRequest) workflow.ActionResult {
				wfActionCounter.Add(1)
				return workflow.ActionResult{
					Success: true,
					Done:    true,
					Context: req.Context,
					Outputs: map[string]any{
						"site_cookie": "SHOULD_BE_SANITIZED_RUNTIME_COOKIE",
						"ok":          true,
					},
				}
			},
		})
	}
	wfEngine := workflow.NewEngine(wfReg, &workflow.ActionDeps{
		ConfigStore:    database,
		EventPublisher: bus,
		Logger:         logMgr.Logger(domain.ScopeWorkflow),
		Superuser:      boot.Superuser,
	})
	sched := scheduler.New(scheduler.Options{
		HistoryStore:   api.NewDBSchedulerHistoryStore(database),
		KeepPerJob:     scheduler.DefaultHistoryKeepPerJob,
		EventPublisher: bus,
		Logger:         logMgr.Logger,
	})

	srv := api.NewServer(api.Dependencies{
		Config:         cfgMgr,
		DB:             database,
		Logs:           logMgr,
		Cache:          lru,
		Bus:            bus,
		Auth:           authSvc,
		WorkflowEngine: wfEngine,
		Scheduler:      sched,
	})

	cleanup := func() {
		_ = sched.Stop(context.Background())
		bus.Close()
		_ = logMgr.Close(context.Background())
		_ = database.Close()
	}
	return srv, database, sched, bus, wfEngine, cleanup
}

type auditTestAction struct {
	typ string
	fn  func(context.Context, workflow.ActionRequest) workflow.ActionResult
}

func (a auditTestAction) Type() string                { return a.typ }
func (a auditTestAction) Name() string                { return a.typ }
func (a auditTestAction) Description() string         { return "audit test action" }
func (a auditTestAction) Contract() workflow.ActionContract { return workflow.ActionContract{} }
func (a auditTestAction) DefaultData() map[string]any { return map[string]any{} }
func (a auditTestAction) Execute(ctx context.Context, req workflow.ActionRequest) workflow.ActionResult {
	return a.fn(ctx, req)
}

func loginAdminJWT(t *testing.T, baseURL string) string {
	t.Helper()
	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "Admin@2026!")
	resp, err := http.PostForm(baseURL+"/api/v1/login/access-token", form)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("登录失败: resp=%v err=%v", resp, err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body.AccessToken == "" {
		t.Fatalf("access_token 为空")
	}
	return body.AccessToken
}

func doAdminJSONReq(t *testing.T, baseURL, token, method, path string, payload any) (*http.Response, []byte) {
	t.Helper()
	var bodyReader *bytes.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		bodyReader = bytes.NewReader(b)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, baseURL+path, bodyReader)
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败: %v", method, path, err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	return resp, buf.Bytes()
}

// TestUnraidAudit_PluginConfigLegacyFallback 验证 P0-#2：
// GetPluginConfig 在 PluginConfig:<ID> 缺失或为空时，自动回退读取 Python 存量 plugin.<ID>（如 SeedCleaner / EmbyUserManager），并保留旧键。
func TestUnraidAudit_PluginConfigLegacyFallback(t *testing.T) {
	ctx := context.Background()
	_, database, _, _, _, cleanup := newUnraidAuditAPIServer(t, nil)
	defer cleanup()

	// 1. 写入 Python 存量格式 plugin.SeedCleaner（含 3 条保种删种规则）与 plugin.EmbyUserManager
	if err := database.SetConfig(ctx, "plugin.SeedCleaner", map[string]any{
		"enabled": true,
		"cron":    "0 */2 * * *",
		"rules": []map[string]any{
			{"name": "满7天", "enabled": true},
			{"name": "BT", "enabled": true},
			{"name": "删种", "enabled": true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfig(ctx, "plugin.EmbyUserManager", map[string]any{
		"enabled":                    true,
		"subscribe_approval_enabled": true,
		"allow_mode":                 "whitelist",
	}); err != nil {
		t.Fatal(err)
	}
	// 同时测试 PluginConfig:X 显式存在空 map 时也会回退
	if err := database.SetConfig(ctx, "PluginConfig:EmbyUserManager", map[string]any{}); err != nil {
		t.Fatal(err)
	}

	caps := api.NewFullPluginCapabilities(api.PluginCapabilitiesDeps{DB: database})
	scCfg, err := caps.Config.GetPluginConfig(ctx, "SeedCleaner")
	if err != nil {
		t.Fatalf("GetPluginConfig(SeedCleaner) 失败: %v", err)
	}
	if enabled, _ := scCfg["enabled"].(bool); !enabled {
		t.Fatalf("SeedCleaner enabled 应为 true，实际=%+v", scCfg)
	}
	rules, _ := scCfg["rules"].([]any)
	if len(rules) != 3 {
		t.Fatalf("SeedCleaner 应恢复 3 条规则，实际=%+v", scCfg)
	}

	embyCfg, err := caps.Config.GetPluginConfig(ctx, "EmbyUserManager")
	if err != nil {
		t.Fatalf("GetPluginConfig(EmbyUserManager) 失败: %v", err)
	}
	if ap, _ := embyCfg["subscribe_approval_enabled"].(bool); !ap {
		t.Fatalf("EmbyUserManager subscribe_approval_enabled 应为 true，实际=%+v", embyCfg)
	}

	// 2. 验证旧键未被破坏
	rawLegacy, okLegacy, err := database.GetConfig(ctx, "plugin.SeedCleaner")
	if err != nil || !okLegacy || rawLegacy == nil {
		t.Fatalf("旧键 plugin.SeedCleaner 应完整保留不被破坏: ok=%v err=%v", okLegacy, err)
	}

	// 3. 验证写入新键 PluginConfig:<ID> 后优先返回新配置
	if err := caps.Config.SavePluginConfig(ctx, "SeedCleaner", map[string]any{
		"enabled": false,
		"rules":   []any{},
	}); err != nil {
		t.Fatal(err)
	}
	updatedSC, err := caps.Config.GetPluginConfig(ctx, "SeedCleaner")
	if err != nil {
		t.Fatal(err)
	}
	if enabled, _ := updatedSC["enabled"].(bool); enabled {
		t.Fatalf("保存新配置后应优先返回新键配置 enabled=false，实际=%+v", updatedSC)
	}
}

// TestUnraidAudit_WorkflowSchedulerAndEventLifecycle 验证 P0-#4：
// 1. 启动加载 state='S'/'W' 的 timer 工作流至调度器，忽略 state='P'；
// 2. 启动挂载 event 工作流到 EventBus，防重复订阅且校对 event_conditions；
// 3. POST/PUT/start/pause/delete/reset 接口全生命周期联动热更新。
func TestUnraidAudit_WorkflowSchedulerAndEventLifecycle(t *testing.T) {
	ctx := context.Background()
	var counter atomic.Int32
	srv, database, sched, bus, wfEngine, cleanup := newUnraidAuditAPIServer(t, &counter)
	defer cleanup()

	// 预置 DB 工作流：#1 timer(S) / #2 timer(P) / #3 event(S)
	wfTimerS, err := database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "存量已运行定时番剧",
		TriggerType: "timer",
		Timer:       "*/10 * * * *",
		State:       "S",
		Actions:     []any{map[string]any{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		Flows:       []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(ctx, `UPDATE workflow SET run_count = ? WHERE id = ?`, 1743, wfTimerS.ID); err != nil {
		t.Fatal(err)
	}
	wfTimerP, err := database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "暂停定时流",
		TriggerType: "timer",
		Timer:       "*/5 * * * *",
		State:       "P",
		Actions:     []any{map[string]any{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		Flows:       []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	wfEventS, err := database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:            "入库事件流",
		TriggerType:     "event",
		EventType:       string(domain.EventTransferComplete),
		EventConditions: map[string]any{"title": "信号"},
		State:           "S",
		Actions:         []any{map[string]any{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		Flows:           []any{},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 重复调用两次 BootstrapWorkflowTriggers，验证防重复订阅
	unsub1 := api.BootstrapWorkflowTriggers(ctx, database, sched, wfEngine, bus, nil)
	defer unsub1()
	unsub2 := api.BootstrapWorkflowTriggers(ctx, database, sched, wfEngine, bus, nil)
	defer unsub2()

	if err := sched.Start(); err != nil {
		t.Fatal(err)
	}

	jobs := sched.List()
	jobMap := make(map[string]scheduler.JobInfo, len(jobs))
	for _, j := range jobs {
		jobMap[j.ID] = j
	}
	if _, ok := jobMap[scheduler.WorkflowJobID(wfTimerS.ID)]; !ok {
		t.Fatalf("存量 state='S' 定时工作流必须注册进调度器，当前 jobs=%+v", jobs)
	}
	if _, ok := jobMap[scheduler.WorkflowJobID(wfTimerP.ID)]; ok {
		t.Fatalf("暂停 state='P' 工作流严禁注册进调度器")
	}

	// 手动触发一次已注册的 timer 工作流，验证执行并递增 run_count
	runRes := sched.RunNow(ctx, scheduler.WorkflowJobID(wfTimerS.ID))
	if runRes.Status != "success" {
		t.Fatalf("调度器执行工作流失败: %+v", runRes)
	}
	afterTimerS, _ := database.GetWorkflowByID(ctx, wfTimerS.ID)
	if afterTimerS == nil || afterTimerS.RunCount != 1744 {
		t.Fatalf("工作流执行后 run_count 应递增为 1744，实际=%+v", afterTimerS)
	}

	// 测试 EventBus：先发不匹配条件的事件 -> 不触发；再发匹配条件事件 -> 仅触发 1 次（防重复订阅）
	beforeEvCalls := counter.Load()
	bus.Publish(ctx, domain.EventTransferComplete, map[string]any{"title": "无关电影"})
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	_ = bus.WaitIdle(waitCtx)
	cancel()
	if counter.Load() != beforeEvCalls {
		t.Fatalf("不满足 event_conditions 时不应触发工作流")
	}

	bus.Publish(ctx, domain.EventTransferComplete, map[string]any{"title": "信号"})
	waitCtx2, cancel2 := context.WithTimeout(ctx, 2*time.Second)
	_ = bus.WaitIdle(waitCtx2)
	cancel2()
	if counter.Load() != beforeEvCalls+1 {
		t.Fatalf("重复 Bootstrap 下事件应只触发 1 次，实际 delta=%d", counter.Load()-beforeEvCalls)
	}

	// HTTP CRUD / pause / start / delete 热联动验证
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginAdminJWT(t, ts.URL)

	// 1. 暂停事件工作流 -> 发事件不再触发
	resp, _ := doAdminJSONReq(t, ts.URL, tok, http.MethodPost, "/api/v1/workflow/3/pause", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause 返回 %d", resp.StatusCode)
	}
	bus.Publish(ctx, domain.EventTransferComplete, map[string]any{"title": "信号"})
	waitCtx3, cancel3 := context.WithTimeout(ctx, 2*time.Second)
	_ = bus.WaitIdle(waitCtx3)
	cancel3()
	if counter.Load() != beforeEvCalls+1 {
		t.Fatalf("暂停态事件工作流不应触发")
	}
	_ = wfEventS

	// 2. 创建新的 timer 工作流 -> 立即注册进调度器
	resp, rawCreate := doAdminJSONReq(t, ts.URL, tok, http.MethodPost, "/api/v1/workflow/", map[string]any{
		"name":         "热创建定时流",
		"trigger_type": "timer",
		"timer":        "*/15 * * * *",
		"state":        "W",
		"actions":      []map[string]any{{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		"flows":        []any{},
	})
	var createOut struct {
		Success bool `json:"success"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rawCreate, &createOut)
	if resp.StatusCode != http.StatusOK || !createOut.Success || createOut.Data.ID <= 0 {
		t.Fatalf("创建工作流失败: status=%d body=%s", resp.StatusCode, string(rawCreate))
	}
	createdJobID := scheduler.WorkflowJobID(createOut.Data.ID)
	hasJob := func(jobID string) (scheduler.JobInfo, bool) {
		for _, j := range sched.List() {
			if j.ID == jobID {
				return j, true
			}
		}
		return scheduler.JobInfo{}, false
	}
	if _, ok := hasJob(createdJobID); !ok {
		t.Fatalf("创建定时工作流后调度器未热注册 %s", createdJobID)
	}

	// 3. 修改 Cron 表达式 -> 调度器热更新
	_, _ = doAdminJSONReq(t, ts.URL, tok, http.MethodPut, "/api/v1/workflow/"+strings.TrimPrefix(createdJobID, "workflow-"), map[string]any{
		"name":         "热创建定时流v2",
		"trigger_type": "timer",
		"timer":        "30 4 * * *",
		"actions":      []map[string]any{{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		"flows":        []any{},
	})
	if info, ok := hasJob(createdJobID); !ok || !strings.Contains(info.Trigger, "30 4 * * *") {
		t.Fatalf("更新工作流 timer 后调度器未热更新: ok=%v info=%+v", ok, info)
	}

	// 4. Pause -> 移除；Start -> 重新挂载；Delete -> 移除
	_, _ = doAdminJSONReq(t, ts.URL, tok, http.MethodPost, "/api/v1/workflow/"+strings.TrimPrefix(createdJobID, "workflow-")+"/pause", nil)
	if _, ok := hasJob(createdJobID); ok {
		t.Fatalf("暂停工作流后应从调度器移除 %s", createdJobID)
	}
	_, _ = doAdminJSONReq(t, ts.URL, tok, http.MethodPost, "/api/v1/workflow/"+strings.TrimPrefix(createdJobID, "workflow-")+"/start", nil)
	if _, ok := hasJob(createdJobID); !ok {
		t.Fatalf("重新启用工作流后应热恢复调度器 %s", createdJobID)
	}
	_, _ = doAdminJSONReq(t, ts.URL, tok, http.MethodDelete, "/api/v1/workflow/"+strings.TrimPrefix(createdJobID, "workflow-"), nil)
	if _, ok := hasJob(createdJobID); ok {
		t.Fatalf("删除工作流后应从调度器移除 %s", createdJobID)
	}
}

// TestUnraidAudit_WorkflowTrimAndCookieSanitization 验证 P1-#6：
// 1. GET /api/v1/workflow 列表接口裁剪巨型 execution_state（不吐 25MB+ 载荷）并绝不泄露明文 Cookie；
// 2. GET /api/v1/workflow/{id} 与 POST /api/v1/workflow/{id}/run 对 outputs.*.site_cookie/cookie/apikey/token/password 递归脱敏。
func TestUnraidAudit_WorkflowTrimAndCookieSanitization(t *testing.T) {
	ctx := context.Background()
	var counter atomic.Int32
	srv, database, _, _, _, cleanup := newUnraidAuditAPIServer(t, &counter)
	defer cleanup()

	hugeBlob := strings.Repeat("A", 128*1024)
	row, err := database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "含明文Cookie存量流",
		TriggerType: "timer",
		Timer:       "*/10 * * * *",
		State:       "S",
		Actions:     []any{map[string]any{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		Flows:       []any{},
		Context: map[string]any{
			"torrents": []any{
				map[string]any{"torrent_info": map[string]any{"site_cookie": "c_secure_uid=SECRET_CTX_COOKIE"}},
			},
			"user_note": "ok",
		},
		ExecutionState: map[string]any{
			"version": 1,
			"blob":    hugeBlob,
			"outputs": map[string]any{
				"n1": map[string]any{
					"api_key":  "SECRET_APIKEY_XYZ",
					"password": "SECRET_PASSWORD_123",
					"token":    "SECRET_TOKEN_999",
					"torrents": []any{
						map[string]any{
							"torrent_info": map[string]any{
								"title":       "Movie.2026",
								"site_cookie": "c_secure_uid=100; pass=SECRET_AUDIENCES_COOKIE; cf_clearance=CF_SECRET",
								"enclosure":   "https://audiences.me/download.php?id=99&passkey=PASSKEY_SECRET_888",
							},
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginAdminJWT(t, ts.URL)

	// 1. 列表接口必须裁剪 execution_state 且绝不泄露敏感凭据
	listResp, listRaw := doAdminJSONReq(t, ts.URL, tok, http.MethodGet, "/api/v1/workflow", nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/workflow 失败: %d", listResp.StatusCode)
	}
	listBody := string(listRaw)
	for _, secret := range []string{"SECRET_AUDIENCES_COOKIE", "CF_SECRET", "SECRET_APIKEY_XYZ", "SECRET_PASSWORD_123", "SECRET_TOKEN_999", "SECRET_CTX_COOKIE", "PASSKEY_SECRET_888", hugeBlob} {
		if strings.Contains(listBody, secret) {
			t.Fatalf("列表接口严禁包含巨型状态或明文凭据 %q", secret)
		}
	}
	var listItems []db.WorkflowRow
	if err := json.Unmarshal(listRaw, &listItems); err != nil || len(listItems) != 1 {
		t.Fatalf("解析列表响应失败: len=%d err=%v", len(listItems), err)
	}
	if len(listItems[0].ExecutionState) != 0 {
		t.Fatalf("列表接口 execution_state 必须置空裁剪，实际=%+v", listItems[0].ExecutionState)
	}

	// 2. 详情接口返回 execution_state 时必须完成递归脱敏
	detailResp, detailRaw := doAdminJSONReq(t, ts.URL, tok, http.MethodGet, "/api/v1/workflow/1", nil)
	if detailResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/workflow/1 失败: %d", detailResp.StatusCode)
	}
	detailBody := string(detailRaw)
	for _, secret := range []string{"SECRET_AUDIENCES_COOKIE", "CF_SECRET", "SECRET_APIKEY_XYZ", "SECRET_PASSWORD_123", "SECRET_TOKEN_999", "SECRET_CTX_COOKIE", "PASSKEY_SECRET_888"} {
		if strings.Contains(detailBody, secret) {
			t.Fatalf("工作流详情接口严禁泄露明文凭据 %q: %s", secret, detailBody)
		}
	}
	if !strings.Contains(detailBody, "******") {
		t.Fatalf("脱敏后详情应包含掩码 ******")
	}

	// 3. 运行接口返回的 outputs.site_cookie 与落盘均不可含明文敏感值
	runResp, runRaw := doAdminJSONReq(t, ts.URL, tok, http.MethodPost, "/api/v1/workflow/1/run", nil)
	if runResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/workflow/1/run 失败: %d", runResp.StatusCode)
	}
	if strings.Contains(string(runRaw), "SHOULD_BE_SANITIZED_RUNTIME_COOKIE") {
		t.Fatalf("工作流运行返回体严禁包含明文 site_cookie: %s", string(runRaw))
	}
	afterRun, _ := database.GetWorkflowByID(ctx, row.ID)
	afterBytes, _ := json.Marshal(afterRun.ExecutionState)
	if strings.Contains(string(afterBytes), "SHOULD_BE_SANITIZED_RUNTIME_COOKIE") {
		t.Fatalf("工作流持久化落盘严禁包含明文 site_cookie: %s", string(afterBytes))
	}
	if afterRun.RunCount != 1 {
		t.Fatalf("运行后 run_count 应持久化更新为 1，实际=%d", afterRun.RunCount)
	}
}

func TestWorkflowAsyncRunAndPartialPutProtection(t *testing.T) {
	ctx := context.Background()
	var counter atomic.Int32
	srv, database, _, _, _, cleanup := newUnraidAuditAPIServer(t, &counter)
	defer cleanup()

	row, err := database.CreateWorkflow(ctx, &db.WorkflowRow{
		Name:        "异步与部分保存保护",
		TriggerType: "manual",
		State:       "W",
		Actions:     []any{map[string]any{"id": "n1", "type": "AuditCounterAction", "name": "计数"}},
		Flows:       []any{},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginAdminJWT(t, ts.URL)

	// 1. 部分 PUT（仅更新 description，未传 actions/flows）不应清空存量 actions
	putResp, _ := doAdminJSONReq(t, ts.URL, tok, http.MethodPut, "/api/v1/workflow/1", map[string]any{
		"description": "保留画布仅改描述",
	})
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("部分 PUT 失败: %d", putResp.StatusCode)
	}
	afterPut, _ := database.GetWorkflowByID(ctx, row.ID)
	if len(afterPut.Actions) != 1 || afterPut.Name != "异步与部分保存保护" || afterPut.Description != "保留画布仅改描述" {
		t.Fatalf("部分 PUT 不应清空 actions/name，实际=%+v", afterPut)
	}

	// 2. async=true 立即返回，且后台异步完成 RunCount=1
	runResp, rawAsync := doAdminJSONReq(t, ts.URL, tok, http.MethodPost, "/api/v1/workflow/1/run?async=true", nil)
	if runResp.StatusCode != http.StatusOK || !strings.Contains(string(rawAsync), `"success":true`) {
		t.Fatalf("async run 返回异常: status=%d body=%s", runResp.StatusCode, string(rawAsync))
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := database.GetWorkflowByID(ctx, row.ID)
		if cur != nil && cur.RunCount == 1 && cur.State == "S" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	finalRow, _ := database.GetWorkflowByID(ctx, row.ID)
	t.Fatalf("async 工作流超时未完成落库: %+v", finalRow)
}
