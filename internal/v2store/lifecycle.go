package v2store

import "database/sql"

// GetAlbumHistory includes deleted profiles. The caller must verify
// ownership and visibility before exposing the row or its assets.
func (s *Store) GetAlbumHistory(albumID string) (*CharacterRow, error) {
	return scanCharacterInto(s.db.QueryRow(`SELECT `+characterColumns+` FROM characters WHERE album_id=?`, albumID))
}

// RemovedAssets reads removed non-purged assets outside a write transaction
// (used for pre-verifying original file readability before opening a short
// write transaction).
func (s *Store) RemovedAssets(ownerID, characterID string) ([]AssetRow, error) {
	q := `SELECT ` + assetColumns + ` FROM assets WHERE owner_id=? AND availability='removed' AND purged_ms IS NULL`
	args := []any{ownerID}
	if characterID != "" {
		q += " AND character_id=?"
		args = append(args, characterID)
	}
	rows, err := s.db.Query(q+" ORDER BY version_id", args...)
	if err != nil {
		return nil, err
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

// RemovedAssetsTx reads the same snapshot as the recycle-bin profiles.
// Empty characterID selects the entire space, including hidden references.
func (s *Store) RemovedAssetsTx(tx *sql.Tx, ownerID, characterID string) ([]AssetRow, error) {
	q := `SELECT ` + assetColumns + ` FROM assets WHERE owner_id=? AND availability='removed' AND purged_ms IS NULL`
	args := []any{ownerID}
	if characterID != "" {
		q += " AND character_id=?"
		args = append(args, characterID)
	}
	rows, err := tx.Query(q+" ORDER BY version_id", args...)
	if err != nil {
		return nil, err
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

func (s *Store) GetOwnedAssetTx(tx *WriteTx, ownerID, versionID string) (*AssetRow, error) {
	return scanAsset(tx.Tx().QueryRow(`SELECT `+assetColumns+` FROM assets WHERE owner_id=? AND version_id=?`, ownerID, versionID))
}
