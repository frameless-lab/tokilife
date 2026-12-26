package manage

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxPackImportDisplayNameBytes = 200
	maxPackImportKeyBytes         = 200
	defaultPackImportTimezone     = "Asia/Shanghai"
)

var packResumeTokenRe = regexp.MustCompile(`^[0-9a-f]{32,64}$`)

type packImportRequest struct {
	PreviewID      string  `json:"preview_id"`
	Mode           string  `json:"mode"`
	IdempotencyKey *string `json:"idempotency_key,omitempty"`
	DisplayName    *string `json:"display_name,omitempty"`
	AlbumID        *string `json:"album_id,omitempty"`
	ResumeToken    *string `json:"resume_token,omitempty"`
}

type packImportItemResult struct {
	File       string `json:"file"`
	Purpose    string `json:"purpose"`
	Status     string `json:"status"` // added | skipped | conflict | failed | pending
	ReasonCode string `json:"reason_code,omitempty"`
}

type packImportResponse struct {
	Warnings            []string               `json:"warnings,omitempty"`
	OK                  bool                   `json:"ok"`
	Status              string                 `json:"status"` // completed | partial
	Mode                string                 `json:"mode"`
	CharacterID         string                 `json:"character_id"`
	AlbumID             string                 `json:"album_id"`
	DisplayName         string                 `json:"display_name,omitempty"`
	Added               int                    `json:"added"`
	Skipped             int                    `json:"skipped"`
	Failed              int                    `json:"failed"`
	Conflict            int                    `json:"conflict"`
	ResumeToken         string                 `json:"resume_token"`
	AppendBlockedReason string                 `json:"append_blocked_reason,omitempty"`
	Items               []packImportItemResult `json:"items"`
}

type inventorySnapshotEntry struct {
	PhotoID       string
	VersionID     string
	Revision      int64
	Purpose       string
	ReferenceKind string
	Sha256        string
	Availability  string
}

func inventoryEntryKey(photoID, versionID string) string {
	return photoID + "\x00" + versionID
}

func snapshotFromProjectionItems(items []r09ProjectionItem) map[string]inventorySnapshotEntry {
	out := make(map[string]inventorySnapshotEntry, len(items))
	for _, it := range items {
		key := inventoryEntryKey(it.PhotoID, it.VersionID)
		out[key] = inventorySnapshotEntry{
			PhotoID:       it.PhotoID,
			VersionID:     it.VersionID,
			Revision:      it.Revision,
			Purpose:       it.Purpose,
			ReferenceKind: it.ReferenceKind,
			Sha256:        strings.ToLower(strings.TrimSpace(it.Sha256)),
			Availability:  it.Availability,
		}
	}
	return out
}

