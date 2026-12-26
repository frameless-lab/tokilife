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
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	_ "golang.org/x/image/webp"
)

const (
	// Hard safety limits for V12-041-C character pack preview uploads.
	// Exceeding any of these returns HTTP 413 payload_too_large.
	maxPackUploadBytes            int64 = 128 << 20 // 128 MiB compressed upload / body
	maxPackMultipartOverheadBytes int64 = 2 << 20   // 2 MiB multipart framing overhead
	maxPackEntries                int   = 500       // max total ZIP entries (files + dirs)
	maxPackManifestBytes          int64 = 2 << 20   // 2 MiB max manifest.json uncompressed
	maxPackSingleFileBytes        int64 = 20 << 20  // 20 MiB max single image uncompressed (aligned with Core R07)
	maxPackTotalUncompressedBytes int64 = 256 << 20 // 256 MiB max total uncompressed bytes
	maxPackImageWidth             int   = 8192      // max image width in pixels
	maxPackImageHeight            int   = 8192      // max image height in pixels
	maxPackImagePixels            int64 = 40_000_000
	defaultPackPreviewTTL               = 15 * time.Minute
	maxPackPreviewRecords               = 64
)

var (
	packPreviewIDRe          = regexp.MustCompile(`^[0-9a-f]{32,64}$`)
	packDriveRe              = regexp.MustCompile(`^[A-Za-z]:`)
	packUploadLimitBytes     = maxPackUploadBytes
	packMultipartOverheadCap = maxPackMultipartOverheadBytes
)

type packPreviewRecord struct {
	PreviewID               string
	OwnerKey                string
	SpaceID                 string
	PackSHA256              string
	TargetAlbumID           string
	TargetInventoryRevision string
	StagingDir              string
	StagingZIPPath          string
	CoverPath               string
	CoverContentType        string
	Parsed                  *validatedPackResult
	ExpiresAt               time.Time
	InUse                   int
	PendingDelete           bool
}

// Keep only recent expiry metadata so cleanup does not turn a 410 into a 404.
type expiredPreview struct {
	id, owner, space string
	until            time.Time
}
type packPreviewStore struct {
	expired         []expiredPreview
	mu              sync.Mutex
	baseDir         string
	ttl             time.Duration
	cleanupInterval time.Duration
	now             func() time.Time
	items           map[string]*packPreviewRecord
	pendingDeletes  map[string]struct{}
	stopCh          chan struct{}
	stopOnce        sync.Once
	wg              sync.WaitGroup
}

func newPackPreviewStore(baseDir string, ttl time.Duration, now func() time.Time) *packPreviewStore {
	if ttl <= 0 {
		ttl = defaultPackPreviewTTL
	}
	if now == nil {
		now = time.Now
	}
	if strings.TrimSpace(baseDir) == "" {
		baseDir = filepath.Join(os.TempDir(), "tokilife-pack-previews")
	}
	interval := time.Minute
	if ttl < 2*time.Minute {
		interval = ttl / 2
		if interval < 20*time.Millisecond {
			interval = 20 * time.Millisecond
		}
	}
	ps := &packPreviewStore{
		baseDir:         baseDir,
		ttl:             ttl,
		cleanupInterval: interval,
		now:             now,
		items:           make(map[string]*packPreviewRecord),
		pendingDeletes:  make(map[string]struct{}),
		stopCh:          make(chan struct{}),
	}
	// Reclaim orphaned staging directories left behind by a previous process.
	ps.reclaimOrphanStagingDirs()
	ps.wg.Add(1)
	go ps.cleanupLoop()
	return ps
}

func (ps *packPreviewStore) stop() {
	ps.stopOnce.Do(func() {
		close(ps.stopCh)
	})
	ps.wg.Wait()
}

func (ps *packPreviewStore) cleanupLoop() {
	defer ps.wg.Done()
	ticker := time.NewTicker(ps.cleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ps.stopCh:
			return
		case <-ticker.C:
			ps.mu.Lock()
			ps.cleanupExpiredLocked(ps.now())
			ps.retryPendingDeletesLocked()
			ps.mu.Unlock()
		}
	}
}

func (ps *packPreviewStore) reclaimOrphanStagingDirs() {
	entries, err := os.ReadDir(ps.baseDir)
	if err != nil {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	for _, entry := range entries {
		name := entry.Name()
		// Only reclaim subdirectories whose names strictly match preview ID format.
		// Never touch unrelated files, symlinks, or directories outside this pattern.
		if !entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 || !packPreviewIDRe.MatchString(name) {
			continue
		}
		if _, active := ps.items[name]; active {
			continue
		}
		dir := filepath.Join(ps.baseDir, name)
		ps.removeDirLocked(dir)
	}
}

func (ps *packPreviewStore) removeDirLocked(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return true
	}
	if err := os.RemoveAll(dir); err != nil && !os.IsNotExist(err) {
		ps.pendingDeletes[dir] = struct{}{}
		return false
	}
	delete(ps.pendingDeletes, dir)
	return true
}

func (ps *packPreviewStore) retryPendingDeletesLocked() {
	for dir := range ps.pendingDeletes {
		if err := os.RemoveAll(dir); err == nil || os.IsNotExist(err) {
			delete(ps.pendingDeletes, dir)
		}
	}
}

