package legacyalbum

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	UpgradeStateIdle      = "idle"
	UpgradeStateRunning   = "running"
	UpgradeStateNone      = "none"
	UpgradeStateCompleted = "completed"
	UpgradeStatePartial   = "partial"
	UpgradeStateBlocked   = "blocked"
	UpgradeStateFailed    = "failed"

	upgradeStateFileName = "upgrade_state.json"
	upgradeStateVersion  = 1
)

// ErrUpgradeCompleted is returned when a caller tries to re-scan or re-apply
// after the space-level upgrade completion marker has been atomically recorded.
var ErrUpgradeCompleted = errors.New("legacy album upgrade already completed for this space")

// RoleUpgradeReport is the sanitized per-role summary exposed via status APIs.
// It never contains local paths, credentials, tokens, or raw error strings.
type RoleUpgradeReport struct {
	DisplayName        string `json:"display_name"`
	Scanned            int    `json:"scanned"`
	PreviouslyVerified int    `json:"previously_verified"`
	Added              int    `json:"added"`
	Pending            int    `json:"pending"`
	ReasonCode         string `json:"reason_code,omitempty"`
	Retryable          bool   `json:"retryable"`
}

// UpgradeReport is the sanitized snapshot of the last startup upgrade run.
type UpgradeReport struct {
	Status      string              `json:"status"`
	SpaceID     string              `json:"space_id,omitempty"`
	Completed   bool                `json:"completed"`
	CompletedAt string              `json:"completed_at,omitempty"`
	UpdatedAt   string              `json:"updated_at,omitempty"`
	ReasonCode  string              `json:"reason_code,omitempty"`
	Retryable   bool                `json:"retryable"`
	Roles       []RoleUpgradeReport `json:"roles"`
}

type persistedUpgradeState struct {
	Version     int                 `json:"version"`
	SpaceID     string              `json:"space_id"`
	Status      string              `json:"status"`
	Completed   bool                `json:"completed"`
	CompletedAt string              `json:"completed_at,omitempty"`
	UpdatedAt   string              `json:"updated_at"`
	ReasonCode  string              `json:"reason_code,omitempty"`
	Retryable   bool                `json:"retryable"`
	Roles       []RoleUpgradeReport `json:"roles"`
}

// UpgradeRunnerConfig holds trusted dependencies injected at construction time.
// There are no user-supplied paths, mappings, or force-overwrite flags.
type UpgradeRunnerConfig struct {
	ServiceConfig         *config.ServiceConfig
	CoreBaseURL           string
	ManagerCredentialFile string
	SpaceID               string
	StateDir              string
	Client                *Client
	HTTPClient            *http.Client
	CoreReadyTimeout      time.Duration
	BackoffBase           time.Duration
	BackoffMax            time.Duration
	Now                   func() time.Time
}

// UpgradeRunner executes the one-time startup upgrade for legacy albums.
type UpgradeRunner struct {
	cfg              *config.ServiceConfig
	coreBaseURL      string
	managerCredFile  string
	spaceID          string
	stateDir         string
	client           *Client
	httpClient       *http.Client
	coreReadyTimeout time.Duration
	backoffBase      time.Duration
	backoffMax       time.Duration
	now              func() time.Time

	mu     sync.RWMutex
	status UpgradeReport
}

// NewUpgradeRunner constructs a startup upgrade runner with trusted dependencies.
func NewUpgradeRunner(c UpgradeRunnerConfig) *UpgradeRunner {
	nowFn := c.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	readyTimeout := c.CoreReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = 15 * time.Second
	}
	backoffBase := c.BackoffBase
	if backoffBase <= 0 {
		backoffBase = 100 * time.Millisecond
	}
	backoffMax := c.BackoffMax
	if backoffMax <= 0 {
		backoffMax = 2 * time.Second
	}
	stDir := strings.TrimSpace(c.StateDir)
	if stDir == "" && c.ServiceConfig != nil {
		stDir = stateDir(c.ServiceConfig)
	}
	r := &UpgradeRunner{
		cfg:              c.ServiceConfig,
		coreBaseURL:      strings.TrimSpace(c.CoreBaseURL),
		managerCredFile:  strings.TrimSpace(c.ManagerCredentialFile),
		spaceID:          strings.TrimSpace(c.SpaceID),
		stateDir:         stDir,
		client:           c.Client,
		httpClient:       c.HTTPClient,
		coreReadyTimeout: readyTimeout,
		backoffBase:      backoffBase,
		backoffMax:       backoffMax,
		now:              nowFn,
		status: UpgradeReport{
			Status:  UpgradeStateIdle,
			SpaceID: strings.TrimSpace(c.SpaceID),
			Roles:   []RoleUpgradeReport{},
		},
	}
	// Seed in-memory snapshot from persisted state if present (read-only, no scan).
	if stDir != "" {
		if ps, exists, err := readUpgradeStateFile(stDir, r.spaceID); err == nil && exists {
			r.status = ps.toReport()
		} else if err != nil {
			r.status = UpgradeReport{
				Status:     UpgradeStateBlocked,
				SpaceID:    r.spaceID,
				ReasonCode: "state_corrupt",
				Retryable:  false,
				Roles:      []RoleUpgradeReport{},
			}
		}
	}
	return r
}