func cloneInventoryMap(src map[string]inventorySnapshotEntry) map[string]inventorySnapshotEntry {
	if src == nil {
		return nil
	}
	dst := make(map[string]inventorySnapshotEntry, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// reconcileInventoryDelta requires exactly the baseline plus every confirmed R07 write.
func reconcileInventoryDelta(
	items []r09ProjectionItem,
	base, ownWrites map[string]inventorySnapshotEntry,
) (nextBase map[string]inventorySnapshotEntry, changed bool) {
	cur := snapshotFromProjectionItems(items)
	if len(cur) != len(base)+len(ownWrites) {
		return nil, true
	}

	// 1. Every baseline entry must still exist unchanged.
	for k, baseEntry := range base {
		curEntry, ok := cur[k]
		if !ok || curEntry != baseEntry {
			return nil, true
		}
	}

	// Check expected identities even if an external addition masks a missing write.
	for k, ownEntry := range ownWrites {
		curEntry, ok := cur[k]
		_, inBase := base[k]
		if !ok || inBase || ownEntry.Purpose != curEntry.Purpose || ownEntry.ReferenceKind != curEntry.ReferenceKind || ownEntry.Sha256 != curEntry.Sha256 || curEntry.Availability != "current" {
			return nil, true
		}
	}

	return cur, false
}

type packImportRecord struct {
	InitialRevision              int64
	CoverPhotoID, CoverVersionID string
	OpKey                        string
	OwnerKey                     string
	SpaceID                      string
	IdempotencyKey               string
	RequestDigest                string
	PreviewID                    string
	PackSHA256                   string
	Mode                         string
	DisplayName                  string
	TargetAlbumID                string
	TargetCharID                 string
	CharacterID                  string
	AlbumID                      string
	LastKnownInvRev              string
	BaseInventory                map[string]inventorySnapshotEntry
	OwnWrites                    map[string]inventorySnapshotEntry
	PendingVerify                bool
	OutfitMap                    map[string]string
	ItemStates                   map[string]packImportItemResult
	ResumeToken                  string
	InFlight                     bool
	Completed                    bool
	Partial                      bool
	LastResponse                 packImportResponse
	UpdatedAt                    time.Time
}

type packImportStore struct {
	mu      sync.Mutex
	now     func() time.Time
	byOpKey map[string]*packImportRecord
	byToken map[string]string // resume_token -> opKey
}

func newPackImportStore(now func() time.Time) *packImportStore {
	if now == nil {
		now = time.Now
	}
	return &packImportStore{
		now:     now,
		byOpKey: make(map[string]*packImportRecord),
		byToken: make(map[string]string),
	}
}

func clonePackImportRecord(rec *packImportRecord) *packImportRecord {
	cp := *rec
	if rec.BaseInventory != nil {
		cp.BaseInventory = cloneInventoryMap(rec.BaseInventory)
	}
	if rec.OwnWrites != nil {
		cp.OwnWrites = cloneInventoryMap(rec.OwnWrites)
	}
	if rec.OutfitMap != nil {
		cp.OutfitMap = make(map[string]string, len(rec.OutfitMap))
		for k, v := range rec.OutfitMap {
			cp.OutfitMap[k] = v
		}
	}
	if rec.ItemStates != nil {
		cp.ItemStates = make(map[string]packImportItemResult, len(rec.ItemStates))
		for k, v := range rec.ItemStates {
			cp.ItemStates[k] = v
		}
	}
	if rec.LastResponse.Items != nil {
		items := make([]packImportItemResult, len(rec.LastResponse.Items))
		copy(items, rec.LastResponse.Items)
		cp.LastResponse.Items = items
	}
	return &cp
}

func (st *packImportStore) opKey(ownerKey, spaceID, idemKey string) string {
	return ownerKey + "\x00" + spaceID + "\x00" + idemKey
}

func newPackResumeToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (st *packImportStore) beginOrReplay(
	ownerKey, spaceID, idemKey, reqDigest, previewID, mode, displayName, targetAlbumID, resumeToken string,
) (rec *packImportRecord, replay bool, conflictCode string, conflictReason string) {
	st.mu.Lock()
	defer st.mu.Unlock()

	key := st.opKey(ownerKey, spaceID, idemKey)

	// If resume_token is explicitly provided, verify strict binding to owner/space/operation
	// AND the full normalized RequestDigest (including display_name, preview_id, mode, album_id).
	if resumeToken != "" {
		tokenOpKey, ok := st.byToken[resumeToken]
		if !ok {
			return nil, false, "invalid_argument", "invalid or expired resume_token"
		}
		tokRec, exists := st.byOpKey[tokenOpKey]
		if !exists || tokRec.OwnerKey != ownerKey || tokRec.SpaceID != spaceID {
			return nil, false, "invalid_argument", "invalid or expired resume_token"
		}
		if tokenOpKey != key {
			return nil, false, "idempotency_conflict", "resume_token does not match idempotency_key"
		}
		if tokRec.RequestDigest != reqDigest || tokRec.PreviewID != previewID || tokRec.Mode != mode || tokRec.TargetAlbumID != targetAlbumID {
			return nil, false, "idempotency_conflict", "resume request does not match original operation"
		}
		if tokRec.Completed {
			return clonePackImportRecord(tokRec), true, "", ""
		}
		if tokRec.InFlight {
			return nil, false, "idempotency_conflict", "import operation is already in progress"
		}
		tokRec.InFlight = true
		tokRec.UpdatedAt = st.now()
		return clonePackImportRecord(tokRec), false, "", ""
	}

	if existing, exists := st.byOpKey[key]; exists {
		if existing.RequestDigest != reqDigest {
			return nil, false, "idempotency_conflict", "idempotency key was already used with different parameters"
		}
		if existing.InFlight {
			return nil, false, "idempotency_conflict", "import operation is already in progress"
		}
		if existing.Completed {
			return clonePackImportRecord(existing), true, "", ""
		}
		// Partial state: allow resume with the same idempotency key and matching request parameters.
		existing.InFlight = true
		existing.UpdatedAt = st.now()
		return clonePackImportRecord(existing), false, "", ""
	}

	fresh := &packImportRecord{
		OpKey:          key,
		OwnerKey:       ownerKey,
		SpaceID:        spaceID,
		IdempotencyKey: idemKey,
		RequestDigest:  reqDigest,
		PreviewID:      previewID,
		Mode:           mode,
		DisplayName:    displayName,
		TargetAlbumID:  targetAlbumID,
		OwnWrites:      make(map[string]inventorySnapshotEntry),
		OutfitMap:      make(map[string]string),
		ItemStates:     make(map[string]packImportItemResult),
		InFlight:       true,
		UpdatedAt:      st.now(),
	}
	st.byOpKey[key] = fresh
	return clonePackImportRecord(fresh), false, "", ""
}

func (st *packImportStore) abortNew(opKey string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.byOpKey[opKey]
	if !ok {
		return
	}
	// If no side effect has been recorded at all (no character/album created and
	// no item finished), remove the reservation so a later corrected/retried
	// attempt can run cleanly (e.g. after 409 append_blocked or 409 album_changed).
	if !rec.Partial && !rec.Completed && rec.CharacterID == "" && rec.AlbumID == "" && len(rec.ItemStates) == 0 {
		delete(st.byOpKey, opKey)
		return
	}
	rec.InFlight = false
	rec.UpdatedAt = st.now()
}

func (st *packImportStore) updateProgress(snap *packImportRecord) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.byOpKey[snap.OpKey]
	if !ok {
		return
	}
	rec.PackSHA256 = snap.PackSHA256
	rec.TargetCharID = snap.TargetCharID
	rec.CharacterID = snap.CharacterID
	rec.InitialRevision, rec.CoverPhotoID, rec.CoverVersionID = snap.InitialRevision, snap.CoverPhotoID, snap.CoverVersionID
	rec.AlbumID = snap.AlbumID
	rec.DisplayName = snap.DisplayName
	rec.LastKnownInvRev = snap.LastKnownInvRev
	rec.BaseInventory = cloneInventoryMap(snap.BaseInventory)
	rec.OwnWrites = cloneInventoryMap(snap.OwnWrites)
	rec.PendingVerify = snap.PendingVerify
	if snap.OutfitMap != nil {
		rec.OutfitMap = make(map[string]string, len(snap.OutfitMap))
		for k, v := range snap.OutfitMap {
			rec.OutfitMap[k] = v
		}
	}
	if snap.ItemStates != nil {
		rec.ItemStates = make(map[string]packImportItemResult, len(snap.ItemStates))
		for k, v := range snap.ItemStates {
			rec.ItemStates[k] = v
		}
	}
	rec.UpdatedAt = st.now()
}

func (st *packImportStore) finish(snap *packImportRecord, resp packImportResponse) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.byOpKey[snap.OpKey]
	if !ok {
		return
	}
	rec.PackSHA256 = snap.PackSHA256
	rec.TargetCharID = snap.TargetCharID
	rec.CharacterID = snap.CharacterID
	rec.InitialRevision, rec.CoverPhotoID, rec.CoverVersionID = snap.InitialRevision, snap.CoverPhotoID, snap.CoverVersionID
	rec.AlbumID = snap.AlbumID
	rec.DisplayName = snap.DisplayName
	rec.LastKnownInvRev = snap.LastKnownInvRev
	rec.BaseInventory = cloneInventoryMap(snap.BaseInventory)
	rec.OwnWrites = cloneInventoryMap(snap.OwnWrites)
	rec.PendingVerify = snap.PendingVerify
	rec.InFlight = false
	rec.UpdatedAt = st.now()
	if snap.OutfitMap != nil {
		rec.OutfitMap = make(map[string]string, len(snap.OutfitMap))
		for k, v := range snap.OutfitMap {
			rec.OutfitMap[k] = v
		}
	}
	if snap.ItemStates != nil {
		rec.ItemStates = make(map[string]packImportItemResult, len(snap.ItemStates))
		for k, v := range snap.ItemStates {
			rec.ItemStates[k] = v
		}
	}
	if resp.Status == "completed" {
		// Retain resume_token -> opKey binding after completion so a retried
		// resume request after a lost response replays the completed result
		// idempotently without re-calling Core (D-B02).
		if rec.ResumeToken != "" {
			st.byToken[rec.ResumeToken] = rec.OpKey
		}
		rec.Completed = true
		rec.Partial = false
		resp.ResumeToken = ""
	} else {
		if rec.ResumeToken == "" {
			if tok, err := newPackResumeToken(); err == nil {
				rec.ResumeToken = tok
			}
		}
		if rec.ResumeToken != "" {
			st.byToken[rec.ResumeToken] = rec.OpKey
			resp.ResumeToken = rec.ResumeToken
		}
		rec.Completed = false
		rec.Partial = true
	}
	rec.LastResponse = resp
	if resp.Items != nil {
		items := make([]packImportItemResult, len(resp.Items))
		copy(items, resp.Items)
		rec.LastResponse.Items = items
	}
}

