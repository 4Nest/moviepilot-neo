package pluginhost

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// probeRequiredBinaries 探测 manifest.requires.binaries 中声明的外部可执行文件。
// 查找顺序：1) 插件目录 <pluginDir>/bin/<name>；2) 系统 PATH。
// 返回已解析路径映射（binaryName -> absPath）及缺失列表。
func probeRequiredBinaries(pluginDir string, binaries []string) (resolved map[string]string, missing []string) {
	if len(binaries) == 0 {
		return nil, nil
	}
	resolved = make(map[string]string, len(binaries))
	for _, raw := range binaries {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		// 1. 优先检查插件私有 bin/ 目录
		localCand := filepath.Join(pluginDir, "bin", name)
		if info, err := os.Stat(localCand); err == nil && !info.IsDir() {
			if abs, aErr := filepath.Abs(localCand); aErr == nil {
				resolved[name] = abs
				continue
			}
			resolved[name] = localCand
			continue
		}
		// 2. 查系统 PATH
		if found, err := exec.LookPath(name); err == nil && found != "" {
			if abs, aErr := filepath.Abs(found); aErr == nil {
				resolved[name] = abs
			} else {
				resolved[name] = found
			}
			continue
		}
		missing = append(missing, name)
	}
	return resolved, missing
}

// formatBinaryEnvVar 将外部依赖名转换为标准环境变量名（如 "ffmpeg" -> "MP_PLUGIN_BIN_FFMPEG"，"7z" -> "MP_PLUGIN_BIN_7Z"）。
func formatBinaryEnvVar(prefix, binName string) string {
	var b strings.Builder
	b.WriteString(prefix)
	for _, r := range strings.ToUpper(strings.TrimSpace(binName)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// ensurePluginPrivateDirs 为插件准备 <CONFIG_DIR>/plugin_data/<id> 与 <CONFIG_DIR>/plugin_tmp/<id>。
func ensurePluginPrivateDirs(configDir, pluginID string) (dataDir, tempDir string, err error) {
	base := strings.TrimSpace(configDir)
	if base == "" {
		base = os.TempDir()
	}
	dataDir = filepath.Join(base, "plugin_data", pluginID)
	tempDir = filepath.Join(base, "plugin_tmp", pluginID)
	if err = os.MkdirAll(dataDir, 0o755); err != nil {
		return "", "", err
	}
	if err = os.MkdirAll(tempDir, 0o755); err != nil {
		return "", "", err
	}
	return dataDir, tempDir, nil
}

// cleanupStaleTempFiles 在宿主启动时清理 <CONFIG_DIR>/plugin_tmp 下修改时间早于 maxAge（默认 24 小时）的残留临时文件。
func cleanupStaleTempFiles(tmpRoot string, maxAge time.Duration) int {
	if strings.TrimSpace(tmpRoot) == "" || maxAge <= 0 {
		return 0
	}
	if _, err := os.Stat(tmpRoot); err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	var dirs []string
	_ = filepath.WalkDir(tmpRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if path == tmpRoot {
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().Before(cutoff) {
			if os.Remove(path) == nil {
				removed++
			}
		}
		return nil
	})
	// 自底向上尝试清理空子目录（保留每个插件的一级 plugin_tmp/<id> 根目录或空目录均可重建）
	for i := len(dirs) - 1; i >= 0; i-- {
		if filepath.Dir(dirs[i]) == tmpRoot {
			continue
		}
		_ = os.Remove(dirs[i])
	}
	return removed
}
