//go:build linux

package pluginhost

import (
	"os/exec"
	"syscall"
)

func configureCmdProcessGroup(cmd *exec.Cmd) {
	// Linux 下同时设置独立进程组与 Pdeathsig=SIGKILL，作为宿主意外被 kill -9 的底层硬防线。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
}
