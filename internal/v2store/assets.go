package v2store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Additional storage errors for slice 2 photo versions and search.
var (
	ErrAssetRemoved   = errors.New("v2store: asset already removed")
	ErrSourceConflict = errors.New("v2store: source conflict")
)

// AssetRow is one immutable file version row in assets. VisualSummary is the
// model-facing objective description; CharacterNote is a separate nullable
// user-facing character note that is never used for matching.
type AssetRow struct {
	VersionID     string
	OwnerID       string
	CharacterID   string
	AlbumID       sql.NullString
	PhotoID       string
	Sha256        string
	StorageRef    sql.NullString
	MediaType     string
	Purpose       string
	View          sql.NullString
	Room          sql.NullString
	TimeSlot      sql.NullString
	SceneTag      sql.NullString
	OutfitID      sql.NullString
	CameraID      sql.NullString
	ReferenceKind sql.NullString
	RefTargetID   sql.NullString
	SourceRef     string
	VisualSummary string
	CharacterNote sql.NullString
	Availability  string
	Revision      int64
	Tags          []string
	CreatedMs     int64
	UpdatedMs     int64
	RemovedMs     sql.NullInt64
	DeleteBatchID sql.NullString
	PurgedMs      sql.NullInt64
}

const assetColumns = `version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
	media_type, purpose, view, room, time_slot, scene_tag, outfit_id, camera_id,
	reference_kind, ref_target_id, source_ref, visual_summary, character_note,
	availability, revision, tags_json, created_ms, updated_ms, removed_ms, delete_batch_id, purged_ms`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAsset(scanner rowScanner) (*AssetRow, error) {
	var a AssetRow
	var tagsJSON string
	err := scanner.Scan(
		&a.VersionID, &a.OwnerID, &a.CharacterID, &a.AlbumID, &a.PhotoID, &a.Sha256,
		&a.StorageRef, &a.MediaType, &a.Purpose, &a.View, &a.Room, &a.TimeSlot,
		&a.SceneTag, &a.OutfitID, &a.CameraID, &a.ReferenceKind, &a.RefTargetID,
		&a.SourceRef, &a.VisualSummary, &a.CharacterNote, &a.Availability,
		&a.Revision, &tagsJSON, &a.CreatedMs, &a.UpdatedMs,
		&a.RemovedMs, &a.DeleteBatchID, &a.PurgedMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(tagsJSON) == "" {
		tagsJSON = "[]"
	}
	if err := json.Unmarshal([]byte(tagsJSON), &a.Tags); err != nil {
		return nil, fmt.Errorf("v2store: decode asset tags: %w", err)
	}
	if a.Tags == nil {
		a.Tags = []string{}
	}
	return &a, nil
}

func nullableString(s sql.NullString) any {
	if !s.Valid || s.String == "" {
		return nil
	}
	return s.String
}

func encodeTags(tags []string) (string, error) {
	if tags == nil {
		tags = []string{}
	}
	b, err := json.Marshal(tags)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// InsertAsset inserts one immutable asset version row in the caller's short
// write transaction.
func (s *Store) InsertAsset(tx *WriteTx, a AssetRow) error {
	tagsJSON, err := encodeTags(a.Tags)
	if err != nil {
		return fmt.Errorf("v2store: encode asset tags: %w", err)
	}
	albumID := nullableString(a.AlbumID)
	_, err = tx.Tx().Exec(
		`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256,
			storage_ref, media_type, purpose, view, room, time_slot, scene_tag, outfit_id,
			camera_id, reference_kind, ref_target_id, source_ref, visual_summary, character_note,
			availability, revision, tags_json, created_ms, updated_ms, removed_ms, delete_batch_id, purged_ms)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.VersionID, a.OwnerID, a.CharacterID, albumID, a.PhotoID, a.Sha256,
		nullableString(a.StorageRef), a.MediaType, a.Purpose,
		nullableString(a.View), nullableString(a.Room), nullableString(a.TimeSlot),
		nullableString(a.SceneTag), nullableString(a.OutfitID), nullableString(a.CameraID),
		nullableString(a.ReferenceKind), nullableString(a.RefTargetID), a.SourceRef,
		a.VisualSummary, nullableString(a.CharacterNote), a.Availability, a.Revision,
		tagsJSON, a.CreatedMs, a.UpdatedMs, a.RemovedMs, a.DeleteBatchID, a.PurgedMs,
	)
	if err != nil {
		return fmt.Errorf("v2store: insert asset: %w", err)
	}
	return nil
}

// GetAssetByVersion loads one asset version by globally unique version_id.
func (s *Store) GetAssetByVersion(versionID string) (*AssetRow, error) {
	return scanAsset(s.db.QueryRow(
		`SELECT `+assetColumns+` FROM assets WHERE version_id = ?`, versionID))
}

// GetAssetInAlbum loads one asset version strictly scoped to an album owner
// and album id, hiding cross-album and cross-space rows as not found.
func (s *Store) GetAssetInAlbum(ownerID, albumID, versionID string) (*AssetRow, error) {
	return scanAsset(s.db.QueryRow(
		`SELECT `+assetColumns+` FROM assets
		 WHERE version_id = ? AND owner_id = ? AND album_id = ?`,
		versionID, ownerID, albumID))
}

// GetAssetForUpdateTx loads one asset version inside a write transaction
// scoped to owner, character and album.
func (s *Store) GetAssetForUpdateTx(tx *WriteTx, ownerID, characterID, albumID, versionID string) (*AssetRow, error) {
	return scanAsset(tx.Tx().QueryRow(
		`SELECT `+assetColumns+` FROM assets
		 WHERE version_id = ? AND owner_id = ? AND character_id = ? AND album_id = ?`,
		versionID, ownerID, characterID, albumID))
}

// FindCurrentAssetByContentTx finds a current version with the same purpose
// and content digest within one character's album. Same bytes for a different
// purpose or role are deliberately not reused.
func (s *Store) FindCurrentAssetByContentTx(tx *WriteTx, ownerID, characterID, albumID, purpose, sha string) (*AssetRow, error) {
	return scanAsset(tx.Tx().QueryRow(
		`SELECT `+assetColumns+` FROM assets
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND purpose = ?
		   AND sha256 = ? AND availability = 'current'
		 ORDER BY version_id LIMIT 1`,
		ownerID, characterID, albumID, purpose, sha))
}

// FindAssetBySourceRefTx returns the latest version row recorded for an
// external source reference within one character's album (including archived
// and removed rows so a changed source requires an explicit replacement).
func (s *Store) FindAssetBySourceRefTx(tx *WriteTx, ownerID, characterID, albumID, sourceRef string) (*AssetRow, error) {
	return scanAsset(tx.Tx().QueryRow(
		`SELECT `+assetColumns+` FROM assets
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND source_ref = ? AND purged_ms IS NULL
		 ORDER BY (availability = 'current') DESC, created_ms DESC, version_id DESC LIMIT 1`,
		ownerID, characterID, albumID, sourceRef))
}

// GetCurrentAssetForPhotoTx loads the current version of a logical photo.
func (s *Store) GetCurrentAssetForPhotoTx(tx *WriteTx, ownerID, characterID, albumID, photoID string) (*AssetRow, error) {
	return scanAsset(tx.Tx().QueryRow(
		`SELECT `+assetColumns+` FROM assets
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND photo_id = ?
		   AND availability = 'current' LIMIT 1`,
		ownerID, characterID, albumID, photoID))
}

// PhotoExistsTx reports whether a logical photo has any historical version in
// the album (including archived and removed rows).
func (s *Store) PhotoExistsTx(tx *WriteTx, ownerID, characterID, albumID, photoID string) (bool, error) {
	var n int
	err := tx.Tx().QueryRow(
		`SELECT COUNT(*) FROM assets
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND photo_id = ?`,
		ownerID, characterID, albumID, photoID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ArchiveCurrentForPhotoTx moves the current version of a logical photo to
// archived when a replacement version is published. Only the exact photo row
// is touched; other versions keep their bytes and references.
func (s *Store) ArchiveCurrentForPhotoTx(tx *WriteTx, ownerID, characterID, albumID, photoID string, now int64) error {
	_, err := tx.Tx().Exec(
		`UPDATE assets SET availability = 'archived', revision = revision + 1, updated_ms = ?
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND photo_id = ?
		   AND availability = 'current'`,
		now, ownerID, characterID, albumID, photoID)
	if err != nil {
		return fmt.Errorf("v2store: archive current asset: %w", err)
	}
	return nil
}

// RevokeAssetTx soft-revokes one exact version with a revision precondition.
// It never touches sibling versions or photos.
func (s *Store) RevokeAssetTx(tx *WriteTx, ownerID, characterID, albumID, versionID string, expectedRevision, now int64) (*AssetRow, error) {
	row, err := s.GetAssetForUpdateTx(tx, ownerID, characterID, albumID, versionID)
	if err != nil {
		return nil, err
	}
	if row.Availability == "removed" {
		return nil, ErrAssetRemoved
	}
	if row.Revision != expectedRevision {
		return nil, ErrRevisionConflict
	}
	res, err := tx.Tx().Exec(
		`UPDATE assets SET availability = 'removed', revision = revision + 1, updated_ms = ?, removed_ms = ?
		 WHERE version_id = ? AND owner_id = ? AND character_id = ? AND album_id = ?
		   AND revision = ? AND availability <> 'removed'`,
		now, now, versionID, ownerID, characterID, albumID, expectedRevision)
	if err != nil {
		return nil, fmt.Errorf("v2store: revoke asset: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrRevisionConflict
	}
	row.Availability = "removed"
	row.RemovedMs = sql.NullInt64{Int64: now, Valid: true}
	row.Revision = expectedRevision + 1
	row.UpdatedMs = now
	return row, nil
}

// AssetSourcePrincipal is the operations-table namespace that persists one
// source_ref -> version mapping per album/character without adding a table.
func AssetSourcePrincipal(ownerID, characterID, albumID string) string {
	return "asset_source:" + ownerID + ":" + characterID + ":" + albumID
}

// SourceMapping is the persisted fingerprint/target of one stable source_ref.
type SourceMapping struct {
	Fingerprint string
	VersionID   string
}

// GetSourceMappingTx reads the persistent mapping for one source reference in
// the caller's transaction. Mapping rows live in operations under a separate
// principal namespace, independent of request idempotency keys.
func (s *Store) GetSourceMappingTx(tx *WriteTx, ownerID, characterID, albumID, sourceRef string) (*SourceMapping, error) {
	principal := AssetSourcePrincipal(ownerID, characterID, albumID)
	var m SourceMapping
	err := tx.Tx().QueryRow(
		`SELECT fingerprint, target_id FROM operations
		 WHERE principal_key = ? AND idempotency_key = ? AND action = 'asset.source'`,
		principal, sourceRef).Scan(&m.Fingerprint, &m.VersionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpsertSourceMappingTx records or advances the mapping for a source_ref. The
// fingerprint covers content digest, purpose and all normalized metadata, so a
// changed payload under the same source can be detected even after key changes
// or process restarts.
func (s *Store) UpsertSourceMappingTx(tx *WriteTx, ownerID, characterID, albumID, sourceRef, fingerprint, versionID string, now int64) error {
	principal := AssetSourcePrincipal(ownerID, characterID, albumID)
	_, err := tx.Tx().Exec(
		`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
			target_type, target_id, source, result_code, created_ms, updated_ms)
		 VALUES (?, ?, ?, 'asset.source', 'applied', 'photo_version', ?, 'internal', 'source_mapping', ?, ?)
		 ON CONFLICT(principal_key, idempotency_key) DO UPDATE SET
			fingerprint = excluded.fingerprint,
			target_id = excluded.target_id,
			updated_ms = excluded.updated_ms`,
		principal, sourceRef, fingerprint, versionID, now, now)
	if err != nil {
		return fmt.Errorf("v2store: upsert source mapping: %w", err)
	}
	return nil
}

// CountAssetFileReferencesTx reports how many non-purged asset rows still
// reference storageRef (optionally excluding one versionID). Any live,
// archived, or still-restorable recycle-bin version holds a reference so the
// underlying physical file is only deleted when the count reaches zero.
func (s *Store) CountAssetFileReferencesTx(tx *WriteTx, storageRef, versionID string) (int, error) {
	if storageRef == "" {
		return 0, nil
	}
	var count int
	var err error
	if versionID != "" {
		err = tx.Tx().QueryRow(
			`SELECT COUNT(*) FROM assets
			 WHERE storage_ref = ? AND version_id <> ? AND purged_ms IS NULL`,
			storageRef, versionID).Scan(&count)
	} else {
		err = tx.Tx().QueryRow(
			`SELECT COUNT(*) FROM assets
			 WHERE storage_ref = ? AND purged_ms IS NULL`,
			storageRef).Scan(&count)
	}
	if err != nil {
		return 0, fmt.Errorf("v2store: count asset file references: %w", err)
	}
	return count, nil
}

// CountAssetFileReferences reports how many non-purged asset rows still
// reference storageRef outside an active write transaction (e.g. after a
// rollback) before cleaning up a newly placed file.
func (s *Store) CountAssetFileReferences(storageRef string) (int, error) {
	if storageRef == "" {
		return 0, nil
	}
	var count int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM assets
		 WHERE storage_ref = ? AND purged_ms IS NULL`,
		storageRef).Scan(&count); err != nil {
		return 0, fmt.Errorf("v2store: count asset file references: %w", err)
	}
	return count, nil
}

// ListAssetsByAlbum returns all asset rows of one album ordered by version id
// for deterministic read-only search and recall processing.
func (s *Store) ListAssetsByAlbum(ownerID, characterID, albumID string) ([]AssetRow, error) {
	rows, err := s.db.Query(
		`SELECT `+assetColumns+` FROM assets
		 WHERE owner_id = ? AND character_id = ? AND album_id = ? AND purged_ms IS NULL
		 ORDER BY version_id`, ownerID, characterID, albumID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list album assets: %w", err)
	}
	defer rows.Close()
	var out []AssetRow
	for rows.Next() {
		row, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *row)
	}
	return out, rows.Err()
}