func normalizeImportIdempotencyKey(r *http.Request, bodyKey *string) (string, bool, string) {
	headerKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	hasHeader := headerKey != ""
	var valFromBody string
	hasBody := false
	if bodyKey != nil {
		valFromBody = strings.TrimSpace(*bodyKey)
		if valFromBody != "" {
			hasBody = true
		} else {
			// Explicitly passed empty idempotency_key in JSON body.
			return "", false, "idempotency_key cannot be empty"
		}
	}
	if hasHeader && hasBody && headerKey != valFromBody {
		return "", false, "Idempotency-Key header and body idempotency_key must match"
	}
	key := headerKey
	if key == "" {
		key = valFromBody
	}
	if key == "" {
		return "", false, "idempotency_key is required"
	}
	if len(key) > maxPackImportKeyBytes {
		return "", false, "idempotency_key exceeds maximum length"
	}
	for _, ru := range key {
		if unicode.IsControl(ru) {
			return "", false, "idempotency_key contains invalid characters"
		}
	}
	return key, true, ""
}

func computePackImportRequestDigest(previewID, mode, albumID, displayName string) string {
	payload := struct {
		PreviewID   string `json:"preview_id"`
		Mode        string `json:"mode"`
		AlbumID     string `json:"album_id"`
		DisplayName string `json:"display_name"`
	}{
		PreviewID:   previewID,
		Mode:        mode,
		AlbumID:     albumID,
		DisplayName: displayName,
	}
	raw, _ := json.Marshal(payload)
	return sha256Hex(raw)
}

func derivePackCoreKey(opKey, step string) string {
	h := sha256.New()
	h.Write([]byte("tokilife-pack-import\x00"))
	h.Write([]byte(opKey))
	h.Write([]byte("\x00"))
	h.Write([]byte(step))
	return "pack-" + hex.EncodeToString(h.Sum(nil))[:40]
}

func buildPackSourceRef(packSHA, photoFile string) string {
	prefix := "pack:"
	if len(packSHA) >= 16 {
		prefix += packSHA[:16] + ":"
	}
	ref := prefix + photoFile
	if len(ref) <= 256 {
		return ref
	}
	return prefix + sha256Hex([]byte(photoFile))[:32]
}

func buildStableOutfitMap(packSHA string, photos []packPhoto, existing map[string]string) map[string]string {
	out := make(map[string]string, len(existing))
	for k, v := range existing {
		out[k] = v
	}
	shortHash := "00000000"
	if len(packSHA) >= 8 {
		shortHash = packSHA[:8]
	}
	nextSeq := len(out) + 1
	for _, p := range photos {
		rawOutfit := strings.TrimSpace(p.OutfitID)
		if rawOutfit == "" {
			continue
		}
		if _, exists := out[rawOutfit]; exists {
			continue
		}
		out[rawOutfit] = fmt.Sprintf("pack_%s_%03d", shortHash, nextSeq)
		nextSeq++
	}
	return out
}

func readAndVerifyStagedPack(zipPath, expectedSHA string) (packManifest, map[string][]byte, error) {
	f, err := os.Open(zipPath)
	if err != nil {
		return packManifest{}, nil, &packValidationError{status: http.StatusGone, code: "preview_expired", field: "preview_id", reason: "staged preview file is no longer available"}
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return packManifest{}, nil, &packValidationError{status: http.StatusGone, code: "preview_expired", field: "preview_id", reason: "failed to read staged preview file"}
	}
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if actualSHA != strings.ToLower(strings.TrimSpace(expectedSHA)) {
		return packManifest{}, nil, &packValidationError{status: http.StatusConflict, code: "preview_corrupted", field: "preview_id", reason: "staged preview integrity check failed"}
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "staged character pack archive is invalid"}
	}
	defer zr.Close()

	fileEntries := make(map[string]*zip.File, len(zr.File))
	for _, zf := range zr.File {
		if strings.HasSuffix(zf.Name, "/") {
			continue
		}
		fileEntries[zf.Name] = zf
	}
	mf, ok := fileEntries["manifest.json"]
	if !ok {
		return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "manifest.json missing in staged pack"}
	}
	mrc, err := mf.Open()
	if err != nil {
		return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "failed to open manifest.json"}
	}
	mBytes, readErr := readLimitedAll(mrc, maxPackManifestBytes)
	_ = mrc.Close()
	if readErr != nil {
		return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "failed to read manifest.json"}
	}
	manifest, vErr := parseAndValidateManifest(mBytes)
	if vErr != nil {
		return packManifest{}, nil, vErr
	}

	photosBytes := make(map[string][]byte, len(manifest.Photos))
	for _, p := range manifest.Photos {
		zf, exists := fileEntries[p.File]
		if !exists {
			return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "missing photo file in staged pack"}
		}
		prc, openErr := zf.Open()
		if openErr != nil {
			return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "failed to open photo file in staged pack"}
		}
		imgBytes, imgErr := readLimitedAll(prc, maxPackSingleFileBytes)
		_ = prc.Close()
		if imgErr != nil {
			return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "failed to read photo file in staged pack"}
		}
		if sha256Hex(imgBytes) != p.Sha256 {
			return packManifest{}, nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "sha256", reason: "staged photo digest mismatch"}
		}
		if _, mediaErr := validatePackImageBytes(p.File, imgBytes, p.MediaType); mediaErr != nil {
			return packManifest{}, nil, mediaErr
		}
		photosBytes[p.File] = imgBytes
	}
	return manifest, photosBytes, nil
}

