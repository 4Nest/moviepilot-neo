//go:build unix && !linux

package pluginhost

import (
	"os/exec"
	"syscall"
)

func configureCmdProcessGroup(cmd *exec.Cmd) {
	// macOS 等非 Linux Unix 不支持 Pdeathsig，由 MP_PARENT_WATCH=stdin 与重启 pidfile 回收双保险覆盖。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}