func (p *persistedUpgradeState) toReport() UpgradeReport {
	roles := make([]RoleUpgradeReport, len(p.Roles))
	copy(roles, p.Roles)
	return UpgradeReport{
		Status:      p.Status,
		SpaceID:     p.SpaceID,
		Completed:   p.Completed,
		CompletedAt: p.CompletedAt,
		UpdatedAt:   p.UpdatedAt,
		ReasonCode:  p.ReasonCode,
		Retryable:   p.Retryable,
		Roles:       roles,
	}
}

func upgradeStatePath(dir string) string {
	return filepath.Join(dir, upgradeStateFileName)
}

func validatePersistedStatusConsistency(status string, completed bool) bool {
	switch status {
	case UpgradeStateCompleted, UpgradeStateNone:
		return completed
	case UpgradeStatePartial, UpgradeStateBlocked, UpgradeStateFailed:
		return !completed
	default:
		return false
	}
}

func readUpgradeStateFile(dir, expectedSpaceID string) (*persistedUpgradeState, bool, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(upgradeStatePath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("upgrade state unreadable: %w", err)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var ps persistedUpgradeState
	if err := json.Unmarshal(raw, &ps); err != nil {
		return nil, true, fmt.Errorf("upgrade state is corrupt: %w", err)
	}
	if ps.Version != upgradeStateVersion {
		return nil, true, errors.New("upgrade state version mismatch")
	}
	exp := strings.TrimSpace(expectedSpaceID)
	got := strings.TrimSpace(ps.SpaceID)
	if exp == "" || got == "" || got != exp {
		return nil, true, errors.New("upgrade state space mismatch")
	}
	if !validatePersistedStatusConsistency(ps.Status, ps.Completed) {
		return nil, true, errors.New("upgrade state status inconsistency")
	}
	if ps.Roles == nil {
		ps.Roles = []RoleUpgradeReport{}
	}
	return &ps, true, nil
}

func writeUpgradeStateFile(dir string, ps *persistedUpgradeState) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("upgrade state directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ps.Version = upgradeStateVersion
	if ps.Roles == nil {
		ps.Roles = []RoleUpgradeReport{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(ps); err != nil {
		return err
	}
	return media.WriteBytesAtomic(upgradeStatePath(dir), buf.Bytes())
}

// PeekDataDir extracts and resolves data_dir from core_service JSON without
// calling config.Load or os.Stat on any legacy assets_dir.
func PeekDataDir(configPath string) (string, error) {
	if strings.TrimSpace(configPath) == "" {
		return "", nil
	}
	absCfg, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(absCfg)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var partial struct {
		DataDir string `json:"data_dir"`
	}
	if err := json.Unmarshal(raw, &partial); err != nil {
		return "", fmt.Errorf("parse core config data_dir: %w", err)
	}
	dd := strings.TrimSpace(partial.DataDir)
	if envDD := strings.TrimSpace(os.Getenv("TOKILIFE_DATA_DIR")); envDD != "" {
		dd = envDD
	}
	if dd == "" {
		return "", nil
	}
	if !filepath.IsAbs(dd) {
		dd = filepath.Join(filepath.Dir(absCfg), dd)
	}
	if resolved, err := filepath.EvalSymlinks(dd); err == nil {
		dd = resolved
	}
	return filepath.Clean(dd), nil
}

// PeekManagerSpaceID extracts space_id from a local manager credential file
// without touching legacy assets directories or Core.
func PeekManagerSpaceID(credPath string) string {
	if strings.TrimSpace(credPath) == "" {
		return ""
	}
	raw, err := os.ReadFile(credPath)
	if err != nil {
		return ""
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var partial struct {
		SpaceID string `json:"space_id"`
	}
	if err := json.Unmarshal(raw, &partial); err != nil {
		return ""
	}
	return strings.TrimSpace(partial.SpaceID)
}

// IsSpaceUpgradeCompletedInDataDir checks the completion marker directly inside
// dataDir/legacy-album-upgrade without loading full core_service config or
// touching any legacy assets directory.
func IsSpaceUpgradeCompletedInDataDir(dataDir, spaceID string) (bool, *UpgradeReport, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, nil, nil
	}
	dir := filepath.Join(filepath.Clean(dataDir), "legacy-album-upgrade")
	ps, exists, err := readUpgradeStateFile(dir, strings.TrimSpace(spaceID))
	if err != nil {
		return false, nil, err
	}
	if !exists || !ps.Completed {
		return false, nil, nil
	}
	rep := ps.toReport()
	return true, &rep, nil
}

// IsSpaceUpgradeCompleted reports whether the space-level completion marker is
// atomically persisted and valid for the given spaceID. It never enumerates
// legacy directories or contacts Core.
func IsSpaceUpgradeCompleted(cfg *config.ServiceConfig, spaceID string) (bool, *UpgradeReport, error) {
	if cfg == nil || strings.TrimSpace(cfg.DataDir) == "" {
		return false, nil, nil
	}
	return IsSpaceUpgradeCompletedInDataDir(cfg.DataDir, spaceID)
}

// ReadUpgradeStatusInDataDir returns a read-only sanitized snapshot from disk
// without loading full config, acquiring the lock, scanning legacy directories,
// or contacting Core.
func ReadUpgradeStatusInDataDir(dataDir, spaceID string) UpgradeReport {
	sp := strings.TrimSpace(spaceID)
	if strings.TrimSpace(dataDir) == "" {
		return UpgradeReport{
			Status:  UpgradeStateIdle,
			SpaceID: sp,
			Roles:   []RoleUpgradeReport{},
		}
	}
	dir := filepath.Join(filepath.Clean(dataDir), "legacy-album-upgrade")
	ps, exists, err := readUpgradeStateFile(dir, sp)
	if err != nil {
		return UpgradeReport{
			Status:     UpgradeStateBlocked,
			SpaceID:    sp,
			ReasonCode: "state_corrupt",
			Retryable:  false,
			Roles:      []RoleUpgradeReport{},
		}
	}
	if !exists {
		return UpgradeReport{
			Status:  UpgradeStateIdle,
			SpaceID: sp,
			Roles:   []RoleUpgradeReport{},
		}
	}
	return ps.toReport()
}

// ReadUpgradeStatus returns a read-only sanitized snapshot from disk without
// acquiring the lock, scanning legacy directories, or contacting Core.
func ReadUpgradeStatus(cfg *config.ServiceConfig, spaceID string) UpgradeReport {
	if cfg == nil || strings.TrimSpace(cfg.DataDir) == "" {
		return UpgradeReport{
			Status:  UpgradeStateIdle,
			SpaceID: strings.TrimSpace(spaceID),
			Roles:   []RoleUpgradeReport{},
		}
	}
	return ReadUpgradeStatusInDataDir(cfg.DataDir, spaceID)
}

// ApplyLocked runs Apply assuming the caller already holds the exclusive
// upgrade lock for cfg.DataDir. It never re-acquires the lock.
func ApplyLocked(ctx context.Context, cfg *config.ServiceConfig, baseURL, credPath, sourceChar, mapChar string) (*ApplyResult, error) {
	return applyLockedWithCred(ctx, cfg, baseURL, credPath, sourceChar, mapChar)
}

// Status returns the current in-memory sanitized snapshot. It never scans,
// retries, or mutates state.
func (r *UpgradeRunner) Status() UpgradeReport {
	r.mu.RLock()
	defer r.mu.RUnlock()
	roles := make([]RoleUpgradeReport, len(r.status.Roles))
	copy(roles, r.status.Roles)
	rep := r.status
	rep.Roles = roles
	return rep
}

func (r *UpgradeRunner) setStatus(rep UpgradeReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	roles := make([]RoleUpgradeReport, len(rep.Roles))
	copy(roles, rep.Roles)
	rep.Roles = roles
	r.status = rep
}

func (r *UpgradeRunner) persistReport(rep UpgradeReport) error {
	rep.UpdatedAt = r.now().UTC().Format(time.RFC3339)
	if rep.Completed && rep.CompletedAt == "" {
		rep.CompletedAt = rep.UpdatedAt
	}
	if !rep.Completed {
		rep.CompletedAt = ""
	}
	ps := &persistedUpgradeState{
		Version:     upgradeStateVersion,
		SpaceID:     rep.SpaceID,
		Status:      rep.Status,
		Completed:   rep.Completed,
		CompletedAt: rep.CompletedAt,
		UpdatedAt:   rep.UpdatedAt,
		ReasonCode:  rep.ReasonCode,
		Retryable:   rep.Retryable,
		Roles:       rep.Roles,
	}
	if err := writeUpgradeStateFile(r.stateDir, ps); err != nil {
		return err
	}
	r.setStatus(rep)
	return nil
}

// RunOnce executes the one-time legacy album upgrade check and migration for
// this data space. Check and write share the same exclusive lock boundary.
// Process-level errors are returned separately; per-role errors are recorded in
// the returned UpgradeReport so other roles continue safely.
func (r *UpgradeRunner) RunOnce(ctx context.Context) (UpgradeReport, error) {
	if err := ctx.Err(); err != nil {
		rep := r.Status()
		rep.Status = UpgradeStateFailed
		rep.ReasonCode = "cancelled"
		rep.Retryable = true
		rep.Completed = false
		return rep, err
	}

	// Fast path: if completion marker is already persisted and valid, return
	// immediately without locking, scanning legacy directories, or calling Core.
	if r.stateDir != "" {
		ps, exists, err := readUpgradeStateFile(r.stateDir, r.spaceID)
		if err != nil {
			rep := UpgradeReport{
				Status:     UpgradeStateBlocked,
				SpaceID:    r.spaceID,
				Completed:  false,
				ReasonCode: "state_corrupt",
				Retryable:  false,
				Roles:      []RoleUpgradeReport{},
			}
			r.setStatus(rep)
			return rep, err
		}
		if exists && ps.Completed {
			rep := ps.toReport()
			r.setStatus(rep)
			return rep, nil
		}
	}

	// No legacy service config at all => silent none completion (if state dir exists).
	if r.cfg == nil {
		rep := UpgradeReport{
			Status:    UpgradeStateNone,
			SpaceID:   r.spaceID,
			Completed: true,
			Roles:     []RoleUpgradeReport{},
		}
		if r.stateDir != "" {
			if err := r.persistReport(rep); err != nil {
				return rep, err
			}
			return r.Status(), nil
		}
		r.setStatus(rep)
		return rep, nil
	}

	lock, err := AcquireLock(r.cfg)
	if err != nil {
		if errors.Is(err, ErrUpgradeRunning) {
			rep := r.Status()
			if rep.Status == UpgradeStateIdle {
				rep.Status = UpgradeStateRunning
			}
			rep.ReasonCode = "upgrade_busy"
			rep.Retryable = true
			rep.Completed = false
			return rep, err
		}
		rep := UpgradeReport{
			Status:     UpgradeStateFailed,
			SpaceID:    r.spaceID,
			ReasonCode: "lock_failed",
			Retryable:  true,
			Roles:      []RoleUpgradeReport{},
		}
		r.setStatus(rep)
		return rep, err
	}
	defer lock.Release()

	// Re-check completion marker under the exclusive lock so concurrent callers
	// never duplicate work after the first caller finishes.
	if r.stateDir != "" {
		ps, exists, rerr := readUpgradeStateFile(r.stateDir, r.spaceID)
		if rerr != nil {
			rep := UpgradeReport{
				Status:     UpgradeStateBlocked,
				SpaceID:    r.spaceID,
				Completed:  false,
				ReasonCode: "state_corrupt",
				Retryable:  false,
				Roles:      []RoleUpgradeReport{},
			}
			r.setStatus(rep)
			return rep, rerr
		}
		if exists && ps.Completed {
			rep := ps.toReport()
			r.setStatus(rep)
			return rep, nil
		}
	}

	r.setStatus(UpgradeReport{
		Status:  UpgradeStateRunning,
		SpaceID: r.spaceID,
		Roles:   []RoleUpgradeReport{},
	})

	// Empty legacy character list => silent none completion.
	if len(r.cfg.CharacterOrder) == 0 && len(r.cfg.Characters) == 0 {
		rep := UpgradeReport{
			Status:    UpgradeStateNone,
			SpaceID:   r.spaceID,
			Completed: true,
			Roles:     []RoleUpgradeReport{},
		}
		if err := r.persistReport(rep); err != nil {
			return rep, err
		}
		return r.Status(), nil
	}

	// Quick local check: if no character has a readable manifest or state file,
	// finish silently as "none" without even requiring manager credentials.
	sourceChars := r.sortedSourceChars()
	if !r.hasAnyLegacySource(sourceChars) {
		rep := UpgradeReport{
			Status:    UpgradeStateNone,
			SpaceID:   r.spaceID,
			Completed: true,
			Roles:     []RoleUpgradeReport{},
		}
		if err := r.persistReport(rep); err != nil {
			return rep, err
		}
		return r.Status(), nil
	}

	id, client, err := r.resolveIdentityAndClient()
	if err != nil {
		rep := UpgradeReport{
			Status:     UpgradeStateBlocked,
			SpaceID:    r.spaceID,
			ReasonCode: "manager_not_configured",
			Retryable:  false,
			Roles:      []RoleUpgradeReport{},
		}
		_ = r.persistReport(rep)
		return r.Status(), err
	}
	if r.spaceID != "" && id.SpaceID != "" && r.spaceID != id.SpaceID {
		rep := UpgradeReport{
			Status:     UpgradeStateBlocked,
			SpaceID:    r.spaceID,
			ReasonCode: "manager_space_mismatch",
			Retryable:  false,
			Roles:      []RoleUpgradeReport{},
		}
		_ = r.persistReport(rep)
		return r.Status(), errors.New("manager_space_mismatch")
	}

	me, err := r.waitForCoreReady(ctx, client)
	if err != nil {
		code := "core_unavailable"
		status := UpgradeStateFailed
		retryable := true
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			code = "cancelled"
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
			code = "manager_unauthorized"
			status = UpgradeStateBlocked
			retryable = false
		}
		rep := UpgradeReport{
			Status:     status,
			SpaceID:    r.spaceID,
			Completed:  false,
			ReasonCode: code,
			Retryable:  retryable,
			Roles:      []RoleUpgradeReport{},
		}
		_ = r.persistReport(rep)
		return r.Status(), err
	}
	if len(me.Identity.SpaceIDs) > 0 && id.SpaceID != "" && !containsString(me.Identity.SpaceIDs, id.SpaceID) {
		rep := UpgradeReport{
			Status:     UpgradeStateBlocked,
			SpaceID:    r.spaceID,
			Completed:  false,
			ReasonCode: "manager_space_mismatch",
			Retryable:  false,
			Roles:      []RoleUpgradeReport{},
		}
		_ = r.persistReport(rep)
		return r.Status(), errors.New("manager_space_mismatch")
	}

	roleReports := make([]RoleUpgradeReport, 0, len(sourceChars))
	totalScanned := 0
	totalVerified := 0
	totalAdded := 0
	rolesOK := 0
	rolesBlocked := 0
	rolesFailed := 0
	rolesRetryable := 0

	for _, sourceChar := range sourceChars {
		if ctx.Err() != nil {
			roleReports = append(roleReports, RoleUpgradeReport{
				DisplayName: r.displayNameFor(sourceChar),
				ReasonCode:  "cancelled",
				Retryable:   true,
			})
			rolesFailed++
			rolesRetryable++
			continue
		}

		rr, refreshMe := r.processOneRoleLocked(ctx, client, id, me, sourceChar)
		if refreshMe {
			if updatedMe, merr := client.GetMe(ctx); merr == nil {
				me = updatedMe
			}
		}
		roleReports = append(roleReports, rr)
		totalScanned += rr.Scanned
		totalVerified += rr.PreviouslyVerified
		totalAdded += rr.Added
		if rr.ReasonCode == "" && rr.Pending == 0 {
			rolesOK++
		} else if rr.Retryable {
			rolesFailed++
			rolesRetryable++
		} else {
			rolesBlocked++
		}
	}

	rep := UpgradeReport{
		SpaceID: r.spaceID,
		Roles:   roleReports,
	}
	switch {
	case rolesBlocked == 0 && rolesFailed == 0 && ctx.Err() == nil:
		if totalScanned == 0 && totalVerified == 0 && totalAdded == 0 {
			rep.Status = UpgradeStateNone
		} else {
			rep.Status = UpgradeStateCompleted
		}
		rep.Completed = true
	case (totalVerified > 0 || totalAdded > 0 || rolesOK > 0) && (rolesBlocked > 0 || rolesFailed > 0):
		rep.Status = UpgradeStatePartial
		rep.Completed = false
		rep.Retryable = rolesRetryable > 0
		rep.ReasonCode = firstNonEmptyReason(roleReports)
	case rolesBlocked > 0:
		rep.Status = UpgradeStateBlocked
		rep.Completed = false
		rep.Retryable = false
		rep.ReasonCode = firstNonEmptyReason(roleReports)
	default:
		rep.Status = UpgradeStateFailed
		rep.Completed = false
		rep.Retryable = rolesRetryable > 0
		rep.ReasonCode = firstNonEmptyReason(roleReports)
	}

	if err := r.persistReport(rep); err != nil {
		return rep, err
	}
	return r.Status(), nil
}

func (r *UpgradeRunner) sortedSourceChars() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(r.cfg.Characters))
	for _, ch := range r.cfg.CharacterOrder {
		if ch != "" && !seen[ch] {
			seen[ch] = true
			out = append(out, ch)
		}
	}
	for ch := range r.cfg.Characters {
		if ch != "" && !seen[ch] {
			seen[ch] = true
			out = append(out, ch)
		}
	}
	sort.Strings(out)
	return out
}

