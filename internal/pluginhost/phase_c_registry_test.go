package pluginhost_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type mockWFRefFinder struct {
	refs []pluginhost.WorkflowReference
}

func (f mockWFRefFinder) FindPluginWorkflowRefs(_ context.Context, pluginID string) ([]pluginhost.WorkflowReference, error) {
	var out []pluginhost.WorkflowReference
	for _, r := range f.refs {
		if strings.HasPrefix(r.ActionType, "plugin."+pluginID+".") {
			out = append(out, r)
		}
	}
	return out, nil
}

func createTarGzFromFiles(t *testing.T, outPath string, files map[string][]byte, execNames map[string]bool) string {
	t.Helper()
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if execNames[name] {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     mode,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	sha, err := pluginhost.ComputeFileSHA256(outPath)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestPhaseC_SafeExtractAndArchVerificationGuards(t *testing.T) {
	tmp := t.TempDir()

	// 1. Zip-Slip 拦截
	zipSlipPath := filepath.Join(tmp, "slip.zip")
	{
		f, _ := os.Create(zipSlipPath)
		zw := zip.NewWriter(f)
		w, _ := zw.Create("../escape.txt")
		_, _ = w.Write([]byte("pwned"))
		_ = zw.Close()
		_ = f.Close()
	}
	if err := pluginhost.SafeExtractArchive(zipSlipPath, "slip.zip", filepath.Join(tmp, "out1"), 0, 0); err == nil {
		t.Fatalf("Zip-Slip 归档必须被拦截")
	}

	// 2. tar 绝对路径拦截
	absTar := filepath.Join(tmp, "abs.tar.gz")
	{
		f, _ := os.Create(absTar)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "/etc/evil", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte("abc"))
		_ = tw.Close()
		_ = gz.Close()
		_ = f.Close()
	}
	if err := pluginhost.SafeExtractArchive(absTar, "abs.tar.gz", filepath.Join(tmp, "out2"), 0, 0); err == nil {
		t.Fatalf("绝对路径归档必须被拦截")
	}

	// 3. tar 符号链接与硬链接拦截
	symTar := filepath.Join(tmp, "sym.tar.gz")
	{
		f, _ := os.Create(symTar)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
		_ = tw.Close()
		_ = gz.Close()
		_ = f.Close()
	}
	if err := pluginhost.SafeExtractArchive(symTar, "sym.tar.gz", filepath.Join(tmp, "out3"), 0, 0); err == nil {
		t.Fatalf("符号链接归档必须被拦截")
	}

	hardTar := filepath.Join(tmp, "hard.tar.gz")
	{
		f, _ := os.Create(hardTar)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "hlink", Linkname: "manifest.yaml", Typeflag: tar.TypeLink})
		_ = tw.Close()
		_ = gz.Close()
		_ = f.Close()
	}
	if err := pluginhost.SafeExtractArchive(hardTar, "hard.tar.gz", filepath.Join(tmp, "out4"), 0, 0); err == nil {
		t.Fatalf("硬链接归档必须被拦截")
	}

	// 4. zip 符号链接拦截
	symZip := filepath.Join(tmp, "sym.zip")
	{
		f, _ := os.Create(symZip)
		zw := zip.NewWriter(f)
		hdr := &zip.FileHeader{Name: "evil_sym"}
		hdr.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(hdr)
		_, _ = w.Write([]byte("/etc/passwd"))
		_ = zw.Close()
		_ = f.Close()
	}
	if err := pluginhost.SafeExtractArchive(symZip, "sym.zip", filepath.Join(tmp, "out5"), 0, 0); err == nil {
		t.Fatalf("zip 符号链接必须被拦截")
	}

	// 5. 超量解压拦截（体积超限 + 文件数超限）
	bombTar := filepath.Join(tmp, "bomb.tar.gz")
	createTarGzFromFiles(t, bombTar, map[string][]byte{"big.bin": bytes.Repeat([]byte("Z"), 64*1024)}, nil)
	if err := pluginhost.SafeExtractArchive(bombTar, "bomb.tar.gz", filepath.Join(tmp, "out6"), 16*1024, 100); err == nil {
		t.Fatalf("超过 maxBytes 上限必须被拦截")
	}
	manyFiles := map[string][]byte{}
	for i := 0; i < 12; i++ {
		manyFiles[fmt.Sprintf("f%d.txt", i)] = []byte("ok")
	}
	manyTar := filepath.Join(tmp, "many.tar.gz")
	createTarGzFromFiles(t, manyTar, manyFiles, nil)
	if err := pluginhost.SafeExtractArchive(manyTar, "many.tar.gz", filepath.Join(tmp, "out7"), 1<<20, 5); err == nil {
		t.Fatalf("超过 maxFiles 上限必须被拦截")
	}

	// 6. 二进制架构头校验：交叉编译一个异构平台二进制验证 VerifyBinaryArchHeader 精准拦截
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	wrongOS, wrongArch := "linux", "amd64"
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		wrongOS, wrongArch = "linux", "arm64"
	}
	srcDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(srcDir, "main.go"), []byte("package main\nfunc main(){}\n"), 0o644)
	wrongBin := filepath.Join(tmp, "wrong-arch-bin")
	buildCmd := exec.Command("go", "build", "-o", wrongBin, filepath.Join(srcDir, "main.go"))
	buildCmd.Dir = repoRoot
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+wrongOS, "GOARCH="+wrongArch)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("交叉编译异构样本失败: %v\n%s", err, string(out))
	}
	if err := pluginhost.VerifyBinaryArchHeader(wrongBin, runtime.GOOS, runtime.GOARCH); err == nil {
		t.Fatalf("异构二进制 (%s/%s) 在本机 (%s/%s) 必须被架构头校验拦截", wrongOS, wrongArch, runtime.GOOS, runtime.GOARCH)
	}
	if err := pluginhost.VerifyBinaryArchHeader(wrongBin, wrongOS, wrongArch); err != nil {
		t.Fatalf("同构架构头校验应通过: %v", err)
	}
	fakeBin := filepath.Join(tmp, "not-a-bin")
	_ = os.WriteFile(fakeBin, []byte("#!/bin/sh\necho hi\n"), 0o755)
	if err := pluginhost.VerifyBinaryArchHeader(fakeBin, runtime.GOOS, runtime.GOARCH); err == nil {
		t.Fatalf("非 ELF/Mach-O 文本脚本必须被二进制头校验拦截")
	}
}

