package pluginsdk_test

import (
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
		ID:          "EchoDemo",
		Name:        "回显测试插件",
		Version:     "1.0.0",
		Binary:      "echo-demo",
		Permissions: []string{pluginsdk.PermKVRead, pluginsdk.PermKVWrite},
		Hooks:       []string{pluginsdk.HookAuthIntercept},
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

func TestManifestParseAndValidate(t *testing.T) {
	validYAML := `
id: SeedCleaner
name: 保种删种管家
version: 1.2.0
binary: seedcleaner
permissions:
  - kv:read
  - kv:write
  - transfer:read
hooks:
  - auth.intercept
ui:
  mode: hybrid
  esm_entry: ui/dist/index.mjs
`
	m, err := pluginsdk.ParseManifest([]byte(validYAML))
	if err != nil {
		t.Fatalf("合法 manifest 解析失败: %v", err)
	}
	if m.StorageNamespace != "SeedCleaner" {
		t.Fatalf("期望 storage_namespace 继承为 SeedCleaner，实际 %q", m.StorageNamespace)
	}
	if !m.HasPermission(pluginsdk.PermTransferRead) || m.HasPermission(pluginsdk.PermNotifySend) {
		t.Fatalf("权限判断错误")
	}

	// 非法权限 / 路径穿越必须拦截
	badCases := []string{
		"id: ../evil\nversion: 1.0\nbinary: x\n",
		"id: Demo\nversion: 1.0\nbinary: ../escape\n",
		"id: Demo\nversion: 1.0\nbinary: demo\npermissions:\n  - db:direct\n",
		"id: Demo\nversion: 1.0\nbinary: demo\nui:\n  mode: hybrid\n  esm_entry: ../../etc/passwd\n",
	}
	for i, tc := range badCases {
		if _, err := pluginsdk.ParseManifest([]byte(tc)); err == nil {
			t.Errorf("用例 #%d 预期校验失败，但实际通过", i)
		}
	}
}

func TestServeUnixSocketAndHostClientRoundTrip(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-sdk-test-")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	hostSock := filepath.Join(tmpDir, "host.sock")
	pluginSock := filepath.Join(tmpDir, "plugin.sock")
	token := "scoped-secret-token-123"

	// 模拟宿主 UDS 服务接收 KVSet
	kvStore := map[string]any{}
	hostLn, err := net.Listen("unix", hostSock)
	if err != nil {
		t.Fatalf("监听模拟宿主 socket 失败: %v", err)
	}
	defer hostLn.Close()
	hostMux := http.NewServeMux()
	hostMux.HandleFunc("/host/kv/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(pluginsdk.HeaderPluginToken) != token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/host/kv/")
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

	// 3. Action 转发 + 回写宿主 KV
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
		t.Fatalf("宿主 KV 未写入，当前: %+v", kvStore)
	}

	// 4. AuthHook 超管强制放行 & 黑名单拦截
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

	// 5. Stop 优雅退出且 Stop 回调严格仅执行一次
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