func (ps *packPreviewStore) createStagingDir(previewID string) (string, error) {
	if !packPreviewIDRe.MatchString(previewID) {
		return "", errors.New("invalid preview id")
	}
	dir := filepath.Join(ps.baseDir, previewID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func (ps *packPreviewStore) cleanupExpiredLocked(now time.Time) {
	for id, rec := range ps.items {
		if rec.InUse > 0 {
			continue
		}
		if rec.PendingDelete || !now.Before(rec.ExpiresAt) {
			if !rec.PendingDelete {
				ps.expired = append(ps.expired, expiredPreview{id, rec.OwnerKey, rec.SpaceID, now.Add(ps.ttl)})
				if len(ps.expired) > maxPackPreviewRecords {
					ps.expired = ps.expired[1:]
				}
			}
			ps.removeDirLocked(rec.StagingDir)
			delete(ps.items, id)
		}
	}
	ps.retryPendingDeletesLocked()
}

func (ps *packPreviewStore) put(rec *packPreviewRecord) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	ps.cleanupExpiredLocked(now)

	// Evict oldest inactive records if staging cap is reached.
	for len(ps.items) >= maxPackPreviewRecords {
		var oldestID string
		var oldestAt time.Time
		for id, cur := range ps.items {
			if cur.InUse > 0 {
				continue
			}
			if oldestID == "" || cur.ExpiresAt.Before(oldestAt) {
				oldestID = id
				oldestAt = cur.ExpiresAt
			}
		}
		if oldestID == "" {
			break
		}
		ps.removeDirLocked(ps.items[oldestID].StagingDir)
		delete(ps.items, oldestID)
	}
	ps.items[rec.PreviewID] = rec
	return nil
}

func (ps *packPreviewStore) getForOwner(previewID, ownerKey, spaceID string) (*packPreviewRecord, bool) {
	if !packPreviewIDRe.MatchString(previewID) {
		return nil, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.cleanupExpiredLocked(ps.now())
	rec, ok := ps.items[previewID]
	if !ok {
		return nil, false
	}
	if rec.OwnerKey != ownerKey || rec.SpaceID != spaceID {
		return nil, false
	}
	cp := *rec
	return &cp, true
}

func (ps *packPreviewStore) readCoverForOwner(previewID, ownerKey, spaceID string) ([]byte, string, bool) {
	if !packPreviewIDRe.MatchString(previewID) {
		return nil, "", false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.cleanupExpiredLocked(ps.now())
	rec, ok := ps.items[previewID]
	if !ok {
		return nil, "", false
	}
	if rec.OwnerKey != ownerKey || rec.SpaceID != spaceID {
		return nil, "", false
	}
	data, err := os.ReadFile(rec.CoverPath)
	if err != nil {
		return nil, "", false
	}
	return data, rec.CoverContentType, true
}

func (ps *packPreviewStore) deleteForOwner(previewID, ownerKey, spaceID string) bool {
	if !packPreviewIDRe.MatchString(previewID) {
		return false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.cleanupExpiredLocked(ps.now())
	rec, ok := ps.items[previewID]
	if !ok {
		return false
	}
	if rec.OwnerKey != ownerKey || rec.SpaceID != spaceID {
		return false
	}
	if rec.InUse > 0 {
		rec.PendingDelete = true
		return true
	}
	ps.removeDirLocked(rec.StagingDir)
	delete(ps.items, previewID)
	return true
}

func (ps *packPreviewStore) acquireForOwner(previewID, ownerKey, spaceID string) (*packPreviewRecord, bool) {
	if !packPreviewIDRe.MatchString(previewID) {
		return nil, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.cleanupExpiredLocked(ps.now())
	rec, ok := ps.items[previewID]
	if !ok {
		return nil, false
	}
	if rec.OwnerKey != ownerKey || rec.SpaceID != spaceID {
		return nil, false
	}
	rec.InUse++
	cp := *rec
	return &cp, true
}

func (ps *packPreviewStore) releaseForOwner(previewID, ownerKey, spaceID string, consume, extend bool) (time.Time, bool) {
	if !packPreviewIDRe.MatchString(previewID) {
		return time.Time{}, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	rec, ok := ps.items[previewID]
	if !ok {
		return time.Time{}, false
	}
	if rec.OwnerKey != ownerKey || rec.SpaceID != spaceID {
		return time.Time{}, false
	}
	if rec.InUse > 0 {
		rec.InUse--
	}
	if consume {
		if rec.InUse == 0 {
			ps.removeDirLocked(rec.StagingDir)
			delete(ps.items, previewID)
		} else {
			rec.PendingDelete = true
		}
		ps.retryPendingDeletesLocked()
		return time.Time{}, false
	}
	if extend {
		// Extend staging TTL while still held so partial resume always has a valid window.
		rec.PendingDelete = false
		extended := now.Add(ps.ttl)
		if extended.After(rec.ExpiresAt) {
			rec.ExpiresAt = extended
		}
		return rec.ExpiresAt, true
	}
	if rec.InUse == 0 && (rec.PendingDelete || !now.Before(rec.ExpiresAt)) {
		ps.removeDirLocked(rec.StagingDir)
		delete(ps.items, previewID)
		ps.retryPendingDeletesLocked()
	}
	return rec.ExpiresAt, false
}

func (ps *packPreviewStore) extendForOwner(previewID, ownerKey, spaceID string) (time.Time, bool) {
	if !packPreviewIDRe.MatchString(previewID) {
		return time.Time{}, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	ps.cleanupExpiredLocked(now)
	rec, ok := ps.items[previewID]
	if !ok {
		return time.Time{}, false
	}
	if rec.OwnerKey != ownerKey || rec.SpaceID != spaceID {
		return time.Time{}, false
	}
	extended := now.Add(ps.ttl)
	if extended.After(rec.ExpiresAt) {
		rec.ExpiresAt = extended
	}
	return rec.ExpiresAt, true
}

// transferForOwner atomically swaps an acquired source preview record to a new
// preview_id while reusing the exact same staging directory (no disk copy).
// Caller must currently hold one acquire reference on oldID.
func (ps *packPreviewStore) transferForOwner(oldID, ownerKey, spaceID string, newRec *packPreviewRecord) (replaced bool, inUse bool) {
	if !packPreviewIDRe.MatchString(oldID) || newRec == nil || !packPreviewIDRe.MatchString(newRec.PreviewID) {
		return false, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	old, ok := ps.items[oldID]
	if !ok || old.OwnerKey != ownerKey || old.SpaceID != spaceID {
		return false, false
	}
	if old.PendingDelete || !now.Before(old.ExpiresAt) {
		if old.InUse > 0 {
			old.InUse--
		}
		if old.InUse == 0 {
			ps.removeDirLocked(old.StagingDir)
			delete(ps.items, oldID)
		}
		ps.retryPendingDeletesLocked()
		return false, false
	}
	if old.InUse > 1 {
		// Another request is actively holding/importing this preview.
		return false, true
	}
	newRec.OwnerKey = old.OwnerKey
	newRec.SpaceID = old.SpaceID
	newRec.PackSHA256 = old.PackSHA256
	newRec.StagingDir = old.StagingDir
	newRec.StagingZIPPath = old.StagingZIPPath
	newRec.CoverPath = old.CoverPath
	newRec.CoverContentType = old.CoverContentType
	newRec.Parsed = old.Parsed
	newRec.InUse = 0
	newRec.PendingDelete = false

	delete(ps.items, oldID)
	ps.items[newRec.PreviewID] = newRec
	return true, false
}

func (s *Server) previewOwnerKey(auth sessionAuth) string {
	h := sha256.New()
	h.Write([]byte(auth.snap.instanceID))
	h.Write([]byte{0})
	h.Write([]byte(auth.snap.spaceID))
	h.Write([]byte{0})
	h.Write([]byte(s.managerID))
	h.Write([]byte{0})
	h.Write([]byte(auth.snap.csrf))
	return hex.EncodeToString(h.Sum(nil))
}

func newPackPreviewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type packPreviewWarning struct {
	Code    string `json:"code"`
	Count   int    `json:"count"`
	Message string `json:"message"`
}

type previewPhoto struct {
	Index         int     `json:"index"`
	Purpose       string  `json:"purpose"`
	VisualSummary string  `json:"visual_summary"`
	MediaType     string  `json:"media_type"`
	Status        *string `json:"status"`
}

func previewPhotos(pack []packPhoto) []previewPhoto {
	out := make([]previewPhoto, len(pack))
	for i, p := range pack {
		out[i] = previewPhoto{Index: i, Purpose: p.Purpose, VisualSummary: p.VisualSummary, MediaType: p.MediaType}
	}
	return out
}

type packPreviewResponse struct {
	Photos              []previewPhoto       `json:"photos"`
	OK                  bool                 `json:"ok"`
	PreviewID           string               `json:"preview_id"`
	PackSHA256          string               `json:"pack_sha256"`
	DisplayName         string               `json:"display_name"`
	CoverPreviewURL     string               `json:"cover_preview_url"`
	DailyCount          int                  `json:"daily_count"`
	TryOnCount          int                  `json:"try_on_count"`
	ReferenceCount      int                  `json:"reference_count"`
	TotalCount          int                  `json:"total_count"`
	TargetAlbumID       *string              `json:"target_album_id"`
	AppendAllowed       *bool                `json:"append_allowed"`
	AppendBlockedReason *string              `json:"append_blocked_reason"`
	DuplicateCount      *int                 `json:"duplicate_count"`
	ConflictCount       *int                 `json:"conflict_count"`
	Warnings            []packPreviewWarning `json:"warnings"`
	ExpiresAt           string               `json:"expires_at"`
}

type packValidationError struct {
	status int
	code   string
	field  string
	reason string
}

func (e *packValidationError) Error() string { return e.code }

func (s *Server) handlePreviewCharacterPackAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}

	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		sendCoreStyleError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", false, "", "multipart/form-data or application/json required")
		return
	}
	if strings.EqualFold(mediaType, "application/json") {
		s.handleSwitchCharacterPackPreviewTargetJSON(w, r, auth)
		return
	}
	if !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		sendCoreStyleError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", false, "", "multipart/form-data required")
		return
	}

	previewID, err := newPackPreviewID()
	if err != nil {
		sendCoreStyleError(w, http.StatusInternalServerError, "internal_error", false, "", "failed to allocate preview")
		return
	}
	stagingDir, err := s.packPreviews.createStagingDir(previewID)
	if err != nil {
		sendCoreStyleError(w, http.StatusInternalServerError, "internal_error", false, "", "failed to prepare staging area")
		return
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	// Stream multipart request with strict outer limit.
	r.Body = http.MaxBytesReader(w, r.Body, packUploadLimitBytes+packMultipartOverheadCap)
	mr := multipart.NewReader(r.Body, params["boundary"])

	isMaxBytesErr := func(err error) bool {
		var maxErr *http.MaxBytesError
		return err != nil && errors.As(err, &maxErr)
	}
	sendPayloadTooLarge := func(field, reason string) {
		sendCoreStyleError(w, http.StatusRequestEntityTooLarge, "payload_too_large", false, field, reason)
	}

	stagingZIPPath := filepath.Join(stagingDir, "pack.zip")
	fileCount := 0
	var fileSize int64
	packSHA := ""
	targetAlbumID := ""
	seenAlbumField := false
	sourcePreviewID := ""
	seenSourcePreviewField := false

	for {
		part, partErr := mr.NextPart()
		if errors.Is(partErr, io.EOF) {
			break
		}
		if partErr != nil {
			if isMaxBytesErr(partErr) {
				sendPayloadTooLarge("file", "character pack exceeds upload size limit")
				return
			}
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "invalid multipart payload")
			return
		}
		// Part.Close discards read errors. Drain through MaxBytesReader explicitly
		// so a field-level limit cannot hide a request-level overflow.
		name := part.FormName()
		switch name {
		case "file":
			fileCount++
			if fileCount > 1 {
				if _, drainErr := io.Copy(io.Discard, part); isMaxBytesErr(drainErr) {
					sendPayloadTooLarge("file", "character pack exceeds upload size limit")
					return
				}
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "file", "multiple file parts are not allowed")
				return
			}
			written, sha, copyErr := writeLimitedFileWithSHA256(stagingZIPPath, part, packUploadLimitBytes)
			_, drainErr := io.Copy(io.Discard, part)
			if copyErr != nil {
				if isMaxBytesErr(copyErr) || errors.Is(copyErr, errSizeLimitExceeded) {
					sendPayloadTooLarge("file", "character pack exceeds maximum upload size")
					return
				}
				if isMaxBytesErr(drainErr) {
					sendPayloadTooLarge("file", "character pack exceeds maximum upload size")
					return
				}
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "file", "failed to read uploaded file")
				return
			}
			if drainErr != nil {
				if isMaxBytesErr(drainErr) {
					sendPayloadTooLarge("file", "character pack exceeds maximum upload size")
					return
				}
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "file", "failed to finalize uploaded file")
				return
			}
			fileSize = written
			packSHA = sha
		case "album_id":
			if seenAlbumField {
				if _, drainErr := io.Copy(io.Discard, part); isMaxBytesErr(drainErr) {
					sendPayloadTooLarge("album_id", "request body exceeds upload size limit")
					return
				}
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "album_id", "duplicate album_id field")
				return
			}
			seenAlbumField = true
			rawVal, readErr := io.ReadAll(io.LimitReader(part, 512))
			_, drainErr := io.Copy(io.Discard, part)
			if isMaxBytesErr(readErr) || isMaxBytesErr(drainErr) {
				sendPayloadTooLarge("album_id", "request body exceeds upload size limit")
				return
			}
			if readErr != nil || drainErr != nil || len(rawVal) >= 512 {
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "album_id", "invalid album_id")
				return
			}
			targetAlbumID = strings.TrimSpace(string(rawVal))
		case "source_preview_id":
			if seenSourcePreviewField {
				if _, drainErr := io.Copy(io.Discard, part); isMaxBytesErr(drainErr) {
					sendPayloadTooLarge("source_preview_id", "request body exceeds upload size limit")
					return
				}
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "source_preview_id", "duplicate source_preview_id field")
				return
			}
			seenSourcePreviewField = true
			rawVal, readErr := io.ReadAll(io.LimitReader(part, 128))
			_, drainErr := io.Copy(io.Discard, part)
			if isMaxBytesErr(readErr) || isMaxBytesErr(drainErr) {
				sendPayloadTooLarge("source_preview_id", "request body exceeds upload size limit")
				return
			}
			if readErr != nil || drainErr != nil || len(rawVal) >= 128 {
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "source_preview_id", "invalid source_preview_id")
				return
			}
			sourcePreviewID = strings.TrimSpace(string(rawVal))
		default:
			if _, drainErr := io.Copy(io.Discard, part); isMaxBytesErr(drainErr) {
				sendPayloadTooLarge(name, "request body exceeds upload size limit")
				return
			}
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, name, "unexpected form field")
			return
		}
	}

	if fileCount == 0 && seenSourcePreviewField {
		s.switchCharacterPackPreviewTarget(w, r, auth, sourcePreviewID, targetAlbumID)
		return
	}
	if fileCount != 1 || fileSize == 0 {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "file", "zip file is required and cannot be empty")
		return
	}

	var targetCharID string
	if targetAlbumID != "" {
		validID, okID := validManageID(targetAlbumID)
		if !okID {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "album_id", "target album not found")
			return
		}
		targetAlbumID = validID
		found := false
		for _, ch := range auth.core.chars {
			aid, _ := ch["album_id"].(string)
			if aid == targetAlbumID {
				targetCharID, _ = ch["character_id"].(string)
				found = true
				break
			}
		}
		if !found || targetCharID == "" {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "album_id", "target album not found")
			return
		}
	}

	parsed, vErr := validateAndStageCharacterPackZIP(stagingZIPPath, stagingDir)
	if vErr != nil {
		var pve *packValidationError
		if errors.As(vErr, &pve) {
			sendCoreStyleError(w, pve.status, pve.code, false, pve.field, pve.reason)
			return
		}
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_pack", false, "file", "invalid character pack")
		return
	}

	var (
		targetAlbumPtr *string
		appendAllowed  *bool
		blockedReason  *string
		photos         = previewPhotos(parsed.manifest.Photos)
		dupCountPtr    *int
		confCountPtr   *int
		targetInvRev   string
	)

	if targetAlbumID != "" {
		// Step 1: R04 policy check (fail closed).
		sharingEnabled, genEnabled, policyErr := s.fetchTargetAlbumPolicyFlags(r.Context(), targetCharID)
		if policyErr != nil {
			sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "failed to verify target album policy")
			return
		}

		var reason string
		switch {
		case sharingEnabled && genEnabled:
			reason = "both_enabled"
		case sharingEnabled:
			reason = "sharing_enabled"
		case genEnabled:
			reason = "generation_enabled"
		}

		// Step 2: R09 inventory reconciliation with strict field/revision validation (fail closed).
		items, invRev, invErr := s.fetchPackInventory(r.Context(), targetAlbumID)
		if invErr != nil {
			sendCoreStyleError(w, invErr.status, invErr.code, invErr.status >= 500 || invErr.status == 409, "", invErr.reason)
			return
		}
		dupCount, confCount := reconcilePackPhotos(parsed.manifest.Photos, items, photos)
		tID := targetAlbumID
		targetAlbumPtr = &tID
		allowed := reason == ""
		appendAllowed = &allowed
		if reason != "" {
			rCopy := reason
			blockedReason = &rCopy
		}
		dupCopy := dupCount
		confCopy := confCount
		dupCountPtr = &dupCopy
		confCountPtr = &confCopy
		targetInvRev = invRev
	}

	expiresAt := s.packPreviews.now().Add(s.packPreviews.ttl)
	rec := &packPreviewRecord{
		PreviewID:               previewID,
		OwnerKey:                s.previewOwnerKey(auth),
		SpaceID:                 s.spaceID,
		PackSHA256:              packSHA,
		TargetAlbumID:           targetAlbumID,
		TargetInventoryRevision: targetInvRev,
		StagingDir:              stagingDir,
		StagingZIPPath:          stagingZIPPath,
		CoverPath:               parsed.coverPath,
		CoverContentType:        parsed.coverContentType,
		Parsed:                  parsed,
		ExpiresAt:               expiresAt,
	}
	if err := s.packPreviews.put(rec); err != nil {
		sendCoreStyleError(w, http.StatusInternalServerError, "internal_error", false, "", "failed to store preview")
		return
	}
	keepStaging = true

	warnings := parsed.warnings
	if warnings == nil {
		warnings = []packPreviewWarning{}
	}
	resp := packPreviewResponse{
		OK:                  true,
		PreviewID:           previewID,
		PackSHA256:          packSHA,
		DisplayName:         parsed.displayName,
		CoverPreviewURL:     "/manage/api/character-packs/previews/" + previewID + "/cover",
		DailyCount:          parsed.dailyCount,
		TryOnCount:          parsed.tryOnCount,
		ReferenceCount:      len(parsed.manifest.Photos) - parsed.dailyCount - parsed.tryOnCount,
		TotalCount:          len(parsed.manifest.Photos),
		TargetAlbumID:       targetAlbumPtr,
		AppendAllowed:       appendAllowed,
		AppendBlockedReason: blockedReason,
		Photos:              photos,
		DuplicateCount:      dupCountPtr,
		ConflictCount:       confCountPtr,
		Warnings:            warnings,
		ExpiresAt:           expiresAt.UTC().Format(time.RFC3339),
	}
	sendJSON(w, http.StatusOK, resp)
}