func appendBlockedReasonFromFlags(sharingEnabled, genEnabled bool) string {
	switch {
	case sharingEnabled && genEnabled:
		return "both_enabled"
	case sharingEnabled:
		return "sharing_enabled"
	case genEnabled:
		return "generation_enabled"
	default:
		return ""
	}
}

type inventoryReconcileIndex struct {
	removedBySHA        map[string]struct{}
	nonCurrentBySHA     map[string]struct{}
	currentPurposesBySH map[string]map[packPurpose]struct{}
}

type packPurpose struct{ purpose, referenceKind string }

func buildInventoryReconcileIndex(items []r09ProjectionItem) inventoryReconcileIndex {
	idx := inventoryReconcileIndex{
		removedBySHA:        make(map[string]struct{}),
		nonCurrentBySHA:     make(map[string]struct{}),
		currentPurposesBySH: make(map[string]map[packPurpose]struct{}),
	}
	for _, it := range items {
		sha := strings.ToLower(strings.TrimSpace(it.Sha256))
		if sha == "" {
			continue
		}
		switch it.Availability {
		case "removed":
			idx.removedBySHA[sha] = struct{}{}
		case "archived", "missing":
			idx.nonCurrentBySHA[sha] = struct{}{}
		case "current":
			if idx.currentPurposesBySH[sha] == nil {
				idx.currentPurposesBySH[sha] = make(map[packPurpose]struct{})
			}
			idx.currentPurposesBySH[sha][packPurpose{it.Purpose, it.ReferenceKind}] = struct{}{}
		}
	}
	return idx
}

func (idx inventoryReconcileIndex) classify(p packPhoto) (action string, reason string) {
	sha := strings.ToLower(strings.TrimSpace(p.Sha256))
	// Revoked (removed) always takes precedence.
	if _, isRemoved := idx.removedBySHA[sha]; isRemoved {
		return "conflict", "conflict_removed"
	}
	if _, isNonCurrent := idx.nonCurrentBySHA[sha]; isNonCurrent {
		return "conflict", "conflict_non_current"
	}
	if purposes, ok := idx.currentPurposesBySH[sha]; ok {
		if _, same := purposes[packPurpose{p.Purpose, p.ReferenceKind}]; same {
			return "skipped", "duplicate_current"
		}
		return "conflict", "conflict_cross_purpose"
	}
	return "write", ""
}

func (s *Server) createCharacterViaCore(ctx context.Context, displayName, idemKey string) (string, int64, int, string) {
	body, _ := json.Marshal(map[string]string{
		"display_name": displayName,
	})
	status, _, raw, err := s.callCoreCtx(ctx, http.MethodPost, "/v2/characters", body, map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": idemKey,
	}, 0)
	if err != nil {
		return "", 0, http.StatusBadGateway, "core_management_unavailable"
	}
	var resp struct {
		Data *struct {
			Revision    int64  `json:"revision"`
			CharacterID string `json:"character_id"`
		} `json:"data"`
		Error *manageErrorDetail `json:"error"`
	}
	_ = json.Unmarshal(raw, &resp)
	if status != http.StatusOK && status != http.StatusCreated {
		code := "core_management_unavailable"
		if resp.Error != nil && resp.Error.Code != "" {
			code = resp.Error.Code
		}
		if status >= 500 || status == 0 {
			status = http.StatusBadGateway
		}
		return "", 0, status, code
	}
	if resp.Data == nil || strings.TrimSpace(resp.Data.CharacterID) == "" {
		return "", 0, http.StatusBadGateway, "core_management_unavailable"
	}
	return strings.TrimSpace(resp.Data.CharacterID), resp.Data.Revision, 0, ""
}

func (s *Server) createAlbumViaCore(ctx context.Context, characterID, idemKey string) (string, int, string) {
	coreChar, ok := escapedID(characterID)
	if !ok {
		return "", http.StatusBadGateway, "core_management_unavailable"
	}
	body, _ := json.Marshal(map[string]any{
		"mode":       "standalone",
		"timezone":   defaultPackImportTimezone,
		"sharing":    map[string]any{"enabled": false},
		"generation": map[string]any{"agent_enabled": false},
	})
	status, _, raw, err := s.callCoreCtx(ctx, http.MethodPut, "/v2/characters/"+coreChar+"/album", body, map[string]string{
		"Content-Type":    "application/json",
		"Idempotency-Key": idemKey,
		"If-None-Match":   "*",
	}, 0)
	if err != nil {
		return "", http.StatusBadGateway, "core_management_unavailable"
	}
	var resp struct {
		Data *struct {
			AlbumID string `json:"album_id"`
		} `json:"data"`
		Error *manageErrorDetail `json:"error"`
	}
	_ = json.Unmarshal(raw, &resp)
	if status != http.StatusOK && status != http.StatusCreated {
		code := "core_management_unavailable"
		if resp.Error != nil && resp.Error.Code != "" {
			code = resp.Error.Code
		}
		if status >= 500 || status == 0 {
			status = http.StatusBadGateway
		}
		return "", status, code
	}
	if resp.Data == nil || strings.TrimSpace(resp.Data.AlbumID) == "" {
		return "", http.StatusBadGateway, "core_management_unavailable"
	}
	return strings.TrimSpace(resp.Data.AlbumID), 0, ""
}

