//go:build !unix

package pluginhost

import (
	"errors"
	"os/exec"
)

func configureCmdProcessGroup(_ *exec.Cmd) {}

func terminateProcessGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func terminatePGID(_ int) error { return nil }
func killPGID(_ int) error      { return nil }

func isProcessAlive(_ int) bool      { return false }
func isProcessGroupAlive(_ int) bool { return false }

func lookupProcessExePath(_ int) (string, error) {
	return "", errors.New("unsupported platform")
}

func processGroupRSSBytes(_ int) (int64, error) {
	return 0, nil
}
