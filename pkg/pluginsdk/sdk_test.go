package pluginsdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type echoPlugin struct {
	host      *pluginsdk.HostClient
	stopCount atomic.Int32
}

func (e *echoPlugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion:  pluginsdk.CurrentAPIVersion,
		Runtime:     pluginsdk.RuntimeBinary,
		ID:          "EchoDemo",
		Name:        "回显测试插件",
		Version:     "1.0.0",
		Binary:      "echo-demo",
		Permissions: []string{pluginsdk.PermKVRead, pluginsdk.PermKVWrite},
		Hooks:       []string{pluginsdk.HookAuthIntercept},
		HTTPProxy:   pluginsdk.HTTPProxySpec{Enabled: true},
	}
}

func (e *echoPlugin) Init(_ context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	e.host = host
	return &pluginsdk.InitResponse{OK: true, Enabled: true, Message: "init:" + req.PluginID}, nil
}

func (e *echoPlugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req.Action == "/ping" {
		if e.host != nil {
			_ = e.host.KVSet(ctx, "last_actor", req.Actor)
		}
		return pluginsdk.OK(map[string]any{"pong": true, "actor": req.Actor, "q": req.Query["k"]})
	}
	return nil
}

func (e *echoPlugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"path":  r.URL.Path,
		"actor": r.Header.Get(pluginsdk.HeaderActor),
		"role":  r.Header.Get(pluginsdk.HeaderRole),
	})
}

func (e *echoPlugin) OnAuthIntercept(_ context.Context, req pluginsdk.AuthInterceptRequest) (pluginsdk.HookResponse, error) {
	if req.Username == "blocked_user" {
		return pluginsdk.HookResponse{Allow: false, Reason: "命中测试黑名单", Source: "EchoDemo"}, nil
	}
	return pluginsdk.HookResponse{Allow: true}, nil
}

func (e *echoPlugin) Stop(_ context.Context) error {
	e.stopCount.Add(1)
	return nil
}

