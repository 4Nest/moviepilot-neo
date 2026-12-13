package logging

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestBatchFlushAndCriticalSync(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   200,
		RotateMaxBytes: 10 * 1024 * 1024,
		BurstThreshold: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	sysLog := mgr.Logger(domain.ScopeSystem)
	sysFile := filepath.Join(dir, "scopes", "system.jsonl")

	// 1. 写入少量 INFO（远小于 32KB）：应保留在用户态缓冲区，未触发逐条 write() syscall
	for i := 0; i < 5; i++ {
		sysLog.Info("buffered info entry", "i", i)
	}
	stBefore, err := os.Stat(sysFile)
	if err != nil {
		t.Fatal(err)
	}
	if stBefore.Size() != 0 {
		t.Fatalf("未满 32KB 的 INFO 日志不应立即同步 Flush 到文件，实际 size=%d", stBefore.Size())
	}

	// 实时读一致性：写完立刻 Query 仍可从内存环实时查到
	memRes, err := mgr.Query(domain.LogQueryParams{Scope: domain.ScopeSystem, Limit: 20})
	if err != nil || len(memRes.Items) != 5 {
		t.Fatalf("写完立即 Query 应实时命中 5 条，实际=%d err=%v", len(memRes.Items), err)
	}

	// 2. 等待单一 200ms 后台定时器自动刷盘
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if st, sErr := os.Stat(sysFile); sErr == nil && st.Size() > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	stAfterTimer, err := os.Stat(sysFile)
	if err != nil || stAfterTimer.Size() == 0 {
		t.Fatalf("超过 200ms 定时周期后应已批量落盘，size=%d err=%v", stAfterTimer.Size(), err)
	}

	// 3. 单条写入 ERROR 与类 FATAL 级别：必须立即同步落盘，无需等待定时器
	prevSize := stAfterTimer.Size()
	sysLog.Error("critical error immediate flush")
	stErr, err := os.Stat(sysFile)
	if err != nil || stErr.Size() <= prevSize {
		t.Fatalf("ERROR 日志必须立即同步落盘，prev=%d now=%d err=%v", prevSize, stErr.Size(), err)
	}
	prevSize = stErr.Size()
	fatalLvl, _ := ParseSlogLevel("FATAL")
	mgr.EmitDirect(context.Background(), domain.ScopeSystem, fatalLvl, "fatal immediate flush", nil)
	stFatal, err := os.Stat(sysFile)
	if err != nil || stFatal.Size() <= prevSize {
		t.Fatalf("FATAL 日志必须立即同步落盘，prev=%d now=%d err=%v", prevSize, stFatal.Size(), err)
	}

	// 4. 连续写入超过 32KB 触发缓冲区满自动批量 Flush
	prevSize = stFatal.Size()
	payload := strings.Repeat("A", 200)
	for i := 0; i < 220; i++ { // > 44KB
		sysLog.Info("bulk payload", "idx", i, "pad", payload)
	}
	stBulk, err := os.Stat(sysFile)
	if err != nil || stBulk.Size()-prevSize < writerBufSize {
		t.Fatalf("写入超过 32KB 应自动触发批量 Flush，增量=%d", stBulk.Size()-prevSize)
	}

	// 5. 显式调用 Flush() 立即刷盘剩余缓冲
	prevSize = stBulk.Size()
	sysLog.Info("tail before explicit flush")
	if err := mgr.Flush(); err != nil {
		t.Fatalf("Flush 失败: %v", err)
	}
	stFlushed, err := os.Stat(sysFile)
	if err != nil || stFlushed.Size() <= prevSize {
		t.Fatalf("显式 Flush 后磁盘体积应立刻增长，prev=%d now=%d", prevSize, stFlushed.Size())
	}
}