func (s *Server) writePackPhotoViaR07(ctx context.Context, albumID string, p packPhoto, imgBytes []byte, packSHA, mappedOutfitID, idemKey string) (photoID, versionID string, statusCode int, errCode string) {
	coreAlbum, ok := escapedID(albumID)
	if !ok {
		return "", "", http.StatusBadGateway, "invalid_album_id"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	filename := p.File
	if idx := strings.LastIndex(filename, "/"); idx >= 0 && idx+1 < len(filename) {
		filename = filename[idx+1:]
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return "", "", http.StatusInternalServerError, "multipart_error"
	}
	if _, err := fw.Write(imgBytes); err != nil {
		return "", "", http.StatusInternalServerError, "multipart_error"
	}

	writeField := func(name, val string) {
		if val != "" {
			_ = mw.WriteField(name, val)
		}
	}

	// Only character anchors carry a reference kind. Never forward camera or scene IDs.
	writeField("purpose", p.Purpose)
	writeField("reference_kind", p.ReferenceKind)
	writeField("source_ref", buildPackSourceRef(packSHA, p.File))
	writeField("sha256", p.Sha256)
	writeField("visual_summary", p.VisualSummary)
	writeField("media_type", p.MediaType)
	if p.Purpose == "try_on" || mappedOutfitID != "" {
		writeField("outfit_id", mappedOutfitID)
	}
	writeField("scene_tag", strings.TrimSpace(p.SceneTag))
	writeField("room", strings.TrimSpace(p.Room))
	writeField("time_slot", strings.TrimSpace(p.TimeSlot))
	writeField("view", strings.TrimSpace(p.View))
	if len(p.Tags) > 0 {
		// One JSON array keeps commas and leading brackets inside individual tags.
		tags, _ := json.Marshal(p.Tags)
		writeField("tags", string(tags))
	}

	if err := mw.Close(); err != nil {
		return "", "", http.StatusInternalServerError, "multipart_error"
	}

	status, _, raw, callErr := s.callCoreCtx(ctx, http.MethodPost, "/v2/albums/"+coreAlbum+"/photo-versions", buf.Bytes(), map[string]string{
		"Content-Type":    mw.FormDataContentType(),
		"Idempotency-Key": idemKey,
	}, 0)
	if callErr != nil {
		return "", "", http.StatusBadGateway, "core_management_unavailable"
	}
	if status == http.StatusOK || status == http.StatusCreated {
		var okResp struct {
			Data *struct {
				PhotoID   string `json:"photo_id"`
				VersionID string `json:"version_id"`
			} `json:"data"`
		}
		_ = json.Unmarshal(raw, &okResp)
		if okResp.Data != nil {
			return strings.TrimSpace(okResp.Data.PhotoID), strings.TrimSpace(okResp.Data.VersionID), 0, ""
		}
		return "", "", 0, ""
	}
	var errResp struct {
		Error *manageErrorDetail `json:"error"`
	}
	_ = json.Unmarshal(raw, &errResp)
	if errResp.Error != nil && strings.TrimSpace(errResp.Error.Code) != "" {
		return "", "", status, strings.TrimSpace(errResp.Error.Code)
	}
	return "", "", status, "r07_write_failed"
}

func summarizePackImportItems(items []packImportItemResult) (added, skipped, failed, conflict int, allTerminal bool) {
	allTerminal = true
	for _, it := range items {
		switch it.Status {
		case "added":
			added++
		case "skipped":
			skipped++
		case "conflict":
			conflict++
		case "failed":
			failed++
			allTerminal = false
		default:
			allTerminal = false
		}
	}
	return added, skipped, failed, conflict, allTerminal
}

func (s *Server) handleImportCharacterPackAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}

	var req packImportRequest
	if _, ok := decodeStrictJSONBody(w, r, &req, maxJSONBody); !ok {
		return
	}

	idemKey, okKey, keyReason := normalizeImportIdempotencyKey(r, req.IdempotencyKey)
	if !okKey {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "idempotency_key", keyReason)
		return
	}

	previewID := strings.TrimSpace(req.PreviewID)
	if previewID == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "preview_id", "preview_id is required")
		return
	}

	mode := strings.TrimSpace(req.Mode)
	if mode != "new" && mode != "append" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "mode", "mode must be new or append")
		return
	}

	resumeToken := ""
	if req.ResumeToken != nil {
		resumeToken = strings.TrimSpace(*req.ResumeToken)
		if resumeToken != "" && !packResumeTokenRe.MatchString(resumeToken) {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "resume_token", "invalid resume_token")
			return
		}
	}

	reqAlbumID := ""
	if req.AlbumID != nil {
		reqAlbumID = strings.TrimSpace(*req.AlbumID)
	}
	reqDisplayName := ""
	hasExplicitDisplayName := req.DisplayName != nil
	if hasExplicitDisplayName {
		reqDisplayName = strings.TrimSpace(*req.DisplayName)
	}

	switch mode {
	case "new":
		if reqAlbumID != "" {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "album_id", "album_id is not allowed when mode=new")
			return
		}
		if hasExplicitDisplayName && (reqDisplayName == "" || len(reqDisplayName) > maxPackImportDisplayNameBytes || strings.ContainsRune(reqDisplayName, '\x00')) {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "display_name", "display_name must be 1..200 bytes")
			return
		}
	case "append":
		if reqAlbumID == "" {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "album_id", "album_id is required when mode=append")
			return
		}
		if reqDisplayName != "" {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "display_name", "display_name is not allowed when mode=append")
			return
		}
	}

	ownerKey := s.previewOwnerKey(auth)
	reqDigest := computePackImportRequestDigest(previewID, mode, reqAlbumID, reqDisplayName)

	rec, replay, conflictCode, conflictReason := s.packImports.beginOrReplay(
		ownerKey, s.spaceID, idemKey, reqDigest, previewID, mode, reqDisplayName, reqAlbumID, resumeToken,
	)
	if conflictCode != "" {
		status := http.StatusConflict
		if conflictCode == "invalid_argument" {
			status = http.StatusUnprocessableEntity
		}
		sendCoreStyleError(w, status, conflictCode, false, "", conflictReason)
		return
	}
	if replay {
		noStore(w)
		w.Header().Set("Idempotency-Replayed", "true")
		sendJSON(w, http.StatusOK, rec.LastResponse)
		return
	}

	isResume := rec.Partial || rec.CharacterID != "" || rec.AlbumID != "" || len(rec.ItemStates) > 0
	keepLocked := false
	defer func() {
		if !keepLocked {
			s.packImports.abortNew(rec.OpKey)
		}
	}()

	// Acquire staged preview lease so background TTL cleanup cannot delete
	// staging files while this import is actively running (D-B03).
	staged, okPreview := s.packPreviews.acquireForOwner(previewID, ownerKey, s.spaceID)
	if !okPreview {
		sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "preview_id", "preview does not exist or has expired")
		return
	}
	previewReleased := false
	releasePreview := func(consume, extend bool) bool {
		if previewReleased {
			return false
		}
		previewReleased = true
		_, extended := s.packPreviews.releaseForOwner(previewID, ownerKey, s.spaceID, consume, extend)
		return extended
	}
	defer func() {
		releasePreview(false, false)
	}()

	targetCharID := ""
	if mode == "append" {
		if staged.TargetAlbumID == "" || staged.TargetAlbumID != reqAlbumID {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "album_id", "album_id does not match preview target")
			return
		}
		found := false
		for _, ch := range auth.core.chars {
			aid, _ := ch["album_id"].(string)
			if aid == reqAlbumID {
				targetCharID, _ = ch["character_id"].(string)
				found = true
				break
			}
		}
		if !found || targetCharID == "" {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "album_id", "target album not found")
			return
		}
		rec.TargetCharID = targetCharID
		rec.AlbumID = reqAlbumID
		rec.CharacterID = targetCharID
	}

	manifest, photosBytes, packErr := readAndVerifyStagedPack(staged.StagingZIPPath, staged.PackSHA256)
	if packErr != nil {
		var pve *packValidationError
		if errors.As(packErr, &pve) {
			sendCoreStyleError(w, pve.status, pve.code, false, pve.field, pve.reason)
			return
		}
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_pack", false, "preview_id", "failed to verify staged character pack")
		return
	}

	rec.PackSHA256 = staged.PackSHA256
	rec.OutfitMap = buildStableOutfitMap(staged.PackSHA256, manifest.Photos, rec.OutfitMap)

	finalDisplayName := rec.DisplayName
	if mode == "new" {
		if finalDisplayName == "" {
			finalDisplayName = strings.TrimSpace(manifest.Character.DisplayName)
		}
		if finalDisplayName == "" || len(finalDisplayName) > maxPackImportDisplayNameBytes {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "display_name", "invalid character display_name")
			return
		}
		rec.DisplayName = finalDisplayName
	}

	ctx := r.Context()

	// === Mode: APPEND ===
	if mode == "append" {
		// Pre-commit secondary policy check (R04).
		sharingEnabled, genEnabled, policyErr := s.fetchTargetAlbumPolicyFlags(ctx, targetCharID)
		if policyErr != nil {
			sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "failed to verify target album policy")
			return
		}
		if reason := appendBlockedReasonFromFlags(sharingEnabled, genEnabled); reason != "" {
			sendCoreStyleError(w, http.StatusConflict, "append_blocked", false, reason, "target album sharing or auto-generation must be paused before appending")
			return
		}

		// Pre-commit secondary inventory check (R09) with exact delta reconciliation (D-B01 / D-B04).
		inventory, invRev, invErr := s.fetchPackInventory(ctx, reqAlbumID)
		if invErr != nil {
			sendCoreStyleError(w, invErr.status, invErr.code, invErr.status == http.StatusBadGateway, "", invErr.reason)
			return
		}
		if isResume && rec.BaseInventory != nil {
			nextBase, changed := reconcileInventoryDelta(inventory, rec.BaseInventory, rec.OwnWrites)
			if changed {
				sendCoreStyleError(w, http.StatusConflict, "album_changed", true, "", "target album changed externally; please preview again")
				return
			}
			rec.BaseInventory = nextBase
			rec.OwnWrites = make(map[string]inventorySnapshotEntry)
			rec.LastKnownInvRev = invRev
			rec.PendingVerify = false
		} else {
			expectedRev := staged.TargetInventoryRevision
			if isResume && rec.LastKnownInvRev != "" {
				expectedRev = rec.LastKnownInvRev
			}
			if expectedRev == "" || invRev != expectedRev {
				sendCoreStyleError(w, http.StatusConflict, "album_changed", true, "", "target album changed since preview; please preview again")
				return
			}
			rec.BaseInventory = snapshotFromProjectionItems(inventory)
			rec.OwnWrites = make(map[string]inventorySnapshotEntry)
			rec.LastKnownInvRev = invRev
			rec.PendingVerify = false
		}
		expectedRev := rec.LastKnownInvRev
		s.packImports.updateProgress(rec)

		invIndex := buildInventoryReconcileIndex(inventory)
		items := make([]packImportItemResult, len(manifest.Photos))
		aborted := false
		abortBlockedReason := ""
		abortReason := "aborted"

		for i, p := range manifest.Photos {
			if prev, done := rec.ItemStates[p.File]; done && (prev.Status == "added" || prev.Status == "skipped" || prev.Status == "conflict") {
				items[i] = prev
				continue
			}
			if aborted {
				items[i] = packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "pending",
					ReasonCode: abortReason,
				}
				continue
			}

			action, reason := invIndex.classify(p)
			if action == "skipped" || action == "conflict" {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     action,
					ReasonCode: reason,
				}
				items[i] = res
				rec.ItemStates[p.File] = res
				s.packImports.updateProgress(rec)
				continue
			}

			// Per-item pre-write verification: re-check policy and inventory revision.
			sOn, gOn, pErr := s.fetchTargetAlbumPolicyFlags(ctx, targetCharID)
			if pErr != nil {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "failed",
					ReasonCode: "policy_check_failed",
				}
				items[i] = res
				aborted = true
				continue
			}
			if bReason := appendBlockedReasonFromFlags(sOn, gOn); bReason != "" {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "failed",
					ReasonCode: "append_blocked_" + bReason,
				}
				items[i] = res
				aborted = true
				abortBlockedReason = bReason
				continue
			}

			curItems, curRev, curErr := s.fetchPackInventory(ctx, reqAlbumID)
			if curErr != nil {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "failed",
					ReasonCode: "inventory_check_failed",
				}
				if curErr.code == "album_changed" {
					res.ReasonCode = "album_changed"
					abortReason = "album_changed"
				}
				items[i] = res
				aborted = true
				continue
			}
			if curRev != expectedRev {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "failed",
					ReasonCode: "album_changed",
				}
				items[i] = res
				aborted = true
				abortReason = "album_changed"
				continue
			}
			if _, changed := reconcileInventoryDelta(curItems, rec.BaseInventory, rec.OwnWrites); changed {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "failed",
					ReasonCode: "album_changed",
				}
				items[i] = res
				aborted = true
				abortReason = "album_changed"
				continue
			}
			invIndex = buildInventoryReconcileIndex(curItems)

			mappedOutfit := ""
			if rawOutfit := strings.TrimSpace(p.OutfitID); rawOutfit != "" {
				mappedOutfit = rec.OutfitMap[rawOutfit]
			}
			stepKey := derivePackCoreKey(rec.OpKey, "r07:"+p.File)
			photoID, verID, wStatus, wCode := s.writePackPhotoViaR07(ctx, reqAlbumID, p, photosBytes[p.File], staged.PackSHA256, mappedOutfit, stepKey)
			if wStatus != 0 {
				res := packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "failed",
					ReasonCode: wCode,
				}
				items[i] = res
				aborted = true
				continue
			}

			res := packImportItemResult{
				File:    p.File,
				Purpose: p.Purpose,
				Status:  "added",
			}
			items[i] = res
			rec.ItemStates[p.File] = res
			// Record confirmed own write BEFORE post-write R09 verification so a
			// transient R09 outage never drops our write record (D-B04).
			if rec.OwnWrites == nil {
				rec.OwnWrites = make(map[string]inventorySnapshotEntry)
			}
			if photoID != "" && verID != "" {
				rec.OwnWrites[inventoryEntryKey(photoID, verID)] = inventorySnapshotEntry{
					PhotoID:       photoID,
					VersionID:     verID,
					Purpose:       p.Purpose,
					ReferenceKind: p.ReferenceKind,
					Sha256:        strings.ToLower(strings.TrimSpace(p.Sha256)),
					Availability:  "current",
				}
			}
			rec.PendingVerify = true
			s.packImports.updateProgress(rec)

			// Post-write R09 verification: check exact delta against (BaseInventory + OwnWrites).
			nextItems, nextRev, nextErr := s.fetchPackInventory(ctx, reqAlbumID)
			if nextErr != nil {
				// Keep BaseInventory and OwnWrites intact for safe resume once R09 recovers.
				aborted = true
				abortReason = "inventory_check_failed"
				if nextErr.code == "album_changed" {
					abortReason = "album_changed"
				}
				items[i].ReasonCode = abortReason
				continue
			}
			nextBase, changed := reconcileInventoryDelta(nextItems, rec.BaseInventory, rec.OwnWrites)
			if changed {
				// External concurrent modification detected during our write: abort remaining items!
				aborted = true
				abortReason = "album_changed"
				items[i].ReasonCode = abortReason
				continue
			}
			rec.BaseInventory = nextBase
			rec.OwnWrites = make(map[string]inventorySnapshotEntry)
			rec.LastKnownInvRev = nextRev
			rec.PendingVerify = false
			expectedRev = nextRev
			invIndex = buildInventoryReconcileIndex(nextItems)
			s.packImports.updateProgress(rec)
		}

		added, skipped, failed, conflict, allTerminal := summarizePackImportItems(items)
		status := "completed"
		// The last write can still be awaiting verification with no pending items.
		if !allTerminal || rec.PendingVerify {
			status = "partial"
		}
		resp := packImportResponse{
			OK:                  true,
			Status:              status,
			Mode:                mode,
			CharacterID:         rec.CharacterID,
			AlbumID:             rec.AlbumID,
			Added:               added,
			Skipped:             skipped,
			Failed:              failed,
			Conflict:            conflict,
			AppendBlockedReason: abortBlockedReason,
			Items:               items,
		}
		if status == "completed" {
			s.packImports.finish(rec, resp)
			keepLocked = true
			releasePreview(true, false)
			sendJSON(w, http.StatusOK, resp)
			return
		}
		// Partial: extend staging while still holding the lease (D-B03).
		extended := releasePreview(false, true)
		if !extended {
			resp.ResumeToken = ""
			s.packImports.finish(rec, resp)
			keepLocked = true
			sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "preview_id", "staging could not be extended for resume")
			return
		}
		s.packImports.finish(rec, resp)
		keepLocked = true
		s.packImports.mu.Lock()
		if stored, ok := s.packImports.byOpKey[rec.OpKey]; ok {
			resp.ResumeToken = stored.ResumeToken
		}
		s.packImports.mu.Unlock()
		sendJSON(w, http.StatusOK, resp)
		return
	}

	// === Mode: NEW (R02 -> R03 -> R07) ===
	if rec.CharacterID == "" {
		charID, revision, errStatus, errCode := s.createCharacterViaCore(ctx, finalDisplayName, derivePackCoreKey(rec.OpKey, "r02"))
		if errStatus != 0 {
			sendCoreStyleError(w, errStatus, errCode, errStatus >= 500, "", "failed to create character")
			return
		}
		rec.CharacterID = charID
		rec.InitialRevision = revision
		s.packImports.updateProgress(rec)
	}

	if rec.AlbumID == "" {
		albumID, errStatus, errCode := s.createAlbumViaCore(ctx, rec.CharacterID, derivePackCoreKey(rec.OpKey, "r03"))
		if errStatus != 0 {
			// Character already exists: keep partial record and staging so retry resumes cleanly.
			items := make([]packImportItemResult, len(manifest.Photos))
			for i, p := range manifest.Photos {
				items[i] = packImportItemResult{
					File:       p.File,
					Purpose:    p.Purpose,
					Status:     "pending",
					ReasonCode: errCode,
				}
			}
			resp := packImportResponse{
				OK:          true,
				Status:      "partial",
				Mode:        mode,
				CharacterID: rec.CharacterID,
				AlbumID:     "",
				DisplayName: finalDisplayName,
				Failed:      0,
				Items:       items,
			}
			extended := releasePreview(false, true)
			if !extended {
				s.packImports.finish(rec, resp)
				keepLocked = true
				sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "preview_id", "staging could not be extended for resume")
				return
			}
			s.packImports.finish(rec, resp)
			keepLocked = true
			s.packImports.mu.Lock()
			if stored, ok := s.packImports.byOpKey[rec.OpKey]; ok {
				resp.ResumeToken = stored.ResumeToken
			}
			s.packImports.mu.Unlock()
			sendJSON(w, http.StatusOK, resp)
			return
		}
		rec.AlbumID = albumID
		s.packImports.updateProgress(rec)
	}

	items := make([]packImportItemResult, len(manifest.Photos))
	aborted := false
	for i, p := range manifest.Photos {
		if prev, done := rec.ItemStates[p.File]; done && (prev.Status == "added" || prev.Status == "skipped") {
			items[i] = prev
			continue
		}
		if aborted {
			items[i] = packImportItemResult{
				File:       p.File,
				Purpose:    p.Purpose,
				Status:     "pending",
				ReasonCode: "aborted",
			}
			continue
		}

		mappedOutfit := ""
		if rawOutfit := strings.TrimSpace(p.OutfitID); rawOutfit != "" {
			mappedOutfit = rec.OutfitMap[rawOutfit]
		}
		stepKey := derivePackCoreKey(rec.OpKey, "r07:"+p.File)
		photo, version, wStatus, wCode := s.writePackPhotoViaR07(ctx, rec.AlbumID, p, photosBytes[p.File], staged.PackSHA256, mappedOutfit, stepKey)
		if wStatus != 0 {
			items[i] = packImportItemResult{
				File:       p.File,
				Purpose:    p.Purpose,
				Status:     "failed",
				ReasonCode: wCode,
			}
			aborted = true
			continue
		}

		res := packImportItemResult{
			File:    p.File,
			Purpose: p.Purpose,
			Status:  "added",
		}
		if p.File == manifest.Cover {
			rec.CoverPhotoID, rec.CoverVersionID = photo, version
		}
		items[i] = res
		rec.ItemStates[p.File] = res
		s.packImports.updateProgress(rec)
	}

	added, skipped, failed, conflict, allTerminal := summarizePackImportItems(items)
	status := "completed"
	if !allTerminal {
		status = "partial"
	}
	resp := packImportResponse{
		OK:          true,
		Status:      status,
		Mode:        mode,
		CharacterID: rec.CharacterID,
		AlbumID:     rec.AlbumID,
		DisplayName: finalDisplayName,
		Added:       added,
		Skipped:     skipped,
		Failed:      failed,
		Conflict:    conflict,
		Items:       items,
	}
	if status == "completed" {
		if warning := s.restorePackCover(ctx, rec); warning != "" {
			resp.Warnings = []string{warning}
		}
		s.packImports.finish(rec, resp)
		keepLocked = true
		releasePreview(true, false)
	} else {
		extended := releasePreview(false, true)
		if !extended {
			s.packImports.finish(rec, resp)
			keepLocked = true
			sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "preview_id", "staging could not be extended for resume")
			return
		}
		s.packImports.finish(rec, resp)
		keepLocked = true
		s.packImports.mu.Lock()
		if stored, ok := s.packImports.byOpKey[rec.OpKey]; ok {
			resp.ResumeToken = stored.ResumeToken
		}
		s.packImports.mu.Unlock()
	}
	sendJSON(w, http.StatusOK, resp)
}

func (s *Server) restorePackCover(ctx context.Context, rec *packImportRecord) string {
	id, ok := escapedID(rec.CharacterID)
	if !ok || rec.InitialRevision <= 0 || rec.CoverPhotoID == "" || rec.CoverVersionID == "" {
		return "cover_not_applied"
	}
	body, _ := json.Marshal(map[string]any{"cover": map[string]string{"photo_id": rec.CoverPhotoID, "version_id": rec.CoverVersionID}})
	status, _, raw, err := s.callCoreCtx(ctx, http.MethodPatch, "/v2/characters/"+id, body, map[string]string{"Content-Type": "application/json", "Idempotency-Key": derivePackCoreKey(rec.OpKey, "r18"), "If-Match": fmt.Sprintf(`"%d"`, rec.InitialRevision)}, 0)
	if status == 412 {
		return "cover_revision_conflict"
	}
	var result struct {
		Data struct {
			Version string `json:"cover_version_id"`
		} `json:"data"`
	}
	if err != nil || status != 200 || json.Unmarshal(raw, &result) != nil || result.Data.Version != rec.CoverVersionID {
		return "cover_not_applied"
	}
	return ""
}
