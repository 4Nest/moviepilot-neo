package pluginhost_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// buildTempGoPlugin 临时编译一段外挂插件源码（仅依赖 pkg/pluginsdk）至目标路径。
func buildTempGoPlugin(t *testing.T, repoRoot, srcCode, outPath string) {
	t.Helper()
	srcDir := t.TempDir()
	mainFile := filepath.Join(srcDir, "main.go")
	if err := os.WriteFile(mainFile, []byte(srcCode), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outPath, mainFile)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("编译临时测试插件失败: %v\n%s", err, string(out))
	}
}

func TestPhaseA_Kill9OrphanExitAndNoWatchDevNull(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	// 1. 编译一个最小真实插件二进制
	pluginBin := filepath.Join(t.TempDir(), "tinyplug")
	pluginSrc := `package main

import (
	"context"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type tiny struct{}
func (tiny) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{APIVersion: 1, Runtime: "binary", ID: "TinyPlug", Version: "1.0.0", Binary: "tinyplug"}
}
func (tiny) Init(_ context.Context, _ *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}
func (tiny) HandleAction(_ context.Context, _ *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	return pluginsdk.OK(nil)
}
func (tiny) Stop(_ context.Context) error { return nil }
func main() { _ = pluginsdk.Serve(tiny{}) }
`
	buildTempGoPlugin(t, repoRoot, pluginSrc, pluginBin)

	// 2. 验证：不设 MP_PARENT_WATCH 时，stdin 为 /dev/null 插件不退出
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()

	sockNoWatch := filepath.Join("/tmp", fmt.Sprintf("mp-nowatch-%d.sock", time.Now().UnixNano()))
	defer os.Remove(sockNoWatch)

	cmdNoWatch := exec.Command(pluginBin)
	cmdNoWatch.Stdin = devNull
	cmdNoWatch.Env = append(os.Environ(),
		pluginsdk.EnvPluginID+"=TinyPlug",
		pluginsdk.EnvPluginSocket+"="+sockNoWatch,
		pluginsdk.EnvHostToken+"=tok",
	)
	if err := cmdNoWatch.Start(); err != nil {
		t.Fatalf("启动无 watch 插件失败: %v", err)
	}
	noWatchDone := make(chan error, 1)
	go func() { noWatchDone <- cmdNoWatch.Wait() }()

	select {
	case exitErr := <-noWatchDone:
		t.Fatalf("未设置 MP_PARENT_WATCH 时，stdin=/dev/null 插件竟提前退出: %v", exitErr)
	case <-time.After(400 * time.Millisecond):
		// 仍在稳定运行
	}
	_ = cmdNoWatch.Process.Kill()
	<-noWatchDone

	// 3. 验证：模拟宿主被 kill -9 后，持有 MP_PARENT_WATCH=stdin 的真实插件进程在 ≤ 1 秒内自动退出
	fakeHostBin := filepath.Join(t.TempDir(), "fakehost")
	fakeHostSrc := `package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"
)

func main() {
	cmd := exec.Command(os.Args[1])
	cmd.Env = append(os.Environ(),
		"MP_PLUGIN_ID=TinyPlug",
		"MP_PLUGIN_SOCKET="+os.Args[2],
		"MP_HOST_TOKEN=tok",
		"MP_PARENT_WATCH=stdin",
	)
	pipe, err := cmd.StdinPipe()
	if err != nil {
		panic(err)
	}
	defer pipe.Close()
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	fmt.Printf("%d\n", cmd.Process.Pid)
	// 保持宿主存活等待被测试进程 kill -9
	time.Sleep(60 * time.Second)
}
`
	buildTempGoPlugin(t, repoRoot, fakeHostSrc, fakeHostBin)

	sockKill9 := filepath.Join("/tmp", fmt.Sprintf("mp-kill9-%d.sock", time.Now().UnixNano()))
	defer os.Remove(sockKill9)

	hostCmd := exec.Command(fakeHostBin, pluginBin, sockKill9)
	stdout, err := hostCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := hostCmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if hostCmd.Process != nil {
			_ = hostCmd.Process.Kill()
		}
	}()

	// 读取子进程打印的插件 PID
	var pidLine bytes.Buffer
	buf := make([]byte, 1)
	for {
		n, rErr := stdout.Read(buf)
		if n > 0 {
			if buf[0] == '\n' {
				break
			}
			pidLine.WriteByte(buf[0])
		}
		if rErr != nil {
			break
		}
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(pidLine.String()))
	if err != nil || childPID <= 1 {
		t.Fatalf("未读取到有效插件 PID: %q (%v)", pidLine.String(), err)
	}

	// 等待插件 socket 就绪确认已进入 Serve 主循环
	for i := 0; i < 40; i++ {
		if _, err := os.Stat(sockKill9); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 对模拟宿主发起 SIGKILL (kill -9)
	t0 := time.Now()
	if err := syscall.Kill(hostCmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL 宿主失败: %v", err)
	}
	_ = hostCmd.Wait()

	// 轮询验证插件子进程在 ≤ 1 秒内彻底退出
	exited := false
	for time.Since(t0) <= 1200*time.Millisecond {
		if err := syscall.Kill(childPID, 0); err != nil {
			exited = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	elapsed := time.Since(t0)
	if !exited {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("宿主被 kill -9 后，插件子进程 (pid=%d) 超过 1 秒仍未退出", childPID)
	}
	if elapsed > time.Second {
		t.Fatalf("宿主被 kill -9 后，插件退出耗时过长: %v（期望 ≤ 1s）", elapsed)
	}
}

func TestPhaseA_ReaperCleansOrphanProcessGroupWithGrandchildAndAvoidsWrongExe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	// 编译一个会派生孙进程（sleep 30）的残留进程模拟器（忽略 stdin，模拟非 Go SDK 插件）
	spawnerBin := filepath.Join(t.TempDir(), "orphan-spawner")
	spawnerSrc := `package main

import (
	"fmt"
	"os/exec"
	"time"
)

func main() {
	sub := exec.Command("sleep", "30")
	if err := sub.Start(); err != nil {
		panic(err)
	}
	fmt.Printf("%d\n", sub.Process.Pid)
	time.Sleep(30 * time.Second)
}
`
	buildTempGoPlugin(t, repoRoot, spawnerSrc, spawnerBin)

	cmd := exec.Command(spawnerBin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()

	var line bytes.Buffer
	b := make([]byte, 1)
	for {
		n, rErr := stdout.Read(b)
		if n > 0 {
			if b[0] == '\n' {
				break
			}
			line.WriteByte(b[0])
		}
		if rErr != nil {
			break
		}
	}
	grandchildPID, err := strconv.Atoi(strings.TrimSpace(line.String()))
	if err != nil || grandchildPID <= 1 {
		t.Fatalf("获取孙进程 PID 失败: %q", line.String())
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}()

	// 另起一个无关进程（sleep 30），构造一个 exe_path 不匹配的假 pidfile，验证绝不误杀！
	innocent := exec.Command("sleep", "30")
	innocent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := innocent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = innocent.Process.Kill()
		_ = innocent.Wait()
	}()

	runDir := t.TempDir()
	pidDir := filepath.Join(runDir, "pids")
	if err := os.MkdirAll(pidDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. 合法残留 pidfile（指向真实 spawnerBin）
	realBin, _ := filepath.EvalSymlinks(spawnerBin)
	if realBin == "" {
		realBin = spawnerBin
	}
	rec1, _ := json.Marshal(map[string]any{
		"plugin_id": "OrphanDemo",
		"pid":       cmd.Process.Pid,
		"pgid":      cmd.Process.Pid,
		"exe_path":  realBin,
	})
	if err := os.WriteFile(filepath.Join(pidDir, "OrphanDemo.json"), rec1, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. PID 复用/不匹配 exe_path 的假 pidfile（指向 innocent 但 exe_path 写错）
	rec2, _ := json.Marshal(map[string]any{
		"plugin_id": "WrongExeDemo",
		"pid":       innocent.Process.Pid,
		"pgid":      innocent.Process.Pid,
		"exe_path":  "/nonexistent/totally-different-binary",
	})
	if err := os.WriteFile(filepath.Join(pidDir, "WrongExeDemo.json"), rec2, 0o600); err != nil {
		t.Fatal(err)
	}

	// 创建新 Manager（自动触发启动时孤儿进程组回收）
	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir: t.TempDir(),
		RunDir:     runDir,
	}, pluginhost.Capabilities{})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())

	// 等待 spawner 主进程回收完成
	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("残留主进程未被 reaper 回收")
	}

	// 验证孙进程也已被进程组信号消灭
	grandAlive := false
	for i := 0; i < 20; i++ {
		if err := syscall.Kill(grandchildPID, 0); err != nil {
			grandAlive = false
			break
		}
		grandAlive = true
		time.Sleep(50 * time.Millisecond)
	}
	if grandAlive {
		t.Fatalf("残留孙进程 (pid=%d) 未随进程组被一起回收", grandchildPID)
	}

	// 验证无关进程绝未被误杀
	if err := syscall.Kill(innocent.Process.Pid, 0); err != nil {
		t.Fatalf("exe_path 不匹配的无关进程被误杀了: %v", err)
	}
}

