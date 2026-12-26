package legacyalbum

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestUpgradeLockInProcessGoroutineMutualExclusion(t *testing.T) {
	dataDir := t.TempDir()

	// Empty or corrupted sidecar file from a prior crash must never deadlock.
	lockPath := filepath.Join(dataDir, "legacy-album-upgrade.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	const workers = 16
	var acquired atomic.Int32
	var contended atomic.Int32
	start := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lk, err := AcquireLockForDataDir(dataDir)
			if err != nil {
				if errors.Is(err, ErrUpgradeRunning) {
					contended.Add(1)
					return
				}
				errs <- err
				return
			}
			acquired.Add(1)
			<-release
			lk.Release()
			// Release must be idempotent.
			lk.Release()
		}()
	}

	close(start)
	// Wait until one goroutine acquires and the rest contend.
	for acquired.Load()+contended.Load() < workers {
		select {
		case err := <-errs:
			close(release)
			wg.Wait()
			t.Fatalf("unexpected lock error: %v", err)
		default:
		}
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("unexpected lock error: %v", err)
	}
	if acquired.Load() != 1 {
		t.Fatalf("acquired = %d, want 1", acquired.Load())
	}
	if contended.Load() != workers-1 {
		t.Fatalf("contended = %d, want %d", contended.Load(), workers-1)
	}

	// Sidecar .lock file must remain on disk (never unlinked during acquire/release).
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected sidecar lock file to remain on disk, stat err=%v", err)
	}

	// Subsequent acquire after release must succeed.
	lk2, err := AcquireLockForDataDir(dataDir)
	if err != nil {
		t.Fatalf("re-acquire after release failed: %v", err)
	}
	lk2.Release()
}

// TestHelperHoldLegacyUpgradeLock is a subprocess helper for cross-process lock verification.
func TestHelperHoldLegacyUpgradeLock(t *testing.T) {
	dir := os.Getenv("TOKILIFE_TEST_LOCK_HELPER_DIR")
	if dir == "" {
		return
	}
	lk, err := AcquireLockForDataDir(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper acquire failed: %v\n", err)
		os.Exit(2)
	}
	fmt.Println("LOCKED")
	// Wait for stdin EOF so parent controls release / exit.
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "UNLOCK" {
			break
		}
	}
	lk.Release()
}

func TestUpgradeLockCrossProcessOSKernelMutex(t *testing.T) {
	dataDir := t.TempDir()

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLegacyUpgradeLock$")
	cmd.Env = append(os.Environ(), "TOKILIFE_TEST_LOCK_HELPER_DIR="+dataDir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "LOCKED" {
		t.Fatalf("helper failed to signal LOCKED: line=%q err=%v", line, err)
	}

	// While child process holds OS kernel lock, parent must fail with ErrUpgradeRunning.
	if lk, err := AcquireLockForDataDir(dataDir); !errors.Is(err, ErrUpgradeRunning) {
		if lk != nil {
			lk.Release()
		}
		t.Fatalf("expected ErrUpgradeRunning while child holds lock, got err=%v", err)
	}

	// Signal child to unlock and exit.
	_, _ = fmt.Fprintln(stdin, "UNLOCK")
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper exit error: %v", err)
	}

	// Even though the sidecar .lock file still exists on disk, parent must now acquire cleanly.
	lockPath := filepath.Join(dataDir, "legacy-album-upgrade.lock")
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected sidecar lock file to persist after child exit, err=%v", err)
	}
	lk, err := AcquireLockForDataDir(dataDir)
	if err != nil {
		t.Fatalf("expected acquire to succeed after child exit, got %v", err)
	}
	lk.Release()
}
