package v2store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Sentinel errors used by handlers to map storage outcomes to HTTP statuses.
var (
	ErrNotFound         = errors.New("v2store: not found")
	ErrAlbumExists      = errors.New("v2store: album already exists")
	ErrAlbumNotCreated  = errors.New("v2store: album not created")
	ErrBindingRevoked   = errors.New("v2store: binding already revoked")
	ErrBindingExists    = errors.New("v2store: binding already exists")
	ErrRevisionConflict = errors.New("v2store: revision conflict")
	ErrInvalidGrants    = errors.New("v2store: invalid grant set")
)

// AlbumPolicy is the writable policy block of one album. Nil pointer fields
// fall back to the frozen defaults on first album creation.
type AlbumPolicy struct {
	SharingEnabled           *bool
	SharingDailyLimit        *int
	SharingDailyWindowMin    *int
	SharingTryOnLimit        *int
	SharingTryOnWindowMin    *int
	GenerationAgentEnabled   *bool
	GenerationPreset         *string
	GenerationMaxDailyCount  *int
	GenerationMinIntervalMin *int
	GenerationMaxDailyUnits  *int
	GenerationProviderRef    *string
	ConsentNoticeVersion     *string
	ConsentReferenceScope    *string
	PreserveConsentTime      bool
}

// CharacterRow is the persisted character + optional album fact.
type CharacterRow struct {
	CharacterID              string
	OwnerID                  string
	DisplayName              string
	ProfileRevision          int64
	CoverPhotoID             sql.NullString
	CoverVersionID           sql.NullString
	DeletedMs                sql.NullInt64
	PurgedMs                 sql.NullInt64
	DeleteBatchID            sql.NullString
	LifecycleEpoch           int64
	AlbumID                  sql.NullString
	AlbumName                sql.NullString
	AlbumMode                sql.NullString
	AlbumTimezone            sql.NullString
	AlbumRevision            int64
	SharingEnabled           bool
	SharingDailyLimit        int64
	SharingDailyWindowMin    int64
	SharingTryOnLimit        int64
	SharingTryOnWindowMin    int64
	GenerationAgentEnabled   bool
	GenerationPreset         string
	GenerationMaxDailyCount  int64
	GenerationMinIntervalMin int64
	GenerationMaxDailyUnits  int64
	GenerationProviderRef    sql.NullString
	ConsentNoticeVersion     sql.NullString
	ConsentReferenceScope    sql.NullString
	ConsentAcceptedMs        sql.NullInt64
	CreatedMs                int64
	UpdatedMs                int64
}

const characterColumns = `character_id, owner_id, display_name, profile_revision, album_id, album_name,
	album_mode, album_timezone, album_revision,
	sharing_enabled, sharing_daily_limit, sharing_daily_window_min, sharing_try_on_limit, sharing_try_on_window_min,
	generation_agent_enabled, generation_preset, generation_max_daily_count, generation_min_interval_min,
	generation_max_daily_units, generation_provider_ref,
	consent_notice_version, consent_reference_scope, consent_accepted_ms,
	created_ms, updated_ms, cover_photo_id, cover_version_id, deleted_ms, purged_ms, delete_batch_id, lifecycle_epoch`

