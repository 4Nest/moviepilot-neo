package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk/conformance"
)

func TestPluginCLIKeygenValidatePackAndDev(t *testing.T) {
	starterDir, err := filepath.Abs(filepath.Join("..", "..", "docs", "plugin-sdk", "templates", "hyrule-starter"))
	if err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()

	// 1. 测试 keygen 生成 ed25519 密钥对
	privFile := filepath.Join(tmpDir, "publisher.key")
	pubFile := filepath.Join(tmpDir, "publisher.pub")
	var keyOut, keyErr bytes.Buffer
	if err := runPluginCLI([]string{"keygen", "--out-priv", privFile, "--out-pub", pubFile}, &keyOut, &keyErr); err != nil {
		t.Fatalf("plugin keygen 失败: %v", err)
	}
	pubHexBytes, err := os.ReadFile(pubFile)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := strings.TrimSpace(string(pubHexBytes))
	if len(pubHex) != 64 {
		t.Fatalf("期望 64 字符 hex 公钥，实际 len=%d (%q)", len(pubHex), pubHex)
	}

	// 2. 测试 validate（自动编译临时二进制并运行全套 conformance，最后清理临时二进制）
	starterBin := filepath.Join(starterDir, "hyrule-starter")
	defer os.Remove(starterBin)

	var valOut, valErr bytes.Buffer
	if err := runPluginCLI([]string{"validate", "--build", "--json", starterDir}, &valOut, &valErr); err != nil {
		t.Fatalf("plugin validate 失败: %v\nstdout=%s\nstderr=%s", err, valOut.String(), valErr.String())
	}
	var report conformance.Report
	if err := json.Unmarshal(valOut.Bytes(), &report); err != nil {
		t.Fatalf("解析 validate JSON 报告失败: %v\nraw=%s", err, valOut.String())
	}
	if !report.Passed || report.Manifest == nil || report.Manifest.ID != "HyruleStarter" {
		t.Fatalf("validate 报告未通过或清单异常: %+v", report)
	}
	if len(report.PermissionRisks) == 0 {
		t.Fatalf("期望输出权限风险分级报告，实际为空")
	}

	// 3. 测试 pack：交叉编译多架构（含本机与 linux/amd64）、sha256、生成 registry.json 与 ed25519 签名
	packOutDir := filepath.Join(tmpDir, "dist")
	regFile := filepath.Join(packOutDir, "registry.json")
	hostTarget := runtime.GOOS + "/" + runtime.GOARCH
	targets := "linux/amd64," + hostTarget

	var packOut, packErr bytes.Buffer
	err = runPluginCLI([]string{
		"pack",
		"--out", packOutDir,
		"--targets", targets,
		"--base-url", "https://github.com/4Nest/mp-plugin-hyrule-starter/releases/download/v1.0.0",
		"--registry", regFile,
		"--sign-key", privFile,
		starterDir,
	}, &packOut, &packErr)
	if err != nil {
		t.Fatalf("plugin pack 失败: %v\nstdout=%s\nstderr=%s", err, packOut.String(), packErr.String())
	}

	regRaw, err := os.ReadFile(regFile)
	if err != nil {
		t.Fatalf("读取生成的 registry.json 失败: %v", err)
	}
	sigRaw, err := os.ReadFile(regFile + ".sig")
	if err != nil {
		t.Fatalf("读取生成的 registry.json.sig 失败: %v", err)
	}
	// 用宿主真实 VerifyEd25519Signature 验签！
	if err := pluginhost.VerifyEd25519Signature(pubHex, regRaw, sigRaw); err != nil {
		t.Fatalf("registry.json.sig 独立验签失败: %v", err)
	}

	var idx pluginsdk.RegistryIndex
	if err := json.Unmarshal(regRaw, &idx); err != nil {
		t.Fatalf("解析 registry.json 失败: %v", err)
	}
	if len(idx.Plugins) != 1 || idx.Plugins[0].ID != "HyruleStarter" {
		t.Fatalf("registry.json 插件条目异常: %+v", idx.Plugins)
	}
	art, ok := idx.Plugins[0].Artifacts[hostTarget]
	if !ok || art.SHA256 == "" || art.Size <= 0 {
		t.Fatalf("registry.json 缺少本机架构 %s 产物摘要: %+v", hostTarget, idx.Plugins[0].Artifacts)
	}
	archiveName := filepath.Base(art.URL)
	if err := pluginhost.VerifyFileSHA256(filepath.Join(packOutDir, archiveName), art.SHA256); err != nil {
		t.Fatalf("产物包 sha256 复核失败: %v", err)
	}

	// 4. 测试 dev --once（单次重编 + 本地模拟宿主握手）
	var devOut, devErr bytes.Buffer
	if err := runPluginCLI([]string{"dev", "--once", starterDir}, &devOut, &devErr); err != nil {
		t.Fatalf("plugin dev --once 失败: %v\nstdout=%s\nstderr=%s", err, devOut.String(), devErr.String())
	}
	if !strings.Contains(devOut.String(), "一致性检查通过") {
		t.Fatalf("期望 dev --once 输出握手通过提示，实际: %s", devOut.String())
	}
}