// DeliveryRow is the persisted delivery ledger view shared by R04/R09/R11–R13.
type DeliveryRow struct {
	DeliveryID       string
	OwnerID          string
	CharacterID      string
	AlbumID          string
	BindingID        string
	VersionID        string
	PhotoID          sql.NullString
	Kind             string
	SourceDeliveryID sql.NullString
	SessionRef       sql.NullString
	Status           string
	EvidenceLevel    sql.NullString
	HandedOffMs      sql.NullInt64
	ConfirmedMs      sql.NullInt64
	LeaseExpiresMs   sql.NullInt64
	Occupied         bool
	PolicyRevision   sql.NullInt64
	Reason           sql.NullString
	EvidenceJSON     sql.NullString
	CreatedMs        int64
	UpdatedMs        int64
}

const deliveryColumns = `delivery_id, owner_id, character_id, album_id, binding_id, version_id,
	photo_id, kind, source_delivery_id, session_ref, status, evidence_level,
	handed_off_ms, confirmed_ms, lease_expires_ms, occupied, policy_revision, reason, evidence_json,
	created_ms, updated_ms`

func scanDelivery(scanner rowScanner) (*DeliveryRow, error) {
	var d DeliveryRow
	var occupied int64
	err := scanner.Scan(
		&d.DeliveryID, &d.OwnerID, &d.CharacterID, &d.AlbumID, &d.BindingID, &d.VersionID,
		&d.PhotoID, &d.Kind, &d.SourceDeliveryID, &d.SessionRef, &d.Status, &d.EvidenceLevel,
		&d.HandedOffMs, &d.ConfirmedMs, &d.LeaseExpiresMs, &occupied, &d.PolicyRevision,
		&d.Reason, &d.EvidenceJSON, &d.CreatedMs, &d.UpdatedMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.Occupied = occupied == 1
	return &d, nil
}

// GetDeliveryInAlbum reads one delivery scoped to owner and album.
func (s *Store) GetDeliveryInAlbum(ownerID, albumID, deliveryID string) (*DeliveryRow, error) {
	return scanDelivery(s.db.QueryRow(
		`SELECT `+deliveryColumns+` FROM deliveries
		 WHERE delivery_id = ? AND owner_id = ? AND album_id = ?`,
		deliveryID, ownerID, albumID))
}

// ListDeliveriesByAlbum returns all deliveries of one album newest first.
func (s *Store) ListDeliveriesByAlbum(ownerID, albumID string) ([]DeliveryRow, error) {
	rows, err := s.db.Query(
		`SELECT `+deliveryColumns+` FROM deliveries
		 WHERE owner_id = ? AND album_id = ?
		 ORDER BY created_ms DESC, delivery_id DESC`, ownerID, albumID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list album deliveries: %w", err)
	}
	defer rows.Close()
	var out []DeliveryRow
	for rows.Next() {
		row, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *row)
	}
	return out, rows.Err()
}

