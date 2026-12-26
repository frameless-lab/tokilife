package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/v2store"
)

var (
	errInvalidDeliveryAsset   = errors.New("invalid delivery asset")
	errDeliveryScopeForbidden = errors.New("delivery scope forbidden")
)

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint failed")
}

func deliveryReject(code string, retryMs int64) (v2store.ExecOutcome, error) {
	ev := ""
	if retryMs > 0 {
		ev = fmt.Sprintf(`{"retry_at_ms":%d}`, retryMs)
	}
	return v2store.ExecOutcome{Decision: v2store.DecisionRejected, ResultCode: code, Evidence: ev}, nil
}

func deliveryErrorStatus(code string) int {
	switch code {
	case "sharing_paused", "context_changed", "delivery_pending", "share_limit",
		"stale_candidate", "resend_denied", "outcome_conflict", "evidence_conflict", "key_conflict":
		return http.StatusConflict
	case "media_missing":
		return http.StatusGone
	default:
		return http.StatusInternalServerError
	}
}

func retryAtFromEvidence(evidence string) string {
	if strings.TrimSpace(evidence) == "" {
		return ""
	}
	var payload struct {
		RetryAtMs int64 `json:"retry_at_ms"`
	}
	if err := json.Unmarshal([]byte(evidence), &payload); err != nil {
		return ""
	}
	if payload.RetryAtMs <= 0 {
		return ""
	}
	return msToRFC3339(payload.RetryAtMs)
}

func writeDeliveryRejection(w http.ResponseWriter, code, evidence string, replayed bool) {
	status := deliveryErrorStatus(code)
	if status >= 500 {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	if retryAt := retryAtFromEvidence(evidence); retryAt != "" {
		writeV2ErrorRetry(w, status, code, retryAt)
		return
	}
	writeV2Error(w, status, code)
}

func validOpaqueDeliveryString(raw string, maxLen int, allowSpace bool) (string, bool) {
	if strings.ContainsRune(raw, '\x00') {
		return "", false
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
		if !allowSpace && r == ' ' {
			return "", false
		}
	}
	if len(raw) > maxLen {
		return "", false
	}
	return raw, true
}

func (v *V2Service) requireDeliveryHost(w http.ResponseWriter, id *v2Identity, allowAdmin bool) bool {
	if id.kind == "host" {
		return true
	}
	if id.kind == "unbound_host" {
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return false
	}
	if id.kind == "admin" && allowAdmin {
		return true
	}
	writeV2Error(w, http.StatusForbidden, "forbidden")
	return false
}

func shareWindowView(u v2store.ShareWindowUsage, nowMs int64) map[string]any {
	view := map[string]any{
		"used":                 u.Used,
		"limit":                u.Limit,
		"window_minutes":       u.WindowMinutes,
		"active_reservations":  u.ActiveReservations,
		"effective_deliveries": u.EffectiveDeliveries,
		"next_eligible_at":     nil,
	}
	if u.Used >= u.Limit && u.NextEligibleMs > nowMs {
		view["next_eligible_at"] = msToRFC3339(u.NextEligibleMs)
	}
	return view
}

func deliveryItemView(d *v2store.DeliveryRow, nowMs int64) map[string]any {
	item := map[string]any{
		"delivery_id": d.DeliveryID,
		"status":      d.EffectiveStatus(nowMs),
		"version_id":  d.VersionID,
		"kind":        d.Kind,
		"created_at":  msToRFC3339(d.CreatedMs),
		"updated_at":  msToRFC3339(d.UpdatedMs),
	}
	if d.PhotoID.Valid {
		item["photo_id"] = d.PhotoID.String
	}
	if d.SourceDeliveryID.Valid {
		item["source_delivery_id"] = d.SourceDeliveryID.String
	}
	if d.LeaseExpiresMs.Valid {
		item["lease_expires_at"] = msToRFC3339(d.LeaseExpiresMs.Int64)
	}
	if d.EvidenceLevel.Valid && d.EvidenceLevel.String != "" {
		item["evidence_level"] = d.EvidenceLevel.String
	}
	if d.HandedOffMs.Valid {
		item["handed_off_at"] = msToRFC3339(d.HandedOffMs.Int64)
	}
	if d.ConfirmedMs.Valid {
		item["confirmed_at"] = msToRFC3339(d.ConfirmedMs.Int64)
	}
	if d.Reason.Valid && d.Reason.String != "" {
		item["reason"] = d.Reason.String
	}
	return item
}

// --- R10 · POST /v2/albums/{album_id}/deliveries --------------------------------

type v2CreateDeliveryBody struct {
	VersionID               string  `json:"version_id"`
	Kind                    string  `json:"kind"`
	SessionRef              *string `json:"session_ref,omitempty"`
	SourceDeliveryID        *string `json:"source_delivery_id,omitempty"`
	ExpectedContextRevision *int64  `json:"expected_context_revision,omitempty"`
}

type v2NormalizedDeliveryBody struct {
	VersionID               string `json:"version_id"`
	Kind                    string `json:"kind"`
	SessionRef              string `json:"session_ref,omitempty"`
	SourceDeliveryID        string `json:"source_delivery_id,omitempty"`
	ExpectedContextRevision *int64 `json:"expected_context_revision,omitempty"`
}

func normalizeCreateDeliveryBody(body *v2CreateDeliveryBody) (v2NormalizedDeliveryBody, *v2RequestError) {
	var out v2NormalizedDeliveryBody
	versionID := strings.TrimSpace(body.VersionID)
	if versionID == "" || strings.ContainsAny(versionID, " \t\r\n") || len(versionID) > 128 {
		return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "version_id", "required opaque version id")
	}
	kind := strings.TrimSpace(body.Kind)
	if kind != "daily" && kind != "try_on" && kind != "resend" {
		return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "kind", "must be daily, try_on or resend")
	}
	sessionRef := ""
	if body.SessionRef == nil {
		return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "session_ref", "required session reference")
	}
	trimmed := strings.TrimSpace(*body.SessionRef)
	val, ok := validOpaqueDeliveryString(trimmed, 256, true)
	if !ok || val == "" {
		return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "session_ref", "invalid session reference")
	}
	sessionRef = val
	sourceID := ""
	if body.SourceDeliveryID != nil {
		trimmed := strings.TrimSpace(*body.SourceDeliveryID)
		val, ok := validOpaqueDeliveryString(trimmed, 128, false)
		if !ok || val == "" || strings.ContainsAny(val, "/\\") {
			return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "source_delivery_id", "invalid delivery id")
		}
		sourceID = val
	}
	if kind == "resend" {
		if sourceID == "" {
			return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "source_delivery_id", "required for resend")
		}
	} else if sourceID != "" {
		return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "source_delivery_id", "only valid for resend")
	}
	var expected *int64
	if body.ExpectedContextRevision != nil {
		if *body.ExpectedContextRevision < 1 {
			return out, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "expected_context_revision", "must be positive")
		}
		val := *body.ExpectedContextRevision
		expected = &val
	}
	out = v2NormalizedDeliveryBody{
		VersionID: versionID, Kind: kind, SessionRef: sessionRef,
		SourceDeliveryID: sourceID, ExpectedContextRevision: expected,
	}
	return out, nil
}