func TestAsyncRotateQuotaAndGracefulClose(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   150,
		RotateMaxBytes: 2048,
		MaxTotalBytes:  16 * 1024, // 触发配额淘汰
		BurstThreshold: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}

	dlLog := mgr.Logger(domain.ScopeDownload)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				dlLog.Info("concurrent rotation event payload for stress testing async zstd", "g", gid, "i", i)
				if i%15 == 0 {
					_, _, _ = mgr.DiskUsage()
					_, _ = mgr.Query(domain.LogQueryParams{Scope: domain.ScopeDownload, Limit: 20})
				}
			}
		}(g)
	}
	wg.Wait()

	// Close 必须优雅等待全部异步压缩结束
	if err := mgr.Close(context.Background()); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(dir, "scopes"))
	if err != nil {
		t.Fatal(err)
	}
	var archiveCount int
	var totalBytesDisk int64
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, rotatingFileSuffix) || strings.HasSuffix(name, archiveTmpSuffix) {
			t.Fatalf("Close 返回后不应残留临时轮转文件: %s", name)
		}
		if strings.HasSuffix(name, ".jsonl.zst") {
			archiveCount++
		}
		if strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.zst") {
			info, _ := e.Info()
			totalBytesDisk += info.Size()
		}
	}
	if archiveCount == 0 {
		t.Fatalf("应生成 .jsonl.zst 归档文件")
	}

	// 重启新 Manager 验证 DiskUsage 与实际磁盘一致且配额有效受控
	mgr2, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		MaxTotalBytes:  16 * 1024,
		BurstThreshold: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr2.Close(context.Background()) }()

	reportedTotal, _, perScope := mgr2.DiskUsage()
	if reportedTotal != totalBytesDisk {
		t.Fatalf("DiskUsage 原子账本(%d) 与磁盘真实体积(%d) 不一致", reportedTotal, totalBytesDisk)
	}
	if perScope[domain.ScopeDownload] <= 0 {
		t.Fatalf("重启后 DiskUsage 应正确统计 download 体积: %+v", perScope)
	}
	if reportedTotal > 24*1024 {
		t.Fatalf("enforceQuota 应有效限制总盘大小，实际=%d", reportedTotal)
	}
}