func scanCharacterInto(scanner interface {
	Scan(dest ...any) error
}) (*CharacterRow, error) {
	var c CharacterRow
	var sharingEnabled, genEnabled int64
	err := scanner.Scan(&c.CharacterID, &c.OwnerID, &c.DisplayName, &c.ProfileRevision,
		&c.AlbumID, &c.AlbumName, &c.AlbumMode, &c.AlbumTimezone, &c.AlbumRevision,
		&sharingEnabled, &c.SharingDailyLimit, &c.SharingDailyWindowMin, &c.SharingTryOnLimit, &c.SharingTryOnWindowMin,
		&genEnabled, &c.GenerationPreset, &c.GenerationMaxDailyCount, &c.GenerationMinIntervalMin,
		&c.GenerationMaxDailyUnits, &c.GenerationProviderRef,
		&c.ConsentNoticeVersion, &c.ConsentReferenceScope, &c.ConsentAcceptedMs,
		&c.CreatedMs, &c.UpdatedMs,
		&c.CoverPhotoID, &c.CoverVersionID, &c.DeletedMs, &c.PurgedMs, &c.DeleteBatchID, &c.LifecycleEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.SharingEnabled = sharingEnabled == 1
	c.GenerationAgentEnabled = genEnabled == 1
	return &c, nil
}

// CreateCharacter inserts a text-only character profile. Duplicate names are
// allowed on purpose: profiles are never merged by name.
func (s *Store) CreateCharacter(tx *WriteTx, id, ownerID, displayName string) error {
	if strings.TrimSpace(displayName) == "" {
		return errors.New("v2store: display_name must not be blank")
	}
	now := NowMs()
	_, err := tx.Tx().Exec(
		`INSERT INTO characters (character_id, owner_id, display_name, created_ms, updated_ms)
		 VALUES (?,?,?,?,?)`,
		id, ownerID, displayName, now, now,
	)
	if err != nil {
		return fmt.Errorf("v2store: insert character: %w", err)
	}
	return nil
}

const activeCharacter = `deleted_ms IS NULL AND purged_ms IS NULL`

// GetActiveCharacter reads only live profiles. GetCharacter remains available
// for history and recycle-bin transactions.
func (s *Store) GetActiveCharacter(tx *WriteTx, ownerID, characterID string) (*CharacterRow, error) {
	return scanCharacterInto(tx.Tx().QueryRow(
		`SELECT `+characterColumns+` FROM characters WHERE owner_id = ? AND character_id = ? AND `+activeCharacter,
		ownerID, characterID))
}

func (s *Store) GetActiveCharacterDB(ownerID, characterID string) (*CharacterRow, error) {
	return scanCharacterInto(s.db.QueryRow(
		`SELECT `+characterColumns+` FROM characters WHERE owner_id = ? AND character_id = ? AND `+activeCharacter,
		ownerID, characterID))
}

// MarkCharacterDeletedTx writes only the profile portion of a soft deletion.
// The caller owns related asset and grant changes in the same transaction.
func (s *Store) MarkCharacterDeletedTx(tx *WriteTx, ownerID, characterID, batchID string, revision, now int64) error {
	if strings.TrimSpace(batchID) == "" {
		return errors.New("v2store: empty delete batch")
	}
	result, err := tx.Tx().Exec(`UPDATE characters SET deleted_ms = ?, delete_batch_id = ?,
		lifecycle_epoch = lifecycle_epoch + 1, profile_revision = profile_revision + 1,
		sharing_enabled = 0, generation_agent_enabled = 0,
		album_revision = CASE WHEN album_id IS NULL THEN 0 ELSE album_revision + 1 END, updated_ms = ?
		WHERE owner_id = ? AND character_id = ? AND profile_revision = ? AND `+activeCharacter,
		now, batchID, now, ownerID, characterID, revision)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrRevisionConflict
	}
	return err
}

// GetCharacter loads one character scoped to its owner inside a write tx.
func (s *Store) GetCharacter(tx *WriteTx, ownerID, characterID string) (*CharacterRow, error) {
	return scanCharacterInto(tx.Tx().QueryRow(
		`SELECT `+characterColumns+` FROM characters WHERE owner_id = ? AND character_id = ?`,
		ownerID, characterID))
}

// GetCharacterDB is the read-only variant outside a write transaction.
func (s *Store) GetCharacterDB(ownerID, characterID string) (*CharacterRow, error) {
	return scanCharacterInto(s.db.QueryRow(
		`SELECT `+characterColumns+` FROM characters WHERE owner_id = ? AND character_id = ?`,
		ownerID, characterID))
}

// GetCharacterByID loads one character by globally unique character_id without
// scoping to a space; callers must verify the owner space against current
// authorization before exposing the row.
func (s *Store) GetCharacterByID(characterID string) (*CharacterRow, error) {
	return scanCharacterInto(s.db.QueryRow(
		`SELECT `+characterColumns+` FROM characters WHERE character_id = ?`,
		characterID))
}

