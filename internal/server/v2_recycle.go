package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

type recycledCharacter struct {
	ID           string `json:"character_id"`
	DisplayName  string `json:"display_name"`
	AlbumID      any    `json:"album_id"`
	Batch        string `json:"delete_batch_id"`
	DeletedAt    string `json:"deleted_at"`
	Cover        any    `json:"cover_version_id"`
	BatchPhotos  int    `json:"character_deleted_photo_count"`
	SinglePhotos int    `json:"single_deleted_photo_count"`
	References   int    `json:"reference_count"`
}

type binSnapshot struct {
	revision   string
	characters []*recycledCharacter
	assets     []v2store.AssetRow
	deleted    map[string]*recycledCharacter
}

// Hash database facts in stable order, including non-displayable references.
// File availability is intentionally outside the snapshot.
func (v *V2Service) recycleSnapshot(tx *sql.Tx, owner string) (*binSnapshot, error) {
	rows, err := tx.Query(`SELECT character_id,display_name,album_id,delete_batch_id,deleted_ms,cover_version_id
		FROM characters WHERE owner_id=? AND deleted_ms IS NOT NULL AND purged_ms IS NULL ORDER BY character_id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bin := &binSnapshot{characters: []*recycledCharacter{}, deleted: map[string]*recycledCharacter{}}
	h := sha256.New()
	enc := json.NewEncoder(h)
	enc.Encode(owner)
	for rows.Next() {
		c := new(recycledCharacter)
		var album, cover sql.NullString
		var deleted int64
		if err := rows.Scan(&c.ID, &c.DisplayName, &album, &c.Batch, &deleted, &cover); err != nil {
			return nil, err
		}
		c.AlbumID, c.Cover, c.DeletedAt = lifeString(album), lifeString(cover), msToRFC3339(deleted)
		bin.characters = append(bin.characters, c)
		bin.deleted[c.ID] = c
		enc.Encode([]string{c.ID, c.Batch})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	bin.assets, err = v.store.RemovedAssetsTx(tx, owner, "")
	if err != nil {
		return nil, err
	}
	for _, a := range bin.assets {
		enc.Encode([]any{a.VersionID, a.Revision, lifeString(a.DeleteBatchID)})
		if c := bin.deleted[a.CharacterID]; c != nil {
			switch {
			case a.Purpose == "reference":
				c.References++
			case a.DeleteBatchID.Valid:
				c.BatchPhotos++
			default:
				c.SinglePhotos++
			}
		}
	}
	bin.revision = hex.EncodeToString(h.Sum(nil))
	return bin, nil
}

func (v *V2Service) handleRecycleBin(w http.ResponseWriter, r *http.Request) {
	id := v.lifecycleAdmin(w, r)
	if id == nil {
		return
	}
	tx, err := v.store.BeginWrite()
	if err != nil {
		writeV2Error(w, 500, "internal_error")
		return
	}
	bin, err := v.recycleSnapshot(tx.Tx(), id.ownerID)
	tx.Rollback()
	if err != nil {
		writeV2Error(w, 500, "internal_error")
		return
	}
	photos := []lifeResult{}
	for i := range bin.assets {
		a := &bin.assets[i]
		if a.Purpose == "reference" {
			continue
		}
		source := "single_delete"
		if a.DeleteBatchID.Valid {
			source = "character_delete"
		}
		photos = append(photos, lifeResult{
			"character_id": a.CharacterID, "album_id": lifeString(a.AlbumID), "version_id": a.VersionID, "photo_id": a.PhotoID,
			"purpose": a.Purpose, "revision": a.Revision, "removed_at": msToRFC3339(a.RemovedMs.Int64),
			"delete_source": source, "delete_batch_id": lifeString(a.DeleteBatchID), "character_in_recycle_bin": bin.deleted[a.CharacterID] != nil,
			"original_available": v.originalPresent(a),
		})
	}
	n := len(bin.characters)
	writeV2JSON(w, 200, v2Envelope{Data: lifeResult{"recycle_bin_revision": bin.revision, "characters": bin.characters, "photos": photos,
		"counts": lifeResult{"characters": n, "photos": len(photos), "total": n + len(photos)}}})
}

type preVerifiedOriginal struct {
	storageRef sql.NullString
	sha256     string
	readable   bool
}

func (v *V2Service) preVerifyRemovedOriginals(owner, cid, singleVersionID string) map[string]preVerifiedOriginal {
	out := map[string]preVerifiedOriginal{}
	if singleVersionID != "" {
		if a, err := v.store.GetAssetByVersion(singleVersionID); err == nil && a.OwnerID == owner {
			out[a.VersionID] = preVerifiedOriginal{
				storageRef: a.StorageRef,
				sha256:     a.Sha256,
				readable:   v.originalReadable(a),
			}
			if cid == "" {
				cid = a.CharacterID
			}
		}
	}
	if cid != "" {
		if all, err := v.store.RemovedAssets(owner, cid); err == nil {
			for i := range all {
				a := &all[i]
				if _, seen := out[a.VersionID]; seen {
					continue
				}
				out[a.VersionID] = preVerifiedOriginal{
					storageRef: a.StorageRef,
					sha256:     a.Sha256,
					readable:   v.originalReadable(a),
				}
			}
		}
	}
	return out
}

func (v *V2Service) handleRestoreCharacter(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Batch string `json:"delete_batch_id"`
	}
	cid := r.PathValue("character_id")
	var preVerified map[string]preVerifiedOriginal
	v.lifecycleWriteWithPrepare(w, r, "character.restore", "character", cid, &body, func(owner string) {
		if strings.TrimSpace(body.Batch) != "" {
			preVerified = v.preVerifyRemovedOriginals(owner, cid, "")
		}
	}, func(tx *v2store.WriteTx, owner string, now int64) (lifeResult, error) {
		if strings.TrimSpace(body.Batch) == "" {
			return nil, lifeError(422, "invalid_argument")
		}
		c, err := v.store.GetCharacter(tx, owner, cid)
		if err != nil {
			return nil, err
		}
		if c.PurgedMs.Valid {
			return nil, lifeError(410, "purged")
		}
		if !c.DeletedMs.Valid || c.DeleteBatchID.String != body.Batch {
			return nil, lifeError(409, "batch_mismatch")
		}
		return v.restoreFromBin(tx, c, nil, true, now, preVerified)
	})
}

func (v *V2Service) handleRestorePhoto(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RestoreCharacter bool `json:"restore_character"`
	}
	vid := r.PathValue("version_id")
	var preVerified map[string]preVerifiedOriginal
	v.lifecycleWriteWithPrepare(w, r, "photo.restore", "photo_version", vid, &body, func(owner string) {
		preVerified = v.preVerifyRemovedOriginals(owner, "", vid)
	}, func(tx *v2store.WriteTx, owner string, now int64) (lifeResult, error) {
		a, err := v.store.GetOwnedAssetTx(tx, owner, vid)
		if err != nil {
			return nil, err
		}
		if a.Purpose == "reference" {
			return nil, v2store.ErrNotFound
		}
		c, err := v.store.GetCharacter(tx, owner, a.CharacterID)
		if err != nil {
			return nil, err
		}
		if c.PurgedMs.Valid {
			return nil, lifeError(410, "character_purged")
		}
		if a.PurgedMs.Valid {
			return nil, lifeError(410, "purged")
		}
		if a.Availability != "removed" {
			return nil, lifeError(409, "not_in_recycle_bin")
		}
		return v.restoreFromBin(tx, c, a, body.RestoreCharacter, now, preVerified)
	})
}

// A nil target restores the current deletion batch. A single-photo restore
// brings back only the requested version and the profile's frozen references.
func (v *V2Service) restoreFromBin(tx *v2store.WriteTx, c *v2store.CharacterRow, target *v2store.AssetRow, restoreCharacter bool, now int64, preVerified map[string]preVerifiedOriginal) (lifeResult, error) {
	owner, cid := c.OwnerID, c.CharacterID
	batch := c.DeleteBatchID.String
	var selected []v2store.AssetRow
	if target != nil {
		selected = append(selected, *target)
	}
	if c.DeletedMs.Valid && restoreCharacter {
		all, err := v.store.RemovedAssetsTx(tx.Tx(), owner, cid)
		if err != nil {
			return nil, err
		}
		for _, a := range all {
			if a.DeleteBatchID.Valid && a.DeleteBatchID.String == batch && (target == nil || a.Purpose == "reference") {
				selected = append(selected, a)
			}
		}
	}
	seen := map[string]bool{}
	for i := range selected {
		a := &selected[i]
		var exists bool
		if err := tx.Tx().QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE owner_id=? AND character_id=? AND photo_id=? AND availability='current')`, owner, cid, a.PhotoID).Scan(&exists); err != nil {
			return nil, err
		}
		if seen[a.PhotoID] || exists {
			return nil, lifeError(409, "photo_version_conflict")
		}
		seen[a.PhotoID] = true
		readable := false
		if pv, ok := preVerified[a.VersionID]; ok && pv.storageRef == a.StorageRef && pv.sha256 == a.Sha256 {
			readable = pv.readable && v.originalPresent(a)
		} else {
			readable = v.originalReadable(a)
		}
		if !readable {
			return nil, lifeError(409, "original_unavailable")
		}
	}
	if c.DeletedMs.Valid && !restoreCharacter {
		return nil, lifeError(409, "character_in_recycle_bin")
	}
	for _, a := range selected {
		if _, err := tx.Tx().Exec(`UPDATE assets SET availability='current',removed_ms=NULL,delete_batch_id=NULL,revision=revision+1,updated_ms=?
			WHERE owner_id=? AND version_id=? AND availability='removed' AND purged_ms IS NULL`, now, owner, a.VersionID); err != nil {
			return nil, err
		}
	}
	data := lifeResult{"restored": true, "character_id": cid, "restored_asset_count": len(selected)}
	if target != nil {
		data["version_id"] = target.VersionID
	}
	if c.DeletedMs.Valid {
		if target != nil {
			if _, err := tx.Tx().Exec(`UPDATE assets SET delete_batch_id=NULL,revision=revision+1,updated_ms=?
				WHERE owner_id=? AND character_id=? AND delete_batch_id=? AND purpose IN ('daily','try_on') AND availability='removed' AND purged_ms IS NULL`, now, owner, cid, batch); err != nil {
				return nil, err
			}
		}
		var valid bool
		if err := tx.Tx().QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE owner_id=? AND character_id=? AND album_id=? AND photo_id=? AND version_id=?
			AND purpose IN ('daily','try_on') AND availability='current' AND purged_ms IS NULL)`, owner, cid, c.AlbumID, c.CoverPhotoID, c.CoverVersionID).Scan(&valid); err != nil {
			return nil, err
		}
		if !valid {
			c.CoverPhotoID, c.CoverVersionID = sql.NullString{}, sql.NullString{}
		}
		if _, err := tx.Tx().Exec(`UPDATE characters SET deleted_ms=NULL,delete_batch_id=NULL,profile_revision=profile_revision+1,
			sharing_enabled=0,generation_agent_enabled=0,cover_photo_id=?,cover_version_id=?,updated_ms=?
				WHERE owner_id=? AND character_id=?`, c.CoverPhotoID, c.CoverVersionID, now, owner, cid); err != nil {
			return nil, err
		}
		data["revision"] = c.ProfileRevision + 1
	}
	return data, nil
}

func (v *V2Service) handlePurge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scope       string `json:"scope"`
		CharacterID string `json:"character_id"`
		VersionID   string `json:"version_id"`
		Revision    string `json:"recycle_bin_revision"`
	}
	var filesToDelete []v2store.AssetRow
	v.lifecycleWriteWithHooks(w, r, "recycle_bin.purge", "recycle_bin", "", &body, nil, func(tx *v2store.WriteTx, owner string, now int64) (lifeResult, error) {
		filesToDelete = nil
		invalid := lifeError(422, "invalid_argument")
		chars := `UPDATE characters SET purged_ms=? WHERE owner_id=? AND deleted_ms IS NOT NULL AND purged_ms IS NULL`
		assets := `UPDATE assets SET purged_ms=?,revision=revision+1,updated_ms=? WHERE owner_id=? AND availability='removed' AND purged_ms IS NULL`
		args := []any{now, now, owner}
		var candidates []v2store.AssetRow
		switch body.Scope {
		case "photo":
			if body.VersionID == "" || body.CharacterID != "" || body.Revision != "" {
				return nil, invalid
			}
			a, err := v.store.GetOwnedAssetTx(tx, owner, body.VersionID)
			if err != nil {
				return nil, err
			}
			if a.Purpose == "reference" {
				return nil, v2store.ErrNotFound
			}
			if a.Availability != "removed" || a.PurgedMs.Valid {
				return nil, lifeError(409, "not_in_recycle_bin")
			}
			if err := clearCover(tx, owner, a.VersionID, now); err != nil {
				return nil, err
			}
			candidates = append(candidates, *a)
			assets += " AND version_id=?"
			args = append(args, a.VersionID)
		case "character":
			if body.CharacterID == "" || body.VersionID != "" || body.Revision != "" {
				return nil, invalid
			}
			c, err := v.store.GetCharacter(tx, owner, body.CharacterID)
			if err != nil {
				return nil, err
			}
			if !c.DeletedMs.Valid || c.PurgedMs.Valid {
				return nil, lifeError(409, "not_in_recycle_bin")
			}
			removed, err := v.store.RemovedAssetsTx(tx.Tx(), owner, c.CharacterID)
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, removed...)
			if _, err := tx.Tx().Exec(chars+" AND character_id=?", now, owner, c.CharacterID); err != nil {
				return nil, err
			}
			assets += " AND character_id=?"
			args = append(args, c.CharacterID)
		case "all":
			if body.Revision == "" || body.CharacterID != "" || body.VersionID != "" {
				return nil, invalid
			}
			bin, err := v.recycleSnapshot(tx.Tx(), owner)
			if err != nil {
				return nil, err
			}
			if body.Revision != bin.revision {
				return nil, lifeError(409, "recycle_bin_changed")
			}
			candidates = append(candidates, bin.assets...)
			if _, err := tx.Tx().Exec(chars, now, owner); err != nil {
				return nil, err
			}
		default:
			return nil, invalid
		}
		if _, err := tx.Tx().Exec(assets, args...); err != nil {
			return nil, err
		}
		// After marking rows purged inside the write transaction, collect
		// deduplicated storage_refs whose remaining non-purged reference count
		// has dropped to zero. Physical deletion runs only after tx.Commit().
		seenRef := make(map[string]struct{}, len(candidates))
		for i := range candidates {
			ref := strings.TrimSpace(candidates[i].StorageRef.String)
			if !candidates[i].StorageRef.Valid || ref == "" {
				continue
			}
			if _, dup := seenRef[ref]; dup {
				continue
			}
			seenRef[ref] = struct{}{}
			refs, err := v.store.CountAssetFileReferencesTx(tx, ref, "")
			if err != nil {
				return nil, err
			}
			if refs == 0 {
				filesToDelete = append(filesToDelete, candidates[i])
			}
		}
		return lifeResult{"purged": true, "scope": body.Scope}, nil
	}, func() {
		v.removePurgedAssetFiles(filesToDelete)
	})
}

func (v *V2Service) removePurgedAssetFiles(rows []v2store.AssetRow) {
	for i := range rows {
		absPath, err := v.resolveStoredAsset(&rows[i])
		if err != nil {
			if v.logger != nil {
				v.logger.Warn("v2 purge skipping unsafe storage ref", "storage_ref", rows[i].StorageRef.String, "error", err.Error())
			}
			continue
		}
		v.removeManagedAssetFile(rows[i].StorageRef.String, absPath)
	}
}