func TestReverseChunkReaderAndTailSeed(t *testing.T) {
	dir := t.TempDir()
	testFile := filepath.Join(dir, "big.jsonl")

	// 构造跨多个 64KB 块的 JSONL 文件，包含超长行（>100KB）、\r\n、空行与尾部残缺行
	var lines []string
	var buf strings.Builder
	for i := 1; i <= 400; i++ {
		msg := fmt.Sprintf("msg-%04d", i)
		if i == 150 {
			msg = "LONG_" + strings.Repeat("X", 105*1024) + "_END" // >100KB 跨多块单行
		}
		rec := domain.LogRecord{
			Seq:         int64(i),
			TimestampMs: 1700000000000 + int64(i),
			Timestamp:   "2026-12-13T00:00:00Z",
			Level:       "INFO",
			Scope:       domain.ScopeSystem,
			Message:     msg,
		}
		b, _ := json.Marshal(rec)
		lines = append(lines, string(b))
		buf.Write(b)
		if i%2 == 0 {
			buf.WriteString("\r\n")
		} else {
			buf.WriteByte('\n')
		}
	}
	// 末尾追加大量空行与一条无换行结尾的残缺 JSON
	buf.WriteString("\n\n   \n{\"seq\": invalid_tail")
	if err := os.WriteFile(testFile, []byte(buf.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 全量逆向扫描，验证顺序、完整性及跨块超长行无损还原
	var gotSeqs []int64
	var gotLong bool
	err := readJSONLReverse(testFile, 64*1024, func(line []byte) bool {
		var rec domain.LogRecord
		if err := json.Unmarshal(line, &rec); err == nil && rec.Seq > 0 {
			gotSeqs = append(gotSeqs, rec.Seq)
			if rec.Seq == 150 && strings.HasPrefix(rec.Message, "LONG_") && strings.HasSuffix(rec.Message, "_END") && len(rec.Message) > 100*1024 {
				gotLong = true
			}
		}
		return true
	})
	if err != nil {
		t.Fatalf("readJSONLReverse 失败: %v", err)
	}
	if len(gotSeqs) != 400 || !gotLong {
		t.Fatalf("逆向读行丢失或超长行损坏: count=%d gotLong=%v", len(gotSeqs), gotLong)
	}
	for i := 0; i < 400; i++ {
		wantSeq := int64(400 - i)
		if gotSeqs[i] != wantSeq {
			t.Fatalf("逆向序列号不匹配 idx=%d: want=%d got=%d", i, wantSeq, gotSeqs[i])
		}
	}

	// 2. 早停测试：仅取最新 5 条即中止
	var top5 []int64
	_ = readJSONLReverse(testFile, 64*1024, func(line []byte) bool {
		var rec domain.LogRecord
		if err := json.Unmarshal(line, &rec); err == nil && rec.Seq > 0 {
			top5 = append(top5, rec.Seq)
			return len(top5) < 5
		}
		return true
	})
	if len(top5) != 5 || top5[0] != 400 || top5[4] != 396 {
		t.Fatalf("逆向早停返回期望 [400..396]，实际=%v", top5)
	}

	// 3. 测试 seedSeqFromFileTail：末尾追加 12KB 空行（超过 8KB 尾块），验证回退前块仍能找到 Seq=400
	scopesDir := filepath.Join(dir, "mgr", "scopes")
	if err := os.MkdirAll(scopesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tailPadFile := filepath.Join(scopesDir, "system.jsonl")
	if err := os.WriteFile(tailPadFile, []byte(buf.String()+strings.Repeat("\n", 12*1024)), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(Config{LogDir: filepath.Join(dir, "mgr"), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()
	if got := mgr.nextSeq.Load(); got != 400 {
		t.Fatalf("seedNextSeqFromDisk 遇到末尾 12KB 空行块应自动回退前块恢复 Seq=400，实际=%d", got)
	}
}

func TestQueryEarlyStopZstAvoidsOldArchives(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   100, // 极小内存环，迫使历史查询访问磁盘
		RotateMaxBytes: 3600,
		MaxTotalBytes:  50 * 1024 * 1024,
		BurstThreshold: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}

	subLog := mgr.Logger(domain.ScopeSubscribe)
	for i := 1; i <= 145; i++ {
		subLog.Info("early stop archive test payload", "seq_hint", i)
		time.Sleep(1 * time.Millisecond)
	}
	if err := mgr.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 确认生成了多个 .jsonl.zst 归档且活跃文件有足够条数
	entries, _ := os.ReadDir(filepath.Join(dir, "scopes"))
	var zstCount int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl.zst") {
			zstCount++
		}
	}
	if zstCount < 3 {
		t.Fatalf("测试前至少应有 3 个 .jsonl.zst 归档，实际=%d", zstCount)
	}
	activeRaw, _ := os.ReadFile(filepath.Join(dir, "scopes", "subscribe.jsonl"))
	activeLines := strings.Count(string(activeRaw), "\n")
	if activeLines < 12 {
		t.Fatalf("活跃文件行数不足以覆盖测试断言: activeLines=%d", activeLines)
	}

	// 重启新 Manager（内存环全空，模拟冷查询）
	mgr2, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   100,
		RotateMaxBytes: 3600,
		MaxTotalBytes:  50 * 1024 * 1024,
		BurstThreshold: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr2.Close(context.Background()) }()

	maxSeq := mgr2.nextSeq.Load()

	// 1. StreamInitial 携带最新 afterSeq：应零解压任何 .zst
	mgr2.testMetrics.zstDecodeCount.Store(0)
	streamEmpty, err := mgr2.StreamInitial(domain.LogQueryParams{Scope: domain.ScopeSubscribe}, maxSeq, 50)
	if err != nil || len(streamEmpty) != 0 {
		t.Fatalf("最新 afterSeq 不应返回新记录: len=%d err=%v", len(streamEmpty), err)
	}
	if dec := mgr2.testMetrics.zstDecodeCount.Load(); dec != 0 {
		t.Fatalf("StreamInitial(afterSeq=最新) 不应解压任何 .zst，实际解压=%d", dec)
	}

	// 2. Query 仅查活跃文件内的最新 3 条（afterSeq = maxSeq - 3）：应零解压 .zst
	mgr2.testMetrics.zstDecodeCount.Store(0)
	resTail, err := mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSubscribe, AfterSeq: maxSeq - 3, Limit: 50})
	if err != nil || len(resTail.Items) != 3 {
		t.Fatalf("AfterSeq 查最新 3 条失败: len=%d err=%v", len(resTail.Items), err)
	}
	if dec := mgr2.testMetrics.zstDecodeCount.Load(); dec != 0 {
		t.Fatalf("活跃文件已覆盖 AfterSeq 时不应解压任何 .zst，实际解压=%d", dec)
	}

	// 3. 首次全量扫一遍建立归档元数据缓存后，二次用落在最新归档范围内的 AfterSeq 查询，验证较旧归档零解压
	_, err = mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSubscribe, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	mgr2.testMetrics.zstDecodeCount.Store(0)
	_, err = mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSubscribe, AfterSeq: maxSeq - int64(activeLines) - 5, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if dec := mgr2.testMetrics.zstDecodeCount.Load(); dec != 1 {
		t.Fatalf("AfterSeq 落在最近归档内时应精准仅解压 1 个归档，实际解压=%d (总归档=%d)", dec, zstCount)
	}

	// 4. BeforeSeq 早停/跳过：跳过过新归档
	mgr2.testMetrics.zstDecodeCount.Store(0)
	resOld, err := mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSubscribe, BeforeSeq: 20, Limit: 10})
	if err != nil || len(resOld.Items) != 10 {
		t.Fatalf("BeforeSeq 翻页失败: len=%d err=%v", len(resOld.Items), err)
	}
	if dec := mgr2.testMetrics.zstDecodeCount.Load(); dec >= int64(zstCount) {
		t.Fatalf("BeforeSeq 应跳过较新归档而非全盘解压: dec=%d totalZst=%d", dec, zstCount)
	}

	// 5. 常规首页倒序查询（无 AfterSeq，Limit: 10）仅尾读活跃文件即可满足，零解压 .zst
	mgr2.testMetrics.zstDecodeCount.Store(0)
	resPage1, err := mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSubscribe, Limit: 10})
	if err != nil || len(resPage1.Items) != 10 {
		t.Fatalf("首页 Limit=10 查询失败: len=%d err=%v", len(resPage1.Items), err)
	}
	if dec := mgr2.testMetrics.zstDecodeCount.Load(); dec != 0 {
		t.Fatalf("常规首页 Limit=10 活跃文件即可凑满时不应解压任何 .zst，实际解压=%d", dec)
	}
}