func (r *UpgradeRunner) displayNameFor(sourceChar string) string {
	return defaultDisplayNameFor(sourceChar)
}

func (r *UpgradeRunner) hasAnyLegacySource(sourceChars []string) bool {
	for _, ch := range sourceChars {
		if _, exists, err := LoadState(r.cfg, ch); err != nil || exists {
			return true
		}
		plan := BuildCharacterPlan(r.cfg, ch)
		if plan.ManifestReadable || plan.EntryCount > 0 {
			return true
		}
		if plan.ManifestPath != "" {
			if _, err := os.Stat(plan.ManifestPath); err == nil {
				return true
			}
		}
	}
	return false
}

func (r *UpgradeRunner) resolveIdentityAndClient() (ManagerIdentity, *Client, error) {
	if r.managerCredFile == "" {
		return ManagerIdentity{}, nil, errors.New("manager credential file is required")
	}
	id, err := requireManager(r.cfg, r.managerCredFile)
	if err != nil {
		return ManagerIdentity{}, nil, err
	}
	if r.client != nil {
		return id, r.client, nil
	}
	baseURL := r.coreBaseURL
	if baseURL == "" {
		baseURL = "http://127.0.0.1:7866"
	}
	c := NewClient(baseURL, id.Token)
	if r.httpClient != nil {
		c.HTTP = r.httpClient
	}
	return id, c, nil
}

