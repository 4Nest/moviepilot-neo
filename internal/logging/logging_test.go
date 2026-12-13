package logging_test

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestNeoLogV2CoreCapabilities(t *testing.T) {
	tmpDir := t.TempDir()
	mgr, err := logging.NewManager(logging.Config{
		LogDir:          tmpDir,
		DefaultLevel:    "INFO",
		RingCapacity:    200,
		RotateMaxBytes:  1500, // 极小阈值触发真实 zstd 轮转归档
		MaxTotalBytes:   1024 * 1024,
		BurstWindow:     250 * time.Millisecond,
		BurstThreshold:  3,
		DefaultDebugTTL: 120 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(context.Background())

	// 1. 验证 13 核心板块数量与高频降噪规则（metadata / mediaproxy 仅 WARN/ERROR 进 all）
	statuses := mgr.ScopesStatus()
	if len(statuses) != 13 {
		t.Fatalf("核心板块必须精确为 13 个，实际=%d", len(statuses))
	}

	mpLog := mgr.Logger(domain.ScopeMediaProxy)
	metaLog := mgr.Logger(domain.ScopeMetadata)
	subLog := mgr.Logger(domain.ScopeSubscribe)

	ctx := logging.WithTraceID(context.Background(), "trace-abc-001")
	ctx = logging.WithSpanStart(ctx, time.Now().Add(-25*time.Millisecond))

	mpLog.InfoContext(ctx, "302 cache hit", "pick_code", "pk999")
	metaLog.InfoContext(ctx, "tmdb cache hit", "site", "tmdb")
	mpLog.WarnContext(ctx, "115 downurl slow", "pick_code", "pk999")
	subLog.InfoContext(ctx, "订阅命中新种", "sub_id", 7, "site", "mteam")

	allRes, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeAll, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range allRes.Items {
		if (rec.Scope == domain.ScopeMediaProxy || rec.Scope == domain.ScopeMetadata) && rec.Level == "INFO" {
			t.Fatalf("高频板块 %s 的 INFO 日志不应进入 all 板块: %+v", rec.Scope, rec)
		}
	}
	// 验证 trace_id 跨板块聚合与 span_ms 穿透
	traceItems := mgr.QueryByTraceID("trace-abc-001", 50)
	if len(traceItems) != 4 {
		t.Fatalf("trace_id 跨板块聚合期望 4 条，实际=%d", len(traceItems))
	}
	if traceItems[0].SpanMs < 15 {
		t.Fatalf("span_ms 穿透异常: %d", traceItems[0].SpanMs)
	}

	// 2. 验证免重启单板块动态调级 + TTL 自动回落
	c115Log := mgr.Logger(domain.ScopeCloud115)
	c115Log.Debug("should be dropped before debug override")
	if _, err := mgr.SetScopeLevel(domain.ScopeCloud115, "DEBUG", 80*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	c115Log.Debug("visible during debug ttl")
	resDbg, _ := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeCloud115, Level: "DEBUG", Limit: 20})
	foundVisible := false
	for _, r := range resDbg.Items {
		if strings.Contains(r.Message, "visible during debug ttl") {
			foundVisible = true
		}
		if strings.Contains(r.Message, "should be dropped") {
			t.Fatalf("未开启 DEBUG 前的日志不应落盘")
		}
	}
	if !foundVisible {
		t.Fatalf("动态开启 DEBUG 后应可见 DEBUG 日志")
	}
	time.Sleep(110 * time.Millisecond)
	effLvl, _ := mgr.EffectiveLevel(domain.ScopeCloud115)
	if effLvl.String() != "INFO" {
		t.Fatalf("TTL 到期后应自动回落为 INFO，实际=%s", effLvl.String())
	}

	// 3. 验证深度脱敏（严禁 Cookie / Bearer / 115 sign / 代理密码 / mpm_ 泄漏）
	sysLog := mgr.Logger(domain.ScopeSystem)
	sysLog.Info("fetch failed Authorization: Bearer secret_jwt_token_999999 url=https://cdn.115.com/v.mkv?sign=abc12345&k=xyz999 proxy=http://u:superpass@1.2.3.4:8080 mpm_secretkey123456",
		"cookie", "UID=12345; SEID=abcdef987654",
		"passkey", "my_private_passkey_001",
	)
	sysRes, _ := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeSystem, Limit: 10})
	if len(sysRes.Items) == 0 {
		t.Fatalf("系统日志未写入")
	}
	joined := sysRes.Items[0].Message
	for _, leaked := range []string{"secret_jwt_token_999999", "abc12345", "xyz999", "superpass", "mpm_secretkey123456"} {
		if strings.Contains(joined, leaked) {
			t.Fatalf("日志出口存在敏感明文泄漏 %q: %s", leaked, joined)
		}
	}
	if sysRes.Items[0].Fields["cookie"] != "***REDACTED***" || sysRes.Items[0].Fields["passkey"] != "***REDACTED***" {
		t.Fatalf("结构化敏感字段未脱敏: %+v", sysRes.Items[0].Fields)
	}

	// 4. 验证突发重复折叠（Burst Guard）
	for i := 0; i < 8; i++ {
		subLog.Warn("site timeout repeated")
	}
	time.Sleep(320 * time.Millisecond)
	subRes, _ := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeSubscribe, Limit: 50})
	foundFolded := false
	for _, r := range subRes.Items {
		if r.Message == "site timeout repeated" && r.SuppressedCount >= 5 {
			foundFolded = true
		}
	}
	if !foundFolded {
		t.Fatalf("突发重复日志未被折叠汇总: %+v", subRes.Items)
	}

	// 5. 验证 zstd 异步归档轮转 + 诊断包 zip 导出
	for i := 0; i < 20; i++ {
		subLog.Info("rotation padding event payload for testing zstd archive generation", "idx", i)
	}
	hasZst := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(filepath.Join(tmpDir, "scopes"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".jsonl.zst") {
				hasZst = true
				break
			}
		}
		if hasZst {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !hasZst {
		t.Fatalf("超过 RotateMaxBytes 后应异步生成 .jsonl.zst 归档文件")
	}

	var zipBuf bytes.Buffer
	if err := mgr.WriteDiagnosticZip(&zipBuf, domain.ScopeSubscribe); err != nil {
		t.Fatalf("导出诊断包 zip 失败: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBuf.Bytes()), int64(zipBuf.Len()))
	if err != nil || len(zr.File) < 2 {
		t.Fatalf("诊断包内容不完整: files=%d err=%v", len(zr.File), err)
	}

	// 6. 验证含单点号的合法插件 ID 放行且 ".." 路径穿越被拒绝
	if sc, err := logging.NormalizeScope("plugin:com.example.sync"); err != nil || sc != "plugin:com.example.sync" {
		t.Fatalf("含单点号的合法插件 ID 应放行: sc=%q err=%v", sc, err)
	}
	if _, err := logging.NormalizeScope("plugin:../escape"); err == nil {
		t.Fatalf("含 .. 路径穿越的插件 ID 必须拒绝")
	}

	// 7. 验证 DiskUsage 与 ScopesStatus 真实统计磁盘字节占用（含 .jsonl 与 .jsonl.zst）
	totalBytes, quotaMB, perScope := mgr.DiskUsage()
	if totalBytes <= 0 || quotaMB <= 0 || perScope[domain.ScopeSubscribe] <= 0 {
		t.Fatalf("DiskUsage 应统计真实日志体积: total=%d quotaMB=%d sub=%d", totalBytes, quotaMB, perScope[domain.ScopeSubscribe])
	}
	var subScopeSize int64
	for _, st := range mgr.ScopesStatus() {
		if st.Scope == domain.ScopeSubscribe {
			subScopeSize = st.FileSize
		}
	}
	if subScopeSize <= 0 {
		t.Fatalf("ScopesStatus 应回填板块真实 FileSize，实际=%d", subScopeSize)
	}
}

func TestNeoLogDebugIsolationAndSpanFallback(t *testing.T) {
	mgr, err := logging.NewManager(logging.Config{
		LogDir:       t.TempDir(),
		DefaultLevel: "INFO",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(context.Background())

	if _, err := mgr.SetScopeLevel(domain.ScopeTransfer, "DEBUG", time.Minute); err != nil {
		t.Fatal(err)
	}
	tfLog := mgr.Logger(domain.ScopeTransfer)
	tfLog.Debug("定时巡检[下载文件整理]空转跳过：无新增变更（耗时 5ms）", "elapsed_ms", 5)
	tfLog.Info("定时巡检[下载文件整理]完成：入库 2 个文件（耗时 1.42s）", "elapsed_ms", 1420, "count", 2)

	tfRes, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeTransfer, Level: "DEBUG", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(tfRes.Items) != 2 {
		t.Fatalf("transfer 板块应同时包含 DEBUG 与 INFO 共 2 条日志，实际=%d", len(tfRes.Items))
	}

	allRes, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeAll, Level: "DEBUG", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(allRes.Items) != 1 {
		t.Fatalf("全局摘要 all 绝不应包含其他板块的 DEBUG 日志，期望 1 条，实际=%d: %+v", len(allRes.Items), allRes.Items)
	}
	if allRes.Items[0].Level != "INFO" {
		t.Fatalf("all 板块首条应为 INFO，实际=%s", allRes.Items[0].Level)
	}
	if allRes.Items[0].SpanMs != 1420 {
		t.Fatalf("elapsed_ms 应自动回填至 rec.SpanMs=1420，实际=%d", allRes.Items[0].SpanMs)
	}
}

func TestClearScopeSingleAndAll(t *testing.T) {
	tmpDir := t.TempDir()
	mgr, err := logging.NewManager(logging.Config{
		LogDir:         tmpDir,
		DefaultLevel:   "INFO",
		RingCapacity:   200,
		RotateMaxBytes: 800, // 极小阈值，确保触发 .jsonl.zst 轮转归档
		MaxTotalBytes:  2 * 1024 * 1024,
		BurstWindow:    500 * time.Millisecond,
		BurstThreshold: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(context.Background())

	dlLog := mgr.Logger(domain.ScopeDownload)
	sysLog := mgr.Logger(domain.ScopeSystem)
	plugLog := mgr.Logger("plugin:SeedCleaner")

	for i := 0; i < 12; i++ {
		dlLog.Info("download task progress padding message for archive rotation", "idx", i)
	}
	dlLog.Warn("download tracker slow")
	dlLog.Error("download auth failed")
	sysLog.Info("system heartbeat ok")
	plugLog.Error("seed cleaner failed once")

	// 确认清理前 download 有归档和告警计数
	findScopeStatus := func(sc string) domain.LogScopeStatus {
		t.Helper()
		for _, st := range mgr.ScopesStatus() {
			if st.Scope == sc {
				return st
			}
		}
		t.Fatalf("未找到板块 %s 状态", sc)
		return domain.LogScopeStatus{}
	}

	beforeDl := findScopeStatus(domain.ScopeDownload)
	if beforeDl.FileSize <= 0 || beforeDl.ErrorCount1h == 0 || beforeDl.WarningCount1h == 0 {
		t.Fatalf("清理前 download 应有文件占用与 1h 告警计数: %+v", beforeDl)
	}

	// 1. 单板块清理 download
	cleared, err := mgr.ClearScope(domain.ScopeDownload)
	if err != nil {
		t.Fatalf("ClearScope(download) 失败: %v", err)
	}
	if cleared <= 0 {
		t.Fatalf("ClearScope(download) 应返回被清理条数 > 0，实际=%d", cleared)
	}

	dlRes, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeDownload, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(dlRes.Items) != 0 {
		t.Fatalf("清理后 download 查询应为 0 条，实际=%d", len(dlRes.Items))
	}
	afterDl := findScopeStatus(domain.ScopeDownload)
	if afterDl.FileSize != 0 || afterDl.ErrorCount1h != 0 || afterDl.WarningCount1h != 0 || afterDl.TotalBuffered != 0 {
		t.Fatalf("清理后 download 统计应全部归零: %+v", afterDl)
	}

	// 确认 scopes 目录下无 download 活跃文件或归档残留
	entries, err := os.ReadDir(filepath.Join(tmpDir, "scopes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "download.jsonl" || (strings.HasPrefix(e.Name(), "download.") && strings.HasSuffix(e.Name(), ".jsonl.zst")) {
			t.Fatalf("清理后不应残留 download 日志文件: %s", e.Name())
		}
	}

	// 其他板块不应受影响
	plugRes, err := mgr.Query(domain.LogQueryParams{Scope: "plugin:SeedCleaner", Limit: 20})
	if err != nil || len(plugRes.Items) == 0 {
		t.Fatalf("单清 download 不应影响 plugin:SeedCleaner: len=%d err=%v", len(plugRes.Items), err)
	}

	// 清理后继续写入 download 应正常落盘并可查询
	dlLog.Info("download resumed after clear")
	dlRes2, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeDownload, Limit: 20})
	if err != nil || len(dlRes2.Items) != 1 || dlRes2.Items[0].Message != "download resumed after clear" {
		t.Fatalf("清理后新写入应正常查询: items=%+v err=%v", dlRes2.Items, err)
	}
	if st := findScopeStatus(domain.ScopeDownload); st.FileSize <= 0 {
		t.Fatalf("清理后新写入应正常落盘，期望 FileSize > 0，实际=%d", st.FileSize)
	}

	// 2. 清理单个插件板块 plugin:SeedCleaner
	if _, err := mgr.ClearScope("plugin:SeedCleaner"); err != nil {
		t.Fatalf("ClearScope(plugin:SeedCleaner) 失败: %v", err)
	}
	plugResAfter, _ := mgr.Query(domain.LogQueryParams{Scope: "plugin:SeedCleaner", Limit: 20})
	if len(plugResAfter.Items) != 0 {
		t.Fatalf("plugin:SeedCleaner 清理后应为 0 条，实际=%d", len(plugResAfter.Items))
	}
	if st := findScopeStatus("plugin:SeedCleaner"); st.FileSize != 0 || st.ErrorCount1h != 0 {
		t.Fatalf("plugin:SeedCleaner 统计应归零: %+v", st)
	}

	// 3. 全局清理 all
	clearedAll, err := mgr.ClearScope(domain.ScopeAll)
	if err != nil {
		t.Fatalf("ClearScope(all) 失败: %v", err)
	}
	if clearedAll <= 0 {
		t.Fatalf("ClearScope(all) 应返回被清理条数 > 0，实际=%d", clearedAll)
	}
	totalBytes, _, _ := mgr.DiskUsage()
	if totalBytes != 0 {
		t.Fatalf("ClearScope(all) 后总磁盘占用应为 0，实际=%d", totalBytes)
	}
	for _, st := range mgr.ScopesStatus() {
		if st.FileSize != 0 || st.ErrorCount1h != 0 || st.WarningCount1h != 0 || st.TotalBuffered != 0 {
			t.Fatalf("ClearScope(all) 后板块 %s 统计应归零: %+v", st.Scope, st)
		}
	}
	allResAfter, _ := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeAll, Limit: 50})
	if len(allResAfter.Items) != 0 {
		t.Fatalf("ClearScope(all) 后 all 查询应为 0 条，实际=%d", len(allResAfter.Items))
	}

	// 全局清理后继续写入应正常落盘与查询
	sysLog.Warn("system active after full clear")
	sysAfter, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeSystem, Limit: 10})
	if err != nil || len(sysAfter.Items) != 1 || sysAfter.Items[0].Message != "system active after full clear" {
		t.Fatalf("全局清理后继续写入应正常落盘并查询: items=%+v err=%v", sysAfter.Items, err)
	}
	if st := findScopeStatus(domain.ScopeSystem); st.FileSize <= 0 || st.WarningCount1h != 1 {
		t.Fatalf("全局清理后新写入应刷新 FileSize 与 WarningCount1h: %+v", st)
	}

	// 4. 非法板块报错
	if _, err := mgr.ClearScope("invalid_scope_xyz"); err == nil {
		t.Fatalf("非法板块应返回错误")
	}
	if _, err := mgr.ClearScope("plugin:../escape"); err == nil {
		t.Fatalf("路径穿越插件板块应返回错误")
	}
}

