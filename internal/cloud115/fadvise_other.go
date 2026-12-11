//go:build !linux

package cloud115

import "os"

// macOS / Windows / 非 Linux 平台无 POSIX_FADV_DONTNEED 系统调用，编译期静默退化为空操作。
func fadviseSequential(_ *os.File) {}

func fadviseDontNeed(_ *os.File, _, _ int64) {}
