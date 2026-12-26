package v2store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Generation execution storage errors (slice 4).
var (
	ErrLeaseConflict      = errors.New("v2store: generation lease conflict")
	ErrGenerationConflict = errors.New("v2store: generation state conflict")
)

// GenerationRow is one persisted generation task row.
type GenerationRow struct {
	TaskID                string
	OwnerID               string
	CharacterID           string
	AlbumID               string
	GapDigest             string
	TriggerKind           string
	State                 string
	ConsentSnapshotJSON   sql.NullString
	ProviderRef           sql.NullString
	Model                 sql.NullString
	DispatchKey           sql.NullString
	RemoteJobID           sql.NullString
	OutputVersionID       sql.NullString
	EstimateUnits         int64
	QuotaDay              string
	QuotaTimezone         string
	DispatchedMs          sql.NullInt64
	BlockReleasedMs       sql.NullInt64
	QuotaReleasedMs       sql.NullInt64
	Reason                sql.NullString
	CreatedMs             int64
	UpdatedMs             int64
	Revision              int64
	RequestJSON           sql.NullString
	ReferenceVersionsJSON sql.NullString
	LeaseID               sql.NullString
	LeaseWorker           sql.NullString
	LeaseExpiresMs        sql.NullInt64
	OutputRef             sql.NullString
	OutputSha256          sql.NullString
	CheckDeadlineMs       sql.NullInt64
	NextCheckMs           sql.NullInt64
	PollAttempts          int64

	CharacterLifecycleEpoch int64
}

const generationColumns = `task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state,
	consent_snapshot_json, provider_ref, model, dispatch_key, remote_job_id, output_version_id,
	estimate_units, quota_day, quota_timezone, dispatched_ms, block_released_ms, quota_released_ms,
	reason, created_ms, updated_ms, revision, request_json, reference_versions_json,
	lease_id, lease_worker, lease_expires_ms, output_ref, output_sha256, check_deadline_ms, next_check_ms, poll_attempts, character_lifecycle_epoch`