func TestTraceScopeIndexAndFallback(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   100, // 让 trace 记录滚出各板块内存环，强制走磁盘检索，从而验证 Trace 索引对板块的筛选效果
		RotateMaxBytes: 1500,
		MaxTotalBytes:  50 * 1024 * 1024,
		BurstThreshold: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	// 1. 查询不存在的 trace_id 且未淘汰、无启动前历史文件 -> 应 0 次磁盘读取
	mgr.testMetrics.diskReadCount.Store(0)
	mgr.testMetrics.zstDecodeCount.Store(0)
	if none := mgr.QueryByTraceID("trace-never-existed", 50); len(none) != 0 {
		t.Fatalf("不存在的 trace 应返回空")
	}
	if reads := mgr.testMetrics.diskReadCount.Load(); reads != 0 {
		t.Fatalf("Trace 索引覆盖完整周期且未命中时应 0 次读盘，实际=%d", reads)
	}

	// 2. 只往 cloud115 和 transfer 写入目标 trace，再往全部 13 个板块大量灌入噪音生成多个 .zst 归档
	ctxHit := WithTraceID(context.Background(), "trace-hit-scoped")
	mgr.Logger(domain.ScopeCloud115).InfoContext(ctxHit, "step 1 cloud115")
	mgr.Logger(domain.ScopeTransfer).InfoContext(ctxHit, "step 2 transfer")

	for _, sc := range domain.CoreLogScopes() {
		l := mgr.Logger(sc)
		for i := 0; i < 40; i++ {
			l.Info("noise padding event for multi-scope archive rotation", "i", i)
		}
	}
	// 等待后台压缩完成
	mgr.rotateWg.Wait()

	// 统计仅目标板块 (cloud115 + transfer) 实际生成的 .zst 数量，验证其余 11 个无关板块 0 解压
	entries, _ := os.ReadDir(filepath.Join(dir, "scopes"))
	var targetZstCount, allZstCount int
	for _, e := range entries {
		if sc, kind, _, ok := parseScopeFileName(e.Name()); ok && kind == logFileArchive {
			allZstCount++
			if sc == domain.ScopeCloud115 || sc == domain.ScopeTransfer {
				targetZstCount++
			}
		}
	}
	if allZstCount < targetZstCount+10 {
		t.Fatalf("测试应产生足够多其他板块归档以区分范围，all=%d target=%d", allZstCount, targetZstCount)
	}

	// 此时 trace-hit-scoped 已经从 cloud115/transfer 的 100 容量内存环被挤出，但仍在 8192 容量 traceIdx 中！
	mgr.testMetrics.zstDecodeCount.Store(0)
	mgr.testMetrics.diskReadCount.Store(0)
	hits := mgr.QueryByTraceID("trace-hit-scoped", 50)
	if len(hits) != 2 {
		t.Fatalf("应精确找回 2 条跨板块 trace 日志，实际=%d", len(hits))
	}
	if gotDec := mgr.testMetrics.zstDecodeCount.Load(); gotDec > int64(targetZstCount) {
		t.Fatalf("QueryByTraceID 命中索引后不应全盘解压其他无关板块归档，zstDecodeCount=%d targetZst=%d allZst=%d", gotDec, targetZstCount, allZstCount)
	}

	// 验证含点号插件板块的独立清理与解析不串扰
	plugA := mgr.Logger("plugin:com.alpha")
	plugAB := mgr.Logger("plugin:com.alpha.beta")
	plugA.Info("alpha log padding payload for plugin isolation", "k", strings.Repeat("p", 1600))
	plugAB.Info("alpha beta log padding payload for plugin isolation", "k", strings.Repeat("q", 1600))
	mgr.rotateWg.Wait()
	if _, err := mgr.ClearScope("plugin:com.alpha"); err != nil {
		t.Fatal(err)
	}
	resAB, err := mgr.Query(domain.LogQueryParams{Scope: "plugin:com.alpha.beta", Limit: 20})
	if err != nil || len(resAB.Items) != 1 {
		t.Fatalf("清理 plugin:com.alpha 不应误删 plugin:com.alpha.beta 的活跃或归档日志，items=%d err=%v", len(resAB.Items), err)
	}

	// 3. 写入超过 traceIndexCapacity(8192) 条带不同 trace_id 的日志，测试环形淘汰与按需回退扫盘
	ctxOld := WithTraceID(context.Background(), "trace-will-be-evicted")
	mgr.Logger(domain.ScopeSearch).InfoContext(ctxOld, "very old trace event")

	searchLog := mgr.Logger(domain.ScopeSearch)
	for i := 0; i < traceIndexCapacity+100; i++ {
		ctxN := WithTraceID(context.Background(), fmt.Sprintf("trace-evict-%05d", i))
		searchLog.InfoContext(ctxN, "eviction filler", "i", i)
	}
	evictedHits := mgr.QueryByTraceID("trace-will-be-evicted", 50)
	if len(evictedHits) != 1 || evictedHits[0].Message != "very old trace event" {
		t.Fatalf("超出 Trace 索引容量淘汰后应通过按需回退扫盘找回历史 trace，实际=%+v", evictedHits)
	}
}

func BenchmarkNeoLogWriteBatch(b *testing.B) {
	dir := b.TempDir()
	mgr, err := NewManager(Config{
		LogDir:         dir,
		DefaultLevel:   "INFO",
		RingCapacity:   2000,
		RotateMaxBytes: 10 * 1024 * 1024,
		MaxTotalBytes:  200 * 1024 * 1024,
		BurstThreshold: 1000000,
	})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = mgr.Close(context.Background()) }()

	logger := mgr.Logger(domain.ScopeSubscribe)
	ctx := WithTraceID(context.Background(), "bench-trace-001")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		logger.InfoContext(ctx, "benchmark log record", slog.Int("idx", i), slog.String("site", "mteam"))
	}
	b.StopTimer()
}