type packPreviewSwitchRequest struct {
	SourcePreviewID string `json:"source_preview_id"`
	AlbumID         string `json:"album_id"`
}

func (s *Server) handleSwitchCharacterPackPreviewTargetJSON(w http.ResponseWriter, r *http.Request, auth sessionAuth) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, (16<<10)+1))
	if err != nil {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "", "failed to read request body")
		return
	}
	if len(rawBody) > 16<<10 {
		sendCoreStyleError(w, http.StatusRequestEntityTooLarge, "payload_too_large", false, "", "request body too large")
		return
	}
	var req packPreviewSwitchRequest
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "invalid preview switch payload")
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "", "trailing data in preview switch payload")
		return
	}
	s.switchCharacterPackPreviewTarget(w, r, auth, strings.TrimSpace(req.SourcePreviewID), strings.TrimSpace(req.AlbumID))
}

func verifyStagedZIPSHA256(zipPath, expectedSHA string) error {
	f, err := os.Open(zipPath)
	if err != nil {
		return &packValidationError{status: http.StatusGone, code: "preview_expired", field: "source_preview_id", reason: "staged preview file is no longer available"}
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return &packValidationError{status: http.StatusGone, code: "preview_expired", field: "source_preview_id", reason: "failed to read staged preview file"}
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != strings.ToLower(strings.TrimSpace(expectedSHA)) {
		return &packValidationError{status: http.StatusConflict, code: "preview_corrupted", field: "source_preview_id", reason: "staged preview integrity check failed"}
	}
	return nil
}

func (s *Server) switchCharacterPackPreviewTarget(w http.ResponseWriter, r *http.Request, auth sessionAuth, sourcePreviewID, targetAlbumID string) {
	if !packPreviewIDRe.MatchString(sourcePreviewID) {
		sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "source_preview_id", "preview expired or unavailable")
		return
	}
	ownerKey := s.previewOwnerKey(auth)
	acquired, ok := s.packPreviews.acquireForOwner(sourcePreviewID, ownerKey, s.spaceID)
	if !ok {
		sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "source_preview_id", "preview expired or unavailable")
		return
	}
	transferred := false
	defer func() {
		if !transferred {
			s.packPreviews.releaseForOwner(sourcePreviewID, ownerKey, s.spaceID, false, false)
		}
	}()
	if acquired.PendingDelete || !s.packPreviews.now().Before(acquired.ExpiresAt) || acquired.Parsed == nil {
		sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "source_preview_id", "preview expired or unavailable")
		return
	}
	if err := verifyStagedZIPSHA256(acquired.StagingZIPPath, acquired.PackSHA256); err != nil {
		var pve *packValidationError
		if errors.As(err, &pve) {
			sendCoreStyleError(w, pve.status, pve.code, false, pve.field, pve.reason)
			return
		}
		sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "source_preview_id", "preview expired or unavailable")
		return
	}

	var targetCharID string
	if targetAlbumID != "" {
		validID, okID := validManageID(targetAlbumID)
		if !okID {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "album_id", "target album not found")
			return
		}
		targetAlbumID = validID
		found := false
		for _, ch := range auth.core.chars {
			aid, _ := ch["album_id"].(string)
			if aid == targetAlbumID {
				targetCharID, _ = ch["character_id"].(string)
				found = true
				break
			}
		}
		if !found || targetCharID == "" {
			sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "album_id", "target album not found")
			return
		}
	}

	var (
		targetAlbumPtr *string
		appendAllowed  *bool
		blockedReason  *string
		photos         = previewPhotos(acquired.Parsed.manifest.Photos)
		dupCountPtr    *int
		confCountPtr   *int
		targetInvRev   string
	)
	if targetAlbumID != "" {
		sharingEnabled, genEnabled, policyErr := s.fetchTargetAlbumPolicyFlags(r.Context(), targetCharID)
		if policyErr != nil {
			sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "failed to verify target album policy")
			return
		}
		reason := appendBlockedReasonFromFlags(sharingEnabled, genEnabled)

		items, invRev, invErr := s.fetchPackInventory(r.Context(), targetAlbumID)
		if invErr != nil {
			sendCoreStyleError(w, invErr.status, invErr.code, invErr.status >= 500 || invErr.status == 409, "", invErr.reason)
			return
		}
		dupCount, confCount := reconcilePackPhotos(acquired.Parsed.manifest.Photos, items, photos)
		tID := targetAlbumID
		targetAlbumPtr = &tID
		allowed := reason == ""
		appendAllowed = &allowed
		if reason != "" {
			rCopy := reason
			blockedReason = &rCopy
		}
		dupCopy := dupCount
		confCopy := confCount
		dupCountPtr = &dupCopy
		confCountPtr = &confCopy
		targetInvRev = invRev
	}

	newPreviewID, err := newPackPreviewID()
	if err != nil {
		sendCoreStyleError(w, http.StatusInternalServerError, "internal_error", false, "", "failed to allocate preview")
		return
	}
	expiresAt := s.packPreviews.now().Add(s.packPreviews.ttl)
	newRec := &packPreviewRecord{
		PreviewID:               newPreviewID,
		TargetAlbumID:           targetAlbumID,
		TargetInventoryRevision: targetInvRev,
		ExpiresAt:               expiresAt,
	}
	replaced, inUse := s.packPreviews.transferForOwner(sourcePreviewID, ownerKey, s.spaceID, newRec)
	if inUse {
		sendCoreStyleError(w, http.StatusConflict, "idempotency_conflict", true, "source_preview_id", "preview is currently in use")
		return
	}
	if !replaced {
		sendCoreStyleError(w, http.StatusGone, "preview_expired", false, "source_preview_id", "preview expired or unavailable")
		return
	}
	transferred = true

	parsed := acquired.Parsed
	warnings := parsed.warnings
	if warnings == nil {
		warnings = []packPreviewWarning{}
	}
	resp := packPreviewResponse{
		OK:                  true,
		PreviewID:           newPreviewID,
		PackSHA256:          acquired.PackSHA256,
		DisplayName:         parsed.displayName,
		CoverPreviewURL:     "/manage/api/character-packs/previews/" + newPreviewID + "/cover",
		DailyCount:          parsed.dailyCount,
		TryOnCount:          parsed.tryOnCount,
		ReferenceCount:      len(parsed.manifest.Photos) - parsed.dailyCount - parsed.tryOnCount,
		TotalCount:          len(parsed.manifest.Photos),
		TargetAlbumID:       targetAlbumPtr,
		AppendAllowed:       appendAllowed,
		AppendBlockedReason: blockedReason,
		Photos:              photos,
		DuplicateCount:      dupCountPtr,
		ConflictCount:       confCountPtr,
		Warnings:            warnings,
		ExpiresAt:           expiresAt.UTC().Format(time.RFC3339),
	}
	sendJSON(w, http.StatusOK, resp)
}