func scanGeneration(scanner rowScanner) (*GenerationRow, error) {
	var g GenerationRow
	err := scanner.Scan(
		&g.TaskID, &g.OwnerID, &g.CharacterID, &g.AlbumID, &g.GapDigest, &g.TriggerKind, &g.State,
		&g.ConsentSnapshotJSON, &g.ProviderRef, &g.Model, &g.DispatchKey, &g.RemoteJobID, &g.OutputVersionID,
		&g.EstimateUnits, &g.QuotaDay, &g.QuotaTimezone, &g.DispatchedMs, &g.BlockReleasedMs, &g.QuotaReleasedMs,
		&g.Reason, &g.CreatedMs, &g.UpdatedMs, &g.Revision, &g.RequestJSON, &g.ReferenceVersionsJSON,
		&g.LeaseID, &g.LeaseWorker, &g.LeaseExpiresMs, &g.OutputRef, &g.OutputSha256,
		&g.CheckDeadlineMs, &g.NextCheckMs, &g.PollAttempts, &g.CharacterLifecycleEpoch,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (g *GenerationRow) leaseActive(nowMs int64) bool {
	return g.LeaseID.Valid && g.LeaseExpiresMs.Valid && g.LeaseExpiresMs.Int64 > nowMs
}

// InsertGenerationTx inserts one new queued generation task in the caller's
// short write transaction together with its receipt.
func (s *Store) InsertGenerationTx(tx *WriteTx, g GenerationRow) error {
	_, err := tx.Tx().Exec(
		`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state,
			consent_snapshot_json, provider_ref, model, estimate_units, quota_day, quota_timezone,
			reason, request_json, reference_versions_json, created_ms, updated_ms, revision, character_lifecycle_epoch)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,
			(SELECT lifecycle_epoch FROM characters WHERE owner_id = ? AND character_id = ? AND `+activeCharacter+`))`,
		g.TaskID, g.OwnerID, g.CharacterID, g.AlbumID, g.GapDigest, g.TriggerKind, g.State,
		nullable(g.ConsentSnapshotJSON.String), nullable(g.ProviderRef.String), nullable(g.Model.String),
		g.EstimateUnits, g.QuotaDay, g.QuotaTimezone,
		nullable(g.Reason.String), nullable(g.RequestJSON.String), nullable(g.ReferenceVersionsJSON.String),
		g.CreatedMs, g.UpdatedMs, 1, g.OwnerID, g.CharacterID,
	)
	if err != nil {
		return fmt.Errorf("v2store: insert generation: %w", err)
	}
	return nil
}

// GetGenerationByID loads one task by globally unique id.
func (s *Store) GetGenerationByID(taskID string) (*GenerationRow, error) {
	return scanGeneration(s.db.QueryRow(
		`SELECT `+generationColumns+` FROM generations WHERE task_id = ?`, taskID))
}

// GetGenerationInAlbum loads one task strictly scoped to owner and album.
func (s *Store) GetGenerationInAlbum(ownerID, albumID, taskID string) (*GenerationRow, error) {
	return scanGeneration(s.db.QueryRow(
		`SELECT `+generationColumns+` FROM generations
		 WHERE task_id = ? AND owner_id = ? AND album_id = ?`, taskID, ownerID, albumID))
}

// GetGenerationForUpdateTx loads one task inside a write transaction.
func (s *Store) GetGenerationForUpdateTx(tx *WriteTx, taskID string) (*GenerationRow, error) {
	return scanGeneration(tx.Tx().QueryRow(
		`SELECT `+generationColumns+` FROM generations WHERE task_id = ?`, taskID))
}

// FindInflightForGap returns the one live task occupying a character gap.
func (s *Store) FindInflightForGap(ownerID, characterID, gapDigest string) (*GenerationRow, error) {
	return scanGeneration(s.db.QueryRow(
		`SELECT `+generationColumns+` FROM generations
		 WHERE owner_id = ? AND character_id = ? AND gap_digest = ?
		   AND state IN ('queued','dispatched','remote_running','downloaded') LIMIT 1`,
		ownerID, characterID, gapDigest))
}

// FindUncertainBlocking returns the unreleased uncertain task blocking a gap
// on one quota day.
func (s *Store) FindUncertainBlocking(ownerID, characterID, gapDigest, day string) (*GenerationRow, error) {
	return scanGeneration(s.db.QueryRow(
		`SELECT `+generationColumns+` FROM generations
		 WHERE owner_id = ? AND character_id = ? AND gap_digest = ? AND quota_day = ?
		   AND state = 'failed_uncertain' AND block_released_ms IS NULL LIMIT 1`,
		ownerID, characterID, gapDigest, day))
}

// DayOccupancy counts the quota-occupying tasks of one album on one local day,
// optionally excluding one task id (used when re-evaluating a task's own
// occupation on day rollover).
func (s *Store) DayOccupancy(ownerID, albumID, day, excludeTaskID string) (int, int64, error) {
	q := `SELECT COUNT(*), COALESCE(SUM(estimate_units), 0) FROM generations
	      WHERE owner_id = ? AND album_id = ? AND quota_day = ?
	        AND quota_released_ms IS NULL AND state NOT IN ('failed_refundable','cancelled')`
	args := []any{ownerID, albumID, day}
	if excludeTaskID != "" {
		q += ` AND task_id <> ?`
		args = append(args, excludeTaskID)
	}
	var count int
	var units int64
	if err := s.db.QueryRow(q, args...).Scan(&count, &units); err != nil {
		return 0, 0, fmt.Errorf("v2store: day occupancy: %w", err)
	}
	return count, units, nil
}

// RecentOccupyingTasks returns recent tasks that still occupy quota (any
// quota day) ordered newest first, for rolling-window and min-interval checks.
func (s *Store) RecentOccupyingTasks(ownerID, albumID, excludeTaskID string, limit int) ([]GenerationRow, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	q := `SELECT ` + generationColumns + ` FROM generations
	      WHERE owner_id = ? AND album_id = ?
	        AND quota_released_ms IS NULL AND state NOT IN ('failed_refundable','cancelled')`
	args := []any{ownerID, albumID}
	if excludeTaskID != "" {
		q += ` AND task_id <> ?`
		args = append(args, excludeTaskID)
	}
	q += ` ORDER BY created_ms DESC, task_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: recent occupying generations: %w", err)
	}
	defer rows.Close()
	var out []GenerationRow
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// ListGenerationsForQuery lists one album's tasks, optionally filtered by
// state, newest first (created_ms DESC, task_id DESC).
func (s *Store) ListGenerationsForQuery(ownerID, albumID, state string, limit int) ([]GenerationRow, error) {
	q := `SELECT ` + generationColumns + ` FROM generations WHERE owner_id = ? AND album_id = ?`
	args := []any{ownerID, albumID}
	if state != "" && state != "all" {
		q += ` AND state = ?`
		args = append(args, state)
	}
	q += ` ORDER BY created_ms DESC, task_id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: list generations: %w", err)
	}
	defer rows.Close()
	var out []GenerationRow
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// ClaimGenerationTx tries to claim a specific queued task. Only an unleased or
// expired-lease queued task can be claimed; a queued task that has already
// been dispatched can never be re-claimed.
func (s *Store) ClaimGenerationTx(tx *WriteTx, taskID, leaseID, worker string, nowMs, leaseExpiresMs int64) (*GenerationRow, bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET lease_id = ?, lease_worker = ?, lease_expires_ms = ?, updated_ms = ?
		 WHERE task_id = ? AND state = 'queued' AND dispatched_ms IS NULL
		   AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)`,
		leaseID, worker, leaseExpiresMs, nowMs, taskID, nowMs)
	if err != nil {
		return nil, false, fmt.Errorf("v2store: claim generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if n == 0 {
		return nil, false, nil
	}
	row, err := s.GetGenerationForUpdateTx(tx, taskID)
	if err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// GenerationWorkHint summarizes whether a read-only peek sees any generation
// work eligible to run right now, allowing idle ticks to avoid opening
// BEGIN IMMEDIATE write transactions.
type GenerationWorkHint struct {
	HasDispatchedExpired bool
	HasClaimableQueued   bool
	HasDueRemote         bool
	HasClaimableDownload bool
	HasLateUncertain     bool
}

// Any reports whether any generation engine phase has eligible work.
func (h GenerationWorkHint) Any() bool {
	return h.HasDispatchedExpired || h.HasClaimableQueued || h.HasDueRemote ||
		h.HasClaimableDownload || h.HasLateUncertain
}

// PeekGenerationWork performs one read-only check across generation states so
// idle background ticks do not open write transactions when no work is due.
func (s *Store) PeekGenerationWork(nowMs, lateCutoffMs int64) (GenerationWorkHint, error) {
	var h GenerationWorkHint
	err := s.db.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM generations WHERE state = 'dispatched' AND (lease_expires_ms IS NULL OR lease_expires_ms <= ?)),
		EXISTS(SELECT 1 FROM generations WHERE state = 'queued' AND dispatched_ms IS NULL AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)),
		EXISTS(SELECT 1 FROM generations WHERE state = 'remote_running' AND remote_job_id IS NOT NULL AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?) AND (next_check_ms IS NULL OR next_check_ms <= ?)),
		EXISTS(SELECT 1 FROM generations WHERE state = 'downloaded' AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)),
		EXISTS(SELECT 1 FROM generations WHERE state = 'failed_uncertain' AND output_version_id IS NULL AND updated_ms >= ?)`,
		nowMs, nowMs, nowMs, nowMs, nowMs, lateCutoffMs,
	).Scan(&h.HasDispatchedExpired, &h.HasClaimableQueued, &h.HasDueRemote, &h.HasClaimableDownload, &h.HasLateUncertain)
	if err != nil {
		return GenerationWorkHint{}, fmt.Errorf("v2store: peek generation work: %w", err)
	}
	return h, nil
}

