package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

func lifeString(s sql.NullString) any {
	if s.Valid {
		return s.String
	}
	return nil
}

func activeGrantCount(q interface{ QueryRow(string, ...any) *sql.Row }, owner, album string) (int, error) {
	if album == "" {
		return 0, nil
	}
	var n int
	err := q.QueryRow(`SELECT count(*) FROM grants g JOIN bindings b ON b.binding_id=g.binding_id AND b.owner_id=g.owner_id
		WHERE g.owner_id=? AND g.album_id=? AND g.revoked_ms IS NULL AND b.revoked_ms IS NULL`, owner, album).Scan(&n)
	return n, err
}

func clearCover(tx *v2store.WriteTx, owner, version string, now int64) error {
	_, err := tx.Tx().Exec(`UPDATE characters SET cover_photo_id=NULL,cover_version_id=NULL,profile_revision=profile_revision+1,updated_ms=?
		WHERE owner_id=? AND cover_version_id=?`, now, owner, version)
	return err
}

func (v *V2Service) lifecycleAdmin(w http.ResponseWriter, r *http.Request) *v2Identity {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return nil
	}
	if id.kind != "admin" {
		writeV2Error(w, 403, "forbidden")
		return nil
	}
	return id
}

type lifecycleError struct {
	status       int
	code         string
	confirmation *v2store.CharacterRow
	grants       int
}

func (e *lifecycleError) Error() string       { return e.code }
func lifeError(status int, code string) error { return &lifecycleError{status: status, code: code} }

type lifeResult map[string]any
type lifeWrite func(*v2store.WriteTx, string, int64) (lifeResult, error)

// The receipt contains the original response. Replaying it must not consult
// the current batch, revision or visibility of the target.
func (v *V2Service) lifecycleWrite(w http.ResponseWriter, r *http.Request, action, targetType, target string, body any, apply lifeWrite) {
	v.lifecycleWriteWithHooks(w, r, action, targetType, target, body, nil, apply, nil)
}

func (v *V2Service) lifecycleWriteWithPrepare(w http.ResponseWriter, r *http.Request, action, targetType, target string, body any, prepare func(owner string), apply lifeWrite) {
	v.lifecycleWriteWithHooks(w, r, action, targetType, target, body, prepare, apply, nil)
}

func (v *V2Service) lifecycleWriteWithHooks(w http.ResponseWriter, r *http.Request, action, targetType, target string, body any, prepare func(owner string), apply lifeWrite, onCommitted func()) {
	id := v.lifecycleAdmin(w, r)
	if id == nil {
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, 400, "invalid_argument")
		return
	}
	if !readV2Body(w, r, body, 0) {
		return
	}
	condition := ""
	if r.Method == "PATCH" || r.Method == "DELETE" {
		condition = strings.TrimSpace(r.Header.Get("If-Match"))
		if condition == "" || len(r.Header.Values("If-Match")) != 1 || r.Header.Get("If-None-Match") != "" {
			writeV2Error(w, 428, "precondition_required")
			return
		}
	}
	// Normalize nested objects too (cover field order is immaterial).
	var normalized map[string]any
	if err := json.Unmarshal([]byte(canonicalJSON(body)), &normalized); err != nil {
		writeV2Error(w, 422, "invalid_argument")
		return
	}
	fp := v2store.Fingerprint(r.Method, r.URL.Path, canonicalJSON([]any{id.ownerID, normalized}), condition)
	if prepare != nil {
		if _, replayed, err := v.store.LookupReceipt(id.principalKey(), key, fp); err == nil && !replayed {
			prepare(id.ownerID)
		}
	}
	receipt, err := v.store.RunIdempotent(v2store.IdempotentOp{
		PrincipalKey: id.principalKey(), IdempotencyKey: key, Action: action, Fingerprint: fp, Source: "http",
	}, func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
		data, err := apply(tx, id.ownerID, v2store.NowMs())
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		if target == "" {
			target = id.ownerID
		}
		return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: targetType, TargetID: target, Evidence: canonicalJSON(data)}, nil
	})
	var failure *lifecycleError
	switch {
	case errors.As(err, &failure):
		if c := failure.confirmation; c != nil {
			writeV2JSON(w, failure.status, v2Envelope{Err: &v2Error{Code: failure.code, ActiveGrantCount: &failure.grants, SharingEnabled: &c.SharingEnabled, GenerationEnabled: &c.GenerationAgentEnabled}})
		} else {
			writeV2Error(w, failure.status, failure.code)
		}
		return
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2Error(w, 409, "key_conflict")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, 404, "not_found")
		return
	case errors.Is(err, v2store.ErrRevisionConflict):
		writeV2Error(w, 412, "revision_conflict")
		return
	case err != nil:
		writeV2Error(w, 500, "internal_error")
		return
	}
	if receipt.Replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	} else if onCommitted != nil {
		onCommitted()
	}
	var data lifeResult
	if json.Unmarshal([]byte(receipt.Evidence), &data) != nil {
		writeV2Error(w, 500, "internal_error")
		return
	}
	if rev, ok := data["revision"]; ok {
		w.Header().Set("ETag", fmt.Sprintf(`"%v"`, rev))
	}
	writeV2JSON(w, 200, v2Envelope{Data: data})
}

