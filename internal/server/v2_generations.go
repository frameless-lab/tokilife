package server

// V1.2 slice 4 HTTP routes:
//
//	R14 POST /v2/albums/{album_id}/generations
//	R15 GET  /v2/albums/{album_id}/generations
//	R16 POST /v2/albums/{album_id}/generations/{task_id}/decisions

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

const genActionRequest = "generation.request"

var genAllStates = map[string]bool{
	"queued": true, "dispatched": true, "remote_running": true, "downloaded": true,
	"completed": true, "failed_refundable": true, "failed_uncertain": true,
	"failed_consumed": true, "cancelled": true,
}

// --- R14 request parsing -------------------------------------------------------

type genMustBody struct {
	SceneTag string  `json:"scene_tag"`
	OutfitID *string `json:"outfit_id,omitempty"`
	View     *string `json:"view,omitempty"`
	Room     *string `json:"room,omitempty"`
	TimeSlot *string `json:"time_slot,omitempty"`
	CameraID *string `json:"camera_id,omitempty"`
}

type genRequestBody struct {
	Purpose      *string      `json:"purpose,omitempty"`
	Must         *genMustBody `json:"must,omitempty"`
	VisualIntent *string      `json:"visual_intent,omitempty"`
}

func cleanGenToken(raw string, field string, max int) (string, *v2RequestError) {
	v := strings.TrimSpace(raw)
	if v == "" || utf8.RuneCountInString(v) > max || strings.ContainsAny(v, "\\\x00\r\n\t") {
		return "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", field, "invalid value")
	}
	return v, nil
}

func optGenToken(p *string, field string, max int) (string, *v2RequestError) {
	if p == nil {
		return "", nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return "", nil
	}
	return cleanGenToken(v, field, max)
}

func validateGenerationRequest(body *genRequestBody) (genPayload, *v2RequestError) {
	var p genPayload
	purpose := "daily"
	if body.Purpose != nil {
		purpose = strings.ToLower(strings.TrimSpace(*body.Purpose))
		if purpose != "daily" && purpose != "try_on" {
			return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "purpose", "must be daily or try_on")
		}
	}
	p.Purpose = purpose
	if body.Must == nil {
		return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "must", "is required")
	}
	scene, rerr := cleanGenToken(body.Must.SceneTag, "must.scene_tag", 128)
	if rerr != nil {
		return p, rerr
	}
	var m genMust
	m.SceneTag = scene
	if m.OutfitID, rerr = optGenToken(body.Must.OutfitID, "must.outfit_id", 128); rerr != nil {
		return p, rerr
	}
	if m.View, rerr = optGenToken(body.Must.View, "must.view", 16); rerr != nil {
		return p, rerr
	}
	if m.View != "" && m.View != "mirror" && m.View != "selfie" && m.View != "pov" {
		return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "must.view", "must be mirror, selfie or pov")
	}
	if m.Room, rerr = optGenToken(body.Must.Room, "must.room", 128); rerr != nil {
		return p, rerr
	}
	if m.TimeSlot, rerr = optGenToken(body.Must.TimeSlot, "must.time_slot", 128); rerr != nil {
		return p, rerr
	}
	if m.CameraID, rerr = optGenToken(body.Must.CameraID, "must.camera_id", 128); rerr != nil {
		return p, rerr
	}
	if purpose == "try_on" && m.OutfitID == "" {
		return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "must.outfit_id", "required for try_on")
	}
	if body.VisualIntent == nil {
		return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "visual_intent", "is required")
	}
	intent := strings.TrimSpace(*body.VisualIntent)
	if intent == "" || utf8.RuneCountInString(intent) > 1000 {
		return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "visual_intent", "must be non-empty and at most 1000 characters")
	}
	for _, r := range intent {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return p, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "visual_intent", "contains control characters")
		}
	}
	p.Must = normalizeGenMust(m)
	p.VisualIntent = intent
	return p, nil
}