// ClaimNextQueuedTx atomically claims the oldest queued task whose lease is
// absent or expired. It returns (nil, nil) when nothing is claimable.
func (s *Store) ClaimNextQueuedTx(tx *WriteTx, leaseID, worker string, nowMs, leaseExpiresMs int64) (*GenerationRow, error) {
	var taskID string
	err := tx.Tx().QueryRow(
		`SELECT task_id FROM generations
		 WHERE state = 'queued' AND dispatched_ms IS NULL
		   AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)
		 ORDER BY created_ms ASC, task_id ASC LIMIT 1`, nowMs).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("v2store: select queued generation: %w", err)
	}
	row, ok, err := s.ClaimGenerationTx(tx, taskID, leaseID, worker, nowMs, leaseExpiresMs)
	if err != nil || !ok {
		return nil, err
	}
	return row, nil
}

// RenewGenerationLeaseTx extends a still-valid lease for an in-flight task.
// Expired leases, stale lease ids and terminal/queued-after-dispatch tasks
// return ok=false without any write.
func (s *Store) RenewGenerationLeaseTx(tx *WriteTx, taskID, leaseID, worker string, nowMs, newExpiresMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET lease_expires_ms = ?, updated_ms = ?
		 WHERE task_id = ? AND lease_id = ? AND lease_worker = ?
		   AND lease_expires_ms IS NOT NULL AND lease_expires_ms > ?
		   AND state IN ('queued','dispatched','remote_running','downloaded')`,
		newExpiresMs, nowMs, taskID, leaseID, worker, nowMs)
	if err != nil {
		return false, fmt.Errorf("v2store: renew generation lease: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// AuthorizeDispatchTx is the single conditional write that grants the paid
// submission permit: queued -> dispatched, dispatch_key and dispatched_ms are
// written once, and only the current valid lease holder can win.
func (s *Store) AuthorizeDispatchTx(tx *WriteTx, taskID, leaseID, worker, dispatchKey, snapshotJSON, model string, estimateUnits, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = 'dispatched', dispatch_key = ?, dispatched_ms = ?, consent_snapshot_json = ?,
		     estimate_units = ?, model = ?, revision = revision + 1, updated_ms = ?
		 WHERE task_id = ? AND state = 'queued' AND lease_id = ? AND lease_worker = ?
		   AND lease_expires_ms IS NOT NULL AND lease_expires_ms > ? AND dispatched_ms IS NULL`,
		dispatchKey, nowMs, snapshotJSON, estimateUnits, model, nowMs, taskID, leaseID, worker, nowMs)
	if err != nil {
		return false, fmt.Errorf("v2store: authorize dispatch: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ReassignQuotaDayTx atomically moves an undispatched task's quota occupation
// to a new local day after re-validation of the new day's limits.
func (s *Store) ReassignQuotaDayTx(tx *WriteTx, taskID, leaseID, worker, day, tz string, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET quota_day = ?, quota_timezone = ?, updated_ms = ?
		 WHERE task_id = ? AND state = 'queued' AND lease_id = ? AND lease_worker = ?
		   AND lease_expires_ms IS NOT NULL AND lease_expires_ms > ?`,
		day, tz, nowMs, taskID, leaseID, worker, nowMs)
	if err != nil {
		return false, fmt.Errorf("v2store: reassign quota day: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// SetGenerationOutputTx records the validated staged original file reference
// and its digest before the completion transaction.
func (s *Store) SetGenerationOutputTx(tx *WriteTx, taskID, leaseID, outputRef, sha string, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET output_ref = ?, output_sha256 = ?, updated_ms = ?
		 WHERE task_id = ? AND lease_id = ? AND state IN ('dispatched','remote_running','downloaded')`,
		outputRef, sha, nowMs, taskID, leaseID)
	if err != nil {
		return false, fmt.Errorf("v2store: set generation output: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// UpdateGenerationEstimateTx updates estimate_units after actual provider usage
// and output pixels are observed, without altering the v5 schema.
func (s *Store) UpdateGenerationEstimateTx(tx *WriteTx, taskID, leaseID string, estimateUnits, nowMs int64) (bool, error) {
	if estimateUnits < 0 {
		return false, nil
	}
	q := `UPDATE generations SET estimate_units = ?, updated_ms = ?
	      WHERE task_id = ? AND state IN ('dispatched','remote_running','downloaded','failed_uncertain')`
	args := []any{estimateUnits, nowMs, taskID}
	if leaseID != "" {
		q += ` AND lease_id = ?`
		args = append(args, leaseID)
	}
	res, err := tx.Tx().Exec(q, args...)
	if err != nil {
		return false, fmt.Errorf("v2store: update generation estimate: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// MarkGenerationDownloadedTx moves a leased task into downloaded after its
// staged original file and digest are persisted.
func (s *Store) MarkGenerationDownloadedTx(tx *WriteTx, taskID, leaseID string, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET state = 'downloaded', revision = revision + 1, updated_ms = ?
		 WHERE task_id = ? AND lease_id = ? AND state IN ('dispatched','remote_running')
		   AND output_ref IS NOT NULL AND output_sha256 IS NOT NULL`,
		nowMs, taskID, leaseID)
	if err != nil {
		return false, fmt.Errorf("v2store: mark downloaded: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// MarkGenerationRemoteRunningTx persists the accepted asynchronous job id,
// channel snapshot, bounded check deadline and next poll time immediately.
func (s *Store) MarkGenerationRemoteRunningTx(tx *WriteTx, taskID, leaseID, remoteJobID, snapshotJSON string, checkDeadlineMs, nextCheckMs, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = 'remote_running', remote_job_id = ?, consent_snapshot_json = ?,
		     check_deadline_ms = ?, next_check_ms = ?, poll_attempts = 0,
		     revision = revision + 1, updated_ms = ?,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND lease_id = ? AND state = 'dispatched' AND remote_job_id IS NULL`,
		remoteJobID, snapshotJSON, checkDeadlineMs, nextCheckMs, nowMs, taskID, leaseID)
	if err != nil {
		return false, fmt.Errorf("v2store: mark remote running: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ScheduleNextPollTx bumps the persisted poll attempt counter and next check
// time for one leased remote_running task.
func (s *Store) ScheduleNextPollTx(tx *WriteTx, taskID, leaseID string, nextCheckMs, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET next_check_ms = ?, poll_attempts = poll_attempts + 1,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL, updated_ms = ?
		 WHERE task_id = ? AND lease_id = ? AND state = 'remote_running'`,
		nextCheckMs, nowMs, taskID, leaseID)
	if err != nil {
		return false, fmt.Errorf("v2store: schedule next poll: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ScheduleUncertainCheckTx advances the bounded next-check time of one
// failed_uncertain task after a late-evidence reconciliation attempt. It never
// changes state, quota, the remote job reference or the persisted deadline.
func (s *Store) ScheduleUncertainCheckTx(tx *WriteTx, taskID string, nextCheckMs, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET next_check_ms = ?, poll_attempts = poll_attempts + 1, updated_ms = ?
		 WHERE task_id = ? AND state = 'failed_uncertain' AND output_version_id IS NULL`,
		nextCheckMs, nowMs, taskID)
	if err != nil {
		return false, fmt.Errorf("v2store: schedule uncertain check: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ClaimRemoteRunningTx claims one due remote_running task for polling. The
// same remote job id is always reused; only the processing lease changes.
func (s *Store) ClaimRemoteRunningTx(tx *WriteTx, leaseID, worker string, nowMs, leaseExpiresMs int64) (*GenerationRow, error) {
	var taskID string
	err := tx.Tx().QueryRow(
		`SELECT task_id FROM generations
		 WHERE state = 'remote_running' AND remote_job_id IS NOT NULL
		   AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)
		   AND (next_check_ms IS NULL OR next_check_ms <= ?)
		 ORDER BY next_check_ms ASC, created_ms ASC, task_id ASC LIMIT 1`, nowMs, nowMs).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("v2store: select remote generation: %w", err)
	}
	res, err := tx.Tx().Exec(
		`UPDATE generations SET lease_id = ?, lease_worker = ?, lease_expires_ms = ?, updated_ms = ?
		 WHERE task_id = ? AND state = 'remote_running'
		   AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)`,
		leaseID, worker, leaseExpiresMs, nowMs, taskID, nowMs)
	if err != nil {
		return nil, fmt.Errorf("v2store: claim remote generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	row, err := s.GetGenerationForUpdateTx(tx, taskID)
	if err != nil {
		return nil, err
	}
	return row, nil
}

// ReclaimDownloadedTx claims a downloaded task (lease absent/expired) for
// publication recovery. The staged output is always reused.
func (s *Store) ReclaimDownloadedTx(tx *WriteTx, leaseID, worker string, nowMs, leaseExpiresMs int64) (*GenerationRow, error) {
	var taskID string
	err := tx.Tx().QueryRow(
		`SELECT task_id FROM generations
		 WHERE state = 'downloaded'
		   AND (lease_id IS NULL OR lease_expires_ms IS NULL OR lease_expires_ms <= ?)
		 ORDER BY updated_ms ASC, task_id ASC LIMIT 1`, nowMs).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("v2store: select downloaded generation: %w", err)
	}
	res, err := tx.Tx().Exec(
		`UPDATE generations SET lease_id = ?, lease_worker = ?, lease_expires_ms = ?, updated_ms = ?
		 WHERE task_id = ? AND state = 'downloaded'`,
		leaseID, worker, leaseExpiresMs, nowMs, taskID)
	if err != nil {
		return nil, fmt.Errorf("v2store: claim downloaded generation: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	return s.GetGenerationForUpdateTx(tx, taskID)
}

// CompleteGenerationTx atomically registers the output version and marks the
// task completed. It supports the normal downloaded -> completed transition
// and the late-artifact failed_uncertain -> completed transition (which
// bypasses downloaded).
func (s *Store) CompleteGenerationTx(tx *WriteTx, taskID, fromState, versionID string, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = 'completed', output_version_id = ?, revision = revision + 1, updated_ms = ?,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND state = ? AND output_version_id IS NULL`,
		versionID, nowMs, taskID, fromState)
	if err != nil {
		return false, fmt.Errorf("v2store: complete generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// FailGenerationTx moves a leased in-flight task to a terminal failure state.
// quotaReleasedMs is only allowed for failed_refundable.
func (s *Store) FailGenerationTx(tx *WriteTx, taskID, leaseID string, fromStates []string, toState, reason string, quotaReleasedMs sql.NullInt64, nowMs int64) (bool, error) {
	if len(fromStates) == 0 {
		return false, ErrGenerationConflict
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(fromStates)), ",")
	args := []any{toState, reason, nowMs}
	if quotaReleasedMs.Valid {
		args = append(args, quotaReleasedMs.Int64)
	} else {
		args = append(args, nil)
	}
	args = append(args, taskID, leaseID)
	for _, st := range fromStates {
		args = append(args, st)
	}
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = ?, reason = ?, updated_ms = ?, quota_released_ms = ?,
		     revision = revision + 1, lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND lease_id = ? AND state IN (`+placeholders+`)`,
		args...)
	if err != nil {
		return false, fmt.Errorf("v2store: fail generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// FailLeaseIndependentTx moves a task to failed_uncertain when its lease has
// expired and no recoverable remote job id or validated output exists. It is
// the startup/recovery path: it never resets the permit and never resubmits.
func (s *Store) FailLeaseIndependentTx(tx *WriteTx, taskID, fromState, reason string, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = 'failed_uncertain', reason = ?, revision = revision + 1, updated_ms = ?,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND state = ?`,
		reason, nowMs, taskID, fromState)
	if err != nil {
		return false, fmt.Errorf("v2store: mark generation uncertain: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// CancelQueuedTx moves a queued task to cancelled (admin cancel or pre-dispatch
// refusal). Cancelled tasks never occupy quota or submit.
func (s *Store) CancelQueuedTx(tx *WriteTx, taskID, reason string, expectedRevision int64, requireRevision bool, nowMs int64) (bool, error) {
	q := `UPDATE generations
	      SET state = 'cancelled', reason = ?, revision = revision + 1, updated_ms = ?,
	          lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
	      WHERE task_id = ? AND state = 'queued'`
	args := []any{reason, nowMs, taskID}
	if requireRevision {
		q += ` AND revision = ?`
		args = append(args, expectedRevision)
	}
	res, err := tx.Tx().Exec(q, args...)
	if err != nil {
		return false, fmt.Errorf("v2store: cancel queued generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ReleaseGapTx records the one-time manual gap release on a failed_uncertain
// task without touching its quota occupation.
func (s *Store) ReleaseGapTx(tx *WriteTx, taskID, ownerID, albumID string, expectedRevision, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET block_released_ms = ?, revision = revision + 1, updated_ms = ?
		 WHERE task_id = ? AND owner_id = ? AND album_id = ? AND state = 'failed_uncertain'
		   AND block_released_ms IS NULL AND revision = ?`,
		nowMs, nowMs, taskID, ownerID, albumID, expectedRevision)
	if err != nil {
		return false, fmt.Errorf("v2store: release generation gap: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// VerifiedUnusedTx closes a failed_uncertain task as refundable: proof exists
// that nothing was charged and nothing will continue. Original-day quota is
// released exactly once and the task leaves uncertain blocking.
func (s *Store) VerifiedUnusedTx(tx *WriteTx, taskID, ownerID, albumID, reason string, expectedRevision, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = 'failed_refundable', quota_released_ms = ?, reason = ?,
		     revision = revision + 1, updated_ms = ?,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND owner_id = ? AND album_id = ? AND state = 'failed_uncertain'
		   AND quota_released_ms IS NULL AND revision = ?`,
		nowMs, reason, nowMs, taskID, ownerID, albumID, expectedRevision)
	if err != nil {
		return false, fmt.Errorf("v2store: verified unused generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// CloseConsumedTx closes a failed_uncertain task as consumed: quota occupation
// stays, uncertain blocking ends.
func (s *Store) CloseConsumedTx(tx *WriteTx, taskID, ownerID, albumID, reason string, expectedRevision, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = 'failed_consumed', reason = ?, revision = revision + 1, updated_ms = ?,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND owner_id = ? AND album_id = ? AND state = 'failed_uncertain'
		   AND revision = ?`,
		reason, nowMs, taskID, ownerID, albumID, expectedRevision)
	if err != nil {
		return false, fmt.Errorf("v2store: close consumed generation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ListExpiredDispatched returns tasks whose dispatch permit was committed but
// whose worker lease expired without a persisted remote job id.
func (s *Store) ListExpiredDispatched(nowMs int64) ([]GenerationRow, error) {
	rows, err := s.db.Query(
		`SELECT `+generationColumns+` FROM generations
		 WHERE state = 'dispatched' AND remote_job_id IS NULL
		   AND (lease_expires_ms IS NULL OR lease_expires_ms <= ?)
		 ORDER BY updated_ms ASC, task_id ASC LIMIT 50`, nowMs)
	if err != nil {
		return nil, fmt.Errorf("v2store: list expired dispatched: %w", err)
	}
	defer rows.Close()
	var out []GenerationRow
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// ListUncertainWithLocalOutput returns the first bounded batch of uncertain
// tasks that already persisted a verified provider association and a staged
// original digest (late evidence whose asset publication was interrupted).
func (s *Store) ListUncertainWithLocalOutput() ([]GenerationRow, error) {
	return s.ListUncertainWithLocalOutputPage(0, "", 50)
}

// ListUncertainWithLocalOutputPage returns one bounded page of candidates
// ordered by (updated_ms, task_id) strictly after the supplied keyset cursor.
// An empty afterTaskID starts from the beginning; limit is capped at 50 so a
// single tick never performs an unbounded scan.
func (s *Store) ListUncertainWithLocalOutputPage(afterUpdatedMs int64, afterTaskID string, limit int) ([]GenerationRow, error) {
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	q := `SELECT ` + generationColumns + ` FROM generations
	      WHERE state = 'failed_uncertain' AND output_version_id IS NULL
	        AND provider_ref IS NOT NULL AND remote_job_id IS NOT NULL AND dispatch_key IS NOT NULL
	        AND output_ref IS NOT NULL AND output_sha256 IS NOT NULL`
	args := make([]any, 0, 4)
	if afterTaskID != "" {
		q += ` AND (updated_ms > ? OR (updated_ms = ? AND task_id > ?))`
		args = append(args, afterUpdatedMs, afterUpdatedMs, afterTaskID)
	}
	q += ` ORDER BY updated_ms ASC, task_id ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: list uncertain local outputs page: %w", err)
	}
	defer rows.Close()
	out := make([]GenerationRow, 0, limit)
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// ListLateUncertain returns uncertain tasks with a persisted remote job id
// updated since sinceMs, candidates for late-evidence reconciliation.
func (s *Store) ListLateUncertain(sinceMs int64) ([]GenerationRow, error) {
	rows, err := s.db.Query(
		`SELECT `+generationColumns+` FROM generations
		 WHERE state = 'failed_uncertain' AND remote_job_id IS NOT NULL
		   AND provider_ref IS NOT NULL AND dispatch_key IS NOT NULL
		   AND updated_ms >= ?
		 ORDER BY updated_ms ASC, task_id ASC LIMIT 50`, sinceMs)
	if err != nil {
		return nil, fmt.Errorf("v2store: list late uncertain: %w", err)
	}
	defer rows.Close()
	var out []GenerationRow
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// FinalizeLateFailureTx closes a failed_uncertain task with explicit provider
// evidence: not_consumed -> failed_refundable (quota released once); consumed
// failure -> failed_consumed (quota kept). Neither path returns to queued.
func (s *Store) FinalizeLateFailureTx(tx *WriteTx, taskID, toState, reason string, quotaReleasedMs sql.NullInt64, nowMs int64) (bool, error) {
	if toState != "failed_refundable" && toState != "failed_consumed" {
		return false, ErrGenerationConflict
	}
	var rel any
	if toState == "failed_refundable" && quotaReleasedMs.Valid {
		rel = quotaReleasedMs.Int64
	} else {
		rel = nil
	}
	res, err := tx.Tx().Exec(
		`UPDATE generations
		 SET state = ?, reason = ?, quota_released_ms = ?, revision = revision + 1, updated_ms = ?
		 WHERE task_id = ? AND state = 'failed_uncertain' AND output_version_id IS NULL`,
		toState, reason, rel, nowMs, taskID)
	if err != nil {
		return false, fmt.Errorf("v2store: finalize late failure: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// --- transactional read helpers (the store has one connection, so code inside
// a write transaction must never query s.db directly) -------------------------

// ListAssetsByAlbumTx lists every asset version of one character album inside
// the caller's transaction.
func (s *Store) ListAssetsByAlbumTx(tx *WriteTx, ownerID, characterID, albumID string) ([]AssetRow, error) {
	rows, err := tx.Tx().Query(
		`SELECT `+assetColumns+` FROM assets
		 WHERE owner_id = ? AND character_id = ? AND album_id = ?
		 ORDER BY created_ms ASC, version_id ASC`, ownerID, characterID, albumID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list assets tx: %w", err)
	}
	defer rows.Close()
	var out []AssetRow
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// FindInflightForGapTx is the transaction-scoped variant of FindInflightForGap.
func (s *Store) FindInflightForGapTx(tx *WriteTx, ownerID, characterID, gapDigest string) (*GenerationRow, error) {
	return scanGeneration(tx.Tx().QueryRow(
		`SELECT `+generationColumns+` FROM generations
		 WHERE owner_id = ? AND character_id = ? AND gap_digest = ?
		   AND state IN ('queued','dispatched','remote_running','downloaded') LIMIT 1`,
		ownerID, characterID, gapDigest))
}

// FindUncertainBlockingTx is the transaction-scoped variant of
// FindUncertainBlocking.
func (s *Store) FindUncertainBlockingTx(tx *WriteTx, ownerID, characterID, gapDigest, day string) (*GenerationRow, error) {
	return scanGeneration(tx.Tx().QueryRow(
		`SELECT `+generationColumns+` FROM generations
		 WHERE owner_id = ? AND character_id = ? AND gap_digest = ? AND quota_day = ?
		   AND state = 'failed_uncertain' AND block_released_ms IS NULL LIMIT 1`,
		ownerID, characterID, gapDigest, day))
}

// DayOccupancyTx is the transaction-scoped variant of DayOccupancy.
func (s *Store) DayOccupancyTx(tx *WriteTx, ownerID, albumID, day, excludeTaskID string) (int, int64, error) {
	q := `SELECT COUNT(*), COALESCE(SUM(estimate_units), 0) FROM generations
	      WHERE owner_id = ? AND album_id = ? AND quota_day = ?
	        AND quota_released_ms IS NULL AND state NOT IN ('failed_refundable','cancelled')`
	args := []any{ownerID, albumID, day}
	if excludeTaskID != "" {
		q += ` AND task_id <> ?`
		args = append(args, excludeTaskID)
	}
	var count int
	var units int64
	if err := tx.Tx().QueryRow(q, args...).Scan(&count, &units); err != nil {
		return 0, 0, fmt.Errorf("v2store: day occupancy tx: %w", err)
	}
	return count, units, nil
}

// RecentOccupyingTasksTx is the transaction-scoped variant of
// RecentOccupyingTasks.
func (s *Store) RecentOccupyingTasksTx(tx *WriteTx, ownerID, albumID, excludeTaskID string, limit int) ([]GenerationRow, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	q := `SELECT ` + generationColumns + ` FROM generations
	      WHERE owner_id = ? AND album_id = ?
	        AND quota_released_ms IS NULL AND state NOT IN ('failed_refundable','cancelled')`
	args := []any{ownerID, albumID}
	if excludeTaskID != "" {
		q += ` AND task_id <> ?`
		args = append(args, excludeTaskID)
	}
	q += ` ORDER BY created_ms DESC, task_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := tx.Tx().Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: recent occupying generations tx: %w", err)
	}
	defer rows.Close()
	var out []GenerationRow
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// RecentDispatchedTasksTx returns the tasks of one album whose paid submission
// permit was already issued inside [sinceMs, nowMs], ordered by dispatch time.
// Queued tasks that never reached a submission are not returned.
func (s *Store) RecentDispatchedTasksTx(tx *WriteTx, ownerID, albumID, excludeTaskID string, sinceMs, nowMs int64) ([]GenerationRow, error) {
	q := `SELECT ` + generationColumns + ` FROM generations
	      WHERE owner_id = ? AND album_id = ? AND quota_released_ms IS NULL
	        AND state NOT IN ('failed_refundable','cancelled')
	        AND dispatched_ms IS NOT NULL AND dispatched_ms >= ? AND dispatched_ms <= ?`
	args := []any{ownerID, albumID, sinceMs, nowMs}
	if excludeTaskID != "" {
		q += ` AND task_id <> ?`
		args = append(args, excludeTaskID)
	}
	q += ` ORDER BY dispatched_ms DESC, task_id DESC`
	rows, err := tx.Tx().Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: recent dispatched generations tx: %w", err)
	}
	defer rows.Close()
	var out []GenerationRow
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// RecoverDispatchedDownloadedTx resumes a dispatched task whose staged output
// was already persisted before a crash: it moves to downloaded so the normal
// publication path reuses the validated original file without resubmitting.
func (s *Store) RecoverDispatchedDownloadedTx(tx *WriteTx, taskID string, nowMs int64) (bool, error) {
	res, err := tx.Tx().Exec(
		`UPDATE generations SET state = 'downloaded', revision = revision + 1, updated_ms = ?,
		     lease_id = NULL, lease_worker = NULL, lease_expires_ms = NULL
		 WHERE task_id = ? AND state = 'dispatched' AND output_ref IS NOT NULL AND output_sha256 IS NOT NULL`,
		nowMs, taskID)
	if err != nil {
		return false, fmt.Errorf("v2store: recover dispatched downloaded: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
