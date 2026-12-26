package media

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestRenameWithRetryTransientSuccess(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "state.json")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	transientErr := errors.New("simulated sharing violation")
	attempts := 0
	err := writeFileAtomicWithRename(dst, []byte("new-payload"), 0o600, func(src, target string) error {
		return renameWithRetry(src, target, func(s, d string) error {
			attempts++
			if attempts < 3 {
				return transientErr
			}
			return os.Rename(s, d)
		}, func(err error) bool {
			return errors.Is(err, transientErr)
		}, []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})
	})
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if !bytes.Equal(got, []byte("new-payload")) {
		t.Fatalf("content = %q, want new-payload", string(got))
	}
	assertNoTempLeftovers(t, dir)
}

func TestRenameWithRetryPermanentErrorFailsFastAndCleansTemp(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "state.json")

	permErr := errors.New("permanent invalid path")
	attempts := 0
	err := writeFileAtomicWithRename(dst, []byte("payload"), 0o600, func(src, target string) error {
		return renameWithRetry(src, target, func(s, d string) error {
			attempts++
			return permErr
		}, func(err error) bool {
			return false
		}, []time.Duration{time.Second, time.Second})
	})
	if !errors.Is(err, permErr) {
		t.Fatalf("err = %v, want %v", err, permErr)
	}
	if attempts != 1 {
		t.Fatalf("permanent error must not retry: attempts = %d, want 1", attempts)
	}
	assertNoTempLeftovers(t, dir)
}

func TestRenameWithRetryExhaustedCleansTemp(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "state.json")

	transientErr := errors.New("persistent sharing violation")
	attempts := 0
	err := writeFileAtomicWithRename(dst, []byte("payload"), 0o600, func(src, target string) error {
		return renameWithRetry(src, target, func(s, d string) error {
			attempts++
			return transientErr
		}, func(err error) bool {
			return errors.Is(err, transientErr)
		}, []time.Duration{time.Millisecond, time.Millisecond})
	})
	if !errors.Is(err, transientErr) {
		t.Fatalf("err = %v, want %v", err, transientErr)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3 (1 initial + 2 retries)", attempts)
	}
	assertNoTempLeftovers(t, dir)
}

func TestIsTransientRenameErrorPlatformClassification(t *testing.T) {
	if runtime.GOOS != "windows" {
		if isTransientRenameError(syscall.EACCES) {
			t.Fatalf("non-windows should not treat EACCES as transient rename error")
		}
		return
	}
	// Windows ERROR_ACCESS_DENIED (5), ERROR_SHARING_VIOLATION (32), ERROR_LOCK_VIOLATION (33)
	for _, code := range []syscall.Errno{5, 32, 33} {
		wrapped := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: code}
		if !isTransientRenameError(wrapped) {
			t.Fatalf("expected windows errno %d to be transient", code)
		}
	}
	// ERROR_FILE_NOT_FOUND (2) and ERROR_PATH_NOT_FOUND (3) must be permanent
	for _, code := range []syscall.Errno{2, 3} {
		wrapped := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: code}
		if isTransientRenameError(wrapped) {
			t.Fatalf("expected windows errno %d to be permanent", code)
		}
	}
}

func TestWriteBytesAtomicConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "manifest.json")
	if err := WriteBytesAtomic(dst, []byte(`{"version":0}`)); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = os.ReadFile(dst)
					time.Sleep(2 * time.Millisecond)
				}
			}
		}()
	}

	for i := 1; i <= 25; i++ {
		payload := []byte(`{"version":` + string(rune('0'+(i%10))) + `}`)
		if err := WriteBytesAtomic(dst, payload); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("WriteBytesAtomic iteration %d failed under concurrent read: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
	assertNoTempLeftovers(t, dir)
}

func assertNoTempLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("unexpected leftover temp file: %s", e.Name())
		}
	}
}
