package pluginhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 插件进程状态常量（严格对齐 domain.PluginInfo.State）。
const (
	StateRunning     = "running"
	StateStopped     = "stopped"
	StateCrashed     = "crashed"
	StateCircuitOpen = "circuit_open"
)

type managedPlugin struct {
	mu                 sync.RWMutex
	dir                string
	manifest           pluginsdk.Manifest
	state              string
	enabled            bool
	token              string
	socketPath         string
	client             *http.Client
	cmd                *exec.Cmd
	startedAt          time.Time
	consecutiveCrashes int
	lastError          string
	sidebarNav         []pluginsdk.SidebarNavItem
	cronJobs           []pluginsdk.CronJobSpec
	wantRunning        bool
	watchdogCancel     context.CancelFunc
	watchdogDone       chan struct{}
}

func newManagedPlugin(dir string, m pluginsdk.Manifest) *managedPlugin {
	return &managedPlugin{
		dir:        dir,
		manifest:   m,
		state:      StateStopped,
		sidebarNav: append([]pluginsdk.SidebarNavItem(nil), m.SidebarNav...),
		cronJobs:   append([]pluginsdk.CronJobSpec(nil), m.CronJobs...),
	}
}

func (mp *managedPlugin) getManifest() pluginsdk.Manifest {
	mp.mu.RLock()
	defer mp.mu.RUnlock()
	return mp.manifest
}

func generateScopedToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func makeUnixHTTPClient(socketPath string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

func resolvePluginSocketPath(runDir, pluginID string) string {
	// Unix Domain Socket 在 macOS 下最大路径 104 字节，使用短哈希文件名防超长失败。
	h := sha256.Sum256([]byte(pluginID + ":" + fmt.Sprintf("%d", time.Now().UnixNano())))
	short := hex.EncodeToString(h[:6])
	return filepath.Join(runDir, "p-"+short+".sock")
}

// launchOnce 启动单次子进程并完成健康握手与 Init 下发。
func (m *Manager) launchOnce(ctx context.Context, mp *managedPlugin) (chan error, error) {
	mp.mu.RLock()
	manifest := mp.manifest
	pluginDir := mp.dir
	mp.mu.RUnlock()

	binPath := filepath.Join(pluginDir, manifest.Binary)
	info, err := os.Stat(binPath)
	if err != nil {
		return nil, fmt.Errorf("插件二进制不存在 (%s): %w", binPath, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("插件二进制路径是目录: %s", binPath)
	}

	token, err := generateScopedToken()
	if err != nil {
		return nil, fmt.Errorf("生成 Scoped Token 失败: %w", err)
	}
	sockPath := resolvePluginSocketPath(m.runDir, manifest.ID)
	_ = os.Remove(sockPath)

	cmd := exec.Command(binPath)
	cmd.Dir = pluginDir
	configureCmdProcessGroup(cmd)
	cmd.Env = append(os.Environ(),
		pluginsdk.EnvPluginID+"="+manifest.ID,
		pluginsdk.EnvPluginSocket+"="+sockPath,
		pluginsdk.EnvHostSocket+"="+m.hostSocketPath,
		pluginsdk.EnvHostToken+"="+token,
		pluginsdk.EnvPluginDir+"="+pluginDir,
	)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 stdout 管道失败: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 stderr 管道失败: %w", err)
	}

	// 注册 token 索引，供子进程初始化阶段就能合法回查宿主
	m.registerPluginToken(mp, token)

	if err := cmd.Start(); err != nil {
		m.unregisterPluginToken(token)
		return nil, fmt.Errorf("拉起插件子进程失败: %w", err)
	}

	// 管道异步汇入 NeoLog v2 专属板块 plugin:<id>
	go pipePluginOutput(manifest.ID, "stdout", "INFO", stdoutPipe, m.caps.LogSink)
	go pipePluginOutput(manifest.ID, "stderr", "ERROR", stderrPipe, m.caps.LogSink)

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	client := makeUnixHTTPClient(sockPath, 30*time.Second)

	// 等待插件 socket 就绪并发起 /_internal/health 握手
	readyDeadline := time.NewTimer(m.cfg.StartTimeout)
	defer readyDeadline.Stop()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()

	var healthResp pluginsdk.HealthResponse
	handshakeOK := false
	for !handshakeOK {
		select {
		case exitErr := <-waitCh:
			m.unregisterPluginToken(token)
			_ = os.Remove(sockPath)
			return nil, fmt.Errorf("插件在握手就绪前提前退出: %v", exitErr)
		case <-ctx.Done():
			killProcessGroup(cmd)
			<-waitCh
			m.unregisterPluginToken(token)
			_ = os.Remove(sockPath)
			return nil, ctx.Err()
		case <-readyDeadline.C:
			killProcessGroup(cmd)
			<-waitCh
			m.unregisterPluginToken(token)
			_ = os.Remove(sockPath)
			return nil, fmt.Errorf("等待插件 %s 握手超时 (%s)", manifest.ID, m.cfg.StartTimeout)
		case <-ticker.C:
			hCtx, hCancel := context.WithTimeout(ctx, 500*time.Millisecond)
			err := callPluginJSON(hCtx, client, token, http.MethodGet, "/_internal/health", nil, &healthResp)
			hCancel()
			if err == nil && healthResp.OK {
				handshakeOK = true
			}
		}
	}

	// 读取宿主持久化配置并发送 /_internal/init
	storedCfg, err := m.getConfig(ctx, manifest.StorageNamespace)
	if err != nil {
		storedCfg = map[string]any{}
	}
	initCtx, initCancel := context.WithTimeout(ctx, 5*time.Second)
	var initResp pluginsdk.InitResponse
	initErr := callPluginJSON(initCtx, client, token, http.MethodPost, "/_internal/init", pluginsdk.InitRequest{
		PluginID:         manifest.ID,
		StorageNamespace: manifest.StorageNamespace,
		Superuser:        m.cfg.Superuser,
		Config:           storedCfg,
	}, &initResp)
	initCancel()
	if initErr != nil {
		killProcessGroup(cmd)
		<-waitCh
		m.unregisterPluginToken(token)
		_ = os.Remove(sockPath)
		return nil, fmt.Errorf("插件 %s 初始化失败: %w", manifest.ID, initErr)
	}

	mp.mu.Lock()
	mp.cmd = cmd
	mp.token = token
	mp.socketPath = sockPath
	mp.client = client
	mp.startedAt = time.Now()
	mp.state = StateRunning
	mp.enabled = initResp.Enabled
	mp.lastError = ""
	if initResp.SidebarNav != nil {
		mp.sidebarNav = initResp.SidebarNav
	}
	if initResp.CronJobs != nil {
		mp.cronJobs = initResp.CronJobs
	}
	mp.mu.Unlock()

	m.logHost("INFO", "plugin:"+manifest.ID, "插件子进程已就绪", map[string]any{
		"pid":     cmd.Process.Pid,
		"version": manifest.Version,
		"enabled": initResp.Enabled,
	})
	return waitCh, nil
}

// runWatchdog 监控单个插件的运行态、周期健康检查、崩溃指数退避重启与连崩 3 次熔断。
func (m *Manager) runWatchdog(wdCtx context.Context, mp *managedPlugin, initialWait chan error, wdDone chan struct{}) {
	defer close(wdDone)
	waitCh := initialWait

	for {
		if waitCh == nil {
			// 计算退避时间后重新拉起
			mp.mu.RLock()
			crashes := mp.consecutiveCrashes
			pid := mp.manifest.ID
			mp.mu.RUnlock()

			if crashes >= m.cfg.MaxConsecutiveCrashes {
				mp.mu.Lock()
				mp.state = StateCircuitOpen
				mp.wantRunning = false
				if mp.lastError == "" {
					mp.lastError = fmt.Sprintf("连续崩溃 %d 次，已触发熔断停止重启", crashes)
				}
				mp.mu.Unlock()
				m.logHost("ERROR", "plugin:"+pid, "插件连续崩溃触发熔断标红", map[string]any{
					"consecutive_crashes": crashes,
				})
				return
			}

			backoff := m.cfg.RestartBaseBackoff
			for i := 1; i < crashes; i++ {
				backoff *= 2
				if backoff > m.cfg.RestartMaxBackoff {
					backoff = m.cfg.RestartMaxBackoff
					break
				}
			}
			m.logHost("WARN", "plugin:"+pid, "插件异常退出，指数退避后重启", map[string]any{
				"backoff_ms":          backoff.Milliseconds(),
				"consecutive_crashes": crashes,
			})

			timer := time.NewTimer(backoff)
			select {
			case <-wdCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}

			var err error
			waitCh, err = m.launchOnce(wdCtx, mp)
			if err != nil {
				if wdCtx.Err() != nil {
					return
				}
				mp.mu.Lock()
				mp.consecutiveCrashes++
				mp.state = StateCrashed
				mp.lastError = err.Error()
				crashesNow := mp.consecutiveCrashes
				mp.mu.Unlock()
				m.logHost("ERROR", "plugin:"+pid, "插件重启失败", map[string]any{
					"error":               err.Error(),
					"consecutive_crashes": crashesNow,
				})
				continue
			}
		}

		// 运行期健康心跳循环
		healthTicker := time.NewTicker(m.cfg.HealthInterval)
		healthFails := 0
	monitorLoop:
		for {
			select {
			case <-wdCtx.Done():
				healthTicker.Stop()
				m.stopChildProcess(mp, waitCh)
				return

			case exitErr := <-waitCh:
				healthTicker.Stop()
				m.cleanupAfterExit(mp, exitErr)
				waitCh = nil
				break monitorLoop

			case <-healthTicker.C:
				mp.mu.RLock()
				client := mp.client
				tok := mp.token
				started := mp.startedAt
				pid := mp.manifest.ID
				mp.mu.RUnlock()

				hCtx, hCancel := context.WithTimeout(wdCtx, 2*time.Second)
				var hResp pluginsdk.HealthResponse
				err := callPluginJSON(hCtx, client, tok, http.MethodGet, "/_internal/health", nil, &hResp)
				hCancel()
				if err != nil || !hResp.OK {
					healthFails++
					m.logHost("WARN", "plugin:"+pid, "插件健康心跳检查失败", map[string]any{
						"fail_count": healthFails,
						"error":      fmt.Sprintf("%v", err),
					})
					if healthFails >= m.cfg.HealthFailThreshold {
						m.logHost("ERROR", "plugin:"+pid, "插件心跳连续超时，强杀并触发重启", nil)
						mp.mu.RLock()
						cmd := mp.cmd
						mp.mu.RUnlock()
						killProcessGroup(cmd)
						exitErr := <-waitCh
						healthTicker.Stop()
						m.cleanupAfterExit(mp, fmt.Errorf("健康心跳连续失败: %v", exitErr))
						waitCh = nil
						break monitorLoop
					}
					continue
				}
				healthFails = 0
				mp.mu.Lock()
				mp.enabled = hResp.Enabled
				if hResp.SidebarNav != nil {
					mp.sidebarNav = hResp.SidebarNav
				}
				if hResp.CronJobs != nil {
					mp.cronJobs = hResp.CronJobs
				}
				if mp.consecutiveCrashes > 0 && time.Since(started) >= m.cfg.CrashResetWindow {
					mp.consecutiveCrashes = 0
				}
				mp.mu.Unlock()
			}
		}
	}
}

func (m *Manager) cleanupAfterExit(mp *managedPlugin, exitErr error) {
	mp.mu.Lock()
	tok := mp.token
	sock := mp.socketPath
	started := mp.startedAt
	wantRunning := mp.wantRunning
	mp.cmd = nil
	mp.client = nil
	mp.token = ""
	mp.socketPath = ""
	if !wantRunning {
		mp.state = StateStopped
	} else {
		if time.Since(started) >= m.cfg.CrashResetWindow {
			mp.consecutiveCrashes = 1
		} else {
			mp.consecutiveCrashes++
		}
		if mp.consecutiveCrashes >= m.cfg.MaxConsecutiveCrashes {
			mp.state = StateCircuitOpen
		} else {
			mp.state = StateCrashed
		}
		if exitErr != nil {
			mp.lastError = exitErr.Error()
		} else {
			mp.lastError = "插件进程意外退出"
		}
	}
	mp.mu.Unlock()

	if tok != "" {
		m.unregisterPluginToken(tok)
	}
	if sock != "" {
		_ = os.Remove(sock)
	}
}

func (m *Manager) stopChildProcess(mp *managedPlugin, waitCh chan error) {
	mp.mu.RLock()
	cmd := mp.cmd
	client := mp.client
	tok := mp.token
	sock := mp.socketPath
	mp.mu.RUnlock()

	if client != nil && tok != "" {
		stopCtx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		_ = callPluginJSON(stopCtx, client, tok, http.MethodPost, "/_internal/stop", nil, nil)
		cancel()
		client.CloseIdleConnections()
	}

	if cmd != nil {
		terminateProcessGroup(cmd)
		if waitCh != nil {
			select {
			case <-waitCh:
			case <-time.After(m.cfg.StopTimeout):
				killProcessGroup(cmd)
				<-waitCh
			}
		}
	}

	mp.mu.Lock()
	mp.cmd = nil
	mp.client = nil
	mp.token = ""
	mp.socketPath = ""
	mp.state = StateStopped
	mp.mu.Unlock()

	if tok != "" {
		m.unregisterPluginToken(tok)
	}
	if sock != "" {
		_ = os.Remove(sock)
	}
}

func callPluginJSON(ctx context.Context, client *http.Client, token, method, path string, reqBody any, respOut any) error {
	if client == nil {
		return errors.New("插件客户端未就绪")
	}
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://plugin"+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set(pluginsdk.HeaderPluginToken, token)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(raw))
	}
	if respOut != nil && len(raw) > 0 {
		return json.Unmarshal(raw, respOut)
	}
	return nil
}