// GetCharacterByAlbum resolves the character owning an album in one space.
func (s *Store) GetCharacterByAlbum(ownerID, albumID string) (*CharacterRow, error) {
	return scanCharacterInto(s.db.QueryRow(
		`SELECT `+characterColumns+` FROM characters WHERE owner_id = ? AND album_id = ? AND `+activeCharacter,
		ownerID, albumID))
}

// ListCharactersByOwner returns the owner's active characters ordered by id with
// keyset pagination (afterID empty for the first page).
func (s *Store) ListCharactersByOwner(ownerID string, limit int, afterID string) ([]CharacterRow, error) {
	return s.ListCharactersByOwnerFiltered(ownerID, "", limit, afterID)
}

// ListCharactersByOwnerFiltered additionally restricts to one character id
// when characterID is non-empty (R01 filter).
func (s *Store) ListCharactersByOwnerFiltered(ownerID, characterID string, limit int, afterID string) ([]CharacterRow, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	q := `SELECT ` + characterColumns + ` FROM characters WHERE owner_id = ? AND ` + activeCharacter
	args := []any{ownerID}
	if characterID != "" {
		q += ` AND character_id = ?`
		args = append(args, characterID)
	}
	if afterID != "" {
		q += ` AND character_id > ?`
		args = append(args, afterID)
	}
	q += ` ORDER BY character_id LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("v2store: list characters: %w", err)
	}
	defer rows.Close()
	var out []CharacterRow
	for rows.Next() {
		r, err := scanCharacterInto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// CreateAlbum turns a text-only character into its one album, applying the
// first policy snapshot. It must run in the same write transaction as the
// operation receipt. The album id is assigned by the caller.
func (s *Store) CreateAlbum(tx *WriteTx, ownerID, characterID, albumID, name, mode, timezone string, policy AlbumPolicy) (int64, error) {
	now := NowMs()
	res, err := tx.Tx().Exec(
		`UPDATE characters SET
			album_id = ?, album_name = ?, album_mode = ?, album_timezone = ?, album_revision = 1,
			sharing_enabled = ?, sharing_daily_limit = ?, sharing_daily_window_min = ?,
			sharing_try_on_limit = ?, sharing_try_on_window_min = ?,
			generation_agent_enabled = ?, generation_preset = ?,
			generation_max_daily_count = ?, generation_min_interval_min = ?, generation_max_daily_units = ?,
			generation_provider_ref = ?, consent_notice_version = ?, consent_reference_scope = ?,
			consent_accepted_ms = ?,
			updated_ms = ?
		 WHERE owner_id = ? AND character_id = ? AND album_id IS NULL`,
		albumID, nameNullable(name), mode, timezone,
		boolInt(policy.SharingEnabled, true),
		intOr(policy.SharingDailyLimit, 12),
		intOr(policy.SharingDailyWindowMin, 60),
		intOr(policy.SharingTryOnLimit, 3),
		intOr(policy.SharingTryOnWindowMin, 120),
		boolInt(policy.GenerationAgentEnabled, false),
		strOr(policy.GenerationPreset, "conservative"),
		intOr(policy.GenerationMaxDailyCount, 2),
		intOr(policy.GenerationMinIntervalMin, 120),
		intOr(policy.GenerationMaxDailyUnits, 10000),
		nullablePtr(policy.GenerationProviderRef),
		nullablePtr(policy.ConsentNoticeVersion),
		nullablePtr(policy.ConsentReferenceScope),
		consentAcceptedMs(policy),
		now,
		ownerID, characterID,
	)
	if err != nil {
		return 0, fmt.Errorf("v2store: create album: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		row, err := s.GetCharacter(tx, ownerID, characterID)
		if errors.Is(err, ErrNotFound) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		if row.AlbumID.Valid {
			return 0, ErrAlbumExists
		}
		return 0, ErrNotFound
	}
	return 1, nil
}

// UpdateAlbumPolicy fully replaces the writable policy of an existing album
// and checks the expected revision inside the same transaction so concurrent
// updates under different keys cannot both win.
func (s *Store) UpdateAlbumPolicy(tx *WriteTx, ownerID, characterID string, expectedRevision int64, policy AlbumPolicy) (int64, error) {
	now := NowMs()
	res, err := tx.Tx().Exec(
		`UPDATE characters SET
			sharing_enabled = ?, sharing_daily_limit = ?, sharing_daily_window_min = ?,
			sharing_try_on_limit = ?, sharing_try_on_window_min = ?,
			generation_agent_enabled = ?, generation_preset = ?,
			generation_max_daily_count = ?, generation_min_interval_min = ?, generation_max_daily_units = ?,
			generation_provider_ref = ?, consent_notice_version = ?, consent_reference_scope = ?,
			consent_accepted_ms = CASE WHEN ? THEN consent_accepted_ms ELSE ? END,
			album_revision = album_revision + 1,
			updated_ms = ?
		 WHERE owner_id = ? AND character_id = ? AND album_id IS NOT NULL AND album_revision = ?`,
		boolInt(policy.SharingEnabled, true),
		intOr(policy.SharingDailyLimit, 12),
		intOr(policy.SharingDailyWindowMin, 60),
		intOr(policy.SharingTryOnLimit, 3),
		intOr(policy.SharingTryOnWindowMin, 120),
		boolInt(policy.GenerationAgentEnabled, false),
		strOr(policy.GenerationPreset, "conservative"),
		intOr(policy.GenerationMaxDailyCount, 2),
		intOr(policy.GenerationMinIntervalMin, 120),
		intOr(policy.GenerationMaxDailyUnits, 10000),
		nullablePtr(policy.GenerationProviderRef),
		nullablePtr(policy.ConsentNoticeVersion),
		nullablePtr(policy.ConsentReferenceScope),
		policy.PreserveConsentTime, consentAcceptedMs(policy),
		now,
		ownerID, characterID, expectedRevision,
	)
	if err != nil {
		return 0, fmt.Errorf("v2store: update album policy: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		row, err := s.GetCharacter(tx, ownerID, characterID)
		if errors.Is(err, ErrNotFound) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		if !row.AlbumID.Valid {
			return 0, ErrAlbumNotCreated
		}
		return 0, ErrRevisionConflict
	}
	return expectedRevision + 1, nil
}

// BindingRow is one host binding of a space.
type BindingRow struct {
	BindingID     string
	OwnerID       string
	HostID        string
	SubjectDigest string
	GrantedMs     int64
	RevokedMs     sql.NullInt64
	Revision      int64
}

// CreateBinding inserts the binding row and the initial grant set in one
// transaction. The caller must have validated and consumed the binding proof.
func (s *Store) CreateBinding(tx *WriteTx, binding BindingRow, grants []GrantInput) error {
	now := NowMs()
	if binding.GrantedMs == 0 {
		binding.GrantedMs = now
	}
	var one int
	err := tx.Tx().QueryRow(`SELECT 1 FROM bindings WHERE binding_id = ?`, binding.BindingID).Scan(&one)
	if err == nil {
		return ErrBindingExists
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	err = tx.Tx().QueryRow(
		`SELECT 1 FROM bindings WHERE host_id = ? AND subject_digest = ? AND revoked_ms IS NULL`,
		binding.HostID, binding.SubjectDigest).Scan(&one)
	if err == nil {
		return ErrBindingExists
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := validateGrantSetTx(tx.Tx(), binding.OwnerID, grants); err != nil {
		return err
	}
	_, err = tx.Tx().Exec(
		`INSERT INTO bindings (binding_id, owner_id, host_id, subject_digest, granted_ms, revision, created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?,?,?)`,
		binding.BindingID, binding.OwnerID, binding.HostID, binding.SubjectDigest,
		binding.GrantedMs, 1, now, now,
	)
	if err != nil {
		return fmt.Errorf("v2store: insert binding: %w", err)
	}
	for _, g := range grants {
		if err := insertGrant(tx.Tx(), g, binding.BindingID, binding.OwnerID, now); err != nil {
			return err
		}
	}
	return nil
}

// GrantInput is one album authorization of a binding.
type GrantInput struct {
	AlbumID   string
	Scopes    string // JSON array string
	IsDefault bool
}

func insertGrant(tx *sql.Tx, g GrantInput, bindingID, ownerID string, now int64) error {
	_, err := tx.Exec(
		`INSERT INTO grants (binding_id, album_id, owner_id, scopes_json, is_default, granted_ms, revision, created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?,1,?,?)`,
		bindingID, g.AlbumID, ownerID, g.Scopes, boolFrom(g.IsDefault), now, now, now)
	if err != nil {
		return fmt.Errorf("v2store: insert grant: %w", err)
	}
	return nil
}

// validateGrantSetTx enforces the service-rule half of the grant constraints
// inside the business transaction: every album must belong to the target
// space, there may be at most one default, no duplicate album, and scopes must
// be a JSON array of strings. Empty grant sets are valid and grant nothing.
func validateGrantSetTx(tx *sql.Tx, ownerID string, grants []GrantInput) error {
	seen := make(map[string]struct{}, len(grants))
	defaults := 0
	for _, g := range grants {
		if strings.TrimSpace(g.AlbumID) == "" {
			return fmt.Errorf("%w: empty album id", ErrInvalidGrants)
		}
		if _, dup := seen[g.AlbumID]; dup {
			return fmt.Errorf("%w: duplicate album %s", ErrInvalidGrants, g.AlbumID)
		}
		seen[g.AlbumID] = struct{}{}
		var scopes []string
		if err := json.Unmarshal([]byte(g.Scopes), &scopes); err != nil {
			return fmt.Errorf("%w: scopes must be a JSON string array", ErrInvalidGrants)
		}
		if g.IsDefault {
			defaults++
		}
		var characterID string
		err := tx.QueryRow(
			`SELECT character_id FROM characters WHERE owner_id = ? AND album_id = ? AND `+activeCharacter,
			ownerID, g.AlbumID).Scan(&characterID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: album %s not in target space", ErrInvalidGrants, g.AlbumID)
		}
		if err != nil {
			return err
		}
	}
	if defaults > 1 {
		return fmt.Errorf("%w: at most one default album", ErrInvalidGrants)
	}
	return nil
}

// ReplaceGrants applies a full grant-set replacement for one binding: grants
// present in the new set are updated, missing ones are soft-revoked, new ones
// are inserted. The binding's revision advances conditionally on the expected
// revision so stale writes cannot overwrite newer state.
func (s *Store) ReplaceGrants(tx *WriteTx, ownerID, bindingID string, expectedRevision int64, grants []GrantInput) (int64, error) {
	now := NowMs()
	row := tx.Tx().QueryRow(
		`SELECT owner_id, revoked_ms, revision FROM bindings WHERE binding_id = ?`, bindingID)
	var bindOwner string
	var revoked sql.NullInt64
	var revision int64
	if err := row.Scan(&bindOwner, &revoked, &revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	if bindOwner != ownerID {
		return 0, ErrNotFound
	}
	if revoked.Valid {
		return 0, ErrBindingRevoked
	}
	if revision != expectedRevision {
		return 0, ErrRevisionConflict
	}
	if err := validateGrantSetTx(tx.Tx(), ownerID, grants); err != nil {
		return 0, err
	}

	// Clear the old default first so an incoming default can be applied in
	// any input order without tripping the one-default partial unique index.
	if _, err := tx.Tx().Exec(
		`UPDATE grants SET is_default = 0, updated_ms = ? WHERE binding_id = ? AND revoked_ms IS NULL AND is_default = 1`,
		now, bindingID); err != nil {
		return 0, fmt.Errorf("v2store: clear default grant: %w", err)
	}

	// Soft-revoke everything not in the incoming set.
	keep := make(map[string]struct{}, len(grants))
	for _, g := range grants {
		keep[g.AlbumID] = struct{}{}
	}
	rows, err := tx.Tx().Query(
		`SELECT album_id FROM grants WHERE binding_id = ? AND revoked_ms IS NULL`, bindingID)
	if err != nil {
		return 0, err
	}
	var toRevoke []string
	for rows.Next() {
		var albumID string
		if err := rows.Scan(&albumID); err != nil {
			rows.Close()
			return 0, err
		}
		if _, ok := keep[albumID]; !ok {
			toRevoke = append(toRevoke, albumID)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, albumID := range toRevoke {
		if _, err := tx.Tx().Exec(
			`UPDATE grants SET revoked_ms = ?, updated_ms = ? WHERE binding_id = ? AND album_id = ? AND revoked_ms IS NULL`,
			now, now, bindingID, albumID); err != nil {
			return 0, fmt.Errorf("v2store: revoke grant: %w", err)
		}
	}

	// Upsert the incoming set.
	for _, g := range grants {
		res, err := tx.Tx().Exec(
			`UPDATE grants SET scopes_json = ?, is_default = ?, revoked_ms = NULL, revision = revision + 1, updated_ms = ?
			 WHERE binding_id = ? AND album_id = ?`,
			g.Scopes, boolFrom(g.IsDefault), now, bindingID, g.AlbumID)
		if err != nil {
			return 0, fmt.Errorf("v2store: update grant: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n == 0 {
			if err := insertGrant(tx.Tx(), g, bindingID, ownerID, now); err != nil {
				return 0, err
			}
		}
	}

	// Advance the binding revision conditionally.
	res, err := tx.Tx().Exec(
		`UPDATE bindings SET revision = revision + 1, updated_ms = ? WHERE binding_id = ? AND revision = ?`,
		now, bindingID, expectedRevision)
	if err != nil {
		return 0, fmt.Errorf("v2store: bump binding revision: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ErrRevisionConflict
	}
	return expectedRevision + 1, nil
}

// RevokeBinding soft-revokes the binding and all its live grants. Character
// rows are never touched: the last unbind must not delete characters. The
// revision precondition is enforced inside the transaction.
func (s *Store) RevokeBinding(tx *WriteTx, ownerID, bindingID string, expectedRevision int64) (int64, error) {
	now := NowMs()
	res, err := tx.Tx().Exec(
		`UPDATE bindings SET revoked_ms = ?, revision = revision + 1, updated_ms = ?
		 WHERE binding_id = ? AND owner_id = ? AND revoked_ms IS NULL AND revision = ?`,
		now, now, bindingID, ownerID, expectedRevision)
	if err != nil {
		return 0, fmt.Errorf("v2store: revoke binding: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		row := tx.Tx().QueryRow(`SELECT owner_id, revoked_ms, revision FROM bindings WHERE binding_id = ?`, bindingID)
		var bindOwner string
		var revoked sql.NullInt64
		var revision int64
		if err := row.Scan(&bindOwner, &revoked, &revision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, ErrNotFound
			}
			return 0, err
		}
		if bindOwner != ownerID {
			return 0, ErrNotFound
		}
		if revoked.Valid {
			return 0, ErrBindingRevoked
		}
		return 0, ErrRevisionConflict
	}
	if _, err := tx.Tx().Exec(
		`UPDATE grants SET revoked_ms = ?, updated_ms = ? WHERE binding_id = ? AND revoked_ms IS NULL`,
		now, now, bindingID); err != nil {
		return 0, fmt.Errorf("v2store: revoke grants: %w", err)
	}
	return expectedRevision + 1, nil
}

// GrantRow is one persisted grant.
type GrantRow struct {
	BindingID string
	AlbumID   string
	OwnerID   string
	Scopes    string
	IsDefault bool
	GrantedMs int64
	RevokedMs sql.NullInt64
	Revision  int64
}

// ListGrants returns all grants of a binding (including revoked history).
func (s *Store) ListGrants(bindingID string) ([]GrantRow, error) {
	rows, err := s.db.Query(
		`SELECT binding_id, album_id, owner_id, scopes_json, is_default, granted_ms, revoked_ms, revision
		 FROM grants WHERE binding_id = ? ORDER BY album_id`, bindingID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list grants: %w", err)
	}
	defer rows.Close()
	return scanGrants(rows)
}

// ListLiveGrants returns only live grants of a binding.
func (s *Store) ListLiveGrants(bindingID string) ([]GrantRow, error) {
	rows, err := s.db.Query(
		`SELECT binding_id, album_id, owner_id, scopes_json, is_default, granted_ms, revoked_ms, revision
		 FROM grants WHERE binding_id = ? AND revoked_ms IS NULL ORDER BY album_id`, bindingID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list live grants: %w", err)
	}
	defer rows.Close()
	return scanGrants(rows)
}

// ListBindingsByOwner returns all bindings of a space, live first.
func (s *Store) ListBindingsByOwner(ownerID string) ([]BindingRow, error) {
	rows, err := s.db.Query(
		`SELECT binding_id, owner_id, host_id, subject_digest, granted_ms, revoked_ms, revision
		 FROM bindings WHERE owner_id = ? ORDER BY (revoked_ms IS NULL) DESC, binding_id`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("v2store: list bindings: %w", err)
	}
	defer rows.Close()
	var out []BindingRow
	for rows.Next() {
		var b BindingRow
		if err := rows.Scan(&b.BindingID, &b.OwnerID, &b.HostID, &b.SubjectDigest,
			&b.GrantedMs, &b.RevokedMs, &b.Revision); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// GetBinding loads one binding by id (any state).
func (s *Store) GetBinding(bindingID string) (*BindingRow, error) {
	row := s.db.QueryRow(
		`SELECT binding_id, owner_id, host_id, subject_digest, granted_ms, revoked_ms, revision
		 FROM bindings WHERE binding_id = ?`, bindingID)
	var b BindingRow
	err := row.Scan(&b.BindingID, &b.OwnerID, &b.HostID, &b.SubjectDigest,
		&b.GrantedMs, &b.RevokedMs, &b.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// CountPendingDeliveries returns the number of reserved/unknown deliveries for
// a binding, used for the revocation impact summary.
func (s *Store) CountPendingDeliveries(bindingID string) (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM deliveries WHERE binding_id = ? AND status IN ('reserved','unknown')`,
		bindingID).Scan(&n)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ListManagedSpaces returns the configured primary space plus any isolated
