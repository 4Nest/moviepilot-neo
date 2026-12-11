//go:build unix

package pluginhost

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func terminateProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

func terminatePGID(pgid int) error {
	if pgid <= 1 {
		return nil
	}
	return syscall.Kill(-pgid, syscall.SIGTERM)
}

func killPGID(pgid int) error {
	if pgid <= 1 {
		return nil
	}
	return syscall.Kill(-pgid, syscall.SIGKILL)
}

func isProcessAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isProcessGroupAlive(pgid int) bool {
	if pgid <= 1 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// lookupProcessExePath 查询指定 PID 对应的可执行文件绝对路径，用于防止 PID 复用误杀。
func lookupProcessExePath(pid int) (string, error) {
	if pid <= 1 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	if runtime.GOOS == "linux" {
		link, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		if err != nil {
			return "", err
		}
		link = strings.TrimSuffix(link, " (deleted)")
		if realPath, rErr := filepath.EvalSymlinks(link); rErr == nil {
			return realPath, nil
		}
		return link, nil
	}
	// macOS / BSD：通过 ps -p <pid> -o comm= 读取真实可执行路径
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return "", err
	}
	comm := strings.TrimSpace(string(out))
	if comm == "" {
		return "", os.ErrNotExist
	}
	if realPath, rErr := filepath.EvalSymlinks(comm); rErr == nil {
		return realPath, nil
	}
	return comm, nil
}

// processGroupRSSBytes 采样整个进程组（含插件派生的 ffmpeg 等所有子进程）的常驻内存 RSS 总字节数。
func processGroupRSSBytes(pgid int) (int64, error) {
	if pgid <= 1 {
		return 0, nil
	}
	if runtime.GOOS == "linux" {
		return linuxProcessGroupRSSBytes(pgid)
	}
	return psProcessGroupRSSBytes(pgid)
}

func linuxProcessGroupRSSBytes(pgid int) (int64, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	pageSize := int64(os.Getpagesize())
	var total int64
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		// /proc/<pid>/stat 中 comm 可能含空格与括号，取最后一个 ')' 之后的字段：state(0) ppid(1) pgrp(2)
		idx := bytes.LastIndexByte(statRaw, ')')
		if idx < 0 || idx+2 >= len(statRaw) {
			continue
		}
		fields := strings.Fields(string(statRaw[idx+2:]))
		if len(fields) < 3 {
			continue
		}
		pgrp, err := strconv.Atoi(fields[2])
		if err != nil || pgrp != pgid {
			continue
		}
		statmRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
		if err != nil {
			continue
		}
		mFields := strings.Fields(string(statmRaw))
		if len(mFields) < 2 {
			continue
		}
		rssPages, err := strconv.ParseInt(mFields[1], 10, 64)
		if err != nil || rssPages < 0 {
			continue
		}
		total += rssPages * pageSize
	}
	return total, nil
}

func psProcessGroupRSSBytes(pgid int) (int64, error) {
	out, err := exec.Command("ps", "-axo", "pgid=,rss=").Output()
	if err != nil {
		return 0, err
	}
	var totalKB int64
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		p, err1 := strconv.Atoi(fields[0])
		rssKB, err2 := strconv.ParseInt(fields[1], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		if p == pgid && rssKB > 0 {
			totalKB += rssKB
		}
	}
	return totalKB * 1024, nil
}
