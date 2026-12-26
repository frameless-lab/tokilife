package legacyalbum

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
)

// State records the stable source-character -> target character/album mapping
// and the per-item results of the local upgrade. The Core database and
// idempotency receipts remain the source of truth; verify re-checks them.
type State struct {
	Version         int                  `json:"version"`
	SourceCharacter string               `json:"source_character"`
	ManifestSHA256  string               `json:"manifest_sha256,omitempty"`
	Target          TargetState          `json:"target"`
	Items           map[string]StateItem `json:"items"`
	UpdatedAt       string               `json:"updated_at"`
}

// TargetState is the stable mapping created by apply.
type TargetState struct {
	ManagerID   string `json:"manager_id,omitempty"`
	SpaceID     string `json:"space_id,omitempty"`
	CharacterID string `json:"character_id,omitempty"`
	AlbumID     string `json:"album_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	AlbumName   string `json:"album_name,omitempty"`
	Mapped      bool   `json:"mapped,omitempty"`
}

// StateItem is the last confirmed import result for one legacy item id.
type StateItem struct {
	Status        string `json:"status"`
	SHA256        string `json:"sha256"`
	Purpose       string `json:"purpose"`
	PhotoID       string `json:"photo_id"`
	VersionID     string `json:"version_id"`
	Outcome       string `json:"outcome,omitempty"`
	VisualSummary string `json:"visual_summary,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

func stateDir(cfg *config.ServiceConfig) string {
	return filepath.Join(cfg.DataDir, "legacy-album-upgrade")
}

func statePath(cfg *config.ServiceConfig, sourceChar string) (string, error) {
	dir := stateDir(cfg)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return cfg.ManagedPath("legacy-album-upgrade", sourceChar+".json")
}

func statePathReadOnly(cfg *config.ServiceConfig, sourceChar string) string {
	return filepath.Join(stateDir(cfg), sourceChar+".json")
}

// LoadState reads the local mapping if it exists. A missing file returns nil, false, nil.
func LoadState(cfg *config.ServiceConfig, sourceChar string) (*State, bool, error) {
	path := statePathReadOnly(cfg, sourceChar)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, true, fmt.Errorf("state file %s is invalid: %w", path, err)
	}
	if st.Version != 1 || st.SourceCharacter != sourceChar {
		return nil, true, errors.New("state file does not match this source character")
	}
	if st.Items == nil {
		st.Items = map[string]StateItem{}
	}
	return &st, true, nil
}

func newState(sourceChar, manifestSHA string) *State {
	return &State{
		Version:         1,
		SourceCharacter: sourceChar,
		ManifestSHA256:  manifestSHA,
		Items:           map[string]StateItem{},
	}
}

// SaveState writes the state atomically inside the managed data dir.
func SaveState(cfg *config.ServiceConfig, st *State) error {
	path, err := statePath(cfg, st.SourceCharacter)
	if err != nil {
		return err
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if st.Items == nil {
		st.Items = map[string]StateItem{}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err != nil {
		return err
	}
	return media.WriteBytesAtomic(path, buf.Bytes())
}

// ApplyStateOverlay flags items whose source bytes differ from a previously
// imported record. It never modifies the stored state or the originals.
func ApplyStateOverlay(plan *CharacterPlan, st *State) {
	if st == nil {
		return
	}
	changed := false
	for i := range plan.Items {
		it := &plan.Items[i]
		if it.Status != StatusReady {
			continue
		}
		rec, ok := st.Items[it.ItemID]
		if ok && rec.SHA256 != "" && rec.SHA256 != it.SHA256 {
			it.Status = StatusConflict
			it.Reason = "content_changed"
			changed = true
		}
	}
	plan.Finalize()
	if changed {
		for _, it := range plan.Items {
			if it.Status == StatusConflict && it.Reason == "content_changed" {
				plan.Risks = append(plan.Risks, "content_changed:"+it.ItemID)
			}
		}
	}
}

// Lock is an exclusive local upgrade lock backed by an OS kernel file lock
// combined with an in-process mutex map. The kernel automatically releases the
// lock on process exit, and the sidecar .lock file is never unlinked during
// acquire/release to avoid inode splits or Windows handle conflicts.
type Lock struct {
	mu       sync.Mutex
	path     string
	key      string
	file     *os.File
	released bool
}

// ErrUpgradeRunning is returned when another live process or goroutine holds the lock.
var ErrUpgradeRunning = errors.New("another legacy album upgrade is running")

var (
	upgradeLocksMu   sync.Mutex
	upgradeLocksHeld = map[string]struct{}{}
)

type lockInfo struct {
	PID       int    `json:"pid"`
	CreatedAt string `json:"created_at"`
}

func canonicalLockKey(path string) string {
	cleaned := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

// AcquireLock takes an exclusive local lock file in data_dir before any write.
func AcquireLock(cfg *config.ServiceConfig) (*Lock, error) {
	if cfg == nil {
		return nil, errors.New("service config is required for upgrade lock")
	}
	return AcquireLockForDataDir(cfg.DataDir)
}

// AcquireLockForDataDir takes the shared exclusive upgrade lock inside dataDir
// without requiring a full config.Load (so callers can check completion markers
// before touching any legacy assets directory).
func AcquireLockForDataDir(dataDir string) (*Lock, error) {
	dataDir = filepath.Clean(strings.TrimSpace(dataDir))
	if dataDir == "" || dataDir == "." {
		return nil, errors.New("data_dir is required for upgrade lock")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	path, err := media.UnlinkedPath(dataDir, "legacy-album-upgrade.lock")
	if err != nil {
		return nil, err
	}
	key := canonicalLockKey(path)

	upgradeLocksMu.Lock()
	if _, exists := upgradeLocksHeld[key]; exists {
		upgradeLocksMu.Unlock()
		return nil, ErrUpgradeRunning
	}
	upgradeLocksHeld[key] = struct{}{}
	upgradeLocksMu.Unlock()

	releaseInProcess := func() {
		upgradeLocksMu.Lock()
		delete(upgradeLocksHeld, key)
		upgradeLocksMu.Unlock()
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		releaseInProcess()
		return nil, err
	}
	if err := lockFileNonBlocking(f); err != nil {
		_ = f.Close()
		releaseInProcess()
		return nil, err
	}

	// Best-effort diagnostic metadata only; lock ownership is strictly kernel-backed.
	info := lockInfo{PID: os.Getpid(), CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if raw, merr := json.Marshal(info); merr == nil {
		raw = append(raw, '\n')
		if _, serr := f.Seek(0, io.SeekStart); serr == nil {
			_ = f.Truncate(0)
			_, _ = f.Write(raw)
		}
	}

	return &Lock{
		path: path,
		key:  key,
		file: f,
	}, nil
}

// Release unlocks and closes the lock file without unlinking the sidecar file.
func (l *Lock) Release() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return
	}
	l.released = true
	f := l.file
	key := l.key
	l.file = nil
	l.mu.Unlock()

	if f != nil {
		unlockFile(f)
		_ = f.Close()
	}
	if key != "" {
		upgradeLocksMu.Lock()
		delete(upgradeLocksHeld, key)
		upgradeLocksMu.Unlock()
	}
}
