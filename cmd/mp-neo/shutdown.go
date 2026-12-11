package main

import (
	"context"
	"fmt"
	"time"
)

// ShutdownSteps 定义计划第 12 章锁定的 6 步确定性 SIGTERM 优雅停机顺序：
// 1. HTTP 停接新请求并排空在途短连接（10s）
// 2. 停止调度器新触发
// 3. 保存进行中 115 分片断点
// 4. 优雅收割外挂插件子进程（超时强杀防僵尸）
// 5. 排空通知队列、EventBus 与 NeoLog v2 落盘（5s）
// 6. 执行 SQLite PRAGMA wal_checkpoint(TRUNCATE) 并关闭读写双连接池
type ShutdownSteps struct {
	DrainHTTP        func(ctx context.Context) error
	StopScheduler    func(ctx context.Context) error
	Save115Resume    func(ctx context.Context) error
	ReapPlugins      func(ctx context.Context) error
	DrainLogsAndBus  func(ctx context.Context) error
	TruncateAndClose func(ctx context.Context) error
	OnStep           func(step int, name string, err error)
}

// RunDeterministicShutdown 严格按 1 -> 6 步顺序执行优雅停机，每步自带确定性超时保护，单步报错不中断后续清理（特别是第 6 步 WAL 落盘）。
func RunDeterministicShutdown(steps ShutdownSteps) []error {
	type stage struct {
		num     int
		name    string
		timeout time.Duration
		fn      func(context.Context) error
	}
	plan := []stage{
		{1, "排空 HTTP 在途请求", 10 * time.Second, steps.DrainHTTP},
		{2, "停止调度器新触发", 3 * time.Second, steps.StopScheduler},
		{3, "保存 115 分片上传断点", 3 * time.Second, steps.Save115Resume},
		{4, "收割外挂插件子进程", 5 * time.Second, steps.ReapPlugins},
		{5, "排空事件总线、通知与 NeoLog v2", 5 * time.Second, steps.DrainLogsAndBus},
		{6, "SQLite WAL TRUNCATE 与关闭双连接池", 15 * time.Second, steps.TruncateAndClose},
	}

	var errs []error
	for _, st := range plan {
		if st.fn == nil {
			if steps.OnStep != nil {
				steps.OnStep(st.num, st.name, nil)
			}
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), st.timeout)
		err := st.fn(ctx)
		cancel()
		if steps.OnStep != nil {
			steps.OnStep(st.num, st.name, err)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("停机步骤 %d (%s) 失败: %w", st.num, st.name, err))
		}
	}
	return errs
}
