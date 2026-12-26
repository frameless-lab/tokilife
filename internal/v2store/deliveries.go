package v2store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// Delivery status constants. handed_off (host took over the specific image,
// best_effort) and confirmed (channel accepted the same target/attachment,
// channel) are graded facts over the single deliveries ledger.
const (
	DeliveryStatusReserved  = "reserved"
	DeliveryStatusUnknown   = "unknown"
	DeliveryStatusHandedOff = "handed_off"
	DeliveryStatusConfirmed = "confirmed"
	DeliveryStatusReleased  = "released"
)

// Delivery kind constants.
const (
	DeliveryKindDaily  = "daily"
	DeliveryKindTryOn  = "try_on"
	DeliveryKindResend = "resend"
)

// InsertDeliveryTx inserts one new delivery row in the caller's short write
// transaction. The logical photo_id is stored explicitly so single-photo
// occupancy holds across version replacements.
func (s *Store) InsertDeliveryTx(tx *WriteTx, d DeliveryRow) error {
	occupied := 0
	if d.Occupied {
		occupied = 1
	}
	_, err := tx.Tx().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			photo_id, kind, source_delivery_id, session_ref, status, evidence_level,
			handed_off_ms, confirmed_ms, lease_expires_ms, occupied, policy_revision, reason, evidence_json,
			created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		d.DeliveryID, d.OwnerID, d.CharacterID, d.AlbumID, d.BindingID, d.VersionID,
		nullableString(d.PhotoID), d.Kind, nullableString(d.SourceDeliveryID), nullableString(d.SessionRef),
		d.Status, nullableString(d.EvidenceLevel), nullInt(d.HandedOffMs), nullInt(d.ConfirmedMs),
		nullInt(d.LeaseExpiresMs), occupied, nullInt(d.PolicyRevision), nullableString(d.Reason),
		nullableString(d.EvidenceJSON), d.CreatedMs, d.UpdatedMs,
	)
	if err != nil {
		return fmt.Errorf("v2store: insert delivery: %w", err)
	}
	return nil
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

// GetDeliveryForUpdateTx loads one delivery scoped to owner + album inside a
// write transaction.
func (s *Store) GetDeliveryForUpdateTx(tx *WriteTx, ownerID, albumID, deliveryID string) (*DeliveryRow, error) {
	return scanDelivery(tx.Tx().QueryRow(
		`SELECT `+deliveryColumns+` FROM deliveries
		 WHERE delivery_id = ? AND owner_id = ? AND album_id = ?`,
		deliveryID, ownerID, albumID))
}

