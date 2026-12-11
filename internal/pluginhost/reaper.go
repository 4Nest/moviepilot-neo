package pluginhost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pidRecord 记录单个运行中插件的进程组与可执行文件路径，供宿主异常崩溃重启时安全回收孤儿进程（含孙进程）。
type pidRecord struct {
	PluginID  string    `json:"plugin_id"`
	PID       int       `json:"pid"`
	PGID      int       `json:"pgid"`
	ExePath   string    `json:"exe_path"`
	StartedAt time.Time `json:"started_at"`
}

func pidFilePath(pidDir, pluginID string) string {
	return filepath.Join(pidDir, pluginID+".json")
}

func writePIDRecord(pidDir string, rec pidRecord) error {
	if strings.TrimSpace(pidDir) == "" || rec.PluginID == "" || rec.PID <= 1 {
		return nil
	}
	if err := os.MkdirAll(pidDir, 0o700); err != nil {
		return err
	}
	if rec.ExePath != "" {
		if abs, err := filepath.Abs(rec.ExePath); err == nil {
			rec.ExePath = abs
		}
		if realPath, err := filepath.EvalSymlinks(rec.ExePath); err == nil {
			rec.ExePath = realPath
		}
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmpPath := pidFilePath(pidDir, rec.PluginID) + ".tmp"
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, pidFilePath(pidDir, rec.PluginID))
}

func removePIDRecord(pidDir, pluginID string) {
	if strings.TrimSpace(pidDir) == "" || pluginID == "" {
		return
	}
	_ = os.Remove(pidFilePath(pidDir, pluginID))
}

// ReapOrphanProcesses 扫描 <runDir>/pids/<id>.json，安全回收前次宿主崩溃遗留的插件主进程与派生孙进程：
// - 若主进程 PID 存活，必须校验其可执行路径与记录的 exe_path 匹配后才回收，避免 PID 复用误杀无关进程；
// - 若主进程已退出但同 pgid 下仍有子孙进程存活（如 ffmpeg），对整个进程组发送 SIGTERM，等待最多 2 秒后 SIGKILL。
func ReapOrphanProcesses(pidDir string, logFn func(level, scope, msg string, fields map[string]any)) int {
	if strings.TrimSpace(pidDir) == "" {
		return 0
	}
	entries, err := os.ReadDir(pidDir)
	if err != nil {
		return 0
	}
	reaped := 0
	selfPID := os.Getpid()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(pidDir, entry.Name())
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var rec pidRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			_ = os.Remove(fullPath)
			continue
		}
		if rec.PGID <= 1 || rec.PID == selfPID || rec.PGID == selfPID {
			_ = os.Remove(fullPath)
			continue
		}

		mainAlive := isProcessAlive(rec.PID)
		pgidAlive := isProcessGroupAlive(rec.PGID)
		if !mainAlive && !pgidAlive {
			_ = os.Remove(fullPath)
			continue
		}

		// 若主进程仍存活，严格比对可执行路径，防止 PID 被系统复用误杀其他进程
		if mainAlive {
			actualExe, exeErr := lookupProcessExePath(rec.PID)
			if exeErr != nil || !exePathsMatch(rec.ExePath, actualExe) {
				if logFn != nil {
					logFn("WARN", "plugin:"+rec.PluginID, "跳过回收残留 pidfile（可执行路径不匹配，防止误杀）", map[string]any{
						"pid":          rec.PID,
						"expected_exe": rec.ExePath,
						"actual_exe":   actualExe,
					})
				}
				_ = os.Remove(fullPath)
				continue
			}
		}

		// 发送 SIGTERM 到整个进程组，等待最多 2 秒后 SIGKILL 兜底
		_ = terminatePGID(rec.PGID)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !isProcessGroupAlive(rec.PGID) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if isProcessGroupAlive(rec.PGID) {
			_ = killPGID(rec.PGID)
			// 稍等内核回收
			for i := 0; i < 10 && isProcessGroupAlive(rec.PGID); i++ {
				time.Sleep(30 * time.Millisecond)
			}
		}

		reaped++
		if logFn != nil {
			logFn("WARN", "plugin:"+rec.PluginID, "启动时已安全回收上次残留插件进程组", map[string]any{
				"pid":  rec.PID,
				"pgid": rec.PGID,
				"exe":  rec.ExePath,
			})
		}
		_ = os.Remove(fullPath)
	}
	return reaped
}

func exePathsMatch(expected, actual string) bool {
	exp := strings.TrimSpace(expected)
	act := strings.TrimSpace(actual)
	if exp == "" || act == "" {
		return false
	}
	if realExp, err := filepath.EvalSymlinks(exp); err == nil {
		exp = realExp
	}
	if realAct, err := filepath.EvalSymlinks(act); err == nil {
		act = realAct
	}
	if exp == act {
		return true
	}
	// macOS ps -o comm= 有时仅输出绝对路径或受长度截断，保守仅在完整匹配或尾部一致且为同目录时放行
	if filepath.IsAbs(act) {
		return filepath.Clean(exp) == filepath.Clean(act)
	}
	return filepath.Base(exp) == filepath.Base(act)
}
