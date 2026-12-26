//go:build windows

package legacyalbum

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func lockFileNonBlocking(f *os.File) error {
	var ol windows.Overlapped
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol); err != nil {
		if isLockContentionError(err) {
			return ErrUpgradeRunning
		}
		return err
	}
	return nil
}

func unlockFile(f *os.File) {
	if f == nil {
		return
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}

func isLockContentionError(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case windows.ERROR_LOCK_VIOLATION,
		windows.ERROR_SHARING_VIOLATION,
		windows.ERROR_IO_PENDING:
		return true
	default:
		return false
	}
}
