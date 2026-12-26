package v2store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Principal keys identify the authenticated caller class. They are derived
// from verified credentials only: admin principals from the owner bearer
// token mapping, host principals from the verified binding row or the
// verified-but-unbound host identity. Request bodies, nicknames and headers
// never influence the principal.
const (
	PrincipalPrefixOwner   = "owner:"
	PrincipalPrefixHost    = "host:"
	PrincipalPrefixBindng  = "binding:"
	PrincipalPrefixManager = "manager:"
)

// OwnerPrincipal returns the principal key for a verified space manager.
func OwnerPrincipal(ownerID string) string { return PrincipalPrefixOwner + ownerID }

// ManagerPrincipal returns the principal key for an explicit V2 manager.
func ManagerPrincipal(managerID string) string { return PrincipalPrefixManager + managerID }

// UnboundHostPrincipal returns the principal key for a verified host account
// that has no live binding yet.
func UnboundHostPrincipal(hostID, subjectDigest string) string {
	return PrincipalPrefixHost + hostID + ":" + subjectDigest
}

// BoundHostPrincipal returns the principal key for a verified host binding.
func BoundHostPrincipal(bindingID string) string { return PrincipalPrefixBindng + bindingID }

// Operation decisions recorded in the receipt ledger. "rejected" records a
// business refusal that passed identity and argument validation; version
// precondition failures (412/428) and validation failures (400/422) are not
// receipted so a corrected retry can use a fresh key.
const (
	DecisionApplied  = "applied"
	DecisionSkipped  = "skipped"
	DecisionJoined   = "joined"
	DecisionRejected = "rejected"
)

// Sentinel errors surfaced by RunIdempotent.
var (
	// ErrKeyConflict means the same principal reused an idempotency key with a
	// different fingerprint (method, target, args or version condition).
	ErrKeyConflict = errors.New("v2store: idempotency key conflict")
	// ErrForbidden is returned by an IdempotentOp precheck when the caller no
	// longer holds the required permission.
	ErrForbidden = errors.New("v2store: forbidden")
)

// Receipt is the outcome of an operation lookup or execution.
type Receipt struct {
	Replayed    bool
	Action      string
	Decision    string
	TargetType  string
	TargetID    string
	ResultCode  string
	BindingID   string
	EventID     string
	Evidence    string
	UpdatedAtMs int64
	CreatedAtMs int64
}

// IdempotentOp describes one operation run under an idempotency key.
type IdempotentOp struct {
	PrincipalKey   string
	IdempotencyKey string
	Action         string
	Fingerprint    string
	Source         string
	BindingID      string // optional, reserved for photo-request events
	EventID        string // optional, reserved for photo-request events
	// Precheck, when non-nil, runs inside the write transaction before the
	// dedup receipt lookup. It lets an operation re-verify authorization so a
	// concurrent revocation committed first rejects replay as well as a new
	// execution. A non-nil error rolls back and no receipt is returned.
	Precheck func(tx *WriteTx) error
}

// ExecOutcome carries what a successful execution wrote.
type ExecOutcome struct {
	Decision   string // applied / skipped / joined / rejected
	TargetType string
	TargetID   string
	ResultCode string
	Evidence   string // JSON string or empty; must never contain secrets
}

