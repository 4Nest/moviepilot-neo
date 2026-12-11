package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk/conformance"
)

// TestHyruleStarterConformance 演示第三方插件仓库如何一行接入 MoviePilot Plugin API v1 官方一致性套件。
func TestHyruleStarterConformance(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// 编译本插件临时二进制到当前目录（测试结束后自动清理，不污染源码树）
	binPath := filepath.Join(cwd, "hyrule-starter")
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, bErr := cmd.CombinedOutput(); bErr != nil {
		t.Fatalf("编译 hyrule-starter 失败: %v\n%s", bErr, string(out))
	}
	defer os.Remove(binPath)

	conformance.Assert(t, cwd, conformance.Options{
		CoreVersion: "v2.0.0-go",
		ProxyPath:   "/ping",
	})
}
