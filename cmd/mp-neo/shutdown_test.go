package main

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
)

func TestDeterministicSixStepShutdownOrderAndWALTruncate(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "shutdown.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	// 写入数据产生 WAL 记录
	if err := database.SetConfig(ctx, "shutdown_probe", "ok"); err != nil {
		t.Fatal(err)
	}

	var order []int
	errs := RunDeterministicShutdown(ShutdownSteps{
		DrainHTTP:        func(context.Context) error { order = append(order, 1); return nil },
		StopScheduler:    func(context.Context) error { order = append(order, 2); return nil },
		Save115Resume:    func(context.Context) error { order = append(order, 3); return nil },
		ReapPlugins:      func(context.Context) error { order = append(order, 4); return nil },
		DrainLogsAndBus:  func(context.Context) error { order = append(order, 5); return nil },
		TruncateAndClose: func(c context.Context) error {
			order = append(order, 6)
			if err := database.WALTruncate(c); err != nil {
				return err
			}
			return database.Close()
		},
	})
	if len(errs) != 0 {
		t.Fatalf("停机过程出现错误: %v", errs)
	}
	want := []int{1, 2, 3, 4, 5, 6}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("停机步骤顺序不符合 6 步确定性规范: got=%v want=%v", order, want)
	}
}