func TestPhaseA_ProxyHeaderScrubHTMLAttachmentMultipart5MBAnd413AndGrants(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	plugDir := filepath.Join(pluginsDir, "ProxyDemo")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}

	src := `package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type proxyDemo struct {
	host *pluginsdk.HostClient
}

func (p *proxyDemo) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: 1,
		Runtime:    "binary",
		ID:         "ProxyDemo",
		Name:       "代理与授权测试插件",
		Version:    "1.0.0",
		Binary:     "proxydemo",
		Permissions: []string{pluginsdk.PermKVRead, pluginsdk.PermKVWrite},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      6,
			MaxConcurrency: 4,
			Routes: []pluginsdk.HTTPProxyRouteSpec{
				{Prefix: "/public", MinRole: "user"},
			},
		},
	}
}

func (p *proxyDemo) Init(_ context.Context, host *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.host = host
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}

func (p *proxyDemo) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/kv-set":
		if err := p.host.KVSet(ctx, "k1", "v1"); err != nil {
			return pluginsdk.JSON(http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		}
		return pluginsdk.OK(map[string]any{"saved": true})
	case "/kv-get":
		var v string
		found, err := p.host.KVGet(ctx, "k1", &v)
		if err != nil {
			return pluginsdk.JSON(http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		}
		return pluginsdk.OK(map[string]any{"found": found, "value": v})
	}
	return nil
}

func (p *proxyDemo) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/public/headers":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authorization": r.Header.Get("Authorization"),
			"cookie":        r.Header.Get("Cookie"),
			"x_mp_evil":     r.Header.Get("X-MP-Evil"),
			"actor":         r.Header.Get(pluginsdk.HeaderActor),
			"role":          r.Header.Get(pluginsdk.HeaderRole),
			"is_superuser":  r.Header.Get(pluginsdk.HeaderIsSuperuser),
			"has_token":     r.Header.Get(pluginsdk.HeaderMPPluginToken) != "",
			"sig_query":     r.URL.Query().Get("sig"),
		})
	case "/xss":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Set-Cookie", "evil=1; Path=/")
		_, _ = w.Write([]byte("<html><script>alert(1)</script></html>"))
	case "/upload":
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		h := md5.New()
		var total int64
		for {
			part, pErr := mr.NextPart()
			if pErr == io.EOF {
				break
			}
			if pErr != nil {
				http.Error(w, pErr.Error(), http.StatusBadRequest)
				return
			}
			if part.FormName() == "file" {
				n, cErr := io.Copy(h, part)
				if cErr != nil {
					http.Error(w, cErr.Error(), http.StatusRequestEntityTooLarge)
					return
				}
				total += n
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"bytes": total,
			"md5":   hex.EncodeToString(h.Sum(nil)),
		})
	default:
		http.NotFound(w, r)
	}
}

func (p *proxyDemo) Stop(_ context.Context) error { return nil }
func main() { _ = pluginsdk.Serve(&proxyDemo{}) }
`
	buildTempGoPlugin(t, repoRoot, src, filepath.Join(plugDir, "proxydemo"))
	manifestYAML := `api_version: 1
runtime: binary
id: ProxyDemo
name: 代理与授权测试插件
version: 1.0.0
binary: proxydemo
permissions:
  - kv:read
  - kv:write
http_proxy:
  enabled: true
  max_body_mb: 6
  max_concurrency: 4
  routes:
    - prefix: /public
      min_role: user
`
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.yaml"), []byte(manifestYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir: pluginsDir,
	}, pluginhost.Capabilities{})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())

	ctx := context.Background()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}

	// -------- 1. A4 用户授权快照校验：未授权必须返回 403，且标记 pending_grant --------
	det := mgr.GetPluginDetail("ProxyDemo")
	if det == nil || det.GrantStatus != pluginhost.GrantStatusPendingGrant || len(det.PendingPermissions) != 2 {
		t.Fatalf("未授权第三方插件应为 pending_grant，实际: %+v", det)
	}
	st, body, _, err := mgr.InvokeAction(ctx, "ProxyDemo", "/kv-set", http.MethodPost, nil, nil)
	if err != nil || st != http.StatusForbidden || !strings.Contains(string(body), "尚未获得用户授权") {
		t.Fatalf("未授权 kv:write 必须返回 403，实际 status=%d body=%s err=%v", st, string(body), err)
	}

	// 仅授权 kv:read -> 读成功、写仍 403
	if _, err := mgr.UpdatePluginGrants(ctx, "ProxyDemo", []string{pluginsdk.PermKVRead}, "admin"); err != nil {
		t.Fatal(err)
	}
	stGet, _, _, _ := mgr.InvokeAction(ctx, "ProxyDemo", "/kv-get", http.MethodGet, nil, nil)
	stSet2, _, _, _ := mgr.InvokeAction(ctx, "ProxyDemo", "/kv-set", http.MethodPost, nil, nil)
	if stGet != http.StatusOK || stSet2 != http.StatusForbidden {
		t.Fatalf("部分授权校验异常: get=%d set=%d", stGet, stSet2)
	}

	// 完整授权 -> 全部放行且状态变为 granted
	if _, err := mgr.UpdatePluginGrants(ctx, "ProxyDemo", []string{pluginsdk.PermKVRead, pluginsdk.PermKVWrite}, "admin"); err != nil {
		t.Fatal(err)
	}
	stSet3, _, _, _ := mgr.InvokeAction(ctx, "ProxyDemo", "/kv-set", http.MethodPost, nil, nil)
	if stSet3 != http.StatusOK {
		t.Fatalf("完整授权后 kv:write 应返回 200，实际 %d", stSet3)
	}
	if d2 := mgr.GetPluginDetail("ProxyDemo"); d2.GrantStatus != pluginhost.GrantStatusGranted {
		t.Fatalf("完整授权后应为 granted，实际 %s", d2.GrantStatus)
	}

	// -------- 2. A6 路由角色判定 + 短时签名令牌 --------
	if role, enabled, err := mgr.ResolveProxyMinRole("ProxyDemo", "/public/headers"); err != nil || !enabled || role != "user" {
		t.Fatalf("/public 应放宽到 user，实际 role=%s enabled=%v err=%v", role, enabled, err)
	}
	if role, enabled, err := mgr.ResolveProxyMinRole("ProxyDemo", "/upload"); err != nil || !enabled || role != "admin" {
		t.Fatalf("未匹配前缀默认应为 admin，实际 role=%s enabled=%v err=%v", role, enabled, err)
	}
	signed, err := mgr.SignProxyURL("ProxyDemo", "/public/headers", pluginhost.ProxyActor{Username: "bob", Role: "user"}, 60*time.Second)
	if err != nil || signed.Sig == "" || !strings.Contains(signed.URL, "sig=") {
		t.Fatalf("签发短时签名令牌失败: %+v %v", signed, err)
	}
	if verifiedActor, ok := mgr.VerifyProxySignature("ProxyDemo", "/public/headers", signed.Sig); !ok || verifiedActor.Username != "bob" {
		t.Fatalf("验证合法签名失败: ok=%v actor=%+v", ok, verifiedActor)
	}
	if _, ok := mgr.VerifyProxySignature("ProxyDemo", "/other/path", signed.Sig); ok {
		t.Fatalf("跨路径复用签名令牌必须失败")
	}

	// -------- 3. A6 代理请求头清洗（剥离 Authorization/Cookie/伪造 X-MP-*） --------
	reqHdr := httptest.NewRequest(http.MethodGet, "/api/v1/plugin/proxy/ProxyDemo/public/headers?sig="+signed.Sig, nil)
	reqHdr.Header.Set("Authorization", "Bearer super-secret-admin-jwt")
	reqHdr.Header.Set("Cookie", "session=hijack-me")
	reqHdr.Header.Set("X-MP-Actor", "spoofed-admin")
	reqHdr.Header.Set("X-MP-Role", "admin")
	reqHdr.Header.Set("X-MP-Is-Superuser", "true")
	reqHdr.Header.Set("X-MP-Evil", "injected")
	recHdr := httptest.NewRecorder()
	mgr.ServeProxy(recHdr, reqHdr, "ProxyDemo", "/public/headers", pluginhost.ProxyActor{
		Username:    "bob",
		Role:        "user",
		IsSuperuser: false,
	})
	if recHdr.Code != http.StatusOK {
		t.Fatalf("代理请求失败: code=%d body=%s", recHdr.Code, recHdr.Body.String())
	}
	var echoed map[string]any
	if err := json.Unmarshal(recHdr.Body.Bytes(), &echoed); err != nil {
		t.Fatal(err)
	}
	if echoed["authorization"] != "" || echoed["cookie"] != "" || echoed["x_mp_evil"] != "" || echoed["sig_query"] != "" {
		t.Fatalf("代理未彻底清洗敏感头或 sig 参数: %+v", echoed)
	}
	if echoed["actor"] != "bob" || echoed["role"] != "user" || echoed["is_superuser"] != "false" || echoed["has_token"] != true {
		t.Fatalf("代理未由宿主权威覆盖身份头: %+v", echoed)
	}

	// -------- 4. A6 HTML 响应加固（nosniff + CSP: sandbox + 转附件 + 剥离 Set-Cookie） --------
	recXSS := httptest.NewRecorder()
	mgr.ServeProxy(recXSS, httptest.NewRequest(http.MethodGet, "/api/v1/plugin/proxy/ProxyDemo/xss", nil), "ProxyDemo", "/xss", pluginhost.ProxyActor{
		Username: "admin", Role: "admin", IsSuperuser: true,
	})
	if recXSS.Code != http.StatusOK {
		t.Fatalf("xss 测试请求异常: %d", recXSS.Code)
	}
	if recXSS.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("缺少 X-Content-Type-Options: nosniff")
	}
	if recXSS.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("缺少 Content-Security-Policy: sandbox")
	}
	if !strings.HasPrefix(strings.ToLower(recXSS.Header().Get("Content-Disposition")), "attachment") {
		t.Fatalf("text/html 响应未转为附件: %q", recXSS.Header().Get("Content-Disposition"))
	}
	if recXSS.Header().Get("Set-Cookie") != "" {
		t.Fatalf("响应中 Set-Cookie 未被剥离")
	}

	// -------- 5. A6 5MB Multipart 流式上传 MD5 一致 --------
	raw5MB := make([]byte, 5*1024*1024)
	if _, err := rand.Read(raw5MB); err != nil {
		t.Fatal(err)
	}
	wantMD5Sum := md5.Sum(raw5MB)
	wantMD5 := hex.EncodeToString(wantMD5Sum[:])

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "subtitles.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(raw5MB); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	reqUp := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/proxy/ProxyDemo/upload", bytes.NewReader(mpBuf.Bytes()))
	reqUp.Header.Set("Content-Type", mw.FormDataContentType())
	recUp := httptest.NewRecorder()
	mgr.ServeProxy(recUp, reqUp, "ProxyDemo", "/upload", pluginhost.ProxyActor{Username: "admin", Role: "admin", IsSuperuser: true})
	if recUp.Code != http.StatusOK {
		t.Fatalf("5MB Multipart 上传失败: code=%d body=%s", recUp.Code, recUp.Body.String())
	}
	var upRes struct {
		Bytes int64  `json:"bytes"`
		MD5   string `json:"md5"`
	}
	if err := json.Unmarshal(recUp.Body.Bytes(), &upRes); err != nil {
		t.Fatal(err)
	}
	if upRes.Bytes != int64(len(raw5MB)) || upRes.MD5 != wantMD5 {
		t.Fatalf("5MB Multipart 上传完整性不匹配: got=(%d, %s) want=(%d, %s)", upRes.Bytes, upRes.MD5, len(raw5MB), wantMD5)
	}

	// -------- 6. A6 超限返回 413（插件上限 6MB，上传 7MB） --------
	oversize := bytes.Repeat([]byte("A"), 7*1024*1024)
	reqOver := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/proxy/ProxyDemo/upload", bytes.NewReader(oversize))
	recOver := httptest.NewRecorder()
	mgr.ServeProxy(recOver, reqOver, "ProxyDemo", "/upload", pluginhost.ProxyActor{Username: "admin", Role: "admin", IsSuperuser: true})
	if recOver.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限上传期望返回 413，实际 %d body=%s", recOver.Code, recOver.Body.String())
	}

	// 未知 ContentLength 的流式 Multipart 超限也必须返回 413
	var mpOverBuf bytes.Buffer
	mwOver := multipart.NewWriter(&mpOverBuf)
	fwOver, err := mwOver.CreateFormFile("file", "oversize.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fwOver.Write(oversize)
	_ = mwOver.Close()
	reqOverChunked := httptest.NewRequest(http.MethodPost, "/api/v1/plugin/proxy/ProxyDemo/upload", io.NopCloser(bytes.NewReader(mpOverBuf.Bytes())))
	reqOverChunked.Header.Set("Content-Type", mwOver.FormDataContentType())
	reqOverChunked.ContentLength = -1
	recOverChunked := httptest.NewRecorder()
	mgr.ServeProxy(recOverChunked, reqOverChunked, "ProxyDemo", "/upload", pluginhost.ProxyActor{Username: "admin", Role: "admin", IsSuperuser: true})
	if recOverChunked.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked 超限上传期望返回 413，实际 %d body=%s", recOverChunked.Code, recOverChunked.Body.String())
	}
}

