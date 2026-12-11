package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// CheckResult 表示一致性测试套件中单个验收项的执行结果。
type CheckResult struct {
	Name      string `json:"name"`
	Passed    bool   `json:"passed"`
	Skipped   bool   `json:"skipped,omitempty"`
	Message   string `json:"message,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

// Report 汇总插件一致性验收结果、解析后的清单与权限风险报告（供 mp-neo plugin validate 与 go test 复用）。
type Report struct {
	PluginDir       string                         `json:"plugin_dir"`
	Manifest        *pluginsdk.Manifest            `json:"manifest,omitempty"`
	PermissionRisks []pluginsdk.PermissionRiskInfo `json:"permission_risks,omitempty"`
	Checks          []CheckResult                  `json:"checks"`
	Passed          bool                           `json:"passed"`
}

// Options 控制一致性验证行为。
type Options struct {
	CoreVersion  string        // 校验 min/max_core_version 用的目标核心版本，默认 "v2.0.0-go"
	StartTimeout time.Duration // 插件启动与握手等待上限，默认 8s
	SkipProcess  bool          // 为 true 时仅做静态 manifest 与文件检查，不拉起二进制
	ProxyPath    string        // 可选自定义代理探测路径（默认 "/ping"，未返回 5xx 且拒绝错误 token 即视为代理通路健康）
}

// Run 对指定插件目录执行完整 Plugin API v1 一致性测试：
// 清单校验 -> 核心版本兼容 -> 二进制存在性 -> 真实拉起插件进程 -> 错误 Token 401 ->
// /_internal/health -> /_internal/init -> /_internal/ui-schema -> 可选 /_proxy/ -> 可选 /_internal/event -> stdin EOF ≤1s 退出。
func Run(ctx context.Context, pluginDir string, opts Options) (*Report, error) {
	if opts.CoreVersion == "" {
		opts.CoreVersion = "v2.0.0-go"
	}
	if opts.StartTimeout <= 0 {
		opts.StartTimeout = 8 * time.Second
	}

	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		return nil, fmt.Errorf("定位插件目录失败: %w", err)
	}
	report := &Report{
		PluginDir: absDir,
		Passed:    true,
	}
	record := func(name string, passed, skipped bool, msg string, started time.Time) {
		report.Checks = append(report.Checks, CheckResult{
			Name:      name,
			Passed:    passed,
			Skipped:   skipped,
			Message:   msg,
			ElapsedMS: time.Since(started).Milliseconds(),
		})
		if !passed && !skipped {
			report.Passed = false
		}
	}

	// 1. 解析并校验 manifest.yaml
	t0 := time.Now()
	manifestPath := filepath.Join(absDir, "manifest.yaml")
	manifest, err := pluginsdk.LoadManifestFile(manifestPath)
	if err != nil {
		record("manifest_validate", false, false, err.Error(), t0)
		return report, nil
	}
	report.Manifest = manifest
	report.PermissionRisks = pluginsdk.DescribePermissions(manifest.Permissions)
	record("manifest_validate", true, false, fmt.Sprintf("id=%s version=%s api_version=%d", manifest.ID, manifest.Version, manifest.APIVersion), t0)

	// 2. 校验核心版本兼容性
	t0 = time.Now()
	compat, reason := pluginsdk.IsCoreVersionCompatible(opts.CoreVersion, manifest.MinCoreVersion, manifest.MaxCoreVersion)
	if !compat {
		record("core_version_compat", false, false, reason, t0)
		return report, nil
	}
	record("core_version_compat", true, false, fmt.Sprintf("兼容宿主版本 %s", opts.CoreVersion), t0)

	// 3. 校验二进制及声明的 ESM/CSS 资产存在
	t0 = time.Now()
	binPath := filepath.Join(absDir, filepath.FromSlash(manifest.Binary))
	info, err := os.Stat(binPath)
	if err != nil || info.IsDir() {
		record("binary_present", false, false, fmt.Sprintf("插件二进制不存在或不可用: %s", binPath), t0)
		return report, nil
	}
	if manifest.UI.ESMEntry != "" {
		esmPath := filepath.Join(absDir, filepath.FromSlash(manifest.UI.ESMEntry))
		if st, sErr := os.Stat(esmPath); sErr != nil || st.IsDir() {
			record("ui_assets_present", false, false, fmt.Sprintf("声明的 ui.esm_entry 缺失: %s", manifest.UI.ESMEntry), t0)
			return report, nil
		}
	}
	if manifest.UI.ESMCSS != "" {
		cssPath := filepath.Join(absDir, filepath.FromSlash(manifest.UI.ESMCSS))
		if st, sErr := os.Stat(cssPath); sErr != nil || st.IsDir() {
			record("ui_assets_present", false, false, fmt.Sprintf("声明的 ui.esm_css 缺失: %s", manifest.UI.ESMCSS), t0)
			return report, nil
		}
	}
	record("binary_present", true, false, binPath, t0)

	if opts.SkipProcess {
		record("process_conformance", true, true, "已跳过子进程运行态校验", time.Now())
		return report, nil
	}

	// 4. 启动伪造宿主 UDS + 真实拉起插件进程
	tmpRunDir, err := os.MkdirTemp("/tmp", "mp-conf-")
	if err != nil {
		return nil, fmt.Errorf("创建临时运行目录失败: %w", err)
	}
	defer os.RemoveAll(tmpRunDir)

	hostSock := filepath.Join(tmpRunDir, "host.sock")
	pluginSock := filepath.Join(tmpRunDir, "plugin.sock")
	dataDir := filepath.Join(tmpRunDir, "data")
	tempDir := filepath.Join(tmpRunDir, "tmp")
	_ = os.MkdirAll(dataDir, 0o700)
	_ = os.MkdirAll(tempDir, 0o700)

	tokBuf := make([]byte, 16)
	_, _ = rand.Read(tokBuf)
	token := hex.EncodeToString(tokBuf)

	hostLn, err := net.Listen("unix", hostSock)
	if err != nil {
		return nil, fmt.Errorf("启动模拟宿主 UDS 失败: %w", err)
	}
	defer hostLn.Close()

	hostSrv := &http.Server{Handler: newMockHostBridgeHandler(token)}
	go func() { _ = hostSrv.Serve(hostLn) }()
	defer hostSrv.Close()

	cmd := exec.Command(binPath)
	cmd.Dir = absDir
	cmd.Env = append(os.Environ(),
		pluginsdk.EnvPluginID+"="+manifest.ID,
		pluginsdk.EnvPluginSocket+"="+pluginSock,
		pluginsdk.EnvHostSocket+"="+hostSock,
		pluginsdk.EnvHostToken+"="+token,
		pluginsdk.EnvPluginDir+"="+absDir,
		pluginsdk.EnvPluginDataDir+"="+dataDir,
		pluginsdk.EnvPluginTempDir+"="+tempDir,
		pluginsdk.EnvCoreVersion+"="+opts.CoreVersion,
		pluginsdk.EnvParentWatch+"=stdin",
	)
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 stdin pipe 失败: %w", err)
	}
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	if err := cmd.Start(); err != nil {
		record("process_start", false, false, fmt.Sprintf("拉起插件失败: %v", err), time.Now())
		return report, nil
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	ensureKilled := func() {
		_ = stdinPipe.Close()
		select {
		case <-waitCh:
		case <-time.After(1200 * time.Millisecond):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-waitCh
		}
	}

	client := newUnixClient(pluginSock, 5*time.Second)

	// 5. 健康检查握手 /_internal/health
	t0 = time.Now()
	deadline := time.NewTimer(opts.StartTimeout)
	ticker := time.NewTicker(30 * time.Millisecond)
	var healthResp pluginsdk.HealthResponse
	handshakeOK := false
waitHealth:
	for !handshakeOK {
		select {
		case exitErr := <-waitCh:
			deadline.Stop()
			ticker.Stop()
			record("health_handshake", false, false, fmt.Sprintf("插件在握手前提前退出: %v | output=%s", exitErr, truncateStr(outBuf.String(), 400)), t0)
			return report, nil
		case <-ctx.Done():
			deadline.Stop()
			ticker.Stop()
			ensureKilled()
			return report, ctx.Err()
		case <-deadline.C:
			deadline.Stop()
			ticker.Stop()
			ensureKilled()
			record("health_handshake", false, false, fmt.Sprintf("等待 /_internal/health 超时 (%s) | output=%s", opts.StartTimeout, truncateStr(outBuf.String(), 400)), t0)
			return report, nil
		case <-ticker.C:
			hCtx, hCancel := context.WithTimeout(ctx, 500*time.Millisecond)
			status, raw, err := doPluginReq(hCtx, client, token, http.MethodGet, "/_internal/health", nil)
			hCancel()
			if err == nil && status == http.StatusOK && json.Unmarshal(raw, &healthResp) == nil && healthResp.OK {
				handshakeOK = true
				break waitHealth
			}
		}
	}
	deadline.Stop()
	ticker.Stop()
	record("health_handshake", true, false, fmt.Sprintf("plugin_id=%s version=%s", healthResp.PluginID, healthResp.Version), t0)

	// 6. 校验非法 Token 返回 401
	t0 = time.Now()
	badStatus, _, badErr := doPluginReq(ctx, client, "invalid-token", http.MethodGet, "/_internal/health", nil)
	if badErr != nil || badStatus != http.StatusUnauthorized {
		record("token_auth_guard", false, false, fmt.Sprintf("非法令牌期望返回 401，实际 status=%d err=%v", badStatus, badErr), t0)
	} else {
		record("token_auth_guard", true, false, "错误令牌被 401 拒绝", t0)
	}

	// 7. /_internal/init 握手
	t0 = time.Now()
	initBody, _ := json.Marshal(pluginsdk.InitRequest{
		PluginID:         manifest.ID,
		StorageNamespace: manifest.StorageNamespace,
		Superuser:        "admin",
		CoreVersion:      opts.CoreVersion,
		DataDir:          dataDir,
		TempDir:          tempDir,
		Config:           map[string]any{},
	})
	initStatus, initRaw, initErr := doPluginReq(ctx, client, token, http.MethodPost, "/_internal/init", initBody)
	var initResp pluginsdk.InitResponse
	if initErr != nil || initStatus != http.StatusOK || json.Unmarshal(initRaw, &initResp) != nil || !initResp.OK {
		record("init_handshake", false, false, fmt.Sprintf("init 失败: status=%d err=%v body=%s", initStatus, initErr, truncateStr(string(initRaw), 300)), t0)
	} else {
		record("init_handshake", true, false, fmt.Sprintf("ok=true enabled=%v", initResp.Enabled), t0)
	}

	// 8. /_internal/ui-schema 校验
	t0 = time.Now()
	uiStatus, uiRaw, uiErr := doPluginReq(ctx, client, token, http.MethodGet, "/_internal/ui-schema", nil)
	var uiMap map[string]any
	if uiErr != nil || uiStatus != http.StatusOK || json.Unmarshal(uiRaw, &uiMap) != nil {
		record("ui_schema", false, false, fmt.Sprintf("ui-schema 响应异常: status=%d err=%v", uiStatus, uiErr), t0)
	} else {
		record("ui_schema", true, false, "返回合法 JSON Schema", t0)
	}

	// 9. 若启用 http_proxy，检验 /_proxy/ 通路与鉴权
	t0 = time.Now()
	if manifest.HTTPProxy.Enabled {
		probePath := opts.ProxyPath
		if probePath == "" {
			probePath = "/ping"
		}
		if !strings.HasPrefix(probePath, "/") {
			probePath = "/" + probePath
		}
		pBadStatus, _, pBadErr := doPluginReq(ctx, client, "wrong-token", http.MethodGet, "/_proxy"+probePath, nil)
		pStatus, pRaw, pErr := doPluginReq(ctx, client, token, http.MethodGet, "/_proxy"+probePath, nil)
		if pBadErr != nil || pBadStatus != http.StatusUnauthorized {
			record("http_proxy", false, false, fmt.Sprintf("/_proxy%s 未拦截非法令牌: status=%d err=%v", probePath, pBadStatus, pBadErr), t0)
		} else if pErr != nil || pStatus >= 500 {
			record("http_proxy", false, false, fmt.Sprintf("/_proxy%s 响应异常: status=%d err=%v body=%s", probePath, pStatus, pErr, truncateStr(string(pRaw), 200)), t0)
		} else if pStatus == http.StatusNotFound && strings.Contains(string(pRaw), "未实现 HTTP 透明代理") {
			record("http_proxy", false, false, "manifest 启用了 http_proxy.enabled 但插件未实现 HTTPProxyPlugin (/_proxy/*)", t0)
		} else {
			record("http_proxy", true, false, fmt.Sprintf("/_proxy%s 响应 status=%d", probePath, pStatus), t0)
		}
	} else {
		record("http_proxy", true, true, "未启用 http_proxy，跳过", t0)
	}

	// 10. 若订阅了异步事件，检验 /_internal/event 接收
	t0 = time.Now()
	if len(manifest.Events) > 0 {
		evPayload, _ := json.Marshal(pluginsdk.PluginEvent{
			Seq:        1,
			ID:         "conformance-ev-1",
			Type:       manifest.Events[0],
			PrimaryKey: "0",
			Source:     "conformance",
			Timestamp:  time.Now().UTC(),
			Payload:    map[string]any{"conformance": true},
		})
		evStatus, evRaw, evErr := doPluginReq(ctx, client, token, http.MethodPost, "/_internal/event", evPayload)
		if evErr != nil || evStatus != http.StatusOK {
			record("event_receive", false, false, fmt.Sprintf("事件 %s 接收失败: status=%d err=%v body=%s", manifest.Events[0], evStatus, evErr, truncateStr(string(evRaw), 200)), t0)
		} else {
			record("event_receive", true, false, fmt.Sprintf("成功接收事件 %s", manifest.Events[0]), t0)
		}
	} else {
		record("event_receive", true, true, "未声明 events，跳过", t0)
	}

	// 11. 检验 stdin EOF 退出（关闭 stdin pipe 后 ≤ 1.5s 自动退出，验证 MP_PARENT_WATCH=stdin 孤儿保护）
	t0 = time.Now()
	_ = stdinPipe.Close()
	select {
	case <-waitCh:
		elapsed := time.Since(t0)
		if elapsed > 1500*time.Millisecond {
			record("stdin_eof_exit", false, false, fmt.Sprintf("stdin EOF 退出耗时过长: %s", elapsed), t0)
		} else {
			record("stdin_eof_exit", true, false, fmt.Sprintf("stdin EOF 后 %dms 内优雅退出", elapsed.Milliseconds()), t0)
		}
	case <-time.After(1500 * time.Millisecond):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-waitCh
		record("stdin_eof_exit", false, false, "关闭 stdin 后超过 1.5s 未退出（未正确响应 MP_PARENT_WATCH=stdin）", t0)
	}

	return report, nil
}

// Assert 供第三方插件在 go test 中一行调用验证自身符合 MoviePilot Plugin API v1 规范。
func Assert(t testing.TB, pluginDir string, opts Options) *Report {
	t.Helper()
	report, err := Run(context.Background(), pluginDir, opts)
	if err != nil {
		t.Fatalf("插件一致性测试执行出错: %v", err)
	}
	for _, c := range report.Checks {
		if !c.Passed && !c.Skipped {
			t.Errorf("[FAIL] %s: %s", c.Name, c.Message)
		}
	}
	if !report.Passed {
		t.Fatalf("插件 %s 未通过 Plugin API v1 一致性验证", pluginDir)
	}
	return report
}

func newUnixClient(sockPath string, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
		Timeout: timeout,
	}
}

func doPluginReq(ctx context.Context, client *http.Client, token, method, path string, body []byte) (int, []byte, error) {
	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://plugin"+path, r)
	if err != nil {
		return 0, nil, err
	}
	if token != "" {
		req.Header.Set(pluginsdk.HeaderPluginToken, token)
		req.Header.Set(pluginsdk.HeaderMPPluginToken, token)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil && !errors.Is(err, io.EOF) {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

func newMockHostBridgeHandler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/", func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get(pluginsdk.HeaderPluginToken)
		if tok == "" {
			tok = r.Header.Get(pluginsdk.HeaderMPPluginToken)
		}
		if tok != token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch {
		case strings.HasPrefix(r.URL.Path, "/host/v1/kv/"):
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"found":false,"value":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.URL.Path == "/host/v1/config":
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true}`))
		case r.URL.Path == "/host/v1/directories":
			_, _ = w.Write([]byte(`{"directories":[]}`))
		case r.URL.Path == "/host/v1/sites":
			_, _ = w.Write([]byte(`{"sites":[]}`))
		case r.URL.Path == "/host/v1/transfer/history":
			_, _ = w.Write([]byte(`{"items":[],"last_id":0,"has_more":false}`))
		default:
			_, _ = w.Write([]byte(`{"success":true}`))
		}
	})
	return mux
}

func truncateStr(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