func (v *V2Service) matchedProfile(tx *v2store.WriteTx, owner string, r *http.Request) (*v2store.CharacterRow, error) {
	c, err := v.store.GetActiveCharacter(tx, owner, r.PathValue("character_id"))
	if err != nil {
		return nil, err
	}
	rev, ok := parseETag(r.Header.Get("If-Match"))
	if !ok || rev != c.ProfileRevision {
		return nil, v2store.ErrRevisionConflict
	}
	return c, nil
}

func (v *V2Service) handlePatchCharacter(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DisplayName json.RawMessage `json:"display_name,omitempty"`
		Cover       json.RawMessage `json:"cover,omitempty"`
	}
	v.lifecycleWrite(w, r, "character.patch", "character", r.PathValue("character_id"), &body, func(tx *v2store.WriteTx, owner string, now int64) (lifeResult, error) {
		c, err := v.matchedProfile(tx, owner, r)
		if err != nil {
			return nil, err
		}
		if body.DisplayName == nil && body.Cover == nil {
			return nil, lifeError(422, "invalid_argument")
		}
		name := c.DisplayName
		if body.DisplayName != nil {
			if json.Unmarshal(body.DisplayName, &name) != nil || isJSONNull(body.DisplayName) {
				return nil, lifeError(422, "invalid_argument")
			}
			name = strings.TrimSpace(name)
			if name == "" || utf8.RuneCountInString(name) > 64 {
				return nil, lifeError(422, "invalid_argument")
			}
		}
		photo, version := lifeString(c.CoverPhotoID), lifeString(c.CoverVersionID)
		if body.Cover != nil {
			photo, version = nil, nil
			if !isJSONNull(body.Cover) {
				var cover map[string]string
				if json.Unmarshal(body.Cover, &cover) != nil || len(cover) != 2 || cover["photo_id"] == "" || cover["version_id"] == "" || !c.AlbumID.Valid {
					return nil, lifeError(422, "invalid_cover")
				}
				a, err := v.store.GetAssetForUpdateTx(tx, owner, c.CharacterID, c.AlbumID.String, cover["version_id"])
				if err != nil {
					return nil, err
				}
				if a.PhotoID != cover["photo_id"] || a.PurgedMs.Valid || !isFormalCurrent(a) {
					return nil, lifeError(422, "invalid_cover")
				}
				photo, version = a.PhotoID, a.VersionID
			}
		}
		_, err = tx.Tx().Exec(`UPDATE characters SET display_name=?,cover_photo_id=?,cover_version_id=?,profile_revision=profile_revision+1,updated_ms=?
			WHERE owner_id=? AND character_id=?`, name, photo, version, now, owner, c.CharacterID)
		return lifeResult{"character_id": c.CharacterID, "display_name": name, "cover_photo_id": photo, "cover_version_id": version, "revision": c.ProfileRevision + 1}, err
	})
}