// ListDeliveriesByAlbumTx returns all deliveries of one album inside the
// caller's write transaction, newest first.
func (s *Store) ListDeliveriesByAlbumTx(tx *WriteTx, ownerID, albumID string) ([]DeliveryRow, error) {
	rows, err := tx.Tx().Query(
		`SELECT `+deliveryColumns+` FROM deliveries
		 WHERE owner_id = ? AND album_id = ?
		 ORDER BY created_ms DESC, delivery_id DESC`, ownerID, albumID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list album deliveries tx: %w", err)
	}
	defer rows.Close()
	var out []DeliveryRow
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// ExpireStaleDeliveriesTx lazily releases single-photo occupancy for expired
// leases within one album inside a short write transaction, preserving the
// unknown fact (reserved -> unknown, unknown stays unknown). No background
// scanner is needed: reads compute effective status, writes call this before
// claiming a new reservation.
func (s *Store) ExpireStaleDeliveriesTx(tx *WriteTx, ownerID, albumID string, nowMs int64) error {
	_, err := tx.Tx().Exec(
		`UPDATE deliveries
		 SET occupied = 0,
		     status = CASE WHEN status = 'reserved' THEN 'unknown' ELSE status END,
		     updated_ms = ?
		 WHERE owner_id = ? AND album_id = ? AND occupied = 1
		   AND (lease_expires_ms IS NULL OR lease_expires_ms <= ?)`,
		nowMs, ownerID, albumID, nowMs)
	if err != nil {
		return fmt.Errorf("v2store: expire stale deliveries: %w", err)
	}
	return nil
}

// FindOccupiedDeliveryForPhotoTx returns the live in-flight delivery (if any)
// occupying one logical photo in an album. Call ExpireStaleDeliveriesTx first.
func (s *Store) FindOccupiedDeliveryForPhotoTx(tx *WriteTx, ownerID, characterID, albumID, photoID string) (*DeliveryRow, error) {
	return scanDelivery(tx.Tx().QueryRow(
		`SELECT `+deliveryColumns+` FROM deliveries
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND photo_id = ? AND occupied = 1
		 ORDER BY lease_expires_ms DESC, delivery_id LIMIT 1`,
		ownerID, characterID, albumID, photoID))
}

// HasEffectiveDeliveryForVersionTx reports whether the exact immutable version
// already has a reliable delivered share in this session (handed_off/confirmed). Released
// records do not count as effective deliveries.
func (s *Store) HasEffectiveDeliveryForVersionTx(tx *WriteTx, ownerID, characterID, albumID, versionID, sessionRef string) (bool, error) {
	var n int
	if err := tx.Tx().QueryRow(
		`SELECT COUNT(*) FROM deliveries
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND version_id = ?
		   AND session_ref = ? AND status IN ('handed_off','confirmed')`,
		ownerID, characterID, albumID, versionID, sessionRef).Scan(&n); err != nil {
		return false, fmt.Errorf("v2store: effective delivery lookup: %w", err)
	}
	return n > 0, nil
}

// CountLiveResendsForSourceTx counts resend attempts referencing one original
// delivery. Explicit releases are excluded because no delivery occurred; live
// reservations, unknown outcomes and effective deliveries all count so an
// in-flight resend can never exceed the limit.
func (s *Store) CountLiveResendsForSourceTx(tx *WriteTx, ownerID, albumID, sourceDeliveryID string) (int, error) {
	var n int
	if err := tx.Tx().QueryRow(
		`SELECT COUNT(*) FROM deliveries
		 WHERE owner_id = ? AND album_id = ? AND source_delivery_id = ?
		   AND status <> 'released'`,
		ownerID, albumID, sourceDeliveryID).Scan(&n); err != nil {
		return 0, fmt.Errorf("v2store: resend count: %w", err)
	}
	return n, nil
}

// ShareWindowUsage is the rolling window view for one kind (daily or try_on).
// Active reservations (reserved/unknown with a live lease) count alongside
// effective deliveries whose effective time is still inside the window.
type ShareWindowUsage struct {
	Kind                string
	Limit               int
	WindowMinutes       int
	Used                int
	ActiveReservations  int
	EffectiveDeliveries int
	NextEligibleMs      int64
}

// ComputeShareWindow derives the rolling window usage from album deliveries
// without writing anything. Resend rows never consume new-photo quota.
func ComputeShareWindow(deliveries []DeliveryRow, kind string, limit, windowMin int, nowMs int64) ShareWindowUsage {
	u := ShareWindowUsage{Kind: kind, Limit: limit, WindowMinutes: windowMin}
	windowMs := int64(windowMin) * 60000
	var exits []int64
	for i := range deliveries {
		d := &deliveries[i]
		if d.Kind != kind || kind == DeliveryKindResend {
			continue
		}
		switch d.Status {
		case DeliveryStatusReserved, DeliveryStatusUnknown:
			if d.LeaseActive(nowMs) {
				u.Used++
				u.ActiveReservations++
				exits = append(exits, d.LeaseExpiresMs.Int64)
			}
		case DeliveryStatusHandedOff, DeliveryStatusConfirmed:
			t, ok := d.EffectiveDeliveryTime()
			if !ok || t+windowMs <= nowMs {
				continue
			}
			u.Used++
			u.EffectiveDeliveries++
			exits = append(exits, t+windowMs)
		}
	}
	if u.Used >= limit && limit > 0 {
		// A new request is eligible only once enough occupying records leave
		// the window for usage to drop below the limit: the (used-limit+1)-th
		// earliest exit, not the earliest single exit.
		sort.Slice(exits, func(i, j int) bool { return exits[i] < exits[j] })
		need := u.Used - limit + 1
		if need >= 1 && need <= len(exits) {
			u.NextEligibleMs = exits[need-1]
		}
	}
	return u
}

// DeliveryListFilter selects scoped R11 rows. Empty fields mean no filter.
type DeliveryListFilter struct {
	OwnerID    string
	AlbumID    string
	BindingID  string // non-empty => restrict to one host binding
	DeliveryID string
}

// ListDeliveriesForQuery lists delivery rows scoped to an album (and optional
// binding/delivery id), newest first. Strictly read-only.
func (s *Store) ListDeliveriesForQuery(f DeliveryListFilter) ([]DeliveryRow, error) {
	q := `SELECT ` + deliveryColumns + ` FROM deliveries WHERE owner_id = ? AND album_id = ?`
	args := []any{f.OwnerID, f.AlbumID}
	if f.BindingID != "" {
		q += ` AND binding_id = ?`
		args = append(args, f.BindingID)
	}
	if f.DeliveryID != "" {
		q += ` AND delivery_id = ?`
		args = append(args, f.DeliveryID)
	}
	q += ` ORDER BY created_ms DESC, delivery_id DESC`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: list deliveries: %w", err)
	}
	defer rows.Close()
	var out []DeliveryRow
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// GetDeliveryInAlbumFresh is a convenience wrapper used when only existence is
// needed outside a transaction.
func (s *Store) GetDeliveryInAlbumFresh(ownerID, albumID, deliveryID string) (*DeliveryRow, error) {
	d, err := s.GetDeliveryInAlbum(ownerID, albumID, deliveryID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

// BindingLiveTx verifies inside a write transaction that the binding still
// belongs to the space and has not been revoked.
func (s *Store) BindingLiveTx(tx *WriteTx, bindingID, ownerID string) (bool, error) {
	var n int
	err := tx.Tx().QueryRow(
		`SELECT COUNT(*) FROM bindings
		 WHERE binding_id = ? AND owner_id = ? AND revoked_ms IS NULL`,
		bindingID, ownerID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("v2store: check live binding: %w", err)
	}
	return n > 0, nil
}

// LiveGrantScopesTx returns the scope list of a live grant for one binding and
// album inside a write transaction; ErrNotFound means no live grant.
func (s *Store) LiveGrantScopesTx(tx *WriteTx, bindingID, ownerID, albumID string) (string, error) {
	var scopes string
	err := tx.Tx().QueryRow(
		`SELECT scopes_json FROM grants
		 WHERE binding_id = ? AND owner_id = ? AND album_id = ? AND revoked_ms IS NULL`,
		bindingID, ownerID, albumID).Scan(&scopes)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("v2store: check live grant: %w", err)
	}
	return scopes, nil
}

// FindDeliveryCreateReceipt resolves the original delivery.create receipt of
// one principal and request key (R11 request_key filter). Rejected receipts
// have no target delivery and return ok=false.
func (s *Store) FindDeliveryCreateReceipt(principalKey, requestKey string) (targetID, decision string, ok bool, err error) {
	var target sql.NullString
	row := s.db.QueryRow(
		`SELECT decision, target_id FROM operations
		 WHERE principal_key = ? AND idempotency_key = ? AND action = 'delivery.create'`,
		principalKey, requestKey)
	var dec string
	err = row.Scan(&dec, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("v2store: lookup delivery receipt: %w", err)
	}
	if dec != DecisionApplied || !target.Valid || target.String == "" {
		return "", dec, false, nil
	}
	return target.String, dec, true, nil
}

// UpdateDeliveryOutcomeTx writes the mutable outcome columns of one delivery
// row inside the caller's write transaction. The database triggers still
// enforce write-once hand-off/confirmation timestamps and evidence upgrades.
func (s *Store) UpdateDeliveryOutcomeTx(tx *WriteTx, d *DeliveryRow) error {
	if d == nil {
		return errors.New("v2store: nil delivery row")
	}
	occupied := 0
	if d.Occupied {
		occupied = 1
	}
	res, err := tx.Tx().Exec(
		`UPDATE deliveries SET status = ?, evidence_level = ?, handed_off_ms = ?, confirmed_ms = ?,
			occupied = ?, reason = ?, evidence_json = ?, updated_ms = ?
		 WHERE delivery_id = ? AND owner_id = ? AND album_id = ?`,
		d.Status, nullableString(d.EvidenceLevel), nullInt(d.HandedOffMs), nullInt(d.ConfirmedMs),
		occupied, nullableString(d.Reason), nullableString(d.EvidenceJSON), d.UpdatedMs,
		d.DeliveryID, d.OwnerID, d.AlbumID)
	if err != nil {
		return fmt.Errorf("v2store: update delivery outcome: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