func (r *UpgradeRunner) waitForCoreReady(ctx context.Context, client *Client) (*MeResponse, error) {
	deadline := r.now().Add(r.coreReadyTimeout)
	delay := r.backoffBase
	var lastErr error
	for {
		me, err := client.GetMe(ctx)
		if err == nil {
			return me, nil
		}
		lastErr = err
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		remaining := time.Until(deadline)
		if r.now().After(deadline) || remaining <= 0 {
			return nil, lastErr
		}
		wait := delay
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		delay *= 2
		if delay > r.backoffMax {
			delay = r.backoffMax
		}
	}
}

func (r *UpgradeRunner) processOneRoleLocked(ctx context.Context, client *Client, id ManagerIdentity, me *MeResponse, sourceChar string) (RoleUpgradeReport, bool) {
	plan := BuildCharacterPlan(r.cfg, sourceChar)
	rr := RoleUpgradeReport{
		DisplayName: plan.DisplayName,
		Scanned:     plan.EntryCount,
	}
	if rr.DisplayName == "" {
		rr.DisplayName = r.displayNameFor(sourceChar)
	}

	st, exists, lerr := LoadState(r.cfg, sourceChar)
	if lerr != nil {
		rr.ReasonCode = "state_corrupt"
		rr.Retryable = false
		return rr, false
	}

	if !plan.ManifestReadable {
		if !exists {
			if _, serr := os.Stat(plan.ManifestPath); os.IsNotExist(serr) {
				rr.Scanned = 0
				return rr, false
			}
		}
		rr.ReasonCode = "manifest_unreadable"
		rr.Retryable = false
		return rr, false
	}
	if !plan.ManifestValid {
		rr.ReasonCode = "manifest_invalid"
		rr.Retryable = false
		return rr, false
	}
	// Check conflict / rejected / pending BEFORE HasImportableWork(), because a
	// manifest containing only conflict or rejected items must never be treated
	// as an empty source or marked globally completed.
	if plan.Conflict > 0 {
		rr.Pending = plan.Conflict + plan.Pending + plan.Rejected
		rr.ReasonCode = "content_conflict"
		rr.Retryable = false
		return rr, false
	}
	if plan.Rejected > 0 {
		rr.Pending = plan.Pending + plan.Rejected
		rr.ReasonCode = "manifest_invalid"
		rr.Retryable = false
		return rr, false
	}
	if plan.Pending > 0 {
		rr.Pending = plan.Pending
		rr.ReasonCode = "plan_incomplete"
		rr.Retryable = false
		return rr, false
	}
	if !plan.HasImportableWork() {
		rr.Scanned = plan.EntryCount
		return rr, false
	}

	ApplyStateOverlay(plan, st)
	ready := plan.ReadyItems()
	totalActionable := len(ready) + plan.Conflict + plan.Pending + plan.Rejected
	if plan.Conflict > 0 {
		verifiedCount := countMatchingReceipts(ready, st)
		rr.PreviouslyVerified = verifiedCount
		rr.Pending = totalActionable - verifiedCount
		if rr.Pending < 0 {
			rr.Pending = 0
		}
		rr.ReasonCode = "content_conflict"
		rr.Retryable = false
		return rr, false
	}

	if plan.Pending > 0 || plan.Rejected > 0 {
		verifiedCount := countMatchingReceipts(ready, st)
		rr.PreviouslyVerified = verifiedCount
		rr.Pending = totalActionable - verifiedCount
		if rr.Pending < 0 {
			rr.Pending = 0
		}
		rr.ReasonCode = "plan_incomplete"
		rr.Retryable = false
		return rr, false
	}

	// Count receipts matching current manifest items (purpose + sha256 + version_id).
	receiptsMatched := countMatchingReceipts(ready, st)

	// Zero-write verification path: all ready items already have matching receipts
	// and a mapped target character/album. Never call R02/R03/R07 here, and never
	// fail just because the user has already enabled chat/sharing/generation.
	if st != nil && st.Target.CharacterID != "" && st.Target.AlbumID != "" && receiptsMatched == len(ready) {
		verified, reason, retryable := verifyPreviouslyImportedLocked(ctx, client, id, me, plan, st)
		if reason != "" {
			rr.PreviouslyVerified = verified
			rr.Pending = len(ready) - verified
			if rr.Pending < 0 {
				rr.Pending = 0
			}
			rr.ReasonCode = reason
			rr.Retryable = retryable
			return rr, false
		}
		rr.PreviouslyVerified = len(ready)
		rr.Added = 0
		rr.Pending = 0
		return rr, false
	}

	// Before entering the write path, guard against revoked/missing items or
	// disappeared mapped targets: NEVER re-create or restore them.
	if st != nil && st.Target.CharacterID != "" {
		ch := findCharacter(me.Characters, st.Target.CharacterID)
		if ch == nil {
			rr.PreviouslyVerified = receiptsMatched
			rr.Pending = len(ready) - receiptsMatched
			rr.ReasonCode = "target_missing"
			rr.Retryable = false
			return rr, false
		}
		if st.Target.AlbumID != "" {
			if ch.AlbumID == nil || *ch.AlbumID != st.Target.AlbumID {
				rr.PreviouslyVerified = receiptsMatched
				rr.Pending = len(ready) - receiptsMatched
				rr.ReasonCode = "target_mismatch"
				rr.Retryable = false
				return rr, false
			}
			seen, serr := listCurrentVersionsByPurpose(ctx, client, st.Target.AlbumID)
			if serr != nil {
				rr.PreviouslyVerified = receiptsMatched
				rr.Pending = len(ready) - receiptsMatched
				rr.ReasonCode = "core_unavailable"
				rr.Retryable = true
				return rr, false
			}
			for _, rec := range st.Items {
				if rec.VersionID == "" {
					continue
				}
				if _, ok := seen[rec.VersionID]; !ok {
					rr.PreviouslyVerified = receiptsMatched
					rr.Pending = len(ready) - receiptsMatched
					rr.ReasonCode = "version_revoked_or_missing"
					rr.Retryable = false
					return rr, false
				}
			}
		}
	}

	// Write path: share the exact same exclusive lock via applyCharacterLocked.
	res, err := applyCharacterLocked(ctx, r.cfg, client, id, me, plan, st, "")
	if err != nil {
		code, retryable := classifyApplyError(err)
		rr.PreviouslyVerified = receiptsMatched
		rr.Pending = len(ready) - receiptsMatched
		if rr.Pending < 0 {
			rr.Pending = 0
		}
		rr.ReasonCode = code
		rr.Retryable = retryable
		return rr, false
	}

	rr.Added = res.Created + res.Reused
	rr.PreviouslyVerified = res.Replayed
	rr.Pending = res.Failed + res.Conflicts + res.Pending + res.Rejected
	if !res.Complete {
		if ctx.Err() != nil {
			rr.ReasonCode = "cancelled"
			rr.Retryable = true
		} else if res.Conflicts > 0 {
			rr.ReasonCode = "content_conflict"
			rr.Retryable = false
		} else if res.Failed > 0 {
			rr.ReasonCode = "import_failed"
			rr.Retryable = true
		} else {
			rr.ReasonCode = "verification_failed"
			rr.Retryable = false
		}
		return rr, res.Target.CharacterID != ""
	}
	return rr, true
}

