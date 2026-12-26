package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

const (
	characterPackProjectionName   = "character_pack"
	albumReferencesProjectionName = "album_references"
)

type v2CharacterPackSearchBody struct {
	Projection *string `json:"projection,omitempty"`
	Purpose    *string `json:"purpose,omitempty"`
	Limit      *int    `json:"limit,omitempty"`
	Cursor     *string `json:"cursor,omitempty"`
}

type characterPackCursor struct {
	V         int    `json:"v"`
	P         string `json:"p"`
	Principal string `json:"k"`
	AlbumID   string `json:"a"`
	Purpose   string `json:"u"`
	InvRev    string `json:"i"`
	AfterVID  string `json:"after"`
}

func (v *V2Service) cursorSigningKey() []byte {
	v.projCursorKeyOnce.Do(func() {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			sum := sha256.Sum256([]byte("tokilife-proj-cursor-fallback"))
			k = sum[:]
		}
		v.projCursorKey = k
	})
	return v.projCursorKey
}

func readV2BodyBytes(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return nil, false
	}
	if int64(len(body)) > maxBytes {
		writeV2Error(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return nil, false
	}
	return body, true
}

func decodeStrictV2JSON(w http.ResponseWriter, raw []byte, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "unknown or malformed field")
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "trailing data")
		return false
	}
	return true
}

// Only the two character anchors are portable. Other generation inputs
// (for example scene cameras) remain outside the standard character pack.
func packAsset(a *v2store.AssetRow) bool {
	if a.Purpose == "reference" {
		return a.ReferenceKind.Valid && (a.ReferenceKind.String == "face" || a.ReferenceKind.String == "character_art")
	}
	return (a.Purpose == "daily" || a.Purpose == "try_on") && !isReferenceLikeAsset(a)
}

func computeInventoryRevision(assets []v2store.AssetRow) string {
	h := sha256.New()
	for i := range assets {
		a := &assets[i]
		if !packAsset(a) {
			continue
		}
		// ListAssetsByAlbum guarantees deterministic version_id ASC order.
		h.Write([]byte(a.VersionID))
		h.Write([]byte{0})
		h.Write([]byte(a.Purpose))
		h.Write([]byte{0})
		h.Write([]byte(int64ToString(a.Revision)))
		h.Write([]byte{0})
		h.Write([]byte(a.Availability))
		h.Write([]byte{0})
		h.Write([]byte(strings.ToLower(a.Sha256)))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func int64ToString(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}

func encodeCharacterPackCursor(c characterPackCursor, key []byte) string {
	payload, _ := json.Marshal(c)
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	sig := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func decodeCharacterPackCursor(raw, principal, albumID, purpose string, key []byte) (characterPackCursor, bool) {
	payloadB64, sigB64, ok := strings.Cut(raw, ".")
	if !ok || payloadB64 == "" || sigB64 == "" || strings.Contains(sigB64, ".") {
		return characterPackCursor{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return characterPackCursor{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return characterPackCursor{}, false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(sig, expectedSig) {
		return characterPackCursor{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	var c characterPackCursor
	if err := dec.Decode(&c); err != nil {
		return characterPackCursor{}, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return characterPackCursor{}, false
	}
	if c.V != 1 || c.P != characterPackProjectionName ||
		c.Principal != principal || c.AlbumID != albumID || c.Purpose != purpose ||
		c.InvRev == "" || c.AfterVID == "" {
		return characterPackCursor{}, false
	}
	return c, true
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func nullableProjectionString(ns sql.NullString) any {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	return ns.String
}

func characterPackProjectionItem(a *v2store.AssetRow) map[string]any {
	item := map[string]any{
		"photo_id":     a.PhotoID,
		"version_id":   a.VersionID,
		"revision":     a.Revision,
		"purpose":      a.Purpose,
		"sha256":       strings.ToLower(a.Sha256),
		"availability": a.Availability,
	}
	if a.Availability == "current" {
		tags := a.Tags
		if tags == nil {
			tags = []string{}
		}
		item["visual_summary"] = a.VisualSummary
		item["media_type"] = a.MediaType
		item["outfit_id"] = nullableProjectionString(a.OutfitID)
		item["scene_id"] = nil
		item["camera_id"] = nullableProjectionString(a.CameraID)
		item["scene_tag"] = nullableProjectionString(a.SceneTag)
		item["room"] = nullableProjectionString(a.Room)
		item["time_slot"] = nullableProjectionString(a.TimeSlot)
		item["view"] = nullableProjectionString(a.View)
		item["tags"] = tags
		if a.Purpose == "reference" {
			item["reference_kind"] = a.ReferenceKind.String
		}
	}
	return item
}

func (v *V2Service) handleSearchCharacterPackProjection(
	w http.ResponseWriter,
	id *v2Identity,
	album *v2store.CharacterRow,
	albumID string,
	raw []byte,
	rawKeys map[string]json.RawMessage,
) {
	if id == nil || id.kind != "admin" {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "unknown or malformed field")
		return
	}

	// Reject any disallowed search/recall parameters even if set to null or empty.
	for _, forbidden := range []string{"must", "prefer", "history", "allow_alternatives", "recall", "version_id"} {
		if _, exists := rawKeys[forbidden]; exists {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, forbidden, "cannot be combined with projection")
			return
		}
	}

	// Distinguish omitted fields from explicit null.
	for _, noNull := range []string{"projection", "purpose", "limit", "cursor"} {
		if val, exists := rawKeys[noNull]; exists && isJSONNull(val) {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, noNull, "must not be null")
			return
		}
	}

	var body v2CharacterPackSearchBody
	if !decodeStrictV2JSON(w, raw, &body) {
		return
	}
	if body.Projection == nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "projection", "must be character_pack or album_references")
		return
	}
	if *body.Projection == albumReferencesProjectionName {
		v.handleSearchAlbumReferencesProjection(w, id, album, albumID, &body)
		return
	}
	if *body.Projection != characterPackProjectionName {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "projection", "must be character_pack")
		return
	}
	if body.Purpose == nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "purpose", "purpose is required")
		return
	}
	// Exact match only (no TrimSpace).
	purpose := *body.Purpose
	if purpose != "daily" && purpose != "try_on" && purpose != "reference" {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "purpose", "must be daily, try_on or reference")
		return
	}
	limit := 10
	if body.Limit != nil {
		if *body.Limit < 1 || *body.Limit > 10 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "limit", "must be between 1 and 10")
			return
		}
		limit = *body.Limit
	}

	principal := id.principalKey()
	key := v.cursorSigningKey()
	var afterVID string
	var cursorInvRev string
	if body.Cursor != nil {
		if *body.Cursor == "" {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "cursor", "invalid or empty cursor")
			return
		}
		c, ok := decodeCharacterPackCursor(*body.Cursor, principal, albumID, purpose, key)
		if !ok {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "cursor", "invalid or cross-scope cursor")
			return
		}
		afterVID = c.AfterVID
		cursorInvRev = c.InvRev
	}

	assets, err := v.store.ListAssetsByAlbum(album.OwnerID, album.CharacterID, albumID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	invRev := computeInventoryRevision(assets)
	if cursorInvRev != "" && cursorInvRev != invRev {
		writeV2ErrorFull(w, http.StatusConflict, "album_changed", false, "cursor", "album inventory changed during pagination")
		return
	}

	filtered := make([]*v2store.AssetRow, 0, len(assets))
	for i := range assets {
		a := &assets[i]
		if a.Purpose != purpose || !packAsset(a) {
			continue
		}
		if afterVID != "" && a.VersionID <= afterVID {
			continue
		}
		filtered = append(filtered, a)
	}

	end := limit
	nextCursor := ""
	if end > len(filtered) {
		end = len(filtered)
	} else if end < len(filtered) {
		nextCursor = encodeCharacterPackCursor(characterPackCursor{
			V:         1,
			P:         characterPackProjectionName,
			Principal: principal,
			AlbumID:   albumID,
			Purpose:   purpose,
			InvRev:    invRev,
			AfterVID:  filtered[end-1].VersionID,
		}, key)
	}

	items := make([]map[string]any, 0, end)
	for i := 0; i < end; i++ {
		items = append(items, characterPackProjectionItem(filtered[i]))
	}

	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"projection":         characterPackProjectionName,
		"items":              items,
		"next_cursor":        nextCursor,
		"inventory_revision": invRev,
	}})
}

