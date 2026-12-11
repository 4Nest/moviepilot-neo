//go:build linux

package cloud115

import (
	"os"
	"syscall"
)

const (
	fadvSequential = 2 // POSIX_FADV_SEQUENTIAL
	fadvDontNeed   = 4 // POSIX_FADV_DONTNEED
)

func fadviseSequential(f *os.File) {
	if f == nil {
		return
	}
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, fadvSequential, 0, 0)
}

func fadviseDontNeed(f *os.File, offset, length int64) {
	if f == nil {
		return
	}
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), uintptr(offset), uintptr(length), fadvDontNeed, 0, 0)
}

