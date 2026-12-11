// Command mp-neo 是 MoviePilot-Neo-Go 的单静态二进制主入口，
// 负责引导配置收敛、数据库双池初始化与存量自动备份、NeoLog v2、全量 L1~L4 业务引擎总装配、
// 独立端口 Neo-Warp 302 反代与 6 步确定性 SIGTERM 优雅停机。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func main() {
	// 优先分发插件开发者 CLI 子命令（mp-neo plugin validate|pack|dev|keygen），零影响原有服务启动参数
	if len(os.Args) >= 2 && os.Args[1] == "plugin" {
		if err := runPluginCLI(os.Args[2:], os.Stdout, os.Stderr); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "[mp-neo plugin] 失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	var (
		configDir   = flag.String("config-dir", "", "配置与数据目录（覆盖 CONFIG_DIR 环境变量）")
		showVersion = flag.Bool("version", false, "打印版本信息后退出")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("moviepilot-neo-go %s (sha=%s channel=%s built=%s)\n",
			config.AppVersion, config.BuildSHA, config.BuildChannel, config.BuildTime)
		return
	}

	if err := run(*configDir); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[mp-neo] 启动失败: %v\n", err)
		os.Exit(1)
	}
}

func run(explicitConfigDir string) error {
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelStartup()

	app, err := BuildApp(startupCtx, AppOptions{
		ConfigDir:  explicitConfigDir,
		EchoStderr: true,
	})
	if err != nil {
		return err
	}
	sysLog := app.Logs.Logger(domain.ScopeSystem)

	addr := fmt.Sprintf("%s:%d", app.Bootstrap.Host, app.Bootstrap.Port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           app.APIServer.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		sysLog.Info("MoviePilot-Neo-Go 全量引擎服务已启动",
			"version", config.AppVersion,
			"addr", addr,
			"db_dialect", string(app.DB.Dialect),
			"config_dir", app.Bootstrap.ConfigDir,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("HTTP 服务异常退出: %w", err)
		}
		return nil
	case sig := <-sigCh:
		sysLog.Info("收到系统退出信号，开始执行 6 步确定性优雅停机", "signal", sig.String())
	}

	shutdownErrs := RunDeterministicShutdown(app.ShutdownStepsFor(httpServer))
	if len(shutdownErrs) > 0 {
		return errors.Join(shutdownErrs...)
	}
	return nil
}