func (v *V2Service) respondCreateDeliveryReplay(w http.ResponseWriter, id *v2Identity, ownerID, albumID, deliveryID string, replayed bool) {
	row, err := v.store.GetDeliveryInAlbum(ownerID, albumID, deliveryID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if row.BindingID != id.binding.BindingID || row.CharacterID == "" {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	writeV2JSON(w, http.StatusCreated, v2Envelope{Data: deliveryItemView(row, v.nowMs())})
}

func (v *V2Service) handleCreateDelivery(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if !v.requireDeliveryHost(w, id, false) {
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	albumID := r.PathValue("album_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "deliver")
	if !ok {
		return
	}
	var body v2CreateDeliveryBody
	if !readV2Body(w, r, &body, 64<<10) {
		return
	}
	norm, rerr := normalizeCreateDeliveryBody(&body)
	if rerr != nil {
		rerr.write(w)
		return
	}
	fp := v2store.Fingerprint("POST", "/v2/albums/"+albumID+"/deliveries", canonicalJSON(norm), "")
	principal := id.principalKey()

	if existing, replayed, err := v.store.LookupReceipt(principal, key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		} else {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	} else if replayed {
		if existing.Decision == v2store.DecisionApplied {
			v.respondCreateDeliveryReplay(w, id, album.OwnerID, albumID, existing.TargetID, true)
			return
		}
		writeDeliveryRejection(w, existing.ResultCode, existing.Evidence, true)
		return
	}

	bindingID := id.binding.BindingID
	// Pre-verify original file readability outside the BEGIN IMMEDIATE write
	// transaction so disk I/O and full image decoding never block SQLite writers.
	var preAsset *v2store.AssetRow
	preReadable := false
	if a, aerr := v.store.GetAssetByVersion(norm.VersionID); aerr == nil &&
		a.OwnerID == album.OwnerID && a.CharacterID == album.CharacterID {
		preAsset = a
		preReadable = v.verifyOriginalReadable(a)
	}
	originalReadableInTx := func(asset *v2store.AssetRow) bool {
		if preAsset != nil && preAsset.VersionID == asset.VersionID &&
			preAsset.Sha256 == asset.Sha256 && preAsset.StorageRef == asset.StorageRef {
			return preReadable && v.originalPresent(asset)
		}
		return v.verifyOriginalReadable(asset)
	}
	var createdID string
	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   principal,
			IdempotencyKey: key,
			Action:         "delivery.create",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			now := v.nowMs()
			row, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if !row.AlbumID.Valid || row.AlbumID.String != albumID {
				return v2store.ExecOutcome{}, v2store.ErrNotFound
			}
			live, err := v.store.BindingLiveTx(tx, bindingID, row.OwnerID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if !live {
				return v2store.ExecOutcome{}, v2store.ErrBindingRevoked
			}
			scopesJSON, err := v.store.LiveGrantScopesTx(tx, bindingID, row.OwnerID, albumID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if !grantScopesAllowDeliver(scopesJSON) {
				return v2store.ExecOutcome{}, errDeliveryScopeForbidden
			}
			if !row.SharingEnabled {
				return deliveryReject("sharing_paused", 0)
			}
			if norm.ExpectedContextRevision != nil && *norm.ExpectedContextRevision != row.AlbumRevision {
				return deliveryReject("context_changed", 0)
			}
			asset, err := v.store.GetAssetForUpdateTx(tx, row.OwnerID, row.CharacterID, albumID, norm.VersionID)
			if errors.Is(err, v2store.ErrNotFound) {
				return v2store.ExecOutcome{}, v2store.ErrNotFound
			}
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if (asset.Purpose != "daily" && asset.Purpose != "try_on") || isReferenceLikeAsset(asset) {
				return v2store.ExecOutcome{}, errInvalidDeliveryAsset
			}

			if norm.Kind == "resend" {
				src, err := v.store.GetDeliveryForUpdateTx(tx, row.OwnerID, albumID, norm.SourceDeliveryID)
				if errors.Is(err, v2store.ErrNotFound) {
					return deliveryReject("resend_denied", 0)
				}
				if err != nil {
					return v2store.ExecOutcome{}, err
				}
				if src.BindingID != bindingID || (src.Kind != "daily" && src.Kind != "try_on") ||
					(src.Status != v2store.DeliveryStatusHandedOff && src.Status != v2store.DeliveryStatusConfirmed) ||
					src.VersionID != asset.VersionID || asset.Purpose != src.Kind {
					return deliveryReject("resend_denied", 0)
				}
				if !src.SessionRef.Valid || src.SessionRef.String == "" ||
					norm.SessionRef == "" || src.SessionRef.String != norm.SessionRef {
					return deliveryReject("resend_denied", 0)
				}
				effTime, hasTime := src.EffectiveDeliveryTime()
				if !hasTime || effTime < now-v.resendWindowMs {
					return deliveryReject("resend_denied", 0)
				}
				if asset.Availability != "current" && asset.Availability != "archived" {
					return deliveryReject("resend_denied", 0)
				}
				if !originalReadableInTx(asset) {
					return deliveryReject("resend_denied", 0)
				}
				cnt, err := v.store.CountLiveResendsForSourceTx(tx, row.OwnerID, albumID, src.DeliveryID)
				if err != nil {
					return v2store.ExecOutcome{}, err
				}
				if cnt >= v.maxResends {
					return deliveryReject("resend_denied", 0)
				}
			} else {
				if asset.Purpose != norm.Kind {
					return v2store.ExecOutcome{}, errInvalidDeliveryAsset
				}
				if asset.Availability == "removed" || asset.Availability == "missing" {
					return deliveryReject("media_missing", 0)
				}
				if asset.Availability != "current" {
					return deliveryReject("stale_candidate", 0)
				}
				if !originalReadableInTx(asset) {
					return deliveryReject("media_missing", 0)
				}
				delivered, err := v.store.HasEffectiveDeliveryForVersionTx(tx, row.OwnerID, row.CharacterID, albumID, asset.VersionID, norm.SessionRef)
				if err != nil {
					return v2store.ExecOutcome{}, err
				}
				if delivered {
					// An already delivered original cannot masquerade as a new share.
					return deliveryReject("stale_candidate", 0)
				}
			}

			if err := v.store.ExpireStaleDeliveriesTx(tx, row.OwnerID, albumID, now); err != nil {
				return v2store.ExecOutcome{}, err
			}
			if occupied, err := v.store.FindOccupiedDeliveryForPhotoTx(tx, row.OwnerID, row.CharacterID, albumID, asset.PhotoID); err == nil {
				retry := now + v.leaseTTLMs
				if occupied.LeaseExpiresMs.Valid && occupied.LeaseExpiresMs.Int64 > now {
					retry = occupied.LeaseExpiresMs.Int64
				}
				return deliveryReject("delivery_pending", retry)
			} else if !errors.Is(err, v2store.ErrNotFound) {
				return v2store.ExecOutcome{}, err
			}

			if norm.Kind != "resend" {
				var limit, windowMin int
				if norm.Kind == "daily" {
					limit, windowMin = int(row.SharingDailyLimit), int(row.SharingDailyWindowMin)
				} else {
					limit, windowMin = int(row.SharingTryOnLimit), int(row.SharingTryOnWindowMin)
				}
				deliveries, err := v.store.ListDeliveriesByAlbumTx(tx, row.OwnerID, albumID)
				if err != nil {
					return v2store.ExecOutcome{}, err
				}
				usage := v2store.ComputeShareWindow(deliveries, norm.Kind, limit, windowMin, now)
				if usage.Used >= usage.Limit {
					retry := usage.NextEligibleMs
					if retry <= now {
						retry = now + int64(windowMin)*60000
					}
					return deliveryReject("share_limit", retry)
				}
			}

			deliveryID := v2store.NewID("d")
			rowD := v2store.DeliveryRow{
				DeliveryID:     deliveryID,
				OwnerID:        row.OwnerID,
				CharacterID:    row.CharacterID,
				AlbumID:        albumID,
				BindingID:      bindingID,
				VersionID:      asset.VersionID,
				PhotoID:        sql.NullString{String: asset.PhotoID, Valid: asset.PhotoID != ""},
				Kind:           norm.Kind,
				Status:         v2store.DeliveryStatusReserved,
				LeaseExpiresMs: sql.NullInt64{Int64: now + v.leaseTTLMs, Valid: true},
				Occupied:       true,
				PolicyRevision: sql.NullInt64{Int64: row.AlbumRevision, Valid: true},
				CreatedMs:      now,
				UpdatedMs:      now,
			}
			if norm.SessionRef != "" {
				rowD.SessionRef = sql.NullString{String: norm.SessionRef, Valid: true}
			}
			if norm.SourceDeliveryID != "" {
				rowD.SourceDeliveryID = sql.NullString{String: norm.SourceDeliveryID, Valid: true}
			}
			if err := v.store.InsertDeliveryTx(tx, rowD); err != nil {
				if isUniqueConstraintErr(err) {
					return deliveryReject("delivery_pending", now+v.leaseTTLMs)
				}
				return v2store.ExecOutcome{}, err
			}
			createdID = deliveryID
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "delivery",
				TargetID:   deliveryID,
				ResultCode: "reserved",
			}, nil
		},
	)
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrBindingRevoked):
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return
	case errors.Is(err, errDeliveryScopeForbidden):
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case errors.Is(err, errInvalidDeliveryAsset):
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "version_id", "asset purpose does not match delivery kind")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if receipt.Decision == v2store.DecisionRejected {
		writeDeliveryRejection(w, receipt.ResultCode, receipt.Evidence, receipt.Replayed)
		return
	}
	targetID := receipt.TargetID
	if targetID == "" {
		targetID = createdID
	}
	v.respondCreateDeliveryReplay(w, id, album.OwnerID, albumID, targetID, receipt.Replayed)
}

// --- R11 · GET /v2/albums/{album_id}/deliveries ---------------------------------

type deliveryListQuery struct {
	DeliveryID string
	RequestKey string
	State      string
	Limit      int
	Cursor     string
}

type deliveryListSeed struct {
	Principal  string `json:"p"`
	State      string `json:"s"`
	DeliveryID string `json:"d"`
	RequestKey string `json:"k"`
}

type deliveryListCursor struct {
	V          int    `json:"v"`
	AlbumID    string `json:"a"`
	Scope      string `json:"s"`
	CreatedMs  int64  `json:"c"`
	DeliveryID string `json:"d"`
}

func parseDeliveryListQuery(r *http.Request) (deliveryListQuery, *v2RequestError) {
	q := deliveryListQuery{State: "pending", Limit: 20}
	allowed := map[string]bool{"delivery_id": true, "request_key": true, "state": true, "limit": true, "cursor": true}
	values := r.URL.Query()
	for key := range values {
		if !allowed[key] {
			return q, requestErr(http.StatusUnprocessableEntity, "invalid_argument", key, "unknown query parameter")
		}
	}
	get := func(key string) (string, bool, *v2RequestError) {
		list, ok := values[key]
		if !ok {
			return "", false, nil
		}
		if len(list) != 1 {
			return "", false, requestErr(http.StatusUnprocessableEntity, "invalid_argument", key, "duplicate query parameter")
		}
		val := strings.TrimSpace(list[0])
		if val == "" {
			return "", false, requestErr(http.StatusUnprocessableEntity, "invalid_argument", key, "must not be empty")
		}
		return val, true, nil
	}
	if val, ok, rerr := get("delivery_id"); rerr != nil {
		return q, rerr
	} else if ok {
		if len(val) > 128 || strings.ContainsAny(val, " \t\r\n/\\") || strings.ContainsRune(val, '\x00') {
			return q, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "delivery_id", "invalid delivery id")
		}
		q.DeliveryID = val
	}
	if val, ok, rerr := get("request_key"); rerr != nil {
		return q, rerr
	} else if ok {
		if len(val) > 200 || strings.ContainsRune(val, '\x00') {
			return q, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "request_key", "invalid request key")
		}
		q.RequestKey = val
	}
	if q.DeliveryID != "" && q.RequestKey != "" {
		return q, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "delivery_id", "choose either delivery_id or request_key")
	}
	stateExplicit := false
	if val, ok, rerr := get("state"); rerr != nil {
		return q, rerr
	} else if ok {
		stateExplicit = true
		switch val {
		case "all", "pending", "reserved", "unknown", "handed_off", "confirmed", "released":
			q.State = val
		default:
			return q, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "state", "unknown delivery state")
		}
	}
	if !stateExplicit && (q.DeliveryID != "" || q.RequestKey != "") {
		// Direct lookup by id or original request key returns the latest visible
		// record regardless of state; list queries still default to pending.
		q.State = "all"
	}
	if val, ok, rerr := get("limit"); rerr != nil {
		return q, rerr
	} else if ok {
		n, err := strconv.Atoi(val)
		if err != nil || n < 1 || n > 100 {
			return q, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "limit", "must be between 1 and 100")
		}
		q.Limit = n
	}
	if val, ok, rerr := get("cursor"); rerr != nil {
		return q, rerr
	} else if ok {
		q.Cursor = val
	}
	return q, nil
}

