package pluginhost

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePluginIcon(t *testing.T) {
	dir := t.TempDir()

	// 1. manifest 声明 clean.png 但包内不存在 -> 返回空串避免前端无谓 404
	if got := resolvePluginIcon(dir, "clean.png"); got != "" {
		t.Fatalf("缺失文件应返回空串，实际 %q", got)
	}

	// 2. 路径穿越被拒绝
	if got := resolvePluginIcon(dir, "../secret.png"); got != "" {
		t.Fatalf("越界路径应返回空串，实际 %q", got)
	}

	// 3. 远程 / data URI 原样透传
	if got := resolvePluginIcon(dir, "https://example.com/a.png"); got != "https://example.com/a.png" {
		t.Fatalf("远程 URL 不应改写: %q", got)
	}
	if got := resolvePluginIcon(dir, "data:image/png;base64,AAA"); got != "data:image/png;base64,AAA" {
		t.Fatalf("data URI 不应改写: %q", got)
	}

	// 4. icon.png 存在时可作兜底，真实声明图标存在时优先返回声明图标
	iconFallback := filepath.Join(dir, "icon.png")
	if err := os.WriteFile(iconFallback, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolvePluginIcon(dir, "missing.png"); got != "icon.png" {
		t.Fatalf("缺声明图但有 icon.png 时应兜底 icon.png，实际 %q", got)
	}

	custom := filepath.Join(dir, "clean.png")
	if err := os.WriteFile(custom, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolvePluginIcon(dir, "clean.png"); got != "clean.png" {
		t.Fatalf("声明图标存在时应返回 clean.png，实际 %q", got)
	}
}