func (v *V2Service) handleDeleteCharacter(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm bool   `json:"confirm_disconnect_bindings"`
		Mode    string `json:"expected_mode"`
	}
	v.lifecycleWrite(w, r, "character.delete", "character", r.PathValue("character_id"), &body, func(tx *v2store.WriteTx, owner string, now int64) (lifeResult, error) {
		c, err := v.matchedProfile(tx, owner, r)
		if err != nil {
			return nil, err
		}
		cid := c.CharacterID
		var hasAssets bool
		if err := tx.Tx().QueryRow("SELECT EXISTS(SELECT 1 FROM assets WHERE owner_id=? AND character_id=? AND purged_ms IS NULL)", owner, cid).Scan(&hasAssets); err != nil {
			return nil, err
		}
		mode := "direct_deleted"
		if hasAssets {
			mode = "moved_to_recycle_bin"
		}
		if body.Mode != "" && body.Mode != "direct_deleted" && body.Mode != "moved_to_recycle_bin" {
			return nil, lifeError(422, "invalid_argument")
		}
		if body.Mode != "" && body.Mode != mode {
			return nil, lifeError(409, "delete_mode_changed")
		}
		if c.AlbumID.Valid {
			n, err := activeGrantCount(tx.Tx(), owner, c.AlbumID.String)
			if err != nil {
				return nil, err
			}
			if !body.Confirm && (n > 0 || hasAssets && (c.SharingEnabled || c.GenerationAgentEnabled)) {
				return nil, &lifecycleError{status: 409, code: "active_bindings_require_confirm", confirmation: c, grants: n}
			}
			if _, err := tx.Tx().Exec(`UPDATE bindings SET revision=revision+1,updated_ms=? WHERE owner_id=? AND binding_id IN
				(SELECT binding_id FROM grants WHERE owner_id=? AND album_id=? AND revoked_ms IS NULL)`, now, owner, owner, c.AlbumID.String); err != nil {
				return nil, err
			}
			if _, err := tx.Tx().Exec(`UPDATE grants SET revoked_ms=?,is_default=0,revision=revision+1,updated_ms=?
				WHERE owner_id=? AND album_id=? AND revoked_ms IS NULL`, now, now, owner, c.AlbumID.String); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Tx().Exec(`UPDATE generations SET state='cancelled',reason='character_deleted',revision=revision+1,updated_ms=?,
			lease_id=NULL,lease_worker=NULL,lease_expires_ms=NULL WHERE owner_id=? AND character_id=? AND state='queued'`, now, owner, cid); err != nil {
			return nil, err
		}
		batch := v2store.NewID("batch")
		if err := v.store.MarkCharacterDeletedTx(tx, owner, cid, batch, c.ProfileRevision, now); err != nil {
			return nil, err
		}
		data := lifeResult{"character_id": cid, "mode": mode, "revision": c.ProfileRevision + 1, "deleted_at": msToRFC3339(now)}
		if hasAssets {
			data["delete_batch_id"] = batch
			_, err = tx.Tx().Exec(`UPDATE assets SET availability='removed',removed_ms=?,delete_batch_id=?,updated_ms=?,revision=revision+1
				WHERE owner_id=? AND character_id=? AND availability='current' AND purged_ms IS NULL`, now, batch, now, owner, cid)
		} else {
			_, err = tx.Tx().Exec("UPDATE characters SET purged_ms=?,delete_batch_id=NULL WHERE owner_id=? AND character_id=?", now, owner, cid)
		}
		return data, err
	})
}