// spaces explicitly created by this manager (persisted as space.create
// operation receipts so management authority survives restart within the
// seven-table schema).
func (s *Store) ListManagedSpaces(principalKey, primarySpaceID string) (map[string]struct{}, error) {
	spaces := map[string]struct{}{primarySpaceID: {}}
	rows, err := s.db.Query(
		`SELECT DISTINCT target_id FROM operations
		 WHERE principal_key = ? AND action = 'space.create' AND target_type = 'space'
		   AND decision = 'applied' AND target_id IS NOT NULL`, principalKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var spaceID string
		if err := rows.Scan(&spaceID); err != nil {
			return nil, err
		}
		spaces[spaceID] = struct{}{}
	}
	return spaces, rows.Err()
}

// RecordSpaceCreated persists the management association for a newly isolated
// space inside the R06 business transaction.
func RecordSpaceCreated(tx *WriteTx, principalKey, bindingID, fingerprint, spaceID string, now int64) error {
	_, err := tx.Tx().Exec(
		`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
			target_type, target_id, source, created_ms, updated_ms)
		 VALUES (?,?,?,?,?,?,?,?,?,?)`,
		principalKey, "space.create:"+bindingID, fingerprint, "space.create", DecisionApplied,
		"space", spaceID, "internal", now, now)
	if err != nil {
		return fmt.Errorf("v2store: record space create: %w", err)
	}
	return nil
}