func TestPhaseC_DecentralizedRegistryVerifyInstallUpgradeAutoRollbackManualRollbackAndUninstall(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	platformKey, err := pluginhost.CurrentPlatformKey()
	if err != nil {
		t.Skipf("当前平台不支持: %v", err)
	}

	// 生成官方源与认证作者两对真实 ed25519 密钥
	offPub, offPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	verPub, verPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// 编译 3 个版本插件二进制：
	// v1.0.0：仅需 kv:read
	// v1.1.0：新增 site:read 权限，调用 /sites-check 验证新增权限授权前后行为
	// v1.2.0：故意在握手前立刻 os.Exit(1) 触发自动回滚！
	makePluginSrc := func(ver string, failStart bool) string {
		if failStart {
			return "package main\nimport \"os\"\nfunc main(){ os.Exit(1) }\n"
		}
		return fmt.Sprintf(`package main

import (
	"context"
	"net/http"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type distPlug struct { host *pluginsdk.HostClient }
func (d *distPlug) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{
		APIVersion: 1, Runtime: "binary", ID: "DistDemo", Name: "分发演示插件",
		Version: %q, Binary: "distdemo",
		Permissions: []string{pluginsdk.PermKVRead, pluginsdk.PermSiteRead},
		WorkflowActions: []pluginsdk.WorkflowActionSpec{{ID: "ping_wf", Name: "测试节点"}},
		MCPTools: []pluginsdk.MCPToolSpec{{Name: "echo_tool", Description: "回显", ReadOnly: true}},
	}
}
func (d *distPlug) Init(_ context.Context, host *pluginsdk.HostClient, _ pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	d.host = host
	return &pluginsdk.InitResponse{OK: true, Enabled: true}, nil
}
func (d *distPlug) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/ver":
		return pluginsdk.OK(map[string]any{"version": %q})
	case "/sites-check":
		sites, err := d.host.ListSites(ctx)
		if err != nil {
			return pluginsdk.JSON(http.StatusForbidden, pluginsdk.APIResponse{Success: false, Message: err.Error()})
		}
		return pluginsdk.OK(sites)
	}
	return nil
}
func (d *distPlug) Stop(_ context.Context) error { return nil }
func main() { _ = pluginsdk.Serve(&distPlug{}) }
`, ver, ver)
	}

	artDir := t.TempDir()
	bin10 := filepath.Join(artDir, "bin-1.0.0")
	bin11 := filepath.Join(artDir, "bin-1.1.0")
	bin12Bad := filepath.Join(artDir, "bin-1.2.0-bad")
	buildTempGoPlugin(t, repoRoot, makePluginSrc("1.0.0", false), bin10)
	buildTempGoPlugin(t, repoRoot, makePluginSrc("1.1.0", false), bin11)
	buildTempGoPlugin(t, repoRoot, makePluginSrc("1.2.0", true), bin12Bad)

	rawBin10, _ := os.ReadFile(bin10)
	rawBin11, _ := os.ReadFile(bin11)
	rawBin12, _ := os.ReadFile(bin12Bad)

	tar10 := filepath.Join(artDir, "distdemo-1.0.0.tar.gz")
	sha10 := createTarGzFromFiles(t, tar10, map[string][]byte{
		"manifest.yaml": []byte(`api_version: 1
runtime: binary
id: DistDemo
name: 分发演示插件
version: 1.0.0
min_core_version: 2.0.0
binary: distdemo
permissions:
  - kv:read
workflow_actions:
  - id: ping_wf
    name: 测试节点
mcp_tools:
  - name: echo_tool
    description: 回显
    read_only: true
`),
		"distdemo": rawBin10,
	}, map[string]bool{"distdemo": true})

	tar11 := filepath.Join(artDir, "distdemo-1.1.0.tar.gz")
	sha11 := createTarGzFromFiles(t, tar11, map[string][]byte{
		"manifest.yaml": []byte(`api_version: 1
runtime: binary
id: DistDemo
name: 分发演示插件
version: 1.1.0
min_core_version: 2.0.0
binary: distdemo
permissions:
  - kv:read
  - site:read
workflow_actions:
  - id: ping_wf
    name: 测试节点
mcp_tools:
  - name: echo_tool
    description: 回显
    read_only: true
`),
		"distdemo": rawBin11,
	}, map[string]bool{"distdemo": true})

	tar12Bad := filepath.Join(artDir, "distdemo-1.2.0.tar.gz")
	sha12Bad := createTarGzFromFiles(t, tar12Bad, map[string][]byte{
		"manifest.yaml": []byte(`api_version: 1
runtime: binary
id: DistDemo
name: 分发演示插件
version: 1.2.0
min_core_version: 2.0.0
binary: distdemo
permissions:
  - kv:read
  - site:read
`),
		"distdemo": rawBin12,
	}, map[string]bool{"distdemo": true})

	// 模拟远端 httptest 源服务器（托管 official、verified、tampered-sig、tampered-sha 与下载代理回退测试）
	var (
		verifiedActiveVersion atomic.Value
		failDirectCommunity   atomic.Bool
		srvURL                string
	)
	verifiedActiveVersion.Store("1.0.0")

	mux := http.NewServeMux()
	// 静态包下载
	mux.HandleFunc("/dl/1.0.0.tar.gz", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, tar10) })
	mux.HandleFunc("/dl/1.1.0.tar.gz", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, tar11) })
	mux.HandleFunc("/dl/1.2.0.tar.gz", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, tar12Bad) })

	buildOfficialJSON := func() []byte {
		idx := pluginsdk.RegistryIndex{
			SchemaVersion: 1,
			Name:          "Official Test Registry",
			VerifiedPublishers: []pluginsdk.VerifiedPublisher{
				{
					ID:          "author-hyrule",
					Name:        "Hyrule Author",
					RegistryURL: srvURL + "/verified/registry.json",
					PublicKey:   hex.EncodeToString(verPub),
				},
				{
					ID:          "author-bad-sig",
					Name:        "Bad Sig Author",
					RegistryURL: srvURL + "/badsig/registry.json",
					PublicKey:   hex.EncodeToString(verPub),
				},
			},
			Plugins: []pluginsdk.RegistryPlugin{},
		}
		raw, _ := json.Marshal(idx)
		return raw
	}
	mux.HandleFunc("/official/registry.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(buildOfficialJSON())
	})
	mux.HandleFunc("/official/registry.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		sig := ed25519.Sign(offPriv, buildOfficialJSON())
		_, _ = w.Write([]byte(hex.EncodeToString(sig)))
	})

	buildVerifiedJSON := func() []byte {
		ver := verifiedActiveVersion.Load().(string)
		var art pluginsdk.RegistryArtifact
		perms := []string{pluginsdk.PermKVRead}
		switch ver {
		case "1.0.0":
			art = pluginsdk.RegistryArtifact{URL: srvURL + "/dl/1.0.0.tar.gz", SHA256: sha10}
		case "1.1.0":
			art = pluginsdk.RegistryArtifact{URL: srvURL + "/dl/1.1.0.tar.gz", SHA256: sha11}
			perms = []string{pluginsdk.PermKVRead, pluginsdk.PermSiteRead}
		case "1.2.0":
			art = pluginsdk.RegistryArtifact{URL: srvURL + "/dl/1.2.0.tar.gz", SHA256: sha12Bad}
			perms = []string{pluginsdk.PermKVRead, pluginsdk.PermSiteRead}
		case "tampered-sha":
			art = pluginsdk.RegistryArtifact{URL: srvURL + "/dl/1.0.0.tar.gz", SHA256: strings.Repeat("a", 64)}
		}
		idx := pluginsdk.RegistryIndex{
			SchemaVersion: 1,
			Name:          "Hyrule Verified Registry",
			Plugins: []pluginsdk.RegistryPlugin{
				{
					ID:             "DistDemo",
					Name:           "分发演示插件",
					Version:        ver,
					APIVersion:     1,
					Runtime:        "binary",
					MinCoreVersion: "2.0.0",
					Permissions:    perms,
					Artifacts:      map[string]pluginsdk.RegistryArtifact{platformKey: art},
				},
			},
		}
		raw, _ := json.Marshal(idx)
		return raw
	}
	mux.HandleFunc("/verified/registry.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(buildVerifiedJSON())
	})
	mux.HandleFunc("/verified/registry.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		sig := ed25519.Sign(verPriv, buildVerifiedJSON())
		_, _ = w.Write([]byte(hex.EncodeToString(sig)))
	})

	// 签名被篡改的 verified 源
	mux.HandleFunc("/badsig/registry.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"schema_version":1,"name":"Tampered","plugins":[]}`))
	})
	mux.HandleFunc("/badsig/registry.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("00", 64)))
	})

	// community 源 + 代理回退测试（直连返回 503 时回退到 /proxy/<url>）
	mux.HandleFunc("/community/registry.json", func(w http.ResponseWriter, _ *http.Request) {
		if failDirectCommunity.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"schema_version":1,"name":"Community","plugins":[]}`))
	})
	mux.HandleFunc("/proxy/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/community/registry.json") {
			_, _ = w.Write([]byte(`{"schema_version":1,"name":"CommunityViaProxy","plugins":[]}`))
			return
		}
		http.NotFound(w, r)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	configDir := t.TempDir()
	pluginsDir := filepath.Join(configDir, "plugins")
	var lifecycleEvents []string
	mgr, err := pluginhost.NewManager(pluginhost.Config{
		PluginsDir:          pluginsDir,
		ConfigDir:           configDir,
		CoreVersion:         "v2.0.0-go",
		OfficialRegistryURL: srvURL + "/official/registry.json",
		OfficialPublicKey:   hex.EncodeToString(offPub),
		StartTimeout:        2 * time.Second,
	}, pluginhost.Capabilities{
		Sites: mockSites{},
		WorkflowRefs: mockWFRefFinder{refs: []pluginhost.WorkflowReference{
			{WorkflowID: 42, WorkflowName: "自动字幕流", NodeID: "n1", ActionType: "plugin.DistDemo.ping_wf"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Shutdown(context.Background())
	mgr.SetLifecycleListener(func(pid, ev string) { lifecycleEvents = append(lifecycleEvents, pid+":"+ev) })

	ctx := context.Background()

	// 添加 verified、badsig、community 三个自定义源 + 设置下载代理前缀
	if _, err := mgr.AddRegistry(ctx, pluginhost.RegistrySource{ID: "hyrule-ver", Name: "Hyrule", URL: srvURL + "/verified/registry.json"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AddRegistry(ctx, pluginhost.RegistrySource{ID: "bad-ver", Name: "BadSig", URL: srvURL + "/badsig/registry.json"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AddRegistry(ctx, pluginhost.RegistrySource{ID: "comm", Name: "Comm", URL: srvURL + "/community/registry.json"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetDownloadProxy(ctx, srvURL+"/proxy/"); err != nil {
		t.Fatal(err)
	}

	// -------- 1. 源目录聚合 + 信任等级 + 签名不符拦截 + 直连优先失败回退代理标注 --------
	failDirectCommunity.Store(true)
	cat, err := mgr.FetchCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	regStatus := map[string]pluginhost.RegistryFetchStatus{}
	for _, rs := range cat.Registries {
		regStatus[rs.RegistryID] = rs
	}
	if !regStatus["official"].Verified || regStatus["official"].TrustLevel != pluginsdk.TrustLevelOfficial || regStatus["official"].FetchedViaProxy {
		t.Fatalf("official 源验签或直连标记异常: %+v", regStatus["official"])
	}
	if !regStatus["hyrule-ver"].Verified || regStatus["hyrule-ver"].TrustLevel != pluginsdk.TrustLevelVerified || regStatus["hyrule-ver"].FetchedViaProxy {
		t.Fatalf("verified 源验签异常: %+v", regStatus["hyrule-ver"])
	}
	if regStatus["bad-ver"].Error == "" || !strings.Contains(regStatus["bad-ver"].Error, "签名") {
		t.Fatalf("签名被篡改的认证源必须被拦截报错: %+v", regStatus["bad-ver"])
	}
	if !regStatus["comm"].FetchedViaProxy || regStatus["comm"].TrustLevel != pluginsdk.TrustLevelCommunity {
		t.Fatalf("直连失败后回退代理的 community 源必须标注 fetched_via_proxy=true: %+v", regStatus["comm"])
	}

	// -------- 2. sha256 篡改拦截 --------
	verifiedActiveVersion.Store("tampered-sha")
	if _, err := mgr.Install(ctx, pluginhost.InstallRequest{
		RegistryID:           "hyrule-ver",
		PluginID:             "DistDemo",
		ConfirmedPermissions: []string{pluginsdk.PermKVRead},
	}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("sha256 篡改必须被拦截，实际 err=%v", err)
	}

	// -------- 3. 安装 v1.0.0（verified）+ 未确认权限被拒 --------
	verifiedActiveVersion.Store("1.0.0")
	if _, err := mgr.Install(ctx, pluginhost.InstallRequest{
		RegistryID:           "hyrule-ver",
		PluginID:             "DistDemo",
		ConfirmedPermissions: nil, // 漏确认 kv:read
	}); err == nil {
		t.Fatalf("未确认全部声明权限必须拒绝安装")
	}

	det10, err := mgr.Install(ctx, pluginhost.InstallRequest{
		RegistryID:           "hyrule-ver",
		PluginID:             "DistDemo",
		ConfirmedPermissions: []string{pluginsdk.PermKVRead},
		Actor:                "admin",
	})
	if err != nil {
		t.Fatalf("安装 v1.0.0 失败: %v", err)
	}
	if det10.TrustLevel != pluginsdk.TrustLevelVerified || det10.State != pluginhost.StateRunning || det10.Version != "1.0.0" {
		t.Fatalf("v1.0.0 安装结果异常: %+v", det10)
	}
	// 验证工作流动作与 MCP 工具已动态发现
	if len(mgr.ListWorkflowActions()) == 0 || len(mgr.ListMCPTools()) == 0 {
		t.Fatalf("未发现已安装插件的工作流动作或 MCP 工具")
	}

	// -------- 4. 升级预检：InspectInstall 报告新增权限 diff (site:read) --------
	verifiedActiveVersion.Store("1.1.0")
	insp, err := mgr.InspectInstall(ctx, pluginhost.InspectInstallRequest{RegistryID: "hyrule-ver", PluginID: "DistDemo"})
	if err != nil {
		t.Fatal(err)
	}
	if !insp.IsUpgrade || insp.InstalledVersion != "1.0.0" || len(insp.AddedPermissions) != 1 || insp.AddedPermissions[0] != pluginsdk.PermSiteRead {
		t.Fatalf("升级预检未精确检出新增权限 site:read: %+v", insp)
	}

	// 正式升级到 v1.1.0
	det11, err := mgr.Install(ctx, pluginhost.InstallRequest{
		RegistryID:           "hyrule-ver",
		PluginID:             "DistDemo",
		ConfirmedPermissions: []string{pluginsdk.PermKVRead, pluginsdk.PermSiteRead},
		Actor:                "admin",
	})
	if err != nil || det11.Version != "1.1.0" || !det11.CanRollback {
		t.Fatalf("升级 v1.1.0 失败或未生成备份: err=%v det=%+v", err, det11)
	}

	// 验证新增权限被撤销为未授权时，对应能力返回 403 且状态变为 pending_grant
	if _, err := mgr.UpdatePluginGrants(ctx, "DistDemo", []string{pluginsdk.PermKVRead}, "admin"); err != nil {
		t.Fatal(err)
	}
	stDenied, _, _, _ := mgr.InvokeAction(ctx, "DistDemo", "/sites-check", http.MethodGet, nil, nil)
	if stDenied != http.StatusForbidden {
		t.Fatalf("未授权新增权限 site:read 时应返回 403，实际 %d", stDenied)
	}
	// 重新授权 site:read -> 恢复 200
	if _, err := mgr.UpdatePluginGrants(ctx, "DistDemo", []string{pluginsdk.PermKVRead, pluginsdk.PermSiteRead}, "admin"); err != nil {
		t.Fatal(err)
	}
	stOK, _, _, _ := mgr.InvokeAction(ctx, "DistDemo", "/sites-check", http.MethodGet, nil, nil)
	if stOK != http.StatusOK {
		t.Fatalf("授权后 site:read 应返回 200，实际 %d", stOK)
	}

	// -------- 5. 升级到握手失败的坏版本 v1.2.0 -> 自动回滚到 v1.1.0 --------
	verifiedActiveVersion.Store("1.2.0")
	if _, err := mgr.Install(ctx, pluginhost.InstallRequest{
		RegistryID:           "hyrule-ver",
		PluginID:             "DistDemo",
		ConfirmedPermissions: []string{pluginsdk.PermKVRead, pluginsdk.PermSiteRead},
	}); err == nil || !strings.Contains(err.Error(), "自动回滚") {
		t.Fatalf("坏版本握手失败必须报错并自动回滚，实际 err=%v", err)
	}
	afterAutoRB := mgr.GetPluginDetail("DistDemo")
	if afterAutoRB == nil || afterAutoRB.Version != "1.1.0" || afterAutoRB.State != pluginhost.StateRunning {
		t.Fatalf("自动回滚后应恢复 v1.1.0 且 running，实际: %+v", afterAutoRB)
	}

	// -------- 6. 手动回滚到 v1.0.0 --------
	rbDet, err := mgr.Rollback(ctx, "DistDemo", "1.0.0")
	if err != nil || rbDet.Version != "1.0.0" || rbDet.State != pluginhost.StateRunning {
		t.Fatalf("手动回滚到 v1.0.0 失败: err=%v det=%+v", err, rbDet)
	}

	// -------- 7. 卸载（默认保留数据 + 列出工作流引用） & 本地归档导入固定 community --------
	unRes, err := mgr.Uninstall(ctx, "DistDemo", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(unRes.ReferencedWorkflows) != 1 || unRes.ReferencedWorkflows[0].WorkflowID != 42 {
		t.Fatalf("卸载未返回引用该插件的工作流节点: %+v", unRes)
	}

	// 卸载后调用工作流动作必须返回明确错误「插件 DistDemo 未启用」
	if _, wfErr := mgr.InvokeWorkflowAction(ctx, "DistDemo", "ping_wf", nil, nil); wfErr == nil || !strings.Contains(wfErr.Error(), "未启用") {
		t.Fatalf("未安装插件工作流调用应返回「插件 X 未启用」，实际: %v", wfErr)
	}

	// 本地归档导入 -> 固定 community 等级
	locInsp, err := mgr.InspectArchive(ctx, tar10, "distdemo-1.0.0.tar.gz")
	if err != nil || locInsp.TrustLevel != pluginsdk.TrustLevelCommunity {
		t.Fatalf("本地归档预检应固定为 community: err=%v insp=%+v", err, locInsp)
	}
	locDet, err := mgr.InstallFromArchive(ctx, tar10, "distdemo-1.0.0.tar.gz", []string{pluginsdk.PermKVRead}, "admin")
	if err != nil || locDet.TrustLevel != pluginsdk.TrustLevelCommunity || locDet.State != pluginhost.StateRunning {
		t.Fatalf("本地归档安装失败或信任等级错误: err=%v det=%+v", err, locDet)
	}
	if len(lifecycleEvents) == 0 {
		t.Fatalf("生命周期监听器未被触发")
	}
}