func TestPhaseA_ResourceWatchdogKillsMemoryExceedingPlugin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	pluginsDir := t.TempDir()
	plugDir := filepath.Join(pluginsDir, "MemHog")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 插件启动后立即分配并触碰 48MB 真实物理页，超过 manifest 声明的 16MB 配额
	src := `package main

import (
	"context"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type memHog struct {
	blob []byte
}

func (m *memHog) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: 1,
		Runtime:    "binary",
		ID:         "MemHog",
		Version:    "1.0.0",
		Binary:     "memhog",
		Resources:  pluginsdk.ResourcesSpec{MaxMemoryMB: 16},
	}
}

func (m *memHog) Init(_ context.Context, _ *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	const sz = 48 * 1024 * 1024
	buf := make([]byte, sz)
	for i := 0; i < sz; i += 4096 {
		buf[i] = byte(i)
	}
	m.blob = buf
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}

func (m *memHog) HandleAction(_ context.Context, _ *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	return pluginsdk.OK(len(m.blob))
}
func (m *memHog) Stop(_ context.Context) error { return nil }
func main() { _ = pluginsdk.Serve(&memHog{}) }
`
	buildTempGoPlugin(t, repoRoot, src, filepath.Join(plugDir, "memhog"))
	manifestYAML := `api_version: 1
runtime: binary
id: MemHog
name: 内存超限测试插件
version: 1.0.0
binary: memhog
resources:
  max_memory_mb: 16
`
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.yaml"), []byte(manifestYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir:            pluginsDir,
		ResourceCheckInterval: 100 * time.Millisecond,
		HealthInterval:        2 * time.Second,
		RestartBaseBackoff:    50 * time.Millisecond,
		RestartMaxBackoff:     100 * time.Millisecond,
		MaxConsecutiveCrashes: 3,
	}, pluginhost.Capabilities{})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())

	if err := mgr.StartAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 连续 2 次超限强杀 + 重启循环 3 次后必须计入熔断（circuit_open）并记录内存超限原因
	tripped := false
	var lastDet *pluginhost.PluginDetail
	for i := 0; i < 80; i++ {
		lastDet = mgr.GetPluginDetail("MemHog")
		if lastDet != nil && lastDet.State == pluginhost.StateCircuitOpen {
			tripped = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !tripped {
		t.Fatalf("内存超限插件未在预期时间内被终止并触发 3 次熔断: %+v", lastDet)
	}
	if !strings.Contains(lastDet.LastError, "内存") {
		t.Fatalf("期望 LastError 写明内存超限原因，实际: %q", lastDet.LastError)
	}
}
