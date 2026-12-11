package strm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestStrmWriterAuditorAndPlayHealthLogging(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	c115Log := logMgr.Logger(domain.ScopeCloud115)
	strmRoot := t.TempDir()
	store := NewMemoryStore()
	proj := domain.PathProjector{LocalRoot: t.TempDir(), CloudRoot: "/media", StrmRoot: strmRoot}

	writer := NewWriter(WriterConfig{
		Projector: proj,
		Store:     store,
		Logger:    c115Log,
	})

	ctx := logging.WithTraceID(context.Background(), "trace-strm-001")
	rel, err := domain.NewMediaRelPath("电影/华语电影/Demo (2025)/Demo.mkv")
	if err != nil {
		t.Fatal(err)
	}
	res1, err := writer.WriteAtomic(ctx, WriteInput{
		MediaRelPath: rel,
		StorageSlug:  "u115",
		PickCode:     "old_pc",
		CloudPath:    "/media/电影/华语电影/Demo (2025)/Demo.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 相同内容二次写入应静默（DEBUG 不刷 INFO）
	_, err = writer.WriteAtomic(ctx, WriteInput{
		MediaRelPath: rel,
		StorageSlug:  "u115",
		PickCode:     "old_pc",
		CloudPath:    "/media/电影/华语电影/Demo (2025)/Demo.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 审计健康场景应静默，制造一个孤儿 .strm 后应打 WARN 清理
	auditor := NewAuditor(writer, store, proj, DefaultLibraryPartitions, nil)
	auditor.SetLogger(c115Log)
	if _, err := auditor.Run(ctx, false); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(strmRoot, "其他", "orphan.strm")
	_ = os.MkdirAll(filepath.Dir(orphan), 0o755)
	_ = os.WriteFile(orphan, []byte("/redirect?pick_code=bad\n"), 0o644)
	if _, err := auditor.Run(ctx, false); err != nil {
		t.Fatal(err)
	}

	// 播放自愈重刷 pick_code
	health := NewPlayHealthMonitor(writer, store, func(context.Context, *domain.StrmRecord) (bool, string, error) {
		return true, "new_pc_999", nil
	}, 1)
	health.SetLogger(c115Log)
	if _, err := health.ReportOutcome(ctx, res1.StrmPath, false); err != nil {
		t.Fatal(err)
	}

	qRes, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeCloud115, Limit: 30})
	var writeCount, auditWarn, healInfo int
	for _, rec := range qRes.Items {
		if strings.Contains(rec.Message, "原子写入 STRM 完成") {
			writeCount++
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "STRM 巡检完成") {
			auditWarn++
		}
		if rec.Level == "INFO" && strings.Contains(rec.Message, "STRM 播放自愈成功") {
			healInfo++
		}
	}
	// writeCount 应为 2（首次写入 + 自愈重建），重复相同写入静默
	if writeCount != 2 || auditWarn != 1 || healInfo != 1 {
		t.Fatalf("STRM 日志统计异常: write=%d auditWarn=%d heal=%d items=%+v", writeCount, auditWarn, healInfo, qRes.Items)
	}
}
