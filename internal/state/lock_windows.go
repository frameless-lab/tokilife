//go:build windows

package state

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/frameless-lab/tokilife/internal/config"
)

// WriterLock holds an exclusive non-blocking OS file lock on <data_dir>/.writer.lock.
type WriterLock struct {
	file *os.File
}

// AcquireWriterLock acquires an exclusive non-blocking lock on <data_dir>/.writer.lock.
func AcquireWriterLock(cfg *config.ServiceConfig) (*WriterLock, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoredState, err)
	}
	lockPath, err := cfg.ManagedPath(".writer.lock")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoredState, err)
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoredState, err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoredState, err)
	}
	var ol windows.Overlapped
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%w: data directory already has an active writer", ErrStoredState)
	}
	return &WriterLock{file: f}, nil
}

// Release unlocks and closes the lock file.
func (l *WriterLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &ol)
	err := l.file.Close()
	l.file = nil
	return err
}