// Serialize a bounded single-entry read with transfer and cleanup, like the cover.
// Never hold the store lock while sending bytes to the client or take an exclusive import lease.
func (ps *packPreviewStore) readPhoto(id, owner, space string, index int) ([]byte, string, int) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.now()
	rec := ps.items[id]
	if rec == nil {
		for _, e := range ps.expired {
			if e.id == id && e.owner == owner && e.space == space && now.Before(e.until) {
				return nil, "", 410
			}
		}
		return nil, "", 404
	}
	if rec.OwnerKey != owner || rec.SpaceID != space || rec.PendingDelete || rec.Parsed == nil || index < 0 || index >= len(rec.Parsed.manifest.Photos) {
		return nil, "", 404
	}
	if !now.Before(rec.ExpiresAt) {
		return nil, "", 410
	}
	photo := rec.Parsed.manifest.Photos[index]
	z, err := zip.OpenReader(rec.StagingZIPPath)
	if err != nil {
		return nil, "", 404
	}
	defer z.Close()
	for _, f := range z.File {
		if f.Name != photo.File {
			continue
		}
		r, err := f.Open()
		if err != nil {
			break
		}
		defer r.Close()
		data, err := readLimitedAll(r, maxPackSingleFileBytes)
		if err != nil || sha256Hex(data) != photo.Sha256 {
			break
		}
		_, ct, ok := detectImageMagic(data)
		if ok {
			return data, ct, 200
		}
		break
	}
	return nil, "", 404
}