func generationRejectionStatus(code string) int {
	switch code {
	case "generation_disabled":
		return http.StatusForbidden
	case "sharing_paused", "reference_missing", "channel_unavailable", "estimate_unknown",
		"budget_exhausted", "already_available", "generation_uncertain":
		return http.StatusConflict
	default:
		return http.StatusConflict
	}
}

type genReceiptEvidence struct {
	AlbumID     string `json:"album_id,omitempty"`
	GapDigest   string `json:"gap_digest,omitempty"`
	RetryAt     string `json:"retry_at,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	DecisionRef string `json:"decision_ref,omitempty"`
}

// externalGenDecision maps the internal ledger decision to the public
// contract: the first accepted or joined generation request is reported as
// "accepted" (or "joined" for later duplicates). The internal operations
// ledger keeps its generic "applied" term unchanged.
func externalGenDecision(decision string) string {
	if decision == v2store.DecisionApplied {
		return "accepted"
	}
	return decision
}

func decodeGenEvidence(raw string) genReceiptEvidence {
	var e genReceiptEvidence
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &e)
	}
	return e
}

// genWriteRejection maps a stored rejected receipt code to its HTTP error.
func genWriteRejection(w http.ResponseWriter, code, evidence string) {
	ev := decodeGenEvidence(evidence)
	if ev.RetryAt != "" {
		writeV2ErrorRetry(w, generationRejectionStatus(code), code, ev.RetryAt)
		return
	}
	writeV2Error(w, generationRejectionStatus(code), code)
}

// recheckR14Admission verifies the requesting host binding, its space, target
// album and live generate grant again after the identity/body checks and before
// any key lookup or replay response.
func (v *V2Service) recheckR14Admission(id *v2Identity, album *v2store.CharacterRow, albumID string) error {
	if id == nil || id.kind != "host" || id.binding == nil || album == nil {
		return v2store.ErrForbidden
	}
	if id.binding.OwnerID != album.OwnerID {
		return v2store.ErrNotFound
	}
	cur, err := v.store.GetCharacterByAlbum(album.OwnerID, albumID)
	if errors.Is(err, v2store.ErrNotFound) {
		return v2store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if cur.OwnerID != album.OwnerID || !cur.AlbumID.Valid || cur.AlbumID.String != albumID {
		return v2store.ErrNotFound
	}
	b, err := v.store.GetBinding(id.binding.BindingID)
	if errors.Is(err, v2store.ErrNotFound) {
		return v2store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if b.OwnerID != cur.OwnerID || b.RevokedMs.Valid ||
		b.HostID != id.binding.HostID || b.SubjectDigest != id.binding.SubjectDigest {
		return v2store.ErrNotFound
	}
	grants, err := v.store.ListLiveGrants(id.binding.BindingID)
	if err != nil {
		return err
	}
	granted := false
	for _, g := range grants {
		if g.AlbumID == albumID && g.OwnerID == cur.OwnerID {
			granted = true
			if !scopesAllow(parseScopes(g.Scopes), "generate") {
				return v2store.ErrForbidden
			}
			break
		}
	}
	if !granted {
		return v2store.ErrNotFound
	}
	return nil
}

// recheckR14AdmissionTx is the transaction-order counterpart used by
// IdempotentOp.Precheck before receipt dedup lookup.
func (v *V2Service) recheckR14AdmissionTx(tx *v2store.WriteTx, id *v2Identity, album *v2store.CharacterRow, albumID string) error {
	if id == nil || id.kind != "host" || id.binding == nil || album == nil {
		return v2store.ErrForbidden
	}
	if id.binding.OwnerID != album.OwnerID {
		return v2store.ErrNotFound
	}
	cur, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID)
	if errors.Is(err, v2store.ErrNotFound) {
		return v2store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if cur.OwnerID != album.OwnerID || !cur.AlbumID.Valid || cur.AlbumID.String != albumID {
		return v2store.ErrNotFound
	}
	live, err := v.store.BindingLiveTx(tx, id.binding.BindingID, cur.OwnerID)
	if err != nil {
		return err
	}
	if !live {
		return v2store.ErrNotFound
	}
	scopes, err := v.store.LiveGrantScopesTx(tx, id.binding.BindingID, cur.OwnerID, albumID)
	if errors.Is(err, v2store.ErrNotFound) {
		return v2store.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !scopesAllow(parseScopes(scopes), "generate") {
		return v2store.ErrForbidden
	}
	return nil
}

func writeR14AdmissionFailure(w http.ResponseWriter, err error) bool {
	if errors.Is(err, v2store.ErrForbidden) {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return true
	}
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return true
	}
	return false
}

func (v *V2Service) genTaskView(row *v2store.GenerationRow, admin bool, decision string) map[string]any {
	view := map[string]any{
		"task_id":        row.TaskID,
		"state":          row.State,
		"revision":       row.Revision,
		"purpose":        "",
		"estimate_units": row.EstimateUnits,
		"quota_day":      row.QuotaDay,
		"created_at":     msToRFC3339(row.CreatedMs),
		"updated_at":     msToRFC3339(row.UpdatedMs),
	}
	if row.RequestJSON.Valid {
		var p genPayload
		if json.Unmarshal([]byte(row.RequestJSON.String), &p) == nil {
			view["purpose"] = p.Purpose
		}
	}
	if decision != "" {
		view["decision"] = decision
	}
	if row.Reason.Valid && row.Reason.String != "" {
		view["reason"] = row.Reason.String
	}
	if row.OutputVersionID.Valid && row.OutputVersionID.String != "" {
		view["version_id"] = row.OutputVersionID.String
	}
	if admin {
		if row.BlockReleasedMs.Valid {
			view["block_released_at"] = msToRFC3339(row.BlockReleasedMs.Int64)
		}
		if row.QuotaReleasedMs.Valid {
			view["quota_released_at"] = msToRFC3339(row.QuotaReleasedMs.Int64)
		}
		if row.DispatchedMs.Valid {
			view["dispatched_at"] = msToRFC3339(row.DispatchedMs.Int64)
		}
	}
	return view
}

// --- R14 · POST /v2/albums/{album_id}/generations -------------------------------

func (v *V2Service) handleRequestGeneration(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if id.kind == "unbound_host" {
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return
	}
	if id.kind != "host" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	albumID := r.PathValue("album_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "generate")
	if !ok {
		return
	}
	var body genRequestBody
	if !readV2Body(w, r, &body, 64<<10) {
		return
	}
	payload, rerr := validateGenerationRequest(&body)
	if rerr != nil {
		rerr.write(w)
		return
	}
	fp := v2store.Fingerprint("POST", "/v2/albums/"+albumID+"/generations", canonicalJSON(payload), "")
	principal := id.principalKey()
	if aerr := v.recheckR14Admission(id, album, albumID); aerr != nil {
		if !writeR14AdmissionFailure(w, aerr) {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	}
	if _, replayed, err := v.store.LookupReceipt(principal, key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
			return
		}
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	} else if replayed {
		// Replay: the stored receipt decides the response; never create or call.
		receipt, _, _ := v.store.FindOperationTarget(principal, key)
		v.respondGenerationOutcome(w, id, album, receipt, true)
		return
	}

	now := v.nowMs()
	gap := generationGapDigest(payload)
	receipt, err := v.store.RunIdempotent(v2store.IdempotentOp{
		PrincipalKey:   principal,
		IdempotencyKey: key,
		Action:         genActionRequest,
		Fingerprint:    fp,
		Source:         "http",
		Precheck: func(tx *v2store.WriteTx) error {
			return v.recheckR14AdmissionTx(tx, id, album, albumID)
		},
	}, func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
		reject := func(code, retryAt string) (v2store.ExecOutcome, error) {
			ev, _ := json.Marshal(genReceiptEvidence{RetryAt: retryAt})
			return v2store.ExecOutcome{
				Decision: v2store.DecisionRejected, TargetType: "album", TargetID: albumID,
				ResultCode: code, Evidence: string(ev),
			}, nil
		}
		alb, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID)
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		if !alb.GenerationAgentEnabled {
			return reject("generation_disabled", "")
		}
		if !alb.SharingEnabled {
			return reject("sharing_paused", "")
		}
		if !alb.GenerationProviderRef.Valid || alb.GenerationProviderRef.String == "" ||
			!alb.ConsentAcceptedMs.Valid || !alb.ConsentNoticeVersion.Valid || !alb.ConsentReferenceScope.Valid ||
			strings.TrimSpace(alb.ConsentNoticeVersion.String) == "" || strings.TrimSpace(alb.ConsentReferenceScope.String) == "" {
			return reject("generation_disabled", "")
		}
		providerRef := alb.GenerationProviderRef.String
		ch := v.channelFor(providerRef)
		if why := v.genChannelRejectReason(providerRef); why != "" {
			return reject("channel_unavailable", "")
		}
		if ch == nil {
			return reject("channel_unavailable", "")
		}
		est := ch.Estimate(r.Context(), providerRef, generationSubmitRequest{
			Purpose: payload.Purpose, Prompt: payload.VisualIntent, Model: ch.ModelFor(providerRef),
		})
		if !est.Known || est.Units <= 0 {
			return reject("estimate_unknown", "")
		}
		assets, err := v.store.ListAssetsByAlbumTx(tx, alb.OwnerID, alb.CharacterID, albumID)
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		refRows, missing := resolveApprovedReferences(assets, payload.Purpose, payload.Must, alb.ConsentReferenceScope.String)
		if missing != "" {
			return reject(missing, "")
		}
		est = ch.Estimate(r.Context(), providerRef, generationSubmitRequest{
			Purpose: payload.Purpose, Prompt: payload.VisualIntent, Model: ch.ModelFor(providerRef), RefCount: len(refRows),
		})
		if !est.Known || est.Units <= 0 {
			return reject("estimate_unknown", "")
		}
		if findSuitableCurrentPhoto(assets, payload.Purpose, payload.Must) != nil {
			return reject("already_available", "")
		}
		if existing, err := v.store.FindInflightForGapTx(tx, alb.OwnerID, alb.CharacterID, gap); err == nil && existing != nil {
			ev, _ := json.Marshal(genReceiptEvidence{AlbumID: albumID, GapDigest: gap})
			return v2store.ExecOutcome{
				Decision: v2store.DecisionJoined, TargetType: "generation", TargetID: existing.TaskID,
				ResultCode: "queued", Evidence: string(ev),
			}, nil
		} else if err != nil && !errors.Is(err, v2store.ErrNotFound) {
			return v2store.ExecOutcome{}, err
		}
		_ = now
		tz := alb.AlbumTimezone.String
		day, err := localDayFor(now, tz)
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		nextMidnight := ""
		if ms, err := nextLocalMidnight(now, tz); err == nil {
			nextMidnight = msToRFC3339(ms)
		}
		if blocked, err := v.store.FindUncertainBlockingTx(tx, alb.OwnerID, alb.CharacterID, gap, day); err == nil && blocked != nil {
			return reject("generation_uncertain", nextMidnight)
		} else if err != nil && !errors.Is(err, v2store.ErrNotFound) {
			return v2store.ExecOutcome{}, err
		}
		count, units, err := v.store.DayOccupancyTx(tx, alb.OwnerID, albumID, day, "")
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		if !checkDailyQuota(count, units, est.Units, alb.GenerationMaxDailyCount, alb.GenerationMaxDailyUnits) {
			return reject("budget_exhausted", nextMidnight)
		}
		recent, err := v.store.RecentOccupyingTasksTx(tx, alb.OwnerID, albumID, "", 10)
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		if okLim, retryAt := checkRollingAndInterval(recent, now, alb.GenerationMinIntervalMin*60*1000); !okLim {
			return reject("budget_exhausted", msToRFC3339(retryAt))
		}
		// Create the queued task with its accepted authorization snapshot and
		// exact approved reference version set.
		versionIDs := make([]string, 0, len(refRows))
		digests := make(map[string]string, len(refRows))
		for _, ref := range refRows {
			versionIDs = append(versionIDs, ref.VersionID)
			digests[ref.VersionID] = ref.Sha256
		}
		snapshot := genConsentSnapshot{
			BindingID:   id.binding.BindingID,
			ProviderRef: providerRef, Model: ch.ModelFor(providerRef),
			NoticeVersion: alb.ConsentNoticeVersion.String, ReferenceScope: alb.ConsentReferenceScope.String,
			ConsentAcceptedMs: alb.ConsentAcceptedMs.Int64, AlbumRevision: alb.AlbumRevision,
			EstimateUnits: est.Units, Purpose: payload.Purpose,
			ReferenceVersions: versionIDs, ReferenceDigests: digests,
		}
		snapBytes, _ := json.Marshal(snapshot)
		reqBytes, _ := json.Marshal(payload)
		refBytes, _ := json.Marshal(versionIDs)
		taskID := v2store.NewID("g")
		row := v2store.GenerationRow{
			TaskID: taskID, OwnerID: alb.OwnerID, CharacterID: alb.CharacterID, AlbumID: albumID,
			GapDigest: gap, TriggerKind: "agent", State: "queued",
			ConsentSnapshotJSON: sql.NullString{String: string(snapBytes), Valid: true},
			ProviderRef:         sql.NullString{String: providerRef, Valid: true},
			Model:               sql.NullString{String: ch.ModelFor(providerRef), Valid: true},
			EstimateUnits:       est.Units, QuotaDay: day, QuotaTimezone: tz,
			RequestJSON:           sql.NullString{String: string(reqBytes), Valid: true},
			ReferenceVersionsJSON: sql.NullString{String: string(refBytes), Valid: true},
			CreatedMs:             now, UpdatedMs: now,
		}
		if err := v.store.InsertGenerationTx(tx, row); err != nil {
			return v2store.ExecOutcome{}, err
		}
		ev, _ := json.Marshal(genReceiptEvidence{AlbumID: albumID, GapDigest: gap})
		return v2store.ExecOutcome{
			Decision: v2store.DecisionApplied, TargetType: "generation", TargetID: taskID,
			ResultCode: "queued", Evidence: string(ev),
		}, nil
	})
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrForbidden):
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	v.respondGenerationOutcome(w, id, album, receipt, receipt.Replayed)
}

func (v *V2Service) respondGenerationOutcome(w http.ResponseWriter, id *v2Identity, album *v2store.CharacterRow, receipt v2store.Receipt, replayed bool) {
	if receipt.Decision == v2store.DecisionRejected {
		if replayed {
			w.Header().Set("Idempotency-Replayed", "true")
		}
		genWriteRejection(w, receipt.ResultCode, receipt.Evidence)
		return
	}
	row, err := v.store.GetGenerationInAlbum(album.OwnerID, album.AlbumID.String, receipt.TargetID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	} else {
		v.wakeGeneration()
	}
	view := v.genTaskView(row, false, externalGenDecision(receipt.Decision))
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, row.Revision))
	writeV2JSON(w, http.StatusAccepted, v2Envelope{Data: view})
}

// --- R15 · GET /v2/albums/{album_id}/generations --------------------------------

type generationListCursor struct {
	V         int    `json:"v"`
	AlbumID   string `json:"a"`
	Scope     string `json:"s"`
	CreatedMs int64  `json:"c"`
	TaskID    string `json:"d"`
}

func encodeGenerationCursor(albumID, scope string, createdMs int64, taskID string) string {
	b, _ := json.Marshal(generationListCursor{V: 1, AlbumID: albumID, Scope: scope, CreatedMs: createdMs, TaskID: taskID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeGenerationCursor(raw, albumID, scope string) (int64, string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, "", false
	}
	var c generationListCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return 0, "", false
	}
	if c.V != 1 || c.AlbumID != albumID || c.Scope != scope || c.CreatedMs < 0 || c.TaskID == "" {
		return 0, "", false
	}
	return c.CreatedMs, c.TaskID, true
}

func (v *V2Service) handleGetGenerations(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	albumID := r.PathValue("album_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "read")
	if !ok {
		return
	}
	allowed := map[string]bool{"task_id": true, "request_key": true, "state": true, "limit": true, "cursor": true}
	values := r.URL.Query()
	for key := range values {
		if !allowed[key] {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, key, "unknown query parameter")
			return
		}
	}
	get := func(key string) (string, bool, *v2RequestError) {
		list, exists := values[key]
		if !exists {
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
	var taskID, requestKey, state, cursor string
	limit := 20
	stateExplicit := false
	if val, exists, rerr := get("task_id"); rerr != nil {
		rerr.write(w)
		return
	} else if exists {
		if len(val) > 128 || strings.ContainsAny(val, " \t\r\n/\\") {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "task_id", "invalid task id")
			return
		}
		taskID = val
	}
	if val, exists, rerr := get("request_key"); rerr != nil {
		rerr.write(w)
		return
	} else if exists {
		if len(val) > 200 || strings.ContainsRune(val, '\x00') {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "request_key", "invalid request key")
			return
		}
		requestKey = val
	}
	if taskID != "" && requestKey != "" {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "task_id", "choose either task_id or request_key")
		return
	}
	if val, exists, rerr := get("state"); rerr != nil {
		rerr.write(w)
		return
	} else if exists {
		stateExplicit = true
		if val != "all" && !genAllStates[val] {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "state", "unknown generation state")
			return
		}
		state = val
	}
	if val, exists, rerr := get("limit"); rerr != nil {
		rerr.write(w)
		return
	} else if exists {
		n, err := strconv.Atoi(val)
		if err != nil || n < 1 || n > 100 {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "limit", "must be between 1 and 100")
			return
		}
		limit = n
	}
	if val, exists, rerr := get("cursor"); rerr != nil {
		rerr.write(w)
		return
	} else if exists {
		cursor = val
	}
	admin := id.kind == "admin"
	items := make([]map[string]any, 0)
	// Direct lookup by request_key: resolve through the caller's own receipt
	// ledger only. Other operations' keys never leak their targets here.
	if requestKey != "" {
		receipt, found, err := v.store.FindOperationTarget(id.principalKey(), requestKey)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if !found || receipt.Action != genActionRequest || receipt.TargetType != "generation" {
			writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{"items": items, "next_cursor": ""}})
			return
		}
		ev := decodeGenEvidence(receipt.Evidence)
		// A request key belongs to one original album. The caller's own receipt
		// must name that album (or, for older receipts without an album marker,
		// the target task must actually exist in this album). A task from
		// another album never reveals its task id, decision or existence.
		sameAlbum := false
		if ev.AlbumID != "" {
			sameAlbum = ev.AlbumID == albumID
		} else {
			if existing, lerr := v.store.GetGenerationInAlbum(album.OwnerID, albumID, receipt.TargetID); lerr == nil && existing != nil {
				sameAlbum = true
			} else if lerr != nil && !errors.Is(lerr, v2store.ErrNotFound) {
				writeV2Error(w, http.StatusInternalServerError, "internal_error")
				return
			}
		}
		if !sameAlbum {
			writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{"items": items, "next_cursor": ""}})
			return
		}
		row, gerr := v.store.GetGenerationInAlbum(album.OwnerID, albumID, receipt.TargetID)
		decision := externalGenDecision(receipt.Decision)
		if errors.Is(gerr, v2store.ErrNotFound) {
			items = append(items, map[string]any{
				"task_id": receipt.TargetID, "decision": decision,
				"state": "unavailable", "reason": "state_unavailable",
				"revision": 0,
			})
		} else if gerr != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		} else {
			if stateExplicit && state != "all" && row.State != state {
				writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{"items": items, "next_cursor": ""}})
				return
			}
			items = append(items, v.genTaskView(row, admin, decision))
			w.Header().Set("ETag", fmt.Sprintf(`"%d"`, row.Revision))
		}
		writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{"items": items, "next_cursor": ""}})
		return
	}
	if taskID != "" {
		row, gerr := v.store.GetGenerationInAlbum(album.OwnerID, albumID, taskID)
		if errors.Is(gerr, v2store.ErrNotFound) {
			writeV2Error(w, http.StatusNotFound, "not_found")
			return
		}
		if gerr != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if !stateExplicit || state == "all" || row.State == state {
			items = append(items, v.genTaskView(row, admin, ""))
			w.Header().Set("ETag", fmt.Sprintf(`"%d"`, row.Revision))
		}
		writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{"items": items, "next_cursor": ""}})
		return
	}
	if state == "" {
		state = "all"
	}
	rows, err := v.store.ListGenerationsForQuery(album.OwnerID, albumID, state, 0)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	scopeSeed := map[string]any{"principal": id.principalKey(), "state": state}
	scope := v2store.Fingerprint("GENERATION_LIST", albumID, canonicalJSON(scopeSeed), "")
	start := 0
	if cursor != "" {
		c, cid, okCursor := decodeGenerationCursor(cursor, albumID, scope)
		if !okCursor {
			writeV2Error(w, http.StatusConflict, "stale_cursor")
			return
		}
		for start < len(rows) && !genAfterCursor(&rows[start], c, cid) {
			start++
		}
	}
	end := start + limit
	next := ""
	if end < len(rows) {
		next = encodeGenerationCursor(albumID, scope, rows[end-1].CreatedMs, rows[end-1].TaskID)
	} else {
		end = len(rows)
	}
	for i := start; i < end; i++ {
		items = append(items, v.genTaskView(&rows[i], admin, ""))
	}
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{"items": items, "next_cursor": next}})
}

func genAfterCursor(row *v2store.GenerationRow, createdMs int64, taskID string) bool {
	if row.CreatedMs != createdMs {
		return row.CreatedMs < createdMs
	}
	return row.TaskID < taskID
}

// --- R16 · POST /v2/albums/{album_id}/generations/{task_id}/decisions -----------

type genDecisionBody struct {
	Resolution *string `json:"resolution"`
	Evidence   *string `json:"evidence,omitempty"`
}

func (v *V2Service) handleGenerationDecision(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if id.kind == "unbound_host" {
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return
	}
	if id.kind != "admin" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	albumID := r.PathValue("album_id")
	taskID := r.PathValue("task_id")
	album, err := v.findManagerAlbum(id, albumID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	expectedRev, okRev := parseETag(ifMatch)
	if !okRev {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	var body genDecisionBody
	if !readV2Body(w, r, &body, 16<<10) {
		return
	}
	if body.Resolution == nil {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "resolution", "is required")
		return
	}
	resolution := strings.TrimSpace(*body.Resolution)
	switch resolution {
	case "cancel", "release_gap", "verified_unused", "close_consumed":
	default:
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "resolution", "unknown resolution")
		return
	}
	evidence := ""
	if body.Evidence != nil {
		evidence = strings.TrimSpace(*body.Evidence)
		if utf8.RuneCountInString(evidence) > 512 || strings.ContainsRune(evidence, '\x00') {
			writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "evidence", "invalid evidence reference")
			return
		}
	}
	if resolution == "verified_unused" && evidence == "" {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "evidence", "required for verified_unused")
		return
	}
	normalized := map[string]string{"resolution": resolution, "evidence": evidence}
	fp := v2store.Fingerprint("POST", "/v2/albums/"+albumID+"/generations/"+taskID+"/decisions",
		canonicalJSON(normalized), ifMatch)
	principal := id.principalKey()
	if existing, replayed, err := v.store.LookupReceipt(principal, key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
			return
		}
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	} else if replayed {
		v.respondGenerationDecision(w, album.OwnerID, albumID, taskID, existing, true)
		return
	}
	now := v.nowMs()
	receipt, err := v.store.RunIdempotent(v2store.IdempotentOp{
		PrincipalKey:   principal,
		IdempotencyKey: key,
		Action:         "generation.decision." + resolution,
		Fingerprint:    fp,
		Source:         "http",
	}, func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
		if _, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID); err != nil {
			return v2store.ExecOutcome{}, err
		}
		row, err := v.store.GetGenerationForUpdateTx(tx, taskID)
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		if row.OwnerID != album.OwnerID || row.AlbumID != albumID {
			return v2store.ExecOutcome{}, v2store.ErrNotFound
		}
		if row.Revision != expectedRev {
			return v2store.ExecOutcome{}, v2store.ErrRevisionConflict
		}
		reason := evidence
		var okUpd bool
		switch resolution {
		case "cancel":
			if row.State != "queued" {
				return v2store.ExecOutcome{}, v2store.ErrGenerationConflict
			}
			if reason == "" {
				reason = "cancelled_by_admin"
			}
			okUpd, err = v.store.CancelQueuedTx(tx, taskID, reason, expectedRev, true, now)
		case "release_gap":
			if row.State != "failed_uncertain" || row.BlockReleasedMs.Valid {
				return v2store.ExecOutcome{}, v2store.ErrGenerationConflict
			}
			if reason == "" {
				reason = "gap_released_by_admin"
			}
			okUpd, err = v.store.ReleaseGapTx(tx, taskID, row.OwnerID, row.AlbumID, expectedRev, now)
		case "verified_unused":
			if row.State != "failed_uncertain" || row.QuotaReleasedMs.Valid {
				return v2store.ExecOutcome{}, v2store.ErrGenerationConflict
			}
			okUpd, err = v.store.VerifiedUnusedTx(tx, taskID, row.OwnerID, row.AlbumID, "verified_unused:"+reason, expectedRev, now)
		case "close_consumed":
			if row.State != "failed_uncertain" {
				return v2store.ExecOutcome{}, v2store.ErrGenerationConflict
			}
			if reason == "" {
				reason = "closed_consumed_by_admin"
			}
			okUpd, err = v.store.CloseConsumedTx(tx, taskID, row.OwnerID, row.AlbumID, reason, expectedRev, now)
		}
		if err != nil {
			return v2store.ExecOutcome{}, err
		}
		if !okUpd {
			return v2store.ExecOutcome{}, v2store.ErrGenerationConflict
		}
		decisionRef := fmt.Sprintf("gd:%s:%d", taskID, expectedRev+1)
		ev, _ := json.Marshal(genReceiptEvidence{Resolution: resolution, DecisionRef: decisionRef})
		return v2store.ExecOutcome{
			Decision: v2store.DecisionApplied, TargetType: "generation", TargetID: taskID,
			ResultCode: resolution, Evidence: string(ev),
		}, nil
	})
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrRevisionConflict):
		writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
		return
	case errors.Is(err, v2store.ErrGenerationConflict):
		writeV2Error(w, http.StatusConflict, "state_conflict")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !receipt.Replayed {
		switch resolution {
		case "cancel", "verified_unused", "close_consumed":
			v.cleanupGenerationStaging(taskID)
		}
	}
	v.respondGenerationDecision(w, album.OwnerID, albumID, taskID, receipt, false)
}

func (v *V2Service) respondGenerationDecision(w http.ResponseWriter, ownerID, albumID, taskID string, receipt v2store.Receipt, replayed bool) {
	row, err := v.store.GetGenerationInAlbum(ownerID, albumID, taskID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	ev := decodeGenEvidence(receipt.Evidence)
	view := v.genTaskView(row, true, "")
	view["resolution"] = ev.Resolution
	if view["resolution"] == "" {
		view["resolution"] = receipt.ResultCode
	}
	view["decision_ref"] = ev.DecisionRef
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%d"`, row.Revision))
	writeV2JSON(w, http.StatusOK, v2Envelope{Data: view})
}