// SpaceExists reports whether a space is known in persisted data or created
// isolated-space receipts.
func (s *Store) SpaceExists(spaceID string) (bool, error) {
	var exists int
	err := s.db.QueryRow(
		`SELECT EXISTS(SELECT 1 FROM characters WHERE owner_id = ?)
		     OR EXISTS(SELECT 1 FROM bindings WHERE owner_id = ?)
		     OR EXISTS(SELECT 1 FROM operations WHERE action = 'space.create' AND target_type = 'space' AND target_id = ?)`,
		spaceID, spaceID, spaceID).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists == 1, nil
}

// GenerationUsageRow is one generation task shown in the day usage view.
type GenerationUsageRow struct {
	TaskID          string
	State           string
	TriggerKind     string
	EstimateUnits   int64
	QuotaDay        string
	QuotaTimezone   string
	BlockReleasedMs sql.NullInt64
	QuotaReleasedMs sql.NullInt64
	CreatedMs       int64
	UpdatedMs       int64
}

// DayUsage aggregates real generation usage for one space, album and local
// quota day. Tasks that released their original-day quota or were cancelled
// do not occupy a slot; manual gap release keeps the uncertain task and its
// original-day quota occupied.
type DayUsage struct {
	GenerationCount int
	EstimatedUnits  int64
	UncertainCount  int
	RecentTasks     []GenerationUsageRow
}