func deliveryStateMatches(d *v2store.DeliveryRow, state string, nowMs int64) bool {
	if state == "all" {
		return true
	}
	eff := d.EffectiveStatus(nowMs)
	switch state {
	case "pending":
		return eff == "reserved" || eff == "unknown"
	case "reserved", "unknown":
		return eff == state
	default:
		return d.Status == state
	}
}

// encodeDeliveryCursor records the sort key (created_ms DESC, delivery_id DESC)
// of the last item returned on the page. Keyset continuation stays correct when
// rows change state or disappear from the filtered view between pages.
func encodeDeliveryCursor(albumID, scope string, createdMs int64, deliveryID string) string {
	b, _ := json.Marshal(deliveryListCursor{V: 1, AlbumID: albumID, Scope: scope, CreatedMs: createdMs, DeliveryID: deliveryID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeDeliveryCursor(raw, albumID, scope string) (int64, string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, "", false
	}
	var c deliveryListCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return 0, "", false
	}
	if c.V != 1 || c.AlbumID != albumID || c.Scope != scope || c.CreatedMs < 0 || c.DeliveryID == "" {
		return 0, "", false
	}
	return c.CreatedMs, c.DeliveryID, true
}

// deliveryAfterCursor reports whether row sorts strictly after the cursor key
// in the list order (created_ms DESC, delivery_id DESC).
func deliveryAfterCursor(row *v2store.DeliveryRow, createdMs int64, deliveryID string) bool {
	if row.CreatedMs != createdMs {
		return row.CreatedMs < createdMs
	}
	return row.DeliveryID < deliveryID
}

func (v *V2Service) handleListDeliveries(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	albumID := r.PathValue("album_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "deliver")
	if !ok {
		return
	}
	q, rerr := parseDeliveryListQuery(r)
	if rerr != nil {
		rerr.write(w)
		return
	}
	now := v.nowMs()
	filter := v2store.DeliveryListFilter{OwnerID: album.OwnerID, AlbumID: albumID}
	if id.kind == "host" {
		filter.BindingID = id.binding.BindingID
	}
	if q.DeliveryID != "" {
		filter.DeliveryID = q.DeliveryID
	}
	if q.RequestKey != "" {
		targetID, _, found, err := v.store.FindDeliveryCreateReceipt(id.principalKey(), q.RequestKey)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if !found {
			writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
				"items": []map[string]any{}, "next_cursor": "",
			}})
			return
		}
		filter.DeliveryID = targetID
	}
	rows, err := v.store.ListDeliveriesForQuery(filter)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	matched := make([]v2store.DeliveryRow, 0, len(rows))
	for i := range rows {
		if deliveryStateMatches(&rows[i], q.State, now) {
			matched = append(matched, rows[i])
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		if matched[i].CreatedMs != matched[j].CreatedMs {
			return matched[i].CreatedMs > matched[j].CreatedMs
		}
		return matched[i].DeliveryID > matched[j].DeliveryID
	})
	scopeSeed := deliveryListSeed{
		Principal: id.principalKey(), State: q.State,
		DeliveryID: q.DeliveryID, RequestKey: q.RequestKey,
	}
	scope := v2store.Fingerprint("DELIVERY_LIST", albumID, canonicalJSON(scopeSeed), "")
	start := 0
	if q.Cursor != "" {
		cursorCreated, cursorID, okCursor := decodeDeliveryCursor(q.Cursor, albumID, scope)
		if !okCursor {
			writeV2Error(w, http.StatusConflict, "stale_cursor")
			return
		}
		for start < len(matched) && !deliveryAfterCursor(&matched[start], cursorCreated, cursorID) {
			start++
		}
	}
	end := start + q.Limit
	if end > len(matched) {
		end = len(matched)
	}
	nextCursor := ""
	if end < len(matched) && end > start {
		last := matched[end-1]
		nextCursor = encodeDeliveryCursor(albumID, scope, last.CreatedMs, last.DeliveryID)
	}
	items := make([]map[string]any, 0, end-start)
	for i := start; i < end; i++ {
		items = append(items, deliveryItemView(&matched[i], now))
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"items": items, "next_cursor": nextCursor,
	}})
}