func (v *V2Service) handleSearchAlbumReferencesProjection(
	w http.ResponseWriter,
	id *v2Identity,
	album *v2store.CharacterRow,
	albumID string,
	body *v2CharacterPackSearchBody,
) {
	if body.Purpose != nil && *body.Purpose != "reference" {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "purpose", "must be reference or omitted for album_references")
		return
	}
	limit := 10
	if body.Limit != nil {
		if *body.Limit < 1 || *body.Limit > 10 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "limit", "must be between 1 and 10")
			return
		}
		limit = *body.Limit
	}
	assets, err := v.store.ListAssetsByAlbum(album.OwnerID, album.CharacterID, albumID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	scopeHash := v2store.Fingerprint("REFPROJ", albumID, id.principalKey(), "")
	offset := 0
	if body.Cursor != nil && strings.TrimSpace(*body.Cursor) != "" {
		decoded, ok := decodeCursor(strings.TrimSpace(*body.Cursor), albumID, scopeHash)
		if !ok {
			writeV2Error(w, http.StatusConflict, "stale_cursor")
			return
		}
		offset = decoded
	}
	var refs []*v2store.AssetRow
	for i := range assets {
		a := &assets[i]
		if a.Availability != "current" || !isReferenceLikeAsset(a) {
			continue
		}
		refs = append(refs, a)
	}
	if offset > len(refs) {
		offset = len(refs)
	}
	end := offset + limit
	nextCursor := ""
	if end > len(refs) {
		end = len(refs)
	} else if end < len(refs) {
		nextCursor = encodeCursor(albumID, scopeHash, end)
	}
	items := make([]map[string]any, 0, end-offset)
	for _, a := range refs[offset:end] {
		item := map[string]any{
			"photo_id":       a.PhotoID,
			"version_id":     a.VersionID,
			"revision":       a.Revision,
			"purpose":        a.Purpose,
			"availability":   a.Availability,
			"visual_summary": a.VisualSummary,
			"history":        "unshared",
			"matched":        []string{},
		}
		if a.ReferenceKind.Valid && a.ReferenceKind.String != "" {
			item["reference_kind"] = a.ReferenceKind.String
		}
		if a.SceneTag.Valid && a.SceneTag.String != "" {
			item["scene_tag"] = a.SceneTag.String
		}
		items = append(items, item)
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"projection":  albumReferencesProjectionName,
		"items":       items,
		"next_cursor": nextCursor,
	}})
}