func isAllowedPackPhotoMIME(ct string) bool {
	switch ct {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

func (s *Server) handlePackPhoto(w http.ResponseWriter, r *http.Request, id, raw string) {
	noStore(w)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// sendJSON would overwrite the private cache directive.
	fail := func(status int, code string) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(manageErrorBody{Error: manageErrorDetail{Code: code}})
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		fail(401, "manage_session_required")
		return
	}
	if r.Method != http.MethodGet {
		fail(405, "method_not_allowed")
		return
	}
	index, err := strconv.Atoi(raw)
	if err != nil || index < 0 || strconv.Itoa(index) != raw || !packPreviewIDRe.MatchString(id) {
		fail(404, "not_found")
		return
	}
	data, ct, status := s.packPreviews.readPhoto(id, s.previewOwnerKey(auth), s.spaceID, index)
	if status == 410 {
		fail(410, "preview_expired")
		return
	}
	if status != 200 {
		fail(404, "not_found")
		return
	}
	_, detectedCT, magicOK := detectImageMagic(data)
	if !magicOK || !isAllowedPackPhotoMIME(ct) || detectedCT != ct {
		fail(404, "not_found")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", "inline")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handlePreviewCharacterPackCoverAPI(w http.ResponseWriter, r *http.Request, previewID string) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	data, contentType, ok := s.packPreviews.readCoverForOwner(previewID, s.previewOwnerKey(auth), s.spaceID)
	if !ok {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "preview not found or expired")
		return
	}
	noStore(w)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "inline")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleDeleteCharacterPackPreviewAPI(w http.ResponseWriter, r *http.Request, previewID string) {
	if r.Method != http.MethodDelete {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	if !s.packPreviews.deleteForOwner(previewID, s.previewOwnerKey(auth), s.spaceID) {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "preview not found or expired")
		return
	}
	sendJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var errSizeLimitExceeded = errors.New("size limit exceeded")

func writeLimitedFileWithSHA256(dstPath string, src io.Reader, limit int64) (int64, string, error) {
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	limited := io.LimitReader(src, limit+1)
	written, copyErr := io.Copy(io.MultiWriter(f, h), limited)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return 0, "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return 0, "", closeErr
	}
	if written > limit {
		_ = os.Remove(dstPath)
		return 0, "", errSizeLimitExceeded
	}
	return written, hex.EncodeToString(h.Sum(nil)), nil
}

func readLimitedAll(src io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errSizeLimitExceeded
	}
	return data, nil
}