// AlbumUsageDay reads per-day generation usage scoped by owner and album.
func (s *Store) AlbumUsageDay(ownerID, albumID, day string) (DayUsage, error) {
	var u DayUsage
	err := s.db.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(estimate_units), 0),
		        COALESCE(SUM(CASE WHEN state = 'failed_uncertain' THEN 1 ELSE 0 END), 0)
		 FROM generations
		 WHERE owner_id = ? AND album_id = ? AND quota_day = ?
		   AND quota_released_ms IS NULL AND state NOT IN ('failed_refundable','cancelled')`,
		ownerID, albumID, day).Scan(&u.GenerationCount, &u.EstimatedUnits, &u.UncertainCount)
	if err != nil {
		return u, fmt.Errorf("v2store: album usage day: %w", err)
	}
	rows, err := s.db.Query(
		`SELECT task_id, state, trigger_kind, estimate_units, quota_day, quota_timezone,
		        block_released_ms, quota_released_ms, created_ms, updated_ms
		 FROM generations
		 WHERE owner_id = ? AND album_id = ? AND quota_day = ?
		 ORDER BY updated_ms DESC, task_id ASC LIMIT 20`,
		ownerID, albumID, day)
	if err != nil {
		return u, fmt.Errorf("v2store: album usage tasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r GenerationUsageRow
		if err := rows.Scan(&r.TaskID, &r.State, &r.TriggerKind, &r.EstimateUnits, &r.QuotaDay, &r.QuotaTimezone,
			&r.BlockReleasedMs, &r.QuotaReleasedMs, &r.CreatedMs, &r.UpdatedMs); err != nil {
			return u, err
		}
		u.RecentTasks = append(u.RecentTasks, r)
	}
	return u, rows.Err()
}

// FindLiveBinding resolves the current live binding of a verified host
// account, if any.
func (s *Store) FindLiveBinding(hostID, subjectDigest string) (*BindingRow, error) {
	row := s.db.QueryRow(
		`SELECT binding_id, owner_id, host_id, subject_digest, granted_ms, revoked_ms, revision
		 FROM bindings WHERE host_id = ? AND subject_digest = ? AND revoked_ms IS NULL`,
		hostID, subjectDigest)
	var b BindingRow
	err := row.Scan(&b.BindingID, &b.OwnerID, &b.HostID, &b.SubjectDigest,
		&b.GrantedMs, &b.RevokedMs, &b.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func scanGrants(rows *sql.Rows) ([]GrantRow, error) {
	var out []GrantRow
	for rows.Next() {
		var g GrantRow
		var isDefault int
		if err := rows.Scan(&g.BindingID, &g.AlbumID, &g.OwnerID, &g.Scopes, &isDefault,
			&g.GrantedMs, &g.RevokedMs, &g.Revision); err != nil {
			return nil, err
		}
		g.IsDefault = isDefault == 1
		out = append(out, g)
	}
	return out, rows.Err()
}

func boolFrom(b bool) int {
	if b {
		return 1
	}
	return 0
}

func boolInt(p *bool, def bool) int {
	if p == nil {
		return boolFrom(def)
	}
	return boolFrom(*p)
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func strOr(p *string, def string) string {
	if p == nil || *p == "" {
		return def
	}
	return *p
}

func nameNullable(name string) any {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	return name
}

func nullablePtr(p *string) any {
	if p == nil {
		return nil
	}
	if strings.TrimSpace(*p) == "" {
		return nil
	}
	return *p
}

func consentAcceptedMs(p AlbumPolicy) any {
	if p.ConsentNoticeVersion == nil || strings.TrimSpace(*p.ConsentNoticeVersion) == "" {
		return nil
	}
	return NowMs()
}
