//go:build windows

package media

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

func isTransientRenameError(err error) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case windows.ERROR_ACCESS_DENIED,
		windows.ERROR_SHARING_VIOLATION,
		windows.ERROR_LOCK_VIOLATION:
		return true
	default:
		return false
	}
}