// --- R12 · GET /v2/albums/{album_id}/deliveries/{delivery_id}/media ------------

func (v *V2Service) handleDeliveryMedia(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if !v.requireDeliveryHost(w, id, false) {
		return
	}
	albumID := r.PathValue("album_id")
	deliveryID := r.PathValue("delivery_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "deliver")
	if !ok {
		return
	}
	d, err := v.store.GetDeliveryInAlbum(album.OwnerID, albumID, deliveryID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if d.BindingID != id.binding.BindingID || d.CharacterID != album.CharacterID {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if !album.SharingEnabled {
		writeV2Error(w, http.StatusConflict, "sharing_paused")
		return
	}
	now := v.nowMs()
	if d.Status == v2store.DeliveryStatusReserved && d.Occupied && d.LeaseExpiresMs.Valid && d.LeaseExpiresMs.Int64 > now {
		// valid reserved lease: allowed to fetch
	} else if d.Status == v2store.DeliveryStatusReserved || d.Status == v2store.DeliveryStatusUnknown {
		if !d.LeaseExpiresMs.Valid || d.LeaseExpiresMs.Int64 <= now || !d.Occupied {
			writeV2Error(w, http.StatusGone, "lease_expired")
		} else {
			writeV2Error(w, http.StatusGone, "delivery_not_reserved")
		}
		return
	} else {
		writeV2Error(w, http.StatusGone, "delivery_not_reserved")
		return
	}

	asset, err := v.store.GetAssetInAlbum(album.OwnerID, albumID, d.VersionID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if asset.CharacterID != album.CharacterID {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	if asset.Availability != "current" && asset.Availability != "archived" {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	path, err := v.resolveStoredAsset(asset)
	if err != nil {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != asset.Sha256 {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	info, err := media.ValidateImageBytes(data, "", false)
	if err != nil {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	if asset.MediaType == "gif" && !(info.Format == "gif" && info.Animated) {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	if asset.MediaType == "image" && info.Format == "gif" && info.Animated {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	_, contentType, okFormat := formatExtension(info.Format)
	if !okFormat {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	digest := base64.StdEncoding.EncodeToString(sum[:])
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Content-SHA256", asset.Sha256)
	w.Header().Set("Digest", "sha-256="+digest)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// --- R13 · POST /v2/albums/{album_id}/deliveries/{delivery_id}/outcomes -------

type v2DeliveryEvidence struct {
	SessionRef       string `json:"session_ref,omitempty"`
	AttachmentSHA256 string `json:"attachment_sha256,omitempty"`
	VersionID        string `json:"version_id,omitempty"`
	MessageRef       string `json:"message_ref,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type v2DeliveryOutcomeBody struct {
	Outcome    string             `json:"outcome"`
	Evidence   v2DeliveryEvidence `json:"evidence"`
	ObservedAt string             `json:"observed_at"`
}

type v2DeliveryOutcomeFingerprint struct {
	Outcome    string             `json:"outcome"`
	Evidence   v2DeliveryEvidence `json:"evidence"`
	ObservedAt string             `json:"observed_at"`
}

func normalizeDeliveryOutcomeBody(body *v2DeliveryOutcomeBody) (string, v2DeliveryEvidence, int64, string, *v2RequestError) {
	outcome := strings.TrimSpace(body.Outcome)
	switch outcome {
	case "handed_off", "confirmed", "released", "unknown":
	default:
		return "", v2DeliveryEvidence{}, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "outcome", "must be handed_off, confirmed, released or unknown")
	}
	observedRaw := strings.TrimSpace(body.ObservedAt)
	if observedRaw == "" {
		return "", v2DeliveryEvidence{}, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "observed_at", "required RFC3339 timestamp")
	}
	ts, err := time.Parse(time.RFC3339Nano, observedRaw)
	if err != nil {
		return "", v2DeliveryEvidence{}, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "observed_at", "must be RFC3339 with timezone")
	}
	observedMs := ts.UnixMilli()
	if observedMs <= 0 {
		return "", v2DeliveryEvidence{}, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "observed_at", "invalid timestamp")
	}
	ev := body.Evidence
	trimField := func(name, raw string, maxLen int, allowSpace bool) (string, *v2RequestError) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return "", nil
		}
		if val, ok := validOpaqueDeliveryString(trimmed, maxLen, allowSpace); !ok || val == "" {
			return "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "evidence."+name, "invalid value")
		}
		return trimmed, nil
	}
	var rerr *v2RequestError
	if ev.SessionRef, rerr = trimField("session_ref", ev.SessionRef, 256, true); rerr != nil {
		return "", ev, 0, "", rerr
	}
	if ev.VersionID, rerr = trimField("version_id", ev.VersionID, 128, false); rerr != nil {
		return "", ev, 0, "", rerr
	}
	if ev.MessageRef, rerr = trimField("message_ref", ev.MessageRef, 256, true); rerr != nil {
		return "", ev, 0, "", rerr
	}
	if ev.Reason, rerr = trimField("reason", ev.Reason, 256, true); rerr != nil {
		return "", ev, 0, "", rerr
	}
	if ev.AttachmentSHA256, rerr = trimField("attachment_sha256", ev.AttachmentSHA256, 64, false); rerr != nil {
		return "", ev, 0, "", rerr
	}
	if ev.AttachmentSHA256 != "" {
		ev.AttachmentSHA256 = strings.ToLower(ev.AttachmentSHA256)
		if !isSHA256Hex(ev.AttachmentSHA256) {
			return "", ev, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "evidence.attachment_sha256", "64 hex characters required")
		}
	}
	switch outcome {
	case "handed_off":
		if ev.AttachmentSHA256 == "" {
			return "", ev, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "evidence.attachment_sha256", "required for handed_off")
		}
	case "confirmed":
		if ev.AttachmentSHA256 == "" {
			return "", ev, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "evidence.attachment_sha256", "required for confirmed")
		}
		if ev.MessageRef == "" {
			return "", ev, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "evidence.message_ref", "required for confirmed")
		}
	case "released", "unknown":
		if ev.Reason == "" {
			return "", ev, 0, "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", "evidence.reason", "required for "+outcome)
		}
	}
	observedCanonical := time.UnixMilli(observedMs).UTC().Format(time.RFC3339Nano)
	return outcome, ev, observedMs, observedCanonical, nil
}

func evidenceJSONEqual(existing sql.NullString, canonical string) bool {
	return existing.Valid && existing.String == canonical
}

func (v *V2Service) handleReportDeliveryOutcome(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if !v.requireDeliveryHost(w, id, false) {
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	albumID := r.PathValue("album_id")
	deliveryID := r.PathValue("delivery_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "deliver")
	if !ok {
		return
	}
	var body v2DeliveryOutcomeBody
	if !readV2Body(w, r, &body, 64<<10) {
		return
	}
	outcome, ev, observedMs, observedCanonical, rerr := normalizeDeliveryOutcomeBody(&body)
	if rerr != nil {
		rerr.write(w)
		return
	}
	d, err := v.store.GetDeliveryInAlbum(album.OwnerID, albumID, deliveryID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if d.BindingID != id.binding.BindingID || d.CharacterID != album.CharacterID {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	fpBody := v2DeliveryOutcomeFingerprint{
		Outcome: outcome, Evidence: ev, ObservedAt: observedCanonical,
	}
	fp := v2store.Fingerprint("POST", "/v2/albums/"+albumID+"/deliveries/"+deliveryID+"/outcomes", canonicalJSON(fpBody), "")
	principal := id.principalKey()
	bindingID := id.binding.BindingID

	if existing, replayed, err := v.store.LookupReceipt(principal, key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		} else {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	} else if replayed {
		if existing.Decision == v2store.DecisionRejected {
			writeDeliveryRejection(w, existing.ResultCode, existing.Evidence, true)
			return
		}
		fresh, err := v.store.GetDeliveryInAlbum(album.OwnerID, albumID, deliveryID)
		if errors.Is(err, v2store.ErrNotFound) {
			writeV2Error(w, http.StatusNotFound, "not_found")
			return
		}
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.Header().Set("Idempotency-Replayed", "true")
		writeV2JSON(w, http.StatusOK, v2Envelope{Data: deliveryItemView(fresh, v.nowMs())})
		return
	}

	canonicalEvidence := canonicalJSON(ev)
	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   principal,
			IdempotencyKey: key,
			Action:         "delivery.outcome",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			now := v.nowMs()
			row, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if !row.AlbumID.Valid || row.AlbumID.String != albumID {
				return v2store.ExecOutcome{}, v2store.ErrNotFound
			}
			live, err := v.store.BindingLiveTx(tx, bindingID, row.OwnerID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if !live {
				return v2store.ExecOutcome{}, v2store.ErrBindingRevoked
			}
			scopesJSON, err := v.store.LiveGrantScopesTx(tx, bindingID, row.OwnerID, albumID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if !grantScopesAllowDeliver(scopesJSON) {
				return v2store.ExecOutcome{}, errDeliveryScopeForbidden
			}
			cur, err := v.store.GetDeliveryForUpdateTx(tx, row.OwnerID, albumID, deliveryID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			if cur.BindingID != bindingID || cur.CharacterID != row.CharacterID {
				return v2store.ExecOutcome{}, v2store.ErrNotFound
			}
			asset, err := v.store.GetAssetForUpdateTx(tx, row.OwnerID, row.CharacterID, albumID, cur.VersionID)
			if err != nil {
				return v2store.ExecOutcome{}, err
			}
			curSession := ""
			if cur.SessionRef.Valid {
				curSession = cur.SessionRef.String
			}
			if outcome == "handed_off" || outcome == "confirmed" {
				// Success receipts must verify the original trusted session. A
				// legacy row without session evidence cannot accept an arbitrary
				// session as proof of delivery.
				if curSession == "" || ev.SessionRef != curSession {
					return deliveryReject("evidence_conflict", 0)
				}
			} else if curSession != "" && ev.SessionRef != curSession {
				return deliveryReject("evidence_conflict", 0)
			}
			if ev.VersionID != "" && ev.VersionID != cur.VersionID {
				return deliveryReject("evidence_conflict", 0)
			}
			if ev.AttachmentSHA256 != "" && ev.AttachmentSHA256 != asset.Sha256 {
				return deliveryReject("evidence_conflict", 0)
			}
			if (outcome == "handed_off" || outcome == "confirmed") && ev.AttachmentSHA256 != asset.Sha256 {
				return deliveryReject("evidence_conflict", 0)
			}

			updated := *cur
			changed := false
			nowNull := func(ms int64) sql.NullInt64 { return sql.NullInt64{Int64: ms, Valid: true} }
			reasonNull := sql.NullString{}
			if ev.Reason != "" {
				reasonNull = sql.NullString{String: ev.Reason, Valid: true}
			}
			evNull := sql.NullString{String: canonicalEvidence, Valid: true}
			leaseLive := cur.Occupied && cur.LeaseExpiresMs.Valid && cur.LeaseExpiresMs.Int64 > now

			switch outcome {
			case "handed_off":
				switch cur.Status {
				case v2store.DeliveryStatusReserved, v2store.DeliveryStatusUnknown:
					updated.Status = v2store.DeliveryStatusHandedOff
					updated.EvidenceLevel = sql.NullString{String: "best_effort", Valid: true}
					if !cur.HandedOffMs.Valid {
						updated.HandedOffMs = nowNull(observedMs)
					}
					updated.Occupied = false
					updated.Reason = sql.NullString{}
					updated.EvidenceJSON = evNull
					updated.UpdatedMs = now
					changed = true
				case v2store.DeliveryStatusHandedOff:
					if evidenceJSONEqual(cur.EvidenceJSON, canonicalEvidence) {
						return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "delivery", TargetID: deliveryID, ResultCode: "unchanged", Evidence: canonicalEvidence}, nil
					}
					return deliveryReject("outcome_conflict", 0)
				case v2store.DeliveryStatusConfirmed:
					return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "delivery", TargetID: deliveryID, ResultCode: "ignored_lower_evidence", Evidence: canonicalEvidence}, nil
				case v2store.DeliveryStatusReleased:
					return deliveryReject("outcome_conflict", 0)
				}
			case "confirmed":
				switch cur.Status {
				case v2store.DeliveryStatusReserved, v2store.DeliveryStatusUnknown:
					updated.Status = v2store.DeliveryStatusConfirmed
					updated.EvidenceLevel = sql.NullString{String: "channel", Valid: true}
					if !cur.ConfirmedMs.Valid {
						updated.ConfirmedMs = nowNull(observedMs)
					}
					updated.Occupied = false
					updated.Reason = sql.NullString{}
					updated.EvidenceJSON = evNull
					updated.UpdatedMs = now
					changed = true
				case v2store.DeliveryStatusHandedOff:
					updated.Status = v2store.DeliveryStatusConfirmed
					updated.EvidenceLevel = sql.NullString{String: "channel", Valid: true}
					if !cur.ConfirmedMs.Valid {
						updated.ConfirmedMs = nowNull(observedMs)
					}
					updated.Occupied = false
					updated.Reason = sql.NullString{}
					updated.EvidenceJSON = evNull
					updated.UpdatedMs = now
					changed = true
				case v2store.DeliveryStatusConfirmed:
					if evidenceJSONEqual(cur.EvidenceJSON, canonicalEvidence) {
						return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "delivery", TargetID: deliveryID, ResultCode: "unchanged", Evidence: canonicalEvidence}, nil
					}
					return deliveryReject("outcome_conflict", 0)
				case v2store.DeliveryStatusReleased:
					return deliveryReject("outcome_conflict", 0)
				}
			case "released":
				switch cur.Status {
				case v2store.DeliveryStatusReserved, v2store.DeliveryStatusUnknown:
					updated.Status = v2store.DeliveryStatusReleased
					updated.Occupied = false
					updated.Reason = reasonNull
					updated.EvidenceJSON = evNull
					updated.UpdatedMs = now
					changed = true
				case v2store.DeliveryStatusHandedOff:
					// A hand-off already happened: only an explicit rejection of
					// the same attachment may release it. Timeouts or other vague
					// reasons keep the original hand-off fact and usage.
					if ev.Reason != "attachment_rejected" || ev.AttachmentSHA256 == "" ||
						ev.AttachmentSHA256 != asset.Sha256 {
						return deliveryReject("outcome_conflict", 0)
					}
					updated.Status = v2store.DeliveryStatusReleased
					updated.Occupied = false
					updated.Reason = reasonNull
					updated.EvidenceJSON = evNull
					updated.UpdatedMs = now
					changed = true
				case v2store.DeliveryStatusConfirmed:
					return deliveryReject("outcome_conflict", 0)
				case v2store.DeliveryStatusReleased:
					if evidenceJSONEqual(cur.EvidenceJSON, canonicalEvidence) {
						return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "delivery", TargetID: deliveryID, ResultCode: "unchanged", Evidence: canonicalEvidence}, nil
					}
					return deliveryReject("outcome_conflict", 0)
				}
			case "unknown":
				switch cur.Status {
				case v2store.DeliveryStatusReserved, v2store.DeliveryStatusUnknown:
					updated.Status = v2store.DeliveryStatusUnknown
					updated.Occupied = leaseLive
					updated.Reason = reasonNull
					updated.EvidenceJSON = evNull
					updated.UpdatedMs = now
					changed = true
					if updated.Status == cur.Status && updated.Occupied == cur.Occupied &&
						updated.Reason == cur.Reason && evidenceJSONEqual(cur.EvidenceJSON, canonicalEvidence) {
						return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "delivery", TargetID: deliveryID, ResultCode: "unchanged", Evidence: canonicalEvidence}, nil
					}
				case v2store.DeliveryStatusHandedOff, v2store.DeliveryStatusConfirmed:
					return v2store.ExecOutcome{Decision: v2store.DecisionApplied, TargetType: "delivery", TargetID: deliveryID, ResultCode: "ignored_lower_evidence", Evidence: canonicalEvidence}, nil
				case v2store.DeliveryStatusReleased:
					return deliveryReject("outcome_conflict", 0)
				}
			}
			if changed {
				if err := v.store.UpdateDeliveryOutcomeTx(tx, &updated); err != nil {
					return v2store.ExecOutcome{}, err
				}
			}
			return v2store.ExecOutcome{
				Decision:   v2store.DecisionApplied,
				TargetType: "delivery",
				TargetID:   deliveryID,
				ResultCode: outcome,
				Evidence:   canonicalEvidence,
			}, nil
		},
	)
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrBindingRevoked):
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return
	case errors.Is(err, errDeliveryScopeForbidden):
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if receipt.Decision == v2store.DecisionRejected {
		writeDeliveryRejection(w, receipt.ResultCode, receipt.Evidence, receipt.Replayed)
		return
	}
	fresh, err := v.store.GetDeliveryInAlbum(album.OwnerID, albumID, deliveryID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if receipt.Replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: deliveryItemView(fresh, v.nowMs())})
}