// HasShareEvidence reports whether the delivery row records a reliable
// hand-off or channel confirmation. Explicit release (including release after
// a hand-off, e.g. attachment rejected) is excluded so it cannot be mistaken
// for an effective delivered share in history/windows.
func (d *DeliveryRow) HasShareEvidence() bool {
	if d == nil {
		return false
	}
	return d.Status == "handed_off" || d.Status == "confirmed"
}

// IsEffectiveDelivery reports whether this row counts once as an effective
// delivery (hand-off or channel confirmation).
func (d *DeliveryRow) IsEffectiveDelivery() bool { return d.HasShareEvidence() }

// EffectiveStatus returns the status observed at nowMs: a reserved row whose
// lease has expired (or occupancy was released) is shown as unknown without
// inferring failure. Read-only: no row is rewritten here.
func (d *DeliveryRow) EffectiveStatus(nowMs int64) string {
	if d == nil {
		return ""
	}
	if d.Status == "reserved" {
		if !d.Occupied || !d.LeaseExpiresMs.Valid || d.LeaseExpiresMs.Int64 <= nowMs {
			return "unknown"
		}
	}
	if d.Status == "unknown" && d.Occupied && d.LeaseExpiresMs.Valid && d.LeaseExpiresMs.Int64 <= nowMs {
		// Still unknown; occupancy is simply no longer active.
		return "unknown"
	}
	return d.Status
}