func TestManifestParseAndValidateAPIv1(t *testing.T) {
	validYAML := `
api_version: 1
runtime: binary
id: HyruleSub
name: 海拉鲁字幕大师
version: 1.2.24
min_core_version: 2.0.0
max_core_version: 2.9.9
binary: hyrulesub
permissions:
  - kv:read
  - kv:write
  - storage:read
  - storage:write
  - media:recognize
  - metadata:read
  - site:read
  - transfer:read
  - mediaserver:write
  - ui:esm
  - plugin:call:SeedCleaner
events:
  - transfer.complete
  - media.scraped
http_proxy:
  enabled: true
  max_body_mb: 128
  max_concurrency: 12
  routes:
    - prefix: /upload
      min_role: admin
    - prefix: /public
      min_role: user
exports:
  - subtitle.match
workflow_actions:
  - id: sync_sub
    name: 同步字幕
mcp_tools:
  - name: search_sub
    description: 搜索字幕
    read_only: true
requires:
  binaries:
    - ffmpeg
    - 7z
resources:
  max_memory_mb: 1024
ui:
  mode: esm
  esm_entry: ui/dist/index.mjs
  esm_css: ui/dist/style.css
  mount_protocol: mount
`
	m, err := pluginsdk.ParseManifest([]byte(validYAML))
	if err != nil {
		t.Fatalf("合法 Plugin API v1 manifest 解析失败: %v", err)
	}
	if m.StorageNamespace != "HyruleSub" {
		t.Fatalf("期望 storage_namespace 继承为 HyruleSub，实际 %q", m.StorageNamespace)
	}
	if !m.HasPermission(pluginsdk.PermStorageWrite) || !m.HasPermission("plugin:call:SeedCleaner") || m.HasPermission(pluginsdk.PermNotifySend) {
		t.Fatalf("权限判断错误: %+v", m.Permissions)
	}
	if !m.HasExport("subtitle.match") || m.HasExport("other") {
		t.Fatalf("导出动作判断错误")
	}
	if !m.SubscribesEvent(pluginsdk.EventTransferComplete) {
		t.Fatalf("事件订阅判断错误")
	}
	if ok, reason := pluginsdk.IsCoreVersionCompatible("v2.0.0-go", m.MinCoreVersion, m.MaxCoreVersion); !ok {
		t.Fatalf("v2.0.0-go 应兼容 [2.0.0, 2.9.9]，实际拒绝: %s", reason)
	}
	if ok, _ := pluginsdk.IsCoreVersionCompatible("v1.9.9-go", m.MinCoreVersion, m.MaxCoreVersion); ok {
		t.Fatalf("v1.9.9-go 不应满足 min_core_version 2.0.0")
	}
	if ok, _ := pluginsdk.IsCoreVersionCompatible("v3.0.0-go", m.MinCoreVersion, m.MaxCoreVersion); ok {
		t.Fatalf("v3.0.0-go 不应满足 max_core_version 2.9.9")
	}

	// 校验风险目录
	catalog := pluginsdk.PermissionRiskCatalog()
	if len(catalog) < 20 {
		t.Fatalf("PermissionRiskCatalog 条目不足: %d", len(catalog))
	}
	if info := pluginsdk.DescribePermission("plugin:call:SeedCleaner"); !info.HighRisk || info.RiskLevel != pluginsdk.RiskLevelHigh {
		t.Fatalf("plugin:call:* 必须标注为高危权限: %+v", info)
	}
	if info := pluginsdk.DescribePermission(pluginsdk.PermStorageWrite); !info.HighRisk {
		t.Fatalf("storage:write 必须标注为高危权限")
	}
	if info := pluginsdk.DescribePermission(pluginsdk.PermUIESM); !info.HighRisk {
		t.Fatalf("ui:esm 必须标注为高危权限")
	}

	// 非法清单必须全部拦截
	badCases := []struct {
		name string
		yaml string
	}{
		{"缺失 api_version", "id: Demo\nversion: 1.0\nbinary: demo\n"},
		{"非法 api_version=2", "api_version: 2\nid: Demo\nversion: 1.0\nbinary: demo\n"},
		{"非法 runtime", "api_version: 1\nruntime: python\nid: Demo\nversion: 1.0\nbinary: demo\n"},
		{"路径穿越 id", "api_version: 1\nid: ../evil\nversion: 1.0\nbinary: x\n"},
		{"路径穿越 binary", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: ../escape\n"},
		{"未知权限", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\npermissions:\n  - db:direct\n"},
		{"plugin:call 通配符禁止", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\npermissions:\n  - \"plugin:call:*\"\n"},
		{"esm_entry 穿越", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\nui:\n  mode: hybrid\n  esm_entry: ../../etc/passwd\n"},
		{"esm_entry 远程 URL 禁止", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\nui:\n  mode: esm\n  esm_entry: https://evil.test/x.mjs\n"},
		{"proxy max_body_mb 超 256", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\nhttp_proxy:\n  enabled: true\n  max_body_mb: 512\n"},
		{"proxy route role 非法", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\nhttp_proxy:\n  enabled: true\n  routes:\n    - prefix: /a\n      min_role: guest\n"},
		{"二进制依赖名含斜杠", "api_version: 1\nid: Demo\nversion: 1.0\nbinary: demo\nrequires:\n  binaries:\n    - /bin/sh\n"},
	}
	for _, tc := range badCases {
		if _, err := pluginsdk.ParseManifest([]byte(tc.yaml)); err == nil {
			t.Errorf("用例 [%s] 预期校验失败，但实际通过", tc.name)
		}
	}
}

func TestSemverCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v2.0.0-go", "2.0.0", 0},
		{"v2.0.0-go", "v2.0.0", 0},
		{"v2.0.0-alpha.1", "2.0.0", -1},
		{"v2.0.0-alpha.1", "v2.0.0-beta.1", -1},
		{"2.1.0", "v2.0.9-go", 1},
		{"v2.0", "2.0.0", 0},
	}
	for _, tc := range cases {
		got, err := pluginsdk.CompareSemver(tc.a, tc.b)
		if err != nil {
			t.Fatalf("CompareSemver(%q, %q) 失败: %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestServeParentWatchStdinEOFAndNoWatchDevNull(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-sdk-stdin-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// 1. 不设 MP_PARENT_WATCH 时，即使 stdin 为空（立即 EOF，等同 /dev/null）插件也不能退出
	sock1 := filepath.Join(tmpDir, "nowatch.sock")
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() {
		done1 <- pluginsdk.ServeWithOptions(ctx1, pluginsdk.ServeOptions{
			PluginID:     "EchoDemo",
			PluginSocket: sock1,
			HostToken:    "tok1",
			ParentWatch:  "", // 未开启
			Stdin:        bytes.NewReader(nil),
		}, &echoPlugin{})
	}()

	select {
	case err := <-done1:
		t.Fatalf("未设置 MP_PARENT_WATCH 时 stdin EOF 不应导致插件退出: %v", err)
	case <-time.After(300 * time.Millisecond):
		// 仍稳定运行
	}
	cancel1()
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel1 后插件未退出")
	}

	// 2. 设置 MP_PARENT_WATCH=stdin 时，关闭 pipe 写端后插件必须在 ≤ 1 秒内优雅退出
	sock2 := filepath.Join(tmpDir, "watch.sock")
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()

	plug2 := &echoPlugin{}
	done2 := make(chan error, 1)
	go func() {
		done2 <- pluginsdk.ServeWithOptions(context.Background(), pluginsdk.ServeOptions{
			PluginID:     "EchoDemo",
			PluginSocket: sock2,
			HostToken:    "tok2",
			ParentWatch:  "stdin",
			Stdin:        pr,
		}, plug2)
	}()

	// 等待 socket 创建就绪
	for i := 0; i < 40; i++ {
		if _, err := os.Stat(sock2); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	t0 := time.Now()
	_ = pw.Close()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("stdin EOF 退出报错: %v", err)
		}
		if elapsed := time.Since(t0); elapsed > time.Second {
			t.Fatalf("stdin EOF 退出耗时超过 1s: %v", elapsed)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("关闭 stdin 写端后插件未在 1s 内退出")
	}
	if plug2.stopCount.Load() != 1 {
		t.Fatalf("期望 Stop 被调用 1 次，实际 %d", plug2.stopCount.Load())
	}
}

func TestServeUnixSocketAndHostClientV1RoundTrip(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-sdk-test-")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	hostSock := filepath.Join(tmpDir, "host.sock")
	pluginSock := filepath.Join(tmpDir, "plugin.sock")
	token := "scoped-secret-token-123"

	// 模拟宿主 /host/v1/* UDS 服务接收 KVSet
	kvStore := map[string]any{}
	hostLn, err := net.Listen("unix", hostSock)
	if err != nil {
		t.Fatalf("监听模拟宿主 socket 失败: %v", err)
	}
	defer hostLn.Close()
	hostMux := http.NewServeMux()
	hostMux.HandleFunc("/host/v1/kv/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(pluginsdk.HeaderPluginToken) != token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/host/v1/kv/")
		if r.Method == http.MethodPut {
			var body struct {
				Value any `json:"value"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			kvStore[key] = body.Value
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		val, found := kvStore[key]
		_ = json.NewEncoder(w).Encode(map[string]any{"found": found, "value": val})
	})
	hostSrv := &http.Server{Handler: hostMux}
	go func() { _ = hostSrv.Serve(hostLn) }()
	defer hostSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	plug := &echoPlugin{}
	done := make(chan error, 1)
	go func() {
		done <- pluginsdk.ServeWithOptions(ctx, pluginsdk.ServeOptions{
			PluginID:     "EchoDemo",
			PluginSocket: pluginSock,
			HostSocket:   hostSock,
			HostToken:    token,
		}, plug)
	}()

	// 等待 socket 就绪
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", pluginSock)
			},
		},
		Timeout: 3 * time.Second,
	}
	ready := false
	for i := 0; i < 40; i++ {
		req, _ := http.NewRequest(http.MethodGet, "http://plugin/_internal/health", nil)
		req.Header.Set(pluginsdk.HeaderPluginToken, token)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("插件服务端未在预期时间内就绪")
	}

	// 1. 错误 Token 必须被拒
	badReq, _ := http.NewRequest(http.MethodGet, "http://plugin/_internal/health", nil)
	badReq.Header.Set(pluginsdk.HeaderPluginToken, "wrong")
	badResp, err := client.Do(badReq)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	_, _ = io.Copy(io.Discard, badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("期望 401，实际 %d", badResp.StatusCode)
	}

	// 2. Init
	initReq, _ := http.NewRequest(http.MethodPost, "http://plugin/_internal/init", strings.NewReader(`{"plugin_id":"EchoDemo"}`))
	initReq.Header.Set(pluginsdk.HeaderPluginToken, token)
	initResp, err := client.Do(initReq)
	if err != nil || initResp.StatusCode != http.StatusOK {
		t.Fatalf("init 失败: %v", err)
	}
	_, _ = io.Copy(io.Discard, initResp.Body)
	initResp.Body.Close()

	// 3. Action 转发 + 回写宿主 /host/v1/kv
	actReq, _ := http.NewRequest(http.MethodGet, "http://plugin/action/ping?k=v1", nil)
	actReq.Header.Set(pluginsdk.HeaderPluginToken, token)
	actReq.Header.Set(pluginsdk.HeaderActor, "admin")
	actResp, err := client.Do(actReq)
	if err != nil || actResp.StatusCode != http.StatusOK {
		t.Fatalf("action 调用失败: %v", err)
	}
	var apiRes pluginsdk.APIResponse
	_ = json.NewDecoder(actResp.Body).Decode(&apiRes)
	actResp.Body.Close()
	if !apiRes.Success {
		t.Fatalf("action 响应失败: %+v", apiRes)
	}
	if kvStore["last_actor"] != "admin" {
		t.Fatalf("宿主 /host/v1/kv 未写入，当前: %+v", kvStore)
	}

	// 4. /_proxy/* 透明代理入口验证（使用 X-MP-Plugin-Token）
	proxyReq, _ := http.NewRequest(http.MethodGet, "http://plugin/_proxy/upload/status", nil)
	proxyReq.Header.Set(pluginsdk.HeaderMPPluginToken, token)
	proxyReq.Header.Set(pluginsdk.HeaderActor, "alice")
	proxyReq.Header.Set(pluginsdk.HeaderRole, "user")
	proxyResp, err := client.Do(proxyReq)
	if err != nil || proxyResp.StatusCode != http.StatusOK {
		t.Fatalf("/_proxy 调用失败: err=%v", err)
	}
	var proxyMap map[string]any
	_ = json.NewDecoder(proxyResp.Body).Decode(&proxyMap)
	proxyResp.Body.Close()
	if proxyMap["path"] != "/upload/status" || proxyMap["actor"] != "alice" || proxyMap["role"] != "user" {
		t.Fatalf("/_proxy 透传异常: %+v", proxyMap)
	}

	// 5. AuthHook 超管强制放行 & 黑名单拦截
	authReq, _ := http.NewRequest(http.MethodPost, "http://plugin/_internal/hook/auth", strings.NewReader(`{"username":"blocked_user","is_superuser":true}`))
	authReq.Header.Set(pluginsdk.HeaderPluginToken, token)
	authResp, err := client.Do(authReq)
	if err != nil {
		t.Fatalf("hook 失败: %v", err)
	}
	var hookRes pluginsdk.HookResponse
	_ = json.NewDecoder(authResp.Body).Decode(&hookRes)
	authResp.Body.Close()
	if !hookRes.Allow {
		t.Fatalf("超管必须无条件放行")
	}

	authReq2, _ := http.NewRequest(http.MethodPost, "http://plugin/_internal/hook/auth", strings.NewReader(`{"username":"blocked_user","is_superuser":false}`))
	authReq2.Header.Set(pluginsdk.HeaderPluginToken, token)
	authResp2, _ := client.Do(authReq2)
	var hookRes2 pluginsdk.HookResponse
	_ = json.NewDecoder(authResp2.Body).Decode(&hookRes2)
	authResp2.Body.Close()
	if hookRes2.Allow {
		t.Fatalf("预期 blocked_user 被拦截")
	}

	// 6. Stop 优雅退出且 Stop 回调严格仅执行一次
	stopReq, _ := http.NewRequest(http.MethodPost, "http://plugin/_internal/stop", nil)
	stopReq.Header.Set(pluginsdk.HeaderPluginToken, token)
	stopResp, err := client.Do(stopReq)
	if err != nil {
		t.Fatalf("stop 失败: %v", err)
	}
	if !stopResp.Close {
		t.Errorf("期望 /_internal/stop 响应带 Connection: close (resp.Close=true)，实际 resp.Close=false")
	}
	_, _ = io.Copy(io.Discard, stopResp.Body)
	stopResp.Body.Close()
	client.CloseIdleConnections()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve 退出报错: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Serve 未在超时内优雅退出")
	}
	if got := plug.stopCount.Load(); got != 1 {
		t.Fatalf("期望 Plugin.Stop 仅调用 1 次，实际 %d 次", got)
	}
}