type validatedPackResult struct {
	manifest         packManifest
	displayName      string
	dailyCount       int
	tryOnCount       int
	coverPath        string
	coverContentType string
	warnings         []packPreviewWarning
}

func isUnsafeZipPath(raw string) bool {
	if raw == "" || !utf8.ValidString(raw) {
		return true
	}
	if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") {
		return true
	}
	if packDriveRe.MatchString(raw) {
		return true
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return true
		}
	}
	trimmed := strings.TrimSuffix(raw, "/")
	if trimmed == "" {
		return true
	}
	parts := strings.Split(trimmed, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func validateAndStageCharacterPackZIP(zipPath, stagingDir string) (*validatedPackResult, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "invalid or corrupted zip archive"}
	}
	defer zr.Close()

	if len(zr.File) > maxPackEntries {
		return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "file", reason: "zip archive contains too many entries"}
	}

	seenExact := make(map[string]struct{}, len(zr.File))
	seenFold := make(map[string]struct{}, len(zr.File))
	fileEntries := make(map[string]*zip.File, len(zr.File))
	var declaredTotal uint64

	for _, f := range zr.File {
		rawName := f.Name
		if isUnsafeZipPath(rawName) {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "unsafe path in zip archive"}
		}
		mode := f.Mode()
		if mode&fs.ModeSymlink != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "symlink or special file is not allowed in zip archive"}
		}

		isDir := strings.HasSuffix(rawName, "/") || mode.IsDir()
		clean := path.Clean(strings.TrimSuffix(rawName, "/"))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.Contains(clean, "..") {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "unsafe path in zip archive"}
		}
		if _, dup := seenExact[clean]; dup {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "duplicate entry in zip archive"}
		}
		folded := strings.ToLower(clean)
		if _, dup := seenFold[folded]; dup {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "case-colliding duplicate entry in zip archive"}
		}
		seenExact[clean] = struct{}{}
		seenFold[folded] = struct{}{}

		// Strictly reject references/ and any path outside manifest.json or photos/.
		if clean == "references" || strings.HasPrefix(clean, "references/") {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "references directory is not allowed in standard pack"}
		}
		if isDir {
			if clean != "photos" && !strings.HasPrefix(clean, "photos/") {
				return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "unexpected directory in zip archive"}
			}
			continue
		}
		if clean != "manifest.json" && !strings.HasPrefix(clean, "photos/") {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "unexpected file in zip archive"}
		}

		singleLimit := uint64(maxPackSingleFileBytes)
		if clean == "manifest.json" {
			singleLimit = uint64(maxPackManifestBytes)
		}
		if f.UncompressedSize64 > singleLimit {
			return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "file", reason: "zip entry exceeds uncompressed size limit"}
		}
		declaredTotal += f.UncompressedSize64
		if declaredTotal > uint64(maxPackTotalUncompressedBytes) {
			return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "file", reason: "zip archive exceeds total uncompressed size limit"}
		}
		fileEntries[clean] = f
	}

	manifestFile, hasManifest := fileEntries["manifest.json"]
	if !hasManifest {
		return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "manifest.json is missing"}
	}

	mrc, err := manifestFile.Open()
	if err != nil {
		return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "failed to open manifest.json"}
	}
	manifestBytes, readErr := readLimitedAll(mrc, maxPackManifestBytes)
	_ = mrc.Close()
	if readErr != nil {
		if errors.Is(readErr, errSizeLimitExceeded) {
			return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "manifest.json", reason: "manifest.json exceeds size limit"}
		}
		return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "failed to read manifest.json"}
	}

	var totalUncompressed int64 = int64(len(manifestBytes))
	if totalUncompressed > maxPackTotalUncompressedBytes {
		return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "file", reason: "zip archive exceeds total uncompressed size limit"}
	}

	manifest, vErr := parseAndValidateManifest(manifestBytes)
	if vErr != nil {
		return nil, vErr
	}

	// Ensure manifest photos[] match ZIP photos/* entries 1:1 (no missing, no orphan files).
	declaredPhotos := make(map[string]packPhoto, len(manifest.Photos))
	for _, p := range manifest.Photos {
		if _, exists := fileEntries[p.File]; !exists {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "manifest references missing file"}
		}
		declaredPhotos[p.File] = p
	}
	for zipName := range fileEntries {
		if zipName == "manifest.json" {
			continue
		}
		if _, ok := declaredPhotos[zipName]; !ok {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "file", reason: "undeclared file in zip archive"}
		}
	}

	dailyCount := 0
	tryOnCount := 0
	cameraIDCount := 0
	sceneIDCount := 0
	coverPath := ""
	coverContentType := ""

	for _, p := range manifest.Photos {
		if p.Purpose == "try_on" {
			tryOnCount++
		} else if p.Purpose == "daily" {
			dailyCount++
		}
		if strings.TrimSpace(p.CameraID) != "" {
			cameraIDCount++
		}
		if strings.TrimSpace(p.SceneID) != "" {
			sceneIDCount++
		}

		zf := fileEntries[p.File]
		prc, openErr := zf.Open()
		if openErr != nil {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "failed to read photo entry"}
		}
		imgBytes, imgReadErr := readLimitedAll(prc, maxPackSingleFileBytes)
		_ = prc.Close()
		if imgReadErr != nil {
			if errors.Is(imgReadErr, errSizeLimitExceeded) {
				return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "photos", reason: "photo entry exceeds single file size limit"}
			}
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "failed to read photo entry"}
		}
		totalUncompressed += int64(len(imgBytes))
		if totalUncompressed > maxPackTotalUncompressedBytes {
			return nil, &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "file", reason: "zip archive exceeds total uncompressed size limit"}
		}

		// Verify actual SHA-256 matches manifest.
		if sha256Hex(imgBytes) != p.Sha256 {
			return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "sha256", reason: "photo digest mismatch"}
		}

		// Verify magic bytes, file extension consistency, media_type, pixel bounds,
		// and full container/image decoding integrity.
		contentType, mediaErr := validatePackImageBytes(p.File, imgBytes, p.MediaType)
		if mediaErr != nil {
			return nil, mediaErr
		}

		if p.File == manifest.Cover {
			ext := extensionForContentType(contentType)
			coverPath = filepath.Join(stagingDir, "cover"+ext)
			if err := os.WriteFile(coverPath, imgBytes, 0o600); err != nil {
				return nil, &packValidationError{status: http.StatusInternalServerError, code: "internal_error", field: "cover", reason: "failed to stage cover preview"}
			}
			coverContentType = contentType
		}
	}

	if coverPath == "" {
		return nil, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "cover", reason: "cover file not found in photos"}
	}

	warnings := make([]packPreviewWarning, 0)
	if cameraIDCount > 0 {
		warnings = append(warnings, packPreviewWarning{
			Code:    "camera_id_not_writable",
			Count:   cameraIDCount,
			Message: fmt.Sprintf("角色包中有 %d 张成片包含机位关联（camera_id），V1.2 导入时无法写回该关联，仅保留现行 R07 支持的成片字段。", cameraIDCount),
		})
	}
	if sceneIDCount > 0 {
		warnings = append(warnings, packPreviewWarning{
			Code:    "scene_id_not_writable",
			Count:   sceneIDCount,
			Message: fmt.Sprintf("角色包中有 %d 张成片包含场景关联（scene_id），V1.2 导入时无法写回该关联，仅保留现行 R07 支持的成片字段。", sceneIDCount),
		})
	}

	return &validatedPackResult{
		manifest:         manifest,
		displayName:      strings.TrimSpace(manifest.Character.DisplayName),
		dailyCount:       dailyCount,
		tryOnCount:       tryOnCount,
		coverPath:        coverPath,
		coverContentType: coverContentType,
		warnings:         warnings,
	}, nil
}