// LeaseActive reports whether the original reservation lease still occupies
// the single-photo slot at nowMs.
func (d *DeliveryRow) LeaseActive(nowMs int64) bool {
	if d == nil || !d.Occupied || !d.LeaseExpiresMs.Valid {
		return false
	}
	if d.Status != "reserved" && d.Status != "unknown" {
		return false
	}
	return d.LeaseExpiresMs.Int64 > nowMs
}

// EffectiveDeliveryTime returns the effective delivery time: first reliable
// hand-off time when present, otherwise channel confirmation time. For legacy
// rows missing both reliable timestamps it falls back to the last reported
// update time (source is kept implicit in the legacy row).
func (d *DeliveryRow) EffectiveDeliveryTime() (int64, bool) {
	if d == nil {
		return 0, false
	}
	if d.HandedOffMs.Valid && d.HandedOffMs.Int64 > 0 {
		return d.HandedOffMs.Int64, true
	}
	if d.ConfirmedMs.Valid && d.ConfirmedMs.Int64 > 0 {
		return d.ConfirmedMs.Int64, true
	}
	if d.Status == "handed_off" || d.Status == "confirmed" {
		if d.UpdatedMs > 0 {
			return d.UpdatedMs, true
		}
		if d.CreatedMs > 0 {
			return d.CreatedMs, true
		}
	}
	return 0, false
}

// HistoryForVersion derives the objective history fact for one version from
// album-level delivery records: shared, unknown (pending/uncertain only) or
// unshared (no reliable shared evidence and no pending delivery).
func HistoryForVersion(deliveries []DeliveryRow, versionID string) string {
	pending := false
	for i := range deliveries {
		d := &deliveries[i]
		if d.VersionID != versionID {
			continue
		}
		if d.HasShareEvidence() {
			return "shared"
		}
		if d.Status == "reserved" || d.Status == "unknown" {
			pending = true
		}
	}
	if pending {
		return "unknown"
	}
	return "unshared"
}
