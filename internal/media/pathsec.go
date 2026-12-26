// Package media handles path security, image validation, HMAC URL signing, and opaque media tokens.
package media

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ImageType describes the expected image format name and HTTP MIME Content-Type.
type ImageType struct {
	Format      string
	ContentType string
}

// SupportedImageTypes maps lowercase file extensions to format and Content-Type.
var SupportedImageTypes = map[string]ImageType{
	".png":  {Format: "png", ContentType: "image/png"},
	".jpg":  {Format: "jpeg", ContentType: "image/jpeg"},
	".jpeg": {Format: "jpeg", ContentType: "image/jpeg"},
	".webp": {Format: "webp", ContentType: "image/webp"},
	".gif":  {Format: "gif", ContentType: "image/gif"},
}

// ErrLinkedPath indicates a symlink or Windows reparse point was encountered.
var ErrLinkedPath = errors.New("linked paths are not permitted")

// ErrOutsideRoot indicates a path escapes its registered root directory.
var ErrOutsideRoot = errors.New("path is outside its registered root")

// UnlinkedPath rejects symlink and junction components below a canonical registered root.
func UnlinkedPath(root string, parts ...string) (string, error) {
	canonRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(canonRoot); err == nil {
		canonRoot = resolved
	}
	canonRoot = filepath.Clean(canonRoot)

	current := canonRoot
	for _, part := range parts {
		if part == "" || strings.ContainsRune(part, '\x00') {
			return "", ErrOutsideRoot
		}
		current = filepath.Join(current, part)
		if !isWithinRoot(canonRoot, current) {
			return "", ErrOutsideRoot
		}
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", err
		}
		if isReparseOrSymlink(info) {
			return "", ErrLinkedPath
		}
	}

	// Final containment check after resolving any existing parent symlinks.
	resolved := current
	if eval, err := filepath.EvalSymlinks(current); err == nil {
		resolved = eval
	}
	if !isWithinRoot(canonRoot, resolved) {
		return "", ErrOutsideRoot
	}
	return current, nil
}

// isWithinRoot returns true if target is equal to or strictly inside root.
func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	// On Windows, filepath.Rel returns error across drives, but guard volume equality too.
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(target)) {
			return false
		}
	}
	return true
}

// PathsOverlap returns true if dirA contains dirB or dirB contains dirA (or they are equal).
func PathsOverlap(dirA, dirB string) bool {
	a := filepath.Clean(dirA)
	b := filepath.Clean(dirB)
	if runtime.GOOS == "windows" {
		a = strings.ToLower(a)
		b = strings.ToLower(b)
	}
	return isWithinRoot(a, b) || isWithinRoot(b, a)
}

// ResolveMedia safely resolves a POSIX relative media path within root.
func ResolveMedia(root, relative string) (string, bool) {
	if relative == "" {
		return "", false
	}
	parts := strings.Split(relative, "/")
	for _, part := range parts {
		if part == "" || strings.TrimRight(part, " .") == "" || strings.ContainsAny(part, ":\x00\\") {
			return "", false
		}
	}
	p, err := UnlinkedPath(root, parts...)
	if err != nil {
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(p))
	if _, ok := SupportedImageTypes[ext]; !ok {
		return "", false
	}
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", false
	}
	return abs, true
}

var atomicRenameRetryDelays = []time.Duration{
	5 * time.Millisecond,
	10 * time.Millisecond,
	20 * time.Millisecond,
	40 * time.Millisecond,
	80 * time.Millisecond,
	120 * time.Millisecond,
	200 * time.Millisecond,
}

// RenameAtomicWithRetry replaces dst with src, retrying bounded transient
// sharing/access conflicts on Windows while returning permanent errors immediately.
func RenameAtomicWithRetry(src, dst string) error {
	return renameWithRetry(src, dst, os.Rename, isTransientRenameError, atomicRenameRetryDelays)
}

func renameWithRetry(
	src, dst string,
	renameFn func(string, string) error,
	isRetryable func(error) bool,
	delays []time.Duration,
) error {
	var err error
	for attempt := 0; ; attempt++ {
		err = renameFn(src, dst)
		if err == nil {
			return nil
		}
		if isRetryable == nil || !isRetryable(err) || attempt >= len(delays) {
			return err
		}
		if d := delays[attempt]; d > 0 {
			time.Sleep(d)
		}
	}
}

// WriteBytesAtomic writes data to a sibling temp file, fsyncs, closes, and atomically renames to path.
func WriteBytesAtomic(path string, data []byte) error {
	return WriteFileAtomic(path, data, 0)
}

// WriteFileAtomic writes data to a sibling temp file, fsyncs, closes, and atomically renames to path.
// When mode is non-zero, it applies the requested file mode best-effort before replacing the target.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	return writeFileAtomicWithRename(path, data, mode, RenameAtomicWithRetry)
}

func writeFileAtomicWithRename(path string, data []byte, mode os.FileMode, renameFn func(string, string) error) error {
	dir := filepath.Dir(path)
	dirMode := os.FileMode(0o755)
	if mode != 0 && mode&0o077 == 0 {
		dirMode = 0o700
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if mode != 0 {
		_ = tmp.Chmod(mode)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if mode != 0 {
		_ = os.Chmod(tmpPath, mode)
	}
	if err := renameFn(tmpPath, path); err != nil {
		return fmt.Errorf("atomic replace %s: %w", path, err)
	}
	cleanup = false
	return nil
}