func parseAndValidateManifest(raw []byte) (packManifest, error) {
	if !utf8.Valid(raw) {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "manifest.json must be valid UTF-8"}
	}
	// First check presence and exact types of required top-level fields.
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawObj); err != nil || rawObj == nil {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "manifest.json must be a valid JSON object"}
	}
	refsRaw, hasRefs := rawObj["references"]
	if !hasRefs {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "references", reason: "references field must be an empty array"}
	}
	var refsCheck []json.RawMessage
	if err := json.Unmarshal(refsRaw, &refsCheck); err != nil || refsCheck == nil || len(refsCheck) != 0 {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "references", reason: "non-empty references are not allowed in standard pack"}
	}

	var m packManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&m); err != nil {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "invalid manifest JSON"}
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "manifest.json", reason: "trailing data in manifest.json"}
	}

	if m.SchemaVersion != 1 {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "schema_version", reason: "only schema_version 1 is supported"}
	}
	if m.Profile == "full" {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "unsupported_profile", field: "profile", reason: "full profile is not supported in V1.2"}
	}
	if m.Profile != "standard" {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "profile", reason: "profile must be standard"}
	}
	if strings.TrimSpace(m.Character.DisplayName) == "" {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "character.display_name", reason: "display_name is required"}
	}
	if len(m.Photos) == 0 {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "photos must be a non-empty array"}
	}

	seenFiles := make(map[string]struct{}, len(m.Photos))
	for _, p := range m.Photos {
		if isUnsafeZipPath(p.File) || strings.HasSuffix(p.File, "/") || !strings.HasPrefix(p.File, "photos/") {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.file", reason: "invalid photo path"}
		}
		clean := path.Clean(p.File)
		if clean != p.File {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.file", reason: "photo path must be normalized"}
		}
		if _, dup := seenFiles[clean]; dup {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.file", reason: "duplicate photo file reference"}
		}
		seenFiles[clean] = struct{}{}

		if !manageSHA256Re.MatchString(p.Sha256) {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.sha256", reason: "sha256 must be 64 lowercase hex characters"}
		}
		if p.Purpose != "daily" && p.Purpose != "try_on" && p.Purpose != "reference" {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "photos.purpose", reason: "purpose must be daily, try_on or reference"}
		}
		if !validPackKind(p.Purpose, p.ReferenceKind) {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "photos.reference_kind", reason: "only character references require face or character_art"}
		}
		if strings.TrimSpace(p.VisualSummary) == "" {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "photos.visual_summary", reason: "visual_summary is required"}
		}
		if p.MediaType != "image" && p.MediaType != "gif" {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "photos.media_type", reason: "media_type must be image or gif"}
		}
		if p.Purpose == "try_on" && strings.TrimSpace(p.OutfitID) == "" {
			return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_argument", field: "photos.outfit_id", reason: "try_on photo requires outfit_id"}
		}
	}

	if m.Cover == "" {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "cover", reason: "cover is required"}
	}
	if _, ok := seenFiles[m.Cover]; !ok {
		return packManifest{}, &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "cover", reason: "cover must reference an entry in photos[]"}
	}

	return m, nil
}

func detectImageMagic(raw []byte) (format string, contentType string, ok bool) {
	switch {
	case len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF:
		return "jpeg", "image/jpeg", true
	case len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}):
		return "png", "image/png", true
	case len(raw) >= 12 && bytes.Equal(raw[:4], []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")):
		return "webp", "image/webp", true
	case len(raw) >= 6 && (bytes.Equal(raw[:6], []byte("GIF87a")) || bytes.Equal(raw[:6], []byte("GIF89a"))):
		return "gif", "image/gif", true
	default:
		return "", "", false
	}
}

func extensionForContentType(ct string) string {
	switch ct {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".bin"
	}
}

func extensionMatchesFormat(filePath, format string) bool {
	ext := strings.ToLower(path.Ext(filePath))
	switch format {
	case "jpeg":
		return ext == ".jpg" || ext == ".jpeg"
	case "png":
		return ext == ".png"
	case "webp":
		return ext == ".webp"
	case "gif":
		return ext == ".gif"
	default:
		return false
	}
}

func validatePackImageBytes(filePath string, raw []byte, declaredMediaType string) (string, error) {
	magicFormat, contentType, ok := detectImageMagic(raw)
	if !ok {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "unsupported or disguised media format"}
	}
	if !extensionMatchesFormat(filePath, magicFormat) {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.file", reason: "file extension does not match image content"}
	}
	if declaredMediaType == "gif" && magicFormat != "gif" {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.media_type", reason: "media_type gif does not match file content"}
	}
	if declaredMediaType == "image" && magicFormat == "gif" {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos.media_type", reason: "media_type image does not match gif content"}
	}

	// Check dimensions before full decode to prevent decompression / pixel bombs.
	cfg, decodedFormat, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "failed to decode image header"}
	}
	if decodedFormat != magicFormat {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "image format mismatch"}
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "invalid image dimensions"}
	}
	if cfg.Width > maxPackImageWidth || cfg.Height > maxPackImageHeight || int64(cfg.Width)*int64(cfg.Height) > maxPackImagePixels {
		return "", &packValidationError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", field: "photos", reason: "image pixel dimensions exceed limit"}
	}

	// Full container/pixel decode under the verified size and pixel caps.
	switch magicFormat {
	case "jpeg":
		if _, err := jpeg.Decode(bytes.NewReader(raw)); err != nil {
			return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "corrupted or truncated jpeg image"}
		}
	case "png":
		if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
			return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "corrupted or truncated png image"}
		}
	case "webp":
		if _, err := stripWebP(raw); err != nil {
			return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "corrupted or invalid webp image"}
		}
	case "gif":
		if _, err := gif.DecodeAll(bytes.NewReader(raw)); err != nil {
			return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "corrupted or truncated gif image"}
		}
	default:
		return "", &packValidationError{status: http.StatusUnprocessableEntity, code: "invalid_pack", field: "photos", reason: "unsupported image format"}
	}

	return contentType, nil
}