func TestAckScopeClearsRedDotWhilePreservingLogsAndPersisting(t *testing.T) {
	dir := t.TempDir()
	mgr, err := logging.NewManager(logging.Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   200,
		RotateMaxBytes: 1024 * 1024,
		MaxTotalBytes:  10 * 1024 * 1024,
		BurstWindow:    50 * time.Millisecond,
		BurstThreshold: 100,
	})
	if err != nil {
		t.Fatalf("NewManager 失败: %v", err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	findStatus := func(target string) domain.LogScopeStatus {
		for _, st := range mgr.ScopesStatus() {
			if st.Scope == target {
				return st
			}
		}
		return domain.LogScopeStatus{}
	}

	dlLog := mgr.Logger(domain.ScopeDownload)
	trLog := mgr.Logger(domain.ScopeTransfer)
	dlLog.Error("download auth failed")
	dlLog.Warn("download rate limit")
	trLog.Error("transfer permission denied")

	if st := findStatus(domain.ScopeDownload); st.ErrorCount1h != 1 || st.WarningCount1h != 1 {
		t.Fatalf("ack 前 download 红黄计数应为 (1,1)，实际=%+v", st)
	}
	if st := findStatus(domain.ScopeAll); st.ErrorCount1h != 2 || st.WarningCount1h != 1 {
		t.Fatalf("ack 前 all 红黄计数应为 (2,1)，实际=%+v", st)
	}

	// 1. 仅标为已读 download，transfer 与剩余记录保留，all 同步扣减
	if _, err := mgr.AckScope(domain.ScopeDownload); err != nil {
		t.Fatalf("AckScope(download) 失败: %v", err)
	}
	if st := findStatus(domain.ScopeDownload); st.ErrorCount1h != 0 || st.WarningCount1h != 0 {
		t.Fatalf("ack 后 download 红黄计数应清零，实际=%+v", st)
	}
	if st := findStatus(domain.ScopeTransfer); st.ErrorCount1h != 1 {
		t.Fatalf("ack download 不应清除 transfer 计数，实际=%+v", st)
	}
	// 关键校验：日志本身必须完好保留，并未被清空！
	res, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeDownload, Limit: 20})
	if err != nil || len(res.Items) != 2 {
		t.Fatalf("标为已读后历史日志记录必须完整保留，期望=2条，实际=%d err=%v", len(res.Items), err)
	}

	// 2. 新产生 ERROR 后红点应重新亮起
	dlLog.Error("new download timeout")
	if st := findStatus(domain.ScopeDownload); st.ErrorCount1h != 1 {
		t.Fatalf("ack 之后新产生 ERROR 应重新计数为 1，实际=%+v", st)
	}

	// 3. 全局一键标为已读 all
	if _, err := mgr.AckScope(domain.ScopeAll); err != nil {
		t.Fatalf("AckScope(all) 失败: %v", err)
	}
	for _, st := range mgr.ScopesStatus() {
		if st.ErrorCount1h != 0 || st.WarningCount1h != 0 {
			t.Fatalf("AckScope(all) 后板块 %s 不应再有未读告警: %+v", st.Scope, st)
		}
	}
	// 验证持久化文件 ack_state.json 已写入磁盘
	if _, err := os.Stat(filepath.Join(dir, "scopes", "ack_state.json")); err != nil {
		t.Fatalf("ack_state.json 应持久化落盘: %v", err)
	}
}