func countMatchingReceipts(ready []ItemPlan, st *State) int {
	if st == nil || len(st.Items) == 0 {
		return 0
	}
	n := 0
	for _, it := range ready {
		rec, ok := st.Items[it.ItemID]
		if !ok {
			continue
		}
		if rec.Status == "imported" && rec.VersionID != "" && rec.SHA256 == it.SHA256 && rec.Purpose == it.Purpose {
			n++
		}
	}
	return n
}

func listCurrentVersionsByPurpose(ctx context.Context, client *Client, albumID string) (map[string]SearchItem, error) {
	seen := make(map[string]SearchItem)
	for _, purpose := range []string{PurposeDaily, PurposeTryOn} {
		cursor := ""
		for page := 0; page < 100; page++ {
			resp, err := client.Search(ctx, albumID, SearchRequest{
				Purpose: purpose,
				History: "any",
				Limit:   10,
				Cursor:  cursor,
			})
			if err != nil {
				return nil, err
			}
			for _, item := range resp.Items {
				seen[item.VersionID] = item
			}
			if resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
		}
	}
	return seen, nil
}

// verifyPreviouslyImportedLocked verifies an already-imported character/album
// strictly via read-only routes (R01/R09/R17) and local original SHA-256.
// Unlike strict post-create VerifyUpgrade, it allows sharing/generation/grants
// and non-unshared history because the user may already be using the album in chat.
func verifyPreviouslyImportedLocked(ctx context.Context, client *Client, id ManagerIdentity, me *MeResponse, plan *CharacterPlan, st *State) (verified int, reasonCode string, retryable bool) {
	if st == nil || st.Target.CharacterID == "" || st.Target.AlbumID == "" {
		return 0, "target_missing", false
	}
	if st.Target.ManagerID != "" && st.Target.ManagerID != id.ManagerID {
		return 0, "target_mismatch", false
	}
	if st.Target.SpaceID != "" && st.Target.SpaceID != id.SpaceID {
		return 0, "target_mismatch", false
	}
	ch := findCharacter(me.Characters, st.Target.CharacterID)
	if ch == nil {
		return 0, "target_missing", false
	}
	if ch.SpaceID != "" && ch.SpaceID != id.SpaceID {
		return 0, "target_mismatch", false
	}
	if ch.AlbumID == nil || *ch.AlbumID != st.Target.AlbumID {
		return 0, "target_mismatch", false
	}

	ready := plan.ReadyItems()
	expected := make(map[string]ItemPlan, len(ready))
	for _, it := range ready {
		rec, ok := st.Items[it.ItemID]
		if !ok || rec.VersionID == "" || rec.SHA256 != it.SHA256 || rec.Purpose != it.Purpose {
			return 0, "verification_failed", false
		}
		expected[rec.VersionID] = it
	}

	seen, err := listCurrentVersionsByPurpose(ctx, client, st.Target.AlbumID)
	if err != nil {
		return 0, "core_unavailable", true
	}

	for vid, exp := range expected {
		item, ok := seen[vid]
		if !ok {
			return verified, "version_revoked_or_missing", false
		}
		if item.Availability != "current" {
			return verified, "version_revoked_or_missing", false
		}
		if item.VisualSummary != exp.VisualSummary {
			return verified, "verification_failed", false
		}
	}

	for _, it := range ready {
		rec := st.Items[it.ItemID]
		if !verifyItemFields(ctx, client, st.Target.AlbumID, it, rec.VersionID) {
			return verified, "verification_failed", false
		}
		data, rerr := os.ReadFile(it.AbsPath)
		if rerr != nil {
			return verified, "original_unreadable", false
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != it.SHA256 {
			return verified, "content_conflict", false
		}
		verified++
	}

	// Verify stored R17 media bytes match expected SHA-256 for each unique version.
	checkedMedia := map[string]bool{}
	for _, it := range ready {
		rec := st.Items[it.ItemID]
		if checkedMedia[rec.VersionID] {
			continue
		}
		headerSha, body, merr := client.PreviewMedia(ctx, st.Target.AlbumID, rec.VersionID)
		if merr != nil {
			return 0, "media_unavailable", true
		}
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != it.SHA256 || headerSha != it.SHA256 {
			return 0, "media_mismatch", false
		}
		checkedMedia[rec.VersionID] = true
	}

	return len(ready), "", false
}

func classifyApplyError(err error) (reasonCode string, retryable bool) {
	if err == nil {
		return "", false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "cancelled", true
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "sharing_enabled"):
		return "sharing_enabled", false
	case strings.Contains(msg, "generation_enabled"):
		return "generation_enabled", false
	case strings.Contains(msg, "active_grant_exists"):
		return "active_grant_exists", false
	case strings.Contains(msg, "existing_v2_characters_require_mapping"):
		return "ambiguous_target", false
	case strings.Contains(msg, "mapped_character_missing"):
		return "target_missing", false
	case strings.Contains(msg, "mapped_album_mismatch"), strings.Contains(msg, "mapped_character_mismatch"),
		strings.Contains(msg, "mapped_manager_mismatch"), strings.Contains(msg, "mapped_space_mismatch"),
		strings.Contains(msg, "mapped_character_space_mismatch"):
		return "target_mismatch", false
	case strings.Contains(msg, "album_exists_without_mapping"):
		return "existing_album_conflict", false
	case strings.Contains(msg, "target_blocked:"):
		return "target_blocked", false
	case strings.Contains(msg, "manager_unauthorized"), strings.Contains(msg, "401"), strings.Contains(msg, "403"):
		return "manager_unauthorized", false
	case strings.Contains(msg, "manager_not_configured"):
		return "manager_not_configured", false
	case strings.Contains(msg, "upgrade lock"), errors.Is(err, ErrUpgradeRunning):
		return "upgrade_busy", true
	default:
		return "import_failed", true
	}
}

func firstNonEmptyReason(roles []RoleUpgradeReport) string {
	for _, r := range roles {
		if r.ReasonCode != "" {
			return r.ReasonCode
		}
	}
	return ""
}