// RunIdempotent executes op inside one short write transaction following the
// frozen receipt order: check dedup first, then the first-write preconditions
// (exec), then write the business rows and the receipt together. exec runs
// with the write transaction open and must not commit or roll back.
//
// On replay with an identical fingerprint the stored decision and target
// references are returned with Replayed=true; exec is not called again and no
// new permission is produced. On fingerprint mismatch ErrKeyConflict is
// returned (HTTP 409 key_conflict).
func (s *Store) RunIdempotent(op IdempotentOp, exec func(tx *WriteTx) (ExecOutcome, error)) (Receipt, error) {
	wtx, err := s.BeginWrite()
	if err != nil {
		return Receipt{}, err
	}
	completed := false
	defer func() {
		if !completed {
			wtx.Rollback()
		}
	}()

	if op.Precheck != nil {
		if err := op.Precheck(wtx); err != nil {
			return Receipt{}, err
		}
	}
	existing, err := lookupReceipt(wtx.tx, op.PrincipalKey, op.IdempotencyKey)
	if err != nil {
		return Receipt{}, err
	}
	if existing != nil {
		if existing.Fingerprint != op.Fingerprint {
			return Receipt{}, ErrKeyConflict
		}
		completed = true
		if err := wtx.Commit(); err != nil {
			return Receipt{}, err
		}
		return Receipt{
			Replayed:    true,
			Action:      existing.Action,
			Decision:    existing.Decision,
			TargetType:  existing.TargetType.String,
			TargetID:    existing.TargetID.String,
			ResultCode:  existing.ResultCode.String,
			BindingID:   existing.BindingID.String,
			EventID:     existing.EventID.String,
			Evidence:    existing.Evidence.String,
			UpdatedAtMs: existing.UpdatedAtMs,
			CreatedAtMs: existing.CreatedAtMs,
		}, nil
	}

	outcome, err := exec(wtx)
	if err != nil {
		return Receipt{}, err
	}
	now := NowMs()
	_, err = wtx.tx.Exec(
		`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
			target_type, target_id, binding_id, event_id, source, evidence_json, result_code,
			created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		op.PrincipalKey, op.IdempotencyKey, op.Fingerprint, op.Action, outcome.Decision,
		nullable(outcome.TargetType), nullable(outcome.TargetID),
		nullable(op.BindingID), nullable(op.EventID),
		nullable(op.Source), nullable(outcome.Evidence), nullable(outcome.ResultCode),
		now, now,
	)
	if err != nil {
		return Receipt{}, fmt.Errorf("v2store: insert receipt: %w", err)
	}
	completed = true
	if err := wtx.Commit(); err != nil {
		return Receipt{}, err
	}
	return Receipt{
		Action:      op.Action,
		Decision:    outcome.Decision,
		TargetType:  outcome.TargetType,
		TargetID:    outcome.TargetID,
		ResultCode:  outcome.ResultCode,
		BindingID:   op.BindingID,
		EventID:     op.EventID,
		Evidence:    outcome.Evidence,
		UpdatedAtMs: now,
		CreatedAtMs: now,
	}, nil
}

type receiptRow struct {
	Action      string
	Fingerprint string
	Decision    string
	TargetType  sql.NullString
	TargetID    sql.NullString
	ResultCode  sql.NullString
	BindingID   sql.NullString
	EventID     sql.NullString
	Evidence    sql.NullString
	CreatedAtMs int64
	UpdatedAtMs int64
}

func lookupReceipt(tx *sql.Tx, principalKey, idempotencyKey string) (*receiptRow, error) {
	row := tx.QueryRow(
		`SELECT action, fingerprint, decision, target_type, target_id, result_code, binding_id, event_id,
			evidence_json, created_ms, updated_ms
		 FROM operations WHERE principal_key = ? AND idempotency_key = ?`,
		principalKey, idempotencyKey,
	)
	var r receiptRow
	err := row.Scan(&r.Action, &r.Fingerprint, &r.Decision, &r.TargetType, &r.TargetID, &r.ResultCode,
		&r.BindingID, &r.EventID, &r.Evidence, &r.CreatedAtMs, &r.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("v2store: lookup receipt: %w", err)
	}
	return &r, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// LookupReceipt performs the pre-transaction replay probe required by the
// frozen order: verify identity first, then look up the original decision,
// and only then check first-write preconditions. A row with a matching
// fingerprint returns replayable=true; a fingerprint mismatch is a key
// conflict; no row returns replayable=false.
func (s *Store) LookupReceipt(principalKey, idempotencyKey, fingerprint string) (Receipt, bool, error) {
	row, err := lookupReceiptRow(s.db, principalKey, idempotencyKey)
	if err != nil {
		return Receipt{}, false, err
	}
	if row == nil {
		return Receipt{}, false, nil
	}
	if row.Fingerprint != fingerprint {
		return Receipt{}, false, ErrKeyConflict
	}
	return Receipt{
		Action:      row.Action,
		Decision:    row.Decision,
		TargetType:  row.TargetType.String,
		TargetID:    row.TargetID.String,
		ResultCode:  row.ResultCode.String,
		BindingID:   row.BindingID.String,
		EventID:     row.EventID.String,
		Evidence:    row.Evidence.String,
		CreatedAtMs: row.CreatedAtMs,
		UpdatedAtMs: row.UpdatedAtMs,
	}, true, nil
}

// FindOperationTarget resolves the target recorded under a principal's
// original idempotency key, for later recovery lookups such as R15.
func (s *Store) FindOperationTarget(principalKey, idempotencyKey string) (Receipt, bool, error) {
	row, err := lookupReceiptRow(s.db, principalKey, idempotencyKey)
	if err != nil {
		return Receipt{}, false, err
	}
	if row == nil {
		return Receipt{}, false, nil
	}
	return Receipt{
		Action:      row.Action,
		Decision:    row.Decision,
		TargetType:  row.TargetType.String,
		TargetID:    row.TargetID.String,
		ResultCode:  row.ResultCode.String,
		BindingID:   row.BindingID.String,
		EventID:     row.EventID.String,
		Evidence:    row.Evidence.String,
		CreatedAtMs: row.CreatedAtMs,
		UpdatedAtMs: row.UpdatedAtMs,
	}, true, nil
}

func lookupReceiptRow(db *sql.DB, principalKey, idempotencyKey string) (*receiptRow, error) {
	var r receiptRow
	err := db.QueryRow(
		`SELECT action, fingerprint, decision, target_type, target_id, result_code, binding_id, event_id,
			evidence_json, created_ms, updated_ms
		 FROM operations WHERE principal_key = ? AND idempotency_key = ?`,
		principalKey, idempotencyKey,
	).Scan(&r.Action, &r.Fingerprint, &r.Decision, &r.TargetType, &r.TargetID, &r.ResultCode,
		&r.BindingID, &r.EventID, &r.Evidence, &r.CreatedAtMs, &r.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("v2store: lookup receipt: %w", err)
	}
	return &r, nil
}