type r04AlbumPolicyResp struct {
	Data *struct {
		ActiveGrantCount *int64 `json:"active_grant_count"`
		Effective        struct {
			Generation struct {
				Available *bool `json:"available"`
			} `json:"generation"`
		} `json:"effective"`
		Configured *struct {
			Sharing *struct {
				Enabled *bool `json:"enabled"`
			} `json:"sharing"`
			Generation *struct {
				AgentEnabled *bool `json:"agent_enabled"`
			} `json:"generation"`
		} `json:"configured"`
	} `json:"data"`
}

func (s *Server) fetchTargetAlbumPolicyFlags(ctx context.Context, characterID string) (sharingEnabled bool, generationEnabled bool, err error) {
	coreCharacter, ok := escapedID(characterID)
	if !ok {
		return false, false, errors.New("invalid character id")
	}
	status, _, raw, callErr := s.callCoreCtx(ctx, http.MethodGet, "/v2/characters/"+coreCharacter+"/album", nil, nil, 0)
	if callErr != nil {
		return false, false, callErr
	}
	if status != http.StatusOK {
		return false, false, errors.New("core album policy read failed")
	}
	var resp r04AlbumPolicyResp
	if json.Unmarshal(raw, &resp) != nil ||
		resp.Data == nil ||
		resp.Data.Configured == nil ||
		resp.Data.Configured.Sharing == nil ||
		resp.Data.Configured.Sharing.Enabled == nil ||
		resp.Data.Configured.Generation == nil ||
		resp.Data.Configured.Generation.AgentEnabled == nil ||
		resp.Data.ActiveGrantCount == nil || *resp.Data.ActiveGrantCount < 0 ||
		resp.Data.Effective.Generation.Available == nil {
		return false, false, errors.New("incomplete album policy response")
	}
	sharingBlocked := *resp.Data.Configured.Sharing.Enabled && *resp.Data.ActiveGrantCount > 0
	generationBlocked := *resp.Data.Configured.Generation.AgentEnabled && *resp.Data.Effective.Generation.Available
	return sharingBlocked, generationBlocked, nil
}

func validPackKind(purpose, kind string) bool {
	if purpose == "reference" {
		return kind == "face" || kind == "character_art"
	}
	return kind == ""
}

// fetchPreviewProjectionItems performs strict R09 pagination and validates every
// page's inventory_revision, items array presence, and reconciliation-critical
// fields (sha256, purpose, reference kind and availability).
func (s *Server) fetchPreviewProjectionItems(ctx context.Context, albumID, purpose, expectedInvRev string) ([]r09ProjectionItem, string, error) {
	if purpose != "daily" && purpose != "try_on" && purpose != "reference" {
		return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "invalid projection purpose"}
	}
	coreAlbum, _ := escapedID(albumID)
	var out []r09ProjectionItem
	invRev := strings.TrimSpace(expectedInvRev)
	cursor := ""
	seenCursors := make(map[string]struct{})

	for page := 0; page < maxCharacterPackPages; page++ {
		payload := map[string]any{
			"projection": "character_pack",
			"purpose":    purpose,
			"limit":      characterPackPageSize,
		}
		if cursor != "" {
			payload["cursor"] = cursor
		}
		reqBody, _ := json.Marshal(payload)
		status, _, raw, err := s.callCoreCtx(ctx, http.MethodPost, "/v2/albums/"+coreAlbum+"/photos/search", reqBody, map[string]string{
			"Content-Type": "application/json",
		}, 0)
		if err != nil {
			return nil, "", err
		}
		// Only an explicit empty string ends pagination. Missing and null
		// cursors cannot establish that the inventory is complete.
		var resp struct {
			Data *struct {
				Projection        string              `json:"projection"`
				Items             []r09ProjectionItem `json:"items"`
				NextCursor        *string             `json:"next_cursor"`
				InventoryRevision string              `json:"inventory_revision"`
			} `json:"data"`
			Error *manageErrorDetail `json:"error"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "invalid projection response"}
		}
		if status == http.StatusConflict && resp.Error != nil && resp.Error.Code == "album_changed" {
			return nil, "", &exportError{status: http.StatusConflict, code: "album_changed", reason: "album inventory changed during pagination"}
		}
		if status != http.StatusOK || resp.Data == nil || resp.Data.Projection != "character_pack" || resp.Data.Items == nil || resp.Data.NextCursor == nil {
			return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "incomplete projection response"}
		}
		pageRev := strings.TrimSpace(resp.Data.InventoryRevision)
		if pageRev == "" {
			return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "missing album inventory revision"}
		}
		if invRev == "" {
			invRev = pageRev
		} else if pageRev != invRev {
			return nil, "", &exportError{status: http.StatusConflict, code: "album_changed", reason: "album inventory changed across pages"}
		}
		for _, it := range resp.Data.Items {
			if !manageSHA256Re.MatchString(it.Sha256) {
				return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "projection item has missing or invalid sha256"}
			}
			if it.Purpose != purpose || (it.Availability == "current" && !validPackKind(purpose, it.ReferenceKind)) {
				return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "projection item purpose mismatch"}
			}
			switch it.Availability {
			case "current", "archived", "removed", "missing":
			default:
				return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "projection item has invalid availability"}
			}
		}
		out = append(out, resp.Data.Items...)
		next := *resp.Data.NextCursor
		if strings.TrimSpace(next) != next {
			return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "invalid projection cursor"}
		}
		if next == "" {
			if invRev == "" {
				return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "missing album inventory revision"}
			}
			return out, invRev, nil
		}
		if _, dup := seenCursors[next]; dup {
			return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "projection cursor loop"}
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "projection page limit exceeded"}
}

func reconcilePackPhotos(packPhotos []packPhoto, items []r09ProjectionItem, photos []previewPhoto) (duplicateCount, conflictCount int) {
	index := buildInventoryReconcileIndex(items)
	for i, p := range packPhotos {
		action, _ := index.classify(p)
		status := "new"
		switch action {
		case "conflict":
			status = "conflict"
			conflictCount++
		case "skipped":
			status = "duplicate"
			duplicateCount++
		}
		photos[i].Status = &status
	}
	return duplicateCount, conflictCount
}
